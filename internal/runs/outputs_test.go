package runs_test

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"

	agentwire "github.com/trebi-ai/agent-wire"

	"github.com/trebi-ai/trebi/internal/job"
	"github.com/trebi-ai/trebi/internal/runs"
	"github.com/trebi-ai/trebi/internal/waittest"
)

// triageOutputs is the outputs contract of the outputs tests.
var triageOutputs = job.Outputs{
	{Name: "severity", Type: job.InputString, Required: true, Enum: []string{"none", "low", "high"}},
	{Name: "title", Type: job.InputString, Required: true},
	{Name: "summary", Type: job.InputString, Required: true},
}

// outputsFixAsk starts the fix prompt of the outputs gate.
const outputsFixAsk = "Your outputs do not match this step."

// allAnswer writes every output of triageOutputs to the answer file.
const allAnswer = `printf '%s' '{"severity":"high","title":"Disk full on db-1","summary":"Fixed it"}' > "$TREBI_FAKE_ANSWER"; `

// waitFix reads the fix prompt from stdin into fix.txt of the working dir,
// line by line, until its last line.
const waitFix = `: > fix.txt
while IFS= read -r l; do printf '%s\n' "$l" >> fix.txt; case "$l" in *"print the completion line again"*) break;; esac; done
`

func TestFakeOutputsOneFix(t *testing.T) {
	svc, _, _ := memoryFixture(t)
	dir := t.TempDir()
	run, err := launchOutputs(svc, dir, triageOutputs, `printf '%s' '{"severity":"low"}' > "$TREBI_FAKE_ANSWER"
echo "$TREBI_RUN_COMPLETE"
`+waitFix+`printf '%s' '{"severity":"low","title":"Disk full on db-1","summary":"Fixed it"}' > "$TREBI_FAKE_ANSWER"
echo "$TREBI_RUN_COMPLETE"`)
	if err != nil {
		t.Fatal(err)
	}
	assertRunComplete(t, run, runs.EndSentinel)
	want := outputsFixAsk + "\n- title: required.\n- summary: required.\n" +
		"Call run.answer again with severity, title and summary. Then print the completion line again: `" +
		runs.CompletionSentinel(run.ID) + "`\n"
	if fix := readRunFile(t, dir, "fix.txt"); fix != want {
		t.Fatalf("fix text = %q\nwant\n%q", fix, want)
	}
	if run.OutputFixes != 1 || run.OutputsState != runs.OutputsValid || run.Outputs["summary"] != "Fixed it" {
		t.Fatalf("run: fixes %d state %s values %v", run.OutputFixes, run.OutputsState, run.Outputs)
	}
	ev := runEvent(t, svc, run.ID, "outputs.fix_requested")
	var d struct {
		Attempt, Values, Message string
	}
	if ev.Kind == "" || json.Unmarshal(ev.Detail, &d) != nil || d.Attempt != "1" || d.Values != `{"severity":"low"}` ||
		d.Message != strings.TrimSuffix(want, "\n") {
		t.Fatalf("outputs.fix_requested = %+v (%s)", ev, ev.Detail)
	}
	kinds := runEventKinds(t, svc, run.ID)
	if kinds["outputs.fix_requested"] != 1 || kinds["outputs.invalid"] != 0 {
		t.Fatalf("outputs events = %v", kinds)
	}
}

func TestFakeOutputsFailAfterFix(t *testing.T) {
	svc, st, _ := memoryFixture(t)
	run, err := launchOutputs(svc, t.TempDir(), triageOutputs, `printf '%s' '{"severity":"low"}' > "$TREBI_FAKE_ANSWER"
echo "$TREBI_RUN_COMPLETE"
while IFS= read -r l; do case "$l" in *"print the completion line again"*) break;; esac; done
echo "$TREBI_RUN_COMPLETE"`)
	if err != nil {
		t.Fatal(err)
	}
	if run.Status != runs.StatusFailed || run.EndReason != runs.EndOutput || run.OutputsState != runs.OutputsInvalid || run.OutputFixes != 1 {
		t.Fatalf("run: %s/%s state %s fixes %d", run.Status, run.EndReason, run.OutputsState, run.OutputFixes)
	}
	kinds := runEventKinds(t, svc, run.ID)
	if kinds["outputs.fix_requested"] != 1 || kinds["outputs.invalid"] != 1 || kinds["outputs.checked"] != 0 {
		t.Fatalf("outputs events = %v", kinds)
	}
	ev := runEvent(t, svc, run.ID, "outputs.invalid")
	var d struct {
		Problems job.FieldProblems
		Values   map[string]any
	}
	if ev.Kind == "" || json.Unmarshal(ev.Detail, &d) != nil || len(d.Problems) != 2 || d.Problems[0].Field != "title" || d.Values["severity"] != "low" {
		t.Fatalf("outputs.invalid = %+v (%s)", ev, ev.Detail)
	}
	// The run alert takes its body from the failure event: it names the fields.
	if reported := reportedReason(t, svc, run.ID); reported != "Outputs do not match: title is required and has no value; summary is required and has no value." {
		t.Fatalf("reported reason = %q", reported)
	}
	if n := busCount(t, st, "outputs.invalid", run.ID); n != 1 {
		t.Fatalf("bus outputs.invalid rows = %d, want 1", n)
	}
}

// store. A run that got its one fix gets no second one.
func TestOutputsFixCountSurvivesReload(t *testing.T) {
	svc, st, _ := memoryFixture(t)
	gate, dir := filepath.Join(t.TempDir(), "go"), t.TempDir()
	launch := make(chan error, 1)
	go func() {
		_, err := launchOutputs(svc, dir, triageOutputs, `while [ ! -f `+gate+` ]; do sleep 0.05; done; echo "$TREBI_RUN_COMPLETE"`)
		launch <- err
	}()
	ctx := context.Background()
	var run *runs.Run
	waittest.Until(t, "the run to start", func() bool {
		list, err := svc.List(ctx, runs.ListOpts{Status: string(runs.StatusRunning), Limit: 10})
		if err == nil && len(list) == 1 {
			run = list[0]
		}
		return run != nil
	})
	if _, err := st.DB().Exec(`UPDATE runs SET output_fixes=1 WHERE id=?`, run.ID); err != nil {
		t.Fatal(err)
	}
	got, err := svc.Get(ctx, run.ID)
	if err != nil {
		t.Fatal(err)
	}
	if got.OutputFixes != 1 {
		t.Fatalf("the count after a reload = %d, want 1", got.OutputFixes)
	}
	if err := os.WriteFile(gate, nil, 0o644); err != nil {
		t.Fatal(err)
	}
	if err := <-launch; err != nil {
		t.Fatal(err)
	}
	got, err = svc.Get(ctx, run.ID)
	if err != nil {
		t.Fatal(err)
	}
	if got.Status != runs.StatusFailed || got.EndReason != runs.EndOutput || got.OutputsState != runs.OutputsInvalid {
		t.Fatalf("run: %s/%s state %s", got.Status, got.EndReason, got.OutputsState)
	}
	if n := runEventKinds(t, svc, run.ID)["outputs.fix_requested"]; n != 0 {
		t.Fatalf("a second fix turn went out: %d", n)
	}
}

func TestCLIOutputsGate(t *testing.T) {
	svc, _, _ := cliFixture(t, agentwire.FakeDriver{Script: `read -r line; echo '{"type":"result","subtype":"success"}'; read -r fix; echo '{"type":"result","subtype":"success"}'`})
	run := launchCLIJob(t, svc, func(o *runs.LaunchOpts) { o.Outputs = triageOutputs })
	done := waitTerminal(t, svc, run.ID)
	if done.Status != runs.StatusFailed || done.EndReason != runs.EndOutput || done.OutputsState != runs.OutputsInvalid || done.OutputFixes != 1 {
		t.Fatalf("run: %s/%s state %s fixes %d", done.Status, done.EndReason, done.OutputsState, done.OutputFixes)
	}
	turns, err := svc.CLITurns(context.Background(), run.ID)
	if err != nil {
		t.Fatal(err)
	}
	want := outputsFixAsk + "\n- no outputs given.\nCall run.answer again with severity, title and summary."
	var fixes []string
	for _, turn := range turns {
		if turn.Role == "user" && turn.Origin == runs.OriginOutputsFix {
			fixes = append(fixes, turn.Text)
		}
	}
	if len(fixes) != 1 || fixes[0] != want {
		t.Fatalf("fix prompts = %q, want one with the text:\n%s", fixes, want)
	}
}

func TestReopenKeepsOutputs(t *testing.T) {
	svc, st, _ := memoryFixture(t)
	ctx := context.Background()
	run := runningOutputs(t, svc, triageOutputs)
	if _, err := svc.Answer(ctx, run.ID, map[string]any{"severity": "low"}); err != nil {
		t.Fatal(err)
	}
	if _, err := st.DB().Exec(`UPDATE runs SET output_fixes=1, outputs_state=? WHERE id=?`, runs.OutputsInvalid, run.ID); err != nil {
		t.Fatal(err)
	}
	if err := svc.Terminate(ctx, run.ID, runs.StatusFailed, runs.EndOutput, nil); err != nil {
		t.Fatal(err)
	}
	next, err := svc.Reopen(ctx, run.ID, runs.CreateOpts{WorkspaceID: "ws", JobID: "demo", JobName: "demo", Reason: runs.ReasonResume})
	if err != nil {
		t.Fatal(err)
	}
	if next.Outputs["severity"] != "low" || next.OutputFixes != 0 || next.OutputsState != runs.OutputsPending {
		t.Fatalf("reopened: values %v fixes %d state %s", next.Outputs, next.OutputFixes, next.OutputsState)
	}
	// A run with valid outputs keeps them valid across its turns.
	valid := runningOutputs(t, svc, triageOutputs)
	if _, err := svc.Answer(ctx, valid.ID, map[string]any{"severity": "low", "title": "Disk full", "summary": "Fixed"}); err != nil {
		t.Fatal(err)
	}
	if err := svc.Terminate(ctx, valid.ID, runs.StatusComplete, runs.EndResult, nil); err != nil {
		t.Fatal(err)
	}
	valid, err = svc.Reopen(ctx, valid.ID, runs.CreateOpts{WorkspaceID: "ws", JobID: "demo", JobName: "demo", Reason: runs.ReasonRequest})
	if err != nil {
		t.Fatal(err)
	}
	if valid.OutputsState != runs.OutputsValid || len(valid.Outputs) != 3 {
		t.Fatalf("reopened valid run: state %s values %v", valid.OutputsState, valid.Outputs)
	}
}

// TestStepsRunJobOutputs: a step run whose job declares an output ends
// complete only with a value that fits. Each step here prints an object with
// the output. A step run whose step gives nothing fails on its outputs.
func TestStepsRunJobOutputs(t *testing.T) {
	// A step prints one object with its output title.
	step := func(id, title string) string {
		return "  - id: " + id + "\n    run: \"echo '{\\\"title\\\":\\\"" + title + "\\\"}'\"\n    outputs: {title: {type: string}}\n"
	}
	svc, st, _ := stepsFixture(t, stepJobs{
		"demo":   "---\nruntime: steps\noutputs: {title: {type: string, required: true}}\nsteps:\n" + step("a", "first") + step("b", "second") + "---\n",
		"orphan": "---\nruntime: steps\noutputs: {title: {type: string, required: true}}\nsteps:\n  - {id: a, run: echo hi}\n---\n",
	})
	ctx := context.Background()
	run := launchSteps(t, svc, "demo")
	done := waitTerminal(t, svc, run.ID)
	gave := false
	for _, row := range stepRows(t, svc, run.ID) {
		gave = gave || row.Outputs["title"] != nil
	}
	switch gave {
	case true:
		// The later step that gives the field wins.
		if done.Status != runs.StatusComplete || done.OutputsState != runs.OutputsValid || done.Outputs["title"] != "second" {
			t.Fatalf("run: %s/%s state %s values %v", done.Status, done.EndReason, done.OutputsState, done.Outputs)
		}
	default:
		// A command step that gives none of its declared outputs leaves the job output empty.
		if done.Status != runs.StatusFailed || done.EndReason != runs.EndOutput || done.OutputsState != runs.OutputsInvalid {
			t.Fatalf("run: %s/%s state %s", done.Status, done.EndReason, done.OutputsState)
		}
		if n := busCount(t, st, "outputs.invalid", run.ID); n != 1 {
			t.Fatalf("bus outputs.invalid rows = %d, want 1", n)
		}
	}
	out, err := svc.Outputs(ctx, run.ID, runs.OutputsQuery{Step: "a"})
	if err != nil || out.Step != "a" || out.Try != 1 || len(out.Fields) != 1 || out.Fields[0].Name != "title" || len(out.Values) > 1 ||
		(out.Values["title"] != nil && out.Values["title"] != "first") {
		t.Fatalf("outputs of step a = %+v (err %v)", out, err)
	}
	out, err = svc.Outputs(ctx, run.ID, runs.OutputsQuery{})
	if err != nil || out.State != done.OutputsState || len(out.Values) != len(done.Outputs) {
		t.Fatalf("outputs of the run = %+v (err %v)", out, err)
	}
	for _, q := range []runs.OutputsQuery{{Step: "nope"}, {Step: "a", Try: 9}} {
		if _, err = svc.Outputs(ctx, run.ID, q); !errors.Is(err, sql.ErrNoRows) {
			t.Fatalf("%+v: err %v, want sql.ErrNoRows", q, err)
		}
	}
	// A job output that no step can give is a save-time issue: the launch stops before a step runs.
	bad := waitTerminal(t, svc, launchSteps(t, svc, "orphan").ID)
	if bad.Status != runs.StatusFailed || bad.EndReason != runs.EndStep {
		t.Fatalf("a job output with no step: %s/%s, want failed/step", bad.Status, bad.EndReason)
	}
}

// runningOutputs is a running run that declares spec and was not launched.
func runningOutputs(t *testing.T, svc *runs.Service, spec job.Outputs) *runs.Run {
	t.Helper()
	run, err := svc.Create(context.Background(), runs.CreateOpts{
		WorkspaceID: "ws", JobID: "demo", JobName: "demo", Kind: runs.KindJob, Harness: "fake", Outputs: spec,
	})
	if err != nil {
		t.Fatal(err)
	}
	return run
}

// launchOutputs launches one fake job run that declares spec and runs script
// in dir.
func launchOutputs(svc *runs.Service, dir string, spec job.Outputs, script string) (*runs.Run, error) {
	run, _, err := svc.CreateAndLaunch(context.Background(), runs.LaunchOpts{
		CreateOpts: runs.CreateOpts{
			WorkspaceID: "ws", JobID: "demo", JobName: "demo", Kind: runs.KindJob, Harness: "fake",
			Reason: runs.ReasonManual, WorkingDir: dir, Outputs: spec,
		},
		Prompt:      "triage the alert",
		FakeCommand: []string{"sh", "-c", script},
	})
	return run, err
}

// readRunFile reads a file of the working dir of a fake run.
func readRunFile(t *testing.T, dir, name string) string {
	t.Helper()
	b, err := os.ReadFile(filepath.Join(dir, name))
	if err != nil {
		t.Fatal(err)
	}
	return string(b)
}

// runEvent gives the first event of kind, or a zero event.
func runEvent(t *testing.T, svc *runs.Service, runID, kind string) runs.RunEvent {
	t.Helper()
	events, err := svc.EventsSince(context.Background(), runID, 0, 200)
	if err != nil {
		t.Fatal(err)
	}
	for _, ev := range events {
		if ev.Kind == kind {
			return ev
		}
	}
	return runs.RunEvent{}
}

// reportedReason gives the message of the last reported failure of a run.
func reportedReason(t *testing.T, svc *runs.Service, runID string) string {
	t.Helper()
	events, err := svc.EventsSince(context.Background(), runID, 0, 200)
	if err != nil {
		t.Fatal(err)
	}
	var msg string
	for _, e := range events {
		var d struct {
			Message, Class string
		}
		if e.Kind == "error" && json.Unmarshal(e.Detail, &d) == nil && d.Class == runs.ClassReported {
			msg = d.Message
		}
	}
	return msg
}

// TestOutputsFixCountSurvivesReload: the count of the fix turns is in the
