package api

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"reflect"
	"strings"
	"testing"

	"github.com/trebi-ai/trebi/internal/home"
	"github.com/trebi-ai/trebi/internal/pricing"
	"github.com/trebi-ai/trebi/internal/runs"
	"github.com/trebi-ai/trebi/internal/storetest"
	"github.com/trebi-ai/trebi/internal/tools"
)

// TestRunsListParent: the parent query of the run list gives the child runs
// of that run, of each role, in start order. The default list leaves the
// children of a step out. The run GET shows the link of a child and the cost
// of the Prompt steps of a steps run.
func TestRunsListParent(t *testing.T) {
	s, call := childServer(t)
	ctx := context.Background()
	parent, err := s.runs.Create(ctx, runs.CreateOpts{WorkspaceID: "ws_1", JobID: "jb_1", JobName: "ops/triage", Runtime: runs.RuntimeSteps})
	if err != nil {
		t.Fatal(err)
	}
	opts := runs.CreateOpts{WorkspaceID: "ws_1", JobID: "jb_1", JobName: "ops/triage", Harness: "fake", ParentRunID: parent.ID}
	var want []string
	for i, role := range []string{runs.RoleTest, runs.RoleStep, runs.RoleStep} {
		o := opts
		o.Role, o.ParentStepID = role, fmt.Sprintf("s%d", i)
		c, err := s.runs.Create(ctx, o)
		if err != nil {
			t.Fatal(err)
		}
		want = append(want, c.ID)
		if role == runs.RoleStep {
			if err := s.runs.Terminate(ctx, c.ID, runs.StatusComplete, runs.EndResult, &pricing.TokenUsage{HarnessUSD: 1.5}); err != nil {
				t.Fatal(err)
			}
		}
	}
	if code, body := call(http.MethodGet, "/v1/runs?parent="+parent.ID, "", nil); code != http.StatusOK || body["next_cursor"] != nil || !reflect.DeepEqual(listIDs(body), want) {
		t.Fatalf("children of the run: %d %v, want %v in start order", code, body, want)
	}
	// The default list has the normal runs only (T3a): no child of a step, and
	// no run of a test. The role test lists the child of that role.
	if code, body := call(http.MethodGet, "/v1/runs", "", nil); code != http.StatusOK || !reflect.DeepEqual(listIDs(body), []string{parent.ID}) {
		t.Fatalf("the default list: %d %v, want the parent run only", code, listIDs(body))
	}
	if code, body := call(http.MethodGet, "/v1/runs?role=test", "", nil); code != http.StatusOK || !reflect.DeepEqual(listIDs(body), []string{want[0]}) {
		t.Fatalf("the runs of a test: %d %v, want the child of the test role", code, listIDs(body))
	}
	code, body := call(http.MethodGet, "/v1/runs/"+want[1], "", nil)
	if code != http.StatusOK || body["role"] != runs.RoleStep || body["parent_run_id"] != parent.ID || body["parent_step_id"] != "s1" || body["kind"] != runs.KindJob {
		t.Fatalf("GET of a child: %d %v", code, body)
	}
	if code, body = call(http.MethodGet, "/v1/runs/"+parent.ID, "", nil); code != http.StatusOK || body["step_cost_usd"] != 3.0 || body["parent_run_id"] != nil {
		t.Fatalf("GET of the steps run: %d %v", code, body)
	}
}

// TestRetryStepRun409: a retry of the child of a step refuses. The step
// starts again from its workflow run.
func TestRetryStepRun409(t *testing.T) {
	s, call := childServer(t)
	_, child := stepChild(t, s, "")
	if err := s.runs.Terminate(context.Background(), child.ID, runs.StatusFailed, runs.EndOutput, nil); err != nil {
		t.Fatal(err)
	}
	code, body := call(http.MethodPost, "/v1/runs/"+child.ID+"/retry", "", nil)
	if code != http.StatusConflict || apiErrCode(body) != "step_run" {
		t.Fatalf("retry of a child: %d %v, want 409 step_run", code, body)
	}
}

// TestMarkStepRun409: a mark of the child of a step refuses. The result of
// the step comes from its child, and the workflow run takes the mark.
func TestMarkStepRun409(t *testing.T) {
	s, call := childServer(t)
	parent, child := stepChild(t, s, "")
	ctx := context.Background()
	for _, r := range []*runs.Run{child, parent} {
		if err := s.runs.Terminate(ctx, r.ID, runs.StatusFailed, runs.EndStep, nil); err != nil {
			t.Fatal(err)
		}
	}
	code, body := call(http.MethodPost, "/v1/runs/"+child.ID+"/mark", "", map[string]any{"status": "complete"})
	if code != http.StatusConflict || apiErrCode(body) != "step_run" {
		t.Fatalf("mark of a child: %d %v, want 409 step_run", code, body)
	}
	if code, body = call(http.MethodPost, "/v1/runs/"+parent.ID+"/mark", "", map[string]any{"status": "complete"}); code != http.StatusOK {
		t.Fatalf("mark of the workflow run: %d %v", code, body)
	}
}

// TestStepChildTokenActsAsJob: the token of a child of a step acts as the
// token of a job run. The guard of the kit refuses the child, as it refuses
// a job run, and lets a person pass.
func TestStepChildTokenActsAsJob(t *testing.T) {
	s, _ := childServer(t)
	tok := "step-child-token-000000000000000000"
	_, child := stepChild(t, s, tok)
	refused := false
	h := s.actorMiddleware(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		refused = s.refuseOutsideKit(w, r, "conn_1")
	}))
	send := func(token string) (int, string) {
		t.Helper()
		refused = false
		req := httptest.NewRequest(http.MethodPost, "/v1/connectors/conn_1/send", nil)
		if token != "" {
			req.Header.Set(tools.HeaderRunToken, token)
		}
		rec := httptest.NewRecorder()
		h.ServeHTTP(rec, req)
		return rec.Code, rec.Body.String()
	}
	if code, _ := send(""); refused || code != http.StatusOK {
		t.Fatalf("a person: refused %v code %d", refused, code)
	}
	code, body := send(tok)
	if !refused || code != http.StatusForbidden || !strings.Contains(body, "the run has no access to this connection") || child.Role != runs.RoleStep {
		t.Fatalf("the child token: refused %v code %d body %s", refused, code, body)
	}
}

// childServer opens an API server on a temporary home. call sends a request
// to its handler; token is the run token of the caller.
func childServer(t *testing.T) (s *Server, call func(method, path, token string, body any) (int, map[string]any)) {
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
	h := s.Handler()
	call = func(method, path, token string, body any) (int, map[string]any) {
		t.Helper()
		b, _ := json.Marshal(body)
		req := httptest.NewRequest(method, path, bytes.NewReader(b))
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
	return s, call
}

// stepChild puts a steps run and a child run of its Prompt step triage in
// the store. token is the run token of the child.
func stepChild(t *testing.T, s *Server, token string) (parent, child *runs.Run) {
	t.Helper()
	ctx := context.Background()
	opts := runs.CreateOpts{WorkspaceID: "ws_1", JobID: "jb_1", JobName: "ops/triage"}
	parent, err := s.runs.Create(ctx, runs.CreateOpts{WorkspaceID: opts.WorkspaceID, JobID: opts.JobID, JobName: opts.JobName, Runtime: runs.RuntimeSteps})
	if err != nil {
		t.Fatal(err)
	}
	opts.Harness, opts.ActorToken = "fake", token
	opts.Role, opts.ParentRunID, opts.ParentStepID = runs.RoleStep, parent.ID, "triage"
	if child, err = s.runs.Create(ctx, opts); err != nil {
		t.Fatal(err)
	}
	return parent, child
}

// listIDs gives the ids of the runs of a list reply.
func listIDs(body map[string]any) []string {
	var out []string
	if list, ok := body["runs"].([]any); ok {
		for _, raw := range list {
			if m, ok := raw.(map[string]any); ok {
				out = append(out, fmt.Sprint(m["id"]))
			}
		}
	}
	return out
}
