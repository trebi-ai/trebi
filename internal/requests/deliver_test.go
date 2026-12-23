package requests

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/trebi-ai/trebi/internal/runs"
	"github.com/trebi-ai/trebi/internal/tools"
)

// park ends the run the way runs.Terminate does when the gate reports an
// open request.
func (h *harness) park(t *testing.T, runID string) {
	t.Helper()
	if !h.pending(t, runID) {
		t.Fatalf("no open request on %s", runID)
	}
	h.rs.setStatus(runID, runs.StatusParked)
	h.svc.RunEnded(context.Background(), runID, runs.StatusParked)
	if err := h.rs.parker.Wake(context.Background(), runID); err != nil {
		t.Log(err)
	}
}

// pending reports a resume request that is open or not delivered.
func (h *harness) pending(t *testing.T, runID string) bool {
	t.Helper()
	waiting, ready, err := h.svc.Open(context.Background(), runID)
	if err != nil {
		t.Fatal(err)
	}
	return waiting || ready
}

func TestAnswerWhileRunLive(t *testing.T) {
	t.Parallel()
	h := newHarness(t)
	r := h.create(t, h.run(t, "RUN1"), CreateOpts{})
	h.approve(t, r.ID)
	if n := len(h.launch.Calls()); n != 0 {
		t.Fatalf("launch while live: %d", n)
	}
	h.park(t, "RUN1")
	h.svc.RunEnded(context.Background(), "RUN1", runs.StatusParked)
	calls := h.launch.Calls()
	if len(calls) != 1 || calls[0].path != "resume" || calls[0].reason != runs.ReasonRequest {
		t.Fatalf("calls %+v", calls)
	}
	if got := h.get(t, r.ID); got.DeliveryState != DeliveryDelivered || got.DeliveredRunID == "" || got.DeliveryPath != "resume" {
		t.Fatalf("row %+v", got)
	}
	if h.pending(t, "RUN1") {
		t.Fatal("delivered request still open")
	}
}

func TestDeliverWaitsForAllOpen(t *testing.T) {
	t.Parallel()
	h := newHarness(t)
	actor := h.run(t, "RUN1")
	a := h.create(t, actor, CreateOpts{})
	chain, err := h.svc.CreateSystem(context.Background(), "RUN1", CreateOpts{Source: SourceChain, Forms: []FormOpts{confirm("Raise the limit")}})
	if err != nil {
		t.Fatal(err)
	}
	h.park(t, "RUN1")
	h.approve(t, a.ID)
	if n := len(h.launch.Calls()); n != 0 {
		t.Fatalf("launch with one open: %d", n)
	}
	h.approve(t, chain.ID)
	calls := h.launch.Calls()
	if len(calls) != 1 || strings.Count(calls[0].prompt, "[trebi] The person answered request") != 2 ||
		strings.Index(calls[0].prompt, a.ID) > strings.Index(calls[0].prompt, chain.ID) {
		t.Fatalf("calls %+v", calls)
	}
	if h.topics(t, "request.delivered") != 2 {
		t.Fatal("want two delivered events")
	}
}

func TestDeliverClaimRace(t *testing.T) {
	t.Parallel()
	h := newHarness(t)
	r := h.create(t, h.run(t, "RUN1"), CreateOpts{})
	h.approve(t, r.ID)
	h.rs.setStatus("RUN1", runs.StatusParked)
	var wg sync.WaitGroup
	for range 20 {
		wg.Go(func() {
			if err := h.rs.parker.Wake(context.Background(), "RUN1"); err != nil {
				t.Error(err)
			}
		})
	}
	wg.Wait()
	if n := len(h.launch.Calls()); n != 1 {
		t.Fatalf("launches %d, want 1", n)
	}
}

func TestDeliverAfterHour(t *testing.T) {
	t.Parallel()
	h := newHarness(t)
	r := h.create(t, h.run(t, "RUN1"), CreateOpts{})
	h.park(t, "RUN1")
	h.clock.add(time.Hour)
	h.approve(t, r.ID)
	calls := h.launch.Calls()
	if len(calls) != 1 || calls[0].prevID != "RUN1" || !strings.Contains(calls[0].prompt, "2026-09-28T11:00:00Z") {
		t.Fatalf("calls %+v", calls)
	}
}

func TestDeliverAfterRestart(t *testing.T) {
	t.Parallel()
	h := newHarness(t)
	r := h.create(t, h.run(t, "RUN1"), CreateOpts{})
	h.park(t, "RUN1")
	if err := h.st.Close(); err != nil {
		t.Fatal(err)
	}
	h.open(t)
	if got := h.get(t, r.ID); got.SessionID != "sess-RUN1" {
		t.Fatalf("session %q", got.SessionID)
	}
	h.approve(t, r.ID)
	if calls := h.launch.Calls(); len(calls) != 1 || calls[0].prevID != "RUN1" {
		t.Fatalf("calls %+v", calls)
	}
}

func TestRecoverStaleClaim(t *testing.T) {
	t.Parallel()
	for _, turn := range []int{0, 2} {
		h := newHarness(t)
		r := h.create(t, h.run(t, "RUN1"), CreateOpts{})
		h.rs.setStatus("RUN1", runs.StatusParked)
		// A crash between the claim and the launch leaves the row claimed.
		if _, err := h.st.DB().Exec(`UPDATE requests SET status='answered', answered_by='user', answered_via='ui',
  answered_at='2026-09-28T10:00:00Z', delivery_state='claimed', claimed_at=?, delivered_turn=0 WHERE id=?`, fmtTime(h.clock.now()), r.ID); err != nil {
			t.Fatal(err)
		}
		if _, err := h.st.DB().Exec(`UPDATE request_forms SET answer_json='{"decision":"approve"}' WHERE request_id=?`, r.ID); err != nil {
			t.Fatal(err)
		}
		run, _ := h.rs.Get(context.Background(), "RUN1")
		run.TurnCount = turn
		h.rs.put(*run)
		ctx := context.Background()
		if err := h.rs.parker.Recover(ctx); err != nil || len(h.launch.Calls()) != 0 {
			t.Fatalf("fresh claim: %v, calls %d", err, len(h.launch.Calls()))
		}
		h.clock.add(3 * time.Minute)
		if err := h.rs.parker.Recover(ctx); err != nil {
			t.Fatal(err)
		}
		got := h.get(t, r.ID)
		wantCalls := 1
		if turn > 0 {
			wantCalls = 0
			if got.DeliveredRunID != "RUN1" {
				t.Errorf("delivered run %q", got.DeliveredRunID)
			}
		}
		if got.DeliveryState != DeliveryDelivered || len(h.launch.Calls()) != wantCalls {
			t.Errorf("turn %d: state %s calls %d", turn, got.DeliveryState, len(h.launch.Calls()))
		}
	}
}

func TestDeliverFallbackFresh(t *testing.T) {
	t.Parallel()
	for _, err := range []error{runs.ErrResumeUnsupported, runs.ErrNoSession} {
		h := newHarness(t)
		h.launch.resumeErr = err
		r := h.create(t, h.run(t, "RUN1"), CreateOpts{Forms: []FormOpts{{Type: TypeReview, Title: "Send it", Payload: Payload{Draft: &Draft{Text: "draft one"}}}}})
		h.park(t, "RUN1")
		edit := AnswerIn{Forms: []FormAnswerIn{{FormAnswer: FormAnswer{Decision: DecisionEdit, Text: "draft two"}}}, By: ByUser, Via: ViaUI}
		if _, err := h.svc.Answer(context.Background(), r.ID, edit, 0); err != nil {
			t.Fatal(err)
		}
		calls := h.launch.Calls()
		if len(calls) != 2 || calls[1].path != "fresh" || !strings.Contains(calls[1].prompt, "The earlier session is gone") ||
			!strings.Contains(calls[1].prompt, "draft one") || !strings.Contains(calls[1].prompt, "draft two") {
			t.Fatalf("%v: calls %+v", err, calls)
		}
		if got := h.get(t, r.ID); got.DeliveryPath != "fresh" || got.DeliveryState != DeliveryDelivered {
			t.Fatalf("row %+v", got)
		}
	}
}

func TestDeliverNoSession(t *testing.T) {
	t.Parallel()
	h := newHarness(t)
	actor := h.run(t, "RUN1")
	run, _ := h.rs.Get(context.Background(), "RUN1")
	run.SessionID = ""
	h.rs.put(*run)
	r := h.create(t, actor, CreateOpts{})
	h.park(t, "RUN1")
	h.approve(t, r.ID)
	calls := h.launch.Calls()
	if len(calls) != 1 || calls[0].path != "fresh" {
		t.Fatalf("calls %+v", calls)
	}
	if got := h.get(t, r.ID); got.DeliveryPath != "fresh" || got.DeliveryState != DeliveryDelivered {
		t.Fatalf("row %+v", got)
	}
}

func TestDeliverFailed(t *testing.T) {
	t.Parallel()
	h := newHarness(t)
	// Any other error of the launch fails the delivery.
	h.launch.resumeErr = errors.New("job file for run no longer resolvable")
	r := h.create(t, h.run(t, "RUN1"), CreateOpts{})
	h.park(t, "RUN1")
	h.approve(t, r.ID)
	got := h.get(t, r.ID)
	if got.DeliveryState != DeliveryFailed || got.DeliveryError == "" || h.topics(t, "request.delivery_failed") != 1 {
		t.Fatalf("row %+v", got)
	}
	h.svc.RunEnded(context.Background(), "RUN1", runs.StatusParked)
	if err := h.rs.parker.Recover(context.Background()); err != nil {
		t.Fatal(err)
	}
	if n := len(h.launch.Calls()); n != 1 {
		t.Fatalf("retry: %d launches", n)
	}
	if h.pending(t, "RUN1") {
		t.Fatal("failed delivery still open")
	}
}

func TestExpirySweep(t *testing.T) {
	t.Parallel()
	h := newHarness(t)
	r := h.create(t, h.run(t, "RUN1"), CreateOpts{Forms: []FormOpts{confirm("x")}, ExpiresIn: time.Hour})
	h.park(t, "RUN1")
	ctx := context.Background()
	if err := h.svc.Sweep(ctx); err != nil || h.get(t, r.ID).Status != StatusPending {
		t.Fatalf("early sweep: %v", err)
	}
	h.clock.add(2 * time.Hour)
	if err := h.svc.Sweep(ctx); err != nil {
		t.Fatal(err)
	}
	got := h.get(t, r.ID)
	calls := h.launch.Calls()
	if got.Status != StatusExpired || got.Answered == nil || got.Answered.By != ViaDaemon ||
		len(calls) != 1 || !strings.Contains(calls[0].prompt, "Decision: expired.") {
		t.Fatalf("row %+v calls %+v", got, calls)
	}
}

func TestSweepRemovesOldReports(t *testing.T) {
	t.Parallel()
	h := newHarness(t)
	actor := h.run(t, "RUN1")
	run, _ := h.rs.Get(context.Background(), "RUN1")
	if err := os.WriteFile(filepath.Join(run.WorkingDir, "r.html"), []byte("<p>x</p>"), 0o644); err != nil {
		t.Fatal(err)
	}
	r := h.create(t, actor, CreateOpts{Forms: []FormOpts{{Type: TypeConfirm, Title: "x", Report: "r.html"}}})
	h.approve(t, r.ID)
	h.clock.add(defaultRetain + time.Hour)
	if err := h.svc.Sweep(context.Background()); err != nil {
		t.Fatal(err)
	}
	if _, err := h.svc.Reports().Open(r.ID, 0, "html"); !errors.Is(err, ErrNotFound) {
		t.Fatalf("report kept: %v", err)
	}
	if got := h.get(t, r.ID); got.Forms[0].ReportKind != "" {
		t.Fatalf("report_kind %q", got.Forms[0].ReportKind)
	}
}

func TestDismissUnparks(t *testing.T) {
	t.Parallel()
	h := newHarness(t)
	actor := h.run(t, "RUN1")
	a := h.create(t, actor, CreateOpts{})
	b, err := h.svc.CreateSystem(context.Background(), "RUN1", CreateOpts{Source: SourceChain, Forms: []FormOpts{confirm("Second")}})
	if err != nil {
		t.Fatal(err)
	}
	h.park(t, "RUN1")
	ctx := context.Background()
	if _, err := h.svc.Dismiss(ctx, a.ID, ByUser); err != nil {
		t.Fatal(err)
	}
	if run, _ := h.rs.Get(ctx, "RUN1"); run.Status != runs.StatusParked {
		t.Fatalf("status %s with one open", run.Status)
	}
	if _, err := h.svc.Dismiss(ctx, b.ID, ByUser); err != nil {
		t.Fatal(err)
	}
	run, _ := h.rs.Get(ctx, "RUN1")
	if run.Status != runs.StatusComplete || run.EndReason != runs.EndRequestDismissed || len(h.launch.Calls()) != 0 {
		t.Fatalf("run %s/%s calls %d", run.Status, run.EndReason, len(h.launch.Calls()))
	}
}

func TestPlanLapseStillDelivers(t *testing.T) {
	t.Parallel()
	h := newHarness(t)
	r := h.create(t, h.run(t, "RUN1"), CreateOpts{})
	h.park(t, "RUN1")
	h.grant.ok.Store(false)
	h.approve(t, r.ID)
	if n := len(h.launch.Calls()); n != 1 {
		t.Fatalf("launches %d", n)
	}
}

func TestChainedRequests(t *testing.T) {
	t.Parallel()
	h := newHarness(t)
	q1 := h.create(t, h.run(t, "RUN1"), CreateOpts{})
	h.park(t, "RUN1")
	h.approve(t, q1.ID)
	r2 := h.launch.Calls()[0]
	next := h.get(t, q1.ID).DeliveredRunID
	if r2.prevID != "RUN1" || next == "" {
		t.Fatalf("first resume %+v", r2)
	}
	q2 := h.create(t, tools.Actor{RunID: next, Kind: "job", Job: "mail", WorkspaceID: "ws1"}, CreateOpts{Forms: []FormOpts{confirm("Second step")}})
	if q2.SessionID != "sess-RUN1" {
		t.Fatalf("chained session %q", q2.SessionID)
	}
	h.park(t, next)
	h.approve(t, q2.ID)
	calls := h.launch.Calls()
	if len(calls) != 2 || calls[1].prevID != next || !strings.Contains(calls[1].prompt, q2.ID) || strings.Contains(calls[1].prompt, q1.ID) {
		t.Fatalf("calls %+v", calls)
	}
}

// TestClaimWaitsForActions proves that the run waits for the calls of an
// answer: a request in state running is not claimed, and it holds the other
// answers of the run. At done, one claim carries each answer, with the
// results.
func TestClaimWaitsForActions(t *testing.T) {
	t.Parallel()
	h := newHarness(t)
	h.svc.WithActions(&fakeActions{})
	ctx := context.Background()
	actor := h.run(t, "RUN1")
	other := h.create(t, actor, CreateOpts{Forms: []FormOpts{confirm("Close the issue")}})
	h.approve(t, other.ID)
	r := h.create(t, actor, CreateOpts{Forms: []FormOpts{actionReview()}})
	h.park(t, "RUN1")
	in := AnswerIn{By: ByUser, Via: ViaUI, Forms: []FormAnswerIn{
		{FormAnswer: FormAnswer{Decision: DecisionEdit, Text: "Hi Scott,\n\nChanged.", Action: "send"}},
	}}
	if _, err := h.svc.Answer(ctx, r.ID, in, 0); err != nil {
		t.Fatal(err)
	}
	if got := h.get(t, r.ID); got.ActionsState != ActionsRunning {
		t.Fatalf("state %q", got.ActionsState)
	}
	// Running: nothing is claimed, and the run stays parked.
	if d, err := h.svc.Claim(ctx, "RUN1"); err != nil || len(d) != 0 {
		t.Fatalf("a claim with a call that runs: %d deliveries (err %v)", len(d), err)
	}
	for _, id := range []string{r.ID, other.ID} {
		if got := h.get(t, id); got.DeliveryState != DeliveryNone {
			t.Errorf("request %s: delivery state %s", id, got.DeliveryState)
		}
	}
	if waiting, ready, err := h.svc.Open(ctx, "RUN1"); err != nil || !waiting || ready {
		t.Errorf("Open with a call that runs: waiting %v ready %v (err %v)", waiting, ready, err)
	}
	if err := h.rs.parker.Wake(ctx, "RUN1"); err != nil {
		t.Fatal(err)
	}
	if run, _ := h.rs.Get(ctx, "RUN1"); run.Status != runs.StatusParked || len(h.launch.Calls()) != 0 {
		t.Fatalf("the run resumed with a call that runs: status %s, %d launches", run.Status, len(h.launch.Calls()))
	}
	// Done: one claim carries the two answers.
	if _, err := h.st.DB().Exec(`UPDATE requests SET actions_state=? WHERE id=?`, string(ActionsDone), r.ID); err != nil {
		t.Fatal(err)
	}
	if waiting, ready, err := h.svc.Open(ctx, "RUN1"); err != nil || waiting || !ready {
		t.Errorf("Open at done: waiting %v ready %v (err %v)", waiting, ready, err)
	}
	if err := h.rs.parker.Wake(ctx, "RUN1"); err != nil {
		t.Fatal(err)
	}
	calls := h.launch.Calls()
	if len(calls) != 1 || calls[0].path != "resume" {
		t.Fatalf("launches: %+v", calls)
	}
	prompt := calls[0].prompt
	if strings.Index(prompt, other.ID) > strings.Index(prompt, r.ID) {
		t.Errorf("the prompt does not carry the two answers in creation order:\n%s", prompt)
	}
	for _, want := range []string{`"action": "send"`, `"status": "queued"`, `"outbox_id": "ob__send"`, `"operation_label": "Send a reply"`, "Trebi did the action that the person picked"} {
		if !strings.Contains(prompt, want) {
			t.Errorf("the prompt lacks %s:\n%s", want, prompt)
		}
	}
	for _, id := range []string{r.ID, other.ID} {
		if got := h.get(t, id); got.DeliveryState != DeliveryDelivered {
			t.Errorf("request %s: delivery state %s", id, got.DeliveryState)
		}
	}
}

// TestRequestActionsResumeAfterRestart proves that Stale continues the
// calls of an answer that a restart interrupted: a result still planned
// goes to the runner again, and a queued result whose row ended settles
// with no output. When the last call ends, the run gets one prompt.
func TestRequestActionsResumeAfterRestart(t *testing.T) {
	t.Parallel()
	h := newHarness(t)
	runner := &fakeActions{skip: map[string]bool{"m1": true}, states: map[string]ResultStatus{"ob_m2_send": ResultDone}}
	h.svc.WithActions(runner)
	ctx := context.Background()
	r := h.create(t, h.run(t, "RUN1"), CreateOpts{Forms: []FormOpts{actionChoose()}})
	h.park(t, "RUN1")
	in := AnswerIn{By: ByUser, Via: ViaUI, Forms: []FormAnswerIn{{FormAnswer: FormAnswer{
		Decision: DecisionChoose, Action: "send", Choices: []string{"m1", "m2"}, Edits: map[string]string{"m2": "Hi Bruno,\n\nChanged."},
	}}}}
	if _, err := h.svc.Answer(ctx, r.ID, in, 0); err != nil {
		t.Fatal(err)
	}
	// The restart came before the first call was queued, and after the row
	// of the second call was sent.
	before := h.get(t, r.ID).Forms[0].Results
	if len(before) != 2 || before[0].Status != ResultPlanned || before[0].OutboxID != "" ||
		before[1].Status != ResultQueued || before[1].OutboxID != "ob_m2_send" {
		t.Fatalf("before the restart %+v", before)
	}
	delete(runner.skip, "m1")
	if _, err := h.svc.Stale(ctx); err != nil {
		t.Fatal(err)
	}
	got := h.get(t, r.ID)
	after := got.Forms[0].Results
	if got.ActionsState != ActionsRunning || after[0].Option != "m1" || after[0].Status != ResultQueued || after[0].OutboxID != "ob_m1_send" ||
		after[1].Status != ResultDone || after[1].OutboxID != "ob_m2_send" || after[1].At == nil || after[1].Output != nil || after[1].Error != "" {
		t.Fatalf("after Stale: state %q results %+v", got.ActionsState, after)
	}
	if !after[1].At.Equal(h.clock.now()) {
		t.Errorf("the result ended at %v, want %v", after[1].At, h.clock.now())
	}
	// The runner got the planned call again, with the draft of its option.
	if len(runner.started) != 3 || runner.started[2].Ref != (ActionRef{Request: r.ID, Form: 0, Option: "m1", Action: "send"}) ||
		runner.started[2].Text != "Hi Ana,\n\nI saw your talk..." || runner.started[1].Text != "Hi Bruno,\n\nChanged." {
		t.Errorf("the runner got %+v", runner.started)
	}
	if !slices.Equal(runner.asked, []string{"ob_m1_send", "ob_m2_send"}) {
		t.Errorf("the states asked %+v", runner.asked)
	}
	if n := len(h.launch.Calls()); n != 0 {
		t.Fatalf("the run resumed with a call that waits: %d launches", n)
	}
	// The last call ends: the request is done, and the run gets one prompt.
	runner.states["ob_m1_send"] = ResultDone
	if _, err := h.svc.Stale(ctx); err != nil {
		t.Fatal(err)
	}
	if !slices.Equal(runner.asked, []string{"ob_m1_send", "ob_m2_send", "ob_m1_send"}) {
		t.Errorf("the states asked after the second Stale %+v", runner.asked)
	}
	if got := h.get(t, r.ID); got.ActionsState != ActionsDone || got.Forms[0].Results[0].Status != ResultDone || got.DeliveryState != DeliveryDelivered {
		t.Fatalf("at the end: state %q results %+v delivery %s", got.ActionsState, got.Forms[0].Results, got.DeliveryState)
	}
	calls := h.launch.Calls()
	if len(calls) != 1 || calls[0].path != "resume" {
		t.Fatalf("launches: %+v", calls)
	}
	for _, want := range []string{`"status": "done"`, `"edits"`, `"m2"`, "Trebi did the action that the person picked"} {
		if !strings.Contains(calls[0].prompt, want) {
			t.Errorf("the prompt lacks %s:\n%s", want, calls[0].prompt)
		}
	}
	if strings.Count(calls[0].prompt, `"status": "done"`) != 2 || strings.Contains(calls[0].prompt, `"output"`) {
		t.Errorf("the prompt does not carry the two results without output:\n%s", calls[0].prompt)
	}
	// One frame for each change: the plan, two queues, two settles, and done.
	if n := h.topics(t, "request.results"); n != 6 {
		t.Errorf("frames of the results = %d, want 6", n)
	}
}
