package cli

import (
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"reflect"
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

func TestNotifyPerson(t *testing.T) {
	var method, path string
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		method, path = r.Method, r.URL.RequestURI()
		w.Header().Set("Content-Type", "application/json")
		_, _ = io.WriteString(w, `{"rail":{"order":[{"via":"app"},{"via":"email","after":"30m"}]},"source":"default","urgent":{"payment":true,"deadline":true,"new_person":true,"agent_says":false},"problems":[{"step":0,"code":"no_push_plan","message":"No push without Trebi Cloud."}]}`)
	}))
	t.Cleanup(srv.Close)
	client := &APIClient{base: srv.URL, httpClient: srv.Client()}
	out, err := runCLI(t, client, "notify", "person", "ws1", "Emma")
	if err != nil || method != "GET" || path != "/v1/notify/person?person=Emma&workspace=ws1" {
		t.Fatalf("person: %v %s %s %q", err, method, path, out)
	}
	for _, want := range []string{"Order for Emma (default)", "0 app", "1 email after 30m", "urgent: payment, deadline, new person", "no_push_plan"} {
		if !strings.Contains(out, want) {
			t.Errorf("output has no %q: %q", want, out)
		}
	}
	if out, err = runCLI(t, client, "notify", "person", "--json", "ws1", "Emma"); err != nil || !strings.Contains(out, `"source": "default"`) {
		t.Fatalf("json: %v %q", err, out)
	}
	if _, err = runCLI(t, client, "notify", "person"); err == nil {
		t.Fatal("person with no arguments must fail")
	}
}

func TestWorkspacePersonSetOrder(t *testing.T) {
	var gotMethod, gotURL string
	var gotBody map[string]any
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		gotMethod, gotURL = r.Method, r.URL.RequestURI()
		_ = json.NewDecoder(r.Body).Decode(&gotBody)
		w.Header().Set("Content-Type", "application/json")
		_, _ = io.WriteString(w, `{"name":"Emma","ids":["emma@example.com"],"role":"member","notify":{"order":[{"via":"app"}],"urgent":{"payment":true,"deadline":true,"new_person":false,"agent_says":false}}}`)
	}))
	t.Cleanup(srv.Close)
	client := &APIClient{base: srv.URL, httpClient: srv.Client()}
	all := func(payment, deadline, newPerson, agentSays bool) map[string]any {
		return map[string]any{"payment": payment, "deadline": deadline, "new_person": newPerson, "agent_says": agentSays}
	}
	for _, tc := range []struct {
		name string
		args []string
		want map[string]any
	}{
		{"the order and the urgent rules", []string{"--order", "app, whatsapp@2h, daily", "--quiet", "22:00-07:00", "--daily-at", "08:00", "--group", "health=daily",
			"--urgent", "payment,deadline"}, map[string]any{
			"order": []any{map[string]any{"via": "app"}, map[string]any{"via": "whatsapp", "after": "2h"}, map[string]any{"via": "email", "daily": true}},
			"quiet": map[string]any{"from": "22:00", "to": "07:00"}, "daily_at": "08:00", "groups": map[string]any{"health": "daily"},
			"urgent": all(true, true, false, false),
		}},
		{"no urgent rule", []string{"--urgent", "none"}, map[string]any{"urgent": all(false, false, false, false)}},
		{"the agent rule by its short name", []string{"--urgent", "agent"}, map[string]any{"urgent": all(false, false, false, true)}},
	} {
		args := append([]string{"workspace", "person", "set", "ws1", "Emma"}, tc.args...)
		out, err := runCLI(t, client, args...)
		if err != nil || gotMethod != "PATCH" || gotURL != "/v1/workspaces/ws1/people/Emma" || !reflect.DeepEqual(gotBody["notify"], tc.want) {
			t.Errorf("%s: %v %s %s %v", tc.name, err, gotMethod, gotURL, gotBody)
		}
		if !strings.Contains(out, "updated Emma: role member") || !strings.Contains(out, "urgent: payment, deadline") {
			t.Errorf("%s: output %q", tc.name, out)
		}
	}
	for _, args := range [][]string{
		{"workspace", "person", "set", "ws1", "Emma", "--order", "nope!"},
		{"workspace", "person", "set", "ws1", "Emma", "--order", "wa@"},
		{"workspace", "person", "set", "ws1", "Emma", "--quiet", "9"},
		{"workspace", "person", "set", "ws1", "Emma", "--daily-at", "25:00"},
		{"workspace", "person", "set", "ws1", "Emma", "--group", "health"},
		{"workspace", "person", "set", "ws1", "Emma", "--urgent", "boss"},
	} {
		if _, err := runCLI(t, client, args...); err == nil {
			t.Errorf("%v: must fail", args)
		}
	}
}
