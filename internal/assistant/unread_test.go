package assistant_test

import (
	"context"
	"slices"
	"strings"
	"testing"

	agentwire "github.com/trebi-ai/agent-wire"

	"github.com/trebi-ai/trebi/internal/assistant"
	"github.com/trebi-ai/trebi/internal/runs"
	"github.com/trebi-ai/trebi/internal/waittest"
)

// TestUnreadMessage: a message joins a turn, and the agent does not read it
// before the turn ends in one of several ways.
func TestUnreadMessage(t *testing.T) {
	ctx := context.Background()
	interrupted := &agentwire.Result{IsError: true, Subtype: "error_during_execution"}
	type rig struct {
		*testing.T
		env           *testEnv
		convID        string
		first, second *scriptSession
	}
	readNow := func(r rig) {
		if err := r.env.mgr.ReadNow(ctx, r.convID); err != nil {
			r.Fatal(err)
		}
		r.first.finish(interrupted)
	}
	answer := agentwire.Event{Type: agentwire.EventAssistant, Text: "Noted"}
	for _, tc := range []struct {
		name    string
		harness agentwire.Harness
		end     func(r rig)
		again   func(r rig) *scriptSession // the session that gets the message again
		text    string
		results int
		ended   string // the event that ends the wait
	}{
		{name: "read now", harness: agentwire.Fake, end: readNow, again: func(r rig) *scriptSession { return r.first },
			text: "also this\n\n" + runs.ReadNowPrompt, results: 1, ended: "read"},
		{name: "read now in claude", harness: agentwire.Claude, results: 1, ended: "read", end: func(r rig) {
			readNow(r)
			r.first.emit(agentwire.Event{Type: agentwire.EventInit, SessionID: "script-1"})
		}},
		{name: "claude ends with text only", harness: agentwire.Claude, results: 2, ended: "read", end: func(r rig) {
			r.first.endTurn()
			r.first.emit(agentwire.Event{Type: agentwire.EventInit, SessionID: "script-1"})
		}},
		{name: "a stop", harness: agentwire.Fake, results: 1, ended: "read", end: func(r rig) {
			if err := r.env.mgr.Interrupt(ctx, r.convID); err != nil {
				r.Fatal(err)
			}
			r.first.finish(interrupted)
		}},
		{name: "the harness ends", harness: agentwire.Fake, end: func(r rig) {
			r.first.emit(agentwire.Event{Type: agentwire.EventExit})
		}, again: func(r rig) *scriptSession { return r.second }, text: "also this", results: 1, ended: "read"},
		{name: "a close", harness: agentwire.Fake, ended: "dropped", end: func(r rig) {
			if err := r.env.mgr.Close(ctx, r.convID); err != nil {
				r.Fatal(err)
			}
		}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			env := newEnv(t, assistant.ResolverTiming{})
			if _, err := env.ws.SetAssistantOverride(ctx, env.workspaceID(t), wireOverride(string(tc.harness)), ""); err != nil {
				t.Fatal(err)
			}
			r := rig{T: t, env: env, convID: env.conversation(t), first: newScriptSession(true), second: newScriptSession(true)}
			env.runtime.SetDriver(tc.harness, &seqDriver{next: []*scriptSession{r.first, r.second}})
			startTurn(t, env, env.mgr, r.first, r.convID, "start")
			if err := env.mgr.ReadNow(ctx, r.convID); err == nil {
				t.Fatal("read now with no message worked")
			}
			res, err := env.mgr.Prompt(ctx, r.convID, promptInput("also this"))
			if err != nil || res.Delivery != string(agentwire.DeliverySteered) {
				t.Fatalf("send = %+v, %v", res, err)
			}
			tc.end(r)
			last := r.first
			if tc.again != nil {
				last = tc.again(r)
				waittest.Until(t, "the message again", func() bool { return slices.Contains(last.texts(), tc.text) })
			}
			if tc.results > 0 && (tc.again != nil || tc.harness == agentwire.Claude) {
				last.emit(answer)
				waittest.Until(t, "the answer", func() bool {
					rec, err := env.mgr.Session(ctx, r.convID)
					return err == nil && rec.LastMessage == "Noted"
				})
				if rec, err := env.mgr.Session(ctx, r.convID); err != nil || rec.Status != assistant.StatusRunning {
					t.Fatalf("session = %+v, %v", rec, err)
				}
				last.endTurn()
			}
			waittest.Until(t, "the end of the work", func() bool {
				rec, err := env.mgr.Session(ctx, r.convID)
				return err == nil && (rec.Status == assistant.StatusIdle || rec.Status == assistant.StatusClosed)
			})
			events, err := env.mgr.Events(ctx, r.convID, 0, 200)
			if err != nil {
				t.Fatal(err)
			}
			var waits, results int
			for _, e := range events {
				switch {
				case e.Type == "result":
					results++
				case e.MessageID == res.Message.ID && (e.Unread || e.Type == tc.ended):
					waits++
				}
			}
			if waits != 2 || results != tc.results {
				t.Fatalf("wait events = %d, results = %d: %+v", waits, results, events)
			}
			if n := len(r.first.texts()) + len(r.second.texts()); tc.again == nil && n != 2 {
				t.Fatalf("the harness got %d prompts", n)
			}
		})
	}
}

func TestResumeSendsUnreadMessage(t *testing.T) {
	env := newEnv(t, assistant.ResolverTiming{})
	before, after := newScriptSession(true), newScriptSession(true)
	env.runtime.SetDriver(agentwire.Fake, &seqDriver{next: []*scriptSession{before, after}})
	ctx := context.Background()
	convID := env.conversation(t)
	startTurn(t, env, env.mgr, before, convID, "start")
	if _, err := env.mgr.Prompt(ctx, convID, promptInput("also this")); err != nil {
		t.Fatal(err)
	}
	if err := env.mgr.Shutdown(ctx); err != nil {
		t.Fatal(err)
	}
	env.reboot(t).ResumePaused(ctx)
	if got := after.texts(); len(got) != 1 || !strings.HasPrefix(got[0], runs.RestartPrompt) || !strings.HasSuffix(got[0], "\n\nalso this") {
		t.Fatalf("prompts = %q", got)
	}
}
