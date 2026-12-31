package runs

import (
	"encoding/json"
	"fmt"
	"reflect"
	"slices"
	"strings"
	"testing"
	"time"

	agentwire "github.com/trebi-ai/agent-wire"

	"github.com/trebi-ai/trebi/internal/skills"
)

func TestJobUsageCountsRuns(t *testing.T) {
	t.Parallel()
	svc, _ := toolsSvc(t)
	ctx := t.Context()
	start := time.Date(2026, 12, 1, 10, 0, 0, 0, time.UTC)
	at := func(i int) string { return start.Add(time.Duration(i) * time.Hour).Format(time.RFC3339) }
	given := LaunchOpts{
		Skills: []skills.Resolved{{Skill: skills.Skill{Name: "deploy", Ref: "global/deploy", Scope: skills.ScopeGlobal, Path: "/h/skills/deploy", Hash: "h-deploy"}, Used: true}},
		Actions: []ConnectorAction{
			{ID: "con_1", Slug: "plane", Title: "Plane"},
			{ID: "con_2", Slug: "slack", Title: "Slack"},
		},
	}
	for i := range 6 {
		id := fmt.Sprintf("j1-%d", i)
		addUsageRun(t, svc, id, "job1", "w1", start.Add(time.Duration(i)*time.Hour))
		svc.recordGiven(ctx, id, 1, given)
		// ls is basic in the 6 runs, jq runs in 5, slack sends in 3, and deploy is read in 2.
		rows := []resourceRow{{part: "session:s", kind: ResourceTool, name: "ls", calls: 2, how: HowCommand, coverage: CoverageBasic, firstAt: at(i)}}
		if i < 5 {
			rows = append(rows, resourceRow{part: "session:s", kind: ResourceTool, name: "jq", calls: 3, how: HowCommand, coverage: CoverageLocal, firstAt: at(i)})
		}
		if i < 3 {
			rows = append(rows, resourceRow{part: "trebi:send", kind: ResourceConnector, name: "slack", calls: 1, how: HowTrebi, exact: true, firstAt: at(i)})
		}
		if i < 2 {
			rows = append(rows, resourceRow{part: "session:s", kind: ResourceSkill, name: "deploy", calls: 1, how: HowSkillRead, firstAt: at(i)})
		}
		addResources(t, svc, id, rows...)
	}
	got, err := svc.JobUsage(ctx, JobUsageOpts{JobID: "job1"})
	if err != nil {
		t.Fatal(err)
	}
	if got.JobID != "job1" || got.Runs != 6 || got.Since == nil || !got.Since.Equal(start) {
		t.Fatalf("job usage = %+v", got)
	}
	if names := usageNames(got.Skills); !slices.Equal(names, []string{"deploy"}) {
		t.Fatalf("skills = %v", names)
	}
	if skill := got.Skills[0]; skill.Kind != ResourceSkill || skill.GivenRuns != 6 || skill.UsedRuns != 2 || skill.Calls != 2 ||
		skill.Ref != "global/deploy" || skill.Scope != skills.ScopeGlobal || skill.Path != "/h/skills/deploy" || skill.Hash != "h-deploy" {
		t.Fatalf("the skill = %+v", skill)
	}
	// used_runs is down, then the name is up: slack (3) is before plane (0).
	if names := usageNames(got.Connectors); !slices.Equal(names, []string{"con_2", "con_1"}) {
		t.Fatalf("connectors = %v", names)
	}
	if c := usageItem(t, got.Connectors, "con_1"); c.Kind != ResourceConnector || c.GivenRuns != 6 || c.UsedRuns != 0 || c.Calls != 0 ||
		c.ID != "con_1" || c.Slug != "plane" || c.Title != "Plane" {
		t.Fatalf("plane = %+v", c)
	}
	// ls is basic: it is not in the tools.
	if names := usageNames(got.Tools); !slices.Equal(names, []string{"jq"}) {
		t.Fatalf("tools = %v, want jq only", names)
	}
	if jq := got.Tools[0]; jq.Kind != ResourceTool || jq.GivenRuns != 0 || jq.UsedRuns != 5 || jq.Calls != 15 || jq.Coverage != CoverageLocal {
		t.Fatalf("jq = %+v", jq)
	}
	if got.BasicTools != 1 {
		t.Fatalf("basic tools = %d, want 1", got.BasicTools)
	}
	want := []UsageHint{{Kind: HintUnusedConnector, ItemKind: ResourceConnector, Name: "con_1", GivenRuns: 6}}
	if !slices.Equal(got.Hints, want) {
		t.Fatalf("hints = %+v, want %+v", got.Hints, want)
	}

	// Trebi does not see the programs of a command step: no hint.
	for i := range 6 {
		id := fmt.Sprintf("j2-%d", i)
		addUsageRun(t, svc, id, "job2", "w1", start.Add(time.Duration(i)*time.Hour))
		if _, err := svc.st.DB().Exec(`UPDATE runs SET runtime = ? WHERE id = ?`, RuntimeSteps, id); err != nil {
			t.Fatal(err)
		}
		svc.recordGiven(ctx, id, 1, LaunchOpts{Actions: given.Actions})
	}
	got, err = svc.JobUsage(ctx, JobUsageOpts{JobID: "job2"})
	if err != nil || len(got.Hints) != 0 || usageItem(t, got.Connectors, "con_1").GivenRuns != 6 {
		t.Fatalf("usage of a step job = %+v (err %v), want 6 given runs and no hint", got, err)
	}
}

func TestUsageJSON(t *testing.T) {
	t.Parallel()
	svc, _ := toolsSvc(t)
	ctx := t.Context()
	// A job with no run gives empty lists and no null.
	got, err := svc.JobUsage(ctx, JobUsageOpts{JobID: "none"})
	if err != nil {
		t.Fatal(err)
	}
	b, err := json.Marshal(got)
	if err != nil {
		t.Fatal(err)
	}
	if want := `{"job_id":"none","runs":0,"skills":[],"connectors":[],"tools":[],"basic_tools":0,"hints":[]}`; string(b) != want {
		t.Fatalf("a job with no run = %s, want %s", b, want)
	}
	// An item with no detail leaves its empty strings out.
	start := time.Now().UTC().AddDate(0, 0, -1).Truncate(time.Hour) // in the window of the usage
	addUsageRun(t, svc, "x1", "jobx", "wx", start)
	addResources(t, svc, "x1", resourceRow{part: "session:s", kind: ResourceTool, name: "jq", calls: 2, how: HowCommand, coverage: CoverageLocal,
		firstAt: start.Format(time.RFC3339)})
	if got, err = svc.JobUsage(ctx, JobUsageOpts{JobID: "jobx"}); err != nil || len(got.Tools) != 1 {
		t.Fatalf("job usage = %+v %v", got, err)
	}
	if b, err = json.Marshal(got.Tools[0]); err != nil {
		t.Fatal(err)
	}
	if want := `{"kind":"tool","name":"jq","coverage":"local","given_runs":0,"used_runs":1,"calls":2}`; string(b) != want {
		t.Fatalf("the item = %s, want %s", b, want)
	}
	// A tool: commands is a list and workspaces is a map, never null.
	uses, err := svc.ToolUses(ctx, UsageOpts{})
	if err != nil || !slices.Equal(toolNames(uses), []string{"jq"}) {
		t.Fatalf("tool uses = %+v %v", uses, err)
	}
	if b, err = json.Marshal(uses[0]); err != nil {
		t.Fatal(err)
	}
	if want := `{"name":"jq","coverage":"local","commands":[],"runs":1,"calls":2,"last_at":"` + start.Format(time.RFC3339) + `","workspaces":{"wx":1}}`; string(b) != want {
		t.Fatalf("the tool = %s, want %s", b, want)
	}
	// A run with no workspace gives an empty map and no null.
	addUsageRun(t, svc, "x2", "jobx", "", start.Add(time.Hour))
	addResources(t, svc, "x2", resourceRow{part: "session:s", kind: ResourceTool, name: "gh", calls: 1, how: HowCommand, coverage: CoverageTrebi,
		firstAt: start.Add(time.Hour).Format(time.RFC3339)})
	if uses, err = svc.ToolUses(ctx, UsageOpts{}); err != nil || len(uses) != 2 {
		t.Fatalf("tool uses = %+v %v", uses, err)
	}
	if b, err = json.Marshal(toolUse(t, uses, "gh")); err != nil {
		t.Fatal(err)
	}
	if want := `{"name":"gh","coverage":"trebi","commands":[],"runs":1,"calls":1,"last_at":"` + start.Add(time.Hour).Format(time.RFC3339) + `","workspaces":{}}`; string(b) != want {
		t.Fatalf("the tool with no workspace = %s, want %s", b, want)
	}
	// A workspace gives empty lists and no null.
	ws, err := svc.WorkspaceUsage(ctx, "no-ws", 0)
	if err != nil {
		t.Fatal(err)
	}
	if b, err = json.Marshal(ws); err != nil || !strings.Contains(string(b), `"runs":0,"skills":[],"connectors":[],"mcp":[],"tools":[]}`) {
		t.Fatalf("a workspace with no run = %s %v", b, err)
	}
	if ws, err = svc.WorkspaceUsage(ctx, "wx", 0); err != nil {
		t.Fatal(err)
	}
	if b, err = json.Marshal(ws.Tools); err != nil || string(b) != `[{"name":"jq","coverage":"local","commands":[],"runs":1,"calls":2,"last_at":"`+start.Format(time.RFC3339)+`","workspaces":{"wx":1}}]` {
		t.Fatalf("the tools of the workspace = %s %v", b, err)
	}
	// The hash of a skill is on the wire.
	addUsageRun(t, svc, "x3", "jobx", "wx", start.Add(2*time.Hour))
	svc.recordGiven(ctx, "x3", 1, LaunchOpts{Skills: []skills.Resolved{
		{Skill: skills.Skill{Name: "deploy", Ref: "global/deploy", Scope: skills.ScopeGlobal, Hash: "h1"}, Used: true},
	}})
	if got, err = svc.JobUsage(ctx, JobUsageOpts{JobID: "jobx"}); err != nil || len(got.Skills) != 1 {
		t.Fatalf("job usage = %+v %v", got, err)
	}
	if b, err = json.Marshal(got.Skills[0]); err != nil {
		t.Fatal(err)
	}
	if want := `{"kind":"skill","name":"deploy","ref":"global/deploy","scope":"global","hash":"h1","given_runs":1,"used_runs":0,"calls":0}`; string(b) != want {
		t.Fatalf("the skill = %s, want %s", b, want)
	}
}

func TestWorkspaceUsageKeepsUsedOnly(t *testing.T) {
	t.Parallel()
	svc, _ := toolsSvc(t)
	ctx := t.Context()
	now := time.Now().UTC()
	day := 24 * time.Hour
	at := func(age time.Duration) string { return now.Add(-age).Format(time.RFC3339) }
	// The launch gives two skills, a connector with an MCP server, a need, and a tool of the set with an MCP server.
	addUsageRun(t, svc, "w1-a", "jw", "w1", now.Add(-day))
	svc.recordGiven(ctx, "w1-a", 1, LaunchOpts{
		Skills: []skills.Resolved{
			{Skill: skills.Skill{Name: "deploy", Ref: "global/deploy", Scope: skills.ScopeGlobal, Path: "/h/skills/deploy"}, Used: true},
			{Skill: skills.Skill{Name: "review", Ref: "job/review", Scope: skills.ScopeJob, Path: "/h/skills/review", Hash: "h-review"}, Used: true},
		},
		Actions: []ConnectorAction{{ID: "con_1", Slug: "plane", Title: "Plane", MCP: &agentwire.MCPServer{Name: "plane"}}},
		Tools:   ToolView{Needs: []string{"gh"}, MCP: []ToolMCP{{Tool: "linear", Server: agentwire.MCPServer{Name: "linear"}}}},
	})
	// deploy and gh stay unused. ls is basic.
	addResources(t, svc, "w1-a",
		resourceRow{part: "session:s", kind: ResourceSkill, name: "review", calls: 1, how: HowSkillRead, firstAt: at(day)},
		resourceRow{part: "session:s", kind: ResourceConnector, name: "con_1", calls: 2, how: HowMCP, exact: true, firstAt: at(day)},
		resourceRow{part: "session:s", kind: ResourceTool, name: "linear", calls: 2, how: HowMCP, exact: true, coverage: CoverageLocal, firstAt: at(day),
			detail: resourceDetail{MCPServer: "linear", MCPTools: []NameCount{{Name: "issue.get", Count: 2}}}},
		resourceRow{part: "session:s", kind: ResourceTool, name: "ls", calls: 5, how: HowCommand, coverage: CoverageBasic, firstAt: at(day)},
	)
	// A second run reads the skill, with an older hash, and calls an MCP server that no tool of the set brings.
	addUsageRun(t, svc, "w1-b", "jw", "w1", now.Add(-2*day))
	svc.recordGiven(ctx, "w1-b", 1, LaunchOpts{Skills: []skills.Resolved{
		{Skill: skills.Skill{Name: "review", Ref: "job/review", Scope: skills.ScopeJob, Path: "/old/skills/review", Hash: "h-old"}, Used: true},
	}})
	addResources(t, svc, "w1-b",
		resourceRow{part: "session:s", kind: ResourceSkill, name: "review", calls: 1, how: HowSkillRead, firstAt: at(2 * day)},
		resourceRow{part: "session:s", kind: ResourceTool, name: "browser", calls: 3, how: HowMCP, coverage: CoverageLocal, firstAt: at(2 * day),
			detail: resourceDetail{MCPServer: "browser"}},
	)
	// A run out of the window and a run of another workspace stay out.
	addUsageRun(t, svc, "w1-c", "jw", "w1", now.Add(-40*day))
	addResources(t, svc, "w1-c", resourceRow{part: "session:s", kind: ResourceSkill, name: "old", calls: 1, how: HowSkillRead, firstAt: at(40 * day)})
	addUsageRun(t, svc, "w2-a", "jw", "w2", now.Add(-day))
	addResources(t, svc, "w2-a", resourceRow{part: "session:s", kind: ResourceSkill, name: "other", calls: 1, how: HowSkillRead, firstAt: at(day)})

	got, err := svc.WorkspaceUsage(ctx, "w1", 30*day)
	if err != nil {
		t.Fatal(err)
	}
	// Since is the start of the window: 30 days before now.
	age := time.Since(got.Since.Add(30 * day))
	if got.WorkspaceID != "w1" || got.Runs != 2 || age < 0 || age > time.Minute {
		t.Fatalf("workspace usage = %+v, since is %s old", got, age)
	}
	if names := usageNames(got.Skills); !slices.Equal(names, []string{"review"}) {
		t.Fatalf("skills = %v, want review only: no run uses deploy", names)
	}
	// The fields of the skill come from the newest run that has them.
	if review := got.Skills[0]; review.Kind != ResourceSkill || review.GivenRuns != 2 || review.UsedRuns != 2 || review.Calls != 2 ||
		review.Ref != "job/review" || review.Scope != skills.ScopeJob || review.Path != "/h/skills/review" || review.Hash != "h-review" {
		t.Fatalf("review = %+v", review)
	}
	if c := usageItem(t, got.Connectors, "con_1"); c.Kind != ResourceConnector || c.GivenRuns != 1 || c.UsedRuns != 1 || c.Calls != 2 || c.Slug != "plane" {
		t.Fatalf("plane = %+v", c)
	}
	if names := usageNames(got.Connectors); !slices.Equal(names, []string{"con_1"}) {
		t.Fatalf("connectors = %v", names)
	}
	// The server of the connector is not an MCP item. The two other servers are.
	if names := usageNames(got.MCP); !slices.Equal(names, []string{"browser", "linear"}) {
		t.Fatalf("mcp = %v", names)
	}
	// linear is a tool of the set: the item names the tool. browser is not.
	if srv := usageItem(t, got.MCP, "browser"); srv.Kind != ResourceTool || srv.GivenRuns != 0 || srv.UsedRuns != 1 || srv.Calls != 3 || srv.Tool != "" {
		t.Fatalf("browser = %+v", srv)
	}
	if srv := usageItem(t, got.MCP, "linear"); srv.Kind != ResourceTool || srv.GivenRuns != 1 || srv.UsedRuns != 1 || srv.Calls != 2 || srv.Tool != "linear" {
		t.Fatalf("linear = %+v", srv)
	}
	// gh is not used and ls is basic. browser is a tool row also.
	if names := toolNames(got.Tools); !slices.Equal(names, []string{"browser", "linear"}) {
		t.Fatalf("tools = %v, want browser and linear", names)
	}
	if linear := toolUse(t, got.Tools, "linear"); linear.Runs != 1 || linear.Calls != 2 || linear.Coverage != CoverageLocal ||
		!reflect.DeepEqual(linear.Workspaces, map[string]int{"w1": 1}) {
		t.Fatalf("linear = %+v", linear)
	}
	// An unknown workspace gives an empty result and no error.
	if got, err = svc.WorkspaceUsage(ctx, "no-ws", 0); err != nil || got.Runs != 0 || len(got.Tools) != 0 || len(got.MCP) != 0 {
		t.Fatalf("the usage of an unknown workspace = %+v %v", got, err)
	}
}

// addUsageRun stores one finished run of a job in a workspace at a
// start time.
func addUsageRun(t *testing.T, svc *Service, id, job, ws string, started time.Time) {
	t.Helper()
	ts := started.UTC().Format(time.RFC3339Nano)
	if _, err := svc.st.DB().Exec(`INSERT INTO runs (id, workspace_id, job_id, status, started_at, ended_at, trace_id, updated_at, harness)
		VALUES (?, ?, ?, 'complete', ?, ?, 'tr', ?, 'claude')`, id, ws, job, ts, ts, ts); err != nil {
		t.Fatal(err)
	}
}

// usageItem gives the item of a list by name.
func usageItem(t *testing.T, list []UsageItem, name string) UsageItem {
	t.Helper()
	i := slices.IndexFunc(list, func(i UsageItem) bool { return i.Name == name })
	if i < 0 {
		t.Fatalf("no item %s in %+v", name, list)
	}
	return list[i]
}

// usageNames lists the names of the items of a list.
func usageNames(list []UsageItem) []string {
	names := make([]string, len(list))
	for i, item := range list {
		names[i] = item.Name
	}
	return names
}

// toolNames lists the names of the tools of a list.
func toolNames(list []ToolUse) []string {
	names := make([]string, len(list))
	for i, tool := range list {
		names[i] = tool.Name
	}
	return names
}

// toolUse gives the tool of a list by name.
func toolUse(t *testing.T, list []ToolUse, name string) ToolUse {
	t.Helper()
	i := slices.IndexFunc(list, func(u ToolUse) bool { return u.Name == name })
	if i < 0 {
		t.Fatalf("no tool %s in %+v", name, list)
	}
	return list[i]
}

// TestUsageFoldsARunOnRead: a finished run with a stored tool event and no
// used set counts in the read of each usage view. The read folds the run.
func TestUsageFoldsARunOnRead(t *testing.T) {
	t.Parallel()
	svc, _ := toolsSvc(t)
	ctx := t.Context()
	now := time.Now().UTC()
	for _, id := range []string{"w1-job", "w1-ws", "w2-tools"} {
		ws := strings.SplitN(id, "-", 2)[0]
		addUsageRun(t, svc, id, "j-"+id, ws, now.Add(-time.Hour))
		finish(t, svc, id, "cli")
		addJQCall(t, svc, id)
		if resourcesAtOf(t, svc, id) != "" {
			t.Fatalf("%s has a used set before the read", id)
		}
	}

	job, err := svc.JobUsage(ctx, JobUsageOpts{JobID: "j-w1-job", WorkspaceID: "w1"})
	if err != nil || job.Runs != 1 || len(job.Tools) != 1 || job.Tools[0].Name != "jq" {
		t.Fatalf("job usage: %+v %v", job, err)
	}
	if resourcesAtOf(t, svc, "w1-job") == "" {
		t.Fatal("the read of the job did not fold its run")
	}

	ws, err := svc.WorkspaceUsage(ctx, "w1", 24*time.Hour)
	// One entry for each tool name, with the count of its runs.
	if err != nil || ws.Runs != 2 || len(ws.Tools) != 1 || ws.Tools[0].Runs != 2 {
		t.Fatalf("workspace usage: %+v %v", ws, err)
	}
	if resourcesAtOf(t, svc, "w1-ws") == "" {
		t.Fatal("the read of the workspace did not fold its run")
	}

	uses, err := svc.ToolUses(ctx, UsageOpts{Since: 24 * time.Hour})
	if err != nil || len(uses) != 1 || uses[0].Name != "jq" || uses[0].Runs != 3 {
		t.Fatalf("tool uses: %+v %v", uses, err)
	}
	if resourcesAtOf(t, svc, "w2-tools") == "" {
		t.Fatal("the read of the tools did not fold its run")
	}
}
