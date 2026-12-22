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
	"slices"
	"strings"
	"testing"

	"github.com/trebi-ai/trebi/internal/home"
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

func TestMoveKeepsTemplateOffers(t *testing.T) {
	ctx := context.Background()
	src, dst := openMoveStore(t), openMoveStore(t)
	for _, q := range []string{
		`INSERT INTO job_index (id, workspace_id, name, path, kind, updated_at) VALUES ('agt_1', 'w1', 'a', '/w1/agents/a/AGENT.md', 'agent', 't')`,
		`INSERT INTO job_index (id, workspace_id, name, path, kind, updated_at) VALUES ('agt_2', 'w2', 'b', '/w2/agents/b/AGENT.md', 'agent', 't')`,
		`INSERT INTO template_offers (agent_id, template_id, job, offered_at) VALUES ('agt_1', 'tpl_1', 'ci', 't')`,
		`INSERT INTO template_offers (agent_id, template_id, job, offered_at) VALUES ('agt_2', 'tpl_1', 'ci', 't')`,
	} {
		if _, err := src.DB().Exec(q); err != nil {
			t.Fatal(err)
		}
	}
	copyTable(t, src, dst, "job_index", "w1")
	if n := copyTable(t, src, dst, "template_offers", "w1"); n != 1 {
		t.Fatalf("moved %d offers, want 1", n)
	}
	if ok, err := dst.TemplateOffered(ctx, "agt_1", "tpl_1", "ci"); err != nil || !ok {
		t.Fatalf("offer of the moved agent: %v %v", ok, err)
	}
	if ok, _ := dst.TemplateOffered(ctx, "agt_2", "tpl_1", "ci"); ok {
		t.Fatal("the offer of another workspace moved")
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

func TestMoveSkipsInstalledTemplates(t *testing.T) {
	ctx := context.Background()
	src, dst := openMoveStore(t), openMoveStore(t)
	for _, q := range []string{
		`INSERT INTO templates (id, name, source, workspace_id, path, hash, revision, snapshot_json, updated_at) VALUES ('tpl_a', 'a', 'workspace', 'w1', '/w1/templates/a', 'h', 3, '{}', 't')`,
		`INSERT INTO templates (id, name, source, workspace_id, path, hash, revision, snapshot_json, updated_at) VALUES ('tpl_b', 'b', 'installed', 'w1', '/pkg/b', 'h', 1, '{}', 't')`,
		`INSERT INTO templates (id, name, source, workspace_id, path, hash, revision, snapshot_json, updated_at) VALUES ('tpl_c', 'c', 'workspace', 'w2', '/w2/templates/c', 'h', 1, '{}', 't')`,
		`INSERT INTO templates (id, name, source, workspace_id, path, hash, revision, snapshot_json, updated_at) VALUES ('tpl_g', 'g', 'global', '', '/home/templates/g', 'h', 1, '{}', 't')`,
	} {
		if _, err := src.DB().Exec(q); err != nil {
			t.Fatal(err)
		}
	}
	if n := copyTable(t, src, dst, "templates", "w1"); n != 1 {
		t.Fatalf("moved %d templates, want 1", n)
	}
	row, err := dst.TemplateByID(ctx, "tpl_a")
	if err != nil || row.Path != "" || row.Revision != 3 {
		t.Fatalf("moved row %+v err %v", row, err)
	}
	if _, err := dst.TemplateByID(ctx, "tpl_b"); err == nil {
		t.Fatal("an installed template moved")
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
		`INSERT INTO apps (artifact_id, workspace_id, name, version, rev, installed_version, installed_rev, install_error, stopped, manifest_json, created_at, updated_at)
		 VALUES ('art_a', 'w1', 'notes', 2, 5, 2, 4, 'uv sync failed', 1, '{}', 't', 't')`,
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
	var name, installErr string
	if err := dst.DB().QueryRow(`SELECT name, version, rev, installed_version, installed_rev, install_error, stopped FROM apps WHERE artifact_id = 'art_a'`).
		Scan(&name, &ver, &rev, &installed, &installedRev, &installErr, &stopped); err != nil || name != "notes" || ver != 2 || rev != 5 ||
		installed != 0 || installedRev != 0 || installErr != "" || stopped != 1 {
		t.Fatalf("the moved app: %s %d %d %d %d %q %d (err %v)", name, ver, rev, installed, installedRev, installErr, stopped, err)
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
	dumps := []dumped{
		{name: "workspaces", rows: []map[string]any{{"id": "w1"}}},
		{name: "apps", rows: []map[string]any{{"artifact_id": "art_a"}}},
	}
	entries, err := p.files(t.TempDir(), dumps)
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

func TestPackAppDataSkipsSnapshots(t *testing.T) {
	// app.db is not an SQLite file here, so it goes as it is.
	got := packApp(t, "art_snap", "app.db", "snapshots/items/1.parquet", "files/a.jpg", "files/.tmp-1", "files/thumbs/a.jpg")
	want := []string{"app.db", "files/a.jpg", "files/thumbs/a.jpg"}
	if names := slices.Sorted(maps.Keys(got)); !slices.Equal(names, want) {
		t.Fatalf("the archive holds %v, want %v", names, want)
	}
}

func TestImportAppFiles(t *testing.T) {
	got := packApp(t, "art_imp", "files/a.jpg", "files/thumbs/a.jpg")
	u := &unpacker{home: t.TempDir()}
	for name, b := range got {
		h := &tar.Header{Name: "home/apps/art_imp/data/" + name, Typeflag: tar.TypeReg, Mode: 0o600}
		if err := u.writeHome(bytes.NewReader(b), h); err != nil {
			t.Fatal(err)
		}
	}
	for _, name := range []string{"files/a.jpg", "files/thumbs/a.jpg"} {
		b, err := os.ReadFile(filepath.Join(u.home, "apps", "art_imp", "data", filepath.FromSlash(name)))
		if err != nil || string(b) != name {
			t.Fatalf("%s under the new home: %q (err %v)", name, b, err)
		}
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
	rows, err := selectRows(ctx, tx, sp, wsID)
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
	entries, err := p.files(filepath.Join(homeDir, "ws"), []dumped{{name: "workspaces", rows: []map[string]any{{"id": "w1"}}}})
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
	p := packer{home: home.Base()}
	entries, err := p.files(t.TempDir(), []dumped{
		{name: "workspaces", rows: []map[string]any{{"id": "w1"}}},
		{name: "apps", rows: []map[string]any{{"artifact_id": id, "manifest_json": `{"data":{"database":"app.db"}}`}}},
	})
	if err != nil {
		t.Fatal(err)
	}
	var buf bytes.Buffer
	tw := tar.NewWriter(&buf)
	for _, e := range entries {
		if err := e.write(context.Background(), tw); err != nil {
			t.Fatal(err)
		}
	}
	if err := tw.Close(); err != nil {
		t.Fatal(err)
	}
	out := map[string][]byte{}
	for tr := tar.NewReader(&buf); ; {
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
		b, err := io.ReadAll(tr)
		if err != nil {
			t.Fatal(err)
		}
		out[strings.TrimPrefix(h.Name, "home/apps/"+id+"/data/")] = b
	}
}
