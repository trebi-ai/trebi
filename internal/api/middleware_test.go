package api

import (
	"bytes"
	"context"
	"errors"
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/trebi-ai/trebi/internal/request"
	"github.com/trebi-ai/trebi/internal/tools"
)

func TestDispatchActorHeaders(t *testing.T) {
	t.Parallel()
	s := &Server{}
	var got http.Header
	s.apiWrapped = http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		got = r.Header.Clone()
		w.WriteHeader(http.StatusOK)
	})
	ctx := tools.WithActor(context.Background(), tools.Actor{Name: "assistant", RunID: "01ABC"})
	_, _, err := s.Dispatch(ctx, request.HTTPRequest{Method: http.MethodGet, Path: "/v1/runs"})
	if err != nil {
		t.Fatal(err)
	}
	if got.Get(tools.HeaderActor) != "assistant" || got.Get(tools.HeaderRunID) != "01ABC" {
		t.Fatalf("headers %v", got)
	}
}

func TestAuditMiddlewareLogsActor(t *testing.T) {
	t.Parallel()
	var buf bytes.Buffer
	s := &Server{log: slog.New(slog.NewTextHandler(&buf, nil))}
	h := s.auditMiddleware(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.WriteHeader(http.StatusOK)
	}))
	req := httptest.NewRequest(http.MethodGet, "/v1/runs", nil)
	req.Header.Set(tools.HeaderActor, "assistant")
	req.Header.Set(tools.HeaderRunID, "01ABC")
	h.ServeHTTP(httptest.NewRecorder(), req)
	out := buf.String()
	if !strings.Contains(out, "actor=assistant") || !strings.Contains(out, "run_id=01ABC") {
		t.Fatalf("audit log: %s", out)
	}
}

func TestAuditMiddlewareLogsMCPFailure(t *testing.T) {
	t.Parallel()
	rpcErr := `{"error":{"code":-32602,"message":"missing or invalid _meta field"}}`
	tests := []struct {
		name    string
		path    string
		header  map[string]string
		body    string
		status  int
		ctype   string
		reply   string
		want    []string
		wantNot []string
	}{
		{
			name: "header method", path: "/mcp", header: map[string]string{"Mcp-Method": "tools/list"},
			status: 400, ctype: "application/json", reply: rpcErr,
			want: []string{"level=INFO", "mcp_method=tools/list", "mcp_code=-32602", `mcp_error="missing or invalid _meta field"`},
		},
		{
			name: "body method", path: "/mcp", body: `{"jsonrpc":"2.0","id":1,"method":"initialize"}`,
			status: 400, ctype: "application/json", reply: rpcErr,
			want: []string{"level=INFO", "mcp_method=initialize", "mcp_code=-32602"},
		},
		{
			name: "text reply", path: "/mcp", status: 400, ctype: "text/plain; charset=utf-8",
			reply:   "bad session\nsecond line\n",
			want:    []string{"level=INFO", `mcp_error="bad session"`, "mcp_code=0"},
			wantNot: []string{"second line"},
		},
		{
			name: "success", path: "/mcp", body: `{"method":"tools/list"}`, status: 200,
			ctype: "application/json", reply: `{"result":{}}`,
			want: []string{"level=DEBUG"}, wantNot: []string{"mcp_"},
		},
		{
			name: "other route", path: "/v1/runs", status: 400, ctype: "application/json", reply: rpcErr,
			want: []string{"level=INFO"}, wantNot: []string{"mcp_"},
		},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			var buf bytes.Buffer
			s := &Server{log: slog.New(slog.NewTextHandler(&buf, &slog.HandlerOptions{Level: slog.LevelDebug}))}
			h := s.auditMiddleware(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				_, _ = io.Copy(io.Discard, r.Body)
				w.Header().Set("Content-Type", tc.ctype)
				w.WriteHeader(tc.status)
				_, _ = w.Write([]byte(tc.reply))
			}))
			req := httptest.NewRequest(http.MethodPost, tc.path, strings.NewReader(tc.body))
			for k, v := range tc.header {
				req.Header.Set(k, v)
			}
			h.ServeHTTP(httptest.NewRecorder(), req)
			out := buf.String()
			for _, w := range tc.want {
				if !strings.Contains(out, w) {
					t.Errorf("log lacks %q: %s", w, out)
				}
			}
			for _, w := range tc.wantNot {
				if strings.Contains(out, w) {
					t.Errorf("log has %q: %s", w, out)
				}
			}
		})
	}
}

func TestAuditMiddlewareKeepsMaxBytesError(t *testing.T) {
	t.Parallel()
	s := &Server{log: slog.New(slog.NewTextHandler(io.Discard, nil))}
	var readErr error
	h := s.auditMiddleware(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		_, readErr = io.ReadAll(http.MaxBytesReader(w, r.Body, 8))
		w.WriteHeader(http.StatusRequestEntityTooLarge)
	}))
	req := httptest.NewRequest(http.MethodPost, "/mcp", strings.NewReader(strings.Repeat("x", 64)))
	h.ServeHTTP(httptest.NewRecorder(), req)
	var mbe *http.MaxBytesError
	if !errors.As(readErr, &mbe) {
		t.Fatalf("read error %v is not *http.MaxBytesError", readErr)
	}
}

// TestGuardHandoffKeyActors: the assistant, a remote client, and a person
// can change team.handoff. A run actor cannot.
func TestGuardHandoffKeyActors(t *testing.T) {
	t.Parallel()
	on := true
	tests := []struct {
		name  string
		actor *tools.Actor
		want  bool
	}{
		{"person", nil, true},
		{"assistant", &tools.Actor{Kind: "assistant"}, true},
		{"remote", &tools.Actor{Kind: tools.ActorRemote}, true},
		{"mobile", &tools.Actor{Kind: tools.ActorMobile}, true},
		{"agent", &tools.Actor{Kind: "agent"}, false},
		{"job", &tools.Actor{Kind: "job"}, false},
	}
	for _, tc := range tests {
		r := httptest.NewRequest(http.MethodPatch, "/v1/jobs/x", nil)
		if tc.actor != nil {
			r = r.WithContext(tools.WithActor(r.Context(), *tc.actor))
		}
		w := httptest.NewRecorder()
		if got := (&Server{}).guardHandoffKey(w, r, "", &on, true); got != tc.want || (!got && w.Code != http.StatusForbidden) {
			t.Errorf("%s: got %v code %d", tc.name, got, w.Code)
		}
	}
}

// TestGuardContactsKeyActors: the assistant, a remote client, and a person
// can change contacts. A run actor cannot, except for the same list.
func TestGuardContactsKeyActors(t *testing.T) {
	t.Parallel()
	tests := []struct {
		name  string
		actor *tools.Actor
		want  bool
	}{
		{"person", nil, true},
		{"assistant", &tools.Actor{Kind: "assistant"}, true},
		{"remote", &tools.Actor{Kind: tools.ActorRemote}, true},
		{"mobile", &tools.Actor{Kind: tools.ActorMobile}, true},
		{"agent", &tools.Actor{Kind: "agent"}, false},
		{"job", &tools.Actor{Kind: "job"}, false},
	}
	for _, tc := range tests {
		r := httptest.NewRequest(http.MethodPatch, "/v1/jobs/x", nil)
		if tc.actor != nil {
			r = r.WithContext(tools.WithActor(r.Context(), *tc.actor))
		}
		w := httptest.NewRecorder()
		if got := (&Server{}).guardContactsKey(w, r, "", []string{"a@b.co"}, true); got != tc.want || (!got && w.Code != http.StatusForbidden) {
			t.Errorf("%s: got %v code %d", tc.name, got, w.Code)
		}
		// A request that leaves the key alone always passes.
		if got := (&Server{}).guardContactsKey(httptest.NewRecorder(), r, "", nil, false); !got {
			t.Errorf("%s: an untouched key was refused", tc.name)
		}
	}
}
