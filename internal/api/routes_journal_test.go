package api_test

import (
	"context"
	"net/http"
	"slices"
	"testing"
	"time"

	"github.com/trebi-ai/trebi/internal/audience"
	"github.com/trebi-ai/trebi/internal/conversations"
	"github.com/trebi-ai/trebi/internal/journal"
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

// TestRecallRoutes covers GET /v1/journal and GET /v1/journal/{id}: a run
// reads only its family under the audience rule, a person reads all, and a
// list with no q pages newest first.
func TestRecallRoutes(t *testing.T) {
	a := newAudienceFixture(t)
	st, base := a.e.st, a.e.base
	jr := journal.New(st)
	asker, digest, loose := indexedJobID(t, st, a.ws, "asker"), indexedJobID(t, st, a.ws, "asker/digest"), indexedJobID(t, st, a.ws, "loose")
	add := func(e journal.Entry) string {
		t.Helper()
		e.WorkspaceID = a.ws
		id, err := jr.Append(context.Background(), e)
		if err != nil {
			t.Fatal(err)
		}
		return id
	}
	emmaRow := add(journal.Entry{OwnerID: asker, Kind: journal.KindMessage, Dir: journal.DirIn, ConversationID: "cdm", Place: audience.Place{Instance: a.inst, Room: "22@lid"}, Text: "pharmacy order for Emma"})
	groupRow := add(journal.Entry{OwnerID: asker, Kind: journal.KindMessage, Dir: journal.DirIn, ConversationID: "clf", Place: audience.Place{Instance: a.inst, Room: "lf"}, Text: "pharmacy receipt"})
	otherFamily := add(journal.Entry{OwnerID: loose, Kind: journal.KindNote, Text: "pharmacy of loose"})
	record := add(journal.Entry{OwnerID: digest, Kind: journal.KindArtifact, AudienceID: journal.Record, Ref: "art_1@1", Text: "pharmacy list"})

	code, m := doScoped(t, http.MethodGet, base+"/v1/journal?q=pharmacy", a.larco, nil)
	if got := hitIDs(m); code != http.StatusOK || len(got) != 2 || !slices.Contains(got, groupRow) || !slices.Contains(got, record) {
		t.Fatalf("run recall %d %v", code, m)
	}
	if code, m := doScoped(t, http.MethodGet, base+"/v1/journal/"+emmaRow, a.larco, nil); code != http.StatusNotFound {
		t.Fatalf("hidden row %d %v", code, m)
	}
	if code, m := doScoped(t, http.MethodGet, base+"/v1/journal/"+groupRow, a.larco, nil); code != http.StatusOK || m["entry"] == nil {
		t.Fatalf("own row %d %v", code, m)
	}
	if code, m := doScoped(t, http.MethodGet, base+"/v1/journal?q=pharmacy&owner=loose", a.larco, nil); code != http.StatusBadRequest {
		t.Fatalf("run with owner %d %v", code, m)
	}

	code, m = doScoped(t, http.MethodGet, base+"/v1/journal?q=pharmacy", "", nil)
	if got := hitIDs(m); code != http.StatusOK || len(got) != 4 {
		t.Fatalf("person recall %d %v", code, m)
	}
	code, m = doScoped(t, http.MethodGet, base+"/v1/journal?q=pharmacy&owner=loose&workspace="+a.ws, "", nil)
	if got := hitIDs(m); code != http.StatusOK || !slices.Equal(got, []string{otherFamily}) {
		t.Fatalf("person recall of one family %d %v", code, m)
	}

	code, m = doScoped(t, http.MethodGet, base+"/v1/journal?limit=2", "", nil)
	next, _ := m["next_cursor"].(string)
	if got := hitIDs(m); code != http.StatusOK || !slices.Equal(got, []string{record, otherFamily}) || next != otherFamily {
		t.Fatalf("list page 1 %d %v", code, m)
	}
	code, m = doScoped(t, http.MethodGet, base+"/v1/journal?limit=2&cursor="+next, "", nil)
	if got := hitIDs(m); code != http.StatusOK || !slices.Equal(got, []string{groupRow, emmaRow}) {
		t.Fatalf("list page 2 %d %v", code, m)
	}
	for _, q := range []string{"since=soon", "kind=nope", "limit=x", "cursor=jr_nope", "q=the+a"} {
		if code, m := doScoped(t, http.MethodGet, base+"/v1/journal?"+q, "", nil); code != http.StatusBadRequest {
			t.Errorf("%s: %d %v", q, code, m)
		}
	}
}

// TestJournalJobFilterAndNames narrows a family to one job and one chat, and
// names the owner, the person, and the chat of each row.
func TestJournalJobFilterAndNames(t *testing.T) {
	a := newAudienceFixture(t)
	st, base := a.e.st, a.e.base
	jr := journal.New(st)
	asker, digest := indexedJobID(t, st, a.ws, "asker"), indexedJobID(t, st, a.ws, "asker/digest")
	add := func(e journal.Entry) string {
		t.Helper()
		e.WorkspaceID = a.ws
		id, err := jr.Append(context.Background(), e)
		if err != nil {
			t.Fatal(err)
		}
		return id
	}
	groupRow := add(journal.Entry{OwnerID: asker, Kind: journal.KindMessage, Dir: journal.DirIn, ConversationID: "clf", Place: audience.Place{Instance: a.inst, Room: "lf"},
		Person: a.inst + ":33@lid", AudienceID: a.larcoAud, Text: "transfer receipt"})
	jobRow := add(journal.Entry{OwnerID: digest, Kind: journal.KindDone, Text: "transfer digest sent"})

	ws := "&workspace=" + a.ws
	code, m := doScoped(t, http.MethodGet, base+"/v1/journal?owner=asker&job=asker/digest"+ws, "", nil)
	if got := hitIDs(m); code != http.StatusOK || !slices.Equal(got, []string{jobRow}) {
		t.Fatalf("job filter %d %v", code, m)
	}
	code, m = doScoped(t, http.MethodGet, base+"/v1/journal?room=chat/lf"+ws, "", nil)
	if got := hitIDs(m); code != http.StatusOK || !slices.Equal(got, []string{groupRow}) {
		t.Fatalf("room filter %d %v", code, m)
	}
	row := m["results"].([]any)[0].(map[string]any)
	if row["owner"] != "asker" || row["person_name"] != "Larco" || row["place_name"] == "" || row["private"] != true {
		t.Fatalf("entry names %v", row)
	}
	code, m = doScoped(t, http.MethodGet, base+"/v1/journal?q=transfer"+ws, "", nil)
	if code != http.StatusOK || len(hitIDs(m)) != 2 {
		t.Fatalf("recall %d %v", code, m)
	}
	for _, raw := range m["results"].([]any) {
		h := raw.(map[string]any)
		want := map[string]any{"owner": "asker/digest", "private": false}
		if h["id"] == groupRow {
			want = map[string]any{"owner": "asker", "private": true, "person_name": "Larco"}
		}
		for k, v := range want {
			if h[k] != v {
				t.Fatalf("hit %s: %s = %v, want %v (%v)", h["id"], k, h[k], v, h)
			}
		}
	}
}

// TestDec8SerraVerde is the case of the brief: a job run finds the train in
// the trip artifact save, and not in the private artifact chat.
func TestDec8SerraVerde(t *testing.T) {
	a := newAudienceFixture(t)
	st, base := a.e.st, a.e.base
	jr := journal.New(st)
	asker := indexedJobID(t, st, a.ws, "asker")
	ctx := context.Background()
	chat, err := jr.Append(ctx, journal.Entry{WorkspaceID: a.ws, OwnerID: asker, Kind: journal.KindMessage, Dir: journal.DirIn, ConversationID: "cui",
		Place: audience.UIPlace("cui"), Person: "admins", Text: "The Serra Verde train is booked for Dec 29.", At: time.Date(2026, 12, 8, 22, 5, 0, 0, time.UTC)})
	if err != nil {
		t.Fatal(err)
	}
	save, err := jr.Append(ctx, journal.Entry{WorkspaceID: a.ws, OwnerID: asker, Kind: journal.KindArtifact, AudienceID: journal.Record, Ref: "art_trip@10",
		Text: "Trip plan (trip, v10, markdown)\n# Trip\n- Dec 29: Serra Verde train, Curitiba to Morretes, booked."})
	if err != nil {
		t.Fatal(err)
	}
	transfer := a.token(t, "run-transfer", "job", "asker/digest") // no room: the household viewer
	code, m := doScoped(t, http.MethodGet, base+"/v1/journal?q=serra+verde", transfer, nil)
	got := hitIDs(m)
	if code != http.StatusOK || len(got) == 0 || got[0] != save || slices.Contains(got, chat) {
		t.Fatalf("recall %d %v", code, m)
	}
}

// hitIDs returns the ids of the results of a journal reply.
func hitIDs(m map[string]any) []string {
	out := []string{}
	list, _ := m["results"].([]any)
	for _, x := range list {
		row, _ := x.(map[string]any)
		id, _ := row["id"].(string)
		out = append(out, id)
	}
	return out
}

// TestRecallFromPersonChat: a run on the chat that a member started in the app
// finds the own channel talk of the member, and not a record of the admins.
func TestRecallFromPersonChat(t *testing.T) {
	a := newAudienceFixture(t)
	execAll(t, a.e.st,
		`INSERT INTO conversations (id, workspace_id, key, created_at, updated_at) VALUES
			('cown', '`+a.ws+`', '`+conversations.PersonKeyPrefix("Emma")+`1', 't', 't')`,
		`INSERT INTO audiences (id, instance, room, members, created_at) VALUES ('aud_adm', 'ui', 'cfdm', 'admins', 't')`,
		`UPDATE runs SET conversation_id = 'cown', viewer_id = '' WHERE id = 'run-emma'`)
	jr := journal.New(a.e.st)
	asker := indexedJobID(t, a.e.st, a.ws, "asker")
	add := func(e journal.Entry) string {
		t.Helper()
		e.WorkspaceID, e.OwnerID, e.Kind, e.Dir = a.ws, asker, journal.KindMessage, journal.DirIn
		id, err := jr.Append(t.Context(), e)
		if err != nil {
			t.Fatal(err)
		}
		return id
	}
	own := add(journal.Entry{ConversationID: "cdm", Place: audience.Place{Instance: a.inst, Room: "22@lid"}, Text: "pharmacy order"})
	add(journal.Entry{ConversationID: "cfdm", Place: audience.UIPlace("cfdm"), AudienceID: "aud_adm", Text: "pharmacy budget"})
	code, m := doScoped(t, http.MethodGet, a.e.base+"/v1/journal?q=pharmacy", a.emma, nil)
	if got := hitIDs(m); code != http.StatusOK || !slices.Equal(got, []string{own}) {
		t.Fatalf("recall %d %v", code, m)
	}
}
