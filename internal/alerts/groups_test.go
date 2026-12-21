package alerts_test

import (
	"context"
	"encoding/json"
	"fmt"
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

func TestDeliverOtherKindSends(t *testing.T) {
	t.Parallel()
	w := &sendWorker{token: "test-token-0000"}
	layers := &groupLayers{testLayers: testLayers{route: []notify.Step{{Via: "email", To: "ops@example.com"}}}}
	layers.set(notify.Levels{Inbox: []string{"usage"}})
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

// TestDeliverInboxLevelNextStep: a route that fails at step 0 stops at once
// when the level is inbox by then.
func TestDeliverInboxLevelNextStep(t *testing.T) {
	t.Parallel()
	w := &sendWorker{token: "test-token-0000"}
	ch := &chanSender{fail: true}
	route := []notify.Step{{Via: "whatsapp", To: "+1555"}, {Via: "email", To: "ops@example.com"}}
	layers := &groupLayers{testLayers: testLayers{route: route}}
	svc, _ := routeSvcLayers(t, alerts.Options{}, layers, w, ch)
	ctx := context.Background()
	if _, err := svc.Raise(ctx, alerts.RaiseOpts{Kind: alerts.KindWaiting, RunID: "r1", Title: "wait"}); err != nil {
		t.Fatal(err)
	}
	layers.set(notify.Levels{Inbox: []string{"needs_you"}})
	settle(ctx, svc)
	if len(w.sent()) != 0 {
		t.Fatalf("email ran after the level went to inbox: %d", len(w.sent()))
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

func TestRaiseOffCreatesDoneItem(t *testing.T) {
	t.Parallel()
	w := &sendWorker{token: "test-token-0000"}
	spy := &pushSpy{}
	layers := &groupLayers{}
	layers.set(notify.Levels{Off: []string{"pause_ended"}})
	svc, st := routeSvcLayers(t, alerts.Options{Push: spy}, layers, w, nil)
	ctx := context.Background()
	id, err := svc.Raise(ctx, alerts.RaiseOpts{Kind: alerts.KindPauseEnded, Subject: "pause-ended/p1", Title: "claude resumed"})
	if err != nil {
		t.Fatal(err)
	}
	svc.Consume(ctx)
	item, err := svc.Get(ctx, id)
	if err != nil || !item.Done || item.DoneBy != alerts.DoneByOff || item.Delivery != alerts.DeliveryOff {
		t.Fatalf("item %+v %v", item, err)
	}
	if got := busAttrs(t, st, "inbox.created"); len(got) != 1 || got[0]["status"] != "done" {
		t.Fatalf("inbox.created %v", got)
	}
	if got := busAttrs(t, st, "alert.raised"); len(got) != 1 || got[0]["level"] != "off" {
		t.Fatalf("alert.raised %v", got)
	}
	if len(w.sent()) != 0 || len(spy.sent) != 0 || len(deliveredAttrs(t, st)) != 0 {
		t.Fatalf("sent mail %d push %d delivered %v", len(w.sent()), len(spy.sent), deliveredAttrs(t, st))
	}
}

func TestRaiseOffDedupesToday(t *testing.T) {
	t.Parallel()
	layers := &groupLayers{}
	layers.set(notify.Levels{Off: []string{"pause_ended"}})
	svc, st := routeSvcLayers(t, alerts.Options{}, layers, &sendWorker{token: "test-token-0000"}, nil)
	ctx := context.Background()
	var ids []string
	for range 3 {
		id, err := svc.Raise(ctx, alerts.RaiseOpts{Kind: alerts.KindPauseEnded, Subject: "pause-ended/p1", Title: "claude resumed"})
		if err != nil {
			t.Fatal(err)
		}
		ids = append(ids, id)
	}
	if ids[0] == "" || ids[1] != ids[0] || ids[2] != ids[0] {
		t.Fatalf("ids %v", ids)
	}
	items, _ := listAll(ctx, svc, alerts.ListOpts{})
	if len(items) != 1 || items[0].Title != "claude resumed (3×)" || !items[0].Done {
		t.Fatalf("items %+v", items)
	}
	got := busAttrs(t, st, "alert.suppressed")
	if len(got) != 2 || got[0]["reason"] != "dedupe" || got[1]["reason"] != "dedupe" {
		t.Fatalf("suppressed %v", got)
	}
}

func TestRaiseOffClosesOpenItem(t *testing.T) {
	t.Parallel()
	layers := &groupLayers{}
	svc, st := routeSvcLayers(t, alerts.Options{}, layers, &sendWorker{token: "test-token-0000"}, nil)
	ctx := context.Background()
	opts := alerts.RaiseOpts{Kind: alerts.KindPauseEnded, Subject: "pause-ended/p1", Title: "claude resumed"}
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
	if err != nil || !item.Done || item.DoneBy != alerts.DoneByOff || item.Title != "claude resumed (2×)" {
		t.Fatalf("item %+v %v", item, err)
	}
	if got := busAttrs(t, st, "alert.suppressed"); len(got) != 1 || got[0]["reason"] != "off" {
		t.Fatalf("suppressed %v", got)
	}
}

func TestSyncDoctorOffClosesItems(t *testing.T) {
	t.Parallel()
	layers := &groupLayers{}
	svc, _ := routeSvcLayers(t, alerts.Options{}, layers, nil, nil)
	ctx := context.Background()
	finding := []alerts.DoctorFinding{{ID: "harness-update-failed-claude", Severity: "warn", Message: "claude: the update failed"}}
	svc.SyncDoctor(ctx, finding)
	items, _ := listAll(ctx, svc, alerts.ListOpts{})
	if len(items) != 1 || items[0].Done {
		t.Fatalf("items %+v", items)
	}
	layers.set(notify.Levels{Off: []string{"doctor"}})
	svc.SyncDoctor(ctx, finding)
	items, _ = listAll(ctx, svc, alerts.ListOpts{})
	if len(items) != 1 || !items[0].Done {
		t.Fatalf("open item stays: %+v", items)
	}
	svc.SyncDoctor(ctx, []alerts.DoctorFinding{{ID: "other", Severity: "warn", Message: "another problem"}})
	if items, _ = listAll(ctx, svc, alerts.ListOpts{}); len(items) != 1 {
		t.Fatalf("a new item opens while doctor is off: %+v", items)
	}
}

func TestKindStats(t *testing.T) {
	t.Parallel()
	svc, st := routeSvcLayers(t, alerts.Options{}, &groupLayers{}, nil, nil)
	ctx := context.Background()
	y, m, d := time.Now().In(time.Local).Date()
	midnight := time.Date(y, m, d, 0, 0, 0, 0, time.Local)
	for i, r := range []struct {
		topic string
		at    time.Time
		kind  string
	}{
		{"alert.raised", midnight.Add(-time.Second), "run_failed"},
		{"alert.raised", midnight, "run_failed"},
		{"alert.suppressed", midnight, "run_failed"},
		{"alert.raised", midnight, "pause_ended"},
		{"alert.delivered", midnight, "pause_ended"},
	} {
		if _, err := st.DB().Exec(`INSERT INTO event_log (event_id, topic, ts, attrs_json) VALUES (?, ?, ?, ?)`,
			fmt.Sprintf("e%d", i), r.topic, r.at.UTC().Format("2006-01-02T15:04:05.000000Z"), `{"kind":"`+r.kind+`"}`); err != nil {
			t.Fatal(err)
		}
	}
	for range 2 {
		if _, err := svc.Raise(ctx, alerts.RaiseOpts{Kind: alerts.KindUsageWarning, Subject: "u/1", Title: "Claude used 83%"}); err != nil {
			t.Fatal(err)
		}
	}
	got, err := svc.KindStats(ctx)
	if err != nil {
		t.Fatal(err)
	}
	if got["run_failed"].Today != 2 || got["pause_ended"].Today != 1 || got["usage_warning"].Today != 2 {
		t.Fatalf("today %+v", got)
	}
	if got["usage_warning"].LastTitle != "Claude used 83%" {
		t.Fatalf("last title %q", got["usage_warning"].LastTitle)
	}
	if _, ok := got["auth_missing"]; ok {
		t.Fatalf("kind with no alert has stats: %+v", got["auth_missing"])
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

// busEvents lists the frames of a topic, oldest first.
func busEvents(t *testing.T, st *store.Store, topic string) []store.StreamEvent {
	t.Helper()
	frames, err := st.ListBus(context.Background(), 0, []string{topic}, 50)
	if err != nil {
		t.Fatal(err)
	}
	return frames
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
	return alerts.New(st, opts), st
}
