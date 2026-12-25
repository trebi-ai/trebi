package cli

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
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
	stepCost float64 // left out when 0, as the daemon does
	polls    int
	waitMS   []string
	jobRuns  []string // newest first, as GET /v1/runs returns them
	nextRun  string   // starts after the first job run list
	live     string
	launched int
	delay    time.Duration // per run poll, like a server long-poll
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

// TestRunsShowStepCost: a step run shows the cost of its prompt steps only
// when it has one.
func TestRunsShowStepCost(t *testing.T) {
	for _, tc := range []struct {
		cost float64
		want string
	}{{0, ""}, {0.0123, "prompt steps cost: $0.0123\n"}} {
		s := newRunTestServer(t)
		s.runtime, s.stepCost = "steps", tc.cost
		out, err := runCLI(t, s.client(), "runs", "show", testRunA)
		if line, _, _ := strings.Cut(out, "{"); err != nil || line != tc.want {
			t.Fatalf("cost %v: %q (err %v), want %q", tc.cost, line, err, tc.want)
		}
	}
}

// TestRunsShowWaitingStep: a step run that waits names the question.
func TestRunsShowWaitingStep(t *testing.T) {
	client, _ := stepServer(t, func(c stepCall) (int, string) {
		if strings.HasSuffix(c.path, "/steps") {
			return ok(`{"steps":[{"step":"dump","index":1,"status":"ok"},{"step":"ask","index":2,"status":"running","request_id":"01REQ","waiting":true}]}`)
		}
		return ok(`{"id":"` + testRunA + `","status":"running","runtime":"steps","session_state":"waiting"}`)
	})
	out, err := runCLI(t, client, "runs", "show", testRunA)
	if line, _, _ := strings.Cut(out, "{"); err != nil || line != "step 2 of 2 waits for you: trebi request show 01REQ\n" {
		t.Fatalf("%q (err %v)", line, err)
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
			if s.stepCost > 0 {
				run["step_cost_usd"] = s.stepCost
			}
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
