package runs_test

import (
	"context"
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	agentwire "github.com/trebi-ai/agent-wire"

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
}

// promptFixture builds the stack with the job ops/demo of md. cmd is the
// script of the fake harness.
func promptFixture(t *testing.T, md, cmd string, drv agentwire.Driver) *promptStack {
	t.Helper()
	dir := t.TempDir()
	home.SetBase(dir)
	t.Setenv("TREBI_HOME", dir)
	t.Setenv("TREBI_FAKE_HARNESS_CMD", cmd)
	t.Cleanup(func() { home.SetBase("") })
	wsDir := filepath.Join(dir, "ws")
	jobDir := filepath.Join(wsDir, "agents", "ops", "demo")
	for path, body := range map[string]string{
		filepath.Join(dir, "config.yaml"):                 "tools:\n  claude: {enabled: true}\n",
		filepath.Join(dir, "bin", "claude"):               "#!/bin/sh\nexit 0\n",
		filepath.Join(wsDir, "agents", "ops", "AGENT.md"): "---\ndescription: Test agent.\nharness: fake\n---\n\nRun.\n",
		filepath.Join(jobDir, "JOB.md"):                   md,
	} {
		if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(path, []byte(body), 0o755); err != nil {
			t.Fatal(err)
		}
	}
	t.Setenv("PATH", filepath.Join(dir, "bin")+string(os.PathListSeparator)+os.Getenv("PATH"))
	st, err := storetest.OpenPath(filepath.Join(dir, "r.db"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = st.Close() })
	p := &promptStack{st: st, wss: workspaces.New(st), dir: jobDir, drv: drv}
	p.svc = runs.New(st, nil, files.New(files.DefaultMaxBytes))
	p.svc.SetStepSource(p.wss)
	p.svc.SetStepChildren(launch.NewLauncher(p.wss, p.svc))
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

// restart builds the service of the next daemon on the store and the visor
// of the stack.
func (p *promptStack) restart(t *testing.T) *runs.Service {
	t.Helper()
	svc := runs.New(p.st, nil, files.New(files.DefaultMaxBytes))
	svc.SetStepSource(p.wss)
	svc.SetStepChildren(launch.NewLauncher(p.wss, svc))
	if p.drv != nil {
		svc.SetCLIDriver(p.drv)
	}
	svc.SetSessionHost(p.host)
	t.Cleanup(func() { svc.DetachStepRuns(context.Background()) })
	return svc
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
	lost := insertStepRun(t, p, "01LOSTPROMPT", plan)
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

// insertStepRun puts a running step run of the job of the stack in the store,
// with a running row of its Prompt step and no child.
func insertStepRun(t *testing.T, p *promptStack, id string, plan *runs.StepRunPlan) string {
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
		VALUES (?, 'ask', 1, 0, 'prompt', 'running', ?)`, id, now); err != nil {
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
