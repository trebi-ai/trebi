package runs

import (
	"context"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	agentwire "github.com/trebi-ai/agent-wire"
	"github.com/trebi-ai/trebi/internal/skills"
	"github.com/trebi-ai/trebi/internal/store"
)

func TestRunPathOrder(t *testing.T) {
	t.Parallel()
	sep := string(os.PathListSeparator)
	acts := []ConnectorAction{{Slug: "chat", CheckedDir: "/checked/chat"}, {Slug: "db", BinDir: "/bin/db"}}
	cases := []struct {
		name string
		acts []ConnectorAction
		view ToolView
		want []string
	}{
		{"strict", acts, ToolView{Strict: true, Dir: "/view", SelfDir: "/self", Floor: "/usr/bin:/bin", BinDir: "/atb/bin"},
			[]string{"/bin/db", "/checked/chat", "/view", "/self", "/usr/bin:/bin"}},
		{"strict with no view", nil, ToolView{Strict: true, SelfDir: "/self", Floor: "/usr/bin"},
			[]string{"/self", "/usr/bin"}},
		// The user PATH comes before each folder of Trebi.
		{"append", acts, ToolView{Dir: "/view", SelfDir: "/self", Floor: "/home/me/.local/bin:/usr/bin", BinDir: "/atb/bin"},
			[]string{"/bin/db", "/checked/chat", "/home/me/.local/bin:/usr/bin", "/self", "/view", "/atb/bin"}},
		{"append with no needs", nil, ToolView{SelfDir: "/self", Floor: "/home/me/.local/bin", BinDir: "/atb/bin"},
			[]string{"/home/me/.local/bin", "/self", "/atb/bin"}},
		{"append with no floor", nil, ToolView{BinDir: "/atb/bin"}, []string{os.Getenv("PATH"), "/atb/bin"}},
		{"no resolver", []ConnectorAction{{Slug: "db", BinDir: "/bin/db"}}, ToolView{}, []string{"/bin/db", os.Getenv("PATH")}},
	}
	for _, c := range cases {
		if got, want := runPath(c.acts, c.view), strings.Join(c.want, sep); got != want {
			t.Errorf("%s: PATH = %q, want %q", c.name, got, want)
		}
	}
}

func TestActionEnvModes(t *testing.T) {
	t.Parallel()
	strict := actionEnv(nil, ToolView{Strict: true, Dir: "/view", SelfDir: "/self", Floor: "/usr/bin",
		Env: map[string]string{"TOOLBED_HOME": "/atb", "TOOLBED_READ_ONLY": "1"}})
	if strict["PATH"] != "/view:/self:/usr/bin" || strict["TOOLBED_READ_ONLY"] != "1" {
		t.Fatalf("strict env = %v", strict)
	}
	app := actionEnv([]ConnectorAction{{Slug: "db", BinDir: "/bin/db"}}, ToolView{Dir: "/view", Floor: "/home/me/bin:/usr/bin",
		BinDir: "/atb/bin", Env: map[string]string{"TOOLBED_HOME": "/atb"}})
	if app["PATH"] != "/bin/db:/home/me/bin:/usr/bin:/view:/atb/bin" || app["TOOLBED_HOME"] != "/atb" {
		t.Fatalf("append env = %v", app)
	}
	if _, ok := app["TOOLBED_READ_ONLY"]; ok {
		t.Fatal("append mode is read-only")
	}
	// A job PATH wins over the run PATH.
	if got := basePath(strict, map[string]string{"PATH": "/job"}); got != "/job" {
		t.Fatalf("base = %q", got)
	}
}

func TestHarnessProgram(t *testing.T) {
	t.Parallel()
	mine, other, spaced := t.TempDir(), t.TempDir(), filepath.Join(t.TempDir(), "my tools")
	for _, f := range []struct {
		dir, name string
		mode      os.FileMode
	}{{mine, "codex", 0o755}, {other, "codex", 0o755}, {other, "notes", 0o644}, {spaced, "grok", 0o755}} {
		if err := os.MkdirAll(f.dir, 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(filepath.Join(f.dir, f.name), []byte("#!/bin/sh\n"), f.mode); err != nil {
			t.Fatal(err)
		}
	}
	strict := "/nowhere:/usr/bin"
	cases := []struct{ name, got, want string }{
		{"strict run, daemon PATH", harnessProgram("codex", strict, mine), filepath.Join(mine, "codex")},
		{"run PATH first", harnessProgram("codex", other, mine), filepath.Join(other, "codex")},
		{"not a program", harnessProgram("notes", other), "notes"},
		{"not found", harnessProgram("opencode", strict, mine), "opencode"},
		{"full path", harnessProgram("/opt/codex", mine), "/opt/codex"},
		{"pane", withHarnessPath("codex --model x", strict, mine), filepath.Join(mine, "codex") + " --model x"},
		{"pane quote", withHarnessPath("grok", strict, spaced), shellQuote(filepath.Join(spaced, "grok"))},
		{"pane not found", withHarnessPath("opencode --x", strict), "opencode --x"},
	}
	for _, c := range cases {
		if c.got != c.want {
			t.Errorf("%s: %q, want %q", c.name, c.got, c.want)
		}
	}
}

func TestNotFoundCommand(t *testing.T) {
	t.Parallel()
	cases := []struct {
		out, want string
		ok        bool
	}{
		{"zsh: command not found: ffmpeg", "ffmpeg", true},
		{"some output\nbash: himalaya: command not found\n", "himalaya", true},
		{"sh: 1: jq: not found", "jq", true},
		{"/bin/sh: line 1: rg: not found", "rg", true},
		{"/bin/bash: line 3: gh: command not found", "gh", true},
		{"error: file not found", "", false},
		{"ls: cannot access 'x': No such file or directory", "", false},
	}
	for _, c := range cases {
		got, ok := notFoundCommand(c.out)
		if got != c.want || ok != c.ok {
			t.Errorf("notFoundCommand(%q) = %q %v, want %q %v", c.out, got, ok, c.want, c.ok)
		}
	}
}

type noter struct {
	mu   sync.Mutex
	cmds []string
}

func (n *noter) NoteMissing(_ context.Context, _, cmd string) {
	n.mu.Lock()
	defer n.mu.Unlock()
	n.cmds = append(n.cmds, cmd)
}

func (n *noter) ResolveTools(context.Context, ToolNeeds) (ToolView, error) { return ToolView{}, nil }

func TestCLIToolEventNotesMissing(t *testing.T) {
	t.Parallel()
	svc, run := toolsSvc(t)
	n := &noter{}
	svc.WithTools(n)
	exec := agentwire.Event{Type: agentwire.EventTool, Tool: &agentwire.ToolEvent{
		Name: "Bash", Status: "completed", Kind: agentwire.ToolExec, Output: "zsh: command not found: ffmpeg",
	}}
	svc.addCLIToolEvent(t.Context(), run.ID, exec, nil)
	read := agentwire.Event{Type: agentwire.EventTool, Tool: &agentwire.ToolEvent{
		Name: "Read", Status: "completed", Kind: agentwire.ToolRead, Output: "zsh: command not found: ffmpeg",
	}}
	svc.addCLIToolEvent(t.Context(), run.ID, read, nil)
	// A tool that the workspace lists is not a new tool.
	svc.addCLIToolEvent(t.Context(), run.ID, exec, []string{"ffmpeg"})
	if strings.Join(n.cmds, ",") != "ffmpeg" {
		t.Fatalf("noted %v", n.cmds)
	}
}

func TestRunGetsSkillsOfNeededTools(t *testing.T) {
	opts := LaunchOpts{
		Tools: ToolView{Skills: []ToolSkill{{Name: "slack-cli", Dir: "/cache/skills/slack-cli"}}},
		Skills: []skills.Resolved{{
			Skill: skills.Skill{Ref: "global/deploy", Name: "deploy", Scope: skills.ScopeGlobal, Path: "/h/skills/deploy"},
			Used:  true,
		}},
	}
	got := requestSkills(opts)
	byName := map[string]string{}
	for _, sk := range got {
		byName[sk.Name] = sk.Dir
	}
	if len(got) != 2 || byName["slack-cli"] != "/cache/skills/slack-cli" || byName["deploy"] != "/h/skills/deploy" {
		t.Fatalf("request skills = %+v", got)
	}
}

func TestRecordToolsFillsRun(t *testing.T) {
	t.Parallel()
	svc, run := toolsSvc(t)
	svc.recordTools(t.Context(), run.ID, ToolView{})
	if got, _ := svc.Get(t.Context(), run.ID); got.Tools != nil {
		t.Fatalf("a launch with no resolver has tools: %+v", got.Tools)
	}
	svc.recordTools(t.Context(), run.ID, ToolView{Floor: "/usr/bin", Needs: []string{"gh", "himalaya"},
		Mismatches: []ToolMismatch{{Tool: "himalaya", Here: "3.0.0", Lock: "1.2.0"}}})
	got, err := svc.Get(t.Context(), run.ID)
	if err != nil {
		t.Fatal(err)
	}
	if got.Tools == nil || strings.Join(got.Tools.Needs, ",") != "gh,himalaya" || got.Tools.Mismatches[0].Here != "3.0.0" {
		t.Fatalf("tools = %+v", got.Tools)
	}
}

func TestValidEndReasonTools(t *testing.T) {
	t.Parallel()
	for _, r := range []EndReason{EndToolsMissing, EndTool, EndToolDeclined} {
		if !ValidEndReason(string(r)) {
			t.Errorf("%s is not a valid end reason", r)
		}
	}
}

func TestChaptersToolMismatch(t *testing.T) {
	t.Parallel()
	base := time.Date(2026, 1, 1, 10, 0, 0, 0, time.UTC)
	in := chapterFixture(base)
	in.Timeline.Events = []TimelinePoint{{Kind: "tools", At: base.Add(time.Second),
		Detail: []byte(`{"needs":["himalaya"],"mismatches":[{"tool":"himalaya","here":"3.0.0","lock":"1.2.0"}]}`)}}
	got := BuildChapters(in)
	var line *Chapter
	for i, c := range got.Chapters {
		if c.Event == MilestoneTools {
			line = &got.Chapters[i]
		}
	}
	if line == nil || line.Detail != "himalaya 3.0.0 on this machine; the other machines use 1.2.0" {
		t.Fatalf("chapters = %+v", got.Chapters)
	}
}

func TestChaptersNoToolLineWhenMatched(t *testing.T) {
	t.Parallel()
	base := time.Date(2026, 1, 1, 10, 0, 0, 0, time.UTC)
	in := chapterFixture(base)
	in.Timeline.Events = []TimelinePoint{{Kind: "tools", At: base.Add(time.Second), Detail: []byte(`{"needs":["gh"]}`)}}
	for _, c := range BuildChapters(in).Chapters {
		if c.Event == MilestoneTools {
			t.Fatalf("a matched launch has a tools line: %+v", c)
		}
	}
}

func toolsSvc(t *testing.T) (*Service, *Run) {
	t.Helper()
	st, err := store.OpenPath(filepath.Join(t.TempDir(), "t.db"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = st.Close() })
	svc := New(st, nil, nil)
	run, err := svc.Create(t.Context(), CreateOpts{WorkspaceID: "ws1", JobID: "demo", JobName: "demo", Harness: "claude"})
	if err != nil {
		t.Fatal(err)
	}
	return svc, run
}
