package api

import (
	"cmp"
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"time"

	agentwire "github.com/trebi-ai/agent-wire"
	"github.com/trebi-ai/trebi/internal/alerts"
	"github.com/trebi-ai/trebi/internal/chains"
	"github.com/trebi-ai/trebi/internal/connectors"
	"github.com/trebi-ai/trebi/internal/contacts"
	"github.com/trebi-ai/trebi/internal/conversations"
	"github.com/trebi-ai/trebi/internal/dispatch"
	"github.com/trebi-ai/trebi/internal/files"
	"github.com/trebi-ai/trebi/internal/folderenv"
	"github.com/trebi-ai/trebi/internal/harness"
	"github.com/trebi-ai/trebi/internal/job"
	"github.com/trebi-ai/trebi/internal/machines"
	"github.com/trebi-ai/trebi/internal/notify"
	"github.com/trebi-ai/trebi/internal/pauses"
	"github.com/trebi-ai/trebi/internal/pricing"
	"github.com/trebi-ai/trebi/internal/request"
	"github.com/trebi-ai/trebi/internal/runs"
	"github.com/trebi-ai/trebi/internal/schedule"
	"github.com/trebi-ai/trebi/internal/store"
	"github.com/trebi-ai/trebi/internal/tools"
	"github.com/trebi-ai/trebi/internal/workspaces"
	"gopkg.in/yaml.v3"
)

func (s *Server) routeAgents(mux *http.ServeMux) {
	mux.HandleFunc("GET /v1/agents", s.handleAgentsListAll)
	mux.HandleFunc("GET /v1/workspaces/{id}/agents", s.handleAgentsList)
	mux.HandleFunc("GET /v1/workspaces/{id}/agents/{name}", s.handleAgentGet)
	mux.HandleFunc("PUT /v1/workspaces/{id}/agents/{name}", s.handleAgentPut)
	mux.HandleFunc("PATCH /v1/workspaces/{id}/agents/{name}", s.handleAgentPatch)
	mux.HandleFunc("DELETE /v1/workspaces/{id}/agents/{name}", s.handleAgentDelete)
	mux.HandleFunc("POST /v1/workspaces/{id}/agents/{name}/rename", s.handleAgentRename)
	mux.HandleFunc("POST /v1/workspaces/{id}/agents/{name}/folders/rename", s.handleAgentFolderRename)
	mux.HandleFunc("POST /v1/workspaces/{id}/agents/{name}/ask", s.handleAgentAsk)
	mux.HandleFunc("POST /v1/workspaces/{id}/agents/{name}/handoff", s.handleAgentHandoff)
	mux.HandleFunc("POST /v1/workspaces/{id}/agents/{name}/escalate", s.handleAgentEscalate)
	mux.HandleFunc("POST /v1/workspaces/{id}/agents/{name}/wake", s.handleAgentWake)
	mux.HandleFunc("POST /v1/workspaces/{id}/agents/{name}/archive", s.handleAgentArchive)
	mux.HandleFunc("POST /v1/workspaces/{id}/agents/{name}/unarchive", s.handleAgentUnarchive)
	mux.HandleFunc("POST /v1/workspaces/{id}/agents/{name}/link", s.handleAgentLink)
	mux.HandleFunc("POST /v1/workspaces/{id}/agents/{name}/unlink", s.handleAgentUnlink)
	mux.HandleFunc("POST /v1/workspaces/{id}/agents/{name}/relink", s.handleAgentRelink)
	mux.HandleFunc("GET /v1/workspaces/{id}/agents/{name}/template", s.handleAgentTemplateGet)
	mux.HandleFunc("PATCH /v1/workspaces/{id}/agents/{name}/template", s.handleAgentTemplatePatch)
}

func (s *Server) handleAgentAsk(w http.ResponseWriter, r *http.Request) {
	s.agentHop(w, r, chains.KindAsk)
}

func (s *Server) handleAgentHandoff(w http.ResponseWriter, r *http.Request) {
	s.agentHop(w, r, chains.KindHandoff)
}

// agentHop sends an ask or a hand-off through the chains service.
func (s *Server) agentHop(w http.ResponseWriter, r *http.Request, kind chains.Kind) {
	ws, ok := s.pathWorkspace(w, r)
	if !ok {
		return
	}
	var body request.AgentAsk
	if err := json.NewDecoder(r.Body).Decode(&body); err != nil {
		writeErr(w, http.StatusBadRequest, "validation", err.Error())
		return
	}
	opts := chains.AskOpts{
		Workspace: ws.ID, To: r.PathValue("name"), Kind: kind,
		Text: body.Text, Context: body.Context, IdempotencyKey: body.IdempotencyKey,
	}
	if a, ok := tools.ActorFrom(r.Context()); ok {
		opts.Actor = &a
	}
	res, err := s.chains.Ask(r.Context(), opts)
	if err != nil {
		writeChainErr(w, err)
		return
	}
	code := http.StatusCreated
	switch {
	case res.Repeat:
		code = http.StatusOK
	case res.Held:
		code = http.StatusAccepted
	}
	if kind == chains.KindAsk && body.WaitMS > 0 && res.Hop.From.Kind != chains.EndAgent && !res.Held {
		res.Replies, err = s.chains.WaitReplies(r.Context(), res.Hop.ID, time.Duration(body.WaitMS)*time.Millisecond)
		if err != nil {
			writeErr(w, http.StatusInternalServerError, "internal", err.Error())
			return
		}
	}
	writeJSON(w, code, res)
}

type agentEscalateRequest struct {
	To     string `json:"to"`
	Reason string `json:"reason"`
	RunID  string `json:"run_id"`
}

func (s *Server) handleAgentEscalate(w http.ResponseWriter, r *http.Request) {
	ws, ok := s.pathWorkspace(w, r)
	if !ok {
		return
	}
	var body agentEscalateRequest
	if err := json.NewDecoder(r.Body).Decode(&body); err != nil {
		writeErr(w, http.StatusBadRequest, "validation", err.Error())
		return
	}
	row, err := s.findAgentRow(r.Context(), ws.ID, r.PathValue("name"))
	if err != nil {
		writeResolveErr(w, err, "agent")
		return
	}
	if scope, agent := scopeFrom(r.Context()); !agent || scope.agentID != row.ID {
		writeForbidden(w, "only the named agent caller may escalate")
		return
	}
	if row.Archived() {
		writeErr(w, http.StatusConflict, "archived", "Unarchive this agent first.")
		return
	}
	if body.Reason == "" {
		writeErr(w, http.StatusBadRequest, "validation", "reason required")
		return
	}
	switch body.To {
	case "operator":
		if _, err := s.alerts.Raise(r.Context(), alerts.RaiseOpts{
			Kind: alerts.KindAgentEscalation, WorkspaceID: ws.ID, JobName: row.Name,
			RunID: body.RunID, Body: body.Reason, For: alerts.For{Agent: row.Name},
			Hint: "Ask the agent for more detail, or do the work yourself.",
		}); err != nil {
			writeErr(w, http.StatusInternalServerError, "internal", err.Error())
			return
		}
	case "assistant":
		assistantConvs, err := s.conv.List(r.Context(), conversations.ListOpts{Workspace: ws.ID, Limit: 1})
		if err != nil {
			writeErr(w, http.StatusInternalServerError, "internal", err.Error())
			return
		}
		assistantID := ""
		if len(assistantConvs) > 0 {
			assistantID = assistantConvs[0].ID
		}
		if _, err := s.conv.Ask(r.Context(), conversations.AskOpts{
			Workspace: ws.ID, Text: "Agent " + row.Name + " escalated:\n\n" + body.Reason,
			Address: conversations.Address{Connector: conversations.ChannelAgent, Room: "assistant:" + assistantID},
		}); err != nil {
			s.log.Error("assistant escalation ask failed", "error", err)
			s.convErr(w, err, "conversation error")
			return
		}
	default:
		writeErr(w, http.StatusBadRequest, "validation", "to must be operator or assistant")
		return
	}
	_, _ = s.st.Append(r.Context(), store.BusEvent{
		Topic: "agent.escalated", Entity: "agent", EntityID: row.ID, Action: "escalated",
		Attrs: map[string]string{"workspace": ws.ID, "agent_id": row.ID, "agent_name": row.Name, "to": body.To},
	})
	writeJSON(w, http.StatusAccepted, map[string]any{"escalated": true, "to": body.To})
}

func (s *Server) handleAgentsList(w http.ResponseWriter, r *http.Request) {
	ws, ok := s.pathWorkspace(w, r)
	if !ok {
		return
	}
	view, ok := parseArchivedView(r.URL.Query().Get("archived"))
	if !ok {
		writeErr(w, http.StatusBadRequest, "validation", errArchivedValue)
		return
	}
	seen, ok := s.viewFor(w, r)
	if !ok {
		return
	}
	rows, err := s.ws.ListJobs(r.Context(), ws.ID)
	if err != nil {
		writeErr(w, http.StatusInternalServerError, "internal", err.Error())
		return
	}
	owned := ownedJobNames(rows)
	list := make([]agentPayload, 0, 4)
	for _, row := range rows {
		if row.Kind != "agent" || !seen.agent(row) {
			continue
		}
		list = append(list, s.buildAgentPayload(r.Context(), row, owned[row.Name], false))
	}
	list = filterAgentsFor(list, r.URL.Query().Get("for"))
	list, counts := view.apply(list)
	s.setAgentListMetadata(r.Context(), ws.ID, rows, list, true)
	s.setAgentMember(r, ws.ID, list)
	writeJSON(w, http.StatusOK, map[string]any{"agents": list, "counts": counts})
}

func (s *Server) handleAgentsListAll(w http.ResponseWriter, r *http.Request) {
	view, ok := parseArchivedView(r.URL.Query().Get("archived"))
	if !ok {
		writeErr(w, http.StatusBadRequest, "validation", errArchivedValue)
		return
	}
	want := strings.TrimSpace(r.URL.Query().Get("workspace"))
	var wsFilter *workspaces.Workspace
	if want != "" {
		ws, ok := s.findWorkspace(r.Context(), w, want)
		if !ok {
			return
		}
		wsFilter = ws
	}
	all, err := s.ws.List(r.Context())
	if err != nil {
		writeErr(w, http.StatusInternalServerError, "internal", err.Error())
		return
	}
	seen, ok := s.viewFor(w, r)
	if !ok {
		return
	}
	list := []agentPayload{}
	var counts archiveCounts
	for i := range all {
		if wsFilter != nil && all[i].ID != wsFilter.ID {
			continue
		}
		rows, err := s.ws.ListJobs(r.Context(), all[i].ID)
		if err != nil {
			continue
		}
		owned := ownedJobNames(rows)
		base := len(list)
		for _, row := range rows {
			if row.Kind != "agent" || !seen.agent(row) {
				continue
			}
			list = append(list, s.buildAgentPayload(r.Context(), row, owned[row.Name], false))
		}
		list = append(list[:base], filterAgentsFor(list[base:], r.URL.Query().Get("for"))...)
		page, c := view.apply(list[base:])
		counts.Current += c.Current
		counts.Archived += c.Archived
		list = append(list[:base], page...)
		s.setAgentListMetadata(r.Context(), all[i].ID, rows, list[base:], true)
		s.setAgentMember(r, all[i].ID, list[base:])
	}
	writeJSON(w, http.StatusOK, map[string]any{"agents": list, "counts": counts})
}

func (s *Server) handleAgentGet(w http.ResponseWriter, r *http.Request) {
	ws, ok := s.pathWorkspace(w, r)
	if !ok {
		return
	}
	row, err := s.findAgentRow(r.Context(), ws.ID, r.PathValue("name"))
	if err != nil {
		writeResolveErr(w, err, "agent")
		return
	}
	rows, err := s.ws.ListJobs(r.Context(), ws.ID)
	if err != nil {
		writeErr(w, http.StatusInternalServerError, "internal", err.Error())
		return
	}
	p := s.buildAgentPayload(r.Context(), row, ownedJobNames(rows)[row.Name], true)
	if j, err := s.ws.Load(r.Context(), row); err == nil && j != nil {
		sum := j.FolderEnvSummary(j.OwnerKit())
		p.FolderEnv = &sum
		p.Readiness = s.readiness(r.Context(), ws.ID, j, j.OwnerKit())
		p.Sends, _ = s.connectors.SendPaths(r.Context(), ws.ID, j.OwnerKit(), nil)
		choice := j.Choice(nil)
		p.Backup, p.ResolvedBackup, p.BackupSource = j.Backup, &choice.Backup, choice.BackupSource
		if j.Link != nil {
			p.ResolvedHarness, p.HarnessSource = choice.Harness, choice.HarnessSource
			p.ResolvedModel, p.ModelSource = choice.Model, choice.ModelSource
			p.ResolvedEffort, p.EffortSource = choice.Effort, choice.EffortSource
			p.KitSource = j.OwnerKit().Source
		}
		p.RunsOnNow = s.runsOnNow(r.Context(), ws.ID, row.ID, dispatch.KindAgent, j, nil)
	}
	routes := s.targetRoutes(r.Context(), ws.ID, row.Name)
	p.Routes = &routes
	one := []agentPayload{p}
	s.setAgentListMetadata(r.Context(), ws.ID, rows, one, false)
	s.setAgentMember(r, ws.ID, one)
	p = one[0]
	setETagHash(w, p.Hash)
	writeJSON(w, http.StatusOK, p)
}

// setAgentMember marks the agents of a workspace where the caller is a member.
func (s *Server) setAgentMember(r *http.Request, wsID string, list []agentPayload) {
	member := s.memberIn(r, wsID)
	for i := range list {
		list[i].Member = member
	}
}

// setAgentEmail fills the masked subaddress when the workspace has an
// address. A channel error never fails the payload.
func (s *Server) setAgentEmail(ctx context.Context, p *agentPayload, wsID string) {
	addr, err := s.email.AgentAddress(ctx, wsID, p.Name)
	if err != nil {
		return
	}
	p.EmailAddress = addr
}

// handleAgentPut is the agent upsert. A new folder creates the agent and
// seeds MEMORY.md when memory is on; an existing AGENT.md takes a full
// replace behind If-Match.
func (s *Server) handleAgentPut(w http.ResponseWriter, r *http.Request) {
	ws, ok := s.pathWorkspace(w, r)
	if !ok {
		return
	}
	name := r.PathValue("name")
	if msg := job.NewAgentNameFault(name); msg != "" {
		writeErr(w, http.StatusBadRequest, "validation", msg)
		return
	}
	var body agentPutRequest
	if err := json.NewDecoder(r.Body).Decode(&body); err != nil && err != io.EOF {
		writeErr(w, http.StatusBadRequest, "validation", err.Error())
		return
	}
	if body.Template != nil || body.Inputs != nil {
		writeErrDetails(w, http.StatusBadRequest, "validation", "use POST …/link to make an agent from a template", map[string]any{"field": "template"})
		return
	}
	if body.Contact != nil {
		writeErrDetails(w, http.StatusBadRequest, "validation", "contact is removed: each person gets an alert by their own order", map[string]any{"field": "contact"})
		return
	}
	if _, _, err := notify.ParseAlerts(body.Alerts); err != nil {
		writeErrDetails(w, http.StatusBadRequest, "validation", err.Error(), map[string]any{"field": "alerts"})
		return
	}
	list, err := contacts.Parse(body.Contacts)
	if err != nil {
		writeErrDetails(w, http.StatusBadRequest, "validation", err.Error(), map[string]any{"field": "contacts"})
		return
	}
	if body.Contacts != nil {
		body.Contacts = list.Strings()
	}
	other, err := contacts.ParseOther(body.ContactsOther)
	if err != nil {
		writeErrDetails(w, http.StatusBadRequest, "validation", err.Error(), map[string]any{"field": "contacts_other"})
		return
	}
	rel := job.Dir(name) + "/AGENT.md"
	exists := true
	if _, err := s.files.Stat(r.Context(), ws.Path, rel); err != nil {
		if !errors.Is(err, files.ErrNotFound) {
			writeFilesErr(w, err)
			return
		}
		exists = false
	}
	if scope, ok := scopeFrom(r.Context()); ok && name != scope.agent {
		writeForbidden(w, "agent may change only itself")
		return
	}
	md, err := body.markdown()
	if err != nil {
		writeErr(w, http.StatusBadRequest, "validation", err.Error())
		return
	}
	if md == "" && exists {
		writeErr(w, http.StatusBadRequest, "validation", "content required; refusing empty full-replace")
		return
	}
	if md == "" {
		// Structured identity fields seed a new agent only. Replacing an
		// existing agent requires complete content.
		if !exists {
			md = seededAgentMarkdown(name, body.Title, body.Description, body.Contacts, other)
		}
	}
	if !exists {
		parsed, _ := job.ParseBytes(rel, []byte(md))
		desc := ""
		if parsed != nil {
			desc = parsed.Description
		}
		if err := job.CheckAgentDescription(desc); err != nil {
			writeErrDetails(w, http.StatusBadRequest, "validation", err.Error(), map[string]any{"field": "description"})
			return
		}
	}
	// An agent never rewrites its own behavior document. The full-replace
	// request is a proposal; other callers continue through direct file IO.
	if _, agent := scopeFrom(r.Context()); agent {
		s.proposeAgentMarkdown(ws, rel, []byte(md), w, r)
		return
	}
	prevArchived := ""
	if exists {
		if prev, _ := job.ParseFile(filepath.Join(ws.Path, filepath.FromSlash(rel))); prev != nil {
			prevArchived = prev.ArchivedAt
		}
	}
	info, _, err := s.files.Write(r.Context(), ws.Path, rel, []byte(md), ifMatchHeader(r))
	if err != nil {
		writeFilesErr(w, err)
		return
	}
	if err := job.KeepArchived(filepath.Join(ws.Path, filepath.FromSlash(rel)), prevArchived); err != nil {
		writeErr(w, http.StatusInternalServerError, "internal", err.Error())
		return
	}
	if info, err = s.files.Stat(r.Context(), ws.Path, rel); err != nil {
		writeFilesErr(w, err)
		return
	}
	_ = s.ws.RebuildIndex(r.Context(), ws)
	setETagHash(w, info.Hash)
	if !exists && agentMemoryOn(md) {
		s.seedAgentMemory(r.Context(), ws, name)
	}
	code := http.StatusOK
	if !exists {
		code = http.StatusCreated
	}
	writeJSON(w, code, map[string]any{
		"name": name,
		"path": filepath.Join(ws.Path, filepath.FromSlash(rel)), "hash": info.Hash,
	})
}

// renderPatchedMarkdown applies a JSON merge patch to an agent document
// in memory and returns the next bytes plus the base hash. It supports the
// complete AGENT.md identity/trust/spend surface, unlike job scalar patching.
func renderPatchedMarkdown(path string, body map[string]any) ([]byte, string, error) {
	data, err := os.ReadFile(path)
	if err != nil {
		return nil, "", err
	}
	if _, ok := body["archived_at"]; ok {
		return nil, "", errors.New("archived_at is not patchable; use archive or unarchive")
	}
	text := string(data)
	var fm map[string]any
	rest := text
	if strings.HasPrefix(text, "---\n") {
		end := strings.Index(text[4:], "\n---")
		if end < 0 {
			return nil, "", fmt.Errorf("agent frontmatter is not terminated")
		}
		if err := yaml.Unmarshal([]byte(text[4:4+end]), &fm); err != nil {
			return nil, "", fmt.Errorf("parsing frontmatter: %w", err)
		}
		rest = text[4+end+4:]
	} else {
		fm = map[string]any{}
	}
	for key, value := range body {
		if value == nil {
			delete(fm, key)
		} else {
			fm[key] = value
		}
	}
	var out strings.Builder
	out.WriteString("---\n")
	yb, err := yaml.Marshal(fm)
	if err != nil {
		return nil, "", err
	}
	out.Write(yb)
	out.WriteString("---\n")
	out.WriteString(rest)
	return []byte(out.String()), job.ContentHash(data), nil
}

func (s *Server) handleAgentPatch(w http.ResponseWriter, r *http.Request) {
	ws, ok := s.pathWorkspace(w, r)
	if !ok {
		return
	}
	row, err := s.findAgentRow(r.Context(), ws.ID, r.PathValue("name"))
	if err != nil {
		writeResolveErr(w, err, "agent")
		return
	}
	rel, err := workspaceRel(ws.Path, row.Path)
	if err != nil {
		writeErr(w, http.StatusInternalServerError, "internal", err.Error())
		return
	}
	var body map[string]any
	if err := json.NewDecoder(r.Body).Decode(&body); err != nil {
		writeErr(w, http.StatusBadRequest, "validation", err.Error())
		return
	}
	if scope, agent := scopeFrom(r.Context()); agent {
		if row.ID != scope.agentID {
			writeForbidden(w, "agent may change only itself")
			return
		}
		if err := job.CheckAgentPatch(body); err != nil {
			writeErr(w, http.StatusBadRequest, "validation", err.Error())
			return
		}
		next, _, err := renderPatchedMarkdown(row.Path, body)
		if err != nil {
			writeErr(w, http.StatusBadRequest, "validation", err.Error())
			return
		}
		s.proposeAgentMarkdown(ws, rel, next, w, r)
		return
	}
	hash, ok := s.patchIndexedMarkdown(w, r, ws, row.Path, rel, body)
	if !ok {
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{
		"name":    row.Name,
		"patched": true, "hash": hash,
	})
}

func (s *Server) handleAgentDelete(w http.ResponseWriter, r *http.Request) {
	if rejectAnyAgentScope(w, r) {
		return
	}
	ws, ok := s.pathWorkspace(w, r)
	if !ok {
		return
	}
	row, err := s.findAgentRow(r.Context(), ws.ID, r.PathValue("name"))
	if err != nil {
		writeResolveErr(w, err, "agent")
		return
	}
	rel, err := workspaceRel(ws.Path, row.Path)
	if err != nil {
		writeErr(w, http.StatusInternalServerError, "internal", err.Error())
		return
	}
	d, ok := s.agentDeletePlan(w, r, ws, row)
	if !ok {
		return
	}
	refs, err := s.ws.RouteRefs(r.Context(), ws.ID, []string{d.short})
	if err != nil {
		writeErr(w, http.StatusInternalServerError, "internal", err.Error())
		return
	}
	if d.to.ID != "" {
		refs = refs.Exact(d.short)
	}
	if !confirmed(r) {
		writeConfirmRoutes(w, d.describe(), d.short, refs)
		return
	}
	if !s.requireIfMatch(w, r, ws.Path, rel) {
		return
	}
	s.deleteWithRoutes(w, r, ws.ID, refs, func(w http.ResponseWriter) {
		moved, ok := s.moveAgentJobs(w, r, ws, d)
		if !ok {
			return
		}
		n, ok := s.purgeFolder(w, r, ws, filepath.Dir(row.Path))
		if !ok {
			return
		}
		writeJSON(w, http.StatusOK, map[string]any{
			"deleted": d.short, "moved": moved,
			"purged": len(d.jobs) > 0 && d.to.ID == "", "files_removed": n,
		})
	})
}

// agentDelete is a checked agent delete: the jobs of the agent and the
// agent that gets them (empty when the jobs go with the agent).
type agentDelete struct {
	short string
	jobs  []workspaces.JobRow
	to    workspaces.JobRow
}

// agentDeletePlan reads move_jobs_to and purge. An agent with jobs needs
// one of the two choices.
func (s *Server) agentDeletePlan(w http.ResponseWriter, r *http.Request, ws *workspaces.Workspace, row workspaces.JobRow) (agentDelete, bool) {
	d := agentDelete{short: row.Name}
	moveTo := strings.TrimSpace(r.URL.Query().Get("move_jobs_to"))
	purge := r.URL.Query().Get("purge") == "1"
	if moveTo != "" && purge {
		writeErr(w, http.StatusBadRequest, "validation", "use move_jobs_to or purge, not both")
		return d, false
	}
	rows, err := s.ws.ListJobs(r.Context(), ws.ID)
	if err != nil {
		writeErr(w, http.StatusInternalServerError, "internal", err.Error())
		return d, false
	}
	for _, j := range rows {
		if j.Kind == "job" && job.OwnerOf(j.Name) == row.Name {
			d.jobs = append(d.jobs, j)
		}
	}
	if moveTo != "" {
		if moveTo == d.short {
			writeErr(w, http.StatusBadRequest, "validation", "move_jobs_to names the agent that you delete")
			return d, false
		}
		if d.to, err = s.findAgentRow(r.Context(), ws.ID, moveTo); err != nil {
			writeResolveErr(w, err, "agent")
			return d, false
		}
	}
	if len(d.jobs) > 0 && moveTo == "" && !purge {
		writeErrDetails(w, http.StatusConflict, "conflict",
			fmt.Sprintf("agent %s has %d jobs: move them to another agent or delete them with the agent", d.short, len(d.jobs)),
			map[string]any{"jobs": len(d.jobs)})
		return d, false
	}
	return d, true
}

func (d agentDelete) describe() string {
	switch {
	case len(d.jobs) == 0:
		return "deletes agent " + d.short + " and its folder"
	case d.to.ID != "":
		return fmt.Sprintf("moves the %d jobs of agent %s to %s, then deletes agent %s and its folder",
			len(d.jobs), d.short, d.to.Name, d.short)
	default:
		return fmt.Sprintf("deletes agent %s and its %d jobs; run rows stay", d.short, len(d.jobs))
	}
}

// movedJob is one entry of the moved list of an agent delete.
type movedJob struct {
	From string `json:"from"`
	To   string `json:"to"`
}

// moveAgentJobs moves each job of the agent to d.to with its folder. The
// first failure stops the delete; the jobs moved before it stay moved.
func (s *Server) moveAgentJobs(w http.ResponseWriter, r *http.Request, ws *workspaces.Workspace, d agentDelete) ([]movedJob, bool) {
	out := []movedJob{}
	if d.to.ID == "" {
		return out, true
	}
	to := d.to.Name
	for _, j := range d.jobs {
		folder := j.Folder
		res, moved, err := s.ws.MoveJob(r.Context(), ws.ID, j.Name, workspaces.JobMove{Agent: &to, Folder: &folder})
		if err != nil {
			code, status := http.StatusInternalServerError, "internal"
			if errors.Is(err, workspaces.ErrLiveRun) || errors.Is(err, workspaces.ErrExists) {
				code, status = http.StatusConflict, "conflict"
			}
			writeErrDetails(w, code, status, fmt.Sprintf("move job %s: %v; agent %s is not deleted", j.Name, err, d.short),
				map[string]any{"job": j.Name, "moved": out})
			return nil, false
		}
		s.recomputeMoved(r.Context(), ws.ID, moved)
		out = append(out, movedJob{From: res.From, To: res.To})
	}
	return out, true
}

func (s *Server) handleAgentWake(w http.ResponseWriter, r *http.Request) {
	if scope, ok := scopeFrom(r.Context()); ok && r.PathValue("name") != scope.agent {
		writeForbidden(w, "agent may wake only itself")
		return
	}
	wsID := r.PathValue("id")
	var body runCreateRequest
	if err := json.NewDecoder(r.Body).Decode(&body); err != nil && err != io.EOF {
		writeErr(w, http.StatusBadRequest, "validation", err.Error())
		return
	}
	row, err := s.findAgentRow(r.Context(), wsID, r.PathValue("name"))
	if err != nil {
		writeResolveErr(w, err, "agent")
		return
	}
	// Agent lane: keep client prompt_override/inputs, pin identity fields.
	body.Job = row.Name
	body.Workspace = wsID
	body.Kind = "agent"
	if body.Reason == "" {
		body.Reason = string(runs.ReasonManual)
	}
	s.createRun(w, r, body)
}

type agentRenameRequest struct {
	To string `json:"to"`
}

// handleAgentRename is the one identity-changing operation. The folder and
// every stored job reference move together (plan C.2).
func (s *Server) handleAgentRename(w http.ResponseWriter, r *http.Request) {
	if rejectAnyAgentScope(w, r) {
		return
	}
	ws, ok := s.pathWorkspace(w, r)
	if !ok {
		return
	}
	var body agentRenameRequest
	if err := json.NewDecoder(r.Body).Decode(&body); err != nil {
		writeErr(w, http.StatusBadRequest, "validation", err.Error())
		return
	}
	body.To = strings.TrimSpace(body.To)
	if msg := job.NewAgentNameFault(body.To); msg != "" {
		writeErr(w, http.StatusBadRequest, "validation", msg)
		return
	}
	fromShort := r.PathValue("name")
	row, err := s.findAgentRow(r.Context(), ws.ID, fromShort)
	if err != nil {
		writeResolveErr(w, err, "agent")
		return
	}
	live, err := s.runs.HasLiveJobs(r.Context(), ws.ID, row.ID)
	if err != nil {
		writeErr(w, http.StatusInternalServerError, "internal", err.Error())
		return
	}
	if live {
		writeErr(w, http.StatusConflict, "conflict", "agent has a live run")
		return
	}
	askers, err := s.agentAskers(r.Context(), ws.ID, fromShort)
	if err != nil {
		writeErr(w, http.StatusInternalServerError, "internal", err.Error())
		return
	}
	email := ""
	if s.email != nil {
		email, _ = s.email.AgentAddress(r.Context(), ws.ID, body.To) // a channel error never fails the rename
	}
	reply := agentRenamed{
		Renamed: true, From: fromShort, To: body.To,
		Askers: askers, EmailAddress: email,
	}
	if r.URL.Query().Get("dry_run") == "1" {
		if fromShort == body.To {
			writeErr(w, http.StatusConflict, "conflict", "An agent with this name exists")
			return
		}
		if _, err := s.findAgentRow(r.Context(), ws.ID, body.To); err == nil {
			writeErr(w, http.StatusConflict, "conflict", "An agent with this name exists")
			return
		}
		reply.Renamed = false
		reply.DryRun = true
		writeJSON(w, http.StatusOK, reply)
		return
	}
	moved, err := s.ws.RenameAgent(r.Context(), ws.ID, fromShort, body.To)
	if err != nil {
		if errors.Is(err, workspaces.ErrExists) {
			writeErr(w, http.StatusConflict, "conflict", "An agent with this name exists")
			return
		}
		writeRenameErr(w, err, "agent")
		return
	}
	s.recomputeMoved(r.Context(), ws.ID, moved)
	writeJSON(w, http.StatusOK, reply)
}

type folderRenameRequest struct {
	From string `json:"from"`
	To   string `json:"to"`
}

// handleAgentFolderRename changes the folder of each job of the agent in
// one folder. To "" takes those jobs out of the folder.
func (s *Server) handleAgentFolderRename(w http.ResponseWriter, r *http.Request) {
	ws, ok := s.pathWorkspace(w, r)
	if !ok {
		return
	}
	name := r.PathValue("name")
	if scope, scoped := scopeFrom(r.Context()); scoped && (scope.workspaceID != ws.ID || scope.agent != name) {
		writeForbidden(w, "agent may change only jobs owned by "+scope.agent)
		return
	}
	var body folderRenameRequest
	if err := json.NewDecoder(r.Body).Decode(&body); err != nil {
		writeErr(w, http.StatusBadRequest, "validation", err.Error())
		return
	}
	if _, err := job.NormalizeFolder(body.To); err != nil {
		writeErr(w, http.StatusBadRequest, "validation", err.Error())
		return
	}
	if strings.TrimSpace(body.From) == "" {
		writeErr(w, http.StatusBadRequest, "validation", "from is required")
		return
	}
	res, err := s.ws.RenameFolder(r.Context(), ws.ID, name, body.From, body.To)
	switch {
	case errors.Is(err, workspaces.ErrNoAgent):
		writeErr(w, http.StatusNotFound, "not_found", "agent not found")
	case errors.Is(err, workspaces.ErrNotFound):
		writeErr(w, http.StatusNotFound, "not_found", "no job of "+name+" is in folder "+body.From)
	case err != nil:
		writeErr(w, http.StatusInternalServerError, "internal", err.Error())
	default:
		writeJSON(w, http.StatusOK, res)
	}
}

// agentRenamed is the reply of an agent rename. Askers are the agents whose
// team.can_ask lists the old name; the rename does not rewrite them.
type agentRenamed struct {
	Renamed      bool     `json:"renamed"`
	DryRun       bool     `json:"dry_run,omitempty"`
	From         string   `json:"from"`
	To           string   `json:"to"`
	Askers       []string `json:"askers"`
	EmailAddress string   `json:"email_address"`
}

// agentAskers returns the short names of the agents whose team.can_ask
// lists name.
func (s *Server) agentAskers(ctx context.Context, wsID, name string) ([]string, error) {
	rows, err := s.ws.ListJobs(ctx, wsID)
	if err != nil {
		return nil, err
	}
	out := []string{}
	for _, row := range rows {
		if row.Kind != "agent" {
			continue
		}
		j, _ := job.ParseFile(row.Path)
		if j != nil && j.Team != nil && slices.Contains(j.Team.CanAsk, name) {
			out = append(out, row.Name)
		}
	}
	return out, nil
}

// agentPayload is the agent wire shape: the job show fields plus memory,
// disabled, and the owned job list (Part H).
type agentPayload struct {
	ID                string              `json:"id"`
	Name              string              `json:"name"`
	WorkspaceID       string              `json:"workspace_id"`
	Path              string              `json:"path"`
	Harness           string              `json:"harness"`
	Model             string              `json:"model,omitempty"`
	Effort            string              `json:"effort,omitempty"`
	Active            bool                `json:"active"`
	Disabled          bool                `json:"disabled"`
	Hash              string              `json:"hash"`
	ParseError        string              `json:"parse_error,omitempty"`
	Prompt            string              `json:"prompt"`
	Description       string              `json:"description"`
	Title             string              `json:"title,omitempty"`
	Team              agentTeam           `json:"team"`
	Contacts          []string            `json:"contacts"`
	ContactsOther     string              `json:"contacts_other"`
	Status            string              `json:"status"`
	ArchivedAt        string              `json:"archived_at"`
	HeldBy            *pauses.Hold        `json:"held_by,omitempty"`
	LastRun           *runs.RunSummary    `json:"last_run,omitempty"`
	NextRunAt         *time.Time          `json:"next_run_at,omitempty"`
	Tokens30d         pricing.TokenTotals `json:"tokens_30d"`
	OpenItems         int                 `json:"open_items"`
	OpenConversations int                 `json:"open_conversations"`
	Budget            *agentBudget        `json:"budget,omitempty"`
	Kit               *job.KitYAML        `json:"kit,omitempty"`
	// Template is the link of a linked agent. UnlinkedFrom is the origin of
	// an unlinked copy. Notes is the body of a linked file.
	Link         string            `json:"link"`
	Template     *job.LinkView     `json:"template,omitempty"`
	UnlinkedFrom *job.UnlinkedFrom `json:"unlinked_from,omitempty"`
	Notes        string            `json:"notes,omitempty"`
	// ResolvedHarness, HarnessSource, the model and effort pairs, and
	// KitSource name where the values of a linked agent come from; the single
	// GET fills them.
	ResolvedHarness string            `json:"resolved_harness,omitempty"`
	HarnessSource   string            `json:"harness_source,omitempty"`
	ResolvedModel   string            `json:"resolved_model,omitempty"`
	ModelSource     string            `json:"model_source,omitempty"`
	ResolvedEffort  string            `json:"resolved_effort,omitempty"`
	EffortSource    string            `json:"effort_source,omitempty"`
	KitSource       map[string]string `json:"kit_source,omitempty"`
	// Backup is the own setting of the agent; the single GET fills it with
	// ResolvedBackup, BackupSource, and RunsOnNow.
	Backup         *bool      `json:"backup,omitempty"`
	ResolvedBackup *bool      `json:"resolved_backup,omitempty"`
	BackupSource   string     `json:"backup_source,omitempty"`
	RunsOnNow      *runsOnNow `json:"runs_on_now,omitempty"`
	// PowerAvailable tells that a chat can use a stronger model.
	PowerAvailable bool `json:"power_available,omitempty"`
	// Limits is what is left on the harness that answers now.
	Limits *agentLimits `json:"limits,omitempty"`
	// NotifyAnswers is the switch of the caller for the answers of the agent.
	NotifyAnswers bool `json:"notify_answers"`
	// ChatPower starts a new chat of the app with Power on. It is always
	// present, so an app can tell an older machine.
	ChatPower bool `json:"chat_power"`
	// Member tells that the caller is a member, not an admin, of the workspace.
	Member bool `json:"member,omitempty"`
	choice job.HarnessChoice
	// Sends lists the connections that can message people and their send
	// mode; the single GET fills it.
	Sends []connectors.SendPath `json:"sends,omitempty"`
	// FolderEnv is the working dir .env; the single GET fills it.
	FolderEnv *folderenv.Summary `json:"folder_env,omitempty"`
	// Readiness is what the agent needs on its machine; the single GET fills it.
	Readiness []machines.Item `json:"readiness,omitempty"`
	Report    *job.ReportYAML `json:"report,omitempty"`
	Memory    bool            `json:"memory"`
	Triggers  []job.Trigger   `json:"triggers"`
	// Routes lists the routes that send messages to this agent; the single GET fills it.
	Routes   *[]map[string]any `json:"routes,omitempty"`
	Session  job.SessionYAML   `json:"session"`
	JobCount int               `json:"job_count"`
	Jobs     []string          `json:"jobs,omitempty"` // names, list/show only
	// RecentRuns backs the card sparkline: the last 20 runs of this
	// agent, oldest first. The list path fills it; the single GET
	// leaves it empty.
	RecentRuns []runs.RecentRun `json:"recent_runs"`
	// Runs7d and Ok7d count the runs of this agent that started in the
	// last 7 days. Ok7d counts the effective status.
	Runs7d   int    `json:"runs_7d"`
	Ok7d     int    `json:"ok_7d"`
	Markdown string `json:"markdown,omitempty"`
	MTime    string `json:"mtime,omitempty"`
	// EmailAddress is the agent's masked subaddress, set when the channel
	// is live for the workspace.
	EmailAddress string `json:"email_address,omitempty"`
}

// agentTeam is the team key of AGENT.md. A null can_ask is every agent of
// the workspace.
type agentTeam struct {
	CanAsk []string `json:"can_ask"`
	Chains bool     `json:"chains"`
}

type agentBudget struct {
	MonthlyUSD float64 `json:"monthly_usd"`
	SpentUSD   float64 `json:"spent_usd"`
	State      string  `json:"state"`
}

// recentRunCap bounds the sparkline: the last 20 runs per agent.
const recentRunCap = 20

// buildAgentPayload reads the AGENT.md once. withDocs adds markdown, mtime,
// and the full-content hash; the list shape uses the index hash.
func (s *Server) buildAgentPayload(ctx context.Context, row workspaces.JobRow, jobs []string, withDocs bool) agentPayload {
	p := agentPayload{
		ID: row.ID, Name: row.Name,
		WorkspaceID: row.WorkspaceID, Path: row.Path, ArchivedAt: row.ArchivedAt,
		Harness: row.Harness, Active: row.Active, Hash: row.Hash,
		Triggers: []job.Trigger{}, JobCount: len(jobs), Jobs: jobs,
		Team: agentTeam{Chains: true},
	}
	var j *job.Job
	if withDocs {
		doc, err := s.readIndexedDoc(ctx, row)
		if err != nil {
			p.ParseError = job.JoinParseError(row.ParseError, err.Error())
			return p
		}
		j = doc.Job
		p.Hash = doc.Hash
		p.MTime = doc.MTime
		p.Markdown = string(doc.Data)
	} else {
		parsed, err := s.ws.Load(ctx, row)
		if err != nil && parsed == nil {
			p.ParseError = job.JoinParseError(row.ParseError, err.Error())
			return p
		}
		j = parsed
	}
	if j != nil {
		p.Harness = j.Harness
		p.Model = j.Model
		p.Effort = j.Effort
		p.Active = !j.Disabled
		p.Disabled = j.Disabled
		p.choice = j.Choice(nil)
		// Layout errors live only on the index row; keep them beside the
		// live parse result so a broken layout stays visible.
		p.ParseError = job.JoinParseError(row.ParseError, j.ParseError)
		p.Prompt = j.Prompt
		p.Description = j.Description
		p.Team = agentTeam{Chains: j.Team.InChains()}
		if j.Team != nil {
			p.Team.CanAsk = j.Team.CanAsk
		}
		p.Title = j.Title
		if p.Title == "" {
			p.Title = p.Name
		}
		p.Contacts = j.Contacts
		p.ContactsOther = string(j.ContactsOther)
		p.Kit = j.Kit
		p.Link, p.Template, p.UnlinkedFrom, p.Notes = linkState(j), j.Link.View(), j.UnlinkedFrom, j.Notes
		p.Report = j.Report
		p.ChatPower = j.ChatPower != nil && *j.ChatPower
		if j.Budget != nil {
			var spent float64 // setSpend fills the month to date
			state := "ok"
			if spent >= j.Budget.MonthlyUSD {
				state = "exceeded"
			} else if j.Budget.MonthlyUSD > 0 && spent >= j.Budget.MonthlyUSD*0.8 {
				state = "warn"
			}
			p.Budget = &agentBudget{MonthlyUSD: j.Budget.MonthlyUSD, SpentUSD: spent, State: state}
		}
		p.Memory = j.Memory
		p.Triggers = j.Triggers
		p.Session = j.Session
	}
	if p.Contacts == nil {
		p.Contacts = []string{}
	}
	p.ContactsOther = cmp.Or(p.ContactsOther, string(contacts.OtherAsk))
	if !withDocs && p.Triggers == nil {
		p.Triggers = []job.Trigger{}
	}
	return p
}

// agentPutRequest is the PUT agent body: full text (content) or the
// structured fields the server composes into front matter.
type agentPutRequest struct {
	Content     string   `json:"content"`
	Title       string   `json:"title"`
	Prompt      string   `json:"prompt"`
	Harness     string   `json:"harness"`
	Description string   `json:"description"`
	Contacts    []string `json:"contacts"`
	// ContactsOther is ask or block. Empty keeps the default, ask.
	ContactsOther string `json:"contacts_other"`
	Cron          string `json:"cron"`
	Every         string `json:"every"`
	// Template and Inputs are removed fields. The handler refuses them.
	Template json.RawMessage `json:"template"`
	Inputs   json.RawMessage `json:"inputs"`
	// Alerts holds the recipients and the group switches. Contact is the
	// removed field; the handler refuses it.
	Alerts  *notify.Alerts  `json:"alerts"`
	Contact json.RawMessage `json:"contact"`
	Notify  []notify.Step   `json:"notify"`
}

// markdown composes the AGENT.md text. Empty means no field was set.
func (b agentPutRequest) markdown() (string, error) {
	spec := job.Spec{
		Content: b.Content, Title: b.Title, Prompt: b.Prompt, Harness: b.Harness,
		Description: b.Description, Cron: b.Cron, Every: b.Every,
		Contacts: b.Contacts, Alerts: b.Alerts, Notify: b.Notify, ContactsOther: b.ContactsOther,
	}
	// Identity fields alone (title, description, contacts) seed a new agent.
	if spec.Content == "" && spec.Prompt == "" && spec.Harness == "" &&
		spec.Cron == "" && spec.Every == "" &&
		spec.Alerts == nil && spec.Notify == nil {
		return "", nil
	}
	return spec.Render()
}

// filterAgentsFor keeps the agents whose name, title, or description holds
// any word of query, case-insensitive. An empty query keeps all.
func filterAgentsFor(list []agentPayload, query string) []agentPayload {
	words := strings.Fields(strings.ToLower(query))
	if len(words) == 0 {
		return list
	}
	out := list[:0:0]
	for _, p := range list {
		hay := strings.ToLower(p.Name + " " + p.Title + " " + p.Description)
		if slices.ContainsFunc(words, func(w string) bool { return strings.Contains(hay, w) }) {
			out = append(out, p)
		}
	}
	return out
}

// ownedJobNames groups job names by owning agent index name.
func ownedJobNames(rows []workspaces.JobRow) map[string][]string {
	owned := map[string][]string{}
	for _, row := range rows {
		if row.Kind == "job" && row.OwnerName != "" {
			owned[row.OwnerName] = append(owned[row.OwnerName], row.Name)
		}
	}
	return owned
}

// seededAgentMarkdown is the default AGENT.md of a bare create. It names
// {{agent_dir}} so the agent finds its ledger from the workspace root (C.3).
// The kit attaches email, so the agent and its jobs can send mail.
func seededAgentMarkdown(name, title, description string, list []string, other contacts.Other) string {
	display := title
	if display == "" {
		display = name
	}
	var b strings.Builder
	b.WriteString("---\n")
	fmt.Fprintf(&b, "title: %q\n", display)
	fmt.Fprintf(&b, "description: %q\n", strings.TrimSpace(description))
	b.WriteString("memory: true\n")
	if len(list) == 0 {
		b.WriteString("contacts: [] # admins always pass; add more contacts here\n")
	} else {
		b.WriteString("contacts:\n")
		for _, entry := range list {
			fmt.Fprintf(&b, "    - %q\n", entry)
		}
	}
	if other == contacts.OtherBlock {
		b.WriteString("contacts_other: block\n")
	}
	b.WriteString("kit:\n  connectors:\n    - email\n")
	b.WriteString("---\n\n")
	b.WriteString(
		"You are " + name + ", an agent of this workspace.\n" +
			"Your folder is {{agent_dir}}.\n" +
			"Your memory ledger is {{agent_dir}}/MEMORY.md. Read it first. Write notes to it after each run.\n",
	)
	return b.String()
}

// agentMemoryOn parses composed AGENT.md text and reports the memory flag.
func agentMemoryOn(md string) bool {
	j, err := job.ParseBytes("AGENT.md", []byte(md))
	return err == nil && j != nil && j.Memory
}

// seedAgentMemory writes the MEMORY.md skeleton at create time (C.4).
func (s *Server) seedAgentMemory(ctx context.Context, ws *workspaces.Workspace, name string) {
	s.seedMemory(ctx, ws, job.Dir(name)+"/MEMORY.md")
}

// setAgentListMetadata fills one workspace's agent page rollup in batch:
// recent runs, schedules, conversations, inbox items, and priced MTD cost.
// withRuns adds the sparkline fields (G.1); the single-agent GET passes
// false and leaves them empty. rows are the workspace index rows.
func (s *Server) setAgentListMetadata(ctx context.Context, wsID string, rows []workspaces.JobRow, list []agentPayload, withRuns bool) {
	if len(list) == 0 {
		return
	}
	r := newAgentRollup(rows, list)
	for i := range list {
		s.setAgentEmail(ctx, &list[i], wsID)
	}
	now := time.Now().UTC()
	monthStart := time.Date(now.Year(), now.Month(), 1, 0, 0, 0, 0, time.UTC)
	if spend, err := s.runs.OwnerSpend(ctx, wsID, r.owners(), monthStart, now.Add(-30*24*time.Hour)); err == nil {
		r.setSpend(spend[0], spend[1])
	}
	if page, err := s.alerts.List(ctx, alerts.ListOpts{InboxFilter: alerts.InboxFilter{Workspace: wsID, Unread: true}, Limit: 200}); err == nil {
		for _, item := range page.Items {
			if p := r.agent(r.ownerOf[item.JobID]); p != nil {
				p.OpenItems++
			}
		}
	}
	if convs, err := s.conv.List(ctx, conversations.ListOpts{Workspace: wsID, Limit: 200}); err == nil {
		for _, conv := range convs {
			if p := r.agent(conv.OperatorID); p != nil {
				p.OpenConversations++
			}
		}
	}
	if schedules, err := s.sched.List(ctx, schedule.ListOpts{Workspace: wsID, Limit: maxListLimit}); err == nil {
		for _, row := range schedules {
			r.setNextRun(row.JobID, row.NextDueAt)
		}
	}
	act, err := s.runs.OwnerActivity(ctx, wsID, r.owners(), recentRunCap, now.Add(-7*24*time.Hour))
	if err != nil {
		s.log.Warn("owner activity", "error", err)
	}
	r.setRuns(act, withRuns)
	active := s.activePauses(ctx)
	routes := s.launchRoutes()
	fallback := job.DefaultHarness()
	answersOff, err := s.alerts.AnswersOff(ctx, callerPerson(ctx))
	if err != nil {
		s.log.Warn("notify settings", "error", err)
	}
	limits := map[string]*agentLimits{}
	if usage, err := s.usage.Store().List(ctx); err == nil {
		for _, u := range usage {
			limits[u.Harness] = limitsLeft(u.Windows)
		}
	}
	for i := range list {
		p := &list[i]
		harness := cmp.Or(p.choice.Harness, p.Harness, fallback)
		rn := routes.on(ctx, launchKey{ws: wsID, owner: p.ID, kind: dispatch.KindAgent, harness: harness, noBackup: !p.choice.Backup}, p.ID)
		power := routes.cfg.HarnessPowerModel(harness)
		p.PowerAvailable = power != "" && power != p.choice.Model
		p.Limits = limits[rn.harnessOr(harness)]
		p.NotifyAnswers = !slices.Contains(answersOff, p.ID)
		if p.Disabled {
			continue
		}
		if p.RunsOnNow == nil {
			p.RunsOnNow = rn
		}
		cover := active.Cover(pauses.Subject{WorkspaceID: wsID, AgentID: p.ID, Harness: rn.harnessOr(harness), Kind: dispatch.KindAgent})
		if cover == nil {
			continue
		}
		p.HeldBy = cover.Hold()
		if p.Status == "idle" {
			p.Status = string(runs.JobDisplayHeld)
		}
	}
}

// agentLimits is the part of the plan limits that is left. A member sees it,
// so it does not name the harness.
type agentLimits struct {
	FiveHour *limitLeft `json:"five_hour,omitempty"`
	Weekly   *limitLeft `json:"weekly,omitempty"`
}

type limitLeft struct {
	LeftPercent int    `json:"left_percent"`
	ResetsAt    string `json:"resets_at,omitempty"`
}

// limitsLeft is nil when no window is known, or when one has only an upper
// bound: then the window with the least left is not known.
func limitsLeft(windows []harness.UsageWindow) *agentLimits {
	var l agentLimits
	for _, w := range windows {
		if w.Scope != "" || (w.Key != agentwire.WindowFiveHour && w.Key != agentwire.WindowWeekly) {
			continue
		}
		if w.BelowPercent > 0 {
			return nil
		}
		left := &limitLeft{LeftPercent: int(min(max(100-w.UsedPercent, 0), 100)), ResetsAt: w.ResetsAt}
		if w.Key == agentwire.WindowFiveHour {
			l.FiveHour = left
		} else {
			l.Weekly = left
		}
	}
	if l == (agentLimits{}) {
		return nil
	}
	return &l
}

// agentRollup maps index rows to the agents of one list page.
type agentRollup struct {
	list    []agentPayload
	byOwner map[string]int    // agent ID → index in list
	ownerOf map[string]string // job or agent ID → agent ID that owns its lane
}

func newAgentRollup(rows []workspaces.JobRow, list []agentPayload) *agentRollup {
	r := &agentRollup{list: list, byOwner: make(map[string]int, len(list)), ownerOf: make(map[string]string, len(rows))}
	for i := range list {
		r.byOwner[list[i].ID] = i
	}
	for _, row := range rows {
		switch {
		case row.Kind == "agent":
			r.ownerOf[row.ID] = row.ID
		case row.OwnerID != "":
			r.ownerOf[row.ID] = row.OwnerID
		}
	}
	return r
}

func (r *agentRollup) owners() []string {
	out := make([]string, 0, len(r.list))
	for i := range r.list {
		out = append(out, r.list[i].ID)
	}
	return out
}

// agent returns the list entry of an agent ID, or nil.
func (r *agentRollup) agent(owner string) *agentPayload {
	if i, ok := r.byOwner[owner]; ok {
		return &r.list[i]
	}
	return nil
}

// setSpend shows the tokens of the last 30 days. The budget stays in USD for
// the month to date.
func (r *agentRollup) setSpend(month, days30 map[string]runs.Spend) {
	for owner, i := range r.byOwner {
		p := &r.list[i]
		sp := month[owner]
		p.Tokens30d = days30[owner].Tokens
		if p.Budget == nil {
			continue
		}
		p.Budget.SpentUSD = sp.CostUSD
		switch {
		case sp.CostUSD >= p.Budget.MonthlyUSD:
			p.Budget.State = "exceeded"
		case p.Budget.MonthlyUSD > 0 && sp.CostUSD >= p.Budget.MonthlyUSD*0.8:
			p.Budget.State = "warn"
		default:
			p.Budget.State = "ok"
		}
	}
}

// setNextRun keeps the earliest due time of the jobs in an agent lane.
func (r *agentRollup) setNextRun(jobID, nextDueAt string) {
	p := r.agent(r.ownerOf[jobID])
	if p == nil || nextDueAt == "" {
		return
	}
	if due, err := time.Parse(time.RFC3339, nextDueAt); err == nil && (p.NextRunAt == nil || due.Before(*p.NextRunAt)) {
		p.NextRunAt = &due
	}
}

// setRuns sets the last run, the sparkline, and the status.
func (r *agentRollup) setRuns(act map[string]runs.OwnerActivity, withRuns bool) {
	for owner, i := range r.byOwner {
		p := &r.list[i]
		oa := act[owner]
		p.LastRun = oa.Last
		if withRuns {
			p.RecentRuns, p.Runs7d, p.Ok7d = oa.Recent, oa.Runs7d, oa.Ok7d
			if p.RecentRuns == nil {
				p.RecentRuns = []runs.RecentRun{}
			}
		}
		switch {
		case p.ArchivedAt != "" && !oa.Running:
			p.Status = "archived"
		case p.Disabled:
			p.Status = "disabled"
		case p.ParseError != "":
			p.Status = "error"
		case oa.Running:
			p.Status = "running"
		case p.OpenItems > 0:
			p.Status = "attention"
		default:
			p.Status = "idle"
		}
	}
}

// writeTemplateLinkErr maps the errors of the link verbs.
func writeTemplateLinkErr(w http.ResponseWriter, err error) {
	var in *workspaces.InputsError
	switch {
	case errors.As(err, &in):
		writeErrDetails(w, http.StatusBadRequest, "validation", err.Error(), map[string]any{"field": "inputs", "keys": in.Keys})
	case errors.Is(err, workspaces.ErrTemplateUnknown), errors.Is(err, workspaces.ErrTemplateJobUnknown),
		errors.Is(err, sql.ErrNoRows), errors.Is(err, workspaces.ErrNotFound):
		writeErr(w, http.StatusNotFound, "not_found", err.Error())
	case errors.Is(err, workspaces.ErrBadName), errors.Is(err, workspaces.ErrNameReserved):
		writeErr(w, http.StatusBadRequest, "validation", err.Error())
	case errors.Is(err, workspaces.ErrAlreadyLinked), errors.Is(err, workspaces.ErrNotLinked),
		errors.Is(err, workspaces.ErrNotUnlinked), errors.Is(err, workspaces.ErrMismatch):
		writeErr(w, http.StatusConflict, "conflict", err.Error())
	default:
		writeTemplateErr(w, err)
	}
}

type agentLinkRequest struct {
	Ref           string            `json:"ref"`
	Inputs        map[string]string `json:"inputs"`
	Title         string            `json:"title"`
	Description   string            `json:"description"`
	Contacts      []string          `json:"contacts"`
	ContactsOther string            `json:"contacts_other"`
	MoveToNotes   bool              `json:"move_to_notes"`
}

// handleAgentLink links an agent to a template. A new name makes the agent.
func (s *Server) handleAgentLink(w http.ResponseWriter, r *http.Request) {
	if rejectAnyAgentScope(w, r) {
		return
	}
	ws, ok := s.pathWorkspace(w, r)
	if !ok {
		return
	}
	var body agentLinkRequest
	if !decodeBody(w, r, &body) {
		return
	}
	list, err := contacts.Parse(body.Contacts)
	if err != nil {
		writeErrDetails(w, http.StatusBadRequest, "validation", err.Error(), map[string]any{"field": "contacts"})
		return
	}
	other, err := contacts.ParseOther(body.ContactsOther)
	if err != nil {
		writeErrDetails(w, http.StatusBadRequest, "validation", err.Error(), map[string]any{"field": "contacts_other"})
		return
	}
	res, err := s.ws.LinkAgent(r.Context(), workspaces.LinkOpts{
		WorkspaceID: ws.ID, Agent: r.PathValue("name"), Ref: body.Ref, Inputs: body.Inputs,
		Title: body.Title, Description: body.Description, Contacts: list.Strings(), ContactsOther: string(other),
		MoveToNotes: body.MoveToNotes,
	})
	if err != nil {
		writeTemplateLinkErr(w, err)
		return
	}
	code := http.StatusOK
	if res.Created {
		code = http.StatusCreated
	}
	writeJSON(w, code, res)
}

func (s *Server) handleAgentUnlink(w http.ResponseWriter, r *http.Request) {
	if rejectAnyAgentScope(w, r) {
		return
	}
	ws, ok := s.pathWorkspace(w, r)
	if !ok {
		return
	}
	res, err := s.ws.UnlinkAgent(r.Context(), ws.ID, r.PathValue("name"))
	if err != nil {
		writeTemplateLinkErr(w, err)
		return
	}
	writeJSON(w, http.StatusOK, res)
}

type relinkRequest struct {
	MoveToNotes bool   `json:"move_to_notes"`
	Ref         string `json:"ref"`
	Jobs        *bool  `json:"jobs"`
}

func (s *Server) handleAgentRelink(w http.ResponseWriter, r *http.Request) {
	if rejectAnyAgentScope(w, r) {
		return
	}
	ws, ok := s.pathWorkspace(w, r)
	if !ok {
		return
	}
	var body relinkRequest
	if !decodeBody(w, r, &body) {
		return
	}
	name := r.PathValue("name")
	opts := workspaces.RelinkOpts{MoveToNotes: body.MoveToNotes, Ref: body.Ref, Jobs: body.Jobs == nil || *body.Jobs}
	if err := s.ws.RelinkAgent(r.Context(), ws.ID, name, opts); err != nil {
		writeTemplateLinkErr(w, err)
		return
	}
	s.writeAgentTemplate(w, r, ws.ID, name)
}

func (s *Server) handleAgentTemplateGet(w http.ResponseWriter, r *http.Request) {
	ws, ok := s.pathWorkspace(w, r)
	if !ok {
		return
	}
	s.writeAgentTemplate(w, r, ws.ID, r.PathValue("name"))
}

// writeAgentTemplate answers with the template block of an agent and the
// hash of its AGENT.md.
func (s *Server) writeAgentTemplate(w http.ResponseWriter, r *http.Request, wsID, name string) {
	row, err := s.findAgentRow(r.Context(), wsID, name)
	if err != nil {
		writeResolveErr(w, err, "agent")
		return
	}
	doc, err := s.readIndexedDoc(r.Context(), row)
	if err != nil {
		writeErr(w, http.StatusInternalServerError, "internal", err.Error())
		return
	}
	setETagHash(w, doc.Hash)
	writeJSON(w, http.StatusOK, map[string]any{
		"name": row.Name, "link": linkState(doc.Job), "template": doc.Job.Link.View(),
		"unlinked_from": doc.Job.UnlinkedFrom, "notes": doc.Job.Notes, "hash": doc.Hash,
	})
}

type agentInputsRequest struct {
	Inputs map[string]*string `json:"inputs"`
}

// handleAgentTemplatePatch sets or removes the template input values of an
// agent. A null value removes the key.
func (s *Server) handleAgentTemplatePatch(w http.ResponseWriter, r *http.Request) {
	if rejectAnyAgentScope(w, r) {
		return
	}
	ws, ok := s.pathWorkspace(w, r)
	if !ok {
		return
	}
	var body agentInputsRequest
	if !decodeBody(w, r, &body) {
		return
	}
	if len(body.Inputs) == 0 {
		writeErr(w, http.StatusBadRequest, "validation", "inputs is required")
		return
	}
	name := r.PathValue("name")
	if _, err := s.ws.SetTemplateInputs(r.Context(), ws.ID, name, body.Inputs, ifMatchHeader(r)); err != nil {
		writeTemplateLinkErr(w, err)
		return
	}
	s.writeAgentTemplate(w, r, ws.ID, name)
}
