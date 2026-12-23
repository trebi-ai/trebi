package api

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/trebi-ai/trebi/internal/agentcli"
	"github.com/trebi-ai/trebi/internal/home"
	"github.com/trebi-ai/trebi/internal/job"
	"github.com/trebi-ai/trebi/internal/pauses"
	"github.com/trebi-ai/trebi/internal/runs"
	"github.com/trebi-ai/trebi/internal/storetest"
	"github.com/trebi-ai/trebi/internal/tools"
	"github.com/trebi-ai/trebi/internal/visor"
	"github.com/trebi-ai/trebi/internal/waittest"
)

// The run tokens of the outputs tests. A token has 32 characters or more.
const (
	triageToken = "token-triage-0000000000000000000000"
	otherToken  = "token-other-0000000000000000000000"
	agentToken  = "token-agent-0000000000000000000000"
)

func TestLastLogLines(t *testing.T) {
	t.Parallel()
	got := lastLogLines("a\nb\nc\n", 2)
	if strings.Join(got, ",") != "b,c" {
		t.Fatalf("got %v", got)
	}
	if lastLogLines("", 10) != nil {
		t.Fatal("empty")
	}
	if got := lastLogLines("only", 100); len(got) != 1 || got[0] != "only" {
		t.Fatalf("short %v", got)
	}
}

func TestSliceLogLines(t *testing.T) {
	t.Parallel()
	var b strings.Builder
	for i := 1; i <= 10; i++ {
		fmt.Fprintf(&b, "L%02d\n", i)
	}
	chunk, offset, total := sliceLogLines(b.String(), 5, 3)
	if total != 10 || offset != 2 || strings.Join(chunk, ",") != "L03,L04,L05" {
		t.Fatalf("chunk=%v offset=%d total=%d", chunk, offset, total)
	}
	chunk, offset, total = sliceLogLines(b.String(), 2, 10)
	if offset != 0 || total != 10 || strings.Join(chunk, ",") != "L01,L02" {
		t.Fatalf("clamp chunk=%v offset=%d", chunk, offset)
	}
	chunk, offset, total = sliceLogLines(b.String(), 0, 5)
	if offset != 0 || total != 10 || len(chunk) != 0 {
		t.Fatalf("before 0: chunk=%v offset=%d total=%d", chunk, offset, total)
	}
}

func TestLogSuffixLines(t *testing.T) {
	t.Parallel()
	if logSuffixLines("abc", "abc") != nil {
		t.Fatal("equal")
	}
	got := logSuffixLines("ab", "abcd")
	if strings.Join(got, ",") != "cd" {
		t.Fatalf("suffix %v", got)
	}
	got = logSuffixLines("", "l1\nl2")
	if strings.Join(got, ",") != "l1,l2" {
		t.Fatalf("empty prev %v", got)
	}
	if logSuffixLines("xy", "ab") != nil {
		t.Fatal("rewrite is not a suffix")
	}
}

// TestLaunchOptsWorkingDirCoversG5: an AGENT.md resolves its cwd to the
// workspace root; a JOB.md keeps its own folder; working_dir: wins for both.
func TestLaunchOptsWorkingDirCoversG5(t *testing.T) {
	t.Parallel()
	wsDir := t.TempDir()
	agentMD := filepath.Join(wsDir, "agents", "cmo", "AGENT.md")
	if err := os.MkdirAll(filepath.Dir(agentMD), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(agentMD, []byte("---\nharness: claude\n---\n\nRun growth.\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	spec, err := job.ParseFile(agentMD)
	if err != nil {
		t.Fatal(err)
	}
	lopts := launchOpts(runCreateRequest{Kind: runs.KindAgent, Job: "cmo"}, runs.ReasonManual, pauses.Route{}, "", spec, nil)
	if lopts.WorkingDir != wsDir {
		t.Fatalf("agent cwd=%q want workspace root %q", lopts.WorkingDir, wsDir)
	}
}

// `trebi agent-hook` wraps the harness body in a payload string, so an
// approval opened from a waiting hook must still carry the question.
func TestHookQuestionReadsWrappedPayload(t *testing.T) {
	t.Parallel()
	cases := []struct {
		name string
		body string
		want string
	}{
		{"wrapped", `{"payload":"{\"question\":\"delete prod?\"}"}`, "delete prod?"},
		{"bare", `{"prompt":"delete prod?"}`, "delete prod?"},
		{"wrapped prose", `{"payload":"not json"}`, ""},
		{"empty", `{}`, ""},
		{"garbage", `nope`, ""},
	}
	for _, tt := range cases {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			if got := hookQuestion([]byte(tt.body)); got != tt.want {
				t.Fatalf("got %q want %q", got, tt.want)
			}
		})
	}
}

// Codex mints its own rollout id, so a trebi session id never matches a file
// name. The transcript is found by the directory the run launched in, which
// only reaches this reader because the run row persists it.
func TestReadTranscriptFindsCodexRolloutByWorkingDir(t *testing.T) {
	home := t.TempDir()
	t.Setenv("CODEX_HOME", filepath.Join(home, ".codex"))
	now := time.Now().UTC()
	dir := filepath.Join(home, ".codex", "sessions",
		now.Format("2006"), now.Format("01"), now.Format("02"))
	if err := os.MkdirAll(dir, 0o755); err != nil {
		t.Fatal(err)
	}
	workingDir := t.TempDir()
	rollout := filepath.Join(dir, "rollout-a-01a00000-0000-7000-8000-000000000001.jsonl")
	line := `{"type":"session_meta","payload":{"cwd":"` + workingDir +
		`","timestamp":"` + now.Add(-time.Minute).Format(time.RFC3339) + `"}}` + "\n"
	if err := os.WriteFile(rollout, []byte(line), 0o644); err != nil {
		t.Fatal(err)
	}

	s := &Server{}
	run := &runs.Run{
		ID: "r1", Harness: agentcli.Codex, SessionID: "trebi-minted-id",
		WorkingDir: workingDir, StartedAt: now.Add(-2 * time.Minute),
	}
	if _, _, ok := s.readTranscript(run); !ok {
		t.Fatal("no transcript for a run whose working dir names its rollout")
	}

	// Without the working dir there is nothing to match, which is the bug.
	run.WorkingDir = ""
	if _, _, ok := s.readTranscript(run); ok {
		t.Fatal("resolved a rollout with no working dir to match on")
	}
}

// TestRunResourcesRoute proves the read of the resources of a run: the
// three lists with the fields of an item, and 404 for an unknown run.
func TestRunResourcesRoute(t *testing.T) {
	_, get, runID, _ := resourcesServer(t)
	code, m := get("/v1/runs/" + runID + "/resources")
	if code != http.StatusOK {
		t.Fatalf("resources = %d %v", code, m)
	}
	if m["run_id"] != runID {
		t.Fatalf("run_id %v", m["run_id"])
	}
	lists := map[string][]map[string]any{}
	for _, list := range []string{"skills", "connectors", "tools"} {
		items, _ := m[list].([]any)
		if len(items) != 1 {
			t.Fatalf("%s = %v, want one item", list, m[list])
		}
		lists[list] = make([]map[string]any, len(items))
		for i, it := range items {
			lists[list][i], _ = it.(map[string]any)
		}
	}
	if skill := lists["skills"][0]; skill["kind"] != "skill" || skill["name"] != "deploy" || skill["given"] != true || skill["used"] != false ||
		skill["count"] != float64(0) || skill["ref"] != "global/deploy" || skill["source"] != "trebi" {
		t.Fatalf("skill = %v", skill)
	}
	conn := lists["connectors"][0]
	ops, _ := conn["operations"].([]any)
	if conn["given"] != true || conn["used"] != true || conn["count"] != float64(2) || conn["how"] != "trebi" || conn["slug"] != "slack" ||
		len(ops) != 1 || fmt.Sprint(ops[0]) != "map[count:2 name:send]" {
		t.Fatalf("connector = %v", conn)
	}
	if tool := lists["tools"][0]; tool["given"] != true || tool["used"] != false || tool["count"] != float64(0) || tool["coverage"] != "workspace" {
		t.Fatalf("tool = %v", tool)
	}
	if sum := fmt.Sprint(m["summary"]); sum != "map[connectors_given:1 connectors_used:1 skills_given:1 skills_used:0 tools:0 tools_basic:0 tools_local:0]" {
		t.Fatalf("summary = %s", sum)
	}
	if code, m := get("/v1/runs/01UNKNOWN/resources"); code != http.StatusNotFound || fmt.Sprint(m["error"].(map[string]any)["code"]) != "not_found" {
		t.Fatalf("unknown run = %d %v", code, m)
	}
}

// TestRunGetHasUsedSummary proves that the read of a run carries the
// summary of its used set, and only when the run has a row.
func TestRunGetHasUsedSummary(t *testing.T) {
	_, get, runID, bareID := resourcesServer(t)
	code, m := get("/v1/runs/" + runID)
	used, _ := m["used"].(map[string]any)
	if code != http.StatusOK || fmt.Sprint(used) != "map[connectors_given:1 connectors_used:1 skills_given:1 skills_used:0 tools:0 tools_basic:0 tools_local:0]" {
		t.Fatalf("a run with rows: %d used %v", code, m["used"])
	}
	if code, m = get("/v1/runs/" + bareID); code != http.StatusOK {
		t.Fatalf("a run with no row: %d %v", code, m)
	}
	if _, has := m["used"]; has {
		t.Fatalf("a run with no row has used: %v", m["used"])
	}
}

// resourcesServer is a server with two runs. The first has rows of
// resources: a skill, a connector, and a tool that its launch gave, and two
// sends of the run through Trebi. The second has no row.
func resourcesServer(t *testing.T) (s *Server, get func(path string) (int, map[string]any), runID, bareID string) {
	t.Helper()
	dir := t.TempDir()
	home.SetBase(dir)
	t.Setenv("TREBI_HOME", dir)
	t.Cleanup(func() { home.SetBase("") })
	st, err := storetest.OpenPath(filepath.Join(dir, "trebi.db"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = st.Close() })
	s = New(st, Options{})
	ctx := t.Context()
	newRun := func() string {
		t.Helper()
		run, err := s.runs.Create(ctx, runs.CreateOpts{WorkspaceID: "ws_1", JobID: "jb_1", JobName: "ops/digest", Kind: runs.KindJob, Harness: "fake"})
		if err != nil {
			t.Fatal(err)
		}
		return run.ID
	}
	runID, bareID = newRun(), newRun()
	if _, err := st.DB().Exec(`INSERT INTO run_resources (run_id, part, kind, name, given, calls, how, exact, coverage, first_at, detail_json) VALUES
		(?, 'launch:1', 'skill', 'deploy', 1, 0, '', 0, '', NULL, '{"ref":"global/deploy","source":"trebi"}'),
		(?, 'launch:1', 'connector', 'con_1', 1, 0, '', 0, '', NULL, '{"id":"con_1","slug":"slack","title":"Slack"}'),
		(?, 'launch:1', 'tool', 'gh', 1, 0, '', 0, 'workspace', NULL, '{}')`, runID, runID, runID); err != nil {
		t.Fatal(err)
	}
	for range 2 {
		s.runs.NoteThroughTrebi(ctx, runID, "con_1", "send")
	}
	h := s.Handler()
	get = func(path string) (int, map[string]any) {
		t.Helper()
		rec := httptest.NewRecorder()
		h.ServeHTTP(rec, httptest.NewRequest(http.MethodGet, path, nil))
		var m map[string]any
		_ = json.Unmarshal(rec.Body.Bytes(), &m)
		return rec.Code, m
	}
	return s, get, runID, bareID
}

// TestRunAnswerRoute: a run token gives the outputs of its own run as self,
// a call adds to the earlier values, and the read of the outputs gives them.
func TestRunAnswerRoute(t *testing.T) {
	_, call, runID := outputsServer(t)
	code, m := call(http.MethodPost, "/v1/runs/self/answer", triageToken, map[string]any{"fields": map[string]any{"severity": "low"}})
	if code != http.StatusOK || m["message"] != "Saved 1 of 3. Still missing: title, summary." || m["valid"] != false || m["given"] != float64(1) {
		t.Fatalf("first answer = %d %v", code, m)
	}
	code, m = call(http.MethodPost, "/v1/runs/"+runID+"/answer", triageToken,
		map[string]any{"fields": map[string]any{"title": "Disk full", "summary": "Fixed"}})
	if code != http.StatusOK || m["message"] != "Outputs valid (3 of 3). End your turn." || m["valid"] != true {
		t.Fatalf("second answer = %d %v", code, m)
	}
	code, m = call(http.MethodGet, "/v1/runs/"+runID+"/outputs", "", nil)
	values, _ := m["values"].(map[string]any)
	fields, _ := m["fields"].([]any)
	if code != http.StatusOK || m["run_id"] != runID || m["state"] != "valid" || values["severity"] != "low" || values["title"] != "Disk full" || len(fields) != 3 {
		t.Fatalf("outputs = %d %v", code, m)
	}
	// The run wire carries the state and the values.
	code, m = call(http.MethodGet, "/v1/runs/"+runID, "", nil)
	if outputs, _ := m["outputs"].(map[string]any); code != http.StatusOK || m["outputs_state"] != "valid" || outputs["summary"] != "Fixed" {
		t.Fatalf("run = %d state %v outputs %v", code, m["outputs_state"], m["outputs"])
	}
}

// TestRunAnswerOtherRun403: only the run itself gives its outputs. A person,
// and a run that names another run, get 403.
func TestRunAnswerOtherRun403(t *testing.T) {
	s, call, runID := outputsServer(t)
	other, err := s.runs.Create(t.Context(), runs.CreateOpts{WorkspaceID: "ws_1", JobID: "jb_1", JobName: "ops/triage", Kind: runs.KindJob, Harness: "fake", ActorToken: otherToken})
	if err != nil {
		t.Fatal(err)
	}
	for _, tc := range []struct{ name, path, token string }{
		{"no actor", "/v1/runs/" + runID + "/answer", ""},
		{"no actor as self", "/v1/runs/self/answer", ""},
		{"another run", "/v1/runs/" + other.ID + "/answer", triageToken},
	} {
		if code, m := call(http.MethodPost, tc.path, tc.token, map[string]any{"fields": map[string]any{"severity": "low"}}); code != http.StatusForbidden {
			t.Errorf("%s: %d %v, want 403", tc.name, code, m)
		}
	}
	// The token of an ended run is dead: 401.
	if err := s.runs.Terminate(t.Context(), other.ID, runs.StatusComplete, runs.EndResult, nil); err != nil {
		t.Fatal(err)
	}
	if code, _ := call(http.MethodPost, "/v1/runs/self/answer", otherToken, map[string]any{"fields": map[string]any{}}); code != http.StatusUnauthorized {
		t.Fatalf("a dead token: %d, want 401", code)
	}
	// An agent run declares no outputs. The write gate of an agent lets it through to its own answer: 409.
	if _, err := s.st.DB().Exec(`INSERT INTO job_index (id, workspace_id, name, path, updated_at) VALUES ('agt_cmo', 'ws_1', 'cmo', 'p', ?)`,
		time.Now().UTC().Format(time.RFC3339)); err != nil {
		t.Fatal(err)
	}
	if _, err = s.runs.Create(t.Context(), runs.CreateOpts{WorkspaceID: "ws_1", JobID: "agt_cmo", JobName: "cmo", Kind: runs.KindAgent, Harness: "fake", ActorToken: agentToken}); err != nil {
		t.Fatal(err)
	}
	if code, m := call(http.MethodPost, "/v1/runs/self/answer", agentToken, map[string]any{"fields": map[string]any{"a": "b"}}); code != http.StatusConflict || apiErrCode(m) != "no_outputs" {
		t.Fatalf("an agent run: %d %v, want 409 no_outputs", code, m)
	}
}

// TestRunAnswerValidation400: a refused answer gives 400 validation with the
// problem list in its details.
func TestRunAnswerValidation400(t *testing.T) {
	_, call, _ := outputsServer(t)
	code, m := call(http.MethodPost, "/v1/runs/self/answer", triageToken, map[string]any{"fields": map[string]any{"severity": "urgent", "severity2": "high"}})
	e, _ := m["error"].(map[string]any)
	details, _ := e["details"].(map[string]any)
	problems, _ := details["problems"].([]any)
	if code != http.StatusBadRequest || apiErrCode(m) != "validation" || len(problems) != 2 {
		t.Fatalf("answer = %d %v", code, m)
	}
	codes, messages := map[string]string{}, map[string]string{}
	for _, p := range problems {
		m, _ := p.(map[string]any)
		codes[fmt.Sprint(m["field"])] = fmt.Sprint(m["code"])
		messages[fmt.Sprint(m["field"])] = fmt.Sprint(m["message"])
	}
	if len(problems) != 2 || codes["severity"] != "enum" || messages["severity"] != "must be one of none, low, high" ||
		codes["severity2"] != "unknown" || messages["severity2"] != "this run has no output severity2" {
		t.Fatalf("problems = %v", problems)
	}
	if code, m := call(http.MethodPost, "/v1/runs/self/answer", triageToken, nil); code != http.StatusBadRequest {
		t.Fatalf("no fields: %d %v, want 400", code, m)
	}
}

// TestRunOutputsRoute: the read of the outputs answers 404 for an unknown
// run and for a step of a run with no steps, 400 for a bad try, and 409 for
// a run with no outputs.
func TestRunOutputsRoute(t *testing.T) {
	s, call, runID := outputsServer(t)
	if code, m := call(http.MethodPost, "/v1/runs/self/answer", triageToken, map[string]any{"fields": map[string]any{"severity": "low"}}); code != http.StatusOK {
		t.Fatalf("answer = %d %v", code, m)
	}
	code, m := call(http.MethodGet, "/v1/runs/"+runID+"/outputs", "", nil)
	if values, _ := m["values"].(map[string]any); code != http.StatusOK || m["state"] != "pending" || values["severity"] != "low" || len(values) != 1 {
		t.Fatalf("outputs = %d %v", code, m)
	}
	for _, tc := range []struct {
		path string
		code int
		err  string
	}{
		{"/v1/runs/01UNKNOWN/outputs", http.StatusNotFound, "not_found"},
		{"/v1/runs/" + runID + "/outputs?step=a", http.StatusNotFound, "not_found"},
		{"/v1/runs/" + runID + "/outputs?try=soon", http.StatusBadRequest, "validation"},
		{"/v1/runs/" + runID + "/outputs?try=-1", http.StatusBadRequest, "validation"},
	} {
		if code, m := call(http.MethodGet, tc.path, "", nil); code != tc.code || apiErrCode(m) != tc.err {
			t.Errorf("%s = %d %v, want %d %s", tc.path, code, m, tc.code, tc.err)
		}
	}
	plain, err := s.runs.Create(t.Context(), runs.CreateOpts{WorkspaceID: "ws_1", JobID: "jb_1", JobName: "ops/digest", Kind: runs.KindJob, Harness: "fake"})
	if err != nil {
		t.Fatal(err)
	}
	if code, m := call(http.MethodGet, "/v1/runs/"+plain.ID+"/outputs", "", nil); code != http.StatusConflict || apiErrCode(m) != "no_outputs" {
		t.Fatalf("a run with no outputs = %d %v, want 409 no_outputs", code, m)
	}
}

// apiErrCode gives the code of an API error body.
func apiErrCode(m map[string]any) string {
	e, _ := m["error"].(map[string]any)
	return fmt.Sprint(e["code"])
}

// outputsServer is a server with a running job run that declares three
// outputs. call sends a request with a run token ("" for a person).
func outputsServer(t *testing.T) (s *Server, call func(method, path, token string, body any) (int, map[string]any), runID string) {
	t.Helper()
	dir := t.TempDir()
	home.SetBase(dir)
	t.Setenv("TREBI_HOME", dir)
	t.Cleanup(func() { home.SetBase("") })
	st, err := storetest.OpenPath(filepath.Join(dir, "trebi.db"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = st.Close() })
	s = New(st, Options{})
	run, err := s.runs.Create(t.Context(), runs.CreateOpts{
		WorkspaceID: "ws_1", JobID: "jb_1", JobName: "ops/triage", Kind: runs.KindJob, Harness: "fake",
		ActorToken: triageToken,
		Outputs: job.Outputs{
			{Name: "severity", Type: job.InputString, Required: true, Enum: []string{"none", "low", "high"}},
			{Name: "title", Type: job.InputString, Required: true},
			{Name: "summary", Type: job.InputString, Required: true},
		},
	})
	if err != nil {
		t.Fatal(err)
	}
	h := s.Handler()
	call = func(method, path, token string, body any) (int, map[string]any) {
		t.Helper()
		var r io.Reader
		if body != nil {
			b, _ := json.Marshal(body)
			r = bytes.NewReader(b)
		}
		req := httptest.NewRequest(method, path, r)
		if body != nil {
			req.Header.Set("Content-Type", "application/json")
		}
		if token != "" {
			req.Header.Set(tools.HeaderRunToken, token)
		}
		rec := httptest.NewRecorder()
		h.ServeHTTP(rec, req)
		var m map[string]any
		_ = json.Unmarshal(rec.Body.Bytes(), &m)
		return rec.Code, m
	}
	return s, call, run.ID
}

// TestRunRetryStepRun: the retry route of a failed step run starts a new
// run at the step that failed. A complete step run, a live step run, and a
// failed step run with no failed step refuse.
func TestRunRetryStepRun(t *testing.T) {
	dir := t.TempDir()
	home.SetBase(dir)
	t.Setenv("TREBI_HOME", dir)
	t.Cleanup(func() { home.SetBase("") })
	st, err := storetest.OpenPath(filepath.Join(dir, "trebi.db"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = st.Close() })
	s := New(st, Options{})
	ctx := context.Background()
	host, err := s.runs.SessionHost(ctx)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { s.runs.DetachStepRuns(ctx); _ = s.Shutdown(ctx) })
	wsDir := t.TempDir()
	jobDir := filepath.Join(wsDir, "agents", "ops", "bad")
	if err := os.MkdirAll(jobDir, 0o755); err != nil {
		t.Fatal(err)
	}
	agent := filepath.Join(wsDir, "agents", "ops", "AGENT.md")
	if err := os.WriteFile(agent, []byte("---\ndescription: Test agent.\nharness: fake\n---\n\nRun.\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	steps := "---\nruntime: steps\nsteps:\n  - id: one\n    run: echo one\n  - id: two\n    run: exit 1\n  - id: three\n    run: echo three\n---\n"
	if err := os.WriteFile(filepath.Join(jobDir, "JOB.md"), []byte(steps), 0o644); err != nil {
		t.Fatal(err)
	}
	ws, err := s.ws.Add(ctx, wsDir, "steps-ws")
	if err != nil {
		t.Fatal(err)
	}
	if err := s.ws.RebuildIndex(ctx, ws); err != nil {
		t.Fatal(err)
	}
	jobRow, err := s.ws.JobByName(ctx, ws.ID, "ops/bad")
	if err != nil {
		t.Fatal(err)
	}
	j, err := s.ws.StepJob(ctx, jobRow.ID)
	if err != nil {
		t.Fatal(err)
	}
	plan, err := json.Marshal(runs.StepRunPlan{Steps: j.Steps})
	if err != nil {
		t.Fatal(err)
	}
	now := time.Now().UTC().Format(time.RFC3339Nano)
	// put adds a step run of the job in the state status with the end
	// reason end. rows is the state of its steps: "failed" is a step one
	// that ended well and a step two that failed, "ok" is two steps that
	// ended well, "" is no row.
	put := func(id, status, end, rows string) {
		t.Helper()
		var stepsJSON any
		if rows != "" {
			stepsJSON = string(plan)
		}
		if _, err := st.DB().Exec(`INSERT INTO runs (id,workspace_id,job_id,kind,reason,status,end_reason,trace_id,started_at,updated_at,runtime,steps_json)
			VALUES (?,?,?,'job','manual',?,?,'t',?,?,'steps',?)`, id, ws.ID, jobRow.ID, status, end, now, now, stepsJSON); err != nil {
			t.Fatal(err)
		}
		if rows == "" {
			return
		}
		two := "'two',1,1,'command','ok','exit',0"
		if rows == "failed" {
			two = "'two',1,1,'command','failed','exit',1"
		}
		if _, err := st.DB().Exec(`INSERT INTO run_steps (run_id, step_id, try, idx, type, status, end_reason, exit_code, started_at, ended_at, duration_ms)
			VALUES (?,'one',1,0,'command','ok','exit',0,?,?,10), (?,`+two+`,?,?,10)`, id, now, now, id, now, now); err != nil {
			t.Fatal(err)
		}
	}
	put("01FAILED", "failed", "step", "failed")
	put("01DONE", "complete", "result", "")
	put("01NOSTEP", "failed", "step", "")
	put("01OUTPUTS", "failed", "output", "ok")
	put("01SKIPPED", "skipped", "when", "")

	h := s.Handler()
	call := func(method, path string) (int, map[string]any) {
		t.Helper()
		rec := httptest.NewRecorder()
		h.ServeHTTP(rec, httptest.NewRequest(method, path, nil))
		var m map[string]any
		_ = json.Unmarshal(rec.Body.Bytes(), &m)
		return rec.Code, m
	}
	retry := func(id string) (int, map[string]any) {
		t.Helper()
		return call(http.MethodPost, "/v1/runs/"+id+"/retry")
	}
	errCode := func(m map[string]any) string {
		e, _ := m["error"].(map[string]any)
		return fmt.Sprint(e["code"])
	}
	// waitEnd waits for the run id to end. The job fails at its second step.
	waitEnd := func(id string) {
		t.Helper()
		waittest.Until(t, "run "+id+" to end", func() bool {
			_, m := call(http.MethodGet, "/v1/runs/"+id)
			status, _ := m["status"].(string)
			return status == "failed"
		})
	}

	code, body := retry("01FAILED")
	run, _ := body["run"].(map[string]any)
	if code != http.StatusCreated || body["action"] != "retry_from_step" || body["from_step"] != "two" ||
		run["id"] == "01FAILED" || run["previous_run_id"] != "01FAILED" || run["from_step"] != "two" {
		t.Fatalf("retry of a failed step run: %d %v", code, body)
	}
	// The new run starts with a copy of the steps before the failed step,
	// and fails again at that step.
	waitEnd(run["id"].(string))
	rows, err := s.runs.RunSteps(ctx, run["id"].(string))
	if err != nil || len(rows) != 2 || rows[0].StepID != "one" || rows[0].Status != runs.StepCopied || rows[0].CopiedFrom != "01FAILED" ||
		rows[1].StepID != "two" || rows[1].Status != runs.StepFailed {
		t.Fatalf("rows of the new run: %+v %v", rows, err)
	}
	// A run that no step failed starts again at its first step.
	code, body = retry("01OUTPUTS")
	run, _ = body["run"].(map[string]any)
	if code != http.StatusCreated || body["action"] != "retry_from_step" || body["from_step"] != "one" ||
		run["id"] == "01OUTPUTS" || run["previous_run_id"] != "01OUTPUTS" {
		t.Fatalf("retry of a run that the outputs check ended: %d %v", code, body)
	}
	waitEnd(run["id"].(string))
	// A Skipped run is a replay of the job.
	code, body = retry("01SKIPPED")
	if code != http.StatusCreated || body["id"] == "01SKIPPED" || body["reason"] != "replay" {
		t.Fatalf("retry of a Skipped run: %d %v, want a replay", code, body)
	}
	waitEnd(body["id"].(string))

	put("01LIVE", "running", "", "")
	for _, tc := range []struct {
		id   string
		code int
		name string
	}{{"01DONE", http.StatusConflict, "conflict"}, {"01LIVE", http.StatusConflict, "conflict"}, {"01NOSTEP", http.StatusNotFound, "not_found"}} {
		if code, body := retry(tc.id); code != tc.code || errCode(body) != tc.name {
			t.Fatalf("retry of %s: %d %v, want %d %s", tc.id, code, body, tc.code, tc.name)
		}
	}
	// A holder of a step session writes its last files after its step ends.
	// Each holder must be gone before the cleanup removes the home.
	waittest.Until(t, "the holders of the step sessions to exit", func() bool { return visor.HoldersGone(ctx, host) })
}
