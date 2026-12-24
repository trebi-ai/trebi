package daemon_test

import (
	"context"
	"os"
	"path/filepath"
	"sync"
	"testing"
	"time"

	agentvisor "github.com/trebi-ai/agent-visor"
	agentwire "github.com/trebi-ai/agent-wire"

	"github.com/trebi-ai/trebi/internal/daemon"
	"github.com/trebi-ai/trebi/internal/harness"
	"github.com/trebi-ai/trebi/internal/home"
	"github.com/trebi-ai/trebi/internal/store"
	"github.com/trebi-ai/trebi/internal/storetest"
	"github.com/trebi-ai/trebi/internal/waittest"
)

type probeStub struct {
	mu      sync.Mutex
	n       int
	status  harness.AuthStatus
	probeFn func() harness.AuthStatus
	caps    harness.AuthCaps
}

func (p *probeStub) ProbeAuth(context.Context, string) harness.AuthStatus {
	p.mu.Lock()
	defer p.mu.Unlock()
	p.n++
	if p.probeFn != nil {
		return p.probeFn()
	}
	return p.status
}
func (p *probeStub) AuthCaps(string) harness.AuthCaps { return p.caps }
func (p *probeStub) LoginAPIKey(context.Context, string, harness.TokenLogin) error {
	return nil
}
func (p *probeStub) SendKey(string, string) error { return nil }
func (p *probeStub) KillSession(string) error     { return nil }
func (p *probeStub) HasSession(string) bool       { return false }

// idleLimits is a limits source with no target, so that a test plane reads no limits.
type idleLimits struct{}

func (idleLimits) LimitTargets(context.Context) ([]string, error) { return nil, nil }
func (idleLimits) ReadLimits(context.Context, string) (agentwire.Limits, error) {
	return agentwire.Limits{}, harness.ErrNotFound
}
func (idleLimits) Version(context.Context, string) (agentvisor.Harness, error) {
	return agentvisor.Harness{}, nil
}

// enableHarnesses writes a config.yaml that turns names on.
func enableHarnesses(t *testing.T, dir string, names ...string) {
	t.Helper()
	cfg := "tools:\n"
	for _, n := range names {
		cfg += "  " + n + ": {enabled: true}\n"
	}
	if err := os.WriteFile(filepath.Join(dir, "config.yaml"), []byte(cfg), 0o644); err != nil {
		t.Fatal(err)
	}
}

func (p *probeStub) probes() int {
	p.mu.Lock()
	defer p.mu.Unlock()
	return p.n
}

func TestAuthProbeExpiryWakes(t *testing.T) {
	dir := t.TempDir()
	home.SetBase(dir)
	t.Setenv("TREBI_HOME", dir)
	t.Cleanup(func() { home.SetBase("") })

	st, err := storetest.OpenPath(filepath.Join(dir, "trebi.db"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = st.Close() })
	ctx := context.Background()
	past := time.Now().UTC().Add(-time.Minute)
	if _, err := harness.New(st, nil, harness.Options{}).Stamp(ctx, harness.AuthStatus{
		Tool: "claude", Status: harness.AuthOK, ExpiresAt: &past,
	}, harness.SourceProbe); err != nil {
		t.Fatal(err)
	}

	stub := &probeStub{status: harness.AuthStatus{Tool: "claude", Status: harness.AuthExpired}}
	cp := daemon.New(st, daemon.Options{Shadow: true, AuthProbeInterval: time.Hour})
	cp.Harness = harness.New(st, stub, harness.Options{})
	runCtx, cancel := context.WithCancel(ctx)
	defer cancel()
	quietUsage(cp, st)
	cp.Start(runCtx)
	defer cp.Stop()

	waittest.Until(t, "the expiry probe to stamp expired", func() bool {
		row, err := cp.Harness.GetState(ctx, "claude")
		return err == nil && row.Status == harness.AuthExpired
	})
}

func TestAuthProbeCredWatcher(t *testing.T) {
	dir := t.TempDir()
	home.SetBase(dir)
	t.Setenv("TREBI_HOME", dir)
	t.Cleanup(func() { home.SetBase("") })

	st, err := storetest.OpenPath(filepath.Join(dir, "trebi.db"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = st.Close() })

	enableHarnesses(t, dir, "claude")
	cred := filepath.Join(dir, "visor", "harness", "claude", ".credentials.json")
	if err := os.MkdirAll(filepath.Dir(cred), 0o755); err != nil {
		t.Fatal(err)
	}
	stub := &probeStub{
		status: harness.AuthStatus{Tool: "claude", Status: harness.AuthOK},
		caps:   harness.AuthCaps{CredFile: cred, LoginModes: []string{harness.LoginRelay}},
	}
	cp := daemon.New(st, daemon.Options{Shadow: true, AuthProbeInterval: time.Hour})
	cp.Harness = harness.New(st, stub, harness.Options{})
	runCtx, cancel := context.WithCancel(context.Background())
	defer cancel()
	quietUsage(cp, st)
	cp.Start(runCtx)
	defer cp.Stop()

	// Write until a probe lands: a busy runner can arm the watch late.
	waittest.Until(t, "the cred watcher to re-probe", func() bool {
		if err := os.WriteFile(cred, []byte(`{"ok":true}`), 0o600); err != nil {
			t.Fatal(err)
		}
		time.Sleep(200 * time.Millisecond)
		return stub.probes() > 0
	})
}

// A probe that cannot refresh the credential leaves auth_expires_at in the
// past. The expiry timer must not re-arm on that same date: doing so spins the
// daemon at full CPU until the credential is renewed.
func TestAuthProbeExpiredDoesNotSpin(t *testing.T) {
	dir := t.TempDir()
	home.SetBase(dir)
	t.Setenv("TREBI_HOME", dir)
	t.Cleanup(func() { home.SetBase("") })

	st, err := storetest.OpenPath(filepath.Join(dir, "trebi.db"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = st.Close() })
	ctx := context.Background()
	past := time.Now().UTC().Add(-42 * 24 * time.Hour)
	if _, err := harness.New(st, nil, harness.Options{}).Stamp(ctx, harness.AuthStatus{
		Tool: "gemini", Status: harness.AuthOK, ExpiresAt: &past,
	}, harness.SourceProbe); err != nil {
		t.Fatal(err)
	}

	// The probe keeps reporting expired and re-stamps the same past expiry.
	stub := &probeStub{probeFn: func() harness.AuthStatus {
		return harness.AuthStatus{Tool: "gemini", Status: harness.AuthExpired, ExpiresAt: &past}
	}}
	cp := daemon.New(st, daemon.Options{Shadow: true, AuthProbeInterval: time.Hour})
	cp.Harness = harness.New(st, stub, harness.Options{})
	runCtx, cancel := context.WithCancel(ctx)
	defer cancel()
	quietUsage(cp, st)
	cp.Start(runCtx)
	defer cp.Stop()

	time.Sleep(time.Second)
	if n := stub.probes(); n > 3 {
		t.Fatalf("expired credential probed %d times in 1s; expiry timer is spinning", n)
	}
}

// quietUsage makes the limits poller of a plane read no harness.
func quietUsage(cp *daemon.ControlPlane, st *store.Store) {
	cp.Usage = harness.NewUsagePoller(harness.NewUsageStore(st), idleLimits{}, time.Hour)
}
