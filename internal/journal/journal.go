// Package journal records what happened for an agent family: the messages
// of its conversations, the ends of its runs, its state writes, its artifact
// saves, and its notes. The daemon writes each row with no model. Each row
// keeps the audience of its room, and each read applies the audience rule.
// It imports only store and audience.
package journal

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"log/slog"
	"slices"
	"strings"
	"time"
	"unicode/utf8"

	"github.com/trebi-ai/trebi/internal/audience"
	"github.com/trebi-ai/trebi/internal/store"
)

// Kind is the kind of a journal row.
type Kind string

// The row kinds. The daemon writes message, run, state, and artifact rows.
// A caller writes the note kinds.
const (
	KindMessage  Kind = "message"
	KindRun      Kind = "run"
	KindState    Kind = "state"
	KindArtifact Kind = "artifact"

	KindAsked   Kind = "asked"
	KindDecided Kind = "decided"
	KindBooked  Kind = "booked"
	KindDone    Kind = "done"
	KindNote    Kind = "note"
)

// The directions of a message row.
const (
	DirIn  = "in"
	DirOut = "out"
)

// Record is the audience id of a household record: a state or an artifact
// row. Each reader of the family reads it.
const Record = ""

const (
	maxTextRunes = 4000
	// outWindow is the time in which a second record of one own message
	// joins the first.
	outWindow = 15 * time.Minute
	// Retention of the rows that the daemon writes for each run.
	keepRuns = 90 * 24 * time.Hour
	// retiredGrace is the time after which the notes of a retired owner go.
	// It is the grace of state.RetiredGrace.
	retiredGrace = 30 * 24 * time.Hour
	// timeFormat has a fixed width, so the text order is the time order.
	timeFormat = "2006-01-02T15:04:05.000000000Z"
)

var (
	// ErrInvalid reports a row with no workspace, family, or text, or an
	// unknown kind.
	ErrInvalid = errors.New("journal entry invalid")
	// ErrNotFound reports an owner or a row that does not exist.
	ErrNotFound = errors.New("journal not found")
)

// IsNote reports a kind that a caller writes.
func (k Kind) IsNote() bool {
	switch k {
	case KindAsked, KindDecided, KindBooked, KindDone, KindNote:
		return true
	}
	return false
}

// ParseKind returns the kind of s.
func ParseKind(s string) (Kind, error) {
	k := Kind(strings.TrimSpace(s))
	if !slices.Contains(kinds(), k) {
		return "", fmt.Errorf("%w: kind %q", ErrInvalid, s)
	}
	return k, nil
}

// noteKindsSQL is the SQL list of the note kinds.
const noteKindsSQL = `('asked','decided','booked','done','note')`

// Entry is one journal row.
type Entry struct {
	ID          string `json:"id"`
	WorkspaceID string `json:"workspace_id"`
	FamilyID    string `json:"family_id"`
	OwnerID     string `json:"owner_id"`
	// Owner is the index name of the owner, or assistant. A read fills it.
	Owner          string         `json:"owner,omitempty"`
	Kind           Kind           `json:"kind"`
	Dir            string         `json:"dir,omitempty"`
	RunID          string         `json:"run_id,omitempty"`
	ConversationID string         `json:"conversation_id,omitempty"`
	Place          audience.Place `json:"place"`
	// Person is the raw sender key: <connection id>:<sender id>, or admins
	// for a UI row.
	Person     string `json:"person,omitempty"`
	AudienceID string `json:"-"`
	// Ref is the message id, <artifact id>@<n>, the state collection, the
	// ref of a note, or legacy:<entry id>.
	Ref  string    `json:"ref,omitempty"`
	Text string    `json:"text"`
	At   time.Time `json:"at"`
}

// ConversationRef is the conversation of a channel place.
type ConversationRef struct {
	ID, WorkspaceID, OperatorID string
}

// Forget selects the rows that ForgetTx deletes. Each set field must match.
type Forget struct {
	ConversationID string
	Kind           Kind
	RefPrefix      string
}

// ReadScope is the read rule of one reader. A zero scope is a person, who
// reads with no filter. A run reads the rows of its family: a record, a row
// whose audience it may read, or a legacy note of its own job (SelfOwner).
type ReadScope struct {
	Family    []string
	Visible   *audience.Visibility
	SelfOwner string
}

// Where returns the SQL condition of the scope over the journal columns
// with the prefix p (for example "j.").
func (r ReadScope) Where(p string) (string, []any) {
	var conds []string
	var args []any
	if len(r.Family) > 0 {
		conds = append(conds, p+"family_id IN ("+strings.TrimSuffix(strings.Repeat("?,", len(r.Family)), ",")+")")
		for _, f := range r.Family {
			args = append(args, f)
		}
	}
	if r.Visible != nil && !r.Visible.All() {
		vis, vargs := r.Visible.Where(p + "audience_id")
		cond := "(" + p + "audience_id = '' OR " + vis
		args = append(args, vargs...)
		if r.SelfOwner != "" {
			cond += " OR (" + p + "audience_id = ? AND " + p + "kind IN " + noteKindsSQL + " AND " + p + "owner_id = ?)"
			args = append(args, audience.Legacy, r.SelfOwner)
		}
		conds = append(conds, cond+")")
	}
	if len(conds) == 0 {
		return "1=1", nil
	}
	return strings.Join(conds, " AND "), args
}

// querier is a *sql.DB or a *sql.Tx.
type querier interface {
	QueryRowContext(ctx context.Context, query string, args ...any) *sql.Row
	QueryContext(ctx context.Context, query string, args ...any) (*sql.Rows, error)
}

// Service writes and reads the journal.
type Service struct {
	st      *store.Store
	records recordSource // nil: recall finds no live state rows
	now     func() time.Time
	log     *slog.Logger
}

// New builds the journal service.
func New(st *store.Store) *Service {
	return &Service{st: st, now: time.Now, log: slog.Default().With("source", "journal")}
}

func kinds() []Kind {
	return []Kind{KindMessage, KindRun, KindState, KindArtifact, KindAsked, KindDecided, KindBooked, KindDone, KindNote}
}

// Append is AppendTx in its own transaction.
func (s *Service) Append(ctx context.Context, e Entry) (string, error) {
	var id string
	err := s.st.WithTx(ctx, func(tx *sql.Tx) error {
		var err error
		id, err = s.AppendTx(ctx, tx, e)
		return err
	})
	return id, err
}

// AppendTx inserts the row and its journal_fts entry in the transaction of
// the caller. An empty ID gets a new one. It fills the owner from the run, and the family and the
// workspace from the owner, when they are empty.
func (s *Service) AppendTx(ctx context.Context, tx *sql.Tx, e Entry) (string, error) {
	e, err := s.fill(ctx, tx, e)
	if err != nil {
		return "", err
	}
	if e.ID == "" {
		e.ID = newID()
	}
	res, err := tx.ExecContext(ctx, `INSERT INTO journal (id, workspace_id, family_id, owner_id, kind, dir, run_id, conversation_id,
		instance, room, person, audience_id, ref, text, at) VALUES (?,?,?,?,?,?,?,?,?,?,?,?,?,?,?)`,
		e.ID, e.WorkspaceID, e.FamilyID, e.OwnerID, string(e.Kind), e.Dir, e.RunID, e.ConversationID,
		e.Place.Instance, e.Place.Room, e.Person, e.AudienceID, e.Ref, e.Text, e.At.UTC().Format(timeFormat))
	if err != nil {
		return "", fmt.Errorf("journal append: %w", err)
	}
	seq, err := res.LastInsertId()
	if err != nil {
		return "", fmt.Errorf("journal append: %w", err)
	}
	if _, err := tx.ExecContext(ctx, `INSERT INTO journal_fts (rowid, text) VALUES (?, ?)`, seq, e.Text); err != nil {
		return "", fmt.Errorf("journal index: %w", err)
	}
	return e.ID, nil
}

// FamilyOf returns the family id of an owner and the ids of all its owners:
// the agent and the jobs that it owns that are not retired. A job that no
// agent owns is its own family, and a workspace id (the assistant) returns
// itself.
func (s *Service) FamilyOf(ctx context.Context, ownerID string) (string, []string, error) {
	family, _, err := s.family(ctx, s.st.DB(), ownerID)
	if err != nil {
		return "", nil, err
	}
	owners := []string{family}
	if strings.HasPrefix(family, "ws_") {
		return family, owners, nil
	}
	rows, err := s.st.DB().QueryContext(ctx, `SELECT id FROM job_index WHERE owner_id = ? AND retired_at IS NULL ORDER BY id`, family)
	if err != nil {
		return "", nil, fmt.Errorf("family of %s: %w", ownerID, err)
	}
	defer rows.Close()
	for rows.Next() {
		var id string
		if err := rows.Scan(&id); err != nil {
			return "", nil, err
		}
		owners = append(owners, id)
	}
	return family, owners, rows.Err()
}

// AppendOutTx records one own message once. The echo of a send on a
// channel and the send itself give one row: a row of the same place with
// dir out, at most 15 minutes apart, whose text holds the other text, gets
// its empty run, owner, and conversation filled. A UI place has no echo, so
// it never joins.
func (s *Service) AppendOutTx(ctx context.Context, tx *sql.Tx, e Entry) (string, error) {
	e.Kind, e.Dir = KindMessage, DirOut
	if e.At.IsZero() {
		e.At = s.now()
	}
	text := strings.TrimSpace(e.Text)
	if text != "" && e.Place.Room != "" && e.Place.Instance != audience.InstanceUI {
		var id string
		err := tx.QueryRowContext(ctx, `SELECT id FROM journal WHERE kind = 'message' AND dir = 'out' AND instance = ? AND room = ?
			AND at >= ? AND at <= ? AND (instr(text, ?) > 0 OR instr(?, text) > 0) ORDER BY seq DESC LIMIT 1`,
			e.Place.Instance, e.Place.Room, e.At.Add(-outWindow).UTC().Format(timeFormat), e.At.Add(outWindow).UTC().Format(timeFormat),
			text, text).Scan(&id)
		switch {
		case err == nil:
			_, err = tx.ExecContext(ctx, `UPDATE journal SET run_id = CASE WHEN run_id = '' THEN ? ELSE run_id END,
				owner_id = CASE WHEN owner_id = '' THEN ? ELSE owner_id END,
				conversation_id = CASE WHEN conversation_id = '' THEN ? ELSE conversation_id END WHERE id = ?`,
				e.RunID, e.OwnerID, e.ConversationID, id)
			if err != nil {
				return "", fmt.Errorf("journal join out: %w", err)
			}
			return id, nil
		case !errors.Is(err, sql.ErrNoRows):
			return "", fmt.Errorf("journal find out: %w", err)
		}
	}
	return s.AppendTx(ctx, tx, e)
}

// ReplaceTx deletes the row with the same kind and ref, then appends e.
// Only artifact rows use it: a save in the open session replaces the row of
// its version.
func (s *Service) ReplaceTx(ctx context.Context, tx *sql.Tx, e Entry) (string, error) {
	if e.Ref == "" {
		return "", fmt.Errorf("%w: a replace needs a ref", ErrInvalid)
	}
	if _, err := s.deleteWhere(ctx, tx, `kind = ? AND ref = ?`, string(e.Kind), e.Ref); err != nil {
		return "", err
	}
	return s.AppendTx(ctx, tx, e)
}

// ForgetTx deletes the rows that f selects and their FTS entries.
func (s *Service) ForgetTx(ctx context.Context, tx *sql.Tx, f Forget) (int, error) {
	var conds []string
	var args []any
	if f.ConversationID != "" {
		conds, args = append(conds, `conversation_id = ?`), append(args, f.ConversationID)
	}
	if f.Kind != "" {
		conds, args = append(conds, `kind = ?`), append(args, string(f.Kind))
	}
	if f.RefPrefix != "" {
		conds, args = append(conds, `substr(ref, 1, ?) = ?`), append(args, len(f.RefPrefix), f.RefPrefix)
	}
	if len(conds) == 0 {
		return 0, fmt.Errorf("%w: a forget needs a condition", ErrInvalid)
	}
	return s.deleteWhere(ctx, tx, strings.Join(conds, " AND "), args...)
}

// PlaceConversation returns the conversation of a channel place. An empty
// workspaceID finds the newest pointer of any workspace. A pointer of the
// thread wins over a pointer of the whole room. tx may be nil.
func (s *Service) PlaceConversation(ctx context.Context, tx *sql.Tx, workspaceID, instance, room, thread string) (ConversationRef, bool, error) {
	var q querier = s.st.DB()
	if tx != nil {
		q = tx
	}
	if instance == "" || room == "" {
		return ConversationRef{}, false, nil
	}
	var c ConversationRef
	err := q.QueryRowContext(ctx, `SELECT c.id, c.workspace_id, c.operator_id FROM channel_pointers p
		JOIN conversations c ON c.id = p.conversation_id
		WHERE p.instance = ? AND p.room = ? AND (p.thread = ? OR p.thread = '') AND (? = '' OR p.workspace_id = ?)
		ORDER BY CASE WHEN p.thread = ? THEN 0 ELSE 1 END, p.updated_at DESC LIMIT 1`,
		instance, room, thread, workspaceID, workspaceID, thread).Scan(&c.ID, &c.WorkspaceID, &c.OperatorID)
	if errors.Is(err, sql.ErrNoRows) {
		return ConversationRef{}, false, nil
	}
	if err != nil {
		return ConversationRef{}, false, fmt.Errorf("place conversation: %w", err)
	}
	return c, true, nil
}

// RunEndTx writes one run row for the end of the current turn of a run,
// from the rows in the transaction.
func (s *Service) RunEndTx(ctx context.Context, tx *sql.Tx, runID, status, end string) error {
	var wsID, jobID, name, convID, audienceID, viewerID, trigger string
	var turn int
	var durMS sql.NullInt64
	err := tx.QueryRowContext(ctx, `SELECT r.workspace_id, r.job_id, COALESCE(j.name, r.job_id), COALESCE(r.conversation_id, ''),
			r.audience_id, r.viewer_id, COALESCE(NULLIF(t.trigger_event_id, ''), r.trigger_event_id, ''), r.turn_count, t.duration_ms
		FROM runs r LEFT JOIN job_index j ON j.id = r.job_id LEFT JOIN run_turns t ON t.run_id = r.id AND t.n = r.turn_count
		WHERE r.id = ?`, runID).Scan(&wsID, &jobID, &name, &convID, &audienceID, &viewerID, &trigger, &turn, &durMS)
	if errors.Is(err, sql.ErrNoRows) {
		return fmt.Errorf("%w: run %s", ErrNotFound, runID)
	}
	if err != nil {
		return fmt.Errorf("journal run end %s: %w", runID, err)
	}
	var b strings.Builder
	fmt.Fprintf(&b, "%s %s", name, status)
	if end != "" {
		fmt.Fprintf(&b, " (%s)", end)
	}
	fmt.Fprintf(&b, " after %s", (time.Duration(durMS.Int64) * time.Millisecond).Round(time.Second))
	if err := runFacts(ctx, tx, runID, trigger, &b); err != nil {
		return err
	}
	e := Entry{
		WorkspaceID: wsID, OwnerID: jobID, Kind: KindRun, RunID: runID, ConversationID: convID,
		AudienceID: audienceID, Ref: fmt.Sprintf("%s#%d", runID, turn), Text: b.String(),
	}
	if viewerID != "" {
		err := tx.QueryRowContext(ctx, `SELECT instance, room FROM audiences WHERE id = ?`, viewerID).Scan(&e.Place.Instance, &e.Place.Room)
		if err != nil && !errors.Is(err, sql.ErrNoRows) {
			return fmt.Errorf("journal run viewer: %w", err)
		}
	}
	_, err = s.AppendTx(ctx, tx, e)
	return err
}

// runFacts adds the state counts, the sends, the saves, the notes, and the
// trigger of a run to b.
func runFacts(ctx context.Context, tx *sql.Tx, runID, trigger string, b *strings.Builder) error { //nolint:gocyclo // one read per fact
	rows, err := tx.QueryContext(ctx, `SELECT collection, SUM(inserted), SUM(updated), SUM(deleted) FROM state_run_stats
		WHERE run_id = ? GROUP BY collection ORDER BY collection`, runID)
	if err != nil {
		return fmt.Errorf("journal run state: %w", err)
	}
	for rows.Next() {
		var coll string
		var ins, upd, del int
		if err := rows.Scan(&coll, &ins, &upd, &del); err != nil {
			_ = rows.Close() // the scan error wins
			return err
		}
		if ins+upd+del > 0 {
			fmt.Fprintf(b, "; state %s +%d ~%d -%d", coll, ins, upd, del)
		}
	}
	if err := closeRows(rows); err != nil {
		return err
	}
	var sent, notes int
	if err := tx.QueryRowContext(ctx, `SELECT COUNT(*) FROM outbox WHERE run_id = ? AND purpose = 'send'`, runID).Scan(&sent); err != nil {
		return fmt.Errorf("journal run sends: %w", err)
	}
	if sent > 0 {
		fmt.Fprintf(b, "; sent %d messages", sent)
	}
	rows, err = tx.QueryContext(ctx, `SELECT a.name, v.n FROM artifact_versions v JOIN artifacts a ON a.id = v.artifact_id
		WHERE v.run_id = ? ORDER BY v.created_at, a.name, v.n`, runID)
	if err != nil {
		return fmt.Errorf("journal run saves: %w", err)
	}
	for rows.Next() {
		var name string
		var n int
		if err := rows.Scan(&name, &n); err != nil {
			_ = rows.Close() // the scan error wins
			return err
		}
		fmt.Fprintf(b, "; saved %s v%d", name, n)
	}
	if err := closeRows(rows); err != nil {
		return err
	}
	if err := tx.QueryRowContext(ctx, `SELECT COUNT(*) FROM journal WHERE run_id = ? AND kind IN `+noteKindsSQL, runID).Scan(&notes); err != nil {
		return fmt.Errorf("journal run notes: %w", err)
	}
	if notes > 0 {
		fmt.Fprintf(b, "; %d notes", notes)
	}
	if trigger != "" {
		var summary sql.NullString
		err := tx.QueryRowContext(ctx, `SELECT summary FROM events WHERE id = ?`, trigger).Scan(&summary)
		if err != nil && !errors.Is(err, sql.ErrNoRows) {
			return fmt.Errorf("journal run trigger: %w", err)
		}
		if t := strings.Join(strings.Fields(summary.String), " "); t != "" {
			if utf8.RuneCountInString(t) > 120 {
				t = string([]rune(t)[:120])
			}
			fmt.Fprintf(b, "; trigger: %s", t)
		}
	}
	return nil
}

// Prune deletes the run and state rows older than 90 days, the notes of
// owners retired for more than 30 days, and the message rows whose
// conversation no longer exists. Artifact rows go with their artifact.
func (s *Service) Prune(ctx context.Context, now time.Time) (int, error) {
	n := 0
	err := s.st.WithTx(ctx, func(tx *sql.Tx) error {
		for _, step := range []struct {
			where string
			args  []any
		}{
			{`kind IN ('run','state') AND at < ?`, []any{now.Add(-keepRuns).UTC().Format(timeFormat)}},
			{`kind IN ` + noteKindsSQL + ` AND owner_id IN (SELECT id FROM job_index WHERE retired_at IS NOT NULL AND retired_at < ?)`,
				[]any{now.Add(-retiredGrace).UTC().Format(time.RFC3339)}},
			{`kind = 'message' AND conversation_id <> '' AND NOT EXISTS (SELECT 1 FROM conversations c WHERE c.id = journal.conversation_id)`, nil},
		} {
			d, err := s.deleteWhere(ctx, tx, step.where, step.args...)
			if err != nil {
				return err
			}
			n += d
		}
		return nil
	})
	if err != nil {
		return 0, fmt.Errorf("journal prune: %w", err)
	}
	return n, nil
}

// closeRows closes rows and returns the first error of the scan or the close.
func closeRows(rows *sql.Rows) error {
	err := rows.Err()
	if cerr := rows.Close(); err == nil {
		err = cerr
	}
	return err
}

// family returns the family id and the workspace of an owner.
func (s *Service) family(ctx context.Context, q querier, ownerID string) (family, workspaceID string, err error) {
	if strings.HasPrefix(ownerID, "ws_") {
		return ownerID, ownerID, nil
	}
	var owner string
	err = q.QueryRowContext(ctx, `SELECT workspace_id, owner_id FROM job_index WHERE id = ?`, ownerID).Scan(&workspaceID, &owner)
	if errors.Is(err, sql.ErrNoRows) {
		return "", "", fmt.Errorf("%w: owner %s", ErrNotFound, ownerID)
	}
	if err != nil {
		return "", "", fmt.Errorf("family of %s: %w", ownerID, err)
	}
	if owner == "" {
		return ownerID, workspaceID, nil
	}
	return owner, workspaceID, nil
}

// deleteWhere deletes the rows that match where and their FTS entries. The
// rows never change their text, so the delete has the indexed values.
func (s *Service) deleteWhere(ctx context.Context, tx *sql.Tx, where string, args ...any) (int, error) {
	rows, err := tx.QueryContext(ctx, `SELECT seq, text FROM journal WHERE `+where, args...)
	if err != nil {
		return 0, fmt.Errorf("journal delete: %w", err)
	}
	type gone struct {
		seq  int64
		text string
	}
	var del []gone
	for rows.Next() {
		var g gone
		if err := rows.Scan(&g.seq, &g.text); err != nil {
			_ = rows.Close() // the scan error wins
			return 0, fmt.Errorf("journal delete: %w", err)
		}
		del = append(del, g)
	}
	if err := closeRows(rows); err != nil {
		return 0, fmt.Errorf("journal delete: %w", err)
	}
	for _, g := range del {
		if _, err := tx.ExecContext(ctx, `INSERT INTO journal_fts (journal_fts, rowid, text) VALUES ('delete', ?, ?)`, g.seq, g.text); err != nil {
			return 0, fmt.Errorf("journal unindex: %w", err)
		}
		if _, err := tx.ExecContext(ctx, `DELETE FROM journal WHERE seq = ?`, g.seq); err != nil {
			return 0, fmt.Errorf("journal delete: %w", err)
		}
	}
	return len(del), nil
}

// fill completes and checks a row before the insert.
func (s *Service) fill(ctx context.Context, tx *sql.Tx, e Entry) (Entry, error) {
	if !slices.Contains(kinds(), e.Kind) {
		return e, fmt.Errorf("%w: kind %q", ErrInvalid, e.Kind)
	}
	e.Text = strings.TrimSpace(e.Text)
	if e.Text == "" {
		return e, fmt.Errorf("%w: no text", ErrInvalid)
	}
	if utf8.RuneCountInString(e.Text) > maxTextRunes {
		e.Text = string([]rune(e.Text)[:maxTextRunes])
	}
	if e.At.IsZero() {
		e.At = s.now()
	}
	if err := s.fillFamily(ctx, tx, &e); err != nil {
		return e, err
	}
	if e.Kind == KindMessage && e.AudienceID == Record {
		// A message is never a household record. It takes the current
		// audience of its room, else legacy, which no run reads.
		id, err := roomAudience(ctx, tx, e.Place)
		if err != nil {
			return e, err
		}
		e.AudienceID = id
	}
	return e, nil
}

// fillFamily sets the owner of a run row from its run, and the family and
// the workspace from the owner.
func (s *Service) fillFamily(ctx context.Context, tx *sql.Tx, e *Entry) error {
	if e.OwnerID == "" && e.RunID != "" {
		err := tx.QueryRowContext(ctx, `SELECT job_id, workspace_id FROM runs WHERE id = ?`, e.RunID).Scan(&e.OwnerID, &e.WorkspaceID)
		if err != nil && !errors.Is(err, sql.ErrNoRows) {
			return fmt.Errorf("journal run %s: %w", e.RunID, err)
		}
	}
	if e.FamilyID == "" && e.OwnerID != "" {
		family, ws, err := s.family(ctx, tx, e.OwnerID)
		switch {
		case errors.Is(err, ErrNotFound):
			// An owner with no index row is its own family.
			family = e.OwnerID
		case err != nil:
			return err
		}
		e.FamilyID = family
		if e.WorkspaceID == "" {
			e.WorkspaceID = ws
		}
	}
	if e.WorkspaceID == "" || e.FamilyID == "" {
		return fmt.Errorf("%w: a row needs a workspace and a family", ErrInvalid)
	}
	return nil
}

// roomAudience returns the current audience of a room, else legacy.
func roomAudience(ctx context.Context, tx *sql.Tx, p audience.Place) (string, error) {
	if p.Room == "" {
		return audience.Legacy, nil
	}
	var id string
	err := tx.QueryRowContext(ctx, `SELECT id FROM audiences WHERE instance = ? AND room = ? ORDER BY created_at DESC, id DESC LIMIT 1`,
		p.Instance, p.Room).Scan(&id)
	switch {
	case err == nil:
		return id, nil
	case errors.Is(err, sql.ErrNoRows):
		return audience.Legacy, nil
	}
	return "", fmt.Errorf("journal audience: %w", err)
}
