package machines

import (
	"context"
	"errors"
	"testing"

	"github.com/trebi-ai/trebi/internal/connectors"
	"github.com/trebi-ai/trebi/internal/skills"
	"github.com/trebi-ai/trebi/internal/storetest"
)

// fakeSkills reads the skills of a table by name.
type fakeSkills map[string]*skills.Skill

func (f fakeSkills) Get(_ context.Context, r skills.Ref, _ bool) (*skills.Skill, error) {
	if s, ok := f[r.Name]; ok {
		return s, nil
	}
	return nil, errors.New("no such skill")
}

// fakeTools answers the tools and the MCP servers from two tables.
type fakeTools struct {
	tools map[string]string
	mcp   map[string]string
}

func (f fakeTools) FindTools(_ context.Context, tools []NeedTool, mcp []NeedMCP) ([]CheckItem, error) {
	var out []CheckItem
	for _, t := range tools {
		if state, ok := f.tools[t.Name]; ok {
			out = append(out, CheckItem{Kind: CheckKindTool, Name: t.Name, State: state, Runs: t.Runs})
		}
	}
	for _, m := range mcp {
		if state, ok := f.mcp[m.Name]; ok {
			out = append(out, CheckItem{Kind: CheckKindMCP, Name: m.Name, State: state, Runs: m.Runs})
		}
	}
	return out, nil
}

func newCheckService(t *testing.T, conns fakeConns) *Service {
	t.Helper()
	st, err := storetest.OpenPath(t.TempDir() + "/trebi.db")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = st.Close() })
	return New(st, fakeAuth{}, fakeLocator{}, conns, nil).WithVersion("v9.9.9")
}

func TestCheckSkills(t *testing.T) {
	t.Parallel()
	svc := newCheckService(t, fakeConns{}).WithSkills(fakeSkills{
		"same":   {Name: "same", Hash: "h1"},
		"other":  {Name: "other", Hash: "h2"},
		"nohash": {Name: "nohash"},
	})
	res, err := svc.Check(t.Context(), CheckRequest{Skills: []NeedSkill{
		{Name: "gone", Hash: "h1", Runs: 3}, {Name: "same", Hash: "h1"}, {Name: "other", Hash: "h1"}, {Name: "nohash", Hash: "h9"},
	}})
	if err != nil {
		t.Fatal(err)
	}
	want := []CheckItem{
		{Kind: CheckKindSkill, Name: "gone", State: CheckMissing, Runs: 3},
		{Kind: CheckKindSkill, Name: "same", State: CheckFound, Version: "h1"},
		{Kind: CheckKindSkill, Name: "other", State: CheckDiffers, Detail: "this machine has its own copy"},
		{Kind: CheckKindSkill, Name: "nohash", State: CheckFound},
	}
	if len(res.Items) != len(want) {
		t.Fatalf("items = %+v", res.Items)
	}
	for i := range want {
		if res.Items[i] != want[i] {
			t.Errorf("item %d = %+v, want %+v", i, res.Items[i], want[i])
		}
	}
	if res.Version != "v9.9.9" {
		t.Errorf("version = %q", res.Version)
	}
}

func TestCheckConnectors(t *testing.T) {
	t.Parallel()
	conns := fakeConns{
		rows: []map[string]any{
			{"id": "con_ready", "slug": "discord", "login": map[string]any{"state": "ready"}},
			{"id": "con_out", "slug": "slack", "login": map[string]any{"state": "auth_required"}},
			{"id": "con_broken", "slug": "imap", "load_error": "bad file"},
		},
		res: map[string]connectors.Resolved{"con_ready": {}, "con_out": {}, "con_broken": {}},
	}
	svc := newCheckService(t, conns)
	res, err := svc.Check(t.Context(), CheckRequest{Connectors: []NeedConnector{
		{Slug: "discord", Runs: 4}, {Slug: "slack"}, {Slug: "imap"}, {Slug: "email", Runs: 1}, {ID: "con_ready"},
	}})
	if err != nil {
		t.Fatal(err)
	}
	want := []CheckItem{
		{Kind: CheckKindConnector, Name: "discord", State: CheckFound, Detail: "con_ready", Runs: 4},
		{Kind: CheckKindConnector, Name: "slack", State: StateLoggedOut, Detail: "con_out"},
		{Kind: CheckKindConnector, Name: "imap", State: StateError},
		{Kind: CheckKindConnector, Name: "email", State: CheckMissing, Runs: 1},
		{Kind: CheckKindConnector, Name: "con_ready", State: CheckFound, Detail: "con_ready"},
	}
	if len(res.Items) != len(want) {
		t.Fatalf("items = %+v", res.Items)
	}
	for i := range want {
		if res.Items[i] != want[i] {
			t.Errorf("item %d = %+v, want %+v", i, res.Items[i], want[i])
		}
	}
}

func TestCheckNoToolFinder(t *testing.T) {
	t.Parallel()
	svc := newCheckService(t, fakeConns{})
	res, err := svc.Check(t.Context(), CheckRequest{
		Tools: []NeedTool{{Name: "jq", Runs: 2}}, MCP: []NeedMCP{{Name: "linear"}}, Skills: []NeedSkill{{Name: "acme"}},
	})
	if err != nil {
		t.Fatal(err)
	}
	for _, it := range res.Items {
		if it.State != StateUnknown {
			t.Errorf("%s %s = %s, want %s", it.Kind, it.Name, it.State, StateUnknown)
		}
	}
	if res.Items[0].Runs != 2 || res.Items[0].Kind != CheckKindTool {
		t.Errorf("first item = %+v", res.Items[0])
	}
}

func TestCheckWithToolFinder(t *testing.T) {
	t.Parallel()
	svc := newCheckService(t, fakeConns{}).WithTools(fakeTools{tools: map[string]string{"jq": CheckFound, "git": CheckCanGet}, mcp: map[string]string{"linear": CheckFound}})
	res, err := svc.Check(t.Context(), CheckRequest{
		Tools: []NeedTool{{Name: "jq", Runs: 2, Source: "brew:jq"}, {Name: "git", Runs: 1}, {Name: "gone"}},
		MCP:   []NeedMCP{{Name: "linear", Runs: 2}, {Name: "nodux"}},
	})
	if err != nil {
		t.Fatal(err)
	}
	want := []CheckItem{
		{Kind: CheckKindTool, Name: "jq", State: CheckFound, Runs: 2},
		{Kind: CheckKindTool, Name: "git", State: CheckCanGet, Runs: 1},
		{Kind: CheckKindMCP, Name: "linear", State: CheckFound, Runs: 2},
	}
	if len(res.Items) != len(want) {
		t.Fatalf("items = %+v", res.Items)
	}
	for i := range want {
		if res.Items[i] != want[i] {
			t.Errorf("item %d = %+v, want %+v", i, res.Items[i], want[i])
		}
	}
}
