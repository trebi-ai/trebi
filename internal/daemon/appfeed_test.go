package daemon_test

import (
	"context"
	"database/sql"
	"encoding/json"
	"path/filepath"
	"testing"
	"time"

	core "github.com/trebi-ai/trebi-artifacts"
	"github.com/trebi-ai/trebi/internal/apps"
	"github.com/trebi-ai/trebi/internal/artifacts"
	"github.com/trebi-ai/trebi/internal/daemon"
	"github.com/trebi-ai/trebi/internal/home"
	"github.com/trebi-ai/trebi/internal/storetest"
)

func TestAppFeed(t *testing.T) {
	dir := t.TempDir()
	home.SetBase(dir)
	t.Cleanup(func() { home.SetBase("") })
	st, err := storetest.OpenPath(filepath.Join(dir, "trebi.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer st.Close()
	ctx := context.Background()
	cp := daemon.New(st, daemon.Options{Shadow: true})
	const manifest = `{"schema":"trebi-app/1","kind":"app","title":"Car care","entry":"index.html",
		"records":{"service":{"title":"kind","emit":["created"],"fields":{"kind":{"type":"text"}}}}}`
	v, err := cp.Artifacts.Put(ctx, artifacts.PutOpts{Workspace: "ws1", Name: "car-care",
		Origin: artifacts.Origin{Kind: artifacts.OriginUser, OwnerKind: artifacts.OwnerAssistant},
		Files:  []artifacts.FileInput{{Path: "trebi.json", Data: []byte(manifest)}, {Path: "index.html", Data: []byte("<p>Cars</p>")}}})
	if err != nil {
		t.Fatal(err)
	}
	id, who := v.ArtifactID, apps.RecordActor{Caller: apps.Caller{Person: true}}
	write := func(kind string) core.RecordWrite {
		return core.RecordWrite{Fields: map[string]json.RawMessage{"kind": json.RawMessage(`"` + kind + `"`)}}
	}
	count := func(q string) (n int) {
		t.Helper()
		if err := st.DB().QueryRow(q).Scan(&n); err != nil {
			t.Fatal(err)
		}
		return n
	}
	const (
		frames = `SELECT COUNT(*) FROM event_log WHERE topic IN ('app.record_created','app.record_changed')`
		events = `SELECT COUNT(*) FROM events WHERE connector='app' AND event_type='car-care.service.created'`
		cursor = `SELECT COALESCE(MAX(change_seq), 0) FROM app_feed_cursors WHERE consumer='emit'`
	)
	pass := func(wantFrames, wantEvents, wantCursor int) {
		t.Helper()
		if err := cp.AppFeedOnce(ctx); err != nil {
			t.Fatal(err)
		}
		if f, e, c := count(frames), count(events), count(cursor); f != wantFrames || e != wantEvents || c != wantCursor {
			t.Fatalf("frames %d events %d cursor %d, want %d %d %d", f, e, c, wantFrames, wantEvents, wantCursor)
		}
	}

	item, err := cp.AppRecords.Add(ctx, id, "service", write("Oil"), who)
	if err != nil {
		t.Fatal(err)
	}
	pass(1, 1, 1)
	// `emit` does not name a change.
	if _, err := cp.AppRecords.Change(ctx, id, "service", item.ID, write("Tires"), who); err != nil {
		t.Fatal(err)
	}
	pass(1, 1, 2)

	// A data restore gives the change numbers again. Such a change is a new event.
	db, err := sql.Open("sqlite", filepath.Join(home.AppDataDir(id), "app.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	if _, err := db.Exec(`UPDATE _trebi_changes SET at='2030-01-01T00:00:00.000Z' WHERE seq=1`); err != nil {
		t.Fatal(err)
	}
	if _, err := st.DB().Exec(`UPDATE app_feed_cursors SET change_seq=0 WHERE consumer='emit'`); err != nil {
		t.Fatal(err)
	}
	pass(2, 2, 2)

	// An event that does not store keeps the cursor before its change.
	if _, err := st.DB().Exec(`CREATE TRIGGER no_events BEFORE INSERT ON events BEGIN SELECT RAISE(ABORT, 'no events'); END`); err != nil {
		t.Fatal(err)
	}
	if _, err := cp.AppRecords.Add(ctx, id, "service", write("Wash"), who); err != nil {
		t.Fatal(err)
	}
	if err := cp.AppFeedOnce(ctx); err == nil || count(cursor) != 2 {
		t.Fatalf("a failed event: %v, cursor %d", err, count(cursor))
	}
}

func TestAppReminderSendsDue(t *testing.T) {
	dir := t.TempDir()
	home.SetBase(dir)
	t.Cleanup(func() { home.SetBase("") })
	st, err := storetest.OpenPath(filepath.Join(dir, "trebi.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer st.Close()
	ctx := context.Background()
	cp := daemon.New(st, daemon.Options{Shadow: true})
	const manifest = `{"schema":"trebi-app/1","kind":"app","title":"Car care","entry":"index.html",
		"records":{"service":{"title":"kind","fields":{"kind":{"type":"text"},"next_due":{"type":"datetime"}}}},
		"reminders":[{"record":"service","date":"next_due","to":"owner","text":"{kind} is due"}]}`
	ws, err := cp.Workspaces.Add(ctx, t.TempDir(), "car-ws")
	if err != nil {
		t.Fatal(err)
	}
	v, err := cp.Artifacts.Put(ctx, artifacts.PutOpts{Workspace: ws.ID, Name: "car-care",
		Origin: artifacts.Origin{Kind: artifacts.OriginUser, OwnerKind: artifacts.OwnerAssistant},
		Files:  []artifacts.FileInput{{Path: "trebi.json", Data: []byte(manifest)}, {Path: "index.html", Data: []byte("<p>Cars</p>")}}})
	if err != nil {
		t.Fatal(err)
	}
	due := time.Now().Add(time.Hour)
	if _, err := cp.AppRecords.Add(ctx, v.ArtifactID, "service", core.RecordWrite{Fields: map[string]json.RawMessage{
		"kind": json.RawMessage(`"Oil"`), "next_due": json.RawMessage(`"` + due.UTC().Format(time.RFC3339) + `"`)}},
		apps.RecordActor{Caller: apps.Caller{Person: true}}); err != nil {
		t.Fatal(err)
	}
	if err := cp.AppFeedOnce(ctx); err != nil {
		t.Fatal(err)
	}
	n, err := cp.AppReminders.FireDue(ctx, due.Add(time.Minute), 50)
	if err != nil || n != 1 {
		t.Fatalf("fire: %d %v", n, err)
	}
	var title string
	if err := st.DB().QueryRow(`SELECT title FROM inbox_items WHERE title LIKE 'Car care:%'`).Scan(&title); err != nil || title != "Car care: Oil is due" {
		t.Fatalf("item: %q %v", title, err)
	}
}
