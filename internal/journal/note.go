package journal

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"strings"
	"time"
	"unicode/utf8"

	"github.com/oklog/ulid/v2"
	"github.com/trebi-ai/trebi/internal/audience"
	"github.com/trebi-ai/trebi/internal/store"
)

const (
	maxNoteRunes = 2000
	maxRefRunes  = 200
	// legacyPrefix starts the ref of a note that the import made from an
	// entry of the old MEMORY.md Log.
	legacyPrefix = "legacy:"
	defaultLimit = 50
	maxLimit     = 200
	entryCols    = `id, workspace_id, family_id, owner_id, COALESCE((SELECT o.name FROM job_index o WHERE o.id = journal.owner_id), ''),
		kind, dir, run_id, conversation_id, instance, room, person, audience_id, ref, text, at`
)

// NoteKinds are the kinds that a caller writes, in a fixed order.
func NoteKinds() []Kind { return []Kind{KindAsked, KindDecided, KindBooked, KindDone, KindNote} }

// NoteInput is one note that a run, the assistant, or a person writes.
type NoteInput struct {
	WorkspaceID, OwnerID, RunID, ConversationID string
	Place                                       audience.Place
	AudienceID                                  string
	Kind                                        Kind
	Text, Ref                                   string
	At                                          time.Time
}

// Note checks and appends one note with note.created in one transaction.
func (s *Service) Note(ctx context.Context, in NoteInput) (Entry, error) {
	if !in.Kind.IsNote() {
		return Entry{}, fmt.Errorf("%w: kind %q is not a note kind (asked, decided, booked, done, note)", ErrInvalid, in.Kind)
	}
	text := strings.TrimSpace(in.Text)
	if n := utf8.RuneCountInString(text); n == 0 || n > maxNoteRunes {
		return Entry{}, fmt.Errorf("%w: a note takes 1 to %d characters, got %d", ErrInvalid, maxNoteRunes, n)
	}
	ref := strings.TrimSpace(in.Ref)
	if utf8.RuneCountInString(ref) > maxRefRunes {
		return Entry{}, fmt.Errorf("%w: a ref takes at most %d characters", ErrInvalid, maxRefRunes)
	}
	e := Entry{
		ID: newID(), WorkspaceID: in.WorkspaceID, OwnerID: in.OwnerID, Kind: in.Kind, RunID: in.RunID,
		ConversationID: in.ConversationID, Place: in.Place, AudienceID: in.AudienceID, Ref: ref, Text: text, At: in.At,
	}
	_, err := s.st.AppendEntity(ctx, func(tx *sql.Tx) error {
		_, err := s.AppendTx(ctx, tx, e)
		return err
	}, store.BusEvent{Topic: "note.created", Entity: "note", EntityID: e.ID, Action: "created"})
	if err != nil {
		return Entry{}, err
	}
	return s.get(ctx, s.st.DB(), e.ID)
}

// DeleteNote deletes one note that the scope reads, with note.deleted. An
// empty workspaceID matches any workspace.
func (s *Service) DeleteNote(ctx context.Context, workspaceID, id string, scope ReadScope) error {
	where, args := scope.Where("")
	where = `id = ? AND (? = '' OR workspace_id = ?) AND kind IN ` + noteKindsSQL + ` AND ` + where
	args = append([]any{id, workspaceID, workspaceID}, args...)
	_, err := s.st.AppendEntity(ctx, func(tx *sql.Tx) error {
		n, err := s.deleteWhere(ctx, tx, where, args...)
		if err == nil && n == 0 {
			err = fmt.Errorf("%w: note %s", ErrNotFound, id)
		}
		return err
	}, store.BusEvent{Topic: "note.deleted", Entity: "note", EntityID: id, Action: "deleted"})
	return err
}

// ListFilter selects the rows of List. Each set field must match.
type ListFilter struct {
	WorkspaceID string
	Scope       ReadScope
	// OwnerID keeps the rows of one owner id.
	OwnerID string
	// Owner keeps the rows of one job or agent by its index name, or of the
	// workspace assistant ("assistant"). It needs WorkspaceID.
	Owner          string
	ConversationID string
	// Room is <connection id>/<room id> or a room id. The caller resolves a
	// connection slug.
	Room   string
	Kinds  []Kind
	Since  time.Time
	Limit  int
	Cursor string
}

// where is the SQL condition of f and its arguments.
func (s *Service) where(ctx context.Context, f ListFilter) (string, []any, error) {
	where, args := f.Scope.Where("")
	conds := []string{where}
	add := func(cond string, a ...any) {
		conds = append(conds, cond)
		args = append(args, a...)
	}
	if f.WorkspaceID != "" {
		add(`workspace_id = ?`, f.WorkspaceID)
	}
	if f.OwnerID != "" {
		add(`owner_id = ?`, f.OwnerID)
	}
	if f.Owner != "" {
		id, err := s.ownerID(ctx, f.WorkspaceID, f.Owner)
		if err != nil {
			return "", nil, err
		}
		add(`owner_id = ?`, id)
	}
	if f.ConversationID != "" {
		add(`conversation_id = ?`, f.ConversationID)
	}
	if f.Room != "" {
		if inst, room, ok := strings.Cut(f.Room, "/"); ok {
			add(`instance = ? AND room = ?`, inst, room)
		} else {
			add(`room = ?`, f.Room)
		}
	}
	if len(f.Kinds) > 0 {
		marks := strings.TrimSuffix(strings.Repeat("?,", len(f.Kinds)), ",")
		conds = append(conds, `kind IN (`+marks+`)`)
		for _, k := range f.Kinds {
			args = append(args, string(k))
		}
	}
	if !f.Since.IsZero() {
		add(`at >= ?`, f.Since.UTC().Format(timeFormat))
	}
	if f.Cursor != "" {
		var seq int64
		err := s.st.DB().QueryRowContext(ctx, `SELECT seq FROM journal WHERE id = ?`, f.Cursor).Scan(&seq)
		if errors.Is(err, sql.ErrNoRows) {
			return "", nil, fmt.Errorf("%w: cursor %q", ErrInvalid, f.Cursor)
		}
		if err != nil {
			return "", nil, fmt.Errorf("journal cursor: %w", err)
		}
		add(`seq < ?`, seq)
	}
	return strings.Join(conds, " AND "), args, nil
}

// List returns the rows of f, newest first, and the cursor of the next page
// ("" on the last page). The cursor is the id of the last row of the page.
func (s *Service) List(ctx context.Context, f ListFilter) ([]Entry, string, error) {
	where, args, err := s.where(ctx, f)
	if err != nil {
		return nil, "", err
	}
	limit := f.Limit
	if limit <= 0 {
		limit = defaultLimit
	}
	limit = min(limit, maxLimit)
	args = append(args, limit+1)
	rows, err := s.st.DB().QueryContext(ctx, `SELECT `+entryCols+` FROM journal WHERE `+where+
		` ORDER BY seq DESC LIMIT ?`, args...)
	if err != nil {
		return nil, "", fmt.Errorf("journal list: %w", err)
	}
	out := []Entry{}
	for rows.Next() {
		e, err := scanEntry(rows)
		if err != nil {
			_ = rows.Close() // the scan error wins
			return nil, "", err
		}
		out = append(out, e)
	}
	if err := closeRows(rows); err != nil {
		return nil, "", fmt.Errorf("journal list: %w", err)
	}
	next := ""
	if len(out) > limit {
		out = out[:limit]
		next = out[limit-1].ID
	}
	return out, next, nil
}

// Recent returns the newest n notes of one owner that the scope reads.
func (s *Service) Recent(ctx context.Context, ownerID string, scope ReadScope, n int) ([]Entry, error) {
	out, _, err := s.List(ctx, ListFilter{Scope: scope, OwnerID: ownerID, Kinds: NoteKinds(), Limit: n})
	return out, err
}

// HasNote reports a note of the run written at or after since.
func (s *Service) HasNote(ctx context.Context, runID string, since time.Time) (bool, error) {
	var ok bool
	err := s.st.DB().QueryRowContext(ctx, `SELECT EXISTS(SELECT 1 FROM journal WHERE run_id = ? AND kind IN `+noteKindsSQL+` AND at >= ?)`,
		runID, since.UTC().Format(timeFormat)).Scan(&ok)
	if err != nil {
		return false, fmt.Errorf("journal note of %s: %w", runID, err)
	}
	return ok, nil
}

// RunActed reports a run that sent a message, changed a state record, or
// saved an artifact version: an out message row, a state row, or an artifact
// row of the run. A held send or a send that waits for a retry has no row.
func (s *Service) RunActed(ctx context.Context, runID string) (bool, error) {
	var ok bool
	err := s.st.DB().QueryRowContext(ctx, `SELECT EXISTS(SELECT 1 FROM journal WHERE run_id = ?
		AND ((kind = 'message' AND dir = 'out') OR kind IN ('state', 'artifact')))`, runID).Scan(&ok)
	if err != nil {
		return false, fmt.Errorf("journal acts of %s: %w", runID, err)
	}
	return ok, nil
}

// LegacyEntry is one entry of the old MEMORY.md Log.
type LegacyEntry struct {
	ID, At, Text string
}

// ImportLegacy appends one note row for each entry, with the ref
// legacy:<entry id>. It skips an entry whose ref the owner has, so a second
// import adds nothing. The stamp YYYY-MM-DD[ HH:MM] is read as UTC. It
// returns the count of new rows.
func (s *Service) ImportLegacy(ctx context.Context, ownerID, workspaceID, audienceID string, entries []LegacyEntry) (int, error) {
	n := 0
	err := s.st.WithTx(ctx, func(tx *sql.Tx) error {
		for _, le := range entries {
			if strings.TrimSpace(le.Text) == "" {
				continue
			}
			ref := legacyPrefix + le.ID
			var dup bool
			if err := tx.QueryRowContext(ctx, `SELECT EXISTS(SELECT 1 FROM journal WHERE owner_id = ? AND kind = 'note' AND ref = ?)`,
				ownerID, ref).Scan(&dup); err != nil {
				return fmt.Errorf("journal legacy ref: %w", err)
			}
			if dup {
				continue
			}
			e := Entry{WorkspaceID: workspaceID, OwnerID: ownerID, Kind: KindNote, AudienceID: audienceID, Ref: ref, Text: le.Text, At: s.legacyTime(le.At)}
			if _, err := s.AppendTx(ctx, tx, e); err != nil {
				return err
			}
			n++
		}
		return nil
	})
	if err != nil {
		return 0, fmt.Errorf("journal import of %s: %w", ownerID, err)
	}
	return n, nil
}

// legacyTime reads a Log stamp as UTC. A stamp that does not parse takes
// the current time.
func (s *Service) legacyTime(at string) time.Time {
	for _, layout := range []string{"2006-01-02 15:04", "2006-01-02"} {
		if t, err := time.ParseInLocation(layout, strings.TrimSpace(at), time.UTC); err == nil {
			return t
		}
	}
	return s.now()
}

// ownerID resolves a job or agent index name, or "assistant", to an owner id.
func (s *Service) ownerID(ctx context.Context, workspaceID, name string) (string, error) {
	if name == "assistant" && workspaceID != "" {
		return workspaceID, nil
	}
	var id string
	err := s.st.DB().QueryRowContext(ctx, `SELECT id FROM job_index WHERE (? = '' OR workspace_id = ?) AND name = ? AND retired_at IS NULL
		ORDER BY id LIMIT 1`, workspaceID, workspaceID, name).Scan(&id)
	if errors.Is(err, sql.ErrNoRows) {
		return "", fmt.Errorf("%w: owner %q", ErrNotFound, name)
	}
	if err != nil {
		return "", fmt.Errorf("journal owner %q: %w", name, err)
	}
	return id, nil
}

// get reads one row by id.
func (s *Service) get(ctx context.Context, q querier, id string) (Entry, error) {
	e, err := scanEntry(q.QueryRowContext(ctx, `SELECT `+entryCols+` FROM journal WHERE id = ?`, id))
	if errors.Is(err, sql.ErrNoRows) {
		return Entry{}, fmt.Errorf("%w: entry %s", ErrNotFound, id)
	}
	return e, err
}

// scanEntry reads the entryCols of one row.
func scanEntry(row interface{ Scan(...any) error }) (Entry, error) {
	var e Entry
	var kind, at string
	if err := row.Scan(&e.ID, &e.WorkspaceID, &e.FamilyID, &e.OwnerID, &e.Owner, &kind, &e.Dir, &e.RunID, &e.ConversationID,
		&e.Place.Instance, &e.Place.Room, &e.Person, &e.AudienceID, &e.Ref, &e.Text, &at); err != nil {
		return Entry{}, err
	}
	e.Kind = Kind(kind)
	if strings.HasPrefix(e.OwnerID, "ws_") {
		e.Owner = "assistant"
	}
	t, err := time.Parse(time.RFC3339Nano, at)
	if err != nil {
		return Entry{}, fmt.Errorf("journal entry %s at %q: %w", e.ID, at, err)
	}
	e.At = t
	return e, nil
}

func newID() string { return "jr_" + strings.ToLower(ulid.Make().String()) }
