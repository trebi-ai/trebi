package agentcli

import (
	"context"
	"maps"
	"os"
	"path/filepath"
	"strings"
	"testing"

	config "github.com/trebi-ai/trebi/internal/config"
	"github.com/trebi-ai/trebi/internal/harness"
)

// probeEnv isolates the trebi home and the user home, sets the auth mode of
// name, and puts a stub vendor CLI on PATH when script is not empty.
func probeEnv(t *testing.T, name, mode, script string) (userHome string) {
	t.Helper()
	isolateHome(t)
	userHome = t.TempDir()
	t.Setenv("HOME", userHome)
	cfg, err := config.Load()
	if err != nil {
		t.Fatal(err)
	}
	cfg.Tools.SetPin(name, &config.ToolPin{Auth: mode})
	if err := cfg.Save(); err != nil {
		t.Fatal(err)
	}
	bin := t.TempDir()
	if script != "" {
		if err := os.WriteFile(filepath.Join(bin, name), []byte("#!/bin/sh\n"+script), 0o755); err != nil {
			t.Fatal(err)
		}
	}
	t.Setenv("PATH", bin+":/usr/bin:/bin")
	return userHome
}

func copyFixture(t *testing.T, fixture, dst string) {
	t.Helper()
	b, err := os.ReadFile(filepath.Join("testdata", "auth", fixture))
	if err != nil {
		t.Fatal(err)
	}
	if err := os.MkdirAll(filepath.Dir(dst), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(dst, b, 0o600); err != nil {
		t.Fatal(err)
	}
}

const grokLoggedIn = `echo "You are logged in with grok.com"; echo "grok-4"`
const grokRejected = `echo "You are not authenticated."; rm -f "$GROK_HOME/auth.json"`

// grokRefreshRace rejects the first call and accepts the next, as grok does
// while it refreshes an expired token.
const grokRefreshRace = `if [ -e "$GROK_HOME/.called" ]; then ` + grokLoggedIn + `; else touch "$GROK_HOME/.called"; echo "You are not authenticated."; fi`

func TestProbeGrok(t *testing.T) {
	cases := []struct {
		name, fixture, script, want, detail string
	}{
		{"ok", "grok/ok.json", grokLoggedIn, harness.AuthOK, ""},
		{"refreshable", "grok/expired_refreshable.json", grokLoggedIn, harness.AuthOK, ""},
		{"refresh rejected", "grok/ok.json", grokRejected, harness.AuthExpired, "The login ended. Log in again."},
		{"refresh race", "grok/ok.json", grokRefreshRace, harness.AuthOK, ""},
		{"no refresh token", "grok/no_refresh.json", grokRefreshRace, harness.AuthExpired, "The login ended. Log in again."},
		{"expired no refresh", "grok/expired_no_refresh.json", grokLoggedIn, harness.AuthExpired, "credentials expired"},
		{"missing", "", grokLoggedIn, harness.AuthMissing, ""},
		{"no live check", "grok/ok.json", "", harness.AuthOK, "login file present; live check unavailable"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			probeEnv(t, Grok, harness.AuthModeSeparate, tc.script)
			if tc.script == "" {
				t.Setenv("PATH", t.TempDir())
			}
			if tc.fixture != "" {
				copyFixture(t, tc.fixture, filepath.Join(config.HarnessDir(Grok), "auth.json"))
			}
			st := grokTool{}.ProbeAuth(context.Background())
			if st.Status != tc.want || st.Detail != tc.detail {
				t.Fatalf("got %s %q, want %s %q", st.Status, st.Detail, tc.want, tc.detail)
			}
			if tc.fixture != "" && st.Account != "dev@example.test" {
				t.Fatalf("account %q", st.Account)
			}
		})
	}
}

func TestProbeCodexAccount(t *testing.T) {
	probeEnv(t, Codex, harness.AuthModeSeparate, `echo "Logged in using ChatGPT"`)
	copyFixture(t, "codex/ok.json", filepath.Join(config.HarnessDir(Codex), "auth.json"))
	st := codexTool{}.ProbeAuth(context.Background())
	if st.Status != harness.AuthOK || st.Account != "dev@example.test (Plus)" {
		t.Fatalf("%+v", st)
	}
}

func TestProbeCodexRejected(t *testing.T) {
	probeEnv(t, Codex, harness.AuthModeSeparate, `echo "Not logged in"; exit 1`)
	copyFixture(t, "codex/ok.json", filepath.Join(config.HarnessDir(Codex), "auth.json"))
	st := codexTool{}.ProbeAuth(context.Background())
	if st.Status != harness.AuthExpired || st.Detail != "The login ended. Log in again." {
		t.Fatalf("%+v", st)
	}
}

// A new Trebi home has no link to the shared login before the first session.
func TestProbeCodexSharedFreshHome(t *testing.T) {
	user := probeEnv(t, Codex, harness.AuthModeShared,
		`if [ -e "$CODEX_HOME/auth.json" ]; then echo "Logged in using ChatGPT"; else echo "Not logged in"; exit 1; fi`)
	copyFixture(t, "codex/ok.json", filepath.Join(user, ".codex", "auth.json"))
	st := codexTool{}.ProbeAuth(context.Background())
	if st.Status != harness.AuthOK {
		t.Fatalf("%+v", st)
	}
}

func TestProbeCodexLastRefreshNotExpiry(t *testing.T) {
	probeEnv(t, Codex, harness.AuthModeSeparate, `echo "Logged in using ChatGPT"`)
	dst := filepath.Join(config.HarnessDir(Codex), "auth.json")
	if err := os.MkdirAll(filepath.Dir(dst), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(dst, []byte(`{"tokens":{"access_token":"a"},"last_refresh":"2020-01-01T00:00:00Z"}`), 0o600); err != nil {
		t.Fatal(err)
	}
	st := codexTool{}.ProbeAuth(context.Background())
	if st.Status != harness.AuthOK || st.ExpiresAt != nil {
		t.Fatalf("%+v", st)
	}
}

// TestLoginAPIKeyCodexVariant proves the codex key login runs in the folder
// of the name: the Trebi folder of the base, and the folder of a variant.
func TestLoginAPIKeyCodexVariant(t *testing.T) {
	user := probeEnv(t, Codex, harness.AuthModeSeparate, `printf '%s' "$CODEX_HOME" > "$HOME/codex-home"`)
	cfg, err := config.Load()
	if err != nil {
		t.Fatal(err)
	}
	cfg.Tools.SetPin("codex-alt", &config.ToolPin{Base: Codex, Auth: harness.AuthModeSeparate})
	if err := cfg.Save(); err != nil {
		t.Fatal(err)
	}
	for name, want := range map[string]string{Codex: config.HarnessDir(Codex), "codex-alt": config.HarnessDir("codex-alt")} {
		if err := (DefaultDriver{}).LoginAPIKey(context.Background(), name, harness.TokenLogin{Token: "k"}); err != nil {
			t.Fatalf("%s: %v", name, err)
		}
		got, err := os.ReadFile(filepath.Join(user, "codex-home"))
		if err != nil || strings.TrimSpace(string(got)) != want {
			t.Errorf("%s: CODEX_HOME=%q %v, want %s", name, got, err, want)
		}
	}
}

// TestOpenCodeKeyOnVariant proves a provider key on a variant gives the
// variant a login of its own: its mode is separate, and its key goes into
// its own auth.json. The base keeps its mode and writes the active file.
func TestOpenCodeKeyOnVariant(t *testing.T) {
	probeEnv(t, OpenCode, harness.AuthModeShared, "")
	cfg, err := config.Load()
	if err != nil {
		t.Fatal(err)
	}
	cfg.Tools.SetPin("oc-alt", &config.ToolPin{Base: OpenCode})
	if err := cfg.Save(); err != nil {
		t.Fatal(err)
	}
	login := harness.TokenLogin{Provider: "opencode-go", Token: "k1"}
	if err := (DefaultDriver{}).LoginAPIKey(context.Background(), "oc-alt", login); err != nil {
		t.Fatal(err)
	}
	if cfg, err = config.Load(); err != nil {
		t.Fatal(err)
	}
	if cfg.Tools.AuthMode("oc-alt") != harness.AuthModeSeparate || cfg.Tools.AuthMode(OpenCode) != harness.AuthModeShared {
		t.Fatalf("auth modes: variant %q, base %q", cfg.Tools.AuthMode("oc-alt"), cfg.Tools.AuthMode(OpenCode))
	}
	if ids := opencodeProviderIDs(opencodeAuthPath("oc-alt")); len(ids) != 1 || ids[0] != "opencode-go" {
		t.Fatalf("the keys of the variant: %v", ids)
	}
	if _, err := os.Stat(opencodeUserAuth()); !os.IsNotExist(err) {
		t.Fatalf("the auth.json of the user must stay untouched: %v", err)
	}
	// The variant reads its own file in a probe.
	if st, _ := ByName("oc-alt"); st.AuthCapabilities().CredFile != opencodeAuthPath("oc-alt") {
		t.Errorf("cred file of the variant: %q", st.AuthCapabilities().CredFile)
	}
	if err := (DefaultDriver{}).LoginAPIKey(context.Background(), OpenCode, login); err != nil {
		t.Fatal(err)
	}
	if ids := opencodeProviderIDs(opencodeUserAuth()); len(ids) != 1 {
		t.Fatalf("the base writes the file of the user: %v", ids)
	}
}

// opencodeJSON is the 2.x `auth list --format json`. It fails on other args,
// so a probe without --standalone fails the test.
const opencodeJSON = `[ "$*" = "auth list --standalone --format json" ] || exit 3
echo '[{"id":"anthropic","name":"Anthropic","connections":[{"id":"a"}]},{"id":"openrouter","name":"OpenRouter","connections":[{"id":"b"}]},{"id":"opencode-go","name":"OpenCode Go","connections":[]}]'`

func TestProbeOpenCode(t *testing.T) {
	cases := []struct {
		name, fixture, script, want string
	}{
		{"ok json", "", opencodeJSON, harness.AuthOK},
		{"empty json", "opencode/two.json", `[ "$*" = "auth list --standalone --format json" ] && echo '[]'`, harness.AuthMissing},
		{"failed json", "opencode/two.json", `echo "Managed service port 49374 is already in use" >&2; exit 1`, harness.AuthUnknown},
		{"ok 1.x", "opencode/two.json", `echo "2 credentials"`, harness.AuthOK},
		{"ok table", "opencode/two.json", `printf 'Anthropic         default      stored\nOpenRouter        OpenRouter   stored\n'`, harness.AuthOK},
		{"old service", "opencode/two.json", `echo "Background service uses an incompatible health protocol."`, harness.AuthUnknown},
		{"empty store", "", `echo "0 credentials"`, harness.AuthMissing},
		{"no live check", "opencode/two.json", "", harness.AuthUnknown},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			probeEnv(t, OpenCode, harness.AuthModeSeparate, tc.script)
			if tc.script == "" {
				t.Setenv("PATH", t.TempDir())
			}
			if tc.fixture != "" {
				copyFixture(t, tc.fixture, opencodeAuthPath(OpenCode))
			}
			st := opencodeTool{name: OpenCode}.ProbeAuth(context.Background())
			if st.Status != tc.want {
				t.Fatalf("got %+v", st)
			}
			if (tc.fixture != "" || tc.name == "ok json") && st.Status != harness.AuthMissing && st.Account != "Anthropic, OpenRouter" {
				t.Fatalf("account %q", st.Account)
			}
		})
	}
}

func TestOpenCodeKeyAndArgs(t *testing.T) {
	probeEnv(t, OpenCode, harness.AuthModeSeparate, "")
	copyFixture(t, "opencode/two.json", opencodeAuthPath(OpenCode))
	if err := writeOpenCodeKey(OpenCode, "opencode-go", "k1"); err != nil {
		t.Fatal(err)
	}
	ids := opencodeProviderIDs(opencodeAuthPath(OpenCode))
	if len(ids) != 3 {
		t.Fatalf("ids %v", ids)
	}
	fi, err := os.Stat(opencodeAuthPath(OpenCode))
	if err != nil || fi.Mode().Perm() != 0o600 {
		t.Fatalf("mode %v %v", fi, err)
	}
	if err := writeOpenCodeKey(OpenCode, "../x", "k"); err == nil {
		t.Fatal("bad provider id must fail")
	}
	if _, err := opencodeLoginArgs(""); err == nil {
		t.Fatal("empty provider must fail")
	}
	if _, err := opencodeLoginArgs("anthropic"); err == nil {
		t.Fatal("anthropic has no browser login in 1.18.29")
	}
	args, err := opencodeLoginArgs("openai")
	if err != nil || len(args) != 4 {
		t.Fatalf("%v %v", args, err)
	}
	if n, ok := opencodeCredentialCount("\x1b[90m┌  Credentials\n└  2 credentials\x1b[0m"); !ok || n != 2 {
		t.Fatalf("count %d %v", n, ok)
	}
	var have []string
	for _, p := range OpenCodeProviders(context.Background(), OpenCode) {
		if p.LoggedIn {
			have = append(have, p.ID)
		}
	}
	if len(have) != 3 {
		t.Fatalf("logged in %v", have)
	}
}

// OpenCode 2.x keeps logins in opencode.db, so the list comes from the vendor,
// not from auth.json.
func TestOpenCodeProvidersFromVendor(t *testing.T) {
	probeEnv(t, OpenCode, harness.AuthModeSeparate, `[ "$*" = "auth list --standalone --format json" ] || exit 3
echo '[{"id":"opencode-go","name":"OpenCode Go","connections":[{"id":"a"}]},{"id":"zai-coding-plan","name":"Z.AI Coding Plan","connections":[{"id":"b"}]}]'`)
	copyFixture(t, "opencode/two.json", opencodeAuthPath(OpenCode))
	got := map[string]string{}
	for _, p := range OpenCodeProviders(context.Background(), OpenCode) {
		if p.LoggedIn {
			got[p.ID] = p.Label
		}
	}
	want := map[string]string{"opencode-go": "OpenCode Go", "zai-coding-plan": "Z.AI Coding Plan"}
	if !maps.Equal(got, want) {
		t.Fatalf("logged in %v", got)
	}
}

// OpenCode 2.x reads its keys from opencode.db, so a shared login runs on the
// user data folder, not on a linked auth.json.
func TestOpenCodeDataHomeByMode(t *testing.T) {
	user := probeEnv(t, OpenCode, harness.AuthModeShared, "")
	if got, want := opencodeDataHome(OpenCode), filepath.Join(user, ".local", "share"); got != want {
		t.Fatalf("shared: %s, want %s", got, want)
	}
	if got := (opencodeTool{name: OpenCode}).launchEnv()["XDG_DATA_HOME"]; got != filepath.Join(user, ".local", "share") {
		t.Fatalf("shared launch env: %s", got)
	}
	probeEnv(t, OpenCode, harness.AuthModeSeparate, "")
	if got := opencodeDataHome(OpenCode); got != opencodeOwnData(OpenCode) {
		t.Fatalf("separate: %s", got)
	}
}
