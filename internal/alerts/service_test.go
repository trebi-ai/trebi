package alerts_test

import (
	"os"

	"github.com/trebi-ai/trebi/internal/hometest"

	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"maps"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"slices"
	"sort"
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

func TestRegistry(t *testing.T) {
	t.Parallel()
	cases := []struct {
		kind     alerts.Kind
		severity alerts.Severity
		inbox    alerts.InboxKind
		cooldown time.Duration
		reason   string
		allow    bool
	}{
		{alerts.KindWaiting, alerts.SeverityAttention, alerts.InboxApproval, 0, "", true},
		{alerts.KindAuthMissing, alerts.SeverityBlocker, alerts.InboxHealth, 5 * time.Minute, "", true},
		{alerts.KindLimitExceeded, alerts.SeverityBlocker, alerts.InboxHealth, 15 * time.Minute, "", true},
		{alerts.KindUsageWarning, alerts.SeverityAttention, alerts.InboxHealth, 0, "", true},
		{alerts.KindConnectorUnhealthy, alerts.SeverityBlocker, alerts.InboxHealth, 8 * time.Hour, "", true},
		{alerts.KindRunFailed, alerts.SeverityError, alerts.InboxFailure, time.Hour, "idle_timeout", true},
		{alerts.KindRunFailed, alerts.SeverityError, alerts.InboxFailure, time.Hour, "kill", false},
		{alerts.KindRunFailed, alerts.SeverityError, alerts.InboxFailure, time.Hour, "auth", false},
		{alerts.KindResumeExhausted, alerts.SeverityError, alerts.InboxFailure, 0, "", true},
		{alerts.KindMachineDown, alerts.SeverityCritical, alerts.InboxWatchdog, 0, "", true},
		{alerts.KindSendHeld, alerts.SeverityAttention, alerts.InboxApproval, 0, "", true},
	}
	for _, tc := range cases {
		spec, ok := alerts.Lookup(tc.kind)
		if !ok {
			t.Fatalf("missing %s", tc.kind)
		}
		if spec.Severity != tc.severity || spec.InboxKind != tc.inbox || spec.Cooldown != tc.cooldown {
			t.Fatalf("%s: %+v", tc.kind, spec)
		}
		if tc.reason != "" {
			svc, _ := testSvc(t, alerts.Options{})
			id, err := svc.Raise(context.Background(), alerts.RaiseOpts{
				Kind: tc.kind, Subject: "x", Title: "t", EndReason: tc.reason,
			})
			if err != nil {
				t.Fatal(err)
			}
			if tc.allow && id == "" {
				t.Fatalf("%s reason %s: want item", tc.kind, tc.reason)
			}
			if !tc.allow && id != "" {
				t.Fatalf("%s reason %s: B20 should gate", tc.kind, tc.reason)
			}
		}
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

func TestAuthMissingAutoResolve(t *testing.T) {
	t.Parallel()
	svc, st := testSvc(t, alerts.Options{})
	ctx := context.Background()
	id, err := svc.Raise(ctx, alerts.RaiseOpts{Kind: alerts.KindAuthMissing, Harness: "claude", Title: "Auth missing"})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := st.Append(ctx, store.BusEvent{
		Topic: "harness.updated", Entity: "harness", EntityID: "claude", Action: "updated",
		Attrs: map[string]string{"harness": "claude", "auth_ok": "true", "auth_status": "ok"},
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

// TestBackupUsedRaisesOnce: runs on a backup keep one item for the harness.
func TestBackupUsedRaisesOnce(t *testing.T) {
	t.Parallel()
	svc, st := testSvc(t, alerts.Options{})
	ctx := context.Background()
	limitPause(t, st)
	backupEvent(t, st, "r1")
	backupEvent(t, st, "r2")
	svc.Consume(ctx)
	items, err := listAll(ctx, svc, alerts.ListOpts{})
	if err != nil || len(items) != 1 {
		t.Fatalf("%v %v", items, err)
	}
	it := items[0]
	if it.AlertKind != string(alerts.KindHarnessBackup) || it.Subject != "backup/claude" || !strings.HasPrefix(it.Title, "Claude Code uses its backup") {
		t.Fatalf("item %+v", it)
	}
	full, err := svc.Get(ctx, it.ID)
	if err != nil || !strings.Contains(full.Body, "reached its usage limit. New runs go to Codex until") || !strings.Contains(full.Body, "run used the backup so far.") {
		t.Fatalf("body %+v %v", full, err)
	}
}

// TestBackupActions: the item opens the harness and can hold the jobs.
func TestBackupActions(t *testing.T) {
	t.Parallel()
	svc, st := testSvc(t, alerts.Options{})
	ctx := context.Background()
	limitPause(t, st)
	backupEvent(t, st, "r1")
	svc.Consume(ctx)
	items, _ := listAll(ctx, svc, alerts.ListOpts{})
	if len(items) != 1 {
		t.Fatalf("items %v", items)
	}
	a := items[0].Actions
	if len(a) != 2 || a[0].Kind != alerts.ActionReview || a[0].Route != "/settings/harnesses?configure=claude&tab=limits" ||
		a[1].Kind != alerts.ActionHold || a[1].Route != "/v1/pauses/p1/hold" || a[1].Label != "Pause instead" {
		t.Fatalf("actions %+v", a)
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

// TestBackupResolvedOnBackupCleared: the item closes when the backup setting
// clears, and when the limit resets.
func TestBackupResolvedOnBackupCleared(t *testing.T) {
	t.Parallel()
	for _, ev := range []store.BusEvent{
		{Topic: "harness.updated", Entity: "harness", EntityID: "claude", Action: "updated", Attrs: map[string]string{"harness": "claude", "backup": ""}},
		{Topic: "harness.limit_cleared", Entity: "harness", EntityID: "claude", Action: "updated", Attrs: map[string]string{"harness": "claude"}},
	} {
		svc, st := testSvc(t, alerts.Options{})
		ctx := context.Background()
		backupEvent(t, st, "r1")
		svc.Consume(ctx)
		if _, err := st.Append(ctx, ev); err != nil {
			t.Fatal(err)
		}
		svc.Consume(ctx)
		items, err := listAll(ctx, svc, alerts.ListOpts{})
		if err != nil || len(items) != 1 || items[0].DoneBy != alerts.DoneBySystem {
			t.Fatalf("after %s: %+v %v", ev.Topic, items, err)
		}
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

// TestRunSkippedNoAlert: a run that a when: gate or a check step skipped
// raises nothing, on the bus and through the single-event seam.
func TestRunSkippedNoAlert(t *testing.T) {
	t.Parallel()
	svc, st := testSvc(t, alerts.Options{})
	ctx := context.Background()
	svc.HandleEvent(ctx, store.StreamEvent{Topic: "run.skipped", ID: "run1", Action: "updated",
		Attrs: json.RawMessage(`{"end_reason":"when","status":"skipped","kind":"job","job_id":"jb_00000000d1","job_name":"demo","workspace":"ws"}`)})
	if _, err := st.Append(ctx, store.BusEvent{
		Topic: "run.skipped", Entity: "run", EntityID: "run1", Action: "updated",
		Attrs: map[string]string{"end_reason": "check", "status": "skipped", "turn": "1", "job_id": "jb_00000000d1",
			"job_name": "demo", "workspace": "ws", "kind": "job", "runtime": "steps", "role": ""},
	}); err != nil {
		t.Fatal(err)
	}
	svc.Consume(ctx)
	if items, err := listAll(ctx, svc, alerts.ListOpts{}); err != nil || len(items) != 0 {
		t.Fatalf("a skipped run raised %d items: %v %v", len(items), items, err)
	}
}

// TestConsumeRunFailedReportedReason puts the reason of a reported failure in
// the alert body.
func TestConsumeRunFailedReportedReason(t *testing.T) {
	t.Parallel()
	svc, st := testSvc(t, alerts.Options{})
	ctx := context.Background()
	if _, err := st.DB().ExecContext(ctx, `INSERT INTO run_events (run_id, at, kind, source, detail_json) VALUES
		('run1', '2026-10-27T00:00:00Z', 'error', 'wire', '{"message":"LunchMoney is not reachable","class":"reported"}')`); err != nil {
		t.Fatal(err)
	}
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
	got, err := svc.Get(ctx, items[0].ID)
	if err != nil {
		t.Fatal(err)
	}
	if got.Body != "The run of demo failed. The agent said: LunchMoney is not reachable" {
		t.Fatalf("body %q", got.Body)
	}
}

// TestRunFailedRoleNoAlert: a child run of a step, and a test run, wake no
// agent and raise no item. The parent run alerts.
func TestRunFailedRoleNoAlert(t *testing.T) {
	t.Parallel()
	for _, role := range []string{"step", "test"} {
		svc, st := testSvc(t, alerts.Options{})
		router := &passRouter{}
		svc.SetFailureRouter(router)
		if _, err := st.Append(t.Context(), store.BusEvent{
			Topic: "run.failed", Entity: "run", EntityID: "run-" + role, Action: "updated",
			Attrs: map[string]string{"end_reason": "step", "status": "failed", "job_id": "jb_00000000d1", "job_name": "demo",
				"workspace": "ws", "owner_id": "agt_owner", "kind": "job", "runtime": "steps", "role": role},
		}); err != nil {
			t.Fatal(err)
		}
		svc.Consume(t.Context())
		items, err := listAll(t.Context(), svc, alerts.ListOpts{})
		if router.n != 0 || err != nil || len(items) != 0 {
			t.Fatalf("role %s: routes=%d items=%v %v, want none", role, router.n, items, err)
		}
	}
}

// TestRunFailedStepsAlertOnly: a step job whose owner does not take the
// failure raises one run_failed item that says that a step failed. The
// router gets the runtime of the run.
func TestRunFailedStepsAlertOnly(t *testing.T) {
	t.Parallel()
	svc, st := testSvc(t, alerts.Options{})
	router := &passRouter{}
	svc.SetFailureRouter(router)
	if _, err := st.Append(t.Context(), store.BusEvent{
		Topic: "run.failed", Entity: "run", EntityID: "run1", Action: "updated",
		Attrs: map[string]string{"end_reason": "step", "status": "failed", "job_id": "jb_00000000d1", "job_name": "demo",
			"workspace": "ws", "owner_id": "agt_owner", "kind": "job", "runtime": "steps"},
	}); err != nil {
		t.Fatal(err)
	}
	svc.Consume(t.Context())
	items, err := listAll(t.Context(), svc, alerts.ListOpts{})
	if router.n != 1 || router.f.Runtime != "steps" || router.f.OwnerID != "agt_owner" || err != nil || len(items) != 1 ||
		items[0].AlertKind != string(alerts.KindRunFailed) {
		t.Fatalf("routes=%d failure=%+v items=%v %v", router.n, router.f, items, err)
	}
	got, err := svc.Get(t.Context(), items[0].ID)
	if err != nil || !strings.Contains(got.Body, "A step failed.") {
		t.Fatalf("body %q %v", got.Body, err)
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

// TestConsumeMemoryInvalid: a memory that stays damaged for three runs in a
// row raises an item with a body for a person and two actions. memory.valid of the same job closes it; that of
// another job does not.
func TestConsumeMemoryInvalid(t *testing.T) {
	t.Parallel()
	svc, st := testSvc(t, alerts.Options{})
	ctx := context.Background()
	send := func(topic, run, jobID, jobName string, extra map[string]string) {
		t.Helper()
		attrs := map[string]string{"run_id": run, "kind": "job", "workspace": "ws", "job_id": jobID, "job_name": jobName}
		for k, v := range extra {
			attrs[k] = v
		}
		if _, err := st.Append(ctx, store.BusEvent{Topic: topic, Entity: "run", EntityID: run, Action: "updated", Attrs: attrs}); err != nil {
			t.Fatal(err)
		}
		svc.Consume(ctx)
	}
	invalid := func(run, jobID, jobName, detail string) {
		t.Helper()
		send("memory.invalid", run, jobID, jobName, map[string]string{"detail": detail})
	}
	// Two failed runs in a row are not an alert yet; a valid run resets the streak.
	invalid("run0", "jb_00000000d1", "ops/devto-monitor", "x.")
	invalid("run0", "jb_00000000d1", "ops/devto-monitor", "x.")
	send("memory.valid", "run0", "jb_00000000d1", "ops/devto-monitor", nil)
	invalid("run0", "jb_00000000d1", "ops/devto-monitor", "x.")
	invalid("run0", "jb_00000000d1", "ops/devto-monitor", "x.")
	if items, _ := listAll(ctx, svc, alerts.ListOpts{}); len(items) != 0 {
		t.Fatalf("short streak raised items: %v", items)
	}
	invalid("run1", "jb_00000000d1", "ops/devto-monitor", "Line 9: missing section '## Lessons'.")
	for range 3 {
		invalid("run2", "agt_00000000a1", "ellis", "file is missing.")
		invalid("run5", "jb_00000000d3", "ellis/scan", "file is missing.")
	}
	items, err := listAll(ctx, svc, alerts.ListOpts{})
	if err != nil || len(items) != 3 {
		t.Fatalf("items=%v err=%v", items, err)
	}
	byJob := map[string]alerts.InboxItem{}
	for _, it := range items {
		full, err := svc.Get(ctx, it.ID) // a list row has no body
		if err != nil {
			t.Fatal(err)
		}
		byJob[it.JobID] = *full
	}
	job, agent := byJob["jb_00000000d1"], byJob["agt_00000000a1"]
	if job.Title != "devto-monitor cannot save its memory" || !strings.HasPrefix(job.Body, "The memory of devto-monitor is damaged. Trebi cannot save what the job learns") ||
		!strings.Contains(job.Body, " Details: Line 9: missing section '## Lessons'.") {
		t.Fatalf("job item title=%q body=%q", job.Title, job.Body)
	}
	if !strings.HasPrefix(agent.Body, "The memory of ellis is damaged. Trebi cannot save what the agent learns") {
		t.Fatalf("agent body=%q", agent.Body)
	}
	for _, it := range byJob {
		if strings.Contains(it.Title+it.Body, "MEMORY.md") || strings.Contains(it.Title+it.Body, "Log entry") {
			t.Fatalf("developer words in %q / %q", it.Title, it.Body)
		}
	}
	wantJob := []alerts.InboxAction{
		{Kind: alerts.ActionReview, Route: "/jobs/ws/ops%2Fdevto-monitor?tab=memory", Label: "Open memory"},
		{Kind: alerts.ActionFix, Label: "Repair with assistant"},
	}
	if len(job.Actions) != 2 || job.Actions[0].Kind != wantJob[0].Kind || job.Actions[0].Route != wantJob[0].Route || job.Actions[0].Label != wantJob[0].Label || job.Actions[1].Kind != wantJob[1].Kind || job.Actions[1].Label != wantJob[1].Label {
		t.Fatalf("job actions %+v", job.Actions)
	}
	if !strings.HasPrefix(job.Actions[1].Route, "/assistant?prompt=") || !strings.Contains(job.Actions[1].Route, "ops%2Fdevto-monitor") {
		t.Fatalf("repair route %q", job.Actions[1].Route)
	}
	if len(agent.Actions) != 2 || agent.Actions[0].Route != "/agents/ws/ellis?tab=memory" {
		t.Fatalf("agent actions %+v", agent.Actions)
	}
	owned := byJob["jb_00000000d3"]
	if !strings.HasPrefix(owned.Body, "The memory of scan is damaged. Trebi cannot save what the job learns") ||
		len(owned.Actions) != 2 || owned.Actions[0].Route != "/jobs/ws/ellis%2Fscan?tab=memory" {
		t.Fatalf("agent job item body=%q actions=%+v", owned.Body, owned.Actions)
	}

	send("memory.valid", "run3", "jb_00000000d2", "other", nil)
	if open, _ := listAll(ctx, svc, alerts.ListOpts{InboxFilter: alerts.InboxFilter{View: alerts.ViewInbox}}); len(open) != 3 {
		t.Fatalf("another job closed an item: open=%d", len(open))
	}
	send("memory.valid", "run4", "jb_00000000d1", "ops/devto-monitor", nil)
	got, err := svc.Get(ctx, job.ID)
	if err != nil {
		t.Fatal(err)
	}
	if got.DoneBy != alerts.DoneBySystem {
		t.Fatalf("done_by %q want system", got.DoneBy)
	}
	if got, _ := svc.Get(ctx, agent.ID); got.DoneBy != "" {
		t.Fatalf("agent item closed: %q", got.DoneBy)
	}
}

func TestWaitingDwell(t *testing.T) {
	t.Parallel()
	now := time.Date(2026, 8, 28, 12, 0, 0, 0, time.UTC)
	svc, st := testSvc(t, alerts.Options{
		WaitingAfter: 5 * time.Minute,
		Now:          func() time.Time { return now },
	})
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
		t.Fatalf("want waiting item, got %d", len(items))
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

// TestApprovalCreatedNotesWaiting covers the advisory path: approval.created
// without a session.state frame still starts the dwell clock, and the dwelt
// raise carries the question.
func TestApprovalCreatedNotesWaiting(t *testing.T) {
	t.Parallel()
	now := time.Date(2026, 9, 19, 12, 0, 0, 0, time.UTC)
	svc, st := testSvc(t, alerts.Options{
		WaitingAfter: 5 * time.Minute,
		Now:          func() time.Time { return now },
		ApprovalQuestion: func(context.Context, string) string {
			return "Overwrite the nightly report?"
		},
	})
	ctx := context.Background()
	if _, err := st.Append(ctx, store.BusEvent{
		Topic: "approval.created", Attrs: map[string]string{"run_id": "r1"},
	}); err != nil {
		t.Fatal(err)
	}
	svc.Tick(ctx)
	if items, _ := listAll(ctx, svc, alerts.ListOpts{}); len(items) != 0 {
		t.Fatalf("raised before dwell: %v", items)
	}

	now = now.Add(6 * time.Minute)
	svc.Tick(ctx)
	items, _ := listAll(ctx, svc, alerts.ListOpts{})
	if len(items) != 1 {
		t.Fatalf("want waiting item, got %d", len(items))
	}
	got, err := svc.Get(ctx, items[0].ID)
	if err != nil {
		t.Fatal(err)
	}
	if got.AlertKind != "waiting" || got.Body != "An agent waits for your OK: Overwrite the nightly report?" {
		t.Fatalf("item = %+v", got)
	}
}

// TestApprovalCreatedAttachesRaisedItem covers the late question: the dwelt
// item exists first, then approval.created writes the body and arms the mail.
func TestApprovalCreatedAttachesRaisedItem(t *testing.T) {
	t.Parallel()
	now := time.Date(2026, 9, 19, 12, 0, 0, 0, time.UTC)
	question := ""
	svc, st := testSvc(t, alerts.Options{
		WaitingAfter:     5 * time.Minute,
		Now:              func() time.Time { return now },
		ApprovalQuestion: func(context.Context, string) string { return question },
	})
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

	question = "Deploy to production?"
	if _, err := st.Append(ctx, store.BusEvent{
		Topic: "approval.created", Attrs: map[string]string{"run_id": "r1"},
	}); err != nil {
		t.Fatal(err)
	}
	svc.Tick(ctx)
	got, err := svc.Get(ctx, items[0].ID)
	if err != nil {
		t.Fatal(err)
	}
	if got.Title != "An agent needs your OK" || got.Body != "An agent waits for your OK: Deploy to production?" {
		t.Fatalf("title = %q, body = %q", got.Title, got.Body)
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

func TestListCursor(t *testing.T) {
	t.Parallel()
	svc, _ := testSvc(t, alerts.Options{})
	ctx := context.Background()
	for i := 0; i < 3; i++ {
		_, err := svc.Raise(ctx, alerts.RaiseOpts{
			Kind: alerts.KindUsageWarning, Subject: "harness/h" + string(rune('a'+i)), Title: "warn",
		})
		if err != nil {
			t.Fatal(err)
		}
	}
	page, err := svc.List(ctx, alerts.ListOpts{Limit: 2})
	if err != nil || len(page.Items) != 2 || page.NextCursor != page.Items[1].ID {
		t.Fatalf("%+v %v", page, err)
	}
	rest, err := svc.List(ctx, alerts.ListOpts{Limit: 2, Cursor: page.NextCursor})
	if err != nil || len(rest.Items) != 1 || rest.NextCursor != "" {
		t.Fatalf("rest %+v %v", rest, err)
	}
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

func TestDoctorSyncKeepsRevision(t *testing.T) {
	t.Parallel()
	svc, _ := testSvc(t, alerts.Options{})
	ctx := context.Background()
	f := alerts.DoctorFinding{ID: "config-missing", Severity: "warn", Code: "config_missing", Message: "no config"}
	rev := func() int64 {
		items, _ := listAll(ctx, svc, alerts.ListOpts{InboxFilter: alerts.InboxFilter{Kind: alerts.InboxHealth}})
		if len(items) != 1 {
			t.Fatalf("%+v", items)
		}
		return items[0].Revision
	}
	svc.SyncDoctor(ctx, []alerts.DoctorFinding{f})
	first := rev()
	svc.SyncDoctor(ctx, []alerts.DoctorFinding{f})
	if got := rev(); got != first {
		t.Fatalf("revision moved with no change: %d -> %d", first, got)
	}
	f.Message = "no config at all"
	svc.SyncDoctor(ctx, []alerts.DoctorFinding{f})
	if got := rev(); got != first+1 {
		t.Fatalf("revision after change = %d, want %d", got, first+1)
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

func TestListAlertsNewestFirst(t *testing.T) {
	t.Parallel()
	svc, st := testSvc(t, alerts.Options{})
	ctx := context.Background()
	for i := 0; i < 5; i++ {
		if _, err := svc.Raise(ctx, alerts.RaiseOpts{
			Kind: alerts.KindUsageWarning, Subject: fmt.Sprintf("harness/h%d", i), Title: "warn",
		}); err != nil {
			t.Fatal(err)
		}
	}
	all, err := st.ListBus(ctx, 0, []string{"alert.raised"}, 20)
	if err != nil || len(all) != 5 {
		t.Fatalf("raised %d %v", len(all), err)
	}
	got, err := svc.ListAlerts(ctx, time.Time{}, 2, "")
	if err != nil || len(got) != 2 {
		t.Fatalf("list %d %v", len(got), err)
	}
	if got[0].Seq < got[1].Seq {
		t.Fatalf("not newest-first: %d then %d", got[0].Seq, got[1].Seq)
	}
	if got[0].Seq != all[4].Seq || got[1].Seq != all[3].Seq {
		t.Fatalf("limit kept oldest: got %d,%d want %d,%d", got[0].Seq, got[1].Seq, all[4].Seq, all[3].Seq)
	}
	since := all[2].TS
	filtered, err := svc.ListAlerts(ctx, since, 2, "")
	if err != nil || len(filtered) != 2 {
		t.Fatalf("since %d %v", len(filtered), err)
	}
	if filtered[0].Seq != all[4].Seq || filtered[1].Seq != all[3].Seq {
		t.Fatalf("since truncated: got %d,%d", filtered[0].Seq, filtered[1].Seq)
	}
}

// TestRouteAlsoSendTo: a route step with an explicit address also mails
// that address. The order of each person sends the item apart.
func TestRouteAlsoSendTo(t *testing.T) {
	t.Parallel()
	w := &sendWorker{token: "test-token-0000"}
	svc, st := routeSvc(t, alerts.Options{}, []notify.Step{{Via: notify.ViaEmail, To: "ops@example.com"}}, w, nil)
	ctx := context.Background()
	id, err := svc.Raise(ctx, alerts.RaiseOpts{Kind: alerts.KindWaiting, RunID: "r1", Title: "wait"})
	if err != nil {
		t.Fatal(err)
	}
	svc.Consume(ctx)
	sends := w.sent()
	if len(sends) != 1 {
		t.Fatalf("native sends = %d, want 1", len(sends))
	}
	if want := "[Trebi] wait"; sends[0].Subject != want {
		t.Errorf("subject = %q, want %q", sends[0].Subject, want)
	}
	if strings.Contains(sends[0].Text, id) || strings.Contains(sends[0].Text, "r1") {
		t.Errorf("text = %q", sends[0].Text)
	}
	item, err := svc.Get(ctx, id)
	if err != nil {
		t.Fatal(err)
	}
	if item.EmailMessageID != sends[0].MessageID || item.Delivery != alerts.DeliveryDelivered || !slices.Equal(sends[0].To, []string{"ops@example.com"}) {
		t.Errorf("item message id %q delivery %q to %v", item.EmailMessageID, item.Delivery, sends[0].To)
	}
	if len(item.Deliveries) != 1 || item.Deliveries[0].Via != "email" || item.Deliveries[0].Status != "sent" {
		t.Errorf("deliveries %+v", item.Deliveries)
	}
	got := deliveredAttrs(t, st)
	if len(got) != 1 || got[0]["channel"] != "email" || got[0]["index"] != "0" || got[0]["status"] != "ok" ||
		got[0]["message_id"] != sends[0].MessageID {
		t.Errorf("delivered attrs = %v", got)
	}
}

// TestRouteNoDefault: with no route set, the route sends nothing. The
// order of each person sends the item.
func TestRouteNoDefault(t *testing.T) {
	t.Parallel()
	w := &sendWorker{token: "test-token-0000"}
	svc, _ := routeSvc(t, alerts.Options{}, nil, w, nil)
	ctx := context.Background()
	id, err := svc.Raise(ctx, alerts.RaiseOpts{Kind: alerts.KindWaiting, RunID: "r1", Title: "wait"})
	if err != nil {
		t.Fatal(err)
	}
	svc.Consume(ctx)
	if len(w.sent()) != 0 {
		t.Fatalf("the default route sent %d mails", len(w.sent()))
	}
	if item, _ := svc.Get(ctx, id); item.Delivery != alerts.DeliveryInboxOnly {
		t.Fatalf("delivery %q", item.Delivery)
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

// TestRouteEmptyStaysInInbox: an empty route delivers nothing.
func TestRouteEmptyStaysInInbox(t *testing.T) {
	t.Parallel()
	w := &sendWorker{token: "test-token-0000"}
	svc, _ := routeSvc(t, alerts.Options{}, []notify.Step{}, w, nil)
	ctx := context.Background()
	id, err := svc.Raise(ctx, alerts.RaiseOpts{Kind: alerts.KindWaiting, RunID: "r1", Title: "wait"})
	if err != nil {
		t.Fatal(err)
	}
	if len(w.sent()) != 0 {
		t.Fatal("empty route sent mail")
	}
	if item, _ := svc.Get(ctx, id); item.Delivery != alerts.DeliveryInboxOnly {
		t.Fatalf("delivery %q", item.Delivery)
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

// testLayers sets the global route. Every workspace has one admin.
type testLayers struct{ route []notify.Step }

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
	return notify.LayerValues{Route: l.route, RouteSet: l.route != nil}
}

// chanSender is a connector send command that knows only whatsapp.
type chanSender struct {
	mu    sync.Mutex
	fail  bool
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
	return nil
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

// TestUsageWarningClosedWithoutRows: a warned harness whose windows go away
// (the probe rows were of another account) gets its warning closed.
func TestUsageWarningClosedWithoutRows(t *testing.T) {
	t.Parallel()
	svc, st := testSvc(t, alerts.Options{})
	ctx := context.Background()
	if _, err := st.DB().ExecContext(ctx, `INSERT INTO harness_usage
		(harness, window_key, used_percent, source, observed_at) VALUES ('claude-zai', 'weekly', 88, 'probe', '')`); err != nil {
		t.Fatal(err)
	}
	open := func() int {
		t.Helper()
		got, err := svc.List(ctx, alerts.ListOpts{Limit: 10})
		if err != nil {
			t.Fatal(err)
		}
		n := 0
		for _, it := range got.Items {
			if it.AlertKind == string(alerts.KindUsageWarning) && it.DoneAt == nil {
				n++
			}
		}
		return n
	}
	svc.Tick(ctx)
	if n := open(); n != 1 {
		t.Fatalf("warnings = %d", n)
	}
	if _, err := st.DB().ExecContext(ctx, `DELETE FROM harness_usage WHERE harness='claude-zai'`); err != nil {
		t.Fatal(err)
	}
	svc.Tick(ctx)
	if n := open(); n != 0 {
		t.Fatalf("warning stays with no usage row: %d", n)
	}
	if _, warned, _ := st.GetFlag("alerts.usage_warned.claude-zai"); warned {
		t.Fatal("warned flag stays")
	}
}

// TestUsageWarningKeptByBound: a bound above warn_at does not show that the
// use went down, so the warning stays. A bound at or below it clears it.
func TestUsageWarningKeptByBound(t *testing.T) {
	t.Parallel()
	svc, st := testSvc(t, alerts.Options{})
	ctx := context.Background()
	set := func(used, below float64) {
		t.Helper()
		if _, err := st.DB().ExecContext(ctx, `INSERT INTO harness_usage
			(harness, window_key, used_percent, below_percent, source, observed_at) VALUES ('claude', 'five_hour', ?, ?, 'test', '')
			ON CONFLICT (harness, window_key, scope, minutes) DO UPDATE SET used_percent=excluded.used_percent,
			below_percent=excluded.below_percent`, used, below); err != nil {
			t.Fatal(err)
		}
	}
	open := func() int {
		t.Helper()
		got, err := svc.List(ctx, alerts.ListOpts{Limit: 10})
		if err != nil {
			t.Fatal(err)
		}
		n := 0
		for _, it := range got.Items {
			if it.AlertKind == string(alerts.KindUsageWarning) && it.DoneAt == nil {
				n++
			}
		}
		return n
	}
	set(85, 0)
	svc.Tick(ctx)
	if n := open(); n != 1 {
		t.Fatalf("warnings = %d", n)
	}
	set(0, 90)
	svc.Tick(ctx)
	if n := open(); n != 1 {
		t.Fatalf("a bound of 90 closed the warning: %d", n)
	}
	set(0, 75)
	svc.Tick(ctx)
	if n := open(); n != 0 {
		t.Fatalf("a bound of 75 kept the warning: %d", n)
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
	return alerts.New(st, opts), st
}

func TestNotifyDoctorFindings(t *testing.T) {
	t.Parallel()
	w := &sendWorker{token: "test-token-0000"}
	svc, _ := routeSvc(t, alerts.Options{}, []notify.Step{{Via: "nope", To: "x"}, {Via: "email"}}, w, nil)
	var codes []string
	for _, f := range svc.CollectDoctorFindings() {
		if strings.HasPrefix(f.Code, "notify_") {
			codes = append(codes, f.Code+":"+f.Message)
		}
	}
	if len(codes) != 1 || !strings.Contains(codes[0], "notify_route_invalid:notify route of global: step 0 (nope)") {
		t.Fatalf("findings %v", codes)
	}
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

// TestConnectorUpdateAvailable proves an update item with an Update action,
// and that a global version change resolves it.
func TestConnectorUpdateAvailable(t *testing.T) {
	t.Parallel()
	svc, st := testSvc(t, alerts.Options{})
	ctx := context.Background()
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
	handle(store.BusEvent{Topic: "connector.update.available", Entity: "connector", EntityID: "whatsapp", Action: "update.available",
		Attrs: map[string]string{"version": "0.7.0", "current": "0.6.0"}})
	items, _ := listAll(ctx, svc, alerts.ListOpts{})
	if len(items) != 1 || items[0].Subject != "connector/whatsapp" || items[0].AlertKind != string(alerts.KindConnectorUpdate) {
		t.Fatalf("items %+v", items)
	}
	if acts := items[0].Actions; len(acts) != 1 || acts[0].Kind != alerts.ActionUpdate || acts[0].Route != "/v1/connectors/whatsapp/update" {
		t.Fatalf("actions %+v", acts)
	}
	handle(store.BusEvent{Topic: "connector.updated.version", Entity: "connector", EntityID: "whatsapp", Action: "updated.version",
		Attrs: map[string]string{"from": "0.6.0", "to": "0.7.0", "workspace": "ws1"}})
	if open, _ := listAll(ctx, svc, alerts.ListOpts{InboxFilter: alerts.InboxFilter{Unread: true}}); len(open) != 1 {
		t.Fatalf("a workspace update must not resolve: %+v", open)
	}
	handle(store.BusEvent{Topic: "connector.updated.version", Entity: "connector", EntityID: "whatsapp", Action: "updated.version",
		Attrs: map[string]string{"from": "0.6.0", "to": "0.7.0"}})
	if open, _ := listAll(ctx, svc, alerts.ListOpts{InboxFilter: alerts.InboxFilter{Unread: true}}); len(open) != 0 {
		t.Fatalf("open after update: %+v", open)
	}
}

// TestTemplateUpdateInbox proves that an update item opens the review page
// and that the applied version resolves it.
func TestTemplateUpdateInbox(t *testing.T) {
	t.Parallel()
	svc, st := testSvc(t, alerts.Options{})
	ctx := context.Background()
	handle := func(ev store.BusEvent) {
		t.Helper()
		if _, err := st.Append(ctx, ev); err != nil {
			t.Fatal(err)
		}
		frames, err := st.ListBusWith(ctx, store.ListBusOpts{Topics: []string{ev.Topic}, Exact: true, Limit: 100})
		if err != nil || len(frames) == 0 {
			t.Fatalf("frames %v %v", frames, err)
		}
		svc.HandleEvent(ctx, frames[len(frames)-1])
	}
	avail := func(version string) {
		handle(store.BusEvent{Topic: "template.update.available", Entity: "template", EntityID: "tpl_0000000001", Action: "update_available",
			Attrs: map[string]string{"name": "sales-rep", "workspace_id": "ws1", "title": "Sales rep", "version": version, "current": "1.0.0", "commit": "abc"}})
	}
	avail("1.1.0")
	avail("1.2.0")
	items, _ := listAll(ctx, svc, alerts.ListOpts{})
	if len(items) != 1 || items[0].Subject != "template/ws1/sales-rep" || items[0].AlertKind != string(alerts.KindTemplateUpdate) {
		t.Fatalf("items %+v", items)
	}
	full, err := svc.Get(ctx, items[0].ID)
	if err != nil || !strings.HasPrefix(full.Title, "Update available for Sales rep") || !strings.Contains(full.Body, "Version 1.2.0 is available. The template uses 1.0.0.") {
		t.Fatalf("item %+v %v", full, err)
	}
	want := "/agents/templates/sales-rep?scope=installed&ws=ws1&dialog=update"
	if acts := full.Actions; len(acts) != 1 || acts[0].Kind != alerts.ActionReview || acts[0].Route != want || acts[0].Label != "Review update" {
		t.Fatalf("actions %+v", full.Actions)
	}
	handle(store.BusEvent{Topic: "template.updated.version", Entity: "template", EntityID: "tpl_0000000001", Action: "version_updated",
		Attrs: map[string]string{"name": "sales-rep", "workspace_id": "ws1", "from": "1.0.0", "to": "1.2.0"}})
	if open, _ := listAll(ctx, svc, alerts.ListOpts{InboxFilter: alerts.InboxFilter{Unread: true}}); len(open) != 0 {
		t.Fatalf("open after the update: %+v", open)
	}
	handle(store.BusEvent{Topic: "template.update.available", Entity: "template", EntityID: "tpl_0000000002", Action: "update_available",
		Attrs: map[string]string{"name": "global-one", "version": "2.0.0", "current": "1.0.0"}})
	items, _ = listAll(ctx, svc, alerts.ListOpts{InboxFilter: alerts.InboxFilter{Unread: true}})
	if len(items) != 1 || items[0].Subject != "template/global/global-one" {
		t.Fatalf("global items %+v", items)
	}
	if full, _ := svc.Get(ctx, items[0].ID); len(full.Actions) != 1 || full.Actions[0].Route != "/agents/templates/global-one?scope=installed&dialog=update" {
		t.Fatalf("global actions %+v", full.Actions)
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

// TestRequestMailSendApproval: the mail of a send approval asks for the
// answer in Trebi, because a mail reply cannot approve it. The mail shows
// the recipients and the text of the call.
func TestRequestMailSendApproval(t *testing.T) {
	t.Parallel()
	now := time.Date(2026, 12, 19, 12, 0, 0, 0, time.UTC)
	w := &sendWorker{token: "test-token-0000"}
	svc, st := railSvc(t, alerts.Options{
		PublicURL: "https://trebi.example.com",
		Now:       func() time.Time { return now },
		Request: func(_ context.Context, id string) (requests.Request, error) {
			const title = "Send a reply from Gmail?"
			return requests.Request{ID: id, RunID: "r1", Source: requests.SourceOperation, Title: title, Summary: "To: ana@x.com\nHi Ana,",
				Forms: []requests.Form{{Type: requests.TypeConfirm, Title: title,
					Payload: requests.Payload{Operation: &requests.Call{Connection: "gmail", Operation: "reply_send", Sends: true}}}}}, nil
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
	for _, want := range []string{"Send a reply from Gmail?", "To: ana@x.com", "Hi Ana,",
		"Approve or reject it in Trebi. A mail reply cannot approve a message to people.",
		"Answer: https://trebi.example.com/run/r1?tab=session&request=R1"} {
		for _, m := range sends {
			if !strings.Contains(m.Text, want) {
				t.Errorf("mail lacks %q:\n%s", want, m.Text)
			}
		}
	}
	if strings.Contains(sends[0].Text, "Reply approve or reject") {
		t.Errorf("the mail asks for a reply:\n%s", sends[0].Text)
	}
}

// TestAlertMailLink: a mail of an item with no UI route links to the
// inbox item.
func TestAlertMailLink(t *testing.T) {
	t.Parallel()
	w := &sendWorker{token: "test-token-0000"}
	svc, _ := railSvc(t, alerts.Options{PublicURL: "https://trebi.example.com/"}, w, nil)
	ctx := context.Background()
	id, err := svc.Raise(ctx, alerts.RaiseOpts{Kind: alerts.KindMachineDown, Title: "down"})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := svc.Raise(ctx, alerts.RaiseOpts{Kind: alerts.KindWaiting, RunID: "r1", Title: "wait"}); err != nil {
		t.Fatal(err)
	}
	// Each item goes to the admins of each workspace: Fritz and Greta.
	svc.Tick(ctx)
	sends := w.sent()
	if len(sends) != 4 {
		t.Fatalf("sends %+v", sends)
	}
	links := map[string]string{
		"[Trebi] down": "Open in Trebi: https://trebi.example.com/inbox/" + id + "\n",
		"[Trebi] wait": "Open session: https://trebi.example.com/run/r1?tab=session\n",
	}
	for _, m := range sends {
		if want := links[m.Subject]; want == "" || !strings.HasSuffix(m.Text, want) {
			t.Errorf("%s: text %q, want suffix %q", m.Subject, m.Text, want)
		}
	}
	var html string
	for _, m := range sends {
		html += m.HTML
	}
	if !strings.Contains(html, ">Open session</a>") {
		t.Errorf("html lacks the button label")
	}
}

// TestConnectorSubscriptionAlerts proves one item for each watch kind, and
// that a clean sync resolves both.
func TestConnectorSubscriptionAlerts(t *testing.T) {
	t.Parallel()
	svc, st := testSvc(t, alerts.Options{})
	ctx := context.Background()
	synced := func(attrs map[string]string) {
		t.Helper()
		if _, err := st.Append(ctx, store.BusEvent{Topic: "connector.subscriptions.synced", Entity: "connector", EntityID: "con_1", Action: "subscriptions.synced", Attrs: attrs}); err != nil {
			t.Fatal(err)
		}
		frames, err := st.ListBusWith(ctx, store.ListBusOpts{Topics: []string{"connector.subscriptions.synced"}, Limit: 100})
		if err != nil || len(frames) == 0 {
			t.Fatalf("frames %v %v", frames, err)
		}
		svc.HandleEvent(ctx, frames[len(frames)-1])
	}
	bad := map[string]string{"active": "0", "errors": "1", "error": "no access", "action_required": "1", "action": "Paste the code"}
	synced(bad)
	synced(bad)
	items, _ := listAll(ctx, svc, alerts.ListOpts{InboxFilter: alerts.InboxFilter{Unread: true}})
	if len(items) != 2 {
		t.Fatalf("items %+v", items)
	}
	for _, it := range items {
		if it.Subject != "connector/con_1" || len(it.Actions) != 1 || it.Actions[0].Route != "/connectors/con_1?tab=events" {
			t.Fatalf("item %+v", it)
		}
	}
	synced(map[string]string{"active": "2", "errors": "0", "action_required": "0"})
	if open, _ := listAll(ctx, svc, alerts.ListOpts{InboxFilter: alerts.InboxFilter{Unread: true}}); len(open) != 0 {
		t.Fatalf("open after clean sync: %+v", open)
	}
}

type pushSpy struct {
	mu   sync.Mutex
	sent []cloudlink.Alert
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
			// The badge counts the open items of the person only.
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

// scopedLayers sets a job route. Every workspace has one admin.
type scopedLayers struct {
	testLayers
	job []notify.Step
}

func (l scopedLayers) JobLayer(context.Context, string, string) notify.LayerValues {
	return notify.LayerValues{Route: l.job, RouteSet: l.job != nil}
}

func TestDoctorDefaultRouteWithEmailOffIsQuiet(t *testing.T) {
	t.Parallel()
	svc, _ := routeSvc(t, alerts.Options{}, nil, nil, nil)
	if codes := notifyCodes(svc); len(codes) != 0 {
		t.Fatalf("default layer reported %v", codes)
	}
}

func TestDoctorJobRouteWithEmailOffStillReports(t *testing.T) {
	t.Parallel()
	st := openAlertsStore(t)
	if _, err := st.DB().Exec(`INSERT INTO workspaces (id,name,path,git_enabled,created_at,updated_at) VALUES ('ws','ws','/x',0,datetime(),datetime())`); err != nil {
		t.Fatal(err)
	}
	if _, err := st.DB().Exec(`INSERT INTO job_index (id,workspace_id,name,path,kind,active,updated_at) VALUES ('jb_1','ws','daily','/x/daily/JOB.md','job',1,datetime())`); err != nil {
		t.Fatal(err)
	}
	layers := scopedLayers{job: []notify.Step{{Via: notify.ViaEmail, To: "ops@example.com"}}}
	svc := alerts.New(st, alerts.Options{Router: notify.NewResolver(layers, nil, func() bool { return false }), Now: time.Now})
	if codes := notifyCodes(svc); !slices.Equal(codes, []string{"notify_route_invalid"}) {
		t.Fatalf("job layer reported %v", codes)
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

func TestWorkspaceNoAdminFinding(t *testing.T) {
	t.Parallel()
	noAdmin := func(svc *alerts.Service) []string {
		var msgs []string
		for _, f := range svc.CollectDoctorFindings() {
			if f.Code == "workspace_no_admin" {
				msgs = append(msgs, f.ID+"|"+f.Severity+"|"+f.Message)
			}
		}
		return msgs
	}
	t.Run("clean install", func(t *testing.T) {
		t.Parallel()
		svc, _ := routeSvc(t, alerts.Options{}, nil, nil, nil)
		if got := noAdmin(svc); len(got) != 0 {
			t.Fatalf("findings on a clean install: %v", got)
		}
	})
	t.Run("one finding for each workspace with no admin", func(t *testing.T) {
		t.Parallel()
		st := openAlertsStore(t)
		ws := workspaces.New(st)
		ctx := context.Background()
		mk := func(name string, people ...audience.Person) *workspaces.Workspace {
			t.Helper()
			w, err := ws.AddWith(ctx, workspaces.AddOpts{Path: t.TempDir(), Name: name, People: people})
			if err != nil {
				t.Fatal(err)
			}
			return w
		}
		mk("has", adminPeople([]string{"a@example.com"})...)
		bare := mk("bare")
		mk("members", audience.Person{Name: "Max", IDs: []string{"max@example.com"}, Role: audience.RoleMember})
		mk("noaddr", audience.Person{Name: "Ann", IDs: []string{"wa:11@lid"}, Role: audience.RoleAdmin})
		orphan := mk("orphan")
		if _, err := st.DB().ExecContext(ctx, `UPDATE workspaces SET orphaned=1 WHERE id=?`, orphan.ID); err != nil {
			t.Fatal(err)
		}
		// An old trebi.yaml gives no admin, and no command can change it.
		old := mk("old")
		path := filepath.Join(old.Path, "trebi.yaml")
		raw, err := os.ReadFile(path)
		if err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(path, append(raw, []byte("admins: [a@example.com]\n")...), 0o644); err != nil {
			t.Fatal(err)
		}
		// Email is off: the finding does not depend on it.
		var got []string
		for _, f := range alerts.New(st, alerts.Options{Now: time.Now}).CollectDoctorFindings() {
			if f.Code == "workspace_no_admin" {
				got = append(got, f.ID+"|"+f.Severity+"|"+f.Message)
			}
		}
		if len(got) != 4 {
			t.Fatalf("findings %v", got)
		}
		members, _ := ws.GetByName(ctx, "members")
		noaddr, _ := ws.GetByName(ctx, "noaddr")
		for _, tc := range []struct{ ws, fix string }{
			{bare.ID, `trebi workspace set ` + bare.ID + ` --people '[{"name":"you","ids":["you@example.com"],"role":"admin"}]'`},
			{members.ID, "trebi workspace person set members Max --role admin"},
			{noaddr.ID, "trebi workspace person set noaddr Ann --ids <address>"},
			{old.ID, "admins: this key is gone; give the person `role: admin` under people"},
		} {
			var found bool
			for _, g := range got {
				found = found || strings.HasPrefix(g, "workspace-no-admin-"+tc.ws+"|warn|") && strings.Contains(g, tc.fix)
			}
			if !found {
				t.Errorf("no finding for %s with %q in %v", tc.ws, tc.fix, got)
			}
		}
	})
}

func notifyCodes(svc *alerts.Service) []string {
	var codes []string
	for _, f := range svc.CollectDoctorFindings() {
		if strings.HasPrefix(f.Code, "notify_") {
			codes = append(codes, f.Code)
		}
	}
	return codes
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

func TestTickDoctorInterval(t *testing.T) {
	t.Parallel()
	c := &doctorClock{}
	svc, _ := c.svc(t)
	c.tickAt(t, svc, 0, 1)
	c.tickAt(t, svc, 0, 1)
	c.tickAt(t, svc, 2*time.Second, 1)
	c.tickAt(t, svc, 59*time.Second, 1)
	c.tickAt(t, svc, 60*time.Second, 2)
}

func TestTickDoctorAfterChange(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		topic, entity string
		want          int32
	}{
		{"job.updated", "job", 2},
		{"agent.updated", "agent", 2},
		{"skill.updated", "skill", 2},
		{"routing.updated", "routing", 2},
		{"run.updated", "run", 1},
	} {
		t.Run(tc.topic, func(t *testing.T) {
			t.Parallel()
			c := &doctorClock{}
			svc, st := c.svc(t)
			c.tickAt(t, svc, 0, 1)
			if _, err := st.Append(context.Background(), store.BusEvent{Topic: tc.topic, Entity: tc.entity, EntityID: "x", Action: "updated"}); err != nil {
				t.Fatal(err)
			}
			c.tickAt(t, svc, 6*time.Second, tc.want)
		})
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

// TestSecretSourceLockedNeedsSource proves that a connector with no secrets
// block keeps the login item.
func TestSecretSourceLockedNeedsSource(t *testing.T) {
	t.Parallel()
	svc, st := testSvc(t, alerts.Options{
		SecretSource: func(context.Context, string) (bool, []secrets.JobUse) { return false, nil },
	})
	const id = "con_01k6a0000000000000000000ab"
	secretSourceHandler(t, svc, st)(store.BusEvent{Topic: "connector.auth.required", Entity: "connector", EntityID: id, Action: "updated",
		Attrs: map[string]string{"instance": id, "reason": "locked"}})
	items, _ := listAll(context.Background(), svc, alerts.ListOpts{})
	if len(items) != 1 || items[0].AlertKind != string(alerts.KindConnectorAuthRequired) {
		t.Fatalf("items %+v", items)
	}
}

// TestResolveOnConnected proves a connected status resolves the item.
func TestResolveOnConnected(t *testing.T) {
	t.Parallel()
	svc, st := testSvc(t, alerts.Options{
		SecretSource: func(context.Context, string) (bool, []secrets.JobUse) { return true, nil },
	})
	ctx := context.Background()
	const id = "con_01k6a0000000000000000000ab"
	handle := secretSourceHandler(t, svc, st)
	handle(store.BusEvent{Topic: "connector.auth.required", Entity: "connector", EntityID: id, Action: "updated",
		Attrs: map[string]string{"instance": id, "reason": "locked"}})
	if open, _ := listAll(ctx, svc, alerts.ListOpts{InboxFilter: alerts.InboxFilter{Unread: true}}); len(open) != 1 {
		t.Fatalf("open %+v", open)
	}
	handle(store.BusEvent{Topic: "connector.status", Entity: "connector", EntityID: id, Action: "updated",
		Attrs: map[string]string{"instance": id, "state": "connected"}})
	if open, _ := listAll(ctx, svc, alerts.ListOpts{InboxFilter: alerts.InboxFilter{Unread: true}}); len(open) != 0 {
		t.Fatalf("open after connected %+v", open)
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

// backupEvent appends harness.backup_used for a run of claude on codex.
func backupEvent(t *testing.T, st *store.Store, run string) {
	t.Helper()
	if _, err := st.Append(context.Background(), store.BusEvent{
		Topic: "harness.backup_used", Entity: "harness", EntityID: "claude", Action: "updated",
		Attrs: map[string]string{"harness": "claude", "backup": "codex", "run_id": run, "job_id": "j1"},
	}); err != nil {
		t.Fatal(err)
	}
}

// limitPause makes the open limit pause of claude with its end time.
func limitPause(t *testing.T, st *store.Store) {
	t.Helper()
	if _, err := st.DB().Exec(`INSERT INTO pauses (id, scope, target, until_at, missed, source, note, created_by, created_at, updated_at)
		VALUES ('p1', 'harness', 'claude', '2026-08-28T15:00:00Z', 'skip', 'limit', '', 'trebi', '2026-08-28T11:00:00Z', '2026-08-28T11:00:00Z')`); err != nil {
		t.Fatal(err)
	}
}

// addAdminWorkspace gives workspace-less alerts one workspace to fan out to.
func addAdminWorkspace(t *testing.T, st *store.Store) {
	t.Helper()
	if _, err := workspaces.New(st).AddWith(context.Background(), workspaces.AddOpts{Path: t.TempDir(), Name: "ops", People: adminPeople([]string{"ops@example.com"})}); err != nil {
		t.Fatal(err)
	}
}

func TestArtifactAccessActions(t *testing.T) {
	t.Parallel()
	svc, _ := testSvc(t, alerts.Options{})
	ctx := context.Background()
	id, err := svc.Raise(ctx, alerts.RaiseOpts{Kind: alerts.KindArtifactAccess, Subject: "artifact/art_1/access", WorkspaceID: "ws",
		Title: "Allow Pipeline review to use HubSpot?"})
	if err != nil {
		t.Fatal(err)
	}
	it, err := svc.Get(ctx, id)
	if err != nil {
		t.Fatal(err)
	}
	if it.Kind != alerts.InboxApproval || len(it.Actions) != 3 {
		t.Fatalf("item %+v", it)
	}
	allow, review, deny := it.Actions[0], it.Actions[1], it.Actions[2]
	if allow.Kind != alerts.ActionApprove || allow.Route != "/v1/artifacts/art_1/access/decide" || string(allow.Body) != `{"decision":"allow"}` || !allow.Default {
		t.Errorf("allow action %+v", allow)
	}
	if review.Kind != alerts.ActionReview || review.Route != "/artifacts/art_1?details=access" {
		t.Errorf("review action %+v", review)
	}
	if deny.Kind != alerts.ActionDeny || deny.Route != allow.Route || string(deny.Body) != `{"decision":"deny"}` {
		t.Errorf("deny action %+v", deny)
	}
}

// TestAppApprovalActionsLabel proves the actions of the app_approval item: the allow action says "Allow and start" for an app with a service and "Allow" for one with none, and each decide action reaches the same route.
func TestAppApprovalActionsLabel(t *testing.T) {
	t.Parallel()
	service := alerts.AppApprovalActions("art_1", true)
	page := alerts.AppApprovalActions("art_1", false)
	const route = "/v1/apps/art_1/approval/decide"
	if len(service) != 3 || service[0].Label != "Allow and start" || page[0].Label != "Allow" {
		t.Fatalf("the labels: %+v %+v", service, page)
	}
	for _, acts := range [][]alerts.InboxAction{service, page} {
		allow, review, deny := acts[0], acts[1], acts[2]
		if allow.Kind != alerts.ActionApprove || allow.Route != route || string(allow.Body) != `{"decision":"allow"}` || !allow.Default ||
			review.Kind != alerts.ActionReview || review.Route != "/apps/art_1?tab=settings&details=approval" || review.Label != "Show details" ||
			deny.Kind != alerts.ActionDeny || deny.Route != route || string(deny.Body) != `{"decision":"deny"}` || deny.Default {
			t.Errorf("the actions: %+v", acts)
		}
	}
	// A raise with no actions and no title gives the defaults: Allow, and a title that waits for the user.
	svc, _ := testSvc(t, alerts.Options{})
	ctx := context.Background()
	id, err := svc.Raise(ctx, alerts.RaiseOpts{Kind: alerts.KindAppApproval, Subject: "app/art_1/approval"})
	if err != nil {
		t.Fatal(err)
	}
	it, err := svc.Get(ctx, id)
	if err != nil {
		t.Fatal(err)
	}
	if it.Kind != alerts.InboxApproval || it.AlertKind != "app_approval" || it.Title != "An app waits for you" || !it.NeedsAction ||
		len(it.Actions) != 3 || it.Actions[0].Label != "Allow" || it.Actions[1].Label != "Show details" || it.Actions[2].Label != "Deny" {
		t.Fatalf("the item: %+v", it)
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

// TestRequestSignals: a request about money that the agent marks urgent
// gives its item the signals payment and agent_urgent.
func TestRequestSignals(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name    string
		payment bool
		urgent  bool
		signals alerts.Signals
	}{
		{"payment and urgent", true, true, alerts.Signals{Payment: true, AgentUrgent: true}},
		{"neither", false, false, alerts.Signals{}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			svc, st := railSvc(t, alerts.Options{Request: func(_ context.Context, id string) (requests.Request, error) {
				return requests.Request{ID: id, Title: "Pay the invoice?", Payment: tc.payment, Urgent: tc.urgent}, nil
			}}, &sendWorker{token: "test-token-0000"}, nil)
			ctx := context.Background()
			if _, err := st.Append(ctx, requestEvent("request.created")); err != nil {
				t.Fatal(err)
			}
			svc.Tick(ctx)
			items, _ := listAll(ctx, svc, alerts.ListOpts{InboxFilter: alerts.InboxFilter{Kind: alerts.InboxRequest}})
			if len(items) != 1 {
				t.Fatalf("items %+v", items)
			}
			item, err := svc.Get(ctx, items[0].ID)
			if err != nil || item.Signals != tc.signals {
				t.Fatalf("item %+v %v, want signals %+v", item, err, tc.signals)
			}
		})
	}
}
