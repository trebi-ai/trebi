package apps

import (
	"context"
	"errors"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/trebi-ai/trebi/internal/alerts"
	"github.com/trebi-ai/trebi/internal/schedule"
	"github.com/trebi-ai/trebi/internal/waittest"
)

func TestParseWhen(t *testing.T) {
	t.Parallel()
	for text, want := range map[string]string{
		"each day at 07:00":                  "0 7 * * *",
		"every monday, thursday at 18:30":    "30 18 * * 1,4",
		"each weekday at 08:00":              "0 8 * * 1-5",
		"each month on day 1 at 09:00":       "0 9 1 * *",
		"each 2 hours":                       "@every 2h",
		"each 5 minutes":                     "@every 5m",
		"0 7 * * *":                          "0 7 * * *",
		"each 1 minutes":                     "",
		"each day at 24:00":                  "",
		"each monday thursday at 18:30":      "",
		"each month on day 32 at 09:00":      "",
		"tomorrow":                           "",
		"":                                   "",
		"CRON_TZ=Europe/Paris 0 7 * * * ...": "",
	} {
		got, err := ParseWhen(text)
		if got != want || (want == "") != errors.Is(err, ErrBadWhen) {
			t.Errorf("ParseWhen(%q) = %q, %v; want %q", text, got, err, want)
		}
	}
}

func TestManifestSchedules(t *testing.T) {
	t.Parallel()
	one := func(name, key, value string) map[string]any {
		return map[string]any{"name": name, "when": "each day at 07:00", key: value}
	}
	many := make([]any, 21)
	for i := range many {
		many[i] = one("s"+string(rune('a'+i)), "call", "/api/daily")
	}
	both := one("a", "call", "/api/daily")
	both["tool"] = "x"
	for _, c := range []struct {
		name  string
		list  []any
		field string
	}{
		{"a call", []any{one("a", "call", "/api/daily")}, ""},
		{"both tool and call", []any{both}, "manifest.schedules[0].tool"},
		{"an unknown tool", []any{one("a", "tool", "nope")}, "manifest.schedules[0].tool"},
		{"a call outside the routes", []any{one("a", "call", "/admin")}, "manifest.schedules[0].call"},
		{"a call that leaves the route", []any{one("a", "call", "/api/../admin")}, "manifest.schedules[0].call"},
		{"21 schedules", many, "manifest.schedules"},
		{"a duplicate name", []any{one("a", "call", "/api/x"), one("a", "call", "/api/y")}, "manifest.schedules[1].name"},
		{"a bad zone", []any{map[string]any{"name": "a", "when": "each 2 hours", "call": "/api/x", "timezone": "Mars/Base"}}, "manifest.schedules[0].timezone"},
	} {
		_, errs := ParseManifest([]byte(withManifest(t, shopManifest, func(m map[string]any) { m["schedules"] = c.list })))
		if (c.field == "" && len(errs) != 0) || (c.field != "" && (len(errs) != 1 || errs[0].Field != c.field)) {
			t.Errorf("%s: %+v, want %q", c.name, errs, c.field)
		}
	}
}

func TestManifestOn(t *testing.T) {
	t.Parallel()
	on := func(event, key, value string) []any {
		return []any{map[string]any{"events": []any{event}, key: value}}
	}
	both := on("run.failed", "call", "/api/x")
	both[0].(map[string]any)["tool"] = "x"
	for _, c := range []struct {
		name  string
		list  []any
		field string
	}{
		{"records and runs", []any{map[string]any{"events": []any{"app.car-care.service.*", "app.*.*.removed", "run.failed"}, "call": "/api/x"}}, ""},
		{"a bad pattern", on("app.car-care.*", "call", "/api/x"), "manifest.on[0].events"},
		{"inbox.created", on("inbox.created", "call", "/api/x"), "manifest.on[0].events"},
		{"both tool and call", both, "manifest.on[0].tool"},
		{"a call outside the routes", on("run.failed", "call", "/admin"), "manifest.on[0].call"},
		{"11 entries", slices.Repeat(on("run.failed", "call", "/api/x"), 11), "manifest.on"},
	} {
		_, errs := ParseManifest([]byte(withManifest(t, shopManifest, func(m map[string]any) { m["on"] = c.list })))
		if (c.field == "" && len(errs) != 0) || (c.field != "" && (len(errs) != 1 || errs[0].Field != c.field)) {
			t.Errorf("%s: %+v, want %q", c.name, errs, c.field)
		}
	}
}

// addrBackend is a service that always runs at addr.
type addrBackend struct {
	addr     string
	released chan struct{}
}

func (b addrBackend) Acquire(context.Context, string) (string, func(), error) {
	return b.addr, func() { b.released <- struct{}{} }, nil
}

// withSchedules wires the schedule rows, and gives a runner with a stand-in for the Inbox.
func (s *appServices) withSchedules(t *testing.T, back backends) (*ScheduleRunner, *fakeInbox) {
	t.Helper()
	s.apps.opts.Schedules = schedule.New(s.st)
	inbox := &fakeInbox{}
	r := NewScheduleRunner(s.apps, back, inbox)
	t.Cleanup(r.Close)
	return r, inbox
}

// scheduleRows waits for n rows of the schedules in the activity, newest first.
func (s *appServices) scheduleRows(t *testing.T, id string, n int) []Activity {
	t.Helper()
	var out []Activity
	waittest.Until(t, "the activity of the schedule", func() bool {
		rows, err := s.apps.Activity(context.Background(), id, ActivityOpts{})
		if err != nil {
			t.Fatal(err)
		}
		out = slices.DeleteFunc(rows, func(a Activity) bool {
			return a.Kind != ActivityScheduleRun && a.Kind != ActivityScheduleSkipped
		})
		return len(out) >= n
	})
	return out
}

func TestScheduleCall(t *testing.T) {
	s := newAppServices(t, true, Options{})
	got := make(chan *http.Request, 10)
	status := make(chan int, 10)
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		got <- r.Clone(context.Background())
		w.WriteHeader(<-status)
	}))
	t.Cleanup(srv.Close)
	back := addrBackend{addr: strings.TrimPrefix(srv.URL, "http://"), released: make(chan struct{}, 10)}
	r, inbox := s.withSchedules(t, back)
	ctx := context.Background()
	v, err := saveApp(s, "ws1", "run-1", shopName, shopSchedule(t))
	if err != nil {
		t.Fatal(err)
	}
	id := v.ArtifactID

	fire := func(code, rows int) Activity {
		t.Helper()
		status <- code
		r.Fire(ctx, id, "morning")
		<-back.released
		return s.scheduleRows(t, id, rows)[0]
	}
	row := fire(http.StatusNoContent, 1)
	req := <-got
	if req.Method != http.MethodPost || req.URL.Path != "/apps/shop/api/daily" || req.Header.Get("X-Trebi-Schedule") != "morning" ||
		req.Header.Get("X-Forwarded-Prefix") != "/apps/shop" || req.Header.Get("X-Trebi-Role") != "admin" || row.Text != "Ran morning" || row.Actor != "schedule:morning" {
		t.Fatalf("the call: %s %s %v, the row %+v", req.Method, req.URL.Path, req.Header, row)
	}
	view, err := s.apps.View(ctx, id)
	if err != nil || len(view.Schedules) != 1 || view.Schedules[0].NextDueAt == "" || view.Schedules[0].LastResult != "ok" {
		t.Fatalf("the view: %+v %v", view.Schedules, err)
	}

	// Three failures in a row raise one item. A success resolves it.
	for i := range 3 {
		if row = fire(http.StatusInternalServerError, 2+i); row.Text != "morning failed: 500 Internal Server Error" {
			t.Fatalf("the failure: %+v", row)
		}
		if i < 2 && len(inbox.items()) != 0 {
			t.Fatalf("an item after %d failures", i+1)
		}
	}
	waittest.Until(t, "the item", func() bool { return len(inbox.items()) == 1 })
	subject := "app/" + id + "/schedule/morning"
	if item := inbox.items()[0]; item.Kind != alerts.KindAppScheduleFailed || item.Subject != subject || item.Title != "Shop: morning failed 3 times" {
		t.Fatalf("the item: %+v", item)
	}
	fire(http.StatusOK, 5)
	waittest.Until(t, "the resolve", func() bool { return slices.Contains(inbox.closes(), subject) })

	// A version with no schedules removes the rows, and closes the item of a removed schedule.
	closed := len(inbox.closes())
	if _, err := saveApp(s, "ws1", "run-1", shopName, shopFiles()); err != nil {
		t.Fatal(err)
	}
	if rows, err := s.apps.opts.Schedules.AppScheduleRows(ctx, id); err != nil || len(rows) != 0 {
		t.Fatalf("the rows after the removal: %+v %v", rows, err)
	}
	if got := inbox.closes()[closed:]; !slices.Contains(got, subject) {
		t.Fatalf("the closes after the removal: %q", got)
	}
	if err := r.Run(ctx, id, "morning"); !errors.Is(err, ErrNoSchedule) {
		t.Fatal(err)
	}
}

func TestScheduleSkips(t *testing.T) {
	ctx := context.Background()
	for _, c := range []struct {
		name, text string
		origin     func(r *approvalRig) string
	}{
		{"needs approval", "Skipped morning: the app is not allowed yet", func(r *approvalRig) string {
			v, err := saveAs(r.appServices, "ws1", shopName, shopSchedule(t), agentOrigin)
			if err != nil {
				t.Fatal(err)
			}
			return v.ArtifactID
		}},
		{"stopped", "Skipped morning: a person stopped the app", func(r *approvalRig) string {
			v, err := saveApp(r.appServices, "ws1", "run-1", shopName, shopSchedule(t))
			if err != nil {
				t.Fatal(err)
			}
			if err := r.apps.SetStopped(ctx, v.ArtifactID, true); err != nil {
				t.Fatal(err)
			}
			return v.ArtifactID
		}},
		{"held", "Skipped morning: its workspace moves now", func(r *approvalRig) string {
			v, err := saveApp(r.appServices, "ws1", "run-1", shopName, shopSchedule(t))
			if err != nil {
				t.Fatal(err)
			}
			r.apps.WithSupervisor(NewSupervisor(r.st, r.apps, r.apps.tc, nil, NewTokens(), SupervisorOptions{}))
			if _, err := r.apps.Hold(ctx, "ws1"); err != nil {
				t.Fatal(err)
			}
			return v.ArtifactID
		}},
	} {
		t.Run(c.name, func(t *testing.T) {
			rig := newApprovalRig(t, true, nil)
			runner, _ := rig.withSchedules(t, nil) // a skip calls no service
			id := c.origin(rig)
			runner.Fire(ctx, id, "morning")
			if row := rig.scheduleRows(t, id, 1)[0]; row.Kind != ActivityScheduleSkipped || row.Text != c.text {
				t.Fatalf("the row: %+v", row)
			}
		})
	}
}

func TestScheduleTool(t *testing.T) {
	s := newAppServices(t, true, Options{})
	r, _ := s.withSchedules(t, nil)
	id := toolApp(t, s, `echo '{"activity":"Added a chair"}'`+"\n")
	r.Fire(context.Background(), id, "morning")
	row := s.scheduleRows(t, id, 1)[0]
	all, err := s.apps.Activity(context.Background(), id, ActivityOpts{})
	if err != nil {
		t.Fatal(err)
	}
	var seen []string
	for _, a := range all {
		seen = append(seen, string(a.Kind)+" "+a.Actor+" "+a.Text)
	}
	if row.Text != "Ran morning" || !slices.Contains(seen, "app.activity designs Added a chair") ||
		!slices.ContainsFunc(seen, func(l string) bool { return strings.HasPrefix(l, "app.tool_run schedule:morning Ran designs") }) {
		t.Fatalf("the activity: %q", seen)
	}
}

// TestDeliverEventsTool proves that a tool reads the events on its input.
func TestDeliverEventsTool(t *testing.T) {
	s := newAppServices(t, true, Options{})
	got := filepath.Join(t.TempDir(), "in")
	id := toolApp(t, s, "cat > "+got+"\n")
	a, err := s.apps.Get(context.Background(), id)
	if err != nil {
		t.Fatal(err)
	}
	if err := s.apps.DeliverEvents(context.Background(), nil, a, OnSpec{Tool: "designs"}, []EventFrame{{Seq: 7, Topic: "run.failed"}}); err != nil {
		t.Fatal(err)
	}
	if in, err := os.ReadFile(got); err != nil || !strings.Contains(string(in), `{"events":[{"seq":7,"topic":"run.failed"`) {
		t.Fatalf("input %s %v", in, err)
	}
}

func TestRunToolTimeout(t *testing.T) {
	s := newAppServices(t, true, Options{ToolTimeout: waittest.D(300 * time.Millisecond)})
	id := toolApp(t, s, "sleep 60 &\nwait\n")
	start := time.Now()
	res, err := s.apps.RunTool(context.Background(), id, "designs", Caller{Schedule: "morning"}, nil)
	// A child that lives on holds the output open, so a fast end proves that the group stopped.
	if !errors.Is(err, ErrToolTimeout) || res.ExitCode != -1 || time.Since(start) > waittest.D(10*time.Second) {
		t.Fatalf("RunTool: %+v %v after %s", res, err, time.Since(start))
	}
}

func shopSchedule(t *testing.T) map[string]string {
	t.Helper()
	return shopWith(t, func(m map[string]any) {
		m["schedules"] = []any{map[string]any{"name": "morning", "when": "each day at 07:00", "call": "/api/daily"}}
	})
}

// toolApp saves an app with a tool that a schedule runs, then makes the fake uv run script for the tool.
func toolApp(t *testing.T, s *appServices, script string) string {
	t.Helper()
	files := designsFiles()
	files["trebi.json"] = withManifest(t, designsManifest, func(m map[string]any) {
		m["schedules"] = []any{map[string]any{"name": "morning", "when": "each 2 hours", "tool": "designs"}}
	})
	s.apps.WithSupervisor(NewSupervisor(s.st, s.apps, s.apps.tc, &fakeSecrets{}, NewTokens(), SupervisorOptions{}))
	v, err := saveApp(s, "ws1", "run-1", "designs", files)
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(s.uv.dir, "uv"), []byte("#!/bin/sh\n"+script), 0o755); err != nil { //nolint:gosec // the fake must run
		t.Fatal(err)
	}
	return v.ArtifactID
}
