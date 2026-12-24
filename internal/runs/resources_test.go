package runs

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"maps"
	"slices"
	"strconv"
	"strings"
	"testing"
	"time"

	agentwire "github.com/trebi-ai/agent-wire"
	"github.com/trebi-ai/agent-wire/sessionuse"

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
