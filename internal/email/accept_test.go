package email

import (
	"encoding/json"
	"errors"
	"fmt"
	"net/http/httptest"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/trebi-ai/trebi/internal/connectors"
	"github.com/trebi-ai/trebi/internal/job"
)

// TestAcceptRuleUnion: the union of a closed rule and an address rule
// accepts that address, and only one rule needs admins or the allowlist to
// keep both open.
func TestAcceptRuleUnion(t *testing.T) {
	t.Parallel()
	closed := AcceptRule{}
	named := NewAcceptRule([]job.AcceptEntry{{Address: "a@x.io"}})
	other := NewAcceptRule([]job.AcceptEntry{{Address: "b@x.io"}, {Domain: "y.io"}})

	r := closed.Union(named)
	if !r.Accepts("a@x.io", nil, nil) {
		t.Error("union must accept the address of the second rule")
	}
	if r.Accepts("b@x.io", nil, nil) {
		t.Error("union must not accept an address that neither rule accepts")
	}

	r = named.Union(other)
	for _, addr := range []string{"a@x.io", "b@x.io", "c@y.io"} {
		if !r.Accepts(addr, nil, nil) {
			t.Errorf("union must accept %s", addr)
		}
	}
	if r.admins || r.allowlist {
		t.Error("union of two address rules must not open admins or the allowlist")
	}

	// The union keeps admins and the allowlist when either rule sets them.
	r = AcceptRule{admins: true}.Union(AcceptRule{allowlist: true})
	if !r.admins || !r.UsesAllowlist() {
		t.Errorf("union = %+v, want both flags", r)
	}
	if NewAgentAcceptRule(nil).UsesAllowlist() {
		t.Error("an agent rule without the allowlist keyword must not use the allowlist")
	}
	// The source rules stay untouched.
	if named.admins || named.allowlist || len(named.addrs) != 1 {
		t.Errorf("union changed the receiver: %+v", named)
	}
}

// TestNewJobRecipientRule: a job always accepts admins and the workspace
// allowlist, and its email trigger senders add to them. An empty list opens
// nothing else, and the match ignores case.
func TestNewJobRecipientRule(t *testing.T) {
	t.Parallel()
	r := NewJobRecipientRule(nil)
	if !r.Accepts("ops@example.com", []string{"ops@example.com"}, nil) {
		t.Error("a job rule must accept an admin")
	}
	if !r.Accepts("friend@example.com", nil, []string{"friend@example.com"}) {
		t.Error("a job rule must accept a workspace allowlist address")
	}
	if r.Accepts("emma@example.com", []string{"ops@example.com"}, nil) {
		t.Error("an empty sender list must open no address")
	}

	r = NewJobRecipientRule([]string{" Emma@Example.com ", "", "emma@example.com"})
	if !r.Accepts("emma@example.com", nil, nil) {
		t.Error("job rule must accept a trigger sender")
	}
	if !r.Accepts("EMMA@example.com", nil, nil) {
		t.Error("address match must ignore case")
	}
	if got := len(r.addrs); got != 2 {
		t.Errorf("addrs = %v, want the entry kept as given", r.addrs)
	}
	if r.Accepts("other@example.com", nil, nil) {
		t.Error("job rule must refuse a stranger")
	}
}

// TestRecipientError: the refusal keeps the errors.Is contract of
// ErrRecipient and names the address. The API names the fix.
func TestRecipientError(t *testing.T) {
	t.Parallel()
	err := RecipientError{Addr: "emma@example.com"}
	if !errors.Is(err, ErrRecipient) {
		t.Error("errors.Is(RecipientError, ErrRecipient) = false")
	}
	if !strings.Contains(err.Error(), "emma@example.com") {
		t.Errorf("message = %q, want the address", err.Error())
	}
	wrapped := fmt.Errorf("send: %w", err)
	var refused RecipientError
	if !errors.As(wrapped, &refused) || refused.Addr != "emma@example.com" {
		t.Errorf("errors.As on a wrapped refusal = %+v", refused)
	}
}

// TestResolveRecipientsWorkspaceAdmins: the admins token is the admins of
// the workspace in the call.
func TestResolveRecipientsWorkspaceAdmins(t *testing.T) {
	t.Parallel()
	st := openEmailStore(t)
	s := testService(st)
	s.AttachIngress(NewIngress(s, connectors.New(st, nil, nil), workspaceAdminsActions(t), time.Minute, false))
	cases := []struct {
		ws      string
		entries []string
		want    []string
	}{
		{"ws_a", []string{"admins"}, []string{"a@example.com"}},
		{"ws_b", []string{"admins"}, []string{"b@example.com"}},
		{"ws_b", []string{"a@example.com"}, nil},
	}
	for _, tc := range cases {
		got, err := s.ResolveRecipients(t.Context(), tc.ws, tc.entries)
		if err != nil {
			t.Fatal(err)
		}
		if !slices.Equal(got, tc.want) && (len(got) != 0 || len(tc.want) != 0) {
			t.Errorf("%s %v: got %v, want %v", tc.ws, tc.entries, got, tc.want)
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

// TestCheckRecipientsWorkspaceAdmins: an explicit send reaches the admins
// of its own workspace, not those of another.
func TestCheckRecipientsWorkspaceAdmins(t *testing.T) {
	t.Parallel()
	fw := &fakeWorker{token: "test-token-0000"}
	srv := httptest.NewServer(fw.handler())
	t.Cleanup(srv.Close)
	st := openEmailStore(t)
	s := testService(st)
	configureTest(s, srv.URL)
	for _, ws := range []string{"ws_a", "ws_b"} {
		if _, err := s.EnsureAddress(t.Context(), ws, "ellis-"+ws); err != nil {
			t.Fatal(err)
		}
	}
	s.AttachIngress(NewIngress(s, connectors.New(st, nil, nil), workspaceAdminsActions(t), time.Minute, false))
	send := func(ws, to string) error {
		_, err := s.Send(t.Context(), SendOpts{WorkspaceID: ws, To: []string{to}, Subject: "s", Text: "t"})
		return err
	}
	if err := send("ws_a", "a@example.com"); err != nil {
		t.Fatalf("own admin: %v", err)
	}
	var re RecipientError
	if err := send("ws_a", "b@example.com"); !errors.As(err, &re) || re.Addr != "b@example.com" {
		t.Fatalf("foreign admin: %v", err)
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
	rule, err := job.ParseAccept([]string{"admins"})
	if err != nil {
		t.Fatal(err)
	}
	env := func(admin string) RouteEnv {
		return RouteEnv{Admins: []string{admin}, Assistant: NewAcceptRule(rule), Agents: map[string]AcceptRule{}}
	}
	return &fakeActions{envByWS: map[string]RouteEnv{"ws_a": env("a@example.com"), "ws_b": env("b@example.com")}}
}
