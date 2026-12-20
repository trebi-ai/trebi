package webhooks

import (
	"context"
	"encoding/json"
	"os"
	"path/filepath"
	"reflect"
	"strconv"
	"strings"
	"testing"

	"github.com/trebi-ai/trebi/internal/cloudlink"
	"github.com/trebi-ai/trebi/internal/connectors"
	"github.com/trebi-ai/trebi/internal/connectors/manifest"
	"github.com/trebi-ai/trebi/internal/entitle"
	"github.com/trebi-ai/trebi/internal/home"
	"github.com/trebi-ai/trebi/internal/job"
	"github.com/trebi-ai/trebi/internal/routing"
	"github.com/trebi-ai/trebi/internal/routing/routingtest"
	"github.com/trebi-ai/trebi/internal/store"
	"github.com/trebi-ai/trebi/internal/storetest"
	"github.com/trebi-ai/trebi/internal/workspaces"
)

// fakeHosted records the signed mint/revoke side.
type fakeHosted struct {
	deleted   []string
	minted    []cloudlink.MintHookRequest
	connected bool
	ent       entitle.State
}

func (f *fakeHosted) Status() cloudlink.Status { return cloudlink.Status{Connected: f.connected} }

func (f *fakeHosted) Entitlement() entitle.State { return f.ent }

func (f *fakeHosted) MintHook(_ context.Context, req cloudlink.MintHookRequest) (cloudlink.Hook, error) {
	f.minted = append(f.minted, req)
	n := strconv.Itoa(len(f.minted))
	return cloudlink.Hook{
		ID:    "01J8YHOOK00000000000000000" + n,
		Token: "tok-" + n,
		URL:   "https://in.example.com/hook/tok-" + n,
	}, nil
}

func (f *fakeHosted) DeleteHook(_ context.Context, id string) error {
	f.deleted = append(f.deleted, id)
	return nil
}

// TestDeliverWritesDocumentedEventPayload pins the event payload shape
// every match expression depends on: body stays a string and label comes
// from the posted path.
func TestDeliverWritesDocumentedEventPayload(t *testing.T) {
	st, conn := jobStack(t)
	svc := New(st, conn, &fakeHosted{})
	ctx := context.Background()
	if _, err := st.DB().Exec(`INSERT INTO cloud_hooks (id, workspace_id, label, url, created_at)
		VALUES ('01J8YHOOK000000000000000009', 'ws-1', 'deploy', 'u', '2026-09-22T10:00:00Z')`); err != nil {
		t.Fatal(err)
	}

	if err := svc.Deliver(ctx, testFrame("01J8YINGRESS000000000000001")); err != nil {
		t.Fatal(err)
	}

	var raw string
	if err := st.DB().QueryRow(`SELECT raw_json FROM events WHERE connector = 'webhook'`).Scan(&raw); err != nil {
		t.Fatalf("events row: %v", err)
	}
	var got map[string]any
	if err := json.Unmarshal([]byte(raw), &got); err != nil {
		t.Fatal(err)
	}
	want := map[string]any{
		"hook_id":      "01J8YHOOK000000000000000009",
		"workspace_id": "ws-1",
		"label":        "deploy",
		"method":       "POST",
		"path":         "/deploy",
		"content_type": "application/json",
		"headers":      map[string]any{"x-github-event": "push"},
		"body":         `{"ref":"refs/heads/main"}`,
		"received_at":  "2026-09-22T10:00:00Z",
	}
	if !reflect.DeepEqual(got, want) {
		t.Fatalf("payload = %+v\nwant %+v", got, want)
	}

	// hook.received carries the id and the path, never the body: the bus
	// is a notification stream, not a log of untrusted payloads.
	var n int
	if err := st.DB().QueryRow(`SELECT COUNT(*) FROM event_log WHERE topic = 'hook.received'`).Scan(&n); err != nil {
		t.Fatal(err)
	}
	if n != 1 {
		t.Fatalf("hook.received events = %d, want 1", n)
	}
	var attrs string
	if err := st.DB().QueryRow(`SELECT attrs_json FROM event_log WHERE topic = 'hook.received'`).Scan(&attrs); err != nil {
		t.Fatal(err)
	}
	if strings.Contains(attrs, "refs/heads/main") || strings.Contains(attrs, "body") {
		t.Fatalf("bus frame leaked the body: %s", attrs)
	}

	// Label comes from the path the sender posted to.
	for path, label := range map[string]string{"/stripe/x": "stripe", "/": "", "": ""} {
		if got := hookLabel(path); got != label {
			t.Errorf("hookLabel(%q) = %q, want %q", path, got, label)
		}
	}
}

// TestDeliverFiresWebhookJobOnce runs the full door: frame → event →
// dispatchTrigger (allowlist, Goja match/extract, policy) → queue.
func TestDeliverFiresWebhookJobOnce(t *testing.T) {
	st, conn := jobStack(t)
	svc := New(st, conn, &fakeHosted{})
	ctx := context.Background()

	if err := svc.Deliver(ctx, testFrame("01J8YINGRESS000000000000001")); err != nil {
		t.Fatal(err)
	}

	var events, queued, outcomes int
	if err := st.DB().QueryRow(`SELECT COUNT(*) FROM events WHERE connector = 'webhook'`).Scan(&events); err != nil {
		t.Fatal(err)
	}
	if events != 1 {
		t.Fatalf("events rows = %d, want 1", events)
	}
	if err := st.DB().QueryRow(`SELECT COUNT(*) FROM event_queue WHERE job_id = (SELECT id FROM job_index WHERE name = 'deploy')`).Scan(&queued); err != nil {
		t.Fatal(err)
	}
	if queued != 1 {
		t.Fatalf("queue items = %d, want 1", queued)
	}
	if err := st.DB().QueryRow(`SELECT COUNT(*) FROM event_outcomes WHERE job_id = (SELECT id FROM job_index WHERE name = 'deploy') AND outcome = 'queued'`).Scan(&outcomes); err != nil {
		t.Fatal(err)
	}
	if outcomes != 1 {
		t.Fatalf("queued outcomes = %d, want 1", outcomes)
	}
	// The extract parsed the string body with json(): vars carry the ref.
	var varsJSON string
	if err := st.DB().QueryRow(`SELECT vars_json FROM event_queue WHERE job_id = (SELECT id FROM job_index WHERE name = 'deploy')`).Scan(&varsJSON); err != nil {
		t.Fatal(err)
	}
	var vars map[string]string
	if err := json.Unmarshal([]byte(varsJSON), &vars); err != nil {
		t.Fatal(err)
	}
	if vars["ref"] != "refs/heads/main" {
		t.Fatalf("vars = %+v, want ref from json(event.body)", vars)
	}
}

// TestDeliverDuplicateFrameIgnored: the frame id is the ledger key, so a
// redelivery after a reconnect fires nothing a second time.
func TestDeliverDuplicateFrameIgnored(t *testing.T) {
	st, conn := jobStack(t)
	svc := New(st, conn, &fakeHosted{})
	ctx := context.Background()

	for range 2 {
		if err := svc.Deliver(ctx, testFrame("01J8YINGRESS000000000000001")); err != nil {
			t.Fatal(err)
		}
	}

	for _, q := range []struct {
		query string
		want  int
	}{
		{`SELECT COUNT(*) FROM events WHERE connector = 'webhook'`, 1},
		{`SELECT COUNT(*) FROM event_queue WHERE job_id = (SELECT id FROM job_index WHERE name = 'deploy')`, 1},
		{`SELECT COUNT(*) FROM cloud_cursors WHERE stream = 'ingress:01J8YINGRESS000000000000001'`, 1},
		{`SELECT COUNT(*) FROM event_log WHERE topic = 'hook.received'`, 1},
	} {
		var n int
		if err := st.DB().QueryRow(q.query).Scan(&n); err != nil {
			t.Fatal(err)
		}
		if n != q.want {
			t.Errorf("%s = %d, want %d", q.query, n, q.want)
		}
	}
}

// TestDeliverOversizedBodyDropped: the daemon caps again on ingress. The
// frame is counted, logged, acked, and never retried.
func TestDeliverOversizedBodyDropped(t *testing.T) {
	st, conn := jobStack(t)
	svc := New(st, conn, &fakeHosted{})
	ctx := context.Background()

	f := testFrame("01J8YINGRESS000000000000002")
	f.Body = strings.Repeat("x", bodyCap+1)
	if err := svc.Deliver(ctx, f); err != nil {
		t.Fatalf("oversized body must settle (ack), got %v", err)
	}
	var n int
	if err := st.DB().QueryRow(`SELECT COUNT(*) FROM events`).Scan(&n); err != nil {
		t.Fatal(err)
	}
	if n != 0 {
		t.Fatalf("events rows = %d, want 0", n)
	}
	svc.mu.Lock()
	drops := svc.drops
	svc.mu.Unlock()
	if drops != 1 {
		t.Fatalf("drops = %d, want 1", drops)
	}
}

// TestCreateDeleteLifecycle proves the hosted object: mint, row, bus
// frame, and revoke with the row gone afterwards.
func TestCreateDeleteLifecycle(t *testing.T) {
	st, conn := openStack(t)
	hosted := &fakeHosted{}
	svc := New(st, conn, hosted)
	ctx := context.Background()

	h, err := svc.Create(ctx, "ws-1", "deploy")
	if err != nil {
		t.Fatal(err)
	}
	if h.ID == "" || h.URL != "https://in.example.com/hook/tok-1" || h.Label != "deploy" || h.CreatedAt == "" {
		t.Fatalf("created = %+v", h)
	}
	list, err := svc.List(ctx)
	if err != nil || len(list) != 1 || list[0].WorkspaceID != "ws-1" {
		t.Fatalf("List = (%+v, %v)", list, err)
	}
	for _, topic := range []string{"hook.created", "hook.deleted"} {
		var n int
		want := 0
		if topic == "hook.created" {
			want = 1
		}
		if err := st.DB().QueryRow(`SELECT COUNT(*) FROM event_log WHERE topic = ?`, topic).Scan(&n); err != nil {
			t.Fatal(err)
		}
		if n != want {
			t.Errorf("%s events = %d, want %d", topic, n, want)
		}
	}

	if err := svc.Delete(ctx, h.ID); err != nil {
		t.Fatal(err)
	}
	if len(hosted.deleted) != 1 || hosted.deleted[0] != h.ID {
		t.Fatalf("revoked = %v, want [%s]", hosted.deleted, h.ID)
	}
	list, err = svc.List(ctx)
	if err != nil || len(list) != 0 {
		t.Fatalf("List after delete = (%+v, %v)", list, err)
	}
	var n int
	if err := st.DB().QueryRow(`SELECT COUNT(*) FROM event_log WHERE topic = 'hook.deleted'`).Scan(&n); err != nil {
		t.Fatal(err)
	}
	if n != 1 {
		t.Errorf("hook.deleted events = %d, want 1", n)
	}
}

// testFrame is one webhook-ingress fixture, the shape the contract pins.
func testFrame(id string) cloudlink.WebhookIngress {
	return cloudlink.WebhookIngress{
		V:           cloudlink.ContractV,
		ID:          id,
		HookID:      "01J8YHOOK000000000000000009",
		Method:      "POST",
		Path:        "/deploy",
		ContentType: "application/json",
		Headers:     map[string]string{"x-github-event": "push"},
		Body:        `{"ref":"refs/heads/main"}`,
		ReceivedAt:  "2026-09-22T10:00:00Z",
	}
}

// openStack wires store + connectors the way the daemon does.
func openStack(t *testing.T) (*store.Store, *connectors.Service) {
	t.Helper()
	dir := t.TempDir()
	home.SetBase(dir)
	t.Setenv("TREBI_HOME", dir)
	t.Cleanup(func() { home.SetBase("") })
	st, err := storetest.OpenPath(filepath.Join(dir, "t.db"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = st.Close() })
	ws := workspaces.New(st)
	return st, connectors.New(st, ws, nil)
}

// jobStack indexes one workspace with a webhook job whose match reads
// event.headers and whose extract keeps the fields the match needs and
// parses the body with json() (dispatch runs extract before match and
// rebinds event to the extracted value).
func jobStack(t *testing.T) (*store.Store, *connectors.Service) {
	t.Helper()
	st, conn := openStack(t)
	wsPath := filepath.Join(home.Base(), "ws")
	agentDir := filepath.Join(wsPath, "agents", "deploy")
	if err := os.MkdirAll(agentDir, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(agentDir, "AGENT.md"), []byte("---\nharness: fake\n---\n\nFire.\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	routingtest.Write(t, wsPath, "webhook", routing.File{Mode: routing.ModeOff, Routes: []routing.Route{{
		Agent: "deploy", Gets: routing.GetsEveryMessage,
		Filter: job.TriggerYAML{
			Match:   `event.headers["x-github-event"] === "push"`,
			Extract: `({ hook_id: event.hook_id, label: event.label, path: event.path, headers: event.headers, ref: json(event.body).ref })`,
		},
	}}})
	ws := workspaces.New(st)
	w, err := ws.Add(context.Background(), wsPath, "hook-ws")
	if err != nil {
		t.Fatal(err)
	}
	if err := ws.RebuildIndex(context.Background(), w); err != nil {
		t.Fatal(err)
	}
	return st, conn
}

// TestConnectorRowCountsAndStatus proves the row counts webhook events of the
// last 24 hours and reports listening only while the link is up.
func TestConnectorRowCountsAndStatus(t *testing.T) {
	st, conn := jobStack(t)
	hosted := &fakeHosted{}
	svc := New(st, conn, hosted)
	ctx := context.Background()
	for _, id := range []string{"01J8YINGRESS000000000000001", "01J8YINGRESS000000000000002"} {
		if err := svc.Deliver(ctx, testFrame(id)); err != nil {
			t.Fatal(err)
		}
	}
	// A redelivery drops at the claim and adds nothing.
	if err := svc.Deliver(ctx, testFrame("01J8YINGRESS000000000000001")); err != nil {
		t.Fatal(err)
	}
	if _, err := st.DB().Exec(`UPDATE events SET received_at='2020-01-01T00:00:00Z' WHERE source_id='01J8YINGRESS000000000000002'`); err != nil {
		t.Fatal(err)
	}
	events := func(row map[string]any) map[string]any { return row["events"].(map[string]any) }
	row := svc.ConnectorRow()
	if got := events(row)["counters"].(map[string]any)["events"]; got != int64(1) {
		t.Fatalf("events counter = %v; want 1", got)
	}
	if events(row)["status"] != "stopped" {
		t.Fatalf("status without a link = %v", events(row)["status"])
	}
	hosted.connected = true
	if got := events(svc.ConnectorRow())["status"]; got != "listening" {
		t.Fatalf("status with a link = %v", got)
	}
}

// TestEnsureHooksMintsAndRevokes proves the connection hook rows: a mint for
// a new connection, a new mint on a spec change, and a revoke when the
// connection no longer wants a hook.
func TestEnsureHooksMintsAndRevokes(t *testing.T) {
	st, conn := openStack(t)
	hosted := &fakeHosted{}
	svc := New(st, conn, hosted)
	ctx := context.Background()
	const id = "con_01j9x7k2m4q8r3t5v6w7y8z9ab"
	spec := manifest.Webhook{Headers: []string{"x-github-event"}}

	if svc.ensure(ctx, map[string]manifest.Webhook{id: spec}) || len(hosted.minted) != 0 {
		t.Fatal("minted without a cloud link")
	}
	if got := svc.HookState(id); got.Reason != connectors.WebhookNotLinked {
		t.Fatalf("state without a link = %+v", got)
	}
	hosted.ent = entitle.State{Linked: true}
	if got := svc.HookState(id); got.Reason != connectors.WebhookNoPlan {
		t.Fatalf("state without the plan = %+v", got)
	}
	hosted.ent.Features = []entitle.Feature{entitle.HostedIngress}

	if !svc.ensure(ctx, map[string]manifest.Webhook{id: spec}) {
		t.Fatal("first ensure changed nothing")
	}
	if len(hosted.minted) != 1 || hosted.minted[0].Label != id || hosted.minted[0].Headers[0] != "x-github-event" {
		t.Fatalf("minted = %+v", hosted.minted)
	}
	h := svc.Hook(id)
	if h == nil || h.URL != "https://in.example.com/hook/tok-1" || len(h.Secret) < 40 {
		t.Fatalf("hook = %+v", h)
	}
	if svc.ensure(ctx, map[string]manifest.Webhook{id: spec}) {
		t.Fatal("the same spec minted again")
	}

	spec.Handshake = []string{"json_echo:challenge"}
	if !svc.ensure(ctx, map[string]manifest.Webhook{id: spec}) || len(hosted.minted) != 2 {
		t.Fatalf("a spec change did not mint again: %+v", hosted.minted)
	}
	if len(hosted.deleted) != 1 || hosted.deleted[0] != "01J8YHOOK000000000000000001" {
		t.Fatalf("revoked = %v", hosted.deleted)
	}

	if !svc.ensure(ctx, map[string]manifest.Webhook{}) || svc.Hook(id) != nil {
		t.Fatal("an unwanted hook stayed")
	}
	if len(hosted.deleted) != 2 {
		t.Fatalf("revoked = %v", hosted.deleted)
	}
}

// TestDeliverRoutesByHookID proves a frame for a connection hook goes to
// the delivery queue of that connection, not to the native connector.
func TestDeliverRoutesByHookID(t *testing.T) {
	st, conn := openStack(t)
	hosted := &fakeHosted{ent: entitle.State{Linked: true, Features: []entitle.Feature{entitle.HostedIngress}}}
	svc := New(st, conn, hosted)
	ctx := context.Background()
	const id = "con_01j9x7k2m4q8r3t5v6w7y8z9ab"
	svc.ensure(ctx, map[string]manifest.Webhook{id: {}})

	f := testFrame("01J8YINGRESS000000000000003")
	f.HookID = "01J8YHOOK000000000000000001"
	f.Handshake = true
	for range 2 {
		if err := svc.Deliver(ctx, f); err != nil {
			t.Fatal(err)
		}
	}
	var conns, events int
	var req string
	if err := st.DB().QueryRow(`SELECT COUNT(*), MAX(connection_id), MAX(request_json) FROM webhook_deliveries`).Scan(&conns, new(string), &req); err != nil {
		t.Fatal(err)
	}
	if conns != 1 || !strings.Contains(req, `"handshake":true`) {
		t.Fatalf("deliveries = %d, request %s", conns, req)
	}
	if err := st.DB().QueryRow(`SELECT COUNT(*) FROM events`).Scan(&events); err != nil {
		t.Fatal(err)
	}
	if events != 0 {
		t.Fatalf("events = %d, want 0", events)
	}
}
