// The usage of the resources over many runs: the last runs of a job, the
// runs of a window on this machine, and the runs of one workspace. Each
// view joins the parts of one run as Resources does, and then counts the
// runs that give and that use each item.
package runs

import (
	"cmp"
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"slices"
	"strings"
	"time"

	"github.com/trebi-ai/trebi/internal/skills"
	"github.com/trebi-ai/trebi/internal/store"
)

// JobUsageOpts selects the runs of the job usage view.
type JobUsageOpts struct {
	WorkspaceID, JobID string
	// Runs is the count of runs to read, newest first. 0 reads the default
	// count. A count above the maximum reads the maximum.
	Runs int
}

// UsageItem is one skill, connector, or tool over the runs of a read.
// GivenRuns is the count of runs that give the item. UsedRuns is the
// count of runs that use it. Calls is the sum of the calls. Each other
// field comes from the newest run that has it. Hash is the hash of the
// content of a skill.
type UsageItem struct {
	Kind  ResourceKind `json:"kind"`
	Name  string       `json:"name"`
	Ref   string       `json:"ref,omitempty"`
	Scope skills.Scope `json:"scope,omitempty"`
	Path  string       `json:"path,omitempty"`
	Hash  string       `json:"hash,omitempty"`
	ID    string       `json:"id,omitempty"`
	Slug  string       `json:"slug,omitempty"`
	Title string       `json:"title,omitempty"`
	// Tool is the command that a skill is for. On an item of the MCP list
	// of a workspace, it is the tool of the set that brings the server.
	Tool         string   `json:"tool,omitempty"`
	Coverage     Coverage `json:"coverage,omitempty"`
	GivenRuns    int      `json:"given_runs"`
	UsedRuns     int      `json:"used_runs"`
	Calls        int      `json:"calls"`
	ScriptRunner bool     `json:"script_runner,omitempty"`
}

// UsageHintKind is the kind of a hint of the job usage view.
type UsageHintKind string

// UsageHint names one item of the job usage view that needs a look. The
// UI writes the text. ToolRuns is the count of runs that use Tool.
type UsageHint struct {
	Kind      UsageHintKind `json:"kind"`
	ItemKind  ResourceKind  `json:"item_kind"`
	Name      string        `json:"name"`
	Tool      string        `json:"tool,omitempty"`
	GivenRuns int           `json:"given_runs"`
	UsedRuns  int           `json:"used_runs"`
	ToolRuns  int           `json:"tool_runs"`
}

// JobUsage is what the last runs of a job used. Runs is the count of
// runs that the view read. Since is the start of the oldest of them.
type JobUsage struct {
	JobID      string      `json:"job_id"`
	Runs       int         `json:"runs"`
	Since      *time.Time  `json:"since,omitempty"`
	Skills     []UsageItem `json:"skills"`
	Connectors []UsageItem `json:"connectors"`
	Tools      []UsageItem `json:"tools"`
	// BasicTools is the count of basic tools that the runs used. They are
	// not in Tools.
	BasicTools int         `json:"basic_tools"`
	Hints      []UsageHint `json:"hints"`
}

// UsageOpts selects the runs of a window on this machine.
type UsageOpts struct {
	WorkspaceID string
	// Since is the length of the window before now. 0 reads 30 days.
	Since time.Duration
}

// ToolUse is one tool over the runs of a window. The package fields and
// Coverage come from the newest row. Source is <manager>:<package>.
// Runs is the count of runs that used the tool. Calls is the sum of the
// calls. LastAt is the latest first call.
type ToolUse struct {
	Name     string   `json:"name"`
	Manager  string   `json:"manager,omitempty"`
	Package  string   `json:"package,omitempty"`
	Source   string   `json:"source,omitempty"`
	Version  string   `json:"version,omitempty"`
	Path     string   `json:"path,omitempty"`
	Layer    string   `json:"layer,omitempty"`
	Coverage Coverage `json:"coverage,omitempty"`
	// Commands are the commands of the tool. Path is the path of the
	// first of them.
	Commands []CommandCount `json:"commands"`
	Runs     int            `json:"runs"`
	Calls    int            `json:"calls"`
	LastAt   time.Time      `json:"last_at"`
	// Workspaces maps the id of a workspace to its count of runs.
	Workspaces map[string]int `json:"workspaces"`
}

// WorkspaceUsage is what the runs of one workspace used in a window. It
// lists only the items that a run uses: an item that no run uses is not
// a need. Since is the start of the window. Runs is the count of runs
// of the workspace in the window.
type WorkspaceUsage struct {
	WorkspaceID string      `json:"workspace_id"`
	Since       time.Time   `json:"since"`
	Runs        int         `json:"runs"`
	Skills      []UsageItem `json:"skills"`
	Connectors  []UsageItem `json:"connectors"`
	// MCP holds the MCP servers that the runs used and that no connector
	// brings. Name is the server. Tool is the tool of the set that
	// brings it.
	MCP   []UsageItem `json:"mcp"`
	Tools []ToolUse   `json:"tools"`
}

// usageRun is one run of a usage read.
type usageRun struct {
	id, workspace, runtime string
	// startedAt is the RFC3339Nano text of the start of the run.
	startedAt string
	// resourcesAt is valid when the used set of the run is final.
	resourcesAt sql.NullString
}

// usageEntry is one item of a usageTally. source is the source of a
// skill, for the hints. steps is true when a step run gave the item.
type usageEntry struct {
	UsageItem
	source string
	steps  bool
}

// usageTally counts the items over the runs of a read.
type usageTally struct {
	list  []*usageEntry
	byKey map[string]*usageEntry
}

// workspaceTally collects the needs of a workspace over its runs.
type workspaceTally struct {
	// resources are the skills and the connectors. servers are the MCP
	// servers that no connector brings.
	resources, servers usageTally
	tools              toolTally
}

// toolTally joins the tools over the runs of a read into one ToolUse for
// each tool name.
type toolTally struct {
	list   []*ToolUse
	byName map[string]*ToolUse
	// first is the first call of the run that gave the package fields of
	// each tool.
	first map[string]time.Time
}

const (
	// The hints of the job usage view.
	HintUnusedConnector UsageHintKind = "unused_connector"
	HintUnusedSkill     UsageHintKind = "unused_skill"
	HintSkillRarelyRead UsageHintKind = "skill_rarely_read"

	// defaultUsageRuns and maxUsageRuns bound the Runs of a job usage.
	defaultUsageRuns = 30
	maxUsageRuns     = 200
	// defaultUsageSince is the window of ToolUses and of WorkspaceUsage
	// when Since is 0.
	defaultUsageSince = 30 * 24 * time.Hour
	// hintMinRuns is the count of runs that a hint needs. A skill of the
	// hint HintSkillRarelyRead is read in less than 1 of hintMinRuns of
	// the runs that use its tool.
	hintMinRuns = 5
)

// ErrUsage marks a rejected usage request.
var ErrUsage = errors.New("invalid usage request")

// fill takes the value of each empty field from the item of one run.
func (u *UsageItem) fill(r *Resource) {
	u.Ref = cmp.Or(u.Ref, r.Ref)
	u.Scope = cmp.Or(u.Scope, r.Scope)
	u.Path = cmp.Or(u.Path, r.Path)
	u.Hash = cmp.Or(u.Hash, r.Hash)
	u.ID = cmp.Or(u.ID, r.ID)
	u.Slug = cmp.Or(u.Slug, r.Slug)
	u.Title = cmp.Or(u.Title, r.Title)
	u.Tool = cmp.Or(u.Tool, r.Tool)
	u.Coverage = cmp.Or(u.Coverage, r.Coverage)
	u.ScriptRunner = u.ScriptRunner || r.ScriptRunner
}

// add counts the item of one run: the runs that give it, the runs that
// use it, and its calls.
func (t *usageTally) add(r *Resource) *usageEntry {
	key := string(r.Kind) + "/" + r.Name
	e := t.byKey[key]
	if e == nil {
		if t.byKey == nil {
			t.byKey = map[string]*usageEntry{}
		}
		e = &usageEntry{UsageItem: UsageItem{Kind: r.Kind, Name: r.Name}}
		t.list, t.byKey[key] = append(t.list, e), e
	}
	if r.Given {
		e.GivenRuns++
	}
	if r.Used {
		e.UsedRuns++
	}
	e.Calls += r.Count
	e.source = cmp.Or(e.source, r.Source)
	e.fill(r)
	return e
}

// items gives the items of a kind: used_runs down, then by name. A
// basic tool is not in the list.
func (t *usageTally) items(kind ResourceKind) []UsageItem {
	out := []UsageItem{}
	for _, e := range t.list {
		if e.Kind == kind && e.Coverage != CoverageBasic {
			out = append(out, e.UsageItem)
		}
	}
	slices.SortFunc(out, func(a, b UsageItem) int {
		return cmp.Or(cmp.Compare(b.UsedRuns, a.UsedRuns), strings.Compare(a.Name, b.Name))
	})
	return out
}

// basicTools counts the basic tools.
func (t *usageTally) basicTools() int {
	n := 0
	for _, e := range t.list {
		if e.Kind == ResourceTool && e.Coverage == CoverageBasic {
			n++
		}
	}
	return n
}

// hints gives the hints of a job usage: by kind, then given_runs down,
// then by name.
func (t *usageTally) hints() []UsageHint {
	toolRuns := map[string]int{}
	for _, e := range t.list {
		if e.Kind == ResourceTool {
			toolRuns[e.Name] = e.UsedRuns
		}
	}
	out := []UsageHint{}
	for _, e := range t.list {
		if h, ok := e.hint(toolRuns); ok {
			out = append(out, h)
		}
	}
	slices.SortFunc(out, func(a, b UsageHint) int {
		return cmp.Or(strings.Compare(string(a.Kind), string(b.Kind)), cmp.Compare(b.GivenRuns, a.GivenRuns), strings.Compare(a.Name, b.Name))
	})
	return out
}

// hint gives the hint of an entry. toolRuns is the count of runs that
// used each tool. A skill that no run reads gets HintUnusedSkill when
// its source is Trebi, and no other hint. A connector of a step run gets
// none: Trebi does not see the programs that a command runs.
func (e *usageEntry) hint(toolRuns map[string]int) (UsageHint, bool) {
	h := UsageHint{ItemKind: e.Kind, Name: e.Name, GivenRuns: e.GivenRuns, UsedRuns: e.UsedRuns}
	switch {
	case e.GivenRuns < hintMinRuns:
		return h, false
	case e.Kind == ResourceConnector && e.UsedRuns == 0 && !e.steps:
		h.Kind = HintUnusedConnector
	case e.Kind == ResourceSkill && e.source == SkillSourceTrebi && e.UsedRuns == 0:
		h.Kind = HintUnusedSkill
	case e.Kind == ResourceSkill && e.UsedRuns > 0 && toolRuns[e.Tool] >= hintMinRuns && e.UsedRuns*hintMinRuns < toolRuns[e.Tool]:
		h.Kind, h.Tool, h.ToolRuns = HintSkillRarelyRead, e.Tool, toolRuns[e.Tool]
	default:
		return h, false
	}
	return h, true
}

// add counts the items of one run that the run uses. An MCP server that
// a tool row brings and that no used connector of the run brings is one
// item of its own.
func (w *workspaceTally) add(run usageRun, set *resourceSet) {
	var connectorServers []string
	for _, item := range set.list {
		if item.Used && item.Kind == ResourceConnector && item.MCPServer != "" {
			connectorServers = append(connectorServers, item.MCPServer)
		}
	}
	for _, item := range set.list {
		if !item.Used {
			continue
		}
		switch item.Kind {
		case ResourceSkill, ResourceConnector:
			w.resources.add(item)
		case ResourceTool:
			if item.Coverage == CoverageBasic {
				continue
			}
			w.tools.add(run, item)
			if item.MCPServer != "" && !slices.Contains(connectorServers, item.MCPServer) {
				w.servers.add(serverItem(item))
			}
		}
	}
}

// add counts a tool that one run used. The runs come newest first: a run
// gives the package fields when its first call is later than the first
// call of the run that gave them.
func (t *toolTally) add(run usageRun, r *Resource) {
	u := t.byName[r.Name]
	if u == nil {
		if t.byName == nil {
			t.byName, t.first = map[string]*ToolUse{}, map[string]time.Time{}
		}
		u = &ToolUse{Name: r.Name, Commands: []CommandCount{}, Workspaces: map[string]int{}}
		t.list, t.byName[r.Name] = append(t.list, u), u
	}
	u.Runs++
	u.Calls += r.Count
	u.Commands = mergeCommands(u.Commands, r.Commands)
	if run.workspace != "" {
		u.Workspaces[run.workspace]++
	}
	var at time.Time
	if r.FirstAt != nil {
		at = *r.FirstAt
	}
	if prev, ok := t.first[r.Name]; !ok || at.After(prev) {
		t.first[r.Name] = at
		u.Coverage, u.Manager, u.Package, u.Version, u.Layer, u.Source = r.Coverage, r.Manager, r.Package, r.Version, r.Layer, ""
		if r.Manager != "" && r.Package != "" {
			u.Source = r.Manager + ":" + r.Package
		}
	}
}

// uses gives the tools: runs down, then by name.
func (t *toolTally) uses() []ToolUse {
	out := make([]ToolUse, 0, len(t.list))
	for _, u := range t.list {
		u.LastAt = t.first[u.Name]
		if len(u.Commands) > 0 {
			u.Path = u.Commands[0].Path
		}
		out = append(out, *u)
	}
	slices.SortFunc(out, func(a, b ToolUse) int {
		return cmp.Or(cmp.Compare(b.Runs, a.Runs), strings.Compare(a.Name, b.Name))
	})
	return out
}

// usageLimit gives the count of runs that a job usage reads: the default
// for a count that is not above 0, and never more than the maximum.
func usageLimit(n int) int {
	if n <= 0 {
		return defaultUsageRuns
	}
	return min(n, maxUsageRuns)
}

// usageSince gives the length of a window: the default for a length
// that is not above 0.
func usageSince(d time.Duration) time.Duration {
	if d <= 0 {
		return defaultUsageSince
	}
	return d
}

// serverItem gives the MCP item of a tool row that brings a server. The
// item names the server. Its tool is the name of the row when the
// launch gave the row: the row is then a tool of the set.
func serverItem(item *Resource) *Resource {
	server := *item
	server.Name, server.Tool = item.MCPServer, ""
	if item.Given {
		server.Tool = item.Name
	}
	return &server
}

// JobUsage gives what the last runs of a job used: the skills, the
// connectors, and the tools, each with the count of runs that give it
// and the count of runs that use it. It also gives one hint for each
// given item that the runs do not use.
func (s *Service) JobUsage(ctx context.Context, o JobUsageOpts) (*JobUsage, error) {
	if o.JobID == "" {
		return nil, fmt.Errorf("%w: job_id is empty", ErrUsage)
	}
	// A run that no pump folded gets its used set on this read.
	if err := s.foldOnRead(ctx, o.JobID, o.WorkspaceID, time.Time{}); err != nil {
		return nil, fmt.Errorf("job usage %s: %w", o.JobID, err)
	}
	q, args := `SELECT id, workspace_id, runtime, started_at, resources_at FROM runs WHERE job_id = ?`, []any{o.JobID}
	if o.WorkspaceID != "" {
		q, args = q+` AND workspace_id = ?`, append(args, o.WorkspaceID)
	}
	runs, err := s.usageRunList(ctx, q+` ORDER BY started_at DESC, id DESC LIMIT ?`, append(args, usageLimit(o.Runs))...)
	if err != nil {
		return nil, fmt.Errorf("job usage %s: %w", o.JobID, err)
	}
	tally := &usageTally{}
	err = s.foldUsage(ctx, runs, func(run usageRun, set *resourceSet) {
		for _, item := range set.list {
			e := tally.add(item)
			e.steps = e.steps || run.runtime == RuntimeSteps
		}
	})
	if err != nil {
		return nil, fmt.Errorf("job usage %s: %w", o.JobID, err)
	}
	out := &JobUsage{
		JobID: o.JobID, Runs: len(runs), BasicTools: tally.basicTools(),
		Skills: tally.items(ResourceSkill), Connectors: tally.items(ResourceConnector), Tools: tally.items(ResourceTool), Hints: tally.hints(),
	}
	if len(runs) > 0 {
		since := store.ParseTS(runs[len(runs)-1].startedAt)
		out.Since = &since
	}
	return out, nil
}

// ToolUses gives the tools that the runs of a window used on this
// machine, one for each tool name. A basic tool stays out, and so does
// a tool that no run used.
func (s *Service) ToolUses(ctx context.Context, o UsageOpts) ([]ToolUse, error) {
	from := time.Now().UTC().Add(-usageSince(o.Since))
	// The list reads the stored rows only, so a run that no pump folded gets its used set first.
	if err := s.foldOnRead(ctx, "", o.WorkspaceID, from); err != nil {
		return nil, fmt.Errorf("tool uses: %w", err)
	}
	since := from.Format(time.RFC3339Nano)
	q := `SELECT r.id, r.workspace_id, r.runtime, r.started_at, r.resources_at FROM runs r
		WHERE r.started_at >= ? AND EXISTS (SELECT 1 FROM run_resources x WHERE x.run_id = r.id AND x.kind = ?)`
	args := []any{since, string(ResourceTool)}
	if o.WorkspaceID != "" {
		q, args = q+` AND r.workspace_id = ?`, append(args, o.WorkspaceID)
	}
	runs, err := s.usageRunList(ctx, q+` ORDER BY r.started_at DESC, r.id DESC`, args...)
	if err != nil {
		return nil, fmt.Errorf("tool uses: %w", err)
	}
	tally := &toolTally{}
	err = s.foldUsage(ctx, runs, func(run usageRun, set *resourceSet) {
		for _, item := range set.list {
			if item.Kind == ResourceTool && item.Used && item.Coverage != CoverageBasic {
				tally.add(run, item)
			}
		}
	})
	if err != nil {
		return nil, fmt.Errorf("tool uses: %w", err)
	}
	return tally.uses(), nil
}

// WorkspaceUsage gives the needs of one workspace: the skills, the
// connectors, the MCP servers, and the tools that its runs of a window
// used. An item that no run uses is not a need and stays out.
func (s *Service) WorkspaceUsage(ctx context.Context, workspaceID string, since time.Duration) (*WorkspaceUsage, error) {
	from := time.Now().UTC().Add(-usageSince(since))
	if err := s.foldOnRead(ctx, "", workspaceID, from); err != nil {
		return nil, fmt.Errorf("workspace usage %s: %w", workspaceID, err)
	}
	runs, err := s.usageRunList(ctx, `SELECT id, workspace_id, runtime, started_at, resources_at FROM runs
		WHERE workspace_id = ? AND started_at >= ? ORDER BY started_at DESC, id DESC`, workspaceID, from.Format(time.RFC3339Nano))
	if err != nil {
		return nil, fmt.Errorf("workspace usage %s: %w", workspaceID, err)
	}
	tally := &workspaceTally{}
	if err := s.foldUsage(ctx, runs, tally.add); err != nil {
		return nil, fmt.Errorf("workspace usage %s: %w", workspaceID, err)
	}
	return &WorkspaceUsage{
		WorkspaceID: workspaceID, Since: from, Runs: len(runs),
		Skills: tally.resources.items(ResourceSkill), Connectors: tally.resources.items(ResourceConnector), MCP: tally.servers.items(ResourceTool),
		Tools: tally.tools.uses(),
	}, nil
}

// SkillRuns gives the count of runs that started since since and used
// each skill, by the ref of the skill. A skill that the launch of its
// run does not name has no ref and stays out.
func (s *Service) SkillRuns(ctx context.Context, since time.Time) (map[string]int, error) {
	rows, err := s.st.DB().QueryContext(ctx, `SELECT MAX(CASE WHEN x.part LIKE ? THEN x.detail_json END)
		FROM run_resources x JOIN runs r ON r.id = x.run_id
		WHERE r.started_at >= ? AND x.kind = ?
		GROUP BY x.run_id, x.name HAVING SUM(x.calls) > 0`, partLaunch+"%", since.UTC().Format(time.RFC3339Nano), string(ResourceSkill))
	if err != nil {
		return nil, fmt.Errorf("skill runs: %w", err)
	}
	defer rows.Close() //nolint:errcheck // read-only rows
	out := map[string]int{}
	for rows.Next() {
		var launch sql.NullString
		if err := rows.Scan(&launch); err != nil {
			return nil, fmt.Errorf("skill runs: %w", err)
		}
		// The ref of the skill is in the detail of its launch row.
		var d storedDetail
		if json.Unmarshal([]byte(launch.String), &d) != nil || d.Ref == "" {
			continue
		}
		out[d.Ref]++
	}
	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("skill runs: %w", err)
	}
	return out, nil
}

// usageRunList reads the runs of a read, newest first. q selects id,
// workspace_id, runtime, started_at, and resources_at.
func (s *Service) usageRunList(ctx context.Context, q string, args ...any) ([]usageRun, error) {
	rows, err := s.st.DB().QueryContext(ctx, q, args...)
	if err != nil {
		return nil, err
	}
	defer rows.Close() //nolint:errcheck // read-only rows
	var out []usageRun
	for rows.Next() {
		var r usageRun
		if err := rows.Scan(&r.id, &r.workspace, &r.runtime, &r.startedAt, &r.resourcesAt); err != nil {
			return nil, err
		}
		out = append(out, r)
	}
	return out, rows.Err()
}

// foldUsage reads the rows of each run and joins the parts of the run
// as Resources does. It gives the items of each run to add.
func (s *Service) foldUsage(ctx context.Context, runs []usageRun, add func(usageRun, *resourceSet)) error {
	for _, run := range runs {
		// A run that a pump still holds counts what the pump folded in memory.
		rows, err := s.rowsWithLive(ctx, run.id, run.resourcesAt.Valid)
		if err != nil {
			return err
		}
		set := &resourceSet{}
		for _, row := range rows {
			set.add(row)
		}
		add(run, set)
	}
	return nil
}
