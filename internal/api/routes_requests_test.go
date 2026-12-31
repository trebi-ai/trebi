package api_test

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"os"
	"path/filepath"
	"reflect"
	"regexp"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	agentwire "github.com/trebi-ai/agent-wire"

	"github.com/trebi-ai/trebi/internal/alerts"
	"github.com/trebi-ai/trebi/internal/api"
	"github.com/trebi-ai/trebi/internal/assistant"
	"github.com/trebi-ai/trebi/internal/entitle"
	"github.com/trebi-ai/trebi/internal/guides"
	"github.com/trebi-ai/trebi/internal/home"
	"github.com/trebi-ai/trebi/internal/runs"
	"github.com/trebi-ai/trebi/internal/store"
	"github.com/trebi-ai/trebi/internal/tools"
	"github.com/trebi-ai/trebi/internal/waittest"
)

// recDriver runs the fake driver and keeps every StartRequest.
type recDriver struct {
	agentwire.FakeDriver
	mu   sync.Mutex
	reqs []agentwire.StartRequest
}

func (d *recDriver) Start(ctx context.Context, req agentwire.StartRequest) (agentwire.Session, error) {
	d.add(req)
	return d.FakeDriver.Start(ctx, req)
}

func (d *recDriver) Resume(ctx context.Context, req agentwire.StartRequest) (agentwire.Session, error) {
	d.add(req)
	return d.FakeDriver.Resume(ctx, req)
}

func (d *recDriver) add(req agentwire.StartRequest) {
	d.mu.Lock()
	defer d.mu.Unlock()
	d.reqs = append(d.reqs, req)
}

func (d *recDriver) all() []agentwire.StartRequest {
	d.mu.Lock()
	defer d.mu.Unlock()
	return append([]agentwire.StartRequest(nil), d.reqs...)
}

// requestStack is one daemon whose cloud plan grants requests, and a job whose
// fake harness writes its run token and its prompts, and ends its
// turn once the test creates the file "go". The harness also ends when
// the test removes its directory or after 60s, so it never outlives the test.
type requestStack struct {
	base string
	dir  string
	drv  *recDriver
	wsID string
	srv  *api.Server
}

func newRequestStack(t *testing.T, features ...string) *requestStack {
	t.Helper()
	bin := t.TempDir()
	if err := os.WriteFile(filepath.Join(bin, "claude"), []byte("#!/bin/sh\nexit 0\n"), 0o755); err != nil {
		t.Fatal(err)
	}
	t.Setenv("PATH", bin+string(os.PathListSeparator)+os.Getenv("PATH"))
	if features == nil {
		features = []string{string(entitle.Requests)}
	}
	s, base := startTestServerSeeded(t, api.Options{}, func(st *store.Store) { grantCloud(t, st, features) })
	t.Setenv("TREBI_FAKE_HARNESS", "")    // the CLI driver below runs the job
	t.Setenv("ANTHROPIC_API_KEY", "test") // passes the auth probe; recDriver is not a bare FakeDriver
	st := &requestStack{base: base, dir: t.TempDir(), srv: s}
	script := fmt.Sprintf(`read -r line; printf '%%s\n' "$line" >> %[1]s/prompts; printf '%%s' "$TREBI_RUN_TOKEN" > %[1]s/token.tmp; mv %[1]s/token.tmp %[1]s/token
echo '{"type":"init","session_id":"sess-1"}'
n=0; while [ ! -f %[1]s/go ] && [ -d %[1]s ] && [ $n -lt 1200 ]; do n=$((n+1)); sleep 0.05; done
echo '{"type":"result","subtype":"success","text":"done"}'`, st.dir)
	st.drv = &recDriver{FakeDriver: agentwire.FakeDriver{Script: script}}
	s.SetCLIDriver(st.drv)
	wsDir := t.TempDir()
	writeTestFile(t, filepath.Join(wsDir, "agents", "ops", "AGENT.md"), "---\ndescription: Test agent.\nharness: claude\n---\n\nRun.\n")
	if err := os.MkdirAll(filepath.Join(wsDir, "agents", "ops", "demo"), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(wsDir, "agents", "ops", "demo", "JOB.md"), []byte("---\nharness: claude\n---\n\nDo work.\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	st.wsID = addWorkspace(t, base, wsDir, "req-ws")
	return st
}

// launch starts the job and returns the run id and its token.
func (s *requestStack) launch(t *testing.T) (runID, token string) {
	t.Helper()
	return s.launchAt(t, "/v1/jobs/ops%2Fdemo/run", map[string]any{"workspace": s.wsID})
}

func (s *requestStack) launchAt(t *testing.T, path string, body map[string]any) (runID, token string) {
	t.Helper()
	code, run, _ := doJSON(t, "POST", s.base+path, body)
	if code != 201 {
		t.Fatalf("launch %d %v", code, run)
	}
	runID, _ = run["id"].(string)
	waittest.Until(t, "run token", func() bool {
		b, err := os.ReadFile(filepath.Join(s.dir, "token"))
		token = string(b)
		return err == nil && token != ""
	})
	return runID, token
}

func (s *requestStack) endTurn(t *testing.T) {
	t.Helper()
	if err := os.WriteFile(filepath.Join(s.dir, "go"), nil, 0o644); err != nil {
		t.Fatal(err)
	}
}

func (s *requestStack) runStatus(t *testing.T, id string) map[string]any {
	t.Helper()
	_, run, _ := doJSON(t, "GET", s.base+"/v1/runs/"+id, nil)
	return run
}

func (s *requestStack) waitRun(t *testing.T, id, status string) map[string]any {
	t.Helper()
	var run map[string]any
	waittest.Until(t, "run "+id+" "+status, func() bool {
		run = s.runStatus(t, id)
		return run["status"] == status
	})
	return run
}

func (s *requestStack) create(t *testing.T, token string, body map[string]any) map[string]any {
	t.Helper()
	code, out, _ := doJSONHeader(t, "POST", s.base+"/v1/requests", body, token)
	if code != 201 {
		t.Fatalf("create %d %v", code, out)
	}
	req, _ := out["request"].(map[string]any)
	return req
}

// inboxItem consumes the bus and returns the inbox item of request id.
func (s *requestStack) inboxItem(t *testing.T, id string) alerts.InboxItem {
	t.Helper()
	s.srv.Alerts().Consume(t.Context())
	var items []alerts.InboxItem
	for _, view := range []alerts.InboxView{alerts.ViewInbox, alerts.ViewDone} {
		page, err := s.srv.Alerts().List(t.Context(), alerts.ListOpts{InboxFilter: alerts.InboxFilter{View: view, Kind: alerts.InboxRequest}})
		if err != nil {
			t.Fatal(err)
		}
		items = append(items, page.Items...)
	}
	for _, it := range items {
		if it.RequestID == id {
			return it
		}
	}
	t.Fatalf("no inbox item for request %s in %+v", id, items)
	return alerts.InboxItem{}
}

var promptJSON = regexp.MustCompile("(?s)```json\n(.*?)```")

func TestRequestRoundTrip(t *testing.T) {
	schema := map[string]any{"type": "object", "properties": map[string]any{"n": map[string]any{"type": "integer"}, "note": map[string]any{"type": "string", "format": "multiline"}}}
	options := []map[string]any{{"id": "a", "label": "A"}, {"id": "b", "label": "B"}}
	cases := []struct {
		decision string
		create   map[string]any
		answer   map[string]any
		check    func(a map[string]any) bool
	}{
		{"approve", map[string]any{"type": "confirm"}, map[string]any{}, func(map[string]any) bool { return true }},
		{"edit", map[string]any{"type": "review", "draft": map[string]any{"format": "text", "text": "one"}},
			map[string]any{"text": "two `x` \"q\" <b>\n"}, func(a map[string]any) bool { return a["text"] == "two `x` \"q\" <b>\n" }},
		{"reject", map[string]any{"type": "confirm"}, map[string]any{"note": "no"}, func(a map[string]any) bool { return a["note"] == "no" }},
		{"respond", map[string]any{"type": "confirm"}, map[string]any{"message": "why?\n\nexplain"}, func(a map[string]any) bool { return a["message"] == "why?\n\nexplain" }},
		{"choose", map[string]any{"type": "choose", "options": options}, map[string]any{"choices": []string{"b"}},
			func(a map[string]any) bool { c, _ := a["choices"].([]any); return len(c) == 1 && c[0] == "b" }},
		{"submit", map[string]any{"type": "form", "schema": schema}, map[string]any{"values": map[string]any{"n": 3, "note": "a\nb"}},
			func(a map[string]any) bool {
				v, _ := a["values"].(map[string]any)
				return v["n"] == 3.0 && v["note"] == "a\nb"
			}},
	}
	for _, c := range cases {
		t.Run(c.decision, func(t *testing.T) {
			s := newRequestStack(t)
			runID, token := s.launch(t)
			c.create["title"] = "Decide " + c.decision
			req := s.create(t, token, oneForm(c.create))
			id, _ := req["id"].(string)
			s.endTurn(t)
			s.waitRun(t, runID, "parked")
			if it := s.inboxItem(t, id); it.Read || it.Done || it.Title != "demo asks: Decide "+c.decision {
				t.Fatalf("inbox item %+v", it)
			}

			c.answer["decision"] = c.decision
			code, ans, _ := doJSON(t, "POST", s.base+"/v1/requests/"+id+"/answer", answerAll(c.answer, 0))
			if code != 200 {
				t.Fatalf("answer %d %v", code, ans)
			}
			var got map[string]any
			waittest.Until(t, "delivered", func() bool {
				_, got, _ = doJSON(t, "GET", s.base+"/v1/requests/"+id, nil)
				return got["delivery_state"] == "delivered"
			})
			reqs := s.drv.all()
			if len(reqs) != 2 {
				t.Fatalf("driver starts %d", len(reqs))
			}
			if reqs[1].SessionID != "sess-1" || reqs[1].WorkingDir != reqs[0].WorkingDir {
				t.Fatalf("resume session %q dir %q, first dir %q", reqs[1].SessionID, reqs[1].WorkingDir, reqs[0].WorkingDir)
			}
			if next, _ := got["delivered_run_id"].(string); next != runID {
				t.Fatalf("delivered run %q, want the same run %q", next, runID)
			}
			if run := s.waitRun(t, runID, "complete"); run["turn_count"] != float64(2) {
				t.Fatalf("run after answer %v", run)
			}
			_, turns, _ := doJSON(t, "GET", s.base+"/v1/runs/"+runID+"/turns", nil)
			list, _ := turns["turns"].([]any)
			if len(list) != 2 {
				t.Fatalf("turns %v", turns)
			}
			if t2, _ := list[1].(map[string]any); t2["reason"] != "request" || t2["n"] != float64(2) {
				t.Fatalf("turn 2 %v", t2)
			}
			if it := s.inboxItem(t, id); !it.Done || it.DoneBy != alerts.DoneBySystem {
				t.Fatalf("inbox item after answer %+v", it)
			}

			lines, err := os.ReadFile(filepath.Join(s.dir, "prompts"))
			if err != nil {
				t.Fatal(err)
			}
			all := strings.Split(strings.TrimSpace(string(lines)), "\n")
			var frame struct{ Text string }
			if err := json.Unmarshal([]byte(all[len(all)-1]), &frame); err != nil {
				t.Fatal(err)
			}
			m := promptJSON.FindStringSubmatch(frame.Text)
			if m == nil {
				t.Fatalf("no answer JSON in prompt:\n%s", frame.Text)
			}
			var a map[string]any
			if err := json.Unmarshal([]byte(m[1]), &a); err != nil {
				t.Fatal(err)
			}
			if a["request_id"] != id || a["decision"] != c.decision || !c.check(a) {
				t.Fatalf("prompt answer %v", a)
			}
		})
	}
	// Only an ask step makes a form of items. Its run reads the answer.
	t.Run("items", func(t *testing.T) {
		s := newRequestStack(t)
		_, token := s.launch(t)
		form := map[string]any{"type": "items", "title": "x", "items": []map[string]any{{"id": "0", "label": "A"}}}
		if code, _, _ := doJSONHeader(t, "POST", s.base+"/v1/requests", oneForm(form), token); code != 400 {
			t.Fatalf("create of a form of items: %d, want 400", code)
		}
		dir := t.TempDir()
		writeTestFile(t, filepath.Join(dir, "agents", "ops", "AGENT.md"), "---\ndescription: Test agent.\nharness: claude\n---\n\nRun.\n")
		writeTestFile(t, filepath.Join(dir, "agents", "ops", "leads", "JOB.md"), `---
runtime: steps
steps:
  - id: find
    run: printf '%s' '{"items":[{"org":"Acme","text":"Hi"},{"org":"Bolt","text":"Hey"}]}'
    outputs: {items: {type: list}}
  - {id: ask, ask: "Which leads?", items: steps.find.items, label: "{{ item.org }}", fields: [text]}
---
`)
		code, run, _ := doJSON(t, "POST", s.base+"/v1/jobs/ops%2Fleads/run", map[string]any{"workspace": addWorkspace(t, s.base, dir, "leads-ws")})
		runID, _ := run["id"].(string)
		if code != 201 {
			t.Fatalf("launch %d %v", code, run)
		}
		var req map[string]any
		waittest.Until(t, "the question", func() bool {
			_, page, _ := doJSON(t, "GET", s.base+"/v1/requests?run="+runID, nil)
			list, _ := page["requests"].([]any)
			if len(list) == 1 {
				req, _ = list[0].(map[string]any)
			}
			return req != nil
		})
		url := s.base + "/v1/requests/" + req["id"].(string) + "/answer"
		first := map[string]any{"decision": "approve", "fields": map[string]any{"text": "Hello"}}
		if code, body, _ := doJSON(t, "POST", url, answerAll(map[string]any{"decision": "submit", "values": map[string]any{"0": first}}, 0)); code != 400 {
			t.Fatalf("an item with no answer: %d %v, want 400", code, body)
		}
		values := map[string]any{"0": first, "1": map[string]any{"decision": "reject"}}
		if code, body, _ := doJSON(t, "POST", url, answerAll(map[string]any{"decision": "submit", "values": values}, 0)); code != 200 {
			t.Fatalf("answer %d %v", code, body)
		}
		s.waitRun(t, runID, "complete")
		_, body, _ := doJSON(t, "GET", s.base+"/v1/runs/"+runID+"/steps", nil)
		ask := body["steps"].([]any)[1].(map[string]any)
		want := map[string]any{"note": "", "approved": []any{map[string]any{"org": "Acme", "text": "Hello"}}, "rejected": []any{map[string]any{"org": "Bolt", "text": "Hey"}}}
		if !reflect.DeepEqual(ask["outputs"], want) || ask["summary"] != "1 approved, 1 rejected" {
			t.Fatalf("ask step %v", ask)
		}
	})
}

func TestRequestRunTokenCannotAnswer(t *testing.T) {
	s := newRequestStack(t)
	_, token := s.launch(t)
	req := s.create(t, token, oneForm(map[string]any{"type": "confirm", "title": "x"}))
	id, _ := req["id"].(string)
	for _, verb := range []string{"answer", "dismiss"} {
		code, body, _ := doJSONHeader(t, "POST", s.base+"/v1/requests/"+id+"/"+verb, answerAll(map[string]any{"decision": "approve"}, 0), token)
		if code != 403 {
			t.Fatalf("%s with run token: %d %v", verb, code, body)
		}
	}
	// A run token reads its own job's requests.
	if code, _, _ := doJSONHeader(t, "GET", s.base+"/v1/requests/"+id, nil, token); code != 200 {
		t.Fatalf("own get %d", code)
	}
	s.endTurn(t)
}

// TestRunCannotFakeOperationApproval proves that a run cannot make the
// approval form of an operation: a form with an operation target is
// refused, and a form of the run still passes.
func TestRunCannotFakeOperationApproval(t *testing.T) {
	s := newRequestStack(t)
	_, token := s.launch(t)
	defer s.endTurn(t)
	for _, target := range []string{
		"operation:conn-1/reply_send/0123456789abcdef0123456789abcdef",
		"operation:x",
	} {
		code, body, _ := doJSONHeader(t, "POST", s.base+"/v1/requests", oneForm(map[string]any{"type": "confirm", "title": "Send a reply from Gmail?", "target": target}), token)
		errBody, _ := body["error"].(map[string]any)
		details, _ := errBody["details"].(map[string]any)
		if code != 400 || errCode(body) != "validation" || details["field"] != "forms[0].target" {
			t.Fatalf("target %q: %d %v", target, code, body)
		}
	}
	req := s.create(t, token, oneForm(map[string]any{"type": "confirm", "title": "Tag it", "target": "release/1.2"}))
	if req["source"] != nil {
		t.Fatalf("a form of the run has a source: %v", req["source"])
	}
}

// TestStepRunRequestRefused: a command step that needs a person gets one
// error code on each route, and no request opens.
func TestStepRunRequestRefused(t *testing.T) {
	s := newRequestStack(t)
	st := mustOpenStore(t, home.DBPath())
	shop := map[string]any{"type": "shop", "slug": "shop", "from": "inline", "manifest": map[string]any{
		"schema": "trebi-connector/1", "name": "shop", "title": "Shop", "description": "Test connector", "version": "1.0.0",
		"actions": map[string]any{"operations": []map[string]any{{
			"name": "note", "label": "Leave a note", "default": "ask", "command": []string{"echo", "note"},
			"input": map[string]any{"type": "object", "properties": map[string]any{}},
		}}},
	}}
	if code, body := doScoped(t, http.MethodPost, s.base+"/v1/connectors", "", shop); code != http.StatusCreated {
		t.Fatalf("connector %d %v", code, body)
	}
	tok := "run-token-run-steps-00000000000000000"
	now := time.Now().UTC().Format(time.RFC3339Nano)
	if _, err := st.DB().Exec(`INSERT INTO runs
		(id, workspace_id, job_id, kind, status, trace_id, started_at, updated_at, actor_token_hash, connectors_json, runtime)
		VALUES (?,?,?,?,?,?,?,?,?,?,?)`, "run-steps", s.wsID, indexedJobID(t, st, s.wsID, "ops/demo"), runs.KindJob, "running", "trace", now, now,
		runs.HashActorToken(tok), `["shop"]`, runs.RuntimeSteps); err != nil {
		t.Fatal(err)
	}
	for _, tc := range []struct {
		name, method, path string
		body               map[string]any
		want               string
	}{
		{"request", "POST", "/v1/requests", oneForm(map[string]any{"type": "confirm", "title": "x"}), `Add an "Ask a person" step before it.`},
		{"operation", "POST", "/v1/connectors/shop/operations/note/call", map[string]any{"workspace": s.wsID, "input": map[string]any{}},
			"This action needs an approval. A command step cannot wait for one."},
		{"secret", "POST", "/v1/secrets/requests", map[string]any{"name": "API_KEY", "reason": "why"}, "Add the secret in Settings, then run the step again."},
		{"secret save", "PUT", "/v1/secrets/NEW_KEY", map[string]any{"value": "v"}, "Add the secret in Settings, then run the step again."},
	} {
		code, body, _ := doJSONHeader(t, tc.method, s.base+tc.path, tc.body, tok)
		if code != http.StatusConflict || errCode(body) != "step_cannot_ask" || !strings.HasSuffix(errMessage(body), tc.want) {
			t.Errorf("%s: %d %v", tc.name, code, body)
		}
	}
	if _, body, _ := doJSON(t, "GET", s.base+"/v1/requests", nil); len(body["requests"].([]any)) != 0 {
		t.Fatalf("requests: %v", body)
	}
}

// TestOperationApprovalSingleUse proves that one approval allows one call
// with one input. The approval form comes from Trebi and shows the call.
// The same call asks again after it, and another input asks too.
func TestOperationApprovalSingleUse(t *testing.T) {
	s := newRequestStack(t)
	st := mustOpenStore(t, home.DBPath())
	count := filepath.Join(t.TempDir(), "count.txt")
	calls := func() int {
		t.Helper()
		raw, _ := os.ReadFile(count)
		return strings.Count(string(raw), "\n")
	}
	shop := map[string]any{"type": "shop", "slug": "shop", "from": "inline", "manifest": map[string]any{
		"schema": "trebi-connector/1", "name": "shop", "title": "Shop", "description": "Test connector", "version": "1.0.0",
		"actions": map[string]any{"operations": []map[string]any{{
			"name": "note", "label": "Leave a note", "default": "ask",
			"command": []string{"sh", "-c", `echo note >> "$COUNT"`}, "env": map[string]string{"COUNT": count},
			"input": map[string]any{"type": "object", "properties": map[string]any{"text": map[string]any{"type": "string"}}},
		}}},
	}}
	if code, body := doScoped(t, http.MethodPost, s.base+"/v1/connectors", "", shop); code != http.StatusCreated {
		t.Fatalf("connector %d %v", code, body)
	}
	_, conn, _ := doJSON(t, "GET", s.base+"/v1/connectors/shop", nil)
	// A running job with the connector in its kit calls the operation.
	tok := "run-token-run-note-000000000000000000"
	now := time.Now().UTC().Format(time.RFC3339Nano)
	if _, err := st.DB().Exec(`INSERT INTO runs
		(id, workspace_id, job_id, kind, status, trace_id, started_at, updated_at, actor_token_hash, connectors_json)
		VALUES (?,?,?,?,?,?,?,?,?,?)`, "run-note", s.wsID, indexedJobID(t, st, s.wsID, "ops/demo"), runs.KindJob, "running", "trace", now, now,
		runs.HashActorToken(tok), `["shop"]`); err != nil {
		t.Fatal(err)
	}
	note := func(text string) (int, map[string]any) {
		t.Helper()
		code, out, _ := doJSONHeader(t, "POST", s.base+"/v1/connectors/shop/operations/note/call",
			map[string]any{"workspace": s.wsID, "input": map[string]any{"text": text}}, tok)
		return code, out
	}
	// approval returns the id of the request that the call asks for.
	approval := func(code int, m map[string]any) string {
		t.Helper()
		details, _ := m["error"].(map[string]any)["details"].(map[string]any)
		id, _ := details["request_id"].(string)
		if code != http.StatusConflict || errCode(m) != "approval_required" || id == "" {
			t.Fatalf("want 409 approval_required with a request: %d %v", code, m)
		}
		return id
	}
	// request reads a request and its first form.
	request := func(id string) (map[string]any, map[string]any) {
		t.Helper()
		_, req, _ := doJSON(t, "GET", s.base+"/v1/requests/"+id, nil)
		forms, _ := req["forms"].([]any)
		fm, _ := forms[0].(map[string]any)
		return req, fm
	}

	first := approval(note("hello"))
	req, fm := request(first)
	call, _ := fm["payload"].(map[string]any)["operation"].(map[string]any)
	target, _ := fm["target"].(string)
	prefix := "operation:" + conn["id"].(string) + "/note/"
	if req["source"] != "operation" || req["title"] != "Leave a note from Shop?" || fm["title"] != "Leave a note from Shop?" ||
		fm["type"] != "confirm" || fm["summary"] != "hello" || fm["used_at"] != nil || !strings.HasPrefix(target, prefix) || len(target) != len(prefix)+32 {
		t.Fatalf("request %v", req)
	}
	if call["connection"] != "shop" || call["connection_id"] != conn["id"] || call["connection_title"] != "Shop" || call["operation"] != "note" ||
		call["operation_label"] != "Leave a note" || call["sends"] != nil || call["recipient_kind"] != nil || call["from"] != nil ||
		call["input"].(map[string]any)["text"] != "hello" {
		t.Fatalf("call %v", call)
	}
	if calls() != 0 {
		t.Fatal("the call ran before the approval")
	}
	if code, m := doScoped(t, http.MethodPost, s.base+"/v1/requests/"+first+"/answer", "", answerAll(map[string]any{"decision": "approve"}, 0)); code != http.StatusOK {
		t.Fatalf("answer: %d %v", code, m)
	}
	if code, m := note("hello"); code != http.StatusOK || calls() != 1 {
		t.Fatalf("the approved call: %d %v, calls %d", code, m, calls())
	}
	if _, fm = request(first); fm["used_at"] == nil {
		t.Fatalf("the approval is not used: %v", fm)
	}
	// One approval allows one call: the same call asks again.
	second := approval(note("hello"))
	if second == first || calls() != 1 {
		t.Fatalf("second request %q, first %q, calls %d", second, first, calls())
	}
	// Another input is another call. Its form joins the open request.
	third := approval(note("bye"))
	_, req, _ = doJSON(t, "GET", s.base+"/v1/requests/"+third, nil)
	forms, _ := req["forms"].([]any)
	if third != second || len(forms) != 2 || forms[0].(map[string]any)["target"] == forms[1].(map[string]any)["target"] ||
		forms[1].(map[string]any)["summary"] != "bye" || calls() != 1 {
		t.Fatalf("third request %q, second %q, forms %v", third, second, forms)
	}
}

func TestRequestAssistantCanAnswer(t *testing.T) {
	s := newRequestStack(t)
	_, token := s.launch(t)
	defer s.endTurn(t)
	req := s.create(t, token, oneForm(map[string]any{"type": "confirm", "title": "x"}))
	id, _ := req["id"].(string)

	code, conv, _ := doJSON(t, "POST", s.base+"/v1/conversations", map[string]any{"workspace": s.wsID, "origin_channel": "cli", "harness": "fake"})
	if code != 201 {
		t.Fatalf("conversation %d %v", code, conv)
	}
	convID, _ := conv["id"].(string)
	asstToken, hash, err := assistant.MintSessionToken()
	if err != nil {
		t.Fatal(err)
	}
	if _, err := s.srv.AssistantStore().Update(t.Context(), convID, func(r *assistant.Record) {
		r.ActorTokenHash = hash
		r.Status = assistant.StatusRunning
	}); err != nil {
		t.Fatal(err)
	}
	code, got, _ := doJSONHeader(t, "POST", s.base+"/v1/requests/"+id+"/answer", answerAll(map[string]any{"decision": "approve"}, 0), asstToken)
	if code != 200 {
		t.Fatalf("assistant answer %d %v", code, got)
	}
	ans, _ := got["answered"].(map[string]any)
	if ans["by"] != "assistant" || ans["via"] != "assistant" {
		t.Fatalf("answer %v", ans)
	}
}

func TestRequestAnswerErrors(t *testing.T) {
	s := newRequestStack(t)
	_, token := s.launch(t)
	defer s.endTurn(t)
	req := s.create(t, token, oneForm(map[string]any{"type": "confirm", "title": "x"}))
	id, _ := req["id"].(string)
	url := s.base + "/v1/requests/" + id + "/answer"
	code, body, _ := doJSON(t, "POST", url, answerAll(map[string]any{"decision": "edit"}, 0))
	if code != 400 || errCode(body) != "validation" {
		t.Fatalf("edit on confirm %d %v", code, body)
	}
	code, body, _ = doJSONHeaders(t, "POST", url, answerAll(map[string]any{"decision": "approve"}, 0), map[string]string{"If-Match": `"9"`})
	if code != 412 {
		t.Fatalf("stale if-match %d %v", code, body)
	}
	approve := answerAll(map[string]any{"decision": "approve"}, 0)
	approve["via"] = "cli"
	if code, body, _ = doJSON(t, "POST", url, approve); code != 200 {
		t.Fatalf("answer %d %v", code, body)
	}
	if a, _ := body["answered"].(map[string]any); a["via"] != "cli" || a["by"] != "user" {
		t.Fatalf("answered %v", body["answered"])
	}
	code, body, _ = doJSON(t, "POST", url, answerAll(map[string]any{"decision": "reject"}, 0))
	errBody, _ := body["error"].(map[string]any)
	details, _ := errBody["details"].(map[string]any)
	if code != 409 || errCode(body) != "request_closed" || details["request"] == nil {
		t.Fatalf("second answer %d %v", code, body)
	}
	if code, _, _ = doJSON(t, "GET", s.base+"/v1/requests/NOPE", nil); code != 404 {
		t.Fatalf("missing %d", code)
	}
}

// TestRequestOfAgentRun: a run of an agent asks, and the answer continues it.
func TestRequestOfAgentRun(t *testing.T) {
	s := newRequestStack(t)
	runID, token := s.launchAt(t, "/v1/workspaces/"+s.wsID+"/agents/ops/wake", map[string]any{})
	req := s.create(t, token, oneForm(map[string]any{"type": "confirm", "title": "Ship the fix?"}))
	s.endTurn(t)
	s.waitRun(t, runID, "parked")
	id, _ := req["id"].(string)
	if code, _, _ := doJSONHeader(t, "POST", s.base+"/v1/requests/"+id+"/answer", answerAll(map[string]any{"decision": "approve"}, 0), token); code != 401 && code != 403 {
		t.Fatalf("the run answered its own request: %d", code)
	}
	if code, body, _ := doJSON(t, "POST", s.base+"/v1/requests/"+id+"/answer", answerAll(map[string]any{"decision": "approve"}, 0)); code != 200 {
		t.Fatalf("answer %d %v", code, body)
	}
	if run := s.waitRun(t, runID, "complete"); run["turn_count"] != float64(2) {
		t.Fatalf("run after answer %v", run)
	}
}

func TestRequestPlan402(t *testing.T) {
	s := newRequestStack(t, "backup")
	_, token := s.launch(t)
	defer s.endTurn(t)
	code, body, _ := doJSONHeader(t, "POST", s.base+"/v1/requests", oneForm(map[string]any{"type": "confirm", "title": "x"}), token)
	errBody, _ := body["error"].(map[string]any)
	details, _ := errBody["details"].(map[string]any)
	if code != 402 || errCode(body) != "plan_required" || details["feature"] != "requests" {
		t.Fatalf("402: %d %v", code, body)
	}
	// Without a run token, create is 403 before the plan check.
	if code, _, _ = doJSON(t, "POST", s.base+"/v1/requests", oneForm(map[string]any{"type": "confirm", "title": "x"})); code != 403 {
		t.Fatalf("human create %d", code)
	}
}

func TestRequestReportCSP(t *testing.T) {
	s := newRequestStack(t)
	runID, token := s.launch(t)
	defer s.endTurn(t)
	wd, _ := s.runStatus(t, runID)["working_dir"].(string)
	for name, body := range map[string]string{"r.html": "<h1>x</h1>", "r.md": "# x\n"} {
		if err := os.WriteFile(filepath.Join(wd, name), []byte(body), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	names := []string{"r.html", "r.md"}
	ctypes := []string{"text/html; charset=utf-8", "text/markdown; charset=utf-8"}
	req := s.create(t, token, map[string]any{"forms": []any{
		map[string]any{"type": "confirm", "title": "x", "report": names[0]},
		map[string]any{"type": "confirm", "title": "y", "report": names[1]},
	}})
	for idx, name := range names {
		ctype := ctypes[idx]
		resp, err := http.Get(fmt.Sprintf("%s/v1/requests/%s/forms/%d/report", s.base, req["id"], idx))
		if err != nil {
			t.Fatal(err)
		}
		_, _ = io.Copy(io.Discard, resp.Body)
		resp.Body.Close()
		if resp.StatusCode != 200 || resp.Header.Get("Content-Type") != ctype || resp.Header.Get("X-Content-Type-Options") != "nosniff" {
			t.Fatalf("%s: %d %v", name, resp.StatusCode, resp.Header)
		}
		csp := resp.Header.Get("Content-Security-Policy")
		want := ""
		if name == "r.html" {
			want = "sandbox allow-scripts; default-src 'none'; script-src 'unsafe-inline' https://cdn.jsdelivr.net https://cdnjs.cloudflare.com; style-src 'unsafe-inline' https://fonts.googleapis.com; font-src https://fonts.gstatic.com; img-src data: https:; connect-src 'none'; form-action 'none'; frame-ancestors 'self'"
		}
		if csp != want {
			t.Fatalf("%s CSP %q", name, csp)
		}
	}
}

// tokenTransport sends the run token on each MCP call.
type tokenTransport string

func (t tokenTransport) RoundTrip(r *http.Request) (*http.Response, error) {
	r = r.Clone(r.Context())
	r.Header.Set(tools.HeaderRunToken, string(t))
	return http.DefaultTransport.RoundTrip(r)
}

// grantCloud writes a linked cloud row whose plan grants features.
func grantCloud(t *testing.T, st *store.Store, features []string) {
	t.Helper()
	raw, _ := json.Marshal(features)
	if _, err := st.DB().Exec(`INSERT INTO cloud_link
		(id, device_id, device_name, api_url, account_email, plan, features, linked_at, refreshed_at)
		VALUES (1, 'dev', 'mbp', 'http://127.0.0.1:1', '', 'pro_cloud', ?, '2026-10-05T00:00:00Z', '2026-10-05T00:00:00Z')`, string(raw)); err != nil {
		t.Fatal(err)
	}
}

// oneForm is a create body with the one form f.
func oneForm(f map[string]any) map[string]any { return map[string]any{"forms": []any{f}} }

// answerAll is an answer body with one answer a for each idx.
func answerAll(a map[string]any, idx ...int) map[string]any {
	forms := make([]any, len(idx))
	for i, n := range idx {
		f := map[string]any{"idx": n}
		for k, v := range a {
			f[k] = v
		}
		forms[i] = f
	}
	return map[string]any{"forms": forms}
}

// TestRequestActionsWire proves the create body of a form with actions: the
// API takes the actions, the option drafts, and the option calls, and it
// refuses the form when the machine has no runner for the calls.
func TestRequestActionsWire(t *testing.T) {
	s := newRequestStack(t)
	_, token := s.launch(t)
	defer s.endTurn(t)
	option := map[string]any{
		"id": "m1", "label": "Ana Souza", "group": "First mail",
		"draft": map[string]any{"format": "markdown", "text": "Hi Ana,"},
		"calls": map[string]any{"send": map[string]any{"connection": "gmail", "operation": "send", "thread": "RE: Sling CLI"}},
	}
	form := map[string]any{
		"type": "choose", "title": "Pick the mails to send", "multi": true,
		"actions": []any{map[string]any{"id": "send", "label": "Send now"}, map[string]any{"id": "hold", "label": "Keep for later"}},
		"options": []any{option},
	}
	create := func() (int, map[string]any) {
		code, body, _ := doJSONHeader(t, "POST", s.base+"/v1/requests", oneForm(form), token)
		errBody, _ := body["error"].(map[string]any)
		details, _ := errBody["details"].(map[string]any)
		return code, map[string]any{"code": errCode(body), "field": details["field"], "message": errBody["message"]}
	}
	field := func(want string) {
		t.Helper()
		code, got := create()
		if f, _ := got["field"].(string); code != 400 || got["code"] != "validation" || f != want {
			t.Fatalf("create: %d %v, want field %s", code, got, want)
		}
	}
	// The fields of the options and of the calls reach the validation.
	option["calls"] = map[string]any{"nope": option["calls"].(map[string]any)["send"]}
	field("forms[0].options[0].calls.nope")
	option["calls"] = map[string]any{"send": map[string]any{"connection": "gmail", "operation": "send", "thread": strings.Repeat("t", 301)}}
	field("forms[0].options[0].calls.send.thread")
	option["calls"].(map[string]any)["send"] = map[string]any{"connection": "gmail", "operation": "send", "thread": "RE: Sling CLI"}
	option["draft"] = map[string]any{"format": "html", "text": "Hi Ana,"}
	field("forms[0].options[0].draft.format")
	option["draft"] = map[string]any{"format": "markdown", "text": "Hi Ana,"}
	// No runner is set on this machine, so the form with actions is refused.
	code, got := create()
	if f, _ := got["field"].(string); code != 400 || f != "forms[0].actions" || !strings.Contains(fmt.Sprint(got["message"]), "are not available on this machine") {
		t.Fatalf("create with no runner: %d %v", code, got)
	}
	code, list, _ := doJSON(t, "GET", s.base+"/v1/requests?workspace="+s.wsID, nil)
	if reqs, _ := list["requests"].([]any); code != 200 || len(reqs) != 0 {
		t.Fatalf("a refused form left a request: %d %v", code, list)
	}
}

// TestRequestGuideExamples proves that each forms file of the requests guide
// is JSON that the create route takes. Each field passes the validation:
// only the missing runner on this machine refuses the form. The pace of the
// batch example reaches the validation on the path of the action.
func TestRequestGuideExamples(t *testing.T) {
	doc, err := guides.Get("requests")
	if err != nil {
		t.Fatal(err)
	}
	s := newRequestStack(t)
	_, token := s.launch(t)
	defer s.endTurn(t)
	create := func(form map[string]any) (int, map[string]any) {
		code, body, _ := doJSONHeader(t, "POST", s.base+"/v1/requests", oneForm(form), token)
		errBody, _ := body["error"].(map[string]any)
		details, _ := errBody["details"].(map[string]any)
		return code, map[string]any{"code": errCode(body), "field": details["field"], "message": errBody["message"]}
	}
	refusedByRunner := func(got map[string]any) bool {
		return got["code"] == "validation" && got["field"] == "forms[0].actions" && strings.Contains(fmt.Sprint(got["message"]), "are not available on this machine")
	}
	blocks := regexp.MustCompile("(?s)```json\n(.*?)\n```").FindAllStringSubmatch(doc.Body, -1)
	if len(blocks) != 2 {
		t.Fatalf("the guide has %d forms files, want 2", len(blocks))
	}
	for _, b := range blocks {
		var forms []map[string]any
		if err := json.Unmarshal([]byte(b[1]), &forms); err != nil {
			t.Fatalf("a forms file of the guide is not JSON: %v\n%s", err, b[1])
		}
		for _, form := range forms {
			if code, got := create(form); code != 400 || !refusedByRunner(got) {
				t.Fatalf("the form %q of the guide: %d %v", form["title"], code, got)
			}
			actions, _ := form["actions"].([]any)
			if len(actions) == 0 {
				continue
			}
			action, _ := actions[0].(map[string]any)
			pace, _ := action["pace"].(map[string]any)
			if pace == nil {
				continue
			}
			// A bad gap in the pace of the first action is refused on the path of the pace.
			pace["gap_min"] = "soon"
			if code, got := create(form); code != 400 || got["code"] != "validation" || got["field"] != "forms[0].actions[0].pace" ||
				!strings.Contains(fmt.Sprint(got["message"]), `gap_min: "soon" is not a duration`) {
				t.Fatalf("a bad pace through the route: %d %v", code, got)
			}
		}
	}
}

// TestRequestsOfPerson: a phone reads the requests that name its person.
func TestRequestsOfPerson(t *testing.T) {
	r := startViewRig(t)
	for id, people := range map[string][]string{"req_ops": {"Fritz", "Emma"}, "req_finance": {"Fritz"}} {
		execAll(t, r.st,
			`INSERT INTO requests (id, run_id, workspace_id, job_id, kind, title, created_at, updated_at)
				VALUES ('`+id+`', 'run_`+id+`', '`+r.ws+`', 'job', 'confirm', '`+id+`', '2026-12-22T00:00:00Z', '2026-12-22T00:00:00Z')`,
			`INSERT INTO inbox_items (id, kind, request_id, created_at, updated_at) VALUES ('in_`+id+`', 'request', '`+id+`', 't', 't')`)
		for _, p := range people {
			execAll(t, r.st, `INSERT INTO inbox_people (inbox_id, workspace_id, person, role, created_at)
				VALUES ('in_`+id+`', '`+r.ws+`', '`+p+`', 'member', 't')`)
		}
	}
	all := []string{"req_finance", "req_ops"}
	for _, tc := range []struct {
		name   string
		actor  *tools.Actor
		want   []string
		hidden int
	}{
		{"the UI on this machine", nil, all, 200},
		{"an admin phone", phoneOf("Fritz"), all, 200},
		{"a member phone", phoneOf("emma"), []string{"req_ops"}, 404},
	} {
		_, page := r.as(t, tc.actor, http.MethodGet, "/v1/requests", nil)
		if got := names(page, "requests", "id"); !slices.Equal(got, tc.want) {
			t.Errorf("%s: %v, want %v", tc.name, got, tc.want)
		}
		if code, m := r.as(t, tc.actor, http.MethodGet, "/v1/requests/req_finance", nil); code != tc.hidden {
			t.Errorf("%s: %d %v, want %d", tc.name, code, m, tc.hidden)
		}
	}
	if code, m := r.as(t, phoneOf("Emma"), http.MethodPost, "/v1/requests/req_finance/dismiss", nil); code != http.StatusNotFound {
		t.Errorf("dismiss of a hidden request %d %v", code, m)
	}
}
