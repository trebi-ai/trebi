package workspaces_test

import (
	"context"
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
