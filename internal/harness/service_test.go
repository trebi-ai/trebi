package harness

import (
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"testing"

	config "github.com/trebi-ai/trebi/internal/config"
	"github.com/trebi-ai/trebi/internal/hometest"
	"github.com/trebi-ai/trebi/internal/secrets"
)

// zaiConfigTOML is the machine setup of a Codex that speaks to Z.ai. The
// catalog is models.json in the folder that replaces %s.
const zaiConfigTOML = `model_provider = "ZAI"
model = "glm-5.4"
model_catalog_json = "%s/models.json"

[model_providers.ZAI]
name = "ZAI"
base_url = "https://api.z.ai/api/v1"
wire_api = "responses"
`

const zaiCatalog = `{"models":[{"slug":"glm-5.4","display_name":"GLM-5.4"}]}`

// zaiServiceTOML is zaiConfigTOML with no catalog and no wire_api.
const zaiServiceTOML = "model_provider = \"ZAI\"\nmodel = \"glm-5.4\"\n\n[model_providers.ZAI]\nname = \"ZAI\"\nbase_url = \"https://api.z.ai/api/v1\"\n"

func TestReadMachineService(t *testing.T) {
	dir := t.TempDir()
	t.Setenv("CODEX_HOME", dir)
	path := filepath.Join(dir, "config.toml")
	write := func(path, body string) {
		t.Helper()
		if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(path, []byte(body), 0o644); err != nil {
			t.Fatal(err)
		}
	}

	// A missing file gives no service.
	if got := ReadMachineService("codex"); got != nil {
		t.Fatalf("a missing file: %+v", got)
	}
	if got := ReadMachineService("claude"); got != nil {
		t.Fatalf("another harness: %+v", got)
	}

	write(path, "model_provider = \"ZAI\"\nmodel = \"glm-5.4\"\n\n[model_providers.ZAI]\nname = \"Z.AI Coding Plan\"\nbase_url = \"https://api.z.ai/codex\"\nwire_api = \"responses\"\n")
	want := &ServiceRow{ID: "ZAI", Label: "Z.AI Coding Plan", Address: "https://api.z.ai/codex", Model: "glm-5.4", Speaks: "responses"}
	if got := ReadMachineService("codex"); !reflect.DeepEqual(got, want) {
		t.Fatalf("ZAI: %+v", got)
	}

	// A missing provider table gives the id as the label and no address. A
	// missing wire_api gives responses.
	write(path, "model_provider = \"zai\"\nmodel = \"glm-5.4\"\n")
	want = &ServiceRow{ID: "zai", Label: "zai", Model: "glm-5.4", Speaks: "responses"}
	if got := ReadMachineService("codex"); !reflect.DeepEqual(got, want) {
		t.Fatalf("no provider table: %+v", got)
	}

	write(path, "model_provider = \"ZAI\"\nmodel = \"glm-5.4\"\n\n[model_providers.ZAI]\nname = \"ZAI\"\nbase_url = \"https://api.z.ai/api/v1\"\nwire_api = \"chat\"\n")
	want = &ServiceRow{ID: "ZAI", Label: "ZAI", Address: "https://api.z.ai/api/v1", Model: "glm-5.4", Speaks: "chat"}
	if got := ReadMachineService("codex"); !reflect.DeepEqual(got, want) {
		t.Fatalf("chat: %+v", got)
	}

	for _, body := range []string{
		"model_provider = \"openai\"\nmodel = \"gpt-5.5\"\n",
		"model = \"gpt-5.5\"\n\n[model_providers.ZAI]\nname = \"ZAI\"\nbase_url = \"https://api.z.ai/codex\"\n",
		"model_provider = \"openai\"\nmodel = \"gpt-5.5\"\n\n[model_providers.openai]\nname = \"OpenAI\"\n",
	} {
		write(path, body)
		if got := ReadMachineService("codex"); got != nil {
			t.Fatalf("%q gives a service: %+v", body, got)
		}
	}

	// With no CODEX_HOME, the service comes from the user folder.
	if hometest.Dir() == "" {
		return // the run is not isolated, and the user folder is the real one
	}
	t.Setenv("CODEX_HOME", "")
	userCfg := filepath.Join(UserHome(), ".codex", "config.toml")
	write(userCfg, "model_provider = \"ZAI\"\nmodel = \"glm-5.4\"\n")
	t.Cleanup(func() { _ = os.Remove(userCfg) })
	want = &ServiceRow{ID: "ZAI", Label: "ZAI", Model: "glm-5.4", Speaks: "responses"}
	if got := ReadMachineService("codex"); !reflect.DeepEqual(got, want) {
		t.Fatalf("user folder: %+v", got)
	}
}

func TestMachineService(t *testing.T) {
	dir := t.TempDir()
	t.Setenv("CODEX_HOME", dir)
	t.Setenv("OPENAI_API_KEY", "")
	t.Setenv("ZAI_API_KEY", "")
	if row, err := MachineService("claude"); !errors.Is(err, ErrUnsupported) || row != nil {
		t.Fatalf("another base: %+v %v", row, err)
	}

	// The machine asks OpenAI itself: no service and no error.
	if row, err := MachineService("codex"); err != nil || row != nil {
		t.Fatalf("OpenAI: %+v %v", row, err)
	}

	// The key of the machine is in the env var that env_key names.
	write(t, filepath.Join(dir, "config.toml"), "model_provider = \"ZAI\"\nmodel = \"glm-5.4\"\n\n[model_providers.ZAI]\nname = \"ZAI\"\nbase_url = \"https://api.z.ai/api/v1\"\nenv_key = \"ZAI_API_KEY\"\n")
	row, err := MachineService("codex")
	if err != nil || row == nil || row.Key || row.Speaks != "responses" {
		t.Fatalf("no key: %+v %v", row, err)
	}
	t.Setenv("ZAI_API_KEY", "machine-key")
	if row, _ := MachineService("codex"); !row.Key {
		t.Fatalf("env_key: %+v", row)
	}

	// The key is in OPENAI_API_KEY of the daemon env.
	t.Setenv("ZAI_API_KEY", "")
	t.Setenv("OPENAI_API_KEY", "machine-key")
	if row, _ := MachineService("codex"); !row.Key {
		t.Fatalf("OPENAI_API_KEY: %+v", row)
	}

	// The key is in auth.json of the machine Codex home.
	t.Setenv("OPENAI_API_KEY", "")
	write(t, filepath.Join(dir, "auth.json"), `{"OPENAI_API_KEY":"zai-test-key","tokens":null}`)
	row, _ = MachineService("codex")
	if row == nil || !row.Key {
		t.Fatalf("auth.json: %+v", row)
	}
	// The wire shape tells that the machine holds the key. It never holds the key.
	b, err := json.Marshal(row)
	if want := `{"id":"ZAI","label":"ZAI","address":"https://api.z.ai/api/v1","model":"glm-5.4","speaks":"responses","key":true}`; err != nil || string(b) != want {
		t.Fatalf("row: %s %v", b, err)
	}
	if got := ReadMachineService("codex"); got == nil || got.Key {
		t.Fatalf("ReadMachineService reports the key: %+v", got)
	}
}

func TestServiceOf(t *testing.T) {
	isolated(t)
	on := true
	cfg := &config.Config{Tools: config.ToolsConfig{
		Codex: &config.ToolPin{Enabled: &on},
		Pi:    &config.ToolPin{Enabled: &on},
		Variants: map[string]*config.ToolPin{
			"zai":         {Base: "codex", Enabled: &on, Service: &config.HarnessService{ID: "ZAI", Label: "ZAI", Address: "https://api.z.ai/api/v1", Model: "glm-5.4"}},
			"pi-zai":      {Base: "pi", Enabled: &on, Service: &config.HarnessService{ID: "zai", Address: "https://api.z.ai/api/v1", Model: "glm-5.4", Speaks: "openai-responses"}},
			"codex-plain": {Base: "codex", Enabled: &on},
		},
	}}
	t.Setenv("CODEX_HOME", t.TempDir()) // no machine setup

	want := &ServiceRow{ID: "ZAI", Label: "ZAI", Address: "https://api.z.ai/api/v1", Model: "glm-5.4", Speaks: "responses"}
	if got := ServiceOf(cfg, "zai"); !reflect.DeepEqual(got, want) {
		t.Fatalf("no saved key: %+v", got)
	}
	// The key of a variant is the secret that its service key env names.
	if err := secrets.Set("harness.zai.CODEX_SERVICE_KEY", "k"); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = secrets.Delete("harness.zai.CODEX_SERVICE_KEY") })
	if got := ServiceOf(cfg, "zai"); !got.Key {
		t.Fatalf("saved key: %+v", got)
	}
	if got := ServiceOf(cfg, "pi-zai"); got.Key || got.Speaks != "openai-responses" || got.Label != "zai" {
		t.Fatalf("pi variant: %+v", got)
	}
	if got := ServiceOf(cfg, "codex-plain"); got != nil {
		t.Fatalf("a variant with no service: %+v", got)
	}

	// VariantService gives only the service of a variant: the pin itself.
	if got := VariantService(cfg, "zai"); got != cfg.Tools.Variants["zai"].Service {
		t.Fatalf("VariantService gives a copy or another service: %+v", got)
	}
	for _, name := range []string{"codex-plain", "codex", "claude", "pi", "nope"} {
		if got := VariantService(cfg, name); got != nil {
			t.Errorf("VariantService(%s) = %+v, want nil", name, got)
		}
	}

	// The base codex in shared mode gives the service of the machine setup,
	// and VariantService still gives none.
	home := t.TempDir()
	t.Setenv("CODEX_HOME", home)
	t.Setenv("OPENAI_API_KEY", "") // the machine setup holds no key
	write(t, filepath.Join(home, "config.toml"), zaiServiceTOML)
	if got := ServiceOf(cfg, "codex"); !reflect.DeepEqual(got, want) {
		t.Fatalf("base codex: %+v", got)
	}
	if got := VariantService(cfg, "codex"); got != nil {
		t.Fatalf("VariantService of the base codex on a machine setup: %+v", got)
	}
	cfg.Tools.Codex.Auth = AuthModeSeparate
	if got := ServiceOf(cfg, "codex"); got != nil {
		t.Fatalf("separate codex: %+v", got)
	}
	cfg.Tools.Codex.Auth = ""
	// A codex variant with a shared login and no service of its own speaks
	// to the service of the machine setup.
	if got := ServiceOf(cfg, "codex-plain"); !reflect.DeepEqual(got, want) {
		t.Fatalf("shared codex variant: %+v", got)
	}
	cfg.Tools.Variants["codex-plain"].Auth = AuthModeSeparate
	if got := ServiceOf(cfg, "codex-plain"); got != nil {
		t.Fatalf("separate codex variant: %+v", got)
	}
	cfg.Tools.Variants["codex-plain"].Auth = ""
	for _, name := range []string{"claude", "pi", "nope"} {
		if got := ServiceOf(cfg, name); got != nil {
			t.Fatalf("%s has a service: %+v", name, got)
		}
	}
}

func TestServiceModels(t *testing.T) {
	home := t.TempDir()
	t.Setenv("CODEX_HOME", home)
	write(t, filepath.Join(home, "config.toml"), strings.ReplaceAll(zaiConfigTOML, "%s", home))
	write(t, filepath.Join(home, "models.json"), zaiCatalog)
	on := true
	cfg := &config.Config{Tools: config.ToolsConfig{
		OMP: &config.ToolPin{Enabled: &on},
		Variants: map[string]*config.ToolPin{
			// The machine setup: the same address with another slash.
			"zai":     {Base: "codex", Enabled: &on, Service: &config.HarnessService{ID: "ZAI", Address: "https://api.z.ai/api/v1/", Model: "glm-5.4"}},
			"other":   {Base: "codex", Enabled: &on, Service: &config.HarnessService{ID: "other", Address: "https://other.example/v1", Model: "m-1"}},
			"pi-zai":  {Base: "pi", Enabled: &on, Service: &config.HarnessService{ID: "zai", Label: "Z.ai", Address: "https://api.z.ai/api/v1", Model: "glm-5.4", Speaks: "openai-responses"}},
			"omp-zai": {Base: "omp", Enabled: &on, Service: &config.HarnessService{ID: "zai", Address: "https://api.z.ai/api/v1", Model: "glm-5.4"}},
			"oc-zai":  {Base: "opencode", Enabled: &on, Service: &config.HarnessService{ID: "zai", Address: "https://api.z.ai/api/v1", Model: "glm-5.4"}},
			"plain":   {Base: "codex", Enabled: &on},
		},
	}}

	// A variant that is the machine setup takes the catalog of the machine.
	files := ServiceModels(cfg, "zai")
	if len(files) != 1 || string(files["models.json"]) != zaiCatalog {
		t.Fatalf("machine catalog: %v", fileKeys(files))
	}
	// Each other codex variant has one model.
	var cat struct {
		Models []struct {
			Slug string `json:"slug"`
		} `json:"models"`
	}
	if files = ServiceModels(cfg, "other"); json.Unmarshal(files["models.json"], &cat) != nil || len(cat.Models) != 1 || cat.Models[0].Slug != "m-1" {
		t.Fatalf("one model: %s", files["models.json"])
	}
	if strings.Contains(string(files["models.json"]), "%!") {
		t.Fatalf("the catalog has a bad format call: %s", files["models.json"])
	}

	// Pi and omp name the service key by its env var.
	for _, tc := range []struct{ name, wantName, wantAPI, wantKey string }{
		{"pi-zai", "Z.ai", "openai-responses", "PI_SERVICE_KEY"},
		{"omp-zai", "zai", "openai-completions", "OMP_SERVICE_KEY"},
	} {
		var m struct {
			Providers map[string]struct {
				Name    string `json:"name"`
				BaseURL string `json:"baseUrl"`
				API     string `json:"api"`
				APIKey  string `json:"apiKey"`
				Models  []struct {
					ID   string `json:"id"`
					Name string `json:"name"`
				} `json:"models"`
			} `json:"providers"`
		}
		if files = ServiceModels(cfg, tc.name); json.Unmarshal(files["models.json"], &m) != nil || len(m.Providers) != 1 {
			t.Fatalf("%s: %v", tc.name, fileKeys(files))
		}
		p := m.Providers["zai"]
		if p.Name != tc.wantName || p.API != tc.wantAPI || p.APIKey != "${"+tc.wantKey+"}" || p.BaseURL != "https://api.z.ai/api/v1" ||
			len(p.Models) != 1 || p.Models[0].ID != "glm-5.4" || p.Models[0].Name != "glm-5.4" {
			t.Fatalf("%s provider: %+v", tc.name, p)
		}
	}

	// OpenCode, a variant with no service, and a base harness give no file.
	for _, name := range []string{"oc-zai", "plain", "omp", "codex", "nope"} {
		if files := ServiceModels(cfg, name); files != nil {
			t.Errorf("%s has product files: %v", name, fileKeys(files))
		}
	}

	// A catalog path of the machine that is relative sits in the Codex home.
	write(t, filepath.Join(home, "config.toml"), "model_provider = \"ZAI\"\nmodel = \"glm-5.4\"\nmodel_catalog_json = \"cat/models.json\"\n\n[model_providers.ZAI]\nname = \"ZAI\"\nbase_url = \"https://api.z.ai/api/v1\"\n")
	write(t, filepath.Join(home, "cat", "models.json"), `{"models":[{"slug":"x"}]}`)
	if files = ServiceModels(cfg, "zai"); string(files["models.json"]) != `{"models":[{"slug":"x"}]}` {
		t.Fatalf("relative catalog: %v", fileKeys(files))
	}
}

func fileKeys(files map[string][]byte) []string {
	out := make([]string, 0, len(files))
	for k, b := range files {
		out = append(out, k+": "+string(b))
	}
	return out
}
