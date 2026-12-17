package daemon

import (
	"context"
	"os"
	"path/filepath"
	"testing"

	"github.com/trebi-ai/trebi/internal/home"
	"github.com/trebi-ai/trebi/internal/runs"
	"github.com/trebi-ai/trebi/internal/schedule"
	"github.com/trebi-ai/trebi/internal/storetest"
)

// TestReportFireUnchanged: the report fire still launches a report run after
// the agent-wake build moved to the shared helper.
func TestReportFireUnchanged(t *testing.T) {
	dir := t.TempDir()
	home.SetBase(dir)
	t.Setenv("TREBI_HOME", dir)
	t.Setenv("TREBI_FAKE_HARNESS", "1")
	t.Cleanup(func() { home.SetBase("") })
	wsPath := filepath.Join(dir, "ws")
	agent := filepath.Join(wsPath, "agents", "a", "AGENT.md")
	if err := os.MkdirAll(filepath.Dir(agent), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(agent, []byte("---\ndescription: A.\nharness: fake\nreport:\n  every: 168h\n  to: [admins]\n---\n\nA.\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	st, err := storetest.OpenPath(filepath.Join(dir, "trebi.db"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = st.Close() })
	cp := New(st, Options{Shadow: true})
	ctx := context.Background()
	ws, err := cp.Workspaces.Add(ctx, wsPath, "report-ws")
	if err != nil {
		t.Fatal(err)
	}
	row, err := cp.Workspaces.JobByName(ctx, ws.ID, "a")
	if err != nil {
		t.Fatal(err)
	}
	cp.fireOne(ctx, schedule.Row{WorkspaceID: ws.ID, JobID: row.ID, JobName: "a", Idx: -1, Spec: "@every 168h"})
	var n int
	if err := st.DB().QueryRow(`SELECT COUNT(*) FROM runs WHERE job_id=? AND reason=?`, row.ID, string(runs.ReasonReport)).Scan(&n); err != nil {
		t.Fatal(err)
	}
	if n != 1 {
		t.Fatalf("report runs=%d want 1", n)
	}
	var kind string
	if err := st.DB().QueryRow(`SELECT kind FROM runs WHERE job_id=? AND reason=?`, row.ID, string(runs.ReasonReport)).Scan(&kind); err != nil || kind != runs.KindAgent {
		t.Fatalf("report kind=%q err=%v", kind, err)
	}
}
