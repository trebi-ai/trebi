package runs_test

import (
	"context"
	"encoding/json"
	"maps"
	"os"
	"path/filepath"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	agentwire "github.com/trebi-ai/agent-wire"

	"github.com/trebi-ai/trebi/internal/chains"
	"github.com/trebi-ai/trebi/internal/dispatch"
	"github.com/trebi-ai/trebi/internal/files"
	"github.com/trebi-ai/trebi/internal/home"
	"github.com/trebi-ai/trebi/internal/job"
	"github.com/trebi-ai/trebi/internal/launch"
	"github.com/trebi-ai/trebi/internal/pricing"
	"github.com/trebi-ai/trebi/internal/runs"
	"github.com/trebi-ai/trebi/internal/store"
	"github.com/trebi-ai/trebi/internal/storetest"
	"github.com/trebi-ai/trebi/internal/visor"
	"github.com/trebi-ai/trebi/internal/waittest"
	"github.com/trebi-ai/trebi/internal/workspaces"
)

// Scripts of the fake harness that runs a child of a Prompt step.
const (
	fakeDone = `echo "$TREBI_RUN_COMPLETE"`

	// fakeNoAnswerTwice gives a part of the answer, then nothing after its
	// one fix turn.
	fakeNoAnswerTwice = `printf '%s' '{"severity":"low"}' > "$TREBI_FAKE_ANSWER"
echo "$TREBI_RUN_COMPLETE"
while IFS= read -r l; do case "$l" in *"print the completion line again"*) break;; esac; done
echo "$TREBI_RUN_COMPLETE"
`

	// fakeFailOnce fails on its first run, and ends the next one.
	fakeFailOnce = `if [ -f ran.txt ]; then echo "$TREBI_RUN_COMPLETE"; else touch ran.txt; exit 1; fi`

	// titleAnswer gives only the output title, which is all that ops/pick declares.
	titleAnswer = `printf '%s' '{"title":"Disk full on db-1"}' > "$TREBI_FAKE_ANSWER"; `

	// fakeFailFirstAnswer fails on its first run, and answers on the next one.
	fakeFailFirstAnswer = `if [ -f ran.txt ]; then printf '%s' '{"title":"Disk full on db-1"}' > "$TREBI_FAKE_ANSWER"; else touch ran.txt; exit 1; fi
echo "$TREBI_RUN_COMPLETE"
`

	// triageStep is a Prompt step that declares the outputs of triageOutputs.
	triageStep = "id: triage\n    prompt: Triage the alert.\n    outputs: {severity: {type: string, required: true, enum: [none, low, high]}, title: {type: string, required: true}, summary: {type: string, required: true}}"
)

// promptStack is a runs service on a workspace with the job ops/demo under
// the agent ops. A Prompt step starts its child through the real launcher.
// drv is the fake subprocess driver of a child on the harness claude; nil
// makes each child run the script of the fake harness.
type promptStack struct {
	svc  *runs.Service
	st   *store.Store
	wss  *workspaces.Service
	host visor.Host
	drv  agentwire.Driver
	ws   *workspaces.Workspace
	row  *workspaces.JobRow
	dir  string // the folder of the job
	q    *dispatch.Queue
	// chain is the chain service of the Job steps. It reads the runs through
	// the first service of the stack.
	chain *chains.Service
}

// restart builds the service of the next daemon on the store and the visor
// of the stack.
func (p *promptStack) restart(t *testing.T) *runs.Service {
	t.Helper()
	svc := runs.New(p.st, nil, files.New(files.DefaultMaxBytes))
	p.wire(svc)
	if p.drv != nil {
		svc.SetCLIDriver(p.drv)
	}
	svc.SetSessionHost(p.host)
	t.Cleanup(func() { svc.DetachStepRuns(context.Background()) })
	return svc
}

// wire gives svc the job source and the launcher of the child runs of steps,
// with the queue of a Job step.
func (p *promptStack) wire(svc *runs.Service) {
	svc.SetStepSource(p.wss)
	svc.SetOutputsResolver(p.wss)
	svc.SetStepChildren(launch.NewLauncher(p.wss, svc).WithSteps(p.q, p.chain))
}

// callCalled starts the run of the job jobName as the queue does, and marks
// the queue row launched with it. The harness fake runs the script of the
// fake harness; claude leaves the run to the driver of the stack.
func (p *promptStack) callCalled(t *testing.T, queueID, jobName string, parent *runs.Run, harness string) *runs.Run {
	t.Helper()
	ctx := context.Background()
	row, err := p.wss.JobByName(ctx, p.ws.ID, jobName)
	if err != nil || row == nil {
		t.Fatalf("job %s: %v", jobName, err)
	}
	run, _, err := p.svc.CreateAndLaunch(ctx, runs.LaunchOpts{CreateOpts: runs.CreateOpts{
		WorkspaceID: p.ws.ID, JobID: row.ID, JobName: jobName, Kind: runs.KindJob, Reason: runs.ReasonStep, Harness: harness,
		ParentRunID: parent.ID, ParentStepID: "pick", TraceID: parent.TraceID, Prompt: "Go", WorkingDir: p.dir,
	}})
	if err != nil {
		t.Fatal(err)
	}
	if err := p.q.MarkDone(ctx, queueID, dispatch.ResultLaunched, run.ID); err != nil {
		t.Fatal(err)
	}
	return run
}

// TestPromptStepChildRun: a Prompt step starts a child run of the owner
// agent. The child keeps the kind of a job run, has the role step, names its
// parent and its step, joins the trace of the parent, and takes the outputs
// of the step as its contract.
func TestPromptStepChildRun(t *testing.T) {
	p := promptFixture(t, stepText(triageStep), allAnswer+`echo "$TREBI_RUN_COMPLETE"`, nil)
	ctx := context.Background()
	run := launchPrompt(t, p)
	done := waitTerminal(t, p.svc, run.ID)
	if done.Status != runs.StatusComplete || done.EndReason != runs.EndResult || done.StepCostUSD <= 0 {
		t.Fatalf("run: %s/%s, step cost %v", done.Status, done.EndReason, done.StepCostUSD)
	}
	rows := stepRows(t, p.svc, run.ID)
	if len(rows) != 1 || rows[0].StepID != "triage" || rows[0].Type != job.StepPrompt || rows[0].Status != runs.StepOK ||
		rows[0].EndReason != runs.StepEndExit || rows[0].ExitCode != nil || rows[0].Error != "" || rows[0].Outputs["severity"] != "high" ||
		rows[0].ChildRunID == "" || rows[0].DurationMS < 0 {
		t.Fatalf("rows: %+v", rows)
	}
	child, err := p.svc.Get(ctx, rows[0].ChildRunID)
	if err != nil {
		t.Fatal(err)
	}
	if child.Kind != runs.KindJob || child.Role != runs.RoleStep || child.ParentRunID != run.ID || child.ParentStepID != "triage" ||
		child.TraceID != run.TraceID || child.Reason != runs.ReasonStep || child.JobID != p.row.ID || child.Harness != "fake" ||
		child.OutputsState != runs.OutputsValid || len(child.OutputSpec) != 3 || child.Outputs["severity"] != "high" || child.Workspace != p.ws.ID {
		t.Fatalf("child: %+v", child)
	}
	if attrs := busAttrs(t, p.st, "step.child_started", run.ID); !strings.Contains(attrs, `"step":"triage"`) ||
		!strings.Contains(attrs, `"try":"1"`) || !strings.Contains(attrs, `"child_run_id":"`+child.ID+`"`) {
		t.Fatalf("step.child_started attrs: %s", attrs)
	}
	// The list of the job leaves the child out; the parent query lists it.
	if list, err := p.svc.List(ctx, runs.ListOpts{Job: p.row.ID}); err != nil || len(list) != 1 || list[0].ID != run.ID {
		t.Fatalf("list of the job: %+v %v", list, err)
	}
	if got := children(t, p.svc, run.ID); len(got) != 1 || got[0].ID != child.ID {
		t.Fatalf("children: %+v", got)
	}
}

// TestPromptStepOutputsFlow: the outputs of the child are the outputs of the
// step. The next command step reads them.
func TestPromptStepOutputsFlow(t *testing.T) {
	p := promptFixture(t, stepText(
		triageStep,
		`id: notify`+"\n    "+`run: echo "sev={{ steps.triage.severity }} title={{ steps.triage.title }}"`,
	), allAnswer+`echo "$TREBI_RUN_COMPLETE"`, nil)
	run := launchPrompt(t, p)
	if done := waitTerminal(t, p.svc, run.ID); done.Status != runs.StatusComplete {
		t.Fatalf("run: %s/%s", done.Status, done.EndReason)
	}
	rows := stepRows(t, p.svc, run.ID)
	if len(rows) != 2 || rows[1].StepID != "notify" || rows[1].Status != runs.StepOK {
		t.Fatalf("rows: %+v", rows)
	}
	if out := stepFile(t, p.svc, run.ID, "notify", false); out != `sev=high title=Disk full on db-1` {
		t.Fatalf("the next step read: %q", out)
	}
}

// TestPromptStepOutputFails: a child that gives no valid outputs after its
// one fix turn fails on them. The step fails with output and the run fails.
func TestPromptStepOutputFails(t *testing.T) {
	p := promptFixture(t, stepText(triageStep), fakeNoAnswerTwice, nil)
	run := launchPrompt(t, p)
	done := waitTerminal(t, p.svc, run.ID)
	if done.Status != runs.StatusFailed || done.EndReason != runs.EndStep {
		t.Fatalf("run: %s/%s", done.Status, done.EndReason)
	}
	rows := stepRows(t, p.svc, run.ID)
	if len(rows) != 1 || rows[0].Status != runs.StepFailed || rows[0].EndReason != runs.StepEndOutput || rows[0].RetryAt != nil || rows[0].Outputs != nil ||
		rows[0].Error != "Outputs do not match: title is required and has no value; summary is required and has no value." {
		t.Fatalf("rows: %+v", rows)
	}
	child, err := p.svc.Get(context.Background(), rows[0].ChildRunID)
	if err != nil || child.Status != runs.StatusFailed || child.EndReason != runs.EndOutput || child.OutputFixes != 1 {
		t.Fatalf("child: %s/%s fixes %d (%v)", child.Status, child.EndReason, child.OutputFixes, err)
	}
	if n := busCount(t, p.st, "step.child_started", run.ID); n != 1 {
		t.Fatalf("step.child_started rows: %d, want 1: output gets no retry", n)
	}
}

// TestPromptStepNoOutputs: a Prompt step with no outputs ends well when its
// child ends well, with empty outputs. The child does not take the outputs
// of the job.
func TestPromptStepNoOutputs(t *testing.T) {
	md := "---\nruntime: steps\noutputs: {title: {type: string}}\nsteps:\n" +
		"  - {id: dump, run: \"echo '{\\\"title\\\":\\\"first\\\"}'\", outputs: {title: {type: string}}}\n" +
		"  - id: ask\n    prompt: Say hi.\n---\n"
	p := promptFixture(t, md, fakeDone, nil)
	run := launchPrompt(t, p)
	if done := waitTerminal(t, p.svc, run.ID); done.Status != runs.StatusComplete || done.OutputsState != runs.OutputsValid {
		t.Fatalf("run: %s/%s outputs %s", done.Status, done.EndReason, done.OutputsState)
	}
	rows := stepRows(t, p.svc, run.ID)
	if len(rows) != 2 || rows[1].StepID != "ask" || rows[1].Status != runs.StepOK || len(rows[1].Outputs) != 0 {
		t.Fatalf("rows: %+v", rows)
	}
	child, err := p.svc.Get(context.Background(), rows[1].ChildRunID)
	if err != nil || child.Status != runs.StatusComplete || child.OutputsState != runs.OutputsNone || len(child.OutputSpec) != 0 {
		t.Fatalf("child: %s/%s outputs %s (%v)", child.Status, child.EndReason, child.OutputsState, err)
	}
}

// TestPromptStepChildFailedAttrs: the run.failed frame of a failed child has
// the role step, so the parent run alone alerts.
func TestPromptStepChildFailedAttrs(t *testing.T) {
	p := promptFixture(t, stepText("id: ask\n    prompt: Say hi."), fakeFailOnce, nil)
	run := launchPrompt(t, p)
	if done := waitTerminal(t, p.svc, run.ID); done.Status != runs.StatusFailed {
		t.Fatalf("run: %s/%s", done.Status, done.EndReason)
	}
	rows := stepRows(t, p.svc, run.ID)
	if len(rows) != 1 || rows[0].EndReason != runs.StepEndChild || rows[0].Error != "The prompt run ended: launch." {
		t.Fatalf("rows: %+v", rows)
	}
	if attrs := busAttrs(t, p.st, "run.failed", rows[0].ChildRunID); !strings.Contains(attrs, `"role":"step"`) {
		t.Fatalf("run.failed attrs of the child: %s", attrs)
	}
}

// TestPromptStepKillParent: a kill of the parent while the child runs ends
// the child as killed and the step as killed.
func TestPromptStepKillParent(t *testing.T) {
	p := promptFixture(t, stepText("id: ask\n    harness: claude\n    prompt: Say hi."), fakeDone, agentwire.FakeDriver{Script: cliScript(filepath.Join(t.TempDir(), "go"))})
	run := launchPrompt(t, p)
	child := waitChild(t, p.svc, run.ID, "ask")
	ctx := context.Background()
	if err := p.svc.Kill(ctx, run.ID); err != nil {
		t.Fatal(err)
	}
	done := waitTerminal(t, p.svc, run.ID)
	if done.Status != runs.StatusExited || done.EndReason != runs.EndKill {
		t.Fatalf("run: %s/%s", done.Status, done.EndReason)
	}
	rows := stepRows(t, p.svc, run.ID)
	if len(rows) != 1 || rows[0].Status != runs.StepFailed || rows[0].EndReason != runs.StepEndKill || rows[0].RetryAt != nil || rows[0].ChildRunID != child.ID {
		t.Fatalf("rows: %+v", rows)
	}
	if got, _ := p.svc.Get(ctx, child.ID); got.Status != runs.StatusExited || got.EndReason != runs.EndKill {
		t.Fatalf("child: %s/%s", got.Status, got.EndReason)
	}
}

// TestPromptStepTimeout: the time limit of a step ends its child and fails
// the step with a timeout.
func TestPromptStepTimeout(t *testing.T) {
	p := promptFixture(t, stepText("id: ask\n    harness: claude\n    prompt: Say hi.\n    timeout: 500ms"), fakeDone, agentwire.FakeDriver{Script: cliScript(filepath.Join(t.TempDir(), "go"))})
	run := launchPrompt(t, p)
	child := waitChild(t, p.svc, run.ID, "ask")
	start := time.Now()
	done := waitTerminal(t, p.svc, run.ID)
	if d := time.Since(start); d > waittest.D(5*time.Second) {
		t.Fatalf("the run took %s", d)
	}
	if done.Status != runs.StatusFailed || done.EndReason != runs.EndStep {
		t.Fatalf("run: %s/%s", done.Status, done.EndReason)
	}
	rows := stepRows(t, p.svc, run.ID)
	if len(rows) != 1 || rows[0].Status != runs.StepFailed || rows[0].EndReason != runs.StepEndTimeout || rows[0].RetryAt != nil ||
		rows[0].Error != "The step did not end in its time limit" {
		t.Fatalf("rows: %+v", rows)
	}
	if got, _ := p.svc.Get(context.Background(), child.ID); got.Status != runs.StatusExited || got.EndReason != runs.EndKill {
		t.Fatalf("child: %s/%s", got.Status, got.EndReason)
	}
}

// TestPromptStepRetryNewChild: a failed child gets another try, and each try
// starts a new child.
func TestPromptStepRetryNewChild(t *testing.T) {
	p := promptFixture(t, stepText("id: ask\n    prompt: Say hi.\n    retry: {attempts: 2, delay: 10ms}"), fakeFailOnce, nil)
	run := launchPrompt(t, p)
	if done := waitTerminal(t, p.svc, run.ID); done.Status != runs.StatusComplete {
		t.Fatalf("run: %s/%s", done.Status, done.EndReason)
	}
	rows := stepRows(t, p.svc, run.ID)
	if len(rows) != 2 || rows[0].Try != 1 || rows[0].Status != runs.StepFailed || rows[0].EndReason != runs.StepEndChild || rows[0].RetryAt == nil ||
		rows[1].Try != 2 || rows[1].Status != runs.StepOK || rows[0].ChildRunID == "" || rows[1].ChildRunID == "" || rows[0].ChildRunID == rows[1].ChildRunID {
		t.Fatalf("rows: %+v", rows)
	}
	if got := children(t, p.svc, run.ID); len(got) != 2 {
		t.Fatalf("children: %d, want one for each try", len(got))
	}
	if n := busCount(t, p.st, "step.child_started", run.ID); n != 2 {
		t.Fatalf("step.child_started rows: %d, want 2", n)
	}
}

// TestPromptStepShortChild: a child that ends before the wait starts still
// gives the step its result.
func TestPromptStepShortChild(t *testing.T) {
	p := promptFixture(t, stepText("id: ask\n    harness: claude\n    prompt: Say hi."), fakeDone, agentwire.FakeDriver{Script: cliScript("")})
	run := launchPrompt(t, p)
	done := waitTerminal(t, p.svc, run.ID)
	if done.Status != runs.StatusComplete || done.EndReason != runs.EndResult {
		t.Fatalf("run: %s/%s", done.Status, done.EndReason)
	}
	rows := stepRows(t, p.svc, run.ID)
	if len(rows) != 1 || rows[0].Status != runs.StepOK || rows[0].ChildRunID == "" || rows[0].EndedAt == nil {
		t.Fatalf("rows: %+v", rows)
	}
}

// TestChildEndedAfterRestart: the child ends while no loop waits. The next
// daemon gives the step its result from the child.
func TestChildEndedAfterRestart(t *testing.T) {
	gate := filepath.Join(t.TempDir(), "go")
	p := promptFixture(t, stepText("id: ask\n    harness: claude\n    prompt: Say hi."), fakeDone, agentwire.FakeDriver{Script: cliScript(gate)})
	ctx := context.Background()
	run := launchPrompt(t, p)
	child := waitChild(t, p.svc, run.ID, "ask")
	p.svc.DetachStepRuns(ctx)
	if p.svc.StepRunActive(run.ID) {
		t.Fatal("the loop of the run is still live after the detach")
	}
	// The child ends while its pump still runs and no loop waits.
	if err := os.WriteFile(gate, nil, 0o644); err != nil {
		t.Fatal(err)
	}
	waittest.Until(t, "the child to end", func() bool {
		got, _ := p.svc.Get(ctx, child.ID)
		return got != nil && got.Status.IsTerminal()
	})
	if rows := stepRows(t, p.svc, run.ID); len(rows) != 1 || rows[0].Status != runs.StepRunning {
		t.Fatalf("the row changed while no loop waits: %+v", rows)
	}
	svc2 := p.restart(t)
	svc2.RecoverSteps(ctx)
	done := waitTerminal(t, svc2, run.ID)
	if done.Status != runs.StatusComplete || done.EndReason != runs.EndResult {
		t.Fatalf("run: %s/%s", done.Status, done.EndReason)
	}
	rows := stepRows(t, svc2, run.ID)
	if len(rows) != 1 || rows[0].Status != runs.StepOK || rows[0].ChildRunID != child.ID {
		t.Fatalf("rows: %+v", rows)
	}
}

// TestRecoverPromptRowNoChildID: a running row with no child id gets the
// child that the store has for its try. A row with no child is lost, and
// gets another try when its rule allows it.
func TestRecoverPromptRowNoChildID(t *testing.T) {
	gate := filepath.Join(t.TempDir(), "go")
	p := promptFixture(t, stepText("id: ask\n    harness: claude\n    prompt: Say hi.\n    retry: {attempts: 2, delay: 10ms}"), fakeDone, agentwire.FakeDriver{Script: cliScript(gate)})
	ctx := context.Background()
	run := launchPrompt(t, p)
	child := waitChild(t, p.svc, run.ID, "ask")
	// The daemon stopped between the launch of the child and the write of its id.
	if _, err := p.st.DB().Exec(`UPDATE run_steps SET child_run_id='' WHERE run_id=?`, run.ID); err != nil {
		t.Fatal(err)
	}
	p.svc.DetachStepRuns(ctx)
	p.svc.DetachCLIRuns(ctx)
	svc2 := p.restart(t)
	svc2.RecoverCLI(ctx)
	svc2.RecoverSteps(ctx)
	if rows := stepRows(t, svc2, run.ID); len(rows) != 1 || rows[0].ChildRunID != child.ID || rows[0].Status != runs.StepRunning {
		t.Fatalf("the row was not linked to its child: %+v", rows)
	}
	if err := os.WriteFile(gate, nil, 0o644); err != nil {
		t.Fatal(err)
	}
	done := waitTerminal(t, svc2, run.ID)
	if done.Status != runs.StatusComplete {
		t.Fatalf("run: %s/%s", done.Status, done.EndReason)
	}
	if rows := stepRows(t, svc2, run.ID); len(rows) != 1 || rows[0].Status != runs.StepOK {
		t.Fatalf("rows: %+v", rows)
	}

	// A second run lost its row before its child was made.
	plan, err := svc2.RunStepPlan(ctx, run.ID)
	if err != nil {
		t.Fatal(err)
	}
	lost := insertStepRun(t, p, "01LOSTPROMPT", plan, "prompt")
	rowsAfter := func() []runs.RunStep { return stepRows(t, svc2, lost) }
	svc2.RecoverSteps(ctx)
	if rows := rowsAfter(); len(rows) != 1 || rows[0].Status != runs.StepFailed || rows[0].EndReason != runs.StepEndLost || rows[0].RetryAt == nil {
		t.Fatalf("a row with no child: %+v", rows)
	}
	// The gate is there: the next try ends at once.
	if done := waitTerminal(t, svc2, lost); done.Status != runs.StatusComplete {
		t.Fatalf("the run after the lost row: %s/%s", done.Status, done.EndReason)
	}
	if rows := rowsAfter(); len(rows) != 2 || rows[1].Try != 2 || rows[1].Status != runs.StepOK || rows[1].ChildRunID == "" {
		t.Fatalf("rows after the retry: %+v", rows)
	}
}

// parkGate is a request gate that waits while set.
type parkGate struct{ waiting atomic.Bool }

func (g *parkGate) Name() string { return runs.GateRequest }
func (g *parkGate) Open(context.Context, string) (bool, bool, error) {
	return g.waiting.Load(), false, nil
}
func (g *parkGate) RunEnded(context.Context, string, runs.Status) {}
func (g *parkGate) Claim(context.Context, string) ([]runs.ParkDelivery, error) {
	return nil, nil
}
func (g *parkGate) Settle(context.Context, string, []runs.ParkDelivery, runs.ResumeResult) error {
	return nil
}
func (g *parkGate) Stale(context.Context) ([]string, error)            { return nil, nil }
func (g *parkGate) PromptHint(context.Context, runs.LaunchOpts) string { return "" }

// TestChildEndedParked: a child that parks keeps the step waiting. When the
// child ends through the park, the step takes its result.
func TestChildEndedParked(t *testing.T) {
	p := promptFixture(t, stepText("id: ask\n    harness: claude\n    prompt: Say hi."), fakeDone, agentwire.FakeDriver{Script: cliScript("")})
	gate := &parkGate{}
	gate.waiting.Store(true)
	p.svc.SetParker(runs.NewParker(p.svc, nil, gate))
	ctx := context.Background()
	run := launchPrompt(t, p)
	waitChild(t, p.svc, run.ID, "ask")
	waittest.Until(t, "the child to park", func() bool {
		return len(children(t, p.svc, run.ID)) == 1 && children(t, p.svc, run.ID)[0].Status == runs.StatusParked
	})
	if rows := stepRows(t, p.svc, run.ID); len(rows) != 1 || rows[0].Status != runs.StepRunning {
		t.Fatalf("a parked child ended the step: %+v", rows)
	}
	child := children(t, p.svc, run.ID)[0]
	gate.waiting.Store(false)
	if err := p.svc.Unpark(ctx, child.ID, runs.EndRequestDismissed); err != nil {
		t.Fatal(err)
	}
	done := waitTerminal(t, p.svc, run.ID)
	if done.Status != runs.StatusComplete {
		t.Fatalf("run: %s/%s", done.Status, done.EndReason)
	}
	rows := stepRows(t, p.svc, run.ID)
	if len(rows) != 1 || rows[0].Status != runs.StepOK || rows[0].ChildRunID != child.ID {
		t.Fatalf("rows: %+v", rows)
	}
	if got, _ := p.svc.Get(ctx, child.ID); got.Status != runs.StatusComplete || got.EndReason != runs.EndRequestDismissed {
		t.Fatalf("child: %s/%s", got.Status, got.EndReason)
	}
}

// TestStepCostSum: the cost of the child runs of a steps run is the sum of
// their cost. A child of another role is not in the sum.
func TestStepCostSum(t *testing.T) {
	svc, _, _ := stepsFixture(t, stepJobs{})
	ctx := context.Background()
	parent, err := svc.Create(ctx, runs.CreateOpts{WorkspaceID: "ws", JobID: "demo", JobName: "demo", Runtime: runs.RuntimeSteps})
	if err != nil {
		t.Fatal(err)
	}
	put := func(role string, tokens *pricing.TokenUsage) *runs.Run {
		t.Helper()
		c, err := svc.Create(ctx, runs.CreateOpts{WorkspaceID: "ws", JobID: "demo", JobName: "demo", Harness: "fake",
			Role: role, ParentRunID: parent.ID, ParentStepID: "a"})
		if err != nil {
			t.Fatal(err)
		}
		if err := svc.Terminate(ctx, c.ID, runs.StatusComplete, runs.EndResult, tokens); err != nil {
			t.Fatal(err)
		}
		return c
	}
	put(runs.RoleStep, &pricing.TokenUsage{HarnessUSD: 0.5})
	put(runs.RoleStep, &pricing.TokenUsage{Input: 1_000_000, Model: "claude"}) // the rates give 3.0
	put(runs.RoleTest, &pricing.TokenUsage{HarnessUSD: 9})
	got, err := svc.Get(ctx, parent.ID)
	if err != nil || got.StepCostUSD != 3.5 {
		t.Fatalf("step cost = %v (%v), want 3.5", got.StepCostUSD, err)
	}
	plain, err := svc.Create(ctx, runs.CreateOpts{WorkspaceID: "ws", JobID: "demo", JobName: "demo", Harness: "fake"})
	if err != nil {
		t.Fatal(err)
	}
	if got, _ := svc.Get(ctx, plain.ID); got.StepCostUSD != 0 {
		t.Fatalf("a prompt run has a step cost: %v", got.StepCostUSD)
	}
}

// TestPruneKeepsChildrenWithParent: the child runs of a steps run do not
// count in keep_runs. A pruned parent prunes its children with it.
func TestPruneKeepsChildrenWithParent(t *testing.T) {
	svc, _, _ := stepsFixture(t, stepJobs{})
	ctx := context.Background()
	create := func(o runs.CreateOpts) *runs.Run {
		t.Helper()
		r, err := svc.Create(ctx, o)
		if err != nil {
			t.Fatal(err)
		}
		if err := svc.Terminate(ctx, r.ID, runs.StatusComplete, runs.EndResult, nil); err != nil {
			t.Fatal(err)
		}
		return r
	}
	base := runs.CreateOpts{WorkspaceID: "ws", JobID: "demo", JobName: "demo", Harness: "fake"}
	var parents, kids []*runs.Run
	for i := 0; i < 3; i++ {
		po := base
		po.Runtime = runs.RuntimeSteps
		p := create(po)
		co := base
		co.Role, co.ParentRunID, co.ParentStepID = runs.RoleStep, p.ID, "a"
		parents, kids = append(parents, p), append(kids, create(co))
	}
	pruned := func(r *runs.Run) bool {
		t.Helper()
		got, err := svc.Get(ctx, r.ID)
		if err != nil {
			t.Fatal(err)
		}
		return got.PrunedAt != nil
	}
	// keep_runs 2 keeps the two newest runs and their children.
	if n, err := svc.PruneHistory(ctx, runs.Retention{Default: 2}, time.Now()); err != nil || n != 2 {
		t.Fatalf("pruned %d (%v), want the oldest run and its child", n, err)
	}
	for i, p := range parents {
		if pruned(p) != (i == 0) || pruned(kids[i]) != (i == 0) {
			t.Fatalf("run %d: pruned parent %v, child %v", i, pruned(p), pruned(kids[i]))
		}
	}
	if n, err := svc.PruneHistory(ctx, runs.Retention{Default: 2}, time.Now()); err != nil || n != 0 {
		t.Fatalf("a second pass pruned %d (%v)", n, err)
	}
}

// TestPromptStepChildMemoryGate: the child of a Prompt step gets the
// MEMORY.md of the job. A bad MEMORY.md gets the memory fix, as a job run does.
func TestPromptStepChildMemoryGate(t *testing.T) {
	md := "---\nruntime: steps\nmemory: true\nsteps:\n  - id: triage\n    prompt: Triage the alert in {{ job_dir }}.\n---\n"
	script := fakeWaitFix() + `printf %s "$TREBI_FAKE_PROMPT" > prompt.txt; echo "$TREBI_RUN_COMPLETE"
waitfix
` + fakeWriteMemory(gateValidMemory) + `echo "$TREBI_RUN_COMPLETE"`
	p := promptFixture(t, md, script, nil)
	if err := os.WriteFile(filepath.Join(p.dir, "MEMORY.md"), []byte(brokenMemory), 0o644); err != nil {
		t.Fatal(err)
	}
	run := launchPrompt(t, p)
	done := waitTerminal(t, p.svc, run.ID)
	if done.Status != runs.StatusComplete {
		t.Fatalf("run: %s/%s", done.Status, done.EndReason)
	}
	rows := stepRows(t, p.svc, run.ID)
	if len(rows) != 1 || rows[0].Status != runs.StepOK || rows[0].ChildRunID == "" {
		t.Fatalf("rows: %+v", rows)
	}
	if kinds := runEventKinds(t, p.svc, rows[0].ChildRunID); kinds["memory.fix_requested"] != 1 || kinds["memory.invalid"] != 0 {
		t.Fatalf("memory events of the child = %v", kinds)
	}
	prompt := readRunFile(t, p.dir, "prompt.txt")
	for _, want := range []string{"## Context", "Triage the alert in " + p.dir + "."} {
		if !strings.Contains(prompt, want) {
			t.Fatalf("the prompt of the child lacks %q:\n%s", want, prompt)
		}
	}
	if data, _ := os.ReadFile(filepath.Join(p.dir, "MEMORY.md")); !strings.Contains(string(data), "## Lessons") {
		t.Fatalf("MEMORY.md after the fix:\n%s", data)
	}
}

// TestJobStepOutputsFlow: a Job step queues its called job. When the queue
// links the run, the step takes the outputs of that run, and a later step
// reads them. The called run is a normal run of its own job that names its
// parent.
func TestJobStepOutputsFlow(t *testing.T) {
	p := callFixture(t, `id: tell`+"\n    "+`run: echo "worst={{ steps.pick.title }}"`)
	ctx := context.Background()
	run := launchPrompt(t, p)
	queueID := waitStepQueue(t, p.svc, run.ID, "pick")
	if state, err := p.q.State(ctx, queueID); err != nil || state.Status != dispatch.QueuePending {
		t.Fatalf("the queue row: %+v %v", state, err)
	}
	for _, want := range []string{`"step":"pick"`, `"try":"1"`, `"queue_id":"` + queueID + `"`, `"job":"ops/pick"`, `"owner":"ops"`} {
		if attrs := busAttrs(t, p.st, "step.job_queued", run.ID); !strings.Contains(attrs, want) {
			t.Fatalf("step.job_queued attrs %s lack %s", attrs, want)
		}
	}
	called := p.callCalled(t, queueID, "ops/pick", run, "fake")
	done := waitTerminal(t, p.svc, run.ID)
	if done.Status != runs.StatusComplete || done.EndReason != runs.EndResult {
		t.Fatalf("run: %s/%s", done.Status, done.EndReason)
	}
	rows := stepRows(t, p.svc, run.ID)
	if len(rows) != 2 || rows[0].Type != job.StepJob || rows[0].Status != runs.StepOK || rows[0].EndReason != runs.StepEndExit ||
		rows[0].Error != "" || rows[0].Outputs["title"] != "Disk full on db-1" || rows[0].ChildQueueID != queueID ||
		rows[0].ChildRunID != called.ID || rows[1].Status != runs.StepOK {
		t.Fatalf("rows: %+v", rows)
	}
	if out := stepFile(t, p.svc, run.ID, "tell", false); out != "worst=Disk full on db-1" {
		t.Fatalf("the next step read: %q", out)
	}
	if called.Role != "" || called.ParentRunID != run.ID || called.ParentStepID != "pick" || called.JobID != p.pickRow(t).ID {
		t.Fatalf("the called run: %+v", called)
	}
	if n := busCount(t, p.st, "step.child_started", run.ID); n != 1 {
		t.Fatalf("step.child_started rows: %d, want 1", n)
	}
	if list, err := p.svc.List(ctx, runs.ListOpts{Job: p.pickRow(t).ID}); err != nil || len(list) != 1 || list[0].ID != called.ID {
		t.Fatalf("the called run is in the list of its own job: %+v %v", list, err)
	}
}

// TestJobStepRunsAsOwner: a Job step of a job of the agent ops calls a job
// of the agent b. The queue row names the job of b, and the called run is a
// normal run of that job: it is in the run list of b/pick, and the step takes
// its outputs. The daemon gives that run the kit of b (TestJobStepDaemon).
func TestJobStepRunsAsOwner(t *testing.T) {
	p := promptFixture(t, stepText("id: pick\n    job: b/pick\n    inputs: {count: 3}"), titleAnswer+`echo "$TREBI_RUN_COMPLETE"`, nil,
		map[string]string{
			"agents/b/AGENT.md":    "---\ndescription: B.\nharness: fake\n---\n\nRun.\n",
			"agents/b/pick/JOB.md": pickText,
		})
	ctx := context.Background()
	run := launchPrompt(t, p)
	queueID := waitStepQueue(t, p.svc, run.ID, "pick")
	pick, err := p.wss.JobByName(ctx, p.ws.ID, "b/pick")
	if err != nil {
		t.Fatal(err)
	}
	item, err := p.q.ClaimNext(ctx, pick.ID, dispatch.KindJob, "")
	if err != nil || item == nil || item.ID != queueID || item.JobID != pick.ID || item.JobName != "b/pick" {
		t.Fatalf("the queue row: %+v %v", item, err)
	}
	if attrs := busAttrs(t, p.st, "step.job_queued", run.ID); !strings.Contains(attrs, `"job":"b/pick"`) || !strings.Contains(attrs, `"owner":"b"`) {
		t.Fatalf("step.job_queued attrs %s", attrs)
	}
	called := p.callCalled(t, queueID, "b/pick", run, "fake")
	done := waitTerminal(t, p.svc, run.ID)
	if done.Status != runs.StatusComplete || done.EndReason != runs.EndResult {
		t.Fatalf("run: %s/%s", done.Status, done.EndReason)
	}
	rows := stepRows(t, p.svc, run.ID)
	if len(rows) != 1 || rows[0].Status != runs.StepOK || rows[0].Outputs["title"] != "Disk full on db-1" ||
		rows[0].ChildQueueID != queueID || rows[0].ChildRunID != called.ID {
		t.Fatalf("rows: %+v", rows)
	}
	if called.Role != "" || called.JobID != pick.ID || called.JobName != "b/pick" || called.TraceID != run.TraceID {
		t.Fatalf("the called run: %+v", called)
	}
	if list, err := p.svc.List(ctx, runs.ListOpts{Job: pick.ID}); err != nil || len(list) != 1 || list[0].ID != called.ID {
		t.Fatalf("the run list of b/pick: %+v %v", list, err)
	}
}

// TestJobStepChainStop: a stop of the chain of the workflow ends the called
// run, and the step fails as killed.
func TestJobStepChainStop(t *testing.T) {
	p := promptFixture(t, stepText(callStep), fakeDone, agentwire.FakeDriver{Script: cliScript(filepath.Join(t.TempDir(), "go"))})
	ctx := context.Background()
	run := launchPrompt(t, p)
	called := p.callCalled(t, waitStepQueue(t, p.svc, run.ID, "pick"), "ops/pick", run, "claude")
	waittest.Until(t, "the row to link its called run", func() bool {
		rows := stepRows(t, p.svc, run.ID)
		return len(rows) == 1 && rows[0].ChildRunID == called.ID
	})
	if _, err := p.chain.Stop(ctx, run.TraceID, "user", "Stop."); err != nil {
		t.Fatal(err)
	}
	if done := waitTerminal(t, p.svc, run.ID); !done.Status.IsTerminal() {
		t.Fatalf("the workflow: %s/%s", done.Status, done.EndReason)
	}
	rows := stepRows(t, p.svc, run.ID)
	if len(rows) != 1 || rows[0].Status != runs.StepFailed || rows[0].EndReason != runs.StepEndKill || rows[0].ChildRunID != called.ID {
		t.Fatalf("rows: %+v", rows)
	}
	if got, _ := p.svc.Get(ctx, called.ID); got.Status != runs.StatusExited || got.EndReason != runs.EndKill {
		t.Fatalf("the called run: %s/%s", got.Status, got.EndReason)
	}
}

// TestJobStepCalledRunFails: a called run that gives no valid outputs fails
// on them. The step fails with output and the run fails.
func TestJobStepCalledRunFails(t *testing.T) {
	p := promptFixture(t, stepText(callStep), fakeNoAnswerTwice, nil)
	run := launchPrompt(t, p)
	called := p.callCalled(t, waitStepQueue(t, p.svc, run.ID, "pick"), "ops/pick", run, "fake")
	done := waitTerminal(t, p.svc, run.ID)
	if done.Status != runs.StatusFailed || done.EndReason != runs.EndStep {
		t.Fatalf("run: %s/%s", done.Status, done.EndReason)
	}
	rows := stepRows(t, p.svc, run.ID)
	if len(rows) != 1 || rows[0].Status != runs.StepFailed || rows[0].EndReason != runs.StepEndOutput || rows[0].RetryAt != nil ||
		rows[0].Outputs != nil || rows[0].Error != "Outputs do not match: no outputs given." || rows[0].ChildRunID != called.ID {
		t.Fatalf("rows: %+v", rows)
	}
	if got, _ := p.svc.Get(context.Background(), called.ID); got.Status != runs.StatusFailed || got.EndReason != runs.EndOutput {
		t.Fatalf("the called run: %s/%s", got.Status, got.EndReason)
	}
}

// TestJobStepCalledRunEnds: a called run that fails on its start fails the
// step with child, and the text names the called job. A retry rule gives the
// step another try, which queues the job again and takes its outputs.
func TestJobStepCalledRunEnds(t *testing.T) {
	p := promptFixture(t, stepText(callStep+"\n    retry: {attempts: 2, delay: 10ms}"), fakeFailFirstAnswer, nil)
	ctx := context.Background()
	run := launchPrompt(t, p)
	first := waitStepQueue(t, p.svc, run.ID, "pick")
	p.callCalled(t, first, "ops/pick", run, "fake")
	// The first called run fails on its start; the next one ends.
	second := waitQueueAfter(t, p.svc, run.ID, "pick", 2)
	last := p.callCalled(t, second, "ops/pick", run, "fake")
	done := waitTerminal(t, p.svc, run.ID)
	if done.Status != runs.StatusComplete {
		t.Fatalf("run: %s/%s", done.Status, done.EndReason)
	}
	rows := stepRows(t, p.svc, run.ID)
	if len(rows) != 2 || rows[0].Status != runs.StepFailed || rows[0].EndReason != runs.StepEndChild || rows[0].RetryAt == nil ||
		rows[0].Error != "The called job ended: launch." || rows[1].Try != 2 || rows[1].Status != runs.StepOK || rows[1].ChildRunID != last.ID {
		t.Fatalf("rows: %+v", rows)
	}
	if got, _ := p.svc.Get(ctx, last.ID); got.Outputs["title"] != "Disk full on db-1" {
		t.Fatalf("the called run: %+v", got.Outputs)
	}
}

// TestJobStepTimeoutCancelsQueue: the time limit of a Job step ends the wait
// for a queue row that nobody takes. The row is cancelled and the step fails
// with a timeout.
func TestJobStepTimeoutCancelsQueue(t *testing.T) {
	p := promptFixture(t, stepText(callStep+"\n    timeout: 300ms"), fakeDone, nil)
	ctx := context.Background()
	run := launchPrompt(t, p)
	queueID := waitStepQueue(t, p.svc, run.ID, "pick")
	start := time.Now()
	done := waitTerminal(t, p.svc, run.ID)
	if d := time.Since(start); d > waittest.D(5*time.Second) {
		t.Fatalf("the run took %s", d)
	}
	if done.Status != runs.StatusFailed || done.EndReason != runs.EndStep {
		t.Fatalf("run: %s/%s", done.Status, done.EndReason)
	}
	rows := stepRows(t, p.svc, run.ID)
	if len(rows) != 1 || rows[0].Status != runs.StepFailed || rows[0].EndReason != runs.StepEndTimeout || rows[0].RetryAt != nil ||
		rows[0].Error != "The step did not end in its time limit" || rows[0].ChildRunID != "" {
		t.Fatalf("rows: %+v", rows)
	}
	if state, err := p.q.State(ctx, queueID); err != nil || state.Status != dispatch.QueueDone || state.Result != dispatch.ResultSkipped {
		t.Fatalf("the queue row: %+v %v", state, err)
	}
}

// TestJobStepSkippedRow: a queue row that ends with no run fails the step
// with spawn and the error of the row. A queue row that is gone does the same.
func TestJobStepSkippedRow(t *testing.T) {
	for _, tc := range []struct {
		name, end, want string
	}{
		{"skipped", "skip", "archived"},
		{"dead", "dead", "the job did not start"},
		{"gone", "delete", "the start of the job was lost"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			p := promptFixture(t, stepText(callStep), fakeDone, nil)
			ctx := context.Background()
			run := launchPrompt(t, p)
			queueID := waitStepQueue(t, p.svc, run.ID, "pick")
			var err error
			switch tc.end {
			case "skip":
				err = p.q.Skip(ctx, queueID, "archived")
			case "dead":
				err = p.q.MarkDone(ctx, queueID, dispatch.ResultDead, "")
			default:
				_, err = p.st.DB().Exec(`DELETE FROM event_queue WHERE id=?`, queueID)
			}
			if err != nil {
				t.Fatal(err)
			}
			done := waitTerminal(t, p.svc, run.ID)
			if done.Status != runs.StatusFailed || done.EndReason != runs.EndStep {
				t.Fatalf("run: %s/%s", done.Status, done.EndReason)
			}
			rows := stepRows(t, p.svc, run.ID)
			if len(rows) != 1 || rows[0].Status != runs.StepFailed || rows[0].EndReason != runs.StepEndSpawn || rows[0].RetryAt != nil ||
				rows[0].Error != "The step did not start: "+tc.want || rows[0].ChildQueueID != queueID {
				t.Fatalf("rows: %+v", rows)
			}
			if n := busCount(t, p.st, "step.child_started", run.ID); n != 0 {
				t.Fatalf("step.child_started rows: %d, want 0", n)
			}
		})
	}
}

// TestJobStepRefusedCall: a call that the launcher refuses fails the step
// with spawn and the reason. Nothing is queued.
func TestJobStepRefusedCall(t *testing.T) {
	p := promptFixture(t, stepText(callStep), fakeDone, nil,
		map[string]string{"agents/ops/pick/JOB.md": "---\ndisabled: true\ninputs:\n  count: {type: integer}\n---\n\nGo.\n"})
	run := launchPrompt(t, p)
	done := waitTerminal(t, p.svc, run.ID)
	if done.Status != runs.StatusFailed || done.EndReason != runs.EndStep {
		t.Fatalf("run: %s/%s", done.Status, done.EndReason)
	}
	rows := stepRows(t, p.svc, run.ID)
	if len(rows) != 1 || rows[0].Status != runs.StepFailed || rows[0].EndReason != runs.StepEndSpawn || rows[0].RetryAt != nil ||
		rows[0].Error != "The step did not start: job ops/pick is paused" || rows[0].ChildQueueID != "" {
		t.Fatalf("rows: %+v", rows)
	}
	if list, err := p.q.List(context.Background(), dispatch.ListOpts{}); err != nil || len(list) != 0 {
		t.Fatalf("queue rows: %+v %v", list, err)
	}
}

// TestJobStepReconcileQueued: the daemon stops while a Job step waits for
// its queue row, before it wrote the id of that row. The called run ends
// while no loop waits. The next daemon finds the queue row of the try and
// gives the step its result. A row with no queue row starts its try again.
func TestJobStepReconcileQueued(t *testing.T) {
	p := callFixture(t)
	ctx := context.Background()
	run := launchPrompt(t, p)
	queueID := waitStepQueue(t, p.svc, run.ID, "pick")
	p.svc.DetachStepRuns(ctx)
	// The daemon stopped between the enqueue and the write of the queue row id.
	if _, err := p.st.DB().Exec(`UPDATE run_steps SET child_queue_id='' WHERE run_id=?`, run.ID); err != nil {
		t.Fatal(err)
	}
	called := p.callCalled(t, queueID, "ops/pick", run, "fake")
	svc2 := p.restart(t)
	svc2.RecoverSteps(ctx)
	done := waitTerminal(t, svc2, run.ID)
	if done.Status != runs.StatusComplete || done.EndReason != runs.EndResult {
		t.Fatalf("run: %s/%s", done.Status, done.EndReason)
	}
	rows := stepRows(t, svc2, run.ID)
	if len(rows) != 1 || rows[0].Status != runs.StepOK || rows[0].ChildQueueID != queueID || rows[0].ChildRunID != called.ID ||
		rows[0].Outputs["title"] != "Disk full on db-1" {
		t.Fatalf("rows: %+v", rows)
	}

	// A second run lost its row before its enqueue. With no queue row and no
	// try left, the try is lost and the run fails.
	plan, err := svc2.RunStepPlan(ctx, run.ID)
	if err != nil {
		t.Fatal(err)
	}
	lost := insertStepRun(t, p, "01LOSTJOBSTEP0000000000000", plan, "job")
	svc2.RecoverSteps(ctx)
	if rows := stepRows(t, svc2, lost); len(rows) != 1 || rows[0].Status != runs.StepFailed || rows[0].EndReason != runs.StepEndLost || rows[0].RetryAt != nil ||
		rows[0].Error != "Trebi restarted and this step did not finish" {
		t.Fatalf("a row with no queue row: %+v", rows)
	}
	if done := waitTerminal(t, svc2, lost); done.Status != runs.StatusFailed || done.EndReason != runs.EndStep {
		t.Fatalf("the run after the lost row: %s/%s", done.Status, done.EndReason)
	}
}

// TestJobStepReconcileLinked: the daemon stops after the queue linked the
// called run and that run is still live. The next daemon follows the run
// again and gives the step its result when it ends. A called job with no
// outputs gives the step none.
func TestJobStepReconcileLinked(t *testing.T) {
	gate := filepath.Join(t.TempDir(), "go")
	p := promptFixture(t, stepText(callStep), fakeDone, agentwire.FakeDriver{Script: cliScript(gate)},
		map[string]string{"agents/ops/pick/JOB.md": "---\ninputs:\n  count: {type: integer}\n---\n\nPick.\n"})
	ctx := context.Background()
	run := launchPrompt(t, p)
	queueID := waitStepQueue(t, p.svc, run.ID, "pick")
	called := p.callCalled(t, queueID, "ops/pick", run, "claude")
	waittest.Until(t, "the row to link its called run", func() bool {
		rows := stepRows(t, p.svc, run.ID)
		return len(rows) == 1 && rows[0].ChildRunID == called.ID
	})
	p.svc.DetachStepRuns(ctx)
	p.svc.DetachCLIRuns(ctx)
	svc2 := p.restart(t)
	svc2.RecoverCLI(ctx)
	svc2.RecoverSteps(ctx)
	if rows := stepRows(t, svc2, run.ID); len(rows) != 1 || rows[0].Status != runs.StepRunning || rows[0].ChildRunID != called.ID {
		t.Fatalf("the row changed while no loop waits: %+v", rows)
	}
	if err := os.WriteFile(gate, nil, 0o644); err != nil {
		t.Fatal(err)
	}
	done := waitTerminal(t, svc2, run.ID)
	if done.Status != runs.StatusComplete || done.EndReason != runs.EndResult {
		t.Fatalf("run: %s/%s", done.Status, done.EndReason)
	}
	if rows := stepRows(t, svc2, run.ID); len(rows) != 1 || rows[0].Status != runs.StepOK || rows[0].ChildRunID != called.ID ||
		rows[0].ChildQueueID != queueID || len(rows[0].Outputs) != 0 {
		t.Fatalf("rows: %+v", rows)
	}
}

// TestJobStepStopCancelsQueue: a kill of the workflow while its Job step
// waits for the queue cancels the queue row and ends the step as killed.
func TestJobStepStopCancelsQueue(t *testing.T) {
	p := promptFixture(t, stepText(callStep), fakeDone, nil)
	ctx := context.Background()
	run := launchPrompt(t, p)
	queueID := waitStepQueue(t, p.svc, run.ID, "pick")
	if err := p.svc.Kill(ctx, run.ID); err != nil {
		t.Fatal(err)
	}
	done := waitTerminal(t, p.svc, run.ID)
	if done.Status != runs.StatusExited || done.EndReason != runs.EndKill {
		t.Fatalf("run: %s/%s", done.Status, done.EndReason)
	}
	rows := stepRows(t, p.svc, run.ID)
	if len(rows) != 1 || rows[0].Status != runs.StepFailed || rows[0].EndReason != runs.StepEndKill || rows[0].ChildRunID != "" {
		t.Fatalf("rows: %+v", rows)
	}
	if state, err := p.q.State(ctx, queueID); err != nil || state.Status != dispatch.QueueDone || state.Result != dispatch.ResultSkipped {
		t.Fatalf("the queue row: %+v %v", state, err)
	}
}

// TestLaunchStepsBrokenCaller: the called job drops an output that the
// workflow reads. A launch of the workflow fails before its first step with
// the issue text.
func TestLaunchStepsBrokenCaller(t *testing.T) {
	md := stepText(callStep, `id: tell`+"\n    "+`run: echo "{{ steps.pick.title }}"`)
	p := promptFixture(t, md, fakeDone, nil, map[string]string{"agents/ops/pick/JOB.md": "---\ninputs:\n  count: {type: integer}\n---\n\nPick.\n"})
	ctx := context.Background()
	run, _, err := p.svc.CreateAndLaunch(ctx, runs.LaunchOpts{CreateOpts: runs.CreateOpts{
		WorkspaceID: p.ws.ID, JobID: p.row.ID, JobName: "ops/demo", Kind: runs.KindJob,
		Runtime: runs.RuntimeSteps, Reason: runs.ReasonManual, WorkingDir: t.TempDir(),
	}})
	if err != nil || run.Status != runs.StatusFailed || run.EndReason != runs.EndStep {
		t.Fatalf("run: %+v %v", run, err)
	}
	if rows := stepRows(t, p.svc, run.ID); len(rows) != 0 {
		t.Fatalf("a step ran: %+v", rows)
	}
	if got := launchError(t, p.st, run.ID); got != "ops/pick gives no output title." {
		t.Fatalf("the error of the launch: %q", got)
	}
	if list, err := p.q.List(ctx, dispatch.ListOpts{}); err != nil || len(list) != 0 {
		t.Fatalf("queue rows: %+v %v", list, err)
	}
}

// callFixture is the stack of a Job step: the workflow ops/demo calls the
// job ops/pick after the steps before, and the fake harness answers it.
func callFixture(t *testing.T, steps ...string) *promptStack {
	t.Helper()
	return promptFixture(t, stepText(append([]string{callStep}, steps...)...), titleAnswer+`echo "$TREBI_RUN_COMPLETE"`, nil)
}

// pickText is the job ops/pick that the Job steps of the tests call: it
// takes the input count and gives the output title.
const pickText = "---\ninputs:\n  count: {type: integer}\noutputs: {title: {type: string, required: true}}\n---\n\nPick the worst of {{count}} errors.\n"

// callStep is a Job step pick that calls the job pick of the same agent.
const callStep = "id: pick\n    job: pick\n    inputs: {count: 3}"

// promptFixture builds the stack with the job ops/demo of md and the job
// ops/pick. cmd is the script of the fake harness. files are more files of
// the workspace folder by path from its root; a file of the job ops/pick
// replaces that job.
func promptFixture(t *testing.T, md, cmd string, drv agentwire.Driver, more ...map[string]string) *promptStack {
	t.Helper()
	dir := t.TempDir()
	home.SetBase(dir)
	t.Setenv("TREBI_HOME", dir)
	t.Setenv("TREBI_FAKE_HARNESS_CMD", cmd)
	t.Cleanup(func() { home.SetBase("") })
	wsDir := filepath.Join(dir, "ws")
	jobDir := filepath.Join(wsDir, "agents", "ops", "demo")
	wsFiles := map[string]string{"agents/ops/pick/JOB.md": pickText}
	for _, extra := range more {
		maps.Copy(wsFiles, extra)
	}
	write := func(path, body string, mode os.FileMode) {
		t.Helper()
		if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(path, []byte(body), mode); err != nil {
			t.Fatal(err)
		}
	}
	write(filepath.Join(dir, "config.yaml"), "tools:\n  claude: {enabled: true}\n", 0o755)
	write(filepath.Join(dir, "bin", "claude"), "#!/bin/sh\nexit 0\n", 0o755)
	write(filepath.Join(wsDir, "agents", "ops", "AGENT.md"), "---\ndescription: Test agent.\nharness: fake\n---\n\nRun.\n", 0o755)
	write(filepath.Join(jobDir, "JOB.md"), md, 0o755)
	for rel, body := range wsFiles {
		write(filepath.Join(wsDir, filepath.FromSlash(rel)), body, 0o755)
	}
	t.Setenv("PATH", filepath.Join(dir, "bin")+string(os.PathListSeparator)+os.Getenv("PATH"))
	st, err := storetest.OpenPath(filepath.Join(dir, "r.db"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = st.Close() })
	p := &promptStack{st: st, wss: workspaces.New(st), dir: jobDir, drv: drv, q: dispatch.NewQueue(st)}
	p.svc = runs.New(st, nil, files.New(files.DefaultMaxBytes))
	// The chain service reads the runs through the first service of the stack.
	p.chain = chains.NewService(st, p.wss, nil, p.svc, nil, nil)
	p.wire(p.svc)
	if drv != nil {
		p.svc.SetCLIDriver(drv)
	}
	ctx := context.Background()
	if p.ws, err = p.wss.Add(ctx, wsDir, "prompt-ws"); err != nil {
		t.Fatal(err)
	}
	if err := p.wss.RebuildIndex(ctx, p.ws); err != nil {
		t.Fatal(err)
	}
	if p.row, err = p.wss.JobByName(ctx, p.ws.ID, "ops/demo"); err != nil || p.row == nil {
		t.Fatalf("job ops/demo: %v", err)
	}
	if p.host, err = p.svc.SessionHost(ctx); err != nil {
		t.Fatal(err)
	}
	// The holders of the sessions of the visor must be gone before the visor
	// and the home of the test go.
	t.Cleanup(func() {
		p.svc.DetachStepRuns(ctx)
		waittest.Until(t, "the holders of the sessions to exit", func() bool { return visor.HoldersGone(ctx, p.host) })
		p.svc.CloseCLIRuns(ctx)
	})
	return p
}

// launchPrompt starts a step run of the job of the stack.
func launchPrompt(t *testing.T, p *promptStack, opts ...func(*runs.LaunchOpts)) *runs.Run {
	t.Helper()
	lopts := runs.LaunchOpts{CreateOpts: runs.CreateOpts{
		WorkspaceID: p.ws.ID, JobID: p.row.ID, JobName: "ops/demo", Kind: runs.KindJob,
		Runtime: runs.RuntimeSteps, Reason: runs.ReasonManual, WorkingDir: t.TempDir(),
	}}
	for _, fn := range opts {
		fn(&lopts)
	}
	run, outcome, err := p.svc.CreateAndLaunch(context.Background(), lopts)
	if err != nil {
		t.Fatal(err)
	}
	if outcome != "" {
		t.Fatalf("overlap outcome %q, want none", outcome)
	}
	return run
}

// pickRow gives the index row of the job ops/pick.
func (p *promptStack) pickRow(t *testing.T) *workspaces.JobRow {
	t.Helper()
	row, err := p.wss.JobByName(context.Background(), p.ws.ID, "ops/pick")
	if err != nil || row == nil {
		t.Fatalf("job ops/pick: %v", err)
	}
	return row
}

// waitStepQueue waits until the newest row of a Job step has its queue row.
func waitStepQueue(t *testing.T, svc *runs.Service, runID, stepID string) string {
	t.Helper()
	var id string
	waittest.Until(t, "the queue row of step "+stepID, func() bool {
		rows := stepRows(t, svc, runID)
		if len(rows) == 0 || rows[len(rows)-1].ChildQueueID == "" {
			return false
		}
		id = rows[len(rows)-1].ChildQueueID
		return true
	})
	return id
}

// waitQueueAfter waits until the try of a Job step is at least try and gives
// the queue row of the newest try.
func waitQueueAfter(t *testing.T, svc *runs.Service, runID, stepID string, try int) string {
	t.Helper()
	var id string
	waittest.Until(t, "the queue row of the second try", func() bool {
		rows := stepRows(t, svc, runID)
		if len(rows) < try || rows[len(rows)-1].Try < try || rows[len(rows)-1].ChildQueueID == "" {
			return false
		}
		id = rows[len(rows)-1].ChildQueueID
		return true
	})
	return id
}

// launchError gives the message of the error event of the launch of a run.
func launchError(t *testing.T, st *store.Store, runID string) string {
	t.Helper()
	var raw string
	if err := st.DB().QueryRow(`SELECT detail_json FROM run_events WHERE run_id=? AND kind='error'`, runID).Scan(&raw); err != nil {
		t.Fatal(err)
	}
	var detail struct {
		Message string `json:"message"`
	}
	if err := json.Unmarshal([]byte(raw), &detail); err != nil {
		t.Fatal(err)
	}
	return detail.Message
}

// children lists the child runs of a run.
func children(t *testing.T, svc *runs.Service, parentID string) []*runs.Run {
	t.Helper()
	list, err := svc.List(context.Background(), runs.ListOpts{ParentRunID: parentID, Limit: 50})
	if err != nil {
		t.Fatal(err)
	}
	return list
}

// waitChild waits until the newest row of a Prompt step has its child run.
func waitChild(t *testing.T, svc *runs.Service, runID, stepID string) *runs.Run {
	t.Helper()
	var child *runs.Run
	waittest.Until(t, "the child of step "+stepID, func() bool {
		rows := stepRows(t, svc, runID)
		if len(rows) == 0 || rows[len(rows)-1].ChildRunID == "" {
			return false
		}
		child, _ = svc.Get(context.Background(), rows[len(rows)-1].ChildRunID)
		return child != nil
	})
	return child
}

// busAttrs gives the attrs of the newest bus row of a topic.
func busAttrs(t *testing.T, st *store.Store, topic, id string) string {
	t.Helper()
	var attrs string
	if err := st.DB().QueryRow(`SELECT attrs_json FROM event_log WHERE topic=? AND entity_id=? ORDER BY seq DESC LIMIT 1`, topic, id).Scan(&attrs); err != nil {
		t.Fatal(err)
	}
	return attrs
}

// cliScript is the script of the fake subprocess driver of a child: it ends
// at once, or when the gate file is there.
func cliScript(gate string) string {
	script := `read -r line; echo '{"type":"init","session_id":"s1"}'; `
	if gate != "" {
		script += `while [ ! -f ` + gate + ` ]; do sleep 0.02; done; `
	}
	return script + `echo '{"type":"result","subtype":"success"}'`
}

// insertStepRun puts a running step run of the job of the stack in the store,
// with a running row of its first step of kind and no child.
func insertStepRun(t *testing.T, p *promptStack, id string, plan *runs.StepRunPlan, kind string) string {
	t.Helper()
	raw, err := json.Marshal(plan)
	if err != nil {
		t.Fatal(err)
	}
	now := time.Now().UTC().Format(time.RFC3339Nano)
	db := p.st.DB()
	if _, err := db.Exec(`INSERT INTO runs (id,workspace_id,job_id,kind,reason,status,trace_id,started_at,updated_at,runtime,steps_json)
		VALUES (?,?,?,'job','manual','running','t',?,?,'steps',?)`, id, p.ws.ID, p.row.ID, now, now, string(raw)); err != nil {
		t.Fatal(err)
	}
	if _, err := db.Exec(`INSERT INTO run_steps (run_id, step_id, try, idx, type, status, started_at)
		VALUES (?, ?, 1, 0, ?, 'running', ?)`, id, plan.Steps[0].ID, kind, now); err != nil {
		t.Fatal(err)
	}
	// The next daemon gives the steps that are left the run token of the file.
	dir := home.RunStepDir(id)
	if err := os.MkdirAll(dir, 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dir, "token"), []byte("lost-token"), 0o600); err != nil {
		t.Fatal(err)
	}
	return id
}
