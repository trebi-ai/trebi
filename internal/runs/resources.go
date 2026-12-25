// The resources of a run: the skills, the connectors, and the tools that
// each launch gave and that the run used. The rows of a run come from its
// parts. A read joins them into one item for each kind and name.
//
// The used set comes from the fold of agent-wire over the tool calls of a
// session. The pump of a cli run folds while the session streams and
// stores the rows of the session at its end. A housekeeping pass folds
// the runs that no pump folded: a pane run from its vendor transcript,
// and a cli run from before the fold from its stored tool rows.
package runs

import (
	"bytes"
	"cmp"
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"time"

	agentwire "github.com/trebi-ai/agent-wire"
	"github.com/trebi-ai/agent-wire/sessionuse"
	"github.com/trebi-ai/trebi/internal/agentcli"
	"github.com/trebi-ai/trebi/internal/home"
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
	Hash      string       `json:"hash,omitempty"`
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

// storedToolCall is one tool call of a stored source: a tool row of a run
// from before the fold, or a call of a vendor transcript.
type storedToolCall struct {
	id, name, kind, input, output, status string
	at                                    time.Time
}

// callFacts are the facts of a tool call that the fold reads.
type callFacts struct{ command, dir, file, skill string }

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
	partLaunch     = "launch:"    // launch:<turn>
	partSession    = "session:"   // session:<visor session id>
	partEvents     = "events"     // the stored tool rows of a run from before the fold
	partTranscript = "transcript" // the vendor transcript of a pane run
	partTrebi      = "trebi:"     // trebi:<operation>
	partLive       = "live"       // the fold in memory of a running session
)

// foldWindow is how long after its start that the housekeeping fold takes
// a finished run. An older run waits for a read or for a prune.
const foldWindow = 30 * 24 * time.Hour

// foldStatuses are the runs that the housekeeping fold closes: each
// terminal status. A new turn of a parked run opens its used set again.
const foldStatuses = `'complete','failed','exited','skipped','timed_out','parked'`

// insertResource adds one row of run_resources.
const insertResource = `INSERT INTO run_resources (run_id, part, kind, name, given, calls, how, exact, coverage, first_at, detail_json)
	VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?)`

// resourcesFinal sets the time when the used set of a run is final.
const resourcesFinal = `UPDATE runs SET resources_at = ? WHERE id = ?`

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
// what its launches gave and what its parts used. The first read of a
// finished run that no pump folded folds it, with no wait for the
// housekeeping pass. An unknown run gives sql.ErrNoRows.
func (s *Service) Resources(ctx context.Context, runID string) (*RunResources, error) {
	var resourcesAt sql.NullString
	if err := s.st.DB().QueryRowContext(ctx, `SELECT resources_at FROM runs WHERE id = ?`, runID).Scan(&resourcesAt); err != nil {
		return nil, fmt.Errorf("resources of run %s: %w", runID, err)
	}
	if !resourcesAt.Valid {
		final, err := s.foldedOnRead(ctx, runID)
		if err != nil {
			return nil, err
		}
		resourcesAt.Valid = final
	}
	rows, err := s.rowsWithLive(ctx, runID, resourcesAt.Valid)
	if err != nil {
		return nil, err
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

// foldedOnRead folds a finished run that no pump folded, so that its
// first read shows its uses with no wait for the housekeeping pass. final
// is true when the used set of the run is final after the call.
func (s *Service) foldedOnRead(ctx context.Context, runID string) (final bool, err error) {
	if s.cliRunFor(runID) != nil {
		return false, nil
	}
	run, err := s.Get(ctx, runID)
	if err != nil {
		return false, fmt.Errorf("resources of run %s: %w", runID, err)
	}
	if !run.Status.IsTerminal() {
		return false, nil
	}
	if err := s.foldRun(ctx, run); err != nil {
		s.log.WarnContext(ctx, "run resources", "run_id", runID, "err", err)
		return false, nil
	}
	return true, nil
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

// rowsWithLive gives the stored rows of a run and, while its used set is
// not final, the rows of the fold in memory of its pump. The fold of the
// pump covers the whole session: its rows take the place of the stored
// rows of that session, so a read after an attach never counts a call two
// times.
func (s *Service) rowsWithLive(ctx context.Context, runID string, final bool) ([]resourceRow, error) {
	rows, err := s.resourceRows(ctx, runID)
	if err != nil || final {
		return rows, err
	}
	live := s.liveUses(runID)
	if len(live) == 0 {
		return rows, nil
	}
	part := live[0].part
	rows = slices.DeleteFunc(rows, func(r resourceRow) bool { return r.part == part })
	for _, r := range live {
		r.part = partLive
		rows = append(rows, r)
	}
	return rows, nil
}

// liveUses gives the rows of the fold in memory of the session of a
// running run, with the part of that session. It writes nothing. A run
// with no pump gives nil, and so does a pump that released its fold.
func (s *Service) liveUses(runID string) []resourceRow {
	cr := s.cliRunFor(runID)
	if cr == nil {
		return nil
	}
	u := cr.usesSnapshot()
	if len(u.Skills)+len(u.Servers)+len(u.Commands) == 0 {
		return nil
	}
	run, err := s.Get(context.Background(), runID)
	if err != nil {
		s.log.Warn("run resources", "run_id", runID, "err", err)
		return nil
	}
	return s.mapUses(context.Background(), run, u, cr.usesPart())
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

// saveRows replaces the rows of one part of a run in one transaction.
// When final is true, the used set of the run is final: resources_at is
// set to now.
func (s *Service) saveRows(ctx context.Context, runID, part string, rows []resourceRow, final bool) error {
	return s.st.WithTx(ctx, func(tx *sql.Tx) error {
		if _, err := tx.ExecContext(ctx, `DELETE FROM run_resources WHERE run_id = ? AND part = ?`, runID, part); err != nil {
			return err
		}
		for _, r := range rows {
			r.runID, r.part = runID, part
			if err := r.insert(ctx, tx); err != nil {
				return err
			}
		}
		if !final {
			return nil
		}
		_, err := tx.ExecContext(ctx, resourcesFinal, time.Now().UTC().Format(time.RFC3339Nano), runID)
		return err
	})
}

// skillDirs gives the folders that hold the skills that the session of a
// run can read: the parent folders of its given skills, the skills of
// Trebi, and the skills of the toolbed home. The fold maps a read of a
// SKILL.md below one of them to the name of the skill.
func (s *Service) skillDirs(ctx context.Context, runID string) []string {
	rows, err := s.resourceRows(ctx, runID)
	if err != nil {
		s.log.WarnContext(ctx, "run resources", "run_id", runID, "err", err)
	}
	var dirs []string
	add := func(dir string) {
		if dir == "" {
			return
		}
		if dir = filepath.Clean(dir); !slices.Contains(dirs, dir) {
			dirs = append(dirs, dir)
		}
	}
	for _, r := range launchRows(rows) {
		if r.kind == ResourceSkill && r.detail.Path != "" {
			add(filepath.Dir(r.detail.Path))
		}
	}
	add(home.SkillsDir())
	add(filepath.Join(home.ToolbedDir(), "skills"))
	return dirs
}

// foldOptions gives the options of the fold of one session of run: its
// work folder, the skill folders, the given skills with their folders,
// and the names of the MCP servers that its launches gave.
func (s *Service) foldOptions(ctx context.Context, run *Run) sessionuse.Options {
	rows, err := s.resourceRows(ctx, run.ID)
	if err != nil {
		s.log.WarnContext(ctx, "run resources", "run_id", run.ID, "err", err)
	}
	userHome, _ := os.UserHomeDir() // with no home, a path below ~ stays as it is
	o := sessionuse.Options{UserHome: userHome, Getenv: os.Getenv, Dir: run.WorkingDir, SkillFolders: s.skillDirs(ctx, run.ID)}
	for _, r := range launchRows(rows) {
		switch {
		case r.kind == ResourceSkill && r.detail.Path != "":
			o.Skills = append(o.Skills, agentwire.Skill{Name: r.name, Dir: r.detail.Path})
		case r.kind != ResourceSkill && r.detail.MCPServer != "" && !slices.Contains(o.MCPServers, r.detail.MCPServer):
			o.MCPServers = append(o.MCPServers, r.detail.MCPServer)
		}
	}
	return o
}

// launchRows gives the rows of the launches among the rows of a run.
func launchRows(rows []resourceRow) []resourceRow {
	return slices.DeleteFunc(slices.Clone(rows), func(r resourceRow) bool { return !strings.HasPrefix(r.part, partLaunch) })
}

// mapUses maps what one session used to the objects of Trebi: the given
// skills, the connectors, and the tools with their coverage state. The
// rows of the part have one name for each kind, so the calls of one object
// add up.
func (s *Service) mapUses(ctx context.Context, run *Run, u sessionuse.Report, part string) []resourceRow {
	rows, err := s.resourceRows(ctx, run.ID)
	if err != nil {
		s.log.WarnContext(ctx, "run resources", "run_id", run.ID, "err", err)
	}
	given := launchRows(rows)
	var out []resourceRow
	for _, sk := range u.Skills {
		out = addUse(out, skillUse(given, sk, part))
	}
	for _, srv := range u.Servers {
		out = addUse(out, mcpUse(given, srv, part))
	}
	return s.addCommandUses(ctx, run, given, u.Commands, part, out)
}

// skillUse maps a skill of the report to its row. A given skill keeps the
// fields of its launch. Another skill is a skill that the harness found
// by itself. A skill tool call is exact; a read of SKILL.md is a found
// use.
func skillUse(given []resourceRow, sk sessionuse.Skill, part string) resourceRow {
	r := resourceRow{part: part, kind: ResourceSkill, name: sk.Name, calls: sk.Calls + sk.Reads,
		how: HowSkillRead, exact: sk.Match == sessionuse.MatchExact, firstAt: firstAtOf(sk.First),
		detail: resourceDetail{Source: SkillSourceHarness, Path: sk.Dir}}
	if sk.Calls > 0 {
		r.how = HowSkillTool
	}
	if i := slices.IndexFunc(given, func(g resourceRow) bool { return g.kind == ResourceSkill && g.name == sk.Name }); i >= 0 {
		r.detail = given[i].detail
		r.detail.Path = cmp.Or(given[i].detail.Path, sk.Dir)
	}
	return r
}

// mcpUse maps an MCP server of the report to its row: the connector or
// the tool of a launch that gives that server, or a local tool with the
// name of the server. An MCP call is exact: the vendor names the server.
func mcpUse(given []resourceRow, srv sessionuse.Server, part string) resourceRow {
	r := resourceRow{part: part, kind: ResourceTool, name: srv.Name, calls: srv.Calls, how: HowMCP, exact: true,
		coverage: CoverageLocal, firstAt: firstAtOf(srv.First), detail: resourceDetail{MCPServer: srv.Name}}
	for _, t := range srv.Tools {
		r.detail.MCPTools = append(r.detail.MCPTools, NameCount{Name: t.Name, Count: t.Calls})
	}
	if i := slices.IndexFunc(given, func(g resourceRow) bool { return g.kind != ResourceSkill && g.detail.MCPServer == srv.Name }); i >= 0 {
		r.kind, r.name, r.coverage = given[i].kind, given[i].name, ""
	}
	return r
}

// addCommandUses maps the commands of the report and adds their rows to
// rows. The commands of Trebi give one tool row. A command of a connector
// maps to the connector. Each other command maps to the tool that the
// classifier names, or stays a local tool. A command name in shell text
// is found, not exact.
func (s *Service) addCommandUses(ctx context.Context, run *Run, given []resourceRow, cmds []sessionuse.Command, part string, rows []resourceRow) []resourceRow {
	var first time.Time
	trebi, own, rest := 0, []CommandCount{}, []sessionuse.Command{}
	for _, c := range cmds {
		if c.Name != "trebi" && c.Name != "toolbed" {
			rest = append(rest, c)
			continue
		}
		trebi += c.Calls
		own = append(own, commandCount(c, ""))
		if !c.First.IsZero() && (first.IsZero() || c.First.Before(first)) {
			first = c.First
		}
	}
	if trebi > 0 {
		rows = addUse(rows, resourceRow{part: part, kind: ResourceTool, name: "trebi", calls: trebi, how: HowCommand,
			coverage: CoverageTrebi, firstAt: firstAtOf(first), detail: resourceDetail{Commands: own}})
	}
	var unknown []sessionuse.Command
	for _, c := range rest {
		conn := connectorOf(given, c)
		if conn == nil {
			unknown = append(unknown, c)
			continue
		}
		rows = addUse(rows, resourceRow{part: part, kind: ResourceConnector, name: conn.name, calls: c.Calls, how: HowCommand,
			firstAt: firstAtOf(c.First), detail: resourceDetail{Commands: []CommandCount{commandCount(c, "")}}})
	}
	tools := s.classifyCommands(ctx, run, unknown)
	for _, c := range unknown {
		ct := tools[c.Name]
		rows = addUse(rows, resourceRow{part: part, kind: ResourceTool, name: cmp.Or(ct.Tool, c.Name), calls: c.Calls, how: HowCommand,
			coverage: cmp.Or(ct.Coverage, CoverageLocal), firstAt: firstAtOf(c.First),
			detail: resourceDetail{Manager: ct.Manager, Package: ct.Package, Source: ct.Source, Version: ct.Version, Layer: ct.Layer,
				ScriptRunner: scriptRunner(c.Name), Commands: []CommandCount{commandCount(c, ct.Path)}}})
	}
	return rows
}

// connectorOf gives the connector of a launch that owns a command: the
// one that lists the command, or whose program folder holds its path.
func connectorOf(given []resourceRow, c sessionuse.Command) *resourceRow {
	for i := range given {
		g := &given[i]
		if g.kind != ResourceConnector {
			continue
		}
		if slices.ContainsFunc(g.detail.Commands, func(x CommandCount) bool { return x.Name == c.Name }) ||
			(c.Path != "" && underDir(g.detail.BinDir, c.Path)) {
			return g
		}
	}
	return nil
}

// classifyCommands names the tool of each command in one call. A service
// with no classifier knows no command. A classifier that fails knows none
// for this call: the commands then stay local tools with no package.
func (s *Service) classifyCommands(ctx context.Context, run *Run, cmds []sessionuse.Command) map[string]CommandTool {
	if s.classify == nil || len(cmds) == 0 {
		return nil
	}
	var names []string
	for _, c := range cmds {
		if !slices.Contains(names, c.Name) {
			names = append(names, c.Name)
		}
	}
	tools, err := s.classify.ClassifyCommands(ctx, ToolNeeds{RunID: run.ID, WorkspaceID: run.Workspace, WorkingDir: run.WorkingDir}, names)
	if err != nil {
		s.log.WarnContext(ctx, "run resources", "run_id", run.ID, "err", err)
		return nil
	}
	return tools
}

// commandCount gives the use of one command: its path as the session
// typed it, else the copy that the classifier found.
func commandCount(c sessionuse.Command, path string) CommandCount {
	return CommandCount{Name: c.Name, Path: cmp.Or(c.Path, path), Count: c.Calls}
}

// scriptRunner reports whether a tool runs scripts. The tools that a
// script starts are not seen.
func scriptRunner(name string) bool {
	switch name {
	case "python", "python3", "node", "bash", "sh", "zsh", "uv", "ruby", "perl", "deno", "bun":
		return true
	}
	return false
}

// underDir reports whether path is dir or below it.
func underDir(dir, path string) bool {
	if dir == "" {
		return false
	}
	rel, err := filepath.Rel(filepath.Clean(dir), filepath.Clean(path))
	return err == nil && rel != ".." && !strings.HasPrefix(rel, ".."+string(filepath.Separator))
}

// addUse joins one used row into the rows of a part. The rows of a part
// have one name for each kind, so the calls add up, the first time is the
// earliest, and the lists of the detail merge. How comes from the row
// with the most calls.
func addUse(rows []resourceRow, r resourceRow) []resourceRow {
	for i := range rows {
		x := &rows[i]
		if x.kind != r.kind || x.name != r.name {
			continue
		}
		if r.calls > x.calls {
			x.how, x.exact = r.how, r.exact
		}
		x.calls += r.calls
		if x.firstAt == "" || (r.firstAt != "" && store.ParseTS(r.firstAt).Before(store.ParseTS(x.firstAt))) {
			x.firstAt = r.firstAt
		}
		x.detail.merge(r.detail)
		return rows
	}
	return append(rows, r)
}

// firstAtOf gives the stored form of the time of the first call. A zero
// time gives the empty string, which is NULL in the store.
func firstAtOf(t time.Time) string {
	if t.IsZero() {
		return ""
	}
	return t.UTC().Format(time.RFC3339Nano)
}

// FoldPending folds the used set of the finished runs that no pump folded:
// runs of a pane, runs of a harness in process, and runs of the cli
// runtime from before the fold. It folds up to limit runs, which must be
// positive, that started in the last 30 days, the newest first, and gives
// their count. A run that a pump holds now waits for the pump. An error
// is the first store error. A transcript that is not there is not an
// error.
func (s *Service) FoldPending(ctx context.Context, limit int) (int, error) {
	if limit <= 0 {
		return 0, nil
	}
	since := time.Now().UTC().Add(-foldWindow).Format(time.RFC3339Nano)
	return s.foldWhere(ctx, `status IN (`+foldStatuses+`) AND resources_at IS NULL AND started_at >= ?
		ORDER BY started_at DESC, id DESC LIMIT ?`, since, limit)
}

// usageFoldOnRead bounds the runs that one usage read folds: the read
// stays short, and the housekeeping pass folds the rest.
const usageFoldOnRead = 40

// foldOnRead folds the newest finished runs of a scope that have no used
// set yet, before a usage read counts them. A run that no pump folded
// counts on the read that follows its end, with no wait for the
// housekeeping pass. A zero since is no window. An empty jobID or
// workspaceID is each job or each workspace.
func (s *Service) foldOnRead(ctx context.Context, jobID, workspaceID string, since time.Time) error {
	where := `status IN (` + foldStatuses + `) AND resources_at IS NULL`
	var args []any
	if !since.IsZero() {
		where += ` AND started_at >= ?`
		args = append(args, since.Format(time.RFC3339Nano))
	}
	if jobID != "" {
		where += ` AND job_id = ?`
		args = append(args, jobID)
	}
	if workspaceID != "" {
		where += ` AND workspace_id = ?`
		args = append(args, workspaceID)
	}
	_, err := s.foldWhere(ctx, where+` ORDER BY started_at DESC, id DESC LIMIT ?`, append(args, usageFoldOnRead)...)
	return err
}

// foldWhere folds up to limit runs, newest first, that where selects and
// that no pump holds now. It gives the count and the first error; a run
// that fails does not stop the next one.
func (s *Service) foldWhere(ctx context.Context, where string, args ...any) (int, error) {
	list, err := s.foldCandidates(ctx, where, args...)
	if err != nil {
		return 0, err
	}
	var first error
	n := 0
	for _, run := range list {
		if s.cliRunFor(run.ID) != nil {
			continue
		}
		if err := s.foldRun(ctx, run); err != nil {
			s.log.WarnContext(ctx, "run resources", "run_id", run.ID, "err", err)
			if first == nil {
				first = err
			}
			continue
		}
		n++
	}
	return n, first
}

// foldCandidates reads the runs that where selects. It reads the list to
// its end, so a caller can write while it folds.
func (s *Service) foldCandidates(ctx context.Context, where string, args ...any) ([]*Run, error) {
	q, err := s.st.DB().QueryContext(ctx, runCols+` FROM runs WHERE `+where, args...)
	if err != nil {
		return nil, fmt.Errorf("fold candidates: %w", err)
	}
	defer q.Close() //nolint:errcheck // read-only rows
	var list []*Run
	for q.Next() {
		r, err := s.scanRun(q)
		if err != nil {
			return nil, fmt.Errorf("fold candidates: %w", err)
		}
		list = append(list, r)
	}
	return list, q.Err()
}

// foldRun folds the used set of one finished run and makes it final. A
// pane run, and a run of a harness in process, folds its vendor
// transcript. A run of the cli runtime that no pump folded folds its
// stored tool rows. A run of the cli runtime that a pump folded only gets
// its final time.
func (s *Service) foldRun(ctx context.Context, run *Run) error {
	if run.Runtime != "cli" {
		return s.foldTranscript(ctx, run)
	}
	var folded int
	if err := s.st.DB().QueryRowContext(ctx, `SELECT count(*) FROM run_resources WHERE run_id = ? AND part LIKE 'session:%'`,
		run.ID).Scan(&folded); err != nil {
		return fmt.Errorf("fold run %s: %w", run.ID, err)
	}
	if folded == 0 {
		return s.foldEvents(ctx, run)
	}
	if _, err := s.st.DB().ExecContext(ctx, resourcesFinal, time.Now().UTC().Format(time.RFC3339Nano), run.ID); err != nil {
		return fmt.Errorf("fold run %s: %w", run.ID, err)
	}
	return nil
}

// foldStored folds the used set of ids before a prune deletes their run
// events. A run with a final used set stays as it is, and a run that a
// pump holds now waits for the pump.
func (s *Service) foldStored(ctx context.Context, ids []string) {
	if len(ids) == 0 {
		return
	}
	args := make([]any, len(ids))
	for i, id := range ids {
		args[i] = id
	}
	list, err := s.foldCandidates(ctx, `id IN (`+strings.Repeat("?,", len(ids)-1)+`?) AND resources_at IS NULL`, args...)
	if err != nil {
		s.log.Warn("run prune", "err", err)
		return
	}
	for _, run := range list {
		if s.cliRunFor(run.ID) != nil {
			continue
		}
		if err := s.foldRun(ctx, run); err != nil {
			s.log.Warn("run prune", "run_id", run.ID, "err", err)
		}
	}
}

// foldEvents folds the stored tool rows of run into the rows of its part
// events, and makes the used set final. The inputs of the rows are cut,
// so a read marks the run partial.
func (s *Service) foldEvents(ctx context.Context, run *Run) error {
	calls, err := s.storedCalls(ctx, run.ID)
	if err != nil {
		return err
	}
	fold := sessionuse.NewFold(s.foldOptions(ctx, run))
	for _, c := range calls {
		fold.Add(c.event())
	}
	return s.saveRows(ctx, run.ID, partEvents, s.mapUses(ctx, run, fold.Report(), partEvents), true)
}

// storedCalls reads the tool rows of a run from before the fold. Each row
// is one frame of a call. The id joins the frames of one call.
func (s *Service) storedCalls(ctx context.Context, runID string) ([]storedToolCall, error) {
	q, err := s.st.DB().QueryContext(ctx, `SELECT at, detail_json FROM run_events WHERE run_id = ? AND kind = 'tool' ORDER BY id`, runID)
	if err != nil {
		return nil, fmt.Errorf("tool rows of run %s: %w", runID, err)
	}
	defer q.Close() //nolint:errcheck // read-only rows
	var out []storedToolCall
	for q.Next() {
		var at sql.NullString
		var raw []byte
		if err := q.Scan(&at, &raw); err != nil {
			return nil, fmt.Errorf("tool rows of run %s: %w", runID, err)
		}
		var d struct {
			ID     string `json:"id"`
			Name   string `json:"name"`
			Kind   string `json:"kind"`
			Input  string `json:"input"`
			Output string `json:"output"`
			Status string `json:"status"`
		}
		if json.Unmarshal(raw, &d) != nil {
			continue
		}
		out = addStoredCall(out, storedToolCall{id: d.ID, name: d.Name, kind: d.Kind, input: d.Input, output: d.Output,
			status: d.Status, at: store.ParseTS(at.String)})
	}
	return out, q.Err()
}

// foldTranscript folds the tool calls of the vendor transcript of run
// into the rows of part transcript, and makes the used set final. A
// transcript that is not there gives an empty fold.
func (s *Service) foldTranscript(ctx context.Context, run *Run) error {
	fold := sessionuse.NewFold(s.foldOptions(ctx, run))
	if err := s.addTranscript(ctx, run, fold); err != nil {
		s.log.WarnContext(ctx, "run resources", "run_id", run.ID, "err", err)
	}
	return s.saveRows(ctx, run.ID, partTranscript, s.mapUses(ctx, run, fold.Report(), partTranscript), true)
}

// addTranscript adds the tool calls of the stored session of run to fold.
// The reader of agent-wire comes first. When the harness has no reader
// there (ErrUnsupported), or when it finds no session file (ErrNoTranscript:
// the session of trebi lives below the home that the visor gives the
// harness), the turns come from the file that the Session tab reads.
func (s *Service) addTranscript(ctx context.Context, run *Run, fold *sessionuse.Fold) error {
	t, err := agentwire.FindTranscript(agentwire.Harness(run.Harness), "", run.SessionID)
	if errors.Is(err, agentwire.ErrUnsupported) || errors.Is(err, agentwire.ErrNoTranscript) {
		return s.addPolicyTranscript(run, fold)
	}
	if err != nil {
		return err
	}
	read, err := agentwire.ReadTranscript(ctx, t, agentwire.TranscriptCursor{}, agentwire.TranscriptOptions{Final: true})
	if err != nil {
		return err
	}
	for _, te := range read.Events {
		fold.AddTranscript(te)
	}
	return nil
}

// addPolicyTranscript adds the tool calls of the session file of run to
// fold, as the policy of the harness reads them.
func (s *Service) addPolicyTranscript(run *Run, fold *sessionuse.Fold) error {
	turns, err := run.SessionTurns()
	if err != nil && !errors.Is(err, ErrNoSessionFile) && !errors.Is(err, agentcli.ErrTranscriptUnsupported) {
		return err
	}
	for _, c := range transcriptCalls(turns) {
		fold.Add(c.event())
	}
	return nil
}

// ErrNoSessionFile means that a run has no vendor session file.
var ErrNoSessionFile = errors.New("no session file")

// SessionFile gives the reader of the harness of the run and the path of the
// vendor session file. It does not check that the file exists.
func (r *Run) SessionFile() (agentcli.Tool, string, error) {
	tool, ok := agentcli.ByName(r.Harness)
	if !ok || r.SessionID == "" {
		return nil, "", ErrNoSessionFile
	}
	workingDir := agentcli.TranscriptWorkingDir(r.Harness, r.WorkingDir, r.StartedAt)
	path, err := tool.TranscriptPath(home.HarnessDir(r.Harness), workingDir, r.SessionID)
	if err != nil {
		return nil, "", fmt.Errorf("%w: %w", ErrNoSessionFile, err)
	}
	return tool, path, nil
}

// SessionTurns reads the turns of the vendor session file. It returns
// ErrNoSessionFile when there is no file, and
// agentcli.ErrTranscriptUnsupported when the harness has no parser.
func (r *Run) SessionTurns() ([]agentcli.Turn, error) {
	tool, path, err := r.SessionFile()
	if err != nil {
		return nil, err
	}
	data, err := os.ReadFile(path)
	if err != nil {
		return nil, fmt.Errorf("%w: %w", ErrNoSessionFile, err)
	}
	return tool.ParseTranscript(bytes.NewReader(data))
}

// LastReply gives the last answer text of a run, as it can go to a chat: ""
// when the run has none.
func (s *Service) LastReply(ctx context.Context, run *Run) (string, error) {
	turns, err := s.CLITurns(ctx, run.ID)
	if err == nil && len(turns) == 0 {
		turns, err = run.SessionTurns()
	}
	if err != nil && !errors.Is(err, ErrNoSessionFile) && !errors.Is(err, agentcli.ErrTranscriptUnsupported) {
		return "", err
	}
	for _, t := range slices.Backward(turns) {
		if t.Role != "assistant" {
			continue
		}
		if text := ChannelText(t.Text); text != "" {
			return s.Redactor(run.ID).String(text), nil
		}
	}
	return "", nil
}

// transcriptCalls gives the tool calls of the turns of a vendor
// transcript. A result frame carries no fact: the call of its id is in a
// turn before it, so the frame stays out.
func transcriptCalls(turns []agentcli.Turn) []storedToolCall {
	var out []storedToolCall
	for i := range turns {
		for _, call := range turns[i].Tools {
			if call.Input == "" && call.Kind == "" {
				continue
			}
			out = addStoredCall(out, storedToolCall{id: call.ID, name: call.Name, kind: call.Kind, input: call.Input,
				output: call.Output, status: "completed", at: turns[i].At})
		}
	}
	return out
}

// addStoredCall adds a call to list. A call with no id gets the number of
// its place in list: an event with no id and a status other than started
// opens no call in the fold. A call with no kind gets the kind of its
// name.
func addStoredCall(list []storedToolCall, c storedToolCall) []storedToolCall {
	if c.id == "" {
		c.id = "trebi:" + strconv.Itoa(len(list)+1)
	}
	c.kind = cmp.Or(c.kind, string(agentwire.ClassifyTool(c.name)))
	return append(list, c)
}

// event gives the wire event of the call, with the facts that the fold
// reads.
func (c storedToolCall) event() agentwire.Event {
	f := factsOf(c.name, c.kind, c.input)
	return agentwire.Event{Type: agentwire.EventTool, At: c.at, Tool: &agentwire.ToolEvent{
		ID: c.id, Name: c.name, Kind: agentwire.ToolKind(c.kind), Input: c.input, Output: c.output, Status: c.status,
		Command: f.command, Dir: f.dir, File: f.file, Skill: f.skill,
	}}
}

// withFacts gives the event with the facts of its tool call that are
// missing. The event log of the visor keeps the name, the kind, and the
// input of a call, but not the facts that the driver derived from them.
// A fact that the event carries stays.
func withFacts(ev agentwire.Event) agentwire.Event {
	if ev.Tool == nil {
		return ev
	}
	f := factsOf(ev.Tool.Name, string(ev.Tool.Kind), ev.Tool.Input)
	tool := *ev.Tool
	tool.Command, tool.Dir = cmp.Or(tool.Command, f.command), cmp.Or(tool.Dir, f.dir)
	tool.File, tool.Skill = cmp.Or(tool.File, f.file), cmp.Or(tool.Skill, f.skill)
	ev.Tool = &tool
	return ev
}

// factsOf derives the facts of a tool call from its name, its kind, and
// its input: the command and the work folder of a shell call, the file of
// a read, and the skill of a skill call.
func factsOf(name, kind, input string) callFacts {
	var f callFacts
	switch agentwire.ToolKind(kind) {
	case agentwire.ToolExec:
		f.command, f.dir = execScript(input), inputString(input, "workdir", "cwd")
	case agentwire.ToolRead:
		f.file = inputString(input, "file_path", "filePath", "path", "target_file", "file", "notebook_path")
	}
	if strings.EqualFold(name, "skill") {
		f.skill = inputString(input, "skill", "name")
	}
	return f
}

// inputString gives the value of the first key of a JSON object that holds
// a non-empty string. An input that is not a JSON object gives the empty
// string.
func inputString(input string, keys ...string) string {
	var m map[string]any
	if json.Unmarshal([]byte(input), &m) != nil {
		return ""
	}
	for _, k := range keys {
		if v, ok := m[k].(string); ok && v != "" {
			return v
		}
	}
	return ""
}

// execScript gives the shell text of an exec tool input: a JSON object
// with "command", an argv, or the raw text. A copy of the function of
// toolbed, until that package reads the uses of a run from here.
func execScript(input string) string {
	var obj struct {
		Command json.RawMessage `json:"command"`
		Cmd     json.RawMessage `json:"cmd"`
	}
	if json.Unmarshal([]byte(input), &obj) == nil {
		raw := obj.Command
		if len(raw) == 0 {
			raw = obj.Cmd
		}
		var str string
		if json.Unmarshal(raw, &str) == nil {
			return str
		}
		var argv []string
		if json.Unmarshal(raw, &argv) == nil {
			return argvScript(argv)
		}
	}
	var argv []string
	if json.Unmarshal([]byte(input), &argv) == nil {
		return argvScript(argv)
	}
	return input
}

// argvScript gives the script of `sh -c <script>`, else the argv joined.
func argvScript(argv []string) string {
	if n := len(argv); n >= 3 && strings.HasPrefix(argv[n-2], "-") && strings.Contains(argv[n-2], "c") {
		return argv[n-1]
	}
	return strings.Join(argv, " ")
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
	d.Hash = cmp.Or(d.Hash, o.Hash)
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
		d := resourceDetail{Ref: r.Ref, Scope: r.Scope, Source: SkillSourceTrebi, Path: r.Path, Hash: r.Hash}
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
