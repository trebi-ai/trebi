// Action resolution: the runs side of Part F.3. The consumer owns the seam,
// so runs declares the result type and the interface; connectors implements
// it.
package runs

import (
	"context"
	"errors"
	"fmt"
	"os"
	"slices"
	"strings"

	agentwire "github.com/trebi-ai/agent-wire"
	"github.com/trebi-ai/trebi/internal/agentcli"
	"github.com/trebi-ai/trebi/internal/job"
	"github.com/trebi-ai/trebi/internal/secrets"
)

// ConnectorAction is one connector's contribution to a run.
type ConnectorAction struct {
	ID    string // connection id; connectors_json stores it
	Slug  string
	Title string
	MCP   *agentwire.MCPServer // nil for CLI-only actions
	Env   map[string]string    // connector env, secrets expanded
	// SecretEnv names the secret of each key of Env that holds one.
	SecretEnv map[string]string
	BinDir    string   // installed binaries; first on PATH
	Skill     string   // connector skill name, empty when none
	SkillDir  string   // empty when the connector names no skill
	Commands  []string // for the prompt hint
	Hint      string   // full prompt text; replaces the command line
	RunToken  bool     // the MCP server is the Trebi proxy; it gets the run token
	Note      string   // run log line at launch
	ReadOnly  bool     // the event read grant; not in connectors_json
	// CheckedDir holds stubs that refuse the raw commands of a connection
	// that sends through Trebi. It goes on PATH after every BinDir.
	CheckedDir string
	// Send is the effective send mode; empty when the connection cannot send.
	Send job.SendMode
	// Checked reports that Trebi checks the recipients of the run: the run has
	// no tool that sends on its own.
	Checked bool
	// App marks an action of an app of this machine: its skill and its prompt
	// line. It is no connection, so it stays out of connectors_json and of
	// the access record of the run.
	App bool
}

// ActionResolver resolves connector names to run actions.
type ActionResolver interface {
	// modes maps a slug or an id to its send mode.
	ResolveActions(ctx context.Context, workspaceID string, names []string, modes map[string]job.SendMode) ([]ConnectorAction, error)
	// GrantActions is the read-only action of the trigger connection. It
	// is nil when the connection has no read-only operation.
	GrantActions(ctx context.Context, workspaceID, connector string) (*ConnectorAction, error)
}

// AppActions gives the actions of the apps that the agent of a run uses: the apps of its owner agent, and the apps that a person added the agent to. The apps service satisfies it.
type AppActions interface {
	RunActions(ctx context.Context, workspaceID, jobID string) ([]ConnectorAction, error)
}

var (
	// ErrActionsInvalid is a connector name that cannot supply actions.
	ErrActionsInvalid = errors.New("connector actions invalid")
	// ErrActionsUnsupported is a harness or runtime that cannot take an MCP action.
	ErrActionsUnsupported = errors.New("harness runtime cannot take MCP actions")
	// ErrConnectorLogin is a connection that needs a new login.
	ErrConnectorLogin = errors.New("connection needs a login")
)

// EmailSource finds the address an agent sends from. *email.Service
// satisfies it.
type EmailSource interface {
	AgentAddress(ctx context.Context, workspaceID, agent string) (string, error)
}

// WithEmail wires the address lookup for the built-in email action.
func (s *Service) WithEmail(e EmailSource) *Service {
	s.email = e
	return s
}

// emailAction is the built-in email connector of one launch. The env makes
// `trebi email send` find the workspace and the sender, so the prompt
// command needs neither flag. A job sends as its owner agent. A run with no
// agent gets no email action.
func (s *Service) emailAction(ctx context.Context, opts LaunchOpts) (ConnectorAction, bool) {
	agent := job.OwnerOf(opts.JobName)
	if opts.Kind == KindAgent {
		agent = opts.JobName
	}
	if agent == "" {
		return ConnectorAction{}, false
	}
	env := map[string]string{"TREBI_WORKSPACE": opts.WorkspaceID, "TREBI_AGENT": agent}
	from := "the " + agent + " agent address"
	if s.email != nil {
		if addr, err := s.email.AgentAddress(ctx, opts.WorkspaceID, agent); err == nil && addr != "" {
			from += " (" + addr + ")"
		}
	}
	return ConnectorAction{
		ID: job.EmailConnector, Slug: job.EmailConnector, Title: "Email", Env: env,
		Hint: "Email: you send email from " + from + ". Send one message with:\n" +
			"  trebi email send --to <address> --subject \"<subject>\" --text \"<Markdown body>\"\n" +
			"Repeat --to for more recipients. Trebi renders the Markdown as the HTML part (see `trebi guide email-format`). " +
			"For a mail that you send on each run, fill a report and send it with --artifact <name> (see `trebi guide reports`); do not write its HTML. " +
			"For a layout Markdown cannot give, use --html-file <file> instead of --text, never both; Trebi makes the plain-text part from the HTML. Add --attach <file> to attach a file (repeatable).\n" +
			"Trebi sends only to your contacts and the admins of the workspace. If Trebi refuses a recipient, report it. Do not use a different mail tool.\n" +
			"Send an email only when your task asks for one. For other news, use `trebi notify send --title \"<one line>\" --text \"<Markdown>\"`: it goes to the Inbox of your people, and the result tells what happened for each person. " +
			"For a decision, use `trebi request create`.\n" +
			"When you answer a message, your final answer is the reply. Use this command only for a separate message.",
	}, true
}

// secretExpander expands the secret references of a launch env. The secrets
// service satisfies it.
type secretExpander interface {
	Expand(ctx context.Context, env map[string]string, u secrets.Use) (secrets.Expanded, error)
}

// runForgetter drops the exec grants of a run. The secrets service satisfies it.
type runForgetter interface {
	ForgetRun(runID string)
}

// WithSecrets wires the secret expander. An expander that has ForgetRun also
// gets the end of each run.
func (s *Service) WithSecrets(x secretExpander) *Service {
	s.secrets = x
	if f, ok := x.(runForgetter); ok {
		s.grants = f
	}
	return s
}

// WithActions wires the connector action resolver.
func (s *Service) WithActions(r ActionResolver) *Service {
	s.actions = r
	return s
}

// WithAppActions wires the apps of the runs. A run of a job or of an agent then gets the skill and the tool command of each app that its agent uses.
func (s *Service) WithAppActions(a AppActions) *Service {
	s.appActs = a
	return s
}

// actionEnv merges the env of every resolved action and sets the run PATH
// (runPath). It has no other key for an MCP-only connector, so MCP
// secrets never reach the shell of the run.
func actionEnv(actions []ConnectorAction, v ToolView) map[string]string {
	out := map[string]string{}
	for _, a := range actions {
		for k, val := range a.Env {
			out[k] = val
		}
	}
	for k, val := range v.Env {
		out[k] = val
	}
	out["PATH"] = runPath(actions, v)
	return out
}

// basePath is the PATH a run starts from: a job PATH (the escape hatch of
// one job), else the action PATH, else the daemon PATH.
func basePath(actEnv, jobEnv map[string]string) string {
	if p := jobEnv["PATH"]; p != "" {
		return p
	}
	if p := actEnv["PATH"]; p != "" {
		return p
	}
	return os.Getenv("PATH")
}

// mcpServers lists own, then the MCP servers of the resolved actions, then the
// servers of the tool view. The first server of a name wins.
func mcpServers(actions []ConnectorAction, v ToolView, own ...agentwire.MCPServer) []agentwire.MCPServer {
	var out []agentwire.MCPServer
	names := map[string]bool{}
	for _, m := range own {
		out = append(out, m)
		names[m.Name] = true
	}
	for _, a := range actions {
		if a.MCP != nil && !names[a.MCP.Name] {
			out = append(out, *a.MCP)
			names[a.MCP.Name] = true
		}
	}
	for _, m := range v.MCP {
		if m.Server.Name != "" && !names[m.Server.Name] {
			out = append(out, m.Server)
			names[m.Server.Name] = true
		}
	}
	return out
}

// actionSkills lists the skill projections of the resolved actions.
func actionSkills(actions []ConnectorAction) []agentwire.Skill {
	var out []agentwire.Skill
	for _, a := range actions {
		if a.SkillDir != "" {
			out = append(out, agentwire.Skill{Name: a.Skill, Dir: a.SkillDir})
		}
	}
	return out
}

// connectorHint names every CLI action for the run prompt (Part F.4). It is
// added to every launch with actions, not only wake launches.
func connectorHint(actions []ConnectorAction) string {
	var lines []string
	for _, a := range actions {
		if a.Hint != "" {
			lines = append(lines, a.Hint)
			continue
		}
		if len(a.Commands) == 0 && a.Skill == "" {
			continue
		}
		name := a.Slug
		if a.Title != "" && a.Title != a.Slug {
			name += " (" + a.Title + ")"
		}
		switch {
		case len(a.Commands) > 0 && a.Skill != "":
			lines = append(lines, "Connector "+name+": use "+strings.Join(a.Commands, ", ")+" (skill "+a.Skill+").")
		case len(a.Commands) > 0:
			lines = append(lines, "Connector "+name+": use "+strings.Join(a.Commands, ", ")+".")
		default:
			lines = append(lines, "Connector "+name+": skill "+a.Skill+".")
		}
	}
	return strings.Join(lines, "\n")
}

// hasMCP reports whether any resolved action injects an MCP server.
func hasMCP(actions []ConnectorAction) bool {
	for _, a := range actions {
		if a.MCP != nil {
			return true
		}
	}
	return false
}

// ActionsSupported checks decision 8 for one harness on one runtime. CLI
// actions (env plus skill) work everywhere; only MCP actions are gated. The
// CLI runtime asks agent-wire how the harness takes MCP servers. The pane
// runtime needs the tool's MCPInjector, so the launch path can not disagree
// with this check. A step run has no harness: Trebi calls the server for it.
func (s *Service) ActionsSupported(ctx context.Context, harness, runtime string, hasMCP bool) error {
	if !hasMCP || runtime == RuntimeSteps {
		return nil
	}
	tool := agentcli.Detect(harness)
	if runtime == "cli" {
		det, err := s.agentwireRuntime().Detect(ctx, agentwire.Harness(tool.Name()))
		if err == nil && det.Features.MCPInject != "" && det.Features.MCPInject != agentwire.MCPNone {
			return nil
		}
	} else if _, ok := tool.(agentcli.MCPInjector); ok {
		return nil
	}
	return fmt.Errorf("%w: %s on the %s runtime", ErrActionsUnsupported, harness, runtime)
}

// runTrebiMCP is the trebi MCP server with the token of the run. It replaces a
// trebi entry of the user for this run, so each call is a call of the run. It
// is empty for a harness that takes no server.
func (s *Service) runTrebiMCP(ctx context.Context, harness, runtime, token string) []agentwire.MCPServer {
	if s.trebiMCP == nil || s.ActionsSupported(ctx, harness, runtime, true) != nil {
		return nil
	}
	return s.trebiMCP(token, harness)
}

// KitSource finds the kit of the agent that owns a job. *workspaces.Service
// satisfies it.
type KitSource interface {
	OwnerKit(ctx context.Context, workspaceID, name string) *job.KitYAML
}

// ConnectorLoginError is a launch that needs a connection with no login.
// It matches ErrConnectorLogin.
type ConnectorLoginError struct {
	Connector string // the connection id
	Title     string
}

// SetKitSource wires the owner kit lookup for EffectiveActions.
func (s *Service) SetKitSource(k KitSource) {
	s.kits = k
}

// EffectiveActions returns the connector names, harness, and runtime that a
// launch of this job uses. j.Name is the job index name. A step job has no
// harness.
func (s *Service) EffectiveActions(ctx context.Context, ws string, j job.Job) (names []string, harness, runtime string, err error) {
	var kit *job.KitYAML
	if s.kits != nil {
		kit = s.kits.OwnerKit(ctx, ws, j.Name)
	}
	names = connectorNames(j.Connectors, kit)
	if j.IsSteps() {
		return names, "", RuntimeSteps, nil
	}
	harness = j.ResolvedHarness(kit)
	runtime = "tui"
	if s.wantsCLI(agentcli.Detect(harness), LaunchOpts{CreateOpts: CreateOpts{Runtime: j.Runtime}}) {
		runtime = "cli"
	}
	return names, harness, runtime, nil
}

func (e *ConnectorLoginError) Error() string { return "log in again to " + e.Title }

// Is matches ErrConnectorLogin.
func (e *ConnectorLoginError) Is(target error) bool { return target == ErrConnectorLogin }

// connectorNames is the connector list of a launch: the kit list, then the
// names the job adds.
func connectorNames(jobList []string, kit *job.KitYAML) []string {
	var kitList []string
	if kit != nil {
		kitList = kit.Connectors
	}
	var out []string
	seen := map[string]bool{}
	for _, n := range slices.Concat(kitList, jobList) {
		if n != "" && !seen[n] {
			seen[n] = true
			out = append(out, n)
		}
	}
	return out
}
