package visor_test

import (
	"bytes"
	"context"
	"encoding/json"
	"maps"
	"os"
	"os/exec"
	"path/filepath"
	"reflect"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/BurntSushi/toml"
	agentvisor "github.com/trebi-ai/agent-visor"
	agentwire "github.com/trebi-ai/agent-wire"

	"github.com/trebi-ai/trebi/internal/config"
	"github.com/trebi-ai/trebi/internal/harness"
	"github.com/trebi-ai/trebi/internal/home"
	"github.com/trebi-ai/trebi/internal/visor"
	"github.com/trebi-ai/trebi/internal/waittest"
)

// The visor lists the fake harness and runs its login and logout with the
// cmd/fake program.
func TestFakeHarnessLogin(t *testing.T) {
	bin := t.TempDir()
	build := exec.Command("go", "build", "-o", filepath.Join(bin, "fake"), "github.com/trebi-ai/trebi/cmd/fake")
	if out, err := build.CombinedOutput(); err != nil {
		t.Fatalf("build fake: %v\n%s", err, out)
	}
	t.Setenv("PATH", bin+string(os.PathListSeparator)+os.Getenv("PATH"))
	prev := home.Base()
	t.Cleanup(func() { home.SetBase(prev) })
	base := t.TempDir()
	o := agentvisor.Options{Home: filepath.Join(base, "visor"), Client: "test"}
	visor.Configure(&o)
	v, err := agentvisor.New(t.Context(), o)
	if err != nil {
		t.Fatal(err)
	}
	defer v.Close(context.Background())
	ctx := t.Context()

	list, err := v.Harnesses(ctx)
	if err != nil {
		t.Fatal(err)
	}
	var fake *agentvisor.Harness
	names := map[string]bool{}
	for i := range list {
		names[list[i].Name] = true
		if list[i].Name == "fake" {
			fake = &list[i]
		}
	}
	if fake == nil || !names["opencode2"] {
		t.Fatalf("list: %v", names)
	}
	if !fake.Installed || fake.Source != agentvisor.SourceSystem || fake.Installable || fake.Auth != agentvisor.AuthMissing {
		t.Fatalf("fake: %+v", *fake)
	}

	l, err := v.LoginHarness(ctx, "fake", agentvisor.LoginSpec{})
	if err != nil {
		t.Fatal(err)
	}
	l = waitLogin(t, v, func(l agentvisor.Login) bool { return l.Phase == agentvisor.LoginCode })
	if l.URL != "https://example.invalid/fake/device" || l.Code != "FAKE-0000" {
		t.Fatalf("login: %+v", l)
	}
	if _, err := v.HarnessLoginCode(ctx, "fake", "1234"); err != nil {
		t.Fatal(err)
	}
	waitLogin(t, v, func(l agentvisor.Login) bool { return l.Phase == agentvisor.LoginDone })
	marker := filepath.Join(home.HarnessDir("fake"), "auth.json")
	if !strings.HasPrefix(marker, base) {
		t.Fatalf("marker %s is not under %s", marker, base)
	}
	if b, err := os.ReadFile(marker); err != nil || !strings.Contains(string(b), "1234") {
		t.Fatalf("marker: %s %v", b, err)
	}
	if h, err := v.Harness(ctx, "fake"); err != nil || h.Auth != agentvisor.AuthOK {
		t.Fatalf("auth after login: %+v %v", h.Auth, err)
	}

	if err := v.LogoutHarness(ctx, "fake"); err != nil {
		t.Fatal(err)
	}
	if _, err := os.Stat(marker); !os.IsNotExist(err) {
		t.Fatalf("marker after logout: %v", err)
	}
}

func waitLogin(t *testing.T, v *agentvisor.Visor, ok func(agentvisor.Login) bool) agentvisor.Login {
	t.Helper()
	deadline := time.Now().Add(waittest.D(20 * time.Second))
	for {
		l, err := v.HarnessLogin(t.Context(), "fake")
		if err == nil && ok(l) {
			return l
		}
		if time.Now().After(deadline) {
			t.Fatalf("login: %+v %v", l, err)
		}
		time.Sleep(50 * time.Millisecond)
	}
}

// The visor looks up harness programs on the user path, not the short
// LaunchAgent path.
func TestConfigureHarnessesPath(t *testing.T) {
	t.Setenv("PATH", "/x/bin")
	prev := home.Base()
	t.Cleanup(func() { home.SetBase(prev) })
	o := agentvisor.Options{Home: filepath.Join(t.TempDir(), "visor"), Client: "test"}
	visor.Configure(&o)
	if !strings.HasPrefix(o.Harness.Path, "/x/bin:") || !strings.Contains(o.Harness.Path, "/opt/homebrew/bin") {
		t.Errorf("Harness.Path = %q", o.Harness.Path)
	}
}

// The skills, servers, and instructions of the user never go into a harness
// home. The other files follow config.yaml, with no restart.
func TestHarnessPolicyShares(t *testing.T) {
	p, _ := servicePolicy(t, map[string]*config.ToolPin{"work": {Base: "claude"}})
	for _, name := range append(harness.Names(), "work") {
		got := p.Name(name)
		for _, key := range []string{"skills", "user_memory", "mcp", "mcp_servers"} {
			if on, ok := got.Share[key]; !ok || on {
				t.Errorf("%s shares %s: %v %v", name, key, on, ok)
			}
		}
		if got.UserHooks {
			t.Errorf("%s has the user hooks", name)
		}
	}
	if got := p.Name("work").Share; !got["settings_prefs"] || got["status_line"] {
		t.Fatalf("defaults of a variant: %v", got)
	}
	cfg, err := config.Load()
	if err != nil {
		t.Fatal(err)
	}
	set := func(name string, res config.ResourceModeMap) {
		t.Helper()
		var pin config.ToolPin
		if old := cfg.Tools.Pin(name); old != nil {
			pin = *old
		}
		pin.Bridge = &config.BridgeConfig{Resources: res}
		cfg.Tools.SetPin(name, &pin)
		if err := cfg.Save(); err != nil {
			t.Fatal(err)
		}
	}
	set("claude", config.ResourceModeMap{"hooks": "inherit", "settings_prefs": "false"})
	set("work", config.ResourceModeMap{"settings_prefs": "inherit"})
	if got := p.Name("claude"); !got.UserHooks || got.Share["settings_prefs"] {
		t.Fatalf("claude after a change: %+v", got)
	}
	if got := p.Name("work"); !got.UserHooks || !got.Share["settings_prefs"] {
		t.Fatalf("work after a change: %+v", got)
	}
	want := map[any]bool{}
	for _, k := range slices.Concat(p.Keys["grok"], p.Name("grok").Keys) {
		want[k] = true
	}
	for key, on := range map[string]bool{"skills": false, "rules": false, "mcps": false, "agents": true, "hooks": false} {
		if !want[agentwire.HomeKey{File: "config.toml", Key: "compat.claude." + key, Value: on}] {
			t.Errorf("grok compat %s is not %v", key, on)
		}
	}
}

// A codex service variant gets the keys of its service in the config.toml
// of its home. A codex variant with no service loses the keys of a service
// that went away. A variant made after the start gets its policy.
func TestServiceHomePolicyCodex(t *testing.T) {
	zai := func(id, speaks string) *config.HarnessService {
		return &config.HarnessService{ID: id, Label: "Z.ai", Address: "https://api.z.ai/api/v1", Model: "glm-5.4", Speaks: speaks}
	}
	p, o := servicePolicy(t, map[string]*config.ToolPin{
		"zai":    {Base: "codex", Auth: "separate", Service: zai("ZAI", "responses")},
		"dotted": {Base: "codex", Auth: "separate", Service: zai("z.ai", "chat")},
		"plain":  {Base: "codex", Auth: "separate"},
	})
	want := []agentwire.HomeKey{
		{File: "config.toml", Key: "model_provider", Value: "ZAI"},
		{File: "config.toml", Key: "model", Value: "glm-5.4"},
		{File: "config.toml", Key: "models.default", Value: "glm-5.4"},
		{File: "config.toml", Key: "model_catalog_json", Value: filepath.Join(home.HarnessDir("zai"), "models.json")},
		{File: "config.toml", Key: "model_providers.ZAI.name", Value: "Z.ai"},
		{File: "config.toml", Key: "model_providers.ZAI.base_url", Value: "https://api.z.ai/api/v1"},
		{File: "config.toml", Key: "model_providers.ZAI.wire_api", Value: "responses"},
		{File: "config.toml", Key: "model_providers.ZAI.env_key", Value: "CODEX_SERVICE_KEY"},
	}
	if got := p.Name("zai"); !slices.Equal(got.Keys, want) || len(got.Drop) > 0 {
		t.Fatalf("policy of zai: %+v", got)
	}
	drop := map[string][]string{"config.toml": {"model_provider", "model_catalog_json"}}
	if got := p.Name("plain"); !reflect.DeepEqual(got.Drop, drop) || len(got.Keys) > 0 {
		t.Fatalf("policy of plain: %+v", got)
	}
	for _, name := range []string{"codex", "claude", "no-such-harness"} {
		if got := p.Name(name); len(got.Drop) > 0 || len(got.Keys) > 0 {
			t.Errorf("policy of %s: %+v", name, got)
		}
	}

	v := serviceVisor(t, o)

	// A variant made after the start gets its policy, with the default API.
	cfg, err := config.Load()
	if err != nil {
		t.Fatal(err)
	}
	cfg.Tools.SetPin("late", &config.ToolPin{Base: "codex", Auth: "separate", Service: zai("LATE", "")})
	if err := cfg.Save(); err != nil {
		t.Fatal(err)
	}
	for name, keys := range map[string][]agentwire.HomeKey{
		"late": {
			{File: "config.toml", Key: "model_provider", Value: "LATE"},
			{File: "config.toml", Key: "model_providers.LATE.wire_api", Value: "responses"},
		},
		// An id with a dot is a quoted segment of the table name.
		"dotted": {
			{File: "config.toml", Key: "model_provider", Value: "z.ai"},
			{File: "config.toml", Key: `model_providers."z.ai".base_url`, Value: "https://api.z.ai/api/v1"},
			{File: "config.toml", Key: `model_providers."z.ai".wire_api`, Value: "chat"},
		},
	} {
		for _, k := range keys {
			if got := p.Name(name); !slices.Contains(got.Keys, k) {
				t.Errorf("policy of %s has no %+v: %+v", name, k, got)
			}
		}
	}

	// The home that the visor builds holds the keys, and loses stale ones.
	plainDir := home.HarnessDir("plain")
	if err := os.MkdirAll(plainDir, 0o700); err != nil {
		t.Fatal(err)
	}
	stale := "model_provider = \"OLD\"\nmodel_catalog_json = \"/old/models.json\"\n"
	if err := os.WriteFile(filepath.Join(plainDir, "config.toml"), []byte(stale), 0o600); err != nil {
		t.Fatal(err)
	}
	build := func(name string) {
		t.Helper()
		if _, err := v.SetHarnessAuth(t.Context(), name, agentvisor.AuthSeparate); err != nil {
			t.Fatal(err)
		}
	}
	content := func(path string) string {
		b, err := os.ReadFile(path)
		if err != nil {
			return err.Error()
		}
		return string(b)
	}
	type provider struct {
		Name    string `toml:"name"`
		BaseURL string `toml:"base_url"`
		WireAPI string `toml:"wire_api"`
		EnvKey  string `toml:"env_key"`
	}
	for name, c := range map[string]struct{ id, speaks string }{"zai": {"ZAI", "responses"}, "dotted": {"z.ai", "chat"}, "late": {"LATE", "responses"}} {
		path := filepath.Join(home.HarnessDir(name), "config.toml")
		build(name)
		var got struct {
			ModelProvider string              `toml:"model_provider"`
			Model         string              `toml:"model"`
			ModelCatalog  string              `toml:"model_catalog_json"`
			Providers     map[string]provider `toml:"model_providers"`
		}
		if _, err := toml.DecodeFile(path, &got); err != nil {
			t.Fatalf("%s: %v\n%s", name, err, content(path))
		}
		// An id with a dot is one key of the provider table, not a nested table.
		want := provider{Name: "Z.ai", BaseURL: "https://api.z.ai/api/v1", WireAPI: c.speaks, EnvKey: "CODEX_SERVICE_KEY"}
		if got.ModelProvider != c.id || got.Model != "glm-5.4" || len(got.Providers) != 1 || got.Providers[c.id] != want {
			t.Errorf("config.toml of %s: %+v\n%s", name, got, content(path))
		}
		if catalog, err := os.ReadFile(got.ModelCatalog); err != nil || !bytes.Contains(catalog, []byte(`"slug":"glm-5.4"`)) {
			t.Errorf("%s: models.json at %s: %s %v", name, got.ModelCatalog, catalog, err)
		}
		// A second build leaves the file as it is.
		before := content(path)
		build(name)
		if after := content(path); after != before {
			t.Errorf("%s: a second build changes config.toml:\n%s", name, after)
		}
	}

	build("plain")
	var plain struct {
		ModelProvider string `toml:"model_provider"`
		ModelCatalog  string `toml:"model_catalog_json"`
	}
	path := filepath.Join(plainDir, "config.toml")
	if _, err := toml.DecodeFile(path, &plain); err != nil {
		t.Fatalf("%v\n%s", err, content(path))
	}
	if plain.ModelProvider != "" || plain.ModelCatalog != "" {
		t.Fatalf("config.toml of plain keeps a service: %+v", plain)
	}
}

// A pi or omp service variant gets a models.json of its own that names its
// provider. The visor builds the file into the home of the variant, and
// the home does not share the models file of the user. A variant with no
// service gets no file.
func TestServiceHomeFilesPi(t *testing.T) {
	zai := func(speaks string) *config.HarnessService {
		return &config.HarnessService{ID: "ZAI", Label: "Z.ai", Address: "https://api.z.ai/api/v1", Model: "glm-5.4", Speaks: speaks}
	}
	p, o := servicePolicy(t, map[string]*config.ToolPin{
		"pi-zai":   {Base: "pi", Service: zai("")},
		"omp-zai":  {Base: "omp", Service: zai("anthropic-messages")},
		"pi-plain": {Base: "pi"},
	})
	type model struct {
		ID   string `json:"id"`
		Name string `json:"name"`
	}
	type provider struct {
		Name    string  `json:"name"`
		BaseURL string  `json:"baseUrl"`
		API     string  `json:"api"`
		APIKey  string  `json:"apiKey"`
		Models  []model `json:"models"`
	}
	// A pi home is built in each mode. An omp home is built in a separate
	// mode only, which a service on omp gives the variant.
	cases := []struct {
		name, api, key string
		mode           agentvisor.AuthMode
	}{
		{"pi-zai", "openai-completions", "${PI_SERVICE_KEY}", agentvisor.AuthShared},
		{"omp-zai", "anthropic-messages", "${OMP_SERVICE_KEY}", agentvisor.AuthSeparate},
	}
	v := serviceVisor(t, o)
	for _, c := range cases {
		dir := home.HarnessDir(c.name)
		files := p.Files(c.name, dir)
		if len(files) != 1 {
			t.Fatalf("%s: files %v", c.name, slices.Sorted(maps.Keys(files)))
		}
		var got struct {
			Providers map[string]provider `json:"providers"`
		}
		if err := json.Unmarshal(files["models.json"], &got); err != nil {
			t.Fatal(err)
		}
		prov, ok := got.Providers["ZAI"]
		if !ok || len(got.Providers) != 1 || prov.Name != "Z.ai" || prov.BaseURL != "https://api.z.ai/api/v1" || prov.API != c.api || prov.APIKey != c.key ||
			len(prov.Models) != 1 || prov.Models[0] != (model{ID: "glm-5.4", Name: "glm-5.4"}) {
			t.Errorf("%s: providers %+v", c.name, got.Providers)
		}
		np := p.Name(c.name)
		if np.Share["models"] || np.Keys != nil || np.Drop != nil {
			t.Errorf("%s: policy %+v", c.name, np)
		}

		if _, err := v.SetHarnessAuth(t.Context(), c.name, c.mode); err != nil {
			t.Fatal(err)
		}
		path := filepath.Join(dir, "models.json")
		b, err := os.ReadFile(path)
		if err != nil || !bytes.Equal(b, files["models.json"]) {
			t.Errorf("%s: the home holds %s, %v", c.name, b, err)
		}
	}

	// The models file of the pi home is its own. A variant with no service
	// shares the file of the user again, and gets no product file.
	if shared, _ := sharedFile(t, v, "pi-zai", "models"); shared {
		t.Error("pi-zai shares the models file of the user")
	}
	if files := p.Files("pi-plain", home.HarnessDir("pi-plain")); files != nil {
		t.Fatalf("pi-plain: files %v", files)
	}
	if got := p.Name("pi-plain"); !got.Share["models"] || got.Keys != nil || got.Drop != nil {
		t.Fatalf("policy of pi-plain: %+v", got)
	}
	if shared, ok := sharedFile(t, v, "pi-plain", "models"); !ok || !shared {
		t.Errorf("pi-plain: the models file is shared %t (known %t)", shared, ok)
	}
}

// sharedFile tells whether the visor shares the home file key of harness
// name with the user. ok is false when the harness has no such file.
func sharedFile(t *testing.T, v *agentvisor.Visor, name, key string) (shared, ok bool) {
	t.Helper()
	rows, err := v.HarnessFiles(t.Context(), name)
	if err != nil {
		t.Fatal(err)
	}
	for _, f := range rows {
		if f.Key == key {
			return f.Shared, true
		}
	}
	return false, false
}

// servicePolicy configures the options of a visor on a temporary home,
// writes pins to its config.yaml, and gives the harness policy of the visor.
func servicePolicy(t *testing.T, pins map[string]*config.ToolPin) (agentvisor.HarnessPolicy, agentvisor.Options) {
	t.Helper()
	base := t.TempDir()
	prev := home.Base()
	t.Cleanup(func() { home.SetBase(prev) })
	o := agentvisor.Options{Home: filepath.Join(base, "visor"), Client: "test"}
	visor.Configure(&o)
	cfg, err := config.Load()
	if err != nil {
		t.Fatal(err)
	}
	for name, pin := range pins {
		cfg.Tools.SetPin(name, pin)
	}
	if err := cfg.Save(); err != nil {
		t.Fatal(err)
	}
	if o.Harness.Policy.Name == nil || o.Harness.Policy.Files == nil {
		t.Fatal("the policy has no name policy or no product files")
	}
	return o.Harness.Policy, o
}

// serviceVisor starts a visor on the options of servicePolicy. It closes at
// the end of the test.
func serviceVisor(t *testing.T, o agentvisor.Options) *agentvisor.Visor {
	t.Helper()
	v, err := agentvisor.New(t.Context(), o)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = v.Close(context.Background()) }) // a failed close has no effect on a temporary home
	return v
}
