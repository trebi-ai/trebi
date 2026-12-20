package cli

import (
	"bytes"
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"reflect"
	"sort"
	"strings"
	"testing"

	"github.com/trebi-ai/trebi/internal/runs"
)

func TestIndexSchedules(t *testing.T) {
	t.Parallel()
	rows := []map[string]any{
		{
			"workspace": "ws1", "job": "alpha", "spec": "0 9 * * *",
			"timezone": "UTC", "next_due_at": "2026-08-29T09:00:00Z", "last_fired_at": "2026-08-28T09:00:00Z",
		},
		{
			"workspace": "ws1", "job": "alpha", "spec": "@every 1h",
			"timezone": "UTC", "next_due_at": "2026-08-28T11:00:00Z", "last_fired_at": "2026-08-28T10:00:00Z",
		},
		{
			"workspace": "ws2", "job": "beta", "spec": "0 * * * *",
			"timezone": "America/Sao_Paulo", "next_due_at": "", "last_fired_at": "",
		},
	}
	got := indexSchedules(rows)
	alpha := got["ws1/alpha"]
	if alpha.Spec != "0 9 * * *, @every 1h" {
		t.Fatalf("spec=%q", alpha.Spec)
	}
	if alpha.Timezone != "UTC" {
		t.Fatalf("tz=%q", alpha.Timezone)
	}
	if alpha.Next != "2026-08-28T11:00:00Z" {
		t.Fatalf("next=%q (want earliest)", alpha.Next)
	}
	if alpha.Last != "2026-08-28T10:00:00Z" {
		t.Fatalf("last=%q (want latest)", alpha.Last)
	}
	beta := got["ws2/beta"]
	if beta.Spec != "0 * * * *" || beta.Timezone != "America/Sao_Paulo" {
		t.Fatalf("beta=%+v", beta)
	}
}

func TestJobScheduleKey(t *testing.T) {
	t.Parallel()
	got := jobScheduleKey(map[string]any{"workspace_id": "ws1", "name": "alpha"})
	if got != "ws1/alpha" {
		t.Fatalf("got %q", got)
	}
}

func TestCommandsAlphabetical(t *testing.T) {
	t.Parallel()
	app := NewApp(Options{})
	assertCommandsSorted(t, "trebi", app.Commands)
}

func assertCommandsSorted(t *testing.T, path string, cmds []*urfaveCommand) {
	t.Helper()
	var visible []string
	for _, c := range cmds {
		if c == nil || c.Hidden {
			continue
		}
		visible = append(visible, c.Name)
		assertCommandsSorted(t, path+" "+c.Name, c.Commands)
	}
	if !sort.StringsAreSorted(visible) {
		t.Fatalf("%s subcommands not alphabetical: %v", path, visible)
	}
}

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

// TestRulesRouteFlag proves that rules test and rules fire send --route as
// route_id.
func TestRulesRouteFlag(t *testing.T) {
	var path string
	var body map[string]any
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		path, body = r.URL.Path, nil
		_ = json.NewDecoder(r.Body).Decode(&body)
		_, _ = io.WriteString(w, `{"matched":true,"enqueued":true}`)
	}))
	t.Cleanup(srv.Close)
	client := &APIClient{base: srv.URL, httpClient: srv.Client()}
	for _, args := range [][]string{
		{"rules", "test", "--event-id", "01EV", "--job", "reply", "--workspace", "ws1", "--route", "rt_0000000002"},
		{"rules", "fire", "--connector", "mail", "--job", "reply", "--workspace", "ws1", "--match", "true", "--route", "rt_0000000002", "--event-file", writeTempJSON(t, `{"n":1}`)},
	} {
		if _, err := runCLI(t, client, args...); err != nil {
			t.Fatalf("%v: %v", args, err)
		}
		if body["route_id"] != "rt_0000000002" || body["job"] != "reply" {
			t.Fatalf("%v: %s %v", args, path, body)
		}
	}
}

func TestJobArchiveCommand(t *testing.T) {
	var method, path, query, ifMatch string
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		method, path, query, ifMatch = r.Method, r.URL.Path, r.URL.RawQuery, r.Header.Get("If-Match")
		if r.Method == http.MethodGet {
			_, _ = io.WriteString(w, `{"jobs":[{"name":"old","workspace":"ws1","workspace_id":"ws1","archived_at":"2026-11-01T10:00:00Z"}],"counts":{"current":1,"archived":1}}`)
			return
		}
		_, _ = io.WriteString(w, `{"name":"old","archived_at":"2026-11-01T10:00:00Z"}`)
	}))
	t.Cleanup(srv.Close)
	client := &APIClient{base: srv.URL, httpClient: srv.Client()}

	out, err := runCLI(t, client, "job", "archive", "old", "-w", "ws1", "--if-match", "abc")
	if err != nil || method != "POST" || path != "/v1/jobs/old/archive" || !strings.Contains(query, "workspace=ws1") || ifMatch != "abc" {
		t.Fatalf("archive: %v %s %s?%s %q\n%s", err, method, path, query, ifMatch, out)
	}
	if !strings.Contains(out, "archived old") {
		t.Fatalf("out=%q", out)
	}
	out, err = runCLI(t, client, "job", "unarchive", "old", "-w", "ws1")
	if err != nil || path != "/v1/jobs/old/unarchive" || !strings.Contains(out, "unarchived old") {
		t.Fatalf("unarchive: %v %s\n%s", err, path, out)
	}
	out, err = runCLI(t, client, "job", "list", "--archived")
	if err != nil || !strings.Contains(query, "archived=true") || !strings.Contains(out, "2026-11-01") {
		t.Fatalf("list --archived: %v %s\n%s", err, query, out)
	}
	if _, err = runCLI(t, client, "job", "list", "--include-archived"); err != nil || !strings.Contains(query, "archived=all") {
		t.Fatalf("list --include-archived: %v %s", err, query)
	}
	if _, err = runCLI(t, client, "job", "list", "--archived", "--include-archived"); err == nil {
		t.Fatal("both flags: want usage error")
	}
}

func TestSkillArchiveCommand(t *testing.T) {
	var method, path, query, ifMatch string
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		method, path, query, ifMatch = r.Method, r.URL.Path, r.URL.RawQuery, r.Header.Get("If-Match")
		if r.Method == http.MethodGet {
			_, _ = io.WriteString(w, `{"skills":[{"name":"old","scope":"global","archived_at":"2026-11-01T10:00:00Z"}],"counts":{"current":1,"archived":1}}`)
			return
		}
		_, _ = io.WriteString(w, `{"name":"old","archived_at":"2026-11-01T10:00:00Z"}`)
	}))
	t.Cleanup(srv.Close)
	client := &APIClient{base: srv.URL, httpClient: srv.Client()}

	out, err := runCLI(t, client, "skill", "archive", "old", "--scope", "agent", "--owner", "ops", "--if-match", "abc")
	if err != nil || method != "POST" || path != "/v1/skills/old/archive" || !strings.Contains(query, "scope=agent") || !strings.Contains(query, "owner=ops") || ifMatch != "abc" {
		t.Fatalf("archive: %v %s %s?%s %q\n%s", err, method, path, query, ifMatch, out)
	}
	if out, err = runCLI(t, client, "skill", "unarchive", "old"); err != nil || method != "POST" || path != "/v1/skills/old/unarchive" {
		t.Fatalf("unarchive: %v %s %s\n%s", err, method, path, out)
	}
	out, err = runCLI(t, client, "skill", "list", "--archived")
	if err != nil || path != "/v1/skills" || !strings.Contains(query, "archived=true") || !strings.Contains(out, "2026-11-01") {
		t.Fatalf("list --archived: %v %s?%s\n%s", err, path, query, out)
	}
	if _, err = runCLI(t, client, "skill", "list", "--include-archived"); err != nil || !strings.Contains(query, "archived=all") {
		t.Fatalf("list --include-archived: %v %s", err, query)
	}
	if _, err = runCLI(t, client, "skill", "list", "--archived", "--include-archived"); err == nil {
		t.Fatal("both flags: want usage error")
	}
}

func TestEventRerouteCLI(t *testing.T) {
	var path string
	var body map[string]any
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		path, body = r.URL.Path, nil
		_ = json.NewDecoder(r.Body).Decode(&body)
		_, _ = io.WriteString(w, `{"event_id":"01EV","route_id":"rt_0000000002","target":"sling-cs","feedback":"disagree","wrong":true}`)
	}))
	t.Cleanup(srv.Close)
	client := &APIClient{base: srv.URL, httpClient: srv.Client()}

	out, err := runCLI(t, client, "event", "reroute", "01EV", "-w", "ws1", "--to", "sling-cs", "--force")
	if err != nil || path != "/v1/events/01EV/reroute" || body["to"] != "sling-cs" || body["force"] != true || body["workspace"] != "ws1" {
		t.Fatalf("reroute %s %v: %v", path, body, err)
	}
	if !strings.Contains(out, "Sent to sling-cs") || !strings.Contains(out, "Marked Wrong") {
		t.Fatalf("out %q", out)
	}
	if _, err := runCLI(t, client, "event", "reroute", "01EV", "-w", "ws1", "--to", "nobody", "--ignore"); err != nil || body["ignore"] != true {
		t.Fatalf("ignore %v: %v", body, err)
	}
	if _, err := runCLI(t, client, "event", "reroute", "01EV", "-w", "ws1"); err == nil {
		t.Fatal("missing --to must fail")
	}
}

func writeTempJSON(t *testing.T, text string) string {
	t.Helper()
	p := filepath.Join(t.TempDir(), "event.json")
	if err := os.WriteFile(p, []byte(text), 0o644); err != nil {
		t.Fatal(err)
	}
	return p
}

func TestJobPatchTeamValue(t *testing.T) {
	t.Parallel()
	if got := patchValue("team.handoff", "true"); got != true {
		t.Errorf("true: %#v", got)
	}
	if got := patchValue("team.handoff", "false"); got != false {
		t.Errorf("false: %#v", got)
	}
	if got := patchValue("team.handoff", "null"); got != nil {
		t.Errorf("null: %#v", got)
	}
	if got := patchValue("model", "true"); got != "true" {
		t.Errorf("other key: %#v", got)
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

// TestJobUsageCommand: the command reads the usage of an owned job, writes
// three tables and one line for each hint, and passes the body through with
// --json.
func TestJobUsageCommand(t *testing.T) {
	var path, query string
	// later is a field that the tables do not read. It must come through
	// with --json.
	body := `{"job_id":"jb_1","runs":30,"since":"2026-11-01T10:00:00Z","later":1,
		"skills":[{"kind":"skill","name":"deploy","ref":"global/deploy","tool":"plane-cli","given_runs":30,"used_runs":2,"calls":4},
			{"kind":"skill","name":"review","given_runs":30,"used_runs":0,"calls":0}],
		"connectors":[{"kind":"connector","name":"con_1","id":"con_1","slug":"email","title":"Email","given_runs":30,"used_runs":0,"calls":0}],
		"tools":[{"kind":"tool","name":"plane-cli","coverage":"local","given_runs":0,"used_runs":9,"calls":12}],
		"basic_tools":2,
		"hints":[{"kind":"unused_connector","item_kind":"connector","name":"con_1","given_runs":30,"used_runs":0,"tool_runs":0},
			{"kind":"unused_skill","item_kind":"skill","name":"review","given_runs":30,"used_runs":0,"tool_runs":0},
			{"kind":"skill_rarely_read","item_kind":"skill","name":"deploy","tool":"plane-cli","given_runs":30,"used_runs":2,"tool_runs":9}]}`
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		// The escaped path proves that the slash of the name stays in one segment.
		path, query = r.URL.EscapedPath(), r.URL.RawQuery
		w.Header().Set("Content-Type", "application/json")
		_, _ = io.WriteString(w, body)
	}))
	t.Cleanup(srv.Close)
	client := &APIClient{base: srv.URL, httpClient: srv.Client()}

	out, err := runCLI(t, client, "job", "usage", "keeper/build", "-w", "ws1")
	if err != nil {
		t.Fatal(err)
	}
	if path != "/v1/jobs/keeper%2Fbuild/usage" || query != "runs=30&workspace=ws1" {
		t.Fatalf("path %s?%s", path, query)
	}
	for _, want := range []string{"30 runs since 2026-11-01T10:00:00Z", "SKILL", "CONNECTOR", "TOOL", "deploy", "con_1", "plane-cli", "and 2 basic tools",
		"Hint: Email was not used in 30 runs.",
		"Hint: The skill review was given in 30 runs, but no run read it.",
		"Hint: plane-cli ran in 9 runs, but its skill deploy was read in 2 of them."} {
		if !strings.Contains(out, want) {
			t.Errorf("output lacks %q:\n%s", want, out)
		}
	}

	out, err = runCLI(t, client, "job", "usage", "keeper/build", "--json")
	if err != nil {
		t.Fatal(err)
	}
	if path != "/v1/jobs/keeper%2Fbuild/usage" || query != "runs=30" {
		t.Fatalf("json path %s?%s", path, query)
	}
	for _, want := range []string{`"later": 1`, `"basic_tools": 2`, `"tool_runs": 9`, `"title": "Email"`} {
		if !strings.Contains(out, want) {
			t.Errorf("json lacks %q:\n%s", want, out)
		}
	}
	if _, err = runCLI(t, client, "job", "usage"); err == nil {
		t.Error("a missing name must fail")
	}
}

func TestRenderJobUsageEmpty(t *testing.T) {
	t.Parallel()
	var buf bytes.Buffer
	if err := renderJobUsage(&buf, &runs.JobUsage{}); err != nil {
		t.Fatal(err)
	}
	for _, want := range []string{"No runs yet.", "Skills: none", "Connectors: none", "Tools: none"} {
		if !strings.Contains(buf.String(), want) {
			t.Errorf("output lacks %q:\n%s", want, buf.String())
		}
	}
}
