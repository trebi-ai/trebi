package runs

import (
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/trebi-ai/trebi/internal/job"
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
			[]RunStep{falseRow("a")},
			stepMove{Kind: moveEnd, Status: StatusSkipped, End: EndCheck}, false, ""},
		{"a step that always runs after a false check", falseCheck, StepRunPlan{}, []RunStep{falseRow("a")},
			stepMove{Kind: moveRun, Step: job.Step{ID: "d"}, Index: 3, Try: 1}, false, ""},
		{"the end after a false check and the last step", falseCheck, StepRunPlan{}, []RunStep{falseRow("a"), okRow("d", 1)},
			stepMove{Kind: moveEnd, Status: StatusSkipped, End: EndCheck}, false, ""},
		{"a last step that fails after a false check", falseCheck, StepRunPlan{}, []RunStep{falseRow("a"), failedRow("d", 1, nil)},
			stepMove{Kind: moveEnd, Status: StatusFailed, End: EndStep}, false, ""},
		{"a false check after a failure", "- {id: x, run: echo}\n- {id: a, match: 'false', if: always()}\n- {id: b, run: echo}\n", StepRunPlan{},
			[]RunStep{failedRow("x", 1, nil), falseRow("a")},
			stepMove{Kind: moveEnd, Status: StatusFailed, End: EndStep}, false, ""},
		{"a run that starts after a false check", falseCheck, StepRunPlan{StartAt: "b"},
			[]RunStep{{RunID: "run", StepID: "a", Status: StepCopied, EndReason: StepEndNoMatch, CopiedFrom: "old"}},
			stepMove{Kind: moveRun, Step: two, Index: 1, Try: 1}, false, ""},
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
		{"a reject that no step reads", askPlan("steps.b.answer == \"x\""), StepRunPlan{}, []RunStep{rejectRow(StepOK)},
			stepMove{Kind: moveEnd, Status: StatusSkipped, End: EndCheck}, false, ""},
		{"a missing answer that counts as reject", askPlan(""), StepRunPlan{}, []RunStep{stepRow("a", 1, StepOK, StepEndNoAnswer, nil)},
			stepMove{Kind: moveEnd, Status: StatusSkipped, End: EndCheck}, false, ""},
		{"a reject passes over a step that does not read it", askPlan(`steps.a.answer == "reject"`), StepRunPlan{}, []RunStep{rejectRow(StepOK)},
			stepMove{Kind: moveRun, Step: job.Step{ID: "c"}, Index: 2, Try: 1}, false, ""},
		{"a reject that only a step after the stop reads", askPlan("always()"), StepRunPlan{StopAfter: "b"}, []RunStep{rejectRow(StepOK)},
			stepMove{Kind: moveEnd, Status: StatusSkipped, End: EndCheck}, false, ""},
		{"a copied reject before the start step", askPlan("always()"), StepRunPlan{StartAt: "b"}, []RunStep{rejectRow(StepCopied)},
			stepMove{Kind: moveRun, Step: job.Step{ID: "c"}, Index: 2, Try: 1}, false, ""},
		{"a test runs its step after a copied reject", askPlan(""), StepRunPlan{Test: true, StartAt: "b", StopAfter: "b"}, []RunStep{rejectRow(StepCopied)},
			stepMove{Kind: moveRun, Step: two, Index: 1, Try: 1}, false, ""},
		{"a reject after a failure", "- {id: x, run: echo}\n- {id: a, ask: Go on, if: always()}\n- {id: b, run: echo}\n", StepRunPlan{},
			[]RunStep{failedRow("x", 1, nil), rejectRow(StepOK)},
			stepMove{Kind: moveEnd, Status: StatusFailed, End: EndStep}, false, ""},
		{"a loop that runs", loopPlan, StepRunPlan{}, []RunStep{stepRow("each", 1, StepRunning, "", nil), okRow("each@1", 1), okRow("c@1", 1)},
			stepMove{Kind: moveRun, Step: job.Step{ID: "each"}, Index: 0, Try: 1}, false, ""},
		{"a loop that failed", loopPlan, StepRunPlan{}, []RunStep{stepRow("each", 1, StepFailed, StepEndItems, nil), failedRow("c@1", 1, nil)},
			stepMove{Kind: moveEnd, Status: StatusFailed, End: EndStep}, false, ""},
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
	sc := r.scope(rows, "")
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

// askPlan is an ask step a, a step b, and a step c with the condition cond.
func askPlan(cond string) string {
	return "- {id: a, ask: Go on}\n- {id: b, run: echo}\n- {id: c, run: echo, if: '" + cond + "'}\n"
}

// rejectRow is the row of the ask step a that a person rejected.
func rejectRow(status StepStatus) RunStep {
	row := stepRow("a", 1, status, StepEndRejected, nil)
	row.Outputs = map[string]any{"answer": job.AnswerReject}
	return row
}

// loopPlan is a loop with one step, and a step after it.
const loopPlan = "- {id: each, for_each: run.events, steps: [{id: c, run: echo}]}\n- {id: b, run: echo}\n"

// falseCheck is a check, a step, a step for a failure and a step that always
// runs.
const falseCheck = "- {id: a, match: 'false'}\n- {id: b, run: echo}\n- {id: c, run: echo, if: failed()}\n- {id: d, run: echo, if: always()}\n"

// falseRow is a check that gave false.
func falseRow(step string) RunStep { return stepRow(step, 1, StepSkipped, StepEndNoMatch, nil) }

// okRow is an ok try of a step.
func okRow(step string, try int) RunStep { return stepRow(step, try, StepOK, StepEndExit, nil) }

// failedRow is a failed try of a step. retryAt is nil when the step gets no
// other try.
func failedRow(step string, try int, retryAt *time.Time) RunStep {
	return stepRow(step, try, StepFailed, StepEndExit, retryAt)
}

// TestStepRunEndOutputs: the end of a steps run gives the run the outputs of
// its steps. A later step that gives a field wins, and a required output
