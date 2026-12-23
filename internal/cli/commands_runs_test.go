package cli

import (
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"reflect"
	"regexp"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/gorilla/websocket"
	"github.com/urfave/cli/v3"
)

const (
	testRunA = "01M45YXHC82B1BZ20D138P8KFE"
	testRunB = "01M45YXHC82B1BZ20D138P8KFF"
)

// runTestServer is a fake daemon for the wait and watch commands. Each GET of
// a run pops the next status of that run; the last status repeats.
type runTestServer struct {
	srv      *httptest.Server
	mu       sync.Mutex
	statuses map[string][]string
	outcome  string
	runtime  string
	polls    int
	waitMS   []string
	jobRuns  []string // newest first, as GET /v1/runs returns them
	nextRun  string   // starts after the first job run list
	live     string
	launched int
	delay    time.Duration // per run poll, like a server long-poll
}

func TestRunsWaitPollsUntilEnd(t *testing.T) {
	s := newRunTestServer(t)
	s.statuses[testRunA] = []string{"running", "running", "complete"}
	code := captureExit(t)
	out, err := runCLI(t, s.client(), "runs", "wait", testRunA)
	if err != nil {
		t.Fatal(err)
	}
	if *code != -1 || !strings.Contains(out, `"status": "complete"`) {
		t.Fatalf("exit %d out %s", *code, out)
	}
	if s.polls != 3 || s.waitMS[0] != "120000" {
		t.Fatalf("polls %d wait_ms %v", s.polls, s.waitMS)
	}
}

func TestRunsWaitOutlastsClientTimeout(t *testing.T) {
	s := newRunTestServer(t)
	s.statuses[testRunA] = []string{"complete"}
	s.delay = 300 * time.Millisecond
	client := s.client()
	client.httpClient.Timeout = 100 * time.Millisecond
	if _, err := runCLI(t, client, "runs", "wait", testRunA); err != nil {
		t.Fatalf("long-poll cut by the client timeout: %v", err)
	}
}

func TestRunsWaitExitCodes(t *testing.T) {
	cases := []struct {
		status, outcome, timeout string
		want                     int
	}{
		{status: "complete", want: -1},
		{status: "skipped", want: -1},
		{status: "failed", want: runExitFailed},
		{status: "timed_out", want: runExitFailed},
		{status: "parked", want: runExitParked},
		{status: "failed", outcome: "complete", want: -1},
		{status: "running", timeout: "1ms", want: runExitRunning},
	}
	for _, tc := range cases {
		s := newRunTestServer(t)
		s.statuses[testRunA] = []string{tc.status}
		s.outcome = tc.outcome
		code := captureExit(t)
		args := []string{"runs", "wait", testRunA}
		if tc.timeout != "" {
			args = append(args, "--timeout", tc.timeout)
		}
		_, _ = runCLI(t, s.client(), args...)
		if *code != tc.want {
			t.Errorf("%s/%s: exit %d, want %d", tc.status, tc.outcome, *code, tc.want)
		}
	}
}

func TestJobRunWaitPrintsResult(t *testing.T) {
	s := newRunTestServer(t)
	s.statuses[testRunA] = []string{"running", "failed"}
	code := captureExit(t)
	out, _ := runCLI(t, s.client(), "job", "run", "report", "--wait")
	if *code != runExitFailed || !strings.Contains(out, "run "+testRunA+" status=failed") {
		t.Fatalf("exit %d out %s", *code, out)
	}
}

func TestJobRunFollowPrintsEvents(t *testing.T) {
	s := newRunTestServer(t)
	s.statuses[testRunA] = []string{"running", "complete"}
	code := captureExit(t)
	out, err := runCLI(t, s.client(), "job", "run", "report", "-f")
	if err != nil {
		t.Fatal(err)
	}
	for _, want := range []string{"[assistant] checking memory", "[tool] Bash done", "status=complete"} {
		if !strings.Contains(out, want) {
			t.Fatalf("missing %q in:\n%s", want, out)
		}
	}
	if strings.Count(out, "— running") != 1 || *code != -1 {
		t.Fatalf("exit %d; status must print once on change:\n%s", *code, out)
	}
}

func TestRunsWatchJobPicksLiveRun(t *testing.T) {
	s := newRunTestServer(t)
	s.jobRuns = []string{testRunB}
	s.live = testRunA
	s.statuses[testRunA] = []string{"running", "parked"}
	code := captureExit(t)
	out, _ := runCLI(t, s.client(), "runs", "watch", "report")
	if !strings.Contains(out, "watching run "+testRunA) || *code != runExitParked {
		t.Fatalf("exit %d out %s", *code, out)
	}
}

func TestRunsWatchNextWaitsForNewRun(t *testing.T) {
	s := newRunTestServer(t)
	s.jobRuns = []string{testRunB}
	s.nextRun = testRunA
	s.statuses[testRunA] = []string{"complete"}
	out, err := runCLI(t, s.client(), "runs", "watch", "report", "--next", "--json")
	if err != nil {
		t.Fatal(err)
	}
	lines := strings.Split(strings.TrimSpace(out), "\n")
	var run map[string]any
	if err := json.Unmarshal([]byte(lines[len(lines)-1]), &run); err != nil || run["id"] != testRunA {
		t.Fatalf("last line %q: %v", lines[len(lines)-1], err)
	}
}

func TestRunsWatchNoRuns(t *testing.T) {
	s := newRunTestServer(t)
	if _, err := runCLI(t, s.client(), "runs", "watch", "report"); err == nil || !strings.Contains(err.Error(), "--next") {
		t.Fatalf("err %v", err)
	}
}

func newRunTestServer(t *testing.T) *runTestServer {
	t.Helper()
	s := &runTestServer{statuses: map[string][]string{}, runtime: "cli"}
	upgrader := websocket.Upgrader{}
	s.srv = httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		s.mu.Lock()
		defer s.mu.Unlock()
		w.Header().Set("Content-Type", "application/json")
		switch {
		case r.Method == http.MethodPost && strings.HasSuffix(r.URL.Path, "/run"):
			s.launched++
			_ = json.NewEncoder(w).Encode(map[string]any{"id": testRunA, "status": "running"})
		case r.URL.Path == "/v1/runs":
			list := []map[string]any{}
			if r.URL.Query().Get("status") == "running" {
				if s.live != "" {
					list = append(list, map[string]any{"id": s.live})
				}
			} else if len(s.jobRuns) > 0 {
				list = append(list, map[string]any{"id": s.jobRuns[0]})
			}
			if s.nextRun != "" {
				s.jobRuns = append([]string{s.nextRun}, s.jobRuns...)
				s.nextRun = ""
			}
			_ = json.NewEncoder(w).Encode(map[string]any{"runs": list})
		case strings.HasSuffix(r.URL.Path, "/attach"):
			conn, err := upgrader.Upgrade(w, r, nil)
			if err != nil {
				return
			}
			defer conn.Close()
			for _, f := range []map[string]any{
				{"type": "event", "data": map[string]any{"kind": "assistant", "text": "checking memory"}},
				{"type": "status", "data": map[string]any{"state": "running"}},
				{"type": "status", "data": map[string]any{"state": "running"}},
				{"type": "event", "data": map[string]any{"kind": "tool", "tool": "Bash", "status": "done"}},
				{"type": "ended"},
			} {
				_ = conn.WriteJSON(f)
			}
		case strings.HasPrefix(r.URL.Path, "/v1/runs/"):
			id := strings.TrimPrefix(r.URL.Path, "/v1/runs/")
			time.Sleep(s.delay)
			s.polls++
			s.waitMS = append(s.waitMS, r.URL.Query().Get("wait_ms"))
			seq := s.statuses[id]
			status := "running"
			if len(seq) > 0 {
				status = seq[0]
				if len(seq) > 1 {
					s.statuses[id] = seq[1:]
				}
			}
			run := map[string]any{"id": id, "job": "report", "status": status, "runtime": s.runtime}
			if s.outcome != "" {
				run["outcome"] = map[string]any{"status": s.outcome}
			}
			_ = json.NewEncoder(w).Encode(run)
		default:
			http.NotFound(w, r)
		}
	}))
	t.Cleanup(s.srv.Close)
	return s
}

func (s *runTestServer) client() *APIClient {
	return &APIClient{base: s.srv.URL, httpClient: s.srv.Client()}
}

// captureExit records the code of a cli.Exit instead of ending the test.
func captureExit(t *testing.T) *int {
	t.Helper()
	code := -1
	prev := cli.OsExiter
	cli.OsExiter = func(c int) { code = c }
	t.Cleanup(func() { cli.OsExiter = prev })
	return &code
}

func TestRunsActivityCommand(t *testing.T) {
	var gotQuery string
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/v1/stats/activity" {
			http.NotFound(w, r)
			return
		}
		gotQuery = r.URL.RawQuery
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(`{"from":"2026-03-10T00:00:00Z","to":"2026-03-11T00:00:00Z","bin_ms":3600000,"group":"agent","rows":[
			{"key":"agt_ops","kind":"agent","workspace_id":"ws","bins":[
				{"i":0,"done":2,"failed":1,"waiting":0,"running":0,"skipped":0,"tokens":1500,"cost_usd":0.25},
				{"i":3,"done":1,"failed":0,"waiting":1,"running":1,"skipped":0,"tokens":500,"cost_usd":0.5}],
			 "due":[{"i":5,"n":2},{"i":6,"n":1}]}]}`))
	}))
	defer srv.Close()
	client := &APIClient{base: srv.URL, httpClient: srv.Client()}

	out, err := runCLI(t, client, "runs", "activity", "--range", "30d", "--agent", "ops", "--workspace", "ws")
	if err != nil {
		t.Fatal(err)
	}
	for _, want := range []string{"from=", "bin=4h", "group=agent", "agent=ops", "workspace=ws"} {
		if !strings.Contains(gotQuery, want) {
			t.Errorf("query %q lacks %q", gotQuery, want)
		}
	}
	for _, want := range []string{"agt_ops", "2000", "0.7500", "6"} {
		if !strings.Contains(out, want) {
			t.Errorf("table lacks %q:\n%s", want, out)
		}
	}
	// The row sums the bins: 6 runs, 1 failed, 1 waiting, 1 running, 3 due.
	line := out[strings.Index(out, "agt_ops"):]
	row := strings.Fields(strings.ReplaceAll(strings.SplitN(line, "\n", 2)[0], "│", " "))
	if got := strings.Join(row, " "); got != "agt_ops 6 1 1 1 2000 0.7500 3" {
		t.Errorf("row %q", got)
	}

	if out, err = runCLI(t, client, "runs", "activity", "--json"); err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(gotQuery, "bin=1h") || !strings.Contains(out, `"rows"`) {
		t.Errorf("default range 7d with json: query %q out %s", gotQuery, out)
	}
	if _, err = runCLI(t, client, "runs", "activity", "--range", "year"); err == nil {
		t.Error("a bad range must fail")
	}
}

func TestRunsChaptersCommand(t *testing.T) {
	golden, err := os.ReadFile("../runs/testdata/chapters/claude-timed-out.golden.json")
	if err != nil {
		t.Fatal(err)
	}
	var gotPath string
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		gotPath = r.URL.Path
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write(golden)
	}))
	defer srv.Close()
	client := &APIClient{base: srv.URL, httpClient: srv.Client()}

	out, err := runCLI(t, client, "runs", "chapters", testRunA)
	if err != nil {
		t.Fatal(err)
	}
	if gotPath != "/v1/runs/"+testRunA+"/chapters" {
		t.Fatalf("path %s", gotPath)
	}
	for _, want := range []string{"No new messages since the last run.", "Searched the web", "Ended: timed_out", "(no answer)"} {
		if !strings.Contains(out, want) {
			t.Errorf("table lacks %q:\n%s", want, out)
		}
	}

	out, err = runCLI(t, client, "runs", "chapters", testRunA, "--json")
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(out, `"step_count": 21`) {
		t.Errorf("json:\n%s", out)
	}
	if _, err = runCLI(t, client, "runs", "chapters"); err == nil {
		t.Error("a missing id must fail")
	}
}

func TestRunsResourcesCommand(t *testing.T) {
	var gotPath string
	// later is a field that the typed view of the tables does not read.
	// It must still come through with --json.
	body := `{"run_id":"` + testRunA + `","live":false,"complete":true,"partial":true,
		"summary":{"skills_given":2,"skills_used":1,"connectors_given":1,"connectors_used":1,"tools":2,"tools_basic":2,"tools_local":1,"later":1},
		"skills":[{"kind":"skill","name":"deploy","given":true,"used":true,"count":2,"how":"skill_tool","ref":"global/deploy","source":"trebi"},
			{"kind":"skill","name":"review","given":true,"used":false,"count":0}],
		"connectors":[{"kind":"connector","name":"con_1","given":true,"used":true,"count":1,"how":"trebi","exact":true,"slug":"slack","operations":[{"name":"send","count":1}]}],
		"tools":[{"kind":"tool","name":"gh","given":true,"used":true,"count":3,"how":"command","coverage":"workspace"},
			{"kind":"tool","name":"axiom-cli","given":false,"used":true,"count":1,"how":"command","coverage":"local"},
			{"kind":"tool","name":"ls","given":false,"used":true,"count":4,"how":"command","coverage":"basic"},
			{"kind":"tool","name":"cat","given":false,"used":true,"count":2,"how":"command","coverage":"basic"}]}`
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		gotPath = r.URL.Path
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(body))
	}))
	defer srv.Close()
	client := &APIClient{base: srv.URL, httpClient: srv.Client()}

	out, err := runCLI(t, client, "runs", "resources", testRunA)
	if err != nil {
		t.Fatal(err)
	}
	if gotPath != "/v1/runs/"+testRunA+"/resources" {
		t.Fatalf("path %s", gotPath)
	}
	for _, want := range []string{"Skills", "deploy", "yes", "skill tool", "Connectors", "send ×1", "Tools", "gh", "Workspace", "axiom-cli", "Local", "and 2 basic tools", "Partial:"} {
		if !strings.Contains(out, want) {
			t.Errorf("output lacks %q:\n%s", want, out)
		}
	}
	// The basic tools are not rows of the table, and a run that is not live says so.
	if regexp.MustCompile(`(?m)^\s*│ (?:ls|cat)\s*│`).MatchString(out) || strings.Contains(out, "The run is live") {
		t.Errorf("the basic tools are rows, or the run is live:\n%s", out)
	}

	out, err = runCLI(t, client, "runs", "resources", testRunA, "--json")
	if err != nil {
		t.Fatal(err)
	}
	for _, want := range []string{`"tools_basic": 2`, `"later": 1`, `"exact": true`, `"partial": true`} {
		if !strings.Contains(out, want) {
			t.Errorf("json lacks %q:\n%s", want, out)
		}
	}
	if _, err = runCLI(t, client, "runs", "resources"); err == nil {
		t.Error("a missing id must fail")
	}
}

func TestRunsAnswerFlags(t *testing.T) {
	s := newOutputsServer(t)
	file := filepath.Join(t.TempDir(), "b.txt")
	if err := os.WriteFile(file, []byte("from the file\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	t.Setenv("TREBI_RUN_ID", "")
	// @- reads stdin: a pipe stands in for it.
	oldStdin := os.Stdin
	r, w, err := os.Pipe()
	if err != nil {
		t.Fatal(err)
	}
	if _, err := w.Write([]byte("from stdin")); err != nil {
		t.Fatal(err)
	}
	_ = w.Close()
	os.Stdin = r
	t.Cleanup(func() { os.Stdin = oldStdin; _ = r.Close() })
	out, err := runCLI(t, s.APIClient, "runs", "answer", "--run", testRunA,
		"--field", "a=1", "--field", "b=@"+file, "--field", "c=@-", "--values", `{"d": 4}`)
	if err != nil {
		t.Fatal(err)
	}
	method, path, body := s.last()
	fields, _ := body["fields"].(map[string]any)
	if method != http.MethodPost || path != "/v1/runs/"+testRunA+"/answer" || len(body) != 1 || len(fields) != 4 ||
		fields["a"] != "1" || fields["b"] != "from the file" || fields["c"] != "from stdin" || fields["d"] != float64(4) {
		t.Fatalf("%s %s body %v", method, path, body)
	}
	if out != answerOK {
		t.Fatalf("out = %q", out)
	}
	if out, err = runCLI(t, s.APIClient, "runs", "answer", "--run", testRunA, "--field", "a=1", "--json"); err != nil || !strings.Contains(out, `"valid": true`) {
		t.Fatalf("json: %v %q", err, out)
	}
	// The run of this process is the default run.
	t.Setenv("TREBI_RUN_ID", testRunB)
	if _, err = runCLI(t, s.APIClient, "runs", "answer", "--field", "a=1"); err != nil {
		t.Fatal(err)
	}
	if _, got, _ := s.last(); got != "/v1/runs/"+testRunB+"/answer" {
		t.Fatalf("path = %s, want the run of the environment", got)
	}
	t.Setenv("TREBI_RUN_ID", "")
	if _, err = runCLI(t, s.APIClient, "runs", "answer", "--field", "a=1"); err == nil || !strings.Contains(err.Error(), "run answer works only inside a run; pass --run") {
		t.Fatalf("no run: %v", err)
	}
	if _, err = runCLI(t, s.APIClient, "runs", "answer", "--run", testRunA, "--values", "[1]"); err == nil || !strings.Contains(err.Error(), "must be a JSON object") {
		t.Fatalf("a bad --values: %v", err)
	}
	// A refused answer prints one line for each problem and exits with 1.
	code := captureExit(t)
	out, _ = runCLI(t, s.APIClient, "runs", "answer", "--run", "refused", "--field", "severity=urgent")
	if *code != 1 || out != "error: severity: must be one of none, low, high\nerror: this run has no output severity2\n" {
		t.Fatalf("exit %d out %q", *code, out)
	}
}

// TestRunsOutputsJSON: the text lists each field and the state; --json
// prints only the values object.
func TestRunsOutputsJSON(t *testing.T) {
	s := newOutputsServer(t)
	out, err := runCLI(t, s.APIClient, "runs", "outputs", testRunA)
	if err != nil || out != "severity  high\ncount  3\nnone  -\nstate: valid\n" {
		t.Fatalf("text: %v %q", err, out)
	}
	if _, got, _ := s.last(); got != "/v1/runs/"+testRunA+"/outputs" {
		t.Fatalf("path = %s", got)
	}
	out, err = runCLI(t, s.APIClient, "runs", "outputs", testRunA, "--json")
	var values map[string]any
	if err != nil || json.Unmarshal([]byte(out), &values) != nil || len(values) != 2 || values["severity"] != "high" || values["count"] != float64(3) {
		t.Fatalf("json: %v %q", err, out)
	}
	if _, err = runCLI(t, s.APIClient, "runs", "outputs", testRunA, "--step", "triage", "--try", "2"); err != nil {
		t.Fatal(err)
	}
	if _, got, _ := s.last(); got != "/v1/runs/"+testRunA+"/outputs?step=triage&try=2" {
		t.Fatalf("path with a step and a try = %s", got)
	}
}

// TestRunAliasAnswer: trebi run is trebi runs. run answer and run outputs
// reach the same routes.
func TestRunAliasAnswer(t *testing.T) {
	s := newOutputsServer(t)
	out, err := runCLI(t, s.APIClient, "run", "answer", "--run", testRunA, "--field", "a=1")
	if err != nil || out != answerOK {
		t.Fatalf("run answer: %v %q", err, out)
	}
	if _, got, _ := s.last(); got != "/v1/runs/"+testRunA+"/answer" {
		t.Fatalf("path = %s", got)
	}
	if _, err = runCLI(t, s.APIClient, "run", "outputs", testRunA); err != nil {
		t.Fatal(err)
	}
	if _, got, _ := s.last(); got != "/v1/runs/"+testRunA+"/outputs" {
		t.Fatalf("path = %s", got)
	}
}

// outputsServer is a fake daemon for run answer and runs outputs. It keeps
// the method, the path, and the body of the last call.
type outputsServer struct {
	*APIClient
	mu     sync.Mutex
	method string
	path   string
	body   map[string]any
}

func newOutputsServer(t *testing.T) *outputsServer {
	t.Helper()
	s := &outputsServer{}
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		s.mu.Lock()
		s.method, s.path, s.body = r.Method, r.URL.RequestURI(), nil
		_ = json.NewDecoder(r.Body).Decode(&s.body)
		s.mu.Unlock()
		w.Header().Set("Content-Type", "application/json")
		switch {
		case strings.HasSuffix(r.URL.Path, "/refused/answer"):
			w.WriteHeader(http.StatusBadRequest)
			_, _ = w.Write([]byte(`{"error":{"code":"validation","message":"The outputs do not match their fields.","details":{"problems":[` +
				`{"field":"severity","code":"enum","message":"must be one of none, low, high"},` +
				`{"field":"severity2","code":"unknown","message":"this run has no output severity2"}]}}}`))
		case strings.HasSuffix(r.URL.Path, "/answer"):
			_, _ = w.Write([]byte(`{"valid":true,"given":2,"total":2,"message":"Outputs valid (2 of 2). End your turn."}`))
		default:
			_, _ = w.Write([]byte(`{"run_id":"01RUN","state":"valid","values":{"severity":"high","count":3},` +
				`"fields":[{"name":"severity","type":"string"},{"name":"count","type":"integer"},{"name":"none","type":"string"}]}`))
		}
	}))
	t.Cleanup(srv.Close)
	s.APIClient = &APIClient{base: srv.URL, httpClient: srv.Client()}
	return s
}

// last gives the method, the path, and the body of the last call.
func (s *outputsServer) last() (method, path string, body map[string]any) {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.method, s.path, s.body
}

const answerOK = "Outputs valid (2 of 2). End your turn.\n"

func TestRunsLogsStepPath(t *testing.T) {
	client, calls := stepServer(t, func(stepCall) (int, string) {
		return ok(`{"log":"line one\nline two\n","source":"file","stream":"stdout","offset":0,"total":2,"step":"upload","try":2,"tries":2}`)
	})
	out, err := runCLI(t, client, "runs", "logs", testRunA, "--step", "upload", "--try", "2", "--output")
	if err != nil || out != "line one\nline two\n" {
		t.Fatalf("step log: %v %q", err, out)
	}
	if path := daemonCalls(calls)[0].path; path != "/v1/runs/"+testRunA+"/steps/upload/log?stream=stdout&try=2" {
		t.Fatalf("path: %s", path)
	}
	*calls = nil
	for _, args := range [][]string{{"runs", "logs", testRunA, "--try", "2"}, {"runs", "logs", testRunA, "--output"}} {
		if _, err := runCLI(t, client, args...); err == nil || len(daemonCalls(calls)) != 0 {
			t.Errorf("%v: err %v, calls %d; want an error and no call", args, err, len(daemonCalls(calls)))
		}
	}
	// --follow prints each new line, and names a try that takes over.
	var got string
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		got = r.URL.RequestURI()
		w.Header().Set("Content-Type", "text/event-stream")
		_, _ = w.Write([]byte("event: ready\ndata: {\"offset\":0,\"total\":1,\"try\":1}\n\ndata: first\n\nevent: try\ndata: {\"try\":2}\n\ndata: second\n\n"))
	}))
	t.Cleanup(srv.Close)
	client = &APIClient{base: srv.URL, httpClient: srv.Client()}
	out, err = runCLI(t, client, "runs", "logs", testRunA, "--step", "upload", "--follow")
	if err != nil || out != "first\n— try 2 —\nsecond\n" || got != "/v1/runs/"+testRunA+"/steps/upload/log?follow=1" {
		t.Fatalf("follow: %v %q %s", err, out, got)
	}
	out, err = runCLI(t, client, "runs", "logs", testRunA, "--follow")
	if err != nil || out != "first\n— try 2 —\nsecond\n" || got != "/v1/runs/"+testRunA+"/log?follow=1" {
		t.Fatalf("follow the run log: %v %q %s", err, out, got)
	}
}

func TestRunsRetryFrom(t *testing.T) {
	client, calls := stepServer(t, func(stepCall) (int, string) {
		return ok(`{"action":"retry_from_step","from_step":"upload","run":{"id":"01NEW","status":"running"},"copied_steps":["dump","check"]}`)
	})
	out, err := runCLI(t, client, "runs", "retry", "01RUN", "--from", "upload")
	if err != nil || out != "Started 01NEW at step upload. Steps dump and check reuse their outputs.\n" {
		t.Fatalf("retry from: %v %q", err, out)
	}
	if call := daemonCalls(calls)[0]; call.path != "/v1/runs/01RUN/retry" || !reflect.DeepEqual(call.body, map[string]any{"from_step": "upload"}) {
		t.Fatalf("retry call: %+v", call)
	}
	client, calls = stepServer(t, func(stepCall) (int, string) {
		return ok(`{"action":"retry_from_step","from_step":"upload","run":{"id":"01NEW2","status":"running"},"copied_steps":[]}`)
	})
	if out, err = runCLI(t, client, "runs", "retry", "01RUN", "--from", "upload"); err != nil || out != "Started 01NEW2 at step upload. No step reuses outputs.\n" {
		t.Fatalf("retry with no copied step: %v %q", err, out)
	}
	*calls = nil
	if _, err = runCLI(t, client, "runs", "retry", "01RUN"); err != nil || daemonCalls(calls)[0].body != nil {
		t.Fatalf("retry with no step sends a body: %v %v", err, daemonCalls(calls))
	}
}

func TestJobRunSkipChecks(t *testing.T) {
	client, calls := stepServer(t, func(stepCall) (int, string) {
		return ok(`{"id":"` + testRunA + `","status":"complete"}`)
	})
	for _, tc := range []struct {
		args []string
		want bool
	}{
		{[]string{"job", "run", "report"}, false},
		{[]string{"job", "run", "report", "--skip-checks"}, true},
	} {
		*calls = nil
		if _, err := runCLI(t, client, tc.args...); err != nil {
			t.Fatal(err)
		}
		sent := daemonCalls(calls)
		if len(sent) != 1 || sent[0].path != "/v1/jobs/report/run" {
			t.Fatalf("%v: calls %+v", tc.args, sent)
		}
		if got, has := sent[0].body["skip_checks"]; has != tc.want || has && got != true {
			t.Errorf("%v: skip_checks %v (set %v)", tc.args, got, has)
		}
	}
}

func TestRunsSteps(t *testing.T) {
	client, calls := stepServer(t, func(stepCall) (int, string) {
		return ok(`{"run_id":"` + testRunA + `","runtime":"steps","help":{"run_id":"01HELP","agent":"ops","status":"complete","end_reason":"result","text":"The dump failed: the disk is full.\nMore."},"steps":[
			{"step":"dump","index":1,"type":"command","status":"ok","duration_ms":1500,"summary":"412 rows","max_tries":1,"tries":[{"try":1,"status":"ok"}]},
			{"step":"load","index":2,"name":"Load","type":"prompt","status":"failed","duration_ms":0,"cost_usd":0.0123,"max_tries":3,"tries":[{"try":1,"status":"failed"},{"try":2,"status":"failed"}]},
			{"step":"notify","index":3,"type":"job","status":"ok","outputs":{"title":"Disk full","n":3},"tries":[{"try":1,"status":"ok"}]}]}`)
	})
	out, err := runCLI(t, client, "runs", "steps", testRunA)
	if err != nil {
		t.Fatal(err)
	}
	for _, want := range []string{"#", "STEP", "TYPE", "STATUS", "TRIES", "TIME", "RESULT", "1s", "412 rows", "load", "prompt", "failed", "$0.0123", "n=3 title=Disk full", "ops answered: The dump failed: the disk is full. (run 01HELP)"} {
		if !strings.Contains(out, want) {
			t.Errorf("the table lacks %q:\n%s", want, out)
		}
	}
	if sent := daemonCalls(calls); sent[0].path != "/v1/runs/"+testRunA+"/steps" {
		t.Fatalf("path: %v", sent)
	}
	*calls = nil
	if out, err = runCLI(t, client, "runs", "steps", testRunA, "--json"); err != nil || !strings.Contains(out, `"run_id": "`+testRunA+`"`) || !strings.Contains(out, `"help": {`) {
		t.Fatalf("json: %v\n%s", err, out)
	}
}

func TestRunsListRole(t *testing.T) {
	client, calls := stepServer(t, func(stepCall) (int, string) { return ok(`{"runs":[]}`) })
	if _, err := runCLI(t, client, "runs", "list", "--role", "test"); err != nil || !strings.Contains(daemonCalls(calls)[0].path, "role=test") {
		t.Fatalf("role: %v %v", err, daemonCalls(calls))
	}
}

// TestRunWatchFollowSteps: a step run prints one line for each step when
// its newest try ends, then the end of the run. --json prints each step as
// one JSON line.
func TestRunWatchFollowSteps(t *testing.T) {
	var mu sync.Mutex
	reads := 0
	stepList := []string{
		`{"run_id":"` + testRunA + `","runtime":"steps","help":null,"steps":[
			{"step":"dump","index":1,"type":"command","status":"ok","duration_ms":10,"summary":"412 rows","max_tries":1,"tries":[{"try":1,"status":"ok"}]},
			{"step":"load","index":2,"name":"Load","type":"command","status":"failed","duration_ms":5,"summary":"","max_tries":3,"tries":[{"try":1,"status":"failed","end_reason":"exit","retry_at":"2026-12-23T07:00:00Z"}]},
			{"step":"notify","index":3,"type":"command","status":"pending","max_tries":1,"tries":[]},
			{"step":"copied","index":4,"type":"command","status":"copied","duration_ms":3,"tries":[{"try":0,"status":"copied"}]}]}`,
		`{"run_id":"` + testRunA + `","runtime":"steps","help":null,"steps":[
			{"step":"dump","index":1,"type":"command","status":"ok","duration_ms":10,"summary":"412 rows","max_tries":1,"tries":[{"try":1,"status":"ok"}]},
			{"step":"load","index":2,"name":"Load","type":"command","status":"ok","duration_ms":2000,"max_tries":3,"tries":[{"try":1,"status":"failed","end_reason":"exit","retry_at":"2026-12-23T07:00:00Z"},{"try":2,"status":"ok"}]},
			{"step":"notify","index":3,"type":"command","status":"pending","max_tries":1,"tries":[]},
			{"step":"copied","index":4,"type":"command","status":"copied","duration_ms":3,"tries":[{"try":0,"status":"copied"}]}]}`,
		`{"run_id":"` + testRunA + `","runtime":"steps","help":null,"steps":[
			{"step":"notify","index":3,"type":"command","status":"skipped","end_reason":"if","max_tries":1,"summary":"Skipped: the condition was false","tries":[{"try":1,"status":"skipped","end_reason":"if"}]}]}`,
	}
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		mu.Lock()
		defer mu.Unlock()
		switch {
		case r.URL.Path == "/v1/stream":
			if !strings.Contains(r.URL.Query().Get("topics"), "run.step.ended") {
				http.NotFound(w, r)
				return
			}
			w.Header().Set("Content-Type", "text/event-stream")
			_, _ = fmt.Fprintf(w, "data: {\"seq\":1,\"topic\":\"run.step.ended\",\"entity\":\"run\",\"id\":%q}\n\n", testRunA)
			_, _ = fmt.Fprintf(w, "data: {\"seq\":2,\"topic\":\"run.updated\",\"entity\":\"run\",\"id\":%q,\"attrs\":{\"status\":\"complete\",\"end_reason\":\"result\"}}\n\n", testRunA)
		case strings.HasSuffix(r.URL.Path, "/steps"):
			reads++
			_, _ = w.Write([]byte(stepList[min(reads, len(stepList))-1]))
		case strings.HasSuffix(r.URL.Path, testRunA):
			status := "running"
			if r.URL.Query().Get("wait_ms") != "" {
				status = "complete"
			}
			_, _ = w.Write([]byte(`{"id":"` + testRunA + `","job":"report","status":"` + status + `","runtime":"steps"}`))
		default:
			http.NotFound(w, r)
		}
	}))
	t.Cleanup(srv.Close)
	client := &APIClient{base: srv.URL, httpClient: srv.Client()}
	code := captureExit(t)
	out, err := runCLI(t, client, "runs", "watch", testRunA)
	if err != nil || *code != -1 {
		t.Fatalf("watch: exit %d err %v\n%s", *code, err, out)
	}
	for _, want := range []string{
		"run " + testRunA + " started · 4 steps\n",
		"✓ 1 dump 10ms 412 rows\n", "✕ 2 load try 1 of 3 failed\n", "↻ 4 copied 3ms\n",
		"✓ 2 load Load 2s\n", "– 3 notify Skipped: the condition was false\n",
		"run " + testRunA + " status=complete\n",
	} {
		if !strings.Contains(out, want) {
			t.Errorf("the watch output lacks %q:\n%s", want, out)
		}
	}
	if strings.Count(out, "✕ 2 load") != 1 || strings.Count(out, "✓ 2 load") != 1 {
		t.Errorf("a line must print one time for each try:\n%s", out)
	}
	reads = 0
	out, err = runCLI(t, client, "runs", "watch", testRunA, "--json")
	if err != nil {
		t.Fatal(err)
	}
	lines := strings.Split(strings.TrimSpace(out), "\n")
	steps := map[string]int{}
	for _, line := range lines {
		var m map[string]any
		if err := json.Unmarshal([]byte(line), &m); err != nil {
			t.Fatalf("not a JSON line: %q", line)
		}
		if step, ok := m["step"].(string); ok {
			steps[step]++
		}
	}
	if steps["dump"] != 1 || steps["load"] != 2 || steps["notify"] != 1 || steps["copied"] != 1 || len(lines) != 6 {
		t.Fatalf("json lines: %v of %d lines", steps, len(lines))
	}
}
