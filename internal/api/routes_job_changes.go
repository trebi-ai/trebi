package api

import (
	"context"
	"errors"
	"net/http"

	"github.com/trebi-ai/trebi/internal/jobchanges"
	"github.com/trebi-ai/trebi/internal/tools"
	"github.com/trebi-ai/trebi/internal/workspaces"
)

// The change records of the step jobs: the writes of the agents and of the
// assistant, until a person keeps or undoes them.
func (s *Server) routeJobChanges(mux *http.ServeMux) {
	mux.HandleFunc("GET /v1/jobs/{name}/changes", s.handleJobChangesList)
	mux.HandleFunc("GET /v1/jobs/{name}/changes/{id}", s.handleJobChangeGet)
	mux.HandleFunc("POST /v1/jobs/{name}/changes/{id}/keep", s.handleJobChangeKeep)
	mux.HandleFunc("POST /v1/jobs/{name}/changes/{id}/undo", s.handleJobChangeUndo)
}

func (s *Server) handleJobChangesList(w http.ResponseWriter, r *http.Request) {
	row, ok := s.resolveJob(w, r, r.PathValue("name"))
	if !ok {
		return
	}
	q := r.URL.Query()
	list, next, err := s.changes.List(r.Context(), jobchanges.ListOpts{
		JobID: row.ID, Status: jobchanges.Status(q.Get("status")), Limit: parseLimit(r), Cursor: q.Get("cursor"),
	})
	switch {
	case errors.Is(err, jobchanges.ErrBadStatus), errors.Is(err, jobchanges.ErrBadCursor):
		writeErr(w, http.StatusBadRequest, "validation", err.Error())
	case err != nil:
		writeErr(w, http.StatusInternalServerError, "internal", err.Error())
	default:
		writeJSON(w, http.StatusOK, map[string]any{"changes": list, "next_cursor": next})
	}
}

func (s *Server) handleJobChangeGet(w http.ResponseWriter, r *http.Request) {
	if _, c, ok := s.jobChange(w, r); ok {
		writeJSON(w, http.StatusOK, c)
	}
}

// handleJobChangeKeep closes a change. A run token may not: an agent does not
// approve its own change.
func (s *Server) handleJobChangeKeep(w http.ResponseWriter, r *http.Request) {
	if rejectAnyRunToken(w, r, "keep a change") {
		return
	}
	_, c, ok := s.jobChange(w, r)
	if !ok {
		return
	}
	kept, err := s.changes.Keep(r.Context(), c.ID, jobchanges.Decision{By: changeDecider(r.Context())})
	if err != nil {
		writeJobChangeErr(w, c, err)
		return
	}
	writeJSON(w, http.StatusOK, kept)
}

// handleJobChangeUndo puts the old file of a change back.
func (s *Server) handleJobChangeUndo(w http.ResponseWriter, r *http.Request) {
	_, c, ok := s.jobChange(w, r)
	if !ok {
		return
	}
	if !changeUndoAllowed(r.Context(), c) {
		writeForbidden(w, "only the agent that made this change can undo it")
		return
	}
	undone, err := s.changes.Undo(r.Context(), c.ID, jobchanges.Decision{By: changeDecider(r.Context())})
	if err != nil {
		writeJobChangeErr(w, c, err)
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"change": undone, "hash": undone.BeforeHash})
}

// handleJobChangesSubtree routes the changes tails of an owned job name, which
// the single-segment {name} patterns cannot match. parts follows "changes".
func (s *Server) handleJobChangesSubtree(w http.ResponseWriter, r *http.Request, parts []string) {
	if len(parts) > 0 {
		r.SetPathValue("id", parts[0])
	}
	switch {
	case len(parts) == 0 && r.Method == http.MethodGet:
		s.handleJobChangesList(w, r)
	case len(parts) == 1 && r.Method == http.MethodGet:
		s.handleJobChangeGet(w, r)
	case len(parts) == 2 && parts[1] == "keep" && r.Method == http.MethodPost:
		s.handleJobChangeKeep(w, r)
	case len(parts) == 2 && parts[1] == "undo" && r.Method == http.MethodPost:
		s.handleJobChangeUndo(w, r)
	default:
		writeErr(w, http.StatusNotFound, "not_found", "job route not found")
	}
}

// jobChange resolves the job of a change route and one change of it: the id of
// the path, or the newest open change for "latest". A missing change, or a
// change of another job, is 404.
func (s *Server) jobChange(w http.ResponseWriter, r *http.Request) (workspaces.JobRow, jobchanges.Change, bool) {
	row, ok := s.resolveJob(w, r, r.PathValue("name"))
	if !ok {
		return row, jobchanges.Change{}, false
	}
	var c jobchanges.Change
	var err error
	if id := r.PathValue("id"); id == "latest" {
		c, err = s.changes.Latest(r.Context(), row.ID, jobchanges.StatusOpen)
	} else {
		c, err = s.changes.Get(r.Context(), id)
	}
	if err != nil || c.JobID != row.ID {
		writeErr(w, http.StatusNotFound, "not_found", "change not found")
		return row, jobchanges.Change{}, false
	}
	return row, c, true
}

// writeJobChangeErr maps an error of a keep or of an undo to its answer. An
// undo that a newer change blocks names the changes to undo first.
func writeJobChangeErr(w http.ResponseWriter, c jobchanges.Change, err error) {
	var blocked *jobchanges.UndoBlockedError
	switch {
	case errors.Is(err, jobchanges.ErrNotFound):
		writeErr(w, http.StatusNotFound, "not_found", "change not found")
	case errors.Is(err, jobchanges.ErrDecided):
		writeErr(w, http.StatusConflict, "conflict", err.Error())
	case errors.As(err, &blocked):
		writeErrDetails(w, http.StatusConflict, "conflict", blocked.Error(), map[string]any{"blocked_by": blocked.Newer})
	case errors.Is(err, workspaces.ErrPrecondition):
		writeErr(w, http.StatusConflict, "conflict", "job "+c.Job+" changed after change "+c.ID+"; undo cannot put the old file back")
	case errors.Is(err, workspaces.ErrLinkedJob):
		writeErr(w, http.StatusConflict, "conflict", "job "+c.Job+" follows a template; unlink it first")
	default:
		writeErr(w, http.StatusInternalServerError, "internal", err.Error())
	}
}

// changeDecider names who decides a change: "" for a person on this machine
// (the UI shows "you"), the person of a phone, "assistant" for the assistant
// and a remote client, or the agent of a run.
func changeDecider(ctx context.Context) string {
	a, ok := tools.ActorFrom(ctx)
	if !ok {
		return ""
	}
	switch a.Kind {
	case tools.ActorMobile:
		return a.Person
	case "assistant", tools.ActorRemote, tools.ActorAppChat:
		return jobchanges.AuthorAssistant
	}
	if scope, ok := scopeFrom(ctx); ok {
		return scope.agent
	}
	return a.Job
}

// changeUndoAllowed reports whether the caller may undo the change: a person,
// the assistant, and the agent that made it. Another agent may not, and a run
// that is not the run of an agent may not.
func changeUndoAllowed(ctx context.Context, c jobchanges.Change) bool {
	a, ok := tools.ActorFrom(ctx)
	if !ok || a.RunID == "" {
		return true
	}
	scope, scoped := scopeFrom(ctx)
	return scoped && scope.agentID == c.Author.AgentID
}
