package api

import (
	"bytes"
	"context"
	"encoding/json"
	"io/fs"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"github.com/trebi-ai/trebi/internal/backup"
	"github.com/trebi-ai/trebi/internal/backup/backuptest"
	"github.com/trebi-ai/trebi/internal/backup/format"
	"github.com/trebi-ai/trebi/internal/cloudlink"
	"github.com/trebi-ai/trebi/internal/home"
	"github.com/trebi-ai/trebi/internal/tools"
	"github.com/trebi-ai/trebi/internal/waittest"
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

// noWork is a machine with no chat and no app.
type noWork struct{}

func (noWork) Close(context.Context, string) error              { return nil }
func (noWork) Hold(context.Context, string) (func(), error)     { return func() {}, nil }
func (noWork) LockData(context.Context, string) (func(), error) { return func() {}, nil }
func (noWork) Adopt(context.Context, string) error              { return nil }

// TestRestoreRoutes: an assistant restores a workspace with the consent of the
// user, and each refusal names what the user must decide.
func TestRestoreRoutes(t *testing.T) {
	cloud := backuptest.New(t)
	rig := newPhoneRig(t)
	rig.s.cloud.Configure(cloudlink.Settings{APIURLs: []string{cloud.URL}})
	if _, err := rig.s.cloud.Link(t.Context(), "ABCD-EFGH", "Mini"); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(rig.s.cloud.Stop)
	svc := backup.New(rig.st, rig.s.ws, backup.Options{
		Cloud: rig.s.cloud, Entitled: func() bool { return true }, Machines: rig.s.machines,
		Runs: rig.s.runs, Chats: noWork{}, Apps: noWork{}, Connections: rig.s.connectors, Pauses: rig.s.pauses, Schedules: rig.s.sched,
	})
	t.Cleanup(svc.Close)
	rig.s.BindBackup(svc)
	assistant := tools.Actor{Kind: "assistant", Name: "assistant", RunID: "conv_1"}
	call := func(want int, method, path string, body, out any) string {
		t.Helper()
		b, err := json.Marshal(body)
		if err != nil {
			t.Fatal(err)
		}
		code, text := rig.as(t, assistant, method, path, string(b))
		if code != want {
			t.Fatalf("%s %s: %d %s", method, path, code, text)
		}
		if out != nil {
			if err := json.Unmarshal([]byte(text), out); err != nil {
				t.Fatal(err)
			}
		}
		return text
	}
	done := func(want int, method, path string, body any) {
		t.Helper()
		var op backup.Op
		call(want, method, path, body, &op)
		waittest.Until(t, "the operation ends", func() bool {
			call(200, "GET", "/v1/backups/ops/"+op.ID, nil, &op)
			return op.State != backup.OpRunning
		})
		if op.State != backup.OpDone {
			t.Fatalf("operation = %+v", op)
		}
	}
	for _, p := range []string{"", "/saved"} {
		if rec := rig.here(t, "POST", "/v1/backups/key"+p, "{}"); rec.Code != 204 {
			t.Fatalf("key%s: %d", p, rec.Code)
		}
	}
	w, err := rig.s.ws.Get(t.Context(), rig.home)
	if err != nil {
		t.Fatal(err)
	}
	notes := filepath.Join(w.Path, "notes.txt")
	if err := os.WriteFile(notes, []byte("day 1"), 0o600); err != nil {
		t.Fatal(err)
	}
	done(202, "POST", "/v1/backups/run", map[string]any{"set": rig.home})
	file := filepath.Join(t.TempDir(), "home.trebi-backup")
	done(202, "POST", "/v1/backups/files", map[string]any{"workspace_id": rig.home, "path": file})
	if err := os.WriteFile(notes, []byte("day 2"), 0o600); err != nil {
		t.Fatal(err)
	}

	var days struct{ Days []backup.Day }
	call(200, "GET", "/v1/backups/sets/"+rig.home+"/days", nil, &days)
	day := "/v1/backups/sets/" + rig.home + "/days/" + days.Days[0].ID
	if text := call(200, "GET", day, nil, nil); !strings.Contains(text, `"part":"shared"`) {
		t.Errorf("day = %s", text)
	}
	if text := call(200, "GET", day+"/files/shared", nil, nil); !strings.Contains(text, "notes.txt") {
		t.Errorf("files = %s", text)
	}

	restore := map[string]any{"items": []any{map[string]any{"set": rig.home, "day": days.Days[0].ID}}}
	refused := func(status int, details string) {
		t.Helper()
		path := "/v1/backups/restore?confirm=1"
		if status == 400 {
			path = "/v1/backups/restore"
		}
		if text := call(status, "POST", path, restore, nil); !strings.Contains(text, details) {
			t.Errorf("restore gives %s, want %s", text, details)
		}
	}
	refused(400, `"confirm_required":true`)
	exec := func(q string) {
		t.Helper()
		if _, err := rig.st.DB().Exec(q, rig.home); err != nil {
			t.Fatal(err)
		}
	}
	exec(`INSERT INTO runs (id, workspace_id, job_id, status, trace_id, started_at, updated_at) VALUES ('r1', ?, 'jb_1', 'running', 'r1', '2026-12-01T10:00:00Z', 't')`)
	refused(409, `"code":"workspace_busy","details":{"runs":1}`)
	exec(`UPDATE runs SET status = 'complete' WHERE workspace_id = ?`)
	take, err := http.NewRequestWithContext(t.Context(), "POST", cloud.URL+"/v1/workspaces/"+rig.home+"/take", strings.NewReader(`{}`))
	if err != nil {
		t.Fatal(err)
	}
	take.Header.Set("X-Trebi-Device", "dev_2")
	if res, err := http.DefaultClient.Do(take); err != nil || res.Body.Close() != nil || res.StatusCode != 200 {
		t.Fatalf("take: %v %v", res, err)
	}
	refused(409, `"code":"taken_elsewhere","details":{"machine":"Studio","online":false}`)

	restore["take_over"] = true
	done(202, "POST", "/v1/backups/restore?confirm=1", restore)
	if b, _ := os.ReadFile(notes); string(b) != "day 1" {
		t.Errorf("notes = %s", b)
	}
	var needs backup.Needs
	if call(200, "GET", "/v1/backups/needs", nil, &needs); !slices.Equal(needs.Paused, []string{rig.home}) {
		t.Errorf("needs = %+v", needs)
	}
	if text := call(200, "POST", "/v1/backups/start", nil, nil); !strings.Contains(text, rig.home) {
		t.Errorf("start = %s", text)
	}

	// The assistant opens a file by its path. Only a person sends one.
	var opened backup.OpenedFile
	call(200, "POST", "/v1/backups/files/open", map[string]any{"path": file}, &opened)
	if !opened.KeyOK || len(opened.Sets) != 1 || opened.Sets[0].Set != rig.home || opened.Sets[0].Here != backup.HereLive {
		t.Errorf("file = %+v", opened)
	}
	data, err := os.ReadFile(file)
	if err != nil {
		t.Fatal(err)
	}
	upload := func(ctx context.Context) *httptest.ResponseRecorder {
		req := httptest.NewRequestWithContext(ctx, "POST", "/v1/backups/files/open", bytes.NewReader(data))
		req.RemoteAddr = "127.0.0.1:5000"
		req.Header.Set("Content-Type", "application/octet-stream")
		rec := httptest.NewRecorder()
		rig.s.Root().ServeHTTP(rec, req)
		return rec
	}
	if rec := upload(tools.WithActor(t.Context(), assistant)); rec.Code != 403 {
		t.Errorf("an assistant sends a file: %d %s", rec.Code, rec.Body)
	}
	rec := upload(t.Context())
	if err := json.Unmarshal(rec.Body.Bytes(), &opened); err != nil || rec.Code != 200 || !opened.KeyOK || opened.File == file {
		t.Errorf("a person sends a file: %d %s", rec.Code, rec.Body)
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
