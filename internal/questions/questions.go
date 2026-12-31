// Package questions owns the open questions that a job or an agent asks a
// person in a chat. A question keeps its status, its revision, and the
// messages that asked or reminded it. Each ask and each answer also writes a
// journal row, so recall finds the question and its answer. It imports only
// store, audience, and journal.
package questions

import (
	"cmp"
	"context"
	"database/sql"
	"errors"
	"fmt"
	"log/slog"
	"maps"
	"strings"
	"time"
	"unicode/utf8"

	"github.com/oklog/ulid/v2"
	"github.com/trebi-ai/trebi/internal/audience"
	"github.com/trebi-ai/trebi/internal/journal"
	"github.com/trebi-ai/trebi/internal/store"
)

// Status is the state of a question.
type Status string

// The statuses of a question. Only an open question changes.
const (
	StatusOpen     Status = "open"
	StatusAnswered Status = "answered"
	StatusClosed   Status = "closed"
	StatusExpired  Status = "expired"
)

// ParseStatus returns the status of s.
func ParseStatus(s string) (Status, error) {
	switch st := Status(strings.TrimSpace(s)); st {
	case StatusOpen, StatusAnswered, StatusClosed, StatusExpired:
		return st, nil
	}
	return "", fmt.Errorf("%w: status %q (use open, answered, closed, or expired)", ErrInvalid, s)
}

// The kinds of a question message.
const (
	MessageAsk    = "ask"
	MessageRemind = "remind"
)

const (
	maxTextRunes    = 2000
	maxSubjectRunes = 200
	maxAnswerRunes  = 2000
	// maxTitleRunes is the length of an Inbox title.
	maxTitleRunes = 200
	// DefaultTTL is the time after which an open question expires.
	DefaultTTL = 7 * 24 * time.Hour
	// MaxTTL is the longest expiry of one question.
	MaxTTL = 30 * 24 * time.Hour
	// answeredWindow is the time in which an answered subject blocks a new ask.
	answeredWindow = 30 * 24 * time.Hour
	defaultLimit   = 50
	maxLimit       = 200
	// timeFormat has a fixed width, so the text order is the time order.
	timeFormat = "2006-01-02T15:04:05.000000000Z"
	cols       = `q.id, q.workspace_id, q.family_id, q.owner_id, COALESCE(o.name, ''), q.run_id, q.conversation_id, q.instance, q.room,
		q.thread, q.audience_id, q.subject, q.item, q.text, q.to_person, q.status, q.answer, q.answered_by, q.close_reason,
		q.replied_at, q.reply_event_id, q.asked_at, q.last_surfaced, q.expires_at, q.closed_at, q.revision`
	from = ` FROM questions q LEFT JOIN job_index o ON o.id = q.owner_id`
)

var (
	// ErrNotFound reports a question that does not exist or that the scope
	// does not read.
	ErrNotFound = errors.New("question not found")
	// ErrInvalid reports a bad input.
	ErrInvalid = errors.New("question invalid")
	// ErrClosed reports a change of a question that is not open.
	ErrClosed = errors.New("question is not open")
	// ErrConflict reports a second ask of one subject.
	ErrConflict = errors.New("question already asked")
	// ErrRevision reports a stale revision.
	ErrRevision = errors.New("question revision is stale")
)

// ConflictError names the question that blocks an ask. Reason is asked (an
// open question of the same subject) or answered (one answered in the last
// 30 days).
type ConflictError struct {
	Existing Question
	Reason   string
}

func (e *ConflictError) Error() string {
	return fmt.Sprintf("%s: %s (%s)", ErrConflict, e.Existing.ID, e.Reason)
}

func (e *ConflictError) Unwrap() error { return ErrConflict }

// Message is one message that asked or reminded a question. Instance is the
// connection id, or ui.
type Message struct {
	Instance string    `json:"instance"`
	ID       string    `json:"id"`
	Kind     string    `json:"kind"`
	At       time.Time `json:"at"`
}

// Question is one open question to a person. Owner and PlaceName are display
// names: the service fills Owner from the index, the API fills PlaceName.
type Question struct {
	ID             string         `json:"id"`
	WorkspaceID    string         `json:"workspace_id"`
	FamilyID       string         `json:"family_id"`
	OwnerID        string         `json:"owner_id"`
	Owner          string         `json:"owner"`
	RunID          string         `json:"run_id,omitempty"`
	ConversationID string         `json:"conversation_id,omitempty"`
	Place          audience.Place `json:"place"`
	PlaceName      string         `json:"place_name,omitempty"`
	Thread         string         `json:"thread,omitempty"`
	AudienceID     string         `json:"-"`
	// Subject is the key of the caller, for example a payment stem.
	Subject string `json:"subject,omitempty"`
	// Item is the item number in a message with more than one question.
	Item         int        `json:"item,omitempty"`
	Text         string     `json:"text"`
	To           string     `json:"to,omitempty"`
	Status       Status     `json:"status"`
	Answer       string     `json:"answer,omitempty"`
	AnsweredBy   string     `json:"answered_by,omitempty"`
	CloseReason  string     `json:"close_reason,omitempty"`
	RepliedAt    *time.Time `json:"replied_at,omitempty"`
	ReplyEventID string     `json:"reply_event_id,omitempty"`
	Messages     []Message  `json:"messages"`
	AskedAt      time.Time  `json:"asked_at"`
	LastSurfaced *time.Time `json:"last_surfaced,omitempty"`
	ExpiresAt    time.Time  `json:"expires_at"`
	ClosedAt     *time.Time `json:"closed_at,omitempty"`
	Revision     int        `json:"revision"`
}

// Label is the subject of a question, else the first 80 runes of its text.
func (q Question) Label() string {
	if q.Subject != "" {
		return q.Subject
	}
	return line(q.Text, 80)
}

// busAttrs are the attrs of the frames of a question with the status that
// its row has now. The Inbox consumer reads them, so it needs no lookup.
func (q Question) busAttrs(status string) map[string]string {
	return map[string]string{
		"owner_id": q.OwnerID, "status": status, "workspace_id": q.WorkspaceID, "to": q.To,
		"instance": q.Place.Instance, "room": q.Place.Room, "conversation_id": q.ConversationID,
		"text": line(q.Text, maxTitleRunes),
	}
}

// PeopleLookup finds the people of a workspace. *workspaces.Service
// satisfies it.
type PeopleLookup interface {
	// Person gives the person with that name, found with no regard for
	// case. found is false when the workspace holds no person with the
	// name.
	Person(ctx context.Context, ws, name string) (audience.Person, bool, error)
	// Names lists the names of the people of the workspace.
	Names(ctx context.Context, ws string) ([]string, error)
}

// querier is a *sql.DB or a *sql.Tx.
type querier interface {
	QueryRowContext(ctx context.Context, query string, args ...any) *sql.Row
	QueryContext(ctx context.Context, query string, args ...any) (*sql.Rows, error)
}

// Service writes and reads the questions.
type Service struct {
	st      *store.Store
	journal *journal.Service
	// people checks the name that a question waits for. Nil checks no name.
	people PeopleLookup
	now    func() time.Time
	log    *slog.Logger
}

// New builds the question service.
func New(st *store.Store, j *journal.Service, people PeopleLookup) *Service {
	return &Service{st: st, journal: j, people: people, now: time.Now, log: slog.Default().With("source", "questions")}
}

// WithClock sets the clock of the service. Tests use it.
func (s *Service) WithClock(now func() time.Time) *Service {
	s.now = now
	return s
}

// AskInput is one new question. Place.Instance is the connection id.
type AskInput struct {
	WorkspaceID, OwnerID, RunID, ConversationID string
	Place                                       audience.Place
	Thread, AudienceID, Subject                 string
	Item                                        int
	Text, To, MessageID                         string
	// TTL is the time to the expiry; 0 is DefaultTTL.
	TTL time.Duration
	// Again asks again a subject that was answered in the last 30 days.
	Again bool
	// Urgent marks the item of the question as urgent: the agent says so.
	Urgent bool
	// Due is the time by which the answer is needed.
	Due *time.Time
}

// signalAttrs are the attrs of the ask frame that say what the item of the
// question is about: the agent marks it urgent, and the answer is due at
// a time.
func (in AskInput) signalAttrs() map[string]string {
	out := map[string]string{}
	if in.Urgent {
		out["urgent"] = "1"
	}
	if in.Due != nil {
		out["due"] = in.Due.UTC().Format(time.RFC3339)
	}
	return out
}

// check trims the input and checks its limits. A due time must be after
// now.
func (in *AskInput) check(now time.Time) error {
	in.Text, in.Subject, in.To = strings.TrimSpace(in.Text), strings.TrimSpace(in.Subject), strings.TrimSpace(in.To)
	in.MessageID = strings.TrimSpace(in.MessageID)
	switch n := utf8.RuneCountInString(in.Text); {
	case n == 0 || n > maxTextRunes:
		return fmt.Errorf("%w: a question takes 1 to %d characters, got %d", ErrInvalid, maxTextRunes, n)
	case utf8.RuneCountInString(in.Subject) > maxSubjectRunes:
		return fmt.Errorf("%w: a subject takes at most %d characters", ErrInvalid, maxSubjectRunes)
	case in.TTL < 0 || in.TTL > MaxTTL:
		return fmt.Errorf("%w: the expiry must be in 30 days or less", ErrInvalid)
	case in.Item < 0:
		return fmt.Errorf("%w: item must be 0 or more", ErrInvalid)
	case in.WorkspaceID == "" || in.OwnerID == "":
		return fmt.Errorf("%w: a question needs a workspace and an owner", ErrInvalid)
	case in.Due != nil && !in.Due.After(now):
		return fmt.Errorf("%w: due %s is not after now", ErrInvalid, in.Due.Format(time.RFC3339))
	}
	if in.TTL == 0 {
		in.TTL = DefaultTTL
	}
	return nil
}

// Ask records one question, its ask message, a journal asked row, and
// question.created in one transaction. To must name people of the workspace
// (see toPeople); Trebi stores their canonical names. An open question of
// the family with the same subject, or one answered in the last 30 days
// (unless Again), gives a *ConflictError.
func (s *Service) Ask(ctx context.Context, in AskInput) (Question, error) {
	if err := in.check(s.now()); err != nil {
		return Question{}, err
	}
	familyID, _, err := s.journal.FamilyOf(ctx, in.OwnerID)
	if errors.Is(err, journal.ErrNotFound) {
		return Question{}, fmt.Errorf("%w: owner %s", ErrInvalid, in.OwnerID)
	}
	if err != nil {
		return Question{}, err
	}
	if in.To, err = s.toPeople(ctx, in.WorkspaceID, in.To); err != nil {
		return Question{}, err
	}
	now := s.now().UTC()
	id := "qs_" + strings.ToLower(ulid.Make().String())
	attrs := Question{
		OwnerID: in.OwnerID, WorkspaceID: in.WorkspaceID, To: in.To, ConversationID: in.ConversationID,
		Place: in.Place, Text: in.Text,
	}.busAttrs(string(StatusOpen))
	maps.Copy(attrs, in.signalAttrs())
	_, err = s.st.AppendEntity(ctx, func(tx *sql.Tx) error {
		if err := s.conflict(ctx, tx, familyID, in.Subject, in.Again, now); err != nil {
			return err
		}
		if _, err := tx.ExecContext(ctx, `INSERT INTO questions (id, workspace_id, family_id, owner_id, run_id, conversation_id, instance, room,
			thread, audience_id, subject, item, text, to_person, status, asked_at, expires_at, revision, updated_at)
			VALUES (?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,1,?)`,
			id, in.WorkspaceID, familyID, in.OwnerID, in.RunID, in.ConversationID, in.Place.Instance, in.Place.Room,
			in.Thread, in.AudienceID, in.Subject, in.Item, in.Text, in.To, string(StatusOpen), ts(now), ts(now.Add(in.TTL)), ts(now)); err != nil {
			return fmt.Errorf("question insert: %w", err)
		}
		if in.MessageID != "" {
			if err := addMessage(ctx, tx, id, in.Place.Instance, in.MessageID, MessageAsk, now); err != nil {
				return err
			}
		}
		_, err := s.journal.AppendTx(ctx, tx, journal.Entry{
			WorkspaceID: in.WorkspaceID, FamilyID: familyID, OwnerID: in.OwnerID, Kind: journal.KindAsked, RunID: in.RunID,
			ConversationID: in.ConversationID, Place: in.Place, AudienceID: in.AudienceID, Ref: id, Text: in.Text, At: now,
		})
		return err
	}, store.BusEvent{
		Topic: "question.created", Entity: "question", EntityID: id, Action: "created", Revision: 1,
		Attrs: attrs,
	})
	if err != nil {
		return Question{}, err
	}
	return s.Get(ctx, id, journal.ReadScope{})
}

// CloseInput is the input of Answer and Close. Revision 0 skips the check.
// ConversationID is the chat in which the answer was recorded.
type CloseInput struct {
	Text, By, RunID, Reason, ConversationID string
	Revision                                int
}

// Answer closes an open question as answered and appends a journal decided
// row "Answer to …" with the audience of the question. An answer from outside
// the chat that asked must go back to it: see Unreturned.
func (s *Service) Answer(ctx context.Context, id string, scope journal.ReadScope, in CloseInput) (Question, error) {
	text := strings.TrimSpace(in.Text)
	if n := utf8.RuneCountInString(text); n == 0 || n > maxAnswerRunes {
		return Question{}, fmt.Errorf("%w: an answer takes 1 to %d characters, got %d", ErrInvalid, maxAnswerRunes, n)
	}
	attrs := map[string]string{"answered_in": in.ConversationID}
	return s.change(ctx, id, scope, in.Revision, attrs, func(tx *sql.Tx, q Question, now time.Time) error {
		returnAt := ""
		if q.ConversationID != "" && q.ConversationID != in.ConversationID {
			returnAt = ts(now)
		}
		if _, err := tx.ExecContext(ctx, `UPDATE questions SET status = ?, answer = ?, answered_by = ?, closed_at = ?, return_at = ? WHERE id = ?`,
			string(StatusAnswered), text, strings.TrimSpace(in.By), ts(now), returnAt, q.ID); err != nil {
			return fmt.Errorf("question answer: %w", err)
		}
		_, err := s.journal.AppendTx(ctx, tx, journal.Entry{
			WorkspaceID: q.WorkspaceID, FamilyID: q.FamilyID, OwnerID: q.OwnerID, Kind: journal.KindDecided, RunID: in.RunID,
			ConversationID: q.ConversationID, Place: q.Place, AudienceID: q.AudienceID, Ref: q.ID,
			Text: fmt.Sprintf("Answer to %q: %s", q.Label(), text), At: now,
		})
		return err
	})
}

// Unreturned lists the answered questions whose answer must go back to the
// chat that asked, and whose next try is due, oldest first.
func (s *Service) Unreturned(ctx context.Context, now time.Time) ([]Question, error) {
	return s.scan(ctx, s.st.DB(), `q.return_at <> '' AND q.return_at <= ? ORDER BY q.closed_at LIMIT ?`, ts(now), defaultLimit)
}

// MoveReturn sets the next try to return an answer. A zero time ends the tries.
func (s *Service) MoveReturn(ctx context.Context, id string, next time.Time) error {
	at := ""
	if !next.IsZero() {
		at = ts(next)
	}
	if _, err := s.st.DB().ExecContext(ctx, `UPDATE questions SET return_at = ? WHERE id = ?`, at, id); err != nil {
		return fmt.Errorf("question return: %w", err)
	}
	return nil
}

// Close closes an open question with a reason and no answer. It writes no
// journal row.
func (s *Service) Close(ctx context.Context, id string, scope journal.ReadScope, in CloseInput) (Question, error) {
	reason := strings.TrimSpace(in.Reason)
	if utf8.RuneCountInString(reason) > maxAnswerRunes {
		return Question{}, fmt.Errorf("%w: a reason takes at most %d characters", ErrInvalid, maxAnswerRunes)
	}
	return s.change(ctx, id, scope, in.Revision, nil, func(tx *sql.Tx, q Question, now time.Time) error {
		_, err := tx.ExecContext(ctx, `UPDATE questions SET status = ?, close_reason = ?, closed_at = ? WHERE id = ?`,
			string(StatusClosed), reason, ts(now), q.ID)
		return err
	})
}

// Remind records a reminder of an open question: the remind message, when
// messageID is set, and last_surfaced.
func (s *Service) Remind(ctx context.Context, id string, scope journal.ReadScope, messageID string) (Question, error) {
	messageID = strings.TrimSpace(messageID)
	return s.change(ctx, id, scope, 0, nil, func(tx *sql.Tx, q Question, now time.Time) error {
		if messageID != "" {
			if err := addMessage(ctx, tx, q.ID, q.Place.Instance, messageID, MessageRemind, now); err != nil {
				return err
			}
		}
		_, err := tx.ExecContext(ctx, `UPDATE questions SET last_surfaced = ? WHERE id = ?`, ts(now), q.ID)
		return err
	})
}

// LinkItem links the messages of an Inbox item to its open question, so that
// a reply that quotes one finds the question. An item that is not of an open
// question changes nothing.
func (s *Service) LinkItem(ctx context.Context, inboxID, instance string, messageIDs []string) error {
	if inboxID == "" || len(messageIDs) == 0 {
		return nil
	}
	return s.st.WithTx(ctx, func(tx *sql.Tx) error {
		q, err := s.one(ctx, tx, `q.status = 'open' AND 'question/' || q.id = (SELECT subject FROM inbox_items WHERE id = ?)`, inboxID)
		if errors.Is(err, ErrNotFound) {
			return nil
		}
		if err != nil {
			return err
		}
		for _, id := range messageIDs {
			if err := addMessage(ctx, tx, q.ID, instance, id, MessageAsk, s.now().UTC()); err != nil {
				return err
			}
		}
		return nil
	})
}

// LinkReplyTx marks each open question that a message (instance, replyTo)
// asked or reminded as replied by the event, in the transaction of the
// caller. The caller holds the bus lock. The status stays open. A later
// reply moves replied_at forward. It returns the count of marked questions.
func (s *Service) LinkReplyTx(ctx context.Context, tx *sql.Tx, instance, replyTo, eventID string, at time.Time) (int, error) {
	if instance == "" || replyTo == "" {
		return 0, nil
	}
	list, err := s.scan(ctx, tx, `q.status = 'open' AND q.id IN (SELECT question_id FROM question_messages WHERE instance = ? AND message_id = ?)
		ORDER BY q.asked_at`, instance, replyTo)
	if err != nil {
		return 0, err
	}
	for _, q := range list {
		if q.RepliedAt != nil && q.RepliedAt.After(at) {
			continue
		}
		if _, err := tx.ExecContext(ctx, `UPDATE questions SET replied_at = ?, reply_event_id = ? WHERE id = ?`, ts(at), eventID, q.ID); err != nil {
			return 0, fmt.Errorf("question reply: %w", err)
		}
		if err := s.updated(ctx, tx, q, s.now().UTC(), map[string]string{"replied": "1"}); err != nil {
			return 0, err
		}
	}
	return len(list), nil
}

// ListFilter selects the questions of List. Each set field must match.
type ListFilter struct {
	WorkspaceID string
	Scope       journal.ReadScope
	FamilyID    string
	OwnerID     string
	Statuses    []Status
	Place       *audience.Place
	// Person also keeps, with Place, the questions of another chat that wait
	// for this person.
	Person  string
	Subject string
	// ClosedSince keeps the questions closed at or after this time.
	ClosedSince time.Time
	// Due keeps the open questions with no reply and no reminder that were
	// asked more than Age ago.
	Due    bool
	Age    time.Duration
	Limit  int
	Cursor string
}

// where returns the conditions and the args of the filter, without the
// cursor. now is the time of the due check.
func (f ListFilter) where(now time.Time) ([]string, []any) {
	where, args := scopeWhere(f.Scope)
	conds := []string{where}
	add := func(cond string, a ...any) {
		conds = append(conds, cond)
		args = append(args, a...)
	}
	if f.WorkspaceID != "" {
		add(`q.workspace_id = ?`, f.WorkspaceID)
	}
	if f.FamilyID != "" {
		add(`q.family_id = ?`, f.FamilyID)
	}
	if f.OwnerID != "" {
		add(`q.owner_id = ?`, f.OwnerID)
	}
	if len(f.Statuses) > 0 {
		marks := make([]string, len(f.Statuses))
		for i, st := range f.Statuses {
			marks[i] = "?"
			args = append(args, string(st))
		}
		conds = append(conds, `q.status IN (`+strings.Join(marks, ",")+`)`)
	}
	switch {
	case f.Place != nil && f.Person != "":
		like := strings.NewReplacer(`\`, `\\`, `%`, `\%`, `_`, `\_`).Replace(f.Person)
		add(`((q.instance = ? AND q.room = ?) OR ' or ' || q.to_person || ' or ' LIKE ? ESCAPE '\')`,
			f.Place.Instance, f.Place.Room, "% or "+like+" or %")
	case f.Place != nil:
		add(`q.instance = ? AND q.room = ?`, f.Place.Instance, f.Place.Room)
	}
	if f.Subject != "" {
		add(`q.subject = ?`, f.Subject)
	}
	if !f.ClosedSince.IsZero() {
		add(`q.closed_at >= ?`, ts(f.ClosedSince))
	}
	if f.Due {
		add(`q.status = 'open' AND q.replied_at IS NULL AND q.asked_at <= ?
			AND NOT EXISTS (SELECT 1 FROM question_messages m WHERE m.question_id = q.id AND m.kind = 'remind')`, ts(now.Add(-f.Age)))
	}
	return conds, args
}

// List returns the questions of f, newest first, and the cursor of the next
// page ("" on the last page). The cursor is the id of the last question.
func (s *Service) List(ctx context.Context, f ListFilter) ([]Question, string, error) {
	conds, args := f.where(s.now().UTC())
	add := func(cond string, a ...any) {
		conds = append(conds, cond)
		args = append(args, a...)
	}
	if f.Cursor != "" {
		var at string
		err := s.st.DB().QueryRowContext(ctx, `SELECT asked_at FROM questions WHERE id = ?`, f.Cursor).Scan(&at)
		if errors.Is(err, sql.ErrNoRows) {
			return nil, "", fmt.Errorf("%w: cursor %q", ErrInvalid, f.Cursor)
		}
		if err != nil {
			return nil, "", fmt.Errorf("question cursor: %w", err)
		}
		add(`(q.asked_at < ? OR (q.asked_at = ? AND q.id < ?))`, at, at, f.Cursor)
	}
	limit := f.Limit
	if limit <= 0 {
		limit = defaultLimit
	}
	limit = min(limit, maxLimit)
	out, err := s.scan(ctx, s.st.DB(), strings.Join(conds, " AND ")+` ORDER BY q.asked_at DESC, q.id DESC LIMIT ?`, append(args, limit+1)...)
	if err != nil {
		return nil, "", err
	}
	next := ""
	if len(out) > limit {
		out = out[:limit]
		next = out[limit-1].ID
	}
	return out, next, nil
}

// Get returns one question that the scope reads.
func (s *Service) Get(ctx context.Context, id string, scope journal.ReadScope) (Question, error) {
	where, args := scopeWhere(scope)
	return s.one(ctx, s.st.DB(), `q.id = ? AND `+where, append([]any{id}, args...)...)
}

// ForPlace returns the open questions of one family in one room that the
// scope reads, newest first, at most n. With a person, it also returns the
// questions of another room that wait for the person.
func (s *Service) ForPlace(ctx context.Context, familyID string, place audience.Place, person string, scope journal.ReadScope, n int) ([]Question, error) {
	out, _, err := s.List(ctx, ListFilter{Scope: scope, FamilyID: familyID, Place: &place, Person: person, Statuses: []Status{StatusOpen}, Limit: n})
	return out, err
}

// ByMessage returns the open questions that a message asked or reminded.
func (s *Service) ByMessage(ctx context.Context, instance, messageID string) ([]Question, error) {
	if instance == "" || messageID == "" {
		return nil, nil
	}
	return s.scan(ctx, s.st.DB(), `q.status = 'open' AND q.id IN (SELECT question_id FROM question_messages WHERE instance = ? AND message_id = ?)
		ORDER BY q.item, q.asked_at`, instance, messageID)
}

// Surface sets last_surfaced of the questions with no bus frame: a prompt
// line is not a change of the record.
func (s *Service) Surface(ctx context.Context, ids []string, at time.Time) error {
	if len(ids) == 0 {
		return nil
	}
	args := []any{ts(at.UTC())}
	for _, id := range ids {
		args = append(args, id)
	}
	_, err := s.st.DB().ExecContext(ctx, `UPDATE questions SET last_surfaced = ? WHERE id IN (`+strings.TrimSuffix(strings.Repeat("?,", len(ids)), ",")+`)`, args...)
	if err != nil {
		return fmt.Errorf("question surface: %w", err)
	}
	return nil
}

// Expire sets expired on each open question whose expiry is at or before
// now, each with question.updated. It returns the count.
func (s *Service) Expire(ctx context.Context, now time.Time) (int, error) {
	n := 0
	err := s.st.WithBusTx(ctx, func(tx *sql.Tx) error {
		list, err := s.scan(ctx, tx, `q.status = 'open' AND q.expires_at <= ? ORDER BY q.asked_at`, ts(now.UTC()))
		if err != nil {
			return err
		}
		for _, q := range list {
			if _, err := tx.ExecContext(ctx, `UPDATE questions SET status = ?, closed_at = ? WHERE id = ?`, string(StatusExpired), ts(now.UTC()), q.ID); err != nil {
				return fmt.Errorf("question expire: %w", err)
			}
			if err := s.updated(ctx, tx, q, now.UTC(), nil); err != nil {
				return err
			}
		}
		n = len(list)
		return nil
	})
	if err != nil {
		return 0, err
	}
	return n, nil
}

// toPeople checks that to names people of the workspace and gives their
// canonical names, joined with " or ". One name comes from the caller. More
// names are the people of a chat, which the API writes when the caller
// names nobody. An unknown name gives ErrInvalid with the people of the
// workspace.
func (s *Service) toPeople(ctx context.Context, ws, to string) (string, error) {
	if to == "" || s.people == nil {
		return to, nil
	}
	names := strings.Split(to, " or ")
	for i, name := range names {
		p, ok, err := s.people.Person(ctx, ws, name)
		if err != nil {
			return "", fmt.Errorf("question to %q: %w", name, err)
		}
		if !ok {
			return "", s.unknownPerson(ctx, ws, name)
		}
		names[i] = p.Name
	}
	return strings.Join(names, " or "), nil
}

// unknownPerson is the error for a name that the workspace does not hold.
// It lists the people of the workspace.
func (s *Service) unknownPerson(ctx context.Context, ws, name string) error {
	people, err := s.people.Names(ctx, ws)
	if err != nil {
		return fmt.Errorf("%w: to: no person %q in this workspace", ErrInvalid, name)
	}
	return fmt.Errorf("%w: to: no person %q in this workspace; people: %s", ErrInvalid, name, cmp.Or(strings.Join(people, ", "), "none"))
}

// conflict returns a *ConflictError when the subject has an open question in
// the family, or an answer of the last 30 days and again is false.
func (s *Service) conflict(ctx context.Context, tx *sql.Tx, familyID, subject string, again bool, now time.Time) error {
	if subject == "" {
		return nil
	}
	type check struct {
		reason, where string
		args          []any
	}
	checks := []check{{"asked", `q.status = 'open'`, nil}}
	if !again {
		checks = append(checks, check{"answered", `q.status = 'answered' AND q.closed_at >= ?`, []any{ts(now.Add(-answeredWindow))}})
	}
	for _, c := range checks {
		q, err := s.one(ctx, tx, `q.family_id = ? AND q.subject = ? AND `+c.where+` ORDER BY q.asked_at DESC`, append([]any{familyID, subject}, c.args...)...)
		switch {
		case err == nil:
			return &ConflictError{Existing: q, Reason: c.reason}
		case !errors.Is(err, ErrNotFound):
			return err
		}
	}
	return nil
}

// change applies one write to an open question that the scope reads, bumps
// its revision, and appends question.updated with attrs in one transaction.
func (s *Service) change(ctx context.Context, id string, scope journal.ReadScope, revision int, attrs map[string]string, apply func(tx *sql.Tx, q Question, now time.Time) error) (Question, error) {
	now := s.now().UTC()
	err := s.st.WithBusTx(ctx, func(tx *sql.Tx) error {
		where, args := scopeWhere(scope)
		q, err := s.one(ctx, tx, `q.id = ? AND `+where, append([]any{id}, args...)...)
		if err != nil {
			return err
		}
		if q.Status != StatusOpen {
			return fmt.Errorf("%w: %s is %s", ErrClosed, id, q.Status)
		}
		if revision != 0 && revision != q.Revision {
			return fmt.Errorf("%w: %s has revision %d, not %d", ErrRevision, id, q.Revision, revision)
		}
		if err := apply(tx, q, now); err != nil {
			return err
		}
		return s.updated(ctx, tx, q, now, attrs)
	})
	if err != nil {
		return Question{}, err
	}
	return s.Get(ctx, id, journal.ReadScope{})
}

// updated bumps the revision of q and appends question.updated with the
// attrs of the question, the status that the row has now, and extra. The attr
// replied marks a frame that a reply in the chat caused; the status stays open
// then.
func (s *Service) updated(ctx context.Context, tx *sql.Tx, q Question, now time.Time, extra map[string]string) error {
	var status string
	var rev int64
	err := tx.QueryRowContext(ctx, `UPDATE questions SET revision = revision + 1, updated_at = ? WHERE id = ? RETURNING status, revision`,
		ts(now), q.ID).Scan(&status, &rev)
	if err != nil {
		return fmt.Errorf("question revision: %w", err)
	}
	attrs := q.busAttrs(status)
	maps.Copy(attrs, extra)
	_, err = store.AppendInTx(tx, store.BusEvent{
		Topic: "question.updated", Entity: "question", EntityID: q.ID, Action: "updated", Revision: rev,
		Attrs: attrs,
	})
	return err
}

// one reads the first question of where.
func (s *Service) one(ctx context.Context, q querier, where string, args ...any) (Question, error) {
	list, err := s.scan(ctx, q, where+` LIMIT 1`, args...)
	if err != nil {
		return Question{}, err
	}
	if len(list) == 0 {
		return Question{}, ErrNotFound
	}
	return list[0], nil
}

// scan reads the questions of where with their messages.
func (s *Service) scan(ctx context.Context, q querier, where string, args ...any) ([]Question, error) {
	rows, err := q.QueryContext(ctx, `SELECT `+cols+from+` WHERE `+where, args...)
	if err != nil {
		return nil, fmt.Errorf("question list: %w", err)
	}
	out := []Question{}
	byID := map[string]int{}
	for rows.Next() {
		var x Question
		var status, asked, expires string
		var replied, surfaced, closed sql.NullString
		if err := rows.Scan(&x.ID, &x.WorkspaceID, &x.FamilyID, &x.OwnerID, &x.Owner, &x.RunID, &x.ConversationID, &x.Place.Instance,
			&x.Place.Room, &x.Thread, &x.AudienceID, &x.Subject, &x.Item, &x.Text, &x.To, &status, &x.Answer, &x.AnsweredBy,
			&x.CloseReason, &replied, &x.ReplyEventID, &asked, &surfaced, &expires, &closed, &x.Revision); err != nil {
			_ = rows.Close() // the scan error wins
			return nil, fmt.Errorf("question scan: %w", err)
		}
		x.Status = Status(status)
		x.AskedAt, x.ExpiresAt = parseTS(asked), parseTS(expires)
		x.RepliedAt, x.LastSurfaced, x.ClosedAt = nullTS(replied), nullTS(surfaced), nullTS(closed)
		if strings.HasPrefix(x.OwnerID, "ws_") {
			x.Owner = "assistant"
		}
		x.Messages = []Message{}
		byID[x.ID] = len(out)
		out = append(out, x)
	}
	if err := rows.Err(); err != nil {
		_ = rows.Close() // the iteration error wins
		return nil, fmt.Errorf("question list: %w", err)
	}
	if err := rows.Close(); err != nil {
		return nil, err
	}
	if len(out) == 0 {
		return out, nil
	}
	ids := make([]any, 0, len(out))
	for _, x := range out {
		ids = append(ids, x.ID)
	}
	mrows, err := q.QueryContext(ctx, `SELECT question_id, instance, message_id, kind, at FROM question_messages
		WHERE question_id IN (`+strings.TrimSuffix(strings.Repeat("?,", len(ids)), ",")+`) ORDER BY at, message_id`, ids...)
	if err != nil {
		return nil, fmt.Errorf("question messages: %w", err)
	}
	defer mrows.Close()
	for mrows.Next() {
		var qid, at string
		var m Message
		if err := mrows.Scan(&qid, &m.Instance, &m.ID, &m.Kind, &at); err != nil {
			return nil, fmt.Errorf("question messages: %w", err)
		}
		m.At = parseTS(at)
		out[byID[qid]].Messages = append(out[byID[qid]].Messages, m)
	}
	return out, mrows.Err()
}

// addMessage links one message to a question. A second link of the same
// message is a no-op.
func addMessage(ctx context.Context, tx *sql.Tx, questionID, instance, messageID, kind string, at time.Time) error {
	_, err := tx.ExecContext(ctx, `INSERT INTO question_messages (question_id, instance, message_id, kind, at) VALUES (?,?,?,?,?)
		ON CONFLICT (question_id, message_id) DO NOTHING`, questionID, instance, messageID, kind, ts(at))
	if err != nil {
		return fmt.Errorf("question message: %w", err)
	}
	return nil
}

// scopeWhere is the read rule of the journal over the question columns. A
// question is never a legacy note, so the self-owner clause does not apply.
func scopeWhere(scope journal.ReadScope) (string, []any) {
	scope.SelfOwner = ""
	return scope.Where("q.")
}

func ts(t time.Time) string { return t.UTC().Format(timeFormat) }

// line is the text on one line, cut to max runes with an ellipsis.
func line(text string, max int) string {
	t := strings.Join(strings.Fields(text), " ")
	if utf8.RuneCountInString(t) > max {
		t = string([]rune(t)[:max]) + "…"
	}
	return t
}

func parseTS(s string) time.Time {
	t, _ := time.Parse(time.RFC3339Nano, s) // the service writes each time with timeFormat
	return t
}

func nullTS(s sql.NullString) *time.Time {
	if !s.Valid || s.String == "" {
		return nil
	}
	t := parseTS(s.String)
	return &t
}
