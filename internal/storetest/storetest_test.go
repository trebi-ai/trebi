package storetest

import (
	"os"
	"path/filepath"
	"testing"

	"github.com/trebi-ai/trebi/internal/hometest"
	"github.com/trebi-ai/trebi/internal/store"
)

func TestOpenPathCopiesTemplate(t *testing.T) {
	a, b := filepath.Join(t.TempDir(), "a.db"), filepath.Join(t.TempDir(), "b.db")
	for _, p := range []string{a, b} {
		if _, err := os.Stat(p + "-wal"); err == nil {
			t.Fatalf("%s has a -wal before it opens", p)
		}
	}
	sa, err := OpenPath(a)
	if err != nil {
		t.Fatal(err)
	}
	defer sa.Close()
	sb, err := OpenPath(b)
	if err != nil {
		t.Fatal(err)
	}
	defer sb.Close()
	for _, st := range []*store.Store{sa, sb} {
		if got := version(t, st); got != store.SchemaVersion {
			t.Fatalf("schema version %d, want %d", got, store.SchemaVersion)
		}
	}
	if _, err := sa.DB().Exec("CREATE TABLE marker (x INTEGER)"); err != nil {
		t.Fatal(err)
	}
	if _, err := sb.DB().Exec("INSERT INTO marker VALUES (1)"); err == nil {
		t.Fatal("a write to the first store is visible in the second")
	}
}

func TestOpenPathExistingFileUnchanged(t *testing.T) {
	p := filepath.Join(t.TempDir(), "t.db")
	st, err := OpenPath(p)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := st.DB().Exec("CREATE TABLE marker (x INTEGER); INSERT INTO marker VALUES (7)"); err != nil {
		t.Fatal(err)
	}
	if err := st.Close(); err != nil {
		t.Fatal(err)
	}
	st, err = OpenPath(p)
	if err != nil {
		t.Fatal(err)
	}
	defer st.Close()
	var x int
	if err := st.DB().QueryRow("SELECT x FROM marker").Scan(&x); err != nil || x != 7 {
		t.Fatalf("row after reopen: %d, %v", x, err)
	}
}

func TestOpenPathWithoutIsolation(t *testing.T) {
	p := filepath.Join(t.TempDir(), "t.db")
	st, err := openPath("", p)
	if err != nil {
		t.Fatal(err)
	}
	defer st.Close()
	if got := version(t, st); got != store.SchemaVersion {
		t.Fatalf("schema version %d, want %d", got, store.SchemaVersion)
	}
	if hometest.Dir() == "" {
		t.Fatal("TestMain must isolate")
	}
}

func version(t *testing.T, st *store.Store) int {
	t.Helper()
	v, err := st.SchemaVersion()
	if err != nil {
		t.Fatal(err)
	}
	return v
}
