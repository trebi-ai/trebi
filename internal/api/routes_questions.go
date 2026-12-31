package api

import (
	"cmp"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/trebi-ai/trebi/internal/audience"
	"github.com/trebi-ai/trebi/internal/journal"
	"github.com/trebi-ai/trebi/internal/pauses"
	"github.com/trebi-ai/trebi/internal/questions"
	"github.com/trebi-ai/trebi/internal/request"
	"github.com/trebi-ai/trebi/internal/tools"
)

// routeQuestions mounts the open questions to people. A run reads and writes
// the questions of its family that its viewer reads; a person and the
// workspace assistant read all.
func (s *Server) routeQuestions(mux *http.ServeMux) {
	mux.HandleFunc("GET /v1/questions", s.handleQuestionList)
	mux.HandleFunc("GET /v1/questions/{id}", s.handleQuestionGet)
	mux.HandleFunc("POST /v1/questions", s.handleQuestionAsk)
	mux.HandleFunc("POST /v1/questions/{id}/answer", s.handleQuestionAnswer)
	mux.HandleFunc("POST /v1/questions/{id}/close", s.handleQuestionClose)
	mux.HandleFunc("POST /v1/questions/{id}/remind", s.handleQuestionRemind)
}

// defaultDueAge is the age after which an open question with no reply is due.
const defaultDueAge = 6 * time.Hour

// questionScope is the read scope of the caller: the one rule of the journal.
func (s *Server) questionScope(w http.ResponseWriter, r *http.Request, workspaceID string) (journal.ReadScope, bool) {
	if s.qs == nil {
		writeErr(w, http.StatusServiceUnavailable, "unavailable", "the question service is not bound")
		return journal.ReadScope{}, false
	}
	return s.journalScope(w, r, workspaceID)
}

// runActor returns the actor of a job or agent run. The workspace assistant
// reads and writes as a person does.
func runActor(r *http.Request) (tools.Actor, bool) {
	a, _ := tools.ActorFrom(r.Context())
	return a, a.RunID != "" && a.Kind != "assistant"
}

// handleQuestionList lists the questions that the caller reads, newest first.
func (s *Server) handleQuestionList(w http.ResponseWriter, r *http.Request) {
	ctx, qv := r.Context(), r.URL.Query()
	wsID := s.workspaceID(ctx, qv.Get("workspace"))
	scope, ok := s.questionScope(w, r, wsID)
	if !ok {
		return
	}
	f := questions.ListFilter{WorkspaceID: wsID, Scope: scope, Subject: strings.TrimSpace(qv.Get("subject")), Cursor: qv.Get("cursor")}
	if !s.questionFilter(w, r, &f) || !s.questionOwner(w, r, wsID, &f) {
		return
	}
	list, next, err := s.qs.List(ctx, f)
	if err != nil {
		s.writeQuestionErr(w, r, "", journal.ReadScope{}, err)
		return
	}
	for i := range list {
		s.nameQuestion(r, &list[i])
	}
	res := map[string]any{"questions": list}
	if next != "" {
		res["next_cursor"] = next
	}
	writeJSON(w, http.StatusOK, res)
}

// questionFilter reads status, room, due, age, and limit. It writes the error
// and returns false.
func (s *Server) questionFilter(w http.ResponseWriter, r *http.Request, f *questions.ListFilter) bool {
	qv := r.URL.Query()
	for _, v := range strings.Split(qv.Get("status"), ",") {
		if strings.TrimSpace(v) == "" {
			continue
		}
		st, err := questions.ParseStatus(v)
		if err != nil {
			writeErrDetails(w, http.StatusBadRequest, "validation", err.Error(), map[string]any{"field": "status"})
			return false
		}
		f.Statuses = append(f.Statuses, st)
	}
	if v := qv.Get("limit"); v != "" {
		n, err := strconv.Atoi(v)
		if err != nil || n < 1 {
			writeErrDetails(w, http.StatusBadRequest, "validation", fmt.Sprintf("limit %q: use a positive number", v), map[string]any{"field": "limit"})
			return false
		}
		f.Limit = n
	}
	if v := qv.Get("room"); v != "" {
		place, err := s.questionPlace(v)
		if err != nil {
			writeErrDetails(w, http.StatusBadRequest, "validation", err.Error(), map[string]any{"field": "room"})
			return false
		}
		f.Place = &place
	}
	if v := qv.Get("due"); v != "" {
		due, err := strconv.ParseBool(v)
		if err != nil {
			writeErrDetails(w, http.StatusBadRequest, "validation", "due: use 1 or 0", map[string]any{"field": "due"})
			return false
		}
		f.Due, f.Age = due, defaultDueAge
	}
	if v := qv.Get("age"); v != "" {
		d, err := pauses.ParseFor(v)
		if err != nil {
			writeErrDetails(w, http.StatusBadRequest, "validation", fmt.Sprintf("age %q: use a length such as 6h or 2d", v), map[string]any{"field": "age"})
			return false
		}
		f.Age = d
	}
	return true
}

// questionOwner applies owner and job. A run may name only owner=self, its
// own job. A person names a job or an agent, which limits the list to its
// family, and a job, which limits it to that one owner.
func (s *Server) questionOwner(w http.ResponseWriter, r *http.Request, wsID string, f *questions.ListFilter) bool {
	ctx, qv := r.Context(), r.URL.Query()
	owner, jobName := strings.TrimSpace(qv.Get("owner")), strings.TrimSpace(qv.Get("job"))
	if a, ok := runActor(r); ok {
		switch {
		case jobName != "" || (owner != "" && owner != "self"):
			writeErr(w, http.StatusBadRequest, "validation", "a run lists the questions of its own family: use owner=self or no owner")
			return false
		case owner == "self":
			f.OwnerID = a.JobID
		}
		return true
	}
	if owner == "self" {
		writeErr(w, http.StatusBadRequest, "validation", "owner=self needs a run: name the job or the agent")
		return false
	}
	if owner != "" {
		id, ok := s.questionOwnerID(w, r, wsID, owner)
		if !ok {
			return false
		}
		_, family, err := s.jr.FamilyOf(ctx, id)
		if err != nil {
			writeJournalErr(w, err)
			return false
		}
		f.Scope.Family = family
	}
	if jobName != "" {
		id, ok := s.questionOwnerID(w, r, wsID, jobName)
		if !ok {
			return false
		}
		f.OwnerID = id
	}
	return true
}

// questionOwnerID resolves a job or agent name, or assistant, to an owner id.
func (s *Server) questionOwnerID(w http.ResponseWriter, r *http.Request, wsID, name string) (string, bool) {
	if name == "assistant" && wsID != "" {
		return wsID, true
	}
	row, err := s.findFileRow(r.Context(), wsID, name)
	if err != nil {
		writeResolveErr(w, err, "owner")
		return "", false
	}
	return row.ID, true
}

// questionPlace reads <connection>/<room> or ui/<conversation id>.
func (s *Server) questionPlace(v string) (audience.Place, error) {
	slug, room, ok := strings.Cut(strings.TrimSpace(v), "/")
	if !ok || slug == "" || room == "" {
		return audience.Place{}, fmt.Errorf("room %q: use <connection>/<room id> or ui/<conversation id>", v)
	}
	if slug == audience.InstanceUI {
		return audience.UIPlace(room), nil
	}
	id := ""
	if s.connectors != nil {
		id = s.connectors.IDOf(slug)
	}
	if id == "" {
		return audience.Place{}, fmt.Errorf("unknown connection: %s", slug)
	}
	return audience.Place{Instance: id, Room: room}, nil
}

// nameQuestion fills the chat name of a question.
func (s *Server) nameQuestion(r *http.Request, q *questions.Question) {
	if q.Place.Room != "" {
		q.PlaceName = s.jr.PlaceLabel(r.Context(), q.Place)
	}
}

// handleQuestionGet shows one question that the caller reads.
func (s *Server) handleQuestionGet(w http.ResponseWriter, r *http.Request) {
	scope, ok := s.questionScope(w, r, s.workspaceID(r.Context(), r.URL.Query().Get("workspace")))
	if !ok {
		return
	}
	q, err := s.qs.Get(r.Context(), r.PathValue("id"), scope)
	if err != nil {
		s.writeQuestionErr(w, r, "", scope, err)
		return
	}
	s.nameQuestion(r, &q)
	writeJSON(w, http.StatusOK, q)
}

// handleQuestionAsk records one question. A run asks for its own job, in the
// chat of its conversation or in the chat that via and room name. A person
// names the owner, the workspace, and the chat.
func (s *Server) handleQuestionAsk(w http.ResponseWriter, r *http.Request) {
	var body request.QuestionAsk
	if err := json.NewDecoder(http.MaxBytesReader(w, r.Body, 1<<16)).Decode(&body); err != nil {
		writeErr(w, http.StatusBadRequest, "validation", err.Error())
		return
	}
	if s.qs == nil {
		writeErr(w, http.StatusServiceUnavailable, "unavailable", "the question service is not bound")
		return
	}
	in := questions.AskInput{
		Thread: strings.TrimSpace(body.Thread), Subject: body.Subject, Item: body.Item, Text: body.Text,
		To: body.To, MessageID: body.Message, Again: body.Again, Urgent: body.Urgent,
	}
	if body.Expires != "" {
		d, err := pauses.ParseFor(body.Expires)
		if err != nil {
			writeErrDetails(w, http.StatusBadRequest, "validation", fmt.Sprintf("expires %q: use a length such as 4d or 12h", body.Expires), map[string]any{"field": "expires"})
			return
		}
		in.TTL = d
	}
	if body.Due != "" {
		now := time.Now()
		due, err := questionDue(now, body.Due)
		switch {
		case err != nil:
			writeErrDetails(w, http.StatusBadRequest, "validation", fmt.Sprintf("due %q: use a time such as 2026-12-20T18:00:00Z or a length such as 2h", body.Due), map[string]any{"field": "due"})
			return
		case !due.After(now):
			writeErrDetails(w, http.StatusBadRequest, "validation", fmt.Sprintf("due %q: the time must be in the future", body.Due), map[string]any{"field": "due"})
			return
		}
		in.Due = &due
	}
	var viewer audience.Audience
	var ok bool
	if a, run := runActor(r); run {
		viewer, ok = s.runAsker(w, r, a, body, &in)
	} else {
		viewer, ok = s.personAsker(w, r, body, &in)
	}
	if !ok || !s.questionAudience(w, r, viewer, &in) {
		return
	}
	q, err := s.qs.Ask(r.Context(), in)
	if err != nil {
		s.writeQuestionErr(w, r, "", journal.ReadScope{}, err)
		return
	}
	s.nameQuestion(r, &q)
	writeJSON(w, http.StatusCreated, q)
}

// questionDue reads the due time of a question: an RFC 3339 time, or a
// length from now such as 2h or 3d.
func questionDue(now time.Time, text string) (time.Time, error) {
	if at, err := time.Parse(time.RFC3339, text); err == nil {
		return at, nil
	}
	d, err := pauses.ParseFor(text)
	if err != nil {
		return time.Time{}, err
	}
	return now.Add(d), nil
}

// runAsker fills the owner, the run, the conversation, and the chat of an
// ask from a run, and returns the viewer of the run.
func (s *Server) runAsker(w http.ResponseWriter, r *http.Request, a tools.Actor, body request.QuestionAsk, in *questions.AskInput) (audience.Audience, bool) {
	ctx := r.Context()
	if body.Owner != "" || body.Workspace != "" {
		writeErr(w, http.StatusBadRequest, "validation", "a run asks for its own job: owner and workspace are not allowed")
		return audience.Audience{}, false
	}
	run, err := s.runs.Get(ctx, a.RunID)
	if err != nil {
		writeErr(w, http.StatusNotFound, "not_found", "run not found")
		return audience.Audience{}, false
	}
	viewer, err := s.runs.ViewerOf(ctx, run)
	if err != nil {
		writeErr(w, http.StatusInternalServerError, "internal", err.Error())
		return audience.Audience{}, false
	}
	in.WorkspaceID, in.OwnerID, in.RunID, in.ConversationID = run.Workspace, run.JobID, run.ID, run.ConversationID
	switch {
	case body.Via != "" || body.Room != "":
		if !s.askPlace(w, body, in) {
			return audience.Audience{}, false
		}
	case run.ConversationID != "":
		s.chatPlace(ctx, in)
	default:
		writeErrDetails(w, http.StatusBadRequest, "validation", "this run has no chat: name the chat with via and room", map[string]any{"field": "via"})
		return audience.Audience{}, false
	}
	return viewer, true
}

// personAsker fills the owner and the chat of an ask from a person or the
// assistant. The household is the viewer. The assistant asks for itself, in
// its own chat, when it names no owner and no chat.
func (s *Server) personAsker(w http.ResponseWriter, r *http.Request, body request.QuestionAsk, in *questions.AskInput) (audience.Audience, bool) {
	ctx := r.Context()
	wsID := s.workspaceID(ctx, body.Workspace)
	if a, ok := tools.ActorFrom(ctx); ok && a.Kind == "assistant" {
		wsID = cmp.Or(wsID, a.WorkspaceID)
		body.Owner = cmp.Or(strings.TrimSpace(body.Owner), "assistant")
		if wsID == a.WorkspaceID {
			in.ConversationID = a.Conversation
		}
	}
	if strings.TrimSpace(body.Owner) == "" || wsID == "" {
		writeErr(w, http.StatusBadRequest, "validation", "owner and workspace are required: name the job, the agent, or assistant")
		return audience.Audience{}, false
	}
	id, ok := s.questionOwnerID(w, r, wsID, strings.TrimSpace(body.Owner))
	if !ok {
		return audience.Audience{}, false
	}
	in.WorkspaceID, in.OwnerID = wsID, id
	if in.ConversationID != "" && body.Via == "" && body.Room == "" {
		s.chatPlace(ctx, in)
		viewer, err := s.conv.Viewer(ctx, wsID, in.ConversationID)
		if err != nil {
			writeErr(w, http.StatusInternalServerError, "internal", err.Error())
			return audience.Audience{}, false
		}
		return viewer, true
	}
	if body.Via == "" || body.Room == "" {
		writeErrDetails(w, http.StatusBadRequest, "validation", "name the chat with via and room", map[string]any{"field": "via"})
		return audience.Audience{}, false
	}
	if !s.askPlace(w, body, in) {
		return audience.Audience{}, false
	}
	if s.aud == nil {
		return audience.Audience{}, true
	}
	viewer, err := s.aud.Household(ctx)
	if err != nil {
		writeErr(w, http.StatusInternalServerError, "internal", err.Error())
		return audience.Audience{}, false
	}
	return viewer, true
}

// chatPlace sets the place of an ask to the channel of its conversation, or to
// the chat in the app.
func (s *Server) chatPlace(ctx context.Context, in *questions.AskInput) {
	in.Place = audience.UIPlace(in.ConversationID)
	if p, err := s.conv.PointerFor(ctx, in.WorkspaceID, in.ConversationID); err == nil && p.Instance != "" && p.Room != "" {
		in.Place = audience.Place{Instance: p.Instance, Room: p.Room}
		in.Thread = cmp.Or(in.Thread, p.Thread)
	}
}

// askPlace resolves via and room. via is a connection slug or ui; the
// question keeps the connection id, as the events do.
func (s *Server) askPlace(w http.ResponseWriter, body request.QuestionAsk, in *questions.AskInput) bool {
	if body.Via == "" || body.Room == "" {
		writeErrDetails(w, http.StatusBadRequest, "validation", "via and room go together: name the connection and the room", map[string]any{"field": "via"})
		return false
	}
	place, err := s.questionPlace(strings.TrimSpace(body.Via) + "/" + strings.TrimSpace(body.Room))
	if err != nil {
		writeErrDetails(w, http.StatusBadRequest, "validation", err.Error(), map[string]any{"field": "via"})
		return false
	}
	in.Place = place
	return true
}

// questionAudience sets the audience of the question, the current audience of
// its room, else the viewer, and To, else the people of the room. A person in
// To who does not read that room gets an audience of its own for the question:
// the people of the room and that person.
func (s *Server) questionAudience(w http.ResponseWriter, r *http.Request, viewer audience.Audience, in *questions.AskInput) bool {
	if s.aud == nil {
		return true
	}
	ctx := r.Context()
	cur, err := s.aud.Current(ctx, in.Place)
	switch {
	case err == nil:
		in.AudienceID = cur.ID
	case errors.Is(err, audience.ErrNotFound):
		in.AudienceID, cur = viewer.ID, viewer
	default:
		writeErr(w, http.StatusInternalServerError, "internal", err.Error())
		return false
	}
	people, err := s.aud.People(ctx, in.WorkspaceID)
	if err != nil {
		writeErr(w, http.StatusInternalServerError, "internal", err.Error())
		return false
	}
	if to := strings.TrimSpace(in.To); to != "" {
		if err := s.addReaders(ctx, people, cur, to, in); err != nil {
			writeErr(w, http.StatusInternalServerError, "internal", err.Error())
			return false
		}
		return true
	}
	var names []string
	for _, m := range people.Resolve(cur).Members {
		if n := people.Name(m); n != "" && !slices.Contains(names, n) {
			names = append(names, n)
		}
	}
	in.To = strings.Join(names, " or ")
	return true
}

// addReaders moves the question to an audience of cur and the people of to,
// when one of them does not read the audience of the question. The place is not
// a chat, so nobody reads more of the room.
func (s *Server) addReaders(ctx context.Context, people audience.People, cur audience.Audience, to string, in *questions.AskInput) error {
	members := cur.Members
	for _, name := range strings.Split(to, " or ") {
		p, ok := people.Lookup(name)
		if !ok {
			continue // Ask gives the error
		}
		m := audience.PersonMember(p.Name)
		vis, err := s.aud.Visible(ctx, in.WorkspaceID, audience.Audience{Members: []audience.Member{m}})
		if err != nil {
			return err
		}
		if !vis.Allows(in.AudienceID) {
			members = append(slices.Clone(members), m)
		}
	}
	if len(members) == len(cur.Members) {
		return nil
	}
	id, err := s.aud.Stamp(ctx, audience.Place{Instance: "question", Room: in.AudienceID + "/" + to}, members)
	in.AudienceID = cmp.Or(id, in.AudienceID)
	return err
}

// questionCloseBody is the body of answer, close, and remind.
type questionCloseBody struct {
	Text     string `json:"text"`
	By       string `json:"by"`
	Reason   string `json:"reason"`
	Revision int    `json:"revision"`
	Message  string `json:"message"`
}

// questionChange decodes the body and the scope of a change. It writes the
// error and returns false. By is the person of a phone; a person at the UI
// answers as the admins.
func (s *Server) questionChange(w http.ResponseWriter, r *http.Request) (questionCloseBody, questions.CloseInput, journal.ReadScope, bool) {
	var body questionCloseBody
	if err := json.NewDecoder(http.MaxBytesReader(w, r.Body, 1<<16)).Decode(&body); err != nil {
		writeErr(w, http.StatusBadRequest, "validation", err.Error())
		return body, questions.CloseInput{}, journal.ReadScope{}, false
	}
	scope, ok := s.questionScope(w, r, s.workspaceID(r.Context(), r.URL.Query().Get("workspace")))
	if !ok {
		return body, questions.CloseInput{}, journal.ReadScope{}, false
	}
	in := questions.CloseInput{Text: body.Text, Reason: body.Reason, Revision: body.Revision, By: strings.TrimSpace(body.By)}
	a, _ := tools.ActorFrom(r.Context())
	switch {
	case a.RunID != "" && a.Kind != "assistant":
		in.RunID, in.By = a.RunID, cmp.Or(in.By, a.Job)
		run, err := s.runs.Get(r.Context(), a.RunID)
		if err != nil {
			writeErr(w, http.StatusInternalServerError, "internal", err.Error())
			return body, questions.CloseInput{}, journal.ReadScope{}, false
		}
		in.ConversationID = run.ConversationID
	case a.Kind == "assistant":
		in.By, in.ConversationID = cmp.Or(in.By, "assistant"), a.Conversation
	default:
		// A phone answers as its person, whatever the body says.
		in.By = cmp.Or(a.Person, in.By, string(audience.Admins))
	}
	return body, in, scope, true
}

// handleQuestionAnswer closes a question with the answer.
func (s *Server) handleQuestionAnswer(w http.ResponseWriter, r *http.Request) {
	_, in, scope, ok := s.questionChange(w, r)
	if !ok {
		return
	}
	s.writeQuestion(w, r, scope, func() (questions.Question, error) { return s.qs.Answer(r.Context(), r.PathValue("id"), scope, in) })
}

// handleQuestionClose closes a question that is no longer needed.
func (s *Server) handleQuestionClose(w http.ResponseWriter, r *http.Request) {
	_, in, scope, ok := s.questionChange(w, r)
	if !ok {
		return
	}
	s.writeQuestion(w, r, scope, func() (questions.Question, error) { return s.qs.Close(r.Context(), r.PathValue("id"), scope, in) })
}

// handleQuestionRemind records a reminder of a question.
func (s *Server) handleQuestionRemind(w http.ResponseWriter, r *http.Request) {
	body, _, scope, ok := s.questionChange(w, r)
	if !ok {
		return
	}
	s.writeQuestion(w, r, scope, func() (questions.Question, error) {
		return s.qs.Remind(r.Context(), r.PathValue("id"), scope, body.Message)
	})
}

// writeQuestion runs one change and writes the question or the error.
func (s *Server) writeQuestion(w http.ResponseWriter, r *http.Request, scope journal.ReadScope, change func() (questions.Question, error)) {
	q, err := change()
	if err != nil {
		s.writeQuestionErr(w, r, r.PathValue("id"), scope, err)
		return
	}
	s.nameQuestion(r, &q)
	writeJSON(w, http.StatusOK, q)
}

// writeQuestionErr maps a question error to its status. A conflict carries
// details.reason and details.existing; a change of a question that is not
// open has reason closed and the current state of the question.
func (s *Server) writeQuestionErr(w http.ResponseWriter, r *http.Request, id string, scope journal.ReadScope, err error) {
	var ce *questions.ConflictError
	switch {
	case errors.As(err, &ce):
		s.nameQuestion(r, &ce.Existing)
		writeErrDetails(w, http.StatusConflict, "conflict", conflictText(ce), map[string]any{"reason": ce.Reason, "existing": ce.Existing})
	case errors.Is(err, questions.ErrClosed):
		details := map[string]any{"reason": "closed"}
		if q, gerr := s.qs.Get(r.Context(), id, scope); gerr == nil {
			s.nameQuestion(r, &q)
			details["existing"] = q
		}
		writeErrDetails(w, http.StatusConflict, "conflict", err.Error(), details)
	case errors.Is(err, questions.ErrRevision):
		writeErr(w, http.StatusPreconditionFailed, "precondition_failed", err.Error())
	case errors.Is(err, questions.ErrInvalid):
		writeErr(w, http.StatusBadRequest, "validation", err.Error())
	case errors.Is(err, questions.ErrNotFound):
		writeErr(w, http.StatusNotFound, "not_found", "question not found")
	default:
		writeErr(w, http.StatusInternalServerError, "internal", err.Error())
	}
}

// conflictText is the message of a 409 of an ask.
func conflictText(ce *questions.ConflictError) string {
	if ce.Reason == "answered" {
		return fmt.Sprintf("%s was answered on %s: %s. Use again to ask once more.", ce.Existing.ID, ce.Existing.ClosedAt.Format("2006-01-02"), ce.Existing.Answer)
	}
	return fmt.Sprintf("%s is open since %s with the same subject", ce.Existing.ID, ce.Existing.AskedAt.Format("2006-01-02 15:04"))
}
