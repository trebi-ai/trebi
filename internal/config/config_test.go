package config

import (
	"errors"
	"os"
	"path/filepath"
	"reflect"
	"slices"
	"strings"
	"testing"

	"gopkg.in/yaml.v3"

	"github.com/trebi-ai/trebi/internal/home"
)

func TestLoad_ValidConfig(t *testing.T) {
	dir := withTempBase(t)
	yaml := `
defaults:
  command: grok
  session:
    timeout: 30m
    nudge: 5m
    if_running: skip
terminal: Terminal
tools:
  fallback: path
  claude:
    auth: shared
    bridge:
      resources:
        rules: false
        settings_prefs: inherit
`
	if err := os.WriteFile(filepath.Join(dir, "config.yaml"), []byte(yaml), 0644); err != nil {
		t.Fatal(err)
	}
	cfg, err := Load()
	if err != nil {
		t.Fatal(err)
	}
	if cfg.Defaults.Command != "grok" {
		t.Fatalf("command = %q", cfg.Defaults.Command)
	}
	if cfg.Defaults.Session.Timeout != "30m" {
		t.Fatalf("timeout = %q", cfg.Defaults.Session.Timeout)
	}
	if cfg.Tools.Claude == nil || cfg.Tools.Claude.Bridge == nil {
		t.Fatal("expected claude bridge")
	}
	if cfg.Tools.Claude.Bridge.Resources["rules"] != "false" {
		t.Fatalf("rules = %q", cfg.Tools.Claude.Bridge.Resources["rules"])
	}
}

func TestLoad_UnknownKey(t *testing.T) {
	dir := withTempBase(t)
	yaml := `
defauts:
  command: claude
`
	if err := os.WriteFile(filepath.Join(dir, "config.yaml"), []byte(yaml), 0644); err != nil {
		t.Fatal(err)
	}
	_, err := Load()
	if err == nil {
		t.Fatal("expected error")
	}
	msg := err.Error()
	if !strings.Contains(msg, "config.yaml") {
		t.Fatalf("want config.yaml in error, got %v", err)
	}
	if !strings.Contains(strings.ToLower(msg), "defauts") && !strings.Contains(strings.ToLower(msg), "field") {
		t.Fatalf("want unknown field hint, got %v", err)
	}
}

func TestSave_RejectsInvalid(t *testing.T) {
	withTempBase(t)
	cfg := defaultConfig()
	cfg.Defaults.Session.IfRunning = "retry"
	if err := cfg.Save(); err == nil {
		t.Fatal("expected save to reject invalid")
	}
}

func TestAPIConfig_BindGuard(t *testing.T) {
	t.Parallel()
	if err := BindGuard("127.0.0.1:0", APIConfig{}); err != nil {
		t.Fatalf("loopback: %v", err)
	}
	if err := BindGuard("0.0.0.0:7433", APIConfig{}); err == nil {
		t.Fatal("want refuse non-loopback without tls/insecure")
	}
	if err := BindGuard("0.0.0.0:7433", APIConfig{TLS: APITLS{Insecure: true}}); err != nil {
		t.Fatalf("insecure: %v", err)
	}
	if err := BindGuard("0.0.0.0:443", APIConfig{TLS: APITLS{Cert: "/c", Key: "/k"}}); err != nil {
		t.Fatalf("tls: %v", err)
	}
	a := APIConfig{Host: "0.0.0.0", TLS: APITLS{Insecure: true}}
	if !a.PublicBind() {
		t.Fatal("0.0.0.0 should be public")
	}
	if (APIConfig{Host: "192.168.1.9"}).PublicBind() {
		t.Fatal("RFC1918 is not public")
	}
}

func TestLoad_TLSPairRequired(t *testing.T) {
	dir := withTempBase(t)
	yaml := `
api:
  tls:
    cert: /tmp/cert.pem
`
	if err := os.WriteFile(filepath.Join(dir, "config.yaml"), []byte(yaml), 0644); err != nil {
		t.Fatal(err)
	}
	_, err := Load()
	if err == nil {
		t.Fatal("expected error")
	}
	if !strings.Contains(err.Error(), "api.tls") {
		t.Fatalf("want api.tls pair: %v", err)
	}
}

func withTempBase(t *testing.T) string {
	t.Helper()
	dir := t.TempDir()
	home.SetBase(dir)
	t.Cleanup(func() { home.SetBase("") })
	return dir
}

func TestHarnessVariant(t *testing.T) {
	t.Parallel()
	data := []byte(`tools:
  claude:
    enabled: true
  claude-zai:
    base: claude
    label: Claude (Z.ai)
    enabled: true
    effort: high
    env:
      ANTHROPIC_BASE_URL: https://api.z.ai/api/anthropic
      ANTHROPIC_AUTH_TOKEN: secret:harness.claude-zai.ANTHROPIC_AUTH_TOKEN
`)
	cfg := defaultConfig()
	if err := decodeConfig(data, cfg); err != nil {
		t.Fatal(err)
	}
	if err := cfg.Validate(); err != nil {
		t.Fatal(err)
	}
	if cfg.HarnessBase("claude-zai") != "claude" || cfg.HarnessBase("claude") != "claude" || cfg.HarnessLabel("claude-zai") != "Claude (Z.ai)" {
		t.Fatal("base or label")
	}
	if !cfg.HarnessEnabled("claude-zai") {
		t.Fatal("variant should be on")
	}
	cfg.Tools.Claude.Approval = "ask"
	if cfg.HarnessApproval("claude-zai") != "ask" {
		t.Fatal("a variant with no approval takes the approval of its base")
	}
	if cfg.HarnessPauseAt("claude-zai") != DefaultPauseAt {
		t.Fatal("pause_at default")
	}
	cfg.Tools.Claude.PauseAt = "off"
	if cfg.HarnessPauseAt("claude-zai") != 0 {
		t.Fatal("a variant with no pause_at takes the pause_at of its base")
	}
	if err := cfg.SetPath("tools.claude-zai.pause_at", "90"); err != nil || cfg.HarnessPauseAt("claude-zai") != 90 {
		t.Fatalf("variant pause_at: %v", err)
	}
	for _, bad := range []string{"0", "101", "soon"} {
		if err := cfg.SetPath("tools.claude.pause_at", bad); err == nil {
			t.Fatalf("pause_at %q should fail", bad)
		}
	}
	cfg.Tools.Claude.PauseAt = ""
	off := false
	cfg.Tools.Claude.Enabled = &off
	if cfg.HarnessEnabled("claude-zai") {
		t.Fatal("a variant of a base that is off is off")
	}
	if err := cfg.SetPath("tools.claude-zai.model", "GLM-5.3"); err != nil {
		t.Fatal(err)
	}
	if err := cfg.SetPath("tools.claude-zai.updates", "keep"); err == nil {
		t.Fatal("a variant has no updates")
	}
	if err := cfg.SetPath("tools.claude.label", "x"); err == nil {
		t.Fatal("a built-in has no label")
	}
	if err := cfg.SetPath("tools.nope.model", "x"); err == nil {
		t.Fatal("unknown tool")
	}
	out, err := yaml.Marshal(cfg)
	if err != nil {
		t.Fatal(err)
	}
	back := defaultConfig()
	if err := decodeConfig(out, back); err != nil {
		t.Fatal(err)
	}
	if p := back.Tools.Pin("claude-zai"); p == nil || p.Model != "GLM-5.3" || p.Env["ANTHROPIC_BASE_URL"] == "" {
		t.Fatalf("round trip: %+v", p)
	}
	var keys []string
	for _, e := range cfg.PathEntries(nil) {
		if strings.HasPrefix(e.Key, "tools.claude-zai.") {
			keys = append(keys, e.Key)
		}
	}
	if !slices.Contains(keys, "tools.claude-zai.label") || slices.Contains(keys, "tools.claude-zai.updates") {
		t.Fatalf("entries: %v", keys)
	}

	for _, bad := range []string{
		"tools:\n  claude-x:\n    enabled: true\n",
		"tools:\n  claude-x:\n    base: grok\n",
		"tools:\n  gemini:\n    base: claude\n",
		"tools:\n  claude:\n    base: claude\n",
		"tools:\n  claude-x:\n    base: claude\n    updates: keep\n",
	} {
		c := defaultConfig()
		err := decodeConfig([]byte(bad), c)
		if err == nil {
			err = c.Validate()
		}
		if err == nil {
			t.Errorf("want an error for %q", bad)
		}
	}
	if err := decodeConfig([]byte("tools:\n  claude-x:\n    base: claude\n    nope: 1\n"), defaultConfig()); err == nil {
		t.Error("an unknown key of a variant must fail")
	}

	// Each base that takes a service speaks the APIs of its vendor.
	if want := []string{"claude", "codex", "opencode", "pi", "omp"}; !slices.Equal(VariantBaseNames(), want) {
		t.Fatalf("bases: %v, want %v", VariantBaseNames(), want)
	}
	for base, want := range map[string][]string{
		"codex":    {"responses", "chat"},
		"opencode": {"openai-compatible"},
		"pi":       {"openai-completions", "openai-responses", "anthropic-messages"},
		"omp":      {"openai-completions", "openai-responses", "anthropic-messages"},
		"claude":   nil,
		"grok":     nil,
	} {
		if got := ServiceSpeaks(base); !slices.Equal(got, want) {
			t.Errorf("ServiceSpeaks(%s) = %v, want %v", base, got, want)
		}
	}

	// A variant of such a base holds one service. The key of the service is
	// never a field.
	cfg = backupConfig(t, `tools:
  codex:
    enabled: true
  zai:
    base: codex
    label: Z.ai
    enabled: true
    service:
      id: ZAI
      label: ZAI
      address: https://api.z.ai/api/v1
      model: glm-5.4
      speaks: chat
`)
	if err := cfg.Validate(); err != nil {
		t.Fatal(err)
	}
	if !cfg.HarnessEnabled("zai") || cfg.HarnessBase("zai") != "codex" {
		t.Fatal("a variant of codex is on with its base")
	}
	want := &HarnessService{ID: "ZAI", Label: "ZAI", Address: "https://api.z.ai/api/v1", Model: "glm-5.4", Speaks: "chat"}
	if got := cfg.Tools.Pin("zai").Service; !reflect.DeepEqual(got, want) {
		t.Fatalf("service: %+v", got)
	}
	out, err = yaml.Marshal(cfg)
	if err != nil {
		t.Fatal(err)
	}
	back = defaultConfig()
	if err := decodeConfig(out, back); err != nil {
		t.Fatal(err)
	}
	if got := back.Tools.Pin("zai").Service; !reflect.DeepEqual(got, want) {
		t.Fatalf("round trip: %+v", got)
	}

	// A bad service fails at tools.<name>.service, and another base takes none.
	for _, bad := range []string{
		"tools:\n  zai:\n    base: codex\n    service:\n      address: https://api.z.ai/api/v1\n      model: glm-5.4\n",
		"tools:\n  zai:\n    base: codex\n    service:\n      id: ZAI\n      address: api.z.ai/v1\n      model: glm-5.4\n",
		"tools:\n  zai:\n    base: codex\n    service:\n      id: ZAI\n      address: ftp://api.z.ai/v1\n      model: glm-5.4\n",
		"tools:\n  zai:\n    base: codex\n    service:\n      id: ZAI\n      address: https://api.z.ai/v1\n      model: \" \"\n",
		"tools:\n  zai:\n    base: codex\n    service:\n      id: ZAI\n      address: https://api.z.ai/v1\n      model: glm-5.4\n      speaks: responses-xl\n",
		"tools:\n  zai:\n    base: claude\n    service:\n      id: ZAI\n      address: https://api.z.ai/api/anthropic\n      model: glm-5.4\n",
		"tools:\n  codex:\n    service:\n      id: ZAI\n      address: https://api.z.ai/api/v1\n      model: glm-5.4\n",
	} {
		c := defaultConfig()
		err := decodeConfig([]byte(bad), c)
		if err == nil {
			err = c.Validate()
		}
		if err == nil || !strings.Contains(err.Error(), ".service:") {
			t.Errorf("%q: want an error at tools.<name>.service, got %v", bad, err)
		}
	}
	for _, id := range []string{"", "-zai", ".zai", "a b", strings.Repeat("a", 65)} {
		if err := (HarnessService{ID: id, Address: "https://api.z.ai/v1", Model: "m"}).Validate("codex"); err == nil || !strings.Contains(err.Error(), "id ") {
			t.Errorf("id %q: %v", id, err)
		}
	}
}

// TestHarnessPowerModel pins the model of a chat with Power on.
func TestHarnessPowerModel(t *testing.T) {
	t.Parallel()
	url := map[string]string{"ANTHROPIC_BASE_URL": "https://api.z.ai/api/anthropic"}
	secret := map[string]string{"ANTHROPIC_BASE_URL": "secret:harness.claude-zai.ANTHROPIC_BASE_URL"}
	for _, tc := range []struct {
		name, harness string
		base, variant ToolPin
		want          string
	}{
		{"claude", "claude", ToolPin{}, ToolPin{}, "opus"},
		{"variant on the Anthropic API", "claude-zai", ToolPin{}, ToolPin{}, "opus"},
		{"variant with a base URL", "claude-zai", ToolPin{}, ToolPin{Env: url}, ""},
		{"variant with a secret base URL", "claude-zai", ToolPin{}, ToolPin{Env: secret}, ""},
		{"base URL on the base", "claude-zai", ToolPin{Env: url}, ToolPin{}, ""},
		{"another vendor", "codex", ToolPin{}, ToolPin{}, ""},
		{"off", "claude", ToolPin{PowerModel: "off"}, ToolPin{}, ""},
		{"set", "claude", ToolPin{PowerModel: "fable"}, ToolPin{}, "fable"},
		{"variant does not use the value of its base", "claude-zai", ToolPin{PowerModel: "fable"}, ToolPin{}, "opus"},
		{"set on a variant with a base URL", "claude-zai", ToolPin{}, ToolPin{Env: url, PowerModel: "GLM-5.3"}, "GLM-5.3"},
	} {
		tc.variant.Base = "claude"
		cfg := defaultConfig()
		cfg.Tools.SetPin("claude", &tc.base)
		cfg.Tools.SetPin("claude-zai", &tc.variant)
		if got := cfg.HarnessPowerModel(tc.harness); got != tc.want {
			t.Errorf("%s: %q, want %q", tc.name, got, tc.want)
		}
	}
}

const backupYAML = `tools:
  claude:
    enabled: true
    backup: claude-sling
  claude-sling:
    base: claude
    label: Claude (Sling)
    enabled: true
  codex:
    enabled: true
    backup: claude
`

func TestValidateBackupLoop(t *testing.T) {
	t.Parallel()
	cfg := backupConfig(t, backupYAML)
	cfg.Tools.Variants["claude-sling"].Backup = "codex"
	_, err := cfg.BackupChain("codex")
	var loop *BackupLoopError
	if !errors.As(err, &loop) {
		t.Fatalf("want a loop error, got %v", err)
	}
	want := "tools.codex.backup: claude makes a loop: codex → claude → claude-sling → codex"
	if loop.Error() != want {
		t.Fatalf("loop text = %q", loop.Error())
	}
	if err := cfg.Validate(); err == nil || !strings.Contains(err.Error(), "makes a loop: codex → claude → claude-sling → codex") {
		t.Fatalf("Validate = %v", err)
	}
	// A harness that leads into a loop is not in it.
	cfg = backupConfig(t, backupYAML+"  grok:\n    backup: codex\n")
	cfg.Tools.Variants["claude-sling"].Backup = "claude"
	var ce *ConfigError
	if err := cfg.Validate(); !errors.As(err, &ce) {
		t.Fatalf("Validate = %v", err)
	}
	for _, fe := range ce.Errors {
		if fe.Field == "tools.grok.backup" {
			t.Fatalf("grok is outside the loop: %+v", fe)
		}
	}
}

func backupConfig(t *testing.T, y string) *Config {
	t.Helper()
	cfg := defaultConfig()
	if err := decodeConfig([]byte(y), cfg); err != nil {
		t.Fatal(err)
	}
	return cfg
}
