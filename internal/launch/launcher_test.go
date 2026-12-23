package launch

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"testing"
	"time"

	"github.com/trebi-ai/trebi/internal/chains"
	"github.com/trebi-ai/trebi/internal/dispatch"
	"github.com/trebi-ai/trebi/internal/hometest"

	"github.com/trebi-ai/trebi/internal/home"
	"github.com/trebi-ai/trebi/internal/job"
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

// promptJob is the step job of the tests of a Prompt step: a command step
// gives a size, a Prompt step reads it from a file with its own harness and
// model, and a second Prompt step has no outputs.
const promptJob = `---
runtime: steps
memory: true
session: {max_duration: 2h, idle_timeout: 30m}
outputs: {size: {type: integer}}
inputs:
  region: {type: string}
steps:
  - id: dump
    run: echo
    outputs: {size: {type: integer}}
  - id: triage
    prompt_file: prompts/triage.md
    harness: {name: codex, effort: high}
    model: o3
    timeout: 1m
    outputs: {severity: {type: string, required: true}}
  - id: ask
    prompt: Say hi.
---
`

// TestPromptStepOptions: the launch of the child of a Prompt step has the
// kit of the owner agent, the harness and the model of the step when it sets
// them, its prompt file from the job folder, and the values of the try.
func TestPromptStepOptions(t *testing.T) {
	const prompt = "Triage {{ severity }} alerts from {{ inputs.region }}: {{ steps.dump.size }} bytes. Folder {{ job_dir }}. Run {{ run.id }}.\n"
	wss, rs, ws, row, _ := promptSetup(t, promptJob, map[string]string{"agents/ops/demo/prompts/triage.md": prompt})
	l := NewLauncher(wss, rs)
	ctx := context.Background()
	parent, err := rs.Create(ctx, runs.CreateOpts{WorkspaceID: ws.ID, JobID: row.ID, JobName: "ops/demo", Kind: runs.KindJob,
		Reason: runs.ReasonManual, Inputs: map[string]string{"region": "eu-west"}})
	if err != nil {
		t.Fatal(err)
	}
	j, err := l.jobOf(ctx, parent)
	if err != nil {
		t.Fatal(err)
	}
	values := job.CommandValues{Inputs: parent.Inputs, Steps: map[string]map[string]any{"dump": {"size": int64(42)}},
		Run: map[string]string{"id": parent.ID}}
	triage, _, _ := j.Steps.Get("triage")
	lopts, err := l.stepLaunch(ctx, parent, j, triage, map[string]any{"severity": "high"}, values, "")
	if err != nil {
		t.Fatal(err)
	}
	want := fmt.Sprintf("Triage high alerts from eu-west: 42 bytes. Folder %s. Run %s.\n", filepath.Join(ws.Path, "agents", "ops", "demo"), parent.ID)
	c := lopts.CreateOpts
	if lopts.Prompt != want || c.PromptPreview != want || c.Harness != "codex" || c.Model != "o3" || lopts.Effort != "high" ||
		c.Kind != runs.KindJob || c.Reason != runs.ReasonStep || c.Role != runs.RoleStep || c.ParentRunID != parent.ID ||
		c.ParentStepID != "triage" || c.TraceID != parent.TraceID || c.WorkspaceID != ws.ID || c.JobID != row.ID ||
		c.JobName != "ops/demo" || len(c.Inputs) != 1 || c.Inputs["region"] != "eu-west" {
		t.Fatalf("child opts: prompt %q, %+v, effort %q", lopts.Prompt, c, lopts.Effort)
	}
	if len(c.Outputs) != 1 || c.Outputs[0].Name != "severity" || c.MaxDurationMS != 60_000 || c.IdleTimeoutMS != 1_800_000 ||
		c.KeepAliveMS != 0 || c.Runtime != "" || c.Runtime == runs.RuntimeSteps || !lopts.BypassOverlap {
		t.Fatalf("outputs %+v, duration %d, idle %d, keep %d, runtime %q, bypass %v",
			c.Outputs, c.MaxDurationMS, c.IdleTimeoutMS, c.KeepAliveMS, c.Runtime, lopts.BypassOverlap)
	}
	if c.WorkingDir != filepath.Join(ws.Path, "agents", "ops", "runs") || lopts.Env["KIT"] != "from-kit" || lopts.Kit == nil ||
		lopts.Memory == nil || lopts.Memory.Rel != filepath.Join("agents", "ops", "demo", "MEMORY.md") {
		t.Fatalf("working dir %q, env %v, kit %v, memory %+v", c.WorkingDir, lopts.Env, lopts.Kit, lopts.Memory)
	}
	// With no harness and no model, the step takes the kit of the owner
	// agent, and the time limit of the job.
	ask, _, _ := j.Steps.Get("ask")
	if lopts, err = l.stepLaunch(ctx, parent, j, ask, nil, values, ""); err != nil {
		t.Fatal(err)
	}
	c = lopts.CreateOpts
	if c.Harness != "claude" || c.Model != "opus" || lopts.Effort != "high" || c.MaxDurationMS != 7_200_000 || lopts.Prompt != "Say hi." {
		t.Fatalf("second step: harness %q model %q effort %q max %d prompt %q", c.Harness, c.Model, lopts.Effort, c.MaxDurationMS, lopts.Prompt)
	}
	// A step with no outputs gives the child an empty contract, not the outputs of the job.
	if c.Outputs == nil || len(c.Outputs) != 0 {
		t.Fatalf("outputs of a step with none: %v", c.Outputs)
	}
	child, err := l.PromptStep(ctx, runs.StepLaunch{Parent: parent, Step: ask, Try: 1, Values: values})
	if err != nil || child.Role != runs.RoleStep || child.ParentRunID != parent.ID || child.ParentStepID != "ask" ||
		child.Reason != runs.ReasonStep || child.JobID != row.ID || child.OutputsState != runs.OutputsNone || child.Status != runs.StatusComplete {
		t.Fatalf("child: %+v %v", child, err)
	}
	// A prompt file that is not there stops the launch.
	triage.PromptFile = "nope.md"
	if _, err := l.PromptStep(ctx, runs.StepLaunch{Parent: parent, Step: triage, Try: 1, Values: values}); err == nil || !strings.Contains(err.Error(), "prompt_file nope.md: not found") {
		t.Fatalf("a missing prompt file: err = %v", err)
	}
}

// TestFromRunStepChild: the options of a child of a Prompt step keep the
// link to the parent, the step, the outputs of its launch, and its runtime.
// The prompt reads the rows of the parent. A step that the job no longer
// has gives ErrJobMissing.
func TestFromRunStepChild(t *testing.T) {
	const prompt = "Triage {{ severity }}: {{ steps.dump.size }} bytes from {{ inputs.region }}.\n"
	wss, rs, ws, row, st := promptSetup(t, promptJob, map[string]string{"agents/ops/demo/prompts/triage.md": prompt})
	l := NewLauncher(wss, rs)
	ctx := context.Background()
	parent, err := rs.Create(ctx, runs.CreateOpts{WorkspaceID: ws.ID, JobID: row.ID, JobName: "ops/demo", Kind: runs.KindJob,
		Inputs: map[string]string{"region": "eu-west"}})
	if err != nil {
		t.Fatal(err)
	}
	spec := job.Outputs{{Name: "severity", Type: job.InputString, Required: true}}
	prev := &runs.Run{ID: "01CHILD0000000000000000000", Workspace: ws.ID, JobID: row.ID, JobName: "ops/demo", Kind: runs.KindJob,
		Reason: runs.ReasonRequest, Role: runs.RoleStep, ParentRunID: parent.ID, ParentStepID: "triage", Runtime: "cli",
		Inputs: parent.Inputs, OutputSpec: spec}
	// The prompt takes the outputs of the steps of the parent from its rows.
	now := time.Now().UTC().Format(time.RFC3339Nano)
	if _, err := st.DB().Exec(`INSERT INTO run_steps (run_id, step_id, try, idx, type, status, end_reason, exit_code, started_at, ended_at, duration_ms, outputs_json)
		VALUES (?, 'dump', 1, 0, 'command', 'ok', 'exit', 0, ?, ?, 10, '{"size":42}')`, parent.ID, now, now); err != nil {
		t.Fatal(err)
	}
	lopts, err := l.FromRun(ctx, prev, runs.ReasonRequest)
	if err != nil {
		t.Fatal(err)
	}
	// The input severity has no value, so its name stays as it is.
	c := lopts.CreateOpts
	if c.Role != runs.RoleStep || c.ParentRunID != parent.ID || c.ParentStepID != "triage" || c.Runtime != "cli" || c.Reason != runs.ReasonRequest ||
		c.Harness != "codex" || !reflect.DeepEqual(c.Outputs, spec) || lopts.Prompt != "Triage {{ severity }}: 42 bytes from eu-west.\n" {
		t.Fatalf("opts: prompt %q, %+v", lopts.Prompt, c)
	}
	// A child with no contract keeps none: the launch does not read the outputs of the job.
	prev.OutputSpec, prev.ParentStepID = nil, "ask"
	if lopts, err = l.FromRun(ctx, prev, runs.ReasonRequest); err != nil || lopts.Outputs == nil || len(lopts.Outputs) != 0 {
		t.Fatalf("a child with no contract: outputs %v, %v", lopts.Outputs, err)
	}
	prev.ParentStepID = "nope"
	if _, err = l.FromRun(ctx, prev, runs.ReasonRequest); !errors.Is(err, ErrJobMissing) {
		t.Fatalf("a step that the job no longer has: err = %v, want ErrJobMissing", err)
	}
}

// pickText is a job that a Job step calls: it takes the input count and
// gives the output title.
const pickText = "---\ninputs:\n  count: {type: integer, required: true, label: Count}\noutputs: {title: {type: string}}\n---\n\nPick {{count}} errors.\n"

// callText is a step job whose Job step pick calls the job pick of the same agent.
const callText = "---\nruntime: steps\nsteps:\n  - id: pick\n    job: pick\n    inputs: {count: 3}\n---\n"

// TestJobStepEnqueue: a Job step queues the run of its called job with the
// inputs, the trace, the path of the chain, and the link to its parent.
func TestJobStepEnqueue(t *testing.T) {
	ctx := context.Background()
	wss, rs, ws, row, st := promptSetup(t, callText, map[string]string{"agents/ops/pick/JOB.md": pickText})
	l := stepLauncher(wss, rs, st)
	parent, step := callStep(t, wss, rs, ws, row)
	pick, err := wss.JobByName(ctx, ws.ID, "ops/pick")
	if err != nil {
		t.Fatal(err)
	}
	inputs := map[string]any{"count": int64(3)}
	id, err := l.JobStep(ctx, runs.StepLaunch{Parent: parent, Step: step, Try: 1, StepInputs: inputs})
	if err != nil {
		t.Fatal(err)
	}
	item, err := dispatch.NewQueue(st).ClaimNext(ctx, pick.ID, dispatch.KindJob, "")
	if err != nil || item == nil {
		t.Fatalf("the queue row: %v %v", item, err)
	}
	lr := item.Launch
	if item.ID != id || item.Connector != dispatch.ConnectorStep || item.WorkspaceID != ws.ID || item.JobName != "ops/pick" ||
		item.TraceID != parent.TraceID || item.Inputs["count"] != "3" || lr == nil || lr.Reason != string(runs.ReasonStep) ||
		lr.Prompt != "Pick 3 errors." || lr.Inputs["count"] != "3" || !lr.Routed || !reflect.DeepEqual(lr.ChainPath, []string{row.ID, pick.ID}) ||
		lr.ParentRunID != parent.ID || lr.ParentStepID != "pick" {
		t.Fatalf("queue row: %+v launch %+v", item, lr)
	}
	if state, err := dispatch.NewQueue(st).State(ctx, id); err != nil || state.Status != dispatch.QueueClaimed {
		t.Fatalf("state: %+v %v", state, err)
	}
	if _, err := dispatch.NewQueue(st).State(ctx, "nope"); !errors.Is(err, dispatch.ErrNotFound) {
		t.Fatalf("a missing queue row: %v", err)
	}
	// A launcher with no queue cannot run a Job step.
	if _, err := NewLauncher(wss, rs).JobStep(ctx, runs.StepLaunch{Parent: parent, Step: step, Try: 1, StepInputs: inputs}); !errors.Is(err, ErrNoStepQueue) {
		t.Fatalf("a launcher with no queue: %v", err)
	}
}

// TestJobStepOtherAgent: a step of a job of agent ops calls a job of agent b.
// The queue row names the job of b.
func TestJobStepOtherAgent(t *testing.T) {
	ctx := context.Background()
	wss, rs, ws, row, st := promptSetup(t, callText, map[string]string{
		"agents/b/AGENT.md":    "---\ndescription: B.\nharness: fake\n---\n\nRun.\n",
		"agents/b/pick/JOB.md": pickText,
	})
	l := stepLauncher(wss, rs, st)
	parent, step := callStep(t, wss, rs, ws, row)
	step.Job = "b/pick"
	id, err := l.JobStep(ctx, runs.StepLaunch{Parent: parent, Step: step, Try: 1, StepInputs: map[string]any{"count": int64(3)}})
	if err != nil {
		t.Fatal(err)
	}
	pick, err := wss.JobByName(ctx, ws.ID, "b/pick")
	if err != nil {
		t.Fatal(err)
	}
	item, err := dispatch.NewQueue(st).ClaimNext(ctx, pick.ID, dispatch.KindJob, "")
	if err != nil || item == nil || item.ID != id || item.JobID != pick.ID || item.JobName != "b/pick" || item.WorkspaceID != ws.ID {
		t.Fatalf("queue row: %+v %v", item, err)
	}
}

// TestJobStepBadInputs: an input that the called job needs, or that does not
// fit, stops the step before the queue. A job that is gone stops it too.
func TestJobStepBadInputs(t *testing.T) {
	ctx := context.Background()
	wss, rs, ws, row, st := promptSetup(t, callText, map[string]string{"agents/ops/pick/JOB.md": pickText})
	l := stepLauncher(wss, rs, st)
	parent, step := callStep(t, wss, rs, ws, row)
	pick, err := wss.JobByName(ctx, ws.ID, "ops/pick")
	if err != nil {
		t.Fatal(err)
	}
	for _, tc := range []struct {
		inputs map[string]any
		want   string
	}{
		{nil, "Count is empty"},
		{map[string]any{"count": "abc"}, "Count: must be a number"},
	} {
		if _, err := l.JobStep(ctx, runs.StepLaunch{Parent: parent, Step: step, Try: 1, StepInputs: tc.inputs}); err == nil || err.Error() != tc.want {
			t.Fatalf("inputs %v: err %v, want %q", tc.inputs, err, tc.want)
		}
	}
	step.Job = "nope"
	if _, err := l.JobStep(ctx, runs.StepLaunch{Parent: parent, Step: step, Try: 1, StepInputs: map[string]any{"count": 3}}); err == nil || err.Error() != "job ops/nope is gone" {
		t.Fatalf("a job that is gone: %v", err)
	}
	if item, err := dispatch.NewQueue(st).ClaimNext(ctx, pick.ID, dispatch.KindJob, ""); err != nil || item != nil {
		t.Fatalf("a refused call queued a row: %+v %v", item, err)
	}
}

// TestJobStepPausedTarget: a paused job, or a job that does not parse, stops
// the step before the queue.
func TestJobStepPausedTarget(t *testing.T) {
	ctx := context.Background()
	wss, rs, ws, row, st := promptSetup(t, callText, map[string]string{"agents/ops/pick/JOB.md": "---\ndisabled: true\n---\n\nGo.\n"})
	parent, step := callStep(t, wss, rs, ws, row)
	sl := runs.StepLaunch{Parent: parent, Step: step, Try: 1, StepInputs: map[string]any{"count": 3}}
	if _, err := stepLauncher(wss, rs, st).JobStep(ctx, sl); err == nil || err.Error() != "job ops/pick is paused" {
		t.Fatalf("a paused job: %v", err)
	}
	broken := filepath.Join(ws.Path, "agents", "ops", "pick", "JOB.md")
	if err := os.WriteFile(broken, []byte("---\ninputs: [\n---\n\nGo.\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := wss.RebuildIndex(ctx, ws); err != nil {
		t.Fatal(err)
	}
	if _, err := stepLauncher(wss, rs, st).JobStep(ctx, sl); err == nil || !strings.HasPrefix(err.Error(), "job ops/pick does not parse: ") {
		t.Fatalf("a job that does not parse: %v", err)
	}
}

// stepLauncher is a launcher with the queue and the chain service of a Job step.
func stepLauncher(wss *workspaces.Service, rs *runs.Service, st *store.Store) *Launcher {
	return NewLauncher(wss, rs).WithSteps(dispatch.NewQueue(st), chains.NewService(st, wss, nil, rs, nil, nil))
}

// callStep gives the Job step pick of the job ops/demo and a parent run of it.
func callStep(t *testing.T, wss *workspaces.Service, rs *runs.Service, ws *workspaces.Workspace, row *workspaces.JobRow) (*runs.Run, job.Step) {
	t.Helper()
	parent, err := rs.Create(context.Background(), runs.CreateOpts{WorkspaceID: ws.ID, JobID: row.ID, JobName: "ops/demo", Kind: runs.KindJob, Runtime: runs.RuntimeSteps})
	if err != nil {
		t.Fatal(err)
	}
	j, err := wss.StepJob(context.Background(), row.ID)
	if err != nil {
		t.Fatal(err)
	}
	st, _, ok := j.Steps.Get("pick")
	if !ok {
		t.Fatalf("the job has no step pick: %+v", j.Steps)
	}
	return parent, st
}

// promptSetup opens a store and a workspace with the agent ops, whose kit
// sets a harness, an env value, and a working folder, and its step job
// ops/demo of md. files are more files of the workspace folder.
func promptSetup(t *testing.T, md string, files map[string]string) (*workspaces.Service, *runs.Service, *workspaces.Workspace, *workspaces.JobRow, *store.Store) {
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
	files["agents/ops/AGENT.md"] = "---\ndescription: Ops.\nworking_dir: runs\nharness: {name: claude, model: opus, effort: high}\nkit:\n  env: {KIT: from-kit}\n---\n\nRun.\n"
	files["agents/ops/demo/JOB.md"] = md
	for name, body := range files {
		path := filepath.Join(wsDir, filepath.FromSlash(name))
		if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(path, []byte(body), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	if err := os.MkdirAll(filepath.Join(wsDir, "agents", "ops", "runs"), 0o755); err != nil {
		t.Fatal(err)
	}
	ctx := context.Background()
	wss := workspaces.New(st)
	ws, err := wss.Add(ctx, wsDir, "prompt-ws")
	if err != nil {
		t.Fatal(err)
	}
	if err := wss.RebuildIndex(ctx, ws); err != nil {
		t.Fatal(err)
	}
	row, err := wss.JobByName(ctx, ws.ID, "ops/demo")
	if err != nil || row == nil {
		t.Fatalf("job ops/demo: %v", err)
	}
	return wss, runs.New(st, nil, nil), ws, row, st
}
