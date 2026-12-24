package runs_test

import (
	"context"
	"encoding/json"
	"errors"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/trebi-ai/trebi/internal/audience"
	"github.com/trebi-ai/trebi/internal/journal"
	"github.com/trebi-ai/trebi/internal/pricing"
	"github.com/trebi-ai/trebi/internal/runs"
	"github.com/trebi-ai/trebi/internal/store"
	"github.com/trebi-ai/trebi/internal/storetest"
)

// TestResumeRefusesSuccessfulRun pins the guard: a run that finished its job
// must not be resumed (the vendor session is complete); an interrupted run
// still reopens as its next turn.
func TestResumeRefusesSuccessfulRun(t *testing.T) {
	t.Parallel()
	st, err := storetest.OpenPath(filepath.Join(t.TempDir(), "t.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer st.Close()
	svc := runs.New(st, nil, nil)
	ctx := context.Background()

	mk := func() *runs.Run {
		t.Helper()
		run, err := svc.Create(ctx, runs.CreateOpts{
			WorkspaceID: "ws1", JobID: "demo", JobName: "demo", Harness: "fake", SessionID: "sess-1",
		})
		if err != nil {
			t.Fatal(err)
		}
		return run
	}

	done := mk()
	if err := svc.Terminate(ctx, done.ID, runs.StatusComplete, runs.EndResult, nil); err != nil {
		t.Fatal(err)
	}
	if _, err := svc.Resume(ctx, done.ID, runs.LaunchOpts{}, runs.ResumeOpts{}); err == nil || !strings.Contains(err.Error(), "finished successfully") {
		t.Fatalf("resume of a successful run: err=%v", err)
	}

	killed := mk()
	if err := svc.Terminate(ctx, killed.ID, runs.StatusExited, runs.EndKill, nil); err != nil {
		t.Fatal(err)
	}
	next, err := svc.Resume(ctx, killed.ID, runs.LaunchOpts{}, runs.ResumeOpts{TraceID: "tr1", HopID: "hop_1"})
	if err != nil {
		t.Fatalf("resume of an interrupted run: %v", err)
	}
	if next.ID != killed.ID || next.TurnCount != 2 || next.ResumeAttempts != 1 {
		t.Fatalf("reopened: %+v", next)
	}
	// The reopen frame carries the chain of the new turn.
	var trace, attrs string
	if err := st.DB().QueryRow(`SELECT trace_id, attrs_json FROM event_log WHERE topic='run.updated' AND entity_id=? AND attrs_json LIKE '%"turn":"2"%'`,
		killed.ID).Scan(&trace, &attrs); err != nil {
		t.Fatal(err)
	}
	if trace != "tr1" || !strings.Contains(attrs, `"hop_id":"hop_1"`) {
		t.Fatalf("reopen frame trace=%q attrs=%s", trace, attrs)
	}
}

// TestAddEventPublishesRunEvent pins the live-view wakeup: significant run
// events ride the bus as run.event, while streamed assistant deltas and
// session.state (which has its own topic) do not.
func TestAddEventPublishesRunEvent(t *testing.T) {
	t.Parallel()
	st, err := storetest.OpenPath(filepath.Join(t.TempDir(), "t.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer st.Close()
	svc := runs.New(st, nil, nil)
	ctx := context.Background()

	run, err := svc.Create(ctx, runs.CreateOpts{WorkspaceID: "ws1", JobID: "demo", JobName: "demo", Harness: "claude"})
	if err != nil {
		t.Fatal(err)
	}
	svc.AddEvent(ctx, run.ID, "assistant", "wire", map[string]string{"text": "Hello.", "delta": "false"})
	svc.AddEvent(ctx, run.ID, "assistant", "wire", map[string]string{"text": "Hel", "delta": "true"})
	svc.AddEvent(ctx, run.ID, "tool", "wire", map[string]string{"id": "t1", "name": "Bash", "status": "started"})
	svc.AddEvent(ctx, run.ID, "session.state", "wire", map[string]string{"state": "idle"})

	events, err := st.ListBus(ctx, 0, []string{"run.event"}, 100)
	if err != nil {
		t.Fatal(err)
	}
	if len(events) != 2 {
		t.Fatalf("run.event frames: %d %+v", len(events), events)
	}
	for _, ev := range events {
		if ev.Entity != "run" || ev.ID != run.ID {
			t.Fatalf("frame addressing: %+v", ev)
		}
		var attrs map[string]any
		if err := json.Unmarshal(ev.Attrs, &attrs); err != nil {
			t.Fatal(err)
		}
		if attrs["run_id"] != run.ID {
			t.Fatalf("attrs.run_id: %v", attrs)
		}
	}
}

func TestCreateTerminateTimeline(t *testing.T) {
	t.Parallel()
	st, err := storetest.OpenPath(filepath.Join(t.TempDir(), "t.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer st.Close()
	svc := runs.New(st, nil, nil)
	ctx := context.Background()

	run, err := svc.Create(ctx, runs.CreateOpts{
		WorkspaceID: "ws1",
		JobID:       "demo", JobName: "demo",
		Reason:        runs.ReasonManual,
		Harness:       "claude",
		PromptPreview: "hello world",
		PaneSession:   "trebi-test",
	})
	if err != nil {
		t.Fatal(err)
	}
	if run.Status != runs.StatusRunning || run.ID == "" {
		t.Fatalf("%+v", run)
	}

	svc.SetSessionState(context.Background(), run.ID, runs.SessionWaiting, "test")
	got, err := svc.Get(ctx, run.ID)
	if err != nil {
		t.Fatal(err)
	}
	if got.SessionState != runs.SessionWaiting {
		t.Fatalf("agent=%s", got.SessionState)
	}

	tokens := &pricing.TokenUsage{Input: 100, Output: 50, Model: "claude"}
	if err := svc.Terminate(ctx, run.ID, runs.StatusComplete, runs.EndSentinel, tokens); err != nil {
		t.Fatal(err)
	}
	got, err = svc.Get(ctx, run.ID)
	if err != nil {
		t.Fatal(err)
	}
	if got.Status != runs.StatusComplete || got.EndReason != runs.EndSentinel {
		t.Fatalf("%+v", got)
	}
	if got.Tokens.Billed != 150 || got.Tokens.CostUSD <= 0 {
		t.Fatalf("tokens=%+v", got.Tokens)
	}

	tl, err := svc.Timeline(ctx, run.ID)
	if err != nil {
		t.Fatal(err)
	}
	if len(tl.Segments) < 2 {
		t.Fatalf("segments=%d", len(tl.Segments))
	}
	if len(tl.Events) < 1 || tl.Events[0].Kind != "launch" {
		t.Fatalf("events=%+v", tl.Events)
	}

	n, err := svc.RunningCount(ctx)
	if err != nil || n != 0 {
		t.Fatalf("running=%d err=%v", n, err)
	}
}

func TestQueueIDIdempotency(t *testing.T) {
	t.Parallel()
	st, err := storetest.OpenPath(filepath.Join(t.TempDir(), "t.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer st.Close()
	svc := runs.New(st, nil, nil)
	ctx := context.Background()

	_, err = svc.Create(ctx, runs.CreateOpts{
		WorkspaceID: "ws", JobID: "j", JobName: "j", QueueID: "q1", Harness: "claude",
	})
	if err != nil {
		t.Fatal(err)
	}
	_, err = svc.Create(ctx, runs.CreateOpts{
		WorkspaceID: "ws", JobID: "j", JobName: "j", QueueID: "q1", Harness: "claude",
	})
	if err == nil {
		t.Fatal("expected unique queue_id violation")
	}
}

// TestTerminateClosesAgentSegmentAndIsIdempotent covers D10: Terminate closes
// every open segment, and a second Terminate is a no-op.
func TestTerminateClosesAgentSegmentAndIsIdempotent(t *testing.T) {
	st, err := storetest.OpenPath(filepath.Join(t.TempDir(), "t.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer st.Close()
	svc := runs.New(st, nil, nil)
	ctx := context.Background()

	run, err := svc.Create(ctx, runs.CreateOpts{
		WorkspaceID: "ws", JobID: "j", JobName: "j", Harness: "claude", Reason: runs.ReasonManual,
	})
	if err != nil {
		t.Fatal(err)
	}
	svc.SetSessionState(ctx, run.ID, runs.SessionRunning, "test")

	if err := svc.Terminate(ctx, run.ID, runs.StatusComplete, runs.EndSentinel, nil); err != nil {
		t.Fatal(err)
	}
	var open int
	if err := st.DB().QueryRow(`SELECT COUNT(*) FROM run_segments WHERE run_id=? AND ended_at IS NULL`, run.ID).Scan(&open); err != nil {
		t.Fatal(err)
	}
	if open != 0 {
		t.Fatalf("open segments after terminate=%d want 0", open)
	}

	first, err := svc.Get(ctx, run.ID)
	if err != nil {
		t.Fatal(err)
	}
	// Second Terminate with a different status must not change the row.
	if err := svc.Terminate(ctx, run.ID, runs.StatusFailed, runs.EndKill, nil); err != nil {
		t.Fatal(err)
	}
	second, err := svc.Get(ctx, run.ID)
	if err != nil {
		t.Fatal(err)
	}
	if second.Status != first.Status || second.EndReason != first.EndReason || second.Revision != first.Revision {
		t.Fatalf("second terminate changed row: first=%+v second=%+v", first, second)
	}
}

// TestMarkOutcomeOverridesMachineStatus covers the human outcome: Mark sets the
// verdict without touching status/end_reason, StatusByJob reads the outcome,
// and Clear restores the machine record.
func TestMarkOutcomeOverridesMachineStatus(t *testing.T) {
	st, err := storetest.OpenPath(filepath.Join(t.TempDir(), "t.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer st.Close()
	svc := runs.New(st, nil, nil)
	ctx := context.Background()

	run, err := svc.Create(ctx, runs.CreateOpts{WorkspaceID: "ws", JobID: "j", JobName: "j", Harness: "claude"})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := svc.Mark(ctx, runs.MarkOpts{ID: run.ID, Status: runs.StatusComplete}); !errors.Is(err, runs.ErrNotTerminal) {
		t.Fatalf("mark live run err=%v want ErrNotTerminal", err)
	}
	if err := svc.Terminate(ctx, run.ID, runs.StatusFailed, runs.EndIdleTimeout, nil); err != nil {
		t.Fatal(err)
	}
	if _, err := svc.Mark(ctx, runs.MarkOpts{ID: run.ID, Status: runs.StatusRunning}); !errors.Is(err, runs.ErrBadOutcome) {
		t.Fatalf("mark running outcome err=%v want ErrBadOutcome", err)
	}

	marked, err := svc.Mark(ctx, runs.MarkOpts{ID: run.ID, Status: runs.StatusComplete, Note: "digest was sent"})
	if err != nil {
		t.Fatal(err)
	}
	if marked.Status != runs.StatusFailed || marked.EndReason != runs.EndIdleTimeout {
		t.Fatalf("mark changed machine facts: %+v", marked)
	}
	if marked.Outcome == nil || marked.Outcome.Status != runs.StatusComplete || marked.Outcome.Note != "digest was sent" {
		t.Fatalf("outcome=%+v", marked.Outcome)
	}
	if marked.EffectiveStatus() != runs.StatusComplete {
		t.Fatalf("effective=%s", marked.EffectiveStatus())
	}

	// The list status filter follows the outcome: complete finds it, failed not.
	complete, err := svc.List(ctx, runs.ListOpts{Status: string(runs.StatusComplete), Limit: 10})
	if err != nil {
		t.Fatal(err)
	}
	if len(complete) != 1 || complete[0].ID != run.ID {
		t.Fatalf("complete filter after mark: %+v", complete)
	}
	failed, err := svc.List(ctx, runs.ListOpts{Status: string(runs.StatusFailed), Limit: 10})
	if err != nil {
		t.Fatal(err)
	}
	for _, r := range failed {
		if r.ID == run.ID {
			t.Fatalf("marked run still matches the failed filter")
		}
	}

	// The stats day buckets (Home chart) read the outcome too.
	stats, err := svc.Stats(ctx, runs.StatsOpts{Range: "30d"})
	if err != nil {
		t.Fatal(err)
	}
	if stats.Totals.OK != 1 || stats.Totals.Failed != 0 {
		t.Fatalf("totals after mark: %+v", stats.Totals)
	}
	day := run.StartedAt.UTC().Format("2006-01-02")
	for _, d := range stats.Days {
		if d.Date == day && (d.OK != 1 || d.Failed != 0) {
			t.Fatalf("day bucket after mark: %+v", d)
		}
	}

	last, _, err := svc.StatusByJob(ctx)
	if err != nil {
		t.Fatal(err)
	}
	if last["j"] != runs.StatusComplete {
		t.Fatalf("StatusByJob=%s want complete", last["j"])
	}

	tl, err := svc.Timeline(ctx, run.ID)
	if err != nil {
		t.Fatal(err)
	}
	markedEvent := false
	for _, ev := range tl.Events {
		if ev.Kind == "run.marked" {
			markedEvent = true
		}
	}
	if !markedEvent {
		t.Fatalf("timeline has no run.marked event: %+v", tl.Events)
	}

	cleared, err := svc.Mark(ctx, runs.MarkOpts{ID: run.ID, Clear: true})
	if err != nil {
		t.Fatal(err)
	}
	if cleared.Outcome != nil {
		t.Fatalf("outcome after clear=%+v", cleared.Outcome)
	}
	last, _, err = svc.StatusByJob(ctx)
	if err != nil {
		t.Fatal(err)
	}
	if last["j"] != runs.StatusFailed {
		t.Fatalf("StatusByJob after clear=%s want failed", last["j"])
	}
	stats, err = svc.Stats(ctx, runs.StatsOpts{Range: "30d"})
	if err != nil {
		t.Fatal(err)
	}
	if stats.Totals.OK != 0 || stats.Totals.Failed != 1 {
		t.Fatalf("totals after clear: %+v", stats.Totals)
	}
}

// TestResumeCap errors when the chain hits MaxResumeAttempts.
func TestResumeCap(t *testing.T) {
	st, err := storetest.OpenPath(filepath.Join(t.TempDir(), "t.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer st.Close()
	svc := runs.New(st, nil, nil)
	ctx := context.Background()

	// SessionID present so Resume passes the no-session check and hits the cap.
	prev, err := svc.Create(ctx, runs.CreateOpts{
		WorkspaceID: "ws", JobID: "j", JobName: "j", Harness: "claude",
		SessionID:      "sess-cap",
		ResumeAttempts: runs.MaxResumeAttempts,
	})
	if err != nil {
		t.Fatal(err)
	}
	// Interrupted, not finished: a successful run is refused before the cap.
	if err := svc.Terminate(ctx, prev.ID, runs.StatusExited, runs.EndKill, nil); err != nil {
		t.Fatal(err)
	}
	_, err = svc.Resume(ctx, prev.ID, runs.LaunchOpts{}, runs.ResumeOpts{})
	if err == nil {
		t.Fatal("expected resume-cap error")
	}
	if !strings.Contains(err.Error(), "resume cap") {
		t.Fatalf("error %q does not mention the resume cap", err)
	}
}

func TestDecideApprovalAtomicWithBus(t *testing.T) {
	t.Parallel()
	st, err := storetest.OpenPath(filepath.Join(t.TempDir(), "t.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer st.Close()
	svc := runs.New(st, nil, nil)
	ctx := context.Background()

	run, err := svc.Create(ctx, runs.CreateOpts{WorkspaceID: "ws", JobID: "demo", JobName: "demo", Harness: "claude"})
	if err != nil {
		t.Fatal(err)
	}
	a, err := svc.DecideApproval(ctx, run.ID, "", "allow")
	if err != nil {
		t.Fatal(err)
	}
	if a.Revision != 1 || a.Decision != "allow" || a.RunID != run.ID {
		t.Fatalf("%+v", a)
	}
	var n int
	if err := st.DB().QueryRow(`SELECT COUNT(*) FROM approvals WHERE id=?`, a.ID).Scan(&n); err != nil || n != 1 {
		t.Fatalf("row n=%d err=%v", n, err)
	}
	evs, err := st.ListBus(ctx, 0, []string{"approval.decided"}, 10)
	if err != nil || len(evs) != 1 {
		t.Fatalf("bus %d %v", len(evs), err)
	}
	if evs[0].Revision != 1 || evs[0].ID != a.ID {
		t.Fatalf("frame %+v", evs[0])
	}

	// The first decision stays, with the id of the approval or without it.
	for _, id := range []string{a.ID, ""} {
		if _, err := svc.DecideApproval(ctx, run.ID, id, "deny"); !errors.Is(err, runs.ErrApprovalDecided) {
			t.Fatalf("second decision with id %q: %v", id, err)
		}
	}

	if _, err := svc.DecideApproval(ctx, run.ID, "", ""); err == nil {
		t.Fatal("expected empty decision rejected")
	}
	if _, err := svc.DecideApproval(ctx, run.ID, "", "nope"); err == nil {
		t.Fatal("expected invalid decision")
	}
	if _, err := svc.DecideApproval(ctx, "missing", "", "allow"); err == nil {
		t.Fatal("expected missing run")
	}
}

func TestOpenApprovalThenDecide(t *testing.T) {
	t.Parallel()
	st, err := storetest.OpenPath(filepath.Join(t.TempDir(), "t.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer st.Close()
	svc := runs.New(st, nil, nil)
	ctx := context.Background()

	run, err := svc.Create(ctx, runs.CreateOpts{WorkspaceID: "ws", JobID: "demo", JobName: "demo"})
	if err != nil {
		t.Fatal(err)
	}
	open, err := svc.OpenApproval(ctx, run.ID, "may I write the file?")
	if err != nil {
		t.Fatal(err)
	}
	if open.Status != "pending" || open.Prompt != "may I write the file?" {
		t.Fatalf("%+v", open)
	}
	again, err := svc.OpenApproval(ctx, run.ID, "second ask")
	if err != nil {
		t.Fatal(err)
	}
	if again.ID != open.ID {
		t.Fatal("a repeated hook must not stack a second pending row")
	}

	pending, err := svc.ListApprovals(ctx, runs.ApprovalListOpts{State: "pending"})
	if err != nil || len(pending) != 1 || pending[0].Prompt != "may I write the file?" {
		t.Fatalf("pending %+v %v", pending, err)
	}

	decided, err := svc.DecideApproval(ctx, run.ID, "", "allow")
	if err != nil {
		t.Fatal(err)
	}
	if decided.ID != open.ID || decided.Status != "decided" || decided.Revision != 2 {
		t.Fatalf("decide answered the wrong row: %+v", decided)
	}
	if left, err := svc.ListApprovals(ctx, runs.ApprovalListOpts{State: "pending"}); err != nil || len(left) != 0 {
		t.Fatalf("still pending %+v %v", left, err)
	}

	other, err := svc.Create(ctx, runs.CreateOpts{WorkspaceID: "ws", JobID: "demo2", JobName: "demo2"})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := svc.DecideApproval(ctx, other.ID, open.ID, "allow"); !errors.Is(err, runs.ErrApprovalRunMismatch) {
		t.Fatalf("cross-run approval id: %v", err)
	}
}

// TestApprovalsCloseWithTheTurn: an ended turn has no session to answer an
// approval, so the turn end expires it, an ended run opens none, and the boot
// sweep closes the rows that an earlier build left.
func TestApprovalsCloseWithTheTurn(t *testing.T) {
	t.Parallel()
	st, err := storetest.OpenPath(filepath.Join(t.TempDir(), "t.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer st.Close()
	svc := runs.New(st, nil, nil)
	ctx := context.Background()
	pending := func() int {
		t.Helper()
		list, err := svc.ListApprovals(ctx, runs.ApprovalListOpts{State: "pending"})
		if err != nil {
			t.Fatal(err)
		}
		return len(list)
	}

	run, err := svc.Create(ctx, runs.CreateOpts{WorkspaceID: "ws", JobID: "demo", JobName: "demo"})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := svc.OpenApprovalKeyed(ctx, run.ID, "may I run ls?", "perm-1"); err != nil {
		t.Fatal(err)
	}
	if _, err := svc.OpenApproval(ctx, run.ID, "Tool permission requested"); err != nil {
		t.Fatal(err)
	}
	if err := svc.Terminate(ctx, run.ID, runs.StatusComplete, runs.EndResult, nil); err != nil {
		t.Fatal(err)
	}
	if n := pending(); n != 0 {
		t.Fatalf("pending after the turn end = %d", n)
	}
	if _, err := svc.OpenApproval(ctx, run.ID, "late hook"); !errors.Is(err, runs.ErrNotRunning) {
		t.Fatalf("approval on an ended run: %v", err)
	}

	stale, err := svc.Create(ctx, runs.CreateOpts{WorkspaceID: "ws", JobID: "demo2", JobName: "demo2"})
	if err != nil {
		t.Fatal(err)
	}
	live, err := svc.Create(ctx, runs.CreateOpts{WorkspaceID: "ws", JobID: "demo3", JobName: "demo3"})
	if err != nil {
		t.Fatal(err)
	}
	for _, id := range []string{stale.ID, live.ID} {
		if _, err := svc.OpenApproval(ctx, id, "ask"); err != nil {
			t.Fatal(err)
		}
	}
	// An earlier build ended the run and left its row.
	if _, err := st.DB().ExecContext(ctx, `UPDATE runs SET status='complete' WHERE id=?`, stale.ID); err != nil {
		t.Fatal(err)
	}
	n, err := svc.ExpireStaleApprovals(ctx)
	if err != nil || n != 1 {
		t.Fatalf("sweep = %d %v", n, err)
	}
	if a, err := svc.PendingApproval(ctx, live.ID); err != nil || a == nil {
		t.Fatalf("the live run lost its approval: %v %v", a, err)
	}
	if n := pending(); n != 1 {
		t.Fatalf("pending after the sweep = %d", n)
	}
}

// TestStatsTokenSplit checks the token counters per range. The split sums
// to tokens_billed plus tokens_cached, and the day rows sum to the totals.
func TestStatsTokenSplit(t *testing.T) {
	t.Parallel()
	st, err := storetest.OpenPath(filepath.Join(t.TempDir(), "t.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer st.Close()
	svc := runs.New(st, nil, nil)
	ctx := context.Background()
	now := time.Now().UTC()
	monthStart := time.Date(now.Year(), now.Month(), 1, 0, 0, 0, 0, time.UTC)

	type seed struct {
		age   time.Duration
		usage pricing.TokenUsage
	}
	seeds := []seed{
		{0, pricing.TokenUsage{Input: 100, Output: 50, CacheRead: 1000, CacheCreation: 10, Model: "claude"}},
		{10 * 24 * time.Hour, pricing.TokenUsage{Input: 7, Output: 3, CacheRead: 20, CacheCreation: 5, Model: "claude"}},
		{40 * 24 * time.Hour, pricing.TokenUsage{Input: 1, Output: 1, CacheRead: 1, CacheCreation: 1, Model: "claude"}},
	}
	for _, sd := range seeds {
		run, err := svc.Create(ctx, runs.CreateOpts{WorkspaceID: "ws1", JobID: "demo", JobName: "demo", Reason: runs.ReasonManual, Harness: "fake"})
		if err != nil {
			t.Fatal(err)
		}
		u := sd.usage
		if err := svc.Terminate(ctx, run.ID, runs.StatusComplete, runs.EndSentinel, &u); err != nil {
			t.Fatal(err)
		}
		at := now.Add(-sd.age).Format(time.RFC3339)
		if _, err := st.DB().Exec(`UPDATE runs SET started_at=? WHERE id=?`, at, run.ID); err != nil {
			t.Fatal(err)
		}
		if _, err := st.DB().Exec(`UPDATE run_turns SET started_at=? WHERE run_id=?`, at, run.ID); err != nil {
			t.Fatal(err)
		}
	}
	sum := func(in func(time.Duration) bool) runs.StatsTotals {
		var out runs.StatsTotals
		for _, sd := range seeds {
			if !in(sd.age) {
				continue
			}
			u := sd.usage
			out.Runs++
			out.TokensInput += u.Input
			out.TokensOutput += u.Output
			out.TokensCacheRead += u.CacheRead
			out.TokensCacheCreation += u.CacheCreation
			out.TokensBilled += u.Input + u.Output + u.CacheCreation
			out.TokensCached += u.CacheRead
		}
		return out
	}
	within := func(d time.Duration) func(time.Duration) bool {
		return func(age time.Duration) bool { return age < d }
	}
	tests := []struct {
		rng  string
		want runs.StatsTotals
	}{
		{"24h", sum(within(24 * time.Hour))},
		{"7d", sum(within(7 * 24 * time.Hour))},
		{"30d", sum(within(30 * 24 * time.Hour))},
		{"mtd", sum(func(age time.Duration) bool { return !now.Add(-age).Before(monthStart) })},
	}
	tokens := func(x runs.StatsTotals) [7]int64 {
		return [7]int64{int64(x.Runs), x.TokensInput, x.TokensOutput, x.TokensCacheRead, x.TokensCacheCreation, x.TokensBilled, x.TokensCached}
	}
	for _, tc := range tests {
		t.Run(tc.rng, func(t *testing.T) {
			rep, err := svc.Stats(ctx, runs.StatsOpts{Range: tc.rng})
			if err != nil {
				t.Fatal(err)
			}
			if tokens(rep.Totals) != tokens(tc.want) {
				t.Fatalf("totals %+v, want %+v", rep.Totals, tc.want)
			}
			if tokens(rep.MTD) != tokens(tests[3].want) {
				t.Fatalf("mtd %+v, want %+v", rep.MTD, tests[3].want)
			}
			got := rep.Totals
			if got.TokensInput+got.TokensOutput+got.TokensCacheRead+got.TokensCacheCreation != got.TokensBilled+got.TokensCached {
				t.Fatalf("split does not sum to billed plus cached: %+v", got)
			}
			var days runs.StatsTotals
			for _, d := range rep.Days {
				days.Runs += d.Runs
				days.TokensInput += d.TokensInput
				days.TokensOutput += d.TokensOutput
				days.TokensCacheRead += d.TokensCacheRead
				days.TokensCacheCreation += d.TokensCacheCreation
				days.TokensBilled += d.TokensBilled
				days.TokensCached += d.TokensCached
			}
			if tokens(days) != tokens(rep.Totals) {
				t.Fatalf("day rows %+v, want %+v", days, rep.Totals)
			}
		})
	}
}

// gateStub is a request ParkGate with a fixed answer that records RunEnded.
type gateStub struct {
	open  bool
	hint  string
	mu    sync.Mutex
	ended []runs.Status
}

func (g *gateStub) Name() string { return runs.GateRequest }

func (g *gateStub) Open(context.Context, string) (bool, bool, error) { return g.open, false, nil }

func (g *gateStub) Claim(context.Context, string) ([]runs.ParkDelivery, error) { return nil, nil }

func (g *gateStub) Settle(context.Context, string, []runs.ParkDelivery, runs.ResumeResult) error {
	return nil
}

func (g *gateStub) Stale(context.Context) ([]string, error) { return nil, nil }

func (g *gateStub) PromptHint(context.Context, runs.LaunchOpts) string { return g.hint }

func (g *gateStub) RunEnded(_ context.Context, _ string, st runs.Status) {
	g.mu.Lock()
	g.ended = append(g.ended, st)
	g.mu.Unlock()
}

// TestTerminateParksWithOpenRequest pins the park rule: a clean end with an
// open request parks; a failure stays a failure. RunEnded fires once.
func TestTerminateParksWithOpenRequest(t *testing.T) {
	t.Parallel()
	st, err := storetest.OpenPath(filepath.Join(t.TempDir(), "t.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer st.Close()
	svc := runs.New(st, nil, nil)
	gate := &gateStub{open: true}
	svc.SetParker(runs.NewParker(svc, nil, gate))
	ctx := context.Background()

	for _, tc := range []struct {
		status     runs.Status
		end        runs.EndReason
		wantStatus runs.Status
		wantEnd    runs.EndReason
	}{
		{runs.StatusComplete, runs.EndResult, runs.StatusParked, runs.EndRequest},
		{runs.StatusExited, runs.EndKill, runs.StatusParked, runs.EndRequest},
		{runs.StatusFailed, runs.EndFailed, runs.StatusFailed, runs.EndFailed},
	} {
		gate.mu.Lock()
		gate.ended = nil
		gate.mu.Unlock()
		run, err := svc.Create(ctx, runs.CreateOpts{WorkspaceID: "ws1", JobID: "demo", JobName: "demo", Harness: "claude"})
		if err != nil {
			t.Fatal(err)
		}
		if err := svc.Terminate(ctx, run.ID, tc.status, tc.end, nil); err != nil {
			t.Fatal(err)
		}
		if err := svc.Terminate(ctx, run.ID, tc.status, tc.end, nil); err != nil {
			t.Fatal(err)
		}
		got, err := svc.Get(ctx, run.ID)
		if err != nil {
			t.Fatal(err)
		}
		if got.Status != tc.wantStatus || got.EndReason != tc.wantEnd {
			t.Fatalf("%s: got %s/%s", tc.status, got.Status, got.EndReason)
		}
		gate.mu.Lock()
		ended := slices.Clone(gate.ended)
		gate.mu.Unlock()
		if len(ended) != 1 || ended[0] != tc.wantStatus {
			t.Fatalf("%s: RunEnded calls %v", tc.status, ended)
		}
	}
}

// TestUnparkCompletesParkedRun pins the dismiss path.
func TestUnparkCompletesParkedRun(t *testing.T) {
	t.Parallel()
	st, err := storetest.OpenPath(filepath.Join(t.TempDir(), "t.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer st.Close()
	svc := runs.New(st, nil, nil)
	gate := &gateStub{open: true}
	svc.SetParker(runs.NewParker(svc, nil, gate))
	ctx := context.Background()
	run, err := svc.Create(ctx, runs.CreateOpts{WorkspaceID: "ws1", JobID: "demo", JobName: "demo", Harness: "claude"})
	if err != nil {
		t.Fatal(err)
	}
	if err := svc.Terminate(ctx, run.ID, runs.StatusComplete, runs.EndResult, nil); err != nil {
		t.Fatal(err)
	}
	// A gate with an open item keeps the run parked.
	if err := svc.Unpark(ctx, run.ID, runs.EndRequestDismissed); err != nil {
		t.Fatal(err)
	}
	if got, _ := svc.Get(ctx, run.ID); got.Status != runs.StatusParked {
		t.Fatalf("unpark with open item: %s", got.Status)
	}
	gate.open = false
	if err := svc.Unpark(ctx, run.ID, runs.EndRequestDismissed); err != nil {
		t.Fatal(err)
	}
	got, _ := svc.Get(ctx, run.ID)
	if got.Status != runs.StatusComplete || got.EndReason != runs.EndRequestDismissed {
		t.Fatalf("got %s/%s", got.Status, got.EndReason)
	}
	if err := svc.Unpark(ctx, run.ID, runs.EndRequestDismissed); !errors.Is(err, runs.ErrNotParked) {
		t.Fatalf("second unpark: %v", err)
	}
}

// TestReopenTurns: a reopen adds a turn to the same run, and the run sums
// the tokens and the active time of its turns.
func TestReopenTurns(t *testing.T) {
	t.Parallel()
	svc, _, ctx := openTurnSvc(t)
	run, err := svc.Create(ctx, runs.CreateOpts{WorkspaceID: "ws", JobID: "j", JobName: "j", Harness: "claude", Reason: runs.ReasonManual, QueueID: "q1"})
	if err != nil {
		t.Fatal(err)
	}
	if err := svc.Terminate(ctx, run.ID, runs.StatusComplete, runs.EndResult, &pricing.TokenUsage{Input: 100, Output: 10}); err != nil {
		t.Fatal(err)
	}
	time.Sleep(5 * time.Millisecond)
	got, err := svc.Reopen(ctx, run.ID, runs.CreateOpts{WorkspaceID: "ws", JobID: "j", JobName: "j", Harness: "claude", Reason: runs.ReasonResume, QueueID: "q2"})
	if err != nil {
		t.Fatal(err)
	}
	if got.ID != run.ID || got.Status != runs.StatusRunning || got.EndedAt != nil || got.TurnCount != 2 {
		t.Fatalf("reopened run %+v", got)
	}
	time.Sleep(5 * time.Millisecond)
	if err := svc.Terminate(ctx, run.ID, runs.StatusComplete, runs.EndResult, &pricing.TokenUsage{Input: 50, Output: 5}); err != nil {
		t.Fatal(err)
	}
	got, err = svc.Get(ctx, run.ID)
	if err != nil {
		t.Fatal(err)
	}
	turns, err := svc.Turns(ctx, run.ID)
	if err != nil {
		t.Fatal(err)
	}
	if len(turns) != 2 || turns[0].Reason != runs.ReasonManual || turns[1].Reason != runs.ReasonResume ||
		turns[0].QueueID != "q1" || turns[1].QueueID != "q2" {
		t.Fatalf("turns %+v", turns)
	}
	if got.Tokens.Input != 150 || got.Tokens.Output != 15 || turns[1].Tokens.Input != 50 {
		t.Fatalf("run tokens %+v turn 2 tokens %+v", got.Tokens, turns[1].Tokens)
	}
	if got.DurationMS != turns[0].DurationMS+turns[1].DurationMS || got.DurationMS <= 0 {
		t.Fatalf("active %d, turns %d + %d", got.DurationMS, turns[0].DurationMS, turns[1].DurationMS)
	}
	all, err := svc.List(ctx, runs.ListOpts{Workspace: "ws"})
	if err != nil || len(all) != 1 {
		t.Fatalf("list %d runs, err %v", len(all), err)
	}
}

// TestReopenRace: of two concurrent reopens, one wins.
func TestReopenRace(t *testing.T) {
	t.Parallel()
	svc, _, ctx := openTurnSvc(t)
	run, err := svc.Create(ctx, runs.CreateOpts{WorkspaceID: "ws", JobID: "j", JobName: "j", Harness: "claude"})
	if err != nil {
		t.Fatal(err)
	}
	if err := svc.Terminate(ctx, run.ID, runs.StatusComplete, runs.EndResult, nil); err != nil {
		t.Fatal(err)
	}
	var wg sync.WaitGroup
	errs := make([]error, 2)
	for i := range errs {
		wg.Add(1)
		go func() {
			defer wg.Done()
			_, errs[i] = svc.Reopen(ctx, run.ID, runs.CreateOpts{WorkspaceID: "ws", JobID: "j", JobName: "j", Reason: runs.ReasonTrigger})
		}()
	}
	wg.Wait()
	ok, active := 0, 0
	for _, err := range errs {
		switch {
		case err == nil:
			ok++
		case errors.Is(err, runs.ErrRunActive):
			active++
		default:
			t.Fatal(err)
		}
	}
	got, _ := svc.Get(ctx, run.ID)
	if ok != 1 || active != 1 || got.TurnCount != 2 {
		t.Fatalf("ok %d active %d turns %d", ok, active, got.TurnCount)
	}
}

// TestReopenClearsOutcome: the human outcome of the last turn does not carry
// into the new turn.
func TestReopenClearsOutcome(t *testing.T) {
	t.Parallel()
	svc, _, ctx := openTurnSvc(t)
	run, err := svc.Create(ctx, runs.CreateOpts{WorkspaceID: "ws", JobID: "j", JobName: "j", Harness: "claude"})
	if err != nil {
		t.Fatal(err)
	}
	if err := svc.Terminate(ctx, run.ID, runs.StatusComplete, runs.EndResult, nil); err != nil {
		t.Fatal(err)
	}
	if _, err := svc.Mark(ctx, runs.MarkOpts{ID: run.ID, Status: runs.StatusFailed, Note: "wrong"}); err != nil {
		t.Fatal(err)
	}
	got, err := svc.Reopen(ctx, run.ID, runs.CreateOpts{WorkspaceID: "ws", JobID: "j", JobName: "j", Reason: runs.ReasonTrigger})
	if err != nil {
		t.Fatal(err)
	}
	if got.Outcome != nil || got.EffectiveStatus() != runs.StatusRunning {
		t.Fatalf("outcome %+v status %s", got.Outcome, got.EffectiveStatus())
	}
}

// TestReopenKeepsTerminalGuard: a late end of turn 1 does not close turn 2,
// and a second end of turn 2 does nothing.
func TestReopenKeepsTerminalGuard(t *testing.T) {
	t.Parallel()
	svc, _, ctx := openTurnSvc(t)
	run, err := svc.Create(ctx, runs.CreateOpts{WorkspaceID: "ws", JobID: "j", JobName: "j", Harness: "claude"})
	if err != nil {
		t.Fatal(err)
	}
	if err := svc.TerminateTurn(ctx, run.ID, 1, runs.StatusComplete, runs.EndResult, nil); err != nil {
		t.Fatal(err)
	}
	if _, err := svc.Reopen(ctx, run.ID, runs.CreateOpts{WorkspaceID: "ws", JobID: "j", JobName: "j", Reason: runs.ReasonTrigger}); err != nil {
		t.Fatal(err)
	}
	if err := svc.TerminateTurn(ctx, run.ID, 1, runs.StatusFailed, runs.EndKill, nil); err != nil {
		t.Fatal(err)
	}
	if got, _ := svc.Get(ctx, run.ID); got.Status != runs.StatusRunning {
		t.Fatalf("stale end closed turn 2: %s", got.Status)
	}
	if err := svc.TerminateTurn(ctx, run.ID, 2, runs.StatusComplete, runs.EndResult, nil); err != nil {
		t.Fatal(err)
	}
	if err := svc.TerminateTurn(ctx, run.ID, 2, runs.StatusFailed, runs.EndKill, nil); err != nil {
		t.Fatal(err)
	}
	got, _ := svc.Get(ctx, run.ID)
	turns, _ := svc.Turns(ctx, run.ID)
	if got.Status != runs.StatusComplete || len(turns) != 2 || turns[0].Status != runs.StatusComplete || turns[1].Status != runs.StatusComplete {
		t.Fatalf("run %s turns %+v", got.Status, turns)
	}
}

// TestTurnQueueIDUnique: one queue item starts at most one turn.
func TestTurnQueueIDUnique(t *testing.T) {
	t.Parallel()
	svc, _, ctx := openTurnSvc(t)
	run, err := svc.Create(ctx, runs.CreateOpts{WorkspaceID: "ws", JobID: "j", JobName: "j", Harness: "claude", QueueID: "q1"})
	if err != nil {
		t.Fatal(err)
	}
	if err := svc.Terminate(ctx, run.ID, runs.StatusComplete, runs.EndResult, nil); err != nil {
		t.Fatal(err)
	}
	if _, err := svc.Reopen(ctx, run.ID, runs.CreateOpts{WorkspaceID: "ws", JobID: "j", JobName: "j", Reason: runs.ReasonTrigger, QueueID: "q1"}); err == nil {
		t.Fatal("expected a unique queue id error")
	}
	got, _ := svc.Get(ctx, run.ID)
	if got.TurnCount != 1 || got.Status != runs.StatusComplete {
		t.Fatalf("failed reopen changed the run: turns %d status %s", got.TurnCount, got.Status)
	}
}

// TestCostByTurnMonth: a turn counts in the month it started, not the month
// of its run.
func TestCostByTurnMonth(t *testing.T) {
	t.Parallel()
	svc, st, ctx := openTurnSvc(t)
	const agentID, jobID = "agt_00000000a1", "jb_00000000b1"
	seedIndex(t, st, agentID, "ws", "a", "agent", "")
	seedIndex(t, st, jobID, "ws", "a/build", "job", agentID)
	run, err := svc.Create(ctx, runs.CreateOpts{WorkspaceID: "ws", JobID: jobID, JobName: "a/build", Harness: "claude"})
	if err != nil {
		t.Fatal(err)
	}
	usage := pricing.TokenUsage{Input: 1_000_000, Model: "default"}
	if err := svc.Terminate(ctx, run.ID, runs.StatusComplete, runs.EndResult, &usage); err != nil {
		t.Fatal(err)
	}
	now := time.Now().UTC()
	lastMonth := time.Date(now.Year(), now.Month(), 1, 0, 0, 0, 0, time.UTC).Add(-24 * time.Hour).Format(time.RFC3339Nano)
	if _, err := st.DB().Exec(`UPDATE run_turns SET started_at=? WHERE run_id=? AND n=1`, lastMonth, run.ID); err != nil {
		t.Fatal(err)
	}
	if _, err := st.DB().Exec(`UPDATE runs SET started_at=? WHERE id=?`, lastMonth, run.ID); err != nil {
		t.Fatal(err)
	}
	if _, err := svc.Reopen(ctx, run.ID, runs.CreateOpts{WorkspaceID: "ws", JobID: jobID, JobName: "a/build", Reason: runs.ReasonTrigger}); err != nil {
		t.Fatal(err)
	}
	usage = pricing.TokenUsage{Input: 1_000_000, Model: "default"}
	if err := svc.Terminate(ctx, run.ID, runs.StatusComplete, runs.EndResult, &usage); err != nil {
		t.Fatal(err)
	}
	want := pricing.TokenUsage{Input: 1_000_000, Model: "default"}
	want.ApplyRates()
	spends, err := svc.OwnerSpend(ctx, "ws", []string{agentID}, time.Date(now.Year(), now.Month(), 1, 0, 0, 0, 0, time.UTC))
	if err != nil {
		t.Fatal(err)
	}
	if got := spends[0][agentID]; want.CostUSD <= 0 || got.CostUSD != want.CostUSD || got.Tokens.Input != 1_000_000 || got.Tokens.Billed != 1_000_000 {
		t.Fatalf("spend %+v, want cost %v and 1M input tokens (turn 2 only)", got, want.CostUSD)
	}
}

// seedIndex adds a job_index row, so that the name and owner of id resolve.
func seedIndex(t *testing.T, st *store.Store, id, ws, name, kind, ownerID string) {
	t.Helper()
	if _, err := st.DB().Exec(`INSERT INTO job_index (id, workspace_id, name, path, kind, owner_id, updated_at) VALUES (?,?,?,?,?,?,?)`,
		id, ws, name, "/"+name, kind, ownerID, time.Now().UTC().Format(time.RFC3339)); err != nil {
		t.Fatal(err)
	}
}

func openTurnSvc(t *testing.T) (*runs.Service, *store.Store, context.Context) {
	t.Helper()
	st, err := storetest.OpenPath(filepath.Join(t.TempDir(), "t.db"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = st.Close() })
	return runs.New(st, nil, nil), st, context.Background()
}

// readyGate has one delivery ready per Claim, then nothing.
type readyGate struct {
	name    string
	waiting bool
	d       []runs.ParkDelivery
	settled []runs.ResumeResult
}

func (g *readyGate) Name() string { return g.name }

func (g *readyGate) Open(context.Context, string) (bool, bool, error) {
	return g.waiting, len(g.d) > 0, nil
}

func (g *readyGate) RunEnded(context.Context, string, runs.Status) {}

func (g *readyGate) Claim(context.Context, string) ([]runs.ParkDelivery, error) {
	d := g.d
	g.d = nil
	return d, nil
}

func (g *readyGate) Settle(_ context.Context, _ string, _ []runs.ParkDelivery, res runs.ResumeResult) error {
	g.settled = append(g.settled, res)
	return nil
}

func (g *readyGate) Stale(context.Context) ([]string, error) { return nil, nil }

func (g *readyGate) PromptHint(context.Context, runs.LaunchOpts) string { return "" }

type resumeStub struct{ calls, fresh []runs.ResumeOpts }

func (r *resumeStub) Resume(_ context.Context, prevID string, o runs.ResumeOpts) (*runs.Run, error) {
	r.calls = append(r.calls, o)
	return &runs.Run{ID: prevID, TurnCount: 2}, nil
}

func (r *resumeStub) Fresh(_ context.Context, _ string, o runs.ResumeOpts) (*runs.Run, error) {
	r.fresh = append(r.fresh, o)
	return nil, errors.New("no fresh")
}

// TestParkerResumesOnce pins E.2: a run that waits for a request answer and
// an agent reply resumes once, after both, with both parts in time order.
func TestParkerResumesOnce(t *testing.T) {
	t.Parallel()
	st, err := storetest.OpenPath(filepath.Join(t.TempDir(), "t.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer st.Close()
	svc := runs.New(st, nil, nil)
	t0 := time.Date(2026, 10, 6, 9, 0, 0, 0, time.UTC)
	req := &readyGate{name: runs.GateRequest, d: []runs.ParkDelivery{{Gate: runs.GateRequest, Prompt: "answer", At: t0.Add(time.Minute), Reason: runs.ReasonRequest}}}
	ask := &readyGate{name: runs.GateAsk, waiting: true, d: []runs.ParkDelivery{{Gate: runs.GateAsk, Prompt: "reply", At: t0, Reason: runs.ReasonReply, HopID: "hop_1", TraceID: "T1", Path: []string{"a"}}}}
	rs := &resumeStub{}
	p := runs.NewParker(svc, rs, req, ask)
	svc.SetParker(p)
	ctx := context.Background()
	run, err := svc.Create(ctx, runs.CreateOpts{WorkspaceID: "ws1", JobID: "demo", JobName: "demo", Harness: "claude", SessionID: "s1"})
	if err != nil {
		t.Fatal(err)
	}
	if err := svc.Terminate(ctx, run.ID, runs.StatusComplete, runs.EndResult, nil); err != nil {
		t.Fatal(err)
	}
	if got, _ := svc.Get(ctx, run.ID); got.Status != runs.StatusParked || got.EndReason != runs.EndRequest || len(rs.calls) != 0 {
		t.Fatalf("park: %s/%s calls %d", got.Status, got.EndReason, len(rs.calls))
	}
	ask.waiting = false
	if err := p.Wake(ctx, run.ID); err != nil {
		t.Fatal(err)
	}
	if err := p.Wake(ctx, run.ID); err != nil {
		t.Fatal(err)
	}
	if len(rs.calls) != 1 {
		t.Fatalf("resumes %d", len(rs.calls))
	}
	o := rs.calls[0]
	if o.Prompt != "reply\n\nanswer" || o.Reason != runs.ReasonReply || o.HopID != "hop_1" || o.TraceID != "T1" {
		t.Fatalf("resume %+v", o)
	}
	if len(req.settled) != 1 || len(ask.settled) != 1 || req.settled[0].RunID != run.ID {
		t.Fatalf("settled %v %v", req.settled, ask.settled)
	}
}

// errResumer fails every resume with err and counts the fresh runs.
type errResumer struct {
	err   error
	calls int
	fresh int
}

func (r *errResumer) Resume(context.Context, string, runs.ResumeOpts) (*runs.Run, error) {
	r.calls++
	return nil, r.err
}

func (r *errResumer) Fresh(context.Context, string, runs.ResumeOpts) (*runs.Run, error) {
	r.fresh++
	return nil, errors.New("no fresh")
}

// TestRestartGateResumesAtBoot: a run that a restart parked waits for the
// boot recovery, then resumes once as its next turn with the restart prompt.
func TestRestartGateResumesAtBoot(t *testing.T) {
	t.Parallel()
	svc, _, ctx := openTurnSvc(t)
	rs := &resumeStub{}
	p := runs.NewParker(svc, rs, runs.NewRestartGate(svc))
	svc.SetParker(p)
	run := restartParked(t, svc, "s1")
	if err := p.Wake(ctx, run.ID); err != nil {
		t.Fatal(err)
	}
	if len(rs.calls) != 0 {
		t.Fatalf("a wake before the boot recovery resumed: %+v", rs.calls)
	}
	if err := p.Recover(ctx); err != nil {
		t.Fatal(err)
	}
	if len(rs.calls) != 1 || rs.calls[0].Prompt != runs.RestartPrompt || rs.calls[0].Reason != runs.ReasonResume {
		t.Fatalf("resumes %+v", rs.calls)
	}
	if len(rs.fresh) != 0 {
		t.Fatalf("fresh runs %+v", rs.fresh)
	}
}

// TestRestartGateJoinsMessage: a message before the boot recovery resumes
// the run once, with the restart prompt first.
func TestRestartGateJoinsMessage(t *testing.T) {
	t.Parallel()
	svc, _, ctx := openTurnSvc(t)
	rs := &resumeStub{}
	svc.SetParker(runs.NewParker(svc, rs, runs.NewRestartGate(svc)))
	run := restartParked(t, svc, "s1")
	if _, err := svc.SendMessage(ctx, run.ID, "Also check the totals."); err != nil {
		t.Fatal(err)
	}
	want := runs.RestartPrompt + "\n\nAlso check the totals."
	if len(rs.calls) != 1 || rs.calls[0].Prompt != want || rs.calls[0].Reason != runs.ReasonMessage {
		t.Fatalf("resumes %+v", rs.calls)
	}
}

// TestRestartGateNoFresh: a run that cannot resume after a restart ends
// failed / session_gone with a reason, and never starts a fresh run.
func TestRestartGateNoFresh(t *testing.T) {
	t.Parallel()
	cases := []struct {
		name    string
		session string
		err     error
		calls   int
	}{
		{name: "harness cannot resume", session: "s1", err: runs.ErrResumeUnsupported, calls: 1},
		{name: "no session", err: runs.ErrNoSession},
		{name: "launch error", session: "s1", err: errors.New("job file is gone"), calls: 1},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			svc, _, ctx := openTurnSvc(t)
			rs := &errResumer{err: tc.err}
			p := runs.NewParker(svc, rs, runs.NewRestartGate(svc))
			svc.SetParker(p)
			run := restartParked(t, svc, tc.session)
			if err := p.Recover(ctx); err != nil {
				t.Fatal(err)
			}
			if rs.calls != tc.calls || rs.fresh != 0 {
				t.Fatalf("resumes %d fresh %d", rs.calls, rs.fresh)
			}
			got, err := svc.Get(ctx, run.ID)
			if err != nil {
				t.Fatal(err)
			}
			if got.Status != runs.StatusFailed || got.EndReason != runs.EndSessionGone {
				t.Fatalf("status=%s end=%s", got.Status, got.EndReason)
			}
			tl, err := svc.Timeline(ctx, run.ID)
			if err != nil {
				t.Fatal(err)
			}
			found := false
			for _, ev := range tl.Events {
				found = found || (ev.Kind == "error" && strings.Contains(string(ev.Detail), "could not continue after the restart"))
			}
			if !found {
				t.Fatal("no error event with the reason")
			}
		})
	}
}

// restartParked makes a run that a daemon restart parked.
func restartParked(t *testing.T, svc *runs.Service, session string) *runs.Run {
	t.Helper()
	ctx := context.Background()
	run, err := svc.Create(ctx, runs.CreateOpts{WorkspaceID: "ws1", JobID: "demo", JobName: "demo", Harness: "claude", SessionID: session})
	if err != nil {
		t.Fatal(err)
	}
	if err := svc.Terminate(ctx, run.ID, runs.StatusParked, runs.EndRestart, nil); err != nil {
		t.Fatal(err)
	}
	got, err := svc.Get(ctx, run.ID)
	if err != nil {
		t.Fatal(err)
	}
	if got.Status != runs.StatusParked || got.EndReason != runs.EndRestart {
		t.Fatalf("park: %s/%s", got.Status, got.EndReason)
	}
	return got
}

func TestCreateStampsViewer(t *testing.T) {
	t.Parallel()
	svc, aud, v := viewerSvc(t)
	ctx := t.Context()
	run, err := svc.Create(ctx, runs.CreateOpts{WorkspaceID: "ws", JobID: "j", ConversationID: "c1"})
	if err != nil {
		t.Fatal(err)
	}
	want, _ := v.Viewer(ctx, "ws", "c1")
	if run.ViewerID != want.ID || run.AudienceID != want.ID {
		t.Fatalf("viewer %q audience %q, want %q", run.ViewerID, run.AudienceID, want.ID)
	}
	hop, err := svc.Create(ctx, runs.CreateOpts{WorkspaceID: "ws", JobID: "j", ConversationID: "c1", ViewerID: "aud_x"})
	if err != nil || hop.ViewerID != "aud_x" || hop.AudienceID != "aud_x" {
		t.Fatalf("override: %+v (err %v)", hop, err)
	}
	cron, err := svc.Create(ctx, runs.CreateOpts{WorkspaceID: "ws", JobID: "j"})
	if err != nil {
		t.Fatal(err)
	}
	h, _ := aud.Household(ctx)
	if cron.ViewerID != h.ID {
		t.Fatalf("a run with no conversation reads with %q, want the household %q", cron.ViewerID, h.ID)
	}
	got, err := svc.Get(ctx, run.ID)
	if err != nil || got.ViewerID != want.ID || got.AudienceID != want.ID {
		t.Fatalf("get %+v (err %v)", got, err)
	}
	if b, _ := json.Marshal(got); strings.Contains(string(b), want.ID) {
		t.Fatalf("the audience must not be on the wire: %s", b)
	}
}

func TestRunsListFillsAudience(t *testing.T) {
	t.Parallel()
	svc, _, _ := viewerSvc(t)
	ctx := t.Context()
	if _, err := svc.Create(ctx, runs.CreateOpts{WorkspaceID: "ws", JobID: "j", ConversationID: "c1"}); err != nil {
		t.Fatal(err)
	}
	other, err := svc.Create(ctx, runs.CreateOpts{WorkspaceID: "ws", JobID: "j", ViewerID: "aud_x"})
	if err != nil {
		t.Fatal(err)
	}
	all, err := svc.List(ctx, runs.ListOpts{Workspace: "ws"})
	if err != nil || len(all) != 2 {
		t.Fatalf("list %d (err %v)", len(all), err)
	}
	for _, r := range all {
		if r.ViewerID == "" || r.AudienceID == "" {
			t.Fatalf("run %s: viewer %q audience %q", r.ID, r.ViewerID, r.AudienceID)
		}
	}
	vis := audience.Visibility{}
	got, err := svc.List(ctx, runs.ListOpts{Workspace: "ws", Visible: &vis, Self: other.ID})
	if err != nil || len(got) != 1 || got[0].ID != other.ID {
		t.Fatalf("no visible audience keeps only the own run: %d (err %v)", len(got), err)
	}
}

func TestReopenNarrowsAudience(t *testing.T) {
	t.Parallel()
	svc, aud, v := viewerSvc(t)
	ctx := t.Context()
	opts := runs.CreateOpts{WorkspaceID: "ws", JobID: "j", ConversationID: "c1", Reason: runs.ReasonManual}
	run, err := svc.Create(ctx, opts)
	if err != nil {
		t.Fatal(err)
	}
	if err := svc.Terminate(ctx, run.ID, runs.StatusComplete, runs.EndResult, nil); err != nil {
		t.Fatal(err)
	}
	// Emma leaves the room and Larco joins.
	v.members["c1"] = []audience.Member{"con_wa:11@lid", "con_wa:33@lid"}
	opts.Reason = runs.ReasonResume
	got, err := svc.Reopen(ctx, run.ID, opts)
	if err != nil {
		t.Fatal(err)
	}
	next, _ := v.Viewer(ctx, "ws", "c1")
	if got.ViewerID != next.ID {
		t.Fatalf("viewer %q, want the new viewer %q", got.ViewerID, next.ID)
	}
	a, err := aud.Get(ctx, "ws", got.AudienceID)
	if err != nil || !slices.Equal(a.Members, []audience.Member{"con_wa:11@lid"}) {
		t.Fatalf("audience %+v (err %v), want only the member of both turns", a, err)
	}
}

// roomViewers gives each conversation the current audience of one room.
type roomViewers struct {
	aud     *audience.Service
	members map[string][]audience.Member
}

func (v *roomViewers) Viewer(ctx context.Context, _, convID string) (audience.Audience, error) {
	if convID == "" {
		return v.aud.Household(ctx)
	}
	id, err := v.aud.Stamp(ctx, audience.Place{Instance: "con_wa", Room: convID}, v.members[convID])
	if err != nil {
		return audience.Audience{}, err
	}
	return v.aud.Get(ctx, "ws", id)
}

type noPeople struct{}

func (noPeople) PeopleOf(context.Context, string) ([]audience.Person, error) {
	return nil, nil
}

func viewerSvc(t *testing.T) (*runs.Service, *audience.Service, *roomViewers) {
	t.Helper()
	svc, st, _ := openTurnSvc(t)
	aud := audience.New(st, noPeople{}, func(string) string { return "" })
	v := &roomViewers{aud: aud, members: map[string][]audience.Member{
		"c1": {"con_wa:11@lid", "con_wa:22@lid"},
	}}
	return svc.WithViewers(v, aud), aud, v
}

// TestTerminateTurnJournalsRunEnd: the first terminal write of a turn writes
// one run row with the job, the status, the end reason, and the state
// counts. A park and a second terminal write write none; the end of a parked
// run writes one.
func TestTerminateTurnJournalsRunEnd(t *testing.T) {
	t.Parallel()
	st, err := storetest.OpenPath(filepath.Join(t.TempDir(), "t.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer st.Close()
	svc := runs.New(st, nil, nil).WithJournal(journal.New(st))
	gate := &gateStub{}
	svc.SetParker(runs.NewParker(svc, nil, gate))
	ctx := context.Background()
	for _, q := range []string{
		`INSERT INTO job_index (id, workspace_id, name, path, kind, updated_at) VALUES ('agt_ellis', 'ws1', 'ellis', 'p', 'agent', 't')`,
		`INSERT INTO job_index (id, workspace_id, name, path, owner_id, updated_at) VALUES ('jb_a', 'ws1', 'ellis/a', 'p', 'agt_ellis', 't')`,
	} {
		if _, err := st.DB().Exec(q); err != nil {
			t.Fatal(err)
		}
	}
	rowsOf := func(runID string) []string {
		t.Helper()
		rows, err := st.DB().Query(`SELECT family_id || '|' || text FROM journal WHERE kind = 'run' AND run_id = ? ORDER BY seq`, runID)
		if err != nil {
			t.Fatal(err)
		}
		defer rows.Close()
		var out []string
		for rows.Next() {
			var s string
			if err := rows.Scan(&s); err != nil {
				t.Fatal(err)
			}
			out = append(out, s)
		}
		return out
	}

	run, err := svc.Create(ctx, runs.CreateOpts{WorkspaceID: "ws1", JobID: "jb_a", JobName: "ellis/a", Harness: "claude"})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := st.DB().Exec(`INSERT INTO state_run_stats (owner_id, run_id, collection, inserted, updated, deleted) VALUES ('agt_ellis', ?, 'trips', 2, 1, 0)`, run.ID); err != nil {
		t.Fatal(err)
	}
	if err := svc.TerminateTurn(ctx, run.ID, 0, runs.StatusComplete, runs.EndResult, nil); err != nil {
		t.Fatal(err)
	}
	if err := svc.TerminateTurn(ctx, run.ID, 0, runs.StatusFailed, runs.EndKill, nil); err != nil {
		t.Fatal(err)
	}
	got := rowsOf(run.ID)
	if len(got) != 1 || !strings.HasPrefix(got[0], "agt_ellis|ellis/a complete (result) after ") || !strings.HasSuffix(got[0], "; state trips +2 ~1 -0") {
		t.Fatalf("rows = %q", got)
	}

	gate.open = true
	parked, err := svc.Create(ctx, runs.CreateOpts{WorkspaceID: "ws1", JobID: "jb_a", JobName: "ellis/a", Harness: "claude"})
	if err != nil {
		t.Fatal(err)
	}
	if err := svc.TerminateTurn(ctx, parked.ID, 0, runs.StatusComplete, runs.EndResult, nil); err != nil {
		t.Fatal(err)
	}
	if got := rowsOf(parked.ID); len(got) != 0 {
		t.Fatalf("parked rows = %q", got)
	}
	gate.open = false
	if err := svc.Unpark(ctx, parked.ID, runs.EndRequestDismissed); err != nil {
		t.Fatal(err)
	}
	if got := rowsOf(parked.ID); len(got) != 1 || !strings.Contains(got[0], "ellis/a complete ("+string(runs.EndRequestDismissed)+")") {
		t.Fatalf("unparked rows = %q", got)
	}

	// A run that a check step skipped did no work: the journal has no row,
	// and the end frame is run.skipped.
	skipped, err := svc.Create(ctx, runs.CreateOpts{WorkspaceID: "ws1", JobID: "jb_a", JobName: "ellis/a", Harness: "claude"})
	if err != nil {
		t.Fatal(err)
	}
	if err := svc.TerminateTurn(ctx, skipped.ID, 0, runs.StatusSkipped, runs.EndCheck, nil); err != nil {
		t.Fatal(err)
	}
	if got := rowsOf(skipped.ID); len(got) != 0 {
		t.Fatalf("skipped rows = %q", got)
	}
	if busCount(t, st, "run.skipped", skipped.ID) != 1 || busCount(t, st, "run.updated", skipped.ID) != 0 {
		t.Fatal("the skipped run did not end with one run.skipped frame")
	}
}

// TestTraceUsageSumsTokens checks that a chain trace sums the turn count,
// the cost, and the token split of its turns.
func TestTraceUsageSumsTokens(t *testing.T) {
	t.Parallel()
	svc, _, ctx := openTurnSvc(t)
	var want pricing.TokenTotals
	for _, u := range []pricing.TokenUsage{
		{Input: 100, Output: 50, CacheRead: 1000, CacheCreation: 10, Model: "claude"},
		{Input: 7, Output: 3, CacheRead: 20, CacheCreation: 5, Model: "claude"},
	} {
		run, err := svc.Create(ctx, runs.CreateOpts{WorkspaceID: "ws", JobID: "j", JobName: "j", Harness: "fake", TraceID: "T1"})
		if err != nil {
			t.Fatal(err)
		}
		if err := svc.Terminate(ctx, run.ID, runs.StatusComplete, runs.EndSentinel, &u); err != nil {
			t.Fatal(err)
		}
		want.Add(u)
	}
	got, err := svc.TraceUsage(ctx, "T1")
	if err != nil {
		t.Fatal(err)
	}
	if got.Turns != 2 || got.Tokens != want || got.CostUSD <= 0 {
		t.Fatalf("trace usage %+v, want 2 turns and %+v", got, want)
	}
}

// TestGateSkipIsNoRunOfTheJob: a run that a when: gate or a check step
// skipped is in the run list. It is not the last run of its job, and the
// stats do not count it.
func TestGateSkipIsNoRunOfTheJob(t *testing.T) {
	st, err := storetest.OpenPath(filepath.Join(t.TempDir(), "t.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer st.Close()
	svc := runs.New(st, nil, nil)
	ctx := context.Background()
	for _, end := range []runs.EndReason{runs.EndFailed, runs.EndWhen, runs.EndCheck} {
		run, err := svc.Create(ctx, runs.CreateOpts{WorkspaceID: "ws", JobID: "j", JobName: "j", Harness: "claude"})
		if err != nil {
			t.Fatal(err)
		}
		status := runs.StatusSkipped
		if end == runs.EndFailed {
			status = runs.StatusFailed
		}
		if err := svc.Terminate(ctx, run.ID, status, end, nil); err != nil {
			t.Fatal(err)
		}
	}
	last, live, err := svc.StatusByJob(ctx)
	if err != nil || last["j"] != runs.StatusFailed || len(live["j"]) != 0 {
		t.Fatalf("last run of the job: %v %v %v, want failed", last, live, err)
	}
	stats, err := svc.Stats(ctx, runs.StatsOpts{Range: "30d"})
	if err != nil || stats.Totals.Runs != 1 || stats.Totals.Failed != 1 {
		t.Fatalf("totals: %+v %v, want one run and one failure", stats.Totals, err)
	}
	if list, err := svc.List(ctx, runs.ListOpts{Workspace: "ws", Limit: 10}); err != nil || len(list) != 3 {
		t.Fatalf("list: %d runs %v, want all three", len(list), err)
	}
}

// TestStatsLeaveOutTests: a test of a step is in no count of its job: not
// in the run totals, the last status, the activity, or the run counts of
// the job. Its cost is in the totals and in the activity.
func TestStatsLeaveOutTests(t *testing.T) {
	t.Parallel()
	svc, st, ctx := openTurnSvc(t)
	seedIndex(t, st, "agt_a", "ws", "a", "agent", "")
	seedIndex(t, st, "jb_a1", "ws", "a/one", "job", "agt_a")
	put := func(role string, status runs.Status, end runs.EndReason, cost float64) {
		t.Helper()
		run, err := svc.Create(ctx, runs.CreateOpts{WorkspaceID: "ws", JobID: "jb_a1", JobName: "a/one", Kind: runs.KindJob, Harness: "fake", Role: role})
		if err != nil {
			t.Fatal(err)
		}
		if err := svc.Terminate(ctx, run.ID, status, end, &pricing.TokenUsage{HarnessUSD: cost}); err != nil {
			t.Fatal(err)
		}
	}
	totals := func() runs.StatsTotals {
		t.Helper()
		rep, err := svc.Stats(ctx, runs.StatsOpts{Range: "24h"})
		if err != nil {
			t.Fatal(err)
		}
		return rep.Totals
	}
	activity := func() runs.ActivityBin {
		t.Helper()
		now := time.Now()
		a, err := svc.Activity(ctx, runs.ActivityOpts{Workspace: "ws", From: now.Add(-time.Hour), To: now.Add(time.Hour), Bin: time.Hour, Group: runs.ActivityByJob})
		if err != nil {
			t.Fatal(err)
		}
		var sum runs.ActivityBin
		for _, r := range a.Rows {
			if r.Key != "jb_a1" {
				t.Fatalf("a row of another job: %+v", r)
			}
			for _, b := range r.Bins {
				sum.Done, sum.Failed, sum.CostUSD = sum.Done+b.Done, sum.Failed+b.Failed, sum.CostUSD+b.CostUSD
			}
		}
		return sum
	}
	put("", runs.StatusComplete, runs.EndResult, 1)
	cost := totals().CostUSD
	if cost <= 0 {
		t.Fatalf("the cost of the real run is not in the totals: %v", cost)
	}
	put(runs.RoleTest, runs.StatusFailed, runs.EndStep, 9)

	if got := totals(); got.Runs != 1 || got.OK != 1 || got.Failed != 0 || got.CostUSD <= cost {
		t.Fatalf("totals: %+v, want one run, no failure, and the cost of the test", got)
	}
	if last, live, err := svc.StatusByJob(ctx); err != nil || last["jb_a1"] != runs.StatusComplete || len(live["jb_a1"]) != 0 {
		t.Fatalf("last run of the job: %v %v %v, want complete", last, live, err)
	}
	ja, err := svc.JobActivity(ctx, "ws", 14, time.Now().Add(-time.Hour))
	if err != nil {
		t.Fatal(err)
	}
	if a := ja["jb_a1"]; a.RunCount != 1 || len(a.Recent) != 1 || a.LastStatus != runs.StatusComplete {
		t.Fatalf("job activity: %+v, want the one real run", a)
	}
	if n, err := svc.JobRunCount(ctx, "jb_a1"); err != nil || n != 1 {
		t.Fatalf("JobRunCount: %d %v, want 1", n, err)
	}
	if a := activity(); a.Done != 1 || a.Failed != 0 || a.CostUSD <= 1 {
		t.Fatalf("activity: %+v, want one done run, no failure, and the cost of the test", a)
	}
}
