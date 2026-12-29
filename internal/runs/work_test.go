package runs_test

import (
	"context"
	"errors"
	"fmt"
	"strings"
	"testing"
	"time"

	agentwire "github.com/trebi-ai/agent-wire"
	"github.com/trebi-ai/trebi/internal/agentcli"
	"github.com/trebi-ai/trebi/internal/runs"
	"github.com/trebi-ai/trebi/internal/waittest"
)

func TestBuildWorks(t *testing.T) {
	t0 := time.Date(2026, 12, 23, 10, 0, 0, 0, time.UTC)
	at := func(sec int) time.Time { return t0.Add(time.Duration(sec) * time.Second) }
	prompt := func(sec int, origin string) agentcli.Turn {
		return agentcli.Turn{Role: "user", At: at(sec), Origin: origin, Delivery: "prompted"}
	}
	steer := func(sec int) agentcli.Turn {
		return agentcli.Turn{Role: "user", At: at(sec), Origin: runs.OriginMessage, Delivery: "steered"}
	}
	say := func(sec int, text string) agentcli.Turn {
		return agentcli.Turn{Role: "assistant", At: at(sec), Text: text}
	}
	tool := func(sec int, verb agentcli.Verb, running bool) agentcli.Turn {
		return agentcli.Turn{Role: "tools", At: at(sec), Tools: []agentcli.ToolCall{{Verb: verb, Running: running}}}
	}
	wait := func(sec int, id, delivery string) agentcli.Turn {
		return agentcli.Turn{Role: "user", At: at(sec), Origin: runs.OriginMessage, Delivery: delivery, MessageID: id, Unread: true}
	}
	read := func(sec int, id string) agentcli.Turn {
		return agentcli.Turn{Role: runs.RoleRead, At: at(sec), MessageID: id}
	}
	many := []agentcli.Turn{prompt(0, runs.OriginLaunch)}
	for i := range 250 {
		many = append(many, tool(i+1, agentcli.VerbStep, false))
	}
	// Each work reads as "state actions item,item unread".
	for _, tc := range []struct {
		name  string
		turns []agentcli.Turn
		stops []time.Time
		want  []string
	}{
		{"two prompts", []agentcli.Turn{
			prompt(0, runs.OriginLaunch), tool(1, agentcli.VerbReadFile, true), say(2, "Done."),
			prompt(3, runs.OriginMessage), tool(4, "", false), tool(5, agentcli.VerbSaveFile, true),
		}, nil, []string{"done 1 read_file", "working 1 save_file*"}},
		{"a message during the work, and an open call at the end", []agentcli.Turn{
			prompt(0, runs.OriginLaunch), steer(2), say(3, "_Checking the calendar…_"), say(4, "_two_\nlines"),
			tool(1, agentcli.VerbStep, true),
		}, nil, []string{"working 2 step*,read_message,note"}},
		{"a memory fix does not split", []agentcli.Turn{
			prompt(0, runs.OriginLaunch), tool(1, agentcli.VerbStep, false), prompt(2, runs.OriginMemoryFix), tool(3, agentcli.VerbStep, false),
		}, nil, []string{"working 2 step,step"}},
		{"a stop", []agentcli.Turn{
			prompt(0, runs.OriginLaunch), tool(1, agentcli.VerbStep, true), prompt(3, ""),
		}, []time.Time{at(2)}, []string{"stopped 1 step", "working 0 "}},
		{"messages that wait", []agentcli.Turn{
			prompt(0, runs.OriginLaunch), wait(1, "m1", "steered"), wait(2, "m2", "held"), tool(3, agentcli.VerbStep, false), read(4, "m1"),
		}, nil, []string{"working 2 step,read_message=m1 m2(held)"}},
		{"a read before its message", []agentcli.Turn{
			prompt(0, runs.OriginLaunch), read(1, "m1"), wait(2, "m1", "steered"),
		}, nil, []string{"working 1 read_message=m1"}},
		{"a message for the next work", []agentcli.Turn{
			prompt(0, runs.OriginLaunch), wait(1, "m1", "held"), prompt(2, ""), read(3, "m1"),
		}, nil, []string{"done 0 ", "working 1 read_message=m1"}},
		{"a stop ends the wait", []agentcli.Turn{
			prompt(0, runs.OriginLaunch), wait(1, "m1", "steered"),
		}, []time.Time{at(2)}, []string{"stopped 0 "}},
		{"a read-now does not split", []agentcli.Turn{
			prompt(0, runs.OriginLaunch), prompt(2, runs.OriginReadNow), tool(3, agentcli.VerbStep, false),
		}, nil, []string{"working 1 step"}},
		{"many actions", many, nil, []string{"working 250 " + strings.TrimSuffix(strings.Repeat("step,", 200), ",")}},
	} {
		var got []string
		for _, w := range runs.BuildWorks(tc.turns, tc.stops) {
			var items []string
			for _, item := range w.Items {
				name := string(item.Verb)
				if item.Type == "note" {
					name = "note"
				}
				if item.Running {
					name += "*"
				}
				if item.MessageID != "" {
					name += "=" + item.MessageID
				}
				items = append(items, name)
			}
			if ended := w.EndedAt != nil; ended == (w.State == runs.WorkWorking) {
				t.Errorf("%s: state %s has ended=%v", tc.name, w.State, ended)
			}
			line := fmt.Sprintf("%s %d %s", w.State, w.Actions, strings.Join(items, ","))
			for _, u := range w.Unread {
				line += " " + u.MessageID
				if u.Held {
					line += "(held)"
				}
			}
			got = append(got, line)
		}
		if strings.Join(got, "; ") != strings.Join(tc.want, "; ") {
			t.Errorf("%s:\ngot  %q\nwant %q", tc.name, got, tc.want)
		}
	}
}

func TestInterrupt(t *testing.T) {
	ctx := context.Background()
	// The script of a turn that runs one tool until a stop. The fake harness has
	// no interrupt request, so a stop is a TERM signal.
	const turn = `read -r line; echo '{"type":"init","session_id":"s1"}'; ` +
		`echo '{"type":"tool","id":"t1","name":"WebSearch","input":{"query":"prices"}}'; `
	const answersStop = `trap 'stopped=1' TERM; ` + turn + `while [ -z "$stopped" ]; do sleep 0.02; done; ` +
		`echo '{"type":"result","subtype":"error_during_execution","is_error":true,"text":"interrupted"}'; `
	for _, tc := range []struct {
		name      string
		script    string
		keepAlive int64
		held      bool // send a message during the turn
		status    runs.Status
		end       runs.EndReason
		works     string
	}{
		{name: "keep-alive stays idle", script: answersStop + `read -r next`, keepAlive: 60_000, status: runs.StatusRunning, works: "stopped"},
		{name: "no keep-alive ends", script: answersStop + `read -r next`, status: runs.StatusExited, end: runs.EndKill, works: "stopped"},
		{name: "the harness exits", script: turn + `sleep 60`, keepAlive: 60_000, status: runs.StatusExited, end: runs.EndKill, works: "stopped"},
		{name: "a held message still runs", script: answersStop + `read -r next; echo '{"type":"assistant","text":"next"}'; ` +
			`echo '{"type":"result","subtype":"success"}'; read -r last`, keepAlive: 60_000, held: true, status: runs.StatusRunning, works: "stopped done"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			svc, st, _ := cliFixture(t, agentwire.FakeDriver{Script: tc.script, NoSteer: true})
			run := launchCLIJob(t, svc, func(o *runs.LaunchOpts) { o.KeepAliveMS = tc.keepAlive })
			works := func() []runs.Work {
				got, err := svc.Get(ctx, run.ID)
				if err != nil {
					t.Fatal(err)
				}
				out, err := svc.Works(ctx, got)
				if err != nil {
					t.Fatal(err)
				}
				return out
			}
			waittest.Until(t, "the first action", func() bool { w := works(); return len(w) == 1 && w[0].Actions == 1 })
			if tc.held {
				if res, err := svc.SendMessage(ctx, run.ID, "also this"); err != nil || res.Delivery != "held" {
					t.Fatalf("send: %+v, %v", res, err)
				}
			}
			if err := svc.Interrupt(ctx, run.ID); err != nil {
				t.Fatal(err)
			}
			states := func() string {
				var out []string
				for _, w := range works() {
					out = append(out, string(w.State))
				}
				return strings.Join(out, " ")
			}
			waittest.Until(t, "the stopped turn", func() bool {
				got, err := svc.Get(ctx, run.ID)
				if err != nil {
					t.Fatal(err)
				}
				idle := got.Status != runs.StatusRunning || svc.SessionState(run.ID) == runs.SessionIdle
				return got.Status == tc.status && got.EndReason == tc.end && idle && states() == tc.works
			})
			failed, err := st.ListBus(ctx, 0, []string{"run.failed"}, 10)
			if err != nil || len(failed) != 0 {
				t.Fatalf("run.failed rows: %v, %v", failed, err)
			}
			if tc.status == runs.StatusRunning {
				if err := svc.Kill(ctx, run.ID); err != nil {
					t.Fatal(err)
				}
			}
		})
	}
	t.Run("no live session", func(t *testing.T) {
		svc, _, _ := cliFixture(t, agentwire.FakeDriver{})
		run, err := svc.Create(ctx, runs.CreateOpts{WorkspaceID: "ws", JobID: "demo", JobName: "demo", Kind: runs.KindJob, Harness: "claude"})
		if err != nil {
			t.Fatal(err)
		}
		if err := svc.Interrupt(ctx, run.ID); !errors.Is(err, runs.ErrNotRunning) {
			t.Fatalf("interrupt = %v", err)
		}
	})
}
