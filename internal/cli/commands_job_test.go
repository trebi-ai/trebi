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

func TestRunFromEventCLI(t *testing.T) {
	var path string
	var body map[string]any
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		path = r.URL.Path
		body = nil
		_ = json.NewDecoder(r.Body).Decode(&body)
		switch path {
		case "/v1/events/01EV/jobs":
			_, _ = io.WriteString(w, `{"jobs":[{"workspace":"ws1","job":"reply","route_id":"rt_0000000001","manual":true,"ready":false,"asks":["body"],"gate":{"matched":true}}]}`)
		case "/v1/jobs/simulate":
			_, _ = io.WriteString(w, `{"summary":{"events":1,"matched":1,"ready":0},"results":[{"event_id":"01EV","route_id":"rt_0000000001","gate":{"matched":true},"ready":false,"missing":["body"]}]}`)
		default:
			w.WriteHeader(http.StatusCreated)
			_, _ = io.WriteString(w, `{"id":"01RUN","status":"queued"}`)
		}
	}))
	t.Cleanup(srv.Close)
	client := &APIClient{base: srv.URL, httpClient: srv.Client()}

	out, err := runCLI(t, client, "event", "jobs", "01EV")
	if err != nil || !strings.Contains(out, "reply") || !strings.Contains(out, "body") {
		t.Fatalf("event jobs: %v\n%s", err, out)
	}
	if _, err := runCLI(t, client, "event", "run", "01EV", "--job", "reply", "-w", "ws1", "--input", "tone=warm", "--route", "rt_0000000002"); err != nil {
		t.Fatal(err)
	}
	ev, _ := body["event"].(map[string]any)
	if path != "/v1/runs" || body["job"] != "reply" || ev["id"] != "01EV" || ev["route_id"] != "rt_0000000002" || body["inputs"].(map[string]any)["tone"] != "warm" {
		t.Fatalf("event run %s %v", path, body)
	}
	out, err = runCLI(t, client, "job", "simulate", "reply", "-w", "ws1", "--event", "01EV", "--input", "body=hi")
	if err != nil || path != "/v1/jobs/simulate" || body["job"] != "reply" || !strings.Contains(out, "events=1 matched=1 ready=0") {
		t.Fatalf("simulate: %v %v\n%s", err, body, out)
	}
}

func TestPatchValueYAML(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		key, val string
		want     any
	}{
		{"contacts", "[admins]", []any{"admins"}},
		{"triggers", `[{cron: "0 9 * * *"}]`, []any{map[string]any{"cron": "0 9 * * *"}}},
		{"memory", "true", true},
		{"memory", "~", nil},
		{"chat_power", "true", true},
		{"title", "yes", "yes"},
		{"title", "[admins]", "[admins]"},
		{"alerts", `{"x":1}`, map[string]any{"x": 1}},
		{"contacts", "[bad", "[bad"},
		{"contacts_other", "", ""},
		{"notify", "# note", "# note"},
		{"inputs", "{1: a}", map[string]any{"1": "a"}},
	} {
		got := patchValue(tc.key, tc.val)
		if !reflect.DeepEqual(got, tc.want) {
			t.Errorf("%s=%s: got %#v want %#v", tc.key, tc.val, got, tc.want)
		}
		if _, err := json.Marshal(got); err != nil {
			t.Errorf("%s=%s: marshal: %v", tc.key, tc.val, err)
		}
	}
}
