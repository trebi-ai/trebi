package api

import (
	"context"
	"errors"
	"net/http"
	"strings"

	"github.com/trebi-ai/trebi/internal/apps"
	"github.com/trebi-ai/trebi/internal/conversations"
	"github.com/trebi-ai/trebi/internal/email"
	"github.com/trebi-ai/trebi/internal/runs"
	"github.com/trebi-ai/trebi/internal/tools"
)

// actorMiddleware resolves X-Trebi-Run-Token into tools.WithActor. A run
// token resolves first; an assistant session token resolves next. A bad or
// dead token is 401; no header is a human call and remains unscoped.
func (s *Server) actorMiddleware(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		// The mark only turns on. A Dispatch re-entry has no socket and keeps
		// the mark of the outer /mcp request.
		if localCaller(r) {
			r = r.WithContext(withLocalSocket(r.Context()))
		}
		token := r.Header.Get(tools.HeaderRunToken)
		if token == "" {
			next.ServeHTTP(w, r)
			return
		}
		actor, err := s.runs.ActorForToken(r.Context(), token)
		if err != nil {
			actor, err = s.assistantActor(r.Context(), token)
			if err != nil {
				s.log.Warn("api.run_token_rejected", "method", r.Method, "path", r.URL.Path)
				writeErr(w, http.StatusUnauthorized, "unauthorized", "invalid run token")
				return
			}
		}
		actor.Token = token
		next.ServeHTTP(w, r.WithContext(tools.WithActor(r.Context(), actor)))
	})
}

type localSocketKey struct{}

// withLocalSocket marks a context that began on a loopback connection.
func withLocalSocket(ctx context.Context) context.Context {
	return context.WithValue(ctx, localSocketKey{}, true)
}

func fromLocalSocket(ctx context.Context) bool {
	v, _ := ctx.Value(localSocketKey{}).(bool)
	return v
}

// onThisMachine reports whether a person or the assistant on this machine
// makes the call. A run, a phone, a remote client, and a share never pass.
// A forwarded call (X-Forwarded-For) and an in-process call with no loopback
// origin never pass either.
func onThisMachine(r *http.Request) bool {
	if a, ok := tools.ActorFrom(r.Context()); ok && a.Kind != "assistant" {
		return false
	}
	return localCaller(r) || fromLocalSocket(r.Context())
}

// appChatGate keeps an app chat on the tools of its app, and a run out of the
// chats of the apps.
func (s *Server) appChatGate(mux *http.ServeMux, next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		a, ok := tools.ActorFrom(r.Context())
		if ok && a.Kind == tools.ActorAppChat && (r.Method != http.MethodPost || r.URL.Path != "/v1/apps/"+a.App+"/mcp") {
			writeForbidden(w, "an app chat can use only the tools of its app")
			return
		}
		if ok && a.RunID != "" && a.Kind != "assistant" && s.conv != nil {
			if _, pattern := mux.Handler(r); strings.Contains(pattern, " /v1/conversations/{id}") {
				c, err := s.conv.Get(r.Context(), runUseSegment(r.URL.Path, "conversations"))
				if err == nil && c.OriginChannel == conversations.ChannelApp {
					writeErr(w, http.StatusNotFound, "not_found", "conversation not found")
					return
				}
			}
		}
		next.ServeHTTP(w, r)
	})
}

// assistantActor resolves one live session token of the assistant or of an
// app chat (plan D.8). A closed or errored session has no live token.
func (s *Server) assistantActor(ctx context.Context, token string) (tools.Actor, error) {
	if s.asstStore == nil {
		return tools.Actor{}, errors.New("invalid run token")
	}
	rec, err := s.asstStore.ByTokenHash(ctx, runs.HashActorToken(token))
	if err != nil {
		return tools.Actor{}, err
	}
	if s.conv != nil {
		conv, err := s.conv.Get(ctx, rec.ConversationID)
		if err != nil {
			return tools.Actor{}, err
		}
		if conv.OriginChannel == conversations.ChannelApp {
			app, viewer, _, ok := apps.ParseThreadKey(conv.Key)
			if !ok {
				return tools.Actor{}, errors.New("invalid run token")
			}
			return tools.Actor{Kind: tools.ActorAppChat, WorkspaceID: conv.Workspace, Conversation: conv.ID, App: app, Viewer: viewer, Name: "app chat"}, nil
		}
	}
	return tools.Actor{
		Kind:         "assistant",
		WorkspaceID:  rec.WorkspaceID,
		Conversation: rec.ConversationID,
		Name:         "assistant",
	}, nil
}

// runUseNoter counts the calls that a run sends through Trebi, such as a
// channel send or an email. It sits inside the actor middleware, so the
// run token is on the context.
type runUseNoter struct {
	mux  *http.ServeMux
	runs *runs.Service
	ops  map[string]string // route pattern → operation name
}

// runUsePathOp marks the route of an operation call: the operation is the
// {op} segment of the path. runUseEmailSend is the one route with no {ref}.
const (
	runUsePathOp    = "{op}"
	runUseEmailSend = "POST /v1/email/send"
)

func newRunUseNoter(mux *http.ServeMux, rs *runs.Service) *runUseNoter {
	return &runUseNoter{mux: mux, runs: rs, ops: map[string]string{
		"POST /v1/connectors/{ref}/send": "send",
		runUseEmailSend:                  "send",

		"GET /v1/connectors/{ref}/rooms/{room}/messages":                      "history",
		"POST /v1/connectors/{ref}/rooms/{room}/threads":                      "thread",
		"POST /v1/connectors/{ref}/rooms/{room}/messages/{message}/reactions": "react",

		"POST /v1/connectors/{ref}/rooms/{room}/messages/{message}/download":                          "download",
		"POST /v1/connectors/{ref}/rooms/{room}/messages/{message}/attachments/{attachment}/download": "download",

		"POST /v1/connectors/{ref}/operations/{op}/call": runUsePathOp,
		"POST /v1/connectors/{ref}/mcp":                  "mcp",
	}}
}

// wrap counts one call of a run token to a route of ops, when the call
// succeeds (a status below 400). The connector is the {ref} of the path.
func (n *runUseNoter) wrap(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		a, ok := tools.ActorFrom(r.Context())
		if !ok || a.RunID == "" {
			next.ServeHTTP(w, r)
			return
		}
		_, pattern := n.mux.Handler(r)
		op := n.ops[pattern]
		if op == "" {
			next.ServeHTTP(w, r)
			return
		}
		ref := runUseSegment(r.URL.Path, "connectors")
		if pattern == runUseEmailSend {
			ref = email.Instance
		}
		if op == runUsePathOp {
			op = runUseSegment(r.URL.Path, "operations")
		}
		// The count must not fail when the client is gone: the context of
		// the request ends with the call.
		ctx := context.WithoutCancel(r.Context())
		rw := &statusWriter{ResponseWriter: w, code: http.StatusOK}
		next.ServeHTTP(rw, r)
		if rw.code < http.StatusBadRequest {
			n.runs.NoteThroughTrebi(ctx, a.RunID, ref, op)
		}
	})
}

// runUseSegment gives the path segment after name. The noter reads it
// before the mux matches, so the path values of the request are not set.
func runUseSegment(path, name string) string {
	_, rest, ok := strings.Cut(path, "/"+name+"/")
	if !ok {
		return ""
	}
	seg, _, _ := strings.Cut(rest, "/")
	return seg
}
