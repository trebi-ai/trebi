package api

import (
	"context"
	"encoding/json"
	"net/http"
	"net/url"
	"slices"
	"strings"

	"github.com/trebi-ai/trebi/internal/alerts"
	"github.com/trebi-ai/trebi/internal/audience"
	"github.com/trebi-ai/trebi/internal/conversations"
	"github.com/trebi-ai/trebi/internal/store"
)

// memberRoutes are the only routes that the phone of a member can use. A member
// uses the machine and does not configure it, so each other route is refused,
// also a new one. The person view filters what these routes give.
//
//nolint:gochecknoglobals // a fixed table, never mutated
var memberRoutes = map[string]bool{
	// reads
	"GET /v1/system/health":                                       true,
	"GET /v1/system/overview":                                     true,
	"GET /v1/system/connection":                                   true,
	"GET /v1/cloud/status":                                        true,
	"GET /v1/stream":                                              true,
	"GET /v1/workspaces":                                          true,
	"GET /v1/workspaces/{id}":                                     true,
	"GET /v1/workspaces/{id}/uploads/{uid}":                       true,
	"GET /v1/workspaces/{id}/agents":                              true,
	"GET /v1/workspaces/{id}/agents/{name}":                       true,
	"GET /v1/workspaces/{id}/agents/{name}/conversations":         true,
	"GET /v1/agents":                                              true,
	"GET /v1/jobs":                                                true,
	"GET /v1/conversations":                                       true,
	"GET /v1/conversations/{id}":                                  true,
	"GET /v1/conversations/{id}/messages":                         true,
	"GET /v1/conversations/{id}/messages/{message}/media/{media}": true,
	"GET /v1/conversations/{id}/events":                           true,
	"GET /v1/speech":                                              true,
	"GET /v1/conversations/{id}/view/stream":                      true,
	"GET /v1/conversations/{id}/outbox":                           true,
	"GET /v1/inbox":                                               true,
	"GET /v1/inbox/{id}":                                          true,
	"GET /v1/requests":                                            true,
	"GET /v1/requests/{id}":                                       true,
	"GET /v1/requests/{id}/forms/{idx}/report":                    true,
	"GET /v1/approvals":                                           true,
	"GET /v1/questions/{id}":                                      true,
	"GET /v1/apps":                                                true,
	"GET /v1/apps/{id}":                                           true,
	"GET /v1/apps/{id}/operations":                                true,
	"GET /v1/apps/{id}/operations/{op}":                           true,
	"GET /v1/apps/{id}/reminders":                                 true,
	"GET /v1/apps/{id}/files/{path...}":                           true,
	"GET /v1/apps/{id}/records":                                   true,
	"GET /v1/apps/{id}/records/{type}":                            true,
	"GET /v1/apps/{id}/records/{type}/aggregate":                  true,
	"GET /v1/apps/{id}/records/{type}/export":                     true,
	"GET /v1/apps/{id}/records/{type}/{rid}":                      true,
	"GET /v1/artifacts":                                           true,
	"GET /v1/artifacts/{id}":                                      true,
	"GET /v1/artifacts/{id}/versions":                             true,
	"GET /v1/artifacts/{id}/versions/{n}":                         true,
	"GET /v1/artifacts/{id}/versions/{n}/content":                 true,
	"GET /v1/artifacts/{id}/versions/{n}/files":                   true,
	"GET /v1/artifacts/{id}/versions/{n}/files/{path...}":         true,
	"GET /v1/artifacts/{id}/comments":                             true,
	"GET /v1/artifacts/{id}/datasets":                             true,
	"GET /v1/artifacts/{id}/datasets/{name}":                      true,
	"GET /v1/artifacts/{id}/datasets/{name}/rows":                 true,
	"GET /v1/artifacts/{id}/datasets/{name}/versions":             true,
	"GET /v1/artifacts/{id}/share":                                true,
	"GET /v1/runs/{id}/artifacts":                                 true,
	"GET /v1/runs/{id}/activity":                                  true,
	"GET /v1/notices":                                             true,
	"GET /v1/notify/settings":                                     true,
	contentLinkRoute:                                              true,

	// chats with agents
	"POST /v1/conversations":                   true,
	"PATCH /v1/conversations/{id}":             true,
	"DELETE /v1/conversations/{id}":            true,
	"POST /v1/conversations/{id}/messages":     true,
	"POST /v1/conversations/{id}/interrupt":    true,
	"POST /v1/conversations/{id}/read-now":     true,
	"GET /v1/conversations/{id}/activity":      true,
	"POST /v1/conversations/{id}/view":         true,
	"POST /v1/conversations/{id}/view/results": true,
	"POST /v1/speech/transcriptions":           true,
	"POST /v1/workspaces/{id}/uploads":         true,

	// reactions in chats
	"PUT /v1/conversations/{id}/messages/{message}/reaction":    true,
	"DELETE /v1/conversations/{id}/messages/{message}/reaction": true,
	// answers and the inbox
	"POST /v1/requests/{id}/answer":  true,
	"POST /v1/requests/{id}/dismiss": true,
	"POST /v1/questions/{id}/answer": true,
	"POST /v1/runs/{id}/approve":     true,
	"POST /v1/inbox/apply":           true,
	// the handler lets a member change only the own notify settings
	"PATCH /v1/workspaces/{id}/people/{name}":      true,
	"PATCH /v1/notify/settings":                    true,
	"PUT /v1/workspaces/{id}/agents/{name}/notify": true,
	// the use of the own device
	presenceRoute: true,
	// use of apps
	"POST /v1/apps/{id}/operations/{op}/call":   true,
	"POST /v1/apps/{id}/files":                  true,
	"POST /v1/apps/{id}/records/{type}":         true,
	"PATCH /v1/apps/{id}/records/{type}/{rid}":  true,
	"DELETE /v1/apps/{id}/records/{type}/{rid}": true,
	// the own sign-in in a browser; the handler limits a member to the own name
	"GET /v1/people/{name}/sign-in":          true,
	"PUT /v1/people/{name}/password":         true,
	"DELETE /v1/people/{name}/browsers":      true,
	"DELETE /v1/people/{name}/browsers/{id}": true,
	// the health log of the phone
	phoneLogRoute: true,
}

const (
	memberMessage    = "Only an admin can do this."
	assistantMessage = "Only an admin can chat with the assistant from a phone. Start a chat with an agent."
)

type phoneViewKey struct{}

// memberGate refuses the phone of a member on each route that is not in
// memberRoutes. It puts the view of the person on the request.
func (s *Server) memberGate(mux *http.ServeMux, next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if _, ok := personOf(r); !ok || r.Method == http.MethodOptions ||
			(!strings.HasPrefix(r.URL.Path, "/v1/") && r.URL.Path != "/mcp") {
			next.ServeHTTP(w, r)
			return
		}
		v, ok := s.viewFor(w, r)
		if !ok {
			return
		}
		r = r.WithContext(context.WithValue(r.Context(), phoneViewKey{}, v))
		_, pattern := mux.Handler(r)
		ws, path := r.URL.Query().Get("workspace"), strings.Contains(pattern, " /v1/workspaces/{id}")
		if path {
			ws = runUseSegment(r.URL.Path, "workspaces")
		}
		ws = s.workspaceID(r.Context(), ws)
		if v.memberIn(ws) && (!memberRoutes[pattern] || (path && !slices.Contains(v.listed, ws))) {
			writeForbidden(w, memberMessage)
			return
		}
		next.ServeHTTP(w, r)
	})
}

// memberIn reports whether the member rules apply to the person in the
// workspace. An empty workspace asks about the whole machine.
func (s *Server) memberIn(r *http.Request, workspaceID string) bool {
	v, ok := r.Context().Value(phoneViewKey{}).(*personView)
	return ok && v.memberIn(workspaceID)
}

// ownScreen reports whether the address is a chat screen of Trebi, the only
// place that a member can send a chat to. An empty address is one.
func ownScreen(a conversations.Address) bool {
	return (a.Connector == "" || a.Connector == audience.InstanceUI) && a.Instance == "" && a.Thread == ""
}

// memberActions removes from an inbox item each action that the phone of a
// member cannot use.
func (s *Server) memberActions(r *http.Request, item *alerts.InboxItem) {
	if !s.memberIn(r, item.Workspace) {
		return
	}
	item.Actions = slices.DeleteFunc(item.Actions, func(a alerts.InboxAction) bool {
		u, err := url.Parse(a.Route)
		if err != nil || !strings.HasPrefix(u.Path, "/v1/") {
			return false // a screen of the app
		}
		return !slices.ContainsFunc([]string{http.MethodPost, http.MethodGet}, func(method string) bool {
			_, pattern := s.apiMux.Handler(&http.Request{Method: method, URL: u})
			return memberRoutes[pattern]
		})
	})
	// Without its approve action, only an answer of a request is left.
	item.YesNo = item.YesNo && (item.RequestID != "" ||
		slices.ContainsFunc(item.Actions, func(a alerts.InboxAction) bool { return a.Kind == alerts.ActionApprove }))
}

// memberFrame gives the bus frame that the phone of a member gets. Only the
// objects of the member screens pass, and only the ids of their attributes.
func memberFrame(ev store.StreamEvent) (store.StreamEvent, bool) {
	if ev.Topic == "harness.usage_updated" { // the limits in the agents list changed
		ev.ID, ev.Attrs, ev.TraceID = "", nil, ""
		return ev, true
	}
	object, _, _ := strings.Cut(ev.Topic, ".")
	switch object {
	case "system", "inbox", "conversation", "request", "approval", "question", "artifact", "app", "agent", "workspace", "cloud", "notice":
	default:
		return ev, false
	}
	var attrs map[string]any
	_ = json.Unmarshal(ev.Attrs, &attrs) // no attributes is an empty map
	for key := range attrs {
		if !slices.Contains([]string{"ids", "run_id", "artifact_id", "status"}, key) {
			delete(attrs, key)
		}
	}
	ev.Attrs, ev.TraceID = nil, ""
	if len(attrs) > 0 {
		ev.Attrs, _ = json.Marshal(attrs) // the values come from JSON
	}
	return ev, true
}
