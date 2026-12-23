package api_test

import (
	"bytes"
	"encoding/json"
	"fmt"
	"net/http"
	"net/url"
	"slices"
	"strings"
	"time"

	"os"
	"path/filepath"
	"sync"
	"testing"

	"github.com/oklog/ulid/v2"

	"github.com/trebi-ai/trebi/internal/api"
	"github.com/trebi-ai/trebi/internal/assistant"
	"github.com/trebi-ai/trebi/internal/conversations"
	"github.com/trebi-ai/trebi/internal/home"
	"github.com/trebi-ai/trebi/internal/storetest"
	"github.com/trebi-ai/trebi/internal/tools"
	"github.com/trebi-ai/trebi/internal/waittest"
)

// writeAssistant pins the fake harness in the workspace trebi.yaml, so a
// prompt resolves without machine probes.
func writeAssistant(t *testing.T, wsDir string) {
	t.Helper()
	if err := os.WriteFile(filepath.Join(wsDir, "trebi.yaml"), []byte("assistant:\n  harness: fake\n"), 0o644); err != nil {
		t.Fatal(err)
	}
}

// TestConversationSendPromptsSession covers the F.2 send path: the reply
// delivery is "prompted", the session row fills in, and one assistant row
// lands in the message log.
func TestConversationSendPromptsSession(t *testing.T) {
	s, base := startTestServer(t)
	wsDir := t.TempDir()
	wsID := addWorkspace(t, base, wsDir, "prompt-ws")
	writeAssistant(t, wsDir)
	code, conv, _ := doJSON(t, "POST", base+"/v1/conversations", map[string]any{
		"workspace": wsID, "origin_channel": "cli",
	})
	if code != 201 {
		t.Fatalf("create %d %v", code, conv)
	}
	id, _ := conv["id"].(string)

	code, sent, _ := doJSON(t, "POST", base+"/v1/conversations/"+id+"/messages", map[string]any{
		"text": "hi", "connector": "cli", "room": wsID,
	})
	if code != 201 {
		t.Fatalf("send %d %v", code, sent)
	}
	if sent["delivery"] != "prompted" {
		t.Fatalf("delivery %v", sent)
	}
	if sent["status"] != assistant.StatusRunning && sent["status"] != assistant.StatusIdle {
		t.Fatalf("status %v", sent["status"])
	}

	waittest.Until(t, "session idle", func() bool {
		code, c, _ := doJSON(t, "GET", base+"/v1/conversations/"+id, nil)
		if code != 200 {
			return false
		}
		sess, _ := c["session"].(map[string]any)
		return sess != nil && sess["status"] == assistant.StatusClosed
	})

	code, body, _ := doJSON(t, "GET", base+"/v1/conversations/"+id+"/messages?limit=10", nil)
	if code != 200 {
		t.Fatalf("messages %d %v", code, body)
	}
	msgs, _ := body["messages"].([]any)
	var roles []string
	for _, m := range msgs {
		roles = append(roles, fmt.Sprint(m.(map[string]any)["role"]))
	}
	if len(roles) < 2 {
		t.Fatalf("want user+assistant rows, got %v", roles)
	}

	code, body, _ = doJSON(t, "GET", base+"/v1/conversations/"+id+"/messages?cursor=@@bad@@", nil)
	if code != 400 || errCode(body) != "validation" {
		t.Fatalf("bad cursor %d %v", code, body)
	}
	_ = s
}

// TestConversationCreateRejectsAgentPins: harness and mode apply only to
// assistant conversations (plan F.2).
func TestConversationCreateRejectsAgentPins(t *testing.T) {
	s, base := startTestServer(t)
	wsDir := t.TempDir()
	writeAgentFixture(t, wsDir)
	wsID := addWorkspace(t, base, wsDir, "pin-ws")
	code, body, _ := doJSON(t, "POST", base+"/v1/conversations", map[string]any{
		"workspace": wsID, "operator": "cmo", "harness": "fake",
	})
	if code != 400 || errCode(body) != "validation" {
		t.Fatalf("agent pin %d %v", code, body)
	}
	_ = s
}

// TestConversationParallelSendsStoreRows: parallel sends each store one user
// row and none queues a wake (sessions replace the wake lane, plan E).
func TestConversationParallelSendsStoreRows(t *testing.T) {
	_, base := startTestServer(t)
	wsDir := t.TempDir()
	wsID := addWorkspace(t, base, wsDir, "par-ws")
	writeAssistant(t, wsDir)
	code, conv, _ := doJSON(t, "POST", base+"/v1/conversations", map[string]any{
		"workspace": wsID, "origin_channel": "cli",
	})
	if code != 201 {
		t.Fatalf("create %d %v", code, conv)
	}
	id, _ := conv["id"].(string)
	const n = 8
	var wg sync.WaitGroup
	wg.Add(n)
	for i := 0; i < n; i++ {
		go func() {
			defer wg.Done()
			doJSON(t, "POST", base+"/v1/conversations/"+id+"/messages", map[string]any{
				"text": "hi", "connector": "cli", "room": wsID,
				"idempotency_key": ulid.Make().String(),
			})
		}()
	}
	wg.Wait()
	code, body, _ := doJSON(t, "GET", base+"/v1/conversations/"+id+"/messages?limit=50", nil)
	if code != 200 {
		t.Fatalf("messages %d", code)
	}
	msgs, _ := body["messages"].([]any)
	if len(msgs) < n {
		t.Fatalf("messages %d want >= %d", len(msgs), n)
	}
	code, qbody, _ := doJSON(t, "GET", base+"/v1/queue?limit=50", nil)
	if code != 200 {
		t.Fatalf("queue %d %v", code, qbody)
	}
	if items, _ := qbody["items"].([]any); len(items) != 0 {
		t.Fatalf("session sends must not queue rows: %v", qbody)
	}
}

// TestConversationSendWhileDraining: drain holds queue items, not session
// prompts (plan E).
func TestConversationSendWhileDraining(t *testing.T) {
	_, base, dir := startAPI(t)
	st := mustOpenStore(t, filepath.Join(dir, "trebi.db"))
	defer st.Close()
	if err := st.SetFlag("drain", "1"); err != nil {
		t.Fatal(err)
	}
	wsDir := t.TempDir()
	wsID := addWorkspace(t, base, wsDir, "drain-ws")
	writeAssistant(t, wsDir)
	code, conv, _ := doJSON(t, "POST", base+"/v1/conversations", map[string]any{
		"workspace": wsID, "origin_channel": "cli",
	})
	if code != 201 {
		t.Fatalf("create %d %v", code, conv)
	}
	id, _ := conv["id"].(string)
	code, sent, _ := doJSON(t, "POST", base+"/v1/conversations/"+id+"/messages", map[string]any{
		"text": "hi", "connector": "cli", "room": wsID,
	})
	if code != 201 {
		t.Fatalf("send while draining %d %v (want 201 not 503)", code, sent)
	}
	if sent["delivery"] != "prompted" {
		t.Fatalf("delivery under drain %v", sent)
	}
}

// TestConversationOutboxRoutes covers the support read and the retry of one
// failed channel reply (plan 2026-09-27 G.4).
func TestConversationOutboxRoutes(t *testing.T) {
	dir := t.TempDir()
	home.SetBase(dir)
	t.Setenv("TREBI_HOME", dir)
	t.Setenv("TREBI_FAKE_HARNESS", "1")
	t.Cleanup(func() { home.SetBase("") })

	st, err := storetest.OpenPath(filepath.Join(dir, "trebi.db"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = st.Close() })
	s := api.New(st, api.Options{})
	addr, err := s.ListenAndServe("127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	stopOnCleanup(t, s)
	base := "http://" + addr

	wsDir := t.TempDir()
	writeAgentFixture(t, wsDir)
	wsID := addWorkspace(t, base, wsDir, "outbox-ws")
	code, body, _ := doJSON(t, "POST", base+"/v1/conversations",
		map[string]any{"workspace": wsID, "origin_channel": "cli"})
	if code != 201 {
		t.Fatalf("create conversation %d %v", code, body)
	}
	convID, _ := body["id"].(string)
	if convID == "" {
		t.Fatalf("conversation id missing: %v", body)
	}

	now := time.Now().UTC().Format(time.RFC3339Nano)
	if _, err := st.DB().Exec(`INSERT INTO outbox
		(id, kind, purpose, instance, workspace_id, conversation_id, room, dedupe_key, body, status, attempts, error_message, created_at)
		VALUES ('01ROW1','channel','reply','telegram',?,?,'chat1','01MSG1','hello','failed',5,'boom',?)`,
		wsID, convID, now); err != nil {
		t.Fatal(err)
	}

	// An agent that does not operate the conversation cannot read or retry.
	agentToken := "outbox-agent-token-0000000000000000"
	insertAgentCaller(t, st, wsID, "cmo", agentToken, "running")
	if code, body := doScoped(t, "GET", base+"/v1/conversations/"+convID+"/outbox", agentToken, nil); code != 403 {
		t.Fatalf("agent outbox read = %d %v, want 403", code, body)
	}
	if code, body := doScoped(t, "POST", base+"/v1/conversations/"+convID+"/outbox/01ROW1/retry", agentToken, nil); code != 403 {
		t.Fatalf("agent outbox retry = %d %v, want 403", code, body)
	}

	code, body, _ = doJSON(t, "GET", base+"/v1/conversations/"+convID+"/outbox", nil)
	if code != 200 {
		t.Fatalf("outbox read %d %v", code, body)
	}
	rows, _ := body["outbox"].([]any)
	if len(rows) != 1 {
		t.Fatalf("outbox rows = %v", rows)
	}
	row, _ := rows[0].(map[string]any)
	if row["status"] != "failed" || row["instance"] != "telegram" || row["dedupe_key"] != "01MSG1" {
		t.Fatalf("outbox row %v", row)
	}

	code, body, _ = doJSON(t, "POST", base+"/v1/conversations/"+convID+"/outbox/01ROW1/retry", nil)
	if code != 200 || body["status"] != "pending" || body["attempts"] != float64(0) {
		t.Fatalf("retry %d %v", code, body)
	}
	// A pending row cannot retry again: conflict.
	if code, _, _ = doJSON(t, "POST", base+"/v1/conversations/"+convID+"/outbox/01ROW1/retry", nil); code != 409 {
		t.Fatalf("retry of a pending row = %d, want 409", code)
	}
	// A missing row is not found.
	if code, _, _ = doJSON(t, "POST", base+"/v1/conversations/"+convID+"/outbox/missing/retry", nil); code != 404 {
		t.Fatalf("retry of a missing row = %d, want 404", code)
	}
	// A missing conversation is not found.
	if code, _, _ = doJSON(t, "GET", base+"/v1/conversations/missing/outbox", nil); code != 404 {
		t.Fatalf("outbox of a missing conversation = %d, want 404", code)
	}
}

// TestConversationListWorkspaceName: the workspace filter takes a name or an
// id.
func TestConversationListWorkspaceName(t *testing.T) {
	_, base := startTestServer(t)
	wsID := addWorkspace(t, base, t.TempDir(), "conv-ws")
	if code, conv, _ := doJSON(t, "POST", base+"/v1/conversations", map[string]any{"workspace": wsID, "origin_channel": "cli"}); code != 201 {
		t.Fatalf("create %d %v", code, conv)
	}
	for ws, want := range map[string]int{"conv-ws": 1, wsID: 1, "nope": 0} {
		code, body, _ := doJSON(t, "GET", base+"/v1/conversations?workspace="+ws, nil)
		if list, _ := body["conversations"].([]any); code != 200 || len(list) != want {
			t.Fatalf("workspace=%s: %d %v want %d", ws, code, body, want)
		}
	}
}

func TestConversationCreateModelEffort(t *testing.T) {
	_, base := startTestServer(t)
	wsID := addWorkspace(t, base, t.TempDir(), "model-ws")
	body := map[string]any{"workspace": wsID, "origin_channel": "ui", "harness": "claude", "model": "m1", "effort": "high"}
	code, conv, _ := doJSON(t, "POST", base+"/v1/conversations", body)
	sess, _ := conv["session"].(map[string]any)
	if code != 201 || sess["model"] != "m1" {
		t.Fatalf("create %d %v", code, conv)
	}
	body["effort"] = "xhigh2"
	code, res, _ := doJSON(t, "POST", base+"/v1/conversations", body)
	if code != 400 || errCode(res) != "validation" {
		t.Fatalf("bad effort %d %v", code, res)
	}
}

// TestConversationsOfPerson: a phone reads the threads that its person
// started and the threads that are shared with the person, also for an admin.
func TestConversationsOfPerson(t *testing.T) {
	r := startViewRig(t)
	create := func(actor *tools.Actor, title, operator string) string {
		t.Helper()
		code, c := r.as(t, actor, http.MethodPost, "/v1/conversations", map[string]any{
			"workspace": r.ws, "operator": operator, "title": title, "origin_channel": "ui",
		})
		id, _ := c["id"].(string)
		if code != http.StatusCreated {
			t.Fatalf("create %s: %d %v", title, code, c)
		}
		return id
	}
	ops := create(nil, "ops", "ops")
	hidden := create(nil, "finance", "finance")
	create(nil, "desk", "")
	mine := create(phoneOf("Emma"), "mine", "ops")
	create(phoneOf("Fritz"), "boss", "ops")
	if code, m := r.call(t, nil, http.MethodPatch, "/v1/conversations/"+ops, map[string]any{"people": map[string]any{"add": []string{"Emma"}}}); code != http.StatusOK {
		t.Fatalf("share %d %v", code, m)
	}
	all := []string{"boss", "desk", "finance", "mine", "ops"}
	for _, tc := range []struct {
		name   string
		actor  *tools.Actor
		want   []string
		hidden int
	}{
		{"the UI on this machine", nil, all, 200},
		{"an admin phone", phoneOf("Fritz"), []string{"boss"}, 404},
		{"a member phone", phoneOf("Emma"), []string{"mine", "ops"}, 404},
	} {
		_, page := r.as(t, tc.actor, http.MethodGet, "/v1/conversations", nil)
		if got := names(page, "conversations", "title"); !slices.Equal(got, tc.want) {
			t.Errorf("%s: %v, want %v", tc.name, got, tc.want)
		}
		for _, path := range []string{"", "/messages", "/outbox"} {
			if code, m := r.as(t, tc.actor, http.MethodGet, "/v1/conversations/"+hidden+path, nil); code != tc.hidden {
				t.Errorf("%s: hidden%s %d %v, want %d", tc.name, path, code, m, tc.hidden)
			}
		}
	}
	if code, m := r.as(t, phoneOf("Emma"), http.MethodGet, "/v1/conversations/"+mine, nil); code != http.StatusOK {
		t.Errorf("own thread %d %v", code, m)
	}
	if code, m := r.as(t, phoneOf("Emma"), http.MethodPost, "/v1/conversations", map[string]any{
		"workspace": r.ws, "operator": "finance", "origin_channel": "ui",
	}); code != http.StatusNotFound {
		t.Errorf("start with a hidden agent %d %v", code, m)
	}
	// A member starts no run and points no room at a thread.
	for _, tc := range []struct {
		thread string
		want   int
	}{{hidden, http.StatusForbidden}, {mine, http.StatusForbidden}} {
		if code, m := r.as(t, phoneOf("Emma"), http.MethodPost, "/v1/runs", map[string]any{
			"workspace": r.ws, "job": "ops", "kind": "agent", "conversation_id": tc.thread, "dry_run": true,
		}); code != tc.want {
			t.Errorf("run in thread: %d %v, want %d", code, m, tc.want)
		}
		if code, m := r.as(t, phoneOf("Emma"), http.MethodPut, "/v1/channel-pointers/whatsapp/11@lid", map[string]any{
			"workspace": r.ws, "conversation_id": tc.thread,
		}); code != tc.want {
			t.Errorf("point a room at a thread: %d %v, want %d", code, m, tc.want)
		}
	}
}

// call sends a request as the actor. A nil actor is the UI on this machine,
// which needs a loopback connection.
func (r *viewRig) call(t *testing.T, actor *tools.Actor, method, path string, body any) (int, map[string]any) {
	t.Helper()
	if actor == nil {
		return doScoped(t, method, r.base+path, "", body)
	}
	return r.as(t, actor, method, path, body)
}

// threadOf gives the row of one thread in the list of the actor, or nil.
func (r *viewRig) threadOf(t *testing.T, actor *tools.Actor, id, query string) map[string]any {
	t.Helper()
	code, page := r.call(t, actor, http.MethodGet, "/v1/conversations?workspace="+r.ws+query, nil)
	if code != http.StatusOK {
		t.Fatalf("list %d %v", code, page)
	}
	rows, _ := page["conversations"].([]any)
	for _, v := range rows {
		if row, _ := v.(map[string]any); row["id"] == id {
			return row
		}
	}
	return nil
}

func (r *viewRig) thread(t *testing.T) string {
	t.Helper()
	code, c := r.call(t, nil, http.MethodPost, "/v1/conversations", map[string]any{"workspace": r.ws, "origin_channel": "ui"})
	id, _ := c["id"].(string)
	if code != http.StatusCreated || id == "" {
		t.Fatalf("create %d %v", code, c)
	}
	return id
}

func TestSharedThreadVisibleToPerson(t *testing.T) {
	r := startViewRig(t)
	id := r.thread(t)
	path := "/v1/conversations/" + id
	for _, tc := range []struct {
		name  string
		share map[string]any
		want  int
	}{
		{"before the share", nil, http.StatusNotFound},
		{"shared", map[string]any{"add": []string{"Emma"}}, http.StatusOK},
		{"after the share ends", map[string]any{"remove": []string{"Emma"}}, http.StatusNotFound},
	} {
		if tc.share != nil {
			if code, m := r.call(t, nil, http.MethodPatch, path, map[string]any{"people": tc.share}); code != http.StatusOK {
				t.Fatalf("%s: %d %v", tc.name, code, m)
			}
		}
		for _, sub := range []string{"", "/messages"} {
			if code, m := r.call(t, phoneOf("Emma"), http.MethodGet, path+sub, nil); code != tc.want {
				t.Errorf("%s: get %q %d %v, want %d", tc.name, sub, code, m, tc.want)
			}
		}
		if row := r.threadOf(t, phoneOf("Emma"), id, ""); (row != nil) != (tc.want == http.StatusOK) {
			t.Errorf("%s: list %v", tc.name, row)
		}
	}
	// A person cannot share a thread that they cannot see with themselves.
	add := map[string]any{"people": map[string]any{"add": []string{"Emma"}}}
	if code, m := r.call(t, phoneOf("Emma"), http.MethodPatch, path, add); code != http.StatusNotFound {
		t.Errorf("self share %d %v", code, m)
	}
	unknown := map[string]any{"people": map[string]any{"add": []string{"Leo"}}}
	if code, m := r.call(t, nil, http.MethodPatch, path, unknown); code != http.StatusBadRequest {
		t.Errorf("unknown person %d %v", code, m)
	}
}

func TestPatchMarksNeedPerson(t *testing.T) {
	r := startViewRig(t)
	code, c := r.call(t, phoneOf("Fritz"), http.MethodPost, "/v1/conversations", map[string]any{"workspace": r.ws, "operator": "ops", "origin_channel": "ui"})
	id, _ := c["id"].(string)
	if code != http.StatusCreated {
		t.Fatalf("create %d %v", code, c)
	}
	path := "/v1/conversations/" + id
	for _, tc := range []struct {
		name  string
		actor *tools.Actor
		body  map[string]any
		want  int
	}{
		{"a linked machine cannot pin", linkedMachine(), map[string]any{"pinned": true}, 403},
		{"nor share", linkedMachine(), map[string]any{"people": map[string]any{"add": []string{"Emma"}}}, 403},
		{"a job run cannot archive", &tools.Actor{Kind: "job", RunID: "run_x", WorkspaceID: r.ws}, map[string]any{"archived": true}, 403},
		{"an assistant of another workspace cannot pin", &tools.Actor{Kind: "assistant", WorkspaceID: "other"}, map[string]any{"pinned": true}, 403},
		{"a phone pins for its person", phoneOf("Fritz"), map[string]any{"pinned": true}, 200},
		{"the UI archives for this machine", nil, map[string]any{"archived": true}, 200},
	} {
		if code, m := r.call(t, tc.actor, http.MethodPatch, path, tc.body); code != tc.want {
			t.Errorf("%s: %d %v, want %d", tc.name, code, m, tc.want)
		}
	}
	if row := r.threadOf(t, phoneOf("Fritz"), id, ""); row == nil || row["pinned"] != true || row["archived"] != false {
		t.Errorf("Fritz: %v", row)
	}
	if row := r.threadOf(t, nil, id, ""); row != nil {
		t.Errorf("the UI lists an archived thread: %v", row)
	}
	if row := r.threadOf(t, nil, id, "&archived=true"); row == nil || row["pinned"] != false || row["archived"] != true {
		t.Errorf("the archive of the UI: %v", row)
	}
}

// A person who sees a thread only because it is shared can use it, but cannot
// delete it, set its mode, or share it.
func TestSharedThreadLimits(t *testing.T) {
	r := startViewRig(t)
	id := r.thread(t)
	path := "/v1/conversations/" + id
	share := map[string]any{"people": map[string]any{"add": []string{"Emma"}}}
	if code, m := r.call(t, nil, http.MethodPatch, path, share); code != http.StatusOK {
		t.Fatalf("share %d %v", code, m)
	}
	code, own := r.call(t, phoneOf("Emma"), http.MethodPost, "/v1/conversations", map[string]any{"workspace": r.ws, "operator": "ops", "origin_channel": "ui"})
	if code != http.StatusCreated {
		t.Fatalf("create %d %v", code, own)
	}
	ownPath := "/v1/conversations/" + own["id"].(string)
	mode := map[string]any{"mode": "auto"}
	unshare := map[string]any{"people": map[string]any{"remove": []string{"Emma"}}}
	for _, tc := range []struct {
		name         string
		actor        *tools.Actor
		method, path string
		body         any
		forbidden    bool
	}{
		{"shared reads", phoneOf("Emma"), http.MethodGet, path + "/messages", nil, false},
		{"shared renames", phoneOf("Emma"), http.MethodPatch, path, map[string]any{"title": "x"}, false},
		{"shared writes", phoneOf("Emma"), http.MethodPost, path + "/messages", map[string]any{"text": "hi", "connector": "ui", "room": r.ws}, true},
		{"shared answers", phoneOf("Emma"), http.MethodPost, path + "/permissions/p1", map[string]any{"decision": "deny"}, true},
		{"shared sets the mode", phoneOf("Emma"), http.MethodPost, path + "/mode", mode, true},
		{"shared changes the people", phoneOf("Emma"), http.MethodPatch, path, unshare, true},
		{"shared deletes", phoneOf("Emma"), http.MethodDelete, path, nil, true},
		{"the starter sets the mode", phoneOf("Emma"), http.MethodPost, ownPath + "/mode", mode, true},
		{"the starter writes", phoneOf("Emma"), http.MethodPost, ownPath + "/messages", map[string]any{"text": "hi"}, false},
		{"the starter shares", phoneOf("Emma"), http.MethodPatch, ownPath, share, false},
		{"the starter deletes", phoneOf("Emma"), http.MethodDelete, ownPath, nil, false},
		{"this machine deletes", nil, http.MethodDelete, path, nil, false},
	} {
		if code, m := r.call(t, tc.actor, tc.method, tc.path, tc.body); (code == http.StatusForbidden) != tc.forbidden {
			t.Errorf("%s: %d %v", tc.name, code, m)
		}
	}
}

// compact sends a request as the compact app on this machine.
func (r *viewRig) compact(t *testing.T, method, path string, body any) (int, map[string]any) {
	t.Helper()
	raw, err := json.Marshal(body)
	if err != nil {
		t.Fatal(err)
	}
	req, err := http.NewRequest(method, r.base+path, bytes.NewReader(raw))
	if err != nil {
		t.Fatal(err)
	}
	req.Header.Set("X-Trebi-Client", "compact")
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	defer resp.Body.Close()
	var out map[string]any
	_ = json.NewDecoder(resp.Body).Decode(&out) // an empty reply is no object
	return resp.StatusCode, out
}

// chat starts a chat of an agent. A nil actor is this machine, as the compact
// app or as the browser.
func (r *viewRig) chat(t *testing.T, actor *tools.Actor, compact bool, title string) string {
	t.Helper()
	body := map[string]any{"workspace": r.ws, "operator": "ops", "title": title, "origin_channel": "ui"}
	var code int
	var c map[string]any
	if compact {
		code, c = r.compact(t, http.MethodPost, "/v1/conversations", body)
	} else {
		code, c = r.call(t, actor, http.MethodPost, "/v1/conversations", body)
	}
	id, _ := c["id"].(string)
	if code != http.StatusCreated {
		t.Fatalf("create %s: %d %v", title, code, c)
	}
	return id
}

func (r *viewRig) owner(t *testing.T, name string) {
	t.Helper()
	if code, m := r.call(t, nil, http.MethodPatch, "/v1/config", map[string]any{"set": map[string]string{"user.name": name}}); code != http.StatusOK {
		t.Fatalf("owner %d %v", code, m)
	}
}

func TestCompactListsOwnChats(t *testing.T) {
	r := startViewRig(t)
	r.owner(t, "Fritz")
	web := r.chat(t, nil, false, "web")
	desk := r.chat(t, nil, true, "desk")
	r.chat(t, phoneOf("Fritz"), false, "phone")
	emma := r.chat(t, phoneOf("Emma"), false, "emma")
	check := func(want ...string) {
		t.Helper()
		_, page := r.compact(t, http.MethodGet, "/v1/conversations", nil)
		if got := names(page, "conversations", "title"); !slices.Equal(got, want) {
			t.Errorf("compact list %v, want %v", got, want)
		}
	}
	check("desk", "phone")
	for id, want := range map[string]int{web: 404, emma: 404, desk: 200} {
		if code, m := r.compact(t, http.MethodGet, "/v1/conversations/"+id, nil); code != want {
			t.Errorf("get: %d %v, want %d", code, m, want)
		}
	}
	if code, m := r.call(t, nil, http.MethodPatch, "/v1/conversations/"+emma, map[string]any{"people": map[string]any{"add": []string{"Fritz"}}}); code != http.StatusOK {
		t.Fatalf("share %d %v", code, m)
	}
	check("desk", "emma", "phone")
	if code, m := r.compact(t, http.MethodDelete, "/v1/conversations/"+emma, nil); code != http.StatusForbidden {
		t.Errorf("delete a shared chat: %d %v", code, m)
	}
	_, page := r.call(t, nil, http.MethodGet, "/v1/conversations", nil)
	if got := names(page, "conversations", "title"); !slices.Equal(got, []string{"desk", "emma", "phone", "web"}) {
		t.Errorf("web list %v", got)
	}
}

func TestOwnerPhoneSeesDesktopChats(t *testing.T) {
	r := startViewRig(t)
	id := r.chat(t, nil, true, "desk")
	for _, tc := range []struct {
		owner, person string
		want          int
	}{{"fritz", "Fritz", 200}, {"Emma", "Emma", 404}, {"Leo", "Fritz", 404}} {
		r.owner(t, tc.owner)
		if code, m := r.call(t, phoneOf(tc.person), http.MethodGet, "/v1/conversations/"+id, nil); code != tc.want {
			t.Errorf("owner %s, phone of %s: %d %v, want %d", tc.owner, tc.person, code, m, tc.want)
		}
		if row := r.threadOf(t, phoneOf(tc.person), id, ""); (row != nil) != (tc.want == 200) {
			t.Errorf("owner %s, phone of %s: list %v", tc.owner, tc.person, row)
		}
	}
}

func TestAgentConversationsOfPerson(t *testing.T) {
	r := startViewRig(t)
	r.chat(t, nil, false, "web")
	r.chat(t, nil, true, "desk")
	r.chat(t, phoneOf("Emma"), false, "emma")
	path := "/v1/workspaces/" + r.ws + "/agents/ops/conversations"
	_, web := r.call(t, nil, http.MethodGet, path, nil)
	_, desk := r.compact(t, http.MethodGet, path, nil)
	_, emma := r.call(t, phoneOf("Emma"), http.MethodGet, path, nil)
	for _, tc := range []struct {
		page map[string]any
		want []string
	}{{web, []string{"desk", "emma", "web"}}, {desk, []string{"desk"}}, {emma, []string{"emma"}}} {
		if got := names(tc.page, "conversations", "title"); !slices.Equal(got, tc.want) {
			t.Errorf("%v, want %v", got, tc.want)
		}
	}
}

func TestConversationSearch(t *testing.T) {
	r := startViewRig(t)
	svc := conversations.New(r.st)
	r.chat(t, phoneOf("Emma"), false, "Tax return")
	said := r.chat(t, phoneOf("Emma"), false, "Friday")
	r.chat(t, phoneOf("Emma"), false, "Lunch")
	hidden := r.chat(t, nil, false, "Tax of the boss")
	for _, id := range []string{said, hidden} {
		if _, err := svc.AppendAssistant(t.Context(), id, 1, "Your TAX form is due."); err != nil {
			t.Fatal(err)
		}
	}
	for q, want := range map[string][]string{
		"tax":   {"Friday", "Tax return"},
		"due.":  {"Friday"},
		"%":     {},
		"boss":  {},
		"lunch": {"Lunch"},
	} {
		_, page := r.call(t, phoneOf("Emma"), http.MethodGet, "/v1/conversations?q="+url.QueryEscape(q), nil)
		if got := names(page, "conversations", "title"); !slices.Equal(got, want) {
			t.Errorf("q=%s: %v, want %v", q, got, want)
		}
	}
}

// TestConversationListPages: threads whose activity order differs from the id
// order come once each over the pages.
func TestConversationListPages(t *testing.T) {
	r := startViewRig(t)
	svc := conversations.New(r.st)
	ids := []string{r.thread(t), r.thread(t), r.thread(t)}
	if _, err := svc.AppendAssistant(t.Context(), ids[0], 1, "again"); err != nil {
		t.Fatal(err)
	}
	var got []string
	for cursor := ""; len(got) <= len(ids); {
		_, page := r.call(t, nil, http.MethodGet, "/v1/conversations?limit=1&cursor="+cursor, nil)
		got = append(got, names(page, "conversations", "id")...)
		if cursor, _ = page["next_cursor"].(string); cursor == "" {
			break
		}
	}
	if want := []string{ids[0], ids[2], ids[1]}; !slices.Equal(got, want) {
		t.Errorf("pages %v, want %v", got, want)
	}
}

func TestConversationUnread(t *testing.T) {
	r := startViewRig(t)
	svc := conversations.New(r.st)
	id := r.chat(t, phoneOf("Emma"), false, "news")
	path := "/v1/conversations/" + id
	if code, m := r.call(t, nil, http.MethodPatch, path, map[string]any{"people": map[string]any{"add": []string{"Fritz"}}}); code != http.StatusOK {
		t.Fatalf("share %d %v", code, m)
	}
	answer := 0
	say := func() {
		t.Helper()
		answer++
		if _, err := svc.AppendAssistant(t.Context(), id, answer, "done"); err != nil {
			t.Fatal(err)
		}
	}
	mark := func(unread bool) {
		t.Helper()
		if code, m := r.call(t, phoneOf("Emma"), http.MethodPatch, path, map[string]any{"unread": unread}); code != http.StatusOK || m["unread"] != unread {
			t.Fatalf("mark %v: %d %v", unread, code, m)
		}
	}
	for _, tc := range []struct {
		name string
		do   func()
		want bool
	}{
		{"never opened", say, false},
		{"read", func() { mark(false) }, false},
		{"a new message", say, true},
		{"read again", func() { mark(false) }, false},
		{"marked unread", func() { mark(true) }, true},
	} {
		tc.do()
		if row := r.threadOf(t, phoneOf("Emma"), id, ""); row["unread"] != tc.want {
			t.Errorf("%s: unread %v, want %v", tc.name, row["unread"], tc.want)
		}
	}
	if row := r.threadOf(t, phoneOf("Fritz"), id, ""); row["unread"] != false {
		t.Errorf("another person has the mark: %v", row)
	}
}

func TestConversationPreview(t *testing.T) {
	a := newAudienceFixture(t)
	execAll(t, a.e.st, `INSERT INTO conversation_messages (id, conversation_id, role, text, created_at, audience_id) VALUES
		('m3', 'clf', 'assistant', 'two
   lines `+strings.Repeat("x", 200)+`', 't', 'aud_lf'),
		('m4', 'clf', 'system', 'a recap', 't', 'aud_lf'),
		('m5', 'clf', 'user', 'hidden from the run', 't', 'aud_dm')`)
	preview := func(tok string) string {
		t.Helper()
		_, m := a.get(t, tok, "/v1/conversations?workspace="+a.ws)
		for _, v := range m["conversations"].([]any) {
			if row := v.(map[string]any); row["id"] == "clf" {
				s, _ := row["preview"].(string)
				return s
			}
		}
		return ""
	}
	if got, want := preview(a.larco), "two lines "+strings.Repeat("x", 130); got != want {
		t.Errorf("run preview %q", got)
	}
	if got := preview(""); got != "hidden from the run" {
		t.Errorf("person preview %q", got)
	}
}
