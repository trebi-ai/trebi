package api_test

import (
	"bytes"
	"encoding/json"
	"io"
	"net/http"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/trebi-ai/trebi/internal/api"
	"github.com/trebi-ai/trebi/internal/runs"
	"github.com/trebi-ai/trebi/internal/store"
	"github.com/trebi-ai/trebi/internal/tools"
)

func insertAgentCaller(t *testing.T, st *store.Store, wsID, agent, token, status string) {
	t.Helper()
	now := time.Now().UTC().Format(time.RFC3339Nano)
	_, err := st.DB().Exec(`INSERT INTO runs
		(id,workspace_id,job_id,kind,status,trace_id,started_at,updated_at,actor_token_hash)
		VALUES (?,?,?,?,?,?,?,?,?)`,
		"run-"+agent+"-"+status, wsID, indexedJobID(t, st, wsID, agent), "agent", status, "trace", now, now,
		runs.HashActorToken(token))
	if err != nil {
		t.Fatal(err)
	}
}

func doScoped(t *testing.T, method, path, token string, body any) (int, map[string]any) {
	t.Helper()
	var reader io.Reader
	if token == "" {
		code, out, _ := doJSON(t, method, path, body)
		return code, out
	}
	if body != nil {
		b, _ := json.Marshal(body)
		reader = bytes.NewReader(b)
	}
	req, _ := http.NewRequest(method, path, reader)
	if body != nil {
		req.Header.Set("Content-Type", "application/json")
	}
	req.Header.Set("X-Trebi-Run-Token", token)
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	defer resp.Body.Close()
	raw, _ := io.ReadAll(resp.Body)
	var out map[string]any
	_ = json.Unmarshal(raw, &out)
	return resp.StatusCode, out
}

func TestAgentRunTokenScopesWrites(t *testing.T) {
	_, base, dir := startAPI(t)
	st := mustOpenStore(t, filepath.Join(dir, "trebi.db"))
	wsDir := t.TempDir()
	writeAgentFixture(t, wsDir)
	if err := os.WriteFile(filepath.Join(wsDir, "TREBI.md"), []byte("---\nharness: fake\n---\n\nAssist.\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	// A second agent proves ownership, not agent-kind membership, is checked.
	if err := os.MkdirAll(filepath.Join(wsDir, "agents", "beta"), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(wsDir, "agents", "beta", "AGENT.md"), []byte("---\ndescription: Test agent.\n---\n\nBeta.\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	wsID := addWorkspace(t, base, wsDir, "scoped")

	live := "live-token-000000000000000000000000"
	dead := "dead-token-000000000000000000000000"
	insertAgentCaller(t, st, wsID, "cmo", live, "running")
	insertAgentCaller(t, st, wsID, "cmo", dead, "failed")

	// Valid token resolves a live actor and allows an owned create.
	code, body := doScoped(t, "POST", base+"/v1/jobs", live, map[string]any{
		"workspace": wsID, "name": "owned", "prompt": "Do owned work.", "agent": "cmo",
	})
	if code != http.StatusCreated {
		t.Fatalf("owned create: %d %v", code, body)
	}
	if _, err := os.Stat(filepath.Join(wsDir, "agents", "cmo", "owned", "JOB.md")); err != nil {
		t.Fatalf("owned job not created: %v", err)
	}

	// A different owner is forbidden.
	code, body = doScoped(t, "POST", base+"/v1/jobs", live, map[string]any{
		"workspace": wsID, "name": "other", "prompt": "No.", "agent": "beta",
	})
	if code != http.StatusForbidden || errCode(body) != "forbidden" {
		t.Fatalf("other owner: %d %v", code, body)
	}

	// The nested owned-job shape routes through the same scope guard. Beta's
	// job belongs to another actor and must be read-only for this run.
	if err := os.MkdirAll(filepath.Join(wsDir, "agents", "beta", "other"), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(wsDir, "agents", "beta", "other", "JOB.md"), []byte("---\nharness: fake\n---\n\nNo.\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	code, body, _ = doJSON(t, "PUT", base+"/v1/workspaces/"+wsID+"/files/agents/beta/other/JOB.md", map[string]any{
		"content": "---\nharness: fake\n---\n\nNo.\n",
	})
	if code != http.StatusOK {
		t.Fatalf("seed nested beta job: %d %v", code, body)
	}
	code, body = doScoped(t, "PUT", base+"/v1/jobs/beta/other/files/NOTE.md?workspace="+wsID, live, map[string]any{"content": "no"})
	if code != http.StatusForbidden || errCode(body) != "forbidden" {
		t.Fatalf("unowned nested file: %d %v", code, body)
	}
	if code != http.StatusForbidden || errCode(body) != "forbidden" {
		t.Fatalf("unowned nested job: %d %v", code, body)
	}

	// Workspace file writes outside the agent folder are forbidden.
	code, body = doScoped(t, "PUT", base+"/v1/workspaces/"+wsID+"/files/outside.txt", live, map[string]any{"content": "no"})
	if code != http.StatusForbidden || errCode(body) != "forbidden" {
		t.Fatalf("outside file: %d %v", code, body)
	}

	// Protected identity/trust/spend keys are human-only.
	code, body = doScoped(t, "PATCH", base+"/v1/workspaces/"+wsID+"/agents/cmo", live,
		map[string]any{"contacts": []string{"ops@example.com"}})
	if code != http.StatusAccepted || body["status"] != "pending" {
		t.Fatalf("protected patch: %d %v", code, body)
	}

	// A terminal token is dead and must be rejected before routing.
	code, body = doScoped(t, "PUT", base+"/v1/workspaces/"+wsID+"/files/outside.txt", dead,
		map[string]any{"content": "no"})
	if code != http.StatusUnauthorized || errCode(body) != "unauthorized" {
		t.Fatalf("dead token: %d %v", code, body)
	}

	// No header is a human call.
	code, _ = doScoped(t, "PUT", base+"/v1/workspaces/"+wsID+"/files/human.txt", "", map[string]any{"content": "ok"})
	if code != http.StatusCreated {
		t.Fatalf("human write: %d", code)
	}
}

func TestAgentEscalationRoutes(t *testing.T) {
	_, base, dir := startAPI(t)
	wsDir := t.TempDir()
	writeAgentFixture(t, wsDir)
	if err := os.WriteFile(filepath.Join(wsDir, "TREBI.md"), []byte("---\nharness: fake\n---\n\nAssist.\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	wsID := addWorkspace(t, base, wsDir, "escalation-ws")
	writeFakeHarness(t, wsDir)
	st := mustOpenStore(t, filepath.Join(dir, "trebi.db"))
	live := "escalate-token-0000000000000000000"
	insertAgentCaller(t, st, wsID, "cmo", live, "running")

	code, body := doScoped(t, "POST", base+"/v1/workspaces/"+wsID+"/agents/cmo/escalate", live, map[string]any{
		"to": "operator", "reason": "credentials expired",
	})
	if code != http.StatusAccepted || body["escalated"] != true {
		t.Fatalf("operator escalate: %d %v", code, body)
	}
	var inbox int
	if err := st.DB().QueryRow(`SELECT COUNT(*) FROM inbox_items WHERE alert_kind='agent_escalation'`).Scan(&inbox); err != nil {
		t.Fatal(err)
	}
	if inbox != 1 {
		t.Fatalf("agent_escalation items = %d", inbox)
	}

	code, body = doScoped(t, "POST", base+"/v1/workspaces/"+wsID+"/agents/cmo/escalate", live, map[string]any{
		"to": "assistant", "reason": "need a human decision",
	})
	if code != http.StatusAccepted || body["to"] != "assistant" {
		t.Fatalf("assistant escalate: %d %v", code, body)
	}
	var operator string
	var channel string
	if err := st.DB().QueryRow(`SELECT operator_id, origin_channel FROM conversations ORDER BY id DESC LIMIT 1`).Scan(&operator, &channel); err != nil {
		t.Fatal(err)
	}
	if operator != "" || channel != "agent" {
		t.Fatalf("assistant escalation conversation operator=%q channel=%q", operator, channel)
	}
}

func TestScopeGateFailsClosed(t *testing.T) {
	_, base, dir := startAPI(t)
	wsDir := t.TempDir()
	writeAgentFixture(t, wsDir)
	wsID := addWorkspace(t, base, wsDir, "scope-gate")
	st := mustOpenStore(t, filepath.Join(dir, "trebi.db"))
	live := "gate-token-000000000000000000000"
	insertAgentCaller(t, st, wsID, "cmo", live, "running")

	deny := map[string]any{
		"/v1/inbox/apply":                            map[string]any{"op": "archive", "ids": []string{"01ABC"}},
		"/v1/harnesses/claude":                       map[string]any{"model": "opus"},
		"/v1/config":                                 map[string]any{},
		"/v1/connectors":                             map[string]any{"name": "mail", "type": "imap"},
		"/v1/runs/01ABC/approve":                     map[string]any{"decision": "approve"},
		"/v1/queue/cancel":                           map[string]any{"ids": []string{"01ABC"}},
		"/v1/workspaces/" + wsID + "/assistant/wake": map[string]any{},
		"/v1/workspaces/" + wsID:                     map[string]any{"name": "renamed"},
		"/v1/artifacts/art_x/access/decide":          map[string]any{"decision": "allow"},
		"/v1/artifacts/art_x/bridge":                 map[string]any{"cap": "x"},
		"/v1/artifacts/art_x/bridge/confirm":         map[string]any{"cap": "x", "confirm_id": "cf_x", "decision": "once"},
		"/v1/artifacts/art_x/schedule":               map[string]any{"schedule": "@every 1h"},
		"/v1/email/messages/01ABC/release":           map[string]any{"scope": "sender"},
		"/v1/email/messages/01ABC/ignore":            map[string]any{},
		"/v1/decisions/dec_1/feedback":               map[string]any{"value": "agree"},
		"/v1/decisions/test":                         map[string]any{"kind": "email.reply_risk", "text": "hi"},
	}
	for path := range deny {
		code, body := doScoped(t, "POST", base+path, live, deny[path])
		if path == "/v1/config" {
			// PATCH is the mutating method for config.
			code, body = doScoped(t, "PATCH", base+path, live, deny[path])
		}
		if path == "/v1/harnesses/claude" {
			code, body = doScoped(t, "PATCH", base+path, live, deny[path])
		}
		if path == "/v1/artifacts/art_x/schedule" {
			code, body = doScoped(t, "PUT", base+path, live, deny[path])
		}
		if code != http.StatusForbidden || errCode(body) != "forbidden" {
			t.Fatalf("%s: %d %v", path, code, body)
		}
	}
}

// TestScopeGateAllowsQuestions lets a run reach the question handlers, which
// limit it to the questions of its family.
func TestScopeGateAllowsQuestions(t *testing.T) {
	_, base, dir := startAPI(t)
	wsDir := t.TempDir()
	writeAgentFixture(t, wsDir)
	wsID := addWorkspace(t, base, wsDir, "scope-questions")
	st := mustOpenStore(t, filepath.Join(dir, "trebi.db"))
	live := "question-token-00000000000000000"
	insertAgentCaller(t, st, wsID, "cmo", live, "running")
	for _, path := range []string{"/v1/questions", "/v1/questions/qs_x/answer", "/v1/questions/qs_x/close", "/v1/questions/qs_x/remind"} {
		code, body := doScoped(t, "POST", base+path, live, map[string]any{"text": "x"})
		if code == http.StatusForbidden {
			t.Fatalf("%s: %d %v", path, code, body)
		}
	}
}

// TestAgentRunTokenMemoryAndValidate lets an agent write its own ledger and
// the ledgers of its owned jobs, and validate jobs. Another agent's ledger
// stays forbidden.
func TestAgentRunTokenMemoryAndValidate(t *testing.T) {
	_, base, dir := startAPI(t)
	wsDir := t.TempDir()
	writeAgentFixture(t, wsDir)
	if err := os.MkdirAll(filepath.Join(wsDir, "agents", "beta"), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(wsDir, "agents", "beta", "AGENT.md"), []byte("---\ndescription: Beta.\n---\n\nBeta.\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	wsID := addWorkspace(t, base, wsDir, "scope-memory")
	st := mustOpenStore(t, filepath.Join(dir, "trebi.db"))
	live := "memory-token-0000000000000000000"
	insertAgentCaller(t, st, wsID, "cmo", live, "running")

	agent := base + "/v1/workspaces/" + wsID + "/agents/"
	owned := base + "/v1/jobs/cmo/duty"
	cases := []struct {
		method, path string
		body         any
		want         int
	}{
		{"POST", agent + "cmo/memory/lessons", map[string]any{"text": "own lesson"}, http.StatusCreated},
		{"POST", agent + "cmo/memory/validate", map[string]any{}, http.StatusOK},
		{"PUT", agent + "cmo/memory/context", map[string]any{"body": "Own context."}, http.StatusOK},
		{"POST", owned + "/memory/lessons?workspace=" + wsID, map[string]any{"text": "job lesson"}, http.StatusCreated},
		{"POST", owned + "/validate?workspace=" + wsID, nil, http.StatusOK},
		{"POST", base + "/v1/jobs/validate", map[string]any{"content": "---\nharness: fake\n---\n\nCheck.\n"}, http.StatusOK},
		{"POST", agent + "beta/memory/lessons", map[string]any{"text": "no"}, http.StatusForbidden},
	}
	for _, c := range cases {
		code, body := doScoped(t, c.method, c.path, live, c.body)
		if code != c.want {
			t.Fatalf("%s %s: %d %v, want %d", c.method, c.path, code, body, c.want)
		}
	}
	data, err := os.ReadFile(filepath.Join(wsDir, "agents", "cmo", "duty", "MEMORY.md"))
	if err != nil || !strings.Contains(string(data), "job lesson") {
		t.Fatalf("owned job ledger: %v %q", err, data)
	}
}

func TestAgentHookAcceptsRunIDQueryWithToken(t *testing.T) {
	_, base, dir := startAPI(t)
	st := mustOpenStore(t, filepath.Join(dir, "trebi.db"))
	wsDir := t.TempDir()
	writeAgentFixture(t, wsDir)
	wsID := addWorkspace(t, base, wsDir, "hook")
	token := "hook-token-000000000000000000000000"
	insertAgentCaller(t, st, wsID, "cmo", token, "running")
	runID := "run-cmo-running"

	// `trebi agent-hook` sends the run ID as a query and the token as a header.
	if code, body := doScoped(t, "POST", base+"/v1/agent-hook/running?run_id="+runID, token, map[string]any{"payload": "{}"}); code != http.StatusOK {
		t.Fatalf("own hook: %d %v", code, body)
	}
	if code, body := doScoped(t, "POST", base+"/v1/agent-hook/running?run_id=other", token, map[string]any{"payload": "{}"}); code != http.StatusForbidden {
		t.Fatalf("other hook: %d %v", code, body)
	}
}

func TestRunTokenReadsByAudience(t *testing.T) {
	a := newAudienceFixture(t)
	ws := "?workspace=" + a.ws
	larcoRuns := a.listIDs(t, a.larco, "/v1/runs"+ws)
	if slices.Contains(larcoRuns, a.emmaRun) || !slices.Contains(larcoRuns, a.larcoRun) {
		t.Fatalf("Larco runs %v", larcoRuns)
	}
	for _, sub := range []string{"", "/transcript", "/chapters", "/turns", "/timeline", "/log"} {
		// The audience gate answers, not a missing file.
		if code, m := a.get(t, a.larco, "/v1/runs/"+a.emmaRun+sub); code != http.StatusNotFound || errMessage(m) != "run not found" {
			t.Errorf("Larco reads Emma's run%s: %d %v", sub, code, m)
		}
	}
	if ids := a.listIDs(t, a.larco, "/v1/conversations"+ws); slices.Contains(ids, "cdm") || !slices.Contains(ids, a.larcoGrp) {
		t.Fatalf("Larco conversations %v", ids)
	}
	for _, p := range []string{"/v1/conversations/cdm", "/v1/conversations/cdm/messages", "/v1/events/e1"} {
		if code, m := a.get(t, a.larco, p); code != http.StatusNotFound {
			t.Errorf("Larco reads %s: %d %v", p, code, m)
		}
	}
	if ids := a.listIDs(t, a.larco, "/v1/events"); slices.Contains(ids, "e1") || !slices.Contains(ids, "e3") || !slices.Contains(ids, "e2") {
		t.Fatalf("Larco events %v", ids)
	}
	// Fritz is in Larco Finance, so his direct-chat run reads its rows.
	if code, m := a.get(t, a.fritz, "/v1/runs/"+a.larcoRun); code != http.StatusOK {
		t.Fatalf("Fritz reads the group run: %d %v", code, m)
	}
	if ids := a.listIDs(t, a.fritz, "/v1/conversations/"+a.larcoGrp+"/messages"); !slices.Equal(ids, []string{"m2"}) {
		t.Fatalf("Fritz reads the group messages: %v", ids)
	}
	if ids := a.listIDs(t, a.fritz, "/v1/events"); slices.Contains(ids, "e1") || !slices.Contains(ids, "e3") {
		t.Fatalf("Fritz events %v", ids)
	}
	// A person reads all.
	if code, m := a.get(t, "", "/v1/runs/"+a.emmaRun); code != http.StatusOK {
		t.Fatalf("person reads Emma's run: %d %v", code, m)
	}
	if ids := a.listIDs(t, "", "/v1/conversations/cdm/messages"); !slices.Equal(ids, []string{"m1"}) {
		t.Fatalf("person reads Emma's messages: %v", ids)
	}
	// Dan joins Larco Finance. The run reads with the new viewer, which its
	// own rows do not cover, but a run always reads itself.
	execAll(t, a.e.st,
		`INSERT INTO audiences (id, instance, room, members, created_at) VALUES
			('aud_lf2', '`+a.inst+`', 'lf', '`+a.inst+`:11@lid`+"\n"+a.inst+`:33@lid`+"\n"+a.inst+`:44@lid', 't')`,
		`UPDATE runs SET viewer_id = 'aud_lf2' WHERE id = 'run-larco'`)
	if code, m := a.get(t, a.larco, "/v1/runs/"+a.larcoRun); code != http.StatusOK {
		t.Fatalf("the run reads itself: %d %v", code, m)
	}
	if ids := a.listIDs(t, a.larco, "/v1/runs"+ws); !slices.Equal(ids, []string{a.larcoRun}) {
		t.Fatalf("Larco runs after a join %v", ids)
	}
}

func TestRunTokenReadsSharedRoom(t *testing.T) {
	a := newAudienceFixture(t)
	if code, m := a.get(t, a.larco, "/v1/runs/"+a.emmaRun); code != http.StatusNotFound {
		t.Fatalf("before the share: %d %v", code, m)
	}
	share := "/v1/workspaces/" + a.ws + "/rooms/chat/22@lid?confirm=1"
	if code, m := a.e.do(t, http.MethodPatch, share, map[string]any{"shared": true}); code != http.StatusOK {
		t.Fatalf("share: %d %v", code, m)
	}
	for _, p := range []string{"/v1/runs/" + a.emmaRun, "/v1/conversations/cdm", "/v1/events/e1"} {
		if code, m := a.get(t, a.larco, p); code != http.StatusOK {
			t.Errorf("after the share %s: %d %v", p, code, m)
		}
	}
	if ids := a.listIDs(t, a.larco, "/v1/conversations/cdm/messages"); !slices.Equal(ids, []string{"m1"}) {
		t.Fatalf("shared messages %v", ids)
	}
}

func TestQueueAndChainsByAudience(t *testing.T) {
	a := newAudienceFixture(t)
	now := time.Now().UTC().Format(time.RFC3339Nano)
	execAll(t, a.e.st,
		`INSERT INTO event_queue (id, connector, workspace_id, job_id, event_id, status, prompt, created_at, updated_at) VALUES
			('q_emma', 'chat', '`+a.ws+`', 'j', 'e1', 'pending', 'Emma alone', '`+now+`', '`+now+`'),
			('q_group', 'chat', '`+a.ws+`', 'j', 'e3', 'pending', 'the group', '`+now+`', '`+now+`')`,
		`INSERT INTO chains (trace_id, workspace_id, root_kind, root_run_id, status, max_hops, max_turns, created_at, updated_at) VALUES
			('tr_a', '`+a.ws+`', 'run', 'run-emma', 'open', 5, 20, '`+now+`', '`+now+`')`,
		`INSERT INTO chain_hops (id, trace_id, workspace_id, kind, status, depth, path_json, from_kind, from_run_id, text, created_at, updated_at) VALUES
			('hop_emma', 'tr_a', '`+a.ws+`', 'ask', 'queued', 1, '[]', 'run', 'run-emma', 'Emma alone', '`+now+`', '`+now+`'),
			('hop_group', 'tr_a', '`+a.ws+`', 'ask', 'queued', 1, '[]', 'run', 'run-larco', 'the group', '`+now+`', '`+now+`')`,
	)
	ws := "?workspace=" + a.ws
	if ids := a.listIDs(t, a.larco, "/v1/queue"+ws); slices.Contains(ids, "q_emma") || !slices.Contains(ids, "q_group") {
		t.Fatalf("Larco queue %v", ids)
	}
	if ids := a.listIDs(t, "", "/v1/queue"+ws); !slices.Contains(ids, "q_emma") {
		t.Fatalf("person queue %v", ids)
	}
	code, m := a.get(t, a.larco, "/v1/chains/tr_a")
	if code != http.StatusOK {
		t.Fatalf("chain: %d %v", code, m)
	}
	if raw, _ := json.Marshal(m); strings.Contains(string(raw), "hop_emma") || !strings.Contains(string(raw), "hop_group") {
		t.Fatalf("Larco chain %s", raw)
	}
	if code, m := a.get(t, a.larco, "/v1/hops/hop_emma"); code != http.StatusNotFound {
		t.Fatalf("Larco reads Emma's hop: %d %v", code, m)
	}
	if code, m := a.get(t, a.larco, "/v1/hops/hop_group"); code != http.StatusOK {
		t.Fatalf("Larco reads its own hop: %d %v", code, m)
	}
}

// audienceFixture is the rooms fixture with three people and one run in
// each room: Emma's direct chat, Fritz's direct chat, and the group Larco
// Finance of Fritz and Larco.
type audienceFixture struct {
	contactsFixture
	inst                string
	emma, fritz, larco  string // run tokens
	emmaRun, larcoRun   string
	emmaAud, larcoAud   string
	fritzConv, larcoGrp string
}

func newAudienceFixture(t *testing.T) audienceFixture {
	t.Helper()
	f, inst := roomsFixture(t)
	a := audienceFixture{contactsFixture: f, inst: inst, emmaRun: "run-emma", larcoRun: "run-larco",
		emmaAud: "aud_dm", larcoAud: "aud_lf", fritzConv: "cfdm", larcoGrp: "clf"}
	people := []map[string]any{
		{"name": "Emma", "ids": []string{"chat:22@lid"}},
		{"name": "Fritz", "ids": []string{"ops@example.com", "chat:11@lid"}, "role": "admin"},
		{"name": "Larco", "ids": []string{"chat:33@lid"}},
	}
	if code, m := f.e.do(t, http.MethodPatch, "/v1/workspaces/"+f.ws, map[string]any{"people": people}); code != http.StatusOK {
		t.Fatalf("people %d %v", code, m)
	}
	a.emma = f.token(t, a.emmaRun, "job", "asker/digest")
	a.larco = f.token(t, a.larcoRun, "agent", "asker")
	a.fritz = f.token(t, "run-fritz", "agent", "loose")
	execAll(t, f.e.st,
		`INSERT INTO audiences (id, instance, room, members, created_at) VALUES
			('aud_fdm', '`+inst+`', '11@lid', '`+inst+`:11@lid', 't'),
			('aud_lf', '`+inst+`', 'lf', '`+inst+`:11@lid`+"\n"+inst+`:33@lid', 't')`,
		`INSERT INTO conversations (id, workspace_id, key, created_at, updated_at, audience_id) VALUES
			('cfdm', '`+f.ws+`', 'k4', 't', 't', 'aud_fdm'), ('clf', '`+f.ws+`', 'k5', 't', 't', 'aud_lf')`,
		`UPDATE conversations SET audience_id = 'aud_dm' WHERE id = 'cdm'`,
		`INSERT INTO conversation_channels (id, conversation_id, connector, instance, room, created_at) VALUES
			('h4', 'cfdm', 'chat', '`+inst+`', '11@lid', 't'), ('h5', 'clf', 'chat', '`+inst+`', 'lf', 't')`,
		`INSERT INTO conversation_messages (id, conversation_id, role, text, created_at, audience_id) VALUES
			('m1', 'cdm', 'user', 'Emma alone', 't', 'aud_dm'), ('m2', 'clf', 'user', 'the group', 't', 'aud_lf')`,
		`UPDATE events SET audience_id = 'aud_dm' WHERE id = 'e1'`,
		`INSERT INTO events (id, connector, instance, received_at, trace_id, room, raw_json, audience_id) VALUES
			('e3', 'chat', '`+inst+`', '2026-12-02', 't', 'lf', '{}', 'aud_lf')`,
		`UPDATE runs SET conversation_id = 'cdm', audience_id = 'aud_dm', viewer_id = 'aud_dm' WHERE id = 'run-emma'`,
		`UPDATE runs SET conversation_id = 'clf', audience_id = 'aud_lf', viewer_id = 'aud_lf' WHERE id = 'run-larco'`,
		`UPDATE runs SET conversation_id = 'cfdm', audience_id = 'aud_fdm', viewer_id = 'aud_fdm' WHERE id = 'run-fritz'`,
	)
	return a
}

func execAll(t *testing.T, st *store.Store, qs ...string) {
	t.Helper()
	for _, q := range qs {
		if _, err := st.DB().Exec(q); err != nil {
			t.Fatalf("%s: %v", q, err)
		}
	}
}

// get reads path as the caller tok; "" is a person.
func (a audienceFixture) get(t *testing.T, tok, path string) (int, map[string]any) {
	t.Helper()
	return doScoped(t, http.MethodGet, a.e.base+path, tok, nil)
}

// listIDs reads a list route and returns the ids of its rows.
func (a audienceFixture) listIDs(t *testing.T, tok, path string) []string {
	t.Helper()
	code, m := a.get(t, tok, path)
	if code != http.StatusOK {
		t.Fatalf("%s: %d %v", path, code, m)
	}
	var ids []string
	for _, v := range m {
		rows, _ := v.([]any)
		for _, r := range rows {
			if row, ok := r.(map[string]any); ok {
				if id, _ := row["id"].(string); id != "" {
					ids = append(ids, id)
				}
			}
		}
	}
	return ids
}

// viewRig has one workspace with the admin Fritz and the member Emma. The
// agent ops is for Emma by its contacts. The agent finance is not.
type viewRig struct {
	personRig
	ws, ops, finance string
}

func TestPersonOf(t *testing.T) {
	r := startViewRig(t)
	all := []string{"finance", "ops"}
	for _, tc := range []struct {
		name  string
		actor *tools.Actor
		want  []string
	}{
		{"the UI on this machine", nil, all},
		{"an admin phone", phoneOf("Fritz"), all},
		{"a member phone", phoneOf("emma"), []string{"ops"}},
		{"a phone of nobody in the household", phoneOf("Leo"), []string{}},
		{"a linked machine", linkedMachine(), all},
		{"the assistant", &tools.Actor{Kind: "assistant", WorkspaceID: r.ws}, all},
	} {
		code, page := r.as(t, tc.actor, http.MethodGet, "/v1/agents", nil)
		if got := names(page, "agents", "name"); code != http.StatusOK || !slices.Equal(got, tc.want) {
			t.Errorf("%s: %d %v, want %v", tc.name, code, got, tc.want)
		}
	}
	code, health := r.as(t, phoneOf("Emma"), http.MethodGet, "/v1/system/health", nil)
	if f, _ := health["features"].([]any); code != http.StatusOK || !slices.Contains(f, any("person.view")) || !slices.Contains(f, any("apps.relay")) {
		t.Errorf("health %d %v", code, health)
	}
}

func TestAgentVisible(t *testing.T) {
	r := startViewRig(t)
	agent := "/v1/workspaces/" + r.ws + "/agents/"
	for _, tc := range []struct {
		name   string
		actor  *tools.Actor
		method string
		path   string
		want   int
	}{
		{"a member reads an agent of the contacts", phoneOf("Emma"), http.MethodGet, "ops", 200},
		{"a member does not read another agent", phoneOf("Emma"), http.MethodGet, "finance", 404},
		{"nor a sub-route of it", phoneOf("Emma"), http.MethodGet, "finance/conversations", 404},
		{"nor its memory", phoneOf("Emma"), http.MethodGet, "finance/memory", 403},
		{"nor writes to it", phoneOf("Emma"), http.MethodPost, "finance/archive", 403},
		{"a missing agent reads the same", phoneOf("Emma"), http.MethodGet, "nobody", 404},
		{"an admin reads every agent", phoneOf("Fritz"), http.MethodGet, "finance", 200},
		{"the UI reads every agent", nil, http.MethodGet, "finance", 200},
	} {
		if code, m := r.as(t, tc.actor, tc.method, agent+tc.path, nil); code != tc.want {
			t.Errorf("%s: %d %v, want %d", tc.name, code, m, tc.want)
		}
	}
}

// TestRunThreadUse: a run cannot name a thread outside its audience.
func TestRunThreadUse(t *testing.T) {
	a := newAudienceFixture(t)
	for conv, want := range map[string]int{a.fritzConv: http.StatusNotFound, a.larcoGrp: http.StatusOK} {
		code, m := doScoped(t, http.MethodPost, a.e.base+"/v1/runs", a.larco, map[string]any{
			"workspace": a.ws, "job": "asker/digest", "conversation_id": conv, "dry_run": true,
		})
		if code != want {
			t.Errorf("thread %s: %d %v, want %d", conv, code, m, want)
		}
	}
}

func startViewRig(t *testing.T) *viewRig {
	t.Helper()
	r := &viewRig{}
	r.Server, r.base = startTestServerSeeded(t, api.Options{}, func(st *store.Store) { r.st = st })
	dir := t.TempDir()
	writeTestFile(t, filepath.Join(dir, "agents", "ops", "AGENT.md"), "---\ndescription: Ops.\nharness: fake\ncontacts: [emma@y.io]\n---\n\nOps.\n")
	writeAgentFile(t, dir, "finance")
	code, ws := r.as(t, nil, http.MethodPost, "/v1/workspaces", map[string]any{"path": dir, "name": "view", "people": []map[string]any{
		{"name": "Fritz", "ids": []string{"ops@example.com"}, "role": "admin"},
		{"name": "Emma", "ids": []string{"emma@y.io"}},
	}})
	if code != http.StatusCreated {
		t.Fatalf("workspace %d %v", code, ws)
	}
	r.ws, _ = ws["id"].(string)
	for name, id := range map[string]*string{"ops": &r.ops, "finance": &r.finance} {
		code, a := r.as(t, nil, http.MethodGet, "/v1/workspaces/"+r.ws+"/agents/"+name, nil)
		if *id, _ = a["id"].(string); code != http.StatusOK || *id == "" {
			t.Fatalf("agent %s: %d %v", name, code, a)
		}
	}
	return r
}

// names lists a field of the items of a list, sorted.
func names(page map[string]any, list, field string) []string {
	raw, _ := page[list].([]any)
	out := []string{}
	for _, v := range raw {
		m, _ := v.(map[string]any)
		s, _ := m[field].(string)
		out = append(out, s)
	}
	slices.Sort(out)
	return out
}
