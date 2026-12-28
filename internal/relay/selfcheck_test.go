package relay

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"net"
	"path/filepath"
	"runtime"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/trebi-ai/trebi/internal/waittest"
)

// checkClock is the clock of a self-check.
type checkClock struct {
	mu  sync.Mutex
	now time.Time
}

func (c *checkClock) add(d time.Duration) {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.now = c.now.Add(d)
}

func (c *checkClock) read() time.Time {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.now
}

func TestSelfCheck(t *testing.T) {
	t.Parallel()
	const flow = "2026-12-28 13:43:07.792 Df socketfilterfw[477:6700921] [com.apple.ALF.ApplicationFirewall:fw] Handle flow with processPID: %d and bundleid: <private>\n"
	flows := "Timestamp               Ty Process[PID:TID]\n" + fmt.Sprintf(flow, 9) + strings.Repeat(fmt.Sprintf(flow, 17707), 3)
	ms := func(v int64) *int64 { return &v }
	for _, tc := range []struct {
		name      string
		off       bool // no direct listener
		slow      time.Duration
		silent    bool // no answer at all
		loadRatio float64
		flows     string // "" is a fault of the log
		accept    *int64
		cause     ConnectionCause
		app       *FirewallApp
	}{
		{name: "slow accept", slow: 600 * time.Millisecond, loadRatio: 3, flows: flows, accept: ms(600),
			cause: CauseFirewall, app: &FirewallApp{Name: "Busy App", Share: 0.75}},
		{name: "no accept and a log fault", silent: true, accept: ms(5000), cause: CauseFirewall},
		{name: "fast accept, high load", loadRatio: 3, flows: flows, accept: ms(0), cause: CauseLoad},
		{name: "fast accept, low load", loadRatio: 0.5, flows: flows, accept: ms(0)},
		{name: "no address", off: true, loadRatio: 0.5},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			clock := &checkClock{now: time.Date(2026, 12, 28, 12, 0, 0, 0, time.UTC)}
			addr := twoDoors(t, func(loopback <-chan struct{}) {
				switch {
				case tc.silent:
					<-t.Context().Done()
				case tc.slow > 0:
					<-loopback
					time.Sleep(waittest.D(200 * time.Millisecond)) // the check reads the clock for 127.0.0.1 first
					clock.add(tc.slow)
				}
			})
			var ran []string
			check := NewSelfCheck(SelfCheckOptions{GOOS: "darwin", Now: clock.read,
				Addrs: func() []string {
					if tc.off {
						return nil
					}
					return []string{addr}
				},
				Run: func(_ context.Context, name string, args ...string) ([]byte, error) {
					ran = append(ran, filepath.Base(name))
					switch filepath.Base(name) {
					case "sysctl":
						return fmt.Appendf(nil, "{ %.2f 1.00 1.00 }\n", tc.loadRatio*float64(runtime.NumCPU())), nil
					case "log":
						if tc.flows == "" {
							return nil, errors.New("no log")
						}
						return []byte(tc.flows), nil
					case "ps":
						if args[len(args)-1] == "17707" {
							return []byte("/Applications/Busy App.app/Contents/Helpers/Helper.app/Contents/MacOS/Helper\n"), nil
						}
					}
					return nil, errors.New("unexpected command")
				}})
			rep := check.Check(t.Context())
			if (rep.AcceptMS == nil) != (tc.accept == nil) || (rep.LoopbackMS == nil) != tc.off ||
				(tc.accept != nil && *rep.AcceptMS != *tc.accept) {
				t.Errorf("accept %v, loopback %v", rep.AcceptMS, rep.LoopbackMS)
			}
			if rep.LoadRatio == nil || *rep.LoadRatio < tc.loadRatio-0.01 || *rep.LoadRatio > tc.loadRatio+0.01 {
				t.Errorf("load ratio = %v", rep.LoadRatio)
			}
			if rep.Cause != tc.cause || (rep.TopApp == nil) != (tc.app == nil) || (tc.app != nil && *rep.TopApp != *tc.app) {
				t.Errorf("cause %q, app %+v", rep.Cause, rep.TopApp)
			}
			if tc.cause != CauseFirewall && slices.Contains(ran, "log") {
				t.Error("log show ran")
			}

			n := len(ran)
			clock.add(29 * time.Second)
			if again := check.Check(t.Context()); again.CheckedAt != rep.CheckedAt || len(ran) != n {
				t.Error("a second call in 30 s measured again")
			}
		})
	}
}

// TestSelfCheckLeavesNoTrace: the checks write no line in the log of the
// daemon and keep no handshake slot of the address.
func TestSelfCheckLeavesNoTrace(t *testing.T) {
	t.Parallel()
	r := newRig(t, healthRoot())
	lines := make(lineWriter, 100)
	r.hub.log = slog.New(slog.NewTextHandler(lines, &slog.HandlerOptions{Level: slog.LevelDebug}))
	addrs := &fakeAddrs{}
	addrs.set("127.0.0.1")
	addr := r.serveDirect(t, addrs)
	if line := <-lines; !strings.Contains(line, "mobile.direct.listen") {
		t.Fatalf("log = %s", line)
	}

	clock := &checkClock{now: time.Now()}
	check := NewSelfCheck(SelfCheckOptions{GOOS: "none", Now: clock.read, Addrs: r.hub.DirectAddrs})
	for range directPendingPerIP + 1 {
		if rep := check.Check(t.Context()); rep.AcceptMS == nil || rep.LoopbackMS == nil {
			t.Fatalf("report = %+v", rep)
		}
		clock.add(selfCheckTTL)
	}
	waitUntil(t, "the check sessions end", func() bool { return r.hub.Count() == 0 })
	if len(lines) != 0 {
		t.Errorf("log = %s", <-lines)
	}
	key, cpsk, _ := r.pair(t, "cloud-a")
	if _, err := r.dialDirect(t, addr, dialOpts{key: key, cloudID: "cloud-a", psk: cpsk}); err != nil {
		t.Errorf("a phone after the checks: %v", err)
	}
}

type lineWriter chan string

func (w lineWriter) Write(p []byte) (int, error) {
	w <- string(p)
	return len(p), nil
}

// twoDoors listens on one port of [::1], the network address, and 127.0.0.1.
// It takes a connection to [::1] only after hold, which gets a channel that
// closes with the first connection to 127.0.0.1.
func twoDoors(t *testing.T, hold func(loopback <-chan struct{})) string {
	t.Helper()
	var network, loopback net.Listener
	waitUntil(t, "a free port on both addresses", func() bool {
		var err error
		if network, err = net.Listen("tcp", "[::1]:0"); err != nil {
			return false
		}
		_, port, _ := net.SplitHostPort(network.Addr().String())
		if loopback, err = net.Listen("tcp", "127.0.0.1:"+port); err != nil {
			_ = network.Close()
			return false
		}
		return true
	})
	t.Cleanup(func() { _, _ = network.Close(), loopback.Close() })
	first := make(chan struct{})
	serve := func(ln net.Listener, before, after func()) { // stop: the listener closes
		for {
			before()
			conn, err := ln.Accept()
			if err != nil {
				return
			}
			_ = conn.Close()
			after()
		}
	}
	go serve(network, func() { hold(first) }, func() {})
	go serve(loopback, func() {}, sync.OnceFunc(func() { close(first) }))
	return network.Addr().String()
}
