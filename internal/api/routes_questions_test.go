package api_test

import (
	"bytes"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"testing"
	"time"

	"github.com/trebi-ai/trebi/internal/store"
	"github.com/trebi-ai/trebi/internal/tools"
)

func TestQuestionRoutes(t *testing.T) {
	a := newAudienceFixture(t)
	q := a.e.base + "/v1/questions"

	// A job asks in Larco Finance with via and room.
	code, m := doScoped(t, http.MethodPost, q, a.emma, map[string]any{
		"text": "What was the $276 for?", "subject": "pierre", "via": "chat", "room": "lf", "message": "wa1",
	})
	if code != http.StatusCreated || m["owner"] != "asker/digest" || m["run_id"] != a.emmaRun || m["status"] != "open" {
		t.Fatalf("ask: %d %v", code, m)
	}
	id, _ := m["id"].(string)
	var inst, aud string
	if err := a.e.st.DB().QueryRow(`SELECT instance, audience_id FROM questions WHERE id = ?`, id).Scan(&inst, &aud); err != nil || inst != a.inst || aud != a.larcoAud {
		t.Fatalf("stored place %q %q %v", inst, aud, err)
	}
	if m["to"] != "Fritz or Larco" {
		t.Fatalf("to %v", m["to"])
	}
	if code, m := doScoped(t, http.MethodPost, q, a.emma, map[string]any{"text": "x", "via": "nope", "room": "lf"}); code != http.StatusBadRequest {
		t.Fatalf("unknown slug: %d %v", code, m)
	}
	if code, m := doScoped(t, http.MethodPost, q, a.emma, map[string]any{"text": "x", "owner": "asker", "via": "chat", "room": "lf"}); code != http.StatusBadRequest {
		t.Fatalf("owner from a run: %d %v", code, m)
	}
	cron := a.token(t, "run-cron", "job", "asker/digest")
	if code, m := doScoped(t, http.MethodPost, q, cron, map[string]any{"text": "x"}); code != http.StatusBadRequest {
		t.Fatalf("no chat: %d %v", code, m)
	}

	// The same subject again is a conflict.
	code, m = doScoped(t, http.MethodPost, q, a.larco, map[string]any{"text": "again", "subject": "pierre"})
	details := errDetails(m)
	if code != http.StatusConflict || details["reason"] != "asked" || existingID(details) != id {
		t.Fatalf("second ask: %d %v", code, m)
	}

	// The agent of the job answers; another agent does not read it.
	if code, m := doScoped(t, http.MethodPost, q+"/"+id+"/answer", a.fritz, map[string]any{"text": "Rent"}); code != http.StatusNotFound {
		t.Fatalf("other agent answers: %d %v", code, m)
	}
	code, m = doScoped(t, http.MethodPost, q+"/"+id+"/answer", a.larco, map[string]any{"text": "Rent", "by": "Larco"})
	if code != http.StatusOK || m["status"] != "answered" || m["answer"] != "Rent" || m["answered_by"] != "Larco" {
		t.Fatalf("answer: %d %v", code, m)
	}
	code, m = doScoped(t, http.MethodPost, q+"/"+id+"/answer", a.larco, map[string]any{"text": "Food"})
	if details := errDetails(m); code != http.StatusConflict || details["reason"] != "closed" || existingID(details) != id {
		t.Fatalf("second answer: %d %v", code, m)
	}

	// A subject answered 10 days ago is a conflict with the answer.
	execAll(t, a.e.st, `UPDATE questions SET closed_at = '`+questionTime(time.Now().Add(-240*time.Hour))+`' WHERE id = '`+id+`'`)
	code, m = doScoped(t, http.MethodPost, q, a.larco, map[string]any{"text": "again", "subject": "pierre"})
	if details := errDetails(m); code != http.StatusConflict || details["reason"] != "answered" {
		t.Fatalf("answered ask: %d %v", code, m)
	}

	// Only the old open question with no reply is due.
	_, old := doScoped(t, http.MethodPost, q, a.larco, map[string]any{"text": "old one"})
	_, fresh := doScoped(t, http.MethodPost, q, a.larco, map[string]any{"text": "new one"})
	execAll(t, a.e.st, `UPDATE questions SET asked_at = '`+questionTime(time.Now().Add(-7*time.Hour))+`' WHERE id = '`+old["id"].(string)+`'`)
	ids := a.listIDs(t, a.larco, "/v1/questions?due=1&age=6h")
	if len(ids) != 1 || ids[0] != old["id"] {
		t.Fatalf("due %v, want %v (not %v)", ids, old["id"], fresh["id"])
	}

	// A person closes with no family check.
	code, m = doScoped(t, http.MethodPost, q+"/"+fresh["id"].(string)+"/close?workspace="+a.ws, "", map[string]any{"reason": "done"})
	if code != http.StatusOK || m["status"] != "closed" || m["close_reason"] != "done" {
		t.Fatalf("person close: %d %v", code, m)
	}
	code, m = a.get(t, "", "/v1/questions/"+id+"?workspace="+a.ws)
	if code != http.StatusOK || m["place_name"] == "" {
		t.Fatalf("person show: %d %v", code, m)
	}
}

// TestDec2NoReminderAfterAnswer: a job asks in Larco Finance, the agent
// answers it there, and the next reminder run of the job finds nothing due.
func TestDec2NoReminderAfterAnswer(t *testing.T) {
	a := newAudienceFixture(t)
	// The room now has each person of the household, so a run with no chat
	// reads its questions.
	execAll(t, a.e.st, `INSERT INTO audiences (id, instance, room, members, created_at) VALUES ('aud_hh', '`+a.inst+`', 'lf', 'household', 'u')`)
	cron := a.token(t, "run-cron", "job", "asker/digest")
	code, m := doScoped(t, http.MethodPost, a.e.base+"/v1/questions", cron, map[string]any{
		"text": "$276 to PIERRE-YVES BRUNET: what for?", "subject": "pierre", "via": "chat", "room": "lf", "message": "wa1",
	})
	if code != http.StatusCreated {
		t.Fatalf("ask: %d %v", code, m)
	}
	id, _ := m["id"].(string)
	execAll(t, a.e.st, `UPDATE questions SET asked_at = '`+questionTime(time.Now().Add(-7*time.Hour))+`' WHERE id = '`+id+`'`)
	if ids := a.listIDs(t, cron, "/v1/questions?owner=self&due=1"); len(ids) != 1 {
		t.Fatalf("due before the answer: %v", ids)
	}
	if code, m := doScoped(t, http.MethodPost, a.e.base+"/v1/questions/"+id+"/answer", a.larco, map[string]any{"text": "Rent of December"}); code != http.StatusOK {
		t.Fatalf("answer: %d %v", code, m)
	}
	if ids := a.listIDs(t, cron, "/v1/questions?owner=self&due=1"); len(ids) != 0 {
		t.Fatalf("due after the answer: %v", ids)
	}
}

// TestQuestionAskUnknownPerson: a question names people of the workspace,
// and Trebi stores their canonical names. An unknown name gives 400, and
// the error lists the people.
func TestQuestionAskUnknownPerson(t *testing.T) {
	a := newAudienceFixture(t)
	q := a.e.base + "/v1/questions"
	for _, tc := range []struct{ name, to, want string }{
		{"a person with another case", "emma", "Emma"},
		{"the people of the chat", "FRITZ or larco", "Fritz or Larco"},
	} {
		code, m := doScoped(t, http.MethodPost, q, a.emma, map[string]any{"text": "What was the $276 for?", "to": tc.to, "via": "chat", "room": "lf"})
		if code != http.StatusCreated || m["to"] != tc.want {
			t.Fatalf("%s: %d %v", tc.name, code, m)
		}
	}
	code, m := doScoped(t, http.MethodPost, q, a.emma, map[string]any{"text": "What was the $276 for?", "to": "the boss", "via": "chat", "room": "lf"})
	if code != http.StatusBadRequest || errCode(m) != "validation" || errMessage(m) != `question invalid: to: no person "the boss" in this workspace; people: Emma, Fritz, Larco` {
		t.Fatalf("an unknown person: %d %v", code, m)
	}
	var n int
	if err := a.e.st.DB().QueryRow(`SELECT COUNT(*) FROM questions`).Scan(&n); err != nil || n != 2 {
		t.Fatalf("%d questions (err %v), want 2: a refused ask writes none", n, err)
	}
}

// TestQuestionAnswerByMobilePerson: a phone answers as its person. A phone
// with no person, a linked machine, and a person at the UI answer as the
// admins.
func TestQuestionAnswerByMobilePerson(t *testing.T) {
	a := newAudienceFixture(t)
	q := a.e.base + "/v1/questions"
	as := func(actor *tools.Actor, path string) (int, map[string]any) {
		t.Helper()
		raw, err := json.Marshal(map[string]any{"text": "Rent"})
		if err != nil {
			t.Fatal(err)
		}
		req := httptest.NewRequest(http.MethodPost, path, bytes.NewReader(raw))
		if actor != nil {
			req = req.WithContext(tools.WithActor(req.Context(), *actor))
		}
		rec := httptest.NewRecorder()
		a.e.api.Root().ServeHTTP(rec, req)
		var m map[string]any
		_ = json.Unmarshal(rec.Body.Bytes(), &m)
		return rec.Code, m
	}
	for _, tc := range []struct {
		name  string
		actor *tools.Actor
		want  string
	}{
		{"the phone of Fritz answers as Fritz", phoneOf("Fritz"), "Fritz"},
		{"a phone with no person answers as the admins", &tools.Actor{Kind: tools.ActorMobile, Name: "mobile:old phone", Scopes: []string{"full"}}, "admins"},
		{"a linked machine answers as the admins", linkedMachine(), "admins"},
		{"a person at the UI answers as the admins", nil, "admins"},
	} {
		code, m := doScoped(t, http.MethodPost, q, a.emma, map[string]any{"text": "What was the $276 for?", "to": "fritz", "via": "chat", "room": "lf"})
		if code != http.StatusCreated {
			t.Fatalf("%s: ask: %d %v", tc.name, code, m)
		}
		code, m = as(tc.actor, q+"/"+m["id"].(string)+"/answer")
		if code != http.StatusOK || m["status"] != "answered" || m["answered_by"] != tc.want {
			t.Fatalf("%s: %d %v, want answered_by %q", tc.name, code, m, tc.want)
		}
	}
}

// existingID returns the id of details.existing.
func existingID(details map[string]any) string {
	e, _ := details["existing"].(map[string]any)
	id, _ := e["id"].(string)
	return id
}

// questionTime is the stored time format of the questions table.
func questionTime(t time.Time) string { return t.UTC().Format("2006-01-02T15:04:05.000000000Z") }

// TestQuestionAskUrgentDue: the ask takes urgent and due. A due length
// counts from now, and a due time is RFC 3339. A bad due gives 400 with
// the field due.
func TestQuestionAskUrgentDue(t *testing.T) {
	a := newAudienceFixture(t)
	q := a.e.base + "/v1/questions"
	// The attr of the event has no part of a second.
	before := time.Now().Truncate(time.Second)
	ask := func(body map[string]any) (int, map[string]any) {
		t.Helper()
		body["text"], body["via"], body["room"] = "Pay the invoice?", "chat", "lf"
		return doScoped(t, http.MethodPost, q, a.emma, body)
	}
	code, m := ask(map[string]any{"urgent": true, "due": "2h"})
	if code != http.StatusCreated {
		t.Fatalf("ask: %d %v", code, m)
	}
	attrs := questionAttrs(t, a, m["id"].(string))
	want, _ := time.ParseDuration("2h")
	if due, err := time.Parse(time.RFC3339, attrs["due"]); err != nil || due.Before(before.Add(want)) || due.After(time.Now().Add(want)) {
		t.Fatalf("due %q (err %v), want now plus 2h", attrs["due"], err)
	}
	if attrs["urgent"] != "1" {
		t.Fatalf("urgent %q, want 1", attrs["urgent"])
	}
	code, m = ask(map[string]any{"due": "2026-12-24T18:00:00Z"})
	if code != http.StatusCreated {
		t.Fatalf("ask with a time: %d %v", code, m)
	}
	if attrs := questionAttrs(t, a, m["id"].(string)); attrs["due"] != "2026-12-24T18:00:00Z" || attrs["urgent"] != "" {
		t.Fatalf("attrs %v, want the time and no urgent", attrs)
	}
	for _, due := range []string{"soon", "2020-01-01T00:00:00Z"} {
		if code, m := ask(map[string]any{"due": due}); code != http.StatusBadRequest || errDetails(m)["field"] != "due" {
			t.Fatalf("due %q: %d %v, want 400 with the field due", due, code, m)
		}
	}
}

// questionAttrs reads the attrs of the question.created frame of a question.
func questionAttrs(t *testing.T, a audienceFixture, id string) map[string]string {
	t.Helper()
	frames, err := a.e.st.ListBusWith(t.Context(), store.ListBusOpts{Topics: []string{"question.created"}, Limit: 100})
	if err != nil {
		t.Fatal(err)
	}
	for _, ev := range frames {
		if ev.ID == id {
			attrs := map[string]string{}
			if err := json.Unmarshal(ev.Attrs, &attrs); err != nil {
				t.Fatal(err)
			}
			return attrs
		}
	}
	t.Fatalf("no question.created frame for %s", id)
	return nil
}
