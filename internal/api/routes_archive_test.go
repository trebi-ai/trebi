package api_test

import (
	"net/http"
	"net/url"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestJobArchiveRoute(t *testing.T) {
	_, base, _ := startAPI(t)
	wsDir := t.TempDir()
	jobFile := writeJobFile(t, wsDir, "ops/old")
	writeJobFile(t, wsDir, "ops/live")
	wsID := addWorkspace(t, base, wsDir, "archive-ws")

	code, body := doReq(t, "POST", jobURL(base, wsID, "ops/old", "archive"), nil, nil)
	if code != http.StatusOK || body["archived_at"] == "" || body["archived_at"] == nil || body["queue_dropped"] != float64(0) {
		t.Fatalf("archive: %d %v", code, body)
	}
	if !strings.Contains(readFile(t, jobFile), "archived_at:") {
		t.Fatalf("JOB.md has no archived_at:\n%s", readFile(t, jobFile))
	}

	code, got, _ := doJSON(t, "GET", jobURL(base, wsID, "ops/old", ""), nil)
	if code != http.StatusOK || got["archived_at"] != body["archived_at"] {
		t.Fatalf("get: %d %v", code, got)
	}

	jobsURL := base + "/v1/jobs?workspace=" + wsID
	names, counts := listNames(t, jobsURL, "jobs")
	if strings.Join(names, ",") != "ops/live" || counts["current"] != float64(1) || counts["archived"] != float64(1) {
		t.Fatalf("default list: %v %v", names, counts)
	}
	names, _ = listNames(t, jobsURL+"&archived=true", "jobs")
	if strings.Join(names, ",") != "ops/old" {
		t.Fatalf("archived=true: %v", names)
	}
	names, _ = listNames(t, jobsURL+"&archived=all", "jobs")
	if len(names) != 2 {
		t.Fatalf("archived=all: %v", names)
	}
	if code, body, _ := doJSON(t, "GET", jobsURL+"&archived=maybe", nil); code != http.StatusBadRequest {
		t.Fatalf("archived=maybe: %d %v", code, body)
	}

	code, body = doReq(t, "POST", jobURL(base, wsID, "ops/old", "unarchive"), nil, nil)
	if code != http.StatusOK {
		t.Fatalf("unarchive: %d %v", code, body)
	}
	if strings.Contains(readFile(t, jobFile), "archived_at") {
		t.Fatalf("JOB.md keeps archived_at:\n%s", readFile(t, jobFile))
	}
	names, counts = listNames(t, jobsURL, "jobs")
	if len(names) != 2 || counts["archived"] != float64(0) {
		t.Fatalf("after unarchive: %v %v", names, counts)
	}
}

func TestJobArchiveAgentScope(t *testing.T) {
	_, base, dir := startAPI(t)
	st := mustOpenStore(t, filepath.Join(dir, "trebi.db"))
	wsDir := t.TempDir()
	writeAgentFixture(t, wsDir)
	wsID := addWorkspace(t, base, wsDir, "archive-scope")
	live := "archive-token-0000000000000000000000"
	insertAgentCaller(t, st, wsID, "cmo", live, "running")

	code, body := doScoped(t, "POST", jobURL(base, wsID, "cmo/duty", "archive"), live, nil)
	if code != http.StatusOK {
		t.Fatalf("own job: %d %v", code, body)
	}
	code, body = doScoped(t, "POST", jobURL(base, wsID, "cmo/duty", "unarchive"), live, nil)
	if code != http.StatusOK {
		t.Fatalf("own unarchive: %d %v", code, body)
	}
	code, body = doScoped(t, "POST", jobURL(base, wsID, "ops/alpha", "archive"), live, nil)
	if code != http.StatusForbidden || errCode(body) != "forbidden" {
		t.Fatalf("other job: %d %v", code, body)
	}
	code, body = doScoped(t, "POST", agentURL(base, wsID, "cmo", "archive"), live, nil)
	if code != http.StatusForbidden || errCode(body) != "forbidden" {
		t.Fatalf("agent archive by token: %d %v", code, body)
	}
}

func TestRunArchivedJob409(t *testing.T) {
	_, base, dir := startAPI(t)
	st := mustOpenStore(t, filepath.Join(dir, "trebi.db"))
	wsID := fireWorkspace(t, base)
	code, first, _ := doJSON(t, "POST", base+"/v1/runs", map[string]any{"workspace": wsID, "job": "ops/j"})
	if code != http.StatusCreated {
		t.Fatalf("first run: %d %v", code, first)
	}
	runID, _ := first["id"].(string)
	if _, err := st.DB().Exec(`UPDATE runs SET status='failed', end_reason='error' WHERE id=?`, runID); err != nil {
		t.Fatal(err)
	}
	if code, body := doReq(t, "POST", jobURL(base, wsID, "ops/j", "archive"), nil, nil); code != http.StatusOK {
		t.Fatalf("archive: %d %v", code, body)
	}
	for name, call := range map[string]func() (int, map[string]any){
		"create": func() (int, map[string]any) {
			return doReq(t, "POST", base+"/v1/runs", nil, map[string]any{"workspace": wsID, "job": "ops/j"})
		},
		"job run": func() (int, map[string]any) {
			return doReq(t, "POST", jobURL(base, wsID, "ops/j", "run"), nil, map[string]any{})
		},
		"replay": func() (int, map[string]any) { return doReq(t, "POST", base+"/v1/runs/"+runID+"/replay", nil, nil) },
		"retry":  func() (int, map[string]any) { return doReq(t, "POST", base+"/v1/runs/"+runID+"/retry", nil, nil) },
	} {
		code, body := call()
		if code != http.StatusConflict || errCode(body) != "archived" {
			t.Fatalf("%s: %d %v, want 409 archived", name, code, body)
		}
	}
	code, body := doReq(t, "POST", jobURL(base, wsID, "ops/j", "run"), nil, map[string]any{"dry_run": true})
	if code != http.StatusOK || body["warning"] != "archived" {
		t.Fatalf("dry run: %d %v", code, body)
	}
}

func TestAgentArchiveRoute(t *testing.T) {
	_, base, _ := startAPI(t)
	wsDir := t.TempDir()
	writeAgentFixture(t, wsDir)
	wsID := addWorkspace(t, base, wsDir, "agent-archive")

	code, body := doReq(t, "POST", agentURL(base, wsID, "cmo", "archive"), nil, nil)
	if code != http.StatusOK || body["archived_at"] == nil || body["archived_at"] == "" || body["queue_dropped"] != float64(0) {
		t.Fatalf("archive: %d %v", code, body)
	}
	if !strings.Contains(readFile(t, filepath.Join(wsDir, "agents/cmo/AGENT.md")), "archived_at:") {
		t.Fatal("AGENT.md has no archived_at")
	}
	_, got, _ := doJSON(t, "GET", agentURL(base, wsID, "cmo", ""), nil)
	if got["archived_at"] != body["archived_at"] {
		t.Fatalf("get: %v", got)
	}
	code, body = doReq(t, "POST", agentURL(base, wsID, "ghost", "archive"), nil, nil)
	if code != http.StatusNotFound {
		t.Fatalf("missing agent: %d %v", code, body)
	}
	if code, body = doReq(t, "POST", agentURL(base, wsID, "cmo", "unarchive"), nil, nil); code != http.StatusOK {
		t.Fatalf("unarchive: %d %v", code, body)
	}
	if strings.Contains(readFile(t, filepath.Join(wsDir, "agents/cmo/AGENT.md")), "archived_at") {
		t.Fatal("AGENT.md keeps archived_at")
	}
}

func TestAgentArchivedRefusals(t *testing.T) {
	_, base, dir := startAPI(t)
	st := mustOpenStore(t, filepath.Join(dir, "trebi.db"))
	wsDir := t.TempDir()
	writeTeamFixture(t, wsDir)
	wsID := addWorkspace(t, base, wsDir, "agent-refusals")
	ceoTok, cfoTok := "ceo-token-00000000000000000000000", "cfo-token-00000000000000000000000"
	insertAgentCaller(t, st, wsID, "ceo", ceoTok, "running")
	insertAgentCaller(t, st, wsID, "cfo", cfoTok, "running")
	if code, body := doReq(t, "POST", agentURL(base, wsID, "cfo", "archive"), nil, nil); code != http.StatusOK {
		t.Fatalf("archive: %d %v", code, body)
	}
	cases := []struct {
		name, path, token string
		body              map[string]any
	}{
		{"ask", "cfo/ask", ceoTok, map[string]any{"text": "Budget?"}},
		{"person ask", "cfo/ask", "", map[string]any{"text": "Budget?"}},
		{"handoff", "cfo/handoff", ceoTok, map[string]any{"text": "Take this."}},
		{"escalate", "cfo/escalate", cfoTok, map[string]any{"to": "operator", "reason": "stuck"}},
		{"wake", "cfo/wake", "", map[string]any{}},
	}
	for _, c := range cases {
		code, body := doScoped(t, "POST", agentURL(base, wsID, c.path, ""), c.token, c.body)
		if code != http.StatusConflict || errCode(body) != "archived" {
			t.Fatalf("%s: %d %v, want 409 archived", c.name, code, body)
		}
	}
}

func jobURL(base, wsID, name, op string) string {
	u := base + "/v1/jobs/" + url.PathEscape(name)
	if op != "" {
		u += "/" + op
	}
	return u + "?workspace=" + wsID
}

func agentURL(base, wsID, name, op string) string {
	u := base + "/v1/workspaces/" + wsID + "/agents/" + name
	if op != "" {
		u += "/" + op
	}
	return u
}

func listNames(t *testing.T, u, key string) ([]string, map[string]any) {
	t.Helper()
	code, body, _ := doJSON(t, "GET", u, nil)
	if code != http.StatusOK {
		t.Fatalf("list %s: %d %v", u, code, body)
	}
	var names []string
	rows, _ := body[key].([]any)
	for _, r := range rows {
		row, _ := r.(map[string]any)
		names = append(names, row["name"].(string))
	}
	counts, _ := body["counts"].(map[string]any)
	return names, counts
}

func readFile(t *testing.T, path string) string {
	t.Helper()
	b, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	return string(b)
}
