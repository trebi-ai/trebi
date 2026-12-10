package api

import (
	"cmp"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"strconv"
	"strings"
	"time"

	"github.com/trebi-ai/trebi/internal/audience"
	"github.com/trebi-ai/trebi/internal/journal"
	"github.com/trebi-ai/trebi/internal/runs"
	"github.com/trebi-ai/trebi/internal/state"
	"github.com/trebi-ai/trebi/internal/tools"
)

// routeJournal mounts the journal: recall, list, and show, and the notes. A
// run reads and writes the rows of its own family under the audience rule; a
// person reads all rows and writes a note for a named owner.
func (s *Server) routeJournal(mux *http.ServeMux) {
	mux.HandleFunc("GET /v1/journal", s.handleJournalList)
	mux.HandleFunc("GET /v1/journal/{id}", s.handleJournalGet)
	mux.HandleFunc("POST /v1/notes", s.handleNoteAdd)
	mux.HandleFunc("DELETE /v1/notes/{id}", s.handleNoteDelete)
}

// journalFilter is the parsed query of GET /v1/journal.
type journalFilter struct {
	since time.Time
	kinds []journal.Kind
	room  string
	limit int
}

// handleJournalList is recall with q, and the newest rows first with no q.
func (s *Server) handleJournalList(w http.ResponseWriter, r *http.Request) {
	ctx, qv := r.Context(), r.URL.Query()
	wsID := s.workspaceID(ctx, qv.Get("workspace"))
	scope, ok := s.journalScope(w, r, wsID)
	if !ok {
		return
	}
	f, err := s.parseJournalFilter(r)
	if err != nil {
		writeErr(w, http.StatusBadRequest, "validation", err.Error())
		return
	}
	if strings.TrimSpace(qv.Get("q")) == "" {
		out, next, err := s.jr.List(ctx, journal.ListFilter{
			WorkspaceID: wsID, Scope: scope, Owner: qv.Get("owner"), Room: f.room, Kinds: f.kinds, Since: f.since, Limit: f.limit, Cursor: qv.Get("cursor"),
		})
		if err != nil {
			writeJournalErr(w, err)
			return
		}
		res := map[string]any{"results": out}
		if next != "" {
			res["next_cursor"] = next
		}
		writeJSON(w, http.StatusOK, res)
		return
	}
	q := journal.Query{WorkspaceID: wsID, Scope: scope, Text: qv.Get("q"), Since: f.since, Kinds: f.kinds, Room: f.room, Records: true, Group: true, Limit: f.limit}
	if !s.recallCaller(w, r, qv.Get("owner"), &q) {
		return
	}
	hits, err := s.jr.Search(ctx, q)
	if err != nil {
		writeJournalErr(w, err)
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"results": hits})
}

// parseJournalFilter reads since, kind, room, and limit.
func (s *Server) parseJournalFilter(r *http.Request) (journalFilter, error) {
	qv := r.URL.Query()
	var f journalFilter
	if v := qv.Get("since"); v != "" {
		t, err := state.ParseTime(v, time.Now(), nil, nil)
		if err != nil {
			return f, err
		}
		f.since = t
	}
	for _, k := range strings.Split(qv.Get("kind"), ",") {
		if strings.TrimSpace(k) == "" {
			continue
		}
		kind, err := journal.ParseKind(k)
		if err != nil {
			return f, err
		}
		f.kinds = append(f.kinds, kind)
	}
	if v := qv.Get("limit"); v != "" {
		n, err := strconv.Atoi(v)
		if err != nil || n < 1 {
			return f, fmt.Errorf("limit %q: use a positive number", v)
		}
		f.limit = n
	}
	f.room = qv.Get("room")
	if slug, room, ok := strings.Cut(f.room, "/"); ok && s.connectors != nil {
		if id := s.connectors.IDOf(slug); id != "" {
			f.room = id + "/" + room
		}
	}
	return f, nil
}

// recallCaller fills the caller of a recall. A run ranks the rows of its
// room, its person, and its job higher. A person may name an owner, which
// limits the search to the family of that owner. It writes the error and
// returns false.
func (s *Server) recallCaller(w http.ResponseWriter, r *http.Request, owner string, q *journal.Query) bool {
	ctx := r.Context()
	a, _ := tools.ActorFrom(ctx)
	if a.RunID != "" && a.Kind != "assistant" {
		if owner != "" {
			writeErr(w, http.StatusBadRequest, "validation", "a run recalls the rows of its own family: owner is not allowed")
			return false
		}
		run, err := s.runs.Get(ctx, a.RunID)
		if err != nil {
			writeErr(w, http.StatusInternalServerError, "internal", err.Error())
			return false
		}
		viewer, err := s.runs.ViewerOf(ctx, run)
		if err != nil {
			writeErr(w, http.StatusInternalServerError, "internal", err.Error())
			return false
		}
		person, err := s.jr.Speaker(ctx, run.ConversationID)
		if err != nil {
			writeErr(w, http.StatusInternalServerError, "internal", err.Error())
			return false
		}
		q.Caller = journal.Caller{Place: viewer.Place, Person: person, OwnerID: run.JobID}
		return true
	}
	if owner == "" {
		return true
	}
	id := q.WorkspaceID
	if owner != "assistant" || id == "" {
		row, err := s.findFileRow(ctx, q.WorkspaceID, owner)
		if err != nil {
			writeResolveErr(w, err, "owner")
			return false
		}
		id = row.ID
	}
	_, family, err := s.jr.FamilyOf(ctx, id)
	if err != nil {
		writeJournalErr(w, err)
		return false
	}
	q.Scope.Family, q.Caller.OwnerID = family, id
	return true
}

// handleJournalGet shows one row, or one live state record, that the caller
// reads.
func (s *Server) handleJournalGet(w http.ResponseWriter, r *http.Request) {
	wsID := s.workspaceID(r.Context(), r.URL.Query().Get("workspace"))
	scope, ok := s.journalScope(w, r, wsID)
	if !ok {
		return
	}
	d, err := s.jr.Show(r.Context(), wsID, r.PathValue("id"), scope)
	if err != nil {
		writeJournalErr(w, err)
		return
	}
	writeJSON(w, http.StatusOK, d)
}

// noteBody is the body of POST /v1/notes.
type noteBody struct {
	Text      string `json:"text"`
	Kind      string `json:"kind"`
	Ref       string `json:"ref"`
	Owner     string `json:"owner"`
	Workspace string `json:"workspace"`
	Private   bool   `json:"private"`
}

// handleNoteAdd writes one note. A run notes for its own job with the
// audience of its viewer. The assistant notes for its workspace with the
// audience of its chat. A person names the owner; the note is a household
// note, or an admins note with private.
func (s *Server) handleNoteAdd(w http.ResponseWriter, r *http.Request) {
	var body noteBody
	if err := json.NewDecoder(r.Body).Decode(&body); err != nil {
		writeErr(w, http.StatusBadRequest, "validation", err.Error())
		return
	}
	in := journal.NoteInput{Kind: journal.Kind(cmp.Or(strings.TrimSpace(body.Kind), string(journal.KindNote))), Text: body.Text, Ref: body.Ref}
	if !s.noteAuthor(w, r, body, &in) {
		return
	}
	e, err := s.jr.Note(r.Context(), in)
	if err != nil {
		writeJournalErr(w, err)
		return
	}
	writeJSON(w, http.StatusCreated, e)
}

// noteAuthor fills the owner, the place, and the audience of a note from the
// caller. It writes the error and returns false.
func (s *Server) noteAuthor(w http.ResponseWriter, r *http.Request, body noteBody, in *journal.NoteInput) bool {
	a, _ := tools.ActorFrom(r.Context())
	switch {
	case a.RunID != "" && a.Kind != "assistant":
		return s.runNoteAuthor(w, r, a, body, in)
	case a.Kind == "assistant":
		return s.assistantNoteAuthor(w, r, a, body, in)
	}
	return s.personNoteAuthor(w, r, body, in)
}

// runNoteAuthor makes a run the author: the note belongs to its job and has
// the audience of its viewer.
func (s *Server) runNoteAuthor(w http.ResponseWriter, r *http.Request, a tools.Actor, body noteBody, in *journal.NoteInput) bool {
	ctx := r.Context()
	if body.Owner != "" || body.Workspace != "" || body.Private {
		writeErr(w, http.StatusBadRequest, "validation", "a run writes notes for its own job: owner, workspace, and private are not allowed")
		return false
	}
	run, err := s.runs.Get(ctx, a.RunID)
	if err != nil {
		writeErr(w, http.StatusNotFound, "not_found", "run not found")
		return false
	}
	viewer, err := s.runs.ViewerOf(ctx, run)
	if err != nil {
		writeErr(w, http.StatusInternalServerError, "internal", err.Error())
		return false
	}
	in.WorkspaceID, in.OwnerID, in.RunID, in.ConversationID = run.Workspace, run.JobID, run.ID, run.ConversationID
	in.Place, in.AudienceID = viewer.Place, viewer.ID
	return true
}

// assistantNoteAuthor makes the assistant the author: the note belongs to its
// workspace and has the audience of its chat.
func (s *Server) assistantNoteAuthor(w http.ResponseWriter, r *http.Request, a tools.Actor, body noteBody, in *journal.NoteInput) bool {
	ctx := r.Context()
	if body.Owner != "" || body.Private || (body.Workspace != "" && s.workspaceID(ctx, body.Workspace) != a.WorkspaceID) {
		writeErr(w, http.StatusBadRequest, "validation", "the assistant writes notes for its own workspace: owner and private are not allowed")
		return false
	}
	viewer, err := s.conv.Viewer(ctx, a.WorkspaceID, a.Conversation)
	if err != nil {
		writeErr(w, http.StatusInternalServerError, "internal", err.Error())
		return false
	}
	in.WorkspaceID, in.OwnerID, in.ConversationID = a.WorkspaceID, a.WorkspaceID, a.Conversation
	in.Place, in.AudienceID = viewer.Place, viewer.ID
	return true
}

// personNoteAuthor makes a person the author: the note belongs to the named
// owner and is a household note, or an admins note with private.
func (s *Server) personNoteAuthor(w http.ResponseWriter, r *http.Request, body noteBody, in *journal.NoteInput) bool {
	ctx := r.Context()
	wsID := s.workspaceID(ctx, body.Workspace)
	if strings.TrimSpace(body.Owner) == "" || wsID == "" {
		writeErr(w, http.StatusBadRequest, "validation", "owner and workspace are required: name the job, the agent, or assistant")
		return false
	}
	in.WorkspaceID, in.OwnerID = wsID, wsID
	if body.Owner != "assistant" {
		row, err := s.findFileRow(ctx, wsID, body.Owner)
		if err != nil {
			writeResolveErr(w, err, "owner")
			return false
		}
		in.OwnerID = row.ID
	}
	if s.aud == nil {
		writeErr(w, http.StatusInternalServerError, "internal", "audience service is not bound")
		return false
	}
	member := audience.Household
	if body.Private {
		member = audience.Admins
	}
	id, err := s.aud.Stamp(ctx, audience.Place{}, []audience.Member{member})
	if err != nil {
		writeErr(w, http.StatusInternalServerError, "internal", err.Error())
		return false
	}
	in.AudienceID = id
	return true
}

// handleNoteDelete deletes one note that the caller reads.
func (s *Server) handleNoteDelete(w http.ResponseWriter, r *http.Request) {
	wsID := s.workspaceID(r.Context(), r.URL.Query().Get("workspace"))
	scope, ok := s.journalScope(w, r, wsID)
	if !ok {
		return
	}
	id := r.PathValue("id")
	if err := s.jr.DeleteNote(r.Context(), wsID, id, scope); err != nil {
		writeJournalErr(w, err)
		return
	}
	writeJSON(w, http.StatusOK, map[string]string{"deleted": id})
}

// journalScope is the read scope of the caller. A person and the workspace
// assistant read with no filter. A run reads its family, the audiences that
// its viewer reads, and, for a job run, the legacy notes of its job. It
// writes the error and returns false.
func (s *Server) journalScope(w http.ResponseWriter, r *http.Request, workspaceID string) (journal.ReadScope, bool) {
	a, _ := tools.ActorFrom(r.Context())
	if a.RunID == "" || a.Kind == "assistant" {
		return journal.ReadScope{}, true
	}
	run, err := s.runs.Get(r.Context(), a.RunID)
	if err != nil {
		writeErr(w, http.StatusInternalServerError, "internal", err.Error())
		return journal.ReadScope{}, false
	}
	_, family, err := s.jr.FamilyOf(r.Context(), run.JobID)
	if err != nil {
		writeErr(w, http.StatusInternalServerError, "internal", err.Error())
		return journal.ReadScope{}, false
	}
	vis, ok := s.visibleTo(w, r, workspaceID)
	if !ok {
		return journal.ReadScope{}, false
	}
	scope := journal.ReadScope{Family: family, Visible: vis}
	if run.Kind == runs.KindJob {
		scope.SelfOwner = run.JobID
	}
	return scope, true
}

// writeJournalErr maps a journal error to its status.
func writeJournalErr(w http.ResponseWriter, err error) {
	switch {
	case errors.Is(err, journal.ErrInvalid):
		writeErr(w, http.StatusBadRequest, "validation", err.Error())
	case errors.Is(err, journal.ErrNotFound):
		writeErr(w, http.StatusNotFound, "not_found", err.Error())
	default:
		writeErr(w, http.StatusInternalServerError, "internal", err.Error())
	}
}
