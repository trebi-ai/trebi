// Package followups owns the one-time follow-up wakes of an agent: a text,
// a due time, and the run that the due time starts.
package followups

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"log/slog"
	"strings"
	"time"
	"unicode/utf8"

	"github.com/oklog/ulid/v2"
	"github.com/trebi-ai/trebi/internal/store"
)

// State is the state of a follow-up.
type State string

const (
	StateWaiting  State = "waiting"
	StateDone     State = "done"
	StateSkipped  State = "skipped"
	StateCanceled State = "canceled"
)

// IfMissed is what happens when the due time passed while Trebi was off.
type IfMissed string

const (
	MissedRun  IfMissed = "run"
	MissedSkip IfMissed = "skip"
)

// Session is the session of the run that a follow-up starts.
type Session string

const (
	SessionNew      Session = "new"
	SessionContinue Session = "continue"
)

// Source names who or what added the follow-up.
type Source struct {
	Kind           string `json:"kind"` // person|assistant|agent|mcp|cli
	App            string `json:"app"`
	Session        string `json:"session"`
	Folder         string `json:"folder"`
	RunID          string `json:"run_id"`
	AgentID        string `json:"agent"`
	ConversationID string `json:"conversation_id"`
}

// FollowUp is one one-time wake of an agent.
type FollowUp struct {
	ID          string     `json:"id"`
	WorkspaceID string     `json:"workspace_id"`
	Workspace   string     `json:"workspace"`
	AgentID     string     `json:"agent_id"`
	Agent       string     `json:"agent"`
	Text        string     `json:"text"`
	DueAt       time.Time  `json:"due_at"`
	TimeZone    string     `json:"timezone"`
	IfMissed    IfMissed   `json:"if_missed"`
	Session     Session    `json:"session"`
	State       State      `json:"state"`
	CloseReason string     `json:"close_reason"`
	Source      Source     `json:"source"`
	RunID       string     `json:"run_id"`
	QueueID     string     `json:"queue_id"`
	JobID       string     `json:"job_id"`
	Job         string     `json:"job"`
	CreatedAt   time.Time  `json:"created_at"`
	UpdatedAt   time.Time  `json:"updated_at"`
	FiredAt     *time.Time `json:"fired_at"`
	ClosedAt    *time.Time `json:"closed_at"`
	Revision    int64      `json:"revision"`
}

// AddOpts is one new follow-up.
type AddOpts struct {
	WorkspaceID, AgentID, Text string
	DueAt                      time.Time
	TimeZone                   string
	IfMissed                   IfMissed // empty means run
	Session                    Session  // empty means new
	Source                     Source
}

// ListOpts filters List.
type ListOpts struct {
	WorkspaceID string
	AgentID     string
	States      []State
	DueBefore   *time.Time
	IDPrefix    string
	Limit       int
	After       string
}

// EditOpts changes a waiting follow-up. Nil fields stay as they are.
type EditOpts struct {
	DueAt    *time.Time
	TimeZone *string
	Text     *string
	Revision int64 // 0 means no check
}

const (
	maxTextRunes = 8000
	defaultLimit = 50
	maxLimit     = 200
	timeFormat   = "2006-01-02T15:04:05.000000000Z"
	claimLease   = 5 * time.Minute
	cols         = `f.id, f.workspace_id, COALESCE(w.name,''), f.agent_id, COALESCE(j.name,''), f.text, f.due_at, f.timezone,
		f.if_missed, f.session, f.state, COALESCE(f.close_reason,''), f.source_kind, COALESCE(f.source_app,''),
		COALESCE(f.source_session,''), COALESCE(f.source_folder,''), COALESCE(f.source_run_id,''),
		COALESCE(f.source_agent_id,''), COALESCE(f.source_conversation_id,''), COALESCE(f.run_id,''),
		COALESCE(f.queue_id,''), COALESCE(f.job_id,''), COALESCE(jb.name,''), f.created_at, f.updated_at, f.fired_at, f.closed_at, f.revision`
	from = ` FROM follow_ups f LEFT JOIN workspaces w ON w.id = f.workspace_id LEFT JOIN job_index j ON j.id = f.agent_id LEFT JOIN job_index jb ON jb.id = f.job_id`
)

var (
	// ErrNotFound reports a follow-up that does not exist.
	ErrNotFound = errors.New("follow-up not found")
	// ErrInvalid reports a bad input.
	ErrInvalid = errors.New("follow-up invalid")
	// ErrConflict reports a change of a follow-up that is not waiting, or a
	// stale revision.
	ErrConflict = errors.New("follow-up conflict")
)

// Option configures a Service.
type Option func(*Service)

// WithDefaultTimeZone sets the source of the zone used when AddOpts names
// none. It runs on each use, so a later change shows.
func WithDefaultTimeZone(f func() string) Option {
	return func(s *Service) { s.defaultTZ = f }
}

// Service owns the follow-ups.
type Service struct {
	st        *store.Store
	now       func() time.Time
	log       *slog.Logger
	defaultTZ func() string
}

// New builds the follow-up service.
func New(st *store.Store, opts ...Option) *Service {
	s := &Service{st: st, now: time.Now, log: slog.Default().With("source", "followups")}
	for _, o := range opts {
		o(s)
	}
	return s
}

// WithClock sets the clock of the service. Tests use it.
func (s *Service) WithClock(now func() time.Time) *Service {
	s.now = now
	return s
}

// Add records a waiting follow-up that starts an agent wake at DueAt.
func (s *Service) Add(ctx context.Context, o AddOpts) (FollowUp, error) { //nolint:gocyclo // one branch per validated field
	o.Text = strings.TrimSpace(o.Text)
	if n := utf8.RuneCountInString(o.Text); n == 0 || n > maxTextRunes {
		return FollowUp{}, fmt.Errorf("%w: text takes 1 to %d characters, got %d", ErrInvalid, maxTextRunes, n)
	}
	if o.WorkspaceID == "" || o.AgentID == "" {
		return FollowUp{}, fmt.Errorf("%w: a follow-up needs a workspace and an agent", ErrInvalid)
	}
	if o.IfMissed == "" {
		o.IfMissed = MissedRun
	}
	switch o.IfMissed {
	case MissedRun, MissedSkip:
	default:
		return FollowUp{}, fmt.Errorf("%w: if_missed must be run or skip", ErrInvalid)
	}
	if o.Session == "" {
		o.Session = SessionNew
	}
	switch o.Session {
	case SessionNew, SessionContinue:
	default:
		return FollowUp{}, fmt.Errorf("%w: session must be new or continue", ErrInvalid)
	}
	now := s.now().UTC()
	if o.DueAt.IsZero() || o.DueAt.Before(now.Add(-time.Minute)) {
		return FollowUp{}, fmt.Errorf("%w: That time is in the past.", ErrInvalid) //nolint:staticcheck // user-facing sentence
	}
	if o.TimeZone == "" {
		o.TimeZone = s.zone()
	}
	if _, err := time.LoadLocation(o.TimeZone); err != nil {
		return FollowUp{}, fmt.Errorf("%w: bad timezone %q", ErrInvalid, o.TimeZone)
	}
	if o.Source.Kind == "" {
		o.Source.Kind = "person"
	}
	var n int
	if err := s.st.DB().QueryRowContext(ctx, `SELECT COUNT(*) FROM job_index WHERE id=? AND workspace_id=? AND kind='agent' AND retired_at IS NULL`,
		o.AgentID, o.WorkspaceID).Scan(&n); err != nil {
		return FollowUp{}, fmt.Errorf("follow-up agent: %w", err)
	}
	if n == 0 {
		return FollowUp{}, fmt.Errorf("%w: agent %s", ErrNotFound, o.AgentID)
	}
	id := "fu_" + strings.ToLower(ulid.Make().String())
	due := o.DueAt.UTC()
	src := o.Source
	_, err := s.st.AppendEntity(ctx, func(tx *sql.Tx) error {
		_, err := tx.ExecContext(ctx, `INSERT INTO follow_ups (
			id, workspace_id, agent_id, text, due_at, timezone, if_missed, session, state,
			source_kind, source_app, source_session, source_folder, source_run_id, source_agent_id,
			source_conversation_id, created_at, updated_at, revision)
			VALUES (?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,1)`,
			id, o.WorkspaceID, o.AgentID, o.Text, ts(due), o.TimeZone, string(o.IfMissed), string(o.Session), string(StateWaiting),
			src.Kind, store.NullStr(src.App), store.NullStr(src.Session), store.NullStr(src.Folder), store.NullStr(src.RunID),
			store.NullStr(src.AgentID), store.NullStr(src.ConversationID), ts(now), ts(now))
		if err != nil {
			return fmt.Errorf("follow-up insert: %w", err)
		}
		return nil
	}, store.BusEvent{
		Topic: "follow_up.created", Entity: "follow_up", EntityID: id, Action: "created", Revision: 1,
		Attrs: map[string]string{"workspace": o.WorkspaceID, "agent_id": o.AgentID, "state": string(StateWaiting)},
	})
	if err != nil {
		return FollowUp{}, err
	}
	s.log.InfoContext(ctx, "followup.added", "id", id, "workspace", o.WorkspaceID, "agent_id", o.AgentID, "due_at", ts(due))
	return s.Get(ctx, id)
}

// Get returns one follow-up.
func (s *Service) Get(ctx context.Context, id string) (FollowUp, error) {
	return s.one(ctx, s.st.DB(), `f.id = ?`, id)
}

// List returns the follow-ups of o, ordered by due_at then id, and the page
// token of the next page ("" on the last page).
func (s *Service) List(ctx context.Context, o ListOpts) ([]FollowUp, string, error) { //nolint:gocyclo // one branch per list filter
	conds := []string{"1=1"}
	var args []any
	if o.WorkspaceID != "" {
		conds = append(conds, "f.workspace_id = ?")
		args = append(args, o.WorkspaceID)
	}
	if o.AgentID != "" {
		conds = append(conds, "f.agent_id = ?")
		args = append(args, o.AgentID)
	}
	if len(o.States) > 0 {
		marks := make([]string, len(o.States))
		for i, st := range o.States {
			marks[i] = "?"
			args = append(args, string(st))
		}
		conds = append(conds, "f.state IN ("+strings.Join(marks, ",")+")")
	}
	if o.DueBefore != nil {
		conds = append(conds, "f.due_at <= ?")
		args = append(args, ts(*o.DueBefore))
	}
	if o.IDPrefix != "" {
		conds = append(conds, `LOWER(f.id) LIKE ? ESCAPE '\'`)
		args = append(args, escapeLike(strings.ToLower(o.IDPrefix))+"%")
	}
	if o.After != "" {
		var at string
		err := s.st.DB().QueryRowContext(ctx, `SELECT due_at FROM follow_ups WHERE id = ?`, o.After).Scan(&at)
		if errors.Is(err, sql.ErrNoRows) {
			return nil, "", fmt.Errorf("%w: after %q", ErrInvalid, o.After)
		}
		if err != nil {
			return nil, "", fmt.Errorf("follow-up page: %w", err)
		}
		conds = append(conds, "(f.due_at > ? OR (f.due_at = ? AND f.id > ?))")
		args = append(args, at, at, o.After)
	}
	limit := o.Limit
	if limit <= 0 {
		limit = defaultLimit
	}
	limit = min(limit, maxLimit)
	rows, err := s.st.DB().QueryContext(ctx, `SELECT `+cols+from+` WHERE `+strings.Join(conds, " AND ")+
		` ORDER BY f.due_at ASC, f.id ASC LIMIT ?`, append(args, limit+1)...)
	if err != nil {
		return nil, "", fmt.Errorf("follow-up list: %w", err)
	}
	defer rows.Close()
	out := []FollowUp{}
	for rows.Next() {
		f, err := scanFollowUp(rows)
		if err != nil {
			return nil, "", err
		}
		out = append(out, f)
	}
	if err := rows.Err(); err != nil {
		return nil, "", fmt.Errorf("follow-up list: %w", err)
	}
	next := ""
	if len(out) > limit {
		out = out[:limit]
		next = out[limit-1].ID
	}
	return out, next, nil
}

// Edit changes a waiting follow-up. A done, skipped, or canceled row, or a
// stale revision, is a conflict.
func (s *Service) Edit(ctx context.Context, id string, o EditOpts) (FollowUp, error) {
	var due *time.Time
	if o.DueAt != nil {
		d := o.DueAt.UTC()
		now := s.now().UTC()
		if d.IsZero() || d.Before(now.Add(-time.Minute)) {
			return FollowUp{}, fmt.Errorf("%w: That time is in the past.", ErrInvalid) //nolint:staticcheck // user-facing sentence
		}
		due = &d
	}
	var text *string
	if o.Text != nil {
		t := strings.TrimSpace(*o.Text)
		if n := utf8.RuneCountInString(t); n == 0 || n > maxTextRunes {
			return FollowUp{}, fmt.Errorf("%w: text takes 1 to %d characters, got %d", ErrInvalid, maxTextRunes, n)
		}
		text = &t
	}
	if o.TimeZone != nil {
		if _, err := time.LoadLocation(*o.TimeZone); err != nil {
			return FollowUp{}, fmt.Errorf("%w: bad timezone %q", ErrInvalid, *o.TimeZone)
		}
	}
	return s.write(ctx, id, func(f *FollowUp, now time.Time) error {
		if f.State != StateWaiting {
			return fmt.Errorf("%w: %s is %s", ErrConflict, id, f.State)
		}
		if o.Revision != 0 && o.Revision != f.Revision {
			return fmt.Errorf("%w: %s has revision %d, not %d", ErrConflict, id, f.Revision, o.Revision)
		}
		if due != nil {
			f.DueAt = *due
		}
		if text != nil {
			f.Text = *text
		}
		if o.TimeZone != nil {
			f.TimeZone = *o.TimeZone
		}
		return nil
	}, "follow_up.updated", "updated", nil)
}

// Cancel cancels a waiting follow-up. The row stays, listed with state canceled.
func (s *Service) Cancel(ctx context.Context, id string) (FollowUp, error) {
	return s.write(ctx, id, func(f *FollowUp, now time.Time) error {
		if f.State != StateWaiting {
			return fmt.Errorf("%w: %s is %s", ErrConflict, id, f.State)
		}
		f.State = StateCanceled
		f.CloseReason = "canceled"
		f.ClosedAt = &now
		return nil
	}, "follow_up.canceled", "canceled", nil)
}

// ClaimDue compares and sets the waiting rows due at or before now, at most
// limit rows. Two loops never get the same row.
func (s *Service) ClaimDue(ctx context.Context, now time.Time, limit int) ([]FollowUp, error) {
	if limit <= 0 {
		limit = 20
	}
	now = now.UTC()
	stale := now.Add(-claimLease)
	var out []FollowUp
	err := s.st.WithBusTx(ctx, func(tx *sql.Tx) error {
		rows, err := tx.QueryContext(ctx, `SELECT `+cols+from+`
			WHERE f.state = ? AND f.due_at <= ? AND (f.claimed_at IS NULL OR f.claimed_at <= ?)
			ORDER BY f.due_at ASC, f.id ASC LIMIT ?`, string(StateWaiting), ts(now), ts(stale), limit)
		if err != nil {
			return fmt.Errorf("follow-up claim: %w", err)
		}
		var list []FollowUp
		for rows.Next() {
			f, err := scanFollowUp(rows)
			if err != nil {
				_ = rows.Close()
				return err
			}
			list = append(list, f)
		}
		if err := rows.Err(); err != nil {
			_ = rows.Close()
			return fmt.Errorf("follow-up claim: %w", err)
		}
		if err := rows.Close(); err != nil {
			return err
		}
		for _, f := range list {
			res, err := tx.ExecContext(ctx, `UPDATE follow_ups SET claimed_at = ?
				WHERE id = ? AND state = ? AND (claimed_at IS NULL OR claimed_at <= ?)`,
				ts(now), f.ID, string(StateWaiting), ts(stale))
			if err != nil {
				return fmt.Errorf("follow-up claim update: %w", err)
			}
			if n, _ := res.RowsAffected(); n == 1 {
				out = append(out, f)
			}
		}
		return nil
	})
	if err != nil {
		return nil, err
	}
	return out, nil
}

// ReleaseClaim puts a claimed waiting row back for the next tick.
func (s *Service) ReleaseClaim(ctx context.Context, id string) error {
	_, err := s.st.DB().ExecContext(ctx, `UPDATE follow_ups SET claimed_at = NULL WHERE id = ? AND state = ?`, id, string(StateWaiting))
	if err != nil {
		return fmt.Errorf("follow-up release: %w", err)
	}
	return nil
}

// MarkFired closes a follow-up as done by the run or queue item that it started.
func (s *Service) MarkFired(ctx context.Context, id, runID, queueID, reason string) (FollowUp, error) {
	return s.write(ctx, id, func(f *FollowUp, now time.Time) error {
		f.State = StateDone
		f.CloseReason = reason
		if runID != "" {
			f.RunID = runID
		}
		if queueID != "" {
			f.QueueID = queueID
		}
		f.FiredAt = &now
		f.ClosedAt = &now
		return nil
	}, "follow_up.fired", "fired", func(f *FollowUp) map[string]string {
		attrs := map[string]string{}
		if f.RunID != "" {
			attrs["run_id"] = f.RunID
		}
		if f.QueueID != "" {
			attrs["queue_id"] = f.QueueID
		}
		return attrs
	})
}

// MarkSkipped closes a waiting follow-up as skipped with a reason.
func (s *Service) MarkSkipped(ctx context.Context, id, reason string) (FollowUp, error) {
	return s.write(ctx, id, func(f *FollowUp, now time.Time) error {
		f.State = StateSkipped
		f.CloseReason = reason
		f.ClosedAt = &now
		return nil
	}, "follow_up.updated", "updated", nil)
}

// MarkMadeJob closes a waiting follow-up as done by the job made from it.
func (s *Service) MarkMadeJob(ctx context.Context, id, jobID string) (FollowUp, error) {
	return s.write(ctx, id, func(f *FollowUp, now time.Time) error {
		f.State = StateDone
		f.CloseReason = "made_job"
		f.JobID = jobID
		f.ClosedAt = &now
		return nil
	}, "follow_up.updated", "updated", nil)
}

// CountWaiting counts the waiting follow-ups of a workspace (all workspaces
// when workspaceID is empty).
func (s *Service) CountWaiting(ctx context.Context, workspaceID string) (int, error) {
	q := `SELECT COUNT(*) FROM follow_ups WHERE state = ?`
	args := []any{string(StateWaiting)}
	if workspaceID != "" {
		q += ` AND workspace_id = ?`
		args = append(args, workspaceID)
	}
	var n int
	if err := s.st.DB().QueryRowContext(ctx, q, args...).Scan(&n); err != nil {
		return 0, fmt.Errorf("follow-up count: %w", err)
	}
	return n, nil
}

// zone is the default timezone of the service.
func (s *Service) zone() string {
	if s.defaultTZ != nil {
		if z := strings.TrimSpace(s.defaultTZ()); z != "" {
			return z
		}
	}
	return "UTC"
}

// write runs one mutation of a follow-up and appends its bus frame in one
// transaction.
func (s *Service) write(ctx context.Context, id string, fn func(f *FollowUp, now time.Time) error,
	topic, action string, attrs func(*FollowUp) map[string]string) (FollowUp, error) {
	now := s.now().UTC()
	err := s.st.WithBusTx(ctx, func(tx *sql.Tx) error {
		f, err := s.one(ctx, tx, `f.id = ?`, id)
		if err != nil {
			return err
		}
		if err := fn(&f, now); err != nil {
			return err
		}
		f.Revision++
		f.UpdatedAt = now
		_, err = tx.ExecContext(ctx, `UPDATE follow_ups SET text = ?, due_at = ?, timezone = ?, if_missed = ?, session = ?,
			state = ?, close_reason = ?, run_id = COALESCE(NULLIF(?,''), run_id), queue_id = COALESCE(NULLIF(?,''), queue_id),
			job_id = COALESCE(NULLIF(?,''), job_id), fired_at = ?, closed_at = ?, claimed_at = NULL,
			revision = ?, updated_at = ? WHERE id = ?`,
			f.Text, ts(f.DueAt), f.TimeZone, string(f.IfMissed), string(f.Session),
			string(f.State), store.NullStr(f.CloseReason), f.RunID, f.QueueID,
			f.JobID, nullTimeTS(f.FiredAt), nullTimeTS(f.ClosedAt),
			f.Revision, ts(f.UpdatedAt), f.ID)
		if err != nil {
			return fmt.Errorf("follow-up update: %w", err)
		}
		a := map[string]string{}
		if attrs != nil {
			for k, v := range attrs(&f) {
				a[k] = v
			}
		}
		a["workspace"] = f.WorkspaceID
		a["agent_id"] = f.AgentID
		a["state"] = string(f.State)
		_, err = store.AppendInTx(tx, store.BusEvent{
			Topic: topic, Entity: "follow_up", EntityID: f.ID, Action: action, Revision: f.Revision, Attrs: a,
		})
		return err
	})
	if err != nil {
		return FollowUp{}, err
	}
	return s.Get(ctx, id)
}

type querier interface {
	QueryRowContext(ctx context.Context, query string, args ...any) *sql.Row
	QueryContext(ctx context.Context, query string, args ...any) (*sql.Rows, error)
}

func (s *Service) one(ctx context.Context, q querier, where string, args ...any) (FollowUp, error) {
	f, err := scanFollowUp(q.QueryRowContext(ctx, `SELECT `+cols+from+` WHERE `+where+` LIMIT 1`, args...))
	if errors.Is(err, sql.ErrNoRows) {
		return FollowUp{}, fmt.Errorf("%w: %s", ErrNotFound, args[0])
	}
	return f, err
}

type scanner interface{ Scan(dest ...any) error }

func scanFollowUp(row scanner) (FollowUp, error) {
	var f FollowUp
	var due, ifMissed, session, state, created, updated string
	var fired, closed sql.NullString
	if err := row.Scan(&f.ID, &f.WorkspaceID, &f.Workspace, &f.AgentID, &f.Agent, &f.Text, &due, &f.TimeZone,
		&ifMissed, &session, &state, &f.CloseReason, &f.Source.Kind, &f.Source.App,
		&f.Source.Session, &f.Source.Folder, &f.Source.RunID, &f.Source.AgentID, &f.Source.ConversationID,
		&f.RunID, &f.QueueID, &f.JobID, &f.Job, &created, &updated, &fired, &closed, &f.Revision); err != nil {
		return FollowUp{}, err
	}
	f.DueAt, f.CreatedAt, f.UpdatedAt = parseTS(due), parseTS(created), parseTS(updated)
	f.IfMissed, f.Session, f.State = IfMissed(ifMissed), Session(session), State(state)
	f.FiredAt, f.ClosedAt = nullTS(fired), nullTS(closed)
	return f, nil
}

func ts(t time.Time) string { return t.UTC().Format(timeFormat) }

// escapeLike escapes the LIKE wildcards of a prefix.
func escapeLike(s string) string {
	r := strings.NewReplacer(`\`, `\\`, `%`, `\%`, `_`, `\_`)
	return r.Replace(s)
}

func parseTS(v string) time.Time {
	if t := store.ParseTS(v); !t.IsZero() {
		return t
	}
	t, _ := time.Parse(time.RFC3339Nano, v)
	return t.UTC()
}

func nullTS(v sql.NullString) *time.Time {
	if !v.Valid || v.String == "" {
		return nil
	}
	t := parseTS(v.String)
	return &t
}

func nullTimeTS(t *time.Time) any {
	if t == nil {
		return nil
	}
	return ts(*t)
}
