package api

import (
	"bytes"
	"encoding/json"
	"io"
	"net/http"
	"slices"

	"github.com/trebi-ai/trebi/internal/tools"
)

// Remote MCP scopes that the cloud grants (plan 2026-10-04 D6).
const (
	scopeMCPRead  = "mcp:read"
	scopeMCPWrite = "mcp:write"
)

// scopeMobileFull is mobile.ScopeFull. A phone without it is read only.
const scopeMobileFull = "full"

const (
	// contentLinkRoute lets a reader load the content of a version.
	contentLinkRoute = "POST /v1/artifacts/{id}/versions/{n}/link"
	// presenceRoute is the report of a device about its own use.
	presenceRoute = "PUT /v1/presence"
)

const readOnlyMessage = "This connection is read only. Ask the owner of the machine for full control."

// remoteGate enforces the granted scope on remote MCP callers and paired
// phones. Local callers pass unchanged.
type remoteGate struct {
	mux        *http.ServeMux
	deny       map[string]bool // route patterns that no remote caller may use
	denyMobile map[string]bool // route patterns that no phone and no other machine may use
	reads      map[string]bool // POST patterns that only read
}

func newRemoteGate(mux *http.ServeMux) *remoteGate {
	return &remoteGate{mux: mux, deny: map[string]bool{
		"POST /v1/system/shutdown":          true,
		"POST /v1/cloud/link":               true,
		"DELETE /v1/cloud/link":             true,
		"POST /v1/cloud/link-request":       true,
		"POST /v1/machines/{id}/link":       true,
		"POST /v1/workspaces/import":        true,
		"PUT /v1/system/notifications":      true,
		"POST /v1/backups/reset":            true,
		"POST /v1/backups/key":              true,
		"PUT /v1/backups/key":               true,
		"POST /v1/backups/key/reveal":       true,
		"POST /v1/backups/key/saved":        true,
		"POST /v1/backups/key/fetch":        true,
		"POST /v1/backups/key/peer":         true,
		"POST /v1/mcp/clients/{client}/add": true,
		"DELETE /v1/mcp/clients/{client}":   true,
		// A device gets access only from the machine or the app of an admin.
		"POST /v1/mobile/pairings":                      true,
		"PATCH /v1/mobile/clients/{id}":                 true,
		"POST /v1/mobile/pairings/pending/{id}/approve": true,
	}, denyMobile: map[string]bool{
		"POST /v1/system/shutdown":          true,
		"POST /v1/cloud/link":               true,
		"DELETE /v1/cloud/link":             true,
		"POST /v1/cloud/link-request":       true,
		"PUT /v1/system/notifications":      true,
		"POST /v1/backups/reset":            true,
		"POST /v1/backups/key":              true,
		"PUT /v1/backups/key":               true,
		"POST /v1/backups/key/reveal":       true,
		"POST /v1/backups/key/saved":        true,
		"POST /v1/backups/key/fetch":        true,
		"POST /v1/mobile/pairings":          true,
		"POST /v1/machines/{id}/link":       true,
		"POST /v1/mcp/clients/{client}/add": true,
		"DELETE /v1/mcp/clients/{client}":   true,
	}, reads: map[string]bool{
		"POST /v1/state/{owner}/{collection}/query": true,
		"POST /v1/state/{owner}/{collection}/get":   true,
		"POST /v1/state/{owner}/{collection}/has":   true,
		contentLinkRoute: true,
	}}
}

func (g *remoteGate) wrap(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		a, ok := tools.ActorFrom(r.Context())
		if ok && a.Kind == tools.ActorMobile {
			g.mobile(w, r, a, next)
			return
		}
		if !ok || a.Kind != tools.ActorRemote {
			next.ServeHTTP(w, r)
			return
		}
		switch r.Method {
		case http.MethodGet, http.MethodHead, http.MethodOptions:
			next.ServeHTTP(w, r)
			return
		}
		_, pattern := g.mux.Handler(r)
		if g.reads[pattern] {
			next.ServeHTTP(w, r)
			return
		}
		if !slices.Contains(a.Scopes, scopeMCPWrite) {
			writeErr(w, http.StatusForbidden, "remote_read_only", readOnlyMessage)
			return
		}
		if g.deny[pattern] || (pattern == "PATCH /v1/config" && touchesRemoteSwitch(r)) || movesToMachine(pattern, r) {
			writeErr(w, http.StatusForbidden, "remote_denied",
				"A remote connection cannot do this. Use the Trebi app on this machine.")
			return
		}
		next.ServeHTTP(w, r)
	})
}

// mobile applies the phone rules (plan D8): the read scope allows only
// reads and the reports of the phone about itself, and no phone may mint access or turn off a
// remote switch.
func (g *remoteGate) mobile(w http.ResponseWriter, r *http.Request, a tools.Actor, next http.Handler) {
	switch r.Method {
	case http.MethodGet, http.MethodHead, http.MethodOptions:
		next.ServeHTTP(w, r)
		return
	}
	_, pattern := g.mux.Handler(r)
	if !slices.Contains(a.Scopes, scopeMobileFull) && !slices.Contains([]string{contentLinkRoute, phoneLogRoute, presenceRoute}, pattern) {
		writeErr(w, http.StatusForbidden, "remote_read_only", readOnlyMessage)
		return
	}
	if g.denyMobile[pattern] || (pattern == "PATCH /v1/config" && touchesRemoteSwitch(r)) || movesToMachine(pattern, r) {
		writeErr(w, http.StatusForbidden, "remote_denied",
			"A phone cannot do this. Use the Trebi app on this machine.")
		return
	}
	next.ServeHTTP(w, r)
}

// touchesRemoteSwitch reports whether a config patch names cloud.remote_mcp,
// cloud.mobile, mobile.direct, or apps.security_review. It fails closed on a body it cannot read.
func touchesRemoteSwitch(r *http.Request) bool {
	body, err := io.ReadAll(io.LimitReader(r.Body, 1<<20))
	if err != nil {
		return true
	}
	r.Body = io.NopCloser(bytes.NewReader(body))
	// A second encode removes the escapes that hide a key from the match.
	var v any
	if json.Unmarshal(body, &v) != nil {
		return true
	}
	if body, err = json.Marshal(v); err != nil {
		return true
	}
	return slices.ContainsFunc([]string{"remote_mcp", "cloud.mobile", "mobile.direct", `"mobile"`, "security_review"},
		func(key string) bool { return bytes.Contains(body, []byte(key)) })
}

// movesToMachine reports a workspace move to another machine, or the needs
// check and the fix that come before it. Only a person on the source machine
// starts one.
func movesToMachine(pattern string, r *http.Request) bool {
	switch pattern {
	case "POST /v1/workspaces/{id}/move-check", "POST /v1/workspaces/{id}/move-fix":
		return true
	case "POST /v1/workspaces/{id}/move":
		return moveTarget(r) != ""
	}
	return false
}
