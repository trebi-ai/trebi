package cloudlink

import (
	"context"
	"encoding/json"
	"fmt"
	"log/slog"
	"net/http"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/gorilla/websocket"

	"github.com/trebi-ai/trebi/internal/waittest"
)

// mcpSink answers forwarded MCP requests. A non-nil gate blocks each call
// until the gate closes.
type mcpSink struct {
	gate  chan struct{}
	reply string

	mu    sync.Mutex
	calls []McpRequest
}

func (m *mcpSink) ServeRemoteMCP(ctx context.Context, f McpRequest) McpResponse {
	m.mu.Lock()
	m.calls = append(m.calls, f)
	m.mu.Unlock()
	if m.gate != nil {
		select {
		case <-m.gate:
		case <-ctx.Done():
		}
	}
	return McpResponse{Status: http.StatusOK, Headers: map[string]string{"content-type": "application/json"}, Body: m.reply}
}

func (m *mcpSink) count() int {
	m.mu.Lock()
	defer m.mu.Unlock()
	return len(m.calls)
}

func helloCaps(m map[string]any) []string {
	raw, _ := m["caps"].([]any)
	out := []string{}
	for _, c := range raw {
		s, _ := c.(string)
		out = append(out, s)
	}
	return out
}

// TestSocketHelloCapsAndToggle: remote MCP on plus a sink sends caps
// ["mcp"]. Turning it off redials, and the new hello has no caps.
func TestSocketHelloCapsAndToggle(t *testing.T) {
	testHome(t)
	st := openStore(t)
	var mu sync.Mutex
	var hellos [][]string
	fc := newFakeCloud(t, func(fc *fakeCloud, conn *websocket.Conn, session int) {
		m, ok := fc.recv(conn)
		if !ok {
			return
		}
		mu.Lock()
		hellos = append(hellos, helloCaps(m))
		mu.Unlock()
		fc.send(conn, HelloOK{V: ContractV, Type: "hello_ok", Plan: "pro_cloud", HeartbeatInterval: 60, McpURL: "https://staging-mcp.trebi.ai"})
		fc.drain(conn, time.Minute)
	})
	svc := New(st).WithMCP(&mcpSink{})
	svc.Configure(Settings{APIURLs: []string{fc.srv.URL}, Enabled: true, RemoteMCP: true})
	defer svc.Stop()
	if _, err := svc.Link(context.Background(), "ABCD-EFGH", "mac-mini"); err != nil {
		t.Fatal(err)
	}
	waittest.Until(t, "mcp url", func() bool { return svc.McpURL() == "https://staging-mcp.trebi.ai" })
	if got := svc.Status(); !got.RemoteMCP || got.McpURL != "https://staging-mcp.trebi.ai" {
		t.Fatalf("status = %+v", got)
	}
	svc.SetRemoteMCP(false)
	waittest.Until(t, "second hello", func() bool { mu.Lock(); defer mu.Unlock(); return len(hellos) >= 2 })
	mu.Lock()
	defer mu.Unlock()
	if strings.Join(hellos[0], ",") != CapMCP {
		t.Errorf("first hello caps = %v, want [mcp]", hellos[0])
	}
	if len(hellos[1]) != 0 {
		t.Errorf("second hello caps = %v, want none", hellos[1])
	}
}

// TestSocketMcpRoundTrip: an mcp_request gets one mcp_response with the
// same id, and heartbeats still flow while the sink is slow.
func TestSocketMcpRoundTrip(t *testing.T) {
	testHome(t)
	st := openStore(t)
	sink := &mcpSink{gate: make(chan struct{}), reply: `{"jsonrpc":"2.0","id":1,"result":{"tools":[]}}`}
	got := make(chan map[string]any, 1)
	fc := newFakeCloud(t, func(fc *fakeCloud, conn *websocket.Conn, session int) {
		fc.recv(conn) // hello
		fc.send(conn, HelloOK{V: ContractV, Type: "hello_ok", Plan: "pro_cloud", HeartbeatInterval: 1})
		fc.send(conn, McpRequest{
			V: ContractV, Type: "mcp_request", ID: "req-1", Client: "https://claude.ai/x",
			Scope: []string{"mcp:read"}, Headers: map[string]string{"content-type": "application/json"},
			Body: `{"jsonrpc":"2.0","id":1,"method":"tools/list"}`,
		})
		released := false
		for {
			m, ok := fc.recv(conn)
			if !ok {
				return
			}
			if m["type"] == "heartbeat" && !released {
				close(sink.gate) // the read loop kept going during the slow call
				released = true
			}
			if m["type"] == "mcp_response" {
				got <- m
				fc.drain(conn, time.Minute)
				return
			}
		}
	})
	svc := New(st).WithMCP(sink)
	svc.Configure(Settings{APIURLs: []string{fc.srv.URL}, Enabled: true, RemoteMCP: true})
	defer svc.Stop()
	if _, err := svc.Link(context.Background(), "ABCD-EFGH", "mac-mini"); err != nil {
		t.Fatal(err)
	}
	select {
	case m := <-got:
		if m["id"] != "req-1" || m["status"] != float64(200) || !strings.Contains(m["body"].(string), `"tools"`) {
			t.Fatalf("mcp_response = %v", m)
		}
	case <-time.After(waittest.D(10 * time.Second)):
		t.Fatal("no mcp_response")
	}
}

type loginSink struct{}

func (loginSink) ReturnLogin(_ context.Context, f LoginReturn) LoginResult {
	if f.Code == "" {
		return LoginResult{Status: LoginGone}
	}
	return LoginResult{Status: LoginDone, Title: "Granola"}
}

// TestSocketLoginReturn: each login_return gets one login_result with the
// same id. A daemon with no sink answers failed.
func TestSocketLoginReturn(t *testing.T) {
	for _, tc := range []struct {
		name   string
		sink   LoginSink
		code   string
		status string
	}{
		{"done", loginSink{}, "ac_1", LoginDone},
		{"gone", loginSink{}, "", LoginGone},
		{"no sink", nil, "ac_1", LoginFailed},
	} {
		t.Run(tc.name, func(t *testing.T) {
			testHome(t)
			st := openStore(t)
			got := make(chan map[string]any, 1)
			fc := newFakeCloud(t, func(fc *fakeCloud, conn *websocket.Conn, session int) {
				fc.recv(conn) // hello
				fc.send(conn, HelloOK{V: ContractV, Type: "hello_ok", Plan: "pro_cloud", HeartbeatInterval: 60})
				fc.send(conn, LoginReturn{V: ContractV, Type: "login_return", ID: "lr-1", State: "dev.abc", Code: tc.code})
				for {
					m, ok := fc.recv(conn)
					if !ok {
						return
					}
					if m["type"] == "login_result" {
						got <- m
						fc.drain(conn, time.Minute)
						return
					}
				}
			})
			svc := New(st)
			if tc.sink != nil {
				svc.WithLogin(tc.sink)
			}
			svc.Configure(Settings{APIURLs: []string{fc.srv.URL}, Enabled: true})
			defer svc.Stop()
			if _, err := svc.Link(context.Background(), "ABCD-EFGH", "mac-mini"); err != nil {
				t.Fatal(err)
			}
			select {
			case m := <-got:
				if m["id"] != "lr-1" || m["status"] != tc.status {
					t.Fatalf("login_result = %v", m)
				}
			case <-time.After(waittest.D(10 * time.Second)):
				t.Fatal("no login_result")
			}
		})
	}
}

func rpcErrorCode(t *testing.T, r McpResponse) int {
	t.Helper()
	var body struct {
		ID    int `json:"id"`
		Error struct {
			Code int `json:"code"`
		} `json:"error"`
	}
	if err := json.Unmarshal([]byte(r.Body), &body); err != nil {
		t.Fatalf("body %q: %v", r.Body, err)
	}
	if body.ID != 7 {
		t.Fatalf("error id = %d, want 7", body.ID)
	}
	return body.Error.Code
}

// logRecord is one captured log line.
type logRecord struct {
	level slog.Level
	msg   string
	attrs map[string]any
}

// logCapture is a slog handler that keeps the records in memory.
type logCapture struct {
	mu   sync.Mutex
	recs []logRecord
}

func (c *logCapture) Enabled(context.Context, slog.Level) bool { return true }
func (c *logCapture) WithAttrs([]slog.Attr) slog.Handler       { return c }
func (c *logCapture) WithGroup(string) slog.Handler            { return c }

func (c *logCapture) Handle(_ context.Context, r slog.Record) error {
	rec := logRecord{level: r.Level, msg: r.Message, attrs: map[string]any{}}
	r.Attrs(func(a slog.Attr) bool { rec.attrs[a.Key] = a.Value.Any(); return true })
	c.mu.Lock()
	c.recs = append(c.recs, rec)
	c.mu.Unlock()
	return nil
}

func (c *logCapture) named(msg string) []logRecord {
	c.mu.Lock()
	defer c.mu.Unlock()
	var out []logRecord
	for _, r := range c.recs {
		if r.msg == msg {
			out = append(out, r)
		}
	}
	return out
}

func (c *logCapture) text() string {
	c.mu.Lock()
	defer c.mu.Unlock()
	var b strings.Builder
	for _, r := range c.recs {
		fmt.Fprintf(&b, "%s %s %v\n", r.level, r.msg, r.attrs)
	}
	return b.String()
}

// TestSocketMcpLogHasNoBody: no log line holds the arguments or the result.
func TestSocketMcpLogHasNoBody(t *testing.T) {
	const secret = "SENTINEL-4f9c"
	sink := &mcpSink{reply: `{"jsonrpc":"2.0","id":7,"result":{"content":[{"text":"` + secret + `"}]}}`}
	sk, lc := mcpTestSocket(sink, newMcpSlots(mcpSlotCount, 20*time.Millisecond), true)
	req := McpRequest{ID: "r", Client: "https://claude.ai/x", Body: `{"jsonrpc":"2.0","id":7,"method":"tools/call","params":{"name":"x","arguments":{"q":"` + secret + `"}}}`}
	res := sk.serveMcp(context.Background(), req, req.head())
	sk.logMcp(context.Background(), req, req.head(), res, time.Millisecond, nil)
	if len(lc.named("cloud.mcp_request")) != 1 || strings.Contains(lc.text(), secret) {
		t.Fatalf("log leaks the body:\n%s", lc.text())
	}
}

// TestSocketMcpOffAndLimits covers the replies that the daemon builds.
func TestSocketMcpOffAndLimits(t *testing.T) {
	req := McpRequest{ID: "r", Body: `{"jsonrpc":"2.0","id":7,"method":"tools/call"}`}
	serve := func(sk *socket, f McpRequest) mcpResult { return sk.serveMcp(context.Background(), f, f.head()) }

	off, _ := mcpTestSocket(&mcpSink{}, newMcpSlots(mcpSlotCount, time.Hour), false)
	if r := serve(off, req); r.resp.Status != 200 || rpcErrorCode(t, r.resp) != mcpCodeOff || r.outcome != outcomeOff {
		t.Fatalf("off reply = %+v", r)
	}
	note := McpRequest{Body: `{"jsonrpc":"2.0","method":"notifications/initialized"}`}
	if r := serve(off, note); r.resp.Status != http.StatusAccepted || r.resp.Body != "" {
		t.Fatalf("off notification = %+v", r)
	}
	batch := McpRequest{Body: `[{"jsonrpc":"2.0","id":7,"method":"tools/call"}]`}
	if r := serve(off, batch); r.resp.Status != http.StatusAccepted || r.resp.Body != "" {
		t.Fatalf("off batch = %+v", r)
	}

	sink := &mcpSink{gate: make(chan struct{}), reply: strings.Repeat("x", mcpBodyCap+1)}
	sk, _ := mcpTestSocket(sink, newMcpSlots(mcpSlotCount, time.Hour), true)

	big := req
	big.Body = strings.Repeat(" ", mcpBodyCap+1)
	if r := serve(sk, big); r.resp.Status != http.StatusRequestEntityTooLarge || r.outcome != outcomeTooLarge {
		t.Fatalf("big request = %+v", r)
	}

	var wg sync.WaitGroup
	results := make(chan mcpResult, mcpSlotCount)
	for range mcpSlotCount {
		wg.Add(1)
		go func() { defer wg.Done(); results <- serve(sk, req) }()
	}
	waittest.Until(t, "slots full", func() bool { return sink.count() == mcpSlotCount })
	if r := serve(sk, req); rpcErrorCode(t, r.resp) != mcpCodeBusy || r.outcome != outcomeBusy || len(r.held) != mcpSlotCount {
		t.Fatalf("ninth reply = %+v", r)
	}
	close(sink.gate)
	wg.Wait()
	close(results)
	for r := range results {
		if r.resp.Status != http.StatusBadGateway || r.outcome != outcomeReplyTooLarge {
			t.Fatalf("oversized reply = %+v", r)
		}
	}
}

func mcpTestSocket(sink McpSink, slots *mcpSlots, on bool) (*socket, *logCapture) {
	lc := &logCapture{}
	svc := &Service{cfg: Settings{RemoteMCP: on}, mcp: sink, log: slog.New(lc)}
	return &socket{svc: svc, mcp: slots}, lc
}
