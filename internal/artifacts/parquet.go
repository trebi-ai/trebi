package artifacts

import (
	"bufio"
	"cmp"
	"context"
	"errors"
	"fmt"
	"io"
	"math"
	"os"
	"reflect"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/oklog/ulid/v2"
	"github.com/parquet-go/parquet-go"
	"github.com/parquet-go/parquet-go/compress/snappy"
	"github.com/parquet-go/parquet-go/format"
)

// WriteOpts tunes WriteParquet. A zero field takes its default.
type WriteOpts struct {
	// Sort is the column that orders the rows. The default is the first date
	// or timestamp column.
	Sort string
	// PartitionBy is a date or timestamp column. The default is the sort
	// column when it is a date or timestamp.
	PartitionBy string
	// PartitionAbove is the size of one file above which the rows split by
	// month. The default is 64 MiB.
	PartitionAbove int64
	// MaxFileBytes is the size of one file at most. The default is 128 MiB.
	MaxFileBytes int64
	// MinRowGroupRows and MaxRowGroupRows bound the rows of a row group. The
	// defaults are 65,536 and 131,072.
	MinRowGroupRows, MaxRowGroupRows int
	// PageBytes is the size of one page before compression. The default is 1 MiB.
	PageBytes int
}

// FileOut is one finished file. The caller moves TmpPath into the blob store
// (Blobs.Adopt) and keeps Path in the index.
type FileOut struct {
	Path, TmpPath string
	Rows, Bytes   int64
	Min, Max      map[string]any
}

// IndexFile returns the index entry of f after its bytes have the hash sha.
func (f FileOut) IndexFile(sha string) IndexFile {
	return IndexFile{Path: f.Path, SHA256: sha, Rows: f.Rows, Bytes: f.Bytes, Min: f.Min, Max: f.Max}
}

const (
	inferRows          = 10_000
	maxDecimalWidth    = 18
	maxStatString      = 256
	maxDictionary      = 10_000
	defaultPartition   = 64 << 20
	defaultMinRowGroup = 65_536
	defaultMaxRowGroup = 131_072
	defaultPageBytes   = 1 << 20
	footerReserve      = 16 << 10
	columnMetaReserve  = 512
	writeBufferBytes   = 1 << 20
	unknownMonth       = "month=unknown"
)

var decimalRE = regexp.MustCompile(`^decimal\((\d+),\s*(\d+)\)$`)

func (o WriteOpts) withDefaults() WriteOpts {
	if o.PartitionAbove <= 0 {
		o.PartitionAbove = defaultPartition
	}
	if o.MaxFileBytes <= 0 {
		o.MaxFileBytes = MaxDataFileBytes
	}
	if o.MaxRowGroupRows <= 0 {
		o.MaxRowGroupRows = defaultMaxRowGroup
	}
	if o.MinRowGroupRows <= 0 {
		o.MinRowGroupRows = defaultMinRowGroup
	}
	o.MinRowGroupRows = min(o.MinRowGroupRows, o.MaxRowGroupRows)
	if o.PageBytes <= 0 {
		o.PageBytes = defaultPageBytes
	}
	return o
}

// InferSchema decides the type of each column. A declared type wins. Else the
// first 10,000 rows decide: the first of int64, float64, bool, date, and
// timestamp that fits each value, or string. A blank is null. A value that does
// not fit the type is null in the file, and the warnings say how many.
func InferSchema(columns []string, rows [][]string, declared map[string]string) (Schema, []string, error) {
	s, bad, err := inferSchema(columns, rows, declared)
	if err != nil {
		return nil, nil, err
	}
	return s, schemaWarnings(s, bad), nil
}

// WriteParquet writes the rows as Parquet files in dir. It sorts by o.Sort and
// writes one file. When that is above o.PartitionAbove, it writes again with
// one folder for each month of o.PartitionBy. It starts a new file at
// o.MaxFileBytes. A value that does not fit its column type is null.
func WriteParquet(ctx context.Context, dir string, s Schema, rows [][]string, o WriteOpts) ([]FileOut, error) {
	if err := checkSchema(s); err != nil {
		return nil, err
	}
	o = o.withDefaults()
	j := &parquetJob{dir: dir, schema: s, rows: rows, opts: o, enc: rowEncoder{schema: s}, sort: -1}
	if len(rows) == 0 {
		return nil, nil
	}
	if o.Sort != "" {
		if j.sort = schemaIndex(s, o.Sort); j.sort < 0 {
			return nil, invalid("sort", "is not a column: %s", o.Sort)
		}
	} else if j.sort = slices.IndexFunc(s, func(c Column) bool { return columnTimeLike(c.Type) }); j.sort < 0 {
		j.sort = -1
	}
	part := j.sort
	if o.PartitionBy != "" {
		if part = schemaIndex(s, o.PartitionBy); part < 0 {
			return nil, invalid("partition_by", "is not a column: %s", o.PartitionBy)
		}
	}
	if part >= 0 && !columnTimeLike(s[part].Type) {
		if o.PartitionBy != "" {
			return nil, invalid("partition_by", "needs a date or timestamp column")
		}
		part = -1
	}
	if err := os.MkdirAll(dir, 0o700); err != nil {
		return nil, err
	}
	j.pq = parquetSchemaOf(s, rows)

	order := j.sortedOrder()
	limit := int64(0)
	if part >= 0 {
		limit = o.PartitionAbove
	}
	out, err := j.stream(ctx, order, "", limit)
	if !errors.Is(err, errSplit) {
		return out, err
	}
	return j.writeMonths(ctx, part)
}

// ErrFileTooLarge is rows that do not fit in one file of MaxFileBytes.
var ErrFileTooLarge = errors.New("the data does not fit in one file")

// WriteParquetSorted writes one Parquet file in dir from rows that next gives in their order. next reports false at the end. It holds one row group in memory. A value that does not fit its column type is null. Errors: those of next, ErrFileTooLarge, the file error.
func WriteParquetSorted(ctx context.Context, dir string, s Schema, next func() ([]string, bool, error), o WriteOpts) (out FileOut, err error) { //nolint:gocyclo // one check for each step of the write
	if err := checkSchema(s); err != nil {
		return out, err
	}
	o = o.withDefaults()
	j := &parquetJob{dir: dir, schema: s, opts: o, enc: rowEncoder{schema: s}}
	if err := os.MkdirAll(dir, 0o700); err != nil {
		return out, err
	}
	var cur *fileSink
	defer func() {
		if err == nil {
			return
		}
		if cur != nil {
			cur.abort()
		}
		if out.TmpPath != "" {
			_ = os.Remove(out.TmpPath) // already failed
		}
		out = FileOut{}
	}()
	var group []int
	for more := true; more; {
		if err := ctx.Err(); err != nil {
			return out, err
		}
		j.rows, group = j.rows[:0], group[:0]
		for len(j.rows) < o.MaxRowGroupRows {
			row, ok, err := next()
			if err != nil {
				return out, err
			}
			if more = ok; !ok {
				break
			}
			group = append(group, len(j.rows))
			j.rows = append(j.rows, row)
		}
		if cur == nil {
			j.pq = parquetSchemaOf(s, j.rows)
			if cur, err = j.newSink(""); err != nil {
				return out, err
			}
		}
		if len(group) == 0 {
			continue
		}
		if err := cur.write(j, group); err != nil {
			return out, err
		}
		if cur.size() > o.MaxFileBytes {
			return out, ErrFileTooLarge
		}
	}
	sink := cur
	cur = nil // finish closes it
	if out, err = sink.finish(s); err == nil && out.Bytes > o.MaxFileBytes {
		err = ErrFileTooLarge
	}
	return out, err
}

// ReadParquet reads the columns (all when empty) of up to limit rows from
// offset. A limit of 0 or less reads to the end. A date and a timestamp are
// text, and a decimal is text with the full scale, as in the index.
func ReadParquet(ctx context.Context, r io.ReaderAt, size int64, columns []string, offset, limit int) (Schema, [][]any, error) {
	pf, err := parquet.OpenFile(r, size)
	if err != nil {
		return nil, nil, fmt.Errorf("open parquet: %w", err)
	}
	full, err := schemaOfFile(pf)
	if err != nil {
		return nil, nil, err
	}
	pick, out, err := projectSchema(full, columns)
	if err != nil {
		return nil, nil, err
	}
	total := int(pf.NumRows())
	offset = max(offset, 0)
	if limit <= 0 || offset+limit > total {
		limit = total - offset
	}
	if limit <= 0 {
		return out, [][]any{}, nil
	}
	rd := parquet.NewReader(pf)
	defer rd.Close()
	if err := rd.SeekToRow(int64(offset)); err != nil {
		return nil, nil, fmt.Errorf("seek parquet row: %w", err)
	}
	rows := make([][]any, 0, limit)
	buf := make([]parquet.Row, min(limit, 1024))
	for len(rows) < limit {
		if err := ctx.Err(); err != nil {
			return nil, nil, err
		}
		n, err := rd.ReadRows(buf[:min(len(buf), limit-len(rows))])
		for _, pr := range buf[:n] {
			rows = append(rows, decodeSchemaRow(full, pr, pick))
		}
		if errors.Is(err, io.EOF) {
			break
		}
		if err != nil {
			return nil, nil, fmt.Errorf("read parquet rows: %w", err)
		}
	}
	return out, rows, nil
}

// decimal returns the precision and scale of a decimal type.
func columnDecimal(t ColumnType) (p, s int, ok bool) {
	m := decimalRE.FindStringSubmatch(string(t))
	if m == nil {
		return 0, 0, false
	}
	p, _ = strconv.Atoi(m[1])
	s, _ = strconv.Atoi(m[2])
	return p, s, true
}

func columnTimeLike(t ColumnType) bool { return t == TypeDate || t == TypeTimestamp }

// cell is one typed value. Bool uses i as 0 or 1.
type cell struct {
	null bool
	i    int64
	f    float64
	s    string
}

// parse reads the text s as a value of type t. A blank is null. ok is false
// when s does not fit the type.
func parseCell(t ColumnType, s string) (c cell, ok bool) {
	if t == TypeString {
		if strings.TrimSpace(s) == "" {
			return cell{null: true}, true
		}
		return cell{s: s}, true
	}
	s = strings.TrimSpace(s)
	if s == "" {
		return cell{null: true}, true
	}
	switch t {
	case TypeInt64:
		v, err := strconv.ParseInt(s, 10, 64)
		return cell{i: v}, err == nil
	case TypeFloat64:
		v, err := strconv.ParseFloat(s, 64)
		return cell{f: v}, err == nil && !math.IsNaN(v) && !math.IsInf(v, 0)
	case TypeBool:
		switch strings.ToLower(s) {
		case "true":
			return cell{i: 1}, true
		case "false":
			return cell{}, true
		}
		return cell{}, false
	case TypeDate:
		d, err := time.Parse(time.DateOnly, s)
		return cell{i: d.Unix() / 86400}, err == nil
	case TypeTimestamp:
		d, err := time.Parse(time.RFC3339Nano, s)
		return cell{i: d.UnixMicro()}, err == nil
	}
	p, sc, isDec := columnDecimal(t)
	if !isDec {
		return cell{}, false
	}
	v, ok := parseDecimal(s, p, sc)
	return cell{i: v}, ok
}

// mismatches counts, for each column, the values that do not fit its type.
func schemaMismatches(s Schema, rows [][]string) []int {
	bad := make([]int, len(s))
	for i, c := range s {
		if c.Type == TypeString {
			continue
		}
		for _, r := range rows {
			if _, ok := parseCell(c.Type, rowCell(r, i)); !ok {
				bad[i]++
			}
		}
	}
	return bad
}

// warnings words the counts of mismatches.
func schemaWarnings(s Schema, bad []int) []string {
	var out []string
	for i, n := range bad {
		if n > 0 {
			out = append(out, fmt.Sprintf("%d values in %s are not %s", n, s[i].Name, s[i].Type))
		}
	}
	return out
}

// parseDecimal returns s as an integer that is scaled by 10^scale.
func parseDecimal(s string, precision, scale int) (int64, bool) {
	neg := strings.HasPrefix(s, "-")
	s = strings.TrimLeft(s, "+-")
	whole, frac, _ := strings.Cut(s, ".")
	if whole == "" && frac == "" {
		return 0, false
	}
	frac = strings.TrimRight(frac, "0")
	if len(frac) > scale {
		return 0, false
	}
	digits := whole + frac + strings.Repeat("0", scale-len(frac))
	digits = strings.TrimLeft(digits, "0")
	if len(digits) > precision {
		return 0, false
	}
	if digits == "" {
		return 0, true
	}
	v, err := strconv.ParseInt(digits, 10, 64)
	if err != nil {
		return 0, false
	}
	if neg {
		v = -v
	}
	return v, true
}

// value returns c in the form that JSON and the index use: dates and
// timestamps are text, decimals are text with the full scale.
func columnValue(t ColumnType, c cell) any {
	if c.null {
		return nil
	}
	switch t {
	case TypeString:
		return c.s
	case TypeInt64:
		return c.i
	case TypeFloat64:
		return c.f
	case TypeBool:
		return c.i == 1
	case TypeDate:
		return time.Unix(c.i*86400, 0).UTC().Format(time.DateOnly)
	case TypeTimestamp:
		return time.UnixMicro(c.i).UTC().Format(time.RFC3339Nano)
	}
	_, scale, _ := columnDecimal(t)
	return formatDecimal(c.i, scale)
}

func formatDecimal(v int64, scale int) string {
	sign := ""
	u := uint64(v)
	if v < 0 {
		sign = "-"
		u = -u
	}
	digits := strconv.FormatUint(u, 10)
	if scale == 0 {
		return sign + digits
	}
	if len(digits) <= scale {
		digits = strings.Repeat("0", scale-len(digits)+1) + digits
	}
	return sign + digits[:len(digits)-scale] + "." + digits[len(digits)-scale:]
}

// compare orders two cells of type t. A null sorts last.
func compareCells(t ColumnType, a, b cell) int {
	switch {
	case a.null && b.null:
		return 0
	case a.null:
		return 1
	case b.null:
		return -1
	}
	switch t {
	case TypeString:
		return strings.Compare(a.s, b.s)
	case TypeFloat64:
		return cmp.Compare(a.f, b.f)
	}
	return cmp.Compare(a.i, b.i)
}

// node returns the Parquet column. Every column is optional, because a blank
// is null.
func columnNode(t ColumnType, dictionary bool) parquet.Node {
	switch t {
	case TypeString:
		if dictionary {
			return parquet.Optional(parquet.Encoded(parquet.String(), &parquet.RLEDictionary))
		}
		return parquet.Optional(parquet.String())
	case TypeInt64:
		return parquet.Optional(parquet.Int(64))
	case TypeFloat64:
		return parquet.Optional(parquet.Leaf(parquet.DoubleType))
	case TypeBool:
		return parquet.Optional(parquet.Leaf(parquet.BooleanType))
	case TypeDate:
		return parquet.Optional(parquet.Date())
	case TypeTimestamp:
		return parquet.Optional(parquet.Timestamp(parquet.Microsecond))
	}
	p, s, _ := columnDecimal(t)
	if p <= 9 {
		return parquet.Optional(parquet.Decimal(s, p, parquet.Int32Type))
	}
	return parquet.Optional(parquet.Decimal(s, p, parquet.Int64Type))
}

// pqValue returns c as a Parquet value for column index col.
func columnParquetValue(t ColumnType, c cell, col int) parquet.Value {
	if c.null {
		return parquet.NullValue().Level(0, 0, col)
	}
	var v parquet.Value
	switch t {
	case TypeString:
		v = parquet.ByteArrayValue([]byte(c.s))
	case TypeFloat64:
		v = parquet.DoubleValue(c.f)
	case TypeBool:
		v = parquet.BooleanValue(c.i == 1)
	case TypeDate:
		v = parquet.Int32Value(int32(c.i))
	case TypeInt64, TypeTimestamp:
		v = parquet.Int64Value(c.i)
	default:
		if p, _, _ := columnDecimal(t); p <= 9 {
			v = parquet.Int32Value(int32(c.i))
		} else {
			v = parquet.Int64Value(c.i)
		}
	}
	return v.Level(0, 1, col)
}

// check returns the first problem of the schema.
func checkSchema(s Schema) error {
	if len(s) == 0 {
		return invalid("schema", "needs at least one column")
	}
	seen := map[string]bool{}
	for _, c := range s {
		if strings.TrimSpace(c.Name) == "" {
			return invalid("schema", "has a column with no name")
		}
		if seen[c.Name] {
			return invalid("schema", "has the column %s twice", c.Name)
		}
		seen[c.Name] = true
		if t, err := ParseColumnType(string(c.Type)); err != nil || t != c.Type {
			return invalid("schema."+c.Name, "has the unknown type %q", c.Type)
		}
	}
	return nil
}

// index returns the position of the column name, or -1.
func schemaIndex(s Schema, name string) int {
	return slices.IndexFunc(s, func(c Column) bool { return c.Name == name })
}

func rowCell(r []string, i int) string {
	if i < len(r) {
		return r[i]
	}
	return ""
}

func inferColumn(rows [][]string, col int) ColumnType {
	order := []ColumnType{TypeInt64, TypeFloat64, TypeBool, TypeDate, TypeTimestamp}
	for n, r := range rows {
		if n >= inferRows || len(order) == 0 {
			break
		}
		v := strings.TrimSpace(rowCell(r, col))
		if v == "" {
			continue
		}
		order = slices.DeleteFunc(order, func(t ColumnType) bool {
			if _, ok := parseCell(t, v); !ok {
				return true
			}
			// "007" is a code, not a number.
			return (t == TypeInt64 || t == TypeFloat64) && leadingZero(v)
		})
	}
	if len(order) == 0 {
		return TypeString
	}
	for _, r := range rows[:min(len(rows), inferRows)] {
		if strings.TrimSpace(rowCell(r, col)) != "" {
			return order[0]
		}
	}
	return TypeString
}

func leadingZero(v string) bool {
	v = strings.TrimLeft(v, "+-")
	return len(v) > 1 && v[0] == '0' && v[1] != '.' && v[1] != 'e' && v[1] != 'E'
}

// colStat tracks the smallest and largest value of one column in one file.
type colStat struct {
	has      bool
	min, max cell
}

func (c *colStat) add(t ColumnType, v cell) {
	if v.null {
		return
	}
	if !c.has {
		c.has, c.min, c.max = true, v, v
		return
	}
	if compareCells(t, v, c.min) < 0 {
		c.min = v
	}
	if compareCells(t, v, c.max) > 0 {
		c.max = v
	}
}

// rowEncoder turns text rows into Parquet rows.
type rowEncoder struct {
	schema Schema
}

func (e rowEncoder) row(src []string, stats []colStat) parquet.Row {
	out := make(parquet.Row, len(e.schema))
	for i, c := range e.schema {
		v, ok := parseCell(c.Type, rowCell(src, i))
		if !ok {
			v = cell{null: true}
		}
		stats[i].add(c.Type, v)
		out[i] = columnParquetValue(c.Type, v, i)
	}
	return out
}

// columnField is a leaf of the root group. The Parquet Group type sorts its
// fields by name, and the file has to keep the column order.
type columnField struct {
	parquet.Node
	name string
}

func (f columnField) Name() string                      { return f.name }
func (f columnField) Value(reflect.Value) reflect.Value { return reflect.Value{} }

type orderedGroup struct {
	parquet.Group
	fields []parquet.Field
}

func (g orderedGroup) Fields() []parquet.Field { return g.fields }

func parquetSchemaOf(s Schema, rows [][]string) *parquet.Schema {
	g := orderedGroup{Group: parquet.Group{}}
	for i, c := range s {
		node := columnNode(c.Type, c.Type == TypeString && fewDistinct(rows, i))
		g.Group[c.Name] = node
		g.fields = append(g.fields, columnField{Node: node, name: c.Name})
	}
	return parquet.NewSchema("trebi", g)
}

// fewDistinct tells if the strings of a column repeat enough for a dictionary.
func fewDistinct(rows [][]string, col int) bool {
	seen := map[string]struct{}{}
	for _, r := range rows {
		seen[rowCell(r, col)] = struct{}{}
		if len(seen) > maxDictionary {
			return false
		}
	}
	return len(seen)*2 <= len(rows)
}

// errSplit tells the single-file pass that the data is too big for one file
// and has to split by month.
var errSplit = errors.New("split by month")

// parquetJob is the state of one WriteParquet call.
type parquetJob struct {
	dir    string
	schema Schema
	rows   [][]string
	opts   WriteOpts
	pq     *parquet.Schema
	enc    rowEncoder
	sort   int // column index, or -1
}

// sortedOrder returns the row numbers in the order of the sort column.
func (j *parquetJob) sortedOrder() []int {
	order := make([]int, len(j.rows))
	for i := range order {
		order[i] = i
	}
	if j.sort < 0 {
		return order
	}
	keys := j.keys(j.sort)
	t := j.schema[j.sort].Type
	slices.SortStableFunc(order, func(a, b int) int { return compareCells(t, keys[a], keys[b]) })
	return order
}

func (j *parquetJob) keys(col int) []cell {
	keys := make([]cell, len(j.rows))
	t := j.schema[col].Type
	for i, r := range j.rows {
		c, ok := parseCell(t, rowCell(r, col))
		if !ok {
			c = cell{null: true}
		}
		keys[i] = c
	}
	return keys
}

// writeMonths writes one run of files for each month.
func (j *parquetJob) writeMonths(ctx context.Context, part int) ([]FileOut, error) {
	keys := j.keys(part)
	t := j.schema[part].Type
	months := make([]string, len(keys))
	for i, k := range keys {
		months[i] = monthFolder(t, k)
	}
	order := j.sortedOrder()
	slices.SortStableFunc(order, func(a, b int) int { return strings.Compare(months[a], months[b]) })
	var out []FileOut
	for start := 0; start < len(order); {
		end := start
		for end < len(order) && months[order[end]] == months[order[start]] {
			end++
		}
		files, err := j.stream(ctx, order[start:end], months[order[start]], 0)
		out = append(out, files...)
		if err != nil {
			removeFiles(out)
			return nil, err
		}
		start = end
	}
	return out, nil
}

func monthFolder(t ColumnType, c cell) string {
	if c.null {
		return unknownMonth
	}
	var d time.Time
	if t == TypeDate {
		d = time.Unix(c.i*86400, 0).UTC()
	} else {
		d = time.UnixMicro(c.i).UTC()
	}
	return "month=" + d.Format("2006-01")
}

func removeFiles(files []FileOut) {
	for _, f := range files {
		_ = os.Remove(f.TmpPath) // best effort
	}
}

// stream writes the rows in order as a run of files under prefix. A positive
// splitAbove makes it stop with errSplit when the run is bigger.
func (j *parquetJob) stream(ctx context.Context, order []int, prefix string, splitAbove int64) (files []FileOut, err error) {
	defer func() {
		if err != nil {
			removeFiles(files)
			files = nil
		}
	}()
	var cur *fileSink
	var total int64
	for next := 0; next < len(order); {
		if err := ctx.Err(); err != nil {
			if cur != nil {
				cur.abort()
			}
			return files, err
		}
		if cur == nil {
			if cur, err = j.newSink(prefix); err != nil {
				return files, err
			}
		}
		n, full := cur.room(j, order[next:])
		if full && cur.rows > 0 {
			f, err := cur.finish(j.schema)
			files = append(files, f)
			if err != nil {
				return files, err
			}
			total += f.Bytes
			cur = nil
			continue
		}
		if err := cur.write(j, order[next:next+n]); err != nil {
			cur.abort()
			return files, err
		}
		next += n
		if splitAbove > 0 && total+cur.size() > splitAbove {
			cur.abort()
			return files, errSplit
		}
	}
	if cur != nil {
		f, err := cur.finish(j.schema)
		files = append(files, f)
		if err != nil {
			return files, err
		}
	}
	return files, nil
}

// fileSink is one open file.
type fileSink struct {
	path   string
	tmp    *os.File
	buf    *bufio.Writer
	pw     *parquet.GenericWriter[any]
	rows   int64
	groups int
	stats  []colStat
}

func (j *parquetJob) newSink(prefix string) (*fileSink, error) {
	name := "part-" + strings.ToLower(ulid.Make().String()) + ".parquet"
	path := name
	if prefix != "" {
		path = prefix + "/" + name
	}
	tmp, err := os.CreateTemp(j.dir, "parquet-*.tmp")
	if err != nil {
		return nil, err
	}
	buf := bufio.NewWriterSize(tmp, writeBufferBytes)
	pw := parquet.NewGenericWriter[any](buf, j.pq,
		parquet.Compression(&snappy.Codec{}),
		parquet.PageBufferSize(j.opts.PageBytes),
		parquet.WriteBufferSize(0),
		parquet.MaxRowsPerRowGroup(int64(j.opts.MaxRowGroupRows)),
		parquet.DataPageStatistics(true),
		parquet.ColumnIndexSizeLimit(func([]string) int { return 64 }),
	)
	return &fileSink{path: path, tmp: tmp, buf: buf, pw: pw, stats: make([]colStat, len(j.schema))}, nil
}

// size is the number of bytes that the flushed row groups use.
func (f *fileSink) size() int64 { return f.pw.Size() }

// room returns how many rows the next row group holds. full is true when the
// file has no room for a group of at least the minimum size.
func (f *fileSink) room(j *parquetJob, rest []int) (n int, full bool) {
	n = min(len(rest), j.opts.MaxRowGroupRows)
	perRow := f.bytesPerRow(j, rest[:n])
	free := j.opts.MaxFileBytes - f.size() - footerReserve - int64(f.groups*len(j.schema)*columnMetaReserve)
	fit := int(float64(free) / perRow)
	if fit >= n {
		return n, false
	}
	if f.rows > 0 && fit < min(j.opts.MinRowGroupRows, len(rest)) {
		return 0, true
	}
	return max(fit, 1), false
}

// bytesPerRow is the size of one row in the file: the size that earlier groups
// used, or else the size of the text of the group, which bounds the encoded size.
func (f *fileSink) bytesPerRow(j *parquetJob, group []int) float64 {
	if f.rows > 0 {
		return max(float64(f.size())/float64(f.rows)*1.25, 1)
	}
	var raw int
	for _, i := range group[:min(len(group), 1000)] {
		for c := range j.schema {
			raw += len(rowCell(j.rows[i], c)) + 8
		}
	}
	return max(float64(raw)/float64(min(len(group), 1000))*1.1, 1)
}

func (f *fileSink) write(j *parquetJob, group []int) error {
	rows := make([]parquet.Row, len(group))
	for k, i := range group {
		rows[k] = j.enc.row(j.rows[i], f.stats)
	}
	if _, err := f.pw.WriteRows(rows); err != nil {
		return fmt.Errorf("write parquet rows: %w", err)
	}
	if err := f.pw.Flush(); err != nil {
		return fmt.Errorf("write parquet row group: %w", err)
	}
	f.rows += int64(len(group))
	f.groups++
	return nil
}

func (f *fileSink) abort() {
	_ = f.pw.Close()  // already failed
	_ = f.tmp.Close() // already failed
	_ = os.Remove(f.tmp.Name())
}

func (f *fileSink) finish(s Schema) (FileOut, error) {
	out := FileOut{Path: f.path, TmpPath: f.tmp.Name(), Rows: f.rows}
	err := f.pw.Close()
	if err == nil {
		err = f.buf.Flush()
	}
	if err == nil {
		err = f.tmp.Close()
	} else {
		_ = f.tmp.Close() // already failed
	}
	if err != nil {
		return out, fmt.Errorf("close parquet file: %w", err)
	}
	st, err := os.Stat(out.TmpPath)
	if err != nil {
		return out, err
	}
	out.Bytes = st.Size()
	out.Min, out.Max = map[string]any{}, map[string]any{}
	for i, st := range f.stats {
		if !st.has {
			continue
		}
		t := s[i].Type
		if t == TypeString && (len(st.min.s) > maxStatString || len(st.max.s) > maxStatString) {
			continue
		}
		out.Min[s[i].Name], out.Max[s[i].Name] = columnValue(t, st.min), columnValue(t, st.max)
	}
	return out, nil
}

// project returns the positions of the named columns (all when empty) and
// the schema of those columns.
func projectSchema(s Schema, names []string) (pick []int, out Schema, err error) {
	if len(names) == 0 {
		for i := range s {
			pick = append(pick, i)
		}
	}
	for _, name := range names {
		i := schemaIndex(s, name)
		if i < 0 {
			return nil, nil, invalid("columns", "has no column %s", name)
		}
		pick = append(pick, i)
	}
	for _, i := range pick {
		out = append(out, s[i])
	}
	return pick, out, nil
}

// decodeRow turns a Parquet row into the values of the columns in pick.
func decodeSchemaRow(s Schema, pr parquet.Row, pick []int) []any {
	vals := make([]parquet.Value, len(s))
	for _, v := range pr {
		vals[v.Column()] = v
	}
	row := make([]any, len(pick))
	for k, i := range pick {
		row[k] = columnFromParquet(s[i].Type, vals[i])
	}
	return row
}

// fromParquet is the inverse of pqValue, in the form of ColumnType.value.
func columnFromParquet(t ColumnType, v parquet.Value) any {
	if v.IsNull() {
		return nil
	}
	c := cell{}
	switch v.Kind() {
	case parquet.Boolean:
		if v.Boolean() {
			c.i = 1
		}
	case parquet.Int32:
		c.i = int64(v.Int32())
	case parquet.Int64:
		c.i = v.Int64()
	case parquet.Double:
		c.f = v.Double()
	case parquet.Float:
		c.f = float64(v.Float())
	default:
		c.s = string(v.ByteArray())
	}
	return columnValue(t, c)
}

// schemaOfFile reads the column types from the logical types of a file.
func schemaOfFile(pf *parquet.File) (Schema, error) {
	var s Schema
	for _, f := range pf.Schema().Fields() {
		if !f.Leaf() {
			return nil, fmt.Errorf("parquet column %s is nested", f.Name())
		}
		t, err := columnTypeOf(f.Type())
		if err != nil {
			return nil, fmt.Errorf("parquet column %s: %w", f.Name(), err)
		}
		s = append(s, Column{Name: f.Name(), Type: t})
	}
	return s, nil
}

func columnTypeOf(t parquet.Type) (ColumnType, error) {
	if lt := t.LogicalType(); lt != nil {
		switch v := lt.Value.(type) {
		case *format.DecimalType:
			if v.Precision > maxDecimalWidth {
				return "", fmt.Errorf("decimal(%d,%d) is too wide", v.Precision, v.Scale)
			}
			return ColumnType(fmt.Sprintf("decimal(%d,%d)", v.Precision, v.Scale)), nil
		case *format.DateType:
			return TypeDate, nil
		case *format.TimestampType:
			if _, ok := v.Unit.Value.(*format.MicroSeconds); !ok {
				return "", errors.New("only microsecond timestamps are supported")
			}
			return TypeTimestamp, nil
		case *format.StringType:
			return TypeString, nil
		}
	}
	switch t.Kind() {
	case parquet.Boolean:
		return TypeBool, nil
	case parquet.Int32, parquet.Int64:
		return TypeInt64, nil
	case parquet.Float, parquet.Double:
		return TypeFloat64, nil
	case parquet.ByteArray:
		return TypeString, nil
	}
	return "", fmt.Errorf("type %s is not supported", t)
}

// inferSchema is InferSchema with the count of bad values for each column.
func inferSchema(columns []string, rows [][]string, declared map[string]string) (Schema, []int, error) {
	for name := range declared {
		if !slices.Contains(columns, name) {
			return nil, nil, invalid("columns."+name, "is declared but the data has no such column")
		}
	}
	s := make(Schema, len(columns))
	for i, name := range columns {
		s[i].Name = name
		if d, ok := declared[name]; ok {
			t, err := ParseColumnType(d)
			if err != nil {
				return nil, nil, invalid("columns."+name, "%s", err.Error())
			}
			s[i].Type = t
			continue
		}
		s[i].Type = inferColumn(rows, i)
	}
	if err := checkSchema(s); err != nil {
		return nil, nil, err
	}
	return s, schemaMismatches(s, rows), nil
}
