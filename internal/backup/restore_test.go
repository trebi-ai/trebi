package backup_test

import (
	"context"
	"crypto/sha256"
	"errors"
	"fmt"
	"io/fs"
	"maps"
	"os"
	"path/filepath"
	"runtime"
	"slices"
	"testing"

	"github.com/trebi-ai/trebi/internal/backup"
	"github.com/trebi-ai/trebi/internal/backup/backuptest"
	"github.com/trebi-ai/trebi/internal/backup/format"
	"github.com/trebi-ai/trebi/internal/moves"
	"github.com/trebi-ai/trebi/internal/pauses"
	"github.com/trebi-ai/trebi/internal/platform"
	"github.com/trebi-ai/trebi/internal/store"
)

// work is what runs on the machine: the processes of the runs, of the chats
// and of the apps.
type work struct {
	st      *store.Store
	calls   []string
	holding bool
}

type runsOf struct{ *work }

func (w runsOf) Kill(_ context.Context, id string) error {
	w.calls = append(w.calls, "kill "+id)
	_, err := w.st.DB().Exec(`UPDATE runs SET status = 'exited' WHERE id = ?`, id)
	return err
}

type chatsOf struct{ *work }

func (w chatsOf) Close(_ context.Context, id string) error {
	w.calls = append(w.calls, "close "+id)
	_, err := w.st.DB().Exec(`UPDATE assistant_sessions SET status = 'closed' WHERE conversation_id = ?`, id)
	return err
}

func (w *work) Hold(context.Context, string) (func(), error) {
	w.holding = true
	return func() { w.holding = false }, nil
}
func (w *work) Retire(context.Context, string) error             { return nil }
func (w *work) LockData(context.Context, string) (func(), error) { return func() {}, nil }
func (w *work) Adopt(context.Context, string) error {
	w.calls = append(w.calls, "adopt")
	return nil
}

func (f *fixture) exec(q string) {
	f.t.Helper()
	_, err := f.st.DB().Exec(q)
	f.must(err)
}

// day2 changes the workspace after its backup.
func (f *fixture) day2(dir string) {
	f.t.Helper()
	f.write(filepath.Join(dir, "notes.txt"), 200)
	f.write(filepath.Join(dir, "new.txt"), 10)
	f.exec(`INSERT INTO runs (id, workspace_id, job_id, status, trace_id, started_at, updated_at) VALUES ('r2', 'ws_1', 'jb_1', 'complete', 'r2', 't', 't')`)
}

// state gives the files and the runs of a workspace folder and its store.
func (f *fixture) state(dir string) map[string]string {
	f.t.Helper()
	out := map[string]string{}
	f.must(filepath.WalkDir(dir, func(p string, d fs.DirEntry, err error) error {
		if err != nil || d.IsDir() {
			return err
		}
		b, err := os.ReadFile(p)
		rel, _ := filepath.Rel(dir, p)
		out[rel] = fmt.Sprintf("%x", sha256.Sum256(b))
		return err
	}))
	rows, err := f.st.DB().Query(`SELECT id FROM runs`)
	f.must(err)
	defer rows.Close()
	for rows.Next() {
		var id string
		f.must(rows.Scan(&id))
		out["run "+id] = ""
	}
	return out
}

func (f *fixture) same(got, want map[string]string) {
	f.t.Helper()
	for _, name := range slices.Sorted(maps.Keys(got)) {
		if sum, ok := want[name]; !ok || sum != got[name] {
			f.t.Errorf("%s is not as it was (it was there: %v)", name, ok)
		}
	}
	for name := range want {
		if _, ok := got[name]; !ok {
			f.t.Errorf("%s is gone", name)
		}
	}
}

func (f *fixture) restore(req backup.RestoreRequest) backup.Op {
	f.t.Helper()
	op, err := f.svc.Restore(context.Background(), req)
	f.must(err)
	return f.wait(op)
}

// first is the request for the first backup of ws_1.
func (f *fixture) first() backup.RestoreRequest {
	f.t.Helper()
	id, _ := f.cloud.Commits("ws_1")[0]["id"].(string)
	return backup.RestoreRequest{Items: []backup.RestoreItem{{Set: "ws_1", Day: id}}}
}

// free checks that nothing holds the workspace, but for the pauses that want names.
func (f *fixture) free(want ...pauses.Source) {
	f.t.Helper()
	active, err := f.opts.Pauses.Active(context.Background())
	f.must(err)
	got := []pauses.Source{}
	for _, p := range active {
		got = append(got, p.Source)
	}
	if !slices.Equal(got, want) {
		f.t.Errorf("pauses = %v, want %v", got, want)
	}
	if busy, err := moves.Restoring(context.Background(), f.st, "ws_1"); err != nil || busy {
		f.t.Errorf("the workspace still restores (err %v)", err)
	}
	if f.work.holding {
		f.t.Error("the apps are on hold")
	}
	left, err := filepath.Glob(filepath.Join(f.home, "tmp", "*"))
	f.must(err)
	if len(left) > 0 {
		f.t.Errorf("work folders stay: %v", left)
	}
}

func (f *fixture) refused(req backup.RestoreRequest, code string) *backup.Fault {
	f.t.Helper()
	_, err := f.svc.Restore(context.Background(), req)
	var fault *backup.Fault
	if !errors.As(err, &fault) || fault.Code != code {
		f.t.Fatalf("the restore gives %v, want %s", err, code)
	}
	return fault
}

func TestRestoreTwiceSameDay(t *testing.T) {
	f, dir := newRestoreFixture(t)
	day1 := f.state(dir)
	f.done(f.run("ws_1"))
	req := f.first()
	f.day2(dir)
	day2 := f.state(dir)
	op := f.restore(req)
	f.done(op)
	if op.Kind != backup.KindRestore || op.Items[0].State != backup.OpDone || op.DoneBytes != op.TotalBytes {
		t.Errorf("operation = %+v", op)
	}
	f.same(f.state(dir), day1)
	f.free(pauses.SourceRestore)
	if n := len(f.cloud.Commits("ws_1")); n != 2 {
		t.Fatalf("%d backups, want the day and the state before the restore", n)
	}

	f.day2(dir)
	f.done(f.restore(req))
	f.same(f.state(dir), day1)

	// The state before the first restore is a backup of its own.
	id, _ := f.cloud.Commits("ws_1")[1]["id"].(string)
	paused := false
	f.done(f.restore(backup.RestoreRequest{Items: []backup.RestoreItem{{Set: "ws_1", Day: id}}, KeepPaused: &paused}))
	f.same(f.state(dir), day2)
	f.free()
}

// TestRestoreSendsNothingAgain: the cloud has the files of a restore in
// place already, also when a newer backup did not have them.
func TestRestoreSendsNothingAgain(t *testing.T) {
	f, dir := newRestoreFixture(t)
	f.write(filepath.Join(dir, "big.bin"), 20<<20)
	f.done(f.run("ws_1"))
	f.must(os.Remove(filepath.Join(dir, "big.bin")))
	f.done(f.run("ws_1"))
	f.done(f.restore(f.first()))
	before := f.cloud.Puts()
	f.done(f.run("ws_1"))
	if n := f.cloud.Puts() - before; n != 1 {
		t.Errorf("the backup after a restore sent %d packs, want 1", n)
	}
}

// TestRestoreFaults: a fault or a stop at each step before the change leaves
// the workspace as it was, and its jobs can start.
func TestRestoreFaults(t *testing.T) {
	f, dir := newRestoreFixture(t)
	f.done(f.run("ws_1"))
	req := f.first()
	f.day2(dir)
	before := f.state(dir)
	for _, step := range []string{"free", "saved", "stage", "staged", "get", "swap", "renamed", "rows", "commit"} {
		f.opts.FailRestore = func(at string) error {
			if at == step {
				return errors.New("fault")
			}
			return nil
		}
		f.start()
		if op := f.restore(req); op.State != backup.OpFailed || op.Items[0].Error == nil {
			t.Errorf("%s: operation = %+v", step, op)
		}
		f.same(f.state(dir), before)
		f.free()

		f.crash(step, req)
		f.same(f.state(dir), before)
		f.free()
		if t.Failed() {
			t.Fatalf("at the step %s", step)
		}
	}
}

// crash ends the restore at a step as a stop of the process does, and starts Trebi again.
func (f *fixture) crash(step string, req backup.RestoreRequest) (op backup.Op) {
	f.t.Helper()
	stopped := make(chan struct{})
	f.opts.FailRestore = func(at string) error {
		if at == step {
			close(stopped)
			runtime.Goexit()
		}
		return nil
	}
	f.start()
	op, err := f.svc.Restore(context.Background(), req)
	f.must(err)
	<-stopped
	f.svc.Close()
	f.work.holding = false // the process that held the apps is gone
	f.opts.FailRestore = nil
	f.start()
	f.must(f.svc.RecoverRestores(context.Background()))
	f.must(f.svc.Recover(context.Background()))
	op, err = f.svc.Op(context.Background(), op.ID)
	f.must(err)
	return op
}

func TestRestoreCrashAfterChange(t *testing.T) {
	f, dir := newRestoreFixture(t)
	day1 := f.state(dir)
	f.done(f.run("ws_1"))
	f.day2(dir)
	f.done(f.crash("done", f.first()))
	f.same(f.state(dir), day1)
	f.free(pauses.SourceRestore)
}

func TestRestoreBusy(t *testing.T) {
	f, dir := newRestoreFixture(t)
	day1 := f.state(dir)
	f.done(f.run("ws_1"))
	f.exec(`INSERT INTO runs (id, workspace_id, job_id, status, trace_id, started_at, updated_at) VALUES ('r_live', 'ws_1', 'jb_1', 'running', 'r', 't', 't')`)
	f.exec(`INSERT INTO conversations (id, workspace_id, key, title, created_at, updated_at) VALUES ('cv_1', 'ws_1', 'a', 'A', 't', 't'), ('cv_2', 'ws_1', 'b', 'B', 't', 't')`)
	f.exec(`INSERT INTO assistant_sessions (conversation_id, workspace_id, harness, mode, status, created_at, updated_at) VALUES ('cv_1', 'ws_1', 'x', 'x', 'waiting', 't', 't'), ('cv_2', 'ws_1', 'x', 'x', 'idle', 't', 't')`)
	req := f.first()
	if fault := f.refused(req, backup.CodeBusy); fault.Runs != 2 {
		t.Errorf("fault = %+v, want 2 runs", fault)
	}
	f.free()
	req.StopRuns = true
	f.done(f.restore(req))
	if want := []string{"kill r_live", "close cv_1", "close cv_2", "adopt"}; !slices.Equal(f.work.calls, want) {
		t.Errorf("calls = %v, want %v", f.work.calls, want)
	}
	f.same(f.state(dir), day1)
}

func TestRestoreNoSpace(t *testing.T) {
	f, _ := newRestoreFixture(t)
	f.done(f.run("ws_1"))
	f.opts.Volume = func(string) (platform.Volume, error) { return platform.Volume{ID: 1, Free: 8 << 20}, nil }
	f.start()
	fault := f.refused(f.first(), backup.CodeNoSpace)
	// The files of 2 MiB, and one pack.
	if fault.FreeBytes != 8<<20 || fault.NeedBytes < 10<<20 || fault.NeedBytes > 15<<20 {
		t.Errorf("fault = %+v", fault)
	}
	f.free()
}

func TestRestoreBadPiece(t *testing.T) {
	f, dir := newRestoreFixture(t)
	f.done(f.run("ws_1"))
	req := f.first()
	f.day2(dir)
	before := f.state(dir)
	pack, _ := f.cloud.Commits("ws_1")[0]["packs"].([]any)[0].(string)
	data := slices.Clone(f.cloud.Pack(pack))
	data[len(data)/2]++
	for _, broken := range [][]byte{data, nil} {
		f.cloud.SetPack(pack, broken)
		_ = f.refused(req, backup.CodeBadBackup)
		f.same(f.state(dir), before)
		f.free()
	}
}

func TestRestoreKeepsUserPause(t *testing.T) {
	f, dir := newRestoreFixture(t)
	f.done(f.run("ws_1"))
	f.day2(dir)
	_, _, err := f.opts.Pauses.Set(context.Background(), pauses.SetOpts{Scope: pauses.ScopeWorkspace, Target: "ws_1", Note: "mine"})
	f.must(err)
	req := f.first()
	paused := false
	req.KeepPaused = &paused
	f.opts.FailRestore = func(step string) error {
		if step == "rows" {
			return errors.New("fault")
		}
		return nil
	}
	f.start()
	if op := f.restore(req); op.State != backup.OpFailed {
		t.Errorf("operation = %+v", op)
	}
	f.free(pauses.SourceUser)
	f.opts.FailRestore = nil
	f.start()
	f.done(f.restore(req))
	f.free(pauses.SourceUser)
}

// TestRestoreSavesFileFirst: with no plan, a file keeps the state before the
// restore, also when the folder of the workspace is gone.
func TestRestoreSavesFileFirst(t *testing.T) {
	f, dir := newRestoreFixture(t)
	day1 := f.state(dir)
	f.done(f.run("ws_1"))
	req := f.first()
	f.opts.Entitled = func() bool { return false }
	f.start()
	kept := func() []string {
		list, err := filepath.Glob(filepath.Join(f.home, "backups", "before-restore", "*"))
		f.must(err)
		return list
	}
	f.day2(dir)
	day2 := f.state(dir)
	f.done(f.restore(req))
	f.same(f.state(dir), day1)
	list := kept()
	if len(list) != 1 || len(f.cloud.Commits("ws_1")) != 1 {
		t.Fatalf("files = %v, %d backups", list, len(f.cloud.Commits("ws_1")))
	}
	f.done(f.restore(backup.RestoreRequest{File: list[0]}))
	f.same(f.state(dir), day2)

	f.must(os.RemoveAll(dir))
	f.setClock(f.clock().AddDate(0, 0, 1))
	f.done(f.restore(req))
	f.same(f.state(dir), day1)
	if again := kept(); len(again) != 1 || again[0] == list[0] {
		t.Errorf("files = %v, want the newest one", again)
	}
}

// backupFile makes a backup file that holds only a manifest.
func (f *fixture) backupFile(kind string, manifest map[string]any) string {
	f.t.Helper()
	text, err := f.svc.RevealKey()
	f.must(err)
	key, err := format.ParseKey(text)
	f.must(err)
	path := filepath.Join(f.t.TempDir(), "a.trebi-backup")
	out, err := os.Create(path)
	f.must(err)
	defer out.Close()
	backuptest.WriteFile(f.t, out, key, format.Root{Set: "ws_1", Kind: kind, Name: "Sling"}, manifest)
	return path
}

func TestRestoreNewerRefused(t *testing.T) {
	f, dir := newRestoreFixture(t)
	before := f.state(dir)
	for name, m := range map[string]map[string]any{
		backup.CodeNewerVersion: {"version": moves.Version, "move_id": "x", "schema_version": store.SchemaVersion + 1, "workspace": map[string]any{"id": "ws_1", "path": "/x/sling"}},
		backup.CodeBadBackup:    {"version": "trebi-move/9"},
	} {
		_ = f.refused(backup.RestoreRequest{File: f.backupFile(moves.KindWorkspace, m)}, name)
	}
	f.same(f.state(dir), before)
	f.free()
}

// newRestoreFixture is a machine with backups that are on, and the workspace ws_1.
func newRestoreFixture(t *testing.T) (f *fixture, dir string) {
	t.Helper()
	f = newFixture(t)
	on := true
	_, err := f.svc.Set(context.Background(), backup.Patch{Enabled: &on})
	f.must(err)
	dir = f.workspace("ws_1", map[string]int{"agents/bob/AGENT.md": 50, "a.bin": 2 << 20, "notes.txt": 100})
	f.exec(`INSERT INTO runs (id, workspace_id, job_id, status, trace_id, started_at, updated_at) VALUES ('r1', 'ws_1', 'jb_1', 'complete', 'r1', '2026-12-01T10:00:00Z', 't')`)
	return f, dir
}
