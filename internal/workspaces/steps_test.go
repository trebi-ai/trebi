package workspaces_test

import (
	"cmp"
	"context"
	"errors"
	"path/filepath"
	"sync"
	"testing"

	"github.com/trebi-ai/trebi/internal/job"
	"github.com/trebi-ai/trebi/internal/store"
	"github.com/trebi-ai/trebi/internal/workspaces"
)

const stepsJobMD = `---
runtime: steps
steps:
  - id: dump
    run: pg_dump
    outputs: {size: {type: integer}}
  - id: ticket
    run: echo ticket
    if: steps.dump.size > 0
---
`

func TestEditStepsSerial(t *testing.T) {
	t.Parallel()
	svc, _, _, row := stepsFixture(t)
	var wg sync.WaitGroup
	errs := make([]error, 2)
	for i, tc := range []struct{ step, timeout string }{{"dump", "5m"}, {"ticket", "10m"}} {
		wg.Add(1)
		go func() {
			defer wg.Done()
			edit := job.StepEdit{Op: job.StepOpSet, Step: tc.step, Set: map[string]any{"timeout": tc.timeout}}
			_, errs[i] = svc.EditSteps(context.Background(), row, edit, "")
		}()
	}
	wg.Wait()
	if errs[0] != nil || errs[1] != nil {
		t.Fatalf("writes: %v %v", errs[0], errs[1])
	}
	j, err := svc.StepJob(context.Background(), row.ID)
	if err != nil || j.Steps[0].Timeout != "5m" || j.Steps[1].Timeout != "10m" {
		t.Fatalf("both writes must land: %v %+v", err, j.Steps)
	}
}

// TestEditStepsActionIssues: a wrong action refuses the write of its step,
// and does not refuse the write of another step or of a removal.
func TestEditStepsActionIssues(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	svc, _, _, row := stepsFixture(t)
	bad := map[string]bool{}
	svc.WithStepActions(func(_ context.Context, _, name string, j *job.Job, _ bool) job.IssueList {
		var out job.IssueList
		for _, st := range j.Steps {
			if st.Type() == job.StepAction && bad[st.Action] && name == "ops/nightly" {
				out = append(out, job.Issue{Path: "steps." + st.ID + ".action", Code: job.CodeStepAction, Severity: job.SeverityError, Message: "no action"},
					job.Issue{Path: "steps." + st.ID + ".action", Code: job.CodeStepAction, Severity: job.SeverityWarning, Message: "a warning"})
			}
		}
		return out
	})
	add := func(id string) job.StepEdit {
		return job.StepEdit{Op: job.StepOpAdd, Definition: map[string]any{"id": id, "connection": "github", "action": id}}
	}
	for _, id := range []string{"one", "two"} {
		if _, err := svc.EditSteps(ctx, row, add(id), ""); err != nil {
			t.Fatalf("add %s: %v", id, err)
		}
	}
	bad["one"], bad["two"], bad["three"] = true, true, true
	set := func(step string, values map[string]any) job.StepEdit {
		return job.StepEdit{Op: job.StepOpSet, Step: step, Set: values}
	}
	var refused *workspaces.StepsCheckError
	for _, e := range []job.StepEdit{add("three"), set("one", map[string]any{"timeout": "5m"})} {
		if _, err := svc.EditSteps(ctx, row, e, ""); !errors.As(err, &refused) || refused.Issues.Err().Path != "steps."+cmp.Or(e.Step, "three")+".action" {
			t.Fatalf("%s %s: %v, want a refusal", e.Op, e.Step, err)
		}
	}
	for _, e := range []job.StepEdit{set("dump", map[string]any{"timeout": "5m"}), set("one", map[string]any{"action": "fine"}), {Op: job.StepOpRemove, Step: "two"}} {
		if _, err := svc.EditSteps(ctx, row, e, ""); err != nil {
			t.Fatalf("%s %s: %v", e.Op, e.Step, err)
		}
	}
}

// stepsFixture is a workspace with one step job. It gives the service, the
// store, the workspace id, and the index row of the job.
func stepsFixture(t *testing.T) (*workspaces.Service, *store.Store, string, workspaces.JobRow) {
	t.Helper()
	st := openTest(t)
	svc := workspaces.New(st)
	root := t.TempDir()
	writeFile(t, filepath.Join(root, "agents", "ops", "AGENT.md"), "---\ndescription: Test agent.\nharness: fake\n---\n\nRun.\n")
	writeFile(t, filepath.Join(root, "agents", "ops", "nightly", "JOB.md"), stepsJobMD)
	ws, err := svc.Add(context.Background(), root, "steps-ws")
	if err != nil {
		t.Fatal(err)
	}
	if err := svc.RebuildIndex(context.Background(), ws); err != nil {
		t.Fatal(err)
	}
	return svc, st, ws.ID, rowOf(t, svc, ws.ID, "ops/nightly")
}
