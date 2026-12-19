package harness

import (
	"os"
	"path/filepath"
	"reflect"
	"testing"

	"github.com/trebi-ai/trebi/internal/hometest"
)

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
	want := &ModelService{ID: "ZAI", Label: "Z.AI Coding Plan", Address: "https://api.z.ai/codex", Model: "glm-5.4"}
	if got := ReadMachineService("codex"); !reflect.DeepEqual(got, want) {
		t.Fatalf("ZAI: %+v", got)
	}

	// A missing provider table gives the id as the label and no address.
	write(path, "model_provider = \"zai\"\nmodel = \"glm-5.4\"\n")
	want = &ModelService{ID: "zai", Label: "zai", Model: "glm-5.4"}
	if got := ReadMachineService("codex"); !reflect.DeepEqual(got, want) {
		t.Fatalf("no provider table: %+v", got)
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
	want = &ModelService{ID: "ZAI", Label: "ZAI", Model: "glm-5.4"}
	if got := ReadMachineService("codex"); !reflect.DeepEqual(got, want) {
		t.Fatalf("user folder: %+v", got)
	}
}
