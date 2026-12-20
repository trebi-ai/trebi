package api_test

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"github.com/trebi-ai/trebi/internal/notify"
)

// TestWorkspaceAddPeople: a create needs at least one valid admin person.
// Trebi checks it before it makes a folder, and writes the people to
// trebi.yaml with canonical ids and a role on each person.
func TestWorkspaceAddPeople(t *testing.T) {
	_, base := startTestServer(t)
	member := map[string]any{"name": "Max", "ids": []string{"max@example.com"}}
	bad := []struct {
		name  string
		body  map[string]any
		field string
	}{
		{"missing", map[string]any{}, "people"},
		{"empty", map[string]any{"people": []any{}}, "people"},
		{"members only", map[string]any{"people": []any{member}}, "people"},
		{"token", map[string]any{"people": adminPeople("admins")}, "people"},
		{"domain", map[string]any{"people": adminPeople("@example.com")}, "people"},
		{"not an address", map[string]any{"people": adminPeople("nobody")}, "people"},
		{"many in one", map[string]any{"people": adminPeople("a@example.com, b@example.com")}, "people"},
		{"bad role", map[string]any{"people": []any{map[string]any{"name": "Ann", "ids": []string{"a@example.com"}, "role": "owner"}}}, "people"},
		{"old admins key", map[string]any{"admins": []string{"ops@example.com"}}, "admins"},
	}
	for _, tc := range bad {
		path := filepath.Join(t.TempDir(), "w")
		body := tc.body
		body["path"], body["name"], body["create"] = path, "w-"+strings.ReplaceAll(tc.name, " ", "-"), true
		code, resp, _ := doJSON(t, http.MethodPost, base+"/v1/workspaces", body)
		if code != http.StatusBadRequest || errCode(resp) != "validation" {
			t.Errorf("%s: %d %v", tc.name, code, resp)
			continue
		}
		details, _ := resp["error"].(map[string]any)["details"].(map[string]any)
		if details["field"] != tc.field {
			t.Errorf("%s: details %v", tc.name, details)
		}
		if tc.field == "admins" && !strings.Contains(errMsg(resp), "admins: this key is gone; give the person `role: admin` under people") {
			t.Errorf("%s: message %q", tc.name, errMsg(resp))
		}
		if _, err := os.Stat(path); err == nil {
			t.Errorf("%s: the folder was made", tc.name)
		}
	}
	path := t.TempDir()
	code, ws, _ := doJSON(t, http.MethodPost, base+"/v1/workspaces", map[string]any{
		"path": path, "name": "ok", "people": []map[string]any{
			{"name": "Ops", "ids": []string{"Ops@Example.com", "ops@example.com"}, "role": " Admin "},
			{"name": "Dev", "ids": []string{"dev@example.com"}},
		},
	})
	want := []map[string]any{
		{"name": "Ops", "ids": []string{"ops@example.com"}, "role": "admin"},
		{"name": "Dev", "ids": []string{"dev@example.com"}, "role": "member"},
	}
	if code != http.StatusCreated || !samePeople(ws["people"], want) {
		t.Fatalf("create: %d %v", code, ws)
	}
	if _, has := ws["admins"]; has || !slices.Equal(adminAddresses(ws), []string{"ops@example.com"}) {
		t.Fatalf("the body still has admins, or the admin addresses are wrong: %v", ws)
	}
	raw, err := os.ReadFile(filepath.Join(path, "trebi.yaml"))
	if err != nil || !strings.Contains(string(raw), "ops@example.com") || !strings.Contains(string(raw), "role: admin") || strings.Contains(string(raw), "admins:") {
		t.Fatalf("trebi.yaml %q %v", raw, err)
	}
	if code, got, _ := doJSON(t, http.MethodGet, base+"/v1/workspaces/"+fmt.Sprint(ws["id"]), nil); code != http.StatusOK || !samePeople(got["people"], want) {
		t.Fatalf("get: %d %v", code, got)
	}
}

// TestWorkspacePatchRefusesAdmins: the admins key of a patch is gone. The
// answer names the change, and the people stay.
// The same answer comes from a trebi.yaml that still holds the key.
func TestWorkspacePatchRefusesAdmins(t *testing.T) {
	_, base := startTestServer(t)
	path := t.TempDir()
	code, ws, _ := doJSON(t, http.MethodPost, base+"/v1/workspaces", map[string]any{
		"path": path, "name": "p", "people": adminPeople("ops@example.com"),
	})
	if code != http.StatusCreated {
		t.Fatalf("create: %d %v", code, ws)
	}
	url := base + "/v1/workspaces/" + fmt.Sprint(ws["id"])
	for _, bad := range []any{[]string{"new@example.com"}, []string{}, nil} {
		code, resp, _ := doJSON(t, http.MethodPatch, url, map[string]any{"admins": bad})
		if code != http.StatusBadRequest || errCode(resp) != "validation" || errDetails(resp)["field"] != "admins" ||
			!strings.Contains(errMsg(resp), "admins: this key is gone; give the person `role: admin` under people") {
			t.Errorf("admins %v: %d %v", bad, code, resp)
		}
	}
	for _, bad := range []any{nil, []any{}} {
		code, resp, _ := doJSON(t, http.MethodPatch, url, map[string]any{"people": bad})
		if code != http.StatusBadRequest || errCode(resp) != "validation" || errDetails(resp)["field"] != "people" {
			t.Errorf("people %v: %d %v", bad, code, resp)
		}
	}
	_, got, _ := doJSON(t, http.MethodGet, url, nil)
	if !samePeople(got["people"], adminPeople("ops@example.com")) {
		t.Fatalf("a refused patch changed the people: %v", got["people"])
	}
	file := filepath.Join(path, "trebi.yaml")
	raw, err := os.ReadFile(file)
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(file, append(raw, []byte("admins: [ops@example.com]\n")...), 0o644); err != nil {
		t.Fatal(err)
	}
	for _, req := range []struct {
		method, path string
		body         map[string]any
	}{
		{http.MethodPatch, url, map[string]any{"name": "q"}},
		{http.MethodPatch, url + "/people/ops", map[string]any{"role": "admin"}},
	} {
		code, resp, _ := doJSON(t, req.method, req.path, req.body)
		if code != http.StatusBadRequest || errCode(resp) != "validation" || errDetails(resp)["field"] != "admins" ||
			!strings.Contains(errMsg(resp), "admins: this key is gone; give the person `role: admin` under people") {
			t.Errorf("%s %s on an old file: %d %v", req.method, req.path, code, resp)
		}
	}
}

// TestWorkspacePersonPatch proves the route of one person: a run gets 403,
// the assistant needs confirm, an unknown person is 404, and a change that
// leaves no admin is refused.
func TestWorkspacePersonPatch(t *testing.T) {
	f := newChatFixture(t)
	ops := map[string]any{"name": "ops", "ids": []string{"ops@example.com"}, "role": "admin"}
	emma := map[string]any{"name": "Emma", "ids": []string{"emma@example.com"}, "role": "member"}
	if code, m := f.e.do(t, http.MethodPatch, "/v1/workspaces/"+f.ws, map[string]any{"people": []map[string]any{ops, emma}}); code != http.StatusOK {
		t.Fatalf("people: %d %v", code, m)
	}
	url := "/v1/workspaces/" + f.ws + "/people/"
	for _, tok := range []string{f.token(t, "run-person-agent", "agent", "asker"), f.token(t, "run-person-job", "job", "asker/digest")} {
		if code, m := doScoped(t, http.MethodPatch, f.e.base+url+"Emma", tok, map[string]any{"role": "admin"}); code != http.StatusForbidden {
			t.Fatalf("run: %d %v", code, m)
		}
	}
	asst := shareAssistantToken(t, f.e, f.ws)
	if code, m := doScoped(t, http.MethodPatch, f.e.base+url+"Emma", asst, map[string]any{"role": "admin"}); code != http.StatusBadRequest || errDetails(m)["confirm_required"] != true {
		t.Fatalf("assistant with no confirm: %d %v", code, m)
	}
	if code, m := doScoped(t, http.MethodPatch, f.e.base+url+"emma?confirm=1", asst, map[string]any{"role": " Admin "}); code != http.StatusOK ||
		m["name"] != "Emma" || m["role"] != "admin" || !slices.Equal(anyStrings(m["ids"]), []string{"emma@example.com"}) {
		t.Fatalf("promote: %d %v", code, m)
	}
	if code, m := f.e.do(t, http.MethodPatch, url+"Emma", map[string]any{"ids": []string{" Emma@Example.com ", "emma@example.com", "wa:11@lid"}}); code != http.StatusOK ||
		!slices.Equal(anyStrings(m["ids"]), []string{"emma@example.com", "wa:11@lid"}) || m["role"] != "admin" {
		t.Fatalf("ids: %d %v", code, m)
	}
	for name, bad := range map[string]map[string]any{
		"bad role": {"role": "owner"}, "bad ids": {"ids": []string{"nope"}}, "nothing": {},
	} {
		if code, m := f.e.do(t, http.MethodPatch, url+"Emma", bad); code != http.StatusBadRequest || errCode(m) != "validation" {
			t.Errorf("%s: %d %v", name, code, m)
		}
	}
	if code, m := f.e.do(t, http.MethodPatch, url+"Emma", map[string]any{"role": "admin", "extra": 1}); code != http.StatusBadRequest {
		t.Errorf("an unknown field: %d %v", code, m)
	}
	if code, m := f.e.do(t, http.MethodPatch, url+"Nobody", map[string]any{"role": "admin"}); code != http.StatusNotFound || errCode(m) != "not_found" {
		t.Errorf("unknown person: %d %v", code, m)
	}
	if code, m := f.e.do(t, http.MethodPatch, "/v1/workspaces/ws_none/people/Emma", map[string]any{"role": "admin"}); code != http.StatusNotFound {
		t.Errorf("unknown workspace: %d %v", code, m)
	}
	// The workspace by name works. Emma is an admin now, so ops can be a member.
	if code, m := f.e.do(t, http.MethodPatch, "/v1/workspaces/chatws/people/ops", map[string]any{"role": "member"}); code != http.StatusOK || m["role"] != "member" {
		t.Fatalf("by name: %d %v", code, m)
	}
	if code, m := f.e.do(t, http.MethodPatch, url+"emma", map[string]any{"role": "member"}); code != http.StatusBadRequest ||
		errCode(m) != "validation" || errDetails(m)["field"] != "people" || !strings.Contains(errMsg(m), "give at least one person the role admin") {
		t.Fatalf("the last admin: %d %v", code, m)
	}
	_, got, _ := doJSON(t, http.MethodGet, f.e.base+"/v1/workspaces/"+f.ws, nil)
	want := []map[string]any{{"name": "ops", "ids": []string{"ops@example.com"}, "role": "member"},
		{"name": "Emma", "ids": []string{"emma@example.com", "wa:11@lid"}, "role": "admin"}}
	if !samePeople(got["people"], want) || !slices.Equal(adminAddresses(got), []string{"emma@example.com"}) {
		t.Fatalf("people: %v, admins %v", got["people"], adminAddresses(got))
	}
	raw, err := os.ReadFile(filepath.Join(f.path, "trebi.yaml"))
	if err != nil || !strings.Contains(string(raw), "wa:11@lid") || !strings.Contains(string(raw), "role: member") {
		t.Fatalf("trebi.yaml %q %v", raw, err)
	}
	if frames := collectBus(t, f.e.base, "workspace.updated", busWait); countTopic(frames, "workspace.updated") < 4 {
		t.Fatalf("workspace.updated frames: %d", len(frames))
	}
}

// TestEmailSendGateWorkspaceAdmins: a send reaches the admins of its own
// workspace and refuses the admins of another.
func TestEmailSendGateWorkspaceAdmins(t *testing.T) {
	e := startEmailAPI(t)
	mk := func(name, admin string) string {
		code, body := e.do(t, http.MethodPost, "/v1/workspaces", map[string]any{
			"path": t.TempDir(), "name": name, "people": adminPeople(admin),
		})
		if code != http.StatusCreated {
			t.Fatalf("workspace %s: %d %v", name, code, body)
		}
		return fmt.Sprint(body["id"])
	}
	a := mk("alpha", "a@example.com")
	mk("beta", "b@example.com")
	send := func(ws, to string) int {
		code, _ := e.do(t, http.MethodPost, "/v1/email/send", map[string]any{
			"workspace": ws, "to": []string{to}, "subject": "s", "text": "t",
		})
		return code
	}
	if code := send(a, "a@example.com"); code != http.StatusOK {
		t.Fatalf("own admin: %d", code)
	}
	if code := send(a, "b@example.com"); code != http.StatusBadRequest {
		t.Fatalf("foreign admin: %d", code)
	}
}

// TestEmailSendGateWorkspaceMember: the address of a member is not an admin
// address, so a send to it follows the contacts.
func TestEmailSendGateWorkspaceMember(t *testing.T) {
	e := startEmailAPI(t)
	code, body := e.do(t, http.MethodPost, "/v1/workspaces", map[string]any{
		"path": t.TempDir(), "name": "roles", "people": []map[string]any{
			{"name": "ops", "ids": []string{"ops@example.com"}, "role": "admin"},
			{"name": "emma", "ids": []string{"emma@example.com"}, "role": "member"},
		},
	})
	if code != http.StatusCreated {
		t.Fatalf("workspace: %d %v", code, body)
	}
	ws := fmt.Sprint(body["id"])
	if code, _ := e.do(t, http.MethodPost, "/v1/email/send", map[string]any{
		"workspace": ws, "to": []string{"emma@example.com"}, "subject": "s", "text": "t",
	}); code != http.StatusBadRequest {
		t.Fatalf("a member is not an admin address: %d", code)
	}
}

// TestEmailTestWorkspace: the test mail goes to the admins of the named
// workspace, or to those of every workspace when none is named.
func TestEmailTestWorkspace(t *testing.T) {
	e := startEmailAPI(t)
	if code, m := e.do(t, http.MethodPost, "/v1/email/test", nil); code != http.StatusBadRequest || errCode(m) != "validation" {
		t.Fatalf("no workspace: %d %v", code, m)
	}
	for name, admin := range map[string]string{"alpha": "a@example.com", "beta": "b@example.com"} {
		code, body := e.do(t, http.MethodPost, "/v1/workspaces", map[string]any{
			"path": t.TempDir(), "name": name, "people": adminPeople(admin),
		})
		if code != http.StatusCreated {
			t.Fatalf("workspace %s: %d %v", name, code, body)
		}
	}
	if code, m := e.do(t, http.MethodPost, "/v1/email/test", map[string]any{"workspace": "alpha"}); code != http.StatusOK || m["sent"] != true {
		t.Fatalf("one workspace: %d %v", code, m)
	}
	if got := e.fw.last.To; !slices.Equal(got, []string{"a@example.com"}) {
		t.Fatalf("one workspace to %v", got)
	}
	if code, m := e.do(t, http.MethodPost, "/v1/email/test", nil); code != http.StatusOK || m["sent"] != true {
		t.Fatalf("all workspaces: %d %v", code, m)
	}
	got := slices.Clone(e.fw.last.To)
	slices.Sort(got)
	if !slices.Equal(got, []string{"a@example.com", "b@example.com"}) {
		t.Fatalf("all workspaces to %v", got)
	}
	if code, m := e.do(t, http.MethodPost, "/v1/email/test", map[string]any{"workspace": "nope"}); code != http.StatusNotFound {
		t.Fatalf("unknown workspace: %d %v", code, m)
	}
}

// adminLayers gives each workspace id its admins.
type adminLayers struct {
	globalRoute
	admins map[string][]string
}

func (l adminLayers) WorkspaceLayer(_ context.Context, id string) notify.LayerValues {
	return notify.LayerValues{Admins: l.admins[id]}
}

// TestNotifyRouteNoWorkspaceFanOut: a route request with no workspace
// shows the admins of every live workspace.
func TestNotifyRouteNoWorkspaceFanOut(t *testing.T) {
	s, base := startTestServer(t)
	layers := adminLayers{globalRoute: globalRoute{{Via: "email", To: "admins"}}, admins: map[string][]string{}}
	s.BindRouter(notify.NewResolver(layers, noChannels{}, func() bool { return true }))
	for name, admin := range map[string]string{"alpha": "a@example.com", "beta": "b@example.com"} {
		people := append(adminPeople(admin), map[string]any{"name": "shared", "ids": []string{"shared@example.com"}, "role": "admin"})
		code, ws, _ := doJSON(t, http.MethodPost, base+"/v1/workspaces", map[string]any{
			"path": t.TempDir(), "name": name, "people": people,
		})
		if code != http.StatusCreated {
			t.Fatalf("workspace %s: %d %v", name, code, ws)
		}
		layers.admins[fmt.Sprint(ws["id"])] = adminAddresses(ws)
	}
	code, body, _ := doJSON(t, http.MethodGet, base+"/v1/notify/route", nil)
	if code != http.StatusOK {
		t.Fatalf("route: %d %v", code, body)
	}
	got := routeAdmins(body)
	slices.Sort(got)
	if !slices.Equal(got, []string{"a@example.com", "b@example.com", "shared@example.com"}) {
		t.Fatalf("admins %v", got)
	}
}

// routeAdmins reads the admins of a notify route body.
func routeAdmins(m map[string]any) []string {
	var out []string
	list, _ := m["admins"].([]any)
	for _, a := range list {
		out = append(out, fmt.Sprint(a))
	}
	return out
}

// adminPeople is the people body of one admin person with addr. The local
// part of the address is the name.
func adminPeople(addr string) []map[string]any {
	return []map[string]any{{"name": strings.SplitN(addr, "@", 2)[0], "ids": []string{addr}, "role": "admin"}}
}

// anyPeople reads the people of a workspace body.
func anyPeople(m map[string]any) []map[string]any {
	list, _ := m["people"].([]any)
	out := make([]map[string]any, 0, len(list))
	for _, p := range list {
		if person, ok := p.(map[string]any); ok {
			out = append(out, person)
		}
	}
	return out
}

// adminAddresses lists the addresses of the admin persons of a workspace body.
func adminAddresses(m map[string]any) []string {
	var out []string
	for _, p := range anyPeople(m) {
		if p["role"] == "admin" {
			out = append(out, slices.DeleteFunc(anyStrings(p["ids"]), func(id string) bool { return strings.Contains(id, ":") })...)
		}
	}
	return out
}

// samePeople compares the people of a body with a people list.
func samePeople(got any, want []map[string]any) bool {
	a, _ := json.Marshal(got)
	b, _ := json.Marshal(want)
	return string(a) == string(b)
}
