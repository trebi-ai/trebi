package agentcli

import (
	"context"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"testing"

	config "github.com/trebi-ai/trebi/internal/config"
	"github.com/trebi-ai/trebi/internal/home"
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

// TestListModelsOpencode2 runs a stub of OpenCode 2.x, which rejects
// `models --verbose`.
func TestListModelsOpencode2(t *testing.T) {
	home.SetBase(t.TempDir())
	t.Cleanup(func() { home.SetBase("") })
	bin := t.TempDir()
	stub := `#!/bin/sh
case "$*" in
"models --verbose") printf '\nERROR\n  Unrecognized flag: --verbose in command opencode models\n' >&2; exit 1 ;;
"models") [ -n "$STUB_BROKEN" ] && { printf 'ERROR\n  %s\n' "$STUB_BROKEN" >&2; exit 1; }; printf 'xai/grok-4.7\nzai-coding-plan/glm-5.3\n' ;;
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

	for reason, want := range map[string]string{
		"No provider is logged in": "No provider is logged in",
		strings.Repeat("é", 150):   strings.Repeat("é", 92), // cut at 200 bytes, between characters
	} {
		t.Setenv("STUB_BROKEN", reason)
		if got := ListModels(context.Background(), OpenCode).Error; got != "exit status 1: "+want {
			t.Errorf("error: %q", got)
		}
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
	write(filepath.Join(dir("opencode2"), "opencode.json"), `{"model": "xai/grok-4.7"}`)

	cfg := &config.Config{}
	cfg.Tools.SetPin("claude-alt", &config.ToolPin{Base: Claude})
	t.Setenv("CODEX_HOME", t.TempDir()) // the user folder is not the one of a run
	for name, want := range map[string]string{
		"claude": "opus[1m]", "claude-alt": "haiku", "codex": "own-model", "opencode2": "xai/grok-4.7",
		"grok": "grok-composer-2.5-fast", "opencode": "xai/grok-4.6", "cursor": "grok-4.6",
		"pi": "xai/grok-4.5", "copilot": "", "gemini": "",
	} {
		if got := harnessConfigDefault(cfg, name); got != want {
			t.Errorf("%s: got %q want %q", name, got, want)
		}
	}
	if got := effortDefault(cfg, "codex"); got != "high" {
		t.Errorf("effort of codex: %q", got)
	}
	if got := effortDefault(cfg, "claude-alt"); got != "" {
		t.Errorf("effort of claude-alt: %q", got)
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
	if !reflect.DeepEqual(got.Efforts, []string{"low", "medium", "high", "xhigh", "max"}) || got.EffortDefault != "" {
		t.Errorf("efforts %v, effort default %q", got.Efforts, got.EffortDefault)
	}
	if got := ListModels(context.Background(), Claude); got.Default != "sonnet" {
		t.Errorf("the base reads its own folder: %q", got.Default)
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
