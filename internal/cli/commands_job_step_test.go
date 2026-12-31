package cli

import (
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"reflect"
	"regexp"
	"strings"
	"sync"
	"testing"
)

// stepCall is one request that the fake daemon had.
type stepCall struct {
	method, path string
	body         map[string]any
	header       http.Header
}

func TestJobStepAddBody(t *testing.T) {
	client, calls := stepServer(t, func(c stepCall) (int, string) {
		if c.method == http.MethodGet {
			return ok(`{"job":"ops/nightly","steps":[{"id":"dump"},{"id":"upload"}]}`)
		}
		return ok(`{"job":"ops/nightly","step":"upload","action":"step_add","changed":[],"index":2,"hash":"abc","issues":[{"path":"inputs.size","severity":"warning","message":"no step uses it"}],"change_id":"","undo":null}`)
	})
	out, err := runCLI(t, client, "job", "step", "add", "ops/nightly", "upload",
		"--run", "./upload.sh", "--input", "size=steps.dump.size", "--output", "count=integer", "--output", "note=text", "--required", "count",
		"--retry", "3", "--retry-delay", "30s", "--retry-backoff", "2", "--retry-on-exit", "1,75", "--allow-exit", "0,75", "--timeout", "20m",
		"--if", "steps.dump.size > 0", "--on-fail", "continue", "--cwd", "out", "--env", "A=1", "--after", "dump", "--note", "why", "--if-match", "h1", "-w", "ws1")
	if err != nil {
		t.Fatal(err)
	}
	for _, want := range []string{"Added step upload (2 of 2).", "Outputs: count, note."} {
		if !strings.Contains(out, want) {
			t.Errorf("output lacks %q:\n%s", want, out)
		}
	}
	if sent := daemonCalls(calls); len(sent) != 2 || sent[0].method != "POST" || sent[0].path != "/v1/jobs/ops%2Fnightly/steps?workspace=ws1" || sent[0].header.Get("If-Match") != "h1" {
		t.Fatalf("calls: %+v", sent)
	}
	def := map[string]any{
		"id": "upload", "run": "./upload.sh", "inputs": map[string]any{"size": "steps.dump.size"}, "env": map[string]any{"A": "1"}, "cwd": "out",
		"outputs": map[string]any{
			"count": map[string]any{"type": "integer", "required": true},
			"note":  map[string]any{"type": "string", "format": "multiline"},
		},
		"retry":      map[string]any{"attempts": 3, "delay": "30s", "backoff": 2, "on_exit": []int{1, 75}},
		"allow_exit": []int{0, 75}, "timeout": "20m", "if": "steps.dump.size > 0", "on_fail": "continue",
	}
	if body := daemonCalls(calls)[0].body; !reflect.DeepEqual(body["definition"], roundTrip(t, def)) || body["after"] != "dump" || body["note"] != "why" {
		t.Errorf("add body: %v", body)
	}

	// Each step type, and the short forms of the flags.
	for _, tc := range []struct {
		args []string
		def  map[string]any
		pos  map[string]any
	}{
		{
			[]string{"--check", "pg_isready", "--match", "event.exit === 0", "--first"},
			map[string]any{"id": "ready", "run": "pg_isready", "match": "event.exit === 0"},
			map[string]any{"to": "first"},
		},
		{
			[]string{"--prompt", "Read the tickets.", "--harness", "claude", "--model", "opus", "--before", "dump"},
			map[string]any{"id": "triage", "prompt": "Read the tickets.", "harness": "claude", "model": "opus"},
			map[string]any{"before": "dump"},
		},
		{
			[]string{"--job", "notify", "--input", "title=steps.triage.title"},
			map[string]any{"id": "send", "job": "notify", "inputs": map[string]any{"title": "steps.triage.title"}},
			nil,
		},
		{
			[]string{"--name", "Prune old copies", "--run", "rclone delete", "--retry", "2"},
			map[string]any{"name": "Prune old copies", "run": "rclone delete", "retry": 2},
			nil,
		},
		{
			[]string{"--run", "./errors.sh", "--output", "rows=list"},
			map[string]any{"id": "errors", "run": "./errors.sh", "outputs": map[string]any{"rows": map[string]any{"type": "list"}}},
			nil,
		},
		{
			[]string{"--match", "steps.keep.count > 0"},
			map[string]any{"id": "any", "match": "steps.keep.count > 0"},
			nil,
		},
		{
			[]string{"--run", "./errors-old.sh", "--repairs", "errors"},
			map[string]any{"id": "again", "run": "./errors-old.sh", "repairs": "errors"},
			nil,
		},
		{
			[]string{"--for-each", "steps.new.items", "--label", "{{ item.org }}", "--max", "20", "--on-item-fail", "stop", "--steps", `[{"id":"cause","run":"./cause.sh"}]`},
			map[string]any{"id": "each", "for_each": "steps.new.items", "label": "{{ item.org }}", "max": 20, "on_item_fail": "stop",
				"steps": []any{map[string]any{"id": "cause", "run": "./cause.sh"}}},
			nil,
		},
		{
			[]string{"--run", "./tell.sh", "--in", "each", "--first"},
			map[string]any{"id": "tell", "run": "./tell.sh"},
			map[string]any{"in": "each", "to": "first"},
		},
	} {
		args := []string{"job", "step", "add", "ops/nightly"}
		if id, ok := tc.def["id"]; ok {
			args = append(args, id.(string))
		}
		args = append(args, tc.args...)
		*calls = nil
		if _, err := runCLI(t, client, args...); err != nil {
			t.Fatalf("%v: %v", args, err)
		}
		sent := daemonCalls(calls)
		body := sent[0].body
		if len(sent) != 2 || !reflect.DeepEqual(body["definition"], roundTrip(t, tc.def)) {
			t.Errorf("%v: definition %v", args, body["definition"])
		}
		for k, v := range tc.pos {
			if body[k] != v {
				t.Errorf("%v: %s = %v, want %v", args, k, body[k], v)
			}
		}
	}

	// A flag that does not fit stops the command before the call.
	for _, args := range [][]string{
		{"job", "step", "add", "ops/nightly", "x", "--check", "pg_isready"},
		{"job", "step", "add", "ops/nightly", "x", "--required", "nope", "--output", "count=integer"},
		{"job", "step", "add", "ops/nightly", "x", "--output", "count=strange"},
		{"job", "step", "add", "ops/nightly", "x", "--retry", "11", "--run", "echo"},
		{"job", "step", "add", "ops/nightly", "x", "--run", "echo", "--after", "a", "--first"},
		{"job", "step", "add", "ops/nightly", "x", "--for-each", "run.events", "--steps", "cause"},
	} {
		*calls = nil
		if _, err := runCLI(t, client, args...); err == nil || len(daemonCalls(calls)) != 0 {
			t.Errorf("%v: err %v, calls %d; want an error and no call", args, err, len(daemonCalls(calls)))
		}
	}
	// --json gives the reply as it came.
	*calls = nil
	out, err = runCLI(t, client, "job", "step", "add", "ops/nightly", "upload", "--run", "./upload.sh", "--json")
	if err != nil || !strings.Contains(out, `"action": "step_add"`) || !strings.Contains(out, `"change_id": ""`) || len(daemonCalls(calls)) != 1 {
		t.Fatalf("json: %v\n%s", err, out)
	}
}

// TestLoopSteps: a list of steps numbers the steps of a loop, and the steps of
// a run show each item. --item reads the steps of one item.
func TestLoopSteps(t *testing.T) {
	client, calls := stepServer(t, func(c stepCall) (int, string) {
		if strings.HasPrefix(c.path, "/v1/jobs") {
			return ok(`{"job":"ops/nightly","steps":[{"id":"new","index":1},{"id":"each","index":2,"type":"each","steps":[{"id":"cause","index":1},{"id":"tell","index":2}]}]}`)
		}
		return ok(`{"run_id":"01A","steps":[{"step":"each","index":2,"type":"each","status":"failed","tries":[{"try":1}],"items_total":5,"items":[` +
			`{"item":1,"name":"Acme","status":"ok","duration_ms":3000},{"item":2,"name":"Blue","status":"failed","at_step":"Find the cause","error":"exit 1"}]}]}`)
	})
	out, err := runCLI(t, client, "job", "step", "list", "ops/nightly")
	if err != nil || !regexp.MustCompile(`(?s)2 .*each.*2\.1 .*cause.*2\.2 .*tell`).MatchString(out) {
		t.Fatalf("step list: %v\n%s", err, out)
	}
	out, err = runCLI(t, client, "runs", "steps", "01A")
	if err != nil || !regexp.MustCompile(`(?s)item 1 Acme .*ok .*item 2 Blue .*failed .*at Find the cause: exit 1.*3 items left out`).MatchString(out) {
		t.Fatalf("run steps: %v\n%s", err, out)
	}
	*calls = nil
	if _, err := runCLI(t, client, "runs", "steps", "01A", "--item", "2"); err != nil || daemonCalls(calls)[0].path != "/v1/runs/01A/steps?item=2" {
		t.Fatalf("run steps of an item: %v %+v", err, daemonCalls(calls))
	}
	*calls = nil
	if _, err := runCLI(t, client, "job", "step", "test", "ops/nightly", "tell", "--from-run", "01A", "--item", "2", "--json"); err != nil ||
		fmt.Sprint(daemonCalls(calls)[0].body) != "map[from_run:01A item:2]" {
		t.Fatalf("test of an item: %v %+v", err, daemonCalls(calls))
	}
}

// TestJobStepWriteRefused: a refused write prints the message of each error
// issue, and exits with 1.
func TestJobStepWriteRefused(t *testing.T) {
	client, _ := stepServer(t, func(stepCall) (int, string) {
		return http.StatusBadRequest, `{"error":{"code":"validation","message":"steps.ticket.if: reads a value from step triage","details":{"issues":[{"path":"steps.ticket.if","code":"step_ref","severity":"error","message":"reads a value from step triage"}]}}}`
	})
	code := captureExit(t)
	out, _ := runCLI(t, client, "job", "step", "set", "ops/nightly", "ticket", "if=steps.triage.cost > 0")
	if *code != 1 || !strings.Contains(out, "error: steps.ticket.if: reads a value from step triage\n") {
		t.Fatalf("exit %d out %q", *code, out)
	}
}

// TestJobStepTestMissing: a test that lacks a value prints the list and
// the hint, and exits with 1.
func TestJobStepTestMissing(t *testing.T) {
	client, calls := stepServer(t, func(stepCall) (int, string) {
		return http.StatusBadRequest, `{"error":{"code":"validation","message":"step upload needs steps.dump.path, steps.dump.size; type them, pick a run, or run the earlier steps first","details":{"missing":["steps.dump.path","steps.dump.size"]}}}`
	})
	code := captureExit(t)
	out, _ := runCLI(t, client, "job", "step", "test", "ops/nightly", "upload")
	if *code != 1 || !strings.Contains(out, "Missing: steps.dump.path, steps.dump.size. Use --input, --from-run or --run-earlier.\n") {
		t.Fatalf("exit %d out %q", *code, out)
	}
	// Both sources stop the command before the call. So does a missing step.
	*calls = nil
	if _, err := runCLI(t, client, "job", "step", "test", "ops/nightly", "upload", "--from-run", "01ABC", "--run-earlier"); err == nil || len(daemonCalls(calls)) != 0 {
		t.Fatalf("both sources: err %v, calls %d; want an error and no call", err, len(daemonCalls(calls)))
	}
	*calls = nil
	if _, err := runCLI(t, client, "job", "step", "test", "ops/nightly"); err == nil || len(daemonCalls(calls)) != 0 {
		t.Fatalf("no step: err %v, calls %d", err, len(daemonCalls(calls)))
	}
	// The sources ride the body, and the start prints the run.
	client, calls = stepServer(t, func(stepCall) (int, string) {
		return ok(`{"run":{"id":"01TEST","status":"running","role":"test"},"step":"upload","show":false}`)
	})
	out, err := runCLI(t, client, "job", "step", "test", "ops/nightly", "upload", "--from-run", "01ABC")
	if err != nil || out != "Started test 01TEST of step upload.\n" {
		t.Fatalf("the start: %v %q", err, out)
	}
	if sent := daemonCalls(calls)[0]; !reflect.DeepEqual(sent.body, map[string]any{"from_run": "01ABC"}) {
		t.Fatalf("the call: %+v", sent)
	}
	*calls = nil
	out, err = runCLI(t, client, "job", "step", "test", "ops/nightly", "upload", "--run-earlier", "--json")
	if err != nil || !strings.Contains(out, `"show": false`) || daemonCalls(calls)[0].body["run_earlier"] != true {
		t.Fatalf("json: %v %s %v", err, out, daemonCalls(calls))
	}
}

// TestJobStepTestFollow: --follow prints the step lines of the test until
// it ends, then the end of the run. The exit code is that of the run.
func TestJobStepTestFollow(t *testing.T) {
	const id = "01MAHCPJDKXGMMCQBG9A5C7ZD6"
	var mu sync.Mutex
	reads := 0
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		mu.Lock()
		defer mu.Unlock()
		switch {
		case strings.HasSuffix(r.URL.Path, "/steps/upload/test"):
			_, _ = fmt.Fprintf(w, `{"run":{"id":%q,"job":"ops/nightly","status":"running","runtime":"steps","role":"test"},"step":"upload","show":false}`, id)
		case r.URL.Path == "/v1/stream":
			w.Header().Set("Content-Type", "text/event-stream")
			_, _ = fmt.Fprintf(w, "data: {\"seq\":1,\"topic\":\"run.updated\",\"entity\":\"run\",\"id\":%q,\"attrs\":{\"status\":\"complete\",\"end_reason\":\"result\"}}\n\n", id)
		case strings.HasSuffix(r.URL.Path, "/steps"):
			items := `{"item":1,"name":"Acme","status":"ok","duration_ms":3000},{"item":2,"name":"Blue","status":"running","at_step":"tell"}`
			ask := `"status":"running","request_id":"01REQ","waiting":true,"tries":[{"try":1,"status":"running"}]`
			if reads++; reads > 1 {
				ask = `"status":"ok","summary":"Approve","request_id":"01REQ","tries":[{"try":1,"status":"ok"}]`
				items = strings.Replace(items, `"running"`, `"failed","error":"exit 1"`, 1)
			}
			_, _ = fmt.Fprintf(w, `{"run_id":%q,"runtime":"steps","help":null,"steps":[{"step":"upload","index":1,"type":"command","status":"ok","duration_ms":300,"max_tries":1,"tries":[{"try":1,"status":"ok"}]},{"step":"ask","index":2,"type":"ask",%s},{"step":"each","index":3,"type":"each","status":"running","tries":[{"try":1,"status":"running"}],"items":[%s]}]}`, id, ask, items)
		case strings.HasSuffix(r.URL.Path, id):
			status := "running"
			if r.URL.Query().Get("wait_ms") != "" {
				status = "complete"
			}
			_, _ = fmt.Fprintf(w, `{"id":%q,"job":"ops/nightly","status":%q,"runtime":"steps"}`, id, status)
		default:
			http.NotFound(w, r)
		}
	}))
	t.Cleanup(srv.Close)
	client := &APIClient{base: srv.URL, httpClient: srv.Client()}
	code := captureExit(t)
	out, err := runCLI(t, client, "job", "step", "test", "ops/nightly", "upload", "--follow")
	if err != nil || *code != -1 {
		t.Fatalf("follow: exit %d err %v\n%s", *code, err, out)
	}
	for _, want := range []string{"Started test " + id + " of step upload.\n", "✓ 1 upload 300ms\n", "… 2 ask waits for you: trebi request show 01REQ\n", "✓ 2 ask Approve\n", "✓ 3 each item 1 Acme 3s\n", "✕ 3 each item 2 Blue at tell: exit 1\n", "run " + id + " status=complete\n"} {
		if !strings.Contains(out, want) {
			t.Errorf("the output lacks %q:\n%s", want, out)
		}
	}
}

// TestJobStepAddAsk: the flags of an ask step make the definition, and add
// names the outputs that it gives.
func TestJobStepAddAsk(t *testing.T) {
	client, calls := stepServer(t, func(c stepCall) (int, string) {
		if c.method == http.MethodGet {
			return ok(`{"job":"ops/nightly","steps":[{"id":"triage"},{"id":"ask"}]}`)
		}
		return ok(`{"job":"ops/nightly","step":"ask","index":2,"issues":[]}`)
	})
	for _, tc := range []struct {
		args    []string
		def     map[string]any
		outputs string
	}{
		{
			[]string{"--ask", "Which leads?", "--items", "steps.new.items", "--label", "{{ item.org }}", "--field", "subject", "--long-field", "text=Message", "--while-waiting", "release"},
			map[string]any{"id": "ask", "ask": "Which leads?", "items": "steps.new.items", "label": "{{ item.org }}",
				"fields": []any{map[string]any{"name": "subject"}, map[string]any{"name": "text", "label": "Message", "multiline": true}}, "while_waiting": "release"},
			"approved, rejected, note",
		},
		{
			[]string{"--ask", "Send it?", "--input", "text=steps.triage.text", "--field", "text"},
			map[string]any{"id": "ask", "ask": "Send it?", "inputs": map[string]any{"text": "steps.triage.text"}, "fields": []any{map[string]any{"name": "text"}}},
			"answer, note, text",
		},
		{
			[]string{"--ask", "Which day?", "--options-from", "steps.new.days"},
			map[string]any{"id": "ask", "ask": "Which day?", "options": "steps.new.days"}, "answer, note",
		},
		{
			[]string{"--ask", "Open an issue?", "--input", "title=steps.triage.title", "--timeout", "2h", "--no-answer", "reject"},
			map[string]any{"id": "ask", "ask": "Open an issue?", "inputs": map[string]any{"title": "steps.triage.title"}, "timeout": "2h", "no_answer": "reject"}, "answer, note",
		},
		{
			[]string{"--ask", "Which one?", "--option", "Blue", "--option", "Green"},
			map[string]any{"id": "ask", "ask": "Which one?", "options": []string{"Blue", "Green"}}, "answer, note",
		},
		{
			[]string{"--ask", "What do I write?", "--answer", "text"},
			map[string]any{"id": "ask", "ask": "What do I write?", "answer": "text"}, "answer, note",
		},
	} {
		*calls = nil
		out, err := runCLI(t, client, append([]string{"job", "step", "add", "ops/nightly", "ask"}, tc.args...)...)
		if err != nil || !strings.Contains(out, "Outputs: "+tc.outputs+".") {
			t.Fatalf("%v: %v\n%s", tc.args, err, out)
		}
		if body := daemonCalls(calls)[0].body; !reflect.DeepEqual(body["definition"], roundTrip(t, tc.def)) {
			t.Errorf("%v: %v", tc.args, body)
		}
	}
}

// TestJobStepAddAction: the flags of an action step make the definition. A
// JSON list is a list, and a comma does not split a value.
func TestJobStepAddAction(t *testing.T) {
	step := `{"id":"ticket","type":"action","connection":"github","action":"create_issue","inputs":{"labels":"[\"bug\"]"},"input_values":{"labels":["bug"]}}`
	client, calls := stepServer(t, func(c stepCall) (int, string) {
		switch {
		case strings.HasSuffix(c.path, "/steps/ticket"):
			return ok(step)
		case strings.HasSuffix(c.path, "/test"):
			return ok(`{"show":true,"step":"ticket","type":"action","connection":"github","action":"create_issue","action_label":"Create an issue","state":"ask","inputs":{"labels":["bug"]},"run":{"id":"r1"}}`)
		case c.method == http.MethodGet:
			return ok(`{"job":"ops/nightly","steps":[{"id":"ticket"}]}`)
		}
		return ok(`{"job":"ops/nightly","step":"ticket","index":1,"issues":[]}`)
	})
	if out, err := runCLI(t, client, "job", "step", "add", "ops/nightly", "ticket", "--connection", "github", "--action", "create_issue",
		"--input", `labels=["bug","p1"]`, "--input", "title=One, two", "--input", "body={{ steps.a.text }}"); err != nil {
		t.Fatalf("add: %v\n%s", err, out)
	}
	want := map[string]any{"id": "ticket", "connection": "github", "action": "create_issue",
		"inputs": map[string]any{"labels": []string{"bug", "p1"}, "title": "One, two", "body": "{{ steps.a.text }}"}}
	if body := daemonCalls(calls)[0].body; !reflect.DeepEqual(body["definition"], roundTrip(t, want)) {
		t.Errorf("definition: %v", body)
	}
	// A tool of an MCP server has nested fields.
	*calls = nil
	if out, err := runCLI(t, client, "job", "step", "add", "ops/nightly", "failures", "--connection", "warehouse", "--action", "database",
		"--input", "action=query", "--input", `input={"query":"SELECT 1"}`, "--output", "rows=list"); err != nil {
		t.Fatalf("add a tool: %v\n%s", err, out)
	}
	want = map[string]any{"id": "failures", "connection": "warehouse", "action": "database",
		"inputs":  map[string]any{"action": "query", "input": map[string]any{"query": "SELECT 1"}},
		"outputs": map[string]any{"rows": map[string]any{"type": "list"}}}
	if body := daemonCalls(calls)[0].body; !reflect.DeepEqual(body["definition"], roundTrip(t, want)) {
		t.Errorf("definition of a tool: %v", body)
	}
	for _, tc := range []struct {
		args []string
		want string
	}{
		{[]string{"show", "ops/nightly", "ticket"}, "connection: github\naction: create_issue\ninput_values: {\"labels\":[\"bug\"]}\n"},
		{[]string{"test", "ops/nightly", "ticket", "--show"}, "connection github\naction create_issue (changes data, ask)\ninputs {\"labels\":[\"bug\"]}\n"},
		{[]string{"test", "ops/nightly", "ticket"}, "Started test r1 of step ticket.\nIt does the action for real: Create an issue on github.\n"},
	} {
		if out, err := runCLI(t, client, append([]string{"job", "step"}, tc.args...)...); err != nil || !strings.Contains(out, tc.want) {
			t.Errorf("%v: %v\n%s", tc.args, err, out)
		}
	}
}

// stepServer is a fake daemon. It records each call, and reply gives the
// status and the answer to a call.
func stepServer(t *testing.T, reply func(stepCall) (int, string)) (*APIClient, *[]stepCall) {
	t.Helper()
	calls := &[]stepCall{}
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		var body map[string]any
		_ = json.NewDecoder(r.Body).Decode(&body)
		*calls = append(*calls, stepCall{method: r.Method, path: r.URL.RequestURI(), body: body, header: r.Header.Clone()})
		status, text := reply(stepCall{method: r.Method, path: r.URL.RequestURI()})
		w.Header().Set("Content-Type", "application/json")
		w.WriteHeader(status)
		_, _ = w.Write([]byte(text))
	}))
	t.Cleanup(srv.Close)
	return &APIClient{base: srv.URL, httpClient: srv.Client()}, calls
}

// daemonCalls gives the calls of a recording after the lookups of the
// workspace hint, which the client makes before each call.
func daemonCalls(calls *[]stepCall) []stepCall {
	out := []stepCall{}
	for _, c := range *calls {
		if c.path != "/v1/workspaces" {
			out = append(out, c)
		}
	}
	return out
}

// ok is an answer of the fake daemon with the status 200.
func ok(text string) (int, string) { return http.StatusOK, text }

// roundTrip gives a value as the daemon decodes it from JSON.
func roundTrip(t *testing.T, v any) any {
	t.Helper()
	raw, err := json.Marshal(v)
	if err != nil {
		t.Fatal(err)
	}
	var out any
	if err := json.Unmarshal(raw, &out); err != nil {
		t.Fatal(err)
	}
	return out
}
