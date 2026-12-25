package jobchanges_test

import (
	"bytes"
	"context"
	"database/sql"
	"encoding/json"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"testing"
	"time"

	"github.com/trebi-ai/trebi/internal/job"
	"github.com/trebi-ai/trebi/internal/jobchanges"
	"github.com/trebi-ai/trebi/internal/runs"
	"github.com/trebi-ai/trebi/internal/store"
	"github.com/trebi-ai/trebi/internal/storetest"
	"github.com/trebi-ai/trebi/internal/workspaces"
)

const stepsMD = "---\nruntime: steps\nsteps:\n  - {id: dump, run: pg_dump}\n  - {id: upload, name: Upload, run: rclone}\n---\n"

// changedMD is stepsMD with another command in the upload step.
const changedMD = "---\nruntime: steps\nsteps:\n  - {id: dump, run: pg_dump}\n  - {id: upload, name: Upload, run: rclone copy}\n---\n"

// restore is one call of the fake job files.
type restore struct {
	jobID  string
	before []byte
	ifHash string
}

// fakeFiles is the file side of an undo: it records each restore, and it
// writes the file only when the hash is the one of the call.
type fakeFiles struct {
	row      workspaces.JobRow
	err      error
	restores []restore
}

func (f *fakeFiles) RestoreSteps(_ context.Context, row workspaces.JobRow, before []byte, ifHash string) error {
	f.restores = append(f.restores, restore{jobID: row.ID, before: bytes.Clone(before), ifHash: ifHash})
	if f.err != nil {
		return f.err
	}
	current, err := os.ReadFile(row.Path)
	if err != nil {
		return err
	}
	if ifHash != job.ContentHash(current) {
		return workspaces.ErrPrecondition
	}
	return os.WriteFile(row.Path, before, 0o644)
}

func (f *fakeFiles) JobByID(_ context.Context, id string) (*workspaces.JobRow, error) {
	if id != f.row.ID {
		return nil, sql.ErrNoRows
	}
	return &f.row, nil
}

// fixture is a service on a temporary store, with one step job whose file is
// on disk.
type fixture struct {
	svc   *jobchanges.Service
	runs  *runs.Service
	st    *store.Store
	row   workspaces.JobRow
	files *fakeFiles
}

// record keeps one write of the job: its file becomes next. steps names the
// steps that the write changed.
func (f *fixture) record(t *testing.T, next string, steps ...string) jobchanges.Change {
	t.Helper()
	before, err := os.ReadFile(f.row.Path)
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(f.row.Path, []byte(next), 0o644); err != nil {
		t.Fatal(err)
	}
	c, err := f.svc.Record(context.Background(), jobchanges.RecordOpts{
		WorkspaceID: "ws1", JobID: f.row.ID, Job: f.row.Name, Path: "agents/ops/nightly/JOB.md",
		Author: jobchanges.Author{Kind: jobchanges.AuthorAgent, Name: "ops", Agent: "ops", AgentID: "agt_ops", RunID: "run_agent"},
		Action: "step_set", StepIDs: steps, Keys: []string{"run"}, Note: "why",
		Before: before, After: []byte(next), BeforeHash: job.ContentHash(before), AfterHash: job.ContentHash([]byte(next)),
	})
	if err != nil {
		t.Fatalf("record: %v", err)
	}
	return c
}

// newRun makes a run of the job. set changes the options of the run.
func (f *fixture) newRun(t *testing.T, set func(*runs.CreateOpts)) *runs.Run {
	t.Helper()
	o := runs.CreateOpts{WorkspaceID: "ws1", JobID: f.row.ID, JobName: f.row.Name, Harness: "fake"}
	if set != nil {
		set(&o)
	}
	run, err := f.runs.Create(context.Background(), o)
	if err != nil {
		t.Fatal(err)
	}
	return run
}

func TestCheckRun(t *testing.T) {
	f := newFixture(t)
	ctx := context.Background()
	// A run before the change is no check run.
	f.newRun(t, nil)
	c := f.record(t, changedMD, "upload")
	var evWS string
	if err := f.st.DB().QueryRow(`SELECT COALESCE(json_extract(attrs_json,'$.workspace'),'') FROM event_log WHERE topic='job.change.created' AND entity_id=?`,
		c.ID).Scan(&evWS); err != nil || evWS != c.WorkspaceID {
		t.Fatalf("workspace of the change event: %q %v, want %q", evWS, err, c.WorkspaceID)
	}
	if got, err := f.svc.Get(ctx, c.ID); err != nil || got.CheckRun != nil {
		t.Fatalf("a run before the change: %v %+v", err, got.CheckRun)
	}
	// A test and a step child do not count.
	f.newRun(t, func(o *runs.CreateOpts) { o.Role = runs.RoleTest })
	f.newRun(t, func(o *runs.CreateOpts) { o.Role = runs.RoleStep; o.ParentRunID = "run_parent" })
	if got, _ := f.svc.Get(ctx, c.ID); got.CheckRun != nil {
		t.Fatalf("a test and a step child gave a check run: %+v", got.CheckRun)
	}
	// The first run of the job after the change is the check run. Its view
	// holds only the changed step, with its tries.
	j, err := job.ParseBytes(f.row.Path, []byte(changedMD))
	if err != nil {
		t.Fatal(err)
	}
	plan, _ := json.Marshal(runs.StepRunPlan{Steps: j.Steps})
	check := f.newRun(t, func(o *runs.CreateOpts) { o.Runtime = runs.RuntimeSteps; o.StepsJSON = plan })
	now := time.Now().UTC().Format(time.RFC3339Nano)
	for _, r := range []struct {
		step   string
		try    int
		status string
	}{{"dump", 1, "ok"}, {"upload", 1, "failed"}, {"upload", 2, "ok"}} {
		if _, err := f.st.DB().Exec(`INSERT INTO run_steps (run_id, step_id, try, idx, type, status, started_at) VALUES (?,?,?,0,'command',?,?)`,
			check.ID, r.step, r.try, r.status, now); err != nil {
			t.Fatal(err)
		}
	}
	f.newRun(t, nil)
	got, err := f.svc.Get(ctx, c.ID)
	want := []jobchanges.CheckStep{{Step: "upload", Name: "Upload", Status: "ok", Tries: 2}}
	if err != nil || got.CheckRun == nil || got.CheckRun.ID != check.ID || got.CheckRun.Kind != "job" || got.CheckRun.Status != string(runs.StatusRunning) ||
		got.CheckRun.EndedAt != nil || !reflect.DeepEqual(got.CheckRun.Steps, want) {
		t.Fatalf("the check run: %v %+v", err, got.CheckRun)
	}
}

func TestPrune(t *testing.T) {
	f := newFixture(t)
	ctx := context.Background()
	kept := f.record(t, changedMD, "upload")
	if _, err := f.svc.Keep(ctx, kept.ID, jobchanges.Decision{}); err != nil {
		t.Fatal(err)
	}
	undone := f.record(t, strings.Replace(changedMD, "run: pg_dump", "run: pg_dumpall", 1), "dump")
	if _, err := f.svc.Undo(ctx, undone.ID, jobchanges.Decision{}); err != nil {
		t.Fatal(err)
	}
	// The undo put the file of the first change back, so the next change starts there.
	open := f.record(t, strings.Replace(changedMD, "run: rclone copy", "run: rclone sync", 1), "upload")
	if n, err := f.svc.Prune(ctx, time.Now().Add(-time.Hour)); err != nil || n != 0 {
		t.Fatalf("a cutoff before the decisions: %d %v, want 0", n, err)
	}
	if n, err := f.svc.Prune(ctx, time.Now().Add(time.Hour)); err != nil || n != 2 {
		t.Fatalf("a cutoff after the decisions: %d %v, want 2", n, err)
	}
	if list, _, err := f.svc.List(ctx, jobchanges.ListOpts{JobID: "job_1", Status: "all"}); err != nil || len(list) != 1 || list[0].ID != open.ID {
		t.Fatalf("after the prune: %v %+v", err, list)
	}
}

func newFixture(t *testing.T) *fixture {
	t.Helper()
	st, err := storetest.OpenPath(filepath.Join(t.TempDir(), "t.db"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = st.Close() })
	path := filepath.Join(t.TempDir(), "JOB.md")
	if err := os.WriteFile(path, []byte(stepsMD), 0o644); err != nil {
		t.Fatal(err)
	}
	f := &fixture{st: st, row: workspaces.JobRow{ID: "job_1", WorkspaceID: "ws1", Name: "ops/nightly", Path: path}}
	f.runs = runs.New(st, nil, nil)
	f.files = &fakeFiles{row: f.row}
	f.svc = jobchanges.New(st, f.files, f.runs, st)
	return f
}
