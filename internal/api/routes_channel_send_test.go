package api_test

import (
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/trebi-ai/trebi/internal/connectors/protocol"
)

// kitToken is a run token whose run has chat in its kit.
func (f contactsFixture) kitToken(t *testing.T, run, kind, name string) string {
	t.Helper()
	tok := f.token(t, run, kind, name)
	if _, err := f.e.st.DB().Exec(`UPDATE runs SET connectors_json = ? WHERE id = ?`, `["chat"]`, run); err != nil {
		t.Fatal(err)
	}
	return tok
}

func (f contactsFixture) channelSend(t *testing.T, tok, room string) (int, map[string]any) {
	t.Helper()
	return doScoped(t, http.MethodPost, f.e.base+"/v1/connectors/chat/send", tok, map[string]any{
		"workspace": f.ws, "room": room, "text": "hello",
	})
}

// TestChannelSendRoute proves the actor rules of the channel send route.
func TestChannelSendRoute(t *testing.T) {
	f := newChatFixture(t)
	t.Run("agent outside contacts is held", func(t *testing.T) {
		code, m := f.channelSend(t, f.kitToken(t, "run-held", "agent", "asker"), "stranger")
		if code != http.StatusAccepted || m["held"] != true || m["sent"] != false || m["status"] != "held" ||
			m["inbox_id"] == "" || m["outbox_id"] == "" || len(anyStrings(m["outside"])) != 1 {
			t.Fatalf("held: %d %v", code, m)
		}
		if items := f.heldItems(t); len(items) != 1 {
			t.Fatalf("items %+v", items)
		}
	})
	t.Run("job sends as the owner agent", func(t *testing.T) {
		code, m := f.channelSend(t, f.kitToken(t, "run-job", "job", "asker/digest"), "stranger")
		if code != http.StatusAccepted || m["held"] != true {
			t.Fatalf("job: %d %v", code, m)
		}
	})
	t.Run("block refuses", func(t *testing.T) {
		code, m := f.channelSend(t, f.kitToken(t, "run-block", "agent", "block"), "stranger")
		if code != http.StatusBadRequest {
			t.Fatalf("block: %d %v", code, m)
		}
		if msg, _ := m["error"].(map[string]any)["message"].(string); !strings.Contains(msg, "recipient") {
			t.Fatalf("message %v", m)
		}
	})
	t.Run("agent outside the kit is refused", func(t *testing.T) {
		code, m := f.channelSend(t, f.token(t, "run-loose", "agent", "loose"), "friend")
		if code != http.StatusForbidden || !strings.Contains(m["error"].(map[string]any)["message"].(string), "no access to this connection") {
			t.Fatalf("loose: %d %v", code, m)
		}
	})
	t.Run("unknown connection", func(t *testing.T) {
		code, _ := doScoped(t, http.MethodPost, f.e.base+"/v1/connectors/nope/send", f.kitToken(t, "run-nope", "agent", "asker"),
			map[string]any{"workspace": f.ws, "room": "x", "text": "t"})
		if code != http.StatusNotFound && code != http.StatusBadRequest {
			t.Fatalf("nope: %d", code)
		}
	})
	t.Run("history outside the kit is refused", func(t *testing.T) {
		code, _ := doScoped(t, http.MethodGet, f.e.base+"/v1/connectors/chat/rooms/r1/messages?workspace="+f.ws, f.token(t, "run-loose2", "agent", "loose"), nil)
		if code != http.StatusForbidden {
			t.Fatalf("history: %d", code)
		}
	})
}

// TestChannelSendThreadInThread: a thread value that is a message in another
// thread is a 400 that names the thread, and no person gets a held item.
func TestChannelSendThreadInThread(t *testing.T) {
	f := newSendFixtureWith(t, []string{"history", "rooms.list", "threads"}, nil)
	code, conn := f.e.do(t, http.MethodGet, "/v1/connectors/chat", nil)
	id, _ := conn["id"].(string)
	if code != http.StatusOK || id == "" {
		t.Fatalf("connection: %d %v", code, conn)
	}
	if _, err := f.e.st.DB().Exec(`INSERT INTO events (id, connector, instance, received_at, raw_json, trace_id, room, thread, source_id)
		VALUES ('ev-in', 'chat', ?, ?, '{}', 'tr', 'stranger', 't1', 'm-in')`, id, time.Now().UTC().Format(time.RFC3339Nano)); err != nil {
		t.Fatal(err)
	}
	send := func(thread string) (int, map[string]any) {
		return doScoped(t, http.MethodPost, f.e.base+"/v1/connectors/chat/send", f.runToken(t, "run-"+thread, "agent", "asker"),
			map[string]any{"workspace": f.ws, "room": "stranger", "thread": thread, "text": "hello"})
	}

	code, m := send("m-in")
	msg, _ := m["error"].(map[string]any)["message"].(string)
	if code != http.StatusBadRequest || errCode(m) != "validation" || !strings.Contains(msg, "use thread t1") {
		t.Fatalf("message in a thread: %d %v", code, m)
	}
	if len(f.heldItems(t)) != 0 || f.sentMessages(t) != 0 {
		t.Fatalf("refused send raised %d held items, sent %d", len(f.heldItems(t)), f.sentMessages(t))
	}
	if code, m := send("t1"); code != http.StatusAccepted || m["held"] != true {
		t.Fatalf("thread id: %d %v", code, m)
	}
}

// TestAgentGetSends proves that the agent row lists the send path of each
// kit connection with its default mode.
func TestAgentGetSends(t *testing.T) {
	f := newChatFixture(t)
	code, m := f.e.do(t, http.MethodGet, "/v1/workspaces/"+f.ws+"/agents/asker", nil)
	if code != http.StatusOK {
		t.Fatalf("agent %d %v", code, m)
	}
	sends, _ := m["sends"].([]any)
	var p map[string]any
	for _, v := range sends {
		if e, _ := v.(map[string]any); e["slug"] == "chat" {
			p = e
		}
	}
	if len(sends) != 2 || p == nil {
		t.Fatalf("sends %v", m["sends"])
	}
	if p["slug"] != "chat" || p["kind"] != "room" || p["send_mode"] != "trebi" || p["default_mode"] != "trebi" ||
		p["set"] != false || p["checked"] != true || p["from"] != "kit" {
		t.Fatalf("send path %v", p)
	}
}

// TestJobWriteSendModeGuard proves that a run cannot loosen a send mode and
// that a person can.
func TestJobWriteSendModeGuard(t *testing.T) {
	f := newChatFixture(t)
	md := "---\nharness: fake\nconnectors:\n  - name: chat\n    send: direct\n---\n\nDo work.\n"
	put := func(tok string) int {
		code, _ := doScoped(t, http.MethodPut, f.e.base+"/v1/jobs/asker%2Fdigest?workspace="+f.ws, tok, map[string]any{"markdown": md})
		return code
	}
	if code := put(f.kitToken(t, "run-guard", "agent", "asker")); code != http.StatusForbidden {
		t.Fatalf("agent put = %d, want 403", code)
	}
	if code := put(""); code != http.StatusOK {
		t.Fatalf("person put = %d, want 200", code)
	}
}

// TestAgentPutKitSend proves that a person writes a kit entry with a send
// mode and that the agent row reads it back.
func TestAgentPutKitSend(t *testing.T) {
	f := newChatFixture(t)
	md := "---\ndescription: Test agent.\nkit:\n  connectors:\n    - name: chat\n      send: direct\n---\n\nAsker.\n"
	code, m := f.e.do(t, http.MethodPut, "/v1/workspaces/"+f.ws+"/agents/asker", map[string]any{"content": md})
	if code != http.StatusOK {
		t.Fatalf("put %d %v", code, m)
	}
	code, m = f.e.do(t, http.MethodGet, "/v1/workspaces/"+f.ws+"/agents/asker", nil)
	kit, _ := m["kit"].(map[string]any)
	send, _ := kit["send"].(map[string]any)
	if code != http.StatusOK || send["chat"] != "direct" {
		t.Fatalf("kit %d %v", code, m["kit"])
	}
}

// chatFixture is a workspace with a channel connection in the kit of the
// agent asker. The agent blocked has no kit.
func newChatFixture(t *testing.T) contactsFixture {
	t.Helper()
	e := startEmailAPI(t)
	def := map[string]any{"type": "chat", "slug": "chat", "from": "inline", "manifest": map[string]any{
		"schema": "trebi-connector/1", "name": "chat", "title": "chat", "description": "Test connector", "version": "1.0.0",
		"events":  map[string]any{"command": "sleep 30", "protocol": "trebi-connector/1", "types": []map[string]any{{"type": "message"}}},
		"channel": map[string]any{"features": []string{"history", "rooms.list", "typing"}},
		"actions": map[string]any{"sends": true, "cli": map[string]any{"commands": []string{"chat-cli"}}},
	}}
	if code, body := e.do(t, http.MethodPost, "/v1/connectors", def); code != http.StatusCreated {
		t.Fatalf("connector %d %v", code, body)
	}
	wsPath := filepath.Join(t.TempDir(), "ws")
	writeTestFile(t, filepath.Join(wsPath, "TREBI.md"), "---\nharness: fake\n---\n\nAssistant.\n")
	writeTestFile(t, filepath.Join(wsPath, "agents", "asker", "AGENT.md"),
		"---\ndescription: Test agent.\ncontacts: [\"chat:friend\"]\nkit:\n  connectors: [chat]\n---\n\nAsker.\n")
	writeTestFile(t, filepath.Join(wsPath, "agents", "asker", "digest", "JOB.md"), "---\nharness: fake\n---\n\nDo work.\n")
	writeTestFile(t, filepath.Join(wsPath, "agents", "loose", "AGENT.md"), "---\ndescription: Test agent.\n---\n\nLoose.\n")
	writeTestFile(t, filepath.Join(wsPath, "agents", "block", "AGENT.md"),
		"---\ndescription: Test agent.\ncontacts_other: block\nkit:\n  connectors: [chat]\n---\n\nBlock.\n")
	code, body := e.do(t, http.MethodPost, "/v1/workspaces", map[string]any{"path": wsPath, "name": "chatws", "admins": []string{"ops@example.com"}})
	if code != http.StatusCreated {
		t.Fatalf("workspace %d %v", code, body)
	}
	id, _ := body["id"].(string)
	return contactsFixture{e: e, ws: id, path: wsPath}
}

// TestChannelRoomActions proves the room actions: the gate on a new thread,
// a reaction and an archive with no gate, a download into the workspace,
// and the newest-first history.
func TestChannelRoomActions(t *testing.T) {
	events := []protocol.Event{
		{ID: "m1", Type: "message", TS: "2026-12-01T10:00:00Z", Room: &protocol.Room{ID: "r1"}, Text: "old"},
		{ID: "m2", Type: "message", TS: "2026-12-01T11:00:00Z", Room: &protocol.Room{ID: "r1"}, Text: "new"},
	}
	f := newSendFixtureWith(t, []string{"history", "rooms.list", "reactions", "threads.create", "threads.archive", "attachments.get"}, events)
	asker := f.kitToken(t, "run-room", "agent", "asker")
	block := f.kitToken(t, "run-room-block", "agent", "block")
	base := f.e.base + "/v1/connectors/chat/rooms/"
	ws := map[string]any{"workspace": f.ws}

	code, m := doScoped(t, http.MethodGet, base+"r1/messages", asker, nil)
	evs, _ := m["events"].([]any)
	if code != http.StatusOK || len(evs) != 2 || evs[0].(map[string]any)["id"] != "m2" {
		t.Fatalf("history: %d %v", code, m)
	}
	if code, m := doScoped(t, http.MethodPost, base+"stranger/messages/m1/reactions", block, map[string]any{"emoji": "👀"}); code != http.StatusOK {
		t.Fatalf("react: %d %v", code, m)
	}
	if code, m := doScoped(t, http.MethodPost, base+"stranger/threads", block, map[string]any{"title": "x"}); code != http.StatusBadRequest {
		t.Fatalf("thread outside contacts: %d %v", code, m)
	}
	code, m = doScoped(t, http.MethodPost, base+"friend/threads", asker, map[string]any{"title": "Daily"})
	if th, _ := m["thread"].(map[string]any); code != http.StatusCreated || th["id"] != "t-friend" {
		t.Fatalf("thread: %d %v", code, m)
	}
	if code, m := doScoped(t, http.MethodPost, base+"friend/threads/t-friend/archive", asker, ws); code != http.StatusOK {
		t.Fatalf("archive: %d %v", code, m)
	}
	code, m = doScoped(t, http.MethodPost, base+"r1/messages/m1/attachments/a1/download", asker, ws)
	if code != http.StatusOK || m["path"] != "downloads/chat/m1/m1-a1.txt" {
		t.Fatalf("download: %d %v", code, m)
	}
	if raw, err := os.ReadFile(m["abs_path"].(string)); err != nil || string(raw) != "file a1 of m1\n" {
		t.Fatalf("file %q %v", raw, err)
	}
	if code, m := doScoped(t, http.MethodPost, base+"r1/messages/m1/attachments/missing/download", asker, ws); code != http.StatusNotFound {
		t.Fatalf("missing file: %d %v", code, m)
	}
	if code, m := doScoped(t, http.MethodPost, base+"r1/messages/m1/attachments/a1/download", f.token(t, "run-room-loose", "agent", "asker"), ws); code != http.StatusForbidden {
		t.Fatalf("outside the kit: %d %v", code, m)
	}
	raw, _ := os.ReadFile(f.record)
	for _, method := range []string{protocol.MethodReactionsAdd, protocol.MethodThreadsCreate, protocol.MethodThreadsArchive, protocol.MethodAttachmentsGet} {
		if !strings.Contains(string(raw), `"`+method+`"`) {
			t.Fatalf("chat got no %s", method)
		}
	}
}

// TestChannelRoomActionFeature proves that a channel without the feature
// answers 400 feature.
func TestChannelRoomActionFeature(t *testing.T) {
	f := newSendFixture(t)
	code, m := doScoped(t, http.MethodPost, f.e.base+"/v1/connectors/chat/rooms/r1/messages/m1/reactions", f.kitToken(t, "run-nofeat", "agent", "asker"), map[string]any{"emoji": "👀"})
	if e, _ := m["error"].(map[string]any); code != http.StatusBadRequest || e["code"] != "feature" {
		t.Fatalf("react: %d %v", code, m)
	}
}
