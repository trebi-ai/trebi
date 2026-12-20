package api_test

import (
	"bytes"
	"context"
	"io"
	"net/http"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/modelcontextprotocol/go-sdk/mcp"
	"github.com/trebi-ai/trebi/internal/api"
	"github.com/trebi-ai/trebi/internal/cloudlink"
	"github.com/trebi-ai/trebi/internal/waittest"
)

// remoteTransport sends each MCP client POST through ServeRemoteMCP, the
// way the cloud socket does. extra adds headers that a hostile client
// could send.
type remoteTransport struct {
	srv   *api.Server
	scope []string
	extra map[string]string
	// timeout gives each request its own deadline. The go-sdk client sends
	// subscriptions/listen under a background context.
	timeout time.Duration
	// onReply sees each reply with its method and duration.
	onReply func(method string, status int, body string, took time.Duration)
}

func (tr remoteTransport) RoundTrip(req *http.Request) (*http.Response, error) {
	if req.Method != http.MethodPost {
		return &http.Response{StatusCode: http.StatusMethodNotAllowed, Body: io.NopCloser(strings.NewReader("")), Header: http.Header{}, Request: req}, nil
	}
	body, err := io.ReadAll(req.Body)
	if err != nil {
		return nil, err
	}
	headers := map[string]string{}
	for k := range req.Header {
		headers[strings.ToLower(k)] = req.Header.Get(k)
	}
	for k, v := range tr.extra {
		headers[k] = v
	}
	ctx := req.Context()
	if tr.timeout > 0 {
		var cancel context.CancelFunc
		ctx, cancel = context.WithTimeout(ctx, tr.timeout)
		defer cancel()
	}
	start := time.Now()
	resp := tr.srv.ServeRemoteMCP(ctx, cloudlink.McpRequest{
		V: 1, Type: "mcp_request", ID: "t", Client: "https://claude.ai/oauth/claude-code-client-metadata",
		Scope: tr.scope, Headers: headers, Body: string(body),
	})
	if tr.onReply != nil {
		tr.onReply(headers["mcp-method"], resp.Status, resp.Body, time.Since(start))
	}
	h := http.Header{}
	for k, v := range resp.Headers {
		h.Set(k, v)
	}
	return &http.Response{StatusCode: resp.Status, Header: h, Body: io.NopCloser(bytes.NewReader([]byte(resp.Body))), Request: req}, nil
}

func remoteSession(t *testing.T, srv *api.Server, tr remoteTransport) *mcp.ClientSession {
	t.Helper()
	return remoteSessionWith(t, srv, tr, nil)
}

var fullScope = []string{"mcp:read", "mcp:write"}

// TestRemoteMCPListenEndsAtOnce: the tool list never changes, so
// subscriptions/listen must reply at once and must not hold a slot until
// the client cancels it.
func TestRemoteMCPListenEndsAtOnce(t *testing.T) {
	srv, _ := startTestServer(t)
	var mu sync.Mutex
	var methods []string
	var listenTook time.Duration
	var listenStatus int
	var listenBody string
	tr := remoteTransport{
		scope:   fullScope,
		timeout: waittest.D(10 * time.Second),
		onReply: func(method string, status int, body string, took time.Duration) {
			mu.Lock()
			defer mu.Unlock()
			methods = append(methods, method)
			if method == "subscriptions/listen" {
				listenTook, listenStatus, listenBody = took, status, body
			}
		},
	}
	opts := &mcp.ClientOptions{ToolListChangedHandler: func(context.Context, *mcp.ToolListChangedRequest) {}}
	remoteSessionWith(t, srv, tr, opts)

	mu.Lock()
	defer mu.Unlock()
	if listenStatus == 0 {
		t.Fatalf("the client sent no subscriptions/listen; methods: %v", methods)
	}
	if listenStatus != http.StatusOK {
		t.Fatalf("listen status = %d, body %s", listenStatus, listenBody)
	}
	if !strings.Contains(listenBody, "io.modelcontextprotocol/subscriptionId") {
		t.Fatalf("listen reply has no subscription id: %s", listenBody)
	}
	if listenTook > time.Second {
		t.Fatalf("listen took %v, want an at-once reply", listenTook)
	}
}

// TestRemoteMCPInitializeAndList: initialize and tools/list over the
// forwarded path return the full catalog.
func TestRemoteMCPInitializeAndList(t *testing.T) {
	srv, _ := startTestServer(t)
	cs := remoteSession(t, srv, remoteTransport{scope: fullScope})
	res, err := cs.ListTools(context.Background(), nil)
	if err != nil {
		t.Fatal(err)
	}
	if len(res.Tools) != 34 {
		t.Fatalf("tools = %d, want 34", len(res.Tools))
	}
}

// TestRemoteMCPToolCall: a read tool works with a read-only grant.
func TestRemoteMCPToolCall(t *testing.T) {
	srv, _ := startTestServer(t)
	cs := remoteSession(t, srv, remoteTransport{scope: []string{"mcp:read"}})
	res, text := mcpCall(t, cs, "system", "health", nil)
	mcpOK(t, "system.health", res, text)
}

// TestRemoteGateReadOnly: a read-only grant refuses a write with the
// message that the model shows, and still allows reads. The refusal proves
// that the remote actor reaches the /v1 mux through Dispatch.
func TestRemoteGateReadOnly(t *testing.T) {
	srv, _ := startTestServer(t)
	cs := remoteSession(t, srv, remoteTransport{scope: []string{"mcp:read"}})
	res, text := mcpCall(t, cs, "workspace", "create", map[string]any{"people": adminPeople("ops@example.com"), "path": t.TempDir(), "name": "ro", "create": true})
	if !res.IsError || !strings.Contains(text, "read only") {
		t.Fatalf("read-only create = %v %s", res.IsError, text)
	}
	res, text = mcpCall(t, cs, "workspace", "list", nil)
	mcpOK(t, "workspace.list", res, text)
}

// TestRemoteMCPHeaderAllowlist: run-token and actor headers from the
// client do not change who the caller is. A full grant still writes, and
// the forged token does not cause a 401.
func TestRemoteMCPHeaderAllowlist(t *testing.T) {
	srv, _ := startTestServer(t)
	cs := remoteSession(t, srv, remoteTransport{scope: fullScope, extra: map[string]string{
		"x-trebi-run-token": "forged", "x-trebi-actor": "human", "cookie": "a=b",
	}})
	res, text := mcpCall(t, cs, "workspace", "create", map[string]any{"people": adminPeople("ops@example.com"), "path": t.TempDir(), "name": "rw", "create": true})
	mcpOK(t, "workspace.create", res, text)
}

// TestRemoteGateDenyConfig: a full grant cannot change cloud.remote_mcp.
func TestRemoteGateDenyConfig(t *testing.T) {
	srv, _ := startTestServer(t)
	cs := remoteSession(t, srv, remoteTransport{scope: fullScope})
	res, text := mcpCall(t, cs, "config", "set", map[string]any{"key": "cloud.remote_mcp", "value": "false"})
	if !res.IsError || !strings.Contains(text, "remote connection cannot") {
		t.Fatalf("config set remote_mcp = %v %s", res.IsError, text)
	}
}

func remoteSessionWith(t *testing.T, srv *api.Server, tr remoteTransport, opts *mcp.ClientOptions) *mcp.ClientSession {
	t.Helper()
	tr.srv = srv
	cs, err := mcp.NewClient(&mcp.Implementation{Name: "remote-test", Version: "1"}, opts).Connect(
		context.Background(),
		&mcp.StreamableClientTransport{
			Endpoint:             "https://staging-mcp.trebi.ai",
			HTTPClient:           &http.Client{Transport: tr},
			DisableStandaloneSSE: true,
		}, nil)
	if err != nil {
		t.Fatalf("connect remote: %v", err)
	}
	t.Cleanup(func() { _ = cs.Close() })
	return cs
}
