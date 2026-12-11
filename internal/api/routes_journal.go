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
		lf := journal.ListFilter{WorkspaceID: wsID, Scope: scope, Room: f.room, Kinds: f.kinds, Since: f.since, Limit: f.limit, Cursor: qv.Get("cursor")}
		if !s.journalListOwner(w, r, &lf) {
			return
		}
		out, next, err := s.jr.List(ctx, lf)
		if err != nil {
			writeJournalErr(w, err)
			return
		}
		res := map[string]any{"results": newJournalNamer(s, r, wsID).entries(out)}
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
	writeJSON(w, http.StatusOK, map[string]any{"results": newJournalNamer(s, r, wsID).hits(hits)})
}

// journalListOwner applies owner and job to a list. A run names an owner of
// its family, which keeps the rows of that owner. A person names a job or an
// agent, which limits the list to its family, and job keeps the rows of one
// owner of it. It writes the error and returns false.
func (s *Server) journalListOwner(w http.ResponseWriter, r *http.Request, lf *journal.ListFilter) bool {
	qv := r.URL.Query()
	owner, job := strings.TrimSpace(qv.Get("owner")), strings.TrimSpace(qv.Get("job"))
	if a, _ := tools.ActorFrom(r.Context()); a.RunID != "" && a.Kind != "assistant" {
		lf.Owner = cmp.Or(job, owner)
		return true
	}
	if owner != "" {
		id := lf.WorkspaceID
		if owner != "assistant" || id == "" {
			row, err := s.findFileRow(r.Context(), lf.WorkspaceID, owner)
			if err != nil {
				writeResolveErr(w, err, "owner")
				return false
			}
			id = row.ID
		}
		_, family, err := s.jr.FamilyOf(r.Context(), id)
		if err != nil {
			writeJournalErr(w, err)
			return false
		}
		lf.Scope.Family = family
	}
	if job != "" {
		row, err := s.findFileRow(r.Context(), lf.WorkspaceID, job)
		if err != nil {
			writeResolveErr(w, err, "job")
			return false
		}
		lf.OwnerID = row.ID
	}
	return true
}

// journalEntryWire is one journal row with the names that the UI shows.
type journalEntryWire struct {
	journal.Entry
	journalNames
}

// journalDetailWire is journal.Detail with the names of its rows.
type journalDetailWire struct {
	Entry   *journalEntryWire  `json:"entry,omitempty"`
	Record  *journal.RecordHit `json:"record,omitempty"`
	Context []journalEntryWire `json:"context,omitempty"`
	Removed bool               `json:"removed,omitempty"`
}

// journalHitWire is one recall hit with the names that the UI shows.
type journalHitWire struct {
	journal.Hit
	journalNames
}

// journalNames are the display fields of a row: the person, the chat, and
// whether the row is private (its audience does not cover the household).
type journalNames struct {
	PersonName string `json:"person_name,omitempty"`
	PlaceName  string `json:"place_name,omitempty"`
	Private    bool   `json:"private"`
}

// journalNamer fills journalNames with one read of the people and of the
// household view of each workspace.
type journalNamer struct {
	s      *Server
	r      *http.Request
	ws     string // the workspace of the request, "" for any
	people map[string]audience.People
	vis    map[string]*audience.Visibility
	places map[audience.Place]string
}

func newJournalNamer(s *Server, r *http.Request, wsID string) *journalNamer {
	return &journalNamer{s: s, r: r, ws: wsID, people: map[string]audience.People{}, vis: map[string]*audience.Visibility{}, places: map[audience.Place]string{}}
}

func (n *journalNamer) entries(in []journal.Entry) []journalEntryWire {
	out := make([]journalEntryWire, len(in))
	for i, e := range in {
		out[i] = journalEntryWire{Entry: e, journalNames: n.names(e.WorkspaceID, e.Place, e.Person, e.AudienceID)}
	}
	return out
}

func (n *journalNamer) hits(in []journal.Hit) []journalHitWire {
	out := make([]journalHitWire, len(in))
	for i, h := range in {
		out[i] = journalHitWire{Hit: h, journalNames: n.names(n.hitWorkspace(h), h.Place, h.Person, h.AudienceID)}
	}
	return out
}

// hitWorkspace is the workspace of a hit: the one of the request, of the
// run, or of an assistant owner. A hit carries no workspace.
func (n *journalNamer) hitWorkspace(h journal.Hit) string {
	if n.ws != "" {
		return n.ws
	}
	if a, _ := tools.ActorFrom(n.r.Context()); a.WorkspaceID != "" {
		return a.WorkspaceID
	}
	if strings.HasPrefix(h.OwnerID, "ws_") {
		return h.OwnerID
	}
	return ""
}

// names returns the display fields of one row. An error leaves a field empty.
func (n *journalNamer) names(wsID string, place audience.Place, person, audienceID string) journalNames {
	ctx := n.r.Context()
	var out journalNames
	if place.Room != "" {
		name, ok := n.places[place]
		if !ok {
			name = n.s.jr.PlaceLabel(ctx, place)
			n.places[place] = name
		}
		out.PlaceName = name
	}
	if n.s.aud == nil || wsID == "" {
		return out
	}
	people, ok := n.people[wsID]
	if !ok {
		people, _ = n.s.aud.People(ctx, wsID) // no people gives no names
		n.people[wsID] = people
	}
	if person != "" {
		var names []string
		for _, m := range people.Resolve(audience.Audience{Members: []audience.Member{audience.Member(person)}}).Members {
			if name := people.Name(m); name != "" {
				names = append(names, name)
			}
		}
		out.PersonName = strings.Join(names, " or ")
	}
	if audienceID != "" && audienceID != audience.Legacy {
		vis, ok := n.vis[wsID]
		if !ok {
			if h, err := n.s.aud.Household(ctx); err == nil {
				if v, err := n.s.aud.Visible(ctx, wsID, h); err == nil {
					vis = &v
				}
			}
			n.vis[wsID] = vis
		}
		out.Private = vis != nil && !vis.Allows(audienceID)
	}
	return out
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
	n := newJournalNamer(s, r, wsID)
	out := journalDetailWire{Record: d.Record, Context: n.entries(d.Context), Removed: d.Removed}
	if d.Entry != nil {
		e := n.entries([]journal.Entry{*d.Entry})[0]
		out.Entry = &e
	}
	writeJSON(w, http.StatusOK, out)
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
