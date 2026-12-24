package api_test

import (
	"bytes"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"github.com/trebi-ai/trebi/internal/api"
	"github.com/trebi-ai/trebi/internal/job"
	"github.com/trebi-ai/trebi/internal/request"
	"github.com/trebi-ai/trebi/internal/store"
	"github.com/trebi-ai/trebi/internal/tools"
)

// TestJobDeleteAmbiguousAcrossWorkspaces covers A4/B4: a duplicate job name
// without ?workspace= must 400, never delete the first match.
func TestJobDeleteAmbiguousAcrossWorkspaces(t *testing.T) {
	_, base, _ := startAPI(t)
	ws1 := t.TempDir()
	ws2 := t.TempDir()
	p1 := writeJobFile(t, ws1, "ops/dup")
	p2 := writeJobFile(t, ws2, "ops/dup")
	id1 := addWorkspace(t, base, ws1, "amb-a")
	_ = addWorkspace(t, base, ws2, "amb-b")

	code, body, _ := doJSON(t, "DELETE", base+"/v1/jobs/ops%2Fdup?confirm=1", nil)
	if code != 400 || errCode(body) != "ambiguous" {
		t.Fatalf("want 400 ambiguous, got %d %v", code, body)
	}
	if _, err := os.Stat(p1); err != nil {
		t.Fatalf("ws1 job removed on ambiguous delete: %v", err)
	}
	if _, err := os.Stat(p2); err != nil {
		t.Fatalf("ws2 job removed on ambiguous delete: %v", err)
	}

	code, body, _ = doJSON(t, "DELETE", base+"/v1/jobs/ops%2Fdup?workspace="+id1+"&confirm=1", nil)
	if code != 200 {
		t.Fatalf("scoped delete %d %v", code, body)
	}
	if _, err := os.Stat(p1); !os.IsNotExist(err) {
		t.Fatalf("ws1 job still present: %v", err)
	}
	if _, err := os.Stat(p2); err != nil {
		t.Fatalf("ws2 job removed by scoped delete: %v", err)
	}
}

// TestJobIfMatchPrecondition covers B2/D1 on job PUT.
func TestJobIfMatchPrecondition(t *testing.T) {
	_, base, _ := startAPI(t)
	wsDir := t.TempDir()
	writeAgentFile(t, wsDir, "ops")
	wsID := addWorkspace(t, base, wsDir, "ifm-ws")

	md := "---\nharness: fake\n---\n\nOriginal.\n"
	code, created, _ := doJSON(t, "POST", base+"/v1/jobs", map[string]any{
		"workspace": wsID, "name": "ops/editme", "markdown": md,
	})
	if code != 201 {
		t.Fatalf("create %d %v", code, created)
	}
	code, got, _ := doJSON(t, "GET", base+"/v1/jobs/ops%2Feditme?workspace="+wsID, nil)
	if code != 200 {
		t.Fatalf("get %d %v", code, got)
	}
	hash, _ := got["hash"].(string)
	if hash == "" {
		t.Fatalf("no hash: %v", got)
	}

	// Stale If-Match → 412 precondition_failed
	code, body := doReq(t, "PUT", base+"/v1/jobs/ops%2Feditme?workspace="+wsID,
		map[string]string{"If-Match": "deadbeef"},
		map[string]any{"markdown": "---\nharness: fake\n---\n\nStale write.\n"})
	if code != 412 || errCode(body) != "precondition_failed" {
		t.Fatalf("want 412 precondition_failed, got %d %v", code, body)
	}

	// Fresh If-Match → 200
	code, body = doReq(t, "PUT", base+"/v1/jobs/ops%2Feditme?workspace="+wsID,
		map[string]string{"If-Match": hash},
		map[string]any{"markdown": "---\nharness: fake\n---\n\nFresh write.\n"})
	if code != 200 {
		t.Fatalf("fresh put %d %v", code, body)
	}

	// Absent If-Match → proceed (D1)
	code, body = doReq(t, "PUT", base+"/v1/jobs/ops%2Feditme?workspace="+wsID, nil,
		map[string]any{"markdown": "---\nharness: fake\n---\n\nUnconditional.\n"})
	if code != 200 {
		t.Fatalf("absent put %d %v", code, body)
	}
}

// TestQueueCancelAndRequeue covers B6 status transitions over HTTP.
func TestQueueCancelAndRequeue(t *testing.T) {
	_, base, _ := startAPI(t)
	fire := map[string]any{
		"connector": "qtest", "workspace": fireWorkspace(t, base), "job": "ops/j",
		"match": "true", "event": map[string]any{"x": 1},
	}
	code, res, _ := doJSON(t, "POST", base+"/v1/rules/fire", fire)
	if code != 200 || res["outcome"] != "queued" {
		t.Fatalf("fire %d %v", code, res)
	}
	qid, _ := res["queue_id"].(string)
	if qid == "" {
		t.Fatalf("no queue_id: %v", res)
	}

	code, body, _ := doJSON(t, "POST", base+"/v1/queue/"+qid+"/cancel", nil)
	if code != 200 || body["status"] != "done" || body["result"] != "skipped" {
		t.Fatalf("cancel want done/skipped got %d %v", code, body)
	}

	// Requeue of a done row → 409 conflict
	code, body, _ = doJSON(t, "POST", base+"/v1/queue/"+qid+"/requeue", nil)
	if code != 409 || errCode(body) != "conflict" {
		t.Fatalf("requeue done want 409 conflict got %d %v", code, body)
	}

	// Unknown id → 404
	code, body, _ = doJSON(t, "POST", base+"/v1/queue/nope/cancel", nil)
	if code != 404 || errCode(body) != "not_found" {
		t.Fatalf("cancel missing want 404 got %d %v", code, body)
	}
}

// doReq is doJSON plus custom request headers (If-Match).
func doReq(t *testing.T, method, url string, headers map[string]string, body any) (int, map[string]any) {
	t.Helper()
	var rd io.Reader
	if body != nil {
		b, _ := json.Marshal(body)
		rd = bytes.NewReader(b)
	}
	req, _ := http.NewRequest(method, url, rd)
	if body != nil {
		req.Header.Set("Content-Type", "application/json")
	}
	for k, v := range headers {
		req.Header.Set(k, v)
	}
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	defer resp.Body.Close()
	raw, _ := io.ReadAll(resp.Body)
	var m map[string]any
	_ = json.Unmarshal(raw, &m)
	return resp.StatusCode, m
}

// errCode extracts error.code from an API error body.
func errCode(m map[string]any) string {
	e, _ := m["error"].(map[string]any)
	return fmt.Sprint(e["code"])
}

// A full replace and a patch both change frontmatter, so job_index must
// follow. Without a rebuild, `job list` keeps reporting the old harness.
func TestJobWriteRefreshesIndex(t *testing.T) {
	_, base, _ := startAPI(t)
	wsDir := t.TempDir()
	writeAgentFile(t, wsDir, "ops")
	wsID := addWorkspace(t, base, wsDir, "idx-ws")
	code, created, _ := doJSON(t, "POST", base+"/v1/jobs", map[string]any{
		"workspace": wsID, "name": "ops/sweep", "markdown": "---\nharness: claude\n---\n\nDo work.\n",
	})
	if code != 201 {
		t.Fatalf("create %d %v", code, created)
	}
	code, body, _ := doJSON(t, "PUT", base+"/v1/jobs/ops%2Fsweep?workspace="+wsID, map[string]any{
		"markdown": "---\nharness: codex\n---\n\nDo work.\n",
	})
	if code != 200 {
		t.Fatalf("put %d %v", code, body)
	}
	if got := jobHarness(t, base, wsID, "ops/sweep"); got != "codex" {
		t.Fatalf("after put harness = %q, want codex", got)
	}
	code, body, _ = doJSON(t, "PATCH", base+"/v1/jobs/ops%2Fsweep?workspace="+wsID, map[string]any{
		"harness": "claude",
	})
	if code != 200 {
		t.Fatalf("patch %d %v", code, body)
	}
	if got := jobHarness(t, base, wsID, "ops/sweep"); got != "claude" {
		t.Fatalf("after patch harness = %q, want claude", got)
	}
}

// writeJobFile writes a job under an agent: ops/<name> when the name
// has no agent, plus the AGENT.md of the agent when it is missing.
func writeJobFile(t *testing.T, wsDir, jobName string) string {
	t.Helper()
	if job.OwnerOf(jobName) == "" {
		jobName = "ops/" + jobName
	}
	writeAgentFile(t, wsDir, job.OwnerOf(jobName))
	return writeLooseJobFile(t, wsDir, job.Dir(jobName))
}

func addWorkspace(t *testing.T, base, path, name string) string {
	t.Helper()
	code, ws, _ := doJSON(t, "POST", base+"/v1/workspaces", map[string]any{"path": path, "name": name, "people": adminPeople("ops@example.com")})
	if code != 201 {
		t.Fatalf("workspace add %d %v", code, ws)
	}
	id, _ := ws["id"].(string)
	if id == "" {
		t.Fatalf("no workspace id: %v", ws)
	}
	return id
}

func jobHarness(t *testing.T, base, wsID, name string) string {
	t.Helper()
	code, body, _ := doJSON(t, "GET", base+"/v1/jobs?workspace="+wsID, nil)
	if code != 200 {
		t.Fatalf("list %d %v", code, body)
	}
	jobs, _ := body["jobs"].([]any)
	for _, j := range jobs {
		row, _ := j.(map[string]any)
		if row["name"] == name {
			h, _ := row["harness"].(string)
			return h
		}
	}
	t.Fatalf("job %s not listed: %v", name, body)
	return ""
}

// fireWorkspace adds a workspace with the job "j" for rules/fire.
func fireWorkspace(t *testing.T, base string) string {
	t.Helper()
	wsDir := t.TempDir()
	writeJobFile(t, wsDir, "ops/j")
	return addWorkspace(t, base, wsDir, "ws")
}

// TestJobRenameRoute: the flat route takes a loose name, the subtree takes an
// owned name, and each refusal has its own status.
func TestJobRenameRoute(t *testing.T) {
	_, base, _ := startAPI(t)
	wsDir := t.TempDir()
	writeJobFile(t, wsDir, "ops/report")
	writeJobFile(t, wsDir, "ops/other")
	writeJobFile(t, wsDir, "keeper/build")
	if err := os.WriteFile(filepath.Join(wsDir, "agents", "keeper", "AGENT.md"), []byte("---\ndescription: Keeper.\n---\n\nKeep.\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	wsID := addWorkspace(t, base, wsDir, "rename-jobs")

	code, body, _ := doJSON(t, "POST", base+"/v1/jobs/ops%2Freport/rename?workspace="+wsID, map[string]any{"to": "weekly"})
	if code != http.StatusOK || body["from"] != "ops/report" || body["to"] != "ops/weekly" || body["id"] == "" {
		t.Fatalf("loose rename: %d %v", code, body)
	}
	code, body, _ = doJSON(t, "POST", base+"/v1/jobs/keeper/build/rename?workspace="+wsID, map[string]any{"to": "ship"})
	if code != http.StatusOK || body["to"] != "keeper/ship" {
		t.Fatalf("owned rename: %d %v", code, body)
	}
	if _, err := os.Stat(filepath.Join(wsDir, "agents", "keeper", "ship", "JOB.md")); err != nil {
		t.Fatalf("owned folder: %v", err)
	}
	cases := []struct {
		path, to string
		want     int
	}{
		{"ops/weekly", "Bad Name", http.StatusBadRequest},
		{"ops/weekly", "other", http.StatusConflict},
		{"missing", "x", http.StatusNotFound},
	}
	for _, c := range cases {
		code, body, _ := doJSON(t, "POST", base+"/v1/jobs/"+c.path+"/rename?workspace="+wsID, map[string]any{"to": c.to})
		if code != c.want {
			t.Fatalf("%s -> %s: %d %v, want %d", c.path, c.to, code, body, c.want)
		}
	}
}

// TestJobMoveRoute covers a move to another agent, a folder-only move, the
// folder rename, and the error map.
func TestJobMoveRoute(t *testing.T) {
	_, base, _ := startAPI(t)
	wsDir := t.TempDir()
	writeJobFile(t, wsDir, "cmo/renewals")
	writeJobFile(t, wsDir, "cmo/digest")
	for _, a := range []string{"cmo", "cs"} {
		if err := os.MkdirAll(filepath.Join(wsDir, "agents", a), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(filepath.Join(wsDir, "agents", a, "AGENT.md"), []byte("---\ndescription: Agent.\n---\n\nWork.\n"), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	wsID := addWorkspace(t, base, wsDir, "move-jobs")
	move := func(name string, body map[string]any) (int, map[string]any) {
		t.Helper()
		code, out, _ := doJSON(t, "POST", base+"/v1/jobs/"+name+"/move?workspace="+wsID, body)
		return code, out
	}

	code, body := move("cmo/renewals", map[string]any{"agent": "cs", "folder": "Health", "dry_run": true})
	if code != http.StatusOK || body["moved"] != false || body["to"] != "cs/renewals" || body["changes"] == nil {
		t.Fatalf("dry run: %d %v", code, body)
	}
	code, body = move("cmo/renewals", map[string]any{"agent": "cs", "folder": "Health"})
	if code != http.StatusOK || body["moved"] != true || body["folder"] != "Health" {
		t.Fatalf("move: %d %v", code, body)
	}
	if _, err := os.Stat(filepath.Join(wsDir, "agents", "cs", "renewals", "JOB.md")); err != nil {
		t.Fatalf("moved folder: %v", err)
	}
	code, body = move("cmo/digest", map[string]any{"folder": "Content"})
	if code != http.StatusOK || body["to"] != "cmo/digest" {
		t.Fatalf("folder only: %d %v", code, body)
	}
	code, body, _ = doJSON(t, "GET", base+"/v1/jobs?workspace="+wsID, nil)
	jobs, _ := body["jobs"].([]any)
	folders := map[string]any{}
	for _, j := range jobs {
		row, _ := j.(map[string]any)
		folders[row["name"].(string)] = row["folder"]
	}
	if code != http.StatusOK || folders["cmo/digest"] != "Content" || folders["cs/renewals"] != "Health" {
		t.Fatalf("list: %d %v", code, folders)
	}

	code, body, _ = doJSON(t, "POST", base+"/v1/workspaces/"+wsID+"/agents/cmo/folders/rename", map[string]any{"from": "Content", "to": "Posts"})
	if code != http.StatusOK || body["jobs"] != float64(1) {
		t.Fatalf("folder rename: %d %v", code, body)
	}
	cases := []struct {
		name string
		body map[string]any
		want int
	}{
		{"cmo/digest", map[string]any{"agent": "nope"}, http.StatusNotFound},
		{"cmo/digest", map[string]any{"folder": "a/b"}, http.StatusBadRequest},
		{"cmo/digest", map[string]any{"agent": "", "folder": "X"}, http.StatusBadRequest},
		{"cmo/digest", map[string]any{"agent": ""}, http.StatusBadRequest},
		{"missing", map[string]any{"agent": "cs"}, http.StatusNotFound},
	}
	for _, c := range cases {
		if code, body := move(c.name, c.body); code != c.want {
			t.Fatalf("%s %v: %d %v, want %d", c.name, c.body, code, body, c.want)
		}
	}
	if code, body := move("cmo/digest", map[string]any{"agent": ""}); !strings.Contains(errMsg(body), "Choose the agent that gets the job") {
		t.Fatalf("move to no agent: %d %v", code, body)
	}
	if code, body, _ := doJSON(t, "POST", base+"/v1/workspaces/"+wsID+"/agents/cmo/folders/rename", map[string]any{"from": "Missing", "to": "X"}); code != http.StatusNotFound {
		t.Fatalf("missing folder: %d %v", code, body)
	}
}

// TestJobGetFolderEnv: job and agent get give the working dir .env key names
// and never a value; env_file: false turns the load off.
func TestJobGetFolderEnv(t *testing.T) {
	_, base, _ := startAPI(t)
	wsDir := t.TempDir()
	writeAgentFixture(t, wsDir)
	const secret = "very-secret-value"
	for _, dir := range []string{wsDir, filepath.Join(wsDir, "agents", "ops", "alpha")} {
		if err := os.WriteFile(filepath.Join(dir, ".env"), []byte("TOKEN="+secret+"\nPEM=\""+secret+"\nline 2\"\nbad\n"), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	wsID := addWorkspace(t, base, wsDir, "folder-env")
	folderEnv := func(path string) map[string]any {
		t.Helper()
		code, body, _ := doJSON(t, "GET", base+path, nil)
		if code != 200 {
			t.Fatalf("get %s: %d %v", path, code, body)
		}
		if raw, _ := json.Marshal(body); strings.Contains(string(raw), secret) {
			t.Fatalf("%s leaks a value: %s", path, raw)
		}
		fe, _ := body["folder_env"].(map[string]any)
		return fe
	}

	fe := folderEnv(request.BuildJobGetPath("ops/alpha", wsID))
	if fe["found"] != true || fe["enabled"] != true || fmt.Sprint(fe["keys"]) != "[TOKEN PEM]" || fe["path"] != filepath.Join(wsDir, "agents", "ops", "alpha", ".env") {
		t.Fatalf("alpha folder_env = %v", fe)
	}
	if sk, _ := fe["skipped"].([]any); len(sk) != 1 {
		t.Fatalf("skipped = %v", fe["skipped"])
	}
	if fe := folderEnv(request.BuildJobGetPath("cmo/duty", wsID)); fe["found"] != false {
		t.Fatalf("duty folder_env = %v", fe)
	}
	if fe := folderEnv(request.BuildAgentGetPath(wsID, "cmo")); fe["found"] != true || fmt.Sprint(fe["keys"]) != "[TOKEN PEM]" {
		t.Fatalf("agent folder_env = %v", fe)
	}

	req := request.BuildJobPatch("ops/alpha", wsID, map[string]any{"env_file": false}, "")
	if code, body, _ := doJSON(t, req.Method, base+req.Path, req.Body); code != 200 {
		t.Fatalf("patch: %d %v", code, body)
	}
	if fe := folderEnv(request.BuildJobGetPath("ops/alpha", wsID)); fe["found"] != true || fe["enabled"] != false {
		t.Fatalf("alpha folder_env after off = %v", fe)
	}
}

// TestJobCreateNeedsAgent: a new job lands under an agent. A name with the
// agents/<name>/ prefix sets the agent.
func TestJobCreateNeedsAgent(t *testing.T) {
	_, base, _ := startAPI(t)
	wsDir := t.TempDir()
	writeAgentFile(t, wsDir, "cmo")
	writeAgentFile(t, wsDir, "cs")
	wsID := addWorkspace(t, base, wsDir, "create-agent")
	create := func(body map[string]any) (int, map[string]any) {
		t.Helper()
		body["workspace"], body["prompt"] = wsID, "Go."
		code, out, _ := doJSON(t, "POST", base+"/v1/jobs", body)
		return code, out
	}

	code, body := create(map[string]any{"name": "solo"})
	if code != http.StatusBadRequest || errCode(body) != "validation" || !strings.Contains(errMsg(body), job.ErrNoOwner.Error()) {
		t.Fatalf("no agent: %d %v", code, body)
	}
	code, body = create(map[string]any{"name": "cmo/full"})
	if code != http.StatusCreated || body["name"] != "cmo/full" {
		t.Fatalf("full name: %d %v", code, body)
	}
	if _, err := os.Stat(filepath.Join(wsDir, "agents", "cmo", "full", "JOB.md")); err != nil {
		t.Fatalf("full name file: %v", err)
	}
	code, body = create(map[string]any{"name": "cmo/mixed", "agent": "cs"})
	if code != http.StatusBadRequest || errCode(body) != "validation" {
		t.Fatalf("agent does not match the name: %d %v", code, body)
	}
	code, body = create(map[string]any{"name": "lost", "agent": "nope"})
	if code != http.StatusNotFound || errCode(body) != "not_found" {
		t.Fatalf("unknown agent: %d %v", code, body)
	}
	code, body = create(map[string]any{"name": "short", "agent": "cs"})
	if code != http.StatusCreated || body["name"] != "cs/short" {
		t.Fatalf("short name with agent: %d %v", code, body)
	}
}

// writeAgentFile writes agents/<name>/AGENT.md when it is missing.
func writeAgentFile(t *testing.T, wsDir, name string) {
	t.Helper()
	path := filepath.Join(wsDir, "agents", name, "AGENT.md")
	if _, err := os.Stat(path); os.IsNotExist(err) {
		writeTestFile(t, path, "---\ndescription: Test agent.\nharness: fake\n---\n\nRun.\n")
	}
}

// writeLooseJobFile writes a job at the name as is, also outside an agent.
func writeLooseJobFile(t *testing.T, wsDir, jobName string) string {
	t.Helper()
	dir := filepath.Join(wsDir, jobName)
	if err := os.MkdirAll(dir, 0o755); err != nil {
		t.Fatal(err)
	}
	path := filepath.Join(dir, "JOB.md")
	if err := os.WriteFile(path, []byte("---\nharness: fake\n---\n\nDo work.\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	return path
}

// TestJobHandoffKeyGuard: a run token cannot change team.handoff. A person
// can, and a run token can still change other keys.
func TestJobHandoffKeyGuard(t *testing.T) {
	_, base, dir := startAPI(t)
	wsDir := t.TempDir()
	writeAgentFile(t, wsDir, "ops")
	writeJobFile(t, wsDir, "ops/digest")
	wsID := addWorkspace(t, base, wsDir, "handoff-guard")
	st := mustOpenStore(t, filepath.Join(dir, "trebi.db"))
	agentTok, jobTok := "ops-token-00000000000000000000000", "job-token-00000000000000000000000"
	insertAgentCaller(t, st, wsID, "ops", agentTok, "running")
	insertRunCaller(t, st, wsID, "ops/digest", "job", jobTok)
	jobURL := base + "/v1/jobs/ops%2Fdigest?workspace=" + wsID
	md := func(team string) map[string]any {
		return map[string]any{"markdown": "---\nharness: fake\n" + team + "---\n\nDo it.\n"}
	}
	for name, tok := range map[string]string{"agent": agentTok, "job": jobTok} {
		for _, patch := range []map[string]any{{"team.handoff": true}, {"team": map[string]any{"handoff": true}}} {
			if code, body := doScoped(t, "PATCH", jobURL, tok, patch); code != http.StatusForbidden || errCode(body) != "forbidden" {
				t.Fatalf("%s patch %v: %d %v", name, patch, code, body)
			}
		}
		if code, body := doScoped(t, "PUT", jobURL, tok, md("team:\n  handoff: true\n")); code != http.StatusForbidden {
			t.Fatalf("%s put: %d %v", name, code, body)
		}
	}
	// The key is still unset after the refusals.
	if g := jobHandoffWire(t, base, wsID); g["setting"] != nil {
		t.Fatalf("setting %v", g)
	}
	// A null patch and a PUT without the key change nothing, so they pass.
	if code, body := doScoped(t, "PATCH", jobURL, agentTok, map[string]any{"team.handoff": nil}); code != http.StatusOK {
		t.Fatalf("null patch: %d %v", code, body)
	}
	if code, body := doScoped(t, "PUT", jobURL, agentTok, md("")); code != http.StatusOK {
		t.Fatalf("put without key: %d %v", code, body)
	}
	if code, body := doScoped(t, "PATCH", jobURL, agentTok, map[string]any{"model": "opus"}); code != http.StatusOK {
		t.Fatalf("other key: %d %v", code, body)
	}
	// A person sets it.
	if code, body := doScoped(t, "PATCH", jobURL, "", map[string]any{"team.handoff": true}); code != http.StatusOK {
		t.Fatalf("person patch: %d %v", code, body)
	}
	if g := jobHandoffWire(t, base, wsID); g["setting"] != true {
		t.Fatalf("setting %v", g)
	}
	// A run token cannot clear it. A PUT that keeps it passes.
	if code, body := doScoped(t, "PATCH", jobURL, jobTok, map[string]any{"team.handoff": nil}); code != http.StatusForbidden {
		t.Fatalf("clear: %d %v", code, body)
	}
	if code, body := doScoped(t, "PUT", jobURL, jobTok, md("")); code != http.StatusForbidden {
		t.Fatalf("put drops key: %d %v", code, body)
	}
	if code, body := doScoped(t, "PUT", jobURL, jobTok, md("team:\n  handoff: true\n")); code != http.StatusOK {
		t.Fatalf("put keeps key: %d %v", code, body)
	}
	// A new job with the key through a run token is refused.
	create := map[string]any{"workspace": wsID, "name": "ops/fresh", "markdown": "---\nharness: fake\nteam:\n  handoff: true\n---\n\nDo it.\n"}
	if code, body := doScoped(t, "POST", base+"/v1/jobs", agentTok, create); code != http.StatusForbidden {
		t.Fatalf("create: %d %v", code, body)
	}
	if code, body := doScoped(t, "POST", base+"/v1/jobs", "", create); code != http.StatusCreated {
		t.Fatalf("person create: %d %v", code, body)
	}
}

func jobHandoffWire(t *testing.T, base, wsID string) map[string]any {
	t.Helper()
	code, body, _ := doJSON(t, "GET", base+"/v1/jobs/ops%2Fdigest?workspace="+wsID, nil)
	g, _ := body["handoff"].(map[string]any)
	if code != http.StatusOK || g == nil {
		t.Fatalf("get: %d %v", code, body)
	}
	return g
}

// TestJobPatchRefusedKeepsFile: a patch with one bad field gives 400 and
// saves none of its fields.
func TestJobPatchRefusedKeepsFile(t *testing.T) {
	_, base, _ := startAPI(t)
	wsDir := t.TempDir()
	writeAgentFixture(t, wsDir)
	wsID := addWorkspace(t, base, wsDir, "atomic")
	duty := base + "/v1/jobs/cmo%2Fduty?workspace=" + wsID
	path := filepath.Join(wsDir, "agents", "cmo", "duty", "JOB.md")
	before, _ := os.ReadFile(path)
	code, body, _ := doJSON(t, "PATCH", duty, map[string]any{"description": "new", "contacts": "[admins]"})
	if code != 400 || errCode(body) != "validation" {
		t.Fatalf("patch %d %v", code, body)
	}
	if after, _ := os.ReadFile(path); string(after) != string(before) {
		t.Fatalf("file changed:\n%s", after)
	}
	if code, body, _ := doJSON(t, "GET", duty, nil); code != 200 || body["description"] == "new" {
		t.Fatalf("get %d %v", code, body["description"])
	}
}

// TestJobUsageRoute: the usage of an owned job reads through the subtree
// path and through the escaped flat path. A bad count and an unknown job
// have their own status.
func TestJobUsageRoute(t *testing.T) {
	_, base, _ := startAPI(t)
	wsDir := t.TempDir()
	writeJobFile(t, wsDir, "keeper/build")
	wsID := addWorkspace(t, base, wsDir, "job-usage")
	// One run gives the view a run to count.
	code, body, _ := doJSON(t, "POST", base+"/v1/jobs/keeper/build/run?workspace="+wsID, map[string]any{"harness": "fake"})
	if code != http.StatusCreated {
		t.Fatalf("run: %d %v", code, body)
	}
	code, job, _ := doJSON(t, "GET", base+"/v1/jobs/keeper/build?workspace="+wsID, nil)
	if code != http.StatusOK {
		t.Fatalf("job: %d %v", code, job)
	}
	for _, path := range []string{"/v1/jobs/keeper/build/usage", "/v1/jobs/keeper%2Fbuild/usage"} {
		code, body, _ := doJSON(t, "GET", base+path+"?workspace="+wsID, nil)
		if code != http.StatusOK {
			t.Fatalf("GET %s: %d %v", path, code, body)
		}
		if body["job_id"] != job["id"] || body["runs"] != float64(1) {
			t.Fatalf("GET %s: job_id %v and runs %v; want job %v and 1 run", path, body["job_id"], body["runs"], job["id"])
		}
		if since, _ := body["since"].(string); since == "" {
			t.Fatalf("GET %s: since is absent: %v", path, body)
		}
		for _, key := range []string{"skills", "connectors", "tools", "hints"} {
			if _, ok := body[key].([]any); !ok {
				t.Fatalf("GET %s: %s = %v, want a list", path, key, body[key])
			}
		}
		if _, ok := body["basic_tools"].(float64); !ok {
			t.Fatalf("GET %s: basic_tools = %v, want a number", path, body["basic_tools"])
		}
	}
	for _, query := range []string{"runs=1", "runs=200"} {
		if code, body, _ := doJSON(t, "GET", base+"/v1/jobs/keeper/build/usage?workspace="+wsID+"&"+query, nil); code != http.StatusOK {
			t.Fatalf("%s: %d %v, want 200", query, code, body)
		}
	}
	for _, query := range []string{"runs=0", "runs=-1", "runs=abc", "runs=201"} {
		code, body, _ := doJSON(t, "GET", base+"/v1/jobs/keeper/build/usage?workspace="+wsID+"&"+query, nil)
		if code != http.StatusBadRequest || errCode(body) != "validation" {
			t.Fatalf("%s: %d %v, want 400 validation", query, code, body)
		}
	}
	for _, path := range []string{"/v1/jobs/ghost/build/usage", "/v1/jobs/nothing/usage"} {
		code, body, _ := doJSON(t, "GET", base+path+"?workspace="+wsID, nil)
		if code != http.StatusNotFound || errCode(body) != "not_found" {
			t.Fatalf("GET %s: %d %v, want 404 not_found", path, code, body)
		}
	}
}

// startJobViews has the agent ops for Emma and Fritz and the agent finance for
// no member, in a workspace of the admin Fritz and in one of the admin Greta.
func TestMemberListsJobs(t *testing.T) {
	r, side := startJobViews(t)
	for _, q := range []string{"", "?workspace=" + r.ws} {
		if got, want := r.jobsOf(t, phoneOf("Emma"), q), []string{"home:ops/daily", "home:ops/off"}; !slices.Equal(got, want) {
			t.Errorf("Emma%s: %v, want %v", q, got, want)
		}
	}
	if got := r.jobsOf(t, phoneOf("Emma"), "?workspace="+side); len(got) != 0 {
		t.Errorf("Emma reads another workspace: %v", got)
	}
	_, page := r.call(t, phoneOf("Emma"), http.MethodGet, "/v1/jobs", nil)
	for _, v := range page["jobs"].([]any) {
		for _, key := range []string{"hash", "tokens_30d", "recent_runs", "description", "harness", "parse_error"} {
			if _, ok := v.(map[string]any)[key]; ok {
				t.Errorf("a member reads %s", key)
			}
		}
	}
}

func TestJobsListOfWorkspaceAdmin(t *testing.T) {
	r, _ := startJobViews(t)
	want := []string{"home:finance/books full", "home:ops/daily full", "home:ops/off full", "side:ops/daily", "side:ops/off"}
	if got := r.jobsOf(t, phoneOf("Fritz"), ""); !slices.Equal(got, want) {
		t.Errorf("Fritz: %v, want %v", got, want)
	}
}

func startJobViews(t *testing.T) (*viewRig, string) {
	t.Helper()
	r := &viewRig{}
	r.Server, r.base = startTestServerSeeded(t, api.Options{}, func(st *store.Store) { r.st = st })
	add := func(name string, people ...map[string]any) string {
		dir := t.TempDir()
		for agent, contacts := range map[string]string{"ops": "contacts: [emma@y.io, ops@example.com]\n", "finance": ""} {
			writeTestFile(t, filepath.Join(dir, "agents", agent, "AGENT.md"), "---\ndescription: An agent.\nharness: fake\n"+contacts+"---\n\nRun.\n")
		}
		writeTestFile(t, filepath.Join(dir, "agents", "ops", "daily", "JOB.md"),
			"---\ntriggers:\n  - cron: \"0 9 * * *\"\n    timezone: Europe/Berlin\n---\n\nDo it.\n")
		writeTestFile(t, filepath.Join(dir, "agents", "ops", "off", "JOB.md"),
			"---\ndisabled: true\ntriggers:\n  - cron: \"0 9 * * *\"\n---\n\nDo it.\n")
		writeTestFile(t, filepath.Join(dir, "agents", "finance", "books", "JOB.md"), "---\n---\n\nDo it.\n")
		code, ws := r.as(t, nil, http.MethodPost, "/v1/workspaces", map[string]any{"path": dir, "name": name, "people": people})
		if code != http.StatusCreated {
			t.Fatalf("workspace %d %v", code, ws)
		}
		id, _ := ws["id"].(string)
		return id
	}
	fritz := map[string]any{"name": "Fritz", "ids": []string{"ops@example.com"}, "role": "admin"}
	r.ws = add("home", fritz, map[string]any{"name": "Emma", "ids": []string{"emma@y.io"}})
	side := add("side", map[string]any{"name": "Greta", "ids": []string{"greta@y.io"}, "role": "admin"},
		map[string]any{"name": "Fritz", "ids": []string{"ops@example.com"}})
	return r, side
}

// jobsOf lists the jobs of the actor as <workspace>:<name>, with "full" for an
// item that has the path.
func (r *viewRig) jobsOf(t *testing.T, actor *tools.Actor, query string) []string {
	t.Helper()
	code, page := r.call(t, actor, http.MethodGet, "/v1/jobs"+query, nil)
	if code != http.StatusOK {
		t.Fatalf("jobs %d %v", code, page)
	}
	out := []string{}
	rows, _ := page["jobs"].([]any)
	for _, v := range rows {
		row, _ := v.(map[string]any)
		ws := "side"
		if row["workspace_id"] == r.ws {
			ws = "home"
		}
		s := ws + ":" + row["name"].(string)
		if _, ok := row["path"]; ok {
			s += " full"
		}
		out = append(out, s)
	}
	slices.Sort(out)
	return out
}

// TestJobCreateWithOutputs: POST /v1/jobs writes the outputs block from the
// structured field, and the text check renders the same block.
func TestJobCreateWithOutputs(t *testing.T) {
	_, base, _ := startAPI(t)
	wsDir := t.TempDir()
	writeAgentFile(t, wsDir, "ops")
	wsID := addWorkspace(t, base, wsDir, "create-outputs-ws")
	body := map[string]any{
		"workspace": wsID, "name": "ops/triage", "agent": "ops", "harness": "fake", "prompt": "Triage.",
		"outputs": []any{map[string]any{"name": "severity", "type": "string", "required": true, "enum": []any{"none", "low", "high"}}},
	}
	code, created, _ := doJSON(t, "POST", base+"/v1/jobs", body)
	if code != http.StatusCreated {
		t.Fatalf("create %d %v", code, created)
	}
	data, err := os.ReadFile(created["path"].(string))
	if err != nil {
		t.Fatal(err)
	}
	if md := string(data); !strings.Contains(md, "\noutputs:\n    severity: {type: string, required: true, enum: [none, low, high]}\n---") ||
		!strings.HasSuffix(md, "---\n\nTriage.\n") {
		t.Fatalf("file:\n%s", md)
	}
	code, v, _ := doJSON(t, "POST", base+"/v1/jobs/validate", map[string]any{
		"prompt": "Triage.", "harness": "fake", "agent": "ops", "outputs": body["outputs"],
	})
	if code != http.StatusOK || v["ok"] != true || !strings.Contains(v["markdown"].(string), "severity: {type: string, required: true, enum: [none, low, high]}") {
		t.Fatalf("validate %d %v", code, v)
	}
}

// TestJobIssuesStepJob: after a change of the called job, the validate route
// of the caller shows the issue of the step that read the dropped output.
func TestJobIssuesStepJob(t *testing.T) {
	_, base, dir := startAPI(t)
	// The validate route reads the harness of the job: the test home has none on.
	if err := os.WriteFile(filepath.Join(dir, "config.yaml"), []byte("tools:\n  claude: {enabled: true}\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	wsID := callerWorkspace(t, base)
	validate := func() map[string]any {
		code, body, _ := doJSON(t, "POST", base+"/v1/jobs/ops%2Fflow/validate?workspace="+wsID, nil)
		if code != http.StatusOK {
			t.Fatalf("validate %d %v", code, body)
		}
		return body
	}
	if body := validate(); body["ok"] != true || len(body["issues"].([]any)) != 0 {
		t.Fatalf("before the change: %v", body)
	}
	if code, body, _ := doJSON(t, "PATCH", base+"/v1/jobs/ops%2Fpick?workspace="+wsID, map[string]any{"outputs": nil}); code != http.StatusOK {
		t.Fatalf("patch %d %v", code, body)
	}
	body := validate()
	issues, _ := body["issues"].([]any)
	first, _ := issues[0].(map[string]any)
	if body["ok"] != false || len(issues) != 1 || first["code"] != job.CodeStepOutputUnknown ||
		first["message"] != "ops/pick gives no output title." || !strings.Contains(body["error"].(string), "ops/pick gives no output title.") {
		t.Fatalf("after the change: %v", body)
	}
}

// TestJobWritesCallerReport: the reply of a rename, of an archive and of a
// delete names the Job steps that call the job. A renamed job is gone under
// its old name, so each caller then lacks its job. An archived job still
// resolves, so its callers keep their fit.
func TestJobWritesCallerReport(t *testing.T) {
	cases := []struct {
		name, path string
		body       map[string]any
		query      string
		check      func(code int, body map[string]any)
	}{
		{"rename", "/v1/jobs/ops%2Fpick/rename", map[string]any{"to": "choice"}, "", func(code int, body map[string]any) {
			if code != http.StatusOK || body["to"] != "ops/choice" {
				t.Fatalf("rename %d %v", code, body)
			}
			for _, c := range callerRows(body["callers"]) {
				if c["ok"] != false || c["issues"] == nil {
					t.Fatalf("a caller after the rename: %v", c)
				}
			}
		}},
		{"archive", "/v1/jobs/ops%2Fpick/archive", nil, "", func(code int, body map[string]any) {
			if code != http.StatusOK || body["archived_at"] == "" {
				t.Fatalf("archive %d %v", code, body)
			}
			for _, c := range callerRows(body["callers"]) {
				if c["ok"] != true || c["issues"] != nil {
					t.Fatalf("a caller of an archived job: %v", c)
				}
			}
		}},
		{"delete", "/v1/jobs/ops%2Fpick", nil, "&confirm=1", func(code int, body map[string]any) {
			if code != http.StatusOK || body["deleted"] != "ops/pick" {
				t.Fatalf("delete %d %v", code, body)
			}
			for _, c := range callerRows(body["callers"]) {
				if c["ok"] != false {
					t.Fatalf("a caller after the delete: %v", c)
				}
			}
		}},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			_, base, _ := startAPI(t)
			wsID := callerWorkspace(t, base)
			method, path := http.MethodPost, tc.path
			if tc.name == "delete" {
				method = http.MethodDelete
			}
			code, body, _ := doJSON(t, method, base+path+"?workspace="+wsID+tc.query, tc.body)
			if callers := callerRows(body["callers"]); len(callers) != 2 || callers[0]["job"] != "b/other" || callers[1]["job"] != "ops/flow" {
				t.Fatalf("%s: %d callers = %v", tc.name, code, body["callers"])
			}
			tc.check(code, body)
		})
	}
}

// callerWorkspace is a workspace where two jobs call ops/pick. ops/flow
// reads the output title of its call, and b/other only makes the call.
func callerWorkspace(t *testing.T, base string) string {
	t.Helper()
	wsDir := t.TempDir()
	writeFiles(t, map[string]string{
		filepath.Join(wsDir, "agents", "ops", "AGENT.md"):       "---\ndescription: Ops.\nharness: fake\n---\n\nRun.\n",
		filepath.Join(wsDir, "agents", "b", "AGENT.md"):         "---\ndescription: B.\nharness: fake\n---\n\nRun.\n",
		filepath.Join(wsDir, "agents", "ops", "pick", "JOB.md"): "---\ninputs:\n  count: {type: integer}\noutputs: {title: {type: string}}\n---\n\nPick {{count}} errors.\n",
		filepath.Join(wsDir, "agents", "ops", "flow", "JOB.md"): "---\nruntime: steps\nsteps:\n  - {id: pick, job: pick, inputs: {count: 3}}\n  - {id: tell, run: 'echo {{ steps.pick.title }}'}\n---\n",
		filepath.Join(wsDir, "agents", "b", "other", "JOB.md"):  "---\nruntime: steps\nsteps:\n  - {id: pick, job: ops/pick, inputs: {count: 3}}\n---\n",
	})
	return addWorkspace(t, base, wsDir, "callers-ws")
}

// callerRows gives the callers of a reply as maps.
func callerRows(v any) []map[string]any {
	rows, _ := v.([]any)
	out := make([]map[string]any, 0, len(rows))
	for _, row := range rows {
		out = append(out, row.(map[string]any))
	}
	return out
}
