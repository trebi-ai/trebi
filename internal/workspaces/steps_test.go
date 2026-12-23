package workspaces_test

import (
	"bytes"
	"context"
	"errors"
	"os"
	"path/filepath"
	"reflect"
	"strings"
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
		if err := svc.CreateStepsCheck(context.Background(), row, []byte(bad)); err == nil {
			t.Errorf("a file that does not parse passes the check:\n%s", bad)
		}
	}
	if err := svc.CreateStepsCheck(context.Background(), row, []byte(stepsJobMD)); err != nil {
		t.Fatalf("a good file: %v", err)
	}
}

// TestEditStepsChecksJobSteps: the write path of the steps checks each Job
// step against the job that it calls, with the jobs of the workspace. A
// missing job, a job that does not parse, and a required input with no
// value are refused, and the file does not change. A step that fits is
// written, and a later write cannot take its required input out. A new file
// gets the same check under the name that it will have.
func TestEditStepsChecksJobSteps(t *testing.T) {
	t.Parallel()
	svc, _, wsID, row := stepsFixture(t)
	ctx := context.Background()
	ws, err := svc.Get(ctx, wsID)
	if err != nil {
		t.Fatal(err)
	}
	agent := filepath.Join(ws.Path, "agents", "ops")
	writeFile(t, filepath.Join(agent, "pick", "JOB.md"), "---\ninputs:\n  count: {type: integer, required: true}\noutputs: {title: {type: string}}\n---\n\nPick {{ count }} errors.\n")
	writeFile(t, filepath.Join(agent, "broken", "JOB.md"), "---\ninputs: [\n---\n\nGo.\n")
	if err := svc.RebuildIndex(ctx, ws); err != nil {
		t.Fatal(err)
	}
	row = rowOf(t, svc, wsID, "ops/nightly")
	before, _ := os.ReadFile(row.Path)
	for _, tc := range []struct {
		name string
		def  map[string]any
		code string
		text string
	}{
		{"a missing job", map[string]any{"id": "pick", "job": "nope"}, job.CodeStepJobMissing, "steps.pick.job: no job ops/nope in this workspace."},
		{"a job that does not parse", map[string]any{"id": "pick", "job": "broken"}, job.CodeStepJobMissing, "steps.pick.job: ops/broken has an error in its file: "},
		{"a required input with no value", map[string]any{"id": "pick", "job": "pick"}, job.CodeStepJobRequired, "steps.pick.inputs: ops/pick needs count."},
	} {
		_, err := svc.EditSteps(ctx, row, job.StepEdit{Op: job.StepOpAdd, Definition: tc.def}, "")
		var check *workspaces.StepsCheckError
		if !errors.As(err, &check) || check.Issues[0].Code != tc.code || !strings.Contains(check.Error(), tc.text) {
			t.Errorf("%s: %v, want a StepsCheckError with %q", tc.name, err, tc.text)
		}
	}
	fileUnchanged(t, row.Path, before)
	// A step that fits is written. A later write cannot take its required input out.
	fit := job.StepEdit{Op: job.StepOpAdd, Definition: map[string]any{"id": "pick", "job": "pick", "inputs": map[string]any{"count": 3}}}
	if w, err := svc.EditSteps(ctx, row, fit, ""); err != nil || w.AfterHash == "" {
		t.Fatalf("a step that fits: %v %+v", err, w)
	}
	drop := job.StepEdit{Op: job.StepOpSet, Step: "pick", Set: map[string]any{"inputs.count": nil}}
	_, err = svc.EditSteps(ctx, row, drop, "")
	var check *workspaces.StepsCheckError
	if !errors.As(err, &check) || check.Issues[0].Code != job.CodeStepJobRequired {
		t.Fatalf("take the required input out: %v", err)
	}
	// A new file gets the same check. A short ref is a job of the agent of its name.
	newRow := workspaces.JobRow{WorkspaceID: wsID, Name: "ops/flow", Path: filepath.Join(agent, "flow", "JOB.md")}
	md := func(ref string) []byte {
		return []byte("---\nruntime: steps\nsteps:\n  - {id: pick, job: " + ref + ", inputs: {count: 3}}\n---\n")
	}
	if err := svc.CreateStepsCheck(ctx, newRow, md("nope")); !errors.As(err, &check) || check.Issues[0].Code != job.CodeStepJobMissing {
		t.Fatalf("a new file that calls a missing job: %v", err)
	}
	if err := svc.CreateStepsCheck(ctx, newRow, md("pick")); err != nil {
		t.Fatalf("a new file that calls a job of its agent: %v", err)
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
