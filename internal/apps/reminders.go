package apps

import (
	"bytes"
	"cmp"
	"context"
	"crypto/sha256"
	"database/sql"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"net/url"
	"regexp"
	"slices"
	"strings"
	"time"
	"unicode/utf8"

	core "github.com/trebi-ai/trebi-artifacts"

	"github.com/trebi-ai/trebi/internal/apps/records"
	"github.com/trebi-ai/trebi/internal/artifacts"
	"github.com/trebi-ai/trebi/internal/store"
)

// ReminderSpec is one entry of the reminders block: a notice on a date of a record.
type ReminderSpec struct {
	Name   string   `json:"name,omitempty"`
	Record string   `json:"record"`
	Date   string   `json:"date"`
	Before Duration `json:"before,omitempty"`
	After  Duration `json:"after,omitempty"`
	// At is the time of day of a date with no time. The default is 09:00.
	At   string `json:"at,omitempty"`
	To   string `json:"to"`
	Text string `json:"text"`
	// When is a filter of the records, <field>:<op>:<value>.
	When string `json:"when,omitempty"`
}

// ReminderDue is one reminder that waits.
type ReminderDue struct {
	Reminder string    `json:"reminder"`
	RecordID string    `json:"record_id"`
	Title    string    `json:"title"`
	DueAt    time.Time `json:"due_at"`
	State    string    `json:"state"`
}

// ReminderView is one reminder of an app as the pages and the tools read it.
type ReminderView struct {
	Name   string        `json:"name"`
	Record string        `json:"record"`
	Date   string        `json:"date"`
	To     string        `json:"to"`
	Next   []ReminderDue `json:"next"`
}

const (
	maxReminders      = 20
	maxReminderText   = 500
	defaultReminderAt = "09:00"
	reminderLate      = 24 * time.Hour
	reminderPage      = 500
	reminderViewNext  = 5
	// reminderTime sorts as text.
	reminderTime     = "2006-01-02T15:04:05.000Z"
	reminderConsumer = "reminders:"

	reminderSent = "sent"
)

// States of a reminder.
const (
	ReminderPending = "pending"
	ReminderMissed  = "missed"
)

var (
	reminderNameRE  = regexp.MustCompile(`^[a-z][a-z0-9_-]{0,63}$`)
	reminderTokenRE = regexp.MustCompile(`\{([^{}]*)\}`)
)

// Reminders keeps the time of each reminder of each record, and sends its notice at that time.
type Reminders struct {
	apps     *Service
	notifier *Notifier
	feed     *ChangeFeed
	zone     func() string
	now      func() time.Time
	log      *slog.Logger
}

// NewReminders makes the reminders. zone gives the time zone of a date with no time.
func NewReminders(apps *Service, n *Notifier, feed *ChangeFeed, zone func() string) *Reminders {
	return &Reminders{apps: apps, notifier: n, feed: feed, zone: zone, now: time.Now, log: slog.Default().With("source", "apps")}
}

// Follow reads the new changes of the records of an app. A new reminders block, or a gap in the changes, reads all records again.
func (r *Reminders) Follow(ctx context.Context, a App) error {
	raw, err := json.Marshal(a.Manifest.Reminders)
	if err != nil {
		return err
	}
	sum := sha256.Sum256(raw)
	consumer := reminderConsumer + hex.EncodeToString(sum[:8])
	var after int64
	err = r.apps.st.DB().QueryRowContext(ctx, `SELECT change_seq FROM app_feed_cursors WHERE artifact_id=? AND consumer=?`, a.ArtifactID, consumer).Scan(&after)
	rebuild := errors.Is(err, sql.ErrNoRows)
	if err != nil && !rebuild {
		return err
	}
	var changes []Change
	if !rebuild {
		changes, err = r.feed.Since(ctx, a, after, reminderPage)
		if rebuild = errors.Is(err, ErrFeedGap); err != nil && !rebuild {
			return err
		}
	}
	if !rebuild {
		if len(changes) == 0 {
			return nil
		}
		if err := r.Apply(ctx, a, changes); err != nil {
			return waits(err)
		}
		return r.feed.Move(ctx, a.ArtifactID, consumer, changes[len(changes)-1].Seq)
	}
	head, err := r.feed.Head(ctx, a)
	if err != nil {
		return err
	}
	if err := r.Rebuild(ctx, a); err != nil {
		return waits(err)
	}
	if _, err := r.apps.st.DB().ExecContext(ctx, `DELETE FROM app_feed_cursors WHERE artifact_id=? AND consumer LIKE ? AND consumer<>?`,
		a.ArtifactID, reminderConsumer+"%", consumer); err != nil {
		return err
	}
	return r.feed.Move(ctx, a.ArtifactID, consumer, head)
}

// waits drops the error of a change of the tables that waits for a person.
func waits(err error) error {
	if errors.Is(err, ErrNeedsApproval) {
		return nil
	}
	return err
}

// Apply sets or removes the times of the records of the changes. Errors: those of the records, and store errors.
func (r *Reminders) Apply(ctx context.Context, a App, changes []Change) error {
	var t records.Target
	for _, ch := range changes {
		for _, spec := range a.Manifest.Reminders {
			if spec.Record != ch.Type {
				continue
			}
			var item *core.RecordItem
			if ch.Action != ChangeRemoved {
				var err error
				if t.Path == "" {
					if t, err = r.target(ctx, a); err != nil {
						return err
					}
				}
				if item, err = r.find(ctx, t, spec, ch.RecordID); err != nil {
					return err
				}
			}
			var err error
			if item == nil {
				err = r.drop(ctx, a.ArtifactID, spec.Name, ch.RecordID)
			} else {
				err = r.put(ctx, a.ArtifactID, t, spec, *item)
			}
			if err != nil {
				return err
			}
		}
	}
	return nil
}

// Rebuild computes the times of each reminder from all records, and removes the other times.
func (r *Reminders) Rebuild(ctx context.Context, a App) error {
	seen := map[[2]string]bool{}
	if len(a.Manifest.Reminders) > 0 {
		t, err := r.target(ctx, a)
		if err != nil {
			return err
		}
		for _, spec := range a.Manifest.Reminders {
			q := records.Query{Where: spec.where(), Limit: reminderPage}
			for {
				page, err := r.apps.records.store.List(ctx, t, spec.Record, q)
				if err != nil {
					return err
				}
				for _, item := range page.Items {
					seen[[2]string{spec.Name, item.ID}] = true
					if err := r.put(ctx, a.ArtifactID, t, spec, item); err != nil {
						return err
					}
				}
				if q.Cursor = page.NextCursor; q.Cursor == "" {
					break
				}
			}
		}
	}
	rows, err := r.rows(ctx, `artifact_id=?`, a.ArtifactID)
	if err != nil {
		return err
	}
	for _, row := range rows {
		if !seen[[2]string{row.reminder, row.recordID}] {
			if err := r.drop(ctx, a.ArtifactID, row.reminder, row.recordID); err != nil {
				return err
			}
		}
	}
	return nil
}

// FireDue sends at most limit notices that are due, and gives their number. A failed app does not stop the others.
func (r *Reminders) FireDue(ctx context.Context, now time.Time, limit int) (int, error) {
	rows, err := r.rows(ctx, `state=? AND due_at<=? ORDER BY due_at`, ReminderPending, stamp(now))
	if err != nil {
		return 0, err
	}
	sent := 0
	held := map[string]bool{} // apps that cannot send now
	var errs []error
	for _, row := range rows {
		if sent >= limit {
			break
		}
		if held[row.artifactID] {
			continue
		}
		ok, err := r.fire(ctx, row, now)
		switch {
		case errors.Is(err, ErrNeedsApproval), errors.Is(err, ErrApprovalDenied), errors.Is(err, ErrNoticeLimit):
			held[row.artifactID] = true
		case err != nil:
			errs = append(errs, fmt.Errorf("reminder %s of %s: %w", row.reminder, row.artifactID, err))
		case ok:
			sent++
		}
	}
	return sent, errors.Join(errs...)
}

// Next gives the reminders that wait of the records that who may see, the nearest first. Errors: artifacts.ErrNotFound, ErrNotAllowed, and store errors.
func (r *Reminders) Next(ctx context.Context, artifactID string, who RecordActor, limit int) ([]ReminderDue, error) {
	a, reader, err := r.reader(ctx, artifactID, who)
	if err != nil {
		return nil, err
	}
	return r.next(ctx, a, a.Manifest.Reminders, reader, limit)
}

// Scope fills the reminders of views for who. A caller that may not use an app gets none of its times.
func (r *Reminders) Scope(ctx context.Context, views []View, who RecordActor) error {
	for i := range views {
		if len(views[i].Reminders) == 0 {
			continue
		}
		a, reader, err := r.reader(ctx, views[i].ID, who)
		if errors.Is(err, ErrNotAllowed) || errors.Is(err, artifacts.ErrNotAllowed) {
			for j := range views[i].Reminders {
				views[i].Reminders[j].Next = []ReminderDue{}
			}
			continue
		}
		if err != nil {
			return err
		}
		if views[i].Reminders, err = r.view(ctx, a, reader); err != nil {
			return err
		}
	}
	return nil
}

// reader gives the app and the row scope of who.
func (r *Reminders) reader(ctx context.Context, artifactID string, who RecordActor) (App, records.Reader, error) {
	a, err := r.apps.Get(ctx, artifactID)
	if err == nil {
		_, err = r.apps.actor(ctx, a, who.Caller)
	}
	if err != nil {
		return a, records.Reader{}, err
	}
	reader, err := r.apps.records.reader(ctx, a, who)
	return a, reader, err
}

func (r *Reminders) next(ctx context.Context, a App, specs []ReminderSpec, reader records.Reader, limit int) ([]ReminderDue, error) {
	out := []ReminderDue{}
	if len(specs) == 0 {
		return out, nil
	}
	args := []any{a.ArtifactID, ReminderPending}
	for _, s := range specs {
		args = append(args, s.Name)
	}
	where := `artifact_id=? AND state=? AND reminder IN (?` + strings.Repeat(",?", len(specs)-1) + `) ORDER BY due_at, record_id LIMIT ? OFFSET ?`
	// Records that wait for a person have no titles, and only an admin sees their times.
	t, targetErr := r.apps.records.Target(ctx, a.ArtifactID)
	t.Reader = reader
	for offset := 0; ; offset += reminderPage {
		rows, err := r.rows(ctx, where, append(slices.Clip(args), reminderPage, offset)...)
		if err != nil {
			return nil, err
		}
		titles := map[[2]string]string{}
		if targetErr == nil {
			if titles, err = r.titles(ctx, t, rows); err != nil {
				return nil, err
			}
		}
		for _, row := range rows {
			title, seen := titles[[2]string{row.recordType, row.recordID}]
			if len(out) < limit && (seen || reader.Admin) {
				out = append(out, ReminderDue{Reminder: row.reminder, RecordID: row.recordID, Title: title, DueAt: row.due, State: ReminderPending})
			}
		}
		if len(out) >= limit || len(rows) < reminderPage {
			return out, nil
		}
	}
}

// titles gives the titles, by type and id, of the records of rows that the reader of t sees.
func (r *Reminders) titles(ctx context.Context, t records.Target, rows []reminderRow) (map[[2]string]string, error) {
	ids := map[string][]any{}
	for _, row := range rows {
		ids[row.recordType] = append(ids[row.recordType], row.recordID)
	}
	out := map[[2]string]string{}
	for typ, list := range ids {
		named, err := r.apps.records.store.Titles(ctx, t, typ, list)
		if err != nil {
			return nil, err
		}
		for id, title := range named {
			out[[2]string{typ, id}] = title
		}
	}
	return out, nil
}

// view is the reminders part of the view of an app.
func (r *Reminders) view(ctx context.Context, a App, reader records.Reader) ([]ReminderView, error) {
	var out []ReminderView
	for _, s := range a.Manifest.Reminders {
		next, err := r.next(ctx, a, []ReminderSpec{s}, reader, reminderViewNext)
		if err != nil {
			return nil, err
		}
		out = append(out, ReminderView{Name: s.Name, Record: s.Record, Date: s.Date, To: s.To, Next: next})
	}
	return out, nil
}

// reminderRow is a row of app_reminders.
type reminderRow struct {
	artifactID, reminder, recordType, recordID string
	target, due                                time.Time
}

func (r *Reminders) rows(ctx context.Context, where string, args ...any) ([]reminderRow, error) {
	rows, err := r.apps.st.DB().QueryContext(ctx, `SELECT artifact_id, reminder, record_type, record_id, target_at, due_at FROM app_reminders WHERE `+where, args...)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []reminderRow
	for rows.Next() {
		var x reminderRow
		var target, due string
		if err := rows.Scan(&x.artifactID, &x.reminder, &x.recordType, &x.recordID, &target, &due); err != nil {
			return nil, err
		}
		x.target, x.due = store.ParseTS(target), store.ParseTS(due)
		out = append(out, x)
	}
	return out, rows.Err()
}

func (r *Reminders) drop(ctx context.Context, artifactID, reminder, recordID string) error {
	_, err := r.apps.st.DB().ExecContext(ctx, `DELETE FROM app_reminders WHERE artifact_id=? AND reminder=? AND record_id=?`, artifactID, reminder, recordID)
	return err
}

// put sets the times of one record. A new row needs a time after now, so that old records send nothing. A new date sets the row to pending.
func (r *Reminders) put(ctx context.Context, artifactID string, t records.Target, spec ReminderSpec, item core.RecordItem) error {
	rt, _ := t.Spec.Type(spec.Record)
	f, _ := rt.Field(spec.Date)
	target, due, ok := spec.times(f.Type, item.Fields[spec.Date], r.location())
	if !ok {
		return r.drop(ctx, artifactID, spec.Name, item.ID)
	}
	now := r.now()
	_, err := r.apps.st.DB().ExecContext(ctx, `INSERT INTO app_reminders (artifact_id, reminder, record_type, record_id, target_at, due_at, state, updated_at)
		SELECT ?,?,?,?,?,?,?,? WHERE ? > ? OR EXISTS (SELECT 1 FROM app_reminders WHERE artifact_id=? AND reminder=? AND record_id=?)
		ON CONFLICT (artifact_id, reminder, record_id) DO UPDATE SET
		state=CASE WHEN app_reminders.target_at=excluded.target_at THEN app_reminders.state ELSE excluded.state END,
		sent_at=CASE WHEN app_reminders.target_at=excluded.target_at THEN app_reminders.sent_at END,
		items_json=CASE WHEN app_reminders.target_at=excluded.target_at THEN app_reminders.items_json END,
		record_type=excluded.record_type, target_at=excluded.target_at, due_at=excluded.due_at, updated_at=excluded.updated_at`,
		artifactID, spec.Name, spec.Record, item.ID, stamp(target), stamp(due), ReminderPending, stamp(now),
		stamp(due), stamp(now), artifactID, spec.Name, item.ID)
	return err
}

// fire sends the notice of one due row. It gives false when it sends nothing.
func (r *Reminders) fire(ctx context.Context, row reminderRow, now time.Time) (bool, error) { //nolint:gocyclo // one notice: each check can stop it
	a, err := r.apps.Get(ctx, row.artifactID)
	if err != nil && !errors.Is(err, artifacts.ErrNotFound) {
		return false, err
	}
	i := slices.IndexFunc(a.Manifest.Reminders, func(s ReminderSpec) bool { return s.Name == row.reminder })
	if i < 0 {
		return false, r.drop(ctx, row.artifactID, row.reminder, row.recordID)
	}
	spec := a.Manifest.Reminders[i]
	// A notice after the date is late from its due time, not from the date.
	late := row.target
	if row.due.After(late) {
		late = row.due
	}
	if now.Sub(late) > reminderLate {
		_, err := r.mark(ctx, row, ReminderPending, ReminderMissed)
		return false, err
	}
	t, err := r.target(ctx, a)
	if err != nil {
		return false, err
	}
	item, err := r.find(ctx, t, spec, row.recordID)
	if err != nil {
		return false, err
	}
	if item == nil {
		return false, r.drop(ctx, row.artifactID, row.reminder, row.recordID)
	}
	persons, err := r.persons(ctx, a, t, spec, *item)
	if err != nil {
		return false, err
	}
	if len(persons) == 0 { // nobody who may read the record
		_, err := r.mark(ctx, row, ReminderPending, reminderSent)
		return false, err
	}
	text, err := r.text(ctx, a, t, spec, *item, persons)
	if err != nil {
		return false, err
	}
	claimed, err := r.mark(ctx, row, ReminderPending, reminderSent)
	if err != nil || !claimed {
		return false, err
	}
	x := Notice{To: []string{spec.To}, persons: persons, Title: cmp.Or(strings.TrimSpace(text), spec.Name), Link: "#/" + spec.Record + "/" + row.recordID,
		Key: "reminder/" + spec.Name + "/" + row.recordID + "/" + row.target.In(r.location()).Format(time.DateOnly)}
	if utf8.RuneCountInString(x.Title) > maxNoticeTitle/2 {
		x.Body = x.Title // the title is cut
	}
	ids, err := r.notifier.Send(ctx, a, "reminder:"+spec.Name, x)
	// The notice is out, or is not: the row must say so also when Trebi stops.
	ctx = context.WithoutCancel(ctx)
	if err != nil {
		_, back := r.mark(ctx, row, reminderSent, ReminderPending)
		return false, errors.Join(err, back)
	}
	items, err := json.Marshal(ids)
	if err != nil {
		return true, err
	}
	_, err = r.apps.st.DB().ExecContext(ctx, `UPDATE app_reminders SET sent_at=?, items_json=? WHERE artifact_id=? AND reminder=? AND record_id=?`,
		stamp(now), string(items), row.artifactID, row.reminder, row.recordID)
	return true, err
}

// mark changes the state of a row that did not change since it was read.
func (r *Reminders) mark(ctx context.Context, row reminderRow, from, to string) (bool, error) {
	res, err := r.apps.st.DB().ExecContext(ctx, `UPDATE app_reminders SET state=?, updated_at=? WHERE artifact_id=? AND reminder=? AND record_id=? AND state=? AND target_at=? AND due_at=?`,
		to, stamp(r.now()), row.artifactID, row.reminder, row.recordID, from, stamp(row.target), stamp(row.due))
	if err != nil {
		return false, err
	}
	n, err := res.RowsAffected()
	return n > 0, err
}

// target is Records.Target as Trebi reads it: each record.
func (r *Reminders) target(ctx context.Context, a App) (records.Target, error) {
	t, err := r.apps.records.Target(ctx, a.ArtifactID)
	t.Reader.Admin = true
	return t, err
}

// persons gives who gets the notice of a record. record_owner and field:<name> name a person of the record, and a record with none goes to the admins. A record of an each_person type goes to its owner and the admins only.
func (r *Reminders) persons(ctx context.Context, a App, t records.Target, spec ReminderSpec, item core.RecordItem) ([]string, error) {
	owner, err := r.apps.records.store.Owner(ctx, t, spec.Record, item.ID)
	if err != nil {
		return nil, err
	}
	_, people, err := r.apps.records.people(ctx, a)
	if err != nil {
		return nil, err
	}
	to := strings.TrimSpace(spec.To)
	field, isField := strings.CutPrefix(to, fieldTarget)
	if isField || strings.EqualFold(to, targetRecordOwner) {
		named := owner
		if isField {
			named = ""
			_ = json.Unmarshal(item.Fields[field], &named) // no value gives ""
		}
		to = targetAdmins
		if p, ok := people.Lookup(named); ok {
			to = p.Name
		}
	}
	out, err := r.notifier.persons(ctx, a, notifyTargets([]string{to}))
	if rt, _ := t.Spec.Type(spec.Record); err != nil || rt.Scope != records.ScopeEachPerson {
		return out, err
	}
	return slices.DeleteFunc(out, func(name string) bool {
		p, _ := people.Lookup(name)
		return name != "" && !p.Admin() && name != owner
	}), nil
}

// find gives the record of a reminder, or nil when it is gone or does not pass `when`.
func (r *Reminders) find(ctx context.Context, t records.Target, spec ReminderSpec, id string) (*core.RecordItem, error) {
	page, err := r.apps.records.store.List(ctx, t, spec.Record, records.Query{Where: append(spec.where(), records.Cond{Field: "id", Op: records.OpEq, Value: id}), Limit: 1})
	if err != nil || len(page.Items) == 0 {
		return nil, err
	}
	return &page.Items[0], nil
}

// text fills the template of a reminder with the values of a record. A linked record that one of persons may not read stays out.
func (r *Reminders) text(ctx context.Context, a App, t records.Target, spec ReminderSpec, item core.RecordItem, persons []string) (string, error) {
	var fail error
	out := reminderTokenRE.ReplaceAllStringFunc(spec.Text, func(token string) string {
		name, filter, _ := strings.Cut(token[1:len(token)-1], "|")
		name, sub, linked := strings.Cut(name, ".")
		rt, _ := t.Spec.Type(spec.Record)
		f, _ := rt.Field(name)
		raw := item.Fields[name]
		if f.Type == records.FieldLink {
			var id string
			if json.Unmarshal(raw, &id) != nil || id == "" {
				return ""
			}
			other, err := r.shared(ctx, a, t, f.To, id, persons)
			if err != nil {
				if !errors.Is(err, records.ErrNotFound) {
					fail = err
				}
				return ""
			}
			if !linked {
				return other.Title
			}
			to, _ := t.Spec.Type(f.To)
			f, _ = to.Field(sub)
			raw = other.Fields[sub]
		}
		return r.words(f.Type, raw, filter == "date")
	})
	return out, fail
}

// shared gives a record that each of persons reads. Errors: those of Store.Get.
func (r *Reminders) shared(ctx context.Context, a App, t records.Target, typ, id string, persons []string) (core.RecordItem, error) {
	_, people, err := r.apps.records.people(ctx, a)
	if err != nil {
		return core.RecordItem{}, err
	}
	var item core.RecordItem
	for _, name := range persons {
		p, _ := people.Lookup(name)
		t.Reader = records.Reader{Person: name, Admin: name == "" || p.Admin()} // "" is the Inbox of the admins
		if item, err = r.apps.records.store.Get(ctx, t, typ, id); err != nil {
			break
		}
	}
	return item, err
}

// words gives a value of a record as a person reads it.
func (r *Reminders) words(typ records.FieldType, raw json.RawMessage, dateOnly bool) string {
	var v any
	dec := json.NewDecoder(bytes.NewReader(raw))
	dec.UseNumber()
	if dec.Decode(&v) != nil {
		return ""
	}
	const day = "2 January 2006"
	switch x := v.(type) {
	case nil:
		return ""
	case bool:
		if x {
			return "yes"
		}
		return "no"
	case []any:
		parts := make([]string, len(x))
		for i, p := range x {
			parts[i] = fmt.Sprint(p)
		}
		return strings.Join(parts, ", ")
	case string:
		switch typ {
		case records.FieldDate:
			if d, err := time.Parse(time.DateOnly, x); err == nil {
				return d.Format(day)
			}
		case records.FieldDatetime:
			if d, err := time.Parse(time.RFC3339Nano, x); err == nil {
				layout := day + " at 15:04"
				if dateOnly {
					layout = day
				}
				return d.In(r.location()).Format(layout)
			}
		}
	}
	return fmt.Sprint(v)
}

func (r *Reminders) location() *time.Location {
	loc, err := time.LoadLocation(r.zone())
	if err != nil {
		return time.Local
	}
	return loc
}

func stamp(t time.Time) string { return t.UTC().Format(reminderTime) }

// times gives the date of the record and the time of the notice. ok is false for a record with no date.
func (s ReminderSpec) times(typ records.FieldType, raw json.RawMessage, loc *time.Location) (target, due time.Time, ok bool) {
	var value string
	if json.Unmarshal(raw, &value) != nil || value == "" {
		return target, due, false
	}
	var err error
	if typ == records.FieldDate {
		target, err = time.ParseInLocation(time.DateOnly+" 15:04", value+" "+cmp.Or(s.At, defaultReminderAt), loc)
	} else {
		target, err = time.Parse(time.RFC3339Nano, value)
	}
	if err != nil {
		return target, due, false
	}
	// Whole days keep the time of day across a change of the clock.
	d := time.Duration(s.After) - time.Duration(s.Before)
	due = target.In(loc).AddDate(0, 0, int(d/(24*time.Hour))).Add(d % (24 * time.Hour))
	return target, due, true
}

func (s ReminderSpec) where() []records.Cond {
	if s.When == "" {
		return nil
	}
	q, err := records.ParseQuery(url.Values{"where": {s.When}})
	if err != nil {
		return nil // the parse of the manifest checked it
	}
	return q.Where
}

// checkReminders checks the reminders block against the record types.
func (m Manifest) checkReminders() []core.FieldError { //nolint:gocyclo // one case for each rule
	var errs []core.FieldError
	if len(m.Reminders) > maxReminders {
		errs = append(errs, core.FieldError{Field: "manifest.reminders", Message: fmt.Sprintf("has at most %d entries", maxReminders)})
	}
	names := map[string]bool{}
	for i, s := range m.Reminders {
		add := func(field, format string, args ...any) {
			errs = append(errs, core.FieldError{Field: fmt.Sprintf("manifest.reminders[%d].%s", i, field), Message: fmt.Sprintf(format, args...)})
		}
		name := s.name()
		if !reminderNameRE.MatchString(name) {
			add("name", "%q must match %s", name, reminderNameRE)
		} else if names[name] {
			add("name", "%q is used two times; give each reminder its own name", name)
		}
		names[name] = true
		switch to := strings.TrimSpace(s.To); {
		case to == "" || len(to) > maxTargetName:
			add("to", "must have 1 to %d characters", maxTargetName)
		case strings.HasPrefix(to, fieldTarget):
			rt, ok := m.Records.Type(s.Record)
			if f, _ := rt.Field(to[len(fieldTarget):]); ok && f.Type != records.FieldPerson {
				add("to", "%q is not a person field of %s", to[len(fieldTarget):], s.Record)
			}
		}
		switch {
		case s.Before < 0 || s.After < 0:
			add("before", "a duration here is not negative")
		case s.Before != 0 && s.After != 0:
			add("after", "use before or after, not both")
		}
		rt, ok := m.Records.Type(s.Record)
		if !ok {
			add("record", "%q is not a record type", s.Record)
			continue
		}
		f, ok := rt.Field(s.Date)
		switch {
		case !ok || (f.Type != records.FieldDate && f.Type != records.FieldDatetime):
			add("date", "%q is not a date or date-time field of %s", s.Date, s.Record)
		case s.At != "" && f.Type == records.FieldDatetime:
			add("at", "%s has its own time; remove at", s.Date)
		case s.At != "" && !clockRE.MatchString(s.At):
			add("at", "%q is not a time such as 09:00", s.At)
		}
		if s.When != "" {
			q, err := records.ParseQuery(url.Values{"where": {s.When}})
			if err == nil {
				err = rt.CheckCond(q.Where[0])
			}
			if err != nil {
				add("when", "%v", err)
			}
		}
		if strings.TrimSpace(s.Text) == "" || utf8.RuneCountInString(s.Text) > maxReminderText {
			add("text", "must have 1 to %d characters", maxReminderText)
		}
		for _, token := range reminderTokenRE.FindAllStringSubmatch(s.Text, -1) {
			if !m.knownToken(rt, token[1]) {
				add("text", "{%s} is not a field of %s", token[1], s.Record)
			}
		}
	}
	return errs
}

// knownToken reports whether a name of a template is a field, or a field of a linked record, with an optional date filter.
func (m Manifest) knownToken(rt records.Type, token string) bool {
	name, filter, filtered := strings.Cut(token, "|")
	name, sub, linked := strings.Cut(name, ".")
	f, ok := rt.Field(name)
	if ok && linked {
		var to records.Type
		if to, ok = m.Records.Type(f.To); ok && f.Type == records.FieldLink {
			f, ok = to.Field(sub)
		} else {
			ok = false
		}
	}
	return ok && (!filtered || (filter == "date" && (f.Type == records.FieldDate || f.Type == records.FieldDatetime)))
}

func (s ReminderSpec) name() string { return cmp.Or(s.Name, s.Record+"-"+s.Date) }
