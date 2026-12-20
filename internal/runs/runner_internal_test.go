package runs

import (
	"context"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/trebi-ai/trebi/internal/agentcli"
	"github.com/trebi-ai/trebi/internal/config"
	"github.com/trebi-ai/trebi/internal/home"
	"github.com/trebi-ai/trebi/internal/memory"
	"github.com/trebi-ai/trebi/internal/secrets"
	"github.com/trebi-ai/trebi/internal/storetest"
	"github.com/trebi-ai/trebi/internal/waittest"
)

func TestMemoryIssues(t *testing.T) {
	t.Parallel()
	missing := memory.Issue{Code: "missing_section", Line: 8, Msg: `missing section "## Lessons"`}
	noteIssue := memory.Issue{Code: noNote, Msg: "wrote no note."}
	cases := []struct {
		name   string
		in     memoryIssues
		broken bool
		detail string
	}{
		{"no note only", memoryIssues{noteIssue}, false, ""},
		{"damage and no note", memoryIssues{missing, noteIssue}, true, `Line 8: missing section '## Lessons'.`},
		{"no line", memoryIssues{{Code: "missing", Msg: "file is missing."}}, true, "file is missing."},
		{"two issues", memoryIssues{missing, {Code: "too_large", Msg: "too large"}}, true, `Line 8: missing section '## Lessons'. too large.`},
	}
	for _, tc := range cases {
		if got := tc.in.broken(); got != tc.broken {
			t.Errorf("%s: broken = %v", tc.name, got)
		}
		if got := tc.in.detail(); got != tc.detail {
			t.Errorf("%s: detail = %q, want %q", tc.name, got, tc.detail)
		}
	}
	// A note issue has no file prefix, and alone it asks for a note.
	if got := (memoryIssues{noteIssue}).lines(); len(got) != 1 || got[0] != noteIssue.Msg {
		t.Errorf("note lines = %q", got)
	}
	if got := (memoryIssues{noteIssue}).fix("end."); got != noteFixAsk+"end." || !IsMemoryFix(got) {
		t.Errorf("note fix = %q", got)
	}
	if got := (memoryIssues{missing, noteIssue}).fix("end."); !strings.Contains(got, "MEMORY.md:8") || !strings.HasSuffix(got, memoryFixAsk+"end.") {
		t.Errorf("mixed fix = %q", got)
	}
}

// TestPreparePlanAppliesModelEffort covers the launch seam: a model/effort
// pair appends the tool's flags on launch and never on resume.
func TestPreparePlanAppliesModelEffort(t *testing.T) {
	tool, ok := agentcli.ByName("claude")
	if !ok {
		t.Fatal("claude tool missing")
	}
	opts := LaunchOpts{CreateOpts: CreateOpts{Model: "sonnet"}, Effort: "high"}
	plan, err := preparePlan(tool, "claude", &opts)
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(plan.Command, "--model sonnet") ||
		!strings.Contains(plan.Command, "--effort high") {
		t.Fatalf("launch command: %q", plan.Command)
	}

	resume := LaunchOpts{CreateOpts: CreateOpts{Model: "sonnet"}, ResumeSessionID: "uuid-1", Effort: "high"}
	plan, err = preparePlan(tool, "claude", &resume)
	if err != nil {
		t.Fatal(err)
	}
	if strings.Contains(plan.Command, "--model") || strings.Contains(plan.Command, "--effort") {
		t.Fatalf("resume must keep the session defaults: %q", plan.Command)
	}
}

// TestApplyResumePlanSession keeps the harness session of a resume.
func TestApplyResumePlanSession(t *testing.T) {
	opts := LaunchOpts{ResumeSessionID: "uuid-session-1"}
	opts.applyResumePlan(&agentcli.LaunchPlan{})
	if opts.SessionID != "uuid-session-1" || opts.PreviousRunID != "" {
		t.Fatalf("session_id=%q previous_run_id=%q", opts.SessionID, opts.PreviousRunID)
	}
	if opts.Reason != ReasonResume {
		t.Fatalf("reason=%q", opts.Reason)
	}
}

// TestHarnessSessionIDCodexPane: a codex pane run resumes the id in its
// rollout file name, not the trebi id.
func TestHarnessSessionIDCodexPane(t *testing.T) {
	home.SetBase(t.TempDir())
	t.Cleanup(func() { home.SetBase("") })
	t.Setenv("HOME", t.TempDir())
	codex := t.TempDir()
	t.Setenv("CODEX_HOME", codex)
	work := t.TempDir()
	started := time.Now().UTC()
	const id = "0199a1b2-c3d4-7e5f-8a9b-0c1d2e3f4a5b"
	day := filepath.Join(codex, "sessions", started.Format("2006"), started.Format("01"), started.Format("02"))
	if err := os.MkdirAll(day, 0o755); err != nil {
		t.Fatal(err)
	}
	meta := fmt.Sprintf(`{"type":"session_meta","payload":{"timestamp":%q,"id":%q,"cwd":%q}}`+"\n", started.Add(time.Second).Format(time.RFC3339Nano), id, work)
	if err := os.WriteFile(filepath.Join(day, "rollout-"+started.Format("2006-01-02T15-04-05")+"-"+id+".jsonl"), []byte(meta), 0o600); err != nil {
		t.Fatal(err)
	}
	run := Run{Harness: agentcli.Codex, Runtime: "tui", SessionID: "trebi-uuid", WorkingDir: work, StartedAt: started}
	if got := run.harnessSessionID(); got != id {
		t.Fatalf("pane id %q, want %q", got, id)
	}
	run.Runtime = "cli"
	if got := run.harnessSessionID(); got != "trebi-uuid" {
		t.Fatalf("cli id %q, want the stored id", got)
	}
}

// TestHarnessVariantLaunch covers the program and the env of a run on a
// variant: the program is the base, a missing secret stays out, and a
// service variant gets the expanded key of its service.
func TestHarnessVariantLaunch(t *testing.T) {
	home.SetBase(t.TempDir())
	t.Cleanup(func() { home.SetBase("") })
	t.Setenv("HOME", t.TempDir())
	cfg, err := config.Load()
	if err != nil {
		t.Fatal(err)
	}
	cfg.Tools.SetPin("claude-zai", &config.ToolPin{Base: "claude", Env: map[string]string{
		"ANTHROPIC_BASE_URL":   "https://api.z.ai/api/anthropic",
		"ANTHROPIC_AUTH_TOKEN": "secret:harness.claude-zai.ANTHROPIC_AUTH_TOKEN",
	}})
	if err := cfg.Save(); err != nil {
		t.Fatal(err)
	}
	for _, tc := range []struct {
		opts LaunchOpts
		want string
	}{
		{LaunchOpts{CreateOpts: CreateOpts{Harness: "claude-zai"}}, "claude"},
		{LaunchOpts{CreateOpts: CreateOpts{Harness: "codex"}}, "codex"},
		{LaunchOpts{CreateOpts: CreateOpts{Harness: "claude-zai"}, Command: "claude --x"}, "claude --x"},
	} {
		if got := tc.opts.harnessCommand(); got != tc.want {
			t.Fatalf("%+v: %q want %q", tc.opts, got, tc.want)
		}
	}
	env := harnessEnvUnder(cfg, "claude-zai", map[string]string{"ANTHROPIC_BASE_URL": "https://job.example"})
	if env["ANTHROPIC_BASE_URL"] != "https://job.example" {
		t.Fatalf("the job env wins: %v", env)
	}
	const ref = "secret:harness.claude-zai.ANTHROPIC_AUTH_TOKEN"
	if env["ANTHROPIC_AUTH_TOKEN"] != ref {
		t.Fatalf("the reference stays as written: %v", env)
	}
	if env := harnessEnvUnder(cfg, "claude-zai", nil); env["ANTHROPIC_AUTH_TOKEN"] != ref {
		t.Fatalf("no job env: %v", env)
	}

	// A run of a codex service variant runs codex and gets the key of its
	// service: the reference in the env expands into the secret env of the
	// run.
	on := true
	const serviceRef = "secret:harness.codex-zai.CODEX_SERVICE_KEY"
	cfg.Tools.SetPin("codex-zai", &config.ToolPin{
		Base: agentcli.Codex, Enabled: &on,
		Service: &config.HarnessService{ID: "ZAI", Label: "Z.ai", Address: "https://api.z.ai/api/v1", Model: "glm-5.4"},
		Env:     map[string]string{"CODEX_SERVICE_KEY": serviceRef},
	})
	if err := cfg.Save(); err != nil {
		t.Fatal(err)
	}
	opts := LaunchOpts{CreateOpts: CreateOpts{Harness: "codex-zai"}}
	if got := opts.harnessCommand(); got != agentcli.Codex {
		t.Fatalf("a codex variant runs %q", got)
	}
	opts.Env = harnessEnvUnder(cfg, "codex-zai", nil)
	if opts.Env["CODEX_SERVICE_KEY"] != serviceRef {
		t.Fatal("the env does not hold the reference of the service key as written")
	}
	st, err := storetest.OpenPath(filepath.Join(t.TempDir(), "t.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer st.Close()
	svc := New(st, nil, nil).WithSecrets(valueExpander{value: "service-value-12345"})
	if err := svc.resolveSecrets(t.Context(), &opts); err != nil {
		t.Fatal(err)
	}
	if opts.SecretEnv["CODEX_SERVICE_KEY"] != "service-value-12345" {
		t.Fatal("the run did not get the key of the service")
	}
	if opts.SecretValues["harness.codex-zai.CODEX_SERVICE_KEY"] != secrets.Secret("service-value-12345") {
		t.Fatal("the key of the service is not held for redaction")
	}
}

func TestAddEventRedacts(t *testing.T) {
	st, err := storetest.OpenPath(filepath.Join(t.TempDir(), "t.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer st.Close()
	svc := New(st, nil, nil)
	svc.holdRunSecrets("r1", map[string]secrets.Secret{"TOK": "tool-value-12345"})
	svc.AddEvent(context.Background(), "r1", "tool", "wire", map[string]string{
		"output": "token=tool-value-12345 and tool-value-12345",
	})
	var detail string
	if err := st.DB().QueryRow(`SELECT detail_json FROM run_events WHERE run_id='r1'`).Scan(&detail); err != nil {
		t.Fatal(err)
	}
	want := `{"output":"token=‹secret:TOK› and ‹secret:TOK›"}`
	if detail != want {
		t.Fatalf("detail %q, want %q", detail, want)
	}
}

func TestClipRedactsBeforeCut(t *testing.T) {
	st, err := storetest.OpenPath(filepath.Join(t.TempDir(), "t.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer st.Close()
	svc := New(st, nil, nil)
	svc.holdRunSecrets("r1", map[string]secrets.Secret{"TOK": "tool-value-12345"})
	// A cut at 10 bytes would leave "tool-value" of the value.
	if got := svc.clip("r1", "x tool-value-12345", 10); strings.Contains(got, "tool-v") {
		t.Fatalf("clip %q", got)
	}
}

type valueExpander struct{ value string }

func (v valueExpander) Expand(_ context.Context, env map[string]string, _ secrets.Use) (secrets.Expanded, error) {
	out := secrets.Expanded{Env: map[string]string{}, Used: map[string]secrets.Secret{}}
	for k, ref := range env {
		if name, ok := secrets.RefName(ref); ok {
			out.Used[name] = secrets.Secret(v.value)
			out.Env[k] = v.value
		}
	}
	return out, nil
}

func TestRedactorOutlivesTurnThenDrops(t *testing.T) {
	st, err := storetest.OpenPath(filepath.Join(t.TempDir(), "t.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer st.Close()
	svc := New(st, nil, nil)
	svc.redactGrace = waittest.D(300 * time.Millisecond)
	used := map[string]secrets.Secret{"TOK": "grace-value-12345"}
	svc.holdRunSecrets("r1", used)
	svc.releaseRunSecrets("r1")
	if got := svc.Redactor("r1").String("grace-value-12345"); got != "‹secret:TOK›" {
		t.Fatalf("a late read after the turn end: %q", got)
	}
	// A new turn takes the set back before the grace ends.
	svc.holdRunSecrets("r1", used)
	time.Sleep(svc.redactGrace + waittest.D(100*time.Millisecond))
	if svc.Redactor("r1") == nil {
		t.Fatal("the release of an earlier turn dropped the set of the new turn")
	}
	svc.releaseRunSecrets("r1")
	waittest.Until(t, "the grace drops the set", func() bool { return svc.Redactor("r1") == nil })
}

func TestFailedLaunchReleasesSecrets(t *testing.T) {
	st, err := storetest.OpenPath(filepath.Join(t.TempDir(), "t.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer st.Close()
	svc := New(st, nil, nil)
	svc.redactGrace = waittest.D(50 * time.Millisecond)
	svc.WithSecrets(valueExpander{value: "launch-value-12345"})
	_, _, err = svc.CreateAndLaunch(context.Background(), LaunchOpts{
		CreateOpts: CreateOpts{
			ID: "01FAILEDLAUNCH00000000000001", WorkspaceID: "ws", JobID: "demo", JobName: "demo",
			Harness: "fake", Reason: ReasonManual, WorkingDir: t.TempDir(),
		},
		Prompt:      "go",
		Env:         map[string]string{"TOKEN": "secret:tok"},
		FakeCommand: []string{filepath.Join(t.TempDir(), "missing")},
	})
	if err == nil {
		t.Fatal("the launch must fail")
	}
	waittest.Until(t, "the failed launch drops its set", func() bool {
		return svc.Redactor("01FAILEDLAUNCH00000000000001") == nil
	})
}

// TestCLIExtraArgsResume: the resume plan of a pane gives no resume
// subcommand, session id, or resume flag to the wire.
func TestCLIExtraArgsResume(t *testing.T) {
	const id = "01a26530-a547-7980-be0c-8285e3e0209c"
	for _, tc := range []struct{ tool, command, want string }{
		{agentcli.Codex, "codex -c allow_login_shell=false", "-c allow_login_shell=false -c check_for_update_on_startup=false"},
		{agentcli.Claude, "claude --settings /s.json", "--settings /s.json"},
		{agentcli.Gemini, "gemini --yolo", "--yolo"},
		{agentcli.Cursor, "cursor-agent --force", "--force --trust"},
	} {
		t.Run(tc.tool, func(t *testing.T) {
			tool, ok := agentcli.ByName(tc.tool)
			if !ok {
				t.Fatalf("no tool %q", tc.tool)
			}
			plan, err := tool.PrepareResume(tc.command, id)
			if err != nil {
				t.Fatal(err)
			}
			_, extra := cliExtraArgs(tool.Name(), plan.Command)
			extra = dropResumeArgs(tool.Name(), extra, plan.SessionID)
			if got := strings.Join(extra, " "); got != tc.want {
				t.Fatalf("plan %q gave %q, want %q", plan.Command, got, tc.want)
			}
		})
	}
}
