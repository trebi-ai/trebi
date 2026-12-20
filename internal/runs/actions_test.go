package runs

import (
	"context"
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"

	agentwire "github.com/trebi-ai/agent-wire"
	"github.com/trebi-ai/trebi/internal/agentcli"
	"github.com/trebi-ai/trebi/internal/dispatch"
	"github.com/trebi-ai/trebi/internal/home"
	"github.com/trebi-ai/trebi/internal/job"
	"github.com/trebi-ai/trebi/internal/storetest"
)

// TestActionEnvMergesConnectorEnv proves only CLI action env reaches the run
// shell when connectors mix MCP and CLI actions.
func TestActionEnvMergesConnectorEnv(t *testing.T) {
	t.Parallel()
	actions := []ConnectorAction{
		{Slug: "files", Env: map[string]string{"ROOT": "/srv"}},
		{Slug: "search", MCP: &agentwire.MCPServer{Name: "search", Command: "npx"}, Env: nil},
		{Slug: "db", Env: map[string]string{"ROOT": "/data", "MODE": "ro"}},
	}
	env := actionEnv(actions, ToolView{})
	delete(env, "PATH")
	if env["ROOT"] != "/data" || env["MODE"] != "ro" || len(env) != 2 {
		t.Fatalf("env = %v", env)
	}
	if env := actionEnv(nil, ToolView{}); len(env) != 1 || env["PATH"] == "" {
		t.Fatalf("no actions must give only PATH: %v", env)
	}
}

// TestActionEnvPutsStubsAfterBins proves that a real command of a direct
// connection wins over a stub, and that a stub wins over the daemon PATH.
func TestActionEnvPutsStubsAfterBins(t *testing.T) {
	t.Parallel()
	env := actionEnv([]ConnectorAction{
		{Slug: "chat", CheckedDir: "/checked/chat"},
		{Slug: "db", BinDir: "/bin/db"},
	}, ToolView{})
	want := "/bin/db" + string(os.PathListSeparator) + "/checked/chat" + string(os.PathListSeparator)
	if !strings.HasPrefix(env["PATH"], want) {
		t.Fatalf("PATH = %q, want prefix %q", env["PATH"], want)
	}
}

// TestActionEnvIsNilForMCPOnly proves an MCP-only connector leaks no secret
// into the run shell.
func TestActionEnvIsNilForMCPOnly(t *testing.T) {
	t.Parallel()
	actions := []ConnectorAction{{
		Slug: "gh",
		MCP:  &agentwire.MCPServer{Name: "gh", Command: "npx", Env: map[string]string{"TOKEN": "secret:x"}},
	}}
	env := actionEnv(actions, ToolView{})
	delete(env, "PATH")
	if len(env) != 0 {
		t.Fatalf("env = %v; MCP secrets stay in the MCP config", env)
	}
}

// TestMCPServersListsOnlyMCPActions proves the CLI-only connector is absent.
func TestMCPServersListsOnlyMCPActions(t *testing.T) {
	t.Parallel()
	actions := []ConnectorAction{
		{Slug: "files", Commands: []string{"ls"}},
		{Slug: "gh", MCP: &agentwire.MCPServer{Name: "gh", Command: "npx", Args: []string{"-y", "gh"}}},
	}
	servers := mcpServers(actions, ToolView{})
	if len(servers) != 1 || servers[0].Name != "gh" || servers[0].Command != "npx" {
		t.Fatalf("servers = %+v", servers)
	}
	if hasMCP(actions) != true || hasMCP(actions[:1]) != false {
		t.Fatal("hasMCP must follow the MCP action")
	}
}

// TestActionSkillsNeedADir proves a skill without a directory is not
// projected: the harness would otherwise load an empty path.
func TestActionSkillsNeedADir(t *testing.T) {
	t.Parallel()
	dir := t.TempDir()
	actions := []ConnectorAction{
		{Slug: "psql", Skill: "postgres", SkillDir: dir},
		{Slug: "named-only", Skill: "postgres"},
	}
	skills := actionSkills(actions)
	if len(skills) != 1 || skills[0].Name != "postgres" || skills[0].Dir != dir {
		t.Fatalf("skills = %+v", skills)
	}
}

// TestConnectorHintLines proves the prompt hint names commands and skills and
// skips an MCP-only connector.
func TestConnectorHintLines(t *testing.T) {
	t.Parallel()
	actions := []ConnectorAction{
		{Slug: "psql", Commands: []string{"psql"}, Skill: "postgres"},
		{Slug: "gh", MCP: &agentwire.MCPServer{Name: "gh", Command: "npx"}},
		{Slug: "jq", Commands: []string{"jq", "yq"}},
	}
	hint := connectorHint(actions)
	if !strings.Contains(hint, "Connector psql: use psql (skill postgres).") {
		t.Fatalf("hint = %q", hint)
	}
	if !strings.Contains(hint, "Connector jq: use jq, yq.") {
		t.Fatalf("hint = %q", hint)
	}
	if strings.Contains(hint, "gh") {
		t.Fatalf("hint names an MCP-only connector: %q", hint)
	}
	titled := connectorHint([]ConnectorAction{{Slug: "wa-work", Title: "Work phone", Commands: []string{"whatsapp-cli"}}})
	if titled != "Connector wa-work (Work phone): use whatsapp-cli." {
		t.Fatalf("titled hint = %q", titled)
	}
}

// TestActionsSupportedMatrix proves decision 8: every harness takes CLI
// actions, the CLI runtime takes MCP actions where agent-wire injects them,
// and the pane runtime needs an MCPInjector tool.
func TestActionsSupportedMatrix(t *testing.T) {
	svc, ctx := paneStack(t)
	// No vendor binary on PATH: Detect then reports only the static features.
	t.Setenv("PATH", t.TempDir())
	for _, name := range []string{"claude", "pi", "grok", "gemini"} {
		for _, rt := range []string{"cli", "tui"} {
			if err := svc.ActionsSupported(ctx, name, rt, false); err != nil {
				t.Errorf("%s %s: CLI actions: %v", name, rt, err)
			}
		}
	}
	for _, name := range []string{"claude", "codex", "opencode", "copilot", "cursor", "gemini", "grok", "omp"} {
		if err := svc.ActionsSupported(ctx, name, "cli", true); err != nil {
			t.Errorf("%s: cli runtime takes MCP actions: %v", name, err)
		}
	}
	// pi needs a per-run home (decision 8).
	for _, name := range []string{"pi"} {
		if svc.ActionsSupported(ctx, name, "cli", true) == nil || svc.ActionsSupported(ctx, name, "tui", true) == nil {
			t.Errorf("%s: no runtime takes MCP actions", name)
		}
	}
	for _, name := range []string{"pi", "cursor", "grok", "omp", "gemini", "copilot"} {
		if err := svc.ActionsSupported(ctx, name, "tui", true); !errors.Is(err, ErrActionsUnsupported) {
			t.Errorf("%s: pane runtime takes no MCP action: %v", name, err)
		}
	}
	for _, name := range []string{"claude", "codex", "opencode"} {
		if err := svc.ActionsSupported(ctx, name, "tui", true); err != nil {
			t.Errorf("%s: pane runtime takes MCP actions: %v", name, err)
		}
	}
}

// TestClaudeInjectMCPWritesTightConfig proves the pane claude launch writes
// a private mcp-config file mode 0600, names it on the command line, and
// never overwrites a file.
func TestClaudeInjectMCPWritesTightConfig(t *testing.T) {
	t.Parallel()
	files := agentcli.RunFiles{Dir: t.TempDir(), RunID: "01JABCDEFGHJKMNPQRSTVWXYZ0"}
	plan := &agentcli.LaunchPlan{Command: "claude"}
	servers := []agentwire.MCPServer{{Name: "gh", Command: "npx", Args: []string{"-y", "gh"}}}
	inj := agentcli.Detect("claude").(agentcli.MCPInjector)
	if err := inj.InjectMCP(plan, servers, files); err != nil {
		t.Fatal(err)
	}
	path := files.Path("mcp.json")
	if !strings.Contains(plan.Command, "--mcp-config") || !strings.Contains(plan.Command, path) {
		t.Fatalf("command = %q", plan.Command)
	}
	st, err := os.Stat(path)
	if err != nil {
		t.Fatal(err)
	}
	if st.Mode().Perm() != 0o600 {
		t.Fatalf("mode = %v; want 0600", st.Mode().Perm())
	}
	body, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(string(body), `"gh"`) || !strings.Contains(string(body), "npx") {
		t.Fatalf("config = %s", body)
	}
	if err := inj.InjectMCP(&agentcli.LaunchPlan{Command: "claude"}, servers, files); err == nil {
		t.Fatal("second inject overwrote the file")
	}
}

// TestPaneClaudeMCPConfigLeavesJobDir proves a pane claude launch with an MCP
// action writes nothing under the working directory, and the run end removes
// the private file.
func TestPaneClaudeMCPConfigLeavesJobDir(t *testing.T) {
	svc, ctx := paneStack(t)
	wd := t.TempDir()
	opts := LaunchOpts{Actions: []ConnectorAction{{
		Slug: "gh",
		MCP:  &agentwire.MCPServer{Name: "gh", Command: "npx", Env: map[string]string{"TOKEN": "tok"}},
	}}}
	opts.WorkingDir = wd
	tool := agentcli.Detect("claude")
	plan, err := preparePlan(tool, "claude", &opts)
	if err != nil {
		t.Fatal(err)
	}
	if err := injectMCPPlan(tool, &plan, &opts); err != nil {
		t.Fatal(err)
	}
	if entries, _ := os.ReadDir(wd); len(entries) != 0 {
		t.Fatalf("working dir holds %v", entries)
	}
	id := opts.ID
	path := runFiles(id).Path("mcp.json")
	if st, err := os.Stat(path); err != nil || st.Mode().Perm() != 0o600 {
		t.Fatalf("private file %s: %v %v", path, st, err)
	}
	run, err := svc.Create(ctx, opts.CreateOpts)
	if err != nil {
		t.Fatal(err)
	}
	if run.ID != id {
		t.Fatalf("run id %s; want the preset %s", run.ID, id)
	}
	if err := svc.Terminate(ctx, id, StatusExited, EndKill, nil); err != nil {
		t.Fatal(err)
	}
	if _, err := os.Stat(path); !os.IsNotExist(err) {
		t.Fatalf("file survived the run end: %v", err)
	}
}

// TestRemoveStaleRunFiles proves the start sweep removes the private files
// of unknown and terminal runs and keeps those of a live run.
func TestRemoveStaleRunFiles(t *testing.T) {
	svc, ctx := paneStack(t)
	live, err := svc.Create(ctx, CreateOpts{JobID: "live", JobName: "live"})
	if err != nil {
		t.Fatal(err)
	}
	if err := os.MkdirAll(home.RunsLogDir(), 0o700); err != nil {
		t.Fatal(err)
	}
	keep := runFiles(live.ID).Path("mcp.json")
	gone := runFiles("01JABCDEFGHJKMNPQRSTVWXYZ0").Path("mcp.json")
	for _, p := range []string{keep, gone} {
		if err := os.WriteFile(p, []byte("{}"), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	if n, err := svc.RemoveStaleRunFiles(ctx); err != nil || n != 1 {
		t.Fatalf("removed %d: %v", n, err)
	}
	if _, err := os.Stat(keep); err != nil {
		t.Fatalf("live run file removed: %v", err)
	}
	if _, err := os.Stat(gone); !os.IsNotExist(err) {
		t.Fatalf("stale file kept: %v", err)
	}
}

// paneStack opens a runs service over a fresh home.
func paneStack(t *testing.T) (*Service, context.Context) {
	t.Helper()
	dir := t.TempDir()
	home.SetBase(dir)
	t.Setenv("TREBI_HOME", dir)
	t.Cleanup(func() { home.SetBase("") })
	st, err := storetest.OpenPath(filepath.Join(dir, "t.db"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = st.Close() })
	return New(st, nil, nil), context.Background()
}

// TestPaneEnvFileHidesActionEnvFromArgv proves the pane env file carries the
// connector env and stays mode 0600.
func TestPaneEnvFileHidesActionEnvFromArgv(t *testing.T) {
	t.Parallel()
	dir := t.TempDir()
	_, path, err := paneEnvFile(dir, "01RUN", "tok", "claude", "claude",
		map[string]string{"ROOT": "/srv"}, map[string]string{"EXTRA": "1"}, nil)
	if err != nil {
		t.Fatal(err)
	}
	st, err := os.Stat(path)
	if err != nil {
		t.Fatal(err)
	}
	if st.Mode().Perm() != 0o600 {
		t.Fatalf("mode = %v; want 0600", st.Mode().Perm())
	}
	body, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	text := string(body)
	if !strings.Contains(text, "ROOT") || !strings.Contains(text, "/srv") {
		t.Fatalf("env file = %s", text)
	}
	if !strings.Contains(text, "EXTRA") {
		t.Fatalf("env file drops the launch env: %s", text)
	}
}

// TestPaneResumeInjectsMCP proves the pane resume plan gets the MCP config
// like a fresh launch (P1-20).
func TestPaneResumeInjectsMCP(t *testing.T) {
	paneStack(t)
	opts := LaunchOpts{ResumeSessionID: "sess-1", Actions: []ConnectorAction{{
		Slug: "gh", MCP: &agentwire.MCPServer{Name: "gh", Command: "npx"},
	}}}
	tool := agentcli.Detect("claude")
	plan, err := preparePlan(tool, "claude", &opts)
	if err != nil {
		t.Fatal(err)
	}
	if err := injectMCPPlan(tool, &plan, &opts); err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(plan.Command, "--resume") || !strings.Contains(plan.Command, "--mcp-config") {
		t.Fatalf("resume command = %q", plan.Command)
	}
}

// TestPaneCodexSecretsOffCommandLine proves the codex pane command names env
// vars only; the values go to the 0600 env file (P1-21).
func TestPaneCodexSecretsOffCommandLine(t *testing.T) {
	paneStack(t)
	opts := LaunchOpts{Actions: []ConnectorAction{
		{Slug: "gh", MCP: &agentwire.MCPServer{Name: "gh", Command: "npx", Env: map[string]string{"GH_TOKEN": "s3cret-env"}}},
		{Slug: "api", MCP: &agentwire.MCPServer{Name: "api", URL: "https://x.test/mcp", Headers: map[string]string{"Authorization": "Bearer s3cret-hdr"}}},
	}}
	tool := agentcli.Detect("codex")
	plan, err := preparePlan(tool, "codex", &opts)
	if err != nil {
		t.Fatal(err)
	}
	if err := injectMCPPlan(tool, &plan, &opts); err != nil {
		t.Fatal(err)
	}
	if strings.Contains(plan.Command, "s3cret") {
		t.Fatalf("secret on the command line: %q", plan.Command)
	}
	if !strings.Contains(plan.Command, "env_vars") || !strings.Contains(plan.Command, "env_http_headers") {
		t.Fatalf("command = %q", plan.Command)
	}
	_, path, err := paneEnvFile(t.TempDir(), "01RUN", "tok", "codex", "codex", nil, nil, plan.Env)
	if err != nil {
		t.Fatal(err)
	}
	body, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(string(body), "s3cret-env") || !strings.Contains(string(body), "s3cret-hdr") {
		t.Fatalf("env file = %s", body)
	}

	// A job env value that differs from the MCP env is a conflict.
	opts.SecretEnv = map[string]string{"GH_TOKEN": "other"}
	plan, err = preparePlan(tool, "codex", &opts)
	if err != nil {
		t.Fatal(err)
	}
	if err := injectMCPPlan(tool, &plan, &opts); !errors.Is(err, ErrActionsInvalid) {
		t.Fatalf("conflict err = %v", err)
	}
}

// TestPaneOpenCodeMergesJobConfig proves the injected servers merge into an
// OPENCODE_CONFIG_CONTENT from the job env, and a value that is not a JSON
// object is refused (P1-22).
func TestPaneOpenCodeMergesJobConfig(t *testing.T) {
	paneStack(t)
	opts := LaunchOpts{
		SecretEnv: map[string]string{"OPENCODE_CONFIG_CONTENT": `{"theme":"dark","mcp":{"mine":{"type":"remote","url":"https://m.test"}}}`},
		Actions: []ConnectorAction{{
			Slug: "gh", MCP: &agentwire.MCPServer{Name: "gh", Command: "npx"},
		}},
	}
	tool := agentcli.Detect("opencode")
	plan, err := preparePlan(tool, "opencode", &opts)
	if err != nil {
		t.Fatal(err)
	}
	if err := injectMCPPlan(tool, &plan, &opts); err != nil {
		t.Fatal(err)
	}
	var cfg struct {
		Theme string                    `json:"theme"`
		MCP   map[string]map[string]any `json:"mcp"`
	}
	if err := json.Unmarshal([]byte(plan.Env["OPENCODE_CONFIG_CONTENT"]), &cfg); err != nil {
		t.Fatal(err)
	}
	if cfg.Theme != "dark" || cfg.MCP["mine"] == nil || cfg.MCP["gh"] == nil {
		t.Fatalf("config = %+v", cfg)
	}

	opts.SecretEnv = map[string]string{"OPENCODE_CONFIG_CONTENT": `["not","an","object"]`}
	plan, err = preparePlan(tool, "opencode", &opts)
	if err != nil {
		t.Fatal(err)
	}
	if err := injectMCPPlan(tool, &plan, &opts); !errors.Is(err, ErrActionsInvalid) {
		t.Fatalf("bad config err = %v", err)
	}
}

// TestConnectorNamesMergeKitAndJob proves a job list adds to the kit list
// with no duplicates.
func TestConnectorNamesMergeKitAndJob(t *testing.T) {
	t.Parallel()
	kit := &job.KitYAML{Connectors: []string{"email", "wa"}}
	got := connectorNames([]string{"wa", "discord"}, kit)
	if strings.Join(got, ",") != "email,wa,discord" {
		t.Fatalf("names = %v", got)
	}
	if got := connectorNames(nil, kit); strings.Join(got, ",") != "email,wa" {
		t.Fatalf("kit only = %v", got)
	}
	if got := connectorNames([]string{"gh"}, nil); strings.Join(got, ",") != "gh" {
		t.Fatalf("job only = %v", got)
	}
}

type fakeEmailSource map[string]string

func (f fakeEmailSource) AgentAddress(_ context.Context, _, agent string) (string, error) {
	return f[agent], nil
}

// TestResolveActionsBuildsEmail proves the email name needs no resolver: an
// owned job sends as its owner agent, and the prompt names the address.
func TestResolveActionsBuildsEmail(t *testing.T) {
	t.Parallel()
	s := (&Service{}).WithEmail(fakeEmailSource{"ellis": "ellis@mail.example.com"})
	opts := LaunchOpts{Kit: &job.KitYAML{Connectors: []string{"email"}}}
	opts.WorkspaceID, opts.JobName, opts.Kind = "ws1", "ellis/digest", KindJob
	if err := s.resolveActions(t.Context(), &opts); err != nil {
		t.Fatal(err)
	}
	if len(opts.Actions) != 1 || strings.Join(opts.Connectors, ",") != "email" {
		t.Fatalf("actions = %+v connectors = %v", opts.Actions, opts.Connectors)
	}
	env := actionEnv(opts.Actions, ToolView{})
	if env["TREBI_WORKSPACE"] != "ws1" || env["TREBI_AGENT"] != "ellis" {
		t.Fatalf("env = %v", env)
	}
	hint := connectorHint(opts.Actions)
	if !strings.Contains(hint, "ellis agent address (ellis@mail.example.com)") || !strings.Contains(hint, "trebi email send --to") {
		t.Fatalf("hint = %q", hint)
	}

	// An agent run sends as itself; a run with no owner agent gets no action.
	agent, ok := emailEnvOf(t, s, KindAgent, "watch")
	if !ok || agent["TREBI_AGENT"] != "watch" {
		t.Fatalf("agent env = %v", agent)
	}
	if top, ok := emailEnvOf(t, s, KindJob, "nightly"); ok {
		t.Fatalf("top-level env = %v", top)
	}
}

func emailEnvOf(t *testing.T, s *Service, kind, name string) (map[string]string, bool) {
	t.Helper()
	opts := LaunchOpts{JobConnectors: []string{"email"}}
	opts.WorkspaceID, opts.JobName, opts.Kind = "ws1", name, kind
	a, ok := s.emailAction(t.Context(), opts)
	return a.Env, ok
}

// fakeApps is the apps of a run in a test: the actions that it answers, or its error.
type fakeApps struct {
	actions []ConnectorAction
	err     error
}

func (f *fakeApps) RunActions(context.Context, string, string) ([]ConnectorAction, error) {
	return f.actions, f.err
}

// TestResolveActionsAppsOnly proves that a run with no connector and one app gets the skill and the prompt line of the app. The app is no connection: the connectors of the run stay empty.
func TestResolveActionsAppsOnly(t *testing.T) {
	t.Parallel()
	app := ConnectorAction{ID: "app:designs", Slug: "designs", Title: "Designs", App: true, Skill: "designs",
		SkillDir: "/apps/art_1/v1/skill", Hint: "Designs app: read the skill designs first."}
	s := (&Service{}).WithAppActions(&fakeApps{actions: []ConnectorAction{app}})
	opts := LaunchOpts{}
	opts.WorkspaceID, opts.JobID, opts.JobName, opts.Kind = "ws1", "agt_ellis", "ellis", KindAgent
	if err := s.resolveActions(t.Context(), &opts); err != nil {
		t.Fatal(err)
	}
	if len(opts.Actions) != 1 || opts.Actions[0].Hint != app.Hint || !opts.Actions[0].App {
		t.Fatalf("actions = %+v", opts.Actions)
	}
	if len(opts.Connectors) != 0 || opts.SendModes != nil {
		t.Fatalf("an app is a connection of the run: %v %v", opts.Connectors, opts.SendModes)
	}
	if hint := connectorHint(opts.Actions); hint != app.Hint {
		t.Fatalf("the prompt line = %q", hint)
	}
	if skills := requestSkills(opts); len(skills) != 1 || skills[0].Name != "designs" || skills[0].Dir != app.SkillDir {
		t.Fatalf("the session skills = %+v", skills)
	}
	if hasMCP(opts.Actions) {
		t.Fatal("an app brings an MCP server")
	}

	// A job gets the apps too. The assistant and a run with no job get none.
	for _, c := range []struct {
		name      string
		kind, job string
		want      int
	}{
		{"a job", KindJob, "jb_1", 1},
		{"a kind that is not set is a job", "", "jb_1", 1},
		{"the assistant", dispatch.KindAssistant, "agt_ellis", 0},
		{"a run with no job", KindAgent, "", 0},
	} {
		run := LaunchOpts{}
		run.Kind, run.JobID = c.kind, c.job
		if got := len(s.appActions(t.Context(), run)); got != c.want {
			t.Errorf("%s: %d actions, want %d", c.name, got, c.want)
		}
	}
	// With no apps wired, a launch gets none.
	if got := (&Service{}).appActions(t.Context(), LaunchOpts{CreateOpts: CreateOpts{JobID: "jb_1"}}); got != nil {
		t.Fatalf("a service with no apps answers %v", got)
	}
}

// TestResolveActionsAppError proves that a failing app resolver never fails a launch, and that the access record of a run leaves the apps out: they are no connections.
func TestResolveActionsAppError(t *testing.T) {
	svc, run := toolsSvc(t)
	svc.WithAppActions(&fakeApps{err: errors.New("the store is locked")})
	opts := LaunchOpts{CreateOpts: CreateOpts{JobID: run.JobID}}
	if err := svc.resolveActions(t.Context(), &opts); err != nil || opts.Actions != nil {
		t.Fatalf("a launch with a failing app resolver: err %v, actions %+v", err, opts.Actions)
	}
	svc.recordAccess(t.Context(), run.ID, []ConnectorAction{{ID: "con_1", Slug: "gh", Title: "GitHub"}, {ID: "app:designs", Slug: "designs", Title: "Designs", App: true}})
	got, err := svc.Get(t.Context(), run.ID)
	if err != nil {
		t.Fatal(err)
	}
	if len(got.Access) != 1 || got.Access[0].ID != "con_1" {
		t.Fatalf("the connections of the run = %+v, want GitHub only", got.Access)
	}
}

// TestPaneEnvFileHasResolvedValues proves the env file holds the resolved
// value of a secret and no reference.
func TestPaneEnvFileHasResolvedValues(t *testing.T) {
	t.Parallel()
	_, path, err := paneEnvFile(t.TempDir(), "01RUN", "tok", "claude", "claude", nil, map[string]string{"TOKEN": "v-resolved"}, nil)
	if err != nil {
		t.Fatal(err)
	}
	body, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(string(body), "v-resolved") || strings.Contains(string(body), "secret:") {
		t.Fatalf("env file = %s", body)
	}
}
