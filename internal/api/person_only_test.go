package api

import (
	"net/http"
	"net/http/httptest"
	"testing"

	"github.com/trebi-ai/trebi/internal/tools"
)

func TestPersonOnly(t *testing.T) {
	for _, tc := range []struct {
		name  string
		actor *tools.Actor
		want  bool
	}{
		{"person", nil, false},
		{"phone", &tools.Actor{Kind: tools.ActorMobile}, false},
		{"remote client", &tools.Actor{Kind: tools.ActorRemote}, true},
		{"run", &tools.Actor{Kind: "agent"}, true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			req := httptest.NewRequest(http.MethodPost, "/v1/outbox/x/release", nil)
			if tc.actor != nil {
				req = req.WithContext(tools.WithActor(req.Context(), *tc.actor))
			}
			rec := httptest.NewRecorder()
			if got := personOnly(rec, req, "no"); got != tc.want || (got && rec.Code != http.StatusForbidden) {
				t.Fatalf("refused = %v (%d), want %v", got, rec.Code, tc.want)
			}
		})
	}
}
