package store

import (
	"database/sql"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

const goldenPath = "testdata/schema-v94.sql"

func TestBaseSchemaMatchesGolden(t *testing.T) {
	t.Parallel()
	s, err := OpenPath(filepath.Join(t.TempDir(), "trebi.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer s.Close()
	got := schemaDump(t, s.DB())
	if os.Getenv("GEN_GOLDEN") != "" {
		if err := os.WriteFile(goldenPath, []byte(got), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	want, err := os.ReadFile(goldenPath)
	if err != nil {
		t.Fatal(err)
	}
	if got != string(want) {
		t.Fatalf("schema differs from %s; the golden file comes from the old migration chain", goldenPath)
	}
	var av int
	if err := s.DB().QueryRow(`PRAGMA auto_vacuum`).Scan(&av); err != nil || av != 2 {
		t.Fatalf("auto_vacuum: got %d (err %v) want 2", av, err)
	}
	rows, err := s.DB().Query(`SELECT name FROM sqlite_master WHERE type='table' AND name NOT LIKE 'sqlite_%' AND name NOT LIKE 'state_fts_%' AND name NOT LIKE 'journal_fts_%' AND name != 'schema_migrations'`)
	if err != nil {
		t.Fatal(err)
	}
	var names []string
	for rows.Next() {
		var n string
		if err := rows.Scan(&n); err != nil {
			t.Fatal(err)
		}
		names = append(names, n)
	}
	rows.Close()
	for _, n := range names {
		var c int
		if err := s.DB().QueryRow(`SELECT count(*) FROM "` + n + `"`).Scan(&c); err != nil || c != 0 {
			t.Errorf("table %s: got %d rows (err %v) want 0", n, c, err)
		}
	}
}

func TestSchemaVersionIsHead(t *testing.T) {
	t.Parallel()
	if SchemaVersion != baseVersion+len(migrations()) {
		t.Fatalf("SchemaVersion %d, base %d, steps %d", SchemaVersion, baseVersion, len(migrations()))
	}
}

// schemaDump lists each schema object as one normalized line, sorted by type and name.
func schemaDump(t *testing.T, db *sql.DB) string {
	t.Helper()
	rows, err := db.Query(`SELECT type, name, tbl_name, sql FROM sqlite_master
		WHERE sql IS NOT NULL AND name NOT LIKE 'sqlite_%'
		AND name NOT IN ('state_fts_data','state_fts_idx','state_fts_content','state_fts_docsize','state_fts_config')
		AND name NOT LIKE 'journal_fts_%'
		ORDER BY type, name`)
	if err != nil {
		t.Fatal(err)
	}
	defer rows.Close()
	var b strings.Builder
	for rows.Next() {
		var typ, name, tbl, def string
		if err := rows.Scan(&typ, &name, &tbl, &def); err != nil {
			t.Fatal(err)
		}
		b.WriteString(typ + "|" + name + "|" + tbl + "|" + strings.Join(strings.Fields(def), " ") + "\n")
	}
	if err := rows.Err(); err != nil {
		t.Fatal(err)
	}
	return b.String()
}

func TestMigration81(t *testing.T) {
	t.Parallel()
	path := filepath.Join(t.TempDir(), "trebi.db")
	d, err := sql.Open("sqlite", path)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := d.Exec(`CREATE TABLE schema_migrations (version INTEGER PRIMARY KEY, applied_at TEXT NOT NULL)`); err != nil {
		t.Fatal(err)
	}
	if err := applyStep(d, baseVersion, baseSchema()); err != nil {
		t.Fatal(err)
	}
	if err := d.Close(); err != nil {
		t.Fatal(err)
	}
	s, err := OpenPath(path)
	if err != nil {
		t.Fatal(err)
	}
	defer s.Close()
	if v, err := s.SchemaVersion(); err != nil || v != SchemaVersion {
		t.Fatalf("version: got %d (err %v) want %d", v, err, SchemaVersion)
	}
	if _, err := s.DB().Exec(`INSERT INTO secret_bindings (name, source, ref, created_at, updated_at) VALUES ('A', 'bitwarden', 'x#password', 't', 't')`); err != nil {
		t.Fatal(err)
	}
	var rev int
	if err := s.DB().QueryRow(`SELECT revision FROM secret_bindings WHERE name = 'A'`).Scan(&rev); err != nil || rev != 1 {
		t.Fatalf("revision: got %d (err %v) want 1", rev, err)
	}
	if _, err := s.DB().Exec(`INSERT INTO secret_activity (id, name, source, kind, at) VALUES ('1', 'A', 'trebi', 'read', 't')`); err != nil {
		t.Fatal(err)
	}
	if baks, _ := filepath.Glob(path + ".v80.bak"); len(baks) != 1 {
		t.Fatalf("backup files: %v", baks)
	}
}

func TestMigration82(t *testing.T) {
	t.Parallel()
	path := filepath.Join(t.TempDir(), "trebi.db")
	d, err := sql.Open("sqlite", path)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := d.Exec(`CREATE TABLE schema_migrations (version INTEGER PRIMARY KEY, applied_at TEXT NOT NULL)`); err != nil {
		t.Fatal(err)
	}
	if err := applyStep(d, baseVersion, baseSchema()); err != nil {
		t.Fatal(err)
	}
	if err := applyStep(d, baseVersion+1, migrations()[0]); err != nil {
		t.Fatal(err)
	}
	if _, err := d.Exec(`INSERT INTO pauses (id, scope, target, created_at, updated_at) VALUES ('p1', 'harness', 'codex', 't', 't')`); err != nil {
		t.Fatal(err)
	}
	if err := d.Close(); err != nil {
		t.Fatal(err)
	}
	s, err := OpenPath(path)
	if err != nil {
		t.Fatal(err)
	}
	defer s.Close()
	var noBackup int
	if err := s.DB().QueryRow(`SELECT no_backup FROM pauses WHERE id = 'p1'`).Scan(&noBackup); err != nil || noBackup != 0 {
		t.Fatalf("no_backup: got %d (err %v) want 0", noBackup, err)
	}
	var col string
	if err := s.DB().QueryRow(`SELECT name FROM pragma_table_info('runs') WHERE name = 'backup_for'`).Scan(&col); err != nil {
		t.Fatalf("runs.backup_for: %v", err)
	}
	var idx string
	if err := s.DB().QueryRow(`SELECT name FROM sqlite_master WHERE type = 'index' AND name = 'idx_runs_backup_for'`).Scan(&idx); err != nil {
		t.Fatalf("idx_runs_backup_for index: %v", err)
	}
	if baks, _ := filepath.Glob(path + ".v81.bak"); len(baks) != 1 {
		t.Fatalf("backup files: %v", baks)
	}
}

func TestMigration83(t *testing.T) {
	t.Parallel()
	path := filepath.Join(t.TempDir(), "trebi.db")
	d, err := sql.Open("sqlite", path)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := d.Exec(`CREATE TABLE schema_migrations (version INTEGER PRIMARY KEY, applied_at TEXT NOT NULL)`); err != nil {
		t.Fatal(err)
	}
	if err := applyStep(d, baseVersion, baseSchema()); err != nil {
		t.Fatal(err)
	}
	for i := range 2 {
		if err := applyStep(d, baseVersion+1+i, migrations()[i]); err != nil {
			t.Fatal(err)
		}
	}
	if err := d.Close(); err != nil {
		t.Fatal(err)
	}
	s, err := OpenPath(path)
	if err != nil {
		t.Fatal(err)
	}
	defer s.Close()
	var def string
	if err := s.DB().QueryRow(`SELECT dflt_value FROM pragma_table_info('runs') WHERE name = 'send_json'`).Scan(&def); err != nil || def != "'{}'" {
		t.Fatalf("runs.send_json default: got %q (err %v)", def, err)
	}
	if baks, _ := filepath.Glob(path + ".v82.bak"); len(baks) != 1 {
		t.Fatalf("backup files: %v", baks)
	}
}

func TestMigration84(t *testing.T) {
	t.Parallel()
	path := filepath.Join(t.TempDir(), "trebi.db")
	d, err := sql.Open("sqlite", path)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := d.Exec(`CREATE TABLE schema_migrations (version INTEGER PRIMARY KEY, applied_at TEXT NOT NULL)`); err != nil {
		t.Fatal(err)
	}
	if err := applyStep(d, baseVersion, baseSchema()); err != nil {
		t.Fatal(err)
	}
	for i := range 3 {
		if err := applyStep(d, baseVersion+1+i, migrations()[i]); err != nil {
			t.Fatal(err)
		}
	}
	const old = `[{"kind":"send_release","route":"/v1/outbox/o1/release?scope=once","label":"Send once"},` +
		`{"kind":"send_release_contacts","route":"/v1/outbox/o1/release?scope=contacts","label":"Send and add to contacts"}]`
	for _, r := range []struct{ id, kind, done string }{{"i1", "send_held", ""}, {"i2", "send_held", "2026-01-01T00:00:00Z"}, {"i3", "other", ""}} {
		var done any
		if r.done != "" {
			done = r.done
		}
		if _, err := d.Exec(`INSERT INTO inbox_items (id, kind, alert_kind, created_at, updated_at, actions, done_at) VALUES (?, 'approval', ?, 't', 't', ?, ?)`,
			r.id, r.kind, old, done); err != nil {
			t.Fatal(err)
		}
	}
	if err := d.Close(); err != nil {
		t.Fatal(err)
	}
	s, err := OpenPath(path)
	if err != nil {
		t.Fatal(err)
	}
	defer s.Close()
	actions := func(id string) string {
		var a string
		if err := s.DB().QueryRow(`SELECT actions FROM inbox_items WHERE id = ?`, id).Scan(&a); err != nil {
			t.Fatal(err)
		}
		return a
	}
	if a := actions("i1"); strings.Contains(a, "scope=contacts") || strings.Contains(a, "send_release_contacts") ||
		!strings.Contains(a, "scope=contact\"") || !strings.Contains(a, `"send_allow_contact"`) {
		t.Fatalf("open send_held actions: %s", a)
	}
	for _, id := range []string{"i2", "i3"} {
		if actions(id) != old {
			t.Errorf("item %s changed: %s", id, actions(id))
		}
	}
	for _, col := range []string{"agent", "place_json"} {
		var n int
		if err := s.DB().QueryRow(`SELECT count(*) FROM pragma_table_info('outbox') WHERE name = ?`, col).Scan(&n); err != nil || n != 1 {
			t.Fatalf("outbox.%s missing (err %v)", col, err)
		}
	}
}

func TestMigration86(t *testing.T) {
	t.Parallel()
	path := filepath.Join(t.TempDir(), "trebi.db")
	d, err := sql.Open("sqlite", path)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := d.Exec(`CREATE TABLE schema_migrations (version INTEGER PRIMARY KEY, applied_at TEXT NOT NULL)`); err != nil {
		t.Fatal(err)
	}
	if err := applyStep(d, baseVersion, baseSchema()); err != nil {
		t.Fatal(err)
	}
	for i := range 5 {
		if err := applyStep(d, baseVersion+1+i, migrations()[i]); err != nil {
			t.Fatal(err)
		}
	}
	for _, q := range []string{
		`INSERT INTO workspaces (id, name, path, created_at, updated_at) VALUES ('w', 'w', '/w', 't', 't')`,
		`INSERT INTO artifacts (id, workspace_id, owner_kind, owner_id, name, title, kind, latest_version, created_at, updated_at)
		 VALUES ('art_1', 'w', 'assistant', '', 'r', 'R', 'html', 2, 't', 't')`,
		`INSERT INTO artifact_versions (artifact_id, n, sha256, size_bytes, mime, file_name, origin_kind, created_at)
		 VALUES ('art_1', 1, 'aa', 5, 'text/html', 'r.html', 'user', '2026-01-01T00:00:00Z'), ('art_1', 2, 'bb', 7, 'text/html', 'r.html', 'user', '2026-01-02T00:00:00Z')`,
	} {
		if _, err := d.Exec(q); err != nil {
			t.Fatal(err)
		}
	}
	if err := d.Close(); err != nil {
		t.Fatal(err)
	}
	s, err := OpenPath(path)
	if err != nil {
		t.Fatal(err)
	}
	defer s.Close()
	rows, err := s.DB().Query(`SELECT f.n, f.path, f.sha256, f.size_bytes, f.mime, v.entry, v.updated_at, v.created_at, v.rev
		FROM artifact_files f JOIN artifact_versions v ON v.artifact_id = f.artifact_id AND v.n = f.n ORDER BY f.n`)
	if err != nil {
		t.Fatal(err)
	}
	defer rows.Close()
	want := map[int]string{1: "aa", 2: "bb"}
	got := 0
	for rows.Next() {
		var n, size, rev int
		var p, sha, mime, entry, updated, created string
		if err := rows.Scan(&n, &p, &sha, &size, &mime, &entry, &updated, &created, &rev); err != nil {
			t.Fatal(err)
		}
		if p != "r.html" || entry != "r.html" || sha != want[n] || mime != "text/html" || updated != created || rev != 1 {
			t.Errorf("version %d: path %q entry %q sha %q mime %q updated %q created %q rev %d", n, p, entry, sha, mime, updated, created, rev)
		}
		got++
	}
	if got != 2 {
		t.Fatalf("file rows: got %d want 2", got)
	}
	for _, col := range []string{"sha256", "mime", "file_name"} {
		var c int
		if err := s.DB().QueryRow(`SELECT count(*) FROM pragma_table_info('artifact_versions') WHERE name = ?`, col).Scan(&c); err != nil || c != 0 {
			t.Errorf("column %s still exists (err %v)", col, err)
		}
	}
}

func TestMigration87(t *testing.T) {
	t.Parallel()
	path := filepath.Join(t.TempDir(), "trebi.db")
	d, err := sql.Open("sqlite", path)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := d.Exec(`CREATE TABLE schema_migrations (version INTEGER PRIMARY KEY, applied_at TEXT NOT NULL)`); err != nil {
		t.Fatal(err)
	}
	if err := applyStep(d, baseVersion, baseSchema()); err != nil {
		t.Fatal(err)
	}
	for i := range 6 {
		if err := applyStep(d, baseVersion+1+i, migrations()[i]); err != nil {
			t.Fatal(err)
		}
	}
	for _, q := range []string{
		`INSERT INTO workspaces (id, name, path, created_at, updated_at) VALUES ('w', 'w', '/w', 't', 't')`,
		`INSERT INTO artifacts (id, workspace_id, owner_kind, owner_id, name, title, kind, latest_version, live_version, created_at, updated_at)
		 VALUES ('art_1', 'w', 'assistant', '', 'r', 'R', 'html', 1, 1, 't', 't')`,
		`INSERT INTO artifact_versions (artifact_id, n, size_bytes, origin_kind, approval, decided_by, decided_at, created_at, entry)
		 VALUES ('art_1', 1, 5, 'user', 'approved', 'user', 't', 't', 'r.html')`,
		`INSERT INTO inbox_items (id, kind, alert_kind, subject, created_at, updated_at)
		 VALUES ('i1', 'approval', 'artifact_sources', 'artifact/art_1/1', 't', 't'), ('i2', 'approval', 'send_held', 'send/held/x', 't', 't')`,
	} {
		if _, err := d.Exec(q); err != nil {
			t.Fatal(err)
		}
	}
	if err := d.Close(); err != nil {
		t.Fatal(err)
	}
	s, err := OpenPath(path)
	if err != nil {
		t.Fatal(err)
	}
	defer s.Close()
	for _, c := range []struct{ table, col string }{
		{"artifact_versions", "approval"}, {"artifact_versions", "decided_by"}, {"artifact_versions", "decided_at"}, {"artifacts", "live_version"},
	} {
		var n int
		if err := s.DB().QueryRow(`SELECT count(*) FROM pragma_table_info(?) WHERE name = ?`, c.table, c.col).Scan(&n); err != nil || n != 0 {
			t.Errorf("column %s.%s still exists (err %v)", c.table, c.col, err)
		}
	}
	if _, err := s.DB().Exec(`INSERT INTO artifact_access (artifact_id, connection, operation, state, requested_version, created_at, updated_at)
		VALUES ('art_1', 'hubspot', 'deals', 'pending', 1, 't', 't')`); err != nil {
		t.Fatal(err)
	}
	var mode string
	if err := s.DB().QueryRow(`SELECT mode FROM artifact_access WHERE artifact_id = 'art_1'`).Scan(&mode); err != nil || mode != "ask" {
		t.Fatalf("default mode: %q (err %v)", mode, err)
	}
	var kinds string
	if err := s.DB().QueryRow(`SELECT group_concat(alert_kind) FROM inbox_items`).Scan(&kinds); err != nil || kinds != "send_held" {
		t.Fatalf("inbox kinds after the migration: %q (err %v)", kinds, err)
	}
	if _, err := s.DB().Exec(`DELETE FROM artifacts WHERE id = 'art_1'`); err != nil {
		t.Fatal(err)
	}
	var left int
	if err := s.DB().QueryRow(`SELECT count(*) FROM artifact_access`).Scan(&left); err != nil || left != 0 {
		t.Fatalf("access rows after an artifact delete: %d (err %v)", left, err)
	}
}

func TestMigration88(t *testing.T) {
	t.Parallel()
	s, err := OpenPath(filepath.Join(t.TempDir(), "trebi.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer s.Close()
	for _, q := range []string{
		`INSERT INTO workspaces (id, name, path, created_at, updated_at) VALUES ('w', 'w', '/w', 't', 't')`,
		`INSERT INTO artifacts (id, workspace_id, owner_kind, owner_id, name, title, kind, latest_version, created_at, updated_at)
		 VALUES ('art_1', 'w', 'assistant', '', 'r', 'R', 'html', 1, 't', 't')`,
		`INSERT INTO artifact_records (artifact_id, collection, key, doc_json, updated_at) VALUES ('art_1', 'notes', 'k', '{}', 't')`,
	} {
		if _, err := s.DB().Exec(q); err != nil {
			t.Fatal(err)
		}
	}
	var viewer string
	var rev int
	if err := s.DB().QueryRow(`SELECT viewer, revision FROM artifact_records`).Scan(&viewer, &rev); err != nil || viewer != "" || rev != 1 {
		t.Fatalf("defaults: %q %d (err %v)", viewer, rev, err)
	}
	if _, err := s.DB().Exec(`INSERT INTO artifact_records (artifact_id, collection, key, doc_json, updated_at) VALUES ('art_1', 'notes', 'k', '{}', 't')`); err == nil {
		t.Fatal("a second row with the same key must fail")
	}
	if _, err := s.DB().Exec(`DELETE FROM artifacts WHERE id = 'art_1'`); err != nil {
		t.Fatal(err)
	}
	var left int
	if err := s.DB().QueryRow(`SELECT count(*) FROM artifact_records`).Scan(&left); err != nil || left != 0 {
		t.Fatalf("records after an artifact delete: %d (err %v)", left, err)
	}
}

func TestMigration89(t *testing.T) {
	t.Parallel()
	s, err := OpenPath(filepath.Join(t.TempDir(), "trebi.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer s.Close()
	for _, q := range []string{
		`INSERT INTO workspaces (id, name, path, created_at, updated_at) VALUES ('w', 'w', '/w', 't', 't')`,
		`INSERT INTO artifacts (id, workspace_id, owner_kind, owner_id, name, title, kind, latest_version, created_at, updated_at)
		 VALUES ('art_1', 'w', 'assistant', '', 'r', 'R', 'html', 1, 't', 't')`,
		`INSERT INTO artifact_ask_usage (artifact_id, day, tokens) VALUES ('art_1', '2026-12-05', 10)`,
	} {
		if _, err := s.DB().Exec(q); err != nil {
			t.Fatal(err)
		}
	}
	if _, err := s.DB().Exec(`INSERT INTO artifact_ask_usage (artifact_id, day, tokens) VALUES ('art_1', '2026-12-05', 5)`); err == nil {
		t.Fatal("a second row for the same day must fail")
	}
	if _, err := s.DB().Exec(`DELETE FROM artifacts WHERE id = 'art_1'`); err != nil {
		t.Fatal(err)
	}
	var left int
	if err := s.DB().QueryRow(`SELECT count(*) FROM artifact_ask_usage`).Scan(&left); err != nil || left != 0 {
		t.Fatalf("usage rows after an artifact delete: %d (err %v)", left, err)
	}
}

func TestMigration90(t *testing.T) {
	t.Parallel()
	s, err := OpenPath(filepath.Join(t.TempDir(), "trebi.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer s.Close()
	for _, q := range []string{
		`INSERT INTO workspaces (id, name, path, created_at, updated_at) VALUES ('w', 'w', '/w', 't', 't')`,
		`INSERT INTO artifacts (id, workspace_id, owner_kind, owner_id, name, title, kind, latest_version, created_at, updated_at)
		 VALUES ('art_1', 'w', 'assistant', '', 'r', 'R', 'app', 1, 't', 't')`,
		`INSERT INTO artifact_datasets (artifact_id, name, version) VALUES ('art_1', 'deals', 1)`,
		`INSERT INTO dataset_versions (artifact_id, name, version, index_sha256, reason, rows, bytes, created_at) VALUES ('art_1', 'deals', 1, 'x', 'refresh', 2, 3, 't')`,
		`INSERT INTO dataset_files (artifact_id, name, version, path, sha256, rows, bytes) VALUES ('art_1', 'deals', 1, 'part-1.parquet', 'y', 2, 3)`,
	} {
		if _, err := s.DB().Exec(q); err != nil {
			t.Fatal(err)
		}
	}
	if _, err := s.DB().Exec(`INSERT INTO dataset_files (artifact_id, name, version, path, sha256, rows, bytes) VALUES ('art_1', 'deals', 2, 'p', 'z', 1, 1)`); err == nil {
		t.Fatal("a file of a missing version must fail")
	}
	if _, err := s.DB().Exec(`DELETE FROM artifacts WHERE id = 'art_1'`); err != nil {
		t.Fatal(err)
	}
	for _, table := range []string{"artifact_datasets", "dataset_versions", "dataset_files"} {
		var left int
		if err := s.DB().QueryRow(`SELECT count(*) FROM ` + table).Scan(&left); err != nil || left != 0 {
			t.Fatalf("%s rows after an artifact delete: %d (err %v)", table, left, err)
		}
	}
}

func TestMigration91(t *testing.T) {
	t.Parallel()
	path := filepath.Join(t.TempDir(), "trebi.db")
	d, err := sql.Open("sqlite", path)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := d.Exec(`CREATE TABLE schema_migrations (version INTEGER PRIMARY KEY, applied_at TEXT NOT NULL)`); err != nil {
		t.Fatal(err)
	}
	if err := applyStep(d, baseVersion, baseSchema()); err != nil {
		t.Fatal(err)
	}
	for i := range 10 {
		if err := applyStep(d, baseVersion+1+i, migrations()[i]); err != nil {
			t.Fatal(err)
		}
	}
	for _, q := range []string{
		`INSERT INTO workspaces (id, name, path, created_at, updated_at) VALUES ('w', 'w', '/w', 't', 't')`,
		`INSERT INTO artifacts (id, workspace_id, owner_kind, owner_id, name, title, kind, live, latest_version, schedule, deliver_json, created_at, updated_at)
		 VALUES ('art_1', 'w', 'assistant', '', 'r', 'R', 'html', 1, 1, '@every 24h', '{"email":{"to":["a@b.c"]}}', 't', 't')`,
		`INSERT INTO artifact_versions (artifact_id, n, size_bytes, origin_kind, sources_json, params_json, created_at, entry)
		 VALUES ('art_1', 1, 5, 'user', '[{"name":"s"}]', '[{"name":"p"}]', 't', 'r.html')`,
		`INSERT INTO artifact_snapshots (id, artifact_id, version_n, reason, created_at) VALUES ('snp_1', 'art_1', 1, 'refresh', 't')`,
		`INSERT INTO email_messages (id, direction, disposition, created_at, artifact_id, snapshot_id) VALUES ('e1', 'out', 'sent', 't', 'art_1', 'snp_1')`,
		`INSERT INTO schedules (workspace_id, job_id, idx, spec, updated_at, artifact_id) VALUES ('w', 'art_1', 0, '@every 24h', 't', 'art_1')`,
		`INSERT INTO schedules (workspace_id, job_id, idx, spec, updated_at) VALUES ('w', 'job_1', 0, '@every 1h', 't')`,
	} {
		if _, err := d.Exec(q); err != nil {
			t.Fatal(err)
		}
	}
	if err := d.Close(); err != nil {
		t.Fatal(err)
	}
	s, err := OpenPath(path)
	if err != nil {
		t.Fatal(err)
	}
	defer s.Close()
	var n int
	if err := s.DB().QueryRow(`SELECT count(*) FROM sqlite_master WHERE name = 'artifact_snapshots'`).Scan(&n); err != nil || n != 0 {
		t.Fatalf("artifact_snapshots still exists (err %v)", err)
	}
	for _, c := range []struct{ table, col string }{
		{"artifact_versions", "sources_json"}, {"artifact_versions", "params_json"}, {"artifacts", "live"}, {"email_messages", "snapshot_id"},
	} {
		if err := s.DB().QueryRow(`SELECT count(*) FROM pragma_table_info(?) WHERE name = ?`, c.table, c.col).Scan(&n); err != nil || n != 0 {
			t.Errorf("column %s.%s still exists (err %v)", c.table, c.col, err)
		}
	}
	if err := s.DB().QueryRow(`SELECT count(*) FROM pragma_table_info('schedules') WHERE name = 'dataset'`).Scan(&n); err != nil || n != 1 {
		t.Fatalf("schedules.dataset is missing (err %v)", err)
	}
	var schedule, deliver string
	if err := s.DB().QueryRow(`SELECT schedule, deliver_json FROM artifacts WHERE id = 'art_1'`).Scan(&schedule, &deliver); err != nil || schedule != "" || deliver != "" {
		t.Fatalf("artifact schedule: %q %q (err %v)", schedule, deliver, err)
	}
	var left string
	if err := s.DB().QueryRow(`SELECT group_concat(job_id) FROM schedules`).Scan(&left); err != nil || left != "job_1" {
		t.Fatalf("schedule rows after the migration: %q (err %v), want only the job row", left, err)
	}
	if err := s.DB().QueryRow(`SELECT count(*) FROM email_messages WHERE id = 'e1'`).Scan(&n); err != nil || n != 1 {
		t.Fatalf("the mail row must stay (err %v)", err)
	}
}

func TestMigration92(t *testing.T) {
	t.Parallel()
	path := filepath.Join(t.TempDir(), "trebi.db")
	d, err := sql.Open("sqlite", path)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := d.Exec(`CREATE TABLE schema_migrations (version INTEGER PRIMARY KEY, applied_at TEXT NOT NULL)`); err != nil {
		t.Fatal(err)
	}
	if err := applyStep(d, baseVersion, baseSchema()); err != nil {
		t.Fatal(err)
	}
	for i := range 11 {
		if err := applyStep(d, baseVersion+1+i, migrations()[i]); err != nil {
			t.Fatal(err)
		}
	}
	for _, q := range []string{
		`INSERT INTO workspaces (id, name, path, created_at, updated_at) VALUES ('w', 'w', '/w', 't', 't')`,
		`INSERT INTO artifacts (id, workspace_id, owner_kind, owner_id, name, title, kind, latest_version, created_at, updated_at)
		 VALUES ('art_1', 'w', 'assistant', '', 'r', 'R', 'app', 1, 't', 't')`,
		`INSERT INTO artifact_versions (artifact_id, n, size_bytes, origin_kind, created_at, entry) VALUES ('art_1', 1, 5, 'user', 't', 'App.jsx')`,
	} {
		if _, err := d.Exec(q); err != nil {
			t.Fatal(err)
		}
	}
	if err := d.Close(); err != nil {
		t.Fatal(err)
	}
	s, err := OpenPath(path)
	if err != nil {
		t.Fatal(err)
	}
	defer s.Close()
	var sha string
	if err := s.DB().QueryRow(`SELECT build_sha256 FROM artifact_versions WHERE artifact_id = 'art_1'`).Scan(&sha); err != nil || sha != "" {
		t.Fatalf("build_sha256 of an old version: %q (err %v)", sha, err)
	}
}

func TestMigration94(t *testing.T) {
	t.Parallel()
	s, err := OpenPath(filepath.Join(t.TempDir(), "trebi.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer s.Close()
	for _, q := range []string{
		`INSERT INTO workspaces (id, name, path, created_at, updated_at) VALUES ('w', 'w', '/w', 't', 't')`,
		`INSERT INTO artifacts (id, workspace_id, owner_kind, owner_id, name, title, kind, latest_version, created_at, updated_at)
		 VALUES ('art_1', 'w', 'assistant', '', 'r', 'R', 'html', 1, 't', 't')`,
		`INSERT INTO artifact_shares (artifact_id, follow, data_mode, state, created_at, updated_at) VALUES ('art_1', 'newest', 'copy', 'syncing', 't', 't')`,
	} {
		if _, err := s.DB().Exec(q); err != nil {
			t.Fatal(err)
		}
	}
	var revision, uploaded int
	if err := s.DB().QueryRow(`SELECT revision, uploaded_version FROM artifact_shares WHERE artifact_id = 'art_1'`).Scan(&revision, &uploaded); err != nil || revision != 1 || uploaded != 0 {
		t.Fatalf("defaults: revision %d, uploaded %d (err %v)", revision, uploaded, err)
	}
	if _, err := s.DB().Exec(`DELETE FROM artifacts WHERE id = 'art_1'`); err != nil {
		t.Fatal(err)
	}
	var n int
	if err := s.DB().QueryRow(`SELECT count(*) FROM artifact_shares`).Scan(&n); err != nil || n != 0 {
		t.Fatalf("share rows after the artifact is gone: %d (err %v)", n, err)
	}
}

func TestMigration95(t *testing.T) {
	t.Parallel()
	s, err := OpenPath(filepath.Join(t.TempDir(), "trebi.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer s.Close()
	for _, q := range []string{
		`INSERT INTO workspaces (id, name, path, created_at, updated_at) VALUES ('w', 'w', '/w', 't', 't')`,
		`INSERT INTO artifacts (id, workspace_id, owner_kind, owner_id, name, title, kind, latest_version, created_at, updated_at)
		 VALUES ('art_1', 'w', 'assistant', '', 'r', 'R', 'html', 1, 't', 't')`,
		`INSERT INTO artifact_shares (artifact_id, follow, data_mode, state, created_at, updated_at) VALUES ('art_1', 'newest', 'copy', 'active', 't', 't')`,
		`INSERT INTO share_passwords (id, name, changed_at, created_at, updated_at) VALUES ('spw_1', 'Clients', 't', 't', 't')`,
	} {
		if _, err := s.DB().Exec(q); err != nil {
			t.Fatal(err)
		}
	}
	var access, passwordID string
	if err := s.DB().QueryRow(`SELECT access, password_id FROM artifact_shares WHERE artifact_id = 'art_1'`).Scan(&access, &passwordID); err != nil || access != "password" || passwordID != "" {
		t.Fatalf("defaults: access %q, password_id %q (err %v)", access, passwordID, err)
	}
	var cloudID string
	var version, revision int
	if err := s.DB().QueryRow(`SELECT cloud_id, password_version, revision FROM share_passwords WHERE id = 'spw_1'`).Scan(&cloudID, &version, &revision); err != nil ||
		cloudID != "" || version != 1 || revision != 1 {
		t.Fatalf("saved password defaults: %q %d %d (err %v)", cloudID, version, revision, err)
	}
	if _, err := s.DB().Exec(`INSERT INTO share_passwords (id, name, changed_at, created_at, updated_at) VALUES ('spw_2', 'clients', 't', 't', 't')`); err == nil {
		t.Fatal("two names that differ only in case must be refused")
	}
}

func TestMigration96(t *testing.T) {
	t.Parallel()
	path := filepath.Join(t.TempDir(), "trebi.db")
	d, err := sql.Open("sqlite", path)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := d.Exec(`CREATE TABLE schema_migrations (version INTEGER PRIMARY KEY, applied_at TEXT NOT NULL)`); err != nil {
		t.Fatal(err)
	}
	if err := applyStep(d, baseVersion, baseSchema()); err != nil {
		t.Fatal(err)
	}
	for i := range 95 - baseVersion {
		if err := applyStep(d, baseVersion+1+i, migrations()[i]); err != nil {
			t.Fatal(err)
		}
	}
	rows := []struct{ id, summary, text, eventType, want string }{
		{"text", `{"id":"1","type":"message"`, "  Hello\nworld  ", "message", "Hello world"},
		{"json_text", `{"id":"2"`, `{"line":1}`, "state.changed", "State changed"},
		{"type", `{"id":"3"`, "", "work_item.created", "Work item created"},
		{"nothing", `{"v":1`, "", "", ""},
		{"kept", "Already a line", "other", "message", "Already a line"},
	}
	for _, r := range rows {
		if _, err := d.Exec(`INSERT INTO events (id, connector, received_at, summary, trace_id, text, event_type) VALUES (?, 'c', 't', ?, 't', ?, ?)`,
			r.id, r.summary, r.text, r.eventType); err != nil {
			t.Fatal(err)
		}
	}
	if err := d.Close(); err != nil {
		t.Fatal(err)
	}
	s, err := OpenPath(path)
	if err != nil {
		t.Fatal(err)
	}
	defer s.Close()
	for _, r := range rows {
		var got string
		if err := s.DB().QueryRow(`SELECT summary FROM events WHERE id = ?`, r.id).Scan(&got); err != nil || got != r.want {
			t.Errorf("%s: summary %q (err %v), want %q", r.id, got, err, r.want)
		}
	}
}

func TestMigration98(t *testing.T) {
	t.Parallel()
	s := openAt97(t, []string{
		`INSERT INTO conversations (id, workspace_id, key, created_at, updated_at) VALUES ('cg', 'w', 'g', 't', 't')`,
		`INSERT INTO conversation_channels (id, conversation_id, connector, instance, room, created_at) VALUES ('ch1', 'cg', 'whatsapp', 'con_wa', 'g1@g.us', 't')`,
		`INSERT INTO conversation_messages (id, conversation_id, role, text, created_at) VALUES ('mg', 'cg', 'user', 'hi', 't')`,
		`INSERT INTO runs (id, workspace_id, job_id, status, trace_id, started_at, updated_at, conversation_id) VALUES ('rg', 'w', 'j', 'ok', 't', 't', 't', 'cg')`,
		`INSERT INTO runs (id, workspace_id, job_id, status, trace_id, started_at, updated_at) VALUES ('rcron', 'w', 'j', 'ok', 't', 't', 't')`,
		`INSERT INTO events (id, connector, instance, received_at, trace_id, room, raw_json) VALUES ('eg', 'whatsapp', 'con_wa', 't', 't', 'g1@g.us', '{"room":{"id":"g1@g.us","kind":"group"}}')`,
		`INSERT INTO events (id, connector, instance, received_at, trace_id) VALUES ('enoroom', 'cron', 'cron', 't', 't')`,
	})
	for _, c := range []struct{ table, id, want string }{
		{"conversations", "cg", "legacy"},
		{"conversation_messages", "mg", "legacy"},
		{"runs", "rg", "legacy"},
		{"runs", "rcron", "legacy"},
		{"events", "eg", "legacy"},
		{"events", "enoroom", ""},
	} {
		if got := audienceOf(t, s, c.table, c.id); got != c.want {
			t.Errorf("%s %s: audience %q, want %q", c.table, c.id, got, c.want)
		}
	}
	var viewer string
	if err := s.DB().QueryRow(`SELECT viewer_id FROM runs WHERE id = 'rg'`).Scan(&viewer); err != nil || viewer != "" {
		t.Fatalf("viewer_id %q (err %v)", viewer, err)
	}
	var n int
	if err := s.DB().QueryRow(`SELECT count(*) FROM audiences`).Scan(&n); err != nil || n != 0 {
		t.Fatalf("audiences %d (err %v), want 0", n, err)
	}
}

func TestMigration98StampsDirectChats(t *testing.T) {
	t.Parallel()
	s := openAt97(t, []string{
		// A WhatsApp direct chat: the phone and the LID of one person, and one self message.
		`INSERT INTO conversations (id, workspace_id, key, created_at, updated_at) VALUES ('cdm', 'w', 'dm', 't', 't')`,
		`INSERT INTO conversation_channels (id, conversation_id, connector, instance, room, created_at) VALUES ('ch1', 'cdm', 'whatsapp', 'con_wa', '5511@s.whatsapp.net', 't')`,
		`INSERT INTO channel_pointers (workspace_id, connector, instance, room, conversation_id, updated_at) VALUES ('w', 'whatsapp', 'con_wa', '5511@s.whatsapp.net', 'cdm', 't')`,
		`INSERT INTO conversation_messages (id, conversation_id, role, text, created_at) VALUES ('mdm', 'cdm', 'user', 'hi', 't')`,
		`INSERT INTO runs (id, workspace_id, job_id, status, trace_id, started_at, updated_at, conversation_id) VALUES ('rdm', 'w', 'j', 'ok', 't', 't', 't', 'cdm')`,
		`INSERT INTO events (id, connector, instance, received_at, trace_id, room, identity, raw_json) VALUES ('e1', 'whatsapp', 'con_wa', 't', 't', '5511@s.whatsapp.net', '5511@s.whatsapp.net', '{"room":{"id":"5511@s.whatsapp.net","kind":"dm"},"sender":{"id":"5511@s.whatsapp.net"}}')`,
		`INSERT INTO events (id, connector, instance, received_at, trace_id, room, identity, raw_json) VALUES ('e2', 'whatsapp', 'con_wa', 't', 't', '5511@s.whatsapp.net', '99@lid', '{"room":{"id":"5511@s.whatsapp.net","kind":"dm"},"sender":{"id":"99@lid"}}')`,
		`INSERT INTO events (id, connector, instance, received_at, trace_id, room, identity, raw_json) VALUES ('e3', 'whatsapp', 'con_wa', 't', 't', '5511@s.whatsapp.net', 'me@s.whatsapp.net', '{"room":{"id":"5511@s.whatsapp.net","kind":"dm"},"sender":{"id":"me@s.whatsapp.net","self":true}}')`,
		// A UI chat.
		`INSERT INTO conversations (id, workspace_id, key, created_at, updated_at) VALUES ('cui', 'w', 'ui', 't', 't')`,
		`INSERT INTO conversation_messages (id, conversation_id, role, text, created_at) VALUES ('mui', 'cui', 'user', 'hello', 't')`,
		`INSERT INTO runs (id, workspace_id, job_id, status, trace_id, started_at, updated_at, conversation_id) VALUES ('rui', 'w', 'j', 'ok', 't', 't', 't', 'cui')`,
		// A group.
		`INSERT INTO conversations (id, workspace_id, key, created_at, updated_at) VALUES ('cg', 'w', 'g', 't', 't')`,
		`INSERT INTO conversation_channels (id, conversation_id, connector, instance, room, created_at) VALUES ('ch2', 'cg', 'whatsapp', 'con_wa', 'g1@g.us', 't')`,
		`INSERT INTO conversation_messages (id, conversation_id, role, text, created_at) VALUES ('mg', 'cg', 'user', 'all', 't')`,
		`INSERT INTO events (id, connector, instance, received_at, trace_id, room, identity, raw_json) VALUES ('eg', 'whatsapp', 'con_wa', 't', 't', 'g1@g.us', '5511@s.whatsapp.net', '{"room":{"id":"g1@g.us","kind":"group"},"sender":{"id":"5511@s.whatsapp.net"}}')`,
	})
	dm := audienceOf(t, s, "conversations", "cdm")
	if dm == "" || dm == "legacy" {
		t.Fatalf("direct chat audience %q", dm)
	}
	for _, c := range []struct{ table, id string }{
		{"conversation_messages", "mdm"}, {"runs", "rdm"}, {"events", "e1"}, {"events", "e2"}, {"events", "e3"},
	} {
		if got := audienceOf(t, s, c.table, c.id); got != dm {
			t.Errorf("%s %s: audience %q, want %q", c.table, c.id, got, dm)
		}
	}
	var instance, room, members string
	if err := s.DB().QueryRow(`SELECT instance, room, members FROM audiences WHERE id = ?`, dm).Scan(&instance, &room, &members); err != nil {
		t.Fatal(err)
	}
	if instance != "con_wa" || room != "5511@s.whatsapp.net" || members != "con_wa:5511@s.whatsapp.net\ncon_wa:99@lid" {
		t.Fatalf("direct chat row: %q %q %q", instance, room, members)
	}
	ui := audienceOf(t, s, "conversations", "cui")
	for _, c := range []struct{ table, id string }{{"conversation_messages", "mui"}, {"runs", "rui"}} {
		if got := audienceOf(t, s, c.table, c.id); got != ui {
			t.Errorf("%s %s: audience %q, want %q", c.table, c.id, got, ui)
		}
	}
	if err := s.DB().QueryRow(`SELECT instance, room, members FROM audiences WHERE id = ?`, ui).Scan(&instance, &room, &members); err != nil {
		t.Fatal(err)
	}
	if instance != "ui" || room != "cui" || members != "admins" {
		t.Fatalf("UI chat row: %q %q %q", instance, room, members)
	}
	for _, c := range []struct{ table, id string }{{"conversations", "cg"}, {"conversation_messages", "mg"}, {"events", "eg"}} {
		if got := audienceOf(t, s, c.table, c.id); got != "legacy" {
			t.Errorf("group %s %s: audience %q, want legacy", c.table, c.id, got)
		}
	}
}

// openAt97 returns a database at version 97. seed writes the old rows, and
// the returned store runs migration 98 on them.
func openAt97(t *testing.T, seed []string) *Store {
	t.Helper()
	path := filepath.Join(t.TempDir(), "trebi.db")
	d, err := sql.Open("sqlite", path)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := d.Exec(`CREATE TABLE schema_migrations (version INTEGER PRIMARY KEY, applied_at TEXT NOT NULL)`); err != nil {
		t.Fatal(err)
	}
	if err := applyStep(d, baseVersion, baseSchema()); err != nil {
		t.Fatal(err)
	}
	for i := range 97 - baseVersion {
		if err := applyStep(d, baseVersion+1+i, migrations()[i]); err != nil {
			t.Fatal(err)
		}
	}
	for _, q := range seed {
		if _, err := d.Exec(q); err != nil {
			t.Fatalf("%s: %v", q, err)
		}
	}
	if err := d.Close(); err != nil {
		t.Fatal(err)
	}
	s, err := OpenPath(path)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = s.Close() })
	return s
}

func audienceOf(t *testing.T, s *Store, table, id string) string {
	t.Helper()
	var aud string
	if err := s.DB().QueryRow(`SELECT audience_id FROM `+table+` WHERE id = ?`, id).Scan(&aud); err != nil {
		t.Fatalf("%s %s: %v", table, id, err)
	}
	return aud
}

func TestMigration99(t *testing.T) {
	t.Parallel()
	s, err := OpenPath(filepath.Join(t.TempDir(), "trebi.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer s.Close()
	for _, name := range []string{"journal", "journal_fts", "journal_vocab"} {
		var n int
		if err := s.DB().QueryRow(`SELECT count(*) FROM sqlite_master WHERE name = ?`, name).Scan(&n); err != nil || n != 1 {
			t.Fatalf("%s: %d (err %v)", name, n, err)
		}
	}
	res, err := s.DB().Exec(`INSERT INTO journal (id, workspace_id, family_id, kind, text, at) VALUES ('jr_1', 'ws_1', 'agt_1', 'note', 'Ação no trem', 't')`)
	if err != nil {
		t.Fatal(err)
	}
	seq, _ := res.LastInsertId()
	if _, err := s.DB().Exec(`INSERT INTO journal_fts (rowid, text) VALUES (?, 'Ação no trem')`, seq); err != nil {
		t.Fatal(err)
	}
	var id string
	if err := s.DB().QueryRow(`SELECT j.id FROM journal_fts f JOIN journal j ON j.seq = f.rowid WHERE journal_fts MATCH 'acao'`).Scan(&id); err != nil || id != "jr_1" {
		t.Fatalf("match acao: %q (err %v)", id, err)
	}
	var docs int
	if err := s.DB().QueryRow(`SELECT doc FROM journal_vocab WHERE term = 'trem'`).Scan(&docs); err != nil || docs != 1 {
		t.Fatalf("vocab trem: %d (err %v)", docs, err)
	}
}

func TestMigration100(t *testing.T) {
	t.Parallel()
	s, err := OpenPath(filepath.Join(t.TempDir(), "trebi.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer s.Close()
	if _, err := s.DB().Exec(`INSERT INTO questions (id, workspace_id, family_id, owner_id, text, status, asked_at, expires_at, updated_at)
		VALUES ('qs_1', 'ws_1', 'agt_1', 'job_1', 'What was it for?', 'open', 't', 't', 't')`); err != nil {
		t.Fatal(err)
	}
	for _, id := range []string{"q1", "q2"} {
		if _, err := s.DB().Exec(`INSERT INTO question_messages (question_id, instance, message_id, kind, at) VALUES (?, 'con_wa', 'm1', 'ask', 't')`, id); err != nil {
			t.Fatal(err)
		}
	}
	if _, err := s.DB().Exec(`INSERT INTO question_messages (question_id, instance, message_id, kind, at) VALUES ('q1', 'con_wa', 'm1', 'remind', 't')`); err == nil {
		t.Fatal("a second row of one question and one message: want a key error")
	}
	var rev int
	var replied sql.NullString
	if err := s.DB().QueryRow(`SELECT revision, replied_at FROM questions WHERE id = 'qs_1'`).Scan(&rev, &replied); err != nil || rev != 1 || replied.Valid {
		t.Fatalf("revision %d replied %v (err %v)", rev, replied, err)
	}
}

func TestMigration103(t *testing.T) {
	t.Parallel()
	path := filepath.Join(t.TempDir(), "trebi.db")
	d, err := sql.Open("sqlite", path)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := d.Exec(`CREATE TABLE schema_migrations (version INTEGER PRIMARY KEY, applied_at TEXT NOT NULL)`); err != nil {
		t.Fatal(err)
	}
	if err := applyStep(d, baseVersion, baseSchema()); err != nil {
		t.Fatal(err)
	}
	for i, step := range migrations() {
		if baseVersion+1+i >= 103 {
			break
		}
		if err := applyStep(d, baseVersion+1+i, step); err != nil {
			t.Fatal(err)
		}
	}
	if _, err := d.Exec(`INSERT INTO event_queue (id, connector, workspace_id, job_id, kind, status, created_at, updated_at, follow_up)
		VALUES ('q1', 'discord', 'ws1', 'job1', 'job', 'pending', 't', 't', 1)`); err != nil {
		t.Fatal(err)
	}
	if err := d.Close(); err != nil {
		t.Fatal(err)
	}
	s, err := OpenPath(path)
	if err != nil {
		t.Fatal(err)
	}
	defer s.Close()
	var continues bool
	if err := s.DB().QueryRow(`SELECT continues FROM event_queue WHERE id = 'q1'`).Scan(&continues); err != nil {
		t.Fatal(err)
	}
	if !continues {
		t.Fatal("continues: got false, want true")
	}
}

// TestMigration107 proves the apps table: its unique name, its cascade, and its key on the artifact.
func TestMigration107(t *testing.T) {
	t.Parallel()
	path := filepath.Join(t.TempDir(), "trebi.db")
	d, err := sql.Open("sqlite", path)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := d.Exec(`CREATE TABLE schema_migrations (version INTEGER PRIMARY KEY, applied_at TEXT NOT NULL)`); err != nil {
		t.Fatal(err)
	}
	if err := applyStep(d, baseVersion, baseSchema()); err != nil {
		t.Fatal(err)
	}
	for i, step := range migrations() {
		if baseVersion+1+i >= 107 {
			break
		}
		if err := applyStep(d, baseVersion+1+i, step); err != nil {
			t.Fatal(err)
		}
	}
	for _, id := range []string{"art_1", "art_2"} {
		if _, err := d.Exec(`INSERT INTO artifacts (id, workspace_id, owner_kind, name, title, kind, latest_version, created_at, updated_at)
			VALUES (?, 'ws1', 'assistant', ?, 'Designs', 'app', 1, 't', 't')`, id, id); err != nil {
			t.Fatal(err)
		}
	}
	if err := d.Close(); err != nil {
		t.Fatal(err)
	}
	s, err := OpenPath(path)
	if err != nil {
		t.Fatal(err)
	}
	defer s.Close()
	for _, name := range []string{"apps", "apps_name"} {
		var n int
		if err := s.DB().QueryRow(`SELECT count(*) FROM sqlite_master WHERE name = ?`, name).Scan(&n); err != nil || n != 1 {
			t.Fatalf("%s: %d (err %v)", name, n, err)
		}
	}
	const row = `INSERT INTO apps (artifact_id, workspace_id, name, version, rev, manifest_json, created_at, updated_at) VALUES (?, 'ws1', ?, 1, 1, '{}', 't', 't')`
	if _, err := s.DB().Exec(row, "art_1", "designs"); err != nil {
		t.Fatal(err)
	}
	if _, err := s.DB().Exec(row, "art_2", "designs"); err == nil {
		t.Fatal("a second app with the name designs: want a unique error")
	}
	if _, err := s.DB().Exec(row, "art_none", "other"); err == nil {
		t.Fatal("an app with no artifact: want a key error")
	}
	var rev, installed int
	var installErr string
	if err := s.DB().QueryRow(`SELECT revision, installed_version, install_error FROM apps WHERE artifact_id = 'art_1'`).Scan(&rev, &installed, &installErr); err != nil || rev != 1 || installed != 0 || installErr != "" {
		t.Fatalf("defaults: revision %d installed %d error %q (err %v)", rev, installed, installErr, err)
	}
	if _, err := s.DB().Exec(`DELETE FROM artifacts WHERE id = 'art_1'`); err != nil {
		t.Fatal(err)
	}
	var n int
	if err := s.DB().QueryRow(`SELECT count(*) FROM apps`).Scan(&n); err != nil || n != 0 {
		t.Fatalf("the apps row of a deleted artifact stays: %d (err %v)", n, err)
	}
}

// TestMigration108 proves the stopped column of an app: an old row starts as not stopped.
func TestMigration108(t *testing.T) {
	t.Parallel()
	path := filepath.Join(t.TempDir(), "trebi.db")
	d, err := sql.Open("sqlite", path)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := d.Exec(`CREATE TABLE schema_migrations (version INTEGER PRIMARY KEY, applied_at TEXT NOT NULL)`); err != nil {
		t.Fatal(err)
	}
	if err := applyStep(d, baseVersion, baseSchema()); err != nil {
		t.Fatal(err)
	}
	for i, step := range migrations() {
		if baseVersion+1+i >= 108 {
			break
		}
		if err := applyStep(d, baseVersion+1+i, step); err != nil {
			t.Fatal(err)
		}
	}
	if _, err := d.Exec(`INSERT INTO artifacts (id, workspace_id, owner_kind, name, title, kind, latest_version, created_at, updated_at)
		VALUES ('art_1', 'ws1', 'assistant', 'art_1', 'Designs', 'app', 1, 't', 't')`); err != nil {
		t.Fatal(err)
	}
	if _, err := d.Exec(`INSERT INTO apps (artifact_id, workspace_id, name, version, rev, manifest_json, created_at, updated_at)
		VALUES ('art_1', 'ws1', 'designs', 1, 1, '{}', 't', 't')`); err != nil {
		t.Fatal(err)
	}
	if err := d.Close(); err != nil {
		t.Fatal(err)
	}
	s, err := OpenPath(path)
	if err != nil {
		t.Fatal(err)
	}
	defer s.Close()
	var stopped int
	if err := s.DB().QueryRow(`SELECT stopped FROM apps WHERE artifact_id = 'art_1'`).Scan(&stopped); err != nil || stopped != 0 {
		t.Fatalf("an old row: stopped %d (err %v), want 0", stopped, err)
	}
	if _, err := s.DB().Exec(`UPDATE apps SET stopped = 1, revision = revision + 1 WHERE artifact_id = 'art_1'`); err != nil {
		t.Fatal(err)
	}
	if err := s.DB().QueryRow(`SELECT stopped, revision FROM apps WHERE artifact_id = 'art_1'`).Scan(&stopped, new(int)); err != nil || stopped != 1 {
		t.Fatalf("a stop: stopped %d (err %v), want 1", stopped, err)
	}
}

// TestMigration109 proves the app_activity table: its key on the artifact, and its cascade.
func TestMigration109(t *testing.T) {
	t.Parallel()
	path := filepath.Join(t.TempDir(), "trebi.db")
	d, err := sql.Open("sqlite", path)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := d.Exec(`CREATE TABLE schema_migrations (version INTEGER PRIMARY KEY, applied_at TEXT NOT NULL)`); err != nil {
		t.Fatal(err)
	}
	if err := applyStep(d, baseVersion, baseSchema()); err != nil {
		t.Fatal(err)
	}
	for i, step := range migrations() {
		if baseVersion+1+i >= 109 {
			break
		}
		if err := applyStep(d, baseVersion+1+i, step); err != nil {
			t.Fatal(err)
		}
	}
	if _, err := d.Exec(`INSERT INTO artifacts (id, workspace_id, owner_kind, name, title, kind, latest_version, created_at, updated_at)
		VALUES ('art_1', 'ws1', 'assistant', 'designs', 'Designs', 'app', 1, 't', 't')`); err != nil {
		t.Fatal(err)
	}
	if _, err := d.Exec(`INSERT INTO apps (artifact_id, workspace_id, name, version, rev, manifest_json, created_at, updated_at)
		VALUES ('art_1', 'ws1', 'designs', 1, 1, '{}', 't', 't')`); err != nil {
		t.Fatal(err)
	}
	if err := d.Close(); err != nil {
		t.Fatal(err)
	}
	s, err := OpenPath(path)
	if err != nil {
		t.Fatal(err)
	}
	defer s.Close()
	for _, name := range []string{"app_activity", "app_activity_at"} {
		var n int
		if err := s.DB().QueryRow(`SELECT count(*) FROM sqlite_master WHERE name = ?`, name).Scan(&n); err != nil || n != 1 {
			t.Fatalf("%s: %d (err %v)", name, n, err)
		}
	}
	const row = `INSERT INTO app_activity (id, artifact_id, kind, actor, text, at) VALUES (?, ?, 'app.opened', 'owner', 'Opened the app', 't')`
	if _, err := s.DB().Exec(row, "01A", "art_1"); err != nil {
		t.Fatal(err)
	}
	if _, err := s.DB().Exec(row, "01B", "art_none"); err == nil {
		t.Fatal("a row of an artifact that is not there: want a key error")
	}
	var attrs string
	if err := s.DB().QueryRow(`SELECT attrs_json FROM app_activity WHERE id = '01A'`).Scan(&attrs); err != nil || attrs != "{}" {
		t.Fatalf("attrs_json of a new row: %q (err %v), want {}", attrs, err)
	}
	if _, err := s.DB().Exec(`DELETE FROM artifacts WHERE id = 'art_1'`); err != nil {
		t.Fatal(err)
	}
	var n int
	if err := s.DB().QueryRow(`SELECT count(*) FROM app_activity`).Scan(&n); err != nil || n != 0 {
		t.Fatalf("the activity rows of a deleted artifact stay: %d (err %v)", n, err)
	}
}

// TestMigration110 proves the app_approvals table: its defaults, its key on the artifact, and its cascade.
func TestMigration110(t *testing.T) {
	t.Parallel()
	path := filepath.Join(t.TempDir(), "trebi.db")
	d, err := sql.Open("sqlite", path)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := d.Exec(`CREATE TABLE schema_migrations (version INTEGER PRIMARY KEY, applied_at TEXT NOT NULL)`); err != nil {
		t.Fatal(err)
	}
	if err := applyStep(d, baseVersion, baseSchema()); err != nil {
		t.Fatal(err)
	}
	for i, step := range migrations() {
		if baseVersion+1+i >= 110 {
			break
		}
		if err := applyStep(d, baseVersion+1+i, step); err != nil {
			t.Fatal(err)
		}
	}
	if _, err := d.Exec(`INSERT INTO artifacts (id, workspace_id, owner_kind, name, title, kind, latest_version, created_at, updated_at)
		VALUES ('art_1', 'ws1', 'assistant', 'shop', 'Shop', 'app', 1, 't', 't')`); err != nil {
		t.Fatal(err)
	}
	if err := d.Close(); err != nil {
		t.Fatal(err)
	}
	s, err := OpenPath(path)
	if err != nil {
		t.Fatal(err)
	}
	defer s.Close()
	const row = `INSERT INTO app_approvals (artifact_id, state, created_at, updated_at) VALUES (?, 'pending', 't', 't')`
	if _, err := s.DB().Exec(row, "art_1"); err != nil {
		t.Fatal(err)
	}
	if _, err := s.DB().Exec(row, "art_none"); err == nil {
		t.Fatal("a row of an artifact that is not there: want a key error")
	}
	var granted, requested string
	var version, rev int
	var by, at string
	if err := s.DB().QueryRow(`SELECT granted_json, requested_json, requested_version, decided_by, decided_at, revision FROM app_approvals WHERE artifact_id = 'art_1'`).
		Scan(&granted, &requested, &version, &by, &at, &rev); err != nil || granted != "{}" || requested != "{}" || version != 0 || by != "" || at != "" || rev != 1 {
		t.Fatalf("the defaults of a new row: %q %q %d %q %q %d (err %v)", granted, requested, version, by, at, rev, err)
	}
	if _, err := s.DB().Exec(`DELETE FROM artifacts WHERE id = 'art_1'`); err != nil {
		t.Fatal(err)
	}
	var n int
	if err := s.DB().QueryRow(`SELECT count(*) FROM app_approvals`).Scan(&n); err != nil || n != 0 {
		t.Fatalf("the approval row of a deleted artifact stays: %d (err %v)", n, err)
	}
}

// TestMigration111 proves the used_at column of a request form: an old row
// starts with no used_at, and the column takes a time.
func TestMigration111(t *testing.T) {
	t.Parallel()
	path := filepath.Join(t.TempDir(), "trebi.db")
	d, err := sql.Open("sqlite", path)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := d.Exec(`CREATE TABLE schema_migrations (version INTEGER PRIMARY KEY, applied_at TEXT NOT NULL)`); err != nil {
		t.Fatal(err)
	}
	if err := applyStep(d, baseVersion, baseSchema()); err != nil {
		t.Fatal(err)
	}
	for i, step := range migrations() {
		if baseVersion+1+i >= 111 {
			break
		}
		if err := applyStep(d, baseVersion+1+i, step); err != nil {
			t.Fatal(err)
		}
	}
	if _, err := d.Exec(`INSERT INTO requests (id, run_id, workspace_id, job_id, kind, title, created_at, updated_at)
		VALUES ('req_1', 'run_1', 'ws1', 'job_1', 'job', 'Send a reply from Gmail?', 't', 't')`); err != nil {
		t.Fatal(err)
	}
	if _, err := d.Exec(`INSERT INTO request_forms (request_id, idx, type, title, allow_json, answer_json)
		VALUES ('req_1', 0, 'confirm', 'Send a reply from Gmail?', '["approve","reject"]', '{"decision":"approve"}')`); err != nil {
		t.Fatal(err)
	}
	if err := d.Close(); err != nil {
		t.Fatal(err)
	}
	s, err := OpenPath(path)
	if err != nil {
		t.Fatal(err)
	}
	defer s.Close()
	var used sql.NullString
	if err := s.DB().QueryRow(`SELECT used_at FROM request_forms WHERE request_id = 'req_1' AND idx = 0`).Scan(&used); err != nil || used.Valid {
		t.Fatalf("an old row: used_at %v (err %v), want NULL", used, err)
	}
	if _, err := s.DB().Exec(`UPDATE request_forms SET used_at = '2026-12-19T10:00:00Z' WHERE request_id = 'req_1' AND idx = 0 AND used_at IS NULL`); err != nil {
		t.Fatal(err)
	}
	if n, err := s.DB().Exec(`UPDATE request_forms SET used_at = '2026-12-19T10:00:01Z' WHERE request_id = 'req_1' AND idx = 0 AND used_at IS NULL`); err != nil {
		t.Fatal(err)
	} else if c, _ := n.RowsAffected(); c != 0 {
		t.Fatalf("a used form was used again: %d rows", c)
	}
	if err := s.DB().QueryRow(`SELECT used_at FROM request_forms WHERE request_id = 'req_1' AND idx = 0`).Scan(&used); err != nil || used.String != "2026-12-19T10:00:00Z" {
		t.Fatalf("a used form: used_at %v (err %v)", used, err)
	}
}

// TestMigration112 proves the app_agents table: its default, its key on the artifact and the agent, and its cascade.
func TestMigration112(t *testing.T) {
	t.Parallel()
	path := filepath.Join(t.TempDir(), "trebi.db")
	d, err := sql.Open("sqlite", path)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := d.Exec(`CREATE TABLE schema_migrations (version INTEGER PRIMARY KEY, applied_at TEXT NOT NULL)`); err != nil {
		t.Fatal(err)
	}
	if err := applyStep(d, baseVersion, baseSchema()); err != nil {
		t.Fatal(err)
	}
	for i, step := range migrations() {
		if baseVersion+1+i >= 112 {
			break
		}
		if err := applyStep(d, baseVersion+1+i, step); err != nil {
			t.Fatal(err)
		}
	}
	if _, err := d.Exec(`INSERT INTO artifacts (id, workspace_id, owner_kind, name, title, kind, latest_version, created_at, updated_at)
		VALUES ('art_1', 'ws1', 'agent', 'designs', 'Designs', 'app', 1, 't', 't')`); err != nil {
		t.Fatal(err)
	}
	if err := d.Close(); err != nil {
		t.Fatal(err)
	}
	s, err := OpenPath(path)
	if err != nil {
		t.Fatal(err)
	}
	defer s.Close()
	const row = `INSERT INTO app_agents (artifact_id, agent_id, created_at) VALUES (?, ?, 't')`
	for _, agent := range []string{"agt_cmo", "agt_ops"} {
		if _, err := s.DB().Exec(row, "art_1", agent); err != nil {
			t.Fatal(err)
		}
	}
	if _, err := s.DB().Exec(row, "art_1", "agt_cmo"); err == nil {
		t.Fatal("the same agent twice in one app: want a key error")
	}
	if _, err := s.DB().Exec(row, "art_none", "agt_cmo"); err == nil {
		t.Fatal("a row of an artifact that is not there: want a key error")
	}
	var by string
	if err := s.DB().QueryRow(`SELECT added_by FROM app_agents WHERE artifact_id = 'art_1' AND agent_id = 'agt_cmo'`).Scan(&by); err != nil || by != "" {
		t.Fatalf("added_by of a new row: %q (err %v), want an empty text", by, err)
	}
	if _, err := s.DB().Exec(`DELETE FROM artifacts WHERE id = 'art_1'`); err != nil {
		t.Fatal(err)
	}
	var n int
	if err := s.DB().QueryRow(`SELECT count(*) FROM app_agents`).Scan(&n); err != nil || n != 0 {
		t.Fatalf("the agent rows of a deleted artifact stay: %d (err %v)", n, err)
	}
}

// TestMigration113 proves the batches of the outbox: the table, the index,
// and the two columns of a row. An old row is in no batch and has no gap.
func TestMigration113(t *testing.T) {
	t.Parallel()
	path := filepath.Join(t.TempDir(), "trebi.db")
	d, err := sql.Open("sqlite", path)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := d.Exec(`CREATE TABLE schema_migrations (version INTEGER PRIMARY KEY, applied_at TEXT NOT NULL)`); err != nil {
		t.Fatal(err)
	}
	if err := applyStep(d, baseVersion, baseSchema()); err != nil {
		t.Fatal(err)
	}
	for i, step := range migrations() {
		if baseVersion+1+i >= 113 {
			break
		}
		if err := applyStep(d, baseVersion+1+i, step); err != nil {
			t.Fatal(err)
		}
	}
	if _, err := d.Exec(`INSERT INTO outbox (id, kind, purpose, status, created_at) VALUES ('01ROWA', 'channel', 'reply', 'pending', 't')`); err != nil {
		t.Fatal(err)
	}
	if err := d.Close(); err != nil {
		t.Fatal(err)
	}
	s, err := OpenPath(path)
	if err != nil {
		t.Fatal(err)
	}
	defer s.Close()
	for _, name := range []string{"outbox_batches", "outbox_batch"} {
		var n int
		if err := s.DB().QueryRow(`SELECT count(*) FROM sqlite_master WHERE name = ?`, name).Scan(&n); err != nil || n != 1 {
			t.Fatalf("%s: %d (err %v)", name, n, err)
		}
	}
	var batch sql.NullString
	var gap int
	if err := s.DB().QueryRow(`SELECT batch_id, gap_ms FROM outbox WHERE id = '01ROWA'`).Scan(&batch, &gap); err != nil || gap != 0 {
		t.Fatalf("an old row: batch_id %v gap_ms %d (err %v), want no batch and 0", batch, gap, err)
	}
	if err := s.DB().QueryRow(`SELECT batch_id IS NULL FROM outbox WHERE id = '01ROWA'`).Scan(new(bool)); err != nil {
		t.Fatalf("batch_id of an old row is not NULL: %v", err)
	}
	if _, err := s.DB().Exec(`INSERT INTO outbox_batches (id, gap_min_ms, gap_max_ms, window_json, created_at) VALUES ('bt_1', 30000, 90000, NULL, 't')`); err != nil {
		t.Fatal(err)
	}
	if _, err := s.DB().Exec(`INSERT INTO outbox (id, kind, purpose, status, created_at, batch_id, gap_ms, next_attempt_at)
		VALUES ('01ROWB', 'channel', 'reply', 'pending', 't', 'bt_1', 60000, NULL)`); err != nil {
		t.Fatal(err)
	}
	var workspace string
	var window sql.NullString
	var last sql.NullString
	if err := s.DB().QueryRow(`SELECT workspace_id, window_json, last_at FROM outbox_batches WHERE id = 'bt_1'`).
		Scan(&workspace, &window, &last); err != nil || workspace != "" || window.Valid || last.Valid {
		t.Fatalf("the defaults of a batch: %q %v %v (err %v)", workspace, window, last, err)
	}
	if err := s.DB().QueryRow(`SELECT gap_ms FROM outbox WHERE id = '01ROWB' AND batch_id = 'bt_1'`).Scan(&gap); err != nil || gap != 60000 {
		t.Fatalf("the gap of a batch row: %d (err %v), want 60000", gap, err)
	}
}

// TestMigration114 proves the columns of the actions of a request: an old
// request has no action state and an old form has no results, and each
// column takes a value.
func TestMigration114(t *testing.T) {
	t.Parallel()
	path := filepath.Join(t.TempDir(), "trebi.db")
	d, err := sql.Open("sqlite", path)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := d.Exec(`CREATE TABLE schema_migrations (version INTEGER PRIMARY KEY, applied_at TEXT NOT NULL)`); err != nil {
		t.Fatal(err)
	}
	if err := applyStep(d, baseVersion, baseSchema()); err != nil {
		t.Fatal(err)
	}
	for i, step := range migrations() {
		if baseVersion+1+i >= 114 {
			break
		}
		if err := applyStep(d, baseVersion+1+i, step); err != nil {
			t.Fatal(err)
		}
	}
	if _, err := d.Exec(`INSERT INTO requests (id, run_id, workspace_id, job_id, kind, title, created_at, updated_at)
		VALUES ('req_1', 'run_1', 'ws1', 'job_1', 'job', 'Reply to Scott Lee', 't', 't')`); err != nil {
		t.Fatal(err)
	}
	if _, err := d.Exec(`INSERT INTO request_forms (request_id, idx, type, title, allow_json)
		VALUES ('req_1', 0, 'review', 'Reply to Scott Lee', '["approve","edit","reject","respond"]')`); err != nil {
		t.Fatal(err)
	}
	if err := d.Close(); err != nil {
		t.Fatal(err)
	}
	s, err := OpenPath(path)
	if err != nil {
		t.Fatal(err)
	}
	defer s.Close()
	var state string
	var results sql.NullString
	if err := s.DB().QueryRow(`SELECT r.actions_state, f.results_json FROM requests r JOIN request_forms f ON f.request_id = r.id
		WHERE r.id = 'req_1' AND f.idx = 0`).Scan(&state, &results); err != nil || state != "" || results.Valid {
		t.Fatalf("old rows: actions_state %q results_json %v (err %v), want empty and NULL", state, results, err)
	}
	if _, err := s.DB().Exec(`UPDATE requests SET actions_state = 'running' WHERE id = 'req_1';
		UPDATE request_forms SET results_json = '[{"action":"send","connection":"con_1","operation":"reply_send","status":"planned"}]'
		WHERE request_id = 'req_1' AND idx = 0`); err != nil {
		t.Fatal(err)
	}
	if err := s.DB().QueryRow(`SELECT actions_state FROM requests WHERE id = 'req_1'`).Scan(&state); err != nil || state != "running" {
		t.Fatalf("actions_state of a running request: %q (err %v)", state, err)
	}
	if err := s.DB().QueryRow(`SELECT results_json FROM request_forms WHERE request_id = 'req_1' AND idx = 0`).Scan(&results); err != nil ||
		!strings.Contains(results.String, `"status":"planned"`) {
		t.Fatalf("results_json of a form: %v (err %v)", results, err)
	}
	if _, err := s.DB().Exec(`INSERT INTO requests (id, run_id, workspace_id, job_id, kind, title, created_at, updated_at)
		VALUES ('req_2', 'run_2', 'ws1', 'job_1', 'job', 'Send the report', 't', 't')`); err != nil {
		t.Fatal(err)
	}
	if err := s.DB().QueryRow(`SELECT actions_state FROM requests WHERE id = 'req_2'`).Scan(&state); err != nil || state != "" {
		t.Fatalf("actions_state of a new request with no value: %q (err %v), want the default", state, err)
	}
}

// TestMigration115 proves the person column of a phone: a phone from before
// the step has none, a new row gets none with no value, and the column
// takes a name.
func TestMigration115(t *testing.T) {
	t.Parallel()
	path := filepath.Join(t.TempDir(), "trebi.db")
	d, err := sql.Open("sqlite", path)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := d.Exec(`CREATE TABLE schema_migrations (version INTEGER PRIMARY KEY, applied_at TEXT NOT NULL)`); err != nil {
		t.Fatal(err)
	}
	if err := applyStep(d, baseVersion, baseSchema()); err != nil {
		t.Fatal(err)
	}
	for i, step := range migrations() {
		if baseVersion+1+i >= 115 {
			break
		}
		if err := applyStep(d, baseVersion+1+i, step); err != nil {
			t.Fatal(err)
		}
	}
	if _, err := d.Exec(`INSERT INTO mobile_clients (id, cloud_client_id, name, platform, public_key, scope, created_at)
		VALUES ('ph_old', 'cloud_1', 'Old phone', 'ios', X'01', 'full', 't')`); err != nil {
		t.Fatal(err)
	}
	if err := d.Close(); err != nil {
		t.Fatal(err)
	}
	s, err := OpenPath(path)
	if err != nil {
		t.Fatal(err)
	}
	defer s.Close()
	person := func(id string) string {
		var p string
		if err := s.DB().QueryRow(`SELECT person FROM mobile_clients WHERE id = ?`, id).Scan(&p); err != nil {
			t.Fatalf("person of %s: %v", id, err)
		}
		return p
	}
	if p := person("ph_old"); p != "" {
		t.Fatalf("an old phone: person %q, want none", p)
	}
	if _, err := s.DB().Exec(`INSERT INTO mobile_clients (id, cloud_client_id, name, platform, public_key, scope, created_at)
		VALUES ('ph_new', 'cloud_2', 'Studio iPad', 'android', X'02', 'full', 't')`); err != nil {
		t.Fatal(err)
	}
	if p := person("ph_new"); p != "" {
		t.Fatalf("a new phone with no value: person %q, want the default", p)
	}
	if _, err := s.DB().Exec(`UPDATE mobile_clients SET person = 'Fritz' WHERE id = 'ph_new'`); err != nil {
		t.Fatal(err)
	}
	if p := person("ph_new"); p != "Fritz" {
		t.Fatalf("a phone with a person: %q", p)
	}
}

// TestMigration116 proves the table of the resources of a run: the table
// and its index are there, an old run has no resources_at, and the upsert
// of a count adds the calls of one row.
func TestMigration116(t *testing.T) {
	t.Parallel()
	path := filepath.Join(t.TempDir(), "trebi.db")
	d, err := sql.Open("sqlite", path)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := d.Exec(`CREATE TABLE schema_migrations (version INTEGER PRIMARY KEY, applied_at TEXT NOT NULL)`); err != nil {
		t.Fatal(err)
	}
	if err := applyStep(d, baseVersion, baseSchema()); err != nil {
		t.Fatal(err)
	}
	for i, step := range migrations() {
		if baseVersion+1+i >= 116 {
			break
		}
		if err := applyStep(d, baseVersion+1+i, step); err != nil {
			t.Fatal(err)
		}
	}
	if _, err := d.Exec(`INSERT INTO runs (id, workspace_id, job_id, status, trace_id, started_at, updated_at)
		VALUES ('run_1', 'ws1', 'job_1', 'complete', 't', 't', 't')`); err != nil {
		t.Fatal(err)
	}
	if err := d.Close(); err != nil {
		t.Fatal(err)
	}
	s, err := OpenPath(path)
	if err != nil {
		t.Fatal(err)
	}
	defer s.Close()
	for _, name := range []string{"run_resources", "run_resources_kind"} {
		var n int
		if err := s.DB().QueryRow(`SELECT count(*) FROM sqlite_master WHERE name = ?`, name).Scan(&n); err != nil || n != 1 {
			t.Fatalf("%s: %d (err %v)", name, n, err)
		}
	}
	var resourcesAt sql.NullString
	if err := s.DB().QueryRow(`SELECT resources_at FROM runs WHERE id = 'run_1'`).Scan(&resourcesAt); err != nil || resourcesAt.Valid {
		t.Fatalf("an old run: resources_at %v (err %v), want NULL", resourcesAt, err)
	}
	if _, err := s.DB().Exec(`UPDATE runs SET resources_at = '2026-12-20T10:00:00Z' WHERE id = 'run_1'`); err != nil {
		t.Fatal(err)
	}
	if err := s.DB().QueryRow(`SELECT resources_at FROM runs WHERE id = 'run_1'`).Scan(&resourcesAt); err != nil || resourcesAt.String != "2026-12-20T10:00:00Z" {
		t.Fatalf("resources_at of a run: %v (err %v)", resourcesAt, err)
	}
	const upsert = `INSERT INTO run_resources (run_id, part, kind, name, calls, how, exact, first_at)
		VALUES (?, ?, ?, ?, 1, ?, 1, ?)
		ON CONFLICT (run_id, part, kind, name) DO UPDATE SET calls = run_resources.calls + excluded.calls`
	for range 3 {
		if _, err := s.DB().Exec(upsert, "run_1", "trebi:send", "connector", "con_1", "trebi", "t"); err != nil {
			t.Fatal(err)
		}
	}
	var calls, given, exact int
	var first string
	if err := s.DB().QueryRow(`SELECT calls, given, exact, first_at FROM run_resources WHERE run_id = 'run_1' AND part = 'trebi:send'`).
		Scan(&calls, &given, &exact, &first); err != nil || calls != 3 || given != 0 || exact != 1 || first != "t" {
		t.Fatalf("the upsert: calls %d given %d exact %d first_at %q (err %v)", calls, given, exact, first, err)
	}
	var rows int
	if err := s.DB().QueryRow(`SELECT count(*) FROM run_resources`).Scan(&rows); err != nil || rows != 1 {
		t.Fatalf("rows %d (err %v), want 1", rows, err)
	}
}

// TestMigration117 proves the people of an Inbox item: the table and its
// index exist, the key is the item with its workspace and person, and an
// item from before the step has no people.
func TestMigration117(t *testing.T) {
	t.Parallel()
	path := filepath.Join(t.TempDir(), "trebi.db")
	d, err := sql.Open("sqlite", path)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := d.Exec(`CREATE TABLE schema_migrations (version INTEGER PRIMARY KEY, applied_at TEXT NOT NULL)`); err != nil {
		t.Fatal(err)
	}
	if err := applyStep(d, baseVersion, baseSchema()); err != nil {
		t.Fatal(err)
	}
	for i, step := range migrations() {
		if baseVersion+1+i >= 117 {
			break
		}
		if err := applyStep(d, baseVersion+1+i, step); err != nil {
			t.Fatal(err)
		}
	}
	if _, err := d.Exec(`INSERT INTO inbox_items (id, kind, title, alert_kind, revision, created_at, updated_at)
		VALUES ('inb_old', 'approval', 'Old item', 'waiting', 1, 't', 't')`); err != nil {
		t.Fatal(err)
	}
	if err := d.Close(); err != nil {
		t.Fatal(err)
	}
	s, err := OpenPath(path)
	if err != nil {
		t.Fatal(err)
	}
	defer s.Close()
	for _, name := range []string{"inbox_people", "inbox_people_person"} {
		var n int
		if err := s.DB().QueryRow(`SELECT count(*) FROM sqlite_master WHERE name = ?`, name).Scan(&n); err != nil || n != 1 {
			t.Fatalf("%s: %d (err %v)", name, n, err)
		}
	}
	var typ string
	if err := s.DB().QueryRow(`SELECT type FROM pragma_table_info('inbox_people') WHERE name = 'inbox_id'`).Scan(&typ); err != nil || typ != "TEXT" {
		t.Fatalf("inbox_people.inbox_id type %q (err %v), want TEXT", typ, err)
	}
	var cols string
	if err := s.DB().QueryRow(`SELECT group_concat(name) FROM pragma_index_info('inbox_people_person')`).Scan(&cols); err != nil || cols != "workspace_id,person" {
		t.Fatalf("inbox_people_person columns %q (err %v), want workspace_id,person", cols, err)
	}
	var old int
	if err := s.DB().QueryRow(`SELECT count(*) FROM inbox_people WHERE inbox_id = 'inb_old'`).Scan(&old); err != nil || old != 0 {
		t.Fatalf("people of an old item: %d (err %v), want 0", old, err)
	}
	const row = `INSERT INTO inbox_people (inbox_id, workspace_id, person, role, created_at) VALUES (?, ?, ?, ?, 't')`
	for _, p := range []struct{ ws, name, role string }{{"ws_1", "Fritz", "admin"}, {"ws_1", "Emma", "member"}, {"ws_2", "Fritz", "admin"}} {
		if _, err := s.DB().Exec(row, "inb_new", p.ws, p.name, p.role); err != nil {
			t.Fatal(err)
		}
	}
	if _, err := s.DB().Exec(row, "inb_new", "ws_1", "Fritz", "member"); err == nil {
		t.Fatal("the same person of one item and workspace twice: want a key error")
	}
	var n int
	if err := s.DB().QueryRow(`SELECT count(*) FROM inbox_people WHERE person = 'Fritz' AND workspace_id = 'ws_1'`).Scan(&n); err != nil || n != 1 {
		t.Fatalf("Fritz in ws_1: %d (err %v), want 1", n, err)
	}
}

// TestMigration118 proves the end of the one-time tools_found item: the
// item and the seed flag are gone after the step, and the index of the
// skills has no used_30d column.
func TestMigration118(t *testing.T) {
	t.Parallel()
	path := filepath.Join(t.TempDir(), "trebi.db")
	d, err := sql.Open("sqlite", path)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := d.Exec(`CREATE TABLE schema_migrations (version INTEGER PRIMARY KEY, applied_at TEXT NOT NULL)`); err != nil {
		t.Fatal(err)
	}
	if err := applyStep(d, baseVersion, baseSchema()); err != nil {
		t.Fatal(err)
	}
	for i, step := range migrations() {
		if baseVersion+1+i >= 118 {
			break
		}
		if err := applyStep(d, baseVersion+1+i, step); err != nil {
			t.Fatal(err)
		}
	}
	if _, err := d.Exec(`INSERT INTO inbox_items (id, kind, alert_kind, subject, title, created_at, updated_at)
		VALUES ('inb_found', 'approval', 'tools_found', 'tool/found/9', 'Trebi found 9 tools', 't', 't'),
		('inb_other', 'health', 'tool_changed', 'tool/changed/jq', 'jq changed', 't', 't')`); err != nil {
		t.Fatal(err)
	}
	if _, err := d.Exec(`INSERT INTO system_flags (key, value) VALUES ('toolbed.seeded', '1'), ('other', '1')`); err != nil {
		t.Fatal(err)
	}
	if _, err := d.Exec(`UPDATE skill_index SET used_30d = 3`); err != nil {
		t.Fatal(err)
	}
	if err := d.Close(); err != nil {
		t.Fatal(err)
	}
	s, err := OpenPath(path)
	if err != nil {
		t.Fatal(err)
	}
	defer s.Close()
	var found, other int
	if err := s.DB().QueryRow(`SELECT count(*) FROM inbox_items WHERE alert_kind = 'tools_found'`).Scan(&found); err != nil || found != 0 {
		t.Fatalf("tools_found items after the step: %d (err %v), want 0", found, err)
	}
	if err := s.DB().QueryRow(`SELECT count(*) FROM inbox_items WHERE id = 'inb_other'`).Scan(&other); err != nil || other != 1 {
		t.Fatalf("the other item after the step: %d (err %v), want 1", other, err)
	}
	var seeded, kept int
	if err := s.DB().QueryRow(`SELECT count(*) FROM system_flags WHERE key = 'toolbed.seeded'`).Scan(&seeded); err != nil || seeded != 0 {
		t.Fatalf("the seed flag after the step: %d (err %v), want 0", seeded, err)
	}
	if err := s.DB().QueryRow(`SELECT count(*) FROM system_flags WHERE key = 'other'`).Scan(&kept); err != nil || kept != 1 {
		t.Fatalf("the other flag after the step: %d (err %v), want 1", kept, err)
	}
	var cols int
	if err := s.DB().QueryRow(`SELECT count(*) FROM pragma_table_info('skill_index') WHERE name = 'used_30d'`).Scan(&cols); err != nil || cols != 0 {
		t.Fatalf("used_30d of skill_index after the step: %d (err %v), want 0", cols, err)
	}
	if _, err := s.DB().Exec(`INSERT INTO skill_index (ref, name, scope, owner_id, provenance, path, hash, updated_at, status)
		VALUES ('global/acme', 'acme', 'global', '', 'user', '/s/acme', 'h', 't', 'active')`); err != nil {
		t.Fatalf("insert a skill with no used_30d: %v", err)
	}
}

// TestMigration119 proves the order of a person: the rail columns of the
// people of an item with their defaults, the index on the state and the
// time of the step, the table of the daily email, the signals of an item,
// and the two flags of a request.
func TestMigration119(t *testing.T) {
	t.Parallel()
	path := filepath.Join(t.TempDir(), "trebi.db")
	d, err := sql.Open("sqlite", path)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := d.Exec(`CREATE TABLE schema_migrations (version INTEGER PRIMARY KEY, applied_at TEXT NOT NULL)`); err != nil {
		t.Fatal(err)
	}
	if err := applyStep(d, baseVersion, baseSchema()); err != nil {
		t.Fatal(err)
	}
	for i, step := range migrations() {
		if baseVersion+1+i >= 119 {
			break
		}
		if err := applyStep(d, baseVersion+1+i, step); err != nil {
			t.Fatal(err)
		}
	}
	if _, err := d.Exec(`INSERT INTO inbox_items (id, kind, title, alert_kind, revision, created_at, updated_at)
		VALUES ('inb_old', 'approval', 'Old item', 'waiting', 1, 't', 't')`); err != nil {
		t.Fatal(err)
	}
	if _, err := d.Exec(`INSERT INTO inbox_people (inbox_id, workspace_id, person, role, created_at)
		VALUES ('inb_old', 'ws_1', 'Fritz', 'admin', 't')`); err != nil {
		t.Fatal(err)
	}
	if _, err := d.Exec(`INSERT INTO requests (id, run_id, workspace_id, job_id, kind, title, created_at, updated_at)
		VALUES ('req_old', 'run_1', 'ws1', 'job_1', 'job', 'Reply to Scott Lee', 't', 't')`); err != nil {
		t.Fatal(err)
	}
	if err := d.Close(); err != nil {
		t.Fatal(err)
	}
	s, err := OpenPath(path)
	if err != nil {
		t.Fatal(err)
	}
	defer s.Close()
	for _, name := range []string{"inbox_people_due", "daily_sent"} {
		var n int
		if err := s.DB().QueryRow(`SELECT count(*) FROM sqlite_master WHERE name = ?`, name).Scan(&n); err != nil || n != 1 {
			t.Fatalf("%s: %d (err %v)", name, n, err)
		}
	}
	var cols string
	if err := s.DB().QueryRow(`SELECT group_concat(name) FROM pragma_index_info('inbox_people_due')`).Scan(&cols); err != nil || cols != "state,next_at" {
		t.Fatalf("inbox_people_due columns %q (err %v), want state,next_at", cols, err)
	}
	var step int
	var state string
	var nextAt, seenAt, seenVia sql.NullString
	read := func(id string) {
		t.Helper()
		if err := s.DB().QueryRow(`SELECT step, state, next_at, seen_at, seen_via FROM inbox_people WHERE inbox_id = ?`, id).
			Scan(&step, &state, &nextAt, &seenAt, &seenVia); err != nil {
			t.Fatalf("row of %s: %v", id, err)
		}
	}
	read("inb_old")
	if step != 0 || state != "open" || nextAt.Valid || seenAt.Valid || seenVia.Valid {
		t.Fatalf("a row from before the step: step %d state %q next_at %v seen_at %v seen_via %q", step, state, nextAt, seenAt, seenVia.String)
	}
	var signals string
	if err := s.DB().QueryRow(`SELECT signals FROM inbox_items WHERE id = 'inb_old'`).Scan(&signals); err != nil || signals != "{}" {
		t.Fatalf("signals of an old item: %q (err %v), want {}", signals, err)
	}
	var payment, urgent int
	if err := s.DB().QueryRow(`SELECT payment, urgent FROM requests WHERE id = 'req_old'`).Scan(&payment, &urgent); err != nil || payment != 0 || urgent != 0 {
		t.Fatalf("flags of an old request: payment %d urgent %d (err %v), want 0 and 0", payment, urgent, err)
	}
	if _, err := s.DB().Exec(`INSERT INTO inbox_people (inbox_id, workspace_id, person, role, created_at, step, next_at, state, seen_at, seen_via)
		VALUES ('inb_new', 'ws_1', 'Emma', 'member', 't', 1, '2026-12-20T12:00:00.000000000Z', 'seen', '2026-12-20T11:00:00.000000000Z', 'app')`); err != nil {
		t.Fatalf("insert a row with the new columns: %v", err)
	}
	read("inb_new")
	if step != 1 || state != "seen" || !nextAt.Valid || !seenAt.Valid || seenVia.String != "app" {
		t.Fatalf("a new row: step %d state %q next_at %v seen_at %v seen_via %q", step, state, nextAt, seenAt, seenVia.String)
	}
	if _, err := s.DB().Exec(`UPDATE inbox_people SET state = 'done', seen_via = NULL WHERE inbox_id = 'inb_new'`); err != nil {
		t.Fatal(err)
	}
	read("inb_new")
	if state != "done" || seenVia.Valid {
		t.Fatalf("the update: state %q seen_via %v, want done and NULL", state, seenVia)
	}
	if _, err := s.DB().Exec(`UPDATE inbox_items SET signals = '{"payment":true}' WHERE id = 'inb_old';
		UPDATE requests SET payment = 1, urgent = 1 WHERE id = 'req_old'`); err != nil {
		t.Fatal(err)
	}
	if err := s.DB().QueryRow(`SELECT signals FROM inbox_items WHERE id = 'inb_old'`).Scan(&signals); err != nil || signals != `{"payment":true}` {
		t.Fatalf("signals: %q (err %v)", signals, err)
	}
	if err := s.DB().QueryRow(`SELECT payment, urgent FROM requests WHERE id = 'req_old'`).Scan(&payment, &urgent); err != nil || payment != 1 || urgent != 1 {
		t.Fatalf("flags: payment %d urgent %d (err %v), want 1 and 1", payment, urgent, err)
	}
	const daily = `INSERT INTO daily_sent (workspace_id, person, day, sent_at) VALUES (?, ?, ?, '2026-12-20T11:00:00.000000000Z')`
	if _, err := s.DB().Exec(daily, "ws_1", "Fritz", "2026-12-20"); err != nil {
		t.Fatalf("insert a daily email: %v", err)
	}
	if _, err := s.DB().Exec(daily, "ws_1", "Fritz", "2026-12-21"); err != nil {
		t.Fatalf("the next day of the same person: %v", err)
	}
	if _, err := s.DB().Exec(daily, "ws_1", "Fritz", "2026-12-20"); err == nil {
		t.Fatal("the daily email of one person and one day twice: want a key error")
	}
}

// TestMigration130 proves the rows of a step run: the table and its key are
// there, an old run has the default role and no parent, and a row takes the
// step columns.
func TestMigration130(t *testing.T) {
	t.Parallel()
	path := filepath.Join(t.TempDir(), "trebi.db")
	d, err := sql.Open("sqlite", path)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := d.Exec(`CREATE TABLE schema_migrations (version INTEGER PRIMARY KEY, applied_at TEXT NOT NULL)`); err != nil {
		t.Fatal(err)
	}
	if err := applyStep(d, baseVersion, baseSchema()); err != nil {
		t.Fatal(err)
	}
	for i, step := range migrations() {
		if baseVersion+1+i >= 130 {
			break
		}
		if err := applyStep(d, baseVersion+1+i, step); err != nil {
			t.Fatal(err)
		}
	}
	if _, err := d.Exec(`INSERT INTO runs (id, workspace_id, job_id, status, trace_id, started_at, updated_at)
		VALUES ('run_1', 'ws1', 'job_1', 'running', 't', 't', 't')`); err != nil {
		t.Fatal(err)
	}
	if err := d.Close(); err != nil {
		t.Fatal(err)
	}
	s, err := OpenPath(path)
	if err != nil {
		t.Fatal(err)
	}
	defer s.Close()
	for _, name := range []string{"run_steps", "runs_parent"} {
		var n int
		if err := s.DB().QueryRow(`SELECT count(*) FROM sqlite_master WHERE name = ?`, name).Scan(&n); err != nil || n != 1 {
			t.Fatalf("%s: %d (err %v)", name, n, err)
		}
	}
	var role string
	var parentRun, parentStep, fromStep, stepsJSON, outputsJSON sql.NullString
	err = s.DB().QueryRow(`SELECT role, parent_run_id, parent_step_id, from_step, steps_json, outputs_json FROM runs WHERE id = 'run_1'`).
		Scan(&role, &parentRun, &parentStep, &fromStep, &stepsJSON, &outputsJSON)
	if err != nil || role != "" || parentRun.Valid || parentStep.Valid || fromStep.Valid || stepsJSON.Valid || outputsJSON.Valid {
		t.Fatalf("an old run: role %q parent %v %v from %v steps %v outputs %v (err %v), want the defaults",
			role, parentRun, parentStep, fromStep, stepsJSON, outputsJSON, err)
	}
	if _, err := s.DB().Exec(`UPDATE runs SET role = 'step', parent_run_id = 'run_0', parent_step_id = 'build', from_step = 'build',
		steps_json = '{}', outputs_json = '{}' WHERE id = 'run_1'`); err != nil {
		t.Fatal(err)
	}
	err = s.DB().QueryRow(`SELECT role, parent_run_id, parent_step_id, from_step, steps_json, outputs_json FROM runs WHERE id = 'run_1'`).
		Scan(&role, &parentRun, &parentStep, &fromStep, &stepsJSON, &outputsJSON)
	if err != nil || role != "step" || parentRun.String != "run_0" || parentStep.String != "build" || fromStep.String != "build" ||
		stepsJSON.String != "{}" || outputsJSON.String != "{}" {
		t.Fatalf("a step run: role %q parent %v %v from %v steps %v outputs %v (err %v)", role, parentRun, parentStep, fromStep, stepsJSON, outputsJSON, err)
	}
	if _, err := s.DB().Exec(`INSERT INTO run_steps (run_id, step_id, try, idx, type, status, started_at, end_reason, exit_code)
		VALUES ('run_1', 'build', 1, 0, 'command', 'failed', 't', 'exit', 3)`); err != nil {
		t.Fatalf("insert a step row: %v", err)
	}
	if _, err := s.DB().Exec(`INSERT INTO run_steps (run_id, step_id, try, idx, type, status, started_at)
		VALUES ('run_1', 'build', 1, 0, 'command', 'ok', 't')`); err == nil {
		t.Fatal("the same try of one step twice: want a key error")
	}
	var end string
	var exit int
	var errText string
	var retry sql.NullString
	if err := s.DB().QueryRow(`SELECT end_reason, exit_code, error, retry_at FROM run_steps WHERE run_id = 'run_1' AND step_id = 'build'`).
		Scan(&end, &exit, &errText, &retry); err != nil || end != "exit" || exit != 3 || errText != "" || retry.Valid {
		t.Fatalf("the step row: end %q exit %d error %q retry %v (err %v)", end, exit, errText, retry, err)
	}
}

// TestAppDesignMigration proves the table of the look that a person sets.
func TestAppDesignMigration(t *testing.T) {
	t.Parallel()
	golden, err := os.ReadFile(goldenPath)
	if err != nil {
		t.Fatal(err)
	}
	for _, want := range []string{"CREATE TABLE app_design ( artifact_id TEXT PRIMARY KEY REFERENCES artifacts(id) ON DELETE CASCADE, color TEXT, icon TEXT"} {
		if !strings.Contains(string(golden), want) {
			t.Errorf("no %q in the golden schema", want)
		}
	}
}
