package backup_test

import (
	"context"
	"maps"
	"os"
	"path/filepath"
	"slices"
	"testing"

	"github.com/trebi-ai/trebi/internal/backup"
	"github.com/trebi-ai/trebi/internal/state"
)

// agents gives ws_1 the agents bob and ann, each with a job and one state row,
// and a job at the top of the workspace.
func (f *fixture) agents(dir string) {
	f.t.Helper()
	for id, at := range map[string]string{
		"agt_00000000b0": "agents/bob/AGENT.md", "jb_00000000b1": "agents/bob/daily/JOB.md", "agt_00000000a0": "agents/ann/AGENT.md", "jb_00000000c1": "jobs/top/JOB.md",
	} {
		kind := "job"
		if filepath.Base(at) == "AGENT.md" {
			kind = "agent"
		}
		_, err := f.st.DB().Exec(`INSERT INTO job_index (id, workspace_id, name, path, kind, updated_at) VALUES (?, 'ws_1', ?, ?, ?, 't')`, id, id, filepath.Join(dir, at), kind)
		f.must(err)
		f.file(filepath.Join(dir, at), "---\nid: "+id+"\ndescription: day 1\n---\nWork.\n")
		f.put(id, "1")
	}
}

func (f *fixture) file(path, text string) {
	f.t.Helper()
	f.must(os.MkdirAll(filepath.Dir(path), 0o700))
	f.must(os.WriteFile(path, []byte(text), 0o600))
}

// put sets the state of an agent or a job.
func (f *fixture) put(owner, value string) {
	f.t.Helper()
	_, err := state.NewStore(f.st.DB(), state.Limits{}, nil, nil).Put(context.Background(), state.Owner{ID: owner, WorkspaceID: "ws_1"}, "c",
		[]state.Row{{Key: "k", Value: []byte(`{"day":` + value + `}`)}}, state.ModeUpsert)
	f.must(err)
}

func (f *fixture) values() map[string]string {
	f.t.Helper()
	rows, err := f.st.DB().Query(`SELECT owner_id, value FROM state_rows`)
	f.must(err)
	defer rows.Close()
	out := map[string]string{}
	for rows.Next() {
		var owner, value string
		f.must(rows.Scan(&owner, &value))
		out[owner] = value
	}
	return out
}

func TestPutBackAgent(t *testing.T) {
	f, dir := newRestoreFixture(t)
	f.agents(dir)
	f.write(filepath.Join(dir, ".git", "HEAD"), 20)
	day1 := f.state(dir)
	f.done(f.run("ws_1"))
	req := f.first()

	f.must(os.RemoveAll(filepath.Join(dir, "agents", "bob")))
	f.write(filepath.Join(dir, "agents", "bob", "later.txt"), 5)
	f.file(filepath.Join(dir, "agents", "ann", "AGENT.md"), "---\nid: agt_00000000a0\ndescription: day 2\n---\nWork.\n")
	f.write(filepath.Join(dir, ".git", "HEAD"), 21)
	f.file(filepath.Join(dir, "jobs", "top", "JOB.md"), "---\nid: jb_00000000c1\ndescription: day 2\n---\nWork.\n")
	f.day2(dir)
	for owner := range f.values() {
		f.put(owner, "2")
	}
	f.exec(`INSERT INTO runs (id, workspace_id, job_id, status, trace_id, started_at, updated_at) VALUES ('r_ann', 'ws_1', 'agt_00000000a0', 'running', 'r', 't', 't')`)
	day2 := f.state(dir)

	req.Parts = []string{"bob"}
	op := f.restore(req) // the run of ann goes on
	f.done(op)
	if op.TotalBytes > 1<<20 {
		t.Errorf("the restore of one agent read %d bytes", op.TotalBytes)
	}
	want := maps.Clone(day2)
	delete(want, "agents/bob/later.txt")
	for _, p := range []string{"agents/bob/AGENT.md", "agents/bob/daily/JOB.md"} {
		want[p] = day1[p]
	}
	f.same(f.state(dir), want)
	if got, want := f.values(), map[string]string{"agt_00000000b0": `{"day":1}`, "jb_00000000b1": `{"day":1}`, "agt_00000000a0": `{"day":2}`, "jb_00000000c1": `{"day":2}`}; !maps.Equal(got, want) {
		t.Errorf("state = %v, want %v", got, want)
	}

	// The shared files: a newer entry and the history of git stay.
	req.Parts = []string{"shared"}
	f.done(f.restore(req))
	for _, p := range []string{"a.bin", "notes.txt", "jobs/top/JOB.md"} {
		want[p] = day1[p]
	}
	f.same(f.state(dir), want)

	req.Parts = []string{"ann"}
	_ = f.refused(req, backup.CodeBusy)
	req.Parts = []string{"nobody"}
	if _, err := f.svc.Restore(context.Background(), req); err == nil {
		t.Error("a part that the backup does not have")
	}
}

func TestDayDetailChanged(t *testing.T) {
	f, dir := newRestoreFixture(t)
	f.agents(dir)
	f.done(f.run("ws_1"))
	first := f.first().Items[0].Day
	f.write(filepath.Join(dir, "agents", "bob", "AGENT.md"), 60) // changed
	f.write(filepath.Join(dir, "agents", "bob", "new.txt"), 5)
	f.must(os.Remove(filepath.Join(dir, "notes.txt")))
	f.done(f.run("ws_1"))
	f.exec(`INSERT INTO runs (id, workspace_id, job_id, status, trace_id, started_at, updated_at) VALUES ('r_now', 'ws_1', 'jb_1', 'running', 'r', '2026-12-29T10:00:00Z', 't')`)

	ctx := context.Background()
	got, err := f.svc.DayDetail(ctx, "ws_1", first)
	f.must(err)
	changed := map[string]int{}
	var order []string
	for _, p := range got.Parts {
		changed[p.Part] = *p.FilesChanged
		order = append(order, p.Name)
	}
	if want := map[string]int{"ann": 0, "bob": 2, "shared": 1}; !maps.Equal(changed, want) || !slices.IsSorted(order) {
		t.Errorf("parts = %v in the order %v, want %v", changed, order, want)
	}
	if want := (backup.Compare{RunsSince: 1, FilesChanged: 3, RunningNow: 1}); got.Compare != want || got.ID != first {
		t.Errorf("compare = %+v, want %+v", got.Compare, want)
	}
	newest, err := f.svc.DayDetail(ctx, "ws_1", "")
	f.must(err)
	if newest.ID == first || newest.Parts[0].FilesChanged != nil || newest.Compare.FilesChanged != 0 {
		t.Errorf("the newest day = %+v", newest)
	}
	files, err := f.svc.Files(ctx, "ws_1", first, "bob", "")
	f.must(err)
	if len(files.Files) != 2 || files.Files[0].Path != "agents/bob/AGENT.md" || files.Files[0].Size == 0 || files.Next != "" {
		t.Errorf("files = %+v", files)
	}
	files, err = f.svc.Files(ctx, "ws_1", first, "bob", files.Files[0].Path)
	f.must(err)
	if len(files.Files) != 1 {
		t.Errorf("the next page = %+v", files)
	}
}
