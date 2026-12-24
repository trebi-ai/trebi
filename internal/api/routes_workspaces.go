package api

import (
	"bytes"
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"slices"
	"strings"
	"time"

	"github.com/trebi-ai/trebi/internal/audience"
	"github.com/trebi-ai/trebi/internal/conversations"
	"github.com/trebi-ai/trebi/internal/machines"
	"github.com/trebi-ai/trebi/internal/moves"
	"github.com/trebi-ai/trebi/internal/notify"
	"github.com/trebi-ai/trebi/internal/request"
	"github.com/trebi-ai/trebi/internal/toolbed"
	"github.com/trebi-ai/trebi/internal/tools"
	"github.com/trebi-ai/trebi/internal/workspaces"
)

func (s *Server) routeWorkspaces(mux *http.ServeMux) {
	mux.HandleFunc("GET /v1/workspaces", s.handleWorkspacesList)
	mux.HandleFunc("POST /v1/workspaces", s.handleWorkspacesAdd)
	mux.HandleFunc("GET /v1/workspaces/handle-check", s.handleWorkspaceHandleCheck)
	mux.HandleFunc("GET /v1/workspaces/{id}", s.handleWorkspaceGet)
	mux.HandleFunc("GET /v1/workspaces/{id}/usage", s.handleWorkspaceUsage)
	mux.HandleFunc("POST /v1/workspaces/{id}/move-check", s.handleWorkspaceMoveCheck)
	mux.HandleFunc("POST /v1/workspaces/{id}/move-fix", s.handleWorkspaceMoveFix)
	mux.HandleFunc("PATCH /v1/workspaces/{id}", s.handleWorkspacePatch)
	mux.HandleFunc("PATCH /v1/workspaces/{id}/people/{name}", s.handleWorkspacePersonPatch)
	mux.HandleFunc("POST /v1/workspaces/{id}/move", s.handleWorkspaceMove)
	mux.HandleFunc("GET /v1/workspaces/{id}/moves/{move}", s.handleWorkspaceMoveGet)
	mux.HandleFunc("POST /v1/workspaces/import", s.handleWorkspaceImport)
	mux.HandleFunc("DELETE /v1/workspaces/{id}", s.handleWorkspaceDelete)
	mux.HandleFunc("POST /v1/workspaces/{id}/assistant/messages", s.handleAssistantAsk)
}

// workspaceID resolves a workspace id or display name to an id. Unknown
// values are returned unchanged so existing not-found paths still fire.
func (s *Server) workspaceID(ctx context.Context, idOrName string) string {
	idOrName = strings.TrimSpace(idOrName)
	if idOrName == "" {
		return ""
	}
	ws, err := s.ws.Resolve(ctx, idOrName)
	if err != nil {
		return idOrName
	}
	return ws.ID
}

func (s *Server) handleWorkspacesList(w http.ResponseWriter, r *http.Request) {
	list, err := s.ws.List(r.Context())
	if err != nil {
		writeErr(w, http.StatusInternalServerError, "internal", err.Error())
		return
	}
	seen, ok := s.viewFor(w, r)
	if !ok {
		return
	}
	// The phone of a member lists only the workspaces that name its person.
	if seen != nil && len(seen.admin) == 0 {
		list = slices.DeleteFunc(list, func(ws workspaces.Workspace) bool { return !slices.Contains(seen.listed, ws.ID) })
	}
	limit := parseLimit(r)
	truncated := len(list) > limit
	if truncated {
		list = list[:limit]
	}
	if _, live, err := s.runs.StatusByJob(r.Context()); err == nil {
		running := map[string]int{}
		for key, ids := range live {
			wsID, _, ok := strings.Cut(key, "/")
			if ok {
				running[wsID] += len(ids)
			}
		}
		for i := range list {
			list[i].RunningCount = running[list[i].ID]
		}
	}
	resp := map[string]any{"workspaces": list}
	if truncated {
		resp["truncated"] = true
	}
	writeJSON(w, http.StatusOK, resp)
}

func (s *Server) handleWorkspacesAdd(w http.ResponseWriter, r *http.Request) {
	var body struct {
		Path   string           `json:"path"`
		Name   string           `json:"name"`
		Handle string           `json:"handle"`
		Create bool             `json:"create"`
		Admins json.RawMessage  `json:"admins"` // removed; refused below
		People []request.Person `json:"people"`
	}
	if err := json.NewDecoder(r.Body).Decode(&body); err != nil {
		writeErr(w, http.StatusBadRequest, "validation", err.Error())
		return
	}
	if body.Admins != nil {
		writeAdminsGone(w)
		return
	}
	// A new workspace needs an admin. The check runs before AddWith makes a folder.
	people := make([]audience.Person, len(body.People))
	for i, p := range body.People {
		people[i] = audience.Person{Name: p.Name, IDs: p.IDs, Role: audience.Role(p.Role)}
	}
	people, err := workspaces.CheckPeople(people)
	if err != nil {
		writeWorkspaceAddErr(w, err)
		return
	}
	ws, err := s.ws.AddWith(r.Context(), workspaces.AddOpts{
		Path: body.Path, Name: body.Name, Handle: body.Handle, Create: body.Create, People: people,
	})
	if err != nil {
		writeWorkspaceAddErr(w, err)
		return
	}
	s.ensureWorkspaceEmail(r.Context(), ws.ID, ws.Handle)
	writeJSON(w, http.StatusCreated, ws)
}

func writeWorkspaceAddErr(w http.ResponseWriter, err error) {
	switch {
	case errors.Is(err, workspaces.ErrNested), errors.Is(err, workspaces.ErrContains):
		writeErr(w, http.StatusConflict, "conflict", err.Error())
	case errors.Is(err, workspaces.ErrAdminsRequired), errors.Is(err, workspaces.ErrPeopleInvalid):
		writeErrDetails(w, http.StatusBadRequest, "validation", err.Error(), map[string]any{"field": "people"})
	default:
		writeErr(w, http.StatusBadRequest, "validation", err.Error())
	}
}

// handleWorkspaceHandleCheck tells whether a handle can name the email address
// of a workspace. The reason is format, taken (another local workspace), or
// locked (the workspace has an address already).
func (s *Server) handleWorkspaceHandleCheck(w http.ResponseWriter, r *http.Request) {
	handle := strings.TrimSpace(r.URL.Query().Get("handle"))
	if handle == "" {
		writeErr(w, http.StatusBadRequest, "validation", "handle required")
		return
	}
	id := ""
	if ref := strings.TrimSpace(r.URL.Query().Get("workspace")); ref != "" {
		ws, ok := s.findWorkspace(r.Context(), w, ref)
		if !ok {
			return
		}
		id = ws.ID
		if handle != ws.Handle {
			has, err := s.ws.HasAddress(r.Context(), id)
			if err != nil {
				writeErr(w, http.StatusInternalServerError, "internal", err.Error())
				return
			}
			if has {
				writeJSON(w, http.StatusOK, map[string]any{"ok": false, "reason": "locked"})
				return
			}
		}
	}
	if workspaces.ValidateHandle(handle) != nil {
		writeJSON(w, http.StatusOK, map[string]any{"ok": false, "reason": "format"})
		return
	}
	taken, err := s.ws.HandleTaken(r.Context(), handle, id)
	if err != nil {
		writeErr(w, http.StatusInternalServerError, "internal", err.Error())
		return
	}
	if taken {
		writeJSON(w, http.StatusOK, map[string]any{"ok": false, "reason": "taken"})
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"ok": true, "reason": ""})
}

// handleWorkspaceGet takes an id or a name, the same as `trebi workspace show`.
func (s *Server) handleWorkspaceGet(w http.ResponseWriter, r *http.Request) {
	ws, ok := s.pathWorkspace(w, r)
	if !ok {
		return
	}
	writeJSON(w, http.StatusOK, ws)
}

// handleWorkspaceUsage gives what the runs of the workspace used in the
// window: the skills, the connectors, the MCP servers and the tools. A move
// check reads it. The query since is "30d" or a Go duration.
func (s *Server) handleWorkspaceUsage(w http.ResponseWriter, r *http.Request) {
	if _, ok := s.pathWorkspace(w, r); !ok {
		return
	}
	since, err := sinceParam(r.URL.Query().Get("since"))
	if err != nil {
		writeErr(w, http.StatusBadRequest, "validation", err.Error())
		return
	}
	res, err := s.runs.WorkspaceUsage(r.Context(), r.PathValue("id"), since)
	if err != nil {
		writeErr(w, http.StatusInternalServerError, "internal", err.Error())
		return
	}
	writeJSON(w, http.StatusOK, res)
}

// handleAssistantAsk sends one message to the workspace assistant. The daemon
// resolves or creates the channel conversation, so a client needs no pointer
// calls of its own.
func (s *Server) handleAssistantAsk(w http.ResponseWriter, r *http.Request) {
	if scope, ok := scopeFrom(r.Context()); ok && scope.workspaceID != r.PathValue("id") {
		writeForbidden(w, "agent may message only its own workspace assistant")
		return
	}
	if !s.assistantScoped(w, r, r.PathValue("id")) {
		return
	}
	var body struct {
		Text string `json:"text"`
		conversations.Address
		IdempotencyKey string   `json:"idempotency_key"`
		Attachments    []string `json:"attachments"`
	}
	if err := json.NewDecoder(r.Body).Decode(&body); err != nil && err != io.EOF {
		writeErr(w, http.StatusBadRequest, "validation", err.Error())
		return
	}
	atts, ok := s.attachUploads(r.Context(), w, s.workspaceID(r.Context(), r.PathValue("id")), body.Attachments)
	if !ok {
		return
	}
	out, err := s.conv.Ask(r.Context(), conversations.AskOpts{
		Workspace:      r.PathValue("id"),
		Text:           body.Text,
		Attachments:    atts,
		Address:        body.Address,
		IdempotencyKey: body.IdempotencyKey,
		Wait:           parseWait(r),
	})
	if s.convErr(w, err, "workspace not found") {
		return
	}
	writeJSON(w, http.StatusCreated, out)
}

func (s *Server) handleWorkspacePatch(w http.ResponseWriter, r *http.Request) {
	if rejectAnyAgentScope(w, r) {
		return
	}
	var body struct {
		Name       *string                `json:"name"`
		Handle     *string                `json:"handle"`
		GitEnabled *bool                  `json:"git_enabled"`
		Alerts     json.RawMessage        `json:"alerts"`
		Contact    json.RawMessage        `json:"contact"` // removed; refused below
		Notify     json.RawMessage        `json:"notify"`
		Contacts   json.RawMessage        `json:"contacts"`
		Chains     *workspaces.ChainPatch `json:"chains"`
		Admins     json.RawMessage        `json:"admins"` // removed; refused below
		People     json.RawMessage        `json:"people"`
	}
	_ = json.NewDecoder(r.Body).Decode(&body) // empty body is a no-op get
	id := r.PathValue("id")
	if body.Name != nil && strings.TrimSpace(*body.Name) == "" {
		body.Name = nil
	}
	if body.Contact != nil {
		writeErrDetails(w, http.StatusBadRequest, "validation", "contact is removed: each person has an order (trebi notify person)", map[string]any{"field": "contact"})
		return
	}
	if body.Admins != nil {
		writeAdminsGone(w)
		return
	}
	p := workspaces.Patch{Name: body.Name, Handle: body.Handle, GitEnabled: body.GitEnabled, Chains: body.Chains}
	if err := alertsPatch(&p, body.Alerts); err != nil {
		writeErrDetails(w, http.StatusBadRequest, "validation", err.Error(), map[string]any{"field": "alerts"})
		return
	}
	if err := routePatch(&p, body.Notify); err != nil {
		writeErr(w, http.StatusBadRequest, "validation", err.Error())
		return
	}
	if err := contactsPatch(&p, body.Contacts); err != nil {
		writeErr(w, http.StatusBadRequest, "validation", err.Error())
		return
	}
	// The contacts decide which agents a member sees.
	if a, ok := tools.ActorFrom(r.Context()); ok && body.Contacts != nil && s.isMemberPhone(r, a) {
		writeForbidden(w, "Only the phone of an admin of this workspace can change the contacts.")
		return
	}
	if body.People != nil && !s.peoplePatch(w, r, &p, body.People) {
		return
	}
	if body.Name == nil && body.Handle == nil && body.GitEnabled == nil && body.Alerts == nil && body.Notify == nil &&
		body.Contacts == nil && body.Chains == nil && body.People == nil {
		ws, err := s.ws.Get(r.Context(), id)
		if err != nil {
			writeErr(w, http.StatusNotFound, "not_found", "workspace not found")
			return
		}
		writeJSON(w, http.StatusOK, ws)
		return
	}
	var before []audience.Person
	if body.People != nil {
		if old, err := s.ws.Get(r.Context(), id); err == nil {
			before = old.People
		}
	}
	ws, err := s.ws.Patch(r.Context(), id, p)
	if errors.Is(err, workspaces.ErrNotFound) || errors.Is(err, sql.ErrNoRows) {
		writeErr(w, http.StatusNotFound, "not_found", "workspace not found")
		return
	}
	if errors.Is(err, workspaces.ErrChainLimits) {
		writeErrDetails(w, http.StatusBadRequest, "validation", err.Error(), map[string]any{"field": "chains"})
		return
	}
	if errors.Is(err, workspaces.ErrHandleLocked) {
		writeErr(w, http.StatusConflict, "conflict", err.Error())
		return
	}
	if errors.Is(err, workspaces.ErrHandle) {
		writeErrDetails(w, http.StatusBadRequest, "validation", err.Error(), map[string]any{"field": "handle"})
		return
	}
	if errors.Is(err, workspaces.ErrContactsInvalid) {
		writeErrDetails(w, http.StatusBadRequest, "validation", strings.TrimPrefix(err.Error(), workspaces.ErrContactsInvalid.Error()+": "),
			map[string]any{"field": "contacts"})
		return
	}
	if errors.Is(err, workspaces.ErrAdminsRequired) || errors.Is(err, workspaces.ErrPeopleInvalid) {
		writeWorkspaceAddErr(w, err)
		return
	}
	if errors.Is(err, workspaces.ErrAdminsGone) {
		writeAdminsGone(w)
		return
	}
	if err != nil {
		writeErr(w, http.StatusInternalServerError, "internal", err.Error())
		return
	}
	if body.People != nil {
		s.peopleChanged(r.Context(), before)
	}
	writeJSON(w, http.StatusOK, ws)
}

// handleWorkspacePersonPatch changes the role or the ids of one person and
// answers with the person. The workspace is an id or a name.
func (s *Server) handleWorkspacePersonPatch(w http.ResponseWriter, r *http.Request) {
	var body request.PersonPatch
	if !decodeBody(w, r, &body) {
		return
	}
	if body.Role == nil && body.IDs == nil && body.Notify == nil {
		writeErr(w, http.StatusBadRequest, "validation", "give role, ids, or notify")
		return
	}
	if !s.personGate(w, r, body) {
		return
	}
	var p workspaces.PersonPatch
	if body.Role != nil {
		role := audience.Role(*body.Role)
		p.Role = &role
	}
	p.IDs = body.IDs
	id := s.workspaceID(r.Context(), r.PathValue("id"))
	name := r.PathValue("name")
	if body.Notify != nil {
		rail, err := s.personNotifyPatch(r.Context(), id, name, body.Notify)
		switch {
		case errors.Is(err, workspaces.ErrPersonNotFound):
			writeErr(w, http.StatusNotFound, "not_found", err.Error())
			return
		case errors.Is(err, workspaces.ErrNotFound), errors.Is(err, sql.ErrNoRows):
			writeErr(w, http.StatusNotFound, "not_found", "workspace not found")
			return
		case err != nil:
			writeErr(w, http.StatusBadRequest, "validation", err.Error())
			return
		}
		p.Notify = rail
	}
	person, err := s.ws.UpdatePerson(r.Context(), id, name, p)
	if err == nil && body.Role != nil {
		s.peopleChanged(r.Context(), nil)
	}
	switch {
	case errors.Is(err, workspaces.ErrPersonNotFound):
		writeErr(w, http.StatusNotFound, "not_found", err.Error())
	case errors.Is(err, workspaces.ErrNotFound), errors.Is(err, sql.ErrNoRows):
		writeErr(w, http.StatusNotFound, "not_found", "workspace not found")
	case errors.Is(err, workspaces.ErrAdminsRequired), errors.Is(err, workspaces.ErrPeopleInvalid):
		writeWorkspaceAddErr(w, err)
	case errors.Is(err, workspaces.ErrAdminsGone):
		writeAdminsGone(w)
	case err != nil:
		writeErr(w, http.StatusInternalServerError, "internal", err.Error())
	default:
		writeJSON(w, http.StatusOK, person)
	}
}

// writeAdminsGone answers the removed admins key: in the body of a patch, or
// in a trebi.yaml that does not load.
func writeAdminsGone(w http.ResponseWriter) {
	writeErrDetails(w, http.StatusBadRequest, "validation", workspaces.ErrAdminsGone.Error(), map[string]any{"field": "admins"})
}

// peopleGate refuses a caller that may not change the people of a
// workspace: a run gets 403, the assistant needs confirm=1, because the
// people decide which chats each session can read, and the phone of a person
// who is not an admin of the workspace gets 403. Another machine of the
// account has no person and keeps its access. It writes the refusal and
// returns false.
func (s *Server) peopleGate(w http.ResponseWriter, r *http.Request) bool {
	if !s.peopleGateBase(w, r) {
		return false
	}
	if a, ok := tools.ActorFrom(r.Context()); ok && s.isMemberPhone(r, a) {
		writeForbidden(w, "Only the phone of an admin of this workspace can change the people.")
		return false
	}
	return true
}

// personGate is the gate of the route of one person. The rules of peopleGate
// hold, and the phone of a member may change only the notify of its own
// person: a change of the role or of the ids, or a change of another person,
// gives 403.
func (s *Server) personGate(w http.ResponseWriter, r *http.Request, body request.PersonPatch) bool {
	if !s.peopleGateBase(w, r) {
		return false
	}
	a, ok := tools.ActorFrom(r.Context())
	if !ok || !s.isMemberPhone(r, a) {
		return true
	}
	onlyNotify := body.Role == nil && body.IDs == nil && body.Notify != nil
	if !onlyNotify || !strings.EqualFold(a.Person, r.PathValue("name")) {
		writeForbidden(w, "Only the phone of an admin of this workspace can change the people. Your phone changes only your own notification settings.")
		return false
	}
	return true
}

// peopleGateBase refuses a run and asks the assistant to confirm.
func (s *Server) peopleGateBase(w http.ResponseWriter, r *http.Request) bool {
	if rejectAnyRunToken(w, r, "change the people of the household") {
		return false
	}
	if a, ok := tools.ActorFrom(r.Context()); ok && a.Kind == "assistant" && !confirmed(r) {
		writeConfirmRequired(w, "changes the people of the household; this changes which chats each session can read")
		return false
	}
	return true
}

// isMemberPhone reports whether the actor is the phone of a person who is
// not an admin of the workspace of the path.
func (s *Server) isMemberPhone(r *http.Request, a tools.Actor) bool {
	return a.Kind == tools.ActorMobile && a.Person != "" && !s.workspaceAdmin(r, a.Person)
}

// personNotifyPatch reads the notify object of a person patch and applies it
// to the rail of the person. A part that the patch does not name keeps its
// value. The service validates the rail after the change.
func (s *Server) personNotifyPatch(ctx context.Context, workspaceID, name string, raw any) (*notify.Rail, error) {
	encoded, err := json.Marshal(raw)
	if err != nil {
		return nil, fmt.Errorf("notify: %w", err)
	}
	var patch notify.RailPatch
	if err := json.Unmarshal(encoded, &patch); err != nil {
		return nil, fmt.Errorf("notify: %w", err)
	}
	person, found, err := s.ws.Person(ctx, workspaceID, name)
	if err != nil {
		return nil, err
	}
	if !found {
		return nil, workspaces.ErrPersonNotFound
	}
	return patch.Apply(person.Notify), nil
}

// workspaceAdmin reports whether a person has the admin role in the
// workspace of the path. A workspace that is not there, or a person that the
// workspace does not hold, gives false.
func (s *Server) workspaceAdmin(r *http.Request, person string) bool {
	role, found, err := s.ws.Role(r.Context(), s.workspaceID(r.Context(), r.PathValue("id")), person)
	return err == nil && found && role == audience.RoleAdmin
}

// peoplePatch decodes the people of a workspace patch into p, behind the
// people gate. It writes the refusal and returns false.
func (s *Server) peoplePatch(w http.ResponseWriter, r *http.Request, p *workspaces.Patch, raw json.RawMessage) bool {
	if !s.peopleGate(w, r) {
		return false
	}
	var list []audience.Person
	if err := json.Unmarshal(raw, &list); err != nil {
		writeErrDetails(w, http.StatusBadRequest, "validation", "people must be a list of {name, ids, role} or null", map[string]any{"field": "people"})
		return false
	}
	if list == nil {
		p.ClearPeople = true
		return true
	}
	p.People = &list
	return true
}

// contactsPatch decodes the contacts body value into p. A JSON list sets it;
// null clears the key.
func contactsPatch(p *workspaces.Patch, raw json.RawMessage) error {
	if raw == nil {
		return nil
	}
	var list []string
	if err := json.Unmarshal(raw, &list); err != nil {
		return errors.New("contacts must be a list of entries or null")
	}
	if list == nil {
		p.ClearContacts = true
		return nil
	}
	p.Contacts = &list
	return nil
}

// alertsPatch decodes the alerts body value into p. An object replaces the
// whole key; null clears it.
func alertsPatch(p *workspaces.Patch, raw json.RawMessage) error {
	if raw == nil {
		return nil
	}
	var v any
	if err := json.Unmarshal(raw, &v); err != nil {
		return errors.New("alerts: want an object with to, off, and on, or null")
	}
	if v == nil {
		p.ClearAlerts = true
		return nil
	}
	alerts, _, err := notify.ParseAlerts(v)
	if err != nil {
		return err
	}
	p.Alerts = &alerts
	return nil
}

// routePatch decodes notify into p. A JSON null clears the key.
func routePatch(p *workspaces.Patch, route json.RawMessage) error {
	if route == nil {
		return nil
	}
	var v any
	if err := json.Unmarshal(route, &v); err != nil {
		return err
	}
	steps, err := notify.ParseSteps(v)
	if err != nil {
		return err
	}
	clear := v == nil
	if steps == nil && !clear {
		steps = []notify.Step{}
	}
	p.Notify, p.ClearNotify = &steps, clear
	return nil
}

func (s *Server) handleWorkspaceMove(w http.ResponseWriter, r *http.Request) {
	var body struct {
		Path       string   `json:"path"`
		Machine    string   `json:"machine"`
		Mkdir      bool     `json:"mkdir"`
		DryRun     bool     `json:"dry_run"`
		CopySkills []string `json:"copy_skills"`
	}
	if err := json.NewDecoder(r.Body).Decode(&body); err != nil && err != io.EOF {
		writeErr(w, http.StatusBadRequest, "validation", err.Error())
		return
	}
	if strings.TrimSpace(body.Machine) != "" {
		if body.Path != "" || body.Mkdir || body.DryRun {
			writeErr(w, http.StatusBadRequest, "validation", "give machine or path, not both")
			return
		}
		s.moveToMachine(w, r, strings.TrimSpace(body.Machine), body.CopySkills)
		return
	}
	if strings.TrimSpace(body.Path) == "" {
		writeErr(w, http.StatusBadRequest, "validation", "path or machine required")
		return
	}
	ws, ok := s.pathWorkspace(w, r)
	if !ok {
		return
	}
	if !body.DryRun && s.workspaceHasLiveRuns(r.Context(), ws.ID) {
		writeErr(w, http.StatusConflict, "conflict", "workspace has live runs; kill them first")
		return
	}
	out, err := s.ws.Move(r.Context(), ws.ID, workspaces.MoveOpts{
		Path: body.Path, Mkdir: body.Mkdir, DryRun: body.DryRun,
	})
	if err != nil {
		writeWorkspaceMoveErr(w, err)
		return
	}
	resp := struct {
		workspaces.MoveResult
		ConnectorsRewritten []string `json:"connectors_rewritten,omitempty"`
	}{MoveResult: *out}
	if s.connectors != nil {
		names, err := s.connectors.RewritePathPrefix(ws.Path, out.Path, body.DryRun)
		if err != nil {
			writeErr(w, http.StatusInternalServerError, "internal", err.Error())
			return
		}
		resp.ConnectorsRewritten = names
	}
	writeJSON(w, http.StatusOK, resp)
}

// handleWorkspaceMoveCheck asks the other machine whether it has the tools,
// the global skills, the MCP servers and the connectors that the runs of
// the workspace used. A gap is an answer: the reply says what to fix. The
// body names the machine and an optional since (30d or a Go duration).
func (s *Server) handleWorkspaceMoveCheck(w http.ResponseWriter, r *http.Request) {
	body, ok := s.moveCheckBody(w, r)
	if !ok {
		return
	}
	check, err := s.moves.Check(r.Context(), body.WorkspaceID, body.Machine, body.Since)
	if err != nil {
		writeMachineMoveErr(w, body.Machine, err)
		return
	}
	writeJSON(w, http.StatusOK, check)
}

// handleWorkspaceMoveFix writes the named tools with their sources into
// the tool file of the workspace, so the other machine gets them with the
// move. The body names the machine, the tools (empty: each tool that the
// other machine can get), and an optional since. It needs confirm=1.
func (s *Server) handleWorkspaceMoveFix(w http.ResponseWriter, r *http.Request) {
	body, ok := s.moveCheckBody(w, r)
	if !ok {
		return
	}
	res, err := s.moves.Fix(r.Context(), body.WorkspaceID, body.Machine, body.Tools, body.Since)
	if err != nil {
		writeMachineMoveErr(w, body.Machine, err)
		return
	}
	writeJSON(w, http.StatusOK, res)
}

// moveCheckBody reads the body of a move check or fix and resolves the
// workspace. It writes the error and gives false when the body is not valid.
func (s *Server) moveCheckBody(w http.ResponseWriter, r *http.Request) (moveCheckBody, bool) {
	ws, ok := s.pathWorkspace(w, r)
	if !ok {
		return moveCheckBody{}, false
	}
	var body struct {
		Machine string   `json:"machine"`
		Tools   []string `json:"tools"`
		Since   string   `json:"since"`
	}
	if err := json.NewDecoder(r.Body).Decode(&body); err != nil && err != io.EOF {
		writeErr(w, http.StatusBadRequest, "validation", err.Error())
		return moveCheckBody{}, false
	}
	machine := strings.TrimSpace(body.Machine)
	if machine == "" {
		writeErr(w, http.StatusBadRequest, "validation", "machine is required")
		return moveCheckBody{}, false
	}
	since, err := sinceParam(body.Since)
	if err != nil {
		writeErr(w, http.StatusBadRequest, "validation", err.Error())
		return moveCheckBody{}, false
	}
	return moveCheckBody{WorkspaceID: ws.ID, Machine: machine, Tools: body.Tools, Since: since}, true
}

// moveCheckBody is the body of a move check or fix after its read.
type moveCheckBody struct {
	WorkspaceID string
	Machine     string
	Tools       []string
	Since       time.Duration
}

// moveToMachine starts a move of the workspace to another machine. Only a
// person on this machine, or the assistant for that person, starts it.
func (s *Server) moveToMachine(w http.ResponseWriter, r *http.Request, machine string, copySkills []string) {
	if a, ok := tools.ActorFrom(r.Context()); ok && a.Kind != "assistant" {
		writeForbidden(w, "Only a person on this machine can move a workspace to another machine.")
		return
	}
	ws, ok := s.pathWorkspace(w, r)
	if !ok {
		return
	}
	if s.workspaceHasLiveRuns(r.Context(), ws.ID) {
		writeErr(w, http.StatusConflict, "conflict", moves.ErrBusy.Error())
		return
	}
	mv, err := s.moves.Start(r.Context(), ws.ID, machine, moves.StartOpts{CopySkills: copySkills})
	if err != nil {
		writeMachineMoveErr(w, machine, err)
		return
	}
	writeJSON(w, http.StatusAccepted, mv)
}

func writeMachineMoveErr(w http.ResponseWriter, machine string, err error) {
	switch {
	case errors.Is(err, moves.ErrInvalid), errors.Is(err, toolbed.ErrInvalid):
		writeErr(w, http.StatusBadRequest, "validation", err.Error())
	case errors.Is(err, workspaces.ErrNotFound):
		writeErr(w, http.StatusNotFound, "not_found", "workspace not found")
	case errors.Is(err, moves.ErrNothingToFix):
		writeErr(w, http.StatusConflict, "conflict", err.Error())
	case errors.Is(err, machines.ErrNotFound):
		writeErr(w, http.StatusNotFound, "not_found", "machine "+machine+" not found")
	case errors.Is(err, machines.ErrNoLink), errors.Is(err, moves.ErrNoDevice):
		writeErr(w, http.StatusConflict, "not_connected", "Connect to "+machine+" first.")
	case errors.Is(err, moves.ErrArchived):
		writeErr(w, http.StatusConflict, "archived", "This workspace moved to "+strings.TrimPrefix(err.Error(), moves.ErrArchived.Error()+": ")+".")
	case errors.Is(err, moves.ErrSelf), errors.Is(err, moves.ErrBusy), errors.Is(err, moves.ErrInFlight):
		writeErr(w, http.StatusConflict, "conflict", err.Error())
	default:
		writeErr(w, http.StatusInternalServerError, "internal", err.Error())
	}
}

func (s *Server) handleWorkspaceMoveGet(w http.ResponseWriter, r *http.Request) {
	mv, err := s.moves.Get(r.Context(), s.workspaceID(r.Context(), r.PathValue("id")), r.PathValue("move"))
	if errors.Is(err, sql.ErrNoRows) {
		writeErr(w, http.StatusNotFound, "not_found", "move not found")
		return
	}
	if err != nil {
		writeErr(w, http.StatusInternalServerError, "internal", err.Error())
		return
	}
	writeJSON(w, http.StatusOK, mv)
}

// handleWorkspaceImport restores a workspace that another machine of the
// account sends (POST /v1/workspaces/{id}/move on that machine). The rows
// are in when the apps of the workspace are installed: their install goes on
// after the call, and a failure of an install goes on the row of its app.
func (s *Server) handleWorkspaceImport(w http.ResponseWriter, r *http.Request) {
	if a, ok := tools.ActorFrom(r.Context()); !ok || !a.IsMachine() {
		writeForbidden(w, "Only another machine of the account can send a workspace.")
		return
	}
	res, err := s.moves.Import(r.Context(), r.Body)
	switch {
	case err == nil:
	case errors.Is(err, moves.ErrVersion):
		writeErr(w, http.StatusBadRequest, "validation", err.Error())
		return
	case errors.Is(err, moves.ErrExists), errors.Is(err, moves.ErrNewer), errors.Is(err, moves.ErrNoFolder), errors.Is(err, moves.ErrAppName):
		writeErr(w, http.StatusConflict, "conflict", err.Error())
		return
	default:
		writeErr(w, http.StatusInternalServerError, "internal", err.Error())
		return
	}
	if s.apps != nil {
		// A store error here does not fail the reply: the workspace is here, and the next start of the daemon installs what is missing.
		if err := s.apps.Adopt(context.WithoutCancel(r.Context()), res.WorkspaceID); err != nil {
			s.log.ErrorContext(r.Context(), "workspace.import", "workspace_id", res.WorkspaceID, "err", err)
		}
	}
	writeJSON(w, http.StatusOK, res)
}

// moveTarget reads the machine field of a workspace move body and puts the
// body back. It fails closed: a body it cannot read counts as a machine move.
func moveTarget(r *http.Request) string {
	if r.Body == nil {
		return ""
	}
	body, err := io.ReadAll(io.LimitReader(r.Body, 1<<20))
	if err != nil {
		return "?"
	}
	r.Body = io.NopCloser(bytes.NewReader(body))
	var in struct {
		Machine string `json:"machine"`
	}
	if len(bytes.TrimSpace(body)) == 0 {
		return ""
	}
	if json.Unmarshal(body, &in) != nil {
		return "?"
	}
	return strings.TrimSpace(in.Machine)
}

// archivedGate refuses a write to a workspace that moved to another
// machine. Reads, the delete, and a retry of the move still pass.
func (s *Server) archivedGate(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.Method {
		case http.MethodGet, http.MethodHead, http.MethodOptions:
			next.ServeHTTP(w, r)
			return
		}
		ref := r.URL.Query().Get("workspace")
		if rest, ok := strings.CutPrefix(r.URL.Path, "/v1/workspaces/"); ok {
			id, sub, _ := strings.Cut(rest, "/")
			if (sub == "" && r.Method == http.MethodDelete) || sub == "move" || id == "import" {
				next.ServeHTTP(w, r)
				return
			}
			ref = id
		}
		if ref == "" || s.ws == nil {
			next.ServeHTTP(w, r)
			return
		}
		if to, ok := s.ws.MovedTo(r.Context(), ref); ok {
			writeErr(w, http.StatusConflict, "archived", "This workspace moved to "+to+".")
			return
		}
		next.ServeHTTP(w, r)
	})
}

func (s *Server) workspaceHasLiveRuns(ctx context.Context, wsID string) bool {
	if s.runs == nil {
		return false
	}
	_, live, err := s.runs.StatusByJob(ctx)
	if err != nil {
		return false
	}
	prefix := wsID + "/"
	for key, ids := range live {
		if strings.HasPrefix(key, prefix) && len(ids) > 0 {
			return true
		}
	}
	return false
}

func writeWorkspaceMoveErr(w http.ResponseWriter, err error) {
	switch {
	case errors.Is(err, workspaces.ErrNotFound):
		writeErr(w, http.StatusNotFound, "not_found", err.Error())
	case errors.Is(err, workspaces.ErrNested), errors.Is(err, workspaces.ErrContains),
		errors.Is(err, workspaces.ErrDestExists), errors.Is(err, workspaces.ErrDestInside),
		errors.Is(err, workspaces.ErrSrcInsideDest):
		writeErr(w, http.StatusConflict, "conflict", err.Error())
	default:
		writeErr(w, http.StatusBadRequest, "validation", err.Error())
	}
}

func (s *Server) handleWorkspaceDelete(w http.ResponseWriter, r *http.Request) {
	id := r.PathValue("id")
	var before []audience.Person
	if old, err := s.ws.Get(r.Context(), id); err == nil {
		before = old.People
	}
	if err := s.ws.Remove(r.Context(), id, r.URL.Query().Get("delete_folder") == "1"); err != nil {
		if errors.Is(err, workspaces.ErrNotFound) {
			writeErr(w, http.StatusNotFound, "not_found", err.Error())
			return
		}
		writeErr(w, http.StatusInternalServerError, "internal", err.Error())
		return
	}
	s.peopleChanged(r.Context(), before)
	writeJSON(w, http.StatusOK, map[string]any{"deleted": id})
}

// peopleChanged removes the password of each name of before that no workspace holds now, and ends what the browsers hold open.
func (s *Server) peopleChanged(ctx context.Context, before []audience.Person) {
	names := make([]string, len(before))
	for i, p := range before {
		names[i] = p.Name
	}
	// The change of the people is done. A password that stays opens no app.
	if err := s.signIn.PeopleRemoved(context.WithoutCancel(ctx), names); err != nil {
		s.log.WarnContext(ctx, "passwords of removed people", "err", err)
	}
	s.endViews()
}
