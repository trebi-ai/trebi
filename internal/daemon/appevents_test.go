package daemon

import (
	"context"
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/trebi-ai/trebi/internal/apps"
	"github.com/trebi-ai/trebi/internal/artifacts"
	"github.com/trebi-ai/trebi/internal/home"
	"github.com/trebi-ai/trebi/internal/store"
	"github.com/trebi-ai/trebi/internal/storetest"
)

// eventsRig is a control plane with the app fleet of ws1, which gets the service records of car-care. Its service is a stand-in.
type eventsRig struct {
	t      *testing.T
	cp     *ControlPlane
	id     string
	clock  time.Time
	status int
	posts  []int // the number of events of each POST
}

func (r *eventsRig) Acquire(context.Context, string) (string, func(), error) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, req *http.Request) {
		var body struct{ Events []apps.EventFrame }
		raw, _ := io.ReadAll(req.Body)
		if err := json.Unmarshal(raw, &body); err != nil || req.URL.Path != "/apps/fleet/api/events" || req.Header.Get("X-Trebi-Events") != "1" {
			r.t.Errorf("request %s: %s", req.URL.Path, raw)
		}
		r.posts = append(r.posts, len(body.Events))
		w.WriteHeader(r.status)
	}))
	return strings.TrimPrefix(srv.URL, "http://"), srv.Close, nil
}

func (r *eventsRig) emit(n int, workspace string) {
	r.t.Helper()
	for range n {
		if _, err := r.cp.Store.Append(context.Background(), store.BusEvent{Topic: "app.record_created", Entity: "app_record", Action: "created",
			Attrs: map[string]string{"app": "car-care", "type": "service", "workspace": workspace}}); err != nil {
			r.t.Fatal(err)
		}
	}
}

// pass runs one delivery and checks the sizes of all POSTs so far.
func (r *eventsRig) pass(want ...int) error {
	r.t.Helper()
	err := r.cp.AppEventsOnce(context.Background())
	if !slices.Equal(r.posts, want) {
		r.t.Fatalf("posts %v, want %v (%v)", r.posts, want, err)
	}
	return err
}

func TestAppEventsDeliversMatches(t *testing.T) {
	r := newEventsRig(t, artifacts.OriginUser)
	r.emit(1, "ws1")
	r.emit(1, "ws2") // another workspace
	if err := r.pass(1); err != nil {
		t.Fatal(err)
	}
	r.emit(120, "ws1")
	if err := r.pass(1, 50, 50, 20); err != nil {
		t.Fatal(err)
	}
}

func TestAppEventsRetryAndSkip(t *testing.T) {
	r := newEventsRig(t, artifacts.OriginUser)
	r.status = http.StatusInternalServerError
	r.emit(2, "ws1")
	if err := r.pass(2); err == nil {
		t.Fatal("no error")
	}
	_ = r.pass(2) // it waits for the next try
	r.clock = r.clock.Add(time.Minute)
	_ = r.pass(2, 2) // the position stayed
	r.clock = r.clock.Add(25 * time.Hour)
	if err := r.pass(2, 2); err != nil {
		t.Fatal(err)
	}
	rows, err := r.cp.Apps.Activity(context.Background(), r.id, apps.ActivityOpts{})
	if err != nil || !slices.ContainsFunc(rows, func(a apps.Activity) bool {
		return a.Kind == apps.ActivityEventsSkipped && a.Text == "Skipped 2 events that did not arrive"
	}) {
		t.Fatalf("activity %+v %v", rows, err)
	}
	r.status = http.StatusOK
	r.emit(1, "ws1")
	if err := r.pass(2, 2, 1); err != nil {
		t.Fatal(err)
	}
}

// An app that writes on its own events gets a limit of deliveries, and the next hour it gets events again.
func TestAppEventsLimit(t *testing.T) {
	r := newEventsRig(t, artifacts.OriginUser)
	var want []int
	for range appEventsHourly {
		r.emit(1, "ws1")
		want = append(want, 1)
		if err := r.pass(want...); err != nil {
			t.Fatal(err)
		}
	}
	for range 2 {
		r.emit(1, "ws1")
		if err := r.pass(want...); err != nil {
			t.Fatal(err)
		}
	}
	rows, err := r.cp.Apps.Activity(context.Background(), r.id, apps.ActivityOpts{})
	if err != nil || len(slices.DeleteFunc(rows, func(a apps.Activity) bool { return a.Kind != apps.ActivityEventsSkipped })) != 1 {
		t.Fatalf("activity %+v %v", rows, err)
	}
	r.clock = r.clock.Add(time.Hour)
	r.emit(1, "ws1")
	if err := r.pass(append(want, 1)...); err != nil {
		t.Fatal(err)
	}
}

func TestAppEventsNeedsApproval(t *testing.T) {
	r := newEventsRig(t, artifacts.OriginRun)
	r.emit(1, "ws1")
	if err := r.pass(); err != nil {
		t.Fatal(err)
	}
	ap, err := r.cp.AppApprovals.Decide(context.Background(), r.id, apps.DecideOpts{Allow: true})
	if err != nil || !slices.Contains(ap.Granted.Events, "run.failed") {
		t.Fatalf("approval %+v %v", ap, err)
	}
	r.emit(1, "ws1")
	if err := r.pass(1); err != nil {
		t.Fatal(err)
	}
}

func newEventsRig(t *testing.T, origin string) *eventsRig {
	t.Helper()
	dir := t.TempDir()
	t.Setenv("HOME", dir)
	t.Setenv("TREBI_HOME", dir)
	home.SetBase(dir)
	t.Cleanup(func() { home.SetBase("") })
	// The install of the app runs a stand-in for uv.
	uv := filepath.Join(home.ToolbedDir(), "bin", "uv")
	if err := os.MkdirAll(filepath.Dir(uv), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(uv, []byte("#!/bin/sh\n"), 0o755); err != nil { //nolint:gosec // the fake must run
		t.Fatal(err)
	}
	st, err := storetest.OpenPath(filepath.Join(dir, "trebi.db"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = st.Close() })
	r := &eventsRig{t: t, clock: time.Now(), status: http.StatusOK}
	r.cp = New(st, Options{Shadow: true, Now: func() time.Time { return r.clock }})
	r.cp.events.backend = r
	r.cp.Apps.WithChecker(nil) // the service is a stand-in, so no check starts it
	const manifest = `{"schema":"trebi-app/1","kind":"app","title":"Fleet","entry":"web/index.html","runtime":{"uv":{"python":"3.12"}},
		"service":{"script":"fleet","routes":["/api/"]},"on":[{"events":["app.car-care.service.*","run.failed"],"call":"/api/events"}]}`
	files := map[string]string{"trebi.json": manifest, "web/index.html": "<p>Fleet</p>", "skill/SKILL.md": "---\nname: fleet\ndescription: The fleet.\n---\n", "uv.lock": "version = 1\n", "api.json": `{"openapi":"3.1.0","paths":{}}`,
		"pyproject.toml": "[project]\nname = \"fleet\"\nversion = \"0.1.0\"\nrequires-python = \">=3.12\"\n\n[project.scripts]\nfleet = \"fleet:main\"\n"}
	var inputs []artifacts.FileInput
	for p, data := range files {
		inputs = append(inputs, artifacts.FileInput{Path: p, Data: []byte(data)})
	}
	v, err := r.cp.Artifacts.Put(context.Background(), artifacts.PutOpts{Workspace: "ws1", Name: "fleet", Files: inputs,
		Origin: artifacts.Origin{Kind: origin, RunID: "run-1", OwnerKind: artifacts.OwnerAssistant}})
	if err != nil {
		t.Fatal(err)
	}
	r.id = v.ArtifactID
	_ = r.pass() // the entry gets its position
	return r
}
