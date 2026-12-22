package records

import (
	"cmp"
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"io/fs"
	"log/slog"
	"os"
	"slices"
	"strconv"
	"strings"
	"sync"
	"time"

	core "github.com/trebi-ai/trebi-artifacts"
)

// StepKind is the kind of one step of a plan.
type StepKind string

// The kinds of a step.
const (
	StepCreateType  StepKind = "create_type"
	StepAddField    StepKind = "add_field"
	StepAddIndex    StepKind = "add_index"
	StepFillDefault StepKind = "fill_default"
	StepRebuild     StepKind = "rebuild"
	StepRenameType  StepKind = "rename_type"
	StepRenameField StepKind = "rename_field"
	StepDropField   StepKind = "drop_field"
	StepDropType    StepKind = "drop_type"
)

// Step is one change of the tables. Text is the line for a person.
type Step struct {
	Kind              StepKind
	Type, Field, From string
	Text              string
}

// Plan is the difference between the applied types and the new ones. Destructive is true when a step is a rename or a drop.
type Plan struct {
	FromHash, ToHash string
	Steps            []Step
	Destructive      bool
}

// DriftError is a table that is not as the applied description says.
type DriftError struct{ Type, Message string }

// TableTakenError is a table of the app that has the name of a record type.
type TableTakenError struct{ Table string }

// RequiredError is a required field with no value in records that are there.
type RequiredError struct {
	Type, Field string
	Count       int64
}

// Migrator changes the tables of a record file. It is the only owner of their schema.
type Migrator struct {
	pool *Pool
	log  *slog.Logger
	mu   sync.Mutex // one migration at a time
}

// querier is a *sql.DB or a *sql.Tx.
type querier interface {
	QueryContext(ctx context.Context, query string, args ...any) (*sql.Rows, error)
	QueryRowContext(ctx context.Context, query string, args ...any) *sql.Row
}

// ErrDestructive is a plan with a rename or a drop that nobody allowed.
var ErrDestructive = errors.New("records: the change renames or deletes data, and a person did not allow it")

var metaTables = []string{ //nolint:gochecknoglobals // read-only statements
	`CREATE TABLE IF NOT EXISTS _trebi_schema (id INTEGER PRIMARY KEY, spec_json TEXT NOT NULL, hash TEXT NOT NULL, app_version INTEGER NOT NULL, updated_at TEXT NOT NULL) STRICT`,
	`CREATE TABLE IF NOT EXISTS _trebi_migrations (id INTEGER PRIMARY KEY, app_version INTEGER NOT NULL, from_hash TEXT NOT NULL, to_hash TEXT NOT NULL, steps_json TEXT NOT NULL, applied_at TEXT NOT NULL) STRICT`,
	`CREATE TABLE IF NOT EXISTS _trebi_changes (seq INTEGER PRIMARY KEY AUTOINCREMENT, type TEXT NOT NULL, id TEXT NOT NULL, action TEXT NOT NULL, revision INTEGER NOT NULL, at TEXT NOT NULL, owner TEXT) STRICT`,
}

// NewMigrator makes a migrator on the handles of p.
func NewMigrator(p *Pool) *Migrator {
	return &Migrator{pool: p, log: slog.Default().With("source", "apps")}
}

// Prepare makes a new file at path with the tables of s.
func Prepare(ctx context.Context, path string, s Spec) error {
	p := NewPool()
	defer p.CloseAll()
	_, err := NewMigrator(p).Apply(ctx, path, s, 0, "", false)
	return err
}

// NewPlan compares the applied types with the next ones. It gives a FieldError for each change that Trebi refuses.
func NewPlan(applied, next Spec) (Plan, []core.FieldError) {
	p := &planner{plan: Plan{FromHash: applied.Hash(), ToHash: next.Hash()}, renamed: map[string]string{}}
	for _, t := range next.Types() {
		if _, ok := applied.Type(t.Name); !ok && t.Was != "" {
			if _, ok := applied.Type(t.Was); ok {
				p.renamed[t.Was] = t.Name
				p.add(StepRenameType, t.Name, "", t.Was, "Rename the type "+t.Was+" to "+t.Name)
			}
		}
	}
	kept := map[string]bool{} // the applied types that stay
	for _, t := range next.types {
		if t.Remove {
			if _, ok := applied.Type(t.Name); ok {
				kept[t.Name] = true
				p.add(StepDropType, t.Name, "", "", "Delete the type "+t.Name+" and all its records")
			}
			continue
		}
		old, ok := applied.Type(t.Name)
		if !ok && p.renamed[t.Was] == t.Name {
			old, ok = applied.Type(t.Was)
		}
		if !ok {
			p.add(StepCreateType, t.Name, "", "", "Add the type "+t.Name)
			continue
		}
		kept[old.Name] = true
		p.changeType(old, t)
	}
	for _, t := range applied.Types() {
		if !kept[t.Name] {
			p.errs.add(rootField+"."+t.Name, "is gone; set remove to delete its records, or set was on its new name")
		}
	}
	return p.plan, p.errs
}

// planner builds one plan.
type planner struct {
	plan    Plan
	errs    faults
	renamed map[string]string // old type name to new
}

func (p *planner) add(kind StepKind, typ, field, from, text string) {
	p.plan.Steps = append(p.plan.Steps, Step{Kind: kind, Type: typ, Field: field, From: from, Text: text})
	if kind == StepRenameType || kind == StepRenameField || kind == StepDropField || kind == StepDropType {
		p.plan.Destructive = true
	}
}

// changeType plans the fields of a type that stays.
func (p *planner) changeType(old, t Type) { //nolint:gocyclo // one check for each kind of change
	at := rootField + "." + t.Name
	used, rebuild := map[string]bool{}, false
	if old.noOwner {
		p.add(StepAddField, t.Name, ownerColumn, "", "Add the owner to "+t.Name)
		p.add(StepFillDefault, t.Name, ownerColumn, "", "Give the records of "+t.Name+" an owner")
	}
	for _, f := range t.Fields {
		o, had := old.Field(f.Name)
		if !had && f.Was != "" {
			if o, had = old.Field(f.Was); had {
				p.add(StepRenameField, t.Name, f.Name, f.Was, "Rename the field "+f.Was+" of "+t.Name+" to "+f.Name)
			}
		}
		if !had {
			p.add(StepAddField, t.Name, f.Name, "", "Add the field "+f.Name+" to "+t.Name)
		} else {
			used[o.Name] = true
			if o.Type == FieldLink {
				if to, ok := p.renamed[o.To]; ok {
					o.To = to
				}
				rebuild = rebuild || o.OnRemove != f.OnRemove
			}
			if o.class() != f.class() {
				p.errs.add(at+".fields."+f.Name+".type", "cannot change from "+string(o.Type)+" to "+string(f.Type)+"; add a field with a new name")
				continue
			}
		}
		if f.Default != nil && (!had || (f.Required && !o.Required)) {
			p.add(StepFillDefault, t.Name, f.Name, "", "Fill the field "+f.Name+" of "+t.Name+" with its default")
		}
		if (f.Index || f.Type == FieldLink) && (!had || (!o.Index && o.Type != FieldLink)) {
			p.add(StepAddIndex, t.Name, f.Name, "", "Index the field "+f.Name+" of "+t.Name)
		}
	}
	for _, o := range old.Fields {
		switch {
		case used[o.Name]:
		case slices.Contains(t.Drop, o.Name):
			p.add(StepDropField, t.Name, o.Name, "", "Delete the field "+o.Name+" of "+t.Name+" and its data")
			rebuild = rebuild || o.Type == FieldLink
		default:
			p.errs.add(at+".fields."+o.Name, "is gone; list it in drop to delete its data, or set was on its new name")
		}
	}
	if rebuild {
		p.add(StepRebuild, t.Name, "", "", "Change the table of "+t.Name)
	}
}

// Applied reads the types that the file at path has, and the app version that made them. An absent file or table gives an empty spec and 0.
func (m *Migrator) Applied(ctx context.Context, path string) (Spec, int, error) {
	db, err := openRead(path)
	if db == nil || err != nil {
		return Spec{}, 0, err
	}
	defer db.Close()
	return applied(ctx, db)
}

// Check compares the tables of the file with its applied types. The error of a difference is a *DriftError.
func (m *Migrator) Check(ctx context.Context, path string) error {
	db, err := openRead(path)
	if db == nil || err != nil {
		return err
	}
	defer db.Close()
	s, _, err := applied(ctx, db)
	if err != nil {
		return err
	}
	return checkDrift(ctx, db, s)
}

// Mismatch is a type or a field of an old description that the tables do not hold. Field is empty for a type.
type Mismatch struct{ Type, Field, Message string }

// String is the line for a person.
func (m Mismatch) String() string {
	if m.Field == "" {
		return "The type " + m.Type + " " + m.Message
	}
	return "The field " + m.Field + " of " + m.Type + " " + m.Message
}

// RestoreFits lists what old names that the tables of applied do not hold in the same form. A column that old does not name passes: its code ignores it.
func RestoreFits(applied, old Spec) []Mismatch {
	var out []Mismatch
	for _, t := range old.Types() {
		have, ok := applied.Type(t.Name)
		if !ok {
			out = append(out, Mismatch{Type: t.Name, Message: "is not in the data"})
			continue
		}
		for _, f := range t.Fields {
			switch h, ok := have.Field(f.Name); {
			case !ok:
				out = append(out, Mismatch{t.Name, f.Name, "is not in the data"})
			case h.Type != f.Type || h.To != f.To:
				out = append(out, Mismatch{t.Name, f.Name, "is now " + string(h.Type) + ", and this version reads " + string(f.Type)})
			}
		}
	}
	return out
}

// WentBack reports whether the file had the description next before, and its tables still hold each field of it. Such a version runs on the tables as they are.
func (m *Migrator) WentBack(ctx context.Context, path string, next Spec) (bool, error) {
	db, err := openRead(path)
	if db == nil || err != nil {
		return false, err
	}
	defer db.Close()
	now, _, err := applied(ctx, db)
	if err != nil || now.Hash() == next.Hash() || len(RestoreFits(now, next)) > 0 {
		return false, err
	}
	found, err := names(ctx, db, `SELECT to_hash FROM _trebi_migrations WHERE to_hash=?`, next.Hash())
	return len(found) > 0, err
}

// Apply changes the tables of the file at path to next, in one transaction. owner gets the records that have no owner column yet. A destructive plan needs allowDestructive. The caller copies the file first. Errors: ErrDestructive, *SpecError, *DriftError, *TableTakenError, *RequiredError.
func (m *Migrator) Apply(ctx context.Context, path string, next Spec, appVersion int, owner string, allowDestructive bool) (Plan, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	old, _, err := m.Applied(ctx, path)
	if err != nil {
		return Plan{}, err
	}
	plan, errs := NewPlan(old, next)
	switch {
	case len(errs) > 0:
		return plan, &SpecError{Fields: errs}
	case plan.FromHash == plan.ToHash && len(plan.Steps) == 0:
		return plan, nil // also an app with no records: no file is made
	case plan.Destructive && !allowDestructive:
		return plan, ErrDestructive
	}
	db, err := m.pool.Open(ctx, path)
	if err != nil {
		return plan, err
	}
	conn, err := db.Conn(ctx)
	if err != nil {
		return plan, err
	}
	defer conn.Close()
	// A rebuild drops a table that links name. The pragma has no effect inside a transaction.
	if _, err := conn.ExecContext(ctx, `PRAGMA foreign_keys=OFF`); err != nil {
		return plan, err
	}
	defer func() { _, _ = conn.ExecContext(context.WithoutCancel(ctx), `PRAGMA foreign_keys=ON`) }()
	tx, err := conn.BeginTx(ctx, nil)
	if err != nil {
		return plan, err
	}
	defer func() { _ = tx.Rollback() }() // no effect after the commit
	if err := migrate(ctx, tx, old, next.live(), plan, appVersion, owner); err != nil {
		return plan, err
	}
	return plan, tx.Commit()
}

// Error names the type and the difference.
func (e *DriftError) Error() string {
	return "records: the table of " + e.Type + " changed outside Trebi: " + e.Message
}

// Error names the table.
func (e *TableTakenError) Error() string {
	return "records: the app has its own table " + e.Table + "; use another type name"
}

// Error names the field.
func (e *RequiredError) Error() string {
	return fmt.Sprintf("records: %d records of %s have no value for the required field %s; give the field a default", e.Count, e.Type, e.Field)
}

// class is the kind of stored value. A change between two classes would change the meaning of the data.
func (f Field) class() string {
	switch f.Type {
	case FieldMoney:
		return "money:" + strconv.Itoa(f.Scale())
	case FieldLink:
		return "link:" + f.To
	case FieldNumber, FieldDuration, FieldYesNo, FieldTags:
		return string(f.Type)
	}
	return "text"
}

func (f Field) sqlType() string {
	switch f.Type {
	case FieldNumber:
		return "REAL"
	case FieldMoney, FieldDuration, FieldYesNo:
		return "INTEGER"
	}
	return "TEXT"
}

func (f Field) column() string {
	def := quote(f.Name) + " " + f.sqlType()
	if f.Type != FieldLink {
		return def
	}
	action := "RESTRICT"
	if f.OnRemove == onRemoveClear {
		action = "SET NULL"
	}
	return def + " REFERENCES " + quote(f.To) + `("id") ON DELETE ` + action
}

// columns are the column names of the table of t, with their SQL types.
func (t Type) columns() map[string]string {
	out := map[string]string{"id": "TEXT", "revision": "INTEGER", "created_at": "TEXT", "updated_at": "TEXT"}
	if !t.noOwner {
		out[ownerColumn] = "TEXT"
	}
	for _, f := range t.Fields {
		out[f.Name] = f.sqlType()
	}
	return out
}

func (t Type) createTable(name string) string {
	cols := []string{`"id" TEXT NOT NULL PRIMARY KEY`, `"revision" INTEGER NOT NULL`, `"created_at" TEXT NOT NULL`, `"updated_at" TEXT NOT NULL`, `"owner" TEXT`}
	for _, f := range t.Fields {
		cols = append(cols, f.column())
	}
	return "CREATE TABLE " + quote(name) + " (" + strings.Join(cols, ", ") + ") STRICT"
}

// extras are the indexes and the change triggers of the table of t.
func (t Type) extras() []string {
	table := quote(t.Name)
	index := func(name, cols string) string {
		return "CREATE INDEX " + quote("_trebi_ix."+t.Name+"."+name) + " ON " + table + " (" + cols + ")"
	}
	out := []string{index("created_at", `"created_at"`)}
	for _, f := range t.Fields {
		if f.Index || f.Type == FieldLink {
			out = append(out, index(f.Name, quote(f.Name)))
		}
	}
	if t.Sort != defaultSort {
		var cols []string
		for _, k := range strings.Split(t.Sort, ",") {
			col := quote(strings.TrimPrefix(k, "-"))
			if strings.HasPrefix(k, "-") {
				col += " DESC"
			}
			cols = append(cols, col)
		}
		out = append(out, index("_sort", strings.Join(cols, ", ")))
	}
	feed := func(action, row, owner, cond string) string {
		return fmt.Sprintf(`INSERT INTO _trebi_changes (type, id, action, revision, at, owner) SELECT '%s', %s."id", '%s', %s."revision", strftime('%%Y-%%m-%%dT%%H:%%M:%%fZ','now'), %s."owner"%s; `,
			t.Name, row, action, row, owner, cond)
	}
	for _, tr := range [][3]string{{"INSERT", "added", "NEW"}, {"UPDATE", "changed", "NEW"}, {"DELETE", "removed", "OLD"}} {
		body := feed(tr[1], tr[2], tr[2], "")
		if tr[0] == "UPDATE" && t.Scope == ScopeEachPerson {
			// The old owner learns that the record left.
			body = feed(actionLeft, "NEW", "OLD", ` WHERE OLD."owner" IS NOT NEW."owner"`) + body
		}
		out = append(out, "CREATE TRIGGER "+quote("_trebi_tr."+t.Name+"."+tr[1])+" AFTER "+tr[0]+" ON "+table+" BEGIN "+body+"END")
	}
	return out
}

// Copy writes a consistent copy of the database at src to dst, with the rows of its WAL. dst must not exist.
func Copy(ctx context.Context, src, dst string) error {
	registerFold() // an index of a record table can need it
	db, err := openRead(src)
	if db == nil || err != nil {
		return cmp.Or(err, fs.ErrNotExist)
	}
	defer db.Close()
	_, err = db.ExecContext(ctx, `VACUUM INTO ?`, dst)
	return err
}

// migrate runs the steps of plan in tx. next has no migration steps.
func migrate(ctx context.Context, tx *sql.Tx, old, next Spec, plan Plan, appVersion int, owner string) error { //nolint:gocyclo,funlen // the parts of one transaction, in order
	exec := func(query string, args ...any) error {
		if _, err := tx.ExecContext(ctx, query, args...); err != nil {
			return fmt.Errorf("records migration: %w", err)
		}
		return nil
	}
	for _, q := range metaTables {
		if err := exec(q); err != nil {
			return err
		}
	}
	if err := checkDrift(ctx, tx, old); err != nil {
		return err
	}
	// A file from before the owner column has a feed without it.
	feed, err := names(ctx, tx, `SELECT name FROM pragma_table_info('_trebi_changes') WHERE name='owner'`)
	if err != nil {
		return err
	}
	if len(feed) == 0 {
		if err := exec(`ALTER TABLE _trebi_changes ADD COLUMN owner TEXT`); err != nil {
			return err
		}
	}
	// Each index and trigger is made again at the end: a rename or a drop then has nothing in its way.
	extras, err := names(ctx, tx, `SELECT type || ' ' || name FROM sqlite_master WHERE type IN ('index','trigger') AND substr(name,1,7)='_trebi_'`)
	if err != nil {
		return err
	}
	for _, e := range extras {
		kind, name, _ := strings.Cut(e, " ")
		if err := exec("DROP " + kind + " " + quote(name)); err != nil {
			return err
		}
	}
	rebuilt := map[string]bool{}
	for _, s := range plan.Steps {
		if s.Kind == StepRebuild {
			rebuilt[s.Type] = true
		}
	}
	// The order matters: a type gets its new name before its columns change.
	order := []StepKind{StepDropType, StepRenameType, StepRenameField, StepCreateType, StepAddField, StepFillDefault, StepDropField, StepRebuild}
	for _, kind := range order {
		for _, s := range plan.Steps {
			if s.Kind != kind || (kind == StepDropField && rebuilt[s.Type]) {
				continue
			}
			t, _ := next.Type(s.Type)
			if err := runStep(ctx, tx, s, t, owner); err != nil {
				return fmt.Errorf("records migration: %w", err)
			}
		}
	}
	if err := checkRequired(ctx, tx, old, next, plan); err != nil {
		return err
	}
	for _, t := range next.types {
		for _, q := range t.extras() {
			if err := exec(q); err != nil {
				return err
			}
		}
	}
	broken, err := names(ctx, tx, `SELECT "table" FROM pragma_foreign_key_check`)
	if err != nil {
		return err
	}
	if len(broken) > 0 {
		return fmt.Errorf("records migration: a record of %s names a record that is not there", broken[0])
	}
	spec, err := json.Marshal(next)
	if err != nil {
		return err
	}
	steps, err := json.Marshal(plan.Steps)
	if err != nil {
		return err
	}
	now := time.Now().UTC().Format(datetimeLayout)
	if err := exec(`INSERT INTO _trebi_schema (id, spec_json, hash, app_version, updated_at) VALUES (1,?,?,?,?)
		ON CONFLICT (id) DO UPDATE SET spec_json=excluded.spec_json, hash=excluded.hash, app_version=excluded.app_version, updated_at=excluded.updated_at`,
		string(spec), plan.ToHash, appVersion, now); err != nil {
		return err
	}
	return exec(`INSERT INTO _trebi_migrations (app_version, from_hash, to_hash, steps_json, applied_at) VALUES (?,?,?,?,?)`,
		appVersion, plan.FromHash, plan.ToHash, string(steps), now)
}

// runStep runs one step of a plan. t is the next form of its type.
func runStep(ctx context.Context, tx *sql.Tx, s Step, t Type, owner string) error { //nolint:gocyclo // one case for each kind of step
	table, f := quote(s.Type), Field{}
	if s.Field != "" {
		f, _ = t.Field(s.Field)
	}
	var queries []string
	var args []any
	switch s.Kind {
	case StepDropType:
		queries = []string{"DROP TABLE " + table}
	case StepRenameType:
		if err := checkFree(ctx, tx, s.Type); err != nil {
			return err
		}
		queries = []string{"ALTER TABLE " + quote(s.From) + " RENAME TO " + table}
	case StepRenameField:
		queries = []string{"ALTER TABLE " + table + " RENAME COLUMN " + quote(s.From) + " TO " + quote(s.Field)}
	case StepCreateType:
		if err := checkFree(ctx, tx, s.Type); err != nil {
			return err
		}
		queries = []string{t.createTable(s.Type)}
	case StepAddField:
		if s.Field == ownerColumn { // no field can have this name
			queries = []string{"ALTER TABLE " + table + " ADD COLUMN " + quote(ownerColumn) + " TEXT"}
			break
		}
		queries = []string{"ALTER TABLE " + table + " ADD COLUMN " + f.column()}
	case StepFillDefault:
		if s.Field == ownerColumn {
			queries, args = []string{"UPDATE " + table + " SET " + quote(ownerColumn) + "=NULLIF(?,'')"}, []any{owner}
			break
		}
		v, err := f.Store(f.Default)
		if err != nil {
			return err
		}
		queries, args = []string{"UPDATE " + table + " SET " + quote(s.Field) + "=? WHERE " + quote(s.Field) + " IS NULL"}, []any{v}
	case StepDropField:
		queries = []string{"ALTER TABLE " + table + " DROP COLUMN " + quote(s.Field)}
	case StepRebuild:
		cols := []string{`"id"`, `"revision"`, `"created_at"`, `"updated_at"`, `"owner"`}
		for _, f := range t.Fields {
			cols = append(cols, quote(f.Name))
		}
		list, tmp := strings.Join(cols, ", "), "_trebi_new_"+s.Type
		queries = []string{
			t.createTable(tmp),
			"INSERT INTO " + quote(tmp) + " (" + list + ") SELECT " + list + " FROM " + table,
			"DROP TABLE " + table,
			"ALTER TABLE " + quote(tmp) + " RENAME TO " + table,
		}
	}
	for _, q := range queries {
		if _, err := tx.ExecContext(ctx, q, args...); err != nil {
			return err
		}
	}
	return nil
}

// checkFree fails when the file holds a table or an index of the name.
func checkFree(ctx context.Context, q querier, name string) error {
	taken, err := names(ctx, q, `SELECT name FROM sqlite_master WHERE name=? COLLATE NOCASE`, name)
	if err == nil && len(taken) > 0 {
		return &TableTakenError{Table: taken[0]}
	}
	return err
}

// checkRequired fails when a field that is new or newly required has a record with no value.
func checkRequired(ctx context.Context, q querier, old, next Spec, plan Plan) error {
	was := map[string]string{} // new name to old name, of types and of type.field
	for _, s := range plan.Steps {
		switch s.Kind {
		case StepRenameType:
			was[s.Type] = s.From
		case StepRenameField:
			was[s.Type+"."+s.Field] = s.From
		}
	}
	for _, t := range next.types {
		name := t.Name
		if from, ok := was[t.Name]; ok {
			name = from
		}
		before, had := old.Type(name)
		if !had {
			continue
		}
		for _, f := range t.Fields {
			field := f.Name
			if from, ok := was[t.Name+"."+f.Name]; ok {
				field = from
			}
			if o, ok := before.Field(field); !f.Required || (ok && o.Required) {
				continue
			}
			var n int64
			if err := q.QueryRowContext(ctx, "SELECT COUNT(*) FROM "+quote(t.Name)+" WHERE "+quote(f.Name)+" IS NULL").Scan(&n); err != nil {
				return err
			}
			if n > 0 {
				return &RequiredError{Type: t.Name, Field: f.Name, Count: n}
			}
		}
	}
	return nil
}

func checkDrift(ctx context.Context, q querier, s Spec) error {
	for _, t := range s.types {
		have, err := names(ctx, q, `SELECT name || ' ' || type FROM pragma_table_info(?)`, t.Name)
		if err != nil {
			return err
		}
		if len(have) == 0 {
			return &DriftError{Type: t.Name, Message: "the table is gone"}
		}
		want := t.columns()
		for _, c := range have {
			name, typ, _ := strings.Cut(c, " ")
			if want[name] != typ {
				return &DriftError{Type: t.Name, Message: "the column " + name + " is new or has another kind"}
			}
			delete(want, name)
		}
		for name := range want {
			return &DriftError{Type: t.Name, Message: "the column " + name + " is gone"}
		}
	}
	return nil
}

func applied(ctx context.Context, q querier) (Spec, int, error) {
	found, err := names(ctx, q, `SELECT name FROM sqlite_master WHERE type='table' AND name='_trebi_schema'`)
	if err != nil || len(found) == 0 {
		return Spec{}, 0, err
	}
	var raw string
	var version int
	err = q.QueryRowContext(ctx, `SELECT spec_json, app_version FROM _trebi_schema WHERE id=1`).Scan(&raw, &version)
	if errors.Is(err, sql.ErrNoRows) {
		return Spec{}, 0, nil
	}
	if err != nil {
		return Spec{}, 0, err
	}
	s, errs := ParseSpec(json.RawMessage(raw))
	if len(errs) > 0 {
		return Spec{}, 0, fmt.Errorf("records: the applied description is not valid: %w", &SpecError{Fields: errs})
	}
	for i, t := range s.types {
		cols, err := names(ctx, q, `SELECT name FROM pragma_table_info(?)`, t.Name)
		if err != nil {
			return Spec{}, 0, err
		}
		s.types[i].noOwner = len(cols) > 0 && !slices.Contains(cols, ownerColumn)
	}
	return s, version, nil
}

// NeedsOwner reports a table from before the owner column.
func (s Spec) NeedsOwner() bool {
	return slices.ContainsFunc(s.types, func(t Type) bool { return t.noOwner })
}

// openRead opens the file for a read, and changes nothing in it. An absent file gives nil.
func openRead(path string) (*sql.DB, error) {
	if err := checkLinks(path); err != nil {
		return nil, err
	}
	if _, err := os.Stat(path); errors.Is(err, fs.ErrNotExist) {
		return nil, nil
	} else if err != nil {
		return nil, err
	}
	return sql.Open("sqlite", "file:"+path+"?mode=ro&_pragma=busy_timeout(5000)")
}

// names reads a result of one text column.
func names(ctx context.Context, q querier, query string, args ...any) ([]string, error) {
	rows, err := q.QueryContext(ctx, query, args...)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []string
	for rows.Next() {
		var s string
		if err := rows.Scan(&s); err != nil {
			return nil, err
		}
		out = append(out, s)
	}
	return out, rows.Err()
}

// quote quotes an identifier.
func quote(name string) string { return `"` + strings.ReplaceAll(name, `"`, `""`) + `"` }
