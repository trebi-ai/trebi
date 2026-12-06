package artifacts

import (
	"bytes"
	"cmp"
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"maps"
	"os"
	"slices"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/trebi-ai/trebi/internal/connectors"
	"github.com/trebi-ai/trebi/internal/email"
	"github.com/trebi-ai/trebi/internal/store"
)

// Limits of a dataset.
const (
	// MaxDataFileBytes is the size of one data file at most.
	MaxDataFileBytes = 128 << 20
	// IndexVersion is the value of DatasetIndex.V.
	IndexVersion = 1
	// HeadRows and HeadBytes limit DatasetIndex.Head.
	HeadRows  = 200
	HeadBytes = 64 << 10
	// MaxSourceBytes is the largest output that a dataset source returns.
	MaxSourceBytes = 512 << 20

	// IndexPath is the name of the index file of a dataset.
	IndexPath = "_dataset.json"

	// Reasons of a data version.
	ReasonRefresh  = "refresh"
	ReasonSchedule = "schedule"
	ReasonSend     = "send"
	ReasonWrite    = "write"
	ReasonCompact  = "compact"

	defaultRowsLimit = 100
	maxRowsLimit     = 1000
	maxSourceTime    = 10 * time.Minute
	mismatchPercent  = 10 // a column fails above this share of bad values

	userRefreshGap  = 10 * time.Second
	agentRefreshGap = 60 * time.Second
)

// Operations runs and lists connection operations, and names a connection.
type Operations interface {
	Call(ctx context.Context, c connectors.CallOpts) (connectors.CallResult, error)
	List(ctx context.Context, ws, ref string) ([]connectors.OperationView, error)
	Title(ref string) string
}

// refreshLimiter keeps the time of the last refresh of each dataset.
type refreshLimiter struct {
	mu   sync.Mutex
	last map[string]time.Time
}

func (l *refreshLimiter) allow(key string, gap time.Duration, now time.Time) error {
	l.mu.Lock()
	defer l.mu.Unlock()
	if l.last == nil {
		l.last = map[string]time.Time{}
	}
	if t, ok := l.last[key]; ok && now.Sub(t) < gap {
		return &RateLimitError{RetryAfter: gap - now.Sub(t)}
	}
	l.last[key] = now
	return nil
}

// bindInput returns a copy of input with each {param.x} replaced.
func bindInput(v any, values map[string]string) any {
	switch t := v.(type) {
	case string:
		if m := paramRefRE.FindStringSubmatch(t); m != nil {
			return values[m[1]]
		}
		return t
	case map[string]any:
		out := make(map[string]any, len(t))
		for k, x := range t {
			out[k] = bindInput(x, values)
		}
		return out
	case []any:
		out := make([]any, len(t))
		for i, x := range t {
			out[i] = bindInput(x, values)
		}
		return out
	}
	return v
}

// Dataset is one dataset of an artifact.
type Dataset struct {
	Name     string     `json:"name"`
	Version  int        `json:"version"`
	Rows     int64      `json:"rows"`
	Bytes    int64      `json:"bytes"`
	Files    int        `json:"files"`
	AsOf     *time.Time `json:"as_of"`
	Error    string     `json:"error,omitempty"`
	Source   string     `json:"source,omitempty"`
	Refresh  string     `json:"refresh,omitempty"`
	Writable bool       `json:"writable"`
}

// DatasetVersion is one version of a dataset.
type DatasetVersion struct {
	ArtifactID string            `json:"artifact_id"`
	Name       string            `json:"name"`
	Version    int               `json:"version"`
	Reason     string            `json:"reason"`
	Actor      string            `json:"actor,omitempty"`
	Inputs     map[string]string `json:"inputs,omitempty"`
	Rows       int64             `json:"rows"`
	Bytes      int64             `json:"bytes"`
	Warnings   []string          `json:"warnings,omitempty"`
	Error      string            `json:"error,omitempty"`
	TookMS     int64             `json:"took_ms"`
	CreatedAt  time.Time         `json:"created_at"`
}

// DatasetIndex is the file _dataset.json of one data version. A reader that
// holds an index reads the files that it lists, because a file never changes.
type DatasetIndex struct {
	V         int         `json:"v"`
	Version   int         `json:"version"`
	AsOf      time.Time   `json:"as_of"`
	Rows      int64       `json:"rows"`
	Schema    Schema      `json:"schema"`
	Partition []string    `json:"partition,omitempty"`
	Sort      []string    `json:"sort,omitempty"`
	Files     []IndexFile `json:"files"`
	Head      [][]any     `json:"head"`
}

// IndexFile is one data file of an index. Path is relative to the dataset.
type IndexFile struct {
	Path   string         `json:"path"`
	SHA256 string         `json:"sha256"`
	Rows   int64          `json:"rows"`
	Bytes  int64          `json:"bytes"`
	Min    map[string]any `json:"min,omitempty"`
	Max    map[string]any `json:"max,omitempty"`
}

// SetHead keeps the first rows, in schema order. It stops at HeadRows rows or
// when the JSON of the head would pass HeadBytes.
func (i *DatasetIndex) SetHead(rows [][]any) error {
	head := make([][]any, 0, min(len(rows), HeadRows))
	size := 2 // the brackets
	for _, r := range rows[:min(len(rows), HeadRows)] {
		raw, err := json.Marshal(r)
		if err != nil {
			return err
		}
		if size+len(raw)+1 > HeadBytes {
			break
		}
		size += len(raw) + 1
		head = append(head, r)
	}
	i.Head = head
	return nil
}

// RefreshOpts is one refresh of the datasets of an artifact. An empty Dataset
// means all datasets that have a source. Agent marks a refresh that an agent
// asked for.
type RefreshOpts struct {
	ID, Dataset string
	Inputs      map[string]string
	Reason      string
	Actor       string
	Agent       bool
}

// AppendOpts is one write of rows to a dataset. Rows are text, in the order
// of Columns.
type AppendOpts struct {
	ID, Dataset   string
	Columns       []string
	Rows          [][]string
	Actor, Viewer string
}

// RowsOpts selects rows of one data version. Version 0 is the newest. Limit
// is at most 1000; 0 means 100.
type RowsOpts struct {
	Version, Offset, Limit int
	Columns                []string
}

// RowsPage is a page of rows. Total is the row count of the version.
type RowsPage struct {
	Schema  Schema  `json:"schema"`
	Rows    [][]any `json:"rows"`
	Total   int64   `json:"total"`
	Version int     `json:"version"`
}

// datasetLocks gives one mutex to each dataset.
type datasetLocks struct {
	mu sync.Mutex
	m  map[string]*sync.Mutex
}

// lock waits for the dataset key and returns the unlock function.
func (l *datasetLocks) lock(key string) func() {
	l.mu.Lock()
	if l.m == nil {
		l.m = map[string]*sync.Mutex{}
	}
	m, ok := l.m[key]
	if !ok {
		m = &sync.Mutex{}
		l.m[key] = m
	}
	l.mu.Unlock()
	m.Lock()
	return m.Unlock
}

// scheduleDatasets writes the refresh rows of the datasets of a. It runs after
// each save of the newest version.
func (s *Service) scheduleDatasets(ctx context.Context, a *Artifact, specs map[string]string) {
	if s.sched == nil {
		return
	}
	if err := s.sched.SetDatasets(ctx, a.Workspace, a.ID, specs); err != nil {
		s.log.ErrorContext(ctx, "artifacts.dataset_schedule_lost", "artifact_id", a.ID, "err", err)
	}
}

// manifestOf returns the manifest of the newest version of a. A version with
// no manifest gives an empty one.
func (s *Service) manifestOf(ctx context.Context, a Artifact) (*Manifest, error) {
	v, err := s.Version(ctx, a.ID, a.LatestVersion)
	if err != nil {
		return nil, err
	}
	if v.Manifest == nil {
		return &Manifest{}, nil
	}
	return v.Manifest, nil
}

// specs returns the dataset entries of the newest version of a.
func (s *Service) specs(ctx context.Context, a Artifact) (map[string]DatasetSpec, error) {
	m, err := s.manifestOf(ctx, a)
	if err != nil {
		return nil, err
	}
	specs, _ := m.datasets() // the save checked the manifest
	return specs, nil
}

// Refresh runs the sources of the datasets with no LLM and writes a new data
// version for each. A failed source keeps the old data and records its error:
// the version of that item has Error set. It never changes artifact_versions.
func (s *Service) Refresh(ctx context.Context, o RefreshOpts) ([]DatasetVersion, error) {
	if s.ops == nil {
		return nil, errors.New("datasets are not wired")
	}
	a, err := s.Get(ctx, o.ID)
	if err != nil {
		return nil, err
	}
	m, err := s.manifestOf(ctx, a)
	if err != nil {
		return nil, err
	}
	specs, _ := m.datasets() // the save checked the manifest
	params, _ := m.params()
	given, values, err := paramInputs(params, o.Inputs)
	if err != nil {
		return nil, err
	}
	o.Inputs = given
	names, err := s.refreshNames(ctx, a, specs, o)
	if err != nil {
		return nil, err
	}
	out := make([]DatasetVersion, 0, len(names))
	for _, name := range names {
		out = append(out, s.refreshOne(ctx, a, name, specs[name], values, o))
	}
	return out, nil
}

// refreshNames picks the datasets to refresh and checks the access and the
// rate limit of each before any source runs.
func (s *Service) refreshNames(ctx context.Context, a Artifact, specs map[string]DatasetSpec, o RefreshOpts) ([]string, error) {
	var names []string
	for _, name := range slices.Sorted(maps.Keys(specs)) {
		if o.Dataset == "" && specs[name].Source != nil || o.Dataset == name {
			names = append(names, name)
		}
	}
	switch {
	case o.Dataset != "" && len(names) == 0:
		return nil, &NotDeclaredError{Capability: "datasets", Name: o.Dataset}
	case o.Dataset != "" && specs[o.Dataset].Source == nil:
		return nil, invalid("dataset", "%s has no source to refresh", o.Dataset)
	case len(names) == 0:
		return nil, invalid("artifact", "%s has no dataset with a source", a.Name)
	}
	for _, name := range names {
		src := specs[name].Source
		if _, err := s.allowed(ctx, a.ID, OpRef{Connection: src.Connection, Operation: src.Operation}); err != nil {
			return nil, err
		}
	}
	if err := s.refreshGap(a.ID, names, o); err != nil {
		return nil, err
	}
	return names, nil
}

// refreshGap applies the minimum gap between two refreshes of a dataset.
func (s *Service) refreshGap(id string, names []string, o RefreshOpts) error {
	for _, name := range names {
		var err error
		switch {
		case o.Reason == ReasonSchedule || o.Reason == ReasonSend:
		case o.Agent:
			err = s.limit.allow(id+"#"+name, agentRefreshGap, s.now())
		default:
			err = s.limit.allow(id+"#"+name, userRefreshGap, s.now())
		}
		if err != nil {
			return err
		}
	}
	return nil
}

func (s *Service) refreshOne(ctx context.Context, a Artifact, name string, spec DatasetSpec, values map[string]string, o RefreshOpts) DatasetVersion {
	start := time.Now()
	reason := cmp.Or(o.Reason, ReasonRefresh)
	dv, err := func() (DatasetVersion, error) {
		cctx, cancel := context.WithTimeout(ctx, maxSourceTime)
		defer cancel()
		input, _ := bindInput(spec.Source.Input, values).(map[string]any)
		res, err := s.ops.Call(cctx, connectors.CallOpts{Workspace: a.Workspace, Connection: spec.Source.Connection,
			Operation: spec.Source.Operation, Input: input, Agent: o.Agent, RequireReadOnly: true, MaxOutput: MaxSourceBytes})
		if err != nil {
			return DatasetVersion{}, err
		}
		cols, rows, err := resultRows(res)
		if err != nil {
			return DatasetVersion{}, err
		}
		return s.writeDataset(ctx, dataWrite{a: a, name: name, spec: spec, columns: cols, rows: rows,
			reason: reason, actor: o.Actor, inputs: o.Inputs, started: start})
	}()
	if err != nil {
		return s.failDataset(ctx, a, name, reason, o, err, start)
	}
	return dv
}

// failDataset records the error of a refresh. The data stays.
func (s *Service) failDataset(ctx context.Context, a Artifact, name, reason string, o RefreshOpts, cause error, start time.Time) DatasetVersion {
	dv := DatasetVersion{ArtifactID: a.ID, Name: name, Reason: reason, Actor: o.Actor, Inputs: o.Inputs, Error: cause.Error(),
		TookMS: time.Since(start).Milliseconds(), CreatedAt: s.now()}
	// A dataset with no data yet has no row: the error text stays 0 and "".
	_ = s.st.DB().QueryRowContext(ctx, `SELECT version, rows, bytes FROM artifact_datasets WHERE artifact_id=? AND name=?`, a.ID, name).
		Scan(&dv.Version, &dv.Rows, &dv.Bytes) // sql.ErrNoRows leaves the zero values
	ev := s.dataEvent(s.event("artifact.data_changed", "data_changed", &a, a.LatestVersion), name, dv)
	_, err := s.st.AppendEntity(ctx, func(tx *sql.Tx) error {
		_, err := tx.ExecContext(ctx, `INSERT INTO artifact_datasets (artifact_id, name, error) VALUES (?,?,?)
  ON CONFLICT(artifact_id, name) DO UPDATE SET error=excluded.error`, a.ID, name, dv.Error)
		return err
	}, ev)
	if err != nil {
		s.log.ErrorContext(ctx, "artifacts.dataset_error_lost", "artifact_id", a.ID, "dataset", name, "err", err)
	}
	return dv
}

// dataEvent adds the attributes of a data change to ev.
func (s *Service) dataEvent(ev store.BusEvent, name string, dv DatasetVersion) store.BusEvent {
	attrs, _ := ev.Attrs.(map[string]any)
	attrs["dataset"], attrs["data_version"], attrs["reason"], attrs["rows"] = name, dv.Version, dv.Reason, dv.Rows
	if dv.Error != "" {
		attrs["error"] = dv.Error
	}
	return ev
}

// Append adds rows to a dataset with write: true. It writes one small file
// for each month that the rows touch. The new version lists the files of the
// old version and the new ones.
func (s *Service) Append(ctx context.Context, o AppendOpts) (DatasetVersion, error) {
	a, err := s.Get(ctx, o.ID)
	if err != nil {
		return DatasetVersion{}, err
	}
	specs, err := s.specs(ctx, a)
	if err != nil {
		return DatasetVersion{}, err
	}
	spec, ok := specs[o.Dataset]
	if !ok || !spec.Write {
		return DatasetVersion{}, &NotDeclaredError{Capability: "datasets", Name: o.Dataset + ".write"}
	}
	if len(o.Columns) == 0 || len(o.Rows) == 0 {
		return DatasetVersion{}, invalid("rows", "needs columns and at least one row")
	}
	return s.writeDataset(ctx, dataWrite{a: a, name: o.Dataset, spec: spec, columns: o.Columns, rows: o.Rows,
		reason: ReasonWrite, actor: o.Actor, appendTo: true, started: time.Now()})
}

// SaveRows adds the rows of an operation result to a dataset with
// write: true. It reads CSV, or JSON that is an array of flat objects.
func (s *Service) SaveRows(ctx context.Context, id, name string, res connectors.CallResult, reason, actor string) (DatasetVersion, error) {
	a, err := s.Get(ctx, id)
	if err != nil {
		return DatasetVersion{}, err
	}
	specs, err := s.specs(ctx, a)
	if err != nil {
		return DatasetVersion{}, err
	}
	spec, ok := specs[name]
	if !ok || !spec.Write {
		return DatasetVersion{}, &NotDeclaredError{Capability: "datasets", Name: name + ".write"}
	}
	cols, rows, err := resultRows(res)
	if err != nil {
		return DatasetVersion{}, err
	}
	if len(rows) == 0 {
		return DatasetVersion{}, invalid("rows", "the result has no rows")
	}
	return s.writeDataset(ctx, dataWrite{a: a, name: name, spec: spec, columns: cols, rows: rows,
		reason: cmp.Or(reason, ReasonWrite), actor: actor, appendTo: true, started: time.Now()})
}

// dataWrite is one write of rows as a new data version.
type dataWrite struct {
	a        Artifact
	name     string
	spec     DatasetSpec
	columns  []string
	rows     [][]string
	reason   string
	actor    string
	inputs   map[string]string
	appendTo bool
	started  time.Time
}

// writeDataset writes the files and the index and commits the new version.
// One writer at a time runs for each dataset.
func (s *Service) writeDataset(ctx context.Context, w dataWrite) (DatasetVersion, error) {
	defer s.dsLocks.lock(w.a.ID + "|" + w.name)()
	cur, headSHA, err := s.dataHead(ctx, w.a.ID, w.name)
	if err != nil {
		return DatasetVersion{}, err
	}
	var prev *DatasetIndex
	if w.appendTo && cur > 0 {
		idx, err := s.loadIndex(headSHA)
		if err != nil {
			return DatasetVersion{}, err
		}
		prev = &idx
	}
	schema, rows, warnings, err := w.resolve(prev)
	if err != nil {
		return DatasetVersion{}, err
	}
	opts := w.writeOpts(prev)
	files, err := s.writeFiles(ctx, schema, rows, opts)
	if err != nil {
		return DatasetVersion{}, err
	}
	idx := DatasetIndex{V: IndexVersion, Version: cur + 1, AsOf: s.now().Truncate(time.Second), Schema: schema, Files: []IndexFile{}}
	if prev != nil {
		idx.Files = append(idx.Files, prev.Files...)
	}
	idx.Files = append(idx.Files, files...)
	sortFiles(idx.Files, sortColumn(schema, opts))
	var bytesTotal int64
	for _, f := range idx.Files {
		idx.Rows += f.Rows
		bytesTotal += f.Bytes
	}
	idx.Sort, idx.Partition = layout(schema, opts, idx.Files)
	if err := s.indexHead(ctx, &idx); err != nil {
		return DatasetVersion{}, err
	}
	raw, err := json.Marshal(idx)
	if err != nil {
		return DatasetVersion{}, err
	}
	sha, _, err := s.blobs.Put(bytes.NewReader(raw))
	if err != nil {
		return DatasetVersion{}, err
	}
	dv := DatasetVersion{ArtifactID: w.a.ID, Name: w.name, Version: idx.Version, Reason: w.reason, Actor: w.actor, Inputs: w.inputs,
		Rows: idx.Rows, Bytes: bytesTotal, Warnings: warnings, TookMS: time.Since(w.started).Milliseconds(), CreatedAt: idx.AsOf}
	ev := s.dataEvent(s.event("artifact.data_changed", "data_changed", &w.a, w.a.LatestVersion), w.name, dv)
	return dv, s.commitData(ctx, dataCommit{a: w.a, dv: dv, cur: cur, indexSHA: sha, files: idx.Files, ev: ev, asOf: dv.CreatedAt})
}

// resolve gives the schema, the rows in schema order and the warnings of the
// write. An append takes the schema of the last version. A column fails when
// more than mismatchPercent of its values do not fit the type.
func (w dataWrite) resolve(prev *DatasetIndex) (Schema, [][]string, []string, error) {
	var schema Schema
	var bad []int
	rows := w.rows
	if prev != nil {
		schema = prev.Schema
		var err error
		if rows, err = alignRows(w.columns, w.rows, schema); err != nil {
			return nil, nil, nil, err
		}
		bad = schema.mismatches(rows)
	} else {
		var err error
		if schema, bad, err = inferSchema(w.columns, w.rows, w.spec.Columns); err != nil {
			return nil, nil, nil, err
		}
	}
	for i, n := range bad {
		if n*100 > mismatchPercent*len(rows) {
			return nil, nil, nil, invalid("columns."+schema[i].Name, "%d of %d values are not %s", n, len(rows), schema[i].Type)
		}
	}
	return schema, rows, schema.warnings(bad), nil
}

// alignRows puts the columns of the rows in the order of the schema.
func alignRows(cols []string, rows [][]string, schema Schema) ([][]string, error) {
	pos := make([]int, len(schema))
	for i, c := range schema {
		pos[i] = slices.Index(cols, c.Name)
	}
	unique := len(slices.Compact(slices.Sorted(slices.Values(cols)))) == len(cols)
	if len(cols) != len(schema) || !unique || slices.Contains(pos, -1) {
		return nil, invalid("columns", "must be the columns of the dataset: %s", schemaNames(schema))
	}
	out := make([][]string, len(rows))
	for n, r := range rows {
		if len(r) != len(cols) {
			return nil, invalid(fmt.Sprintf("rows[%d]", n), "has %d values; the columns are %d", len(r), len(cols))
		}
		row := make([]string, len(schema))
		for i, p := range pos {
			row[i] = r[p]
		}
		out[n] = row
	}
	return out, nil
}

func schemaNames(s Schema) string {
	names := make([]string, len(s))
	for i, c := range s {
		names[i] = c.Name
	}
	return strings.Join(names, ", ")
}

// writeOpts is the layout of the files. An append keeps the sort and the
// partition of the last version and writes one file for each month.
func (w dataWrite) writeOpts(prev *DatasetIndex) WriteOpts {
	o := WriteOpts{Sort: w.spec.Sort, PartitionBy: w.spec.Partition}
	if w.appendTo {
		o.PartitionAbove = 1
	}
	if prev != nil {
		if len(prev.Sort) > 0 {
			o.Sort = prev.Sort[0]
		}
		o.PartitionBy = ""
		if len(prev.Partition) > 0 {
			o.PartitionBy = strings.TrimSuffix(strings.TrimPrefix(prev.Partition[0], "month("), ")")
		}
	}
	return o
}

// sortColumn is the column that orders the rows of the files: the given one,
// else the first date or timestamp column, else "".
func sortColumn(schema Schema, o WriteOpts) string {
	if o.Sort != "" {
		return o.Sort
	}
	if i := slices.IndexFunc(schema, func(c Column) bool { return c.Type.timeLike() }); i >= 0 {
		return schema[i].Name
	}
	return ""
}

// sortFiles puts the files in the order of the rows: by the smallest value of
// the sort column, then by path.
func sortFiles(files []IndexFile, col string) {
	slices.SortStableFunc(files, func(a, b IndexFile) int {
		if col != "" {
			if c := compareValues(a.Min[col], b.Min[col]); c != 0 {
				return c
			}
		}
		return strings.Compare(a.Path, b.Path)
	})
}

// compareValues orders two statistic values of one type. Values of different
// types, and nil, are equal.
func compareValues(a, b any) int {
	switch x := a.(type) {
	case int64:
		if y, ok := b.(int64); ok {
			return cmp.Compare(x, y)
		}
	case float64:
		if y, ok := b.(float64); ok {
			return cmp.Compare(x, y)
		}
	case string:
		if y, ok := b.(string); ok {
			return strings.Compare(x, y)
		}
	}
	return 0
}

// layout names the sort column and the partition of the files, as the index
// shows them.
func layout(schema Schema, o WriteOpts, files []IndexFile) (sort, partition []string) {
	col := sortColumn(schema, o)
	if col != "" {
		sort = []string{col}
	}
	part := cmp.Or(o.PartitionBy, col)
	if slices.ContainsFunc(files, func(f IndexFile) bool { return strings.HasPrefix(f.Path, "month=") }) && part != "" {
		partition = []string{"month(" + part + ")"}
	}
	return sort, partition
}

// writeFiles writes the Parquet files and moves them into the blob store.
func (s *Service) writeFiles(ctx context.Context, schema Schema, rows [][]string, o WriteOpts) ([]IndexFile, error) {
	dir, err := s.blobs.TempDir()
	if err != nil {
		return nil, err
	}
	defer func() { _ = os.RemoveAll(dir) }() // best effort; Prune sweeps what stays
	outs, err := WriteParquet(ctx, dir, schema, rows, o)
	if err != nil {
		return nil, err
	}
	files := make([]IndexFile, 0, len(outs))
	for _, f := range outs {
		sha, size, err := s.blobs.Adopt(f.TmpPath)
		if err != nil {
			return nil, err
		}
		file := f.IndexFile(sha)
		file.Bytes = size
		files = append(files, file)
	}
	return files, nil
}

// indexHead sets the head of idx from its first files.
func (s *Service) indexHead(ctx context.Context, idx *DatasetIndex) error {
	var rows [][]any
	for _, f := range idx.Files {
		need := HeadRows - len(rows)
		if need <= 0 {
			break
		}
		part, err := s.fileRows(ctx, f.SHA256, nil, 0, need)
		if err != nil {
			return err
		}
		rows = append(rows, part...)
	}
	return idx.SetHead(rows)
}

func (s *Service) fileRows(ctx context.Context, sha string, cols []string, offset, limit int) ([][]any, error) {
	r, size, err := s.blobs.OpenReaderAt(sha)
	if err != nil {
		return nil, err
	}
	defer r.Close()
	_, rows, err := ReadParquet(ctx, r, size, cols, offset, limit)
	return rows, err
}

// dataCommit is one new data version for commitData. cur is the version that
// the write saw. asOf is the time of the data.
type dataCommit struct {
	a        Artifact
	dv       DatasetVersion
	cur      int
	indexSHA string
	files    []IndexFile
	ev       store.BusEvent // an empty topic writes no event
	asOf     time.Time
}

// commitData writes the version, its files and the event in one transaction.
// Another version than c.cur gives ErrConflict.
func (s *Service) commitData(ctx context.Context, c dataCommit) error {
	a, dv, cur, indexSHA, files := c.a, c.dv, c.cur, c.indexSHA, c.files
	inputs, warnings := "", ""
	if len(dv.Inputs) > 0 {
		b, _ := json.Marshal(dv.Inputs)
		inputs = string(b)
	}
	if len(dv.Warnings) > 0 {
		b, _ := json.Marshal(dv.Warnings)
		warnings = string(b)
	}
	write := func(tx *sql.Tx) error {
		var have int
		err := tx.QueryRowContext(ctx, `SELECT version FROM artifact_datasets WHERE artifact_id=? AND name=?`, a.ID, dv.Name).Scan(&have)
		if err != nil && !errors.Is(err, sql.ErrNoRows) {
			return err
		}
		if have != cur {
			return ErrConflict
		}
		if _, err := tx.ExecContext(ctx, `INSERT INTO artifact_datasets (artifact_id, name, version, index_sha256, rows, bytes, as_of, error)
  VALUES (?,?,?,?,?,?,?,'') ON CONFLICT(artifact_id, name) DO UPDATE SET version=excluded.version,
  index_sha256=excluded.index_sha256, rows=excluded.rows, bytes=excluded.bytes, as_of=excluded.as_of, error=''`,
			a.ID, dv.Name, dv.Version, indexSHA, dv.Rows, dv.Bytes, fmtTime(c.asOf)); err != nil {
			return err
		}
		if _, err := tx.ExecContext(ctx, `INSERT INTO dataset_versions (artifact_id, name, version, index_sha256, reason, actor,
  inputs_json, rows, bytes, warnings_json, took_ms, created_at) VALUES (?,?,?,?,?,?,?,?,?,?,?,?)`,
			a.ID, dv.Name, dv.Version, indexSHA, dv.Reason, dv.Actor, inputs, dv.Rows, dv.Bytes, warnings, dv.TookMS,
			fmtTime(dv.CreatedAt)); err != nil {
			return err
		}
		for _, f := range files {
			if _, err := tx.ExecContext(ctx, `INSERT INTO dataset_files (artifact_id, name, version, path, sha256, rows, bytes)
  VALUES (?,?,?,?,?,?,?)`, a.ID, dv.Name, dv.Version, f.Path, f.SHA256, f.Rows, f.Bytes); err != nil {
				return err
			}
		}
		return nil
	}
	if c.ev.Topic == "" {
		return s.st.WithBusTx(ctx, write)
	}
	_, err := s.st.AppendEntity(ctx, write, c.ev)
	return err
}

// dataHead returns the newest data version of a dataset and the sha of its
// index. A dataset with no data gives 0 and "".
func (s *Service) dataHead(ctx context.Context, id, name string) (int, string, error) {
	var n int
	var sha string
	err := s.st.DB().QueryRowContext(ctx, `SELECT version, index_sha256 FROM artifact_datasets WHERE artifact_id=? AND name=?`, id, name).Scan(&n, &sha)
	if errors.Is(err, sql.ErrNoRows) {
		return 0, "", nil
	}
	return n, sha, err
}

func (s *Service) loadIndex(sha string) (DatasetIndex, error) {
	rc, _, err := s.blobs.Open(sha)
	if err != nil {
		return DatasetIndex{}, err
	}
	defer rc.Close()
	var idx DatasetIndex
	return idx, json.NewDecoder(rc).Decode(&idx)
}

// resultRows reads the rows of an operation result: CSV, or JSON that is an
// array of flat objects.
func resultRows(res connectors.CallResult) ([]string, [][]string, error) {
	if res.Rows != nil {
		return res.Rows.Columns, res.Rows.Values, nil
	}
	var items []json.RawMessage
	if len(res.Output) == 0 || json.Unmarshal(res.Output, &items) != nil {
		return nil, nil, invalid("source", "the output must be CSV or a JSON array of flat objects")
	}
	var cols []string
	objs := make([]map[string]string, len(items))
	for n, raw := range items {
		obj, keys, err := flatObject(raw)
		if err != nil {
			return nil, nil, invalid(fmt.Sprintf("source[%d]", n), "%s", err.Error())
		}
		for _, k := range keys {
			if !slices.Contains(cols, k) {
				cols = append(cols, k)
			}
		}
		objs[n] = obj
	}
	rows := make([][]string, len(objs))
	for n, obj := range objs {
		rows[n] = make([]string, len(cols))
		for i, c := range cols {
			rows[n][i] = obj[c]
		}
	}
	return cols, rows, nil
}

// flatObject reads a JSON object with scalar values. It returns the keys in
// the order of the text.
func flatObject(raw json.RawMessage) (map[string]string, []string, error) {
	dec := json.NewDecoder(bytes.NewReader(raw))
	dec.UseNumber()
	if tok, err := dec.Token(); err != nil || tok != json.Delim('{') {
		return nil, nil, errors.New("is not an object")
	}
	out := map[string]string{}
	var keys []string
	for dec.More() {
		kt, err := dec.Token()
		if err != nil {
			return nil, nil, err
		}
		key, _ := kt.(string)
		var v any
		if err := dec.Decode(&v); err != nil {
			return nil, nil, err
		}
		switch t := v.(type) {
		case nil:
			out[key] = ""
		case string:
			out[key] = t
		case json.Number:
			out[key] = t.String()
		case bool:
			out[key] = strconv.FormatBool(t)
		default:
			return nil, nil, fmt.Errorf("has a nested value in %s", key)
		}
		keys = append(keys, key)
	}
	return out, keys, nil
}

// dataBody is the mail content of an artifact that has datasets: a short
// summary with one line for each dataset.
func (s *Service) dataBody(ctx context.Context, b email.ArtifactBody, a Artifact) (email.ArtifactBody, error) {
	list, err := s.Datasets(ctx, a.ID)
	if err != nil {
		return email.ArtifactBody{}, err
	}
	var md strings.Builder
	fmt.Fprintf(&md, "%s has new data.\n\n```status\n", a.Title)
	for _, d := range list {
		if d.AsOf == nil {
			fmt.Fprintf(&md, "%s: no data yet\n", d.Name)
			continue
		}
		fmt.Fprintf(&md, "%s: %s rows, as of %s\n", d.Name, groupDigits(d.Rows), d.AsOf.Format("Jan 2, 2006 15:04 UTC"))
		if d.Error != "" {
			fmt.Fprintf(&md, "%s: last refresh failed, %s\n", d.Name, strings.ReplaceAll(d.Error, "\n", " "))
		}
	}
	md.WriteString("```\n")
	b.Kind, b.Content = string(KindMarkdown), []byte(md.String())
	return b, nil
}

// groupDigits writes n with a comma for each group of three digits.
func groupDigits(n int64) string {
	raw := strconv.FormatInt(n, 10)
	var out []byte
	for i, c := range []byte(raw) {
		if i > 0 && (len(raw)-i)%3 == 0 && c != '-' && raw[i-1] != '-' {
			out = append(out, ',')
		}
		out = append(out, c)
	}
	return string(out)
}

// Datasets lists the datasets of id: the ones that trebi.json declares and
// the ones that hold data.
func (s *Service) Datasets(ctx context.Context, id string) ([]Dataset, error) {
	a, err := s.Get(ctx, id)
	if err != nil {
		return nil, err
	}
	specs, err := s.specs(ctx, a)
	if err != nil {
		return nil, err
	}
	rows, err := s.st.DB().QueryContext(ctx, `SELECT d.name, d.version, d.rows, d.bytes, d.as_of, d.error,
  (SELECT COUNT(*) FROM dataset_files f WHERE f.artifact_id = d.artifact_id AND f.name = d.name AND f.version = d.version)
  FROM artifact_datasets d WHERE d.artifact_id=?`, id)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	byName := map[string]Dataset{}
	for rows.Next() {
		var d Dataset
		var asOf string
		if err := rows.Scan(&d.Name, &d.Version, &d.Rows, &d.Bytes, &asOf, &d.Error, &d.Files); err != nil {
			return nil, err
		}
		if asOf != "" {
			t := parseTime(asOf)
			d.AsOf = &t
		}
		byName[d.Name] = d
	}
	if err := rows.Err(); err != nil {
		return nil, err
	}
	for name := range specs {
		if _, ok := byName[name]; !ok {
			byName[name] = Dataset{Name: name}
		}
	}
	out := make([]Dataset, 0, len(byName))
	for _, name := range slices.Sorted(maps.Keys(byName)) {
		d := byName[name]
		if spec, ok := specs[name]; ok {
			d.Refresh, d.Writable = spec.Refresh, spec.Write
			if spec.Source != nil {
				d.Source = spec.Source.Connection + "." + spec.Source.Operation
			}
		}
		out = append(out, d)
	}
	return out, nil
}

// DatasetIndex returns the index of one data version. Version 0 is the newest.
func (s *Service) DatasetIndex(ctx context.Context, id, name string, version int) (DatasetIndex, error) {
	var sha string
	var err error
	if version == 0 {
		_, sha, err = s.dataHead(ctx, id, name)
	} else {
		err = s.st.DB().QueryRowContext(ctx, `SELECT index_sha256 FROM dataset_versions WHERE artifact_id=? AND name=? AND version=?`,
			id, name, version).Scan(&sha)
		if errors.Is(err, sql.ErrNoRows) {
			sha, err = "", nil
		}
	}
	if err != nil {
		return DatasetIndex{}, err
	}
	if sha == "" {
		return DatasetIndex{}, fmt.Errorf("%w: dataset %s has no data version %d", ErrNotFound, name, version)
	}
	return s.loadIndex(sha)
}

// DatasetRows returns a page of rows of one data version, in the order of the
// files of its index.
func (s *Service) DatasetRows(ctx context.Context, id, name string, o RowsOpts) (RowsPage, error) {
	idx, err := s.DatasetIndex(ctx, id, name, o.Version)
	if err != nil {
		return RowsPage{}, err
	}
	_, schema, err := idx.Schema.project(o.Columns)
	if err != nil {
		return RowsPage{}, err
	}
	limit := o.Limit
	if limit <= 0 {
		limit = defaultRowsLimit
	}
	limit = min(limit, maxRowsLimit)
	skip := int64(max(o.Offset, 0))
	page := RowsPage{Schema: schema, Rows: [][]any{}, Total: idx.Rows, Version: idx.Version}
	for _, f := range idx.Files {
		if skip >= f.Rows {
			skip -= f.Rows
			continue
		}
		part, err := s.fileRows(ctx, f.SHA256, o.Columns, int(skip), limit-len(page.Rows))
		if err != nil {
			return RowsPage{}, err
		}
		page.Rows = append(page.Rows, part...)
		skip = 0
		if len(page.Rows) >= limit {
			break
		}
	}
	return page, nil
}

// DatasetVersions lists the kept data versions of a dataset, newest first.
func (s *Service) DatasetVersions(ctx context.Context, id, name string, limit int) ([]DatasetVersion, error) {
	if limit <= 0 {
		limit = 50
	}
	rows, err := s.st.DB().QueryContext(ctx, `SELECT version, reason, actor, inputs_json, rows, bytes, warnings_json, error, took_ms,
  created_at FROM dataset_versions WHERE artifact_id=? AND name=? ORDER BY version DESC LIMIT ?`, id, name, min(limit, 200))
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := []DatasetVersion{}
	for rows.Next() {
		dv := DatasetVersion{ArtifactID: id, Name: name}
		var inputs, warnings, created string
		if err := rows.Scan(&dv.Version, &dv.Reason, &dv.Actor, &inputs, &dv.Rows, &dv.Bytes, &warnings, &dv.Error, &dv.TookMS, &created); err != nil {
			return nil, err
		}
		if inputs != "" {
			_ = json.Unmarshal([]byte(inputs), &dv.Inputs) // the service writes this JSON
		}
		if warnings != "" {
			_ = json.Unmarshal([]byte(warnings), &dv.Warnings) // the service writes this JSON
		}
		dv.CreatedAt = parseTime(created)
		out = append(out, dv)
	}
	return out, rows.Err()
}

// OpenDataFile opens one file of a dataset for range reads. The path is IndexPath
// for the newest index, or the path of a data file of any kept version: a path
// has a ULID, so a reader that holds an older index still reads its files.
func (s *Service) OpenDataFile(ctx context.Context, id, name, path string) (io.ReadSeekCloser, IndexFile, error) {
	var f IndexFile
	if path == IndexPath {
		_, sha, err := s.dataHead(ctx, id, name)
		if err != nil {
			return nil, IndexFile{}, err
		}
		f = IndexFile{Path: path, SHA256: sha}
	} else {
		err := s.st.DB().QueryRowContext(ctx, `SELECT path, sha256, rows, bytes FROM dataset_files
  WHERE artifact_id=? AND name=? AND path=? ORDER BY version DESC LIMIT 1`, id, name, path).Scan(&f.Path, &f.SHA256, &f.Rows, &f.Bytes)
		if err != nil && !errors.Is(err, sql.ErrNoRows) {
			return nil, IndexFile{}, err
		}
	}
	if f.SHA256 == "" {
		return nil, IndexFile{}, fmt.Errorf("%w: dataset %s has no file %s", ErrNotFound, name, path)
	}
	rs, size, err := s.blobs.OpenSeeker(f.SHA256)
	if errors.Is(err, ErrNoBlob) {
		return nil, IndexFile{}, fmt.Errorf("%w: the bytes of %s are gone", ErrNotFound, path)
	}
	if err != nil {
		return nil, IndexFile{}, err
	}
	f.Bytes = size
	return rs, f, nil
}

// OpenDataLink is OpenDataFile for the artifact that the content link token names.
func (s *Service) OpenDataLink(ctx context.Context, token, name, path string) (io.ReadSeekCloser, IndexFile, error) {
	if s.linker == nil {
		return nil, IndexFile{}, ErrBadCap
	}
	c, err := s.linker.Verify(token)
	if err != nil {
		return nil, IndexFile{}, err
	}
	return s.OpenDataFile(ctx, c.ArtifactID, name, path)
}

// data answers the methods of the data capability.
func (b *Bridge) data(ctx context.Context, p page, req *Request) (any, error) {
	switch req.Method {
	case "list":
		if err := b.svc.lim.allow(p.a.ID+"|read", b.svc.now(), rate{readsPerMinute, time.Minute}); err != nil {
			return nil, err
		}
		items, err := b.svc.Datasets(ctx, p.a.ID)
		return DataListResult{Datasets: items}, err
	case "refresh":
		var args DataRefreshArgs
		if err := decodeArgs(req.Args, &args); err != nil {
			return nil, err
		}
		if args.Dataset == "" {
			return nil, invalid("args", "dataset is required")
		}
		out, err := b.svc.Refresh(ctx, RefreshOpts{ID: p.a.ID, Dataset: args.Dataset, Inputs: args.Inputs,
			Reason: ReasonRefresh, Actor: pageActor})
		if err != nil {
			return nil, err
		}
		return out[0], nil
	case "append":
		var args DataAppendArgs
		if err := decodeArgs(req.Args, &args); err != nil {
			return nil, err
		}
		if args.Dataset == "" {
			return nil, invalid("args", "dataset is required")
		}
		if err := b.svc.lim.allow(p.a.ID+"|write", b.svc.now(), rate{writesPerMinute, time.Minute}, rate{writesPerDay, 24 * time.Hour}); err != nil {
			return nil, err
		}
		return b.svc.Append(ctx, AppendOpts{ID: p.a.ID, Dataset: args.Dataset, Columns: args.Columns, Rows: args.Rows,
			Actor: pageActor, Viewer: p.cap.Viewer})
	}
	return nil, invalid("method", "data has no method %q", req.Method)
}

// pageActor is the actor of a data change that a page made.
const pageActor = "page"
