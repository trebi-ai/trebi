package api

import (
	"errors"
	"net/http"

	"github.com/trebi-ai/trebi/internal/runitems"
	"github.com/trebi-ai/trebi/internal/skills"
)

func (s *Server) routeToolItems(mux *http.ServeMux) {
	mux.HandleFunc("GET /v1/tool-items", s.handleToolItems)
	mux.HandleFunc("PATCH /v1/tool-items", s.toolItemWrite(s.handleToolItemsSet))
	mux.HandleFunc("POST /v1/tool-items", s.toolItemWrite(s.handleToolItemAdd))
	mux.HandleFunc("GET /v1/tool-items/preview", s.handleToolItemsPreview)
	mux.HandleFunc("POST /v1/tool-items/seen", s.toolItemWrite(s.handleToolItemsSeen))
	mux.HandleFunc("GET /v1/tool-items/{id}", s.handleToolItemGet)
	mux.HandleFunc("PUT /v1/tool-items/{id}/text", s.toolItemWrite(s.handleToolItemEdit))
	mux.HandleFunc("DELETE /v1/tool-items/{id}", s.toolItemWrite(s.handleToolItemRemove))
	mux.HandleFunc("POST /v1/tool-items/{id}/copy", s.toolItemWrite(s.handleToolItemCopy))
	mux.HandleFunc("POST /v1/tool-items/{id}/login", s.toolItemWrite(s.handleToolItemLogin))
	mux.HandleFunc("POST /v1/tool-items/{id}/logout", s.toolItemWrite(s.handleToolItemLogout))
}

// BindRunItems swaps in the daemon's service of the run items.
func (s *Server) BindRunItems(i *runitems.Service) { bind(&s.runItems, i) }

// toolItemWrite refuses a job and an agent. An item changes all runs of this
// machine, so the rule is the one of a global skill.
func (s *Server) toolItemWrite(next http.HandlerFunc) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		if s.canWriteSkill(r.Context(), skills.GlobalRef("")) != nil {
			writeForbidden(w, "a run cannot change what runs get from this machine; only the user and the assistant can")
			return
		}
		next(w, r)
	}
}

// writeItemResult writes v, or maps the error to the error envelope.
func writeItemResult(w http.ResponseWriter, status int, v any, err error) {
	var field *runitems.FieldError
	switch {
	case err == nil && status == http.StatusNoContent:
		w.WriteHeader(status)
	case err == nil:
		writeJSON(w, status, v)
	case errors.As(err, &field):
		writeErrDetails(w, http.StatusBadRequest, "validation", err.Error(), map[string]any{"field": field.Field})
	case errors.Is(err, runitems.ErrNotFound):
		writeErr(w, http.StatusNotFound, "not_found", err.Error())
	case errors.Is(err, runitems.ErrLocked), errors.Is(err, runitems.ErrNameTaken), errors.Is(err, runitems.ErrNoLogin):
		writeErr(w, http.StatusConflict, "conflict", err.Error())
	case errors.Is(err, runitems.ErrChanged):
		writeErr(w, http.StatusPreconditionFailed, "precondition_failed", err.Error())
	case errors.Is(err, runitems.ErrDownload):
		writeErr(w, http.StatusBadGateway, "download_failed", err.Error())
	default:
		writeErr(w, http.StatusInternalServerError, "internal", err.Error())
	}
}

func (s *Server) handleToolItems(w http.ResponseWriter, r *http.Request) {
	l, err := s.runItems.List(r.Context(), r.URL.Query().Get("refresh") == "1")
	writeItemResult(w, http.StatusOK, l, err)
}

func (s *Server) handleToolItemsSet(w http.ResponseWriter, r *http.Request) {
	var b struct {
		Changes []runitems.Change `json:"changes"`
	}
	if !decodeBody(w, r, &b) {
		return
	}
	res, err := s.runItems.Set(r.Context(), b.Changes)
	writeItemResult(w, http.StatusOK, res, err)
}

func (s *Server) handleToolItemAdd(w http.ResponseWriter, r *http.Request) {
	var b runitems.AddRequest
	if !decodeBody(w, r, &b) {
		return
	}
	d, err := s.runItems.Add(r.Context(), b)
	writeItemResult(w, http.StatusCreated, d, err)
}

func (s *Server) handleToolItemsPreview(w http.ResponseWriter, r *http.Request) {
	p, err := s.runItems.Preview(r.Context(), r.URL.Query().Get("harness"))
	writeItemResult(w, http.StatusOK, p, err)
}

func (s *Server) handleToolItemsSeen(w http.ResponseWriter, r *http.Request) {
	var b struct {
		Reviewed bool `json:"reviewed"`
	}
	if !decodeBody(w, r, &b) {
		return
	}
	writeItemResult(w, http.StatusNoContent, nil, s.runItems.Seen(r.Context(), b.Reviewed))
}

func (s *Server) handleToolItemGet(w http.ResponseWriter, r *http.Request) {
	d, err := s.runItems.Get(r.Context(), r.PathValue("id"))
	writeItemResult(w, http.StatusOK, d, err)
}

func (s *Server) handleToolItemEdit(w http.ResponseWriter, r *http.Request) {
	var b struct {
		Text string `json:"text"`
		Hash string `json:"hash"`
	}
	if !decodeBody(w, r, &b) {
		return
	}
	d, err := s.runItems.Edit(r.Context(), r.PathValue("id"), b.Text, b.Hash)
	writeItemResult(w, http.StatusOK, d, err)
}

func (s *Server) handleToolItemRemove(w http.ResponseWriter, r *http.Request) {
	id := r.PathValue("id")
	d, err := s.runItems.Get(r.Context(), id)
	if err == nil {
		if d.Removable && agentConfirm(w, r, "removes "+d.Name+" from the runs of this machine") {
			return
		}
		err = s.runItems.Remove(r.Context(), id)
	}
	writeItemResult(w, http.StatusNoContent, nil, err)
}

func (s *Server) handleToolItemCopy(w http.ResponseWriter, r *http.Request) {
	var b struct {
		Name string `json:"name"`
	}
	if !decodeBody(w, r, &b) {
		return
	}
	res, err := s.runItems.Copy(r.Context(), r.PathValue("id"), b.Name)
	writeItemResult(w, http.StatusCreated, res, err)
}

func (s *Server) handleToolItemLogin(w http.ResponseWriter, r *http.Request) {
	start, err := s.runItems.Login(r.Context(), r.PathValue("id"))
	writeItemResult(w, http.StatusOK, start, err)
}

func (s *Server) handleToolItemLogout(w http.ResponseWriter, r *http.Request) {
	it, err := s.runItems.Logout(r.Context(), r.PathValue("id"))
	writeItemResult(w, http.StatusOK, it, err)
}
