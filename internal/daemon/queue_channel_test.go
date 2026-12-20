package daemon_test

import (
	"context"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/trebi-ai/trebi/internal/alerts"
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

// TestJobContinuePrompt proves the continuation texts (plan A.11): a fresh
// session gets the job prompt with the first vars, the recap, the lookup
// line, and the new message.
func TestJobContinuePrompt(t *testing.T) {
	dir := t.TempDir()
	home.SetBase(dir)
	t.Setenv("TREBI_HOME", dir)
	t.Setenv("TREBI_FAKE_HARNESS", "1")
	out := filepath.Join(dir, "prompt")
	// The failed first run wakes agent ops too; keep only the job prompt.
	t.Setenv("TREBI_FAKE_HARNESS_CMD", `case "$TREBI_FAKE_PROMPT" in Investigate*) printf %s "$TREBI_FAKE_PROMPT" > `+out+`;; esac; echo "$TREBI_RUN_COMPLETE"`)
	t.Cleanup(func() { home.SetBase("") })

	jobDir := opsJobDir(t, filepath.Join(dir, "ws"), "deploy")
	if err := os.MkdirAll(jobDir, 0o755); err != nil {
		t.Fatal(err)
	}
	md := "---\nharness: fake\n---\n\nInvestigate {{text}}.\n"
	routingtest.Write(t, filepath.Join(dir, "ws"), "chat", routing.File{Routes: []routing.Route{{
		ID: "rt_00000000b1", Job: "ops/deploy", Gets: routing.GetsEveryMessage, Filter: job.TriggerYAML{Replies: "continue"},
	}}})
	if err := os.WriteFile(filepath.Join(jobDir, "JOB.md"), []byte(md), 0o644); err != nil {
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

	// The recap reads only the messages that the people of the room heard.
	heard, err := cp.Audience.Stamp(ctx, audience.Place{Instance: chat.ID, Room: "r1"},
		[]audience.Member{audience.Member(chat.ID + ":u1"), audience.Member(chat.ID + ":u2")})
	if err != nil {
		t.Fatal(err)
	}
	now := time.Now().UTC().Format(time.RFC3339Nano)
	for _, e := range []struct{ id, sender, text, raw string }{
		{"evt-1", "ann", "the deploy", `{"sender":{"id":"u1"}}`},
		{"evt-2", "me", "on it", `{"sender":{"id":"u0","self":true}}`},
		{"evt-3", "bob", "thanks", `{"sender":{"id":"u2"}}`},
	} {
		if _, err := st.DB().ExecContext(ctx, `INSERT INTO events
			(id, connector, instance, received_at, summary, raw_json, trace_id, room, sender, text, root, source_id, audience_id) VALUES (?,?,?,?,?,?,?,?,?,?,?,?,?)`,
			e.id, "chat", chat.ID, now, "", e.raw, "tr", "r1", e.sender, e.text, "m1", e.id, heard); err != nil {
			t.Fatal(err)
		}
	}
	first, err := cp.Runs.Create(ctx, runs.CreateOpts{
		WorkspaceID: ws.ID, JobID: indexID(t, st, ws.ID, "ops/deploy"), JobName: "ops/deploy", Harness: "fake", ConversationKey: "r1/m1",
		Trigger: &runs.TriggerCapture{Vars: map[string]string{"text": "the deploy"}},
	})
	if err != nil {
		t.Fatal(err)
	}
	if err := cp.Runs.Terminate(ctx, first.ID, runs.StatusFailed, runs.EndResult, nil); err != nil {
		t.Fatal(err)
	}
	item := &dispatch.QueueItem{
		Connector: chat.ID, WorkspaceID: ws.ID, JobID: indexID(t, st, ws.ID, "ops/deploy"), JobName: "ops/deploy", Kind: "job",
		ConversationKey: "r1/m1", Continues: true, EventID: "evt-3", RouteID: "rt_00000000b1", EventRaw: "{}",
		Vars:   map[string]string{"text": "thanks", "sender": "bob", "room": "r1", "connection": "chat", "thread": ""},
		Status: dispatch.QueuePending,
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
	var b []byte
	waittest.Until(quietT{t}, "the prompt file", func() bool { b, _ = os.ReadFile(out); return len(b) > 0 })
	want := "Investigate the deploy.\n\n" +
		"Messages in this conversation so far:\nann: the deploy\nyou: on it\n\n" +
		"Earlier messages: connection chat, room r1. Read more with the history command of the connector.\n\n" +
		"New message in this conversation from bob:\n\nthanks"
	// Append mode adds no tool hint. Each run lists the built-in skill trebi-apps.
	skills := "\n\nSkills for this run. Read SKILL.md in the folder before you use one. When a skill of the same name is also installed elsewhere, use the copy here:\n" +
		"- trebi-apps (global skill, " + filepath.Join(dir, "skills", "trebi-apps") + "): "
	if got := string(b); !strings.HasPrefix(got, want) || !strings.HasPrefix(got[len(want):], skills) {
		t.Fatalf("prompt =\n%s\nwant\n%s…%s", b, want, skills)
	}
}

// TestReplyJobBindsOwnerConversation proves the chat side of a job trigger
// (TREBI-650): a chat: reply job writes the inbound message into the chat of
// its owner agent and runs in that conversation. A listen job (no chat)
// writes nothing to a chat. An app message into the claimed chat queues a
// run of the reply job, not a wake of the agent.
func TestReplyJobBindsOwnerConversation(t *testing.T) {
	dir := t.TempDir()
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
}

// TestChannelWakeNamesRoom proves that the prompt of a channel run names the
// chat and the room: an agent wake, a reply job, and (as a control) an app
// message into the chat of a reply job.
func TestChannelWakeNamesRoom(t *testing.T) {
	dir := t.TempDir()
	home.SetBase(dir)
	t.Setenv("TREBI_HOME", dir)
	t.Setenv("TREBI_FAKE_HARNESS", "1")
	out := filepath.Join(dir, "prompts")
	t.Setenv("TREBI_FAKE_HARNESS_CMD", `printf '%s\n=====\n' "$TREBI_FAKE_PROMPT" >> `+out+`; echo "$TREBI_RUN_COMPLETE"`)
	t.Cleanup(func() { home.SetBase("") })

	files := map[string]string{
		"ws/agents/ops/AGENT.md":       "---\ndescription: Test agent.\nharness: fake\n---\n\nAnswer the message.\n",
		"ws/agents/ellis/AGENT.md":     "---\ndescription: Test agent.\nharness: fake\n---\n\nEllis.\n",
		"ws/agents/ellis/italy/JOB.md": "---\nharness: fake\n---\n\nAnswer about Italy.\n",
	}
	routingtest.Write(t, filepath.Join(dir, "ws"), "chat", routing.File{Routes: []routing.Route{
		{ID: "rt_00000000d1", Job: "ellis/italy", Gets: routing.GetsEveryMessage, Filter: job.TriggerYAML{Rooms: []string{"r1"}, Chat: "reply"}},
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
	runCtx, cancel := context.WithCancel(ctx)
	defer cancel()
	cp.Start(runCtx)
	defer cp.Stop()

	// prompt waits for a prompt that holds marker and returns it.
	prompt := func(marker string) string {
		t.Helper()
		var found string
		waittest.Until(quietT{t}, "the prompt of "+marker, func() bool {
			b, _ := os.ReadFile(out)
			for _, p := range strings.Split(string(b), "\n=====\n") {
				if strings.Contains(p, marker) {
					found = p
					return true
				}
			}
			return false
		})
		if found == "" {
			t.Fatalf("no prompt holds %q", marker)
		}
		return found
	}
	q := dispatch.NewQueue(st)
	enqueue := func(item *dispatch.QueueItem) {
		t.Helper()
		if _, err := st.DB().ExecContext(ctx, `INSERT INTO events
			(id, connector, instance, received_at, summary, raw_json, trace_id, room) VALUES (?,?,?,?,?,?,?,?)`,
			item.EventID, "chat", chat.ID, time.Now().UTC().Format(time.RFC3339Nano), "", "{}", "tr-"+item.EventID, item.Vars["room"]); err != nil {
			t.Fatal(err)
		}
		if err := q.Enqueue(ctx, item); err != nil {
			t.Fatal(err)
		}
		if status, _, _ := waitQueue(t, st, item.ID, func(s, _, _ string) bool { return s == "done" }); status != "done" {
			t.Fatalf("item status=%s want done", status)
		}
	}
	wantLine := (&runs.WakeChat{Connector: "Chat", Room: "Ops Room"}).StyleLine()

	t.Run("agent wake", func(t *testing.T) {
		enqueue(&dispatch.QueueItem{
			Connector: chat.ID, WorkspaceID: ws.ID, JobID: indexID(t, st, ws.ID, "ops"), JobName: "ops",
			Kind: runs.KindAgent, ConversationKey: "u1", EventID: "evt-agent", EventRaw: `{"chat_id":"u1","text":"status?"}`,
			Vars:   map[string]string{"text": "status?", "room": "u1", "room_name": "Ops Room"},
			Status: dispatch.QueuePending,
		})
		got := prompt("Answer the message.")
		if !strings.Contains(got, wantLine) || strings.Contains(got, runs.ChatStyleLine) {
			t.Fatalf("agent prompt lacks the room line:\n%s", got)
		}
	})

	t.Run("reply job", func(t *testing.T) {
		enqueue(&dispatch.QueueItem{
			Connector: chat.ID, WorkspaceID: ws.ID, JobID: indexID(t, st, ws.ID, "ellis/italy"), JobName: "ellis/italy",
			Kind: runs.KindJob, ConversationKey: "r1", EventID: "evt-job", RouteID: "rt_00000000d1", EventRaw: `{"chat_id":"r1","text":"hello"}`,
			Vars:   map[string]string{"text": "hello", "room": "r1", "room_name": "Ops Room"},
			Status: dispatch.QueuePending,
		})
		got := prompt("Answer about Italy.")
		if !strings.Contains(got, "## Chat") || !strings.Contains(got, wantLine) || strings.Contains(got, "Do not send it with a tool.") {
			t.Fatalf("reply job prompt:\n%s", got)
		}
	})

	t.Run("app message", func(t *testing.T) {
		var convID string
		if err := st.DB().QueryRowContext(ctx, `SELECT conversation_id FROM conversation_messages WHERE role='user' AND room='r1'`).Scan(&convID); err != nil {
			t.Fatal(err)
		}
		if _, err := cp.Conversations.Send(ctx, convID, conversations.SendOpts{Text: "from the app"}); err != nil {
			t.Fatal(err)
		}
		got := prompt("from the app")
		if !strings.Contains(got, "## Chat") || !strings.Contains(got, runs.ChatStyleLine) || strings.Contains(got, wantLine) {
			t.Fatalf("app prompt:\n%s", got)
		}
	})
}

// TestAgentChannelPromptCarriesIDs: an agent wake and a job follow-up get
// the id line of the message after its text. The user row keeps the text.
func TestAgentChannelPromptCarriesIDs(t *testing.T) {
	dir := t.TempDir()
	home.SetBase(dir)
	t.Setenv("TREBI_HOME", dir)
	t.Setenv("TREBI_FAKE_HARNESS", "1")
	out := filepath.Join(dir, "prompts")
	t.Setenv("TREBI_FAKE_HARNESS_CMD", `printf '%s\n=====\n' "$TREBI_FAKE_PROMPT" >> `+out+`; echo "$TREBI_RUN_COMPLETE"`)
	t.Cleanup(func() { home.SetBase("") })

	for rel, md := range map[string]string{
		"ws/agents/ops/AGENT.md":       "---\ndescription: Test agent.\nharness: fake\n---\n\nAnswer the message.\n",
		"ws/agents/ops/finance/JOB.md": "---\nharness: fake\n---\n\nCheck the transfer.\n",
	} {
		writeFileAt(t, filepath.Join(dir, rel), md)
	}
	routingtest.Write(t, filepath.Join(dir, "ws"), "chat", routing.File{Routes: []routing.Route{{
		ID: "rt_00000000e1", Job: "ops/finance", Gets: routing.GetsEveryMessage, Filter: job.TriggerYAML{Replies: "continue"},
	}}})
	st, err := storetest.OpenPath(filepath.Join(dir, "trebi.db"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = st.Close() })
	ctx := context.Background()
	cp := daemon.New(st, daemon.Options{QueueInterval: 30 * time.Millisecond})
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
	runCtx, cancel := context.WithCancel(ctx)
	defer cancel()
	cp.Start(runCtx)
	defer cp.Stop()

	q := dispatch.NewQueue(st)
	run := func(item *dispatch.QueueItem, marker string) string {
		t.Helper()
		if _, err := st.DB().ExecContext(ctx, `INSERT INTO events
			(id, connector, instance, received_at, summary, raw_json, trace_id, room, source_id) VALUES (?,?,?,?,?,?,?,?,?)`,
			item.EventID, "chat", chat.ID, time.Now().UTC().Format(time.RFC3339Nano), "", item.EventRaw, "tr-"+item.EventID, "r1", item.Vars["message_id"]); err != nil {
			t.Fatal(err)
		}
		if err := q.Enqueue(ctx, item); err != nil {
			t.Fatal(err)
		}
		if status, _, _ := waitQueue(t, st, item.ID, func(s, _, _ string) bool { return s == "done" }); status != "done" {
			t.Fatalf("item status=%s want done", status)
		}
		var found string
		waittest.Until(quietT{t}, "the prompt of "+marker, func() bool {
			b, _ := os.ReadFile(out)
			for _, p := range strings.Split(string(b), "\n=====\n") {
				if strings.Contains(p, marker) {
					found = p
					return true
				}
			}
			return false
		})
		return found
	}

	raw := `{"id":"m2","type":"message","text":"see the receipt","attachments":[{"id":"a1","name":"receipt.pdf"}]}`
	got := run(&dispatch.QueueItem{
		Connector: chat.ID, WorkspaceID: ws.ID, JobID: indexID(t, st, ws.ID, "ops"), JobName: "ops",
		Kind: runs.KindAgent, ConversationKey: "r1", EventID: "evt-agent", EventRaw: raw,
		Vars:   map[string]string{"text": "see the receipt", "room": "r1", "sender": "ann", "message_id": "m2", "reply_to": "m1"},
		Status: dispatch.QueuePending,
	}, "Answer the message.")
	if want := "see the receipt\n\n(from ann, message m2, reply to m1, files: a1 receipt.pdf)"; !strings.Contains(got, want) {
		t.Fatalf("agent prompt lacks %q:\n%s", want, got)
	}
	var text string
	if err := st.DB().QueryRowContext(ctx, `SELECT text FROM conversation_messages WHERE role='user'`).Scan(&text); err != nil {
		t.Fatal(err)
	}
	if text != "see the receipt" {
		t.Fatalf("user row %q, want the plain text", text)
	}

	got = run(&dispatch.QueueItem{
		Connector: chat.ID, WorkspaceID: ws.ID, JobID: indexID(t, st, ws.ID, "ops/finance"), JobName: "ops/finance", Kind: runs.KindJob,
		ConversationKey: "r1/m1", Continues: true, EventID: "evt-job", RouteID: "rt_00000000e1", EventRaw: `{"id":"m3","type":"message","text":"thanks"}`,
		Vars:   map[string]string{"text": "thanks", "sender": "bob", "room": "r1", "connection": "chat", "message_id": "m3", "reply_to": "m2"},
		Status: dispatch.QueuePending,
	}, "Check the transfer.")
	if want := "New message in this conversation from bob:\n\nthanks\n\n(from bob, message m3, reply to m2)"; !strings.Contains(got, want) {
		t.Fatalf("follow-up prompt lacks %q:\n%s", want, got)
	}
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

func (a channelAgent) start(t *testing.T) {
	t.Helper()
	ctx, cancel := context.WithCancel(context.Background())
	a.cp.Start(ctx)
	t.Cleanup(func() { cancel(); a.cp.Stop() })
}

// TestNoteChannelUserSetsSender: the user row of a channel event gives a
// journal row with the sender of the event. The fallback text gives none.
func TestNoteChannelUserSetsSender(t *testing.T) {
	a := newChannelAgent(t)
	ctx := context.Background()
	if _, err := a.st.DB().ExecContext(ctx, `INSERT INTO events
		(id, connector, instance, received_at, raw_json, trace_id, room, identity) VALUES (?,?,?,?,?,?,?,?)`,
		"evt-s", "chat", a.chatID, time.Now().UTC().Format(time.RFC3339Nano), "{}", "tr", "u1", "u1"); err != nil {
		t.Fatal(err)
	}
	q := dispatch.NewQueue(a.st)
	items := []*dispatch.QueueItem{
		{Connector: a.chatID, WorkspaceID: a.wsID, JobID: a.jobID, JobName: "ops", Kind: "agent", ConversationKey: "u1",
			EventID: "evt-s", EventRaw: `{"chat_id":"u1","text":"status?"}`, Vars: map[string]string{"text": "status?"}, Status: dispatch.QueuePending},
		{Connector: a.chatID, WorkspaceID: a.wsID, JobID: a.jobID, JobName: "ops", Kind: "agent", ConversationKey: "u2",
			EventID: "evt-f", EventRaw: `{"chat_id":"u2"}`, Status: dispatch.QueuePending},
	}
	for _, item := range items {
		if err := q.Enqueue(ctx, item); err != nil {
			t.Fatal(err)
		}
	}
	a.start(t)
	for _, item := range items {
		if status, _, _ := waitQueue(t, a.st, item.ID, func(s, _, _ string) bool { return s == "done" }); status != "done" {
			t.Fatalf("item status=%s want done", status)
		}
	}
	rows, err := a.st.DB().QueryContext(ctx, `SELECT person, room, text FROM journal WHERE kind='message' AND dir='in'`)
	if err != nil {
		t.Fatal(err)
	}
	defer rows.Close()
	var got []string
	for rows.Next() {
		var person, room, text string
		if err := rows.Scan(&person, &room, &text); err != nil {
			t.Fatal(err)
		}
		got = append(got, person+"|"+room+"|"+text)
	}
	if want := a.chatID + ":u1|u1|status?"; len(got) != 1 || !strings.HasPrefix(got[0], want) {
		t.Fatalf("journal in rows: %v, want one row %q", got, want)
	}
	var fallback int
	if err := a.st.DB().QueryRowContext(ctx, `SELECT COUNT(*) FROM conversation_messages WHERE role='user' AND text LIKE 'Event trigger%'`).Scan(&fallback); err != nil || fallback != 1 {
		t.Fatalf("fallback user rows: %d (err %v)", fallback, err)
	}
}

// TestHotInputRules: the text of the related-now match of each queue item.
func TestHotInputRules(t *testing.T) {
	ctx := context.Background()
	st, err := storetest.OpenPath(filepath.Join(t.TempDir(), "trebi.db"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = st.Close() })
	if _, err := st.DB().ExecContext(ctx, `INSERT INTO events (id, connector, instance, received_at, trace_id, summary, text)
		VALUES ('evt-mail', 'email', 'con_mail', ?, 'tr', 'Invoice from Serra Verde', 'Amount due 84.20')`,
		time.Now().UTC().Format(time.RFC3339Nano)); err != nil {
		t.Fatal(err)
	}
	cp := daemon.New(st, daemon.Options{})
	batch := []dispatch.BatchEvent{{Summary: "Capital One", Text: "payment to Serra Verde"}, {Summary: "Chase", Text: "refund"}}
	for _, tc := range []struct {
		name    string
		item    dispatch.QueueItem
		batch   []dispatch.BatchEvent
		kind    string
		message string
		want    *runs.HotInput
	}{
		{"agent channel message", dispatch.QueueItem{Connector: "con_wa"}, nil, runs.KindAgent, "status?", &runs.HotInput{Text: "status?"}},
		{"reply job text", dispatch.QueueItem{Connector: "con_wa", EventID: "evt-mail", Vars: map[string]string{"text": "hi"}}, nil, runs.KindJob, "hi", &runs.HotInput{Text: "hi"}},
		{"app chat job prompt", dispatch.QueueItem{Connector: conversations.ConnectorConversation, Prompt: "where is it?"}, nil, runs.KindJob, "where is it?", &runs.HotInput{Text: "where is it?"}},
		{"email job", dispatch.QueueItem{Connector: "con_mail", EventID: "evt-mail"}, nil, runs.KindJob, "", &runs.HotInput{Text: "Invoice from Serra Verde\nAmount due 84.20"}},
		{"batch", dispatch.QueueItem{Connector: "con_bank"}, batch, runs.KindJob, "", &runs.HotInput{Text: "Capital One payment to Serra Verde\nChase refund\n"}},
		{"escalation", dispatch.QueueItem{Connector: "escalation"}, nil, runs.KindAgent, "help", nil},
		{"plain job", dispatch.QueueItem{Connector: "manual"}, nil, runs.KindJob, "", &runs.HotInput{FromNotes: true}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			got := cp.HotInputForTest(ctx, &tc.item, tc.batch, tc.kind, tc.message)
			if (got == nil) != (tc.want == nil) || (got != nil && *got != *tc.want) {
				t.Fatalf("got %+v, want %+v", got, tc.want)
			}
		})
	}
}

// TestWakeOpenQuestions: a fresh agent wake in a room with an open question
// of its family gets the section and moves last_surfaced; a room with no
// question gets none; a message that quotes the ask gets the quote line.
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
	people := []audience.Person{{Name: "Fritz", IDs: []string{"fritz@x.io"}, Role: audience.RoleAdmin}, {Name: "Emma", IDs: []string{"emma@x.io"}}}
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
		var found string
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
