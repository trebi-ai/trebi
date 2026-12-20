package outbox_test

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"path/filepath"
	"slices"
	"strconv"
	"sync"
	"testing"
	"time"

	"github.com/trebi-ai/trebi/internal/outbox"
	"github.com/trebi-ai/trebi/internal/store"
	"github.com/trebi-ai/trebi/internal/storetest"
	"github.com/trebi-ai/trebi/internal/waittest"
)

// scripted fails each Deliver with the next error of errs, then succeeds.
type scripted struct {
	mu      sync.Mutex
	errs    []error
	calls   int
	changed []outbox.Status
}

func (s *scripted) Deliver(context.Context, outbox.Row) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.calls++
	if len(s.errs) == 0 {
		return nil
	}
	err := s.errs[0]
	s.errs = s.errs[1:]
	return err
}

func (s *scripted) Changed(_ context.Context, r outbox.Row) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.changed = append(s.changed, r.Status)
}

var policy = outbox.Policy{Base: 5 * time.Second, Max: 20 * time.Second, Attempts: 3} //nolint:gochecknoglobals // test constant

// tuesday is 09:00 on a Tuesday in São Paulo: inside the work window.
var tuesday = time.Date(2026, 12, 15, 12, 0, 0, 0, time.UTC) //nolint:gochecknoglobals // test constant

// clock is a clock that the test moves by hand.
type clock struct {
	mu  sync.Mutex
	now time.Time
}

func (c *clock) at() time.Time {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.now
}

func (c *clock) set(t time.Time) {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.now = t
}

// gate is a sender that holds each call until the test closes release.
type gate struct {
	mu      sync.Mutex
	calls   int
	release chan struct{}
}

func (g *gate) Deliver(ctx context.Context, _ outbox.Row) error {
	g.mu.Lock()
	g.calls++
	g.mu.Unlock()
	select {
	case <-g.release:
	case <-ctx.Done():
	}
	return nil
}

func (g *gate) sent() int {
	g.mu.Lock()
	defer g.mu.Unlock()
	return g.calls
}

func TestPolicyBackoff(t *testing.T) {
	t.Parallel()
	for attempts, want := range map[int]time.Duration{0: 5 * time.Second, 1: 5 * time.Second, 2: 10 * time.Second, 3: 20 * time.Second, 4: 20 * time.Second, 70: 20 * time.Second} {
		if got := policy.Backoff(attempts); got != want {
			t.Errorf("Backoff(%d) = %v, want %v", attempts, got, want)
		}
	}
}

// TestEnqueueDedupe: a repeat DedupeKey returns the stored row and emits no
// second frame.
func TestEnqueueDedupe(t *testing.T) {
	t.Parallel()
	ob, st := newService(t, &scripted{})
	first := enqueue(t, ob, "k1")
	again := enqueue(t, ob, "k1")
	if again.ID != first.ID || first.MaxAttempts != policy.Attempts || first.Status != outbox.StatusPending {
		t.Fatalf("first %+v again %+v", first, again)
	}
	if n := topics(t, st, "outbox.queued"); n != 1 {
		t.Fatalf("queued frames = %d, want 1", n)
	}
	if other := enqueue(t, ob, ""); other.ID == first.ID {
		t.Fatal("an empty DedupeKey must not dedupe")
	}
}

// TestSendDueBackoffAndFail: each failure keeps the body and the error and
// waits Base<<(n-1); the last attempt fails the row.
func TestSendDueBackoffAndFail(t *testing.T) {
	t.Parallel()
	boom := errors.New("boom")
	snd := &scripted{errs: []error{boom, boom, boom}}
	ob, st := newService(t, snd)
	r := enqueue(t, ob, "")
	ctx := t.Context()
	t0 := time.Now()

	if err := ob.SendDue(ctx, t0); err != nil {
		t.Fatal(err)
	}
	got, _ := ob.Get(ctx, r.ID)
	if got.Status != outbox.StatusPending || got.Attempts != 1 || got.ErrorMessage != "boom" || got.Body != "hello" {
		t.Fatalf("after one failure %+v", got)
	}
	if want := t0.Add(5 * time.Second).Truncate(time.Millisecond); got.NextAttemptAt == nil || !got.NextAttemptAt.Equal(want) {
		t.Fatalf("next = %v, want %v", got.NextAttemptAt, want)
	}
	// Not due yet: no attempt.
	if err := ob.SendDue(ctx, t0.Add(4*time.Second)); err != nil {
		t.Fatal(err)
	}
	if snd.calls != 1 {
		t.Fatalf("calls = %d before the due time", snd.calls)
	}
	if err := ob.SendDue(ctx, t0.Add(5*time.Second)); err != nil {
		t.Fatal(err)
	}
	got, _ = ob.Get(ctx, r.ID)
	if want := t0.Add(15 * time.Second).Truncate(time.Millisecond); got.Attempts != 2 || !got.NextAttemptAt.Equal(want) {
		t.Fatalf("second failure %+v, want next %v", got, want)
	}
	if err := ob.SendDue(ctx, t0.Add(time.Hour)); err != nil {
		t.Fatal(err)
	}
	got, _ = ob.Get(ctx, r.ID)
	if got.Status != outbox.StatusFailed || got.Attempts != 3 || got.NextAttemptAt != nil || got.Body != "hello" {
		t.Fatalf("failed row %+v", got)
	}
	if n := topics(t, st, "outbox.failed"); n != 1 {
		t.Fatalf("failed frames = %d, want 1", n)
	}
	want := []outbox.Status{outbox.StatusPending, outbox.StatusPending, outbox.StatusFailed}
	if len(snd.changed) != len(want) || snd.changed[2] != outbox.StatusFailed {
		t.Fatalf("watcher saw %v, want %v", snd.changed, want)
	}
}

// TestPermanentFailsAtOnce: a Permanent error and a Kind with no Sender
// both fail the row on the first attempt.
func TestPermanentFailsAtOnce(t *testing.T) {
	t.Parallel()
	ob, _ := newService(t, &scripted{errs: []error{outbox.Permanent{Err: errors.New("no channel")}}})
	ctx := t.Context()
	r := enqueue(t, ob, "")
	got, err := ob.SendNow(ctx, r.ID)
	if err != nil {
		t.Fatal(err)
	}
	if got.Status != outbox.StatusFailed || got.Attempts != 1 || got.ErrorMessage != "no channel" {
		t.Fatalf("permanent %+v", got)
	}
	orphan, err := ob.Enqueue(ctx, outbox.Row{Kind: outbox.KindEmail, Purpose: outbox.PurposeSend, Body: "x"})
	if err != nil {
		t.Fatal(err)
	}
	if got, _ = ob.SendNow(ctx, orphan.ID); got.Status != outbox.StatusFailed {
		t.Fatalf("no sender %+v", got)
	}
}

// TestSendMarksSentAndDropsBody: a sent row drops its body and its error.
func TestSendMarksSentAndDropsBody(t *testing.T) {
	t.Parallel()
	ob, st := newService(t, &scripted{errs: []error{errors.New("once")}})
	ctx := t.Context()
	r := enqueue(t, ob, "")
	if err := ob.SendDue(ctx, time.Now()); err != nil {
		t.Fatal(err)
	}
	if err := ob.SendDue(ctx, time.Now().Add(time.Minute)); err != nil {
		t.Fatal(err)
	}
	got, _ := ob.Get(ctx, r.ID)
	if got.Status != outbox.StatusSent || got.Body != "" || got.ErrorMessage != "" || got.SentAt == nil || got.Attempts != 2 {
		t.Fatalf("sent row %+v", got)
	}
	if n := topics(t, st, "outbox.sent"); n != 1 {
		t.Fatalf("sent frames = %d, want 1", n)
	}
	// SendNow on a sent row returns it unchanged.
	if again, err := ob.SendNow(ctx, r.ID); err != nil || again.Revision != got.Revision {
		t.Fatalf("SendNow on sent row = %+v, %v", again, err)
	}
}

// TestStaleClaimReleased: a claim older than 2m goes back to pending.
func TestStaleClaimReleased(t *testing.T) {
	t.Parallel()
	snd := &scripted{}
	ob, st := newService(t, snd)
	ctx := t.Context()
	r := enqueue(t, ob, "")
	now := time.Now()
	if _, err := st.DB().ExecContext(ctx, `UPDATE outbox SET status='sending', claimed_at=? WHERE id=?`,
		now.UTC().Format("2006-01-02T15:04:05.000Z07:00"), r.ID); err != nil {
		t.Fatal(err)
	}
	if err := ob.SendDue(ctx, now.Add(time.Minute)); err != nil {
		t.Fatal(err)
	}
	if snd.calls != 0 {
		t.Fatal("a fresh claim was sent")
	}
	if err := ob.SendDue(ctx, now.Add(3*time.Minute)); err != nil {
		t.Fatal(err)
	}
	if got, _ := ob.Get(ctx, r.ID); snd.calls != 1 || got.Status != outbox.StatusSent {
		t.Fatalf("stale claim: calls %d row %+v", snd.calls, got)
	}
}

// TestCanceledContextKeepsRow: a canceled context sends nothing and changes
// no row.
func TestCanceledContextKeepsRow(t *testing.T) {
	t.Parallel()
	ob, _ := newService(t, &scripted{})
	r := enqueue(t, ob, "")
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	if err := ob.SendDue(ctx, time.Now()); err == nil {
		t.Fatal("SendDue on a canceled context must return the error")
	}
	if got, _ := ob.Get(context.Background(), r.ID); got.Status != outbox.StatusPending || got.Attempts != 0 {
		t.Fatalf("row changed: %+v", got)
	}
}

// TestRetryCancelGuards: retry needs failed or canceled; cancel needs
// pending or failed.
func TestRetryCancelGuards(t *testing.T) {
	t.Parallel()
	ob, st := newService(t, &scripted{errs: []error{outbox.Permanent{Err: errors.New("x")}}})
	ctx := t.Context()
	r := enqueue(t, ob, "")
	if _, err := ob.Retry(ctx, r.ID); !errors.Is(err, outbox.ErrConflict) {
		t.Fatalf("retry pending = %v, want conflict", err)
	}
	canceled, err := ob.Cancel(ctx, r.ID)
	if err != nil || canceled.Status != outbox.StatusCanceled {
		t.Fatalf("cancel = %+v, %v", canceled, err)
	}
	if n := topics(t, st, "outbox.canceled"); n != 1 {
		t.Fatalf("canceled frames = %d", n)
	}
	if _, err := ob.Cancel(ctx, r.ID); !errors.Is(err, outbox.ErrConflict) {
		t.Fatalf("cancel canceled = %v, want conflict", err)
	}
	retried, err := ob.Retry(ctx, r.ID)
	if err != nil || retried.Status != outbox.StatusPending || retried.Attempts != 0 || retried.ErrorMessage != "" {
		t.Fatalf("retry = %+v, %v", retried, err)
	}
	if _, err := ob.Retry(ctx, "missing"); !errors.Is(err, outbox.ErrNotFound) {
		t.Fatalf("retry missing = %v", err)
	}
	if _, err := ob.Cancel(ctx, "missing"); !errors.Is(err, outbox.ErrNotFound) {
		t.Fatalf("cancel missing = %v", err)
	}
}

// TestListFilterAndPage: filters narrow the rows and the cursor pages them.
func TestListFilterAndPage(t *testing.T) {
	t.Parallel()
	ob, _ := newService(t, &scripted{})
	ctx := t.Context()
	var ids []string
	for range 3 {
		ids = append(ids, enqueue(t, ob, "").ID)
	}
	if _, err := ob.Enqueue(ctx, outbox.Row{Kind: outbox.KindEmail, Purpose: outbox.PurposeAlert, WorkspaceID: "ws2", InboxID: "in1"}); err != nil {
		t.Fatal(err)
	}
	page, next, err := ob.List(ctx, outbox.Filter{Kind: outbox.KindChannel, Limit: 2})
	if err != nil || len(page) != 2 || next == "" || page[0].ID != ids[2] {
		t.Fatalf("page 1 = %d rows next %q err %v", len(page), next, err)
	}
	page, next, err = ob.List(ctx, outbox.Filter{Kind: outbox.KindChannel, Limit: 2, Cursor: next})
	if err != nil || len(page) != 1 || next != "" || page[0].ID != ids[0] {
		t.Fatalf("page 2 = %+v next %q err %v", page, next, err)
	}
	if rows, _, _ := ob.List(ctx, outbox.Filter{InboxID: "in1"}); len(rows) != 1 || rows[0].Purpose != outbox.PurposeAlert {
		t.Fatalf("inbox filter = %+v", rows)
	}
	if rows, _, _ := ob.List(ctx, outbox.Filter{RunIDs: []string{}}); len(rows) != 0 {
		t.Fatalf("empty run scope = %d rows", len(rows))
	}
}

// TestPrune drops sent and canceled rows after 30 days and keeps the rest.
func TestPrune(t *testing.T) {
	t.Parallel()
	ob, _ := newService(t, &scripted{})
	ctx := t.Context()
	sent := enqueue(t, ob, "")
	if _, err := ob.SendNow(ctx, sent.ID); err != nil {
		t.Fatal(err)
	}
	pending := enqueue(t, ob, "")
	if err := ob.Prune(ctx, time.Now().Add(31*24*time.Hour)); err != nil {
		t.Fatal(err)
	}
	if _, err := ob.Get(ctx, sent.ID); !errors.Is(err, outbox.ErrNotFound) {
		t.Fatalf("sent row kept: %v", err)
	}
	if _, err := ob.Get(ctx, pending.ID); err != nil {
		t.Fatalf("pending row pruned: %v", err)
	}
}

// TestAttemptCanceled: a Canceled result cancels the row with its reason,
// counts no attempt, and emits outbox.canceled.
func TestAttemptCanceled(t *testing.T) {
	t.Parallel()
	snd := &scripted{errs: []error{outbox.Canceled{Reason: "superseded"}}}
	ob, st := newService(t, snd)
	r := enqueue(t, ob, "")
	got, err := ob.SendNow(t.Context(), r.ID)
	if err != nil {
		t.Fatal(err)
	}
	if got.Status != outbox.StatusCanceled || got.ErrorMessage != "superseded" || got.Attempts != 0 {
		t.Fatalf("canceled %+v", got)
	}
	if n := topics(t, st, "outbox.canceled"); n != 1 {
		t.Fatalf("canceled frames = %d, want 1", n)
	}
	if n := topics(t, st, "outbox.failed"); n != 0 {
		t.Fatalf("failed frames = %d, want 0", n)
	}
	if len(snd.changed) != 1 || snd.changed[0] != outbox.StatusCanceled {
		t.Fatalf("changed %v", snd.changed)
	}
}

// TestLaterSent: only a later sent row of the same conversation counts.
func TestLaterSent(t *testing.T) {
	t.Parallel()
	ctx := t.Context()
	row := func(t *testing.T, ob *outbox.Service, conv, key string) outbox.Row {
		t.Helper()
		r, err := ob.Enqueue(ctx, outbox.Row{
			Kind: outbox.KindChannel, Purpose: outbox.PurposeReply, WorkspaceID: "ws1",
			Instance: "telegram", Room: "chat1", Body: key, ConversationID: conv, DedupeKey: key,
		})
		if err != nil {
			t.Fatal(err)
		}
		return r
	}
	cases := []struct {
		name string
		run  func(t *testing.T, ob *outbox.Service) outbox.Row
		want bool
	}{
		{"later sent", func(t *testing.T, ob *outbox.Service) outbox.Row {
			r := row(t, ob, "c1", "a")
			if _, err := ob.SendNow(ctx, row(t, ob, "c1", "b").ID); err != nil {
				t.Fatal(err)
			}
			return r
		}, true},
		{"earlier sent", func(t *testing.T, ob *outbox.Service) outbox.Row {
			if _, err := ob.SendNow(ctx, row(t, ob, "c1", "a").ID); err != nil {
				t.Fatal(err)
			}
			return row(t, ob, "c1", "b")
		}, false},
		{"other conversation", func(t *testing.T, ob *outbox.Service) outbox.Row {
			r := row(t, ob, "c1", "a")
			if _, err := ob.SendNow(ctx, row(t, ob, "c2", "b").ID); err != nil {
				t.Fatal(err)
			}
			return r
		}, false},
		{"later pending", func(t *testing.T, ob *outbox.Service) outbox.Row {
			r := row(t, ob, "c1", "a")
			row(t, ob, "c1", "b")
			return r
		}, false},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			ob, _ := newService(t, &scripted{})
			r := tc.run(t, ob)
			got, err := ob.LaterSent(ctx, r)
			if err != nil {
				t.Fatal(err)
			}
			if got != tc.want {
				t.Fatalf("LaterSent = %v, want %v", got, tc.want)
			}
		})
	}
}

// TestHeldRow: a held row emits outbox.held, is never claimed, survives
// Release(instance), and goes out after ReleaseHeld.
func TestHeldRow(t *testing.T) {
	t.Parallel()
	snd := &scripted{}
	ob, st := newService(t, snd)
	ctx := t.Context()
	r := enqueueHeld(t, ob)
	if r.HoldReason != outbox.HoldNotInContacts || topics(t, st, "outbox.held") != 1 || topics(t, st, "outbox.queued") != 0 {
		t.Fatalf("row %+v", r)
	}
	if err := ob.SendDue(ctx, time.Now()); err != nil {
		t.Fatal(err)
	}
	if n, err := ob.Release(ctx, "email"); err != nil || n != 0 {
		t.Fatalf("Release = %d, %v; want 0", n, err)
	}
	if snd.calls != 0 {
		t.Fatalf("calls = %d, want 0", snd.calls)
	}
	held, _, err := ob.List(ctx, outbox.Filter{Held: true})
	if err != nil || len(held) != 1 {
		t.Fatalf("held list = %v, %v", held, err)
	}
	rel, err := ob.ReleaseHeld(ctx, r.ID)
	if err != nil || rel.HoldReason != "" || rel.Status != outbox.StatusPending {
		t.Fatalf("ReleaseHeld = %+v, %v", rel, err)
	}
	if topics(t, st, "outbox.released") != 1 {
		t.Fatal("want one outbox.released frame")
	}
	if _, err := ob.ReleaseHeld(ctx, r.ID); !errors.Is(err, outbox.ErrNotHeld) {
		t.Fatalf("second release = %v, want not held", err)
	}
	if err := ob.SendDue(ctx, time.Now()); err != nil || snd.calls != 1 {
		t.Fatalf("SendDue = %v, calls %d", err, snd.calls)
	}
	if held, _, _ = ob.List(ctx, outbox.Filter{Held: true}); len(held) != 0 {
		t.Fatalf("held list after send = %v", held)
	}
}

// TestHeldAuthRelease: Release(instance) clears auth_required holds only.
func TestHeldAuthRelease(t *testing.T) {
	t.Parallel()
	ob, st := newService(t, &scripted{})
	ctx := t.Context()
	auth := enqueue(t, ob, "")
	if _, err := st.DB().ExecContext(ctx, `UPDATE outbox SET hold_reason=? WHERE id=?`, outbox.HoldAuthRequired, auth.ID); err != nil {
		t.Fatal(err)
	}
	contact := enqueueHeld(t, ob)
	if n, err := ob.Release(ctx, "telegram"); err != nil || n != 1 {
		t.Fatalf("Release = %d, %v; want 1", n, err)
	}
	if r, _ := ob.Get(ctx, auth.ID); r.HoldReason != "" {
		t.Fatalf("auth row = %+v", r)
	}
	if r, _ := ob.Get(ctx, contact.ID); r.HoldReason != outbox.HoldNotInContacts {
		t.Fatalf("contact row = %+v", r)
	}
}

// TestHeldCancelExpire: cancel keeps the hold, Retry refuses the row, and
// ExpireHeld cancels only held rows older than HeldTTL.
func TestHeldCancelExpire(t *testing.T) {
	t.Parallel()
	ob, st := newService(t, &scripted{})
	ctx := t.Context()
	old, fresh := enqueueHeld(t, ob), enqueueHeld(t, ob)
	plain := enqueue(t, ob, "")
	if _, err := st.DB().ExecContext(ctx, `UPDATE outbox SET created_at=? WHERE id IN (?,?)`,
		time.Now().Add(-outbox.HeldTTL-time.Hour).UTC().Format("2006-01-02T15:04:05.000Z07:00"), old.ID, plain.ID); err != nil {
		t.Fatal(err)
	}
	got, err := ob.ExpireHeld(ctx, time.Now())
	if err != nil || len(got) != 1 || got[0].ID != old.ID || got[0].ErrorMessage != outbox.ReasonExpired {
		t.Fatalf("ExpireHeld = %+v, %v", got, err)
	}
	if r, _ := ob.Get(ctx, plain.ID); r.Status != outbox.StatusPending {
		t.Fatalf("plain row = %+v", r)
	}
	if r, _ := ob.Get(ctx, fresh.ID); r.Status != outbox.StatusPending {
		t.Fatalf("fresh row = %+v", r)
	}
	if _, err := ob.Retry(ctx, old.ID); !errors.Is(err, outbox.ErrHeld) {
		t.Fatalf("retry expired = %v, want held", err)
	}
	if _, err := ob.ReleaseHeld(ctx, old.ID); !errors.Is(err, outbox.ErrNotHeld) {
		t.Fatalf("release expired = %v, want not held", err)
	}
	c, err := ob.Cancel(ctx, fresh.ID)
	if err != nil || c.HoldReason != outbox.HoldNotInContacts {
		t.Fatalf("cancel = %+v, %v", c, err)
	}
	if _, err := ob.Retry(ctx, fresh.ID); !errors.Is(err, outbox.ErrHeld) {
		t.Fatalf("retry canceled = %v, want held", err)
	}
}

// TestHeldAgentAndPlace: the agent and the room snapshot survive a round
// trip. The agent filter, CountHeld, and Oldest read them.
func TestHeldAgentAndPlace(t *testing.T) {
	t.Parallel()
	ob, _ := newService(t, &scripted{})
	ctx := t.Context()
	place := &outbox.Place{RoomName: "#general", RoomKind: "channel", ParentID: "g1", ParentName: "Acme"}
	var ids []string
	for _, agent := range []string{"scout", "scout", "other"} {
		r, err := ob.Enqueue(ctx, outbox.Row{
			Kind: outbox.KindChannel, Purpose: outbox.PurposeReply, WorkspaceID: "ws1", Instance: "chat",
			Room: "c-" + agent, Body: "hi", HoldReason: outbox.HoldNotInContacts, Agent: agent, Place: place,
		})
		if err != nil {
			t.Fatal(err)
		}
		ids = append(ids, r.ID)
	}
	got, err := ob.Get(ctx, ids[0])
	if err != nil || got.Agent != "scout" || got.Place == nil || *got.Place != *place {
		t.Fatalf("Get = %+v, %v", got, err)
	}
	rows, _, err := ob.List(ctx, outbox.Filter{Held: true, Agent: "scout", Oldest: true})
	if err != nil || len(rows) != 2 || rows[0].ID != ids[0] || rows[1].ID != ids[1] {
		t.Fatalf("oldest scout rows = %+v, %v", rows, err)
	}
	if n, err := ob.CountHeld(ctx, "ws1", "scout"); err != nil || n != 2 {
		t.Fatalf("CountHeld = %d, %v", n, err)
	}
	if _, err := ob.ReleaseHeld(ctx, ids[0]); err != nil {
		t.Fatal(err)
	}
	if n, _ := ob.CountHeld(ctx, "ws1", "scout"); n != 1 {
		t.Fatalf("CountHeld after release = %d", n)
	}
	if n, _ := ob.CountHeld(ctx, "ws2", "scout"); n != 0 {
		t.Fatalf("other workspace = %d", n)
	}
	plain := enqueueHeld(t, ob)
	if r, _ := ob.Get(ctx, plain.ID); r.Place != nil || r.Agent != "" {
		t.Fatalf("plain row = %+v", r)
	}
}

// TestEnqueueBatchOrderAndFirstDue: the rows of a batch are in order, each
// row after the first carries a gap, and only the first is due.
func TestEnqueueBatchOrderAndFirstDue(t *testing.T) {
	t.Parallel()
	snd := &scripted{}
	ob, st := newService(t, snd)
	c := &clock{now: tuesday}
	ob.WithClock(c.at).WithRand(half)
	pace := weekPace(t)
	batchID, rows := enqueueBatch(t, ob, pace, "m1", "m2", "m3")
	if len(rows) != 3 || topics(t, st, "outbox.queued") != 3 {
		t.Fatalf("%d rows and %d queued frames; want 3 rows with one frame each", len(rows), topics(t, st, "outbox.queued"))
	}
	for i, r := range rows {
		wantGap := int64(60_000)
		if i == 0 {
			wantGap = 0
		}
		if r.BatchID != batchID || r.GapMS != wantGap || r.Body != "m"+strconv.Itoa(i+1) || r.Status != outbox.StatusPending {
			t.Fatalf("row %d = %+v, want gap %d in batch %s", i, r, wantGap, batchID)
		}
	}
	if want := pace.Window.Next(tuesday); rows[0].NextAttemptAt == nil || !rows[0].NextAttemptAt.Equal(want) {
		t.Fatalf("the first row is due at %v, want %v", rows[0].NextAttemptAt, want)
	}
	if rows[1].NextAttemptAt != nil || rows[2].NextAttemptAt != nil {
		t.Fatalf("the rows after the first have no time yet: %v %v", rows[1].NextAttemptAt, rows[2].NextAttemptAt)
	}
	var gapMin, gapMax int
	var workspace, window string
	if err := st.DB().QueryRowContext(t.Context(), `SELECT gap_min_ms, gap_max_ms, workspace_id, COALESCE(window_json,'') FROM outbox_batches WHERE id=?`, batchID).
		Scan(&gapMin, &gapMax, &workspace, &window); err != nil || gapMin != 30000 || gapMax != 90000 || workspace != "ws1" ||
		window != `{"days":["mon","tue","wed","thu","fri"],"from":"08:00","to":"18:00","time_zone":"America/Sao_Paulo"}` {
		t.Fatalf("the batch keeps the pace: %d %d %q %s (err %v)", gapMin, gapMax, workspace, window, err)
	}

	// Only the first row is due.
	sendDue(t, ob, c)
	if snd.calls != 1 || getRow(t, ob, rows[0].ID).Status != outbox.StatusSent ||
		getRow(t, ob, rows[1].ID).Status != outbox.StatusPending || getRow(t, ob, rows[2].ID).Status != outbox.StatusPending {
		t.Fatalf("calls %d: want only the first row sent", snd.calls)
	}
	// The send of the head is the last send of the batch. The next head waits one gap after it.
	if at := lastAt(t, st, batchID); !at.Valid || !store.ParseTS(at.String).Equal(tuesday) {
		t.Fatalf("last_at = %v, want the time of the send", at)
	}
	sendDue(t, ob, c)
	second := getRow(t, ob, rows[1].ID)
	if snd.calls != 1 || second.Status != outbox.StatusPending || second.NextAttemptAt == nil || !second.NextAttemptAt.Equal(tuesday.Add(time.Minute)) {
		t.Fatalf("at the time of the send: calls %d, second row due at %v; want no send and the time one gap later", snd.calls, second.NextAttemptAt)
	}
	if _, _, err := ob.EnqueueBatch(t.Context(), pace, nil); err == nil {
		t.Fatal("a batch with no row is an error")
	}
}

// TestBatchGap: the row after a send waits for its gap from that send.
func TestBatchGap(t *testing.T) {
	t.Parallel()
	snd := &scripted{}
	ob, _ := newService(t, snd)
	c := &clock{now: tuesday}
	ob.WithClock(c.at).WithRand(half)
	_, rows := enqueueBatch(t, ob, gapPace(t), "m1", "m2")

	sendDue(t, ob, c)
	if snd.calls != 1 || getRow(t, ob, rows[0].ID).Status != outbox.StatusSent {
		t.Fatalf("calls %d: want the first row sent", snd.calls)
	}
	c.set(tuesday.Add(time.Minute - time.Second))
	sendDue(t, ob, c)
	second := getRow(t, ob, rows[1].ID)
	if snd.calls != 1 || second.Status != outbox.StatusPending || second.NextAttemptAt == nil || !second.NextAttemptAt.Equal(tuesday.Add(time.Minute)) {
		t.Fatalf("at +59 s: calls %d, second row %+v; want no send and the time at +60 s", snd.calls, second)
	}
	c.set(tuesday.Add(time.Minute))
	sendDue(t, ob, c)
	if snd.calls != 2 || getRow(t, ob, rows[1].ID).Status != outbox.StatusSent {
		t.Fatalf("at +60 s: calls %d, second row %+v; want it sent", snd.calls, getRow(t, ob, rows[1].ID))
	}
}

// TestBatchOneAtATime: while the head sends, the second row of the batch
// is not claimed, and "send now" on it keeps it pending.
func TestBatchOneAtATime(t *testing.T) {
	t.Parallel()
	snd := &gate{release: make(chan struct{})}
	ob, _ := newService(t, snd)
	c := &clock{now: tuesday}
	ob.WithClock(c.at)
	pace, err := (outbox.PaceSpec{GapMin: "0s"}).Parse("")
	if err != nil {
		t.Fatal(err)
	}
	batchID, rows := enqueueBatch(t, ob, pace, "m1", "m2")
	ctx := t.Context()
	done := make(chan error, 1)
	go func() { done <- ob.SendDue(ctx, tuesday) }()
	waittest.Until(t, "the head is sending", func() bool { return getRow(t, ob, rows[0].ID).Status == outbox.StatusSending })

	if err := ob.SendDue(ctx, tuesday); err != nil {
		t.Fatal(err)
	}
	second, err := ob.SendNow(ctx, rows[1].ID)
	if snd.sent() != 1 || err != nil || second.Status != outbox.StatusPending || second.BatchID != batchID {
		t.Fatalf("while the head sends: calls %d, second row %+v (err %v); want 1 call and the row pending", snd.sent(), second, err)
	}
	close(snd.release)
	if err := <-done; err != nil {
		t.Fatal(err)
	}

	sendDue(t, ob, c)
	if snd.sent() != 2 || getRow(t, ob, rows[0].ID).Status != outbox.StatusSent || getRow(t, ob, rows[1].ID).Status != outbox.StatusSent {
		t.Fatalf("after the head: calls %d; want the second row sent", snd.sent())
	}
}

// TestBatchWindowDefers: a row of a batch goes out only inside the window.
func TestBatchWindowDefers(t *testing.T) {
	t.Parallel()
	sao, err := time.LoadLocation("America/Sao_Paulo")
	if err != nil {
		t.Fatal(err)
	}
	at := func(day, hour, min, sec int) time.Time { return time.Date(2026, 12, day, hour, min, sec, 0, sao) }

	t.Run("outside the window", func(t *testing.T) {
		t.Parallel()
		snd := &scripted{}
		ob, _ := newService(t, snd)
		saturday := at(19, 12, 0, 0)
		c := &clock{now: saturday}
		ob.WithClock(c.at)
		_, rows := enqueueBatch(t, ob, weekPace(t), "m1", "m2")
		if first := getRow(t, ob, rows[0].ID); first.NextAttemptAt == nil || !first.NextAttemptAt.Equal(at(21, 8, 0, 0)) {
			t.Fatalf("the first row is due at %v, want Monday 08:00", first.NextAttemptAt)
		}
		sendDue(t, ob, c)
		if snd.calls != 0 || getRow(t, ob, rows[0].ID).Status != outbox.StatusPending {
			t.Fatalf("on Saturday: calls %d; want no send", snd.calls)
		}
		c.set(at(21, 7, 59, 0))
		sendDue(t, ob, c)
		if snd.calls != 0 {
			t.Fatalf("before the window: calls %d; want no send", snd.calls)
		}
		c.set(at(21, 8, 0, 0))
		sendDue(t, ob, c)
		if snd.calls != 1 || getRow(t, ob, rows[0].ID).Status != outbox.StatusSent {
			t.Fatalf("at the start of the window: calls %d; want the first row sent", snd.calls)
		}
	})

	t.Run("a gap past the end of the window", func(t *testing.T) {
		t.Parallel()
		snd := &scripted{}
		ob, _ := newService(t, snd)
		c := &clock{now: at(21, 17, 59, 30)} // Monday, 30 s before the window closes
		ob.WithClock(c.at).WithRand(half)
		_, rows := enqueueBatch(t, ob, weekPace(t), "m1", "m2")
		sendDue(t, ob, c)
		if snd.calls != 1 || getRow(t, ob, rows[0].ID).Status != outbox.StatusSent {
			t.Fatalf("calls %d; want the first row sent inside the window", snd.calls)
		}
		// The gap of the second row ends after the window: it waits for the next one.
		c.set(at(21, 18, 0, 31))
		sendDue(t, ob, c)
		second := getRow(t, ob, rows[1].ID)
		if snd.calls != 1 || second.Status != outbox.StatusPending || second.NextAttemptAt == nil || !second.NextAttemptAt.Equal(at(22, 8, 0, 0)) {
			t.Fatalf("after the window: calls %d, second row due at %v; want no send and Tuesday 08:00", snd.calls, second.NextAttemptAt)
		}
		c.set(at(22, 7, 59, 0))
		sendDue(t, ob, c)
		if snd.calls != 1 {
			t.Fatalf("before the next window: calls %d; want no send", snd.calls)
		}
		c.set(at(22, 8, 0, 0))
		sendDue(t, ob, c)
		if snd.calls != 2 || getRow(t, ob, rows[1].ID).Status != outbox.StatusSent {
			t.Fatalf("at the next window: calls %d; want the second row sent", snd.calls)
		}
	})
}

// TestBatchCancelHeadMovesOn: a canceled head sets no last send time. The
// next row becomes the head and does not wait for the gap.
func TestBatchCancelHeadMovesOn(t *testing.T) {
	t.Parallel()
	snd := &scripted{}
	ob, st := newService(t, snd)
	sao, err := time.LoadLocation("America/Sao_Paulo")
	if err != nil {
		t.Fatal(err)
	}
	c := &clock{now: time.Date(2026, 12, 19, 12, 0, 0, 0, sao)} // Saturday: the head waits for Monday
	ob.WithClock(c.at).WithRand(half)
	batchID, rows := enqueueBatch(t, ob, weekPace(t), "m1", "m2", "m3")

	canceled, err := ob.Cancel(t.Context(), rows[0].ID)
	if err != nil || canceled.Status != outbox.StatusCanceled {
		t.Fatalf("cancel the head = %+v, %v", canceled, err)
	}
	if at := lastAt(t, st, batchID); at.Valid {
		t.Fatalf("a cancel sets last_at %v; want no time", at)
	}
	c.set(time.Date(2026, 12, 21, 8, 0, 0, 0, sao))
	sendDue(t, ob, c)
	if snd.calls != 1 || getRow(t, ob, rows[1].ID).Status != outbox.StatusSent {
		t.Fatalf("after the cancel: calls %d, second row %+v; want it sent with no wait for the gap", snd.calls, getRow(t, ob, rows[1].ID))
	}
	if at := lastAt(t, st, batchID); !at.Valid || !store.ParseTS(at.String).Equal(c.at()) {
		t.Fatalf("last_at = %v, want the time of the send of the second row", at)
	}
	// The third row waits for its own gap after that send.
	c.set(c.at().Add(time.Minute - time.Second))
	sendDue(t, ob, c)
	if snd.calls != 1 {
		t.Fatalf("one gap minus one second after the send: calls %d; want 1", snd.calls)
	}
	c.set(c.at().Add(time.Second))
	sendDue(t, ob, c)
	if snd.calls != 2 || getRow(t, ob, rows[2].ID).Status != outbox.StatusSent {
		t.Fatalf("one gap after the send: calls %d; want the third row sent", snd.calls)
	}
}

// TestBatchFailedHeadMovesOn: a failed head counts as a send for the gap,
// and the next row goes after the gap.
func TestBatchFailedHeadMovesOn(t *testing.T) {
	t.Parallel()
	snd := &scripted{errs: []error{outbox.Permanent{Err: errors.New("no channel")}}}
	ob, st := newService(t, snd)
	c := &clock{now: tuesday}
	ob.WithClock(c.at).WithRand(half)
	batchID, rows := enqueueBatch(t, ob, gapPace(t), "m1", "m2")

	sendDue(t, ob, c)
	if first := getRow(t, ob, rows[0].ID); snd.calls != 1 || first.Status != outbox.StatusFailed || first.ErrorMessage != "no channel" {
		t.Fatalf("calls %d, head %+v; want it failed on the first attempt", snd.calls, first)
	}
	if at := lastAt(t, st, batchID); !at.Valid || !store.ParseTS(at.String).Equal(tuesday) {
		t.Fatalf("a failed attempt sets last_at %v; want the time of the attempt", at)
	}
	c.set(tuesday.Add(time.Minute - time.Second))
	sendDue(t, ob, c)
	if snd.calls != 1 {
		t.Fatalf("at +59 s: calls %d; want 1: the next row waits for its gap", snd.calls)
	}
	c.set(tuesday.Add(time.Minute))
	sendDue(t, ob, c)
	if snd.calls != 2 || getRow(t, ob, rows[1].ID).Status != outbox.StatusSent {
		t.Fatalf("at +60 s: calls %d, second row %+v; want it sent", snd.calls, getRow(t, ob, rows[1].ID))
	}
}

// TestEnqueueBatchDedupe: a second batch with the same keys writes no row
// and gives the stored rows. Prune deletes a batch that has no row.
func TestEnqueueBatchDedupe(t *testing.T) {
	t.Parallel()
	snd := &scripted{}
	ob, st := newService(t, snd)
	ctx := t.Context()
	pace := outbox.Pace{GapMin: time.Minute, GapMax: time.Minute}
	first, rows := enqueueBatch(t, ob, pace, "m1", "m2")

	second, again := enqueueBatch(t, ob, pace, "m1", "m2")
	if second == first || len(again) != 2 {
		t.Fatalf("second batch %q gives %d rows", second, len(again))
	}
	for i := range again {
		if again[i].ID != rows[i].ID || again[i].BatchID != first {
			t.Fatalf("row %d of the second batch = %+v, want the stored row %s of batch %s", i, again[i], rows[i].ID, first)
		}
	}
	// One stored key and one new key: only the new key makes a row. The gap follows the place in the list.
	third, mixed := enqueueBatch(t, ob, pace, "m2", "m3")
	if len(mixed) != 2 || mixed[0].ID != rows[1].ID || mixed[0].BatchID != first || mixed[1].BatchID != third || mixed[1].GapMS != int64(time.Minute/time.Millisecond) {
		t.Fatalf("the mixed batch = %+v", mixed)
	}
	var n int
	if err := st.DB().QueryRowContext(ctx, `SELECT count(*) FROM outbox`).Scan(&n); err != nil || n != 3 || topics(t, st, "outbox.queued") != 3 {
		t.Fatalf("%d rows and %d queued frames (err %v); want 3 new rows", n, topics(t, st, "outbox.queued"), err)
	}
	if err := ob.Prune(ctx, tuesday.Add(31*24*time.Hour)); err != nil {
		t.Fatal(err)
	}
	var left []string
	rs, err := st.DB().QueryContext(ctx, `SELECT id FROM outbox_batches ORDER BY id`)
	if err != nil {
		t.Fatal(err)
	}
	for rs.Next() {
		var id string
		if err := rs.Scan(&id); err != nil {
			t.Fatal(err)
		}
		left = append(left, id)
	}
	if err := rs.Close(); err != nil || !slices.Equal(left, []string{first, third}) {
		t.Fatalf("batches after the prune = %v (err %v); want %v: the empty batch is gone", left, err, []string{first, third})
	}
}

// TestListFilterBatch: the batch filter gives only the rows of one batch,
// and the cursor pages them.
func TestListFilterBatch(t *testing.T) {
	t.Parallel()
	ob, _ := newService(t, &scripted{})
	ctx := t.Context()
	a, aRows := enqueueBatch(t, ob, outbox.Pace{}, "a1", "a2", "a3")
	b, _ := enqueueBatch(t, ob, outbox.Pace{}, "b1", "b2")
	plain := enqueue(t, ob, "plain")
	if plain.BatchID != "" {
		t.Fatalf("a row alone has a batch: %+v", plain)
	}
	page, next, err := ob.List(ctx, outbox.Filter{Batch: a, Limit: 2})
	if err != nil || len(page) != 2 || next == "" || page[0].ID != aRows[2].ID || page[1].ID != aRows[1].ID {
		t.Fatalf("page 1 = %+v next %q err %v", page, next, err)
	}
	page, next, err = ob.List(ctx, outbox.Filter{Batch: a, Limit: 2, Cursor: next})
	if err != nil || len(page) != 1 || next != "" || page[0].ID != aRows[0].ID {
		t.Fatalf("page 2 = %+v next %q err %v", page, next, err)
	}
	if page, _, err = ob.List(ctx, outbox.Filter{Batch: b}); err != nil || len(page) != 2 || page[0].BatchID != b || page[1].BatchID != b {
		t.Fatalf("batch b = %+v err %v", page, err)
	}
	if page, _, _ = ob.List(ctx, outbox.Filter{Batch: "no-such-batch"}); len(page) != 0 {
		t.Fatalf("an unknown batch gives %+v", page)
	}
}

// TestAttemptEmitsSending proves that each status change of a row emits a
// frame: the claim gives outbox.sending before outbox.sent, and a stale
// claim that the sweep frees gives outbox.queued.
func TestAttemptEmitsSending(t *testing.T) {
	t.Parallel()
	ob, st := newService(t, &scripted{})
	ctx := t.Context()
	now := time.Now()
	r := enqueue(t, ob, "")
	if err := ob.SendDue(ctx, now); err != nil {
		t.Fatal(err)
	}
	if got := rowFrames(t, st, r.ID); !slices.Equal(got, []string{"outbox.queued/1", "outbox.sending/2", "outbox.sent/3"}) {
		t.Fatalf("frames of a sent row = %v", got)
	}
	if got := getRow(t, ob, r.ID); got.Status != outbox.StatusSent || got.Revision != 3 {
		t.Fatalf("row %+v", got)
	}
	// A crash left this row sending with an old claim.
	stale := enqueue(t, ob, "")
	if _, err := st.DB().ExecContext(ctx, `UPDATE outbox SET status='sending', claimed_at=? WHERE id=?`,
		now.Add(-3*time.Minute).UTC().Format("2006-01-02T15:04:05.000Z07:00"), stale.ID); err != nil {
		t.Fatal(err)
	}
	if err := ob.SendDue(ctx, now); err != nil {
		t.Fatal(err)
	}
	if got := rowFrames(t, st, stale.ID); !slices.Equal(got, []string{"outbox.queued/1", "outbox.queued/2", "outbox.sending/3", "outbox.sent/4"}) {
		t.Fatalf("frames of the freed row = %v", got)
	}
	if got := getRow(t, ob, stale.ID); got.Status != outbox.StatusSent || got.Revision != 4 {
		t.Fatalf("row %+v", got)
	}
}

// rowFrames lists the topic and the revision of each frame of one outbox
// row, oldest first.
func rowFrames(t *testing.T, st *store.Store, id string) []string {
	t.Helper()
	rows, err := st.DB().QueryContext(t.Context(), `SELECT topic, revision FROM event_log WHERE entity='outbox' AND entity_id=? ORDER BY seq`, id)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = rows.Close() }()
	var out []string
	for rows.Next() {
		var topic string
		var rev int64
		if err := rows.Scan(&topic, &rev); err != nil {
			t.Fatal(err)
		}
		out = append(out, fmt.Sprintf("%s/%d", topic, rev))
	}
	return out
}

func newService(t *testing.T, snd outbox.Sender) (*outbox.Service, *store.Store) {
	t.Helper()
	st, err := storetest.OpenPath(filepath.Join(t.TempDir(), "o.db"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = st.Close() })
	ob := outbox.New(st)
	ob.Register(outbox.KindChannel, snd, policy)
	return ob, st
}

func enqueue(t *testing.T, ob *outbox.Service, dedupe string) outbox.Row {
	t.Helper()
	r, err := ob.Enqueue(t.Context(), outbox.Row{
		Kind: outbox.KindChannel, Purpose: outbox.PurposeReply, WorkspaceID: "ws1",
		Instance: "telegram", Room: "chat1", Body: "hello", DedupeKey: dedupe,
	})
	if err != nil {
		t.Fatal(err)
	}
	return r
}

func topics(t *testing.T, st *store.Store, topic string) int {
	t.Helper()
	got, err := st.ListBusWith(t.Context(), store.ListBusOpts{Topics: []string{topic}, Limit: 100})
	if err != nil {
		t.Fatal(err)
	}
	return len(got)
}

func enqueueHeld(t *testing.T, ob *outbox.Service) outbox.Row {
	t.Helper()
	r, err := ob.Enqueue(t.Context(), outbox.Row{
		Kind: outbox.KindChannel, Purpose: outbox.PurposeReply, WorkspaceID: "ws1",
		Instance: "email", Room: "chat1", Body: "hello", HoldReason: outbox.HoldNotInContacts,
	})
	if err != nil {
		t.Fatal(err)
	}
	return r
}

// half is a random source that always gives the middle: 60 s for 30 s to 90 s.
func half(n int64) int64 { return n / 2 }

// weekPace is the pace of the outreach job: a gap from 30 s to 90 s, and
// the work window of São Paulo.
func weekPace(t *testing.T) outbox.Pace {
	t.Helper()
	p, err := (outbox.PaceSpec{
		GapMin: "30s", GapMax: "90s",
		Window: &outbox.WindowSpec{Days: []string{"mon", "tue", "wed", "thu", "fri"}, From: "08:00", To: "18:00", TimeZone: "America/Sao_Paulo"},
	}).Parse("")
	if err != nil {
		t.Fatal(err)
	}
	return p
}

// gapPace is a gap from 30 s to 90 s with no window.
func gapPace(t *testing.T) outbox.Pace {
	t.Helper()
	p, err := (outbox.PaceSpec{GapMin: "30s", GapMax: "90s"}).Parse("")
	if err != nil {
		t.Fatal(err)
	}
	return p
}

// enqueueBatch writes one mail row for each key and returns the batch id
// and the rows in order.
func enqueueBatch(t *testing.T, ob *outbox.Service, p outbox.Pace, keys ...string) (string, []outbox.Row) {
	t.Helper()
	rows := make([]outbox.Row, len(keys))
	for i, k := range keys {
		rows[i] = outbox.Row{
			Kind: outbox.KindChannel, Purpose: outbox.PurposeSend, WorkspaceID: "ws1",
			Instance: "telegram", Room: "chat1", Body: k, DedupeKey: k,
		}
	}
	id, out, err := ob.EnqueueBatch(t.Context(), p, rows)
	if err != nil {
		t.Fatal(err)
	}
	return id, out
}

func getRow(t *testing.T, ob *outbox.Service, id string) outbox.Row {
	t.Helper()
	r, err := ob.Get(t.Context(), id)
	if err != nil {
		t.Fatal(err)
	}
	return r
}

// lastAt is the time of the last send of a batch.
func lastAt(t *testing.T, st *store.Store, batch string) sql.NullString {
	t.Helper()
	var at sql.NullString
	if err := st.DB().QueryRowContext(t.Context(), `SELECT last_at FROM outbox_batches WHERE id=?`, batch).Scan(&at); err != nil {
		t.Fatal(err)
	}
	return at
}

// sendDue runs one tick of the worker at the time of the clock.
func sendDue(t *testing.T, ob *outbox.Service, c *clock) {
	t.Helper()
	if err := ob.SendDue(t.Context(), c.at()); err != nil {
		t.Fatal(err)
	}
}
