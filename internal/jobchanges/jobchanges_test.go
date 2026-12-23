package jobchanges_test

import (
	"bytes"
	"context"
	"database/sql"
	"encoding/json"
	"errors"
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

func count(t *testing.T, st *store.Store, query string, args ...any) int {
	t.Helper()
	var n int
	if err := st.DB().QueryRow(query, args...).Scan(&n); err != nil {
		t.Fatal(err)
	}
	return n
}

func TestRecordAndGet(t *testing.T) {
	f := newFixture(t)
	ctx := context.Background()
	c := f.record(t, changedMD, "upload")
	if !strings.HasPrefix(c.ID, "chg_") || c.Status != jobchanges.StatusOpen || c.Added != 1 || c.Removed != 1 || c.Revision != 1 ||
		c.Job != "ops/nightly" || c.Note != "why" || strings.Join(c.StepIDs, ",") != "upload" {
		t.Fatalf("record: %+v", c)
	}
	if count(t, f.st, `SELECT COUNT(*) FROM event_log WHERE topic='job.change.created' AND entity_id=?`, c.ID) != 1 {
		t.Fatal("the bus has no job.change.created frame")
	}
	got, err := f.svc.Get(ctx, c.ID)
	if err != nil || got.Diff == "" || got.Truncated || !got.CanUndo || len(got.UndoBlockedBy) != 0 ||
		!strings.Contains(got.Diff, "--- JOB.md (before)\n") || !strings.Contains(got.Diff, "+++ JOB.md (after)\n") ||
		!strings.Contains(got.Diff, "-  - {id: upload, name: Upload, run: rclone}\n") ||
		!strings.Contains(got.Diff, "+  - {id: upload, name: Upload, run: rclone copy}\n") {
		t.Fatalf("get: %v\n%s", err, got.Diff)
	}
	// A list item has no diff and no file content.
	list, next, err := f.svc.List(ctx, jobchanges.ListOpts{JobID: f.row.ID})
	raw, _ := json.Marshal(list)
	if err != nil || next != "" || len(list) != 1 || list[0].ID != c.ID || strings.Contains(string(raw), `"diff"`) ||
		strings.Contains(string(raw), "rclone copy") {
		t.Fatalf("list: %v %s", err, raw)
	}
	if _, err := f.svc.Get(ctx, "chg_nope"); !errors.Is(err, jobchanges.ErrNotFound) {
		t.Fatalf("an unknown change: %v, want ErrNotFound", err)
	}
}

// TestListPages: a list is newest first, its cursor is the id of the last
// change of a page, and a cursor that is no change is an error.
func TestListPages(t *testing.T) {
	f := newFixture(t)
	ctx := context.Background()
	first := f.record(t, changedMD, "upload")
	second := f.record(t, strings.Replace(changedMD, "rclone copy", "rclone sync", 1), "upload")
	third := f.record(t, strings.Replace(changedMD, "rclone copy", "rclone move", 1), "upload")
	page, next, err := f.svc.List(ctx, jobchanges.ListOpts{WorkspaceID: "ws1", Limit: 2})
	if err != nil || len(page) != 2 || page[0].ID != third.ID || page[1].ID != second.ID || next != second.ID {
		t.Fatalf("page 1: %v %s %+v", err, next, page)
	}
	if page, next, err = f.svc.List(ctx, jobchanges.ListOpts{WorkspaceID: "ws1", Limit: 2, Cursor: next}); err != nil ||
		len(page) != 1 || page[0].ID != first.ID || next != "" {
		t.Fatalf("page 2: %v %s %+v", err, next, page)
	}
	if _, _, err = f.svc.List(ctx, jobchanges.ListOpts{Cursor: "chg_nope"}); !errors.Is(err, jobchanges.ErrBadCursor) {
		t.Fatalf("a bad cursor: %v, want ErrBadCursor", err)
	}
	if _, _, err = f.svc.List(ctx, jobchanges.ListOpts{Status: "later"}); !errors.Is(err, jobchanges.ErrBadStatus) {
		t.Fatalf("a bad status: %v, want ErrBadStatus", err)
	}
}

func TestRecordNoChange(t *testing.T) {
	f := newFixture(t)
	_, err := f.svc.Record(context.Background(), jobchanges.RecordOpts{
		WorkspaceID: "ws1", JobID: f.row.ID, Job: f.row.Name, Path: "x", Action: "step_set",
		Before: []byte(stepsMD), After: []byte(stepsMD),
	})
	if n := count(t, f.st, `SELECT COUNT(*) FROM job_changes`); !errors.Is(err, jobchanges.ErrNoChange) || n != 0 {
		t.Fatalf("equal bytes: %v, rows %d; want ErrNoChange and no row", err, n)
	}
}

func TestRecordTooLarge(t *testing.T) {
	f := newFixture(t)
	big := []byte(stepsMD + strings.Repeat("x", 256<<10) + "\n")
	for _, tc := range []struct{ before, after string }{{string(big), stepsMD}, {stepsMD, string(big)}} {
		_, err := f.svc.Record(context.Background(), jobchanges.RecordOpts{
			WorkspaceID: "ws1", JobID: f.row.ID, Job: f.row.Name, Path: "x", Action: "job_set",
			Before: []byte(tc.before), After: []byte(tc.after),
		})
		if !errors.Is(err, jobchanges.ErrTooLarge) {
			t.Errorf("a file over 256 KiB: %v, want ErrTooLarge", err)
		}
	}
}

func TestKeep(t *testing.T) {
	f := newFixture(t)
	ctx := context.Background()
	c := f.record(t, changedMD, "upload")
	check := f.newRun(t, nil)
	kept, err := f.svc.Keep(ctx, c.ID, jobchanges.Decision{By: "fritz"})
	if err != nil || kept.Status != jobchanges.StatusKept || kept.DecidedBy != "fritz" || kept.DecidedAt == nil || kept.Revision != 2 ||
		kept.CheckRun == nil || kept.CheckRun.ID != check.ID || kept.CanUndo {
		t.Fatalf("keep: %v %+v", err, kept)
	}
	// The check run is frozen: a newer run does not take its place.
	f.newRun(t, nil)
	if got, err := f.svc.Get(ctx, c.ID); err != nil || got.CheckRun == nil || got.CheckRun.ID != check.ID {
		t.Fatalf("after another run: %v %+v", err, got.CheckRun)
	}
	for name, call := range map[string]func() error{
		"keep": func() error { _, err := f.svc.Keep(ctx, c.ID, jobchanges.Decision{}); return err },
		"undo": func() error { _, err := f.svc.Undo(ctx, c.ID, jobchanges.Decision{}); return err },
	} {
		if err := call(); !errors.Is(err, jobchanges.ErrDecided) || !strings.Contains(err.Error(), "change "+c.ID+" is already kept") {
			t.Errorf("a second %s: %v, want ErrDecided that names the change", name, err)
		}
	}
	if count(t, f.st, `SELECT COUNT(*) FROM event_log WHERE topic='job.change.kept' AND entity_id=?`, c.ID) != 1 {
		t.Fatal("the bus has no job.change.kept frame")
	}
}

func TestUndoRestoresFile(t *testing.T) {
	f := newFixture(t)
	ctx := context.Background()
	c := f.record(t, changedMD, "upload")
	undone, err := f.svc.Undo(ctx, c.ID, jobchanges.Decision{By: "fritz"})
	r := f.files.restores
	if err != nil || len(r) != 1 || r[0].jobID != f.row.ID || string(r[0].before) != stepsMD || r[0].ifHash != c.AfterHash {
		t.Fatalf("undo: %v restores %+v", err, r)
	}
	if undone.Status != jobchanges.StatusUndone || undone.DecidedBy != "fritz" || undone.Revision != 2 || undone.CheckRun != nil {
		t.Fatalf("undone: %+v", undone)
	}
	if file, err := os.ReadFile(f.row.Path); err != nil || string(file) != stepsMD {
		t.Fatalf("the file after the undo: %v\n%s", err, file)
	}
	// The restore makes no record, so an undo is final.
	if list, _, err := f.svc.List(ctx, jobchanges.ListOpts{JobID: f.row.ID, Status: "all"}); err != nil || len(list) != 1 {
		t.Fatalf("the undo made a record: %v %d", err, len(list))
	}
	if _, err := f.svc.Undo(ctx, c.ID, jobchanges.Decision{}); !errors.Is(err, jobchanges.ErrDecided) {
		t.Fatalf("a second undo: %v, want ErrDecided", err)
	}
	if count(t, f.st, `SELECT COUNT(*) FROM event_log WHERE topic='job.change.undone' AND entity_id=?`, c.ID) != 1 {
		t.Fatal("the bus has no job.change.undone frame")
	}
}

func TestUndoBlockedByNewerChange(t *testing.T) {
	f := newFixture(t)
	ctx := context.Background()
	first := f.record(t, changedMD, "upload")
	second := f.record(t, strings.Replace(changedMD, "run: pg_dump", "run: pg_dumpall", 1), "dump")
	_, err := f.svc.Undo(ctx, first.ID, jobchanges.Decision{})
	var blocked *jobchanges.UndoBlockedError
	if !errors.As(err, &blocked) || blocked.ID != first.ID || strings.Join(blocked.Newer, ",") != second.ID ||
		err.Error() != "job changed after "+first.ID+"; undo "+second.ID+" first" {
		t.Fatalf("undo of the first change: %v, want an UndoBlockedError that names the second", err)
	}
	if file, _ := os.ReadFile(f.row.Path); !strings.Contains(string(file), "pg_dumpall") || len(f.files.restores) != 1 {
		t.Fatalf("the blocked undo changed the file:\n%s", file)
	}
	got, err := f.svc.Get(ctx, first.ID)
	if err != nil || got.CanUndo || strings.Join(got.UndoBlockedBy, ",") != second.ID {
		t.Fatalf("the first change: %v can_undo %v blocked by %v", err, got.CanUndo, got.UndoBlockedBy)
	}
	// The newest change goes first, then the one before it.
	for _, id := range []string{second.ID, first.ID} {
		if _, err := f.svc.Undo(ctx, id, jobchanges.Decision{By: "fritz"}); err != nil {
			t.Fatalf("undo %s: %v", id, err)
		}
	}
	if file, err := os.ReadFile(f.row.Path); err != nil || string(file) != stepsMD {
		t.Fatalf("the file after both undos: %v\n%s", err, file)
	}
	// A change of a job that a person edited after it cannot come back, and no
	// newer change is there to undo.
	third := f.record(t, changedMD, "upload")
	if err := os.WriteFile(f.row.Path, []byte(stepsMD+"# a person edited this\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	if _, err := f.svc.Undo(ctx, third.ID, jobchanges.Decision{}); !errors.Is(err, workspaces.ErrPrecondition) {
		t.Fatalf("an edit by a person: %v, want ErrPrecondition", err)
	}
	if got, err := f.svc.Get(ctx, third.ID); err != nil || got.CanUndo || len(got.UndoBlockedBy) != 0 {
		t.Fatalf("a change that a person's edit blocks: %v can_undo %v", err, got.CanUndo)
	}
}

func TestCheckRun(t *testing.T) {
	f := newFixture(t)
	ctx := context.Background()
	// A run before the change is no check run.
	f.newRun(t, nil)
	c := f.record(t, changedMD, "upload")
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

func TestLatestAndOpenByStep(t *testing.T) {
	f := newFixture(t)
	ctx := context.Background()
	upload := f.record(t, changedMD, "upload")
	dump := f.record(t, strings.Replace(changedMD, "run: pg_dump", "run: pg_dumpall", 1), "dump")
	uploadAgain := f.record(t, strings.Replace(changedMD, "run: rclone copy", "run: rclone sync", 1), "upload")
	byStep, err := f.svc.OpenByStep(ctx, f.row.ID)
	if err != nil || len(byStep) != 2 || byStep["upload"].ID != uploadAgain.ID || byStep["dump"].ID != dump.ID {
		t.Fatalf("open by step: %v %s", err, stepIDs(byStep))
	}
	if latest, err := f.svc.Latest(ctx, f.row.ID, ""); err != nil || latest.ID != uploadAgain.ID {
		t.Fatalf("the newest open change: %v %+v", err, latest)
	}
	if _, err := f.svc.Latest(ctx, "job_other", ""); !errors.Is(err, jobchanges.ErrNotFound) {
		t.Fatalf("a job with no change: %v, want ErrNotFound", err)
	}
	if _, err := f.svc.Keep(ctx, uploadAgain.ID, jobchanges.Decision{By: "fritz"}); err != nil {
		t.Fatal(err)
	}
	if latest, err := f.svc.Latest(ctx, f.row.ID, jobchanges.StatusOpen); err != nil || latest.ID != dump.ID {
		t.Fatalf("after a keep, the newest open change: %v %+v", err, latest)
	}
	if kept, err := f.svc.Latest(ctx, f.row.ID, jobchanges.StatusKept); err != nil || kept.ID != uploadAgain.ID || kept.Diff == "" {
		t.Fatalf("the newest kept change: %v %+v", err, kept)
	}
	if _, err := f.svc.Latest(ctx, f.row.ID, jobchanges.StatusUndone); !errors.Is(err, jobchanges.ErrNotFound) {
		t.Fatalf("an undone change: %v, want ErrNotFound", err)
	}
	// The older change of upload is still open under the kept one, with the change of dump.
	if byStep, err = f.svc.OpenByStep(ctx, f.row.ID); err != nil || len(byStep) != 2 || byStep["upload"].ID != upload.ID || byStep["dump"].ID != dump.ID {
		t.Fatalf("open by step after the keep: %v %s", err, stepIDs(byStep))
	}
	// The change of the first upload is still open, below the newer one.
	if list, _, err := f.svc.List(ctx, jobchanges.ListOpts{JobID: f.row.ID}); err != nil || len(list) != 2 || list[1].ID != upload.ID {
		t.Fatalf("the open changes, newest first: %v %+v", err, list)
	}
}

// stepIDs lists each step of the map with the id of its change.
func stepIDs(m map[string]jobchanges.Change) string {
	out := make([]string, 0, len(m))
	for step, c := range m {
		out = append(out, step+"="+c.ID)
	}
	return strings.Join(out, " ")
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
	if list, _, err := f.svc.List(ctx, jobchanges.ListOpts{WorkspaceID: "ws1", Status: "all"}); err != nil || len(list) != 1 || list[0].ID != open.ID {
		t.Fatalf("after the prune: %v %+v", err, list)
	}
}
