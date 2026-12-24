package runs_test

import (
	"context"
	"encoding/json"
	"errors"
	"math"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"syscall"
	"testing"
	"time"

	"github.com/trebi-ai/trebi/internal/hometest"
	"github.com/trebi-ai/trebi/internal/job"

	agentvisor "github.com/trebi-ai/agent-visor"
	agentwire "github.com/trebi-ai/agent-wire"
	"github.com/trebi-ai/trebi/internal/agentcli"
	"github.com/trebi-ai/trebi/internal/files"
	"github.com/trebi-ai/trebi/internal/home"
	"github.com/trebi-ai/trebi/internal/memory"
	"github.com/trebi-ai/trebi/internal/runs"
	"github.com/trebi-ai/trebi/internal/skills"
	"github.com/trebi-ai/trebi/internal/stepexec"
	"github.com/trebi-ai/trebi/internal/store"
	"github.com/trebi-ai/trebi/internal/storetest"
	"github.com/trebi-ai/trebi/internal/tools"
	"github.com/trebi-ai/trebi/internal/visor"
	"github.com/trebi-ai/trebi/internal/waittest"
)

// TestMain lets the test binary run as the holder of a visor session and as
// the program of one try of a step.
func TestMain(m *testing.M) {
	if code, ok := stepexec.Main(os.Args); ok {
		os.Exit(code)
	}
	if code, ok := visor.Hold(os.Args); ok {
		os.Exit(code)
	}
	hometest.Main(m)
}

// cliFixture builds a runs service with the fake subprocess driver injected
// and a fake `claude` binary on PATH so resolveCommand/commandUnavailable
// take the vendor path without touching a real vendor CLI.
func cliFixture(t *testing.T, drv agentwire.Driver) (*runs.Service, *store.Store, string) {
	t.Helper()
	dir := t.TempDir()
	home.SetBase(dir)
	t.Setenv("TREBI_HOME", dir)
	t.Cleanup(func() { home.SetBase("") })
	if err := os.WriteFile(filepath.Join(dir, "config.yaml"), []byte("tools:\n  claude: {enabled: true}\n  codex: {enabled: true}\n  grok: {enabled: true}\n  opencode: {enabled: true}\n  cursor: {enabled: true}\n  pi: {enabled: true}\n  gemini: {enabled: true}\n"), 0o644); err != nil {
		t.Fatal(err)
	}

	bin := t.TempDir()
	fake := filepath.Join(bin, "claude")
	if err := os.WriteFile(fake, []byte("#!/bin/sh\nexit 0\n"), 0o755); err != nil {
		t.Fatal(err)
	}
	t.Setenv("PATH", bin+string(os.PathListSeparator)+os.Getenv("PATH"))

	st, err := storetest.OpenPath(filepath.Join(dir, "r.db"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = st.Close() })
	svc := runs.New(st, nil, files.New(files.DefaultMaxBytes))
	svc.SetCLIDriver(drv)
	// Let every event pump finish before the store/home teardown: a pump
	// writing its ledger or a session segment after Close() is a test race,
	// not a product bug.
	t.Cleanup(func() { waitCLIIdle(t, svc) })
	return svc, st, t.TempDir()
}

// waitCLIIdle drains live subprocess sessions before teardown.
func waitCLIIdle(t *testing.T, svc *runs.Service) {
	t.Helper()
	deadline := time.Now().Add(waittest.D(5 * time.Second))
	for time.Now().Before(deadline) {
		if svc.CLIActiveCount() == 0 {
			return
		}
		time.Sleep(20 * time.Millisecond)
	}
	svc.CloseCLIRuns(context.Background())
}

func launchCLIJob(t *testing.T, svc *runs.Service, opts ...func(*runs.LaunchOpts)) *runs.Run {
	t.Helper()
	lopts := runs.LaunchOpts{
		CreateOpts: runs.CreateOpts{
			WorkspaceID: "ws", JobID: "demo", JobName: "demo", Kind: runs.KindJob, Harness: "claude",
			Reason: runs.ReasonManual, WorkingDir: t.TempDir(),
		},
		Prompt: "do the thing",
	}
	for _, fn := range opts {
		fn(&lopts)
	}
	run, _, err := svc.CreateAndLaunch(context.Background(), lopts)
	if err != nil {
		t.Fatal(err)
	}
	return run
}

func waitTerminal(t *testing.T, svc *runs.Service, runID string) *runs.Run {
	t.Helper()
	run, err := svc.WaitFor(context.Background(), runID, 10*time.Second)
	if err != nil {
		t.Fatal(err)
	}
	if !run.Status.IsTerminal() {
		t.Fatalf("run %s still %s", runID, run.Status)
	}
	return run
}

// TestCLIJobCompletesWithoutPane is the phase-0 acceptance bar: a job
// completes through the subprocess runtime with no pane.
func TestCLIJobCompletesWithoutPane(t *testing.T) {
	svc, _, _ := cliFixture(t, agentwire.FakeDriver{})
	run := launchCLIJob(t, svc)

	if run.Runtime != "cli" {
		t.Fatalf("runtime = %q", run.Runtime)
	}
	if run.PaneSession != "" {
		t.Fatalf("pane leaked: %q", run.PaneSession)
	}
	done := waitTerminal(t, svc, run.ID)
	if done.Status != runs.StatusComplete || done.EndReason != runs.EndResult {
		t.Fatalf("run: status=%s end=%s", done.Status, done.EndReason)
	}
	if done.RuntimePID == 0 {
		t.Fatalf("runtime_pid not recorded")
	}
	if done.Attach == nil || done.Attach.Kind != "events" {
		t.Fatalf("attach: %+v", done.Attach)
	}
	if _, err := os.Stat(filepath.Join(home.RunsLogDir(), run.ID+".log")); err != nil {
		t.Fatalf("run log: %v", err)
	}
}

// TestCLIRunningMidTurn pins that a run reads running, not idle, between
// init and result.
func TestCLIRunningMidTurn(t *testing.T) {
	gate := filepath.Join(t.TempDir(), "go")
	svc, _, _ := cliFixture(t, agentwire.FakeDriver{
		Script: `read -r line; echo '{"type":"init","session_id":"s1"}'; echo '{"type":"assistant","text":"working"}'; ` +
			`while [ ! -f ` + gate + ` ]; do sleep 0.02; done; echo '{"type":"result","subtype":"success"}'`,
	})
	run := launchCLIJob(t, svc)
	waitLog(t, run.ID, "working")
	if got := svc.SessionState(run.ID); got != runs.SessionRunning {
		t.Fatalf("session state mid-turn = %q, want running", got)
	}
	if err := os.WriteFile(gate, nil, 0o644); err != nil {
		t.Fatal(err)
	}
	waitTerminal(t, svc, run.ID)
}

// TestCLIMessageMidTurn pins the two live paths of a message: a harness that
// steers adds it to the running turn, and one that cannot holds it and sends
// it as the next turn when the result lands. Each prompt is a user event with
// its origin and delivery.
func TestCLIMessageMidTurn(t *testing.T) {
	cases := []struct {
		name    string
		noSteer bool
		want    string
		reply   string
	}{
		{name: "steer", want: "steered", reply: "steer: Also check totals."},
		{name: "held", noSteer: true, want: "held", reply: "next: Also check totals."},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			gate := filepath.Join(t.TempDir(), "go")
			script := `read -r line; echo '{"type":"init","session_id":"s1"}'; echo '{"type":"assistant","text":"working"}'; `
			if tc.noSteer {
				script += `while [ ! -f ` + gate + ` ]; do sleep 0.02; done; echo '{"type":"result","subtype":"success"}'; ` +
					`read -r next; echo '{"type":"assistant","text":"next: Also check totals."}'; echo '{"type":"result","subtype":"success"}'`
			} else {
				script += `read -r next; echo '{"type":"assistant","text":"steer: Also check totals."}'; echo '{"type":"result","subtype":"success"}'`
			}
			svc, _, _ := cliFixture(t, agentwire.FakeDriver{Script: script, NoSteer: tc.noSteer})
			run := launchCLIJob(t, svc)
			waitLog(t, run.ID, "working")
			res, err := svc.SendMessage(context.Background(), run.ID, "Also check totals.")
			if err != nil {
				t.Fatal(err)
			}
			if res.Delivery != tc.want || res.RunID != run.ID {
				t.Fatalf("result %+v, want delivery %s", res, tc.want)
			}
			if err := os.WriteFile(gate, nil, 0o644); err != nil {
				t.Fatal(err)
			}
			done := waitTerminal(t, svc, run.ID)
			if done.Status != runs.StatusComplete {
				t.Fatalf("run: status=%s end=%s", done.Status, done.EndReason)
			}
			turns, err := svc.CLITurns(context.Background(), run.ID)
			if err != nil {
				t.Fatal(err)
			}
			var origins []string
			var replied bool
			for _, turn := range turns {
				if turn.Role == "user" {
					origins = append(origins, turn.Origin+"/"+turn.Delivery)
				}
				replied = replied || (turn.Role == "assistant" && turn.Text == tc.reply)
			}
			want := []string{runs.OriginLaunch + "/prompted", runs.OriginMessage + "/" + tc.want}
			if !slices.Equal(origins, want) || !replied {
				t.Fatalf("user turns %v (want %v), replied %v: %+v", origins, want, replied, turns)
			}
		})
	}
}

// TestCLIFailingResultClassifies pulls a limit result through the whole path.
func TestCLIFailingResultClassifies(t *testing.T) {
	svc, st, _ := cliFixture(t, agentwire.FakeDriver{
		Script: `read -r line; echo '{"type":"result","subtype":"error_during_execution","is_error":true,"text":"You have hit your session limit","end_reason":"limit"}'`,
	})
	run := launchCLIJob(t, svc)
	done := waitTerminal(t, svc, run.ID)
	if done.Status != runs.StatusFailed || done.EndReason != runs.EndLimit {
		t.Fatalf("run: status=%s end=%s", done.Status, done.EndReason)
	}
	var n int
	if err := st.DB().QueryRow(`SELECT COUNT(*) FROM event_log WHERE topic='harness.limit_exceeded'`).Scan(&n); err != nil {
		t.Fatal(err)
	}
	if n == 0 {
		t.Fatal("limit bus event missing")
	}
}

type limitRecorder struct{ ch chan string }

func (r limitRecorder) RunLimited(_ context.Context, run *runs.Run) { r.ch <- run.ID }

// TestCLILimitCallsHook: a limit that stops a run partway calls the limit hook
// with the ended run.
func TestCLILimitCallsHook(t *testing.T) {
	svc, _, _ := cliFixture(t, agentwire.FakeDriver{
		Script: `read -r line; echo '{"type":"result","subtype":"error_during_execution","is_error":true,"text":"You have hit your session limit","end_reason":"limit"}'`,
	})
	rec := limitRecorder{ch: make(chan string, 1)}
	svc.SetLimitHook(rec)
	run := launchCLIJob(t, svc)
	select {
	case id := <-rec.ch:
		if id != run.ID {
			t.Fatalf("hook run %s, want %s", id, run.ID)
		}
	case <-time.After(waittest.D(10 * time.Second)):
		t.Fatal("limit hook not called")
	}
}

// TestCLIReportedFailure ends a job run as failed when its last message has
// the failure line.
func TestCLIReportedFailure(t *testing.T) {
	svc, _, _ := cliFixture(t, agentwire.FakeDriver{
		Script: `read -r line; echo '{"type":"assistant","text":"checking"}'; ` +
			`echo '{"type":"tool","id":"t1","name":"Bash","status":"done"}'; ` +
			`printf '%s\n' '{"type":"assistant","text":"The API is not reachable.\nTREBI_RUN_FAILED: LunchMoney is not reachable"}'; ` +
			`echo '{"type":"result","subtype":"success"}'`,
	})
	run := launchCLIJob(t, svc)
	done := waitTerminal(t, svc, run.ID)
	if done.Status != runs.StatusFailed || done.EndReason != runs.EndFailed {
		t.Fatalf("run: status=%s end=%s", done.Status, done.EndReason)
	}
	events, err := svc.EventsSince(context.Background(), run.ID, 0, 100)
	if err != nil {
		t.Fatal(err)
	}
	var prompt, reported string
	for _, ev := range events {
		var d map[string]string
		_ = json.Unmarshal(ev.Detail, &d)
		switch {
		case ev.Kind == "user" && prompt == "":
			prompt = d["text"]
		case ev.Kind == "error" && d["class"] == runs.ClassReported:
			reported = d["message"]
		}
	}
	if !strings.Contains(prompt, runs.FailureSentinel(run.ID)+": <reason>") {
		t.Fatalf("prompt has no failure sentence: %q", prompt)
	}
	if reported != "LunchMoney is not reachable" {
		t.Fatalf("reported reason = %q", reported)
	}
}

// TestCLIFailureLineBeforeTool keeps a run complete when the failure line is
// not in its last message.
func TestCLIFailureLineBeforeTool(t *testing.T) {
	svc, _, _ := cliFixture(t, agentwire.FakeDriver{
		Script: `read -r line; echo '{"type":"assistant","text":"TREBI_RUN_FAILED: no login"}'; ` +
			`echo '{"type":"tool","id":"t1","name":"Bash","status":"done"}'; ` +
			`echo '{"type":"result","subtype":"success"}'`,
	})
	run := launchCLIJob(t, svc)
	if done := waitTerminal(t, svc, run.ID); done.Status != runs.StatusComplete {
		t.Fatalf("run: status=%s end=%s", done.Status, done.EndReason)
	}
}

// startErrDriver fails every Start with err, as a vendor handshake does.
type startErrDriver struct {
	agentwire.FakeDriver
	err error
}

func (d startErrDriver) Start(context.Context, agentwire.StartRequest) (agentwire.Session, error) {
	return nil, d.err
}

// TestCLIStartFailureClassifies ends a handshake login failure as auth with
// a hint and the login alert event. Other start errors stay launch.
func TestCLIStartFailureClassifies(t *testing.T) {
	cases := []struct {
		name string
		err  string
		end  runs.EndReason
		auth int
	}{
		{"login", `cursor: jsonrpc error -32000: Authentication required ({"message":"Authentication required. Please run 'agent login' first."})`, runs.EndAuth, 1},
		{"wire", "opencode PUT /session/s1/instructions/entries/agentwire.instructions: HTTP 404", runs.EndLaunch, 0},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			svc, st, _ := cliFixture(t, startErrDriver{err: errors.New(tc.err)})
			fakeBinaries(t, "claude")
			run := launchCLIJob(t, svc)
			done := waitTerminal(t, svc, run.ID)
			if done.Status != runs.StatusFailed || done.EndReason != tc.end {
				t.Fatalf("run: status=%s end=%s, want failed/%s", done.Status, done.EndReason, tc.end)
			}
			var n int
			if err := st.DB().QueryRow(`SELECT COUNT(*) FROM event_log WHERE topic='auth.probe.failed'`).Scan(&n); err != nil {
				t.Fatal(err)
			}
			if n != tc.auth {
				t.Fatalf("auth.probe.failed events = %d, want %d", n, tc.auth)
			}
			evs, err := svc.EventsSince(context.Background(), run.ID, 0, 0)
			if err != nil {
				t.Fatal(err)
			}
			var hint bool
			for _, ev := range evs {
				hint = hint || (ev.Kind == "error" && strings.Contains(string(ev.Detail), `"hint"`))
			}
			if hint != (tc.auth == 1) {
				t.Fatalf("hint on error event = %v: %+v", hint, evs)
			}
		})
	}
}

// TestCLIKillTreeKillsChild pins process-group kill through the service.
func TestCLIKillTreeKillsChild(t *testing.T) {
	svc, _, _ := cliFixture(t, agentwire.FakeDriver{Script: `sleep 60`})
	run := launchCLIJob(t, svc)
	deadline := time.Now().Add(waittest.D(5 * time.Second))
	for run.RuntimePID == 0 && time.Now().Before(deadline) {
		time.Sleep(20 * time.Millisecond)
		got, err := svc.Get(context.Background(), run.ID)
		if err != nil {
			t.Fatal(err)
		}
		run = got
	}
	if run.RuntimePID == 0 {
		t.Fatal("pid not recorded")
	}
	pid := run.RuntimePID
	if err := svc.Kill(context.Background(), run.ID); err != nil {
		t.Fatal(err)
	}
	done := waitTerminal(t, svc, run.ID)
	if done.Status != runs.StatusExited || done.EndReason != runs.EndKill {
		t.Fatalf("run: status=%s end=%s", done.Status, done.EndReason)
	}
	waitProcGone(t, pid)
}

// TestCLILogStreamsBeforeTerminate pins the streaming run log (Part H): the
// assistant text exists while the process is still alive.
func TestCLILogStreamsBeforeTerminate(t *testing.T) {
	svc, _, _ := cliFixture(t, agentwire.FakeDriver{
		Script: `read -r line; echo '{"type":"assistant","text":"working on it"}'; sleep 60`,
	})
	run := launchCLIJob(t, svc)
	path := filepath.Join(home.RunsLogDir(), run.ID+".log")
	deadline := time.Now().Add(waittest.D(5 * time.Second))
	for time.Now().Before(deadline) {
		if data, err := os.ReadFile(path); err == nil && len(data) > 0 {
			_ = svc.Kill(context.Background(), run.ID)
			return
		}
		time.Sleep(20 * time.Millisecond)
	}
	t.Fatal("run log was not streamed before terminate")
}

// TestCLIApprovalRoundtrip maps a wire permission to the approval inbox and
// forwards the decision back to the session.
func TestCLIApprovalRoundtrip(t *testing.T) {
	svc, _, _ := cliFixture(t, agentwire.FakeDriver{
		Script: `read -r line
echo '{"type":"permission","id":"p1","tool":"Bash","question":"Allow Bash?"}'
read -r decision
echo '{"type":"result","subtype":"success"}'`,
	})
	run := launchCLIJob(t, svc)

	deadline := time.Now().Add(waittest.D(5 * time.Second))
	var approvalID string
	for time.Now().Before(deadline) {
		if svc.SessionState(run.ID) == runs.SessionWaiting {
			list, err := svc.ListApprovals(context.Background(), runs.ApprovalListOpts{State: "pending", Limit: 10})
			if err != nil {
				t.Fatal(err)
			}
			for _, a := range list {
				if a.RunID == run.ID {
					approvalID = a.ID
				}
			}
			if approvalID != "" {
				break
			}
		}
		time.Sleep(20 * time.Millisecond)
	}
	if approvalID == "" {
		t.Fatalf("no open approval; state=%s", svc.SessionState(run.ID))
	}
	if _, err := svc.DecideApproval(context.Background(), run.ID, approvalID, "allow"); err != nil {
		t.Fatal(err)
	}
	done := waitTerminal(t, svc, run.ID)
	if done.Status != runs.StatusComplete {
		t.Fatalf("run: status=%s end=%s", done.Status, done.EndReason)
	}
}

// TestCLIMemoryFixCycle proves the memory fix is a second prompt on the same
// session, not a pane paste.
func TestCLIMemoryFixCycle(t *testing.T) {
	root := t.TempDir()
	fixed := filepath.Join(root, "fixed.md")
	if err := os.WriteFile(fixed, append(memory.Skeleton(), []byte("- [2026-01-01 00:00] ran\n")...), 0o644); err != nil {
		t.Fatal(err)
	}
	broken := filepath.Join(root, "broken.md")
	if err := os.WriteFile(broken, []byte("# Memory\n\n## Context\n\nNo Lessons.\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	svc, _, _ := cliFixture(t, agentwire.FakeDriver{
		Script: `read -r line
cp "` + broken + `" "$TREBI_MEMORY_PATH"
echo '{"type":"result","subtype":"success"}'
read -r fix
cp "` + fixed + `" "$TREBI_MEMORY_PATH"
echo '{"type":"result","subtype":"success"}'`,
	})
	run := launchCLIJob(t, svc, func(o *runs.LaunchOpts) {
		o.WorkingDir = root
		o.Memory = &runs.MemoryLaunch{
			Root: root, Rel: filepath.Join("demo", "MEMORY.md"),
			Opt: memory.Options{RequireNote: true},
		}
	})
	done := waitTerminal(t, svc, run.ID)
	if done.Status != runs.StatusComplete {
		t.Fatalf("run: status=%s end=%s", done.Status, done.EndReason)
	}
	kinds := runEventKinds(t, svc, run.ID)
	if kinds["memory.fix_requested"] != 1 {
		t.Fatalf("memory events: %v", kinds)
	}
}

// TestCLIDetachAndAttach pins a daemon restart under a visor that lives on:
// the stop leaves the session alive, and the next daemon follows it again
// with no duplicate run event. A row with no visor session ends
// session_gone, and a row whose visor session ended parks with end reason
// restart.
func TestCLIDetachAndAttach(t *testing.T) {
	drv := agentwire.FakeDriver{Script: `echo '{"type":"init","session_id":"s1"}'
echo '{"type":"assistant","text":"working"}'
while read -r l; do case "$l" in *"go on"*) echo '{"type":"result","subtype":"success"}';; esac; done`}
	svc, st, _ := cliFixture(t, drv)
	ctx := context.Background()
	drivers := map[string]agentwire.Driver{}
	for _, h := range agentwire.Harnesses() {
		drivers[string(h)] = drv
	}
	v, err := agentvisor.New(ctx, agentvisor.Options{Home: home.VisorDir(), Drivers: drivers})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = v.Close(context.Background()) })
	svc.SetSessionHost(v)

	live := waitRunPID(t, svc, launchCLIJob(t, svc).ID)
	waitLog(t, live.ID, "working")
	gone := waitRunPID(t, svc, launchCLIJob(t, svc, func(o *runs.LaunchOpts) { o.JobID, o.JobName = "other", "other" }).ID)
	waitLog(t, gone.ID, "working")
	bare, err := svc.Create(ctx, runs.CreateOpts{WorkspaceID: "ws", JobID: "demo", JobName: "demo", Harness: "opencode", Runtime: "cli"})
	if err != nil {
		t.Fatal(err)
	}

	start := time.Now()
	svc.DetachCLIRuns(ctx)
	if d := time.Since(start); d > 5*time.Second {
		t.Fatalf("detach took %s", d)
	}
	if svc.CLIActiveCount() != 0 {
		t.Fatalf("live pumps after detach: %d", svc.CLIActiveCount())
	}
	if got, _ := svc.Get(ctx, live.ID); got.Status != runs.StatusRunning {
		t.Fatalf("detached run: status=%s end=%s", got.Status, got.EndReason)
	}
	// The visor ends one session while no daemon follows it.
	list, err := v.Sessions(ctx, agentvisor.Filter{Labels: map[string]string{runs.LabelRun: gone.ID}})
	if err != nil || len(list) != 1 {
		t.Fatalf("visor sessions of %s: %v %v", gone.ID, list, err)
	}
	if err := v.Stop(ctx, list[0].ID); err != nil {
		t.Fatal(err)
	}

	// A fresh service has no live registry, exactly like a booted daemon.
	svc2 := runs.New(st, nil, nil)
	svc2.SetSessionHost(v)
	svc2.RecoverCLI(ctx)
	t.Cleanup(func() { waitCLIIdle(t, svc2) })
	if !svc2.CLIActive(live.ID) {
		t.Fatal("the live run has no pump after boot")
	}
	if _, err := svc2.SendMessage(ctx, live.ID, "go on"); err != nil {
		t.Fatal(err)
	}
	if done := waitTerminal(t, svc2, live.ID); done.Status != runs.StatusComplete {
		t.Fatalf("attached run: status=%s end=%s", done.Status, done.EndReason)
	}
	kinds := runEventKinds(t, svc2, live.ID)
	if kinds["assistant"] != 1 || kinds["session.init"] != 1 || kinds["attached"] != 1 {
		t.Fatalf("events after attach: %v", kinds)
	}
	cases := []struct {
		id     string
		status runs.Status
		end    runs.EndReason
		event  string
	}{
		{id: gone.ID, status: runs.StatusParked, end: runs.EndRestart, event: "paused"},
		{id: bare.ID, status: runs.StatusExited, end: runs.EndSessionGone, event: "recovered"},
	}
	for _, tc := range cases {
		got, err := svc2.Get(ctx, tc.id)
		if err != nil {
			t.Fatal(err)
		}
		if got.Status != tc.status || got.EndReason != tc.end {
			t.Fatalf("run %s: status=%s end=%s, want %s/%s", tc.id, got.Status, got.EndReason, tc.status, tc.end)
		}
		if runEventKinds(t, svc2, tc.id)[tc.event] != 1 {
			t.Fatalf("run %s: no %s event", tc.id, tc.event)
		}
	}
}

// staleHost is a visor host with fixed sessions that records the stops.
type staleHost struct {
	visor.Host
	list    []agentvisor.Session
	mu      sync.Mutex
	stopped []string
}

func (h *staleHost) Sessions(context.Context, agentvisor.Filter) ([]agentvisor.Session, error) {
	return h.list, nil
}

func (h *staleHost) Session(_ context.Context, id string) (agentvisor.Session, error) {
	return agentvisor.Session{}, agentvisor.ErrNotFound
}

func (h *staleHost) Stop(_ context.Context, id string) error {
	h.mu.Lock()
	defer h.mu.Unlock()
	h.stopped = append(h.stopped, id)
	return nil
}

// TestRecoverEndsStaleSessions: at boot, a suspended or lost visor session
// ends when its run uses another session or has ended.
func TestRecoverEndsStaleSessions(t *testing.T) {
	svc, st, _ := cliFixture(t, agentwire.FakeDriver{})
	ctx := context.Background()
	row := func(status runs.Status, visorID string) string {
		r, err := svc.Create(ctx, runs.CreateOpts{WorkspaceID: "ws", JobID: "demo", JobName: "demo", Harness: "claude"})
		if err != nil {
			t.Fatal(err)
		}
		if _, err := st.DB().ExecContext(ctx, `UPDATE runs SET status=?, visor_session_id=? WHERE id=?`, string(status), visorID, r.ID); err != nil {
			t.Fatal(err)
		}
		return r.ID
	}
	moved := row(runs.StatusComplete, "ses_new")
	ended := row(runs.StatusComplete, "ses_ended")
	parked := row(runs.StatusParked, "ses_parked")
	running := row(runs.StatusRunning, "ses_now")
	sess := func(id string, st agentvisor.State, run string) agentvisor.Session {
		s := agentvisor.Session{ID: id, State: st}
		if run != "" {
			s.Labels = map[string]string{runs.LabelRun: run}
		}
		return s
	}
	host := &staleHost{list: []agentvisor.Session{
		sess("ses_moved", agentvisor.StateSuspended, moved),
		sess("ses_ended", agentvisor.StateLost, ended),
		sess("ses_parked", agentvisor.StateSuspended, parked),
		sess("ses_old", agentvisor.StateSuspended, running),
		sess("ses_other", agentvisor.StateSuspended, ""),
		sess("ses_norun", agentvisor.StateSuspended, "01NORUN"),
	}}
	svc.SetSessionHost(host)
	svc.RecoverCLI(ctx)
	slices.Sort(host.stopped)
	if want := []string{"ses_ended", "ses_moved", "ses_old"}; !slices.Equal(host.stopped, want) {
		t.Fatalf("stopped %q, want %q", host.stopped, want)
	}
}

// TestCLIConcurrentApprovals pins the keyed approval path (A.10): two wire
// permissions each open their own row, and each decision reaches the session.
func TestCLIConcurrentApprovals(t *testing.T) {
	svc, _, _ := cliFixture(t, agentwire.FakeDriver{
		Script: `read -r line
echo '{"type":"permission","id":"p1","tool":"Bash","question":"first?"}'
echo '{"type":"permission","id":"p2","tool":"Bash","question":"second?"}'
read -r d1
read -r d2
echo '{"type":"result","subtype":"success"}'`,
	})
	run := launchCLIJob(t, svc)
	ctx := context.Background()

	pending := func() map[string]string {
		list, err := svc.ListApprovals(ctx, runs.ApprovalListOpts{State: "pending", Limit: 10})
		if err != nil {
			t.Fatal(err)
		}
		byKey := map[string]string{}
		for _, a := range list {
			if a.RunID == run.ID {
				byKey[a.Key] = a.ID
			}
		}
		return byKey
	}
	deadline := time.Now().Add(waittest.D(5 * time.Second))
	var byKey map[string]string
	for time.Now().Before(deadline) {
		byKey = pending()
		if byKey["p1"] != "" && byKey["p2"] != "" {
			break
		}
		time.Sleep(20 * time.Millisecond)
	}
	if byKey["p1"] == "" || byKey["p2"] == "" {
		t.Fatalf("expected one row per wire permission: %v", byKey)
	}
	// Decide the newer one first: the older must stay pending and the session
	// must still get both answers for the run to complete.
	if _, err := svc.DecideApproval(ctx, run.ID, byKey["p2"], "allow"); err != nil {
		t.Fatal(err)
	}
	left := pending()
	if left["p1"] == "" {
		t.Fatalf("deciding p2 cleared p1: %v", left)
	}
	if left["p2"] != "" {
		t.Fatalf("p2 still pending: %v", left)
	}
	if _, err := svc.DecideApproval(ctx, run.ID, byKey["p1"], "allow"); err != nil {
		t.Fatal(err)
	}
	done := waitTerminal(t, svc, run.ID)
	if done.Status != runs.StatusComplete {
		t.Fatalf("run: status=%s end=%s", done.Status, done.EndReason)
	}
}

// TestCLITurnsPrefersWireEvents pins the Part H transcript order: the turn
// list is rebuilt from run_events, not the vendor file.
func TestCLITurnsPrefersWireEvents(t *testing.T) {
	svc, _, _ := cliFixture(t, agentwire.FakeDriver{
		Script: `read -r line
echo '{"type":"assistant","text":"hello from wire"}'
echo '{"type":"tool","id":"t1","name":"Bash","status":"completed","output":"ok"}'
echo '{"type":"result","subtype":"success"}'`,
	})
	run := launchCLIJob(t, svc)
	waitTerminal(t, svc, run.ID)

	turns, err := svc.CLITurns(context.Background(), run.ID)
	if err != nil {
		t.Fatal(err)
	}
	var sawText, sawTool bool
	for _, turn := range turns {
		if turn.Role == "assistant" && strings.Contains(turn.Text, "hello from wire") {
			sawText = true
		}
		for _, tool := range turn.Tools {
			if tool.Name == "Bash" && tool.Output == "ok" {
				sawTool = true
			}
		}
	}
	if !sawText || !sawTool {
		t.Fatalf("turns: %+v", turns)
	}
}

// TestCLITurnsJoinsDeltas covers the ACP shape: deltas, then one complete
// event per message block. Each block is one assistant turn and one log line.
func TestCLITurnsJoinsDeltas(t *testing.T) {
	svc, _, _ := cliFixture(t, agentwire.FakeDriver{
		Script: `read -r line
echo '{"type":"assistant","text":"Run","delta":true}'
echo '{"type":"assistant","text":" #396","delta":true}'
echo '{"type":"assistant","text":"Run #396"}'
echo '{"type":"tool","id":"t1","name":"Read","status":"completed","output":"ok"}'
echo '{"type":"assistant","text":"Done","delta":true}'
echo '{"type":"assistant","text":".","delta":true}'
echo '{"type":"assistant","text":"Done."}'
echo '{"type":"result","subtype":"success"}'`,
	})
	run := launchCLIJob(t, svc)
	waitTerminal(t, svc, run.ID)

	turns, err := svc.CLITurns(context.Background(), run.ID)
	if err != nil {
		t.Fatal(err)
	}
	var got []string
	for _, turn := range turns {
		if turn.Role == "assistant" {
			got = append(got, turn.Text)
		}
	}
	if !slices.Equal(got, []string{"Run #396", "Done."}) {
		t.Fatalf("assistant turns: %q", got)
	}
	log, err := os.ReadFile(filepath.Join(home.RunsLogDir(), run.ID+".log"))
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(string(log), "Run #396\n") || strings.Contains(string(log), "Run\n") {
		t.Fatalf("run log:\n%s", log)
	}
}

// TestCLITurnsKeepsThoughts pins that a full thought is one thought turn in
// its place, and that thought deltas are not stored.
func TestCLITurnsKeepsThoughts(t *testing.T) {
	svc, st, _ := cliFixture(t, agentwire.FakeDriver{
		Script: `read -r line
echo '{"type":"thought","text":"Check","delta":true}'
echo '{"type":"thought","text":"Check the feed."}'
echo '{"type":"tool","id":"t1","name":"Read","status":"completed","output":"ok"}'
echo '{"type":"thought","text":"Write the report."}'
echo '{"type":"assistant","text":"Done."}'
echo '{"type":"result","subtype":"success"}'`,
	})
	run := launchCLIJob(t, svc)
	waitTerminal(t, svc, run.ID)

	turns, err := svc.CLITurns(context.Background(), run.ID)
	if err != nil {
		t.Fatal(err)
	}
	var got []string
	for _, turn := range turns {
		if turn.Role != "user" {
			got = append(got, turn.Role+":"+turn.Text)
		}
	}
	want := []string{"thought:Check the feed.", "tools:", "thought:Write the report.", "assistant:Done."}
	if !slices.Equal(got, want) {
		t.Fatalf("turns: %q", got)
	}
	var n int
	if err := st.DB().QueryRow(`SELECT count(*) FROM run_events WHERE run_id = ? AND kind = 'thought'`, run.ID).Scan(&n); err != nil {
		t.Fatal(err)
	}
	if n != 2 {
		t.Fatalf("thought events = %d, want 2", n)
	}
}

// TestCLITurnsKeepsLongText pins that a long reply reaches the transcript
// whole. A 2000-byte cap cut run reports in the middle.
func TestCLITurnsKeepsLongText(t *testing.T) {
	svc, _, _ := cliFixture(t, agentwire.FakeDriver{
		Script: `read -r line
text=$(awk 'BEGIN { for (i = 0; i < 1000; i++) printf "line %04d. ", i; printf "END" }')
echo "{\"type\":\"assistant\",\"text\":\"$text\"}"
echo '{"type":"result","subtype":"success"}'`,
	})
	run := launchCLIJob(t, svc)
	waitTerminal(t, svc, run.ID)

	turns, err := svc.CLITurns(context.Background(), run.ID)
	if err != nil {
		t.Fatal(err)
	}
	for _, turn := range turns {
		if turn.Role == "assistant" && strings.HasSuffix(turn.Text, "END") && len(turn.Text) > 10000 {
			return
		}
	}
	t.Fatalf("long reply cut: %+v", turns)
}

// TestCLITurnsMatchesToolResultByID covers the claude wire shape: the
// tool_result frame carries only the id. The opened call keeps its name and
// input, the completion stamps the turn, and a call that never closes keeps
// its start time instead of a zero timestamp.
func TestCLITurnsMatchesToolResultByID(t *testing.T) {
	svc, _, _ := cliFixture(t, agentwire.FakeDriver{
		Script: `read -r line
echo '{"type":"tool","id":"t1","name":"Bash","status":"started","input":"{}"}'
echo '{"type":"tool","id":"t1","name":"","status":"completed","output":"ok"}'
echo '{"type":"tool","id":"t2","name":"Read","status":"started","input":"{}"}'
echo '{"type":"result","subtype":"success"}'`,
	})
	run := launchCLIJob(t, svc)
	waitTerminal(t, svc, run.ID)

	turns, err := svc.CLITurns(context.Background(), run.ID)
	if err != nil {
		t.Fatal(err)
	}
	var bashAt, readAt *time.Time
	bashOut := ""
	for i := range turns {
		for _, tool := range turns[i].Tools {
			at := turns[i].At
			switch tool.Name {
			case "Bash":
				bashOut, bashAt = tool.Output, &at
			case "Read":
				readAt = &at
			}
		}
	}
	if bashAt == nil || bashOut != "ok" {
		t.Fatalf("Bash turn: out=%q at=%v turns=%+v", bashOut, bashAt, turns)
	}
	if bashAt.IsZero() {
		t.Fatalf("Bash turn must keep the completion time: %+v", turns)
	}
	if readAt == nil {
		t.Fatalf("Read turn missing: %+v", turns)
	}
	if readAt.IsZero() {
		t.Fatalf("started-only turn must keep its start time: %+v", turns)
	}
}

// TestCLITurnsToolLabels covers the step fields: label and kind from the
// started frame, and a duration for a call that completed.
func TestCLITurnsToolLabels(t *testing.T) {
	svc, _, _ := cliFixture(t, agentwire.FakeDriver{
		Script: `read -r line
echo '{"type":"tool","id":"t1","name":"Bash","status":"started","input":"{\"description\":\"Run it\"}"}'
sleep 0.2
echo '{"type":"tool","id":"t1","name":"","status":"completed","output":"ok"}'
echo '{"type":"tool","id":"t2","name":"Read","status":"started","input":"{\"file_path\":\"/w/a.go\"}"}'
echo '{"type":"result","subtype":"success"}'`,
	})
	run := launchCLIJob(t, svc)
	waitTerminal(t, svc, run.ID)

	turns, err := svc.CLITurns(context.Background(), run.ID)
	if err != nil {
		t.Fatal(err)
	}
	got := map[string]agentcli.ToolCall{}
	for _, turn := range turns {
		for _, tc := range turn.Tools {
			got[tc.Name] = tc
		}
	}
	if b := got["Bash"]; b.Label != "Run it" || b.Kind != "exec" || b.DurationMS < 100 {
		t.Fatalf("Bash: %+v", b)
	}
	if r := got["Read"]; r.Label != "Read a.go" || r.Kind != "read" || r.DurationMS != 0 {
		t.Fatalf("Read: %+v", r)
	}
}

func TestApprovalsForRunAndChapters(t *testing.T) {
	svc, st, _ := cliFixture(t, agentwire.FakeDriver{Script: `read -r line
echo '{"type":"tool","id":"t1","name":"Read","status":"started","input":"{\"file_path\":\"/w/a.go\"}"}'
echo '{"type":"tool","id":"t1","name":"","status":"completed","output":"ok"}'
echo '{"type":"assistant","text":"Read the file. It is fine."}'
echo '{"type":"result","subtype":"success"}'`})
	run := launchCLIJob(t, svc)
	waitTerminal(t, svc, run.ID)
	ctx := context.Background()
	if _, err := st.DB().Exec(`INSERT INTO approvals (id, run_id, question, status, revision, created_at) VALUES ('ap1', ?, 'may I?', 'pending', 1, '2026-01-01T00:00:00Z')`, run.ID); err != nil {
		t.Fatal(err)
	}
	aps, err := svc.ApprovalsForRun(ctx, run.ID)
	if err != nil || len(aps) != 1 || aps[0].ID != "ap1" || aps[0].Prompt != "may I?" {
		t.Fatalf("approvals: %+v %v", aps, err)
	}
	other, err := svc.ApprovalsForRun(ctx, "nope")
	if err != nil || len(other) != 0 {
		t.Fatalf("other: %+v %v", other, err)
	}

	turns, err := svc.CLITurns(ctx, run.ID)
	if err != nil {
		t.Fatal(err)
	}
	ch, err := svc.Chapters(ctx, run.ID, turns, nil)
	if err != nil {
		t.Fatal(err)
	}
	if ch.RunID != run.ID || ch.StepCount != 1 || ch.Live {
		t.Fatalf("chapters: %+v", ch)
	}
	var work *runs.Chapter
	for i := range ch.Chapters {
		if ch.Chapters[i].Kind == runs.ChapterWork {
			work = &ch.Chapters[i]
		}
	}
	if work == nil || work.Title != "Read a.go" || work.Note != "Read the file. It is fine." {
		t.Fatalf("work chapter: %+v", work)
	}
	if _, err := svc.Chapters(ctx, "nope", nil, nil); err == nil {
		t.Fatal("unknown run must fail")
	}
}

// TestCLIEventsSince covers the attach cursor: events replay from id 0 and
// resume after the last seen id.
func TestCLIEventsSince(t *testing.T) {
	svc, _, _ := cliFixture(t, agentwire.FakeDriver{
		Script: `read -r line; echo '{"type":"assistant","text":"hi"}'; echo '{"type":"result","subtype":"success"}'`,
	})
	run := launchCLIJob(t, svc)
	waitTerminal(t, svc, run.ID)

	events, err := svc.EventsSince(context.Background(), run.ID, 0, 100)
	if err != nil {
		t.Fatal(err)
	}
	if len(events) < 2 {
		t.Fatalf("events: %+v", events)
	}
	var lastID int64
	kinds := map[string]bool{}
	for _, ev := range events {
		if ev.ID <= lastID {
			t.Fatalf("event ids not ascending: %d after %d", ev.ID, lastID)
		}
		lastID = ev.ID
		kinds[ev.Kind] = true
	}
	if !kinds["launch"] || !kinds["assistant"] {
		t.Fatalf("event kinds: %v", kinds)
	}
	rest, err := svc.EventsSince(context.Background(), run.ID, lastID, 100)
	if err != nil {
		t.Fatal(err)
	}
	if len(rest) != 0 {
		t.Fatalf("tail should be empty: %+v", rest)
	}
}

func waitProcGone(t *testing.T, pid int) {
	t.Helper()
	deadline := time.Now().Add(waittest.D(5 * time.Second))
	for time.Now().Before(deadline) {
		if !processAlive(pid) {
			return
		}
		time.Sleep(30 * time.Millisecond)
	}
	t.Fatalf("process %d survived", pid)
}

func processAlive(pid int) bool {
	p, err := os.FindProcess(pid)
	if err != nil {
		return false
	}
	return p.Signal(syscall.Signal(0)) == nil
}

// captureDriver runs the fake driver and keeps every StartRequest.
type captureDriver struct {
	agentwire.FakeDriver
	mu   sync.Mutex
	reqs []agentwire.StartRequest
}

func (d *captureDriver) Start(ctx context.Context, req agentwire.StartRequest) (agentwire.Session, error) {
	d.record(req)
	return d.FakeDriver.Start(ctx, req)
}

func (d *captureDriver) Resume(ctx context.Context, req agentwire.StartRequest) (agentwire.Session, error) {
	d.record(req)
	return d.FakeDriver.Resume(ctx, req)
}

func (d *captureDriver) record(req agentwire.StartRequest) {
	d.mu.Lock()
	defer d.mu.Unlock()
	d.reqs = append(d.reqs, req)
}

func (d *captureDriver) last(t *testing.T) agentwire.StartRequest {
	t.Helper()
	d.mu.Lock()
	defer d.mu.Unlock()
	if len(d.reqs) == 0 {
		t.Fatal("no start request")
	}
	return d.reqs[len(d.reqs)-1]
}

// mcpResolver gives every name one stdio MCP server.
type mcpResolver struct{}

func (mcpResolver) ResolveActions(_ context.Context, _ string, names []string, _ map[string]job.SendMode) ([]runs.ConnectorAction, error) {
	out := make([]runs.ConnectorAction, 0, len(names))
	for _, n := range names {
		out = append(out, runs.ConnectorAction{ID: n, Slug: n, MCP: &agentwire.MCPServer{
			Name: n, Command: "npx", Env: map[string]string{"TOKEN": "secret-" + n},
		}})
	}
	return out, nil
}

// TestCLIMCPActionNotInjectedTwice proves the CLI runtime passes MCP actions
// only through StartRequest.MCPServers (P1-19): gemini is not refused, and
// no harness gets the pane flags too.
func TestCLIMCPActionNotInjectedTwice(t *testing.T) {
	drv := &captureDriver{}
	svc, _, _ := cliFixture(t, drv)
	svc.WithActions(mcpResolver{})
	fakeBinaries(t, "gemini", "claude")
	for _, h := range []string{"gemini", "claude"} {
		run := launchCLIJob(t, svc, func(o *runs.LaunchOpts) {
			o.Harness = h
			o.JobConnectors = []string{"gh"}
		})
		if run.Runtime != "cli" {
			t.Fatalf("%s runtime = %q", h, run.Runtime)
		}
		req := drv.last(t)
		if len(req.MCPServers) != 1 || req.MCPServers[0].Name != "gh" {
			t.Fatalf("%s servers = %+v", h, req.MCPServers)
		}
		if strings.Contains(strings.Join(req.ExtraArgs, " "), "--mcp-config") {
			t.Fatalf("%s extra args = %v", h, req.ExtraArgs)
		}
		waitTerminal(t, svc, run.ID)
	}
}

// proxyResolver gives one online server behind the Trebi proxy.
type proxyResolver struct{}

// loginResolver gives a connection that needs a login.
type loginResolver struct{}

func (proxyResolver) ResolveActions(_ context.Context, _ string, names []string, _ map[string]job.SendMode) ([]runs.ConnectorAction, error) {
	return []runs.ConnectorAction{{ID: names[0], Slug: names[0], RunToken: true, Note: "The token of Granola expires at noon.",
		MCP: &agentwire.MCPServer{Name: names[0], URL: "http://127.0.0.1:7433/v1/connectors/" + names[0] + "/mcp"}}}, nil
}

func (loginResolver) ResolveActions(context.Context, string, []string, map[string]job.SendMode) ([]runs.ConnectorAction, error) {
	return nil, &runs.ConnectorLoginError{Connector: "con_1", Title: "Granola"}
}

func (mcpResolver) GrantActions(context.Context, string, string) (*runs.ConnectorAction, error) {
	return nil, nil //nolint:nilnil // no grant
}

func (proxyResolver) GrantActions(context.Context, string, string) (*runs.ConnectorAction, error) {
	return nil, nil //nolint:nilnil // no grant
}

func (loginResolver) GrantActions(context.Context, string, string) (*runs.ConnectorAction, error) {
	return nil, nil //nolint:nilnil // no grant
}

// grantResolver resolves con_mail (slug mail) with read-only operations.
// Other names have none; con_bad fails.
type grantResolver struct{ calls *[]string }

func (grantResolver) ResolveActions(_ context.Context, _ string, names []string, _ map[string]job.SendMode) ([]runs.ConnectorAction, error) {
	out := make([]runs.ConnectorAction, 0, len(names))
	for _, n := range names {
		id, slug := n, n
		if n == "mail" || n == "con_mail" {
			id, slug = "con_mail", "mail"
		}
		out = append(out, runs.ConnectorAction{ID: id, Slug: slug, Title: "Mail", Hint: "Mail: full."})
	}
	return out, nil
}

func (g grantResolver) GrantActions(_ context.Context, _, connector string) (*runs.ConnectorAction, error) {
	*g.calls = append(*g.calls, connector)
	switch connector {
	case "con_mail", "mail":
		return &runs.ConnectorAction{ID: "con_mail", Slug: "mail", Title: "Mail", Hint: "Mail started this run."}, nil
	case "con_bad":
		return nil, errors.New("not found")
	}
	return nil, nil //nolint:nilnil // no read-only operation
}

// TestEventReadGrant proves the trigger connection of a run gives a
// read-only action when the kit does not name it, and that the grant
// never reaches connectors_json.
func TestEventReadGrant(t *testing.T) {
	cases := []struct {
		name      string
		kit       []string
		trigger   string
		wantGrant bool
		wantCalls int
		wantKit   []string
	}{
		{name: "kit names it", kit: []string{"mail"}, trigger: "con_mail", wantKit: []string{"con_mail"}},
		{name: "grant", trigger: "con_mail", wantGrant: true, wantCalls: 1, wantKit: []string{}},
		{name: "grant by slug next to kit", kit: []string{"other"}, trigger: "mail", wantGrant: true, wantCalls: 1, wantKit: []string{"other"}},
		{name: "no read-only operation", trigger: "con_plain", wantCalls: 1},
		{name: "resolver error", trigger: "con_bad", wantCalls: 1},
		{name: "email", trigger: "email"},
		{name: "webhook", trigger: "webhook"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			var calls []string
			svc, _, _ := cliFixture(t, agentwire.FakeDriver{})
			svc.WithActions(grantResolver{calls: &calls})
			fakeBinaries(t, "claude")
			ctx := context.Background()
			run := launchCLIJob(t, svc, func(o *runs.LaunchOpts) {
				o.JobConnectors = tc.kit
				o.Trigger = &runs.TriggerCapture{EventID: "ev1", Connector: tc.trigger}
			})
			waitTerminal(t, svc, run.ID)
			if len(calls) != tc.wantCalls {
				t.Fatalf("grant calls = %v", calls)
			}
			got, err := svc.Get(ctx, run.ID)
			if err != nil {
				t.Fatal(err)
			}
			granted := slices.ContainsFunc(got.Access, func(e runs.AccessEntry) bool { return e.ReadOnly && e.ID == "con_mail" })
			if granted != tc.wantGrant {
				t.Fatalf("access = %+v", got.Access)
			}
			if granted != strings.Contains(got.PromptPreview, "Mail started this run.") {
				t.Fatalf("prompt = %q", got.PromptPreview)
			}
			if kit := svc.RunConnectors(ctx, run.ID); len(tc.wantKit) > 0 && !slices.Equal(kit, tc.wantKit) || slices.Contains(kit, "con_mail") && tc.wantGrant {
				t.Fatalf("connectors_json = %v", kit)
			}
			a := svc.RunAccess(ctx, run.ID)
			if tc.wantGrant && (!a.Allows("con_mail", "mail", true) || a.Allows("con_mail", "mail", false)) {
				t.Fatalf("access = %+v", a)
			}
		})
	}
}

// TestEventReadGrantOnResume proves a resume takes the grant from the row.
func TestEventReadGrantOnResume(t *testing.T) {
	var calls []string
	drv := &captureDriver{}
	svc, _, _ := cliFixture(t, drv)
	svc.WithActions(grantResolver{calls: &calls})
	fakeBinaries(t, "claude")
	ctx := context.Background()
	prev, err := svc.Create(ctx, runs.CreateOpts{
		WorkspaceID: "ws", JobID: "demo", JobName: "demo", Harness: "claude", Runtime: "cli",
		SessionID: "sess-1", Trigger: &runs.TriggerCapture{EventID: "ev1", Connector: "con_mail"},
	})
	if err != nil {
		t.Fatal(err)
	}
	if err := svc.Terminate(ctx, prev.ID, runs.StatusFailed, runs.EndLaunch, nil); err != nil {
		t.Fatal(err)
	}
	run, err := svc.Resume(ctx, prev.ID, runs.LaunchOpts{}, runs.ResumeOpts{})
	if err != nil {
		t.Fatal(err)
	}
	waitTerminal(t, svc, run.ID)
	if !slices.Equal(calls, []string{"con_mail"}) {
		t.Fatalf("grant calls = %v", calls)
	}
	got, err := svc.Get(ctx, run.ID)
	if err != nil {
		t.Fatal(err)
	}
	if len(got.Access) != 1 || !got.Access[0].ReadOnly {
		t.Fatalf("access = %+v", got.Access)
	}
}

func TestAccessAllows(t *testing.T) {
	t.Parallel()
	a := runs.Access{Connectors: []string{"con_kit", "slug-kit"}, Trigger: "con_ev"}
	cases := []struct {
		id, slug string
		readOnly bool
		want     bool
	}{
		{"con_kit", "x", false, true},
		{"con_x", "slug-kit", false, true},
		{"con_ev", "ev", true, true},
		{"con_ev", "ev", false, false},
		{"con_other", "other", true, false},
	}
	for _, tc := range cases {
		if got := a.Allows(tc.id, tc.slug, tc.readOnly); got != tc.want {
			t.Errorf("Allows(%s, %s, %v) = %v", tc.id, tc.slug, tc.readOnly, got)
		}
	}
	if (runs.Access{Connectors: []string{"con_ev"}, Trigger: "con_ev"}).Granted("con_ev", "ev") {
		t.Error("the kit must win over the grant")
	}
}

// TestCLIProxyActionGetsRunToken proves a proxy server gets the run token
// of its own run, and the note goes to the run log.
func TestCLIProxyActionGetsRunToken(t *testing.T) {
	drv := &captureDriver{}
	svc, _, _ := cliFixture(t, drv)
	svc.WithActions(proxyResolver{})
	fakeBinaries(t, "claude")
	run := launchCLIJob(t, svc, func(o *runs.LaunchOpts) {
		o.Harness = "claude"
		o.JobConnectors = []string{"granola"}
	})
	req := drv.last(t)
	tok := req.MCPServers[0].Headers[tools.HeaderRunToken]
	if tok == "" {
		t.Fatalf("headers = %v", req.MCPServers[0].Headers)
	}
	if a, err := svc.ActorForToken(context.Background(), tok); err == nil && a.RunID != run.ID {
		t.Fatalf("token of run %s, want %s", a.RunID, run.ID)
	}
	b, _ := os.ReadFile(filepath.Join(home.RunsLogDir(), run.ID+".log"))
	if !strings.Contains(string(b), "The token of Granola expires at noon.") {
		t.Fatalf("run log = %s", b)
	}
	waitTerminal(t, svc, run.ID)
}

// TestRunMCPFromSet proves the MCP servers of the agent tool set reach the
// CLI StartRequest: stdio commands as given, the proxy URL with the run
// token, and no upstream env token value.
func TestRunMCPFromSet(t *testing.T) {
	drv := &captureDriver{}
	svc, st, _ := cliFixture(t, drv)
	fakeBinaries(t, "claude")
	atbBin := filepath.Join(home.ToolbedDir(), "bin")
	upstreamSecret := "upstream-secret-value"
	view := runs.ToolView{
		SelfDir: home.SelfBinDir(), Floor: os.Getenv("PATH"), BinDir: atbBin,
		MCP: []runs.ToolMCP{
			{Tool: "browser", Server: agentwire.MCPServer{Name: "browser", Command: filepath.Join(atbBin, "browser-mcp"), Args: []string{"--stdio"}}},
			{Tool: "github", Server: agentwire.MCPServer{Name: "github", Command: filepath.Join(atbBin, "toolbed"), Args: []string{"mcp", "exec", "github"}, Env: map[string]string{"GITHUB_TOKEN": upstreamSecret}}},
			{Tool: "linear", Server: agentwire.MCPServer{Name: "linear", URL: "http://127.0.0.1:7433/v1/tools/linear/mcp"}, RunToken: true},
		},
	}
	svc.WithTools(viewResolver{view: view})
	run := launchCLIJob(t, svc, func(o *runs.LaunchOpts) { o.Harness = "claude" })
	req := drv.last(t)
	if len(req.MCPServers) != 3 {
		t.Fatalf("MCPServers = %+v", req.MCPServers)
	}
	if got := req.MCPServers[0]; got.Name != "browser" || got.Command != filepath.Join(atbBin, "browser-mcp") || !slices.Equal(got.Args, []string{"--stdio"}) {
		t.Fatalf("browser server = %+v", got)
	}
	if got := req.MCPServers[1]; got.Name != "github" || got.Command != filepath.Join(atbBin, "toolbed") ||
		!slices.Equal(got.Args, []string{"mcp", "exec", "github"}) || len(got.Env) != 0 {
		t.Fatalf("github server = %+v", got)
	}
	if got := req.MCPServers[2]; got.Name != "linear" || got.URL != "http://127.0.0.1:7433/v1/tools/linear/mcp" {
		t.Fatalf("linear server = %+v", got)
	}
	tok := req.MCPServers[2].Headers[tools.HeaderRunToken]
	if tok == "" {
		t.Fatalf("linear headers = %v", req.MCPServers[2].Headers)
	}
	var tokenRun string
	if err := st.DB().QueryRowContext(context.Background(), `SELECT id FROM runs WHERE actor_token_hash = ?`, runs.HashActorToken(tok)).Scan(&tokenRun); err != nil || tokenRun != run.ID {
		t.Fatalf("run token hash = %q %v, want run %s", tokenRun, err, run.ID)
	}
	if raw, _ := json.Marshal(req); strings.Contains(string(raw), upstreamSecret) {
		t.Fatalf("the upstream token value reached StartRequest: %s", raw)
	}
	waitTerminal(t, svc, run.ID)
}

// TestConnectorLoginFailsBeforeLaunch proves a run that needs a connection
// with no login is a failed row with reason connector_login, and nothing
// starts.
func TestConnectorLoginFailsBeforeLaunch(t *testing.T) {
	drv := &captureDriver{}
	svc, _, _ := cliFixture(t, drv)
	svc.WithActions(loginResolver{})
	fakeBinaries(t, "claude")
	run := launchCLIJob(t, svc, func(o *runs.LaunchOpts) {
		o.Harness = "claude"
		o.JobConnectors = []string{"granola"}
	})
	if run.Status != runs.StatusFailed || run.EndReason != runs.EndConnectorLogin {
		t.Fatalf("run = %s %s", run.Status, run.EndReason)
	}
	drv.mu.Lock()
	n := len(drv.reqs)
	drv.mu.Unlock()
	if n != 0 {
		t.Fatal("the harness started")
	}
	b, _ := os.ReadFile(filepath.Join(home.RunsLogDir(), run.ID+".log"))
	if !strings.Contains(string(b), "Log in again to Granola") {
		t.Fatalf("run log = %s", b)
	}
}

// TestResumeKeepsConnectors proves a resume resolves the connector names of
// the run it resumes (P1-20).
func TestResumeKeepsConnectors(t *testing.T) {
	drv := &captureDriver{}
	svc, _, _ := cliFixture(t, drv)
	svc.WithActions(mcpResolver{})
	fakeBinaries(t, "claude")
	ctx := context.Background()
	prev, err := svc.Create(ctx, runs.CreateOpts{
		WorkspaceID: "ws", JobID: "demo", JobName: "demo", Harness: "claude", Runtime: "cli",
		SessionID: "sess-1", Connectors: []string{"gh"},
	})
	if err != nil {
		t.Fatal(err)
	}
	if err := svc.Terminate(ctx, prev.ID, runs.StatusFailed, runs.EndLaunch, nil); err != nil {
		t.Fatal(err)
	}
	run, err := svc.Resume(ctx, prev.ID, runs.LaunchOpts{}, runs.ResumeOpts{})
	if err != nil {
		t.Fatal(err)
	}
	req := drv.last(t)
	if len(req.MCPServers) != 1 || req.MCPServers[0].Name != "gh" {
		t.Fatalf("resume servers = %+v", req.MCPServers)
	}
	waitTerminal(t, svc, run.ID)
}

// fakeBinaries puts no-op vendor binaries on PATH.
func fakeBinaries(t *testing.T, names ...string) {
	t.Helper()
	bin := t.TempDir()
	for _, n := range names {
		if err := os.WriteFile(filepath.Join(bin, n), []byte("#!/bin/sh\nexit 0\n"), 0o755); err != nil {
			t.Fatal(err)
		}
	}
	t.Setenv("PATH", bin+string(os.PathListSeparator)+os.Getenv("PATH"))
	t.Setenv("ANTHROPIC_API_KEY", "test")
	t.Setenv("GEMINI_API_KEY", "test")
	t.Setenv("XAI_API_KEY", "test")
	t.Setenv("OPENAI_API_KEY", "test")
}

// parkedCLIRun makes a parked CLI run with session sess-1 in its own
// working dir.
func parkedCLIRun(t *testing.T, svc *runs.Service) (*runs.Run, string) {
	t.Helper()
	fakeBinaries(t, "claude")
	ctx := context.Background()
	dir := t.TempDir()
	prev, err := svc.Create(ctx, runs.CreateOpts{
		WorkspaceID: "ws", JobID: "demo", JobName: "demo", Kind: runs.KindJob, Harness: "claude", Runtime: "cli",
		SessionID: "sess-1", WorkingDir: dir, ConversationKey: "ck",
	})
	if err != nil {
		t.Fatal(err)
	}
	if err := svc.Terminate(ctx, prev.ID, runs.StatusExited, runs.EndKill, nil); err != nil {
		t.Fatal(err)
	}
	return prev, dir
}

// TestResumeKeepsWorkingDir pins the fix: a resume starts in the working dir
// of the parent, not the daemon cwd.
func TestResumeKeepsWorkingDir(t *testing.T) {
	drv := &captureDriver{}
	svc, _, _ := cliFixture(t, drv)
	prev, dir := parkedCLIRun(t, svc)
	run, err := svc.Resume(context.Background(), prev.ID, runs.LaunchOpts{}, runs.ResumeOpts{})
	if err != nil {
		t.Fatal(err)
	}
	req := drv.last(t)
	if req.WorkingDir != dir || req.SessionID != "sess-1" {
		t.Fatalf("working dir %q session %q, want %q sess-1", req.WorkingDir, req.SessionID, dir)
	}
	got := waitTerminal(t, svc, run.ID)
	if got.WorkingDir != dir || got.ConversationKey != "ck" {
		t.Fatalf("row working dir %q conversation %q", got.WorkingDir, got.ConversationKey)
	}
}

// TestResumeRebuildsFromJob pins the base: model, effort, and env come from
// the job options; the session comes from the parent.
func TestResumeRebuildsFromJob(t *testing.T) {
	drv := &captureDriver{}
	svc, _, _ := cliFixture(t, drv)
	svc.WithActions(mcpResolver{})
	prev, _ := parkedCLIRun(t, svc)
	base := runs.LaunchOpts{
		CreateOpts: runs.CreateOpts{Model: "opus"}, Effort: "high", Env: map[string]string{"JOB_ENV": "1"},
		JobConnectors: []string{"gh"},
	}
	base.WorkingDir = "/elsewhere"
	run, err := svc.Resume(context.Background(), prev.ID, base, runs.ResumeOpts{})
	if err != nil {
		t.Fatal(err)
	}
	req := drv.last(t)
	if req.Model != "opus" || req.Effort != "high" || req.Env["JOB_ENV"] != "1" {
		t.Fatalf("model %q effort %q env %v", req.Model, req.Effort, req.Env["JOB_ENV"])
	}
	if len(req.MCPServers) != 1 || req.MCPServers[0].Name != "gh" {
		t.Fatalf("servers %+v", req.MCPServers)
	}
	if req.SessionID != "sess-1" || req.WorkingDir == "/elsewhere" {
		t.Fatalf("session %q working dir %q", req.SessionID, req.WorkingDir)
	}
	waitTerminal(t, svc, run.ID)
}

// TestCLIResumePromptExact pins the handoff: the first prompt of a request
// resume reaches the session byte for byte.
func TestCLIResumePromptExact(t *testing.T) {
	out := filepath.Join(t.TempDir(), "prompt.json")
	drv := &captureDriver{FakeDriver: agentwire.FakeDriver{
		Script: `read -r line; printf '%s' "$line" > ` + out + `; echo '{"type":"result","subtype":"success"}'`,
	}}
	svc, _, _ := cliFixture(t, drv)
	prev, _ := parkedCLIRun(t, svc)
	prompt := "[trebi] The person answered 1 request.\n\n```json\n{\n  \"text\": \"line 1\\nline `2` \\\"q\\\" <html> \"\n}\n```\n\nContinue the task with this answer."
	run, err := svc.Resume(context.Background(), prev.ID, runs.LaunchOpts{}, runs.ResumeOpts{Reason: runs.ReasonRequest, Prompt: prompt})
	if err != nil {
		t.Fatal(err)
	}
	waitTerminal(t, svc, run.ID)
	raw, err := os.ReadFile(out)
	if err != nil {
		t.Fatal(err)
	}
	var frame struct {
		Text string `json:"text"`
	}
	if err := json.Unmarshal(raw, &frame); err != nil {
		t.Fatal(err)
	}
	if frame.Text != prompt {
		t.Fatalf("prompt\n got %q\nwant %q", frame.Text, prompt)
	}
	turns, err := svc.Turns(context.Background(), run.ID)
	if err != nil || len(turns) != 2 || turns[1].Reason != runs.ReasonRequest {
		t.Fatalf("turns %+v err %v", turns, err)
	}
}

// profileDriver plays one fake wire profile from testdata/fakewire: start.sh
// for a new session, resume.sh for a reopen. No resume.sh means the harness
// cannot resume.
type profileDriver struct {
	agentwire.FakeDriver
	dir  string
	mu   sync.Mutex
	reqs []agentwire.StartRequest
}

func (d *profileDriver) Start(ctx context.Context, req agentwire.StartRequest) (agentwire.Session, error) {
	return d.run(ctx, req, "start.sh")
}

func (d *profileDriver) Resume(ctx context.Context, req agentwire.StartRequest) (agentwire.Session, error) {
	return d.run(ctx, req, "resume.sh")
}

func (d *profileDriver) run(ctx context.Context, req agentwire.StartRequest, name string) (agentwire.Session, error) {
	d.mu.Lock()
	d.reqs = append(d.reqs, req)
	d.mu.Unlock()
	script, err := os.ReadFile(filepath.Join(d.dir, name))
	if os.IsNotExist(err) {
		return nil, agentwire.ErrResumeUnsupported
	}
	if err != nil {
		return nil, err
	}
	return agentwire.FakeDriver{Script: string(script)}.Start(ctx, req)
}

// TestHarnessResumeProfiles runs turn 1 and a reopen for each fake wire
// profile, and checks the run, its turns, and the run log.
func TestHarnessResumeProfiles(t *testing.T) {
	cases := []struct {
		profile    string
		resumeFrom string   // session id the reopen asks the harness for
		sessions   []string // session id of each turn
		runSession string
	}{
		{"claude-same-id", "sess-a", []string{"sess-a", "sess-a"}, "sess-a"},
		{"codex-adopt-id", "thr-1", []string{"thr-1", "thr-1"}, "thr-1"},
		{"fork-id", "sess-a", []string{"sess-a", "sess-b"}, "sess-b"},
		{"no-resume", "sess-a", []string{"sess-a", "sess-a"}, "sess-a"},
	}
	for _, c := range cases {
		t.Run(c.profile, func(t *testing.T) {
			drv := &profileDriver{dir: filepath.Join("testdata", "fakewire", c.profile)}
			svc, _, _ := cliFixture(t, drv)
			fakeBinaries(t, "claude")
			ctx := context.Background()
			first := launchCLIJob(t, svc)
			waitTerminal(t, svc, first.ID)

			run, err := svc.Resume(ctx, first.ID, runs.LaunchOpts{}, runs.ResumeOpts{Reason: runs.ReasonResume})
			if c.profile == "no-resume" {
				if !errors.Is(err, runs.ErrResumeUnsupported) {
					t.Fatalf("err %v, want ErrResumeUnsupported", err)
				}
			} else if err != nil {
				t.Fatal(err)
			}
			done := waitTerminal(t, svc, first.ID)
			if run != nil && run.ID != first.ID {
				t.Fatalf("reopen made run %s, want %s", run.ID, first.ID)
			}
			if done.TurnCount != 2 || done.SessionID != c.runSession || done.Status != runs.StatusFailed {
				t.Fatalf("run turns %d session %q status %s", done.TurnCount, done.SessionID, done.Status)
			}
			drv.mu.Lock()
			reqs := slices.Clone(drv.reqs)
			drv.mu.Unlock()
			if len(reqs) != 2 || reqs[1].SessionID != c.resumeFrom {
				t.Fatalf("driver requests %d, resume session %q", len(reqs), reqs[len(reqs)-1].SessionID)
			}
			if reqs[1].WorkingDir == "" || reqs[1].WorkingDir != reqs[0].WorkingDir {
				t.Fatalf("resume dir %q, want %q", reqs[1].WorkingDir, reqs[0].WorkingDir)
			}
			turns, err := svc.Turns(ctx, first.ID)
			if err != nil || len(turns) != 2 {
				t.Fatalf("turns %+v err %v", turns, err)
			}
			for i, tr := range turns {
				if tr.SessionID != c.sessions[i] {
					t.Fatalf("turn %d session %q, want %q", tr.N, tr.SessionID, c.sessions[i])
				}
			}
			if turns[0].Tokens.Input != 100 {
				t.Fatalf("turn 1 tokens %+v", turns[0].Tokens)
			}
			all, err := svc.List(ctx, runs.ListOpts{Workspace: "ws"})
			if err != nil || len(all) != 1 {
				t.Fatalf("runs %d err %v", len(all), err)
			}
			if c.profile == "no-resume" {
				if turns[1].Status != runs.StatusFailed || turns[1].EndReason != runs.EndLaunch {
					t.Fatalf("turn 2 %s/%s, want failed/launch", turns[1].Status, turns[1].EndReason)
				}
				return
			}
			if turns[1].Tokens.Input != 50 || done.Tokens.Input != 150 {
				t.Fatalf("turn 2 tokens %+v run tokens %+v", turns[1].Tokens, done.Tokens)
			}
			log, err := os.ReadFile(filepath.Join(home.RunsLogDir(), first.ID+".log"))
			if err != nil {
				t.Fatal(err)
			}
			one, two := strings.Index(string(log), "frame turn 1"), strings.Index(string(log), "frame turn 2")
			if one < 0 || two < one {
				t.Fatalf("run log does not hold both turns in order:\n%s", log)
			}
			if c.profile != "fork-id" {
				return
			}
			// The next reopen resumes the forked id.
			if _, err := svc.Resume(ctx, first.ID, runs.LaunchOpts{}, runs.ResumeOpts{Reason: runs.ReasonResume}); err != nil {
				t.Fatal(err)
			}
			waitTerminal(t, svc, first.ID)
			drv.mu.Lock()
			last := drv.reqs[len(drv.reqs)-1]
			drv.mu.Unlock()
			if last.SessionID != "sess-b" {
				t.Fatalf("turn 3 resumed %q, want sess-b", last.SessionID)
			}
		})
	}
}

// waitLog waits until the run log holds text.
func waitLog(t *testing.T, runID, text string) {
	t.Helper()
	deadline := time.Now().Add(waittest.D(5 * time.Second))
	for time.Now().Before(deadline) {
		if data, _ := os.ReadFile(filepath.Join(home.RunsLogDir(), runID+".log")); strings.Contains(string(data), text) {
			return
		}
		time.Sleep(20 * time.Millisecond)
	}
	t.Fatalf("run log never held %q", text)
}

// TestWithRequestsMergesOneTurn pins the session feed: a request is one turn
// at its first event with its latest state, and its answer prompt has origin
// request.
func TestWithRequestsMergesOneTurn(t *testing.T) {
	ctx := context.Background()
	svc, _, _ := cliFixture(t, agentwire.FakeDriver{
		Script: `read -r line; echo '{"type":"init","session_id":"s1"}'; echo '{"type":"assistant","text":"asked"}'; echo '{"type":"result","subtype":"success"}'`,
	})
	run := launchCLIJob(t, svc)
	waitTerminal(t, svc, run.ID)
	svc.AddEvent(ctx, run.ID, runs.EventRequest, "trebi", agentcli.TurnRequest{ID: "R1", Status: "pending", Title: "Ship it", Forms: 1})
	svc.AddEvent(ctx, run.ID, runs.EventRequest, "trebi", agentcli.TurnRequest{ID: "R1", Status: "pending", Title: "Ship it", Forms: 2})
	svc.AddEvent(ctx, run.ID, runs.EventRequest, "trebi", agentcli.TurnRequest{ID: "R1", Status: "answered", Title: "Ship it", Forms: 2})
	next, err := svc.Resume(ctx, run.ID, runs.LaunchOpts{}, runs.ResumeOpts{Prompt: "answers", Reason: runs.ReasonRequest})
	if err != nil {
		t.Fatal(err)
	}
	waitTerminal(t, svc, next.ID)
	turns, err := svc.CLITurns(ctx, next.ID)
	if err != nil {
		t.Fatal(err)
	}
	turns, err = svc.WithRequests(ctx, next.ID, turns)
	if err != nil {
		t.Fatal(err)
	}
	var reqs []agentcli.TurnRequest
	var origins []string
	for _, turn := range turns {
		switch turn.Role {
		case runs.EventRequest:
			reqs = append(reqs, *turn.Request)
		case "user":
			origins = append(origins, turn.Origin)
		}
	}
	if len(reqs) != 1 || reqs[0].Status != "answered" || reqs[0].Forms != 2 {
		t.Fatalf("request turns %+v", reqs)
	}
	if !slices.Equal(origins, []string{runs.OriginLaunch, runs.OriginRequest}) {
		t.Fatalf("origins %v: %+v", origins, turns)
	}
	if i := slices.IndexFunc(turns, func(t agentcli.Turn) bool { return t.Role == runs.EventRequest }); i == 0 || i == len(turns)-1 {
		t.Fatalf("request turn at %d is not between the turns: %+v", i, turns)
	}
}

// waitRunPID waits until the run row has the child pid.
func waitRunPID(t *testing.T, svc *runs.Service, runID string) *runs.Run {
	t.Helper()
	deadline := time.Now().Add(waittest.D(5 * time.Second))
	for time.Now().Before(deadline) {
		got, err := svc.Get(context.Background(), runID)
		if err == nil && got.RuntimePID != 0 {
			return got
		}
		time.Sleep(20 * time.Millisecond)
	}
	t.Fatal("pid not recorded")
	return nil
}

// TestCLIGrokApproval pins that grok on the wire runs only with approval
// auto, because grok sends no permission request before a tool call.
func TestCLIGrokApproval(t *testing.T) {
	t.Run("ask refused", func(t *testing.T) {
		drv := &captureDriver{}
		svc, _, _ := cliFixture(t, drv)
		fakeBinaries(t, "grok")
		if err := os.WriteFile(filepath.Join(home.Base(), "config.yaml"), []byte("tools:\n  grok: {enabled: true, approval: ask}\n"), 0o644); err != nil {
			t.Fatal(err)
		}
		run := launchCLIJob(t, svc, func(o *runs.LaunchOpts) { o.Harness = "grok" })
		done := waitTerminal(t, svc, run.ID)
		if done.Status != runs.StatusFailed || done.EndReason != runs.EndLaunch {
			t.Fatalf("run: status=%s end=%s, want failed/launch", done.Status, done.EndReason)
		}
		drv.mu.Lock()
		n := len(drv.reqs)
		drv.mu.Unlock()
		if n != 0 {
			t.Fatalf("grok started %d times in ask mode", n)
		}
		evs, err := svc.EventsSince(context.Background(), run.ID, 0, 0)
		if err != nil {
			t.Fatal(err)
		}
		var msg bool
		for _, ev := range evs {
			msg = msg || (ev.Kind == "error" && strings.Contains(string(ev.Detail), "Approve tool use automatically"))
		}
		if !msg {
			t.Fatalf("no approval hint on error event: %+v", evs)
		}
	})
	t.Run("auto by default", func(t *testing.T) {
		drv := &captureDriver{}
		svc, _, _ := cliFixture(t, drv)
		fakeBinaries(t, "grok")
		run := launchCLIJob(t, svc, func(o *runs.LaunchOpts) { o.Harness = "grok" })
		waitTerminal(t, svc, run.ID)
		req := drv.last(t)
		if req.Permissions.Mode != agentwire.PermissionAuto {
			t.Fatalf("permissions = %+v, want auto", req.Permissions)
		}
		if req.SessionID != "" {
			t.Fatalf("fresh grok run sent session id %q; grok assigns its own", req.SessionID)
		}
	})
}

// cancelDriver ends the launch request when the harness starts, as a client
// that times out after the turn opened.
type cancelDriver struct {
	captureDriver
	cancel context.CancelFunc
}

func (d *cancelDriver) Start(ctx context.Context, req agentwire.StartRequest) (agentwire.Session, error) {
	d.cancel()
	return d.captureDriver.Start(ctx, req)
}

// TestCLILaunchOutlivesRequest: a request that ends after the turn opened
// does not stop the prompt, so the turn completes.
func TestCLILaunchOutlivesRequest(t *testing.T) {
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	drv := &cancelDriver{cancel: cancel}
	svc, _, _ := cliFixture(t, drv)
	fakeBinaries(t, "claude")
	run, _, err := svc.CreateAndLaunch(ctx, runs.LaunchOpts{
		CreateOpts: runs.CreateOpts{
			WorkspaceID: "ws", JobID: "demo", JobName: "demo", Kind: runs.KindJob, Harness: "claude",
			Reason: runs.ReasonManual, WorkingDir: t.TempDir(),
		},
		Prompt: "do the thing",
	})
	if err != nil {
		t.Fatal(err)
	}
	if got := waitTerminal(t, svc, run.ID); got.Status != runs.StatusComplete {
		t.Fatalf("status %s/%s, want complete", got.Status, got.EndReason)
	}
}

// TestCLICodexFullAccess proves a Codex run asks the wire for no sandbox, and
// the pane flag does not reach the app-server argv. The no-login-shell switch
// does reach it, so the user profile cannot reorder the run PATH.
func TestCLICodexFullAccess(t *testing.T) {
	drv := &captureDriver{}
	svc, _, _ := cliFixture(t, drv)
	fakeBinaries(t, "codex")
	run := launchCLIJob(t, svc, func(o *runs.LaunchOpts) { o.Harness = "codex" })
	waitTerminal(t, svc, run.ID)
	req := drv.last(t)
	if got := req.RawString("sandbox"); got != "danger-full-access" {
		t.Fatalf("sandbox = %q, want danger-full-access", got)
	}
	extra := strings.Join(req.ExtraArgs, " ")
	if strings.Contains(extra, agentcli.CodexFullAccess) {
		t.Fatalf("extra args = %v", req.ExtraArgs)
	}
	if !strings.Contains(extra, "-c allow_login_shell=false") {
		t.Fatalf("extra args = %v, want -c allow_login_shell=false", req.ExtraArgs)
	}
}

// TestCLIHarnessCost checks that the cost that the harness reports wins over
// the price table, on the run and on the turn.
func TestCLIHarnessCost(t *testing.T) {
	for _, tc := range []struct {
		name  string
		usage string
		want  float64
	}{
		{"harness cost", `{"input":1000,"output":100,"model":"grok-4.7","cost_usd":0.0162}`, 0.0162},
		// Default rates: 3 USD per million input, 15 per million output.
		{"price table", `{"input":1000,"output":100,"model":"grok-4.7"}`, 0.0045},
	} {
		t.Run(tc.name, func(t *testing.T) {
			svc, _, _ := cliFixture(t, agentwire.FakeDriver{
				Script: `read -r line
echo '{"type":"result","subtype":"success","usage":` + tc.usage + `}'`,
			})
			run := waitTerminal(t, svc, launchCLIJob(t, svc).ID)
			if math.Abs(run.Tokens.CostUSD-tc.want) > 1e-9 || run.Tokens.Input != 1000 {
				t.Fatalf("run tokens: %+v, want cost %v", run.Tokens, tc.want)
			}
			turns, err := svc.Turns(context.Background(), run.ID)
			if err != nil || len(turns) != 1 {
				t.Fatalf("turns: %+v %v", turns, err)
			}
			if math.Abs(turns[0].Tokens.CostUSD-tc.want) > 1e-9 {
				t.Fatalf("turn tokens: %+v, want cost %v", turns[0].Tokens, tc.want)
			}
		})
	}
}

type viewResolver struct{ view runs.ToolView }

func (r viewResolver) ResolveTools(context.Context, runs.ToolNeeds) (runs.ToolView, error) {
	return r.view, nil
}

// TestCLIStrictPathReachesChild: the strict PATH and the toolbed env of a
// launch reach the harness process, also when the visor holds the session.
func TestCLIStrictPathReachesChild(t *testing.T) {
	for _, viaVisor := range []bool{false, true} {
		t.Run(map[bool]string{false: "direct", true: "visor"}[viaVisor], func(t *testing.T) {
			out := filepath.Join(t.TempDir(), "env")
			drv := agentwire.FakeDriver{Script: `read -r line; ` +
				`printf '%s\n%s\n' "$PATH" "$TOOLBED_READ_ONLY" > ` + out + `; ` +
				`echo '{"type":"result","subtype":"success"}'`}
			svc, _, _ := cliFixture(t, drv)
			if viaVisor {
				drivers := map[string]agentwire.Driver{}
				for _, h := range agentwire.Harnesses() {
					drivers[string(h)] = drv
				}
				v, err := agentvisor.New(context.Background(), agentvisor.Options{Home: home.VisorDir(), Drivers: drivers})
				if err != nil {
					t.Fatal(err)
				}
				t.Cleanup(func() { _ = v.Close(context.Background()) })
				svc.SetSessionHost(v)
			}
			view := runs.ToolView{Strict: true, Dir: "/views/v1", SelfDir: "/trebi/bin/self", Floor: "/usr/bin:/bin:/usr/sbin:/sbin",
				Env: map[string]string{"TOOLBED_READ_ONLY": "1"}}
			svc.WithTools(viewResolver{view: view})
			run := launchCLIJob(t, svc)
			waitTerminal(t, svc, run.ID)
			b, err := os.ReadFile(out)
			if err != nil {
				t.Fatal(err)
			}
			lines := strings.Split(strings.TrimSpace(string(b)), "\n")
			if want := "/views/v1:/trebi/bin/self:/usr/bin:/bin:/usr/sbin:/sbin"; lines[0] != want || lines[1] != "1" {
				t.Fatalf("PATH = %q, read-only = %q; want %q", lines[0], lines[1], want)
			}
		})
	}
}

// holderDriver starts req.Binary as the holder of a visor session does: it
// looks up a bare name on the run PATH only.
type holderDriver struct{ agentwire.FakeDriver }

func (d holderDriver) Start(ctx context.Context, req agentwire.StartRequest) (agentwire.Session, error) {
	bin := req.Binary
	if !filepath.IsAbs(bin) {
		found := ""
		for _, dir := range filepath.SplitList(req.Env["PATH"]) {
			if st, err := os.Stat(filepath.Join(dir, bin)); err == nil && !st.IsDir() {
				found = filepath.Join(dir, bin)
				break
			}
		}
		if found == "" {
			return nil, errors.New(`exec: "` + bin + `": executable file not found in $PATH`)
		}
		bin = found
	}
	d.Script = "exec '" + bin + "'"
	return d.FakeDriver.Start(ctx, req)
}

func (d holderDriver) Resume(ctx context.Context, req agentwire.StartRequest) (agentwire.Session, error) {
	return d.Start(ctx, req)
}

// TestCLIStrictRunStartsUserHarness: a harness that is only on the daemon
// PATH starts in a strict run, because Trebi gives its full path.
func TestCLIStrictRunStartsUserHarness(t *testing.T) {
	for _, viaVisor := range []bool{false, true} {
		t.Run(map[bool]string{false: "direct", true: "visor"}[viaVisor], func(t *testing.T) {
			drv := holderDriver{}
			svc, _, _ := cliFixture(t, drv)
			fakeBinaries(t, "claude")
			own := t.TempDir()
			marker := filepath.Join(t.TempDir(), "started")
			prog := "#!/bin/sh\n[ $# -gt 0 ] && exit 0\nread -r line\necho \"$0\" > '" + marker + "'\n" +
				`echo '{"type":"result","subtype":"success"}'` + "\n"
			if err := os.WriteFile(filepath.Join(own, "claude"), []byte(prog), 0o755); err != nil {
				t.Fatal(err)
			}
			t.Setenv("PATH", own+string(os.PathListSeparator)+os.Getenv("PATH"))
			if viaVisor {
				drivers := map[string]agentwire.Driver{}
				for _, h := range agentwire.Harnesses() {
					drivers[string(h)] = drv
				}
				v, err := agentvisor.New(context.Background(), agentvisor.Options{Home: home.VisorDir(), Drivers: drivers})
				if err != nil {
					t.Fatal(err)
				}
				t.Cleanup(func() { _ = v.Close(context.Background()) })
				svc.SetSessionHost(v)
			}
			svc.WithTools(viewResolver{view: runs.ToolView{Strict: true, SelfDir: "/trebi/bin/self", Floor: "/usr/bin:/bin:/usr/sbin:/sbin"}})
			run := launchCLIJob(t, svc)
			done := waitTerminal(t, svc, run.ID)
			b, err := os.ReadFile(marker)
			if err != nil {
				t.Fatalf("the harness did not start: run %s/%s: %v", done.Status, done.EndReason, err)
			}
			if got := strings.TrimSpace(string(b)); got != filepath.Join(own, "claude") {
				t.Fatalf("harness = %q, want the copy of the user", got)
			}
		})
	}
}

// TestCLIPumpSavesSessionUses proves the fold in the pump: after the
// session ends, the rows of the session name the tool, the connector of
// the MCP server, and the skill that the session used, and the used set
// of the run is final.
func TestCLIPumpSavesSessionUses(t *testing.T) {
	skillDir := filepath.Join(t.TempDir(), "skills", "deploy")
	if err := os.MkdirAll(skillDir, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(skillDir, "SKILL.md"), []byte("---\nname: deploy\ndescription: Deploys the site.\n---\nDeploy it.\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	svc, st, _ := cliFixture(t, agentwire.FakeDriver{Script: `read -r line
echo '{"type":"tool","id":"t1","name":"Bash","status":"completed","input":{"command":"jq . a.json"},"output":"ok"}'
echo '{"type":"tool","id":"t2","name":"mcp__plane__issue_get","status":"completed","output":"ok"}'
echo '{"type":"tool","id":"t3","name":"Skill","status":"completed","input":{"skill":"deploy"},"output":"ok"}'
echo '{"type":"tool","id":"t4","name":"Read","status":"completed","input":{"file_path":"` + skillDir + `/SKILL.md"},"output":"deploy"}'
echo '{"type":"result","subtype":"success"}'`})
	svc.WithActions(mcpResolver{})
	run := launchCLIJob(t, svc, func(o *runs.LaunchOpts) {
		o.JobConnectors = []string{"plane"}
		o.Skills = []skills.Resolved{{Skill: skills.Skill{Ref: "global/deploy", Name: "deploy", Scope: skills.ScopeGlobal, Path: skillDir}, Used: true}}
	})
	if done := waitTerminal(t, svc, run.ID); done.Status != runs.StatusComplete {
		t.Fatalf("run: status=%s end=%s", done.Status, done.EndReason)
	}
	// The pump stores the fold of the session after the terminal row of the run.
	res := waitFinal(t, svc, run.ID)
	if res.Partial {
		t.Fatalf("a finished run: %+v", res)
	}
	tool := resourceOf(t, res.Tools, "jq")
	if !tool.Used || tool.Count != 1 || tool.How != runs.HowCommand || tool.Exact || tool.Coverage != runs.CoverageLocal ||
		len(tool.Commands) != 1 || tool.Commands[0].Name != "jq" {
		t.Fatalf("the tool: %+v", tool)
	}
	conn := resourceOf(t, res.Connectors, "plane")
	if !conn.Given || !conn.Used || conn.Count != 1 || conn.How != runs.HowMCP || !conn.Exact || conn.MCPServer != "plane" ||
		len(conn.MCPTools) != 1 || conn.MCPTools[0] != (runs.NameCount{Name: "issue_get", Count: 1}) {
		t.Fatalf("the connector of the MCP server: %+v", conn)
	}
	// One skill tool call and one read of SKILL.md.
	skill := resourceOf(t, res.Skills, "deploy")
	if !skill.Given || !skill.Used || skill.Count != 2 || skill.How != runs.HowSkillTool || !skill.Exact || skill.Ref != "global/deploy" ||
		skill.Source != runs.SkillSourceTrebi || skill.Path != skillDir {
		t.Fatalf("the skill: %+v", skill)
	}
	want := runs.ResourceSummary{SkillsGiven: 1, SkillsUsed: 1, ConnectorsGiven: 1, ConnectorsUsed: 1, Tools: 1, ToolsLocal: 1}
	if res.Summary != want {
		t.Fatalf("summary = %+v, want %+v", res.Summary, want)
	}
	// The rows are those of the session of the pump.
	var visor, part, final string
	var calls int
	if err := st.DB().QueryRow(`SELECT visor_session_id FROM runs WHERE id = ?`, run.ID).Scan(&visor); err != nil {
		t.Fatal(err)
	}
	if err := st.DB().QueryRow(`SELECT part, calls FROM run_resources WHERE run_id = ? AND kind = 'tool' AND name = 'jq'`, run.ID).
		Scan(&part, &calls); err != nil {
		t.Fatal(err)
	}
	if err := st.DB().QueryRow(`SELECT COALESCE(resources_at, '') FROM runs WHERE id = ?`, run.ID).Scan(&final); err != nil {
		t.Fatal(err)
	}
	if visor == "" || part != "session:"+visor || calls != 1 || final == "" {
		t.Fatalf("part %q (visor %q), calls %d, resources_at %q", part, visor, calls, final)
	}
}

// TestCLIAttachReplaysUses proves that an attach rebuilds the fold from
// the first event of the session: the run ends with the counts one time.
// While the run is live again, a read takes the fold in memory in place
// of the rows that the detach stored.
func TestCLIAttachReplaysUses(t *testing.T) {
	drv := agentwire.FakeDriver{Script: `echo '{"type":"init","session_id":"s1"}'
echo '{"type":"tool","id":"t1","name":"Bash","status":"started","input":{"command":"jq . a.json"}}'
echo '{"type":"tool","id":"t1","name":"","status":"completed","output":"ok"}'
echo '{"type":"assistant","text":"working"}'
while read -r l; do case "$l" in
	*"ping"*) echo '{"type":"assistant","text":"pong"}';;
	*"go on"*) echo '{"type":"tool","id":"t2","name":"Bash","status":"completed","input":{"command":"ls"}}'; echo '{"type":"result","subtype":"success"}';;
esac; done`}
	svc, st, _ := cliFixture(t, drv)
	ctx := context.Background()
	drivers := map[string]agentwire.Driver{}
	for _, h := range agentwire.Harnesses() {
		drivers[string(h)] = drv
	}
	v, err := agentvisor.New(ctx, agentvisor.Options{Home: home.VisorDir(), Drivers: drivers})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = v.Close(context.Background()) })
	svc.SetSessionHost(v)
	live := waitRunPID(t, svc, launchCLIJob(t, svc).ID)
	waitLog(t, live.ID, "working")
	svc.DetachCLIRuns(ctx)
	// The pump of the first service stores the fold of the session, then ends.
	waittest.Until(t, "the detach stores the fold", func() bool {
		got, err := svc.Resources(ctx, live.ID)
		return err == nil && !got.Live && len(got.Tools) == 1 && got.Tools[0].Name == "jq" && got.Tools[0].Count == 1
	})

	// A fresh service has no live registry, exactly like a booted daemon.
	svc2 := runs.New(st, nil, nil)
	svc2.SetSessionHost(v)
	svc2.RecoverCLI(ctx)
	t.Cleanup(func() { waitCLIIdle(t, svc2) })
	if _, err := svc2.SendMessage(ctx, live.ID, "ping"); err != nil {
		t.Fatal(err)
	}
	// The pump logs no replayed event, so pong proves that the replay ended.
	waitLog(t, live.ID, "pong")
	res, err := svc2.Resources(ctx, live.ID)
	if err != nil {
		t.Fatal(err)
	}
	if jq := resourceOf(t, res.Tools, "jq"); !res.Live || res.Complete || len(res.Tools) != 1 || jq.Count != 1 {
		t.Fatalf("a read after the attach: live %v tools %+v", res.Live, res.Tools)
	}
	if _, err := svc2.SendMessage(ctx, live.ID, "go on"); err != nil {
		t.Fatal(err)
	}
	if done := waitTerminal(t, svc2, live.ID); done.Status != runs.StatusComplete {
		t.Fatalf("run: status=%s end=%s", done.Status, done.EndReason)
	}
	res = waitFinal(t, svc2, live.ID)
	jq, ls := resourceOf(t, res.Tools, "jq"), resourceOf(t, res.Tools, "ls")
	if len(res.Tools) != 2 || jq.Count != 1 || ls.Count != 1 || jq.FirstAt == nil {
		t.Fatalf("tools after the attach: %+v", res.Tools)
	}
	var rows, calls int
	if err := st.DB().QueryRow(`SELECT count(*), sum(calls) FROM run_resources WHERE run_id = ? AND kind = 'tool'`, live.ID).
		Scan(&rows, &calls); err != nil {
		t.Fatal(err)
	}
	if rows != 2 || calls != 2 {
		t.Fatalf("stored tool rows %d with %d calls, want 2 rows with 2 calls", rows, calls)
	}
}

// TestResourcesLiveFold proves that a read while the session streams gives
// the fold in memory: live, with the counts so far, and with no row
// written before the session ends.
func TestResourcesLiveFold(t *testing.T) {
	gate := filepath.Join(t.TempDir(), "go")
	svc, st, _ := cliFixture(t, agentwire.FakeDriver{Script: `read -r line; ` +
		`echo '{"type":"tool","id":"t1","name":"Bash","status":"completed","input":{"command":"jq . a.json"},"output":"ok"}'; ` +
		`while [ ! -f ` + gate + ` ]; do sleep 0.02; done; echo '{"type":"result","subtype":"success"}'`})
	run := launchCLIJob(t, svc)
	waitLog(t, run.ID, "tool Bash completed")
	ctx := context.Background()
	res, err := svc.Resources(ctx, run.ID)
	if err != nil {
		t.Fatal(err)
	}
	jq := resourceOf(t, res.Tools, "jq")
	if !res.Live || res.Complete || res.Partial || len(res.Tools) != 1 || jq.Count != 1 || !jq.Used {
		t.Fatalf("a read while the session runs: %+v", res)
	}
	var stored int
	if err := st.DB().QueryRow(`SELECT count(*) FROM run_resources WHERE run_id = ?`, run.ID).Scan(&stored); err != nil {
		t.Fatal(err)
	}
	if stored != 0 {
		t.Fatalf("the live fold wrote %d rows", stored)
	}
	if err := os.WriteFile(gate, nil, 0o644); err != nil {
		t.Fatal(err)
	}
	waitTerminal(t, svc, run.ID)
	if res := waitFinal(t, svc, run.ID); len(res.Tools) != 1 || res.Tools[0].Count != 1 {
		t.Fatalf("a read after the session: %+v", res)
	}
}

// waitFinal waits until the used set of a run is final and no pump holds
// the run, and gives the resources.
func waitFinal(t *testing.T, svc *runs.Service, runID string) *runs.RunResources {
	t.Helper()
	var res *runs.RunResources
	waittest.Until(t, "the used set of the run is final", func() bool {
		var err error
		if res, err = svc.Resources(context.Background(), runID); err != nil {
			t.Fatal(err)
		}
		return res.Complete && !res.Live
	})
	return res
}

// resourceOf gives the item of one name in a list of resources of a run.
func resourceOf(t *testing.T, list []runs.Resource, name string) runs.Resource {
	t.Helper()
	for _, r := range list {
		if r.Name == name {
			return r
		}
	}
	t.Fatalf("no %s in %+v", name, list)
	return runs.Resource{}
}

// TestCLIRunTrebiMCP proves a run gets the trebi server with its token, in
// place of a trebi entry of the user, when the harness takes a server.
func TestCLIRunTrebiMCP(t *testing.T) {
	drv := &captureDriver{}
	svc, _, _ := cliFixture(t, drv)
	svc.SetTrebiMCP(func(token, _ string) []agentwire.MCPServer {
		return []agentwire.MCPServer{{Name: "trebi", URL: "http://run/mcp", Headers: map[string]string{tools.HeaderRunToken: token}}}
	})
	svc.WithTools(viewResolver{view: runs.ToolView{MCP: []runs.ToolMCP{{Tool: "trebi", Server: agentwire.MCPServer{Name: "trebi", URL: "http://user/mcp"}}}}})
	fakeBinaries(t, "claude", "gemini", "pi")
	for _, c := range []struct{ harness, url string }{
		{"claude", "http://run/mcp"}, // flags
		{"gemini", "http://run/mcp"}, // session
		{"pi", "http://user/mcp"},    // no injection on the cli runtime
	} {
		run := launchCLIJob(t, svc, func(o *runs.LaunchOpts) { o.Harness = c.harness })
		req := drv.last(t)
		if len(req.MCPServers) != 1 || req.MCPServers[0].URL != c.url {
			t.Fatalf("%s servers = %+v", c.harness, req.MCPServers)
		}
		if tok := req.MCPServers[0].Headers[tools.HeaderRunToken]; c.url == "http://run/mcp" {
			if a, err := svc.ActorForToken(context.Background(), tok); err == nil && a.RunID != run.ID {
				t.Fatalf("%s: token of run %s, want %s", c.harness, a.RunID, run.ID)
			} else if tok == "" {
				t.Fatalf("%s: no token", c.harness)
			}
		}
		waitTerminal(t, svc, run.ID)
	}
}
