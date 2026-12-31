package alerts_test

import (
	"maps"
	"os"

	"github.com/trebi-ai/trebi/internal/hometest"

	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"slices"
	"sort"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/trebi-ai/trebi/internal/alerts"
	"github.com/trebi-ai/trebi/internal/audience"
	"github.com/trebi-ai/trebi/internal/cloudlink"
	"github.com/trebi-ai/trebi/internal/email"
	"github.com/trebi-ai/trebi/internal/notify"
	"github.com/trebi-ai/trebi/internal/outbox"
	"github.com/trebi-ai/trebi/internal/requests"
	"github.com/trebi-ai/trebi/internal/runs"
	"github.com/trebi-ai/trebi/internal/secrets"
	"github.com/trebi-ai/trebi/internal/store"
	"github.com/trebi-ai/trebi/internal/storetest"
	"github.com/trebi-ai/trebi/internal/visor"
	"github.com/trebi-ai/trebi/internal/waittest"
	"github.com/trebi-ai/trebi/internal/workspaces"
)

// TestMain lets the test binary run as the holder of a visor session.
func TestMain(m *testing.M) {
	if code, ok := visor.Hold(os.Args); ok {
		os.Exit(code)
	}
	hometest.Main(m)
}

func TestRaiseInbox(t *testing.T) {
	t.Parallel()
	svc, st := testSvc(t, alerts.Options{})
	ctx := context.Background()

	id, err := svc.Raise(ctx, alerts.RaiseOpts{
		Kind: alerts.KindWaiting, Subject: "run/1", Title: "Agent waiting",
		Body: "approve?", Hint: "open attach", RunID: "run1", WorkspaceID: "ws", JobName: "job",
	})
	if err != nil {
		t.Fatal(err)
	}
	if id == "" {
		t.Fatal("empty id")
	}
	items, err := listAll(ctx, svc, alerts.ListOpts{Limit: 10})
	if err != nil || len(items) != 1 {
		t.Fatalf("%v %v", items, err)
	}
	if items[0].Revision != 1 {
		t.Fatalf("revision %d", items[0].Revision)
	}
	if len(items[0].Actions) != 1 || items[0].Actions[0].Kind != alerts.ActionOpenSession {
		t.Fatalf("actions: %+v", items[0].Actions)
	}
	got, err := svc.Get(ctx, id)
	if err != nil || got.Body != "approve?" {
		t.Fatalf("get: %+v %v", got, err)
	}
	events, err := st.ListBus(ctx, 0, []string{"alert"}, 10)
	if err != nil || len(events) < 1 {
		t.Fatalf("bus: %v %v", events, err)
	}
}

func TestDedupeAndCooldown(t *testing.T) {
	t.Parallel()
	svc, st := testSvc(t, alerts.Options{})
	ctx := context.Background()
	opts := alerts.RaiseOpts{Kind: alerts.KindRunFailed, Subject: "job/ws/demo", Title: "Run failed", EndReason: "failed"}
	id1, err := svc.Raise(ctx, opts)
	if err != nil || id1 == "" {
		t.Fatalf("%q %v", id1, err)
	}
	id2, err := svc.Raise(ctx, opts)
	if err != nil {
		t.Fatal(err)
	}
	if id2 != id1 {
		t.Fatalf("dedupe want %s got %s", id1, id2)
	}
	items, _ := listAll(ctx, svc, alerts.ListOpts{})
	if len(items) != 1 {
		t.Fatalf("items %d", len(items))
	}
	events, _ := st.ListBus(ctx, 0, []string{"alert.suppressed"}, 20)
	n := 0
	for _, ev := range events {
		if ev.Topic == "alert.suppressed" {
			n++
		}
	}
	if n != 1 {
		t.Fatalf("suppressed %d want 1 (events %v)", n, events)
	}
}

// TestLimitExceededSkippedWithBackup: a backup that takes the jobs makes no
// limit_exceeded item.
func TestLimitExceededSkippedWithBackup(t *testing.T) {
	t.Parallel()
	takes := true
	svc, st := testSvc(t, alerts.Options{BackupTakes: func(context.Context, string, string) bool { return takes }})
	ctx := context.Background()
	limit := func() {
		if _, err := st.Append(ctx, store.BusEvent{
			Topic: "harness.limit_exceeded", Entity: "harness", EntityID: "claude", Action: "updated",
			Attrs: map[string]string{"harness": "claude", "run_id": "r1"},
		}); err != nil {
			t.Fatal(err)
		}
		svc.Consume(ctx)
	}
	limit()
	if items, _ := listAll(ctx, svc, alerts.ListOpts{}); len(items) != 0 {
		t.Fatalf("items %v", items)
	}
	takes = false
	limit()
	items, _ := listAll(ctx, svc, alerts.ListOpts{})
	if len(items) != 1 || items[0].AlertKind != string(alerts.KindLimitExceeded) {
		t.Fatalf("items %v", items)
	}
}

func TestAutoResolve(t *testing.T) {
	t.Parallel()
	svc, st := testSvc(t, alerts.Options{})
	ctx := context.Background()
	id, err := svc.Raise(ctx, alerts.RaiseOpts{
		Kind: alerts.KindWaiting, Subject: "run/r1", Title: "Agent waiting", RunID: "r1",
	})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := st.Append(ctx, store.BusEvent{
		Topic: "session.state",
		Attrs: map[string]string{"run_id": "r1", "state": "running"},
	}); err != nil {
		t.Fatal(err)
	}
	svc.Consume(ctx)
	got, err := svc.Get(ctx, id)
	if err != nil {
		t.Fatal(err)
	}
	if got.DoneBy != alerts.DoneBySystem {
		t.Fatalf("status %s", got.DoneBy)
	}
}

func TestConsumeRunFailed(t *testing.T) {
	t.Parallel()
	svc, st := testSvc(t, alerts.Options{})
	ctx := context.Background()
	if _, err := st.Append(ctx, store.BusEvent{
		Topic: "run.failed", Entity: "run", EntityID: "run1", Action: "updated",
		Attrs: map[string]string{"end_reason": "failed", "status": "failed", "job_id": "jb_00000000d1", "job_name": "demo", "workspace": "ws"},
	}); err != nil {
		t.Fatal(err)
	}
	svc.Consume(ctx)
	items, err := listAll(ctx, svc, alerts.ListOpts{})
	if err != nil || len(items) != 1 {
		t.Fatalf("%v %v", items, err)
	}
	if items[0].AlertKind != string(alerts.KindRunFailed) {
		t.Fatalf("kind %s", items[0].AlertKind)
	}
	// kill never pages
	if _, err := st.Append(ctx, store.BusEvent{
		Topic: "run.failed", Entity: "run", EntityID: "run2", Action: "updated",
		Attrs: map[string]string{"end_reason": "kill", "status": "failed", "job_id": "jb_00000000d1", "job_name": "demo", "workspace": "ws"},
	}); err != nil {
		t.Fatal(err)
	}
	svc.Consume(ctx)
	items, _ = listAll(ctx, svc, alerts.ListOpts{})
	if len(items) != 1 {
		t.Fatalf("kill should not raise, items=%d", len(items))
	}
}

// TestConsumeRunMarkedCompleteResolves: a human marking a failed run complete
// clears the run_failed item, same as a successful retry.
func TestConsumeRunMarkedCompleteResolves(t *testing.T) {
	t.Parallel()
	svc, st := testSvc(t, alerts.Options{})
	ctx := context.Background()
	if _, err := st.Append(ctx, store.BusEvent{
		Topic: "run.failed", Entity: "run", EntityID: "run1", Action: "updated",
		Attrs: map[string]string{"end_reason": "idle_timeout", "status": "failed", "job_id": "jb_00000000d1", "job_name": "demo", "workspace": "ws"},
	}); err != nil {
		t.Fatal(err)
	}
	svc.Consume(ctx)
	items, err := listAll(ctx, svc, alerts.ListOpts{})
	if err != nil || len(items) != 1 {
		t.Fatalf("items=%v err=%v", items, err)
	}
	// The machine status stays failed; the outcome is what resolves the item.
	if _, err := st.Append(ctx, store.BusEvent{
		Topic: "run.updated", Entity: "run", EntityID: "run1", Action: "updated",
		Attrs: map[string]string{"status": "failed", "outcome": "complete", "job_id": "jb_00000000d1", "job_name": "demo", "workspace": "ws"},
	}); err != nil {
		t.Fatal(err)
	}
	svc.Consume(ctx)
	got, err := svc.Get(ctx, items[0].ID)
	if err != nil {
		t.Fatal(err)
	}
	if got.DoneBy != alerts.DoneBySystem {
		t.Fatalf("status %s want resolved", got.DoneBy)
	}
}

// TestWaitingApprovalQuestion: a dwelt waiting raise with a pending
// approval carries the question body, and the item rides the order of the
// admins of each workspace. With no phone for a push, the mail goes at
// once.
func TestWaitingApprovalQuestion(t *testing.T) {
	t.Parallel()
	now := time.Date(2026, 9, 19, 12, 0, 0, 0, time.UTC)
	w := &sendWorker{token: "test-token-0000"}
	svc, st := railSvc(t, alerts.Options{
		WaitingAfter: 5 * time.Minute,
		Now:          func() time.Time { return now },
		ApprovalQuestion: func(context.Context, string) string {
			return "Allow Bash?"
		},
	}, w, nil)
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
		t.Fatalf("want waiting item, got %d", len(items))
	}
	got, err := svc.Get(ctx, items[0].ID)
	if err != nil {
		t.Fatal(err)
	}
	if got.Title != "An agent needs your OK to run a command" ||
		got.Body != "An agent wants to run a command on this machine and waits for your OK." ||
		got.Hint != "Reply approve or deny to this email. Or answer in Trebi." {
		t.Fatalf("item body/hint = %q / %q", got.Body, got.Hint)
	}
	sends := w.sent()
	var to []string
	for _, m := range sends {
		to = append(to, m.To...)
	}
	slices.Sort(to)
	if !slices.Equal(to, []string{"fritz@x.io", "greta@x.io"}) || sends[0].Subject != "[Trebi] An agent needs your OK to run a command" {
		var subjects []string
		for _, m := range sends {
			subjects = append(subjects, m.Subject+" to "+strings.Join(m.To, ","))
		}
		t.Fatalf("mails %v", subjects)
	}
	// Each order had one step and ended: no row waits.
	for _, row := range railRows(t, st, items[0].ID) {
		if row.state != alerts.RailOpen || row.nextAt != "" {
			t.Errorf("row %+v waits after the last step", row)
		}
	}
}

// TestApprovalRaisesAtOnce: an approval raises its item in the same tick,
// with the question. With waiting_after off, it raises none.
func TestApprovalRaisesAtOnce(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name string
		off  bool
		want int
	}{
		{"on", false, 1},
		{"waiting_after is off", true, 0},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			svc, st := testSvc(t, alerts.Options{WaitingAfter: 5 * time.Minute, WaitingDisabled: tc.off,
				ApprovalQuestion: func(context.Context, string) string { return "Overwrite the nightly report?" }})
			ctx := context.Background()
			if _, err := st.Append(ctx, store.BusEvent{Topic: "approval.created", Attrs: map[string]string{"run_id": "r1"}}); err != nil {
				t.Fatal(err)
			}
			svc.Tick(ctx)
			items, _ := listAll(ctx, svc, alerts.ListOpts{})
			if len(items) != tc.want {
				t.Fatalf("items %+v, want %d", items, tc.want)
			}
			if tc.want == 0 {
				return
			}
			got, err := svc.Get(ctx, items[0].ID)
			if err != nil || got.AlertKind != "waiting" || got.Body != "An agent waits for your OK: Overwrite the nightly report?" {
				t.Fatalf("item = %+v, %v", got, err)
			}
		})
	}
}

// TestApprovalDecidedResolvesWaiting pins the decided frame onto the waiting
// subject, so a reply-by-mail decision drains the inbox item.
func TestApprovalDecidedResolvesWaiting(t *testing.T) {
	t.Parallel()
	svc, st := testSvc(t, alerts.Options{})
	ctx := context.Background()
	id, err := svc.Raise(ctx, alerts.RaiseOpts{
		Kind: alerts.KindWaiting, Subject: "run/r1", RunID: "r1", Title: "Agent waiting",
	})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := st.Append(ctx, store.BusEvent{
		Topic: "approval.decided", Attrs: map[string]string{"run_id": "r1"},
	}); err != nil {
		t.Fatal(err)
	}
	svc.Tick(ctx)
	got, err := svc.Get(ctx, id)
	if err != nil {
		t.Fatal(err)
	}
	if got.DoneBy != alerts.DoneBySystem {
		t.Fatalf("status = %q", got.DoneBy)
	}
}

func TestRunLoop(t *testing.T) {
	t.Parallel()
	svc, st := testSvc(t, alerts.Options{TickInterval: 10 * time.Millisecond})
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	go svc.Run(ctx)
	if _, err := st.Append(ctx, store.BusEvent{
		Topic: "connector.unhealthy", Entity: "connector", EntityID: "mail", Action: "updated",
		Attrs: map[string]string{"connector": "mail", "status": "crashed"},
	}); err != nil {
		t.Fatal(err)
	}
	deadline := time.Now().Add(waittest.D(2 * time.Second))
	for time.Now().Before(deadline) {
		items, _ := listAll(ctx, svc, alerts.ListOpts{})
		if len(items) >= 1 {
			cancel()
			return
		}
		time.Sleep(20 * time.Millisecond)
	}
	t.Fatal("consumer never raised")
}

func TestDoctorSync(t *testing.T) {
	t.Parallel()
	svc, _ := testSvc(t, alerts.Options{})
	ctx := context.Background()
	svc.SyncDoctor(ctx, []alerts.DoctorFinding{
		{ID: "config-missing", Severity: "warn", Code: "config_missing", Message: "no config", Fix: alerts.FixWriteConfig},
	})
	items, _ := listAll(ctx, svc, alerts.ListOpts{InboxFilter: alerts.InboxFilter{Kind: alerts.InboxHealth}})
	if len(items) != 1 || items[0].Subject != "doctor/config-missing" {
		t.Fatalf("%+v", items)
	}
	if len(items[0].Actions) != 1 || items[0].Actions[0].Kind != alerts.ActionFix {
		t.Fatalf("actions %+v", items[0].Actions)
	}
	svc.SyncDoctor(ctx, nil)
	got, _ := svc.Get(ctx, items[0].ID)
	if got.DoneBy != alerts.DoneBySystem {
		t.Fatalf("stale doctor %s", got.DoneBy)
	}
}

// TestAlertTextSanitized: a hostile connector status lands in the item
// body without quotes, backticks, or newlines.
func TestAlertTextSanitized(t *testing.T) {
	t.Parallel()
	status := "ok`; touch /tmp/x; echo $(id); echo \"; boom #\nboom"
	svc, st := testSvc(t, alerts.Options{})
	ctx := context.Background()
	if _, err := st.Append(ctx, store.BusEvent{
		Topic: "connector.unhealthy", Entity: "connector", EntityID: "mail", Action: "updated",
		Attrs: map[string]string{"connector": "mail", "status": status},
	}); err != nil {
		t.Fatal(err)
	}
	svc.Consume(ctx)
	items, err := listAll(ctx, svc, alerts.ListOpts{})
	if err != nil || len(items) != 1 {
		t.Fatalf("items %v %v", items, err)
	}
	got, err := svc.Get(ctx, items[0].ID)
	if err != nil {
		t.Fatal(err)
	}
	if strings.ContainsAny(got.Body, "`\"\n") {
		t.Fatalf("body not sanitized: %q", got.Body)
	}
}

func TestSetBody(t *testing.T) {
	t.Parallel()
	svc, st := testSvc(t, alerts.Options{})
	ctx := t.Context()
	set := func(body string) {
		t.Helper()
		if err := svc.SetBody(ctx, alerts.KindAppApproval, "app/art_1/approval", body); err != nil {
			t.Fatal(err)
		}
	}
	set("nothing is open")
	id, err := svc.Raise(ctx, alerts.RaiseOpts{Kind: alerts.KindAppApproval, Subject: "app/art_1/approval", Title: "Notes asks for more", Body: "one"})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := svc.Apply(ctx, alerts.OpRead, alerts.InboxSelector{IDs: []string{id}}); err != nil {
		t.Fatal(err)
	}
	settle(ctx, svc)
	before := deliveredAttrs(t, st)
	set("two")
	settle(ctx, svc)
	got, err := svc.Get(ctx, id)
	if err != nil || got.Body != "two" || got.Title != "Notes asks for more" || !got.Read || len(deliveredAttrs(t, st)) != len(before) {
		t.Fatalf("after the change: %+v %v", got, err)
	}
	if items, err := listAll(ctx, svc, alerts.ListOpts{}); err != nil || len(items) != 1 {
		t.Fatalf("the items: %+v %v", items, err)
	}
}

// TestRouteConnectorFirst: a working connector step stops the route.
func TestRouteConnectorFirst(t *testing.T) {
	t.Parallel()
	w := &sendWorker{token: "test-token-0000"}
	ch := &chanSender{}
	route := []notify.Step{{Via: "whatsapp", To: "+1555"}, {Via: "email", To: "ops@example.com"}}
	svc, st := routeSvc(t, alerts.Options{}, route, w, ch)
	ctx := context.Background()
	id, err := svc.Raise(ctx, alerts.RaiseOpts{Kind: alerts.KindWaiting, RunID: "r1", Title: "wait"})
	if err != nil {
		t.Fatal(err)
	}
	svc.Consume(ctx)
	rows := ch.sent()
	if len(rows) != 1 || rows[0].Room != "+1555" || rows[0].Env["TREBI_ALERT_RESUME"] != id {
		t.Fatalf("channel rows %+v", rows)
	}
	if len(w.sent()) != 0 {
		t.Fatal("email ran after the connector succeeded")
	}
	got := deliveredAttrs(t, st)
	if len(got) != 1 || got[0]["channel"] != "whatsapp" || got[0]["status"] != "ok" {
		t.Fatalf("delivered %v", got)
	}
}

// TestRouteAdvancesOnFailure: a failed connector step moves to email, and
// a problem step is skipped.
func TestRouteAdvancesOnFailure(t *testing.T) {
	t.Parallel()
	w := &sendWorker{token: "test-token-0000"}
	ch := &chanSender{fail: true}
	route := []notify.Step{{Via: "whatsapp", To: "+1555"}, {Via: "nope", To: "x"}, {Via: "email", To: "ops@example.com"}}
	svc, st := routeSvc(t, alerts.Options{}, route, w, ch)
	ctx := context.Background()
	id, err := svc.Raise(ctx, alerts.RaiseOpts{Kind: alerts.KindWaiting, RunID: "r1", Title: "wait"})
	if err != nil {
		t.Fatal(err)
	}
	settle(ctx, svc)
	if len(w.sent()) != 1 {
		t.Fatalf("email sends = %d, want 1", len(w.sent()))
	}
	var seq []string
	for _, a := range deliveredAttrs(t, st) {
		seq = append(seq, a["channel"]+"/"+a["index"]+"/"+a["status"])
	}
	want := "whatsapp/0/failed nope/1/skipped:unknown_connector email/2/ok"
	if strings.Join(seq, " ") != want {
		t.Fatalf("delivered %v, want %s", seq, want)
	}
	item, _ := svc.Get(ctx, id)
	if item.Delivery != alerts.DeliveryDelivered || len(item.Deliveries) != 2 {
		t.Fatalf("item %q %+v", item.Delivery, item.Deliveries)
	}
}

// TestRouteAllFail: every step fails; the item shows view_outbox and no
// second alert is raised.
func TestRouteAllFail(t *testing.T) {
	t.Parallel()
	w := &sendWorker{token: "test-token-0000", failAll: true}
	ch := &chanSender{fail: true}
	route := []notify.Step{{Via: "whatsapp", To: "+1555"}, {Via: "email", To: "ops@example.com"}}
	svc, st := routeSvc(t, alerts.Options{}, route, w, ch)
	ctx := context.Background()
	id, err := svc.Raise(ctx, alerts.RaiseOpts{Kind: alerts.KindWaiting, RunID: "r1", Title: "wait"})
	if err != nil {
		t.Fatal(err)
	}
	settle(ctx, svc)
	item, err := svc.Get(ctx, id)
	if err != nil {
		t.Fatal(err)
	}
	if item.Delivery != alerts.DeliveryFailed {
		t.Fatalf("delivery %q", item.Delivery)
	}
	n := len(item.Actions)
	if n == 0 || item.Actions[n-1].Kind != alerts.ActionViewOutbox || item.Actions[n-1].Route != "/history/outbox?inbox="+id {
		t.Fatalf("actions %+v", item.Actions)
	}
	items, _ := listAll(ctx, svc, alerts.ListOpts{})
	if len(items) != 1 {
		t.Fatalf("items %d, want 1", len(items))
	}
	got := deliveredAttrs(t, st)
	if last := got[len(got)-1]; last["channel"] != "inbox" || last["status"] != alerts.DeliveryFailed {
		t.Fatalf("delivered %v", got)
	}
}

func TestNotifySuppressedInShadowAndDrain(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name string
		opts alerts.Options
	}{
		{"shadow", alerts.Options{Shadow: true}},
		{"drain", alerts.Options{}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			w := &sendWorker{token: "test-token-0000"}
			svc, st := routeSvc(t, tc.opts, nil, w, nil)
			if tc.name == "drain" {
				if err := st.SetFlag("drain", "1"); err != nil {
					t.Fatal(err)
				}
			}
			ctx := context.Background()
			id, err := svc.Raise(ctx, alerts.RaiseOpts{Kind: alerts.KindWaiting, RunID: "r1", Title: "wait"})
			if err != nil || id == "" {
				t.Fatalf("%q %v", id, err)
			}
			if len(deliveredAttrs(t, st)) != 0 || len(w.sent()) != 0 {
				t.Fatal("must not deliver")
			}
		})
	}
}

func TestDeliverDoesNotBlockConsume(t *testing.T) {
	t.Parallel()
	ch := &chanSender{delay: 30 * time.Second}
	svc, st := routeSvc(t, alerts.Options{TickInterval: 15 * time.Millisecond},
		[]notify.Step{{Via: "whatsapp", To: "+1555"}}, nil, ch)
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	go svc.Run(ctx)

	if _, err := st.Append(ctx, store.BusEvent{
		Topic: "connector.unhealthy", Entity: "connector", EntityID: "mail", Action: "updated",
		Attrs: map[string]string{"connector": "mail", "status": "down"},
	}); err != nil {
		t.Fatal(err)
	}
	waitInbox(t, svc, 1)

	start := time.Now()
	if _, err := st.Append(ctx, store.BusEvent{
		Topic: "connector.unhealthy", Entity: "connector", EntityID: "chat", Action: "updated",
		Attrs: map[string]string{"connector": "chat", "status": "down"},
	}); err != nil {
		t.Fatal(err)
	}
	waitInbox(t, svc, 2)
	if time.Since(start) > time.Second {
		t.Fatal("consume blocked by slow notify")
	}
	cancel()
}

// TestDeliverSkipsResolvedItem: an alert that resolves while it waits in the
// delivery queue sends nothing.
func TestDeliverSkipsResolvedItem(t *testing.T) {
	t.Parallel()
	ch := &chanSender{gate: make(chan struct{})}
	svc, st := routeSvc(t, alerts.Options{TickInterval: 10 * time.Millisecond},
		[]notify.Step{{Via: "whatsapp", To: "+1555"}}, nil, ch)
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	go svc.Run(ctx)

	unhealthy := func(name string) {
		t.Helper()
		if _, err := st.Append(ctx, store.BusEvent{
			Topic: "connector.unhealthy", Entity: "connector", EntityID: name, Action: "updated",
			Attrs: map[string]string{"connector": name, "status": "down"},
		}); err != nil {
			t.Fatal(err)
		}
	}
	unhealthy("mail") // blocks the delivery goroutine at the gate
	waitInbox(t, svc, 1)
	for _, ev := range []store.BusEvent{
		{Topic: "auth.probe.failed", Entity: "harness", EntityID: "grok", Action: "updated",
			Attrs: map[string]string{"harness": "grok", "source": "probe", "status": "expired"}},
		{Topic: "harness.updated", Entity: "harness", EntityID: "grok", Action: "updated",
			Attrs: map[string]string{"harness": "grok", "auth_ok": "true", "auth_status": "ok"}},
	} {
		if _, err := st.Append(ctx, ev); err != nil {
			t.Fatal(err)
		}
	}
	grokDone := func() bool {
		var done bool
		err := st.DB().QueryRowContext(ctx, `SELECT done_at IS NOT NULL FROM inbox_items WHERE subject='harness/grok'`).Scan(&done)
		return err == nil && done
	}
	deadline := time.Now().Add(waittest.D(10 * time.Second))
	for !grokDone() && time.Now().Before(deadline) {
		time.Sleep(10 * time.Millisecond)
	}
	unhealthy("chat") // queued after the auth alert
	waitInbox(t, svc, 3)
	close(ch.gate)
	for len(ch.sent()) < 2 && time.Now().Before(deadline) {
		time.Sleep(10 * time.Millisecond)
	}
	var subjects []string
	for _, r := range ch.sent() {
		item, err := svc.Get(ctx, r.InboxID)
		if err != nil {
			t.Fatal(err)
		}
		subjects = append(subjects, item.Subject)
	}
	if len(subjects) != 2 || slices.Contains(subjects, "harness/grok") {
		t.Fatalf("sent %v, want the two connector alerts only", subjects)
	}
}

// testLayers sets the global route and the kinds that are off. Every
// workspace has one admin.
type testLayers struct {
	route []notify.Step
	off   []string
}

func (testLayers) JobLayer(context.Context, string, string) notify.LayerValues {
	return notify.LayerValues{}
}

func (testLayers) AgentLayer(context.Context, string, string) notify.LayerValues {
	return notify.LayerValues{}
}

func (testLayers) WorkspaceLayer(context.Context, string) notify.LayerValues {
	return notify.LayerValues{}
}

func (l testLayers) Global() notify.LayerValues {
	return notify.LayerValues{Route: l.route, RouteSet: l.route != nil,
		Alerts: notify.Alerts{Levels: notify.Levels{Off: l.off}}, AlertsSet: l.off != nil}
}

// chanSender is a connector send command that knows only whatsapp.
type chanSender struct {
	mu    sync.Mutex
	fail  bool
	err   error // nil is a good send, unless fail is set
	delay time.Duration
	gate  chan struct{} // nil sends at once; else each send waits for close
	rows  []outbox.Row
}

func (c *chanSender) ChannelProblem(name, _ string) string {
	if name != "whatsapp" {
		return notify.ProblemNoConn
	}
	return ""
}

func (c *chanSender) Deliver(ctx context.Context, r outbox.Row) error {
	if c.gate != nil {
		select {
		case <-ctx.Done():
		case <-c.gate:
		}
	}
	if c.delay > 0 {
		select {
		case <-ctx.Done():
		case <-time.After(c.delay):
		}
	}
	c.mu.Lock()
	defer c.mu.Unlock()
	c.rows = append(c.rows, r)
	if c.fail {
		return outbox.Permanent{Err: errors.New("send failed")}
	}
	return c.err
}

func (c *chanSender) sent() []outbox.Row {
	c.mu.Lock()
	defer c.mu.Unlock()
	return append([]outbox.Row(nil), c.rows...)
}

func TestUsageWarningOncePerCrossing(t *testing.T) {
	t.Parallel()
	svc, st := testSvc(t, alerts.Options{})
	ctx := context.Background()
	setUsage := func(pct float64) {
		t.Helper()
		if _, err := st.DB().ExecContext(ctx, `INSERT INTO harness_usage
			(harness, window_key, used_percent, source, observed_at) VALUES ('claude', 'weekly', ?, 'test', '')
			ON CONFLICT (harness, window_key, scope, minutes) DO UPDATE SET used_percent=excluded.used_percent`, pct); err != nil {
			t.Fatal(err)
		}
	}
	unread := func() []alerts.InboxItem {
		t.Helper()
		got, err := svc.List(ctx, alerts.ListOpts{InboxFilter: alerts.InboxFilter{Unread: true}, Limit: 10})
		if err != nil {
			t.Fatal(err)
		}
		return got.Items
	}

	setUsage(85)
	for range 5 {
		svc.Tick(ctx)
	}
	open := unread()
	if len(open) != 1 || open[0].Title != "Claude Code used 85% of its weekly limit" {
		t.Fatalf("want one plain warning, got %+v", open)
	}

	// A user archive while usage stays high does not raise again.
	if _, err := svc.Apply(ctx, alerts.OpArchive, alerts.InboxSelector{IDs: []string{open[0].ID}}); err != nil {
		t.Fatal(err)
	}
	svc.Tick(ctx)
	if got := unread(); len(got) != 0 {
		t.Fatalf("re-raised while still high: %+v", got)
	}

	// A drop below the threshold re-arms the warning.
	setUsage(10)
	svc.Tick(ctx)
	setUsage(90)
	svc.Tick(ctx)
	if got := unread(); len(got) != 1 {
		t.Fatalf("want a new warning after re-arm, got %+v", got)
	}
}

func delivered(t *testing.T, st *store.Store) []store.StreamEvent {
	t.Helper()
	events, err := st.ListBus(context.Background(), 0, []string{"alert.delivered"}, 50)
	if err != nil {
		t.Fatal(err)
	}
	return events
}

func waitInbox(t *testing.T, svc *alerts.Service, n int) {
	t.Helper()
	deadline := time.Now().Add(waittest.D(2 * time.Second))
	for time.Now().Before(deadline) {
		items, _ := listAll(context.Background(), svc, alerts.ListOpts{})
		if len(items) >= n {
			return
		}
		time.Sleep(10 * time.Millisecond)
	}
	t.Fatalf("inbox never reached %d", n)
}

// sendWorker is the smallest Worker the native channel tests need: it
// records send bodies and can fail every send.
type sendWorker struct {
	mu      sync.Mutex
	token   string
	failAll bool
	sends   []email.SendRequest
}

func (w *sendWorker) handler() http.Handler {
	return http.HandlerFunc(func(rw http.ResponseWriter, r *http.Request) {
		if r.Header.Get("Authorization") != "Bearer "+w.token {
			rw.WriteHeader(http.StatusUnauthorized)
			return
		}
		raw, _ := io.ReadAll(io.LimitReader(r.Body, 1<<20))
		var req email.SendRequest
		_ = json.Unmarshal(raw, &req)
		w.mu.Lock()
		w.sends = append(w.sends, req)
		fail := w.failAll
		w.mu.Unlock()
		if fail {
			rw.WriteHeader(http.StatusServiceUnavailable)
			return
		}
		rw.Header().Set("Content-Type", "application/json")
		_ = json.NewEncoder(rw).Encode(map[string]any{"message_id": req.MessageID})
	})
}

func (w *sendWorker) sent() []email.SendRequest {
	w.mu.Lock()
	defer w.mu.Unlock()
	return append([]email.SendRequest(nil), w.sends...)
}

func openAlertsStore(t *testing.T) *store.Store {
	t.Helper()
	st, err := storetest.OpenPath(filepath.Join(t.TempDir(), "a.db"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { st.Close() })
	return st
}

func testSvc(t *testing.T, opts alerts.Options) (*alerts.Service, *store.Store) {
	t.Helper()
	st := openAlertsStore(t)
	if opts.Now == nil {
		opts.Now = func() time.Time { return time.Date(2026, 8, 28, 12, 0, 0, 0, time.UTC) }
	}
	opts.Now = warmClock(opts.Now)
	return alerts.New(st, opts), st
}

// routeSvc builds a service whose global route is route (nil = unset). A
// nil worker leaves email off; a nil channel sender knows no connector.
func routeSvc(t *testing.T, opts alerts.Options, route []notify.Step, w *sendWorker, ch *chanSender) (*alerts.Service, *store.Store) {
	t.Helper()
	return routeSvcLayers(t, opts, testLayers{route: route}, w, ch)
}

// settle consumes the bus until each route step frame is handled.
func settle(ctx context.Context, svc *alerts.Service) {
	for range 4 {
		svc.Consume(ctx)
	}
}

func deliveredAttrs(t *testing.T, st *store.Store) []map[string]string {
	t.Helper()
	var out []map[string]string
	for _, ev := range delivered(t, st) {
		var attrs map[string]string
		_ = json.Unmarshal(ev.Attrs, &attrs)
		out = append(out, attrs)
	}
	return out
}

func mailService(t *testing.T, st *store.Store, ob *outbox.Service, w *sendWorker, p outbox.Policy) *email.Service {
	t.Helper()
	srv := httptest.NewServer(w.handler())
	t.Cleanup(srv.Close)
	s := email.New(st)
	ob.Register(outbox.KindEmail, s.Outbound(), p)
	s.WithOutbox(ob)
	s.Configure(&email.Settings{
		Worker: srv.URL, Token: w.token, Domain: "mail.example.com",
		FromName: "Trebi",
	}, email.NewClient(srv.URL, w.token))
	return s
}

// TestConnectorAuthRequired proves a login alert per connection with a Log
// in action on its page, and that a connected status resolves it.
func TestConnectorAuthRequired(t *testing.T) {
	t.Parallel()
	svc, st := testSvc(t, alerts.Options{})
	ctx := context.Background()
	const id = "con_01k6a0000000000000000000ab"
	handle := func(ev store.BusEvent) {
		t.Helper()
		if _, err := st.Append(ctx, ev); err != nil {
			t.Fatal(err)
		}
		frames, err := st.ListBusWith(ctx, store.ListBusOpts{Topics: []string{ev.Topic}, Limit: 100})
		if err != nil || len(frames) == 0 {
			t.Fatalf("frames %v %v", frames, err)
		}
		svc.HandleEvent(ctx, frames[len(frames)-1])
	}
	handle(store.BusEvent{Topic: "connector.auth.required", Entity: "connector", EntityID: id, Action: "updated",
		Attrs: map[string]string{"instance": id, "reason": "logged_out"}})
	items, _ := listAll(ctx, svc, alerts.ListOpts{})
	if len(items) != 1 || items[0].Subject != "connector/"+id || items[0].AlertKind != string(alerts.KindConnectorAuthRequired) {
		t.Fatalf("items %+v", items)
	}
	if acts := items[0].Actions; len(acts) != 1 || acts[0].Kind != alerts.ActionLogIn || acts[0].Route != "/connectors/"+id+"?tab=login" {
		t.Fatalf("actions %+v", acts)
	}
	handle(store.BusEvent{Topic: "connector.status", Entity: "connector", EntityID: id, Action: "updated",
		Attrs: map[string]string{"instance": id, "state": "connected"}})
	if open, _ := listAll(ctx, svc, alerts.ListOpts{InboxFilter: alerts.InboxFilter{Unread: true}}); len(open) != 0 {
		t.Fatalf("open after connected: %+v", open)
	}

	// An OAuth login that ends: one item until the next login.
	const msg = "Granola ended the login. Log in again to use it in jobs."
	ended := store.BusEvent{Topic: "connector.auth.required", Entity: "connector", EntityID: id, Action: "updated",
		Attrs: map[string]string{"instance": id, "reason": "login_ended", "message": msg}}
	handle(ended)
	handle(ended)
	open, _ := listAll(ctx, svc, alerts.ListOpts{InboxFilter: alerts.InboxFilter{Unread: true}})
	if len(open) != 1 {
		t.Fatalf("open after the login ended: %+v", open)
	}
	if it, err := svc.Get(ctx, open[0].ID); err != nil || !strings.HasSuffix(it.Body, " Details: "+msg) ||
		strings.Contains(it.Title+it.Body, "con_") {
		t.Fatalf("item %+v, %v", it, err)
	}
	handle(store.BusEvent{Topic: "connector.auth.completed", Entity: "connector", EntityID: id, Action: "updated",
		Attrs: map[string]string{"instance": id}})
	if open, _ := listAll(ctx, svc, alerts.ListOpts{InboxFilter: alerts.InboxFilter{Unread: true}}); len(open) != 0 {
		t.Fatalf("open after a new login: %+v", open)
	}
}

func requestEvent(topic string) store.BusEvent {
	return store.BusEvent{
		Topic: topic, Entity: "request", EntityID: "R1", Action: "updated",
		Attrs: map[string]string{"run_id": "r1", "job_id": "jb_00000000c3", "job_name": "mailer", "workspace_id": "ws", "title": "Send the reply"},
	}
}

func TestRequestItemLifecycle(t *testing.T) {
	t.Parallel()
	now := time.Date(2026, 9, 28, 12, 0, 0, 0, time.UTC)
	w := &sendWorker{token: "test-token-0000"}
	forms := []requests.Form{{Type: requests.TypeReview, Title: "Send the reply", Payload: requests.Payload{Draft: &requests.Draft{Format: "text", Text: "Hi Ana, yes."}}}}
	summary := "Ana asks for a refund."
	svc, st := railSvc(t, alerts.Options{
		PublicURL: "https://trebi.example.com",
		Now:       func() time.Time { return now },
		Request: func(_ context.Context, id string) (requests.Request, error) {
			return requests.Request{ID: id, Title: "Send the reply", Summary: summary, DeliveryError: "no session", Forms: forms}, nil
		},
	}, w, nil)
	ctx := context.Background()
	if _, err := st.Append(ctx, requestEvent("request.created")); err != nil {
		t.Fatal(err)
	}
	svc.Tick(ctx)
	items, _ := listAll(ctx, svc, alerts.ListOpts{InboxFilter: alerts.InboxFilter{Kind: alerts.InboxRequest}})
	if len(items) != 1 {
		t.Fatalf("want one request item, got %d", len(items))
	}
	item, err := svc.Get(ctx, items[0].ID)
	if err != nil {
		t.Fatal(err)
	}
	if item.RequestID != "R1" || item.Body != "Ana asks for a refund." || item.Subject != "request/R1" {
		t.Fatalf("item %+v", item)
	}
	route := "/run/r1?tab=session&request=R1"
	if len(item.Actions) != 1 || item.Actions[0].Route != route {
		t.Fatalf("actions %+v", item.Actions)
	}
	// The people of the job are Fritz and Emma. Each gets the mail at
	// once: the sweep runs in the same tick as the raise.
	settle(ctx, svc)
	sends := w.sent()
	var to []string
	for _, m := range sends {
		to = append(to, m.To...)
	}
	if !slices.Equal(to, []string{"emma@x.io", "fritz@x.io"}) {
		t.Fatalf("sends %+v, want one mail to Emma and one to Fritz", sends)
	}
	for _, want := range []string{"Hi Ana, yes.", "Ana asks for a refund.", "Reply approve or reject on the first line.", "Answer: https://trebi.example.com" + route} {
		for _, m := range sends {
			if !strings.Contains(m.Text, want) {
				t.Errorf("mail to %v lacks %q:\n%s", m.To, want, m.Text)
			}
		}
	}
	if !strings.Contains(sends[0].HTML, `href="https://trebi.example.com/run/r1?tab=session&amp;request=R1"`) {
		t.Errorf("html lacks the button:\n%s", sends[0].HTML)
	}

	forms = append(forms, requests.Form{Idx: 1, Type: requests.TypeConfirm, Title: "Close the ticket"})
	summary = ""
	if _, err := st.Append(ctx, requestEvent("request.updated")); err != nil {
		t.Fatal(err)
	}
	svc.Consume(ctx)
	if item, _ = svc.Get(ctx, item.ID); item.Body != "Send the reply; Close the ticket" {
		t.Fatalf("updated item %+v", item)
	}

	if _, err := st.Append(ctx, requestEvent("request.answered")); err != nil {
		t.Fatal(err)
	}
	svc.Consume(ctx)
	if item, _ = svc.Get(ctx, item.ID); item.DoneBy != alerts.DoneBySystem {
		t.Fatalf("status %s", item.DoneBy)
	}

	if _, err := st.Append(ctx, requestEvent("request.delivery_failed")); err != nil {
		t.Fatal(err)
	}
	svc.Consume(ctx)
	items, _ = listAll(ctx, svc, alerts.ListOpts{InboxFilter: alerts.InboxFilter{Kind: alerts.InboxFailure}})
	if len(items) != 1 || items[0].Title != "mailer did not get your answer" || items[0].RequestID != "R1" {
		t.Fatalf("failure items %+v", items)
	}
}

// TestRequestMailSendApproval: the mail of a send approval and of a form of
// items asks for the answer in Trebi, because a mail reply cannot give it.
// The mail shows the recipients and the text of the call, or the first items.
func TestRequestMailSendApproval(t *testing.T) {
	t.Parallel()
	const title = "Send a reply from Gmail?"
	send := requests.Request{Source: requests.SourceOperation, Title: title, Summary: "To: ana@x.com\nHi Ana,",
		Forms: []requests.Form{{Type: requests.TypeConfirm, Title: title,
			Payload: requests.Payload{Operation: &requests.Call{Connection: "gmail", Operation: "reply_send", Sends: true}}}}}
	list := requests.Request{Source: requests.SourceStep, Title: "Which leads?", Forms: []requests.Form{{Type: requests.TypeItems, Title: "Which leads?"}}}
	for i := range 12 {
		list.Forms[0].Payload.Items = append(list.Forms[0].Payload.Items, requests.Item{ID: strconv.Itoa(i), Label: fmt.Sprintf("Lead %d", i+1)})
	}
	for _, tc := range []struct {
		name  string
		r     requests.Request
		wants []string
		not   string
	}{
		{"a send to people", send, []string{title, "To: ana@x.com", "Hi Ana,",
			"Approve or reject it in Trebi. A mail reply cannot approve a message to people."}, "Reply approve or reject"},
		{"items", list, []string{"- Lead 1\n", "- Lead 10\nand 2 more\n\nAnswer each item in Trebi.\n"}, "Lead 11"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			now := time.Date(2026, 12, 19, 12, 0, 0, 0, time.UTC)
			w := &sendWorker{token: "test-token-0000"}
			svc, st := railSvc(t, alerts.Options{
				PublicURL: "https://trebi.example.com",
				Now:       func() time.Time { return now },
				Request: func(_ context.Context, id string) (requests.Request, error) {
					r := tc.r
					r.ID, r.RunID = id, "r1"
					return r, nil
				},
			}, w, nil)
			ctx := context.Background()
			if _, err := st.Append(ctx, requestEvent("request.created")); err != nil {
				t.Fatal(err)
			}
			svc.Tick(ctx)
			settle(ctx, svc)
			sends := w.sent()
			if len(sends) != 2 {
				t.Fatalf("sends %d", len(sends))
			}
			for _, want := range append(tc.wants, "Answer: https://trebi.example.com/run/r1?tab=session&request=R1") {
				for _, m := range sends {
					if !strings.Contains(m.Text, want) {
						t.Errorf("mail lacks %q:\n%s", want, m.Text)
					}
				}
			}
			if strings.Contains(sends[0].Text, tc.not) {
				t.Errorf("the mail has %q:\n%s", tc.not, sends[0].Text)
			}
		})
	}
}

type pushSpy struct {
	mu        sync.Mutex
	sent      []cloudlink.Alert
	withdrawn []cloudlink.AlertWithdraw
	closed    bool // the socket is closed
}

func (p *pushSpy) SendWithdraw(_ context.Context, w cloudlink.AlertWithdraw) error {
	p.mu.Lock()
	defer p.mu.Unlock()
	if p.closed {
		return errors.New("the socket is closed")
	}
	p.withdrawn = append(p.withdrawn, w)
	return nil
}

func (p *pushSpy) SendAlert(_ context.Context, a cloudlink.Alert) error {
	p.mu.Lock()
	p.sent = append(p.sent, a)
	p.mu.Unlock()
	return nil
}

// TestRaisePushesApproval sends one push frame for an approval item, with the
// inbox item id, and none for a health item (plan 2026-10-09 B12). The plan
// allows the push, and the admin of the item has a cloud phone.
func TestRaisePushesApproval(t *testing.T) {
	t.Parallel()
	spy := &pushSpy{}
	svc, _ := testSvc(t, alerts.Options{Push: spy, PushAllowed: yes, People: household(), Devices: (fakePhones{"fritz": {phone("cli_f1")}}).devices()})
	ctx := context.Background()
	id, err := svc.Raise(ctx, alerts.RaiseOpts{Kind: alerts.KindWaiting, Subject: "run/1", Title: "Agent waiting", RunID: "run1"})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := svc.Raise(ctx, alerts.RaiseOpts{Kind: alerts.KindAuthMissing, Subject: "harness/claude", Title: "Log in"}); err != nil {
		t.Fatal(err)
	}
	svc.Tick(ctx)
	spy.mu.Lock()
	defer spy.mu.Unlock()
	if len(spy.sent) != 1 {
		t.Fatalf("pushes: %+v", spy.sent)
	}
	a := spy.sent[0]
	if a.MessageID != id || a.Kind != "approval" || a.Summary != "Agent waiting" || a.Cursor == "" {
		t.Fatalf("push frame: %+v", a)
	}
}

// TestPushActionsForApproval: a push has Approve and Deny only when those
// two answer the item.
func TestPushActionsForApproval(t *testing.T) {
	t.Parallel()
	confirm := requests.Form{Type: requests.TypeConfirm, Allow: []requests.Decision{requests.DecisionApprove, requests.DecisionReject}}
	review := requests.Form{Type: requests.TypeReview, Allow: confirm.Allow}
	for _, tc := range []struct {
		name      string
		raise     alerts.RaiseOpts
		approvals []string
		forms     []requests.Form
		approval  string
		buttons   bool
	}{
		{name: "a run with one approval", raise: alerts.RaiseOpts{Kind: alerts.KindWaiting, Subject: "run/1", RunID: "run1"}, approvals: []string{"ap1"}, approval: "ap1", buttons: true},
		{name: "a run with two approvals", raise: alerts.RaiseOpts{Kind: alerts.KindWaiting, Subject: "run/1", RunID: "run1"}, approvals: []string{"ap1", "ap2"}},
		{name: "a run that only waits", raise: alerts.RaiseOpts{Kind: alerts.KindWaiting, Subject: "run/1", RunID: "run1"}},
		{name: "a yes or no request", raise: alerts.RaiseOpts{Kind: alerts.KindRequest, Subject: "request/r1", RequestID: "r1"}, forms: []requests.Form{confirm}, buttons: true},
		{name: "a request with a draft to read", raise: alerts.RaiseOpts{Kind: alerts.KindRequest, Subject: "request/r1", RequestID: "r1"}, forms: []requests.Form{review}},
		{name: "a request with two forms", raise: alerts.RaiseOpts{Kind: alerts.KindRequest, Subject: "request/r1", RequestID: "r1"}, forms: []requests.Form{confirm, confirm}},
		{name: "a question", raise: alerts.RaiseOpts{Kind: alerts.KindQuestion, Subject: "question/q1"}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			spy := &pushSpy{}
			svc, st := testSvc(t, alerts.Options{Push: spy, PushAllowed: yes, People: household(), Devices: (fakePhones{"fritz": {phone("cli_f1")}}).devices(),
				Request: func(_ context.Context, id string) (requests.Request, error) {
					return requests.Request{ID: id, Status: requests.StatusPending, Forms: tc.forms}, nil
				}})
			ctx := context.Background()
			if _, err := st.DB().Exec(`INSERT INTO runs (id, status, harness, workspace_id, job_id, trace_id, updated_at, started_at) VALUES ('run1','running','fake','ws','','','2026-08-28T00:00:00Z','2026-08-28T00:00:00Z')`); err != nil {
				t.Fatal(err)
			}
			for _, id := range tc.approvals {
				if _, err := st.DB().Exec(`INSERT INTO approvals (id, run_id, status, created_at, revision) VALUES (?,'run1','pending','2026-08-28T00:00:00Z',1)`, id); err != nil {
					t.Fatal(err)
				}
			}
			tc.raise.Title, tc.raise.WorkspaceID = "Do it?", "ws"
			id, err := svc.Raise(ctx, tc.raise)
			if err != nil {
				t.Fatal(err)
			}
			read, err := svc.Raise(ctx, alerts.RaiseOpts{Kind: alerts.KindUsageWarning, Subject: "harness/old", WorkspaceID: "ws", Title: "Old"})
			if err != nil {
				t.Fatal(err)
			}
			if _, err := svc.Apply(ctx, alerts.OpRead, ids(read)); err != nil {
				t.Fatal(err)
			}
			svc.Tick(ctx)
			spy.mu.Lock()
			defer spy.mu.Unlock()
			if len(spy.sent) != 1 {
				t.Fatalf("pushes: %+v", spy.sent)
			}
			a := spy.sent[0]
			var want []string
			if tc.buttons {
				want = []string{cloudlink.ActionApprove, cloudlink.ActionDeny}
			}
			if !slices.Equal(a.Actions, want) || a.ApprovalID != tc.approval || a.MessageID != id {
				t.Fatalf("push frame: %+v", a)
			}
			// The badge counts the unread open items of the person only.
			if a.Badge == nil || *a.Badge != 1 {
				t.Fatalf("badge of %+v", a)
			}
		})
	}
}

// listAll lists open and Done items, newest first. A set View or Unread
// lists that one view only.
func listAll(ctx context.Context, svc *alerts.Service, opts alerts.ListOpts) ([]alerts.InboxItem, error) {
	page, err := svc.List(ctx, opts)
	if err != nil || opts.View != "" || opts.Unread {
		return page.Items, err
	}
	opts.View = alerts.ViewDone
	done, err := svc.List(ctx, opts)
	if err != nil {
		return nil, err
	}
	items := append(page.Items, done.Items...)
	sort.SliceStable(items, func(i, j int) bool {
		if !items[i].CreatedAt.Equal(items[j].CreatedAt) {
			return items[i].CreatedAt.After(items[j].CreatedAt)
		}
		return items[i].ID > items[j].ID
	})
	return items, nil
}

// TestConnectorStatusOutage proves that a status outage raises one item with
// the adapter message, that connector.recovered
// resolves it, and that a second outage after the auto-resolve raises a new
// item in spite of the cooldown.
func TestConnectorStatusOutage(t *testing.T) {
	t.Parallel()
	svc, st := testSvc(t, alerts.Options{})
	ctx := context.Background()
	emit := func(topic string, attrs map[string]string) {
		t.Helper()
		attrs["instance"] = "con_1"
		attrs["slug"] = "whatsapp-ellis"
		if _, err := st.Append(ctx, store.BusEvent{
			Topic: topic, Entity: "connector", EntityID: "con_1", Action: "updated", Attrs: attrs,
		}); err != nil {
			t.Fatal(err)
		}
		svc.Consume(ctx)
	}
	open := func() []alerts.InboxItem {
		t.Helper()
		items, err := listAll(ctx, svc, alerts.ListOpts{})
		if err != nil {
			t.Fatal(err)
		}
		var live []alerts.InboxItem
		for _, it := range items {
			got, err := svc.Get(ctx, it.ID)
			if err != nil {
				t.Fatal(err)
			}
			if !got.Done {
				live = append(live, *got)
			}
		}
		return live
	}
	msg := "another client opened this WhatsApp session; restart the connector"
	emit("connector.unhealthy", map[string]string{"status": "error", "message": msg, "title": "WhatsApp Ellis"})
	items := open()
	if len(items) != 1 || items[0].Title != "A connection stopped working" || items[0].Body != msg {
		t.Fatalf("items %+v", items)
	}
	first := items[0].ID
	emit("connector.recovered", map[string]string{"status": "listening"})
	if got, err := svc.Get(ctx, first); err != nil || got.DoneBy != alerts.DoneBySystem {
		t.Fatalf("not resolved: %+v %v", got, err)
	}
	emit("connector.unhealthy", map[string]string{"status": "connecting", "message": "no network"})
	items = open()
	if len(items) != 1 || items[0].ID == first {
		t.Fatalf("second outage: %+v", items)
	}
	if items[0].Title != "A connection stopped working" || items[0].Body != "Trebi could not connect it for 10 minutes. no network" {
		t.Fatalf("second item %q %q", items[0].Title, items[0].Body)
	}
}

// TestAlertNoWorkspaceRidesAdmins: an alert with no workspace is an item
// of the admins of each live workspace. Each admin gets the item on their
// own order.
func TestAlertNoWorkspaceRidesAdmins(t *testing.T) {
	t.Parallel()
	w := &sendWorker{token: "test-token-0000"}
	people := &fakePeople{byWS: map[string][]audience.Person{
		"a": {{Name: "Ann", IDs: []string{"a@example.com"}, Role: audience.RoleAdmin}, {Name: "Shared", IDs: []string{"shared@example.com"}, Role: audience.RoleAdmin}},
		"b": {{Name: "Bo", IDs: []string{"b@example.com"}, Role: audience.RoleAdmin}},
		"c": {{Name: "Cy", IDs: []string{"c@example.com"}, Role: audience.RoleAdmin}},
	}}
	svc, _ := railSvc(t, alerts.Options{People: people}, w, nil)
	ctx := context.Background()
	if _, err := svc.Raise(ctx, alerts.RaiseOpts{Kind: alerts.KindAuthMissing, Harness: "claude", Title: "Log in"}); err != nil {
		t.Fatal(err)
	}
	svc.Tick(ctx)
	var to []string
	for _, m := range w.sent() {
		if len(m.To) != 1 {
			t.Fatalf("a mail with more than one reader: %v", m.To)
		}
		to = append(to, m.To...)
	}
	slices.Sort(to)
	if want := []string{"a@example.com", "b@example.com", "c@example.com", "shared@example.com"}; !slices.Equal(to, want) {
		t.Fatalf("mails to %v, want one mail to each of %v", to, want)
	}
}

// doctorClock is a Tick harness that counts doctor walks under a fake clock.
type doctorClock struct {
	now   time.Time
	walks atomic.Int32
}

func (c *doctorClock) svc(t *testing.T) (*alerts.Service, *store.Store) {
	t.Helper()
	return testSvc(t, alerts.Options{
		Now:    func() time.Time { return c.now },
		Doctor: func() []alerts.DoctorFinding { c.walks.Add(1); return nil },
	})
}

func (c *doctorClock) tickAt(t *testing.T, svc *alerts.Service, after time.Duration, want int32) {
	t.Helper()
	c.now = time.Date(2026, 8, 28, 12, 0, 0, 0, time.UTC).Add(after)
	svc.Tick(context.Background())
	if got := c.walks.Load(); got != want {
		t.Fatalf("at +%s: walks = %d, want %d", after, got, want)
	}
}

func TestTickDoctorGap(t *testing.T) {
	t.Parallel()
	c := &doctorClock{}
	svc, st := c.svc(t)
	change := func() {
		t.Helper()
		if _, err := st.Append(context.Background(), store.BusEvent{Topic: "job.updated", Entity: "job", EntityID: "x", Action: "updated"}); err != nil {
			t.Fatal(err)
		}
	}
	c.tickAt(t, svc, 0, 1)
	change()
	c.tickAt(t, svc, time.Second, 1)
	c.tickAt(t, svc, 5*time.Second, 2)
	change()
	c.tickAt(t, svc, 6*time.Second, 2)
	c.tickAt(t, svc, 10*time.Second, 3)
	c.tickAt(t, svc, 20*time.Second, 3)
}

// TestDoctorWalkDoesNotWakeItself: the real walk and its inbox sync emit no
// event that brings the next walk forward.
func TestDoctorWalkDoesNotWakeItself(t *testing.T) {
	t.Parallel()
	var now time.Time
	var walks atomic.Int32
	svc, _ := testSvc(t, alerts.Options{Now: func() time.Time { return now }})
	svc.SetDoctor(func() []alerts.DoctorFinding {
		walks.Add(1)
		return append(svc.CollectDoctorFindings(), alerts.DoctorFinding{ID: "config-missing", Severity: "warn", Code: "config_missing", Message: "no config"})
	})
	t0 := time.Date(2026, 8, 28, 12, 0, 0, 0, time.UTC)
	for _, at := range []time.Duration{0, 6 * time.Second, 12 * time.Second} {
		now = t0.Add(at)
		svc.Tick(context.Background())
	}
	if got := walks.Load(); got != 1 {
		t.Fatalf("walks = %d, want 1", got)
	}
}

// TestRaiseSecretSourceLocked proves a locked secret source raises one item
// that names the jobs and the time, in place of the login item.
func TestRaiseSecretSourceLocked(t *testing.T) {
	t.Parallel()
	at := time.Date(2026, 11, 30, 6, 0, 0, 0, time.Local)
	svc, st := testSvc(t, alerts.Options{
		ConnectionTitle: func(string) string { return "Bitwarden" },
		SecretSource: func(context.Context, string) (bool, []secrets.JobUse) {
			return true, []secrets.JobUse{{Name: "Paying health daily", NextFire: at.Add(time.Hour)}, {Name: "Fly current", NextFire: at}}
		},
	})
	ctx := context.Background()
	const id = "con_01k6a0000000000000000000ab"
	handle := secretSourceHandler(t, svc, st)
	handle(store.BusEvent{Topic: "connector.auth.required", Entity: "connector", EntityID: id, Action: "updated",
		Attrs: map[string]string{"instance": id, "reason": "locked"}})
	items, _ := listAll(ctx, svc, alerts.ListOpts{})
	if len(items) != 1 || items[0].AlertKind != string(alerts.KindSecretSourceLocked) || items[0].Subject != "secret_source/"+id {
		t.Fatalf("items %+v", items)
	}
	it, err := svc.Get(ctx, items[0].ID)
	if err != nil {
		t.Fatal(err)
	}
	if it.Title != "Bitwarden is locked" || it.Hint != "Unlock Bitwarden" {
		t.Fatalf("title %q hint %q", it.Title, it.Hint)
	}
	const body = "2 jobs that run at 06:00 need secrets from it: Fly current, and Paying health daily."
	if it.Body != body {
		t.Fatalf("body %q", it.Body)
	}
	if len(it.Actions) != 1 || it.Actions[0].Label != "Unlock" {
		t.Fatalf("actions %+v", it.Actions)
	}
}

func secretSourceHandler(t *testing.T, svc *alerts.Service, st *store.Store) func(store.BusEvent) {
	t.Helper()
	return func(ev store.BusEvent) {
		t.Helper()
		ctx := context.Background()
		if _, err := st.Append(ctx, ev); err != nil {
			t.Fatal(err)
		}
		frames, err := st.ListBusWith(ctx, store.ListBusOpts{Topics: []string{ev.Topic}, Limit: 100})
		if err != nil || len(frames) == 0 {
			t.Fatalf("frames %v %v", frames, err)
		}
		svc.HandleEvent(ctx, frames[len(frames)-1])
	}
}

// addAdminWorkspace gives workspace-less alerts one workspace to fan out to.
func addAdminWorkspace(t *testing.T, st *store.Store) {
	t.Helper()
	if _, err := workspaces.New(st).AddWith(context.Background(), workspaces.AddOpts{Path: t.TempDir(), Name: "ops", People: adminPeople([]string{"ops@example.com"})}); err != nil {
		t.Fatal(err)
	}
}

// TestPromptStepFailOneAlert: the child of a Prompt step that fails raises
// nothing. Its parent run raises one item. A child that ends well clears no
// item of the job: the parent run does.
func TestPromptStepFailOneAlert(t *testing.T) {
	t.Parallel()
	svc, st := testSvc(t, alerts.Options{})
	router := &passRouter{}
	svc.SetFailureRouter(router)
	frame := map[string]string{"status": "failed", "job_id": "jb_00000000d1", "job_name": "demo", "workspace": "ws",
		"owner_id": "agt_owner", "kind": "job"}
	put := func(id, topic string, extra map[string]string) {
		t.Helper()
		attrs := maps.Clone(frame)
		maps.Copy(attrs, extra)
		if _, err := st.Append(t.Context(), store.BusEvent{Topic: topic, Entity: "run", EntityID: id, Action: "updated", Attrs: attrs}); err != nil {
			t.Fatal(err)
		}
	}
	put("01CHILD", "run.failed", map[string]string{"end_reason": "output", "role": "step"})
	put("01PARENT", "run.failed", map[string]string{"end_reason": "step", "runtime": "steps"})
	svc.Consume(t.Context())
	items, err := listAll(t.Context(), svc, alerts.ListOpts{})
	if router.n != 1 || router.f.RunID != "01PARENT" || err != nil || len(items) != 1 || items[0].RunID != "01PARENT" ||
		items[0].AlertKind != string(alerts.KindRunFailed) {
		t.Fatalf("routes=%d failure=%+v items=%v %v, want one item for the parent", router.n, router.f, items, err)
	}
	put("01CHILD", "run.updated", map[string]string{"end_reason": "sentinel", "status": "complete", "role": "step"})
	svc.Consume(t.Context())
	if items, err = listAll(t.Context(), svc, alerts.ListOpts{}); err != nil || len(items) != 1 || items[0].Done {
		t.Fatalf("a child that ended well changed the item of its job: %+v %v", items, err)
	}
}

// TestRunUpdatedTestNoResolve: a test of a step that ends well changes no
// item. The run_failed item of its job stays until a real run ends well.
func TestRunUpdatedTestNoResolve(t *testing.T) {
	t.Parallel()
	svc, st := testSvc(t, alerts.Options{})
	router := &passRouter{}
	svc.SetFailureRouter(router)
	frame := map[string]string{"job_id": "jb_00000000d1", "job_name": "demo", "workspace": "ws", "owner_id": "agt_owner", "kind": "job"}
	put := func(id, topic string, extra map[string]string) {
		t.Helper()
		attrs := maps.Clone(frame)
		maps.Copy(attrs, extra)
		if _, err := st.Append(t.Context(), store.BusEvent{Topic: topic, Entity: "run", EntityID: id, Action: "updated", Attrs: attrs}); err != nil {
			t.Fatal(err)
		}
	}
	put("01REAL", "run.failed", map[string]string{"end_reason": "failed", "status": "failed"})
	put("01TEST", "run.updated", map[string]string{"end_reason": "result", "status": "complete", "role": "test"})
	put("01TEST", "run.updated", map[string]string{"status": "timed_out", "role": "test"})
	svc.Consume(t.Context())
	items, err := listAll(t.Context(), svc, alerts.ListOpts{})
	if router.n != 1 || router.f.RunID != "01REAL" || err != nil || len(items) != 1 || items[0].RunID != "01REAL" || items[0].Done {
		t.Fatalf("routes=%d failure=%+v items=%+v %v, want one open item for the real run", router.n, router.f, items, err)
	}
}

// TestLoginStep: a step that needs a login raises the text of the step and
// wakes no agent. A login step that the run passed does not count.
func TestLoginStep(t *testing.T) {
	t.Parallel()
	const text = "Log in to shop.example.com in your browser, then run again."
	for _, tc := range []struct {
		name   string
		passed bool // the run goes on after the login step, and another step fails
	}{{name: "raises a notice"}, {name: "continued", passed: true}} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			svc, st := testSvc(t, alerts.Options{})
			router := &passRouter{}
			svc.SetFailureRouter(router)
			onFail := ""
			if tc.passed {
				onFail = `,"on_fail":"continue"`
			}
			exec := func(q string, args ...any) {
				t.Helper()
				if _, err := st.DB().Exec(q, args...); err != nil {
					t.Fatal(err)
				}
			}
			exec(`INSERT INTO runs (id, workspace_id, job_id, kind, runtime, status, end_reason, trace_id, started_at, updated_at, steps_json)
				VALUES ('01RUN', 'ws', 'jb_00000000d1', 'job', 'steps', 'failed', 'step', 't', '2026-12-30T07:00:00Z', '2026-12-30T07:00:04Z', ?)`,
				`{"steps":[{"id":"orders"`+onFail+`},{"id":"work"}]}`)
			row := `INSERT INTO run_steps (run_id, step_id, try, idx, type, status, end_reason, error, started_at) VALUES ('01RUN', ?, 1, ?, 'action', 'failed', ?, ?, '2026-12-30T07:00:00Z')`
			exec(row, "orders", 0, runs.StepEndLogin, text)
			if tc.passed {
				exec(row, "work", 1, runs.StepEndExit, "It failed.")
			}
			put := func(topic, status, end string) {
				t.Helper()
				attrs := map[string]string{"status": status, "end_reason": end, "job_id": "jb_00000000d1", "job_name": "ops/spike",
					"workspace": "ws", "owner_id": "agt_owner", "kind": "job", "runtime": "steps"}
				if _, err := st.Append(t.Context(), store.BusEvent{Topic: topic, Entity: "run", EntityID: "01RUN", Action: "updated", Attrs: attrs}); err != nil {
					t.Fatal(err)
				}
				svc.Consume(t.Context())
			}
			put("run.failed", "failed", "step")
			items, err := listAll(t.Context(), svc, alerts.ListOpts{})
			if err != nil || len(items) != 1 || items[0].AlertKind != string(alerts.KindRunFailed) {
				t.Fatalf("items %+v %v, want one run_failed", items, err)
			}
			it, err := svc.Get(t.Context(), items[0].ID)
			if err != nil || strings.HasSuffix(it.Body, " failed. "+text) == tc.passed || (router.n == 1) != tc.passed {
				t.Fatalf("body %q, %d routes, %v", it.Body, router.n, err)
			}
			put("run.updated", "complete", "result")
			if it, err = svc.Get(t.Context(), it.ID); err != nil || !it.Done {
				t.Fatalf("a complete run left the item open: %+v %v", it, err)
			}
		})
	}
}

// adminPeople makes one admin person for each address.
func adminPeople(addrs []string) []audience.Person {
	people := make([]audience.Person, 0, len(addrs))
	for _, addr := range addrs {
		people = append(people, audience.AdminPerson("", addr))
	}
	return people
}

// passRouter is a failure router that lets each failure go to the inbox. It
// keeps the last failure.
type passRouter struct {
	n int
	f alerts.RunFailure
}

func (r *passRouter) RouteFailure(_ context.Context, f alerts.RunFailure) (bool, error) {
	r.n++
	r.f = f
	return false, nil
}

// warmClock puts the start of a service one minute back, so the service does
// not wait for the reports of the devices.
func warmClock(now func() time.Time) func() time.Time {
	var started atomic.Bool
	return func() time.Time {
		if started.CompareAndSwap(false, true) {
			return now().Add(-time.Minute)
		}
		return now()
	}
}
