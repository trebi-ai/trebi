package daemon_test

import (
	"context"
	"path/filepath"
	"sync/atomic"
	"testing"
	"time"

	"github.com/trebi-ai/trebi/internal/conversations"
	"github.com/trebi-ai/trebi/internal/dispatch"
	"github.com/trebi-ai/trebi/internal/home"
	"github.com/trebi-ai/trebi/internal/runs"
	"github.com/trebi-ai/trebi/internal/store"
	"github.com/trebi-ai/trebi/internal/waittest"
)

// firstHeld is a budget gate that holds the first launch until release closes.
type firstHeld struct {
	calls   atomic.Int32
	release chan struct{}
}

func (g *firstHeld) Allow(ctx context.Context, _, _, _ string) (bool, string, error) {
	if g.calls.Add(1) == 1 {
		select {
		case <-g.release:
		case <-ctx.Done():
		}
	}
	return true, "", nil
}

// TestQueueLanes: a new wake launches with no tick, a slow launch holds only
// its own chat, and the row of a slow launch is not claimed again.
func TestQueueLanes(t *testing.T) {
	for name, interval := range map[string]time.Duration{"wake": time.Hour, "tick": 20 * time.Millisecond} {
		t.Run(name, func(t *testing.T) {
			clock := &testClock{t: time.Now()}
			cp, st, wsID, ctx := openQueuePlaneAt(t, "ops/other", "---\nharness: fake\n---\n\nWork.\n", clock.Now)
			writeFileAt(t, filepath.Join(home.Base(), "ws", "agents", "ops", "AGENT.md"), "---\ntitle: Ops\nharness: fake\n---\n\nAnswer.\n")
			ws, err := cp.Workspaces.Get(ctx, wsID)
			if err != nil {
				t.Fatal(err)
			}
			if err := cp.Workspaces.RebuildIndex(ctx, ws); err != nil {
				t.Fatal(err)
			}
			cp.Opts.QueueInterval = interval
			gate := &firstHeld{release: make(chan struct{})}
			cp.Runs.SetBudgetGate(gate)
			ops := indexID(t, st, wsID, "ops")
			chat := func(key string) string {
				c, err := cp.Conversations.Create(ctx, conversations.CreateOpts{Workspace: wsID, OperatorID: ops, OriginChannel: "ui", Key: key})
				if err != nil {
					t.Fatal(err)
				}
				return c.ID
			}
			send := func(conv, text string) string {
				res, err := cp.Conversations.Send(ctx, conv, conversations.SendOpts{Text: text})
				if err != nil || res.QueueID == "" {
					t.Fatalf("send = %+v, %v", res, err)
				}
				return res.QueueID
			}
			status := func(id, want string) {
				t.Helper()
				if got, _, _ := waitQueue(t, st, id, func(s, _, _ string) bool { return s == want }); got != want {
					t.Fatalf("row is %s, want %s", got, want)
				}
			}
			a, b := chat("a"), chat("b")
			stale := claimedRow(t, st, wsID, ops)
			runCtx, cancel := context.WithCancel(ctx)
			defer cancel()
			cp.Start(runCtx)
			defer cp.Stop()

			slow := send(a, "one")
			waittest.Until(t, "the slow launch", func() bool { return gate.calls.Load() == 1 })
			status(send(b, "two"), "done")
			next := send(a, "three")
			if name == "tick" {
				clock.Advance(3 * time.Minute)
				status(stale, "done")
			}
			status(slow, "claimed")
			status(next, "pending")
			close(gate.release)
			status(slow, "done")
			status(next, "done")
		})
	}
}

// claimedRow gives a wake that a daemon before this one claimed.
func claimedRow(t *testing.T, st *store.Store, wsID, jobID string) string {
	t.Helper()
	q := dispatch.NewQueue(st)
	item := &dispatch.QueueItem{Connector: conversations.ConnectorConversation, WorkspaceID: wsID, JobID: jobID, Kind: runs.KindAgent, ConversationKey: "old", Prompt: "old"}
	if err := q.Enqueue(t.Context(), item); err != nil {
		t.Fatal(err)
	}
	if got, err := q.ClaimNext(t.Context(), jobID, runs.KindAgent, "old"); err != nil || got == nil {
		t.Fatalf("claim = %v, %v", got, err)
	}
	return item.ID
}
