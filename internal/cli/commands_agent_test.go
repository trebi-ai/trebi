package cli

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strings"
	"sync"
	"testing"

	"github.com/trebi-ai/trebi/internal/request"
)

// agentTestServer answers the workspace, agents, and jobs routes the agent
// CLI touches, and records the requests it saw.
type agentTestServer struct {
	srv       *httptest.Server
	mu        sync.Mutex
	seen      []request.HTTPRequest
	jobsHits  int
	agentsHit map[string]int
	forQuery  string
	query     string
}

func (a *agentTestServer) client() *APIClient {
	return &APIClient{base: a.srv.URL, httpClient: a.srv.Client()}
}

func (a *agentTestServer) last() request.HTTPRequest {
	a.mu.Lock()
	defer a.mu.Unlock()
	if len(a.seen) == 0 {
		return request.HTTPRequest{}
	}
	return a.seen[len(a.seen)-1]
}

// TestAgentListCLI: `agent list` fans out workspaces, honors --workspace,
// and answers an "agents" envelope.
func TestAgentListCLI(t *testing.T) {
	a := newAgentTestServer(t)
	client := a.client()

	out, err := runCLI(t, client, "agent", "list", "--json")
	if err != nil {
		t.Fatal(err)
	}
	if a.jobsHits != 0 {
		t.Fatal("agent list must not hit /v1/jobs")
	}
	var env struct {
		Agents []map[string]any `json:"agents"`
	}
	if err := json.NewDecoder(strings.NewReader(out)).Decode(&env); err != nil {
		t.Fatalf("json %v %q", err, out)
	}
	if len(env.Agents) != 1 || env.Agents[0]["name"] != "cmo" || env.Agents[0]["kind"] != "agent" {
		t.Fatalf("agents envelope %q", out)
	}

	out, err = runCLI(t, client, "agent", "list", "--workspace", "two")
	if err != nil {
		t.Fatal(err)
	}
	if strings.Contains(out, "cmo") {
		t.Fatalf("--workspace two leaked ws1 agents: %q", out)
	}
}

// TestAgentCreateCLI: create is a PUT upsert; flags ride the body, and a bare
// create still puts (the daemon seeds AGENT.md).
func TestAgentCreateCLI(t *testing.T) {
	a := newAgentTestServer(t)
	client := a.client()

	if _, err := runCLI(t, client, "agent", "create", "cmo", "--workspace", "ws1", "--prompt", "Run growth."); err != nil {
		t.Fatal(err)
	}
	req := a.last()
	if req.Method != "PUT" || req.Path != "/v1/workspaces/ws1/agents/cmo" {
		t.Fatalf("create request %+v", req)
	}
	body, _ := req.Body.(map[string]any)
	if body["prompt"] != "Run growth." {
		t.Fatalf("create body %v", body)
	}

	if _, err := runCLI(t, client, "agent", "create", "scout", "--workspace", "ws1"); err != nil {
		t.Fatal(err)
	}
	req = a.last()
	if req.Method != "PUT" || req.Path != "/v1/workspaces/ws1/agents/scout" {
		t.Fatalf("bare create request %+v", req)
	}
}

// TestAgentDeleteMoveJobsTo: --move-jobs-to rides the query, and it does
// not go with --purge.
func TestAgentDeleteMoveJobsTo(t *testing.T) {
	a := newAgentTestServer(t)
	client := a.client()
	if _, err := runCLI(t, client, "agent", "delete", "cmo", "--workspace", "ws1", "--force", "--move-jobs-to", "ops"); err != nil {
		t.Fatal(err)
	}
	req := a.last()
	q, _ := url.ParseQuery(a.query)
	if req.Method != "DELETE" || req.Path != "/v1/workspaces/ws1/agents/cmo" || q.Get("move_jobs_to") != "ops" || q.Get("purge") != "" {
		t.Fatalf("delete request %+v query %q", req, a.query)
	}
	n := len(a.seen)
	if _, err := runCLI(t, client, "agent", "delete", "cmo", "--workspace", "ws1", "--force", "--move-jobs-to", "ops", "--purge"); err == nil {
		t.Fatal("--move-jobs-to with --purge: want an error")
	}
	if len(a.seen) != n {
		t.Fatalf("a refused delete sent a request: %+v", a.last())
	}
}

func newAgentTestServer(t *testing.T) *agentTestServer {
	t.Helper()
	// An empty TREBI_HOME keeps the machine's sticky/linked workspaces out of
	// workspace resolution, so --workspace names map only against the fake.
	t.Setenv("TREBI_HOME", t.TempDir())
	a := &agentTestServer{agentsHit: map[string]int{}}
	a.srv = httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		body := map[string]any{}
		if r.Body != nil {
			_ = json.NewDecoder(r.Body).Decode(&body)
		}
		a.mu.Lock()
		a.seen = append(a.seen, request.HTTPRequest{Method: r.Method, Path: r.URL.Path, Body: body})
		a.query = r.URL.RawQuery
		a.mu.Unlock()
		switch {
		case r.URL.Path == "/v1/jobs" && r.Method == http.MethodPost:
			_ = json.NewEncoder(w).Encode(map[string]any{"name": "cmo/weekly-digest"})
		case r.URL.Path == "/v1/jobs":
			a.mu.Lock()
			a.jobsHits++
			a.mu.Unlock()
			_ = json.NewEncoder(w).Encode(map[string]any{"jobs": []any{}})
		case r.URL.Path == "/v1/workspaces":
			_ = json.NewEncoder(w).Encode(map[string]any{"workspaces": []any{
				map[string]any{"id": "ws1", "name": "one"},
				map[string]any{"id": "ws2", "name": "two"},
			}})
		case strings.HasSuffix(r.URL.Path, "/agents"):
			a.mu.Lock()
			a.agentsHit[r.URL.Path]++
			a.forQuery = r.URL.Query().Get("for")
			a.mu.Unlock()
			id := strings.TrimSuffix(strings.TrimPrefix(r.URL.Path, "/v1/workspaces/"), "/agents")
			if id == "ws2" {
				_ = json.NewEncoder(w).Encode(map[string]any{"agents": []any{}})
				return
			}
			_ = json.NewEncoder(w).Encode(map[string]any{"agents": []any{map[string]any{
				"name": "cmo", "index_name": "cmo", "workspace_id": "ws1",
				"harness": "claude", "active": true, "memory": true, "job_count": 2,
				"description": "Growth plans and campaigns.",
			}}})
		case strings.HasSuffix(r.URL.Path, "/wake"):
			_ = json.NewEncoder(w).Encode(map[string]any{"id": "01ABC", "status": "running", "kind": "agent"})
		default:
			_ = json.NewEncoder(w).Encode(map[string]any{"ok": true})
		}
	}))
	t.Cleanup(a.srv.Close)
	return a
}

// TestOutboxReleaseCommand: release posts the scope in the query.
func TestOutboxReleaseCommand(t *testing.T) {
	for _, tc := range []struct {
		args  []string
		query string
	}{
		{[]string{"outbox", "release", "01R"}, "scope=once"},
		{[]string{"outbox", "release", "01R", "--allow", "contact"}, "scope=contact"},
		{[]string{"outbox", "release", "01R", "--allow", "parent"}, "scope=parent"},
		{[]string{"outbox", "release", "01R", "--allow", "connection"}, "scope=connection"},
	} {
		a := newAgentTestServer(t)
		if _, err := runCLI(t, a.client(), tc.args...); err != nil {
			t.Fatal(err)
		}
		req := a.last()
		if req.Method != "POST" || req.Path != "/v1/outbox/01R/release" || a.query != tc.query {
			t.Fatalf("%v: %+v query %q", tc.args, req, a.query)
		}
	}
	if _, err := runCLI(t, newAgentTestServer(t).client(), "outbox", "release"); err == nil {
		t.Fatal("release needs an id")
	}
}
