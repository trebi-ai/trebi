package apps

import (
	"context"
	"database/sql"
	"errors"
	"os"
	"path/filepath"
	"slices"
	"testing"
	"time"

	"github.com/trebi-ai/trebi/internal/apps/records"
	"github.com/trebi-ai/trebi/internal/artifacts"
	"github.com/trebi-ai/trebi/internal/home"
)

func TestPointTakeConsistentWAL(t *testing.T) {
	a, path := pointApp(t)
	db := openDB(t, path)
	runSQL(t, db, `PRAGMA journal_mode=WAL; CREATE TABLE t (n); INSERT INTO t VALUES (1)`)
	tx, err := db.Begin()
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = tx.Rollback() }()
	if _, err := tx.Exec(`INSERT INTO t VALUES (2)`); err != nil {
		t.Fatal(err)
	}
	pt, err := NewPoints(nil, nil, nil).Take(context.Background(), a, PointPerson)
	if err != nil || pt.Version != 3 || pt.Bytes == 0 {
		t.Fatal(pt, err)
	}
	if n := count(t, filepath.Join(home.AppPointsDir(a.ArtifactID), pt.ID+".db")); n != 1 {
		t.Fatalf("%d rows, want the committed one", n)
	}
}

func TestPointKeep(t *testing.T) {
	a, path := pointApp(t)
	runSQL(t, openDB(t, path), `CREATE TABLE t (n)`)
	p := NewPoints(nil, nil, nil)
	start := time.Date(2026, 1, 1, 0, 0, 0, 0, time.UTC)
	now := start
	p.now = func() time.Time { return now }
	take := func(at time.Duration) {
		now = start.Add(at)
		if _, err := p.Take(context.Background(), a, PointPerson); err != nil {
			t.Fatal(err)
		}
	}
	kept := func() int {
		list, err := p.List(context.Background(), a)
		if err != nil {
			t.Fatal(err)
		}
		return len(list)
	}
	const day = 24 * time.Hour
	for i := range 30 { // 3 a day over 10 days
		take(time.Duration(i) * 8 * time.Hour)
	}
	if n := kept(); n != keepMost {
		t.Fatalf("%d points, want %d", n, keepMost)
	}
	take(40 * day)
	if n := kept(); n != keepNewest {
		t.Fatalf("%d old points, want %d", n, keepNewest)
	}
}

func TestPointMissingDB(t *testing.T) {
	a, _ := pointApp(t)
	pt, err := NewPoints(nil, nil, nil).Take(context.Background(), a, PointPerson)
	if err != nil || pt.ID != "" {
		t.Fatal(pt, err)
	}
}

func TestPointRestore(t *testing.T) {
	r, rec, id := recordsRig(t)
	ctx := context.Background()
	p := r.withPoints(rec.pool)
	nextVersion(t, r.appServices, id, noteFiles(t, true), userOrigin) // the drop of a field takes a point
	a, err := r.apps.Get(ctx, id)
	if err != nil {
		t.Fatal(err)
	}
	list, err := p.List(ctx, a)
	if err != nil || len(list) != 1 || list[0].Reason != PointMigration {
		t.Fatal(list, err)
	}
	path := a.Manifest.recordsPath(id)
	db, err := rec.pool.Open(ctx, path) // an open handle of the daemon
	if err != nil {
		t.Fatal(err)
	}
	runSQL(t, db, `CREATE TABLE t (n); INSERT INTO t VALUES (1)`)
	before, err := p.Restore(ctx, a, list[0].ID, "user")
	if err != nil || before.Reason != PointRestore {
		t.Fatal(before, err)
	}
	// The data is back, and Migrate gives it the tables of the version again.
	if hasColumn(t, rec, id, "done") {
		t.Fatal("the tables are not those of the version")
	}
	if db, err = rec.pool.Open(ctx, path); err != nil {
		t.Fatal(err)
	}
	if _, err := db.Exec(`SELECT n FROM t`); err == nil {
		t.Fatal("the data did not go back")
	}
	if n := count(t, filepath.Join(home.AppPointsDir(id), before.ID+".db")); n != 1 {
		t.Fatal("the point of the old data has", n)
	}
	acts, err := r.apps.Activity(ctx, id, ActivityOpts{})
	if err != nil || !slices.ContainsFunc(acts, func(x Activity) bool { return x.Kind == ActivityDataRestored }) {
		t.Fatal(acts, err)
	}
	if _, err := p.Restore(ctx, a, "none", "user"); !errors.Is(err, artifacts.ErrNotFound) {
		t.Fatal(err)
	}
}

func TestRestoreOfVersionChecksData(t *testing.T) {
	r, rec, id := recordsRig(t)
	ctx := context.Background()
	p := r.withPoints(rec.pool)
	r.apps.WithChecker(NewChecker(Toolchains{}, nil, CheckOptions{}))
	nextVersion(t, r.appServices, id, noteFiles(t, true), userOrigin) // version 2 drops done

	var refused *RestoreCheckError
	_, err := r.apps.Restore(ctx, id, 1, userOrigin, RestoreOpts{})
	if !errors.As(err, &refused) {
		t.Fatalf("%v, want a refused check", err)
	}
	if failed, ok := refused.Report.Failed(); !ok || failed.Step != StepRecords {
		t.Fatal(refused.Report)
	}
	if v, err := r.apps.View(ctx, id); err != nil || v.Version != 2 {
		t.Fatal(v.Version, err)
	}

	v, err := r.apps.Restore(ctx, id, 1, userOrigin, RestoreOpts{Force: true})
	if err != nil || v.Version != 3 || !hasColumn(t, rec, id, "done") {
		t.Fatal(v.Version, err)
	}
	a, err := r.apps.Get(ctx, id)
	if err != nil {
		t.Fatal(err)
	}
	list, err := p.List(ctx, a)
	if err != nil || !slices.ContainsFunc(list, func(x Point) bool { return x.Reason == PointRestore }) {
		t.Fatal(list, err)
	}
}

func TestRestoreBeforeAnAddedField(t *testing.T) {
	r, rec, id := recordsRig(t)
	ctx := context.Background()
	r.apps.WithChecker(NewChecker(Toolchains{}, nil, CheckOptions{}))
	more := noteFiles(t, false)
	more["trebi.json"] = withManifest(t, more["trebi.json"], func(m map[string]any) {
		fields := m["records"].(map[string]any)["note"].(map[string]any)["fields"].(map[string]any)
		fields["extra"] = map[string]any{"type": "text"}
	})
	nextVersion(t, r.appServices, id, more, userOrigin)

	v, err := r.apps.Restore(ctx, id, 1, userOrigin, RestoreOpts{})
	if err != nil || v.Version != 3 || v.Records.Error != "" || v.Records.Pending {
		t.Fatal(v.Version, v.Records, err)
	}
	if target, err := rec.Target(ctx, id); err != nil || !hasColumn(t, rec, id, "extra") {
		t.Fatal(target, err)
	} else if note, _ := target.Spec.Type("note"); slices.ContainsFunc(note.Fields, func(f records.Field) bool { return f.Name == "extra" }) {
		t.Fatal("the old version does not name extra")
	}
}

func TestActivateTakesPointOnNewMigration(t *testing.T) {
	s := newAppServices(t, true, Options{})
	ctx := context.Background()
	p := s.withPoints(records.NewPool())
	v, err := saveAs(s, "ws1", "shop", shopFiles(), userOrigin)
	if err != nil {
		t.Fatal(err)
	}
	a, err := s.apps.Get(ctx, v.ArtifactID)
	if err != nil {
		t.Fatal(err)
	}
	runSQL(t, openDB(t, a.Manifest.recordsPath(a.ArtifactID)), `CREATE TABLE t (n)`)
	taken := func() []Point {
		list, err := p.List(ctx, a)
		if err != nil {
			t.Fatal(err)
		}
		return list
	}
	nextVersion(t, s, a.ArtifactID, withFile(shopFiles(), "web/more.txt", "x"), userOrigin)
	if list := taken(); len(list) != 0 {
		t.Fatal("no new migration", list)
	}
	nextVersion(t, s, a.ArtifactID, withFile(shopFiles(), "migrations/001_more.sql", "CREATE TABLE more (n);"), userOrigin)
	if list := taken(); len(list) != 1 || list[0].Reason != PointVersion {
		t.Fatal(list)
	}
}

// pointApp is an app with a database in a Trebi home of this test.
func pointApp(t *testing.T) (App, string) {
	t.Helper()
	home.SetBase(t.TempDir())
	t.Cleanup(func() { home.SetBase("") })
	a := App{ArtifactID: "art_points", Version: 3}
	a.Manifest.Data.Database = "app.db"
	if err := os.MkdirAll(home.AppDataDir(a.ArtifactID), 0o700); err != nil {
		t.Fatal(err)
	}
	return a, a.Manifest.recordsPath(a.ArtifactID)
}

func openDB(t *testing.T, path string) *sql.DB {
	t.Helper()
	db, err := sql.Open("sqlite", path)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = db.Close() })
	return db
}

func runSQL(t *testing.T, db *sql.DB, query string) {
	t.Helper()
	if _, err := db.Exec(query); err != nil {
		t.Fatal(err)
	}
}

func count(t *testing.T, path string) (n int) {
	t.Helper()
	db := openDB(t, path)
	defer db.Close()
	if err := db.QueryRow(`SELECT count(*) FROM t`).Scan(&n); err != nil {
		t.Fatal(err)
	}
	return n
}

// withPoints wires the restore points, with a supervisor that runs no service.
func (s *appServices) withPoints(pool *records.Pool) *Points {
	p := NewPoints(s.apps, pool, NewSupervisor(s.st, s.apps, s.apps.tc, nil, NewTokens(), SupervisorOptions{}))
	s.apps.WithPoints(p)
	return p
}
