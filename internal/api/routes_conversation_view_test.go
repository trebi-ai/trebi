package api_test

import (
	"bufio"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/trebi-ai/trebi/internal/api"
	"github.com/trebi-ai/trebi/internal/runs"
	"github.com/trebi-ai/trebi/internal/store"
	"github.com/trebi-ai/trebi/internal/tools"
)

// appWindow is one window of the app with the chat panel open.
type appWindow struct {
	r        *viewRig
	actor    *tools.Actor
	base, id string
	calls    chan map[string]any
}

// send sends one message from the window.
func (w *appWindow) send(t *testing.T, key string) {
	t.Helper()
	body := map[string]any{"text": "show " + key, "idempotency_key": key, "view_id": w.id}
	if code, out := w.r.call(t, w.actor, http.MethodPost, strings.TrimSuffix(w.base, "view")+"messages", body); code != http.StatusCreated {
		t.Fatalf("send %d %v", code, out)
	}
}

// answer waits for the next call of the window and answers it.
func (w *appWindow) answer(t *testing.T) {
	t.Helper()
	select {
	case call := <-w.calls:
		code, out := w.r.call(t, w.actor, http.MethodPost, w.base+"/results", map[string]any{
			"view_id": w.id, "call_id": call["call_id"], "ok": true, "output": map[string]any{"window": w.id},
		})
		if code != http.StatusNoContent {
			t.Errorf("result %d %v", code, out)
		}
	case <-time.After(5 * time.Second):
		t.Errorf("window %s got no call", w.id)
	}
}

func TestConversationView(t *testing.T) {
	r := startViewRig(t)
	conv := newViewChat(t, r, nil)
	w := startViewPage(t, r, nil, conv, "w1")
	w.send(t, "k1")

	code, view := r.call(t, nil, http.MethodGet, w.base, nil)
	actions, _ := view["actions"].([]any)
	if code != http.StatusOK || view["open"] != true || view["view"] != "chores" || len(actions) != 1 {
		t.Fatalf("view %d %v", code, view)
	}
	if got := act(t, r, conv, w); got != "w1" {
		t.Errorf("act reached %q", got)
	}
	code, out := r.call(t, nil, http.MethodPost, w.base+"/actions", map[string]any{"name": "erase"})
	if code != http.StatusBadRequest {
		t.Errorf("unknown action: %d %v", code, out)
	}
}

func TestViewOnlyTheAsker(t *testing.T) {
	r := startViewRig(t)
	fritz, emma := phoneOf("Fritz"), phoneOf("Emma")
	conv := newViewChat(t, r, fritz)
	if code, out := r.call(t, fritz, http.MethodPatch, "/v1/conversations/"+conv, map[string]any{"people": map[string]any{"add": []string{"Emma"}}}); code != http.StatusOK {
		t.Fatalf("share %d %v", code, out)
	}
	// Both windows use one view id: the person keeps them apart.
	his := startViewPage(t, r, fritz, conv, "w1")
	hers := startViewPage(t, r, emma, conv, "w1")
	for _, step := range []struct {
		from *appWindow
		key  string
	}{{his, "k1"}, {hers, "k2"}} {
		step.from.send(t, step.key)
		if got := act(t, r, conv, step.from); got != "w1" {
			t.Errorf("%s: act gave %q", step.key, got)
		}
		if len(his.calls)+len(hers.calls) != 0 {
			t.Errorf("%s: the other window got a call", step.key)
		}
	}
	// A message that names no window ends the binding.
	if code, out := r.call(t, emma, http.MethodPost, "/v1/conversations/"+conv+"/messages", map[string]any{"text": "thanks", "idempotency_key": "k3"}); code != http.StatusCreated {
		t.Fatalf("send %d %v", code, out)
	}
	if got := act(t, r, conv, nil); got != "page_closed" {
		t.Errorf("after a message with no view id: %q", got)
	}
}

func TestViewClosedAndTimeout(t *testing.T) {
	r := &viewRig{}
	r.Server, r.base = startTestServerSeeded(t, api.Options{PageWait: 50 * time.Millisecond}, func(st *store.Store) { r.st = st })
	dir := t.TempDir()
	writeAgentFile(t, dir, "ops")
	code, ws := r.as(t, nil, http.MethodPost, "/v1/workspaces", map[string]any{"path": dir, "name": "view",
		"people": []map[string]any{{"name": "Fritz", "ids": []string{"ops@example.com"}, "role": "admin"}}})
	if r.ws, _ = ws["id"].(string); code != http.StatusCreated {
		t.Fatalf("workspace %d %v", code, ws)
	}
	conv := newViewChat(t, r, nil)
	if got := act(t, r, conv, nil); got != "page_closed" {
		t.Errorf("no window: %q", got)
	}
	startViewPage(t, r, nil, conv, "w1").send(t, "k1")
	if got := act(t, r, conv, nil); got != "page_timeout" {
		t.Errorf("no result: %q", got)
	}
}

func TestViewCallers(t *testing.T) {
	r := startViewRig(t)
	conv := newViewChat(t, r, nil)
	now := time.Now().UTC().Format(time.RFC3339Nano)
	own, other := strings.Repeat("a", 32), strings.Repeat("b", 32) // the two run tokens
	for token, chat := range map[string]string{own: conv, other: ""} {
		if _, err := r.st.DB().Exec(`INSERT INTO runs (id,workspace_id,job_id,kind,status,trace_id,started_at,updated_at,actor_token_hash,conversation_id)
			VALUES (?,?,?,'agent','running','t',?,?,?,?)`, "run-"+token[:8], r.ws, r.ops, now, now, runs.HashActorToken(token), chat); err != nil {
			t.Fatal(err)
		}
	}
	mine := "/v1/conversations/" + newViewChat(t, r, phoneOf("Fritz")) + "/view"
	view := "/v1/conversations/" + conv + "/view"
	attach := map[string]any{"view_id": "w1"}
	for _, tc := range []struct {
		name, token string
		actor       *tools.Actor
		method, url string
		body        any
		want        int
	}{
		{"the run of the chat reads the view", own, nil, http.MethodGet, view, nil, 200},
		{"the run of the chat acts", own, nil, http.MethodPost, view + "/actions", map[string]any{"name": "filter"}, 409},
		{"another run cannot read", other, nil, http.MethodGet, view, nil, 403},
		{"another run cannot act", other, nil, http.MethodPost, view + "/actions", map[string]any{"name": "filter"}, 403},
		{"a run is not a screen", own, nil, http.MethodPost, view, attach, 403},
		{"nor can it hold the stream", own, nil, http.MethodGet, view + "/stream?view_id=w1", nil, 403},
		{"nor answer a call", own, nil, http.MethodPost, view + "/results", attach, 403},
		{"a phone cannot act", "", phoneOf("Fritz"), http.MethodPost, mine + "/actions", map[string]any{"name": "filter"}, 403},
		{"a member does not reach a chat of another", "", phoneOf("Emma"), http.MethodPost, mine, attach, 404},
		{"an attach needs a view id", "", nil, http.MethodPost, view, map[string]any{}, 400},
	} {
		var code int
		var out map[string]any
		if tc.token != "" {
			code, out = doScoped(t, tc.method, r.base+tc.url, tc.token, tc.body)
		} else {
			code, out = r.call(t, tc.actor, tc.method, tc.url, tc.body)
		}
		if code != tc.want {
			t.Errorf("%s: %d %v, want %d", tc.name, code, out, tc.want)
		}
	}
	hers := newViewChat(t, r, phoneOf("Emma"))
	if code, out := r.call(t, phoneOf("Emma"), http.MethodPost, "/v1/conversations/"+hers+"/view", attach); code != http.StatusOK {
		t.Errorf("a member phone attaches: %d %v", code, out)
	}
}

func TestViewRunReach(t *testing.T) {
	r := startViewRig(t)
	conv := newViewChat(t, r, nil)
	now, token := time.Now().UTC().Format(time.RFC3339Nano), strings.Repeat("a", 32)
	if _, err := r.st.DB().Exec(`INSERT INTO runs (id,workspace_id,job_id,kind,status,trace_id,started_at,updated_at,actor_token_hash,conversation_id)
		VALUES ('run-view',?,?,'agent','running','t',?,?,?,?)`, r.ws, r.ops, now, now, runs.HashActorToken(token), conv); err != nil {
		t.Fatal(err)
	}
	ids := map[string]string{}
	for name, owner := range map[string]string{"mine": "agent:ops", "house": "assistant"} {
		code, m := r.call(t, nil, http.MethodPost, "/v1/artifacts", map[string]any{"workspace": r.ws, "name": name, "owner": owner,
			"files": []any{map[string]any{"path": "a.md", "content": "# " + name + "\n"}}})
		a, _ := m["artifact"].(map[string]any)
		if ids[name], _ = a["id"].(string); code != http.StatusCreated {
			t.Fatalf("save %d %v", code, m)
		}
	}
	w := startViewPage(t, r, nil, conv, "w1")
	w.send(t, "k1")
	shows := func(name string) {
		t.Helper()
		object := map[string]any{"type": "object"}
		if code, out := r.call(t, nil, http.MethodPost, w.base, map[string]any{"view_id": "w1", "view": "item", "title": name, "artifact_id": ids[name],
			"actions": []map[string]any{{"name": "open_item", "title": "Open", "input": object}}}); code != http.StatusOK {
			t.Fatalf("attach %d %v", code, out)
		}
	}
	view := r.base + "/v1/conversations/" + conv + "/view"
	open := func(name string) int {
		t.Helper()
		code, _ := doScoped(t, http.MethodPost, view+"/actions", token, map[string]any{"name": "open_item", "input": map[string]any{"artifact_id": ids[name]}})
		return code
	}

	shows("mine")
	if _, out := doScoped(t, http.MethodGet, view, token, nil); out["open"] != true || out["title"] != "mine" {
		t.Errorf("the view of an own item: %v", out)
	}
	if code := open("house"); code != http.StatusNotFound {
		t.Errorf("open an item of another owner: %d", code)
	}
	done := make(chan struct{})
	go func() { defer close(done); w.answer(t) }()
	if code := open("mine"); code != http.StatusOK {
		t.Errorf("open an own item: %d", code)
	}
	<-done

	shows("house")
	if _, out := doScoped(t, http.MethodGet, view, token, nil); out["open"] != false || out["title"] != "" {
		t.Errorf("the view of an item of another owner: %v", out)
	}
	if code := open("mine"); code != http.StatusNotFound {
		t.Errorf("an action on an item of another owner: %d", code)
	}
}

func TestSendNoteNotStored(t *testing.T) {
	r := startViewRig(t)
	conv := newViewChat(t, r, nil)
	startViewPage(t, r, nil, conv, "w1").send(t, "k1")
	var prompt string
	if err := r.st.DB().QueryRow(`SELECT prompt FROM event_queue ORDER BY created_at DESC LIMIT 1`).Scan(&prompt); err != nil {
		t.Fatal(err)
	}
	want := "show k1\n\n[trebi] Open in the app now: \"Chores of the week\" (chores). Chat " + conv + "."
	if !strings.HasPrefix(prompt, want) {
		t.Errorf("prompt %q", prompt)
	}
	_, page := r.call(t, nil, http.MethodGet, "/v1/conversations/"+conv+"/messages", nil)
	if got := names(page, "messages", "text"); len(got) != 1 || got[0] != "show k1" {
		t.Errorf("messages %v", got)
	}
}

// startViewPage attaches one filter action to a window and holds its stream.
func startViewPage(t *testing.T, r *viewRig, actor *tools.Actor, conv, id string) *appWindow {
	t.Helper()
	w := &appWindow{r: r, actor: actor, id: id, base: "/v1/conversations/" + conv + "/view", calls: make(chan map[string]any, 4)}
	srv := httptest.NewServer(http.HandlerFunc(func(rw http.ResponseWriter, req *http.Request) {
		if actor != nil {
			req = req.WithContext(tools.WithActor(req.Context(), *actor))
		}
		r.Root().ServeHTTP(rw, req)
	}))
	t.Cleanup(srv.Close)
	req, _ := http.NewRequestWithContext(t.Context(), http.MethodGet, srv.URL+"/v1/conversations/"+conv+"/view/stream?view_id="+id, nil)
	resp, err := http.DefaultClient.Do(req)
	if err != nil || resp.StatusCode != http.StatusOK {
		t.Fatalf("stream %v %v", resp, err)
	}
	lines := bufio.NewScanner(resp.Body)
	if !lines.Scan() || lines.Text() != ": open" {
		t.Fatalf("stream starts with %q", lines.Text())
	}
	done := make(chan struct{})
	go func() {
		defer close(done)
		for lines.Scan() {
			if data, ok := strings.CutPrefix(lines.Text(), "data: "); ok {
				var frame struct {
					PageCall map[string]any `json:"page_call"`
				}
				_ = json.Unmarshal([]byte(data), &frame)
				w.calls <- frame.PageCall
			}
		}
	}()
	t.Cleanup(func() { _ = resp.Body.Close(); <-done })
	code, out := r.call(t, actor, http.MethodPost, w.base, map[string]any{
		"view_id": id, "view": "chores", "title": "Chores\nof the week",
		"actions": []map[string]any{{"name": "filter", "title": "Filter", "input": map[string]any{"type": "object"}}},
	})
	if code != http.StatusOK || out["attach_id"] == "" {
		t.Fatalf("attach %d %v", code, out)
	}
	return w
}

// act runs the filter action as the agent, and gives the window that answered,
// or the error code.
func act(t *testing.T, r *viewRig, conv string, answers *appWindow) string {
	t.Helper()
	done := make(chan struct{})
	go func() {
		defer close(done)
		if answers != nil {
			answers.answer(t)
		}
	}()
	code, out := r.call(t, nil, http.MethodPost, "/v1/conversations/"+conv+"/view/actions", map[string]any{"name": "filter", "input": map[string]any{}})
	<-done
	if code != http.StatusOK {
		e, _ := out["error"].(map[string]any)
		s, _ := e["code"].(string)
		return s
	}
	output, _ := out["output"].(map[string]any)
	s, _ := output["window"].(string)
	return s
}

func newViewChat(t *testing.T, r *viewRig, actor *tools.Actor) string {
	t.Helper()
	code, c := r.call(t, actor, http.MethodPost, "/v1/conversations", map[string]any{"workspace": r.ws, "operator": "ops", "origin_channel": "web"})
	id, _ := c["id"].(string)
	if code != http.StatusCreated || id == "" {
		t.Fatalf("create %d %v", code, c)
	}
	return id
}
