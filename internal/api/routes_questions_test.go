package api_test

import (
	"bytes"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"testing"
	"time"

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

// TestQuestionToAnotherChat: a person that an ask names reads and answers the
// question in the own chat, and reads nothing more of the chat that asked.
func TestQuestionToAnotherChat(t *testing.T) {
	a := newAudienceFixture(t)
	rig := &personRig{Server: a.e.api}
	run := func(id string) *tools.Actor {
		return &tools.Actor{Kind: "agent", RunID: id, Job: "asker", WorkspaceID: a.ws}
	}
	a.token(t, "run-fritz-asker", "agent", "asker")
	execAll(t, a.e.st, `UPDATE runs SET conversation_id = 'cfdm', audience_id = 'aud_fdm', viewer_id = 'aud_fdm' WHERE id = 'run-fritz-asker'`)
	for _, tc := range []struct {
		name  string
		asker *tools.Actor
		owner string
		conv  string
	}{
		{"the chat of Emma", run(a.emmaRun), "asker/digest", "cdm"},
		{"the assistant", &tools.Actor{Kind: "assistant", Conversation: "cui", WorkspaceID: a.ws}, "assistant", "cui"},
	} {
		code, m := rig.as(t, tc.asker, http.MethodPost, "/v1/questions", map[string]any{"text": "Theater on Friday?", "to": "fritz"})
		if code != http.StatusCreated || m["to"] != "Fritz" || m["owner"] != tc.owner || m["conversation_id"] != tc.conv {
			t.Fatalf("%s: ask: %d %v", tc.name, code, m)
		}
		if tc.owner == "assistant" {
			continue // the agent of Fritz is of another family
		}
		q := "/v1/questions/" + m["id"].(string)
		if code, m := rig.as(t, run(a.larcoRun), http.MethodGet, q, nil); code != http.StatusNotFound {
			t.Errorf("%s: a third person reads it: %d %v", tc.name, code, m)
		}
		if code, m := rig.as(t, run("run-fritz-asker"), http.MethodGet, "/v1/conversations/cdm/messages", nil); code != http.StatusNotFound {
			t.Errorf("%s: Fritz reads the chat: %d %v", tc.name, code, m)
		}
		if code, m := rig.as(t, run("run-fritz-asker"), http.MethodPost, q+"/answer", map[string]any{"text": "Yes"}); code != http.StatusOK {
			t.Errorf("%s: Fritz answers: %d %v", tc.name, code, m)
		}
		if code, m := rig.as(t, run(a.emmaRun), http.MethodGet, q, nil); code != http.StatusOK || m["answer"] != "Yes" {
			t.Errorf("%s: the asker reads the answer: %d %v", tc.name, code, m)
		}
		var in string
		if err := a.e.st.DB().QueryRow(`SELECT json_extract(attrs_json, '$.answered_in') FROM event_log WHERE topic = 'question.updated' ORDER BY seq DESC LIMIT 1`).Scan(&in); err != nil || in != "cfdm" {
			t.Errorf("%s: answered_in %q, %v", tc.name, in, err)
		}
	}
}

// TestQuestionAnswerByMobilePerson: a phone answers as its person. A linked
// machine and a person at the UI answer as the admins.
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
