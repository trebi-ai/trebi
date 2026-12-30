package backup_test

import (
	"context"
	"encoding/json"
	"math/rand/v2"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/trebi-ai/trebi/internal/backup"
	"github.com/trebi-ai/trebi/internal/backup/backuptest"
	"github.com/trebi-ai/trebi/internal/backup/format"
	"github.com/trebi-ai/trebi/internal/cloudlink"
	"github.com/trebi-ai/trebi/internal/connectors"
	"github.com/trebi-ai/trebi/internal/home"
	"github.com/trebi-ai/trebi/internal/hometest"
	"github.com/trebi-ai/trebi/internal/machines"
	"github.com/trebi-ai/trebi/internal/moves"
	"github.com/trebi-ai/trebi/internal/pauses"
	"github.com/trebi-ai/trebi/internal/schedule"
	"github.com/trebi-ai/trebi/internal/store"
	"github.com/trebi-ai/trebi/internal/storetest"
	"github.com/trebi-ai/trebi/internal/waittest"
	"github.com/trebi-ai/trebi/internal/workspaces"
)

func TestMain(m *testing.M) { hometest.Main(m) }

const machineSet = "machine-" + backuptest.DeviceID

// fixture is one machine with its own home, linked to a cloud in memory.
type fixture struct {
	t     *testing.T
	home  string
	root  string // the folder for new workspaces
	st    *store.Store
	cloud *backuptest.Cloud
	svc   *backup.Service
	opts  backup.Options
	work  *work

	mu  sync.Mutex
	now time.Time
}

func (f *fixture) must(err error) {
	f.t.Helper()
	if err != nil {
		f.t.Fatal(err)
	}
}

func (f *fixture) clock() time.Time {
	f.mu.Lock()
	defer f.mu.Unlock()
	return f.now
}

func (f *fixture) setClock(at time.Time) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.now = at
}

// workspace makes a workspace with files of random bytes.
func (f *fixture) workspace(id string, files map[string]int) (dir string) {
	f.t.Helper()
	dir = f.t.TempDir()
	_, err := f.st.DB().Exec(`INSERT INTO workspaces (id, name, handle, path, created_at, updated_at) VALUES (?, ?, ?, ?, 't', 't')`, id, "Work "+id, id, dir)
	f.must(err)
	for name, size := range files {
		f.write(filepath.Join(dir, name), size)
	}
	return dir
}

func (f *fixture) write(path string, size int) {
	f.t.Helper()
	b := make([]byte, size)
	for i := range b {
		b[i] = byte(rand.Uint32())
	}
	f.must(os.MkdirAll(filepath.Dir(path), 0o700))
	f.must(os.WriteFile(path, b, 0o600))
	old := time.Now().Add(-time.Hour)
	f.must(os.Chtimes(path, old, old))
}

// run backs up a set, or all sets, and waits for the end.
func (f *fixture) run(set string) backup.Op {
	f.t.Helper()
	op, err := f.svc.Run(context.Background(), set)
	f.must(err)
	return f.wait(op)
}

func (f *fixture) wait(op backup.Op) backup.Op {
	f.t.Helper()
	waittest.Until(f.t, "the operation ends", func() bool {
		var err error
		op, err = f.svc.Op(context.Background(), op.ID)
		f.must(err)
		return op.State != backup.OpRunning
	})
	return op
}

func (f *fixture) done(op backup.Op) {
	f.t.Helper()
	if op.State != backup.OpDone {
		f.t.Fatalf("operation = %+v, error = %+v", op, op.Error)
	}
}

func (f *fixture) set(id string) backup.Set {
	f.t.Helper()
	st, err := f.svc.Status(context.Background())
	f.must(err)
	i := slices.IndexFunc(st.Sets, func(s backup.Set) bool { return s.Set == id })
	if i < 0 {
		f.t.Fatalf("no set %s in %+v", id, st.Sets)
	}
	return st.Sets[i]
}

func TestBackupSendsOnlyNew(t *testing.T) {
	f := newFixture(t)
	dir := f.workspace("ws_1", map[string]int{"data/a.bin": 20 << 20, "data/deep/b.bin": 20 << 20, "c.txt": 100})
	f.done(f.run(""))
	first := f.cloud.Puts()
	if first < 5 || len(f.cloud.Commits("ws_1")) != 1 || len(f.cloud.Commits(machineSet)) != 1 {
		t.Fatalf("%d packs, %d and %d backups", first, len(f.cloud.Commits("ws_1")), len(f.cloud.Commits(machineSet)))
	}
	f.write(filepath.Join(dir, "c.txt"), 200)
	f.done(f.run("ws_1"))
	if n := f.cloud.Puts() - first; n != 1 {
		t.Errorf("one changed file sent %d packs, want 1", n)
	}

	set := f.set("ws_1")
	if set.LastAt == nil || !set.LastAt.Equal(f.clock()) || set.Bytes < 40<<20 || set.Missed != 0 || set.Error != nil {
		t.Errorf("set = %+v", set)
	}
	sizes, err := f.svc.Storage(context.Background())
	f.must(err)
	got := map[string]backup.Folder{}
	for _, x := range sizes.Folders {
		got[x.Path] = x
	}
	if d := got["data"]; d.Files != 2 || d.DiskBytes != 40<<20 || d.Bytes < 39<<20 || d.Bytes > 41<<20 || got["data/deep"].Files != 1 {
		t.Errorf("folders = %+v", sizes.Folders)
	}

	// A new index gives the same: the packs of the cloud name their pieces.
	_, err = f.st.DB().Exec(`DELETE FROM backup_pieces`)
	f.must(err)
	_, err = f.st.DB().Exec(`DELETE FROM backup_piece_uses`)
	f.must(err)
	before := f.cloud.Puts()
	f.done(f.run("ws_1"))
	if n := f.cloud.Puts() - before; n != 1 {
		t.Errorf("a lost index sent %d packs, want 1", n)
	}

	account, err := f.svc.Sets(context.Background())
	f.must(err)
	if !account.KeyOK || len(account.Sets) != 2 || account.Sets[0].Name != "Work ws_1" {
		t.Errorf("account = %+v", account)
	}
	key, err := f.svc.RevealKey()
	f.must(err)
	for _, text := range []string{key, strings.ReplaceAll(key, "-", ""), "Work ws_1"} {
		if strings.Contains(f.cloud.Seen(), text) {
			t.Errorf("the cloud saw %q", text)
		}
	}
}

func TestBackupNoRoom(t *testing.T) {
	f := newFixture(t)
	f.workspace("ws_big", map[string]int{"a.bin": 50 << 20})
	f.workspace("ws_small", map[string]int{"a.txt": 1000})
	f.cloud.SetQuota(10 << 20)
	f.done(f.run("ws_small"))
	puts := f.cloud.Puts()
	op := f.run("ws_big")
	if op.State != backup.OpFailed || op.Error.Code != backup.CodeNoRoom {
		t.Fatalf("operation = %+v", op)
	}
	set := f.set("ws_big")
	if set.Error == nil || set.Error.Code != backup.CodeNoRoom || set.Error.NeedBytes < 50<<20 || set.Missed != 1 || set.LastAt != nil {
		t.Errorf("set = %+v, error = %+v", set, set.Error)
	}
	if n := f.cloud.Puts() - puts; n != 0 || len(f.cloud.Commits("ws_big")) != 0 {
		t.Errorf("a set with no room sent %d packs", n)
	}
	// The other sets of the same operation commit.
	if op = f.run(""); op.State != backup.OpFailed || len(f.cloud.Commits("ws_small")) != 2 || len(f.cloud.Commits(machineSet)) != 1 {
		t.Errorf("operation = %+v", op)
	}
	if set = f.set("ws_big"); set.Missed != 1 {
		t.Errorf("two tries of one day count %d days", set.Missed)
	}
}

func TestBackupMissingPack(t *testing.T) {
	f := newFixture(t)
	f.workspace("ws_1", map[string]int{"a.bin": 20 << 20})
	f.done(f.run("ws_1"))
	lost := f.cloud.Commits("ws_1")[0]["packs"].([]any)[0].(string)

	// The cloud loses the pack before the backup.
	f.cloud.SetPack(lost, nil)
	f.done(f.run("ws_1"))
	if !f.whole("ws_1") {
		t.Error("the backup names a pack that the cloud does not hold")
	}
	// The cloud loses it between the check and the commit.
	packs := f.cloud.Commits("ws_1")[1]["packs"].([]any)
	var once sync.Once
	f.cloud.OnPut(func() { once.Do(func() { f.cloud.SetPack(packs[0].(string), nil) }) })
	f.done(f.run("ws_1"))
	if len(f.cloud.Commits("ws_1")) != 3 || !f.whole("ws_1") {
		t.Error("the backup did not send the lost pack again")
	}
}

// whole tells that the cloud holds each pack of the newest backup of the set.
func (f *fixture) whole(set string) bool {
	f.t.Helper()
	list := f.cloud.Commits(set)
	for _, id := range list[len(list)-1]["packs"].([]any) {
		if f.cloud.Pack(id.(string)) == nil {
			return false
		}
	}
	return true
}

func TestBackupCanceled(t *testing.T) {
	f := newFixture(t)
	dir := f.workspace("ws_1", map[string]int{"a.bin": 1000})
	f.done(f.run("ws_1"))
	good := f.set("ws_1").LastAt
	f.setClock(f.clock().Add(time.Hour))
	f.write(filepath.Join(dir, "b.bin"), 20<<20)

	arrived, release := make(chan struct{}, 10), make(chan struct{})
	defer close(release)
	f.cloud.OnPut(func() { arrived <- struct{}{}; <-release })
	op, err := f.svc.Run(context.Background(), "ws_1")
	f.must(err)
	<-arrived
	if again, err := f.svc.Run(context.Background(), ""); err != nil || again.ID != op.ID {
		t.Errorf("a second run gives %s (%v), want %s", again.ID, err, op.ID)
	}
	op, err = f.svc.Cancel(context.Background(), op.ID)
	f.must(err)
	if op.State != backup.OpCanceled || op.EndedAt == nil {
		t.Errorf("operation = %+v", op)
	}
	if set := f.set("ws_1"); set.LastAt == nil || !set.LastAt.Equal(*good) || set.Missed != 0 {
		t.Errorf("set = %+v", set)
	}
	if n := len(f.cloud.Commits("ws_1")); n != 1 {
		t.Errorf("%d backups, want 1", n)
	}
}

func TestDeadSpace(t *testing.T) {
	f := newFixture(t)
	dir := f.workspace("ws_1", map[string]int{"a.bin": 6 << 20, "z.bin": 3 << 20})
	f.done(f.run("ws_1"))
	old := f.cloud.Commits("ws_1")[0]["packs"].([]any)
	f.write(filepath.Join(dir, "a.bin"), 100) // the first pack now holds more dead bytes than live ones
	f.done(f.run("ws_1"))
	f.done(f.run("ws_1"))
	now := f.cloud.Commits("ws_1")[2]["packs"].([]any)
	if slices.Contains(now, old[0]) {
		t.Errorf("the backup still uses the pack %v", old[0])
	}
	if !f.whole("ws_1") {
		t.Error("the backup is not whole")
	}
}

func TestSaveFileOpens(t *testing.T) {
	f := newFixture(t)
	f.workspace("ws_1", map[string]int{"a.bin": 12 << 20})
	f.must(f.svc.LeaveOut(context.Background(), "ws_1", "gone/", true))
	op, err := f.svc.SaveFile(context.Background(), "ws_1", "")
	f.must(err)
	op = f.wait(op)
	f.done(op)
	if !op.FileReady || f.cloud.Puts() != 0 {
		t.Errorf("ready = %v, %d packs in the cloud", op.FileReady, f.cloud.Puts())
	}
	file, err := os.Open(home.SavedBackupPath(op.ID))
	f.must(err)
	defer file.Close()
	info, err := file.Stat()
	f.must(err)
	text, err := f.svc.RevealKey()
	f.must(err)
	key, err := format.ParseKey(text)
	f.must(err)
	r, err := format.OpenFile(file, info.Size(), key)
	f.must(err)
	body, err := r.Piece(r.Root())
	f.must(err)
	var root format.Root
	f.must(json.Unmarshal(body, &root))
	if root.V != 1 || root.Set != "ws_1" || root.Kind != moves.KindWorkspace || root.Name != "Work ws_1" || root.StreamBytes < 12<<20 || !slices.Equal(root.LeftOut, []string{"gone"}) {
		t.Errorf("root = %+v", root)
	}
	total := int64(0)
	for _, list := range root.Pieces {
		b, err := r.Piece(list)
		f.must(err)
		for ; len(b) > 0; b = b[format.PieceRecordSize:] {
			id, raw, _, err := format.ParsePieceRecord(b[:format.PieceRecordSize])
			f.must(err)
			plain, err := r.Piece(id)
			f.must(err)
			if len(plain) != raw {
				t.Fatalf("piece %s has %d bytes, want %d", id, len(plain), raw)
			}
			total += int64(raw)
		}
	}
	if total != root.StreamBytes {
		t.Errorf("the pieces have %d bytes, want %d", total, root.StreamBytes)
	}
	other, err := format.NewKey()
	f.must(err)
	if _, err := format.OpenFile(file, info.Size(), other); err != format.ErrOtherKey { //nolint:errorlint // the exact error
		t.Errorf("another key gives %v", err)
	}
}

// settle runs the schedule at a time and waits for what it starts.
func (f *fixture) settle(at time.Time) {
	f.t.Helper()
	f.setClock(at)
	f.must(f.svc.Tick(context.Background()))
	waittest.Until(f.t, "the scheduled backup ends", func() bool {
		var n int
		f.must(f.st.DB().QueryRow(`SELECT COUNT(*) FROM backup_ops WHERE state = 'running'`).Scan(&n))
		return n == 0
	})
}

func (f *fixture) ops() (n int) {
	f.t.Helper()
	f.must(f.st.DB().QueryRow(`SELECT COUNT(*) FROM backup_ops`).Scan(&n))
	return n
}

func TestSchedule(t *testing.T) {
	f := newFixture(t)
	f.workspace("ws_1", map[string]int{"a.txt": 1000})
	zone, err := time.LoadLocation("America/New_York")
	f.must(err)
	at := func(day, hour, minute int) time.Time { return time.Date(2027, 3, day, hour, minute, 0, 0, zone) }

	f.settle(at(10, 12, 0))
	if n := f.ops(); n != 0 {
		t.Fatalf("a backup that is off ran %d times", n)
	}
	on := true
	if _, err := f.svc.Set(context.Background(), backup.Patch{Enabled: &on}); err != nil {
		t.Fatal(err)
	}
	for _, step := range []struct {
		name string
		at   time.Time
		want int // operations so far
	}{
		{"the first one starts at once", at(10, 12, 0), 1},
		{"the same day", at(10, 23, 0), 1},
		{"before the time", at(11, 2, 59), 1},
		{"after the time and the offset", at(11, 3, 30), 2},
		{"later that day", at(11, 9, 0), 2},
		{"a wake in the morning", at(12, 8, 0), 3},
		{"one run after the wake", at(12, 8, 1), 3},
		{"a wake after two nights", at(14, 1, 0), 4},
	} {
		f.settle(step.at)
		if n := f.ops(); n != step.want {
			t.Fatalf("%s: %d operations, want %d", step.name, n, step.want)
		}
	}
	// The clock goes from 2:00 to 3:00 in this night.
	for now := at(14, 1, 10); now.Before(at(15, 2, 0)); now = now.Add(20 * time.Minute) {
		f.settle(now)
	}
	if n := f.ops(); n != 5 {
		t.Errorf("the night of the clock change ran %d backups, want 1", n-4)
	}
	st, err := f.svc.Status(context.Background())
	f.must(err)
	if st.State != backup.StateIdle || st.NextAt == nil || st.NextAt.Before(at(15, 3, 0)) || !st.NextAt.Before(at(15, 3, 30)) {
		t.Errorf("state = %s, next = %v", st.State, st.NextAt)
	}

	// A failed backup tries again each hour, 3 times.
	f.cloud.SetDown(true)
	for now := at(15, 3, 30); now.Before(at(15, 12, 0)); now = now.Add(10 * time.Minute) {
		f.settle(now)
	}
	if n := f.ops(); n != 9 {
		t.Errorf("a failed night made %d tries, want 4", n-5)
	}
	if set := f.set("ws_1"); set.Missed != 1 || set.Error == nil {
		t.Errorf("set = %+v", set)
	}
}

func TestWeeklyCheck(t *testing.T) {
	f := newFixture(t)
	f.workspace("ws_1", map[string]int{"a.bin": 20 << 20})
	f.done(f.run("ws_1"))
	packs := f.cloud.Commits("ws_1")[0]["packs"].([]any)
	short, damaged := packs[0].(string), packs[1].(string)
	f.cloud.SetPack(short, f.cloud.Pack(short)[:1000])
	bytes := slices.Clone(f.cloud.Pack(damaged))
	bytes[100]++
	f.cloud.SetPack(damaged, bytes)
	f.must(f.svc.CheckWeekly(context.Background()))
	f.done(f.run("ws_1"))
	now := f.cloud.Commits("ws_1")[1]["packs"].([]any)
	if slices.Contains(now, packs[0]) || slices.Contains(now, packs[1]) || !slices.Contains(now, packs[2]) {
		t.Errorf("the packs %v became %v", packs, now)
	}
}

func newFixture(t *testing.T) *fixture {
	t.Helper()
	f := newMachine(t, backuptest.New(t), "Mini")
	f.must(f.svc.MakeKey(context.Background()))
	f.must(f.svc.KeySaved(context.Background()))
	return f
}

// newMachine makes a machine of the account, and the process runs as it from here on.
func newMachine(t *testing.T, cloud *backuptest.Cloud, name string) *fixture {
	t.Helper()
	home.SetBase(t.TempDir())
	t.Cleanup(func() { home.SetBase("") })
	st, err := storetest.OpenPath(filepath.Join(home.Base(), "trebi.db"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = st.Close() })
	f := &fixture{t: t, home: home.Base(), root: t.TempDir(), st: st, cloud: cloud, now: time.Date(2026, 12, 26, 12, 0, 0, 0, time.Local), work: &work{st: st}}
	link := cloudlink.New(st)
	link.Configure(cloudlink.Settings{APIURLs: []string{f.cloud.URL}})
	if _, err := link.Link(context.Background(), "ABCD-EFGH", name); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(link.Stop)
	ws := workspaces.New(st)
	f.opts = backup.Options{
		Cloud: link, Connections: connectors.New(st, ws, nil), Entitled: func() bool { return true }, Machines: machines.New(st, nil, nil, nil, link), Now: f.clock,
		Runs: runsOf{f.work}, Chats: chatsOf{f.work}, Apps: f.work, Pauses: pauses.New(st), Schedules: schedule.New(st),
	}
	f.start()
	return f
}

// use makes the process run as this machine again.
func (f *fixture) use() { home.SetBase(f.home) }

// start makes the service, as each start of Trebi does.
func (f *fixture) start() {
	f.svc = backup.New(f.st, workspaces.New(f.st).WithRoot(f.root), f.opts)
	f.t.Cleanup(f.svc.Close)
}
