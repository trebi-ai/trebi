package runs

import (
	"context"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"

	agentwire "github.com/trebi-ai/agent-wire"

	"github.com/trebi-ai/trebi/internal/skills"
	"github.com/trebi-ai/trebi/internal/storetest"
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

// TestRequestSkillsWithApp proves that the skill of an app is a session skill of the run, that a connector skill of the same name wins, and that the app skill wins over a skill of the index.
func TestRequestSkillsWithApp(t *testing.T) {
	t.Parallel()
	app := ConnectorAction{ID: "app:designs", App: true, Skill: "designs", SkillDir: "/apps/art_1/v1/skill"}
	connector := ConnectorAction{ID: "con_1", Skill: "designs", SkillDir: "/connectors/designs/skill"}
	index := []skills.Resolved{{Skill: skills.Skill{Ref: "global/designs", Name: "designs", Scope: skills.ScopeGlobal, Path: "/h/skills/designs"}, Used: true}}
	for _, c := range []struct {
		name    string
		actions []ConnectorAction
		skills  []skills.Resolved
		want    string
	}{
		{"the skill of an app", []ConnectorAction{app}, nil, app.SkillDir},
		{"a connector skill of the same name wins", []ConnectorAction{connector, app}, nil, connector.SkillDir},
		{"the app skill wins over a skill of the index", []ConnectorAction{app}, index, app.SkillDir},
	} {
		got := requestSkills(LaunchOpts{Actions: c.actions, Skills: c.skills})
		if len(got) != 1 || got[0].Name != "designs" || got[0].Dir != c.want {
			t.Errorf("%s: the session skills = %+v, want designs in %s", c.name, got, c.want)
		}
	}
}

func toolsSvc(t *testing.T) (*Service, *Run) {
	t.Helper()
	st, err := storetest.OpenPath(filepath.Join(t.TempDir(), "t.db"))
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

type fixedItems RunItems

func (f fixedItems) ForRun(context.Context, string) (RunItems, error) { return RunItems(f), nil }

// A pane of Grok takes no server, so the run leaves it out and still starts.
func TestPaneItemsUnsupported(t *testing.T) {
	svc := New(nil, nil, nil).WithItems(fixedItems{MCP: []ToolMCP{{Tool: "my docs", ItemID: "mcp_1", Server: agentwire.MCPServer{Name: "my_docs", URL: "http://docs/mcp"}}}})
	for harness, left := range map[string]int{"grok": 1, "claude": 0} {
		opts := LaunchOpts{CreateOpts: CreateOpts{Harness: harness, Runtime: "tui"}}
		svc.resolveItems(t.Context(), &opts)
		if len(opts.Tools.LeftOut) != left || len(opts.Tools.MCP) != 1-left {
			t.Errorf("%s: %+v", harness, opts.Tools)
		}
		if want := (LeftOut{ID: "mcp_1", Kind: "mcp", Name: "my docs", Reason: LeftOutUnsupported}); left == 1 && opts.Tools.LeftOut[0] != want {
			t.Errorf("%s: left out = %+v, want %+v", harness, opts.Tools.LeftOut[0], want)
		}
	}
}
