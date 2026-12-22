package apps

import (
	"bytes"
	"cmp"
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"io/fs"
	"log/slog"
	"maps"
	"os"
	"path"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"syscall"
	"time"

	"github.com/oklog/ulid/v2"

	"github.com/trebi-ai/trebi/internal/apps/records"
	"github.com/trebi-ai/trebi/internal/artifacts"
	"github.com/trebi-ai/trebi/internal/home"
)

// PointReason says why Trebi made a restore point.
type PointReason string

// The reasons of a restore point.
const (
	PointMigration PointReason = "migration" // before a change of the tables
	PointVersion   PointReason = "version"   // before the start of a version with other migration files
	PointRestore   PointReason = "restore"   // before a restore of a version or of the data
	PointPerson    PointReason = "person"
)

// Point is a restore point: a copy of the database of an app, beside its data folder. Version is the app version at the time of the copy.
type Point struct {
	ID      string      `json:"id"`
	Reason  PointReason `json:"reason"`
	Version int         `json:"version"`
	Bytes   int64       `json:"bytes"`
	At      time.Time   `json:"at"`
}

// appDB is the database of an app. Replace closes the daemon connections while swap replaces its file. *records.Pool implements it.
type appDB interface {
	Open(ctx context.Context, path string) (*sql.DB, error)
	Replace(path string, swap func() error) error
}

// holder stops the service of one app until release. *Supervisor implements it.
type holder interface {
	HoldApp(ctx context.Context, artifactID string) (release func(), err error)
}

// Points makes, lists, and puts back the restore points of the apps.
type Points struct {
	apps *Service
	dbs  appDB
	sup  holder
	now  func() time.Time
	log  *slog.Logger

	mu        sync.Mutex // one copy and prune at a time
	restoring sync.Mutex // one restore at a time
}

// The points that stay: the newest keepNewest and each of the last keepFor, at most keepMost.
const (
	keepNewest = 5
	keepMost   = 20
	keepFor    = 7 * 24 * time.Hour
)

// ErrPointsFull is a disk with too little space for a restore point.
var ErrPointsFull = errors.New("this machine has too little free space to keep a copy of the data")

// NewPoints makes the restore points of the apps. Service.WithPoints wires it.
func NewPoints(apps *Service, dbs appDB, sup holder) *Points {
	return &Points{apps: apps, dbs: dbs, sup: sup, now: time.Now, log: slog.Default().With("source", "apps")}
}

// Take copies the database of a. An app with no database gives a zero Point and no error. Errors: ErrPointsFull, the SQLite error.
func (p *Points) Take(ctx context.Context, a App, reason PointReason) (Point, error) {
	src := a.Manifest.recordsPath(a.ArtifactID)
	fi, err := os.Stat(src)
	if errors.Is(err, fs.ErrNotExist) || (err == nil && fi.IsDir()) {
		return Point{}, nil
	}
	if err != nil {
		return Point{}, err
	}
	p.mu.Lock()
	defer p.mu.Unlock()
	dir := home.AppPointsDir(a.ArtifactID)
	if err := os.MkdirAll(dir, 0o700); err != nil {
		return Point{}, err
	}
	size := fi.Size()
	if wal, err := os.Stat(src + "-wal"); err == nil {
		size += wal.Size()
	}
	var disk syscall.Statfs_t
	if err := syscall.Statfs(dir, &disk); err != nil {
		return Point{}, err
	}
	if int64(disk.Bavail)*int64(disk.Bsize) < 2*size { //nolint:unconvert,gosec // the types differ between darwin and linux
		return Point{}, ErrPointsFull
	}
	pt := Point{ID: strings.ToLower(ulid.Make().String()), Reason: reason, Version: a.Version, At: p.now().UTC()}
	file := filepath.Join(dir, pt.ID+".db")
	if err := records.Copy(ctx, src, file); err != nil {
		_ = os.Remove(file) // half a copy
		return Point{}, fmt.Errorf("copy the data: %w", err)
	}
	copied, err := os.Stat(file)
	if err != nil {
		return Point{}, err
	}
	pt.Bytes = copied.Size()
	raw, err := json.Marshal(pt)
	if err == nil {
		err = os.WriteFile(filepath.Join(dir, pt.ID+".json"), raw, 0o600)
	}
	if err != nil {
		_ = os.Remove(file)
		return Point{}, err
	}
	p.prune(ctx, a)
	return pt, nil
}

// List gives the points of a, newest first.
func (p *Points) List(_ context.Context, a App) ([]Point, error) {
	dir := home.AppPointsDir(a.ArtifactID)
	entries, err := os.ReadDir(dir)
	if err != nil && !errors.Is(err, fs.ErrNotExist) {
		return nil, err
	}
	out := []Point{}
	for _, e := range entries {
		if !strings.HasSuffix(e.Name(), ".json") {
			continue
		}
		raw, err := os.ReadFile(filepath.Join(dir, e.Name()))
		if err != nil {
			return nil, err
		}
		var pt Point
		if err := json.Unmarshal(raw, &pt); err != nil {
			return nil, fmt.Errorf("restore point %s: %w", e.Name(), err)
		}
		out = append(out, pt)
	}
	slices.SortFunc(out, func(a, b Point) int { return cmp.Or(b.At.Compare(a.At), strings.Compare(b.ID, a.ID)) })
	return out, nil
}

// Restore puts the data of the point id back, and gives the point of the data from before, so that a person can go back. by is who asks. Errors: artifacts.ErrNotFound, ErrPointsFull, the file error.
func (p *Points) Restore(ctx context.Context, a App, id, by string) (Point, error) {
	p.restoring.Lock()
	defer p.restoring.Unlock()
	list, err := p.List(ctx, a)
	if err != nil {
		return Point{}, err
	}
	i := slices.IndexFunc(list, func(pt Point) bool { return pt.ID == id })
	if i < 0 {
		return Point{}, artifacts.ErrNotFound
	}
	release, err := p.sup.HoldApp(ctx, a.ArtifactID)
	if err != nil {
		return Point{}, err
	}
	defer release()
	db := a.Manifest.recordsPath(a.ArtifactID)
	tmp := db + ".restore-tmp"
	if err := os.MkdirAll(filepath.Dir(db), 0o700); err != nil {
		return Point{}, err
	}
	// The service writes this folder: a link at the name must not stay.
	if err := os.Remove(tmp); err != nil && !errors.Is(err, fs.ErrNotExist) {
		return Point{}, err
	}
	defer func() { _ = os.Remove(tmp) }() // gone after the rename
	// First: the prune of the next point can remove this one.
	if err := records.Copy(ctx, filepath.Join(home.AppPointsDir(a.ArtifactID), id+".db"), tmp); err != nil {
		return Point{}, err
	}
	var before Point
	err = p.dbs.Replace(db, func() error {
		var err error
		if before, err = p.Take(ctx, a, PointRestore); err != nil {
			return err
		}
		for _, suffix := range []string{"-wal", "-shm", "-journal"} {
			if err := os.Remove(db + suffix); err != nil && !errors.Is(err, fs.ErrNotExist) {
				return err
			}
		}
		return os.Rename(tmp, db)
	})
	if err != nil {
		return Point{}, err
	}
	ctx = context.WithoutCancel(ctx) // the data is back
	if p.apps.records != nil {
		_ = p.apps.records.Migrate(ctx, a) // the old data can have older tables; Migrate logs a failure
	}
	if err := p.apps.RecordActivity(ctx, a.ArtifactID, Activity{Kind: ActivityDataRestored, Actor: by,
		Text: "Put back the data from " + list[i].At.Format("2006-01-02 15:04") + " UTC"}, map[string]any{"point": id}); err != nil {
		p.log.WarnContext(ctx, "app data activity", "artifact_id", a.ArtifactID, "err", err)
	}
	return before, nil
}

// beforeVersion takes a point before the first start of the version in next, when its migration files are not those of the installed version.
func (p *Points) beforeVersion(ctx context.Context, artifactID, next string) {
	a, err := p.apps.Get(ctx, artifactID)
	if err == nil && a.InstalledVersion > 0 {
		old := migrationFiles(home.AppVersionDir(artifactID, a.InstalledVersion))
		// A version with a failed install did not start, so its files prove nothing.
		if a.InstallError == "" && maps.EqualFunc(old, migrationFiles(next), bytes.Equal) {
			return
		}
		_, err = p.Take(ctx, a, PointVersion)
	}
	if err != nil {
		p.log.WarnContext(ctx, "app restore point", "artifact_id", artifactID, "err", err)
	}
}

// migrationFiles reads the migration files of the bundle in dir. A file that does not read counts as absent.
func migrationFiles(dir string) map[string][]byte {
	fsys := os.DirFS(dir)
	found, _ := fs.Glob(fsys, migrationsDir+"/*.sql") // the pattern is valid
	out := map[string][]byte{}
	for _, f := range found {
		if data, err := fs.ReadFile(fsys, f); err == nil && migrationName.MatchString(path.Base(f)) {
			out[f] = data
		}
	}
	return out
}

// prune removes the points that do not stay. p.mu must be held.
func (p *Points) prune(ctx context.Context, a App) {
	list, err := p.List(ctx, a)
	if err != nil {
		p.log.WarnContext(ctx, "app restore points", "artifact_id", a.ArtifactID, "err", err)
		return
	}
	for i, pt := range list {
		if i < keepMost && (i < keepNewest || p.now().Sub(pt.At) <= keepFor) {
			continue
		}
		base := filepath.Join(home.AppPointsDir(a.ArtifactID), pt.ID)
		if err := errors.Join(os.Remove(base+".db"), os.Remove(base+".json")); err != nil {
			p.log.WarnContext(ctx, "app restore point remove", "artifact_id", a.ArtifactID, "err", err)
		}
	}
}
