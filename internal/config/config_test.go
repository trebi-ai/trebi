package config

import (
	"errors"
	"os"
	"path/filepath"
	"reflect"
	"slices"
	"strings"
	"testing"
	"time"

	"gopkg.in/yaml.v3"

	"github.com/trebi-ai/trebi/internal/home"
)

func TestLoad_MissingFile_Defaults(t *testing.T) {
	withTempBase(t)
	cfg, err := Load()
	if err != nil {
		t.Fatal(err)
	}
	if cfg.Defaults.Command != "claude" {
		t.Fatalf("command = %q", cfg.Defaults.Command)
	}
	if cfg.Tools.Fallback != "path" {
		t.Fatalf("fallback = %q", cfg.Tools.Fallback)
	}
}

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
  bridge:
    inherit: true
    never: [user_memory]
  claude:
    auth: shared
    bridge:
      resources:
        user_memory: false
        skills: inherit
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
	if cfg.Tools.Claude.Bridge.Resources["user_memory"] != "false" {
		t.Fatalf("user_memory = %q", cfg.Tools.Claude.Bridge.Resources["user_memory"])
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

func TestLoad_NotifyAlerts(t *testing.T) {
	for _, tc := range []struct{ name, doc, err string }{
		{"good", "notify:\n  alerts:\n    inbox: [usage]\n    off: [pause_ended]\n", ""},
		{"locked kind off", "notify:\n  alerts:\n    off: [request]\n", "notify.alerts"},
		{"unknown name", "notify:\n  alerts:\n    on: [nope]\n", "unknown name"},
		{"to is refused", "notify:\n  alerts:\n    to: [a@b.co]\n", "field to not found"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			dir := withTempBase(t)
			if err := os.WriteFile(filepath.Join(dir, "config.yaml"), []byte(tc.doc), 0644); err != nil {
				t.Fatal(err)
			}
			cfg, err := Load()
			if tc.err == "" {
				if err != nil || len(cfg.Notify.Alerts.Off) != 1 {
					t.Fatalf("cfg %+v err %v", cfg, err)
				}
				return
			}
			if err == nil || !strings.Contains(err.Error(), tc.err) {
				t.Fatalf("err %v, want %q", err, tc.err)
			}
		})
	}
}

func TestLoad_BadEnum(t *testing.T) {
	dir := withTempBase(t)
	yaml := `
defaults:
  session:
    if_running: retry
tools:
  fallback: maybe
  claude:
    auth: shareed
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
		t.Fatalf("path missing: %v", err)
	}
	if !strings.Contains(msg, "if_running") {
		t.Fatalf("want if_running: %v", err)
	}
	// multi-error: fallback and auth too
	if !strings.Contains(msg, "fallback") {
		t.Fatalf("want fallback: %v", err)
	}
	if !strings.Contains(msg, "auth") {
		t.Fatalf("want auth: %v", err)
	}
}

func TestLoad_BadDuration(t *testing.T) {
	dir := withTempBase(t)
	yaml := `
defaults:
  session:
    timeout: soon
    nudge: 5
`
	if err := os.WriteFile(filepath.Join(dir, "config.yaml"), []byte(yaml), 0644); err != nil {
		t.Fatal(err)
	}
	_, err := Load()
	if err == nil {
		t.Fatal("expected error")
	}
	msg := err.Error()
	if !strings.Contains(msg, "timeout") {
		t.Fatalf("want timeout: %v", err)
	}
	if !strings.Contains(msg, "nudge") {
		t.Fatalf("want nudge: %v", err)
	}
}

func TestLoad_BadBridgeMode(t *testing.T) {
	dir := withTempBase(t)
	yaml := `
tools:
  claude:
    bridge:
      resources:
        skills: maybe
        foo: inherit
`
	if err := os.WriteFile(filepath.Join(dir, "config.yaml"), []byte(yaml), 0644); err != nil {
		t.Fatal(err)
	}
	_, err := Load()
	if err == nil {
		t.Fatal("expected error")
	}
	msg := err.Error()
	if !strings.Contains(msg, "skills") {
		t.Fatalf("want skills mode error: %v", err)
	}
	if !strings.Contains(msg, "foo") {
		t.Fatalf("want unknown resource foo: %v", err)
	}
}

func TestLoad_YAMLSyntax(t *testing.T) {
	dir := withTempBase(t)
	yaml := `
defaults:
  command: "unclosed
`
	if err := os.WriteFile(filepath.Join(dir, "config.yaml"), []byte(yaml), 0644); err != nil {
		t.Fatal(err)
	}
	_, err := Load()
	if err == nil {
		t.Fatal("expected error")
	}
	if !strings.Contains(err.Error(), "config.yaml") {
		t.Fatalf("got %v", err)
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

func TestAPIConfig_ListenAddr(t *testing.T) {
	t.Parallel()
	port := func(n int) *int { return &n }
	if got := (APIConfig{}).ListenAddr(); got != "127.0.0.1:7433" {
		t.Fatalf("default: %q", got)
	}
	if got := (APIConfig{Host: "0.0.0.0"}).ListenAddr(); got != "0.0.0.0:7433" {
		t.Fatalf("host only: %q", got)
	}
	if got := (APIConfig{Host: "0.0.0.0", Port: port(0)}).ListenAddr(); got != "0.0.0.0:0" {
		t.Fatalf("explicit ephemeral: %q", got)
	}
	if got := (APIConfig{Host: "0.0.0.0", Port: port(7433)}).ListenAddr(); got != "0.0.0.0:7433" {
		t.Fatalf("host+port: %q", got)
	}
	if got := (APIConfig{Host: "::1", Port: port(80)}).ListenAddr(); got != "[::1]:80" {
		t.Fatalf("ipv6: %q", got)
	}
}

func TestLoad_APIHostPort(t *testing.T) {
	dir := withTempBase(t)
	yaml := `
api:
  host: 0.0.0.0
  port: 7433
`
	if err := os.WriteFile(filepath.Join(dir, "config.yaml"), []byte(yaml), 0644); err != nil {
		t.Fatal(err)
	}
	cfg, err := Load()
	if err != nil {
		t.Fatal(err)
	}
	if cfg.API.ListenAddr() != "0.0.0.0:7433" {
		t.Fatalf("listen = %q", cfg.API.ListenAddr())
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

func TestLoad_BadAPIHostPort(t *testing.T) {
	dir := withTempBase(t)
	yaml := `
api:
  host: "not a host!"
  port: 70000
`
	if err := os.WriteFile(filepath.Join(dir, "config.yaml"), []byte(yaml), 0644); err != nil {
		t.Fatal(err)
	}
	_, err := Load()
	if err == nil {
		t.Fatal("expected error")
	}
	msg := err.Error()
	if !strings.Contains(msg, "api.host") {
		t.Fatalf("want api.host: %v", err)
	}
	if !strings.Contains(msg, "api.port") {
		t.Fatalf("want api.port: %v", err)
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

func TestLoad_MemoryDefaults(t *testing.T) {
	dir := withTempBase(t)
	yaml := `
defaults:
  memory:
    require_note: false
    max_bytes: 8192
`
	if err := os.WriteFile(filepath.Join(dir, "config.yaml"), []byte(yaml), 0644); err != nil {
		t.Fatal(err)
	}
	cfg, err := Load()
	if err != nil {
		t.Fatal(err)
	}
	m := cfg.Defaults.Memory
	if m.RequireNote || m.MaxBytes != 8192 {
		t.Fatalf("partial override lost defaults: %+v", m)
	}

	if err := cfg.SetPath("defaults.memory.require_note", "true"); err != nil || !cfg.Defaults.Memory.RequireNote {
		t.Fatalf("set require_note: %v %+v", err, cfg.Defaults.Memory)
	}

	// max_bytes 0 turns the cap off; a negative value is invalid.
	if err := cfg.SetPath("defaults.memory.max_bytes", "0"); err != nil || cfg.Defaults.Memory.MaxBytes != 0 {
		t.Fatalf("set 0: %v %+v", err, cfg.Defaults.Memory)
	}
	if err := cfg.SetPath("defaults.memory.max_bytes", "-1"); err == nil {
		t.Fatal("set -1 accepted")
	}
	if err := cfg.UnsetPath("defaults.memory.max_bytes"); err != nil || cfg.Defaults.Memory.MaxBytes != DefaultMemoryMaxBytes {
		t.Fatalf("unset: %v %+v", err, cfg.Defaults.Memory)
	}
	cfg.Defaults.Memory.MaxBytes = -5
	if err := cfg.Validate(); err == nil || !strings.Contains(err.Error(), "defaults.memory.max_bytes") {
		t.Fatalf("validate negative: %v", err)
	}
	cfg.Defaults.Memory.MaxBytes = 0

	// State limits: 0 takes the default; a negative value is invalid.
	if got := (StateDefaults{}).Resolved(); got.MaxRows != DefaultStateMaxRows || got.MaxBytes != DefaultStateMaxBytes {
		t.Fatalf("state defaults: %+v", got)
	}
	if err := cfg.SetPath("defaults.state.max_rows", "-1"); err == nil {
		t.Fatal("state max_rows -1 accepted")
	}
	cfg.Defaults.State.MaxBytes = -1
	if err := cfg.Validate(); err == nil || !strings.Contains(err.Error(), "defaults.state.max_bytes") {
		t.Fatalf("validate negative state: %v", err)
	}
	cfg.Defaults.State.MaxBytes = 0

	// keep_runs: empty resets to the default, 0 keeps all, negative is invalid.
	if err := cfg.SetPath("defaults.keep_runs", "0"); err != nil || cfg.Defaults.KeepRuns != 0 {
		t.Fatalf("keep_runs 0: %v %d", err, cfg.Defaults.KeepRuns)
	}
	if err := cfg.SetPath("defaults.keep_runs", ""); err != nil || cfg.Defaults.KeepRuns != DefaultKeepRuns {
		t.Fatalf("keep_runs clear: %v %d", err, cfg.Defaults.KeepRuns)
	}
	if err := cfg.SetPath("defaults.keep_runs", "-1"); err == nil {
		t.Fatal("keep_runs -1 accepted")
	}
	cfg.Defaults.KeepRuns = -1
	if err := cfg.Validate(); err == nil || !strings.Contains(err.Error(), "defaults.keep_runs") {
		t.Fatalf("validate negative keep_runs: %v", err)
	}

	// Absent block keeps the seeded defaults.
	withTempBase(t)
	cfg, err = Load()
	if err != nil {
		t.Fatal(err)
	}
	if m := cfg.Defaults.Memory; !m.RequireNote || m.MaxBytes != 16384 {
		t.Fatalf("seeded defaults: %+v", m)
	}
	if cfg.Defaults.KeepRuns != DefaultKeepRuns {
		t.Fatalf("seeded keep_runs: %d", cfg.Defaults.KeepRuns)
	}

	// Unknown key under defaults.memory is a decode error.
	dir = withTempBase(t)
	yaml = `
defaults:
  memory:
    cap: 5
`
	if err := os.WriteFile(filepath.Join(dir, "config.yaml"), []byte(yaml), 0644); err != nil {
		t.Fatal(err)
	}
	if _, err := Load(); err == nil || !strings.Contains(err.Error(), "cap") {
		t.Fatalf("expected unknown-key error, got %v", err)
	}
}

// TestKeepSkipsDefault: a file with no keep_skips gives the default, an
// empty value gives it again, and a negative value is a check error.
func TestKeepSkipsDefault(t *testing.T) {
	dir := withTempBase(t)
	if err := os.WriteFile(filepath.Join(dir, "config.yaml"), []byte("defaults:\n  keep_runs: 5\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	cfg, err := Load()
	if err != nil {
		t.Fatal(err)
	}
	if cfg.Defaults.KeepSkips != DefaultKeepSkips {
		t.Fatalf("keep_skips: %d, want %d", cfg.Defaults.KeepSkips, DefaultKeepSkips)
	}
	if err := cfg.SetPath("defaults.keep_skips", "3"); err != nil || cfg.Defaults.KeepSkips != 3 {
		t.Fatalf("keep_skips 3: %v %d", err, cfg.Defaults.KeepSkips)
	}
	if err := cfg.SetPath("defaults.keep_skips", ""); err != nil || cfg.Defaults.KeepSkips != DefaultKeepSkips {
		t.Fatalf("keep_skips clear: %v %d", err, cfg.Defaults.KeepSkips)
	}
	if err := cfg.SetPath("defaults.keep_skips", "-1"); err == nil {
		t.Fatal("keep_skips -1 accepted")
	}
	cfg.Defaults.KeepSkips = -1
	if err := cfg.Validate(); err == nil || !strings.Contains(err.Error(), "defaults.keep_skips") {
		t.Fatalf("validate negative keep_skips: %v", err)
	}
}

func TestRemovedMemoryKeys(t *testing.T) {
	for _, key := range []string{"max_logs", "inject_logs", "require_update"} {
		dir := withTempBase(t)
		yaml := "defaults:\n  memory:\n    " + key + ": 1\n    max_bytes: 8192\n"
		if err := os.WriteFile(filepath.Join(dir, "config.yaml"), []byte(yaml), 0644); err != nil {
			t.Fatal(err)
		}
		_, err := Load()
		want := "defaults.memory." + key + ": removed; notes replace the Log. Delete the key (use require_note)"
		if err == nil || !strings.Contains(err.Error(), want) {
			t.Fatalf("%s: err = %v", key, err)
		}
	}
}

func TestRelatedDefaults(t *testing.T) {
	want := RelatedValues{
		Enabled: true, Window: 48 * time.Hour, MaxLines: 3, NoteRunes: 160, RareRatio: 0.001, RareMinDocs: 3,
		CommonRatio: 0.02, MinNormal: 2, MaxTerms: 24,
	}
	if got := (RelatedDefaults{}).Resolved(); got != want {
		t.Fatalf("defaults %+v", got)
	}
	off := false
	if got := (RelatedDefaults{Enabled: &off, Window: "24h", RareRatio: 0.002}).Resolved(); got.Enabled || got.Window != 24*time.Hour || got.RareRatio != 0.002 {
		t.Fatalf("set values %+v", got)
	}
	for body, field := range map[string]string{
		"window: 10m":          "window",
		"window: 30d":          "window",
		"window: 721h":         "window",
		"rare_ratio: 2":        "rare_ratio",
		"max_lines: 9":         "max_lines",
		"common_ratio: 0.0005": "common_ratio",
	} {
		dir := withTempBase(t)
		if err := os.WriteFile(filepath.Join(dir, "config.yaml"), []byte("defaults:\n  related:\n    "+body+"\n"), 0o644); err != nil {
			t.Fatal(err)
		}
		if _, err := Load(); err == nil || !strings.Contains(err.Error(), "defaults.related."+field) {
			t.Errorf("%s: err = %v", body, err)
		}
	}
	dir := withTempBase(t)
	if err := os.WriteFile(filepath.Join(dir, "config.yaml"), []byte("defaults:\n  related:\n    rare_ratio: 0\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	cfg, err := Load()
	if err != nil || cfg.Defaults.Related.Resolved().RareRatio != 0.001 {
		t.Fatalf("rare_ratio 0: %v", err)
	}
	if err := cfg.SetPath("defaults.related.rare_ratio", "0.002"); err != nil || cfg.Defaults.Related.RareRatio != 0.002 {
		t.Fatalf("set rare_ratio: %v %+v", err, cfg.Defaults.Related)
	}
	if err := cfg.SetPath("defaults.related.max_lines", "9"); err == nil {
		t.Fatal("max_lines 9 accepted")
	}
	if err := cfg.SetPath("defaults.related.enabled", "false"); err != nil || cfg.Defaults.Related.Resolved().Enabled {
		t.Fatalf("set enabled: %v", err)
	}
	keys := map[string]bool{}
	for _, k := range NewSchema().Keys {
		if strings.HasPrefix(k.Key, "defaults.related.") {
			keys[k.Key] = true
		}
	}
	if len(keys) != 9 {
		t.Fatalf("schema keys %v", keys)
	}
}

func TestSessionMaxDurationMS(t *testing.T) {
	for in, want := range map[string]int64{
		"":    (24 * time.Hour).Milliseconds(),
		"2h":  (2 * time.Hour).Milliseconds(),
		"off": 0,
		"OFF": 0,
		"0":   0,
		"bad": (24 * time.Hour).Milliseconds(),
	} {
		if got := (SessionDefaults{MaxDuration: in}).MaxDurationMS(); got != want {
			t.Errorf("%q: got %d want %d", in, got, want)
		}
	}
}

// TestOMPHarnessConfig pins the omp surface in config.yaml: effort levels,
// model support, the first-class filter, and its own tool pin.
func TestOMPHarnessConfig(t *testing.T) {
	if got := strings.Join(HarnessEffortLevels("omp"), ","); got != "off,minimal,low,medium,high,xhigh,max" {
		t.Fatalf("omp effort levels = %q", got)
	}
	if got := strings.Join(HarnessEffortLevels("grok"), ","); got != "low,medium,high,xhigh" {
		t.Fatalf("grok effort levels = %q", got)
	}
	if !HarnessSupportsModel("omp") {
		t.Fatal("omp must take a model")
	}
	found := false
	for _, name := range FirstClassTools() {
		if name == "omp" {
			found = true
		}
	}
	if !found {
		t.Fatalf("FirstClassTools = %v", FirstClassTools())
	}
	cfg := &Config{}
	enabled := true
	cfg.Tools.SetPin("omp", &ToolPin{Enabled: &enabled, Model: "opencode-go/deepseek-v4.1-flash"})
	if pin := cfg.Tools.Pin("omp"); pin == nil || !cfg.HarnessEnabled("omp") || pin.Model != "opencode-go/deepseek-v4.1-flash" {
		t.Fatalf("omp pin = %+v", pin)
	}
}

// TestHarnessEnabledGemini pins gemini as a first-class harness that starts
// off: a nil pin is off, and tools.gemini.enabled turns it on.
func TestHarnessEnabledGemini(t *testing.T) {
	t.Parallel()
	if !IsFirstClass("gemini") || ValidVariantName("gemini") == nil {
		t.Fatal("gemini is a built-in harness, so a variant cannot take its name")
	}
	cfg := &Config{}
	if cfg.HarnessEnabled("gemini") || cfg.Tools.Pin("gemini") != nil {
		t.Fatal("gemini is on with no pin")
	}
	cfg.Tools.SetPin("gemini", &ToolPin{})
	if cfg.HarnessEnabled("gemini") {
		t.Fatal("gemini is on with no enabled")
	}
	cfg = defaultConfig()
	if err := decodeConfig([]byte("tools:\n  gemini:\n    enabled: true\n"), cfg); err != nil {
		t.Fatal(err)
	}
	if err := cfg.Validate(); err != nil {
		t.Fatal(err)
	}
	if !cfg.HarnessEnabled("gemini") {
		t.Fatal("gemini is off with enabled: true")
	}
	out, err := yaml.Marshal(cfg)
	if err != nil {
		t.Fatal(err)
	}
	back := defaultConfig()
	if err := decodeConfig(out, back); err != nil {
		t.Fatal(err)
	}
	if p := back.Tools.Pin("gemini"); p == nil || p.Enabled == nil || !*p.Enabled {
		t.Fatalf("round trip: %+v", p)
	}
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

func TestHarnessBackupNotInherited(t *testing.T) {
	t.Parallel()
	cfg := backupConfig(t, backupYAML)
	if cfg.HarnessBackup("claude") != "claude-sling" {
		t.Fatalf("claude backup = %q", cfg.HarnessBackup("claude"))
	}
	if got := cfg.HarnessBackup("claude-sling"); got != "" {
		t.Fatalf("a variant must not take the backup of its base: %q", got)
	}
	if cfg.HarnessBackup("grok") != "" || (*Config)(nil).HarnessBackup("claude") != "" {
		t.Fatal("no backup is empty")
	}
}

func TestBackupChain(t *testing.T) {
	t.Parallel()
	cfg := backupConfig(t, backupYAML)
	chain, err := cfg.BackupChain("codex")
	if err != nil || !slices.Equal(chain, []string{"claude", "claude-sling"}) {
		t.Fatalf("chain = %v, %v", chain, err)
	}
	chain, err = cfg.BackupChain("claude-sling")
	if err != nil || len(chain) != 0 {
		t.Fatalf("chain = %v, %v", chain, err)
	}
}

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

func TestValidateBackupSelf(t *testing.T) {
	t.Parallel()
	cfg := backupConfig(t, backupYAML)
	cfg.Tools.Codex.Backup = "codex"
	err := cfg.Validate()
	if err == nil || !strings.Contains(err.Error(), "tools.codex.backup: a harness cannot be its own backup") {
		t.Fatalf("Validate = %v", err)
	}
}

func TestValidateBackupUnknown(t *testing.T) {
	t.Parallel()
	cfg := backupConfig(t, backupYAML)
	cfg.Tools.Codex.Backup = "nope"
	err := cfg.Validate()
	if err == nil || !strings.Contains(err.Error(), "tools.codex.backup: no harness named nope") {
		t.Fatalf("Validate = %v", err)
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

func TestToolbedConfigDefaults(t *testing.T) {
	t.Parallel()
	// No key appends the tools after the daemon PATH.
	var c ToolbedConfig
	if c.Strict() || c.CheckIntervalDuration() != DefaultToolsCheckInterval {
		t.Fatalf("defaults: strict %v interval %v", c.Strict(), c.CheckIntervalDuration())
	}
	if cfg := defaultConfig(); cfg.Toolbed.Strict() {
		t.Fatal("the default config is strict")
	}
	off, on := false, true
	if c = (ToolbedConfig{StrictPath: &off}); c.Strict() {
		t.Fatal("strict_path false is strict")
	}
	c = ToolbedConfig{StrictPath: &on, CheckInterval: "1m"}
	if !c.Strict() || c.CheckIntervalDuration().String() != "1m0s" {
		t.Fatalf("set: strict %v interval %v", c.Strict(), c.CheckIntervalDuration())
	}
	cfg := defaultConfig()
	if err := cfg.SetPath("toolbed.strict_path", "true"); err != nil || !cfg.Toolbed.Strict() {
		t.Fatalf("set strict_path: %v %v", err, cfg.Toolbed.Strict())
	}
	if err := cfg.SetPath("toolbed.check_interval", "-1s"); err == nil {
		t.Fatal("a negative interval passes")
	}
}
