// Package outbox owns the durable pipe for outgoing messages (plan
// 2026-09-28 Part A). One table holds every email and connector channel
// send. The service claims due rows, backs off, and emits the bus frames.
// It does not know how to send: each Kind registers a Sender.
package outbox

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"math/rand/v2"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/oklog/ulid/v2"
	"github.com/trebi-ai/trebi/internal/notify"
	"github.com/trebi-ai/trebi/internal/store"
)

// Kind is the send path of a row.
type Kind string

// Status is the delivery state of a row.
type Status string

// Purpose is why a row exists.
type Purpose string

const (
	KindEmail   Kind = "email"
	KindChannel Kind = "channel"
	// KindOperation is a held call of a connector operation that messages
	// people. The call runs once, when a person releases the row.
	KindOperation Kind = "operation"

	StatusPending  Status = "pending"
	StatusSending  Status = "sending"
	StatusSent     Status = "sent"
	StatusFailed   Status = "failed"
	StatusCanceled Status = "canceled"

	PurposeReply  Purpose = "reply"
	PurposeAlert  Purpose = "alert"
	PurposeReport Purpose = "report"
	PurposeSend   Purpose = "send"
	PurposeTest   Purpose = "test"
	PurposeDaily  Purpose = "daily"
)

var (
	// ErrNotFound is a missing row.
	ErrNotFound = errors.New("outbox row not found")
	// ErrConflict is an action the row status does not allow.
	ErrConflict = errors.New("outbox row status does not allow this action")
	// ErrNoSender is a row whose Kind has no registered Sender.
	ErrNoSender = errors.New("outbox kind has no sender")
	// ErrHeld is an action that a row held for a person does not allow.
	ErrHeld = errors.New("outbox row waits for a person to decide")
	// ErrNotHeld is a release of a row that no person holds.
	ErrNotHeld = errors.New("outbox row is not held for a person")
)

const (
	dueBatch       = 20
	staleClaim     = 2 * time.Minute
	waitPoll       = 2 * time.Second
	retention      = 30 * 24 * time.Hour
	defaultMax     = 5
	defaultLimit   = 50
	maxLimit       = 500
	errorMessageMx = 4000
)

// Row is one outgoing message and its delivery state. Body and Parts are
// empty after the row is sent.
type Row struct {
	ID             string            `json:"id"`
	Kind           Kind              `json:"kind"`
	Purpose        Purpose           `json:"purpose"`
	WorkspaceID    string            `json:"workspace_id,omitempty"`
	Instance       string            `json:"instance,omitempty"`
	Room           string            `json:"room,omitempty"`
	Thread         string            `json:"thread,omitempty"`
	Recipients     string            `json:"recipients,omitempty"`
	Subject        string            `json:"subject,omitempty"`
	Body           string            `json:"body,omitempty"`
	Parts          []byte            `json:"-"` // sender-owned extra content, such as email HTML and files
	Env            map[string]string `json:"-"`
	ConversationID string            `json:"conversation_id,omitempty"`
	RunID          string            `json:"run_id,omitempty"`
	InboxID        string            `json:"inbox_id,omitempty"`
	EmailRowID     string            `json:"email_row_id,omitempty"`
	DedupeKey      string            `json:"dedupe_key,omitempty"`
	BatchID        string            `json:"batch_id,omitempty"` // the batch of the row; "" for a row alone
	RouteStep      *int              `json:"route_step,omitempty"`
	Route          []notify.Step     `json:"route,omitempty"`
	Status         Status            `json:"status"`
	HoldReason     string            `json:"hold_reason,omitempty"`
	Agent          string            `json:"agent,omitempty"`   // owner agent of a held send; "" for an old row
	Place          *Place            `json:"place,omitempty"`   // names at hold time, for the inbox texts
	Waiting        int               `json:"waiting,omitempty"` // other held rows of the agent; the API sets it
	Attempts       int               `json:"attempts"`
	MaxAttempts    int               `json:"max_attempts"`
	NextAttemptAt  *time.Time        `json:"next_attempt_at,omitempty"`
	ClaimedAt      *time.Time        `json:"claimed_at,omitempty"`
	ErrorMessage   string            `json:"error,omitempty"`
	CreatedAt      time.Time         `json:"created_at"`
	SentAt         *time.Time        `json:"sent_at,omitempty"`
	Revision       int64             `json:"revision"`
	GapMS          int64             `json:"-"` // the gap before this row of a batch; 0 for the first row
}

// Place is the room, and the parent of the room, that a held send goes to. It
// holds the names at hold time, so the texts do not call the connection again.
type Place struct {
	RoomName   string `json:"room_name,omitempty"`
	RoomKind   string `json:"room_kind,omitempty"`
	ParentID   string `json:"parent_id,omitempty"`
	ParentName string `json:"parent_name,omitempty"`
}

// Sender delivers one row. email.Service and channels.Service implement it.
type Sender interface {
	Deliver(ctx context.Context, r Row) error
}

// Watcher is an optional Sender method set. The outbox calls Changed after
// each committed status change of a row of that Kind.
type Watcher interface {
	Changed(ctx context.Context, r Row)
}

// Permanent marks an error that no retry can fix.
type Permanent struct{ Err error }

func (p Permanent) Error() string { return p.Err.Error() }
func (p Permanent) Unwrap() error { return p.Err }

// Hold keeps a row pending with a hold reason and no attempt count, until
// Release wakes it. A channel whose session needs a login returns it.
type Hold struct {
	Reason string
	Err    error
}

func (h Hold) Error() string { return h.Err.Error() }
func (h Hold) Unwrap() error { return h.Err }

// RetryAfter is a failure whose next attempt waits at least After.
type RetryAfter struct {
	After time.Duration
	Err   error
}

func (r RetryAfter) Error() string { return r.Err.Error() }
func (r RetryAfter) Unwrap() error { return r.Err }

// Canceled stops a row in sending with no failure and no alert. The reason
// becomes the error message of the row.
type Canceled struct{ Reason string }

func (c Canceled) Error() string { return "canceled: " + c.Reason }

const (
	// HoldAuthRequired is the hold reason of a channel that needs a login.
	HoldAuthRequired = "auth_required"
	// HoldNotInContacts is the hold reason of a send to a person outside the
	// contacts of the sender. Only ReleaseHeld clears it.
	HoldNotInContacts = "not_in_contacts"
	// ReasonExpired is the error of a held row that nobody decided.
	ReasonExpired = "expired"
	// HeldTTL is how long a held row waits for a person.
	HeldTTL = 7 * 24 * time.Hour
)

// Policy is the retry shape of one Kind.
type Policy struct {
	Base, Max time.Duration
	Attempts  int
}

// Backoff is the wait after the given failed attempt count (1-based).
func (p Policy) Backoff(attempts int) time.Duration {
	if attempts < 1 {
		attempts = 1
	}
	d := p.Base << (attempts - 1)
	if d > p.Max || d <= 0 {
		d = p.Max
	}
	return d
}

// Filter narrows List. Empty fields match every row.
type Filter struct {
	Kind           Kind
	Status         Status
	Purpose        Purpose
	WorkspaceID    string
	ConversationID string
	InboxID        string
	Agent          string // owner agent of a held send
	Batch          string // one batch, by id
	// Held keeps the pending rows that wait for a person to decide.
	Held bool
	// Oldest lists the oldest row first.
	Oldest bool
	RunIDs []string // any of; used for the agent-token scope
	Query  string   // text in room, recipients, instance, subject, or body
	Cursor string
	Limit  int
}

// Service owns the outbox table.
type Service struct {
	st  *store.Store
	log *slog.Logger
	now func() time.Time
	rnd func(n int64) int64

	mu       sync.RWMutex
	senders  map[Kind]Sender
	policies map[Kind]Policy
}

// New builds the service. Register the senders before the worker starts.
func New(st *store.Store) *Service {
	return &Service{
		st: st, now: time.Now, rnd: rand.Int64N,
		log:      slog.Default().With("source", "outbox"),
		senders:  map[Kind]Sender{},
		policies: map[Kind]Policy{},
	}
}

// WithClock replaces the clock. Tests use it.
func (s *Service) WithClock(now func() time.Time) *Service {
	s.now = now
	return s
}

// WithRand replaces the source of the gap of a batch. Tests use it.
func (s *Service) WithRand(f func(n int64) int64) *Service {
	s.rnd = f
	return s
}

// Register installs the Sender and the retry Policy of one Kind.
func (s *Service) Register(k Kind, snd Sender, p Policy) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.senders[k] = snd
	s.policies[k] = p
}

// Enqueue writes one pending row and emits outbox.queued, or outbox.held for
// a row with a HoldReason. A row with a DedupeKey that already exists is not
// written again: Enqueue returns the stored row and no frame.
func (s *Service) Enqueue(ctx context.Context, r Row) (Row, error) {
	return s.EnqueueTx(ctx, nil, r)
}

// EnqueueTx is Enqueue with a caller write in the same transaction. The
// write runs first; an error from it rolls back both.
func (s *Service) EnqueueTx(ctx context.Context, write func(tx *sql.Tx, r Row) error, r Row) (Row, error) {
	r = s.prepare(r)
	err := s.commit(ctx, func(tx *sql.Tx) (Row, string, error) {
		if write != nil {
			if err := write(tx, r); err != nil {
				return Row{}, "", err
			}
		}
		inserted, err := s.insertRow(ctx, tx, r)
		if err != nil {
			return Row{}, "", err
		}
		if !inserted {
			return Row{}, "", errNoChange
		}
		return r, r.queuedTopic(), nil
	})
	if errors.Is(err, errNoChange) {
		return s.ByKey(ctx, r.DedupeKey)
	}
	if err != nil {
		return Row{}, err
	}
	s.log.InfoContext(ctx, r.queuedTopic(), "row", r.ID, "kind", r.Kind, "purpose", r.Purpose)
	return s.Get(ctx, r.ID)
}

// EnqueueBatch writes rows as one batch in one transaction and returns the
// batch id and the rows in order. Only the head of a batch is due: the
// lowest row that is pending or sending. It waits for its gap after the
// last send of the batch and for the window. A row with a DedupeKey that
// exists is not written again: its stored row comes back in its place.
func (s *Service) EnqueueBatch(ctx context.Context, p Pace, rows []Row) (string, []Row, error) {
	if len(rows) == 0 {
		return "", nil, errors.New("outbox batch has no rows")
	}
	now := s.now().UTC()
	batchID := ulid.Make().String()
	var window any
	if p.Window != nil {
		b, _ := json.Marshal(p.Window.spec())
		window = string(b)
	}
	out, queued := make([]Row, len(rows)), []Row{}
	err := s.commit(ctx, func(tx *sql.Tx) (Row, string, error) {
		if _, err := tx.ExecContext(ctx, `
INSERT INTO outbox_batches (id, workspace_id, gap_min_ms, gap_max_ms, window_json, created_at) VALUES (?,?,?,?,?,?)`,
			batchID, rows[0].WorkspaceID, p.GapMin.Milliseconds(), p.GapMax.Milliseconds(), window, fmtTS(now)); err != nil {
			return Row{}, "", fmt.Errorf("outbox batch insert: %w", err)
		}
		const stored = `SELECT ` + rowCols + ` FROM outbox WHERE `
		for i := range rows {
			r := s.prepare(rows[i])
			r.BatchID = batchID
			if i == 0 {
				if p.Window != nil {
					at := p.Window.Next(now)
					r.NextAttemptAt = &at
				}
			} else {
				r.GapMS = p.Gap(s.rnd).Milliseconds()
			}
			inserted, err := s.insertRow(ctx, tx, r)
			if err != nil {
				return Row{}, "", err
			}
			if inserted {
				out[i], err = scanRow(tx.QueryRowContext(ctx, stored+`id=?`, r.ID))
			} else {
				out[i], err = scanRow(tx.QueryRowContext(ctx, stored+`dedupe_key=?`, r.DedupeKey))
			}
			if err != nil {
				return Row{}, "", err
			}
			if inserted {
				queued = append(queued, out[i])
				if _, err := store.AppendInTx(tx, frame(out[i], out[i].queuedTopic())); err != nil {
					return Row{}, "", err
				}
			}
		}
		return Row{}, "", nil // each new row appended its frame
	})
	if err != nil {
		return "", nil, err
	}
	for _, r := range queued {
		s.log.InfoContext(ctx, r.queuedTopic(), "row", r.ID, "batch", batchID, "kind", r.Kind, "purpose", r.Purpose)
	}
	return batchID, out, nil
}

// SendDue releases stale claims, then claims and delivers up to 20 due
// rows. Delivery is at least once: a crash after a send and before the
// mark sends the row again.
func (s *Service) SendDue(ctx context.Context, now time.Time) error {
	if err := s.releaseStale(ctx, now); err != nil {
		return err
	}
	ids, err := s.dueIDs(ctx, now)
	if err != nil {
		return err
	}
	for _, id := range ids {
		if err := ctx.Err(); err != nil {
			return err
		}
		if _, err := s.attempt(ctx, id, now); err != nil && !errors.Is(err, errNoChange) {
			s.log.WarnContext(ctx, "outbox attempt", "row", id, "error", err.Error())
		}
	}
	return nil
}

// SendNow makes one synchronous attempt on a pending row and returns the
// row after it. A row that is not pending is returned as it is.
func (s *Service) SendNow(ctx context.Context, id string) (Row, error) {
	r, err := s.attempt(ctx, id, s.now())
	if errors.Is(err, errNoChange) {
		return s.Get(ctx, id)
	}
	return r, err
}

// Retry sets a failed or canceled row back to pending with attempts 0. A row
// that was held for a person is ErrHeld, also after a cancel or an expiry:
// only ReleaseHeld lets it go.
func (s *Service) Retry(ctx context.Context, id string) (Row, error) {
	r, err := s.Get(ctx, id)
	if err != nil {
		return Row{}, err
	}
	if r.HoldReason == HoldNotInContacts {
		return Row{}, ErrHeld
	}
	return s.transition(ctx, id, "outbox.queued", []Status{StatusFailed, StatusCanceled}, `
UPDATE outbox SET status='pending', attempts=0, next_attempt_at=NULL, claimed_at=NULL,
  error_message=NULL, hold_reason='', revision=revision+1
WHERE id=? AND status IN ('failed','canceled') AND hold_reason<>'`+HoldNotInContacts+`'`)
}

// ReleaseHeld clears the hold of a pending row that waits for a person. The
// caller sends the row after it.
func (s *Service) ReleaseHeld(ctx context.Context, id string) (Row, error) {
	row, err := s.transition(ctx, id, "outbox.released", []Status{StatusPending}, `
UPDATE outbox SET hold_reason='', next_attempt_at=NULL, revision=revision+1
WHERE id=? AND status='pending' AND hold_reason='`+HoldNotInContacts+`'`)
	if errors.Is(err, ErrConflict) {
		return Row{}, ErrNotHeld
	}
	return row, err
}

// CountHeld counts the pending rows that wait for a person to decide, for one
// agent of a workspace.
func (s *Service) CountHeld(ctx context.Context, workspaceID, agent string) (int, error) {
	var n int
	err := s.st.DB().QueryRowContext(ctx, `
SELECT count(*) FROM outbox WHERE workspace_id=? AND agent=? AND status='pending' AND hold_reason=?`,
		workspaceID, agent, HoldNotInContacts).Scan(&n)
	if err != nil {
		return 0, fmt.Errorf("outbox count held: %w", err)
	}
	return n, nil
}

// ExpireHeld cancels the held rows that wait longer than HeldTTL, with the
// error "expired", and returns them. The hold reason stays on the row.
func (s *Service) ExpireHeld(ctx context.Context, now time.Time) ([]Row, error) {
	rows, err := s.st.DB().QueryContext(ctx, `
SELECT id FROM outbox WHERE status='pending' AND hold_reason=? AND created_at < ? ORDER BY id`,
		HoldNotInContacts, fmtTS(now.Add(-HeldTTL)))
	if err != nil {
		return nil, fmt.Errorf("outbox expire held: %w", err)
	}
	var ids []string
	for rows.Next() {
		var id string
		if err := rows.Scan(&id); err != nil {
			_ = rows.Close() // the scan error wins
			return nil, err
		}
		ids = append(ids, id)
	}
	if err := rows.Close(); err != nil {
		return nil, err
	}
	var out []Row
	for _, id := range ids {
		row, err := s.transition(ctx, id, "outbox.canceled", []Status{StatusPending}, `
UPDATE outbox SET status='canceled', error_message='`+ReasonExpired+`', next_attempt_at=NULL, claimed_at=NULL, revision=revision+1
WHERE id=? AND status='pending' AND hold_reason='`+HoldNotInContacts+`'`)
		switch {
		case errors.Is(err, ErrConflict), errors.Is(err, ErrNotFound):
			// A person decided in the meantime.
		case err != nil:
			return out, err
		default:
			s.log.InfoContext(ctx, "outbox.canceled", "row", id, "reason", ReasonExpired)
			out = append(out, row)
		}
	}
	return out, nil
}

// Cancel stops a pending or failed row. A sent row cannot be canceled.
func (s *Service) Cancel(ctx context.Context, id string) (Row, error) {
	return s.transition(ctx, id, "outbox.canceled", []Status{StatusPending, StatusFailed}, `
UPDATE outbox SET status='canceled', next_attempt_at=NULL, claimed_at=NULL, revision=revision+1
WHERE id=? AND status IN ('pending','failed')`)
}

// Get returns one row, or ErrNotFound.
func (s *Service) Get(ctx context.Context, id string) (Row, error) {
	r, err := scanRow(s.st.DB().QueryRowContext(ctx, `SELECT `+rowCols+` FROM outbox WHERE id=?`, id))
	if errors.Is(err, sql.ErrNoRows) {
		return Row{}, ErrNotFound
	}
	return r, err
}

// ByKey returns the row with a dedupe key, or ErrNotFound.
func (s *Service) ByKey(ctx context.Context, key string) (Row, error) {
	r, err := scanRow(s.st.DB().QueryRowContext(ctx, `SELECT `+rowCols+` FROM outbox WHERE dedupe_key=?`, key))
	if errors.Is(err, sql.ErrNoRows) {
		return Row{}, ErrNotFound
	}
	return r, err
}

// Wait returns the row when no worker changes it on its own: it is sent,
// failed, canceled, or held for a person or a login.
func (s *Service) Wait(ctx context.Context, id string) (Row, error) {
	tick := time.NewTicker(waitPoll) // a release of a connection writes no frame
	defer tick.Stop()
	for {
		wake := s.st.BusWake()
		r, err := s.Get(ctx, id)
		if err != nil || r.HoldReason != "" || (r.Status != StatusPending && r.Status != StatusSending) {
			return r, err
		}
		select {
		case <-ctx.Done():
			return r, ctx.Err()
		case <-wake:
		case <-tick.C:
		}
	}
}

// List returns rows newest first and the cursor of the next page.
func (s *Service) List(ctx context.Context, f Filter) ([]Row, string, error) {
	limit := f.Limit
	if limit <= 0 {
		limit = defaultLimit
	}
	limit = min(limit, maxLimit)
	q := `SELECT ` + rowCols + ` FROM outbox WHERE 1=1`
	var args []any
	add := func(clause, v string) {
		if v != "" {
			q += clause
			args = append(args, v)
		}
	}
	add(` AND kind=?`, string(f.Kind))
	add(` AND status=?`, string(f.Status))
	add(` AND purpose=?`, string(f.Purpose))
	add(` AND workspace_id=?`, f.WorkspaceID)
	add(` AND conversation_id=?`, f.ConversationID)
	add(` AND inbox_id=?`, f.InboxID)
	add(` AND agent=?`, f.Agent)
	add(` AND batch_id=?`, f.Batch)
	if f.Oldest {
		add(` AND id > ?`, f.Cursor)
	} else {
		add(` AND id < ?`, f.Cursor)
	}
	if f.Held {
		q += ` AND status='pending' AND hold_reason=?`
		args = append(args, HoldNotInContacts)
	}
	if text := strings.TrimSpace(f.Query); text != "" {
		cond, likes := store.ContainsSQL(text, "room", "recipients", "instance", "subject", "body")
		q += ` AND ` + cond
		args = append(args, likes...)
	}
	if f.RunIDs != nil {
		if len(f.RunIDs) == 0 {
			return []Row{}, "", nil
		}
		q += ` AND run_id IN (?` + repeatPlaceholders(len(f.RunIDs)-1) + `)`
		for _, id := range f.RunIDs {
			args = append(args, id)
		}
	}
	if f.Oldest {
		q += ` ORDER BY id ASC LIMIT ?`
	} else {
		q += ` ORDER BY id DESC LIMIT ?`
	}
	args = append(args, limit+1)
	rows, err := s.st.DB().QueryContext(ctx, q, args...)
	if err != nil {
		return nil, "", fmt.Errorf("outbox list: %w", err)
	}
	defer func() { _ = rows.Close() }()
	out := []Row{}
	for rows.Next() {
		r, err := scanRow(rows)
		if err != nil {
			return nil, "", err
		}
		out = append(out, r)
	}
	if err := rows.Err(); err != nil {
		return nil, "", err
	}
	next := ""
	if len(out) > limit {
		out = out[:limit]
		next = out[limit-1].ID
	}
	return out, next, nil
}

// Prune deletes sent and canceled rows older than 30 days, and a batch
// that has no row left.
func (s *Service) Prune(ctx context.Context, now time.Time) error {
	cutoff := fmtTS(now.Add(-retention))
	if _, err := s.st.DB().ExecContext(ctx,
		`DELETE FROM outbox WHERE status IN ('sent','canceled') AND created_at < ?`, cutoff); err != nil {
		return fmt.Errorf("outbox prune: %w", err)
	}
	if _, err := s.st.DB().ExecContext(ctx,
		`DELETE FROM outbox_batches WHERE NOT EXISTS (SELECT 1 FROM outbox WHERE batch_id = outbox_batches.id)`); err != nil {
		return fmt.Errorf("outbox prune batches: %w", err)
	}
	return nil
}

// errNoChange stops a write that changed no row, so no frame goes out.
var errNoChange = errors.New("outbox row unchanged")

// attempt claims one pending due row, delivers it, and marks the result. A
// row of a batch must be the head of its batch and must have waited for
// its gap and its window. The claim emits outbox.sending.
func (s *Service) attempt(ctx context.Context, id string, now time.Time) (Row, error) {
	due, err := s.batchDue(ctx, id, now)
	if err != nil {
		return Row{}, err
	}
	if !due {
		return Row{}, errNoChange
	}
	var r Row
	err = s.commit(ctx, func(tx *sql.Tx) (Row, string, error) {
		res, err := tx.ExecContext(ctx, `
UPDATE outbox SET status='sending', claimed_at=?, revision=revision+1
WHERE id=? AND status='pending' AND hold_reason<>'`+HoldNotInContacts+`'`, fmtTS(now), id)
		if err != nil {
			return Row{}, "", fmt.Errorf("outbox claim: %w", err)
		}
		if n, _ := res.RowsAffected(); n == 0 {
			return Row{}, "", errNoChange
		}
		row, err := scanRow(tx.QueryRowContext(ctx, `SELECT `+rowCols+` FROM outbox WHERE id=?`, id))
		r = row
		return row, "outbox.sending", err
	})
	if err != nil {
		return Row{}, err
	}
	snd, pol, ok := s.sender(r.Kind)
	var sendErr error
	if !ok {
		sendErr = Permanent{Err: fmt.Errorf("%w: %s", ErrNoSender, r.Kind)}
	} else {
		sendErr = snd.Deliver(ctx, r)
	}
	if sendErr == nil {
		return s.markSent(ctx, r)
	}
	if ctx.Err() != nil {
		// Shutdown: give the claim back so the next start sends it. Best
		// effort; the stale sweep also frees it.
		_, _ = s.transition(context.WithoutCancel(ctx), id, "outbox.queued", []Status{StatusSending}, `
UPDATE outbox SET status='pending', claimed_at=NULL, revision=revision+1 WHERE id=? AND status='sending'`)
		return r, ctx.Err()
	}
	var hold Hold
	if errors.As(sendErr, &hold) {
		return s.markHeld(ctx, r, hold)
	}
	var canceled Canceled
	if errors.As(sendErr, &canceled) {
		return s.markCanceled(ctx, r, canceled.Reason)
	}
	attempts := r.Attempts + 1
	var perm Permanent
	if errors.As(sendErr, &perm) || attempts >= r.MaxAttempts {
		return s.markFailed(ctx, r, attempts, sendErr.Error())
	}
	wait := pol.Backoff(attempts)
	var ra RetryAfter
	if errors.As(sendErr, &ra) && ra.After > wait {
		wait = ra.After
	}
	return s.markRetry(ctx, r, attempts, now.Add(wait), sendErr.Error())
}

func (s *Service) markHeld(ctx context.Context, r Row, h Hold) (Row, error) {
	var out Row
	err := s.commit(ctx, func(tx *sql.Tx) (Row, string, error) {
		if _, err := tx.ExecContext(ctx, `
UPDATE outbox SET status='pending', hold_reason=?, claimed_at=NULL, next_attempt_at=NULL,
  error_message=?, revision=revision+1
WHERE id=?`, h.Reason, truncate(h.Error()), r.ID); err != nil {
			return Row{}, "", err
		}
		if err := s.stampBatch(ctx, tx, r); err != nil {
			return Row{}, "", err
		}
		row, err := scanRow(tx.QueryRowContext(ctx, `SELECT `+rowCols+` FROM outbox WHERE id=?`, r.ID))
		out = row
		return row, "outbox.queued", err
	})
	if err == nil {
		s.log.InfoContext(ctx, "outbox.queued", "row", r.ID, "hold_reason", h.Reason)
		s.changed(ctx, out)
	}
	return out, err
}

// Release wakes the rows of a connector instance that wait for a login. It
// returns the count of rows it woke. A row held for a person stays held.
func (s *Service) Release(ctx context.Context, instance string) (int, error) {
	res, err := s.st.DB().ExecContext(ctx, `
UPDATE outbox SET hold_reason='', next_attempt_at=NULL, revision=revision+1
WHERE status='pending' AND hold_reason=? AND instance=?`, HoldAuthRequired, instance)
	if err != nil {
		return 0, fmt.Errorf("outbox release: %w", err)
	}
	n, _ := res.RowsAffected()
	if n > 0 {
		s.log.InfoContext(ctx, "outbox.queued", "instance", instance, "released", n)
	}
	return int(n), nil
}

// LaterSent reports if a later row of the same kind and conversation is
// already sent. Row ids are ULIDs, so a later id is a later row.
func (s *Service) LaterSent(ctx context.Context, r Row) (bool, error) {
	var one int
	err := s.st.DB().QueryRowContext(ctx,
		`SELECT 1 FROM outbox WHERE kind=? AND conversation_id=? AND id > ? AND status='sent' LIMIT 1`,
		string(r.Kind), r.ConversationID, r.ID).Scan(&one)
	if errors.Is(err, sql.ErrNoRows) {
		return false, nil
	}
	if err != nil {
		return false, fmt.Errorf("outbox later sent %s: %w", r.ID, err)
	}
	return true, nil
}

// prepare fills the fields of a new row that the caller leaves out.
func (s *Service) prepare(r Row) Row {
	if r.ID == "" {
		r.ID = ulid.Make().String()
	}
	if r.MaxAttempts <= 0 {
		if _, p, ok := s.sender(r.Kind); ok && p.Attempts > 0 {
			r.MaxAttempts = p.Attempts
		} else {
			r.MaxAttempts = defaultMax
		}
	}
	r.Status, r.NextAttemptAt = StatusPending, nil
	r.CreatedAt, r.Revision = s.now().UTC(), 1
	return r
}

// insertRow writes one new row. It gives false when a row with the same
// DedupeKey is in the store.
func (s *Service) insertRow(ctx context.Context, tx *sql.Tx, r Row) (bool, error) {
	env, _ := json.Marshal(nonNilEnv(r.Env))
	var route any
	if r.Route != nil {
		b, _ := json.Marshal(r.Route)
		route = string(b)
	}
	var routeStep any
	if r.RouteStep != nil {
		routeStep = *r.RouteStep
	}
	var place any
	if r.Place != nil {
		b, _ := json.Marshal(r.Place)
		place = string(b)
	}
	var next any
	if r.NextAttemptAt != nil {
		next = fmtTS(*r.NextAttemptAt)
	}
	res, err := tx.ExecContext(ctx, `
INSERT INTO outbox (id, kind, purpose, workspace_id, instance, room, thread, recipients, subject, body,
  parts, env_json, conversation_id, run_id, inbox_id, email_row_id, dedupe_key, route_step, route_json,
  status, hold_reason, attempts, max_attempts, created_at, revision, agent, place_json, batch_id, gap_ms, next_attempt_at)
VALUES (?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,0,?,?,1,?,?,?,?,?)
ON CONFLICT (dedupe_key) WHERE dedupe_key IS NOT NULL DO NOTHING`,
		r.ID, string(r.Kind), string(r.Purpose), r.WorkspaceID, r.Instance, r.Room, r.Thread,
		r.Recipients, r.Subject, r.Body, store.NullStr(string(r.Parts)), string(env), store.NullStr(r.ConversationID), store.NullStr(r.RunID),
		store.NullStr(r.InboxID), store.NullStr(r.EmailRowID), store.NullStr(r.DedupeKey),
		routeStep, route, string(StatusPending), r.HoldReason, r.MaxAttempts, fmtTS(r.CreatedAt), r.Agent, place,
		store.NullStr(r.BatchID), r.GapMS, next)
	if err != nil {
		return false, fmt.Errorf("outbox insert: %w", err)
	}
	n, _ := res.RowsAffected()
	return n > 0, nil
}

func (s *Service) markCanceled(ctx context.Context, r Row, reason string) (Row, error) {
	var out Row
	err := s.commit(ctx, func(tx *sql.Tx) (Row, string, error) {
		if _, err := tx.ExecContext(ctx, `
UPDATE outbox SET status='canceled', error_message=?, claimed_at=NULL, next_attempt_at=NULL, revision=revision+1
WHERE id=? AND status='sending'`, truncate(reason), r.ID); err != nil {
			return Row{}, "", err
		}
		row, err := scanRow(tx.QueryRowContext(ctx, `SELECT `+rowCols+` FROM outbox WHERE id=?`, r.ID))
		out = row
		return row, "outbox.canceled", err
	})
	if err == nil {
		s.log.InfoContext(ctx, "outbox.canceled", "row", r.ID, "reason", reason)
		s.changed(ctx, out)
	}
	return out, err
}

func (s *Service) markSent(ctx context.Context, r Row) (Row, error) {
	var out Row
	err := s.commit(ctx, func(tx *sql.Tx) (Row, string, error) {
		if _, err := tx.ExecContext(ctx, `
UPDATE outbox SET status='sent', sent_at=?, body=NULL, parts=NULL, env_json='{}', error_message=NULL,
  attempts=attempts+1, claimed_at=NULL, next_attempt_at=NULL, revision=revision+1
WHERE id=?`, fmtTS(s.now()), r.ID); err != nil {
			return Row{}, "", err
		}
		if err := s.stampBatch(ctx, tx, r); err != nil {
			return Row{}, "", err
		}
		row, err := scanRow(tx.QueryRowContext(ctx, `SELECT `+rowCols+` FROM outbox WHERE id=?`, r.ID))
		out = row
		return row, "outbox.sent", err
	})
	if err == nil {
		s.log.InfoContext(ctx, "outbox.sent", "row", r.ID, "kind", r.Kind, "purpose", r.Purpose)
		s.changed(ctx, out)
	}
	return out, err
}

func (s *Service) markRetry(ctx context.Context, r Row, attempts int, next time.Time, msg string) (Row, error) {
	var out Row
	err := s.commit(ctx, func(tx *sql.Tx) (Row, string, error) {
		if _, err := tx.ExecContext(ctx, `
UPDATE outbox SET status='pending', attempts=?, next_attempt_at=?, claimed_at=NULL,
  error_message=?, revision=revision+1
WHERE id=?`, attempts, fmtTS(next), truncate(msg), r.ID); err != nil {
			return Row{}, "", err
		}
		if err := s.stampBatch(ctx, tx, r); err != nil {
			return Row{}, "", err
		}
		row, err := scanRow(tx.QueryRowContext(ctx, `SELECT `+rowCols+` FROM outbox WHERE id=?`, r.ID))
		out = row
		return row, "outbox.queued", err
	})
	if err == nil {
		s.changed(ctx, out)
	}
	return out, err
}

func (s *Service) markFailed(ctx context.Context, r Row, attempts int, msg string) (Row, error) {
	var out Row
	err := s.commit(ctx, func(tx *sql.Tx) (Row, string, error) {
		if _, err := tx.ExecContext(ctx, `
UPDATE outbox SET status='failed', attempts=?, next_attempt_at=NULL, claimed_at=NULL,
  error_message=?, revision=revision+1
WHERE id=?`, attempts, truncate(msg), r.ID); err != nil {
			return Row{}, "", err
		}
		if err := s.stampBatch(ctx, tx, r); err != nil {
			return Row{}, "", err
		}
		row, err := scanRow(tx.QueryRowContext(ctx, `SELECT `+rowCols+` FROM outbox WHERE id=?`, r.ID))
		out = row
		return row, "outbox.failed", err
	})
	if err == nil {
		s.log.WarnContext(ctx, "outbox.failed", "row", r.ID, "kind", r.Kind, "purpose", r.Purpose, "error", msg)
		s.changed(ctx, out)
	}
	return out, err
}

// transition runs one guarded status update. A row in another status is
// ErrConflict; a missing row is ErrNotFound.
func (s *Service) transition(ctx context.Context, id, topic string, from []Status, update string) (Row, error) {
	var out Row
	err := s.commit(ctx, func(tx *sql.Tx) (Row, string, error) {
		res, err := tx.ExecContext(ctx, update, id)
		if err != nil {
			return Row{}, "", err
		}
		if n, _ := res.RowsAffected(); n == 0 {
			return Row{}, "", errNoChange
		}
		row, err := scanRow(tx.QueryRowContext(ctx, `SELECT `+rowCols+` FROM outbox WHERE id=?`, id))
		out = row
		return row, topic, err
	})
	if errors.Is(err, errNoChange) {
		if _, gerr := s.Get(ctx, id); gerr != nil {
			return Row{}, gerr
		}
		return Row{}, fmt.Errorf("%w (want %v)", ErrConflict, from)
	}
	if err == nil {
		s.changed(ctx, out)
	}
	return out, err
}

// changed tells the Kind's Watcher about one committed status change.
func (s *Service) changed(ctx context.Context, r Row) {
	if snd, _, ok := s.sender(r.Kind); ok {
		if w, ok := snd.(Watcher); ok {
			w.Changed(ctx, r)
		}
	}
}

// commit runs one row write and its bus frame in one transaction. write
// returns the row after the change and the topic of the frame. An empty
// topic means that the write appended the frames of several rows.
func (s *Service) commit(ctx context.Context, write func(tx *sql.Tx) (Row, string, error)) error {
	s.st.LockBus()
	defer s.st.UnlockBus()
	err := s.st.WithTx(ctx, func(tx *sql.Tx) error {
		r, topic, err := write(tx)
		if err != nil {
			return err
		}
		if topic == "" {
			return nil
		}
		_, err = store.AppendInTx(tx, frame(r, topic))
		return err
	})
	if err == nil {
		s.st.NotifyBus()
	}
	return err
}

// queuedTopic is the frame of a row that enters the queue: held for a row
// that waits for a person, queued for the others.
func (r Row) queuedTopic() string {
	if r.HoldReason != "" {
		return "outbox.held"
	}
	return "outbox.queued"
}

// frame is the thin bus frame of one row change.
func frame(r Row, topic string) store.BusEvent {
	attrs := map[string]string{
		"kind": string(r.Kind), "purpose": string(r.Purpose), "row_id": r.ID,
	}
	for k, v := range map[string]string{
		"workspace": r.WorkspaceID, "instance": r.Instance,
		"conversation_id": r.ConversationID, "inbox_id": r.InboxID,
	} {
		if v != "" {
			attrs[k] = v
		}
	}
	if r.RouteStep != nil {
		attrs["route_step"] = strconv.Itoa(*r.RouteStep)
	}
	if topic == "outbox.failed" && r.ErrorMessage != "" {
		attrs["error"] = r.ErrorMessage
	}
	if r.HoldReason != "" {
		attrs["hold_reason"] = r.HoldReason
	}
	if topic == "outbox.canceled" && r.ErrorMessage == ReasonExpired {
		attrs["reason"] = ReasonExpired
	}
	action := "updated"
	if (topic == "outbox.queued" || topic == "outbox.held") && r.Revision == 1 {
		action = "created"
	}
	return store.BusEvent{
		Topic: topic, Entity: "outbox", EntityID: r.ID, Action: action,
		Revision: r.Revision, Attrs: attrs,
	}
}

// releaseStale frees the claims older than staleClaim: a crash or a shutdown
// left them sending. Each freed row emits outbox.queued.
func (s *Service) releaseStale(ctx context.Context, now time.Time) error {
	rows, err := s.st.DB().QueryContext(ctx,
		`SELECT id FROM outbox WHERE status='sending' AND claimed_at < ?`, fmtTS(now.Add(-staleClaim)))
	if err != nil {
		return fmt.Errorf("outbox release stale: %w", err)
	}
	var ids []string
	for rows.Next() {
		var id string
		if err := rows.Scan(&id); err != nil {
			_ = rows.Close() // the scan error wins
			return fmt.Errorf("outbox release stale: %w", err)
		}
		ids = append(ids, id)
	}
	if err := rows.Close(); err != nil {
		return fmt.Errorf("outbox release stale: %w", err)
	}
	for _, id := range ids {
		_, err := s.transition(ctx, id, "outbox.queued", []Status{StatusSending}, `
UPDATE outbox SET status='pending', claimed_at=NULL, revision=revision+1 WHERE id=? AND status='sending'`)
		if err != nil && !errors.Is(err, ErrConflict) && !errors.Is(err, ErrNotFound) {
			return fmt.Errorf("outbox release stale: %w", err)
		}
	}
	return nil
}

// dueIDs lists the rows that can go out at now: pending, with no hold, and
// with no next attempt in the future. A row of a batch is due only as the
// head of its batch, so the rows of a batch go out one at a time, in order.
func (s *Service) dueIDs(ctx context.Context, now time.Time) ([]string, error) {
	rows, err := s.st.DB().QueryContext(ctx, `
SELECT id FROM outbox
WHERE status='pending' AND hold_reason='' AND (next_attempt_at IS NULL OR next_attempt_at <= ?)
  AND (batch_id IS NULL OR id = (SELECT MIN(b.id) FROM outbox b
    WHERE b.batch_id = outbox.batch_id AND b.status IN ('pending','sending')))
ORDER BY id LIMIT ?`, fmtTS(now), dueBatch)
	if err != nil {
		return nil, fmt.Errorf("outbox due: %w", err)
	}
	defer func() { _ = rows.Close() }()
	var ids []string
	for rows.Next() {
		var id string
		if err := rows.Scan(&id); err != nil {
			return nil, err
		}
		ids = append(ids, id)
	}
	return ids, rows.Err()
}

// batchDue reports if a row can go out at now. A row with no batch can. A
// row of a batch must be the head of its batch, and must wait for its gap
// after the last send of the batch and for the window of the batch. The
// wait sets next_attempt_at on the row, so the row shows the time.
func (s *Service) batchDue(ctx context.Context, id string, now time.Time) (bool, error) {
	var batch, created string
	var gap int64
	var window, last sql.NullString
	var head sql.NullBool
	err := s.st.DB().QueryRowContext(ctx, `
SELECT COALESCE(o.batch_id,''), o.gap_ms, o.created_at, x.window_json, x.last_at,
  (SELECT MIN(b.id) FROM outbox b WHERE b.batch_id = o.batch_id AND b.status IN ('pending','sending')) = o.id
FROM outbox o LEFT JOIN outbox_batches x ON x.id = o.batch_id WHERE o.id=?`, id).
		Scan(&batch, &gap, &created, &window, &last, &head)
	if errors.Is(err, sql.ErrNoRows) {
		return false, nil
	}
	if err != nil {
		return false, fmt.Errorf("outbox batch due: %w", err)
	}
	if batch == "" {
		return true, nil
	}
	if !head.Valid || !head.Bool {
		return false, nil
	}
	notBefore := store.ParseTS(created)
	if last.Valid {
		if after := store.ParseTS(last.String).Add(time.Duration(gap) * time.Millisecond); after.After(notBefore) {
			notBefore = after
		}
	}
	if w, ok := storedWindow(window.String); ok {
		notBefore = w.Next(notBefore)
	}
	if !now.Before(notBefore) {
		return true, nil
	}
	at := fmtTS(notBefore)
	err = s.commit(ctx, func(tx *sql.Tx) (Row, string, error) {
		res, err := tx.ExecContext(ctx, `UPDATE outbox SET next_attempt_at=?, revision=revision+1
WHERE id=? AND status='pending' AND COALESCE(next_attempt_at,'')<>?`, at, id, at)
		if err != nil {
			return Row{}, "", err
		}
		if n, _ := res.RowsAffected(); n == 0 {
			return Row{}, "", errNoChange
		}
		row, err := scanRow(tx.QueryRowContext(ctx, `SELECT `+rowCols+` FROM outbox WHERE id=?`, id))
		return row, "outbox.queued", err
	})
	if errors.Is(err, errNoChange) {
		return false, nil
	}
	return false, err
}

// stampBatch sets the time of the last send of the batch of the row. The
// next head waits for its gap from this time.
func (s *Service) stampBatch(ctx context.Context, tx *sql.Tx, r Row) error {
	if r.BatchID == "" {
		return nil
	}
	if _, err := tx.ExecContext(ctx, `UPDATE outbox_batches SET last_at=? WHERE id=?`, fmtTS(s.now()), r.BatchID); err != nil {
		return fmt.Errorf("outbox batch last_at: %w", err)
	}
	return nil
}

const rowCols = `id, kind, purpose, workspace_id, instance, room, thread, recipients, subject, COALESCE(body,''), COALESCE(parts,''), env_json,
COALESCE(conversation_id,''), COALESCE(run_id,''), COALESCE(inbox_id,''), COALESCE(email_row_id,''),
COALESCE(dedupe_key,''), route_step, COALESCE(route_json,''), status, hold_reason, attempts, max_attempts,
COALESCE(next_attempt_at,''), COALESCE(claimed_at,''), COALESCE(error_message,''), created_at,
COALESCE(sent_at,''), revision, agent, COALESCE(place_json,''), COALESCE(batch_id,''), gap_ms`

type scanner interface{ Scan(dest ...any) error }

func scanRow(sc scanner) (Row, error) {
	var r Row
	var kind, purpose, status, parts, env, route, next, claimed, created, sent, place string
	var step sql.NullInt64
	if err := sc.Scan(&r.ID, &kind, &purpose, &r.WorkspaceID, &r.Instance, &r.Room, &r.Thread,
		&r.Recipients, &r.Subject, &r.Body, &parts, &env, &r.ConversationID, &r.RunID, &r.InboxID, &r.EmailRowID,
		&r.DedupeKey, &step, &route, &status, &r.HoldReason, &r.Attempts, &r.MaxAttempts, &next, &claimed, &r.ErrorMessage,
		&created, &sent, &r.Revision, &r.Agent, &place, &r.BatchID, &r.GapMS); err != nil {
		return Row{}, err
	}
	if place != "" {
		var p Place
		if json.Unmarshal([]byte(place), &p) == nil { // a bad value degrades to none, as env_json
			r.Place = &p
		}
	}
	r.Kind, r.Purpose, r.Status = Kind(kind), Purpose(purpose), Status(status)
	if parts != "" {
		r.Parts = []byte(parts)
	}
	if env != "" && env != "{}" {
		// The column is always json.Marshal output; a bad value degrades to none.
		_ = json.Unmarshal([]byte(env), &r.Env)
	}
	if route != "" {
		_ = json.Unmarshal([]byte(route), &r.Route) // same as env_json
	}
	if step.Valid {
		v := int(step.Int64)
		r.RouteStep = &v
	}
	r.NextAttemptAt, r.ClaimedAt, r.SentAt = parseOpt(next), parseOpt(claimed), parseOpt(sent)
	r.CreatedAt = store.ParseTS(created)
	return r, nil
}

func parseOpt(s string) *time.Time {
	if s == "" {
		return nil
	}
	t := store.ParseTS(s)
	return &t
}

// fmtTS writes a fixed-width UTC time, so text comparison orders it.
func fmtTS(t time.Time) string { return t.UTC().Format("2006-01-02T15:04:05.000Z07:00") }

func nonNilEnv(m map[string]string) map[string]string {
	if m == nil {
		return map[string]string{}
	}
	return m
}

func truncate(msg string) string {
	if len(msg) > errorMessageMx {
		return strings.ToValidUTF8(msg[:errorMessageMx], "")
	}
	return msg
}

func repeatPlaceholders(n int) string {
	out := make([]byte, 0, 2*n)
	for range n {
		out = append(out, ",?"...)
	}
	return string(out)
}

func (s *Service) sender(k Kind) (Sender, Policy, bool) {
	s.mu.RLock()
	defer s.mu.RUnlock()
	snd, ok := s.senders[k]
	return snd, s.policies[k], ok
}
