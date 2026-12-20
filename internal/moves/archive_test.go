package moves

import (
	"context"
	"path/filepath"
	"strings"
	"testing"

	"github.com/trebi-ai/trebi/internal/home"
	"github.com/trebi-ai/trebi/internal/store"
)

// TestEveryTableHasAMoveRule fails when a new table is neither moved nor
// skipped with a reason. Add the table to tables or skipped.
func TestEveryTableHasAMoveRule(t *testing.T) {
	st, err := store.OpenPath(filepath.Join(t.TempDir(), "trebi.db"))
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

func openMoveStore(t *testing.T) *store.Store {
	t.Helper()
	st, err := store.OpenPath(filepath.Join(t.TempDir(), "trebi.db"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { st.Close() })
	return st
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
