package cli

import (
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
)

func TestNotifyGroupsCommand(t *testing.T) {
	var path string
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		path = r.URL.Path
		_, _ = io.WriteString(w, `{"groups":[{"group":"failures","label":"Failures","description":"d","kinds":[{"kind":"run_failed","label":"A run fails","today":2},{"kind":"send_failed","label":"Trebi cannot send a message","today":0}]}],"presets":[]}`)
	}))
	t.Cleanup(srv.Close)
	client := &APIClient{base: srv.URL, httpClient: srv.Client()}
	out, err := runCLI(t, client, "notify", "groups")
	if err != nil || path != "/v1/notify/groups" {
		t.Fatalf("groups: %v %s\n%s", err, path, out)
	}
	for _, want := range []string{"failures", "KIND", "TODAY", "run_failed", "A run fails", "send_failed"} {
		if !strings.Contains(out, want) {
			t.Errorf("output lacks %q:\n%s", want, out)
		}
	}
	if out, err = runCLI(t, client, "notify", "groups", "--json"); err != nil || !strings.Contains(out, `"groups"`) {
		t.Fatalf("json: %v\n%s", err, out)
	}
}

func TestNotifyRouteKindFlag(t *testing.T) {
	var query string
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		query = r.URL.RawQuery
		_, _ = io.WriteString(w, `{"steps":[],"source":"global","recipients":["a@b.co"],"recipients_source":"workspace",`+
			`"kinds":[{"kind":"usage_warning","group":"usage","level":"inbox","source":"workspace"},{"kind":"run_failed","group":"failures","level":"message","source":"default"}],`+
			`"level":"inbox","level_source":"workspace"}`)
	}))
	t.Cleanup(srv.Close)
	client := &APIClient{base: srv.URL, httpClient: srv.Client()}
	out, err := runCLI(t, client, "notify", "route", "--kind", "usage_warning")
	if err != nil || !strings.Contains(query, "kind=usage_warning") {
		t.Fatalf("route: %v %q\n%s", err, query, out)
	}
	for _, want := range []string{"Recipients: a@b.co (workspace)", "usage_warning", "Other kinds: message (default)", "Level: inbox (set on workspace)"} {
		if !strings.Contains(out, want) {
			t.Errorf("output lacks %q:\n%s", want, out)
		}
	}
}

func TestWorkspaceSetAlertsFlag(t *testing.T) {
	a := newAgentTestServer(t)
	if _, err := runCLI(t, a.client(), "workspace", "set", "ws1", "--alerts", `{"to":["ops@x.io"],"off":["updates"]}`); err != nil {
		t.Fatal(err)
	}
	req := a.last()
	body, _ := req.Body.(map[string]any)
	got, _ := body["alerts"].(map[string]any)
	if req.Method != "PATCH" || got["off"] == nil {
		t.Fatalf("set request %+v", req)
	}
	if _, err := runCLI(t, a.client(), "workspace", "set", "ws1", "--alerts", "null"); err != nil {
		t.Fatal(err)
	}
	body, _ = a.last().Body.(map[string]any)
	if v, ok := body["alerts"]; !ok || v != nil {
		t.Fatalf("clear body %v", body)
	}
	if _, err := runCLI(t, a.client(), "workspace", "set", "ws1", "--contact", "a@x.io"); err == nil {
		t.Fatal("--contact must fail")
	}
}

func TestPatchValueAlerts(t *testing.T) {
	t.Parallel()
	got, ok := patchValue("alerts", `{"off":["usage"]}`).(map[string]any)
	if !ok || got["off"] == nil {
		t.Fatalf("object: %#v", got)
	}
	if v := patchValue("alerts", "null"); v != nil {
		t.Fatalf("null: %#v", v)
	}
}
