package runs

import (
	"context"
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

type fakeKit job.KitYAML

func (k *fakeKit) OwnerKit(context.Context, string, string) *job.KitYAML { return (*job.KitYAML)(k) }

// TestEffectiveActionsStepJob: a step job has the connections of its agent
// and its own, with no harness that an MCP server could stop.
func TestEffectiveActionsStepJob(t *testing.T) {
	t.Parallel()
	s := &Service{}
	s.SetKitSource(&fakeKit{Connectors: []string{"chat", "db"}})
	names, harness, runtime, err := s.EffectiveActions(t.Context(), "ws1",
		job.Job{Name: "ellis/digest", Runtime: job.RuntimeSteps, Connectors: []string{"db", "gh"}})
	if err != nil || strings.Join(names, ",") != "chat,db,gh" || harness != "" || runtime != RuntimeSteps {
		t.Fatalf("names %v harness %q runtime %q err %v", names, harness, runtime, err)
	}
	if err := s.ActionsSupported(t.Context(), harness, runtime, true); err != nil {
		t.Fatal(err)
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
