package apps

import (
	"cmp"
	"context"
	"crypto/rand"
	"database/sql"
	"encoding/hex"
	"errors"
	"fmt"
	"log/slog"
	"maps"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	core "github.com/trebi-ai/trebi-artifacts"

	"github.com/trebi-ai/trebi/internal/artifacts"
	"github.com/trebi-ai/trebi/internal/store"
)

// Limits of the usage. An app must stay fast, so a full queue loses its newest batch.
const (
	maxBatches    = 256
	maxWaiting    = 2000 // rows that wait for a write
	maxWriteRows  = 200  // of one transaction
	writeEvery    = 5 * time.Second
	maxUsageBytes = 512 // of one row
	maxUsageRows  = 100_000
	keepUsage     = 90 * 24 * time.Hour
	pruneRows     = 1000 // of one transaction
	visitGap      = 30 * time.Minute
	maxVisits     = 1000 // in memory
	maxClockLag   = 10 * time.Minute
	maxUsageList  = 10
	usageReaders  = 4
	stopWait      = 2 * time.Second
	usageOwner    = "owner" // the viewer of a machine with no admin person
)

// usageProblem is the kind of the row of a problem in a visit. The other kinds come from the page.
const usageProblem = "problem"

// OpenInsightsDB opens the file of Insights at path.
func OpenInsightsDB(path string) (*store.Store, error) {
	return store.OpenAux(path, insightsSchema())
}

// Insights keeps the usage of the apps. A page hands over a batch and never waits: one writer stores it later.
type Insights struct {
	st     *store.Store // nil: only the page log works
	apps   *Service
	zone   func() string
	log    *slog.Logger
	now    func() time.Time
	texts  *sourceTexts
	visits map[string]visit // the writer owns it, with waiting
	pages  chan pageBatch
	rows   chan usageRow // of the problem worker

	waiting []usageRow

	notifier  *Notifier // nil: nobody hears of a problem
	failures  chan failure
	desk      problemDesk // the problem worker owns it
	problemMu sync.Mutex  // one change of the problems at a time

	dropped sync.Map // the app to its *atomic.Int64, since the start
	open    sync.Map // the app to the count of its open problems
}

// pageBatch is one log.write call of a page.
type pageBatch struct {
	page  artifacts.AppPage
	trace string
	in    core.LogWriteArgs
	at    time.Time
}

// usageRow is one row of app_events. The visit comes at the write.
type usageRow struct {
	app     string
	at      time.Time
	viewer  string
	version int
	client  core.PageClient
	event   core.PageEvent
}

type visit struct {
	id   string
	last time.Time
}

// NewInsights makes the usage and the problems of the apps over the file st. zone names the time zone of the days. The error lines of apps go to it from now on.
func NewInsights(st *store.Store, apps *Service, zone func() string, notifier *Notifier) *Insights {
	log := slog.Default().With("source", "apps")
	i := &Insights{st: st, apps: apps, zone: zone, log: log, now: time.Now, notifier: notifier,
		texts: &sourceTexts{files: apps.files}, visits: map[string]visit{},
		pages: make(chan pageBatch, maxBatches), rows: make(chan usageRow, maxFailures), failures: make(chan failure, maxFailures),
		desk: problemDesk{maps: &sourceMaps{apps: apps, log: log, tried: map[string]bool{}}, traces: map[string]traceRef{},
			made: map[string][]time.Time{}, due: map[string]time.Time{}, told: map[string]time.Time{}}}
	if st != nil {
		if err := i.loadOpen(context.Background()); err != nil {
			log.Warn("app problems", "err", err)
		}
	}
	apps.insights = i
	return i
}

// insightsSchema is the schema of app-insights.db. A step that shipped does not change.
func insightsSchema() []string {
	return []string{`
CREATE TABLE app_events (
  artifact_id TEXT NOT NULL,
  at          BIGINT NOT NULL,           -- Unix milliseconds
  kind        TEXT NOT NULL,             -- page, click, form, track, problem
  viewer      TEXT NOT NULL,             -- person:<name>, guest:<session>, or owner
  visit       TEXT NOT NULL,
  version     INTEGER NOT NULL,
  route       TEXT NOT NULL DEFAULT '',
  page        TEXT NOT NULL DEFAULT '',
  mode        TEXT NOT NULL DEFAULT '',
  name        TEXT NOT NULL DEFAULT '',  -- label, event name, or problem id
  role        TEXT NOT NULL DEFAULT '',
  browser     TEXT NOT NULL DEFAULT '',
  os          TEXT NOT NULL DEFAULT '',
  size        TEXT NOT NULL DEFAULT '',
  fields_json TEXT NOT NULL DEFAULT ''
);
CREATE INDEX app_events_app_at ON app_events(artifact_id, at);
CREATE INDEX app_events_viewer ON app_events(artifact_id, viewer, at);
CREATE INDEX app_events_problem ON app_events(artifact_id, name, visit) WHERE kind='problem';

CREATE TABLE app_problems (
  id             TEXT PRIMARY KEY,
  artifact_id    TEXT NOT NULL,
  fingerprint    TEXT NOT NULL,
  state          TEXT NOT NULL DEFAULT 'open',   -- open, resolved, ignored
  source         TEXT NOT NULL,
  event          TEXT NOT NULL,
  title          TEXT NOT NULL,
  title_rank     INTEGER NOT NULL DEFAULT 0,
  page           TEXT NOT NULL DEFAULT '',
  count          INTEGER NOT NULL DEFAULT 0,
  first_seen     BIGINT NOT NULL,
  last_seen      BIGINT NOT NULL,
  first_version  INTEGER NOT NULL,
  last_version   INTEGER NOT NULL,
  fixed_in       INTEGER NOT NULL DEFAULT 0,
  came_back      INTEGER NOT NULL DEFAULT 0,
  changed_at     BIGINT NOT NULL DEFAULT 0,
  changed_by     TEXT NOT NULL DEFAULT '',
  notice_due     INTEGER NOT NULL DEFAULT 1,     -- 0 none, 1 waits, 2 the newest notice names it
  samples_json   TEXT NOT NULL DEFAULT '[]'
);
CREATE UNIQUE INDEX app_problems_print ON app_problems(artifact_id, fingerprint);
CREATE INDEX app_problems_state ON app_problems(artifact_id, state, last_seen);`}
}

// TakePage queues what a page sent, and gives the count of the lines that it took. It never waits: a full queue drops the batch.
func (i *Insights) TakePage(p artifacts.AppPage, trace string, in core.LogWriteArgs) int {
	lost, taken := in.Dropped, len(in.Lines)
	if taken+len(in.Events) == 0 {
		i.drop(p.ArtifactID, lost)
		return 0
	}
	select {
	case i.pages <- pageBatch{page: p, trace: trace, in: in, at: i.now()}:
	default:
		lost, taken = lost+len(in.Lines)+len(in.Events), 0
	}
	i.drop(p.ArtifactID, lost)
	return taken
}

// Run stores the batches and the problems until ctx ends. The problems have a worker of their own, because a source map is slow.
func (i *Insights) Run(ctx context.Context) {
	work := context.WithoutCancel(ctx) // a stop does not lose a batch
	stop, ended := make(chan struct{}), make(chan struct{})
	go func() { defer close(ended); i.solve(ctx, stop) }()
	var due <-chan time.Time
	var last time.Time
	for ctx.Err() == nil {
		if due == nil && len(i.waiting) > 0 {
			due = time.After(time.Until(last.Add(writeEvery)))
		}
		select {
		case b := <-i.pages:
			i.take(work, b)
		case r := <-i.rows:
			i.wait(r)
		case <-due:
			i.store(work)
			due, last = nil, time.Now()
		case <-ctx.Done():
		}
	}
	work, cancel := context.WithTimeout(work, stopWait)
	defer cancel()
	for len(i.pages) > 0 {
		i.take(work, <-i.pages)
	}
	close(stop)
	<-ended
	for len(i.rows) > 0 {
		i.wait(<-i.rows)
	}
	for len(i.waiting) > 0 {
		i.store(work)
	}
}

// usageViewer names who used the app. One person on two devices is one viewer.
func usageViewer(v artifacts.AppViewer) string {
	if v.Person != "" {
		return "person:" + v.Person
	}
	return cmp.Or(v.ID, usageOwner)
}

// viewerName is the name of a viewer for an admin. All guests have one name.
func viewerName(viewer string) (name string, guest bool) {
	if name, ok := strings.CutPrefix(viewer, "person:"); ok {
		return name, false
	}
	if viewer == usageOwner {
		return "This machine", false
	}
	return "Guests", true
}

// pageTime is the time ts of a page. A clock that is wrong gives the time of the batch.
func pageTime(ts string, batch time.Time) time.Time {
	t, err := time.Parse(time.RFC3339Nano, ts)
	if err != nil || t.After(batch) || batch.Sub(t) > maxClockLag {
		return batch
	}
	return t
}

func newID(prefix string) string {
	var b [8]byte
	_, _ = rand.Read(b[:]) // crypto/rand does not fail
	return prefix + hex.EncodeToString(b[:])
}

func (r usageRow) insert(ctx context.Context, tx *sql.Tx, visit string) error {
	e, fields := r.event, string(r.event.Fields)
	if len(e.Route)+len(e.Page)+len(e.Name)+len(fields)+len(r.viewer) > maxUsageBytes {
		fields = ""
	}
	if e.Kind == usageProblem {
		// One row for each problem and visit.
		var n int
		err := tx.QueryRowContext(ctx, `SELECT COUNT(*) FROM app_events WHERE artifact_id=? AND kind='problem' AND name=? AND visit=?`, r.app, e.Name, visit).Scan(&n)
		if err != nil || n > 0 {
			return err
		}
	}
	_, err := tx.ExecContext(ctx, `INSERT INTO app_events (artifact_id, at, kind, viewer, visit, version, route, page, mode, name, role, browser, os, size, fields_json)
		VALUES (?,?,?,?,?,?,?,?,?,?,?,?,?,?,?)`, r.app, r.at.UnixMilli(), e.Kind, r.viewer, visit, r.version, e.Route, e.Page, e.Mode, e.Name, e.Role,
		r.client.Browser, r.client.OS, r.client.Size, fields)
	return err
}

// Prune deletes the old usage, the rows over the limit, and what an app that is gone left.
func (i *Insights) Prune(ctx context.Context, now time.Time) (int, error) {
	if i.st == nil {
		return 0, nil
	}
	ids, err := i.appIDs(ctx)
	if err != nil {
		return 0, err
	}
	total := 0
	for _, id := range ids {
		before := now.Add(-keepUsage).UnixMilli()
		_, err := i.apps.Get(ctx, id)
		gone := errors.Is(err, artifacts.ErrNotFound)
		switch {
		case gone:
			before = 1 << 62
			if err := i.forget(ctx, id); err != nil {
				return total, err
			}
		case err != nil:
			return total, err
		default:
			var over int64
			err := i.st.DB().QueryRowContext(ctx, `SELECT at FROM app_events WHERE artifact_id=? ORDER BY at DESC LIMIT 1 OFFSET ?`, id, maxUsageRows).Scan(&over)
			if err != nil && !errors.Is(err, sql.ErrNoRows) {
				return total, err
			}
			before = max(before, over+1)
		}
		for n := int64(pruneRows); n == pruneRows; {
			res, err := i.st.DB().ExecContext(ctx, `DELETE FROM app_events WHERE rowid IN (SELECT rowid FROM app_events WHERE artifact_id=? AND at<? LIMIT ?)`, id, before, pruneRows)
			if err != nil {
				return total, err
			}
			if n, err = res.RowsAffected(); err != nil {
				return total, err
			}
			total += int(n)
		}
	}
	if total == 0 {
		return 0, nil
	}
	return total, i.st.IncrementalVacuum(ctx)
}

// UsageOpts selects a report of the usage.
type UsageOpts struct {
	Range string // 24h, 7d, 30d or 90d; 7d by default
	Names bool   // with the names of the people
}

// Usage is the use of one app in a range of time.
type Usage struct {
	Range string    `json:"range"`
	From  time.Time `json:"from"`
	To    time.Time `json:"to"`
	Names bool      `json:"names"`
	UsageTotals
	// ProblemVisits is the count of the visits with a problem.
	ProblemVisits int `json:"problem_visits"`
	// Before has the totals of the range before, or null when Trebi does not have all of it.
	Before *UsageTotals `json:"before"`
	// Days has one entry for each day, or for each hour of a range of 24h.
	Days      []UsageDay   `json:"days"`
	TopPages  []UsagePage  `json:"top_pages"`
	TopClicks []UsageClick `json:"top_clicks"`
	Events    []UsageEvent `json:"events"`
	// PeopleList is null without names. All guests are one entry.
	PeopleList []UsagePerson  `json:"people_list"`
	Browsers   []UsageBrowser `json:"browsers"`
	// Dropped counts the events that a busy page or a busy Trebi lost since Trebi started.
	Dropped int `json:"dropped"`
}

// UsageTotals are the counts of a range.
type UsageTotals struct {
	People   int `json:"people"`
	Visits   int `json:"visits"`
	Pages    int `json:"pages"`
	Problems int `json:"problems"`
}

// UsageDay is the count of the pages of one day. Date is 2026-12-26, or the start of the hour in RFC 3339.
type UsageDay struct {
	Date  string `json:"date"`
	Pages int    `json:"pages"`
}

// UsagePage is a page that people opened.
type UsagePage struct {
	Title string `json:"title"`
	Route string `json:"route"`
	Count int    `json:"count"`
}

// UsageClick is a button that people used.
type UsageClick struct {
	Label string `json:"label"`
	Count int    `json:"count"`
}

// UsageEvent is an event that the page names.
type UsageEvent struct {
	Name  string `json:"name"`
	Count int    `json:"count"`
}

// UsagePerson is one person, or all guests.
type UsagePerson struct {
	Name   string `json:"name"`
	Guest  bool   `json:"guest"`
	Visits int    `json:"visits"`
}

// UsageBrowser is a browser on a system.
type UsageBrowser struct {
	Browser string `json:"browser"`
	OS      string `json:"os"`
	Visits  int    `json:"visits"`
}

// usageRange is the time of a report: the hours or the days up to now.
type usageRange struct {
	days     int // 0: 24 hours
	from, to time.Time
}

func newUsageRange(name string, now time.Time) (usageRange, error) {
	days := map[string]int{"24h": 0, "7d": 7, "30d": 30, "90d": 90}
	n, ok := days[name]
	if !ok {
		return usageRange{}, &artifacts.InvalidError{Fields: []artifacts.FieldError{{Field: "range", Message: fmt.Sprintf("%q is not one of 24h, 7d, 30d and 90d", name)}}}
	}
	r := usageRange{days: n, to: now}
	if n == 0 {
		r.from = now.Truncate(time.Hour).Add(-23 * time.Hour)
	} else {
		r.from = time.Date(now.Year(), now.Month(), now.Day()-n+1, 0, 0, 0, 0, now.Location())
	}
	return r, nil
}

// before is the same time of the days before.
func (r usageRange) before() (from, to time.Time) {
	days := cmp.Or(r.days, 1)
	return r.from.AddDate(0, 0, -days), r.to.AddDate(0, 0, -days)
}

// next is the start of the entry after the one that starts at t.
func (r usageRange) next(t time.Time) time.Time {
	if r.days == 0 {
		return t.Add(time.Hour)
	}
	return t.AddDate(0, 0, 1)
}

func (r usageRange) label(t time.Time) string {
	if r.days == 0 {
		return t.Format(time.RFC3339)
	}
	return t.Format(time.DateOnly)
}

// Usage gives the use of an app. Errors: *artifacts.InvalidError on the field range, and artifacts.ErrUnavailable when the file did not open.
func (i *Insights) Usage(ctx context.Context, artifactID string, o UsageOpts) (Usage, error) {
	zone, err := time.LoadLocation(i.zone())
	if err != nil {
		zone = time.Local
	}
	name := cmp.Or(o.Range, "7d")
	r, err := newUsageRange(name, i.now().In(zone))
	if err != nil {
		return Usage{}, err
	}
	if i.st == nil {
		return Usage{}, artifacts.ErrUnavailable
	}
	out := Usage{Range: name, From: r.from, To: r.to, Names: o.Names}
	rows, err := i.usageRows(ctx, artifactID, r.from, r.to)
	if err != nil {
		return Usage{}, err
	}
	out.fill(rows, r)
	if !o.Names {
		out.PeopleList = nil
	}
	if out.Before, err = i.usageBefore(ctx, artifactID, r); err != nil {
		return Usage{}, err
	}
	if n, ok := i.dropped.Load(artifactID); ok {
		out.Dropped = int(n.(*atomic.Int64).Load())
	}
	return out, nil
}

func (i *Insights) drop(artifactID string, n int) {
	if n <= 0 {
		return
	}
	count, _ := i.dropped.LoadOrStore(artifactID, new(atomic.Int64))
	count.(*atomic.Int64).Add(int64(n))
}

// wait keeps r for the next write.
func (i *Insights) wait(r usageRow) {
	if len(i.waiting) >= maxWaiting {
		i.drop(r.app, 1)
		return
	}
	i.waiting = append(i.waiting, r)
}

// take writes the lines of b to the page log, and keeps its events for the next write.
func (i *Insights) take(ctx context.Context, b pageBatch) {
	id := b.page.ArtifactID
	a, err := i.apps.Get(ctx, id)
	if err != nil {
		i.warn(ctx, "app page batch", id, err)
		return
	}
	var lines []LogLine
	var raw []core.PageLogLine
	for _, line := range b.in.Lines {
		x := pageLine(cmp.Or(b.page.Viewer.ID, usageOwner), b.trace, line)
		// The page reports a held call as a failure. It only waits for a person.
		if x.Event != "bridge.fail" || x.Fields["code"] != artifacts.CodeHeld {
			lines, raw = append(lines, x), append(raw, line)
		}
	}
	if err := i.apps.applog.writePages(ctx, id, lines); err != nil {
		i.warn(ctx, "app page log", id, err)
	}
	if i.st == nil {
		return
	}
	version := b.in.Version
	if version < 1 || version > a.Version {
		version = a.Version
	}
	texts := pageTexts{source: i.texts, app: a, version: version}
	for _, f := range b.pageFailures(ctx, lines, raw, texts) {
		i.offer(f)
	}
	for _, e := range b.in.Events {
		if e = texts.event(ctx, e); e.Kind == "track" && e.Name == "" {
			continue
		}
		i.wait(usageRow{app: id, at: pageTime(e.TS, b.at), viewer: usageViewer(b.page.Viewer), version: version, client: b.in.Client, event: e})
	}
}

func (i *Insights) warn(ctx context.Context, msg, artifactID string, err error) {
	if err != nil && ctx.Err() == nil {
		i.log.WarnContext(ctx, msg, "artifact_id", artifactID, "err", err)
	}
}

// store writes the oldest rows that wait, in one transaction.
func (i *Insights) store(ctx context.Context) {
	rows := i.waiting[:min(len(i.waiting), maxWriteRows)]
	if len(rows) == 0 {
		return
	}
	err := i.st.WithTx(ctx, func(tx *sql.Tx) error {
		for _, r := range rows {
			v, err := i.visit(ctx, tx, r)
			if err != nil {
				return err
			}
			if err := r.insert(ctx, tx, v); err != nil {
				return err
			}
		}
		return nil
	})
	if err != nil {
		clear(i.visits) // the file does not have the new ones
		i.warn(ctx, "app usage", rows[0].app, err)
		for _, r := range rows {
			i.drop(r.app, 1)
		}
	}
	i.waiting = slices.Clone(i.waiting[len(rows):])
}

// visit is the visit of r: the last one of the same viewer in the same browser, or a new one after a gap.
func (i *Insights) visit(ctx context.Context, tx *sql.Tx, r usageRow) (string, error) {
	key := strings.Join([]string{r.app, r.viewer, r.client.Browser, r.client.OS}, "|")
	v, ok := i.visits[key]
	if !ok {
		var at int64
		err := tx.QueryRowContext(ctx, `SELECT visit, at FROM app_events WHERE artifact_id=? AND viewer=? AND browser=? AND os=? AND at>? ORDER BY at DESC LIMIT 1`,
			r.app, r.viewer, r.client.Browser, r.client.OS, r.at.Add(-visitGap).UnixMilli()).Scan(&v.id, &at)
		if err != nil && !errors.Is(err, sql.ErrNoRows) {
			return "", err
		}
		v.last = time.UnixMilli(at)
	}
	if v.id == "" || r.at.Sub(v.last) >= visitGap {
		v = visit{id: newID("vis_")}
	}
	if r.at.After(v.last) {
		v.last = r.at
	}
	if len(i.visits) >= maxVisits {
		clear(i.visits) // the rows have them
	}
	i.visits[key] = v
	return v.id, nil
}

// appIDs lists the apps that have rows.
func (i *Insights) appIDs(ctx context.Context) ([]string, error) {
	rows, err := i.st.DB().QueryContext(ctx, `SELECT DISTINCT artifact_id FROM app_events UNION SELECT DISTINCT artifact_id FROM app_problems`)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []string
	for rows.Next() {
		var id string
		if err := rows.Scan(&id); err != nil {
			return nil, err
		}
		out = append(out, id)
	}
	return out, rows.Err()
}

// usageBefore is the totals of the range before r, or nil when Trebi does not have all of it.
func (i *Insights) usageBefore(ctx context.Context, artifactID string, r usageRange) (*UsageTotals, error) {
	from, to := r.before()
	if r.to.Sub(from) > keepUsage {
		return nil, nil
	}
	var oldest sql.NullInt64
	if err := i.st.DB().QueryRowContext(ctx, `SELECT MIN(at) FROM app_events WHERE artifact_id=?`, artifactID).Scan(&oldest); err != nil {
		return nil, err
	}
	if !oldest.Valid || oldest.Int64 > from.UnixMilli() {
		return nil, nil
	}
	rows, err := i.usageRows(ctx, artifactID, from, to)
	if err != nil {
		return nil, err
	}
	var u Usage
	u.fill(rows, usageRange{days: r.days, from: from, to: to})
	return &u.UsageTotals, nil
}

// storedEvent is what a report reads from a row.
type storedEvent struct {
	at                                                            int64
	kind, viewer, visit, route, page, mode, name, browser, system string
}

// usageRows reads the rows of a range. Parts of the range run at the same time, because the read is the slow part of a report.
func (i *Insights) usageRows(ctx context.Context, artifactID string, from, to time.Time) ([]storedEvent, error) {
	parts := make([][]storedEvent, usageReaders)
	errs := make([]error, usageReaders)
	start, end := from.UnixMilli(), to.UnixMilli()+1
	step := (end-start)/usageReaders + 1
	var wg sync.WaitGroup
	for n := range parts {
		wg.Go(func() {
			first := start + int64(n)*step
			parts[n], errs[n] = i.usagePart(ctx, artifactID, first, min(first+step, end))
		})
	}
	wg.Wait()
	return slices.Concat(parts...), errors.Join(errs...)
}

func (i *Insights) usagePart(ctx context.Context, artifactID string, from, to int64) ([]storedEvent, error) {
	rows, err := i.st.DB().QueryContext(ctx, `SELECT at, kind, viewer, visit, route, page, mode, name, browser, os FROM app_events WHERE artifact_id=? AND at>=? AND at<?`, artifactID, from, to)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []storedEvent
	for rows.Next() {
		var e storedEvent
		if err := rows.Scan(&e.at, &e.kind, &e.viewer, &e.visit, &e.route, &e.page, &e.mode, &e.name, &e.browser, &e.system); err != nil {
			return nil, err
		}
		out = append(out, e)
	}
	return out, rows.Err()
}

// fill counts the rows of r.
func (u *Usage) fill(rows []storedEvent, r usageRange) {
	type client struct{ browser, system string }
	type person struct {
		name  string
		guest bool
	}
	visits, problems := map[string]storedEvent{}, map[string]bool{}
	pages, names := map[UsagePage]int{}, map[string]map[string]int{"click": {}, "form": {}, "track": {}, usageProblem: {}}
	quarters := map[int64]int{}
	for _, e := range rows {
		if e.viewer != "" { // an error of the service has no viewer
			visits[e.visit] = e
			if e.kind == usageProblem {
				problems[e.visit] = true
			}
		}
		switch {
		case e.kind == "page":
			u.Pages++
			quarters[e.at/quarterMS]++
			pages[UsagePage{Title: cmp.Or(pageName(e.page, e.mode), e.route), Route: e.route}]++
		case e.name != "":
			names[e.kind][e.name]++
		}
	}
	u.Visits, u.Problems, u.ProblemVisits = len(visits), len(names[usageProblem]), len(problems)
	viewers, people, clients := map[string]bool{}, map[person]int{}, map[client]int{}
	for _, e := range visits {
		viewers[e.viewer] = true
		clients[client{cmp.Or(e.browser, "other"), cmp.Or(e.system, "other")}]++
		name, guest := viewerName(e.viewer)
		people[person{name, guest}]++
	}
	u.People = len(viewers)
	for label, n := range names["form"] {
		names["click"][label] += n
	}
	u.TopPages = topOf(pages, func(p UsagePage, n int) UsagePage { p.Count = n; return p })
	u.TopClicks = topOf(names["click"], func(label string, n int) UsageClick { return UsageClick{label, n} })
	u.Events = topOf(names["track"], func(name string, n int) UsageEvent { return UsageEvent{name, n} })
	u.PeopleList = topOf(people, func(p person, n int) UsagePerson { return UsagePerson{p.name, p.guest, n} })
	u.Browsers = topOf(clients, func(c client, n int) UsageBrowser { return UsageBrowser{c.browser, c.system, n} })

	u.Days = []UsageDay{}
	for t := r.from; t.Before(r.to); t = r.next(t) {
		day := UsageDay{Date: r.label(t)}
		for q, end := t.UnixMilli()/quarterMS, r.next(t).UnixMilli()/quarterMS; q < end; q++ {
			day.Pages += quarters[q]
		}
		u.Days = append(u.Days, day)
	}
}

// quarterMS is the largest time that is a part of a day in each time zone.
const quarterMS = int64(15 * time.Minute / time.Millisecond)

// topOf gives the entries with the highest counts, highest first.
func topOf[K comparable, T any](counts map[K]int, entry func(K, int) T) []T {
	keys := slices.SortedFunc(maps.Keys(counts), func(a, b K) int {
		return cmp.Or(counts[b]-counts[a], strings.Compare(fmt.Sprint(a), fmt.Sprint(b)))
	})
	out := []T{}
	for _, k := range keys[:min(len(keys), maxUsageList)] {
		out = append(out, entry(k, counts[k]))
	}
	return out
}

// pageName is the name of a view with its mode, or "" for a view with no label.
func pageName(label, mode string) string {
	if label == "" {
		return ""
	}
	return label + map[string]string{"item": " · one item", "new": " · new", "edit": " · edit"}[mode]
}
