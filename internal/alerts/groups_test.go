package alerts_test

import (
	"context"
	"encoding/json"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/trebi-ai/trebi/internal/alerts"
	"github.com/trebi-ai/trebi/internal/email"
	"github.com/trebi-ai/trebi/internal/notify"
	"github.com/trebi-ai/trebi/internal/outbox"
	"github.com/trebi-ai/trebi/internal/store"
)

// groupLayers sets the levels of the workspace layer. Every workspace has
// one admin. The levels can change while a test runs.
type groupLayers struct {
	testLayers
	levels atomic.Pointer[notify.Levels]
}

func (l *groupLayers) WorkspaceLayer(context.Context, string) notify.LayerValues {
	var a notify.Alerts
	if lv := l.levels.Load(); lv != nil {
		a.Levels = *lv
	}
	return notify.LayerValues{Alerts: a, AlertsSet: !a.Empty()}
}

func (l *groupLayers) set(lv notify.Levels) { l.levels.Store(&lv) }

func TestDeliverInboxLevel(t *testing.T) {
	t.Parallel()
	w := &sendWorker{token: "test-token-0000"}
	layers := &groupLayers{}
	layers.set(notify.Levels{Inbox: []string{"waiting"}})
	svc, st := routeSvcLayers(t, alerts.Options{}, layers, w, nil)
	ctx := context.Background()
	id, err := svc.Raise(ctx, alerts.RaiseOpts{Kind: alerts.KindWaiting, RunID: "r1", Title: "wait"})
	if err != nil {
		t.Fatal(err)
	}
	svc.Consume(ctx)
	if len(w.sent()) != 0 {
		t.Fatalf("inbox alert sent %d mails", len(w.sent()))
	}
	item, err := svc.Get(ctx, id)
	if err != nil || item.Delivery != alerts.DeliveryLevelInbox || item.Done {
		t.Fatalf("item %+v %v", item, err)
	}
	got := deliveredAttrs(t, st)
	if len(got) != 1 || got[0]["status"] != alerts.DeliveryLevelInbox || got[0]["channel"] != "inbox" ||
		got[0]["level_source"] != string(notify.LayerWorkspace) {
		t.Fatalf("delivered %v", got)
	}
}

// TestRailStopsAtInboxLevel: the sweep honors the level that is set when
// the step of a person is due. A kind at level inbox sends no mail: the
// order of the person ends.
func TestRailStopsAtInboxLevel(t *testing.T) {
	t.Parallel()
	now := time.Date(2026, 9, 19, 12, 0, 0, 0, time.UTC)
	people := household()
	if p := people.byWS["ws"]; len(p) > 0 {
		p[0].Notify = &notify.Rail{Order: []notify.RailStep{{Via: notify.ViaEmail, After: 30 * time.Minute}}}
	}
	layers := &groupLayers{}
	w := &sendWorker{token: "test-token-0000"}
	svc, st := railSvcLayers(t, alerts.Options{WaitingAfter: 5 * time.Minute, People: people, Now: func() time.Time { return now }}, layers, w, nil)
	ctx := context.Background()
	since := now.Add(-6 * time.Minute).Format(time.RFC3339Nano)
	if _, err := st.Append(ctx, store.BusEvent{
		Topic: "session.state",
		Attrs: map[string]string{"run_id": "r1", "state": "waiting", "since": since, "workspace": "ws", "job_id": "jb_00000000b2", "job_name": "j"},
	}); err != nil {
		t.Fatal(err)
	}
	svc.Tick(ctx)
	items, _ := listAll(ctx, svc, alerts.ListOpts{})
	if len(items) != 1 {
		t.Fatalf("items %d", len(items))
	}
	if row := railRowOf(t, st, items[0].ID, "Fritz"); row.state != alerts.RailOpen || row.step != 0 {
		t.Fatalf("the row waits for the mail step: %+v", row)
	}
	layers.set(notify.Levels{Inbox: []string{"needs_you"}})
	now = now.Add(31 * time.Minute)
	svc.Tick(ctx)
	if len(w.sent()) != 0 {
		t.Fatalf("the inbox level sent %d mails", len(w.sent()))
	}
	if row := railRowOf(t, st, items[0].ID, "Fritz"); row.state != alerts.RailDone || row.nextAt != "" {
		t.Fatalf("the order of Fritz did not end: %+v", row)
	}
}

// TestPushFollowsLevel: the phone push follows the item. Message and inbox
// push; off does not, because Trebi closes the item at once.
func TestPushFollowsLevel(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name   string
		levels notify.Levels
		kind   alerts.Kind
		pushes int
	}{
		{"message", notify.Levels{}, alerts.KindSkillCreated, 1},
		{"inbox", notify.Levels{Inbox: []string{"skill_created"}}, alerts.KindSkillCreated, 1},
		{"off", notify.Levels{Off: []string{"skill_created"}}, alerts.KindSkillCreated, 0},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			spy := &pushSpy{}
			layers := &groupLayers{}
			layers.set(tc.levels)
			svc, _ := routeSvcLayers(t, alerts.Options{Push: spy, PushAllowed: yes, People: household(), Devices: (fakePhones{"fritz": {phone("cli_f1")}}).devices()}, layers, &sendWorker{token: "test-token-0000"}, nil)
			if _, err := svc.Raise(context.Background(), alerts.RaiseOpts{Kind: tc.kind, Subject: "run/1", Title: "A skill", RunID: "run1"}); err != nil {
				t.Fatal(err)
			}
			svc.Tick(context.Background())
			spy.mu.Lock()
			defer spy.mu.Unlock()
			if len(spy.sent) != tc.pushes {
				t.Fatalf("pushes %d, want %d", len(spy.sent), tc.pushes)
			}
		})
	}
}

func TestRaiseOffClosesOpenItem(t *testing.T) {
	t.Parallel()
	layers := &groupLayers{}
	svc, st := routeSvcLayers(t, alerts.Options{}, layers, &sendWorker{token: "test-token-0000"}, nil)
	ctx := context.Background()
	opts := alerts.RaiseOpts{Kind: alerts.KindUsageWarning, Subject: "usage/p1", Title: "claude is at 80%"}
	id, err := svc.Raise(ctx, opts)
	if err != nil {
		t.Fatal(err)
	}
	if item, _ := svc.Get(ctx, id); item.Done {
		t.Fatalf("item closed at message level: %+v", item)
	}
	layers.set(notify.Levels{Off: []string{"usage"}})
	if again, err := svc.Raise(ctx, opts); err != nil || again != id {
		t.Fatalf("raise %q %v", again, err)
	}
	item, err := svc.Get(ctx, id)
	if err != nil || !item.Done || item.DoneBy != alerts.DoneByOff || item.Title != "claude is at 80% (2×)" {
		t.Fatalf("item %+v %v", item, err)
	}
	if got := busAttrs(t, st, "alert.suppressed"); len(got) != 1 || got[0]["reason"] != "off" {
		t.Fatalf("suppressed %v", got)
	}
}

func busAttrs(t *testing.T, st *store.Store, topic string) []map[string]string {
	t.Helper()
	events, err := st.ListBus(context.Background(), 0, []string{topic}, 50)
	if err != nil {
		t.Fatal(err)
	}
	var out []map[string]string
	for _, ev := range events {
		var attrs map[string]string
		_ = json.Unmarshal(ev.Attrs, &attrs)
		out = append(out, attrs)
	}
	return out
}

// railSvc is routeSvc for the order of a person: no layer sets a route,
// and the household is the people.
func railSvc(t *testing.T, opts alerts.Options, w *sendWorker, ch *chanSender) (*alerts.Service, *store.Store) {
	t.Helper()
	return railSvcLayers(t, opts, testLayers{}, w, ch)
}

// railSvcLayers is railSvc with the layers of the caller.
func railSvcLayers(t *testing.T, opts alerts.Options, layers notify.Layers, w *sendWorker, ch *chanSender) (*alerts.Service, *store.Store) {
	t.Helper()
	if opts.People == nil {
		opts.People = household()
	}
	return routeSvcLayers(t, opts, layers, w, ch)
}

// railRow is one row of the people of an item, as the store holds it.
type railRow struct {
	person, state string
	step          int
	nextAt, seenV string
}

// railRows lists the rows of the people of an item, in name order.
func railRows(t *testing.T, st *store.Store, itemID string) []railRow {
	t.Helper()
	rows, err := st.DB().Query(`SELECT person, state, step, COALESCE(next_at,''), COALESCE(seen_via,'') FROM inbox_people WHERE inbox_id=? ORDER BY person`, itemID)
	if err != nil {
		t.Fatal(err)
	}
	defer rows.Close()
	var out []railRow
	for rows.Next() {
		var r railRow
		if err := rows.Scan(&r.person, &r.state, &r.step, &r.nextAt, &r.seenV); err != nil {
			t.Fatal(err)
		}
		out = append(out, r)
	}
	if err := rows.Err(); err != nil {
		t.Fatal(err)
	}
	return out
}

// findRailRow gives the row of one person of an item, and false when the
// item does not name the person.
func findRailRow(t *testing.T, st *store.Store, itemID, person string) (railRow, bool) {
	t.Helper()
	for _, r := range railRows(t, st, itemID) {
		if strings.EqualFold(r.person, person) {
			return r, true
		}
	}
	return railRow{}, false
}

// railRowOf gives the row of one person of an item.
func railRowOf(t *testing.T, st *store.Store, itemID, person string) railRow {
	t.Helper()
	r, ok := findRailRow(t, st, itemID, person)
	if !ok {
		t.Fatalf("no row for %s on %s: %+v", person, itemID, railRows(t, st, itemID))
	}
	return r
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
	opts.Now = warmClock(opts.Now)
	return alerts.New(st, opts), st
}
