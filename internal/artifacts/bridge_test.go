package artifacts

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"math"
	"os"
	"path/filepath"
	"reflect"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/trebi-ai/trebi/internal/connectors"
	"github.com/trebi-ai/trebi/internal/workspaces"
)

const frameDir = "testdata/contract"

// method is one row of the method table of CONTRACT.md.
type method struct {
	key    string // capability.method
	args   func() any
	result func() any
}

// requestFiles and responseFiles map a fixture to its method key.
var (
	requestFiles = map[string]string{ //nolint:gochecknoglobals // static test table
		"request.connectors.call": "connectors.call", "request.connectors.list": "connectors.list",
		"request.db.get": "db.get", "request.db.put": "db.put", "request.db.list": "db.list", "request.db.delete": "db.delete",
		"request.ask":       "ask.ask",
		"request.data.list": "data.list", "request.data.refresh": "data.refresh", "request.data.append": "data.append",
		"request.downloads.save": "downloads.save",
		"request.assets.put":     "assets.put", "request.assets.list": "assets.list",
		"request.comments.list": "comments.list", "request.comments.add": "comments.add",
		"request.user.get": "user.get",
	}
	responseFiles = map[string]string{ //nolint:gochecknoglobals // static test table
		"response.connectors.call.rows": "connectors.call", "response.connectors.call.json": "connectors.call",
		"response.connectors.list": "connectors.list",
		"response.db.get":          "db.get", "response.db.get.missing": "db.get", "response.db.put": "db.put",
		"response.db.list": "db.list", "response.db.delete": "db.delete",
		"response.ask.text": "ask.ask", "response.ask.json": "ask.ask",
		"response.data.list": "data.list", "response.data.refresh": "data.refresh", "response.data.append": "data.append",
		"response.downloads.save": "downloads.save",
		"response.assets.put":     "assets.put", "response.assets.list": "assets.list",
		"response.comments.list": "comments.list", "response.comments.add": "comments.add",
		"response.user.get": "user.get",
	}
	eventData = map[string]func() any{ //nolint:gochecknoglobals // static test table
		EventDatasetChanged: func() any { return &DatasetChangedData{} },
		EventAccessChanged:  nil,
		EventTheme:          func() any { return &ThemeData{} },
		EventParams:         func() any { return &map[string]string{} },
		EventPageReady:      nil,
		EventPageError:      func() any { return &PageErrorData{} },
		EventCanvasOpen:     func() any { return &CanvasOpenData{} },
		EventCanvasClose:    nil,
		EventCanvasPlay:     func() any { return &CanvasPlayData{} },
		EventCanvasStop:     nil,
		EventCanvasLink:     func() any { return &CanvasLinkData{} },
		EventCanvasStep:     func() any { return &CanvasStepData{} },

		EventCommentFocus:    func() any { return &CommentFocusData{} },
		EventCommentsChanged: nil,
		EventSnapshot:        func() any { return &SnapshotData{} },
		EventSnapshotResult:  func() any { return &SnapshotResultData{} },
	}
)

func TestContractFixtures(t *testing.T) {
	t.Parallel()
	entries, err := os.ReadDir(frameDir)
	mustNoErr(t, err)
	var files []string
	for _, e := range entries {
		if !e.IsDir() && strings.HasSuffix(e.Name(), ".json") && e.Name() != "manifest.schema.json" {
			files = append(files, strings.TrimSuffix(e.Name(), ".json"))
		}
	}

	methods := map[string]method{}
	for _, m := range methodTable() {
		methods[m.key] = m
	}
	known := map[string]bool{}
	mark := func(name string) { known[name] = true }

	// Every method has a request fixture and a response fixture.
	for key := range methods {
		expectTrue(t, slices.Contains(mapValues(requestFiles), key), "no request fixture for "+key)
		expectTrue(t, slices.Contains(mapValues(responseFiles), key), "no response fixture for "+key)
	}

	for name, key := range requestFiles {
		mark(name)
		raw := readFixture(t, name)
		var r Request
		strictRoundTrip(t, name, raw, &r)
		expectEqual(t, Protocol, r.V, name)
		expectEqual(t, FrameRequest, r.Type, name)
		expectEqual(t, key, string(r.Capability)+"."+r.Method, name)
		m := methods[key]
		if args := m.args(); args != nil {
			strictRoundTrip(t, name+" args", r.Args, args)
		} else {
			expectTrue(t, len(r.Args) == 0, "%s: args %s", name, r.Args)
		}
	}
	for name, key := range responseFiles {
		mark(name)
		raw := readFixture(t, name)
		var r Response
		strictRoundTrip(t, name, raw, &r)
		expectEqual(t, Protocol, r.V, name)
		expectEqual(t, FrameResponse, r.Type, name)
		strictRoundTrip(t, name+" result", r.Result, methods[key].result())
	}

	for _, name := range []string{"hello", "ready", "ready.doc", "cancel"} {
		mark(name)
	}
	var hello Hello
	strictRoundTrip(t, "hello", readFixture(t, "hello"), &hello)
	expectEqual(t, Hello{V: Protocol, Type: FrameHello, Runtime: "trebi.js/1"}, hello)
	var ready Ready
	strictRoundTrip(t, "ready", readFixture(t, "ready"), &ready)
	expectEqual(t, FrameReady, ready.Type)
	for _, c := range ready.Capabilities {
		expectTrue(t, slices.Contains(bridgeCaps, c), "unknown capability %q", c)
	}
	var docReady Ready
	strictRoundTrip(t, "ready.doc", readFixture(t, "ready.doc"), &docReady)
	expectEqual(t, "doc", docReady.Artifact.Type)
	expectEqual(t, []Capability{CapAssets, CapComments, CapUser}, docReady.Capabilities)
	var cancel Cancel
	strictRoundTrip(t, "cancel", readFixture(t, "cancel"), &cancel)
	expectEqual(t, FrameCancel, cancel.Type)

	// Every event name has a fixture. The name decides the data type.
	for name, data := range eventData {
		file := "event." + name
		mark(file)
		var e Event
		strictRoundTrip(t, file, readFixture(t, file), &e)
		expectEqual(t, Protocol, e.V, file)
		expectEqual(t, FrameEvent, e.Type, file)
		expectEqual(t, name, e.Name, file)
		if data == nil {
			expectTrue(t, len(e.Data) == 0, "%s: data %s", file, e.Data)
		} else {
			strictRoundTrip(t, file+" data", e.Data, data())
		}
	}

	// Every error code has a fixture, and a fixture has a known code.
	for _, code := range ErrorCodes() {
		file := "error." + code
		mark(file)
		var e ErrorFrame
		strictRoundTrip(t, file, readFixture(t, file), &e)
		expectEqual(t, Protocol, e.V, file)
		expectEqual(t, FrameError, e.Type, file)
		expectEqual(t, code, e.Error.Code, file)
		expectTrue(t, e.ID != "", "%s: empty id", file)
	}
	var confirmFrame ErrorFrame
	mustNoErr(t, json.Unmarshal(readFixture(t, "error."+CodeConfirmNeeded), &confirmFrame))
	checkConfirmDetails(t, confirmFrame.Error)

	// Host to daemon.
	for _, name := range []string{"bridge-call.hello", "bridge-call.request"} {
		mark(name)
		var c BridgeCall
		strictRoundTrip(t, name, readFixture(t, name), &c)
		expectTrue(t, c.Cap != "", "%s: empty cap", name)
		expectTrue(t, (c.Hello == nil) != (c.Request == nil), "%s: exactly one of hello and request", name)
	}
	mark("bridge-confirm")
	var cc ConfirmCall
	strictRoundTrip(t, "bridge-confirm", readFixture(t, "bridge-confirm"), &cc)
	expectTrue(t, slices.Contains([]string{DecisionOnce, DecisionAlways, DecisionDeny}, cc.Decision), "unknown decision %q", cc.Decision)
	mark("bridge-confirm-denied")
	var denied ConfirmDenied
	strictRoundTrip(t, "bridge-confirm-denied", readFixture(t, "bridge-confirm-denied"), &denied)
	expectEqual(t, DecisionDeny, denied.Decision)
	mark("bridge-confirm-required")
	var env struct {
		Error BridgeError `json:"error"`
	}
	strictRoundTrip(t, "bridge-confirm-required", readFixture(t, "bridge-confirm-required"), &env)
	expectEqual(t, CodeConfirmNeeded, env.Error.Code)
	checkConfirmDetails(t, env.Error)

	mark("dataset-index.v1")
	var idx DatasetIndex
	strictRoundTrip(t, "dataset-index.v1", readFixture(t, "dataset-index.v1"), &idx)
	expectEqual(t, IndexVersion, idx.V)
	mustNoErr(t, idx.Schema.check())
	var rows int64
	for _, f := range idx.Files {
		rows += f.Rows
		expectEqual(t, 64, len(f.SHA256))
		expectTrue(t, f.Min != nil, "file has no min")
		expectTrue(t, f.Max != nil, "file has no max")
	}
	expectEqual(t, idx.Rows, rows)
	for _, r := range idx.Head {
		expectEqual(t, len(idx.Schema), len(r))
	}

	// No file without a check.
	for _, f := range files {
		expectTrue(t, known[f], "fixture %s has no check", f)
	}
	for f := range known {
		expectTrue(t, slices.Contains(files, f), "check without fixture: %s", f)
	}
}

func TestHeadCheck(t *testing.T) {
	t.Parallel()
	mustNoErr(t, Head{V: Protocol}.Check())
	for _, v := range []string{"", "trebi-artifact/2", "trebi-artifact"} {
		expectTrue(t, errors.Is(Head{V: v}.Check(), ErrUnknownProtocol), "version %q", v)
	}
}

func TestProtocolNames(t *testing.T) {
	t.Parallel()
	for _, c := range bridgeCaps {
		expectTrue(t, slices.Contains(capabilityKeys, string(c)), "unknown capability key %q", c)
	}
	codes := ErrorCodes()
	expectEqual(t, len(codes), len(slices.Compact(slices.Sorted(slices.Values(codes)))), "duplicate error code")
	expectEqual(t, 64<<20, MaxDownloadBytes)
}

func TestBridgeNotDeclared(t *testing.T) {
	t.Parallel()
	var nd *NotDeclaredError

	r := newBridgeRig(t, nil, user, `{"entry":"index.html","capabilities":{"downloads":{}}}`)
	_, err := r.request(CapConnectors, "list", nil)
	mustErrorAs(t, err, &nd)
	expectEqual(t, "connectors", nd.Capability)
	ready, err := r.b.Hello(context.Background(), r.id, BridgeCall{Cap: r.token(r.id, time.Now().Add(time.Hour)),
		Hello: &Hello{V: Protocol, Type: FrameHello, Runtime: "trebi.js/1"}})
	mustNoErr(t, err)
	expectEqual(t, []Capability{CapDownloads}, ready.Capabilities)
	expectEqual(t, Viewer{Kind: "owner", ID: "owner"}, ready.Viewer)

	r = newBridgeRig(t, nil, user, `{"entry":"index.html","capabilities":{"connectors":{"read":["db.query"],"write":["db.send"]}}}`)
	_, err = r.call(t, "broken", nil)
	mustErrorAs(t, err, &nd)
	expectEqual(t, "db.broken", nd.Name)
	_, err = r.request(CapDB, "get", nil)
	mustErrorAs(t, err, &nd)
	expectEqual(t, 0, r.ops.count(), "a refused call must not reach the operation")
	ready, err = r.b.Hello(context.Background(), r.id, BridgeCall{Cap: r.token(r.id, time.Now().Add(time.Hour)),
		Hello: &Hello{V: Protocol, Type: FrameHello, Runtime: "trebi.js/1"}})
	mustNoErr(t, err)
	expectEqual(t, []Capability{CapConnectors}, ready.Capabilities)
	expectEqual(t, ReadyArtifact{ID: r.id, Version: 1, Title: "Pipeline review", Type: "app"}, ready.Artifact)

	res, err := r.request(CapConnectors, "list", nil)
	mustNoErr(t, err)
	var list ConnectorsListResult
	mustNoErr(t, json.Unmarshal(res.Result, &list))
	expectEqual(t, []DeclaredOp{
		{Connection: "db", Operation: "query", Label: "Run query", Access: AccessAllowed, Gate: "on"},
		{Connection: "db", Operation: "send", Label: "Send message", Write: true, Access: AccessAllowed, Gate: "ask"},
	}, list.Operations)
}

func TestBridgeFrameChecks(t *testing.T) {
	t.Parallel()
	r := newBridgeRig(t, nil, user, accessManifest)
	tok := r.token(r.id, time.Now().Add(time.Hour))
	var inv *InvalidError
	_, err := r.b.Call(context.Background(), r.id, BridgeCall{Cap: tok, Request: &Request{V: "trebi-artifact/9", Type: FrameRequest, ID: "c1", Capability: CapConnectors, Method: "list"}})
	mustErrorAs(t, err, &inv)
	_, err = r.b.Call(context.Background(), r.id, BridgeCall{Cap: tok})
	mustErrorAs(t, err, &inv)
	_, err = r.request(CapConnectors, "nope", nil)
	mustErrorAs(t, err, &inv)
	_, err = r.request(CapConnectors, "call", json.RawMessage(`{"connection":"db","operation":"query","extra":1}`))
	mustErrorAs(t, err, &inv)
	r = newBridgeRig(t, nil, user, `{"entry":"index.html","capabilities":{"data":{}}}`)
	_, err = r.request(CapData, "nope", nil)
	mustErrorAs(t, err, &inv)
}

func TestBridgeCapMismatch(t *testing.T) {
	t.Parallel()
	r := newBridgeRig(t, nil, user, accessManifest)
	other, err := r.s.Put(context.Background(), PutOpts{Workspace: "ws1", Name: "other", Origin: user,
		Files: []FileInput{{Path: "index.html", Data: []byte("<p>o</p>")}}})
	mustNoErr(t, err)
	req := &Request{V: Protocol, Type: FrameRequest, ID: "c1", Capability: CapConnectors, Method: "list"}
	hello := &Hello{V: Protocol, Type: FrameHello}
	for name, token := range map[string]string{
		"other artifact": r.token(other.ArtifactID, time.Now().Add(time.Hour)),
		"expired":        r.token(r.id, time.Now().Add(-time.Minute)),
		"garbage":        "not.a.token",
		"empty":          "",
	} {
		_, err := r.b.Call(context.Background(), r.id, BridgeCall{Cap: token, Request: req})
		mustErrorIs(t, err, ErrUnauthorized, name)
		_, err = r.b.Hello(context.Background(), r.id, BridgeCall{Cap: token, Hello: hello})
		mustErrorIs(t, err, ErrUnauthorized, name)
		_, err = r.b.Confirm(context.Background(), r.id, ConfirmCall{Cap: token, ConfirmID: "cf_x", Decision: DecisionOnce})
		mustErrorIs(t, err, ErrUnauthorized, name)
	}
	expectEqual(t, 0, r.ops.count())
}

func TestBridgeAccessStates(t *testing.T) {
	t.Parallel()
	agent := Origin{Kind: OriginRun, RunID: "r1", OwnerKind: OwnerJob, OwnerID: "job1"}
	r := newBridgeRig(t, nil, agent, accessManifest)
	_, err := r.call(t, "query", nil)
	mustErrorIs(t, err, ErrPendingAccess)
	_, err = r.s.DecideAccess(context.Background(), r.id, DecideAccessOpts{Allow: false})
	mustNoErr(t, err)
	_, err = r.call(t, "query", nil)
	mustErrorIs(t, err, ErrNotAllowed)
	expectEqual(t, 0, r.ops.count())
}

func TestBridgeConfirm(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	r := newBridgeRig(t, nil, user, accessManifest)
	input := map[string]any{"to": "a@example.com"}

	_, err := r.call(t, "query", nil)
	mustNoErr(t, err, "a read runs with no confirm")
	expectTrue(t, !r.ops.last().Artifact.Confirmed, "a read is not confirmed")
	expectTrue(t, r.ops.last().RequireReadOnly, "a read requires read only")

	cf := r.needConfirm(t, "send", input)
	expectEqual(t, "db", cf.Connection)
	expectEqual(t, "DB", cf.ConnectionLabel)
	expectEqual(t, "Send message", cf.OperationLabel)
	expectEqual(t, "Allow DB: Send message?", cf.Title)
	expectEqual(t, input, cf.Input)
	expectEqual(t, &Display{Subject: "Acme"}, cf.Display)
	expectTrue(t, strings.HasPrefix(cf.ConfirmID, "cf_"), "confirm id %q", cf.ConfirmID)
	expectEqual(t, r.now.Add(confirmTTL), cf.ExpiresAt)

	before := r.ops.count()
	res, err := r.confirm(cf.ConfirmID, DecisionOnce)
	mustNoErr(t, err)
	expectEqual(t, "c1", res.ID, "the answer carries the id of the original request")
	expectEqual(t, before+1, r.ops.count())
	got := r.ops.last()
	expectTrue(t, got.Artifact.Confirmed, "the stored call is confirmed")
	expectEqual(t, input, got.Input, "the stored input runs")
	expectTrue(t, !got.RequireReadOnly, "the confirmed call is not read only")
	_, err = r.confirm(cf.ConfirmID, DecisionOnce)
	mustErrorIs(t, err, ErrNotFound, "a confirm answers once")

	cf = r.needConfirm(t, "send", input)
	_, err = r.confirm(cf.ConfirmID, "maybe")
	var inv *InvalidError
	mustErrorAs(t, err, &inv)
	_, err = r.confirm(cf.ConfirmID, DecisionAlways)
	mustNoErr(t, err)
	grants, err := r.s.Access(ctx, r.id)
	mustNoErr(t, err)
	for _, g := range grants {
		expectEqual(t, g.Write, g.Mode == ModeAllow, "only the write operation gets mode allow: %+v", g)
		if g.Write {
			expectEqual(t, "ask", string(g.Gate), "the gate of the operation never changes")
		}
	}
	_, err = r.call(t, "send", input)
	mustNoErr(t, err, "after always the next call needs no confirm")
	expectTrue(t, r.ops.last().Artifact.Confirmed, "the call is confirmed")

	_, err = r.s.SetAccess(ctx, r.id, SetAccessOpts{Connection: "db", Operation: "send", Mode: ModeAsk})
	mustNoErr(t, err)
	cf = r.needConfirm(t, "send", input)
	before = r.ops.count()
	_, err = r.confirm(cf.ConfirmID, DecisionDeny)
	mustErrorIs(t, err, ErrDenied)
	expectEqual(t, before, r.ops.count(), "a denial runs nothing")
	expectEqual(t, []string{"send:confirm", "send:ok", "send:confirm", "send:ok", "send:ok", "send:confirm", "send:denied"}, r.calledOutcomes(t))

	cf = r.needConfirm(t, "send", input)
	r.now = r.now.Add(confirmTTL + time.Second)
	_, err = r.confirm(cf.ConfirmID, DecisionOnce)
	mustErrorIs(t, err, ErrNotFound, "a confirm after the TTL")

	cf = r.needConfirm(t, "send", input)
	_, err = r.s.SetAccess(ctx, r.id, SetAccessOpts{Connection: "db", Operation: "send", State: AccessDenied})
	mustNoErr(t, err)
	_, err = r.confirm(cf.ConfirmID, DecisionOnce)
	mustErrorIs(t, err, ErrNotAllowed, "a denial of the access between the call and the answer")
}

func TestBridgeConfirmLimit(t *testing.T) {
	t.Parallel()
	r := newBridgeRig(t, nil, user, accessManifest)
	first := r.needConfirm(t, "send", nil)
	for i := range maxConfirms {
		r.now = r.now.Add(time.Millisecond)
		r.s.lim = limiter{} // the rate limit is not under test
		r.needConfirm(t, "send", map[string]any{"i": i})
	}
	_, err := r.confirm(first.ConfirmID, DecisionOnce)
	mustErrorIs(t, err, ErrNotFound, "the oldest confirm goes when an artifact holds more than %d", maxConfirms)
}

func TestBridgeWriteRateLimit(t *testing.T) {
	t.Parallel()
	ctx := context.Background()

	t.Run("per minute", func(t *testing.T) {
		t.Parallel()
		r := newBridgeRig(t, nil, user, accessManifest)
		_, err := r.s.SetAccess(ctx, r.id, SetAccessOpts{Connection: "db", Operation: "send", Mode: ModeAllow})
		mustNoErr(t, err)
		for range writesPerMinute {
			_, err := r.call(t, "send", nil)
			mustNoErr(t, err)
		}
		_, err = r.call(t, "send", nil)
		var rl *RateLimitError
		mustErrorAs(t, err, &rl)
		expectTrue(t, rl.RetryAfter > 0, "retry after %s", rl.RetryAfter)
		_, err = r.call(t, "query", nil)
		mustNoErr(t, err, "reads have their own limit")
		r.now = r.now.Add(time.Minute + time.Second)
		_, err = r.call(t, "send", nil)
		mustNoErr(t, err)
	})

	t.Run("denials", func(t *testing.T) {
		t.Parallel()
		r := newBridgeRig(t, nil, user, accessManifest)
		for range denyLimit {
			cf := r.needConfirm(t, "send", nil)
			_, err := r.confirm(cf.ConfirmID, DecisionDeny)
			mustErrorIs(t, err, ErrDenied)
		}
		_, err := r.call(t, "send", nil)
		var rl *RateLimitError
		mustErrorAs(t, err, &rl)
		expectTrue(t, math.Abs(denyOff.Seconds()-rl.RetryAfter.Seconds()) <= 1, "retry after %s, want about %s", rl.RetryAfter, denyOff)
		_, err = r.call(t, "query", nil)
		mustNoErr(t, err, "reads still pass")
		r.now = r.now.Add(denyOff + time.Second)
		r.needConfirm(t, "send", nil)
	})
}

func TestLimiterWindows(t *testing.T) {
	t.Parallel()
	var l limiter
	now := time.Date(2026, 12, 5, 12, 0, 0, 0, time.UTC)
	rules := []rate{{2, time.Minute}, {3, time.Hour}}
	mustNoErr(t, l.allow("k", now, rules...))
	mustNoErr(t, l.allow("k", now.Add(time.Second), rules...))
	var rl *RateLimitError
	mustErrorAs(t, l.allow("k", now.Add(2*time.Second), rules...), &rl)
	expectEqual(t, 58*time.Second, rl.RetryAfter)
	mustNoErr(t, l.allow("k", now.Add(61*time.Second), rules...))
	mustErrorAs(t, l.allow("k", now.Add(2*time.Minute), rules...), &rl, "the hour rule")
	mustNoErr(t, l.allow("other", now, rules...), "keys are separate")
}

func TestBridgeCallerIsOwner(t *testing.T) {
	t.Parallel()
	cases := []struct {
		name   string
		origin Origin
		jobs   Jobs
		want   workspaces.Sender
	}{
		{"agent", Origin{Kind: OriginUser, OwnerKind: OwnerAgent, OwnerID: "agent1"}, fakeJobs{row: workspaces.JobRow{Name: "research"}},
			workspaces.Sender{Kind: workspaces.SenderAgent, Agent: "research"}},
		{"job", Origin{Kind: OriginUser, OwnerKind: OwnerJob, OwnerID: "job1"}, fakeJobs{row: workspaces.JobRow{Name: "research/daily", OwnerName: "research"}},
			workspaces.Sender{Kind: workspaces.SenderJob, Agent: "research", Job: "research/daily"}},
		{"assistant", user, nil, workspaces.Sender{Kind: workspaces.SenderAssistant}},
		{"owner gone", Origin{Kind: OriginUser, OwnerKind: OwnerAgent, OwnerID: "agent1"}, nil, workspaces.Sender{Kind: workspaces.SenderAgent}},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			t.Parallel()
			r := newBridgeRig(t, c.jobs, c.origin, accessManifest)
			_, err := r.call(t, "query", nil)
			mustNoErr(t, err)
			got := r.ops.last()
			expectEqual(t, &connectors.ArtifactCaller{ID: r.id, Version: 1, Viewer: "owner"}, got.Artifact)
			expectEqual(t, c.want, got.Caller.Sender)
			expectEqual(t, "ws1", got.Workspace)
			expectEqual(t, "db", got.Connection)
		})
	}
}

type fakeModel struct {
	mu     sync.Mutex
	asks   []ModelAsk
	answer ModelAnswer
	err    error
}

func (f *fakeModel) Ask(_ context.Context, o ModelAsk) (ModelAnswer, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.asks = append(f.asks, o)
	return f.answer, f.err
}

func TestBridgeAsk(t *testing.T) {
	t.Parallel()
	const askManifest = `{"entry":"index.html","capabilities":{"ask":{}}}`
	agent := Origin{Kind: OriginUser, OwnerKind: OwnerAgent, OwnerID: "agent1"}
	newRig := func(t *testing.T, m *fakeModel) *bridgeRig {
		r := newBridgeRig(t, fakeJobs{row: workspaces.JobRow{Name: "research"}}, agent, askManifest)
		r.b = r.s.Bridge(bridgeOps{r.ops}, m)
		r.s.cfg.AskDailyTokens = 100
		return r
	}
	ask := func(r *bridgeRig, args AskArgs) (Response, error) {
		raw, err := json.Marshal(args)
		mustNoErr(t, err)
		return r.request(CapAsk, "ask", raw)
	}

	t.Run("text", func(t *testing.T) {
		t.Parallel()
		m := &fakeModel{answer: ModelAnswer{Text: "Deal 7 is at risk.", Tokens: 10, TookMS: 120}}
		r := newRig(t, m)
		res, err := ask(r, AskArgs{Prompt: "Which deal?", Data: json.RawMessage(`{"deals":[7]}`)})
		mustNoErr(t, err)
		expectEqual(t, AskReply{Text: "Deal 7 is at risk.", TookMS: 120}, resultOf[AskReply](t, res))
		expectEqual(t, ModelAsk{Workspace: "ws1", Owner: "research", Prompt: "Which deal?", Data: json.RawMessage(`{"deals":[7]}`), Format: AskText}, m.asks[0])
	})

	t.Run("json", func(t *testing.T) {
		t.Parallel()
		for name, ans := range map[string]ModelAnswer{
			"json field": {JSON: json.RawMessage(`["5521"]`)},
			"text":       {Text: `["5521"]`},
			"fence":      {Text: "```json\n[\"5521\"]\n```"},
		} {
			r := newRig(t, &fakeModel{answer: ans})
			res, err := ask(r, AskArgs{Prompt: "Which?", Format: AskJSON})
			mustNoErr(t, err, name)
			reply := resultOf[AskReply](t, res)
			expectJSONEq(t, `["5521"]`, string(reply.JSON), name)
			expectTrue(t, reply.Text == "", "%s: text %q", name, reply.Text)
		}
	})

	t.Run("answer is not json", func(t *testing.T) {
		t.Parallel()
		r := newRig(t, &fakeModel{answer: ModelAnswer{Text: "I think deal 7."}})
		_, err := ask(r, AskArgs{Prompt: "Which?", Format: AskJSON})
		var me *ModelError
		mustErrorAs(t, err, &me)
	})

	t.Run("model fails", func(t *testing.T) {
		t.Parallel()
		r := newRig(t, &fakeModel{err: errors.New("exit status 1")})
		_, err := ask(r, AskArgs{Prompt: "Which?"})
		var me *ModelError
		mustErrorAs(t, err, &me)
		r = newRig(t, &fakeModel{err: fmt.Errorf("%w: harness x is not installed", ErrUnavailable)})
		_, err = ask(r, AskArgs{Prompt: "Which?"})
		mustErrorIs(t, err, ErrUnavailable)
		r = newRig(t, nil)
		r.b = r.s.Bridge(bridgeOps{r.ops}, nil)
		_, err = ask(r, AskArgs{Prompt: "Which?"})
		mustErrorIs(t, err, ErrUnavailable, "no model is bound")
	})

	t.Run("invalid", func(t *testing.T) {
		t.Parallel()
		m := &fakeModel{}
		r := newRig(t, m)
		var inv *InvalidError
		_, err := ask(r, AskArgs{Prompt: "  "})
		mustErrorAs(t, err, &inv)
		_, err = ask(r, AskArgs{Prompt: "x", Format: "xml"})
		mustErrorAs(t, err, &inv)
		_, err = r.request(CapAsk, "other", nil)
		mustErrorAs(t, err, &inv)
		var lim *LimitError
		_, err = ask(r, AskArgs{Prompt: strings.Repeat("x", MaxAskBytes+1)})
		mustErrorAs(t, err, &lim)
		expectTrue(t, len(m.asks) == 0, "the model got %d asks", len(m.asks))
	})

	t.Run("per minute", func(t *testing.T) {
		t.Parallel()
		r := newRig(t, &fakeModel{answer: ModelAnswer{Text: "ok"}})
		for range askPerMinute {
			_, err := ask(r, AskArgs{Prompt: "x"})
			mustNoErr(t, err)
		}
		var rl *RateLimitError
		_, err := ask(r, AskArgs{Prompt: "x"})
		mustErrorAs(t, err, &rl)
		r.now = r.now.Add(time.Minute + time.Second)
		_, err = ask(r, AskArgs{Prompt: "x"})
		mustNoErr(t, err)
	})

	t.Run("daily cap", func(t *testing.T) {
		t.Parallel()
		r := newRig(t, &fakeModel{answer: ModelAnswer{Text: "ok", Tokens: 60}})
		for range 2 {
			_, err := ask(r, AskArgs{Prompt: "x"})
			mustNoErr(t, err)
		}
		var rl *RateLimitError
		_, err := ask(r, AskArgs{Prompt: "x"})
		mustErrorAs(t, err, &rl)
		expectEqual(t, 12*time.Hour, rl.RetryAfter)
		r.now = r.now.Add(12*time.Hour + time.Second)
		_, err = ask(r, AskArgs{Prompt: "x"})
		mustNoErr(t, err, "a new day starts with no usage")
	})
}

func mapValues(m map[string]string) []string {
	out := make([]string, 0, len(m))
	for _, v := range m {
		out = append(out, v)
	}
	return out
}

func methodTable() []method {
	none := func() any { return nil }
	return []method{
		{"connectors.call", func() any { return &ConnectorsCallArgs{} }, func() any { return &ConnectorsCallResult{} }},
		{"connectors.list", none, func() any { return &ConnectorsListResult{} }},
		{"db.get", func() any { return &DBGetArgs{} }, func() any { return &DBGetResult{} }},
		{"db.put", func() any { return &DBPutArgs{} }, func() any { return &DBRecord{} }},
		{"db.list", func() any { return &DBListArgs{} }, func() any { return &DBListResult{} }},
		{"db.delete", func() any { return &DBDeleteArgs{} }, func() any { return &DBDeleteResult{} }},
		{"ask.ask", func() any { return &AskArgs{} }, func() any { return &AskReply{} }},
		{"data.list", none, func() any { return &DataListResult{} }},
		{"data.refresh", func() any { return &DataRefreshArgs{} }, func() any { return &DatasetVersion{} }},
		{"data.append", func() any { return &DataAppendArgs{} }, func() any { return &DatasetVersion{} }},
		{"downloads.save", func() any { return &DownloadsSaveArgs{} }, func() any { return &DownloadsSaveResult{} }},
		{"assets.put", func() any { return &AssetsPutArgs{} }, func() any { return &AssetsPutResult{} }},
		{"assets.list", none, func() any { return &AssetsListResult{} }},
		{"comments.list", func() any { return &CommentsListArgs{} }, func() any { return &CommentsListResult{} }},
		{"comments.add", func() any { return &CommentsAddArgs{} }, func() any { return &Comment{} }},
		{"user.get", none, func() any { return &UserGetResult{} }},
	}
}

// strictRoundTrip decodes raw into v with no unknown field, marshals v and
// checks that the JSON value is the same.
func strictRoundTrip(t *testing.T, name string, raw []byte, v any) {
	t.Helper()
	dec := json.NewDecoder(bytes.NewReader(raw))
	dec.DisallowUnknownFields()
	mustNoErr(t, dec.Decode(v), name)
	back, err := json.Marshal(v)
	mustNoErr(t, err, name)
	var want, got any
	mustNoErr(t, json.Unmarshal(raw, &want), name)
	mustNoErr(t, json.Unmarshal(back, &got), name)
	expectTrue(t, reflect.DeepEqual(want, got), "%s: round trip differs\nfile: %s\ngo:   %s", name, raw, back)
}

func readFixture(t *testing.T, name string) []byte {
	t.Helper()
	raw, err := os.ReadFile(filepath.Join(frameDir, name+".json"))
	mustNoErr(t, err)
	return raw
}

func checkConfirmDetails(t *testing.T, e BridgeError) {
	t.Helper()
	raw, err := json.Marshal(e.Details)
	mustNoErr(t, err)
	var c Confirm
	strictRoundTrip(t, "confirm details", raw, &c)
	expectTrue(t, c.ConfirmID != "", "empty confirm id")
	expectTrue(t, c.ExpiresAt.After(time.Date(2026, 1, 1, 0, 0, 0, 0, time.UTC)), "expiry %s", c.ExpiresAt)
}

// bridgeOps is fakeSources with the gate of an operation in state ask: the
// send operation needs the confirmation of the person.
type bridgeOps struct{ *fakeSources }

func (f bridgeOps) Call(ctx context.Context, c connectors.CallOpts) (connectors.CallResult, error) {
	if c.Operation == "send" && c.Artifact != nil && !c.Artifact.Confirmed {
		f.record(c)
		return connectors.CallResult{}, &connectors.ConfirmError{Operation: "send", Title: "Allow DB: Send message?", Summary: "A page wants to send", Target: "t"}
	}
	return f.fakeSources.Call(ctx, c)
}

func (f *fakeSources) record(c connectors.CallOpts) {
	f.mu.Lock()
	f.calls = append(f.calls, c)
	f.mu.Unlock()
}

func (f *fakeSources) last() connectors.CallOpts {
	f.mu.Lock()
	defer f.mu.Unlock()
	return f.calls[len(f.calls)-1]
}

func (f *fakeSources) count() int {
	f.mu.Lock()
	defer f.mu.Unlock()
	return len(f.calls)
}

// bridgeRig is a service with one allowed app and a bridge over bridgeOps.
type bridgeRig struct {
	s   *Service
	b   *Bridge
	ops *fakeSources
	id  string
	now time.Time
}

func TestBridgeSaveAs(t *testing.T) {
	t.Parallel()
	const manifest = `{"entry":"index.html","capabilities":{"data":{},"connectors":{"read":[{"connection":"db","operation":"query"}]}},
"datasets":{"notes":{"write":true},"plain":{}}}`
	r := newBridgeRig(t, nil, user, manifest)
	save := func(as string) error {
		raw, err := json.Marshal(ConnectorsCallArgs{Connection: "db", Operation: "query", SaveAs: as})
		mustNoErr(t, err)
		_, err = r.request(CapConnectors, "call", raw)
		return err
	}

	mustNoErr(t, save("notes"))
	dv, err := r.s.DatasetVersions(context.Background(), r.id, "notes", 10)
	mustNoErr(t, err)
	expectEqual(t, 1, len(dv))
	expectEqual(t, int64(1), dv[0].Rows)
	expectEqual(t, "page", dv[0].Actor)

	// The check runs before the operation: a bad name makes no call.
	calls := len(r.ops.calls)
	var nd *NotDeclaredError
	mustErrorAs(t, save("plain"), &nd)
	mustErrorAs(t, save("nope"), &nd)
	expectEqual(t, calls, len(r.ops.calls))
}

func newBridgeRig(t *testing.T, jobs Jobs, o Origin, manifest string) *bridgeRig {
	t.Helper()
	src := &fakeSources{}
	r := &bridgeRig{ops: src, now: time.Date(2026, 12, 5, 12, 0, 0, 0, time.UTC)}
	r.s = newTestService(t, nil, jobs).WithOperations(src).WithAlerts(&fakeAlerts{}).WithLinker(NewLinker(bytes.Repeat([]byte{7}, 32)))
	r.s.now = func() time.Time { return r.now }
	v, err := putApp(t, r.s, o, manifest)
	mustNoErr(t, err)
	r.id = v.ArtifactID
	r.b = r.s.Bridge(bridgeOps{src}, nil)
	return r
}

var user = Origin{Kind: OriginUser, OwnerKind: OwnerAssistant} //nolint:gochecknoglobals // test value

func (r *bridgeRig) token(id string, expires time.Time) string {
	return r.s.linker.Mint(Cap{ArtifactID: id, N: 1, Viewer: "owner", Expires: expires})
}

func (r *bridgeRig) call(t *testing.T, op string, input map[string]any) (Response, error) {
	t.Helper()
	args, err := json.Marshal(ConnectorsCallArgs{Connection: "db", Operation: op, Input: input, Display: &Display{Subject: "Acme"}})
	mustNoErr(t, err)
	return r.request(CapConnectors, "call", args)
}

func (r *bridgeRig) request(c Capability, method string, args json.RawMessage) (Response, error) {
	return r.b.Call(context.Background(), r.id, BridgeCall{Cap: r.token(r.id, time.Now().Add(time.Hour)),
		Request: &Request{V: Protocol, Type: FrameRequest, ID: "c1", Capability: c, Method: method, Args: args}})
}

func (r *bridgeRig) confirm(id, decision string) (Response, error) {
	return r.b.Confirm(context.Background(), r.id, ConfirmCall{Cap: r.token(r.id, time.Now().Add(time.Hour)), ConfirmID: id, Decision: decision})
}

// needConfirm calls op and returns the confirm that the daemon keeps.
func (r *bridgeRig) needConfirm(t *testing.T, op string, input map[string]any) Confirm {
	t.Helper()
	_, err := r.call(t, op, input)
	var need *ConfirmRequiredError
	mustErrorAs(t, err, &need)
	return need.Confirm
}

func (r *bridgeRig) calledOutcomes(t *testing.T) []string {
	t.Helper()
	evs, err := r.s.st.ListBus(context.Background(), 0, []string{"artifact.called"}, 100)
	mustNoErr(t, err)
	var out []string
	for _, ev := range evs {
		var a struct {
			Outcome   string `json:"outcome"`
			Operation string `json:"operation"`
		}
		mustNoErr(t, json.Unmarshal(ev.Attrs, &a))
		out = append(out, a.Operation+":"+a.Outcome)
	}
	return out
}

func note(msg []any) string {
	switch len(msg) {
	case 0:
		return ""
	case 1:
		return ": " + fmt.Sprint(msg[0])
	}
	return ": " + fmt.Sprintf(fmt.Sprint(msg[0]), msg[1:]...)
}

func mustNoErr(t *testing.T, err error, msg ...any) {
	t.Helper()
	if err != nil {
		t.Fatalf("unexpected error%s: %v", note(msg), err)
	}
}

func mustErrorAs(t *testing.T, err error, target any, msg ...any) {
	t.Helper()
	if !errors.As(err, target) {
		t.Fatalf("error %v is not %T%s", err, target, note(msg))
	}
}

func mustErrorIs(t *testing.T, err, target error, msg ...any) {
	t.Helper()
	if !errors.Is(err, target) {
		t.Fatalf("error %v is not %v%s", err, target, note(msg))
	}
}

func expectEqual(t *testing.T, want, got any, msg ...any) {
	t.Helper()
	if !reflect.DeepEqual(want, got) {
		t.Fatalf("got %+v, want %+v%s", got, want, note(msg))
	}
}

func expectTrue(t *testing.T, ok bool, msg ...any) {
	t.Helper()
	if !ok {
		t.Fatalf("condition is false%s", note(msg))
	}
}

func expectJSONEq(t *testing.T, want, got string, msg ...any) {
	t.Helper()
	var w, g any
	mustNoErr(t, json.Unmarshal([]byte(want), &w), msg...)
	mustNoErr(t, json.Unmarshal([]byte(got), &g), msg...)
	expectEqual(t, w, g, msg...)
}
