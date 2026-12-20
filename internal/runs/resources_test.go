package runs

import (
	"database/sql"
	"encoding/json"
	"errors"
	"maps"
	"slices"
	"strconv"
	"strings"
	"testing"

	agentwire "github.com/trebi-ai/agent-wire"
	"github.com/trebi-ai/trebi/internal/skills"
	"github.com/trebi-ai/trebi/internal/store"
)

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
