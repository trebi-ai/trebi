package runs_test

import (
	"strings"
	"testing"

	"github.com/trebi-ai/trebi/internal/job"
	"github.com/trebi-ai/trebi/internal/redact"
	"github.com/trebi-ai/trebi/internal/runs"
)

// TestCheckStepFalse: a check step whose match is false ends its row skipped
// and the run skipped. No later step runs, also not one with always().
func TestCheckStepFalse(t *testing.T) {
	svc, st, _ := stepsFixture(t, stepJobs{"demo": stepText(
		"id: look\n    run: echo 0; echo note >&2\n    match: Number(event.stdout) > 0",
		"id: next\n    run: echo hi",
		"id: cleanup\n    run: echo bye\n    if: always()",
	)})
	run := launchSteps(t, svc, "demo")
	done := waitTerminal(t, svc, run.ID)
	if done.Status != runs.StatusSkipped || done.EndReason != runs.EndCheck {
		t.Fatalf("run: status=%s end=%s", done.Status, done.EndReason)
	}
	rows := stepRows(t, svc, run.ID)
	if len(rows) != 1 || rows[0].StepID != "look" || rows[0].Type != job.StepCheck || rows[0].Try != 1 ||
		rows[0].Status != runs.StepSkipped || rows[0].EndReason != runs.StepEndNoMatch || rows[0].Error != "" || rows[0].ExitCode == nil || *rows[0].ExitCode != 0 {
		t.Fatalf("rows: %+v, want one skipped row of the check", rows)
	}
	m := rows[0].Match
	if m == nil || m.Matched || m.Exit != 0 || m.Stdout != "0\n" || m.Stderr != "note\n" || m.Error != "" || m.Command != "echo 0; echo note >&2" {
		t.Fatalf("match: %+v", m)
	}
	if out := stepFile(t, svc, run.ID, "look", false); out != "0" {
		t.Fatalf("printed output of the check: %q", out)
	}
	if lg := stepFile(t, svc, run.ID, "look", true); lg != "note" {
		t.Fatalf("log of the check: %q", lg)
	}
	if n := busCount(t, st, "run.skipped", run.ID); n != 1 {
		t.Fatalf("run.skipped rows: %d", n)
	}
	if busCount(t, st, "run.failed", run.ID) != 0 {
		t.Fatal("a false check is not a failure")
	}
}

// TestCheckStepTrue: a check step whose match is true ends its row ok, and
// the next step runs.
func TestCheckStepTrue(t *testing.T) {
	svc, _, _ := stepsFixture(t, stepJobs{"demo": stepText(
		"id: look\n    run: echo 5\n    match: Number(event.stdout) > 0",
		"id: next\n    run: echo hi",
	)})
	run := launchSteps(t, svc, "demo")
	if done := waitTerminal(t, svc, run.ID); done.Status != runs.StatusComplete || done.EndReason != runs.EndResult {
		t.Fatalf("run: status=%s end=%s", done.Status, done.EndReason)
	}
	rows := stepRows(t, svc, run.ID)
	if len(rows) != 2 || rows[0].StepID != "look" || rows[0].Status != runs.StepOK || rows[0].EndReason != runs.StepEndExit || rows[0].Outputs != nil ||
		rows[0].Match == nil || !rows[0].Match.Matched || rows[0].Match.Stdout != "5\n" {
		t.Fatalf("rows: %+v", rows)
	}
	if out := stepFile(t, svc, run.ID, "next", false); out != "hi" {
		t.Fatalf("printed output of the next step: %q", out)
	}
}

// TestCheckStepRedactsMatch: a secret value of the env of a check step is a
// marker in the match result of its row (D3).
func TestCheckStepRedactsMatch(t *testing.T) {
	svc, _, _ := stepsFixture(t, stepJobs{"demo": stepText(
		`id: look` + "\n    " + `run: 'echo "$TOKEN"'` + "\n    " + `match: event.stdout.length > 0` + "\n    " + `env: {TOKEN: "secret:tok"}`,
	)})
	svc.WithSecrets(&fakeExpander{vals: map[string]string{"tok": "match-value-12345"}})
	run := launchSteps(t, svc, "demo")
	if done := waitTerminal(t, svc, run.ID); done.Status != runs.StatusComplete {
		t.Fatalf("run: status=%s end=%s", done.Status, done.EndReason)
	}
	rows := stepRows(t, svc, run.ID)
	if len(rows) != 1 || rows[0].Match == nil || !rows[0].Match.Matched || rows[0].Match.Stdout != redact.Marker("tok")+"\n" {
		t.Fatalf("rows: %+v", rows)
	}
}

// TestCheckStepExit: allow_exit lists the exits that reach the match. An
// exit that it does not list fails the try, and the retry rule applies.
func TestCheckStepExit(t *testing.T) {
	t.Run("an exit that allow_exit lists", func(t *testing.T) {
		svc, _, _ := stepsFixture(t, stepJobs{"demo": stepText(
			"id: look\n    run: exit 2\n    allow_exit: [2]\n    match: event.exit === 2",
			"id: next\n    run: echo hi",
		)})
		run := launchSteps(t, svc, "demo")
		if done := waitTerminal(t, svc, run.ID); done.Status != runs.StatusComplete {
			t.Fatalf("run: status=%s end=%s", done.Status, done.EndReason)
		}
		rows := stepRows(t, svc, run.ID)
		if len(rows) != 2 || rows[0].Status != runs.StepOK || rows[0].ExitCode == nil || *rows[0].ExitCode != 2 || rows[0].Match == nil || !rows[0].Match.Matched {
			t.Fatalf("rows: %+v", rows)
		}
	})
	t.Run("an exit that allow_exit does not list", func(t *testing.T) {
		svc, _, _ := stepsFixture(t, stepJobs{"demo": stepText(
			"id: look\n    run: exit 2\n    match: 'true'\n    retry: {attempts: 2, delay: 10ms}",
			"id: next\n    run: echo hi",
		)})
		run := launchSteps(t, svc, "demo")
		done := waitTerminal(t, svc, run.ID)
		if done.Status != runs.StatusFailed || done.EndReason != runs.EndStep {
			t.Fatalf("run: status=%s end=%s", done.Status, done.EndReason)
		}
		rows := stepRows(t, svc, run.ID)
		if len(rows) != 2 || rows[0].RetryAt == nil || rows[1].RetryAt != nil {
			t.Fatalf("rows: %+v, want two tries", rows)
		}
		for i, row := range rows {
			if row.StepID != "look" || row.Try != i+1 || row.Status != runs.StepFailed || row.EndReason != runs.StepEndExit || row.Error != "The step failed" ||
				row.ExitCode == nil || *row.ExitCode != 2 || row.Match == nil || row.Match.Exit != 2 || row.Match.Matched {
				t.Fatalf("row %d: %+v", i, row)
			}
		}
	})
}

// TestCheckStepError: a match with an error fails the try with the error, and
// the step gets no other try.
func TestCheckStepError(t *testing.T) {
	svc, _, _ := stepsFixture(t, stepJobs{"demo": stepText(
		"id: look\n    run: echo 0\n    match: nope == 1\n    retry: 3",
		"id: next\n    run: echo hi",
	)})
	run := launchSteps(t, svc, "demo")
	done := waitTerminal(t, svc, run.ID)
	if done.Status != runs.StatusFailed || done.EndReason != runs.EndStep {
		t.Fatalf("run: status=%s end=%s", done.Status, done.EndReason)
	}
	rows := stepRows(t, svc, run.ID)
	if len(rows) != 1 || rows[0].Status != runs.StepFailed || rows[0].EndReason != runs.StepEndMatch || rows[0].RetryAt != nil ||
		!strings.HasPrefix(rows[0].Error, "The check has an error: ") || !strings.Contains(rows[0].Error, "nope") ||
		rows[0].Match == nil || !strings.Contains(rows[0].Match.Error, "nope") {
		t.Fatalf("rows: %+v", rows)
	}
}

// TestCheckStepBypass: a launch with SkipChecks gives each check step a
// skipped row, and the run goes on.
func TestCheckStepBypass(t *testing.T) {
	svc, st, _ := stepsFixture(t, stepJobs{"demo": stepText(
		"id: look\n    run: echo 0\n    match: Number(event.stdout) > 0",
		"id: next\n    run: echo hi",
	)})
	run := launchSteps(t, svc, "demo", func(o *runs.LaunchOpts) { o.SkipChecks = true })
	if done := waitTerminal(t, svc, run.ID); done.Status != runs.StatusComplete || done.EndReason != runs.EndResult {
		t.Fatalf("run: status=%s end=%s", done.Status, done.EndReason)
	}
	rows := stepRows(t, svc, run.ID)
	if len(rows) != 2 || rows[0].StepID != "look" || rows[0].Status != runs.StepSkipped || rows[0].EndReason != runs.StepEndBypass ||
		rows[0].Match != nil || rows[1].StepID != "next" || rows[1].Status != runs.StepOK {
		t.Fatalf("rows: %+v", rows)
	}
	if busCount(t, st, "run.skipped", run.ID) != 0 {
		t.Fatal("a passed check is not a skipped run")
	}
}
