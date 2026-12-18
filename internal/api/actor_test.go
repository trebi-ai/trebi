package api

import (
	"context"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/trebi-ai/trebi/internal/storetest"
	"github.com/trebi-ai/trebi/internal/toolbed"
	"github.com/trebi-ai/trebi/internal/tools"
)

func TestMCPClientAddLocality(t *testing.T) {
	dir := t.TempDir()
	st, err := storetest.OpenPath(filepath.Join(dir, "trebi.db"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = st.Close() })
	t.Setenv("HOME", filepath.Join(dir, "home"))
	t.Setenv("TREBI_HOME", filepath.Join(dir, "trebi"))
	// A temporary home holds no app, so a call that passes the gate ends in 404.
	s := &Server{st: st, exe: "/usr/local/bin/trebi", toolbed: toolbed.New(st, toolbed.Options{
		Home: filepath.Join(dir, "toolbed"), Path: os.Getenv("PATH"),
	})}
	mux := http.NewServeMux()
	s.routeMCPClients(mux)
	h := s.actorMiddleware(newRemoteGate(mux).wrap(mux))

	for _, tc := range []struct {
		name       string
		remoteAddr string
		xff        string
		actor      *tools.Actor
		marked     bool
		want       int
		code       string
	}{
		{"loopback, no actor", "127.0.0.1:5000", "", nil, false, 404, "not_found"},
		{"loopback ipv6", "[::1]:5000", "", nil, false, 404, "not_found"},
		{"forwarded", "127.0.0.1:5000", "203.0.113.9", nil, false, 403, "forbidden"},
		{"other machine", "203.0.113.9:5000", "", nil, false, 403, "forbidden"},
		{"run", "127.0.0.1:5000", "", &tools.Actor{Kind: "agent", RunID: "r1"}, false, 403, "forbidden"},
		{"phone", "127.0.0.1:5000", "", &tools.Actor{Kind: tools.ActorMobile, Scopes: []string{"full"}}, false, 403, "remote_denied"},
		{"remote client", "", "", &tools.Actor{Kind: tools.ActorRemote, Scopes: []string{"mcp:read", "mcp:write"}}, false, 403, "remote_denied"},
		{"assistant, loopback mark", "", "", &tools.Actor{Kind: "assistant"}, true, 404, "not_found"},
		{"person, loopback mark", "", "", nil, true, 404, "not_found"},
		{"assistant, no mark", "", "", &tools.Actor{Kind: "assistant"}, false, 403, "forbidden"},
		{"in-process, no mark", "", "", nil, false, 403, "forbidden"},
		{"run, loopback mark", "", "", &tools.Actor{Kind: "agent", RunID: "r1"}, true, 403, "forbidden"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			ctx := context.Background()
			if tc.marked {
				ctx = withLocalSocket(ctx)
			}
			if tc.actor != nil {
				ctx = tools.WithActor(ctx, *tc.actor)
			}
			req := httptest.NewRequestWithContext(ctx, "POST", "/v1/mcp/clients/claude-desktop/add", strings.NewReader("{}"))
			req.RemoteAddr = tc.remoteAddr
			if tc.xff != "" {
				req.Header.Set("X-Forwarded-For", tc.xff)
			}
			rec := httptest.NewRecorder()
			h.ServeHTTP(rec, req)
			if rec.Code != tc.want || !strings.Contains(rec.Body.String(), `"`+tc.code+`"`) {
				t.Fatalf("got %d %s, want %d %s", rec.Code, rec.Body.String(), tc.want, tc.code)
			}
		})
	}
}
