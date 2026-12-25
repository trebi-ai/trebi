package daemon

import (
	"context"
	"os"
	"path/filepath"
	"testing"
	"time"

	"github.com/trebi-ai/trebi/internal/home"
	"github.com/trebi-ai/trebi/internal/job"
	"github.com/trebi-ai/trebi/internal/schedule"
	"github.com/trebi-ai/trebi/internal/store"
	"github.com/trebi-ai/trebi/internal/storetest"
	"github.com/trebi-ai/trebi/internal/workspaces"
)

// whenWorkspace is a workspace with an agent a and its job a/x. The job has
// one every trigger with a when: gate that gives false.
type whenWorkspace struct {
	cp     *ControlPlane
	st     *store.Store
	wsID   string
	job    *workspaces.JobRow
	agent  *workspaces.JobRow
	jobDir string
}

// TestFireWhenSkipRecords: a schedule fire whose when: gate gives false makes
// one Skipped run with the row of its gate, and launches nothing. The report
// path of the agent makes the same row with reason report.
func TestFireWhenSkipRecords(t *testing.T) {
	f := whenFixture(t)
	f.fire(t)
	var nextDue string
	if err := f.st.DB().QueryRow(`SELECT next_due_at FROM schedules WHERE job_id=?`, f.job.ID).Scan(&nextDue); err != nil {
		t.Fatal(err)
	}
	if next, err := time.Parse(time.RFC3339, nextDue); err != nil || !next.After(time.Now()) {
		t.Fatalf("the schedule did not advance: next_due_at %q, %v", nextDue, err)
	}
	var runID, status, end, reason, harness, runtime string
	if err := f.st.DB().QueryRow(`SELECT id, status, COALESCE(end_reason,''), COALESCE(reason,''), COALESCE(harness,''), runtime
		FROM runs WHERE job_id=?`, f.job.ID).Scan(&runID, &status, &end, &reason, &harness, &runtime); err != nil {
		t.Fatalf("runs of the job: %v", err)
	}
	if status != "skipped" || end != "when" || reason != "schedule" || harness != "fake" || runtime != "tui" {
		t.Fatalf("run: %s/%s reason=%s harness=%s runtime=%s", status, end, reason, harness, runtime)
	}
	var step, stepStatus, stepEnd string
	if err := f.st.DB().QueryRow(`SELECT r.step_id, r.status, r.end_reason FROM run_steps r WHERE r.run_id=?`, runID).
		Scan(&step, &stepStatus, &stepEnd); err != nil {
		t.Fatal(err)
	}
	if step != "when" || stepStatus != "skipped" || stepEnd != "no_match" {
		t.Fatalf("step row: %s %s/%s", step, stepStatus, stepEnd)
	}
	// One run.skipped frame and no frame of a launch. Nothing waits in the queue.
	var frames, launches, queued int
	if err := f.st.DB().QueryRow(`SELECT (SELECT COUNT(*) FROM event_log WHERE topic='run.skipped'),
		(SELECT COUNT(*) FROM event_log WHERE topic IN ('run.created','run.updated','run.failed','run.step.started')),
		(SELECT COUNT(*) FROM event_queue)`).Scan(&frames, &launches, &queued); err != nil {
		t.Fatal(err)
	}
	if frames != 1 || launches != 0 || queued != 0 {
		t.Fatalf("frames of run.skipped %d, frames of a launch %d, queue rows %d", frames, launches, queued)
	}
	log, err := os.ReadFile(home.RunStepLogPath(runID, "when", 1))
	if err != nil || string(log) != "$ echo 0\n[trebi: The match gave false.]\n" {
		t.Fatalf("log of the gate: %q %v", log, err)
	}

	// The report path of the agent makes the same row with reason report.
	agent, err := job.ParseFile(f.agent.Path)
	if err != nil {
		t.Fatal(err)
	}
	wr := job.EvalWhen(context.Background(), &job.WhenYAML{Run: "echo 0", Match: "false"}, f.jobDir, nil)
	f.cp.recordWhenSkip(context.Background(), agent, schedule.Row{WorkspaceID: f.wsID, JobID: f.agent.ID, JobName: "a", Idx: -1}, wr)
	var kind string
	if err := f.st.DB().QueryRow(`SELECT status, COALESCE(end_reason,''), COALESCE(reason,''), kind, COALESCE(harness,'')
		FROM runs WHERE job_id=?`, f.agent.ID).Scan(&status, &end, &reason, &kind, &harness); err != nil {
		t.Fatal(err)
	}
	if status != "skipped" || end != "when" || reason != "report" || kind != "agent" || harness != "fake" {
		t.Fatalf("report run: %s/%s reason=%s kind=%s harness=%s", status, end, reason, kind, harness)
	}
	if f.runCount(t, f.job.ID) != 1 || f.runCount(t, f.agent.ID) != 1 {
		t.Fatal("a fire made more than one run row")
	}
}

func whenFixture(t *testing.T) *whenWorkspace {
	t.Helper()
	dir := t.TempDir()
	home.SetBase(dir)
	t.Setenv("TREBI_HOME", dir)
	t.Setenv("TREBI_FAKE_HARNESS", "1")
	t.Cleanup(func() { home.SetBase("") })
	wsPath := filepath.Join(dir, "ws")
	files := map[string]string{
		"agents/a/AGENT.md": "---\ndescription: A.\nharness: fake\n---\n\nA.\n",
		"agents/a/x/JOB.md": "---\nharness: fake\ntriggers:\n  - every: 1h\n    when:\n      run: echo 0\n      match: event.stdout.includes('1')\n---\n\nGated.\n",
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
	ws, err := cp.Workspaces.Add(ctx, wsPath, "fire-when")
	if err != nil {
		t.Fatal(err)
	}
	row, err := cp.Workspaces.JobByName(ctx, ws.ID, "a/x")
	if err != nil {
		t.Fatal(err)
	}
	agent, err := cp.Workspaces.JobByName(ctx, ws.ID, "a")
	if err != nil {
		t.Fatal(err)
	}
	return &whenWorkspace{cp: cp, st: st, wsID: ws.ID, job: row, agent: agent, jobDir: filepath.Join(wsPath, "agents", "a", "x")}
}

// fire makes the schedule of the job due and runs the schedule tick.
func (w *whenWorkspace) fire(t *testing.T) {
	t.Helper()
	ctx := context.Background()
	j, err := job.ParseFile(w.job.Path)
	if err != nil {
		t.Fatal(err)
	}
	if err := w.cp.Schedule.RecomputeFromJob(ctx, w.wsID, j, time.Time{}); err != nil {
		t.Fatal(err)
	}
	past := time.Now().UTC().Add(-time.Minute).Format(time.RFC3339)
	if _, err := w.st.DB().Exec(`UPDATE schedules SET next_due_at=? WHERE job_id=?`, past, w.job.ID); err != nil {
		t.Fatal(err)
	}
	w.cp.FireDue(ctx)
}

// runCount is the count of the run rows of a job.
func (w *whenWorkspace) runCount(t *testing.T, jobID string) int {
	t.Helper()
	var n int
	if err := w.st.DB().QueryRow(`SELECT COUNT(*) FROM runs WHERE job_id=?`, jobID).Scan(&n); err != nil {
		t.Fatal(err)
	}
	return n
}
