package workspaces_test

import (
	"context"
	"path/filepath"
	"reflect"
	"testing"

	"github.com/trebi-ai/trebi/internal/job"
	"github.com/trebi-ai/trebi/internal/workspaces"
)

const pickWithTitle = "---\ninputs:\n  count: {type: integer}\noutputs: {title: {type: string}}\n---\n\nPick {{ count }} errors.\n"

// TestStepCallers: the jobs of two agents call ops/pick. When pick drops an
// output that a caller reads, that caller is not OK and its issue names the
// step. The other caller stays OK.
func TestStepCallers(t *testing.T) {
	ctx := context.Background()
	svc, wsID, wsPath := wakeFixture(t, callerFiles(pickWithTitle))
	callers, err := svc.StepCallers(ctx, wsID, "ops/pick")
	if err != nil || len(callers) != 2 {
		t.Fatalf("callers: %+v %v", callers, err)
	}
	want := []workspaces.StepCaller{
		{JobID: rowOf(t, svc, wsID, "b/other").ID, Job: "b/other", Owner: "b", StepID: "pick", OK: true},
		{JobID: rowOf(t, svc, wsID, "ops/flow").ID, Job: "ops/flow", Owner: "ops", StepID: "pick", OK: true},
	}
	if !reflect.DeepEqual(callers, want) {
		t.Fatalf("callers: %+v, want %+v", callers, want)
	}
	if got, err := svc.StepCallers(ctx, wsID, "ops/flow"); err != nil || len(got) != 0 {
		t.Fatalf("a job that nobody calls: %+v %v", got, err)
	}

	writeFile(t, filepath.Join(wsPath, "agents", "ops", "pick", "JOB.md"), "---\ninputs:\n  count: {type: integer}\n---\n\nPick {{ count }} errors.\n")
	callers, err = svc.StepCallers(ctx, wsID, "ops/pick")
	if err != nil || len(callers) != 2 || !callers[0].OK || callers[0].Job != "b/other" || callers[1].Job != "ops/flow" || callers[1].OK {
		t.Fatalf("callers after the change: %+v %v", callers, err)
	}
	issue := callers[1].Issues
	if len(issue) != 1 || issue[0].Path != "steps.tell.run" || issue[0].Code != job.CodeStepOutputUnknown {
		t.Fatalf("issues of ops/flow: %+v", issue)
	}
	flow, err := svc.StepJob(ctx, rowOf(t, svc, wsID, "ops/flow").ID)
	if err != nil {
		t.Fatal(err)
	}
	if got := svc.StepJobErrors(ctx, flow); len(got) != 1 || got[0].Code != job.CodeStepOutputUnknown {
		t.Fatalf("step job errors of ops/flow: %+v", got)
	}
	pick, err := svc.StepJob(ctx, rowOf(t, svc, wsID, "ops/pick").ID)
	if err != nil {
		t.Fatal(err)
	}
	if got := svc.StepJobErrors(ctx, pick); got != nil {
		t.Fatalf("a job with no Job step: %+v", got)
	}
}

// TestStepJobsOtherWorkspace: the resolver of a workspace holds its own jobs
// only. An agent and a job with no owner are not found. An unknown workspace
// gives no resolver.
func TestStepJobsOtherWorkspace(t *testing.T) {
	ctx := context.Background()
	files := callerFiles(pickWithTitle)
	files["x/JOB.md"] = "---\n---\n\nRoot job.\n"
	svc, wsID, _ := wakeFixture(t, files)
	other := t.TempDir()
	writeFile(t, filepath.Join(other, "agents", "ops", "AGENT.md"), "---\ndescription: Ops.\nharness: fake\n---\n\nRun.\n")
	writeFile(t, filepath.Join(other, "agents", "ops", "pick", "JOB.md"),
		"---\ninputs:\n  count: {type: integer}\n  other: {type: string}\noutputs: {title: {type: string}}\n---\n\nPick.\n")
	ws2, err := svc.Add(ctx, other, "other-ws")
	if err != nil {
		t.Fatal(err)
	}
	if err := svc.RebuildIndex(ctx, ws2); err != nil {
		t.Fatal(err)
	}
	res := svc.StepJobs(ctx, wsID)
	pick, ok := res.StepJob("ops/pick")
	if !ok || pick == nil {
		t.Fatalf("ops/pick of the workspace: %v %v", pick, ok)
	}
	if _, has := pick.Inputs.Get("other"); has {
		t.Fatalf("the resolver gave the job of the other workspace: %+v", pick.Inputs)
	}
	if foreign, ok := svc.StepJobs(ctx, ws2.ID).StepJob("ops/pick"); !ok || foreign == pick {
		t.Fatalf("the other workspace resolves its own job: %v %v", foreign, ok)
	}
	for _, ref := range []string{"ops", "/x", "b", "nope/pick"} {
		if j, ok := res.StepJob(ref); ok || j != nil {
			t.Fatalf("%s resolved to %+v", ref, j)
		}
	}
	if j, ok := res.StepJob("b/other"); !ok || j == nil {
		t.Fatalf("b/other of the workspace: %v %v", j, ok)
	}
	if svc.StepJobs(ctx, "ws-nope") != nil {
		t.Fatal("an unknown workspace gave a resolver")
	}
}

// callerFiles is a workspace where two jobs of two agents call ops/pick.
func callerFiles(pick string) map[string]string {
	return map[string]string{
		"agents/ops/AGENT.md":    "---\ndescription: Ops.\nharness: fake\n---\n\nRun.\n",
		"agents/b/AGENT.md":      "---\ndescription: B.\nharness: fake\n---\n\nRun.\n",
		"agents/ops/pick/JOB.md": pick,
		"agents/ops/flow/JOB.md": "---\nruntime: steps\nsteps:\n  - {id: pick, job: pick, inputs: {count: 3}}\n  - {id: tell, run: 'echo {{ steps.pick.title }}'}\n---\n",
		"agents/b/other/JOB.md":  "---\nruntime: steps\nsteps:\n  - {id: pick, job: ops/pick, inputs: {count: 3}}\n---\n",
	}
}
