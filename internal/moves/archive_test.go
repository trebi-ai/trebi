package moves

import (
	"archive/tar"
	"bytes"
	"context"
	"database/sql"
	"errors"
	"io"
	"io/fs"
	"maps"
	"os"
	"path/filepath"
	"runtime"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/trebi-ai/trebi/internal/home"
	"github.com/trebi-ai/trebi/internal/secrets"
	"github.com/trebi-ai/trebi/internal/store"
	"github.com/trebi-ai/trebi/internal/storetest"
)

// TestEveryTableHasAMoveRule fails when a new table is neither moved nor
// skipped with a reason. Add the table to tables or skipped.
func TestEveryTableHasAMoveRule(t *testing.T) {
	st, err := storetest.OpenPath(filepath.Join(t.TempDir(), "trebi.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer st.Close()
	known := map[string]bool{"workspaces": true}
	for _, sp := range tables {
		known[sp.name] = true
	}
	for _, sk := range skipped {
		if sk.Reason == "" {
			t.Errorf("skipped table %s has no reason", sk.Table)
		}
		known[sk.Table] = true
	}
	rows, err := st.DB().Query(`SELECT name FROM sqlite_master WHERE type = 'table'`)
	if err != nil {
		t.Fatal(err)
	}
	defer rows.Close()
	have := map[string]bool{}
	for rows.Next() {
		var name string
		if err := rows.Scan(&name); err != nil {
			t.Fatal(err)
		}
		have[name] = true
		if !known[name] && !strings.HasPrefix(name, "state_fts_") && !strings.HasPrefix(name, "journal_fts_") {
			t.Errorf("table %s has no move rule", name)
		}
	}
	if err := rows.Err(); err != nil {
		t.Fatal(err)
	}
	for name := range known {
		if !have[name] {
			t.Errorf("move rule for a table that does not exist: %s", name)
		}
	}
}

// TestHomeDirsSkipMachineFolders: harness homes and logins live under the
// visor folder and stay on the machine.
func TestHomeDirsSkipMachineFolders(t *testing.T) {
	visor, err := filepath.Rel(home.Base(), home.VisorDir())
	if err != nil {
		t.Fatal(err)
	}
	for _, d := range homeDirs() {
		for _, machine := range []string{filepath.ToSlash(visor), "harness", "secrets", "connectors"} {
			if d == machine || strings.HasPrefix(d, machine+"/") || strings.HasPrefix(machine, d+"/") {
				t.Errorf("archive home folder %s overlaps the machine folder %s", d, machine)
			}
		}
	}
}

func TestUpgradeArtifactRows(t *testing.T) {
	rows := map[string][]map[string]any{"artifact_versions": {
		{"artifact_id": "art_1", "n": int64(2), "sha256": "aa", "size_bytes": int64(5), "mime": "text/html", "file_name": "r.html", "created_at": "t0"},
	}}
	upgradeArtifactRows(rows)
	v, f := rows["artifact_versions"][0], rows["artifact_files"]
	if v["entry"] != "r.html" || v["updated_at"] != "t0" || len(f) != 1 {
		t.Fatalf("version %v files %v", v, f)
	}
	if f[0]["artifact_id"] != "art_1" || f[0]["n"] != int64(2) || f[0]["path"] != "r.html" || f[0]["sha256"] != "aa" ||
		f[0]["size_bytes"] != int64(5) || f[0]["mime"] != "text/html" {
		t.Fatalf("file row %v", f[0])
	}
}

// TestMoveKeepsOutboxBatches: a batch moves with its workspace, with its
// pace and the time of its last send. The rows of the batch move with it.
func TestMoveKeepsOutboxBatches(t *testing.T) {
	src, dst := openMoveStore(t), openMoveStore(t)
	for _, q := range []string{
		`INSERT INTO outbox_batches (id, workspace_id, gap_min_ms, gap_max_ms, window_json, last_at, created_at)
		 VALUES ('bt_1', 'w1', 30000, 90000, '{"days":["mon"],"from":"08:00","to":"18:00","time_zone":"UTC"}', '2026-12-21T11:00:00.000Z', 't')`,
		`INSERT INTO outbox_batches (id, workspace_id, gap_min_ms, gap_max_ms, created_at) VALUES ('bt_2', 'w2', 0, 0, 't')`,
		`INSERT INTO outbox (id, kind, purpose, workspace_id, status, created_at, batch_id, gap_ms) VALUES ('01ROWA', 'channel', 'send', 'w1', 'pending', 't', 'bt_1', 60000)`,
	} {
		if _, err := src.DB().Exec(q); err != nil {
			t.Fatal(err)
		}
	}
	if n := copyTable(t, src, dst, "outbox_batches", "w1"); n != 1 {
		t.Fatalf("moved %d batches, want 1", n)
	}
	var gapMin, gapMax int
	var window, last string
	if err := dst.DB().QueryRow(`SELECT gap_min_ms, gap_max_ms, COALESCE(window_json,''), COALESCE(last_at,'') FROM outbox_batches WHERE id = 'bt_1'`).
		Scan(&gapMin, &gapMax, &window, &last); err != nil || gapMin != 30000 || gapMax != 90000 ||
		window != `{"days":["mon"],"from":"08:00","to":"18:00","time_zone":"UTC"}` || last != "2026-12-21T11:00:00.000Z" {
		t.Fatalf("the moved batch: %d %d %s %s (err %v)", gapMin, gapMax, window, last, err)
	}
	if n := copyTable(t, src, dst, "outbox", "w1"); n != 1 {
		t.Fatalf("moved %d rows, want 1", n)
	}
	var batch string
	var gap int
	if err := dst.DB().QueryRow(`SELECT COALESCE(batch_id,''), gap_ms FROM outbox WHERE id = '01ROWA'`).Scan(&batch, &gap); err != nil || batch != "bt_1" || gap != 60000 {
		t.Fatalf("the moved row: batch %q gap %d (err %v)", batch, gap, err)
	}
}

// TestMoveKeepsInboxPeople: the people of an item move with the item and
// its workspace. The people of an item with no workspace, such as a
// doctor item, stay on the source.
func TestMoveKeepsInboxPeople(t *testing.T) {
	src, dst := openMoveStore(t), openMoveStore(t)
	for _, q := range []string{
		`INSERT INTO inbox_items (id, kind, title, workspace_id, revision, created_at, updated_at) VALUES ('inb_1', 'request', 'One', 'w1', 1, 't', 't')`,
		`INSERT INTO inbox_items (id, kind, title, workspace_id, revision, created_at, updated_at) VALUES ('inb_2', 'request', 'Two', 'w2', 1, 't', 't')`,
		`INSERT INTO inbox_items (id, kind, title, workspace_id, revision, created_at, updated_at) VALUES ('inb_g', 'health', 'Doctor', '', 1, 't', 't')`,
		`INSERT INTO inbox_people (inbox_id, workspace_id, person, role, created_at) VALUES ('inb_1', 'w1', 'Fritz', 'admin', 't')`,
		`INSERT INTO inbox_people (inbox_id, workspace_id, person, role, created_at) VALUES ('inb_1', 'w1', 'Emma', 'member', 't')`,
		`INSERT INTO inbox_people (inbox_id, workspace_id, person, role, created_at) VALUES ('inb_2', 'w2', 'Greta', 'admin', 't')`,
		`INSERT INTO inbox_people (inbox_id, workspace_id, person, role, created_at) VALUES ('inb_g', '', 'Fritz', 'admin', 't')`,
		`INSERT INTO daily_sent (workspace_id, person, day, sent_at) VALUES ('w1', 'Fritz', '2026-12-20', 't')`,
		`INSERT INTO daily_sent (workspace_id, person, day, sent_at) VALUES ('w2', 'Greta', '2026-12-20', 't')`,
	} {
		if _, err := src.DB().Exec(q); err != nil {
			t.Fatal(err)
		}
	}
	if n := copyTable(t, src, dst, "inbox_items", "w1"); n != 1 {
		t.Fatalf("moved %d items, want 1", n)
	}
	if n := copyTable(t, src, dst, "inbox_people", "w1"); n != 2 {
		t.Fatalf("moved %d people rows, want 2", n)
	}
	if n := copyTable(t, src, dst, "daily_sent", "w1"); n != 1 {
		t.Fatalf("moved %d daily emails, want 1", n)
	}
	var people string
	if err := dst.DB().QueryRow(`SELECT group_concat(person) FROM inbox_people WHERE inbox_id = 'inb_1'`).Scan(&people); err != nil ||
		(people != "Fritz,Emma" && people != "Emma,Fritz") {
		t.Fatalf("people of the moved item %q (err %v)", people, err)
	}
	var n int
	for _, id := range []string{"inb_2", "inb_g"} {
		if err := dst.DB().QueryRow(`SELECT COUNT(*) FROM inbox_items WHERE id = ?`, id).Scan(&n); err != nil || n != 0 {
			t.Errorf("item %s moved (err %v)", id, err)
		}
	}
	if err := dst.DB().QueryRow(`SELECT COUNT(*) FROM inbox_people`).Scan(&n); err != nil || n != 2 {
		t.Errorf("the target holds %d people rows (err %v), want 2", n, err)
	}
	if err := dst.DB().QueryRow(`SELECT COUNT(*) FROM daily_sent`).Scan(&n); err != nil || n != 1 {
		t.Errorf("the target holds %d daily emails (err %v), want 1", n, err)
	}
}

// TestMoveCarriesApps: an app moves with its workspace, with its activity.
// The install is made again on the target, so the install fields start
// empty. The stop of a person moves.
func TestMoveCarriesApps(t *testing.T) {
	src, dst := openMoveStore(t), openMoveStore(t)
	for _, q := range []string{
		`INSERT INTO artifacts (id, workspace_id, owner_kind, name, title, kind, latest_version, created_at, updated_at) VALUES ('art_a', 'w1', 'assistant', 'notes', 'Notes', 'app', 2, 't', 't')`,
		`INSERT INTO artifacts (id, workspace_id, owner_kind, name, title, kind, latest_version, created_at, updated_at) VALUES ('art_b', 'w2', 'assistant', 'other', 'Other', 'app', 1, 't', 't')`,
		`INSERT INTO apps (artifact_id, workspace_id, name, version, rev, installed_version, installed_rev, install_error, stopped, manifest_json, created_at, updated_at, open_to_json, guest_password_json)
		 VALUES ('art_a', 'w1', 'notes', 2, 5, 2, 4, 'bun install failed', 1, '{}', 't', 't', '{"everyone":false,"people":["Emma"]}', '{"hash":"h"}')`,
		`INSERT INTO apps (artifact_id, workspace_id, name, version, rev, installed_version, installed_rev, install_error, stopped, manifest_json, created_at, updated_at)
		 VALUES ('art_b', 'w2', 'other', 1, 1, 1, 1, '', 0, '{}', 't', 't')`,
		`INSERT INTO app_activity (id, artifact_id, kind, actor, text, at) VALUES ('act_a', 'art_a', 'opened', 'owner', 'Opened the app', 't')`,
		`INSERT INTO app_activity (id, artifact_id, kind, actor, text, at) VALUES ('act_b', 'art_b', 'opened', 'owner', 'Opened the app', 't')`,
	} {
		if _, err := src.DB().Exec(q); err != nil {
			t.Fatalf("%s: %v", q, err)
		}
	}
	// The rows go in the order of the tables: an app has a key to its artifact.
	copyTable(t, src, dst, "artifacts", "w1")
	if n := copyTable(t, src, dst, "apps", "w1"); n != 1 {
		t.Fatalf("moved %d apps, want 1", n)
	}
	var ver, rev, installed, installedRev, stopped int
	var name, installErr, openTo, guest string
	if err := dst.DB().QueryRow(`SELECT name, version, rev, installed_version, installed_rev, install_error, stopped, open_to_json, guest_password_json FROM apps WHERE artifact_id = 'art_a'`).
		Scan(&name, &ver, &rev, &installed, &installedRev, &installErr, &stopped, &openTo, &guest); err != nil || name != "notes" || ver != 2 || rev != 5 ||
		installed != 0 || installedRev != 0 || installErr != "" || stopped != 1 {
		t.Fatalf("the moved app: %s %d %d %d %d %q %d (err %v)", name, ver, rev, installed, installedRev, installErr, stopped, err)
	}
	// Who can open it moves with the app. The app password is of the source machine.
	if openTo != `{"everyone":false,"people":["Emma"]}` || guest != "{}" {
		t.Fatalf("the sign-in of the moved app: %s %s", openTo, guest)
	}
	if n := countRows(t, dst, `SELECT COUNT(*) FROM apps`); n != 1 {
		t.Fatalf("an app of another workspace moved: %d rows", n)
	}
	if n := copyTable(t, src, dst, "app_activity", "w1"); n != 1 {
		t.Fatalf("moved %d activity rows, want 1", n)
	}
	if n := countRows(t, dst, `SELECT COUNT(*) FROM app_activity`); n != 1 {
		t.Fatalf("the activity of another workspace moved: %d rows", n)
	}
}

// TestMoveRefusesAppName: the name of an app is unique on a machine, so a
// name that is on the target already refuses the restore.
func TestMoveRefusesAppName(t *testing.T) {
	dst := openMoveStore(t)
	for _, q := range []string{
		`INSERT INTO artifacts (id, workspace_id, owner_kind, name, title, kind, latest_version, created_at, updated_at) VALUES ('art_here', 'w9', 'assistant', 'notes', 'Notes', 'app', 1, 't', 't')`,
		`INSERT INTO apps (artifact_id, workspace_id, name, version, rev, manifest_json, created_at, updated_at) VALUES ('art_here', 'w9', 'notes', 1, 1, '{}', 't', 't')`,
	} {
		if _, err := dst.DB().Exec(q); err != nil {
			t.Fatal(err)
		}
	}
	u := &unpacker{st: dst, home: t.TempDir()}
	ctx := context.Background()
	if err := u.freeAppNames(ctx, []map[string]any{{"name": "free"}, {"name": ""}}); err != nil {
		t.Fatalf("names that are free: %v", err)
	}
	err := u.freeAppNames(ctx, []map[string]any{{"name": "free"}, {"name": "notes"}})
	if !errors.Is(err, ErrAppName) || !strings.Contains(err.Error(), "notes") {
		t.Fatalf("a name that is on the machine: %v, want ErrAppName with the name", err)
	}
}

// TestMoveCarriesAppData: the archive holds the data folder of each app of
// the workspace. An install folder, a log, and the data of another app stay.
func TestMoveCarriesAppData(t *testing.T) {
	for _, p := range []string{
		filepath.Join(home.AppDataDir("art_a"), "x.db"),
		filepath.Join(home.AppDataDir("art_a"), "designs", "a.step"),
		filepath.Join(home.AppVersionDir("art_a", 2), "main.py"),
		home.AppLogPath("art_a"),
		filepath.Join(home.AppDataDir("art_b"), "x.db"),
	} {
		if err := os.MkdirAll(filepath.Dir(p), 0o700); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(p, []byte("x"), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	p := packer{home: home.Base()}
	entries, err := p.files(t.TempDir(), homeRefs{WorkspaceID: "w1", Apps: []appRef{{ID: "art_a"}}})
	if err != nil {
		t.Fatal(err)
	}
	var got []string
	for _, e := range entries {
		got = append(got, e.name)
	}
	want := []string{"home/apps/art_a/data", "home/apps/art_a/data/designs", "home/apps/art_a/data/designs/a.step", "home/apps/art_a/data/x.db"}
	if !slices.Equal(got, want) {
		t.Fatalf("the archive holds %v, want %v", got, want)
	}
}

func TestPackAppDataConsistent(t *testing.T) {
	appDatabase(t, filepath.Join(home.AppDataDir("art_wal"), "app.db"))
	got := packApp(t, "art_wal")
	if names := slices.Sorted(maps.Keys(got)); !slices.Equal(names, []string{"app.db"}) {
		t.Fatalf("the archive holds %v, want app.db only", names)
	}
	path := filepath.Join(t.TempDir(), "app.db")
	if err := os.WriteFile(path, got["app.db"], 0o600); err != nil {
		t.Fatal(err)
	}
	db, err := sql.Open("sqlite", path)
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	var n int
	if err := db.QueryRow(`SELECT COUNT(*) FROM r`).Scan(&n); err != nil || n != 2 {
		t.Fatalf("the copy has %d rows (err %v), want 2", n, err)
	}
}

// TestWriteHomeRefusesAppInstall: under the apps folder, an archive writes
// the data folder of an app only. An install folder is of the source machine.
func TestWriteHomeRefusesAppInstall(t *testing.T) {
	u := &unpacker{home: t.TempDir()}
	for _, c := range []struct {
		name string
		kind byte
		ok   bool
	}{
		{"home/apps/art_a/data", tar.TypeDir, true},
		{"home/apps/art_a/data/x.db", tar.TypeReg, true},
		{"home/apps/art_a/data/designs/a.step", tar.TypeReg, true},
		{"home/apps/art_a", tar.TypeDir, false},
		{"home/apps/art_a/v1/x", tar.TypeReg, false},
		{"home/apps/art_a/tmp/x", tar.TypeReg, false},
		{"home/apps/art_a/logs/service.jsonl", tar.TypeReg, false},
		{"home/apps/art_a/process.json", tar.TypeReg, false},
		{"home/apps/.staging/s1/data/x", tar.TypeReg, false},
		{"home/apps/art_a/database/x", tar.TypeReg, false},
		{"home/apps/art_a/data/link", tar.TypeSymlink, false},
		{"home/logs/runs/r1.log", tar.TypeReg, true},
	} {
		h := &tar.Header{Name: c.name, Typeflag: c.kind, Mode: 0o600, Linkname: "/elsewhere"}
		err := u.writeHome(strings.NewReader("x"), h)
		switch {
		case c.ok && err != nil:
			t.Errorf("%s: %v, want no error", c.name, err)
		case !c.ok && !errors.Is(err, ErrVersion):
			t.Errorf("%s: %v, want ErrVersion", c.name, err)
		}
	}
	for _, p := range []string{filepath.Join(u.home, "apps", "art_a", "v1"), filepath.Join(u.home, "apps", ".staging")} {
		if _, err := os.Stat(p); !errors.Is(err, fs.ErrNotExist) {
			t.Errorf("the archive wrote %s: %v", p, err)
		}
	}
	if b, err := os.ReadFile(filepath.Join(u.home, "apps", "art_a", "data", "x.db")); err != nil || string(b) != "x" {
		t.Fatalf("the data file on the target: %q %v", b, err)
	}
}

func openMoveStore(t *testing.T) *store.Store {
	t.Helper()
	st, err := storetest.OpenPath(filepath.Join(t.TempDir(), "trebi.db"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { st.Close() })
	return st
}

// countRows counts the rows that a query gives.
func countRows(t *testing.T, st *store.Store, q string, args ...any) int {
	t.Helper()
	var n int
	if err := st.DB().QueryRow(q, args...).Scan(&n); err != nil {
		t.Fatal(err)
	}
	return n
}

func specOf(t *testing.T, name string) tableSpec {
	t.Helper()
	for _, sp := range tables {
		if sp.name == name {
			return sp
		}
	}
	t.Fatalf("no move rule for %s", name)
	return tableSpec{}
}

// copyTable moves the rows of one table from src to dst, as pack and restore do.
func copyTable(t *testing.T, src, dst *store.Store, name, wsID string) int {
	t.Helper()
	ctx := context.Background()
	tx, err := src.DB().BeginTx(ctx, nil)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = tx.Rollback() }()
	sp := specOf(t, name)
	spool := filepath.Join(t.TempDir(), name)
	if _, err := sp.spool(ctx, tx, wsID, spool, func(map[string]any) {}); err != nil {
		t.Fatal(err)
	}
	f, err := os.Open(spool)
	if err != nil {
		t.Fatal(err)
	}
	defer f.Close()
	rows, err := readRows(f)
	if err != nil {
		t.Fatal(err)
	}
	out, err := dst.DB().BeginTx(ctx, nil)
	if err != nil {
		t.Fatal(err)
	}
	n, err := insertRows(ctx, out, sp, rows, nil)
	if err != nil {
		t.Fatal(err)
	}
	if err := out.Commit(); err != nil {
		t.Fatal(err)
	}
	return n
}

// TestRestoreRefusesBadSkillName: a skills/ entry names a plain skill
// folder and a file below it. Anything else is not a valid archive.
func TestRestoreRefusesBadSkillName(t *testing.T) {
	u := &unpacker{home: t.TempDir()}
	for _, name := range []string{"skills/../x/SKILL.md", "skills/acme", "skills/./acme/SKILL.md", "skills//SKILL.md"} {
		err := u.writeSkill(strings.NewReader("x"), &tar.Header{Name: name, Typeflag: tar.TypeReg, Mode: 0o600})
		if !errors.Is(err, ErrVersion) {
			t.Errorf("%q: %v, want ErrVersion", name, err)
		}
	}
	err := u.writeSkill(strings.NewReader("x"), &tar.Header{Name: "skills/acme/link", Typeflag: tar.TypeSymlink, Mode: 0o600})
	if !errors.Is(err, ErrVersion) {
		t.Errorf("a link below a skill: %v, want ErrVersion", err)
	}
}

// TestRestoreWritesAndUndoesSkill: the first entry of a copied skill
// decides. A skill that this machine has stays as it is; the other skills
// are written below the skills folder of the home, and undo removes them.
func TestRestoreWritesAndUndoesSkill(t *testing.T) {
	homeDir := t.TempDir()
	u := &unpacker{home: homeDir}
	if err := os.MkdirAll(filepath.Join(homeDir, "skills", "kept"), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(homeDir, "skills", "kept", "SKILL.md"), []byte("mine\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	write := func(name, body string) error {
		return u.writeSkill(strings.NewReader(body), &tar.Header{Name: name, Typeflag: tar.TypeReg, Mode: 0o600})
	}
	for _, e := range []struct{ name, body string }{
		{"skills/acme/SKILL.md", "# acme\n"}, {"skills/acme/notes/x.md", "x\n"}, {"skills/kept/SKILL.md", "theirs\n"},
	} {
		if err := write(e.name, e.body); err != nil {
			t.Fatalf("%s: %v", e.name, err)
		}
	}
	if b, err := os.ReadFile(filepath.Join(homeDir, "skills", "acme", "SKILL.md")); err != nil || string(b) != "# acme\n" {
		t.Fatalf("the written skill: %q %v", b, err)
	}
	if _, err := os.Stat(filepath.Join(homeDir, "skills", "acme", "notes", "x.md")); err != nil {
		t.Fatalf("the file below a folder of the skill: %v", err)
	}
	if b, err := os.ReadFile(filepath.Join(homeDir, "skills", "kept", "SKILL.md")); err != nil || string(b) != "mine\n" {
		t.Fatalf("the kept skill: %q %v", b, err)
	}
	if !slices.Equal(u.skillsAdded, []string{"acme"}) || !slices.Equal(u.skillsKept, []string{"kept"}) {
		t.Fatalf("added %v kept %v", u.skillsAdded, u.skillsKept)
	}
	u.undo()
	if _, err := os.Stat(filepath.Join(homeDir, "skills", "acme")); !errors.Is(err, fs.ErrNotExist) {
		t.Fatalf("the copied skill after undo: %v, want gone", err)
	}
	if _, err := os.Stat(filepath.Join(homeDir, "skills", "kept", "SKILL.md")); err != nil {
		t.Fatalf("the kept skill after undo: %v", err)
	}
}

// appDatabase makes the database of an app with two rows that are in the WAL
// only. The handle stays open, so no checkpoint moves them.
func appDatabase(t *testing.T, path string) {
	t.Helper()
	if err := os.MkdirAll(filepath.Dir(path), 0o700); err != nil {
		t.Fatal(err)
	}
	db, err := sql.Open("sqlite", "file:"+path+"?_pragma=journal_mode(WAL)&_pragma=wal_autocheckpoint(0)")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = db.Close() })
	db.SetMaxOpenConns(1)
	for _, q := range []string{`CREATE TABLE r (v TEXT)`, `PRAGMA wal_checkpoint(TRUNCATE)`, `INSERT INTO r VALUES ('a'), ('b')`} {
		if _, err := db.Exec(q); err != nil {
			t.Fatalf("%s: %v", q, err)
		}
	}
}

// packApp packs the home files of one app and gives the content of each file of the archive.
func packApp(t *testing.T, id string, files ...string) map[string][]byte {
	t.Helper()
	for _, f := range files {
		p := filepath.Join(home.AppDataDir(id), filepath.FromSlash(f))
		if err := os.MkdirAll(filepath.Dir(p), 0o700); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(p, []byte(f), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	p := packer{home: home.Base(), spool: t.TempDir()}
	entries, err := p.files(t.TempDir(), homeRefs{WorkspaceID: "w1", Apps: []appRef{{ID: id, Manifest: `{"data":{"database":"app.db"}}`}}})
	if err != nil {
		t.Fatal(err)
	}
	var buf bytes.Buffer
	a := p.archive(&buf)
	if err := errors.Join(a.entries(context.Background(), entries), a.tw.Close()); err != nil {
		t.Fatal(err)
	}
	out := map[string][]byte{}
	for name, b := range untar(t, &buf) {
		out[strings.TrimPrefix(name, "home/apps/"+id+"/data/")] = b
	}
	return out
}

// TestPackCarriesSkills: the skills of a move come after the home files and
// before the workspace folder, with the folder name of each skill.
func TestPackCarriesSkills(t *testing.T) {
	homeDir := t.TempDir()
	for _, f := range []string{"skills/acme/SKILL.md", "skills/acme/notes/x.md", "skills/other/SKILL.md"} {
		if err := os.MkdirAll(filepath.Join(homeDir, filepath.Dir(f)), 0o700); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(filepath.Join(homeDir, f), []byte("x"), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	if err := os.MkdirAll(filepath.Join(homeDir, "ws"), 0o700); err != nil {
		t.Fatal(err)
	}
	p := packer{home: homeDir, skills: []string{"acme"}}
	entries, err := p.files(filepath.Join(homeDir, "ws"), homeRefs{WorkspaceID: "w1"})
	if err != nil {
		t.Fatal(err)
	}
	var got []string
	for _, e := range entries {
		got = append(got, e.name)
	}
	want := []string{"skills/acme/SKILL.md", "skills/acme/notes/x.md"}
	if !slices.Equal(got, want) {
		t.Fatalf("the archive holds %v, want %v", got, want)
	}
}

// TestDumpOrderAndMemory: the rows come in the order of the key, and a pack
// holds one row at a time.
func TestDumpOrderAndMemory(t *testing.T) {
	st, wsID, _ := backupWorkspace(t)
	if _, err := st.DB().Exec(`INSERT INTO runs (id, workspace_id, job_id, status, trace_id, started_at, updated_at) VALUES ('r1', ?, 'j1', 'succeeded', 'r1', 't', 't')`, wsID); err != nil {
		t.Fatal(err)
	}
	const rows = 200_000
	if _, err := st.DB().Exec(`WITH RECURSIVE n(i) AS (SELECT 1 UNION ALL SELECT i+1 FROM n WHERE i < ?)
		INSERT INTO run_events (id, run_id, at, kind, detail_json) SELECT ? - i, 'r1', 't', 'k', printf('%0200d', i) FROM n`, rows, rows+1); err != nil {
		t.Fatal(err)
	}
	for _, key := range []string{"b", "c", "a"} {
		if _, err := st.DB().Exec(`INSERT INTO state_rows (owner_id, collection, key, value, created_at, updated_at) VALUES (?, 'c', ?, '1', 't', 't')`, wsID, key); err != nil {
			t.Fatal(err)
		}
	}
	p := packer{st: st, home: home.Base(), spool: t.TempDir()}
	stop, peak := make(chan struct{}), make(chan uint64)
	runtime.GC()
	var before runtime.MemStats
	runtime.ReadMemStats(&before)
	go func() { // ends when the test closes stop
		var top uint64
		for {
			select {
			case <-stop:
				peak <- top
				return
			case <-time.After(5 * time.Millisecond):
				var m runtime.MemStats
				runtime.ReadMemStats(&m)
				top = max(top, m.HeapAlloc)
			}
		}
	}()
	d, err := p.dump(context.Background(), wsID)
	close(stop)
	if grow := int64(<-peak) - int64(before.HeapAlloc); grow > 32<<20 {
		t.Errorf("the heap grew %d MiB", grow>>20)
	}
	if err != nil {
		t.Fatal(err)
	}
	f, err := os.Open(d.Paths["run_events"])
	if err != nil {
		t.Fatal(err)
	}
	defer f.Close()
	events, err := readRows(f)
	if err != nil || len(events) != rows {
		t.Fatalf("%d rows (err %v)", len(events), err)
	}
	for i, r := range events {
		if num(r["id"]) != int64(i+1) {
			t.Fatalf("row %d has the id %v", i, r["id"])
		}
	}
	b, err := os.ReadFile(d.Paths["state_rows"])
	if err != nil {
		t.Fatal(err)
	}
	if a, bb, c := bytes.Index(b, []byte(`"key":"a"`)), bytes.Index(b, []byte(`"key":"b"`)), bytes.Index(b, []byte(`"key":"c"`)); a < 0 || a > bb || bb > c {
		t.Fatalf("the state rows are not in the order of the key: %d %d %d", a, bb, c)
	}
}

// TestDumpEndsReadTx: the store can checkpoint its WAL while the pack waits
// for a slow reader.
func TestDumpEndsReadTx(t *testing.T) {
	st, wsID, _ := backupWorkspace(t)
	pr, pw := io.Pipe()
	done := make(chan error, 1)
	go func() { // ends when the pipe closes
		_, err := PackBackup(context.Background(), st, pw, PackOptions{WorkspaceID: wsID, SnapshotID: "s1"})
		done <- err
	}()
	if _, err := io.ReadFull(pr, make([]byte, 1)); err != nil {
		t.Fatal(err)
	}
	if _, err := st.DB().Exec(`UPDATE workspaces SET name = 'again'`); err != nil {
		t.Fatal(err)
	}
	var busy, log, moved int
	if err := st.DB().QueryRow(`PRAGMA wal_checkpoint(TRUNCATE)`).Scan(&busy, &log, &moved); err != nil || busy != 0 {
		t.Fatalf("the checkpoint: busy %d (err %v)", busy, err)
	}
	_ = pr.Close()
	if err := <-done; err == nil {
		t.Fatal("a pack to a closed reader works")
	}
}

func TestPackTwiceSameBytes(t *testing.T) {
	st, wsID, dir := backupWorkspace(t)
	writeFiles(t, dir, map[string]string{"a.txt": "a", "sub/b.txt": "b"})
	if err := os.Symlink("a.txt", filepath.Join(dir, "link")); err != nil {
		t.Fatal(err)
	}
	var total int64
	pack := func(id string) (rest []byte) {
		var buf bytes.Buffer
		var first int64
		total = 0
		if _, err := PackBackup(context.Background(), st, &buf, PackOptions{WorkspaceID: wsID, SnapshotID: id, Entry: func(name string, _, stored int64, _ time.Time, sum []byte) {
			if name == "manifest.json" {
				first = stored
			}
			if len(sum) != 32 {
				t.Errorf("%s has no hash", name)
			}
			total += stored
		}}); err != nil {
			t.Fatal(err)
		}
		if total+1024 != int64(buf.Len()) { // the end of a tar is two empty blocks
			t.Fatalf("the entries have %d bytes of %d", total, buf.Len())
		}
		return buf.Bytes()[first:]
	}
	if one, two := pack("snap_1"), pack("snap_2"); !bytes.Equal(one, two) {
		t.Fatal("two packs of a quiet workspace differ after the manifest")
	}
}

// TestPackLeavesOut: a backup leaves out what programs make again, the paths
// of the user, and the Trebi home. A move has all but the Trebi home.
func TestPackLeavesOut(t *testing.T) {
	st, wsID, dir := backupWorkspace(t)
	// The workspace folder contains the Trebi home.
	home.SetBase(filepath.Join(dir, ".trebi"))
	t.Cleanup(func() { home.SetBase(os.Getenv("TREBI_HOME")) })
	if err := secrets.Set("token", "a-secret-value"); err != nil {
		t.Fatal(err)
	}
	tag := "Signature: 8a477f597d28d172789f06886806bc55\n"
	keep := map[string]string{
		"a.txt": "secret:token", "build/out": "x", "dist/out": "x", ".git/HEAD": "x", ".git/node_modules/x": "x", "venv/notes": "x", "notag/CACHEDIR.TAG": "x",
	}
	out := map[string]string{
		"node_modules/x/y.js": "x", "sub/__pycache__/x": "x", ".venv/pyvenv.cfg": "x", ".venv/lib/x": "x",
		"target/CACHEDIR.TAG": tag, "target/x": "x", "videos/big.mp4": "x", "one.log": "x",
	}
	writeFiles(t, dir, keep)
	writeFiles(t, dir, out)
	var buf bytes.Buffer
	m, err := PackBackup(context.Background(), st, &buf, PackOptions{WorkspaceID: wsID, SnapshotID: "s1", LeftOut: []string{"videos", "one.log"}})
	if err != nil {
		t.Fatal(err)
	}
	if m.Kind != KindWorkspace || !slices.Equal(m.LeftOut, []string{"videos", "one.log"}) || len(m.Files) != 0 || m.Workspace.Path != dir || m.MoveID != "s1" {
		t.Fatalf("manifest %+v", m)
	}
	check := func(what string, got map[string][]byte, wantOut bool) {
		for f := range keep {
			if got["workspace/"+f] == nil {
				t.Errorf("%s: %s is not there", what, f)
			}
		}
		for f := range out {
			if has := got["workspace/"+f] != nil; has != wantOut {
				t.Errorf("%s: %s is there: %v", what, f, has)
			}
		}
		for f := range got {
			if strings.HasPrefix(f, "workspace/.trebi") {
				t.Errorf("%s holds the Trebi home: %s", what, f)
			}
		}
		if !strings.Contains(string(got["secrets.json"]), "a-secret-value") {
			t.Errorf("%s: the secret that a file names is not there", what)
		}
	}
	check("backup", untar(t, &buf), false)
	buf.Reset()
	p := packer{st: st, home: home.Base(), secrets: secrets.HomeDir()}
	if m, err = p.pack(context.Background(), &buf, Manifest{MoveID: "mv_1", Workspace: WorkspaceInfo{ID: wsID}}, nil); err != nil {
		t.Fatal(err)
	}
	if !slices.Contains(m.Files, "workspace/a.txt") {
		t.Errorf("the manifest of a move has no file list: %v", m.Files)
	}
	got := untar(t, &buf)
	for _, field := range []string{`"kind"`, `"left_out"`, `"needs"`} {
		if bytes.Contains(got["manifest.json"], []byte(field)) {
			t.Errorf("the manifest of a move has %s", field)
		}
	}
	check("move", got, true)
}

func TestPackLiveFiles(t *testing.T) {
	dir := t.TempDir()
	writeFiles(t, dir, map[string]string{"gone.txt": "x", "log.txt": strings.Repeat("a", 4096), "old.txt": strings.Repeat("b", 4096)})
	old := time.Now().Add(-time.Hour)
	if err := os.Chtimes(filepath.Join(dir, "old.txt"), old, old); err != nil {
		t.Fatal(err)
	}
	p := packer{home: t.TempDir(), live: true, spool: t.TempDir()}
	entries, err := p.files(dir, homeRefs{})
	if err != nil || len(entries) != 3 {
		t.Fatalf("%d entries (err %v)", len(entries), err)
	}
	if err := os.Remove(filepath.Join(dir, "gone.txt")); err != nil {
		t.Fatal(err)
	}
	pack := func(atHeader func(name string)) (map[string][]byte, error) {
		var buf bytes.Buffer
		a := p.archive(&headerSpy{w: &buf, on: atHeader})
		if err := a.entries(context.Background(), entries); err != nil {
			return nil, err
		}
		return untar(t, &buf), a.tw.Close()
	}
	got, err := pack(func(name string) {
		if name == "workspace/log.txt" { // the log grows while the pack sends it
			appendFile(t, filepath.Join(dir, "log.txt"), "more")
		}
	})
	if err != nil {
		t.Fatal(err)
	}
	if len(got) != 2 || len(got["workspace/log.txt"]) != 4096 || len(got["workspace/old.txt"]) != 4096 {
		t.Fatalf("the archive has %d files, %d and %d bytes", len(got), len(got["workspace/log.txt"]), len(got["workspace/old.txt"]))
	}
	if _, err := pack(func(name string) {
		if name == "workspace/old.txt" {
			if err := os.Truncate(filepath.Join(dir, "old.txt"), 10); err != nil {
				t.Error(err)
			}
		}
	}); !errors.Is(err, ErrChanged) {
		t.Fatalf("an old file that got shorter: %v, want ErrChanged", err)
	}
}

// TestPackWorkspaceDatabase: a database of the workspace with an open writer
// opens clean from a backup, with the rows of its WAL.
func TestPackWorkspaceDatabase(t *testing.T) {
	st, wsID, dir := backupWorkspace(t)
	appDatabase(t, filepath.Join(dir, "data", "x.db"))
	writeFiles(t, dir, map[string]string{"data/text": "x", "data/text-wal": "x"})
	var buf bytes.Buffer
	if _, err := PackBackup(context.Background(), st, &buf, PackOptions{WorkspaceID: wsID, SnapshotID: "s1"}); err != nil {
		t.Fatal(err)
	}
	got := untar(t, &buf)
	if got["workspace/data/x.db-wal"] != nil || got["workspace/data/x.db-shm"] != nil || got["workspace/data/text-wal"] == nil {
		t.Fatalf("the archive holds %v", slices.Sorted(maps.Keys(got)))
	}
	file := filepath.Join(t.TempDir(), "x.db")
	if err := os.WriteFile(file, got["workspace/data/x.db"], 0o600); err != nil {
		t.Fatal(err)
	}
	db, err := sql.Open("sqlite", file)
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	var n int
	if err := db.QueryRow(`SELECT COUNT(*) FROM r`).Scan(&n); err != nil || n != 2 {
		t.Fatalf("the copy has %d rows (err %v), want 2", n, err)
	}
}

func TestPackGitObjectsLast(t *testing.T) {
	dir := t.TempDir()
	writeFiles(t, dir, map[string]string{
		".git/HEAD": "x", ".git/objects/ab/cd": "x", ".git/refs/heads/main": "x", ".git/packed-refs": "x",
		".git/modules/sub/objects/ef": "x", ".git/modules/sub/refs/heads/main": "x", "objects/file": "x", "z": "x",
	})
	entries, err := packer{home: t.TempDir()}.files(dir, homeRefs{})
	if err != nil {
		t.Fatal(err)
	}
	at := map[string]int{}
	for i, e := range entries {
		at[strings.TrimPrefix(e.name, "workspace/")] = i
	}
	for _, order := range [][]string{
		{".git", ".git/HEAD", ".git/objects", ".git/objects/ab", ".git/objects/ab/cd", "objects", "z"},
		{".git/refs/heads/main", ".git/objects"},
		{".git/packed-refs", ".git/objects"},
		{".git/modules/sub/refs/heads/main", ".git/modules/sub/objects"},
	} {
		for i := 1; i < len(order); i++ {
			if at[order[i-1]] >= at[order[i]] {
				t.Errorf("%s comes after %s", order[i-1], order[i])
			}
		}
	}
}

// TestMoveCarriesStepLogs: the folder with the logs of the steps of a run
// moves, next to the log file of the run.
func TestMoveCarriesStepLogs(t *testing.T) {
	base := t.TempDir()
	writeFiles(t, base, map[string]string{"logs/runs/r1.log": "x", "logs/runs/r1/step.1.log": "x", "logs/runs/r2/step.1.log": "x"})
	entries, err := packer{home: base}.files(t.TempDir(), homeRefs{Runs: []string{"r1"}})
	if err != nil {
		t.Fatal(err)
	}
	var got []string
	for _, e := range entries {
		got = append(got, e.name)
	}
	if want := []string{"home/logs/runs/r1", "home/logs/runs/r1.log", "home/logs/runs/r1/step.1.log"}; !slices.Equal(got, want) {
		t.Fatalf("the archive holds %v, want %v", got, want)
	}
}

// backupWorkspace makes a store with one workspace and its empty folder.
func backupWorkspace(t *testing.T) (st *store.Store, wsID, dir string) {
	t.Helper()
	st, dir = openMoveStore(t), t.TempDir()
	if _, err := st.DB().Exec(`INSERT INTO workspaces (id, name, handle, path, created_at, updated_at) VALUES ('ws_1', 'One', 'one', ?, 't', 't')`, dir); err != nil {
		t.Fatal(err)
	}
	return st, "ws_1", dir
}

func writeFiles(t *testing.T, dir string, files map[string]string) {
	t.Helper()
	for name, body := range files {
		p := filepath.Join(dir, filepath.FromSlash(name))
		if err := os.MkdirAll(filepath.Dir(p), 0o700); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(p, []byte(body), 0o600); err != nil {
			t.Fatal(err)
		}
	}
}

func appendFile(t *testing.T, path, text string) {
	t.Helper()
	f, err := os.OpenFile(path, os.O_APPEND|os.O_WRONLY, 0)
	if err != nil {
		t.Fatal(err)
	}
	defer f.Close()
	if _, err := f.WriteString(text); err != nil {
		t.Fatal(err)
	}
}

// untar gives the content of each regular file of an archive.
func untar(t *testing.T, r io.Reader) map[string][]byte {
	t.Helper()
	out := map[string][]byte{}
	for tr := tar.NewReader(r); ; {
		h, err := tr.Next()
		if errors.Is(err, io.EOF) {
			return out
		}
		if err != nil {
			t.Fatal(err)
		}
		if h.Typeflag != tar.TypeReg {
			continue
		}
		if out[h.Name], err = io.ReadAll(tr); err != nil {
			t.Fatal(err)
		}
	}
}

// headerSpy tells the name of each file when its header goes out, before its content.
type headerSpy struct {
	w  io.Writer
	on func(name string)
}

func (s *headerSpy) Write(b []byte) (int, error) {
	if len(b) == 512 && bytes.HasPrefix(b, []byte("workspace/")) {
		s.on(string(b[:bytes.IndexByte(b, 0)]))
	}
	return s.w.Write(b)
}
