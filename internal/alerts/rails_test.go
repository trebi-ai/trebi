package alerts_test

import (
	"context"
	"encoding/json"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/trebi-ai/trebi/internal/alerts"
	"github.com/trebi-ai/trebi/internal/cloudlink"
	"github.com/trebi-ai/trebi/internal/notify"
	"github.com/trebi-ai/trebi/internal/store"
)

// railFixture is a service on the order of Fritz, with the push spy, the
// mail worker, the WhatsApp sender, and a clock that the test moves.
type railFixture struct {
	svc *alerts.Service
	st  *store.Store
	spy *pushSpy
	w   *sendWorker
	ch  *chanSender
	now time.Time
}

func (f *railFixture) tick() { f.svc.Tick(context.Background()) }

// advance moves the clock and runs one tick.
func (f *railFixture) advance(d time.Duration) {
	f.now = f.now.Add(d)
	f.tick()
}

// raise makes an item for Fritz with signals.
func (f *railFixture) raise(t *testing.T, kind alerts.Kind, sig alerts.Signals) string {
	t.Helper()
	id, err := f.svc.Raise(context.Background(), alerts.RaiseOpts{Kind: kind, Subject: "s/" + string(kind), Title: "An item", WorkspaceID: "ws",
		For: alerts.For{Person: "Fritz"}, Signals: sig, EndReason: "failed"})
	if err != nil {
		t.Fatal(err)
	}
	return id
}

func (f *railFixture) pushes() []cloudlink.Alert {
	f.spy.mu.Lock()
	defer f.spy.mu.Unlock()
	return slices.Clone(f.spy.sent)
}

// TestRailMovesDown: the app at once, WhatsApp after two hours, then the
// daily step that waits for the daily email.
func TestRailMovesDown(t *testing.T) {
	t.Parallel()
	// The time of the daily email is 00:00 UTC.
	f := newRailFixture(t, &notify.Rail{Order: []notify.RailStep{
		{Via: notify.ViaApp}, {Via: "whatsapp", After: 2 * time.Hour}, {Via: notify.ViaEmail, Daily: true},
	}, DailyAt: "00:00", Quiet: &notify.Quiet{From: "23:00", To: "01:00", Zone: "UTC"}}, fakePhones{"fritz": {phone("cli_f1")}}, yes)
	id := f.raise(t, alerts.KindWaiting, alerts.Signals{})
	// The app step runs in the tick of the raise.
	f.tick()
	if pushes := f.pushes(); len(pushes) != 1 || !slices.Equal(pushes[0].Clients, []string{"cli_f1"}) || pushes[0].MessageID != id {
		t.Fatalf("pushes %+v", pushes)
	}
	if row := railRowOf(t, f.st, id, "Fritz"); row.state != alerts.RailOpen || row.step != 1 || row.nextAt != railText(f.now.Add(2*time.Hour)) {
		t.Fatalf("row after the app step: %+v", row)
	}
	// Nothing moves before two hours.
	f.advance(90 * time.Minute)
	if len(f.pushes()) != 1 || len(f.ch.sent()) != 0 || len(f.w.sent()) != 0 {
		t.Fatalf("before two hours: pushes %d rows %d mails %d", len(f.pushes()), len(f.ch.sent()), len(f.w.sent()))
	}
	// WhatsApp after two hours.
	f.advance(30 * time.Minute)
	rows := f.ch.sent()
	if len(rows) != 1 || rows[0].Instance != "whatsapp" || rows[0].Room != "+1555" || rows[0].InboxID != id {
		t.Fatalf("channel rows %+v", rows)
	}
	// The daily step waits for the daily email at 00:00 UTC.
	midnight := railText(time.Date(2026, 12, 21, 0, 0, 0, 0, time.UTC))
	if row := railRowOf(t, f.st, id, "Fritz"); row.state != alerts.RailDaily || row.step != 2 || row.nextAt != midnight {
		t.Fatalf("row after WhatsApp: %+v", row)
	}
	if mails := f.w.sent(); len(mails) != 0 {
		t.Fatalf("a mail before the time of the person: %+v", mails)
	}
	f.advance(10 * time.Hour)
	if mails := f.w.sent(); len(mails) != 1 || !strings.Contains(mails[0].Subject, "1 item") {
		t.Fatalf("the daily email at the time of the person: %+v", mails)
	}
	f.advance(14 * time.Hour)
	if len(f.pushes()) != 1 || len(f.ch.sent()) != 1 || len(f.w.sent()) != 1 {
		t.Fatalf("a step ran again: pushes %d rows %d mails %d", len(f.pushes()), len(f.ch.sent()), len(f.w.sent()))
	}
	// The daily step was the last step: the row waits for nothing now.
	if row := railRowOf(t, f.st, id, "Fritz"); row.state != alerts.RailOpen || row.step != 3 || row.nextAt != "" {
		t.Fatalf("row after the daily email: %+v", row)
	}
	if got := deliveredOf(t, f.st, id, "Fritz"); !slices.Equal(got, []string{"app/0/ok", "whatsapp/1/queued", "email/2/queued"}) {
		t.Fatalf("delivered %v", got)
	}
}

// TestDailyOncePerDay: the daily email goes out at the time of the person,
// one time each day. An item that starts to wait later on the same day is
// in the mail of the next day.
func TestDailyOncePerDay(t *testing.T) {
	t.Parallel()
	f := newRailFixture(t, dailyRail(), fakePhones{"fritz": {phone("cli_f1")}}, yes)
	first := f.raise(t, alerts.KindWaiting, alerts.Signals{})
	f.tick()
	if row := railRowOf(t, f.st, first, "Fritz"); row.state != alerts.RailDaily || row.step != 0 {
		t.Fatalf("a daily first step: %+v", row)
	}
	// Before the time of the person, no mail.
	f.advance(30 * time.Minute)
	if mails := f.w.sent(); len(mails) != 0 {
		t.Fatalf("a mail before the time: %+v", mails)
	}
	// At the time, one mail with the item.
	f.advance(30 * time.Minute)
	mails := f.w.sent()
	if len(mails) != 1 || !strings.Contains(mails[0].Subject, "1 item") || !strings.Contains(mails[0].Text, "An item") {
		t.Fatalf("the daily email: %+v", mails)
	}
	if row := railRowOf(t, f.st, first, "Fritz"); row.state != alerts.RailOpen || row.step != 1 {
		t.Fatalf("the row after the daily email: %+v", row)
	}
	// An item that starts to wait later today gets no second mail today.
	late := f.raise(t, alerts.KindRunFailed, alerts.Signals{})
	f.tick()
	if row := railRowOf(t, f.st, late, "Fritz"); row.state != alerts.RailDaily {
		t.Fatalf("the late item does not wait for the daily email: %+v", row)
	}
	f.advance(8 * time.Hour)
	if mails = f.w.sent(); len(mails) != 1 {
		t.Fatalf("a second mail on the same day: %+v", mails)
	}
	// The mail of the next day holds that item.
	f.advance(16 * time.Hour)
	if mails = f.w.sent(); len(mails) != 2 || !strings.Contains(mails[1].Text, "An item") {
		t.Fatalf("the daily email of the next day: %+v", mails)
	}
	if row := railRowOf(t, f.st, late, "Fritz"); row.state != alerts.RailOpen && row.state != alerts.RailDone {
		t.Fatalf("the late item after its daily email: %+v", row)
	}
}

// TestDailySkipsSeen: an item that the person saw is not in the daily email.
// When the person saw each item, no mail goes out, and no mail goes out
// later on that day.
func TestDailySkipsSeen(t *testing.T) {
	t.Parallel()
	f := newRailFixture(t, dailyRail(), fakePhones{"fritz": {phone("cli_f1")}}, yes)
	seen := f.raise(t, alerts.KindWaiting, alerts.Signals{})
	open := f.raise(t, alerts.KindRunFailed, alerts.Signals{})
	f.tick()
	if err := f.svc.MarkSeen(context.Background(), seen, "Fritz", notify.ViaApp); err != nil {
		t.Fatal(err)
	}
	f.advance(time.Hour)
	if mails := f.w.sent(); len(mails) != 1 || !strings.Contains(mails[0].Subject, "1 item") {
		t.Fatalf("the daily email: %+v", mails)
	}
	// The mail records its step on the open item only.
	if slices.Contains(deliveredOf(t, f.st, seen, "Fritz"), "email/0/queued") || !slices.Contains(deliveredOf(t, f.st, open, "Fritz"), "email/0/queued") {
		t.Fatalf("the daily email went for the seen item %s and not for the open item %s", seen, open)
	}

	// Each item seen: no mail, and none later that day.
	g := newRailFixture(t, dailyRail(), fakePhones{"fritz": {phone("cli_f1")}}, yes)
	id := g.raise(t, alerts.KindWaiting, alerts.Signals{})
	g.tick()
	if err := g.svc.MarkSeen(context.Background(), id, "Fritz", notify.ViaApp); err != nil {
		t.Fatal(err)
	}
	g.advance(time.Hour)
	next := g.raise(t, alerts.KindRunFailed, alerts.Signals{})
	g.tick()
	g.advance(time.Hour)
	if mails := g.w.sent(); len(mails) != 0 {
		t.Fatalf("a mail on a day with each item seen: %+v", mails)
	}
	if row := railRowOf(t, g.st, next, "Fritz"); row.state != alerts.RailDaily {
		t.Fatalf("the item of the next day does not wait: %+v", row)
	}
}

// TestRailSeenStops: when the person sees the item on the app, the order
// stops. No later step runs.
func TestRailSeenStops(t *testing.T) {
	t.Parallel()
	f := newRailFixture(t, &notify.Rail{Order: []notify.RailStep{
		{Via: notify.ViaApp}, {Via: "whatsapp", After: 2 * time.Hour}, {Via: notify.ViaEmail, After: 3 * time.Hour},
	}}, fakePhones{"fritz": {phone("cli_f1")}}, yes)
	id := f.raise(t, alerts.KindWaiting, alerts.Signals{})
	f.tick()
	if len(f.pushes()) != 1 {
		t.Fatalf("pushes %+v", f.pushes())
	}
	frames, err := f.st.ListBus(context.Background(), 0, []string{"inbox.updated"}, 50)
	if err != nil {
		t.Fatal(err)
	}
	before := len(frames)
	if err := f.svc.MarkSeen(context.Background(), id, "FRITZ", notify.ViaApp); err != nil {
		t.Fatal(err)
	}
	if row := railRowOf(t, f.st, id, "Fritz"); row.state != alerts.RailSeen || row.seenV != "app" || row.nextAt != "" {
		t.Fatalf("row after seen: %+v", row)
	}
	f.advance(4 * time.Hour)
	if len(f.pushes()) != 1 || len(f.ch.sent()) != 0 || len(f.w.sent()) != 0 {
		t.Fatalf("a step ran after seen: pushes %d rows %d mails %d", len(f.pushes()), len(f.ch.sent()), len(f.w.sent()))
	}
	frames, err = f.st.ListBus(context.Background(), 0, []string{"inbox.updated"}, 50)
	if err != nil || len(frames) != before+1 || !strings.Contains(string(frames[len(frames)-1].Attrs), `"op":"update"`) || frames[len(frames)-1].ID != id {
		t.Fatalf("inbox.updated frames %+v %v, want one more update frame of %s", frames, err, id)
	}
	// A second seen changes nothing and writes no frame.
	if err := f.svc.MarkSeen(context.Background(), id, "Fritz", notify.ViaApp); err != nil {
		t.Fatal(err)
	}
	if frames, _ = f.st.ListBus(context.Background(), 0, []string{"inbox.updated"}, 50); len(frames) != before+1 {
		t.Fatalf("a second seen wrote a frame: %+v", frames)
	}
}

// TestRailReplySeen: a reply in the chat to a question marks the row of the
// person seen. The item stays open, and no later step runs.
func TestRailReplySeen(t *testing.T) {
	t.Parallel()
	f := newRailFixture(t, nil, fakePhones{"emma": {phone("cli_e1")}}, yes)
	people := household()
	people.byWS["ws"][1].Notify = &notify.Rail{Order: []notify.RailStep{{Via: notify.ViaApp}, {Via: notify.ViaEmail, After: 2 * time.Hour}}}
	svc, st := railSvcLayers(t, alerts.Options{Push: f.spy, PushAllowed: yes, Devices: (fakePhones{"emma": {phone("cli_e1")}}).devices(),
		People: people, Now: func() time.Time { return f.now }}, testLayers{}, f.w, nil)
	ctx := context.Background()
	const id = "qs_01reply"
	attrs := map[string]string{"workspace_id": "ws", "owner_id": "jb_00000000c3", "to": "Emma", "instance": "con_wa", "room": "dm",
		"conversation_id": "c1", "text": "Which card?", "status": "open"}
	if _, err := st.Append(ctx, store.BusEvent{Topic: "question.created", Entity: "question", EntityID: id, Action: "created", Revision: 1, Attrs: attrs}); err != nil {
		t.Fatal(err)
	}
	svc.Tick(ctx)
	items, _ := listAll(ctx, svc, alerts.ListOpts{InboxFilter: alerts.InboxFilter{Kind: alerts.InboxRequest}})
	if len(items) != 1 || len(f.pushes()) != 1 {
		t.Fatalf("items %+v pushes %+v", items, f.pushes())
	}
	itemID := items[0].ID
	attrs["replied"] = "1"
	raw, err := json.Marshal(attrs)
	if err != nil {
		t.Fatal(err)
	}
	svc.HandleEvent(ctx, store.StreamEvent{Topic: "question.updated", Entity: "question", ID: id, Action: "updated", Attrs: raw})
	if row := railRowOf(t, st, itemID, "Emma"); row.state != alerts.RailSeen || row.seenV != "con_wa" {
		t.Fatalf("row after the reply: %+v", row)
	}
	f.advance(3 * time.Hour)
	if got, _ := listAll(ctx, svc, alerts.ListOpts{InboxFilter: alerts.InboxFilter{Kind: alerts.InboxRequest}}); len(got) != 1 || got[0].Done {
		t.Fatalf("the reply closed the item: %+v", got)
	}
	if len(f.w.sent()) != 0 {
		t.Fatalf("a mail went out after the reply: %+v", f.w.sent())
	}
}

// TestRailQuietHours: in the quiet hours of a person, a normal item waits
// for the end, an urgent item goes at once with sound, and a step on a
// connection of an urgent item goes at once too. A group that the person
// made quiet sends a silent push.
func TestRailQuietHours(t *testing.T) {
	t.Parallel()
	night := &notify.Quiet{From: "22:00", To: "07:00", Zone: "UTC"}
	for _, tc := range []struct {
		name    string
		rail    *notify.Rail
		kind    alerts.Kind
		signals alerts.Signals
		hour    int
		pushes  int
		silent  bool
		rows    int
		nextAt  string
	}{
		{name: "a normal item waits for the end of the quiet hours", rail: &notify.Rail{Order: []notify.RailStep{{Via: notify.ViaApp}}, Quiet: night},
			kind: alerts.KindWaiting, hour: 23, nextAt: "2026-12-21T07:00:00.000000000Z"},
		{name: "an urgent item goes at once with sound", rail: &notify.Rail{Order: []notify.RailStep{{Via: notify.ViaApp}}, Quiet: night},
			kind: alerts.KindWaiting, signals: alerts.Signals{Payment: true}, hour: 23, pushes: 1},
		{name: "an urgent item on a connection goes at once", rail: &notify.Rail{Order: []notify.RailStep{{Via: "whatsapp"}}, Quiet: night},
			kind: alerts.KindMachineDown, hour: 23, rows: 1},
		{name: "a normal item on a connection waits for the end", rail: &notify.Rail{Order: []notify.RailStep{{Via: "whatsapp"}}, Quiet: night},
			kind: alerts.KindWaiting, hour: 23, nextAt: "2026-12-21T07:00:00.000000000Z"},
		{name: "a quiet group sends a silent push", rail: &notify.Rail{Order: []notify.RailStep{{Via: notify.ViaApp}}, Groups: map[notify.Group]notify.GroupMode{notify.GroupNeedsYou: notify.ModeQuiet}},
			kind: alerts.KindWaiting, hour: 12, pushes: 1, silent: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			f := newRailFixture(t, tc.rail, fakePhones{"fritz": {phone("cli_f1")}}, yes)
			f.now = time.Date(2026, 12, 20, tc.hour, 0, 0, 0, time.UTC)
			id := f.raise(t, tc.kind, tc.signals)
			f.tick()
			pushes, rows := f.pushes(), f.ch.sent()
			if len(pushes) != tc.pushes || len(rows) != tc.rows {
				t.Fatalf("pushes %+v rows %+v", pushes, rows)
			}
			if len(pushes) == 1 && pushes[0].Silent != tc.silent {
				t.Fatalf("silent = %v, want %v", pushes[0].Silent, tc.silent)
			}
			row := railRowOf(t, f.st, id, "Fritz")
			switch {
			case tc.nextAt != "" && (row.state != alerts.RailOpen || row.nextAt != tc.nextAt):
				t.Fatalf("row %+v, want a step at %s", row, tc.nextAt)
			case tc.nextAt == "" && row.nextAt != "":
				t.Fatalf("row %+v waits for a step", row)
			}
			if tc.nextAt != "" {
				// The step runs when the quiet hours end.
				f.now = time.Date(2026, 12, 21, 7, 0, 0, 0, time.UTC)
				f.tick()
				if got := len(f.pushes()) + len(f.ch.sent()); got != 1 {
					t.Fatalf("after the quiet hours: pushes %d rows %d", len(f.pushes()), len(f.ch.sent()))
				}
			}
		})
	}
}

// TestUrgent: one row per rule, with the rule on and off. A blocker or a
// critical item is always urgent.
func TestUrgent(t *testing.T) {
	t.Parallel()
	now := time.Date(2026, 12, 20, 12, 0, 0, 0, time.UTC)
	deadline := func(d time.Duration) *time.Time {
		at := now.Add(d)
		return &at
	}
	all := notify.DefaultUrgent()
	none := notify.UrgentRules{}
	for _, tc := range []struct {
		name   string
		rules  notify.UrgentRules
		kind   alerts.Kind
		signal alerts.Signals
		urgent bool
	}{
		{name: "no signal", rules: all, kind: alerts.KindWaiting, signal: alerts.Signals{}},
		{name: "a payment with the rule on", rules: all, kind: alerts.KindWaiting, signal: alerts.Signals{Payment: true}, urgent: true},
		{name: "a payment with the rule off", rules: notify.UrgentRules{Deadline: true}, kind: alerts.KindWaiting, signal: alerts.Signals{Payment: true}},
		{name: "a deadline in one hour", rules: all, kind: alerts.KindWaiting, signal: alerts.Signals{DeadlineAt: deadline(time.Hour)}, urgent: true},
		{name: "a deadline in three hours", rules: all, kind: alerts.KindWaiting, signal: alerts.Signals{DeadlineAt: deadline(3 * time.Hour)}},
		{name: "a deadline in the past", rules: all, kind: alerts.KindWaiting, signal: alerts.Signals{DeadlineAt: deadline(-time.Minute)}, urgent: true},
		{name: "a deadline with the rule off", rules: notify.UrgentRules{Payment: true}, kind: alerts.KindWaiting, signal: alerts.Signals{DeadlineAt: deadline(time.Hour)}},
		{name: "a new person", rules: all, kind: alerts.KindWaiting, signal: alerts.Signals{NewPerson: true}, urgent: true},
		{name: "a new person with the rule off", rules: notify.UrgentRules{Payment: true}, kind: alerts.KindWaiting, signal: alerts.Signals{NewPerson: true}},
		{name: "the agent says so", rules: all, kind: alerts.KindWaiting, signal: alerts.Signals{AgentUrgent: true}, urgent: true},
		{name: "the agent says so with the rule off", rules: notify.UrgentRules{Payment: true}, kind: alerts.KindWaiting, signal: alerts.Signals{AgentUrgent: true}},
		{name: "a blocker is always urgent", rules: none, kind: alerts.KindAuthMissing, urgent: true},
		{name: "a critical item is always urgent", rules: none, kind: alerts.KindMachineDown, urgent: true},
		{name: "an error is not urgent by itself", rules: none, kind: alerts.KindRunFailed},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			spec, _ := alerts.Lookup(tc.kind)
			it := alerts.InboxItem{Kind: spec.InboxKind, AlertKind: string(tc.kind), Signals: tc.signal}
			if got := alerts.Urgent(tc.rules, it, now); got != tc.urgent {
				t.Errorf("Urgent = %v, want %v", got, tc.urgent)
			}
		})
	}
}

// TestRailAppNoPushPlan: with no plan for a push, the app step sends no
// frame. The item is in the Inbox, and the email step runs at once. A
// phone with no cloud client id gives the same.
func TestRailAppNoPushPlan(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name    string
		allowed func() bool
		phones  fakePhones
	}{
		{"no plan", func() bool { return false }, fakePhones{"fritz": {phone("cli_f1")}}},
		{"a phone with no cloud client id", yes, fakePhones{"fritz": {{Name: "a direct phone"}}}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			f := newRailFixture(t, nil, tc.phones, tc.allowed)
			id := f.raise(t, alerts.KindWaiting, alerts.Signals{})
			f.tick()
			if len(f.pushes()) != 0 {
				t.Fatalf("pushes %+v", f.pushes())
			}
			sends := f.w.sent()
			if len(sends) != 1 || !slices.Equal(sends[0].To, []string{"fritz@x.io"}) {
				t.Fatalf("the email step did not run at once: %+v", sends)
			}
			if item, err := f.svc.Get(context.Background(), id); err != nil || item.Done {
				t.Fatalf("the item is not in the Inbox: %+v %v", item, err)
			}
			// The default order of a person who cannot get a push is the email alone.
			if got := deliveredOf(t, f.st, id, "Fritz"); !slices.Equal(got, []string{"email/0/queued"}) {
				t.Fatalf("delivered %v", got)
			}
		})
	}
}

// TestRailAppTakesApprovalAndRequest: the cloud takes a push for an
// approval or a request item only. Another item is in the Inbox of the
// app, and the next step runs at once.
func TestRailAppTakesApprovalAndRequest(t *testing.T) {
	t.Parallel()
	f := newRailFixture(t, nil, fakePhones{"fritz": {phone("cli_f1")}}, yes)
	id := f.raise(t, alerts.KindRunFailed, alerts.Signals{})
	f.tick()
	if len(f.pushes()) != 0 || len(f.w.sent()) != 1 {
		t.Fatalf("pushes %+v mails %d", f.pushes(), len(f.w.sent()))
	}
	if got := deliveredOf(t, f.st, id, "Fritz"); !slices.Equal(got, []string{"app/0/skipped", "email/1/queued"}) {
		t.Fatalf("delivered %v", got)
	}
}

// TestAppNoticeFollowsOrder: a notice of an app pushes first, as a request, then goes by email.
func TestAppNoticeFollowsOrder(t *testing.T) {
	t.Parallel()
	f := newRailFixture(t, nil, fakePhones{"fritz": {phone("cli_f1")}}, yes)
	id := f.raise(t, alerts.KindAppNotice, alerts.Signals{})
	f.tick()
	if pushes := f.pushes(); len(pushes) != 1 || pushes[0].Kind != "request" || pushes[0].MessageID != id || len(f.w.sent()) != 0 {
		t.Fatalf("the app step: pushes %+v mails %d", pushes, len(f.w.sent()))
	}
	f.advance(30 * time.Minute)
	if got := deliveredOf(t, f.st, id, "Fritz"); !slices.Equal(got, []string{"app/0/ok", "email/1/queued"}) {
		t.Fatalf("delivered %v", got)
	}
}

// TestDefaultRailUsed: a person with no order and a phone gets the app at
// once, then email after 30 minutes. A person with no phone gets email at
// once.
func TestDefaultRailUsed(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name   string
		phones fakePhones
	}{
		{"a phone", fakePhones{"fritz": {phone("cli_f1")}}},
		{"no phone", fakePhones{}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			f := newRailFixture(t, nil, tc.phones, yes)
			id := f.raise(t, alerts.KindWaiting, alerts.Signals{})
			f.tick()
			if len(tc.phones) == 0 {
				if len(f.pushes()) != 0 || len(f.w.sent()) != 1 {
					t.Fatalf("pushes %+v mails %d, want no push and the mail at once", f.pushes(), len(f.w.sent()))
				}
				return
			}
			if len(f.pushes()) != 1 || len(f.w.sent()) != 0 {
				t.Fatalf("pushes %+v mails %d", f.pushes(), len(f.w.sent()))
			}
			if row := railRowOf(t, f.st, id, "Fritz"); row.step != 1 || row.nextAt != railText(f.now.Add(30*time.Minute)) {
				t.Fatalf("row %+v", row)
			}
			f.advance(29 * time.Minute)
			if len(f.w.sent()) != 0 {
				t.Fatalf("the mail ran before 30 minutes")
			}
			f.advance(time.Minute)
			if sends := f.w.sent(); len(sends) != 1 || !slices.Equal(sends[0].To, []string{"fritz@x.io"}) {
				t.Fatalf("the mail did not run after 30 minutes: %+v", sends)
			}
		})
	}
}

// TestRailGroupModes: a group that the person turned off gives no order,
// and a group in the daily email starts in the daily state.
func TestRailGroupModes(t *testing.T) {
	t.Parallel()
	f := newRailFixture(t, &notify.Rail{Order: []notify.RailStep{{Via: notify.ViaApp}},
		Groups: map[notify.Group]notify.GroupMode{notify.GroupUsage: notify.ModeOff, notify.GroupHealth: notify.ModeDaily}},
		fakePhones{"fritz": {phone("cli_f1")}}, yes)
	off := f.raise(t, alerts.KindUsageWarning, alerts.Signals{})
	if row := railRowOf(t, f.st, off, "Fritz"); row.state != alerts.RailDone || row.nextAt != "" {
		t.Fatalf("a group that is off: %+v", row)
	}
	daily := f.raise(t, alerts.KindAuthMissing, alerts.Signals{})
	if row := railRowOf(t, f.st, daily, "Fritz"); row.state != alerts.RailDaily || row.nextAt != "" {
		t.Fatalf("a group in the daily email: %+v", row)
	}
	f.tick()
	if len(f.pushes()) != 0 {
		t.Fatalf("pushes %+v", f.pushes())
	}
}

// TestRailDoneOnClose: a closed item ends the order of each of its people,
// by a close and by an auto-resolve.
func TestRailDoneOnClose(t *testing.T) {
	t.Parallel()
	f := newRailFixture(t, &notify.Rail{Order: []notify.RailStep{{Via: notify.ViaApp}, {Via: notify.ViaEmail, After: time.Hour}}},
		fakePhones{"fritz": {phone("cli_f1")}}, yes)
	closed := f.raise(t, alerts.KindWaiting, alerts.Signals{})
	if err := f.svc.Close(context.Background(), closed, "auto"); err != nil {
		t.Fatal(err)
	}
	if row := railRowOf(t, f.st, closed, "Fritz"); row.state != alerts.RailDone {
		t.Fatalf("row after a close: %+v", row)
	}
	resolved, err := f.svc.Raise(context.Background(), alerts.RaiseOpts{Kind: alerts.KindWaiting, Subject: "run/r9", RunID: "r9", Title: "Agent waiting", WorkspaceID: "ws",
		For: alerts.For{Person: "Fritz"}})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := f.st.Append(context.Background(), store.BusEvent{Topic: "session.state", Attrs: map[string]string{"run_id": "r9", "state": "running"}}); err != nil {
		t.Fatal(err)
	}
	f.tick()
	if item, _ := f.svc.Get(context.Background(), resolved); item == nil || !item.Done {
		t.Fatalf("the item did not auto-resolve: %+v", item)
	}
	if row := railRowOf(t, f.st, resolved, "Fritz"); row.state != alerts.RailDone || row.nextAt != "" {
		t.Fatalf("row after an auto-resolve: %+v", row)
	}
	// The sweep sends nothing for a closed item, even when its row is due.
	if _, err := f.st.DB().Exec(`UPDATE inbox_people SET state=?, next_at=? WHERE inbox_id=?`, alerts.RailOpen, railText(f.now), closed); err != nil {
		t.Fatal(err)
	}
	f.tick()
	if len(f.pushes()) != 0 || len(f.w.sent()) != 0 {
		t.Fatalf("a closed item got a step: pushes %+v mails %d", f.pushes(), len(f.w.sent()))
	}
}

// TestMarkSeenByAdmins: a read at the machine marks the admin persons of
// the items seen, where the machine saw them. Many items give one frame.
func TestMarkSeenByAdmins(t *testing.T) {
	t.Parallel()
	f := newRailFixture(t, &notify.Rail{Order: []notify.RailStep{{Via: notify.ViaEmail, After: time.Hour}}}, fakePhones{}, yes)
	people := household()
	people.byWS["ws"][0].Notify = &notify.Rail{Order: []notify.RailStep{{Via: notify.ViaEmail, After: time.Hour}}}
	emma := people.byWS["ws"][1]
	emma.Notify = &notify.Rail{Order: []notify.RailStep{{Via: notify.ViaEmail, After: time.Hour}}}
	ctx := context.Background()
	var ids []string
	for _, who := range []alerts.For{{Person: "Fritz"}, {Person: "Emma"}, {}} {
		id, err := f.svc.Raise(ctx, alerts.RaiseOpts{Kind: alerts.KindRequest, Subject: "request/" + strings.Join(ids, ","), Title: "Decide", WorkspaceID: "ws", For: who})
		if err != nil {
			t.Fatal(err)
		}
		ids = append(ids, id)
	}
	before := len(busEvents(t, f.st, "inbox.updated"))
	if err := f.svc.MarkSeenByAdminsAll(ctx, ids, alerts.ViaMachine); err != nil {
		t.Fatal(err)
	}
	for i, id := range ids {
		row, fritz := findRailRow(t, f.st, id, "Fritz")
		emmaRow, emma := findRailRow(t, f.st, id, "Emma")
		switch i {
		case 0: // Fritz only
			if !fritz || row.state != alerts.RailSeen || row.seenV != "machine" || emma {
				t.Fatalf("item 0: Fritz %+v %v, Emma %+v %v", row, fritz, emmaRow, emma)
			}
		case 1: // Emma is a member: an admin at the machine does not see the item for her.
			if !emma || emmaRow.state != alerts.RailOpen || fritz {
				t.Fatalf("item 1: Fritz %+v %v, Emma %+v %v", row, fritz, emmaRow, emma)
			}
		case 2: // the admins: Fritz
			if !fritz || row.state != alerts.RailSeen || row.seenV != "machine" {
				t.Fatalf("item 2: %+v %v", row, fritz)
			}
		}
	}
	// One frame for the two items that name an admin.
	frames := busEvents(t, f.st, "inbox.updated")
	if len(frames) != before+1 || !strings.Contains(string(frames[len(frames)-1].Attrs), `"count":2`) {
		t.Fatalf("inbox.updated frames %+v, want one frame for two items", frames)
	}
}

// newRailFixture gives Fritz the order rail, and the phones of phones.
func newRailFixture(t *testing.T, rail *notify.Rail, phones fakePhones, pushAllowed func() bool) *railFixture {
	t.Helper()
	people := household()
	fritz := people.byWS["ws"][0]
	fritz.IDs = append(slices.Clone(fritz.IDs), "whatsapp:+1555")
	fritz.Notify = rail
	people.byWS["ws"][0] = fritz
	f := &railFixture{spy: &pushSpy{}, w: &sendWorker{token: "test-token-0000"}, ch: &chanSender{}, now: time.Date(2026, 12, 20, 12, 0, 0, 0, time.UTC)}
	f.svc, f.st = railSvcLayers(t, alerts.Options{
		Push: f.spy, PushAllowed: pushAllowed, Devices: phones.devices(), People: people,
		Now: func() time.Time { return f.now },
	}, testLayers{}, f.w, f.ch)
	return f
}

// railText is the text of a step time in the store.
func railText(t time.Time) string { return t.UTC().Format("2006-01-02T15:04:05.000000000Z") }

// deliveredOf lists "channel/index/status" of the alert.delivered frames
// of one item and person, in order.
func deliveredOf(t *testing.T, st *store.Store, itemID, person string) []string {
	t.Helper()
	var out []string
	for _, ev := range delivered(t, st) {
		if ev.ID != itemID || !strings.Contains(string(ev.Attrs), `"person":"`+person+`"`) {
			continue
		}
		var a struct {
			Channel, Index, Status string
		}
		if err := json.Unmarshal(ev.Attrs, &a); err != nil {
			t.Fatal(err)
		}
		out = append(out, a.Channel+"/"+a.Index+"/"+a.Status)
	}
	return out
}

// dailyRail is an order with the daily email only. The zone is UTC, so the
// clock of the fixture (12:00 UTC) and the time of the person agree on each
// machine.
func dailyRail() *notify.Rail {
	return &notify.Rail{Order: []notify.RailStep{{Via: notify.ViaEmail, Daily: true}}, DailyAt: "13:00",
		Quiet: &notify.Quiet{From: "22:00", To: "07:00", Zone: "UTC"}}
}
