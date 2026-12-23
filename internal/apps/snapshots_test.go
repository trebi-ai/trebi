package apps

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"testing"
	"time"

	core "github.com/trebi-ai/trebi-artifacts"

	"github.com/trebi-ai/trebi/internal/artifacts"
	"github.com/trebi-ai/trebi/internal/config"
	"github.com/trebi-ai/trebi/internal/home"
	"github.com/trebi-ai/trebi/internal/waittest"
)

const snapshotManifest = `{"schema":"trebi-app/1","kind":"app","title":"Shop","entry":"index.html","records":{` +
	`"car":{"fields":{"name":{"type":"text"}}},` +
	`"job":{"fields":{"car":{"type":"link","to":"car"},"day":{"type":"date"},"cost":{"type":"money","currency":"BRL"},` +
	`"count":{"type":"number","decimals":0},"score":{"type":"number"},"done":{"type":"yes_no"},"took":{"type":"duration"}}},` +
	`"old":{"snapshot":{"off":true},"fields":{"name":{"type":"text"}}}}}`

type snapshotRig struct {
	s     *Snapshots
	rec   *Records
	app   App
	clock time.Time
}

func (r *snapshotRig) exec(t *testing.T, query string, args ...any) {
	t.Helper()
	db, err := r.rec.pool.Open(context.Background(), r.app.Manifest.recordsPath(r.app.ArtifactID))
	if err == nil {
		_, err = db.ExecContext(context.Background(), query, args...)
	}
	if err != nil {
		t.Fatal(err)
	}
}

func (r *snapshotRig) index(t *testing.T) SnapshotIndex {
	t.Helper()
	idx, err := r.s.Index(context.Background(), r.app, "job")
	if err != nil {
		t.Fatal(err)
	}
	return idx
}

func (r *snapshotRig) files(t *testing.T) []string {
	t.Helper()
	got, err := filepath.Glob(filepath.Join(home.AppDataDir(r.app.ArtifactID), "snapshots", "job", "*"))
	if err != nil {
		t.Fatal(err)
	}
	return got
}

func TestSnapshotBuildIndex(t *testing.T) {
	r, _ := newSnapshotRig(t, 30_000)
	idx := r.index(t)
	want := artifacts.Schema{{Name: "id", Type: "string"}, {Name: "car", Type: "string"}, {Name: "car_title", Type: "string"},
		{Name: "day", Type: "date"}, {Name: "cost", Type: "decimal(18,2)"}, {Name: "count", Type: "int64"}, {Name: "score", Type: "float64"},
		{Name: "done", Type: "bool"}, {Name: "took", Type: "int64"}, {Name: "created_at", Type: "timestamp"}, {Name: "updated_at", Type: "timestamp"}}
	if idx.Rows != 30_000 || idx.Sort != "day" || !reflect.DeepEqual(idx.Schema, want) || idx.Building || idx.ChangeSeq == 0 {
		t.Fatalf("index %+v", idx)
	}
	f, err := os.Open(filepath.Join(home.AppDataDir(r.app.ArtifactID), "snapshots", idx.File))
	if err != nil {
		t.Fatal(err)
	}
	defer f.Close()
	_, rows, err := artifacts.ReadParquet(context.Background(), f, idx.Bytes, nil, 0, 1)
	row := []any{"j000001", "c1", "Civic", "2026-01-01", "12.50", int64(1), 1.5, true, int64(60), "2026-01-01T00:00:00Z", "2026-01-01T00:00:00Z"}
	if err != nil || !reflect.DeepEqual(rows[0], row) {
		t.Fatalf("row %#v %v", rows, err)
	}
	for range 2 {
		if _, err := r.s.Build(context.Background(), r.app, "job"); err != nil {
			t.Fatal(err)
		}
	}
	if got := r.files(t); len(got) != 2 || filepath.Base(got[0]) == filepath.Base(idx.File) {
		t.Fatalf("files %v", got)
	}
}

func TestSnapshotRefused(t *testing.T) {
	r, _ := newSnapshotRig(t, 10_000)
	for typ, want := range map[string]error{"job": ErrNoSnapshot, "old": ErrSnapshotOff} {
		if _, err := r.s.Index(context.Background(), r.app, typ); !errors.Is(err, want) {
			t.Fatalf("%s: %v", typ, err)
		}
	}
}

func TestSnapshotRebuildOnChange(t *testing.T) {
	r, _ := newSnapshotRig(t, 30_000)
	first := r.index(t)
	who := RecordActor{Viewer: &artifacts.AppViewer{}}
	if _, err := r.rec.Add(context.Background(), r.app.ArtifactID, "job", core.RecordWrite{Fields: map[string]json.RawMessage{"score": []byte("2")}}, who); err != nil {
		t.Fatal(err)
	}
	r.clock = r.clock.Add(time.Second)
	if got := r.index(t); got.Version != first.Version {
		t.Fatalf("a second build within the debounce: %+v", got)
	}
	r.clock = r.clock.Add(snapshotDebounce)
	second := r.index(t)
	if second.Rows != 30_001 || second.Version <= first.Version {
		t.Fatalf("index %+v", second)
	}
	// The title of a linked record is in the copy.
	r.clock = r.clock.Add(snapshotDebounce)
	if got := r.index(t); got.Version != second.Version {
		t.Fatalf("a build with no change: %+v", got)
	}
	r.exec(t, `UPDATE car SET name='Fit'`)
	if got := r.index(t); got.Version <= second.Version {
		t.Fatalf("no build after a change of the title: %+v", got)
	}
}

func TestSnapshotLargeInBackground(t *testing.T) {
	r, _ := newSnapshotRig(t, 30_000)
	r.s.syncRows = 1000
	r.s.Start(context.Background())
	defer r.s.Stop()
	if got := r.index(t); !got.Building || got.File != "" {
		t.Fatalf("first read %+v", got)
	}
	waittest.Until(t, "the first copy", func() bool { _, ok := r.s.read(r.app.ArtifactID, "job"); return ok })
	r.exec(t, `DELETE FROM job WHERE id='j000001'`)
	old := r.index(t)
	if !old.Building || old.Rows != 30_000 {
		t.Fatalf("before the time of the next build %+v", old)
	}
	r.clock = r.clock.Add(defaultSnapshotEvery)
	if got := r.index(t); !got.Building || got.Version != old.Version {
		t.Fatalf("the old copy %+v", got)
	}
	waittest.Until(t, "the next copy", func() bool { got, _ := r.s.read(r.app.ArtifactID, "job"); return got.Rows == 29_999 })
}

func TestServeSnapshotRange(t *testing.T) {
	r, svc := newSnapshotRig(t, 30_000)
	l := NewListener(svc.apps, svc.art, ListenerOptions{Records: r.rec, Snapshots: r.s, Approvals: openApprovals{}})
	l.addr = config.DefaultAppsListen
	const base = "/apps/shop/_trebi/snapshots/"
	w := recordsCall(l, http.MethodGet, base+"job.json", "", nil)
	var idx SnapshotIndex
	if err := json.Unmarshal(w.Body.Bytes(), &idx); w.Code != http.StatusOK || err != nil {
		t.Fatalf("%d %s", w.Code, w.Body.String())
	}
	w = recordsCall(l, http.MethodGet, base+idx.File, "", http.Header{"Range": {"bytes=-8"}})
	if w.Code != http.StatusPartialContent || !strings.HasSuffix(w.Body.String(), "PAR1") ||
		w.Header().Get("Content-Type") != "application/vnd.apache.parquet" || !strings.Contains(w.Header().Get("Cache-Control"), "immutable") {
		t.Fatalf("%d %v %q", w.Code, w.Header(), w.Body.String())
	}
	// The service writes the copy of its own table.
	own := filepath.Join(home.AppDataDir(r.app.ArtifactID), "snapshots", "sales.json")
	if err := os.WriteFile(own, []byte(`{"v":1}`), 0o600); err != nil {
		t.Fatal(err)
	}
	for path, want := range map[string]int{"sales.json": http.StatusOK, "old.json": http.StatusNotFound, "old/1.parquet": http.StatusNotFound,
		"job/x.parquet": http.StatusNotFound, "job": http.StatusNotFound} {
		if w := recordsCall(l, http.MethodGet, base+path, "", nil); w.Code != want {
			t.Fatalf("%s: %d %s", path, w.Code, w.Body.String())
		}
	}
}

func TestSnapshotOfRemovedType(t *testing.T) {
	r, svc := newSnapshotRig(t, 30_000)
	idx := r.index(t)
	nextVersion(t, svc, r.app.ArtifactID, map[string]string{
		"trebi.json": strings.Replace(snapshotManifest, `"job":{`, `"job":{"remove":true},"spare":{`, 1), "index.html": "<!doctype html><title>Shop</title>"}, userOrigin)
	dir := filepath.Join(home.AppDataDir(r.app.ArtifactID), "snapshots")
	for _, p := range []string{"job.json", idx.File} {
		if _, err := os.Stat(filepath.Join(dir, p)); !errors.Is(err, os.ErrNotExist) {
			t.Fatalf("%s stays: %v", p, err)
		}
	}
	// A file that stays is not served.
	if err := os.WriteFile(filepath.Join(dir, "job.json"), []byte(`{}`), 0o600); err != nil {
		t.Fatal(err)
	}
	l := NewListener(svc.apps, svc.art, ListenerOptions{Records: r.rec, Snapshots: r.s, Approvals: openApprovals{}})
	l.addr = config.DefaultAppsListen
	if w := recordsCall(l, http.MethodGet, "/apps/shop/_trebi/snapshots/job.json", "", nil); w.Code != http.StatusNotFound {
		t.Fatalf("%d %s", w.Code, w.Body.String())
	}
}

func TestSnapshotEachPersonOff(t *testing.T) {
	r, svc := newSnapshotRig(t, 30_000)
	r.index(t)
	nextVersion(t, svc, r.app.ArtifactID, map[string]string{"trebi.json": strings.Replace(snapshotManifest, `"job":{`, `"job":{"scope":"each_person",`, 1),
		"index.html": "<!doctype html><title>Shop</title>"}, userOrigin)
	a, err := svc.apps.Get(context.Background(), r.app.ArtifactID)
	if err != nil {
		t.Fatal(err)
	}
	r.app = a
	if _, err := r.s.Index(context.Background(), a, "job"); !errors.Is(err, ErrSnapshotOff) {
		t.Fatal(err)
	}
	if got := r.files(t); len(got) != 0 {
		t.Fatalf("copies stay: %v", got)
	}
}

// newSnapshotRig saves the app shop with rows records of the type job.
func newSnapshotRig(t *testing.T, rows int) (*snapshotRig, *appServices) {
	t.Helper()
	ctx := context.Background()
	svc := newAppServices(t, false, Options{})
	rec := svc.withRecords(t)
	v, err := saveAs(svc, "ws1", "shop", map[string]string{"trebi.json": snapshotManifest, "index.html": "<!doctype html><title>Shop</title>"}, userOrigin)
	if err != nil {
		t.Fatal(err)
	}
	a, err := svc.apps.Get(ctx, v.ArtifactID)
	if err != nil {
		t.Fatal(err)
	}
	r := &snapshotRig{s: NewSnapshots(svc.apps, NewChangeFeed(svc.apps, rec.pool)), rec: rec, app: a, clock: time.Now()}
	r.s.now = func() time.Time { return r.clock }
	r.exec(t, `INSERT INTO car (id, revision, created_at, updated_at, name) VALUES ('c1', 1, '2026-01-01T00:00:00.000Z', '2026-01-01T00:00:00.000Z', 'Civic')`)
	r.exec(t, `WITH RECURSIVE n(i) AS (SELECT 1 UNION ALL SELECT i+1 FROM n WHERE i < ?)
		INSERT INTO job (id, revision, created_at, updated_at, car, day, cost, "count", score, done, took)
		SELECT printf('j%06d', i), 1, '2026-01-01T00:00:00.000Z', '2026-01-01T00:00:00.000Z', 'c1', date('2026-01-01', '+'||(i/1000)||' day'), 1250, i, 1.5, 1, 60 FROM n`, rows)
	return r, svc
}
