package apps

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"io/fs"
	"log/slog"
	"net/http"
	"os"
	"path"
	"path/filepath"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/trebi-ai/trebi/internal/apps/records"
	"github.com/trebi-ai/trebi/internal/artifacts"
	"github.com/trebi-ai/trebi/internal/home"
)

// Snapshots writes the fast copies of large record types: one sorted Parquet file for each type, in the data folder of the app.
type Snapshots struct {
	apps *Service
	feed *ChangeFeed
	now  func() time.Time
	log  *slog.Logger
	// syncRows is the largest type that a read builds at once.
	syncRows int64
	wg       sync.WaitGroup

	mu     sync.Mutex // guards ctx, states, and the last, running, and err of each state
	ctx    context.Context
	cancel context.CancelFunc
	states map[string]*snapshotState
}

// snapshotState is the builds of one type of one app.
type snapshotState struct {
	build   sync.Mutex // one build at a time
	last    time.Time  // the start of the last build
	running bool       // a build in the background
	err     error      // of the last build
}

// SnapshotIndex says which file holds the copy of a type, and how old it is.
type SnapshotIndex struct {
	V         int              `json:"v"`
	Name      string           `json:"name"`
	Version   int              `json:"version"`
	AsOf      time.Time        `json:"as_of"`
	Rows      int64            `json:"rows"`
	Schema    artifacts.Schema `json:"schema"`
	Sort      string           `json:"sort"`
	File      string           `json:"file"`
	Bytes     int64            `json:"bytes"`
	ChangeSeq int64            `json:"change_seq"`
	Building  bool             `json:"building"`
}

// snapshotSource is what a build of a type reads.
type snapshotSource struct {
	app    App
	db     *sql.DB
	head   int64 // of the change feed, from before the read of the rows
	every  time.Duration
	sort   string
	table  string
	types  []string // a change of one of these makes the copy old
	schema artifacts.Schema
	exprs  []string
	fields []records.Field // gives the text of each column
}

const (
	snapshotsFolder = "snapshots"
	snapshotsRoute  = trebiFolder + snapshotsFolder + "/"

	snapshotMinRows      = 25_000
	snapshotSyncRows     = 100_000
	snapshotDebounce     = 5 * time.Second
	defaultSnapshotEvery = 15 * time.Minute
	snapshotsKept        = 2
)

// Errors of a fast copy.
var (
	ErrNoSnapshot       = errors.New("this type has no fast copy")
	ErrSnapshotOff      = errors.New("the fast copy of this type is off")
	ErrSnapshotTooLarge = errors.New("this type is too large for a fast copy")
)

var snapshotFileRE = regexp.MustCompile(`^[0-9]+\.parquet$`)

// NewSnapshots makes the fast copies. feed reads the records.
func NewSnapshots(apps *Service, feed *ChangeFeed) *Snapshots {
	s := &Snapshots{apps: apps, feed: feed, now: time.Now, syncRows: snapshotSyncRows, states: map[string]*snapshotState{},
		log: slog.Default().With("source", "apps")}
	apps.records.snapshots = s // a migration deletes the copies of the types that go
	return s
}

// Start lets the builds in the background run, until ctx ends or Stop runs.
func (s *Snapshots) Start(ctx context.Context) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.ctx, s.cancel = context.WithCancel(ctx)
}

// Stop ends the builds in the background, and waits for them.
func (s *Snapshots) Stop() {
	s.mu.Lock()
	if s.cancel != nil {
		s.cancel()
	}
	s.mu.Unlock()
	s.wg.Wait()
}

// Index gives the copy of a type. An old copy of a small type is built again now. An old copy of a large type stays while a build runs in the background. Errors: ErrNoSnapshot, ErrSnapshotOff, those of Records.Target, that of the build.
func (s *Snapshots) Index(ctx context.Context, a App, recordType string) (SnapshotIndex, error) {
	src, err := s.source(ctx, a, recordType)
	if err != nil {
		return SnapshotIndex{}, err
	}
	var rows int64
	if err := src.db.QueryRowContext(ctx, `SELECT COUNT(*) FROM `+src.table).Scan(&rows); err != nil {
		return SnapshotIndex{}, err
	}
	if rows < snapshotMinRows {
		return SnapshotIndex{}, ErrNoSnapshot
	}
	idx, ok := s.read(a.ArtifactID, recordType)
	if fresh, err := src.fresh(ctx, idx, ok); err != nil || fresh {
		return idx, err
	}
	st := s.state(a.ArtifactID, recordType)
	if rows > s.syncRows {
		return s.later(src, recordType, st, idx, ok)
	}
	st.build.Lock()
	defer st.build.Unlock()
	// Another read can have built it.
	if src, err = s.source(ctx, a, recordType); err != nil {
		return SnapshotIndex{}, err
	}
	idx, ok = s.read(a.ArtifactID, recordType)
	if fresh, err := src.fresh(ctx, idx, ok); err != nil || fresh {
		return idx, err
	}
	s.mu.Lock()
	recent, failed := s.now().Sub(st.last) < snapshotDebounce, st.err
	s.mu.Unlock()
	switch {
	case recent && ok:
		return idx, nil
	case recent && failed != nil:
		return SnapshotIndex{}, failed
	}
	return s.build(ctx, src, recordType, st)
}

// Build writes a new copy of a type now. Errors: those of Index, ErrSnapshotTooLarge.
func (s *Snapshots) Build(ctx context.Context, a App, recordType string) (SnapshotIndex, error) {
	st := s.state(a.ArtifactID, recordType)
	st.build.Lock()
	defer st.build.Unlock()
	src, err := s.source(ctx, a, recordType)
	if err != nil {
		return SnapshotIndex{}, err
	}
	return s.build(ctx, src, recordType, st)
}

// later gives the old copy, and starts a build when one is due.
func (s *Snapshots) later(src snapshotSource, recordType string, st *snapshotState, idx SnapshotIndex, ok bool) (SnapshotIndex, error) {
	if !ok {
		idx = SnapshotIndex{V: artifacts.IndexVersion, Name: recordType}
	}
	idx.Building = true
	s.mu.Lock()
	defer s.mu.Unlock()
	last := st.last
	if idx.AsOf.After(last) {
		last = idx.AsOf
	}
	if !st.running && s.now().Sub(last) >= src.every && s.ctx != nil && s.ctx.Err() == nil {
		st.running, st.last = true, s.now()
		ctx := s.ctx
		s.wg.Add(1)
		go func() { // stop: the context of Start
			defer s.wg.Done()
			if _, err := s.Build(ctx, src.app, recordType); err != nil && ctx.Err() == nil {
				s.log.WarnContext(ctx, "app snapshot", "artifact_id", src.app.ArtifactID, "type", recordType, "err", err)
			}
			s.mu.Lock()
			defer s.mu.Unlock()
			st.running = false
		}()
	}
	if !ok && !st.running && st.err != nil {
		return SnapshotIndex{}, st.err
	}
	return idx, nil
}

func (s *Snapshots) state(artifactID, recordType string) *snapshotState {
	s.mu.Lock()
	defer s.mu.Unlock()
	key := artifactID + "/" + recordType
	if s.states[key] == nil {
		s.states[key] = &snapshotState{}
	}
	return s.states[key]
}

// prune deletes the copies of each type that the tables of a have, and its version does not copy. It waits for a build of the type.
func (s *Snapshots) prune(ctx context.Context, a App) {
	applied, _, err := s.apps.records.migrator.Applied(ctx, a.Manifest.recordsPath(a.ArtifactID))
	for _, t := range applied.Types() {
		if rt, ok := a.Manifest.Records.Type(t.Name); ok && rt.Scope != records.ScopeEachPerson {
			continue
		}
		st := s.state(a.ArtifactID, t.Name)
		st.build.Lock()
		err = errors.Join(err, removeSnapshot(a.ArtifactID, t.Name))
		st.build.Unlock()
	}
	if err != nil {
		s.log.WarnContext(ctx, "app snapshot prune", "artifact_id", a.ArtifactID, "err", err)
	}
}

func removeSnapshot(artifactID, recordType string) error {
	root, err := os.OpenRoot(home.AppDataDir(artifactID))
	if err != nil {
		return err
	}
	defer root.Close()
	dir := path.Join(snapshotsFolder, recordType)
	return errors.Join(root.RemoveAll(dir+".json"), root.RemoveAll(dir))
}

// source maps the fields of a type to the columns of its copy.
func (s *Snapshots) source(ctx context.Context, a App, recordType string) (snapshotSource, error) { //nolint:gocyclo // one case for each kind of column
	var spec records.SnapshotSpec
	saved, ok := a.Manifest.Records.Type(recordType)
	if ok && saved.Snapshot != nil {
		spec = *saved.Snapshot
	}
	// A copy has no reader, so a type with one owner for each record has none.
	if spec.Off || saved.Scope == records.ScopeEachPerson {
		return snapshotSource{}, ErrSnapshotOff
	}
	target, err := s.apps.records.Target(ctx, a.ArtifactID)
	if err != nil {
		return snapshotSource{}, err
	}
	rt, ok := target.Spec.Type(recordType)
	if !ok {
		return snapshotSource{}, records.ErrNoType
	}
	if rt.Scope == records.ScopeEachPerson {
		return snapshotSource{}, ErrSnapshotOff
	}
	db, head, err := s.feed.open(ctx, a)
	if err != nil {
		return snapshotSource{}, err
	}
	if db == nil {
		return snapshotSource{}, ErrNoSnapshot
	}
	// The names passed the rule of the records block, so they need no escape.
	src := snapshotSource{app: a, db: db, head: head, every: defaultSnapshotEvery, table: `"` + rt.Name + `"`, types: []string{rt.Name}}
	if d, err := time.ParseDuration(spec.Every); err == nil {
		src.every = d
	}
	column := func(name string, typ artifacts.ColumnType, expr string, f records.Field) {
		src.schema = append(src.schema, artifacts.Column{Name: name, Type: typ})
		src.exprs = append(src.exprs, expr)
		src.fields = append(src.fields, f)
	}
	column("id", artifacts.TypeString, `t."id"`, records.Field{})
	for _, f := range rt.Fields {
		expr := `t."` + f.Name + `"`
		column(f.Name, snapshotType(f), expr, f)
		if src.sort == "" && (f.Type == records.FieldDate || f.Type == records.FieldDatetime) {
			src.sort = f.Name
		}
		if f.Type != records.FieldLink {
			continue
		}
		to, ok := target.Spec.Type(f.To)
		if _, taken := rt.Field(f.Name + "_title"); !ok || taken {
			continue
		}
		var title records.Field
		if tf, ok := to.Field(to.Title); ok && to.Scope != records.ScopeEachPerson {
			title = tf
			expr = `COALESCE((SELECT "` + tf.Name + `" FROM "` + to.Name + `" WHERE "id"=` + expr + `), ` + expr + `)`
		}
		src.types = append(src.types, to.Name)
		column(f.Name+"_title", artifacts.TypeString, expr, title)
	}
	column("created_at", artifacts.TypeTimestamp, `t."created_at"`, records.Field{})
	column("updated_at", artifacts.TypeTimestamp, `t."updated_at"`, records.Field{})
	if _, ok := rt.Field(spec.Sort); ok {
		src.sort = spec.Sort
	}
	if src.sort == "" {
		src.sort = "created_at"
	}
	return src, nil
}

func snapshotType(f records.Field) artifacts.ColumnType {
	switch f.Type {
	case records.FieldNumber:
		if f.Decimals != nil && *f.Decimals == 0 {
			return artifacts.TypeInt64
		}
		return artifacts.TypeFloat64
	case records.FieldMoney:
		return artifacts.ColumnType(fmt.Sprintf("decimal(18,%d)", f.Scale()))
	case records.FieldDate:
		return artifacts.TypeDate
	case records.FieldDatetime:
		return artifacts.TypeTimestamp
	case records.FieldYesNo:
		return artifacts.TypeBool
	case records.FieldDuration:
		return artifacts.TypeInt64
	}
	return artifacts.TypeString
}

// snapshotText is the text that the Parquet writer reads for a stored value.
func snapshotText(f records.Field, v any) string {
	switch x := v.(type) {
	case string:
		return x
	case []byte:
		return string(x)
	case float64:
		return strconv.FormatFloat(x, 'f', -1, 64)
	case int64:
		switch f.Type {
		case records.FieldYesNo:
			return strconv.FormatBool(x != 0)
		case records.FieldMoney:
			return string(f.Wire(x))
		}
		return strconv.FormatInt(x, 10)
	}
	return ""
}

// fresh reports whether idx still holds the records.
func (src snapshotSource) fresh(ctx context.Context, idx SnapshotIndex, ok bool) (bool, error) {
	if !ok || idx.Sort != src.sort || !slices.Equal(idx.Schema, src.schema) || idx.ChangeSeq > src.head {
		return false, nil
	}
	if idx.ChangeSeq == src.head {
		return true, nil
	}
	args := []any{idx.ChangeSeq}
	for _, t := range src.types {
		args = append(args, t)
	}
	// A prune can remove changes that the copy did not get.
	var old bool
	err := src.db.QueryRowContext(ctx, `SELECT EXISTS(SELECT 1 FROM _trebi_changes WHERE seq > ? AND type IN (?`+strings.Repeat(",?", len(src.types)-1)+`))
		OR COALESCE((SELECT MIN(seq) FROM _trebi_changes), ?) > ?`, append(args, src.head+1, idx.ChangeSeq+1)...).Scan(&old)
	return !old, err
}

// read gives the index of a type, when it and its file are there.
func (s *Snapshots) read(artifactID, recordType string) (SnapshotIndex, bool) {
	var idx SnapshotIndex
	root, err := os.OpenRoot(home.AppDataDir(artifactID))
	if err != nil {
		return idx, false
	}
	defer root.Close()
	raw, err := root.ReadFile(path.Join(snapshotsFolder, recordType+".json"))
	if err != nil || json.Unmarshal(raw, &idx) != nil || idx.Name != recordType {
		return SnapshotIndex{}, false
	}
	if _, err := root.Stat(path.Join(snapshotsFolder, idx.File)); err != nil {
		return SnapshotIndex{}, false
	}
	return idx, true
}

// build writes the copy of src. The caller holds st.build.
func (s *Snapshots) build(ctx context.Context, src snapshotSource, recordType string, st *snapshotState) (idx SnapshotIndex, err error) { //nolint:gocyclo,funlen // the read, then the publish of one file
	start := s.now()
	s.mu.Lock()
	st.last = start
	s.mu.Unlock()
	defer func() {
		s.mu.Lock()
		defer s.mu.Unlock()
		st.err = err
	}()
	rows, err := src.db.QueryContext(ctx, `SELECT `+strings.Join(src.exprs, ", ")+` FROM `+src.table+` t ORDER BY t."`+src.sort+`" NULLS LAST, t."id"`)
	if err != nil {
		return idx, err
	}
	defer rows.Close()
	vals, ptrs := make([]any, len(src.exprs)), make([]any, len(src.exprs))
	for i := range vals {
		ptrs[i] = &vals[i]
	}
	next := func() ([]string, bool, error) {
		if !rows.Next() {
			return nil, false, rows.Err()
		}
		if err := rows.Scan(ptrs...); err != nil {
			return nil, false, err
		}
		out := make([]string, len(vals))
		for i, v := range vals {
			out[i] = snapshotText(src.fields[i], v)
		}
		return out, true, nil
	}
	// The temp file is outside the data folder, where the service of the app cannot write.
	appDir := home.AppDir(src.app.ArtifactID)
	file, err := artifacts.WriteParquetSorted(ctx, appDir, src.schema, next, artifacts.WriteOpts{MaxFileBytes: artifacts.MaxDataFileBytes})
	if errors.Is(err, artifacts.ErrFileTooLarge) {
		return idx, ErrSnapshotTooLarge
	}
	if err != nil {
		return idx, fmt.Errorf("snapshot of %s: %w", recordType, err)
	}
	defer func() { _ = os.Remove(file.TmpPath) }() // gone after the rename

	// The root keeps a link that the service made from leading out.
	root, err := os.OpenRoot(appDir)
	if err != nil {
		return idx, err
	}
	defer root.Close()
	data := filepath.Base(home.AppDataDir(src.app.ArtifactID))
	dir := path.Join(data, snapshotsFolder, recordType)
	if err := root.MkdirAll(dir, 0o700); err != nil {
		return idx, err
	}
	// A browser keeps a file by its name, so a version never comes back, also after the folder was removed.
	prev, _ := s.read(src.app.ArtifactID, recordType)
	version := max(prev.Version+1, int(start.Unix()))
	name := strconv.Itoa(version) + ".parquet"
	if err := root.Rename(filepath.Base(file.TmpPath), path.Join(dir, name)); err != nil {
		return idx, err
	}
	idx = SnapshotIndex{V: artifacts.IndexVersion, Name: recordType, Version: version, AsOf: start.UTC(), Rows: file.Rows, Schema: src.schema,
		Sort: src.sort, File: path.Join(recordType, name), Bytes: file.Bytes, ChangeSeq: src.head}
	raw, err := json.Marshal(idx)
	if err != nil {
		return idx, err
	}
	tmp := recordType + ".json.tmp"
	defer func() { _ = root.Remove(tmp) }() // gone after the rename
	if err := root.WriteFile(tmp, raw, 0o600); err != nil {
		return idx, err
	}
	if err := root.Rename(tmp, dir+".json"); err != nil {
		return idx, err
	}
	old, err := fs.Glob(root.FS(), path.Join(dir, "*.parquet"))
	if err != nil {
		return idx, err
	}
	old = slices.DeleteFunc(old, func(p string) bool { return !snapshotFileRE.MatchString(path.Base(p)) })
	// Shorter numbers are older.
	slices.SortFunc(old, func(a, b string) int {
		if len(a) != len(b) {
			return len(a) - len(b)
		}
		return strings.Compare(a, b)
	})
	for _, p := range old[:max(len(old)-snapshotsKept, 0)] {
		if err := root.Remove(p); err != nil {
			return idx, err
		}
	}
	return idx, nil
}

// serveSnapshot serves the fast copies of a. Trebi writes those of the record types, and the service those of its own tables.
func (l *Listener) serveSnapshot(w http.ResponseWriter, r *http.Request, a App, rest string, v Viewer) { //nolint:gocyclo // the checks of one request
	if r.Method != http.MethodGet && r.Method != http.MethodHead {
		l.writeError(w, http.StatusMethodNotAllowed, "method_not_allowed", "use GET or HEAD")
		return
	}
	if !l.sameOrigin(r, v) {
		l.refuse(w, r, refuseOrigin, originRefused)
		return
	}
	if !l.named(w, v) {
		return
	}
	name, file, isFile := strings.Cut(strings.TrimPrefix(rest, snapshotsRoute), "/")
	isIndex := false
	if !isFile {
		name, isIndex = strings.CutSuffix(name, ".json")
	}
	if !isIndex && !snapshotFileRE.MatchString(file) {
		l.notFound(w)
		return
	}
	if a.Manifest.Records.Removed(name) {
		l.notFound(w)
		return
	}
	if rt, ok := a.Manifest.Records.Type(name); ok && l.opts.Records != nil {
		if isIndex {
			l.serveSnapshotIndex(w, r, a, name, v)
			return
		}
		if rt.Scope == records.ScopeEachPerson || rt.Snapshot != nil && rt.Snapshot.Off {
			l.notFound(w)
			return
		}
		if _, err := l.opts.Records.Target(r.Context(), a.ArtifactID); err != nil {
			l.writeRecordsError(w, err)
			return
		}
	}
	l.serveData(w, r, a, strings.TrimPrefix(rest, trebiFolder))
}

func (l *Listener) serveSnapshotIndex(w http.ResponseWriter, r *http.Request, a App, recordType string, v Viewer) {
	w.Header().Set("Cache-Control", "no-store")
	pv := v.page()
	_, _, err := l.opts.Records.open(r.Context(), a.ArtifactID, recordType, RecordActor{Viewer: &pv}, false)
	var idx SnapshotIndex
	if err == nil {
		idx, err = l.opts.Snapshots.Index(r.Context(), a, recordType)
	}
	switch {
	case errors.Is(err, ErrNoSnapshot), errors.Is(err, ErrSnapshotOff), errors.Is(err, ErrSnapshotTooLarge):
		l.writeError(w, http.StatusNotFound, "not_found", err.Error())
	case err != nil:
		l.writeRecordsError(w, err)
	default:
		w.Header().Set("Content-Type", "application/json")
		_ = json.NewEncoder(w).Encode(idx) // the client went away
	}
}
