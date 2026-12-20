package runs

import (
	"context"
	"errors"
	"net"
	"os"
	"path/filepath"
	"sync"
	"testing"
	"time"

	agentvisor "github.com/trebi-ai/agent-visor"
	agentwire "github.com/trebi-ai/agent-wire"
	"github.com/trebi-ai/trebi/internal/agentcli"
	"github.com/trebi-ai/trebi/internal/home"
	"github.com/trebi-ai/trebi/internal/storetest"
	"github.com/trebi-ai/trebi/internal/visor"
	"github.com/trebi-ai/trebi/internal/waittest"
)

// TestWantsCLI pins the runtime selection (Part F/J).
func TestWantsCLI(t *testing.T) {
	svc := &Service{cliDriver: agentwire.FakeDriver{}}
	claude, _ := agentcli.ByName("claude")
	if !svc.wantsCLI(claude, LaunchOpts{}) {
		t.Fatal("default runtime must be cli")
	}
	if svc.wantsCLI(claude, LaunchOpts{CreateOpts: CreateOpts{Runtime: "tui"}}) {
		t.Fatal("runtime: tui must force the pane")
	}
	t.Setenv("TREBI_HARNESS_RUNTIME", "tui")
	if svc.wantsCLI(claude, LaunchOpts{}) {
		t.Fatal("kill switch must force the pane")
	}
	t.Setenv("TREBI_HARNESS_RUNTIME", "")
	// A harness with no proven wire stays on the pane.
	plain := &Service{}
	unknown, _ := agentcli.ByName("unknown")
	if plain.wantsCLI(unknown, LaunchOpts{}) {
		t.Fatal("driverless harness must stay on the pane")
	}
	if !plain.wantsCLI(claude, LaunchOpts{}) {
		t.Fatal("claude has a built-in driver")
	}
	// grok and omp moved to the wire with agent-wire v0.7.0.
	for _, name := range []string{"grok", "omp"} {
		tool, ok := agentcli.ByName(name)
		if !ok || !plain.wantsCLI(tool, LaunchOpts{}) {
			t.Fatalf("%s must use the wire", name)
		}
	}
}

// TestWantsCLIFileRuntime pins Part J: tools.<name>.runtime tui and the
// global harness.runtime kill switch both force the pane; other tools keep
// the cli default.
func TestWantsCLIFileRuntime(t *testing.T) {
	dir := t.TempDir()
	home.SetBase(dir)
	t.Setenv("TREBI_HOME", dir)
	t.Cleanup(func() { home.SetBase("") })

	writeCfg := func(body string) {
		t.Helper()
		if err := os.WriteFile(filepath.Join(dir, "config.yaml"), []byte(body), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	svc := &Service{cliDriver: agentwire.FakeDriver{}}
	claude, _ := agentcli.ByName("claude")
	codex, _ := agentcli.ByName("codex")

	writeCfg("harness:\n  runtime: tui\n")
	if svc.wantsCLI(claude, LaunchOpts{}) {
		t.Fatal("global kill switch must force the pane")
	}
	writeCfg("tools:\n  claude:\n    runtime: tui\n")
	if svc.wantsCLI(claude, LaunchOpts{}) {
		t.Fatal("tools.claude.runtime must force the pane")
	}
	if !svc.wantsCLI(codex, LaunchOpts{}) {
		t.Fatal("another tool must stay on the cli default")
	}
	writeCfg("tools:\n  claude:\n    runtime: cli\n")
	if !svc.wantsCLI(claude, LaunchOpts{}) {
		t.Fatal("tools.claude.runtime cli must restore the wire")
	}
}

// TestCLIRunModel pins the model order of a result: the usage model, then
// the session model from init, then the launch model. The init model goes on
// the run row and the turn row.
func TestCLIRunModel(t *testing.T) {
	cases := []struct {
		name, usage, init, launch, want string
	}{
		{name: "launch only", launch: "opus", want: "opus"},
		{name: "init wins over launch", init: "claude-opus-5-5", launch: "opus", want: "claude-opus-5-5"},
		{name: "usage wins", usage: "claude-sonnet-5-5", init: "claude-opus-5-5", launch: "opus", want: "claude-sonnet-5-5"},
		{name: "none", want: ""},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			cr := &cliRun{}
			cr.setModel(tc.init)
			res := &agentwire.Result{}
			res.Usage.Model = tc.usage
			if got := cr.tokenUsage(res, tc.launch).Model; got != tc.want {
				t.Fatalf("model = %q, want %q", got, tc.want)
			}
		})
	}
	if (&cliRun{}).tokenUsage(nil, "opus") != nil {
		t.Fatal("no result must give no usage")
	}

	st, err := storetest.OpenPath(filepath.Join(t.TempDir(), "t.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer st.Close()
	svc := New(st, nil, nil)
	ctx := context.Background()
	run, err := svc.Create(ctx, CreateOpts{WorkspaceID: "ws", JobID: "j", Harness: "claude", Model: "opus"})
	if err != nil {
		t.Fatal(err)
	}
	svc.setRunModel(ctx, run.ID, 1, "claude-opus-5-5")
	got, err := svc.Get(ctx, run.ID)
	if err != nil {
		t.Fatal(err)
	}
	if got.Model != "claude-opus-5-5" {
		t.Fatalf("run model = %q", got.Model)
	}
	var turnModel string
	if err := st.DB().QueryRow(`SELECT tokens_model FROM run_turns WHERE run_id=? AND n=1`, run.ID).Scan(&turnModel); err != nil {
		t.Fatal(err)
	}
	if turnModel != "claude-opus-5-5" {
		t.Fatalf("turn model = %q", turnModel)
	}
}

// TestCLIPermissionPolicy pins the approval setting and the command flags.
func TestCLIPermissionPolicy(t *testing.T) {
	cases := []struct {
		tool, command, approval string
		want                    agentwire.PermissionMode
	}{
		{"grok", "grok", "ask", ""},
		{"grok", "grok --always-approve", "ask", agentwire.PermissionAuto},
		{"grok", "grok", "auto", agentwire.PermissionAuto},
		{"claude", "claude", "ask", agentwire.PermissionInherit},
		{"claude", "claude", "auto", agentwire.PermissionAuto},
		{"codex", "codex", "ask", agentwire.PermissionAuto},
		{"omp", "omp", "ask", ""},
		{"omp", "omp", "auto", agentwire.PermissionAuto},
	}
	for _, tc := range cases {
		if got := cliPermissionPolicy(tc.tool, tc.command, tc.approval).Mode; got != tc.want {
			t.Errorf("%s %q approval=%s: mode %q, want %q", tc.tool, tc.command, tc.approval, got, tc.want)
		}
	}
}

// startingHost fails to list the sessions until fails reaches 0.
type startingHost struct {
	visor.Host
	mu      sync.Mutex
	fails   int
	list    []agentvisor.Session
	stopped chan string
}

func (h *startingHost) Sessions(context.Context, agentvisor.Filter) ([]agentvisor.Session, error) {
	h.mu.Lock()
	defer h.mu.Unlock()
	if h.fails > 0 {
		h.fails--
		return nil, errors.New("dial unix visor.sock: no such file")
	}
	return h.list, nil
}

func (h *startingHost) Stop(_ context.Context, id string) error {
	h.stopped <- id
	return nil
}

// While the visor starts, the cleanup of old run sessions tries again.
func TestStaleSessionsRetry(t *testing.T) {
	st, err := storetest.OpenPath(filepath.Join(t.TempDir(), "t.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer st.Close()
	s := New(st, nil, nil)
	s.recoverRetry = 10 * time.Millisecond
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	run, err := s.Create(ctx, CreateOpts{WorkspaceID: "ws", JobID: "demo", JobName: "demo", Harness: "claude"})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := st.DB().ExecContext(ctx, `UPDATE runs SET status=?, visor_session_id=? WHERE id=?`, string(StatusComplete), "ses_new", run.ID); err != nil {
		t.Fatal(err)
	}
	host := &startingHost{fails: 2, stopped: make(chan string, 1), list: []agentvisor.Session{
		{ID: "ses_old", State: agentvisor.StateSuspended, Labels: map[string]string{LabelRun: run.ID}},
	}}
	s.SetSessionHost(host)
	s.RecoverCLI(ctx)
	var stopped string
	waittest.Until(t, "a stop after the visor answers", func() bool {
		select {
		case stopped = <-host.stopped:
			return true
		default:
			return false
		}
	})
	if stopped != "ses_old" {
		t.Fatalf("stopped %s", stopped)
	}
}

// downHost refuses the connection until down reaches 0. Then it has no
// sessions.
type downHost struct {
	visor.Host
	mu    sync.Mutex
	down  int
	calls int
}

func (h *downHost) Session(context.Context, string) (agentvisor.Session, error) {
	if err := h.answer(); err != nil {
		return agentvisor.Session{}, err
	}
	return agentvisor.Session{}, agentvisor.ErrNotFound
}

func (h *downHost) Sessions(context.Context, agentvisor.Filter) ([]agentvisor.Session, error) {
	return nil, h.answer()
}

func (h *downHost) answer() error {
	h.mu.Lock()
	defer h.mu.Unlock()
	h.calls++
	if h.down == 0 {
		return nil
	}
	h.down--
	return &net.OpError{Op: "dial", Net: "unix", Err: os.ErrNotExist}
}

// A live cli run stays live while the visor does not answer at boot, as
// during a visor upgrade. It parks when the visor answers without its
// session, or when the visor does not answer in time.
func TestRecoverWaitsForVisor(t *testing.T) {
	for _, tc := range []struct {
		name string
		down int
	}{
		{"the visor answers", 4},
		{"the visor stays down", 1000},
	} {
		t.Run(tc.name, func(t *testing.T) {
			st, err := storetest.OpenPath(filepath.Join(t.TempDir(), "t.db"))
			if err != nil {
				t.Fatal(err)
			}
			defer st.Close()
			s := New(st, nil, nil)
			s.recoverRetry = 10 * time.Millisecond
			ctx, cancel := context.WithCancel(context.Background())
			defer cancel()
			run, err := s.Create(ctx, CreateOpts{WorkspaceID: "ws", JobID: "demo", JobName: "demo", Harness: "codex", Runtime: "cli"})
			if err != nil {
				t.Fatal(err)
			}
			if _, err := st.DB().ExecContext(ctx, `UPDATE runs SET status=?, session_id=?, visor_session_id=? WHERE id=?`, string(StatusRunning), "thread", "ses_live", run.ID); err != nil {
				t.Fatal(err)
			}
			host := &downHost{down: tc.down}
			s.SetSessionHost(host)
			s.RecoverCLI(ctx)
			got, _ := s.Get(ctx, run.ID)
			if got.Status != StatusRunning {
				t.Fatalf("at boot: status=%s end=%s", got.Status, got.EndReason)
			}
			if !s.isRecovering(run.ID) {
				t.Fatal("the waiting run has no recovering mark")
			}
			// The reaper does not end a waiting run that has no session yet.
			NewReaper(s).checkOne(ctx, got, time.Now().Add(time.Minute), nil, false)
			waittest.Until(t, "the run parks", func() bool {
				got, _ := s.Get(ctx, run.ID)
				return got.Status == StatusParked && got.EndReason == EndRestart
			})
			waittest.Until(t, "the mark clears", func() bool { return !s.isRecovering(run.ID) })
			host.mu.Lock()
			defer host.mu.Unlock()
			if host.calls < min(tc.down, 2*recoverTries) {
				t.Fatalf("visor calls %d", host.calls)
			}
		})
	}
}
