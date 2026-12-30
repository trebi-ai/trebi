package store_test

import (
	"context"
	"database/sql"
	"errors"
	"path/filepath"
	"testing"

	"github.com/trebi-ai/trebi/internal/store"
)

const oldArtifact = `INSERT INTO artifacts (id, workspace_id, owner_kind, name, title, kind, latest_version, created_at, updated_at) VALUES ('art_1', 'w1', 'assistant', 'r', 'R', 'report', 1, 't', 't')`

// TestStagingRunsTheSteps: the rows of an old schema get the changes of the later steps, and a schema below the base has no way in.
func TestStagingRunsTheSteps(t *testing.T) {
	t.Parallel()
	s := openTest(t)
	path := stage(t, 80, `INSERT INTO artifacts (id, workspace_id, owner_kind, name, title, kind, latest_version, created_at, updated_at) VALUES ('art_1', 'w1', 'assistant', 'r', 'R', 'report', 1, 't', 't')`,
		`INSERT INTO artifact_versions (artifact_id, n, sha256, size_bytes, mime, file_name, origin_kind, created_at) VALUES ('art_1', 1, 'aa', 5, 'text/html', 'r.html', 'run', 't0')`)
	var entry, sha string
	err := s.ReplaceFrom(context.Background(), path, func(tx *sql.Tx) error {
		return tx.QueryRow(`SELECT v.entry, f.sha256 FROM staging.artifact_versions v JOIN staging.artifact_files f ON f.artifact_id = v.artifact_id`).Scan(&entry, &sha)
	})
	if err != nil || entry != "r.html" || sha != "aa" {
		t.Fatalf("entry %q sha %q: %v", entry, sha, err)
	}
	if _, err := store.OpenStaging(filepath.Join(t.TempDir(), "x.db"), 79); !errors.Is(err, store.ErrSchemaTooOld) {
		t.Fatalf("schema 79: %v", err)
	}
}

// TestReplaceFrom: fn can delete a parent before its child comes, a new broken key or an error of fn changes nothing, and the pool keeps its keys.
func TestReplaceFrom(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	s := openTest(t)
	const version = `INSERT INTO artifact_versions (artifact_id, n, size_bytes, origin_kind, created_at) VALUES ('art_1', 1, 5, 'run', 't0')`
	for _, q := range []string{oldArtifact, version} {
		if _, err := s.DB().Exec(q); err != nil {
			t.Fatal(err)
		}
	}
	path := stage(t, store.SchemaVersion, oldArtifact)
	run := func(qs ...string) error {
		return s.ReplaceFrom(ctx, path, func(tx *sql.Tx) error {
			for _, q := range qs {
				if _, err := tx.Exec(q); err != nil {
					return err
				}
			}
			return nil
		})
	}
	const drop, back = `DELETE FROM artifacts`, `INSERT INTO artifacts SELECT * FROM staging.artifacts`
	if err := run(drop, back); err != nil {
		t.Fatal(err)
	}
	if err := run(drop); err == nil {
		t.Fatal("a version with no artifact went in")
	}
	if err := run(drop, `DELETE FROM no_table`); err == nil {
		t.Fatal("the error of fn is lost")
	}
	if n := count(t, s, `SELECT COUNT(*) FROM artifacts a JOIN artifact_versions v ON v.artifact_id = a.id`); n != 1 {
		t.Fatalf("%d rows, want 1", n)
	}
	for range 10 { // more than the connections of the pool
		if _, err := s.DB().Exec(`INSERT INTO artifact_versions (artifact_id, n, size_bytes, origin_kind, created_at) VALUES ('none', 1, 5, 'run', 't0')`); err == nil {
			t.Fatal("a connection of the pool has no foreign keys")
		}
	}
	if err := s.ReplaceFrom(ctx, filepath.Join(t.TempDir(), "none.db"), func(*sql.Tx) error { return nil }); err == nil {
		t.Fatal("no error for a staging file that is not there")
	}
}

// stage makes a staging file at version with the rows of seed, and gives its path.
func stage(t *testing.T, version int, seed ...string) string {
	t.Helper()
	path := filepath.Join(t.TempDir(), "rows #1.db")
	d, err := store.OpenStaging(path, version)
	if err != nil {
		t.Fatal(err)
	}
	for _, q := range seed {
		if _, err := d.Exec(q); err != nil {
			t.Fatalf("%s: %v", q, err)
		}
	}
	if err := store.FinishStaging(d); err != nil {
		t.Fatal(err)
	}
	if err := d.Close(); err != nil {
		t.Fatal(err)
	}
	return path
}

func count(t *testing.T, s *store.Store, q string) int {
	t.Helper()
	var n int
	if err := s.DB().QueryRow(q).Scan(&n); err != nil {
		t.Fatal(err)
	}
	return n
}
