package runs_test

import (
	"context"
	"errors"
	"strings"
	"testing"
	"time"

	agentwire "github.com/trebi-ai/agent-wire"
	"github.com/trebi-ai/trebi/internal/agentcli"
	"github.com/trebi-ai/trebi/internal/runs"
	"github.com/trebi-ai/trebi/internal/visor"
	"github.com/trebi-ai/trebi/internal/waittest"
)

func TestUnread(t *testing.T) {
	tool := func(id, status string) agentwire.Event {
		return agentwire.Event{Type: agentwire.EventTool, Tool: &agentwire.ToolEvent{ID: id, Status: status}}
	}
	say := agentwire.Event{Type: agentwire.EventAssistant, Text: "ok", Delta: true}
	think := agentwire.Event{Type: agentwire.EventThought, Text: "hm"}
	result := func(isError bool) agentwire.Event {
		return agentwire.Event{Type: agentwire.EventResult, Result: &agentwire.Result{IsError: isError}}
	}
	type step struct {
		ev   agentwire.Event
		read string // the ids that the event shows as read
	}
	for _, tc := range []struct {
		name    string
		harness string
		held    bool
		before  []agentwire.Event // before the message
		during  []agentwire.Event // before the send returns
		steps   []step
		own     bool // the harness starts a turn with the message
		waits   bool
	}{
		{"after the running tool", agentcli.Claude, false, []agentwire.Event{tool("a", "started")},
			nil, []step{{say, ""}, {tool("a", "completed"), ""}, {think, "m"}}, false, false},
		{"after all running tools", agentcli.Claude, false, []agentwire.Event{tool("a", "started"), tool("b", "started")},
			nil, []step{{tool("a", "completed"), ""}, {say, ""}, {tool("b", "failed"), ""}, {tool("c", "started"), "m"}}, false, false},
		{"an update is no new tool", agentcli.Claude, false, []agentwire.Event{tool("a", "started")},
			nil, []step{{tool("a", "running"), ""}}, true, true},
		{"claude ends with text only", agentcli.Claude, false, nil,
			nil, []step{{say, ""}, {result(false), ""}}, true, true},
		{"claude reads it in its own turn", agentcli.Claude, false, nil,
			nil, []step{{result(false), ""}, {say, "m"}}, false, false},
		{"codex ends with text only", agentcli.Codex, false, nil,
			nil, []step{{say, ""}, {result(false), "m"}}, false, false},
		{"codex ends with an error", agentcli.Codex, false, nil,
			nil, []step{{result(true), ""}}, false, true},
		{"a held message waits for the turn end", agentcli.OpenCode, true, []agentwire.Event{tool("a", "started")},
			nil, []step{{tool("a", "completed"), ""}, {say, ""}, {result(false), ""}, {say, "m"}}, false, false},
		{"codex ends before the send returns", agentcli.Codex, false, nil, []agentwire.Event{result(false)}, nil, false, false},
		{"codex fails before the send returns", agentcli.Codex, false, nil, []agentwire.Event{result(true)}, []step{{say, "m"}}, false, false},
		{"claude ends before the send returns", agentcli.Claude, false, nil, []agentwire.Event{result(false)}, []step{{say, "m"}}, false, false},
		{"a held message after the turn end", agentcli.OpenCode, true, nil, []agentwire.Event{result(false)}, []step{{say, "m"}}, false, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			u := runs.Unread{Harness: tc.harness}
			for _, ev := range tc.before {
				u.Observe(visor.Event{Event: ev})
			}
			turns := u.Turns()
			for _, ev := range tc.during {
				u.Observe(visor.Event{Event: ev})
			}
			if read := u.AddSent(runs.Pending{MessageID: "m", Held: tc.held}, turns); read == u.Waits() {
				t.Fatalf("read = %v and it waits = %v", read, u.Waits())
			}
			for i, s := range tc.steps {
				if got := strings.Join(u.Observe(visor.Event{Event: s.ev}), ","); got != s.read {
					t.Fatalf("step %d read %q, want %q", i, got, s.read)
				}
			}
			if u.OwnTurn() != tc.own || u.Waits() != tc.waits {
				t.Fatalf("own turn = %v, waits = %v", u.OwnTurn(), u.Waits())
			}
		})
	}
}

func TestReadNow(t *testing.T) {
	ctx := context.Background()
	const turn = `read -r line; echo '{"type":"init","session_id":"s1"}'; ` +
		`echo '{"type":"tool","id":"t1","name":"WebSearch","input":{"query":"prices"}}'; `
	const answersStop = `trap 'stopped=1' TERM; ` + turn + `while [ -z "$stopped" ]; do sleep 0.02; done; ` +
		`echo '{"type":"result","subtype":"error_during_execution","is_error":true,"text":"interrupted"}'; `
	const answer = `echo '{"type":"assistant","text":"noted"}'; echo '{"type":"result","subtype":"success"}'; `
	const continues = `read -r next; case "$next" in *"also this"*"Trebi stopped your last step"*) ` + answer + `;; esac; `
	for _, tc := range []struct {
		name      string
		harness   string
		script    string
		keepAlive int64
		noSteer   bool
		status    runs.Status
		end       runs.EndReason
		actions   int
		back      bool // the message goes back to its chat
	}{
		{name: "the daemon sends a joined message again", harness: "codex", script: answersStop + `read -r steer; ` + continues + `read -r last`,
			keepAlive: 60_000, status: runs.StatusRunning, actions: 2},
		{name: "no keep-alive", harness: "codex", script: answersStop + `read -r steer; ` + continues,
			status: runs.StatusComplete, end: runs.EndResult, actions: 2},
		{name: "claude starts its own turn", harness: "claude", script: answersStop + `read -r steer; echo '{"type":"init","session_id":"s1"}'; ` + answer + `read -r last`,
			keepAlive: 60_000, status: runs.StatusRunning, actions: 2},
		{name: "a held message", harness: "opencode", script: answersStop + `read -r next; ` + answer + `read -r last`,
			keepAlive: 60_000, noSteer: true, status: runs.StatusRunning, actions: 2},
		{name: "the harness exits", harness: "codex", script: turn + `sleep 60`,
			keepAlive: 60_000, status: runs.StatusExited, end: runs.EndKill, actions: 1, back: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			svc, _, _ := cliFixture(t, agentwire.FakeDriver{Script: tc.script, NoSteer: tc.noSteer})
			back := make(chan string, 1)
			svc.BindUnread(func(_ context.Context, _ *runs.Run, list []runs.Pending) error {
				back <- runs.JoinPending(list).Text
				return nil
			})
			run := launchCLIJob(t, svc, func(o *runs.LaunchOpts) {
				o.KeepAliveMS, o.Harness, o.ConversationID = tc.keepAlive, tc.harness, "conv_1"
			})
			works := func() (*runs.Run, []runs.Work) {
				got, err := svc.Get(ctx, run.ID)
				if err != nil {
					t.Fatal(err)
				}
				out, err := svc.Works(ctx, got)
				if err != nil {
					t.Fatal(err)
				}
				return got, out
			}
			waittest.Until(t, "the first action", func() bool { _, w := works(); return len(w) == 1 && w[0].Actions == 1 })
			if err := svc.ReadNow(ctx, run.ID); !errors.Is(err, runs.ErrNothingUnread) {
				t.Fatalf("read now with no message = %v", err)
			}
			if _, err := svc.SendChat(ctx, run.ID, runs.ChatMessage{ID: "msg_1", Text: "also this"}); err != nil {
				t.Fatal(err)
			}
			if _, w := works(); len(w[0].Unread) != 1 || w[0].Unread[0] != (runs.UnreadMessage{MessageID: "msg_1", Held: tc.noSteer}) {
				t.Fatalf("unread = %+v", w[0].Unread)
			}
			if err := svc.ReadNow(ctx, run.ID); err != nil {
				t.Fatal(err)
			}
			waittest.Until(t, "the end of the turn", func() bool {
				got, w := works()
				idle := got.Status != runs.StatusRunning || svc.SessionState(run.ID) == runs.SessionIdle
				return got.Status == tc.status && got.EndReason == tc.end && idle && len(w) == 1 && w[0].Actions == tc.actions && len(w[0].Unread) == 0
			})
			if tc.back {
				select {
				case text := <-back:
					if text != "also this" {
						t.Fatalf("message = %q", text)
					}
				case <-time.After(waittest.D(5 * time.Second)):
					t.Fatal("the message did not go back")
				}
			}
			if tc.status == runs.StatusRunning {
				if err := svc.Kill(ctx, run.ID); err != nil {
					t.Fatal(err)
				}
			}
		})
	}
}
