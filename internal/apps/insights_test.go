package apps

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	core "github.com/trebi-ai/trebi-artifacts"

	"github.com/trebi-ai/trebi/internal/artifacts"
	"github.com/trebi-ai/trebi/internal/waittest"
)

// insightsRig has the app movies, and its own clock.
type insightsRig struct {
	*appServices
	in  *Insights
	id  string
	now time.Time
}

const moviesManifest = `{"schema":"trebi-app/1","kind":"app","title":"Movie Manager","entry":"index.html"}`

// settle stores what waits: a run that ends stores it at once.
func (r *insightsRig) settle() {
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	r.in.Run(ctx)
}

var phoneOfEmma = artifacts.AppViewer{ID: "person:Emma", Person: "Emma", Role: "member", Remote: true} //nolint:gochecknoglobals // read-only

// send gives events of the page to Trebi at the time of the rig.
func (r *insightsRig) send(v artifacts.AppViewer, browser string, events ...core.PageEvent) {
	for i := range events {
		events[i].TS = r.now.Format(time.RFC3339Nano)
	}
	r.in.TakePage(artifacts.AppPage{ArtifactID: r.id, N: 1, Viewer: v}, "tr_1",
		core.LogWriteArgs{Events: events, Version: 1, Client: core.PageClient{Browser: browser, OS: "mac", Size: "desktop"}})
	r.settle()
}

func (r *insightsRig) usage(t *testing.T, o UsageOpts) Usage {
	t.Helper()
	u, err := r.in.Usage(t.Context(), r.id, o)
	if err != nil {
		t.Fatal(err)
	}
	return u
}

func TestIntakeNeverBlocks(t *testing.T) {
	r := newInsightsRig(t)
	page := artifacts.AppPage{ArtifactID: r.id, N: 1}
	in := core.LogWriteArgs{Lines: []core.PageLogLine{{Event: "page.note"}}, Events: []core.PageEvent{openMovies(), openMovies()}}
	for n := range maxBatches {
		if got := r.in.TakePage(page, "", in); got != 1 {
			t.Fatalf("batch %d: %d lines", n, got)
		}
	}
	done := make(chan int)
	go func() { done <- r.in.TakePage(page, "", in) }()
	select {
	case n := <-done:
		if n != 0 {
			t.Fatalf("a full queue took %d lines", n)
		}
	case <-time.After(waittest.D(waittest.Default)):
		t.Fatal("a full queue holds up the page")
	}
	in.Dropped = 4
	r.in.TakePage(page, "", in)
	if u := r.usage(t, UsageOpts{}); u.Dropped != 3+7 {
		t.Fatalf("dropped %d", u.Dropped)
	}
}

// intakeBridge answers the page bridge as the server does for log.write.
type intakeBridge struct{ in *Insights }

func (b intakeBridge) ServeAppBridge(w http.ResponseWriter, r *http.Request, p artifacts.AppPage) {
	b.in.TakePage(p, TraceFrom(r.Context()), core.LogWriteArgs{Lines: []core.PageLogLine{{Event: "page.note"}}, Events: []core.PageEvent{openMovies()}})
}

func TestIntakeSlowStore(t *testing.T) {
	l, s, a := newListener(t, ListenerOptions{})
	rec := s.withRecords(t)
	shop, err := saveAs(s, "ws1", "shop", map[string]string{"trebi.json": exportManifest, "index.html": "<!doctype html><title>Shop</title>"}, userOrigin)
	if err != nil {
		t.Fatal(err)
	}
	in := newInsights(t, s.apps, "UTC")
	backend := newFakeBackend(t, http.StatusOK)
	l.SetBackends(&fakeBackends{addr: backend.Listener.Addr().String()})
	l.SetBridge(intakeBridge{in})
	ctx, cancel := context.WithCancel(context.Background())
	ended := make(chan struct{})
	go func() { defer close(ended); in.Run(ctx) }()
	defer func() { cancel(); <-ended }()

	held, release := make(chan struct{}), make(chan struct{})
	freed := make(chan error, 1)
	go func() {
		freed <- in.st.WithTx(context.Background(), func(*sql.Tx) error { close(held); <-release; return nil })
	}()
	<-held
	free := time.AfterFunc(waittest.D(2*time.Second), func() { close(release) })
	for n := range 5 {
		for name, call := range map[string]func() error{
			"bridge": func() error {
				return okay(bridgeCall(l, http.MethodPost, "/apps/designs/_trebi/bridge", "application/json", nil))
			},
			"page":  func() error { return okay(serve(l, http.MethodGet, "/apps/designs/", nil)) },
			"proxy": func() error { return okay(serve(l, http.MethodGet, "/apps/designs/api/x", nil)) },
			"record": func() error {
				_, err := rec.Add(t.Context(), shop.ArtifactID, "car", core.RecordWrite{ID: fmt.Sprintf("c%d", n), Fields: nil}, exportWho)
				return err
			},
			"log line": func() error {
				_, err := s.apps.AppLog().Write(t.Context(), a.ArtifactID, LogLine{Level: LogError, Event: "x"})
				return err
			},
		} {
			start := time.Now()
			if err := call(); err != nil {
				t.Fatalf("%s: %v", name, err)
			}
			if took := time.Since(start); took > waittest.D(time.Second) {
				t.Errorf("%s waits %s for the store", name, took)
			}
		}
	}
	if !free.Stop() {
		t.Fatal("the store was free before the last call")
	}
	close(release)
	if err := <-freed; err != nil {
		t.Fatal(err)
	}
}

func TestIntakeStartsNoService(t *testing.T) {
	r := newSupRig(t, testSupOptions(), true)
	v, err := saveApp(r.appServices, "ws1", "run-1", "designs", listenerFiles())
	if err != nil {
		t.Fatal(err)
	}
	before, starts := r.sup.Status(v.ArtifactID), len(r.bun.calls(t, "run"))
	in := newInsights(t, r.apps, "UTC")
	in.TakePage(artifacts.AppPage{ArtifactID: v.ArtifactID, N: 1}, "", core.LogWriteArgs{
		Lines: []core.PageLogLine{{Level: "error", Event: "page.error", Err: "boom"}}, Events: []core.PageEvent{openMovies()}})
	(&insightsRig{in: in}).settle()
	if u, err := in.Usage(t.Context(), v.ArtifactID, UsageOpts{}); err != nil || u.Pages != 1 {
		t.Fatalf("the usage: %+v %v", u, err)
	}
	if after := r.sup.Status(v.ArtifactID); after != before || len(r.bun.calls(t, "run")) != starts {
		t.Fatalf("the service went from %+v to %+v", before, after)
	}
}

func TestUsageVisits(t *testing.T) {
	r := newInsightsRig(t)
	guest := artifacts.AppViewer{ID: "guest:1", Role: "guest", Guest: true, Remote: true}
	for _, step := range []struct {
		wait    time.Duration
		viewer  artifacts.AppViewer
		browser string
		visits  int
		people  int
	}{
		{0, phoneOfEmma, "safari", 1, 1},
		{29 * time.Minute, phoneOfEmma, "safari", 1, 1},
		{31 * time.Minute, phoneOfEmma, "safari", 2, 1},
		{0, phoneOfEmma, "chrome", 3, 1},
		// The same person on this machine.
		{time.Minute, artifacts.AppViewer{Person: "Emma", Role: "admin"}, "safari", 3, 1},
		{0, artifacts.AppViewer{Role: "admin"}, "safari", 4, 2},
		{0, guest, "safari", 5, 3},
		{0, artifacts.AppViewer{ID: "guest:2", Role: "guest", Guest: true, Remote: true}, "safari", 6, 4},
	} {
		r.now = r.now.Add(step.wait)
		r.send(step.viewer, step.browser, openMovies())
		// A restart of Trebi keeps a visit.
		clear(r.in.visits)
		if u := r.usage(t, UsageOpts{}); u.Visits != step.visits || u.People != step.people {
			t.Fatalf("%+v: %d visits of %d people", step, u.Visits, u.People)
		}
	}
	u := r.usage(t, UsageOpts{Names: true})
	if want := []UsagePerson{{"Emma", false, 3}, {"Guests", true, 2}, {"This machine", false, 1}}; !slices.Equal(u.PeopleList, want) {
		t.Errorf("the people: %+v", u.PeopleList)
	}
	if want := []UsagePage{{"Movies", "#/movies", 8}}; !slices.Equal(u.TopPages, want) {
		t.Errorf("the pages: %+v", u.TopPages)
	}
	if u := r.usage(t, UsageOpts{}); u.PeopleList != nil || u.Names {
		t.Errorf("names with no right: %+v", u.PeopleList)
	}
	if u := r.usage(t, UsageOpts{Range: "24h"}); len(u.Days) != 24 || u.Days[23].Date != "2026-12-26T16:00:00Z" || u.Days[23].Pages+u.Days[22].Pages != 8 {
		t.Errorf("the hours: %+v", u.Days)
	}
	var invalid *artifacts.InvalidError
	if _, err := r.in.Usage(t.Context(), r.id, UsageOpts{Range: "1y"}); !errors.As(err, &invalid) || invalid.Fields[0].Field != "range" {
		t.Errorf("a bad range: %v", err)
	}
}

// TestUsageClockChange counts a day of 25 hours in New York.
func TestUsageClockChange(t *testing.T) {
	r := newInsightsRig(t)
	r.in.zone = func() string { return "America/New_York" }
	for _, at := range []string{"2026-11-01T03:59:00Z", "2026-11-01T04:01:00Z", "2026-11-02T04:59:00Z", "2026-11-02T05:01:00Z"} {
		r.now, _ = time.Parse(time.RFC3339, at)
		r.send(phoneOfEmma, "safari", openMovies())
	}
	days := r.usage(t, UsageOpts{}).Days
	if want := []UsageDay{{"2026-10-31", 1}, {"2026-11-01", 2}, {"2026-11-02", 1}}; len(days) != 7 || !slices.Equal(days[4:], want) {
		t.Fatalf("the days: %+v", days)
	}
}

func TestUsageTextNotInSource(t *testing.T) {
	r := newInsightsRig(t)
	click := func(name, from string) core.PageEvent {
		return core.PageEvent{Kind: "click", Route: "/apps/movies/", Name: name, From: from, Role: "button"}
	}
	fields := func(raw string) core.PageEvent {
		return core.PageEvent{Kind: "track", Route: "/apps/movies/", Name: "movie.shared", Fields: json.RawMessage(raw)}
	}
	for _, c := range []struct {
		name string
		in   core.PageEvent
		want string // route|page|name|role|fields
	}{
		{"a label", click("Show poster", "text"), "/||Show poster|button|"},
		{"an escaped label", click("Tom & Jerry", "text"), "/||Tom & Jerry|button|"},
		{"a label that is not there", click("Emma Smith", "text"), "/|||button|"},
		{"a name inside a longer word", click("Emma", "attr"), "/|||button|"},
		{"a number", click("5", "text"), "/|||button|"},
		{"a kit label", click("Show more", "kit"), "/||Show more|button|"},
		{"a role that no page has", core.PageEvent{Kind: "click", Role: "Emma"}, "||||"},
		{"a page title", core.PageEvent{Kind: "page", Route: "/apps/movies/#/movies", Page: "Movies"}, "#/movies|Movies|||"},
		{"a title of a record", core.PageEvent{Kind: "page", Route: "/apps/movies/#/movies", Page: "Emma Smith"}, "#/movies||||"},
		{"a word of a route", core.PageEvent{Kind: "page", Route: "/apps/movies/index.html#/emma-smith/edit"}, "index.html#/:id/edit||||"},
		{"a word of a path", core.PageEvent{Kind: "page", Route: "/apps/movies/emma%20smith/movies?q=emma"}, ":id/movies||||"},
		{"fields", fields(`{"genre":"Drama","stars":5,"by":"Emma","Emma Smith":1,"list":["Emma"]}`), `/||movie.shared||{"genre":"Drama","stars":5}`},
	} {
		if _, err := r.in.st.DB().Exec(`DELETE FROM app_events`); err != nil {
			t.Fatal(err)
		}
		r.send(phoneOfEmma, "safari", c.in)
		var route, page, name, role, fields string
		if err := r.in.st.DB().QueryRow(`SELECT route, page, name, role, fields_json FROM app_events`).Scan(&route, &page, &name, &role, &fields); err != nil {
			t.Fatalf("%s: %v", c.name, err)
		}
		if got := strings.Join([]string{route, page, name, role, fields}, "|"); got != c.want {
			t.Errorf("%s: %s, want %s", c.name, got, c.want)
		}
	}
	// An event with no name says nothing.
	r.send(phoneOfEmma, "safari", core.PageEvent{Kind: "track", Name: "emma.smith"})
	if u := r.usage(t, UsageOpts{}); len(u.Events) != 1 {
		t.Errorf("the events: %+v", u.Events)
	}
	// A save can change the files of the newest version.
	nextVersion(t, r.appServices, r.id, withFile(moviesFiles(), "app.js", `show("Rate it")`), userOrigin)
	r.send(phoneOfEmma, "safari", click("Rate it", "text"))
	if u := r.usage(t, UsageOpts{}); len(u.TopClicks) != 1 || u.TopClicks[0].Label != "Rate it" {
		t.Errorf("a new label: %+v", u.TopClicks)
	}
}

func TestUsageBefore(t *testing.T) {
	r := newInsightsRig(t)
	end := r.now
	for _, days := range []int{10, 9, 1} {
		r.now = end.AddDate(0, 0, -days)
		r.send(phoneOfEmma, "safari", openMovies())
	}
	r.now = end
	if u := r.usage(t, UsageOpts{Range: "7d"}); u.Pages != 1 || u.Before != nil {
		t.Fatalf("an app with 10 days: %+v before %+v", u.UsageTotals, u.Before)
	}
	r.now = end.AddDate(0, 0, 4) // the 14 days start after the first row
	if u := r.usage(t, UsageOpts{Range: "7d"}); u.Before == nil || *u.Before != (UsageTotals{People: 1, Visits: 1, Pages: 1}) {
		t.Fatalf("the range before: %+v", u.Before)
	}
	if u := r.usage(t, UsageOpts{Range: "90d"}); u.Before != nil || u.Pages != 3 {
		t.Fatalf("90 days: %+v before %+v", u.UsageTotals, u.Before)
	}
}

// fill adds n clicks of 40 people, one each minute up to now.
func (r *insightsRig) fill(t *testing.T, id string, n int) {
	t.Helper()
	if waittest.Scale() > 1 && n > 1000 {
		t.Skip("a race build is too slow for this many rows")
	}
	if _, err := r.in.st.DB().Exec(`WITH RECURSIVE n(i) AS (SELECT 0 UNION ALL SELECT i+1 FROM n WHERE i<?)
		INSERT INTO app_events (artifact_id, at, kind, viewer, visit, version, route, page, name, role, browser, os, size)
		SELECT ?, ?-i*60000, CASE WHEN i%3=0 THEN 'page' ELSE 'click' END, 'person:P'||(i/20%40), 'vis_'||(i/20), 8, '#/view'||(i%12), 'View '||(i%12),
		CASE WHEN i%3=0 THEN '' ELSE 'Button '||(i%30) END, 'button', 'safari', 'iphone', 'phone' FROM n`, n-1, id, r.now.UnixMilli()); err != nil {
		t.Fatal(err)
	}
}

func TestUsageReadTime(t *testing.T) {
	r := newInsightsRig(t)
	r.fill(t, r.id, maxUsageRows)
	limit, best := waittest.D(150*time.Millisecond), time.Hour
	// Other work on the machine makes a read slow, so the best one counts.
	for first := time.Now(); best > limit && time.Since(first) < waittest.D(waittest.Default); {
		start := time.Now()
		if u := r.usage(t, UsageOpts{Range: "90d"}); u.People != 40 || u.Pages != 33334 || u.Visits != 5000 {
			t.Fatalf("the report: %+v", u.UsageTotals)
		}
		best = min(best, time.Since(start))
	}
	t.Logf("%d rows: %s", maxUsageRows, best)
	if best > limit {
		t.Errorf("the report takes %s", best)
	}
}

func TestInsightsPrune(t *testing.T) {
	r := newInsightsRig(t)
	r.fill(t, r.id, maxUsageRows+1500)
	r.fill(t, "art_gone", 10)
	count := func(id string) (n int) {
		t.Helper()
		if err := r.in.st.DB().QueryRow(`SELECT COUNT(*) FROM app_events WHERE artifact_id=?`, id).Scan(&n); err != nil {
			t.Fatal(err)
		}
		return n
	}
	if n, err := r.in.Prune(t.Context(), r.now); err != nil || n != 1510 || count(r.id) != maxUsageRows || count("art_gone") != 0 {
		t.Fatalf("the row limit: %d %v, %d rows stay", n, err, count(r.id))
	}
	if _, err := r.in.Prune(t.Context(), r.now.Add(keepUsage-9*time.Minute)); err != nil || count(r.id) != 10 {
		t.Fatalf("the age: %v, %d rows stay", err, count(r.id))
	}
}

// TestInsightsWithNoFile proves that a page still writes its log when the file did not open.
func TestInsightsWithNoFile(t *testing.T) {
	r := newInsightsRig(t)
	r.in = NewInsights(nil, r.apps, func() string { return "UTC" }, nil)
	r.in.TakePage(artifacts.AppPage{ArtifactID: r.id, N: 1}, "tr_1", core.LogWriteArgs{Lines: []core.PageLogLine{{Event: "page.note"}}, Events: []core.PageEvent{openMovies()}})
	r.settle()
	if lines, _, err := r.apps.Logs(t.Context(), r.id, LogQuery{}); err != nil || len(lines) != 1 {
		t.Errorf("the page log: %+v %v", lines, err)
	}
	if _, err := r.in.Usage(t.Context(), r.id, UsageOpts{}); !errors.Is(err, artifacts.ErrUnavailable) {
		t.Errorf("the usage: %v", err)
	}
	if _, err := r.in.Prune(t.Context(), r.now); err != nil {
		t.Error(err)
	}
}

func moviesFiles() map[string]string {
	return map[string]string{
		"trebi.json": moviesManifest,
		"index.html": `<!doctype html><title>Movies</title><t-app></t-app>
<button>Show poster</button><button>Tom &amp; Jerry</button><a href="#/movies">Movies</a>
<script>trebi.track("movie.shared", { genre: "Drama", stars: 5 }); customer = "Emmanuel";</script>`,
	}
}

func newInsightsRig(t *testing.T) *insightsRig {
	t.Helper()
	r := &insightsRig{appServices: newAppServices(t, true, Options{}), now: time.Date(2026, 12, 26, 15, 0, 0, 0, time.UTC)}
	v, err := saveAs(r.appServices, "ws1", "movies", moviesFiles(), userOrigin)
	if err != nil {
		t.Fatal(err)
	}
	r.id, r.in = v.ArtifactID, newInsights(t, r.apps, "UTC")
	r.in.now = func() time.Time { return r.now }
	return r
}

func newInsights(t *testing.T, s *Service, zone string) *Insights {
	t.Helper()
	st, err := OpenInsightsDB(filepath.Join(t.TempDir(), "app-insights.db"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = st.Close() })
	return NewInsights(st, s, func() string { return zone }, nil)
}

func openMovies() core.PageEvent {
	return core.PageEvent{Kind: "page", Route: "/apps/movies/#/movies", Page: "Movies"}
}

func okay(w *httptest.ResponseRecorder) error {
	if w.Code != http.StatusOK {
		return fmt.Errorf("%d %s", w.Code, w.Body.String())
	}
	return nil
}
