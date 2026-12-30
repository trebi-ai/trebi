package api

import (
	"context"
	"encoding/json"
	"io/fs"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/trebi-ai/trebi/internal/backup"
	"github.com/trebi-ai/trebi/internal/backup/format"
	"github.com/trebi-ai/trebi/internal/home"
	"github.com/trebi-ai/trebi/internal/tools"
)

//nolint:gochecknoglobals // the actor of another machine of the account
var peerMachine = tools.Actor{Kind: tools.ActorMobile, Name: "machine:Studio", Scopes: []string{"full"}}

// keyRoutes are the routes that only a person on this machine can use.
//
//nolint:gochecknoglobals // the routes of two tests
var keyRoutes = []struct{ method, path, body string }{
	{"POST", "/v1/backups/key", "{}"},
	{"PUT", "/v1/backups/key", `{"key":"0000-0000-0000-0000-0000-0000-0000-0000"}`},
	{"POST", "/v1/backups/key/reveal", "{}"},
	{"POST", "/v1/backups/key/saved", "{}"},
	{"POST", "/v1/backups/key/fetch", `{"machine":"self"}`},
	{"POST", "/v1/backups/reset?confirm=1", "{}"},
	{"GET", "/v1/backups/files/01ABC", ""},
}

// here sends a request over the loopback address, as the browser of this
// machine does.
func (r phoneRig) here(t *testing.T, method, path, body string) *httptest.ResponseRecorder {
	t.Helper()
	req := httptest.NewRequestWithContext(t.Context(), method, path, strings.NewReader(body))
	req.RemoteAddr = "127.0.0.1:5000"
	rec := httptest.NewRecorder()
	r.s.Root().ServeHTTP(rec, req)
	return rec
}

func (r phoneRig) revealKey(t *testing.T) string {
	t.Helper()
	rec := r.here(t, "POST", "/v1/backups/key/reveal", "{}")
	var out struct{ Key string }
	if err := json.Unmarshal(rec.Body.Bytes(), &out); err != nil || rec.Code != 200 || len(out.Key) != 39 {
		t.Fatalf("reveal: %d %v", rec.Code, err)
	}
	if rec.Header().Get("Cache-Control") != "no-store" {
		t.Fatal("a browser can keep the key")
	}
	return out.Key
}

func TestKeyRoutesRefuse(t *testing.T) {
	rig := newPhoneRig(t)
	if rec := rig.here(t, "POST", "/v1/backups/key", "{}"); rec.Code != 204 {
		t.Fatalf("make: %d %s", rec.Code, rec.Body)
	}
	key := rig.revealKey(t)
	refused := func(who, path string, code int, body string) {
		t.Helper()
		if code != http.StatusForbidden || holdsKey(body, key) {
			t.Errorf("%s: %s: %d %s", who, path, code, body)
		}
	}
	routes := append(keyRoutes[:len(keyRoutes):len(keyRoutes)], struct{ method, path, body string }{"POST", "/v1/backups/key/peer", "{}"})
	for who, actor := range map[string]tools.Actor{
		"assistant":                      {Kind: "assistant", Name: "assistant", RunID: "conv_1"},
		"job":                            {Kind: "job", Name: "nightly", RunID: "run_1"},
		"agent":                          {Kind: "agent", Name: "ellis", RunID: "run_2"},
		"phone":                          {Kind: tools.ActorMobile, Name: "mobile:phone", Scopes: []string{"full"}, Person: "Fritz"},
		"remote":                         {Kind: tools.ActorRemote, Scopes: []string{"mcp:read", "mcp:write"}},
		"app chat":                       {Kind: tools.ActorAppChat, App: "app_1"},
		"machine":                        peerMachine,
		"another address, with no actor": {},
	} {
		for _, c := range routes {
			code, body := rig.as(t, actor, c.method, c.path, c.body)
			if who == "machine" && c.path == "/v1/backups/key/peer" {
				if code != 200 || !holdsKey(body, key) {
					t.Errorf("another machine does not get the key: %d", code)
				}
				continue
			}
			refused(who, c.path, code, body)
		}
	}
	// The other machine sees a forwarded request of this browser as a machine.
	for _, c := range routes {
		sep := "?"
		if strings.Contains(c.path, "?") {
			sep = "&"
		}
		path := c.path + sep + "trebi_machine=mch_other"
		rec := rig.here(t, c.method, path, c.body)
		refused("a forwarded request", path, rec.Code, rec.Body.String())
		if !strings.Contains(rec.Body.String(), "on the other machine") {
			t.Errorf("%s went to the other machine: %s", path, rec.Body)
		}
	}
	rec := rig.here(t, "POST", "/v1/backups/key/peer", "{}")
	refused("the browser of this machine", "/v1/backups/key/peer", rec.Code, rec.Body.String())
}

// ownPeer answers a call to another machine with this server.
type ownPeer struct{ s *Server }

func (p ownPeer) RoundTrip(r *http.Request) (*http.Response, error) {
	rec := httptest.NewRecorder()
	p.s.Root().ServeHTTP(rec, r.WithContext(tools.WithActor(r.Context(), peerMachine)))
	return rec.Result(), nil
}

// TestNoKeyInAudit: after each key route, the key is only in its own file.
func TestNoKeyInAudit(t *testing.T) {
	logPath := filepath.Join(t.TempDir(), "log")
	log, err := os.Create(logPath)
	if err != nil {
		t.Fatal(err)
	}
	prev := slog.Default()
	slog.SetDefault(slog.New(slog.NewTextHandler(log, &slog.HandlerOptions{Level: slog.LevelDebug})))
	t.Cleanup(func() { slog.SetDefault(prev); _ = log.Close() })
	rig := newPhoneRig(t)
	rig.s.BindBackup(backup.New(rig.st, rig.s.ws, backup.Options{
		Cloud: rig.s.cloud, Entitled: func() bool { return true }, Machines: rig.s.machines,
		Dial: func(context.Context, string) (http.RoundTripper, error) { return ownPeer{rig.s}, nil },
	}))
	step := func(want int, method, path, body string) {
		t.Helper()
		if rec := rig.here(t, method, path, body); rec.Code != want {
			t.Fatalf("%s %s: %d %s", method, path, rec.Code, rec.Body)
		}
	}
	step(204, "POST", "/v1/backups/key", "{}")
	key := rig.revealKey(t)
	other, err := format.NewKey()
	if err != nil {
		t.Fatal(err)
	}
	step(204, "POST", "/v1/backups/key/saved", "{}")
	step(204, "PUT", "/v1/backups/key", `{"key":"`+strings.ToLower(key)+`"}`)
	step(409, "PUT", "/v1/backups/key", `{"key":"`+other.Reveal()+`"}`)
	step(400, "PUT", "/v1/backups/key", `{"key":"`+key+`X"}`)
	step(204, "POST", "/v1/backups/key/fetch", `{"machine":"self"}`)

	var events int
	if err := rig.st.DB().QueryRow(`SELECT COUNT(*) FROM event_log WHERE topic = 'backup.updated'`).Scan(&events); err != nil || events == 0 {
		t.Fatalf("%d events, %v", events, err)
	}
	places := []string{logPath}
	err = filepath.WalkDir(home.Base(), func(p string, d fs.DirEntry, err error) error {
		if err == nil && d.Type().IsRegular() && p != filepath.Join(home.SecretsDir(), "backup.key") {
			places = append(places, p)
		}
		return err
	})
	if err != nil {
		t.Fatal(err)
	}
	for _, p := range places {
		b, err := os.ReadFile(p)
		if err != nil {
			t.Fatal(err)
		}
		for _, k := range []string{key, strings.ToLower(key), other.Reveal()} {
			if holdsKey(string(b), k) {
				t.Errorf("%s holds the key", p)
			}
		}
	}
	if b, _ := os.ReadFile(logPath); !strings.Contains(string(b), "/v1/backups/key/reveal") {
		t.Fatal("the log has no request, so the test proves nothing")
	}
}

// TestFilesRefuseSecretsFolder: a workspace folder can contain the Trebi home.
func TestFilesRefuseSecretsFolder(t *testing.T) {
	rig := newPhoneRig(t)
	if rec := rig.here(t, "POST", "/v1/backups/key", "{}"); rec.Code != 204 {
		t.Fatalf("make: %d %s", rec.Code, rec.Body)
	}
	key := rig.revealKey(t)
	root := filepath.Dir(home.Base())
	name := filepath.Base(home.Base())
	if _, err := rig.st.DB().Exec(`UPDATE workspaces SET path = ? WHERE id = ?`, root, rig.home); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(home.SecretsDir(), filepath.Join(root, "link")); err != nil {
		t.Fatal(err)
	}
	base := "/v1/workspaces/" + rig.home
	for _, c := range []struct{ method, path, body string }{
		{"GET", "/files/" + name + "/secrets/backup.key", ""},
		{"PUT", "/files/" + name + "/secrets/new", "x"},
		{"DELETE", "/files/" + name + "/secrets/backup.key?confirm=1", ""},
		{"GET", "/files?children=1&prefix=" + name + "/secrets", ""},
		{"GET", "/files?prefix=" + name + "/secrets", ""},
		{"GET", "/files/link/backup.key", ""},
		{"GET", "/files?children=1&prefix=link", ""},
		{"POST", "/files/move", `{"from":"` + name + `/secrets/backup.key","to":"key.txt"}`},
		{"POST", "/files/move", `{"from":"` + name + `","to":"moved"}`},
		{"DELETE", "/folders/" + name + "/secrets?confirm=1", ""},
		{"POST", "/uploads?path=" + name + "/secrets/backup.key", ""},
	} {
		rec := rig.here(t, c.method, base+c.path, c.body)
		if rec.Code != http.StatusForbidden || holdsKey(rec.Body.String(), key) {
			t.Errorf("%s %s: %d %s", c.method, c.path, rec.Code, rec.Body)
		}
	}
	// A disk of a Mac ignores the case of a name.
	if rec := rig.here(t, "GET", base+"/files/"+name+"/SECRETS/BACKUP.KEY", ""); rec.Code == 200 {
		t.Error("another case of the name gives the key")
	}
	for _, q := range []string{"recursive=1", "children=1&prefix=" + name} {
		rec := rig.here(t, "GET", base+"/files?limit=500&"+q, "")
		if rec.Code != 200 || strings.Contains(rec.Body.String(), "secrets") {
			t.Errorf("list %s: %d %s", q, rec.Code, rec.Body)
		}
	}
	if _, err := os.Stat(filepath.Join(home.SecretsDir(), "backup.key")); err != nil {
		t.Fatal(err)
	}
}

func holdsKey(text, key string) bool {
	return strings.Contains(text, key) || strings.Contains(text, strings.ReplaceAll(key, "-", ""))
}
