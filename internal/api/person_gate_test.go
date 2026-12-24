package api

import (
	"net/http"
	"strings"
	"testing"

	"github.com/trebi-ai/trebi/internal/tools"
)

// TestPhoneWithNoPerson: a phone that paired before people sees nothing. A
// linked machine and this machine keep their access.
func TestPhoneWithNoPerson(t *testing.T) {
	rig := newPhoneRig(t)
	phone := tools.Actor{Kind: tools.ActorMobile, Name: "mobile:old phone", Scopes: []string{"full"}}
	machine := tools.Actor{Kind: tools.ActorMobile, Name: "machine:Studio", Scopes: []string{"full"}}
	for _, c := range []struct{ method, path, body string }{
		{http.MethodGet, "/v1/conversations", ""},
		{http.MethodGet, "/v1/agents", ""},
		{http.MethodGet, "/v1/apps", ""},
		{http.MethodGet, "/v1/stream", ""},
		{http.MethodPost, "/v1/conversations", "{}"},
		{http.MethodPost, "/mcp", "{}"},
		{http.MethodGet, "/v1/jobs?trebi_machine=mch_other", ""},
		{http.MethodGet, "/v1/system/health?trebi_machine=mch_other", ""},
	} {
		code, body := rig.as(t, phone, c.method, c.path, c.body)
		if code != http.StatusForbidden || !strings.Contains(body, `"person_required"`) {
			t.Errorf("a phone with no person: %s %s: %d %s", c.method, c.path, code, body)
		}
		if code, body := rig.as(t, machine, c.method, c.path, c.body); strings.Contains(body, "person_required") {
			t.Errorf("a linked machine: %s %s: %d %s", c.method, c.path, code, body)
		}
		if code, body := rig.as(t, tools.Actor{}, c.method, c.path, c.body); strings.Contains(body, "person_required") {
			t.Errorf("this machine: %s %s: %d %s", c.method, c.path, code, body)
		}
	}
	code, body := rig.as(t, phone, http.MethodGet, "/v1/system/health", "")
	if code != http.StatusOK || strings.Contains(body, "admin_url") {
		t.Fatalf("health: %d %s", code, body)
	}
}
