package runs_test

import (
	"context"
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/trebi-ai/trebi/internal/launch"
	"github.com/trebi-ai/trebi/internal/runs"
	"github.com/trebi-ai/trebi/internal/store"
)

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
// run, a step that the job does not have, a step before which a step has no
// result, and a step that a Reject holds. It makes no run row.
func TestRetryFromErrors(t *testing.T) {
	failed := retryText(nil, "exit 1", "echo three")
	cases := []struct {
		name string
		// file is the job file at the retry.
		file string
		// live starts a new run, and the retry is of that run.
		live bool
		want error
		// names is a step id that the error text holds.
		names string
	}{
		{name: "live run", file: failed, live: true, want: runs.ErrRunLive},
		{name: "new step before", file: retryText([]string{"id: zero\n    run: echo zero"}, "echo fixed", "echo three"), want: runs.ErrStepNotDone, names: "zero"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			jobs := stepJobs{"demo": failed}
			svc, st, _ := stepsFixture(t, jobs)
			prev := stepRun(t, svc, st, "step", "failed")
			if tc.live {
				run, err := svc.Create(context.Background(), runs.CreateOpts{
					WorkspaceID: "ws", JobID: "demo", JobName: "demo", Harness: "fake", Runtime: runs.RuntimeSteps,
				})
				if err != nil {
					t.Fatal(err)
				}
				prev = run
			}
			jobs["demo"] = tc.file
			var before int
			if err := st.DB().QueryRow(`SELECT COUNT(*) FROM runs`).Scan(&before); err != nil {
				t.Fatal(err)
			}
			_, err := svc.RetryFrom(context.Background(), prev, "two", retryBase(t))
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

// TestRunFailedStep: the summary names the first step that stopped the run,
// not a last step that also failed. A plain retry starts there, or at the
// first step when a check had stopped the run.
func TestRunFailedStep(t *testing.T) {
	last := "id: save\n    run: exit 2\n    if: always()"
	for _, tc := range []struct {
		name   string
		steps  []string
		failed string // the step of the summary
		from   string // the start of the retry
	}{
		{"a failed step and a failed last step", []string{"id: get\n    run: echo hi", "id: work\n    run: exit 1", last}, "work", "work"},
		{"a step that goes on and a failed step", []string{"id: get\n    run: exit 1\n    on_fail: continue", "id: work\n    run: exit 1", last}, "work", "work"},
		{"a false check and a failed last step", []string{"id: get\n    run: echo hi", "id: look\n    match: 1 > 2", last}, "save", "get"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			svc, _, _ := stepsFixture(t, stepJobs{"demo": stepText(tc.steps...)})
			prev := waitTerminal(t, svc, launchSteps(t, svc, "demo").ID)
			if prev.Status != runs.StatusFailed || prev.Steps.FailedStep != tc.failed || prev.Steps.CheckIndex != 0 {
				t.Fatalf("run: %s, summary %+v, want %s", prev.Status, prev.Steps, tc.failed)
			}
			next, err := svc.RetryFrom(context.Background(), prev, "", retryBase(t))
			if err != nil {
				t.Fatal(err)
			}
			if done := waitTerminal(t, svc, next.ID); done.FromStep != tc.from {
				t.Fatalf("the retry starts at %q, want %q", done.FromStep, tc.from)
			}
		})
	}
}

// TestRetryFromCopiesAction: a retry after an action step does not do the
// action again. The status of the copied row is ok.
func TestRetryFromCopiesAction(t *testing.T) {
	dir := t.TempDir()
	fixed := filepath.Join(dir, "fixed")
	p := promptFixture(t, actionSteps(filepath.Join(dir, "ran"), "\n    outputs: {url: {type: string}}",
		"id: b\n    run: test -f "+fixed+" && echo {{ steps.act.url }}\n    if: steps.act.status == \"ok\""), fakeDone, nil)
	act := &stepActions{do: gives(`{"url":"u1"}`)}
	p.wireActions(t, p.svc, act)
	run := launchPrompt(t, p, withChat)
	if done := waitTerminal(t, p.svc, run.ID); done.Status != runs.StatusFailed {
		t.Fatalf("run: %s/%s", done.Status, done.EndReason)
	}
	if err := os.WriteFile(fixed, nil, 0o600); err != nil {
		t.Fatal(err)
	}
	next, err := launch.NewLauncher(p.wss, p.svc).RetryFromStep(context.Background(), run.ID, "")
	if err != nil {
		t.Fatal(err)
	}
	if done := waitTerminal(t, p.svc, next.ID); done.Status != runs.StatusComplete {
		t.Fatalf("new run: %s/%s", done.Status, done.EndReason)
	}
	if out := stepFile(t, p.svc, next.ID, "b", false); out != "u1" {
		t.Fatalf("step b printed %q", out)
	}
	if row := stepOne(t, p.svc, next.ID, "act"); row.Status != runs.StepCopied || len(act.done()) != 1 {
		t.Fatalf("row %+v, %d calls", row, len(act.done()))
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
