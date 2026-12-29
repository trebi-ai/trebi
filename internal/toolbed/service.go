// Package toolbed is the Trebi side of toolbed: the Trebi layer, the
// tools that a workspace needs, the tool view of a run, the asks of a strict
// run that waits for a tool, and the check of the tools that changed.
package toolbed

import (
	"cmp"
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"maps"
	"net/url"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"time"

	atb "github.com/trebi-ai/agent-toolbed"
	tbh "github.com/trebi-ai/agent-toolbed/harness"
	"github.com/trebi-ai/agent-toolbed/manager"
	agentwire "github.com/trebi-ai/agent-wire"

	"github.com/trebi-ai/trebi/internal/alerts"
	"github.com/trebi-ai/trebi/internal/connectors"
	"github.com/trebi-ai/trebi/internal/home"
	"github.com/trebi-ai/trebi/internal/job"
	"github.com/trebi-ai/trebi/internal/machines"
	"github.com/trebi-ai/trebi/internal/runs"
	"github.com/trebi-ai/trebi/internal/store"
	"github.com/trebi-ai/trebi/internal/workspaces"
)

// LoginBed is the login part of *atb.Logins that Trebi calls.
type LoginBed interface {
	MCPStatus(ctx context.Context, tools []string) ([]atb.MCPStatus, error)
	Login(ctx context.Context, o atb.LoginOptions) ([]atb.LoginResult, error)
	Logout(ctx context.Context, tool string) error
	SetEnv(ctx context.Context, tool, name, value string) error
	DeleteEnv(ctx context.Context, tool, name string) error
}

// Bed is the part of *atb.Bed that Trebi calls.
type Bed interface {
	Lookup(name string) (atb.Declared, bool)
	List(ctx context.Context, o atb.ListOptions) ([]atb.Row, error)
	Plan(ctx context.Context, o atb.SyncOptions) (atb.Plan, error)
	Sync(ctx context.Context, o atb.SyncOptions) (atb.SyncReport, error)
	Hint(ctx context.Context, command string) (atb.Hint, error)
	Mismatches(ctx context.Context) ([]atb.Mismatch, error)
	Pin(ctx context.Context, tool string, o atb.PinOptions) (atb.PinResult, error)
	Doctor(ctx context.Context, o atb.DoctorOptions) (atb.Report, error)
	View(ctx context.Context, needs []string) (string, error)
	Exact(ctx context.Context, e atb.Exact, o atb.ExactOptions) (atb.ExactCopy, error)
	PruneViews(maxAge time.Duration, now time.Time) ([]string, error)
	Owners(ctx context.Context, managers, commands []string) (map[string][]manager.Package, error)
	Managers(ctx context.Context) ([]*manager.Manager, error)
	LayerTools(path string) []string
	SkillList(ctx context.Context, o atb.SkillListOptions) ([]atb.SkillRow, error)
	SkillsFor(ctx context.Context, tools []string) ([]atb.SkillRow, error)
	WhichMCP(ctx context.Context, name string) (atb.WhichMCP, error)
	MCPServers(ctx context.Context, o atb.MCPServersOptions) ([]atb.MCPServer, error)
	FoundMCP(ctx context.Context) ([]tbh.FoundMCP, error)
	ScanSkills(ctx context.Context, o atb.ScanOptions) (atb.SkillScan, error)
	Facts() tbh.Facts
}

var (
	_ Bed      = (*atb.Bed)(nil)
	_ LoginBed = (*atb.Logins)(nil)
)

// Floor is the system folders at the end of a strict run PATH.
const Floor = "/usr/bin:/bin:/usr/sbin:/sbin"

// Label is the name of the Trebi layer in the library output.
const Label = "Trebi"

// FileToolbed is the tool set file of an agent or a template folder.
const FileToolbed = "toolbed.yaml"

// Run env names. The library reads them.
const (
	envHome     = atb.EnvHome
	envReadOnly = atb.EnvReadOnly
)

var (
	ErrNotFound = errors.New("tool not found")
	// ErrLayerOff means that the user config lists layers with no product
	// layer, so Trebi cannot add a tool.
	ErrLayerOff = errors.New("your tool config turns off the tools of Trebi")
	// ErrNoSource means that Trebi finds no download of the tool for this machine.
	ErrNoSource  = errors.New("no download of this tool for this machine")
	ErrInUse     = errors.New("a workspace still needs this tool")
	ErrAskClosed = errors.New("the ask is closed")
	ErrInvalid   = errors.New("invalid")
	// ErrNeedsTerminal means that a tool logs in with its own command, which
	// the daemon never runs because it cannot know whether it needs a terminal.
	ErrNeedsTerminal = errors.New("this tool logs in only in a terminal")
	// ErrConfirmRequired means that a write changes a file and the request has
	// no confirm. The error holds the plan of the write.
	ErrConfirmRequired = errors.New("this call needs confirm")
)

// terminalError names the tool in the error that writeToolErr sends.
type terminalError struct{ tool string }

func (e *terminalError) Error() string        { return "Log in from a terminal with toolbed login " + e.tool }
func (e *terminalError) Unwrap() error        { return ErrNeedsTerminal }
func (e *terminalError) Is(target error) bool { return target == ErrNeedsTerminal }

// InUseError names the workspaces that still need a tool.
type InUseError struct{ Workspaces []string }

func (e *InUseError) Error() string {
	return ErrInUse.Error() + ": " + strings.Join(e.Workspaces, ", ")
}

func (e *InUseError) Is(target error) bool { return target == ErrInUse }

// workspaceDirs finds the folder of a workspace. *workspaces.Service
// satisfies it.
type workspaceDirs interface {
	Get(ctx context.Context, id string) (*workspaces.Workspace, error)
	List(ctx context.Context) ([]workspaces.Workspace, error)
}

// alerter raises and resolves inbox items.
type alerter interface {
	Raise(ctx context.Context, o alerts.RaiseOpts) (string, error)
	ResolveSubject(ctx context.Context, subject, how string) error
}

// runParker reads a run and resumes or completes a parked run.
type runParker interface {
	Get(ctx context.Context, id string) (*runs.Run, error)
	Unpark(ctx context.Context, runID string, end runs.EndReason) error
	Deliver(ctx context.Context, runID string, extra ...runs.ParkDelivery) (runs.DeliverResult, error)
}

// Options configure the service. Path is the daemon PATH, so the library
// finds the copies of this machine.
type Options struct {
	Home   string
	Strict bool
	Path   string
	// Build is the version of this binary, for the library CLI.
	Build string
	// LocalURL is the API address of this daemon, for the MCP proxy URLs
	// of toolbed servers.
	LocalURL string
	// Open opens a bed. Nil means atb.Open. Tests set a fake.
	Open func(context.Context, atb.Options) (Bed, error)
}

// Service owns the Trebi layer, the workspace needs, and the tool asks.
type Service struct {
	st     *store.Store
	home   atb.Home
	opts   Options
	open   func(context.Context, atb.Options) (Bed, error)
	hooks  []hookTarget
	ws     workspaceDirs
	alerts alerter
	runs   runParker
	uses   toolUses
	conn   *connectors.Service
	// installs wakes the install worker.
	installs chan struct{}
	views    *viewCache
	now      func() time.Time
	localURL string
	log      *slog.Logger
}

// New builds the service with the library and the Claude and Codex hooks.
func New(st *store.Store, o Options) *Service {
	open := o.Open
	if open == nil {
		open = func(ctx context.Context, ao atb.Options) (Bed, error) { return atb.Open(ctx, ao) }
	}
	s := newWith(st, open, nil, o)
	s.hooks = s.libHooks()
	return s
}

// loginBedOf returns the login part of a bed, or nil when the bed has none.
func loginBedOf(b Bed) LoginBed {
	if p, ok := b.(interface{ Logins() *atb.Logins }); ok {
		return p.Logins()
	}
	if p, ok := b.(interface{ Logins() LoginBed }); ok {
		return p.Logins()
	}
	return nil
}

func newWith(st *store.Store, open func(context.Context, atb.Options) (Bed, error), hooks []hookTarget, o Options) *Service {
	o.Home = cmp.Or(o.Home, home.ToolbedDir())
	s := &Service{st: st, home: atb.NewHome(o.Home), opts: o, open: open, hooks: hooks,
		installs: make(chan struct{}, 1), now: time.Now, localURL: cmp.Or(o.LocalURL, "http://127.0.0.1:7433"),
		log: slog.Default().With("source", "toolbed")}
	s.views = newViewCache(func() time.Time { return s.now() })
	return s
}

func (s *Service) WithAlerts(a alerter) *Service {
	s.alerts = a
	return s
}

// WithRuns gives the service the runs. A value that also reads the tools
// that past runs used gives the view of the tools that only this machine
// has.
func (s *Service) WithRuns(r runParker) *Service {
	s.runs = r
	if u, ok := r.(toolUses); ok {
		s.uses = u
	}
	return s
}

func (s *Service) WithWorkspaces(w workspaceDirs) *Service {
	s.ws = w
	return s
}

// WithConnectors gives the service the connector logins of the tools that
// have a connector of their program.
func (s *Service) WithConnectors(c *connectors.Service) *Service {
	s.conn = c
	return s
}

// Close ends the refreshes of the tool views.
func (s *Service) Close() { s.views.close() }

// Home is the toolbed home.
func (s *Service) Home() string { return s.home.Dir() }

// SetLocalURL sets the API address of this daemon for the proxy URLs of
// remote toolbed MCP servers.
func (s *Service) SetLocalURL(u string) {
	if u != "" {
		s.localURL = strings.TrimSuffix(u, "/")
	}
}

// ToolMCPURL is the address of the Trebi proxy of an MCP server.
func (s *Service) ToolMCPURL(name string) string {
	return s.localURL + "/v1/tools/" + url.PathEscape(name) + "/mcp"
}

// Strict reports whether runs get the strict PATH. The default is append.
func (s *Service) Strict() bool { return s.opts.Strict }

// ResolveTools gives the tool view of a launch. In strict mode it installs
// the user-space tools of the workspace, and stops the launch with an ask
// for a tool that needs an admin, a system install, or has no source.
func (s *Service) ResolveTools(ctx context.Context, n runs.ToolNeeds) (runs.ToolView, error) {
	env := map[string]string{envHome: s.home.Dir()}
	wsFile, set, hasSet := s.runFiles(ctx, &n)
	needs, err := s.runNeeds(wsFile, n.WorkingDir)
	if !s.Strict() {
		if err != nil {
			s.log.Warn("tool needs", "run_id", n.RunID, "err", err)
		}
		return s.appendView(ctx, n, wsFile, needs, env, set, hasSet), nil
	}
	if err != nil {
		return runs.ToolView{}, err
	}
	// The stub of a tool in a strict run must not install it.
	env[envReadOnly] = "1"
	view := runs.ToolView{Strict: true, SelfDir: home.SelfBinDir(), Floor: Floor, Needs: needs, Env: env}
	if len(needs) == 0 && !hasSet {
		return view, nil
	}
	b, err := s.openBed(ctx, n.WorkingDir, nonEmpty(wsFile), set)
	if err != nil {
		return runs.ToolView{}, fmt.Errorf("open the tools: %w", err)
	}
	if hasSet {
		needs = mergeNeeds(needs, b.LayerTools(set))
		view.Needs = needs
	}
	if len(needs) > 0 {
		missing, err := s.prepare(ctx, b, n, needs)
		if err != nil {
			return runs.ToolView{}, err
		}
		if len(missing) > 0 {
			return runs.ToolView{}, &runs.ToolsMissingError{Tools: missing}
		}
		if view.Dir, err = b.View(ctx, needs); err != nil {
			return runs.ToolView{}, fmt.Errorf("make the tool view: %w", err)
		}
		view.Mismatches = s.mismatches(ctx, b, needs)
		if view.Skills, err = s.runSkills(ctx, b, needs); err != nil {
			return runs.ToolView{}, fmt.Errorf("read the skills of the tools: %w", err)
		}
		if view.MCP, err = s.runMCP(ctx, b, needs); err != nil {
			return runs.ToolView{}, fmt.Errorf("read the MCP servers of the tools: %w", err)
		}
	}
	return view, nil
}

// ClassifyCommands gives the tool of each command of a run and where the
// tool comes from. It finds each command on the PATH of the run, then
// applies the first rule that is true:
//
//  1. The PATH has no copy: local, with no path.
//  2. A system folder of Floor has the copy and no manager owns it: basic.
//  3. The command or its package is in the needs of the workspace or of
//     the repository, or a needs layer or the repository file declares
//     it: workspace.
//  4. The Trebi layer or a tool set declares it: trebi.
//  5. The layer of the person or an include declares it: local, with
//     Layer.
//  6. Each other command: local.
//
// An error gives no map. The caller then keeps the commands as local.
func (s *Service) ClassifyCommands(ctx context.Context, n runs.ToolNeeds, cmds []string) (map[string]runs.CommandTool, error) {
	return s.classifyCommands(ctx, n, cmds, Floor)
}

// mergeNeeds merges tool names without duplicates, sorted.
func mergeNeeds(a, b []string) []string {
	out := slices.Concat(a, b)
	slices.Sort(out)
	return slices.Compact(out)
}

// ToolMCPUpstream gives the upstream URL of the MCP server of a tool for a
// run.
func (s *Service) ToolMCPUpstream(ctx context.Context, tool, runID string) (string, error) {
	b, err := s.bedForRun(ctx, runID)
	if err != nil {
		return "", err
	}
	servers, err := b.MCPServers(ctx, atb.MCPServersOptions{Tools: []string{tool}})
	if err != nil {
		if errors.Is(err, atb.ErrNotFound) {
			return "", fmt.Errorf("%w: %s has no MCP server", ErrNotFound, tool)
		}
		return "", err
	}
	if len(servers) == 0 || servers[0].URL == "" {
		return "", fmt.Errorf("%w: %s has no MCP server URL", ErrNotFound, tool)
	}
	return servers[0].URL, nil
}

// ToolMCPToken gives a bearer token of the MCP server of a tool for a run.
func (s *Service) ToolMCPToken(ctx context.Context, tool, runID string) (string, error) {
	b, err := s.bedForRun(ctx, runID)
	if err != nil {
		return "", err
	}
	var logins *atb.Logins
	if p, ok := b.(interface{ Logins() *atb.Logins }); ok {
		logins = p.Logins()
	}
	if logins == nil {
		return "", fmt.Errorf("%w: %s has no login store", ErrNotFound, tool)
	}
	tok, err := logins.Token(ctx, tool, atb.TokenOptions{})
	if err != nil {
		return "", err
	}
	return tok.Value, nil
}

// AgentSet is the tool set of one agent.
type AgentSet struct {
	File    string   `json:"file"`
	Include []string `json:"include"`
	Needs   []string `json:"needs"`
	Tools   []Tool   `json:"tools"`
	From    string   `json:"from"`
}

func fileExists(p string) bool {
	if p == "" {
		return false
	}
	fi, err := os.Stat(p)
	return err == nil && !fi.IsDir()
}

// AgentSet reads the tool set of one agent.
func (s *Service) AgentSet(ctx context.Context, workspaceID, agent string) (AgentSet, error) {
	out, _, err := s.readAgentSet(ctx, workspaceID, agent)
	return out, err
}

// AddAgentTool adds a tool to the set file of an agent.
func (s *Service) AddAgentTool(ctx context.Context, workspaceID, agent string, o AddOpts) (AgentSet, error) {
	dir, _, err := s.agentDir(ctx, workspaceID, agent)
	if err != nil {
		return AgentSet{}, err
	}
	name := strings.TrimSpace(o.Name)
	if name == "" {
		return AgentSet{}, fmt.Errorf("%w: name is required", ErrInvalid)
	}
	var src atb.Source
	if o.From != "" {
		if src, err = atb.ParseSource(o.From); err != nil {
			return AgentSet{}, fmt.Errorf("%w: from: %w", ErrInvalid, err)
		}
	}
	file := filepath.Join(dir, FileToolbed)
	cfg, err := atb.LoadConfig(file)
	if err != nil {
		return AgentSet{}, err
	}
	changed, err := cfg.Add(name, atb.ToolSpec{From: src})
	if err != nil {
		return AgentSet{}, mapInvalid(err)
	}
	if changed {
		if err := cfg.Save(); err != nil {
			return AgentSet{}, err
		}
		s.views.clear()
		s.emit(ctx, "tool.updated", "tool", name)
	}
	return s.AgentSet(ctx, workspaceID, agent)
}

// RemoveAgentTool removes a tool from the set file of an agent.
func (s *Service) RemoveAgentTool(ctx context.Context, workspaceID, agent, name string) (AgentSet, error) {
	dir, _, err := s.agentDir(ctx, workspaceID, agent)
	if err != nil {
		return AgentSet{}, err
	}
	file := filepath.Join(dir, FileToolbed)
	if !fileExists(file) {
		return AgentSet{}, fmt.Errorf("%w: %s", ErrNotFound, name)
	}
	cfg, err := atb.LoadConfig(file)
	if err != nil {
		return AgentSet{}, err
	}
	changed, err := cfg.Remove(strings.TrimSpace(name))
	if err != nil {
		return AgentSet{}, mapInvalid(err)
	}
	if !changed {
		return AgentSet{}, fmt.Errorf("%w: %s", ErrNotFound, name)
	}
	if err := cfg.Save(); err != nil {
		return AgentSet{}, err
	}
	s.views.clear()
	s.emit(ctx, "tool.updated", "tool", name)
	return s.AgentSet(ctx, workspaceID, agent)
}

// Needs reads the needs of a workspace.
func (s *Service) Needs(ctx context.Context, workspaceID string) (WorkspaceTools, error) {
	f, err := s.needsFile(ctx, workspaceID)
	if err != nil {
		return WorkspaceTools{}, err
	}
	rf, err := atb.LoadRepoFile(f)
	if err != nil {
		return WorkspaceTools{}, fmt.Errorf("read %s: %w", f, err)
	}
	out := WorkspaceTools{Needs: nonNil(rf.Needs), RepositoryNeeds: []string{}}
	userHome, _ := os.UserHomeDir()
	if p, ok, err := atb.FindRepoFile(filepath.Dir(f), userHome); err == nil && ok && filepath.Clean(p) != filepath.Clean(f) {
		if repo, err := atb.LoadRepoFile(p); err == nil {
			out.RepositoryNeeds = nonNil(repo.Needs)
		}
	}
	return out, nil
}

// AddNeed adds a tool to the needs of a workspace.
func (s *Service) AddNeed(ctx context.Context, workspaceID, name string) (WorkspaceTools, error) {
	return s.editNeeds(ctx, workspaceID, func(rf *atb.RepoFile) (bool, error) { return rf.Add(name) })
}

// RemoveNeed removes a tool from the needs of a workspace.
func (s *Service) RemoveNeed(ctx context.Context, workspaceID, name string) (WorkspaceTools, error) {
	return s.editNeeds(ctx, workspaceID, func(rf *atb.RepoFile) (bool, error) {
		ok, err := rf.Remove(name)
		if err == nil && !ok {
			return false, ErrNotFound
		}
		return ok, err
	})
}

// List gives each tool that a layer or a workspace declares.
func (s *Service) List(ctx context.Context) ([]Tool, error) {
	files, usedBy, err := s.allNeeds(ctx)
	if err != nil {
		return nil, err
	}
	b, err := s.openBed(ctx, "", files, "")
	if err != nil {
		return nil, err
	}
	rows, err := b.List(ctx, atb.ListOptions{})
	if err != nil {
		return nil, err
	}
	steps := map[string]atb.Step{}
	if plan, err := b.Plan(ctx, atb.SyncOptions{NoPlace: true}); err == nil {
		for _, st := range plan.Steps {
			steps[st.Tool] = st
		}
	}
	skills, err := b.SkillList(ctx, atb.SkillListOptions{})
	if err != nil {
		s.log.Warn("tool skills", "err", err)
	}
	byTool := map[string][]atb.SkillRow{}
	for _, sr := range skills {
		byTool[sr.Tool] = append(byTool[sr.Tool], sr)
	}
	expiry := map[string]time.Time{}
	if logins := loginBedOf(b); logins != nil {
		if statuses, serr := logins.MCPStatus(ctx, nil); serr == nil {
			for _, ms := range statuses {
				if ms.Kind == atb.MCPOAuth && ms.Status.LoggedIn && !ms.Status.Expiry.IsZero() {
					expiry[ms.Tool] = ms.Status.Expiry
				}
			}
		}
	}
	out := make([]Tool, 0, len(rows))
	for _, r := range rows {
		parts := toolParts{skills: byTool[r.Name], expiry: expiry[r.Name]}
		if r.MCP != "" {
			if w, werr := b.WhichMCP(ctx, r.Name); werr == nil {
				parts.mcp = &w
			} else {
				s.log.Warn("tool mcp", "tool", r.Name, "err", werr)
			}
		}
		if d, ok := b.Lookup(r.Name); ok {
			parts.login, parts.noCommands = specLoginKind(d.Spec), !d.Spec.HasCommands(d.Name)
		}
		if r.Login != nil {
			parts.login = r.Login.Kind
		}
		if s.conn != nil {
			parts.place = s.conn.ToolLoginPlace(r.Name)
		}
		out = append(out, toolOf(r, steps[r.Name], usedBy[r.Name], parts))
	}
	return out, nil
}

// Login starts the login of a tool. An OAuth server starts the browser flow;
// a tool login with a connector starts the login of that connector; a token
// is set with SetEnv.
func (s *Service) Login(ctx context.Context, name string) (LoginStart, error) {
	b, err := s.openAll(ctx)
	if err != nil {
		return LoginStart{}, err
	}
	d, ok := b.Lookup(name)
	if !ok {
		return LoginStart{}, fmt.Errorf("%w: %s", ErrNotFound, name)
	}
	switch specLoginKind(d.Spec) {
	case atb.LoginOAuth:
		if s.conn == nil {
			return LoginStart{}, fmt.Errorf("%w: oauth is not configured", ErrInvalid)
		}
		ls, err := s.conn.BeginToolLogin(ctx, name, d.Spec.MCP.URL)
		if err != nil {
			return LoginStart{}, err
		}
		return LoginStart{URL: ls.URL, Flow: ls.Flow, Done: ls.Done}, nil
	case atb.LoginCommand:
		if s.conn != nil {
			if ls, ok, err := s.conn.ToolLogin(ctx, name); err != nil {
				return LoginStart{}, err
			} else if ok {
				return LoginStart{URL: ls.URL, Flow: ls.Flow, Done: ls.Done}, nil
			}
		}
		return LoginStart{}, &terminalError{tool: name}
	case atb.LoginEnv:
		return LoginStart{}, fmt.Errorf("%w: set the value", ErrInvalid)
	default:
		return LoginStart{}, fmt.Errorf("%w: %s has no login", ErrInvalid, name)
	}
}

// Logout ends the login of a tool. An OAuth login and a token log out in the
// store; a tool login uses its connector, else it needs a terminal.
func (s *Service) Logout(ctx context.Context, name string) (Tool, error) {
	b, err := s.openAll(ctx)
	if err != nil {
		return Tool{}, err
	}
	d, ok := b.Lookup(name)
	if !ok {
		return Tool{}, fmt.Errorf("%w: %s", ErrNotFound, name)
	}
	switch specLoginKind(d.Spec) {
	case atb.LoginCommand:
		if s.conn != nil {
			if done, err := s.conn.ToolLogout(ctx, name); err != nil {
				return Tool{}, err
			} else if done {
				s.emit(ctx, "tool.updated", "tool", name)
				return s.Get(ctx, name)
			}
		}
		return Tool{}, &terminalError{tool: name}
	case atb.LoginOAuth, atb.LoginEnv:
		lb := loginBedOf(b)
		if lb == nil {
			return Tool{}, fmt.Errorf("%w: the login store is not ready", ErrInvalid)
		}
		if err := lb.Logout(ctx, name); err != nil {
			return Tool{}, loginErr(name, err)
		}
	default:
		return Tool{}, fmt.Errorf("%w: %s has no login", ErrInvalid, name)
	}
	s.emit(ctx, "tool.updated", "tool", name)
	return s.Get(ctx, name)
}

// SetEnv saves one value of the token of a tool. The key must be in the env
// list of the entry. The value never comes back in any reply.
func (s *Service) SetEnv(ctx context.Context, name, key, value string) (Tool, error) {
	return s.editEnv(ctx, name, key, func(l LoginBed) error { return l.SetEnv(ctx, name, key, value) })
}

// DeleteEnv removes one value of the token of a tool.
func (s *Service) DeleteEnv(ctx context.Context, name, key string) (Tool, error) {
	return s.editEnv(ctx, name, key, func(l LoginBed) error { return l.DeleteEnv(ctx, name, key) })
}

// loginErr maps a library error to a toolbed error.
func loginErr(name string, err error) error {
	switch {
	case errors.Is(err, atb.ErrNotFound):
		return fmt.Errorf("%w: %s", ErrNotFound, name)
	case errors.Is(err, atb.ErrInvalid):
		return fmt.Errorf("%w: %w", ErrInvalid, err)
	}
	return err
}

// Get gives one tool.
func (s *Service) Get(ctx context.Context, name string) (Tool, error) {
	list, err := s.List(ctx)
	if err != nil {
		return Tool{}, err
	}
	for _, t := range list {
		if t.Name == name {
			return t, nil
		}
	}
	return Tool{}, fmt.Errorf("%w: %s", ErrNotFound, name)
}

// Add adds a tool to the Trebi layer when no layer of the person or of a
// product names it, adds it to the needs of the workspace, and gets it.
func (s *Service) Add(ctx context.Context, o AddOpts) (Tool, error) {
	defer s.views.clear()
	name := strings.TrimSpace(o.Name)
	if name == "" {
		return Tool{}, fmt.Errorf("%w: name is required", ErrInvalid)
	}
	var src atb.Source
	if o.From != "" {
		var err error
		if src, err = atb.ParseSource(o.From); err != nil {
			return Tool{}, fmt.Errorf("%w: from: %w", ErrInvalid, err)
		}
	}
	if err := s.layerOn(); err != nil {
		return Tool{}, err
	}
	files, _, err := s.allNeeds(ctx)
	if err != nil {
		return Tool{}, err
	}
	b, err := s.openBed(ctx, "", files, "")
	if err != nil {
		return Tool{}, err
	}
	d, declared := b.Lookup(name)
	if src != "" || !declared || (!slices.Contains(d.Layers, atb.LayerYours) && !slices.Contains(d.Layers, atb.LayerProduct)) {
		if err := s.editLayer(func(c *atb.Config) (bool, error) { return c.Add(name, atb.ToolSpec{From: src}) }); err != nil {
			return Tool{}, err
		}
	}
	if o.WorkspaceID != "" {
		if _, err := s.AddNeed(ctx, o.WorkspaceID, name); err != nil {
			return Tool{}, err
		}
	}
	err = s.fetch(ctx, files, name)
	s.emit(ctx, "tool.updated", "tool", name)
	if err != nil {
		return Tool{}, err
	}
	return s.Get(ctx, name)
}

// Remove removes a tool from the Trebi layer. It never uninstalls a copy,
// and it refuses a tool that a workspace still needs.
func (s *Service) Remove(ctx context.Context, name string) error {
	defer s.views.clear()
	_, usedBy, err := s.allNeeds(ctx)
	if err != nil {
		return err
	}
	if ws := usedBy[name]; len(ws) > 0 {
		return &InUseError{Workspaces: ws}
	}
	removed := false
	if err := s.editLayer(func(c *atb.Config) (bool, error) {
		ok, err := c.Remove(name)
		removed = ok
		return ok, err
	}); err != nil {
		return err
	}
	if !removed {
		return fmt.Errorf("%w: %s is not a tool of Trebi", ErrNotFound, name)
	}
	s.emit(ctx, "tool.updated", "tool", name)
	return nil
}

// Pin ends the mismatch of a tool: the lock follows this machine, or with
// keep the locked version stays for jobs. It resolves the inbox item.
func (s *Service) Pin(ctx context.Context, name string, keep bool) (Tool, error) {
	defer s.views.clear()
	files, _, err := s.allNeeds(ctx)
	if err != nil {
		return Tool{}, err
	}
	b, err := s.openBed(ctx, "", files, "")
	if err != nil {
		return Tool{}, err
	}
	ms, _ := b.Mismatches(ctx) // no mismatch list leaves the item for the check
	if _, err := b.Pin(ctx, name, atb.PinOptions{Keep: keep}); err != nil {
		if errors.Is(err, atb.ErrNotFound) {
			return Tool{}, fmt.Errorf("%w: %s", ErrNotFound, name)
		}
		return Tool{}, err
	}
	for _, m := range ms {
		if m.Tool == name {
			s.resolve(ctx, alerts.ToolChangedSubject+m.ID(), "pinned")
		}
	}
	s.emit(ctx, "tool.updated", "tool", name)
	return s.Get(ctx, name)
}

// Sync gets the tools of one workspace, or of all workspaces and the Trebi
// layer when workspaceID is empty.
func (s *Service) Sync(ctx context.Context, workspaceID string) (SyncResult, error) {
	defer s.views.clear()
	var files []string
	var tools []string
	if workspaceID != "" {
		f, err := s.needsFile(ctx, workspaceID)
		if err != nil {
			return SyncResult{}, err
		}
		rf, err := atb.LoadRepoFile(f)
		if err != nil {
			return SyncResult{}, err
		}
		files, tools = []string{f}, rf.Needs
		if len(tools) == 0 {
			return SyncResult{Tools: []SyncTool{}}, nil
		}
	} else {
		var err error
		if files, _, err = s.allNeeds(ctx); err != nil {
			return SyncResult{}, err
		}
	}
	b, err := s.openBed(ctx, "", files, "")
	if err != nil {
		return SyncResult{}, err
	}
	rep, err := b.Sync(ctx, atb.SyncOptions{NoPlace: true, Tools: tools})
	if err != nil {
		return SyncResult{}, err
	}
	out := SyncResult{Tools: []SyncTool{}}
	for _, r := range rep.Results {
		t := SyncTool{Name: r.Step.Tool, Case: string(r.Step.Action), Version: r.Step.Version, Command: strings.Join(r.Step.Argv, " ")}
		if r.Err != nil {
			t.Error = r.Err.Error()
		}
		out.Tools = append(out.Tools, t)
	}
	s.emit(ctx, "tool.updated", "tool", "")
	return out, nil
}

// Check raises one tool_changed item for each change of a tool of Trebi or
// of a workspace, and resolves the items of the changes that ended. It also
// removes the old views.
func (s *Service) Check(ctx context.Context) error {
	files, usedBy, err := s.allNeeds(ctx)
	if err != nil {
		return err
	}
	b, err := s.openBed(ctx, "", files, "")
	if err != nil {
		return err
	}
	if _, err := b.PruneViews(atb.ViewMaxAge, s.now()); err != nil {
		s.log.Warn("prune tool views", "err", err)
	}
	ms, err := b.Mismatches(ctx)
	if err != nil {
		return err
	}
	cfg, err := atb.LoadConfig(s.layerPath())
	if err != nil {
		return err
	}
	seen, err := s.changeItems(ctx)
	if err != nil {
		return err
	}
	current := map[string]bool{}
	for _, m := range ms {
		_, ours := cfg.Tools[m.Tool]
		if m.Kept || (!ours && len(usedBy[m.Tool]) == 0) {
			continue
		}
		subject := alerts.ToolChangedSubject + m.ID()
		current[subject] = true
		if _, ok := seen[subject]; ok {
			continue
		}
		s.raise(ctx, alerts.RaiseOpts{Kind: alerts.KindToolChanged, Subject: subject,
			Body: fmt.Sprintf("%s changed from %s to %s on this machine. Your other machines use %s.", m.Tool, m.Locked, m.Local, m.Locked)})
	}
	for subject, open := range seen {
		if open && !current[subject] {
			s.resolve(ctx, subject, "resolved")
		}
	}
	return nil
}

// WorkspaceTools is the needs of a workspace, and the needs of the
// repository that holds its folder.
type WorkspaceTools struct {
	Needs           []string `json:"needs"`
	RepositoryNeeds []string `json:"repository_needs"`
}

// Doctor gives one finding for each problem or note of the library doctor.
func (s *Service) Doctor(ctx context.Context) []alerts.DoctorFinding {
	files, _, err := s.allNeeds(ctx)
	if err != nil {
		return nil
	}
	b, err := s.openBed(ctx, "", files, "")
	if err != nil {
		return []alerts.DoctorFinding{{ID: "toolbed:open", Severity: "warn", Code: "toolbed_open", Message: "Trebi cannot read the tools of this machine: " + err.Error()}}
	}
	rep, err := b.Doctor(ctx, atb.DoctorOptions{})
	if err != nil {
		s.log.Warn("tool doctor", "err", err)
		return nil
	}
	var out []alerts.DoctorFinding
	for _, f := range rep.Findings {
		sev := "info"
		switch f.Level {
		case atb.LevelProblem:
			sev = "warn"
		case atb.LevelNote:
		default:
			continue
		}
		out = append(out, alerts.DoctorFinding{
			ID: "toolbed:" + f.Area + ":" + f.Subject, Severity: sev, Code: "toolbed_" + f.Area,
			Message: strings.TrimSpace(f.Text + " " + f.Fix),
		})
	}
	return out
}

// EnsureLinks points the trebi and toolbed links of the run PATH to exe, and
// <toolbed home>/bin/toolbed too when no file is there. It removes the old
// agent-toolbed link of the run PATH and never replaces a file that is not a
// link.
func (s *Service) EnsureLinks(_ context.Context, exe string) error {
	if err := os.MkdirAll(home.SelfBinDir(), 0o755); err != nil {
		return err
	}
	if err := os.MkdirAll(s.home.Bin(), 0o700); err != nil {
		return err
	}
	var errs []error
	for _, p := range []string{
		filepath.Join(home.SelfBinDir(), "trebi"),
		filepath.Join(home.SelfBinDir(), atb.SelfCommand),
		filepath.Join(s.home.Bin(), atb.SelfCommand),
	} {
		errs = append(errs, linkTo(p, exe))
	}
	old := filepath.Join(home.SelfBinDir(), "agent-toolbed")
	if fi, err := os.Lstat(old); err == nil && fi.Mode()&os.ModeSymlink != 0 {
		errs = append(errs, os.Remove(old))
	} else if err != nil && !errors.Is(err, os.ErrNotExist) {
		errs = append(errs, err)
	}
	return errors.Join(errs...)
}

// runFiles gives the needs file of the workspace of a run and the tool set
// of its agent or its template. The agent folder comes from the job name
// when the run does not name it.
func (s *Service) runFiles(ctx context.Context, n *runs.ToolNeeds) (wsFile, set string, hasSet bool) {
	if n.WorkspaceID != "" && s.ws != nil {
		if f, err := s.needsFile(ctx, n.WorkspaceID); err == nil {
			wsFile = f
		}
		if n.AgentDir == "" && n.JobName != "" {
			if ws, err := s.ws.Get(ctx, n.WorkspaceID); err == nil && ws.Path != "" {
				agent := n.JobName
				if i := strings.IndexByte(agent, '/'); i >= 0 {
					agent = agent[:i]
				}
				n.AgentDir = filepath.Join(ws.Path, job.AgentsDir, agent)
			}
		}
	}
	set, hasSet = s.agentSet(*n)
	return wsFile, set, hasSet
}

// runPath gives the folders where a run finds a command, in the order of
// the PATH of the run and with no connector bins. Strict mode has the tool
// view, the Trebi links, and the system folders. Append mode has the
// daemon PATH, the Trebi links, the tool view, and <toolbed home>/bin.
func (s *Service) runPath(view string) []string {
	if s.Strict() {
		return slices.Concat(nonEmpty(view, home.SelfBinDir()), filepath.SplitList(Floor))
	}
	return slices.Concat(filepath.SplitList(s.opts.Path), nonEmpty(home.SelfBinDir(), view, s.home.Bin()))
}

// classifyCommands is ClassifyCommands. floor is the PATH that holds the
// system folders of the run.
func (s *Service) classifyCommands(ctx context.Context, n runs.ToolNeeds, cmds []string, floor string) (map[string]runs.CommandTool, error) {
	cmds = slices.DeleteFunc(slices.Clone(cmds), func(c string) bool { return c == "" })
	if len(cmds) == 0 {
		return map[string]runs.CommandTool{}, nil
	}
	wsFile, set, hasSet := s.runFiles(ctx, &n)
	needs, err := s.runNeeds(wsFile, n.WorkingDir)
	if err != nil {
		// The bed reads the same files and reports one that is not valid.
		s.log.Warn("tool needs", "run_id", n.RunID, "err", err)
	}
	b, err := s.openBed(ctx, n.WorkingDir, nonEmpty(wsFile), set)
	if err != nil {
		return nil, fmt.Errorf("open the tools: %w", err)
	}
	setNeeds := needs
	if hasSet {
		// The view has the tools of the set too, as in ResolveTools.
		setNeeds = mergeNeeds(needs, b.LayerTools(set))
	}
	view := ""
	if len(setNeeds) > 0 {
		if view, err = b.View(ctx, setNeeds); err != nil {
			return nil, fmt.Errorf("make the tool view: %w", err)
		}
	}
	owners, err := b.Owners(ctx, nil, cmds)
	if err != nil {
		return nil, fmt.Errorf("find the owners: %w", err)
	}
	names := slices.Clone(cmds)
	for _, pkgs := range owners {
		for _, p := range pkgs {
			names = append(names, p.Name)
		}
	}
	slices.Sort(names)
	cl := classifier{b: b, needs: needs, owners: owners, floor: floor, path: manager.Env{Path: s.runPath(view)}}
	if list, err := b.List(ctx, atb.ListOptions{Tools: slices.Compact(names)}); err != nil {
		// The version and the source of a tool are then not known.
		s.log.Warn("tool list", "run_id", n.RunID, "err", err)
	} else {
		cl.rows = make(map[string]atb.Row, len(list))
		for _, r := range list {
			cl.rows[r.Name] = r
		}
	}
	out := make(map[string]runs.CommandTool, len(cmds))
	for _, cmd := range cmds {
		out[cmd] = cl.tool(cmd)
	}
	return out, nil
}

// classifier gives the tool of each command of one run from what its bed
// knows. path is the PATH of the run and floor its system folders.
type classifier struct {
	b      Bed
	needs  []string
	owners map[string][]manager.Package
	rows   map[string]atb.Row
	path   manager.Env
	floor  string
}

// tool gives the row of one command, by the rules of ClassifyCommands.
func (c classifier) tool(command string) runs.CommandTool {
	found, _ := c.path.LookPath(command) // a command with no copy is local, not an error
	owner, owned := ownerOf(c.owners[command], found)
	d, declared := declaring(c.b, command, owner.Name)
	t := runs.CommandTool{Command: command, Path: found, Tool: command, Coverage: runs.CoverageLocal}
	if owned {
		t.Tool, t.Manager, t.Package = owner.Name, owner.Manager, owner.Name
	}
	if declared {
		t.Tool = d.Name
	}
	row := c.rows[t.Tool]
	t.Version = cmp.Or(row.Version, owner.Version)
	t.Source = sourceOf(row, owner)
	workspace := slices.Contains(c.needs, command) || (owned && slices.Contains(c.needs, owner.Name)) ||
		declared && (d.Layer == atb.LayerNeeds || d.Layer == atb.LayerRepo)
	// The numbers are the rules of ClassifyCommands.
	switch {
	case found == "": // 1
	case !owned && floorCopy(found, c.floor): // 2
		t.Coverage = runs.CoverageBasic
	case workspace: // 3
		t.Coverage = runs.CoverageWorkspace
	case !declared: // 6
	case d.Layer == atb.LayerProduct: // 4
		t.Coverage = runs.CoverageTrebi
	case d.Layer == atb.LayerYours, d.Layer == atb.LayerInclude: // 5
		t.Layer = declaredLayer(c.b, d)
	}
	return t
}

// ownerOf gives the package that gives the copy of a command that the run
// found. A link counts as its target: the tool view holds links to the
// copies. A run that found no copy gets the first owner of the daemon PATH.
func ownerOf(pkgs []manager.Package, found string) (manager.Package, bool) {
	if found == "" {
		if len(pkgs) > 0 {
			return pkgs[0], true
		}
		return manager.Package{}, false
	}
	real, _ := filepath.EvalSymlinks(found) // a copy that is gone has no real path
	for _, p := range pkgs {
		if p.Path == found {
			return p, true
		}
		if target, err := filepath.EvalSymlinks(p.Path); err == nil && real != "" && target == real {
			return p, true
		}
	}
	return manager.Package{}, false
}

// declaring gives the tool that declares a command: the tool with the name
// of the command, else the tool with the name of its package. A tool that
// gives no command of its own is no match.
func declaring(b Bed, command, pkg string) (atb.Declared, bool) {
	for _, name := range nonEmpty(command, pkg) {
		if d, ok := b.Lookup(name); ok && d.Spec.HasCommands(d.Name) {
			return d, true
		}
	}
	return atb.Declared{}, false
}

// sourceOf gives where a tool comes from: the source of its row (the lock,
// or the from: of its layer), else the exact source of its package, else
// <manager>:<package>.
func sourceOf(row atb.Row, owner manager.Package) string {
	switch {
	case row.Source != "":
		return string(row.Source)
	case owner.Source != "":
		return owner.Source
	case owner.Manager != "":
		return owner.Manager + ":" + owner.Name
	}
	return ""
}

// floorCopy reports whether a copy is in a system folder of the floor.
func floorCopy(found, floor string) bool {
	return slices.Contains(filepath.SplitList(floor), filepath.Dir(found))
}

// declaredLayer gives the layer that declares a tool as the person knows
// it: yours, or the label of the include that has the tool.
func declaredLayer(b Bed, d atb.Declared) string {
	p, ok := b.(interface{ Set() atb.Set })
	if !ok || d.Layer != atb.LayerInclude {
		return layerWord(d.Layer)
	}
	for _, l := range p.Set().Layers() {
		if l.Name == atb.LayerInclude {
			if _, ok := l.Tools[d.Name]; ok {
				return cmp.Or(l.Label, layerWord(d.Layer))
			}
		}
	}
	return layerWord(d.Layer)
}

// agentSet gives the tool set file of a run: the agent folder file, else
// the template folder file.
func (s *Service) agentSet(n runs.ToolNeeds) (path string, ok bool) {
	for _, dir := range []string{n.AgentDir, n.TemplateDir} {
		if dir == "" {
			continue
		}
		p := filepath.Join(dir, FileToolbed)
		if fi, err := os.Stat(p); err == nil && !fi.IsDir() {
			return p, true
		}
	}
	return "", false
}

// runSkills gives the skills of the set tools.
func (s *Service) runSkills(ctx context.Context, b Bed, needs []string) ([]runs.ToolSkill, error) {
	rows, err := b.SkillsFor(ctx, needs)
	if err != nil {
		return nil, err
	}
	want := map[string]bool{}
	for _, n := range needs {
		want[n] = true
	}
	out := make([]runs.ToolSkill, 0, len(rows))
	for _, r := range rows {
		if len(want) > 0 && r.Tool != "" && !want[r.Tool] {
			continue
		}
		if r.Name == "" || r.Path == "" {
			continue
		}
		out = append(out, runs.ToolSkill{Name: r.Name, Dir: r.Path})
	}
	return out, nil
}

// runMCP gives the MCP servers of the set tools. A remote OAuth or bearer
// server goes through the Trebi proxy and carries the run token.
func (s *Service) runMCP(ctx context.Context, b Bed, needs []string) ([]runs.ToolMCP, error) {
	if len(needs) == 0 {
		return nil, nil
	}
	servers, err := mcpServers(ctx, b, needs)
	if err != nil {
		return nil, err
	}
	seen := map[string]bool{}
	want := map[string]bool{}
	for _, n := range needs {
		want[n] = true
	}
	var out []runs.ToolMCP
	for _, srv := range servers {
		if srv.Tool != "" && len(want) > 0 && !want[srv.Tool] {
			continue
		}
		if seen[srv.Name] {
			continue
		}
		seen[srv.Name] = true
		m := runs.ToolMCP{Tool: srv.Tool}
		switch srv.Kind {
		case atb.MCPStdio:
			m.Server = agentwire.MCPServer{Name: srv.Name, Command: srv.Command, Args: slices.Clone(srv.Args)}
		case atb.MCPOAuth, atb.MCPBearer:
			m.Server = agentwire.MCPServer{Name: srv.Name, URL: s.ToolMCPURL(srv.Tool)}
			m.RunToken = true
		case atb.MCPHTTP:
			m.Server = agentwire.MCPServer{Name: srv.Name, URL: srv.URL}
		default:
			continue
		}
		out = append(out, m)
	}
	return out, nil
}

// mcpServers gives the MCP servers of the tools, one tool at a time when
// the library does not know the set.
func mcpServers(ctx context.Context, b Bed, needs []string) ([]atb.MCPServer, error) {
	servers, err := b.MCPServers(ctx, atb.MCPServersOptions{Tools: needs})
	if err == nil {
		return servers, nil
	}
	if !errors.Is(err, atb.ErrNotFound) {
		return nil, err
	}
	var many []atb.MCPServer
	for _, name := range needs {
		list, e := b.MCPServers(ctx, atb.MCPServersOptions{Tools: []string{name}})
		if errors.Is(e, atb.ErrNotFound) {
			continue
		}
		if e != nil {
			return nil, e
		}
		many = append(many, list...)
	}
	return many, nil
}

// bedForRun opens the bed of the tool set of a run.
func (s *Service) bedForRun(ctx context.Context, runID string) (Bed, error) {
	set := ""
	if s.runs != nil && runID != "" {
		if run, err := s.runs.Get(ctx, runID); err == nil && run != nil {
			n := runs.ToolNeeds{WorkspaceID: run.Workspace, JobID: run.JobID, JobName: run.JobName}
			if run.Template != nil {
				n.TemplateDir = run.Template.Dir
				if n.TemplateDir == "" && s.st != nil {
					if row, err := s.st.TemplateByID(ctx, run.Template.ID); err == nil {
						n.TemplateDir = row.Path
					}
				}
			}
			if s.ws != nil && run.Workspace != "" && run.JobName != "" {
				if ws, err := s.ws.Get(ctx, run.Workspace); err == nil && ws.Path != "" {
					agent := run.JobName
					if i := strings.IndexByte(agent, '/'); i >= 0 {
						agent = agent[:i]
					}
					n.AgentDir = filepath.Join(ws.Path, job.AgentsDir, agent)
				}
			}
			set, _ = s.agentSet(n)
		}
	}
	return s.openBed(ctx, "", nil, set)
}

// agentDir gives the folder of an agent and its workspace folder, and
// reports workspaces.ErrNotFound or ErrNotFound.
func (s *Service) agentDir(ctx context.Context, workspaceID, agent string) (dir, wsPath string, err error) {
	if s.ws == nil {
		return "", "", workspaces.ErrNotFound
	}
	ws, err := s.ws.Get(ctx, workspaceID)
	if errors.Is(err, sql.ErrNoRows) {
		return "", "", workspaces.ErrNotFound
	}
	if err != nil {
		return "", "", err
	}
	if agent == "" || agent != filepath.Base(agent) || strings.ContainsAny(agent, `/\`) {
		return "", "", fmt.Errorf("%w: agent %s", ErrNotFound, agent)
	}
	dir = filepath.Join(ws.Path, job.AgentsDir, agent)
	if fi, err := os.Stat(filepath.Join(dir, "AGENT.md")); err != nil || fi.IsDir() {
		return "", "", fmt.Errorf("%w: agent %s", ErrNotFound, agent)
	}
	return dir, ws.Path, nil
}

// agentSetFile gives the set file of an agent, from the agent folder when
// it exists, else the toolbed.yaml of its linked template.
func (s *Service) agentSetFile(ctx context.Context, workspaceID, wsPath, dir string) (string, string) {
	agentFile := filepath.Join(dir, FileToolbed)
	if fi, err := os.Stat(agentFile); err == nil && !fi.IsDir() {
		return agentFile, "agent"
	}
	j, _ := job.ParseFile(filepath.Join(dir, "AGENT.md"))
	if j == nil || j.Link == nil || j.Link.Ref == "" {
		return agentFile, "agent"
	}
	ref := j.Link.Ref
	if p := filepath.Join(wsPath, "templates", ref, FileToolbed); fileExists(p) {
		return p, "template"
	}
	if s.st != nil {
		rows, err := s.st.TemplateRows(ctx)
		if err == nil {
			for _, row := range rows {
				if row.Name != ref || (row.WorkspaceID != "" && row.WorkspaceID != workspaceID) {
					continue
				}
				if p := filepath.Join(row.Path, FileToolbed); fileExists(p) {
					return p, "template"
				}
			}
		}
	}
	return agentFile, "agent"
}

// readAgentSet gives the set of an agent from file.
func (s *Service) readAgentSet(ctx context.Context, workspaceID, agent string) (AgentSet, string, error) {
	dir, wsPath, err := s.agentDir(ctx, workspaceID, agent)
	if err != nil {
		return AgentSet{}, "", err
	}
	file, from := s.agentSetFile(ctx, workspaceID, wsPath, dir)
	cfg, err := atb.LoadConfig(file)
	if err != nil {
		return AgentSet{}, "", err
	}
	out := AgentSet{File: file, From: from, Include: make([]string, 0, len(cfg.Include)),
		Needs: nonNil(cfg.Needs), Tools: []Tool{}}
	for _, inc := range cfg.Include {
		out.Include = append(out.Include, string(inc))
	}
	names := map[string]bool{}
	for n := range cfg.Tools {
		if strings.TrimSpace(n) != "" {
			names[n] = true
		}
	}
	for _, n := range cfg.Needs {
		if strings.TrimSpace(n) != "" {
			names[n] = true
		}
	}
	sorted := make([]string, 0, len(names))
	for n := range names {
		sorted = append(sorted, n)
	}
	slices.Sort(sorted)
	for _, n := range sorted {
		spec := cfg.Tools[n]
		out.Tools = append(out.Tools, Tool{Name: n, Source: string(spec.From), Layer: "agent", UsedBy: []string{}})
	}
	return out, file, nil
}

// openAll opens the bed with the needs of every workspace.
func (s *Service) openAll(ctx context.Context) (Bed, error) {
	files, _, err := s.allNeeds(ctx)
	if err != nil {
		return nil, err
	}
	return s.openBed(ctx, "", files)
}

func (s *Service) editEnv(ctx context.Context, name, key string, edit func(LoginBed) error) (Tool, error) {
	b, err := s.openAll(ctx)
	if err != nil {
		return Tool{}, err
	}
	d, ok := b.Lookup(name)
	if !ok {
		return Tool{}, fmt.Errorf("%w: %s", ErrNotFound, name)
	}
	if d.Spec.MCP == nil || !slices.Contains(d.Spec.MCP.Env, key) {
		return Tool{}, fmt.Errorf("%w: %s does not list env %s", ErrInvalid, name, key)
	}
	lb := loginBedOf(b)
	if lb == nil {
		return Tool{}, fmt.Errorf("%w: the login store is not ready", ErrInvalid)
	}
	if err := edit(lb); err != nil {
		return Tool{}, loginErr(name, err)
	}
	s.emit(ctx, "tool.updated", "tool", name)
	return s.Get(ctx, name)
}

// fetch gets one declared tool on this machine.
func (s *Service) fetch(ctx context.Context, files []string, name string) error {
	b, err := s.openBed(ctx, "", files, "")
	if err != nil {
		return err
	}
	rep, err := b.Sync(ctx, atb.SyncOptions{NoPlace: true, Tools: []string{name}})
	if err != nil {
		return fmt.Errorf("get %s: %w", name, err)
	}
	for _, r := range rep.Results {
		if r.Step.Action == atb.ActionNoSource {
			return fmt.Errorf("%w: %s", ErrNoSource, name)
		}
		if r.Err != nil {
			return fmt.Errorf("get %s: %w", name, r.Err)
		}
	}
	return nil
}

// layerPath is the Trebi layer, a product layer in <home>/layers.
func (s *Service) layerPath() string { return filepath.Join(s.home.Layers(), "trebi.yaml") }

func (s *Service) self() []string {
	return []string{filepath.Join(s.home.Bin(), atb.SelfCommand)}
}

func userHome() string {
	h, _ := os.UserHomeDir()
	return h
}

// Tool is one tool of this machine, as the Tools page shows it.
type Tool struct {
	Name        string          `json:"name"`
	Version     string          `json:"version,omitempty"`
	Here        bool            `json:"here"`
	State       string          `json:"state"`
	InstalledBy string          `json:"installed_by,omitempty"`
	Source      string          `json:"source,omitempty"`
	Layer       string          `json:"layer,omitempty"`
	LockVersion string          `json:"lock_version,omitempty"`
	KeptVersion string          `json:"kept_version,omitempty"`
	UsedBy      []string        `json:"used_by"`
	StatePaths  []string        `json:"state_paths,omitempty"`
	Skills      []ToolSkillPart `json:"skills"`
	MCP         *ToolMCPPart    `json:"mcp,omitempty"`
	Login       *ToolLoginPart  `json:"login,omitempty"`
}

// ToolSkillPart is the skill part of a tool and the apps that use it.
type ToolSkillPart struct {
	Name   string   `json:"name"`
	Apps   []string `json:"apps"`
	State  string   `json:"state"`
	Source string   `json:"source,omitempty"`
}

// ToolMCPPart is the MCP server part of a tool and the apps that have it.
type ToolMCPPart struct {
	Kind  string   `json:"kind"`
	Apps  []string `json:"apps"`
	State string   `json:"state"`
	File  string   `json:"file,omitempty"`
}

// ToolLoginPart is the login part of a tool.
type ToolLoginPart struct {
	Kind      string    `json:"kind"`
	State     string    `json:"state"`
	ExpiresAt time.Time `json:"expires_at,omitzero"`
	Place     string    `json:"place,omitempty"`
}

// The states of the parts of a tool.
const (
	PartPlaced    = "placed"
	PartYoursWins = "yours_wins"
	PartChanged   = "changed"
	PartAddByHand = "add_by_hand"
	PartNotPlaced = "not_placed"

	LoginLoggedIn = "logged_in"
	LoginNeeds    = "needs_login"
	LoginExpired  = "expired"
	LoginUnknown  = "unknown"

	PlaceTool  = "tool"
	PlaceTrebi = "trebi"
)

// LoginStart is the first step of a login that a tool starts.
type LoginStart struct {
	URL  string `json:"url,omitempty"`
	Flow string `json:"flow,omitempty"`
	Done bool   `json:"done"`
}

// Tool states.
const (
	StateReady         = "ready"
	StateChanged       = "changed"
	StateTwoCopies     = "two_copies"
	StateInstallsOnUse = "installs_on_use"
	StateNeedsAdmin    = "needs_admin"
	StateNoSource      = "no_source"
	StateNotHere       = "not_here"
)

// layerFiles are the layer files of Trebi for the library.
func (s *Service) layerFiles() []atb.LayerFile {
	return []atb.LayerFile{{Name: atb.LayerProduct, Label: Label, Path: s.layerPath(), SkillsDir: home.SkillsDir()}}
}

// appendView is the tools of a launch in append mode: the daemon PATH, then
// the tool view of the workspace, then <toolbed home>/bin. A stub there
// installs its tool at the first call. A missing tool never stops the launch.
func (s *Service) appendView(ctx context.Context, n runs.ToolNeeds, wsFile string, needs []string, env map[string]string, set string, hasSet bool) runs.ToolView {
	view := runs.ToolView{SelfDir: home.SelfBinDir(), Floor: s.opts.Path, BinDir: s.home.Bin(), Needs: needs, Env: env}
	if len(needs) == 0 && !hasSet {
		return view
	}
	type cachedView struct {
		Dir    string           `json:"dir"`
		Needs  []string         `json:"needs"`
		Skills []runs.ToolSkill `json:"skills"`
		MCP    []runs.ToolMCP   `json:"mcp"`
	}
	key := viewKey(n.WorkingDir, wsFile+"\x00set:"+set, needs)
	usable := func(v string) bool {
		var old cachedView
		if json.Unmarshal([]byte(v), &old) != nil {
			return false
		}
		_, err := os.Stat(old.Dir) // PruneViews removes a view with no use
		return old.Dir == "" || err == nil
	}
	cv, err := s.views.get(key, usable, func(ctx context.Context) (string, error) {
		b, err := s.openBed(ctx, n.WorkingDir, nonEmpty(wsFile), set)
		if err != nil {
			return "", err
		}
		var out cachedView
		out.Needs = needs
		if hasSet {
			out.Needs = mergeNeeds(needs, b.LayerTools(set))
		}
		if len(out.Needs) > 0 {
			if out.Dir, err = b.View(ctx, out.Needs); err != nil {
				return "", err
			}
			if out.Skills, err = s.runSkills(ctx, b, out.Needs); err != nil {
				s.log.Warn("tool skills", "run_id", n.RunID, "err", err)
				out.Skills = nil
			}
			if out.MCP, err = s.runMCP(ctx, b, out.Needs); err != nil {
				s.log.Warn("tool mcp", "run_id", n.RunID, "err", err)
				out.MCP = nil
			}
		}
		data, err := json.Marshal(out)
		return string(data), err
	})
	if err != nil {
		s.log.Warn("tool view", "run_id", n.RunID, "err", err)
		return view
	}
	var out cachedView
	if json.Unmarshal([]byte(cv), &out) == nil {
		view.Dir, view.Skills, view.MCP = out.Dir, out.Skills, out.MCP
		if out.Needs != nil {
			view.Needs = out.Needs
		}
	}
	return view
}

// Exact returns the program of one exact tool version that Trebi needs for
// itself. It reads no store, so the CLI can use it with the daemon down.
func (s *Service) Exact(ctx context.Context, e atb.Exact, install bool) (string, error) {
	o := s.bedOptions("", nil)
	o.Path = cmp.Or(o.Path, os.Getenv("PATH"))
	b, err := s.open(ctx, o)
	if err != nil {
		return "", err
	}
	c, err := b.Exact(ctx, e, atb.ExactOptions{Install: install})
	return c.Path, err
}

// openBed opens the bed of a work folder with the needs files.
func (s *Service) openBed(ctx context.Context, workDir string, needs []string, setArgs ...string) (Bed, error) {
	return s.open(ctx, s.bedOptions(workDir, needs, setArgs...))
}

// bedOptions gives the library options of the bed of a work folder.
func (s *Service) bedOptions(workDir string, needs []string, setArgs ...string) atb.Options {
	layers := s.layerFiles()
	if len(setArgs) > 0 && setArgs[0] != "" {
		layers = append(layers, atb.LayerFile{Name: atb.LayerProduct, Label: "agent", Path: setArgs[0]})
	}
	return atb.Options{
		Home: s.home.Dir(), Layers: layers, WorkDir: workDir, UserHome: userHome(), Needs: needs,
		Path: s.opts.Path, Getenv: os.Getenv, Name: atb.SelfCommand, Self: s.self(), Logger: s.log,
	}
}

// FindTools answers the tools and the MCP servers of a needs check of a
// move for this machine. A tool is found when one of its commands is on the
// PATH of a run. A tool with no copy and a source that this machine can use
// has the state has_source; each other tool is missing. An MCP server is
// found when a layer brings it.
func (s *Service) FindTools(ctx context.Context, tools []machines.NeedTool, mcp []machines.NeedMCP) ([]machines.CheckItem, error) {
	out := make([]machines.CheckItem, 0, len(tools)+len(mcp))
	b, err := s.openAll(ctx)
	if err != nil {
		return nil, fmt.Errorf("open the tools: %w", err)
	}
	versions := toolVersions(ctx, b)
	managers := sync.OnceValue(func() []string { return managerNames(ctx, b) })
	path := manager.Env{Path: s.runPath("")}
	for _, t := range tools {
		out = append(out, toolCheck(t, path, versions, managers))
	}
	servers, err := b.MCPServers(ctx, atb.MCPServersOptions{})
	if err != nil {
		return nil, fmt.Errorf("read the MCP servers: %w", err)
	}
	for _, m := range mcp {
		it := machines.CheckItem{Kind: machines.CheckKindMCP, Name: m.Name, State: machines.CheckMissing, Runs: m.Runs}
		for _, srv := range servers {
			if srv.Name == m.Name {
				it.State = machines.CheckFound
				break
			}
		}
		out = append(out, it)
	}
	return out, nil
}

// toolVersions gives the version of each tool that the layers of this
// machine know, by name. An empty map means that the read failed.
func toolVersions(ctx context.Context, b Bed) map[string]string {
	versions := map[string]string{}
	if list, err := b.List(ctx, atb.ListOptions{}); err == nil {
		for _, r := range list {
			versions[r.Name] = r.Version
		}
	}
	return versions
}

// toolCheck says for one tool whether a command of the tool is on the PATH
// of a run, and, when not, whether this machine can get the tool from its
// source. managers gives the backends of the package managers of this
// machine.
func toolCheck(t machines.NeedTool, path manager.Env, versions map[string]string, managers func() []string) machines.CheckItem {
	it := machines.CheckItem{Kind: machines.CheckKindTool, Name: t.Name, State: machines.CheckMissing, Runs: t.Runs}
	for _, c := range t.Commands {
		if found, _ := path.LookPath(c); found != "" {
			it.State, it.Path, it.Version = machines.CheckFound, found, versions[t.Name]
			break
		}
	}
	if it.State == machines.CheckMissing && sourceUsable(t.Source, managers()) {
		it.State = machines.CheckCanGet
	}
	return it
}

// sourceUsable says whether this machine can get a tool from a source: the
// backend installs with no root, or a package manager of this machine is
// the backend.
func sourceUsable(source string, managers []string) bool {
	src, err := atb.ParseSource(source)
	return err == nil && (src.UserSpace() || slices.Contains(managers, src.Backend()))
}

// managerNames gives the backends of the package managers of this machine.
// An empty list means that a read failed, or that this machine has none.
func managerNames(ctx context.Context, b Bed) []string {
	ms, err := b.Managers(ctx)
	if err != nil {
		return nil
	}
	out := make([]string, 0, len(ms))
	for _, m := range ms {
		out = append(out, m.Name())
	}
	return out
}

// toolParts are the row fields that come from other library calls.
type toolParts struct {
	skills []atb.SkillRow
	mcp    *atb.WhichMCP
	login  atb.LoginKind
	expiry time.Time
	place  string
	// noCommands is a tool that has only a server or skills.
	noCommands bool
}

// specLoginKind gives the login kind of a tool spec, as the library does.
func specLoginKind(s atb.ToolSpec) atb.LoginKind {
	if len(s.Check) > 0 || len(s.Login) > 0 {
		return atb.LoginCommand
	}
	if s.MCP != nil {
		if s.MCP.Auth == atb.MCPAuthOAuth && s.MCP.URL != "" {
			return atb.LoginOAuth
		}
		if len(s.MCP.Env) > 0 {
			return atb.LoginEnv
		}
	}
	return ""
}

// toolOf maps a library row, its plan step, and its parts to the wire shape.
func toolOf(r atb.Row, st atb.Step, usedBy []string, parts toolParts) Tool {
	t := Tool{Name: r.Name, Version: r.Version, Here: r.Path != "", InstalledBy: r.InstalledBy, Source: string(r.Source),
		Layer: layerWord(r.Layer), LockVersion: r.Locked, UsedBy: nonNil(usedBy), Skills: []ToolSkillPart{}}
	if r.State != nil {
		t.StatePaths = []string{r.State.Path}
	}
	t.State, t.KeptVersion = toolState(r, st)
	t.Skills = toolSkillParts(parts.skills)
	t.MCP = toolMCPPart(parts.mcp)
	t.Login = toolLoginPart(r, parts)
	// A tool with no commands has no version, and is here when it has a server or a skill copy.
	if r.Path == "" {
		t.Version = ""
		t.Here = parts.noCommands && (parts.mcp != nil ||
			slices.ContainsFunc(parts.skills, func(sr atb.SkillRow) bool { return sr.Status != atb.SkillMissing }))
		if t.Here {
			t.State = StateReady
		}
	}
	return t
}

// toolState gives the state and kept version of a tool row.
func toolState(r atb.Row, st atb.Step) (state, kept string) {
	switch r.Status {
	case atb.StatusPresent:
		return StateReady, ""
	case atb.StatusMismatch:
		return StateChanged, ""
	case atb.StatusTwoCopies:
		return StateTwoCopies, r.Locked
	case atb.StatusNoSource:
		return StateNoSource, ""
	}
	return stepState(st.Action), ""
}

// toolSkillParts maps the skill rows of a tool.
func toolSkillParts(rows []atb.SkillRow) []ToolSkillPart {
	out := make([]ToolSkillPart, 0, len(rows))
	for _, sr := range rows {
		apps := []string{}
		for id, ok := range sr.Placed {
			if ok {
				apps = append(apps, string(id))
			}
		}
		slices.Sort(apps)
		out = append(out, ToolSkillPart{Name: sr.Name, Apps: apps, State: skillState(sr.Status), Source: sr.Source})
	}
	slices.SortFunc(out, func(a, b ToolSkillPart) int { return strings.Compare(a.Name, b.Name) })
	return out
}

// toolMCPPart maps the MCP server of a tool.
func toolMCPPart(m *atb.WhichMCP) *ToolMCPPart {
	if m == nil {
		return nil
	}
	server := m.Server
	apps := []string{}
	file := ""
	state := PartNotPlaced
	rank := map[string]int{PartNotPlaced: 0, PartPlaced: 1, PartYoursWins: 2, PartAddByHand: 3}
	for _, p := range m.Placed {
		if p.Name != server.Name && p.State != tbh.MCPGap {
			continue
		}
		if p.State == tbh.MCPPlacedOK {
			apps = append(apps, string(p.Harness))
		}
		if p.File != "" && (file == "" || p.State == tbh.MCPPlacedOK) {
			file = p.File
		}
		ps := mcpPlacementState(p.State)
		if rank[ps] > rank[state] {
			state = ps
		}
	}
	slices.Sort(apps)
	apps = slices.Compact(apps)
	return &ToolMCPPart{Kind: mcpKindWord(server.Kind, len(server.Env)), Apps: apps, State: state, File: file}
}

// toolLoginPart maps the login of a tool.
func toolLoginPart(r atb.Row, parts toolParts) *ToolLoginPart {
	kind := parts.login
	state := LoginUnknown
	if r.Login != nil {
		kind = r.Login.Kind
		state = loginStateWord(r.Login.State)
	}
	if kind == "" {
		return nil
	}
	place := cmp.Or(parts.place, PlaceTool)
	lp := &ToolLoginPart{Kind: loginKindWord(kind), State: state, Place: place}
	if kind == atb.LoginOAuth {
		switch {
		case !parts.expiry.IsZero():
			lp.ExpiresAt = parts.expiry
		case r.Login != nil && r.Login.Detail != "":
			if t, err := time.Parse(time.RFC3339, r.Login.Detail); err == nil {
				lp.ExpiresAt = t
			}
		}
	}
	return lp
}

func skillState(s atb.SkillStatus) string {
	switch s {
	case atb.SkillPlaced:
		return PartPlaced
	case atb.SkillYours:
		return PartYoursWins
	case atb.SkillMismatch:
		return PartChanged
	}
	return PartNotPlaced
}

func mcpPlacementState(s tbh.MCPState) string {
	switch s {
	case tbh.MCPPlacedOK:
		return PartPlaced
	case tbh.MCPYours, tbh.MCPEdited:
		return PartYoursWins
	case tbh.MCPManual:
		return PartAddByHand
	}
	return PartNotPlaced
}

func mcpKindWord(k atb.MCPKind, env int) string {
	switch k {
	case atb.MCPStdio:
		if env > 0 {
			return "token"
		}
		return "local"
	case atb.MCPBearer:
		return "token"
	case atb.MCPOAuth, atb.MCPHTTP:
		return "remote"
	}
	return "local"
}

func loginKindWord(k atb.LoginKind) string {
	switch k {
	case atb.LoginCommand:
		return "tool"
	case atb.LoginOAuth:
		return "oauth"
	case atb.LoginEnv:
		return "token"
	}
	return ""
}

func loginStateWord(s atb.LoginState) string {
	switch s {
	case atb.LoginOK:
		return LoginLoggedIn
	case atb.LoginNeeded:
		return LoginNeeds
	case atb.LoginEnded:
		return LoginExpired
	}
	return LoginUnknown
}

func stepState(a atb.Action) string {
	switch a {
	case atb.ActionInstall, atb.ActionSystem:
		return StateInstallsOnUse
	case atb.ActionNeedsRoot:
		return StateNeedsAdmin
	case atb.ActionNoSource:
		return StateNoSource
	}
	return StateNotHere
}

// layerWord is the layer as the Tools page names it.
func layerWord(l atb.LayerName) string {
	switch l {
	case atb.LayerYours:
		return "yours"
	case atb.LayerProduct:
		return "trebi"
	case atb.LayerRepo:
		return "repository"
	case atb.LayerNeeds:
		return "workspace"
	}
	return string(l)
}

// AddOpts names a tool to add, its source, and a workspace that needs it.
type AddOpts struct {
	Name        string `json:"name"`
	From        string `json:"from,omitempty"`
	WorkspaceID string `json:"workspace,omitempty"`
}

// layerOn gives ErrLayerOff when the user config turns off the product
// layers.
func (s *Service) layerOn() error {
	cfg, err := atb.LoadConfig(s.home.Config())
	if err != nil {
		return err
	}
	if len(cfg.Layers) > 0 && !slices.Contains(cfg.Layers, atb.LayerProduct) {
		return ErrLayerOff
	}
	return nil
}

// runNeeds is the needs of the workspace and of the repository of the run
// folder.
func (s *Service) runNeeds(wsFile, workDir string) ([]string, error) {
	var needs []string
	if wsFile != "" {
		rf, err := atb.LoadRepoFile(wsFile)
		if err != nil {
			return nil, err
		}
		needs = append(needs, rf.Needs...)
	}
	if workDir != "" {
		userHome, _ := os.UserHomeDir()
		p, ok, err := atb.FindRepoFile(workDir, userHome)
		if err != nil {
			return nil, err
		}
		if ok && filepath.Clean(p) != filepath.Clean(wsFile) {
			rf, err := atb.LoadRepoFile(p)
			if err != nil {
				return nil, err
			}
			needs = append(needs, rf.Needs...)
		}
	}
	slices.Sort(needs)
	return slices.Compact(needs), nil
}

// prepare plans the needs, installs the user-space tools, and gives the
// tools that stop the launch. A system install goes to the worker.
func (s *Service) prepare(ctx context.Context, b Bed, n runs.ToolNeeds, needs []string) ([]runs.MissingTool, error) {
	plan, err := b.Plan(ctx, atb.SyncOptions{NoPlace: true, Tools: needs})
	if err != nil {
		return nil, fmt.Errorf("plan the tools: %w", err)
	}
	var missing []runs.MissingTool
	var syncs []string
	for _, st := range plan.Steps {
		switch st.Action {
		case atb.ActionNeedsRoot, atb.ActionSystem:
			missing = append(missing, s.launchAsk(ctx, n, st))
		default:
			syncs = append(syncs, st.Tool)
		}
	}
	if len(syncs) == 0 {
		return missing, nil
	}
	rep, err := b.Sync(ctx, atb.SyncOptions{NoPlace: true, Tools: syncs})
	if err != nil {
		return nil, fmt.Errorf("get the tools: %w", err)
	}
	for _, r := range rep.Results {
		switch r.Step.Action {
		case atb.ActionNeedsRoot, atb.ActionNoSource:
			missing = append(missing, s.launchAsk(ctx, n, r.Step))
		case atb.ActionSystem:
			if r.Err != nil {
				r.Step.Action = atb.ActionNeedsRoot
				missing = append(missing, s.launchAsk(ctx, n, r.Step))
			}
		default:
			if r.Err != nil {
				return nil, fmt.Errorf("install %s: %w", r.Step.Tool, r.Err)
			}
		}
	}
	return missing, nil
}

// mismatches gives the mismatches of the needs.
func (s *Service) mismatches(ctx context.Context, b Bed, needs []string) []runs.ToolMismatch {
	ms, err := b.Mismatches(ctx)
	if err != nil {
		s.log.Warn("tool mismatches", "err", err)
		return nil
	}
	var out []runs.ToolMismatch
	for _, m := range ms {
		if slices.Contains(needs, m.Tool) {
			out = append(out, runs.ToolMismatch{Tool: m.Tool, Here: m.Local, Lock: m.Locked, Kept: m.Kept})
		}
	}
	return out
}

// SyncResult is what a sync did for each tool.
type SyncResult struct {
	Tools []SyncTool `json:"tools"`
}

// SyncTool is one tool of a sync. Case is the plan step.
type SyncTool struct {
	Name    string `json:"name"`
	Case    string `json:"case"`
	Version string `json:"version,omitempty"`
	Command string `json:"command,omitempty"`
	Error   string `json:"error,omitempty"`
}

// needsFile is the needs file of a workspace.
func (s *Service) needsFile(ctx context.Context, workspaceID string) (string, error) {
	if s.ws == nil {
		return "", errors.New("workspaces are not wired")
	}
	w, err := s.ws.Get(ctx, workspaceID)
	if errors.Is(err, sql.ErrNoRows) {
		return "", workspaces.ErrNotFound
	}
	if err != nil {
		return "", err
	}
	if w.Path == "" {
		return "", fmt.Errorf("workspace %s has no folder", workspaceID)
	}
	return filepath.Join(w.Path, atb.RepoFileName), nil
}

func (s *Service) editNeeds(ctx context.Context, workspaceID string, edit func(*atb.RepoFile) (bool, error)) (WorkspaceTools, error) {
	defer s.views.clear()
	f, err := s.needsFile(ctx, workspaceID)
	if err != nil {
		return WorkspaceTools{}, err
	}
	rf, err := atb.LoadRepoFile(f)
	if err != nil {
		return WorkspaceTools{}, fmt.Errorf("read %s: %w", f, err)
	}
	changed, err := edit(rf)
	if err != nil {
		return WorkspaceTools{}, mapInvalid(err)
	}
	if changed {
		if err := rf.Save(); err != nil {
			return WorkspaceTools{}, err
		}
		s.emit(ctx, "workspace.updated", "workspace", workspaceID)
	}
	return s.Needs(ctx, workspaceID)
}

// SetSources writes each named tool with its source into the tool file of
// the workspace. The source machine of a move calls it before the move, so
// the target gets the tools with the workspace.
func (s *Service) SetSources(ctx context.Context, workspaceID string, sources map[string]string) error {
	_, err := s.editNeeds(ctx, workspaceID, func(rf *atb.RepoFile) (bool, error) {
		var changed bool
		for _, name := range slices.Sorted(maps.Keys(sources)) {
			src, err := atb.ParseSource(sources[name])
			if err != nil {
				return false, mapInvalid(fmt.Errorf("%s: %w", name, err))
			}
			ok, err := rf.SetSource(name, src)
			if err != nil {
				return false, err
			}
			changed = changed || ok
		}
		return changed, nil
	})
	if err != nil {
		return mapInvalid(err)
	}
	return nil
}

// allNeeds gives the needs file of each workspace and the workspaces that
// need each tool.
func (s *Service) allNeeds(ctx context.Context) (files []string, usedBy map[string][]string, err error) {
	usedBy = map[string][]string{}
	if s.ws == nil {
		return nil, usedBy, nil
	}
	list, err := s.ws.List(ctx)
	if err != nil {
		return nil, nil, err
	}
	for _, w := range list {
		if w.Path == "" {
			continue
		}
		f := filepath.Join(w.Path, atb.RepoFileName)
		rf, err := atb.LoadRepoFile(f)
		if err != nil {
			s.log.Warn("read workspace tools", "workspace", w.ID, "err", err)
			continue
		}
		if len(rf.Needs) == 0 {
			continue
		}
		files = append(files, f)
		for _, n := range rf.Needs {
			usedBy[n] = append(usedBy[n], w.ID)
		}
	}
	return files, usedBy, nil
}

// editLayer changes the Trebi layer and saves it.
func (s *Service) editLayer(edit func(*atb.Config) (bool, error)) error {
	defer s.views.clear()
	if err := os.MkdirAll(s.home.Layers(), 0o700); err != nil {
		return err
	}
	cfg, err := atb.LoadConfig(s.layerPath())
	if err != nil {
		return err
	}
	changed, err := edit(cfg)
	if err != nil {
		return mapInvalid(err)
	}
	if !changed {
		return nil
	}
	return cfg.Save()
}

// changeItems gives the subject of each tool_changed item, and whether it
// is open. A change raises one item, also after a person closes it.
func (s *Service) changeItems(ctx context.Context) (map[string]bool, error) {
	rows, err := s.st.DB().QueryContext(ctx, `SELECT subject, done_at IS NULL FROM inbox_items WHERE alert_kind = ?`,
		string(alerts.KindToolChanged))
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := map[string]bool{}
	for rows.Next() {
		var subject string
		var open bool
		if err := rows.Scan(&subject, &open); err != nil {
			return nil, err
		}
		out[subject] = out[subject] || open
	}
	return out, rows.Err()
}

// linkTo points path to target. A file that is not a link stays.
func linkTo(path, target string) error {
	fi, err := os.Lstat(path)
	switch {
	case err == nil && fi.Mode()&os.ModeSymlink == 0:
		return nil
	case err == nil:
		if cur, _ := os.Readlink(path); cur == target {
			return nil
		}
	case !errors.Is(err, os.ErrNotExist):
		return err
	}
	tmp := path + ".tmp"
	_ = os.Remove(tmp) // a leftover of a failed earlier call
	if err := os.Symlink(target, tmp); err != nil {
		return err
	}
	return os.Rename(tmp, path)
}

func (s *Service) emit(ctx context.Context, topic, entity, id string) {
	if _, err := s.st.Append(ctx, store.BusEvent{Topic: topic, Entity: entity, EntityID: id, Action: "updated"}); err != nil {
		s.log.Warn("tool event", "topic", topic, "err", err)
	}
}

func (s *Service) raise(ctx context.Context, o alerts.RaiseOpts) string {
	if s.alerts == nil {
		return ""
	}
	id, err := s.alerts.Raise(ctx, o)
	if err != nil {
		s.log.Warn("tool alert", "kind", o.Kind, "err", err)
	}
	return id
}

func (s *Service) resolve(ctx context.Context, subject, how string) {
	if s.alerts == nil {
		return
	}
	if err := s.alerts.ResolveSubject(ctx, subject, how); err != nil {
		s.log.Warn("tool alert resolve", "subject", subject, "err", err)
	}
}

// mapInvalid gives ErrInvalid for a name that the library refuses.
func mapInvalid(err error) error {
	if errors.Is(err, atb.ErrInvalid) {
		return fmt.Errorf("%w: %w", ErrInvalid, err)
	}
	return err
}

func nonNil(s []string) []string {
	if s == nil {
		return []string{}
	}
	return s
}

func nonEmpty(s ...string) []string {
	return slices.DeleteFunc(s, func(v string) bool { return v == "" })
}
