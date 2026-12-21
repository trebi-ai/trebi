package runs

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"maps"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"testing"
	"time"

	agentwire "github.com/trebi-ai/agent-wire"
	"github.com/trebi-ai/agent-wire/sessionuse"
	"github.com/trebi-ai/trebi/internal/agentcli"
	"github.com/trebi-ai/trebi/internal/home"
	"github.com/trebi-ai/trebi/internal/skills"
	"github.com/trebi-ai/trebi/internal/store"
)

// useAt is the time of the first use in a report of a test.
var useAt = time.Date(2026, 12, 20, 10, 0, 0, 0, time.UTC)

// fakeClassifier is a tool resolver that names the tool of some commands.
type fakeClassifier struct {
	tools map[string]CommandTool
	err   error
	calls []string // the commands of the last call
}

func (c *fakeClassifier) ResolveTools(context.Context, ToolNeeds) (ToolView, error) {
	return ToolView{}, nil
}

func (c *fakeClassifier) ClassifyCommands(_ context.Context, _ ToolNeeds, cmds []string) (map[string]CommandTool, error) {
	c.calls = slices.Clone(cmds)
	if c.err != nil {
		return nil, c.err
	}
	out := map[string]CommandTool{}
	for _, n := range cmds {
		if ct, ok := c.tools[n]; ok {
			out[n] = ct
		}
	}
	return out, nil
}

func TestRecordGivenStoresTheLaunchSet(t *testing.T) {
	t.Parallel()
	svc, run := toolsSvc(t)
	ctx := t.Context()
	opts := LaunchOpts{
		// designs is a global skill. The skill of the same name of the job
		// replaces it, so the launch does not give it.
		Skills: []skills.Resolved{
			{Skill: skills.Skill{Ref: "global/deploy", Name: "deploy", Scope: skills.ScopeGlobal, Path: "/h/skills/deploy",
				Requires: []skills.SkillRequirement{{Name: "kubectl", Kind: "bin"}, {Name: "KUBECONFIG", Kind: "env"}}}, Used: true},
			{Skill: skills.Skill{Ref: "global/designs", Name: "designs", Scope: skills.ScopeGlobal, Path: "/h/skills/designs"}, OverwrittenBy: "job/designs"},
		},
		Actions: []ConnectorAction{{
			ID: "con_slack", Slug: "slack", Title: "Slack", MCP: &agentwire.MCPServer{Name: "slack"},
			BinDir: "/h/connectors/con_slack/bin", Skill: "slack", SkillDir: "/h/connectors/con_slack/skill", Commands: []string{"slack-cli"},
		}},
		Tools: ToolView{Needs: []string{"gh"}, MCP: []ToolMCP{{Tool: "linear", Server: agentwire.MCPServer{Name: "linear"}}}},
	}
	svc.recordGiven(ctx, run.ID, run.TurnCount, opts)
	rows := storedResources(t, svc, run.ID)
	if len(rows) != 5 {
		t.Fatalf("rows = %v, want 2 skills, 1 connector, and 2 tools of launch:1", keysOf(rows))
	}
	const launch = "launch:1 "
	skill := rows[launch+"skill deploy"]
	if !skill.given || skill.calls != 0 || skill.firstAt != "" || skill.detail.Ref != "global/deploy" || skill.detail.Scope != skills.ScopeGlobal ||
		skill.detail.Source != SkillSourceTrebi || skill.detail.Path != "/h/skills/deploy" || skill.detail.Tool != "kubectl" {
		t.Fatalf("the Trebi skill: %+v", skill)
	}
	connSkill := rows[launch+"skill slack"]
	if !connSkill.given || connSkill.detail.Source != SkillSourceConnector || connSkill.detail.Connector != "con_slack" ||
		connSkill.detail.Path != "/h/connectors/con_slack/skill" {
		t.Fatalf("the connector skill: %+v", connSkill)
	}
	if _, ok := rows[launch+"skill designs"]; ok {
		t.Fatal("the launch gives the skill that the skill of the job replaces")
	}
	conn := rows[launch+"connector con_slack"]
	if !conn.given || conn.detail.ID != "con_slack" || conn.detail.Slug != "slack" || conn.detail.Title != "Slack" || conn.detail.MCPServer != "slack" ||
		conn.detail.BinDir != "/h/connectors/con_slack/bin" || len(conn.detail.Commands) != 1 || conn.detail.Commands[0] != (CommandCount{Name: "slack-cli"}) {
		t.Fatalf("the connector: %+v", conn)
	}
	need, mcp := rows[launch+"tool gh"], rows[launch+"tool linear"]
	if !need.given || need.coverage != CoverageWorkspace || need.detail.MCPServer != "" {
		t.Fatalf("the tool need: %+v", need)
	}
	if !mcp.given || mcp.detail.MCPServer != "linear" || mcp.coverage != "" {
		t.Fatalf("the tool with an MCP server: %+v", mcp)
	}
	var raw string
	if err := svc.st.DB().QueryRow(`SELECT detail_json FROM run_resources WHERE run_id = ? AND part = 'launch:1' AND kind = 'connector'`,
		run.ID).Scan(&raw); err != nil {
		t.Fatal(err)
	}
	if want := `{"id":"con_slack","slug":"slack","title":"Slack","mcp_server":"slack","commands":[{"name":"slack-cli","count":0}],"bin_dir":"/h/connectors/con_slack/bin"}`; raw != want {
		t.Fatalf("detail_json of the connector = %s, want %s", raw, want)
	}
	if err := svc.st.DB().QueryRow(`SELECT detail_json FROM run_resources WHERE run_id = ? AND part = 'launch:1' AND kind = 'tool' AND name = 'gh'`,
		run.ID).Scan(&raw); err != nil {
		t.Fatal(err)
	}
	if raw != "{}" {
		t.Fatalf("detail_json of a tool need = %s, want {}", raw)
	}

	// A tool of the set that brings an MCP server is one row with its need.
	// A second write of the turn replaces the rows of the turn.
	opts.Tools = ToolView{Needs: []string{"linear"}, MCP: []ToolMCP{{Tool: "linear", Server: agentwire.MCPServer{Name: "linear"}}}}
	svc.recordGiven(ctx, run.ID, run.TurnCount, opts)
	rows = storedResources(t, svc, run.ID)
	if len(rows) != 4 {
		t.Fatalf("rows = %v, want 4", keysOf(rows))
	}
	if both := rows[launch+"tool linear"]; !both.given || both.coverage != CoverageWorkspace || both.detail.MCPServer != "linear" {
		t.Fatalf("the tool that is a need and has an MCP server: %+v", both)
	}
}

func TestResourcesMergesParts(t *testing.T) {
	t.Parallel()
	svc, run := toolsSvc(t)
	svc.recordGiven(t.Context(), run.ID, 1, LaunchOpts{
		Skills:  []skills.Resolved{{Skill: skills.Skill{Ref: "global/deploy", Name: "deploy", Scope: skills.ScopeGlobal, Path: "/h/skills/deploy"}, Used: true}},
		Actions: []ConnectorAction{{ID: "con_1", Slug: "plane", Title: "Plane", MCP: &agentwire.MCPServer{Name: "plane"}}},
		Tools:   ToolView{Needs: []string{"jq"}},
	})
	addResources(t, svc, run.ID,
		resourceRow{part: "session:a", kind: ResourceSkill, name: "deploy", calls: 2, how: HowSkillTool, firstAt: "2026-12-20T10:00:02Z"},
		resourceRow{part: "session:b", kind: ResourceSkill, name: "deploy", calls: 2, how: HowSkillRead, exact: true, firstAt: "2026-12-20T09:00:01Z"},
		resourceRow{part: "session:a", kind: ResourceConnector, name: "con_1", calls: 2, how: HowMCP, exact: true, firstAt: "2026-12-20T10:00:02Z",
			detail: resourceDetail{MCPTools: []NameCount{{Name: "issue.get", Count: 2}}}},
		resourceRow{part: "session:b", kind: ResourceConnector, name: "con_1", calls: 3, how: HowMCP, firstAt: "2026-12-20T10:00:03Z",
			detail: resourceDetail{MCPTools: []NameCount{{Name: "issue.get", Count: 1}, {Name: "issue.edit", Count: 2}}}},
		resourceRow{part: "trebi:send", kind: ResourceConnector, name: "plane", calls: 1, how: HowTrebi, exact: true, firstAt: "2026-12-20T11:00:00Z"},
		resourceRow{part: "session:a", kind: ResourceTool, name: "jq", calls: 1, how: HowCommand, exact: true, firstAt: "2026-12-20T10:00:02Z"},
		resourceRow{part: "session:b", kind: ResourceTool, name: "jq", calls: 4, how: HowCommand, firstAt: "2026-12-20T10:00:03Z",
			detail: resourceDetail{Commands: []CommandCount{{Name: "jq", Path: "/bin/jq", Count: 4}}}},
	)
	got, err := svc.Resources(t.Context(), run.ID)
	if err != nil {
		t.Fatal(err)
	}
	if got.RunID != run.ID || got.Live || got.Complete || got.Partial || len(got.Skills) != 1 || len(got.Connectors) != 1 || len(got.Tools) != 1 {
		t.Fatalf("resources = %+v", got)
	}
	skill := got.Skills[0]
	if !skill.Given || !skill.Used || skill.Count != 4 || skill.How != HowSkillTool || skill.Exact || skill.Ref != "global/deploy" ||
		skill.Source != SkillSourceTrebi || !skill.FirstAt.Equal(store.ParseTS("2026-12-20T09:00:01Z")) {
		t.Fatalf("the skill of the parts: %+v", skill)
	}
	conn := got.Connectors[0]
	if conn.Name != "con_1" || !conn.Given || !conn.Used || conn.Count != 6 || conn.Slug != "plane" || conn.Title != "Plane" || conn.MCPServer != "plane" ||
		conn.How != HowTrebi || !conn.Exact || !conn.FirstAt.Equal(store.ParseTS("2026-12-20T10:00:02Z")) ||
		strings.Join(fmtCounts(conn.Operations), ",") != "send:1" || strings.Join(fmtCounts(conn.MCPTools), ",") != "issue.get:3,issue.edit:2" {
		t.Fatalf("the connector of the parts: %+v", conn)
	}
	tool := got.Tools[0]
	if tool.Name != "jq" || !tool.Given || !tool.Used || tool.Count != 5 || tool.Coverage != CoverageWorkspace || tool.How != HowCommand || tool.Exact ||
		len(tool.Commands) != 1 || tool.Commands[0] != (CommandCount{Name: "jq", Path: "/bin/jq", Count: 4}) {
		t.Fatalf("the tool of the parts: %+v", tool)
	}
	want := ResourceSummary{SkillsGiven: 1, SkillsUsed: 1, ConnectorsGiven: 1, ConnectorsUsed: 1, Tools: 1}
	if got.Summary != want {
		t.Fatalf("summary = %+v, want %+v", got.Summary, want)
	}
	sum, err := svc.UsedSummary(t.Context(), run.ID)
	if err != nil || sum == nil || *sum != want {
		t.Fatalf("used summary = %v %v, want %+v", sum, err, want)
	}
}

func TestResourcesMapsSlugToGivenConnector(t *testing.T) {
	t.Parallel()
	svc, run := toolsSvc(t)
	svc.recordGiven(t.Context(), run.ID, 1, LaunchOpts{
		Actions: []ConnectorAction{{ID: "con_1", Slug: "plane", Title: "Plane"}},
	})
	addResources(t, svc, run.ID,
		resourceRow{part: "trebi:send", kind: ResourceConnector, name: "plane", calls: 1, how: HowTrebi, exact: true},
		resourceRow{part: "trebi:history", kind: ResourceConnector, name: "con_1", calls: 2, how: HowTrebi, exact: true},
		// A connector that no launch gave is an item of its own.
		resourceRow{part: "trebi:send", kind: ResourceConnector, name: "mail", calls: 1, how: HowTrebi, exact: true},
	)
	got, err := svc.Resources(t.Context(), run.ID)
	if err != nil {
		t.Fatal(err)
	}
	if len(got.Connectors) != 2 {
		t.Fatalf("connectors = %+v, want the given connector and one more", got.Connectors)
	}
	// The operations are in the order of the rows: by part.
	conn := got.Connectors[0]
	if conn.Name != "con_1" || conn.ID != "con_1" || !conn.Given || !conn.Used || conn.Count != 3 || conn.How != HowTrebi || !conn.Exact ||
		strings.Join(fmtCounts(conn.Operations), ",") != "history:2,send:1" {
		t.Fatalf("the given connector: %+v", conn)
	}
	other := got.Connectors[1]
	if other.Name != "mail" || other.Given || !other.Used || other.Count != 1 || strings.Join(fmtCounts(other.Operations), ",") != "send:1" {
		t.Fatalf("the connector that no launch gave: %+v", other)
	}
	if got.Summary.ConnectorsGiven != 1 || got.Summary.ConnectorsUsed != 2 {
		t.Fatalf("summary = %+v", got.Summary)
	}
}

func TestNoteThroughTrebiCounts(t *testing.T) {
	t.Parallel()
	svc, run := toolsSvc(t)
	ctx := t.Context()
	for range 3 {
		svc.NoteThroughTrebi(ctx, run.ID, "con_1", "send")
	}
	var calls, given, exact int
	var part, kind, name, how, first string
	if err := svc.st.DB().QueryRow(`SELECT part, kind, name, given, calls, how, exact, first_at FROM run_resources WHERE run_id = ?`, run.ID).
		Scan(&part, &kind, &name, &given, &calls, &how, &exact, &first); err != nil {
		t.Fatal(err)
	}
	if part != "trebi:send" || kind != "connector" || name != "con_1" || given != 0 || calls != 3 || how != "trebi" || exact != 1 || first == "" {
		t.Fatalf("the row: part %q kind %q name %q given %d calls %d how %q exact %d first %q", part, kind, name, given, calls, how, exact, first)
	}
	var rows int
	if err := svc.st.DB().QueryRow(`SELECT count(*) FROM run_resources WHERE run_id = ?`, run.ID).Scan(&rows); err != nil || rows != 1 {
		t.Fatalf("rows %d (err %v), want 1", rows, err)
	}
	got, err := svc.Resources(ctx, run.ID)
	if err != nil || len(got.Connectors) != 1 || got.Connectors[0].Count != 3 || got.Connectors[0].How != HowTrebi || !got.Connectors[0].Exact {
		t.Fatalf("resources = %+v %v", got, err)
	}
	// A count with no run, no connector, or no operation writes no row.
	svc.NoteThroughTrebi(ctx, "", "con_1", "send")
	svc.NoteThroughTrebi(ctx, run.ID, "", "send")
	svc.NoteThroughTrebi(ctx, run.ID, "con_1", "")
	if err := svc.st.DB().QueryRow(`SELECT count(*) FROM run_resources`).Scan(&rows); err != nil || rows != 1 {
		t.Fatalf("rows %d (err %v), want 1", rows, err)
	}
}

// TestRecordGivenSecondLaunch proves the parts of the turns: each launch
// writes the rows of its turn and opens the used set of the run again.
func TestRecordGivenSecondLaunch(t *testing.T) {
	t.Parallel()
	svc, run := toolsSvc(t)
	ctx := t.Context()
	deploy := LaunchOpts{Skills: []skills.Resolved{{Skill: skills.Skill{Name: "deploy", Ref: "global/deploy", Scope: skills.ScopeGlobal}, Used: true}}}
	review := LaunchOpts{Skills: []skills.Resolved{{Skill: skills.Skill{Name: "review", Ref: "job/review", Scope: skills.ScopeJob}, Used: true}}}
	svc.recordGiven(ctx, run.ID, 1, deploy)
	if _, err := svc.st.DB().Exec(`UPDATE runs SET resources_at = '2026-12-20T10:00:00Z' WHERE id = ?`, run.ID); err != nil {
		t.Fatal(err)
	}
	if got, err := svc.Resources(ctx, run.ID); err != nil || !got.Complete {
		t.Fatalf("a finished run: complete %v (err %v)", got, err)
	}
	svc.recordGiven(ctx, run.ID, 2, review)
	rows := storedResources(t, svc, run.ID)
	if len(rows) != 2 || !rows["launch:1 skill deploy"].given || !rows["launch:2 skill review"].given {
		t.Fatalf("rows = %v, want deploy of turn 1 and review of turn 2", keysOf(rows))
	}
	got, err := svc.Resources(ctx, run.ID)
	if err != nil || got.Complete || got.Summary.SkillsGiven != 2 {
		t.Fatalf("a reopened run: %+v %v", got, err)
	}
	// A second write of a turn replaces the rows of that turn only.
	svc.recordGiven(ctx, run.ID, 2, LaunchOpts{})
	rows = storedResources(t, svc, run.ID)
	if len(rows) != 1 || !rows["launch:1 skill deploy"].given {
		t.Fatalf("rows = %v, want deploy of turn 1", keysOf(rows))
	}
}

func TestResourcesUnknownRunAndLive(t *testing.T) {
	t.Parallel()
	svc, run := toolsSvc(t)
	ctx := t.Context()
	if got, err := svc.Resources(ctx, "01UNKNOWN"); !errors.Is(err, sql.ErrNoRows) || got != nil {
		t.Fatalf("an unknown run: %v %v, want sql.ErrNoRows", got, err)
	}
	if sum, err := svc.UsedSummary(ctx, "01UNKNOWN"); !errors.Is(err, sql.ErrNoRows) || sum != nil {
		t.Fatalf("the summary of an unknown run: %v %v, want sql.ErrNoRows", sum, err)
	}
	if sum, err := svc.UsedSummary(ctx, run.ID); sum != nil || err != nil {
		t.Fatalf("the summary of a run with no row: %v %v, want nil", sum, err)
	}
	got, err := svc.Resources(ctx, run.ID)
	if err != nil || got.Live || got.Complete || got.Partial || got.Summary != (ResourceSummary{}) {
		t.Fatalf("a run with no row: %+v %v", got, err)
	}
	cr := &cliRun{}
	svc.registerCLIRun(run.ID, cr)
	if got, err := svc.Resources(ctx, run.ID); err != nil || !got.Live {
		t.Fatalf("a run with a session: live %v (err %v)", got.Live, err)
	}
	svc.unregisterCLIRun(run.ID, cr)
	if got, err := svc.Resources(ctx, run.ID); err != nil || got.Live {
		t.Fatalf("a run with no session: live %v (err %v)", got.Live, err)
	}
}

func TestRunResourcesJSON(t *testing.T) {
	t.Parallel()
	svc, run := toolsSvc(t)
	ctx := t.Context()
	got, err := svc.Resources(ctx, run.ID)
	if err != nil {
		t.Fatal(err)
	}
	b, err := json.Marshal(got)
	if err != nil {
		t.Fatal(err)
	}
	// The lists are empty and not null.
	for _, want := range []string{`"skills":[]`, `"connectors":[]`, `"tools":[]`} {
		if !strings.Contains(string(b), want) {
			t.Fatalf("%s is not in %s", want, b)
		}
	}
	svc.recordGiven(ctx, run.ID, 1, LaunchOpts{
		Skills:  []skills.Resolved{{Skill: skills.Skill{Name: "deploy", Ref: "global/deploy", Scope: skills.ScopeGlobal}, Used: true}},
		Actions: []ConnectorAction{{ID: "con_1", Slug: "plane", BinDir: "/h/connectors/con_1/bin"}},
	})
	svc.NoteThroughTrebi(ctx, run.ID, "con_1", "send")
	if got, err = svc.Resources(ctx, run.ID); err != nil {
		t.Fatal(err)
	}
	if b, err = json.Marshal(got); err != nil {
		t.Fatal(err)
	}
	var wire struct {
		Skills     []map[string]json.RawMessage `json:"skills"`
		Connectors []map[string]json.RawMessage `json:"connectors"`
		Tools      []map[string]json.RawMessage `json:"tools"`
	}
	if err := json.Unmarshal(b, &wire); err != nil {
		t.Fatal(err)
	}
	if len(wire.Skills) != 1 || len(wire.Connectors) != 1 || len(wire.Tools) != 0 {
		t.Fatalf("skills %d connectors %d tools %v in %s", len(wire.Skills), len(wire.Connectors), wire.Tools, b)
	}
	// The path of the programs of a connector stays off the wire.
	if _, ok := wire.Connectors[0]["bin_dir"]; ok {
		t.Fatalf("bin_dir is on the wire: %s", wire.Connectors[0])
	}
	// given, used, and count are on the wire, also when they are false or 0.
	for item, want := range map[string]string{
		string(wire.Skills[0]["given"]): "true", string(wire.Skills[0]["used"]): "false", string(wire.Skills[0]["count"]): "0",
		string(wire.Connectors[0]["given"]): "false", string(wire.Connectors[0]["used"]): "true", string(wire.Connectors[0]["count"]): "1",
	} {
		if item != want {
			t.Fatalf("a field of an item is %s, want %s: %s", item, want, b)
		}
	}
}

// TestResourcesSummaryOfTools proves the tool counts of the summary and the
// partial flag of a fold over cut rows.
func TestResourcesSummaryOfTools(t *testing.T) {
	t.Parallel()
	svc, run := toolsSvc(t)
	svc.recordGiven(t.Context(), run.ID, 1, LaunchOpts{Tools: ToolView{Needs: []string{"gh"}}})
	addResources(t, svc, run.ID,
		resourceRow{part: "transcript", kind: ResourceTool, name: "ls", calls: 2, how: HowCommand, coverage: CoverageBasic},
		resourceRow{part: "transcript", kind: ResourceTool, name: "jq", calls: 1, how: HowCommand, coverage: CoverageLocal},
		resourceRow{part: "events", kind: ResourceTool, name: "trebi", calls: 3, how: HowCommand, coverage: CoverageTrebi},
	)
	got, err := svc.Resources(t.Context(), run.ID)
	if err != nil {
		t.Fatal(err)
	}
	if !got.Partial || len(got.Tools) != 4 {
		t.Fatalf("resources = %+v", got)
	}
	// gh is given and not used: it is in no count.
	want := ResourceSummary{Tools: 2, ToolsBasic: 1, ToolsLocal: 1}
	if got.Summary != want {
		t.Fatalf("summary = %+v, want %+v", got.Summary, want)
	}
}

func TestMapUsesKeepsUnownedCommand(t *testing.T) {
	t.Parallel()
	svc, run := toolsSvc(t)
	cls := &fakeClassifier{tools: map[string]CommandTool{"jq": {Command: "jq", Path: "/opt/homebrew/bin/jq", Tool: "jq", Coverage: CoverageBasic}}}
	svc.WithTools(cls)
	rows := mapped(t, svc, run,
		sessionuse.Command{Name: "axiom-cli", Calls: 2, First: useAt},
		sessionuse.Command{Name: "jq", Calls: 1, First: useAt.Add(time.Second)},
	)
	if !slices.Equal(cls.calls, []string{"axiom-cli", "jq"}) {
		t.Fatalf("the classifier got %v, want one call with both commands", cls.calls)
	}
	unknown := useRowOf(t, rows, ResourceTool, "axiom-cli")
	if unknown.part != "session:s" || unknown.given || unknown.calls != 2 || unknown.how != HowCommand || unknown.exact ||
		unknown.coverage != CoverageLocal || unknown.detail.Package != "" || unknown.firstAt != "2026-12-20T10:00:00Z" ||
		len(unknown.detail.Commands) != 1 || unknown.detail.Commands[0] != (CommandCount{Name: "axiom-cli", Count: 2}) {
		t.Fatalf("the command that no tool owns: %+v", unknown)
	}
	if known := useRowOf(t, rows, ResourceTool, "jq"); known.coverage != CoverageBasic ||
		known.detail.Commands[0] != (CommandCount{Name: "jq", Path: "/opt/homebrew/bin/jq", Count: 1}) {
		t.Fatalf("the command that a tool owns: %+v", known)
	}
	// A service with no classifier keeps each command as a local tool.
	svc.classify = nil
	for _, n := range []string{"axiom-cli", "jq"} {
		if got := useRowOf(t, mapped(t, svc, run, sessionuse.Command{Name: n, Calls: 1}), ResourceTool, n); got.coverage != CoverageLocal || got.calls != 1 {
			t.Fatalf("%s with no classifier: %+v", n, got)
		}
	}
	// A classifier that fails knows no command.
	svc.classify = &fakeClassifier{err: errors.New("the bed is closed")}
	if got := useRowOf(t, mapped(t, svc, run, sessionuse.Command{Name: "jq", Calls: 3}), ResourceTool, "jq"); got.coverage != CoverageLocal ||
		got.detail.Package != "" || got.calls != 3 {
		t.Fatalf("a classifier that fails: %+v", got)
	}
}

func TestMapUsesConnectorCommand(t *testing.T) {
	t.Parallel()
	svc, run := toolsSvc(t)
	cls := &fakeClassifier{}
	svc.WithTools(cls)
	svc.recordGiven(t.Context(), run.ID, 1, LaunchOpts{Actions: []ConnectorAction{{
		ID: "con_1", Slug: "plane", Title: "Plane", BinDir: "/h/connectors/con_1/bin", Commands: []string{"plane-cli"},
	}}})
	rows := mapped(t, svc, run,
		sessionuse.Command{Name: "plane-cli", Calls: 1, First: useAt},
		sessionuse.Command{Name: "plane-helper", Path: "/h/connectors/con_1/bin/plane-helper", Calls: 2, First: useAt.Add(time.Second)},
		sessionuse.Command{Name: "plane-other", Path: "/h/connectors/con_1/plane-other", Calls: 4, First: useAt},
	)
	// A command outside the program folder of the connector goes to the classifier.
	if !slices.Equal(cls.calls, []string{"plane-other"}) {
		t.Fatalf("the classifier got %v", cls.calls)
	}
	conn := useRowOf(t, rows, ResourceConnector, "con_1")
	if conn.calls != 3 || conn.how != HowCommand || conn.exact || conn.firstAt != "2026-12-20T10:00:00Z" ||
		len(conn.detail.Commands) != 2 || conn.detail.Commands[0] != (CommandCount{Name: "plane-cli", Count: 1}) ||
		conn.detail.Commands[1] != (CommandCount{Name: "plane-helper", Path: "/h/connectors/con_1/bin/plane-helper", Count: 2}) {
		t.Fatalf("the connector of the commands: %+v", conn)
	}
	if other := useRowOf(t, rows, ResourceTool, "plane-other"); other.calls != 4 || other.coverage != CoverageLocal {
		t.Fatalf("the command next to the connector: %+v", other)
	}
}

func TestMapUsesTrebiCommand(t *testing.T) {
	t.Parallel()
	svc, run := toolsSvc(t)
	cls := &fakeClassifier{}
	svc.WithTools(cls)
	rows := mapped(t, svc, run,
		sessionuse.Command{Name: "trebi", Calls: 1, Subs: []sessionuse.Sub{{Name: "state"}}, First: useAt},
		sessionuse.Command{Name: "toolbed", Calls: 2, First: useAt.Add(time.Second)},
		sessionuse.Command{Name: "trebi", Path: "/usr/local/bin/trebi", Calls: 1, First: useAt.Add(2 * time.Second)},
	)
	if len(rows) != 1 || cls.calls != nil {
		t.Fatalf("rows %v, classifier calls %v: Trebi is one tool, and the classifier is not asked", rows, cls.calls)
	}
	trebi := rows[0]
	if trebi.kind != ResourceTool || trebi.name != "trebi" || trebi.calls != 4 || trebi.how != HowCommand || trebi.exact ||
		trebi.coverage != CoverageTrebi || trebi.firstAt != "2026-12-20T10:00:00Z" || trebi.detail.ScriptRunner ||
		len(trebi.detail.Commands) != 3 || trebi.detail.Commands[0] != (CommandCount{Name: "trebi", Count: 1}) ||
		trebi.detail.Commands[1] != (CommandCount{Name: "toolbed", Count: 2}) ||
		trebi.detail.Commands[2] != (CommandCount{Name: "trebi", Path: "/usr/local/bin/trebi", Count: 1}) {
		t.Fatalf("the tool trebi: %+v", trebi)
	}
}

func TestMapUsesScriptRunner(t *testing.T) {
	t.Parallel()
	svc, run := toolsSvc(t)
	rows := mapped(t, svc, run,
		sessionuse.Command{Name: "python3", Calls: 1, First: useAt},
		sessionuse.Command{Name: "jq", Calls: 1, First: useAt},
		sessionuse.Command{Name: "trebi", Calls: 1, First: useAt},
	)
	for name, want := range map[string]bool{"python3": true, "jq": false, "trebi": false} {
		if got := useRowOf(t, rows, ResourceTool, name).detail.ScriptRunner; got != want {
			t.Errorf("%s: script runner %v, want %v", name, got, want)
		}
	}
}

func TestMapUsesHarnessSkill(t *testing.T) {
	t.Parallel()
	svc, run := toolsSvc(t)
	rows := svc.mapUses(t.Context(), run, sessionuse.Report{Skills: []sessionuse.Skill{
		{Name: "review", Reads: 1, Dir: "/w/skills/review", Match: sessionuse.MatchFound, First: useAt},
		{Name: "notes", Calls: 2, Match: sessionuse.MatchExact, First: useAt},
	}}, "session:s")
	read := useRowOf(t, rows, ResourceSkill, "review")
	if read.calls != 1 || read.how != HowSkillRead || read.exact || read.detail.Source != SkillSourceHarness ||
		read.detail.Path != "/w/skills/review" || read.firstAt != "2026-12-20T10:00:00Z" {
		t.Fatalf("a skill that the harness read: %+v", read)
	}
	called := useRowOf(t, rows, ResourceSkill, "notes")
	if called.calls != 2 || called.how != HowSkillTool || !called.exact || called.detail.Source != SkillSourceHarness || called.detail.Path != "" {
		t.Fatalf("a skill that the harness called: %+v", called)
	}
}

func TestMapUsesGivenSkill(t *testing.T) {
	t.Parallel()
	svc, run := toolsSvc(t)
	svc.recordGiven(t.Context(), run.ID, 1, LaunchOpts{Skills: []skills.Resolved{{
		Skill: skills.Skill{Ref: "global/deploy", Name: "deploy", Scope: skills.ScopeGlobal, Path: "/h/skills/deploy"}, Used: true,
	}}})
	rows := svc.mapUses(t.Context(), run, sessionuse.Report{Skills: []sessionuse.Skill{
		{Name: "deploy", Calls: 2, Reads: 1, Dir: "/overlay/deploy", Match: sessionuse.MatchExact, First: useAt},
	}}, "session:s")
	got := useRowOf(t, rows, ResourceSkill, "deploy")
	if got.calls != 3 || got.how != HowSkillTool || !got.exact || got.detail.Ref != "global/deploy" || got.detail.Scope != skills.ScopeGlobal ||
		got.detail.Source != SkillSourceTrebi || got.detail.Path != "/h/skills/deploy" {
		t.Fatalf("a skill of the given set: %+v", got)
	}
}

func TestMapUsesMCPOfConnector(t *testing.T) {
	t.Parallel()
	svc, run := toolsSvc(t)
	svc.recordGiven(t.Context(), run.ID, 1, LaunchOpts{
		Actions: []ConnectorAction{{ID: "con_1", Slug: "plane", Title: "Plane", MCP: &agentwire.MCPServer{Name: "plane"}}},
		Tools:   ToolView{MCP: []ToolMCP{{Tool: "linear", Server: agentwire.MCPServer{Name: "linear"}}}},
	})
	rows := svc.mapUses(t.Context(), run, sessionuse.Report{Servers: []sessionuse.Server{
		{Name: "plane", Calls: 2, Tools: []sessionuse.ServerTool{{Name: "issue.get", Calls: 2, First: useAt}}, Match: sessionuse.MatchExact, First: useAt},
		{Name: "linear", Calls: 1, Match: sessionuse.MatchExact, First: useAt},
	}}, "session:s")
	if len(rows) != 2 {
		t.Fatalf("rows = %d, want the connector and the tool", len(rows))
	}
	conn := useRowOf(t, rows, ResourceConnector, "con_1")
	if conn.calls != 2 || conn.how != HowMCP || !conn.exact || conn.detail.MCPServer != "plane" ||
		len(conn.detail.MCPTools) != 1 || conn.detail.MCPTools[0] != (NameCount{Name: "issue.get", Count: 2}) || conn.firstAt != "2026-12-20T10:00:00Z" {
		t.Fatalf("the connector of the server: %+v", conn)
	}
	tool := useRowOf(t, rows, ResourceTool, "linear")
	if tool.calls != 1 || tool.how != HowMCP || !tool.exact || tool.detail.MCPServer != "linear" || tool.coverage != "" {
		t.Fatalf("the tool of the server: %+v", tool)
	}
}

func TestMapUsesMCPUnknown(t *testing.T) {
	t.Parallel()
	svc, run := toolsSvc(t)
	svc.recordGiven(t.Context(), run.ID, 1, LaunchOpts{Actions: []ConnectorAction{{ID: "con_1", Slug: "plane", MCP: &agentwire.MCPServer{Name: "plane"}}}})
	rows := svc.mapUses(t.Context(), run, sessionuse.Report{Servers: []sessionuse.Server{
		{Name: "notion", Calls: 1, Tools: []sessionuse.ServerTool{{Name: "search", Calls: 1, First: useAt}}},
	}}, "session:s")
	if len(rows) != 1 {
		t.Fatalf("rows = %d, want a local tool", len(rows))
	}
	got := useRowOf(t, rows, ResourceTool, "notion")
	if got.calls != 1 || got.how != HowMCP || !got.exact || got.coverage != CoverageLocal || got.detail.MCPServer != "notion" ||
		len(got.detail.MCPTools) != 1 || got.detail.MCPTools[0] != (NameCount{Name: "search", Count: 1}) {
		t.Fatalf("the server that no launch names: %+v", got)
	}
}

// TestFoldOptions proves the options of the fold of a session: the given
// skills with their folders, the skill folders, and the MCP servers that
// the launch gave.
func TestFoldOptions(t *testing.T) {
	t.Parallel()
	svc, run := toolsSvc(t)
	svc.recordGiven(t.Context(), run.ID, 1, LaunchOpts{
		Skills:  []skills.Resolved{{Skill: skills.Skill{Ref: "global/deploy", Name: "deploy", Scope: skills.ScopeGlobal, Path: "/x/given/deploy"}, Used: true}},
		Actions: []ConnectorAction{{ID: "con_1", Slug: "plane", MCP: &agentwire.MCPServer{Name: "plane"}}},
		Tools: ToolView{Skills: []ToolSkill{{Name: "slack-cli", Dir: "/x/given/slack-cli"}},
			MCP: []ToolMCP{{Tool: "plane", Server: agentwire.MCPServer{Name: "plane"}}}},
	})
	want := []string{"/x/given", home.SkillsDir(), filepath.Join(home.ToolbedDir(), "skills")}
	if got := svc.skillDirs(t.Context(), run.ID); !slices.Equal(got, want) {
		t.Fatalf("skill dirs = %v, want %v", got, want)
	}
	run.WorkingDir = "/w"
	o := svc.foldOptions(t.Context(), run)
	if o.Dir != "/w" || o.UserHome == "" || o.Getenv("HOME") == "" {
		t.Fatalf("dir %q home %q", o.Dir, o.UserHome)
	}
	if !slices.Equal(o.Skills, []agentwire.Skill{{Name: "deploy", Dir: "/x/given/deploy"}, {Name: "slack-cli", Dir: "/x/given/slack-cli"}}) {
		t.Fatalf("skills = %+v", o.Skills)
	}
	// The connector and the tool name one server one time.
	if !slices.Equal(o.MCPServers, []string{"plane"}) || !slices.Equal(o.SkillFolders, want) {
		t.Fatalf("servers %v folders %v", o.MCPServers, o.SkillFolders)
	}
}

// TestFactsOf proves the facts that a tool call gives from its name, its
// kind, and its input.
func TestFactsOf(t *testing.T) {
	t.Parallel()
	cases := []struct {
		name, kind, input string
		want              callFacts
	}{
		{"Bash", "exec", `{"command":"jq . a.json"}`, callFacts{command: "jq . a.json"}},
		{"shell", "exec", `{"cmd":"ls","workdir":"/w"}`, callFacts{command: "ls", dir: "/w"}},
		{"exec", "exec", `["/bin/sh","-c","ls -la"]`, callFacts{command: "ls -la"}},
		{"exec", "exec", `["git","status"]`, callFacts{command: "git status"}},
		{"exec", "exec", `make build`, callFacts{command: "make build"}},
		{"exec", "exec", `{"command":""}`, callFacts{}},
		{"Read", "read", `{"file_path":"/w/a.go"}`, callFacts{file: "/w/a.go"}},
		{"Read", "read", `{"description":"x","path":"/w/b.go"}`, callFacts{file: "/w/b.go"}},
		{"Read", "read", `/w/c.go`, callFacts{}},
		{"Skill", "other", `{"skill":"deploy"}`, callFacts{skill: "deploy"}},
		{"skill", "", `{"name":"notes"}`, callFacts{skill: "notes"}},
		{"Edit", "edit", `{"file_path":"/w/a.go"}`, callFacts{}},
	}
	for _, c := range cases {
		if got := factsOf(c.name, c.kind, c.input); got != c.want {
			t.Errorf("%s %s %s: %+v, want %+v", c.name, c.kind, c.input, got, c.want)
		}
	}
}

func TestFoldPendingStoredEvents(t *testing.T) {
	t.Parallel()
	svc, run := toolsSvc(t)
	ctx := t.Context()
	finish(t, svc, run.ID, "cli")
	addJQCall(t, svc, run.ID)
	svc.addCLIToolEvent(ctx, run.ID, agentwire.Event{Type: agentwire.EventTool, Tool: &agentwire.ToolEvent{
		ID: "t2", Name: "Read", Status: "completed", Input: `{"file_path":"/w/skills/review/SKILL.md"}`,
	}}, nil)
	// A pass with no limit folds nothing.
	if n, err := svc.FoldPending(ctx, 0); err != nil || n != 0 || len(storedResources(t, svc, run.ID)) != 0 {
		t.Fatalf("a pass with limit 0 folded %d %v", n, err)
	}
	n, err := svc.FoldPending(ctx, 10)
	if err != nil || n != 1 {
		t.Fatalf("folded %d %v, want 1", n, err)
	}
	rows := storedResources(t, svc, run.ID)
	if len(rows) != 2 {
		t.Fatalf("rows = %v, want jq and review", keysOf(rows))
	}
	if jq := rows["events tool jq"]; jq.calls != 1 || jq.how != HowCommand || jq.exact || jq.coverage != CoverageLocal || jq.firstAt == "" {
		t.Fatalf("the command of the stored rows: %+v", jq)
	}
	if review := rows["events skill review"]; review.calls != 1 || review.how != HowSkillRead || review.detail.Source != SkillSourceHarness ||
		review.detail.Path != "/w/skills/review" {
		t.Fatalf("the skill read of the stored rows: %+v", review)
	}
	if resourcesAtOf(t, svc, run.ID) == "" {
		t.Fatal("resources_at is not set")
	}
	// A second pass has nothing to fold.
	if n, err := svc.FoldPending(ctx, 10); err != nil || n != 0 {
		t.Fatalf("second pass: %d %v", n, err)
	}
	got, err := svc.Resources(ctx, run.ID)
	if err != nil || !got.Complete || !got.Partial || len(got.Tools) != 1 || got.Tools[0].Name != "jq" || got.Summary != (ResourceSummary{Tools: 1, ToolsLocal: 1, SkillsUsed: 1}) {
		t.Fatalf("resources = %+v %v", got, err)
	}
}

func TestFoldPendingSkipsLivePump(t *testing.T) {
	t.Parallel()
	svc, run := toolsSvc(t)
	ctx := t.Context()
	finish(t, svc, run.ID, "cli")
	cr := &cliRun{}
	svc.registerCLIRun(run.ID, cr)
	t.Cleanup(func() { svc.unregisterCLIRun(run.ID, cr) })
	if n, err := svc.FoldPending(ctx, 10); err != nil || n != 0 {
		t.Fatalf("folded %d %v with a pump on the run, want 0", n, err)
	}
	// A read of the run waits for the pump too: the pump will write the rows of the session.
	addJQCall(t, svc, run.ID)
	got, err := svc.Resources(ctx, run.ID)
	if err != nil || !got.Live || got.Complete || got.Partial || len(got.Tools) != 0 {
		t.Fatalf("a read while the pump drains: %+v %v", got, err)
	}
	svc.unregisterCLIRun(run.ID, cr)
	if n, err := svc.FoldPending(ctx, 10); err != nil || n != 1 {
		t.Fatalf("folded %d %v with no pump, want 1", n, err)
	}
	if rows := storedResources(t, svc, run.ID); rows["events tool jq"].calls != 1 {
		t.Fatalf("rows = %v", keysOf(rows))
	}
}

// TestUsageCountsWhatAPumpHolds: a run that a pump still holds counts in
// a usage read what the pump folded in memory, as the read of the run does.
func TestUsageCountsWhatAPumpHolds(t *testing.T) {
	t.Parallel()
	svc, run := toolsSvc(t)
	ctx := t.Context()
	finish(t, svc, run.ID, "cli")
	cr := &cliRun{sess: newStubCLISession(), uses: sessionuse.NewFold(svc.foldOptions(ctx, run)), turn: 1}
	svc.registerCLIRun(run.ID, cr)
	t.Cleanup(func() { svc.unregisterCLIRun(run.ID, cr) })
	// The pump folds the shell call of the session in memory.
	for _, status := range []string{"started", "completed"} {
		cr.addUse(agentwire.Event{Type: agentwire.EventTool, Tool: &agentwire.ToolEvent{
			ID: "t1", Name: "Bash", Kind: agentwire.ToolExec, Status: status,
			Input: `{"command":"jq . a.json"}`, Output: "ok",
		}})
	}
	if resourcesAtOf(t, svc, run.ID) != "" {
		t.Fatal("the pump holds the run, so its used set is not final")
	}
	job, err := svc.JobUsage(ctx, JobUsageOpts{JobID: run.JobID})
	if err != nil || len(job.Tools) != 1 || job.Tools[0].Name != "jq" {
		t.Fatalf("job usage with a pump on the run: %+v %v", job, err)
	}
	ws, err := svc.WorkspaceUsage(ctx, run.Workspace, 24*time.Hour)
	if err != nil || len(ws.Tools) != 1 || ws.Tools[0].Name != "jq" {
		t.Fatalf("workspace usage with a pump on the run: %+v %v", ws, err)
	}
}

func TestFoldPendingPaneRun(t *testing.T) {
	dir := t.TempDir()
	home.SetBase(dir)
	t.Cleanup(func() { home.SetBase("") })
	svc, _ := toolsSvc(t)
	ctx := t.Context()
	pane := func(job, session string) *Run {
		t.Helper()
		run, err := svc.Create(ctx, CreateOpts{WorkspaceID: "ws1", JobID: job, JobName: job, Harness: "claude", Runtime: "tui",
			SessionID: session, WorkingDir: t.TempDir()})
		if err != nil {
			t.Fatal(err)
		}
		if err := svc.Terminate(ctx, run.ID, StatusComplete, EndResult, nil); err != nil {
			t.Fatal(err)
		}
		return run
	}
	run := pane("pane", "ses-pane")
	got, err := svc.Get(ctx, run.ID)
	if err != nil {
		t.Fatal(err)
	}
	// The fake command of a run writes the Claude transcript where the harness policy reads it.
	tool, _ := agentcli.ByName("claude")
	path, err := tool.TranscriptPath(home.HarnessDir("claude"), agentcli.TranscriptWorkingDir("claude", got.WorkingDir, got.StartedAt), got.SessionID)
	if err != nil {
		t.Fatal(err)
	}
	script := `{"type":"user","timestamp":"2026-12-20T12:00:00.000Z","message":{"role":"user","content":"count the keys"}}` + "\n" +
		`{"type":"assistant","timestamp":"2026-12-20T12:00:01.000Z","message":{"role":"assistant","content":[` +
		`{"type":"text","text":"I'll read the file."},{"type":"tool_use","id":"toolu_1","name":"Bash","input":{"command":"jq . a.json"}}]}}` + "\n" +
		`{"type":"user","timestamp":"2026-12-20T12:00:02.000Z","message":{"role":"user","content":[` +
		`{"type":"tool_result","tool_use_id":"toolu_1","content":"ok"}]}}` + "\n"
	if err := os.MkdirAll(filepath.Dir(path), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path, []byte(script), 0o600); err != nil {
		t.Fatal(err)
	}
	// The fold reads the file that the Session tab reads.
	if turns, err := svc.harnessTurns(got); err != nil || len(turns) != 3 {
		t.Fatalf("the turns of the session file: %d %v", len(turns), err)
	}
	if n, err := svc.FoldPending(ctx, 10); err != nil || n != 1 {
		t.Fatalf("folded %d %v, want 1", n, err)
	}
	rows := storedResources(t, svc, run.ID)
	if jq := rows["transcript tool jq"]; len(rows) != 1 || jq.calls != 1 || jq.how != HowCommand || jq.exact ||
		jq.coverage != CoverageLocal || jq.firstAt != "2026-12-20T12:00:01Z" {
		t.Fatalf("rows = %v: %+v", keysOf(rows), jq)
	}
	if resourcesAtOf(t, svc, run.ID) == "" {
		t.Fatal("resources_at is not set")
	}
	if res, err := svc.Resources(ctx, run.ID); err != nil || !res.Complete || res.Partial || len(res.Tools) != 1 || res.Tools[0].Name != "jq" {
		t.Fatalf("resources = %+v %v", res, err)
	}
	// A pane run with no transcript gets a final time and no row.
	if err := os.Remove(path); err != nil {
		t.Fatal(err)
	}
	bare := pane("bare", "ses-bare")
	if n, err := svc.FoldPending(ctx, 10); err != nil || n != 1 {
		t.Fatalf("folded %d %v, want 1", n, err)
	}
	if rows := storedResources(t, svc, bare.ID); len(rows) != 0 || resourcesAtOf(t, svc, bare.ID) == "" {
		t.Fatalf("rows = %v", keysOf(rows))
	}
}

// TestFoldPendingFakeTranscript proves the other way to the file of the
// Session tab: a harness with no reader in agent-wire, the fake harness,
// reads its transcript with its policy. With no session id, the Session
// tab reads no file, and the fold reads none.
func TestFoldPendingFakeTranscript(t *testing.T) {
	dir := t.TempDir()
	home.SetBase(dir)
	t.Cleanup(func() { home.SetBase("") })
	svc, _ := toolsSvc(t)
	ctx := t.Context()
	fake := func(session string) *Run {
		t.Helper()
		run, err := svc.Create(ctx, CreateOpts{WorkspaceID: "ws1", JobID: "fake", JobName: "fake", Harness: "fake", SessionID: session})
		if err != nil {
			t.Fatal(err)
		}
		if err := svc.Terminate(ctx, run.ID, StatusComplete, EndResult, nil); err != nil {
			t.Fatal(err)
		}
		return run
	}
	path := filepath.Join(home.HarnessDir("fake"), "transcript.jsonl")
	if err := os.MkdirAll(filepath.Dir(path), 0o700); err != nil {
		t.Fatal(err)
	}
	script := `{"role":"tools","tools":[{"name":"Bash","input":"{\"command\":\"jq . a.json\"}","output":"ok"}]}` + "\n"
	if err := os.WriteFile(path, []byte(script), 0o600); err != nil {
		t.Fatal(err)
	}
	run := fake("ses-fake")
	if n, err := svc.FoldPending(ctx, 10); err != nil || n != 1 {
		t.Fatalf("folded %d %v, want 1", n, err)
	}
	rows := storedResources(t, svc, run.ID)
	if jq := rows["transcript tool jq"]; len(rows) != 1 || jq.calls != 1 || jq.how != HowCommand || jq.firstAt == "" {
		t.Fatalf("rows = %v: %+v", keysOf(rows), jq)
	}
	bare := fake("")
	if n, err := svc.FoldPending(ctx, 10); err != nil || n != 1 {
		t.Fatalf("folded %d %v, want 1", n, err)
	}
	if rows := storedResources(t, svc, bare.ID); len(rows) != 0 || resourcesAtOf(t, svc, bare.ID) == "" {
		t.Fatalf("rows = %v", keysOf(rows))
	}
}

func TestResourcesFoldsAFinishedRunOnRead(t *testing.T) {
	t.Parallel()
	svc, run := toolsSvc(t)
	ctx := t.Context()
	finish(t, svc, run.ID, "cli")
	addJQCall(t, svc, run.ID)
	got, err := svc.Resources(ctx, run.ID)
	if err != nil || !got.Complete || !got.Partial || len(got.Tools) != 1 || got.Tools[0].Name != "jq" || got.Tools[0].Count != 1 {
		t.Fatalf("the first read: %+v %v", got, err)
	}
	if resourcesAtOf(t, svc, run.ID) == "" {
		t.Fatal("the first read did not make the used set final")
	}
	// A second read counts the call one time.
	if got, err = svc.Resources(ctx, run.ID); err != nil || !got.Complete || len(got.Tools) != 1 || got.Tools[0].Count != 1 {
		t.Fatalf("the second read: %+v %v", got, err)
	}
}

func TestPruneHistoryFoldsBeforeDelete(t *testing.T) {
	t.Parallel()
	svc, old := toolsSvc(t)
	ctx := t.Context()
	newer, err := svc.Create(ctx, CreateOpts{WorkspaceID: "ws1", JobID: "demo", JobName: "demo", Harness: "claude", Runtime: "cli"})
	if err != nil {
		t.Fatal(err)
	}
	finish(t, svc, old.ID, "cli")
	finish(t, svc, newer.ID, "cli")
	addJQCall(t, svc, old.ID)
	n, err := svc.PruneHistory(ctx, Retention{Default: 1}, time.Now())
	if err != nil || n != 1 {
		t.Fatalf("pruned %d %v, want the older run", n, err)
	}
	var events int
	if err := svc.st.DB().QueryRow(`SELECT count(*) FROM run_events WHERE run_id = ?`, old.ID).Scan(&events); err != nil || events != 0 {
		t.Fatalf("events of the pruned run: %d %v, want 0", events, err)
	}
	rows := storedResources(t, svc, old.ID)
	if jq := rows["events tool jq"]; len(rows) != 1 || jq.calls != 1 || resourcesAtOf(t, svc, old.ID) == "" {
		t.Fatalf("rows = %v: %+v", keysOf(rows), jq)
	}
	got, err := svc.Resources(ctx, old.ID)
	if err != nil || !got.Complete || !got.Partial || len(got.Tools) != 1 || got.Tools[0].Name != "jq" {
		t.Fatalf("resources of the pruned run: %+v %v", got, err)
	}
}

// storedResources reads the stored rows of a run by part, kind, and name.
func storedResources(t *testing.T, svc *Service, runID string) map[string]resourceRow {
	t.Helper()
	rows, err := svc.resourceRows(t.Context(), runID)
	if err != nil {
		t.Fatal(err)
	}
	out := make(map[string]resourceRow, len(rows))
	for _, r := range rows {
		out[r.part+" "+string(r.kind)+" "+r.name] = r
	}
	return out
}

// useRowOf gives the mapped row of one kind and name.
func useRowOf(t *testing.T, rows []resourceRow, kind ResourceKind, name string) resourceRow {
	t.Helper()
	for _, r := range rows {
		if r.kind == kind && r.name == name {
			return r
		}
	}
	var keys []string
	for _, r := range rows {
		keys = append(keys, string(r.kind)+" "+r.name)
	}
	t.Fatalf("no %s %s in %v", kind, name, keys)
	return resourceRow{}
}

// mapped calls mapUses on a report of commands only.
func mapped(t *testing.T, svc *Service, run *Run, cmds ...sessionuse.Command) []resourceRow {
	t.Helper()
	return svc.mapUses(t.Context(), run, sessionuse.Report{Commands: cmds}, "session:s")
}

// finish ends a run as a run of runtime from before the fold.
func finish(t *testing.T, svc *Service, runID, runtime string) {
	t.Helper()
	if _, err := svc.st.DB().Exec(`UPDATE runs SET runtime = ?, status = ? WHERE id = ?`, runtime, string(StatusComplete), runID); err != nil {
		t.Fatal(err)
	}
}

// addJQCall stores a shell call of jq as the pump of a run from before the
// fold did: a started frame with the input, and a completed frame.
func addJQCall(t *testing.T, svc *Service, runID string) {
	t.Helper()
	svc.addCLIToolEvent(t.Context(), runID, agentwire.Event{Type: agentwire.EventTool, Tool: &agentwire.ToolEvent{
		ID: "t1", Name: "Bash", Status: "started", Input: `{"command":"jq . a.json"}`,
	}}, nil)
	svc.addCLIToolEvent(t.Context(), runID, agentwire.Event{Type: agentwire.EventTool, Tool: &agentwire.ToolEvent{
		ID: "t1", Status: "completed", Output: "ok",
	}}, nil)
}

// resourcesAtOf gives the time when the used set of a run is final, or "".
func resourcesAtOf(t *testing.T, svc *Service, runID string) string {
	t.Helper()
	var final sql.NullString
	if err := svc.st.DB().QueryRow(`SELECT resources_at FROM runs WHERE id = ?`, runID).Scan(&final); err != nil {
		t.Fatal(err)
	}
	return final.String
}

// keysOf lists the keys of the stored rows of a run.
func keysOf(rows map[string]resourceRow) []string {
	return slices.Sorted(maps.Keys(rows))
}

// fmtCounts lists names with their counts.
func fmtCounts(list []NameCount) []string {
	out := make([]string, len(list))
	for i, c := range list {
		out[i] = c.Name + ":" + strconv.Itoa(c.Count)
	}
	return out
}

// addResources stores rows of a run as they are.
func addResources(t *testing.T, svc *Service, runID string, rows ...resourceRow) {
	t.Helper()
	err := svc.st.WithTx(t.Context(), func(tx *sql.Tx) error {
		for _, r := range rows {
			r.runID = runID
			if err := r.insert(t.Context(), tx); err != nil {
				return err
			}
		}
		return nil
	})
	if err != nil {
		t.Fatal(err)
	}
}
