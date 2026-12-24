package runitems

import (
	"context"
	"database/sql"
	"maps"
	"slices"
	"time"

	"github.com/trebi-ai/trebi/internal/harness"
	"github.com/trebi-ai/trebi/internal/store"
)

// Keys of run_item_state.
const (
	stateReviewed = "reviewed_at"
	stateSeen     = "seen_at"
)

// Values of run_item_seen.login_need. An empty value is not known.
const (
	needNone  = "none"
	needLogin = "login"
)

// choice tells which harnesses give an item to runs. The default choice has
// no row.
type choice struct {
	all      bool
	except   map[string]bool
	bodyHash string
}

// tidy removes each exception that equals the choice for all.
func (c *choice) tidy() {
	maps.DeleteFunc(c.except, func(_ string, on bool) bool { return on == c.all })
}

type seen struct {
	bodyHash, loginNeed string
	firstAt             time.Time
}

// isNew tells that the item was first seen after the last visit.
func (v *view) isNew(e *entry) bool {
	return e.seen.firstAt.After(store.ParseTS(v.state[stateSeen]))
}

func now() string { return time.Now().UTC().Format(time.RFC3339Nano) }

// writes are statements that go to the store in one transaction.
type writes []struct {
	query string
	args  []any
}

func (w *writes) add(query string, args ...any) {
	*w = append(*w, struct {
		query string
		args  []any
	}{query, args})
}

func (w *writes) setState(key, value string) {
	w.add(`INSERT INTO run_item_state (key, value) VALUES (?,?) ON CONFLICT (key) DO UPDATE SET value = excluded.value`, key, value)
}

func (s *Service) commit(ctx context.Context, w writes) error {
	if len(w) == 0 {
		return nil
	}
	return s.st.WithTx(ctx, func(tx *sql.Tx) error {
		for _, q := range w {
			if _, err := tx.ExecContext(ctx, q.query, q.args...); err != nil {
				return err
			}
		}
		return nil
	})
}

// settle gives each entry its choice, and writes what this read found: a new
// item, and a section with a new name.
func (s *Service) settle(ctx context.Context, v *view) error { //nolint:gocyclo // one pass gives the choice and finds what is new
	choices, err := s.choices(ctx)
	if err != nil {
		return err
	}
	rows, err := s.seenRows(ctx)
	if err != nil {
		return err
	}
	if v.state, err = s.state(ctx); err != nil {
		return err
	}
	var w writes
	present := v.followRenamed(choices, &w)
	at := now()
	if v.state[stateSeen] == "" {
		v.state[stateSeen] = at
		w.setState(stateSeen, at)
	}
	for _, e := range v.entries {
		hash := e.bodyHash(v.def())
		if c, ok := choices[e.key()]; ok {
			e.choice = c
			if c.bodyHash != hash {
				w.add(`UPDATE run_item_choices SET body_hash = ? WHERE kind = ? AND name = ?`, hash, e.kind, e.name)
			}
		} else {
			e.choice.all = !e.kept()
		}
		var known bool
		if e.seen, known = rows[e.key()]; known && e.seen.bodyHash == hash {
			continue
		}
		if !known {
			e.seen.firstAt = store.ParseTS(at)
			for k, r := range rows { // an old section with a new name is not a new item
				if e.kind == KindInstruction && k.kind == e.kind && !present[k] && r.bodyHash == hash {
					e.seen.firstAt = r.firstAt
				}
			}
		}
		e.seen.bodyHash, e.seen.loginNeed = hash, ""
		if e.kind == KindMCP && hash != "" {
			select {
			case s.checks <- struct{}{}:
			default: // a check waits
			}
		}
		w.add(`INSERT INTO run_item_seen (kind, name, body_hash, login_need, first_seen_at) VALUES (?,?,?,'',?)
			ON CONFLICT (kind, name) DO UPDATE SET body_hash = excluded.body_hash, login_need = ''`,
			e.kind, e.name, hash, e.seen.firstAt.Format(time.RFC3339Nano))
	}
	return s.commit(ctx, w)
}

// followRenamed moves the choice of a section that is gone to the section
// with its text. It gives the items that are present.
func (v *view) followRenamed(choices map[itemKey]choice, w *writes) map[itemKey]bool {
	present := map[itemKey]bool{}
	for _, e := range v.entries {
		present[e.key()] = true
	}
	for k := range choices {
		if k.kind != KindInstruction || present[k] {
			continue
		}
		if to := v.renamed(choices, choices[k].bodyHash); to != nil {
			choices[to.key()] = choices[k]
			delete(choices, k)
			w.add(`UPDATE run_item_choices SET name = ? WHERE kind = ? AND name = ?`, to.name, k.kind, k.name)
		}
	}
	return present
}

// renamed gives the one machine section with this text and no choice. Two
// such sections give nil.
func (v *view) renamed(choices map[itemKey]choice, bodyHash string) *entry {
	var to *entry
	for _, e := range v.entries {
		if _, chosen := choices[e.key()]; chosen || e.kind != KindInstruction || e.own != nil ||
			!slices.ContainsFunc(e.found.places, func(p place) bool { return p.section.BodyHash == bodyHash }) {
			continue
		}
		if to != nil {
			return nil
		}
		to = e
	}
	return to
}

func (s *Service) choices(ctx context.Context) (map[itemKey]choice, error) {
	rows, err := s.st.DB().QueryContext(ctx, `SELECT kind, name, harness, enabled, body_hash FROM run_item_choices`)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := map[itemKey]choice{}
	for rows.Next() {
		var k itemKey
		var h, hash string
		var on bool
		if err := rows.Scan(&k.kind, &k.name, &h, &on, &hash); err != nil {
			return nil, err
		}
		c := out[k]
		if c.except == nil {
			c.except = map[string]bool{}
		}
		c.bodyHash = hash
		if h == "" {
			c.all = on
		} else {
			c.except[h] = on
		}
		out[k] = c
	}
	return out, rows.Err()
}

func (s *Service) seenRows(ctx context.Context) (map[itemKey]seen, error) {
	rows, err := s.st.DB().QueryContext(ctx, `SELECT kind, name, body_hash, login_need, first_seen_at FROM run_item_seen`)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := map[itemKey]seen{}
	for rows.Next() {
		var k itemKey
		var at string
		var r seen
		if err := rows.Scan(&k.kind, &k.name, &r.bodyHash, &r.loginNeed, &at); err != nil {
			return nil, err
		}
		r.firstAt = store.ParseTS(at)
		out[k] = r
	}
	return out, rows.Err()
}

func (s *Service) state(ctx context.Context) (map[string]string, error) {
	rows, err := s.st.DB().QueryContext(ctx, `SELECT key, value FROM run_item_state`)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := map[string]string{}
	for rows.Next() {
		var k, val string
		if err := rows.Scan(&k, &val); err != nil {
			return nil, err
		}
		out[k] = val
	}
	return out, rows.Err()
}

// Set stores all changes or none.
func (s *Service) Set(ctx context.Context, changes []Change) (SetResult, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if len(changes) == 0 {
		return SetResult{}, badField("changes", "give one change or more")
	}
	v, err := s.load(ctx, false)
	if err != nil {
		return SetResult{}, err
	}
	res := SetResult{Items: []Item{}, Undo: []Change{}}
	var changed []*entry
	for _, c := range changes {
		e, err := v.find(c.ID)
		if err != nil {
			return SetResult{}, err
		}
		if !slices.Contains(changed, e) {
			changed = append(changed, e)
			on, except := e.choice.all, maps.Clone(e.choice.except)
			if except == nil {
				except = map[string]bool{}
			}
			res.Undo = append(res.Undo, Change{ID: c.ID, On: &on, Exceptions: &except})
		}
		if err := e.apply(v, c); err != nil {
			return SetResult{}, err
		}
	}
	var w writes
	for _, e := range changed {
		w.save(e, v.def())
	}
	if err := s.commit(ctx, w); err != nil {
		return SetResult{}, err
	}
	for _, e := range changed {
		res.Items = append(res.Items, s.item(v, e))
	}
	res.Attention = s.attention(v)
	s.settleAlerts(ctx, v)
	id := ""
	if len(changed) == 1 {
		id = changed[0].id()
	}
	s.emit(ctx, id)
	return res, nil
}

// apply puts one change into the choice of the entry.
func (e *entry) apply(v *view, c Change) error {
	known := harness.AllNames(v.cfg)
	except := maps.Clone(e.choice.except)
	if except == nil {
		except = map[string]bool{}
	}
	switch {
	case e.locked():
		return ErrLocked
	case c.Harness != "" && c.Exceptions != nil:
		return badField("exceptions", "give harness or exceptions, not both")
	case c.Harness != "":
		if !slices.Contains(known, c.Harness) {
			return badField("harness", "no harness has the name %s", c.Harness)
		}
		if c.On == nil {
			delete(except, c.Harness)
		} else {
			except[c.Harness] = *c.On
		}
	case c.On == nil && c.Exceptions == nil:
		return badField("on", "a change with no harness needs on or exceptions")
	default:
		if c.On != nil {
			e.choice.all = *c.On
		}
		if c.Exceptions != nil {
			except = map[string]bool{}
			for h, on := range *c.Exceptions {
				if !slices.Contains(known, h) {
					return badField("exceptions", "no harness has the name %s", h)
				}
				except[h] = on
			}
		}
	}
	e.choice.except = except
	e.choice.tidy()
	return nil
}

// save writes the choice of e. The default choice has no row.
func (w *writes) save(e *entry, def string) {
	w.add(`DELETE FROM run_item_choices WHERE kind = ? AND name = ?`, e.kind, e.name)
	if len(e.choice.except) == 0 && e.choice.all != e.kept() {
		return
	}
	rows := map[string]bool{"": e.choice.all}
	maps.Copy(rows, e.choice.except)
	for h, on := range rows {
		w.add(`INSERT INTO run_item_choices (kind, name, harness, enabled, body_hash, updated_at) VALUES (?,?,?,?,?,?)`,
			e.kind, e.name, h, on, e.bodyHash(def), now())
	}
}

// Seen marks the items as seen. reviewed also closes the first review.
func (s *Service) Seen(ctx context.Context, reviewed bool) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	var w writes
	w.setState(stateSeen, now())
	if reviewed {
		w.setState(stateReviewed, now())
	}
	if err := s.commit(ctx, w); err != nil {
		return err
	}
	if reviewed {
		s.resolve(ctx, subjectReview, "reviewed")
	}
	s.emit(ctx, "")
	return nil
}
