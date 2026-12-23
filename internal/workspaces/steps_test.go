package workspaces_test

import (
	"bytes"
	"context"
	"errors"
	"os"
	"path/filepath"
	"reflect"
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

func TestEditStepsChecksBeforeWrite(t *testing.T) {
	t.Parallel()
	svc, _, _, row := stepsFixture(t)
	before, _ := os.ReadFile(row.Path)
	edit := job.StepEdit{Op: job.StepOpSet, Step: "ticket", Set: map[string]any{"if": "steps.triage.cost > 0"}}
	_, err := svc.EditSteps(context.Background(), row, edit, "")
	var check *workspaces.StepsCheckError
	if !errors.As(err, &check) || len(check.Issues) == 0 || check.Issues[0].Path != "steps.ticket.if" {
		t.Fatalf("a bad reference: %v, want a StepsCheckError at steps.ticket.if", err)
	}
	fileUnchanged(t, row.Path, before)
	// A file that does not parse is also a refusal.
	for _, bad := range []string{"---\nsteps: [a, b\n---\n", "---\nsteps: []\nsteps: []\n---\n", "---\nsteps:\n\t- id: a\n---\n"} {
		if err := svc.CreateStepsCheck("/x/JOB.md", []byte(bad)); err == nil {
			t.Errorf("a file that does not parse passes the check:\n%s", bad)
		}
	}
	if err := svc.CreateStepsCheck("/x/JOB.md", []byte(stepsJobMD)); err != nil {
		t.Fatalf("a good file: %v", err)
	}
}

func TestEditStepsIfMatch(t *testing.T) {
	t.Parallel()
	svc, _, _, row := stepsFixture(t)
	before, _ := os.ReadFile(row.Path)
	edit := job.StepEdit{Op: job.StepOpSet, Step: "dump", Set: map[string]any{"timeout": "5m"}}
	if _, err := svc.EditSteps(context.Background(), row, edit, "stale"); !errors.Is(err, workspaces.ErrPrecondition) {
		t.Fatalf("a stale hash: %v, want ErrPrecondition", err)
	}
	fileUnchanged(t, row.Path, before)
	// No If-Match and the right hash both write.
	w, err := svc.EditSteps(context.Background(), row, edit, "")
	if err != nil {
		t.Fatal(err)
	}
	if w2, err := svc.EditSteps(context.Background(), row, edit, job.ContentHash(w.After)); err != nil || w2.AfterHash != w.AfterHash || !bytes.Equal(w2.After, w.After) {
		t.Fatalf("the right hash: %v %+v", err, w2)
	}
	if w.BeforeHash != job.ContentHash(before) || w.AfterHash != job.ContentHash(w.After) || w.Rel != "agents/ops/nightly/JOB.md" ||
		w.Job != "ops/nightly" || !reflect.DeepEqual(w.Changed, []string{"timeout"}) || !reflect.DeepEqual(w.Steps, []string{"dump"}) {
		t.Fatalf("write = %+v", w)
	}
	file, _ := os.ReadFile(row.Path)
	if !bytes.Equal(file, w.After) {
		t.Fatalf("the file is not the new text:\n%s", file)
	}
	// The index reads the new step.
	j, err := svc.StepJob(context.Background(), row.ID)
	if err != nil || j.Steps[0].Timeout != "5m" {
		t.Fatalf("step job: %v %+v", err, j.Steps)
	}
}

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

func TestEditStepsLinkedJob(t *testing.T) {
	t.Parallel()
	svc, st, wsID, row := stepsFixture(t)
	if _, err := st.DB().Exec(`UPDATE job_index SET template_ref=?, template_id=? WHERE id=?`, "acme/report", "tpl_1", row.ID); err != nil {
		t.Fatal(err)
	}
	row = rowOf(t, svc, wsID, "ops/nightly")
	before, _ := os.ReadFile(row.Path)
	add := job.StepEdit{Op: job.StepOpAdd, Definition: map[string]any{"id": "prune", "run": "rclone delete"}}
	file := job.StepEdit{Op: job.StepOpFile, Content: []byte("---\nruntime: steps\nsteps: []\n---\n")}
	for _, edit := range []job.StepEdit{add, file} {
		if _, err := svc.EditSteps(context.Background(), row, edit, ""); !errors.Is(err, workspaces.ErrLinkedJob) {
			t.Errorf("%s on a linked job: %v, want ErrLinkedJob", edit.Op, err)
		}
	}
	fileUnchanged(t, row.Path, before)
}

// TestRestoreSteps: a right hash writes the old bytes and the index reads
// them again. A stale hash gives ErrPrecondition and the file stays.
func TestRestoreSteps(t *testing.T) {
	t.Parallel()
	svc, _, _, row := stepsFixture(t)
	ctx := context.Background()
	before, _ := os.ReadFile(row.Path)
	w, err := svc.EditSteps(ctx, row, job.StepEdit{Op: job.StepOpSet, Step: "dump", Set: map[string]any{"timeout": "5m"}}, "")
	if err != nil {
		t.Fatal(err)
	}
	if err := svc.RestoreSteps(ctx, row, before, "stale"); !errors.Is(err, workspaces.ErrPrecondition) {
		t.Fatalf("a stale hash: %v, want ErrPrecondition", err)
	}
	fileUnchanged(t, row.Path, w.After)
	if err := svc.RestoreSteps(ctx, row, before, w.AfterHash); err != nil {
		t.Fatalf("the right hash: %v", err)
	}
	fileUnchanged(t, row.Path, before)
	if j, err := svc.StepJob(ctx, row.ID); err != nil || j.Steps[0].Timeout != "" {
		t.Fatalf("the index still reads the new step: %v %+v", err, j.Steps[0])
	}
	// A file that does not parse is refused and the file stays.
	if err := svc.RestoreSteps(ctx, row, []byte("---\nsteps: [a, b\n---\n"), job.ContentHash(before)); err == nil {
		t.Fatal("a file that does not parse came back")
	}
	fileUnchanged(t, row.Path, before)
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

func fileUnchanged(t *testing.T, path string, want []byte) {
	t.Helper()
	got, err := os.ReadFile(path)
	if err != nil || !bytes.Equal(got, want) {
		t.Fatalf("the file changed (err %v):\n%s", err, got)
	}
}
