package apps

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"time"

	core "github.com/trebi-ai/trebi-artifacts"
	"github.com/trebi-ai/trebi/internal/apps/records"
	"github.com/trebi-ai/trebi/internal/store"
)

// ChangeAction is what a change did to a record.
type ChangeAction string

// The actions of a change.
const (
	ChangeCreated ChangeAction = records.EmitCreated
	ChangeChanged ChangeAction = records.EmitChanged
	ChangeRemoved ChangeAction = records.EmitRemoved
)

// Change is one line of the change feed of an app.
type Change struct {
	Seq            int64
	Type, RecordID string
	Action         ChangeAction
	Revision       int64
	At             time.Time
}

// ErrFeedGap is a cursor that the feed cannot continue from.
var ErrFeedGap = errors.New("changes of the records are gone")

// FeedGapError is ErrFeedGap with the cursor to continue from, and the number of changes that the reader did not get.
type FeedGapError struct{ Resume, Lost int64 }

func (e *FeedGapError) Error() string { return fmt.Sprintf("%v: %d", ErrFeedGap, e.Lost) }

// Is makes errors.Is find ErrFeedGap.
func (e *FeedGapError) Is(target error) bool { return target == ErrFeedGap }

// ChangeFeed reads the changes of the records of each app, and keeps the cursor of each reader.
type ChangeFeed struct {
	apps *Service
	pool *records.Pool
}

// NewChangeFeed makes the feed. pool holds the record files.
func NewChangeFeed(apps *Service, pool *records.Pool) *ChangeFeed {
	return &ChangeFeed{apps: apps, pool: pool}
}

// Since gives at most limit changes after after, oldest first. An app with no database or no feed has none. Errors: *FeedGapError when changes after after are gone, or when the data went back to an older copy.
func (f *ChangeFeed) Since(ctx context.Context, a App, after int64, limit int) ([]Change, error) {
	db, head, err := f.open(ctx, a)
	if db == nil || err != nil {
		return nil, err
	}
	if after > head {
		return nil, &FeedGapError{Resume: head}
	}
	rows, err := db.QueryContext(ctx, `SELECT seq, type, id, action, revision, at FROM _trebi_changes WHERE seq > ? ORDER BY seq LIMIT ?`, after, limit)
	if err != nil {
		return nil, fmt.Errorf("changes of %s: %w", a.Name, err)
	}
	defer rows.Close()
	var out []Change
	for rows.Next() {
		var c Change
		var at string
		if err := rows.Scan(&c.Seq, &c.Type, &c.RecordID, &c.Action, &c.Revision, &at); err != nil {
			return nil, fmt.Errorf("changes of %s: %w", a.Name, err)
		}
		if c.Action == "added" {
			c.Action = ChangeCreated
		}
		c.At = store.ParseTS(at)
		out = append(out, c)
	}
	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("changes of %s: %w", a.Name, err)
	}
	first := head + 1
	if len(out) > 0 {
		first = out[0].Seq
	}
	if first > after+1 {
		return nil, &FeedGapError{Resume: first - 1, Lost: first - 1 - after}
	}
	return out, nil
}

// Head gives the seq of the last change, or 0.
func (f *ChangeFeed) Head(ctx context.Context, a App) (int64, error) {
	_, head, err := f.open(ctx, a)
	return head, err
}

// Record gives the record of a change as it is now, or nil when it is gone.
func (f *ChangeFeed) Record(ctx context.Context, a App, c Change) (*core.RecordItem, error) {
	if c.Action == ChangeRemoved {
		return nil, nil
	}
	t, err := f.apps.records.Target(ctx, a.ArtifactID)
	if err != nil {
		return nil, err
	}
	item, err := f.apps.records.store.Get(ctx, t, c.Type, c.RecordID)
	if errors.Is(err, records.ErrNotFound) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	return &item, nil
}

// OnConsumer starts the name of the cursor of an on entry. It counts events of
// the bus, not changes of the records.
const OnConsumer = "on:"

// Cursor gives the last change that a consumer got, or 0.
func (f *ChangeFeed) Cursor(ctx context.Context, artifactID, consumer string) (int64, error) {
	var seq int64
	err := f.apps.st.DB().QueryRowContext(ctx, `SELECT change_seq FROM app_feed_cursors WHERE artifact_id=? AND consumer=?`, artifactID, consumer).Scan(&seq)
	if errors.Is(err, sql.ErrNoRows) {
		return 0, nil
	}
	return seq, err
}

// Move sets the cursor of a consumer.
func (f *ChangeFeed) Move(ctx context.Context, artifactID, consumer string, seq int64) error {
	_, err := f.apps.st.DB().ExecContext(ctx, `INSERT INTO app_feed_cursors (artifact_id, consumer, change_seq, updated_at) VALUES (?,?,?,?)
		ON CONFLICT (artifact_id, consumer) DO UPDATE SET change_seq=excluded.change_seq, updated_at=excluded.updated_at`,
		artifactID, consumer, seq, time.Now().UTC().Format(time.RFC3339Nano))
	return err
}

// Keep drops each cursor of the app that starts with prefix and is not in keep.
func (f *ChangeFeed) Keep(ctx context.Context, artifactID, prefix string, keep []string) error {
	names, err := json.Marshal(append([]string{}, keep...))
	if err != nil {
		return err
	}
	_, err = f.apps.st.DB().ExecContext(ctx, `DELETE FROM app_feed_cursors WHERE artifact_id=? AND consumer LIKE ? AND consumer NOT IN (SELECT value FROM json_each(?))`,
		artifactID, prefix+"%", string(names))
	return err
}

// open gives the handle of the records of an app and the head of its feed. The handle is nil when there is no feed.
func (f *ChangeFeed) open(ctx context.Context, a App) (*sql.DB, int64, error) {
	path := a.Manifest.recordsPath(a.ArtifactID)
	if _, err := os.Stat(path); errors.Is(err, fs.ErrNotExist) {
		return nil, 0, nil
	}
	db, err := f.pool.Open(ctx, path)
	if err != nil {
		return nil, 0, fmt.Errorf("changes of %s: %w", a.Name, err)
	}
	var tables int
	var head int64
	err = db.QueryRowContext(ctx, `SELECT COUNT(*) FROM sqlite_master WHERE type='table' AND name='_trebi_changes'`).Scan(&tables)
	if err == nil && tables > 0 {
		err = db.QueryRowContext(ctx, `SELECT `+records.HeadQuery).Scan(&head)
	}
	if err != nil {
		return nil, 0, fmt.Errorf("changes of %s: %w", a.Name, err)
	}
	if tables == 0 {
		return nil, 0, nil
	}
	return db, head, nil
}
