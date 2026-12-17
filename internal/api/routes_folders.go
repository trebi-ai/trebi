package api

import (
	"encoding/json"
	"errors"
	"net/http"
	"strconv"
	"strings"
	"unicode/utf8"

	"github.com/trebi-ai/trebi/internal/folders"
	"github.com/trebi-ai/trebi/internal/workspaces"
)

func (s *Server) routeFolders(mux *http.ServeMux) {
	mux.HandleFunc("GET /v1/workspaces/{id}/linked-folders", s.handleFoldersList)
	mux.HandleFunc("POST /v1/workspaces/{id}/linked-folders", s.handleFolderAdd)
	mux.HandleFunc("PATCH /v1/workspaces/{id}/linked-folders/{fid}", s.handleFolderSet)
	mux.HandleFunc("DELETE /v1/workspaces/{id}/linked-folders/{fid}", s.handleFolderRemove)
	mux.HandleFunc("GET /v1/linked-folders", s.handleFoldersAll)
	mux.HandleFunc("GET /v1/linked-folders/resolve", s.handleFolderResolve)
	mux.HandleFunc("GET /v1/linked-folders/apps", s.handleFolderApps)
	mux.HandleFunc("PUT /v1/linked-folders/apps", s.handleFolderAppsSet)
}

// maxResolveMessageRunes caps the message of the resolve route.
const maxResolveMessageRunes = 2000

func (s *Server) handleFolderResolve(w http.ResponseWriter, r *http.Request) {
	q := r.URL.Query()
	message := q.Get("message")
	if utf8.RuneCountInString(message) > maxResolveMessageRunes {
		message = string([]rune(message)[:maxResolveMessageRunes])
	}
	detailRaw := strings.TrimSpace(q.Get("detail"))
	detail := detailRaw == "1" || strings.EqualFold(detailRaw, "true")
	res, err := s.folders.Resolve(r.Context(), folders.ResolveQuery{
		Path: q.Get("path"), Message: message,
		Context: folders.Context(q.Get("context")), Detail: detail,
		App: q.Get("app"), Event: q.Get("event"), Source: q.Get("source"),
	})
	if err != nil {
		writeFolderErr(w, err)
		return
	}
	writeJSON(w, http.StatusOK, res)
}

// BindFolders swaps in the daemon's folders service.
func (s *Server) BindFolders(f *folders.Service) { bind(&s.folders, f) }

// writeFolderErr maps a folder link error to the error envelope.
func writeFolderErr(w http.ResponseWriter, err error) {
	var fe *folders.FieldError
	switch {
	case errors.As(err, &fe):
		writeErrDetails(w, http.StatusBadRequest, "validation", err.Error(), map[string]string{"field": fe.Field})
	case errors.Is(err, folders.ErrConflict):
		writeErr(w, http.StatusConflict, "conflict", err.Error())
	case errors.Is(err, folders.ErrNotFound), errors.Is(err, workspaces.ErrNotFound):
		writeErr(w, http.StatusNotFound, "not_found", err.Error())
	case errors.Is(err, folders.ErrUnsupported):
		writeErr(w, http.StatusBadRequest, "validation", err.Error())
	case errors.Is(err, folders.ErrInvalid):
		writeErr(w, http.StatusBadRequest, "validation", err.Error())
	default:
		writeErr(w, http.StatusInternalServerError, "internal", err.Error())
	}
}

func folderListLimit(r *http.Request) (int, error) {
	raw := r.URL.Query().Get("limit")
	if raw == "" {
		return 0, nil
	}
	n, err := strconv.Atoi(raw)
	if err != nil {
		return 0, &folders.FieldError{Field: "limit", Msg: "must be a number"}
	}
	return n, nil
}

func (s *Server) handleFoldersList(w http.ResponseWriter, r *http.Request) {
	limit, err := folderListLimit(r)
	if err != nil {
		writeFolderErr(w, err)
		return
	}
	items, truncated, err := s.folders.List(r.Context(), folders.ListOpts{
		WorkspaceID: s.workspaceID(r.Context(), r.PathValue("id")),
		Path:        r.URL.Query().Get("path"),
		Limit:       limit,
	})
	if err != nil {
		writeFolderErr(w, err)
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"items": items, "truncated": truncated})
}

func (s *Server) handleFoldersAll(w http.ResponseWriter, r *http.Request) {
	limit, err := folderListLimit(r)
	if err != nil {
		writeFolderErr(w, err)
		return
	}
	items, truncated, err := s.folders.List(r.Context(), folders.ListOpts{
		Path:  r.URL.Query().Get("path"),
		Limit: limit,
	})
	if err != nil {
		writeFolderErr(w, err)
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"items": items, "truncated": truncated})
}

func (s *Server) handleFolderApps(w http.ResponseWriter, r *http.Request) {
	apps, err := s.folders.Apps(r.Context())
	if err != nil {
		writeFolderErr(w, err)
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"apps": apps})
}

func (s *Server) handleFolderAppsSet(w http.ResponseWriter, r *http.Request) {
	var body struct {
		App string `json:"app"`
		On  *bool  `json:"on"`
	}
	if err := json.NewDecoder(r.Body).Decode(&body); err != nil {
		writeErr(w, http.StatusBadRequest, "validation", err.Error())
		return
	}
	if body.On == nil {
		writeErrDetails(w, http.StatusBadRequest, "validation", "on is required", map[string]string{"field": "on"})
		return
	}
	apps, err := s.folders.SetApp(r.Context(), folders.AppName(body.App), *body.On)
	if err != nil {
		writeFolderErr(w, err)
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"apps": apps})
}

func (s *Server) handleFolderAdd(w http.ResponseWriter, r *http.Request) {
	var body struct {
		Path    string `json:"path"`
		Agent   string `json:"agent"`
		Context string `json:"context"`
	}
	if err := json.NewDecoder(r.Body).Decode(&body); err != nil {
		writeErr(w, http.StatusBadRequest, "validation", err.Error())
		return
	}
	link, err := s.folders.Add(r.Context(), r.PathValue("id"), folders.AddInput{
		Path: body.Path, Agent: body.Agent, Context: folders.Context(body.Context),
	})
	if err != nil {
		writeFolderErr(w, err)
		return
	}
	writeJSON(w, http.StatusCreated, link)
}

func (s *Server) handleFolderSet(w http.ResponseWriter, r *http.Request) {
	var body struct {
		Agent   *string `json:"agent"`
		Context *string `json:"context"`
	}
	if err := json.NewDecoder(r.Body).Decode(&body); err != nil {
		writeErr(w, http.StatusBadRequest, "validation", err.Error())
		return
	}
	p := folders.Patch{Agent: body.Agent}
	if body.Context != nil {
		c := folders.Context(*body.Context)
		p.Context = &c
	}
	link, err := s.folders.Set(r.Context(), r.PathValue("id"), r.PathValue("fid"), p)
	if err != nil {
		writeFolderErr(w, err)
		return
	}
	writeJSON(w, http.StatusOK, link)
}

func (s *Server) handleFolderRemove(w http.ResponseWriter, r *http.Request) {
	fid := r.PathValue("fid")
	if err := s.folders.Remove(r.Context(), r.PathValue("id"), fid); err != nil {
		writeFolderErr(w, err)
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"deleted": fid})
}
