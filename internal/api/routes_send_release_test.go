package api_test

import (
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"testing"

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
	if code, m := f.release(t, chanID, "contacts"); code != http.StatusOK {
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
	if code, m := f.release(t, opID, "contacts"); code != http.StatusOK {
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
// events.
func newSendFixtureWith(t *testing.T, features []string, events []protocol.Event) sendFixture {
	t.Helper()
	e := startEmailAPI(t)
	dir := t.TempDir()
	f := sendFixture{record: filepath.Join(dir, "record.jsonl"), count: filepath.Join(dir, "count.txt")}
	sb := &fakeadapter.Sandbox{
		Result:   protocol.InitializeResult{Features: features},
		LoggedIn: true,
		Rooms:    []protocol.Room{{ID: "r1", Name: "General", Kind: protocol.RoomGroup}},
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
	chat := map[string]any{"type": "chat", "slug": "chat", "from": "inline", "inputs": map[string]string{fakeadapter.Env: "sandbox:" + sbPath}, "manifest": map[string]any{
		"schema": "trebi-connector/1", "name": "chat", "title": "chat", "description": "Test connector", "version": "1.0.0",
		"events":  map[string]any{"command": `"` + os.Args[0] + `"`, "protocol": "trebi-connector/1", "types": []map[string]any{{"type": "message"}}},
		"channel": map[string]any{"features": features},
	}}
	shop := map[string]any{"type": "shop", "slug": "shop", "from": "inline", "manifest": map[string]any{
		"schema": "trebi-connector/1", "name": "shop", "title": "shop", "description": "Test connector", "version": "1.0.0",
		"actions": map[string]any{"operations": []map[string]any{op("notify", ""), op("fail", "; exit 3")}},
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
	writeTestFile(t, filepath.Join(wsPath, "agents", "block", "AGENT.md"),
		"---\ndescription: Test agent.\ncontacts_other: block\nkit:\n  connectors: [chat, shop]\n---\n\nBlock.\n")
	code, body := e.do(t, http.MethodPost, "/v1/workspaces", map[string]any{"path": wsPath, "name": "sendws", "admins": []string{"ops@example.com"}})
	if code != http.StatusCreated {
		t.Fatalf("workspace %d %v", code, body)
	}
	id, _ := body["id"].(string)
	f.contactsFixture = contactsFixture{e: e, ws: id, path: wsPath}
	return f
}
