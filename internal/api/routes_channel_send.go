package api

import (
	"cmp"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"path"
	"slices"
	"strings"

	"github.com/trebi-ai/trebi/internal/channels"
	"github.com/trebi-ai/trebi/internal/connectors"
	"github.com/trebi-ai/trebi/internal/connectors/manifest"
	"github.com/trebi-ai/trebi/internal/connectors/protocol"
	"github.com/trebi-ai/trebi/internal/email"
	"github.com/trebi-ai/trebi/internal/files"
	"github.com/trebi-ai/trebi/internal/job"
	"github.com/trebi-ai/trebi/internal/request"
	"github.com/trebi-ai/trebi/internal/tools"
	"github.com/trebi-ai/trebi/internal/workspaces"
)

// callerOf maps the actor of a request to the sender that the contact gate
// checks. No actor and a paired phone are a person: no check.
func callerOf(actor tools.Actor, ok bool) *connectors.Caller {
	if !ok || actor.Kind == tools.ActorMobile {
		return nil
	}
	return &connectors.Caller{Sender: senderOf(actor), RunID: actor.RunID}
}

// refuseOutsideKit writes 403 when a run calls a connection that its kit
// does not name, or that its workspace cannot see.
func (s *Server) refuseOutsideKit(w http.ResponseWriter, r *http.Request, inst string) bool {
	a, ok := tools.ActorFrom(r.Context())
	if !ok || a.RunID == "" || (a.Kind != "agent" && a.Kind != "job") {
		return false
	}
	slug := s.connectors.SlugOf(inst)
	if s.runs.RunAccess(r.Context(), a.RunID).InKit(inst, slug) && s.connectors.ConnectionFor(inst, a.WorkspaceID) != "" {
		return false
	}
	writeForbidden(w, "the run has no access to this connection: "+slug+". Add "+slug+" to the connectors of the job or agent")
	return true
}

// sendActor checks the actor rules of a send in the workspace. It writes
// the refusal and returns false when the actor may not send.
func sendActor(w http.ResponseWriter, actor tools.Actor, ok bool, ws *workspaces.Workspace) bool {
	if !ok {
		return true
	}
	switch actor.Kind {
	case "agent", "job", "assistant":
		if actor.WorkspaceID != ws.ID {
			writeForbidden(w, actor.Kind+" may send only from its own workspace")
			return false
		}
	}
	if actor.Kind == "job" && job.OwnerOf(actor.Job) == "" {
		writeForbidden(w, "job "+actor.Job+" is not in an agent; move it to an agent to send messages")
		return false
	}
	return true
}

// channelFiles resolves the files of one send. A path reads a file inside
// the workspace; otherwise the content is base64.
func (s *Server) channelFiles(r *http.Request, ws *workspaces.Workspace, in []request.EmailFile) ([]channels.File, error) {
	if len(in) > email.MaxAttachments {
		return nil, fmt.Errorf("at most %d files", email.MaxAttachments)
	}
	out := make([]channels.File, 0, len(in))
	for _, f := range in {
		if f.Path == "" {
			data, err := base64.StdEncoding.DecodeString(f.Content)
			if err != nil {
				return nil, fmt.Errorf("file %q content is not valid base64", f.Name)
			}
			out = append(out, channels.File{Name: f.Name, Mime: f.Type, Content: data})
			continue
		}
		data, info, err := s.files.Read(r.Context(), ws.Path, f.Path)
		if errors.Is(err, files.ErrEscapesRoot) {
			return nil, errors.New("attachment path is outside the workspace")
		}
		if err != nil {
			return nil, fmt.Errorf("workspace file %s: %w", f.Path, err)
		}
		out = append(out, channels.File{Name: cmp.Or(f.Name, path.Base(info.Path)), Mime: f.Type, Content: data})
	}
	return out, nil
}

// handleConnectorSend sends one message through a connection. The contact
// gate checks a run, the assistant, and a remote client.
func (s *Server) handleConnectorSend(w http.ResponseWriter, r *http.Request) {
	var body struct {
		Workspace   string              `json:"workspace"`
		Room        string              `json:"room"`
		Person      string              `json:"person"`
		Thread      string              `json:"thread"`
		Text        string              `json:"text"`
		Format      string              `json:"format"`
		Attachments []request.EmailFile `json:"attachments"`
		Key         string              `json:"key"`
	}
	if err := json.NewDecoder(http.MaxBytesReader(w, r.Body, emailSendBodyCap)).Decode(&body); err != nil {
		writeErr(w, http.StatusBadRequest, "validation", err.Error())
		return
	}
	actor, hasActor := tools.ActorFrom(r.Context())
	ref := cmp.Or(body.Workspace, actor.WorkspaceID)
	if strings.TrimSpace(ref) == "" {
		writeErr(w, http.StatusBadRequest, "validation", "workspace is required")
		return
	}
	ws, ok := s.findWorkspace(r.Context(), w, ref)
	if !ok || !sendActor(w, actor, hasActor, ws) {
		return
	}
	if inst := s.connectors.IDOf(r.PathValue("ref")); inst != "" && s.refuseOutsideKit(w, r, inst) {
		return
	}
	attach, err := s.channelFiles(r, ws, body.Attachments)
	if err != nil {
		writeErr(w, http.StatusBadRequest, "validation", err.Error())
		return
	}
	res, err := s.channels.Send(r.Context(), channels.SendOpts{
		WorkspaceID: ws.ID, Connection: r.PathValue("ref"),
		Room: body.Room, Person: body.Person, Thread: body.Thread, Text: body.Text, Format: body.Format,
		Attachments: attach, RunID: actor.RunID, Key: body.Key, Caller: callerOf(actor, hasActor),
	})
	if err != nil {
		s.writeSendErr(w, r, ws, err)
		return
	}
	if res.Held {
		held := heldBody(res.OutboxID, res.InboxID, res.Outside)
		held["status"] = "held"
		writeJSON(w, http.StatusAccepted, held)
		return
	}
	resp := map[string]any{
		"outbox_id": res.OutboxID, "status": res.Status, "sent": res.Sent, "message_ids": nonNil(res.MessageIDs),
	}
	if res.Error != "" {
		resp["error"] = res.Error
	}
	writeJSON(w, http.StatusOK, resp)
}

// writeSendErr writes the error of a send. A refusal names the fix.
func (s *Server) writeSendErr(w http.ResponseWriter, r *http.Request, ws *workspaces.Workspace, err error) {
	var refused *connectors.RecipientError
	switch {
	case errors.As(err, &refused):
		f := s.newRecipientRefusal(ws, refused.Caller.Sender, refused.Caller.RunID, refused.Policy, refused.Outside)
		f.channel = true
		s.raiseRecipientRefusal(r.Context(), f)
		f.write(w)
	case errors.Is(err, channels.ErrNotChannel):
		writeErr(w, http.StatusBadRequest, "not_channel", err.Error())
	case errors.Is(err, channels.ErrFeature):
		writeErr(w, http.StatusBadRequest, "feature", err.Error())
	case errors.Is(err, channels.ErrInvalid):
		writeErr(w, http.StatusBadRequest, "validation", err.Error())
	default:
		if !s.writeConnectorErr(w, err) {
			writeErr(w, http.StatusInternalServerError, "internal", err.Error())
		}
	}
}

// handleConnectorHistory reads the messages of a room. The connection must
// have the history feature.
func (s *Server) handleConnectorHistory(w http.ResponseWriter, r *http.Request) {
	inst, err := s.connectionID(r)
	if err != nil {
		s.writeAnyConnectorErr(w, err)
		return
	}
	if s.refuseOutsideKit(w, r, inst) {
		return
	}
	if !slices.Contains(s.connectors.Features(inst), manifest.FeatureHistory) {
		writeErr(w, http.StatusBadRequest, "feature", s.connectors.SlugOf(inst)+" cannot read history")
		return
	}
	q := r.URL.Query()
	params := protocol.HistoryParams{Room: r.PathValue("room"), Thread: q.Get("thread"), Before: q.Get("before"), Limit: parseLimit(r)}
	var page protocol.EventPage
	if err := s.connectors.Call(r.Context(), inst, protocol.MethodMessagesHistory, params, &page); err != nil {
		s.writeAnyConnectorErr(w, err)
		return
	}
	resp := map[string]any{"id": inst, "events": nonNil(page.Events)}
	if page.Next != "" {
		resp["next_cursor"] = page.Next
	}
	writeJSON(w, http.StatusOK, resp)
}
