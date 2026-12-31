package conversations_test

import (
	"os"

	"github.com/trebi-ai/trebi/internal/hometest"

	"context"
	"encoding/json"
	"errors"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/oklog/ulid/v2"

	"github.com/trebi-ai/trebi/internal/assistant/wire"
	"github.com/trebi-ai/trebi/internal/audience"
	"github.com/trebi-ai/trebi/internal/conversations"
	"github.com/trebi-ai/trebi/internal/dispatch"
	"github.com/trebi-ai/trebi/internal/journal"
	"github.com/trebi-ai/trebi/internal/mobile"
	"github.com/trebi-ai/trebi/internal/runs"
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

func TestConversationCRUDAndMessages(t *testing.T) {
	t.Parallel()
	svc := testSvc(t)
	ctx := context.Background()

	c, err := svc.Create(ctx, conversations.CreateOpts{
		Workspace: "ws1", OriginChannel: "cli", Title: "",
		Activate: &conversations.Address{Connector: "cli", Room: "ws1"},
	})
	if err != nil {
		t.Fatal(err)
	}
	if c.Revision != 1 || c.Key == "" || c.OriginChannel != "cli" {
		t.Fatalf("%+v", c)
	}
	if len(c.Channels) != 1 || c.Channels[0].Connector != "cli" {
		t.Fatalf("channels %+v", c.Channels)
	}

	ptr, err := svc.GetPointer(ctx, "ws1", conversations.Address{Connector: "cli", Room: "ws1"})
	if err != nil || ptr.ConversationID != c.ID {
		t.Fatalf("pointer %+v %v", ptr, err)
	}

	list, err := svc.List(ctx, conversations.ListOpts{Workspace: "ws1", Channel: "cli", Limit: 10})
	if err != nil || len(list) != 1 {
		t.Fatalf("list %v %v", list, err)
	}

	msgs, err := svc.ListMessages(ctx, c.ID, conversations.MessageListOpts{Limit: 10})
	if err != nil || len(msgs) != 0 {
		t.Fatalf("empty messages %v %v", msgs, err)
	}

	title := "hello"
	patched, err := svc.Patch(ctx, c.ID, conversations.PatchOpts{Title: &title, Revision: c.Revision})
	if err != nil || patched.Title != "hello" || patched.Revision != 2 {
		t.Fatalf("patch %+v %v", patched, err)
	}
	_, err = svc.Patch(ctx, c.ID, conversations.PatchOpts{Title: &title, Revision: 1})
	if !errors.Is(err, conversations.ErrConflict) {
		t.Fatalf("stale revision %v", err)
	}
	on, off := true, false
	if _, err := svc.Patch(ctx, c.ID, conversations.PatchOpts{Power: &on}); !errors.Is(err, conversations.ErrValidation) {
		t.Fatalf("power of an assistant chat: %v", err)
	}
	if _, err := svc.Create(ctx, conversations.CreateOpts{Workspace: "ws1", OriginChannel: "ui", Power: true}); !errors.Is(err, conversations.ErrValidation) {
		t.Fatalf("new assistant chat with power: %v", err)
	}
	agent, err := svc.Create(ctx, conversations.CreateOpts{Workspace: "ws1", OriginChannel: "ui", OperatorID: "agt_a", Title: "chat", Power: true})
	if err != nil || !agent.Power {
		t.Fatalf("new chat with power: %+v %v", agent, err)
	}
	for _, step := range []struct {
		opts conversations.PatchOpts
		want bool
	}{
		{conversations.PatchOpts{Power: &off}, false},
		{conversations.PatchOpts{Power: &on}, true},
		{conversations.PatchOpts{Summary: &title}, true},
	} {
		got, err := svc.Patch(ctx, agent.ID, step.opts)
		if err != nil || got.Power != step.want || got.Title != "chat" {
			t.Fatalf("patch %+v: %+v %v", step.opts, got, err)
		}
	}
}

func TestSharePeople(t *testing.T) {
	t.Parallel()
	svc, c := markRig(t)
	ctx := context.Background()
	if err := svc.SetPeople(ctx, c.ID, []string{"Emma", "Leo"}, nil, "Fritz"); !errors.Is(err, mobile.ErrPersonUnknown) {
		t.Fatalf("unknown person: %v", err)
	}
	for _, step := range []struct {
		add, remove, want []string
	}{
		{add: []string{"emma", "Fritz"}, want: []string{"Emma", "Fritz"}},
		{add: []string{"Emma"}, remove: []string{"fritz"}, want: []string{"Emma"}},
		{remove: []string{"Emma"}},
	} {
		if err := svc.SetPeople(ctx, c.ID, step.add, step.remove, "Fritz"); err != nil {
			t.Fatal(err)
		}
		got, err := svc.Get(ctx, c.ID)
		if err != nil || !slices.Equal(got.People, step.want) {
			t.Fatalf("people %v %v, want %v", got, err, step.want)
		}
	}
	app, err := svc.Create(ctx, conversations.CreateOpts{Workspace: c.Workspace, OriginChannel: conversations.ChannelApp})
	if err != nil {
		t.Fatal(err)
	}
	if err := svc.SetPeople(ctx, app.ID, []string{"Emma"}, nil, ""); !errors.Is(err, conversations.ErrValidation) {
		t.Fatalf("app chat: %v", err)
	}
}

func TestMessagePaginationAndIdempotency(t *testing.T) {
	t.Parallel()
	svc := testSvc(t)
	ctx := context.Background()
	c, err := svc.Create(ctx, conversations.CreateOpts{Workspace: "ws", OriginChannel: "ui"})
	if err != nil {
		t.Fatal(err)
	}
	ids := make([]string, 0, 3)
	for i := 0; i < 3; i++ {
		res, err := svc.Send(ctx, c.ID, conversations.SendOpts{
			Text: "m", Address: conversations.Address{Connector: "ui", Room: "ws"},
			IdempotencyKey: ulid.Make().String(),
		})
		if err != nil {
			t.Fatal(err)
		}
		ids = append(ids, res.Message.ID)
	}
	page, err := svc.ListMessages(ctx, c.ID, conversations.MessageListOpts{Limit: 2})
	if err != nil || len(page) != 2 {
		t.Fatalf("page %v %v", page, err)
	}
	if page[0].ID != ids[0] || page[1].ID != ids[1] {
		t.Fatalf("ascending got %s %s want %s %s", page[0].ID, page[1].ID, ids[0], ids[1])
	}
	page2, err := svc.ListMessages(ctx, c.ID, conversations.MessageListOpts{Limit: 2, Cursor: page[1].ID})
	if err != nil || len(page2) != 1 || page2[0].ID != ids[2] {
		t.Fatalf("page2 %v %v", page2, err)
	}

	dup, err := svc.Send(ctx, c.ID, conversations.SendOpts{
		Text: "ignored", Address: conversations.Address{Connector: "ui", Room: "ws"}, IdempotencyKey: "same",
	})
	if err != nil {
		t.Fatal(err)
	}
	dup2, err := svc.Send(ctx, c.ID, conversations.SendOpts{
		Text: "ignored", Address: conversations.Address{Connector: "ui", Room: "ws"}, IdempotencyKey: "same",
	})
	if err != nil {
		t.Fatal(err)
	}
	if dup.Message.ID != dup2.Message.ID {
		t.Fatalf("idempotency %s vs %s", dup.Message.ID, dup2.Message.ID)
	}
	all, _ := svc.ListMessages(ctx, c.ID, conversations.MessageListOpts{Limit: 50})
	if len(all) != 4 { // 3 + 1 unique idempotent
		t.Fatalf("count %d", len(all))
	}

	// Of 5 rows, Latest with a limit of 2 gives rows 4 and 5 in that order.
	fifth, err := svc.Send(ctx, c.ID, conversations.SendOpts{Text: "m", Address: conversations.Address{Connector: "ui", Room: "ws"}})
	if err != nil {
		t.Fatal(err)
	}
	newest, err := svc.ListMessages(ctx, c.ID, conversations.MessageListOpts{Limit: 2, Latest: true})
	if err != nil || len(newest) != 2 || newest[0].ID != dup.Message.ID || newest[1].ID != fifth.Message.ID {
		t.Fatalf("latest %v %v", newest, err)
	}
	if _, err := svc.ListMessages(ctx, c.ID, conversations.MessageListOpts{Latest: true, Cursor: ids[0]}); !errors.Is(err, conversations.ErrValidation) {
		t.Fatalf("latest with a cursor: %v", err)
	}
}

func TestWatcherIdempotencyAndAutoTitle(t *testing.T) {
	t.Parallel()
	svc := testSvc(t)
	ctx := context.Background()
	c, err := svc.Create(ctx, conversations.CreateOpts{Workspace: "ws", OriginChannel: "cli"})
	if err != nil {
		t.Fatal(err)
	}
	_, err = svc.Send(ctx, c.ID, conversations.SendOpts{Text: "Please summarize the backlog", Address: conversations.Address{Connector: "cli", Room: "ws"}})
	if err != nil {
		t.Fatal(err)
	}
	turns := []conversations.IncomingTurn{
		{Role: "user", Text: "skip"},
		{Role: "assistant", Text: "Sure, here is a summary."},
	}
	n, err := svc.IngestAssistantTurns(ctx, "run1", c.ID, turns)
	if err != nil || n != 1 {
		t.Fatalf("ingest %d %v", n, err)
	}
	n, err = svc.IngestAssistantTurns(ctx, "run1", c.ID, turns)
	if err != nil || n != 0 {
		t.Fatalf("idempotent ingest %d %v", n, err)
	}
	got, err := svc.Get(ctx, c.ID)
	if err != nil || got.Title != "Please summarize the backlog" {
		t.Fatalf("auto-title %+v %v", got, err)
	}
}

func TestAskCreatesAndReusesTheChannelConversation(t *testing.T) {
	t.Parallel()
	svc := testSvc(t)
	ctx := context.Background()

	first, err := svc.Ask(ctx, conversations.AskOpts{Workspace: "ws1", Text: "status?"})
	if err != nil {
		t.Fatal(err)
	}
	if first.ConversationID == "" || first.Message.Text != "status?" {
		t.Fatalf("%+v", first)
	}
	ptr, err := svc.GetPointer(ctx, "ws1", conversations.Address{Connector: "cli", Room: "ws1"})
	if err != nil || ptr.ConversationID != first.ConversationID {
		t.Fatalf("pointer %+v %v", ptr, err)
	}

	second, err := svc.Ask(ctx, conversations.AskOpts{Workspace: "ws1", Text: "again"})
	if err != nil {
		t.Fatal(err)
	}
	if second.ConversationID != first.ConversationID {
		t.Fatalf("ask made a second conversation: %s then %s", first.ConversationID, second.ConversationID)
	}

	other, err := svc.Ask(ctx, conversations.AskOpts{
		Workspace: "ws1", Text: "hi", Address: conversations.Address{Connector: "ui", Room: "panel"},
	})
	if err != nil {
		t.Fatal(err)
	}
	if other.ConversationID == first.ConversationID {
		t.Fatal("a different channel must get its own conversation")
	}

	if _, err := svc.Ask(ctx, conversations.AskOpts{Text: "no workspace"}); !errors.Is(err, conversations.ErrValidation) {
		t.Fatalf("missing workspace: %v", err)
	}
}

func testSvc(t *testing.T) *conversations.Service {
	t.Helper()
	st, err := storetest.OpenPath(filepath.Join(t.TempDir(), "c.db"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = st.Close() })
	r := runs.New(st, nil, nil)
	q := dispatch.NewQueue(st)
	svc := conversations.New(st).WithRuns(r).WithQueue(q)
	// Sends with no operator route to the assistant. The stub stores the
	// user row and reports it, which is all the send path needs here.
	svc.WithAssistant(stubPrompter{svc: svc})
	return svc
}

// stubPrompter satisfies the assistant seam: it stores the user row and
// reports it, so send-path tests exercise routing without a session.
type stubPrompter struct {
	svc *conversations.Service
}

func (p stubPrompter) Prompt(ctx context.Context, convID string, in wire.PromptInput) (wire.PromptResult, error) {
	msg, _, err := p.svc.AppendUser(ctx, convID, conversations.UserTurn{
		Text: in.Text, Address: conversations.Address{Connector: in.Connector, Room: in.Room},
		IdempotencyKey: in.IdempotencyKey,
	})
	if err != nil {
		return wire.PromptResult{}, err
	}
	return wire.PromptResult{Message: wireFromConv(msg)}, nil
}

func (p stubPrompter) Ask(ctx context.Context, convID string, in wire.PromptInput, _ time.Duration) (wire.AskResult, error) {
	return p.ask(ctx, convID, in)
}

func (p stubPrompter) ask(ctx context.Context, convID string, in wire.PromptInput) (wire.AskResult, error) {
	msg, _, err := p.svc.AppendUser(ctx, convID, conversations.UserTurn{
		Text: in.Text, Address: conversations.Address{Connector: in.Connector, Room: in.Room},
		IdempotencyKey: in.IdempotencyKey,
	})
	if err != nil {
		return wire.AskResult{}, err
	}
	return wire.AskResult{Message: wireFromConv(msg)}, nil
}

func wireFromConv(m conversations.Message) wire.Message {
	return wire.Message{ID: m.ID, ConversationID: m.ConversationID, Role: m.Role,
		Connector: m.Connector, Room: m.Room, Text: m.Text, CreatedAt: m.CreatedAt}
}

// TestReplyTextJoinsTurnBlocks: the session text blocks after the user row
// join in id order; the last row is the key. No text after the user row is
// not ok, so an older answer never goes out again.
func TestReplyTextJoinsTurnBlocks(t *testing.T) {
	t.Parallel()
	svc := testSvc(t)
	ctx := context.Background()
	c, err := svc.Create(ctx, conversations.CreateOpts{Workspace: "ws", OriginChannel: "cli"})
	if err != nil {
		t.Fatal(err)
	}
	first, _, err := svc.AppendUser(ctx, c.ID, conversations.UserTurn{Text: "q1"})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := svc.AppendAssistant(ctx, c.ID, 1, "Let me check."); err != nil {
		t.Fatal(err)
	}
	last, err := svc.AppendAssistant(ctx, c.ID, 1, "Final answer.")
	if err != nil {
		t.Fatal(err)
	}
	msg, text, ok, err := svc.ReplyText(ctx, c.ID, "", first.ID)
	if err != nil || !ok {
		t.Fatalf("ReplyText ok=%v err=%v", ok, err)
	}
	if text != "Let me check.\n\nFinal answer." || msg.ID != last.ID {
		t.Fatalf("text %q msg %s want %s", text, msg.ID, last.ID)
	}
	second, _, err := svc.AppendUser(ctx, c.ID, conversations.UserTurn{Text: "q2"})
	if err != nil {
		t.Fatal(err)
	}
	if _, _, ok, err := svc.ReplyText(ctx, c.ID, "", second.ID); err != nil || ok {
		t.Fatalf("tool-only turn ok=%v err=%v", ok, err)
	}
}

// TestBindRoom proves a bind keeps a pointer of the same operator and moves
// the room to a new conversation for another operator.
func TestBindRoom(t *testing.T) {
	t.Parallel()
	svc := testSvc(t)
	ctx := context.Background()
	room := conversations.Address{Connector: "whatsapp", Room: "r1"}
	if _, err := svc.BindRoom(ctx, "ws1", "", conversations.Address{Connector: "whatsapp"}); !errors.Is(err, conversations.ErrValidation) {
		t.Fatalf("no room: %v", err)
	}
	p1, err := svc.BindRoom(ctx, "ws1", "", room)
	if err != nil {
		t.Fatal(err)
	}
	p2, err := svc.BindRoom(ctx, "ws1", "", room)
	if err != nil || p2.ConversationID != p1.ConversationID {
		t.Fatalf("second bind %+v %v", p2, err)
	}
	p3, err := svc.BindRoom(ctx, "ws1", "agt_0000000001", room)
	if err != nil || p3.ConversationID == p1.ConversationID {
		t.Fatalf("agent bind %+v %v", p3, err)
	}
	conv, err := svc.Get(ctx, p3.ConversationID)
	if err != nil || conv.OperatorID != "agt_0000000001" || conv.OriginChannel != "whatsapp" {
		t.Fatalf("conversation %+v %v", conv, err)
	}
}

func TestViewerUnion(t *testing.T) {
	t.Parallel()
	f := newAudFixture(t)
	ctx := t.Context()
	emma := f.stamp(t, "22@lid", "con_wa:22@lid")
	members := func(convID string) []audience.Member {
		v, err := f.svc.Viewer(ctx, "ws", convID)
		if err != nil {
			t.Fatal(err)
		}
		return v.Members
	}
	dm := f.conv(t, "22@lid")
	if v, _ := f.svc.Viewer(ctx, "ws", dm); v.ID != emma {
		t.Fatalf("one window: %q, want %q", v.ID, emma)
	}
	f.exec(t, `INSERT INTO conversation_channels (id, conversation_id, connector, instance, room, created_at) VALUES (?,?,'ui','ui','panel',?)`,
		ulid.Make().String(), dm, time.Now().UTC().Format(time.RFC3339Nano))
	if got := members(dm); !slices.Equal(got, []audience.Member{audience.Admins, "con_wa:22@lid"}) {
		t.Fatalf("union %v", got)
	}
	if cur, _ := f.aud.Current(ctx, audience.Place{Instance: "con_wa", Room: "22@lid"}); cur.ID != emma {
		t.Fatalf("the union changed the current audience of the room: %q", cur.ID)
	}
	if got := members(f.conv(t)); !slices.Equal(got, []audience.Member{audience.Admins}) {
		t.Fatalf("no window: %v, want admins", got)
	}
	if got := members(""); !slices.Equal(got, []audience.Member{audience.Household}) {
		t.Fatalf("no conversation: %v, want the household", got)
	}
	if v, err := f.svc.Viewer(ctx, "ws", f.conv(t, "g9@g.us")); err != nil || v.ID != "" {
		t.Fatalf("a room with no audience: %+v (err %v)", v, err)
	}
}

func TestRecapSkipsUncoveredRows(t *testing.T) {
	t.Parallel()
	f := newAudFixture(t)
	ctx := t.Context()
	before := f.stamp(t, "g1@g.us", "con_wa:11@lid")
	now := f.stamp(t, "g1@g.us", "con_wa:11@lid", "con_wa:22@lid")
	group := f.conv(t, "g1@g.us")
	f.row(t, group, "before Emma joined", before)
	f.row(t, group, "an old group row", audience.Legacy)
	f.row(t, group, "after Emma joined", now)
	recap := f.svc.Recap(ctx, group, 10)
	if !strings.Contains(recap, "after Emma joined") || strings.Contains(recap, "before Emma joined") || strings.Contains(recap, "an old group row") {
		t.Fatalf("group recap:\n%s", recap)
	}
	dm := f.conv(t, "22@lid")
	f.row(t, dm, "a direct chat row", f.stamp(t, "22@lid", "con_wa:22@lid"))
	if recap := f.svc.Recap(ctx, dm, 10); !strings.Contains(recap, "a direct chat row") {
		t.Fatalf("direct chat recap:\n%s", recap)
	}
}

func TestSendHopAndPointerAudience(t *testing.T) {
	t.Parallel()
	f := newAudFixture(t)
	ctx := t.Context()
	emma := f.stamp(t, "22@lid", "con_wa:22@lid")
	sender, err := f.runs.Create(ctx, runs.CreateOpts{WorkspaceID: "ws", JobID: "j", ViewerID: emma})
	if err != nil {
		t.Fatal(err)
	}
	pair := conversations.Address{Connector: "agent", Instance: "agent", Room: "agt_a:agt_b"}
	res, err := f.svc.SendHop(ctx, conversations.HopSend{
		Workspace: "ws", OperatorID: "agt_b", Address: pair, Text: "a hop", HopID: "hop_1", FromRunID: sender.ID,
	})
	if err != nil {
		t.Fatal(err)
	}
	if got := f.audienceOf(t, res.Message.ID); got != emma {
		t.Fatalf("hop row audience %q, want the sender viewer %q", got, emma)
	}

	// The pointer recap of a chat of Emma and Fritz leaves out Emma's own row.
	f.stamp(t, "11@lid", "con_wa:11@lid")
	both := f.stamp(t, "g1@g.us", "con_wa:11@lid", "con_wa:22@lid")
	target := f.conv(t, "22@lid")
	f.row(t, target, "only Emma heard this", emma)
	f.row(t, target, "both heard this", both)
	if _, err := f.svc.PutPointer(ctx, "ws", conversations.Address{Connector: "whatsapp", Instance: "con_wa", Room: "11@lid"}, target); err != nil {
		t.Fatal(err)
	}
	msgs, err := f.svc.ListMessages(ctx, target, conversations.MessageListOpts{Limit: 10})
	if err != nil {
		t.Fatal(err)
	}
	last := msgs[len(msgs)-1]
	if last.Role != conversations.RoleSystem || !strings.Contains(last.Text, "both heard this") || strings.Contains(last.Text, "only Emma") {
		t.Fatalf("pointer recap %+v", last)
	}
	a, err := f.aud.Get(ctx, "ws", f.audienceOf(t, last.ID))
	if err != nil || !slices.Equal(a.Members, []audience.Member{"con_wa:11@lid", "con_wa:22@lid"}) {
		t.Fatalf("recap row audience %+v (err %v)", a, err)
	}
}

type noPeople struct{}

func (noPeople) PeopleOf(context.Context, string) ([]audience.Person, error) {
	return nil, nil
}

type audFixture struct {
	svc  *conversations.Service
	st   *store.Store
	aud  *audience.Service
	runs *runs.Service
}

func newAudFixture(t *testing.T) audFixture {
	t.Helper()
	return newAudFixtureOf(t, noPeople{})
}

// conv creates a conversation with one window per room of con_wa.
func (f audFixture) conv(t *testing.T, rooms ...string) string {
	t.Helper()
	c, err := f.svc.Create(t.Context(), conversations.CreateOpts{Workspace: "ws", OriginChannel: "whatsapp"})
	if err != nil {
		t.Fatal(err)
	}
	for _, room := range rooms {
		f.exec(t, `INSERT INTO conversation_channels (id, conversation_id, connector, instance, room, created_at) VALUES (?,?,?,?,?,?)`,
			ulid.Make().String(), c.ID, "whatsapp", "con_wa", room, time.Now().UTC().Format(time.RFC3339Nano))
	}
	return c.ID
}

func (f audFixture) stamp(t *testing.T, room string, members ...audience.Member) string {
	t.Helper()
	id, err := f.aud.Stamp(t.Context(), audience.Place{Instance: "con_wa", Room: room}, members)
	if err != nil {
		t.Fatal(err)
	}
	return id
}

func (f audFixture) row(t *testing.T, convID, text, audienceID string) {
	t.Helper()
	f.exec(t, `INSERT INTO conversation_messages (id, conversation_id, role, text, created_at, audience_id) VALUES (?,?,?,?,?,?)`,
		ulid.Make().String(), convID, conversations.RoleUser, text, time.Now().UTC().Format(time.RFC3339Nano), audienceID)
}

func (f audFixture) exec(t *testing.T, q string, args ...any) {
	t.Helper()
	if _, err := f.st.DB().Exec(q, args...); err != nil {
		t.Fatalf("%s: %v", q, err)
	}
}

func (f audFixture) audienceOf(t *testing.T, msgID string) string {
	t.Helper()
	var id string
	if err := f.st.DB().QueryRow(`SELECT audience_id FROM conversation_messages WHERE id=?`, msgID).Scan(&id); err != nil {
		t.Fatal(err)
	}
	return id
}

// journalRow is one journal row as the writer tests read it.
type journalRow struct {
	kind, dir, owner, run, conv, instance, room, person, audience, ref, text string
}

func (f audFixture) journal(t *testing.T, convID string) []journalRow {
	t.Helper()
	rows, err := f.st.DB().Query(`SELECT kind, dir, owner_id, run_id, conversation_id, instance, room, person, audience_id, ref, text
		FROM journal WHERE conversation_id = ? ORDER BY seq`, convID)
	if err != nil {
		t.Fatal(err)
	}
	defer rows.Close()
	var out []journalRow
	for rows.Next() {
		var r journalRow
		if err := rows.Scan(&r.kind, &r.dir, &r.owner, &r.run, &r.conv, &r.instance, &r.room, &r.person, &r.audience, &r.ref, &r.text); err != nil {
			t.Fatal(err)
		}
		out = append(out, r)
	}
	return out
}

func TestConversationWritesJournal(t *testing.T) {
	t.Parallel()
	f := newAudFixture(t)
	f.svc.WithJournal(journal.New(f.st))
	ctx := t.Context()
	emma := f.stamp(t, "22@lid", "con_wa:22@lid")
	dm := f.conv(t, "22@lid")
	addr := conversations.Address{Connector: "whatsapp", Instance: "con_wa", Room: "22@lid"}

	in, _, err := f.svc.AppendUser(ctx, dm, conversations.UserTurn{Text: "Is the train booked?", Address: addr, Sender: "con_wa:22@lid", AudienceID: emma})
	if err != nil {
		t.Fatal(err)
	}
	if _, _, err := f.svc.AppendUser(ctx, dm, conversations.UserTurn{Text: "Event trigger whatsapp fired.", Address: addr, NoJournal: true}); err != nil {
		t.Fatal(err)
	}
	if err := f.svc.AppendSystem(ctx, dm, "a compaction recap"); err != nil {
		t.Fatal(err)
	}
	out, err := f.svc.AppendAssistant(ctx, dm, 1, "Yes, for Dec 29.")
	if err != nil {
		t.Fatal(err)
	}
	// The same own text within 15 minutes is one message (the echo rule).
	if _, err := f.svc.AppendAssistant(ctx, dm, 2, "Yes, for Dec 29."); err != nil {
		t.Fatal(err)
	}
	if n, err := f.svc.IngestAssistantTurns(ctx, "run_1", dm, []conversations.IncomingTurn{{Role: "assistant", Text: "Booked."}}); err != nil || n != 1 {
		t.Fatalf("ingest: %d %v", n, err)
	}
	if n, err := f.svc.IngestAssistantTurnsAt(ctx, "run_1", dm, -1, []conversations.IncomingTurn{{Role: "assistant", Text: "Booked."}}); err != nil || n != 0 {
		t.Fatalf("duplicate ingest: %d %v", n, err)
	}

	got := f.journal(t, dm)
	want := []journalRow{
		{kind: "message", dir: "in", owner: "ws", conv: dm, instance: "con_wa", room: "22@lid", person: "con_wa:22@lid", audience: emma, ref: in.ID, text: "Is the train booked?"},
		{kind: "message", dir: "out", owner: "ws", conv: dm, instance: "con_wa", room: "22@lid", audience: emma, ref: out.ID, text: "Yes, for Dec 29."},
		{kind: "message", dir: "out", owner: "ws", run: "run_1", conv: dm, instance: "con_wa", room: "22@lid", audience: emma, text: "Booked."},
	}
	if len(got) != len(want) {
		t.Fatalf("rows: %+v", got)
	}
	for i := range want {
		got[i].ref = map[bool]string{true: got[i].ref, false: ""}[want[i].ref != ""]
		if got[i] != want[i] {
			t.Errorf("row %d: %+v, want %+v", i, got[i], want[i])
		}
	}

	// A UI chat row is a row of the admins at the UI place.
	ui := f.conv(t)
	if _, _, err := f.svc.AppendUser(ctx, ui, conversations.UserTurn{Text: "Plan the trip", Address: conversations.Address{Connector: "ui", Room: "panel"}}); err != nil {
		t.Fatal(err)
	}
	if rows := f.journal(t, ui); len(rows) != 1 || rows[0].instance != audience.InstanceUI || rows[0].room != ui || rows[0].person != "admins" {
		t.Fatalf("UI row: %+v", rows)
	}

	if err := f.svc.Delete(ctx, dm); err != nil {
		t.Fatal(err)
	}
	if rows := f.journal(t, dm); len(rows) != 0 {
		t.Fatalf("after delete: %+v", rows)
	}
	var fts int
	if err := f.st.DB().QueryRow(`SELECT COUNT(*) FROM journal_fts WHERE journal_fts MATCH 'booked'`).Scan(&fts); err != nil || fts != 0 {
		t.Fatalf("index after delete: %d (err %v)", fts, err)
	}
}

// fritzOnly is one person, Fritz, the admin.
type fritzOnly struct{}

func (fritzOnly) PeopleOf(context.Context, string) ([]audience.Person, error) {
	return []audience.Person{{Name: "Fritz", IDs: []string{"fritz@example.com"}, Role: audience.RoleAdmin}}, nil
}

// related wires the journal to the fixture, adds the agent agt_e, and
// seeds one household note that the test messages match.
func (f audFixture) related(t *testing.T) string {
	t.Helper()
	ctx := t.Context()
	jr := journal.New(f.st)
	f.svc.WithJournal(jr)
	f.runs.WithJournal(jr)
	// The 250 ms bound skips the match on a loaded runner.
	f.runs.SetRelatedTimeout(waittest.D(5 * time.Second))
	f.exec(t, `INSERT INTO job_index (id, workspace_id, name, path, kind, updated_at) VALUES ('agt_e', 'ws', 'e', 'p', 'agent', ?)`,
		time.Now().UTC().Format(time.RFC3339))
	h, err := f.aud.Household(ctx)
	if err != nil {
		t.Fatal(err)
	}
	note, err := jr.Append(ctx, journal.Entry{OwnerID: "agt_e", Kind: journal.KindBooked, AudienceID: h.ID, Text: "Serra Verde train booked for Dec 29"})
	if err != nil {
		t.Fatal(err)
	}
	return note
}

// liveAgentRun adds a running fake run of agt_e in the conversation.
func (f audFixture) liveAgentRun(t *testing.T, convID, traceID string) string {
	t.Helper()
	conv, err := f.svc.Get(t.Context(), convID)
	if err != nil {
		t.Fatal(err)
	}
	run, err := f.runs.Create(t.Context(), runs.CreateOpts{
		WorkspaceID: "ws", JobID: "agt_e", JobName: "e", Kind: runs.KindAgent, Harness: "fake",
		ConversationKey: conv.Key, ConversationID: conv.ID, TraceID: traceID,
	})
	if err != nil {
		t.Fatal(err)
	}
	f.exec(t, `UPDATE runs SET status = 'running' WHERE id = ?`, run.ID)
	return run.ID
}

// injected returns the texts of the message events of a run.
func (f audFixture) injected(t *testing.T, runID string) []string {
	t.Helper()
	evs, err := f.runs.EventsSince(t.Context(), runID, 0, 100)
	if err != nil {
		t.Fatal(err)
	}
	var out []string
	for _, ev := range evs {
		var d map[string]string
		if ev.Kind == "user" && json.Unmarshal(ev.Detail, &d) == nil {
			out = append(out, d["text"])
		}
	}
	return out
}

const relatedText = "is the serra verde train booked?"

// TestDeliverUsesSendChat: an app message and an assistant mail into a live
// run reach it with the related-now lines first.
func TestDeliverUsesSendChat(t *testing.T) {
	t.Parallel()
	t.Run("app message", func(t *testing.T) {
		t.Parallel()
		f := newAudFixtureOf(t, fritzOnly{})
		note := f.related(t)
		c, err := f.svc.Create(t.Context(), conversations.CreateOpts{Workspace: "ws", OperatorID: "agt_e", OriginChannel: "ui"})
		if err != nil {
			t.Fatal(err)
		}
		run := f.liveAgentRun(t, c.ID, "")
		res, err := f.svc.Send(t.Context(), c.ID, conversations.SendOpts{Text: relatedText})
		if err != nil || res.Delivery != conversations.DeliveryInjected || res.RunID != run {
			t.Fatalf("send %+v %v", res, err)
		}
		wantRelated(t, f.injected(t, run), note)
	})
	t.Run("assistant mail", func(t *testing.T) {
		t.Parallel()
		f := newAudFixtureOf(t, fritzOnly{})
		note := f.related(t)
		addr := conversations.Address{Connector: "email", Instance: "email", Room: "fritz@example.com"}
		convID, err := f.svc.EnsureForChannel(t.Context(), "ws", "agt_e", addr)
		if err != nil {
			t.Fatal(err)
		}
		run := f.liveAgentRun(t, convID, "")
		res, err := f.svc.Ask(t.Context(), conversations.AskOpts{Workspace: "ws", OperatorID: "agt_e", Address: addr, Text: relatedText})
		if err != nil || res.Delivery != conversations.DeliveryInjected || res.RunID != run {
			t.Fatalf("ask %+v %v", res, err)
		}
		wantRelated(t, f.injected(t, run), note)
	})
}

// TestSentRowsReachLiveRun: the next app message to a live run has the text
// that Trebi sent to the chat, one time. A chat with a window of other people
// does not show it.
func TestSentRowsReachLiveRun(t *testing.T) {
	t.Parallel()
	f := newAudFixture(t)
	f.stamp(t, "11@lid", "con_wa:11@lid")
	f.stamp(t, "22@lid", "con_wa:22@lid")
	for _, tc := range []struct {
		name  string
		rooms []string
		want  bool
	}{
		{"one window", []string{"22@lid"}, true},
		{"a window of another person", []string{"22@lid", "11@lid"}, false},
	} {
		convID := f.conv(t, tc.rooms...)
		f.exec(t, `UPDATE conversations SET operator_id = 'agt_e' WHERE id = ?`, convID)
		run := f.liveAgentRun(t, convID, "")
		addr := conversations.Address{Instance: "con_wa", Room: "22@lid"}
		for range 2 {
			if err := f.svc.AppendSent(t.Context(), convID, "o-"+convID, "Lunch is at one.", addr, []string{"m-" + convID}); err != nil {
				t.Fatal(err)
			}
		}
		for _, text := range []string{"what time?", "thanks"} {
			if _, err := f.svc.Send(t.Context(), convID, conversations.SendOpts{Text: text}); err != nil {
				t.Fatal(err)
			}
		}
		got := f.injected(t, run)
		if len(got) != 2 || strings.Count(got[0], "Lunch is at one.") == 1 != tc.want || strings.Contains(got[1], "Lunch") {
			t.Fatalf("%s: messages %q, want the sent text %v", tc.name, got, tc.want)
		}
	}
}

// gateHandlers blocks the first wake until open closes.
type gateHandlers struct {
	in, open chan struct{}
	once     sync.Once
}

func (g *gateHandlers) HandlerJob(context.Context, *conversations.Conversation) (string, string, bool) {
	g.once.Do(func() {
		close(g.in)
		<-g.open
	})
	return "", "", false
}

// TestSendRetry: a repeat with the key of a message never delivers it twice. A
// repeat after a failed delivery delivers the stored message.
func TestSendRetry(t *testing.T) {
	t.Parallel()
	ctx := t.Context()
	st, err := storetest.OpenPath(filepath.Join(t.TempDir(), "c.db"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = st.Close() })
	q := dispatch.NewQueue(st)
	gate := &gateHandlers{in: make(chan struct{}), open: make(chan struct{})}
	ws := workspaces.New(st)
	w, err := ws.AddWith(ctx, workspaces.AddOpts{Path: t.TempDir(), Name: "home"})
	if err != nil {
		t.Fatal(err)
	}
	svc := conversations.New(st).WithQueue(q).WithWorkspaces(ws)
	svc.BindChatHandlers(gate)
	c, err := svc.Create(ctx, conversations.CreateOpts{Workspace: w.ID, OperatorID: "agt_e", OriginChannel: "ui"})
	if err != nil {
		t.Fatal(err)
	}
	// check wants n rows in the chat and in the queue.
	check := func(n int) {
		t.Helper()
		msgs, err := svc.ListMessages(ctx, c.ID, conversations.MessageListOpts{})
		if err != nil {
			t.Fatal(err)
		}
		items, err := q.List(ctx, dispatch.ListOpts{Status: string(dispatch.QueuePending)})
		if err != nil || len(msgs) != n || len(items) != n {
			t.Fatalf("messages = %d, queued = %d, %v; want %d", len(msgs), len(items), err, n)
		}
	}

	ids := make(chan string, 2)
	send := func() {
		res, err := svc.Send(ctx, c.ID, conversations.SendOpts{Text: "one", IdempotencyKey: "k1"})
		if err != nil {
			t.Error(err)
			ids <- ""
			return
		}
		ids <- res.Message.ID
	}
	go send()
	<-gate.in
	go send()
	select {
	case <-ids:
		t.Fatal("the repeat did not wait for the first delivery")
	case <-time.After(50 * time.Millisecond):
	}
	close(gate.open)
	if a, b := <-ids, <-ids; a == "" || a != b {
		t.Fatalf("message ids %q and %q", a, b)
	}
	check(1)

	if _, err := st.DB().ExecContext(ctx, `CREATE TRIGGER full BEFORE INSERT ON event_queue BEGIN SELECT RAISE(ABORT, 'full'); END`); err != nil {
		t.Fatal(err)
	}
	two := conversations.SendOpts{Text: "two", IdempotencyKey: "k2"}
	if _, err := svc.Send(ctx, c.ID, two); err == nil {
		t.Fatal("the delivery did not fail")
	}
	if _, err := st.DB().ExecContext(ctx, `DROP TRIGGER full`); err != nil {
		t.Fatal(err)
	}
	for range 2 {
		if _, err := svc.Send(ctx, c.ID, two); err != nil {
			t.Fatal(err)
		}
		check(2)
	}
}

// TestSendAfterPowerChange: a live run with another Power does not take the
// message, but a run that waits for a person does: the message can be its answer.
func TestSendAfterPowerChange(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name  string
		power bool
		state runs.SessionState
		want  string
	}{
		{"same power", false, runs.SessionIdle, conversations.DeliveryInjected},
		{"other power", true, runs.SessionIdle, conversations.DeliveryQueued},
		{"other power, the run waits for a person", true, runs.SessionWaiting, conversations.DeliveryInjected},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			f := newAudFixtureOf(t, fritzOnly{})
			c, err := f.svc.Create(t.Context(), conversations.CreateOpts{Workspace: "ws", OperatorID: "agt_e", OriginChannel: "ui"})
			if err != nil {
				t.Fatal(err)
			}
			run := f.liveAgentRun(t, c.ID, "")
			f.runs.SetSessionState(t.Context(), run, tc.state, "test")
			if _, err := f.svc.Patch(t.Context(), c.ID, conversations.PatchOpts{Power: &tc.power}); err != nil {
				t.Fatal(err)
			}
			res, err := f.svc.Send(t.Context(), c.ID, conversations.SendOpts{Text: "yes"})
			if err != nil || res.Delivery != tc.want {
				t.Fatalf("send %+v %v, want %s", res, err, tc.want)
			}
			if got := len(f.injected(t, run)); (got == 1) != (tc.want == conversations.DeliveryInjected) {
				t.Fatalf("the run got %d messages", got)
			}
		})
	}
}

func wantRelated(t *testing.T, got []string, note string) {
	t.Helper()
	if len(got) != 1 || !strings.HasPrefix(got[0], "[trebi] Related now (") || !strings.Contains(got[0], "["+note+"]") ||
		!strings.HasSuffix(got[0], "\n\n"+relatedText) {
		t.Fatalf("injected %q", got)
	}
}

// peopleOf is the people source of the audience service.
type peopleOf interface {
	PeopleOf(context.Context, string) ([]audience.Person, error)
}

func newAudFixtureOf(t *testing.T, people peopleOf) audFixture {
	t.Helper()
	st, err := storetest.OpenPath(filepath.Join(t.TempDir(), "c.db"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = st.Close() })
	aud := audience.New(st, people, func(string) string { return "" })
	r := runs.New(st, nil, nil)
	svc := conversations.New(st).WithRuns(r).WithQueue(dispatch.NewQueue(st)).WithAudience(aud)
	r.WithViewers(svc, aud)
	svc.WithAssistant(stubPrompter{svc: svc})
	return audFixture{svc: svc, st: st, aud: aud, runs: r}
}

func TestListHidesAppChannel(t *testing.T) {
	svc := newAppThreads(t, "app:art_1:owner:cth_1", "app:art_1:owner:cth_2", "app:art_1:tailnet:a_b:cth_3", "app:art_1:tailnet:A_B:cth_4")
	count := func(list []conversations.Conversation, err error) int {
		t.Helper()
		if err != nil {
			t.Fatal(err)
		}
		return len(list)
	}
	if n := count(svc.List(t.Context(), conversations.ListOpts{Workspace: "ws"})); n != 0 {
		t.Fatalf("default list: %d", n)
	}
	if n := count(svc.List(t.Context(), conversations.ListOpts{Workspace: "ws", Channel: conversations.ChannelApp})); n != 4 {
		t.Fatalf("app list: %d", n)
	}
	if n := count(svc.ListByKeyPrefix(t.Context(), "ws", "app:art_1:tailnet:a_b:", conversations.ListOpts{})); n != 1 {
		t.Fatalf("one viewer: %d", n)
	}
	first, err := svc.ListByKeyPrefix(t.Context(), "ws", "app:art_1:owner:", conversations.ListOpts{Limit: 1})
	if count(first, err) != 1 || !strings.HasSuffix(first[0].Key, "cth_2") {
		t.Fatalf("first page: %v", first)
	}
	next, err := svc.ListByKeyPrefix(t.Context(), "ws", "app:art_1:owner:", conversations.ListOpts{Limit: 1, Cursor: first[0].ID})
	if count(next, err) != 1 || !strings.HasSuffix(next[0].Key, "cth_1") {
		t.Fatalf("next page: %v", next)
	}
	if n, err := svc.DeleteByKeyPrefix(t.Context(), "ws", "app:art_1:owner:"); err != nil || n != 2 {
		t.Fatalf("delete: %d %v", n, err)
	}
	if n := count(svc.List(t.Context(), conversations.ListOpts{Workspace: "ws", Channel: conversations.ChannelApp})); n != 2 {
		t.Fatalf("after delete: %d", n)
	}
}

func newAppThreads(t *testing.T, keys ...string) *conversations.Service {
	t.Helper()
	st, err := storetest.OpenPath(filepath.Join(t.TempDir(), "c.db"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = st.Close() })
	svc := conversations.New(st)
	for _, key := range keys {
		if _, err := svc.Create(t.Context(), conversations.CreateOpts{Workspace: "ws", OriginChannel: conversations.ChannelApp, Key: key}); err != nil {
			t.Fatal(err)
		}
	}
	return svc
}

// markRig is one thread in a workspace with the people Fritz and Emma.
func markRig(t *testing.T) (*conversations.Service, *conversations.Conversation) {
	t.Helper()
	ctx := context.Background()
	st, err := storetest.OpenPath(filepath.Join(t.TempDir(), "t.db"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = st.Close() })
	ws := workspaces.New(st)
	w, err := ws.AddWith(ctx, workspaces.AddOpts{Path: t.TempDir(), Name: "home", People: []audience.Person{
		{Name: "Fritz", IDs: []string{"fritz@x.io"}, Role: audience.RoleAdmin}, {Name: "Emma", IDs: []string{"emma@x.io"}},
	}})
	if err != nil {
		t.Fatal(err)
	}
	svc := conversations.New(st).WithWorkspaces(ws)
	c, err := svc.Create(ctx, conversations.CreateOpts{Workspace: w.ID, OriginChannel: "ui"})
	if err != nil {
		t.Fatal(err)
	}
	return svc, c
}

// TestViewerOfPersonThread: the app windows of a chat that a person started
// are for that person and the persons of the share.
func TestViewerOfPersonThread(t *testing.T) {
	t.Parallel()
	st, err := storetest.OpenPath(filepath.Join(t.TempDir(), "p.db"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = st.Close() })
	wss := workspaces.New(st)
	ws, err := wss.AddWith(t.Context(), workspaces.AddOpts{Path: t.TempDir(), Name: "home", People: []audience.Person{
		{Name: "Fritz", IDs: []string{"fritz@x.io"}, Role: audience.RoleAdmin},
		{Name: "Emma", IDs: []string{"emma@x.io"}},
	}})
	if err != nil {
		t.Fatal(err)
	}
	svc := conversations.New(st).WithWorkspaces(wss).WithAudience(audience.New(st, wss, func(string) string { return "" }))
	var owner string
	svc.BindOwner(func() string { return owner })
	n := 0
	for _, tc := range []struct {
		name, key, owner string
		share            []string
		want             []audience.Member
	}{
		{"no person", "", "", nil, []audience.Member{audience.Admins}},
		{"a person", conversations.PersonKeyPrefix("Emma"), "", nil, []audience.Member{"person:Emma"}},
		{"shared", conversations.PersonKeyPrefix("Emma"), "", []string{"fritz"}, []audience.Member{"person:Emma", "person:Fritz"}},
		{"the owner", conversations.PersonKeyPrefix(""), "fritz", nil, []audience.Member{"person:Fritz"}},
		{"an unknown owner", conversations.PersonKeyPrefix(""), "Leo", nil, []audience.Member{audience.Admins}},
		{"no owner", conversations.PersonKeyPrefix(""), "", nil, []audience.Member{audience.Admins}},
		{"a person who left", conversations.PersonKeyPrefix("Leo"), "", nil, []audience.Member{"person:leo"}},
	} {
		owner = tc.owner
		opts := conversations.CreateOpts{Workspace: ws.ID, OriginChannel: conversations.ChannelUI}
		if tc.key != "" {
			n++
			opts.Key = tc.key + strconv.Itoa(n)
		}
		c, err := svc.Create(t.Context(), opts)
		if err != nil {
			t.Fatal(err)
		}
		if err := svc.SetPeople(t.Context(), c.ID, tc.share, nil, ""); err != nil {
			t.Fatal(err)
		}
		v, err := svc.Viewer(t.Context(), ws.ID, c.ID)
		if err != nil || !slices.Equal(v.Members, tc.want) {
			t.Errorf("%s: %v %v, want %v", tc.name, v.Members, err, tc.want)
		}
	}
}
