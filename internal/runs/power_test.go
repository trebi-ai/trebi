package runs_test

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	agentwire "github.com/trebi-ai/agent-wire"

	"github.com/trebi-ai/trebi/internal/runs"
	"github.com/trebi-ai/trebi/internal/waittest"
)

// TestPowerModelAtLaunch: the Power of the chat selects the power model of
// the harness, also over the model of the agent.
func TestPowerModelAtLaunch(t *testing.T) {
	for _, tc := range []struct {
		name, harness string
		power         bool
		want          string
	}{
		{"power off", "claude", false, "sonnet"},
		{"power on", "claude", true, "opus"},
		{"no power model", "codex", true, "sonnet"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			drv := &captureDriver{}
			svc, st, _ := cliFixture(t, drv)
			fakeBinaries(t, tc.harness)
			chat := addChat(t, st, tc.power)
			run := launchCLIJob(t, svc, func(o *runs.LaunchOpts) {
				o.Harness, o.Model, o.ConversationID = tc.harness, "sonnet", chat
			})
			if got := drv.last(t).Model; got != tc.want {
				t.Errorf("model %q, want %q", got, tc.want)
			}
			if done := waitTerminal(t, svc, run.ID); done.Power != tc.power {
				t.Errorf("power of the run %v, want %v", done.Power, tc.power)
			}
		})
	}
}

// taskDriver is captureDriver with a status "task" that opens a background task.
type taskDriver struct{ captureDriver }

type taskSession struct {
	agentwire.Session
	ch chan agentwire.Event
}

func (s *taskSession) Events() <-chan agentwire.Event { return s.ch }

func (d *taskDriver) Start(ctx context.Context, req agentwire.StartRequest) (agentwire.Session, error) {
	sess, err := d.captureDriver.Start(ctx, req)
	if err != nil {
		return nil, err
	}
	s := &taskSession{Session: sess, ch: make(chan agentwire.Event)}
	go func() {
		defer close(s.ch)
		one := 1
		for ev := range sess.Events() {
			if ev.Status == "task" {
				ev.Background = &one
			}
			s.ch <- ev
		}
	}()
	return s, nil
}

// TestPowerChangeOnLiveRun: a message after a Power change continues the
// session of an idle run with the new model, after the old process ended. It
// never stops work that is open.
func TestPowerChangeOnLiveRun(t *testing.T) {
	const result = `echo '{"type":"result","subtype":"success"}'`
	for _, tc := range []struct {
		name  string
		power bool   // the Power of the chat at the second message
		first string // the first turn; $D is the folder of the test
		ready string // the log line that shows the state
		busy  bool   // the second message must wait
		ends  bool   // the work ends when the test opens the gate
	}{
		{name: "same power joins", first: result, ready: "result"},
		{name: "idle", power: true, first: result, ready: "result"},
		{name: "running turn", power: true, busy: true, ends: true, ready: "working",
			first: `echo '{"type":"assistant","text":"working"}'; while [ ! -f "$D/gate" ]; do sleep 0.02; done; ` + result},
		{name: "open approval", power: true, busy: true, ends: true, ready: "asks",
			first: `echo '{"type":"assistant","text":"asks"}'; echo '{"type":"permission","id":"p1","tool":"Bash","question":"ok?"}'; read -r d; ` + result},
		{name: "background task", power: true, busy: true, ready: "result",
			first: `echo '{"type":"status","status":"task"}'; ` + result},
		{name: "turn that the harness starts", power: true, busy: true, ready: "report",
			first: result + `; echo '{"type":"assistant","text":"report"}'`},
	} {
		t.Run(tc.name, func(t *testing.T) {
			dir := t.TempDir()
			drv := &taskDriver{captureDriver{FakeDriver: agentwire.FakeDriver{Script: `D='` + dir + `'
echo up >> "$D/procs"; trap 'echo down >> "$D/procs"' EXIT; trap 'exit 0' INT TERM
while read -r l; do
printf '%s\n' "$l" >> "$D/prompts"
case "$l" in *first*) echo '{"type":"init","session_id":"s1"}'; ` + tc.first + `;; *second*) ` + result + `;; esac
done`}}}
			svc, st, _ := cliFixture(t, drv)
			fakeBinaries(t, "claude")
			ctx := context.Background()
			chat := addChat(t, st, false)
			// The sweep runs next to the hand-over.
			reaper := runs.NewReaper(svc).WithInterval(5 * time.Millisecond)
			reapCtx, stopReaper := context.WithCancel(ctx)
			reaped := make(chan struct{})
			go func() { defer close(reaped); reaper.Start(reapCtx) }()
			t.Cleanup(func() { stopReaper(); <-reaped })
			read := func(name string) string {
				b, _ := os.ReadFile(filepath.Join(dir, name)) // no file is an empty one
				return string(b)
			}
			work := t.TempDir()
			send := func(text string) (*runs.Run, string, error) {
				return svc.CreateAndLaunch(ctx, runs.LaunchOpts{
					CreateOpts: runs.CreateOpts{
						WorkspaceID: "ws", JobID: "ops", JobName: "ops", Kind: runs.KindAgent, Harness: "claude", Model: "sonnet",
						Reason: runs.ReasonTrigger, ConversationKey: chat, ConversationID: chat, KeepAliveMS: 3600_000, WorkingDir: work,
					},
					Prompt: text, CoalesceText: text, Conversation: true,
				})
			}
			live, _, err := send("first")
			if err != nil {
				t.Fatal(err)
			}
			t.Cleanup(func() { _ = svc.Kill(ctx, live.ID) }) // the run can be at its end
			waitLog(t, live.ID, tc.ready)
			want := runs.SessionIdle
			switch tc.name {
			case "running turn":
				want = runs.SessionRunning
			case "open approval":
				want = runs.SessionWaiting
			}
			waittest.Until(t, "the state of the live run", func() bool { return svc.SessionState(live.ID) == want })
			if live, err = svc.Get(ctx, live.ID); err != nil {
				t.Fatal(err)
			}
			_, file, err := live.SessionFile()
			if err != nil {
				t.Fatal(err)
			}
			if err := os.MkdirAll(filepath.Dir(file), 0o755); err != nil {
				t.Fatal(err)
			}
			if err := os.WriteFile(file, nil, 0o600); err != nil {
				t.Fatal(err)
			}
			if _, err := st.DB().Exec(`UPDATE conversations SET power=?`, tc.power); err != nil {
				t.Fatal(err)
			}

			run, outcome, err := send("second")
			if tc.busy {
				if !errors.Is(err, runs.ErrRunActive) {
					t.Fatalf("run %+v err %v, want ErrRunActive", run, err)
				}
				got, getErr := svc.Get(ctx, live.ID)
				if getErr != nil || got.Status != runs.StatusRunning || got.TurnCount != 1 || read("procs") != "up\n" {
					t.Fatalf("live run %+v err %v procs %q", got, getErr, read("procs"))
				}
				if !tc.ends {
					return
				}
				if err := os.WriteFile(filepath.Join(dir, "gate"), nil, 0o600); err != nil {
					t.Fatal(err)
				}
				if want == runs.SessionWaiting {
					list, err := svc.ListApprovals(ctx, runs.ApprovalListOpts{State: "pending", Limit: 1})
					if err != nil || len(list) != 1 {
						t.Fatalf("approvals %+v %v", list, err)
					}
					if _, err := svc.DecideApproval(ctx, live.ID, list[0].ID, "allow"); err != nil {
						t.Fatal(err)
					}
				}
				waittest.Until(t, "the end of the live turn", func() bool {
					run, outcome, err = send("second")
					return !errors.Is(err, runs.ErrRunActive)
				})
			}
			if err != nil {
				t.Fatal(err)
			}
			wantOutcome, turn, model, procs := "", 2, "opus", "up\ndown\nup\n"
			if !tc.power {
				wantOutcome, turn, model, procs = runs.OverlapCoalesce, 1, "sonnet", "up\n"
			}
			waittest.Until(t, "the second message", func() bool { return strings.Contains(read("prompts"), "second") })
			got, err := svc.Get(ctx, live.ID)
			if err != nil || run.ID != live.ID || outcome != wantOutcome || got.TurnCount != turn || got.Power != tc.power {
				t.Fatalf("run %s outcome %q row %+v err %v, want run %s turn %d", run.ID, outcome, got, err, live.ID, turn)
			}
			if req := drv.last(t); req.Model != model || (turn == 2 && req.SessionID != "s1") {
				t.Errorf("model %q session %q, want %q", req.Model, req.SessionID, model)
			}
			if read("procs") != procs || strings.Count(read("prompts"), "second") != 1 {
				t.Errorf("procs %q prompts %q", read("procs"), read("prompts"))
			}
		})
	}
}
