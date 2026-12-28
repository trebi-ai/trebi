package relay

import (
	"cmp"
	"context"
	"errors"
	"net"
	"net/netip"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"runtime"
	"strconv"
	"strings"
	"sync"
	"time"
)

// ConnectionCause is the likely cause of a slow connection to this machine.
type ConnectionCause string

const (
	CauseNone     ConnectionCause = ""
	CauseFirewall ConnectionCause = "firewall"
	CauseLoad     ConnectionCause = "load"
)

const (
	selfCheckTTL     = 30 * time.Second
	selfDialLimit    = 5 * time.Second
	selfCommandLimit = 5 * time.Second // for all commands of one check
	slowAcceptMS     = 500
	busyLoadRatio    = 2

	firewallFlows = `process == "socketfilterfw" AND eventMessage BEGINSWITH "Handle flow with processPID"`
)

var firewallPID = regexp.MustCompile(`processPID: (\d+)`)

// ConnectionReport is what this machine measures about its own connections.
// A value that is not known is nil.
type ConnectionReport struct {
	CheckedAt time.Time `json:"checked_at"`
	// AcceptMS is the time until the daemon handles a connection to a network
	// address of this machine. 5000 means 5 s or more.
	AcceptMS *int64 `json:"accept_ms,omitempty"`
	// LoopbackMS is the same time through 127.0.0.1.
	LoopbackMS *int64          `json:"loopback_ms,omitempty"`
	Load       *float64        `json:"load,omitempty"`
	LoadRatio  *float64        `json:"load_ratio,omitempty"` // load for each core
	Cores      int             `json:"cores"`
	Cause      ConnectionCause `json:"cause"`
	TopApp     *FirewallApp    `json:"top_app,omitempty"`
}

// FirewallApp is the app that gives the firewall the most work.
type FirewallApp struct {
	Name  string  `json:"name"`
	Share float64 `json:"share"` // 0 to 1
}

// SelfCheckOptions holds the I/O seams. An empty field gets the real one.
type SelfCheckOptions struct {
	// Addrs lists the host:port addresses of the direct listener.
	Addrs func() []string
	Run   func(ctx context.Context, name string, args ...string) ([]byte, error)
	GOOS  string
	Now   func() time.Time
}

// SelfCheck measures the connections of this machine on demand.
type SelfCheck struct {
	opts SelfCheckOptions

	mu   sync.Mutex // held for a measurement, so only one runs
	last ConnectionReport
}

func NewSelfCheck(opts SelfCheckOptions) *SelfCheck {
	if opts.Run == nil {
		opts.Run = func(ctx context.Context, name string, args ...string) ([]byte, error) {
			cmd := exec.CommandContext(ctx, name, args...)
			cmd.Env = append(os.Environ(), "LC_ALL=C") // sysctl writes a decimal comma in some locales
			return cmd.Output()
		}
	}
	if opts.Now == nil {
		opts.Now = time.Now
	}
	opts.GOOS = cmp.Or(opts.GOOS, runtime.GOOS)
	return &SelfCheck{opts: opts}
}

// Check gives the last report when it is newer than 30 s, else it measures.
func (c *SelfCheck) Check(ctx context.Context) ConnectionReport {
	c.mu.Lock()
	defer c.mu.Unlock()
	if c.opts.Now().Sub(c.last.CheckedAt) >= selfCheckTTL {
		c.last = c.measure(ctx)
	}
	return c.last
}

func (c *SelfCheck) measure(ctx context.Context) ConnectionReport {
	rep := ConnectionReport{Cores: runtime.NumCPU()}
	if addr, ok := c.addr(); ok {
		var wg sync.WaitGroup
		wg.Go(func() { rep.AcceptMS = c.dial(ctx, addr) })
		wg.Go(func() {
			rep.LoopbackMS = c.dial(ctx, netip.AddrPortFrom(netip.AddrFrom4([4]byte{127, 0, 0, 1}), addr.Port()))
		})
		wg.Wait()
	}
	ctx, cancel := context.WithTimeout(ctx, selfCommandLimit)
	defer cancel()
	if load, err := c.load(ctx); err == nil {
		ratio := load / float64(rep.Cores)
		rep.Load, rep.LoadRatio = &load, &ratio
	}
	switch {
	case rep.AcceptMS != nil && *rep.AcceptMS >= slowAcceptMS && rep.LoopbackMS != nil && *rep.LoopbackMS < slowAcceptMS:
		rep.Cause = CauseFirewall
		if c.opts.GOOS == "darwin" {
			rep.TopApp = c.topApp(ctx)
		}
	case rep.LoadRatio != nil && *rep.LoadRatio >= busyLoadRatio:
		rep.Cause = CauseLoad
	}
	rep.CheckedAt = c.opts.Now().UTC()
	return rep
}

// addr picks the address to dial. A VPN address comes first.
func (c *SelfCheck) addr() (first netip.AddrPort, ok bool) {
	for _, a := range c.opts.Addrs() {
		ap, err := netip.ParseAddrPort(a)
		if err != nil {
			continue
		}
		if cgnat.Contains(ap.Addr()) {
			return ap, true
		}
		if !ok {
			first, ok = ap, true
		}
	}
	return first, ok
}

// dial measures the time until the daemon closes a connection that sends
// nothing. The daemon logs no refusal for it and frees its handshake slot at once.
func (c *SelfCheck) dial(ctx context.Context, addr netip.AddrPort) *int64 {
	start, deadline := c.opts.Now(), time.Now().Add(selfDialLimit)
	conn, err := (&net.Dialer{Deadline: deadline}).DialContext(ctx, "tcp", addr.String())
	if err == nil {
		defer func() { _ = conn.Close() }()
		_ = conn.SetReadDeadline(deadline)       // a failed deadline shows on the read
		_ = conn.(*net.TCPConn).CloseWrite()     //nolint:forcetypeassert // a tcp dial; a fault shows on the read
		_, readErr := conn.Read(make([]byte, 1)) // any answer but a timeout comes from the daemon
		if errors.Is(readErr, os.ErrDeadlineExceeded) {
			err = readErr
		}
	}
	ms := c.opts.Now().Sub(start).Milliseconds()
	var ne net.Error
	switch {
	case errors.As(err, &ne) && ne.Timeout():
		ms = selfDialLimit.Milliseconds()
	case err != nil:
		return nil
	}
	return &ms
}

// load reads the load average of the last minute.
func (c *SelfCheck) load(ctx context.Context) (float64, error) {
	var out []byte
	var err error
	switch c.opts.GOOS {
	case "darwin":
		out, err = c.opts.Run(ctx, "/usr/sbin/sysctl", "-n", "vm.loadavg") // { 1.20 1.10 1.00 }
	case "linux":
		out, err = os.ReadFile("/proc/loadavg") // 1.20 1.10 1.00 2/345 6789
	default:
		err = errors.ErrUnsupported
	}
	if err != nil {
		return 0, err
	}
	first, _, _ := strings.Cut(strings.TrimLeft(string(out), "{ "), " ")
	return strconv.ParseFloat(first, 64)
}

// topApp finds the app with the most entries in the firewall log, or nil.
func (c *SelfCheck) topApp(ctx context.Context) *FirewallApp {
	out, err := c.opts.Run(ctx, "/usr/bin/log", "show", "--last", "30s", "--predicate", firewallFlows, "--style", "compact")
	if err != nil {
		return nil
	}
	flows := firewallPID.FindAllSubmatch(out, -1)
	counts := map[string]int{}
	top := ""
	for _, f := range flows {
		pid := string(f[1])
		if counts[pid]++; counts[pid] > counts[top] {
			top = pid
		}
	}
	if top == "" {
		return nil
	}
	out, err = c.opts.Run(ctx, "/bin/ps", "-o", "comm=", "-p", top)
	path := strings.TrimSpace(string(out))
	if err != nil || path == "" {
		return nil
	}
	name := filepath.Base(path)
	for part := range strings.SplitSeq(path, "/") {
		if app, ok := strings.CutSuffix(part, ".app"); ok {
			name = app
			break
		}
	}
	return &FirewallApp{Name: name, Share: float64(counts[top]) / float64(len(flows))}
}
