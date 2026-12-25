package home

import (
	"bytes"
	"os"
	"path/filepath"
	"sync"
	"testing"
)

func TestBasePrecedence(t *testing.T) {
	t.Cleanup(func() { SetBase("") })

	// No SetBase, no env → ~/.trebi.
	SetBase("")
	t.Setenv("TREBI_HOME", "")
	h, err := os.UserHomeDir()
	if err != nil {
		t.Skip("no user home dir")
	}
	if got, want := Base(), filepath.Join(h, ".trebi"); got != want {
		t.Fatalf("Base() = %q, want %q", got, want)
	}

	// TREBI_HOME wins over ~/.trebi.
	t.Setenv("TREBI_HOME", "/env/trebi")
	if got := Base(); got != "/env/trebi" {
		t.Fatalf("Base() = %q, want /env/trebi", got)
	}

	// SetBase wins over TREBI_HOME.
	SetBase("/set/trebi")
	if got := Base(); got != "/set/trebi" {
		t.Fatalf("Base() = %q, want /set/trebi", got)
	}
}

func TestEnsureDirsSecretsMode(t *testing.T) {
	t.Parallel()
	SetBase(t.TempDir())
	t.Cleanup(func() { SetBase("") })

	if err := EnsureDirs(); err != nil {
		t.Fatal(err)
	}
	fi, err := os.Stat(SecretsDir())
	if err != nil {
		t.Fatal(err)
	}
	if fi.Mode().Perm() != 0o700 {
		t.Fatalf("secrets dir mode = %o, want 0700", fi.Mode().Perm())
	}

	// EnsureDirs fixes a wrong existing mode.
	if err := os.Chmod(SecretsDir(), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := EnsureDirs(); err != nil {
		t.Fatal(err)
	}
	fi, err = os.Stat(SecretsDir())
	if err != nil {
		t.Fatal(err)
	}
	if fi.Mode().Perm() != 0o700 {
		t.Fatalf("secrets dir mode after fix = %o, want 0700", fi.Mode().Perm())
	}
}

func TestWriteAtomic(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "f")
	a, b := bytes.Repeat([]byte("a"), 1<<20), bytes.Repeat([]byte("b"), 1<<20)
	var wg sync.WaitGroup
	for _, data := range [][]byte{a, b} {
		wg.Go(func() {
			if err := WriteAtomic(path, data, 0o640); err != nil {
				t.Error(err)
			}
		})
	}
	wg.Wait()
	if got, err := os.ReadFile(path); err != nil || !bytes.Equal(got, a) && !bytes.Equal(got, b) {
		t.Fatalf("two writers left a mixed file: %d bytes, %v", len(got), err)
	}
	if fi, err := os.Stat(path); err != nil || fi.Mode().Perm() != 0o640 {
		t.Fatalf("mode = %v, %v", fi.Mode(), err)
	}
	// A folder with a file in it refuses the rename.
	if err := WriteAtomic(dir, a, 0o600); err == nil {
		t.Fatal("a write over a folder must fail")
	}
	for _, d := range []string{dir, filepath.Dir(dir)} {
		if left, _ := filepath.Glob(filepath.Join(d, ".trebi-write-*")); len(left) != 0 {
			t.Fatalf("temp files left: %v", left)
		}
	}
}
