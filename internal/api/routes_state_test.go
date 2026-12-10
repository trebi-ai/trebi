package api_test

import (
	"net/http"
	"net/url"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

func TestStateRoutes(t *testing.T) {
	_, base, dir := startAPI(t)
	st := mustOpenStore(t, filepath.Join(dir, "trebi.db"))
	wsDir := t.TempDir()
	writeAgentFixture(t, wsDir)
	files := map[string]string{
		filepath.Join(wsDir, "agents", "beta", "AGENT.md"): "---\ndescription: Test agent.\n---\n\nBeta.\n",
		filepath.Join(wsDir, "agents", "ops", "digest", "JOB.md"): "---\nharness: fake\nstate:\n  topics:\n    schema:\n      type: object\n" +
			"      properties:\n        topic: {enum: [alz, bone]}\n---\n\nDigest.\n",
	}
	for path, md := range files {
		if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(path, []byte(md), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	wsID := addWorkspace(t, base, wsDir, "stated")
	token := "state-token-00000000000000000000000"
	insertAgentCaller(t, st, wsID, "cmo", token, "running")
	beta := indexedJobID(t, st, wsID, "beta")
	row := map[string]any{"rows": []map[string]any{{"key": "doi:10/1", "value": map[string]any{"n": 1}}}}

	// A run writes its own state through self, with no confirm.
	code, body := doScoped(t, "POST", base+"/v1/state/self/seen/rows", token, row)
	if code != http.StatusOK || body["inserted"] != float64(1) {
		t.Fatalf("self put: %d %v", code, body)
	}
	code, body = doScoped(t, "POST", base+"/v1/state/self/seen/delete", token, map[string]any{"keys": []string{"doi:10/1"}})
	if code != http.StatusOK || body["deleted"] != float64(1) {
		t.Fatalf("self delete in run: %d %v", code, body)
	}

	// A data field at the top of a row names the fix.
	flat := map[string]any{"rows": []map[string]any{{"key": "run", "last_run_at": "2026-10-12"}}}
	code, body = doScoped(t, "POST", base+"/v1/state/self/seen/rows", token, flat)
	msg, _ := body["error"].(map[string]any)["message"].(string)
	if code != http.StatusBadRequest || !strings.Contains(msg, `"last_run_at" is not a row field`) || !strings.Contains(msg, "Put the data in value") {
		t.Fatalf("flat row: %d %v", code, body)
	}

	// self needs a run.
	code, body = doScoped(t, "GET", base+"/v1/state/self", "", nil)
	if code != http.StatusBadRequest || errCode(body) != "validation" {
		t.Fatalf("self with no run: %d %v", code, body)
	}

	// A run cannot touch the state of another owner.
	code, body = doScoped(t, "POST", base+"/v1/state/"+beta+"/seen/query", token, map[string]any{})
	if code != http.StatusForbidden || errCode(body) != "state_scope" {
		t.Fatalf("other owner: %d %v", code, body)
	}

	// An agent run uses the state of a job that it owns, by name or ID.
	duty := indexedJobID(t, st, wsID, "cmo/duty")
	code, body = doScoped(t, "POST", base+"/v1/state/"+url.PathEscape("cmo/duty")+"/seen/rows?workspace="+wsID, token, row)
	if code != http.StatusOK || body["inserted"] != float64(1) {
		t.Fatalf("owned job put: %d %v", code, body)
	}
	code, body = doScoped(t, "GET", base+"/v1/state/"+duty, token, nil)
	if code != http.StatusOK || body["rows"] != float64(1) {
		t.Fatalf("owned job summary: %d %v", code, body)
	}

	// A job run cannot write the state of its agent.
	dutyToken := "duty-token-0000000000000000000000000"
	insertRunCaller(t, st, wsID, "cmo/duty", "job", dutyToken)
	code, body = doScoped(t, "POST", base+"/v1/state/cmo/seen/rows?workspace="+wsID, dutyToken, row)
	if code != http.StatusForbidden || errCode(body) != "state_scope" {
		t.Fatalf("job to agent: %d %v", code, body)
	}

	// A bad batch writes nothing and names each row.
	bad := map[string]any{"rows": []map[string]any{
		{"key": "a", "value": map[string]any{"topic": "alz"}},
		{"key": "b", "value": map[string]any{"topic": "hairloss"}},
	}}
	code, body = doScoped(t, "POST", base+"/v1/state/ops%2Fdigest/topics/rows?workspace="+wsID, "", bad)
	if code != http.StatusUnprocessableEntity || errCode(body) != "state_invalid" {
		t.Fatalf("bad batch: %d %v", code, body)
	}
	details, _ := body["error"].(map[string]any)["details"].(map[string]any)
	rows, _ := details["errors"].([]any)
	if len(rows) != 1 {
		t.Fatalf("errors %v", rows)
	}
	first, _ := rows[0].(map[string]any)
	if first["line"] != float64(2) || first["path"] != "value.topic" || first["msg"] == "" {
		t.Fatalf("errors %v", rows)
	}
	code, body = doScoped(t, "POST", base+"/v1/state/ops%2Fdigest/topics/rows?workspace="+wsID, "", map[string]any{"rows": bad["rows"].([]map[string]any)[:1]})
	if code != http.StatusOK {
		t.Fatalf("good batch: %d %v", code, body)
	}

	// Outside a run, a delete needs confirm.
	code, body = doScoped(t, "POST", base+"/v1/state/ops%2Fdigest/topics/delete?workspace="+wsID, "", map[string]any{"keys": []string{"a"}})
	if code != http.StatusBadRequest {
		t.Fatalf("delete with no confirm: %d %v", code, body)
	}
	if d, _ := body["error"].(map[string]any)["details"].(map[string]any); d["confirm_required"] == nil {
		t.Fatalf("no confirm_required: %v", body)
	}
	code, body = doScoped(t, "POST", base+"/v1/state/ops%2Fdigest/topics/delete?confirm=1&workspace="+wsID, "", map[string]any{"keys": []string{"a"}})
	if code != http.StatusOK || body["deleted"] != float64(1) {
		t.Fatalf("delete with confirm: %d %v", code, body)
	}

	// A bare agent name resolves to the agent; the old prefix does not.
	code, body = doScoped(t, "GET", base+"/v1/state/cmo?workspace="+wsID, "", nil)
	if code != http.StatusOK || body["owner_name"] != "cmo" || body["kind"] != "agent" {
		t.Fatalf("summary: %d %v", code, body)
	}
	if code, body = doScoped(t, "GET", base+"/v1/state/agents%2Fcmo?workspace="+wsID, "", nil); code != http.StatusNotFound {
		t.Fatalf("old prefix: %d %v want 404", code, body)
	}

	frames := collectBus(t, base, "state.changed", time.Second)
	if n := countTopic(frames, "state.changed"); n != 5 {
		t.Fatalf("state.changed frames = %d, want 5", n)
	}
}

// TestStateFamilyRead covers the family read: a job run reads the state of
// its owner agent and of the other jobs of that agent, and writes only its own.
func TestStateFamilyRead(t *testing.T) {
	_, base, dir := startAPI(t)
	st := mustOpenStore(t, filepath.Join(dir, "trebi.db"))
	wsDir := t.TempDir()
	writeAgentFixture(t, wsDir)
	writeFiles(t, map[string]string{
		filepath.Join(wsDir, "agents", "cmo", "leads", "JOB.md"): "---\nharness: fake\n---\n\nFind leads.\n",
	})
	wsID := addWorkspace(t, base, wsDir, "family")
	row := map[string]any{"rows": []map[string]any{{"key": "k1", "value": map[string]any{"n": 1}}}}
	for _, owner := range []string{"cmo", "cmo/leads", "ops/alpha"} {
		code, body := doScoped(t, "POST", base+"/v1/state/"+url.PathEscape(owner)+"/seen/rows?workspace="+wsID, "", row)
		if code != http.StatusOK {
			t.Fatalf("seed %s: %d %v", owner, code, body)
		}
	}
	token := "family-token-00000000000000000000000"
	insertRunCaller(t, st, wsID, "cmo/duty", "job", token)
	get := map[string]any{"keys": []string{"k1"}}

	for _, owner := range []string{"cmo", "cmo/leads"} {
		code, body := doScoped(t, "POST", base+"/v1/state/"+url.PathEscape(owner)+"/seen/get?workspace="+wsID, token, get)
		if rows, _ := body["rows"].([]any); code != http.StatusOK || len(rows) != 1 {
			t.Fatalf("read %s: %d %v", owner, code, body)
		}
	}
	code, body := doScoped(t, "GET", base+"/v1/state/"+indexedJobID(t, st, wsID, "cmo"), token, nil)
	if code != http.StatusOK || body["rows"] != float64(1) {
		t.Fatalf("agent summary: %d %v", code, body)
	}

	code, body = doScoped(t, "POST", base+"/v1/state/ops%2Falpha/seen/query?workspace="+wsID, token, map[string]any{})
	if code != http.StatusForbidden || errCode(body) != "state_scope" {
		t.Fatalf("job of another agent: %d %v", code, body)
	}
	for _, owner := range []string{"cmo", "cmo/leads"} {
		code, body = doScoped(t, "POST", base+"/v1/state/"+url.PathEscape(owner)+"/seen/rows?workspace="+wsID, token, row)
		if code != http.StatusForbidden || errCode(body) != "state_scope" {
			t.Fatalf("write %s: %d %v", owner, code, body)
		}
	}
	code, body = doScoped(t, "POST", base+"/v1/state/cmo/seen/delete?workspace="+wsID, token, get)
	if code != http.StatusForbidden || errCode(body) != "state_scope" {
		t.Fatalf("delete agent: %d %v", code, body)
	}
}
