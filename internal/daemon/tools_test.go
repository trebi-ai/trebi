package daemon

import (
	"context"
	"errors"
	"log/slog"
	"os"
	"path/filepath"
	"testing"
	"time"

	atb "github.com/trebi-ai/agent-toolbed"

	"github.com/trebi-ai/trebi/internal/alerts"
	"github.com/trebi-ai/trebi/internal/dispatch"
	"github.com/trebi-ai/trebi/internal/home"
	"github.com/trebi-ai/trebi/internal/store"
	"github.com/trebi-ai/trebi/internal/storetest"
	"github.com/trebi-ai/trebi/internal/toolbed"
	"github.com/trebi-ai/trebi/internal/waittest"
)

// TestReleaseToolsMissingBlocks: a launch that waits for a tool starts again
// when the ask of the job closes, and the queue drops it on "Not now".
func TestReleaseToolsMissingBlocks(t *testing.T) {
	st := toolsStore(t)
	ctx := context.Background()
	q := dispatch.NewQueue(st)
	c := &ControlPlane{Store: st, queue: q, log: slog.Default(),
		Toolbed: toolbed.New(st, toolbed.Options{Strict: true})}

	block := func(job, askStatus string) string {
		it := &dispatch.QueueItem{Connector: "x", WorkspaceID: "ws1", JobID: job, Status: dispatch.QueuePending, EventRaw: `{}`}
		if err := q.Enqueue(ctx, it); err != nil {
			t.Fatal(err)
		}
		if _, err := st.DB().Exec(`UPDATE event_queue SET status='blocked', block_reason=? WHERE id=?`, string(dispatch.BlockToolsMissing), it.ID); err != nil {
			t.Fatal(err)
		}
		if _, err := st.DB().Exec(`INSERT INTO tool_asks (id, run_id, workspace_id, job_id, tool, ask_case, status, created_at)
			VALUES (?, ?, 'ws1', ?, 'ffmpeg', ?, ?, ?)`, "ta_"+job, "run_"+job, job, alerts.ToolAskNeedsAdmin, askStatus,
			time.Now().UTC().Format(time.RFC3339Nano)); err != nil {
			t.Fatal(err)
		}
		return it.ID
	}
	ready := block("jb_ready", toolbed.AskReady)
	dismissed := block("jb_dismissed", toolbed.AskDismissed)
	open := block("jb_open", toolbed.AskOpen)

	c.releaseAuthBlocks(ctx)

	status := func(id string) string {
		var s, r string
		if err := st.DB().QueryRow(`SELECT status, COALESCE(result,'') FROM event_queue WHERE id=?`, id).Scan(&s, &r); err != nil {
			t.Fatal(err)
		}
		return s + "/" + r
	}
	if got := status(ready); got != "pending/" {
		t.Errorf("ready = %s", got)
	}
	if got := status(dismissed); got != "done/"+string(dispatch.ResultSkipped) {
		t.Errorf("dismissed = %s", got)
	}
	if got := status(open); got != "blocked/" {
		t.Errorf("open = %s", got)
	}
}

func TestToolsCheckWorkerStops(t *testing.T) {
	st := toolsStore(t)
	c := New(st, Options{ToolsCheckInterval: 10 * time.Millisecond, QueueInterval: time.Hour})
	view := oldView(t, c.Toolbed.Home())
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	c.Start(ctx)
	// The check of each tick removes the old view.
	waittest.Until(t, "the check to remove the old view", func() bool {
		_, err := os.Lstat(view)
		return errors.Is(err, os.ErrNotExist)
	})
	c.Stop()
	if _, err := os.Lstat(filepath.Join(c.Toolbed.Home(), "bin", "toolbed")); err != nil {
		t.Fatalf("link: %v", err)
	}
}

func TestShadowSkipsToolsCheck(t *testing.T) {
	st := toolsStore(t)
	c := New(st, Options{Shadow: true, ToolsCheckInterval: time.Millisecond})
	view := oldView(t, c.Toolbed.Home())
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	c.Start(ctx)
	c.Stop()
	if _, err := os.Lstat(view); err != nil {
		t.Fatalf("shadow removed the old view: %v", err)
	}
}

// oldView puts a view in the toolbed home with a time older than the
// maximum age of a view. A check removes it.
func oldView(t *testing.T, home string) string {
	t.Helper()
	p := filepath.Join(atb.NewHome(home).Views(), "old")
	if err := os.MkdirAll(p, 0o755); err != nil {
		t.Fatal(err)
	}
	old := time.Now().Add(-atb.ViewMaxAge - time.Hour)
	if err := os.Chtimes(p, old, old); err != nil {
		t.Fatal(err)
	}
	return p
}

func toolsStore(t *testing.T) *store.Store {
	t.Helper()
	dir := t.TempDir()
	home.SetBase(dir)
	t.Setenv("TREBI_HOME", dir)
	t.Cleanup(func() { home.SetBase("") })
	st, err := storetest.OpenPath(filepath.Join(dir, "trebi.db"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = st.Close() })
	return st
}
