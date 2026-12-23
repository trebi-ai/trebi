package runs_test

import (
	"context"
	"encoding/json"
	"errors"
	"strings"
	"testing"
	"time"

	"github.com/trebi-ai/trebi/internal/runs"
	"github.com/trebi-ai/trebi/internal/store"
)

// TestRetryFrom: a retry from the failed step makes a new run that starts
// with a copy of the rows before it. The failed run does not change.
func TestRetryFrom(t *testing.T) {
	jobs := stepJobs{"demo": retryText(nil, "echo fixed", "echo three")}
	svc, st, _ := stepsFixture(t, jobs)
	prev := stepRun(t, svc, st, "step", "failed")
	next, err := svc.RetryFrom(context.Background(), prev, "two", retryBase(t))
	if err != nil {
		t.Fatal(err)
	}
	done := waitTerminal(t, svc, next.ID)
	if done.Status != runs.StatusComplete || done.EndReason != runs.EndResult {
		t.Fatalf("new run: status=%s end=%s", done.Status, done.EndReason)
	}
	if next.ID == prev.ID || done.Reason != runs.ReasonRetry || done.PreviousRunID != prev.ID || done.FromStep != "two" {
		t.Fatalf("new run %s: reason=%s previous=%q from_step=%q", next.ID, done.Reason, done.PreviousRunID, done.FromStep)
	}
	rows := stepRows(t, svc, next.ID)
	if len(rows) != 3 {
		t.Fatalf("rows: %+v", rows)
	}
	one := rows[0]
	if one.StepID != "one" || one.Status != runs.StepCopied || one.Try != 0 || one.Index != 0 || one.CopiedFrom != prev.ID ||
		one.Outputs["size"] != float64(3) || one.ExitCode == nil || *one.ExitCode != 0 {
		t.Fatalf("copied row: %+v", one)
	}
	// Step three runs only when step one ended well: the copy stands for it.
	for i, want := range []string{"two", "three"} {
		if row := rows[i+1]; row.StepID != want || row.Status != runs.StepOK || row.Try != 1 || row.Index != i+1 || row.CopiedFrom != "" {
			t.Fatalf("row %s: %+v", want, row)
		}
	}
	if out := stepFile(t, svc, next.ID, "two", false); out != "fixed" {
		t.Fatalf("printed output of two: %q", out)
	}
	old := stepRows(t, svc, prev.ID)
	if len(old) != 2 || old[0].Status != runs.StepOK || old[1].Status != runs.StepFailed || old[1].Try != 1 {
		t.Fatalf("rows of the failed run changed: %+v", old)
	}
	if n := busCount(t, st, "run.step.started", next.ID); n != 2 {
		t.Fatalf("run.step.started rows: %d, want one for each step that ran: a copy starts no try", n)
	}
}

// TestRetryFromUsesCurrentFile: the new run runs the steps of the job file
// as it is now, not as the failed run read it.
func TestRetryFromUsesCurrentFile(t *testing.T) {
	jobs := stepJobs{"demo": retryText(nil, "echo fixed", "echo newest")}
	svc, st, _ := stepsFixture(t, jobs)
	prev := stepRun(t, svc, st, "step", "failed")
	next, err := svc.RetryFrom(context.Background(), prev, "two", retryBase(t))
	if err != nil {
		t.Fatal(err)
	}
	waitTerminal(t, svc, next.ID)
	for step, want := range map[string]string{"two": "fixed", "three": "newest"} {
		if out := stepFile(t, svc, next.ID, step, false); out != want {
			t.Fatalf("printed output of %s: %q, want %q", step, out, want)
		}
	}
}

// TestRetryFromErrors: a retry refuses a run that is not a step run, a live
// run, a step that the job does not have, and a step before which a step has
// no result. It makes no run row.
func TestRetryFromErrors(t *testing.T) {
	failed := retryText(nil, "exit 1", "echo three")
	cases := []struct {
		name string
		// file is the job file at the retry.
		file string
		step string
		// runtime makes a run of that runtime in place of the failed step run.
		runtime string
		want    error
		// names is a step id that the error text holds.
		names string
	}{
		{name: "prompt run", file: failed, step: "two", runtime: "cli", want: runs.ErrNotSteps},
		{name: "live run", file: failed, step: "two", runtime: runs.RuntimeSteps, want: runs.ErrRunLive},
		{name: "unknown step", file: failed, step: "nope", want: runs.ErrStepUnknown, names: "nope"},
		{name: "step after the failed step", file: retryText(nil, "echo fixed", "echo three"), step: "three", want: runs.ErrStepNotDone, names: "two"},
		{name: "new step before", file: retryText([]string{"id: zero\n    run: echo zero"}, "echo fixed", "echo three"), step: "two", want: runs.ErrStepNotDone, names: "zero"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			jobs := stepJobs{"demo": failed}
			svc, st, _ := stepsFixture(t, jobs)
			prev := stepRun(t, svc, st, "step", "failed")
			if tc.runtime != "" {
				run, err := svc.Create(context.Background(), runs.CreateOpts{
					WorkspaceID: "ws", JobID: "demo", JobName: "demo", Harness: "fake", Runtime: tc.runtime,
				})
				if err != nil {
					t.Fatal(err)
				}
				if tc.runtime != runs.RuntimeSteps {
					if err := svc.Terminate(context.Background(), run.ID, runs.StatusFailed, runs.EndFailed, nil); err != nil {
						t.Fatal(err)
					}
				}
				prev = run
			}
			jobs["demo"] = tc.file
			var before int
			if err := st.DB().QueryRow(`SELECT COUNT(*) FROM runs`).Scan(&before); err != nil {
				t.Fatal(err)
			}
			_, err := svc.RetryFrom(context.Background(), prev, tc.step, retryBase(t))
			if !errors.Is(err, tc.want) || (tc.names != "" && !strings.Contains(err.Error(), tc.names)) {
				t.Fatalf("err %v, want %v naming %q", err, tc.want, tc.names)
			}
			var after int
			if err := st.DB().QueryRow(`SELECT COUNT(*) FROM runs`).Scan(&after); err != nil {
				t.Fatal(err)
			}
			if after != before {
				t.Fatalf("runs: %d before, %d after", before, after)
			}
		})
	}
}

// TestRetryFromNoFailedStep: an empty step is the step that failed. A run
// that no step failed starts again at its first step when the outputs check
// ended it, and refuses when it failed before a step ran.
func TestRetryFromNoFailedStep(t *testing.T) {
	cases := []struct {
		name, end, rows string
		wantStep        string
		wantErr         error
	}{
		{name: "outputs check ended the run", end: "output", rows: "ok", wantStep: "one"},
		{name: "failed before a step ran", end: "step", rows: "", wantErr: runs.ErrStepUnknown},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			jobs := stepJobs{"demo": retryText(nil, "echo fixed", "echo three")}
			svc, st, _ := stepsFixture(t, jobs)
			prev := stepRun(t, svc, st, tc.end, tc.rows)
			run, err := svc.RetryFrom(context.Background(), prev, "", retryBase(t))
			if !errors.Is(err, tc.wantErr) {
				t.Fatalf("err %v, want %v", err, tc.wantErr)
			}
			if tc.wantErr != nil {
				return
			}
			done := waitTerminal(t, svc, run.ID)
			if done.Status != runs.StatusComplete || done.FromStep != tc.wantStep || done.PreviousRunID != prev.ID || done.Reason != runs.ReasonRetry {
				t.Fatalf("new run: status=%s end=%s from_step=%q previous=%q reason=%s", done.Status, done.EndReason, done.FromStep, done.PreviousRunID, done.Reason)
			}
			if rows := stepRows(t, svc, run.ID); len(rows) != 3 || rows[0].Status != runs.StepOK || rows[0].CopiedFrom != "" {
				t.Fatalf("rows of the new run: %+v, want three steps that ran", rows)
			}
		})
	}
}

// TestHelpRunID: the help run is the run that carries the queue id of the
// failure_routed event. No event, or a help run that did not start, gives
// "".
func TestHelpRunID(t *testing.T) {
	svc, _, _ := stepsFixture(t, stepJobs{})
	ctx := context.Background()
	if id, err := svc.HelpRunID(ctx, "no-run"); err != nil || id != "" {
		t.Fatalf("no event: id=%q err=%v", id, err)
	}
	svc.AddEvent(ctx, "no-run", "failure_routed", "escalation", map[string]string{"queue_id": "q_1", "agent_id": "owner"})
	if id, err := svc.HelpRunID(ctx, "no-run"); err != nil || id != "" {
		t.Fatalf("help run not started: id=%q err=%v", id, err)
	}
	help, err := svc.Create(ctx, runs.CreateOpts{WorkspaceID: "ws", JobID: "demo", JobName: "demo", Harness: "fake", QueueID: "q_1"})
	if err != nil {
		t.Fatal(err)
	}
	if id, err := svc.HelpRunID(ctx, "no-run"); err != nil || id != help.ID {
		t.Fatalf("help run: id=%q err=%v, want %q", id, err, help.ID)
	}
}

// TestFailedRunForQueue is the reverse: the queue id of a help run gives the
// failed run. A prefix of a queue id is no match, and an unknown id gives "".
func TestFailedRunForQueue(t *testing.T) {
	svc, _, _ := stepsFixture(t, stepJobs{})
	ctx := context.Background()
	svc.AddEvent(ctx, "run-failed", "failure_routed", "escalation", map[string]string{"queue_id": "q_1", "agent_id": "owner"})
	svc.AddEvent(ctx, "run-failed-2", "failure_routed", "escalation", map[string]string{"queue_id": "q_12", "agent_id": "owner"})
	for queue, want := range map[string]string{"q_1": "run-failed", "q_12": "run-failed-2", "q_123": "", "q_": "", "": ""} {
		if id, err := svc.FailedRunForQueue(ctx, queue); err != nil || id != want {
			t.Errorf("FailedRunForQueue(%q) = %q, %v, want %q", queue, id, err, want)
		}
	}
}

// retryText is a step job with the steps before, then a step two that runs
// two and a step three that runs three. Step three runs only when step one
// ended well.
func retryText(before []string, two, three string) string {
	return stepText(append(append([]string{}, before...),
		"id: one\n    run: echo one",
		"id: two\n    name: Build\n    run: "+two,
		"id: three\n    run: "+three+"\n    if: 'steps.one.status == \"ok\"'",
	)...)
}

// stepRun adds a step run of the job demo to the store of svc. The run ended
// with the end reason end. Its rows are the ones that rows names: "failed"
// is a step one that ended well with the output size 3 and a step two that
// failed, "ok" is two steps that ended well, "" is no row.
func stepRun(t *testing.T, svc *runs.Service, st *store.Store, end, rows string) *runs.Run {
	t.Helper()
	ctx := context.Background()
	run, err := svc.Create(ctx, runs.CreateOpts{
		WorkspaceID: "ws", JobID: "demo", JobName: "demo", Kind: runs.KindJob, Runtime: runs.RuntimeSteps, Reason: runs.ReasonManual,
	})
	if err != nil {
		t.Fatal(err)
	}
	if err := svc.Terminate(ctx, run.ID, runs.StatusFailed, runs.EndReason(end), nil); err != nil {
		t.Fatal(err)
	}
	run, err = svc.Get(ctx, run.ID)
	if err != nil {
		t.Fatal(err)
	}
	now := time.Now().UTC().Format(time.RFC3339Nano)
	outputs, _ := json.Marshal(map[string]any{"size": 3})
	for i, row := range []struct {
		step, status, outputs string
		exit                  int
	}{{"one", "ok", string(outputs), 0}, {"two", "failed", "", 1}} {
		if rows == "" || (rows == "ok" && row.status == "failed") {
			continue
		}
		if _, err := st.DB().Exec(`INSERT INTO run_steps (run_id, step_id, try, idx, type, status, end_reason, exit_code, started_at,
			ended_at, duration_ms, outputs_json) VALUES (?, ?, 1, ?, 'command', ?, 'exit', ?, ?, ?, 10, ?)`,
			run.ID, row.step, i, row.status, row.exit, now, now, row.outputs); err != nil {
			t.Fatal(err)
		}
	}
	return run
}

// retryBase is the launch options of a retry, as the launcher builds them.
func retryBase(t *testing.T) runs.LaunchOpts {
	t.Helper()
	return runs.LaunchOpts{CreateOpts: runs.CreateOpts{
		WorkspaceID: "ws", JobID: "demo", JobName: "demo", Kind: runs.KindJob, Runtime: runs.RuntimeSteps, WorkingDir: t.TempDir(),
	}}
}
