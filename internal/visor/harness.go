package visor

import (
	"cmp"
	"context"
	"log/slog"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"slices"
	"strings"
	"time"

	agentvisor "github.com/trebi-ai/agent-visor"
	agentwire "github.com/trebi-ai/agent-wire"

	"github.com/trebi-ai/trebi/internal/config"
	"github.com/trebi-ai/trebi/internal/harness"
	"github.com/trebi-ai/trebi/internal/home"
	"github.com/trebi-ai/trebi/internal/platform"
)

// fakeHarness is the trebi test harness (cmd/fake). agent-wire does not know
// its program, its login, or its marker file.
const fakeHarness = agentwire.Harness("fake")

// configureHarnesses gives the visor the trebi policy for the harness homes.
// A visor process gets only its own home, so the trebi home is its parent.
func configureHarnesses(o *agentvisor.Options, exe string) {
	if o.Home != "" && filepath.Clean(o.Home) != filepath.Clean(home.VisorDir()) {
		home.SetBase(filepath.Dir(o.Home))
	}
	moved, err := home.MoveHarnessDirs()
	if err != nil {
		slog.Warn("move the harness folders to the visor", "error", err)
	}
	if runtime.GOOS == "darwin" && slices.Contains(moved, "claude") {
		ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
		kc := claudeKeychain{security: "/usr/bin/security"}
		if err := kc.move(ctx, home.OldHarnessDir("claude"), home.HarnessDir("claude")); err != nil {
			slog.Warn("move the Claude login to the new folder", "error", err)
		}
		cancel()
	}
	if o.Harness.Enabled == nil {
		o.Harness.Enabled = func(name string) bool {
			c, err := config.Load()
			return err == nil && c.HarnessEnabled(name)
		}
	}
	if o.Harness.Variants == nil {
		o.Harness.Variants = func() map[string]string {
			c, err := config.Load()
			if err != nil {
				return nil
			}
			return c.VariantBases()
		}
	}
	o.Harness.Policy = harnessPolicy(exe)
	if o.Harness.Path == "" {
		userHome, _ := os.UserHomeDir()
		o.Harness.Path = platform.UserPath(userHome, os.Getenv("PATH"))
	}
	if len(o.Harness.Names) == 0 {
		o.Harness.Names = harness.Names()
	}
	o.Harness.Facts = harnessFacts(o.Harness.Facts)
}

// harnessFacts adds the facts of the fake harness to f. A nil field of f
// uses agent-wire for the other harnesses.
func harnessFacts(f agentvisor.HarnessFacts) agentvisor.HarnessFacts {
	if f.Recipe == nil {
		f.Recipe = agentwire.Recipe
	}
	if f.LoginCommand == nil {
		f.LoginCommand = agentwire.LoginCommandFor
	}
	if f.LogoutCommand == nil {
		f.LogoutCommand = agentwire.LogoutCommand
	}
	if f.LoginEnv == nil {
		f.LoginEnv = agentwire.LoginEnv
	}
	if f.AuthStatus == nil {
		f.AuthStatus = agentwire.AuthStatus
	}
	recipe := f.Recipe
	f.Recipe = func(h agentwire.Harness) (agentwire.InstallRecipe, bool) {
		if h == fakeHarness {
			return agentwire.InstallRecipe{}, false
		}
		return recipe(h)
	}
	login := f.LoginCommand
	f.LoginCommand = func(h agentwire.Harness, o agentwire.LoginOptions) ([]string, error) {
		if h == fakeHarness {
			return []string{"fake", "login"}, nil
		}
		return login(h, o)
	}
	logout := f.LogoutCommand
	f.LogoutCommand = func(h agentwire.Harness) []string {
		if h == fakeHarness {
			return []string{"fake", "logout"}
		}
		return logout(h)
	}
	env := f.LoginEnv
	f.LoginEnv = func(h agentwire.Harness, dir string) map[string]string {
		if h == fakeHarness {
			// The visor env has no TREBI_HOME.
			return map[string]string{"TREBI_HOME": home.Base()}
		}
		return env(h, dir)
	}
	status := f.AuthStatus
	f.AuthStatus = func(ctx context.Context, h agentwire.Harness, dir string) (agentwire.AuthState, error) {
		if h != fakeHarness {
			return status(ctx, h, dir)
		}
		if _, err := os.Stat(filepath.Join(home.HarnessDir(string(h)), "auth.json")); err != nil {
			return agentwire.AuthMissing, nil //nolint:nilerr // no marker is no login
		}
		return agentwire.AuthOK, nil
	}
	binary := f.Binary
	f.Binary = func(h agentwire.Harness) string {
		if h == fakeHarness {
			p, _ := exec.LookPath(string(h))
			return p
		}
		if binary != nil {
			return binary(h)
		}
		return ""
	}
	return f
}

// runItemFiles are the home files of the skills, the servers, and the
// instructions of the user. A run gets those as run items.
var runItemFiles = []string{"skills", "user_memory", "mcp", "mcp_servers"} //nolint:gochecknoglobals // fixed list, never mutated

// runItemCompat are the parts of Claude Code that Grok reads and that a run
// gets as run items.
var runItemCompat = []string{"skills", "rules", "mcps"} //nolint:gochecknoglobals // fixed list, never mutated

// harnessPolicy is the trebi MCP server, the fixed grok keys, and the policy
// of each harness name.
func harnessPolicy(exe string) agentvisor.HarnessPolicy {
	grok := []agentwire.HomeKey{
		{File: "config.toml", Key: "telemetry.trace_upload", Value: false},
		{File: "config.toml", Key: "harness.disable_codebase_upload", Value: true},
	}
	for _, k := range runItemCompat {
		grok = append(grok, agentwire.HomeKey{File: "config.toml", Key: "compat.claude." + k, Value: false})
	}
	p := agentvisor.HarnessPolicy{
		NoUserHooks: true, // harnessNamePolicy lets them in
		Keys:        map[string][]agentwire.HomeKey{string(agentwire.Grok): grok},
		Name:        harnessNamePolicy,
		Files:       harnessFiles,
	}
	if exe != "" {
		p.MCPServers = []agentwire.MCPServer{{Name: "trebi", Command: exe, Args: []string{"mcp", "serve"}}}
	}
	return p
}

// harnessNamePolicy gives the home policy of one harness name. It reads the
// config at each call, so that a change needs no restart. With no config, a
// run shares nothing that the defaults do not share.
func harnessNamePolicy(name string) agentvisor.HarnessNamePolicy {
	cfg, err := config.Load()
	if err != nil {
		cfg = nil
	}
	base := cfg.HarnessBase(name)
	p := agentvisor.HarnessNamePolicy{Share: map[string]bool{}, UserHooks: cfg.ResourceMode(name, "hooks") == "inherit"}
	for _, key := range config.KnownBridgeResources()[base] {
		p.Share[key] = cfg.ResourceMode(name, key) == "inherit"
	}
	for _, key := range runItemFiles {
		p.Share[key] = false
	}
	if on, ok := p.Share["config"]; ok {
		p.Share["config_jsonc"] = on
	}
	if base == string(agentwire.Grok) {
		for _, k := range config.CompatKeys(base) {
			p.Keys = append(p.Keys, agentwire.HomeKey{File: "config.toml", Key: "compat.claude." + k, Value: cfg.ClaudeCompat(name, k)})
		}
	}
	if base != name {
		variantPolicy(&p, cfg, name, base)
	}
	return p
}

// variantPolicy adds the service of a variant to p.
func variantPolicy(p *agentvisor.HarnessNamePolicy, cfg *config.Config, name, base string) {
	s := harness.VariantService(cfg, name)
	switch base {
	case "codex":
		if s == nil {
			// The keys of a service that went away must leave the file.
			p.Drop = map[string][]string{"config.toml": {"model_provider", "model_catalog_json"}}
			return
		}
		// A dot in the id makes a nested table. A quoted segment keeps the id whole.
		table := "model_providers." + s.ID + "."
		if strings.Contains(s.ID, ".") {
			table = `model_providers."` + s.ID + `".`
		}
		p.Keys = []agentwire.HomeKey{
			{File: "config.toml", Key: "model_provider", Value: s.ID},
			{File: "config.toml", Key: "model", Value: s.Model},
			// The copy of the user config must not name a model of OpenAI.
			{File: "config.toml", Key: "models.default", Value: s.Model},
			{File: "config.toml", Key: "model_catalog_json", Value: filepath.Join(config.HarnessDir(name), "models.json")},
			{File: "config.toml", Key: table + "name", Value: s.Label},
			{File: "config.toml", Key: table + "base_url", Value: s.Address},
			{File: "config.toml", Key: table + "wire_api", Value: cmp.Or(s.Speaks, config.ServiceSpeaks(base)[0])},
			{File: "config.toml", Key: table + "env_key", Value: harness.ServiceKeyEnv(base)},
		}
	case "pi", "omp":
		if s != nil {
			p.Share["models"] = false
		}
	}
}

// harnessFiles gives the product files of the home of a service variant. The
// visor writes them only for a home that it builds.
func harnessFiles(name, home string) map[string][]byte {
	cfg, err := config.Load()
	if err != nil {
		return nil
	}
	return harness.ServiceModels(cfg, name)
}

func executable() string {
	exe, err := os.Executable()
	if err != nil {
		return ""
	}
	return exe
}
