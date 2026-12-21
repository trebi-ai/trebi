package api_test

import (
	"bytes"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/trebi-ai/trebi/internal/alerts"
	"github.com/trebi-ai/trebi/internal/api"
	"github.com/trebi-ai/trebi/internal/home"
	"github.com/trebi-ai/trebi/internal/notify"
	"github.com/trebi-ai/trebi/internal/store"
	"github.com/trebi-ai/trebi/internal/tools"
)

func TestInboxApplyValidation(t *testing.T) {
	s, base := startTestServer(t)
	id, err := s.Alerts().Raise(t.Context(), alerts.RaiseOpts{Kind: alerts.KindUsageWarning, Subject: "u/1", Title: "usage"})
	if err != nil {
		t.Fatal(err)
	}
	many := make([]string, alerts.MaxApplyIDs+1)
	for i := range many {
		many[i] = fmt.Sprintf("id%d", i)
	}
	tests := []struct {
		name string
		body any
		code int
		err  string
	}{
		{"neither ids nor filter", map[string]any{"op": "read"}, 400, "validation"},
		{"ids and filter", map[string]any{"op": "read", "ids": []string{id}, "filter": map[string]any{}}, 400, "validation"},
		{"too many ids", map[string]any{"op": "read", "ids": many}, 400, "validation"},
		{"unknown op", map[string]any{"op": "resolve", "ids": []string{id}}, 400, "validation"},
		{"bad filter view", map[string]any{"op": "read", "filter": map[string]any{"view": "all"}}, 400, "validation"},
		{"malformed body", "not an object", 400, "validation"},
		{"unknown id", map[string]any{"op": "read", "ids": []string{"01MISSING"}}, 404, "not_found"},
	}
	for _, tt := range tests {
		code, body, _ := doJSON(t, "POST", base+"/v1/inbox/apply", tt.body)
		if code != tt.code || errCode(body) != tt.err {
			t.Fatalf("%s: %d %v", tt.name, code, body)
		}
	}
	code, body, _ := doJSON(t, "POST", base+"/v1/inbox/apply", map[string]any{"op": "read", "ids": []string{id}})
	if updated, _ := body["updated"].([]any); code != 200 || len(updated) != 1 || updated[0] != id {
		t.Fatalf("read: %d %v", code, body)
	}
	_, item, _ := doJSON(t, "GET", base+"/v1/inbox/"+id, nil)
	if item["read"] != true || item["done"] != false || item["needs_action"] != false {
		t.Fatalf("item %v", item)
	}
	if _, ok := item["status"]; ok {
		t.Fatalf("item still has status: %v", item)
	}
	for _, q := range []string{"view=all", "kind=spam"} {
		if code, body, _ := doJSON(t, "GET", base+"/v1/inbox?"+q, nil); code != 400 || errCode(body) != "validation" {
			t.Fatalf("GET ?%s: %d %v", q, code, body)
		}
	}
}

func TestInboxApplyConfirm(t *testing.T) {
	s, base := startTestServer(t)
	ctx := t.Context()
	approval, err := s.Alerts().Raise(ctx, alerts.RaiseOpts{Kind: alerts.KindWaiting, Subject: "run/r1", RunID: "r1", Title: "Agent waiting"})
	if err != nil {
		t.Fatal(err)
	}
	usage, err := s.Alerts().Raise(ctx, alerts.RaiseOpts{Kind: alerts.KindUsageWarning, Subject: "u/1", Title: "usage"})
	if err != nil {
		t.Fatal(err)
	}
	req := map[string]any{"op": "archive", "ids": []string{approval, usage}}
	code, body, _ := doJSON(t, "POST", base+"/v1/inbox/apply", req)
	if code != 400 || errCode(body) != "validation" {
		t.Fatalf("unconfirmed: %d %v", code, body)
	}
	e, _ := body["error"].(map[string]any)
	if msg, _ := e["message"].(string); msg != "1 item still waits for your answer. Archive it anyway?" {
		t.Fatalf("message %q", msg)
	}
	d := errDetails(body)
	pending, _ := d["pending"].([]any)
	if d["confirm_required"] != true || d["count"] != float64(1) || len(pending) != 1 {
		t.Fatalf("details %v", d)
	}
	if p, _ := pending[0].(map[string]any); p["id"] != approval || p["kind"] != "approval" || p["alert_kind"] != "waiting" || p["run_id"] != "r1" {
		t.Fatalf("pending %v", pending[0])
	}
	if _, page, _ := doJSON(t, "GET", base+"/v1/inbox", nil); len(page["items"].([]any)) != 2 {
		t.Fatalf("unconfirmed archive changed rows: %v", page)
	}

	req["confirm"] = true
	code, body, _ = doJSON(t, "POST", base+"/v1/inbox/apply", req)
	if updated, _ := body["updated"].([]any); code != 200 || len(updated) != 2 {
		t.Fatalf("confirmed: %d %v", code, body)
	}
	_, page, _ := doJSON(t, "GET", base+"/v1/inbox?view=done", nil)
	counts, _ := page["counts"].(map[string]any)
	if len(page["items"].([]any)) != 2 || counts["done"] != float64(2) || counts["inbox"] != float64(0) {
		t.Fatalf("done page %v", page)
	}
	unread, _ := counts["unread"].(map[string]any)
	if len(unread) != 6 || unread["approval"] != float64(0) {
		t.Fatalf("unread counts %v", unread)
	}
}

func TestDoctorFixByFinding(t *testing.T) {
	s, base := startTestServer(t)
	svc := s.Alerts()
	findings := []alerts.DoctorFinding{
		{ID: "harness-claude", Severity: "warn", Code: "harness_home_missing", Message: "no home", Fix: alerts.FixHarnessHome, Harness: "claude"},
		{ID: "harness-update-failed-claude", Severity: "warn", Code: "harness_update_failed", Message: "update failed"},
		{ID: "harness-kept-old-claude", Severity: "info", Code: "harness_kept_old", Message: "kept old"},
		{ID: "harness-off-ws1-agent", Severity: "warn", Code: "harness_off", Message: "off"},
	}
	svc.SetDoctor(func() []alerts.DoctorFinding { return findings })
	svc.SyncDoctor(t.Context(), findings)
	_ = os.RemoveAll(home.HarnessDir("claude"))

	tests := []struct {
		id   string
		code int
	}{
		{"harness-claude", 200},
		{"harness-update-failed-claude", 409},
		{"harness-kept-old-claude", 409},
		{"harness-off-ws1-agent", 409},
		{"no-such-finding", 409},
	}
	for _, tt := range tests {
		code, body, _ := doJSON(t, "POST", base+"/v1/system/doctor/"+tt.id+"/fix", nil)
		if code != tt.code {
			t.Fatalf("%s: %d %v", tt.id, code, body)
		}
		if tt.code == 409 {
			e, _ := body["error"].(map[string]any)
			if errCode(body) != "conflict" || e["message"] != "This finding has no automatic fix" {
				t.Fatalf("%s: %v", tt.id, body)
			}
		}
	}
	if _, err := os.Stat(home.HarnessDir("claude")); err != nil {
		t.Fatalf("harness home not made: %v", err)
	}
	_, page, _ := doJSON(t, "GET", base+"/v1/inbox?kind=health", nil)
	open := map[string]bool{}
	for _, raw := range page["items"].([]any) {
		it, _ := raw.(map[string]any)
		open[strings.TrimPrefix(it["subject"].(string), "doctor/")] = true
	}
	if open["harness-claude"] {
		t.Fatal("fixed finding stays open")
	}
	for _, id := range []string{"harness-update-failed-claude", "harness-kept-old-claude", "harness-off-ws1-agent"} {
		if !open[id] {
			t.Fatalf("%s closed without a fix (open %v)", id, open)
		}
	}
	_, doc, _ := doJSON(t, "GET", base+"/v1/system/doctor", nil)
	for _, raw := range doc["findings"].([]any) {
		f, _ := raw.(map[string]any)
		if want := f["id"] == "harness-claude"; (f["fix"] == alerts.FixHarnessHome) != want {
			t.Fatalf("doctor fix field %v", f)
		}
	}
	if code, _, _ := doJSON(t, http.MethodGet, base+"/v1/system/overview", nil); code != 200 {
		t.Fatalf("overview %d", code)
	}
}

func TestOverviewInboxWorkspaceScope(t *testing.T) {
	s, base := startTestServer(t)
	for _, o := range []alerts.RaiseOpts{
		{Kind: alerts.KindUsageWarning, Subject: "u/a", Title: "a", WorkspaceID: "wsA"},
		{Kind: alerts.KindUsageWarning, Subject: "u/b", Title: "b", WorkspaceID: "wsB"},
		{Kind: alerts.KindUsageWarning, Subject: "u/g", Title: "global"},
	} {
		if _, err := s.Alerts().Raise(t.Context(), o); err != nil {
			t.Fatal(err)
		}
	}
	for path, want := range map[string]float64{
		"/v1/system/overview":               3,
		"/v1/system/overview?workspace=wsA": 2,
		"/v1/system/overview?workspace=wsC": 1,
	} {
		code, body, _ := doJSON(t, http.MethodGet, base+path, nil)
		inbox, _ := body["inbox"].(map[string]any)
		if code != 200 || inbox["unread"] != want {
			t.Fatalf("%s: %d %v, want unread %v", path, code, body["inbox"], want)
		}
	}
}

// personRig is a server with four items: a waiting run and a failure for
// the admin Fritz, a request for the member Emma, and a harness item with
// no workspace for the admins. The items get their people rows by hand: the
// test server has no people source.
type personRig struct {
	*api.Server
	base                      string
	st                        *store.Store
	waiting, failure, emmaReq string
	fritzReq, global          string
}

// as sends a request as the actor. A nil actor is a person at the UI.
func (r *personRig) as(t *testing.T, actor *tools.Actor, method, url string, body any) (int, map[string]any) {
	t.Helper()
	raw, err := json.Marshal(body)
	if err != nil {
		t.Fatal(err)
	}
	req := httptest.NewRequest(method, url, bytes.NewReader(raw))
	if actor != nil {
		req = req.WithContext(tools.WithActor(req.Context(), *actor))
	}
	rec := httptest.NewRecorder()
	r.Root().ServeHTTP(rec, req)
	var m map[string]any
	_ = json.Unmarshal(rec.Body.Bytes(), &m)
	return rec.Code, m
}

func TestInboxMobileActorSeesOwnItems(t *testing.T) {
	r := startPersonRig(t)
	for _, q := range []string{"", "?person=Fritz", "?person=emma&kind=request"} {
		code, page := r.as(t, phoneOf("emma"), http.MethodGet, r.base+"/v1/inbox"+q, nil)
		if code != http.StatusOK || !slices.Equal(titles(t, page), []string{"Send a reply?"}) {
			t.Fatalf("a phone of Emma with %q: %d %v", q, code, page)
		}
		// The counts of the page are the counts of the person.
		counts, _ := page["counts"].(map[string]any)
		unread, _ := counts["unread"].(map[string]any)
		if counts["inbox"] != float64(1) || counts["done"] != float64(0) || unread["request"] != float64(1) {
			t.Fatalf("counts of Emma %v", counts)
		}
	}
	code, page := r.as(t, phoneOf("FRITZ"), http.MethodGet, r.base+"/v1/inbox", nil)
	if want := []string{"Log in", "Approve the report?", "A run failed", "Agent waiting"}; code != http.StatusOK || !slices.Equal(titles(t, page), want) {
		t.Fatalf("a phone of Fritz: %d %v", code, titles(t, page))
	}
	// Each item carries its people on the wire.
	raw, _ := page["items"].([]any)
	first, _ := raw[0].(map[string]any)
	people, _ := first["people"].([]any)
	if len(people) != 1 {
		t.Fatalf("people of the item %v", first["people"])
	}
	if p, _ := people[0].(map[string]any); p["name"] != "Fritz" || p["role"] != "admin" {
		t.Fatalf("person %v", p)
	}
	if code, page := r.as(t, phoneOf("Leo"), http.MethodGet, r.base+"/v1/inbox", nil); code != http.StatusOK || len(titles(t, page)) != 0 {
		t.Fatalf("a phone of a person of no item: %d %v", code, page)
	}
}

func TestInboxGetOtherPersonIs404(t *testing.T) {
	r := startPersonRig(t)
	for _, id := range []string{r.waiting, r.failure, r.fritzReq, r.global} {
		if code, body := r.as(t, phoneOf("Emma"), http.MethodGet, r.base+"/v1/inbox/"+id, nil); code != http.StatusNotFound || errCode(body) != "not_found" {
			t.Fatalf("Emma reads %s: %d %v, want 404", id, code, body)
		}
	}
	code, item := r.as(t, phoneOf("Emma"), http.MethodGet, r.base+"/v1/inbox/"+r.emmaReq, nil)
	if code != http.StatusOK || item["title"] != "Send a reply?" {
		t.Fatalf("Emma reads her item: %d %v", code, item)
	}
	if people, _ := item["people"].([]any); len(people) != 1 {
		t.Fatalf("people %v", item["people"])
	}
	// A person at the UI reads each item.
	for _, id := range []string{r.waiting, r.emmaReq} {
		if code, item := r.as(t, nil, http.MethodGet, r.base+"/v1/inbox/"+id, nil); code != http.StatusOK || item["title"] == "" {
			t.Fatalf("the UI reads %s: %d %v", id, code, item)
		}
	}
}

func TestInboxMachineActorSeesAll(t *testing.T) {
	r := startPersonRig(t)
	all := []string{"Log in", "Approve the report?", "Send a reply?", "A run failed", "Agent waiting"}
	for _, actor := range []*tools.Actor{linkedMachine(), nil, {Kind: "assistant"}} {
		code, page := r.as(t, actor, http.MethodGet, r.base+"/v1/inbox", nil)
		if code != http.StatusOK || !slices.Equal(titles(t, page), all) {
			t.Fatalf("actor %+v: %d %v", actor, code, titles(t, page))
		}
		// An actor with no person keeps the query value.
		code, page = r.as(t, actor, http.MethodGet, r.base+"/v1/inbox?person=emma", nil)
		if code != http.StatusOK || !slices.Equal(titles(t, page), []string{"Send a reply?"}) {
			t.Fatalf("actor %+v with person=emma: %d %v", actor, code, titles(t, page))
		}
		if code, item := r.as(t, actor, http.MethodGet, r.base+"/v1/inbox/"+r.emmaReq, nil); code != http.StatusOK || item["title"] != "Send a reply?" {
			t.Fatalf("actor %+v reads the item of Emma: %d %v", actor, code, item)
		}
	}
}

func TestInboxCountsPhonePerson(t *testing.T) {
	r := startPersonRig(t)
	for _, tc := range []struct {
		name   string
		actor  *tools.Actor
		unread float64
		appr   float64
	}{
		{"a phone of a member counts only its items", phoneOf("emma"), 1, 0},
		{"a phone of an admin counts the items of the admins", phoneOf("Fritz"), 4, 1},
		{"a linked machine counts each item", linkedMachine(), 5, 1},
		{"a person at the UI counts each item", nil, 5, 1},
	} {
		code, body := r.as(t, tc.actor, http.MethodGet, r.base+"/v1/system/overview", nil)
		inbox, _ := body["inbox"].(map[string]any)
		if code != http.StatusOK || inbox["unread"] != tc.unread || inbox["approvals"] != tc.appr {
			t.Errorf("%s: %d %v, want unread %v and approvals %v", tc.name, code, body["inbox"], tc.unread, tc.appr)
		}
	}
}

func TestInboxApplyPhoneOtherPerson(t *testing.T) {
	r := startPersonRig(t)
	emma := phoneOf("Emma")
	isRead := func(id string) bool {
		t.Helper()
		item, err := r.Alerts().Get(t.Context(), id)
		if err != nil {
			t.Fatal(err)
		}
		return item.Read
	}
	// An id of another person is not there for this person.
	for _, ids := range [][]string{{r.fritzReq}, {r.emmaReq, r.failure}} {
		if code, body := r.as(t, emma, http.MethodPost, r.base+"/v1/inbox/apply", map[string]any{"op": "read", "ids": ids}); code != http.StatusNotFound || errCode(body) != "not_found" {
			t.Fatalf("Emma reads %v: %d %v, want 404", ids, code, body)
		}
	}
	if isRead(r.emmaReq) {
		t.Fatal("a refused apply changed the item of Emma")
	}
	// The id of the person changes.
	if code, body := r.as(t, emma, http.MethodPost, r.base+"/v1/inbox/apply", map[string]any{"op": "read", "ids": []string{r.emmaReq}}); code != http.StatusOK || !slices.Equal(toIDs(body["updated"]), []string{r.emmaReq}) {
		t.Fatalf("Emma reads her item: %d %v", code, body)
	}
	if !isRead(r.emmaReq) {
		t.Fatal("the item of Emma is not read")
	}
	// A filter of another person changes nothing: the person of the phone wins.
	code, body := r.as(t, emma, http.MethodPost, r.base+"/v1/inbox/apply", map[string]any{"op": "read", "filter": map[string]any{"person": "Fritz"}})
	if updated := toIDs(body["updated"]); code != http.StatusOK || len(updated) != 0 {
		t.Fatalf("Emma reads with the filter of Fritz: %d %v", code, body)
	}
	if isRead(r.failure) || isRead(r.waiting) || isRead(r.fritzReq) {
		t.Fatal("the filter of Fritz changed an item of Fritz")
	}
	// An empty filter as Emma changes only the items of Emma.
	code, body = r.as(t, emma, http.MethodPost, r.base+"/v1/inbox/apply", map[string]any{"op": "unread", "filter": map[string]any{}})
	if updated := toIDs(body["updated"]); code != http.StatusOK || !slices.Equal(updated, []string{r.emmaReq}) {
		t.Fatalf("Emma unread with an empty filter: %d %v", code, body)
	}
	if isRead(r.emmaReq) || isRead(r.failure) || isRead(r.waiting) || isRead(r.fritzReq) {
		t.Fatal("the unread of Emma changed another item, or not her own")
	}
	// A linked machine changes each item it names.
	code, body = r.as(t, linkedMachine(), http.MethodPost, r.base+"/v1/inbox/apply", map[string]any{"op": "read", "filter": map[string]any{}})
	if updated := toIDs(body["updated"]); code != http.StatusOK || len(updated) != 5 {
		t.Fatalf("a machine reads all: %d %v", code, body)
	}
}

func toIDs(v any) []string {
	raw, _ := v.([]any)
	out := make([]string, len(raw))
	for i, r := range raw {
		out[i], _ = r.(string)
	}
	return out
}

func startPersonRig(t *testing.T) *personRig {
	t.Helper()
	r := &personRig{}
	r.Server, r.base = startTestServerSeeded(t, api.Options{}, func(st *store.Store) { r.st = st })
	ctx := t.Context()
	raise := func(o alerts.RaiseOpts, people ...string) string {
		t.Helper()
		id, err := r.Alerts().Raise(ctx, o)
		if err != nil {
			t.Fatal(err)
		}
		now := time.Now().UTC().Format(time.RFC3339Nano)
		for _, name := range people {
			role := "member"
			if name == "Fritz" {
				role = "admin"
			}
			if _, err := r.st.DB().Exec(`INSERT INTO inbox_people (inbox_id, workspace_id, person, role, created_at) VALUES (?,?,?,?,?)`,
				id, o.WorkspaceID, name, role, now); err != nil {
				t.Fatal(err)
			}
		}
		return id
	}
	r.waiting = raise(alerts.RaiseOpts{Kind: alerts.KindWaiting, Subject: "run/r1", RunID: "r1", Title: "Agent waiting", WorkspaceID: "ws"}, "Fritz")
	r.failure = raise(alerts.RaiseOpts{Kind: alerts.KindRunFailed, Subject: "job/ws/j1", Title: "A run failed", WorkspaceID: "ws", EndReason: "failed"}, "Fritz")
	r.emmaReq = raise(alerts.RaiseOpts{Kind: alerts.KindRequest, Subject: "request/R1", Title: "Send a reply?", WorkspaceID: "ws"}, "Emma")
	r.fritzReq = raise(alerts.RaiseOpts{Kind: alerts.KindRequest, Subject: "request/R2", Title: "Approve the report?", WorkspaceID: "ws"}, "Fritz")
	r.global = raise(alerts.RaiseOpts{Kind: alerts.KindAuthMissing, Subject: "harness/claude", Title: "Log in"}, "Fritz")
	return r
}

func phoneOf(person string) *tools.Actor {
	return &tools.Actor{Kind: tools.ActorMobile, Name: "mobile:the phone of " + person, Scopes: []string{"full"}, Person: person}
}

// linkedMachine is another machine of the account on the relay. It has no
// person.
func linkedMachine() *tools.Actor {
	return &tools.Actor{Kind: tools.ActorMobile, Name: "machine:Laptop", Scopes: []string{"full"}}
}

// titles lists the titles of the items of a list page.
func titles(t *testing.T, page map[string]any) []string {
	t.Helper()
	raw, _ := page["items"].([]any)
	out := make([]string, len(raw))
	for i, r := range raw {
		it, _ := r.(map[string]any)
		out[i], _ = it["title"].(string)
	}
	return out
}

// TestInboxApplyReadMarksSeen: a read on the phone marks the row of the
// person of the phone seen, on the app. A read at the machine marks the
// rows of the admins of the items seen, on the machine. An item that a
// person does not name stays as it was, and the item JSON carries signals.
func TestInboxApplyReadMarksSeen(t *testing.T) {
	r := startPersonRig(t)
	row := func(id, person string) (state, via string) {
		t.Helper()
		if err := r.st.DB().QueryRow(`SELECT state, COALESCE(seen_via,'') FROM inbox_people WHERE inbox_id=? AND LOWER(person)=LOWER(?)`, id, person).
			Scan(&state, &via); err != nil {
			t.Fatal(err)
		}
		return state, via
	}
	seen := func(id, person, via string) {
		t.Helper()
		if state, got := row(id, person); state != alerts.RailSeen || got != via {
			t.Errorf("%s on %s: state %q via %q, want seen on %s", person, id, state, got, via)
		}
	}
	// A phone is one person: it saw the item in the app.
	if code, _ := r.as(t, phoneOf("Emma"), http.MethodPost, r.base+"/v1/inbox/apply", map[string]any{"op": "read", "ids": []string{r.emmaReq}}); code != http.StatusOK {
		t.Fatalf("Emma reads: %d", code)
	}
	seen(r.emmaReq, "Emma", notify.ViaApp)
	// An unread at the machine does not unsee the item.
	if code, _ := r.as(t, nil, http.MethodPost, r.base+"/v1/inbox/apply", map[string]any{"op": "unread", "ids": []string{r.emmaReq}}); code != http.StatusOK {
		t.Fatalf("unread: %d", code)
	}
	seen(r.emmaReq, "Emma", notify.ViaApp)
	// A person at the machine is an admin: the admins of each read item saw it.
	if code, body := r.as(t, nil, http.MethodPost, r.base+"/v1/inbox/apply", map[string]any{"op": "read", "filter": map[string]any{}}); code != http.StatusOK || len(toIDs(body["updated"])) != 5 {
		t.Fatalf("the machine reads all: %d %v", code, body)
	}
	for _, id := range []string{r.waiting, r.failure, r.fritzReq, r.global} {
		seen(id, "Fritz", alerts.ViaMachine)
	}
	seen(r.emmaReq, "Emma", notify.ViaApp)
	// The item JSON carries its signals, empty here.
	code, item := r.as(t, nil, http.MethodGet, r.base+"/v1/inbox/"+r.emmaReq, nil)
	if signals, ok := item["signals"].(map[string]any); code != http.StatusOK || !ok || len(signals) != 0 {
		t.Fatalf("signals of the item: %d %v", code, item)
	}
}
