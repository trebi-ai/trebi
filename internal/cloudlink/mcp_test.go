package cloudlink

import (
	"context"
	"encoding/json"
	"errors"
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

// TestSocketNoSinkNoCaps: the setting without a sink advertises nothing.
func TestSocketNoSinkNoCaps(t *testing.T) {
	svc := &Service{cfg: Settings{RemoteMCP: true}}
	if svc.remoteMCP() {
		t.Fatal("remoteMCP true without a sink")
	}
	svc.mcp = &mcpSink{}
	if !svc.remoteMCP() {
		t.Fatal("remoteMCP false with a sink and the setting on")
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

func (r logRecord) get(key string) string { return fmt.Sprint(r.attrs[key]) }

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

func TestMcpSlotsTakeGive(t *testing.T) {
	t.Parallel()
	m := newMcpSlots(2, time.Hour)
	now := time.Now()
	a, n, ok := m.take(mcpHold{method: "tools/call", client: "a", started: now.Add(-5 * time.Second)})
	if !ok || n != 1 {
		t.Fatalf("first take = %d %v", n, ok)
	}
	if _, n, ok = m.take(mcpHold{method: "subscriptions/listen", client: "b", started: now.Add(-10 * time.Second)}); !ok || n != 2 {
		t.Fatalf("second take = %d %v", n, ok)
	}
	if _, n, ok = m.take(mcpHold{}); ok || n != 2 {
		t.Fatalf("third take = %d %v, want full", n, ok)
	}
	inUse, held := m.snapshot(now)
	if inUse != 2 || len(held) != 2 || held[0].Method != "subscriptions/listen" || held[0].AgeMS != 10000 || held[1].Method != "tools/call" || held[1].AgeMS != 5000 {
		t.Fatalf("snapshot = %d %+v", inUse, held)
	}
	m.give(a)
	if _, n, ok = m.take(mcpHold{}); !ok || n != 2 {
		t.Fatalf("take after give = %d %v", n, ok)
	}
	var nilSlots *mcpSlots
	if inUse, held := nilSlots.snapshot(now); inUse != 0 || held != nil {
		t.Fatalf("nil snapshot = %d %v", inUse, held)
	}
}

func TestRPCHead(t *testing.T) {
	t.Parallel()
	long := strings.Repeat("m", 100)
	for _, tc := range []struct {
		name, body, id, method string
		batch                  bool
	}{
		{"object", `{"jsonrpc":"2.0","id":7,"method":"tools/call","params":{"x":1}}`, "7", "tools/call", false},
		{"batch", `[{"jsonrpc":"2.0","id":"a","method":"ping"},{"id":2,"method":"x"}]`, `"a"`, "ping", true},
		{"notification", `{"jsonrpc":"2.0","method":"notifications/initialized"}`, "", "notifications/initialized", false},
		{"string id", `{"id":"abc","method":"ping"}`, `"abc"`, "ping", false},
		{"long method", `{"id":1,"method":"` + long + `"}`, "1", long[:mcpMethodCap], false},
		{"not json", `hello`, "", "", false},
		{"empty batch", `[]`, "", "", false},
	} {
		h := McpRequest{Body: tc.body}.head()
		if string(h.id) != tc.id || h.method != tc.method || h.batch != tc.batch {
			t.Errorf("%s: head = {%s %q %v}", tc.name, h.id, h.method, h.batch)
		}
	}
}

func TestRPCErrorOf(t *testing.T) {
	t.Parallel()
	const js, sse = "application/json", "text/event-stream"
	errBody := `{"jsonrpc":"2.0","id":1,"error":{"code":-32004,"message":"busy"}}`
	for _, tc := range []struct {
		name, ct, body string
		code           int
		msg            string
		ok             bool
	}{
		{"json error", js, errBody, -32004, "busy", true},
		{"sse last data line", sse, "event: message\ndata: {\"result\":{}}\n\nevent: message\ndata: " + errBody + "\n\n", -32004, "busy", true},
		{"sse success last", sse, "data: " + errBody + "\ndata: {\"result\":{}}\n", 0, "", false},
		{"success", js, `{"jsonrpc":"2.0","id":1,"result":{"tools":[]}}`, 0, "", false},
		{"not json", js, "oops", 0, "", false},
		{"error without code", js, `{"error":{"message":"x"}}`, 0, "", false},
		{"too large", js, `{"error":{"code":-1,"message":"` + strings.Repeat("x", mcpErrBodyCap) + `"}}`, 0, "", false},
		{"long message cut", js, `{"error":{"code":-1,"message":"` + strings.Repeat("é", 300) + `"}}`, -1, strings.Repeat("é", mcpErrMsgCap), true},
	} {
		code, msg, ok := RPCErrorOf(tc.ct, tc.body)
		if code != tc.code || msg != tc.msg || ok != tc.ok {
			t.Errorf("%s: got (%d, %q, %v)", tc.name, code, msg, ok)
		}
	}
}

// TestSocketMcpBusyLogsHolders: the ninth request gets one warning that
// names the eight holders.
func TestSocketMcpBusyLogsHolders(t *testing.T) {
	sink := &mcpSink{gate: make(chan struct{}), reply: `{}`}
	sk, lc := mcpTestSocket(sink, newMcpSlots(mcpSlotCount, time.Hour), true)
	var wg sync.WaitGroup
	for i := range mcpSlotCount {
		wg.Add(1)
		go func() {
			defer wg.Done()
			sk.serveMcp(context.Background(), mcpTestCall(i, "subscriptions/listen"), mcpTestCall(i, "subscriptions/listen").head())
		}()
	}
	waittest.Until(t, "slots full", func() bool { return sink.count() == mcpSlotCount })
	req := mcpTestCall(99, "tools/call")
	res := sk.serveMcp(context.Background(), req, req.head())
	sk.logMcp(context.Background(), req, req.head(), res, time.Millisecond, nil)
	close(sink.gate)
	wg.Wait()

	recs := lc.named("cloud.mcp_request")
	if len(recs) != 1 {
		t.Fatalf("records = %d\n%s", len(recs), lc.text())
	}
	r := recs[0]
	if r.level != slog.LevelWarn || r.get("outcome") != "busy" || r.get("rpc_code") != "-32004" || r.get("slots_in_use") != "8" {
		t.Fatalf("record = %+v", r)
	}
	if n := strings.Count(r.attrs["held"].(string), "subscriptions/listen claude.ai"); n != mcpSlotCount {
		t.Fatalf("held = %q", r.attrs["held"])
	}
}

// TestSocketMcpOutcomeLevels: each outcome logs at its level.
func TestSocketMcpOutcomeLevels(t *testing.T) {
	huge := strings.Repeat(" ", mcpBodyCap+1)
	for _, tc := range []struct {
		name    string
		on      bool
		reply   string
		req     func(McpRequest) McpRequest
		ctx     func() (context.Context, context.CancelFunc)
		gate    bool
		writeEr error
		level   slog.Level
		outcome string
		rpcCode string
		hasErr  bool
	}{
		{name: "ok", on: true, reply: `{"jsonrpc":"2.0","id":7,"result":{}}`, level: slog.LevelDebug, outcome: "ok", rpcCode: "<nil>"},
		{name: "rpc error", on: true, reply: `{"jsonrpc":"2.0","id":7,"error":{"code":-32601,"message":"no"}}`, level: slog.LevelInfo, outcome: "rpc_error", rpcCode: "-32601"},
		{name: "off", on: false, level: slog.LevelInfo, outcome: "off", rpcCode: "-32002"},
		{name: "timeout", on: true, gate: true, level: slog.LevelWarn, outcome: "timeout", rpcCode: "-32003",
			ctx: func() (context.Context, context.CancelFunc) {
				return context.WithTimeout(context.Background(), 10*time.Millisecond)
			}},
		{name: "too large", on: true, req: func(r McpRequest) McpRequest { r.Body += huge; return r }, level: slog.LevelWarn, outcome: "too_large", rpcCode: "-32004"},
		{name: "reply too large", on: true, reply: strings.Repeat("x", mcpBodyCap+1), level: slog.LevelWarn, outcome: "reply_too_large", rpcCode: "-32004"},
		{name: "write error", on: true, reply: `{}`, writeEr: errors.New("socket closed"), level: slog.LevelWarn, outcome: "ok", rpcCode: "<nil>", hasErr: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			sink := &mcpSink{reply: tc.reply}
			if tc.gate {
				sink.gate = make(chan struct{})
				defer close(sink.gate)
			}
			sk, lc := mcpTestSocket(sink, newMcpSlots(mcpSlotCount, time.Hour), tc.on)
			req := mcpTestCall(7, "tools/call")
			if tc.req != nil {
				req = tc.req(req)
			}
			ctx, cancel := context.Background(), func() {}
			if tc.ctx != nil {
				ctx, cancel = tc.ctx()
			}
			defer cancel()
			res := sk.serveMcp(ctx, req, req.head())
			sk.logMcp(ctx, req, req.head(), res, time.Millisecond, tc.writeEr)
			recs := lc.named("cloud.mcp_request")
			if len(recs) != 1 {
				t.Fatalf("records = %d\n%s", len(recs), lc.text())
			}
			r := recs[0]
			if r.level != tc.level || r.get("outcome") != tc.outcome || r.get("rpc_code") != tc.rpcCode {
				t.Fatalf("record = %+v", r)
			}
			if _, has := r.attrs["err"]; has != tc.hasErr {
				t.Fatalf("err attr = %v", r.attrs["err"])
			}
		})
	}
}

// TestSocketMcpHeldWarn: a request that waits past the limit warns once.
func TestSocketMcpHeldWarn(t *testing.T) {
	sink := &mcpSink{gate: make(chan struct{}), reply: `{}`}
	sk, lc := mcpTestSocket(sink, newMcpSlots(mcpSlotCount, 20*time.Millisecond), true)
	req := mcpTestCall(1, "tools/call")
	done := make(chan struct{})
	go func() { defer close(done); sk.serveMcp(context.Background(), req, req.head()) }()
	waittest.Until(t, "held warning", func() bool { return len(lc.named("cloud.mcp_held")) == 1 })
	close(sink.gate)
	<-done
	recs := lc.named("cloud.mcp_held")
	if len(recs) != 1 || recs[0].level != slog.LevelWarn || recs[0].attrs["method"] != "tools/call" || recs[0].attrs["client"] != "claude.ai" {
		t.Fatalf("records = %+v", recs)
	}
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

func mcpTestCall(id int, method string) McpRequest {
	return McpRequest{ID: fmt.Sprintf("r%d", id), Client: "https://claude.ai/x", Body: fmt.Sprintf(`{"jsonrpc":"2.0","id":%d,"method":%q}`, id, method)}
}

func mcpTestSocket(sink McpSink, slots *mcpSlots, on bool) (*socket, *logCapture) {
	lc := &logCapture{}
	svc := &Service{cfg: Settings{RemoteMCP: on}, mcp: sink, log: slog.New(lc)}
	return &socket{svc: svc, mcp: slots}, lc
}
