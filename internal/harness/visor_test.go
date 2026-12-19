package harness

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"slices"
	"sync"
	"testing"
	"time"

	agentvisor "github.com/trebi-ai/agent-visor"
	agentwire "github.com/trebi-ai/agent-wire"

	config "github.com/trebi-ai/trebi/internal/config"
	"github.com/trebi-ai/trebi/internal/home"
	"github.com/trebi-ai/trebi/internal/store"
	"github.com/trebi-ai/trebi/internal/waittest"
)

// fakeNPM installs a fake claude into $NPM_CONFIG_PREFIX. The version 9.9.9
// fails.
const fakeNPM = `#!/bin/sh
spec="$3"; ver="${spec##*@}"
[ "$ver" = 9.9.9 ] && { echo "npm ERR! no such version" >&2; exit 1; }
/bin/mkdir -p "$NPM_CONFIG_PREFIX/bin"
/bin/cat > "$NPM_CONFIG_PREFIX/bin/claude" <<EOF
#!/bin/sh
case "\$1" in
--version) echo "$ver (Claude Code)";;
logout) /bin/rm -f "\$FAKE_HOME/cred";;
esac
EOF
/bin/chmod +x "$NPM_CONFIG_PREFIX/bin/claude"
`

type visorRig struct {
	svc  *Service
	st   *store.Store
	v    *agentvisor.Visor
	user string
}

func TestVisorInstallAndKeep(t *testing.T) {
	r := newVisorRig(t)
	ctx := t.Context()
	h, err := r.svc.Install(ctx, "claude", "2.0.0")
	if err != nil {
		t.Fatal(err)
	}
	if h.Source != agentvisor.SourceVisor || h.Version != "2.0.0" {
		t.Fatalf("install: source %q version %q", h.Source, h.Version)
	}
	if countTopic(t, r.st, "harness.updated") != 1 {
		t.Fatal("install must publish harness.updated")
	}
	if got := filepath.Join(config.ToolCurrentLink("claude"), "bin", "claude"); !fileExists(got) {
		t.Fatalf("visor copy not at %s", got)
	}
	if err := r.svc.SetUpdates(ctx, "claude", UpdatesKeep, "2.1.0"); err != nil {
		t.Fatal(err)
	}
	if h, _ = r.svc.Version(ctx, "claude"); h.Version != "2.1.0" || h.Updates != agentvisor.UpdatesKeep {
		t.Fatalf("keep: version %q updates %q", h.Version, h.Updates)
	}
	if _, err := r.svc.Install(ctx, "claude", "9.9.9"); err == nil {
		t.Fatal("a failed install must give an error")
	}
	if r.svc.Updating(ctx, "claude") {
		t.Fatal("no update runs")
	}
}

func TestVisorLogoutSeparate(t *testing.T) {
	r := newVisorRig(t)
	ctx := t.Context()
	if _, err := r.svc.Install(ctx, "claude", "2.0.0"); err != nil {
		t.Fatal(err)
	}
	if err := r.svc.persistMode(ctx, "claude", AuthModeSeparate); err != nil {
		t.Fatal(err)
	}
	if h, _ := r.svc.Version(ctx, "claude"); h.AuthMode != agentvisor.AuthSeparate {
		t.Fatalf("visor auth mode %q", h.AuthMode)
	}
	cred := filepath.Join(home.HarnessDir("claude"), "cred")
	if err := os.WriteFile(cred, []byte("x"), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := WriteSecretEnv("claude", map[string]string{"ANTHROPIC_API_KEY": "sk"}); err != nil {
		t.Fatal(err)
	}
	if _, err := r.svc.Stamp(ctx, AuthStatus{Tool: "claude", Status: AuthOK}, SourceLaunch); err != nil {
		t.Fatal(err)
	}
	out, err := r.svc.Logout(ctx, "claude", AuthModeSeparate, false)
	if err != nil {
		t.Fatal(err)
	}
	if out.Status != AuthMissing || fileExists(cred) {
		t.Fatalf("logout: status %s, cred left %v", out.Status, fileExists(cred))
	}
	if env, _ := LoadSecretEnv("claude"); env["ANTHROPIC_API_KEY"] != "" {
		t.Fatal("secret env left")
	}
	if countTopic(t, r.st, "auth.probe.failed") != 0 {
		t.Fatal("logout must not emit auth.probe.failed")
	}
	if _, err := r.svc.Logout(ctx, "claude", AuthModeShared, false); err == nil {
		t.Fatal("a shared logout needs confirm")
	}
}

// tokenDriver finds no login of its own and takes a Claude token key.
type tokenDriver struct{}

func (tokenDriver) ProbeAuth(_ context.Context, name string) AuthStatus {
	return AuthStatus{Tool: name, Status: AuthMissing, Hint: "log in"}
}

func (tokenDriver) AuthCaps(string) AuthCaps {
	return AuthCaps{TokenEnvKeys: []string{"ANTHROPIC_API_KEY", "CLAUDE_CODE_OAUTH_TOKEN"}}
}

func (tokenDriver) LoginAPIKey(context.Context, string, TokenLogin) error { return nil }

// TestProbeFindsVisorToken checks that a token of a terminal login, which
// the visor keeps in the harness env, counts as a login.
func TestProbeFindsVisorToken(t *testing.T) {
	r := newVisorRig(t)
	r.svc.driver = tokenDriver{}
	ctx := t.Context()
	if st, err := r.svc.Probe(ctx, "claude", SourceProbe); err != nil || st.Status != AuthMissing {
		t.Fatalf("no token: %+v %v", st, err)
	}
	if err := r.v.SetHarnessEnv(ctx, "claude", map[string]string{"CLAUDE_CODE_OAUTH_TOKEN": "sk-ant-oat01-x"}); err != nil {
		t.Fatal(err)
	}
	st, err := r.svc.Probe(ctx, "claude", SourceLogin)
	if err != nil || st.Status != AuthOK || st.Detail != "key (CLAUDE_CODE_OAUTH_TOKEN)" || st.Hint != "" {
		t.Fatalf("visor token: %+v %v", st, err)
	}
	if got, _ := r.svc.GetState(ctx, "claude"); !got.AuthOK.Valid || got.AuthOK.Int64 != 1 {
		t.Fatalf("stamp: %+v", got)
	}
	if err := r.v.SetHarnessEnv(ctx, "claude", map[string]string{"CLAUDE_CODE_OAUTH_TOKEN": "sk-ant-oat01-bad"}); err != nil {
		t.Fatal(err)
	}
	if st, _ := r.svc.Probe(ctx, "claude", SourceProbe); st.Status != AuthExpired {
		t.Fatalf("rejected token: %+v", st)
	}
	if err := r.v.SetHarnessEnv(ctx, "claude", nil); err != nil {
		t.Fatal(err)
	}
	if st, _ := r.svc.Probe(ctx, "claude", SourceProbe); st.Status != AuthMissing {
		t.Fatalf("token removed: %+v", st)
	}
}

// TestProbeServiceVariantIgnoresVisorKey checks that the login of a service
// variant is its service key. A vendor key in the env of the visor does not
// open the service.
func TestProbeServiceVariantIgnoresVisorKey(t *testing.T) {
	r := newVisorRigWith(t, agentwire.FakeDriver{}, func(h *agentvisor.HarnessOptions) {
		h.Names = []string{"claude", "codex"}
		h.Variants = func() map[string]string {
			cfg, err := config.Load() // the visor reads the variants at each call
			if err != nil {
				return nil
			}
			return cfg.VariantBases()
		}
	})
	r.svc.driver = tokenDriver{}
	ctx := t.Context()
	cfg := loadConfig(t)
	on := true
	cfg.Tools.SetPin("zai-c", &config.ToolPin{Base: "codex", Label: "Z.ai", Enabled: &on, Auth: AuthModeSeparate, Service: &config.HarnessService{
		ID: "zai-c", Label: "Z.ai", Address: "https://api.z.ai/api/v1", Model: "glm-5.4",
	}})
	if err := cfg.Save(); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		cfg.Tools.SetPin("zai-c", nil)
		_ = cfg.Save() // the config of the test home
	})
	if err := r.v.SetHarnessEnv(ctx, "zai-c", map[string]string{"OPENAI_API_KEY": "sk-openai"}); err != nil {
		t.Fatal(err)
	}
	if st, err := r.svc.Probe(ctx, "zai-c", SourceProbe); err != nil || st.Status != AuthMissing || st.Hint != "log in" {
		t.Fatalf("service variant: %+v %v", st, err)
	}
}

func TestVisorSyncGivesConfigModes(t *testing.T) {
	r := newVisorRig(t)
	ctx := t.Context()
	if _, err := r.svc.Install(ctx, "claude", "2.0.0"); err != nil {
		t.Fatal(err)
	}
	cfg := &config.Config{}
	cfg.Tools.SetPin("claude", &config.ToolPin{Auth: AuthModeSeparate, Updates: UpdatesKeep, Version: "2.0.0"})
	if err := cfg.Save(); err != nil {
		t.Fatal(err)
	}
	if err := r.svc.Sync(ctx); err != nil {
		t.Fatal(err)
	}
	h, _ := r.svc.Version(ctx, "claude")
	if h.AuthMode != agentvisor.AuthSeparate || h.Updates != agentvisor.UpdatesKeep {
		t.Fatalf("sync: auth %q updates %q", h.AuthMode, h.Updates)
	}
	if _, err := os.Stat(home.HarnessDir("claude")); err != nil {
		t.Fatalf("sync must build the harness home: %v", err)
	}
}

// The fake harness has no tools.<name> field, so a mode change keeps config.yaml valid.
func TestPersistModeHiddenHarness(t *testing.T) {
	r := newVisorRig(t)
	ctx := t.Context()
	if err := os.WriteFile(home.ConfigPath(), []byte("tools:\n  claude:\n    enabled: true\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	// The rig visor knows only claude.
	if err := New(r.st, nil, Options{}).persistMode(ctx, "fake", AuthModeSeparate); err != nil {
		t.Fatal(err)
	}
	cfg, err := config.Load()
	if err != nil {
		t.Fatal(err)
	}
	if cfg.Tools.Pin("fake") != nil || slices.Contains(cfg.Tools.Names(), "fake") {
		t.Fatal("config.yaml must not get tools.fake")
	}
	if err := r.svc.persistMode(ctx, "claude", AuthModeSeparate); err != nil {
		t.Fatal(err)
	}
	if cfg, _ = config.Load(); cfg.Tools.AuthMode("claude") != AuthModeSeparate {
		t.Fatal("a built-in harness keeps its mode in config.yaml")
	}
}

func TestVisorFiles(t *testing.T) {
	r := newVisorRig(t)
	ctx := t.Context()
	if err := os.MkdirAll(filepath.Join(r.user, ".claude"), 0o755); err != nil {
		t.Fatal(err)
	}
	userFile := filepath.Join(r.user, ".claude", "CLAUDE.md")
	if err := os.WriteFile(userFile, []byte("user rules\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := r.svc.persistMode(ctx, "claude", AuthModeSeparate); err != nil {
		t.Fatal(err)
	}
	rows, err := r.svc.Files(ctx, "claude")
	if err != nil {
		t.Fatal(err)
	}
	if len(rows) == 0 || r.svc.OwnCount(ctx, "claude") != 0 {
		t.Fatalf("files: %d rows, own %d", len(rows), r.svc.OwnCount(ctx, "claude"))
	}
	if _, err := r.svc.ReadFile(ctx, "claude", "nope", ""); !errors.Is(err, ErrUnknownFile) {
		t.Fatalf("unknown key: %v", err)
	}
	if err := r.svc.OwnFile(ctx, "claude", "user_memory", ""); err != nil {
		t.Fatal(err)
	}
	if r.svc.OwnCount(ctx, "claude") != 1 {
		t.Fatal("own count after own")
	}
	fc, err := r.svc.ReadFile(ctx, "claude", "user_memory", "")
	if err != nil || fc.Content != "user rules\n" {
		t.Fatalf("read own copy: %q %v", fc.Content, err)
	}
	if _, err := r.svc.WriteFile(ctx, "claude", "user_memory", "trebi rules\n", "stale"); !errors.Is(err, agentvisor.ErrStale) {
		t.Fatalf("stale write: %v", err)
	}
	if _, err := r.svc.WriteFile(ctx, "claude", "user_memory", "trebi rules\n", fc.ETag); err != nil {
		t.Fatal(err)
	}
	if b, _ := os.ReadFile(userFile); string(b) != "user rules\n" {
		t.Fatal("a write must not change the user file")
	}
	if err := r.svc.ResetFile(ctx, "claude", "user_memory"); err != nil {
		t.Fatal(err)
	}
	if r.svc.OwnCount(ctx, "claude") != 0 {
		t.Fatal("own count after reset")
	}
}

func TestNoVisor(t *testing.T) {
	t.Parallel()
	svc := New(openStore(t), nil, Options{})
	if _, err := svc.Install(t.Context(), "claude", ""); !errors.Is(err, ErrNoVisor) {
		t.Fatalf("install: %v", err)
	}
	if svc.Updating(t.Context(), "claude") {
		t.Fatal("updating with no visor")
	}
}

// loginVisor plays a login: starting, then the browser step, then done
// after a code.
type loginVisor struct {
	Visor
	mu   sync.Mutex
	code bool
	// hold keeps HarnessLoginCode open after the login is done, until a
	// read of the login state or the end of hold. A watch that reads in
	// this window sees "done" before the code call returns "verifying".
	hold   time.Duration
	polled chan struct{}
}

func (v *loginVisor) LoginHarness(context.Context, string, agentvisor.LoginSpec) (agentvisor.Login, error) {
	return agentvisor.Login{Harness: "claude", Phase: agentvisor.LoginStarting, Session: "s1", StartedAt: time.Unix(1, 0)}, nil
}

func (v *loginVisor) HarnessLogin(context.Context, string) (agentvisor.Login, error) {
	v.mu.Lock()
	defer v.mu.Unlock()
	if v.code && v.polled != nil {
		select {
		case v.polled <- struct{}{}:
		default:
		}
	}
	return v.state(), nil
}

func (v *loginVisor) HarnessLoginCode(context.Context, string, string) (agentvisor.Login, error) {
	l := agentvisor.Login{Harness: "claude", Phase: agentvisor.LoginVerifying, Session: "s1", StartedAt: time.Unix(1, 0)}
	v.mu.Lock()
	v.code = true
	v.mu.Unlock()
	if v.hold > 0 {
		select {
		case <-v.polled:
		case <-time.After(v.hold):
		}
	}
	return l, nil
}

func (v *loginVisor) state() agentvisor.Login {
	l := agentvisor.Login{Harness: "claude", Phase: agentvisor.LoginBrowser, URL: "https://example.invalid/device", Session: "s1", StartedAt: time.Unix(1, 0)}
	if v.code {
		l.Phase, l.Done = agentvisor.LoginDone, true
	}
	return l
}

// Each login phase goes on the bus once, from the calls and from the watch
// of the visor state.
func TestLoginEventsOnBus(t *testing.T) {
	t.Parallel()
	st := openStore(t)
	v := &loginVisor{hold: 200 * time.Millisecond, polled: make(chan struct{}, 1)}
	svc := New(st, nil, Options{Visor: func(context.Context) (Visor, error) { return v, nil }, LoginPoll: 10 * time.Millisecond})
	ctx := t.Context()
	if _, err := svc.StartLogin(ctx, "claude", "", ""); err != nil {
		t.Fatal(err)
	}
	waitTopic(t, st, "harness.login.updated", 2)
	if _, err := svc.SubmitCode(ctx, "claude", "1234"); err != nil {
		t.Fatal(err)
	}
	waitTopic(t, st, "harness.login.updated", 4)
	for deadline := time.Now().Add(waittest.D(5 * time.Second)); ; time.Sleep(10 * time.Millisecond) {
		svc.mu.Lock()
		done := !svc.watching["claude"]
		svc.mu.Unlock()
		if done {
			break
		}
		if time.Now().After(deadline) {
			t.Fatal("the watch did not stop")
		}
	}
	_ = svc.GetLogin(ctx, "claude")
	rows, err := st.DB().QueryContext(ctx, `SELECT json_extract(attrs_json, '$.phase'), json_extract(attrs_json, '$.session'), json_extract(attrs_json, '$.url') FROM event_log WHERE topic = 'harness.login.updated' ORDER BY seq`)
	if err != nil {
		t.Fatal(err)
	}
	defer rows.Close()
	var phases []string
	for rows.Next() {
		var phase, session, url string
		if err := rows.Scan(&phase, &session, &url); err != nil {
			t.Fatal(err)
		}
		if session != "s1" || (phase == "awaiting_browser" && url == "") {
			t.Fatalf("attrs of %s: session %q url %q", phase, session, url)
		}
		phases = append(phases, phase)
	}
	if err := rows.Err(); err != nil {
		t.Fatal(err)
	}
	if want := []string{"starting", "awaiting_browser", "verifying", "done"}; !slices.Equal(phases, want) {
		t.Fatalf("phases %v, want %v", phases, want)
	}
}

func waitTopic(t *testing.T, st *store.Store, topic string, n int) {
	t.Helper()
	for deadline := time.Now().Add(waittest.D(5 * time.Second)); countTopic(t, st, topic) < n; time.Sleep(10 * time.Millisecond) {
		if time.Now().After(deadline) {
			t.Fatalf("%s: %d events, want %d", topic, countTopic(t, st, topic), n)
		}
	}
}

// newVisorRig gives a harness service on an embedded visor that knows only
// claude, with fake vendor facts and a fake npm.
func newVisorRig(t *testing.T) *visorRig {
	t.Helper()
	return newVisorRigWith(t, agentwire.FakeDriver{})
}

func TestReadLimitsThroughVisor(t *testing.T) {
	want := agentwire.Limits{Plan: "max", Windows: []agentwire.LimitWindow{
		{Key: agentwire.WindowFiveHour, Minutes: 300, Below: 90, ResetsAt: time.Unix(1791471600, 0).UTC()},
		{Key: agentwire.WindowWeekly, Minutes: 10080, UsedPercent: 42},
	}}
	r := newVisorRigWith(t, agentwire.FakeDriver{Limits: &want})
	ctx := t.Context()
	if _, err := r.svc.Install(ctx, "claude", ""); err != nil {
		t.Fatal(err)
	}
	got, err := r.svc.ReadLimits(ctx, "claude")
	if err != nil || got.Plan != "max" || len(got.Windows) != 2 || got.Windows[0].Below != 90 || got.Windows[1].UsedPercent != 42 || !got.Windows[0].ResetsAt.Equal(want.Windows[0].ResetsAt) {
		t.Fatalf("limits %+v err %v", got, err)
	}
	if _, err := r.svc.ReadLimits(ctx, "nope"); !errors.Is(err, ErrNotFound) {
		t.Fatalf("unknown harness: %v", err)
	}

	r = newVisorRigWith(t, agentwire.FakeDriver{})
	if _, err := r.svc.Install(ctx, "claude", ""); err != nil {
		t.Fatal(err)
	}
	if _, err := r.svc.ReadLimits(ctx, "claude"); !errors.Is(err, ErrLimitsUnsupported) {
		t.Fatalf("no limits: %v", err)
	}
	t.Setenv(agentwire.FakeLimitsEnv, "unavailable")
	r = newVisorRigWith(t, agentwire.FakeDriver{})
	if _, err := r.svc.Install(ctx, "claude", ""); err != nil {
		t.Fatal(err)
	}
	if _, err := r.svc.ReadLimits(ctx, "claude"); !errors.Is(err, ErrLimitsUnavailable) {
		t.Fatalf("unavailable: %v", err)
	}
	if _, err := New(r.st, nil, Options{}).ReadLimits(ctx, "claude"); !errors.Is(err, ErrNoVisor) {
		t.Fatalf("no visor: %v", err)
	}
}

func TestLimitTargets(t *testing.T) {
	base := t.TempDir()
	home.SetBase(base)
	t.Setenv("TREBI_HOME", base)
	t.Cleanup(func() { home.SetBase("") })
	cfg := "tools:\n  claude:\n    enabled: true\n  codex:\n    enabled: true\n  claude-btd:\n    base: claude\n    enabled: true\n  claude-sling:\n    base: claude\n    enabled: true\n"
	if err := os.WriteFile(home.ConfigPath(), []byte(cfg), 0o600); err != nil {
		t.Fatal(err)
	}
	ctx := t.Context()
	svc := New(openStore(t), nil, Options{})
	for name, status := range map[string]string{"claude": AuthOK, "claude-btd": AuthOK, "claude-sling": AuthMissing, "codex": AuthExpired, "grok": AuthOK} {
		if _, err := svc.Stamp(ctx, AuthStatus{Tool: name, Status: status}, SourceProbe); err != nil {
			t.Fatal(err)
		}
	}
	got, err := svc.LimitTargets(ctx)
	// grok has a login, but it is not enabled.
	if err != nil || !slices.Equal(got, []string{"claude", "claude-btd"}) {
		t.Fatalf("targets %v err %v", got, err)
	}
}

// newVisorRigWith runs the claude harness on the driver given.
func newVisorRigWith(t *testing.T, claude agentwire.Driver, mut ...func(*agentvisor.HarnessOptions)) *visorRig {
	t.Helper()
	base := t.TempDir()
	home.SetBase(base)
	t.Setenv("TREBI_HOME", base)
	t.Cleanup(func() { home.SetBase("") })
	user := t.TempDir()
	t.Setenv("HOME", user)
	bin := t.TempDir()
	if err := os.WriteFile(filepath.Join(bin, "npm"), []byte(fakeNPM), 0o755); err != nil { //nolint:gosec // a test program
		t.Fatal(err)
	}
	t.Setenv("PATH", bin+":/usr/bin:/bin")
	ho := agentvisor.HarnessOptions{
		Names: []string{"claude"}, Path: bin, UserHome: user,
		Facts: agentvisor.HarnessFacts{
			Recipe: func(h agentwire.Harness) (agentwire.InstallRecipe, bool) {
				return agentwire.InstallRecipe{Harness: h, Method: agentwire.InstallNPM, Package: "fake-claude", Bin: "claude"}, true
			},
			LogoutCommand: func(agentwire.Harness) []string { return []string{"claude", "logout"} },
			LoginEnv: func(_ agentwire.Harness, home string) map[string]string {
				return map[string]string{"FAKE_HOME": home}
			},
			AuthStatus: func(_ context.Context, _ agentwire.Harness, home string) (agentwire.AuthState, error) {
				if _, err := os.Stat(filepath.Join(home, "cred")); err == nil {
					return agentwire.AuthOK, nil
				}
				return agentwire.AuthMissing, nil
			},
			CheckToken: func(_ context.Context, _ agentwire.Harness, token string) (agentwire.AuthState, error) {
				if token == "sk-ant-oat01-bad" {
					return agentwire.AuthExpired, nil
				}
				return agentwire.AuthOK, nil
			},
		},
	}
	for _, f := range mut {
		f(&ho)
	}
	v, err := agentvisor.New(t.Context(), agentvisor.Options{
		Home: home.VisorDir(), Client: "test",
		Drivers: map[string]agentwire.Driver{"claude": claude},
		Harness: ho,
	})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = v.Close(context.Background()) })
	st := openStore(t)
	svc := New(st, nil, Options{Visor: func(context.Context) (Visor, error) { return v, nil }})
	return &visorRig{svc: svc, st: st, v: v, user: user}
}

func fileExists(p string) bool {
	_, err := os.Stat(p)
	return err == nil
}
