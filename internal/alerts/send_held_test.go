package alerts_test

import (
	"context"
	"encoding/json"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/trebi-ai/trebi/internal/alerts"
	"github.com/trebi-ai/trebi/internal/connectors"
	"github.com/trebi-ai/trebi/internal/contacts"
	"github.com/trebi-ai/trebi/internal/notify"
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

// TestSendHeldNewPerson: the item of a held send to a new person carries
// the signal new_person.
func TestSendHeldNewPerson(t *testing.T) {
	t.Parallel()
	svc, _ := testSvc(t, alerts.Options{})
	ctx := context.Background()
	id, err := svc.RaiseSendHeld(ctx, connectors.HeldSend{OutboxID: "ob1", WorkspaceID: "ws",
		Scopes: []contacts.Scope{contacts.ScopeContact}, Default: contacts.ScopeContact})
	if err != nil {
		t.Fatal(err)
	}
	item, err := svc.Get(ctx, id)
	if err != nil || !item.Signals.NewPerson || item.Signals.Payment || item.Signals.AgentUrgent {
		t.Fatalf("item %+v %v", item, err)
	}
	raw, err := json.Marshal(item)
	if err != nil || !strings.Contains(string(raw), `"signals":{"new_person":true}`) {
		t.Fatalf("json %s %v", raw, err)
	}
	if !alerts.Urgent(notify.UrgentRules{NewPerson: true}, *item, time.Now()) {
		t.Fatal("a message to a new person is urgent with the rule on")
	}
}
