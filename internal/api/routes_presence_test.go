package api

import (
	"encoding/json"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/trebi-ai/trebi/internal/mobile"
	"github.com/trebi-ai/trebi/internal/store"
	"github.com/trebi-ai/trebi/internal/tools"
)

// noticeRig is a phoneRig where Emma and Fritz have one paired device each,
// with the ids ph_emma and ph_fritz, and the agent cmo is in home-ws.
type noticeRig struct{ phoneRig }

func (r noticeRig) exec(t *testing.T, query string, args ...any) {
	t.Helper()
	if _, err := r.st.DB().Exec(query, args...); err != nil {
		t.Fatal(err)
	}
}

// on sends a request from the paired device of a person.
func (r noticeRig) on(t *testing.T, person, method, path, body string) (int, string) {
	t.Helper()
	return r.as(t, tools.Actor{Kind: tools.ActorMobile, ClientID: "ph_" + strings.ToLower(person), Scopes: []string{"full"}, Person: person}, method, path, body)
}

// TestNotifySettingsMemberOwnOnly: a member reads and changes only the own
// settings and devices. An admin names another person.
func TestNotifySettingsMemberOwnOnly(t *testing.T) {
	r := newNoticeRig(t)
	const quiet = `"quiet":{"from":"22:00","to":"07:00","zone":"UTC"}`
	for _, tc := range []struct {
		name, person, method, path, body string
		want                             int
		has                              string
	}{
		{"a member reads the own", "Emma", http.MethodGet, "", "", 200, `"answers":true,"quiet":null`},
		{"a member reads another person", "Emma", http.MethodGet, "?person=Fritz", "", 403, ""},
		{"a member changes another person", "Emma", http.MethodPatch, "", `{"person":"Fritz","answers":false}`, 403, ""},
		{"a member changes the device of another person", "Emma", http.MethodPatch, "", `{"devices":[{"id":"ph_fritz","notify":false}]}`, 404, ""},
		{"a member changes the own", "Emma", http.MethodPatch, "", `{"answers":false,` + quiet + `,"devices":[{"id":"ph_emma","notify":false}]}`, 200, `"answers":false,` + quiet},
		{"the rest stays", "Emma", http.MethodPatch, "", `{"quiet":null}`, 200, `"answers":false,"quiet":null`},
		{"an admin reads another person", "Fritz", http.MethodGet, "?person=Emma", "", 200, `"answers":false`},
		{"the settings of the admin did not change", "Fritz", http.MethodGet, "", "", 200, `"answers":true`},
		{"a bad time", "Fritz", http.MethodPatch, "", `{"quiet":{"from":"25:00","to":"07:00"}}`, 400, ""},
	} {
		code, body := r.on(t, tc.person, tc.method, "/v1/notify/settings"+tc.path, tc.body)
		if code != tc.want || !strings.Contains(body, tc.has) {
			t.Fatalf("%s: %d %s, want %d with %s", tc.name, code, body, tc.want, tc.has)
		}
	}
	if code, body := r.on(t, "Emma", http.MethodPut, "/v1/presence", `{"front":true,"conversation_id":""}`); code != http.StatusNoContent {
		t.Fatalf("presence: %d %s", code, body)
	}
	_, body := r.on(t, "Emma", http.MethodGet, "/v1/notify/settings", "")
	var got struct {
		Devices []notifyDevice `json:"devices"`
	}
	if err := json.Unmarshal([]byte(body), &got); err != nil {
		t.Fatal(err)
	}
	if len(got.Devices) != 1 || got.Devices[0].ID != "ph_emma" || !got.Devices[0].This || !got.Devices[0].InUse || got.Devices[0].Notify {
		t.Fatalf("devices: %s", body)
	}
}

func TestAgentNotifySwitch(t *testing.T) {
	r := newNoticeRig(t)
	agents := "/v1/workspaces/" + r.home + "/agents"
	if code, body := r.on(t, "Fritz", http.MethodPut, agents+"/cmo/notify", `{"answers":false}`); code != http.StatusOK || !strings.Contains(body, `"answers":false`) {
		t.Fatalf("switch: %d %s", code, body)
	}
	for person, want := range map[string]string{"Fritz": `"notify_answers":false`, "Emma": `"notify_answers":true`} {
		if _, body := r.on(t, person, http.MethodGet, agents, ""); !strings.Contains(body, want) {
			t.Errorf("%s: %s, want %s", person, body, want)
		}
	}
	for path, body := range map[string]string{"/cmo/notify": `{}`, "/none/notify": `{"answers":true}`} {
		if code, _ := r.on(t, "Fritz", http.MethodPut, agents+path, body); code != http.StatusBadRequest && code != http.StatusNotFound {
			t.Errorf("%s %s: %d", path, body, code)
		}
	}
}

// TestMemberFrameNotice: a phone gets the frame of the notices of its own
// person only, with no other attribute.
func TestMemberFrameNotice(t *testing.T) {
	r := newNoticeRig(t)
	for person, id := range map[string]string{"emma": "nt_emma", "fritz": "nt_fritz"} {
		r.exec(t, `INSERT INTO notices (id, person, key, kind, title, route, since, updated_at) VALUES (?,?,?,'answer','T','/chat/c1','','')`, id, person, id)
		if _, err := r.st.Append(t.Context(), store.BusEvent{Topic: "notice.updated", Entity: "notice", Action: "updated",
			Attrs: map[string]any{"ids": []string{id}, "secret_detail": "x"}}); err != nil {
			t.Fatal(err)
		}
	}
	for person, other := range map[string]string{"Emma": "nt_fritz", "Fritz": "nt_emma"} {
		_, frames := r.on(t, person, http.MethodGet, "/v1/stream?cursor=0&follow=0", "")
		if !strings.Contains(frames, "nt_"+strings.ToLower(person)) || strings.Contains(frames, other) {
			t.Errorf("frames of %s: %s", person, frames)
		}
		if person == "Emma" && strings.Contains(frames, "secret_detail") {
			t.Errorf("frames of a member: %s", frames)
		}
	}
}

// TestPresenceCallers: only a device of a person reports its use.
func TestPresenceCallers(t *testing.T) {
	r := newNoticeRig(t)
	for name, tc := range map[string]struct {
		actor tools.Actor
		want  int
	}{
		"a read-only phone":      {tools.Actor{Kind: tools.ActorMobile, ClientID: "ph_emma", Scopes: []string{"read"}, Person: "Emma"}, http.StatusNoContent},
		"a phone with no person": {tools.Actor{Kind: tools.ActorMobile, ClientID: "ph_emma", Scopes: []string{"full"}}, http.StatusForbidden},
		"a run":                  {tools.Actor{Kind: "run", Name: "run:r1"}, http.StatusForbidden},
		"a remote client":        {tools.Actor{Kind: tools.ActorRemote, Scopes: []string{"mcp:full"}}, http.StatusForbidden},
	} {
		if code, body := r.as(t, tc.actor, http.MethodPut, "/v1/presence", `{"front":true}`); code != tc.want {
			t.Errorf("%s: %d %s, want %d", name, code, body, tc.want)
		}
	}
}

func newNoticeRig(t *testing.T) noticeRig {
	t.Helper()
	r := noticeRig{newPhoneRig(t)}
	r.s.BindMobile(mobile.New(r.st, nil, nil))
	r.exec(t, `INSERT INTO mobile_clients (id, cloud_client_id, name, platform, public_key, scope, person, created_at)
		VALUES ('ph_emma','cl_emma','Emma phone','ios','k1','full','Emma','2026-12-22T00:00:00Z'),
			('ph_fritz','cl_fritz','Fritz phone','ios','k2','full','Fritz','2026-12-22T00:00:00Z')`)
	ws, err := r.s.ws.Get(t.Context(), r.home)
	if err != nil {
		t.Fatal(err)
	}
	dir := filepath.Join(ws.Path, "agents", "cmo")
	if err := os.MkdirAll(dir, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dir, "AGENT.md"), []byte("---\ndescription: Test agent.\ncontacts: [emma@example.com]\n---\n\nRun.\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := r.s.ws.RebuildIndex(t.Context(), ws); err != nil {
		t.Fatal(err)
	}
	return r
}
