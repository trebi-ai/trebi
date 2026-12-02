package api_test

import (
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/trebi-ai/trebi/internal/alerts"
)

// heldSend makes the asker agent send to a stranger and returns the 202 body.
func (f contactsFixture) heldSend(t *testing.T, tok string) map[string]any {
	t.Helper()
	code, m := f.send(t, tok, "stranger@example.net")
	if code != http.StatusAccepted || m["held"] != true {
		t.Fatalf("held send: %d %v", code, m)
	}
	return m
}

func (f contactsFixture) heldItems(t *testing.T) []alerts.InboxItem {
	t.Helper()
	page, err := f.e.api.Alerts().List(t.Context(), alerts.ListOpts{Limit: 50})
	if err != nil {
		t.Fatal(err)
	}
	var out []alerts.InboxItem
	for _, item := range page.Items {
		if item.AlertKind == string(alerts.KindSendHeld) && !item.Done {
			out = append(out, item)
		}
	}
	return out
}

func TestEmailSendAgentOutsideContactsHeld(t *testing.T) {
	f := newContactsFixture(t)
	m := f.heldSend(t, f.token(t, "run-asker", "agent", "asker"))
	if m["sent"] != false || m["status"] != "pending" || m["hold_reason"] != "not_in_contacts" ||
		!strings.Contains(m["message"].(string), "Do not send it again") || len(anyStrings(m["outside"])) != 1 {
		t.Fatalf("body %v", m)
	}
	if f.e.fw.sends != 0 {
		t.Fatalf("transport calls = %d, want 0", f.e.fw.sends)
	}
	items := f.heldItems(t)
	if len(items) != 1 || items[0].Subject != "send/held/"+m["outbox_id"].(string) || len(items[0].Actions) != 4 ||
		items[0].Actions[1].Kind != alerts.ActionSendAllowContact || items[0].Actions[2].Kind != alerts.ActionSendAllowParent ||
		!items[0].Actions[2].Default || items[0].Actions[2].Label != "Anyone at example.net" {
		t.Fatalf("items %+v", items)
	}
	code, list := f.e.do(t, http.MethodGet, "/v1/outbox?held=1", nil)
	if code != http.StatusOK || len(list["outbox"].([]any)) != 1 {
		t.Fatalf("held list %d %v", code, list)
	}
}

func TestEmailSendJobOutsideHeldUsesOwnerOther(t *testing.T) {
	f := newContactsFixture(t)
	f.heldSend(t, f.token(t, "run-ask-job", "job", "asker/digest"))
	// research has contacts_other: block, so its job is refused.
	code, m := f.send(t, f.token(t, "run-block-job", "job", "research/digest"), "stranger@example.net")
	if code != http.StatusBadRequest || errCode(m) != "validation" {
		t.Fatalf("block job: %d %v", code, m)
	}
}

func TestEmailSendBlockRefused(t *testing.T) {
	f := newContactsFixture(t)
	code, m := f.send(t, f.token(t, "run-block", "agent", "research"), "stranger@example.net")
	if code != http.StatusBadRequest || errCode(m) != "validation" || len(f.heldItems(t)) != 0 {
		t.Fatalf("block: %d %v", code, m)
	}
}

func TestEmailSendPersonNeverHeld(t *testing.T) {
	f := newContactsFixture(t)
	code, m := f.e.do(t, http.MethodPost, "/v1/email/send", map[string]any{
		"workspace": f.ws, "to": []string{"stranger@example.net"}, "subject": "s", "text": "t",
	})
	if code != http.StatusBadRequest || errCode(m) != "validation" {
		t.Fatalf("person send: %d %v", code, m)
	}
}

func TestOutboxReleaseOnce(t *testing.T) {
	f := newContactsFixture(t)
	id := f.heldSend(t, f.token(t, "run-asker", "agent", "asker"))["outbox_id"].(string)
	code, m := f.e.do(t, http.MethodPost, "/v1/outbox/"+id+"/release?scope=once", nil)
	row, _ := m["row"].(map[string]any)
	if code != http.StatusOK || row["status"] != "sent" || len(anyStrings(m["added"])) != 0 || f.e.fw.sends != 1 {
		t.Fatalf("release: %d %v sends %d", code, m, f.e.fw.sends)
	}
	if n := len(f.heldItems(t)); n != 0 {
		t.Fatalf("open held items = %d", n)
	}
	if code, m = f.e.do(t, http.MethodPost, "/v1/outbox/"+id+"/release?scope=once", nil); code != http.StatusConflict || errCode(m) != "not_held" {
		t.Fatalf("second release: %d %v", code, m)
	}
	for _, scope := range []string{"bogus", "contacts", ""} {
		if code, m = f.e.do(t, http.MethodPost, "/v1/outbox/"+id+"/release?scope="+scope, nil); code != http.StatusBadRequest || errCode(m) != "validation" {
			t.Fatalf("scope %q: %d %v", scope, code, m)
		}
	}
}

func (f contactsFixture) heldTo(t *testing.T, tok, addr string) string {
	t.Helper()
	code, m := f.send(t, tok, addr)
	if code != http.StatusAccepted || m["held"] != true {
		t.Fatalf("held send to %s: %d %v", addr, code, m)
	}
	return m["outbox_id"].(string)
}

// TestOutboxReleaseParentSendsPeers: the domain level writes @domain, sends
// the held rows of the same agent that it now allows, and keeps other rows.
func TestOutboxReleaseParentSendsPeers(t *testing.T) {
	f := newContactsFixture(t)
	tok := f.token(t, "run-asker", "agent", "asker")
	first := f.heldTo(t, tok, "a@example.net")
	peer := f.heldTo(t, tok, "b@example.net")
	elsewhere := f.heldTo(t, tok, "c@example.org")
	foreign := f.heldTo(t, f.token(t, "run-other", "agent", "other"), "d@example.net")

	if m := f.outboxRow(t, peer); m["waiting"] != float64(2) || m["agent"] != "asker" {
		t.Fatalf("peer row %v", m)
	}
	code, m := f.e.do(t, http.MethodPost, "/v1/outbox/"+first+"/release?scope=parent", nil)
	if code != http.StatusOK || len(anyStrings(m["added"])) != 1 || anyStrings(m["added"])[0] != "@example.net" {
		t.Fatalf("release: %d %v", code, m)
	}
	also, _ := m["also_sent"].([]any)
	if len(also) != 1 || also[0].(map[string]any)["id"] != peer || also[0].(map[string]any)["status"] != "sent" {
		t.Fatalf("also_sent %v", m["also_sent"])
	}
	if f.e.fw.sends != 2 {
		t.Fatalf("transport calls = %d, want 2", f.e.fw.sends)
	}
	for id, status := range map[string]string{first: "sent", peer: "sent", elsewhere: "pending", foreign: "pending"} {
		if row := f.outboxRow(t, id); row["status"] != status {
			t.Errorf("row %s status %v, want %s", id, row["status"], status)
		}
	}
	raw, err := os.ReadFile(filepath.Join(f.path, "agents", "asker", "AGENT.md"))
	if err != nil || !strings.Contains(string(raw), "@example.net") {
		t.Fatalf("AGENT.md = %q, %v", raw, err)
	}
	if n := len(f.heldItems(t)); n != 2 {
		t.Fatalf("open held items = %d, want 2", n)
	}
}

func TestOutboxReleaseConnectionNeedsLevel(t *testing.T) {
	f := newContactsFixture(t)
	id := f.heldSend(t, f.token(t, "run-asker", "agent", "asker"))["outbox_id"].(string)
	code, m := f.e.do(t, http.MethodPost, "/v1/outbox/"+id+"/release?scope=connection", nil)
	if code != http.StatusBadRequest || errCode(m) != "validation" || !strings.Contains(m["error"].(map[string]any)["message"].(string), "choose once or contact") {
		t.Fatalf("connection scope on mail: %d %v", code, m)
	}
	if row := f.outboxRow(t, id); row["status"] != "pending" {
		t.Fatalf("row %v", row)
	}
}

func TestOutboxReleaseContactWritesAgent(t *testing.T) {
	f := newContactsFixture(t)
	tok := f.token(t, "run-asker", "agent", "asker")
	id := f.heldSend(t, tok)["outbox_id"].(string)
	code, m := f.e.do(t, http.MethodPost, "/v1/outbox/"+id+"/release?scope=contact", nil)
	if code != http.StatusOK || len(anyStrings(m["added"])) != 1 || anyStrings(m["added"])[0] != "stranger@example.net" {
		t.Fatalf("release: %d %v", code, m)
	}
	raw, err := os.ReadFile(filepath.Join(f.path, "agents", "asker", "AGENT.md"))
	if err != nil || !strings.Contains(string(raw), "stranger@example.net") {
		t.Fatalf("AGENT.md = %q, %v", raw, err)
	}
	if code, m = f.send(t, tok, "stranger@example.net"); code != http.StatusOK {
		t.Fatalf("next send: %d %v", code, m)
	}
}

func TestOutboxReleaseByAgentForbidden(t *testing.T) {
	f := newContactsFixture(t)
	tok := f.token(t, "run-asker", "agent", "asker")
	id := f.heldSend(t, tok)["outbox_id"].(string)
	for _, path := range []string{"/release?scope=once", "/cancel"} {
		if code, m := doScoped(t, http.MethodPost, f.e.base+"/v1/outbox/"+id+path, tok, nil); code != http.StatusForbidden {
			t.Fatalf("agent %s: %d %v", path, code, m)
		}
	}
	if row := f.outboxRow(t, id); row["status"] != "pending" || row["hold_reason"] != "not_in_contacts" {
		t.Fatalf("row %v", row)
	}
}

func (f contactsFixture) outboxRow(t *testing.T, id string) map[string]any {
	t.Helper()
	code, m := f.e.do(t, http.MethodGet, "/v1/outbox/"+id, nil)
	if code != http.StatusOK {
		t.Fatalf("get %s: %d %v", id, code, m)
	}
	return m
}

func TestOutboxCancelHeldResolvesInbox(t *testing.T) {
	f := newContactsFixture(t)
	id := f.heldSend(t, f.token(t, "run-asker", "agent", "asker"))["outbox_id"].(string)
	if code, m := f.e.do(t, http.MethodPost, "/v1/outbox/"+id+"/cancel", nil); code != http.StatusOK || m["status"] != "canceled" {
		t.Fatalf("cancel: %d %v", code, m)
	}
	if n := len(f.heldItems(t)); n != 0 {
		t.Fatalf("open held items = %d", n)
	}
	if f.e.fw.sends != 0 {
		t.Fatalf("transport calls = %d", f.e.fw.sends)
	}
	// A canceled held row never goes out through retry.
	code, m := f.e.do(t, http.MethodPost, "/v1/outbox/"+id+"/retry", nil)
	if code != http.StatusConflict || errCode(m) != "send_held" {
		t.Fatalf("retry: %d %v", code, m)
	}
}

func TestOutboxRetryHeld409(t *testing.T) {
	f := newContactsFixture(t)
	id := f.heldSend(t, f.token(t, "run-asker", "agent", "asker"))["outbox_id"].(string)
	code, m := f.e.do(t, http.MethodPost, "/v1/outbox/"+id+"/retry", nil)
	if code != http.StatusConflict || errCode(m) != "send_held" {
		t.Fatalf("retry: %d %v", code, m)
	}
}

func TestDraftSendByRunHeld(t *testing.T) {
	f := newContactsFixture(t)
	code, m := f.e.do(t, http.MethodPost, "/v1/artifacts", map[string]any{
		"workspace": f.ws, "name": "outside", "owner": "agent:asker",
		"content": "---\nkind: email\nfrom: trebi\nto: [stranger@example.net]\nsubject: Hello\n---\nHello.\n",
	})
	if code != http.StatusCreated {
		t.Fatalf("draft: %d %v", code, m)
	}
	tok := f.token(t, "run-draft", "agent", "asker")
	code, m = doScoped(t, http.MethodPost, f.e.base+"/v1/artifacts/outside/versions/latest/send?workspace="+f.ws, tok, map[string]any{})
	if code != http.StatusAccepted || m["held"] != true || f.e.fw.sends != 0 || len(f.heldItems(t)) != 1 {
		t.Fatalf("draft send: %d %v", code, m)
	}
}

func TestAgentPayloadContactsOtherDefaultAsk(t *testing.T) {
	f := newContactsFixture(t)
	for name, want := range map[string]string{"asker": "ask", "research": "block"} {
		code, m := f.e.do(t, http.MethodGet, "/v1/workspaces/"+f.ws+"/agents/"+name, nil)
		if code != http.StatusOK || m["contacts_other"] != want {
			t.Fatalf("%s: %d %v", name, code, m)
		}
	}
	code, m := f.e.do(t, http.MethodPut, "/v1/workspaces/"+f.ws+"/agents/fresh", map[string]any{
		"description": "Test agent.", "contacts_other": "block",
	})
	if code != http.StatusCreated {
		t.Fatalf("put: %d %v", code, m)
	}
	if _, m = f.e.do(t, http.MethodGet, "/v1/workspaces/"+f.ws+"/agents/fresh", nil); m["contacts_other"] != "block" {
		t.Fatalf("after put: %v", m)
	}
	if code, m = f.e.do(t, http.MethodPut, "/v1/workspaces/"+f.ws+"/agents/odd", map[string]any{
		"description": "Test agent.", "contacts_other": "maybe",
	}); code != http.StatusBadRequest {
		t.Fatalf("bad value: %d %v", code, m)
	}
}
