package api

import (
	"cmp"
	"context"
	"database/sql"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"mime"
	"net/http"
	"path"
	"slices"
	"strings"

	"github.com/oklog/ulid/v2"

	"github.com/trebi-ai/trebi/internal/alerts"
	"github.com/trebi-ai/trebi/internal/artifacts"
	"github.com/trebi-ai/trebi/internal/connectors"
	"github.com/trebi-ai/trebi/internal/contacts"
	"github.com/trebi-ai/trebi/internal/decisions"
	"github.com/trebi-ai/trebi/internal/decisions/policies"
	"github.com/trebi-ai/trebi/internal/email"
	"github.com/trebi-ai/trebi/internal/entitle"
	"github.com/trebi-ai/trebi/internal/job"
	"github.com/trebi-ai/trebi/internal/outbox"
	"github.com/trebi-ai/trebi/internal/request"
	"github.com/trebi-ai/trebi/internal/tools"
	"github.com/trebi-ai/trebi/internal/workspaces"
)

func (s *Server) routeEmail(mux *http.ServeMux) {
	mux.HandleFunc("GET /v1/email/status", s.handleEmailStatus)
	mux.HandleFunc("POST /v1/email/test", s.handleEmailTest)
	mux.HandleFunc("POST /v1/email/send", s.handleEmailSend)
	mux.HandleFunc("GET /v1/email/messages", s.handleEmailMessages)
	mux.HandleFunc("GET /v1/email/messages/{id}", s.handleEmailMessage)
	mux.HandleFunc("GET /v1/email/messages/{id}/attachments/{aid}", s.handleEmailAttachment)
	mux.HandleFunc("GET /v1/email/held", s.handleEmailHeld)
	mux.HandleFunc("POST /v1/email/messages/{id}/release", s.handleEmailRelease)
	mux.HandleFunc("POST /v1/email/messages/{id}/ignore", s.handleEmailIgnore)
	mux.HandleFunc("POST /v1/email/poll", s.handleEmailPoll)
	mux.HandleFunc("GET /v1/workspaces/{id}/email", s.handleWorkspaceEmail)
	mux.HandleFunc("POST /v1/workspaces/{id}/email/rotate", s.handleWorkspaceEmailRotate)
	mux.HandleFunc("GET /v1/workspaces/{id}/agents/{name}/email", s.handleAgentEmail)
}

func (s *Server) handleEmailStatus(w http.ResponseWriter, r *http.Request) {
	st := s.email.Status(r.Context())
	// "ok | missing" answers why the channel is off. A cloud link whose
	// plan lacks hosted_ingress is one reason (plan 2026-09-22 Part D).
	if !st.Configured && s.cloud != nil {
		if ent := s.cloud.Entitlement(); ent.Linked && !ent.Has(entitle.HostedIngress) {
			st.Entitlement = "missing"
		}
	}
	writeJSON(w, http.StatusOK, st)
}

// handleEmailTest mails the admins of one workspace, or of every workspace
// when the body names none.
func (s *Server) handleEmailTest(w http.ResponseWriter, r *http.Request) {
	var body struct {
		Workspace string `json:"workspace"`
	}
	if !decodeBody(w, r, &body) {
		return
	}
	var to []string
	if ref := strings.TrimSpace(body.Workspace); ref != "" {
		ws, ok := s.findWorkspace(r.Context(), w, ref)
		if !ok {
			return
		}
		to = s.ws.Admins(ws)
	} else {
		var err error
		if to, err = s.ws.AdminsOf(r.Context(), nil); err != nil {
			writeErr(w, http.StatusInternalServerError, "internal", err.Error())
			return
		}
	}
	msgID, err := s.email.Test(r.Context(), to)
	if errors.Is(err, email.ErrNoRecipient) {
		writeErrDetails(w, http.StatusBadRequest, "validation", err.Error(), map[string]any{"field": "workspace"})
		return
	}
	if err != nil {
		writeEmailErr(w, err)
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"sent": true, "message_id": msgID})
}

// emailSendBodyCap fits the base64 of a full-size message plus the JSON.
const emailSendBodyCap = 8 << 20

// emailArtifact resolves the artifact of a send in the workspace of the
// caller, with its version.
func (s *Server) emailArtifact(r *http.Request, ws string, in request.EmailArtifact) (*email.ArtifactRef, artifacts.Artifact, artifacts.Version, error) {
	owner, err := s.artifacts.OriginFor(r.Context(), artifactActor(r), "", "")
	if err != nil {
		return nil, artifacts.Artifact{}, artifacts.Version{}, err
	}
	a, n, err := s.artifacts.Resolve(r.Context(), ws, owner, in.Ref)
	if err != nil {
		return nil, artifacts.Artifact{}, artifacts.Version{}, err
	}
	n = cmp.Or(in.Version, n, a.LatestVersion)
	v, err := s.artifacts.Version(r.Context(), a.ID, n)
	if err != nil {
		return nil, artifacts.Artifact{}, artifacts.Version{}, err
	}
	return &email.ArtifactRef{ID: a.ID, Version: n}, a, v, nil
}

// refreshEmpty refreshes the datasets once when none of them has data.
func (s *Server) refreshEmpty(ctx context.Context, id string) error {
	list, err := s.artifacts.Datasets(ctx, id)
	if err != nil {
		return err
	}
	if slices.ContainsFunc(list, func(d artifacts.Dataset) bool { return d.Version > 0 }) ||
		!slices.ContainsFunc(list, func(d artifacts.Dataset) bool { return d.Source != "" }) {
		return nil
	}
	_, err = s.artifacts.Refresh(ctx, artifacts.RefreshOpts{ID: id, Reason: artifacts.ReasonSend, Actor: artifacts.OriginUser})
	return err
}

// handleEmailSend is the explicit send (plan I.3): one message from the
// workspace address, or the agent subaddress when agent is set. Recipients
// outside the contacts of the sender are a 400. An artifact send with no to
// goes to the to of the report.
func (s *Server) handleEmailSend(w http.ResponseWriter, r *http.Request) {
	var body struct {
		Workspace   string                 `json:"workspace"`
		Agent       string                 `json:"agent"`
		To          []string               `json:"to"`
		Subject     string                 `json:"subject"`
		Text        string                 `json:"text"`
		HTML        string                 `json:"html"`
		InReplyTo   string                 `json:"in_reply_to"`
		Attachments []request.EmailFile    `json:"attachments"`
		Artifact    *request.EmailArtifact `json:"artifact"`
	}
	if err := json.NewDecoder(http.MaxBytesReader(w, r.Body, emailSendBodyCap)).Decode(&body); err != nil {
		writeErr(w, http.StatusBadRequest, "validation", err.Error())
		return
	}
	// An artifact send takes its subject, and the to of a report, from the artifact.
	if strings.TrimSpace(body.Workspace) == "" ||
		(body.Artifact == nil && (len(body.To) == 0 || strings.TrimSpace(body.Subject) == "")) {
		writeErr(w, http.StatusBadRequest, "validation",
			"workspace, to, and subject are required")
		return
	}
	ws, ok := s.findWorkspace(r.Context(), w, body.Workspace)
	if !ok {
		return
	}
	if actor, ok := tools.ActorFrom(r.Context()); ok && actor.Kind == "agent" {
		if actor.WorkspaceID != ws.ID {
			writeForbidden(w, "agent may send only from its own workspace")
			return
		}
		if body.Agent != "" && body.Agent != actor.Job {
			writeForbidden(w, "agent may send only as itself")
			return
		}
		body.Agent = actor.Job
	} else if actor, ok := tools.ActorFrom(r.Context()); ok && actor.Kind == "job" {
		if actor.WorkspaceID != ws.ID {
			writeForbidden(w, "job may send only from its own workspace")
			return
		}
		// A job sends as its owner agent.
		owner := job.OwnerOf(actor.Job)
		if owner == "" {
			writeForbidden(w, "job "+actor.Job+" is not in an agent; move it to an agent to send email")
			return
		}
		if body.Agent != "" && body.Agent != owner {
			writeForbidden(w, "job may send only as its owner agent")
			return
		}
		body.Agent = owner
	} else if actor, ok := tools.ActorFrom(r.Context()); ok && actor.Kind == "assistant" {
		if actor.WorkspaceID != ws.ID {
			writeForbidden(w, "assistant may send only from its own workspace")
			return
		}
	}
	if s.email.Configured() {
		if _, err := s.email.EnsureAddress(r.Context(), ws.ID, ws.Handle); err != nil {
			writeErr(w, http.StatusInternalServerError, "internal", err.Error())
			return
		}
	}
	// The artifact resolves before the gate, because a report can give the to.
	var ref *email.ArtifactRef
	refresh := false
	if body.Artifact != nil {
		var a artifacts.Artifact
		var v artifacts.Version
		var err error
		if ref, a, v, err = s.emailArtifact(r, ws.ID, *body.Artifact); err != nil {
			writeArtifactErr(w, err)
			return
		}
		if len(body.To) == 0 && v.Manifest != nil && v.Manifest.Report != nil {
			body.To = v.Manifest.Report.To
		}
		if len(body.To) == 0 {
			writeErr(w, http.StatusBadRequest, "validation", "to is required; the report has no to")
			return
		}
		refresh = a.DatasetCount > 0
	}
	actor, _ := tools.ActorFrom(r.Context())
	policy, verdict, ok := s.gateSend(r.Context(), w, ws, actor, body.To)
	if !ok {
		return
	}
	if refresh {
		if err := s.refreshEmpty(r.Context(), ref.ID); err != nil {
			writeArtifactErr(w, err)
			return
		}
	}
	files, err := s.emailFiles(r.Context(), ws, body.Attachments)
	if err != nil {
		writeEmailErr(w, err)
		return
	}
	opts := email.SendOpts{
		WorkspaceID: ws.ID, Agent: body.Agent, To: body.To,
		Subject: body.Subject, Text: body.Text, HTML: body.HTML, Attachments: files,
		InReplyTo: body.InReplyTo, Hold: holdReason(verdict), HoldAgent: policy.Agent, Artifact: ref,
	}
	opts.RunID, opts.ConversationID, opts.By = actor.RunID, actor.Conversation, mailSender(actor)
	opts.FromName = s.senderName(r.Context(), ws, body.Agent)
	queued, err := s.email.Send(r.Context(), opts)
	if err != nil {
		if !tryWriteArtifactErr(w, err) {
			writeEmailErr(w, err)
		}
		return
	}
	if verdict.Decision == contacts.DecisionHold {
		s.holdSend(r.Context(), w, ws, actor, queued.OutboxID, verdict)
		return
	}
	// One attempt now, so the caller sees the first error at once. A failed
	// attempt stays queued and the outbox worker retries it.
	row, err := s.outbox.SendNow(r.Context(), queued.OutboxID)
	if err != nil {
		writeErr(w, http.StatusInternalServerError, "internal", err.Error())
		return
	}
	resp := map[string]any{
		"sent": row.Status == outbox.StatusSent, "message_id": queued.MessageID,
		"outbox_id": row.ID, "status": row.Status,
	}
	if row.ErrorMessage != "" {
		resp["error"] = row.ErrorMessage
	}
	if queued.Warning != "" {
		resp["warning"] = queued.Warning
	}
	writeJSON(w, http.StatusOK, resp)
}

// senderName is the From name of a mail: the title of the agent, else its
// name, else the sender name of the workspace.
func (s *Server) senderName(ctx context.Context, ws *workspaces.Workspace, agent string) string {
	if agent == "" {
		return ws.SenderName()
	}
	if row, err := s.findAgentRow(ctx, ws.ID, agent); err == nil {
		if parsed, err := job.ParseFile(row.Path); err == nil && parsed != nil && parsed.Title != "" {
			return parsed.Title
		}
	}
	return agent
}

// mailSender is the sender that the trace block of a mail names; zero for a person.
func mailSender(a tools.Actor) email.Sender {
	switch a.Kind {
	case "job":
		return email.Sender{Kind: email.SenderJob, Name: a.Job}
	case "agent":
		return email.Sender{Kind: email.SenderAgent, Name: a.Job}
	case "assistant":
		return email.Sender{Kind: email.SenderAssistant}
	}
	return email.Sender{}
}

// emailFiles resolves the files of one send. A path reads a file inside
// the workspace; otherwise the content is base64.
func (s *Server) emailFiles(ctx context.Context, ws *workspaces.Workspace, in []request.EmailFile) ([]email.SendAttachment, error) {
	if len(in) > email.MaxAttachments {
		return nil, fmt.Errorf("%w: at most %d files", email.ErrContent, email.MaxAttachments)
	}
	out := make([]email.SendAttachment, 0, len(in))
	for _, f := range in {
		if f.Path != "" {
			data, info, err := s.files.Read(ctx, ws.Path, f.Path)
			if err != nil {
				return nil, fmt.Errorf("%w: workspace file %s: %w", email.ErrContent, f.Path, err)
			}
			out = append(out, email.SendAttachment{
				Name: cmp.Or(f.Name, path.Base(info.Path)), Type: f.Type, Content: data,
			})
			continue
		}
		data, err := base64.StdEncoding.DecodeString(f.Content)
		if err != nil {
			return nil, fmt.Errorf("%w: file %q content is not valid base64", email.ErrContent, f.Name)
		}
		out = append(out, email.SendAttachment{Name: f.Name, Type: f.Type, Content: data})
	}
	return out, nil
}

// handleEmailMessages is the envelope log (plan K): newest first, filtered
// by direction, workspace, or thread, cursor-paginated by row id.
func (s *Server) handleEmailMessages(w http.ResponseWriter, r *http.Request) {
	q := r.URL.Query()
	opts := email.MessageListOpts{
		Direction: q.Get("direction"),
		Workspace: s.workspaceID(r.Context(), q.Get("workspace")),
		Thread:    q.Get("thread"),
		Query:     q.Get("q"),
		Limit:     parseLimit(r),
		Cursor:    q.Get("cursor"),
	}
	switch opts.Direction {
	case "", "in", "out":
	default:
		writeErr(w, http.StatusBadRequest, "validation", "direction must be in or out")
		return
	}
	if opts.Cursor != "" {
		if _, err := ulid.Parse(opts.Cursor); err != nil {
			writeErr(w, http.StatusBadRequest, "validation", "malformed cursor: not a message id")
			return
		}
	}
	list, err := s.email.ListMessages(r.Context(), opts)
	if err != nil {
		writeErr(w, http.StatusInternalServerError, "internal", err.Error())
		return
	}
	if list == nil {
		list = []email.Message{}
	}
	resp := map[string]any{"messages": list}
	if len(list) == opts.Limit {
		resp["next_cursor"] = list[len(list)-1].ID
	}
	writeJSON(w, http.StatusOK, resp)
}

// handleEmailMessage returns one envelope with its verdicts and links.
func (s *Server) handleEmailMessage(w http.ResponseWriter, r *http.Request) {
	m, err := s.email.GetMessage(r.Context(), r.PathValue("id"))
	if errors.Is(err, sql.ErrNoRows) {
		writeErr(w, http.StatusNotFound, "not_found", "message not found")
		return
	}
	if err != nil {
		writeErr(w, http.StatusInternalServerError, "internal", err.Error())
		return
	}
	writeJSON(w, http.StatusOK, m)
}

// handleEmailAttachment streams one attachment's bytes through the Worker
// (plan A.11: the fetch is explicit; the Worker logs it). Bytes never
// touch the store. Names and types come from untrusted mail, so both pass
// through media-type formatting.
func (s *Server) handleEmailAttachment(w http.ResponseWriter, r *http.Request) {
	m, err := s.email.GetMessage(r.Context(), r.PathValue("id"))
	if errors.Is(err, sql.ErrNoRows) {
		writeErr(w, http.StatusNotFound, "not_found", "message not found")
		return
	}
	if err != nil {
		writeErr(w, http.StatusInternalServerError, "internal", err.Error())
		return
	}
	var meta email.Attachment
	found := false
	for _, a := range m.Attachments {
		if a.ID == r.PathValue("aid") {
			meta, found = a, true
			break
		}
	}
	if !found {
		writeErr(w, http.StatusNotFound, "not_found", "attachment not on this message")
		return
	}
	body, remoteType, err := s.email.Attachment(r.Context(), m.MessageID+"/"+meta.ID)
	if err != nil {
		writeEmailErr(w, err)
		return
	}
	ctype := meta.Type
	if _, _, perr := mime.ParseMediaType(ctype); perr != nil {
		ctype = remoteType
	}
	if _, _, perr := mime.ParseMediaType(ctype); perr != nil {
		ctype = "application/octet-stream"
	}
	w.Header().Set("Content-Type", ctype)
	w.Header().Set("Content-Disposition",
		mime.FormatMediaType("attachment", map[string]string{"filename": meta.Name}))
	w.WriteHeader(http.StatusOK)
	_, _ = w.Write(body)
}

// handleEmailPoll pulls the Worker spool now, outside the tick (plan K).
// It is a manual action, so it passes drain by design.
func (s *Server) handleEmailPoll(w http.ResponseWriter, r *http.Request) {
	n, err := s.email.PollNow(r.Context())
	switch {
	case errors.Is(err, email.ErrNoIngress):
		writeErr(w, http.StatusConflict, "conflict", err.Error())
	case err != nil:
		writeEmailErr(w, err)
	default:
		writeJSON(w, http.StatusOK, map[string]any{"pulled": n})
	}
}

// handleWorkspaceEmail returns the stored address, masked unless reveal=1.
// With the channel configured it lazily mints, so a workspace added before
// the block existed still answers.
func (s *Server) handleWorkspaceEmail(w http.ResponseWriter, r *http.Request) {
	ws, ok := s.pathWorkspace(w, r)
	if !ok {
		return
	}
	if !s.email.Configured() {
		writeErr(w, http.StatusNotFound, "not_found", "email is not configured")
		return
	}
	reveal := r.URL.Query().Get("reveal") == "1"
	if _, err := s.email.EnsureAddress(r.Context(), ws.ID, ws.Handle); err != nil {
		writeErr(w, http.StatusInternalServerError, "internal", err.Error())
		return
	}
	var (
		a   email.Address
		err error
	)
	if reveal {
		a, err = s.email.Address(r.Context(), ws.ID)
	} else {
		a, err = s.email.Masked(r.Context(), ws.ID)
	}
	if err != nil {
		writeErr(w, http.StatusInternalServerError, "internal", err.Error())
		return
	}
	writeJSON(w, http.StatusOK, emailAddressPayload(a, !reveal))
}

// handleWorkspaceEmailRotate mints a new address. An optional handle
// replaces the workspace handle first; this is the only way to change it.
// The response carries the full new address: the operator acted, so the
// mask has no use here.
func (s *Server) handleWorkspaceEmailRotate(w http.ResponseWriter, r *http.Request) {
	ws, ok := s.pathWorkspace(w, r)
	if !ok {
		return
	}
	if !s.email.Configured() {
		writeErr(w, http.StatusNotFound, "not_found", "email is not configured")
		return
	}
	var body struct {
		Handle string `json:"handle"`
	}
	if !decodeBody(w, r, &body) {
		return
	}
	if body.Handle != "" && body.Handle != ws.Handle {
		updated, err := s.ws.SetHandle(r.Context(), ws.ID, body.Handle)
		if errors.Is(err, workspaces.ErrHandle) {
			writeErr(w, http.StatusBadRequest, "validation", err.Error())
			return
		}
		if err != nil {
			writeErr(w, http.StatusInternalServerError, "internal", err.Error())
			return
		}
		ws = updated
	}
	a, err := s.email.Rotate(r.Context(), ws.ID, ws.Handle)
	if err != nil {
		writeErr(w, http.StatusInternalServerError, "internal", err.Error())
		return
	}
	writeJSON(w, http.StatusOK, emailAddressPayload(a, false))
}

// handleAgentEmail returns the agent subaddress (plan 2026-09-24 B.3):
// masked unless reveal=1, full on reveal. The UI copies from here, so the
// daemon stays the one owner of the address format. The reveal rides the
// same audited request log as the workspace reveal, and a scoped agent run
// is rejected: a run token may not lift the mask.
func (s *Server) handleAgentEmail(w http.ResponseWriter, r *http.Request) {
	if rejectAnyAgentScope(w, r) {
		return
	}
	ws, ok := s.pathWorkspace(w, r)
	if !ok {
		return
	}
	if !s.email.Configured() {
		writeErr(w, http.StatusNotFound, "not_found", "email is not configured")
		return
	}
	row, err := s.findAgentRow(r.Context(), ws.ID, r.PathValue("name"))
	if err != nil {
		writeResolveErr(w, err, "agent")
		return
	}
	name := row.Name
	// Lazy mint, as the workspace reveal: a workspace added before the
	// block existed still answers.
	if _, err := s.email.EnsureAddress(r.Context(), ws.ID, ws.Handle); err != nil {
		writeErr(w, http.StatusInternalServerError, "internal", err.Error())
		return
	}
	var a email.Address
	reveal := r.URL.Query().Get("reveal") == "1"
	if reveal {
		a, err = s.email.AgentAddressFull(r.Context(), ws.ID, name)
	} else {
		a, err = s.email.AgentAddressMasked(r.Context(), ws.ID, name)
	}
	if err != nil {
		writeEmailErr(w, err)
		return
	}
	writeJSON(w, http.StatusOK, emailAddressPayload(a, !reveal))
}

func emailAddressPayload(a email.Address, masked bool) map[string]any {
	return map[string]any{
		"workspace_id": a.WorkspaceID,
		"local_part":   a.LocalPart,
		"domain":       a.Domain,
		"address":      a.Full(),
		"masked":       masked,
		"created_at":   a.CreatedAt,
		"rotated_at":   a.RotatedAt,
		"revision":     a.Revision,
	}
}

// writeEmailErr maps the service sentinels to stable codes.
func writeEmailErr(w http.ResponseWriter, err error) {
	switch {
	case errors.Is(err, email.ErrNotHeld):
		writeErr(w, http.StatusConflict, "conflict", err.Error())
	case errors.Is(err, email.ErrNotConfigured), errors.Is(err, email.ErrRecipient), errors.Is(err, email.ErrContent):
		writeErr(w, http.StatusBadRequest, "validation", err.Error())
	case errors.Is(err, sql.ErrNoRows):
		writeErr(w, http.StatusNotFound, "not_found", "workspace has no email address")
	default:
		writeErr(w, http.StatusInternalServerError, "internal", err.Error())
	}
}

// recipientRefusal is the refusal of one or more send targets and the
// policy that refused them. It names the fix for that policy (TREBI-510).
type recipientRefusal struct {
	outside   []contacts.Target // never empty
	wsID      string
	workspace contacts.List // the current workspace contacts
	sender    workspaces.Sender
	runID     string // the run of the sender; "" for a person
	policy    contacts.Policy
	channel   bool // a message or operation of a connection, not email
	// heldThread is a thread create that the gate holds: the agent sends
	// with --thread instead.
	heldThread bool
}

func (s *Server) newRecipientRefusal(ws *workspaces.Workspace, who workspaces.Sender, runID string, policy contacts.Policy,
	outside []contacts.Target,
) recipientRefusal {
	list, _ := s.ws.Contacts(ws)
	return recipientRefusal{outside: outside, wsID: ws.ID, workspace: list, sender: who, runID: runID, policy: policy}
}

// label is the text of a target: the address, or <connection>:<id>.
func targetLabel(t contacts.Target) string { return t.Entry().String() }

// jobName is the index name of the job or agent that sends.
func (f recipientRefusal) jobName() string { return cmp.Or(f.sender.Job, f.sender.Agent) }

// fix lists the ways to allow the first refused target. The workspace
// contacts are in the list only when the policy uses them. The command keeps
// the current entries, because the flag replaces the full list.
func (f recipientRefusal) fix() []string {
	entry := targetLabel(f.outside[0])
	var out []string
	switch f.sender.Kind {
	case workspaces.SenderJob, workspaces.SenderAgent:
		out = append(out, "Add "+entry+" to contacts in AGENT.md of "+f.policy.Agent+", or ask a person to send it.")
	case workspaces.SenderAssistant:
		out = append(out, "Add "+entry+" to the assistant email.accept list in trebi.yaml.")
	}
	if f.sender.Kind == workspaces.SenderPerson || f.policy.Rule.UsesWorkspace() {
		list, _ := json.Marshal(append(f.workspace.Strings(), entry)) //nolint:errchkjson // a string list always encodes
		out = append(out, "Add "+entry+" to the workspace contacts: trebi workspace set "+f.wsID+" --contacts '"+string(list)+"'")
	}
	return out
}

// hint is the inbox text. The inbox is a simple surface, so it asks the
// assistant to make the change and names no file or command. who is the
// title of the sender.
func (f recipientRefusal) hint(who string) string {
	if f.channel {
		return "Ask the assistant to let " + who + " send messages to this recipient."
	}
	return "Ask the assistant to let " + who + " send mail to this address."
}

// subject keys one inbox item per workspace, sender, and target.
func (f recipientRefusal) subject(t contacts.Target) string {
	kind := "email"
	if f.channel {
		kind = "send"
	}
	return kind + "/refused/" + f.wsID + "/" + f.jobName() + "/" + targetLabel(t)
}

func (f recipientRefusal) write(w http.ResponseWriter) {
	first := targetLabel(f.outside[0])
	if f.heldThread {
		writeErrDetails(w, http.StatusBadRequest, "validation", connectors.ThreadHeldText,
			map[string]any{"recipient": first, "held": true})
		return
	}
	noun := "email recipient "
	if f.channel {
		noun = "recipient "
	}
	writeErrDetails(w, http.StatusBadRequest, "validation", noun+first+" is not allowed",
		map[string]any{"recipient": first, "fix": f.fix()})
}

// raiseRecipientRefusal opens one inbox item per workspace, sender, and
// target when a run is refused a recipient (TREBI-513). A refusal on each
// run updates the same item. A CLI or person send gets the error only, so
// a person is not paged for a typo in the shell.
func (s *Server) raiseRecipientRefusal(ctx context.Context, f recipientRefusal) {
	if s.alerts == nil || f.runID == "" || f.heldThread || (f.sender.Kind != workspaces.SenderJob && f.sender.Kind != workspaces.SenderAgent) {
		return
	}
	who := s.alerts.OwnerTitle(ctx, f.wsID, f.jobName())
	what := "mail"
	if f.channel {
		what = "a message"
	}
	for _, t := range f.outside {
		if _, err := s.alerts.Raise(ctx, alerts.RaiseOpts{
			Kind:        alerts.KindRecipientRefused,
			Subject:     f.subject(t),
			Title:       who + " cannot send " + what + " to " + cmp.Or(t.Name, targetLabel(t)),
			Hint:        f.hint(who),
			RunID:       f.runID,
			WorkspaceID: f.wsID,
			JobName:     f.jobName(),
			TrayOnly:    true,
			For:         alerts.For{Agent: f.jobName()},
		}); err != nil {
			s.log.Warn("alerts.recipient_refused", "job", f.jobName(), "err", err.Error())
		}
	}
}

// ensureWorkspaceEmail is the workspace-add hook: mint on add when the
// channel is live. A failure logs; it never fails the add.
func (s *Server) ensureWorkspaceEmail(ctx context.Context, wsID, handle string) {
	if !s.email.Configured() {
		return
	}
	if _, err := s.email.EnsureAddress(ctx, wsID, handle); err != nil {
		s.log.Warn("email.mint_on_add", "workspace_id", wsID, "err", err.Error())
	}
}

func (s *Server) handleEmailHeld(w http.ResponseWriter, r *http.Request) {
	ws, ok := s.artifactWorkspace(w, r, r.URL.Query().Get("workspace"))
	if !ok {
		return
	}
	list, err := s.email.Held(r.Context(), ws)
	if err != nil {
		writeEmailErr(w, err)
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"items": list})
}

// heldMessage loads a held mail for a release or an ignore.
func (s *Server) heldMessage(w http.ResponseWriter, r *http.Request) (email.Message, bool) {
	m, err := s.email.HeldMessage(r.Context(), r.PathValue("id"))
	if errors.Is(err, sql.ErrNoRows) {
		writeErr(w, http.StatusNotFound, "not_found", "message not found")
		return m, false
	}
	if err != nil {
		writeEmailErr(w, err)
		return m, false
	}
	return m, true
}

// heldDecision returns the decision that held m, or false when no
// decision held it.
func (s *Server) heldDecision(ctx context.Context, m email.Message) (decisions.Decision, bool) {
	if m.DecisionID == "" {
		return decisions.Decision{}, false
	}
	d, err := s.decisions.Get(ctx, m.DecisionID)
	if err != nil || d.Status != decisions.StatusOK || d.Outcome != policies.EmailHold {
		return decisions.Decision{}, false
	}
	return d, true
}

func (s *Server) handleEmailRelease(w http.ResponseWriter, r *http.Request) {
	if personOnly(w, r, "only a person can release held mail") {
		return
	}
	var body struct {
		Scope string `json:"scope"`
	}
	if !decodeBody(w, r, &body) {
		return
	}
	scope := cmp.Or(r.URL.Query().Get("scope"), body.Scope, email.ReleaseOnce)
	m, ok := s.heldMessage(w, r)
	if !ok {
		return
	}
	entry, err := email.ContactEntry(scope, m.Sender)
	if err != nil {
		writeErr(w, http.StatusBadRequest, "validation", err.Error())
		return
	}
	d, risky := s.heldDecision(r.Context(), m)
	if risky && !confirmed(r) {
		writeErrDetails(w, http.StatusBadRequest, "validation", fmt.Sprintf(
			"The safety check found a risk in this mail: %s. Let %s read it? Repeat it with confirm=1 once the user agrees",
			strings.Join(d.Reasons, ", "), m.AgentName), map[string]any{"confirm_required": true, "reasons": d.Reasons, "agent": m.AgentName})
		return
	}
	if entry.Kind != "" {
		ws, err := s.ws.Get(r.Context(), m.WorkspaceID)
		if err == nil {
			err = s.addAgentContacts(r.Context(), ws, m.AgentName, []contacts.Entry{entry})
		}
		if err != nil {
			writeErr(w, http.StatusInternalServerError, "internal", err.Error())
			return
		}
	}
	out, err := s.email.Release(r.Context(), m.ID, scope)
	if err != nil {
		writeEmailErr(w, err)
		return
	}
	s.closeHeld(r.Context(), m, risky, decisions.FeedbackDisagree, "released")
	writeJSON(w, http.StatusOK, out)
}

func (s *Server) handleEmailIgnore(w http.ResponseWriter, r *http.Request) {
	if personOnly(w, r, "only a person can ignore held mail") {
		return
	}
	m, ok := s.heldMessage(w, r)
	if !ok {
		return
	}
	out, err := s.email.Ignore(r.Context(), m.ID)
	if err != nil {
		writeEmailErr(w, err)
		return
	}
	_, risky := s.heldDecision(r.Context(), m)
	s.closeHeld(r.Context(), m, risky, decisions.FeedbackAgree, "ignored")
	writeJSON(w, http.StatusOK, out)
}

// closeHeld resolves the inbox item of a held mail. When a decision held
// the mail, the choice of the user is feedback on that decision.
func (s *Server) closeHeld(ctx context.Context, m email.Message, decided bool, feedback, how string) {
	if err := s.alerts.ResolveSubject(ctx, "email/held/"+m.ID, how); err != nil {
		s.log.Warn("email.held.resolve", "id", m.ID, "err", err.Error())
	}
	if decided {
		if _, err := s.decisions.Feedback(ctx, m.DecisionID, feedback, how); err != nil {
			s.log.Warn("email.held.feedback", "id", m.ID, "err", err.Error())
		}
	}
}

// addAgentContacts adds entries to contacts of the agent. An entry that the
// list holds is skipped.
func (s *Server) addAgentContacts(ctx context.Context, ws *workspaces.Workspace, agent string, add []contacts.Entry) error {
	row, err := s.findAgentRow(ctx, ws.ID, agent)
	if err != nil {
		return err
	}
	j, err := job.ParseFile(row.Path)
	if err != nil {
		return err
	}
	next := j.ContactList.Add(add...)
	if len(next) == len(j.ContactList) {
		return nil
	}
	if err := job.MergePatchFrontmatter(row.Path, map[string]any{"contacts": next.Strings()}); err != nil {
		return fmt.Errorf("agent %s contacts: %w", agent, err)
	}
	return s.ws.RebuildIndex(ctx, ws)
}
