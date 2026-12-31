package runs_test

import (
	"context"
	"strings"
	"testing"

	"github.com/trebi-ai/trebi/internal/job"
	"github.com/trebi-ai/trebi/internal/redact"
	"github.com/trebi-ai/trebi/internal/runs"
)

// TestCheckStepFalse: a check step whose match is false ends its row skipped
// and the run skipped. Of the later steps, only one with always() runs.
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
	if len(rows) != 2 || rows[1].StepID != "cleanup" || rows[1].Status != runs.StepOK || rows[0].StepID != "look" || rows[0].Type != job.StepCheck || rows[0].Try != 1 ||
		rows[0].Status != runs.StepSkipped || rows[0].EndReason != runs.StepEndNoMatch || rows[0].Error != "" || rows[0].ExitCode == nil || *rows[0].ExitCode != 0 {
		t.Fatalf("rows: %+v, want a skipped row of the check and the row of the last step", rows)
	}
	if done.Steps == nil || done.Steps.CheckIndex != 1 || done.Steps.NotNeeded != 1 {
		t.Fatalf("summary: %+v", done.Steps)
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

// TestValueCheckStep: a check with no command reads the values of the steps
// before it. It writes one row and starts no process.
func TestValueCheckStep(t *testing.T) {
	for _, tc := range []struct {
		name, printed, gives, match string
		skipChecks                  bool
		status                      runs.StepStatus
		end                         runs.StepEnd
		summary                     string
		run                         runs.Status
	}{
		{"count above 0", `{"count": 2}`, "2 count", "steps.get.count > 0", false, runs.StepOK, runs.StepEndExit, "count is 2", runs.StatusComplete},
		{"count 0", `{"count": 0}`, "0 count", "steps.get.count > 0", false, runs.StepSkipped, runs.StepEndNoMatch, "count is 0", runs.StatusSkipped},
		{"an empty list", `{"rows": []}`, "0 rows", "steps.get.rows.count > 0", false, runs.StepSkipped, runs.StepEndNoMatch, "count is 0", runs.StatusSkipped},
		{"an error", `{"count": 0}`, "0 count", "steps.get.count.x.y > 0", false, runs.StepFailed, runs.StepEndMatch, "", runs.StatusFailed},
		{"run anyway", `{"count": 0}`, "0 count", "steps.get.count > 0", true, runs.StepSkipped, runs.StepEndBypass, "Passed by Run anyway", runs.StatusComplete},
	} {
		t.Run(tc.name, func(t *testing.T) {
			svc, _, _ := stepsFixture(t, stepJobs{"demo": stepText(
				"id: get\n    run: |\n      echo '"+tc.printed+"'\n    outputs: {count: {type: integer}, rows: {type: list}}",
				"id: look\n    match: "+tc.match,
				"id: work\n    run: echo hi",
			)})
			run := launchSteps(t, svc, "demo", func(o *runs.LaunchOpts) { o.SkipChecks = tc.skipChecks })
			done := waitTerminal(t, svc, run.ID)
			if done.Status != tc.run {
				t.Fatalf("run: status=%s end=%s, want %s", done.Status, done.EndReason, tc.run)
			}
			row := stepRows(t, svc, run.ID)[1]
			if row.Type != job.StepCheck || row.Try != 1 || row.Status != tc.status || row.EndReason != tc.end || row.ExitCode != nil {
				t.Fatalf("row: %+v", row)
			}
			views, err := svc.StepViews(context.Background(), done, 0)
			if err != nil || views[0].Summary != tc.gives || views[1].Summary != tc.summary {
				t.Fatalf("views: %+v, err %v", views, err)
			}
			if want := map[bool]int{true: 2}[tc.run == runs.StatusSkipped]; done.Steps.CheckIndex != want {
				t.Fatalf("summary: %+v, want check index %d", done.Steps, want)
			}
		})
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
