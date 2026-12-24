package eval

import (
	"os"
	"path/filepath"
	"testing"
)

func TestCopyCodexAuthAllowlist(t *testing.T) {
	outer := t.TempDir()
	if err := os.WriteFile(filepath.Join(outer, "auth.json"), []byte(`{"tokens":{"ok":true}}`), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(outer, "config.toml"), []byte("model = \"x\"\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(outer, "AGENTS.md"), []byte("nope"), 0o644); err != nil {
		t.Fatal(err)
	}
	t.Setenv("CODEX_HOME", outer)
	dst := t.TempDir()
	if err := copyCodexAuth(dst); err != nil {
		t.Fatal(err)
	}
	entries, err := os.ReadDir(dst)
	if err != nil {
		t.Fatal(err)
	}
	if len(entries) != 1 || entries[0].Name() != "auth.json" {
		t.Fatalf("scratch entries %v", dirNames(entries))
	}
	st, err := os.Stat(filepath.Join(dst, "auth.json"))
	if err != nil {
		t.Fatal(err)
	}
	if st.Mode().Perm() != 0o600 {
		t.Fatalf("auth.json mode %s", st.Mode())
	}
}

func TestWriteBackCodexAuthNewer(t *testing.T) {
	realHome := t.TempDir()
	scratch := t.TempDir()
	old := []byte(`{"last_refresh":"2026-08-24T16:50:41.665178Z","tokens":{"a":1}}`)
	newer := []byte(`{"last_refresh":"2026-08-31T01:00:00.000000Z","tokens":{"b":2}}`)
	if err := os.WriteFile(filepath.Join(realHome, "auth.json"), old, 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(scratch, "auth.json"), newer, 0o600); err != nil {
		t.Fatal(err)
	}
	t.Setenv("CODEX_HOME", realHome)
	if err := writeBackCodexAuth(scratch); err != nil {
		t.Fatal(err)
	}
	got, err := os.ReadFile(filepath.Join(realHome, "auth.json"))
	if err != nil {
		t.Fatal(err)
	}
	if string(got) != string(newer) {
		t.Fatalf("got %s", got)
	}
	st, err := os.Stat(filepath.Join(realHome, "auth.json"))
	if err != nil {
		t.Fatal(err)
	}
	if st.Mode().Perm() != 0o600 {
		t.Fatalf("mode %s", st.Mode())
	}
}

func TestWriteBackCodexAuthOlderOrEqual(t *testing.T) {
	realHome := t.TempDir()
	scratch := t.TempDir()
	real := []byte(`{"last_refresh":"2026-08-31T01:00:00Z","tokens":{"keep":true}}`)
	if err := os.WriteFile(filepath.Join(realHome, "auth.json"), real, 0o600); err != nil {
		t.Fatal(err)
	}
	t.Setenv("CODEX_HOME", realHome)
	for _, scratchBody := range []string{
		`{"last_refresh":"2026-08-24T16:50:41Z","tokens":{"old":true}}`,
		`{"last_refresh":"2026-08-31T01:00:00Z","tokens":{"eq":true}}`,
	} {
		if err := os.WriteFile(filepath.Join(scratch, "auth.json"), []byte(scratchBody), 0o600); err != nil {
			t.Fatal(err)
		}
		if err := writeBackCodexAuth(scratch); err != nil {
			t.Fatal(err)
		}
		got, err := os.ReadFile(filepath.Join(realHome, "auth.json"))
		if err != nil {
			t.Fatal(err)
		}
		if string(got) != string(real) {
			t.Fatalf("real mutated for %s: %s", scratchBody, got)
		}
	}
}

func TestWriteBackCodexAuthMalformed(t *testing.T) {
	realHome := t.TempDir()
	scratch := t.TempDir()
	real := []byte(`{"last_refresh":"2026-08-24T16:50:41Z"}`)
	if err := os.WriteFile(filepath.Join(realHome, "auth.json"), real, 0o600); err != nil {
		t.Fatal(err)
	}
	t.Setenv("CODEX_HOME", realHome)
	for _, bad := range []string{`{`, `{"tokens":{}}`, `{"last_refresh":""}`} {
		if err := os.WriteFile(filepath.Join(scratch, "auth.json"), []byte(bad), 0o600); err != nil {
			t.Fatal(err)
		}
		if err := writeBackCodexAuth(scratch); err == nil {
			t.Fatalf("want error for %q", bad)
		}
		got, err := os.ReadFile(filepath.Join(realHome, "auth.json"))
		if err != nil {
			t.Fatal(err)
		}
		if string(got) != string(real) {
			t.Fatalf("real mutated for %q: %s", bad, got)
		}
	}
}

func dirNames(entries []os.DirEntry) []string {
	out := make([]string, len(entries))
	for i, e := range entries {
		out[i] = e.Name()
	}
	return out
}
