package api

import (
	"cmp"
	"encoding/json"
	"errors"
	"maps"
	"net"
	"net/http"
	"net/url"
	"slices"
	"strconv"

	"github.com/trebi-ai/trebi/internal/connectors/manifest"
	"github.com/trebi-ai/trebi/internal/entitle"
	"github.com/trebi-ai/trebi/internal/secrets"
	"github.com/trebi-ai/trebi/internal/secretsvc"
	"github.com/trebi-ai/trebi/internal/store"
	"github.com/trebi-ai/trebi/internal/tools"
)

func (s *Server) routeSecrets(mux *http.ServeMux) {
	mux.HandleFunc("GET /v1/secrets", s.handleSecrets)
	mux.HandleFunc("PUT /v1/secrets/{name}", s.handleSecretPut)
	mux.HandleFunc("DELETE /v1/secrets/{name}", s.handleSecretDelete)
	mux.HandleFunc("POST /v1/secrets/requests", s.handleSecretRequest)
	mux.HandleFunc("GET /v1/secrets/sources", s.handleSecretSources)
	mux.HandleFunc("GET /v1/secrets/sources/{source}/actions", s.handleSecretActions)
	mux.HandleFunc("PUT /v1/secrets/sources/{source}/actions/{action}", s.handleSecretActionState)
	mux.HandleFunc("PUT /v1/secrets/sources/{source}/folders", s.handleSecretFolders)
	mux.HandleFunc("GET /v1/secrets/sources/{source}/items", s.handleSecretItems)
	mux.HandleFunc("POST /v1/secrets/sources/{source}/refresh", s.handleSecretRefresh)
	mux.HandleFunc("GET /v1/secrets/activity", s.handleSecretActivity)
	s.routeSecretExec(mux)
}

// routeSecretExec holds the only routes that return values.
func (s *Server) routeSecretExec(mux *http.ServeMux) {
	mux.HandleFunc("POST /v1/secrets/exec", s.handleSecretExec)
	mux.HandleFunc("GET /v1/secrets/exec/{request_id}", s.handleSecretExecState)
}

// secretActor names the caller. No actor, or a phone, is the user.
func secretActor(r *http.Request) secretsvc.Actor {
	if a, ok := tools.ActorFrom(r.Context()); ok && a.Kind != "" {
		return secretsvc.Actor{Kind: a.Kind, RunID: a.RunID, JobID: a.JobID, Name: cmp.Or(a.Job, a.Name)}
	}
	return secretsvc.Actor{}
}

// settingsLink is the page where the user adds a secret by hand.
func settingsLink(name string) string { return "/settings/secrets?add=" + url.QueryEscape(name) }

// writeSecretNoRun tells a caller with no run to ask the user in Settings.
func writeSecretNoRun(w http.ResponseWriter, name string) {
	writeErrDetails(w, http.StatusForbidden, "forbidden", "Ask the user to add "+name+" in Settings › Secrets.",
		map[string]string{"link": settingsLink(name)})
}

// writeSecretPlan tells a caller on the free plan to send the user to Settings.
func writeSecretPlan(w http.ResponseWriter, name string) {
	writeErrDetails(w, http.StatusPaymentRequired, "plan_required",
		"Asking the user for a secret needs Trebi Pro. Ask the user to add "+name+" in Settings › Secrets.",
		map[string]string{"feature": string(entitle.Requests), "link": settingsLink(name)})
}

// userOnly refuses every caller except the user and the phone.
func userOnly(w http.ResponseWriter, r *http.Request, msg string) bool {
	if a, ok := tools.ActorFrom(r.Context()); ok && a.Kind != tools.ActorMobile {
		writeForbidden(w, msg)
		return true
	}
	return false
}

// writeSecretErr maps an error of the secret service to a reply.
func writeSecretErr(w http.ResponseWriter, err error) {
	var locked *secrets.LockedError
	switch {
	case errors.Is(err, secrets.ErrActionOff):
		writeErr(w, http.StatusForbidden, "secret_action_off", err.Error())
	case errors.Is(err, secretsvc.ErrFixedAction), errors.Is(err, secretsvc.ErrBadAction), errors.Is(err, secretsvc.ErrBadState),
		errors.Is(err, secretsvc.ErrNoFolders), errors.Is(err, secretsvc.ErrUnknownFolder),
		errors.Is(err, secretsvc.ErrNeedReason), errors.Is(err, secretsvc.ErrNotAsk), errors.Is(err, secretsvc.ErrBadExec):
		writeErr(w, http.StatusBadRequest, "validation", err.Error())
	case errors.Is(err, secretsvc.ErrStepRun):
		writeErr(w, http.StatusConflict, codeStepCannotAsk, err.Error()+".")
	case errors.Is(err, secretsvc.ErrNoRequest):
		writeErr(w, http.StatusNotFound, "not_found", err.Error())
	case errors.Is(err, secretsvc.ErrRequestClosed):
		writeErr(w, http.StatusConflict, "conflict", err.Error())
	case errors.As(err, &locked):
		writeErrDetails(w, http.StatusConflict, "source_locked", err.Error(),
			map[string]any{"sources": locked.Sources, "names": locked.Names})
	case errors.Is(err, secrets.ErrBadPage):
		writeErr(w, http.StatusBadRequest, "validation", err.Error())
	case errors.Is(err, secretsvc.ErrUnknownSource), errors.Is(err, secretsvc.ErrNoItem):
		writeErr(w, http.StatusNotFound, "not_found", err.Error())
	case errors.Is(err, secretsvc.ErrNeedValue), errors.Is(err, secretsvc.ErrNotConnector):
		writeErr(w, http.StatusBadRequest, "validation", err.Error())
	case errors.Is(err, secretsvc.ErrFolderShared):
		writeForbidden(w, err.Error())
	default:
		writeErr(w, http.StatusInternalServerError, "internal", err.Error())
	}
}

func (s *Server) handleSecrets(w http.ResponseWriter, r *http.Request) {
	q := r.URL.Query()
	managed, _ := strconv.ParseBool(q.Get("managed"))
	page, err := s.secrets.List(r.Context(), secrets.Filter{
		Query: q.Get("query"), Source: q.Get("source"), Folder: q.Get("folder"),
		Limit: parseLimit(r), Page: q.Get("cursor"), Managed: managed,
	}, secretActor(r))
	if err != nil {
		writeSecretErr(w, err)
		return
	}
	if page.Items == nil {
		page.Items = []secrets.Item{}
	}
	writeJSON(w, http.StatusOK, map[string]any{"items": page.Items, "total": page.Total, "next_cursor": page.Next})
}

func (s *Server) handleSecretPut(w http.ResponseWriter, r *http.Request) {
	name := r.PathValue("name")
	if err := secrets.CheckUserName(name); err != nil {
		writeErr(w, http.StatusBadRequest, "validation", err.Error())
		return
	}
	if refuseOwnedSecret(w, name) {
		return
	}
	var body struct {
		Value       string `json:"value"`
		Source      string `json:"source"`
		Ref         string `json:"ref"`
		Folder      string `json:"folder"`
		Field       string `json:"field"`
		RequestID   string `json:"request_id"`
		UseExisting string `json:"use_existing"`
	}
	if err := json.NewDecoder(r.Body).Decode(&body); err != nil {
		writeErr(w, http.StatusBadRequest, "validation", err.Error())
		return
	}
	if body.Source == "" && body.Ref != "" {
		writeErr(w, http.StatusBadRequest, "validation", "ref needs a source")
		return
	}
	in := secretsvc.SaveIn{Value: secrets.Secret(body.Value), Source: body.Source, Ref: body.Ref, Folder: body.Folder, Field: body.Field}
	if body.RequestID != "" || body.UseExisting != "" {
		s.answerSecretRequest(w, r, name, body.RequestID, body.UseExisting, in)
		return
	}
	out, err := s.secrets.Save(r.Context(), name, in, secretActor(r))
	if err != nil {
		s.writeSecretWriteErr(w, err, name)
		return
	}
	if out.State == secrets.OutcomePending {
		s.writeSecretPending(w, r, name, cmp.Or(body.Source, secrets.SourceTrebi), out.RequestID)
		return
	}
	s.appendBus(r.Context(), store.BusEvent{
		Topic: "secret.updated", Entity: "secret", EntityID: name, Action: "updated",
		Attrs: map[string]any{"name": name, "source": out.Binding.Source},
	})
	writeJSON(w, http.StatusOK, map[string]any{"name": name, "source": out.Binding.Source, "ref": out.Binding.Ref})
}

// answerSecretRequest saves the value of a secret request. Only the user answers.
func (s *Server) answerSecretRequest(w http.ResponseWriter, r *http.Request, name, requestID, useExisting string, in secretsvc.SaveIn) {
	if userOnly(w, r, "only the user can answer a secret request") {
		return
	}
	if requestID == "" {
		writeErr(w, http.StatusBadRequest, "validation", "use_existing needs a request_id")
		return
	}
	if err := s.secrets.Fulfil(r.Context(), requestID, name, in, useExisting); err != nil {
		writeSecretErr(w, err)
		return
	}
	b := s.secrets.Bindings(r.Context(), []string{name})[name]
	source, ref := secrets.SourceTrebi, name
	if b.Name != "" {
		source, ref = b.Source, b.Ref
	}
	s.appendBus(r.Context(), store.BusEvent{
		Topic: "secret.updated", Entity: "secret", EntityID: name, Action: "updated",
		Attrs: map[string]any{"name": name, "source": source},
	})
	writeJSON(w, http.StatusOK, map[string]any{"name": name, "source": source, "ref": ref})
}

// writeSecretWriteErr maps the error of a save or a delete. A caller with no
// run, or on the free plan, gets the Settings link.
func (s *Server) writeSecretWriteErr(w http.ResponseWriter, err error, name string) {
	switch {
	case errors.Is(err, secretsvc.ErrNoRun):
		writeSecretNoRun(w, name)
	case errors.Is(err, secretsvc.ErrPlan):
		writeSecretPlan(w, name)
	default:
		writeSecretErr(w, err)
	}
}

// writeSecretPending answers 202 and tells the bus that a name waits.
func (s *Server) writeSecretPending(w http.ResponseWriter, r *http.Request, name, source, requestID string) {
	s.appendBus(r.Context(), store.BusEvent{
		Topic: "secret.pending", Entity: "secret", EntityID: name, Action: "pending",
		Attrs: map[string]any{"name": name, "source": source, "request_id": requestID},
	})
	writeJSON(w, http.StatusAccepted, map[string]any{"name": name, "state": "pending", "request_id": requestID})
}

func (s *Server) handleSecretDelete(w http.ResponseWriter, r *http.Request) {
	name := r.PathValue("name")
	if err := secrets.CheckUserName(name); err != nil {
		writeErr(w, http.StatusBadRequest, "validation", err.Error())
		return
	}
	if refuseOwnedSecret(w, name) {
		return
	}
	removeValue, _ := strconv.ParseBool(r.URL.Query().Get("remove_value"))
	source := secrets.SourceTrebi
	if b, ok := s.secrets.Bindings(r.Context(), []string{name})[name]; ok {
		source = b.Source
	}
	out, err := s.secrets.Delete(r.Context(), name, removeValue, secretActor(r))
	if err != nil {
		s.writeSecretWriteErr(w, err, name)
		return
	}
	if out.State == secrets.OutcomePending {
		s.writeSecretPending(w, r, name, source, out.RequestID)
		return
	}
	s.appendBus(r.Context(), store.BusEvent{
		Topic: "secret.deleted", Entity: "secret", EntityID: name, Action: "deleted",
		Attrs: map[string]any{"name": name, "source": source},
	})
	writeJSON(w, http.StatusOK, map[string]any{"deleted": name})
}

func (s *Server) handleSecretRequest(w http.ResponseWriter, r *http.Request) {
	var body struct {
		Name   string `json:"name"`
		Reason string `json:"reason"`
		Source string `json:"source"`
	}
	if err := json.NewDecoder(r.Body).Decode(&body); err != nil {
		writeErr(w, http.StatusBadRequest, "validation", err.Error())
		return
	}
	if err := secrets.CheckUserName(body.Name); err != nil {
		writeErr(w, http.StatusBadRequest, "validation", err.Error())
		return
	}
	if refuseOwnedSecret(w, body.Name) {
		return
	}
	id, err := s.secrets.Request(r.Context(), secretActor(r), body.Name, body.Reason, body.Source)
	if err != nil {
		s.writeSecretWriteErr(w, err, body.Name)
		return
	}
	s.appendBus(r.Context(), store.BusEvent{
		Topic: "secret.requested", Entity: "secret", EntityID: body.Name, Action: "requested",
		Attrs: map[string]any{"name": body.Name, "request_id": id},
	})
	writeJSON(w, http.StatusCreated, map[string]any{"name": body.Name, "request_id": id, "state": "waiting"})
}

// localCaller reports whether the request comes from a process on this
// machine. It fails closed: an in-process call (/mcp, the native loop, the
// relay) has no socket address, and a phone or remote client is never local.
func localCaller(r *http.Request) bool {
	if a, ok := tools.ActorFrom(r.Context()); ok && (a.Kind == tools.ActorMobile || a.Kind == tools.ActorRemote) {
		return false
	}
	if r.Header.Get("X-Forwarded-For") != "" {
		return false
	}
	host, _, err := net.SplitHostPort(r.RemoteAddr)
	if err != nil {
		return false
	}
	ip := net.ParseIP(host)
	return ip != nil && ip.IsLoopback()
}

// handleSecretExec gives the values of secrets to the CLI of one command. It
// is the only route that returns values. The reply is never cached, the audit
// log never holds the body, and the values join the redact set of the run
// before the reply leaves.
func (s *Server) handleSecretExec(w http.ResponseWriter, r *http.Request) {
	if !localCaller(r) {
		writeForbidden(w, "secret exec works only on this machine")
		return
	}
	var body struct {
		Names  map[string]string `json:"names"`
		Reason string            `json:"reason"`
	}
	if err := json.NewDecoder(r.Body).Decode(&body); err != nil {
		writeErr(w, http.StatusBadRequest, "validation", err.Error())
		return
	}
	names := slices.Sorted(maps.Values(body.Names))
	first := ""
	if len(names) > 0 {
		first = names[0]
	}
	by := secretActor(r)
	x, err := s.secrets.Exec(r.Context(), by, secretsvc.ExecIn{Names: body.Names, Reason: body.Reason})
	if err != nil {
		s.writeSecretWriteErr(w, err, first)
		return
	}
	if x.Outcome.State == secrets.OutcomePending {
		s.writeSecretPending(w, r, first, "", x.Outcome.RequestID)
		return
	}
	if by.RunID != "" {
		s.runs.HoldSecrets(by.RunID, x.Used)
	}
	w.Header().Set("Cache-Control", "no-store")
	writeJSON(w, http.StatusOK, map[string]any{"env": x.Env})
}

// handleSecretExecState tells if the user answered an exec request. It
// returns no value. The CLI sends the same exec again to get the values.
func (s *Server) handleSecretExecState(w http.ResponseWriter, r *http.Request) {
	id := r.PathValue("request_id")
	state, err := s.secrets.ExecState(r.Context(), secretActor(r), id, parseWait(r))
	if err != nil {
		writeSecretErr(w, err)
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"state": state, "request_id": id})
}

func (s *Server) handleSecretActions(w http.ResponseWriter, r *http.Request) {
	list, err := s.secrets.Actions(r.Context(), r.PathValue("source"))
	if err != nil {
		writeSecretErr(w, err)
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"actions": list})
}

func (s *Server) handleSecretActionState(w http.ResponseWriter, r *http.Request) {
	if userOnly(w, r, "only the user can change what agents can do") {
		return
	}
	var body struct {
		State manifest.OpState `json:"state"`
	}
	if err := json.NewDecoder(r.Body).Decode(&body); err != nil {
		writeErr(w, http.StatusBadRequest, "validation", err.Error())
		return
	}
	source := r.PathValue("source")
	if err := s.secrets.SetAction(r.Context(), source, secrets.Action(r.PathValue("action")), body.State); err != nil {
		writeSecretErr(w, err)
		return
	}
	list, err := s.secrets.Actions(r.Context(), source)
	if err != nil {
		writeSecretErr(w, err)
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"actions": list})
}

func (s *Server) handleSecretFolders(w http.ResponseWriter, r *http.Request) {
	if userOnly(w, r, "only the user can change what agents can do") {
		return
	}
	var body struct {
		Folders []string `json:"folders"`
	}
	if err := json.NewDecoder(r.Body).Decode(&body); err != nil {
		writeErr(w, http.StatusBadRequest, "validation", err.Error())
		return
	}
	source := r.PathValue("source")
	if err := s.secrets.SetFolders(r.Context(), source, body.Folders); err != nil {
		writeSecretErr(w, err)
		return
	}
	src, err := s.secrets.Refresh(r.Context(), source)
	if err != nil {
		writeSecretErr(w, err)
		return
	}
	writeJSON(w, http.StatusOK, src)
}

func (s *Server) handleSecretSources(w http.ResponseWriter, r *http.Request) {
	list, err := s.secrets.Sources(r.Context())
	if err != nil {
		writeSecretErr(w, err)
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"sources": list})
}

func (s *Server) handleSecretItems(w http.ResponseWriter, r *http.Request) {
	q := r.URL.Query()
	unscoped, _ := strconv.ParseBool(q.Get("all"))
	page, err := s.secrets.Items(r.Context(), r.PathValue("source"), secrets.ItemFilter{
		Query: q.Get("query"), Folder: q.Get("folder"), Limit: parseLimit(r), Page: q.Get("cursor"),
		Unscoped: unscoped,
	}, secretActor(r))
	if err != nil {
		writeSecretErr(w, err)
		return
	}
	if page.Items == nil {
		page.Items = []secrets.SourceItem{}
	}
	writeJSON(w, http.StatusOK, map[string]any{"items": page.Items, "total": page.Total, "next_cursor": page.Next})
}

func (s *Server) handleSecretRefresh(w http.ResponseWriter, r *http.Request) {
	src, err := s.secrets.Refresh(r.Context(), r.PathValue("source"))
	if err != nil {
		writeSecretErr(w, err)
		return
	}
	writeJSON(w, http.StatusOK, src)
}

func (s *Server) handleSecretActivity(w http.ResponseWriter, r *http.Request) {
	q := r.URL.Query()
	list, next, err := s.secrets.Activity(r.Context(), q.Get("source"), q.Get("name"), parseLimit(r), q.Get("cursor"))
	if err != nil {
		writeSecretErr(w, err)
		return
	}
	if list == nil {
		list = []secrets.Activity{}
	}
	writeJSON(w, http.StatusOK, map[string]any{"items": list, "next_cursor": next})
}

// refuseOwnedSecret answers 409 for a user write to a name that Trebi writes.
func refuseOwnedSecret(w http.ResponseWriter, name string) bool {
	o, ok := secrets.OwnerOf(name, harnessLabeler())
	if ok {
		writeErr(w, http.StatusConflict, "conflict", name+" is managed by Trebi. Change it in "+o.Label+".")
	}
	return ok
}
