package alerts_test

import (
	"context"
	"maps"
	"slices"
	"testing"

	"github.com/trebi-ai/trebi/internal/alerts"
	"github.com/trebi-ai/trebi/internal/connectors"
	"github.com/trebi-ai/trebi/internal/contacts"
	"github.com/trebi-ai/trebi/internal/workspaces"
)

// TestSendHeldItem: the held send opens an approval item with one action per level
// on the outbox row, and a resolve closes it.
func TestSendHeldItem(t *testing.T) {
	t.Parallel()
	svc, _ := testSvc(t, alerts.Options{})
	ctx := context.Background()
	if _, err := svc.RaiseSendHeld(ctx, connectors.HeldSend{OutboxID: "ob1", WorkspaceID: "ws",
		Scopes: []contacts.Scope{contacts.ScopeContact}, Default: contacts.ScopeContact}); err != nil {
		t.Fatal(err)
	}
	items, err := listAll(ctx, svc, alerts.ListOpts{InboxFilter: alerts.InboxFilter{View: alerts.ViewInbox, Kind: alerts.InboxApproval}})
	if err != nil || len(items) != 1 {
		t.Fatalf("items %v, %v", items, err)
	}
	it := items[0]
	if it.Subject != "send/held/ob1" || it.AlertKind != "send_held" || it.Title != "Message to a new person" || !it.NeedsAction {
		t.Fatalf("item %+v", it)
	}
	want := []alerts.InboxAction{
		{Kind: alerts.ActionSendRelease, Route: "/v1/outbox/ob1/release?scope=once", Label: "Send once"},
		{Kind: alerts.ActionSendAllowContact, Route: "/v1/outbox/ob1/release?scope=contact", Label: "This chat"},
		{Kind: alerts.ActionSendCancel, Route: "/v1/outbox/ob1/cancel", Label: "Do not send"},
	}
	if !slices.EqualFunc(it.Actions, want, func(a, b alerts.InboxAction) bool {
		return a.Kind == b.Kind && a.Route == b.Route && a.Label == b.Label
	}) {
		t.Fatalf("actions %+v", it.Actions)
	}
	if err := svc.ResolveSubject(ctx, "send/held/ob1", "released"); err != nil {
		t.Fatal(err)
	}
	if items, _ = listAll(ctx, svc, alerts.ListOpts{InboxFilter: alerts.InboxFilter{View: alerts.ViewInbox, Kind: alerts.InboxApproval}}); len(items) != 0 {
		t.Fatalf("resolved item stays: %+v", items)
	}
}

// TestRaiseRecipientRefused: a refusal opens one item for each target, and a
// second refusal updates it. A person and a held thread open none.
func TestRaiseRecipientRefused(t *testing.T) {
	t.Parallel()
	svc, _ := testSvc(t, alerts.Options{})
	ctx := context.Background()
	refused := alerts.RecipientRefused{WorkspaceID: "ws", RunID: "run1", Channel: true,
		Sender:  workspaces.Sender{Kind: workspaces.SenderJob, Agent: "sales", Job: "sales/digest"},
		Outside: []contacts.Target{{Via: "chat", To: "c1", Name: "Ada"}, {Via: "chat", To: "c2"}}}
	person, thread := refused, refused
	person.Sender = workspaces.Sender{Kind: workspaces.SenderPerson}
	thread.HeldThread = true
	for _, r := range []alerts.RecipientRefused{refused, refused, person, thread} {
		svc.RaiseRecipientRefused(ctx, r)
	}
	items, err := listAll(ctx, svc, alerts.ListOpts{})
	if err != nil {
		t.Fatal(err)
	}
	got := map[string]string{}
	for _, it := range items {
		got[it.Subject] = it.Title
	}
	want := map[string]string{
		"send/refused/ws/sales/digest/chat:c1": "digest cannot send a message to Ada (2×)",
		"send/refused/ws/sales/digest/chat:c2": "digest cannot send a message to chat:c2 (2×)",
	}
	if len(items) != len(want) || !maps.Equal(got, want) {
		t.Fatalf("items %v, want %v", got, want)
	}
}
