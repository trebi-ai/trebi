package api

import (
	"encoding/json"
	"errors"
	"net/http"
	"strconv"

	"github.com/trebi-ai/trebi/internal/secrets"
	"github.com/trebi-ai/trebi/internal/secretsvc"
	"github.com/trebi-ai/trebi/internal/store"
	"github.com/trebi-ai/trebi/internal/tools"
)

func (s *Server) routeSecrets(mux *http.ServeMux) {
	mux.HandleFunc("GET /v1/secrets", s.handleSecrets)
	mux.HandleFunc("PUT /v1/secrets/{name}", s.handleSecretPut)
	mux.HandleFunc("DELETE /v1/secrets/{name}", s.handleSecretDelete)
	mux.HandleFunc("GET /v1/secrets/sources", s.handleSecretSources)
	mux.HandleFunc("GET /v1/secrets/sources/{source}/items", s.handleSecretItems)
	mux.HandleFunc("POST /v1/secrets/sources/{source}/refresh", s.handleSecretRefresh)
	mux.HandleFunc("GET /v1/secrets/activity", s.handleSecretActivity)
}

// secretUse names the caller for the activity log.
func secretUse(r *http.Request) secrets.Use {
	if a, ok := tools.ActorFrom(r.Context()); ok && a.Kind != "" {
		return secrets.Use{Actor: a.Kind, RunID: a.RunID}
	}
	return secrets.Use{Actor: "user"}
}

// writeSecretErr maps an error of the secret service to a reply.
func writeSecretErr(w http.ResponseWriter, err error) {
	var locked *secrets.LockedError
	switch {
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
	})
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
	if rejectAnyAgentScope(w, r) {
		return
	}
	name := r.PathValue("name")
	if err := secrets.CheckUserName(name); err != nil {
		writeErr(w, http.StatusBadRequest, "validation", err.Error())
		return
	}
	if refuseOwnedSecret(w, name) {
		return
	}
	var body struct {
		Value  string `json:"value"`
		Source string `json:"source"`
		Ref    string `json:"ref"`
		Folder string `json:"folder"`
		Field  string `json:"field"`
	}
	if err := json.NewDecoder(r.Body).Decode(&body); err != nil {
		writeErr(w, http.StatusBadRequest, "validation", err.Error())
		return
	}
	if body.Source == "" && body.Ref != "" {
		writeErr(w, http.StatusBadRequest, "validation", "ref needs a source")
		return
	}
	b, err := s.secrets.Save(r.Context(), name, secretsvc.SaveIn{
		Value: secrets.Secret(body.Value), Source: body.Source, Ref: body.Ref, Folder: body.Folder, Field: body.Field,
	}, secretUse(r))
	if err != nil {
		writeSecretErr(w, err)
		return
	}
	s.appendBus(r.Context(), store.BusEvent{
		Topic: "secret.updated", Entity: "secret", EntityID: name, Action: "updated",
		Attrs: map[string]any{"name": name, "source": b.Source},
	})
	writeJSON(w, http.StatusOK, map[string]any{"name": name, "source": b.Source, "ref": b.Ref})
}

func (s *Server) handleSecretDelete(w http.ResponseWriter, r *http.Request) {
	if rejectAnyAgentScope(w, r) {
		return
	}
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
	if err := s.secrets.Delete(r.Context(), name, removeValue, secretUse(r)); err != nil {
		writeSecretErr(w, err)
		return
	}
	s.appendBus(r.Context(), store.BusEvent{
		Topic: "secret.deleted", Entity: "secret", EntityID: name, Action: "deleted",
		Attrs: map[string]any{"name": name, "source": source},
	})
	writeJSON(w, http.StatusOK, map[string]any{"deleted": name})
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
	page, err := s.secrets.Items(r.Context(), r.PathValue("source"), secrets.ItemFilter{
		Query: q.Get("query"), Folder: q.Get("folder"), Limit: parseLimit(r), Page: q.Get("cursor"),
	})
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
