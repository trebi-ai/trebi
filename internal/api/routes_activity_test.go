package api

import (
	"context"
	"encoding/json"
	"net/http"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	agentwire "github.com/trebi-ai/agent-wire"

	"github.com/trebi-ai/trebi/internal/apps"
	"github.com/trebi-ai/trebi/internal/assistant"
	"github.com/trebi-ai/trebi/internal/conversations"
	"github.com/trebi-ai/trebi/internal/dispatch"
	"github.com/trebi-ai/trebi/internal/runs"
	"github.com/trebi-ai/trebi/internal/tools"
	"github.com/trebi-ai/trebi/internal/waittest"
)

// local is the caller on this machine.
var local = tools.Actor{} //nolint:gochecknoglobals // test constant

type activityBody struct {
	Works []runs.Work `json:"works"`
}

// actions lists the state of each work with the verbs of its actions.
func (a activityBody) actions() string {
	var out []string
	for _, w := range a.Works {
		out = append(out, string(w.State)+":")
		for _, it := range w.Items {
			if it.Verb != "" {
				out = append(out, string(it.Verb))
			}
		}
	}
	return strings.Join(out, " ")
}

const emmaKey = "app:art1:person:Emma:cth_01ARZ3NDEKTSV4RRFFQ69G5FAV"

func TestConversationActivity(t *testing.T) {
	r := newChatRig(t)
	ctx := t.Context()

	agent := r.chat(t, r.agent, conversations.ChannelApp, emmaKey)
	run, err := r.s.runs.Create(ctx, r.runOpts(agent))
	if err != nil {
		t.Fatal(err)
	}
	r.s.runs.AddEvent(ctx, run.ID, "user", "launch", map[string]string{"text": "find prices", "origin": runs.OriginMessage, "delivery": "prompted"})
	// An event of an older version has no action.
	r.s.runs.AddEvent(ctx, run.ID, "tool", "wire", map[string]string{"id": "t0", "name": "Bash", "input": `{"command":"private-cmd"}`, "status": "started"})
	r.s.runs.AddEvent(ctx, run.ID, "tool", "wire", map[string]string{"id": "t1", "name": "WebSearch", "input": `{"query":"prices"}`, "status": "started", "verb": "search_web", "subject": "prices"})
	r.wake(t, agent)

	path := "/v1/conversations/" + agent.ID + "/activity"
	code, body := r.call(t, "Emma", http.MethodGet, path, "")
	var got activityBody
	if code != http.StatusOK || json.Unmarshal([]byte(body), &got) != nil {
		t.Fatalf("member: %d %s", code, body)
	}
	if want := "working: step search_web queued:"; got.actions() != want {
		t.Errorf("agent chat = %q, want %q", got.actions(), want)
	}
	for _, private := range []string{"private-cmd", `"input"`, `"output"`} {
		if strings.Contains(body, private) {
			t.Errorf("activity gives %s: %s", private, body)
		}
	}
	// Fritz is an admin, but the chat is of Emma.
	if code, body := r.call(t, "Fritz", http.MethodGet, path, ""); code != http.StatusNotFound {
		t.Errorf("chat of another person: %d %s", code, body)
	}

	// A member stream tells that the work changed, with no content.
	_, frames := r.call(t, "Emma", http.MethodGet, "/v1/stream?cursor=0", "")
	for _, want := range []string{"conversation.activity", `"run_id":"` + run.ID + `"`, `"status":"working"`} {
		if !strings.Contains(frames, want) {
			t.Errorf("member frames miss %s: %s", want, frames)
		}
	}
	if strings.Contains(frames, "prices") {
		t.Errorf("member frames give content: %s", frames)
	}

	assist := r.chat(t, "", "ui", "")
	if err := r.s.asstStore.Create(ctx, assistant.Record{ConversationID: assist.ID, WorkspaceID: r.home, Harness: "claude",
		Mode: assistant.ModeAsk, Status: assistant.StatusIdle, ActorTokenHash: runs.HashActorToken("t")}); err != nil {
		t.Fatal(err)
	}
	for _, e := range []assistant.Event{
		{Type: "user", Text: "read the file", Delivery: "prompted"},
		{Type: "tool", Tool: &assistant.Tool{ID: "a1", Name: "Read", Input: `{"file_path":"/tmp/notes.txt"}`, Status: "started"}},
		{Type: "tool", Tool: &assistant.Tool{ID: "a1", Status: "completed", Output: "private-text"}},
	} {
		if _, err := r.s.asstStore.AppendEvent(ctx, assist.ID, &e); err != nil {
			t.Fatal(err)
		}
	}
	got = activityBody{}
	r.get(t, "/v1/conversations/"+assist.ID+"/activity", &got)
	if want := "done: read_file"; got.actions() != want || got.Works[0].Items[0].Subject != "notes.txt" {
		t.Errorf("assistant chat = %+v, want %q", got.Works, want)
	}
}

func TestConversationStop(t *testing.T) {
	r := newChatRig(t)
	ctx := t.Context()
	r.s.runs.SetCLIDriver(agentwire.FakeDriver{NoSteer: true, Script: `trap 'stopped=1' TERM; read -r line; ` +
		`echo '{"type":"init","session_id":"s1"}'; while [ -z "$stopped" ]; do sleep 0.02; done; ` +
		`echo '{"type":"result","subtype":"error_during_execution","is_error":true,"text":"interrupted"}'; read -r next`})
	// working is what get and list say. It is "mixed" while they differ.
	working := func(c *conversations.Conversation) runs.WorkState {
		t.Helper()
		type row struct {
			ID      string         `json:"id"`
			Working runs.WorkState `json:"working"`
		}
		var one row
		var list struct {
			Conversations []row `json:"conversations"`
		}
		r.get(t, "/v1/conversations/"+c.ID, &one)
		r.get(t, "/v1/conversations?workspace="+r.home, &list)
		if !slices.Contains(list.Conversations, one) {
			return "mixed"
		}
		return one.Working
	}
	stop := func(c *conversations.Conversation, want int) {
		t.Helper()
		if code, body := r.as(t, local, http.MethodPost, "/v1/conversations/"+c.ID+"/interrupt", ""); code != want {
			t.Fatalf("interrupt: %d %s, want %d", code, body, want)
		}
	}

	live := r.chat(t, r.agent, "ui", "live")
	opts := runs.LaunchOpts{CreateOpts: r.runOpts(live), Prompt: "go"}
	opts.KeepAliveMS, opts.WorkingDir = 60_000, t.TempDir()
	run, _, err := r.s.runs.CreateAndLaunch(ctx, opts)
	if err != nil {
		t.Fatal(err)
	}
	waittest.Until(t, "the turn", func() bool { return working(live) == runs.WorkWorking })
	stop(live, http.StatusNoContent)
	// The run stays in its keep-alive, and the chat is not busy.
	waittest.Until(t, "the idle chat", func() bool { return working(live) == "" })
	if got, err := r.s.runs.Get(ctx, run.ID); err != nil || got.Status != runs.StatusRunning {
		t.Fatalf("run = %+v, %v", got, err)
	}
	stop(live, http.StatusConflict)

	queued := r.chat(t, r.agent, "ui", "queued")
	r.wake(t, queued)
	if got := working(queued); got != runs.WorkQueued {
		t.Fatalf("working = %q", got)
	}
	stop(queued, http.StatusNoContent)
	pending, err := r.s.queue.List(ctx, dispatch.ListOpts{Status: string(dispatch.QueuePending)})
	if err != nil || len(pending) != 0 || working(queued) != "" {
		t.Fatalf("pending = %+v, %v", pending, err)
	}
	stop(queued, http.StatusConflict)
}

func TestRunActivity(t *testing.T) {
	r := newChatRig(t)
	ctx := t.Context()
	run, err := r.s.runs.Create(ctx, runs.CreateOpts{WorkspaceID: r.home, JobID: r.agent, JobName: "cmo", Kind: runs.KindAgent, Harness: "claude"})
	if err != nil {
		t.Fatal(err)
	}
	r.s.runs.AddEvent(ctx, run.ID, "error", "agent", map[string]string{"message": "no price list", "class": "reported"})
	if err := r.s.runs.TerminateTurn(ctx, run.ID, 0, runs.StatusFailed, runs.EndResult, nil); err != nil {
		t.Fatal(err)
	}
	other, err := r.s.runs.Create(ctx, runs.CreateOpts{WorkspaceID: r.side, JobID: "agt_other", JobName: "other", Kind: runs.KindAgent, Harness: "claude"})
	if err != nil {
		t.Fatal(err)
	}
	path := "/v1/runs/" + run.ID + "/activity"
	for _, tc := range []struct {
		person, path string
		code         int
		want         string
	}{
		{"Emma", path, http.StatusOK, `"state":"failed"`},
		{"Emma", path, http.StatusOK, `"why":"The agent said: no price list"`},
		{"Emma", "/v1/runs/" + other.ID + "/activity", http.StatusNotFound, "not_found"},
	} {
		if code, body := r.call(t, tc.person, http.MethodGet, tc.path, ""); code != tc.code || !strings.Contains(body, tc.want) {
			t.Errorf("%s %s: %d %s, want %d %s", tc.person, tc.path, code, body, tc.code, tc.want)
		}
	}
	if _, err := r.st.DB().Exec(`UPDATE runs SET pruned_at='2026-12-22T00:00:00Z' WHERE id=?`, run.ID); err != nil {
		t.Fatal(err)
	}
	if code, body := r.call(t, "Emma", http.MethodGet, path, ""); code != http.StatusGone {
		t.Errorf("pruned: %d %s", code, body)
	}
}

func TestHealthAdminURL(t *testing.T) {
	r := newPhoneRig(t)
	addr, err := r.s.ListenAndServe("127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		if err := r.s.Shutdown(context.Background()); err != nil {
			t.Errorf("shutdown: %v", err)
		}
	})
	_, port, _ := strings.Cut(addr, ":")
	tailnet := t.TempDir()
	script := "#!/bin/sh\nif [ \"$1\" = status ]; then echo '{\"Self\":{\"DNSName\":\"mini.tail1234.ts.net.\"}}'; else echo null; fi\n"
	if err := os.WriteFile(filepath.Join(tailnet, "tailscale"), []byte(script), 0o755); err != nil { //nolint:gosec // the stand-in must run
		t.Fatal(err)
	}
	phone := func(person string) tools.Actor {
		return tools.Actor{Kind: tools.ActorMobile, Name: "mobile:phone", Scopes: []string{"full"}, Person: person}
	}
	for _, tc := range []struct {
		name, host, bin string
		caller          tools.Actor
		want            bool
	}{
		{"admin phone", "0.0.0.0", tailnet, phone("Fritz"), true},
		{"tailnet bind", "100.101.102.103", tailnet, phone("Fritz"), true},
		{"member", "0.0.0.0", tailnet, phone("Emma"), false},
		{"this machine only", "127.0.0.1", tailnet, phone("Fritz"), false},
		{"local network only", "192.168.1.5", tailnet, phone("Fritz"), false},
		{"no tailnet", "0.0.0.0", t.TempDir(), phone("Fritz"), false},
		{"no phone", "0.0.0.0", tailnet, local, false},
	} {
		if err := os.WriteFile(filepath.Join(os.Getenv("TREBI_HOME"), "config.yaml"), []byte("api:\n  host: "+tc.host+"\n"), 0o644); err != nil {
			t.Fatal(err)
		}
		r.s.BindAppsListener(apps.NewListener(nil, nil, apps.ListenerOptions{Tailnet: apps.NewTailnet(tc.bin)}))
		_, body := r.as(t, tc.caller, http.MethodGet, "/v1/system/health", "")
		if got := strings.Contains(body, `"admin_url":"http://mini.tail1234.ts.net:`+port+`"`); got != tc.want || (!tc.want && strings.Contains(body, "admin_url")) {
			t.Errorf("%s: %s", tc.name, body)
		}
	}
}

// chatRig is a phone rig with the agent cmo in home-ws.
type chatRig struct {
	phoneRig
	agent string
}

func newChatRig(t *testing.T) chatRig {
	t.Helper()
	r := chatRig{phoneRig: newPhoneRig(t)}
	write := func(path, content string, mode os.FileMode) {
		t.Helper()
		if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(path, []byte(content), mode); err != nil {
			t.Fatal(err)
		}
	}
	write(filepath.Join(os.Getenv("TREBI_HOME"), "config.yaml"), "tools:\n  claude: {enabled: true}\n", 0o644)
	bin := t.TempDir()
	write(filepath.Join(bin, "claude"), "#!/bin/sh\nexit 0\n", 0o755)
	t.Setenv("PATH", bin+string(os.PathListSeparator)+os.Getenv("PATH"))
	ws, err := r.s.ws.Get(t.Context(), r.home)
	if err != nil {
		t.Fatal(err)
	}
	write(filepath.Join(ws.Path, "agents", "cmo", "AGENT.md"), "---\ndescription: Test agent.\nharness: claude\ncontacts: [emma@example.com]\n---\n\nRun.\n", 0o644)
	if err := r.s.ws.RebuildIndex(t.Context(), ws); err != nil {
		t.Fatal(err)
	}
	agent, err := r.s.findAgentRow(t.Context(), r.home, "cmo")
	if err != nil {
		t.Fatal(err)
	}
	r.agent = agent.ID
	t.Cleanup(func() {
		r.s.runs.CloseCLIRuns(context.Background())
		waittest.Until(t, "the sessions to end", func() bool { return r.s.runs.CLIActiveCount() == 0 })
		if err := r.s.Shutdown(context.Background()); err != nil {
			t.Errorf("shutdown: %v", err)
		}
	})
	return r
}

// chat makes a chat of the agent. An empty operator makes an assistant chat.
func (r chatRig) chat(t *testing.T, operator, channel, key string) *conversations.Conversation {
	t.Helper()
	c, err := r.s.conv.Create(t.Context(), conversations.CreateOpts{Workspace: r.home, OperatorID: operator, OriginChannel: channel, Key: key})
	if err != nil {
		t.Fatal(err)
	}
	return c
}

func (r chatRig) runOpts(c *conversations.Conversation) runs.CreateOpts {
	return runs.CreateOpts{
		WorkspaceID: r.home, JobID: r.agent, JobName: "cmo", Kind: runs.KindAgent, Harness: "claude",
		ConversationID: c.ID, ConversationKey: c.Key,
	}
}

func (r chatRig) wake(t *testing.T, c *conversations.Conversation) {
	t.Helper()
	if err := r.s.queue.Enqueue(t.Context(), &dispatch.QueueItem{
		Connector: conversations.ConnectorConversation, WorkspaceID: r.home, JobID: r.agent, JobName: "cmo",
		Kind: runs.KindAgent, ConversationKey: c.Key, Prompt: "go", Status: dispatch.QueuePending,
	}); err != nil {
		t.Fatal(err)
	}
}

// get decodes a 200 answer of a caller on this machine.
func (r chatRig) get(t *testing.T, path string, out any) {
	t.Helper()
	code, body := r.as(t, local, http.MethodGet, path, "")
	if code != http.StatusOK {
		t.Fatalf("%s: %d %s", path, code, body)
	}
	if err := json.Unmarshal([]byte(body), out); err != nil {
		t.Fatal(err)
	}
}
