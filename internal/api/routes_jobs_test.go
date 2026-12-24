package api_test

import (
	"bytes"
	"encoding/json"
	"fmt"
	"io"
	"maps"
	"net/http"
	"net/url"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"github.com/trebi-ai/trebi/internal/api"
	"github.com/trebi-ai/trebi/internal/job"
	"github.com/trebi-ai/trebi/internal/request"
	"github.com/trebi-ai/trebi/internal/routing"
	"github.com/trebi-ai/trebi/internal/routing/routingtest"
	"github.com/trebi-ai/trebi/internal/store"
	"github.com/trebi-ai/trebi/internal/tools"
)

func TestJobsListByWorkspaceName(t *testing.T) {
	_, base, _ := startAPI(t)
	ops := t.TempDir()
	staging := t.TempDir()
	writeJobFile(t, ops, "ops/report")
	writeJobFile(t, staging, "ops/report")
	_ = addWorkspace(t, base, ops, "ops")
	stID := addWorkspace(t, base, staging, "staging")

	code, body, _ := doJSON(t, "GET", base+"/v1/jobs?workspace=staging", nil)
	if code != 200 {
		t.Fatalf("list by name %d %v", code, body)
	}
	jobs, _ := body["jobs"].([]any)
	if len(jobs) != 1 {
		t.Fatalf("jobs=%v", body)
	}
	row, _ := jobs[0].(map[string]any)
	if row["workspace_id"] != stID || row["name"] != "ops/report" {
		t.Fatalf("row=%v want workspace %s", row, stID)
	}
}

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

// TestJobPauseIfMatch covers If-Match on pause/unpause.
func TestJobPauseIfMatch(t *testing.T) {
	_, base, _ := startAPI(t)
	wsDir := t.TempDir()
	writeJobFile(t, wsDir, "ops/pausable")
	wsID := addWorkspace(t, base, wsDir, "pause-ws")

	// Stale If-Match → 412, file untouched.
	code, body := doReq(t, "POST", base+"/v1/jobs/ops%2Fpausable/pause?workspace="+wsID,
		map[string]string{"If-Match": "deadbeef"}, nil)
	if code != 412 || errCode(body) != "precondition_failed" {
		t.Fatalf("stale pause: want 412 precondition_failed got %d %v", code, body)
	}

	// Fresh If-Match → 200 and job disabled.
	code, got, _ := doJSON(t, "GET", base+"/v1/jobs/ops%2Fpausable?workspace="+wsID, nil)
	if code != 200 {
		t.Fatalf("get %d %v", code, got)
	}
	hash, _ := got["hash"].(string)
	code, body = doReq(t, "POST", base+"/v1/jobs/ops%2Fpausable/pause?workspace="+wsID,
		map[string]string{"If-Match": hash}, nil)
	if code != 200 || body["disabled"] != true {
		t.Fatalf("fresh pause: %d %v", code, body)
	}

	// Absent If-Match → unconditional unpause (D1).
	code, body, _ = doJSON(t, "POST", base+"/v1/jobs/ops%2Fpausable/unpause?workspace="+wsID, nil)
	if code != 200 || body["disabled"] != false {
		t.Fatalf("unpause: %d %v", code, body)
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

// TestJobNotFoundNamesOwnedJob gives the full name of an owned job when a
// caller asks for its short name.
func TestJobNotFoundNamesOwnedJob(t *testing.T) {
	_, base, _ := startAPI(t)
	wsDir := t.TempDir()
	writeAgentFixture(t, wsDir)
	addWorkspace(t, base, wsDir, "short-names")
	for _, name := range []string{"duty"} {
		code, body, _ := doJSON(t, "POST", base+"/v1/jobs/"+url.PathEscape(name)+"/validate", nil)
		e, _ := body["error"].(map[string]any)
		msg, _ := e["message"].(string)
		if code != http.StatusNotFound || !strings.Contains(msg, "cmo/duty") {
			t.Fatalf("%s: %d %v", name, code, body)
		}
	}
	code, body, _ := doJSON(t, "POST", base+"/v1/jobs/nothing/validate", nil)
	if code != http.StatusNotFound || errCode(body) != "not_found" {
		t.Fatalf("unknown: %d %v", code, body)
	}
}

// TestJobValidateAgent proves that validate takes an agent name, and that the
// other job routes stay kind-strict.
func TestJobValidateAgent(t *testing.T) {
	cases := []struct {
		name    string
		agentMD string // "" keeps the fixture AGENT.md of cmo
		path    string
		method  string
		want    int
		ok      bool
		errHas  string
		code    string // issue code that the result holds
	}{
		{name: "agent", path: "cmo/validate", want: 200, ok: true},
		{name: "sentinel in the body", agentMD: "---\ndescription: Test agent.\nharness: fake\n---\n\nEnd with TREBI_RUN_COMPLETE.\n",
			path: "cmo/validate", want: 200, ok: true, code: "completion_sentinel"},
		{name: "bad team name", agentMD: "---\ndescription: Test agent.\nharness: fake\nteam: {can_ask: [Bad]}\n---\n\nRun growth.\n",
			path: "cmo/validate", want: 200, errHas: "team.can_ask"},
		{name: "empty description", agentMD: "---\ndescription: \"\"\nharness: fake\n---\n\nRun growth.\n",
			path: "cmo/validate", want: 200, errHas: "description"},
		{name: "owned job", path: url.PathEscape("cmo/duty") + "/validate", want: 200, ok: true},
		{name: "pause stays job only", path: "cmo/pause", want: 404},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			_, base, _ := startAPI(t)
			wsDir := t.TempDir()
			writeAgentFixture(t, wsDir)
			if tc.agentMD != "" {
				if err := os.WriteFile(filepath.Join(wsDir, "agents", "cmo", "AGENT.md"), []byte(tc.agentMD), 0o644); err != nil {
					t.Fatal(err)
				}
			}
			addWorkspace(t, base, wsDir, "validate-agent")
			code, body, _ := doJSON(t, "POST", base+"/v1/jobs/"+tc.path, nil)
			if code != tc.want {
				t.Fatalf("status %d %v, want %d", code, body, tc.want)
			}
			if tc.want != 200 {
				return
			}
			if ok, _ := body["ok"].(bool); ok != tc.ok {
				t.Fatalf("ok = %v, want %v: %v", ok, tc.ok, body)
			}
			if msg, _ := body["error"].(string); !strings.Contains(msg, tc.errHas) || (tc.errHas == "" && msg != "") {
				t.Fatalf("error = %q, want %q", msg, tc.errHas)
			}
			var codes []string
			issues, _ := body["issues"].([]any)
			for _, is := range issues {
				m, _ := is.(map[string]any)
				codes = append(codes, fmt.Sprint(m["code"]))
				if m["code"] == tc.code && m["severity"] != "warning" {
					t.Fatalf("issue %v is not a warning", m)
				}
			}
			if (tc.code != "") != slices.Contains(codes, tc.code) {
				t.Fatalf("issue codes = %v, want %q", codes, tc.code)
			}
		})
	}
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

// TestJobGetReturnsIndexName: an agent-owned job's GET name is the
func TestJobGetInputKeysFromJobMarkdownOnly(t *testing.T) {
	_, base, _ := startAPI(t)
	wsDir := t.TempDir()
	writeAgentFile(t, wsDir, "ops")
	wsID := addWorkspace(t, base, wsDir, "input-keys-ws")

	md := "---\nharness: fake\n---\n\nEmail {{to}}. Template slots `{{PREHEADER}}`, `{{DATE_RANGE}}`.\n"
	code, created, _ := doJSON(t, "POST", base+"/v1/jobs", map[string]any{
		"workspace": wsID, "name": "ops/digest", "markdown": md,
	})
	if code != 201 {
		t.Fatalf("create %d %v", code, created)
	}
	tpl := filepath.Join(wsDir, "agents", "ops", "digest", "templates", "email.html")
	if err := os.MkdirAll(filepath.Dir(tpl), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(tpl, []byte("<div>{{PREHEADER}} {{SECTIONS}} {{ITEM_TITLE}}</div>\n"), 0o644); err != nil {
		t.Fatal(err)
	}

	code, got, _ := doJSON(t, "GET", base+"/v1/jobs/ops%2Fdigest?workspace="+wsID, nil)
	if code != 200 {
		t.Fatalf("get %d %v", code, got)
	}
	if _, ok := got["input_keys"]; ok {
		t.Fatalf("input_keys is removed; got %v", got["input_keys"])
	}
	inputs, _ := got["inputs"].([]any)
	if len(inputs) != 1 {
		t.Fatalf("inputs=%v want one entry (template-file placeholders must not appear)", got["inputs"])
	}
	in, _ := inputs[0].(map[string]any)
	if in["name"] != "to" || in["type"] != "string" || in["declared"] != false {
		t.Fatalf("inputs[0]=%v want undeclared string input to", in)
	}
}

func TestJobGetAndValidateTypedInputs(t *testing.T) {
	_, base, _ := startAPI(t)
	wsDir := t.TempDir()
	writeAgentFile(t, wsDir, "ops")
	wsID := addWorkspace(t, base, wsDir, "typed-inputs-ws")

	md := "---\nharness: fake\ninputs:\n  body: {type: string, label: Email text, format: multiline, required: true}\n" +
		"  tone: {type: string, enum: [friendly, short], default: friendly}\n" +
		"triggers:\n  - every: 1h\n    inputs: {tone: short}\n---\n\nReply to {{body}} in a {{tone}} way. {{extra}}\n"
	code, created, _ := doJSON(t, "POST", base+"/v1/jobs", map[string]any{"workspace": wsID, "name": "ops/reply", "markdown": md})
	if code != 201 {
		t.Fatalf("create %d %v", code, created)
	}
	code, got, _ := doJSON(t, "GET", base+"/v1/jobs/ops%2Freply?workspace="+wsID, nil)
	if code != 200 {
		t.Fatalf("get %d %v", code, got)
	}
	inputs, _ := got["inputs"].([]any)
	var names []string
	for _, e := range inputs {
		names = append(names, e.(map[string]any)["name"].(string))
	}
	if strings.Join(names, ",") != "body,tone,extra" {
		t.Fatalf("input order = %v, want body,tone,extra", names)
	}
	first := inputs[0].(map[string]any)
	if first["label"] != "Email text" || first["format"] != "multiline" || first["required"] != true || first["declared"] != true {
		t.Fatalf("inputs[0] = %v", first)
	}

	code, v, _ := doJSON(t, "POST", base+"/v1/jobs/ops%2Freply/validate?workspace="+wsID, nil)
	if code != 200 {
		t.Fatalf("validate %d %v", code, v)
	}
	if v["ok"] != false {
		t.Fatalf("validate ok = %v, want false: the schedule does not fill body", v["ok"])
	}
	codes := map[string]string{}
	for _, e := range v["issues"].([]any) {
		is := e.(map[string]any)
		codes[is["path"].(string)] = is["code"].(string) + "/" + is["severity"].(string)
	}
	want := map[string]string{
		"triggers[0].inputs.body": "required_unfilled/error",
		"prompt":                  "placeholder_undeclared/warning",
	}
	for path, c := range want {
		if codes[path] != c {
			t.Errorf("issue %s = %q, want %q (all %v)", path, codes[path], c, codes)
		}
	}

	code, v, _ = doJSON(t, "POST", base+"/v1/jobs/validate", map[string]any{
		"prompt": "Do {{body}}.", "harness": "fake", "agent": "ops",
		"inputs": []any{map[string]any{"name": "body", "type": "string", "required": true}},
	})
	if code != 200 || v["ok"] != true {
		t.Fatalf("validate text %d %v", code, v)
	}
	if !strings.Contains(v["markdown"].(string), "body: {type: string, required: true}") {
		t.Fatalf("markdown = %s", v["markdown"])
	}
}

// workspace-relative path, the same key runs and list use — not the folder
// basename ParseFile would return.
func TestJobGetReturnsIndexName(t *testing.T) {
	_, base, _ := startAPI(t)
	wsDir := t.TempDir()
	writeAgentFixture(t, wsDir)
	wsID := addWorkspace(t, base, wsDir, "job-get-index")
	name := "cmo/duty"
	code, body, _ := doJSON(t, "GET", base+"/v1/jobs/cmo%2Fduty?workspace="+wsID, nil)
	if code != 200 {
		t.Fatalf("get %d %v", code, body)
	}
	if body["name"] != name {
		t.Fatalf("name=%v want %s", body["name"], name)
	}
}

// TestJobGetOutputs: the job GET lists the declared outputs in file order,
// with the keys of an input and no default. A job with no outputs gives [].
func TestJobGetOutputs(t *testing.T) {
	_, base, _ := startAPI(t)
	wsDir := t.TempDir()
	writeAgentFile(t, wsDir, "ops")
	wsID := addWorkspace(t, base, wsDir, "outputs-ws")
	md := "---\nharness: fake\noutputs:\n  severity: {type: string, required: true, enum: [none, low, high]}\n  count: {type: integer, min: 1}\n---\n\nTriage.\n"
	if code, created, _ := doJSON(t, "POST", base+"/v1/jobs", map[string]any{"workspace": wsID, "name": "ops/triage", "markdown": md}); code != http.StatusCreated {
		t.Fatalf("create %d %v", code, created)
	}
	code, got, _ := doJSON(t, "GET", base+"/v1/jobs/ops%2Ftriage?workspace="+wsID, nil)
	outputs, _ := got["outputs"].([]any)
	if code != http.StatusOK || len(outputs) != 2 {
		t.Fatalf("get %d outputs %v", code, got["outputs"])
	}
	first, _ := outputs[0].(map[string]any)
	enum, _ := first["enum"].([]any)
	if first["name"] != "severity" || first["type"] != "string" || first["required"] != true || len(enum) != 3 {
		t.Fatalf("outputs[0] = %v", first)
	}
	if _, has := first["default"]; has {
		t.Fatalf("an output has a default: %v", first)
	}
	if code, created, _ := doJSON(t, "POST", base+"/v1/jobs", map[string]any{"workspace": wsID, "name": "ops/plain", "agent": "ops", "harness": "fake", "prompt": "Go."}); code != http.StatusCreated {
		t.Fatalf("create a job with no outputs %d %v", code, created)
	}
	code, got, _ = doJSON(t, "GET", base+"/v1/jobs/ops%2Fplain?workspace="+wsID, nil)
	if outputs, ok := got["outputs"].([]any); code != http.StatusOK || !ok || len(outputs) != 0 {
		t.Fatalf("outputs of a job with none = %v, want []", got["outputs"])
	}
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

// TestJobGetUsedBy: the job detail lists the Job steps of the workspace that
// call the job, each with the name of its job, its owner and its step. A job
// that nobody calls gives an empty list.
func TestJobGetUsedBy(t *testing.T) {
	_, base, _ := startAPI(t)
	wsID := callerWorkspace(t, base)
	code, body, _ := doJSON(t, "GET", base+"/v1/jobs/ops%2Fpick?workspace="+wsID, nil)
	if code != http.StatusOK {
		t.Fatalf("get %d %v", code, body)
	}
	used := callerRows(body["used_by"])
	if len(used) != 2 || used[0]["job"] != "b/other" || used[0]["owner"] != "b" || used[1]["job"] != "ops/flow" ||
		used[1]["owner"] != "ops" || used[0]["step"] != "pick" || used[1]["step"] != "pick" {
		t.Fatalf("used_by = %v", body["used_by"])
	}
	for _, c := range used {
		if c["ok"] != true || c["issues"] != nil || c["job_id"] == "" {
			t.Fatalf("a caller that fits: %v", c)
		}
	}
	code, body, _ = doJSON(t, "GET", base+"/v1/jobs/ops%2Fflow?workspace="+wsID, nil)
	if used, ok := body["used_by"].([]any); code != http.StatusOK || !ok || len(used) != 0 {
		t.Fatalf("a job that nobody calls: %d used_by = %v", code, body["used_by"])
	}
}

// TestJobPatchCallerReport: a patch that drops an output is written. The
// reply names each Job step that calls the job, and the one that read the
// output is not OK with the issue of its step.
func TestJobPatchCallerReport(t *testing.T) {
	_, base, _ := startAPI(t)
	wsID := callerWorkspace(t, base)
	code, body, _ := doJSON(t, "PATCH", base+"/v1/jobs/ops%2Fpick?workspace="+wsID, map[string]any{"outputs": nil})
	if code != http.StatusOK || body["patched"] != true || len(callerRows(body["callers"])) != 2 {
		t.Fatalf("patch %d %v", code, body)
	}
	fine, broken := callerRows(body["callers"])[0], callerRows(body["callers"])[1]
	if fine["job"] != "b/other" || fine["ok"] != true || fine["issues"] != nil {
		t.Fatalf("the caller that only calls the job: %v", fine)
	}
	issues, _ := broken["issues"].([]any)
	first, _ := issues[0].(map[string]any)
	if broken["job"] != "ops/flow" || broken["step"] != "pick" || broken["ok"] != false || len(issues) != 1 ||
		first["code"] != job.CodeStepOutputUnknown || first["path"] != "steps.tell.run" {
		t.Fatalf("the caller that read the output: %v", broken)
	}
	// The write stayed: the job has no outputs now.
	if code, body, _ = doJSON(t, "GET", base+"/v1/jobs/ops%2Fpick?workspace="+wsID, nil); code != http.StatusOK || len(body["outputs"].([]any)) != 0 {
		t.Fatalf("the job after the patch: %d %v", code, body["outputs"])
	}
	// A job that nobody calls gets no callers key.
	if code, body, _ = doJSON(t, "PATCH", base+"/v1/jobs/b%2Fother?workspace="+wsID, map[string]any{"description": "Other."}); code != http.StatusOK {
		t.Fatalf("patch other %d %v", code, body)
	}
	if _, has := body["callers"]; has {
		t.Fatalf("a job that nobody calls has callers: %v", body["callers"])
	}
}

// stepPickMD is a job that runs steps, takes the input count, and gives the
// output title. A Job step can call it.
const stepPickMD = "---\ninputs:\n  count: {type: integer}\noutputs: {title: {type: string}}\nruntime: steps\nsteps:\n  - {id: say, run: echo hi, outputs: {title: {type: string}}}\n---\n"

// TestJobStepWriteCallerReport: a job that runs steps and that another job
// calls goes through the write path of the steps on a PATCH and on a PUT.
// Each reply names the caller: it is not OK after the change drops the
// output that it reads, and it is OK after a PUT puts that output back.
func TestJobStepWriteCallerReport(t *testing.T) {
	_, base, _ := startAPI(t)
	wsDir := t.TempDir()
	writeFiles(t, map[string]string{
		filepath.Join(wsDir, "agents", "ops", "AGENT.md"):       "---\ndescription: Ops.\nharness: fake\n---\n\nRun.\n",
		filepath.Join(wsDir, "agents", "ops", "pick", "JOB.md"): stepPickMD,
		filepath.Join(wsDir, "agents", "ops", "flow", "JOB.md"): "---\nruntime: steps\nsteps:\n  - {id: pick, job: pick, inputs: {count: 3}}\n  - {id: tell, run: 'echo {{ steps.pick.title }}'}\n---\n",
	})
	wsID := addWorkspace(t, base, wsDir, "step-callers-ws")
	url := base + "/v1/jobs/ops%2Fpick?workspace=" + wsID
	code, body, _ := doJSON(t, "PATCH", url, map[string]any{"outputs": nil})
	if code != http.StatusOK || body["patched"] != true || body["change_id"] != "" {
		t.Fatalf("patch %d %v", code, body)
	}
	callers := callerRows(body["callers"])
	if len(callers) != 1 || callers[0]["job"] != "ops/flow" || callers[0]["owner"] != "ops" || callers[0]["step"] != "pick" || callers[0]["ok"] != false {
		t.Fatalf("the callers of the patch: %v", body["callers"])
	}
	issues, _ := callers[0]["issues"].([]any)
	if len(issues) != 1 || issues[0].(map[string]any)["code"] != job.CodeStepOutputUnknown {
		t.Fatalf("the issue of the caller: %v", callers[0])
	}
	// A PUT writes through the same path: the output is back, and the caller is OK again.
	code, body, _ = doJSON(t, "PUT", url, map[string]any{"markdown": stepPickMD})
	if code != http.StatusOK || body["change_id"] != "" || body["hash"] == "" {
		t.Fatalf("put %d %v", code, body)
	}
	callers = callerRows(body["callers"])
	if len(callers) != 1 || callers[0]["job"] != "ops/flow" || callers[0]["ok"] != true || callers[0]["issues"] != nil {
		t.Fatalf("the callers of the put: %v", body["callers"])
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

// TestJobKitSourceJobOverride proves a job's own skills and connectors list
// is labeled "job" next to the owner kit (P1-26).
func TestJobKitSourceJobOverride(t *testing.T) {
	_, base, _ := startAPI(t)
	wsDir := t.TempDir()
	writeAgentFixture(t, wsDir)
	files := map[string]string{
		filepath.Join(wsDir, "agents", "cmo", "AGENT.md"):       "---\ndescription: Test agent.\nharness: fake\nkit:\n  skills: [a]\n  connectors: [c]\n  env:\n    E: e\n---\n\nRun growth.\n",
		filepath.Join(wsDir, "agents", "cmo", "duty", "JOB.md"): "---\nharness: fake\nskills: [b]\nconnectors: [d]\n---\n\nDo the duty.\n",
	}
	for path, md := range files {
		if err := os.WriteFile(path, []byte(md), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	wsID := addWorkspace(t, base, wsDir, "kit-source")
	code, body, _ := doJSON(t, "GET", base+"/v1/jobs?workspace="+wsID+"&owner=cmo", nil)
	if code != 200 {
		t.Fatalf("list: %d %v", code, body)
	}
	jobs, _ := body["jobs"].([]any)
	if len(jobs) != 1 {
		t.Fatalf("jobs = %v", body)
	}
	src, _ := jobs[0].(map[string]any)["kit_source"].(map[string]any)
	if src["skills"] != "job" || src["connectors"] != "job" || src["env"] != "agent" {
		t.Fatalf("kit_source = %v", src)
	}
}

// TestJobGetWorkingDir: job get gives the resolved working folder and its
// source for an owned job and a loose job.
func TestJobGetWorkingDir(t *testing.T) {
	_, base, _ := startAPI(t)
	wsDir := t.TempDir()
	writeAgentFixture(t, wsDir)
	agentMD := "---\ndescription: Test agent.\nharness: fake\nworking_dir: clients/acme\n---\n\nRun growth.\n"
	if err := os.WriteFile(filepath.Join(wsDir, "agents", "cmo", "AGENT.md"), []byte(agentMD), 0o644); err != nil {
		t.Fatal(err)
	}
	wsID := addWorkspace(t, base, wsDir, "working-dir")
	agentDir := filepath.Join(wsDir, "agents", "cmo", "clients", "acme")
	for _, tc := range []struct{ name, dir, source string }{
		{"cmo/duty", agentDir, "agent"},
		{"ops/alpha", filepath.Join(wsDir, "agents", "ops", "alpha"), "default"},
	} {
		code, body, _ := doJSON(t, "GET", base+request.BuildJobGetPath(tc.name, wsID), nil)
		if code != 200 {
			t.Fatalf("get %s: %d %v", tc.name, code, body)
		}
		if body["working_dir"] != tc.dir || body["working_dir_source"] != tc.source {
			t.Fatalf("%s: working_dir = %v, source = %v", tc.name, body["working_dir"], body["working_dir_source"])
		}
	}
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

// TestJobFolder covers the folder key on list, get, patch, create, and validate.
func TestJobFolder(t *testing.T) {
	_, base, _ := startAPI(t)
	wsDir := t.TempDir()
	writeAgentFixture(t, wsDir)
	wsID := addWorkspace(t, base, wsDir, "folders")
	duty := base + "/v1/jobs/cmo%2Fduty?workspace=" + wsID

	folders := func() map[string]any {
		t.Helper()
		code, body, _ := doJSON(t, "GET", base+"/v1/jobs?workspace="+wsID, nil)
		if code != 200 {
			t.Fatalf("list %d %v", code, body)
		}
		out := map[string]any{}
		jobs, _ := body["jobs"].([]any)
		for _, j := range jobs {
			row, _ := j.(map[string]any)
			out[row["name"].(string)] = row["folder"]
		}
		return out
	}

	if code, body, _ := doJSON(t, "PATCH", duty, map[string]any{"folder": "SEO"}); code != 200 {
		t.Fatalf("patch %d %v", code, body)
	}
	if got := folders(); got["cmo/duty"] != "SEO" || got["ops/alpha"] != "" {
		t.Fatalf("folders=%v", got)
	}
	if code, body, _ := doJSON(t, "GET", duty, nil); code != 200 || body["folder"] != "SEO" {
		t.Fatalf("get %d %v", code, body)
	}
	if code, body, _ := doJSON(t, "PATCH", duty, map[string]any{"folder": "a/b"}); code != 400 || errCode(body) != "validation" {
		t.Fatalf("patch a/b %d %v", code, body)
	}
	if code, body, _ := doJSON(t, "PATCH", duty, map[string]any{"folder": ""}); code != 200 {
		t.Fatalf("patch empty %d %v", code, body)
	}
	if got := folders(); got["cmo/duty"] != "" {
		t.Fatalf("folders after clear=%v", got)
	}

	code, body, _ := doJSON(t, "POST", base+"/v1/jobs", map[string]any{
		"workspace": wsID, "name": "audit", "agent": "cmo", "prompt": "Audit.", "folder": "Growth",
	})
	if code != 201 {
		t.Fatalf("create %d %v", code, body)
	}
	if got := folders(); got["cmo/audit"] != "Growth" {
		t.Fatalf("folders after create=%v", got)
	}
	code, body, _ = doJSON(t, "POST", base+"/v1/jobs", map[string]any{
		"workspace": wsID, "name": "loose", "prompt": "Go.", "folder": "Growth",
	})
	if code != 400 || errCode(body) != "validation" {
		t.Fatalf("create loose %d %v", code, body)
	}

	for _, tc := range []struct {
		body map[string]any
		ok   bool
	}{
		{map[string]any{"name": "daily", "prompt": "Go.", "harness": "fake", "folder": "SEO"}, false},
		{map[string]any{"name": "cmo/daily", "prompt": "Go.", "harness": "fake", "folder": "SEO"}, true},
		{map[string]any{"name": "daily", "agent": "cmo", "prompt": "Go.", "harness": "fake", "folder": "SEO"}, true},
	} {
		code, body, _ := doJSON(t, "POST", base+"/v1/jobs/validate", tc.body)
		if code != 200 || body["ok"] != tc.ok {
			t.Fatalf("validate %v: %d %v", tc.body, code, body)
		}
	}
}

func TestJobValidateBatch(t *testing.T) {
	_, base, _ := startAPI(t)
	wsDir := t.TempDir()
	writeAgentFile(t, wsDir, "cmo")
	writeTestFile(t, filepath.Join(wsDir, "agents", "cmo", "digest", "JOB.md"), "---\nharness: fake\n---\n\nSum up {{events}}.\n")
	writeTestFile(t, filepath.Join(wsDir, "agents", "cmo", "single", "JOB.md"), "---\nharness: fake\n---\n\nAnswer {{text}}.\n")
	wsID := addWorkspace(t, base, wsDir, "batch-ws")
	for _, tc := range []struct {
		name   string
		job    string
		filter job.TriggerYAML
		ok     bool
		warn   string
	}{
		{"batch", "cmo/digest", job.TriggerYAML{Batch: "15m"}, true, ""},
		{"single var", "cmo/single", job.TriggerYAML{Batch: "15m"}, true, "{{text}} is empty in a batch run"},
		{"too short", "cmo/digest", job.TriggerYAML{Batch: "30s"}, false, ""},
		{"with replies", "cmo/digest", job.TriggerYAML{Batch: "15m", Replies: "continue"}, false, ""},
	} {
		routingtest.Write(t, wsDir, "chat", routing.File{Routes: []routing.Route{{Job: tc.job, Gets: routing.GetsEveryMessage, Filter: tc.filter}}})
		code, body, _ := doJSON(t, "POST", base+"/v1/jobs/"+url.PathEscape(tc.job)+"/validate?workspace="+wsID, nil)
		warn, _ := body["warnings"].([]any)
		if code != 200 || body["ok"] != tc.ok || (tc.warn != "" && (len(warn) != 1 || !strings.Contains(fmt.Sprint(warn[0]), tc.warn))) {
			t.Fatalf("%s: %d %v", tc.name, code, body)
		}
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

// TestJobOutsideAgent: a JOB.md outside agents/ gets a doctor finding and
// does not run. A move into an agent clears the finding.
func TestJobOutsideAgent(t *testing.T) {
	_, base, _ := startAPI(t)
	wsDir := t.TempDir()
	writeAgentFile(t, wsDir, "ops")
	writeLooseJobFile(t, wsDir, "jobs/x")
	writeTestFile(t, filepath.Join(wsDir, "JOB.md"), "---\nharness: fake\n---\n\nTop.\n")
	wsID := addWorkspace(t, base, wsDir, "outside")

	findings := func() map[string]string {
		t.Helper()
		code, body, _ := doJSON(t, "GET", base+"/v1/system/doctor", nil)
		if code != 200 {
			t.Fatalf("doctor: %d %v", code, body)
		}
		out := map[string]string{}
		rows, _ := body["findings"].([]any)
		for _, r := range rows {
			if m, _ := r.(map[string]any); m["code"] == job.CodeJobOutsideAgent {
				out[fmt.Sprint(m["id"])] = fmt.Sprint(m["message"])
			}
		}
		return out
	}
	got := findings()
	nested := job.CodeJobOutsideAgent + ":" + filepath.Join(wsDir, "jobs", "x", "JOB.md")
	if len(got) != 2 || !strings.Contains(got[nested], "Job /jobs/x is not in an agent") {
		t.Fatalf("findings = %v", got)
	}
	top := job.CodeJobOutsideAgent + ":" + filepath.Join(wsDir, "JOB.md")
	if !strings.Contains(got[top], "at the top of its workspace") {
		t.Fatalf("top finding = %q (all %v)", got[top], got)
	}

	code, body, _ := doJSON(t, "POST", base+"/v1/runs", map[string]any{"workspace": wsID, "job": "/jobs/x"})
	if code != http.StatusBadRequest || errCode(body) != "validation" || !strings.Contains(errMsg(body), job.ErrNoOwner.Error()) {
		t.Fatalf("run outside an agent: %d %v", code, body)
	}

	code, body, _ = doJSON(t, "POST", base+"/v1/jobs/%2Fjobs%2Fx/move?workspace="+wsID, map[string]any{"agent": "ops"})
	if code != http.StatusOK || body["to"] != "ops/x" {
		t.Fatalf("move into agent: %d %v", code, body)
	}
	if got := findings(); len(got) != 1 || got[nested] != "" {
		t.Fatalf("findings after move = %v", got)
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

// TestJobReplyRoomTaken: one chat has one job that replies. Validate lists
// the reply_room_taken issue for the second route. The first job validates clean.
func TestJobReplyRoomTaken(t *testing.T) {
	_, base, _ := startAPI(t)
	wsDir := t.TempDir()
	wsID := addWorkspace(t, base, wsDir, "reply-ws")
	ensureAgent(t, base, wsID, "ellis")
	for _, name := range []string{"italy", "spain", "notes"} {
		if code, body, _ := doJSON(t, "POST", base+"/v1/jobs", map[string]any{"workspace": wsID, "name": name, "agent": "ellis", "harness": "fake", "prompt": "Go."}); code != 201 {
			t.Fatalf("create %s %d %v", name, code, body)
		}
	}
	reply := job.TriggerYAML{Rooms: []string{"r1"}, Chat: "reply"}
	routingtest.Write(t, wsDir, "chat", routing.File{Routes: []routing.Route{
		{Job: "ellis/italy", Gets: routing.GetsEveryMessage, Filter: reply},
		{Job: "ellis/spain", Gets: routing.GetsEveryMessage, Filter: reply},
		{Job: "ellis/notes", Gets: routing.GetsEveryMessage, Filter: job.TriggerYAML{Rooms: []string{"r1"}}},
	}})
	validate := func(name string) map[string]any {
		t.Helper()
		code, body, _ := doJSON(t, "POST", base+"/v1/jobs/ellis/"+name+"/validate?workspace="+wsID, nil)
		if code != 200 {
			t.Fatalf("validate %s %d %v", name, code, body)
		}
		return body
	}
	if body := validate("italy"); body["ok"] != true {
		t.Fatalf("validate italy %v", body)
	}
	if body := validate("notes"); body["ok"] != true {
		t.Fatalf("validate notes %v", body)
	}
	if body := validate("spain"); body["ok"] != false || !strings.Contains(fmt.Sprint(body["issues"]), "reply_room_taken") {
		t.Fatalf("validate spain %v", body)
	}
}

func TestJobGetArchivedSkills(t *testing.T) {
	_, base, _ := startAPI(t)
	wsDir := t.TempDir()
	jobFile := writeJobFile(t, wsDir, "ops/j")
	writeTestFile(t, jobFile, "---\nharness: fake\nskills: [tone, live]\n---\n\nDo work.\n")
	wsID := addWorkspace(t, base, wsDir, "job-archived-skills")
	md := "---\nname: x\ndescription: Demo.\n---\n\nBody.\n"
	for _, n := range []string{"tone", "live"} {
		if code, body, _ := doJSON(t, "POST", base+"/v1/skills", map[string]any{"name": n, "skill_md": md}); code != http.StatusCreated {
			t.Fatalf("create %s: %d %v", n, code, body)
		}
	}
	_, got, _ := doJSON(t, "GET", jobURL(base, wsID, "ops/j", ""), nil)
	if rows, _ := got["archived_skills"].([]any); got["archived_skills"] == nil || len(rows) != 0 {
		t.Fatalf("before archive: %v", got["archived_skills"])
	}
	if code, body, _ := doJSON(t, "POST", base+"/v1/skills/tone/archive", nil); code != http.StatusOK {
		t.Fatalf("archive: %d %v", code, body)
	}
	_, got, _ = doJSON(t, "GET", jobURL(base, wsID, "ops/j", ""), nil)
	rows, _ := got["archived_skills"].([]any)
	if len(rows) != 1 {
		t.Fatalf("archived_skills=%v", got["archived_skills"])
	}
	row, _ := rows[0].(map[string]any)
	if row["name"] != "tone" || row["scope"] != "global" || row["ref"] != "global/tone" {
		t.Fatalf("row=%v", row)
	}
}

// TestQueueItemHarness checks the harness of queued jobs: the job value,
// else the owner agent value.
func TestQueueItemHarness(t *testing.T) {
	_, base, dir := startAPI(t)
	wsDir := t.TempDir()
	writeTestFile(t, filepath.Join(wsDir, "agents", "ops", "AGENT.md"), "---\ndescription: Ops.\nharness: fake\n---\n\nRun.\n")
	writeTestFile(t, filepath.Join(wsDir, "agents", "ops", "coder", "JOB.md"), "---\nharness: codex\n---\n\nCode.\n")
	writeTestFile(t, filepath.Join(wsDir, "agents", "ops", "plain", "JOB.md"), "---\ndescription: Plain.\n---\n\nWork.\n")
	wsID := addWorkspace(t, base, wsDir, "queue-harness")
	st := mustOpenStore(t, filepath.Join(dir, "trebi.db"))
	t.Cleanup(func() { _ = st.Close() })
	for id, name := range map[string]string{"01QUEUEHARNESS0000000000AA": "ops/coder", "01QUEUEHARNESS0000000000AB": "ops/plain"} {
		if _, err := st.DB().Exec(`INSERT INTO event_queue (id,connector,workspace_id,job_id,kind,status,prompt,created_at,updated_at)
			VALUES (?,'tick',?,?,'job','pending','','2026-10-01T00:00:00Z','2026-10-01T00:00:00Z')`, id, wsID, indexedJobID(t, st, wsID, name)); err != nil {
			t.Fatal(err)
		}
	}
	code, body, _ := doJSON(t, "GET", base+"/v1/queue", nil)
	if code != 200 {
		t.Fatalf("queue %d %v", code, body)
	}
	got := map[string]any{}
	for _, it := range body["items"].([]any) {
		m := it.(map[string]any)
		got[m["job_name"].(string)] = m["harness"]
	}
	if got["ops/coder"] != "codex" || got["ops/plain"] != "fake" {
		t.Fatalf("harness by job = %v", got)
	}
}

// TestJobGetDescription checks that the job get and list rows carry the
// description of the job file.
func TestJobGetDescription(t *testing.T) {
	_, base, _ := startAPI(t)
	wsDir := t.TempDir()
	writeAgentFile(t, wsDir, "ops")
	writeTestFile(t, filepath.Join(wsDir, "agents", "ops", "digest", "JOB.md"), "---\nharness: fake\ndescription: Sends the weekly digest.\n---\n\nSend it.\n")
	wsID := addWorkspace(t, base, wsDir, "job-desc")
	code, got, _ := doJSON(t, "GET", base+"/v1/jobs/ops%2Fdigest?workspace="+wsID, nil)
	if code != 200 || got["description"] != "Sends the weekly digest." {
		t.Fatalf("get %d description=%v", code, got["description"])
	}
	_, list, _ := doJSON(t, "GET", base+"/v1/jobs?workspace="+wsID, nil)
	found := false
	for _, r := range list["jobs"].([]any) {
		if m := r.(map[string]any); m["name"] == "ops/digest" {
			found = m["description"] == "Sends the weekly digest."
		}
	}
	if !found {
		t.Fatalf("list rows %v", list["jobs"])
	}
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

func TestJobWireHandoff(t *testing.T) {
	_, base, _ := startAPI(t)
	wsDir := t.TempDir()
	writeAgentFile(t, wsDir, "ops")
	writeJobFile(t, wsDir, "ops/digest")
	writeJobFile(t, wsDir, "ops/mail")
	routingtest.Write(t, wsDir, "email", routing.File{Mode: routing.ModeOff, Routes: []routing.Route{
		{Job: "ops/mail", Gets: routing.GetsEveryMessage},
	}})
	wsID := addWorkspace(t, base, wsDir, "handoff-wire")
	get := func(name string) map[string]any {
		_, body, _ := doJSON(t, "GET", base+"/v1/jobs/"+url.PathEscape(name)+"?workspace="+wsID, nil)
		g, _ := body["handoff"].(map[string]any)
		return g
	}
	if g := get("ops/digest"); g["setting"] != nil || g["routed"] != false || g["allowed"] != true {
		t.Fatalf("plain: %v", g)
	}
	if g := get("ops/mail"); g["setting"] != nil || g["routed"] != true || g["allowed"] != false {
		t.Fatalf("routed: %v", g)
	}
	if code, body, _ := doJSON(t, "PATCH", base+"/v1/jobs/ops%2Fmail?workspace="+wsID, map[string]any{"team.handoff": true}); code != http.StatusOK {
		t.Fatalf("patch: %d %v", code, body)
	}
	if g := get("ops/mail"); g["setting"] != true || g["routed"] != true || g["allowed"] != true {
		t.Fatalf("routed on: %v", g)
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

func TestDryRunLinkedJobPrompt(t *testing.T) {
	_, base, _ := startAPI(t)
	wsDir := t.TempDir()
	writeLinked(t, wsDir)
	wsID := addWorkspace(t, base, wsDir, "linked-ws")
	code, body, _ := doJSON(t, "POST", base+"/v1/jobs/cmo%2Fweekly/run", map[string]any{"workspace": wsID, "dry_run": true})
	if code != 200 {
		t.Fatalf("dry_run %d %v", code, body)
	}
	got := fmt.Sprint(body["prompt_preview"])
	if !strings.Contains(got, "Plan the week in a warm tone.") || !strings.Contains(got, "Skip holidays.") || strings.Contains(got, "Ask the CFO.") {
		t.Fatalf("prompt = %q", got)
	}
}

func TestJobGetTemplateBlock(t *testing.T) {
	_, base, _ := startAPI(t)
	wsDir := t.TempDir()
	writeLinked(t, wsDir)
	wsID := addWorkspace(t, base, wsDir, "linked-ws")
	code, body, _ := doJSON(t, "GET", base+"/v1/jobs/cmo%2Fweekly?workspace="+wsID, nil)
	if code != 200 {
		t.Fatalf("get %d %v", code, body)
	}
	tpl, _ := body["template"].(map[string]any)
	if tpl["ref"] != "planner" || tpl["job"] != "weekly" || tpl["title"] != "Planner" || tpl["resolved"] != true || body["harness_source"] != "template" {
		t.Fatalf("job = %v", body)
	}
	if !strings.Contains(fmt.Sprint(body["prompt"]), "Plan the week in a warm tone.") || body["notes"] != "Skip holidays." {
		t.Fatalf("prompt = %v notes = %v", body["prompt"], body["notes"])
	}
	code, agent, _ := doJSON(t, "GET", base+"/v1/workspaces/"+wsID+"/agents/cmo", nil)
	if code != 200 {
		t.Fatalf("agent %d %v", code, agent)
	}
	tpl, _ = agent["template"].(map[string]any)
	if tpl["ref"] != "planner" || agent["harness_source"] != "template" {
		t.Fatalf("agent = %v", agent)
	}
}

// writeLinked writes a template with one job, a linked agent, and a linked job.
func writeLinked(t *testing.T, wsDir string) {
	t.Helper()
	writeTestFile(t, filepath.Join(wsDir, "templates", "planner", "TEMPLATE.md"),
		"---\ntitle: Planner\ninputs:\n  - key: tone\n    required: true\ndefaults:\n  harness: fake\n---\n\nYou are {{agent_title}}.\n")
	writeTestFile(t, filepath.Join(wsDir, "templates", "planner", "jobs", "weekly", "JOB.md"),
		"---\ntitle: Weekly\n---\n\nPlan the week in a {{input.tone}} tone.\n")
	writeTestFile(t, filepath.Join(wsDir, "agents", "cmo", "AGENT.md"),
		"---\ndescription: Growth lead.\ntemplate:\n  ref: planner\n  inputs:\n    tone: warm\n---\n\nAsk the CFO.\n")
	writeTestFile(t, filepath.Join(wsDir, "agents", "cmo", "weekly", "JOB.md"),
		"---\ntemplate: planner/weekly\n---\n\nSkip holidays.\n")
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

// TestJobPatchMemoryRoute: PATCH takes memory as true, false, or null.
func TestJobPatchMemoryRoute(t *testing.T) {
	_, base, _ := startAPI(t)
	wsDir := t.TempDir()
	writeAgentFixture(t, wsDir)
	wsID := addWorkspace(t, base, wsDir, "memory")
	duty := base + "/v1/jobs/cmo%2Fduty?workspace=" + wsID
	path := filepath.Join(wsDir, "agents", "cmo", "duty", "JOB.md")
	if code, body, _ := doJSON(t, "PATCH", duty, map[string]any{"memory": true}); code != 200 {
		t.Fatalf("patch %d %v", code, body)
	}
	if data, _ := os.ReadFile(path); !strings.Contains(string(data), "memory: true") {
		t.Fatalf("file:\n%s", data)
	}
	if code, body, _ := doJSON(t, "GET", duty, nil); code != 200 || body["memory"] != true {
		t.Fatalf("get memory %d %v", code, body["memory"])
	}
	if code, body, _ := doJSON(t, "PATCH", duty, map[string]any{"memory": map[string]any{"max_bytes": 10}}); code != 400 || errCode(body) != "validation" {
		t.Fatalf("map %d %v", code, body)
	}
}

// TestJobShowFields: job show has memory, disabled, and the owner kit, and
// triggers and session use snake_case keys.
func TestJobShowFields(t *testing.T) {
	_, base, _ := startAPI(t)
	wsDir := t.TempDir()
	writeAgentFixture(t, wsDir)
	writeTestFile(t, filepath.Join(wsDir, "agents", "cmo", "AGENT.md"),
		"---\ndescription: Test agent.\nharness: fake\nkit:\n  env:\n    TONE: warm\n---\n\nRun growth.\n")
	writeTestFile(t, filepath.Join(wsDir, "agents", "cmo", "duty", "JOB.md"),
		"---\nharness: fake\nmemory: true\ndisabled: true\ntriggers:\n  - cron: \"0 9 * * *\"\nsession:\n  max_duration: 1h\n---\n\nDo the duty.\n")
	wsID := addWorkspace(t, base, wsDir, "show")
	code, body, _ := doJSON(t, "GET", base+"/v1/jobs/cmo%2Fduty?workspace="+wsID, nil)
	if code != 200 {
		t.Fatalf("get %d %v", code, body)
	}
	if body["memory"] != true || body["disabled"] != true || body["active"] != false {
		t.Fatalf("memory/disabled %v %v %v", body["memory"], body["disabled"], body["active"])
	}
	kit, _ := body["kit"].(map[string]any)
	if env, _ := kit["env"].(map[string]any); env["TONE"] != "warm" {
		t.Fatalf("kit %v", body["kit"])
	}
	trigs, _ := body["triggers"].([]any)
	if len(trigs) != 1 || trigs[0].(map[string]any)["cron"] != "0 9 * * *" || trigs[0].(map[string]any)["family"] != "cron" {
		t.Fatalf("triggers %v", body["triggers"])
	}
	if sess, _ := body["session"].(map[string]any); sess["max_duration"] != "1h" {
		t.Fatalf("session %v", body["session"])
	}
	code, body, _ = doJSON(t, "GET", base+"/v1/jobs/ops%2Falpha?workspace="+wsID, nil)
	if trigs, ok := body["triggers"].([]any); code != 200 || !ok || len(trigs) != 0 {
		t.Fatalf("empty triggers %d %v", code, body["triggers"])
	}
}

// TestJobCreateSessionSnake: a create body with snake_case session keys
// saves them.
func TestJobCreateSessionSnake(t *testing.T) {
	_, base, _ := startAPI(t)
	wsDir := t.TempDir()
	writeAgentFixture(t, wsDir)
	wsID := addWorkspace(t, base, wsDir, "session")
	code, body, _ := doJSON(t, "POST", base+"/v1/jobs", map[string]any{
		"workspace": wsID, "name": "audit", "agent": "cmo", "prompt": "Audit.", "session": map[string]any{"max_duration": "1h"},
	})
	if code != 201 {
		t.Fatalf("create %d %v", code, body)
	}
	data, _ := os.ReadFile(filepath.Join(wsDir, "agents", "cmo", "audit", "JOB.md"))
	if !strings.Contains(string(data), "max_duration: 1h") {
		t.Fatalf("file:\n%s", data)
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

func TestJobsListSchedules(t *testing.T) {
	r, _ := startJobViews(t)
	_, page := r.call(t, nil, http.MethodGet, "/v1/jobs?workspace="+r.ws, nil)
	// The test server has no file watcher, so write the schedule row here.
	for _, v := range page["jobs"].([]any) {
		if row := v.(map[string]any); row["name"] == "ops/daily" {
			if _, err := r.st.DB().Exec(`INSERT INTO schedules (workspace_id,job_id,idx,spec,timezone,updated_at) VALUES (?,?,0,'0 9 * * *','Europe/Berlin','')`, r.ws, row["id"]); err != nil {
				t.Fatal(err)
			}
		}
	}
	_, page = r.call(t, nil, http.MethodGet, "/v1/jobs?workspace="+r.ws, nil)
	got := map[string]string{}
	for _, v := range page["jobs"].([]any) {
		row := v.(map[string]any)
		raw, _ := json.Marshal(row["schedules"])
		got[row["name"].(string)] = string(raw)
	}
	want := map[string]string{"ops/daily": `[{"spec":"0 9 * * *","timezone":"Europe/Berlin"}]`, "ops/off": "[]", "finance/books": "[]"}
	if !maps.Equal(got, want) {
		t.Errorf("schedules %v, want %v", got, want)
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
