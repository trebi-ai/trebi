package api

import (
	"net/http"
	"strings"

	"github.com/trebi-ai/trebi/internal/job"
)

type scopePolicy int

const (
	scopeDeny scopePolicy = iota
	scopeHandler
)

type scopeGate struct {
	mux      *http.ServeMux
	policies map[string]scopePolicy
}

func newScopeGate(mux *http.ServeMux) *scopeGate {
	allow := map[string]bool{
		// The handler owns path/resource ownership. The table is the explicit
		// allow-list; every unlisted mutating pattern fails closed.
		"POST /v1/jobs":                  true,
		"PUT /v1/jobs/{name}":            true,
		"PATCH /v1/jobs/{name}":          true,
		"DELETE /v1/jobs/{name}":         true,
		"POST /v1/jobs/{name}/run":       true,
		"POST /v1/jobs/{name}/pause":     true,
		"POST /v1/jobs/{name}/unpause":   true,
		"POST /v1/jobs/{name}/archive":   true,
		"POST /v1/jobs/{name}/unarchive": true,
		"POST /v1/jobs/{name}/validate":  true,
		"POST /v1/jobs/validate":         true,
		// The step handlers limit an agent run to a job of its agent. The change handlers refuse a run
		// token that keeps a change, and limit an undo to the agent that made the change.
		"POST /v1/jobs/{name}/steps":                      true,
		"PATCH /v1/jobs/{name}/steps/{id}":                true,
		"DELETE /v1/jobs/{name}/steps/{id}":               true,
		"POST /v1/jobs/{name}/steps/{id}/move":            true,
		"POST /v1/jobs/{name}/steps/{id}/extract":         true,
		"POST /v1/jobs/{name}/changes/{id}/keep":          true,
		"POST /v1/jobs/{name}/changes/{id}/undo":          true,
		"POST /v1/jobs/{name}/steps/{id}/test":            true,
		"PUT /v1/workspaces/{id}/files/{path...}":         true,
		"DELETE /v1/workspaces/{id}/files/{path...}":      true,
		"POST /v1/workspaces/{id}/uploads":                true,
		"PUT /v1/jobs/{name}/files/{path...}":             true,
		"DELETE /v1/jobs/{name}/files/{path...}":          true,
		"POST /v1/workspaces/{id}/files/move":             true,
		"POST /v1/workspaces/{id}/folders/{path...}":      true,
		"DELETE /v1/workspaces/{id}/folders/{path...}":    true,
		"POST /v1/jobs/{name}/files/move":                 true,
		"POST /v1/jobs/{name}/folders/{path...}":          true,
		"DELETE /v1/jobs/{name}/folders/{path...}":        true,
		"PUT /v1/workspaces/{id}/agents/{name}":           true,
		"PATCH /v1/workspaces/{id}/agents/{name}":         true,
		"POST /v1/workspaces/{id}/agents/{name}/ask":      true,
		"POST /v1/workspaces/{id}/agents/{name}/handoff":  true,
		"POST /v1/workspaces/{id}/agents/{name}/escalate": true,
		"POST /v1/workspaces/{id}/agents/{name}/wake":     true,
		"POST /v1/workspaces/{id}/assistant/messages":     true,
		"POST /v1/skills":                                 true,
		"PUT /v1/skills/{name}":                           true,
		"DELETE /v1/skills/{name}":                        true,
		"POST /v1/skills/{name}/update":                   true,
		"POST /v1/skills/{name}/refresh":                  true,
		"POST /v1/skills/{name}/move":                     true,
		"POST /v1/skills/{name}/archive":                  true,
		"POST /v1/skills/{name}/unarchive":                true,
		"PUT /v1/skills/{name}/files/{path...}":           true,
		"DELETE /v1/skills/{name}/files/{path...}":        true,
		"POST /v1/skills/{name}/files/move":               true,
		"POST /v1/skills/{name}/folders/{path...}":        true,
		"DELETE /v1/skills/{name}/folders/{path...}":      true,
		"POST /v1/runs":                                   true,
		"POST /v1/runs/{id}/kill":                         true,
		"POST /v1/runs/{id}/retry":                        true,
		"POST /v1/runs/{id}/resume":                       true,
		"POST /v1/runs/{id}/replay":                       true,
		"POST /v1/runs/{id}/mark":                         true,
		"POST /v1/runs/{id}/message":                      true,
		"POST /v1/runs/{id}/answer":                       true,
		"POST /v1/queue/{id}/requeue":                     true,
		"POST /v1/queue/{id}/cancel":                      true,
		"POST /v1/conversations/{id}/messages":            true,
		// The handler lets only a run of the chat move the view.
		"POST /v1/conversations/{id}/view/actions": true,
		"POST /v1/email/send":                      true,
		"POST /v1/agent-hook/{event}":              true,
		// Each tool call of the MCP adapter passes this gate again as its /v1 route.
		"/mcp": true,
		// The artifact and operation handlers limit a run to its workspace.
		"POST /v1/artifacts":                          true,
		"PATCH /v1/artifacts/{id}":                    true,
		"POST /v1/artifacts/{id}/edit":                true,
		"POST /v1/artifacts/{id}/fill":                true,
		"POST /v1/artifacts/{id}/versions/{n}/render": true,
		"POST /v1/artifacts/{id}/versions/{n}/send":   true,
		"POST /v1/artifacts/{id}/versions/{n}/link":   true,
		"POST /v1/artifacts/{id}/versions/{n}/export": true,
		"POST /v1/artifacts/{id}/comments":            true,
		"PATCH /v1/artifacts/{id}/comments/{cid}":     true,
		"POST /v1/artifacts/{id}/refresh":             true,
		// The restore handler lets a run go back only in the app of its owner agent.
		"POST /v1/apps/{id}/restore": true,
		// The agent that makes an app picks its look. The design handlers limit a run to its workspace.
		"PUT /v1/apps/{id}/design":    true,
		"DELETE /v1/apps/{id}/design": true,
		// The tool handlers let a run start a tool only in an app that its agent uses, from this machine.
		"POST /v1/apps/{id}/tools/{tool}/launch": true,
		// The call handler checks what a run can do with the app.
		"POST /v1/apps/{id}/operations/{op}/call": true,
		"POST /v1/apps/{id}/tools/{tool}/end":     true,
		// The record handlers let a run write only in an app that its agent uses.
		"POST /v1/apps/{id}/records/{type}":                                                           true,
		"POST /v1/apps/{id}/files":                                                                    true,
		"PATCH /v1/apps/{id}/records/{type}/{rid}":                                                    true,
		"DELETE /v1/apps/{id}/records/{type}/{rid}":                                                   true,
		"POST /v1/artifacts/{id}/datasets/{name}/rows":                                                true,
		"POST /v1/connectors/{ref}/operations/{op}/call":                                              true,
		"POST /v1/connectors/{ref}/send":                                                              true,
		"POST /v1/connectors/{ref}/rooms/{room}/threads":                                              true,
		"POST /v1/connectors/{ref}/rooms/{room}/threads/{thread}/archive":                             true,
		"POST /v1/connectors/{ref}/rooms/{room}/messages/{message}/reactions":                         true,
		"POST /v1/connectors/{ref}/rooms/{room}/messages/{message}/attachments/{attachment}/download": true,
		"POST /v1/connectors/{ref}/rooms/{room}/messages/{message}/download":                          true,
		"POST /v1/connectors/{ref}/mcp":                                                               true,
		"DELETE /v1/connectors/{ref}/mcp":                                                             true,
		// The state handler limits a run to its own owner and an agent to its owned jobs.
		"POST /v1/state/{owner}/{collection}/query":  true,
		"POST /v1/state/{owner}/{collection}/get":    true,
		"POST /v1/state/{owner}/{collection}/has":    true,
		"POST /v1/state/{owner}/{collection}/rows":   true,
		"POST /v1/state/{owner}/{collection}/delete": true,
		"POST /v1/state/{owner}/{collection}/prune":  true,
		"DELETE /v1/state/{owner}/{collection}":      true,
		// The note handlers limit a run to the notes of its family.
		"POST /v1/notes":        true,
		"DELETE /v1/notes/{id}": true,
		// The question handlers limit a run to the questions of its family.
		"POST /v1/questions":             true,
		"POST /v1/questions/{id}/answer": true,
		"POST /v1/questions/{id}/close":  true,
		"POST /v1/questions/{id}/remind": true,
		// The follow-up handlers limit an agent run to its own rows.
		"POST /v1/follow-ups":               true,
		"PATCH /v1/follow-ups/{id}":         true,
		"POST /v1/follow-ups/{id}/run":      true,
		"POST /v1/follow-ups/{id}/cancel":   true,
		"POST /v1/follow-ups/{id}/make-job": true,
	}
	// The memory handlers limit an agent to its own ledger and the ledgers
	// of its owned jobs.
	for _, root := range []string{"/v1/jobs/{name}", "/v1/workspaces/{id}/agents/{name}"} {
		for _, route := range []string{
			"PUT /memory", "DELETE /memory", "POST /memory/validate",
			"PUT /memory/context", "POST /memory/lessons", "DELETE /memory/lessons/{eid}",
		} {
			method, tail, _ := strings.Cut(route, " ")
			allow[method+" "+root+tail] = true
		}
	}
	policies := make(map[string]scopePolicy, len(allow))
	for pattern := range allow {
		policies[pattern] = scopeHandler
	}
	return &scopeGate{mux: mux, policies: policies}
}

func (g *scopeGate) wrap(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		// A read passes the gate; the handler filters it by audience.
		switch r.Method {
		case http.MethodGet, http.MethodHead, http.MethodOptions:
			next.ServeHTTP(w, r)
			return
		}
		scope, ok := scopeFrom(r.Context())
		if !ok {
			next.ServeHTTP(w, r)
			return
		}
		// Owned jobs (<owner>/<job>) route through the /v1/jobs/
		// catch-all, so mux.Handler does not expose a method-specific pattern.
		_, pattern := g.mux.Handler(r)
		if r.Method == http.MethodDelete && agentOwnMarkdown(r.URL.Path, scope.agent) {
			writeForbidden(w, "AGENT.md delete requires a human")
			return
		}
		if pattern == "/v1/jobs/" && allowedJobSubtreeMutation(r.URL.Path) {
			next.ServeHTTP(w, r)
			return
		}
		if g.policies[pattern] != scopeHandler {
			writeForbidden(w, "agent callers may not change this resource")
			return
		}
		next.ServeHTTP(w, r)
	})
}

func agentOwnMarkdown(path, agent string) bool {
	parts := strings.Split(strings.Trim(path, "/"), "/")
	if len(parts) < 6 || parts[0] != "v1" {
		return false
	}
	want := job.Dir(agent) + "/AGENT.md"
	if parts[1] == "workspaces" && parts[3] == "files" {
		rel := strings.Join(parts[4:], "/")
		return strings.EqualFold(rel, want)
	}
	if parts[1] == "jobs" && len(parts) >= 5 && parts[3] == "files" {
		rel := strings.Join(parts[4:], "/")
		return strings.EqualFold(rel, want)
	}
	return false
}

// allowedJobSubtreeMutation permits the owned-job routes whose handlers
// check ownership: the job itself, memory, files, folders, validate, run,
// pause, unpause, archive, unarchive, steps, and changes. The change handlers
// refuse a run that may not keep or undo the change.
func allowedJobSubtreeMutation(path string) bool {
	parts := strings.Split(strings.Trim(strings.TrimPrefix(path, "/v1/jobs/"), "/"), "/")
	// <owner>/<job>[/<action>/...]
	if len(parts) < 2 || job.LooksLikeID(parts[0]) {
		return false
	}
	if len(parts) == 2 {
		return true
	}
	switch parts[2] {
	case "memory", "files", "folders", "validate", "run", "pause", "unpause", "archive", "unarchive", "steps", "changes":
		return true
	}
	return false
}
