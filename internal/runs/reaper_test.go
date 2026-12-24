package runs

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/trebi-ai/trebi/internal/job"

	agentvisor "github.com/trebi-ai/agent-visor"
	agentwire "github.com/trebi-ai/agent-wire"

	"github.com/trebi-ai/trebi/internal/home"
	"github.com/trebi-ai/trebi/internal/pricing"
	"github.com/trebi-ai/trebi/internal/secrets"
	"github.com/trebi-ai/trebi/internal/storetest"
	"github.com/trebi-ai/trebi/internal/visor"
	"github.com/trebi-ai/trebi/internal/waittest"
)

// stubHost is a session host that records each send. refuse makes a send
// with images fail as unsupported.
type stubHost struct {
	visor.Host  // the terminal methods are not used
	mu          sync.Mutex
	refuse      bool
	inputs      []agentvisor.Input
	onInterrupt func()
}

func (h *stubHost) Start(context.Context, agentvisor.StartSpec) (agentvisor.Session, error) {
	return agentvisor.Session{}, agentvisor.ErrUnsupported
}

func (h *stubHost) Session(_ context.Context, id string) (agentvisor.Session, error) {
	return agentvisor.Session{ID: id, State: agentvisor.StateIdle}, nil
}

func (h *stubHost) Send(_ context.Context, _ string, in agentvisor.Input) (agentvisor.Delivery, error) {
	if h.refuse && len(in.Attachments) > 0 {
		return "", agentvisor.ErrUnsupported
	}
	h.mu.Lock()
	defer h.mu.Unlock()
	h.inputs = append(h.inputs, in)
	return agentvisor.DeliveryPrompted, nil
}

func (h *stubHost) Interrupt(context.Context, string) error {
	if h.onInterrupt != nil {
		h.onInterrupt()
	}
	return nil
}

func (h *stubHost) Answer(context.Context, string, string, agentvisor.Answer) error { return nil }

func (h *stubHost) Stop(context.Context, string) error { return nil }

func (h *stubHost) Events(context.Context, agentvisor.Filter, uint64) (*agentvisor.EventStream, error) {
	return nil, agentvisor.ErrUnsupported
}

// cliReaperFixture builds a service + idle CLI run with a tracker already at
// a terminal result.
func cliReaperFixture(t *testing.T, opts CreateOpts) (*Service, *Run, *cliRun) {
	t.Helper()
	dir := t.TempDir()
	home.SetBase(dir)
	t.Setenv("TREBI_HOME", dir)
	t.Cleanup(func() { home.SetBase("") })
	_ = home.EnsureDirs()
	st, err := storetest.OpenPath(filepath.Join(dir, "trebi.db"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = st.Close() })
	svc := New(st, nil, nil)
	opts.Harness = "claude"
	opts.Runtime = "cli"
	run, err := svc.Create(context.Background(), opts)
	if err != nil {
		t.Fatal(err)
	}
	cr := &cliRun{sess: newStubCLISession(), tracker: agentwire.NewTracker()}
	cr.tracker.Observe(agentwire.Event{Type: agentwire.EventResult, Result: &agentwire.Result{Subtype: "success"}})
	svc.registerCLIRun(run.ID, cr)
	return svc, run, cr
}

// TestReaperCLIIdleTimeout pins the event-clock idle timeout (G.5): a
// genuinely idle CLI session times out, no pane involved.
func TestReaperCLIIdleTimeout(t *testing.T) {
	svc, run, _ := cliReaperFixture(t, CreateOpts{WorkspaceID: "ws", JobID: "j", JobName: "j", IdleTimeoutMS: 1000})
	r := NewReaper(svc)
	now := time.Now()
	r.checkOne(context.Background(), run, now, nil, false)                    // opens the idle clock
	r.checkOne(context.Background(), run, now.Add(2*time.Second), nil, false) // over the window
	got, err := svc.Get(context.Background(), run.ID)
	if err != nil {
		t.Fatal(err)
	}
	if got.Status != StatusTimedOut || got.EndReason != EndIdleTimeout {
		t.Fatalf("run: status=%s end=%s", got.Status, got.EndReason)
	}
}

// TestReaperCLIKeepAliveSuppressesMaxDuration pins the TUI parity fix: a
// keep-alive window outlives max duration, then closes with keep_alive.
func TestReaperCLIKeepAliveSuppressesMaxDuration(t *testing.T) {
	svc, run, cr := cliReaperFixture(t, CreateOpts{
		WorkspaceID: "ws", JobID: "j", JobName: "j", MaxDurationMS: 1000, KeepAliveMS: 60_000,
	})
	r := NewReaper(svc)
	cr.markKeepAlive(time.Now())
	r.checkOne(context.Background(), run, time.Now().Add(2*time.Second), nil, false)
	got, err := svc.Get(context.Background(), run.ID)
	if err != nil {
		t.Fatal(err)
	}
	if got.Status != StatusRunning {
		t.Fatalf("keep-alive run ended early: status=%s end=%s", got.Status, got.EndReason)
	}
	// Past the keep-alive window (and max duration): close with keep_alive.
	r.checkOne(context.Background(), run, time.Now().Add(2*time.Minute), nil, false)
	got, err = svc.Get(context.Background(), run.ID)
	if err != nil {
		t.Fatal(err)
	}
	if got.Status != StatusComplete || got.EndReason != EndKeepAlive {
		t.Fatalf("run: status=%s end=%s", got.Status, got.EndReason)
	}
}

func TestDetectCompletion(t *testing.T) {
	t.Parallel()
	id := "01TESTRUNID00000000000000001"
	sent := CompletionSentinel(id)
	if !DetectCompletion("done\n"+sent+"\n", id) {
		t.Fatal("expected detect")
	}
	// echo of instruction should not count
	echo := "When done, output exactly this: " + sent
	if DetectCompletion(echo, id) {
		t.Fatal("echo should not count")
	}
}

func TestReportedFailure(t *testing.T) {
	t.Parallel()
	id := "01TESTRUNID00000000000000001"
	sent := FailureSentinel(id)
	cases := []struct {
		name, text, key, want string
	}{
		{"line", "No network.\n" + sent + ": LunchMoney is not reachable\n", id, "LunchMoney is not reachable"},
		{"bare prefix, any key", "x\nTREBI_RUN_FAILED: no login", "", "no login"},
		{"bullet and backticks", "• `" + sent + ": no disk`", id, "no disk"},
		{"pane border", "│ " + sent + ": no disk │", id, "no disk"},
		{"last wins", sent + ": first\n" + sent + ": second", id, "second"},
		{"prompt echo", "in one line: " + sent + ": <reason>", id, ""},
		{"wrapped echo", "line and the reason in one line:\n" + sent + ": <reason>", id, ""},
		{"empty reason", sent + ":", id, ""},
		{"other turn", FailureSentinel(id+"_2") + ": no disk", id, ""},
		{"mid sentence", "I will print " + sent + ": x if it fails", id, ""},
	}
	for _, tc := range cases {
		got, ok := ReportedFailure(tc.text, tc.key)
		if got != tc.want || ok != (tc.want != "") {
			t.Errorf("%s: got %q %v, want %q", tc.name, got, ok, tc.want)
		}
	}
}

func TestReaperMaxDuration(t *testing.T) {
	dir := t.TempDir()
	home.SetBase(dir)
	t.Cleanup(func() { home.SetBase("") })
	_ = home.EnsureDirs()
	st, err := storetest.OpenPath(filepath.Join(dir, "trebi.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer st.Close()
	svc := New(st, nil, nil)
	ctx := context.Background()
	run, err := svc.Create(ctx, CreateOpts{
		WorkspaceID: "ws", JobID: "j", JobName: "j", Harness: "fake",
		MaxDurationMS: 1, // 1ms
	})
	if err != nil {
		t.Fatal(err)
	}
	// backdate started_at
	_, _ = st.DB().Exec(`UPDATE runs SET started_at=? WHERE id=?`,
		time.Now().UTC().Add(-time.Second).Format(time.RFC3339Nano), run.ID)

	r := NewReaper(svc)
	r.interval = time.Hour // we call Sweep manually
	r.Sweep(ctx)

	got, err := svc.Get(ctx, run.ID)
	if err != nil {
		t.Fatal(err)
	}
	if got.Status != StatusTimedOut {
		t.Fatalf("status=%s want timed_out", got.Status)
	}
	if got.EndReason != EndMaxDuration {
		t.Fatalf("end=%s want max_duration", got.EndReason)
	}
}

// TestReaperWithInterval pins the sweep interval: a run with a missing pane
// that the launch does not hold ends as session_gone within a few sweeps.
func TestReaperWithInterval(t *testing.T) {
	if got := NewReaper(nil).WithInterval(0).interval; got != 5*time.Second {
		t.Fatalf("interval for 0 = %v, want 5s", got)
	}
	dir := t.TempDir()
	home.SetBase(dir)
	t.Cleanup(func() { home.SetBase("") })
	_ = home.EnsureDirs()
	st, err := storetest.OpenPath(filepath.Join(dir, "trebi.db"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = st.Close() })
	svc := New(st, nil, nil)
	ctx := context.Background()
	run, err := svc.Create(ctx, CreateOpts{
		WorkspaceID: "ws", JobID: "j", JobName: "j", Harness: "fake", PaneSession: "trebi-missing-pane",
	})
	if err != nil {
		t.Fatal(err)
	}
	r := NewReaper(svc).WithInterval(20 * time.Millisecond)
	ctx, cancel := context.WithCancel(ctx)
	defer cancel()
	go r.Start(ctx)
	defer r.Stop()
	waittest.Until(t, "the sweep to end the run", func() bool {
		got, err := svc.Get(context.Background(), run.ID)
		return err == nil && got.Status == StatusExited && got.EndReason == EndSessionGone
	})
}

// openGate reports an open request for every run.
type openGate struct{}

func (openGate) Name() string                                                       { return GateRequest }
func (openGate) Open(context.Context, string) (bool, bool, error)                   { return true, false, nil }
func (openGate) RunEnded(context.Context, string, Status)                           {}
func (openGate) Claim(context.Context, string) ([]ParkDelivery, error)              { return nil, nil }
func (openGate) Settle(context.Context, string, []ParkDelivery, ResumeResult) error { return nil }
func (openGate) Stale(context.Context) ([]string, error)                            { return nil, nil }
func (openGate) PromptHint(context.Context, LaunchOpts) string                      { return "" }

// TestIdleWithOpenRequestParks pins the pane rule: an idle pane with an open
// request parks at once, without the idle timeout.
func TestIdleWithOpenRequestParks(t *testing.T) {
	dir := t.TempDir()
	home.SetBase(dir)
	t.Setenv("TREBI_HOME", dir)
	t.Cleanup(func() { home.SetBase("") })
	st, err := storetest.OpenPath(filepath.Join(dir, "trebi.db"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = st.Close() })
	svc := New(st, nil, nil)
	svc.SetParker(NewParker(svc, nil, openGate{}))
	run, err := svc.Create(context.Background(), CreateOpts{WorkspaceID: "ws", JobID: "j", JobName: "j", IdleTimeoutMS: 3_600_000})
	if err != nil {
		t.Fatal(err)
	}
	r := NewReaper(svc)
	if !r.checkIdle(context.Background(), run, "> ", time.Now()) {
		t.Fatal("checkIdle did not stop")
	}
	got, err := svc.Get(context.Background(), run.ID)
	if err != nil {
		t.Fatal(err)
	}
	if got.Status != StatusParked || got.EndReason != EndRequest {
		t.Fatalf("run: status=%s end=%s", got.Status, got.EndReason)
	}
}

// TestReaperPerTurnLimit: max duration counts from the start of the turn, so
// a reopened run is not ended by the age of its first turn.
func TestReaperPerTurnLimit(t *testing.T) {
	dir := t.TempDir()
	home.SetBase(dir)
	t.Cleanup(func() { home.SetBase("") })
	_ = home.EnsureDirs()
	st, err := storetest.OpenPath(filepath.Join(dir, "trebi.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer st.Close()
	svc := New(st, nil, nil)
	ctx := context.Background()
	opts := CreateOpts{WorkspaceID: "ws", JobID: "j", JobName: "j", Harness: "fake", MaxDurationMS: time.Hour.Milliseconds()}
	run, err := svc.Create(ctx, opts)
	if err != nil {
		t.Fatal(err)
	}
	old := time.Now().UTC().Add(-2 * time.Hour).Format(time.RFC3339Nano)
	if _, err := st.DB().Exec(`UPDATE runs SET started_at=?, turn_started_at=? WHERE id=?`, old, old, run.ID); err != nil {
		t.Fatal(err)
	}
	if err := svc.Terminate(ctx, run.ID, StatusComplete, EndResult, nil); err != nil {
		t.Fatal(err)
	}
	opts.Reason = ReasonTrigger
	if _, err := svc.Reopen(ctx, run.ID, opts); err != nil {
		t.Fatal(err)
	}
	r := NewReaper(svc)
	r.interval = time.Hour
	r.Sweep(ctx)
	got, err := svc.Get(ctx, run.ID)
	if err != nil {
		t.Fatal(err)
	}
	if got.EndReason == EndMaxDuration {
		t.Fatalf("turn 2 ended by the age of turn 1: %s %s", got.Status, got.EndReason)
	}
}

// TestKeepAliveTokens: when the reaper closes a keep-alive turn, the turn
// keeps the usage of every result it had, not only the last one.
func TestKeepAliveTokens(t *testing.T) {
	svc, run, cr := cliReaperFixture(t, CreateOpts{WorkspaceID: "ws", JobID: "j", JobName: "j", KeepAliveMS: 60_000})
	cr.turn = run.TurnCount
	cr.addUsage(&pricing.TokenUsage{Input: 100, Output: 10, Model: "default"})
	cr.addUsage(&pricing.TokenUsage{Input: 50, Output: 5, Model: "default"})
	cr.markKeepAlive(time.Now())
	r := NewReaper(svc)
	r.checkOne(context.Background(), run, time.Now().Add(2*time.Minute), nil, false)
	got, err := svc.Get(context.Background(), run.ID)
	if err != nil {
		t.Fatal(err)
	}
	if got.EndReason != EndKeepAlive || got.Tokens.Input != 150 || got.Tokens.Output != 15 {
		t.Fatalf("run end %s tokens %+v", got.EndReason, got.Tokens)
	}
	turns, err := svc.Turns(context.Background(), run.ID)
	if err != nil || len(turns) != 1 || turns[0].Tokens.Input != 150 {
		t.Fatalf("turns %+v err %v", turns, err)
	}
}

// TestTeardownKeepsTurnTokens: the turn tokens survive a stop that
// unregisters the CLI run before the terminal write.
func TestTeardownKeepsTurnTokens(t *testing.T) {
	cases := []struct {
		name string
		end  EndReason
		stop func(*Service, *Run, *cliRun)
	}{
		{"keep-alive", EndKeepAlive, func(svc *Service, run *Run, cr *cliRun) {
			cr.markKeepAlive(time.Now())
			NewReaper(svc).checkOne(context.Background(), run, time.Now().Add(2*time.Minute), nil, false)
		}},
		{"kill", EndKill, func(svc *Service, run *Run, _ *cliRun) {
			if err := svc.Kill(context.Background(), run.ID); err != nil {
				t.Fatal(err)
			}
		}},
		{"replace", EndReplace, func(svc *Service, run *Run, _ *cliRun) {
			svc.overlapReplace(context.Background(), []*Run{run})
		}},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			svc, run, cr := cliReaperFixture(t, CreateOpts{WorkspaceID: "ws", JobID: "j", JobName: "j", KeepAliveMS: 60_000})
			h := &stubHost{}
			cr.sess = stubSession(h)
			h.onInterrupt = func() { svc.unregisterCLIRun(run.ID, cr) }
			cr.turn = run.TurnCount
			cr.addUsage(&pricing.TokenUsage{Input: 100, Output: 10, Model: "default"})
			cr.addUsage(&pricing.TokenUsage{Input: 50, Output: 5, Model: "default"})
			tc.stop(svc, run, cr)
			got, err := svc.Get(context.Background(), run.ID)
			if err != nil {
				t.Fatal(err)
			}
			if got.EndReason != tc.end || got.Tokens.Input != 150 || got.Tokens.Output != 15 {
				t.Fatalf("run end %s tokens %+v", got.EndReason, got.Tokens)
			}
			turns, err := svc.Turns(context.Background(), run.ID)
			if err != nil || len(turns) != 1 || turns[0].Tokens.Input != 150 {
				t.Fatalf("turns %+v err %v", turns, err)
			}
		})
	}
}

// stubSession is a visor session on h with no events.
func stubSession(h *stubHost) *visor.Session { return visor.Quiet(h, "stub") }

func newStubCLISession() *visor.Session { return stubSession(&stubHost{}) }

func TestPaneLogRedacts(t *testing.T) {
	dir := t.TempDir()
	home.SetBase(dir)
	t.Cleanup(func() { home.SetBase("") })
	if err := home.EnsureDirs(); err != nil {
		t.Fatal(err)
	}
	st, err := storetest.OpenPath(filepath.Join(dir, "trebi.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer st.Close()
	svc := New(st, nil, nil)
	r := NewReaper(svc)
	run := &Run{ID: "01PANEREDACT0000000000000001"}
	svc.holdRunSecrets(run.ID, map[string]secrets.Secret{"TOK": "pane-value-12345"})
	r.capturePaneLog(run, "export TOKEN=pane-value-12345")

	data, err := os.ReadFile(filepath.Join(home.RunsLogDir(), run.ID+".log"))
	if err != nil {
		t.Fatal(err)
	}
	if strings.Contains(string(data), "pane-value-12345") || !strings.Contains(string(data), "‹secret:TOK›") {
		t.Fatalf("log %q", data)
	}
}

// TestReaperCLIKeepAliveRestartsAtEachResult: a result of a later turn opens a
// full keep-alive window, not the rest of the window of the first result.
func TestReaperCLIKeepAliveRestartsAtEachResult(t *testing.T) {
	svc, run, cr := cliReaperFixture(t, CreateOpts{WorkspaceID: "ws", JobID: "j", JobName: "j", KeepAliveMS: 60_000})
	ctx := context.Background()
	cr.turn = run.TurnCount
	cr.markKeepAlive(time.Now().Add(-10 * time.Minute))
	ev := agentwire.Event{Type: agentwire.EventResult, Result: &agentwire.Result{Subtype: "success", Text: "done"}}
	cr.tracker.Observe(ev)
	svc.finishCLIResult(ctx, run.ID, LaunchOpts{}, cr, ev)
	r := NewReaper(svc)
	r.checkOne(ctx, run, time.Now(), nil, false)
	if got, err := svc.Get(ctx, run.ID); err != nil || got.Status != StatusRunning {
		t.Fatalf("run ended at the second result: %+v %v", got, err)
	}
	r.checkOne(ctx, run, time.Now().Add(2*time.Minute), nil, false)
	if got, err := svc.Get(ctx, run.ID); err != nil || got.EndReason != EndKeepAlive {
		t.Fatalf("run after the window: %+v %v", got, err)
	}
}

// TestReaperSkipsRecoveringRun: a cli run that the boot reconcile waits for
// has no session yet. The reaper leaves it alone until the mark is clear.
func TestReaperSkipsRecoveringRun(t *testing.T) {
	svc, run, _ := cliReaperFixture(t, CreateOpts{WorkspaceID: "ws", JobID: "j", JobName: "j", MaxDurationMS: 1})
	ctx := context.Background()
	svc.unregisterCLIRun(run.ID, svc.cliRunFor(run.ID))
	r := NewReaper(svc)
	later := time.Now().Add(time.Minute)
	svc.markRecovering(run.ID, true)
	r.checkOne(ctx, run, later, nil, false)
	if got, err := svc.Get(ctx, run.ID); err != nil || got.Status != StatusRunning {
		t.Fatalf("recovering run ended: %+v %v", got, err)
	}
	svc.markRecovering(run.ID, false)
	r.checkOne(ctx, run, later, nil, false)
	if got, err := svc.Get(ctx, run.ID); err != nil || got.Status != StatusExited || got.EndReason != EndSessionGone {
		t.Fatalf("run after the mark: %+v %v", got, err)
	}
}

// TestReaperCLIReplayedKeepAlive: after a daemon restart, the keep-alive
// window continues from the replayed result, and the run keeps its tokens.
func TestReaperCLIReplayedKeepAlive(t *testing.T) {
	for _, tc := range []struct {
		name   string
		ago    time.Duration
		status Status
	}{
		{"window open", time.Minute, StatusRunning},
		{"window over", 10 * time.Minute, StatusComplete},
	} {
		t.Run(tc.name, func(t *testing.T) {
			svc, run, _ := cliReaperFixture(t, CreateOpts{WorkspaceID: "ws", JobID: "j", JobName: "j", KeepAliveMS: 300_000})
			ctx := context.Background()
			cr := &cliRun{sess: newStubCLISession(), tracker: agentwire.NewTracker(), turn: run.TurnCount}
			cr.replayEvent(agentwire.Event{
				Type: agentwire.EventResult, At: time.Now().Add(-tc.ago),
				Result: &agentwire.Result{Subtype: "success", Usage: agentwire.Usage{Input: 100, Output: 10}},
			}, "claude-sonnet-5-5")
			svc.registerCLIRun(run.ID, cr)
			NewReaper(svc).checkOne(ctx, run, time.Now(), nil, false)
			got, err := svc.Get(ctx, run.ID)
			if err != nil || got.Status != tc.status {
				t.Fatalf("run: %+v %v", got, err)
			}
			if tc.status == StatusComplete && (got.EndReason != EndKeepAlive || got.Tokens.Input != 100) {
				t.Fatalf("end=%s tokens=%+v", got.EndReason, got.Tokens)
			}
		})
	}
}

// TestReaperCLIBackgroundTasksHoldSession: an open background task holds the
// session past the keep-alive window, and the window opens when the task
// ends. Max duration still ends the run.
func TestReaperCLIBackgroundTasksHoldSession(t *testing.T) {
	one, zero := 1, 0
	ctx := context.Background()
	t.Run("keep-alive", func(t *testing.T) {
		svc, run, cr := cliReaperFixture(t, CreateOpts{WorkspaceID: "ws", JobID: "j", JobName: "j", KeepAliveMS: 60_000, IdleTimeoutMS: 1000})
		r := NewReaper(svc)
		now := time.Now()
		cr.restartKeepAlive(now.Add(-10 * time.Minute))
		cr.tracker.Observe(agentwire.Event{Type: agentwire.EventStatus, Background: &one})
		for _, at := range []time.Duration{0, 5 * time.Minute, 20 * time.Minute} {
			r.checkOne(ctx, run, now.Add(at), nil, false)
			if got, err := svc.Get(ctx, run.ID); err != nil || got.Status != StatusRunning {
				t.Fatalf("run ended with an open task at +%s: %+v %v", at, got, err)
			}
		}
		cr.tracker.Observe(agentwire.Event{Type: agentwire.EventStatus, Background: &zero})
		r.checkOne(ctx, run, now.Add(21*time.Minute), nil, false)
		if got, err := svc.Get(ctx, run.ID); err != nil || got.Status != StatusRunning {
			t.Fatalf("run ended when the task ended: %+v %v", got, err)
		}
		r.checkOne(ctx, run, now.Add(23*time.Minute), nil, false)
		if got, err := svc.Get(ctx, run.ID); err != nil || got.EndReason != EndKeepAlive {
			t.Fatalf("run after the window: %+v %v", got, err)
		}
	})
	t.Run("max duration", func(t *testing.T) {
		svc, run, cr := cliReaperFixture(t, CreateOpts{WorkspaceID: "ws", JobID: "j", JobName: "j", KeepAliveMS: 60_000, MaxDurationMS: 1000})
		cr.restartKeepAlive(time.Now())
		cr.tracker.Observe(agentwire.Event{Type: agentwire.EventStatus, Background: &one})
		NewReaper(svc).checkOne(ctx, run, time.Now().Add(2*time.Second), nil, false)
		if got, err := svc.Get(ctx, run.ID); err != nil || got.EndReason != EndMaxDuration {
			t.Fatalf("run: %+v %v", got, err)
		}
	})
}

// TestReaperCLIBackgroundWithoutKeepAlive: a run with no keep_alive does not
// end at the result while a background task runs. After the task, the
// session lingers for backgroundGrace, and the run completes with result.
func TestReaperCLIBackgroundWithoutKeepAlive(t *testing.T) {
	one, zero := 1, 0
	ctx := context.Background()
	svc, run, cr := cliReaperFixture(t, CreateOpts{WorkspaceID: "ws", JobID: "j", JobName: "j"})
	cr.turn = run.TurnCount
	cr.tracker.Observe(agentwire.Event{Type: agentwire.EventStatus, Background: &one})
	ev := agentwire.Event{Type: agentwire.EventResult, Result: &agentwire.Result{Subtype: "success", Text: "started"}}
	cr.tracker.Observe(ev)
	svc.finishCLIResult(ctx, run.ID, LaunchOpts{}, cr, ev)
	r := NewReaper(svc)
	now := time.Now()
	r.checkOne(ctx, run, now.Add(10*time.Minute), nil, false)
	if got, err := svc.Get(ctx, run.ID); err != nil || got.Status != StatusRunning {
		t.Fatalf("run ended with an open task: %+v %v", got, err)
	}
	cr.tracker.Observe(agentwire.Event{Type: agentwire.EventStatus, At: now.Add(11 * time.Minute), Background: &zero})
	r.checkOne(ctx, run, now.Add(11*time.Minute), nil, false)
	r.checkOne(ctx, run, now.Add(11*time.Minute+30*time.Second), nil, false)
	if got, err := svc.Get(ctx, run.ID); err != nil || got.Status != StatusRunning {
		t.Fatalf("run ended in the grace window: %+v %v", got, err)
	}
	r.checkOne(ctx, run, now.Add(13*time.Minute), nil, false)
	if got, err := svc.Get(ctx, run.ID); err != nil || got.Status != StatusComplete || got.EndReason != EndResult {
		t.Fatalf("run after the grace window: %+v %v", got, err)
	}
}

// TestReaperCLIKeepAliveFollowsActivity: events after the result (a turn
// that the harness starts by itself) and an open tool keep the window open.
func TestReaperCLIKeepAliveFollowsActivity(t *testing.T) {
	ctx := context.Background()
	svc, run, cr := cliReaperFixture(t, CreateOpts{WorkspaceID: "ws", JobID: "j", JobName: "j", KeepAliveMS: 60_000})
	r := NewReaper(svc)
	now := time.Now()
	cr.restartKeepAlive(now)
	cr.tracker.Observe(agentwire.Event{Type: agentwire.EventAssistant, At: now.Add(50 * time.Second), Text: "the task ended"})
	r.checkOne(ctx, run, now.Add(90*time.Second), nil, false)
	if got, err := svc.Get(ctx, run.ID); err != nil || got.Status != StatusRunning {
		t.Fatalf("run ended during the report turn: %+v %v", got, err)
	}
	cr.tracker.Observe(agentwire.Event{Type: agentwire.EventTool, At: now.Add(100 * time.Second), Tool: &agentwire.ToolEvent{ID: "t1", Name: "Bash", Status: "started"}})
	r.checkOne(ctx, run, now.Add(10*time.Minute), nil, false)
	if got, err := svc.Get(ctx, run.ID); err != nil || got.Status != StatusRunning {
		t.Fatalf("run ended with an open tool: %+v %v", got, err)
	}
	cr.tracker.Observe(agentwire.Event{Type: agentwire.EventTool, At: now.Add(11 * time.Minute), Tool: &agentwire.ToolEvent{ID: "t1", Name: "Bash", Status: "completed"}})
	r.checkOne(ctx, run, now.Add(13*time.Minute), nil, false)
	if got, err := svc.Get(ctx, run.ID); err != nil || got.EndReason != EndKeepAlive {
		t.Fatalf("run after the window: %+v %v", got, err)
	}
}

// TestReaperOutputsGate: a fresh completion sentinel with outputs that do
// not fit sends the fix to the pane once. A second sentinel with the same
// outputs ends the run failed on its outputs.
func TestReaperOutputsGate(t *testing.T) {
	dir := t.TempDir()
	home.SetBase(dir)
	t.Cleanup(func() { home.SetBase("") })
	_ = home.EnsureDirs()
	st, err := storetest.OpenPath(filepath.Join(dir, "trebi.db"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = st.Close() })
	svc := New(st, nil, nil)
	h := &paneStub{}
	svc.panes = visor.NewPanes(func(context.Context) (visor.Host, error) { return h, nil })
	ctx := context.Background()
	run, err := svc.Create(ctx, CreateOpts{
		WorkspaceID: "ws", JobID: "demo", JobName: "demo", Harness: "fake", PaneSession: "pane-1",
		Outputs: job.Outputs{{Name: "title", Type: job.InputString, Required: true}},
	})
	if err != nil {
		t.Fatal(err)
	}
	sentinel := CompletionSentinel(run.sentinelKey())
	fix := outputsFixAsk + "\n- no outputs given.\nCall run.answer again with title. Then print the completion line again: `" + sentinel + "`"
	r := NewReaper(svc)
	now := time.Now()

	h.show(sentinel)
	r.gateCompletion(ctx, run, sentinel+"\n", now)
	got, err := svc.Get(ctx, run.ID)
	if err != nil || got.Status != StatusRunning || got.OutputFixes != 1 || got.OutputsState != OutputsPending {
		t.Fatalf("after the fix: %s/%s fixes %d state %s (err %v)", got.Status, got.EndReason, got.OutputFixes, got.OutputsState, err)
	}
	if in := h.sent(); !slices.Equal(in, []string{fix, "\r"}) {
		t.Fatalf("the pane got %q, want the fix text and Enter", in)
	}

	h.show(sentinel + "\n" + sentinel)
	r.gateCompletion(ctx, run, sentinel+"\n"+sentinel+"\n", now)
	got, err = svc.Get(ctx, run.ID)
	if err != nil || got.Status != StatusFailed || got.EndReason != EndOutput || got.OutputsState != OutputsInvalid {
		t.Fatalf("after the second sentinel: %s/%s state %s (err %v)", got.Status, got.EndReason, got.OutputsState, err)
	}
	if in := h.sent(); !slices.Equal(in, []string{"\x03"}) {
		t.Fatalf("the pane got %q after the second sentinel, want only the stop of the teardown", in)
	}
}

// paneStub is a session host that shows a fixed screen and records what
// goes into the pane.
type paneStub struct {
	stubHost
	mu     sync.Mutex
	screen string
	input  []string
}

func (h *paneStub) Keys(_ context.Context, _ string, data []byte) error {
	h.mu.Lock()
	defer h.mu.Unlock()
	h.input = append(h.input, string(data))
	return nil
}

func (h *paneStub) Paste(_ context.Context, _, text string) error {
	h.mu.Lock()
	defer h.mu.Unlock()
	h.input = append(h.input, text)
	return nil
}

func (h *paneStub) Screen(context.Context, string) (agentvisor.Screen, error) {
	h.mu.Lock()
	defer h.mu.Unlock()
	return agentvisor.Screen{Lines: strings.Split(h.screen, "\n")}, nil
}

func (h *paneStub) Output(context.Context, string) (string, error) {
	return "", errors.New("the pane keeps no history")
}

// show sets the screen of the pane.
func (h *paneStub) show(screen string) {
	h.mu.Lock()
	defer h.mu.Unlock()
	h.screen = screen
}

// sent gives and drops what went into the pane.
func (h *paneStub) sent() []string {
	h.mu.Lock()
	defer h.mu.Unlock()
	out := h.input
	h.input = nil
	return out
}
