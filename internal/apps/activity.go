package apps

import (
	"context"
	"database/sql"
	"encoding/json"
	"slices"
	"strings"
	"sync"
	"time"
	"unicode/utf8"

	"github.com/oklog/ulid/v2"

	"github.com/trebi-ai/trebi/internal/artifacts"
	"github.com/trebi-ai/trebi/internal/store"
)

// ActivityKind is one kind of the activity of an app. The names are the topics of the bus.
type ActivityKind string

// The kinds of the activity of an app.
const (
	ActivityOpened    ActivityKind = "app.opened"
	ActivityToolRun   ActivityKind = "app.tool_run"
	ActivityNote      ActivityKind = "app.activity"
	ActivityRecord    ActivityKind = "app.record_written"
	ActivityOperation ActivityKind = "app.operation_called"

	ActivityDataRestored ActivityKind = "app.data_restored"

	ActivityScheduleRun     ActivityKind = "app.schedule_run"
	ActivityScheduleSkipped ActivityKind = "app.schedule_skipped"

	ActivityNotice ActivityKind = "app.notice"

	ActivityEventsSkipped ActivityKind = "app.events_skipped"
)

// Activity is one row of the activity of an app.
type Activity struct {
	Kind  ActivityKind `json:"kind"`
	At    time.Time    `json:"at"`
	Actor string       `json:"actor"`
	Text  string       `json:"text"`
}

// ActivityOpts pages the activity of an app. Limit defaults to 50 and is at most 200. A zero Before is now.
type ActivityOpts struct {
	Limit  int
	Before time.Time
}

// noteLimit keeps at most 60 notes of an app in one hour. An extra note stays in the log of the service only. It is a field of Supervisor.
type noteLimit struct {
	mu    sync.Mutex
	byApp map[string][]time.Time
}

// Limits and names of the activity.
const (
	maxActivityText = 200
	maxActivityRows = 5000
	maxNotesPerHour = 60
	noteWindow      = time.Hour
	// activityTime is the text of a time in the table. It has a fixed width, so the text orders as the time.
	activityTime = "2006-01-02T15:04:05.000000000Z07:00"
)

// RecordActivity adds one row to the activity of an app and writes its event on the bus. The frame is thin: the app, the workspace, the kind, and attrs. The row keeps the actor and the text, cut to 200 characters. An app keeps its newest 5000 rows. At is the time of the row; zero is now. Errors: artifacts.ErrNotFound, store errors.
func (s *Service) RecordActivity(ctx context.Context, artifactID string, a Activity, attrs map[string]any) error {
	row, err := s.Get(ctx, artifactID)
	if err != nil {
		return err
	}
	at := a.At.UTC()
	if at.IsZero() {
		at = time.Now().UTC()
	}
	var attrsJSON []byte
	if len(attrs) > 0 {
		if attrsJSON, err = json.Marshal(attrs); err != nil {
			return err
		}
	}
	frame := map[string]any{"workspace": row.Workspace, "kind": string(a.Kind)}
	for k, v := range attrs {
		frame[k] = v
	}
	_, err = s.st.AppendEntity(ctx, func(tx *sql.Tx) error {
		if _, err := tx.ExecContext(ctx, `INSERT INTO app_activity (id, artifact_id, kind, actor, text, attrs_json, at) VALUES (?,?,?,?,?,?,?)`,
			strings.ToLower(ulid.Make().String()), artifactID, a.Kind, a.Actor, cutRunes(a.Text, maxActivityText), string(attrsJSON), at.Format(activityTime)); err != nil {
			return err
		}
		_, err := tx.ExecContext(ctx, `DELETE FROM app_activity WHERE artifact_id=? AND id NOT IN
			(SELECT id FROM app_activity WHERE artifact_id=? ORDER BY at DESC, id DESC LIMIT ?)`, artifactID, artifactID, maxActivityRows)
		return err
	}, store.BusEvent{Topic: string(a.Kind), Entity: "app", EntityID: artifactID, Action: strings.TrimPrefix(string(a.Kind), "app."),
		Attrs: frame})
	return err
}

// Activity gives the rows of an app before Before, newest first. Errors: artifacts.ErrNotFound; *artifacts.InvalidError on the field limit for a negative limit.
func (s *Service) Activity(ctx context.Context, id string, o ActivityOpts) ([]Activity, error) {
	if _, err := s.Get(ctx, id); err != nil {
		return nil, err
	}
	if o.Limit < 0 {
		return nil, &artifacts.InvalidError{Fields: []artifacts.FieldError{{Field: "limit", Message: "must be 0 or more"}}}
	}
	limit := o.Limit
	switch {
	case limit == 0:
		limit = defaultListLimit
	case limit > maxListLimit:
		limit = maxListLimit
	}
	before := o.Before.UTC()
	if before.IsZero() {
		before = time.Now().UTC()
	}
	rows, err := s.st.DB().QueryContext(ctx, `SELECT kind, actor, text, at FROM app_activity
		WHERE artifact_id=? AND at < ? ORDER BY at DESC, id DESC LIMIT ?`, id, before.Format(activityTime), limit)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := []Activity{}
	for rows.Next() {
		var a Activity
		var kind, at string
		if err := rows.Scan(&kind, &a.Actor, &a.Text, &at); err != nil {
			return nil, err
		}
		a.Kind, a.At = ActivityKind(kind), store.ParseTS(at)
		out = append(out, a)
	}
	return out, rows.Err()
}

// allow reports whether a note of an app becomes a row now. A yes counts the note.
func (n *noteLimit) allow(id string, now time.Time) bool {
	n.mu.Lock()
	defer n.mu.Unlock()
	since := now.Add(-noteWindow)
	times := slices.DeleteFunc(n.byApp[id], func(t time.Time) bool { return t.Before(since) })
	if len(times) >= maxNotesPerHour {
		n.byApp[id] = times
		return false
	}
	if n.byApp == nil {
		n.byApp = map[string][]time.Time{}
	}
	n.byApp[id] = append(times, now)
	return true
}

// NoteLine is the text of the note in a line that a service or a tool of an app writes: a JSON object with a string field activity. Each other line gives "".
func NoteLine(line string) string {
	var note struct {
		Activity *string `json:"activity"`
	}
	if json.Unmarshal([]byte(line), &note) != nil || note.Activity == nil || *note.Activity == "" {
		return ""
	}
	return *note.Activity
}

// cutRunes cuts s to its first n characters.
func cutRunes(s string, n int) string {
	if utf8.RuneCountInString(s) <= n {
		return s
	}
	return string([]rune(s)[:n])
}
