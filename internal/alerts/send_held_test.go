package alerts_test

import (
	"context"
	"slices"
	"testing"

	"github.com/trebi-ai/trebi/internal/alerts"
)

// TestSendHeldItem: the held send opens an approval item with three actions
// on the outbox row, and a resolve closes it.
func TestSendHeldItem(t *testing.T) {
	t.Parallel()
	svc, _ := testSvc(t, alerts.Options{})
	ctx := context.Background()
	if _, err := svc.RaiseSendHeld(ctx, alerts.HeldSend{OutboxID: "ob1", WorkspaceID: "ws"}); err != nil {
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
		{Kind: alerts.ActionSendReleaseContacts, Route: "/v1/outbox/ob1/release?scope=contacts", Label: "Send and add to contacts"},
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
