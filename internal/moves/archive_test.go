package moves

import (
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
