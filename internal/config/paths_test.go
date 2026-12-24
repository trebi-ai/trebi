package config

import (
	"reflect"
	"slices"
	"strings"
	"testing"

	"github.com/trebi-ai/trebi/internal/notify"
)

func TestPathKeyDescription_Coverage(t *testing.T) {
	t.Parallel()
	cfg := defaultConfig()
	cfg.applyDefaults()
	for _, e := range cfg.PathEntries(nil) {
		if e.Description == "" {
			t.Errorf("missing description for %s", e.Key)
		}
	}
	if PathKeyDescription("defaults.command") == "" {
		t.Fatal("defaults.command")
	}
	if PathKeyDescription("apps.listen") == "" || PathKeyDescription("apps.network") == "" || PathKeyDescription("apps.check_timeout") == "" {
		t.Fatal("apps.listen, apps.network, and apps.check_timeout need a description")
	}
	if !strings.Contains(PathKeyDescription("tools.claude.auth"), "shared") {
		t.Fatal(PathKeyDescription("tools.claude.auth"))
	}
	// Every bridge resource needs a written description, not the generic
	// "Bridge resource %q" fallback that PathKeyDescription returns for
	// keys missing from bridgeResourceDescriptions.
	for _, e := range cfg.PathEntries(nil) {
		if strings.HasPrefix(e.Description, "Bridge resource ") {
			t.Errorf("%s: undocumented bridge resource", e.Key)
		}
	}
}

// TestSetPath_AllShowKeys ensures every key from config show is settable.
func TestSetPath_AllShowKeys(t *testing.T) {
	cfg := defaultConfig()
	cfg.applyDefaults()
	ents := cfg.PathEntries(nil)
	for _, e := range ents {
		sample := sampleSetValue(e.Key)
		if err := cfg.SetPath(e.Key, sample); err != nil {
			if strings.Contains(err.Error(), "read-only") {
				continue
			}
			t.Errorf("SetPath(%q, %q): %v", e.Key, sample, err)
		}
	}
	if err := cfg.Validate(); err != nil {
		t.Fatalf("after set all: %v", err)
	}
}

func TestSetPath_RoundTrip(t *testing.T) {
	t.Parallel()
	cfg := defaultConfig()
	cfg.applyDefaults()
	if err := cfg.SetPath("defaults.session.timeout", "45m"); err != nil {
		t.Fatal(err)
	}
	if cfg.Defaults.Session.Timeout != "45m" {
		t.Fatal(cfg.Defaults.Session.Timeout)
	}
	if err := cfg.SetPath("tools.claude.bridge.resources.user_memory", "false"); err != nil {
		t.Fatal(err)
	}
	if !IsInherit("false") && cfg.Tools.Claude.Bridge.Resources["user_memory"] != "false" {
		t.Fatalf("%v", cfg.Tools.Claude.Bridge.Resources)
	}
	if err := cfg.SetPath("defaults.session.if_running", "retry"); err == nil {
		t.Fatal("want bad if_running error")
	}
	if err := cfg.SetPath("no.such.path", "x"); err == nil {
		t.Fatal("want unknown key")
	}
	if err := cfg.SetPath("api.host", "0.0.0.0"); err != nil {
		t.Fatal(err)
	}
	if cfg.API.Host != "0.0.0.0" {
		t.Fatal(cfg.API.Host)
	}
	if err := cfg.SetPath("api.port", "7433"); err != nil {
		t.Fatal(err)
	}
	if cfg.API.ListenAddr() != "0.0.0.0:7433" {
		t.Fatal(cfg.API.ListenAddr())
	}
	if err := cfg.SetPath("api.host", "not a host!"); err == nil {
		t.Fatal("want bad api.host error")
	}
	if err := cfg.SetPath("api.tls.insecure", "true"); err != nil {
		t.Fatal(err)
	}
	if !cfg.API.TLS.Insecure {
		t.Fatal("tls.insecure")
	}
	if err := cfg.SetPath("api.tls.cert", "/tmp/cert.pem"); err != nil {
		t.Fatal(err)
	}
	if err := cfg.SetPath("api.tls.key", "/tmp/key.pem"); err != nil {
		t.Fatal(err)
	}
	if !cfg.API.TLSEnabled() {
		t.Fatal("tls")
	}
	if err := cfg.SetPath("notify.route", `[{"via":"whatsapp","to":"+1555"},{"via":"email","to":"ops@acme.com"}]`); err != nil {
		t.Fatal(err)
	}
	if len(cfg.Notify.Route) != 2 || cfg.Notify.Route[1].To != "ops@acme.com" {
		t.Fatalf("%+v", cfg.Notify.Route)
	}
	if err := cfg.SetPath("notify.route", `["email"]`); err == nil {
		t.Fatal("old channel list must fail")
	}
	if err := cfg.SetPath("notify.route", "-"); err != nil || cfg.Notify.Route != nil {
		t.Fatalf("clear %v %+v", err, cfg.Notify.Route)
	}
	if err := cfg.SetPath("notify.alerts", `{"inbox":["Usage"],"off":["pause_ended"]}`); err != nil {
		t.Fatal(err)
	}
	if got := cfg.Notify.Alerts; !reflect.DeepEqual(got, notify.Levels{Inbox: []string{"usage"}, Off: []string{"pause_ended"}}) {
		t.Fatalf("%+v", got)
	}
	if err := cfg.Validate(); err != nil {
		t.Fatal(err)
	}
	for _, bad := range []string{`{"off":["waiting"]}`, `{"to":["a@b.co"]}`, `{"off":["nope"]}`, `[1]`, `{`} {
		if err := cfg.SetPath("notify.alerts", bad); err == nil {
			t.Fatalf("notify.alerts %s must fail", bad)
		}
	}
	if err := cfg.SetPath("notify.alerts", "-"); err != nil || !cfg.Notify.Alerts.Empty() {
		t.Fatalf("clear %v %+v", err, cfg.Notify.Alerts)
	}
	if err := cfg.SetPath("notify.approval_after", "soon"); err == nil {
		t.Fatal("bad approval_after must fail")
	}
	if err := cfg.SetPath("mobile.direct.discover", "false"); err != nil || cfg.Mobile.Direct.DiscoverOn() {
		t.Fatalf("set discover: %v %v", err, cfg.Mobile.Direct.DiscoverOn())
	}
	if err := cfg.UnsetPath("mobile.direct.discover"); err != nil || !cfg.Mobile.Direct.DiscoverOn() {
		t.Fatalf("reset discover: %v %v", err, cfg.Mobile.Direct.DiscoverOn())
	}
	if err := cfg.Validate(); err != nil {
		t.Fatal(err)
	}
}

// sampleSetValue returns a valid value for config set of key (for coverage tests).
func sampleSetValue(key string) string {
	switch {
	case key == "defaults.command":
		return "claude"
	case key == "api.host":
		return "127.0.0.1"
	case key == "api.port":
		return "0"
	case key == "api.tls.cert", key == "api.tls.key":
		return "/tmp/trebi-tls.pem"
	case key == "api.tls.insecure", key == "defaults.memory.require_note":
		return "false"
	case key == "terminal":
		return "Terminal"
	case key == "tools.fallback":
		return "path"
	case strings.HasPrefix(key, "tools.") && (strings.HasSuffix(key, ".enabled") || strings.Contains(key, ".compat.claude.")):
		return "true"
	case strings.HasPrefix(key, "tools.") && strings.HasSuffix(key, ".updates"):
		return "keep"
	case strings.HasPrefix(key, "tools.") && strings.HasSuffix(key, ".pause_at"):
		return "90"
	case strings.HasPrefix(key, "tools.") && strings.HasSuffix(key, ".backup"):
		return ""
	case key == "harness.runtime":
		return "cli"
	case key == "toolbed.strict_path":
		return "true"
	case key == "toolbed.check_interval":
		return "5m"
	case strings.HasPrefix(key, "apps.chat."):
		return "1"
	case key == "apps.listen":
		return DefaultAppsListen
	case key == "apps.network":
		return AppsNetworkTailnet
	case key == "apps.check_timeout":
		return "5m"
	case key == "apps.ui_origins":
		return "http://localhost:5173,https://ui.example.com"
	case key == "notify.route":
		return `[{"via":"email","to":"ops@acme.com"}]`
	case key == "notify.alerts":
		return `{"off":["pause_ended"]}`
	case key == "notify.approval_after":
		return "5m"
	case key == "requests.expire_after", key == "requests.retain", key == "inbox.done_retention", key == "decisions.timeout", key == "artifacts.keep_snapshots":
		return "24h"
	case key == "secrets.actions":
		return `{"set":"ask"}`
	case key == "decisions.decider":
		return "native"
	case key == "decisions.samples", key == "artifacts.keep_versions", key == "artifacts.max_bytes":
		return "3"
	case key == "ui.public_url":
		return "https://trebi.example.com"
	case key == "update.auto":
		return "false"
	case key == "user.timezone":
		return "Europe/Berlin"
	case key == "user.interests":
		return "email,code"
	case key == "defaults.workspace":
		return "ops"
	case key == "email.worker":
		return "https://trebi-mail.example.workers.dev"
	case key == "connectors.registries":
		return "internal=https://mcp.internal.example"
	case key == "cloud.api_url":
		return "https://staging-api.trebi.ai"
	case key == "cloud.fallback_urls":
		return "https://trebi-cloud-api-staging.ocral.workers.dev"
	case key == "apps.security_review":
		return "false"
	case key == "cloud.enabled", key == "cloud.remote_mcp", key == "cloud.mobile", key == "mobile.direct.enabled", key == "mobile.direct.discover":
		return "true"
	case key == "mobile.direct.port":
		return "7435"
	case key == "email.token":
		return "secret:trebi_mail"
	case key == "email.domain":
		return "mail.example.com"
	case key == "email.content_days":
		return "30"
	case key == "email.poll_interval":
		return "30s"
	case key == "email.require_dmarc":
		return "true"
	case key == "email.from_name":
		return "Trebi"
	case key == "notify.waiting_after":
		return "5m"
	case key == "notify.usage_warn_at":
		return "80"
	case key == "files.max_bytes", key == "uploads.max_bytes":
		return "10485760"
	case key == "defaults.memory.max_bytes":
		return "16384"
	case key == "defaults.state.max_rows", key == "defaults.state.max_bytes":
		return "5000"
	case key == "defaults.keep_runs", key == "defaults.keep_skips":
		return "10"
	case key == "defaults.related.enabled":
		return "false"
	case key == "defaults.related.window":
		return "24h"
	case key == "defaults.related.rare_ratio":
		return "0.002"
	case key == "defaults.related.common_ratio":
		return "0.05"
	case key == "defaults.related.note_runes":
		return "200"
	case strings.HasPrefix(key, "defaults.related."):
		return "4"
	case key == "defaults.session.if_running":
		return "skip"
	case key == "defaults.session.nudge":
		return "5m"
	case strings.HasPrefix(key, "defaults.session."):
		return "30m"
	case key == "tools.bridge.inherit":
		return "true"
	case key == "tools.bridge.only", key == "tools.bridge.never":
		return `["skills"]`
	case strings.HasSuffix(key, ".auth"):
		return "shared"
	case strings.HasSuffix(key, ".runtime"):
		return "cli"
	case strings.HasSuffix(key, ".approval"):
		return "auto"
	case strings.HasSuffix(key, ".version"):
		return "1.0.0"
	case strings.HasSuffix(key, ".channel"):
		return "latest"
	case strings.HasSuffix(key, ".model"):
		return "claude-opus-5"
	case strings.HasSuffix(key, ".effort"):
		return "high"
	case strings.Contains(key, ".env."):
		return "1"
	case strings.HasSuffix(key, ".path"):
		return "/tmp/trebi-tool"
	case strings.HasSuffix(key, ".bridge.inherit"):
		return "true"
	case strings.Contains(key, ".bridge.resources."):
		return "inherit"
	case key == "assistant.harness":
		return "native"
	case key == "assistant.native.api_format":
		return "openai"
	case key == "assistant.mode":
		return "auto_edit"
	case key == "assistant.effort":
		return "high"
	case key == "assistant.idle_close":
		return "15m"
	case key == "assistant.permission_timeout":
		return "10m"
	case key == "assistant.start_timeout":
		return "20s"
	case key == "assistant.max_live", key == "assistant.native.max_tokens":
		return "8192"
	case key == "assistant.native.context_tokens", key == "assistant.native.limits.daily_tokens", key == "assistant.native.limits.max_turns":
		return "0"
	case key == "assistant.native.web_search":
		return "true"
	case key == "assistant.api_key":
		return "sk-test"
	default:
		return "x"
	}
}

func TestUpdateAuto(t *testing.T) {
	withTempBase(t)
	set := func(value string) {
		t.Helper()
		cfg, err := Load()
		if err != nil {
			t.Fatal(err)
		}
		if err := cfg.SetPath("update.auto", value); err != nil {
			t.Fatal(err)
		}
		if err := cfg.Save(); err != nil {
			t.Fatal(err)
		}
	}
	for _, c := range []struct {
		value string // "" is an unset
		on    bool
	}{{"true", true}, {"false", false}, {"true", true}, {"off", false}, {"", true}} {
		set(c.value)
		cfg, declared, err := LoadWithDeclared()
		if err != nil {
			t.Fatal(err)
		}
		if cfg.Update.AutoOn() != c.on {
			t.Errorf("set %q: on = %v", c.value, cfg.Update.AutoOn())
		}
		// The file has the key only when it is off.
		if declared["update"] == c.on || declared["update.auto"] == c.on {
			t.Errorf("set %q: declared %v", c.value, declared)
		}
	}
	if err := defaultConfig().SetPath("update.auto", "maybe"); err == nil {
		t.Error("bad value accepted")
	}
}

func TestUserKeysSaveRoundTrip(t *testing.T) {
	withTempBase(t)
	cfg := defaultConfig()
	cfg.applyDefaults()
	for k, v := range map[string]string{"user.name": "Ana", "user.timezone": "Europe/Berlin", "user.interests": "email,reports"} {
		if err := cfg.SetPath(k, v); err != nil {
			t.Fatal(err)
		}
	}
	if err := cfg.Save(); err != nil {
		t.Fatal(err)
	}
	got, err := Load()
	if err != nil {
		t.Fatal(err)
	}
	if got.User.Name != "Ana" || got.User.TimeZone != "Europe/Berlin" || !slices.Equal(got.User.Interests, []string{"email", "reports"}) {
		t.Fatalf("user = %+v", got.User)
	}
}
