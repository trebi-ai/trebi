// The resources of a run: the skills, the connectors, and the tools that
// each launch gave and that the run used. The rows of a run come from its
// parts. A read joins them into one item for each kind and name.
package runs

import (
	"cmp"
	"context"
	"database/sql"
	"encoding/json"
	"fmt"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/trebi-ai/trebi/internal/skills"
	"github.com/trebi-ai/trebi/internal/store"
)

// ResourceKind is the kind of one resource of a run. An MCP server is a tool.
type ResourceKind string

// UseHow is how a run used a resource.
type UseHow string

// Coverage says where a tool comes from. It tells which tools only this
// machine has.
type Coverage string

// NameCount is one name with the count of its calls.
type NameCount struct {
	Name  string `json:"name"`
	Count int    `json:"count"`
}

// CommandCount is one command with its path and the count of its calls.
type CommandCount struct {
	Name  string `json:"name"`
	Path  string `json:"path,omitempty"`
	Count int    `json:"count"`
}

// Resource is one skill, connector, or tool of a run. Kind says which
// fields hold a value.
type Resource struct {
	Kind  ResourceKind `json:"kind"`
	Name  string       `json:"name"`
	Given bool         `json:"given"`
	Used  bool         `json:"used"`
	How   UseHow       `json:"how,omitempty"`
	Exact bool         `json:"exact,omitempty"`
	Count int          `json:"count"`
	// FirstAt is the time of the first call. Coverage is the state of a
	// tool.
	FirstAt  *time.Time `json:"first_at,omitempty"`
	Coverage Coverage   `json:"coverage,omitempty"`
	resourceDetail
}

// resourceDetail holds the fields of one kind of resource.
type resourceDetail struct {
	// Skill fields. Tool is the command that the skill is for. Connector
	// is the connection that brings the skill.
	Ref       string       `json:"ref,omitempty"`
	Scope     skills.Scope `json:"scope,omitempty"`
	Source    string       `json:"source,omitempty"`
	Path      string       `json:"path,omitempty"`
	Tool      string       `json:"tool,omitempty"`
	Connector string       `json:"connector,omitempty"`
	// Connector fields. Operations are the calls through Trebi, by
	// operation. BinDir is the folder of the programs of the connector; it
	// is not on the wire.
	ID         string         `json:"id,omitempty"`
	Slug       string         `json:"slug,omitempty"`
	Title      string         `json:"title,omitempty"`
	Operations []NameCount    `json:"operations,omitempty"`
	MCPServer  string         `json:"mcp_server,omitempty"`
	MCPTools   []NameCount    `json:"mcp_tools,omitempty"`
	Commands   []CommandCount `json:"commands,omitempty"`
	BinDir     string         `json:"-"`
	// Tool fields. MCPServer is the server that brings the tool. MCPTools
	// are the tools of that server that the run called.
	Manager      string `json:"manager,omitempty"`
	Package      string `json:"package,omitempty"`
	Version      string `json:"version,omitempty"`
	Layer        string `json:"layer,omitempty"`
	ScriptRunner bool   `json:"script_runner,omitempty"`
}

// storedDetail is the detail_json of a row: the fields of the kind, and
// bin_dir, which the wire leaves out. A skill row fills the skill fields,
// a connector row the connector fields, and a tool row the tool fields.
type storedDetail struct {
	resourceDetail
	BinDir string `json:"bin_dir,omitempty"`
}

// ResourceSummary counts the resources of one run.
type ResourceSummary struct {
	SkillsGiven     int `json:"skills_given"`
	SkillsUsed      int `json:"skills_used"`
	ConnectorsGiven int `json:"connectors_given"`
	ConnectorsUsed  int `json:"connectors_used"`
	// Tools counts the used tools that are not basic. ToolsLocal is the
	// part of them that only this machine has.
	Tools      int `json:"tools"`
	ToolsBasic int `json:"tools_basic"`
	ToolsLocal int `json:"tools_local"`
}

// RunResources is the resources of one run. Live means that the run has a
// session now. Complete means that the used set is final. Partial means
// that a part came from cut inputs. Each list holds one item for each
// name, in the order of the row that first names it.
type RunResources struct {
	RunID      string          `json:"run_id"`
	Live       bool            `json:"live"`
	Complete   bool            `json:"complete"`
	Partial    bool            `json:"partial"`
	Summary    ResourceSummary `json:"summary"`
	Skills     []Resource      `json:"skills"`
	Connectors []Resource      `json:"connectors"`
	Tools      []Resource      `json:"tools"`

	rows int // the rows that made this set; not on the wire
}

// resourceRow is one row of run_resources. firstAt is RFC3339Nano, or
// empty for NULL. detail holds the fields of the kind of the row.
type resourceRow struct {
	runID, part, name string
	kind              ResourceKind
	given             bool
	calls             int
	how               UseHow
	exact             bool
	coverage          Coverage
	firstAt           string
	detail            resourceDetail
}

// resourceSet joins the rows of the parts of a run into one item for each
// kind and name.
type resourceSet struct {
	list  []*Resource
	byKey map[string]*Resource
	// howCalls is the count of the part that gave the how of each item.
	howCalls map[string]int
}

// The kinds of a resource.
const (
	ResourceSkill     ResourceKind = "skill"
	ResourceConnector ResourceKind = "connector"
	ResourceTool      ResourceKind = "tool"
)

// The ways that a run uses a resource.
const (
	HowSkillTool UseHow = "skill_tool" // a tool call of the skill
	HowSkillRead UseHow = "skill_read" // a read of SKILL.md
	HowMCP       UseHow = "mcp"        // a call of an MCP server
	HowTrebi     UseHow = "trebi"      // a call that goes through Trebi
	HowCommand   UseHow = "command"    // a command of the connector
)

// The coverage states of a tool.
const (
	CoverageWorkspace Coverage = "workspace" // the tool file of the workspace names it
	CoverageTrebi     Coverage = "trebi"     // Trebi brings it
	CoverageLocal     Coverage = "local"     // only this machine has it
	CoverageBasic     Coverage = "basic"     // a basic tool of the system
)

// The sources of a skill. They are plain strings: the source of a tool is
// the lock source or <manager>:<package>.
const (
	SkillSourceTrebi     = "trebi"     // the skill index of Trebi
	SkillSourceToolbed   = "toolbed"   // a tool of the set
	SkillSourceConnector = "connector" // a connector or an app
	SkillSourceHarness   = "harness"   // a skill that the harness found by itself
)

// A part names where the rows of a run come from.
const (
	partLaunch = "launch:" // launch:<turn>
	partEvents = "events"  // the stored tool rows of an old run
	partTrebi  = "trebi:"  // trebi:<operation>
	partLive   = "live"    // the fold in memory of a running session
)

// insertResource adds one row of run_resources.
const insertResource = `INSERT INTO run_resources (run_id, part, kind, name, given, calls, how, exact, coverage, first_at, detail_json)
	VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?)`

// NoteThroughTrebi counts one call that a run sends through Trebi, such as
// a channel send or an email. The count is exact. An error goes to the log:
// a count never fails the call.
func (s *Service) NoteThroughTrebi(ctx context.Context, runID, connector, op string) {
	if runID == "" || connector == "" || op == "" {
		return
	}
	now := time.Now().UTC().Format(time.RFC3339Nano)
	_, err := s.st.DB().ExecContext(ctx, `INSERT INTO run_resources (run_id, part, kind, name, calls, how, exact, first_at)
		VALUES (?, ?, ?, ?, 1, ?, 1, ?)
		ON CONFLICT (run_id, part, kind, name) DO UPDATE SET calls = run_resources.calls + excluded.calls`,
		runID, partTrebi+op, string(ResourceConnector), connector, string(HowTrebi), now)
	if err != nil {
		s.log.WarnContext(ctx, "run resources", "run_id", runID, "err", err)
	}
}

// Resources gives the skills, the connectors, and the tools of one run:
// what its launches gave and what its parts used. An unknown run gives
// sql.ErrNoRows.
func (s *Service) Resources(ctx context.Context, runID string) (*RunResources, error) {
	var resourcesAt sql.NullString
	if err := s.st.DB().QueryRowContext(ctx, `SELECT resources_at FROM runs WHERE id = ?`, runID).Scan(&resourcesAt); err != nil {
		return nil, fmt.Errorf("resources of run %s: %w", runID, err)
	}
	rows, err := s.resourceRows(ctx, runID)
	if err != nil {
		return nil, err
	}
	for _, r := range s.liveUses(runID) {
		r.part = partLive
		rows = append(rows, r)
	}
	out := &RunResources{
		RunID: runID, Complete: resourcesAt.Valid, Live: s.cliRunFor(runID) != nil,
		Skills: []Resource{}, Connectors: []Resource{}, Tools: []Resource{},
	}
	set := &resourceSet{}
	for _, r := range rows {
		out.Partial = out.Partial || r.part == partEvents
		set.add(r)
	}
	for _, item := range set.list {
		switch item.Kind {
		case ResourceSkill:
			out.Skills = append(out.Skills, *item)
		case ResourceConnector:
			out.Connectors = append(out.Connectors, *item)
		case ResourceTool:
			out.Tools = append(out.Tools, *item)
		}
	}
	out.Summary = set.summary()
	out.rows = len(rows)
	return out, nil
}

// UsedSummary gives the summary of the resources of one run, for the read
// of a run. It gives nil when the run has no row, so that the read can
// leave the field out.
func (s *Service) UsedSummary(ctx context.Context, runID string) (*ResourceSummary, error) {
	res, err := s.Resources(ctx, runID)
	if err != nil || res.rows == 0 {
		return nil, err
	}
	return &res.Summary, nil
}

// liveUses gives the rows of the fold in memory of the running session of
// the run. A later step fills it from the fold of the pump.
func (s *Service) liveUses(runID string) []resourceRow {
	return nil
}

// recordGiven stores the given set of one launch as the rows of its part,
// launch:<turn>. The rows of a second launch of the turn replace the first
// ones. The used set of the run is open again: resources_at is NULL. An
// error goes to the log: a launch goes on.
func (s *Service) recordGiven(ctx context.Context, runID string, turn int, opts LaunchOpts) {
	rows := givenRows(opts)
	part := partLaunch + strconv.Itoa(turn)
	err := s.st.WithTx(ctx, func(tx *sql.Tx) error {
		if _, err := tx.ExecContext(ctx, `DELETE FROM run_resources WHERE run_id = ? AND part = ?`, runID, part); err != nil {
			return err
		}
		for _, r := range rows {
			r.runID, r.part = runID, part
			if err := r.insert(ctx, tx); err != nil {
				return err
			}
		}
		_, err := tx.ExecContext(ctx, `UPDATE runs SET resources_at = NULL WHERE id = ?`, runID)
		return err
	})
	if err != nil {
		s.log.WarnContext(ctx, "run resources", "run_id", runID, "err", err)
	}
}

// resourceRows reads the stored rows of a run in the order of the merge.
func (s *Service) resourceRows(ctx context.Context, runID string) ([]resourceRow, error) {
	q, err := s.st.DB().QueryContext(ctx, `SELECT part, kind, name, given, calls, how, exact, coverage, first_at, detail_json
		FROM run_resources WHERE run_id = ? ORDER BY part, kind, name`, runID)
	if err != nil {
		return nil, fmt.Errorf("resources of run %s: %w", runID, err)
	}
	defer q.Close() //nolint:errcheck // read-only rows
	var out []resourceRow
	for q.Next() {
		var r resourceRow
		var kind, how, coverage, raw string
		var given, exact int
		var first sql.NullString
		if err := q.Scan(&r.part, &kind, &r.name, &given, &r.calls, &how, &exact, &coverage, &first, &raw); err != nil {
			return nil, fmt.Errorf("resources of run %s: %w", runID, err)
		}
		r.runID, r.kind, r.how, r.coverage = runID, ResourceKind(kind), UseHow(how), Coverage(coverage)
		r.given, r.exact, r.firstAt = given != 0, exact != 0, first.String
		var d storedDetail
		_ = json.Unmarshal([]byte(raw), &d) // a bad row has an empty detail
		r.detail, r.detail.BinDir = d.resourceDetail, d.BinDir
		out = append(out, r)
	}
	slices.SortStableFunc(out, func(a, b resourceRow) int { return cmp.Compare(resourceRank(a.part), resourceRank(b.part)) })
	return out, q.Err()
}

// merge joins the fields of another part: the lists join by name, and an
// empty field takes the value of the other part.
func (d *resourceDetail) merge(o resourceDetail) {
	d.Ref = cmp.Or(d.Ref, o.Ref)
	d.Scope = cmp.Or(d.Scope, o.Scope)
	d.Source = cmp.Or(d.Source, o.Source)
	d.Path = cmp.Or(d.Path, o.Path)
	d.Tool = cmp.Or(d.Tool, o.Tool)
	d.Connector = cmp.Or(d.Connector, o.Connector)
	d.ID = cmp.Or(d.ID, o.ID)
	d.Slug = cmp.Or(d.Slug, o.Slug)
	d.Title = cmp.Or(d.Title, o.Title)
	d.MCPServer = cmp.Or(d.MCPServer, o.MCPServer)
	d.BinDir = cmp.Or(d.BinDir, o.BinDir)
	d.Manager = cmp.Or(d.Manager, o.Manager)
	d.Package = cmp.Or(d.Package, o.Package)
	d.Version = cmp.Or(d.Version, o.Version)
	d.Layer = cmp.Or(d.Layer, o.Layer)
	d.ScriptRunner = d.ScriptRunner || o.ScriptRunner
	d.Operations = mergeCounts(d.Operations, o.Operations)
	d.MCPTools = mergeCounts(d.MCPTools, o.MCPTools)
	d.Commands = mergeCommands(d.Commands, o.Commands)
}

// key names the item of the row: its kind and its name.
func (r resourceRow) key() string { return string(r.kind) + "/" + r.name }

// insert adds the row to tx.
func (r resourceRow) insert(ctx context.Context, tx *sql.Tx) error {
	detail, err := json.Marshal(storedDetail{resourceDetail: r.detail, BinDir: r.detail.BinDir})
	if err != nil {
		return err
	}
	_, err = tx.ExecContext(ctx, insertResource, r.runID, r.part, string(r.kind), r.name, boolInt(r.given), r.calls,
		string(r.how), boolInt(r.exact), string(r.coverage), store.NullStr(r.firstAt), string(detail))
	return err
}

// count adds the calls of a part and keeps the earliest first time.
func (r *Resource) count(calls int, firstAt string) {
	r.Count += calls
	r.Used = r.Count > 0
	if firstAt == "" {
		return
	}
	t := store.ParseTS(firstAt)
	if r.FirstAt == nil || t.Before(*r.FirstAt) {
		r.FirstAt = &t
	}
}

// add joins one row into its item. The calls add up, and a part that gives
// the item makes it given. How comes from the part with the most calls.
func (set *resourceSet) add(row resourceRow) {
	if op, ok := strings.CutPrefix(row.part, partTrebi); ok && row.kind == ResourceConnector {
		set.addThrough(row, op)
		return
	}
	key := row.key()
	item := set.item(key, row.kind, row.name)
	item.Given = item.Given || row.given
	item.Coverage = cmp.Or(item.Coverage, row.coverage)
	if row.how != "" && (item.How == "" || row.calls > set.howCalls[key]) {
		item.How, item.Exact, set.howCalls[key] = row.how, row.exact, row.calls
	}
	item.merge(row.detail)
	item.count(row.calls, row.firstAt)
}

// addThrough joins a row of a call through Trebi into the connector that
// it names, by id or by slug. The item then says how trebi, and the call
// is exact, because Trebi counted it. A connector that no launch gave is
// an item of its own.
func (set *resourceSet) addThrough(row resourceRow, op string) {
	var item *Resource
	for _, c := range set.list {
		if c.Kind == ResourceConnector && (c.Name == row.name || c.ID == row.name || c.Slug == row.name) {
			item = c
			break
		}
	}
	if item == nil {
		item = set.item(row.key(), row.kind, row.name)
	}
	item.Operations = mergeCounts(item.Operations, []NameCount{{Name: op, Count: row.calls}})
	item.How, item.Exact = HowTrebi, true
	item.count(row.calls, row.firstAt)
}

// summary counts the items of the set.
func (set *resourceSet) summary() ResourceSummary {
	var sum ResourceSummary
	for _, item := range set.list {
		switch item.Kind {
		case ResourceSkill:
			if item.Given {
				sum.SkillsGiven++
			}
			if item.Used {
				sum.SkillsUsed++
			}
		case ResourceConnector:
			if item.Given {
				sum.ConnectorsGiven++
			}
			if item.Used {
				sum.ConnectorsUsed++
			}
		case ResourceTool:
			if !item.Used {
				continue
			}
			if item.Coverage == CoverageBasic {
				sum.ToolsBasic++
			} else {
				sum.Tools++
			}
			if item.Coverage == CoverageLocal {
				sum.ToolsLocal++
			}
		}
	}
	return sum
}

// item gives the item of a key. When the set has no item for the key, it
// makes one at the end of its list.
func (set *resourceSet) item(key string, kind ResourceKind, name string) *Resource {
	if item, ok := set.byKey[key]; ok {
		return item
	}
	if set.byKey == nil {
		set.byKey, set.howCalls = map[string]*Resource{}, map[string]int{}
	}
	item := &Resource{Kind: kind, Name: name}
	set.list = append(set.list, item)
	set.byKey[key] = item
	return item
}

// givenRows are the given set of one launch. An item of a kind and name
// that is in the set already stays out: the first source wins, as in
// requestSkills.
func givenRows(opts LaunchOpts) []resourceRow {
	var rows []resourceRow
	taken := map[string]bool{}
	add := func(r resourceRow) {
		if r.name != "" && !taken[r.key()] {
			taken[r.key()] = true
			rows = append(rows, r)
		}
	}
	for _, a := range opts.Actions {
		d := resourceDetail{ID: a.ID, Slug: a.Slug, Title: a.Title, BinDir: a.BinDir}
		if a.MCP != nil {
			d.MCPServer = a.MCP.Name
		}
		for _, c := range a.Commands {
			d.Commands = append(d.Commands, CommandCount{Name: c})
		}
		add(resourceRow{kind: ResourceConnector, name: cmp.Or(a.ID, a.Slug), given: true, detail: d})
		add(resourceRow{kind: ResourceSkill, name: a.Skill, given: true,
			detail: resourceDetail{Source: SkillSourceConnector, Path: a.SkillDir, Connector: a.ID}})
	}
	for _, r := range usedSkills(opts.Skills) {
		d := resourceDetail{Ref: r.Ref, Scope: r.Scope, Source: SkillSourceTrebi, Path: r.Path}
		for _, req := range r.Requires {
			if req.Kind == "bin" {
				d.Tool = req.Name
			}
		}
		add(resourceRow{kind: ResourceSkill, name: r.Name, given: true, detail: d})
	}
	for _, sk := range opts.Tools.Skills {
		add(resourceRow{kind: ResourceSkill, name: sk.Name, given: true, detail: resourceDetail{Source: SkillSourceToolbed, Path: sk.Dir}})
	}
	for _, n := range opts.Tools.Needs {
		add(resourceRow{kind: ResourceTool, name: n, given: true, coverage: CoverageWorkspace})
	}
	// A tool of the set that brings an MCP server is one row with its need.
	for _, m := range opts.Tools.MCP {
		name := cmp.Or(m.Tool, m.Server.Name)
		i := slices.IndexFunc(rows, func(o resourceRow) bool { return o.kind == ResourceTool && o.name == name })
		if i < 0 {
			add(resourceRow{kind: ResourceTool, name: name, given: true, detail: resourceDetail{MCPServer: m.Server.Name}})
			continue
		}
		rows[i].detail.MCPServer = cmp.Or(rows[i].detail.MCPServer, m.Server.Name)
	}
	return rows
}

// resourceRank orders the parts of a run for a read: the launches first,
// so that the fields of the given set win, and the calls through Trebi
// last, so that each one finds the connector that it names.
func resourceRank(part string) int {
	switch {
	case strings.HasPrefix(part, partLaunch):
		return 0
	case strings.HasPrefix(part, partTrebi):
		return 2
	}
	return 1
}

// mergeCounts joins two lists by name: an entry of the same name adds its
// count.
func mergeCounts(list []NameCount, add []NameCount) []NameCount {
	for _, a := range add {
		if i := slices.IndexFunc(list, func(e NameCount) bool { return e.Name == a.Name }); i >= 0 {
			list[i].Count += a.Count
			continue
		}
		list = append(list, a)
	}
	return list
}

// mergeCommands joins two lists by name: an entry of the same name adds
// its count, and an empty path takes the other path.
func mergeCommands(list []CommandCount, add []CommandCount) []CommandCount {
	for _, a := range add {
		if i := slices.IndexFunc(list, func(e CommandCount) bool { return e.Name == a.Name }); i >= 0 {
			list[i].Count += a.Count
			list[i].Path = cmp.Or(list[i].Path, a.Path)
			continue
		}
		list = append(list, a)
	}
	return list
}
