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
