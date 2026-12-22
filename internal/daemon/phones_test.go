package daemon_test

import (
	"context"
	"net/http"
	"os"
	"path/filepath"
	"sync/atomic"
	"testing"
	"time"

	"github.com/trebi-ai/trebi/internal/config"
	"github.com/trebi-ai/trebi/internal/daemon"
	"github.com/trebi-ai/trebi/internal/home"
	"github.com/trebi-ai/trebi/internal/mobile"
	"github.com/trebi-ai/trebi/internal/relay"
	"github.com/trebi-ai/trebi/internal/storetest"
	"github.com/trebi-ai/trebi/internal/waittest"
)

// fakePhones is a PhoneCloud for the direct tests. The plan gate stays closed,
// and each advertisement on the network is recorded, so that a test sends
// nothing on a network.
type fakePhones struct {
	allowed       atomic.Bool
	advertised    atomic.Int32
	lastAdvertise atomic.Pointer[relay.AdvertiseOptions]
}

func (p *fakePhones) SendRelay(string, []byte) error  { return nil }
func (p *fakePhones) CloseRelay(string, string) error { return nil }
func (p *fakePhones) DeviceID() string                { return "01JDIRECTTEST000000000DEV0" }
func (p *fakePhones) DeviceName() string              { return "Test Mac" }
func (p *fakePhones) APIURL() string                  { return "https://api.trebi.ai" }
func (p *fakePhones) MobileAllowed() bool             { return p.allowed.Load() }
func (p *fakePhones) BindHub(*relay.Hub)              {}
func (p *fakePhones) PairTarget() mobile.Target       { return mobile.Target{} }
func (p *fakePhones) MintClaim(context.Context, int, time.Duration) (string, time.Time, error) {
	return "", time.Time{}, nil
}
func (p *fakePhones) RevokeClient(context.Context, string) error { return nil }

func (p *fakePhones) DirectOptions(int) relay.DirectOptions {
	return relay.DirectOptions{Listen: "127.0.0.1:0"}
}

func (p *fakePhones) Advertise(_ context.Context, opts relay.AdvertiseOptions) error {
	p.lastAdvertise.Store(&opts)
	p.advertised.Add(1)
	return nil
}

// TestDirectListenerFollowsDirectSwitch proves that the direct port is open
// while mobile.direct.enabled is on, with the plan gate closed.
func TestDirectListenerFollowsDirectSwitch(t *testing.T) {
	cp, _ := startDirect(t, "")
	open := func() bool { return cp.Relay.DirectAddr() != nil }
	waittest.Until(t, "listener opens with the plan gate closed", func() bool { return open() })
	if err := os.WriteFile(filepath.Join(home.Base(), "config.yaml"), []byte("mobile:\n  direct:\n    enabled: false\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	waittest.Until(t, "mobile.direct.enabled off closes the listener", func() bool { return !open() })
}

// TestDiscover proves that the worker tells phones on the same network that
// this machine is here, and not with mobile.direct.discover off.
func TestDiscover(t *testing.T) {
	tests := []struct {
		name string
		yaml string
		want int32
	}{
		{name: "on by default", want: 1},
		{name: "off", yaml: "mobile:\n  direct:\n    discover: false\n"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			cp, pc := startDirect(t, tt.yaml)
			waittest.Until(t, "listener opens", func() bool { return cp.Relay.DirectAddr() != nil })
			if tt.want > 0 {
				waittest.Until(t, "one advertisement", func() bool { return pc.advertised.Load() == tt.want })
				if opts := pc.lastAdvertise.Load(); opts == nil || opts.Port != config.DefaultDirectPort || len(opts.KeyHash) != 16 {
					t.Fatalf("advertised %+v", opts)
				}
			}
			if got := pc.advertised.Load(); got != tt.want {
				t.Fatalf("advertised %d times, want %d", got, tt.want)
			}
		})
	}
}

// startDirect starts a control plane with a fast direct worker, after it
// writes yaml as its config. The plan gate stays closed: direct needs no plan.
func startDirect(t *testing.T, yaml string) (*daemon.ControlPlane, *fakePhones) {
	t.Helper()
	dir := t.TempDir()
	home.SetBase(dir)
	t.Setenv("TREBI_HOME", dir)
	t.Cleanup(func() { home.SetBase("") })
	if yaml != "" {
		if err := os.WriteFile(filepath.Join(dir, "config.yaml"), []byte(yaml), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	st, err := storetest.OpenPath(filepath.Join(dir, "trebi.db"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = st.Close() }) // the test is over

	cp := daemon.New(st, daemon.Options{Shadow: true, DirectInterval: 10 * time.Millisecond, DirectRetry: 10 * time.Millisecond})
	pc := &fakePhones{}
	if err := cp.StartPhones(http.NotFoundHandler(), pc); err != nil {
		t.Fatal(err)
	}
	cp.Start(context.Background())
	t.Cleanup(cp.Stop)
	return cp, pc
}
