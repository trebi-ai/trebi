package runs

import (
	"encoding/json"
	"errors"
	"fmt"
	"slices"
	"testing"
	"time"

	"github.com/trebi-ai/trebi/internal/skills"
)

func TestJobUsageCountsRuns(t *testing.T) {
	t.Parallel()
	svc, _ := toolsSvc(t)
	ctx := t.Context()
	start := time.Date(2026, 12, 1, 10, 0, 0, 0, time.UTC)
	at := func(i int) string { return start.Add(time.Duration(i) * time.Hour).Format(time.RFC3339) }
	given := LaunchOpts{
		Skills: []skills.Resolved{{Skill: skills.Skill{Name: "deploy", Ref: "global/deploy", Scope: skills.ScopeGlobal, Path: "/h/skills/deploy"}, Used: true}},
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
		skill.Ref != "global/deploy" || skill.Scope != skills.ScopeGlobal || skill.Path != "/h/skills/deploy" {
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
}

// TestJobUsageRunsLimit proves that the view reads the newest runs only.
func TestJobUsageRunsLimit(t *testing.T) {
	t.Parallel()
	svc, _ := toolsSvc(t)
	start := time.Date(2026, 12, 1, 10, 0, 0, 0, time.UTC)
	for i := range 40 {
		id := fmt.Sprintf("j2-%02d", i)
		addUsageRun(t, svc, id, "job2", "w1", start.Add(time.Duration(i)*time.Minute))
		// The 10 oldest runs read another skill.
		name := "fresh"
		if i < 10 {
			name = "stale"
		}
		addResources(t, svc, id, resourceRow{part: "session:s", kind: ResourceSkill, name: name, calls: 1, how: HowSkillRead, firstAt: start.Format(time.RFC3339)})
	}
	got, err := svc.JobUsage(t.Context(), JobUsageOpts{JobID: "job2", Runs: 30})
	if err != nil {
		t.Fatal(err)
	}
	oldest := start.Add(10 * time.Minute)
	if got.Runs != 30 || got.Since == nil || !got.Since.Equal(oldest) || !slices.Equal(usageNames(got.Skills), []string{"fresh"}) {
		t.Fatalf("job usage = %+v, want the newest 30 runs since %s", got, oldest)
	}
}

func TestJobUsageSkillRarelyRead(t *testing.T) {
	t.Parallel()
	svc, _ := toolsSvc(t)
	ctx := t.Context()
	start := time.Date(2026, 12, 1, 10, 0, 0, 0, time.UTC)
	need := []skills.SkillRequirement{{Name: "acme-cli", Kind: "bin"}}
	given := LaunchOpts{Skills: []skills.Resolved{
		{Skill: skills.Skill{Name: "acme", Ref: "global/acme", Scope: skills.ScopeGlobal, Requires: need}, Used: true},
		// A second skill for the same tool. No run reads it.
		{Skill: skills.Skill{Name: "acme-adv", Ref: "global/acme-adv", Scope: skills.ScopeGlobal, Requires: need}, Used: true},
	}}
	for i := range 10 {
		id := fmt.Sprintf("j3-%d", i)
		addUsageRun(t, svc, id, "job3", "w1", start.Add(time.Duration(i)*time.Hour))
		svc.recordGiven(ctx, id, 1, given)
		at := start.Add(time.Duration(i) * time.Hour).Format(time.RFC3339)
		rows := []resourceRow{{part: "session:s", kind: ResourceTool, name: "acme-cli", calls: 2, how: HowCommand, coverage: CoverageLocal, firstAt: at}}
		// The first run reads the skill.
		if i == 0 {
			rows = append(rows, resourceRow{part: "session:s", kind: ResourceSkill, name: "acme", calls: 1, how: HowSkillRead, firstAt: at})
		}
		addResources(t, svc, id, rows...)
	}
	got, err := svc.JobUsage(ctx, JobUsageOpts{JobID: "job3"})
	if err != nil {
		t.Fatal(err)
	}
	// A skill that no run reads gets unused_skill only.
	want := []UsageHint{
		{Kind: HintSkillRarelyRead, ItemKind: ResourceSkill, Name: "acme", Tool: "acme-cli", GivenRuns: 10, UsedRuns: 1, ToolRuns: 10},
		{Kind: HintUnusedSkill, ItemKind: ResourceSkill, Name: "acme-adv", GivenRuns: 10},
	}
	if !slices.Equal(got.Hints, want) {
		t.Fatalf("hints = %+v, want %+v", got.Hints, want)
	}
	if skill := usageItem(t, got.Skills, "acme"); skill.Tool != "acme-cli" || skill.GivenRuns != 10 || skill.UsedRuns != 1 {
		t.Fatalf("acme = %+v", skill)
	}
}

func TestJobUsageErrors(t *testing.T) {
	t.Parallel()
	svc, _ := toolsSvc(t)
	ctx := t.Context()
	if got, err := svc.JobUsage(ctx, JobUsageOpts{}); !errors.Is(err, ErrUsage) || got != nil {
		t.Fatalf("a job usage with no job: %+v %v, want ErrUsage", got, err)
	}
	start := time.Date(2026, 12, 1, 10, 0, 0, 0, time.UTC)
	for i := range 205 {
		addUsageRun(t, svc, fmt.Sprintf("j4-%03d", i), "job4", "w1", start.Add(time.Duration(i)*time.Second))
	}
	// Runs reads at most 200 runs: the newest 200.
	got, err := svc.JobUsage(ctx, JobUsageOpts{JobID: "job4", Runs: 500})
	if err != nil || got.Runs != 200 || got.Since == nil || !got.Since.Equal(start.Add(5*time.Second)) {
		t.Fatalf("job usage = %+v %v, want 200 runs", got, err)
	}
	// The workspace filter keeps the runs of one workspace.
	for i := range 3 {
		addUsageRun(t, svc, fmt.Sprintf("j5-a%d", i), "job5", "w1", start.Add(time.Duration(i)*time.Hour))
	}
	for i := range 2 {
		addUsageRun(t, svc, fmt.Sprintf("j5-b%d", i), "job5", "w2", start.Add(time.Duration(i)*time.Hour))
	}
	if got, err = svc.JobUsage(ctx, JobUsageOpts{JobID: "job5", WorkspaceID: "w2"}); err != nil || got.Runs != 2 ||
		got.Since == nil || !got.Since.Equal(start) {
		t.Fatalf("job usage of w2 = %+v %v, want 2 runs", got, err)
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
	start := time.Date(2026, 12, 1, 10, 0, 0, 0, time.UTC)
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
