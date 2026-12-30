package moves

import (
	"bytes"
	"context"
	"database/sql"
	"encoding/json"
	"maps"
	"net"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"github.com/trebi-ai/trebi/internal/home"
	"github.com/trebi-ai/trebi/internal/secrets"
	"github.com/trebi-ai/trebi/internal/storetest"
)

// TestPackMachineLeavesOut: the set of a machine has what a new machine can
// use, and no login or key of this machine.
func TestPackMachineLeavesOut(t *testing.T) {
	base, err := os.MkdirTemp("/tmp", "trebi-pm-*") // a socket path is at most 104 bytes
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = os.RemoveAll(base) })
	home.SetBase(base)
	t.Cleanup(func() { home.SetBase(os.Getenv("TREBI_HOME")) })
	keep := []string{"API_KEY", "token@ws_1", "oauth.con_a.app"}
	stay := []string{
		"cloud_device_key", "mobile_relay_key", "machine_link_01A", "harness.claude-zai.TOKEN", "claude.env", "share_password_1", "assistant.api_key",
	}
	for _, n := range append(slices.Clone(keep), stay...) {
		if err := secrets.HomeDir().Set(n, "value of "+n); err != nil {
			t.Fatal(err)
		}
	}
	if err := secrets.HomeDir().SetBackupKey("THE-RECOVERY-KEY"); err != nil {
		t.Fatal(err)
	}
	writeFiles(t, base, map[string]string{
		"config.yaml":                         "defaults:\n  harness: codex\napi:\n  port: 7000\nassistant:\n  api_key: old-assistant-key\n  model: m\nworkspaces:\n  root: /x\n",
		"connectors/con_a/connection.yaml":    "id: con_a\ntype: github\n",
		"connectors/con_a/cursor.json":        "{}",
		"connectors/con_a/process.json":       "{}",
		"connectors/con_a/secrets/hook":       "x",
		"connectors/con_a/state/session.json": "x",
		"connectors/con_a/state/run.lock":     "x",
		"connectors/con_a/cache/x":            "x",
		"connectors/con_a/logs/stream.jsonl":  "x",
		"connectors/con_w/connection.yaml":    "id: con_w\ntype: whatsapp\n",
		"connectors/con_w/state/session.db":   "x",
		"connectors/con_gone/cache/x":         "x",
		"skills/acme/SKILL.md":                "x",
	})
	if err := os.Symlink(filepath.Join(base, "skills", "acme"), filepath.Join(base, "skills", "linked")); err != nil {
		t.Fatal(err)
	}
	appDatabase(t, filepath.Join(base, "connectors", "con_a", "state", "live.db"))
	l, err := net.Listen("unix", filepath.Join(base, "connectors", "con_a", "state", "s.sock"))
	if err != nil {
		t.Fatal(err)
	}
	defer l.Close()

	st, err := storetest.OpenPath(filepath.Join(t.TempDir(), "trebi.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer st.Close()
	var buf bytes.Buffer
	m, err := PackMachine(context.Background(), st, &buf, PackOptions{SnapshotID: "s1"})
	if err != nil {
		t.Fatal(err)
	}
	if m.Kind != KindMachine {
		t.Fatalf("kind %q", m.Kind)
	}
	for _, bad := range append(slices.Clone(stay), "THE-RECOVERY-KEY", "old-assistant-key") {
		if bytes.Contains(buf.Bytes(), []byte(bad)) {
			t.Errorf("the archive holds %s", bad)
		}
	}
	got := untar(t, &buf)
	want := []string{
		"connectors/con_a/connection.yaml", "connectors/con_a/secrets/hook", "connectors/con_a/state/live.db", "connectors/con_a/state/session.json",
		"connectors/con_w/connection.yaml", "manifest.json", "secrets.json", "settings.yaml", "skills/acme/SKILL.md",
	}
	if names := slices.Sorted(maps.Keys(got)); !slices.Equal(names, want) {
		t.Fatalf("the archive holds\n%v, want\n%v", names, want)
	}
	var vals map[string]string
	if err := json.Unmarshal(got["secrets.json"], &vals); err != nil {
		t.Fatal(err)
	}
	if names := slices.Sorted(maps.Keys(vals)); !slices.Equal(names, slices.Sorted(slices.Values(keep))) || vals["API_KEY"] != "value of API_KEY" {
		t.Fatalf("secrets %v", names)
	}
	if s := string(got["settings.yaml"]); !strings.Contains(s, "harness: codex") || !strings.Contains(s, "model: m") || strings.Contains(s, "port") || strings.Contains(s, "root") {
		t.Fatalf("settings:\n%s", s)
	}
	file := filepath.Join(t.TempDir(), "live.db")
	if err := os.WriteFile(file, got["connectors/con_a/state/live.db"], 0o600); err != nil {
		t.Fatal(err)
	}
	db, err := sql.Open("sqlite", file)
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	var n int
	if err := db.QueryRow(`SELECT COUNT(*) FROM r`).Scan(&n); err != nil || n != 2 {
		t.Fatalf("the database copy has %d rows (err %v)", n, err)
	}
}
