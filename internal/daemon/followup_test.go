package daemon_test

import (
	"context"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/trebi-ai/trebi/internal/daemon"
	"github.com/trebi-ai/trebi/internal/followups"
	"github.com/trebi-ai/trebi/internal/home"
	"github.com/trebi-ai/trebi/internal/runs"
	"github.com/trebi-ai/trebi/internal/store"
	"github.com/trebi-ai/trebi/internal/storetest"
	"github.com/trebi-ai/trebi/internal/waittest"
	"github.com/trebi-ai/trebi/internal/workspaces"
)

func openFollowUpPlane(t *testing.T, opts daemon.Options, agentBody string) (*daemon.ControlPlane, *store.Store, string, workspaces.JobRow, context.Context) {
	t.Helper()
	dir := t.TempDir()
	home.SetBase(dir)
	t.Setenv("TREBI_HOME", dir)
	t.Setenv("TREBI_FAKE_HARNESS", "1")
	t.Cleanup(func() { home.SetBase("") })
	wsPath := filepath.Join(dir, "ws")
	if agentBody == "" {
		agentBody = "---\ndescription: A.\nharness: fake\n---\n\nA.\n"
	}
	writeFileAt(t, filepath.Join(wsPath, "agents", "a", "AGENT.md"), agentBody)
	st, err := storetest.OpenPath(filepath.Join(dir, "trebi.db"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = st.Close() })
	cp := daemon.New(st, opts)
	ctx := context.Background()
	ws, err := cp.Workspaces.Add(ctx, wsPath, "follow-ws")
	if err != nil {
		t.Fatal(err)
	}
	if err := cp.Workspaces.RebuildIndex(ctx, ws); err != nil {
		t.Fatal(err)
	}
	row, err := cp.Workspaces.JobByName(ctx, ws.ID, "a")
	if err != nil {
		t.Fatal(err)
	}
	return cp, st, ws.ID, *row, ctx
}

func TestFollowUpFiresAgentWake(t *testing.T) {
	clock := newTestClock()
	cp, st, wsID, agent, ctx := openFollowUpPlane(t, daemon.Options{Now: clock.Now}, "")
	cp.FollowUps.WithClock(clock.Now)
	due := clock.Now().Add(time.Hour)
	fu, err := cp.FollowUps.Add(ctx, followups.AddOpts{
		WorkspaceID: wsID, AgentID: agent.ID, Text: "check the release", DueAt: due, TimeZone: "UTC",
	})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := cp.FireFollowUps(ctx, due.Add(time.Minute), false); err != nil {
		t.Fatal(err)
	}
	got, err := cp.FollowUps.Get(ctx, fu.ID)
	if err != nil {
		t.Fatal(err)
	}
	if got.State != followups.StateDone || got.CloseReason != "fired" || got.RunID == "" || got.FiredAt == nil || got.ClosedAt == nil {
		t.Fatalf("follow-up %+v", got)
	}
	run, err := cp.Runs.Get(ctx, got.RunID)
	if err != nil {
		t.Fatal(err)
	}
	if run.Kind != runs.KindAgent || run.Reason != runs.ReasonFollowUp || run.FollowUpID != fu.ID {
		t.Fatalf("run %+v", run)
	}
	var detail string
	if err := st.DB().QueryRow(`SELECT detail_json FROM run_events WHERE run_id=? AND kind='user' ORDER BY id LIMIT 1`, run.ID).Scan(&detail); err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(detail, "check the release") {
		t.Fatalf("user event %s", detail)
	}
}

func TestFollowUpQueuedWhenBusy(t *testing.T) {
	clock := newTestClock()
	cp, st, wsID, agent, ctx := openFollowUpPlane(t, daemon.Options{Now: clock.Now, QueueInterval: 30 * time.Millisecond, FollowUpInterval: time.Hour}, "")
	cp.FollowUps.WithClock(clock.Now)
	live, err := cp.Runs.Create(ctx, runs.CreateOpts{
		WorkspaceID: wsID, JobID: agent.ID, JobName: agent.Name, Kind: runs.KindAgent,
		Reason: runs.ReasonManual, Harness: "fake",
	})
	if err != nil {
		t.Fatal(err)
	}
	due := clock.Now().Add(time.Hour)
	fu, err := cp.FollowUps.Add(ctx, followups.AddOpts{
		WorkspaceID: wsID, AgentID: agent.ID, Text: "check again", DueAt: due, TimeZone: "UTC",
	})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := cp.FireFollowUps(ctx, due.Add(time.Minute), false); err != nil {
		t.Fatal(err)
	}
	got, err := cp.FollowUps.Get(ctx, fu.ID)
	if err != nil {
		t.Fatal(err)
	}
	if got.State != followups.StateDone || got.QueueID == "" || got.RunID != "" {
		t.Fatalf("follow-up %+v", got)
	}
	var connector, launch string
	if err := st.DB().QueryRow(`SELECT connector, COALESCE(launch_json,'') FROM event_queue WHERE id=?`, got.QueueID).Scan(&connector, &launch); err != nil {
		t.Fatal(err)
	}
	if connector != "follow_up" || !strings.Contains(launch, `"follow_up_id":"`+fu.ID+`"`) {
		t.Fatalf("queue connector=%q launch=%s", connector, launch)
	}
	if err := cp.Runs.Terminate(ctx, live.ID, runs.StatusComplete, runs.EndResult, nil); err != nil {
		t.Fatal(err)
	}
	runCtx, cancel := context.WithCancel(ctx)
	defer cancel()
	cp.Start(runCtx)
	defer cp.Stop()
	waittest.UntilWake(t, st.BusWake, "the queued follow-up to launch", func() bool {
		var status string
		err := st.DB().QueryRow(`SELECT status FROM event_queue WHERE id=?`, got.QueueID).Scan(&status)
		return err == nil && status == "done"
	})
	var runID, reason, followUpID string
	err = st.DB().QueryRow(`SELECT id, COALESCE(reason,''), COALESCE(follow_up_id,'') FROM runs WHERE follow_up_id=?`, fu.ID).Scan(&runID, &reason, &followUpID)
	if err != nil {
		t.Fatalf("deferred run: %v", err)
	}
	if reason != "follow_up" || followUpID != fu.ID || runID == "" {
		t.Fatalf("deferred run id=%s reason=%s follow_up_id=%s", runID, reason, followUpID)
	}
}

func TestFollowUpCatchUpAtStart(t *testing.T) {
	t.Run("missed runs once", func(t *testing.T) {
		clock := newTestClock()
		cp, st, wsID, agent, ctx := openFollowUpPlane(t, daemon.Options{Now: clock.Now}, "")
		cp.FollowUps.WithClock(clock.Now)
		due := clock.Now().Add(-30 * time.Second)
		fu, err := cp.FollowUps.Add(ctx, followups.AddOpts{
			WorkspaceID: wsID, AgentID: agent.ID, Text: "missed run", DueAt: due, TimeZone: "UTC", IfMissed: followups.MissedRun,
		})
		if err != nil {
			t.Fatal(err)
		}
		if _, err := cp.FireFollowUps(ctx, clock.Now(), true); err != nil {
			t.Fatal(err)
		}
		got, err := cp.FollowUps.Get(ctx, fu.ID)
		if err != nil || got.State != followups.StateDone || got.RunID == "" {
			t.Fatalf("follow-up %+v err=%v", got, err)
		}
		var n int
		if err := st.DB().QueryRow(`SELECT COUNT(*) FROM runs WHERE follow_up_id=?`, fu.ID).Scan(&n); err != nil || n != 1 {
			t.Fatalf("runs=%d err=%v", n, err)
		}
	})
	t.Run("missed skip", func(t *testing.T) {
		clock := newTestClock()
		cp, st, wsID, agent, ctx := openFollowUpPlane(t, daemon.Options{Now: clock.Now}, "")
		cp.FollowUps.WithClock(clock.Now)
		due := clock.Now().Add(-30 * time.Second)
		fu, err := cp.FollowUps.Add(ctx, followups.AddOpts{
			WorkspaceID: wsID, AgentID: agent.ID, Text: "missed skip", DueAt: due, TimeZone: "UTC", IfMissed: followups.MissedSkip,
		})
		if err != nil {
			t.Fatal(err)
		}
		if _, err := cp.FireFollowUps(ctx, clock.Now(), true); err != nil {
			t.Fatal(err)
		}
		got, err := cp.FollowUps.Get(ctx, fu.ID)
		if err != nil || got.State != followups.StateSkipped || got.CloseReason != "missed" || got.RunID != "" {
			t.Fatalf("follow-up %+v err=%v", got, err)
		}
		var n int
		if err := st.DB().QueryRow(`SELECT COUNT(*) FROM runs WHERE follow_up_id=?`, fu.ID).Scan(&n); err != nil || n != 0 {
			t.Fatalf("runs=%d err=%v", n, err)
		}
	})
}

func TestFollowUpSkipsArchivedAgent(t *testing.T) {
	clock := newTestClock()
	cp, st, wsID, agent, ctx := openFollowUpPlane(t, daemon.Options{Now: clock.Now}, "")
	cp.FollowUps.WithClock(clock.Now)
	due := clock.Now().Add(time.Hour)
	fu, err := cp.FollowUps.Add(ctx, followups.AddOpts{
		WorkspaceID: wsID, AgentID: agent.ID, Text: "check", DueAt: due, TimeZone: "UTC",
	})
	if err != nil {
		t.Fatal(err)
	}
	ws, err := cp.Workspaces.Get(ctx, wsID)
	if err != nil {
		t.Fatal(err)
	}
	writeFileAt(t, filepath.Join(ws.Path, "agents", "a", "AGENT.md"), "---\ndescription: A.\nharness: fake\narchived_at: 2026-11-01T10:00:00Z\n---\n\nA.\n")
	if err := cp.Workspaces.RebuildIndex(ctx, ws); err != nil {
		t.Fatal(err)
	}
	if _, err := cp.FireFollowUps(ctx, due.Add(time.Minute), false); err != nil {
		t.Fatal(err)
	}
	got, err := cp.FollowUps.Get(ctx, fu.ID)
	if err != nil || got.State != followups.StateSkipped || got.CloseReason != "agent_archived" {
		t.Fatalf("follow-up %+v err=%v", got, err)
	}
	var n int
	if err := st.DB().QueryRow(`SELECT COUNT(*) FROM runs WHERE follow_up_id=?`, fu.ID).Scan(&n); err != nil || n != 0 {
		t.Fatalf("runs=%d err=%v", n, err)
	}
}

func TestFollowUpShadowAndDrain(t *testing.T) {
	t.Run("shadow", func(t *testing.T) {
		clock := newTestClock()
		cp, st, wsID, agent, ctx := openFollowUpPlane(t, daemon.Options{Now: clock.Now, Shadow: true, FollowUpInterval: 20 * time.Millisecond}, "")
		cp.FollowUps.WithClock(clock.Now)
		fu, err := cp.FollowUps.Add(ctx, followups.AddOpts{
			WorkspaceID: wsID, AgentID: agent.ID, Text: "shadow", DueAt: clock.Now().Add(-30 * time.Second), TimeZone: "UTC",
		})
		if err != nil {
			t.Fatal(err)
		}
		runCtx, cancel := context.WithCancel(ctx)
		defer cancel()
		cp.Start(runCtx)
		defer cp.Stop()
		time.Sleep(120 * time.Millisecond)
		got, err := cp.FollowUps.Get(ctx, fu.ID)
		if err != nil || got.State != followups.StateWaiting {
			t.Fatalf("follow-up %+v err=%v", got, err)
		}
		var n int
		if err := st.DB().QueryRow(`SELECT COUNT(*) FROM runs WHERE follow_up_id=?`, fu.ID).Scan(&n); err != nil || n != 0 {
			t.Fatalf("runs=%d err=%v", n, err)
		}
	})
	t.Run("draining", func(t *testing.T) {
		clock := newTestClock()
		cp, st, wsID, agent, ctx := openFollowUpPlane(t, daemon.Options{Now: clock.Now, FollowUpInterval: 20 * time.Millisecond}, "")
		cp.FollowUps.WithClock(clock.Now)
		if err := st.SetFlag("drain", "1"); err != nil {
			t.Fatal(err)
		}
		fu, err := cp.FollowUps.Add(ctx, followups.AddOpts{
			WorkspaceID: wsID, AgentID: agent.ID, Text: "drain", DueAt: clock.Now().Add(-30 * time.Second), TimeZone: "UTC",
		})
		if err != nil {
			t.Fatal(err)
		}
		runCtx, cancel := context.WithCancel(ctx)
		defer cancel()
		cp.Start(runCtx)
		defer cp.Stop()
		time.Sleep(120 * time.Millisecond)
		got, err := cp.FollowUps.Get(ctx, fu.ID)
		if err != nil || got.State != followups.StateWaiting {
			t.Fatalf("follow-up %+v err=%v", got, err)
		}
		var n int
		if err := st.DB().QueryRow(`SELECT COUNT(*) FROM runs WHERE follow_up_id=?`, fu.ID).Scan(&n); err != nil || n != 0 {
			t.Fatalf("runs=%d err=%v", n, err)
		}
	})
}

func TestFollowUpNewTrace(t *testing.T) {
	clock := newTestClock()
	cp, _, wsID, agent, ctx := openFollowUpPlane(t, daemon.Options{Now: clock.Now}, "")
	cp.FollowUps.WithClock(clock.Now)
	prev, err := cp.Runs.Create(ctx, runs.CreateOpts{
		WorkspaceID: wsID, JobID: agent.ID, JobName: agent.Name, Kind: runs.KindAgent,
		Reason: runs.ReasonManual, Harness: "fake", TraceID: "trace-old",
	})
	if err != nil {
		t.Fatal(err)
	}
	if err := cp.Runs.Terminate(ctx, prev.ID, runs.StatusComplete, runs.EndResult, nil); err != nil {
		t.Fatal(err)
	}
	due := clock.Now().Add(time.Hour)
	fu, err := cp.FollowUps.Add(ctx, followups.AddOpts{
		WorkspaceID: wsID, AgentID: agent.ID, Text: "new trace", DueAt: due, TimeZone: "UTC",
		Source: followups.Source{Kind: "agent", RunID: prev.ID},
	})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := cp.FireFollowUps(ctx, due.Add(time.Minute), false); err != nil {
		t.Fatal(err)
	}
	got, err := cp.FollowUps.Get(ctx, fu.ID)
	if err != nil || got.RunID == "" {
		t.Fatalf("follow-up %+v err=%v", got, err)
	}
	run, err := cp.Runs.Get(ctx, got.RunID)
	if err != nil {
		t.Fatal(err)
	}
	if run.TraceID == "" || run.TraceID == "trace-old" {
		t.Fatalf("trace=%q want a new trace", run.TraceID)
	}
	turn, err := cp.Runs.Turn(ctx, run.ID, 1)
	if err != nil {
		t.Fatal(err)
	}
	if turn.TraceID != run.TraceID {
		t.Fatalf("turn trace=%q run trace=%q", turn.TraceID, run.TraceID)
	}
}
