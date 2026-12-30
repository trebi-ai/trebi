package api

import (
	"database/sql"
	"errors"
	"mime"
	"net/http"
	"net/url"
	"os"
	"path"
	"strings"
	"time"

	"github.com/trebi-ai/trebi/internal/backup"
	"github.com/trebi-ai/trebi/internal/cloudlink"
	"github.com/trebi-ai/trebi/internal/entitle"
	"github.com/trebi-ai/trebi/internal/home"
	"github.com/trebi-ai/trebi/internal/machines"
	"github.com/trebi-ai/trebi/internal/moves"
	"github.com/trebi-ai/trebi/internal/tools"
)

func (s *Server) routeBackups(mux *http.ServeMux) {
	mux.HandleFunc("GET /v1/backups", s.handleBackupStatus)
	mux.HandleFunc("PATCH /v1/backups", s.handleBackupSet)
	mux.HandleFunc("POST /v1/backups/run", s.handleBackupRun)
	mux.HandleFunc("GET /v1/backups/storage", s.handleBackupStorage)
	mux.HandleFunc("PUT /v1/backups/left-out", s.handleBackupLeftOut)
	mux.HandleFunc("GET /v1/backups/sets", s.handleBackupSets)
	mux.HandleFunc("GET /v1/backups/sets/{set}/days", s.handleBackupDays)
	mux.HandleFunc("DELETE /v1/backups/sets/{set}", s.handleBackupSetDelete)
	mux.HandleFunc("GET /v1/backups/ops/{id}", s.handleBackupOp)
	mux.HandleFunc("POST /v1/backups/ops/{id}/cancel", s.handleBackupCancel)
	mux.HandleFunc("POST /v1/backups/files", s.handleBackupFileSave)
	mux.HandleFunc("GET /v1/backups/sets/{set}/days/{id}", s.handleBackupDay)
	mux.HandleFunc("GET /v1/backups/sets/{set}/days/{id}/files/{part}", s.handleBackupDayFiles)
	mux.HandleFunc("POST /v1/backups/files/open", s.handleBackupFileOpen)
	mux.HandleFunc("POST /v1/backups/restore", s.handleBackupRestore)
	mux.HandleFunc("GET /v1/backups/needs", s.handleBackupNeeds)
	mux.HandleFunc("POST /v1/backups/start", s.handleBackupStart)

	// Only a person on this machine gets the recovery key, or a file that it opens.
	mux.HandleFunc("GET /v1/backups/files/{op}", s.byPerson(s.handleBackupFile))
	mux.HandleFunc("POST /v1/backups/reset", s.byPerson(s.handleBackupReset))
	mux.HandleFunc("POST /v1/backups/key", s.byPerson(s.handleBackupKeyMake))
	mux.HandleFunc("PUT /v1/backups/key", s.byPerson(s.handleBackupKeyEnter))
	mux.HandleFunc("POST /v1/backups/key/reveal", s.byPerson(s.handleBackupKeyReveal))
	mux.HandleFunc("POST /v1/backups/key/saved", s.byPerson(s.handleBackupKeySaved))
	mux.HandleFunc("POST /v1/backups/key/fetch", s.byPerson(s.handleBackupKeyFetch))
	mux.HandleFunc("POST /v1/backups/key/peer", s.handleBackupKeyPeer)
}

// ownMachineOnly names the routes that never go to another machine. That
// machine sees the browser of a person as a machine, and would give its key.
func ownMachineOnly(p string) bool {
	p = path.Clean(p)
	return p == "/v1/backups/reset" || p == "/v1/backups/key" ||
		strings.HasPrefix(p, "/v1/backups/key/") || strings.HasPrefix(p, "/v1/backups/files/")
}

// byPerson passes only a person on this machine. onThisMachine is not enough,
// because the assistant passes it.
func (s *Server) byPerson(next http.HandlerFunc) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		if _, ok := tools.ActorFrom(r.Context()); ok || !onThisMachine(r) {
			writeForbidden(w, "Only a person on this machine can do this, in Settings, Backups.")
			return
		}
		next(w, r)
	}
}

func writeBackupErr(w http.ResponseWriter, err error) {
	var api *cloudlink.APIError
	errors.As(err, &api)
	var busy *cloudlink.RetryAfterError
	var down *url.Error
	var fault *backup.Fault
	cloudCode := func(code string) bool { return api != nil && api.Code == code }
	switch {
	case errors.As(err, &fault):
		writeErrDetails(w, http.StatusConflict, fault.Code, fault.Message, fault.Details())
	case errors.Is(err, backup.ErrInvalid):
		writeErr(w, http.StatusBadRequest, "validation", err.Error())
	case errors.Is(err, sql.ErrNoRows), cloudCode("not_found"):
		writeErr(w, http.StatusNotFound, "not_found", err.Error())
	case errors.Is(err, machines.ErrNotFound):
		writeErr(w, http.StatusNotFound, "not_found", err.Error())
	case errors.Is(err, backup.ErrNoPlan), cloudCode(cloudlink.CodeBackupRequired):
		writePlanRequired(w, entitle.Backup)
	case errors.Is(err, backup.ErrKeyNotSaved):
		writeErrDetails(w, http.StatusConflict, "key_not_saved", "Save the recovery key first.", map[string]string{"link": "/settings/backups"})
	case errors.Is(err, backup.ErrKeyMissing):
		writeErr(w, http.StatusConflict, "key_missing", "This machine has no recovery key.")
	case errors.Is(err, backup.ErrKeyMismatch), cloudCode(cloudlink.CodeKeyMismatch):
		writeErr(w, http.StatusConflict, "key_mismatch", "Another recovery key made the backups of this account.")
	case errors.Is(err, backup.ErrBusy), errors.Is(err, backup.ErrArchived), errors.Is(err, moves.ErrInFlight), errors.Is(err, moves.ErrNoFolder):
		writeErr(w, http.StatusConflict, "conflict", err.Error())
	case errors.Is(err, cloudlink.ErrNotLinked):
		writeErr(w, http.StatusConflict, "not_linked", "Link this machine to Trebi Cloud first.")
	case errors.Is(err, machines.ErrNoLink):
		writeErr(w, http.StatusConflict, "not_connected", "Connect to the other machine first.")
	case api != nil, errors.As(err, &busy), errors.As(err, &down), errors.Is(err, backup.ErrPeer):
		writeErr(w, http.StatusBadGateway, "unavailable", err.Error())
	default:
		writeErr(w, http.StatusInternalServerError, "internal", err.Error())
	}
}

// writeBackup writes the reply of a backup call, or its error.
func writeBackup(w http.ResponseWriter, status int, body any, err error) {
	switch {
	case err != nil:
		writeBackupErr(w, err)
	case status == http.StatusNoContent:
		w.WriteHeader(status)
	default:
		writeJSON(w, status, body)
	}
}

func (s *Server) handleBackupStatus(w http.ResponseWriter, r *http.Request) {
	st, err := s.backup.Status(r.Context())
	writeBackup(w, http.StatusOK, st, err)
}

func (s *Server) handleBackupSet(w http.ResponseWriter, r *http.Request) {
	var p backup.Patch
	if !decodeBody(w, r, &p) {
		return
	}
	st, err := s.backup.Set(r.Context(), p)
	writeBackup(w, http.StatusOK, st, err)
}

func (s *Server) handleBackupRun(w http.ResponseWriter, r *http.Request) {
	var body struct {
		Set string `json:"set"`
	}
	if !decodeBody(w, r, &body) {
		return
	}
	op, err := s.backup.Run(r.Context(), body.Set)
	writeBackup(w, http.StatusAccepted, op, err)
}

func (s *Server) handleBackupStorage(w http.ResponseWriter, r *http.Request) {
	st, err := s.backup.Storage(r.Context())
	writeBackup(w, http.StatusOK, st, err)
}

func (s *Server) handleBackupLeftOut(w http.ResponseWriter, r *http.Request) {
	var body struct {
		WorkspaceID string `json:"workspace_id"`
		Path        string `json:"path"`
		Out         bool   `json:"out"`
	}
	if !decodeBody(w, r, &body) {
		return
	}
	if err := s.backup.LeaveOut(r.Context(), body.WorkspaceID, body.Path, body.Out); err != nil {
		writeBackupErr(w, err)
		return
	}
	s.handleBackupStorage(w, r)
}

func (s *Server) handleBackupSets(w http.ResponseWriter, r *http.Request) {
	sets, err := s.backup.Sets(r.Context())
	writeBackup(w, http.StatusOK, sets, err)
}

func (s *Server) handleBackupDays(w http.ResponseWriter, r *http.Request) {
	days, err := s.backup.Days(r.Context(), r.PathValue("set"))
	writeBackup(w, http.StatusOK, map[string]any{"days": days}, err)
}

func (s *Server) handleBackupSetDelete(w http.ResponseWriter, r *http.Request) {
	writeBackup(w, http.StatusNoContent, nil, s.backup.DeleteSet(r.Context(), r.PathValue("set")))
}

func (s *Server) handleBackupOp(w http.ResponseWriter, r *http.Request) {
	op, err := s.backup.Op(r.Context(), r.PathValue("id"))
	writeBackup(w, http.StatusOK, op, err)
}

func (s *Server) handleBackupCancel(w http.ResponseWriter, r *http.Request) {
	op, err := s.backup.Cancel(r.Context(), r.PathValue("id"))
	writeBackup(w, http.StatusOK, op, err)
}

func (s *Server) handleBackupFileSave(w http.ResponseWriter, r *http.Request) {
	var body struct {
		WorkspaceID string `json:"workspace_id"`
		Path        string `json:"path"`
	}
	if !decodeBody(w, r, &body) {
		return
	}
	op, err := s.backup.SaveFile(r.Context(), body.WorkspaceID, body.Path)
	writeBackup(w, http.StatusAccepted, op, err)
}

// handleBackupFile downloads the locked file of a save_file operation.
func (s *Server) handleBackupFile(w http.ResponseWriter, r *http.Request) {
	op, err := s.backup.Op(r.Context(), r.PathValue("op"))
	if err != nil {
		writeBackupErr(w, err)
		return
	}
	if !op.FileReady {
		writeErr(w, http.StatusNotFound, "not_found", "This backup file is not ready, or it is older than a day.")
		return
	}
	f, err := os.Open(home.SavedBackupPath(op.ID))
	if err != nil {
		writeErr(w, http.StatusInternalServerError, "internal", err.Error())
		return
	}
	defer f.Close()
	name := op.Items[0].Name + " " + op.StartedAt.Local().Format(time.DateOnly) + ".trebi-backup"
	h := w.Header()
	h.Set("Content-Type", "application/octet-stream")
	h.Set("Content-Disposition", mime.FormatMediaType("attachment", map[string]string{"filename": name}))
	h.Set("X-Content-Type-Options", "nosniff")
	http.ServeContent(w, r, name, time.Time{}, f)
}

func (s *Server) handleBackupDay(w http.ResponseWriter, r *http.Request) {
	day, err := s.backup.DayDetail(r.Context(), r.PathValue("set"), r.PathValue("id"))
	writeBackup(w, http.StatusOK, day, err)
}

func (s *Server) handleBackupDayFiles(w http.ResponseWriter, r *http.Request) {
	files, err := s.backup.Files(r.Context(), r.PathValue("set"), r.PathValue("id"), r.PathValue("part"), r.URL.Query().Get("after"))
	writeBackup(w, http.StatusOK, files, err)
}

// handleBackupFileOpen tells what a backup file holds. The body is a path on
// this machine as JSON, or the file that a person sends from the browser.
func (s *Server) handleBackupFileOpen(w http.ResponseWriter, r *http.Request) {
	if ct, _, _ := mime.ParseMediaType(r.Header.Get("Content-Type")); ct == "application/octet-stream" {
		s.byPerson(func(w http.ResponseWriter, r *http.Request) {
			file, err := s.backup.OpenUpload(r.Context(), r.Body)
			writeBackup(w, http.StatusOK, file, err)
		})(w, r)
		return
	}
	var body struct {
		Path string `json:"path"`
	}
	if !decodeBody(w, r, &body) {
		return
	}
	file, err := s.backup.OpenFile(r.Context(), body.Path)
	writeBackup(w, http.StatusOK, file, err)
}

func (s *Server) handleBackupRestore(w http.ResponseWriter, r *http.Request) {
	var req backup.RestoreRequest
	if !decodeBody(w, r, &req) {
		return
	}
	op, err := s.backup.Restore(r.Context(), req)
	writeBackup(w, http.StatusAccepted, op, err)
}

func (s *Server) handleBackupNeeds(w http.ResponseWriter, r *http.Request) {
	needs, err := s.backup.Needs(r.Context())
	writeBackup(w, http.StatusOK, needs, err)
}

func (s *Server) handleBackupStart(w http.ResponseWriter, r *http.Request) {
	started, err := s.backup.StartWorkspaces(r.Context())
	writeBackup(w, http.StatusOK, map[string]any{"started": started}, err)
}

func (s *Server) handleBackupReset(w http.ResponseWriter, r *http.Request) {
	writeBackup(w, http.StatusNoContent, nil, s.backup.Reset(r.Context()))
}

func (s *Server) handleBackupKeyMake(w http.ResponseWriter, r *http.Request) {
	writeBackup(w, http.StatusNoContent, nil, s.backup.MakeKey(r.Context()))
}

func (s *Server) handleBackupKeyEnter(w http.ResponseWriter, r *http.Request) {
	var body struct {
		Key string `json:"key"`
	}
	if !decodeBody(w, r, &body) {
		return
	}
	writeBackup(w, http.StatusNoContent, nil, s.backup.EnterKey(r.Context(), body.Key))
}

func (s *Server) handleBackupKeyReveal(w http.ResponseWriter, _ *http.Request) {
	key, err := s.backup.RevealKey()
	w.Header().Set("Cache-Control", "no-store")
	writeBackup(w, http.StatusOK, map[string]string{"key": key}, err)
}

func (s *Server) handleBackupKeySaved(w http.ResponseWriter, r *http.Request) {
	writeBackup(w, http.StatusNoContent, nil, s.backup.KeySaved(r.Context()))
}

func (s *Server) handleBackupKeyFetch(w http.ResponseWriter, r *http.Request) {
	var body struct {
		Machine string `json:"machine"`
	}
	if !decodeBody(w, r, &body) {
		return
	}
	m, err := s.machines.Get(r.Context(), body.Machine)
	if err == nil {
		err = s.backup.FetchKey(r.Context(), m.ID)
	}
	writeBackup(w, http.StatusNoContent, nil, err)
}

// handleBackupKeyPeer gives the key to another machine of the account, for
// its key/fetch.
func (s *Server) handleBackupKeyPeer(w http.ResponseWriter, r *http.Request) {
	if a, ok := tools.ActorFrom(r.Context()); !ok || !a.IsMachine() {
		writeForbidden(w, "Only another machine of the account can ask this machine.")
		return
	}
	s.handleBackupKeyReveal(w, r)
}
