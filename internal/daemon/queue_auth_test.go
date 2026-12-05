package daemon_test

import (
	"context"
	"os"
	"path/filepath"
	"testing"
	"time"

	"github.com/trebi-ai/trebi/internal/daemon"
	"github.com/trebi-ai/trebi/internal/dispatch"
	"github.com/trebi-ai/trebi/internal/harness"
	"github.com/trebi-ai/trebi/internal/home"
	"github.com/trebi-ai/trebi/internal/runs"
	"github.com/trebi-ai/trebi/internal/storetest"
	"github.com/trebi-ai/trebi/internal/waittest"
)

// TestQueueDrain_AuthMissingBlocks proves readiness gate sets status=blocked.
func TestQueueDrain_AuthMissingBlocks(t *testing.T) {
	dir := t.TempDir()
	home.SetBase(dir)
	t.Setenv("TREBI_HOME", dir)
	// Do NOT set TREBI_FAKE_HARNESS so auth gate applies
	t.Cleanup(func() {
		home.SetBase("")
		_ = os.Unsetenv("TREBI_FAKE_HARNESS")
	})
	_ = os.Unsetenv("TREBI_FAKE_HARNESS")

	wsPath := filepath.Join(dir, "ws")
	jobDir := opsJobDir(t, wsPath, "gated")
	if err := os.MkdirAll(jobDir, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(jobDir, "JOB.md"),
		[]byte("---\nharness: claude\n---\n\nGated.\n"), 0o644); err != nil {
		t.Fatal(err)
	}

	st, err := storetest.OpenPath(filepath.Join(dir, "trebi.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer st.Close()

	now := time.Now().UTC().Format(time.RFC3339)
	_, err = st.DB().Exec(`INSERT INTO harness_state (name, auth_ok, limit_exceeded, updated_at) VALUES ('claude', 0, 0, ?)`, now)
	if err != nil {
		t.Fatal(err)
	}

	cp := daemon.New(st, daemon.Options{QueueInterval: 50 * time.Millisecond})
	// The stub keeps the startup probe off the host CLI. A slow real probe
	// can stamp missing after the recovery stamp below.
	stub := &probeStub{status: harness.AuthStatus{Tool: "claude", Status: harness.AuthMissing}}
	cp.Harness = harness.New(st, stub, harness.Options{})
	ctx := context.Background()
	ws, err := cp.Workspaces.Add(ctx, wsPath, "auth-ws")
	if err != nil {
		t.Fatal(err)
	}
	_ = cp.Workspaces.RebuildIndex(ctx, ws)

	item := &dispatch.QueueItem{
		Connector: "x", WorkspaceID: ws.ID, JobID: indexID(t, st, ws.ID, "ops/gated"), JobName: "ops/gated",
		Status: dispatch.QueuePending, EventRaw: `{}`,
	}
	if err := dispatch.NewQueue(st).Enqueue(ctx, item); err != nil {
		t.Fatal(err)
	}

	runCtx, cancel := context.WithCancel(ctx)
	defer cancel()
	quietUsage(cp, st)
	cp.Start(runCtx)
	defer cp.Stop()

	var status, br string
	waittest.UntilWake(quietT{t}, st.BusWake, "the item to be blocked", func() bool {
		_ = st.DB().QueryRow(`SELECT status, COALESCE(block_reason,'') FROM event_queue WHERE id=?`, item.ID).
			Scan(&status, &br)
		return status == "blocked"
	})
	if status != "blocked" || br != string(dispatch.BlockAuthMissing) {
		t.Fatalf("status=%s block_reason=%s want blocked/auth_missing", status, br)
	}

	stub.mu.Lock()
	stub.status.Status = harness.AuthOK
	stub.mu.Unlock()
	if _, err := harness.New(st, nil, harness.Options{}).Stamp(ctx, harness.AuthStatus{Tool: "claude", Status: harness.AuthOK}, harness.SourceProbe); err != nil {
		t.Fatal(err)
	}
	waittest.UntilWake(quietT{t}, st.BusWake, "the item to leave blocked", func() bool {
		_ = st.DB().QueryRow(`SELECT status FROM event_queue WHERE id=?`, item.ID).Scan(&status)
		return status != "blocked"
	})
	if status == "blocked" {
		t.Fatal("queue should leave blocked after auth recovery")
	}
}

// TestQueueDrain_IfRunningSkipResult marks queue result=skipped when live run exists.
func TestQueueDrain_IfRunningSkipResult(t *testing.T) {
	dir := t.TempDir()
	home.SetBase(dir)
	t.Setenv("TREBI_HOME", dir)
	t.Setenv("TREBI_FAKE_HARNESS", "1")
	t.Cleanup(func() { home.SetBase("") })

	wsPath := filepath.Join(dir, "ws")
	jobDir := opsJobDir(t, wsPath, "skipme")
	if err := os.MkdirAll(jobDir, 0o755); err != nil {
		t.Fatal(err)
	}
	md := "---\nharness: fake\nsession:\n  if_running: skip\n---\n\nSkip.\n"
	if err := os.WriteFile(filepath.Join(jobDir, "JOB.md"), []byte(md), 0o644); err != nil {
		t.Fatal(err)
	}

	st, err := storetest.OpenPath(filepath.Join(dir, "trebi.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer st.Close()

	cp := daemon.New(st, daemon.Options{QueueInterval: 50 * time.Millisecond})
	ctx := context.Background()
	ws, err := cp.Workspaces.Add(ctx, wsPath, "skip-ws")
	if err != nil {
		t.Fatal(err)
	}
	_ = cp.Workspaces.RebuildIndex(ctx, ws)

	// Seed a live run for the same job
	_, err = cp.Runs.Create(ctx, runs.CreateOpts{
		WorkspaceID: ws.ID, JobID: indexID(t, st, ws.ID, "ops/skipme"), JobName: "ops/skipme", Harness: "fake", PaneSession: "trebi-live-skip",
	})
	if err != nil {
		t.Fatal(err)
	}

	item := &dispatch.QueueItem{
		Connector: "x", WorkspaceID: ws.ID, JobID: indexID(t, st, ws.ID, "ops/skipme"), JobName: "ops/skipme",
		Status: dispatch.QueuePending, EventRaw: `{}`,
	}
	if err := dispatch.NewQueue(st).Enqueue(ctx, item); err != nil {
		t.Fatal(err)
	}

	runCtx, cancel := context.WithCancel(ctx)
	defer cancel()
	quietUsage(cp, st)
	cp.Start(runCtx)
	defer cp.Stop()

	var status, result string
	waittest.UntilWake(quietT{t}, st.BusWake, "the item to be done", func() bool {
		_ = st.DB().QueryRow(`SELECT status, COALESCE(result,'') FROM event_queue WHERE id=?`, item.ID).
			Scan(&status, &result)
		return status == "done"
	})
	if status != "done" || result != string(dispatch.ResultSkipped) {
		t.Fatalf("status=%s result=%s want done/skipped", status, result)
	}
}
