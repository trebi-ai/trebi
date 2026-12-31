package channels_test

import (
	"context"
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/oklog/ulid/v2"

	"github.com/trebi-ai/trebi/internal/alerts"
	"github.com/trebi-ai/trebi/internal/channels"
	"github.com/trebi-ai/trebi/internal/connectors"
	"github.com/trebi-ai/trebi/internal/connectors/manifest"
	"github.com/trebi-ai/trebi/internal/connectors/protocol"
	"github.com/trebi-ai/trebi/internal/contacts"
	"github.com/trebi-ai/trebi/internal/conversations"
	"github.com/trebi-ai/trebi/internal/journal"
	"github.com/trebi-ai/trebi/internal/outbox"
	"github.com/trebi-ai/trebi/internal/questions"
	"github.com/trebi-ai/trebi/internal/store"
	"github.com/trebi-ai/trebi/internal/storetest"
	"github.com/trebi-ai/trebi/internal/workspaces"
)

// call is one request the fake sessions received.
type call struct {
	Instance string
	Method   string
	Params   any
}

// fakeSessions is the channel view of a connectors service with no process.
type fakeSessions struct {
	mu       sync.Mutex
	channels map[string]bool
	features map[string][]string
	limits   map[string]manifest.Limits
	errs     map[string]error  // instance → error of every call
	slugs    map[string]string // slug → connection id; "" is turned off
	info     map[string]connectors.ChannelInfo
	rooms    map[string]protocol.Room       // room id → answer of rooms/get
	files    map[string]protocol.Attachment // attachment id → answer of attachments/get
	calls    []call
}

func (f *fakeSessions) Call(_ context.Context, instance, method string, params, result any) error {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.calls = append(f.calls, call{instance, method, params})
	if err := f.errs[instance]; err != nil {
		return err
	}
	switch r := result.(type) {
	case *protocol.AttachmentResult:
		a, ok := f.files[params.(protocol.AttachmentGetParams).AttachmentID]
		if !ok {
			return errors.New("file not found")
		}
		r.Attachment = a
	case *protocol.SendResult:
		r.MessageID = "m" + ulid.Make().String()
	case *protocol.RoomResult:
		switch p := params.(type) {
		case protocol.RoomOpenParams:
			r.Room.ID = "room-of-" + p.User
		case protocol.RoomParams:
			room, ok := f.rooms[p.Room]
			if !ok {
				return errors.New("room not found")
			}
			r.Room = room
		}
	}
	return nil
}

func (f *fakeSessions) Features(instance string) []string {
	f.mu.Lock()
	defer f.mu.Unlock()
	return f.features[instance]
}

func (f *fakeSessions) Limits(instance string) manifest.Limits {
	f.mu.Lock()
	defer f.mu.Unlock()
	return f.limits[instance]
}

// ConnectionFor maps a known slug to its id; any other ref is its own id.
func (f *fakeSessions) ConnectionFor(ref, _ string) string {
	f.mu.Lock()
	defer f.mu.Unlock()
	if id, ok := f.slugs[ref]; ok {
		return id
	}
	return ref
}

// SlugOf maps a known id back to its slug; any other id is its own slug.
func (f *fakeSessions) SlugOf(id string) string {
	f.mu.Lock()
	defer f.mu.Unlock()
	for slug, cid := range f.slugs {
		if cid == id {
			return slug
		}
	}
	return id
}

func (f *fakeSessions) ChannelInfo(ref string) connectors.ChannelInfo {
	f.mu.Lock()
	defer f.mu.Unlock()
	return f.info[ref]
}

func (f *fakeSessions) IsChannel(name string) bool {
	f.mu.Lock()
	defer f.mu.Unlock()
	return f.channels[name]
}

func (f *fakeSessions) fail(instance string, err error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.errs[instance] = err
}

// count returns the calls of one method.
func (f *fakeSessions) count(method string) []call {
	f.mu.Lock()
	defer f.mu.Unlock()
	var out []call
	for _, c := range f.calls {
		if c.Method == method {
			out = append(out, c)
		}
	}
	return out
}

type fixture struct {
	t     *testing.T
	dir   string
	st    *store.Store
	convs *conversations.Service
	sess  *fakeSessions
	ob    *outbox.Service
	svc   *channels.Service
	gate  *fakeGate
}

func newFixture(t *testing.T) *fixture {
	t.Helper()
	dir := t.TempDir()
	st, err := storetest.OpenPath(filepath.Join(dir, "trebi.db"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = st.Close() })
	convs := conversations.New(st)
	sess := &fakeSessions{
		channels: map[string]bool{}, features: map[string][]string{},
		limits: map[string]manifest.Limits{}, errs: map[string]error{},
		slugs: map[string]string{}, info: map[string]connectors.ChannelInfo{}, rooms: map[string]protocol.Room{},
	}
	ob := outbox.New(st)
	gate := &fakeGate{decision: contacts.DecisionSend}
	svc := channels.New(st, ob, sess, convs, gate)
	ob.Register(outbox.KindChannel, svc, outbox.Policy{Base: 5 * time.Second, Max: 5 * time.Minute, Attempts: 5})
	return &fixture{t: t, dir: dir, st: st, convs: convs, sess: sess, ob: ob, svc: svc, gate: gate}
}

func (f *fixture) conv(workspace string) string {
	f.t.Helper()
	c, err := f.convs.Create(context.Background(), conversations.CreateOpts{
		Workspace: workspace, OriginChannel: "cli",
	})
	if err != nil {
		f.t.Fatal(err)
	}
	return c.ID
}

// addChannel registers a channel connector. A non-nil err fails each call.
func (f *fixture) addChannel(name string, err error) {
	f.sess.mu.Lock()
	f.sess.channels[name] = true
	f.sess.mu.Unlock()
	f.sess.fail(name, err)
}

func (f *fixture) userMsg(convID, channelType, ref, text string) {
	f.t.Helper()
	f.insertMsg(ulid.Make().String(), convID, "user", channelType, ref, text, "", false)
}

func (f *fixture) assistantMsg(convID, runID, text string) {
	f.t.Helper()
	f.insertMsg(ulid.Make().String(), convID, "assistant", "", "", text, runID, true)
}

func (f *fixture) insertMsg(id, convID, role, channelType, ref, text, runID string, turn bool) {
	f.t.Helper()
	var run any
	if runID != "" {
		run = runID
	}
	var turnIdx any
	if turn {
		turnIdx = 1
	}
	_, err := f.st.DB().Exec(`INSERT INTO conversation_messages
		(id, conversation_id, role, connector, room, text, run_id, turn_index, created_at)
		VALUES (?,?,?,?,?,?,?,?,?)`,
		id, convID, role, channelType, ref, text, run, turnIdx,
		time.Now().UTC().Format(time.RFC3339Nano))
	if err != nil {
		f.t.Fatal(err)
	}
}

// TestSendRepliesRunAndSession: one outbox row per assistant turn, for a run
// and for the assistant session, and the message id keeps it unique.
func TestSendRepliesRunAndSession(t *testing.T) {
	t.Parallel()
	f := newFixture(t)
	f.addChannel("telegram", nil)
	ctx := context.Background()

	runConv := f.conv("ws1")
	f.userMsg(runConv, "telegram", "chat1", "hello")
	f.assistantMsg(runConv, "r1", "the answer")
	if err := f.svc.SendReplies(ctx, runConv, "r1"); err != nil {
		t.Fatal(err)
	}
	if err := f.svc.SendReplies(ctx, runConv, "r1"); err != nil {
		t.Fatal(err) // the message id dedupes a second write
	}
	rows, err := f.list(ctx, runConv)
	if err != nil {
		t.Fatal(err)
	}
	if len(rows) != 1 {
		t.Fatalf("run outbox rows = %d, want 1", len(rows))
	}
	if rows[0].Body != "the answer" || rows[0].Room != "chat1" || rows[0].Instance != "telegram" {
		t.Fatalf("run row %+v", rows[0])
	}
	if rows[0].WorkspaceID != "ws1" || rows[0].RunID != "r1" {
		t.Fatalf("run row workspace/run %+v", rows[0])
	}

	// The assistant session has run_id NULL.
	sessionConv := f.conv("ws1")
	f.userMsg(sessionConv, "telegram", "chat2", "ping")
	f.assistantMsg(sessionConv, "", "pong")
	if err := f.svc.SendReplies(ctx, sessionConv, ""); err != nil {
		t.Fatal(err)
	}
	rows, err = f.list(ctx, sessionConv)
	if err != nil {
		t.Fatal(err)
	}
	if len(rows) != 1 || rows[0].Body != "pong" || rows[0].RunID != "" {
		t.Fatalf("session row %+v", rows)
	}

	// A conversation whose last user message is not a channel connector is
	// left alone.
	plain := f.conv("ws1")
	f.userMsg(plain, "", "", "hi")
	f.assistantMsg(plain, "", "reply")
	if err := f.svc.SendReplies(ctx, plain, ""); err != nil {
		t.Fatal(err)
	}
	if rows, _ = f.list(ctx, plain); len(rows) != 0 {
		t.Fatalf("plain conversation got %+v", rows)
	}
}

// TestSendRepliesOneRowPerBlock: each text block after the last user message
// is its own row, keyed by the message id. A second call adds nothing, a new
// block adds one row, and a turn with no text never repeats an older answer.
func TestSendRepliesOneRowPerBlock(t *testing.T) {
	t.Parallel()
	f := newFixture(t)
	f.addChannel("telegram", nil)
	ctx := context.Background()

	convID := f.conv("ws1")
	f.userMsg(convID, "telegram", "chat1", "first question")
	f.assistantMsg(convID, "", "old answer")
	f.userMsg(convID, "telegram", "chat1", "second question")
	f.sessionMsg(convID, 2, "_Let me check._")
	f.sessionMsg(convID, 2, "   ")
	f.sessionMsg(convID, 2, "Still looking.")
	f.sessionMsg(convID, 2, "Final answer.")
	for range 2 {
		if err := f.svc.SendReplies(ctx, convID, ""); err != nil {
			t.Fatal(err)
		}
	}
	bodies := func() []string {
		rows, err := f.list(ctx, convID)
		if err != nil {
			t.Fatal(err)
		}
		out := make([]string, len(rows))
		for i, r := range rows {
			out[len(rows)-1-i] = r.Body // List is newest first
		}
		return out
	}
	if got := bodies(); !slices.Equal(got, []string{"_Let me check._", "Still looking.", "Final answer."}) {
		t.Fatalf("bodies = %q", got)
	}
	msgs, err := f.convs.AssistantRowsAfter(ctx, convID, "", "")
	if err != nil {
		t.Fatal(err)
	}
	keys := map[string]bool{}
	for _, m := range msgs {
		keys[m.ID] = true
	}
	rows, _ := f.list(ctx, convID)
	for _, r := range rows {
		if !keys[r.DedupeKey] {
			t.Fatalf("dedupe key %q is not a message id", r.DedupeKey)
		}
	}

	f.sessionMsg(convID, 2, "One more thing.")
	if err := f.svc.SendReplies(ctx, convID, ""); err != nil {
		t.Fatal(err)
	}
	if got := bodies(); len(got) != 4 || got[3] != "One more thing." {
		t.Fatalf("after a new block: %q", got)
	}

	// A tool-only turn writes no text: no row, and no old answer.
	toolOnly := f.conv("ws1")
	f.userMsg(toolOnly, "telegram", "chat2", "first")
	f.assistantMsg(toolOnly, "", "answer one")
	f.userMsg(toolOnly, "telegram", "chat2", "run the tool")
	if err := f.svc.SendReplies(ctx, toolOnly, ""); err != nil {
		t.Fatal(err)
	}
	if rows, _ := f.list(ctx, toolOnly); len(rows) != 0 {
		t.Fatalf("tool-only turn got %+v", rows)
	}
}

// TestDeliverSupersededReply: a reply row is canceled when a later row of the
// same conversation is already sent. Other rows send.
func TestDeliverSupersededReply(t *testing.T) {
	t.Parallel()
	cases := []struct {
		name       string
		laterSent  bool
		purpose    outbox.Purpose
		wantCancel bool
	}{
		{"later row sent", true, outbox.PurposeReply, true},
		{"later row pending", false, outbox.PurposeReply, false},
		{"not a reply", true, outbox.PurposeSend, false},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			f := newFixture(t)
			f.addChannel("telegram", nil)
			ctx := context.Background()
			convID := f.conv("ws1")
			early, err := f.ob.Enqueue(ctx, outbox.Row{
				Kind: outbox.KindChannel, Purpose: tc.purpose, WorkspaceID: "ws1",
				Instance: "telegram", Room: "chat1", Body: "early", ConversationID: convID, DedupeKey: "a",
			})
			if err != nil {
				t.Fatal(err)
			}
			late, err := f.ob.Enqueue(ctx, outbox.Row{
				Kind: outbox.KindChannel, Purpose: outbox.PurposeReply, WorkspaceID: "ws1",
				Instance: "telegram", Room: "chat1", Body: "late", ConversationID: convID, DedupeKey: "b",
			})
			if err != nil {
				t.Fatal(err)
			}
			if tc.laterSent {
				if _, err := f.ob.SendNow(ctx, late.ID); err != nil {
					t.Fatal(err)
				}
			}
			got, err := f.ob.SendNow(ctx, early.ID)
			if err != nil {
				t.Fatal(err)
			}
			if tc.wantCancel {
				if got.Status != outbox.StatusCanceled || got.ErrorMessage != "superseded" {
					t.Fatalf("row %+v, want canceled superseded", got)
				}
				for _, c := range f.sess.count(protocol.MethodMessagesSend) {
					if c.Params.(protocol.SendParams).Text == "early" {
						t.Fatal("superseded row was sent")
					}
				}
				if n := f.openItems("outbox/" + early.ID); n != 0 {
					t.Fatalf("superseded row opened %d alerts", n)
				}
				return
			}
			if got.Status != outbox.StatusSent {
				t.Fatalf("row %+v, want sent", got)
			}
		})
	}
}

// TestDeliverSendsParts: the reply goes to the room in parts of max_text,
// each with its own key, in the preferred format.
func TestDeliverSendsParts(t *testing.T) {
	t.Parallel()
	f := newFixture(t)
	f.addChannel("telegram", nil)
	f.sess.limits["telegram"] = manifest.Limits{MaxText: 10, Formats: []string{"text", "markdown"}}
	ctx := context.Background()

	convID := f.conv("ws1")
	f.userMsg(convID, "telegram", "chat1", "hello")
	f.assistantMsg(convID, "r1", "first part\n\nsecond")
	if err := f.svc.SendReplies(ctx, convID, "r1"); err != nil {
		t.Fatal(err)
	}
	if err := f.ob.SendDue(ctx, time.Now()); err != nil {
		t.Fatal(err)
	}
	row := f.onlyOutbox(ctx, convID)
	if row.Status != outbox.StatusSent || row.SentAt == nil {
		t.Fatalf("sent row %+v", row)
	}
	sends := f.sess.count(protocol.MethodMessagesSend)
	if len(sends) != 2 {
		t.Fatalf("sends %+v", sends)
	}
	// A reaction to each part finds the one answer.
	var refs, answers int
	if err := f.st.DB().QueryRow(`SELECT COUNT(*), COUNT(DISTINCT r.message_id) FROM conversation_message_refs r
		JOIN conversation_messages m ON m.id=r.message_id AND m.role='assistant' WHERE r.room='chat1'`).Scan(&refs, &answers); err != nil {
		t.Fatal(err)
	}
	if refs != 2 || answers != 1 {
		t.Fatalf("%d channel ids of %d answers, want 2 of 1", refs, answers)
	}
	for i, want := range []string{"first part", "second"} {
		p := sends[i].Params.(protocol.SendParams)
		if p.Text != want || p.Room != "chat1" || p.Format != "markdown" || p.Key != row.ID+":"+string(rune('1'+i)) {
			t.Fatalf("part %d %+v", i, p)
		}
	}
}

// TestDeliverErrorCodes: auth_required holds the row, rate_limited waits at
// least retry_after, and not_found fails at once.
func TestDeliverErrorCodes(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	limited := protocol.NewError(protocol.CodeRateLimited, "slow down")
	limited.RetryAfter = time.Minute
	cases := map[string]struct {
		err   error
		check func(t *testing.T, r outbox.Row, t0 time.Time)
	}{
		"auth": {protocol.NewError(protocol.CodeAuthRequired, "log in"), func(t *testing.T, r outbox.Row, _ time.Time) {
			if r.Status != outbox.StatusPending || r.HoldReason != outbox.HoldAuthRequired || r.Attempts != 0 {
				t.Fatalf("held row %+v", r)
			}
		}},
		"rate": {limited, func(t *testing.T, r outbox.Row, t0 time.Time) {
			if r.NextAttemptAt == nil || r.NextAttemptAt.Before(t0.Add(time.Minute).Truncate(time.Millisecond)) {
				t.Fatalf("rate-limited row %+v", r)
			}
		}},
		"gone": {protocol.NewError(protocol.CodeNotFound, "no room"), func(t *testing.T, r outbox.Row, _ time.Time) {
			if r.Status != outbox.StatusFailed || r.Attempts != 1 {
				t.Fatalf("failed row %+v", r)
			}
		}},
	}
	for name, tc := range cases {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			f := newFixture(t)
			f.addChannel("telegram", tc.err)
			convID := f.conv("ws1")
			f.userMsg(convID, "telegram", "chat1", "hello")
			f.assistantMsg(convID, "r1", "reply")
			if err := f.svc.SendReplies(ctx, convID, "r1"); err != nil {
				t.Fatal(err)
			}
			t0 := time.Now()
			if err := f.ob.SendDue(ctx, t0); err != nil {
				t.Fatal(err)
			}
			tc.check(t, f.onlyOutbox(ctx, convID), t0)
		})
	}

	// A held row waits until Release, then sends.
	f := newFixture(t)
	f.addChannel("telegram", protocol.NewError(protocol.CodeAuthRequired, "log in"))
	convID := f.conv("ws1")
	f.userMsg(convID, "telegram", "chat1", "hello")
	f.assistantMsg(convID, "r1", "reply")
	if err := f.svc.SendReplies(ctx, convID, "r1"); err != nil {
		t.Fatal(err)
	}
	if err := f.ob.SendDue(ctx, time.Now()); err != nil {
		t.Fatal(err)
	}
	f.sess.fail("telegram", nil)
	if err := f.ob.SendDue(ctx, time.Now().Add(time.Hour)); err != nil {
		t.Fatal(err)
	}
	if r := f.onlyOutbox(ctx, convID); r.Status != outbox.StatusPending {
		t.Fatalf("held row sent before release: %+v", r)
	}
	if n, err := f.ob.Release(ctx, "telegram"); err != nil || n != 1 {
		t.Fatalf("release %d %v", n, err)
	}
	if err := f.ob.SendDue(ctx, time.Now().Add(time.Hour)); err != nil {
		t.Fatal(err)
	}
	if r := f.onlyOutbox(ctx, convID); r.Status != outbox.StatusSent {
		t.Fatalf("released row %+v", r)
	}
}

// TestSendDueFailsAfterFiveWithInbox: five failures fail the row, emit
// channel.send_failed, and open the inbox item.
func TestSendDueFailsAfterFiveWithInbox(t *testing.T) {
	t.Parallel()
	f := newFixture(t)
	f.addChannel("telegram", errSend)
	ctx := context.Background()

	convID := f.conv("ws1")
	f.userMsg(convID, "telegram", "chat1", "hello")
	f.assistantMsg(convID, "r1", "reply")
	if err := f.svc.SendReplies(ctx, convID, "r1"); err != nil {
		t.Fatal(err)
	}
	for i := range 5 {
		if err := f.ob.SendDue(ctx, time.Now().Add(time.Duration(i)*time.Hour)); err != nil {
			t.Fatal(err)
		}
	}
	row := f.onlyOutbox(ctx, convID)
	if row.Status != outbox.StatusFailed || row.Attempts != 5 {
		t.Fatalf("failed row %+v", row)
	}

	frames, err := f.st.ListBusWith(ctx, store.ListBusOpts{Topics: []string{"outbox.failed"}, Limit: 10})
	if err != nil {
		t.Fatal(err)
	}
	if len(frames) != 1 {
		t.Fatalf("outbox.failed frames = %d, want 1", len(frames))
	}
	var attrs map[string]string
	if err := json.Unmarshal(frames[0].Attrs, &attrs); err != nil {
		t.Fatal(err)
	}
	if attrs["instance"] != "telegram" || attrs["conversation_id"] != convID || attrs["row_id"] != row.ID {
		t.Fatalf("attrs %+v", attrs)
	}

	alertSvc := alerts.New(f.st, alerts.Options{})
	alertSvc.HandleEvent(ctx, frames[0])
	if n := f.openItems("outbox/" + row.ID); n != 1 {
		t.Fatalf("inbox items = %d, want 1", n)
	}

	// A manual retry that sends resolves the item.
	f.addChannel("telegram", nil)
	if _, err := f.ob.Retry(ctx, row.ID); err != nil {
		t.Fatal(err)
	}
	if err := f.ob.SendDue(ctx, time.Now().Add(6*time.Hour)); err != nil {
		t.Fatal(err)
	}
	sent, err := f.st.ListBusWith(ctx, store.ListBusOpts{Topics: []string{"outbox.sent"}, Limit: 10})
	if err != nil || len(sent) != 1 {
		t.Fatalf("outbox.sent frames = %d, %v", len(sent), err)
	}
	alertSvc.HandleEvent(ctx, sent[0])
	if n := f.openItems("outbox/" + row.ID); n != 0 {
		t.Fatalf("open inbox items after send = %d, want 0", n)
	}
}

func (f *fixture) openItems(subject string) int {
	f.t.Helper()
	var n int
	if err := f.st.DB().QueryRow(`SELECT COUNT(*) FROM inbox_items
		WHERE alert_kind='send_failed' AND subject=? AND done_at IS NULL`, subject).Scan(&n); err != nil {
		f.t.Fatal(err)
	}
	return n
}

// busyTurns is a LiveTurns fake.
type busyTurns struct {
	mu   sync.Mutex
	busy map[string]bool
}

func (b *busyTurns) Busy(_ context.Context, convID string) bool {
	b.mu.Lock()
	defer b.mu.Unlock()
	return b.busy[convID]
}

func (b *busyTurns) set(convID string, v bool) {
	b.mu.Lock()
	defer b.mu.Unlock()
	b.busy[convID] = v
}

// TestPulseTypingStopsAtMax: typing stops after 15 minutes and stays stopped
// while the turn is busy. A conversation that waits is not busy, and the
// next busy turn starts typing again.
func TestPulseTypingStopsAtMax(t *testing.T) {
	t.Parallel()
	f := newFixture(t)
	turns := &busyTurns{busy: map[string]bool{}}
	f.svc.WithLiveTurns(turns)
	f.addChannel("telegram", nil)
	f.sess.features["telegram"] = []string{manifest.FeatureTyping}
	ctx := context.Background()

	convID := f.conv("ws1")
	f.userMsg(convID, "telegram", "chat1", "hello")
	f.setSessionStatus(convID, "running")

	// A live session that is not busy gets no typing.
	t0 := time.Now()
	if err := f.svc.PulseTyping(ctx, t0); err != nil {
		t.Fatal(err)
	}
	if n := len(f.sess.count(protocol.MethodTyping)); n != 0 {
		t.Fatalf("typing calls while not busy = %d, want 0", n)
	}
	turns.set(convID, true)
	steps := []struct {
		at   time.Duration
		want int
	}{
		{0, 1}, {10 * time.Second, 2}, {15 * time.Minute, 2}, {16 * time.Minute, 2}, {20 * time.Minute, 2},
	}
	for _, st := range steps {
		if err := f.svc.PulseTyping(ctx, t0.Add(st.at)); err != nil {
			t.Fatal(err)
		}
		if n := len(f.sess.count(protocol.MethodTyping)); n != st.want {
			t.Fatalf("at %s typing calls = %d, want %d", st.at, n, st.want)
		}
	}
	// The turn waits, then a new turn starts: typing runs again.
	turns.set(convID, false)
	if err := f.svc.PulseTyping(ctx, t0.Add(21*time.Minute)); err != nil {
		t.Fatal(err)
	}
	turns.set(convID, true)
	if err := f.svc.PulseTyping(ctx, t0.Add(22*time.Minute)); err != nil {
		t.Fatal(err)
	}
	if n := len(f.sess.count(protocol.MethodTyping)); n != 3 {
		t.Fatalf("typing calls after a new turn = %d, want 3", n)
	}
}

// TestPointersPerWorkspace: the same connector ref in two workspaces gives
// two conversations.
func TestPointersPerWorkspace(t *testing.T) {
	t.Parallel()
	f := newFixture(t)
	ctx := context.Background()
	a, err := f.convs.EnsureForChannel(ctx, "ws1", "", conversations.Address{Connector: "telegram", Room: "chat1"})
	if err != nil {
		t.Fatal(err)
	}
	b, err := f.convs.EnsureForChannel(ctx, "ws2", "", conversations.Address{Connector: "telegram", Room: "chat1"})
	if err != nil {
		t.Fatal(err)
	}
	if a == b {
		t.Fatalf("both workspaces share conversation %s", a)
	}
	pa, err := f.convs.GetPointer(ctx, "ws1", conversations.Address{Connector: "telegram", Room: "chat1"})
	if err != nil || pa.ConversationID != a {
		t.Fatalf("ws1 pointer %+v %v", pa, err)
	}
	pb, err := f.convs.GetPointer(ctx, "ws2", conversations.Address{Connector: "telegram", Room: "chat1"})
	if err != nil || pb.ConversationID != b {
		t.Fatalf("ws2 pointer %+v %v", pb, err)
	}
}

// sessionMsg inserts one assistant session row (run_id NULL) of one turn.
func (f *fixture) sessionMsg(convID string, turn int, text string) {
	f.t.Helper()
	if _, err := f.st.DB().Exec(`INSERT INTO conversation_messages
		(id, conversation_id, role, text, turn_index, created_at) VALUES (?,?,?,?,?,?)`,
		ulid.Make().String(), convID, "assistant", text, turn,
		time.Now().UTC().Format(time.RFC3339Nano)); err != nil {
		f.t.Fatal(err)
	}
}

func (f *fixture) list(ctx context.Context, convID string) ([]outbox.Row, error) {
	rows, _, err := f.ob.List(ctx, outbox.Filter{ConversationID: convID})
	return rows, err
}

func (f *fixture) onlyOutbox(ctx context.Context, convID string) outbox.Row {
	f.t.Helper()
	rows, err := f.list(ctx, convID)
	if err != nil {
		f.t.Fatal(err)
	}
	if len(rows) != 1 {
		f.t.Fatalf("outbox rows = %d, want 1", len(rows))
	}
	return rows[0]
}

func (f *fixture) setSessionStatus(convID, status string) {
	f.t.Helper()
	_, err := f.st.DB().Exec(`INSERT INTO assistant_sessions
		(conversation_id, workspace_id, harness, mode, status, created_at, updated_at)
		VALUES (?,?,?,?,?,?,?)
		ON CONFLICT (conversation_id) DO UPDATE SET status=excluded.status`,
		convID, "ws1", "fake", "ask", status,
		time.Now().UTC().Format(time.RFC3339Nano), time.Now().UTC().Format(time.RFC3339Nano))
	if err != nil {
		f.t.Fatal(err)
	}
}

var errSend = errors.New("send failed")

// fakeGate answers every check with one decision.
type fakeGate struct {
	mu       sync.Mutex
	decision contacts.Decision
	checks   [][]contacts.Target
	senders  []workspaces.Sender
	held     []connectors.HeldSend
}

func (g *fakeGate) CheckSend(_ context.Context, _ string, who workspaces.Sender, t []contacts.Target) (contacts.Policy, contacts.Verdict, error) {
	g.mu.Lock()
	defer g.mu.Unlock()
	g.checks = append(g.checks, t)
	g.senders = append(g.senders, who)
	v := contacts.Verdict{Decision: g.decision}
	if g.decision != contacts.DecisionSend {
		v.Outside = t
	}
	return contacts.Policy{Agent: who.Agent}, v, nil
}

func (g *fakeGate) RaiseHeld(_ context.Context, h connectors.HeldSend) (string, error) {
	g.mu.Lock()
	defer g.mu.Unlock()
	g.held = append(g.held, h)
	return "inbox-1", nil
}

func (f *fixture) sendChannel(feature ...string) {
	f.addChannel("wa-id", nil)
	f.sess.mu.Lock()
	f.sess.slugs["whatsapp-ellis"] = "wa-id"
	f.sess.features["wa-id"] = feature
	f.sess.limits["wa-id"] = manifest.Limits{Formats: []string{"text", "markdown"}}
	f.sess.mu.Unlock()
}

func TestChannelSendGate(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	base := channels.SendOpts{WorkspaceID: "ws1", Connection: "whatsapp-ellis", Room: "r@g", Text: "hi", RunID: "r1"}
	t.Run("hold", func(t *testing.T) {
		t.Parallel()
		f := newFixture(t)
		f.sendChannel()
		f.gate.decision = contacts.DecisionHold
		o := base
		o.Caller = agentCaller()
		res, err := f.svc.Send(ctx, o)
		if err != nil {
			t.Fatal(err)
		}
		row, _ := f.ob.Get(ctx, res.OutboxID)
		if res.Status != outbox.StatusPending || res.InboxID != "inbox-1" || row.HoldReason != outbox.HoldNotInContacts {
			t.Fatalf("result = %+v row = %+v", res, row)
		}
		if len(f.gate.held) != 1 || f.gate.held[0].JobName != "ellis" || f.gate.held[0].OutboxID != res.OutboxID {
			t.Fatalf("held = %+v", f.gate.held)
		}
		if n := len(f.sess.count(protocol.MethodMessagesSend)); n != 0 {
			t.Fatalf("messages/send calls = %d, want 0", n)
		}
	})
	t.Run("refuse", func(t *testing.T) {
		t.Parallel()
		f := newFixture(t)
		f.sendChannel()
		f.gate.decision = contacts.DecisionRefuse
		o := base
		o.Caller = agentCaller()
		_, err := f.svc.Send(ctx, o)
		var re *connectors.RecipientError
		if !errors.As(err, &re) || re.Outside[0].To != "r@g" || re.Outside[0].Via != "whatsapp-ellis" {
			t.Fatalf("err = %v", err)
		}
		rows, _, _ := f.ob.List(ctx, outbox.Filter{})
		if len(rows) != 0 {
			t.Fatalf("rows = %d, want 0", len(rows))
		}
	})
	t.Run("person", func(t *testing.T) {
		t.Parallel()
		f := newFixture(t)
		f.sendChannel()
		f.gate.decision = contacts.DecisionRefuse
		res, err := f.svc.Send(ctx, base)
		if err != nil || !res.Sent || len(f.gate.checks) != 0 {
			t.Fatalf("res = %+v err = %v checks = %d", res, err, len(f.gate.checks))
		}
	})
}

func TestDeliverSendFormatAndAttachments(t *testing.T) {
	t.Parallel()
	f := newFixture(t)
	f.sendChannel(manifest.FeatureAttachmentsOut)
	f.sess.mu.Lock()
	f.sess.limits["wa-id"] = manifest.Limits{Formats: []string{"text", "markdown"}, MaxText: 5}
	f.sess.mu.Unlock()
	res, err := f.svc.Send(context.Background(), channels.SendOpts{
		WorkspaceID: "ws1", Connection: "whatsapp-ellis", Room: "r", Text: "aaaaa\n\nbbbbb", Format: "text",
		Attachments: []channels.File{{Name: "a.txt", Mime: "text/plain", Content: []byte("data")}},
	})
	if err != nil || !res.Sent {
		t.Fatalf("res = %+v err = %v", res, err)
	}
	send := f.sess.count(protocol.MethodMessagesSend)
	if len(send) != 2 {
		t.Fatalf("send calls = %d, want 2", len(send))
	}
	first, second := send[0].Params.(protocol.SendParams), send[1].Params.(protocol.SendParams)
	if first.Format != "text" || len(first.Attachments) != 1 || first.Attachments[0].Name != "a.txt" || first.Attachments[0].Size != 4 {
		t.Fatalf("first = %+v", first)
	}
	if len(second.Attachments) != 0 || first.Key != res.OutboxID+":1" || second.Key != res.OutboxID+":2" {
		t.Fatalf("second = %+v", second)
	}
	if _, err := os.Stat(first.Attachments[0].Path); err == nil {
		t.Fatal("temporary file is not removed")
	}
}

func agentCaller() *connectors.Caller {
	return &connectors.Caller{Sender: workspaces.Sender{Kind: workspaces.SenderAgent, Agent: "ellis"}, RunID: "r1"}
}

func TestChannelLookupRoom(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	f := newFixture(t)
	f.sendChannel(manifest.FeatureRoomsList, manifest.FeatureRoomsOpen)
	f.sess.mu.Lock()
	f.sess.info["wa-id"] = connectors.ChannelInfo{Title: "Discord", Bot: true}
	f.sess.rooms["c1"] = protocol.Room{ID: "c1", Name: "general", Kind: "channel", Parent: "Acme", ParentID: "g1"}
	f.sess.mu.Unlock()
	base := channels.SendOpts{WorkspaceID: "ws1", Connection: "whatsapp-ellis", Text: "hi", RunID: "r1", Caller: agentCaller()}

	t.Run("room fills the target", func(t *testing.T) {
		f.gate.decision = contacts.DecisionHold
		o := base
		o.Room = "c1"
		res, err := f.svc.Send(ctx, o)
		if err != nil || !res.Held {
			t.Fatalf("res = %+v err = %v", res, err)
		}
		got := f.gate.checks[len(f.gate.checks)-1][0]
		want := contacts.Target{Via: "whatsapp-ellis", To: "c1", RoomKind: "channel", Parent: "g1", Name: "general", Bot: true}
		if got != want {
			t.Fatalf("target = %+v, want %+v", got, want)
		}
		row, _ := f.ob.Get(ctx, res.OutboxID)
		wantPlace := outbox.Place{RoomName: "general", RoomKind: "channel", ParentID: "g1", ParentName: "Acme"}
		if row.Agent != "ellis" || row.Place == nil || *row.Place != wantPlace {
			t.Fatalf("row agent %q place %+v", row.Agent, row.Place)
		}
		h := f.gate.held[len(f.gate.held)-1]
		if h.Names.Contact != "general" || h.Names.Parent != "Acme" || h.Names.Connection != "Discord" || h.Default != contacts.ScopeParent ||
			!slices.Equal(h.Scopes, []contacts.Scope{contacts.ScopeContact, contacts.ScopeParent, contacts.ScopeConnection}) {
			t.Fatalf("held = %+v", h)
		}
	})
	t.Run("failed lookup leaves an exact target", func(t *testing.T) {
		o := base
		o.Room = "unknown"
		if _, err := f.svc.Send(ctx, o); err != nil {
			t.Fatal(err)
		}
		got := f.gate.checks[len(f.gate.checks)-1][0]
		if got.RoomKind != "" || got.Parent != "" || got.To != "unknown" {
			t.Fatalf("target = %+v", got)
		}
	})
	t.Run("person is a dm with no call", func(t *testing.T) {
		before := len(f.sess.count(protocol.MethodRoomsGet))
		o := base
		o.Person = "u1"
		if _, err := f.svc.Send(ctx, o); err != nil {
			t.Fatal(err)
		}
		if got := f.gate.checks[len(f.gate.checks)-1][0]; got.RoomKind != contacts.RoomDM || got.To != "u1" || !got.Bot {
			t.Fatalf("target = %+v", got)
		}
		if n := len(f.sess.count(protocol.MethodRoomsGet)); n != before {
			t.Fatalf("rooms/get calls grew from %d to %d", before, n)
		}
	})
}

func TestDeliverJournalsSend(t *testing.T) {
	t.Parallel()
	f := newFixture(t)
	f.svc.WithJournal(journal.New(f.st))
	f.sendChannel(manifest.FeatureRoomsOpen)
	for _, q := range []string{
		`INSERT INTO job_index (id, workspace_id, name, path, kind, updated_at) VALUES ('agt_ellis', 'ws1', 'ellis', 'p', 'agent', 't')`,
		`INSERT INTO job_index (id, workspace_id, name, path, owner_id, updated_at) VALUES ('jb_a', 'ws1', 'ellis/a', 'p', 'agt_ellis', 't')`,
		`INSERT INTO runs (id, workspace_id, job_id, status, trace_id, started_at, updated_at) VALUES ('run_1', 'ws1', 'jb_a', 'running', 't', 't', 't')`,
	} {
		if _, err := f.st.DB().Exec(q); err != nil {
			t.Fatalf("%s: %v", q, err)
		}
	}
	ctx := context.Background()
	send := outbox.Row{ID: "o1", WorkspaceID: "ws1", Purpose: outbox.PurposeSend, RunID: "run_1", Instance: "whatsapp-ellis", Recipients: "u7", Body: "The train is booked."}
	if err := f.svc.Deliver(ctx, send); err != nil {
		t.Fatal(err)
	}
	reply := outbox.Row{ID: "o2", WorkspaceID: "ws1", Purpose: outbox.PurposeReply, RunID: "run_1", Instance: "wa-id", Room: "r9", Body: "A reply."}
	if err := f.svc.Deliver(ctx, reply); err != nil {
		t.Fatal(err)
	}
	rows, err := f.st.DB().Query(`SELECT dir, run_id, owner_id, family_id, instance, room, text FROM journal ORDER BY seq`)
	if err != nil {
		t.Fatal(err)
	}
	defer rows.Close()
	var got []string
	for rows.Next() {
		var dir, run, owner, family, instance, room, text string
		if err := rows.Scan(&dir, &run, &owner, &family, &instance, &room, &text); err != nil {
			t.Fatal(err)
		}
		got = append(got, strings.Join([]string{dir, run, owner, family, instance, room, text}, "|"))
	}
	want := []string{"out|run_1|jb_a|agt_ellis|wa-id|room-of-u7|The train is booked."}
	if !slices.Equal(got, want) {
		t.Fatalf("rows = %q, want %q", got, want)
	}
}

// TestDeliverKeepsHistory: a send and an alert to a room with a conversation
// are one row each in its history, with the id of the connection. A repeat, a
// reply, and a room with no conversation of the workspace add none.
func TestDeliverKeepsHistory(t *testing.T) {
	t.Parallel()
	f := newFixture(t)
	f.svc.WithJournal(journal.New(f.st))
	f.sendChannel()
	ctx := context.Background()
	convID := f.conv("ws1")
	if _, err := f.convs.PutPointer(ctx, "ws1", conversations.Address{Connector: "whatsapp", Instance: "wa-id", Room: "r1"}, convID); err != nil {
		t.Fatal(err)
	}
	alert := outbox.Row{ID: "o1", WorkspaceID: "ws1", Purpose: outbox.PurposeAlert, Instance: "whatsapp-ellis", Room: "r1", Body: "The gate is open."}
	send := outbox.Row{ID: "o2", WorkspaceID: "ws1", Purpose: outbox.PurposeSend, Instance: "whatsapp-ellis", Room: "r1", Body: "The train is booked."}
	for _, tc := range []struct {
		name string
		row  outbox.Row
		want []string
	}{
		{"alert", alert, []string{"The gate is open."}},
		{"send", send, []string{"The gate is open.", "The train is booked."}},
		{"second delivery", alert, []string{"The gate is open.", "The train is booked."}},
		{"reply", outbox.Row{ID: "o3", WorkspaceID: "ws1", Purpose: outbox.PurposeReply, Instance: "wa-id", Room: "r1", Body: "A reply."},
			[]string{"The gate is open.", "The train is booked."}},
		{"no conversation", outbox.Row{ID: "o4", WorkspaceID: "ws1", Purpose: outbox.PurposeAlert, Instance: "wa-id", Room: "r2", Body: "Hello."},
			[]string{"The gate is open.", "The train is booked."}},
		{"other workspace", outbox.Row{ID: "o5", WorkspaceID: "ws2", Purpose: outbox.PurposeAlert, Instance: "wa-id", Room: "r1", Body: "Hello."},
			[]string{"The gate is open.", "The train is booked."}},
		{"no workspace", outbox.Row{ID: "o6", Purpose: outbox.PurposeAlert, Instance: "wa-id", Room: "r1", Body: "Hello."},
			[]string{"The gate is open.", "The train is booked."}},
	} {
		if err := f.svc.Deliver(ctx, tc.row); err != nil {
			t.Fatalf("%s: %v", tc.name, err)
		}
		msgs, err := f.convs.ListMessages(ctx, convID, conversations.MessageListOpts{Limit: 50})
		if err != nil {
			t.Fatal(err)
		}
		var got []string
		for _, m := range msgs {
			if m.Role == conversations.RoleAssistant { // PutPointer adds a system row
				got = append(got, m.Text)
			}
		}
		if !slices.Equal(got, tc.want) {
			t.Fatalf("%s: history %q, want %q", tc.name, got, tc.want)
		}
	}
	// The message of an Inbox item of a question also asks the question.
	jr := journal.New(f.st)
	f.svc.WithQuestions(questions.New(f.st, jr, nil))
	for _, q := range []string{
		`INSERT INTO questions (id, workspace_id, family_id, owner_id, text, status, asked_at, expires_at, updated_at) VALUES ('qs_1', 'ws1', 'ws1', 'ws1', 'Lunch?', 'open', 't', 't', 't')`,
		`INSERT INTO inbox_items (id, kind, subject, created_at, updated_at) VALUES ('in_1', 'request', 'question/qs_1', 't', 't'), ('in_2', 'notice', 'n', 't', 't')`,
	} {
		if _, err := f.st.DB().Exec(q); err != nil {
			t.Fatal(err)
		}
	}
	for i, item := range []string{"in_1", "in_2"} {
		if err := f.svc.Deliver(ctx, outbox.Row{ID: "q" + item, WorkspaceID: "ws1", InboxID: item, Purpose: outbox.PurposeAlert, Instance: "whatsapp-ellis", Room: "r2", Body: "Lunch?"}); err != nil {
			t.Fatal(err)
		}
		var n int
		if err := f.st.DB().QueryRow(`SELECT COUNT(*) FROM question_messages WHERE question_id = 'qs_1' AND instance = 'wa-id' AND kind = 'ask'`).Scan(&n); err != nil || n != 1 {
			t.Fatalf("item %d: %d linked messages (err %v), want 1", i, n, err)
		}
	}
	msgs, _ := f.convs.ListMessages(ctx, convID, conversations.MessageListOpts{Limit: 1, Latest: true})
	addr, sourceID, ok, err := f.convs.ChannelRef(ctx, msgs[0].ID)
	if err != nil || !ok || addr.Instance != "wa-id" || addr.Room != "r1" || sourceID == "" {
		t.Fatalf("channel ref %+v %q %v %v", addr, sourceID, ok, err)
	}
}

func TestChannelThreadHold(t *testing.T) {
	t.Parallel()
	f := newFixture(t)
	f.sendChannel(manifest.FeatureThreadsCreate)
	f.gate.decision = contacts.DecisionHold
	_, err := f.svc.StartThread(context.Background(), channels.RoomOpts{WorkspaceID: "ws1", Connection: "whatsapp-ellis", Room: "r1", Caller: agentCaller()})
	var re *connectors.RecipientError
	if !errors.As(err, &re) || !re.Held || !re.Thread || !strings.Contains(err.Error(), "trebi channel send --via <slug> --to <room> --thread <id>") ||
		!strings.Contains(err.Error(), "use the thread id") || !strings.Contains(err.Error(), "a message in the room itself") {
		t.Fatalf("err = %v", err)
	}
	f.gate.decision = contacts.DecisionRefuse
	_, err = f.svc.StartThread(context.Background(), channels.RoomOpts{WorkspaceID: "ws1", Connection: "whatsapp-ellis", Room: "r1", Caller: agentCaller()})
	if !errors.As(err, &re) || re.Held || !re.Thread {
		t.Fatalf("refuse err = %v", err)
	}
}
