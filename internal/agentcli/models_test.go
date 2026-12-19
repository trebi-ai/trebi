package agentcli

import (
	"context"
	"os"
	"path/filepath"
	"reflect"
	"testing"

	config "github.com/trebi-ai/trebi/internal/config"
	"github.com/trebi-ai/trebi/internal/harness"
	"github.com/trebi-ai/trebi/internal/home"
	"github.com/trebi-ai/trebi/internal/hometest"
)

// Fixtures are verbatim CLI output captured from the installed binaries.

const grokModelsOut = `You are not authenticated.

Default model: grok-4.6

Available models:
  * grok-4.6 (default)
  - grok-4.5
`

const cursorModelsOut = `Available models

auto - Auto (default)
gpt-5.3-codex-low - Codex 5.3 Low
composer-2.5 - Composer 2.5
claude-sonnet-5-thinking-high - Claude Sonnet 5 1M Thinking
`

const opencodeModelsOut = `opencode/big-pickle
opencode/nemotron-3-ultra-free
xai/grok-4.6
zai-coding-plan/glm-5.3
`

const piModelsOut = `provider  model           context  max-out  thinking  images
xai       grok-4.3        1M       30K      yes       yes   
xai       grok-4.5        500K     500K     yes       yes   
`

func TestParseModels(t *testing.T) {
	t.Parallel()
	cases := []struct {
		name string
		out  string
		want []ModelInfo
	}{
		{
			name: Grok,
			out:  grokModelsOut,
			want: []ModelInfo{
				{ID: "grok-4.6", Default: true},
				{ID: "grok-4.5"},
			},
		},
		{
			name: Cursor,
			out:  cursorModelsOut,
			want: []ModelInfo{
				{ID: "auto", Label: "Auto", Default: true},
				{ID: "gpt-5.3-codex-low", Label: "Codex 5.3 Low"},
				{ID: "composer-2.5", Label: "Composer 2.5"},
				{ID: "claude-sonnet-5-thinking-high", Label: "Claude Sonnet 5 1M Thinking"},
			},
		},
		{
			name: OpenCode,
			out:  opencodeModelsOut,
			want: []ModelInfo{
				{ID: "opencode/big-pickle"},
				{ID: "opencode/nemotron-3-ultra-free"},
				{ID: "xai/grok-4.6"},
				{ID: "zai-coding-plan/glm-5.3"},
			},
		},
		{
			name: Pi,
			out:  piModelsOut,
			want: []ModelInfo{
				{ID: "xai/grok-4.3"},
				{ID: "xai/grok-4.5"},
			},
		},
	}
	for _, tc := range cases {
		got := parseModels(tc.name, tc.out)
		if len(got) != len(tc.want) {
			t.Fatalf("%s: got %v want %v", tc.name, got, tc.want)
		}
		for i := range got {
			if !reflect.DeepEqual(got[i], tc.want[i]) {
				t.Errorf("%s[%d]: got %+v want %+v", tc.name, i, got[i], tc.want[i])
			}
		}
	}
}

func TestParseModelsSkipsNoise(t *testing.T) {
	t.Parallel()
	if got := parseModels(OpenCode, "Available providers: none\n\nno models\n"); len(got) != 0 {
		t.Fatalf("opencode noise: %+v", got)
	}
	if got := parseModels(Grok, "You are not authenticated.\n"); len(got) != 0 {
		t.Fatalf("grok noise: %+v", got)
	}
	if got := parseModels(Cursor, "Tip - read the docs\n"); len(got) != 0 {
		t.Fatalf("cursor noise: %+v", got)
	}
}

func TestParseOpencodeConfigModel(t *testing.T) {
	t.Parallel()
	out := `{
  "mcp": { "sling": { "type": "local" } },
  "$schema": "https://opencode.ai/config.json",
  "model": "xai/grok-4.6"
}`
	if got := parseOpencodeConfigModel(out); got != "xai/grok-4.6" {
		t.Fatalf("got %q", got)
	}
	// A warning before the JSON must not defeat the parse.
	if got := parseOpencodeConfigModel("WARN something\n" + out); got != "xai/grok-4.6" {
		t.Fatalf("noise: got %q", got)
	}
	if got := parseOpencodeConfigModel("no config here"); got != "" {
		t.Fatalf("garbage: got %q", got)
	}
	if got := parseOpencodeConfigModel(`{"model": null}`); got != "" {
		t.Fatalf("null model: got %q", got)
	}
	if got := parseOpencodeConfigModel(opencode2DebugConfigOut); got != "opencode-go/deepseek-v4.1-flash" {
		t.Fatalf("2.x documents: got %q", got)
	}
}

// opencode2DebugConfigOut is `opencode debug config` of OpenCode 2.1.4: one
// entry per config document, with the model as {providerID, model}.
const opencode2DebugConfigOut = `[
  {
    "type": "document",
    "path": "/home/u/.config/opencode/opencode.json",
    "info": {
      "$schema": "https://opencode.ai/config.json",
      "model": { "providerID": "xai", "model": "grok-4.7" }
    }
  },
  {
    "type": "document",
    "path": "/home/u/project/opencode.json",
    "info": { "model": { "providerID": "opencode-go", "model": "deepseek-v4.1-flash" } }
  },
  { "type": "document", "path": "/home/u/.trebi/opencode.json", "info": {} }
]`

func TestStderrReason(t *testing.T) {
	t.Parallel()
	cases := map[string]string{
		"\nERROR\n  Unrecognized flag: --verbose in command opencode models\n": "Unrecognized flag: --verbose in command opencode models",
		"error: not logged in\nmore":   "error: not logged in",
		"\x1b[31mERROR\x1b[0m\n\nboom": "boom",
		"ERROR\n":                      "",
		"":                             "",
	}
	for in, want := range cases {
		if got := stderrReason(in); got != want {
			t.Errorf("%q: got %q want %q", in, got, want)
		}
	}
}

// TestListModelsOpencode2 runs a stub of OpenCode 2.x, which rejects
// `models --verbose`.
func TestListModelsOpencode2(t *testing.T) {
	home.SetBase(t.TempDir())
	t.Cleanup(func() { home.SetBase("") })
	bin := t.TempDir()
	stub := `#!/bin/sh
case "$*" in
"models --verbose") printf '\nERROR\n  Unrecognized flag: --verbose in command opencode models\n' >&2; exit 1 ;;
"models") [ -n "$STUB_BROKEN" ] && { printf 'ERROR\n  No provider is logged in\n' >&2; exit 1; }; printf 'xai/grok-4.7\nzai-coding-plan/glm-5.3\n' ;;
"debug config") cat <<'JSON'
` + opencode2DebugConfigOut + `
JSON
;;
*) exit 2 ;;
esac
`
	if err := os.WriteFile(filepath.Join(bin, "opencode"), []byte(stub), 0o755); err != nil {
		t.Fatal(err)
	}
	t.Setenv("PATH", bin+string(os.PathListSeparator)+os.Getenv("PATH"))

	got := ListModels(context.Background(), OpenCode)
	if got.Source != ModelSourceCLI || got.Error != "" {
		t.Fatalf("list: %+v", got)
	}
	ids := []string{}
	for _, m := range got.Models {
		ids = append(ids, m.ID)
	}
	if !reflect.DeepEqual(ids, []string{"xai/grok-4.7", "zai-coding-plan/glm-5.3"}) {
		t.Fatalf("ids: %v", ids)
	}
	if got.Default != "opencode-go/deepseek-v4.1-flash" {
		t.Fatalf("default: %q", got.Default)
	}

	t.Setenv("STUB_BROKEN", "1")
	got = ListModels(context.Background(), OpenCode)
	if got.Error != "exit status 1: No provider is logged in" {
		t.Fatalf("error: %q", got.Error)
	}
}

func TestHarnessConfigDefault(t *testing.T) {
	base := t.TempDir()
	home.SetBase(base)
	t.Cleanup(func() { home.SetBase("") })

	write := func(path, body string) {
		t.Helper()
		if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(path, []byte(body), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	dir := func(name string) string { return filepath.Join(base, "visor", "harness", name) }
	write(filepath.Join(dir("claude"), "settings.json"), `{"model": "opus[1m]"}`)
	write(filepath.Join(dir("claude-alt"), "settings.json"), `{"model": "haiku"}`)
	write(filepath.Join(dir("pi"), "settings.json"), `{"defaultProvider": "xai", "defaultModel": "grok-4.5"}`)
	write(filepath.Join(dir("grok"), "config.toml"), "[models]\ndefault = \"grok-composer-2.5-fast\"\n")
	write(filepath.Join(dir("opencode"), "opencode.json"), `{"model": "xai/grok-4.6"}`)
	write(filepath.Join(dir("cursor"), "cli-config.json"), `{"model": {"modelId": "grok-4.6"}}`)
	write(filepath.Join(dir("codex"), "config.toml"), "model = \"own-model\"\nmodel_reasoning_effort = \"high\"\n")

	codexHome := t.TempDir()
	write(filepath.Join(codexHome, "config.toml"), "model_provider = \"ZAI\"\nmodel = \"glm-5.3-Flash\"\nmodel_reasoning_effort = \"low\"\n")
	t.Setenv("CODEX_HOME", codexHome)

	shared := &config.Config{}
	separate := &config.Config{}
	separate.Tools.SetPin("codex", &config.ToolPin{Auth: harness.AuthModeSeparate})
	for _, cfg := range []*config.Config{shared, separate} {
		cfg.Tools.SetPin("claude-alt", &config.ToolPin{Base: Claude})
	}

	// A shared codex reads CODEX_HOME. A variant reads its own folder.
	for name, want := range map[string]string{
		"claude": "opus[1m]", "claude-alt": "haiku", "codex": "glm-5.3-Flash",
		"grok": "grok-composer-2.5-fast", "opencode": "xai/grok-4.6", "cursor": "grok-4.6",
		"pi": "xai/grok-4.5", "copilot": "", "gemini": "",
	} {
		if got := harnessConfigDefault(shared, name); got != want {
			t.Errorf("%s: got %q want %q", name, got, want)
		}
	}
	// A separate codex reads its harness folder.
	if got := harnessConfigDefault(separate, "codex"); got != "own-model" {
		t.Errorf("separate codex: got %q", got)
	}
	// The effort default comes from the same folder.
	for _, tc := range []struct {
		cfg  *config.Config
		name string
		want string
	}{
		{shared, "codex", "low"},
		{separate, "codex", "high"},
		{shared, "claude-alt", ""},
	} {
		if got := effortDefault(tc.cfg, tc.name); got != tc.want {
			t.Errorf("effort %s: got %q want %q", tc.name, got, tc.want)
		}
	}

	// With no CODEX_HOME, a shared codex reads the user folder.
	t.Setenv("CODEX_HOME", "")
	if hometest.Dir() == "" {
		return // the run is not isolated, and the user folder is the real one
	}
	userCfg := filepath.Join(harness.UserHome(), ".codex", "config.toml")
	write(userCfg, "model = \"user-model\"\n")
	t.Cleanup(func() { _ = os.Remove(userCfg) })
	if got := harnessConfigDefault(shared, "codex"); got != "user-model" {
		t.Errorf("user folder: got %q", got)
	}
	if got := harnessConfigDefault(nil, "codex"); got != "user-model" {
		t.Errorf("no config is shared: got %q", got)
	}
	if got := harnessConfigDefault(separate, "codex"); got != "own-model" {
		t.Errorf("separate codex with no CODEX_HOME: got %q", got)
	}
}

// TestListModelsVariant covers a variant of Claude Code: it has the list and
// the efforts of Claude, and its default model comes from its own folder.
func TestListModelsVariant(t *testing.T) {
	isolateHome(t)
	cfg, err := config.Load()
	if err != nil {
		t.Fatal(err)
	}
	on := true
	cfg.Tools.SetPin("claude-alt", &config.ToolPin{Base: Claude, Enabled: &on})
	if err := cfg.Save(); err != nil {
		t.Fatal(err)
	}
	for name, model := range map[string]string{"claude": "sonnet", "claude-alt": "opus[1m]"} {
		dir := config.HarnessDir(name)
		if err := os.MkdirAll(dir, 0o755); err != nil {
			t.Fatal(err)
		}
		body := `{"model": "` + model + `"}`
		if err := os.WriteFile(filepath.Join(dir, "settings.json"), []byte(body), 0o644); err != nil {
			t.Fatal(err)
		}
	}

	got := ListModels(context.Background(), "claude-alt")
	if got.Source != ModelSourceStatic || len(got.Models) != 4 || got.Error != "" {
		t.Fatalf("list: %+v", got)
	}
	if got.Default != "opus[1m]" || got.Models[0].ID != "opus[1m]" || !got.Models[0].Default {
		t.Errorf("the model of the variant is not the default: %+v", got.Models)
	}
	if !reflect.DeepEqual(got.Efforts, config.HarnessEffortLevels(Claude)) || got.EffortDefault != "" {
		t.Errorf("efforts %v, effort default %q", got.Efforts, got.EffortDefault)
	}
	if got := ListModels(context.Background(), Claude); got.Default != "sonnet" {
		t.Errorf("the base reads its own folder: %q", got.Default)
	}
}

func TestListModelsWithoutListCommand(t *testing.T) {
	t.Parallel()
	for _, name := range []string{Gemini, Fake} {
		got := ListModels(context.Background(), name)
		if got.Source != ModelSourceNone {
			t.Errorf("%s: source=%q, want none", name, got.Source)
		}
		if got.Error != "" {
			t.Errorf("%s: unexpected error %q", name, got.Error)
		}
		if got.Models == nil {
			t.Errorf("%s: models must encode as [], not null", name)
		}
	}
}

func TestListModelsStatic(t *testing.T) {
	base := t.TempDir()
	home.SetBase(base)
	t.Cleanup(func() { home.SetBase("") })
	if err := os.MkdirAll(filepath.Join(base, "visor/harness/claude"), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(base, "visor/harness/claude/settings.json"), []byte(`{"model": "opus"}`), 0o644); err != nil {
		t.Fatal(err)
	}
	codexDir := t.TempDir()
	if err := os.WriteFile(filepath.Join(codexDir, "config.toml"), []byte("model = \"glm-5.3-Flash\"\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	t.Setenv("CODEX_HOME", codexDir)

	cases := []struct{ name, def, first string }{
		{Claude, "opus", "sonnet"},
		{Codex, "glm-5.3-Flash", "glm-5.3-Flash"}, // not in the list: it comes first
		{Copilot, "", "claude-sonnet-4.6"},
	}
	for _, tc := range cases {
		got := ListModels(context.Background(), tc.name)
		if got.Source != ModelSourceStatic || len(got.Models) < 2 || got.Error != "" {
			t.Fatalf("%s: %+v", tc.name, got)
		}
		if got.Default != tc.def || got.Models[0].ID != tc.first {
			t.Errorf("%s: default=%q first=%q", tc.name, got.Default, got.Models[0].ID)
		}
		marked := 0
		for _, m := range got.Models {
			if m.Default {
				marked++
				if m.ID != tc.def {
					t.Errorf("%s: marked %q", tc.name, m.ID)
				}
			}
		}
		if (tc.def != "") != (marked == 1) {
			t.Errorf("%s: %d marked", tc.name, marked)
		}
	}
	list := staticModels(Claude)
	list[0].ID = "changed"
	if staticModels(Claude)[0].ID != "sonnet" {
		t.Fatal("staticModels shares the package list")
	}
}

func TestParseOpencodeVerbose(t *testing.T) {
	t.Parallel()
	raw, err := os.ReadFile(filepath.Join("testdata", "models", "opencode_verbose.txt"))
	if err != nil {
		t.Fatal(err)
	}
	got := parseOpencodeModels(string(raw))
	want := []ModelInfo{
		{ID: "opencode/big-pickle", Label: "Big Pickle", Group: opencodeAccount([]string{"opencode"}), Free: true},
		{ID: "openai/gpt-5.5", Label: "GPT-5.5", Group: opencodeAccount([]string{"openai"}), Variants: []string{"low", "medium", "high"}},
	}
	if !reflect.DeepEqual(got, want) {
		t.Fatalf("got %+v\nwant %+v", got, want)
	}
	if want[1].Group != "OpenAI" {
		t.Fatalf("group label %q", want[1].Group)
	}
}
