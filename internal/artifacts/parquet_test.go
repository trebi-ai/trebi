package artifacts

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io/fs"
	"math/rand/v2"
	"os"
	"reflect"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/parquet-go/parquet-go"
	"github.com/parquet-go/parquet-go/format"

	"github.com/trebi-ai/trebi-artifacts/contract"
)

func TestWriteParquetLayout(t *testing.T) {
	t.Parallel()
	const n = 300_000
	rng := rand.New(rand.NewPCG(1, 2))
	base := time.Date(2026, 11, 1, 0, 0, 0, 0, time.UTC)
	rows := make([][]string, n)
	for i := range rows {
		ts := base.Add(time.Duration(rng.IntN(20*24*3600)) * time.Second)
		note := ""
		if i%10 != 0 {
			note = fmt.Sprintf("note %d", rng.IntN(1_000_000))
		}
		rows[i] = []string{ts.Format(time.RFC3339), fmt.Sprint(i), []string{"open", "won", "lost"}[i%3], fmt.Sprintf("%d.%02d", i%1000, i%100), note}
	}
	s := Schema{{"ts", TypeTimestamp}, {"id", TypeInt64}, {"stage", TypeString}, {"amount", "decimal(10,2)"}, {"note", TypeString}}
	files, err := WriteParquet(context.Background(), t.TempDir(), s, rows, WriteOpts{})
	if err != nil {
		t.Fatal(err)
	}
	if len(files) != 1 || strings.Contains(files[0].Path, "/") || !strings.HasPrefix(files[0].Path, "part-") {
		t.Fatalf("files: %+v", files)
	}
	f := files[0]
	if f.Rows != n {
		t.Fatalf("rows %d", f.Rows)
	}
	pf := openOut(t, f)
	meta := pf.Metadata()
	groups := meta.RowGroups
	if len(groups) != 3 {
		t.Fatalf("groups: %d", len(groups))
	}
	for i, g := range groups {
		if i < len(groups)-1 && (g.NumRows < 65_536 || g.NumRows > 131_072) {
			t.Fatalf("group %d has %d rows", i, g.NumRows)
		}
		for c, col := range g.Columns {
			if col.MetaData.Codec != format.Snappy {
				t.Fatalf("group %d column %d codec %v", i, c, col.MetaData.Codec)
			}
			st := col.MetaData.Statistics
			if len(st.MinValue) == 0 || len(st.MaxValue) == 0 {
				t.Fatalf("group %d column %d has no min or max", i, c)
			}
			if c == 4 && st.NullCount == 0 {
				t.Fatalf("group %d: the null count of note is 0", i)
			}
		}
	}
	if len(pf.ColumnIndexes()) != len(groups)*len(s) || len(pf.OffsetIndexes()) != len(groups)*len(s) {
		t.Fatalf("indexes: %d %d", len(pf.ColumnIndexes()), len(pf.OffsetIndexes()))
	}

	got, data := readAll(t, f)
	if !reflect.DeepEqual(got, s) {
		t.Fatalf("schema: %v", got)
	}
	if len(data) != n {
		t.Fatalf("read %d rows", len(data))
	}
	prev := ""
	nulls := 0
	for _, r := range data {
		ts := r[0].(string)
		if ts < prev {
			t.Fatalf("time went back: %s after %s", ts, prev)
		}
		prev = ts
		if r[4] == nil {
			nulls++
		}
	}
	if nulls != n/10 {
		t.Fatalf("nulls: %d", nulls)
	}
	if f.Min["ts"] != data[0][0] || f.Max["ts"] != data[n-1][0] {
		t.Fatalf("min %v max %v", f.Min["ts"], f.Max["ts"])
	}
	if f.Min["id"] != int64(0) || f.Max["id"] != int64(n-1) {
		t.Fatalf("id range %v %v", f.Min["id"], f.Max["id"])
	}
}

func TestWriteParquetSorted(t *testing.T) {
	t.Parallel()
	const n = 300_000
	s := Schema{{Name: "id", Type: TypeInt64}, {Name: "note", Type: TypeString}}
	i := 0
	rows := func() ([]string, bool, error) {
		if i == n {
			return nil, false, nil
		}
		i++
		if i == 2 {
			return []string{"two", "b"}, true, nil
		}
		return []string{fmt.Sprint(i), "a"}, true, nil
	}
	f, err := WriteParquetSorted(context.Background(), t.TempDir(), s, rows, WriteOpts{})
	if err != nil || f.Rows != n {
		t.Fatalf("%+v %v", f, err)
	}
	groups := openOut(t, f).Metadata().RowGroups
	var sizes []int64
	for _, g := range groups {
		sizes = append(sizes, g.NumRows)
		st := g.Columns[0].MetaData.Statistics
		if g.Columns[0].MetaData.Codec != format.Snappy || len(st.MinValue) == 0 || len(st.MaxValue) == 0 {
			t.Fatalf("group %+v", g.Columns[0].MetaData)
		}
	}
	if !slices.Equal(sizes, []int64{131_072, 131_072, 37_856}) {
		t.Fatalf("groups %v", sizes)
	}
	_, data := readAll(t, f)
	if len(data) != n || data[1][0] != nil || data[n-1][0] != int64(n) {
		t.Fatalf("read %d rows, second %v", len(data), data[1])
	}

	failed := errors.New("read failed")
	for name, c := range map[string]struct {
		max  int64
		end  error
		want error
	}{"error of next": {0, failed, failed}, "too large": {100, nil, ErrFileTooLarge}} {
		dir, left := t.TempDir(), 10
		next := func() ([]string, bool, error) {
			if left--; left < 0 {
				return nil, false, c.end
			}
			return []string{"1", "a"}, true, nil
		}
		_, err := WriteParquetSorted(context.Background(), dir, s, next, WriteOpts{MaxFileBytes: c.max, MaxRowGroupRows: 4})
		if entries, _ := os.ReadDir(dir); !errors.Is(err, c.want) || len(entries) != 0 {
			t.Fatalf("%s: %v %v", name, err, entries)
		}
	}
}

func TestWriteParquetPartition(t *testing.T) {
	t.Parallel()
	const n = 60_000
	rng := rand.New(rand.NewPCG(3, 4))
	months := []time.Time{time.Date(2026, 9, 5, 0, 0, 0, 0, time.UTC), time.Date(2026, 10, 5, 0, 0, 0, 0, time.UTC), time.Date(2026, 11, 5, 0, 0, 0, 0, time.UTC)}
	rows := make([][]string, n)
	for i := range rows {
		blob := make([]byte, 100)
		for k := range blob {
			blob[k] = byte(rng.IntN(256))
		}
		ts := months[i%3].Add(time.Duration(rng.IntN(20*24*3600)) * time.Second)
		rows[i] = []string{ts.Format(time.RFC3339), hex.EncodeToString(blob)}
	}
	s := Schema{{"ts", TypeTimestamp}, {"blob", TypeString}}
	o := WriteOpts{PartitionAbove: 1 << 20, MaxFileBytes: 2 << 20, MinRowGroupRows: 1000, MaxRowGroupRows: 5000}
	files, err := WriteParquet(context.Background(), t.TempDir(), s, rows, o)
	if err != nil {
		t.Fatal(err)
	}
	var total int64
	perMonth := map[string]int{}
	for _, f := range files {
		folder, name, ok := strings.Cut(f.Path, "/")
		if !ok || !strings.HasPrefix(folder, "month=2026-") || !strings.HasPrefix(name, "part-") || !strings.HasSuffix(name, ".parquet") {
			t.Fatalf("path %s", f.Path)
		}
		st, err := os.Stat(f.TmpPath)
		if err != nil {
			t.Fatal(err)
		}
		if st.Size() != f.Bytes || f.Bytes > 2<<20 {
			t.Fatalf("%s: %d bytes, stat %d", f.Path, f.Bytes, st.Size())
		}
		month := strings.TrimPrefix(folder, "month=")
		if !strings.HasPrefix(f.Min["ts"].(string), month) || !strings.HasPrefix(f.Max["ts"].(string), month) {
			t.Fatalf("%s holds %v to %v", f.Path, f.Min["ts"], f.Max["ts"])
		}
		perMonth[folder]++
		total += f.Rows
	}
	if total != n || len(perMonth) != 3 {
		t.Fatalf("rows %d, months %v", total, perMonth)
	}
	for m, c := range perMonth {
		if c < 2 {
			t.Fatalf("%s did not roll to a second file", m)
		}
	}
}

func TestWriteParquetSortAndNulls(t *testing.T) {
	t.Parallel()
	s := Schema{{"name", TypeString}, {"when", TypeDate}}
	rows := [][]string{{"c", "2026-03-01"}, {"a", ""}, {"b", "2026-01-15"}, {"d", "oops"}}
	files, err := WriteParquet(context.Background(), t.TempDir(), s, rows, WriteOpts{})
	if err != nil {
		t.Fatal(err)
	}
	_, got := readAll(t, files[0], "name", "when")
	var names []string
	for _, r := range got {
		names = append(names, r[0].(string))
	}
	if !slices.Equal(names, []string{"b", "c", "a", "d"}) {
		t.Fatalf("order %v", names)
	}
	if got[0][1] != "2026-01-15" || got[2][1] != nil {
		t.Fatalf("values %v", got)
	}
	if _, err := WriteParquet(context.Background(), t.TempDir(), s, rows, WriteOpts{Sort: "nope"}); err == nil {
		t.Fatal("an unknown sort column must fail")
	}
	if _, err := WriteParquet(context.Background(), t.TempDir(), s, rows, WriteOpts{PartitionBy: "name"}); err == nil {
		t.Fatal("a text partition column must fail")
	}
	if files, err := WriteParquet(context.Background(), t.TempDir(), s, nil, WriteOpts{}); err != nil || len(files) != 0 {
		t.Fatalf("no rows: %v %v", files, err)
	}
}

func TestReadParquet(t *testing.T) {
	t.Parallel()
	s := Schema{{"i", TypeInt64}, {"f", TypeFloat64}, {"b", TypeBool}, {"d", TypeDate}, {"t", TypeTimestamp}, {"m", "decimal(5,2)"}, {"w", "decimal(18,3)"}, {"s", TypeString}}
	rows := [][]string{
		{"1", "1.5", "true", "2026-11-05", "2026-11-05T10:00:00Z", "-3.07", "12345.678", "x"},
		{"2", "", "FALSE", "", "2026-11-05T12:00:00+02:00", "100.5", "-0.001", ""},
		{"3", "2", "", "2026-11-06", "", "999.99", "0", "z"},
	}
	files, err := WriteParquet(context.Background(), t.TempDir(), s, rows, WriteOpts{Sort: "i"})
	if err != nil {
		t.Fatal(err)
	}
	_, got := readAll(t, files[0])
	want := [][]any{
		{int64(1), 1.5, true, "2026-11-05", "2026-11-05T10:00:00Z", "-3.07", "12345.678", "x"},
		{int64(2), nil, false, nil, "2026-11-05T10:00:00Z", "100.50", "-0.001", nil},
		{int64(3), 2.0, nil, "2026-11-06", nil, "999.99", "0.000", "z"},
	}
	if !reflect.DeepEqual(got, want) {
		t.Fatalf("got  %#v\nwant %#v", got, want)
	}
	raw, _ := os.ReadFile(files[0].TmpPath)
	sch, page, err := ReadParquet(context.Background(), bytes.NewReader(raw), int64(len(raw)), []string{"s", "i"}, 1, 5)
	if err != nil {
		t.Fatal(err)
	}
	if !reflect.DeepEqual(sch, Schema{{"s", TypeString}, {"i", TypeInt64}}) || !reflect.DeepEqual(page, [][]any{{nil, int64(2)}, {"z", int64(3)}}) {
		t.Fatalf("page %v %v", sch, page)
	}
	if _, _, err := ReadParquet(context.Background(), bytes.NewReader(raw), int64(len(raw)), []string{"nope"}, 0, 1); err == nil {
		t.Fatal("an unknown column must fail")
	}
	if _, _, err := ReadParquet(context.Background(), bytes.NewReader([]byte("not parquet")), 11, nil, 0, 1); err == nil {
		t.Fatal("bad bytes must fail")
	}
}

func TestInferSchema(t *testing.T) {
	t.Parallel()
	cols := []string{"a", "b", "c", "d", "e", "f", "g", "h", "i", "j"}
	rows := [][]string{
		{"1", "1.5", "true", "2026-11-05", "2026-11-05T10:00:00Z", "x", "", "007", "1", "12.50"},
		{"-2", "2", "False", "2026-11-06", "2026-11-05T10:00:01.5+02:00", "2", "", "1", "2", "3.1"},
		{"", "", "", "", "", "", "", "2", "x", "oops"},
	}
	declared := map[string]string{"j": "Decimal(18, 2)", "i": "int64"}
	s, warnings, err := InferSchema(cols, rows, declared)
	if err != nil {
		t.Fatal(err)
	}
	want := []ColumnType{TypeInt64, TypeFloat64, TypeBool, TypeDate, TypeTimestamp, TypeString, TypeString, TypeString, TypeInt64, "decimal(18,2)"}
	for i, c := range s {
		if c.Name != cols[i] || c.Type != want[i] {
			t.Errorf("column %s: %s, want %s", c.Name, c.Type, want[i])
		}
	}
	wantWarn := []string{"1 values in i are not int64", "1 values in j are not decimal(18,2)"}
	if !slices.Equal(warnings, wantWarn) {
		t.Errorf("warnings %v", warnings)
	}
	bad := []struct {
		name     string
		declared map[string]string
	}{
		{"unknown type", map[string]string{"a": "money"}},
		{"unknown column", map[string]string{"zz": "int64"}},
		{"wide decimal", map[string]string{"a": "decimal(38,2)"}},
		{"scale over precision", map[string]string{"a": "decimal(2,3)"}},
	}
	for _, c := range bad {
		_, _, err := InferSchema(cols, rows, c.declared)
		var inv *InvalidError
		if !errors.As(err, &inv) {
			t.Errorf("%s: %v", c.name, err)
		}
	}
	if _, _, err := InferSchema([]string{"a", "a"}, nil, nil); err == nil {
		t.Error("a duplicate column must fail")
	}
}

func TestInferSchemaSample(t *testing.T) {
	t.Parallel()
	rows := make([][]string, 12_000)
	for i := range rows {
		rows[i] = []string{fmt.Sprint(i)}
	}
	rows[11_000][0] = "late"
	s, warnings, err := InferSchema([]string{"n"}, rows, nil)
	if err != nil || s[0].Type != TypeInt64 {
		t.Fatalf("%v %v", s, err)
	}
	if !slices.Equal(warnings, []string{"1 values in n are not int64"}) {
		t.Fatalf("warnings %v", warnings)
	}
}

func TestDatasetIndexHead(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	build := func(t *testing.T, s Schema, rows [][]string) DatasetIndex {
		t.Helper()
		files, err := WriteParquet(ctx, t.TempDir(), s, rows, WriteOpts{})
		if err != nil {
			t.Fatal(err)
		}
		idx := DatasetIndex{V: IndexVersion, Version: 1, AsOf: time.Now().UTC(), Schema: s}
		for _, f := range files {
			idx.Rows += f.Rows
			idx.Files = append(idx.Files, f.IndexFile(strings.Repeat("a", 64)))
			raw, _ := os.ReadFile(f.TmpPath)
			_, head, err := ReadParquet(ctx, bytes.NewReader(raw), int64(len(raw)), nil, 0, HeadRows)
			if err != nil {
				t.Fatal(err)
			}
			if err := idx.SetHead(head); err != nil {
				t.Fatal(err)
			}
		}
		return idx
	}
	size := func(idx DatasetIndex) int {
		raw, err := json.Marshal(idx.Head)
		if err != nil {
			t.Fatal(err)
		}
		return len(raw)
	}

	narrow := make([][]string, 500)
	for i := range narrow {
		narrow[i] = []string{fmt.Sprint(i), "x"}
	}
	idx := build(t, Schema{{"id", TypeInt64}, {"v", TypeString}}, narrow)
	if len(idx.Head) != HeadRows || idx.Rows != 500 {
		t.Fatalf("head %d rows, index %d", len(idx.Head), idx.Rows)
	}
	f := idx.Files[0]
	if f.Min["id"] != int64(0) || f.Max["id"] != int64(499) || f.Min["v"] != "x" || f.Max["v"] != "x" {
		t.Fatalf("min %v max %v", f.Min, f.Max)
	}

	wide := make([][]string, 100)
	for i := range wide {
		wide[i] = []string{fmt.Sprint(i), strings.Repeat("w", 2000)}
	}
	idx = build(t, Schema{{"id", TypeInt64}, {"v", TypeString}}, wide)
	if len(idx.Head) == 0 || len(idx.Head) >= 100 || size(idx) > HeadBytes {
		t.Fatalf("head %d rows, %d bytes", len(idx.Head), size(idx))
	}
	idx = build(t, Schema{{"v", TypeString}}, [][]string{{strings.Repeat("w", 70_000)}})
	if len(idx.Head) != 0 {
		t.Fatalf("a row over the limit stays out of the head: %d", len(idx.Head))
	}
}

func openOut(t *testing.T, f FileOut) *parquet.File {
	t.Helper()
	raw, err := os.ReadFile(f.TmpPath)
	if err != nil {
		t.Fatal(err)
	}
	pf, err := parquet.OpenFile(bytes.NewReader(raw), int64(len(raw)))
	if err != nil {
		t.Fatal(err)
	}
	return pf
}

func readAll(t *testing.T, f FileOut, columns ...string) (Schema, [][]any) {
	t.Helper()
	raw, err := os.ReadFile(f.TmpPath)
	if err != nil {
		t.Fatal(err)
	}
	s, rows, err := ReadParquet(context.Background(), bytes.NewReader(raw), int64(len(raw)), columns, 0, 0)
	if err != nil {
		t.Fatal(err)
	}
	return s, rows
}

// TestContractDataset reads the dataset fixture in trebi-artifacts. Its files
// are the output of WriteParquet and its index is the P1b shape.
func TestContractDataset(t *testing.T) {
	t.Parallel()
	raw, err := fs.ReadFile(contract.FS(), "dataset/_dataset.json")
	if err != nil {
		t.Fatal(err)
	}
	var idx DatasetIndex
	if err := json.Unmarshal(raw, &idx); err != nil {
		t.Fatal(err)
	}
	if idx.V != IndexVersion || idx.Rows != 1200 || len(idx.Schema) != 9 || len(idx.Files) != 2 {
		t.Fatalf("index: v=%d rows=%d schema=%d files=%d", idx.V, idx.Rows, len(idx.Schema), len(idx.Files))
	}
	var total int64
	for _, f := range idx.Files {
		data, err := fs.ReadFile(contract.FS(), "dataset/"+f.Path)
		if err != nil {
			t.Fatal(err)
		}
		sum := sha256.Sum256(data)
		if hex.EncodeToString(sum[:]) != f.SHA256 || int64(len(data)) != f.Bytes {
			t.Fatalf("%s: digest or size differs from the index", f.Path)
		}
		schema, rows, err := ReadParquet(t.Context(), bytes.NewReader(data), int64(len(data)), nil, 0, 0)
		if err != nil {
			t.Fatalf("%s: %v", f.Path, err)
		}
		if !slices.Equal(schema, idx.Schema) {
			t.Fatalf("%s: schema %v, index %v", f.Path, schema, idx.Schema)
		}
		if int64(len(rows)) != f.Rows {
			t.Fatalf("%s: %d rows, index %d", f.Path, len(rows), f.Rows)
		}
		if f.Path == idx.Files[0].Path {
			got, _ := json.Marshal(rows[0])
			want, _ := json.Marshal(idx.Head[0])
			if string(got) != string(want) {
				t.Fatalf("first row %s, head %s", got, want)
			}
		}
		if id := rows[0][0]; id != f.Min["id"] {
			t.Fatalf("%s: first id %v, min %v", f.Path, id, f.Min["id"])
		}
		total += int64(len(rows))
	}
	if total != idx.Rows {
		t.Fatalf("files hold %d rows, index %d", total, idx.Rows)
	}
}
