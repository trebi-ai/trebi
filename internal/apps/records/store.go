package records

import (
	"bytes"
	"cmp"
	"context"
	"crypto/sha256"
	"database/sql"
	"database/sql/driver"
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io/fs"
	"log/slog"
	"maps"
	"math"
	"net/http"
	"net/url"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/oklog/ulid/v2"
	"modernc.org/sqlite"

	core "github.com/trebi-ai/trebi-artifacts"
)

// Target is where the records of an app are: its file, its types, and the version that made the tables. Reader is who asks: each read and write of the Store follows it.
type Target struct {
	ArtifactID, Path string
	Spec             Spec
	AppVersion       int
	Reader           Reader
}

// Reader is who reads or writes the records. The zero value sees no record of an each_person type.
type Reader struct {
	Person       string
	Admin, Guest bool
	// Main owns a new record when Person is empty.
	Main string
	// People are the names that an owner and a person field take. Nil takes each name.
	People []string
}

// person gives the name of People that is name, in its own case.
func (r Reader) person(name string) (string, bool) {
	if r.People == nil {
		return name, true
	}
	i := slices.IndexFunc(r.People, func(p string) bool { return strings.EqualFold(p, name) })
	if i < 0 {
		return "", false
	}
	return r.People[i], true
}

// ScopeFilter is the WHERE clause of the records of t that r reads.
func ScopeFilter(t Type, r Reader) (where string, args []any, err error) {
	switch {
	case t.Scope == "" || t.Scope == ScopeShared:
		return "1", nil, nil
	case t.Scope != ScopeEachPerson:
		return "", nil, fmt.Errorf("records: the type %s has the unknown scope %q", t.Name, t.Scope)
	case r.Guest || (!r.Admin && r.Person == ""):
		return "0", nil, nil
	case r.Admin:
		return "1", nil, nil
	}
	// Backticks: SQLite reads a missing "name" as a text.
	return "`owner` = ?", []any{r.Person}, nil
}

// scoped adds the scope of r to a WHERE clause.
func (t Type) scoped(r Reader, where string, args []any) (string, []any, error) {
	own, more, err := ScopeFilter(t, r)
	if err != nil || own == "1" {
		return where, args, err
	}
	return "(" + where + ") AND " + own, append(slices.Clip(args), more...), nil
}

// Pool holds one handle for each record file.
type Pool struct {
	mu     sync.Mutex
	dbs    map[string]*pooled
	locked map[string]bool // folders that no Open passes
}

type pooled struct {
	db   *sql.DB
	used time.Time
}

// NewPool makes an empty pool.
func NewPool() *Pool {
	registerFold()
	return &Pool{dbs: map[string]*pooled{}, locked: map[string]bool{}}
}

// Open gives the handle of the file at path, and makes the file when it is absent.
func (p *Pool) Open(ctx context.Context, path string) (*sql.DB, error) {
	p.mu.Lock()
	defer p.mu.Unlock()
	for dir := range p.locked {
		if strings.HasPrefix(path, dir+string(filepath.Separator)) {
			return nil, errLocked
		}
	}
	// Each time: the folder can change while the handle is open.
	if err := checkLinks(path); err != nil {
		return nil, err
	}
	if h := p.dbs[path]; h != nil {
		h.used = time.Now()
		return h.db, nil
	}
	if err := os.MkdirAll(filepath.Dir(path), 0o700); err != nil {
		return nil, err
	}
	db, err := openFile(path, "_txlock=immediate&_pragma=busy_timeout(5000)&_pragma=synchronous(NORMAL)&_pragma=foreign_keys(1)", "PRAGMA journal_mode(WAL)")
	if err != nil {
		return nil, fmt.Errorf("open %s: %w", path, err)
	}
	db.SetMaxOpenConns(4)
	if err := db.PingContext(ctx); err != nil {
		_ = db.Close()
		return nil, fmt.Errorf("open %s: %w", path, err)
	}
	p.dbs[path] = &pooled{db: db, used: time.Now()}
	return db, nil
}

// Close closes the handle of path, or of each file under the folder path.
func (p *Pool) Close(path string) {
	p.closeIf(func(file string, _ *pooled) bool {
		return file == path || strings.HasPrefix(file, path+string(filepath.Separator))
	})
}

// Lock closes the handles of the files under the folder dir, and no Open there passes until unlock.
func (p *Pool) Lock(dir string) (unlock func()) {
	p.mu.Lock()
	p.locked[dir] = true
	p.mu.Unlock()
	p.Close(dir)
	return func() {
		p.mu.Lock()
		defer p.mu.Unlock()
		delete(p.locked, dir)
	}
}

// Replace closes the handle of path and runs swap, which can replace the file. No Open passes until swap ends.
func (p *Pool) Replace(path string, swap func() error) error {
	p.mu.Lock()
	defer p.mu.Unlock()
	if err := checkLinks(path); err != nil {
		return err
	}
	if h := p.dbs[path]; h != nil {
		_ = h.db.Close()
		delete(p.dbs, path)
	}
	return swap()
}

// CloseAll closes each handle.
func (p *Pool) CloseAll() {
	p.closeIf(func(string, *pooled) bool { return true })
}

// Sweep closes each handle that nothing opened for idle.
func (p *Pool) Sweep(idle time.Duration) {
	p.closeIf(func(_ string, h *pooled) bool { return time.Since(h.used) >= idle })
}

func (p *Pool) closeIf(match func(string, *pooled) bool) {
	p.mu.Lock()
	defer p.mu.Unlock()
	for file, h := range p.dbs {
		if match(file, h) {
			_ = h.db.Close()
			delete(p.dbs, file)
		}
	}
}

// handles gives the open handle of each file.
func (p *Pool) handles() map[string]*sql.DB {
	p.mu.Lock()
	defer p.mu.Unlock()
	out := make(map[string]*sql.DB, len(p.dbs))
	for file, h := range p.dbs {
		out[file] = h.db
	}
	return out
}

// Op is the test of a filter.
type Op string

// The ops of a filter.
const (
	OpEq       Op = "eq"
	OpNe       Op = "ne"
	OpLt       Op = "lt"
	OpLte      Op = "lte"
	OpGt       Op = "gt"
	OpGte      Op = "gte"
	OpIn       Op = "in"
	OpHas      Op = "has"
	OpContains Op = "contains"
	OpEmpty    Op = "empty"
)

// Cond is one filter. Value is a text form.
type Cond struct {
	Field string
	Op    Op
	Value string
}

// SortKey is one key of an order.
type SortKey struct {
	Field string
	Desc  bool
}

// Query is a list query. A zero Limit is the default.
type Query struct {
	Where  []Cond
	Q      string
	Sort   []SortKey
	Limit  int
	Cursor string
	Count  bool
	// Mine keeps the records of the reader only.
	Mine bool
}

// Bucket is one group field. Unit is "", day, week, month, or year.
type Bucket struct{ Field, Unit string }

// Measure is one total of a group: count, or sum, avg, min, or max of a field.
type Measure struct{ Func, Field string }

// AggQuery is an aggregate query. A zero Limit is the default.
type AggQuery struct {
	Where    []Cond
	Q        string
	Group    []Bucket
	Measures []Measure
	Limit    int
	Mine     bool
}

// QueryError is a query or a body that is not valid.
type QueryError struct{ Param, Message string }

// RevisionError is a write on a revision that is not the stored one.
type RevisionError struct{ Revision int64 }

// InUseError is a remove of a record that a block link names.
type InUseError struct {
	Type, Field string
	Count       int64
}

// Store reads and writes the records.
type Store struct {
	pool *Pool
	now  func() time.Time
}

// record is one row, by column name.
type record map[string]any

// cursor is the place after the last row of a page.
type cursor struct {
	Hash   string `json:"h"`
	Values []any  `json:"v"`
}

// MaxBody is the most bytes of the body of a write.
const MaxBody = 256 << 10

const (
	defaultLimit, maxLimit   = 50, 500
	defaultGroups, maxGroups = 500, 1000
	maxGroupFields           = 2
	maxMeasures              = 5
	anyRevision              = -1 // Put skips the check
	foldFunc                 = "trebi_fold"
)

// FilesSchema makes the table of the uploaded files. The files of an app write it, and a write of a record reads it.
const FilesSchema = `CREATE TABLE IF NOT EXISTS _trebi_files (path TEXT PRIMARY KEY, type TEXT NOT NULL, field TEXT NOT NULL, mime TEXT NOT NULL, size INTEGER NOT NULL, sha256 TEXT NOT NULL, width INTEGER, height INTEGER, name TEXT, "by" TEXT NOT NULL, created_at TEXT NOT NULL)`

// Errors of the store.
var (
	ErrNoType   = errors.New("no such record type")
	ErrNotFound = errors.New("no such record")
	ErrIDTaken  = errors.New("a record with this id is there")
	errLocked   = errors.New("records: Trebi restores the data of this app now")
	errLinked   = errors.New("records: the data file is a link, so Trebi does not open it")
)

var sqlOps = map[Op]string{OpEq: "=", OpNe: "IS NOT", OpLt: "<", OpLte: "<=", OpGt: ">", OpGte: ">="} //nolint:gochecknoglobals // read-only

// registerFold gives SQLite a lower case that knows each letter. A connection gets it when it opens.
var registerFold = sync.OnceFunc(func() { //nolint:gochecknoglobals // the driver takes a function one time
	sqlite.MustRegisterDeterministicScalarFunction(foldFunc, 1, func(_ *sqlite.FunctionContext, args []driver.Value) (driver.Value, error) {
		s, _ := args[0].(string)
		return strings.ToLower(s), nil
	})
})

// NewStore makes a store on the handles of p.
func NewStore(p *Pool) *Store { return &Store{pool: p, now: time.Now} }

// ParseQuery reads the query of a list.
func ParseQuery(v url.Values) (Query, error) {
	q := Query{Q: v.Get("q"), Cursor: v.Get("cursor")}
	var err error
	if q.Where, err = parseWhere(v); err != nil {
		return Query{}, err
	}
	if s := v.Get("sort"); s != "" {
		q.Sort = parseSort(s)
		if len(q.Sort) > maxSortKeys {
			return Query{}, &QueryError{"sort", fmt.Sprintf("takes at most %d keys", maxSortKeys)}
		}
	}
	if q.Limit, err = parseLimit(v, defaultLimit, maxLimit); err != nil {
		return Query{}, err
	}
	if q.Mine, err = parseOwner(v); err != nil {
		return Query{}, err
	}
	switch v.Get("count") {
	case "", "0":
	case "1":
		q.Count = true
	default:
		return Query{}, &QueryError{"count", "must be 1"}
	}
	return q, nil
}

// ParseAggQuery reads the query of an aggregate.
func ParseAggQuery(v url.Values) (AggQuery, error) {
	q := AggQuery{Q: v.Get("q")}
	var err error
	if q.Where, err = parseWhere(v); err != nil {
		return AggQuery{}, err
	}
	if q.Mine, err = parseOwner(v); err != nil {
		return AggQuery{}, err
	}
	for _, g := range v["group"] {
		field, unit, has := strings.Cut(g, ":")
		if has && !slices.Contains([]string{"day", "week", "month", "year"}, unit) {
			return AggQuery{}, &QueryError{"group", "takes day, week, month, or year after the field"}
		}
		q.Group = append(q.Group, Bucket{field, unit})
	}
	if len(q.Group) > maxGroupFields {
		return AggQuery{}, &QueryError{"group", fmt.Sprintf("takes at most %d fields", maxGroupFields)}
	}
	for _, m := range v["measure"] {
		fn, rest, _ := strings.Cut(m, "(")
		field, closed := strings.CutSuffix(rest, ")")
		if m != "count" && (!closed || field == "" || !slices.Contains([]string{"sum", "avg", "min", "max"}, fn)) {
			return AggQuery{}, &QueryError{"measure", fmt.Sprintf("%q is not count, sum(f), avg(f), min(f), or max(f)", m)}
		}
		q.Measures = append(q.Measures, Measure{fn, field})
	}
	if n := len(q.Measures); n == 0 || n > maxMeasures {
		return AggQuery{}, &QueryError{"measure", fmt.Sprintf("takes 1 to %d values", maxMeasures)}
	}
	if q.Limit, err = parseLimit(v, defaultGroups, maxGroups); err != nil {
		return AggQuery{}, err
	}
	return q, nil
}

// visible is the WHERE clause of a query for the reader of the target.
func (t Type) visible(r Reader, conds []Cond, search string, mine bool) (string, []any, error) {
	where, args, err := t.filter(conds, search)
	if err != nil {
		return "", nil, err
	}
	if mine {
		where, args = where+" AND `owner` = ?", append(args, r.Person)
	}
	return t.scoped(r, where, args)
}

// List gives one page of the records of a type. Errors: ErrNoType, *QueryError.
func (s *Store) List(ctx context.Context, t Target, typ string, q Query) (core.RecordPage, error) { //nolint:gocyclo // the order, the count, and the cursor of one page
	page := core.RecordPage{Items: []core.RecordItem{}}
	rt, db, err := s.open(ctx, t, typ)
	if err != nil {
		return page, err
	}
	where, args, err := rt.visible(t.Reader, q.Where, q.Q, q.Mine)
	if err != nil {
		return page, err
	}
	keys := q.Sort
	if len(keys) == 0 {
		keys = parseSort(rt.Sort)
	}
	if i := slices.IndexFunc(keys, func(k SortKey) bool { return k.Field == "id" }); i >= 0 {
		keys = keys[:i+1]
	} else {
		keys = append(slices.Clip(keys), SortKey{Field: "id"})
	}
	order := make([]string, len(keys))
	for i, k := range keys {
		if _, ok := rt.queryField(k.Field); !ok {
			return page, &QueryError{"sort", fmt.Sprintf("%q is not a field", k.Field)}
		}
		order[i] = quote(k.Field)
		if k.Desc {
			order[i] += " DESC"
		}
	}
	if q.Count {
		page.Total = new(int64)
		if err := db.QueryRowContext(ctx, "SELECT COUNT(*) FROM "+quote(rt.Name)+" WHERE "+where, args...).Scan(page.Total); err != nil {
			return page, err
		}
	}
	raw, err := json.Marshal([]any{rt.Name, q.Where, q.Q, keys, q.Mine})
	if err != nil {
		return page, err
	}
	sum := sha256.Sum256(raw)
	hash := hex.EncodeToString(sum[:8])
	if q.Cursor != "" {
		c, err := parseCursor(q.Cursor)
		if err != nil || c.Hash != hash || len(c.Values) != len(keys) {
			return page, &QueryError{"cursor", "is not a cursor of this query"}
		}
		after, more := seek(keys, c.Values)
		where, args = where+" AND "+after, append(args, more...)
	}
	limit := min(cmp.Or(q.Limit, defaultLimit), maxLimit)
	rows, err := rt.read(ctx, db, where+" ORDER BY "+strings.Join(order, ", ")+" LIMIT ?", append(args, limit+1)...)
	if err != nil {
		return page, err
	}
	if len(rows) > limit {
		rows = rows[:limit]
		c := cursor{Hash: hash}
		for _, k := range keys {
			c.Values = append(c.Values, rows[limit-1][k.Field])
		}
		raw, err := json.Marshal(c)
		if err != nil {
			return page, err
		}
		page.NextCursor = base64.RawURLEncoding.EncodeToString(raw)
	}
	for _, r := range rows {
		page.Items = append(page.Items, rt.item(r))
	}
	return page, nil
}

// Pages calls fn with each page of at most size records of a type, oldest first. Errors: ErrNoType, that of fn.
func (s *Store) Pages(ctx context.Context, t Target, typ string, size int, fn func([]core.RecordItem) error) error {
	keys := []SortKey{{Field: "created_at"}, {Field: "id"}}
	where, args := "1", []any{}
	for {
		rt, db, err := s.open(ctx, t, typ) // each time, so that the pool keeps the handle
		if err != nil {
			return err
		}
		cond, more, err := rt.scoped(t.Reader, where, args)
		if err != nil {
			return err
		}
		rows, err := rt.read(ctx, db, cond+` ORDER BY "created_at", "id" LIMIT ?`, append(slices.Clip(more), size)...)
		if err != nil || len(rows) == 0 {
			return err
		}
		items := make([]core.RecordItem, len(rows))
		for i, r := range rows {
			items[i] = rt.item(r)
		}
		if err := fn(items); err != nil || len(rows) < size {
			return err
		}
		last := rows[len(rows)-1]
		where, args = seek(keys, []any{last["created_at"], last["id"]})
	}
}

// Titles gives the title of each record of a type that ids names, by id. Errors: ErrNoType.
func (s *Store) Titles(ctx context.Context, t Target, typ string, ids []any) (map[string]string, error) {
	rt, db, err := s.open(ctx, t, typ)
	if err != nil {
		return nil, err
	}
	where, args, err := rt.scoped(t.Reader, `"id" IN (`+marks(len(ids))+`)`, ids)
	if err != nil {
		return nil, err
	}
	rows, err := rt.read(ctx, db, where, args...)
	out := map[string]string{}
	for _, r := range rows {
		item := rt.item(r)
		out[item.ID] = item.Title
	}
	return out, err
}

// Get gives one record. Errors: ErrNoType, ErrNotFound.
func (s *Store) Get(ctx context.Context, t Target, typ, id string) (core.RecordItem, error) {
	rt, db, err := s.open(ctx, t, typ)
	if err != nil {
		return core.RecordItem{}, err
	}
	r, err := rt.one(ctx, db, t.Reader, id)
	if err != nil {
		return core.RecordItem{}, err
	}
	return rt.item(r), nil
}

// SetPeople keeps the names of the people in the file at path, for the runtime packages. It writes only a change.
func (s *Store) SetPeople(ctx context.Context, path string, people []string, main string) error {
	db, err := s.pool.Open(ctx, path)
	if err != nil {
		return err
	}
	want, err := json.Marshal(append([]string{main}, people...))
	if err != nil {
		return err
	}
	// The first row is the main admin, or "".
	var have string
	if err := db.QueryRowContext(ctx, `SELECT names FROM _trebi_people WHERE id=1`).Scan(&have); err == nil && have == string(want) {
		return nil
	}
	if _, err := db.ExecContext(ctx, `CREATE TABLE IF NOT EXISTS _trebi_people (id INTEGER PRIMARY KEY, names TEXT NOT NULL) STRICT`); err != nil {
		return err
	}
	_, err = db.ExecContext(ctx, `INSERT OR REPLACE INTO _trebi_people (id, names) VALUES (1,?)`, string(want))
	return err
}

// Owner gives the owner of a record, or "". Errors: ErrNoType, ErrNotFound.
func (s *Store) Owner(ctx context.Context, t Target, typ, id string) (string, error) {
	rt, db, err := s.open(ctx, t, typ)
	if err != nil {
		return "", err
	}
	r, err := rt.one(ctx, db, t.Reader, id)
	if err != nil {
		return "", err
	}
	return r.text(ownerColumn), nil
}

// Names reports whether a record of typ has value in field: one that the reader sees, and one that it does not.
func (s *Store) Names(ctx context.Context, t Target, typ, field, value string) (seen, hidden bool, err error) {
	rt, db, err := s.open(ctx, t, typ)
	if err != nil {
		return false, false, err
	}
	if _, ok := rt.Field(field); !ok {
		return false, false, nil
	}
	where, args, err := rt.scoped(t.Reader, quote(field)+"=?", []any{value})
	if err != nil {
		return false, false, err
	}
	found, err := names(ctx, db, "SELECT id FROM "+quote(rt.Name)+" WHERE "+where, args...)
	if err == nil {
		hidden, err = rt.hidden(ctx, db, t.Reader, field, value)
	}
	return len(found) > 0, hidden, err
}

// Add makes a record. Errors: ErrNoType, *core.InvalidError, ErrIDTaken.
func (s *Store) Add(ctx context.Context, t Target, typ string, w core.RecordWrite) (core.RecordItem, error) {
	return s.write(ctx, t, typ, func(tx *sql.Tx, rt Type) (string, error) {
		return s.insert(ctx, tx, t, rt, w.ID, w.Fields)
	})
}

// Change merges the fields of w into a record. Errors: ErrNoType, ErrNotFound, *RevisionError, *core.InvalidError.
func (s *Store) Change(ctx context.Context, t Target, typ, id string, w core.RecordWrite) (core.RecordItem, error) {
	return s.write(ctx, t, typ, func(tx *sql.Tx, rt Type) (string, error) {
		old, err := rt.one(ctx, tx, t.Reader, id)
		if err != nil {
			return "", err
		}
		if err := old.expect(w.IfRevision); err != nil {
			return "", err
		}
		return id, s.update(ctx, tx, t, rt, old, w.Fields)
	})
}

// Put replaces all fields of a record, or adds it. ifRevision is the stored revision, 0 for a record that must not be there, or -1 for no check. Errors: ErrNoType, *RevisionError, *core.InvalidError.
func (s *Store) Put(ctx context.Context, t Target, typ, id string, fields map[string]json.RawMessage, ifRevision int64) (core.RecordItem, error) {
	return s.write(ctx, t, typ, func(tx *sql.Tx, rt Type) (string, error) {
		old, err := rt.one(ctx, tx, t.Reader, id)
		if err != nil && !errors.Is(err, ErrNotFound) {
			return "", err
		}
		revision, _ := old["revision"].(int64)
		if ifRevision != anyRevision && ifRevision != revision {
			return "", &RevisionError{revision}
		}
		if old == nil {
			return s.insert(ctx, tx, t, rt, id, fields)
		}
		all := maps.Clone(fields)
		if all == nil {
			all = map[string]json.RawMessage{}
		}
		for _, f := range rt.Fields {
			all[f.Name] = fields[f.Name]
		}
		if v, ok := fields[ownerColumn]; ok {
			all[ownerColumn] = v
		}
		return id, s.update(ctx, tx, t, rt, old, all)
	})
}

// Remove deletes a record, and clears the links with on_remove clear. Errors: ErrNoType, ErrNotFound, *RevisionError, *InUseError.
func (s *Store) Remove(ctx context.Context, t Target, typ, id string, ifRevision *int64) (core.RecordRemoved, error) {
	err := s.tx(ctx, t, typ, func(tx *sql.Tx, rt Type) error {
		old, err := rt.one(ctx, tx, t.Reader, id)
		if err != nil {
			return err
		}
		if err := old.expect(ifRevision); err != nil {
			return err
		}
		var clears []string
		for _, other := range t.Spec.Types() {
			for _, f := range other.Fields {
				if f.Type != FieldLink || f.To != rt.Name {
					continue
				}
				if f.OnRemove == onRemoveClear {
					// SET NULL of the table keeps the revision, so the store clears the link itself.
					clears = append(clears, "UPDATE "+quote(other.Name)+" SET "+quote(f.Name)+"=NULL, revision=revision+1, updated_at=? WHERE "+quote(f.Name)+"=?")
					continue
				}
				var n int64
				if err := tx.QueryRowContext(ctx, "SELECT COUNT(*) FROM "+quote(other.Name)+" WHERE "+quote(f.Name)+"=?", id).Scan(&n); err != nil {
					return err
				}
				if n > 0 {
					return &InUseError{Type: other.Name, Field: f.Name, Count: n}
				}
			}
		}
		for _, q := range clears {
			if _, err := tx.ExecContext(ctx, q, s.stamp(), id); err != nil {
				return err
			}
		}
		_, err = tx.ExecContext(ctx, "DELETE FROM "+quote(rt.Name)+` WHERE "id"=?`, id)
		return err
	})
	if err != nil {
		return core.RecordRemoved{}, err
	}
	return core.RecordRemoved{ID: id, Removed: true}, nil
}

// Aggregate gives the totals of the groups of a type. Errors: ErrNoType, *QueryError.
func (s *Store) Aggregate(ctx context.Context, t Target, typ string, q AggQuery) (core.RecordAggregate, error) { //nolint:gocyclo // the columns, then the rows
	out := core.RecordAggregate{Groups: []core.RecordGroup{}}
	rt, db, err := s.open(ctx, t, typ)
	if err != nil {
		return out, err
	}
	where, args, err := rt.visible(t.Reader, q.Where, q.Q, q.Mine)
	if err != nil {
		return out, err
	}
	var cols, by []string
	groups := make([]Field, len(q.Group))
	for i, g := range q.Group {
		if slices.ContainsFunc(q.Group[:i], func(b Bucket) bool { return b.Field == g.Field }) {
			return out, &QueryError{"group", fmt.Sprintf("has %q two times", g.Field)}
		}
		col, f, err := rt.group(g)
		if err != nil {
			return out, err
		}
		groups[i] = f
		cols, by = append(cols, col), append(by, strconv.Itoa(i+1))
	}
	measures := make([]Field, len(q.Measures))
	for i, m := range q.Measures {
		col, f, err := rt.measure(m)
		if err != nil {
			return out, err
		}
		measures[i] = f
		cols = append(cols, col)
	}
	query := "SELECT " + strings.Join(cols, ", ") + " FROM " + quote(rt.Name) + " WHERE " + where
	if len(by) > 0 {
		query += " GROUP BY " + strings.Join(by, ", ") + " ORDER BY " + strings.Join(by, ", ")
	}
	limit := min(cmp.Or(q.Limit, defaultGroups), maxGroups)
	rows, err := db.QueryContext(ctx, query+" LIMIT ?", append(args, limit+1)...)
	if err != nil {
		return out, err
	}
	defer rows.Close()
	vals := make([]any, len(cols))
	ptrs := make([]any, len(cols))
	for i := range vals {
		ptrs[i] = &vals[i]
	}
	for rows.Next() {
		if len(out.Groups) == limit {
			out.Truncated = true
			break
		}
		if err := rows.Scan(ptrs...); err != nil {
			return out, err
		}
		g := core.RecordGroup{Key: map[string]json.RawMessage{}, Values: map[string]json.RawMessage{}}
		for i, b := range q.Group {
			g.Key[b.Field] = groups[i].Wire(vals[i])
		}
		for i, m := range q.Measures {
			v, f, name := vals[len(groups)+i], measures[i], m.Func
			if m.Field != "" {
				name += "(" + m.Field + ")"
			}
			if n, ok := v.(float64); ok && m.Func == "avg" && f.Type == FieldMoney {
				v = n / math.Pow10(f.Scale())
			}
			g.Values[name] = f.Wire(v)
		}
		out.Groups = append(out.Groups, g)
	}
	return out, rows.Err()
}

// Counts gives the number of records of each type.
func (s *Store) Counts(ctx context.Context, t Target) (map[string]int64, error) {
	db, err := s.pool.Open(ctx, t.Path)
	if err != nil {
		return nil, err
	}
	out := map[string]int64{}
	for _, rt := range t.Spec.Types() {
		var n int64
		where, args, err := rt.scoped(t.Reader, "1", nil)
		if err != nil {
			return nil, err
		}
		if err := db.QueryRowContext(ctx, "SELECT COUNT(*) FROM "+quote(rt.Name)+" WHERE "+where, args...).Scan(&n); err != nil {
			return nil, err
		}
		out[rt.Name] = n
	}
	return out, nil
}

// ReadWrite reads the body of an add or a change. It is at most MaxBody bytes. Errors: *QueryError, *http.MaxBytesError.
func ReadWrite(w http.ResponseWriter, r *http.Request) (core.RecordWrite, error) {
	var body core.RecordWrite
	dec := json.NewDecoder(http.MaxBytesReader(w, r.Body, MaxBody))
	dec.DisallowUnknownFields()
	err := dec.Decode(&body)
	var large *http.MaxBytesError
	if err != nil && !errors.As(err, &large) {
		err = &QueryError{"body", "is not a record write: " + err.Error()}
	}
	return body, err
}

// ParseIfRevision reads if_revision of a remove. It is nil when the query has none.
func ParseIfRevision(v url.Values) (*int64, error) {
	s := v.Get("if_revision")
	if s == "" {
		return nil, nil
	}
	n, err := strconv.ParseInt(s, 10, 64)
	if err != nil {
		return nil, &QueryError{"if_revision", "must be a whole number"}
	}
	return &n, nil
}

// WriteError answers an error of the records with the codes of the records API.
func WriteError(w http.ResponseWriter, err error) {
	var query *QueryError
	var invalid *core.InvalidError
	var revision *RevisionError
	var used *InUseError
	var rate *core.RateLimitError
	var large *http.MaxBytesError
	status, code, msg := http.StatusInternalServerError, "internal", "Trebi could not use the data of this app."
	var details map[string]any
	switch {
	case errors.Is(err, ErrNoType), errors.Is(err, ErrNotFound):
		status, code = http.StatusNotFound, "not_found"
	case errors.As(err, &query):
		status, code, details = http.StatusBadRequest, "validation", map[string]any{"param": query.Param}
	case errors.As(err, &invalid):
		status, code, details = http.StatusUnprocessableEntity, core.CodeInvalid, map[string]any{"fields": invalid.Fields}
	case errors.As(err, &revision):
		status, code, details = http.StatusPreconditionFailed, core.CodeConflict, map[string]any{"revision": revision.Revision}
	case errors.Is(err, ErrIDTaken):
		status, code = http.StatusPreconditionFailed, core.CodeConflict
	case errors.As(err, &used):
		status, code, details = http.StatusConflict, core.CodeInUse, map[string]any{"type": used.Type, "field": used.Field, "count": used.Count}
	case errors.As(err, &rate):
		w.Header().Set("Retry-After", strconv.Itoa(int(rate.RetryAfter.Seconds())+1))
		status, code, details = http.StatusTooManyRequests, core.CodeRateLimited, map[string]any{"retry_after_ms": rate.RetryAfter.Milliseconds()}
	case errors.As(err, &large):
		status, code = http.StatusRequestEntityTooLarge, core.CodeTooLarge
	default:
		slog.Warn("app.records_failed", "source", "apps", "err", err)
	}
	if status != http.StatusInternalServerError {
		msg = err.Error()
	}
	body := map[string]any{"code": code, "message": msg}
	if details != nil {
		body["details"] = details
	}
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(status)
	_ = json.NewEncoder(w).Encode(map[string]any{"error": body}) // the client went away
}

// Error names the part and its fault.
func (e *QueryError) Error() string { return e.Param + ": " + e.Message }

// Error says that the record changed.
func (e *RevisionError) Error() string { return "the record changed since it was read" }

// Error names the records that hold the link.
func (e *InUseError) Error() string {
	return fmt.Sprintf("%d records of %s use this record in %s", e.Count, e.Type, e.Field)
}

// open gives the type of a name and the handle of the file.
func (s *Store) open(ctx context.Context, t Target, typ string) (Type, *sql.DB, error) {
	rt, ok := t.Spec.Type(typ)
	if !ok {
		return Type{}, nil, ErrNoType
	}
	db, err := s.pool.Open(ctx, t.Path)
	return rt, db, err
}

// tx runs fn in one transaction.
func (s *Store) tx(ctx context.Context, t Target, typ string, fn func(*sql.Tx, Type) error) error {
	rt, db, err := s.open(ctx, t, typ)
	if err != nil {
		return err
	}
	tx, err := db.BeginTx(ctx, nil)
	if err != nil {
		return err
	}
	defer func() { _ = tx.Rollback() }() // no effect after the commit
	if err := fn(tx, rt); err != nil {
		return err
	}
	return tx.Commit()
}

// write runs fn in one transaction, and gives the record that fn names.
func (s *Store) write(ctx context.Context, t Target, typ string, fn func(*sql.Tx, Type) (string, error)) (core.RecordItem, error) {
	var item core.RecordItem
	err := s.tx(ctx, t, typ, func(tx *sql.Tx, rt Type) error {
		id, err := fn(tx, rt)
		if err != nil {
			return err
		}
		// The writer sees its write, also when it gave the record away.
		r, err := rt.one(ctx, tx, Reader{Admin: true}, id)
		if err != nil {
			return err
		}
		item = rt.item(r)
		return nil
	})
	if err != nil {
		return core.RecordItem{}, err
	}
	return item, nil
}

func (s *Store) stamp() string { return s.now().UTC().Format(datetimeLayout) }

func (s *Store) insert(ctx context.Context, tx *sql.Tx, t Target, rt Type, id string, fields map[string]json.RawMessage) (string, error) { //nolint:gocyclo // the checks of one add
	owner, fields, given := splitOwner(fields)
	vals, errs := rt.values(fields)
	switch own := cmp.Or(t.Reader.Person, t.Reader.Main); {
	case !given:
		if own != "" {
			vals[ownerColumn] = own
		}
	default:
		name, ok := t.Reader.owner(owner)
		switch {
		case !ok:
			errs = append(errs, core.FieldError{Field: "fields." + ownerColumn, Message: "must be the name of a person of this workspace"})
		case !t.Reader.Admin && !strings.EqualFold(name, own):
			errs = append(errs, core.FieldError{Field: "fields." + ownerColumn, Message: "only an admin can add a record for another person"})
		default:
			vals[ownerColumn] = name
		}
	}
	defaults := record{}
	for _, f := range rt.Fields {
		if _, given := fields[f.Name]; !given && f.Default != nil {
			vals[f.Name], _ = f.Store(f.Default) // ParseSpec checked the default
			defaults[f.Name] = vals[f.Name]
		}
	}
	switch {
	case id == "":
		id = "rec_" + strings.ToLower(ulid.Make().String())
	case !recordIDRE.MatchString(id) || id == "aggregate" || id == "export":
		errs = append(errs, core.FieldError{Field: "id", Message: "is not a valid record id"})
	default:
		if _, err := rt.one(ctx, tx, Reader{Admin: true}, id); !errors.Is(err, ErrNotFound) {
			return "", cmp.Or(err, ErrIDTaken)
		}
	}
	if err := rt.check(ctx, tx, t, defaults, vals, vals, errs); err != nil {
		return "", err
	}
	now := s.stamp()
	cols, args := []string{`"id"`, `"revision"`, `"created_at"`, `"updated_at"`}, []any{id, 1, now, now}
	for name, v := range vals {
		cols, args = append(cols, quote(name)), append(args, v)
	}
	_, err := tx.ExecContext(ctx, "INSERT INTO "+quote(rt.Name)+" ("+strings.Join(cols, ", ")+") VALUES ("+marks(len(args))+")", args...)
	return id, err
}

func (s *Store) update(ctx context.Context, tx *sql.Tx, t Target, rt Type, old record, fields map[string]json.RawMessage) error {
	owner, fields, given := splitOwner(fields)
	vals, errs := rt.values(fields)
	if had := old.text(ownerColumn); given {
		name, ok := t.Reader.owner(owner)
		switch {
		case ok && strings.EqualFold(name, had):
		case !ok:
			errs = append(errs, core.FieldError{Field: "fields." + ownerColumn, Message: "must be the name of a person of this workspace"})
		case !t.Reader.Admin && (had == "" || !strings.EqualFold(had, t.Reader.Person)):
			errs = append(errs, core.FieldError{Field: "fields." + ownerColumn, Message: "only an admin or the owner of the record can change the owner"})
		default:
			vals[ownerColumn] = name
		}
	}
	merged := maps.Clone(old)
	maps.Copy(merged, vals)
	if err := rt.check(ctx, tx, t, old, vals, merged, errs); err != nil {
		return err
	}
	sets, args := []string{`"revision"="revision"+1`, `"updated_at"=?`}, []any{s.stamp()}
	for name, v := range vals {
		sets, args = append(sets, quote(name)+"=?"), append(args, v)
	}
	_, err := tx.ExecContext(ctx, "UPDATE "+quote(rt.Name)+" SET "+strings.Join(sets, ", ")+` WHERE "id"=?`, append(args, old["id"])...)
	return err
}

// splitOwner takes the owner out of the fields of a write. No field can have its name.
func splitOwner(fields map[string]json.RawMessage) (json.RawMessage, map[string]json.RawMessage, bool) {
	raw, ok := fields[ownerColumn]
	if !ok {
		return nil, fields, false
	}
	rest := maps.Clone(fields)
	delete(rest, ownerColumn)
	return raw, rest, true
}

// owner reads the new owner of a write: a person of People.
func (r Reader) owner(raw json.RawMessage) (string, bool) {
	var name string
	if json.Unmarshal(raw, &name) != nil || strings.TrimSpace(name) == "" {
		return "", false
	}
	return r.person(strings.TrimSpace(name))
}

func (r record) text(column string) string {
	s, _ := r[column].(string)
	return s
}

// values checks the given fields. It gives the value to store of each one that passes.
func (t Type) values(fields map[string]json.RawMessage) (record, []core.FieldError) {
	vals, errs := record{}, faults{}
	for _, name := range slices.Sorted(maps.Keys(fields)) {
		f, ok := t.Field(name)
		if !ok {
			errs.add("fields."+name, "is not a field of "+t.Name)
			continue
		}
		v, err := f.Store(fields[name])
		var bad *FieldValueError
		if errors.As(err, &bad) {
			errs.add("fields."+name, bad.Message)
			continue
		}
		vals[name] = v
	}
	return vals, errs
}

// check adds the faults of the required fields of a record as it will be, and of the links and the files that a write names. A file that the record had passes: a service can write one with no upload.
func (t Type) check(ctx context.Context, q querier, at0 Target, had, written, after record, errs faults) error { //nolint:funlen,gocyclo // one case for each rule
	for _, f := range t.Fields {
		at := "fields." + f.Name
		if slices.ContainsFunc(errs, func(e core.FieldError) bool { return e.Field == at }) {
			continue
		}
		if f.Required && after[f.Name] == nil {
			errs.add(at, "is required")
		}
		if id, ok := written[f.Name].(string); ok && f.Type == FieldLink {
			to, _ := at0.Spec.Type(f.To)
			where, args := `"id"=?`, []any{id}
			if had[f.Name] != written[f.Name] { // a link that stays needs no right
				var err error
				if where, args, err = to.scoped(at0.Reader, where, args); err != nil {
					return err
				}
			}
			found, err := names(ctx, q, "SELECT id FROM "+quote(f.To)+" WHERE "+where, args...)
			if err != nil {
				return err
			}
			if len(found) == 0 {
				errs.add(at, "no record has the id "+id)
			}
		}
		if name, ok := written[f.Name].(string); ok && f.Type == FieldPerson && had[f.Name] != written[f.Name] {
			if known, ok := at0.Reader.person(name); ok {
				written[f.Name] = known
			} else {
				errs.add(at, name+" is not a person of this workspace")
			}
		}
		if p, ok := written[f.Name].(string); ok && (f.Type == FieldImage || f.Type == FieldFile) && had[f.Name] != written[f.Name] {
			sent, err := t.uploaded(ctx, q, f.Name, p)
			if err != nil {
				return err
			}
			if sent {
				// A path of a record that the writer does not see stays with that record.
				if sent, err = t.hidden(ctx, q, at0.Reader, f.Name, p); err != nil {
					return err
				}
				sent = !sent
			}
			if !sent {
				errs.add(at, "is not a file of this field. Send the file first")
			}
		}
	}
	if len(errs) > 0 {
		return &core.InvalidError{Fields: errs}
	}
	return nil
}

// uploaded reports whether p is a file that was sent for this field.
func (t Type) uploaded(ctx context.Context, q querier, field, p string) (bool, error) {
	found, err := names(ctx, q, "SELECT name FROM sqlite_master WHERE name='_trebi_files'")
	if err != nil || len(found) == 0 {
		return false, err
	}
	found, err = names(ctx, q, "SELECT path FROM _trebi_files WHERE path=? AND type=? AND field=?", p, t.Name, field)
	return len(found) > 0, err
}

// hidden reports whether a record that r does not read holds value in column.
func (t Type) hidden(ctx context.Context, q querier, r Reader, column, value string) (bool, error) {
	own, args, err := ScopeFilter(t, r)
	if err != nil || own == "1" {
		return false, err
	}
	found, err := names(ctx, q, "SELECT id FROM "+quote(t.Name)+" WHERE "+quote(column)+"=? AND ("+own+") IS NOT 1", append([]any{value}, args...)...)
	return len(found) > 0, err
}

// read gives the rows of the table that match the end of a query.
func (t Type) read(ctx context.Context, q querier, tail string, args ...any) ([]record, error) {
	cols := []string{"id", "revision", "created_at", "updated_at", ownerColumn}
	for _, f := range t.Fields {
		cols = append(cols, f.Name)
	}
	quoted := make([]string, len(cols))
	for i, c := range cols {
		quoted[i] = quote(c)
	}
	rows, err := q.QueryContext(ctx, "SELECT "+strings.Join(quoted, ", ")+" FROM "+quote(t.Name)+" WHERE "+tail, args...)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []record
	vals, ptrs := make([]any, len(cols)), make([]any, len(cols))
	for i := range vals {
		ptrs[i] = &vals[i]
	}
	for rows.Next() {
		if err := rows.Scan(ptrs...); err != nil {
			return nil, err
		}
		r := record{}
		for i, c := range cols {
			r[c] = vals[i]
		}
		out = append(out, r)
	}
	return out, rows.Err()
}

func (t Type) one(ctx context.Context, q querier, r Reader, id string) (record, error) {
	where, args, err := t.scoped(r, `"id"=?`, []any{id})
	if err != nil {
		return nil, err
	}
	rows, err := t.read(ctx, q, where, args...)
	if err != nil {
		return nil, err
	}
	if len(rows) == 0 {
		return nil, ErrNotFound
	}
	return rows[0], nil
}

// item is a row in its wire form.
func (t Type) item(r record) core.RecordItem {
	out := core.RecordItem{Type: t.Name, Fields: map[string]json.RawMessage{}}
	out.ID, _ = r["id"].(string)
	out.Revision, _ = r["revision"].(int64)
	out.CreatedAt, _ = r["created_at"].(string)
	out.UpdatedAt, _ = r["updated_at"].(string)
	for _, f := range t.Fields {
		raw := f.Wire(r[f.Name])
		if !json.Valid(raw) { // another writer of the file put it there
			raw = json.RawMessage("null")
		}
		out.Fields[f.Name] = raw
	}
	if t.Scope == ScopeEachPerson { // no field has this name
		out.Fields[ownerColumn] = Field{Type: FieldPerson}.Wire(r[ownerColumn])
	}
	out.Title = out.ID
	if raw, ok := out.Fields[t.Title]; ok && !isNull(raw) {
		if json.Unmarshal(raw, &out.Title) != nil {
			out.Title = string(raw)
		}
	}
	return out
}

// group is the SQL of one group, and the field that gives its wire form.
func (t Type) group(g Bucket) (string, Field, error) {
	f, ok := t.queryField(g.Field)
	switch {
	case !ok || f.Type == FieldTags:
		return "", f, &QueryError{"group", fmt.Sprintf("cannot group by %q", g.Field)}
	case g.Unit != "" && f.Type != FieldDate && f.Type != FieldDatetime:
		return "", f, &QueryError{"group", fmt.Sprintf("%q is not a date", g.Field)}
	}
	col := quote(g.Field)
	day := "substr(" + col + ",1,10)"
	switch g.Unit {
	case "day":
		col = day
	case "week":
		col = "date(" + day + ",'-6 days','weekday 1')" // the Monday of the week
	case "month":
		col = "substr(" + col + ",1,7)"
	case "year":
		col = "substr(" + col + ",1,4)"
	}
	if g.Unit != "" {
		f = Field{Type: FieldText}
	}
	return col, f, nil
}

// measure is the SQL of one total, and the field that gives its wire form. A count has no field.
func (t Type) measure(m Measure) (string, Field, error) {
	if m.Func == "count" {
		return "COUNT(*)", Field{}, nil
	}
	f, ok := t.queryField(m.Field)
	sums := m.Func == "sum" || m.Func == "avg"
	if !ok || f.Type == FieldTags || (sums && f.Type != FieldNumber && f.Type != FieldMoney && f.Type != FieldDuration) {
		return "", f, &QueryError{"measure", fmt.Sprintf("cannot take %s of %q", m.Func, m.Field)}
	}
	return strings.ToUpper(m.Func) + "(" + quote(m.Field) + ")", f, nil
}

// queryField gives a field that a query can name. No other name goes into SQL.
func (t Type) queryField(name string) (Field, bool) {
	switch name {
	case "id":
		return Field{Name: name, Type: FieldText}, true
	case ownerColumn:
		return Field{Name: name, Type: FieldPerson}, true
	case "created_at", "updated_at":
		return Field{Name: name, Type: FieldDatetime}, true
	}
	return t.Field(name)
}

// CheckCond checks one filter against the fields of the type. Errors: *QueryError.
func (t Type) CheckCond(c Cond) error {
	_, _, err := t.filter([]Cond{c}, "")
	return err
}

// filter is the WHERE clause of the filters and the search text.
func (t Type) filter(where []Cond, search string) (string, []any, error) {
	parts, args := []string{"1"}, []any{}
	for _, c := range where {
		f, ok := t.queryField(c.Field)
		if !ok {
			return "", nil, &QueryError{"where", fmt.Sprintf("%q is not a field", c.Field)}
		}
		part, more, err := f.filter(c.Op, c.Value)
		if err != nil {
			return "", nil, &QueryError{"where", c.Field + ": " + err.Error()}
		}
		parts, args = append(parts, part), append(args, more...)
	}
	if search != "" {
		any := []string{"0"}
		for _, f := range t.Fields {
			if f.Type == FieldText || f.Type == FieldLongText {
				any = append(any, "instr("+foldFunc+"("+quote(f.Name)+"),?)>0")
				args = append(args, strings.ToLower(search))
			}
		}
		parts = append(parts, "("+strings.Join(any, " OR ")+")")
	}
	return strings.Join(parts, " AND "), args, nil
}

// filter is the SQL of one filter on the field.
func (f Field) filter(op Op, value string) (string, []any, error) { //nolint:gocyclo // one case for each kind of op
	col, tags, text := quote(f.Name), f.Type == FieldTags, f.Type == FieldText || f.Type == FieldLongText
	switch {
	case op == OpEmpty && value == "true":
		return col + " IS NULL", nil, nil
	case op == OpEmpty && value == "false":
		return col + " IS NOT NULL", nil, nil
	case op == OpEmpty:
		return "", nil, errors.New("empty takes true or false")
	case op == OpHas && tags:
		return "EXISTS (SELECT 1 FROM json_each(" + col + ") WHERE value=?)", []any{value}, nil
	case op == OpContains && text:
		return "instr(" + foldFunc + "(" + col + "),?)>0", []any{strings.ToLower(value)}, nil
	case tags || (op != OpIn && sqlOps[op] == ""):
		return "", nil, fmt.Errorf("%s does not work on a %s field", op, f.Type)
	}
	values := []string{value}
	if op == OpIn {
		values = strings.Split(value, "|")
	}
	args := make([]any, len(values))
	for i, s := range values {
		v, err := f.operand(s)
		if err != nil {
			return "", nil, err
		}
		args[i] = v
	}
	if op == OpIn {
		return col + " IN (" + marks(len(args)) + ")", args, nil
	}
	return col + " " + sqlOps[op] + " ?", args, nil
}

// operand is a filter value in its stored form. The limits of a write do not apply: a record can hold an old value.
func (f Field) operand(s string) (any, error) {
	switch f.Type {
	case FieldNumber, FieldMoney, FieldDuration, FieldDate, FieldDatetime, FieldYesNo:
	default:
		return s, nil
	}
	f.Min, f.Max, f.Decimals = nil, nil, nil
	raw, err := json.Marshal(s)
	if err != nil {
		return nil, err
	}
	v, err := f.Store(raw)
	var bad *FieldValueError
	if errors.As(err, &bad) {
		return nil, errors.New(bad.Message)
	}
	return v, err
}

func (r record) expect(revision *int64) error {
	if have, _ := r["revision"].(int64); revision != nil && *revision != have {
		return &RevisionError{have}
	}
	return nil
}

// seek is the clause of the rows after the values of a cursor. SQLite puts no value first in an ascending order.
func seek(keys []SortKey, values []any) (string, []any) {
	ors, args := []string{"0"}, []any{}
	for i, k := range keys {
		if k.Desc && values[i] == nil {
			continue // nothing comes after no value
		}
		ands := []string{}
		for j, prev := range keys[:i] {
			ands, args = append(ands, quote(prev.Field)+" IS ?"), append(args, values[j])
		}
		col := quote(k.Field)
		switch {
		case values[i] == nil:
			ands = append(ands, col+" IS NOT NULL")
		case k.Desc:
			ands, args = append(ands, "("+col+" < ? OR "+col+" IS NULL)"), append(args, values[i])
		default:
			ands, args = append(ands, col+" > ?"), append(args, values[i])
		}
		ors = append(ors, "("+strings.Join(ands, " AND ")+")")
	}
	return "(" + strings.Join(ors, " OR ") + ")", args
}

func parseCursor(s string) (cursor, error) {
	var c cursor
	raw, err := base64.RawURLEncoding.DecodeString(s)
	if err != nil {
		return c, err
	}
	dec := json.NewDecoder(bytes.NewReader(raw))
	dec.UseNumber()
	if err := dec.Decode(&c); err != nil {
		return c, err
	}
	for i, v := range c.Values {
		switch x := v.(type) {
		case nil, string:
		case json.Number:
			if n, err := x.Int64(); err == nil {
				c.Values[i] = n
			} else if c.Values[i], err = x.Float64(); err != nil {
				return c, err
			}
		default:
			return c, errors.New("not a value")
		}
	}
	return c, nil
}

func parseWhere(v url.Values) ([]Cond, error) {
	var out []Cond
	for _, w := range v["where"] {
		field, rest, _ := strings.Cut(w, ":")
		op, value, ok := strings.Cut(rest, ":")
		if _, known := sqlOps[Op(op)]; !ok || (!known && !slices.Contains([]Op{OpIn, OpHas, OpContains, OpEmpty}, Op(op))) {
			return nil, &QueryError{"where", fmt.Sprintf("%q is not field:op:value", w)}
		}
		out = append(out, Cond{field, Op(op), value})
	}
	return out, nil
}

func parseSort(s string) []SortKey {
	var out []SortKey
	for _, k := range strings.Split(s, ",") {
		field, desc := strings.CutPrefix(k, "-")
		out = append(out, SortKey{field, desc})
	}
	return out
}

func parseLimit(v url.Values, def, most int) (int, error) {
	s := v.Get("limit")
	if s == "" {
		return def, nil
	}
	n, err := strconv.Atoi(s)
	if err != nil || n < 1 || n > most {
		return 0, &QueryError{"limit", fmt.Sprintf("must be from 1 to %d", most)}
	}
	return n, nil
}

// marks is n placeholders.
func marks(n int) string { return strings.TrimSuffix(strings.Repeat("?,", n), ",") }

// checkLinks refuses a link at path and at the files that SQLite keeps next to it. The service of an app writes the data folder, so a link could make Trebi change another file.
func checkLinks(path string) error {
	for _, suffix := range []string{"", "-wal", "-shm", "-journal"} {
		switch fi, err := os.Lstat(path + suffix); {
		case errors.Is(err, fs.ErrNotExist):
		case err != nil:
			return err
		case !fi.Mode().IsRegular():
			return fmt.Errorf("%w: %s", errLinked, filepath.Base(path+suffix))
		}
	}
	return nil
}

// recordFile connects to the file of one app. SQLite follows a link that appears after checkLinks, so each connection checks the file that SQLite opened.
type recordFile struct {
	driver     driver.Driver
	dsn, first string
	want       string // the file with no link in its data folder
}

// openFile is sql.Open for a record file. first runs on a connection after the check.
func openFile(path, query, first string) (*sql.DB, error) {
	dir, err := filepath.Abs(filepath.Dir(path))
	if err != nil {
		return nil, err
	}
	app, err := filepath.EvalSymlinks(filepath.Dir(dir))
	if err != nil {
		return nil, err
	}
	registered, err := sql.Open("sqlite", "")
	if err != nil {
		return nil, err
	}
	defer registered.Close()
	return sql.OpenDB(recordFile{driver: registered.Driver(), dsn: "file:" + path + "?" + query, first: first,
		want: filepath.Join(app, filepath.Base(dir), filepath.Base(path))}), nil
}

func (f recordFile) Driver() driver.Driver { return f.driver }

func (f recordFile) Connect(ctx context.Context) (driver.Conn, error) {
	conn, err := f.driver.Open(f.dsn)
	if err != nil {
		return nil, err
	}
	if err := f.check(ctx, conn); err != nil {
		_ = conn.Close()
		return nil, err
	}
	return conn, nil
}

func (f recordFile) check(ctx context.Context, conn driver.Conn) error {
	rows, err := conn.(driver.QueryerContext).QueryContext(ctx, "PRAGMA database_list", nil)
	if err != nil {
		return err
	}
	defer rows.Close()
	main := make([]driver.Value, len(rows.Columns())) // seq, name, file
	if err := rows.Next(main); err != nil {
		return err
	}
	if main[2] != f.want {
		return fmt.Errorf("%w: %s", errLinked, filepath.Base(f.want))
	}
	if f.first == "" {
		return nil
	}
	_, err = conn.(driver.ExecerContext).ExecContext(ctx, f.first, nil)
	return err
}

// parseOwner reads owner=me|all.
func parseOwner(v url.Values) (bool, error) {
	switch v.Get("owner") {
	case "", "all":
		return false, nil
	case "me":
		return true, nil
	}
	return false, &QueryError{"owner", "must be me or all"}
}
