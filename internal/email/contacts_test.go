package email

import (
	"encoding/json"
	"errors"
	"net/http/httptest"
	"slices"
	"testing"
	"time"

	"github.com/trebi-ai/trebi/internal/connectors"
	"github.com/trebi-ai/trebi/internal/contacts"
)

// TestResolveRecipients: the admins keyword is the admins of the workspace in
// the call. The workspace keyword adds the addresses of its contacts.
func TestResolveRecipients(t *testing.T) {
	t.Parallel()
	st := openEmailStore(t)
	s := testService(st)
	acts := workspaceAdminsActions(t)
	acts.envByWS["ws_b"] = RouteEnv{Admins: []string{"b@example.com"}, Workspace: contacts.List{
		{Kind: contacts.KindAddress, Value: "friend@example.com"}, {Kind: contacts.KindDomain, Value: "partner.io"},
	}}
	s.AttachIngress(NewIngress(s, connectors.New(st, nil, nil), acts, time.Minute, false))
	for _, tc := range []struct {
		ws    string
		lines []string
		want  []string
	}{
		{"ws_a", []string{"admins"}, []string{"a@example.com"}},
		{"ws_b", []string{"admins"}, []string{"b@example.com"}},
		{"ws_b", []string{"admins", "workspace"}, []string{"b@example.com", "friend@example.com"}},
		{"ws_b", []string{"a@example.com"}, nil},
		{"ws_b", nil, nil},
	} {
		list, err := contacts.Parse(tc.lines)
		if err != nil {
			t.Fatal(err)
		}
		got, err := s.ResolveRecipients(t.Context(), tc.ws, list)
		if err != nil {
			t.Fatal(err)
		}
		if !slices.Equal(got, tc.want) && (len(got) != 0 || len(tc.want) != 0) {
			t.Errorf("%s %v: got %v, want %v", tc.ws, tc.lines, got, tc.want)
		}
	}
}

// TestRouteTrustedWorkspaceAdmins: a sender is trusted only by the admins
// of the workspace that the mail reaches.
func TestRouteTrustedWorkspaceAdmins(t *testing.T) {
	t.Parallel()
	s := testService(openEmailStore(t))
	configureTest(s, "https://worker.example")
	acts := workspaceAdminsActions(t)
	msg := IngressMessage{LocalPart: routeLocal, To: routeTo, From: "a@example.com", Dmarc: "pass"}
	cases := []struct {
		ws      string
		trusted bool
		class   RouteClass
	}{
		{"ws_a", true, RouteAssistant},
		{"ws_b", false, RouteDropped},
	}
	for _, tc := range cases {
		d := s.Route(msg, tc.ws, acts.envByWS[tc.ws])
		if d.Trusted != tc.trusted || d.Class != tc.class {
			t.Errorf("%s: got %+v", tc.ws, d)
		}
	}
}

// TestRouteTrustedWorkspaceDomain: a domain in the workspace contacts makes
// the sender trusted. The old allowlist held exact addresses only.
func TestRouteTrustedWorkspaceDomain(t *testing.T) {
	t.Parallel()
	s := testService(openEmailStore(t))
	configureTest(s, "https://worker.example")
	env := RouteEnv{
		Admins:    []string{"ops@example.com"},
		Workspace: contacts.List{{Kind: contacts.KindDomain, Value: "partner.io"}},
		Agents:    map[string]contacts.Rule{"research": testRule().WithAdmins()},
	}
	for _, tc := range []struct {
		from    string
		trusted bool
	}{
		{"any@partner.io", true}, {"any@sub.partner.io", false}, {"ops@example.com", true}, {"x@other.io", false},
	} {
		msg := IngressMessage{LocalPart: routeLocal, To: routeTo, Tag: "research", From: tc.from, Dmarc: "pass"}
		if d := s.Route(msg, "ws_1", env); d.Trusted != tc.trusted {
			t.Errorf("%s: trusted = %v, want %v", tc.from, d.Trusted, tc.trusted)
		}
	}
}

// TestRouteAgentTagUsesContacts: an agent tag accepts the admins and the
// entries of the agent list, and the workspace keyword adds the workspace
// contacts.
func TestRouteAgentTagUsesContacts(t *testing.T) {
	t.Parallel()
	s := testService(openEmailStore(t))
	configureTest(s, "https://worker.example")
	env := RouteEnv{
		Admins:    []string{"ops@example.com"},
		Workspace: contacts.List{{Kind: contacts.KindAddress, Value: "friend@example.com"}},
		Agents: map[string]contacts.Rule{
			"plain": testRule("@acme.com").WithAdmins(),
			"wide":  testRule("workspace").WithAdmins(),
		},
	}
	for _, tc := range []struct {
		tag, from string
		want      RouteClass
	}{
		{"plain", "a@acme.com", RouteAgent},
		{"plain", "friend@example.com", RouteMisrouted},
		{"wide", "friend@example.com", RouteAgent},
		{"wide", "ops@example.com", RouteAgent},
		{"wide", "x@acme.com", RouteDropped},
	} {
		msg := IngressMessage{LocalPart: routeLocal, To: routeTo, Tag: tc.tag, From: tc.from, Dmarc: "pass"}
		if d := s.Route(msg, "ws_1", env); d.Class != tc.want {
			t.Errorf("%s from %s: class = %s, want %s", tc.tag, tc.from, d.Class, tc.want)
		}
	}
}

// TestReplyAcceptsWorkspaceAdmins: a reply on a conversation thread passes
// the assistant gate for an admin of the workspace only.
func TestReplyAcceptsWorkspaceAdmins(t *testing.T) {
	t.Parallel()
	s := testService(openEmailStore(t))
	configureTest(s, "https://worker.example")
	outEnvelope(t, s, "e1", "conv-1", "run-1", nil, "<out-1@x>", "sent")
	cases := []struct {
		ws, from string
		asks     int
	}{
		{"ws_1", "a@example.com", 1},
		{"ws_1", "b@example.com", 0},
	}
	for _, tc := range cases {
		acts := workspaceAdminsActions(t)
		acts.envByWS["ws_1"] = acts.envByWS["ws_a"]
		g := NewIngress(s, connectors.New(s.st, nil, nil), acts, time.Minute, false)
		msg := IngressMessage{ID: "m1", From: tc.from, Text: "ok", InReplyTo: "<out-1@x>"}
		g.dispatchReply(t.Context(), msg, RouteDecision{Trusted: true, Class: RouteAssistant, WorkspaceID: tc.ws})
		if len(acts.asks) != tc.asks {
			t.Errorf("%s: asks = %d, want %d", tc.from, len(acts.asks), tc.asks)
		}
	}
}

// TestEmailTestRecipients: the test mail goes to the given admins, and an
// empty list is an error.
func TestEmailTestRecipients(t *testing.T) {
	t.Parallel()
	fw := &fakeWorker{token: "test-token-0000", sentID: "<t1@mail.example.com>"}
	srv := httptest.NewServer(fw.handler())
	t.Cleanup(srv.Close)
	s := testService(openEmailStore(t))
	configureTest(s, srv.URL)
	if _, err := s.Test(t.Context(), nil); !errors.Is(err, ErrNoRecipient) {
		t.Fatalf("no recipient: %v", err)
	}
	if _, err := s.Test(t.Context(), []string{"a@example.com", "b@example.com"}); err != nil {
		t.Fatal(err)
	}
	var sent SendRequest
	if err := json.Unmarshal(fw.lastSend, &sent); err != nil {
		t.Fatal(err)
	}
	if !slices.Equal(sent.To, []string{"a@example.com", "b@example.com"}) {
		t.Errorf("to = %v", sent.To)
	}
}

// workspaceAdminsActions gives two workspaces their own admins.
func workspaceAdminsActions(t *testing.T) *fakeActions {
	t.Helper()
	env := func(admin string) RouteEnv {
		return RouteEnv{Admins: []string{admin}, Assistant: testRule("admins"), Agents: map[string]contacts.Rule{}}
	}
	return &fakeActions{envByWS: map[string]RouteEnv{"ws_a": env("a@example.com"), "ws_b": env("b@example.com")}}
}
