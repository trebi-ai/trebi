package api_test

import (
	"encoding/base64"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/trebi-ai/trebi/internal/alerts"
	"github.com/trebi-ai/trebi/internal/connectors"
	"github.com/trebi-ai/trebi/internal/connectors/protocol"
	"github.com/trebi-ai/trebi/internal/connectors/protocol/fakeadapter"
	"github.com/trebi-ai/trebi/internal/waittest"
)

// sendFixture has a live channel connection (chat, a fake adapter that
// records each request) and an operation connection (shop, whose programs
// append the recipient to a count file). The agents asker and block have
// both in their kit; loose has none.
type sendFixture struct {
	contactsFixture
	record string
	count  string
}

// sentMessages counts the messages/send requests that chat received.
func (f sendFixture) sentMessages(t *testing.T) int {
	t.Helper()
	raw, _ := os.ReadFile(f.record)
	return strings.Count(string(raw), `"`+protocol.MethodMessagesSend+`"`)
}

// calls counts the operation programs that ran.
func (f sendFixture) calls(t *testing.T) int {
	t.Helper()
	raw, _ := os.ReadFile(f.count)
	return strings.Count(string(raw), "\n")
}

func (f sendFixture) agentFile(t *testing.T, agent string) string {
	t.Helper()
	raw, err := os.ReadFile(filepath.Join(f.path, "agents", agent, "AGENT.md"))
	if err != nil {
		t.Fatal(err)
	}
	return string(raw)
}

// runToken is a run token whose run has chat and shop in its kit, or only
// the connections in conns.
func (f sendFixture) runToken(t *testing.T, run, kind, name string, conns ...string) string {
	t.Helper()
	if len(conns) == 0 {
		conns = []string{"chat", "shop"}
	}
	tok := f.token(t, run, kind, name)
	if _, err := f.e.st.DB().Exec(`UPDATE runs SET connectors_json = ? WHERE id = ?`, `["`+strings.Join(conns, `","`)+`"]`, run); err != nil {
		t.Fatal(err)
	}
	return tok
}

func (f sendFixture) call(t *testing.T, tok, op, to string) (int, map[string]any) {
	t.Helper()
	return doScoped(t, http.MethodPost, f.e.base+"/v1/connectors/shop/operations/"+op+"/call", tok,
		map[string]any{"workspace": f.ws, "input": map[string]any{"to": to}})
}

// release releases a held row as a person.
func (f sendFixture) release(t *testing.T, id, scope string) (int, map[string]any) {
	t.Helper()
	return f.e.do(t, http.MethodPost, "/v1/outbox/"+id+"/release?scope="+scope, nil)
}

func TestOperationCallHeld(t *testing.T) {
	f := newSendFixture(t)
	asker := f.runToken(t, "run-asker", "agent", "asker")

	if code, m := f.call(t, asker, "notify", "friend@x.io"); code != http.StatusOK {
		t.Fatalf("inside contacts: %d %v", code, m)
	}
	if n := f.calls(t); n != 1 {
		t.Fatalf("calls = %d, want 1", n)
	}

	code, m := f.call(t, asker, "notify", "stranger@x.io")
	id, _ := m["outbox_id"].(string)
	if code != http.StatusAccepted || m["held"] != true || m["sent"] != false || id == "" || m["inbox_id"] == "" {
		t.Fatalf("outside contacts: %d %v", code, m)
	}
	row := f.outboxRow(t, id)
	if row["kind"] != "operation" || row["hold_reason"] != "not_in_contacts" || row["status"] != "pending" || row["max_attempts"] != float64(1) {
		t.Fatalf("row %v", row)
	}
	if n := f.calls(t); n != 1 {
		t.Fatalf("held call ran: calls = %d", n)
	}
	items := f.heldItems(t)
	if len(items) != 1 || items[0].Subject != "send/held/"+id {
		t.Fatalf("items %+v", items)
	}

	code, m = f.call(t, f.runToken(t, "run-block", "agent", "block"), "notify", "stranger@x.io")
	if code != http.StatusBadRequest || errCode(m) != "validation" {
		t.Fatalf("block: %d %v", code, m)
	}
	if n := f.calls(t); n != 1 {
		t.Fatalf("refused call ran: calls = %d", n)
	}
}

func TestReleaseContactsChannelAndOperation(t *testing.T) {
	f := newSendFixture(t)
	asker := f.runToken(t, "run-asker", "agent", "asker")

	code, m := f.channelSend(t, asker, "stranger")
	chanID, _ := m["outbox_id"].(string)
	if code != http.StatusAccepted || chanID == "" {
		t.Fatalf("channel hold: %d %v", code, m)
	}
	if n := f.sentMessages(t); n != 0 {
		t.Fatalf("held message left: %d", n)
	}
	if code, m := f.release(t, chanID, "contact"); code != http.StatusOK {
		t.Fatalf("release channel: %d %v", code, m)
	}
	if row := f.outboxRow(t, chanID); row["status"] != "sent" {
		t.Fatalf("channel row %v", row)
	}
	if n := f.sentMessages(t); n != 1 {
		t.Fatalf("messages = %d, want 1", n)
	}
	if !strings.Contains(f.agentFile(t, "asker"), "chat:stranger") {
		t.Fatalf("contacts:\n%s", f.agentFile(t, "asker"))
	}
	if code, m := f.channelSend(t, asker, "stranger"); code != http.StatusOK || m["sent"] != true {
		t.Fatalf("send after release: %d %v", code, m)
	}

	code, m = f.call(t, asker, "notify", "stranger@x.io")
	opID, _ := m["outbox_id"].(string)
	if code != http.StatusAccepted || opID == "" {
		t.Fatalf("operation hold: %d %v", code, m)
	}
	if code, m := f.release(t, opID, "contact"); code != http.StatusOK {
		t.Fatalf("release operation: %d %v", code, m)
	}
	if row := f.outboxRow(t, opID); row["status"] != "sent" {
		t.Fatalf("operation row %v", row)
	}
	if n := f.calls(t); n != 1 {
		t.Fatalf("calls = %d, want 1", n)
	}
	if !strings.Contains(f.agentFile(t, "asker"), "stranger@x.io") {
		t.Fatalf("contacts:\n%s", f.agentFile(t, "asker"))
	}
	if code, m := f.call(t, asker, "notify", "stranger@x.io"); code != http.StatusOK {
		t.Fatalf("call after release: %d %v", code, m)
	}
	if n := f.calls(t); n != 2 {
		t.Fatalf("calls = %d, want 2", n)
	}
}

func TestReleaseOnceRunsOperationOnce(t *testing.T) {
	f := newSendFixture(t)
	asker := f.runToken(t, "run-asker", "agent", "asker")
	for _, tc := range []struct{ name, op, status string }{
		{"program succeeds", "notify", "sent"},
		{"program fails", "fail", "failed"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			before := f.calls(t)
			code, m := f.call(t, asker, tc.op, "once-"+tc.op+"@x.io")
			id, _ := m["outbox_id"].(string)
			if code != http.StatusAccepted || id == "" {
				t.Fatalf("hold: %d %v", code, m)
			}
			f.release(t, id, "once")
			row := f.outboxRow(t, id)
			if row["status"] != tc.status || row["attempts"] != float64(1) {
				t.Fatalf("row %v", row)
			}
			if n := f.calls(t) - before; n != 1 {
				t.Fatalf("program ran %d times, want 1", n)
			}
			if strings.Contains(f.agentFile(t, "asker"), "once-"+tc.op) {
				t.Fatal("scope once changed the contacts")
			}
		})
	}
}

// TestRunTokenKitRoutes proves that a run token reaches the send, history,
// rooms and threads routes only for a connection in its kit.
func TestRunTokenKitRoutes(t *testing.T) {
	f := newSendFixture(t)
	inKit := f.runToken(t, "run-in", "agent", "asker")
	outKit := f.runToken(t, "run-out", "agent", "asker", "shop")
	routes := []struct {
		name, method, path string
		body               any
		want               int
	}{
		{"send", http.MethodPost, "/v1/connectors/chat/send", map[string]any{"workspace": f.ws, "room": "friend", "text": "hi"}, http.StatusOK},
		{"history", http.MethodGet, "/v1/connectors/chat/rooms/r1/messages?workspace=" + f.ws, nil, http.StatusOK},
		{"rooms", http.MethodGet, "/v1/connectors/chat/rooms?workspace=" + f.ws, nil, http.StatusOK},
		{"threads", http.MethodGet, "/v1/connectors/chat/rooms/r1/threads?workspace=" + f.ws, nil, 0},
	}
	for _, rt := range routes {
		t.Run(rt.name, func(t *testing.T) {
			code, m := doScoped(t, rt.method, f.e.base+rt.path, inKit, rt.body)
			if code == http.StatusForbidden || code == http.StatusUnauthorized || (rt.want != 0 && code != rt.want) {
				t.Fatalf("in kit: %d %v", code, m)
			}
			if code, m := doScoped(t, rt.method, f.e.base+rt.path, outKit, rt.body); code != http.StatusForbidden {
				t.Fatalf("outside the kit: %d %v", code, m)
			}
		})
	}
}

func newSendFixture(t *testing.T) sendFixture {
	t.Helper()
	return newSendFixtureWith(t, []string{"history", "rooms.list"}, nil)
}

// newSendFixtureWith starts chat with the channel features and the history
// events. Its room r1 is a household room, so each run may read it.
func newSendFixtureWith(t *testing.T, features []string, events []protocol.Event) sendFixture {
	t.Helper()
	f := newSendFixtureRooms(t, features, events, []protocol.Room{{ID: "r1", Name: "General", Kind: protocol.RoomGroup}})
	_, conn := f.e.do(t, http.MethodGet, "/v1/connectors/chat", nil)
	inst, _ := conn["id"].(string)
	execAll(t, f.e.st, `INSERT INTO audiences (id, instance, room, members, created_at) VALUES ('aud_r1', '`+inst+`', 'r1', 'household', 't')`)
	return f
}

// newSendFixtureRooms is newSendFixtureWith with the rooms of the adapter.
func newSendFixtureRooms(t *testing.T, features []string, events []protocol.Event, rooms []protocol.Room) sendFixture {
	t.Helper()
	e := startEmailAPI(t)
	dir := t.TempDir()
	f := sendFixture{record: filepath.Join(dir, "record.jsonl"), count: filepath.Join(dir, "count.txt")}
	sb := &fakeadapter.Sandbox{
		Result:   protocol.InitializeResult{Features: features},
		LoggedIn: true,
		Rooms:    rooms,
		Events:   events,
		Record:   f.record,
	}
	sbPath := filepath.Join(dir, "sandbox.json")
	if err := sb.WriteFile(sbPath); err != nil {
		t.Fatal(err)
	}
	prog := func(tail string) []string {
		return []string{"sh", "-c", `echo "$1" >> "$COUNT"` + tail, "sh", "{input.to}"}
	}
	op := func(name, tail string) map[string]any {
		return map[string]any{
			"name": name, "label": name, "default": "on", "command": prog(tail), "env": map[string]string{"COUNT": f.count},
			"input":     map[string]any{"type": "object", "properties": map[string]any{"to": map[string]any{"type": "string"}}, "required": []string{"to"}},
			"recipient": map[string]any{"fields": []string{"to"}, "kind": "address"},
		}
	}
	mailOp := map[string]any{
		"name": "mail", "label": "mail", "default": "on", "command": []string{"sh", "-c", `echo mail >> "$COUNT"`}, "env": map[string]string{"COUNT": f.count},
		"input":     map[string]any{"type": "object", "properties": map[string]any{"raw": map[string]any{"type": "string"}, "to": map[string]any{"type": "string"}}, "required": []string{"raw"}},
		"recipient": map[string]any{"fields": []string{"to"}, "kind": "address", "mime": "raw"},
	}
	chat := map[string]any{"type": "chat", "slug": "chat", "from": "inline", "inputs": map[string]string{fakeadapter.Env: "sandbox:" + sbPath}, "manifest": map[string]any{
		"schema": "trebi-connector/1", "name": "chat", "title": "chat", "description": "Test connector", "version": "1.0.0",
		"events":  map[string]any{"command": `"` + os.Args[0] + `"`, "protocol": "trebi-connector/1", "types": []map[string]any{{"type": "message"}}},
		"channel": map[string]any{"features": features},
	}}
	shop := map[string]any{"type": "shop", "slug": "shop", "from": "inline", "manifest": map[string]any{
		"schema": "trebi-connector/1", "name": "shop", "title": "shop", "description": "Test connector", "version": "1.0.0",
		"actions": map[string]any{"operations": []map[string]any{op("notify", ""), op("fail", "; exit 3"), mailOp}},
	}}
	for _, def := range []map[string]any{chat, shop} {
		if code, body := e.do(t, http.MethodPost, "/v1/connectors", def); code != http.StatusCreated {
			t.Fatalf("connector %d %v", code, body)
		}
	}
	if code, body := e.do(t, http.MethodPost, "/v1/connectors/chat/connect", nil); code >= 300 {
		t.Fatalf("connect %d %v", code, body)
	}
	waittest.Until(t, "chat is not live", func() bool {
		code, _ := e.do(t, http.MethodGet, "/v1/connectors/chat/rooms", nil)
		return code == http.StatusOK
	})

	wsPath := filepath.Join(dir, "ws")
	writeTestFile(t, filepath.Join(wsPath, "TREBI.md"), "---\nharness: fake\n---\n\nAssistant.\n")
	writeTestFile(t, filepath.Join(wsPath, "agents", "asker", "AGENT.md"),
		"---\ndescription: Test agent.\ncontacts: [\"chat:friend\", friend@x.io]\nkit:\n  connectors: [chat, shop]\n---\n\nAsker.\n")
	writeTestFile(t, filepath.Join(wsPath, "agents", "other", "AGENT.md"),
		"---\ndescription: Test agent.\ncontacts: [\"chat:friend\"]\nkit:\n  connectors: [chat, shop]\n---\n\nOther.\n")
	writeTestFile(t, filepath.Join(wsPath, "agents", "block", "AGENT.md"),
		"---\ndescription: Test agent.\ncontacts_other: block\nkit:\n  connectors: [chat, shop]\n---\n\nBlock.\n")
	code, body := e.do(t, http.MethodPost, "/v1/workspaces", map[string]any{"path": wsPath, "name": "sendws", "people": adminPeople("ops@example.com")})
	if code != http.StatusCreated {
		t.Fatalf("workspace %d %v", code, body)
	}
	id, _ := body["id"].(string)
	f.contactsFixture = contactsFixture{e: e, ws: id, path: wsPath}
	return f
}

// TestReleaseParentChannelSendsPeers: the parent level writes chat:@id, sends
// the held rows of the same agent in that parent, and keeps the others. The
// row keeps the names of the room and the parent.
func TestReleaseParentChannelSendsPeers(t *testing.T) {
	rooms := []protocol.Room{
		{ID: "c1", Name: "#general", Kind: protocol.RoomChannel, Parent: "Acme", ParentID: "g1"},
		{ID: "c2", Name: "#random", Kind: protocol.RoomChannel, Parent: "Acme", ParentID: "g1"},
		{ID: "c3", Name: "#ops", Kind: protocol.RoomChannel, Parent: "Other", ParentID: "g2"},
	}
	f := newSendFixtureRooms(t, []string{"history", "rooms.list", "rooms.open"}, nil, rooms)
	asker := f.runToken(t, "run-asker", "agent", "asker")
	hold := func(tok, room string) string {
		code, m := f.channelSend(t, tok, room)
		if code != http.StatusAccepted || m["outbox_id"] == nil {
			t.Fatalf("hold %s: %d %v", room, code, m)
		}
		return m["outbox_id"].(string)
	}
	c1, c2, c3 := hold(asker, "c1"), hold(asker, "c2"), hold(asker, "c3")
	other := hold(f.runToken(t, "run-other", "agent", "other"), "c2")

	row := f.outboxRow(t, c1)
	place, _ := row["place"].(map[string]any)
	if row["agent"] != "asker" || place["room_name"] != "#general" || place["parent_name"] != "Acme" || place["parent_id"] != "g1" || place["room_kind"] != "channel" || row["waiting"] != float64(2) {
		t.Fatalf("row %v", row)
	}
	found := false
	for _, it := range f.heldItems(t) {
		if it.Subject == "send/held/"+c1 {
			if !strings.Contains(it.Title, "#general") {
				t.Fatalf("title %q", it.Title)
			}
			var kinds []string
			for _, a := range it.Actions {
				kinds = append(kinds, a.Kind)
			}
			if strings.Join(kinds, ",") != "send_release,send_allow_contact,send_allow_parent,send_cancel" || !it.Actions[2].Default {
				t.Fatalf("actions %+v", it.Actions)
			}
			found = true
		}
	}
	if !found {
		t.Fatal("no held item for c1")
	}

	code, m := f.release(t, c1, "parent")
	also, _ := m["also_sent"].([]any)
	if code != http.StatusOK || len(anyStrings(m["added"])) != 1 || anyStrings(m["added"])[0] != "chat:@g1" ||
		len(also) != 1 || also[0].(map[string]any)["id"] != c2 || also[0].(map[string]any)["status"] != "sent" {
		t.Fatalf("release: %d %v", code, m)
	}
	if n := f.sentMessages(t); n != 2 {
		t.Fatalf("messages = %d, want 2", n)
	}
	for id, status := range map[string]string{c1: "sent", c2: "sent", c3: "pending", other: "pending"} {
		if r := f.outboxRow(t, id); r["status"] != status {
			t.Errorf("row %s status %v, want %s", id, r["status"], status)
		}
	}
	if !strings.Contains(f.agentFile(t, "asker"), "chat:@g1") {
		t.Fatalf("contacts:\n%s", f.agentFile(t, "asker"))
	}
	if code, m := f.release(t, c3, "connection"); code != http.StatusBadRequest || errCode(m) != "validation" {
		t.Fatalf("connection of a connection that speaks as you: %d %v", code, m)
	}
}

// TestReleaseParentOnDirectMessage: a direct message has no parent level.
func TestReleaseParentOnDirectMessage(t *testing.T) {
	f := newSendFixtureRooms(t, []string{"history", "rooms.list", "rooms.open"}, nil, nil)
	code, m := doScoped(t, http.MethodPost, f.e.base+"/v1/connectors/chat/send", f.runToken(t, "run-asker", "agent", "asker"),
		map[string]any{"workspace": f.ws, "person": "u1", "text": "hi"})
	id, _ := m["outbox_id"].(string)
	if code != http.StatusAccepted || id == "" {
		t.Fatalf("hold: %d %v", code, m)
	}
	if code, m = f.release(t, id, "parent"); code != http.StatusBadRequest || errCode(m) != "validation" {
		t.Fatalf("parent on a dm: %d %v", code, m)
	}
	if code, m = f.release(t, id, "contacts"); code != http.StatusBadRequest {
		t.Fatalf("old scope: %d %v", code, m)
	}
	if code, m = f.release(t, id, "contact"); code != http.StatusOK {
		t.Fatalf("contact: %d %v", code, m)
	}
}

// TestThreadCreateHeld: a thread create in a room outside the contacts
// raises no refused item. It tells the agent to send into a thread, and the
// refused case names the room.
func TestThreadCreateHeld(t *testing.T) {
	rooms := []protocol.Room{{ID: "c1", Name: "#general", Kind: protocol.RoomChannel, Parent: "Acme", ParentID: "g1"}}
	f := newSendFixtureRooms(t, []string{"history", "rooms.list", "threads.create"}, nil, rooms)
	base := f.e.base + "/v1/connectors/chat/rooms/c1/threads"
	refusedItems := func() int {
		page, err := f.e.api.Alerts().List(t.Context(), alerts.ListOpts{Limit: 50})
		if err != nil {
			t.Fatal(err)
		}
		n := 0
		for _, it := range page.Items {
			if it.AlertKind == string(alerts.KindRecipientRefused) {
				n++
				if !strings.Contains(it.Title, "#general") {
					t.Errorf("refused title %q does not name the room", it.Title)
				}
			}
		}
		return n
	}

	code, m := doScoped(t, http.MethodPost, base, f.runToken(t, "run-asker", "agent", "asker"), map[string]any{"title": "x"})
	msg, _ := m["error"].(map[string]any)["message"].(string)
	details, _ := m["error"].(map[string]any)["details"].(map[string]any)
	if code != http.StatusBadRequest || errCode(m) != "validation" || msg != connectors.ThreadHeldText || details["held"] != true {
		t.Fatalf("held thread: %d %v", code, m)
	}
	if refusedItems() != 0 || len(f.heldItems(t)) != 0 {
		t.Fatalf("held thread raised an item: refused %d held %d", refusedItems(), len(f.heldItems(t)))
	}

	code, m = doScoped(t, http.MethodPost, base, f.runToken(t, "run-block", "agent", "block"), map[string]any{"title": "x"})
	if code != http.StatusBadRequest || errCode(m) != "validation" {
		t.Fatalf("refused thread: %d %v", code, m)
	}
	if refusedItems() != 1 {
		t.Fatalf("refused items = %d, want 1", refusedItems())
	}
}

// TestOperationMimeRecipients: the gate reads the To, Cc, and Bcc headers of
// the mime input. A bad mime value is a 400 that names the field.
func TestOperationMimeRecipients(t *testing.T) {
	f := newSendFixture(t)
	asker := f.runToken(t, "run-asker", "agent", "asker")
	mail := func(tok, raw string) (int, map[string]any) {
		return doScoped(t, http.MethodPost, f.e.base+"/v1/connectors/shop/operations/mail/call", tok,
			map[string]any{"workspace": f.ws, "input": map[string]any{"raw": raw}})
	}
	enc := func(msg string) string { return base64.URLEncoding.EncodeToString([]byte(msg)) }

	if code, m := mail(asker, enc("To: friend@x.io\r\n\r\nhi")); code != http.StatusOK {
		t.Fatalf("inside contacts: %d %v", code, m)
	}
	code, m := mail(asker, enc("To: friend@x.io\r\nBcc: stranger@x.io\r\n\r\nhi"))
	id, _ := m["outbox_id"].(string)
	if code != http.StatusAccepted || id == "" {
		t.Fatalf("bcc outside contacts: %d %v", code, m)
	}
	if row := f.outboxRow(t, id); row["recipients"] != "friend@x.io, stranger@x.io" {
		t.Fatalf("row %v", row)
	}
	if code, m = f.release(t, id, "contact"); code != http.StatusOK || len(anyStrings(m["added"])) != 1 || anyStrings(m["added"])[0] != "shop:stranger@x.io" {
		t.Fatalf("release: %d %v", code, m)
	}
	if code, m = mail(f.runToken(t, "run-block", "agent", "block"), enc("Cc: stranger@x.io\r\n\r\nhi")); code != http.StatusBadRequest || errCode(m) != "validation" {
		t.Fatalf("block: %d %v", code, m)
	}
	code, m = mail(asker, "!!!")
	details, _ := m["error"].(map[string]any)["details"].(map[string]any)
	if code != http.StatusBadRequest || errCode(m) != "validation" || details["field"] != "raw" {
		t.Fatalf("bad mime: %d %v", code, m)
	}
}
