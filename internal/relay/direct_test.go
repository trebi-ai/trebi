package relay

import (
	"bytes"
	"context"
	"encoding/base64"
	"encoding/json"
	"errors"
	"io"
	"net"
	"net/http"
	"net/netip"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/flynn/noise"
	"github.com/hashicorp/yamux"
	"golang.org/x/crypto/blake2s"

	"github.com/trebi-ai/trebi/internal/home"
	"github.com/trebi-ai/trebi/internal/mobile"
	"github.com/trebi-ai/trebi/internal/store"
	"github.com/trebi-ai/trebi/internal/storetest"
	"github.com/trebi-ai/trebi/internal/waittest"
)

func TestFrameRoundTrip(t *testing.T) {
	t.Parallel()
	var b bytes.Buffer
	msgs := [][]byte{{1}, bytes.Repeat([]byte{2}, 300), bytes.Repeat([]byte{3}, MaxDirectMessage)}
	for _, m := range msgs {
		if err := WriteFrame(&b, m); err != nil {
			t.Fatal(err)
		}
	}
	for i, want := range msgs {
		got, err := ReadFrame(&b)
		if err != nil || !bytes.Equal(got, want) {
			t.Fatalf("frame %d: len %d, %v", i, len(got), err)
		}
	}
	if _, err := ReadFrame(&b); !errors.Is(err, io.EOF) {
		t.Fatalf("end = %v, want EOF", err)
	}
	for _, n := range []int{0, MaxDirectMessage + 1} {
		if err := WriteFrame(io.Discard, make([]byte, n)); !errors.Is(err, errFrame) {
			t.Fatalf("write %d bytes: %v", n, err)
		}
	}
	for _, s := range [][]byte{{0, 0}, {0}, {0, 5, 1, 2}} {
		if _, err := ReadFrame(bytes.NewReader(s)); !errors.Is(err, errFrame) {
			t.Fatalf("read %x: %v", s, err)
		}
	}
}

func TestDirectAddr(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		ip   string
		want bool
	}{
		{"192.168.1.10", true},
		{"10.0.0.5", true},
		{"172.16.3.4", true},
		{"172.32.0.1", false},
		{"100.64.0.1", true},
		{"100.127.255.254", true},
		{"100.128.0.1", false},
		{"fd7a:115c:a1e0::1", true},
		{"::ffff:192.168.1.10", true},
		{"127.0.0.1", false},
		{"::1", false},
		{"169.254.10.10", false},
		{"fe80::1", false},
		{"8.8.8.8", false},
		{"2001:db8::1", false},
		{"0.0.0.0", false},
		{"224.0.0.251", false},
	} {
		if got := directAddr(netip.MustParseAddr(tc.ip)); got != tc.want {
			t.Errorf("%s = %v, want %v", tc.ip, got, tc.want)
		}
	}
}

// fakeAddrs is a mutable address source.
type fakeAddrs struct {
	mu  sync.Mutex
	ips []netip.Addr
}

func (f *fakeAddrs) set(ips ...string) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.ips = nil
	for _, ip := range ips {
		f.ips = append(f.ips, netip.MustParseAddr(ip))
	}
}

func (f *fakeAddrs) list() ([]netip.Addr, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	return slices.Clone(f.ips), nil
}

// serveDirect runs the direct listener on 127.0.0.1 and returns its address.
func (r *rig) serveDirect(t *testing.T, addrs *fakeAddrs) string {
	t.Helper()
	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan error, 1)
	go func() {
		done <- r.hub.ServeDirect(ctx, DirectOptions{Listen: "127.0.0.1:0", Addrs: addrs.list, AddrInterval: 20 * time.Millisecond})
	}()
	t.Cleanup(func() {
		cancel()
		if err := <-done; err != nil {
			t.Error(err)
		}
	})
	waitUntil(t, "direct listener", func() bool { return r.hub.directServer() != nil })
	return r.hub.directServer().Addr().String()
}

// directPhone is the Go initiator of one direct session.
type directPhone struct {
	conn    net.Conn
	welcome Welcome
	send    *noise.CipherState
	recv    *noise.CipherState
	in      chan []byte
	done    chan struct{}
	mu      sync.Mutex
}

// dialDirect runs the handshake and the ready exchange over TCP. A refusal
// returns an error.
func (r *rig) dialDirect(t *testing.T, addr string, o dialOpts) (*directPhone, error) {
	t.Helper()
	return r.dialDirectAs(t, addr, testDevice, o)
}

// dialDirectAs is dialDirect for a phone that holds the given device id.
func (r *rig) dialDirectAs(t *testing.T, addr, device string, o dialOpts) (_ *directPhone, err error) {
	t.Helper()
	if o.helloID == "" {
		o.helloID = o.cloudID
	}
	conn, err := net.DialTimeout("tcp", addr, waittest.D(5*time.Second))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = conn.Close() })
	defer func() {
		if err != nil {
			_ = conn.Close() // a refused phone hangs up
		}
	}()
	_ = conn.SetDeadline(time.Now().Add(waittest.D(5 * time.Second)))
	hs, err := noise.NewHandshakeState(HandshakeConfig(true, device, o.key, r.key.Public, o.psk, nil))
	if err != nil {
		t.Fatal(err)
	}
	hello, _ := json.Marshal(Hello{V: ProtocolV, ClientID: o.helloID, Offer: o.offer, Name: "Test iPad", Platform: "ios", AppVersion: "1.0"})
	msg1, _, _, err := hs.WriteMessage(nil, hello)
	if err != nil {
		t.Fatal(err)
	}
	if err := WriteFrame(conn, msg1); err != nil {
		return nil, err
	}
	msg2, err := ReadFrame(conn)
	if err != nil {
		return nil, err
	}
	payload, send, recv, err := hs.ReadMessage(nil, msg2)
	if err != nil {
		return nil, err
	}
	p := &directPhone{conn: conn, send: send, recv: recv, in: make(chan []byte, 64), done: make(chan struct{})}
	if err := json.Unmarshal(payload, &p.welcome); err != nil {
		t.Fatal(err)
	}
	if err := p.write(func(cs *noise.CipherState) ([]byte, error) { return SealControl(cs, Control{Type: "ready"}) }); err != nil {
		return nil, err
	}
	msg3, err := ReadFrame(conn)
	if err != nil {
		return nil, err
	}
	if typ, data, err := OpenRecord(recv, msg3); err != nil || typ != recordControl || !bytes.Contains(data, []byte(`"ready"`)) {
		t.Fatalf("daemon ready = %d %q %v", typ, data, err)
	}
	_ = conn.SetDeadline(time.Time{})
	go func() { // stop: the connection closes
		defer close(p.done)
		for {
			msg, err := ReadFrame(conn)
			if err != nil {
				return
			}
			p.in <- msg
		}
	}()
	return p, nil
}

func (p *directPhone) write(seal func(*noise.CipherState) ([]byte, error)) error {
	p.mu.Lock()
	defer p.mu.Unlock()
	msg, err := seal(p.send)
	if err != nil {
		return err
	}
	return WriteFrame(p.conn, msg)
}

func (p *directPhone) http(t *testing.T) *http.Client {
	t.Helper()
	conn := &recordConn{
		recv: p.recv, in: p.in, done: p.done,
		onError: func(error) {},
		onCtrl: func(c Control) error {
			if c.Type == "error" {
				return io.EOF
			}
			return nil
		},
		send:    p.write,
		closeFn: func() error { return p.conn.Close() },
	}
	cfg := yamux.DefaultConfig()
	cfg.LogOutput = io.Discard
	mux, err := yamux.Client(conn, cfg)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = mux.Close() })
	return &http.Client{Timeout: waittest.D(5 * time.Second), Transport: &http.Transport{
		DialContext: func(context.Context, string, string) (net.Conn, error) { return mux.Open() },
	}}
}

func TestDirectKnownPhoneServes(t *testing.T) {
	t.Parallel()
	r := newRig(t, healthRoot())
	addr := r.serveDirect(t, &fakeAddrs{})
	key, cpsk, _ := r.pair(t, "cloud-a")

	p, err := r.dialDirect(t, addr, dialOpts{key: key, cloudID: "cloud-a", psk: cpsk})
	if err != nil {
		t.Fatal(err)
	}
	if p.welcome.ClientPSK != "" || p.welcome.Scope != "full" {
		t.Fatalf("welcome = %+v", p.welcome)
	}
	resp, err := p.http(t).Get("http://" + testHost + "/v1/health")
	if err != nil {
		t.Fatal(err)
	}
	body, _ := io.ReadAll(resp.Body)
	_ = resp.Body.Close()
	if resp.StatusCode != http.StatusOK || !bytes.Contains(body, []byte(`"ok":true`)) {
		t.Fatalf("health = %d %s", resp.StatusCode, body)
	}
	if r.book.redeems() != 1 {
		t.Fatal("direct session redeemed an offer")
	}
	waitUntil(t, "two sessions", func() bool {
		return len(r.hub.matching(func(s *session) bool { return s.clientID() == "local-cloud-a" })) == 2
	})

	// Removing the phone ends its direct session too.
	r.hub.ClientRevoked(context.Background(), "cloud-a")
	select {
	case <-p.done:
	case <-time.After(waittest.D(5 * time.Second)):
		t.Fatal("direct session survived the removal")
	}
}

func TestDirectRefusals(t *testing.T) {
	t.Parallel()
	r := newRig(t, healthRoot())
	addr := r.serveDirect(t, &fakeAddrs{})
	key, cpsk, _ := r.pair(t, "cloud-a")
	revKey, revPSK, _ := r.pair(t, "cloud-r")
	r.hub.ClientRevoked(context.Background(), "cloud-r")

	newKeyT := newKey(t)
	offerPSK := r.offer("offer-new")
	for _, tc := range []struct {
		name string
		o    dialOpts
	}{
		{"unknown key", dialOpts{key: newKey(t), cloudID: "cloud-x", psk: cpsk}},
		{"offer psk", dialOpts{key: newKeyT, cloudID: "cloud-n", offer: "offer-new", psk: offerPSK}},
		{"wrong client id", dialOpts{key: key, cloudID: "cloud-other", psk: cpsk}},
		{"wrong psk", dialOpts{key: key, cloudID: "cloud-a", psk: offerPSK}},
		{"removed phone", dialOpts{key: revKey, cloudID: "cloud-r", psk: revPSK}},
	} {
		if _, err := r.dialDirect(t, addr, tc.o); err == nil {
			t.Errorf("%s: accepted", tc.name)
		}
	}
	if r.book.redeems() != 2 {
		t.Fatalf("redeems = %d, want 2", r.book.redeems())
	}

	// Gate off: a direct session needs no plan. A live session stays, and a
	// new one starts.
	p, err := r.dialDirect(t, addr, dialOpts{key: key, cloudID: "cloud-a", psk: cpsk})
	if err != nil {
		t.Fatal(err)
	}
	client := p.http(t)
	r.gate.off.Store(true)
	resp, err := client.Get("http://" + testHost + "/v1/health")
	if err != nil {
		t.Fatal(err)
	}
	_ = resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("health with the gate off = %d", resp.StatusCode)
	}
	if _, err := r.dialDirect(t, addr, dialOpts{key: key, cloudID: "cloud-a", psk: cpsk}); err != nil {
		t.Fatalf("gate off: new session: %v", err)
	}
}

func TestDirectPendingLimit(t *testing.T) {
	t.Parallel()
	r := newRig(t, nil)
	addr := r.serveDirect(t, &fakeAddrs{})
	var conns []net.Conn
	for range directPendingPerIP {
		c, err := net.Dial("tcp", addr)
		if err != nil {
			t.Fatal(err)
		}
		conns = append(conns, c)
	}
	t.Cleanup(func() {
		for _, c := range conns {
			_ = c.Close()
		}
	})
	waitUntil(t, "pending handshakes", func() bool { return r.hub.Count() == directPendingPerIP })
	c, err := net.Dial("tcp", addr)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = c.Close() }()
	_ = c.SetReadDeadline(time.Now().Add(waittest.D(5 * time.Second)))
	if _, err := c.Read(make([]byte, 1)); err == nil {
		t.Fatal("fifth pending handshake kept open")
	}
	if n := r.hub.Count(); n != directPendingPerIP {
		t.Fatalf("sessions = %d", n)
	}
}

func TestDirectRecordAnnounce(t *testing.T) {
	t.Parallel()
	r := newRig(t, nil)
	addrs := &fakeAddrs{}
	addrs.set("192.168.1.10", "fd7a:115c:a1e0::1")
	r.serveDirect(t, addrs)
	_, _, p := r.pair(t, "cloud-a")
	port := r.hub.directServer().port

	next := func() []string {
		t.Helper()
		msg, err := p.next()
		if err != nil {
			t.Fatal(err)
		}
		typ, data, err := OpenRecord(p.recv, msg)
		if err != nil || typ != recordControl {
			t.Fatalf("record = %d %v", typ, err)
		}
		var rec DirectRecord
		if err := json.Unmarshal(data, &rec); err != nil || rec.Type != "direct" || rec.V != 1 || rec.Addrs == nil {
			t.Fatalf("record = %s", data)
		}
		return rec.Addrs
	}
	pp := func(h string) string { return net.JoinHostPort(h, strconv.Itoa(port)) }
	if a := next(); !slices.Equal(a, []string{pp("192.168.1.10"), pp("fd7a:115c:a1e0::1")}) {
		t.Fatalf("first = %v", a)
	}
	if a := r.hub.DirectAddrs(); !slices.Equal(a, []string{pp("192.168.1.10"), pp("fd7a:115c:a1e0::1")}) {
		t.Fatalf("listener = %v", a)
	}
	addrs.set("100.101.102.103")
	if a := next(); !slices.Equal(a, []string{pp("100.101.102.103")}) {
		t.Fatalf("change = %v", a)
	}
	addrs.set()
	if a := next(); len(a) != 0 {
		t.Fatalf("empty = %v", a)
	}
}

// pairing gives the rig a real phone service for the pairing path.
func (r *rig) pairing(t *testing.T) (*mobile.Service, *store.Store) {
	t.Helper()
	dir := t.TempDir()
	home.SetBase(dir)
	t.Setenv("TREBI_HOME", dir)
	t.Cleanup(func() { home.SetBase("") })
	st, err := storetest.OpenPath(filepath.Join(dir, "trebi.db"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = st.Close() })
	svc := mobile.New(st, unlinked{}, anyone{}).WithSessions(r.hub)
	r.hub.pairer, r.hub.book = svc, svc
	return svc, st
}

// unlinked is a machine with no cloud link and no plan.
type unlinked struct{}

func (unlinked) PairTarget() mobile.Target { return mobile.Target{MobileOn: true} }
func (unlinked) MintClaim(context.Context, int, time.Duration) (string, time.Time, error) {
	return "", time.Time{}, mobile.ErrNotLinked
}
func (unlinked) RevokeClient(context.Context, string) error { return mobile.ErrNotLinked }

type anyone struct{}

func (anyone) PersonKnown(context.Context, string) (bool, error) { return true, nil }

// pairPhone is the Go initiator of one pairing.
type pairPhone struct {
	conn  net.Conn
	key   noise.DHKey
	recv  *noise.CipherState
	words [3]string
}

func (p *pairPhone) record(t *testing.T, v any) {
	t.Helper()
	msg, err := ReadFrame(p.conn)
	if err != nil {
		t.Fatal(err)
	}
	typ, data, err := OpenRecord(p.recv, msg)
	if err != nil || typ != recordControl {
		t.Fatalf("record = %d %v", typ, err)
	}
	if err := json.Unmarshal(data, v); err != nil {
		t.Fatal(err)
	}
}

// refused reads the error code, then the close.
func (p *pairPhone) refused(t *testing.T, code string) {
	t.Helper()
	var ctl Control
	p.record(t, &ctl)
	if ctl.Type != "error" || ctl.Code != code {
		t.Fatalf("control = %+v, want %s", ctl, code)
	}
	if _, err := ReadFrame(p.conn); err == nil {
		t.Fatal("connection stayed open")
	}
}

// TestPairApprove pairs on a machine with no cloud link and no plan, then
// uses the new key for a direct session, also after the machine gets a link.
func TestPairApprove(t *testing.T) {
	r := newRig(t, healthRoot())
	svc, _ := r.pairing(t)
	r.hub.cloud = &linkCloud{fakeCloud: r.cloud}
	addr := r.serveDirect(t, &fakeAddrs{})

	p := dialPair(t, addr, "desktop")
	got := waiting(t, svc, 1)[0]
	if got.Name != "Kitchen phone" || got.Via != mobile.ViaLocal || !slices.Equal(got.Words, p.words[:]) {
		t.Fatalf("pending = %+v, words %v", got, p.words)
	}
	c, err := svc.Approve(context.Background(), got.ID, mobile.ApproveInput{Person: "Fritz", Scope: "read"})
	if err != nil {
		t.Fatal(err)
	}
	var ok Control
	var cred PairCredentials
	p.record(t, &ok)
	p.record(t, &cred)
	if ok.Type != "pair_ok" || cred.ClientID != c.ID || cred.Person != "Fritz" || cred.Scope != "read" ||
		cred.DeviceID != "" || cred.API != "https://api.trebi.ai" || cred.DaemonKey != base64.StdEncoding.EncodeToString(r.key.Public) {
		t.Fatalf("ok %+v, credentials %+v", ok, cred)
	}
	if _, err := svc.Approve(context.Background(), got.ID, mobile.ApproveInput{Person: "Fritz"}); !errors.Is(err, mobile.ErrNotFound) {
		t.Fatalf("second approve = %v", err)
	}

	psk, _ := base64.StdEncoding.DecodeString(cred.PSK)
	for _, linked := range []bool{false, true} {
		r.hub.cloud.(*linkCloud).linked.Store(linked)
		s, err := r.dialDirectAs(t, addr, "", dialOpts{key: p.key, cloudID: c.ID, psk: psk})
		if err != nil || s.welcome.Scope != "read" {
			t.Fatalf("linked %v: direct session: %v", linked, err)
		}
	}
}

// linkCloud is a fakeCloud that has a device id only when linked.
type linkCloud struct {
	*fakeCloud
	linked atomic.Bool
}

func (c *linkCloud) DeviceID() string {
	if c.linked.Load() {
		return testDevice
	}
	return ""
}

func TestPairRefusals(t *testing.T) {
	r := newRig(t, nil)
	svc, st := r.pairing(t)
	addr := r.serveDirect(t, &fakeAddrs{})
	ctx := context.Background()

	dialPair(t, addr, "windows").refused(t, codePairRefused)

	p := dialPair(t, addr, "ios")
	id := waiting(t, svc, 1)[0].ID
	if err := svc.Deny(ctx, id); err != nil {
		t.Fatal(err)
	}
	p.refused(t, codePairDenied)

	// The phone leaves: the request goes with it.
	p = dialPair(t, addr, "ios")
	id = waiting(t, svc, 1)[0].ID
	_ = p.conn.Close()
	waiting(t, svc, 0)
	if _, err := svc.Approve(ctx, id, mobile.ApproveInput{Person: "Fritz"}); !errors.Is(err, mobile.ErrNotFound) {
		t.Fatalf("approve after close = %v", err)
	}

	// At most three wait at a time.
	held := []*pairPhone{dialPair(t, addr, "ios"), dialPair(t, addr, "ios"), dialPair(t, addr, "ios")}
	waiting(t, svc, 3)
	dialPair(t, addr, "ios").refused(t, codePairRefused)

	// Access off closes each waiting phone.
	r.hub.CloseAll(CodeDaemonStopping)
	for _, h := range held {
		h.refused(t, CodeDaemonStopping)
	}
	waiting(t, svc, 0)
	if list, err := svc.List(ctx); err != nil || len(list) != 0 {
		t.Fatalf("clients = %v %v", list, err)
	}
	// The hub writes the end event after the request leaves the list.
	waitUntil(t, "5 added and 5 end events", func() bool {
		rows, err := st.ListBusWith(ctx, store.ListBusOpts{Topics: []string{mobile.TopicPairPending}, Limit: 100})
		return err == nil && len(rows) == 10
	})
}

func TestPairExpires(t *testing.T) {
	r := newRig(t, nil)
	svc, _ := r.pairing(t)
	r.hub.pairWait = 300 * time.Millisecond
	addr := r.serveDirect(t, &fakeAddrs{})

	p := dialPair(t, addr, "android")
	p.refused(t, codePairExpired)
	waiting(t, svc, 0)
}

// TestPairBadInput closes a connection that does not follow the protocol.
func TestPairBadInput(t *testing.T) {
	r := newRig(t, nil)
	r.pairing(t)
	addr := r.serveDirect(t, &fakeAddrs{})
	for _, in := range [][]byte{{0, 0, 9}, {0, 0, PairV, 0, 1, 0}, {0, 0, PairV, 0, 0}} {
		conn, err := net.Dial("tcp", addr)
		if err != nil {
			t.Fatal(err)
		}
		_, _ = conn.Write(in)
		_ = conn.SetReadDeadline(time.Now().Add(waittest.D(5 * time.Second)))
		if _, err := io.ReadAll(conn); errors.Is(err, os.ErrDeadlineExceeded) {
			t.Errorf("%x: connection stayed open", in)
		}
		_ = conn.Close()
	}
	waitUntil(t, "no sessions", func() bool { return r.hub.Count() == 0 })
}

func healthRoot() http.Handler {
	m := http.NewServeMux()
	m.HandleFunc("GET /v1/health", func(w http.ResponseWriter, r *http.Request) {
		_, _ = w.Write([]byte(`{"ok":true,"actor":"` + r.Header.Get("X-Trebi-Actor") + `"}`))
	})
	return m
}

func dialPair(t *testing.T, addr, platform string) *pairPhone {
	t.Helper()
	conn, err := net.DialTimeout("tcp", addr, waittest.D(5*time.Second))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = conn.Close() })
	_ = conn.SetDeadline(time.Now().Add(waittest.D(5 * time.Second)))
	p := &pairPhone{conn: conn, key: newKey(t)}
	hs, err := noise.NewHandshakeState(PairConfig(true, p.key, nil))
	if err != nil {
		t.Fatal(err)
	}
	if _, err := conn.Write([]byte{0, 0, PairV}); err != nil {
		t.Fatal(err)
	}
	send := func(payload []byte) (*noise.CipherState, *noise.CipherState) {
		msg, _, recv, err := hs.WriteMessage(nil, payload)
		if err != nil {
			t.Fatal(err)
		}
		if err := WriteFrame(conn, msg); err != nil {
			t.Fatal(err)
		}
		return nil, recv
	}
	send(nil)
	msg2, err := ReadFrame(conn)
	if err != nil {
		t.Fatal(err)
	}
	raw, _, _, err := hs.ReadMessage(nil, msg2)
	if err != nil {
		t.Fatal(err)
	}
	var commit PairCommit
	if err := json.Unmarshal(raw, &commit); err != nil {
		t.Fatal(err)
	}
	hello, _ := json.Marshal(PairHello{V: PairV, Name: "Kitchen\u202e phone\n", Platform: platform, AppVersion: "1.0",
		Nonce: base64.StdEncoding.EncodeToString(bytes.Repeat([]byte{7}, 32))})
	_, p.recv = send(hello)
	var wait PairWait
	p.record(t, &wait)
	nonce, err := base64.StdEncoding.DecodeString(wait.Nonce)
	sum := blake2s.Sum256(nonce)
	if err != nil || wait.Type != "pair_wait" || commit.Commit != base64.StdEncoding.EncodeToString(sum[:]) {
		t.Fatalf("pair_wait = %+v, commit %s", wait, commit.Commit)
	}
	p.words = SASWords(append(hs.ChannelBinding(), nonce...))
	return p
}

func waiting(t *testing.T, svc *mobile.Service, n int) []mobile.PendingPair {
	t.Helper()
	var list []mobile.PendingPair
	waitUntil(t, "pending requests", func() bool {
		list, _ = svc.Pending(context.Background())
		return len(list) == n
	})
	return list
}
