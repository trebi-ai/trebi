package cli

import (
	"encoding/json"
	"strings"
	"testing"
)

func TestNoteCommand(t *testing.T) {
	t.Setenv("TREBI_RUN_ID", "run_1")
	s := newStateTestServer(t)
	s.reply = `{"id":"jr_1","kind":"booked","text":"Train booked"}`
	out, err := runCLI(t, s.client(), "note", "Train", "booked", "--kind", "booked", "--ref", "trip")
	if err != nil {
		t.Fatal(err)
	}
	if s.method != "POST" || s.uri != "/v1/notes" || strings.TrimSpace(out) != "jr_1" {
		t.Fatalf("run note: %s %s out %q", s.method, s.uri, out)
	}
	if b, _ := json.Marshal(s.body); string(b) != `{"kind":"booked","ref":"trip","text":"Train booked"}` {
		t.Fatalf("run body %s", b)
	}
	if _, err := runCLI(t, s.client(), "note", "list"); err == nil || !strings.Contains(err.Error(), "--text") {
		t.Fatalf("text list: %v", err)
	}
	if _, err := runCLI(t, s.client(), "note", "--text", "list"); err != nil || s.body["text"] != "list" {
		t.Fatalf("--text list: %v %v", err, s.body)
	}

	t.Setenv("TREBI_RUN_ID", "")
	if _, err := runCLI(t, s.client(), "note", "x"); err == nil || !strings.Contains(err.Error(), "--owner") {
		t.Fatalf("person with no owner: %v", err)
	}
	if _, err := runCLI(t, s.client(), "note", "Use the new card", "--owner", "ellis", "-w", "ws_1", "--private"); err != nil {
		t.Fatal(err)
	}
	if s.body["owner"] != "ellis" || s.body["workspace"] != "ws_1" || s.body["private"] != true || s.body["kind"] != "note" {
		t.Fatalf("person body %v", s.body)
	}

	s.reply = `{"deleted":"jr_1"}`
	if out, err := runCLI(t, s.client(), "note", "delete", "jr_1"); err != nil || s.method != "DELETE" || s.uri != "/v1/notes/jr_1" || !strings.Contains(out, "deleted jr_1") {
		t.Fatalf("delete: %v %s %s %q", err, s.method, s.uri, out)
	}
}
