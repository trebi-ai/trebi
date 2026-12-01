package api_test

import (
	"context"
	"fmt"
	"net/http"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"github.com/trebi-ai/trebi/internal/notify"
)

// TestWorkspaceAddAdmins: a create needs at least one valid admin. The
// admins are lowercased, deduplicated, and written to trebi.yaml.
func TestWorkspaceAddAdmins(t *testing.T) {
	_, base := startTestServer(t)
	bad := []struct {
		name   string
		admins any
	}{
		{"missing", nil},
		{"empty", []string{}},
		{"token", []string{"admins"}},
		{"domain", []string{"@example.com"}},
		{"not an address", []string{"nobody"}},
		{"many in one", []string{"a@example.com, b@example.com"}},
	}
	for _, tc := range bad {
		body := map[string]any{"path": t.TempDir(), "name": "w-" + strings.ReplaceAll(tc.name, " ", "-")}
		if tc.admins != nil {
			body["admins"] = tc.admins
		}
		code, resp, _ := doJSON(t, http.MethodPost, base+"/v1/workspaces", body)
		if code != http.StatusBadRequest || errCode(resp) != "validation" {
			t.Errorf("%s: %d %v", tc.name, code, resp)
			continue
		}
		details, _ := resp["error"].(map[string]any)["details"].(map[string]any)
		if details["field"] != "admins" {
			t.Errorf("%s: details %v", tc.name, details)
		}
	}
	path := t.TempDir()
	code, ws, _ := doJSON(t, http.MethodPost, base+"/v1/workspaces", map[string]any{
		"path": path, "name": "ok", "admins": []string{"Ops@Example.com", "ops@example.com", "dev@example.com"},
	})
	if code != http.StatusCreated || !slices.Equal(adminsOf(ws), []string{"ops@example.com", "dev@example.com"}) {
		t.Fatalf("create: %d %v", code, ws)
	}
	raw, err := os.ReadFile(filepath.Join(path, "trebi.yaml"))
	if err != nil || !strings.Contains(string(raw), "ops@example.com") {
		t.Fatalf("trebi.yaml %q %v", raw, err)
	}
	if code, got, _ := doJSON(t, http.MethodGet, base+"/v1/workspaces/"+fmt.Sprint(ws["id"]), nil); code != http.StatusOK || len(adminsOf(got)) != 2 {
		t.Fatalf("get: %d %v", code, got)
	}
}

// TestWorkspacePatchAdmins: a patch replaces the list. An empty list is a
// validation error that names the field.
func TestWorkspacePatchAdmins(t *testing.T) {
	_, base := startTestServer(t)
	code, ws, _ := doJSON(t, http.MethodPost, base+"/v1/workspaces", map[string]any{
		"path": t.TempDir(), "name": "p", "admins": []string{"ops@example.com"},
	})
	if code != http.StatusCreated {
		t.Fatalf("create: %d %v", code, ws)
	}
	url := base + "/v1/workspaces/" + fmt.Sprint(ws["id"])
	code, got, _ := doJSON(t, http.MethodPatch, url, map[string]any{"admins": []string{"new@example.com"}})
	if code != http.StatusOK || !slices.Equal(adminsOf(got), []string{"new@example.com"}) {
		t.Fatalf("patch: %d %v", code, got)
	}
	for _, bad := range []any{[]string{}, nil, []string{"admins"}} {
		code, resp, _ := doJSON(t, http.MethodPatch, url, map[string]any{"admins": bad})
		if code != http.StatusBadRequest || errCode(resp) != "validation" {
			t.Errorf("admins %v: %d %v", bad, code, resp)
		}
	}
	_, got, _ = doJSON(t, http.MethodGet, url, nil)
	if !slices.Equal(adminsOf(got), []string{"new@example.com"}) {
		t.Fatalf("list changed: %v", got)
	}
}

// TestEmailSendGateWorkspaceAdmins: a send reaches the admins of its own
// workspace and refuses the admins of another.
func TestEmailSendGateWorkspaceAdmins(t *testing.T) {
	e := startEmailAPI(t)
	mk := func(name, admin string) string {
		code, body := e.do(t, http.MethodPost, "/v1/workspaces", map[string]any{
			"path": t.TempDir(), "name": name, "admins": []string{admin},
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

// TestEmailTestWorkspace: the test mail goes to the admins of the named
// workspace, or to those of every workspace when none is named.
func TestEmailTestWorkspace(t *testing.T) {
	e := startEmailAPI(t)
	if code, m := e.do(t, http.MethodPost, "/v1/email/test", nil); code != http.StatusBadRequest || errCode(m) != "validation" {
		t.Fatalf("no workspace: %d %v", code, m)
	}
	for name, admin := range map[string]string{"alpha": "a@example.com", "beta": "b@example.com"} {
		code, body := e.do(t, http.MethodPost, "/v1/workspaces", map[string]any{
			"path": t.TempDir(), "name": name, "admins": []string{admin},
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
		code, ws, _ := doJSON(t, http.MethodPost, base+"/v1/workspaces", map[string]any{
			"path": t.TempDir(), "name": name, "admins": []string{admin, "shared@example.com"},
		})
		if code != http.StatusCreated {
			t.Fatalf("workspace %s: %d %v", name, code, ws)
		}
		layers.admins[fmt.Sprint(ws["id"])] = adminsOf(ws)
	}
	code, body, _ := doJSON(t, http.MethodGet, base+"/v1/notify/route", nil)
	if code != http.StatusOK {
		t.Fatalf("route: %d %v", code, body)
	}
	got := adminsOf(body)
	slices.Sort(got)
	if !slices.Equal(got, []string{"a@example.com", "b@example.com", "shared@example.com"}) {
		t.Fatalf("admins %v", got)
	}
}

func adminsOf(m map[string]any) []string {
	var out []string
	list, _ := m["admins"].([]any)
	for _, a := range list {
		out = append(out, fmt.Sprint(a))
	}
	return out
}
