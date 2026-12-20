package apps

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"strings"
	"testing"
	"time"
	"unicode/utf8"

	"github.com/trebi-ai/trebi/internal/artifacts"
)

// TestRecordActivity proves the rows of the activity: the cut of the text, the order of the list and its page, the thin frame on the bus, and the limit of 5000 rows.
func TestRecordActivity(t *testing.T) {
	s := newAppServices(t, false, Options{})
	ctx := context.Background()
	v, err := saveApp(s, "ws1", "run-1", "notes", pageFiles())
	if err != nil {
		t.Fatal(err)
	}
	id := v.ArtifactID
	record := func(a Activity, attrs map[string]any) {
		t.Helper()
		if err := s.apps.RecordActivity(ctx, id, a, attrs); err != nil {
			t.Fatal(err)
		}
	}
	rows := func(o ActivityOpts) []Activity {
		t.Helper()
		out, err := s.apps.Activity(ctx, id, o)
		if err != nil {
			t.Fatal(err)
		}
		return out
	}

	// A long text is cut to 200 characters, at a whole character. The given time stays.
	long := strings.Repeat("é", maxActivityText+50)
	earlier := time.Now().Add(-time.Minute).UTC().Truncate(time.Microsecond)
	record(Activity{Kind: ActivityNote, Actor: "notes", At: earlier, Text: long}, nil)
	got := rows(ActivityOpts{})
	if len(got) != 1 || got[0].Kind != ActivityNote || got[0].Actor != "notes" || utf8.RuneCountInString(got[0].Text) != maxActivityText || !got[0].At.Equal(earlier) {
		t.Fatalf("one note: %+v", got)
	}
	// The list is newest first, and a zero time is now.
	record(Activity{Kind: ActivityToolRun, Actor: "agent:ellis", Text: "designs add chair"}, map[string]any{"tool": "designs", "exit": 0})
	got = rows(ActivityOpts{})
	if len(got) != 2 || got[0].Kind != ActivityToolRun || got[0].Text != "designs add chair" || got[1].Kind != ActivityNote ||
		got[0].At.After(time.Now().Add(time.Minute)) || got[0].At.Before(time.Now().Add(-time.Minute)) {
		t.Fatalf("two rows, newest first: %+v", got)
	}
	later := got[0].At
	// The attrs stay in the row and ride on the frame.
	var attrs string
	if err := s.st.DB().QueryRow(`SELECT attrs_json FROM app_activity WHERE kind=?`, ActivityToolRun).Scan(&attrs); err != nil {
		t.Fatal(err)
	}
	if attrs != `{"exit":0,"tool":"designs"}` {
		t.Fatalf("the attrs of the row: %s", attrs)
	}
	// before pages the list, and limit caps it.
	if got = rows(ActivityOpts{Before: later}); len(got) != 1 || got[0].Kind != ActivityNote {
		t.Fatalf("the page before the run of the tool: %+v", got)
	}
	if got = rows(ActivityOpts{Limit: 1}); len(got) != 1 || got[0].Kind != ActivityToolRun {
		t.Fatalf("a page of one row: %+v", got)
	}
	var inv *artifacts.InvalidError
	if _, err = s.apps.Activity(ctx, id, ActivityOpts{Limit: -1}); !errors.As(err, &inv) || inv.Fields[0].Field != "limit" {
		t.Fatalf("a negative limit: %v, want an invalid limit", err)
	}

	// The frame on the bus is thin: the app, the workspace, the kind, and the attrs. It has no actor and no text.
	evs, err := s.st.ListBus(ctx, 0, []string{string(ActivityToolRun)}, 10)
	if err != nil || len(evs) != 1 {
		t.Fatalf("the frames of the run of the tool: %d %v", len(evs), err)
	}
	ev := evs[0]
	var frame map[string]any
	if json.Unmarshal(ev.Attrs, &frame) != nil || ev.Entity != "app" || ev.ID != id || ev.Action != "tool_run" || ev.Revision != 0 {
		t.Fatalf("the frame: %+v %s", ev, ev.Attrs)
	}
	if want := map[string]any{"workspace": "ws1", "kind": "app.tool_run", "tool": "designs", "exit": float64(0)}; fmt.Sprint(frame) != fmt.Sprint(want) {
		t.Fatalf("the attrs of the frame: %v, want %v", frame, want)
	}
	if evs, err = s.st.ListBus(ctx, 0, []string{string(ActivityNote)}, 10); err != nil || len(evs) != 1 || evs[0].Action != "activity" {
		t.Errorf("the frames of the note: %+v %v", evs, err)
	}

	// An app that is not there.
	if err = s.apps.RecordActivity(ctx, "art_none", Activity{Kind: ActivityNote, Text: "x"}, nil); !errors.Is(err, artifacts.ErrNotFound) {
		t.Fatalf("a record for an app that is not there: %v, want ErrNotFound", err)
	}
	if _, err = s.apps.Activity(ctx, "art_none", ActivityOpts{}); !errors.Is(err, artifacts.ErrNotFound) {
		t.Fatalf("the activity of an app that is not there: %v, want ErrNotFound", err)
	}

	// An app keeps its newest 5000 rows. The row past them deletes the oldest.
	old := time.Now().Add(-time.Hour).UTC().Format(activityTime)
	const fill = maxActivityRows - 3
	err = s.st.WithTx(ctx, func(tx *sql.Tx) error {
		stmt, err := tx.PrepareContext(ctx, `INSERT INTO app_activity (id, artifact_id, kind, actor, text, at) VALUES (?, ?, 'app.activity', 'notes', 'old row', ?)`)
		if err != nil {
			return err
		}
		defer stmt.Close()
		for i := range fill {
			if _, err := stmt.ExecContext(ctx, fmt.Sprintf("fill%05d", i), id, old); err != nil {
				return err
			}
		}
		return nil
	})
	if err != nil {
		t.Fatal(err)
	}
	// The rows of the fill share one time, so the first of them is the oldest by its id.
	for range 2 {
		record(Activity{Kind: ActivityNote, Actor: "notes", Text: "new row"}, nil)
	}
	var n int
	if err := s.st.DB().QueryRow(`SELECT count(*) FROM app_activity WHERE artifact_id=?`, id).Scan(&n); err != nil || n != maxActivityRows {
		t.Fatalf("the rows of the app: %d (err %v), want %d", n, err, maxActivityRows)
	}
	for id, want := range map[string]int{"fill00000": 0, "fill00001": 1, fmt.Sprintf("fill%05d", fill-1): 1} {
		if err := s.st.DB().QueryRow(`SELECT count(*) FROM app_activity WHERE id=?`, id).Scan(&n); err != nil || n != want {
			t.Errorf("the row %s: %d (err %v), want %d", id, n, err, want)
		}
	}
	if err := s.st.DB().QueryRow(`SELECT count(*) FROM app_activity WHERE text='new row'`).Scan(&n); err != nil || n != 2 {
		t.Errorf("the new rows: %d (err %v), want 2", n, err)
	}
}

// TestNoteLimit proves that an app writes at most 60 notes in one hour, and that each app has its own limit.
func TestNoteLimit(t *testing.T) {
	var n noteLimit
	now := time.Now()
	for i := range maxNotesPerHour {
		if !n.allow("art_1", now.Add(time.Duration(i)*time.Second)) {
			t.Fatalf("the note %d in the hour was refused", i+1)
		}
	}
	if n.allow("art_1", now.Add(time.Duration(maxNotesPerHour)*time.Second)) {
		t.Fatal("the 61st note in one hour became a row")
	}
	if !n.allow("art_2", now) {
		t.Fatal("the note of another app was refused")
	}
	// A note an hour after the first ones goes again. The times of an hour ago go.
	late := now.Add(noteWindow + time.Duration(maxNotesPerHour)*time.Second)
	if !n.allow("art_1", late) {
		t.Fatal("a note an hour later was refused")
	}
	if got := len(n.byApp["art_1"]); got != 1 {
		t.Fatalf("the limit keeps %d times, want the last one", got)
	}
}

// TestNoteLine proves which line of a service or of a tool is a note of the app.
func TestNoteLine(t *testing.T) {
	t.Parallel()
	for _, c := range []struct{ line, want string }{
		{`{"activity": "Added milk"}`, "Added milk"},
		{`{"activity":"a","other":[1]}`, "a"},
		{`{"activity": 7}`, ""},
		{`{"activity": ""}`, ""},
		{`{"activity": null}`, ""},
		{`{"tool": "designs"}`, ""},
		{`[{"activity": "a"}]`, ""},
		{`"activity"`, ""},
		{`{"activity": "no end`, ""},
		{`plain text {"activity": "x"}`, ""},
	} {
		if got := NoteLine(c.line); got != c.want {
			t.Errorf("NoteLine(%s) = %q, want %q", c.line, got, c.want)
		}
	}
}
