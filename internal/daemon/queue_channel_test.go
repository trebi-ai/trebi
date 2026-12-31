package daemon_test

import (
	"context"
	"encoding/binary"
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	agentwire "github.com/trebi-ai/agent-wire"
	"github.com/trebi-ai/trebi/internal/alerts"
	"github.com/trebi-ai/trebi/internal/assistant"
	"github.com/trebi-ai/trebi/internal/audience"
	"github.com/trebi-ai/trebi/internal/connectors"
	"github.com/trebi-ai/trebi/internal/connectors/manifest"
	"github.com/trebi-ai/trebi/internal/conversations"
	"github.com/trebi-ai/trebi/internal/daemon"
	"github.com/trebi-ai/trebi/internal/dispatch"
	"github.com/trebi-ai/trebi/internal/home"
	"github.com/trebi-ai/trebi/internal/job"
	"github.com/trebi-ai/trebi/internal/journal"
	"github.com/trebi-ai/trebi/internal/questions"
	"github.com/trebi-ai/trebi/internal/routing"
	"github.com/trebi-ai/trebi/internal/routing/routingtest"
	"github.com/trebi-ai/trebi/internal/runs"
	"github.com/trebi-ai/trebi/internal/speech"
	"github.com/trebi-ai/trebi/internal/store"
	"github.com/trebi-ai/trebi/internal/storetest"
	"github.com/trebi-ai/trebi/internal/waittest"
	"github.com/trebi-ai/trebi/internal/workspaces"
)

// TestAgentChannelItemQueuesReply proves the inbound side of a connector
// channel for an agent lane (plan G.2, G.3): the dispatched item writes a
// channel-typed user turn into the conversation the channel points at, and
// the turn that follows it becomes one pending outbox row. The extract sets
// a thread key; the reply still goes to the event's channel ref (P1-29).
// The item is the shape a trigger queues: the message is only the text var,
// never the AGENT.md body.
func TestAgentChannelItemQueuesReply(t *testing.T) {
	dir := t.TempDir()
	home.SetBase(dir)
	t.Setenv("TREBI_HOME", dir)
	t.Setenv("TREBI_FAKE_HARNESS", "1")
	t.Cleanup(func() { home.SetBase("") })

	agentDir := filepath.Join(dir, "ws", "agents", "ops")
	if err := os.MkdirAll(agentDir, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(agentDir, "AGENT.md"),
		[]byte("---\ntitle: Ops\nharness: fake\n---\n\nAnswer the message.\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	st, err := storetest.OpenPath(filepath.Join(dir, "trebi.db"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = st.Close() })

	ctx := context.Background()
	cp := daemon.New(st, daemon.Options{QueueInterval: 30 * time.Millisecond})
	chat, err := cp.Connectors.Create(ctx, connectors.Connection{Type: "chat", Slug: "chat", From: connectors.FromInline, Manifest: &manifest.Manifest{
		Schema: manifest.SchemaID, Name: "chat", Title: "Chat", Description: "Test chat", Version: "1.0.0",
		Events: &manifest.Events{
			Protocol: manifest.ProtocolConnector, Command: "sleep 60",
			Types: []manifest.EventType{{Type: "message"}},
		},
		Channel: &manifest.Channel{Features: []string{"typing"}},
	}})
	if err != nil {
		t.Fatal(err)
	}
	ws, err := cp.Workspaces.Add(ctx, filepath.Join(dir, "ws"), "ws")
	if err != nil {
		t.Fatal(err)
	}
	if err := cp.Workspaces.RebuildIndex(ctx, ws); err != nil {
		t.Fatal(err)
	}

	if _, err := st.DB().ExecContext(ctx, `INSERT INTO events
		(id, connector, instance, received_at, summary, raw_json, trace_id, room) VALUES (?,?,?,?,?,?,?,?)`,
		"evt-1", "chat", chat.ID, time.Now().UTC().Format(time.RFC3339Nano), "", "{}", "tr", "u1"); err != nil {
		t.Fatal(err)
	}
	item := &dispatch.QueueItem{
		Connector:   chat.ID,
		WorkspaceID: ws.ID,
		JobID:       indexID(t, st, ws.ID, "ops"), JobName: "ops",
		Kind:            "agent",
		ConversationKey: "thread-7",
		EventID:         "evt-1",
		EventRaw:        `{"chat_id":"u1","text":"status?"}`,
		Vars:            map[string]string{"text": "status?"},
		Status:          dispatch.QueuePending,
	}
	if err := dispatch.NewQueue(st).Enqueue(ctx, item); err != nil {
		t.Fatal(err)
	}

	runCtx, cancel := context.WithCancel(ctx)
	defer cancel()
	cp.Start(runCtx)
	defer cp.Stop()

	if status, _, _ := waitQueue(t, st, item.ID, func(s, _, _ string) bool { return s == "done" }); status != "done" {
		t.Fatalf("item status=%s want done", status)
	}

	var convID, channelType, instance, channelRef, text string
	if err := st.DB().QueryRowContext(ctx, `SELECT conversation_id, connector, instance, room, text
		FROM conversation_messages WHERE role='user' ORDER BY id LIMIT 1`).
		Scan(&convID, &channelType, &instance, &channelRef, &text); err != nil {
		t.Fatalf("user turn: %v", err)
	}
	if channelType != "chat" || instance != chat.ID || channelRef != "u1" || text != "status?" {
		t.Fatalf("user turn %q %q %q %q; want chat %s u1 status?", channelType, instance, channelRef, text, chat.ID)
	}

	// Each block of a turn arrives as its own pending outbox row, and a
	// second call never writes a row twice.
	if _, err := cp.Conversations.AppendAssistant(ctx, convID, 1, "_checking_"); err != nil {
		t.Fatal(err)
	}
	if _, err := cp.Conversations.AppendAssistant(ctx, convID, 1, "all good"); err != nil {
		t.Fatal(err)
	}
	if err := cp.Channels.SendReplies(ctx, convID, ""); err != nil {
		t.Fatal(err)
	}
	if err := cp.Channels.SendReplies(ctx, convID, ""); err != nil {
		t.Fatal(err)
	}
	var rows int
	var status, ref string
	if err := st.DB().QueryRowContext(ctx, `SELECT COUNT(*), MIN(status), MIN(room) FROM outbox WHERE kind='channel'`).
		Scan(&rows, &status, &ref); err != nil {
		t.Fatal(err)
	}
	if rows != 2 || status != "pending" || ref != "u1" {
		t.Fatalf("outbox rows=%d status=%q ref=%q; want 2 pending u1", rows, status, ref)
	}
}

// TestChannelPointerIsWorkspaceScoped proves EnsureForChannel keys the pointer
// by workspace (plan G.2): two workspaces hold two conversations for one ref.
func TestChannelPointerIsWorkspaceScoped(t *testing.T) {
	dir := t.TempDir()
	home.SetBase(dir)
	t.Setenv("TREBI_HOME", dir)
	t.Cleanup(func() { home.SetBase("") })

	st, err := storetest.OpenPath(filepath.Join(dir, "trebi.db"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = st.Close() })

	ctx := context.Background()
	conv := conversations.New(st)
	first, err := conv.EnsureForChannel(ctx, "ws-a", "", conversations.Address{Connector: "chat", Room: "u1"})
	if err != nil {
		t.Fatal(err)
	}
	second, err := conv.EnsureForChannel(ctx, "ws-b", "", conversations.Address{Connector: "chat", Room: "u1"})
	if err != nil {
		t.Fatal(err)
	}
	if first == second {
		t.Fatalf("both workspaces point at conversation %s; want one each", first)
	}
	again, err := conv.EnsureForChannel(ctx, "ws-a", "", conversations.Address{Connector: "chat", Room: "u1"})
	if err != nil {
		t.Fatal(err)
	}
	if again != first {
		t.Fatalf("second ensure=%s want %s", again, first)
	}
}

// TestReplyJobBindsOwnerConversation proves the chat side of a job trigger
// (TREBI-650): a chat: reply job writes the inbound message into the chat of
// its owner agent and runs in that conversation. A listen job (no chat)
// writes nothing to a chat. An app message into the claimed chat queues a
// run of the reply job, not a wake of the agent.
func TestReplyJobBindsOwnerConversation(t *testing.T) {
	dir := t.TempDir()
	prompts := filepath.Join(dir, "prompts")
	t.Setenv("TREBI_FAKE_HARNESS_CMD", `printf '%s\n=====\n' "$TREBI_FAKE_PROMPT" >> `+prompts+`; echo "$TREBI_RUN_COMPLETE"`)
	home.SetBase(dir)
	t.Setenv("TREBI_HOME", dir)
	t.Setenv("TREBI_FAKE_HARNESS", "1")
	t.Cleanup(func() { home.SetBase("") })

	files := map[string]string{
		"ws/agents/ellis/AGENT.md":      "---\ntitle: Ellis\nharness: fake\n---\n\nEllis.\n",
		"ws/agents/ellis/italy/JOB.md":  "---\nharness: fake\n---\n\nAnswer about Italy.\n",
		"ws/agents/ellis/listen/JOB.md": "---\nharness: fake\n---\n\nTake notes.\n",
	}
	routingtest.Write(t, filepath.Join(dir, "ws"), "chat", routing.File{Routes: []routing.Route{
		{ID: "rt_00000000c1", Job: "ellis/italy", Gets: routing.GetsEveryMessage, Filter: job.TriggerYAML{Rooms: []string{"r1"}, Chat: "reply"}},
		{ID: "rt_00000000c2", Job: "ellis/listen", Gets: routing.GetsEveryMessage, Filter: job.TriggerYAML{Rooms: []string{"r2"}}},
	}})
	for rel, md := range files {
		p := filepath.Join(dir, rel)
		if err := os.MkdirAll(filepath.Dir(p), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(p, []byte(md), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	st, err := storetest.OpenPath(filepath.Join(dir, "trebi.db"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = st.Close() })

	ctx := context.Background()
	cp := daemon.New(st, daemon.Options{QueueInterval: 30 * time.Millisecond})
	chat, err := cp.Connectors.Create(ctx, connectors.Connection{Type: "chat", Slug: "chat", From: connectors.FromInline, Manifest: &manifest.Manifest{
		Schema: manifest.SchemaID, Name: "chat", Title: "Chat", Description: "Test chat", Version: "1.0.0",
		Events: &manifest.Events{
			Protocol: manifest.ProtocolConnector, Command: "sleep 60",
			Types: []manifest.EventType{{Type: "message"}},
		},
		Channel: &manifest.Channel{},
	}})
	if err != nil {
		t.Fatal(err)
	}
	ws, err := cp.Workspaces.Add(ctx, filepath.Join(dir, "ws"), "ws")
	if err != nil {
		t.Fatal(err)
	}
	if err := cp.Workspaces.RebuildIndex(ctx, ws); err != nil {
		t.Fatal(err)
	}
	ellisID := indexID(t, st, ws.ID, "ellis")
	italyID := indexID(t, st, ws.ID, "ellis/italy")

	runCtx, cancel := context.WithCancel(ctx)
	defer cancel()
	cp.Start(runCtx)
	defer cp.Stop()

	q := dispatch.NewQueue(st)
	enqueue := func(evID, room, jobName, route string) *dispatch.QueueItem {
		t.Helper()
		if _, err := st.DB().ExecContext(ctx, `INSERT INTO events
			(id, connector, instance, received_at, summary, raw_json, trace_id, room) VALUES (?,?,?,?,?,?,?,?)`,
			evID, "chat", chat.ID, time.Now().UTC().Format(time.RFC3339Nano), "", "{}", "tr-"+evID, room); err != nil {
			t.Fatal(err)
		}
		item := &dispatch.QueueItem{
			Connector: chat.ID, WorkspaceID: ws.ID,
			JobID: indexID(t, st, ws.ID, jobName), JobName: jobName,
			Kind: runs.KindJob, ConversationKey: room, EventID: evID, RouteID: route,
			EventRaw: `{"chat_id":"` + room + `","text":"hello"}`,
			Vars:     map[string]string{"text": "hello", "room": room},
			Status:   dispatch.QueuePending,
		}
		if err := q.Enqueue(ctx, item); err != nil {
			t.Fatal(err)
		}
		if status, _, _ := waitQueue(t, st, item.ID, func(s, _, _ string) bool { return s == "done" }); status != "done" {
			t.Fatalf("%s item status=%s want done", jobName, status)
		}
		return item
	}

	enqueue("evt-r1", "r1", "ellis/italy", "rt_00000000c1")
	var convID, operator, text string
	if err := st.DB().QueryRowContext(ctx, `SELECT m.conversation_id, c.operator_id, m.text
		FROM conversation_messages m JOIN conversations c ON c.id = m.conversation_id
		WHERE m.role='user' AND m.room='r1'`).Scan(&convID, &operator, &text); err != nil {
		t.Fatalf("user turn: %v", err)
	}
	if operator != ellisID || text != "hello" {
		t.Fatalf("operator=%s text=%q; want %s hello", operator, text, ellisID)
	}
	var runConv, runKind string
	if err := st.DB().QueryRowContext(ctx, `SELECT COALESCE(conversation_id,''), kind FROM runs WHERE job_id=?`, italyID).
		Scan(&runConv, &runKind); err != nil {
		t.Fatal(err)
	}
	if runConv != convID || runKind != runs.KindJob {
		t.Fatalf("run conversation=%q kind=%s; want %s job", runConv, runKind, convID)
	}

	enqueue("evt-r2", "r2", "ellis/listen", "rt_00000000c2")
	var n int
	if err := st.DB().QueryRowContext(ctx, `SELECT COUNT(*) FROM conversation_messages WHERE room='r2'`).Scan(&n); err != nil {
		t.Fatal(err)
	}
	if n != 0 {
		t.Fatalf("listen job wrote %d chat rows; want 0", n)
	}

	conv, err := cp.Conversations.Get(ctx, convID)
	if err != nil {
		t.Fatal(err)
	}
	if conv.JobID != italyID || conv.JobName != "ellis/italy" {
		t.Fatalf("conversation job=%q %q; want %s ellis/italy", conv.JobID, conv.JobName, italyID)
	}
	jobID, jobName, ok := cp.HandlerJob(ctx, conv)
	if !ok || jobID != italyID || jobName != "ellis/italy" {
		t.Fatalf("handler=%s %s %v; want %s ellis/italy", jobID, jobName, ok, italyID)
	}
	if _, err := cp.Conversations.Send(ctx, convID, conversations.SendOpts{Text: "from the app"}); err != nil {
		t.Fatal(err)
	}
	var kind, itemJob string
	if err := st.DB().QueryRowContext(ctx, `SELECT kind, job_id FROM event_queue WHERE connector=? ORDER BY id DESC LIMIT 1`,
		conversations.ConnectorConversation).Scan(&kind, &itemJob); err != nil {
		t.Fatal(err)
	}
	if kind != runs.KindJob || itemJob != italyID {
		t.Fatalf("app item kind=%s job=%s; want job %s", kind, itemJob, italyID)
	}
	prompted := func(text, want string) {
		t.Helper()
		waittest.Until(t, "the prompt of "+text+" with "+want, func() bool {
			b, _ := os.ReadFile(prompts)
			return slices.ContainsFunc(strings.Split(string(b), "\n=====\n"), func(p string) bool {
				return strings.Contains(p, "Message: "+text) && strings.Contains(p, want)
			})
		})
	}
	prompted("from the app", "Your reply shows in the app.")
	// A live run would take the answer as its next message, without a new prompt.
	waittest.Until(t, "the end of the app run", func() bool {
		var live int
		err := st.DB().QueryRowContext(ctx, `SELECT COUNT(*) FROM runs WHERE status='running'`).Scan(&live)
		return err == nil && live == 0
	})
	// The answer of a question comes back to the chat, and the reply goes there.
	if err := cp.Conversations.SendAnswer(ctx, convID, "qs_1", "Emma said yes"); err != nil {
		t.Fatal(err)
	}
	prompted("Emma said yes", "You reply in the Chat chat")
}

// TestNoteChannelUserCarriesAudience: the user row of a channel event keeps
// the audience of the event, not a later audience of the room.
func TestNoteChannelUserCarriesAudience(t *testing.T) {
	a := newChannelAgent(t)
	ctx := context.Background()
	place := audience.Place{Instance: a.chatID, Room: "u1"}
	heard, err := a.cp.Audience.Stamp(ctx, place, []audience.Member{audience.Member(a.chatID + ":u1")})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := a.st.DB().ExecContext(ctx, `INSERT INTO events
		(id, connector, instance, received_at, raw_json, trace_id, room, audience_id) VALUES (?,?,?,?,?,?,?,?)`,
		"evt-1", "chat", a.chatID, time.Now().UTC().Format(time.RFC3339Nano), "{}", "tr", "u1", heard); err != nil {
		t.Fatal(err)
	}
	// A second member joins after the event.
	if _, err := a.cp.Audience.Stamp(ctx, place, []audience.Member{audience.Member(a.chatID + ":u1"), audience.Member(a.chatID + ":u2")}); err != nil {
		t.Fatal(err)
	}
	item := &dispatch.QueueItem{
		Connector: a.chatID, WorkspaceID: a.wsID, JobID: a.jobID, JobName: "ops", Kind: "agent",
		ConversationKey: "u1", EventID: "evt-1", EventRaw: `{"chat_id":"u1","text":"status?"}`, Vars: map[string]string{"text": "status?"},
		Status: dispatch.QueuePending,
	}
	if err := dispatch.NewQueue(a.st).Enqueue(ctx, item); err != nil {
		t.Fatal(err)
	}
	a.start(t)
	if status, _, _ := waitQueue(t, a.st, item.ID, func(s, _, _ string) bool { return s == "done" }); status != "done" {
		t.Fatalf("item status=%s want done", status)
	}
	var got string
	if err := a.st.DB().QueryRowContext(ctx, `SELECT audience_id FROM conversation_messages WHERE role='user'`).Scan(&got); err != nil {
		t.Fatal(err)
	}
	if got != heard {
		t.Fatalf("user row audience %q, want the event audience %q", got, heard)
	}
}

// TestHopInheritsViewer: a run that takes a hop reads with the viewer of
// the run that sent it, not with the viewer of the pair conversation.
func TestHopInheritsViewer(t *testing.T) {
	a := newChannelAgent(t)
	ctx := context.Background()
	emma, err := a.cp.Audience.Stamp(ctx, audience.Place{Instance: a.chatID, Room: "22@lid"}, []audience.Member{audience.Member(a.chatID + ":22@lid")})
	if err != nil {
		t.Fatal(err)
	}
	now := time.Now().UTC().Format(time.RFC3339Nano)
	for _, q := range []struct {
		sql  string
		args []any
	}{
		{`INSERT INTO runs (id, workspace_id, job_id, kind, status, trace_id, started_at, updated_at, viewer_id, audience_id)
			VALUES ('run_sender',?,'job_x','agent','running','tr_hop',?,?,?,?)`, []any{a.wsID, now, now, emma, emma}},
		{`INSERT INTO chains (trace_id, workspace_id, root_kind, root_run_id, status, max_hops, max_turns, created_at, updated_at)
			VALUES ('tr_hop',?,'run','run_sender','open',5,20,?,?)`, []any{a.wsID, now, now}},
		{`INSERT INTO chain_hops (id, trace_id, workspace_id, kind, status, depth, path_json, from_kind, from_run_id, to_agent_id, text, created_at, updated_at)
			VALUES ('hop_1','tr_hop',?,'ask','queued',1,?,'run','run_sender',?,'look at this',?,?)`, []any{a.wsID, `["` + a.jobID + `"]`, a.jobID, now, now}},
	} {
		if _, err := a.st.DB().ExecContext(ctx, q.sql, q.args...); err != nil {
			t.Fatalf("%s: %v", q.sql, err)
		}
	}
	item := &dispatch.QueueItem{
		Connector: "chain", WorkspaceID: a.wsID, JobID: a.jobID, JobName: "ops", Kind: "agent",
		Prompt: "look at this", HopID: "hop_1", TraceID: "tr_hop", Status: dispatch.QueuePending,
	}
	if err := dispatch.NewQueue(a.st).Enqueue(ctx, item); err != nil {
		t.Fatal(err)
	}
	a.start(t)
	var viewer string
	waittest.UntilWake(t, a.st.BusWake, "the hop run", func() bool {
		return a.st.DB().QueryRowContext(ctx, `SELECT viewer_id FROM runs WHERE job_id=?`, a.jobID).Scan(&viewer) == nil
	})
	if viewer != emma {
		t.Fatalf("hop run viewer %q, want the sender viewer %q", viewer, emma)
	}
}

// TestSentRowsReachLiveSession: the next channel message to a live run has the
// text that Trebi sent to the chat, one time.
func TestSentRowsReachLiveSession(t *testing.T) {
	a := newChannelAgent(t)
	ctx := context.Background()
	addr := conversations.Address{Connector: "chat", Instance: a.chatID, Room: "u1"}
	aud, err := a.cp.Audience.Stamp(ctx, audience.Place{Instance: a.chatID, Room: "u1"}, []audience.Member{audience.Member(a.chatID + ":u1")})
	if err != nil {
		t.Fatal(err)
	}
	convID, err := a.cp.Conversations.EnsureForChannel(ctx, a.wsID, a.jobID, addr)
	if err != nil {
		t.Fatal(err)
	}
	conv, err := a.cp.Conversations.Get(ctx, convID)
	if err != nil {
		t.Fatal(err)
	}
	live, err := a.cp.Runs.Create(ctx, runs.CreateOpts{WorkspaceID: a.wsID, JobID: a.jobID, JobName: "ops", Kind: runs.KindAgent, Harness: "fake",
		ConversationKey: conv.Key, ConversationID: convID})
	if err != nil {
		t.Fatal(err)
	}
	if err := a.cp.Conversations.AppendSent(ctx, convID, "o1", "Emma asks: lunch at one?", addr, []string{"wa9"}); err != nil {
		t.Fatal(err)
	}
	a.start(t)
	for i, text := range []string{"yes", "bring wine"} {
		evt := fmt.Sprintf("evt-%d", i)
		if _, err := a.st.DB().ExecContext(ctx, `INSERT INTO events (id, connector, instance, received_at, raw_json, trace_id, room, audience_id)
			VALUES (?,'chat',?,?,'{}','tr',?,?)`, evt, a.chatID, time.Now().UTC().Format(time.RFC3339Nano), "u1", aud); err != nil {
			t.Fatal(err)
		}
		item := &dispatch.QueueItem{Connector: a.chatID, WorkspaceID: a.wsID, JobID: a.jobID, JobName: "ops", Kind: runs.KindAgent,
			ConversationKey: "u1", EventID: evt, Vars: map[string]string{"text": text}, Status: dispatch.QueuePending}
		if err := dispatch.NewQueue(a.st).Enqueue(ctx, item); err != nil {
			t.Fatal(err)
		}
		if status, _, _ := waitQueue(t, a.st, item.ID, func(s, _, _ string) bool { return s == "done" }); status != "done" {
			t.Fatalf("item status=%s want done", status)
		}
		var got string
		if err := a.st.DB().QueryRow(`SELECT detail_json FROM run_events WHERE run_id=? AND kind='coalesce' ORDER BY id DESC LIMIT 1`, live.ID).Scan(&got); err != nil {
			t.Fatal(err)
		}
		if !strings.Contains(got, text) || strings.Contains(got, "Emma asks: lunch at one?") != (i == 0) {
			t.Fatalf("message %d of the live run = %s", i, got)
		}
	}
}

type channelAgent struct {
	cp     *daemon.ControlPlane
	st     *store.Store
	chatID string
	wsID   string
	jobID  string
}

// newChannelAgent is a daemon with one chat connection and one agent "ops".
func newChannelAgent(t *testing.T) channelAgent {
	t.Helper()
	return newChannelAgentAt(t, nil)
}

func (a channelAgent) start(t *testing.T) {
	t.Helper()
	ctx, cancel := context.WithCancel(context.Background())
	a.cp.Start(ctx)
	t.Cleanup(func() { cancel(); a.cp.Stop() })
}

// TestWakeOpenQuestions: a fresh agent wake in a room with an open question
// of its family gets the section and moves last_surfaced; a room with no
// question gets none; a message that quotes the ask gets the quote line. A
// question of the chat of Emma that waits for Fritz shows in the chats of
// Fritz, and not in the chat of Carla.
func TestWakeOpenQuestions(t *testing.T) {
	a := newChannelAgent(t)
	out := filepath.Join(t.TempDir(), "prompts")
	t.Setenv("TREBI_FAKE_HARNESS_CMD", `printf '%s\n=====\n' "$TREBI_FAKE_PROMPT" >> `+out+`; echo "$TREBI_RUN_COMPLETE"`)
	ctx := context.Background()
	member := []audience.Member{audience.Member(a.chatID + ":u1")}
	lf, err := a.cp.Audience.Stamp(ctx, audience.Place{Instance: a.chatID, Room: "lf"}, member)
	if err != nil {
		t.Fatal(err)
	}
	other, err := a.cp.Audience.Stamp(ctx, audience.Place{Instance: a.chatID, Room: "u9"}, member)
	if err != nil {
		t.Fatal(err)
	}
	// A question names a person of its workspace.
	people := []audience.Person{{Name: "Fritz", IDs: []string{"fritz@x.io", "chat:fr"}, Role: audience.RoleAdmin},
		{Name: "Emma", IDs: []string{"emma@x.io", "chat:em"}}, {Name: "Carla", IDs: []string{"chat:ca"}}}
	if _, err := a.cp.Workspaces.Patch(ctx, a.wsID, workspaces.Patch{People: &people}); err != nil {
		t.Fatal(err)
	}
	q, err := a.cp.Questions.Ask(ctx, questions.AskInput{WorkspaceID: a.wsID, OwnerID: a.jobID, Place: audience.Place{Instance: a.chatID, Room: "lf"},
		AudienceID: lf, Text: "What was the $276 for?", To: "Emma", MessageID: "wa1"})
	if err != nil {
		t.Fatal(err)
	}
	a.start(t)
	queue := dispatch.NewQueue(a.st)
	prompt := func(text string) (found string) {
		t.Helper()
		waittest.Until(quietT{t}, "the prompt of "+text, func() bool {
			b, _ := os.ReadFile(out)
			for _, p := range strings.Split(string(b), "\n=====\n") {
				if strings.Contains(p, text) {
					found = p
					return true
				}
			}
			return false
		})
		return found
	}
	wake := func(evt, room, aud, key, text string, vars map[string]string) string {
		t.Helper()
		if _, err := a.st.DB().ExecContext(ctx, `INSERT INTO events (id, connector, instance, received_at, raw_json, trace_id, room, audience_id)
			VALUES (?,?,?,?,?,?,?,?)`, evt, "chat", a.chatID, time.Now().UTC().Format(time.RFC3339Nano), "{}", "tr-"+evt, room, aud); err != nil {
			t.Fatal(err)
		}
		vars["text"] = text
		item := &dispatch.QueueItem{Connector: a.chatID, WorkspaceID: a.wsID, JobID: a.jobID, JobName: "ops", Kind: runs.KindAgent,
			ConversationKey: key, EventID: evt, EventRaw: `{"text":"` + text + `"}`, Vars: vars, Status: dispatch.QueuePending}
		if err := queue.Enqueue(ctx, item); err != nil {
			t.Fatal(err)
		}
		if status, _, _ := waitQueue(t, a.st, item.ID, func(s, _, _ string) bool { return s == "done" }); status != "done" {
			t.Fatalf("item status=%s want done", status)
		}
		return prompt(text)
	}

	got := wake("evt-1", "lf", lf, "lf", "status of the transfer?", map[string]string{})
	if !strings.Contains(got, "# Open questions in this chat\n- "+q.ID+" · asked ") || !strings.Contains(got, "waits for Emma: What was the $276 for?") ||
		!strings.Contains(got, "run `trebi question answer <id> --text") {
		t.Fatalf("wake lacks the section:\n%s", got)
	}
	var surfaced string
	if err := a.st.DB().QueryRowContext(ctx, `SELECT COALESCE(last_surfaced, '') FROM questions WHERE id = ?`, q.ID).Scan(&surfaced); err != nil || surfaced == "" {
		t.Fatalf("last_surfaced %q (err %v)", surfaced, err)
	}

	if got := wake("evt-2", "u9", other, "u9", "hello there", map[string]string{}); strings.Contains(got, "# Open questions") {
		t.Fatalf("room with no question has the section:\n%s", got)
	}

	got = wake("evt-3", "lf", lf, "lf-2", "it was the rent", map[string]string{"reply_to": "wa1"})
	if want := "[trebi] This message quotes question " + q.ID + " (ops: What was the $276 for?). If it answers it, run `trebi question answer " + q.ID; !strings.Contains(got, want) {
		t.Fatalf("wake lacks the quote line %q:\n%s", want, got)
	}

	stamp := func(place audience.Place, members ...audience.Member) string {
		t.Helper()
		id, err := a.cp.Audience.Stamp(ctx, place, members)
		if err != nil {
			t.Fatal(err)
		}
		return id
	}
	emma, fritz, carla := audience.ChannelMember(a.chatID, "em"), audience.ChannelMember(a.chatID, "fr"), audience.ChannelMember(a.chatID, "ca")
	theater, err := a.cp.Questions.Ask(ctx, questions.AskInput{WorkspaceID: a.wsID, OwnerID: a.jobID, ConversationID: "conv-emma",
		Place: audience.Place{Instance: a.chatID, Room: "em"}, Text: "Theater on Friday?", To: "Fritz",
		AudienceID: stamp(audience.Place{Instance: "question", Room: "q"}, emma, audience.PersonMember("Fritz"))})
	if err != nil {
		t.Fatal(err)
	}
	var itemID string
	waittest.UntilWake(t, a.st.BusWake, "the Inbox item of the question", func() bool {
		return a.st.DB().QueryRowContext(ctx, `SELECT id FROM inbox_items WHERE subject = ?`, "question/"+theater.ID).Scan(&itemID) == nil
	})
	if err := a.cp.Questions.LinkItem(ctx, itemID, a.chatID, []string{"wa7"}); err != nil {
		t.Fatal(err)
	}
	const elsewhere = "--by \"Fritz\"`. The answer goes to the chat that asked. Write only the answer."
	fritzAud := stamp(audience.Place{Instance: a.chatID, Room: "fr"}, fritz)
	if got := wake("evt-4", "fr", fritzAud, "fr", "good morning", map[string]string{}); !strings.Contains(got, "- "+theater.ID+" · asked ") || !strings.Contains(got, elsewhere) {
		t.Fatalf("the chat of Fritz lacks the question:\n%s", got)
	}
	if got := wake("evt-5", "fr", fritzAud, "fr-2", "yes with pleasure", map[string]string{"reply_to": "wa7"}); !strings.Contains(got, "[trebi] This message quotes question "+theater.ID) ||
		strings.Count(got, elsewhere) != 2 {
		t.Fatalf("the quote of the alert lacks the quote line:\n%s", got)
	}
	app, err := a.cp.Conversations.Create(ctx, conversations.CreateOpts{Workspace: a.wsID, OperatorID: a.jobID, OriginChannel: "ui", Key: conversations.PersonKeyPrefix("Fritz") + "k"})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := a.cp.Conversations.Send(ctx, app.ID, conversations.SendOpts{Text: "hello from the app"}); err != nil {
		t.Fatal(err)
	}
	if got := prompt("hello from the app"); !strings.Contains(got, "- "+theater.ID+" · asked ") {
		t.Fatalf("the app chat of Fritz lacks the question:\n%s", got)
	}
	carlaAud := stamp(audience.Place{Instance: a.chatID, Room: "ca"}, carla)
	if got := wake("evt-6", "ca", carlaAud, "ca", "any news", map[string]string{"reply_to": "wa7"}); strings.Contains(got, theater.ID) {
		t.Fatalf("the chat of Carla shows the question:\n%s", got)
	}
}

// TestAnswerReturnsToAsker: an answer from outside the chat that asked goes to
// that chat one time. A second try after a stop between the send and the mark
// sends nothing.
func TestAnswerReturnsToAsker(t *testing.T) {
	const want = `[trebi] Fritz answered your question "Theater on Friday?": Yes, at eight`
	ctx := context.Background()
	fritz := questions.CloseInput{Text: "Yes, at eight", By: "Fritz"}
	otherRun := questions.CloseInput{Text: "Yes, at eight", By: "Fritz", RunID: "run_x", ConversationID: "conv-fritz"}
	setup := func(t *testing.T, now func() time.Time) (channelAgent, string) {
		t.Helper()
		a := newChannelAgentAt(t, now)
		addr := conversations.Address{Connector: "chat", Instance: a.chatID, Room: "em"}
		if _, err := a.cp.Audience.Stamp(ctx, audience.Place{Instance: a.chatID, Room: "em"}, []audience.Member{audience.ChannelMember(a.chatID, "em")}); err != nil {
			t.Fatal(err)
		}
		convID, err := a.cp.Conversations.EnsureForChannel(ctx, a.wsID, a.jobID, addr)
		if err != nil {
			t.Fatal(err)
		}
		return a, convID
	}
	ask := func(t *testing.T, a channelAgent, convID string) questions.Question {
		t.Helper()
		q, err := a.cp.Questions.Ask(ctx, questions.AskInput{WorkspaceID: a.wsID, OwnerID: a.jobID, ConversationID: convID,
			Place: audience.Place{Instance: a.chatID, Room: "em"}, Text: "Theater on Friday?"})
		if err != nil {
			t.Fatal(err)
		}
		return q
	}
	waiting := func(t *testing.T, a channelAgent) int {
		t.Helper()
		list, err := a.cp.Questions.Unreturned(ctx, time.Now().Add(24*time.Hour))
		if err != nil {
			t.Fatal(err)
		}
		return len(list)
	}
	count := func(t *testing.T, a channelAgent, query string, args ...any) int {
		t.Helper()
		var n int
		if err := a.st.DB().QueryRowContext(ctx, query, args...).Scan(&n); err != nil {
			t.Fatal(err)
		}
		return n
	}
	const rows = `SELECT COUNT(*) FROM conversation_messages WHERE conversation_id = ? AND role = 'user' AND text = ?`

	for _, tc := range []struct {
		name   string
		live   bool
		answer questions.CloseInput
	}{
		{"an ended run and an answer in the app", false, fritz},
		{"an ended run and an answer by a run in another chat", false, otherRun},
		{"a live run and an answer in the app", true, fritz},
		{"a live run and an answer by a run in another chat", true, otherRun},
	} {
		t.Run(tc.name, func(t *testing.T) {
			a, convID := setup(t, nil)
			// The agent gets the answer in a wake, or in its live run.
			wakes, args := `SELECT COUNT(*) FROM event_queue WHERE prompt = ?`, []any{want}
			if tc.live {
				conv, err := a.cp.Conversations.Get(ctx, convID)
				if err != nil {
					t.Fatal(err)
				}
				run, err := a.cp.Runs.Create(ctx, runs.CreateOpts{WorkspaceID: a.wsID, JobID: a.jobID, JobName: "ops", Kind: runs.KindAgent, Harness: "fake",
					ConversationKey: conv.Key, ConversationID: convID})
				if err != nil {
					t.Fatal(err)
				}
				wakes, args = `SELECT COUNT(*) FROM run_events WHERE run_id = ? AND kind = 'user' AND detail_json LIKE '%Yes, at eight%'`, []any{run.ID}
			}
			q := ask(t, a, convID)
			if _, err := a.cp.Questions.Answer(ctx, q.ID, journal.ReadScope{}, tc.answer); err != nil {
				t.Fatal(err)
			}
			a.start(t)
			for try := range 2 {
				waittest.Until(t, "the return of the answer", func() bool { return waiting(t, a) == 0 })
				if n, w := count(t, a, rows, convID, want), count(t, a, wakes, args...); n != 1 || w != 1 {
					t.Fatalf("try %d: %d user rows and %d wakes, want 1 and 1", try, n, w)
				}
				if err := a.cp.Questions.MoveReturn(ctx, q.ID, time.Now()); err != nil {
					t.Fatal(err)
				}
			}
			var room string
			if err := a.st.DB().QueryRowContext(ctx, `SELECT room FROM conversation_messages WHERE conversation_id = ? AND text = ?`, convID, want).Scan(&room); err != nil || room != "em" {
				t.Fatalf("room %q (err %v), want the chat of Emma: the reply goes there", room, err)
			}
		})
	}

	t.Run("an assistant chat, and a failed try", func(t *testing.T) {
		var ahead atomic.Int64
		a, _ := setup(t, func() time.Time { return time.Now().Add(time.Duration(ahead.Load())) })
		stopHolders(t, home.Base())
		sent := filepath.Join(t.TempDir(), "sent")
		t.Setenv(agentwire.FakeScriptEnv, `while IFS= read -r line; do printf '%s\n' "$line" >> `+sent+`; echo '{"type":"result","subtype":"success","text":"done"}'; done`)
		fake, off, on := "fake", true, false
		if _, err := a.cp.Workspaces.SetAssistantOverride(ctx, a.wsID, assistant.Override{Harness: &fake, Disabled: &off}, ""); err != nil {
			t.Fatal(err)
		}
		conv, err := a.cp.Conversations.Create(ctx, conversations.CreateOpts{Workspace: a.wsID, OriginChannel: "ui"})
		if err != nil {
			t.Fatal(err)
		}
		q := ask(t, a, conv.ID)
		if _, err := a.cp.Questions.Answer(ctx, q.ID, journal.ReadScope{}, fritz); err != nil {
			t.Fatal(err)
		}
		a.start(t)
		waittest.Until(t, "the first try", func() bool {
			due, err := a.cp.Questions.Unreturned(ctx, time.Now().Add(time.Second))
			return err == nil && len(due) == 0
		})
		if waiting(t, a) != 1 {
			t.Fatal("the failed try lost the answer")
		}
		if _, err := a.cp.Workspaces.SetAssistantOverride(ctx, a.wsID, assistant.Override{Harness: &fake, Disabled: &on}, ""); err != nil {
			t.Fatal(err)
		}
		ahead.Store(int64(time.Hour))
		waittest.Until(t, "the second try", func() bool { return waiting(t, a) == 0 })
		b, _ := os.ReadFile(sent)
		if n := count(t, a, rows, conv.ID, want); n != 1 || strings.Count(string(b), "Yes, at eight") != 1 {
			t.Fatalf("%d user rows, prompts:\n%s", n, b)
		}
	})

	t.Run("no return", func(t *testing.T) {
		a, convID := setup(t, nil)
		here := fritz
		here.ConversationID = convID
		if _, err := a.cp.Questions.Answer(ctx, ask(t, a, convID).ID, journal.ReadScope{}, here); err != nil {
			t.Fatal(err)
		}
		if _, err := a.cp.Questions.Answer(ctx, ask(t, a, "").ID, journal.ReadScope{}, fritz); err != nil {
			t.Fatal(err)
		}
		if _, err := a.cp.Questions.Close(ctx, ask(t, a, convID).ID, journal.ReadScope{}, questions.CloseInput{Reason: "done"}); err != nil {
			t.Fatal(err)
		}
		ask(t, a, convID)
		if n, err := a.cp.Questions.Expire(ctx, time.Now().Add(30*24*time.Hour)); err != nil || n != 1 {
			t.Fatalf("expired %d, %v", n, err)
		}
		if n := waiting(t, a); n != 0 {
			t.Fatalf("%d answers wait to go back, want 0", n)
		}
	})
}

// TestQuestionItemNamesPerson: with the services of the daemon, a question
// is an Inbox item of the person it names, or of the people of its chat. An
// answer closes the item.
func TestQuestionItemNamesPerson(t *testing.T) {
	dir := t.TempDir()
	home.SetBase(dir)
	t.Setenv("TREBI_HOME", dir)
	t.Cleanup(func() { home.SetBase("") })
	st, err := storetest.OpenPath(filepath.Join(dir, "trebi.db"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = st.Close() })
	cp := daemon.New(st, daemon.Options{})
	ctx := context.Background()
	// The assistant asks, so the question needs no job of the index.
	ws, err := cp.Workspaces.AddWith(ctx, workspaces.AddOpts{Path: t.TempDir(), Name: "people-ws", People: []audience.Person{
		{Name: "Fritz", IDs: []string{"fritz@example.com"}, Role: audience.RoleAdmin},
		{Name: "Emma", IDs: []string{"emma@example.com", "chat:22@lid"}},
	}})
	if err != nil {
		t.Fatal(err)
	}
	room := audience.Place{Instance: "con_wa", Room: "g1"}
	aud, err := cp.Audience.Stamp(ctx, room, []audience.Member{audience.ChannelMember("chat", "22@lid")})
	if err != nil {
		t.Fatal(err)
	}
	ask := func(text, to string) questions.Question {
		t.Helper()
		q, err := cp.Questions.Ask(ctx, questions.AskInput{WorkspaceID: ws.ID, OwnerID: ws.ID, Place: room, AudienceID: aud, Text: text, To: to})
		if err != nil {
			t.Fatal(err)
		}
		return q
	}
	named := ask("What was the $276 for?", "emma")
	thread := ask("Which card?", "")
	if named.To != "Emma" || thread.To != "" {
		t.Fatalf("to %q and %q, want Emma and nobody", named.To, thread.To)
	}
	cp.Alerts.Consume(ctx)
	page, err := cp.Alerts.List(ctx, alerts.ListOpts{})
	if err != nil || len(page.Items) != 2 {
		t.Fatalf("items %+v, %v; want one item per question", page.Items, err)
	}
	emma := []alerts.ItemPerson{{Name: "Emma", Role: audience.RoleMember}}
	for _, it := range page.Items {
		var want string
		switch it.Subject {
		case "question/" + named.ID:
			want = "What was the $276 for?"
		case "question/" + thread.ID:
			want = "Which card?"
		default:
			t.Fatalf("item of an unknown subject %+v", it)
		}
		if it.Kind != alerts.InboxRequest || it.AlertKind != "question" || it.Workspace != ws.ID || it.Title != want {
			t.Fatalf("item = %+v, want the question %q", it, want)
		}
		if !slices.Equal(it.People, emma) {
			t.Fatalf("people of %s = %+v, want Emma: the question names her, or she is in the chat", it.Subject, it.People)
		}
	}
	// The answer closes the item of that question only.
	if _, err := cp.Questions.Answer(ctx, named.ID, journal.ReadScope{}, questions.CloseInput{Text: "Rent"}); err != nil {
		t.Fatal(err)
	}
	cp.Alerts.Consume(ctx)
	done, err := cp.Alerts.List(ctx, alerts.ListOpts{InboxFilter: alerts.InboxFilter{View: alerts.ViewDone}})
	if err != nil || len(done.Items) != 1 || done.Items[0].Subject != "question/"+named.ID || done.Items[0].DoneBy != alerts.DoneBySystem {
		t.Fatalf("done items %+v, %v; want the answered question, closed by the system", done.Items, err)
	}
	if open, err := cp.Alerts.List(ctx, alerts.ListOpts{}); err != nil || len(open.Items) != 1 || open.Items[0].Subject != "question/"+thread.ID {
		t.Fatalf("open items %+v, %v; want the question that names nobody", open.Items, err)
	}
}

// heldAudio is an audio program that ends only after release.
type heldAudio struct{ release chan struct{} }

func (a heldAudio) WAV(ctx context.Context, _, dst string) error {
	select {
	case <-a.release:
	case <-ctx.Done():
		return ctx.Err()
	}
	le := binary.LittleEndian
	b := []byte("RIFF\x00\x00\x00\x00WAVEfmt ")
	b = le.AppendUint32(b, 16)
	b = le.AppendUint16(le.AppendUint16(b, 1), 1)
	b = le.AppendUint32(le.AppendUint32(b, 16000), 32000)
	b = le.AppendUint16(le.AppendUint16(b, 2), 16)
	b = le.AppendUint32(append(b, "data"...), 6*32000)
	return os.WriteFile(dst, append(b, make([]byte, 6*32000)...), 0o600)
}

func (a heldAudio) M4A(_ context.Context, _, dst string) error {
	return os.WriteFile(dst, []byte("m4a"), 0o600)
}

type spokenWords string

func (spokenWords) Status() speech.Status { return speech.Status{State: speech.StateReady} }

func (w spokenWords) Transcribe(context.Context, []byte) (string, error) { return string(w), nil }

// TestChannelVoiceMessage: a voice message waits for its files and does not
// hold another chat. Then the agent and the chat get its words.
func TestChannelVoiceMessage(t *testing.T) {
	a := newChannelAgent(t)
	audio := heldAudio{release: make(chan struct{})}
	a.cp.FakeMedia(spokenWords("call me back"), audio)
	out := filepath.Join(t.TempDir(), "prompts")
	t.Setenv("TREBI_FAKE_HARNESS_CMD", `printf '%s\n=====\n' "$TREBI_FAKE_PROMPT" >> `+out+`; echo "$TREBI_RUN_COMPLETE"`)
	ctx := context.Background()
	file := filepath.Join(connectors.NewFolder(a.chatID).CacheDir(), "v.ogg")
	if err := os.MkdirAll(filepath.Dir(file), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(file, []byte("ogg"), 0o600); err != nil {
		t.Fatal(err)
	}
	q := dispatch.NewQueue(a.st)
	message := func(eventID, source, room, text, files string) *dispatch.QueueItem {
		raw := `{"id":"` + source + `","type":"message","room":{"id":"` + room + `"},"text":"` + text + `"` + files + `}`
		if _, err := a.st.DB().ExecContext(ctx, `INSERT INTO events (id, connector, instance, received_at, summary, raw_json, trace_id, room, identity, source_id, text)
			VALUES (?,?,?,?,?,?,?,?,?,?,?)`, eventID, "chat", a.chatID, time.Now().UTC().Format(time.RFC3339Nano), "", raw, "tr", room, room, source, text); err != nil {
			t.Fatal(err)
		}
		item := &dispatch.QueueItem{Connector: a.chatID, WorkspaceID: a.wsID, JobID: a.jobID, JobName: "ops", Kind: "agent",
			ConversationKey: room, EventID: eventID, EventRaw: raw, Status: dispatch.QueuePending,
			Vars: map[string]string{"text": text, "message_id": source, "sender": "Ana"}}
		if err := q.Enqueue(ctx, item); err != nil {
			t.Fatal(err)
		}
		return item
	}
	voice := message("evt-voice", "src-voice", "u1", "[Audio]",
		`,"attachments":[{"id":"a1","name":"v.ogg","mime":"audio/ogg","path":"`+file+`"}]`)
	other := message("evt-text", "src-text", "u2", "hello", "")
	a.start(t)

	done := func(s, _, _ string) bool { return s == "done" }
	waitQueue(t, a.st, other.ID, done)
	var status string
	if err := a.st.DB().QueryRow(`SELECT status FROM event_queue WHERE id=?`, voice.ID).Scan(&status); err != nil || status == "done" {
		t.Fatalf("voice item before its files = %q, %v", status, err)
	}
	close(audio.release)
	waitQueue(t, a.st, voice.ID, done)

	var attempts int
	if err := a.st.DB().QueryRow(`SELECT attempts FROM event_queue WHERE id=?`, voice.ID).Scan(&attempts); err != nil || attempts != 1 {
		t.Fatalf("attempts = %d, %v", attempts, err)
	}
	waittest.Until(t, "the wake message", func() bool {
		b, _ := os.ReadFile(out)
		return strings.Contains(string(b), "call me back") && strings.Contains(string(b), "voice message, 0:06")
	})
	var text, media string
	if err := a.st.DB().QueryRow(`SELECT m.text, u.kind FROM conversation_messages m JOIN uploads u ON u.event_id = m.idempotency_key
		WHERE m.idempotency_key='evt-voice'`).Scan(&text, &media); err != nil || text != "call me back" || media != "audio" {
		t.Fatalf("stored message = %q %q, %v", text, media, err)
	}
	if _, err := a.st.DB().ExecContext(ctx, `INSERT INTO events (id, connector, instance, received_at, summary, raw_json, trace_id, event_type)
		VALUES (?,?,?,?,?,?,?,?)`, "evt-react", "chat", a.chatID, time.Now().UTC().Format(time.RFC3339Nano), "",
		`{"data":{"message_text":"[Audio]"}}`, "tr", "reaction"); err != nil {
		t.Fatal(err)
	}
	got := a.cp.MessageText(ctx, &dispatch.QueueItem{Connector: a.chatID, EventID: "evt-react",
		Vars: map[string]string{"sender": "Ana", "text": "ok", "reply_to": "src-voice"}})
	if !strings.HasSuffix(got, "> call me back") {
		t.Fatalf("reaction = %q", got)
	}
}

// TestChannelReactionItem: a reaction of a channel reaches the agent with the
// quote, adds no chat message, and its answer goes to the channel.
func TestChannelReactionItem(t *testing.T) {
	a := newChannelAgent(t)
	out := filepath.Join(t.TempDir(), "prompts")
	t.Setenv("TREBI_FAKE_HARNESS_CMD", `printf '%s\n=====\n' "$TREBI_FAKE_PROMPT" >> `+out+`; echo "$TREBI_RUN_COMPLETE"`)
	ctx := context.Background()
	a.start(t)
	q := dispatch.NewQueue(a.st)
	event := func(id, source, typ, raw string, vars map[string]string) {
		t.Helper()
		if _, err := a.st.DB().ExecContext(ctx, `INSERT INTO events (id, connector, instance, received_at, raw_json, trace_id, room, identity, source_id, text, event_type)
			VALUES (?,?,?,?,?,?,?,?,?,?,?)`, id, "chat", a.chatID, time.Now().UTC().Format(time.RFC3339Nano), raw, "tr-"+id, "u1", "u1", source, vars["text"], typ); err != nil {
			t.Fatal(err)
		}
		item := &dispatch.QueueItem{Connector: a.chatID, WorkspaceID: a.wsID, JobID: a.jobID, JobName: "ops", Kind: "agent",
			ConversationKey: "u1", EventID: id, EventRaw: raw, Vars: vars, Status: dispatch.QueuePending}
		if err := q.Enqueue(ctx, item); err != nil {
			t.Fatal(err)
		}
		waitQueue(t, a.st, item.ID, func(s, _, _ string) bool { return s == "done" })
	}
	event("evt-1", "src-1", "message", `{"text":"Ship it"}`, map[string]string{"text": "Ship it", "sender": "Ana", "message_id": "src-1"})
	var convID string
	if err := a.st.DB().QueryRow(`SELECT conversation_id FROM conversation_messages WHERE role='user'`).Scan(&convID); err != nil {
		t.Fatal(err)
	}
	if _, _, err := a.cp.Conversations.AppendUser(ctx, convID, conversations.UserTurn{Text: "from the app"}); err != nil {
		t.Fatal(err)
	}
	event("evt-2", "src-2", "reaction", `{"reply_to":"src-1","text":"👍"}`, map[string]string{"text": "👍", "sender": "Ana", "reply_to": "src-1"})

	waittest.Until(t, "the reaction sentence", func() bool {
		b, _ := os.ReadFile(out)
		return strings.Contains(string(b), "Ana reacted 👍 to message src-1:\n\n> Ship it")
	})
	var users, replies int
	if err := a.st.DB().QueryRow(`SELECT COUNT(*) FROM conversation_messages WHERE role='user'`).Scan(&users); err != nil || users != 2 {
		t.Fatalf("user rows %d, %v; want 2", users, err)
	}
	if _, err := a.cp.Conversations.AppendAssistant(ctx, convID, 1, "Noted"); err != nil {
		t.Fatal(err)
	}
	if err := a.cp.Channels.SendReplies(ctx, convID, ""); err != nil {
		t.Fatal(err)
	}
	if err := a.st.DB().QueryRow(`SELECT COUNT(*) FROM outbox WHERE body='Noted' AND room='u1' AND instance=?`, a.chatID).
		Scan(&replies); err != nil || replies != 1 {
		t.Fatalf("channel replies %d, %v; want 1", replies, err)
	}
}

// TestAppReactionItem: a reaction in the app reaches the agent of the chat
// after the wait, one time for quick changes, and its answer stays in the app.
func TestAppReactionItem(t *testing.T) {
	clock := newTestClock()
	a := newChannelAgentAt(t, clock.Now)
	stopHolders(t, home.Base())
	dir := t.TempDir()
	out, asked := filepath.Join(dir, "prompts"), filepath.Join(dir, "asked")
	t.Setenv("TREBI_FAKE_HARNESS_CMD", `printf '%s\n=====\n' "$TREBI_FAKE_PROMPT" >> `+out+`; echo "$TREBI_RUN_COMPLETE"`)
	t.Setenv(agentwire.FakeScriptEnv, `while IFS= read -r line; do
printf '%s\n' "$line" >> `+asked+`
echo '{"type":"result","subtype":"success","text":"done"}'
done`)
	ctx := context.Background()
	fake := "fake"
	if _, err := a.cp.Workspaces.SetAssistantOverride(ctx, a.wsID, assistant.Override{Harness: &fake}, ""); err != nil {
		t.Fatal(err)
	}
	cases := []struct {
		text, operator string
		from           conversations.Address
		emojis         []string // one reaction each, "" removes
		want           string   // the emoji that reaches the agent, or ""
	}{
		{text: "Book the flight", operator: a.jobID, from: conversations.Address{Connector: "chat", Instance: a.chatID, Room: "u1"}, emojis: []string{"👍"}, want: "👍"},
		{text: "Send the report", operator: a.jobID, emojis: []string{"👍", "❤️", "😂"}, want: "😂"},
		{text: "Call Ana", operator: a.jobID, emojis: []string{"👍", ""}},
		{text: "Plan the week", emojis: []string{"🙏"}, want: "🙏"},
	}
	convs := make([]string, len(cases))
	owner := conversations.Reactor{Who: conversations.ReactorOwner, Name: "Fritz"}
	for i, tc := range cases {
		c, err := a.cp.Conversations.Create(ctx, conversations.CreateOpts{Workspace: a.wsID, OperatorID: tc.operator, OriginChannel: conversations.ChannelUI})
		if err != nil {
			t.Fatal(err)
		}
		convs[i] = c.ID
		m, _, err := a.cp.Conversations.AppendUser(ctx, c.ID, conversations.UserTurn{Text: tc.text, Address: tc.from})
		if err != nil {
			t.Fatal(err)
		}
		for _, emoji := range tc.emojis {
			res, err := a.cp.Conversations.React(ctx, c.ID, m.ID, owner, emoji)
			if err != nil {
				t.Fatal(err)
			}
			if res.Added != "" {
				if err := a.cp.Conversations.TellAgent(ctx, c.ID, res.Added); err != nil {
					t.Fatal(err)
				}
			}
		}
	}
	rows := func(where string, args ...any) (n int) {
		t.Helper()
		if err := a.st.DB().QueryRow(`SELECT COUNT(*) FROM event_queue WHERE `+where, args...).Scan(&n); err != nil {
			t.Fatal(err)
		}
		return n
	}
	if early := rows(`next_attempt_at IS NULL OR next_attempt_at < ?`, clock.Now().Add(3*time.Second).UTC().Format(time.RFC3339)); early != 0 {
		t.Fatalf("%d items are due before the wait ends", early)
	}
	a.start(t)
	clock.Advance(5 * time.Second)
	waittest.Until(t, "the queue", func() bool { return rows(`status != 'done'`) == 0 })
	if ran := rows(`COALESCE(result,'') != 'skipped'`); ran != 3 {
		t.Fatalf("%d items ran, want 3", ran)
	}
	var got string
	waittest.Until(t, "the prompts", func() bool {
		runs, _ := os.ReadFile(out)
		got = string(runs)
		session, _ := os.ReadFile(asked)
		for line := range strings.Lines(string(session)) {
			var prompt struct{ Text string }
			_ = json.Unmarshal([]byte(line), &prompt) // a half line adds nothing
			got += prompt.Text + "\n"
		}
		return strings.Count(got, "An answer is optional.") == 3
	})
	for i, tc := range cases {
		sentence := "Fritz reacted " + tc.want + " to a message in this chat:\n\n> " + tc.text
		if (tc.want != "") != strings.Contains(got, sentence) || (tc.want == "") == strings.Contains(got, tc.text) {
			t.Errorf("%s: prompts\n%s", tc.text, got)
		}
		var users int
		if err := a.st.DB().QueryRow(`SELECT COUNT(*) FROM conversation_messages WHERE role='user' AND conversation_id=?`, convs[i]).
			Scan(&users); err != nil || users != 1 {
			t.Errorf("%s: user rows %d, %v; want 1", tc.text, users, err)
		}
		last, err := a.cp.Conversations.LastUserMessage(ctx, convs[i])
		if err != nil || (tc.want != "" && last.Instance != "") {
			t.Errorf("%s: the answer goes to %+v, %v; want the app", tc.text, last, err)
		}
	}
}

// newChannelAgentAt is newChannelAgent with a queue clock.
func newChannelAgentAt(t *testing.T, now func() time.Time) channelAgent {
	t.Helper()
	dir := t.TempDir()
	home.SetBase(dir)
	t.Setenv("TREBI_HOME", dir)
	t.Setenv("TREBI_FAKE_HARNESS", "1")
	t.Cleanup(func() { home.SetBase("") })
	agentDir := filepath.Join(dir, "ws", "agents", "ops")
	if err := os.MkdirAll(agentDir, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(agentDir, "AGENT.md"),
		[]byte("---\ntitle: Ops\nharness: fake\n---\n\nAnswer the message.\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	st, err := storetest.OpenPath(filepath.Join(dir, "trebi.db"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = st.Close() })
	ctx := context.Background()
	cp := daemon.New(st, daemon.Options{QueueInterval: 30 * time.Millisecond, AnswerInterval: 20 * time.Millisecond, Now: now})
	chat, err := cp.Connectors.Create(ctx, connectors.Connection{Type: "chat", Slug: "chat", From: connectors.FromInline, Manifest: &manifest.Manifest{
		Schema: manifest.SchemaID, Name: "chat", Title: "Chat", Description: "Test chat", Version: "1.0.0",
		Events:  &manifest.Events{Protocol: manifest.ProtocolConnector, Command: "sleep 60", Types: []manifest.EventType{{Type: "message"}}},
		Channel: &manifest.Channel{},
	}})
	if err != nil {
		t.Fatal(err)
	}
	ws, err := cp.Workspaces.Add(ctx, filepath.Join(dir, "ws"), "ws")
	if err != nil {
		t.Fatal(err)
	}
	if err := cp.Workspaces.RebuildIndex(ctx, ws); err != nil {
		t.Fatal(err)
	}
	return channelAgent{cp: cp, st: st, chatID: chat.ID, wsID: ws.ID, jobID: indexID(t, st, ws.ID, "ops")}
}
