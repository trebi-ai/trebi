package alerts_test

import (
	"context"
	"testing"

	"github.com/trebi-ai/trebi/internal/alerts"
	"github.com/trebi-ai/trebi/internal/store"
)

func appendAuthFailed(t *testing.T, st *store.Store, name, status string) {
	t.Helper()
	if _, err := st.Append(context.Background(), store.BusEvent{
		Topic: "auth.probe.failed", Entity: "harness", EntityID: name, Action: "updated",
		Attrs: map[string]string{"harness": name, "status": status},
	}); err != nil {
		t.Fatal(err)
	}
}

func openSubjects(t *testing.T, svc *alerts.Service) map[string]bool {
	t.Helper()
	items, err := listAll(context.Background(), svc, alerts.ListOpts{InboxFilter: alerts.InboxFilter{View: alerts.ViewInbox, Kind: alerts.InboxHealth}})
	if err != nil {
		t.Fatal(err)
	}
	out := map[string]bool{}
	for _, it := range items {
		out[it.Subject] = true
	}
	return out
}

func TestHarnessOffResolvesAlerts(t *testing.T) {
	t.Parallel()
	svc, st := testSvc(t, alerts.Options{})
	ctx := context.Background()
	appendAuthFailed(t, st, "pi", "missing")
	appendAuthFailed(t, st, "claude", "missing")
	svc.Consume(ctx)
	if got := openSubjects(t, svc); !got["harness/pi"] || !got["harness/claude"] {
		t.Fatalf("setup %v", got)
	}
	if _, err := st.Append(ctx, store.BusEvent{
		Topic: "harness.updated", Entity: "harness", EntityID: "pi", Action: "updated",
		Attrs: map[string]string{"harness": "pi", "enabled": "false"},
	}); err != nil {
		t.Fatal(err)
	}
	svc.Consume(ctx)
	if got := openSubjects(t, svc); got["harness/pi"] || !got["harness/claude"] {
		t.Fatalf("after off %v", got)
	}
}
