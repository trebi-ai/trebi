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
	"github.com/trebi-ai/trebi/internal/store"
)

func TestStrictPathOrder(t *testing.T) {
	t.Parallel()
	sep := string(os.PathListSeparator)
	got := strictPath([]ConnectorAction{
		{Slug: "chat", CheckedDir: "/checked/chat"},
		{Slug: "db", BinDir: "/bin/db"},
	}, ToolView{Dir: "/view", SelfDir: "/self", Floor: "/usr/bin:/bin"})
	want := strings.Join([]string{"/bin/db", "/checked/chat", "/view", "/self", "/usr/bin:/bin"}, sep)
	if got != want {
		t.Fatalf("PATH = %q, want %q", got, want)
	}
	if got := strictPath(nil, ToolView{SelfDir: "/self", Floor: "/usr/bin"}); got != "/self"+sep+"/usr/bin" {
		t.Fatalf("an empty view left a gap: %q", got)
	}
}

func TestStrictPathNoResolverKeepsDaemonPath(t *testing.T) {
	t.Parallel()
	if got := strictPath(nil, ToolView{}); got != os.Getenv("PATH") {
		t.Fatalf("PATH = %q, want the daemon PATH", got)
	}
	env := actionEnv([]ConnectorAction{{Slug: "db", BinDir: "/bin/db"}}, ToolView{})
	if env["PATH"] != "/bin/db"+string(os.PathListSeparator)+os.Getenv("PATH") {
		t.Fatalf("PATH = %q", env["PATH"])
	}
}

func TestActionEnvStrictWithNoActions(t *testing.T) {
	t.Parallel()
	env := actionEnv(nil, ToolView{Dir: "/view", SelfDir: "/self", Floor: "/usr/bin", Env: map[string]string{"AGENT_TOOLBED_READ_ONLY": "1"}})
	if env["PATH"] != "/view:/self:/usr/bin" || env["AGENT_TOOLBED_READ_ONLY"] != "1" {
		t.Fatalf("env = %v", env)
	}
	// A job PATH wins over the strict PATH.
	if got := basePath(env, map[string]string{"PATH": "/job"}); got != "/job" {
		t.Fatalf("base = %q", got)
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
