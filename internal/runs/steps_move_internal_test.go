package runs

import (
	"context"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/trebi-ai/trebi/internal/home"
	"github.com/trebi-ai/trebi/internal/job"
	"github.com/trebi-ai/trebi/internal/storetest"
	"gopkg.in/yaml.v3"
)

// TestNextMove is the decision of the loop from a plan and its rows.
func TestNextMove(t *testing.T) {
	t.Parallel()
	now := time.Date(2026, 6, 1, 12, 0, 0, 0, time.UTC)
	soon, late := now.Add(time.Minute), now.Add(-time.Minute)
	two := job.Step{ID: "b", Run: "echo"}
	retried := job.Step{ID: "a", Run: "echo", Retry: job.Retry{Attempts: 3, Delay: "30s"}}
	cases := []struct {
		name      string
		steps     string
		extra     StepRunPlan
		rows      []RunStep
		want      stepMove
		wantFault bool
		wantNote  string // the first line of the log of the try
	}{
		{"no rows", "- {id: a, run: echo}\n- {id: b, run: echo}\n", StepRunPlan{}, nil,
			stepMove{Kind: moveRun, Step: job.Step{ID: "a"}, Index: 0, Try: 1}, false, ""},
		{"step 1 ok", "- {id: a, run: echo}\n- {id: b, run: echo}\n", StepRunPlan{}, []RunStep{okRow("a", 1)},
			stepMove{Kind: moveRun, Step: two, Index: 1, Try: 1}, false, ""},
		{"retry in the future", "- {id: a, run: echo, retry: {attempts: 3, delay: 30s}}\n", StepRunPlan{}, []RunStep{failedRow("a", 1, &soon)},
			stepMove{Kind: moveWait, At: soon}, false, ""},
		{"retry time passed", "- {id: a, run: echo, retry: {attempts: 3, delay: 30s}}\n", StepRunPlan{}, []RunStep{failedRow("a", 1, &late)},
			stepMove{Kind: moveRun, Step: retried, Index: 0, Try: 2}, false, ""},
		{"failed and stop", "- {id: a, run: echo}\n- {id: b, run: echo}\n- {id: c, run: echo, if: failed()}\n- {id: d, run: echo}\n",
			StepRunPlan{}, []RunStep{failedRow("a", 1, nil)},
			stepMove{Kind: moveRun, Step: job.Step{ID: "c", If: "failed()"}, Index: 2, Try: 1}, false, ""},
		{"failed and continue", "- {id: a, run: echo, on_fail: continue}\n- {id: b, run: echo}\n", StepRunPlan{},
			[]RunStep{failedRow("a", 1, nil)},
			stepMove{Kind: moveRun, Step: two, Index: 1, Try: 1}, false, ""},
		{"the last step failed", "- {id: a, run: echo}\n- {id: b, run: echo}\n", StepRunPlan{},
			[]RunStep{okRow("a", 1), failedRow("b", 1, nil)},
			stepMove{Kind: moveEnd, Status: StatusFailed, End: EndStep}, false, ""},
		{"all ok", "- {id: a, run: echo}\n- {id: b, run: echo}\n", StepRunPlan{}, []RunStep{okRow("a", 1), okRow("b", 1)},
			stepMove{Kind: moveEnd, Status: StatusComplete, End: EndResult}, false, ""},
		{"if false", "- {id: a, run: echo}\n- {id: b, run: echo, if: steps.a.nope == \"x\"}\n", StepRunPlan{},
			[]RunStep{okRow("a", 1)},
			stepMove{Kind: moveSkip, Step: job.Step{ID: "b", If: `steps.a.nope == "x"`}, Index: 1}, false, ""},
		{"if true", "- {id: a, run: echo}\n- {id: b, run: echo, if: steps.a.nope != \"x\"}\n", StepRunPlan{},
			[]RunStep{okRow("a", 1)},
			stepMove{Kind: moveRun, Step: job.Step{ID: "b", If: `steps.a.nope != "x"`}, Index: 1, Try: 1}, false, ""},
		{"check false", "- {id: a, run: pg_isready, match: exit === 0}\n- {id: b, run: echo}\n", StepRunPlan{},
			[]RunStep{stepRow("a", 1, StepFailed, StepEndNoMatch, nil)},
			stepMove{Kind: moveEnd, Status: StatusSkipped, End: EndCheck}, false, ""},
		{"start at a step", "- {id: a, run: echo}\n- {id: b, run: echo}\n", StepRunPlan{StartAt: "b"},
			[]RunStep{{RunID: "run", StepID: "a", Status: StepCopied, EndReason: StepEndExit, CopiedFrom: "old"}},
			stepMove{Kind: moveRun, Step: two, Index: 1, Try: 1}, false, ""},
		{"stop after a step", "- {id: a, run: echo}\n- {id: b, run: echo}\n", StepRunPlan{StopAfter: "a"}, []RunStep{okRow("a", 1)},
			stepMove{Kind: moveEnd, Status: StatusComplete, End: EndResult}, false, ""},
		{"if has an error", "- {id: a, run: echo}\n- {id: b, run: echo, if: steps.a.nope.x == 1}\n", StepRunPlan{}, []RunStep{okRow("a", 1)},
			stepMove{Kind: moveSkip, Step: job.Step{ID: "b", If: "steps.a.nope.x == 1"}, Index: 1}, true, ""},
		// A test runs its last step also when its if: is false. The first
		// line of the log says which the condition was.
		{"a test runs a step whose if: is false", "- {id: a, run: echo}\n- {id: b, run: echo, if: steps.a.nope == \"x\"}\n", StepRunPlan{Test: true, StopAfter: "b"},
			[]RunStep{okRow("a", 1)},
			stepMove{Kind: moveRun, Step: job.Step{ID: "b", If: `steps.a.nope == "x"`}, Index: 1, Try: 1}, false,
			"The condition steps.a.nope == \"x\" is false. The test runs the step anyway."},
		{"a test runs a step whose if: is true", "- {id: a, run: echo}\n- {id: b, run: echo, if: steps.a.nope != \"x\"}\n", StepRunPlan{Test: true, StopAfter: "b"},
			[]RunStep{okRow("a", 1)},
			stepMove{Kind: moveRun, Step: job.Step{ID: "b", If: `steps.a.nope != "x"`}, Index: 1, Try: 1}, false,
			"The condition steps.a.nope != \"x\" is true."},
		{"an earlier step of a test keeps its if:", "- {id: a, run: echo, if: steps.nope == \"x\"}\n- {id: b, run: echo}\n", StepRunPlan{Test: true, StopAfter: "b"},
			nil, stepMove{Kind: moveSkip, Step: job.Step{ID: "a", If: `steps.nope == "x"`}, Index: 0}, false, ""},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			plan := movePlan(t, tc.steps, tc.extra)
			got := nextMove(plan, tc.rows, moveScope(plan, tc.rows, now))
			if got.Kind != tc.want.Kind || got.Step.ID != tc.want.Step.ID || got.Index != tc.want.Index || got.Try != tc.want.Try ||
				got.Status != tc.want.Status || got.End != tc.want.End || !got.At.Equal(tc.want.At) ||
				(got.Fault != "") != tc.wantFault || got.Note != tc.wantNote {
				t.Fatalf("move = %+v, want %+v", got, tc.want)
			}
			if tc.wantFault && !strings.HasPrefix(got.Fault, stepIfText) {
				t.Fatalf("fault = %q, want the text of a step whose condition has an error", got.Fault)
			}
		})
	}
}

// TestNextMoveSkipChecks: a launch with SkipChecks passes each check step
// with a skipped row, and the loop goes on after that row.
func TestNextMoveSkipChecks(t *testing.T) {
	t.Parallel()
	plan := movePlan(t, "- {id: a, run: pg_isready, match: exit === 0}\n- {id: b, run: echo}\n", StepRunPlan{SkipChecks: true})
	now := time.Now()
	m := nextMove(plan, nil, moveScope(plan, nil, now))
	if m.Kind != moveSkip || m.Step.ID != "a" || m.Index != 0 || !m.Bypass || m.Fault != "" {
		t.Fatalf("move = %+v, want the passed check", m)
	}
	rows := []RunStep{stepRow("a", 1, StepSkipped, StepEndBypass, nil)}
	if m = nextMove(plan, rows, moveScope(plan, rows, now)); m.Kind != moveRun || m.Step.ID != "b" || m.Index != 1 || m.Try != 1 {
		t.Fatalf("move after the passed check = %+v", m)
	}
}

// TestNextMoveAfterFailure pins the steps that run after a step fails with
// stop: only a step whose if: reads failed() or always() gets a row, and the
// run ends failed. Each other step after the failure ends with no row.
func TestNextMoveAfterFailure(t *testing.T) {
	t.Parallel()
	plan := movePlan(t, "- {id: a, run: echo}\n- {id: b, run: echo}\n- {id: c, run: echo, if: failed()}\n- {id: d, run: echo, if: always()}\n- {id: e, run: echo}\n", StepRunPlan{})
	now := time.Now()
	rows := []RunStep{failedRow("a", 1, nil)}
	var seen []string
	for {
		m := nextMove(plan, rows, moveScope(plan, rows, now))
		if m.Kind == moveEnd {
			if m.Status != StatusFailed || m.End != EndStep {
				t.Fatalf("end move %+v, want failed/step", m)
			}
			break
		}
		if m.Kind != moveRun {
			t.Fatalf("move %+v, want a run", m)
		}
		seen = append(seen, m.Step.ID)
		rows = append(rows, okRow(m.Step.ID, 1))
	}
	if want := []string{"c", "d"}; !slices.Equal(seen, want) {
		t.Fatalf("steps that ran after the failure: %v, want %v", seen, want)
	}
}

// TestFirstFailedStep: the failed step of a run, for the summary and the
// retry from a step.
func TestFirstFailedStep(t *testing.T) {
	t.Parallel()
	soon := time.Now().Add(time.Minute)
	cases := []struct {
		name string
		rows []RunStep
		want string
	}{
		{"a failed row with no retry", []RunStep{okRow("a", 1), failedRow("b", 1, nil)}, "b"},
		{"a failed row then an ok try", []RunStep{failedRow("a", 1, &soon), okRow("a", 2), okRow("b", 1)}, ""},
		{"a running row", []RunStep{okRow("a", 1), runningRow("b", 1)}, "b"},
		{"none", []RunStep{okRow("a", 1)}, ""},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			id, ok := FirstFailedStep(tc.rows)
			if ok != (tc.want != "") || id != tc.want {
				t.Fatalf("FirstFailedStep = %q %v, want %q", id, ok, tc.want)
			}
		})
	}
}

// TestStepsSummaryPure is the summary of a run from its plan and its rows.
func TestStepsSummaryPure(t *testing.T) {
	t.Parallel()
	plan := movePlan(t, "- {id: a, run: echo}\n- {id: b, name: Build, run: echo}\n- {id: c, run: echo}\n", StepRunPlan{})
	t.Run("a retry of step 2", func(t *testing.T) {
		t.Parallel()
		soon := time.Now().Add(time.Minute)
		sum := stepsSummary(plan, []RunStep{okRow("a", 1), failedRow("b", 1, &soon), runningRow("b", 2)}, StatusRunning)
		if sum.Total != 3 || sum.Done != 1 || sum.CurrentIndex != 2 || sum.CurrentName != "Build" || sum.RetriedName != "Build" || sum.RetriedTry != 2 ||
			sum.FailedStep != "" || sum.NotNeeded != 0 {
			t.Fatalf("summary %+v", sum)
		}
	})
	t.Run("ended by a check", func(t *testing.T) {
		t.Parallel()
		rows := []RunStep{stepRow("a", 1, StepFailed, StepEndNoMatch, nil)}
		sum := stepsSummary(plan, rows, StatusSkipped)
		if sum.Total != 3 || sum.Done != 0 || sum.NotNeeded != 2 || sum.CurrentIndex != 0 || sum.FailedStep != "a" || sum.FailedIndex != 1 {
			t.Fatalf("summary %+v", sum)
		}
	})
	t.Run("a failed step", func(t *testing.T) {
		t.Parallel()
		rows := []RunStep{okRow("a", 1), failedRow("b", 1, nil), okRow("b", 2), failedRow("b", 3, nil)}
		sum := stepsSummary(plan, rows, StatusFailed)
		if sum.Done != 1 || sum.FailedStep != "b" || sum.FailedName != "Build" || sum.FailedIndex != 2 || sum.FailedTries != 3 || sum.NotNeeded != 1 {
			t.Fatalf("summary %+v", sum)
		}
	})
}

// TestJobStepDeadline is the end of the wait of a Job step: the time limit
// of the step, else ten minutes from the start of the try.
func TestJobStepDeadline(t *testing.T) {
	t.Parallel()
	started := time.Date(2026, 6, 1, 12, 0, 0, 0, time.UTC)
	if got := jobStepDeadline(job.Step{ID: "pick", Job: "pick"}, started); !got.Equal(started.Add(10 * time.Minute)) {
		t.Fatalf("the default deadline: %v", got)
	}
	if got := jobStepDeadline(job.Step{ID: "pick", Job: "pick", Timeout: "90s"}, started); !got.Equal(started.Add(90 * time.Second)) {
		t.Fatalf("the deadline of the step: %v", got)
	}
}

// movePlan parses the steps block of a job into a plan. extra sets the other
// that no ok or copied row gives ends the run on its outputs.
func TestStepRunEndOutputs(t *testing.T) {
	dir := t.TempDir()
	home.SetBase(dir)
	t.Cleanup(func() { home.SetBase("") })
	_ = home.EnsureDirs()
	st, err := storetest.OpenPath(filepath.Join(dir, "trebi.db"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = st.Close() })
	svc := New(st, nil, nil)
	ctx := context.Background()
	cases := []struct {
		name  string
		rows  []RunStep
		end   EndReason
		state OutputsState
		value any
	}{
		{"the later step wins", []RunStep{gave(okRow("a", 1), "first"), gave(okRow("b", 1), "second")}, EndResult, OutputsValid, "second"},
		{"a failed try does not give", []RunStep{failedRow("a", 1, nil), gave(okRow("a", 2), "retry"), gave(okRow("b", 1), "later")}, EndResult, OutputsValid, "later"},
		{"a copied row gives", []RunStep{gave(copiedRow("a"), "old")}, EndResult, OutputsValid, "old"},
		{"no row gives it", []RunStep{okRow("a", 1), okRow("b", 1)}, EndOutput, OutputsInvalid, nil},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			run, err := svc.Create(ctx, CreateOpts{
				WorkspaceID: "ws", JobID: "demo", JobName: "demo", Runtime: RuntimeSteps,
				Outputs: job.Outputs{{Name: "title", Type: job.InputString, Required: true}},
			})
			if err != nil {
				t.Fatal(err)
			}
			plan := StepRunPlan{Steps: job.Steps{{ID: "a", Run: "echo"}, {ID: "b", Run: "echo"}}}
			for _, row := range tc.rows {
				row.RunID = run.ID
				if err := svc.insertStep(ctx, row, stepEndedEvent(run, row)); err != nil {
					t.Fatal(err)
				}
			}
			if !newStepRun(svc, run, plan, "token", ToolView{}, nil).act(ctx, stepMove{Kind: moveEnd, Status: StatusComplete, End: EndResult}) {
				t.Fatal("the loop went on")
			}
			got, err := svc.Get(ctx, run.ID)
			if err != nil || got.EndReason != tc.end || got.OutputsState != tc.state || got.Outputs["title"] != tc.value {
				t.Fatalf("run: %s/%s state %s values %v (err %v), want %s/%s %v", got.Status, got.EndReason, got.OutputsState, got.Outputs, err, tc.end, tc.state, tc.value)
			}
		})
	}
}

// keys of the plan.
func movePlan(t *testing.T, steps string, extra StepRunPlan) StepRunPlan {
	t.Helper()
	var list job.Steps
	if err := yaml.Unmarshal([]byte(steps), &list); err != nil {
		t.Fatal(err)
	}
	extra.Steps = list
	return extra
}

// moveScope is the scope of a plan with rows at a fixed time.
func moveScope(plan StepRunPlan, rows []RunStep, now time.Time) stepScope {
	r := stepRun{plan: plan, run: &Run{ID: "run", JobName: "demo", Inputs: map[string]string{}}}
	sc := r.scope(rows)
	sc.Now = now
	return sc
}

// stepRow is a try of a step that started on 1 January 2026.
func stepRow(step string, try int, status StepStatus, end StepEnd, retryAt *time.Time) RunStep {
	at := time.Date(2026, 1, 1, 0, 0, 0, 0, time.UTC)
	row := RunStep{RunID: "run", StepID: step, Try: try, Status: status, EndReason: end, StartedAt: at, RetryAt: retryAt}
	if status != StepRunning {
		row.EndedAt = &at
	}
	return row
}

// okRow is an ok try of a step.
func okRow(step string, try int) RunStep { return stepRow(step, try, StepOK, StepEndExit, nil) }

// failedRow is a failed try of a step. retryAt is nil when the step gets no
// other try.
func failedRow(step string, try int, retryAt *time.Time) RunStep {
	return stepRow(step, try, StepFailed, StepEndExit, retryAt)
}

// runningRow is a try of a step that runs now.
func runningRow(step string, try int) RunStep { return stepRow(step, try, StepRunning, "", nil) }

// gave is a row that gave the output title.
func gave(row RunStep, title string) RunStep {
	row.Outputs = map[string]any{"title": title}
	return row
}

// copiedRow is the row of a step that an earlier run gave.
func copiedRow(step string) RunStep {
	return RunStep{StepID: step, Status: StepCopied, EndReason: StepEndExit, CopiedFrom: "old"}
}

// TestStepRunEndOutputs: the end of a steps run gives the run the outputs of
// its steps. A later step that gives a field wins, and a required output
