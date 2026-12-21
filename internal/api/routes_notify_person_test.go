package api_test

import (
	"bytes"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"testing"
	"time"

	"github.com/trebi-ai/trebi/internal/api"
	"github.com/trebi-ai/trebi/internal/mobile"
	"github.com/trebi-ai/trebi/internal/store"
	"github.com/trebi-ai/trebi/internal/tools"
)

// notifyRig is a server with the workspace rails. Fritz is an admin with an
// email address and no phone. Emma is a member with a channel id, no email
// address, and a phone with a cloud client id. The test server has no push
// plan, so an app step gives no_push_plan for Emma and no_phone for Fritz.
type notifyRig struct {
	*api.Server
	base, ws string
	st       *store.Store
}

// as sends a request as the actor. A nil actor is a person at the UI.
func (r *notifyRig) as(t *testing.T, actor *tools.Actor, method, url string, body any) (int, map[string]any) {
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

func (r *notifyRig) personURL(name string) string {
	return "/v1/notify/person?workspace=" + r.ws + "&person=" + name
}

func TestNotifyPersonRoute(t *testing.T) {
	r := startNotifyRig(t)
	get := func(name string) map[string]any {
		t.Helper()
		code, body, _ := doJSON(t, http.MethodGet, r.base+r.personURL(name), nil)
		if code != http.StatusOK {
			t.Fatalf("person %s: %d %v", name, code, body)
		}
		return body
	}

	// A person with no order takes the default, and all the urgent rules are on.
	fritz := get("Fritz")
	if fritz["source"] != "default" {
		t.Fatalf("source %v, want default", fritz["source"])
	}
	if got := vias(fritz); len(got) != 1 || got[0] != "email" {
		t.Fatalf("the default order with no phone: %v, want [email]", got)
	}
	urgent, _ := fritz["urgent"].(map[string]any)
	for _, rule := range []string{"payment", "deadline", "new_person", "agent_says"} {
		if urgent[rule] != true {
			t.Fatalf("urgent rule %s is %v, want on by default", rule, urgent[rule])
		}
	}
	if got := problemCodes(fritz); len(got) != 0 {
		t.Fatalf("problems of Fritz: %v, want none", got)
	}

	// An app step of a person with no phone names no_phone.
	patch := map[string]any{"notify": map[string]any{"order": []map[string]any{{"via": "app"}, {"via": "email", "after": "30m"}}}}
	if code, body := r.as(t, nil, http.MethodPatch, "/v1/workspaces/"+r.ws+"/people/Fritz", patch); code != http.StatusOK {
		t.Fatalf("set the order of Fritz: %d %v", code, body)
	}
	fritz = get("fritz")
	if fritz["source"] != "set" {
		t.Fatalf("source after a set order: %v, want set", fritz["source"])
	}
	if got := problemCodes(fritz); len(got) != 1 || got[0] != "0:no_phone" {
		t.Fatalf("problems of Fritz: %v, want [0:no_phone]", got)
	}

	// The default order of a person with a phone and no plan is email only.
	// Emma has no email address, so the step names no_contact.
	emma := get("Emma")
	if got := vias(emma); len(got) != 1 || got[0] != "email" {
		t.Fatalf("the default order with a phone and no plan: %v, want [email]", got)
	}
	if got := problemCodes(emma); len(got) != 1 || got[0] != "0:no_contact" {
		t.Fatalf("problems of Emma: %v, want [0:no_contact]", got)
	}

	// An app step names no_push_plan when this machine has no plan for push.
	patch["notify"] = map[string]any{"order": []map[string]any{{"via": "app"}}}
	if code, body := r.as(t, nil, http.MethodPatch, "/v1/workspaces/"+r.ws+"/people/Emma", patch); code != http.StatusOK {
		t.Fatalf("set the order of Emma: %d %v", code, body)
	}
	emma = get("Emma")
	if got := problemCodes(emma); len(got) != 1 || got[0] != "0:no_push_plan" {
		t.Fatalf("problems of Emma: %v, want [0:no_push_plan]", got)
	}

	// A bad step of a set order names its problem.
	patch["notify"] = map[string]any{"order": []map[string]any{{"via": "email", "after": "2h"}, {"via": "email", "after": "1h"}}}
	if code, body := r.as(t, nil, http.MethodPatch, "/v1/workspaces/"+r.ws+"/people/Fritz", patch); code != http.StatusBadRequest || errCode(body) != "validation" {
		t.Fatalf("an order with a delay that goes down: %d %v, want 400", code, body)
	}

	if code, _, _ := doJSON(t, http.MethodGet, r.base+"/v1/notify/person?workspace="+r.ws, nil); code != http.StatusBadRequest {
		t.Fatalf("with no person: %d, want 400", code)
	}
	if code, _, _ := doJSON(t, http.MethodGet, r.base+r.personURL("Nobody"), nil); code != http.StatusNotFound {
		t.Fatalf("an unknown person: %d, want 404", code)
	}
}

func TestAdminEditsPersonUrgent(t *testing.T) {
	r := startNotifyRig(t)
	// An admin at the UI sets the urgent rules of a member. The write names all four switches.
	rules := map[string]any{"payment": true, "deadline": false, "new_person": false, "agent_says": false}
	code, body := r.as(t, nil, http.MethodPatch, "/v1/workspaces/"+r.ws+"/people/Emma", map[string]any{"notify": map[string]any{"urgent": rules}})
	if code != http.StatusOK {
		t.Fatalf("set the urgent rules: %d %v", code, body)
	}
	person, _ := body["notify"].(map[string]any)
	if got, _ := person["urgent"].(map[string]any); got["payment"] != true || got["deadline"] != false || got["new_person"] != false || got["agent_says"] != false {
		t.Fatalf("the urgent rules of Emma: %v, want payment on and the other three off", got)
	}
	// A part that the patch does not name keeps its value: the order stays the default.
	code, body = r.as(t, nil, http.MethodPatch, "/v1/workspaces/"+r.ws+"/people/Emma", map[string]any{"notify": map[string]any{"daily_at": "08:00"}})
	if code != http.StatusOK {
		t.Fatalf("set the daily time: %d %v", code, body)
	}
	person, _ = body["notify"].(map[string]any)
	if person["daily_at"] != "08:00" {
		t.Fatalf("daily_at: %v, want 08:00", person["daily_at"])
	}
	if _, got := person["urgent"].(map[string]any); !got {
		t.Fatalf("the urgent rules went away with a patch that does not name them: %v", person)
	}
	// A rule with a problem gives 400 on the people field.
	code, body = r.as(t, nil, http.MethodPatch, "/v1/workspaces/"+r.ws+"/people/Emma", map[string]any{"notify": map[string]any{"daily_at": "8"}})
	if code != http.StatusBadRequest || errCode(body) != "validation" {
		t.Fatalf("a bad daily time: %d %v, want 400", code, body)
	}
	// A member cannot get a mode for a group of admins.
	code, body = r.as(t, nil, http.MethodPatch, "/v1/workspaces/"+r.ws+"/people/Emma", map[string]any{"notify": map[string]any{"groups": map[string]any{"health": "daily"}}})
	if code != http.StatusBadRequest || errCode(body) != "validation" {
		t.Fatalf("a mode of an admin group for a member: %d %v, want 400", code, body)
	}
}

func TestMemberPhoneEditsOwnNotify(t *testing.T) {
	r := startNotifyRig(t)
	emma := &tools.Actor{Kind: tools.ActorMobile, Name: "mobile:Emma phone", Scopes: []string{"full"}, Person: "Emma"}
	code, body := r.as(t, emma, http.MethodPatch, "/v1/workspaces/"+r.ws+"/people/emma", map[string]any{
		"notify": map[string]any{"quiet": map[string]any{"from": "22:00", "to": "07:00"}},
	})
	if code != http.StatusOK {
		t.Fatalf("a member sets the quiet hours: %d %v", code, body)
	}
	person, _ := body["notify"].(map[string]any)
	if quiet, _ := person["quiet"].(map[string]any); quiet["from"] != "22:00" || quiet["to"] != "07:00" {
		t.Fatalf("the quiet hours of Emma: %v", person)
	}
}

func TestMemberPhoneCannotEditOther(t *testing.T) {
	r := startNotifyRig(t)
	emma := &tools.Actor{Kind: tools.ActorMobile, Name: "mobile:Emma phone", Scopes: []string{"full"}, Person: "Emma"}
	order := map[string]any{"order": []map[string]any{{"via": "app"}}}
	for _, req := range []struct {
		what, url string
		body      map[string]any
	}{
		{"the order of another person", "/v1/workspaces/" + r.ws + "/people/Fritz", map[string]any{"notify": order}},
		{"the order and the role together", "/v1/workspaces/" + r.ws + "/people/Emma", map[string]any{"notify": order, "role": "admin"}},
		{"the role", "/v1/workspaces/" + r.ws + "/people/Emma", map[string]any{"role": "admin"}},
	} {
		if code, body := r.as(t, emma, http.MethodPatch, req.url, req.body); code != http.StatusForbidden || errCode(body) != "forbidden" {
			t.Fatalf("a member on %s: %d %v, want 403", req.what, code, body)
		}
	}
	_, ws, _ := doJSON(t, http.MethodGet, r.base+"/v1/workspaces/"+r.ws, nil)
	for _, p := range anySlice(ws["people"]) {
		m, _ := p.(map[string]any)
		if m["name"] == "Emma" && (m["role"] != "member" || m["notify"] != nil) {
			t.Fatalf("a refused write changed Emma: %v", m)
		}
	}
}

func TestNotifyTestPerson(t *testing.T) {
	r := startNotifyRig(t)
	// The order of Fritz is one email step. The test makes one outbox row for it.
	code, body, _ := doJSON(t, http.MethodPost, r.base+"/v1/notify/test", map[string]any{"workspace": r.ws, "person": "Fritz"})
	if code != http.StatusOK {
		t.Fatalf("the test of Fritz: %d %v", code, body)
	}
	results := anySlice(body["results"])
	if len(results) != 1 {
		t.Fatalf("results of Fritz: %v, want one", results)
	}
	res, _ := results[0].(map[string]any)
	if res["via"] != "email" || res["status"] == "skipped" || res["outbox_id"] == "" {
		t.Fatalf("the email step of Fritz: %v, want one test row", res)
	}
	if rail, _ := body["rail"].(map[string]any); rail == nil {
		t.Fatalf("the reply has no rail: %v", body)
	}
	// A step with a problem is skipped and names the code.
	code, body, _ = doJSON(t, http.MethodPost, r.base+"/v1/notify/test", map[string]any{"workspace": r.ws, "person": "Emma"})
	if code != http.StatusOK {
		t.Fatalf("the test of Emma: %d %v", code, body)
	}
	results = anySlice(body["results"])
	if len(results) != 1 {
		t.Fatalf("results of Emma: %v, want one", results)
	}
	if res, _ = results[0].(map[string]any); res["status"] != "skipped" || res["error"] != "no_contact" {
		t.Fatalf("the email step of Emma: %v, want skipped with no_contact", res)
	}
	// Only one step, and a step out of range.
	code, body, _ = doJSON(t, http.MethodPost, r.base+"/v1/notify/test", map[string]any{"workspace": r.ws, "person": "Fritz", "step": 3})
	if code != http.StatusBadRequest || errCode(body) != "validation" {
		t.Fatalf("a step out of range: %d %v, want 400", code, body)
	}
	// The workspace is required with a person.
	if code, _, _ = doJSON(t, http.MethodPost, r.base+"/v1/notify/test", map[string]any{"person": "Fritz"}); code != http.StatusBadRequest {
		t.Fatalf("a person with no workspace: %d, want 400", code)
	}
}

// anySlice reads a JSON list.
func anySlice(v any) []any {
	list, _ := v.([]any)
	return list
}

// problemCodes lists "step:code" of the problems of a person rail.
func problemCodes(body map[string]any) []string {
	var out []string
	for _, p := range anySlice(body["problems"]) {
		m, _ := p.(map[string]any)
		out = append(out, fmt.Sprint(m["step"])+":"+fmt.Sprint(m["code"]))
	}
	return out
}

func vias(body map[string]any) []string {
	rail, _ := body["rail"].(map[string]any)
	var out []string
	for _, s := range anySlice(rail["order"]) {
		m, _ := s.(map[string]any)
		out = append(out, fmt.Sprint(m["via"]))
	}
	return out
}

// startNotifyRig starts the server, makes the workspace, and pairs a phone
// of Emma.
func startNotifyRig(t *testing.T) *notifyRig {
	t.Helper()
	r := &notifyRig{}
	r.Server, r.base = startTestServerSeeded(t, api.Options{}, func(st *store.Store) { r.st = st })
	code, ws, _ := doJSON(t, http.MethodPost, r.base+"/v1/workspaces", map[string]any{
		"path": t.TempDir(), "name": "rails", "people": []map[string]any{
			{"name": "Fritz", "ids": []string{"fritz@example.com"}, "role": "admin"},
			{"name": "Emma", "ids": []string{"wa:emma"}, "role": "member"},
		},
	})
	if code != http.StatusCreated {
		t.Fatalf("workspace: %d %v", code, ws)
	}
	r.ws = fmt.Sprint(ws["id"])
	r.BindMobile(mobile.New(r.st, nil, nil))
	if _, err := r.st.DB().Exec(`INSERT INTO mobile_clients (id, cloud_client_id, name, platform, public_key, scope, person, created_at)
		VALUES (?, ?, ?, ?, ?, ?, ?, ?)`, "ph_emma", "cloud_emma", "Emma phone", "ios", []byte{1, 2, 3}, "full", "Emma",
		time.Now().UTC().Format(time.RFC3339)); err != nil {
		t.Fatal(err)
	}
	return r
}
