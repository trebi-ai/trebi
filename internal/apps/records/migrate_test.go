package records

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"testing"
)

const (
	carV1 = `{"car":{"fields":{"name":{"type":"text"},"plate":{"type":"text"}}},
		"service":{"sort":"-done_on","fields":{"car":{"type":"link","to":"car"},"done_on":{"type":"date"}}}}`
	insertCar     = `INSERT INTO car (id, revision, created_at, updated_at, name, plate) VALUES ('c1', 1, 't', 't', 'Civic', 'ABC')`
	insertService = `INSERT INTO service (id, revision, created_at, updated_at, car) VALUES ('s1', 1, 't', 't', 'c1')`
)

func TestNewPlan(t *testing.T) {
	t.Parallel()
	applied := spec(t, carV1)
	const service = `"service":{"sort":"-done_on","fields":{"car":{"type":"link","to":"car"},"done_on":{"type":"date"}}}`
	for name, c := range map[string]struct {
		next  string
		steps []StepKind
		field string // the field of the refusal
		loses bool
	}{
		"same": {next: carV1},
		"new type and field": {
			next:  `{"car":{"fields":{"name":{"type":"text"},"plate":{"type":"long_text"},"year":{"type":"number","default":2000}}},` + service + `,"shop":{"fields":{"a":{"type":"text"}}}}`,
			steps: []StepKind{StepAddField, StepFillDefault, StepCreateType},
		},
		"rename": {
			next:  `{"car":{"fields":{"name":{"type":"text"},"licence":{"type":"text","was":"plate"}}},` + service + `}`,
			steps: []StepKind{StepRenameField}, loses: true,
		},
		"rename type": {
			next: `{"vehicle":{"was":"car","fields":{"name":{"type":"text"},"plate":{"type":"text"}}},
				"service":{"sort":"-done_on","fields":{"car":{"type":"link","to":"vehicle"},"done_on":{"type":"date"}}}}`,
			steps: []StepKind{StepRenameType}, loses: true,
		},
		"missing field": {next: `{"car":{"fields":{"name":{"type":"text"}}},` + service + `}`, field: "manifest.records.car.fields.plate"},
		"missing type":  {next: `{"car":{"fields":{"name":{"type":"text"},"plate":{"type":"text"}}}}`, field: "manifest.records.service"},
		"text to number": {
			next: `{"car":{"fields":{"name":{"type":"text"},"plate":{"type":"number"}}},` + service + `}`, field: "manifest.records.car.fields.plate.type",
		},
		"drop": {
			next:  `{"car":{"drop":["plate"],"fields":{"name":{"type":"text"}}},` + service + `}`,
			steps: []StepKind{StepDropField}, loses: true,
		},
		"remove": {
			next:  `{"car":{"fields":{"name":{"type":"text"},"plate":{"type":"text"}}},"service":{"remove":true}}`,
			steps: []StepKind{StepDropType}, loses: true,
		},
		"on_remove": {
			next:  strings.Replace(carV1, `"to":"car"`, `"to":"car","on_remove":"clear"`, 1),
			steps: []StepKind{StepRebuild},
		},
	} {
		plan, errs := NewPlan(applied, spec(t, c.next))
		if c.field != "" {
			if len(errs) != 1 || errs[0].Field != c.field {
				t.Errorf("%s: %v, want a fault on %s", name, errs, c.field)
			}
			continue
		}
		var kinds []StepKind
		for _, s := range plan.Steps {
			kinds = append(kinds, s.Kind)
		}
		if len(errs) > 0 || !slices.Equal(kinds, c.steps) || plan.Destructive != c.loses {
			t.Errorf("%s: %v %v %v", name, kinds, plan.Destructive, errs)
		}
	}
}

// file is a file with the tables of carV1 and one record of each type.
type file struct {
	t    *testing.T
	path string
	m    *Migrator
	db   *sql.DB
}

func (f file) apply(next string, allow bool) {
	f.t.Helper()
	if _, err := f.m.Apply(context.Background(), f.path, spec(f.t, next), 2, allow); err != nil {
		f.t.Fatal(err)
	}
}

func (f file) exec(q string) {
	f.t.Helper()
	if _, err := f.db.Exec(q); err != nil {
		f.t.Fatal(err)
	}
}

// one reads one value of a query as text.
func (f file) one(db *sql.DB, q string) string {
	f.t.Helper()
	var v any
	if err := db.QueryRow(q).Scan(&v); err != nil {
		f.t.Fatal(err)
	}
	return fmt.Sprint(v)
}

func TestApply(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	const dropPlate = `{"car":{"drop":["plate"],"fields":{"name":{"type":"text"}}},
		"service":{"sort":"-done_on","fields":{"car":{"type":"link","to":"car"},"done_on":{"type":"date"}}}}`
	t.Run("tables, indexes and triggers", func(t *testing.T) {
		t.Parallel()
		f := newFile(t)
		names := f.one(f.db, `SELECT group_concat(name, ' ') FROM sqlite_master`)
		for _, want := range []string{"car", "_trebi_ix.car.created_at", "_trebi_ix.service.car", "_trebi_ix.service._sort", "_trebi_tr.car.added", "_trebi_tr.car.changed", "_trebi_tr.car.removed"} {
			if !strings.Contains(names, want) {
				t.Errorf("no %s in %s", want, names)
			}
		}
		if got := f.one(f.db, `SELECT strict FROM pragma_table_list('car')`); got != "1" {
			t.Errorf("strict %s", got)
		}
		if got := f.one(f.db, `SELECT group_concat(type || ':' || id || ':' || action, ' ') FROM _trebi_changes`); got != "car:c1:added service:s1:added" {
			t.Errorf("changes %s", got)
		}
	})
	t.Run("destructive with no allow", func(t *testing.T) {
		t.Parallel()
		f := newFile(t)
		if _, err := f.m.Apply(ctx, f.path, spec(t, dropPlate), 2, false); !errors.Is(err, ErrDestructive) {
			t.Fatal(err)
		}
		if got := f.one(f.db, `SELECT plate FROM car`); got != "ABC" {
			t.Fatal(got)
		}
	})
	t.Run("destructive with an allow", func(t *testing.T) {
		t.Parallel()
		f := newFile(t)
		f.apply(dropPlate, true)
		before, err := sql.Open("sqlite", filepath.Join(filepath.Dir(f.path), ".trebi", "before-v2.db"))
		if err != nil {
			t.Fatal(err)
		}
		defer before.Close()
		if got := f.one(before, `SELECT plate FROM car`); got != "ABC" {
			t.Fatal(got)
		}
		if got := f.one(f.db, `SELECT count(*) FROM pragma_table_info('car') WHERE name='plate'`); got != "0" {
			t.Fatal(got)
		}
		s, v, err := f.m.Applied(ctx, f.path)
		if err != nil || v != 2 || s.Hash() != spec(t, dropPlate).Hash() {
			t.Fatal(v, err)
		}
	})
	t.Run("rename keeps values and links", func(t *testing.T) {
		t.Parallel()
		f := newFile(t)
		const next = `{"vehicle":{"was":"car","fields":{"name":{"type":"text"},"licence":{"type":"text","was":"plate"}}},
			"service":{"sort":"-done_on","fields":{"vehicle":{"type":"link","to":"vehicle","was":"car","on_remove":"clear"},"done_on":{"type":"date"}}}}`
		f.apply(next, true)
		if got := f.one(f.db, `SELECT v.licence FROM service s JOIN vehicle v ON v.id = s.vehicle`); got != "ABC" {
			t.Fatal(got)
		}
		f.exec(`DELETE FROM vehicle`)
		if got := f.one(f.db, `SELECT coalesce(vehicle, 'none') FROM service`); got != "none" {
			t.Fatal(got)
		}
		if err := f.m.Check(ctx, f.path); err != nil {
			t.Fatal(err)
		}
	})
	t.Run("drop a link and remove its type", func(t *testing.T) {
		t.Parallel()
		f := newFile(t)
		f.apply(`{"car":{"remove":true},"service":{"sort":"-done_on","drop":["car"],"fields":{"done_on":{"type":"date"}}}}`, true)
		if got := f.one(f.db, `SELECT id FROM service`); got != "s1" {
			t.Fatal(got)
		}
	})
	t.Run("a column of another writer", func(t *testing.T) {
		t.Parallel()
		f := newFile(t)
		f.exec(`ALTER TABLE car ADD COLUMN extra TEXT`)
		var drift *DriftError
		if err := f.m.Check(ctx, f.path); !errors.As(err, &drift) || drift.Type != "car" {
			t.Fatal(err)
		}
		if _, err := f.m.Apply(ctx, f.path, spec(t, dropPlate), 2, true); !errors.As(err, &drift) {
			t.Fatal(err)
		}
	})
	t.Run("an app table with the name", func(t *testing.T) {
		t.Parallel()
		f := newFile(t)
		f.exec(`CREATE TABLE Shop (a TEXT)`)
		var taken *TableTakenError
		next := spec(t, strings.TrimSuffix(carV1, "}")+`,"shop":{"fields":{"a":{"type":"text"}}}}`)
		if _, err := f.m.Apply(ctx, f.path, next, 2, false); !errors.As(err, &taken) || taken.Table != "Shop" {
			t.Fatal(err)
		}
	})
	t.Run("a new required field", func(t *testing.T) {
		t.Parallel()
		f := newFile(t)
		next := strings.Replace(carV1, `"plate":{"type":"text"}`, `"plate":{"type":"text"},"year":{"type":"number","required":true}`, 1)
		var req *RequiredError
		if _, err := f.m.Apply(ctx, f.path, spec(t, next), 2, false); !errors.As(err, &req) || req.Field != "year" || req.Count != 1 {
			t.Fatal(err)
		}
		f.apply(strings.Replace(next, `"required":true`, `"required":true,"default":2020`, 1), false)
		if got := f.one(f.db, `SELECT year FROM car`); got != "2020" {
			t.Fatal(got)
		}
	})
}

func TestTwoWritersWAL(t *testing.T) {
	t.Parallel()
	f := newFile(t)
	f.exec(`DELETE FROM _trebi_changes`)
	other := NewPool()
	defer other.CloseAll()
	second, err := other.Open(context.Background(), f.path)
	if err != nil {
		t.Fatal(err)
	}
	const rows = 2000
	var wg sync.WaitGroup
	for n, db := range []*sql.DB{f.db, second} {
		wg.Add(1)
		go func() {
			defer wg.Done()
			for i := range rows {
				if _, err := db.Exec(`INSERT INTO car (id, revision, created_at, updated_at) VALUES (?, 1, 't', 't')`, fmt.Sprintf("w%d-%d", n, i)); err != nil {
					t.Error(err)
					return
				}
			}
		}()
	}
	wg.Wait()
	if got := f.one(f.db, `SELECT count(*) || ' ' || (max(seq) - min(seq) + 1) FROM _trebi_changes`); got != "4000 4000" {
		t.Fatal(got)
	}
}

func TestPrepareMakesFreshFile(t *testing.T) {
	t.Parallel()
	path := filepath.Join(t.TempDir(), "app.db")
	if err := Prepare(context.Background(), path, spec(t, carV1)); err != nil {
		t.Fatal(err)
	}
	p := NewPool()
	defer p.CloseAll()
	s, _, err := NewMigrator(p).Applied(context.Background(), path)
	if err != nil || s.Hash() != spec(t, carV1).Hash() {
		t.Fatal(err)
	}
}

func newFile(t *testing.T) file {
	t.Helper()
	p := NewPool()
	t.Cleanup(p.CloseAll)
	f := file{t: t, path: filepath.Join(t.TempDir(), "app.db"), m: NewMigrator(p)}
	var err error
	if f.db, err = p.Open(context.Background(), f.path); err != nil {
		t.Fatal(err)
	}
	f.apply(carV1, false)
	f.exec(insertCar)
	f.exec(insertService)
	return f
}
