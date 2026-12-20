// The resources of a run: the skills, the connectors, and the tools that
// each launch gave and that the run used. The rows of a run come from its
// parts. A read joins them into one item for each kind and name.
package runs

import (
	"time"

	"github.com/trebi-ai/trebi/internal/skills"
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
