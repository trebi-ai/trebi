package requests

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"reflect"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/trebi-ai/trebi/internal/entitle"
	"github.com/trebi-ai/trebi/internal/job"
	"github.com/trebi-ai/trebi/internal/outbox"
	"github.com/trebi-ai/trebi/internal/runs"
	"github.com/trebi-ai/trebi/internal/store"
	"github.com/trebi-ai/trebi/internal/storetest"
	"github.com/trebi-ai/trebi/internal/tools"
)

type fakeRuns struct {
	mu     sync.Mutex
	runs   map[string]*runs.Run
	gate   runs.ParkGate
	parker *runs.Parker
	events []runEvent
}

func (f *fakeRuns) put(r runs.Run) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.runs[r.ID] = &r
}

func (f *fakeRuns) setStatus(id string, st runs.Status) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.runs[id].Status = st
}

func (f *fakeRuns) Get(_ context.Context, id string) (*runs.Run, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	r, ok := f.runs[id]
	if !ok {
		return nil, fmt.Errorf("run %s: not found", id)
	}
	c := *r
	return &c, nil
}

func (f *fakeRuns) Unpark(ctx context.Context, id string, end runs.EndReason) error {
	if waiting, ready, _ := f.gate.Open(ctx, id); waiting || ready {
		return nil
	}
	f.mu.Lock()
	defer f.mu.Unlock()
	r := f.runs[id]
	if r == nil || r.Status != runs.StatusParked {
		return runs.ErrNotParked
	}
	r.Status, r.EndReason = runs.StatusComplete, end
	return nil
}

func (f *fakeRuns) AddEvent(_ context.Context, runID, kind, _ string, detail any) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.events = append(f.events, runEvent{runID, kind, detail})
}

type runEvent struct {
	runID, kind string
	detail      any
}

func (f *fakeRuns) Deliver(ctx context.Context, id string, extra ...runs.ParkDelivery) (runs.DeliverResult, error) {
	return f.parker.Deliver(ctx, id, extra...)
}

type launchCall struct {
	path, prevID, prompt string
	reason               runs.RunReason
}

type fakeLauncher struct {
	mu        sync.Mutex
	calls     []launchCall
	resumeErr error
	freshErr  error
	rs        *fakeRuns
}

func (f *fakeLauncher) record(c launchCall, err error) (*runs.Run, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.calls = append(f.calls, c)
	if err != nil {
		return nil, err
	}
	prev, _ := f.rs.Get(context.Background(), c.prevID) // the test put it
	// A resume reopens the run as its next turn; a fresh run is a new row.
	next := runs.Run{ID: c.prevID, Status: runs.StatusRunning, Reason: c.reason, TurnCount: 2}
	if c.path == "fresh" {
		next = runs.Run{ID: fmt.Sprintf("%s-next%d", c.prevID, len(f.calls)), Status: runs.StatusRunning, Reason: c.reason, PreviousRunID: c.prevID, TurnCount: 1}
	}
	if prev != nil {
		next.JobID, next.JobName, next.Workspace, next.Kind, next.SessionID, next.WorkingDir = prev.JobID, prev.JobName, prev.Workspace, prev.Kind, prev.SessionID, prev.WorkingDir
		if c.path != "fresh" {
			next.Reason, next.TurnCount = prev.Reason, prev.TurnCount+1
		}
	}
	f.rs.put(next)
	return &next, nil
}

func (f *fakeLauncher) Resume(_ context.Context, prevID string, o runs.ResumeOpts) (*runs.Run, error) {
	return f.record(launchCall{path: "resume", prevID: prevID, prompt: o.Prompt, reason: o.Reason}, f.resumeErr)
}

func (f *fakeLauncher) Fresh(_ context.Context, prevID string, o runs.ResumeOpts) (*runs.Run, error) {
	return f.record(launchCall{path: "fresh", prevID: prevID, prompt: o.Prompt, reason: o.Reason}, f.freshErr)
}

func (f *fakeLauncher) Calls() []launchCall {
	f.mu.Lock()
	defer f.mu.Unlock()
	return append([]launchCall(nil), f.calls...)
}

type fakeGrant struct{ ok atomic.Bool }

func (f *fakeGrant) Entitlement() entitle.State {
	if !f.ok.Load() {
		return entitle.State{Linked: true, Plan: "free"}
	}
	return entitle.State{Linked: true, Plan: "pro_cloud", Features: []entitle.Feature{entitle.Requests}}
}

type clock struct {
	mu sync.Mutex
	t  time.Time
}

func (c *clock) now() time.Time {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.t
}

func (c *clock) add(d time.Duration) {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.t = c.t.Add(d)
}

type harness struct {
	svc    *Service
	st     *store.Store
	rs     *fakeRuns
	launch *fakeLauncher
	grant  *fakeGrant
	clock  *clock
	dbPath string
	dir    string
}

func newHarness(t *testing.T) *harness {
	t.Helper()
	dir := t.TempDir()
	h := &harness{
		rs:     &fakeRuns{runs: map[string]*runs.Run{}},
		grant:  &fakeGrant{},
		clock:  &clock{t: time.Date(2026, 9, 28, 10, 0, 0, 0, time.UTC)},
		dbPath: filepath.Join(dir, "trebi.db"),
		dir:    dir,
	}
	h.grant.ok.Store(true)
	h.launch = &fakeLauncher{rs: h.rs}
	h.open(t)
	return h
}

func (h *harness) open(t *testing.T) {
	t.Helper()
	st, err := storetest.OpenPath(h.dbPath)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { st.Close() })
	h.st = st
	h.svc = NewService(st, h.rs, h.grant, NewReportStore(filepath.Join(h.dir, "requests")), Options{}).WithClock(h.clock.now)
	h.rs.gate, h.rs.parker = h.svc, runs.NewParker(h.rs, h.launch, h.svc)
}

// run adds a live run with a session and a working dir.
func (h *harness) run(t *testing.T, id string) tools.Actor {
	t.Helper()
	wd := filepath.Join(h.dir, "wd-"+id)
	if err := os.MkdirAll(wd, 0o755); err != nil {
		t.Fatal(err)
	}
	h.rs.put(runs.Run{
		ID: id, Workspace: "ws1", JobID: "mail", JobName: "mail", Kind: "job", Status: runs.StatusRunning,
		SessionID: "sess-" + id, Harness: "claude", Runtime: "cli", WorkingDir: wd,
		ConversationKey: "ck", ConversationID: "cid",
	})
	return tools.Actor{RunID: id, Kind: "job", JobID: "mail", Job: "mail", WorkspaceID: "ws1"}
}

func (h *harness) create(t *testing.T, actor tools.Actor, o CreateOpts) Request {
	t.Helper()
	if len(o.Forms) == 0 {
		o.Forms = []FormOpts{confirm("Delete the old branch")}
	}
	r, err := h.svc.Create(context.Background(), actor, o)
	if err != nil {
		t.Fatal(err)
	}
	return r
}

func (h *harness) approve(t *testing.T, id string) Request {
	t.Helper()
	r, err := h.svc.Answer(context.Background(), id, approveAll(h.get(t, id)), 0)
	if err != nil {
		t.Fatal(err)
	}
	return r
}

func (h *harness) get(t *testing.T, id string) Request {
	t.Helper()
	r, err := h.svc.Get(context.Background(), id)
	if err != nil {
		t.Fatal(err)
	}
	return r
}

func (h *harness) topics(t *testing.T, topic string) int {
	t.Helper()
	var n int
	if err := h.st.DB().QueryRow(`SELECT COUNT(*) FROM event_log WHERE topic=?`, topic).Scan(&n); err != nil {
		t.Fatal(err)
	}
	return n
}

func TestCreateNeedsRunActor(t *testing.T) {
	t.Parallel()
	h := newHarness(t)
	for _, a := range []tools.Actor{{}, {Kind: "assistant", Conversation: "c1"}} {
		if _, err := h.svc.Create(context.Background(), a, CreateOpts{Forms: []FormOpts{confirm("x")}}); !errors.Is(err, ErrNotRun) {
			t.Errorf("actor %+v: err %v", a, err)
		}
	}
}

func TestCreateNeedsPlan(t *testing.T) {
	t.Parallel()
	h := newHarness(t)
	actor := h.run(t, "RUN1")
	h.grant.ok.Store(false)
	if _, err := h.svc.Create(context.Background(), actor, CreateOpts{Forms: []FormOpts{confirm("x")}}); !errors.Is(err, ErrPlan) {
		t.Fatalf("err %v", err)
	}
	h.grant.ok.Store(true)
	r := h.create(t, actor, CreateOpts{})
	if h.topics(t, "request.created") != 1 || r.Status != StatusPending {
		t.Fatalf("created %+v", r)
	}
}

func TestCreateSnapshotsReport(t *testing.T) {
	t.Parallel()
	h := newHarness(t)
	actor := h.run(t, "RUN1")
	run, _ := h.rs.Get(context.Background(), "RUN1")
	path := filepath.Join(run.WorkingDir, "report.md")
	if err := os.WriteFile(path, []byte("# v1\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	r := h.create(t, actor, CreateOpts{Forms: []FormOpts{{Type: TypeConfirm, Title: "x", Report: "report.md"}}})
	if err := os.WriteFile(path, []byte("# v2\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	f, err := h.svc.Reports().Open(r.ID, 0, r.Forms[0].ReportKind)
	if err != nil {
		t.Fatal(err)
	}
	buf := make([]byte, 16)
	n, _ := f.Read(buf)
	f.Close()
	if string(buf[:n]) != "# v1\n" || r.Forms[0].ReportKind != "markdown" || r.Forms[0].ReportSHA256 == "" {
		t.Fatalf("snapshot %q kind %s", buf[:n], r.Forms[0].ReportKind)
	}
	big := filepath.Join(run.WorkingDir, "big.html")
	if err := os.WriteFile(big, []byte(strings.Repeat("x", 6<<20)), 0o644); err != nil {
		t.Fatal(err)
	}
	for _, rel := range []string{"../escape.md", "big.html", "report.txt", "missing.md"} {
		var fe *FieldError
		_, err := h.svc.Create(context.Background(), actor, CreateOpts{Forms: []FormOpts{{Type: TypeConfirm, Title: "x", Report: rel}}})
		if !errors.As(err, &fe) || fe.Field != "report" {
			t.Errorf("%s: err %v", rel, err)
		}
	}
}

func TestAnswerOnce(t *testing.T) {
	t.Parallel()
	h := newHarness(t)
	r := h.create(t, h.run(t, "RUN1"), CreateOpts{})
	h.approve(t, r.ID)
	reject := AnswerIn{Forms: []FormAnswerIn{{FormAnswer: FormAnswer{Decision: DecisionReject}}}, By: ByUser, Via: ViaUI}
	got, err := h.svc.Answer(context.Background(), r.ID, reject, 0)
	if !errors.Is(err, ErrClosed) || got.Forms[0].Answer == nil || got.Forms[0].Answer.Decision != DecisionApprove {
		t.Fatalf("second answer: %v %+v", err, got.Forms[0].Answer)
	}
	if got.Answered == nil || got.Answered.By != ByUser || got.Answered.Via != ViaUI {
		t.Fatalf("answered %+v", got.Answered)
	}
	if _, err := h.svc.Dismiss(context.Background(), r.ID, ByUser); !errors.Is(err, ErrClosed) {
		t.Fatalf("dismiss closed: %v", err)
	}
}

func TestAnswerIfMatch(t *testing.T) {
	t.Parallel()
	h := newHarness(t)
	r := h.create(t, h.run(t, "RUN1"), CreateOpts{})
	if _, err := h.svc.Answer(context.Background(), r.ID, approveAll(r), r.Revision+1); !errors.Is(err, ErrConflict) {
		t.Fatalf("stale: %v", err)
	}
	got, err := h.svc.Answer(context.Background(), r.ID, approveAll(r), r.Revision)
	if err != nil || got.Revision != r.Revision+1 {
		t.Fatalf("fresh: %v rev %d", err, got.Revision)
	}
}

// TestCreateJoinsOpenRequest pins the batch rule: a create call adds a form
// to the open request of the run. A chain request is a separate source.
func TestCreateJoinsOpenRequest(t *testing.T) {
	t.Parallel()
	h := newHarness(t)
	actor := h.run(t, "RUN1")
	first := h.create(t, actor, CreateOpts{Title: "Ship the release", Forms: []FormOpts{confirm("Tag it")}})
	second := h.create(t, actor, CreateOpts{Title: "ignored", Forms: []FormOpts{confirm("Mail the team"), confirm("Close the issue")}})
	if second.ID != first.ID || second.Title != "Ship the release" || second.Revision != first.Revision+1 {
		t.Fatalf("second %+v", second)
	}
	got := h.get(t, first.ID)
	if len(got.Forms) != 3 || got.Forms[2].Idx != 2 || got.Forms[2].Title != "Close the issue" {
		t.Fatalf("forms %+v", got.Forms)
	}
	if h.topics(t, "request.created") != 1 || h.topics(t, "request.updated") != 1 {
		t.Fatal("want one created and one updated event")
	}
	chain, err := h.svc.CreateSystem(context.Background(), "RUN1", CreateOpts{Source: SourceChain, Forms: []FormOpts{confirm("Raise the limit")}})
	if err != nil || chain.ID == first.ID {
		t.Fatalf("chain request %v %+v", err, chain)
	}
	h.approve(t, first.ID)
	third := h.create(t, actor, CreateOpts{})
	if third.ID == first.ID || len(third.Forms) != 1 {
		t.Fatalf("create after the answer joined a closed request: %+v", third)
	}
}

// TestAnswerAfterFormAdded refuses an answer built on an older revision.
func TestAnswerAfterFormAdded(t *testing.T) {
	t.Parallel()
	h := newHarness(t)
	actor := h.run(t, "RUN1")
	r := h.create(t, actor, CreateOpts{})
	h.create(t, actor, CreateOpts{Forms: []FormOpts{confirm("Second")}})
	if _, err := h.svc.Answer(context.Background(), r.ID, approveAll(r), r.Revision); !errors.Is(err, ErrConflict) {
		t.Fatalf("stale: %v", err)
	}
	var fe *FieldError
	if _, err := h.svc.Answer(context.Background(), r.ID, approveAll(r), 0); !errors.As(err, &fe) || !strings.Contains(err.Error(), "form 1 has no answer") {
		t.Fatalf("partial: %v", err)
	}
}

// confirm is one confirm form.
func confirm(title string) FormOpts { return FormOpts{Type: TypeConfirm, Title: title} }

// askOperation opens an approval request of source operation for the run.
func (h *harness) askOperation(t *testing.T, runID string, forms ...FormOpts) Request {
	t.Helper()
	r, err := h.svc.CreateSystem(context.Background(), runID, CreateOpts{Source: SourceOperation, Title: forms[0].Title, Forms: forms})
	if err != nil {
		t.Fatal(err)
	}
	return r
}

// answer closes r with one decision for each form, given by by through via.
func (h *harness) answer(t *testing.T, r Request, d Decision, by, via string) (Request, error) {
	t.Helper()
	in := AnswerIn{By: by, Via: via}
	for _, f := range r.Forms {
		in.Forms = append(in.Forms, FormAnswerIn{Idx: f.Idx, FormAnswer: FormAnswer{Decision: d}})
	}
	return h.svc.Answer(context.Background(), r.ID, in, 0)
}

// approvalTarget is the target of one call in the tests of the approvals.
const approvalTarget = "operation:conn-1/reply_send/0123456789abcdef0123456789abcdef"

// TestUseApprovalOnlyOperationSource proves that only a form of source
// operation spends an approval. A form that a run made gives nothing, also
// an old one with an operation target.
func TestUseApprovalOnlyOperationSource(t *testing.T) {
	t.Parallel()
	h := newHarness(t)
	ctx := context.Background()
	actor := h.run(t, "RUN1")
	run := h.create(t, actor, CreateOpts{Forms: []FormOpts{{Type: TypeConfirm, Title: "x", Target: "call/1"}}})
	if _, err := h.st.DB().Exec(`UPDATE request_forms SET target=? WHERE request_id=? AND idx=0`, approvalTarget, run.ID); err != nil {
		t.Fatal(err)
	}
	h.approve(t, run.ID)
	for _, target := range []string{"call/1", approvalTarget} {
		if ok, err := h.svc.UseApproval(ctx, "RUN1", target); err != nil || ok {
			t.Fatalf("a form of a run with target %s: used %v %v", target, ok, err)
		}
	}
	r := h.askOperation(t, "RUN1", approvalForm(approvalTarget, true))
	if ok, err := h.svc.UseApproval(ctx, "RUN1", approvalTarget); err != nil || ok {
		t.Fatalf("a form that waits: used %v %v", ok, err)
	}
	h.approve(t, r.ID)
	if ok, err := h.svc.UseApproval(ctx, "RUN1", approvalTarget); err != nil || !ok {
		t.Fatalf("an approved form of source operation: used %v %v", ok, err)
	}
}

// TestUseApprovalOnce proves that one approval allows one call: the form
// gets used_at, the revision goes up by 1, and one frame goes out.
func TestUseApprovalOnce(t *testing.T) {
	t.Parallel()
	h := newHarness(t)
	ctx := context.Background()
	h.run(t, "RUN1")
	r := h.askOperation(t, "RUN1", approvalForm(approvalTarget, false))
	answered := h.approve(t, r.ID)
	before := h.topics(t, "request.updated")
	if ok, err := h.svc.UseApproval(ctx, "RUN1", approvalTarget); err != nil || !ok {
		t.Fatalf("first use: %v %v", ok, err)
	}
	got := h.get(t, r.ID)
	if got.Forms[0].UsedAt == nil || !got.Forms[0].UsedAt.Equal(h.clock.now()) || got.Revision != answered.Revision+1 ||
		got.Status != StatusAnswered || got.Forms[0].Answer.Decision != DecisionApprove {
		t.Fatalf("after the use: revision %d (answered %d), form %+v", got.Revision, answered.Revision, got.Forms[0])
	}
	if n := h.topics(t, "request.updated"); n != before+1 {
		t.Fatalf("request.updated frames %d, want %d", n, before+1)
	}
	for _, run := range []string{"RUN1", "RUN2"} {
		if ok, err := h.svc.UseApproval(ctx, run, approvalTarget); err != nil || ok {
			t.Fatalf("second use by %s: %v %v", run, ok, err)
		}
	}
	if got := h.get(t, r.ID); got.Revision != answered.Revision+1 || h.topics(t, "request.updated") != before+1 {
		t.Fatalf("a second use changed the request: revision %d", got.Revision)
	}
}

// TestUseApprovalNeedsApprove proves that a form with another answer gives
// no approval.
func TestUseApprovalNeedsApprove(t *testing.T) {
	t.Parallel()
	h := newHarness(t)
	ctx := context.Background()
	h.run(t, "RUN1")
	r := h.askOperation(t, "RUN1", approvalForm(approvalTarget, true))
	if _, err := h.answer(t, r, DecisionReject, ByUser, ViaUI); err != nil {
		t.Fatal(err)
	}
	if ok, err := h.svc.UseApproval(ctx, "RUN1", approvalTarget); err != nil || ok {
		t.Fatalf("a rejected form: used %v %v", ok, err)
	}
	dismissed := h.askOperation(t, "RUN1", approvalForm(approvalTarget, true))
	if _, err := h.svc.Dismiss(ctx, dismissed.ID, ByUser); err != nil {
		t.Fatal(err)
	}
	if ok, err := h.svc.UseApproval(ctx, "RUN1", approvalTarget); err != nil || ok {
		t.Fatalf("a dismissed form: used %v %v", ok, err)
	}
}

// TestAnswerPersonOnlyForSends proves that only the person approves a call
// that sends to people. The assistant and a mail reply can reject it, and
// they approve a call that sends to nobody.
func TestAnswerPersonOnlyForSends(t *testing.T) {
	t.Parallel()
	cases := []struct {
		name    string
		sends   bool
		by      string
		via     string
		d       Decision
		refused bool
	}{
		{"the assistant approves a send", true, ByAssistant, ViaAsst, DecisionApprove, true},
		{"a mail reply approves a send", true, "email:x@y.com", "", DecisionApprove, true},
		{"by mail approves a send", true, ByUser, ViaEmail, DecisionApprove, true},
		{"the assistant rejects a send", true, ByAssistant, ViaAsst, DecisionReject, false},
		{"a mail reply rejects a send", true, "email:x@y.com", ViaEmail, DecisionReject, false},
		{"the person approves a send in the UI", true, ByUser, ViaUI, DecisionApprove, false},
		{"the person approves a send with the CLI", true, ByUser, ViaCLI, DecisionApprove, false},
		{"the assistant approves another call", false, ByAssistant, ViaAsst, DecisionApprove, false},
		{"a mail reply approves another call", false, "email:x@y.com", ViaEmail, DecisionApprove, false},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			h := newHarness(t)
			h.run(t, "RUN1")
			r := h.askOperation(t, "RUN1", approvalForm(approvalTarget, c.sends))
			_, err := h.answer(t, r, c.d, c.by, c.via)
			got := h.get(t, r.ID)
			if c.refused {
				if !errors.Is(err, ErrPersonOnly) || got.Status != StatusPending || got.Forms[0].Answer != nil || got.Revision != r.Revision {
					t.Fatalf("refused: err %v, request %+v", err, got)
				}
				return
			}
			if err != nil || got.Status != StatusAnswered || got.Forms[0].Answer.Decision != c.d {
				t.Fatalf("allowed: err %v, request %+v form %+v", err, got, got.Forms[0])
			}
		})
	}
}

// TestCreateChecksActions proves that the runner checks each call that the
// added forms bind: it fills the fields that Trebi sets, its error goes on
// the path of the call, and a form with actions needs a runner.
func TestCreateChecksActions(t *testing.T) {
	t.Parallel()
	h := newHarness(t)
	ctx := context.Background()
	actor := h.run(t, "RUN1")
	var fe *FieldError
	_, err := h.svc.Create(ctx, actor, CreateOpts{Forms: []FormOpts{actionReview()}})
	if !errors.As(err, &fe) || fe.Field != "forms[0].actions" || !strings.Contains(err.Error(), "are not available on this machine") {
		t.Fatalf("no runner: err %v", err)
	}
	if list, _, err := h.svc.List(ctx, ListOpts{RunID: "RUN1"}); err != nil || len(list) != 0 {
		t.Fatalf("a refused form left a request: %v %v", list, err)
	}
	// A form with no actions needs no runner.
	first := h.create(t, actor, CreateOpts{Forms: []FormOpts{confirm("Close the issue")}})

	runner := &fakeActions{}
	h.svc.WithActions(runner)
	// The caller cannot set the fields that Trebi sets.
	forged := actionReview(
		withAction(0, func(a *Action) {
			a.Call.Recipients, a.Call.Sends, a.Call.ConnectionTitle = []string{"boss@example.com"}, true, "Fake"
		}),
		withAction(1, func(a *Action) { a.Call.Thread = "RE: Sling CLI" }),
		withAction(2, func(a *Action) { a.Sends = true }),
	)
	second := h.create(t, actor, CreateOpts{Forms: []FormOpts{forged}})
	if second.ID != first.ID || len(second.Forms) != 2 {
		t.Fatalf("the form joined another request: %+v", second)
	}
	acts := h.get(t, first.ID).Forms[1].Payload.Actions
	if c := acts[0].Call; c.ConnectionTitle != "Gmail" || c.ConnectionID != "con_1" || c.OperationLabel != "Save a reply" ||
		!slices.Equal(c.Recipients, []string{"scott@example.com"}) || c.Sends {
		t.Errorf("the call of the first action: %+v", c)
	}
	if c := acts[1].Call; !c.Sends || c.OperationLabel != "Send a reply" || c.Thread != "RE: Sling CLI" {
		t.Errorf("the call of the second action: %+v", c)
	}
	if acts[0].Sends || !acts[1].Sends || acts[2].Sends || acts[2].Call != nil {
		t.Errorf("sends of the actions: %v %v %v", acts[0].Sends, acts[1].Sends, acts[2].Sends)
	}
	want := []ActionRun{{RunID: "RUN1", WorkspaceID: "ws1", JobName: "mail", Kind: "job"}}
	if !slices.Equal(runner.runs, append(slices.Clone(want), want...)) {
		t.Errorf("the runner got the runs %+v", runner.runs)
	}
	if len(runner.calls) != 2 {
		t.Fatalf("the runner checked %d calls", len(runner.calls))
	}
	for _, c := range runner.calls {
		if c.Recipients != nil || c.Outside != nil || c.Sends || c.ConnectionTitle != "" || c.ConnectionID != "" || c.OperationLabel != "" {
			t.Errorf("the runner got a call with the fields of Trebi: %+v", c)
		}
	}
	if c := runner.calls[1]; c.Input["html"] != HTMLPlaceholder || c.Thread != "RE: Sling CLI" || c.Connection != "gmail" {
		t.Errorf("the runner did not get the call of the caller: %+v", c)
	}

	// The error of the runner goes on the path of the call.
	runner.refuse, runner.err = "reply_send", errors.New("Gmail (Sling) started this run, so the run can only read it")
	_, err = h.svc.Create(ctx, actor, CreateOpts{Forms: []FormOpts{actionReview()}})
	if !errors.As(err, &fe) || fe.Field != "forms[2].actions[1].call" || fe.Reason != runner.err.Error() {
		t.Fatalf("runner error on a joined form: err %v", err)
	}
	if got := h.get(t, first.ID); len(got.Forms) != 2 || got.Revision != second.Revision {
		t.Fatalf("a refused form changed the request: %d forms, revision %d (want %d)", len(got.Forms), got.Revision, second.Revision)
	}
	// On a new request, the path starts at the first form.
	other := h.run(t, "RUN2")
	_, err = h.svc.Create(ctx, other, CreateOpts{Forms: []FormOpts{actionReview()}})
	if !errors.As(err, &fe) || fe.Field != "forms[0].actions[1].call" {
		t.Fatalf("runner error on a new request: err %v", err)
	}
	// A choose form names the option and the action of the call.
	_, err = h.svc.Create(ctx, other, CreateOpts{Forms: []FormOpts{actionChoose()}})
	if !errors.As(err, &fe) || fe.Field != "forms[0].options[1].calls.send" {
		t.Fatalf("runner error on an option call: err %v", err)
	}
	runner.refuse = ""
	batch := h.create(t, other, CreateOpts{Forms: []FormOpts{actionChoose()}})
	if a := batch.Forms[0].Payload.Actions[0]; !a.Sends {
		t.Errorf("an action with a call that sends: %+v", a)
	}
	if o := batch.Forms[0].Payload.Options[2]; len(o.Calls) != 0 {
		t.Errorf("an option with no call: %+v", o.Calls)
	}
}

// TestAnswerPlansResults proves that the answer plans the calls of the
// picked action and queues them: the request is in state running with one
// queued result for the call, and the run waits for it.
func TestAnswerPlansResults(t *testing.T) {
	t.Parallel()
	h := newHarness(t)
	runner := &fakeActions{}
	h.svc.WithActions(runner)
	ctx := context.Background()
	actor := h.run(t, "RUN1")
	r := h.create(t, actor, CreateOpts{Forms: []FormOpts{actionReview()}})
	in := AnswerIn{By: ByUser, Via: ViaUI, Forms: []FormAnswerIn{
		{FormAnswer: FormAnswer{Decision: DecisionEdit, Text: "Hi Scott,\n\nTwo things cause this error, and both are easy to fix...", Action: "send"}},
	}}
	got, err := h.svc.Answer(ctx, r.ID, in, 0)
	if err != nil {
		t.Fatal(err)
	}
	want := []ActionResult{{
		Action: "send", Connection: "con_1", ConnectionTitle: "Gmail", Operation: "reply_send", OperationLabel: "Send a reply",
		Recipients: []string{"scott@example.com"}, Status: ResultQueued, OutboxID: "ob__send",
	}}
	if got.Status != StatusAnswered || got.ActionsState != ActionsRunning || !reflect.DeepEqual(got.Forms[0].Results, want) {
		t.Fatalf("the answer: state %q form %+v", got.ActionsState, got.Forms[0])
	}
	// The runner got the call with the final text of the person.
	if want := []QueuedCall{{
		Ref: ActionRef{Request: r.ID, Form: 0, Action: "send"},
		Call: Call{Connection: "gmail", Operation: "reply_send", Input: map[string]any{"id": "INBOX:4812", "html": HTMLPlaceholder},
			ConnectionID: "con_1", ConnectionTitle: "Gmail", OperationLabel: "Send a reply", Recipients: []string{"scott@example.com"},
			Outside: []string{"scott@example.com"}, From: "support@sling.io", Sends: true},
		Text: "Hi Scott,\n\nTwo things cause this error, and both are easy to fix...", Format: "markdown",
	}}; !reflect.DeepEqual(runner.started, want) {
		t.Errorf("the runner got %+v", runner.started)
	}
	if waiting, ready, err := h.svc.Open(ctx, "RUN1"); err != nil || !waiting || ready {
		t.Errorf("Open with a call that runs: waiting %v ready %v (err %v)", waiting, ready, err)
	}
	stored := h.get(t, r.ID)
	if stored.ActionsState != ActionsRunning || !reflect.DeepEqual(stored.Forms[0].Results, got.Forms[0].Results) || stored.Forms[0].Answer.Action != "send" {
		t.Errorf("the stored request: state %q form %+v", stored.ActionsState, stored.Forms[0])
	}
	// One frame of the results for the plan at the close, one for the queue.
	if h.topics(t, "request.answered") != 1 || h.topics(t, "request.results") != 2 {
		t.Errorf("frames: answered %d results %d", h.topics(t, "request.answered"), h.topics(t, "request.results"))
	}
	var attrs string
	if err := h.st.DB().QueryRow(`SELECT attrs_json FROM event_log WHERE topic='request.results' ORDER BY seq DESC LIMIT 1`).Scan(&attrs); err != nil ||
		!strings.Contains(attrs, `"actions_state":"running"`) || !strings.Contains(attrs, `"status":"answered"`) {
		t.Errorf("the frame of the queue: %s (err %v)", attrs, err)
	}
	// An action with no call plans nothing: its run has the answer at once.
	r2 := h.create(t, h.run(t, "RUN2"), CreateOpts{Forms: []FormOpts{actionReview()}})
	in.Forms[0] = FormAnswerIn{FormAnswer: FormAnswer{Decision: DecisionApprove, Action: "discard"}}
	got, err = h.svc.Answer(ctx, r2.ID, in, 0)
	if err != nil || got.ActionsState != "" || len(got.Forms[0].Results) != 0 {
		t.Fatalf("an action with no call: err %v state %q results %+v", err, got.ActionsState, got.Forms[0].Results)
	}
	if waiting, ready, err := h.svc.Open(ctx, "RUN2"); err != nil || waiting || !ready {
		t.Errorf("Open with no call: waiting %v ready %v (err %v)", waiting, ready, err)
	}
	if h.topics(t, "request.results") != 2 {
		t.Errorf("a request with no call sent %d frames of results", h.topics(t, "request.results"))
	}
}

// TestAnswerPacesCalls proves that the calls of an action with a pace go to
// the runner in one group, with the pace parsed in the zone of the user,
// and that the batch of the start goes on each result. An action with no
// pace gives no pace. A pace that does not parse at the start refuses the
// calls, so no call goes out without its pace.
func TestAnswerPacesCalls(t *testing.T) {
	t.Parallel()
	h := newHarness(t)
	runner := &fakeActions{}
	h.svc.WithActions(runner).WithTimeZone(func() string { return "America/Sao_Paulo" })
	ctx := context.Background()
	form := actionChoose()
	form.Payload.Actions[0].Pace = &outbox.PaceSpec{GapMin: "30s", GapMax: "90s",
		Window: &outbox.WindowSpec{Days: []string{"mon"}, From: "08:00", To: "18:00"}}
	in := AnswerIn{By: ByUser, Via: ViaUI, Forms: []FormAnswerIn{
		{FormAnswer: FormAnswer{Decision: DecisionChoose, Action: "send", Choices: []string{"m1", "m2"}}},
	}}
	r := h.create(t, h.run(t, "RUN1"), CreateOpts{Forms: []FormOpts{form}})
	got, err := h.svc.Answer(ctx, r.ID, in, 0)
	if err != nil {
		t.Fatal(err)
	}
	if len(runner.paces) != 1 || runner.paces[0] == nil || len(runner.started) != 2 {
		t.Fatalf("the runner got %d starts and the paces %+v; want one start with a pace", len(runner.paces), runner.paces)
	}
	pace := runner.paces[0]
	if pace.GapMin != 30*time.Second || pace.GapMax != 90*time.Second || pace.Window == nil || pace.Window.Location.String() != "America/Sao_Paulo" {
		t.Fatalf("the pace of the start: %+v", pace)
	}
	for _, res := range got.Forms[0].Results {
		if got.ActionsState != ActionsRunning || res.Status != ResultQueued || res.Batch != "ob_batch_1" {
			t.Fatalf("the answer: state %q result %+v, want a queued result with its batch", got.ActionsState, res)
		}
	}
	// An action with no pace gives the runner no pace, and its results have no batch.
	r2 := h.create(t, h.run(t, "RUN2"), CreateOpts{Forms: []FormOpts{actionChoose()}})
	got, err = h.svc.Answer(ctx, r2.ID, in, 0)
	if err != nil || len(runner.paces) != 2 || runner.paces[1] != nil {
		t.Fatalf("no pace: err %v paces %+v", err, runner.paces)
	}
	for _, res := range got.Forms[0].Results {
		if res.Status != ResultQueued || res.Batch != "" {
			t.Fatalf("a result with no pace: %+v", res)
		}
	}
	// The zone of the user no longer loads: the calls are refused with the reason.
	h.svc.WithTimeZone(func() string { return "Mars/Phobos" })
	actor := h.run(t, "RUN3")
	r3 := h.create(t, actor, CreateOpts{Forms: []FormOpts{form}})
	h.park(t, "RUN3")
	got, err = h.svc.Answer(ctx, r3.ID, in, 0)
	if err != nil || got.ActionsState != ActionsDone || len(runner.paces) != 2 {
		t.Fatalf("a bad zone: err %v state %q starts %d", err, got.ActionsState, len(runner.paces))
	}
	for _, res := range got.Forms[0].Results {
		want := `the pace of action send: time_zone: "Mars/Phobos" is not a time zone`
		if res.Status != ResultRefused || res.OutboxID != "" || res.Batch != "" || res.Error != want || res.At == nil {
			t.Fatalf("a result under a bad zone: %+v", res)
		}
	}
	if calls := h.launch.Calls(); len(calls) != 1 || !strings.Contains(calls[0].prompt, `"status": "refused"`) {
		t.Fatalf("launches: %+v", calls)
	}
}

// TestAnswerActionPersonOnly proves that only the person picks an action
// that sends to people. The assistant and a mail reply can pick the other
// actions, and can reject.
func TestAnswerActionPersonOnly(t *testing.T) {
	t.Parallel()
	cases := []struct {
		name   string
		by     string
		via    string
		d      Decision
		action string
		refuse bool
		runs   bool // the answer plans a call
	}{
		{"the assistant picks a send", ByAssistant, ViaAsst, DecisionApprove, "send", true, false},
		{"a mail reply picks a send", "email:x@y.com", ViaEmail, DecisionApprove, "send", true, false},
		{"mail picks a send", ByUser, ViaEmail, DecisionEdit, "send", true, false},
		{"the person picks a send in the UI", ByUser, ViaUI, DecisionEdit, "send", false, true},
		{"the person picks a send with the CLI", ByUser, ViaCLI, DecisionApprove, "send", false, true},
		{"the assistant picks an action with no call", ByAssistant, ViaAsst, DecisionApprove, "discard", false, false},
		{"the assistant picks a call that sends to nobody", ByAssistant, ViaAsst, DecisionApprove, "draft", false, true},
		{"the assistant rejects", ByAssistant, ViaAsst, DecisionReject, "", false, false},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			h := newHarness(t)
			h.svc.WithActions(&fakeActions{})
			r := h.create(t, h.run(t, "RUN1"), CreateOpts{Forms: []FormOpts{actionReview()}})
			in := AnswerIn{By: c.by, Via: c.via, Forms: []FormAnswerIn{{FormAnswer: FormAnswer{Decision: c.d, Action: c.action, Text: "changed"}}}}
			_, err := h.svc.Answer(context.Background(), r.ID, in, 0)
			got := h.get(t, r.ID)
			if c.refuse {
				if !errors.Is(err, ErrPersonOnly) || got.Status != StatusPending || got.Forms[0].Answer != nil || got.Revision != r.Revision {
					t.Fatalf("refused: err %v, request %+v", err, got)
				}
				return
			}
			want := ActionsState("")
			if c.runs {
				want = ActionsRunning
			}
			if err != nil || got.Status != StatusAnswered || got.ActionsState != want || got.Forms[0].Answer.Decision != c.d {
				t.Fatalf("allowed: err %v, request %+v", err, got)
			}
		})
	}
}

// TestSettleActionWakesRun proves that the outcome of a call goes on its
// result, and that the run gets one prompt when the last call ends. A
// result that is already final takes a new status, with no second prompt.
func TestSettleActionWakesRun(t *testing.T) {
	t.Parallel()
	h := newHarness(t)
	h.svc.WithActions(&fakeActions{})
	ctx := context.Background()
	r := h.create(t, h.run(t, "RUN1"), CreateOpts{Forms: []FormOpts{actionReview()}})
	h.park(t, "RUN1")
	in := AnswerIn{By: ByUser, Via: ViaUI, Forms: []FormAnswerIn{{FormAnswer: FormAnswer{Decision: DecisionApprove, Action: "send"}}}}
	if _, err := h.svc.Answer(ctx, r.ID, in, 0); err != nil {
		t.Fatal(err)
	}
	ref := ActionRef{Request: r.ID, Form: 0, Action: "send"}
	if err := h.svc.SettleAction(ctx, ref, "ob__send", ResultDone, json.RawMessage(`{"id":"msg_1"}`), ""); err != nil {
		t.Fatal(err)
	}
	got := h.get(t, r.ID)
	res := got.Forms[0].Results[0]
	if got.ActionsState != ActionsDone || res.Status != ResultDone || res.OutboxID != "ob__send" || string(res.Output) != `{"id":"msg_1"}` ||
		res.At == nil || !res.At.Equal(h.clock.now()) || res.Error != "" || got.DeliveryState != DeliveryDelivered {
		t.Fatalf("after the settle: state %q delivery %s result %+v", got.ActionsState, got.DeliveryState, res)
	}
	calls := h.launch.Calls()
	if len(calls) != 1 || calls[0].path != "resume" {
		t.Fatalf("launches: %+v", calls)
	}
	for _, want := range []string{`"status": "done"`, `"id": "msg_1"`, `"outbox_id": "ob__send"`} {
		if !strings.Contains(calls[0].prompt, want) {
			t.Errorf("the prompt lacks %s:\n%s", want, calls[0].prompt)
		}
	}
	// A person retried the row and it failed: the final result takes the
	// new status, and the run gets no second prompt.
	h.clock.add(time.Minute)
	if err := h.svc.SettleAction(ctx, ref, "ob__send", ResultFailed, nil, "boom"); err != nil {
		t.Fatal(err)
	}
	got = h.get(t, r.ID)
	if res := got.Forms[0].Results[0]; got.ActionsState != ActionsDone || res.Status != ResultFailed || res.Error != "boom" ||
		res.Output != nil || !res.At.Equal(h.clock.now()) || len(h.launch.Calls()) != 1 {
		t.Fatalf("after the retry: state %q result %+v launches %d", got.ActionsState, res, len(h.launch.Calls()))
	}
	// A settle with no error text gets the default text of the status.
	if err := h.svc.SettleAction(ctx, ref, "ob__send", ResultCanceled, nil, ""); err != nil {
		t.Fatal(err)
	}
	if res := h.get(t, r.ID).Forms[0].Results[0]; res.Status != ResultCanceled || res.Error == "" {
		t.Fatalf("a canceled result with no text: %+v", res)
	}
	// A result that is not there is not found.
	if err := h.svc.SettleAction(ctx, ActionRef{Request: r.ID, Form: 3}, "ob__send", ResultDone, nil, ""); !errors.Is(err, ErrNotFound) {
		t.Errorf("an unknown form: %v", err)
	}
	if err := h.svc.SettleAction(ctx, ref, "ob_other", ResultDone, nil, ""); err != nil {
		t.Errorf("the option and the action name the result: %v", err)
	}
	if err := h.svc.SettleAction(ctx, ActionRef{Request: "nope", Action: "send"}, "ob__send", ResultDone, nil, ""); !errors.Is(err, ErrNotFound) {
		t.Errorf("an unknown request: %v", err)
	}
}

// TestAnswerRefusesCall proves that a call that the runner refuses is a
// result in state refused with the error text. The request is done at
// once, and the run gets the prompt with the error.
func TestAnswerRefusesCall(t *testing.T) {
	t.Parallel()
	h := newHarness(t)
	h.svc.WithActions(&fakeActions{startErr: errors.New("operation is off: reply_send of gmail")})
	ctx := context.Background()
	r := h.create(t, h.run(t, "RUN1"), CreateOpts{Forms: []FormOpts{actionReview()}})
	h.park(t, "RUN1")
	in := AnswerIn{By: ByUser, Via: ViaUI, Forms: []FormAnswerIn{{FormAnswer: FormAnswer{Decision: DecisionApprove, Action: "send"}}}}
	got, err := h.svc.Answer(ctx, r.ID, in, 0)
	if err != nil {
		t.Fatal(err)
	}
	res := got.Forms[0].Results[0]
	if got.ActionsState != ActionsDone || res.Status != ResultRefused || res.OutboxID != "" ||
		res.Error != "operation is off: reply_send of gmail" || res.At == nil {
		t.Fatalf("the answer: state %q result %+v", got.ActionsState, res)
	}
	calls := h.launch.Calls()
	if len(calls) != 1 || !strings.Contains(calls[0].prompt, `"status": "refused"`) ||
		!strings.Contains(calls[0].prompt, `"error": "operation is off: reply_send of gmail"`) {
		t.Fatalf("launches: %+v", calls)
	}
	if waiting, ready, err := h.svc.Open(ctx, "RUN1"); err != nil || waiting || ready {
		t.Errorf("Open after a refused call: waiting %v ready %v (err %v)", waiting, ready, err)
	}
}

// approveAll answers each form of r with approve.
func approveAll(r Request) AnswerIn {
	in := AnswerIn{By: ByUser, Via: ViaUI}
	for _, f := range r.Forms {
		in.Forms = append(in.Forms, FormAnswerIn{Idx: f.Idx, FormAnswer: FormAnswer{Decision: DecisionApprove}})
	}
	return in
}

// approvalForm is one form that approves a call of an operation. sends is
// true when the call messages people.
func approvalForm(target string, sends bool) FormOpts {
	return FormOpts{Type: TypeConfirm, Title: "Send a reply from Gmail?", Target: target,
		Payload: Payload{Operation: &Call{Connection: "gmail", Operation: "reply_send", Sends: sends}},
		Allow:   []Decision{DecisionApprove, DecisionReject}}
}

// fakeActions is a runner for the tests. It fills the fields that Trebi sets
// on each call. It refuses the calls of the operation refuse with err. It
// queues each call as the row ob_<option>_<action>, except the options that
// skip names. paces holds the pace of each start, one entry for each call
// to StartCalls. CallState gives the state of each row in states, else
// queued.
type fakeActions struct {
	refuse   string
	err      error
	startErr error // the error that refuses each call at the start
	skip     map[string]bool
	states   map[string]ResultStatus
	runs     []ActionRun
	calls    []Call
	started  []QueuedCall
	paces    []*outbox.Pace
	asked    []string
}

var _ ActionRunner = (*fakeActions)(nil)

func (f *fakeActions) CheckCall(_ context.Context, run ActionRun, c Call) (Call, error) {
	f.runs = append(f.runs, run)
	f.calls = append(f.calls, c)
	if c.Operation == f.refuse {
		return Call{}, f.err
	}
	c.ConnectionID, c.ConnectionTitle = "con_1", "Gmail"
	c.OperationLabel = map[string]string{"reply": "Save a reply", "reply_send": "Send a reply", "send": "Send mail"}[c.Operation]
	c.Recipients, c.Outside, c.From = []string{"scott@example.com"}, []string{"scott@example.com"}, "support@sling.io"
	c.Sends = c.Operation != "reply"
	return c, nil
}

func (f *fakeActions) StartCalls(_ context.Context, run ActionRun, calls []QueuedCall, pace *outbox.Pace) []CallStart {
	f.runs = append(f.runs, run)
	f.paces = append(f.paces, pace)
	var out []CallStart
	for _, qc := range calls {
		f.started = append(f.started, qc)
		switch {
		case f.startErr != nil:
			out = append(out, CallStart{Ref: qc.Ref, Err: f.startErr})
		case !f.skip[qc.Ref.Option]:
			st := CallStart{Ref: qc.Ref, OutboxID: "ob_" + qc.Ref.Option + "_" + qc.Ref.Action}
			if pace != nil {
				st.Batch = "ob_batch_1"
			}
			out = append(out, st)
		}
	}
	return out
}

func (f *fakeActions) CallState(_ context.Context, outboxID string) (ResultStatus, error) {
	f.asked = append(f.asked, outboxID)
	if st, ok := f.states[outboxID]; ok {
		return st, nil
	}
	return ResultQueued, nil
}

// stepRun adds a live step run.
func (h *harness) stepRun(t *testing.T, id string) tools.Actor {
	t.Helper()
	actor := h.run(t, id)
	r, _ := h.rs.Get(context.Background(), id)
	r.Runtime, r.SessionID, r.Harness = runs.RuntimeSteps, "", ""
	h.rs.put(*r)
	return actor
}

// TestCreateRefusesStepRun: no path opens a request for a command step, also
// on a machine with no plan. The run of a prompt step can ask.
func TestCreateRefusesStepRun(t *testing.T) {
	t.Parallel()
	h := newHarness(t)
	ctx := context.Background()
	actor := h.stepRun(t, "STEPS")
	forms := CreateOpts{Forms: []FormOpts{confirm("x")}}
	cases := map[string]func() error{
		"run": func() error { _, err := h.svc.Create(ctx, actor, forms); return err },
		"secret": func() error {
			_, err := h.svc.CreateSecret(ctx, actor, CreateOpts{Forms: []FormOpts{secretForm("K")}})
			return err
		},
	}
	for _, source := range []string{SourceOperation, SourceChain} {
		cases[source] = func() error {
			_, err := h.svc.CreateSystem(ctx, "STEPS", CreateOpts{Source: source, Forms: forms.Forms})
			return err
		}
	}
	for _, granted := range []bool{true, false} {
		h.grant.ok.Store(granted)
		for name, create := range cases {
			if err := create(); !errors.Is(err, ErrStepRun) {
				t.Errorf("%s with grant %v: %v, want ErrStepRun", name, granted, err)
			}
		}
	}
	h.grant.ok.Store(true)
	child := h.run(t, "CHILD")
	r, _ := h.rs.Get(ctx, "CHILD")
	r.ParentRunID = "STEPS"
	h.rs.put(*r)
	h.create(t, child, CreateOpts{})
}

// TestCreateStep: a request of a step never joins an open one, and the same id
// gives the same request.
func TestCreateStep(t *testing.T) {
	t.Parallel()
	h := newHarness(t)
	ctx := context.Background()
	h.stepRun(t, "STEPS")
	open := func(id, source string) (Request, error) {
		return h.svc.CreateStep(ctx, "STEPS", id, CreateOpts{Source: source, ExpiresIn: time.Hour, Forms: []FormOpts{confirm("Send " + id)}})
	}
	for id, source := range map[string]string{"REQA": SourceStep, "REQB": SourceOperation} {
		for range 2 {
			if r, err := open(id, source); err != nil || r.ID != id || len(r.Forms) != 1 || r.Revision != 1 {
				t.Fatalf("%s: %v %+v", id, err, r)
			}
		}
	}
	if n := h.topics(t, "request.created"); n != 2 {
		t.Fatalf("created %d requests, want 2", n)
	}
	// The run has one open question at a time.
	if r, err := open("REQC", SourceStep); err == nil || len(h.get(t, "REQA").Forms) != 1 {
		t.Fatalf("a second open question: %+v", r)
	}
	h.grant.ok.Store(false)
	if _, err := open("REQC", SourceStep); !errors.Is(err, ErrPlan) {
		t.Fatalf("no plan: %v", err)
	}
}

// TestAskStepForms: each answer kind has its form, and the step reads the
// value or reject from it.
func TestAskStepForms(t *testing.T) {
	t.Parallel()
	draft := []job.AskField{{Name: "draft", Label: "Message", Multiline: true}}
	for _, tc := range []struct {
		name string
		q    runs.StepQuestion
		typ  Type
		yes  FormAnswer
		want string
		rows map[string]runs.StepItemAnswer
	}{
		{"approve or reject", runs.StepQuestion{}, TypeConfirm, FormAnswer{Decision: DecisionApprove}, "approve", nil},
		{"a list", runs.StepQuestion{Options: []string{"One", "Two"}}, TypeChoose, FormAnswer{Decision: DecisionChoose, Choices: []string{"Two"}}, "Two", nil},
		{"a text", runs.StepQuestion{Text: true}, TypeForm, FormAnswer{Decision: DecisionSubmit, Values: json.RawMessage(`{"answer":"Hi"}`)}, "Hi", nil},
		{"items", runs.StepQuestion{Partial: true, Fields: draft, Items: []runs.StepAskItem{{ID: "0", Label: "Acme", Values: []runs.StepAskValue{{Name: "draft", Text: "Hi"}}}, {ID: "1", Label: "Initech"}, {ID: "2", Label: "Umbrella"}}},
			TypeItems, FormAnswer{Decision: DecisionSubmit, Values: json.RawMessage(`{"0":{"decision":"approve","fields":{"draft":"Hello"}},"1":{"decision":"reject"}}`)}, "",
			map[string]runs.StepItemAnswer{"0": {Approve: true, Fields: map[string]string{"draft": "Hello"}}, "1": {}}},
		{"a draft", runs.StepQuestion{Fields: draft, Items: []runs.StepAskItem{{ID: "0", Values: []runs.StepAskValue{{Name: "draft", Text: "Hi"}}}}},
			TypeItems, FormAnswer{Decision: DecisionSubmit, Values: json.RawMessage(`{"0":{"decision":"approve"}}`)}, "",
			map[string]runs.StepItemAnswer{"0": {Approve: true}}},
	} {
		for want, answer := range map[string]FormAnswer{tc.want: tc.yes, "reject": {Decision: DecisionReject}} {
			t.Run(tc.name+", "+want, func(t *testing.T) {
				t.Parallel()
				h := newHarness(t)
				ctx := context.Background()
				h.stepRun(t, "STEPS")
				q := tc.q
				q.Title, q.Summary, q.ExpiresIn = "Go on?", "Disk full", time.Hour
				if _, err := h.svc.StepAnswer(ctx, "REQA"); !errors.Is(err, runs.ErrStepNotAsked) {
					t.Fatalf("before the question: %v", err)
				}
				if err := h.svc.AskStep(ctx, "STEPS", "REQA", q); err != nil {
					t.Fatal(err)
				}
				r := h.get(t, "REQA")
				if r.Source != SourceStep || r.Title != q.Title || r.Summary != q.Summary || len(r.Forms) != 1 || r.Forms[0].Type != tc.typ {
					t.Fatalf("request: %+v", r)
				}
				if a, err := h.svc.StepAnswer(ctx, "REQA"); err != nil || a.State != runs.StepAskPending {
					t.Fatalf("open question: %+v, err %v", a, err)
				}
				answer.Note = "note"
				in := AnswerIn{By: ByUser, Via: ViaUI, Forms: []FormAnswerIn{{FormAnswer: answer}}}
				if _, err := h.svc.Answer(ctx, "REQA", in, 0); err != nil {
					t.Fatal(err)
				}
				wantAnswer := runs.StepAnswer{State: runs.StepAskAnswered, Answer: want, Note: "note"}
				if want != "reject" {
					wantAnswer.Items = tc.rows
				}
				if a, err := h.svc.StepAnswer(ctx, "REQA"); err != nil || !reflect.DeepEqual(a, wantAnswer) {
					t.Fatalf("answer: %+v, err %v", a, err)
				}
				if err := h.svc.AnswerTaken(ctx, "REQA"); err != nil || h.get(t, "REQA").DeliveryState != DeliveryDelivered {
					t.Fatalf("delivery %s, err %v", h.get(t, "REQA").DeliveryState, err)
				}
			})
		}
	}
}

// TestRunEndedCancelsStepRequest: the end of a step run closes its open
// request. The request of another run stays open.
func TestRunEndedCancelsStepRequest(t *testing.T) {
	t.Parallel()
	h := newHarness(t)
	ctx := context.Background()
	h.stepRun(t, "STEPS")
	if _, err := h.svc.CreateStep(ctx, "STEPS", "REQA", CreateOpts{Source: SourceStep, Forms: []FormOpts{confirm("x")}}); err != nil {
		t.Fatal(err)
	}
	prompt := h.create(t, h.run(t, "RUN1"), CreateOpts{})
	h.svc.RunEnded(ctx, "STEPS", runs.StatusFailed)
	h.svc.RunEnded(ctx, "RUN1", runs.StatusComplete)
	if r := h.get(t, "REQA"); r.Status != StatusCancelled || h.topics(t, "request.cancelled") != 1 {
		t.Fatalf("the request of the step run: %s", r.Status)
	}
	if _, err := h.svc.Answer(ctx, "REQA", approveAll(h.get(t, "REQA")), 0); !errors.Is(err, ErrClosed) {
		t.Fatalf("a later answer: %v, want ErrClosed", err)
	}
	if r := h.get(t, prompt.ID); !r.Open() {
		t.Fatalf("the request of the prompt run: %s", r.Status)
	}
}

// TestPersonWait: the time that a run and its child runs wait for a person.
// Waits at the same time count once.
func TestPersonWait(t *testing.T) {
	t.Parallel()
	at := func(minute int) time.Time { return time.Date(2026, 9, 28, 10, minute, 0, 0, time.UTC) }
	// ask is a request from minute open to minute closed; closed 0 is open.
	type ask struct {
		run          string
		open, closed int
	}
	for _, tc := range []struct {
		name string
		asks []ask
		want time.Duration
		open bool
	}{
		{"no request", nil, 0, false},
		{"one request", []ask{{"RUN", 5, 15}}, 10 * time.Minute, false},
		{"a request from before the start", []ask{{"RUN", 0, 5}}, 3 * time.Minute, false},
		{"two requests that overlap", []ask{{"RUN", 10, 20}, {"RUN", 5, 15}, {"RUN", 11, 12}}, 15 * time.Minute, false},
		{"an open request", []ask{{"RUN", 5, 10}, {"RUN", 20, 0}}, 15 * time.Minute, true},
		{"a child of a child", []ask{{"GRANDCHILD", 5, 15}, {"CHILD", 14, 16}}, 11 * time.Minute, false},
		{"another run", []ask{{"OTHER", 5, 0}}, 0, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			h := newHarness(t)
			for id, parent := range map[string]string{"RUN": "", "CHILD": "RUN", "GRANDCHILD": "CHILD", "OTHER": ""} {
				if _, err := h.st.DB().Exec(`INSERT INTO runs (id,workspace_id,job_id,status,trace_id,started_at,updated_at,parent_run_id)
					VALUES (?,'ws1','mail','running','trace',?,?,?)`, id, fmtTime(at(0)), fmtTime(at(0)), parent); err != nil {
					t.Fatal(err)
				}
			}
			for i, a := range tc.asks {
				status, closed := StatusAnswered, any(fmtTime(at(a.closed)))
				if a.closed == 0 {
					status, closed = StatusPending, nil
				}
				if _, err := h.st.DB().Exec(`INSERT INTO requests (id,run_id,workspace_id,job_id,kind,title,status,created_at,updated_at,answered_at)
					VALUES (?,?,'ws1','mail','approval','x',?,?,?,?)`, i, a.run, status, fmtTime(at(a.open)), fmtTime(at(a.open)), closed); err != nil {
					t.Fatal(err)
				}
			}
			wait, open, err := h.svc.PersonWait(context.Background(), "RUN", at(2), at(30))
			if err != nil || wait != tc.want || open != tc.open {
				t.Fatalf("wait %s, open %v, err %v, want %s and %v", wait, open, err, tc.want, tc.open)
			}
		})
	}
}
