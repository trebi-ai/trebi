package api

import (
	"context"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/trebi-ai/trebi/internal/assistant"
	"github.com/trebi-ai/trebi/internal/conversations"
	"github.com/trebi-ai/trebi/internal/runs"
	"github.com/trebi-ai/trebi/internal/storetest"
	"github.com/trebi-ai/trebi/internal/toolbed"
	"github.com/trebi-ai/trebi/internal/tools"
	"github.com/trebi-ai/trebi/internal/workspaces"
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

// TestRunUseNoterPatternsAreRoutes proves that the noter names each route
// that it counts with the pattern that a route file registers.
func TestRunUseNoterPatternsAreRoutes(t *testing.T) {
	t.Parallel()
	universe := mcpRouteUniverse(t)
	for pattern := range newRunUseNoter(nil, nil).ops {
		if !universe[pattern] {
			t.Errorf("the noter counts %q, which no route file registers", pattern)
		}
	}
}

// TestRunUseNoterCounts proves the rule of the count: a call of a run
// token adds one row with the connector and the operation of its path. A
// call with no run, a refused call, and a route that is not counted add none.
func TestRunUseNoterCounts(t *testing.T) {
	t.Parallel()
	st, err := storetest.OpenPath(filepath.Join(t.TempDir(), "trebi.db"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = st.Close() })
	svc := runs.New(st, nil, nil)
	run, err := svc.Create(t.Context(), runs.CreateOpts{WorkspaceID: "ws1", JobID: "demo", JobName: "demo", Harness: "claude"})
	if err != nil {
		t.Fatal(err)
	}
	mux := http.NewServeMux()
	status := http.StatusOK
	noter := newRunUseNoter(mux, svc)
	serve := func(w http.ResponseWriter, _ *http.Request) { w.WriteHeader(status) }
	for pattern := range noter.ops {
		mux.HandleFunc(pattern, serve)
	}
	mux.HandleFunc("POST /v1/connectors/{ref}/connect", serve)
	h := noter.wrap(mux)
	runActor := &tools.Actor{Kind: "agent", RunID: run.ID}
	assistant := &tools.Actor{Kind: "assistant", Name: "assistant"}

	// add is the row that the call adds: its part, kind, and name.
	counts := map[string]int{}
	for _, tc := range []struct {
		name, method, path string
		actor              *tools.Actor
		status             int
		add                string
	}{
		{"send with a run token", "POST", "/v1/connectors/chat/send", runActor, 200, "trebi:send connector chat"},
		{"send with no run", "POST", "/v1/connectors/chat/send", nil, 200, ""},
		{"send of the assistant", "POST", "/v1/connectors/chat/send", assistant, 200, ""},
		{"refused send", "POST", "/v1/connectors/chat/send", runActor, 403, ""},
		{"send while draining", "POST", "/v1/connectors/chat/send", runActor, 503, ""},
		{"held send", "POST", "/v1/connectors/chat/send", runActor, 202, "trebi:send connector chat"},
		{"a route that is not counted", "POST", "/v1/connectors/chat/connect", runActor, 200, ""},
		{"history", "GET", "/v1/connectors/chat/rooms/r1/messages", runActor, 200, "trebi:history connector chat"},
		{"thread", "POST", "/v1/connectors/chat/rooms/r1/threads", runActor, 201, "trebi:thread connector chat"},
		{"reaction", "POST", "/v1/connectors/chat/rooms/r1/messages/m1/reactions", runActor, 200, "trebi:react connector chat"},
		{"download", "POST", "/v1/connectors/chat/rooms/r1/messages/m1/download", runActor, 200, "trebi:download connector chat"},
		{"attachment download", "POST", "/v1/connectors/chat/rooms/r1/messages/m1/attachments/a1/download", runActor, 200, "trebi:download connector chat"},
		{"operation call", "POST", "/v1/connectors/shop/operations/notify/call", runActor, 200, "trebi:notify connector shop"},
		{"mcp call", "POST", "/v1/connectors/shop/mcp", runActor, 200, "trebi:mcp connector shop"},
		{"email send", "POST", "/v1/email/send", runActor, 200, "trebi:send connector email"},
	} {
		status = tc.status
		if tc.add != "" {
			counts[tc.add]++
		}
		ctx := context.Background()
		if tc.actor != nil {
			ctx = tools.WithActor(ctx, *tc.actor)
		}
		h.ServeHTTP(httptest.NewRecorder(), httptest.NewRequestWithContext(ctx, tc.method, tc.path, nil))
		got := map[string]int{}
		q, err := st.DB().Query(`SELECT part, kind, name, calls FROM run_resources WHERE run_id = ?`, run.ID)
		if err != nil {
			t.Fatal(err)
		}
		for q.Next() {
			var part, kind, name string
			var calls int
			if err := q.Scan(&part, &kind, &name, &calls); err != nil {
				t.Fatal(err)
			}
			got[part+" "+kind+" "+name] = calls
		}
		if err := q.Err(); err != nil {
			t.Fatal(err)
		}
		_ = q.Close()
		if fmt.Sprint(got) != fmt.Sprint(counts) {
			t.Fatalf("%s: rows %v, want %v", tc.name, got, counts)
		}
	}
}

func TestAppChatActor(t *testing.T) {
	t.Setenv("HOME", t.TempDir())
	t.Setenv("TREBI_HOME", t.TempDir())
	ctx := context.Background()
	st, err := storetest.OpenPath(filepath.Join(t.TempDir(), "trebi.db"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = st.Close() })
	root := t.TempDir()
	ws, err := workspaces.New(st).WithRoot(filepath.Dir(root)).Add(ctx, root, "home")
	if err != nil {
		t.Fatal(err)
	}
	s := &Server{st: st, conv: conversations.New(st), asstStore: assistant.NewStore(st)}
	session := func(channel, key, token string) string {
		t.Helper()
		conv, err := s.conv.Create(ctx, conversations.CreateOpts{Workspace: ws.ID, OriginChannel: channel, Key: key})
		if err != nil {
			t.Fatal(err)
		}
		if err := s.asstStore.Create(ctx, assistant.Record{ConversationID: conv.ID, WorkspaceID: ws.ID, Harness: "claude",
			Mode: assistant.ModeAsk, Status: assistant.StatusIdle, ActorTokenHash: runs.HashActorToken(token)}); err != nil {
			t.Fatal(err)
		}
		return conv.ID
	}
	session(conversations.ChannelApp, "app:art_1:tailnet:ana@home:cth_1", "app-token")
	drawer := session(conversations.ChannelUI, "drawer", "drawer-token")
	got, err := s.assistantActor(ctx, "app-token")
	if err != nil || got.Kind != tools.ActorAppChat || got.App != "art_1" || got.Viewer != "tailnet:ana@home" || got.WorkspaceID != ws.ID {
		t.Fatalf("%+v %v", got, err)
	}
	got, err = s.assistantActor(ctx, "drawer-token")
	if err != nil || got.Kind != "assistant" || got.Conversation != drawer || got.App != "" {
		t.Fatalf("%+v %v", got, err)
	}
}
