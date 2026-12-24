package api

import (
	"net/http"
	"strings"

	"github.com/trebi-ai/trebi/internal/relay"
	"github.com/trebi-ai/trebi/internal/tools"
)

// noPersonRoutes are the only calls of a phone with no person. The app reads
// health before it connects, and its log tells why it fails.
//
//nolint:gochecknoglobals // a fixed table, never mutated
var noPersonRoutes = map[string]bool{
	"GET /v1/system/health": true,
	"POST /v1/mobile/log":   true,
}

// personGate refuses a phone that is linked to no person. Each filter after it
// reads an empty person as "no filter". A call for another machine has no
// exception: that machine sees a linked machine.
func personGate(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		a, _ := tools.ActorFrom(r.Context())
		if a.NeedsPerson() && (strings.HasPrefix(r.URL.Path, "/v1/") || r.URL.Path == "/mcp") &&
			(relay.MachineTarget(r) != "" || !noPersonRoutes[r.Method+" "+r.URL.Path]) {
			writePersonRequired(w)
			return
		}
		next.ServeHTTP(w, r)
	})
}

func writePersonRequired(w http.ResponseWriter) {
	writeErr(w, http.StatusForbidden, "person_required",
		"Trebi does not know who uses this phone. An admin picks the person on this machine, in Settings, Phones and tablets.")
}
