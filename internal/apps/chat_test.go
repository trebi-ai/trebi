package apps

import (
	"bufio"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	agentwire "github.com/trebi-ai/agent-wire"
	core "github.com/trebi-ai/trebi-artifacts"

	"github.com/trebi-ai/trebi/internal/artifacts"
	"github.com/trebi-ai/trebi/internal/assistant"
	"github.com/trebi-ai/trebi/internal/assistant/wire"
	"github.com/trebi-ai/trebi/internal/config"
	"github.com/trebi-ai/trebi/internal/conversations"
	"github.com/trebi-ai/trebi/internal/home"
	"github.com/trebi-ai/trebi/internal/waittest"
	"github.com/trebi-ai/trebi/internal/workspaces"
)

// A prompt with "slow" gets no result. A prompt with "nocount" gets no token count.
const chatScript = `while IFS= read -r line; do
echo '{"type":"init","session_id":"fake-vendor-1"}'
echo '{"type":"assistant","text":"Working"}'
case "$line" in *slow*) continue ;; esac
case "$line" in *erase*)
echo '{"type":"tool","id":"t1","name":"mcp__app__change","input":{"id":"record.car.remove"}}'
echo '{"type":"permission","id":"p1","tool":"mcp__app__change","question":"Allow?"}'
read -r _ ;;
esac
case "$line" in *nocount*) ;; *) echo '{"type":"usage","input":100,"output":50}' ;; esac
echo '{"type":"result","subtype":"success"}'
done`

type chatMemory struct{}

func (chatMemory) Render(context.Context, string) (string, error) { return "", nil }
func (chatMemory) OpenPermissionTimeout(context.Context, string, string, string) error {
	return nil
}

type readyClaude struct{}

func (readyClaude) HarnessOptions(context.Context) []assistant.HarnessOption {
	return []assistant.HarnessOption{{Name: "claude", Label: "Claude", Status: assistant.HarnessReady}}
}

type chatRig struct {
	*approvalRig
	chats *Chats
	conv  *conversations.Service
	mgr   *assistant.Manager
	ws    string
	app   string
}

// call runs one chat method as the viewer of the id.
func (r *chatRig) call(t *testing.T, viewer, method string, args, out any) error {
	t.Helper()
	raw, err := json.Marshal(args)
	if err != nil {
		t.Fatal(err)
	}
	res, err := r.chats.Call(context.Background(), artifacts.AppPage{ArtifactID: r.app, Viewer: chatViewer(viewer)}, method, raw)
	if err != nil || out == nil {
		return err
	}
	if raw, err = json.Marshal(res); err != nil {
		t.Fatal(err)
	}
	return json.Unmarshal(raw, out)
}

func (r *chatRig) open(t *testing.T, viewer string) string {
	t.Helper()
	var th core.ChatThread
	if err := r.call(t, viewer, core.ChatOpen, core.ChatOpenArgs{}, &th); err != nil {
		t.Fatal(err)
	}
	return th.Thread
}

func (r *chatRig) send(t *testing.T, viewer, thread, text string) error {
	t.Helper()
	return r.call(t, viewer, core.ChatSend, core.ChatSendArgs{Thread: thread, Text: text}, nil)
}

// turn sends text and waits for the usage of the turn.
func (r *chatRig) turn(t *testing.T, viewer, thread, text string) {
	t.Helper()
	before := r.used(t)
	if err := r.send(t, viewer, thread, text); err != nil {
		t.Fatal(err)
	}
	waittest.Until(t, "the usage of the turn", func() bool { return r.used(t) > before })
}

// used is the tokens and turns of the app today.
func (r *chatRig) used(t *testing.T) int {
	t.Helper()
	tokens, turns, err := r.chats.usage(context.Background(), r.app, chatAllViewers, time.Now().UTC())
	if err != nil {
		t.Fatal(err)
	}
	return tokens + turns
}

func (r *chatRig) conversationOf(t *testing.T, viewer, thread string) *conversations.Conversation {
	t.Helper()
	c, err := r.conv.GetByKey(context.Background(), r.ws, threadPrefix(r.app, viewer)+thread)
	if err != nil {
		t.Fatal(err)
	}
	return c
}

func TestChatsOpenSendHistory(t *testing.T) {
	r := newChatRig(t, map[string]any{"network": true}, ChatOptions{})

	var options core.ChatOptionsResult
	if err := r.call(t, "", core.ChatOptions, struct{}{}, &options); err != nil {
		t.Fatal(err)
	}
	if len(options.Options) != 1 || options.Options[0].Status != "ready" || options.Fixed || options.Tools != "none" {
		t.Fatalf("options %+v", options)
	}
	for _, args := range []core.ChatOpenArgs{{Harness: "fake"}, {Model: "haiku"}, {Effort: "high"}} {
		if err := r.call(t, "", core.ChatOpen, args, nil); !errors.Is(err, artifacts.ErrNotAllowed) {
			t.Fatalf("a choice outside the options %+v: %v", args, err)
		}
	}

	var th core.ChatThread
	if err := r.call(t, "", core.ChatOpen, core.ChatOpenArgs{Title: "Dinner", Model: "opus"}, &th); err != nil {
		t.Fatal(err)
	}
	if th.Harness != "claude" || th.Model != "opus" || th.Status != "idle" || th.Title != "Dinner" {
		t.Fatalf("thread %+v", th)
	}
	r.turn(t, "", th.Thread, "What is for dinner?")

	var history core.ChatHistoryResult
	if err := r.call(t, "", core.ChatHistory, core.ChatHistoryArgs{Thread: th.Thread}, &history); err != nil {
		t.Fatal(err)
	}
	types := map[string]string{}
	for _, f := range history.Frames {
		types[f.Type] += f.Text
	}
	if types["user"] != "What is for dinner?" || types["assistant"] != "Working" || history.Next == 0 {
		t.Fatalf("frames %+v", history)
	}
	var threads core.ChatThreadsResult
	if err := r.call(t, "", core.ChatThreads, struct{}{}, &threads); err != nil {
		t.Fatal(err)
	}
	if len(threads.Threads) != 1 || threads.Threads[0].Thread != th.Thread {
		t.Fatalf("threads %+v", threads)
	}

	owned, next, err := r.chats.Threads(context.Background(), r.app, "", conversations.ListOpts{})
	if err != nil || next != "" || len(owned) != 1 || owned[0].Viewer != "owner" || owned[0].ID != th.Thread {
		t.Fatalf("owner list %+v %q %v", owned, next, err)
	}
	if err := r.chats.Delete(context.Background(), r.app, th.Thread); err != nil {
		t.Fatal(err)
	}
	if err := r.chats.Delete(context.Background(), r.app, th.Thread); !errors.Is(err, artifacts.ErrNotFound) {
		t.Fatalf("delete twice: %v", err)
	}
}

func TestChatsViewerRules(t *testing.T) {
	r := newChatRig(t, map[string]any{"network": true, "tools": "read"}, ChatOptions{})
	mine, theirs := r.open(t, ""), r.open(t, "person:Ana")

	for _, c := range []struct {
		name, viewer, method string
		args                 any
	}{
		{"a viewer reads the thread of the owner", "person:Ana", core.ChatHistory, core.ChatHistoryArgs{Thread: mine}},
		{"a viewer sends to the thread of the owner", "person:Ana", core.ChatSend, core.ChatSendArgs{Thread: mine, Text: "hi"}},
		{"the owner sends to the thread of a viewer", "", core.ChatSend, core.ChatSendArgs{Thread: theirs, Text: "hi"}},
		{"a viewer answers", "person:Ana", core.ChatAnswer, core.ChatAnswerArgs{Thread: theirs, PermissionID: "p", Decision: "allow_once"}},
		{"a bad id", "", core.ChatHistory, core.ChatHistoryArgs{Thread: "../x"}},
	} {
		if err := r.call(t, c.viewer, c.method, c.args, nil); !errors.Is(err, artifacts.ErrNotAllowed) {
			t.Errorf("%s: %v", c.name, err)
		}
	}
	var invalid *artifacts.InvalidError
	err := r.call(t, "", core.ChatAnswer, core.ChatAnswerArgs{Thread: mine, PermissionID: "p", Decision: "allow_session"}, nil)
	if !errors.As(err, &invalid) {
		t.Fatalf("allow_session: %v", err)
	}
	var threads core.ChatThreadsResult
	if err := r.call(t, "person:Ana", core.ChatThreads, struct{}{}, &threads); err != nil || len(threads.Threads) != 1 || threads.Threads[0].Thread != theirs {
		t.Fatalf("threads of the viewer %+v %v", threads, err)
	}
	r.turn(t, "person:Ana", theirs, "hi")
	events, err := r.mgr.Events(context.Background(), r.conversationOf(t, "person:Ana", theirs).ID, 0, 50)
	if err != nil {
		t.Fatal(err)
	}
	if !slices.ContainsFunc(events, func(e assistant.Event) bool {
		return e.Type == "user" && e.Text == "hi" && strings.Contains(e.Prompt, "From Ana on the private network")
	}) {
		t.Fatalf("events %+v", events)
	}

	closed := newChatRig(t, map[string]any{}, ChatOptions{})
	if err := closed.call(t, "person:Ana", core.ChatOptions, struct{}{}, nil); !errors.Is(err, artifacts.ErrNotAllowed) {
		t.Fatalf("a viewer of an app with no network chat: %v", err)
	}
}

// A guest chats only when the app allows the chat on the private network. Each guest keeps its own threads, and all guests share one daily limit.
func TestGuestChat(t *testing.T) {
	closed := newChatRig(t, map[string]any{}, ChatOptions{})
	if err := closed.call(t, "guest:s1", core.ChatOptions, struct{}{}, nil); !errors.Is(err, artifacts.ErrNotAllowed) {
		t.Fatalf("a guest of an app with no network chat: %v", err)
	}
	r := newChatRig(t, map[string]any{"network": true, "daily_tokens": 1000}, ChatOptions{})
	mine := r.open(t, "guest:s1")
	r.turn(t, "guest:s1", mine, "one")
	r.turn(t, "guest:s1", mine, "two")
	other := r.open(t, "guest:s2")
	if err := r.send(t, "guest:s2", other, "three"); !isRateLimit(err) {
		t.Fatalf("another guest after a quarter: %v", err)
	}
	if err := r.call(t, "guest:s2", core.ChatHistory, core.ChatHistoryArgs{Thread: mine}, nil); !errors.Is(err, artifacts.ErrNotAllowed) {
		t.Fatalf("the thread of another guest: %v", err)
	}
	if err := r.call(t, "guest:s1", core.ChatAnswer, core.ChatAnswerArgs{Thread: mine, PermissionID: "p", Decision: "allow_once"}, nil); !errors.Is(err, artifacts.ErrNotAllowed) {
		t.Fatalf("a guest answers: %v", err)
	}
	var threads core.ChatThreadsResult
	if err := r.call(t, "guest:s2", core.ChatThreads, struct{}{}, &threads); err != nil || len(threads.Threads) != 1 || threads.Threads[0].Thread != other {
		t.Fatalf("threads of the other guest %+v %v", threads, err)
	}
}

func TestChatsLimits(t *testing.T) {
	t.Run("sends each minute", func(t *testing.T) {
		r := newChatRig(t, map[string]any{}, ChatOptions{SendsPerMinute: 2})
		thread := r.open(t, "")
		r.turn(t, "", thread, "one")
		r.turn(t, "", thread, "two")
		if err := r.send(t, "", thread, "three"); !isRateLimit(err) {
			t.Fatalf("third send: %v", err)
		}
	})
	t.Run("daily tokens", func(t *testing.T) {
		r := newChatRig(t, map[string]any{"daily_tokens": 100}, ChatOptions{})
		thread := r.open(t, "")
		r.turn(t, "", thread, "one")
		if err := r.send(t, "", thread, "two"); !isRateLimit(err) {
			t.Fatalf("after the cap: %v", err)
		}
	})
	t.Run("turns with no token count", func(t *testing.T) {
		r := newChatRig(t, map[string]any{"daily_turns": 1}, ChatOptions{})
		thread := r.open(t, "")
		r.turn(t, "", thread, "nocount")
		if err := r.send(t, "", thread, "two"); !isRateLimit(err) {
			t.Fatalf("after the cap: %v", err)
		}
	})
	t.Run("a quarter for a viewer", func(t *testing.T) {
		r := newChatRig(t, map[string]any{"network": true, "daily_tokens": 1000}, ChatOptions{})
		theirs := r.open(t, "person:Ana")
		r.turn(t, "person:Ana", theirs, "one")
		r.turn(t, "person:Ana", theirs, "two")
		if err := r.send(t, "person:Ana", theirs, "three"); !isRateLimit(err) {
			t.Fatalf("viewer after a quarter: %v", err)
		}
		r.turn(t, "", r.open(t, ""), "one")
	})
}

func TestChatsPool(t *testing.T) {
	r := newChatRig(t, map[string]any{}, ChatOptions{})
	for range 2 {
		thread := r.open(t, "")
		if err := r.send(t, "", thread, "slow"); err != nil {
			t.Fatal(err)
		}
		id := r.conversationOf(t, chatOwner, thread).ID
		waittest.Until(t, "the turn runs", func() bool {
			rec, err := assistant.NewStore(r.st).Get(context.Background(), id)
			return err == nil && rec.Status == assistant.StatusRunning
		})
	}
	third := r.open(t, "")
	args := core.ChatSendArgs{Thread: third, Text: "three", IdempotencyKey: "k1"}
	if err := r.call(t, "", core.ChatSend, args, nil); !isRateLimit(err) {
		t.Fatalf("third live thread of the app: %v", err)
	}
	// A retry after a slot is free sends the message.
	var list core.ChatThreadsResult
	if err := r.call(t, "", core.ChatThreads, struct{}{}, &list); err != nil {
		t.Fatal(err)
	}
	for _, th := range list.Threads {
		if th.Thread != third {
			if err := r.call(t, "", core.ChatClose, core.ChatThreadArgs{Thread: th.Thread}, nil); err != nil {
				t.Fatal(err)
			}
			break
		}
	}
	var sent core.ChatSendResult
	if err := r.call(t, "", core.ChatSend, args, &sent); err != nil || sent.Delivery == "" {
		t.Fatalf("the retry: %+v %v", sent, err)
	}
	drawer, err := r.conv.Create(context.Background(), conversations.CreateOpts{Workspace: r.ws, OriginChannel: conversations.ChannelUI,
		Activate: &conversations.Address{Connector: conversations.ChannelUI, Room: "ui-1"}})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := r.mgr.Prompt(context.Background(), drawer.ID, wire.PromptInput{Text: "hi", Connector: conversations.ChannelUI, Room: "ui-1"}); err != nil {
		t.Fatalf("the assistant: %v", err)
	}
}

func TestChatsStreamNoGap(t *testing.T) {
	r := newChatRig(t, map[string]any{}, ChatOptions{PingEvery: 10 * time.Millisecond})
	thread := r.open(t, "")
	id := r.conversationOf(t, chatOwner, thread).ID
	r.store(t, id, "one")
	g := &gapEngine{chatEngine: r.chats.engine, events: make(chan assistant.Event, 8)}
	g.during = func() {
		g.events <- assistant.Event{Type: "assistant", Text: "old delta", Delta: true}
		g.events <- r.store(t, id, "two")
	}
	r.chats.engine = g
	s := openChatSSE(t, r.serveStream(t)+"?thread="+thread)
	want := func(texts ...string) {
		t.Helper()
		for _, text := range texts {
			if f := s.frame(); f.Text != text {
				t.Fatalf("frame %+v, want %q", f, text)
			}
		}
	}
	want("one", "two")
	g.events <- r.store(t, id, "three")
	want("three")
	r.store(t, id, "dropped") // a slow stream lost it
	g.events <- r.store(t, id, "four")
	want("dropped", "four")
	r.store(t, id, "last") // no event follows it, so the ping reads it
	want("last")
	s.until(": ping")
	// The stream ends when a new version waits for a person.
	nextVersion(t, r.appServices, r.app, chatFiles(t, map[string]any{"options": []any{map[string]any{"harness": "claude", "models": []string{"haiku"}}}}), agentOrigin)
	for s.lines.Scan() {
	}
	if err := s.lines.Err(); err != nil {
		t.Fatalf("the stream stayed open: %v", err)
	}
}

func TestChatsPageCall(t *testing.T) {
	r := newChatRig(t, map[string]any{"network": true}, ChatOptions{})
	ctx := context.Background()
	thread := r.open(t, "")
	id := r.conversationOf(t, chatOwner, thread).ID
	attach := core.ChatAttachArgs{Thread: thread, View: "cars", Actions: []core.PageAction{{Name: "open_view", Title: "Open a view"}}}
	input := json.RawMessage(`{"view":"hidden-value"}`)
	closed := func(when string) {
		t.Helper()
		if _, err := r.chats.PageCall(ctx, id, "open_view", input); !errors.Is(err, ErrPageClosed) {
			t.Fatalf("%s: %v", when, err)
		}
	}
	closed("with no attach")
	var first, second core.ChatAttachResult
	if err := r.call(t, "", core.ChatAttach, attach, &first); err != nil {
		t.Fatal(err)
	}
	closed("with no stream")
	url := r.serveStream(t) + "?thread=" + thread
	s := openChatSSE(t, url)
	if actions, view := r.chats.PageActions(id); len(actions) != 1 || view != "cars" {
		t.Fatal(actions, view)
	}

	run := func(attachID string) {
		t.Helper()
		done := make(chan error, 1)
		go func() {
			out, err := r.chats.PageCall(ctx, id, "open_view", input)
			if err == nil && (!out.OK || string(out.Output) != `"done"`) {
				err = fmt.Errorf("result %+v", out)
			}
			done <- err
		}()
		f := s.frame()
		if f.Type != "page_action" || f.Seq != 0 || f.PageCall == nil || f.PageCall.AttachID != attachID || string(f.PageCall.Input) != string(input) {
			t.Fatalf("frame %+v", f)
		}
		if err := r.call(t, "", core.ChatPageResult, core.ChatPageResultArgs{Thread: thread, CallID: f.PageCall.CallID, OK: true, Output: json.RawMessage(`"done"`)}, nil); err != nil {
			t.Fatal(err)
		}
		if err := <-done; err != nil {
			t.Fatal(err)
		}
	}
	run(first.AttachID)
	if err := r.call(t, "", core.ChatAttach, attach, &second); err != nil {
		t.Fatal(err)
	}
	run(second.AttachID)

	var invalid *artifacts.InvalidError
	if _, err := r.chats.PageCall(ctx, id, "erase", nil); !errors.As(err, &invalid) {
		t.Fatalf("an action that the page does not have: %v", err)
	}
	if err := r.call(t, "", core.ChatPageResult, core.ChatPageResultArgs{Thread: thread, CallID: "pcl_gone", OK: true}, nil); err != nil {
		t.Fatalf("a result of an ended call: %v", err)
	}
	if err := r.call(t, "person:Ana", core.ChatAttach, attach, nil); !errors.Is(err, artifacts.ErrNotAllowed) {
		t.Fatalf("a viewer attaches to the thread of the owner: %v", err)
	}
	for name, actions := range map[string][]core.PageAction{
		"a bad name":   {{Name: "Open", Title: "x"}},
		"two times":    {{Name: "a", Title: "x"}, {Name: "a", Title: "x"}},
		"not a schema": {{Name: "a", Title: "x", Input: json.RawMessage(`[1]`)}},
		"too many":     make([]core.PageAction, maxPageActions+1),
	} {
		if err := r.call(t, "", core.ChatAttach, core.ChatAttachArgs{Thread: thread, Actions: actions}, nil); !errors.As(err, &invalid) {
			t.Errorf("%s: %v", name, err)
		}
	}

	r.chats.pages.wait = time.Millisecond
	if _, err := r.chats.PageCall(ctx, id, "open_view", input); !errors.Is(err, ErrPageTimeout) {
		t.Fatalf("no answer: %v", err)
	}
	lines, _, err := r.apps.AppLog().Read(ctx, r.app, LogQuery{Sources: []string{SourceTrebi}, Thread: thread})
	if err != nil {
		t.Fatal(err)
	}
	raw, err := json.Marshal(lines)
	if err != nil {
		t.Fatal(err)
	}
	if len(lines) != 5 || lines[0].Event != "page_action.call" || lines[0].Op != "page.open_view" || strings.Contains(string(raw), "hidden-value") {
		t.Fatalf("log %s", raw)
	}

	s.close()
	waittest.Until(t, "the stream ends", func() bool { actions, _ := r.chats.PageActions(id); return actions == nil })
	closed("after the stream")
	// A page opens its stream again and does not attach again.
	openChatSSE(t, url)
	if actions, _ := r.chats.PageActions(id); len(actions) != 1 {
		t.Fatal("the attach is gone")
	}
}

func TestChatsProfile(t *testing.T) {
	for _, c := range []struct {
		tools   string
		servers int
	}{{"none", 0}, {"read", 1}} {
		r := newChatRig(t, map[string]any{"tools": c.tools, "instructions": "chat.md"}, ChatOptions{})
		conv := r.conversationOf(t, chatOwner, r.open(t, ""))
		p, ok, err := r.chats.Profile(context.Background(), conv, "tok")
		if err != nil || !ok {
			t.Fatal(ok, err)
		}
		if p.WorkingDir != home.AppChatDir(r.app) || !p.Only || !p.Headless || p.PoolKey != "app:"+r.app || p.PoolCap != 2 || p.PoolMax != 4 ||
			!strings.Contains(p.Instructions, "the app Pantry") || !strings.Contains(p.Instructions, "Use short words.") {
			t.Fatalf("profile %+v", p)
		}
		if len(p.MCPServers) != c.servers || len(p.AllowTools) != 3*c.servers {
			t.Fatalf("tools %s: %+v", c.tools, p)
		}
		if c.servers == 1 && (p.MCPServers[0].URL != "http://127.0.0.1:1/v1/apps/"+r.app+"/mcp" || p.MCPServers[0].Headers["X-Trebi-Run-Token"] != "tok") {
			t.Fatalf("server %+v", p.MCPServers[0])
		}
		if _, ok, err := r.chats.Profile(context.Background(), &conversations.Conversation{OriginChannel: conversations.ChannelUI}, "tok"); ok || err != nil {
			t.Fatal("a profile for the assistant", err)
		}
	}
}

func TestChatsForgetRemovedApp(t *testing.T) {
	r := newChatRig(t, map[string]any{}, ChatOptions{})
	thread := r.open(t, "")
	r.turn(t, "", thread, "one")
	id := r.conversationOf(t, chatOwner, thread).ID
	// The exit of the session ends the turn again. It adds nothing.
	if err := r.mgr.Close(context.Background(), id); err != nil {
		t.Fatal(err)
	}
	waittest.Until(t, "the session ends", func() bool { return !r.mgr.Live(id) })
	if used := r.used(t); used != 150 {
		t.Fatalf("used %d", used)
	}

	if err := r.art.Delete(context.Background(), r.app); err != nil {
		t.Fatal(err)
	}
	waittest.Until(t, "the threads go", func() bool {
		_, err := r.conv.Get(context.Background(), id)
		return errors.Is(err, conversations.ErrNotFound)
	})
	var events, usage int
	if err := r.st.DB().QueryRow(`SELECT (SELECT COUNT(*) FROM event_log WHERE topic='conversation.deleted' AND entity_id=?),
		(SELECT COUNT(*) FROM app_chat_usage)`, id).Scan(&events, &usage); err != nil {
		t.Fatal(err)
	}
	if events != 1 || usage != 0 {
		t.Fatalf("events %d, usage rows %d", events, usage)
	}
}

func TestFrameOf(t *testing.T) {
	tool := assistant.Event{Type: "tool", Tool: &assistant.Tool{ID: "1", Name: "call", Input: `{"a":1}`, Output: "secret", Paths: []string{"/p"}}}
	perm := assistant.Event{Type: "permission", Perm: &assistant.Permission{ID: "p", Tool: "call", Input: "secret"}}
	for _, c := range []struct {
		name  string
		event assistant.Event
		owner bool
		want  string // the frame as JSON; empty for a dropped event
	}{
		{"user with no prompt", assistant.Event{Type: "user", Text: "hi", Prompt: "full", Attachments: []string{"u"}}, true, `{"seq":0,"type":"user","text":"hi"}`},
		{"tool of the owner", tool, true, `{"seq":0,"type":"tool","tool":{"id":"1","name":"call","status":"","input":{"a":1},"output":"secret"}}`},
		{"tool of a viewer", tool, false, `{"seq":0,"type":"tool","tool":{"id":"1","name":"call","status":""}}`},
		{"question of the owner", perm, true, `{"seq":0,"type":"permission","permission":{"id":"p","tool":"call","question":"","options":["allow_once","deny"]}}`},
		{"question of a viewer", perm, false, ""},
		{"answer", assistant.Event{Type: "answer", Answer: &assistant.Answer{PermissionID: "p", Decision: "deny", By: "user"}}, false,
			`{"seq":0,"type":"answer","answer":{"permission_id":"p","decision":"deny","by":"owner"}}`},
		{"init", assistant.Event{Type: "init"}, true, ""},
	} {
		f, ok := frameOf(c.event, c.owner)
		got := ""
		if ok {
			raw, err := json.Marshal(f)
			if err != nil {
				t.Fatal(err)
			}
			got = string(raw)
		}
		if got != c.want {
			t.Errorf("%s: %s", c.name, got)
		}
	}
}

func chatFiles(t *testing.T, chat map[string]any) map[string]string {
	t.Helper()
	if chat["options"] == nil {
		chat["options"] = []any{map[string]any{"harness": "claude", "models": []string{"sonnet", "opus"}}}
	}
	raw, err := json.Marshal(map[string]any{"schema": "trebi-app/1", "kind": "app", "title": "Pantry", "entry": "index.html",
		"description": "The food at home", "capabilities": map[string]any{"chat": chat}})
	if err != nil {
		t.Fatal(err)
	}
	return map[string]string{"trebi.json": string(raw), "index.html": "<!doctype html><title>Pantry</title>", "chat.md": "Use short words."}
}

// newChatRig makes the chats on a real manager over a fake claude, with one app that the user saved.
func newChatRig(t *testing.T, chat map[string]any, o ChatOptions) *chatRig {
	t.Helper()
	ctx := context.Background()
	r := &chatRig{approvalRig: newApprovalRig(t, false, nil)}

	root := t.TempDir()
	wsSvc := workspaces.New(r.st).WithRoot(root)
	if err := os.Mkdir(filepath.Join(root, "home"), 0o755); err != nil {
		t.Fatal(err)
	}
	if _, err := wsSvc.Add(ctx, filepath.Join(root, "home"), "home"); err != nil {
		t.Fatal(err)
	}
	list, err := wsSvc.List(ctx)
	if err != nil {
		t.Fatal(err)
	}
	r.ws = list[0].ID

	cfg := &config.Config{}
	rt := agentwire.New(agentwire.Options{ClientName: "trebi-test"})
	rt.SetDriver(agentwire.Claude, agentwire.FakeDriver{Script: chatScript})
	rt.SetDriver(agentwire.Fake, agentwire.FakeDriver{Script: chatScript})
	resolver := assistant.NewResolver(assistant.DefaultsFromConfig(cfg), wsSvc, rt,
		func() config.NativeConfig { return cfg.Assistant.Native }, assistant.ResolverTiming{})
	r.conv = conversations.New(r.st)
	r.mgr = assistant.NewManager(rt, assistant.NewStore(r.st), r.conv, resolver, wsSvc, chatMemory{}, chatMemory{},
		assistant.Options{MCPURL: "http://127.0.0.1:1/mcp", TrebiExe: "/bin/echo", SkillsDir: home.SkillsDir()})
	t.Cleanup(func() { _ = r.mgr.Shutdown(context.Background()) })
	r.conv.WithAssistant(r.mgr)
	harness := "fake"
	if _, err := wsSvc.SetAssistantOverride(ctx, r.ws, assistant.Override{Harness: &harness}, ""); err != nil {
		t.Fatal(err)
	}

	o.MCPURL = r.mgr.MCPURL
	r.chats = NewChats(r.st, r.apps, r.approvals, r.conv, r.mgr, assistant.NewStore(r.st), readyClaude{}, o)
	r.mgr.SetProfiler(r.chats)
	r.mgr.OnTurnEnd(r.chats.TurnEnded)
	r.apps.WithChats(r.chats)

	v, err := saveAs(r.appServices, r.ws, "pantry", chatFiles(t, chat), userOrigin)
	if err != nil {
		t.Fatal(err)
	}
	r.app = v.ArtifactID
	return r
}

func isRateLimit(err error) bool {
	var limit *artifacts.RateLimitError
	return errors.As(err, &limit)
}

// gapEngine gives the stream an event that lands between the subscribe and the replay.
type gapEngine struct {
	chatEngine
	events chan assistant.Event
	during func()
	once   sync.Once
}

func (g *gapEngine) Subscribe(string) (<-chan assistant.Event, func()) { return g.events, func() {} }

func (g *gapEngine) Events(ctx context.Context, convID string, after int64, limit int) ([]assistant.Event, error) {
	g.once.Do(g.during)
	return g.chatEngine.Events(ctx, convID, after, limit)
}

// chatSSE reads the lines of one stream.
type chatSSE struct {
	t     *testing.T
	lines *bufio.Scanner
	close func()
}

func openChatSSE(t *testing.T, url string, change ...func(*http.Request)) chatSSE {
	t.Helper()
	ctx, cancel := context.WithTimeout(context.Background(), waittest.D(waittest.Default))
	t.Cleanup(cancel)
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, url, nil)
	if err != nil {
		t.Fatal(err)
	}
	for _, f := range change {
		f(req)
	}
	res, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = res.Body.Close() })
	if res.StatusCode != http.StatusOK || res.Header.Get("Content-Type") != "text/event-stream" || res.Header.Get("Cache-Control") != "no-store" {
		t.Fatalf("stream %d %v", res.StatusCode, res.Header)
	}
	s := chatSSE{t: t, lines: bufio.NewScanner(res.Body), close: func() { cancel(); _ = res.Body.Close() }}
	s.until(": open")
	return s
}

func (s chatSSE) until(line string) {
	s.t.Helper()
	for s.lines.Scan() {
		if s.lines.Text() == line {
			return
		}
	}
	s.t.Fatalf("no line %q: %v", line, s.lines.Err())
}

func (s chatSSE) frame() core.ChatFrame {
	s.t.Helper()
	for s.lines.Scan() {
		if data, ok := strings.CutPrefix(s.lines.Text(), "data: "); ok {
			var f core.ChatFrame
			if err := json.Unmarshal([]byte(data), &f); err != nil {
				s.t.Fatal(err)
			}
			return f
		}
	}
	s.t.Fatalf("no frame: %v", s.lines.Err())
	return core.ChatFrame{}
}

// serveStream serves the stream of the owner with no listener.
func (r *chatRig) serveStream(t *testing.T) string {
	t.Helper()
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, req *http.Request) {
		r.chats.ServeStream(w, req, artifacts.AppPage{ArtifactID: r.app})
	}))
	t.Cleanup(srv.Close)
	return srv.URL
}

func (r *chatRig) store(t *testing.T, convID, text string) assistant.Event {
	t.Helper()
	e := assistant.Event{Type: "user", Text: text}
	if _, err := assistant.NewStore(r.st).AppendEvent(context.Background(), convID, &e); err != nil {
		t.Error(err)
	}
	return e
}

// chatViewer is the owner for "", else the viewer of the id person:<name> or guest:<session id> on the private network.
func chatViewer(id string) artifacts.AppViewer {
	v := artifacts.AppViewer{ID: id, Remote: id != ""}
	if name, ok := strings.CutPrefix(id, "person:"); ok {
		v.Person, v.Role = name, "member"
	} else if id != "" {
		v.Role, v.Guest, v.ReadOnly = roleGuest, true, true
	}
	return v
}
