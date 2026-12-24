package api

import (
	"bytes"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"testing"
	"time"

	"github.com/trebi-ai/trebi/internal/home"
	"github.com/trebi-ai/trebi/internal/job"
	"github.com/trebi-ai/trebi/internal/runs"
	"github.com/trebi-ai/trebi/internal/storetest"
	"github.com/trebi-ai/trebi/internal/tools"
)

// The run tokens of the outputs tests. A token has 32 characters or more.
const (
	triageToken = "token-triage-0000000000000000000000"
	otherToken  = "token-other-0000000000000000000000"
	agentToken  = "token-agent-0000000000000000000000"
)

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
