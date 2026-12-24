// The tool view and the PATH of a launch. The consumer owns the seam, so
// runs declares the types and the interface; toolbed implements it.
package runs

import (
	"cmp"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"maps"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strings"
	"unicode"

	"github.com/oklog/ulid/v2"
	agentwire "github.com/trebi-ai/agent-wire"
	"github.com/trebi-ai/trebi/internal/agentcli"
	"github.com/trebi-ai/trebi/internal/home"
	"github.com/trebi-ai/trebi/internal/skills"
	"github.com/trebi-ai/trebi/internal/tools"
)

// ToolResolver gives the tool view of a launch.
type ToolResolver interface {
	ResolveTools(ctx context.Context, n ToolNeeds) (ToolView, error)
}

// ToolNeeds names the run whose tools the resolver reads.
type ToolNeeds struct {
	RunID, WorkspaceID, WorkspaceDir, WorkingDir, JobID, JobName string
	AgentDir, TemplateDir                                        string
}

// ToolView is the tools of one launch. Dir holds only the tools of the
// workspace. Floor is the system folders in strict mode, else the daemon
// PATH. BinDir is <toolbed home>/bin, the last folder in append mode.
type ToolView struct {
	Strict     bool
	Dir        string
	SelfDir    string
	Floor      string
	BinDir     string
	Needs      []string
	Mismatches []ToolMismatch
	// Skills are the skills of the set tools. The Trebi skills stay in
	// LaunchOpts.Skills.
	Skills []ToolSkill
	// MCP are the MCP servers of the set tools.
	MCP []ToolMCP
	// Env is the toolbed env of the run: its home, in strict mode the
	// read-only switch, and the folders of uv of Trebi.
	Env map[string]string
	// Instructions are the turned-on instructions of the machine and of Trebi.
	Instructions string
	// LeftOut are the turned-on items that this launch does not get.
	LeftOut []LeftOut
}

// ToolSkill is one skill of a tool of the set.
type ToolSkill struct {
	Name string `json:"name"`
	Dir  string `json:"dir"`
}

// ToolMCP is one MCP server of a tool of the set. RunToken turns the server
// into a remote server that carries the run token. ItemID is the run item of
// the server, and empty for a server of the tool set.
type ToolMCP struct {
	Tool     string
	ItemID   string
	Server   agentwire.MCPServer
	RunToken bool
}

// ServerFor gives the server of a session with this token. It passes no env
// values: the toolbed bridge and mcp exec read them from the login store.
func (m ToolMCP) ServerFor(token string) agentwire.MCPServer {
	srv := m.Server
	srv.Env = nil
	if m.RunToken {
		srv.Headers = maps.Clone(srv.Headers)
		if srv.Headers == nil {
			srv.Headers = map[string]string{}
		}
		srv.Headers[tools.HeaderRunToken] = token
	}
	return srv
}

// ItemSource gives the items of this machine and of Trebi that the runs of
// a harness get. *runitems.Service implements it.
type ItemSource interface {
	ForRun(ctx context.Context, harness string) (RunItems, error)
}

// RunItems are the text, the skills, and the MCP servers of one run. A run
// gets a skill of OffSkills only when its job or its agent names the skill.
type RunItems struct {
	Instructions string
	Skills       []ToolSkill
	OffSkills    []ToolSkill
	MCP          []ToolMCP
	LeftOut      []LeftOut
}

// The reasons of a LeftOut.
const (
	LeftOutLogin       = "login"
	LeftOutUnsupported = "unsupported"
)

// LeftOut is an item that is on, but that the run does not get.
type LeftOut struct {
	ID     string `json:"id"`
	Kind   string `json:"kind"`
	Name   string `json:"name"`
	Reason string `json:"reason"`
}

// LoginHint names the servers that wait for a login, or is empty.
func LoginHint(list []LeftOut) string {
	var lines []string
	for _, l := range list {
		if l.Reason == LeftOutLogin {
			lines = append(lines, "The MCP server "+l.Name+" is not available: it needs a login. The user can log in on the Tools page of Trebi.")
		}
	}
	return strings.Join(lines, "\n")
}

// ToolMismatch is a tool whose version on this machine differs from the lock.
type ToolMismatch struct {
	Tool string `json:"tool"`
	Here string `json:"here"`
	Lock string `json:"lock"`
	Kept bool   `json:"kept,omitempty"`
}

// RunTools is the tools of the last launch of a run.
type RunTools struct {
	Needs      []string       `json:"needs"`
	Mismatches []ToolMismatch `json:"mismatches,omitempty"`
	MCP        []string       `json:"mcp,omitempty"`
	LeftOut    []LeftOut      `json:"left_out"`
}

// Cases of a tool that stops a launch.
const (
	ToolCaseNeedsAdmin = "needs_admin"
	ToolCaseNoSource   = "no_source"
)

// MissingTool is a tool that a launch waits for. Command is the step that a
// person with admin rights runs.
type MissingTool struct {
	Name, Case, Command string
}

// ErrToolsMissing is a launch that waits for a tool.
var ErrToolsMissing = errors.New("a tool of the workspace is not on this machine")

// ToolsMissingError names the tools that a launch waits for.
type ToolsMissingError struct {
	Tools []MissingTool
}

func (e *ToolsMissingError) Error() string {
	return fmt.Sprintf("%s: %s", ErrToolsMissing.Error(), strings.Join(e.names(), ", "))
}

func (e *ToolsMissingError) Is(target error) bool { return target == ErrToolsMissing }

func (e *ToolsMissingError) names() []string {
	out := make([]string, 0, len(e.Tools))
	for _, t := range e.Tools {
		out = append(out, t.Name)
	}
	return out
}

// missingNoter hears a command that a run did not find.
type missingNoter interface {
	NoteMissing(ctx context.Context, runID, cmd string)
}

// CommandTool is the tool that owns a command of a run. Path is the copy
// that the run found. Source is the lock source, or <manager>:<package>.
type CommandTool struct {
	Command, Path, Tool, Manager, Package, Source, Version, Layer string
	Coverage                                                      Coverage
}

// commandClassifier maps the commands of a run to the tools that own them.
type commandClassifier interface {
	ClassifyCommands(ctx context.Context, n ToolNeeds, cmds []string) (map[string]CommandTool, error)
}

// WithTools wires the tool resolver. A resolver that has NoteMissing also
// hears the commands that a run does not find. A resolver that has
// ClassifyCommands also names the tool of each command.
func (s *Service) WithTools(r ToolResolver) *Service {
	s.tools = r
	if n, ok := r.(missingNoter); ok {
		s.missing = n
	}
	if c, ok := r.(commandClassifier); ok {
		s.classify = c
	}
	return s
}

// resolveTools sets the tool view of a launch. A fake launch and a service
// with no resolver keep the daemon PATH.
func (s *Service) resolveTools(ctx context.Context, opts *LaunchOpts) error {
	if s.tools == nil || opts.wantsFake() {
		return nil
	}
	// An ask names the run, so the run id is known before the launch.
	if opts.ID == "" {
		opts.ID = cmp.Or(opts.ReopenRunID, ulid.Make().String())
	}
	agentDir, templateDir := "", ""
	if opts.Template != nil {
		templateDir = opts.Template.Dir
	}
	if d, ok := s.kits.(runAgentDir); ok && opts.WorkspaceID != "" && opts.JobName != "" {
		agentDir = d.RunAgentDir(ctx, opts.WorkspaceID, opts.JobName)
	}
	v, err := s.tools.ResolveTools(ctx, ToolNeeds{
		RunID: opts.ID, WorkspaceID: opts.WorkspaceID, WorkingDir: opts.WorkingDir,
		JobID: opts.JobID, JobName: opts.JobName,
		AgentDir: agentDir, TemplateDir: templateDir,
	})
	if err != nil {
		return err
	}
	for i := range v.MCP {
		v.MCP[i].Server = v.MCP[i].ServerFor(opts.ActorToken)
	}
	// A run gets the folders of uv of Trebi, in append and in strict mode: an agent that runs uv itself uses the same cache and the same Python installs. The env of the job or of the agent wins over them.
	if v.Env == nil {
		v.Env = map[string]string{}
	}
	v.Env["UV_CACHE_DIR"] = home.UVCacheDir()
	v.Env["UV_PYTHON_INSTALL_DIR"] = home.UVPythonDir()
	opts.Tools = v
	return nil
}

// WithItems wires the source of the run items. Nil gives a run only its own
// skills and servers.
func (s *Service) WithItems(src ItemSource) *Service {
	s.items = src
	return s
}

// resolveItems adds the turned-on items to a launch. What the job, the agent,
// the template, or the workspace names wins, also over an item that is off.
func (s *Service) resolveItems(ctx context.Context, opts *LaunchOpts) {
	if s.items == nil || opts.wantsFake() {
		return
	}
	items, err := s.items.ForRun(ctx, opts.harnessName())
	if err != nil {
		s.log.Warn("run items", "job_id", opts.JobID, "err", err)
		return // the run keeps the skills that it has
	}
	opts.Tools.Instructions, opts.Tools.LeftOut = items.Instructions, items.LeftOut
	opts.addItemSkills(items)
	tool := agentcli.Detect(cmp.Or(opts.harnessCommand(), "claude"))
	unsupported := s.ActionsSupported(ctx, tool.Name(), runRuntimeName(s, tool, *opts), true) != nil
	taken := map[string]bool{}
	for _, m := range mcpServers(opts.Actions, opts.Tools) {
		taken[m.Name] = true
	}
	for _, m := range items.MCP {
		switch {
		case taken[m.Server.Name]:
		case unsupported:
			opts.Tools.LeftOut = append(opts.Tools.LeftOut, LeftOut{ID: m.ItemID, Kind: "mcp", Name: m.Tool, Reason: LeftOutUnsupported})
		default:
			m.Server = m.ServerFor(opts.ActorToken)
			opts.Tools.MCP = append(opts.Tools.MCP, m)
		}
	}
}

// addItemSkills keeps a global skill only when it is an item of the run or
// the job or its agent names it. A skill of the tool set wins over it.
func (o *LaunchOpts) addItemSkills(items RunItems) {
	named := slices.Clone(o.JobSkills)
	if o.Kit != nil {
		named = append(named, o.Kit.Skills...)
	}
	dirs := map[string]string{}
	for _, sk := range items.Skills {
		dirs[sk.Name] = sk.Dir
	}
	inSet := map[string]bool{}
	for _, sk := range o.Tools.Skills {
		inSet[sk.Name] = true
	}
	known := maps.Clone(inSet)
	for i := range o.Skills {
		r := &o.Skills[i]
		if !r.Used {
			continue
		}
		known[r.Name] = true
		if r.Scope != skills.ScopeGlobal {
			continue
		}
		dir, on := dirs[r.Name]
		if on && r.Provenance == skills.ProvenanceInherited {
			r.Path = dir
		}
		r.Used = slices.Contains(named, r.Name) || on && !inSet[r.Name]
	}
	add := slices.Clone(items.Skills)
	for _, sk := range items.OffSkills {
		if slices.Contains(named, sk.Name) {
			add = append(add, sk)
		}
	}
	for _, sk := range add {
		if !known[sk.Name] {
			o.Tools.Skills = append(o.Tools.Skills, sk)
		}
	}
}

// runAgentDir gives the agent folder of a run. *workspaces.Service
// implements it.
type runAgentDir interface {
	RunAgentDir(ctx context.Context, workspaceID, jobName string) string
}

// failToolsMissing ends a launch that waits for a tool. The queue row waits
// until the asks of the job close.
func (s *Service) failToolsMissing(ctx context.Context, opts LaunchOpts, err error) (*Run, error) {
	var te *ToolsMissingError
	if !errors.As(err, &te) {
		return nil, err
	}
	opts.QueueID = ""
	names := strings.Join(te.names(), ", ")
	run, ferr := s.FailBeforeLaunch(ctx, opts, EndToolsMissing, map[string]string{
		"tools": strings.Join(te.names(), ","), "message": "Waits for a tool: " + names,
	})
	if ferr != nil {
		return nil, ferr
	}
	return run, err
}

// runPath is the PATH of a run. It starts with the connector bins and the
// checked stubs. Strict mode adds the tool view, the Trebi links, and the
// system folders. Append mode adds the daemon PATH first, so the copies of
// the user win, then the Trebi links, the tool view, and <toolbed home>/bin.
func runPath(actions []ConnectorAction, v ToolView) string {
	var bins, checked []string
	for _, a := range actions {
		if a.BinDir != "" {
			bins = append(bins, a.BinDir)
		}
		if a.CheckedDir != "" {
			checked = append(checked, a.CheckedDir)
		}
	}
	// A real command of a direct connection wins over a stub of the same name.
	parts := append(bins, checked...)
	if v.Strict {
		parts = append(parts, v.Dir, v.SelfDir, v.Floor)
	} else {
		parts = append(parts, cmp.Or(v.Floor, os.Getenv("PATH")), v.SelfDir, v.Dir, v.BinDir)
	}
	parts = slices.DeleteFunc(parts, func(p string) bool { return p == "" })
	return strings.Join(parts, string(os.PathListSeparator))
}

// harnessProgram finds a harness program by name in each PATH in turn and
// gives its full path. The holder of a session looks up a bare name on the
// run PATH, which in strict mode does not have the copies of the user.
// A name with a slash, or a name that no PATH has, stays as it is.
func harnessProgram(name string, paths ...string) string {
	if name == "" || strings.Contains(name, "/") {
		return name
	}
	for _, p := range paths {
		for _, dir := range filepath.SplitList(p) {
			if !filepath.IsAbs(dir) {
				continue
			}
			f := filepath.Join(dir, name)
			if st, err := os.Stat(f); err == nil && st.Mode().IsRegular() && st.Mode()&0o111 != 0 {
				return f
			}
		}
	}
	return name
}

// withHarnessPath gives a pane command with its first word as a full path.
func withHarnessPath(command string, paths ...string) string {
	line := strings.TrimLeft(command, " \t")
	name, rest := line, ""
	if i := strings.IndexAny(line, " \t"); i >= 0 {
		name, rest = line[:i], line[i:]
	}
	p := harnessProgram(name, paths...)
	if p == name {
		return command
	}
	if strings.ContainsFunc(p, func(r rune) bool {
		return !unicode.IsLetter(r) && !unicode.IsDigit(r) && !strings.ContainsRune("/._-+@%=:,", r)
	}) {
		p = shellQuote(p)
	}
	return p + rest
}

//nolint:gochecknoglobals // compiled once; the three shell forms of "not found"
var notFoundRe = []*regexp.Regexp{
	regexp.MustCompile(`(?m)\bcommand not found: ([^\s:]+)`),
	regexp.MustCompile(`(?m)(?:^|\s)([^\s:]+): command not found`),
	regexp.MustCompile(`(?m)^(?:/bin/)?(?:sh|dash|bash): (?:\d+: |line \d+: )?([^\s:]+): not found`),
}

// notFoundCommand finds the command of a "not found" shell error.
func notFoundCommand(output string) (string, bool) {
	for _, re := range notFoundRe {
		if m := re.FindStringSubmatch(output); m != nil {
			name := filepath.Base(m[1])
			if name != "" && name != "." && !strings.ContainsAny(name, "'\"`$") {
				return name, true
			}
		}
	}
	return "", false
}

// recordTools keeps the tools of one launch on the run. A launch with no
// resolver has no view.
func (s *Service) recordTools(ctx context.Context, runID string, v ToolView) {
	if v.Floor == "" && v.BinDir == "" && len(v.MCP) == 0 && len(v.Needs) == 0 && len(v.LeftOut) == 0 {
		return
	}
	var mcp []string
	for _, m := range v.MCP {
		if m.Server.Name != "" {
			mcp = append(mcp, m.Server.Name)
		}
	}
	s.AddEvent(ctx, runID, "tools", "runner", RunTools{Needs: slices.Clone(v.Needs), Mismatches: v.Mismatches, MCP: mcp, LeftOut: v.LeftOut})
}

// fillTools reads the tools of the last launch of a run.
func (s *Service) fillTools(ctx context.Context, r *Run) {
	var raw string
	err := s.st.DB().QueryRowContext(ctx, `SELECT detail_json FROM run_events WHERE run_id = ? AND kind = 'tools'
		ORDER BY id DESC LIMIT 1`, r.ID).Scan(&raw)
	if err != nil {
		return
	}
	var d RunTools
	if json.Unmarshal([]byte(raw), &d) == nil {
		if d.Needs == nil {
			d.Needs = []string{}
		}
		if d.LeftOut == nil {
			d.LeftOut = []LeftOut{}
		}
		r.Tools = &d
	}
}
