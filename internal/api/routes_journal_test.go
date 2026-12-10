package api_test

import (
	"net/http"
	"testing"
)

// TestNoteRoutes covers POST and DELETE /v1/notes: a run notes for its own
// job with the audience of its viewer, a person names the owner, and a
// delete reaches only a note that the caller reads.
func TestNoteRoutes(t *testing.T) {
	a := newAudienceFixture(t)
	st, base := a.e.st, a.e.base
	note := func(tok string, body map[string]any) (int, map[string]any) {
		t.Helper()
		return doScoped(t, http.MethodPost, base+"/v1/notes", tok, body)
	}
	audienceOf := func(id string) string {
		t.Helper()
		var aud string
		if err := st.DB().QueryRow(`SELECT audience_id FROM journal WHERE id = ?`, id).Scan(&aud); err != nil {
			t.Fatal(err)
		}
		return aud
	}

	// A run note: owner, run, and conversation from the run; the viewer audience.
	code, n := note(a.emma, map[string]any{"text": "Booked the dentist.", "kind": "booked"})
	if code != http.StatusCreated {
		t.Fatalf("run note %d %v", code, n)
	}
	emmaNote, _ := n["id"].(string)
	if n["owner_id"] != indexedJobID(t, st, a.ws, "asker/digest") || n["run_id"] != a.emmaRun || n["conversation_id"] != "cdm" || n["kind"] != "booked" {
		t.Fatalf("run note = %v", n)
	}
	if got := audienceOf(emmaNote); got != a.emmaAud {
		t.Fatalf("run note audience = %q, want %q", got, a.emmaAud)
	}
	if code, m := note(a.emma, map[string]any{"text": "x", "owner": "loose"}); code != http.StatusBadRequest {
		t.Fatalf("run note with owner %d %v", code, m)
	}
	if code, m := note(a.emma, map[string]any{"text": "x", "kind": "message"}); code != http.StatusBadRequest {
		t.Fatalf("message kind %d %v", code, m)
	}

	// A person names the owner; private makes it an admins note.
	if code, m := note("", map[string]any{"text": "x", "workspace": a.ws}); code != http.StatusBadRequest {
		t.Fatalf("person note with no owner %d %v", code, m)
	}
	code, n = note("", map[string]any{"text": "Moved deploys to Friday.", "kind": "decided", "owner": "asker", "workspace": a.ws})
	if code != http.StatusCreated || n["owner_id"] != indexedJobID(t, st, a.ws, "asker") {
		t.Fatalf("person note %d %v", code, n)
	}
	household := audienceOf(n["id"].(string))
	code, n = note("", map[string]any{"text": "Salary talk.", "owner": "asker", "workspace": a.ws, "private": true})
	if code != http.StatusCreated {
		t.Fatalf("private note %d %v", code, n)
	}
	if private := audienceOf(n["id"].(string)); private == "" || private == household {
		t.Fatalf("private audience %q, household %q", private, household)
	}

	// Delete: another family and another viewer get 404; a message row is not a note.
	if code, m := doScoped(t, http.MethodDelete, base+"/v1/notes/"+emmaNote, a.fritz, nil); code != http.StatusNotFound {
		t.Fatalf("delete from another family %d %v", code, m)
	}
	if code, m := doScoped(t, http.MethodDelete, base+"/v1/notes/"+emmaNote, a.larco, nil); code != http.StatusNotFound {
		t.Fatalf("delete from another viewer %d %v", code, m)
	}
	execAll(t, st, `INSERT INTO journal (id, workspace_id, family_id, owner_id, kind, dir, run_id, conversation_id, instance, room, person, audience_id, ref, text, at)
		VALUES ('jr_msg', '`+a.ws+`', '', '', 'message', 'in', '', '', '', '', '', '', '', 'hello', '2026-12-01T00:00:00Z')`)
	if code, m := doScoped(t, http.MethodDelete, base+"/v1/notes/jr_msg", "", nil); code != http.StatusNotFound {
		t.Fatalf("delete of a message row %d %v", code, m)
	}
	if code, m := doScoped(t, http.MethodDelete, base+"/v1/notes/"+emmaNote, a.emma, nil); code != http.StatusOK {
		t.Fatalf("own delete %d %v", code, m)
	}
	var left int
	if err := st.DB().QueryRow(`SELECT COUNT(*) FROM journal WHERE id = ?`, emmaNote).Scan(&left); err != nil || left != 0 {
		t.Fatalf("note left: %d %v", left, err)
	}
}

// TestScopeGateAllowsNotes proves that a run token reaches the note routes.
func TestScopeGateAllowsNotes(t *testing.T) {
	a := newAudienceFixture(t)
	code, n := doScoped(t, http.MethodPost, a.e.base+"/v1/notes", a.larco, map[string]any{"text": "Woke and checked the feed.", "kind": "done"})
	if code != http.StatusCreated {
		t.Fatalf("agent run note %d %v", code, n)
	}
	id, _ := n["id"].(string)
	if code, m := doScoped(t, http.MethodDelete, a.e.base+"/v1/notes/"+id, a.larco, nil); code != http.StatusOK {
		t.Fatalf("agent run delete %d %v", code, m)
	}
	// The Log route is gone, so the gate does not pass it either.
	if code, m := doScoped(t, http.MethodPost, a.e.base+"/v1/workspaces/"+a.ws+"/agents/asker/memory/log", a.larco, map[string]any{"text": "x"}); code == http.StatusCreated {
		t.Fatalf("memory log post %d %v", code, m)
	}
}
