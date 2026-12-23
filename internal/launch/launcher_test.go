package launch

import (
	"context"
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/trebi-ai/trebi/internal/hometest"

	"github.com/trebi-ai/trebi/internal/home"
	"github.com/trebi-ai/trebi/internal/runs"
	"github.com/trebi-ai/trebi/internal/stepexec"
	"github.com/trebi-ai/trebi/internal/store"
	"github.com/trebi-ai/trebi/internal/storetest"
	"github.com/trebi-ai/trebi/internal/visor"
	"github.com/trebi-ai/trebi/internal/waittest"
	"github.com/trebi-ai/trebi/internal/workspaces"
)

// TestMain lets the test binary run as the holder of a visor session and as
// the program of one try of a step.
func TestMain(m *testing.M) {
	if code, ok := stepexec.Main(os.Args); ok {
		os.Exit(code)
	}
	if code, ok := visor.Hold(os.Args); ok {
		os.Exit(code)
	}
	hometest.Main(m)
}

// TestLauncherRetryFromStepDefault: a retry with no step starts again at the
// step that failed, and the new run follows the failed run.
func TestLauncherRetryFromStepDefault(t *testing.T) {
	steps := "---\nruntime: steps\nsteps:\n  - id: one\n    run: echo one\n  - id: two\n    run: exit 1\n---\n"
	wss, rs, ws, row, st := launchSetupWithStore(t, steps)
	rs.SetStepSource(wss)
	ctx := context.Background()
	host, err := rs.SessionHost(ctx)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { rs.DetachStepRuns(ctx); rs.CloseCLIRuns(ctx) })
	// A failed run of the job: step one ended well and step two failed.
	j, err := wss.StepJob(ctx, row.ID)
	if err != nil {
		t.Fatal(err)
	}
	plan, err := json.Marshal(runs.StepRunPlan{Steps: j.Steps})
	if err != nil {
		t.Fatal(err)
	}
	now := time.Now().UTC().Format(time.RFC3339Nano)
	db := st.DB()
	if _, err := db.Exec(`INSERT INTO runs (id,workspace_id,job_id,kind,reason,status,end_reason,trace_id,started_at,updated_at,runtime,steps_json)
		VALUES ('01FAILED',?,?,'job','manual','failed','step','t',?,?,'steps',?)`, ws.ID, row.ID, now, now, string(plan)); err != nil {
		t.Fatal(err)
	}
	if _, err := db.Exec(`INSERT INTO run_steps (run_id, step_id, try, idx, type, status, end_reason, exit_code, started_at, ended_at, duration_ms)
		VALUES ('01FAILED','one',1,0,'command','ok','exit',0,?,?,10), ('01FAILED','two',1,1,'command','failed','exit',1,?,?,10)`, now, now, now, now); err != nil {
		t.Fatal(err)
	}
	run, err := NewLauncher(wss, rs).RetryFromStep(ctx, "01FAILED", "")
	if err != nil {
		t.Fatal(err)
	}
	if run.FromStep != "two" || run.PreviousRunID != "01FAILED" || run.Reason != runs.ReasonRetry || run.JobID != row.ID {
		t.Fatalf("retry run %s: from_step=%q previous=%q reason=%s job=%q", run.ID, run.FromStep, run.PreviousRunID, run.Reason, run.JobID)
	}
	// The new run starts with a copy of step one and fails again at step two.
	if done, err := rs.WaitFor(ctx, run.ID, waittest.D(10*time.Second)); err != nil || done.Status != runs.StatusFailed {
		t.Fatalf("retry run: %+v %v", done, err)
	}
	rows, err := rs.RunSteps(ctx, run.ID)
	if err != nil || len(rows) != 2 || rows[0].StepID != "one" || rows[0].Status != runs.StepCopied || rows[0].CopiedFrom != "01FAILED" ||
		rows[1].StepID != "two" || rows[1].Status != runs.StepFailed {
		t.Fatalf("rows of the retry run: %+v %v", rows, err)
	}
	waittest.Until(t, "the holders of the step sessions to exit", func() bool { return visor.HoldersGone(ctx, host) })
}

// TestFreshNewRun: Fresh makes a new run with a new session that follows the
// old run, and leaves the old run as it was.
func TestFreshNewRun(t *testing.T) {
	wss, rs, ws, row := launchSetup(t, "---\nharness: fake\n---\n\nDo work.\n")
	ctx := context.Background()
	prev, err := rs.Create(ctx, runs.CreateOpts{WorkspaceID: ws.ID, JobID: row.ID, JobName: "x", Kind: runs.KindJob, Harness: "fake", SessionID: "sess-1"})
	if err != nil {
		t.Fatal(err)
	}
	if err := rs.Terminate(ctx, prev.ID, runs.StatusExited, runs.EndKill, nil); err != nil {
		t.Fatal(err)
	}
	run, err := NewLauncher(wss, rs).Fresh(ctx, prev.ID, runs.ResumeOpts{Prompt: "start again", Reason: runs.ReasonRequest})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := rs.WaitFor(ctx, run.ID, 10*time.Second); err != nil {
		t.Fatal(err)
	}
	if run.ID == prev.ID || run.PreviousRunID != prev.ID || run.TurnCount != 1 || run.SessionID == "sess-1" {
		t.Fatalf("fresh run %s previous %q turns %d session %q", run.ID, run.PreviousRunID, run.TurnCount, run.SessionID)
	}
	if run.JobID != row.ID {
		t.Fatalf("fresh run job_id %q want %q", run.JobID, row.ID)
	}
	if old, _ := rs.Get(ctx, prev.ID); old.TurnCount != 1 || old.Status != runs.StatusExited {
		t.Fatalf("old run turns %d status %s", old.TurnCount, old.Status)
	}
}

// TestFromRunBatch: a rerun of a batch run gets the same events, and the
// events block when the job prompt has no {{events}}.
func TestFromRunBatch(t *testing.T) {
	vars := map[string]string{"event_count": "2", "events": "- a\n- b", "events_file": "/runs/r1/events.json"}
	cases := []struct{ prompt, want string }{
		{"Sum up.", "Sum up.\n\nNew events (2):\n- a\n- b\nAll events: /runs/r1/events.json"},
		{"Sum up {{event_count}}:\n{{events}}", "Sum up 2:\n- a\n- b"},
	}
	for _, tc := range cases {
		wss, rs, ws, row := launchSetup(t, "---\nharness: fake\n---\n\n"+tc.prompt+"\n")
		prev := &runs.Run{ID: "r1", Workspace: ws.ID, JobID: row.ID, JobName: "x", Kind: runs.KindJob, Trigger: &runs.TriggerCapture{
			Connector: "feed", Vars: vars, Batch: &runs.BatchCapture{Count: 2, EventIDs: []string{"e1", "e2"}},
		}}
		lopts, err := NewLauncher(wss, rs).FromRun(context.Background(), prev, runs.ReasonReplay)
		if err != nil {
			t.Fatal(err)
		}
		if strings.TrimSpace(lopts.Prompt) != tc.want {
			t.Fatalf("prompt=%q want %q", lopts.Prompt, tc.want)
		}
	}
}

// TestFromRunKeepsBackup: a rerun of a run on a backup stays on that harness
// and keeps backup_for.
func TestFromRunKeepsBackup(t *testing.T) {
	wss, rs, ws, row := launchSetup(t, "---\nharness: claude\n---\n\nDo work.\n")
	prev := &runs.Run{ID: "r1", Workspace: ws.ID, JobID: row.ID, JobName: "x", Kind: runs.KindJob, Harness: "codex", BackupFor: "claude"}
	lopts, err := NewLauncher(wss, rs).FromRun(context.Background(), prev, runs.ReasonReplay)
	if err != nil {
		t.Fatal(err)
	}
	if lopts.Harness != "codex" || lopts.BackupFor != "claude" {
		t.Fatalf("harness=%q backup_for=%q", lopts.Harness, lopts.BackupFor)
	}
}

// TestFromRunKeepsFollowUpText: a replay of a follow-up run keeps its text
// in the wake message and keeps the follow-up id.
func TestFromRunKeepsFollowUpText(t *testing.T) {
	wss, rs, ws, row, st := launchSetupWithStore(t, "---\nharness: fake\n---\n\nDo work.\n")
	now := time.Now().UTC().Format("2006-01-02T15:04:05.000000000Z")
	if _, err := st.DB().Exec(`INSERT INTO follow_ups
		(id, workspace_id, agent_id, text, due_at, timezone, if_missed, session, state, source_kind, created_at, updated_at, revision)
		VALUES ('fu_test', ?, ?, 'Check the release.', ?, 'UTC', 'run', 'new', 'done', 'person', ?, ?, 1)`,
		ws.ID, row.ID, now, now, now); err != nil {
		t.Fatal(err)
	}
	prev := &runs.Run{ID: "r1", Workspace: ws.ID, JobID: row.ID, JobName: "x", Kind: runs.KindJob, Reason: runs.ReasonFollowUp, FollowUpID: "fu_test"}
	lopts, err := NewLauncher(wss, rs).FromRun(context.Background(), prev, runs.ReasonReplay)
	if err != nil {
		t.Fatal(err)
	}
	if lopts.FollowUpID != "fu_test" || lopts.Wake == nil || lopts.Wake.Message != "Check the release." {
		t.Fatalf("replay follow-up: id=%q wake=%+v", lopts.FollowUpID, lopts.Wake)
	}
}

// launchSetup opens a store and a workspace with the job x of md.
func launchSetup(t *testing.T, md string) (*workspaces.Service, *runs.Service, *workspaces.Workspace, *workspaces.JobRow) {
	t.Helper()
	wss, rs, ws, row, _ := launchSetupWithStore(t, md)
	return wss, rs, ws, row
}

func launchSetupWithStore(t *testing.T, md string) (*workspaces.Service, *runs.Service, *workspaces.Workspace, *workspaces.JobRow, *store.Store) {
	t.Helper()
	dir := t.TempDir()
	home.SetBase(dir)
	t.Setenv("TREBI_HOME", dir)
	t.Setenv("TREBI_FAKE_HARNESS", "1")
	t.Cleanup(func() { home.SetBase("") })
	st, err := storetest.OpenPath(filepath.Join(dir, "t.db"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = st.Close() })
	wsDir := t.TempDir()
	if err := os.MkdirAll(filepath.Join(wsDir, "x"), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(wsDir, "x", "JOB.md"), []byte(md), 0o644); err != nil {
		t.Fatal(err)
	}
	ctx := context.Background()
	wss := workspaces.New(st)
	ws, err := wss.Add(ctx, wsDir, "fresh-ws")
	if err != nil {
		t.Fatal(err)
	}
	row, err := wss.JobByName(ctx, ws.ID, "/x")
	if err != nil {
		t.Fatal(err)
	}
	return wss, runs.New(st, nil, nil), ws, row, st
}
