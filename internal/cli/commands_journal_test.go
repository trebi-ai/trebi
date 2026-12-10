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

func TestNoteListCommand(t *testing.T) {
	t.Setenv("TREBI_RUN_ID", "run_1")
	s := newStateTestServer(t)
	s.reply = `{"results":[{"id":"jr_2","kind":"done","owner_id":"jb_a","text":"Sent the digest","at":"2026-12-08T22:00:00Z"}],"next_cursor":"jr_2"}`
	out, err := runCLI(t, s.client(), "note", "list", "--since", "7d", "--limit", "5")
	if err != nil {
		t.Fatal(err)
	}
	if s.method != "GET" || s.uri != "/v1/journal?kind=asked%2Cdecided%2Cbooked%2Cdone%2Cnote&limit=5&since=7d" {
		t.Fatalf("list: %s %s", s.method, s.uri)
	}
	if !strings.Contains(out, "jr_2") || !strings.Contains(out, "Sent the digest") || !strings.Contains(out, "--cursor jr_2") {
		t.Fatalf("out %q", out)
	}
}

func TestRecallCommand(t *testing.T) {
	t.Setenv("TREBI_RUN_ID", "run_1")
	s := newStateTestServer(t)
	s.reply = `{"results":[
		{"id":"jr_1","kind":"artifact","owner":"ellis","owner_id":"agt_ellis","place":{"instance":"","room":""},"text":"Trip plan v10","snippet":"[Serra] [Verde] train","at":"2026-12-08T22:05:00Z"},
		{"id":"jr_2","kind":"message","owner":"ellis","owner_id":"agt_ellis","place":{"instance":"con_wa","room":"g1"},"snippet":"the [serra] charge","more":2,"at":"2026-12-08T22:08:00Z"},
		{"id":"jr_3","kind":"booked","owner":"ellis/transfer","owner_id":"jb_a","place":{"instance":"","room":""},"text":"Booked the Serra Verde train","snippet":"x","at":"2026-12-08T22:09:00Z"}]}`
	out, err := runCLI(t, s.client(), "recall", "serra", "verde", "--since", "30d", "--kind", "artifact,message")
	if err != nil {
		t.Fatal(err)
	}
	if s.method != "GET" || s.uri != "/v1/journal?kind=artifact%2Cmessage&limit=8&q=serra+verde&since=30d" {
		t.Fatalf("recall: %s %s", s.method, s.uri)
	}
	lines := 0
	for _, l := range strings.Split(out, "\n") {
		if strings.Contains(l, "jr_") {
			lines++
		}
	}
	if lines != 3 || !strings.Contains(out, "+2 more in this chat") || !strings.Contains(out, "con_wa/g1") || !strings.Contains(out, "Booked the Serra Verde train") {
		t.Fatalf("out %q", out)
	}
	if _, err := runCLI(t, s.client(), "recall"); err == nil {
		t.Fatal("recall with no words")
	}

	s.reply = `{"entry":{"id":"jr_1","kind":"artifact","text":"Trip plan v10","at":"2026-12-08T22:05:00Z"},"removed":true}`
	out, err = runCLI(t, s.client(), "recall", "show", "jr_1")
	if err != nil || s.uri != "/v1/journal/jr_1" || !strings.Contains(out, "This version is removed.") {
		t.Fatalf("show: %v %s %q", err, s.uri, out)
	}
}
