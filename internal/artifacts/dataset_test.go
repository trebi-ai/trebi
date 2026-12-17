package artifacts

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"slices"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"

	core "github.com/trebi-ai/trebi-artifacts"
	"github.com/trebi-ai/trebi/internal/connectors"
	"github.com/trebi-ai/trebi/internal/connectors/manifest"
	"github.com/trebi-ai/trebi/internal/email"
)

type fakeSources struct {
	mu    sync.Mutex
	calls []connectors.CallOpts
}

func (f *fakeSources) Call(_ context.Context, c connectors.CallOpts) (connectors.CallResult, error) {
	f.mu.Lock()
	f.calls = append(f.calls, c)
	f.mu.Unlock()
	if c.Operation == "broken" {
		return connectors.CallResult{}, errors.New("timeout")
	}
	return connectors.CallResult{Rows: &connectors.Rows{Columns: []string{"day", "total"}, Values: [][]string{{"mon", "1200.5"}}}}, nil
}

func (f *fakeSources) Title(ref string) string { return strings.ToUpper(ref) }

func (f *fakeSources) List(context.Context, string, string) ([]connectors.OperationView, error) {
	return []connectors.OperationView{
		{Operation: manifest.Operation{Name: "query", Label: "Run query", ReadOnly: true}, State: manifest.OpOn},
		{Operation: manifest.Operation{Name: "broken", ReadOnly: true}, State: manifest.OpOn},
		{Operation: manifest.Operation{Name: "send", Label: "Send message"}, State: manifest.OpAsk},
	}, nil
}

// dataOps answers every call with one fixed result.
type dataOps struct {
	*fakeSources
	mu    sync.Mutex
	res   connectors.CallResult
	err   error
	calls []connectors.CallOpts
}

func (d *dataOps) Call(_ context.Context, c connectors.CallOpts) (connectors.CallResult, error) {
	d.mu.Lock()
	defer d.mu.Unlock()
	d.calls = append(d.calls, c)
	return d.res, d.err
}

var threeDeals = dealsRows( //nolint:gochecknoglobals // test value
	[]string{"d1", "open", "10.50", "2026-10-03T10:00:00Z"},
	[]string{"d2", "won", "20.00", "2026-10-20T10:00:00Z"},
	[]string{"d3", "closed", "", "2026-11-02T10:00:00Z"},
)

const dealsManifest = `{"entry":"index.html","capabilities":{"data":{}},"datasets":{"deals":{"source":{"connection":"db","operation":"query"},
"columns":{"amount":"decimal(18,2)"},"write":true},"plain":{}}}`

type dataRig struct {
	s   *Service
	ops *dataOps
	id  string
	now time.Time
}

func (r *dataRig) refresh(t *testing.T, dataset string) []DatasetVersion {
	t.Helper()
	r.now = r.now.Add(time.Minute)
	out, err := r.s.Refresh(context.Background(), RefreshOpts{ID: r.id, Dataset: dataset})
	mustNoErr(t, err)
	return out
}
func TestRefreshWritesDataVersion(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	r := newDataRig(t, dealsManifest)
	before, err := r.s.Versions(ctx, r.id)
	mustNoErr(t, err)

	out := r.refresh(t, "")
	expectEqual(t, 1, len(out))
	dv := out[0]
	expectEqual(t, "deals", dv.Name)
	expectEqual(t, 1, dv.Version)
	expectEqual(t, int64(3), dv.Rows)
	expectEqual(t, "", dv.Error)
	expectTrue(t, dv.Bytes > 0, "bytes %d", dv.Bytes)
	call := r.ops.calls[0]
	expectTrue(t, call.RequireReadOnly, "the source must run read-only")
	expectEqual(t, MaxSourceBytes, call.MaxOutput)

	after, err := r.s.Versions(ctx, r.id)
	mustNoErr(t, err)
	expectEqual(t, len(before), len(after), "a data refresh is not a version")
	expectEqual(t, 1, eventCount(t, r.s, "artifact.data_changed"))
	var attrs string
	mustNoErr(t, r.s.st.DB().QueryRow(`SELECT attrs_json FROM event_log WHERE topic='artifact.data_changed'`).Scan(&attrs))
	var got map[string]any
	mustNoErr(t, json.Unmarshal([]byte(attrs), &got))
	expectEqual(t, "deals", got["dataset"])
	expectEqual(t, 1.0, got["data_version"])
	expectEqual(t, "refresh", got["reason"])

	list, err := r.s.Datasets(ctx, r.id)
	mustNoErr(t, err)
	expectEqual(t, 2, len(list))
	deals := list[0]
	expectEqual(t, "deals", deals.Name)
	expectEqual(t, int64(3), deals.Rows)
	expectEqual(t, 1, deals.Files)
	expectEqual(t, "db.query", deals.Source)
	expectTrue(t, deals.Writable && deals.AsOf != nil, "%+v", deals)
	expectEqual(t, 0, list[1].Version, "a dataset with no data has version 0")

	idx, err := r.s.DatasetIndex(ctx, r.id, "deals", 0)
	mustNoErr(t, err)
	expectEqual(t, Schema{{"id", TypeString}, {"stage", TypeString}, {"amount", "decimal(18,2)"}, {"created_at", TypeTimestamp}}, idx.Schema)
	expectEqual(t, []string{"created_at"}, idx.Sort)
	expectEqual(t, 3, len(idx.Head))
	expectTrue(t, idx.Head[2][2] == nil, "a blank amount is null in the head")
	expectEqual(t, "10.50", idx.Head[0][2])

	page, err := r.s.DatasetRows(ctx, r.id, "deals", RowsOpts{Columns: []string{"id"}, Offset: 1, Limit: 1})
	mustNoErr(t, err)
	expectEqual(t, [][]any{{"d2"}}, page.Rows)
	expectEqual(t, int64(3), page.Total)
	expectEqual(t, Schema{{"id", TypeString}}, page.Schema)
	_, err = r.s.DatasetRows(ctx, r.id, "deals", RowsOpts{Columns: []string{"nope"}})
	var inv *InvalidError
	mustErrorAs(t, err, &inv)

	r.ops.res = dealsRows([]string{"d9", "open", "1.00", "2026-12-01T00:00:00Z"})
	out = r.refresh(t, "deals")
	expectEqual(t, 2, out[0].Version)
	versions, err := r.s.DatasetVersions(ctx, r.id, "deals", 0)
	mustNoErr(t, err)
	expectEqual(t, 2, len(versions))
	expectEqual(t, 2, versions[0].Version)
	old, err := r.s.DatasetIndex(ctx, r.id, "deals", 1)
	mustNoErr(t, err)
	expectEqual(t, int64(3), old.Rows)
	_, err = r.s.DatasetIndex(ctx, r.id, "deals", 9)
	expectTrue(t, errors.Is(err, ErrNotFound), "unknown version: %v", err)

	_, err = r.s.Refresh(ctx, RefreshOpts{ID: r.id, Dataset: "plain"})
	mustErrorAs(t, err, &inv)
	var nd *NotDeclaredError
	_, err = r.s.Refresh(ctx, RefreshOpts{ID: r.id, Dataset: "other"})
	mustErrorAs(t, err, &nd)
}

func TestRefreshFailedKeepsData(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	r := newDataRig(t, dealsManifest)
	r.refresh(t, "")
	r.ops.err = errors.New("timeout")
	out := r.refresh(t, "")
	expectEqual(t, 1, out[0].Version, "the data stays at version 1")
	expectTrue(t, strings.Contains(out[0].Error, "timeout"), "error %q", out[0].Error)
	list, err := r.s.Datasets(ctx, r.id)
	mustNoErr(t, err)
	expectEqual(t, 1, list[0].Version)
	expectTrue(t, strings.Contains(list[0].Error, "timeout"), "dataset error %q", list[0].Error)
	expectEqual(t, int64(3), list[0].Rows)

	r.ops.err = nil
	out = r.refresh(t, "")
	expectEqual(t, 2, out[0].Version)
	list, err = r.s.Datasets(ctx, r.id)
	mustNoErr(t, err)
	expectEqual(t, "", list[0].Error, "a good refresh clears the error")
}

func TestRefreshBadValues(t *testing.T) {
	t.Parallel()
	r := newDataRig(t, dealsManifest)
	rows := make([][]string, 0, 10)
	for i := range 10 {
		amount := "1.00"
		if i < 2 {
			amount = "oops"
		}
		rows = append(rows, []string{"d", "open", amount, "2026-10-03T10:00:00Z"})
	}
	r.ops.res = dealsRows(rows...)
	out := r.refresh(t, "")
	expectEqual(t, 0, out[0].Version, "2 of 10 is over the limit of 10 percent: no version")
	expectTrue(t, strings.Contains(out[0].Error, "amount"), "error %q", out[0].Error)

	rows[1][2] = "1.00"
	r.ops.res = dealsRows(rows...)
	out = r.refresh(t, "")
	expectEqual(t, 1, out[0].Version)
	expectEqual(t, []string{"1 values in amount are not decimal(18,2)"}, out[0].Warnings)
}

func TestRefreshNeedsAccess(t *testing.T) {
	t.Parallel()
	r := newDataRig(t, dealsManifest)
	_, err := r.s.Put(context.Background(), PutOpts{Workspace: "ws1", Name: "agentpage", Origin: Origin{Kind: OriginRun, RunID: "r1", OwnerKind: OwnerJob, OwnerID: "j"},
		Files: []FileInput{{Path: "index.html", Data: []byte("x")}, {Path: "trebi.json", Data: []byte(dealsManifest)}}})
	mustNoErr(t, err)
	list, _, err := r.s.List(context.Background(), ListFilter{Workspace: "ws1"})
	mustNoErr(t, err)
	var id string
	for _, a := range list {
		if a.Name == "agentpage" {
			id = a.ID
		}
	}
	_, err = r.s.Refresh(context.Background(), RefreshOpts{ID: id})
	expectTrue(t, errors.Is(err, ErrPendingAccess), "refresh before the decision: %v", err)
}

func TestRefreshLimit(t *testing.T) {
	t.Parallel()
	r := newDataRig(t, dealsManifest)
	_, err := r.s.Refresh(context.Background(), RefreshOpts{ID: r.id})
	mustNoErr(t, err)
	_, err = r.s.Refresh(context.Background(), RefreshOpts{ID: r.id})
	var rate *RateLimitError
	mustErrorAs(t, err, &rate)
	_, err = r.s.Refresh(context.Background(), RefreshOpts{ID: r.id, Reason: ReasonSchedule})
	mustNoErr(t, err)
}

func TestAppendAddsFile(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	r := newDataRig(t, dealsManifest)
	r.refresh(t, "deals")
	first, err := r.s.DatasetIndex(ctx, r.id, "deals", 0)
	mustNoErr(t, err)

	dv, err := r.s.Append(ctx, AppendOpts{ID: r.id, Dataset: "deals", Actor: "page",
		Columns: []string{"created_at", "id", "amount", "stage"},
		Rows:    [][]string{{"2026-12-02T00:00:00Z", "d4", "5.00", "open"}, {"2026-12-03T00:00:00Z", "d5", "6.00", "open"}}})
	mustNoErr(t, err)
	expectEqual(t, 2, dv.Version)
	expectEqual(t, int64(5), dv.Rows)
	expectEqual(t, ReasonWrite, dv.Reason)
	idx, err := r.s.DatasetIndex(ctx, r.id, "deals", 0)
	mustNoErr(t, err)
	expectEqual(t, len(first.Files)+1, len(idx.Files))
	for _, f := range first.Files {
		expectTrue(t, slices.ContainsFunc(idx.Files, func(g IndexFile) bool { return g.SHA256 == f.SHA256 }), "old file %s is gone", f.Path)
	}
	at := slices.IndexFunc(idx.Files, func(f IndexFile) bool { return strings.HasPrefix(f.Path, "month=2026-12/") })
	expectTrue(t, at >= 0, "no file for December: %+v", idx.Files)
	added := idx.Files[at]
	expectEqual(t, int64(2), added.Rows)
	expectEqual(t, []string{"month(created_at)"}, idx.Partition)
	page, err := r.s.DatasetRows(ctx, r.id, "deals", RowsOpts{Columns: []string{"id", "amount"}})
	mustNoErr(t, err)
	expectEqual(t, [][]any{{"d1", "10.50"}, {"d2", "20.00"}, {"d3", nil}, {"d4", "5.00"}, {"d5", "6.00"}}, page.Rows)

	// Two months in one write give one file for each month.
	_, err = r.s.Append(ctx, AppendOpts{ID: r.id, Dataset: "deals", Columns: []string{"id", "stage", "amount", "created_at"},
		Rows: [][]string{{"d6", "x", "1.00", "2026-12-04T00:00:00Z"}, {"d7", "x", "1.00", "2027-01-04T00:00:00Z"}}})
	mustNoErr(t, err)
	idx, err = r.s.DatasetIndex(ctx, r.id, "deals", 0)
	mustNoErr(t, err)
	expectEqual(t, len(first.Files)+3, len(idx.Files))

	var nd *NotDeclaredError
	_, err = r.s.Append(ctx, AppendOpts{ID: r.id, Dataset: "plain", Columns: []string{"a"}, Rows: [][]string{{"1"}}})
	mustErrorAs(t, err, &nd)
	var inv *InvalidError
	_, err = r.s.Append(ctx, AppendOpts{ID: r.id, Dataset: "deals", Columns: []string{"id"}, Rows: [][]string{{"1"}}})
	mustErrorAs(t, err, &inv)
	_, err = r.s.Append(ctx, AppendOpts{ID: r.id, Dataset: "deals", Columns: []string{"id", "stage", "amount", "created_at"},
		Rows: [][]string{{"d8", "x", "nope", "2026-12-04T00:00:00Z"}}})
	mustErrorAs(t, err, &inv)
	_, err = r.s.Append(ctx, AppendOpts{ID: r.id, Dataset: "deals", Columns: []string{"id", "stage", "amount", "created_at"},
		Rows: [][]string{{"d8", "x"}}})
	mustErrorAs(t, err, &inv)
}

func TestAppendFirstWrite(t *testing.T) {
	t.Parallel()
	r := newDataRig(t, dealsManifest)
	dv, err := r.s.Append(context.Background(), AppendOpts{ID: r.id, Dataset: "deals", Columns: []string{"id", "amount"},
		Rows: [][]string{{"a", "1.25"}}})
	mustNoErr(t, err)
	expectEqual(t, 1, dv.Version)
	idx, err := r.s.DatasetIndex(context.Background(), r.id, "deals", 0)
	mustNoErr(t, err)
	expectEqual(t, Schema{{"id", TypeString}, {"amount", "decimal(18,2)"}}, idx.Schema)
}

func TestAppendRunsOneAtATime(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	r := newDataRig(t, dealsManifest)
	var wg sync.WaitGroup
	for range 4 {
		wg.Add(1)
		go func() { // stops when its append returns
			defer wg.Done()
			_, err := r.s.Append(ctx, AppendOpts{ID: r.id, Dataset: "deals", Columns: []string{"id", "stage", "amount", "created_at"},
				Rows: [][]string{{"a", "x", "1.00", "2026-12-01T00:00:00Z"}}})
			if err != nil {
				t.Error(err)
			}
		}()
	}
	wg.Wait()
	idx, err := r.s.DatasetIndex(ctx, r.id, "deals", 0)
	mustNoErr(t, err)
	expectEqual(t, 4, idx.Version)
	expectEqual(t, int64(4), idx.Rows)
}

func TestOpenDataFile(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	r := newDataRig(t, dealsManifest)
	r.refresh(t, "")
	old, err := r.s.DatasetIndex(ctx, r.id, "deals", 0)
	mustNoErr(t, err)
	r.ops.res = dealsRows([]string{"d9", "open", "1.00", "2026-12-01T00:00:00Z"})
	r.refresh(t, "")

	rs, f, err := r.s.OpenDataFile(ctx, r.id, "deals", IndexPath)
	mustNoErr(t, err)
	raw, err := io.ReadAll(rs)
	mustNoErr(t, err)
	_ = rs.Close()
	var idx DatasetIndex
	mustNoErr(t, json.Unmarshal(raw, &idx))
	expectEqual(t, 2, idx.Version)
	expectEqual(t, int64(len(raw)), f.Bytes)

	// A file of an older version still opens, and a seek reads the footer.
	rs, f, err = r.s.OpenDataFile(ctx, r.id, "deals", old.Files[0].Path)
	mustNoErr(t, err)
	defer rs.Close()
	_, err = rs.Seek(-4, io.SeekEnd)
	mustNoErr(t, err)
	magic := make([]byte, 4)
	_, err = io.ReadFull(rs, magic)
	mustNoErr(t, err)
	expectEqual(t, "PAR1", string(magic))
	expectEqual(t, old.Files[0].SHA256, f.SHA256)

	_, _, err = r.s.OpenDataFile(ctx, r.id, "deals", "month=2026-01/part-none.parquet")
	expectTrue(t, errors.Is(err, ErrNotFound), "unknown path: %v", err)
	_, _, err = r.s.OpenDataFile(ctx, r.id, "nodata", IndexPath)
	expectTrue(t, errors.Is(err, ErrNotFound), "unknown dataset: %v", err)
}

func TestCompactMergesSmallFiles(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	r := newDataRig(t, dealsManifest)
	r.refresh(t, "deals")
	cols := []string{"created_at", "id", "amount", "stage"}
	// Five appends in December, newest day first, make five small files.
	for i, day := range []string{"09", "07", "05", "03", "01"} {
		_, err := r.s.Append(ctx, AppendOpts{ID: r.id, Dataset: "deals", Columns: cols,
			Rows: [][]string{{"2026-12-" + day + "T00:00:00Z", "n" + day, strconv.Itoa(i) + ".00", "open"}}})
		mustNoErr(t, err)
	}
	before, err := r.s.DatasetIndex(ctx, r.id, "deals", 0)
	mustNoErr(t, err)
	oldPath := ""
	for _, f := range before.Files {
		if strings.HasPrefix(f.Path, "month=2026-12/") {
			oldPath = f.Path
		}
	}
	expectEqual(t, 6, len(before.Files))
	rowsBefore, err := r.s.DatasetRows(ctx, r.id, "deals", RowsOpts{Limit: 100})
	mustNoErr(t, err)

	st, err := r.s.Compact(ctx, r.now)
	mustNoErr(t, err)
	expectEqual(t, CompactStats{Datasets: 1, Merged: 5}, st)
	after, err := r.s.DatasetIndex(ctx, r.id, "deals", 0)
	mustNoErr(t, err)
	expectEqual(t, 7, after.Version)
	expectEqual(t, before.Rows, after.Rows)
	expectEqual(t, before.AsOf, after.AsOf, "a compaction keeps the time of the data")
	expectEqual(t, 2, len(after.Files), "the file of the refresh and one file for December")
	merged := slices.IndexFunc(after.Files, func(f IndexFile) bool { return strings.HasPrefix(f.Path, "month=2026-12/") })
	expectTrue(t, merged >= 0, "no merged file: %+v", after.Files)
	expectEqual(t, int64(5), after.Files[merged].Rows)

	rowsAfter, err := r.s.DatasetRows(ctx, r.id, "deals", RowsOpts{Limit: 100})
	mustNoErr(t, err)
	expectEqual(t, rowsBefore.Total, rowsAfter.Total)
	var days []string
	for _, row := range rowsAfter.Rows {
		days = append(days, row[3].(string))
	}
	expectTrue(t, slices.IsSorted(days), "rows are not sorted: %v", days)

	// A reader that holds the old index still opens its files.
	rc, _, err := r.s.OpenDataFile(ctx, r.id, "deals", oldPath)
	mustNoErr(t, err)
	_ = rc.Close()
	versions, err := r.s.DatasetVersions(ctx, r.id, "deals", 1)
	mustNoErr(t, err)
	expectEqual(t, ReasonCompact, versions[0].Reason)
	expectEqual(t, 0, busCount(t, r.s, "artifact.compacted"), "the event stays out of the bus")
	expectEqual(t, 6, eventCount(t, r.s, "artifact.data_changed"), "a compaction adds no data_changed event")

	st, err = r.s.Compact(ctx, r.now)
	mustNoErr(t, err)
	expectEqual(t, CompactStats{}, st, "nothing is left to merge")
}

func TestPruneDataVersions(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	r := newDataRig(t, dealsManifest)
	r.refresh(t, "")
	r.ops.res = dealsRows([]string{"d9", "open", "1.00", "2026-12-01T00:00:00Z"})
	r.refresh(t, "")
	idx, err := r.s.DatasetIndex(ctx, r.id, "deals", 0)
	mustNoErr(t, err)

	// A new blob needs one hour before Prune takes it.
	later := r.now.Add(r.s.cfg.KeepSnapshots + 2*time.Hour)
	st, err := r.s.Prune(ctx, later)
	mustNoErr(t, err)
	expectEqual(t, 1, st.DataVersions, "the old version goes and the newest stays")
	versions, err := r.s.DatasetVersions(ctx, r.id, "deals", 0)
	mustNoErr(t, err)
	expectEqual(t, 1, len(versions))
	expectEqual(t, 2, versions[0].Version)
	for _, f := range idx.Files {
		expectTrue(t, r.s.blobs.Has(f.SHA256), "a file of the newest version must stay")
	}
	_, err = r.s.DatasetRows(ctx, r.id, "deals", RowsOpts{})
	mustNoErr(t, err)
	var left int
	mustNoErr(t, r.s.st.DB().QueryRow(`SELECT count(*) FROM dataset_files WHERE version=1`).Scan(&left))
	expectEqual(t, 0, left, "the files of the old version go by cascade")
}

func TestResultRowsJSON(t *testing.T) {
	t.Parallel()
	cols, rows, err := resultRows(connectors.CallResult{Output: json.RawMessage(
		`[{"b":1,"a":"x","c":true},{"a":"y","d":null,"b":2.5}]`)})
	mustNoErr(t, err)
	expectEqual(t, []string{"b", "a", "c", "d"}, cols)
	expectEqual(t, [][]string{{"1", "x", "true", ""}, {"2.5", "y", "", ""}}, rows)
	for _, bad := range []string{`[{"a":{"x":1}}]`, `[1]`, `{"a":1}`, ``} {
		_, _, err := resultRows(connectors.CallResult{Output: json.RawMessage(bad)})
		var inv *InvalidError
		mustErrorAs(t, err, &inv)
	}
}

func TestDatasetManifest(t *testing.T) {
	t.Parallel()
	cases := []struct{ name, body, field string }{
		{"source with input", `{"entry":"i.html","params":[{"name":"x","type":"number","default":"1"}],
"datasets":{"d":{"source":{"connection":"c","operation":"o","input":{"p":"{param.x}"}},"refresh":"@every 1h"}}}`, ""},
		{"unknown param", `{"entry":"i.html","datasets":{"d":{"source":{"connection":"c","operation":"o","input":{"p":"{param.x}"}}}}}`, "manifest.datasets.d.source.input"},
		{"part of a value", `{"entry":"i.html","params":[{"name":"x","type":"number"}],
"datasets":{"d":{"source":{"connection":"c","operation":"o","input":{"p":"a{param.x}"}}}}}`, "manifest.datasets.d.source.input"},
		{"bad param type", `{"entry":"i.html","params":[{"name":"x","type":"color"}]}`, "manifest.params[0].type"},
		{"duplicate param", `{"entry":"i.html","params":[{"name":"x","type":"date"},{"name":"x","type":"date"}]}`, "manifest.params[1].name"},
		{"bad refresh", `{"entry":"i.html","datasets":{"d":{"refresh":"1h"}}}`, "manifest.datasets.d.refresh"},
		{"bad name", `{"entry":"i.html","datasets":{"Bad-Name":{}}}`, "manifest.datasets.Bad-Name"},
		{"bad column type", `{"entry":"i.html","datasets":{"d":{"columns":{"a":"money"}}}}`, "manifest.datasets.d.columns.a"},
		{"not an object", `{"entry":"i.html","datasets":{"d":5}}`, "manifest.datasets.d"},
	}
	for _, c := range cases {
		m, errs := ParseManifest([]byte(c.body))
		if c.field == "" {
			if len(errs) != 0 {
				t.Errorf("%s: %v", c.name, errs)
				continue
			}
			ops := core.RequiredOps(*m)
			if len(ops) != 1 || ops[0].Connection != "c" || ops[0].Write {
				t.Errorf("%s: ops %+v", c.name, ops)
			}
			specs := datasetSpecs(m)
			expectEqual(t, map[string]any{"p": "{param.x}"}, specs["d"].Source.Input, c.name)
			continue
		}
		if len(errs) == 0 || errs[0].Field != c.field {
			t.Errorf("%s: errors %v, want field %s", c.name, errs, c.field)
		}
	}
}

func TestRefreshParams(t *testing.T) {
	t.Parallel()
	const manifest = `{"entry":"index.html","params":[{"name":"period","type":"enum","options":["7d","30d"],"values":{"7d":"7","30d":"30"}}],
"datasets":{"deals":{"source":{"connection":"db","operation":"query","input":{"days":"{param.period}"}}}}}`
	r := newDataRig(t, manifest)
	r.refresh(t, "")
	expectEqual(t, "7", r.ops.calls[0].Input["days"], "an enum starts at its first option")
	r.now = r.now.Add(time.Minute)
	out, err := r.s.Refresh(context.Background(), RefreshOpts{ID: r.id, Inputs: map[string]string{"period": "30d"}})
	mustNoErr(t, err)
	expectEqual(t, "30", r.ops.calls[1].Input["days"])
	expectEqual(t, map[string]string{"period": "30d"}, out[0].Inputs)
	_, err = r.s.Refresh(context.Background(), RefreshOpts{ID: r.id, Inputs: map[string]string{"period": "1y"}})
	var inv *InvalidError
	mustErrorAs(t, err, &inv)
	_, err = r.s.Refresh(context.Background(), RefreshOpts{ID: r.id, Inputs: map[string]string{"nope": "1"}})
	mustErrorAs(t, err, &inv)
}

func TestDatasetCount(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	r := newDataRig(t, dealsManifest)
	a, err := r.s.Get(ctx, r.id)
	mustNoErr(t, err)
	expectEqual(t, 2, a.DatasetCount)
	_, err = r.s.Put(ctx, PutOpts{Workspace: "ws1", Name: "plain", Origin: user, Files: []FileInput{{Path: "p.md", Data: []byte("# x")}}})
	mustNoErr(t, err)
	yes, no := true, false
	list, _, err := r.s.List(ctx, ListFilter{Workspace: "ws1", Data: &yes})
	mustNoErr(t, err)
	expectEqual(t, 1, len(list))
	expectEqual(t, r.id, list[0].ID)
	expectEqual(t, 2, list[0].DatasetCount)
	list, _, err = r.s.List(ctx, ListFilter{Workspace: "ws1", Data: &no})
	mustNoErr(t, err)
	expectEqual(t, 1, len(list))
	expectEqual(t, "plain", list[0].Name)
}

func TestArtifactBodyData(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	r := newDataRig(t, dealsManifest)
	body, err := r.s.Body(ctx, email.ArtifactRef{ID: r.id})
	mustNoErr(t, err)
	expectTrue(t, strings.Contains(string(body.Content), "deals: no data yet"), "body %q", body.Content)
	r.refresh(t, "")
	body, err = r.s.Body(ctx, email.ArtifactRef{ID: r.id})
	mustNoErr(t, err)
	expectEqual(t, string(KindMarkdown), body.Kind)
	expectTrue(t, strings.Contains(string(body.Content), "deals: 3 rows, as of Dec 5, 2026 12:01 UTC"), "body %q", body.Content)
	expectTrue(t, strings.Contains(string(body.Content), "plain: no data yet"), "body %q", body.Content)
	ds, err := r.s.Deliveries(ctx, r.id)
	mustNoErr(t, err)
	expectEqual(t, 0, len(ds))
}

func TestGroupDigits(t *testing.T) {
	t.Parallel()
	for in, want := range map[int64]string{0: "0", 999: "999", 1000: "1,000", 18234: "18,234", 1234567: "1,234,567"} {
		expectEqual(t, want, groupDigits(in))
	}
}

func TestBridgeData(t *testing.T) {
	t.Parallel()
	const manifest = `{"entry":"index.html","capabilities":{"data":{}},"datasets":{"sales":{"source":{"connection":"db","operation":"query"}},
"notes":{"write":true}}}`
	r := newBridgeRig(t, nil, user, manifest)
	result := func(method string, args any) json.RawMessage {
		t.Helper()
		raw, err := json.Marshal(args)
		mustNoErr(t, err)
		resp, err := r.request(CapData, method, raw)
		mustNoErr(t, err)
		return resp.Result
	}

	var refreshed DatasetVersion
	mustNoErr(t, json.Unmarshal(result("refresh", DataRefreshArgs{Dataset: "sales"}), &refreshed))
	expectEqual(t, 1, refreshed.Version)
	expectEqual(t, int64(1), refreshed.Rows)

	var appended DatasetVersion
	mustNoErr(t, json.Unmarshal(result("append", DataAppendArgs{Dataset: "notes", Columns: []string{"text"}, Rows: [][]string{{"called"}}}), &appended))
	expectEqual(t, 1, appended.Version)
	expectEqual(t, ReasonWrite, appended.Reason)
	expectEqual(t, "page", appended.Actor)

	var list DataListResult
	mustNoErr(t, json.Unmarshal(result("list", nil), &list))
	expectEqual(t, 2, len(list.Datasets))
	expectEqual(t, "notes", list.Datasets[0].Name)
	expectEqual(t, int64(1), list.Datasets[0].Rows)

	// A dataset without write: true gives not_declared; so does an unknown one.
	var nd *NotDeclaredError
	raw, _ := json.Marshal(DataAppendArgs{Dataset: "sales", Columns: []string{"day"}, Rows: [][]string{{"x"}}})
	_, err := r.request(CapData, "append", raw)
	mustErrorAs(t, err, &nd)
	raw, _ = json.Marshal(DataRefreshArgs{Dataset: "nope"})
	_, err = r.request(CapData, "refresh", raw)
	mustErrorAs(t, err, &nd)
	var inv *InvalidError
	_, err = r.request(CapData, "refresh", json.RawMessage(`{}`))
	mustErrorAs(t, err, &inv)
}

func dealsRows(rows ...[]string) connectors.CallResult {
	return connectors.CallResult{Rows: &connectors.Rows{Columns: []string{"id", "stage", "amount", "created_at"}, Values: rows}}
}

func newDataRig(t *testing.T, manifest string) *dataRig {
	t.Helper()
	r := &dataRig{ops: &dataOps{fakeSources: &fakeSources{}, res: threeDeals}, now: time.Date(2026, 12, 5, 12, 0, 0, 0, time.UTC)}
	r.s = newTestService(t, nil, nil).WithOperations(r.ops).WithAlerts(&fakeAlerts{})
	r.s.now = func() time.Time { return r.now }
	v, err := putApp(t, r.s, user, manifest)
	mustNoErr(t, err)
	r.id = v.ArtifactID
	return r
}

func eventCount(t *testing.T, s *Service, topic string) int {
	t.Helper()
	var n int
	mustNoErr(t, s.st.DB().QueryRow(`SELECT count(*) FROM event_log WHERE topic=?`, topic).Scan(&n))
	return n
}

func busCount(t *testing.T, s *Service, topic string) int {
	t.Helper()
	evs, err := s.st.ListBus(context.Background(), 0, []string{topic}, 100)
	mustNoErr(t, err)
	return len(evs)
}
