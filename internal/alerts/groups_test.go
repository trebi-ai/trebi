package alerts_test

import (
	"context"
	"sync/atomic"
	"testing"
	"time"

	"github.com/trebi-ai/trebi/internal/alerts"
	"github.com/trebi-ai/trebi/internal/email"
	"github.com/trebi-ai/trebi/internal/notify"
	"github.com/trebi-ai/trebi/internal/outbox"
	"github.com/trebi-ai/trebi/internal/store"
	"github.com/trebi-ai/trebi/internal/workspaces"
)

// groupLayers sets the alert groups of the workspace layer. Every
// workspace has one admin. off can change while a test runs.
type groupLayers struct {
	testLayers
	off atomic.Pointer[[]notify.Group]
}

func (l *groupLayers) WorkspaceLayer(context.Context, string) notify.LayerValues {
	var a notify.Alerts
	if off := l.off.Load(); off != nil {
		a.Off = *off
	}
	return notify.LayerValues{Alerts: a, AlertsSet: !a.Empty(), Admins: []string{"ops@example.com"}}
}

func (l *groupLayers) setOff(g ...notify.Group) { l.off.Store(&g) }

func TestDeliverMutedGroup(t *testing.T) {
	t.Parallel()
	w := &sendWorker{token: "test-token-0000"}
	layers := &groupLayers{}
	layers.setOff(notify.GroupWaiting)
	svc, st := routeSvcLayers(t, alerts.Options{}, layers, w, nil)
	ctx := context.Background()
	id, err := svc.Raise(ctx, alerts.RaiseOpts{Kind: alerts.KindWaiting, RunID: "r1", Title: "wait"})
	if err != nil {
		t.Fatal(err)
	}
	svc.Consume(ctx)
	if len(w.sent()) != 0 {
		t.Fatalf("muted alert sent %d mails", len(w.sent()))
	}
	item, err := svc.Get(ctx, id)
	if err != nil || item.Delivery != alerts.DeliveryMuted {
		t.Fatalf("item %+v %v", item, err)
	}
	got := deliveredAttrs(t, st)
	if len(got) != 1 || got[0]["status"] != alerts.DeliveryMuted || got[0]["channel"] != "inbox" ||
		got[0]["muted_by"] != string(notify.LayerWorkspace) || got[0]["muted_group"] != "waiting" {
		t.Fatalf("delivered %v", got)
	}
}

func TestDeliverUnmutedGroupSends(t *testing.T) {
	t.Parallel()
	w := &sendWorker{token: "test-token-0000"}
	layers := &groupLayers{}
	layers.setOff(notify.GroupUsage)
	svc, _ := routeSvcLayers(t, alerts.Options{}, layers, w, nil)
	ctx := context.Background()
	id, err := svc.Raise(ctx, alerts.RaiseOpts{Kind: alerts.KindWaiting, RunID: "r1", Title: "wait"})
	if err != nil {
		t.Fatal(err)
	}
	svc.Consume(ctx)
	if len(w.sent()) != 1 {
		t.Fatalf("sends = %d, want 1", len(w.sent()))
	}
	if item, _ := svc.Get(ctx, id); item.Delivery != alerts.DeliveryDelivered {
		t.Fatalf("delivery %q", item.Delivery)
	}
}

// TestDeliverMutedEscalationSweep: the sweep honors the switch that is on
// when it runs, and still clears the deadline.
func TestDeliverMutedEscalationSweep(t *testing.T) {
	t.Parallel()
	now := time.Date(2026, 9, 19, 12, 0, 0, 0, time.UTC)
	layers := &groupLayers{}
	w := &sendWorker{token: "test-token-0000"}
	svc, st := routeSvcLayers(t, alerts.Options{
		WaitingAfter: 5 * time.Minute, ApprovalAfter: time.Minute,
		Now: func() time.Time { return now },
		ApprovalQuestion: func(context.Context, string) string {
			return "Allow Bash?"
		},
	}, layers, w, nil)
	ctx := context.Background()
	since := now.Add(-6 * time.Minute).Format(time.RFC3339Nano)
	if _, err := st.Append(ctx, store.BusEvent{
		Topic: "session.state",
		Attrs: map[string]string{"run_id": "r1", "state": "waiting", "since": since},
	}); err != nil {
		t.Fatal(err)
	}
	svc.Tick(ctx)
	items, _ := listAll(ctx, svc, alerts.ListOpts{})
	if len(items) != 1 {
		t.Fatalf("items %d", len(items))
	}
	layers.setOff(notify.GroupWaiting)
	now = now.Add(2 * time.Minute)
	svc.Tick(ctx)
	svc.Consume(ctx)
	if len(w.sent()) != 0 {
		t.Fatalf("muted sweep sent %d mails", len(w.sent()))
	}
	got, err := svc.Get(ctx, items[0].ID)
	if err != nil || got.EscalatesAt != nil || got.Delivery != alerts.DeliveryMuted {
		t.Fatalf("item %+v %v", got, err)
	}
}

// TestDeliverMutedNextStep: a route that fails at step 0 stops at once when
// the group is off by then.
func TestDeliverMutedNextStep(t *testing.T) {
	t.Parallel()
	w := &sendWorker{token: "test-token-0000"}
	ch := &chanSender{fail: true}
	route := []notify.Step{{Via: "whatsapp", To: "+1555"}, {Via: "email"}}
	layers := &groupLayers{testLayers: testLayers{route: route}}
	svc, _ := routeSvcLayers(t, alerts.Options{}, layers, w, ch)
	ctx := context.Background()
	if _, err := svc.Raise(ctx, alerts.RaiseOpts{Kind: alerts.KindWaiting, RunID: "r1", Title: "wait"}); err != nil {
		t.Fatal(err)
	}
	layers.setOff(notify.GroupWaiting)
	settle(ctx, svc)
	if len(w.sent()) != 0 {
		t.Fatalf("email ran after the group went off: %d", len(w.sent()))
	}
}

// TestPushNotMuted: the phone push does not follow the group switches.
func TestPushNotMuted(t *testing.T) {
	t.Parallel()
	spy := &pushSpy{}
	layers := &groupLayers{}
	layers.setOff(notify.GroupWaiting)
	svc, _ := routeSvcLayers(t, alerts.Options{Push: spy}, layers, &sendWorker{token: "test-token-0000"}, nil)
	if _, err := svc.Raise(context.Background(), alerts.RaiseOpts{Kind: alerts.KindWaiting, Subject: "run/1", Title: "Agent waiting", RunID: "run1"}); err != nil {
		t.Fatal(err)
	}
	spy.mu.Lock()
	defer spy.mu.Unlock()
	if len(spy.sent) != 1 {
		t.Fatalf("pushes %d, want 1", len(spy.sent))
	}
}

// byWSLayers gives each workspace its own admins and group switches.
type byWSLayers struct {
	testLayers
	admins map[string][]string
	off    map[string][]notify.Group
}

func (l byWSLayers) WorkspaceLayer(_ context.Context, ws string) notify.LayerValues {
	a := notify.Alerts{Off: l.off[ws]}
	return notify.LayerValues{Alerts: a, AlertsSet: !a.Empty(), Admins: l.admins[ws]}
}

// TestFanOutSkipsMutedWorkspace: a workspace with the group off adds no
// admin to an alert that has no workspace.
func TestFanOutSkipsMutedWorkspace(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	for _, tc := range []struct {
		name  string
		off   map[string][]notify.Group
		sends int
		state string
	}{
		{"one muted", map[string][]notify.Group{"a": {notify.GroupWaiting}}, 1, alerts.DeliveryDelivered},
		{"all muted", map[string][]notify.Group{"a": {notify.GroupWaiting}, "b": {notify.GroupWaiting}}, 0, alerts.DeliveryMuted},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			st := openAlertsStore(t)
			ids := map[string]string{}
			for _, name := range []string{"a", "b"} {
				ws, err := workspaces.New(st).AddWith(ctx, workspaces.AddOpts{Path: t.TempDir(), Name: name, Admins: []string{name + "@example.com"}})
				if err != nil {
					t.Fatal(err)
				}
				ids[name] = ws.ID
			}
			off := map[string][]notify.Group{}
			for name, g := range tc.off {
				off[ids[name]] = g
			}
			layers := byWSLayers{
				admins: map[string][]string{ids["a"]: {"a@example.com"}, ids["b"]: {"b@example.com"}},
				off:    off,
			}
			w := &sendWorker{token: "test-token-0000"}
			ob := outbox.New(st)
			em := mailService(t, st, ob, w, outbox.Policy{Base: time.Second, Max: time.Second, Attempts: 1})
			svc := alerts.New(st, alerts.Options{
				Email: em, Outbox: ob, Now: time.Now,
				Router: notify.NewResolver(layers, nil, func() bool { return em.Configured() }),
			})
			id, err := svc.Raise(ctx, alerts.RaiseOpts{Kind: alerts.KindWaiting, RunID: "r1", Title: "t"})
			if err != nil {
				t.Fatal(err)
			}
			svc.Consume(ctx)
			sends := w.sent()
			if len(sends) != tc.sends {
				t.Fatalf("sends = %d, want %d", len(sends), tc.sends)
			}
			if tc.sends == 1 && (len(sends[0].To) != 1 || sends[0].To[0] != "b@example.com") {
				t.Fatalf("to = %v", sends[0].To)
			}
			if item, _ := svc.Get(ctx, id); item.Delivery != tc.state {
				t.Fatalf("delivery %q, want %q", item.Delivery, tc.state)
			}
		})
	}
}

// routeSvcLayers is routeSvc with the layers of the caller.
func routeSvcLayers(t *testing.T, opts alerts.Options, layers notify.Layers, w *sendWorker, ch *chanSender) (*alerts.Service, *store.Store) {
	t.Helper()
	st := openAlertsStore(t)
	addAdminWorkspace(t, st)
	ob := outbox.New(st)
	one := outbox.Policy{Base: time.Second, Max: time.Second, Attempts: 1}
	var em *email.Service
	if w != nil {
		em = mailService(t, st, ob, w, one)
	}
	if ch != nil {
		ob.Register(outbox.KindChannel, ch, one)
	}
	opts.Email, opts.Outbox = em, ob
	opts.Router = notify.NewResolver(layers, ch, func() bool { return em != nil && em.Configured() })
	if opts.Now == nil {
		opts.Now = time.Now
	}
	return alerts.New(st, opts), st
}
