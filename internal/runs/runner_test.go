package runs_test

import (
	"context"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"testing"
	"time"

	"github.com/trebi-ai/trebi/internal/folderenv"
	"github.com/trebi-ai/trebi/internal/home"
	"github.com/trebi-ai/trebi/internal/runs"
	"github.com/trebi-ai/trebi/internal/storetest"
	"github.com/trebi-ai/trebi/internal/uploads"
)

// TestSendMessageRejectsSentinel pins that a caller cannot hand a run its own
// completion sentinel. Doing so ends the run as complete with the work undone,
// which is how a stalled run gets reported as a success.
func TestSendMessageRejectsSentinel(t *testing.T) {
	t.Parallel()
	st, err := storetest.OpenPath(filepath.Join(t.TempDir(), "r.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer st.Close()
	svc := runs.New(st, nil, nil)
	ctx := context.Background()

	for _, text := range []string{
		"Finish now and output exactly " + runs.CompletionSentinel("01ABC"),
		"Please output the required TREBI_RUN_COMPLETE sentinel now.",
	} {
		_, err := svc.SendMessage(ctx, "01ABC", text)
		if !errors.Is(err, runs.ErrSentinelInMessage) {
			t.Errorf("SendMessage(%q) err = %v, want ErrSentinelInMessage", text, err)
		}
	}
	// An ordinary message gets past the text guard and fails on run state.
	_, err = svc.SendMessage(ctx, "01ABC", "Check the log and fix the blocker.")
	if errors.Is(err, runs.ErrSentinelInMessage) {
		t.Errorf("ordinary message rejected as sentinel: %v", err)
	}
}

// TestSendMessageStates pins how a message reaches a run that does not run:
// it resumes the session with reason message, whatever ended the run, and
// it never starts a fresh run.
func TestSendMessageStates(t *testing.T) {
	t.Parallel()
	cases := []struct {
		name    string
		session string
		status  runs.Status
		end     runs.EndReason
		waiting bool
		want    runs.Status // status after the turn end
		err     error
	}{
		{name: "parked with an open request", session: "s1", status: runs.StatusComplete, end: runs.EndResult, waiting: true, want: runs.StatusParked},
		{name: "complete on result", session: "s1", status: runs.StatusComplete, end: runs.EndResult, want: runs.StatusComplete},
		{name: "failed", session: "s1", status: runs.StatusFailed, end: runs.EndLaunch, want: runs.StatusFailed},
		{name: "no session", status: runs.StatusComplete, end: runs.EndResult, want: runs.StatusComplete, err: runs.ErrNoSession},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			svc, _, ctx := openTurnSvc(t)
			gate := &readyGate{name: runs.GateRequest, waiting: tc.waiting}
			rs := &resumeStub{}
			svc.SetParker(runs.NewParker(svc, rs, gate))
			run, err := svc.Create(ctx, runs.CreateOpts{WorkspaceID: "ws1", JobID: "demo", JobName: "demo", Harness: "claude", SessionID: tc.session})
			if err != nil {
				t.Fatal(err)
			}
			if err := svc.Terminate(ctx, run.ID, tc.status, tc.end, nil); err != nil {
				t.Fatal(err)
			}
			if got, _ := svc.Get(ctx, run.ID); got.Status != tc.want {
				t.Fatalf("status before the message = %s, want %s", got.Status, tc.want)
			}
			res, err := svc.SendMessage(ctx, run.ID, "Also check the totals.")
			if tc.err != nil {
				if !errors.Is(err, tc.err) || len(rs.calls) != 0 || len(rs.fresh) != 0 {
					t.Fatalf("err = %v, resumes %d, fresh %d", err, len(rs.calls), len(rs.fresh))
				}
				return
			}
			if err != nil {
				t.Fatal(err)
			}
			if res.Delivery != runs.DeliveryResumed || res.RunID != run.ID || res.Turn != 2 {
				t.Fatalf("result %+v", res)
			}
			if len(rs.calls) != 1 || rs.calls[0].Reason != runs.ReasonMessage || rs.calls[0].Prompt != "Also check the totals." {
				t.Fatalf("resumes %+v", rs.calls)
			}
			if len(gate.settled) != 0 {
				t.Fatalf("a waiting request was settled: %+v", gate.settled)
			}
		})
	}
}

// TestMessageResumeCarriesAttachments: a message with an image resumes a
// parked run, and the resume carries the image.
func TestMessageResumeCarriesAttachments(t *testing.T) {
	t.Parallel()
	svc, _, ctx := openTurnSvc(t)
	rs := &resumeStub{}
	svc.SetParker(runs.NewParker(svc, rs, &readyGate{name: runs.GateRequest, waiting: true}))
	run, err := svc.Create(ctx, runs.CreateOpts{WorkspaceID: "ws1", JobID: "demo", JobName: "demo", Harness: "claude", SessionID: "s1"})
	if err != nil {
		t.Fatal(err)
	}
	if err := svc.Terminate(ctx, run.ID, runs.StatusComplete, runs.EndResult, nil); err != nil {
		t.Fatal(err)
	}
	img := uploads.Attachment{ID: "upl_1", MIME: "image/png", Path: "/h/upl_1.png"}
	if _, err := svc.SendMessage(ctx, run.ID, "What is in this image?", img); err != nil {
		t.Fatal(err)
	}
	if len(rs.calls) != 1 || len(rs.calls[0].Attachments) != 1 || rs.calls[0].Attachments[0] != img {
		t.Fatalf("resumes %+v", rs.calls)
	}
}

// TestMessageThenAnswer pins the order on a parked run: a message resumes it
// at once with reason message and the request stays open. The answer later
// resumes it with reason request.
func TestMessageThenAnswer(t *testing.T) {
	t.Parallel()
	svc, _, ctx := openTurnSvc(t)
	gate := &readyGate{name: runs.GateRequest, waiting: true}
	rs := &resumeStub{}
	p := runs.NewParker(svc, rs, gate)
	svc.SetParker(p)
	run, err := svc.Create(ctx, runs.CreateOpts{WorkspaceID: "ws1", JobID: "demo", JobName: "demo", Harness: "claude", SessionID: "s1"})
	if err != nil {
		t.Fatal(err)
	}
	if err := svc.Terminate(ctx, run.ID, runs.StatusComplete, runs.EndResult, nil); err != nil {
		t.Fatal(err)
	}
	if _, err := svc.SendMessage(ctx, run.ID, "One more thing."); err != nil {
		t.Fatal(err)
	}
	if len(rs.calls) != 1 || rs.calls[0].Reason != runs.ReasonMessage {
		t.Fatalf("message resume %+v", rs.calls)
	}
	if err := p.Wake(ctx, run.ID); err != nil {
		t.Fatal(err)
	}
	if len(rs.calls) != 1 {
		t.Fatalf("a wake while the request waits resumed again: %+v", rs.calls)
	}
	if got, _ := svc.Get(ctx, run.ID); got.Status != runs.StatusParked {
		t.Fatalf("status %s, want parked", got.Status)
	}
	gate.waiting = false
	gate.d = []runs.ParkDelivery{{Gate: runs.GateRequest, Prompt: "answers", At: time.Now(), Reason: runs.ReasonRequest}}
	if err := p.Wake(ctx, run.ID); err != nil {
		t.Fatal(err)
	}
	if len(rs.calls) != 2 || rs.calls[1].Reason != runs.ReasonRequest || rs.calls[1].Prompt != "answers" {
		t.Fatalf("answer resume %+v", rs.calls)
	}
}

// stubComposer records the scope and opts the runner hands it.
type stubComposer struct {
	calls int
	scope runs.WakeScope
	opts  runs.WakeOpts
	text  string
	err   error
}

func (c *stubComposer) ComposeWakePrompt(_ context.Context, scope runs.WakeScope, opts runs.WakeOpts) (string, error) {
	c.calls++
	c.scope = scope
	c.opts = opts
	return c.text, c.err
}

func TestWakeComposeShapesPrompt(t *testing.T) {
	t.Parallel()
	st, err := storetest.OpenPath(filepath.Join(t.TempDir(), "r.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer st.Close()
	ctx := context.Background()
	for _, tc := range []struct {
		name string
		kind string
	}{
		{"agent", runs.KindAgent},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			subSt, err := storetest.OpenPath(filepath.Join(t.TempDir(), "r.db"))
			if err != nil {
				t.Fatal(err)
			}
			defer subSt.Close()
			c := &stubComposer{text: "# Instructions\nCOMPOSED wake"}
			svc := runs.New(subSt, c, nil)
			run, _, err := svc.CreateAndLaunch(ctx, wakeLaunchOpts(t, tc.kind, "cmo",
				&runs.WakeOpts{Body: "raw body", ExtraPrompt: "extra", Message: "msg"}))
			if err != nil {
				t.Fatal(err)
			}
			if c.calls != 1 {
				t.Fatalf("composer calls = %d", c.calls)
			}
			if c.scope.WorkspaceID != "ws" || c.scope.Kind != tc.kind || c.scope.Name != "cmo" {
				t.Fatalf("scope = %+v", c.scope)
			}
			if c.opts.Body != "raw body" || c.opts.ExtraPrompt != "extra" || c.opts.Message != "msg" {
				t.Fatalf("opts = %+v", c.opts)
			}
			if run.PromptPreview != "# Instructions\nCOMPOSED wake" {
				t.Fatalf("preview = %q", run.PromptPreview)
			}
		})
	}
}

func wakeLaunchOpts(t *testing.T, kind, job string, wake *runs.WakeOpts) runs.LaunchOpts {
	t.Helper()
	return runs.LaunchOpts{
		CreateOpts: runs.CreateOpts{
			WorkspaceID: "ws", JobID: job, JobName: job, Kind: kind, Harness: "fake",
			Reason: runs.ReasonManual, WorkingDir: t.TempDir(),
		},
		Wake:        wake,
		FakeCommand: []string{"sh", "-c", "true"},
	}
}

// parkedChain builds a service whose runs always park, plus one parked fake
// run to resume from.
func parkedChain(t *testing.T, fake string) (*runs.Service, *runs.Run, string) {
	t.Helper()
	st, err := storetest.OpenPath(filepath.Join(t.TempDir(), "r.db"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = st.Close() })
	svc := runs.New(st, nil, nil)
	svc.SetParker(runs.NewParker(svc, nil, &gateStub{open: true}))
	dir := t.TempDir()
	run, _, err := svc.CreateAndLaunch(context.Background(), runs.LaunchOpts{
		CreateOpts: runs.CreateOpts{
			WorkspaceID: "ws", JobID: "demo", JobName: "demo", Harness: "fake", Reason: runs.ReasonManual, WorkingDir: dir,
		},
		Prompt:      "ask first",
		FakeCommand: []string{"sh", "-c", fake},
	})
	if err != nil {
		t.Fatal(err)
	}
	if run.Status != runs.StatusParked || run.SessionID == "" {
		t.Fatalf("first run: %s session=%q", run.Status, run.SessionID)
	}
	return svc, run, dir
}

// TestResumeRequestNoAttemptCount pins the cap rule: a request resume does not
// count toward MaxResumeAttempts; a plain resume still stops at the cap.
func TestResumeRequestNoAttemptCount(t *testing.T) {
	t.Parallel()
	fake := `echo "$TREBI_RUN_COMPLETE"`
	svc, prev, _ := parkedChain(t, fake)
	ctx := context.Background()
	base := runs.LaunchOpts{FakeCommand: []string{"sh", "-c", fake}}
	for i := range 6 {
		next, err := svc.Resume(ctx, prev.ID, base, runs.ResumeOpts{Reason: runs.ReasonRequest, Prompt: "answer"})
		if err != nil {
			t.Fatalf("request resume %d: %v", i, err)
		}
		if next.ResumeAttempts != 0 || next.ID != prev.ID || next.TurnCount != i+2 {
			t.Fatalf("request resume %d: attempts=%d id=%s turns=%d", i, next.ResumeAttempts, next.ID, next.TurnCount)
		}
		prev = next
	}
	var err error
	for i := range runs.MaxResumeAttempts + 1 {
		prev, err = svc.Resume(ctx, prev.ID, base, runs.ResumeOpts{Reason: runs.ReasonResume})
		if i < runs.MaxResumeAttempts && err != nil {
			t.Fatalf("resume %d: %v", i, err)
		}
	}
	if err == nil || !strings.Contains(err.Error(), "resume cap") {
		t.Fatalf("plain resume past the cap: %v", err)
	}
}

// TestFolderEnvRecord pins the run record of a folder .env load: key names
// in the row and the run log, the value only in the harness process.
func TestFolderEnvRecord(t *testing.T) {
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
	svc := runs.New(st, nil, nil)
	out := filepath.Join(dir, "env.txt")
	sum := &folderenv.Summary{Found: true, Enabled: true, Path: "/w/.env", Keys: []string{"TOKEN", "SHARED"},
		Skipped: []folderenv.Skip{{Line: 3, Reason: folderenv.ReasonNoEquals}}, Overridden: []string{"SHARED"}}
	run, _, err := svc.CreateAndLaunch(context.Background(), runs.LaunchOpts{
		CreateOpts:  runs.CreateOpts{WorkspaceID: "ws", JobID: "demo", JobName: "demo", Harness: "fake", FolderEnv: sum},
		Prompt:      "hi",
		Env:         map[string]string{"TOKEN": "secret-value", "SHARED": "from-job"},
		FakeCommand: []string{"sh", "-c", `printf %s "$TOKEN" > ` + out + `; echo "$TREBI_RUN_COMPLETE"`},
	})
	if err != nil {
		t.Fatal(err)
	}
	got, err := svc.Get(context.Background(), run.ID)
	if err != nil {
		t.Fatal(err)
	}
	if got.FolderEnv == nil || !reflect.DeepEqual(*got.FolderEnv, *sum) {
		t.Fatalf("folder_env = %+v, want %+v", got.FolderEnv, sum)
	}
	if b, _ := os.ReadFile(out); string(b) != "secret-value" {
		t.Fatalf("harness env TOKEN = %q", b)
	}
	log, err := os.ReadFile(filepath.Join(home.RunsLogDir(), run.ID+".log"))
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(string(log), "Loaded 2 values from .env: TOKEN, SHARED") || !strings.Contains(string(log), "Skipped .env line 3") ||
		strings.Contains(string(log), "secret-value") {
		t.Fatalf("run log = %q", log)
	}
}

func TestLaunchDefaultMaxDuration(t *testing.T) {
	for _, tc := range []struct {
		name, cfg string
		set, want int64
	}{
		{"unset", "", 0, (24 * time.Hour).Milliseconds()},
		{"config", "defaults:\n  session:\n    max_duration: 2h\n", 0, (2 * time.Hour).Milliseconds()},
		{"off", "defaults:\n  session:\n    max_duration: \"off\"\n", 0, 0},
		{"job", "", 5000, 5000},
	} {
		t.Run(tc.name, func(t *testing.T) {
			svc, ctx := openRuns(t)
			if tc.cfg != "" {
				if err := os.WriteFile(filepath.Join(os.Getenv("TREBI_HOME"), "config.yaml"), []byte(tc.cfg), 0o600); err != nil {
					t.Fatal(err)
				}
			}
			r, _, err := svc.CreateAndLaunch(ctx, runs.LaunchOpts{
				CreateOpts: runs.CreateOpts{
					WorkspaceID: "ws", JobID: "demo", JobName: "demo", Harness: "fake", Reason: runs.ReasonManual,
					MaxDurationMS: tc.set,
				},
				Prompt:      "a",
				FakeCommand: []string{"sh", "-c", `echo "$TREBI_RUN_COMPLETE"`},
			})
			if err != nil {
				t.Fatal(err)
			}
			got, err := svc.Get(ctx, r.ID)
			if err != nil {
				t.Fatal(err)
			}
			if got.Session.MaxDurationMS != tc.want {
				t.Fatalf("max_duration_ms=%d want %d", got.Session.MaxDurationMS, tc.want)
			}
		})
	}
}

func TestCreateAndLaunchRefusesArchivedJob(t *testing.T) {
	t.Parallel()
	st, err := storetest.OpenPath(filepath.Join(t.TempDir(), "r.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer st.Close()
	ctx := context.Background()
	idx := func(id, name, kind, owner, archivedAt string) {
		t.Helper()
		if _, err := st.DB().ExecContext(ctx, `INSERT INTO job_index (id, workspace_id, name, path, kind, owner_id, archived_at, updated_at)
			VALUES (?, 'ws', ?, ?, ?, ?, NULLIF(?, ''), '2026-11-18T10:00:00Z')`, id, name, name, kind, owner, archivedAt); err != nil {
			t.Fatal(err)
		}
	}
	const at = "2026-11-18T10:00:00Z"
	idx("agt_live", "live", "agent", "", "")
	idx("agt_old", "old", "agent", "", at)
	idx("jb_own", "live/own", "job", "agt_live", at)
	idx("jb_kid", "old/kid", "job", "agt_old", "")
	idx("jb_ok", "live/ok", "job", "agt_live", "")
	svc := runs.New(st, nil, nil)
	launch := func(id string, reason runs.RunReason) error {
		_, _, err := svc.CreateAndLaunch(ctx, runs.LaunchOpts{
			CreateOpts: runs.CreateOpts{
				WorkspaceID: "ws", JobID: id, JobName: id, Harness: "fake", Reason: reason, WorkingDir: t.TempDir(),
			},
			FakeCommand: []string{"sh", "-c", `echo "$TREBI_RUN_COMPLETE"`},
		})
		return err
	}
	cases := []struct {
		id      string
		reason  runs.RunReason
		refused bool
		msg     string
	}{
		{"jb_own", runs.ReasonManual, true, "Unarchive this job first."},
		{"agt_old", runs.ReasonManual, true, "Unarchive this agent first."},
		{"jb_kid", runs.ReasonManual, true, "Unarchive the agent old first."},
		{"jb_own", runs.ReasonMessage, true, "Unarchive this job first."},
		{"jb_own", runs.ReasonResume, true, "Unarchive this job first."},
		{"jb_own", runs.ReasonRequest, false, ""},
		{"jb_own", runs.ReasonReply, false, ""},
		{"jb_ok", runs.ReasonManual, false, ""},
		{"agt_live", runs.ReasonManual, false, ""},
	}
	for _, c := range cases {
		err := launch(c.id, c.reason)
		if c.refused {
			if !errors.Is(err, runs.ErrJobArchived) || runs.JobArchivedMessage(err) != c.msg {
				t.Errorf("%s/%s: err = %v, msg = %q; want %q", c.id, c.reason, err, runs.JobArchivedMessage(err), c.msg)
			}
			continue
		}
		if err != nil {
			t.Errorf("%s/%s: %v", c.id, c.reason, err)
		}
	}
	svc.SetWorkspaceGate(func(_ context.Context, wsID string) error {
		return fmt.Errorf("%w: %s", runs.ErrWorkspaceHeld, wsID)
	})
	for _, reason := range []runs.RunReason{runs.ReasonManual, runs.ReasonReply} {
		if err := launch("jb_ok", reason); !errors.Is(err, runs.ErrWorkspaceHeld) {
			t.Errorf("%s in a held workspace: %v", reason, err)
		}
	}
}

func TestChannelText(t *testing.T) {
	t.Parallel()
	cases := []struct{ name, in, want string }{
		{"no reply", "TREBI_NO_REPLY", ""},
		{"no reply with text", "Sure.\nTREBI_NO_REPLY", ""},
		{"failure line", "TREBI_RUN_FAILED_r1: x", ""},
		{"failure line after text", "Could not do it.\nTREBI_RUN_FAILED_r1: x", "Could not do it."},
		{"failure mark in a line", "I will end with `TREBI_RUN_FAILED` soon.\nKept.", "Kept."},
		{"sentinel and text", "Answer.\nTREBI_RUN_COMPLETE_r1", "Answer."},
		{"plain text", "  Plain text.\n", "Plain text."},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			if got := runs.ChannelText(tc.in); got != tc.want {
				t.Fatalf("ChannelText(%q) = %q, want %q", tc.in, got, tc.want)
			}
		})
	}
}

type fakeTemplates struct {
	use *runs.TemplateUse
	err error
}

func (f fakeTemplates) TemplateFor(context.Context, string) (*runs.TemplateUse, error) {
	return f.use, f.err
}

func TestLaunchTemplateMissingEnds(t *testing.T) {
	svc, ctx := openRuns(t)
	svc.WithTemplates(fakeTemplates{err: &runs.TemplateError{Code: "template_input_missing", Message: "The agent needs a value for the template input: tone."}})
	run, _, err := svc.CreateAndLaunch(ctx, runs.LaunchOpts{
		CreateOpts: runs.CreateOpts{WorkspaceID: "ws", JobID: "jb_1", JobName: "demo", Harness: "fake", Reason: runs.ReasonManual},
		Prompt:     "go", FakeCommand: []string{"sh", "-c", "true"},
	})
	if err != nil {
		t.Fatal(err)
	}
	if run.Status != runs.StatusFailed || run.EndReason != runs.EndTemplate || run.PaneSession != "" {
		t.Fatalf("status=%s end=%s pane=%q", run.Status, run.EndReason, run.PaneSession)
	}
	tl, _ := svc.Timeline(ctx, run.ID)
	found := false
	for _, ev := range tl.Events {
		found = found || (ev.Kind == "error" && strings.Contains(string(ev.Detail), "template_input_missing"))
	}
	if !found {
		t.Fatalf("no error event in %+v", tl.Events)
	}
}
