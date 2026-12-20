package api_test

import (
	"fmt"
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

// TestRunTokenCallCountsThroughTrebi proves that a call of a run token to a
// connector route counts for the run: the row names the operation and the
// connector. A call with no token and a refused call add none. A read of
// the run adds none either.
func TestRunTokenCallCountsThroughTrebi(t *testing.T) {
	f := newSendFixture(t)
	asker := f.runToken(t, "run-asker", "agent", "asker")
	if code, m := f.channelSend(t, asker, "friend"); code != http.StatusOK {
		t.Fatalf("send with a run token: %d %v", code, m)
	}
	if code, m := f.channelSend(t, "", "friend"); code != http.StatusOK {
		t.Fatalf("send with no token: %d %v", code, m)
	}
	outside := f.runToken(t, "run-outside", "agent", "asker", "shop")
	if code, m := f.channelSend(t, outside, "friend"); code != http.StatusForbidden {
		t.Fatalf("a send outside the kit: %d %v", code, m)
	}
	code, m := doScoped(t, http.MethodGet, f.e.base+"/v1/runs/run-asker/resources", asker, nil)
	conns, _ := m["connectors"].([]any)
	if code != http.StatusOK || len(conns) != 1 {
		t.Fatalf("resources of the run: %d %v", code, m)
	}
	if c := conns[0].(map[string]any); c["name"] != "chat" || c["used"] != true || c["given"] != false || c["count"] != float64(1) {
		t.Fatalf("connector of the run: %v", c)
	}

	rows := map[string]int{}
	q, err := f.e.st.DB().Query(`SELECT run_id, part, kind, name, calls FROM run_resources
		WHERE run_id IN ('run-asker', 'run-outside')`)
	if err != nil {
		t.Fatal(err)
	}
	for q.Next() {
		var run, part, kind, name string
		var calls int
		if err := q.Scan(&run, &part, &kind, &name, &calls); err != nil {
			t.Fatal(err)
		}
		rows[run+" "+part+" "+kind+" "+name] = calls
	}
	if err := q.Err(); err != nil {
		t.Fatal(err)
	}
	if fmt.Sprint(rows) != "map[run-asker trebi:send connector chat:1]" {
		t.Fatalf("rows of the calls through Trebi: %v", rows)
	}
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
	code, body := e.do(t, http.MethodPost, "/v1/workspaces", map[string]any{"path": wsPath, "name": "chatws", "people": adminPeople("ops@example.com")})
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

// TestChannelDownloadDefaultsAttachment: the download route with no file id
// takes the first file of the stored message.
func TestChannelDownloadDefaultsAttachment(t *testing.T) {
	f := newSendFixtureWith(t, []string{"history", "rooms.list", "attachments.get"}, nil)
	_, conn := f.e.do(t, http.MethodGet, "/v1/connectors/chat", nil)
	inst, _ := conn["id"].(string)
	execAll(t, f.e.st, `INSERT INTO events (id, connector, instance, received_at, trace_id, room, source_id, raw_json) VALUES
		('e1', 'chat', '`+inst+`', '2026-12-01', 't', 'r1', 'm1', '{"id":"m1","attachments":[{"name":"no id"},{"id":"a2","name":"b.pdf"}]}'),
		('e2', 'chat', '`+inst+`', '2026-12-01', 't', 'r1', 'm2', '{"id":"m2","text":"no file"}')`)
	asker := f.kitToken(t, "run-dl", "agent", "asker")
	base := f.e.base + "/v1/connectors/chat/rooms/r1/messages/"
	ws := map[string]any{"workspace": f.ws}

	code, m := doScoped(t, http.MethodPost, base+"m1/download", asker, ws)
	if code != http.StatusOK || m["path"] != "downloads/chat/m1/m1-a2.txt" {
		t.Fatalf("first file: %d %v", code, m)
	}
	code, m = doScoped(t, http.MethodPost, base+"m2/download", asker, ws)
	if e, _ := m["error"].(map[string]any); code != http.StatusBadRequest || e["code"] != "validation" || !strings.Contains(e["message"].(string), "the message has no file") {
		t.Fatalf("no file: %d %v", code, m)
	}
	if code, m := doScoped(t, http.MethodPost, base+"m1/attachments/a1/download", asker, ws); code != http.StatusOK || m["path"] != "downloads/chat/m1/m1-a1.txt" {
		t.Fatalf("named file: %d %v", code, m)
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

// TestRoomShareRoutes proves the rooms list and the share setting.
func TestRoomShareRoutes(t *testing.T) {
	f, inst := roomsFixture(t)
	rooms := func() map[string]map[string]any {
		t.Helper()
		code, m := f.e.do(t, http.MethodGet, "/v1/workspaces/"+f.ws+"/rooms", nil)
		if code != http.StatusOK {
			t.Fatalf("rooms %d %v", code, m)
		}
		out := map[string]map[string]any{}
		for _, raw := range m["rooms"].([]any) {
			r := raw.(map[string]any)
			out[r["room"].(string)] = r
		}
		return out
	}
	list := rooms()
	for room, want := range map[string]string{"22@lid": "Emma/direct", "g1": "Larco Finance/group", "cui": "Trip plan/trebi"} {
		r := list[room]
		if r == nil || r["name"].(string)+"/"+r["kind"].(string) != want || r["shared"] != false {
			t.Errorf("room %s: %v, want %s", room, r, want)
		}
	}
	dm := list["22@lid"]
	members, _ := dm["members"].([]any)
	if dm["connection"] != "chat" || dm["instance"] != inst || len(members) != 1 || members[0].(map[string]any)["person"] != "Emma" {
		t.Fatalf("direct chat %v", dm)
	}
	if ui := list["cui"]; ui["connection"] != "ui" || ui["members"].([]any)[0].(map[string]any)["id"] != "admins" {
		t.Fatalf("UI chat %v", ui)
	}

	share := "/v1/workspaces/" + f.ws + "/rooms/chat/22@lid"
	if code, m := f.e.do(t, http.MethodPatch, share, map[string]any{"shared": true}); code != http.StatusBadRequest || errDetails(m)["confirm_required"] != true {
		t.Fatalf("share with no confirm: %d %v", code, m)
	}
	for _, tok := range []string{f.token(t, "run-share-agent", "agent", "asker"), f.token(t, "run-share-job", "job", "asker/digest")} {
		if code, m := doScoped(t, http.MethodPatch, f.e.base+share+"?confirm=1", tok, map[string]any{"shared": true}); code != http.StatusForbidden {
			t.Fatalf("run share: %d %v", code, m)
		}
	}
	asst := shareAssistantToken(t, f.e, f.ws)
	if code, m := doScoped(t, http.MethodPatch, f.e.base+share, asst, map[string]any{"shared": true}); code != http.StatusBadRequest || errDetails(m)["confirm_required"] != true {
		t.Fatalf("assistant share with no confirm: %d %v", code, m)
	}
	if code, m := f.e.do(t, http.MethodPatch, share+"?confirm=1", map[string]any{"shared": true}); code != http.StatusOK {
		t.Fatalf("share: %d %v", code, m)
	}
	var frames int
	if err := f.e.st.DB().QueryRow(`SELECT count(*) FROM event_log WHERE topic = 'room.updated'`).Scan(&frames); err != nil || frames != 1 {
		t.Fatalf("room.updated frames %d (err %v)", frames, err)
	}
	if r := rooms()["22@lid"]; r["shared"] != true || r["shared_by"] != "admins" || r["shared_at"] == nil {
		t.Fatalf("shared room %v", r)
	}
	if code, m := f.e.do(t, http.MethodGet, "/v1/conversations/cdm", nil); code != http.StatusOK || m["shared"] != true {
		t.Fatalf("conversation shared: %d %v", code, m["shared"])
	}
	if code, m := f.e.do(t, http.MethodPatch, share, map[string]any{"shared": false}); code != http.StatusOK {
		t.Fatalf("off: %d %v", code, m)
	}
	if r := rooms()["22@lid"]; r["shared"] != false {
		t.Fatalf("room after off %v", r)
	}
	if code, m := f.e.do(t, http.MethodPatch, "/v1/workspaces/"+f.ws+"/rooms/nope/r1?confirm=1", map[string]any{"shared": true}); code != http.StatusBadRequest {
		t.Fatalf("unknown connection: %d %v", code, m)
	}
	if code, m := f.e.do(t, http.MethodPatch, "/v1/workspaces/"+f.ws+"/rooms/ui/none?confirm=1", map[string]any{"shared": true}); code != http.StatusNotFound {
		t.Fatalf("unknown conversation: %d %v", code, m)
	}
	if code, m := f.e.do(t, http.MethodPatch, "/v1/workspaces/"+f.ws+"/rooms/ui/cui?confirm=1", map[string]any{"shared": true}); code != http.StatusOK {
		t.Fatalf("UI chat share: %d %v", code, m)
	}
}

// TestRoomsListConversationAndMemberNames gives each room its chat and each
// person member a name.
func TestRoomsListConversationAndMemberNames(t *testing.T) {
	f, _ := roomsFixture(t)
	code, m := f.e.do(t, http.MethodGet, "/v1/workspaces/"+f.ws+"/rooms", nil)
	if code != http.StatusOK {
		t.Fatalf("rooms %d %v", code, m)
	}
	conv := map[string]string{}
	for _, raw := range m["rooms"].([]any) {
		r := raw.(map[string]any)
		conv[r["room"].(string)], _ = r["conversation_id"].(string)
		if r["room"] == "22@lid" {
			if member := r["members"].([]any)[0].(map[string]any); member["name"] != "Emma" {
				t.Fatalf("member %v", member)
			}
		}
		if r["room"] == "cui" {
			if member := r["members"].([]any)[0].(map[string]any); member["name"] != nil {
				t.Fatalf("admins member has a name: %v", member)
			}
		}
	}
	if conv["22@lid"] != "cdm" || conv["g1"] != "cg" || conv["cui"] != "cui" {
		t.Fatalf("conversations %v", conv)
	}
}

// TestWorkspacePeoplePatchRoute proves the people gate of a workspace patch:
// a bad id gives 400, a run gets 403, and the assistant needs confirm.
func TestWorkspacePeoplePatchRoute(t *testing.T) {
	f := newChatFixture(t)
	path := "/v1/workspaces/" + f.ws
	people := map[string]any{"people": []map[string]any{{"name": "Emma", "ids": []string{"chat:22@lid"}, "role": "admin"}}}
	if code, m := f.e.do(t, http.MethodPatch, path, map[string]any{"people": []map[string]any{{"name": "Emma", "ids": []string{"@acme.com"}, "role": "admin"}}}); code != http.StatusBadRequest ||
		errCode(m) != "validation" || errDetails(m)["field"] != "people" {
		t.Fatalf("bad id: %d %v", code, m)
	}
	for _, tok := range []string{f.token(t, "run-people-agent", "agent", "asker"), f.token(t, "run-people-job", "job", "asker/digest")} {
		if code, m := doScoped(t, http.MethodPatch, f.e.base+path, tok, people); code != http.StatusForbidden {
			t.Fatalf("run: %d %v", code, m)
		}
	}
	asst := shareAssistantToken(t, f.e, f.ws)
	if code, m := doScoped(t, http.MethodPatch, f.e.base+path, asst, people); code != http.StatusBadRequest || errDetails(m)["confirm_required"] != true {
		t.Fatalf("assistant with no confirm: %d %v", code, m)
	}
	code, m := doScoped(t, http.MethodPatch, f.e.base+path+"?confirm=1", asst, people)
	if list, _ := m["people"].([]any); code != http.StatusOK || len(list) != 1 {
		t.Fatalf("assistant with confirm: %d %v", code, m)
	}
	// A workspace keeps at least one admin: null and a list of members are refused.
	for _, bad := range []any{nil, []map[string]any{}, []map[string]any{{"name": "Max", "ids": []string{"chat:33@lid"}}}} {
		if code, m := f.e.do(t, http.MethodPatch, path, map[string]any{"people": bad}); code != http.StatusBadRequest ||
			errCode(m) != "validation" || errDetails(m)["field"] != "people" {
			t.Fatalf("people %v: %d %v", bad, code, m)
		}
	}
	if code, m := f.e.do(t, http.MethodGet, path, nil); code != http.StatusOK || len(anyPeople(m)) != 1 {
		t.Fatalf("a refused patch changed the people: %d %v", code, m["people"])
	}
}

// TestChannelHistoryAudience: a run reads the history of a room, and
// downloads from it, only when the room audience covers its viewer.
func TestChannelHistoryAudience(t *testing.T) {
	events := []protocol.Event{
		{ID: "m1", Type: "message", TS: "2026-12-01T10:00:00Z", Room: &protocol.Room{ID: "r1"}, Text: "group"},
		{ID: "m2", Type: "message", TS: "2026-12-01T11:00:00Z", Room: &protocol.Room{ID: "22@lid"}, Text: "Emma alone"},
	}
	f := newSendFixtureRooms(t, []string{"history", "rooms.list", "attachments.get"}, events,
		[]protocol.Room{{ID: "r1", Name: "Larco Finance", Kind: protocol.RoomGroup}, {ID: "22@lid", Name: "Emma", Kind: protocol.RoomDM}})
	_, conn := f.e.do(t, http.MethodGet, "/v1/connectors/chat", nil)
	inst, _ := conn["id"].(string)
	larco := f.kitToken(t, "run-larco", "agent", "asker")
	execAll(t, f.e.st,
		`INSERT INTO audiences (id, instance, room, members, created_at) VALUES
			('aud_r1', '`+inst+`', 'r1', '`+inst+`:11@lid`+"\n"+inst+`:33@lid', 't'),
			('aud_dm', '`+inst+`', '22@lid', '`+inst+`:22@lid', 't')`,
		`UPDATE runs SET viewer_id = 'aud_r1', audience_id = 'aud_r1' WHERE id = 'run-larco'`)
	base := f.e.base + "/v1/connectors/chat/rooms/"
	ws := map[string]any{"workspace": f.ws}
	if code, m := doScoped(t, http.MethodGet, base+"r1/messages", larco, nil); code != http.StatusOK {
		t.Fatalf("own room history: %d %v", code, m)
	}
	if code, m := doScoped(t, http.MethodGet, base+"22@lid/messages", larco, nil); code != http.StatusNotFound {
		t.Fatalf("Emma's room history: %d %v", code, m)
	}
	if code, m := doScoped(t, http.MethodGet, base+"g9/messages", larco, nil); code != http.StatusNotFound {
		t.Fatalf("a room with no audience: %d %v", code, m)
	}
	if code, m := doScoped(t, http.MethodPost, base+"r1/messages/m1/attachments/a1/download", larco, ws); code != http.StatusOK {
		t.Fatalf("own room download: %d %v", code, m)
	}
	if code, m := doScoped(t, http.MethodPost, base+"22@lid/messages/m2/attachments/a1/download", larco, ws); code != http.StatusNotFound {
		t.Fatalf("Emma's room download: %d %v", code, m)
	}
	if code, m := doScoped(t, http.MethodGet, base+"22@lid/messages", "", nil); code != http.StatusOK {
		t.Fatalf("person history: %d %v", code, m)
	}
}

// roomsFixture is the chat fixture with a direct chat, a group, and a UI
// chat, each with an audience, and the household people.
func roomsFixture(t *testing.T) (contactsFixture, string) {
	t.Helper()
	f := newChatFixture(t)
	code, conn := f.e.do(t, http.MethodGet, "/v1/connectors/chat", nil)
	inst, _ := conn["id"].(string)
	if code != http.StatusOK || inst == "" {
		t.Fatalf("connection %d %v", code, conn)
	}
	for _, q := range []string{
		`INSERT INTO conversations (id, workspace_id, key, title, created_at, updated_at) VALUES
			('cdm', '` + f.ws + `', 'k1', NULL, 't', 't'), ('cg', '` + f.ws + `', 'k2', NULL, 't', 't'), ('cui', '` + f.ws + `', 'k3', 'Trip plan', 't', 't')`,
		`INSERT INTO conversation_channels (id, conversation_id, connector, instance, room, created_at) VALUES
			('h1', 'cdm', 'chat', '` + inst + `', '22@lid', 't'), ('h2', 'cg', 'chat', '` + inst + `', 'g1', 't')`,
		`INSERT INTO events (id, connector, instance, received_at, trace_id, room, raw_json) VALUES
			('e1', 'chat', '` + inst + `', '2026-12-01', 't', '22@lid', '{"room":{"id":"22@lid","kind":"dm","name":"Emma"}}'),
			('e2', 'chat', '` + inst + `', '2026-12-01', 't', 'g1', '{"room":{"id":"g1","kind":"group","name":"Larco Finance"}}')`,
		`INSERT INTO audiences (id, instance, room, members, created_at) VALUES
			('aud_dm', '` + inst + `', '22@lid', '` + inst + `:22@lid', 't'),
			('aud_g', '` + inst + `', 'g1', 'room:` + inst + `/g1', 't'),
			('aud_ui', 'ui', 'cui', 'admins', 't')`,
	} {
		if _, err := f.e.st.DB().Exec(q); err != nil {
			t.Fatalf("%s: %v", q, err)
		}
	}
	people := []map[string]any{{"name": "Emma", "ids": []string{"chat:22@lid"}}, {"name": "Fritz", "ids": []string{"ops@example.com"}, "role": "admin"}}
	if code, m := f.e.do(t, http.MethodPatch, "/v1/workspaces/"+f.ws, map[string]any{"people": people}); code != http.StatusOK {
		t.Fatalf("people %d %v", code, m)
	}
	return f, inst
}
