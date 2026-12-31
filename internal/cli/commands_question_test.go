package cli

import (
	"encoding/json"
	"net/http"
	"strings"
	"testing"
	"time"
)

func TestQuestionCommand(t *testing.T) {
	t.Setenv("TREBI_RUN_ID", "run_1")
	s := newStateTestServer(t)
	s.status = http.StatusCreated
	s.reply = `{"id":"qs_1","status":"open","text":"What was the $276 for?","asked_at":"2026-12-09T10:00:00Z","revision":1}`
	out, err := runCLI(t, s.client(), "question", "ask", "What was the $276 for?", "--subject", "pierre", "--item", "2",
		"--via", "whatsapp-ellis", "--room", "g1", "--message", "m1", "--expires", "4d")
	if err != nil {
		t.Fatal(err)
	}
	if s.method != "POST" || s.uri != "/v1/questions" || strings.TrimSpace(out) != "qs_1" {
		t.Fatalf("ask: %s %s out %q", s.method, s.uri, out)
	}
	if b, _ := json.Marshal(s.body); string(b) != `{"expires":"4d","item":2,"message":"m1","room":"g1","subject":"pierre","text":"What was the $276 for?","via":"whatsapp-ellis"}` {
		t.Fatalf("ask body %s", b)
	}
	// An urgent question with a due time sends both.
	s.status = http.StatusCreated
	if _, err := runCLI(t, s.client(), "question", "ask", "Pay the invoice?", "--urgent", "--due", "2h"); err != nil {
		t.Fatal(err)
	}
	if b, _ := json.Marshal(s.body); string(b) != `{"due":"2h","text":"Pay the invoice?","urgent":true}` {
		t.Fatalf("urgent ask body %s", b)
	}

	asked := time.Now().Add(-3 * time.Hour).UTC().Format(time.RFC3339)
	s.status = http.StatusConflict
	s.reply = `{"error":{"code":"conflict","message":"x","details":{"reason":"asked","existing":{"id":"qs_0","status":"open","asked_at":"` + asked + `"}}}}`
	_, err = runCLI(t, s.client(), "question", "ask", "again?", "--subject", "pierre")
	if err == nil || err.Error() != "already asked: qs_0 (3h), open" {
		t.Fatalf("409: %v", err)
	}

	s.status = http.StatusOK
	s.reply = `{"questions":[{"id":"qs_1","status":"open","owner":"ellis/transfer","to":"Emma","subject":"pierre","text":"x","asked_at":"2026-12-09T10:00:00Z"}]}`
	out, err = runCLI(t, s.client(), "question", "ls", "--owner", "self", "--due", "--age", "6h")
	if err != nil || s.uri != "/v1/questions?age=6h&due=1&owner=self" || !strings.Contains(out, "qs_1") || !strings.Contains(out, "pierre") {
		t.Fatalf("ls: %v %s %q", err, s.uri, out)
	}

	s.reply = `{"id":"qs_1","status":"answered","answer":"Rent","answered_by":"Emma","asked_at":"2026-12-09T10:00:00Z","revision":2}`
	if _, err := runCLI(t, s.client(), "question", "answer", "qs_1", "--text", "Rent", "--by", "Emma", "--revision", "1"); err != nil {
		t.Fatal(err)
	}
	if s.uri != "/v1/questions/qs_1/answer" || s.body["text"] != "Rent" || s.body["by"] != "Emma" || s.body["revision"] != float64(1) {
		t.Fatalf("answer: %s %v", s.uri, s.body)
	}
	if _, err := runCLI(t, s.client(), "question", "close", "qs_1", "--reason", "paid"); err != nil || s.uri != "/v1/questions/qs_1/close" || s.body["reason"] != "paid" {
		t.Fatalf("close: %v %s %v", err, s.uri, s.body)
	}
	if _, err := runCLI(t, s.client(), "question", "remind", "qs_1", "--message", "m2"); err != nil || s.uri != "/v1/questions/qs_1/remind" || s.body["message"] != "m2" {
		t.Fatalf("remind: %v %s %v", err, s.uri, s.body)
	}
	out, err = runCLI(t, s.client(), "question", "show", "qs_1")
	if err != nil || s.method != "GET" || s.uri != "/v1/questions/qs_1" || !strings.Contains(out, "answer by Emma: Rent") {
		t.Fatalf("show: %v %s %q", err, s.uri, out)
	}

	t.Setenv("TREBI_RUN_ID", "")
	if _, err := runCLI(t, s.client(), "question", "ask", "x"); err == nil || !strings.Contains(err.Error(), "--owner") {
		t.Fatalf("person with no owner: %v", err)
	}
	t.Setenv("TREBI_RUN_TOKEN", "tok")
	if _, err := runCLI(t, s.client(), "question", "ask", "x", "--to", "Fritz"); err != nil || len(s.body) != 2 || s.body["to"] != "Fritz" {
		t.Fatalf("the assistant with no owner: %v %v", err, s.body)
	}
}
