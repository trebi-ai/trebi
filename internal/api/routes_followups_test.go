package api_test

import (
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/trebi-ai/trebi/internal/store"
)

func TestFollowUpCreateIn(t *testing.T) {
	base, wsID, _, _ := followUpSetup(t)
	f := addFollowUp(t, base, wsID, map[string]any{"in": "2h", "session": "continue", "if_missed": "skip"})
	if f["state"] != "waiting" || f["agent"] != "ops" || f["workspace"] != "follow-ups" {
		t.Fatalf("row: %v", f)
	}
	due, _ := time.Parse(time.RFC3339Nano, f["due_at"].(string))
	if d := time.Until(due); d < time.Hour || d > 3*time.Hour {
		t.Fatalf("due %s is not about 2h away", due)
	}
	if f["session"] != "continue" || f["if_missed"] != "skip" {
		t.Fatalf("options: %v", f)
	}
}

func TestFollowUpCreateSourceFromActor(t *testing.T) {
	base, wsID, _, st := followUpSetup(t)
	opsTok := "ops-token-00000000000000000000000"
	insertAgentCaller(t, st, wsID, "ops", opsTok, "running")

	// A person cannot forge the trusted source fields.
	f := addFollowUp(t, base, wsID, map[string]any{
		"source": map[string]any{"kind": "agent", "run_id": "fake"},
		"client": map[string]any{"app": "my-app", "session_id": "s1", "folder": "/f"},
	})
	src, _ := f["source"].(map[string]any)
	if src["kind"] != "person" || src["run_id"] != "" || src["app"] != "my-app" {
		t.Fatalf("person source: %v", src)
	}

	code, body := doScoped(t, "POST", base+"/v1/follow-ups", opsTok, map[string]any{
		"workspace": wsID, "agent": "ops", "text": "From the agent run.", "in": "3h",
	})
	if code != http.StatusCreated {
		t.Fatalf("agent add: %d %v", code, body)
	}
	src, _ = body["source"].(map[string]any)
	if src["kind"] != "agent" || src["run_id"] != "run-ops-running" {
		t.Fatalf("agent source: %v", src)
	}

	// An MCP call records source_kind mcp, and app comes from the body.
	cs := mcpSession(t, base)
	pres, text := mcpCall(t, cs, "follow_up", "add", map[string]any{
		"agent": "ops", "workspace": wsID, "text": "From MCP.", "in": "4h",
		"client_app": "claude-code", "client_session": "7f3c2a", "client_folder": "/path",
	})
	if pres.IsError {
		t.Fatalf("mcp add: %s", text)
	}
	code, list, _ := doJSON(t, "GET", base+"/v1/follow-ups?workspace="+wsID, nil)
	if code != http.StatusOK {
		t.Fatalf("list: %d %v", code, list)
	}
	found := false
	for _, raw := range list["follow_ups"].([]any) {
		row := raw.(map[string]any)
		if row["text"] != "From MCP." {
			continue
		}
		found = true
		msrc := row["source"].(map[string]any)
		if msrc["kind"] != "mcp" || msrc["app"] != "claude-code" || msrc["session"] != "7f3c2a" || msrc["folder"] != "/path" {
			t.Fatalf("mcp source: %v", msrc)
		}
	}
	if !found {
		t.Fatal("MCP follow-up not in the list")
	}
}

func TestFollowUpAgentSelfAndTeam(t *testing.T) {
	base, wsID, _, st := followUpSetup(t)
	opsTok := "ops-token-00000000000000000000000"
	insertAgentCaller(t, st, wsID, "ops", opsTok, "running")

	for _, tc := range []struct {
		agent string
		code  int
	}{
		{"ops", http.StatusCreated},
		{"legal", http.StatusCreated},
		{"cfo", http.StatusForbidden},
	} {
		code, body := doScoped(t, "POST", base+"/v1/follow-ups", opsTok, map[string]any{
			"workspace": wsID, "agent": tc.agent, "text": "For " + tc.agent + ".", "in": "1h",
		})
		if code != tc.code {
			t.Fatalf("agent %s: %d %v", tc.agent, code, body)
		}
	}
}

func TestFollowUpJobTokenRefused(t *testing.T) {
	base, wsID, _, st := followUpSetup(t)
	jobTok := "job-token-00000000000000000000000"
	insertRunCaller(t, st, wsID, "ceo/plain", "job", jobTok)
	code, body := doScoped(t, "POST", base+"/v1/follow-ups", jobTok, map[string]any{
		"workspace": wsID, "agent": "ops", "text": "No.", "in": "1h",
	})
	if code != http.StatusForbidden || errCode(body) != "forbidden" {
		t.Fatalf("job token: %d %v", code, body)
	}
}

func TestFollowUpAgentEditsOnlyOwn(t *testing.T) {
	base, wsID, _, st := followUpSetup(t)
	opsTok := "ops-token-00000000000000000000000"
	insertAgentCaller(t, st, wsID, "ops", opsTok, "running")
	other := addFollowUp(t, base, wsID, map[string]any{"agent": "legal", "workspace": wsID})
	id := other["id"].(string)
	code, body := doScoped(t, "PATCH", base+"/v1/follow-ups/"+id, opsTok, map[string]any{"text": "Hijack."})
	if code != http.StatusForbidden || errCode(body) != "forbidden" {
		t.Fatalf("agent edit other: %d %v", code, body)
	}
	code, body = doScoped(t, "POST", base+"/v1/follow-ups/"+id+"/cancel", opsTok, nil)
	if code != http.StatusForbidden || errCode(body) != "forbidden" {
		t.Fatalf("agent cancel other: %d %v", code, body)
	}
	_, made := doScoped(t, "POST", base+"/v1/follow-ups", opsTok, map[string]any{
		"workspace": wsID, "agent": "legal", "text": "Ops made this.", "in": "2h",
	})
	ownID := made["id"].(string)
	code, body = doScoped(t, "PATCH", base+"/v1/follow-ups/"+ownID, opsTok, map[string]any{"text": "Changed by ops."})
	if code != http.StatusOK {
		t.Fatalf("agent edit own-made: %d %v", code, body)
	}
}

func TestFollowUpRunNow(t *testing.T) {
	base, wsID, _, st := followUpSetup(t)
	f := addFollowUp(t, base, wsID, map[string]any{"text": "Run this now."})
	id := f["id"].(string)
	code, body, _ := doJSON(t, "POST", base+"/v1/follow-ups/"+id+"/run", nil)
	if code != http.StatusCreated {
		t.Fatalf("run now: %d %v", code, body)
	}
	fu := followUpRow(t, base, id)
	if fu["state"] != "done" || fu["close_reason"] != "run_now" || fu["run_id"] == "" {
		t.Fatalf("after run: %v", fu)
	}
	run, _ := body["run"].(map[string]any)
	if run["reason"] != "follow_up" || run["follow_up_id"] != id {
		t.Fatalf("run: %v", run)
	}

	// A busy agent makes the run wait in the queue and answers 202.
	f2 := addFollowUp(t, base, wsID, map[string]any{"text": "Wait in the queue."})
	id2 := f2["id"].(string)
	now := time.Now().UTC().Format(time.RFC3339Nano)
	if _, err := st.DB().Exec(`INSERT INTO runs (id,workspace_id,job_id,kind,status,trace_id,started_at,updated_at)
		VALUES ('busy-run',?,?,'agent','running','trace',?,?)`,
		wsID, indexedJobID(t, st, wsID, "ops"), now, now); err != nil {
		t.Fatal(err)
	}
	code, body, _ = doJSON(t, "POST", base+"/v1/follow-ups/"+id2+"/run", nil)
	if code != http.StatusAccepted || body["queue_id"] == nil || body["queue_id"] == "" {
		t.Fatalf("busy run now: %d %v", code, body)
	}
	fu = followUpRow(t, base, id2)
	if fu["state"] != "done" || fu["queue_id"] == "" || fu["close_reason"] != "run_now" {
		t.Fatalf("queued row: %v", fu)
	}
}

func TestFollowUpMakeJob(t *testing.T) {
	base, wsID, dir, _ := followUpSetup(t)
	setUserTimeZone(t, dir, "UTC")
	text := "Check the release status soon."
	f := addFollowUp(t, base, wsID, map[string]any{"text": text, "workspace": wsID})
	id := f["id"].(string)
	code, body, _ := doJSON(t, "POST", base+"/v1/follow-ups/"+id+"/make-job", map[string]any{"every": "mon 09:00"})
	if code != http.StatusCreated {
		t.Fatalf("make job: %d %v", code, body)
	}
	job, _ := body["job"].(map[string]any)
	name, _ := job["name"].(string)
	if name != "ops/check-the-release-status" {
		t.Fatalf("job name = %q", name)
	}
	path, _ := job["path"].(string)
	md, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	s := string(md)
	if !strings.Contains(s, text) || !strings.Contains(s, "cron: 0 9 * * 1") {
		t.Fatalf("JOB.md:\n%s", s)
	}
	fu := followUpRow(t, base, id)
	if fu["state"] != "done" || fu["close_reason"] != "made_job" || fu["job_id"] == "" {
		t.Fatalf("follow-up after make-job: %v", fu)
	}

	// A second make-job of the same text gets a number suffix.
	f2 := addFollowUp(t, base, wsID, map[string]any{"text": text, "workspace": wsID})
	code, body, _ = doJSON(t, "POST", base+"/v1/follow-ups/"+f2["id"].(string)+"/make-job", map[string]any{"every": "mon 09:00"})
	if code != http.StatusCreated {
		t.Fatalf("second make job: %d %v", code, body)
	}
	job2, _ := body["job"].(map[string]any)
	if job2["name"] != "ops/check-the-release-status-2" {
		t.Fatalf("clash name = %v", job2["name"])
	}
}

func setUserTimeZone(t *testing.T, dir, zone string) {
	t.Helper()
	body := "user:\n  timezone: " + zone + "\n"
	if err := os.WriteFile(filepath.Join(dir, "config.yaml"), []byte(body), 0o644); err != nil {
		t.Fatal(err)
	}
}

func followUpSetup(t *testing.T) (base, wsID, dir string, st *store.Store) {
	t.Helper()
	_, base, dir = startAPI(t)
	wsDir := t.TempDir()
	writeTeamFixture(t, wsDir)
	writeFiles(t, map[string]string{
		filepath.Join(wsDir, "agents", "ceo", "plain", "JOB.md"): "---\nharness: fake\n---\n\nDo it.\n",
	})
	wsID = addWorkspace(t, base, wsDir, "follow-ups")
	st = mustOpenStore(t, filepath.Join(dir, "trebi.db"))
	return base, wsID, dir, st
}

func addFollowUp(t *testing.T, base, wsID string, extra map[string]any) map[string]any {
	t.Helper()
	body := map[string]any{"workspace": wsID, "agent": "ops", "text": "Check the release.", "in": "1w"}
	for k, v := range extra {
		body[k] = v
	}
	code, out, _ := doJSON(t, "POST", base+"/v1/follow-ups", body)
	if code != http.StatusCreated {
		t.Fatalf("add follow-up: %d %v", code, out)
	}
	return out
}

func followUpRow(t *testing.T, base, id string) map[string]any {
	t.Helper()
	code, out, _ := doJSON(t, "GET", base+"/v1/follow-ups/"+id, nil)
	if code != http.StatusOK {
		t.Fatalf("get follow-up: %d %v", code, out)
	}
	return out
}
