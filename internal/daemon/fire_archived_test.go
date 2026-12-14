package daemon

import (
	"context"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/trebi-ai/trebi/internal/dispatch"
	"github.com/trebi-ai/trebi/internal/home"
	"github.com/trebi-ai/trebi/internal/journal"
	"github.com/trebi-ai/trebi/internal/runs"
	"github.com/trebi-ai/trebi/internal/schedule"
	"github.com/trebi-ai/trebi/internal/storetest"
	"github.com/trebi-ai/trebi/internal/waittest"
)

// TestFireOneSkipsArchivedQuietly: a schedule fire of an archived job starts
// no run and raises no alert.
func TestFireOneSkipsArchivedQuietly(t *testing.T) {
	dir := t.TempDir()
	home.SetBase(dir)
	t.Setenv("TREBI_HOME", dir)
	t.Setenv("TREBI_FAKE_HARNESS", "1")
	t.Cleanup(func() { home.SetBase("") })
	wsPath := filepath.Join(dir, "ws")
	files := map[string]string{
		"agents/a/AGENT.md": "---\ndescription: A.\n---\n\nA.\n",
		"agents/a/x/JOB.md": "---\nharness: fake\narchived_at: 2026-11-01T10:00:00Z\n---\n\nX.\n",
	}
	for rel, body := range files {
		p := filepath.Join(wsPath, rel)
		if err := os.MkdirAll(filepath.Dir(p), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(p, []byte(body), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	st, err := storetest.OpenPath(filepath.Join(dir, "trebi.db"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = st.Close() })
	cp := New(st, Options{Shadow: true})
	ctx := context.Background()
	ws, err := cp.Workspaces.Add(ctx, wsPath, "fire-archived")
	if err != nil {
		t.Fatal(err)
	}
	row, err := cp.Workspaces.JobByName(ctx, ws.ID, "a/x")
	if err != nil {
		t.Fatal(err)
	}
	cp.fireOne(ctx, schedule.Row{WorkspaceID: ws.ID, JobID: row.ID, JobName: "a/x", Idx: 0, Spec: "@every 1h"})

	for table, q := range map[string]string{
		"runs":  `SELECT COUNT(*) FROM runs`,
		"inbox": `SELECT COUNT(*) FROM inbox_items`,
	} {
		var n int
		if err := st.DB().QueryRow(q).Scan(&n); err != nil {
			t.Fatalf("%s: %v", table, err)
		}
		if n != 0 {
			t.Fatalf("%s rows=%d, want 0", table, n)
		}
	}
}

// TestScheduleFireHotFromNotes: a schedule fire and a report fire match the
// asked notes of their job, so each run shows the row that answers its note.
func TestScheduleFireHotFromNotes(t *testing.T) {
	dir := t.TempDir()
	home.SetBase(dir)
	t.Setenv("TREBI_HOME", dir)
	t.Setenv("TREBI_FAKE_HARNESS", "1")
	t.Cleanup(func() { home.SetBase("") })
	wsPath := filepath.Join(dir, "ws")
	for rel, body := range map[string]string{
		"agents/a/AGENT.md": "---\ndescription: A.\n---\n\nA.\n",
		"agents/a/x/JOB.md": "---\nharness: fake\n---\n\nX.\n",
		"agents/a/y/JOB.md": "---\nharness: fake\n---\n\nY.\n",
		"agents/a/z/JOB.md": "---\nharness: fake\n---\n\nZ.\n",
	} {
		p := filepath.Join(wsPath, rel)
		if err := os.MkdirAll(filepath.Dir(p), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(p, []byte(body), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	st, err := storetest.OpenPath(filepath.Join(dir, "trebi.db"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = st.Close() })
	cp := New(st, Options{Shadow: true})
	// The product limit of 250 ms is too short for a loaded runner.
	cp.Runs.SetRelatedTimeout(waittest.D(5 * time.Second))
	ctx := context.Background()
	ws, err := cp.Workspaces.Add(ctx, wsPath, "fire-hot")
	if err != nil {
		t.Fatal(err)
	}
	ids := map[string]string{}
	for _, name := range []string{"x", "y", "z"} {
		row, err := cp.Workspaces.JobByName(ctx, ws.ID, "a/"+name)
		if err != nil {
			t.Fatal(err)
		}
		ids[name] = row.ID
	}
	note := func(owner string, kind journal.Kind, text string) string {
		id, err := cp.Journal.Append(ctx, journal.Entry{OwnerID: owner, Kind: kind, Text: text})
		if err != nil {
			t.Fatal(err)
		}
		return id
	}
	note(ids["x"], journal.KindAsked, "Asked about the quokka permit")
	note(ids["y"], journal.KindAsked, "Asked about the wombat visa")
	quokka := note(ids["z"], journal.KindDone, "Quokka permit renewed")
	wombat := note(ids["z"], journal.KindDone, "Wombat visa approved")

	cp.fireOne(ctx, schedule.Row{WorkspaceID: ws.ID, JobID: ids["x"], JobName: "a/x", Idx: 0, Spec: "@every 1h"})
	cp.fireOne(ctx, schedule.Row{WorkspaceID: ws.ID, JobID: ids["y"], JobName: "a/y", Idx: -1, Spec: "@every 1h"})
	for job, want := range map[string]string{"x": quokka, "y": wombat} {
		var detail string
		if err := st.DB().QueryRow(`SELECT e.detail_json FROM run_events e JOIN runs r ON r.id = e.run_id
			WHERE r.job_id = ? AND e.kind = ?`, ids[job], runs.EventRelated).Scan(&detail); err != nil {
			t.Fatalf("%s: %v", job, err)
		}
		if !strings.Contains(detail, want) {
			t.Fatalf("%s: event %s, want id %s", job, detail, want)
		}
	}
}

func TestLaunchDeferredHot(t *testing.T) {
	t.Parallel()
	notes := &runs.HotInput{FromNotes: true}
	for _, tc := range []struct {
		name string
		lr   dispatch.LaunchRequest
		want *runs.HotInput
	}{
		{"report fire", dispatch.LaunchRequest{Reason: string(runs.ReasonReport), Wake: &dispatch.LaunchWake{Message: "Report period starts"}}, notes},
		{"schedule fire", dispatch.LaunchRequest{Reason: string(runs.ReasonSchedule)}, notes},
		{"agent wake", dispatch.LaunchRequest{Reason: string(runs.ReasonManual), Wake: &dispatch.LaunchWake{Message: "where is the train?"}}, &runs.HotInput{Text: "where is the train?"}},
		{"manual", dispatch.LaunchRequest{Reason: string(runs.ReasonManual)}, nil},
	} {
		got := deferredHot(&tc.lr)
		if (got == nil) != (tc.want == nil) || (got != nil && *got != *tc.want) {
			t.Fatalf("%s: got %+v, want %+v", tc.name, got, tc.want)
		}
	}
}
