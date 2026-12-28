package cli

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"testing"

	"github.com/urfave/cli/v3"

	"github.com/trebi-ai/trebi/internal/home"
)

func TestRunsShowAcceptsJSON(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method != "GET" || r.URL.Path != "/v1/runs/01ABC" {
			http.NotFound(w, r)
			return
		}
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(`{"id":"01ABC","status":"complete"}`))
	}))
	t.Cleanup(srv.Close)
	client := &APIClient{base: srv.URL, httpClient: srv.Client()}
	out, err := runCLI(t, client, "runs", "show", "--json", "01ABC")
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(out, `"id": "01ABC"`) {
		t.Fatalf("out %q", out)
	}
}

func TestJobValidateJSON(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method != "POST" || !strings.HasSuffix(r.URL.Path, "/validate") {
			http.NotFound(w, r)
			return
		}
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(`{"ok":true,"error":""}`))
	}))
	t.Cleanup(srv.Close)
	client := &APIClient{base: srv.URL, httpClient: srv.Client()}
	out, err := runCLI(t, client, "job", "validate", "--json", "hello")
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(out, `"ok": true`) {
		t.Fatalf("out %q", out)
	}
}

func TestDoctorIDAndFix(t *testing.T) {

	var fixes []string
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		switch {
		case r.URL.Path == "/v1/system/doctor" && r.Method == "GET":
			_, _ = w.Write([]byte(`{"findings":[{"id":"config-missing","severity":"warn","code":"CFG","message":"no config"},{"id":"unknown-x","severity":"info","code":"X","message":"nope"}]}`))
		case strings.HasSuffix(r.URL.Path, "/fix"):
			id := strings.TrimSuffix(strings.TrimPrefix(r.URL.Path, "/v1/system/doctor/"), "/fix")
			fixes = append(fixes, id)
			if id == "unknown-x" {
				_, _ = w.Write([]byte(`{"fixed":false,"id":"unknown-x","note":"no automatic fix"}`))
				return
			}
			_, _ = w.Write([]byte(`{"fixed":"` + id + `","action":"wrote_default_config"}`))
		default:
			http.NotFound(w, r)
		}
	}))
	t.Cleanup(srv.Close)
	client := &APIClient{base: srv.URL, httpClient: srv.Client()}
	out, err := runCLI(t, client, "doctor")
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(out, "config-missing") {
		t.Fatalf("id column missing: %q", out)
	}
	out, err = runCLI(t, client, "doctor", "--fix")
	if err != nil {
		t.Fatal(err)
	}
	if len(fixes) != 2 {
		t.Fatalf("fixes %v", fixes)
	}
	if !strings.Contains(out, "skip") {
		t.Fatalf("unfixable should skip: %q", out)
	}
}

func TestDoctorConnection(t *testing.T) {
	const report = `{"checked_at":"2026-12-28T12:00:00Z","accept_ms":5000,"loopback_ms":1,"cores":12,"cause":"firewall","top_app":{"name":"Busy","share":0.82}}`
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method != "GET" || r.URL.Path != "/v1/system/connection" {
			http.NotFound(w, r)
			return
		}
		_, _ = w.Write([]byte(report))
	}))
	t.Cleanup(srv.Close)
	client := &APIClient{base: srv.URL, httpClient: srv.Client()}
	out, err := runCLI(t, client, "doctor", "connection")
	if err != nil {
		t.Fatal(err)
	}
	for _, want := range []string{"5000 ms", "1 ms", "12", "firewall", "Busy (82%)"} {
		if !strings.Contains(out, want) {
			t.Errorf("no %q in %s", want, out)
		}
	}
	out, err = runCLI(t, client, "doctor", "connection", "--json")
	if err != nil {
		t.Fatal(err)
	}
	var got bytes.Buffer
	if err := json.Compact(&got, []byte(out)); err != nil || got.String() != report {
		t.Errorf("json = %s, %v", out, err)
	}
}

func TestDoctorJSONOffline(t *testing.T) {
	dir := t.TempDir()
	home.SetBase(dir)
	t.Cleanup(func() { home.SetBase("") })
	var buf bytes.Buffer
	app := NewApp(Options{})
	app.Writer = &buf
	app.ErrWriter = &buf
	prev := app.Before
	app.Before = func(ctx context.Context, c *cli.Command) (context.Context, error) {
		if prev != nil {
			ctx, _ = prev(ctx, c)
		}
		c.Root().Metadata[appStateKey] = &appState{clientErr: fmt.Errorf("reading api.json")}
		return ctx, nil
	}
	err := app.Run(context.Background(), []string{"trebi", "doctor", "--json"})
	if err == nil {
		t.Fatal("expected non-zero exit")
	}
	var m map[string]any
	if json.Unmarshal(buf.Bytes(), &m) != nil {
		t.Fatalf("not JSON: %q", buf.String())
	}
}

// TestConnectorSetMergesInputs proves set sends the stored inputs back as
// ***, so the daemon keeps them, and adds the inputs given.
func TestConnectorSetMergesInputs(t *testing.T) {
	var patchBody string
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		if r.Method == "PATCH" {
			b, _ := io.ReadAll(r.Body)
			patchBody = string(b)
		}
		_, _ = w.Write([]byte(`{"name":"api","inputs":{"TOKEN":"***"}}`))
	}))
	t.Cleanup(srv.Close)
	client := &APIClient{base: srv.URL, httpClient: srv.Client()}
	if _, err := runCLI(t, client, "connector", "set", "api", "--input", "REGION=eu", "--track", "minor"); err != nil {
		t.Fatal(err)
	}
	if !sameJSON(patchBody, `{"inputs":{"REGION":"eu","TOKEN":"***"},"track":"minor"}`) {
		t.Fatalf("patch body %s", patchBody)
	}
}

// TestConnectorApplyCreatesOrPatches proves apply reads a slug-keyed file,
// creates the connection when the slug is new, and else sends a PATCH to
// its id.
func TestConnectorApplyCreatesOrPatches(t *testing.T) {
	var got []string
	exists := false
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		b, _ := io.ReadAll(r.Body)
		w.Header().Set("Content-Type", "application/json")
		if r.Method == "GET" {
			if !exists {
				w.WriteHeader(http.StatusNotFound)
				_, _ = w.Write([]byte(`{"error":{"code":"not_found","message":"no"}}`))
				return
			}
			_, _ = w.Write([]byte(`{"id":"con_01k6abcdefghjkmnpqrstvwxyz","slug":"wa-work"}`))
			return
		}
		got = append(got, r.Method+" "+r.URL.Path+" "+string(b))
		_, _ = w.Write([]byte(`{}`))
	}))
	t.Cleanup(srv.Close)
	client := &APIClient{base: srv.URL, httpClient: srv.Client()}
	path := filepath.Join(t.TempDir(), "c.yaml")
	if err := os.WriteFile(path, []byte("type: whatsapp\nslug: wa-work\ntitle: Work phone\nfrom: catalog\nversion: 0.7.0\ntrack: minor\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	if _, err := runCLI(t, client, "connector", "apply", "--file", path); err != nil {
		t.Fatal(err)
	}
	exists = true
	if _, err := runCLI(t, client, "connector", "apply", "--file", path); err != nil {
		t.Fatal(err)
	}
	want := []string{
		`POST /v1/connectors {"from":"catalog","slug":"wa-work","title":"Work phone","track":"minor","type":"whatsapp","version":"0.7.0"}`,
		`PATCH /v1/connectors/con_01k6abcdefghjkmnpqrstvwxyz {"title":"Work phone","version":"0.7.0","track":"minor"}`,
	}
	if strings.Join(got, "\n") != strings.Join(want, "\n") {
		t.Fatalf("requests\n%s\nwant\n%s", strings.Join(got, "\n"), strings.Join(want, "\n"))
	}

	// The old name-keyed form has no slug.
	if err := os.WriteFile(path, []byte("whatsapp:\n  from: catalog\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	if _, err := runCLI(t, client, "connector", "apply", "--file", path); err == nil || !strings.Contains(err.Error(), "slug") {
		t.Fatalf("name-keyed file err = %v", err)
	}
}

// TestConnectorLinkCommands proves check-link prints the report and exits 1
// when the link cannot install, add <link> asks before the install, and
// --check-only installs nothing.
func TestConnectorLinkCommands(t *testing.T) {
	var got []string
	canInstall := true
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		b, _ := io.ReadAll(r.Body)
		got = append(got, r.URL.Path+" "+string(b))
		w.Header().Set("Content-Type", "application/json")
		if r.URL.Path == "/v1/connectors/install" {
			_, _ = w.Write([]byte(`{"id":"con_01k6abcdefghjkmnpqrstvwxyz","slug":"vitally"}`))
			return
		}
		fmt.Fprintf(w, `{"id":"chk_1","url":"https://github.com/acme/tools/tree/main/vitally",
			"source":{"repo":"acme/tools","path":"vitally","ref":"main","commit":"3f2a"},
			"entry":{"name":"vitally","version":"0.1.0"},"can_install":%t,
			"results":[{"group":"manifest","check":"schema","status":"pass","message":"The settings file is valid."}]}`, canInstall)
	}))
	t.Cleanup(srv.Close)
	client := &APIClient{base: srv.URL, httpClient: srv.Client()}
	link := "acme/tools/vitally"

	out, err := runCLI(t, client, "connector", "check-link", link)
	if err != nil || !strings.Contains(out, "vitally") || !strings.Contains(out, "3f2a") || !strings.Contains(out, "The settings file is valid.") {
		t.Fatalf("check-link %v: %s", err, out)
	}
	out, err = runCLIWithInput(t, client, "n\n", "connector", "add", link)
	if err == nil || !strings.Contains(out, "Trebi did not review this connector. It runs on this computer. Install? [y/N]") {
		t.Fatalf("no at the prompt %v: %s", err, out)
	}
	got = nil
	if _, err := runCLI(t, client, "connector", "add", link, "--check-only"); err != nil || len(got) != 1 {
		t.Fatalf("check-only %v: %q", err, got)
	}
	got = nil
	out, err = runCLIWithInput(t, client, "y\n", "connector", "add", link, "--force", "--slug", "vitally")
	if err != nil || len(got) != 2 || !strings.Contains(out, "connection vitally added") {
		t.Fatalf("yes at the prompt %v: %s", err, out)
	}
	if want := `{"force":true,"slug":"vitally","source":{"url":"acme/tools/vitally","check_id":"chk_1"}}`; !sameJSON(strings.TrimPrefix(got[1], "/v1/connectors/install "), want) {
		t.Fatalf("install body %q", got[1])
	}
	if _, err := runCLI(t, client, "connector", "add", "whatsapp", "--force"); err == nil {
		t.Fatal("--force on a catalog type must fail")
	}

	canInstall = false
	code := captureExit(t)
	_, _ = runCLI(t, client, "connector", "check-link", link, "--json")
	if *code != 1 {
		t.Fatalf("check-link exit %d, want 1", *code)
	}
	got = nil
	*code = 0
	_, _ = runCLI(t, client, "connector", "add", link, "--yes")
	if *code != 1 || len(got) != 1 {
		t.Fatalf("add of a failed check: exit %d, requests %q", *code, got)
	}
}

func TestConnectorLoginFollowsSteps(t *testing.T) {
	var submitted string
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.Method + " " + r.URL.Path {
		case "POST /v1/connectors/wa/login":
			w.Header().Set("Content-Type", "application/json")
			_, _ = w.Write([]byte(`{"flow_id":"f1","instance":"wa","step":{"kind":"qr","data":"QRDATA"}}`))
		case "GET /v1/connectors/wa/login/f1":
			w.Header().Set("Content-Type", "text/event-stream")
			_, _ = io.WriteString(w, "event: ready\ndata: {}\n\n"+
				"event: step\ndata: {\"flow_id\":\"f1\",\"step\":{\"kind\":\"qr\",\"data\":\"QRDATA\"}}\n\n"+
				"event: step\ndata: {\"flow_id\":\"f1\",\"step\":{\"kind\":\"input\",\"fields\":[{\"name\":\"code\",\"label\":\"Code\"}]}}\n\n"+
				"event: done\ndata: {\"flow_id\":\"f1\",\"done\":{\"flow_id\":\"f1\",\"ok\":true,\"account\":{\"id\":\"+1555\"}}}\n\n")
		case "POST /v1/connectors/wa/login/f1":
			b, _ := io.ReadAll(r.Body)
			submitted = string(b)
			w.Header().Set("Content-Type", "application/json")
			_, _ = w.Write([]byte(`{}`))
		default:
			http.NotFound(w, r)
		}
	}))
	t.Cleanup(srv.Close)
	client := &APIClient{base: srv.URL, httpClient: srv.Client()}
	out, err := runCLIWithInput(t, client, "123456\n", "connector", "login", "wa")
	if err != nil {
		t.Fatal(err)
	}
	for _, want := range []string{"Scan this code with the app:", "█", "Code: ", "logged in as +1555"} {
		if !strings.Contains(out, want) {
			t.Fatalf("output missing %q:\n%s", want, out)
		}
	}
	if submitted != `{"fields":{"code":"123456"}}` {
		t.Fatalf("submit %s", submitted)
	}
}

func TestConnectorSessionRequests(t *testing.T) {
	var got []string
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		b, _ := io.ReadAll(r.Body)
		got = append(got, r.Method+" "+r.URL.RequestURI()+" "+string(b))
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(`{"override":{"patch":{"x":1}}}`))
	}))
	t.Cleanup(srv.Close)
	client := &APIClient{base: srv.URL, httpClient: srv.Client()}
	runs := [][]string{
		{"connector", "rooms", "wa", "--query", "fam"},
		{"connector", "threads", "wa", "r1"},
		{"connector", "bind", "wa", "r1", "--workspace", "ws1", "--operator", "triage"},
		{"connector", "logout", "wa"},
		{"connector", "restart", "wa"},
		{"connector", "override", "set", "wa", "--workspace", "ws1", "--disabled"},
	}
	for _, args := range runs {
		if _, err := runCLI(t, client, args...); err != nil {
			t.Fatalf("%v: %v", args, err)
		}
	}
	want := []string{
		"GET /v1/connectors/wa/rooms?q=fam ",
		"GET /v1/connectors/wa/rooms/r1/threads ",
		`POST /v1/connectors/wa/rooms/r1/bind {"operator":"triage","workspace":"ws1"}`,
		"POST /v1/connectors/wa/logout {}",
		"POST /v1/connectors/wa/restart ",
		"GET /v1/workspaces/ws1/connectors/wa ",
		`PUT /v1/workspaces/ws1/connectors/wa {"disabled":true,"patch":{"x":1}}`,
	}
	for i, w := range want {
		if i >= len(got) || strings.TrimSpace(got[i]) != strings.TrimSpace(w) {
			t.Fatalf("request %d = %q, want %q (all %q)", i, got, w, got)
		}
	}
	// A connection is one ref: the instance flag is gone.
	for _, args := range [][]string{
		{"connector", "threads", "wa", "r1", "--instance", "wa@ws1"},
		{"connector", "restart", "wa", "--instance", "wa@ws1"},
		{"connector", "override", "set", "wa", "--workspace", "ws1", "--input", "B=2"},
	} {
		if _, err := runCLI(t, client, args...); err == nil {
			t.Errorf("%v: want a flag error", args)
		}
	}
}

func TestWorkspaceRemoveClearsSticky(t *testing.T) {
	dir := t.TempDir()
	home.SetBase(dir)
	t.Cleanup(func() { home.SetBase("") })
	if err := home.EnsureDirs(); err != nil {
		t.Fatal(err)
	}
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method != "DELETE" {
			http.NotFound(w, r)
			return
		}
		w.WriteHeader(200)
		_, _ = w.Write([]byte(`{"deleted":"ws1"}`))
	}))
	t.Cleanup(srv.Close)
	client := &APIClient{base: srv.URL, httpClient: srv.Client()}

	st1 := StickyContext{WorkspaceID: "ws1", Name: "one"}
	if err := st1.Save(); err != nil {
		t.Fatal(err)
	}
	if _, err := runCLI(t, client, "workspace", "remove", "--force", "ws1"); err != nil {
		t.Fatal(err)
	}
	st, err := LoadStickyContext()
	if err != nil {
		t.Fatal(err)
	}
	if st != nil {
		t.Fatalf("sticky should be cleared, got %+v", st)
	}

	st2 := StickyContext{WorkspaceID: "ws-other", Name: "other"}
	if err := st2.Save(); err != nil {
		t.Fatal(err)
	}
	if _, err := runCLI(t, client, "workspace", "remove", "--force", "ws1"); err != nil {
		t.Fatal(err)
	}
	st, err = LoadStickyContext()
	if err != nil || st == nil || st.WorkspaceID != "ws-other" {
		t.Fatalf("other sticky lost: %+v %v", st, err)
	}
}

func TestRulesTestEventFileAndStdin(t *testing.T) {
	var gotBody string
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		b, _ := io.ReadAll(r.Body)
		gotBody = string(b)
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(`{"matched":true,"vars":{"k":"v"},"error":""}`))
	}))
	t.Cleanup(srv.Close)
	client := &APIClient{base: srv.URL, httpClient: srv.Client()}
	f := filepath.Join(t.TempDir(), "ev.json")
	if err := os.WriteFile(f, []byte(`{"type":"mail"}`), 0o644); err != nil {
		t.Fatal(err)
	}
	out, err := runCLI(t, client, "rules", "test", "--match", "true", "--event-file", f)
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(gotBody, `"type":"mail"`) || !strings.Contains(out, "matched=true") {
		t.Fatalf("file path out=%q body=%s", out, gotBody)
	}

	old := os.Stdin
	r, w, err := os.Pipe()
	if err != nil {
		t.Fatal(err)
	}
	_, _ = w.Write([]byte(`{"type":"stdin"}`))
	_ = w.Close()
	os.Stdin = r
	t.Cleanup(func() { os.Stdin = old })
	out, err = runCLI(t, client, "rules", "test", "--match", "true")
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(gotBody, `"type":"stdin"`) {
		t.Fatalf("stdin body %s", gotBody)
	}
	_ = out
}

func TestWorkspaceFlagResolvesName(t *testing.T) {
	var gotJobsQ string
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		switch r.URL.Path {
		case "/v1/workspaces":
			_, _ = w.Write([]byte(`{"workspaces":[{"id":"ws_ops","name":"ops"},{"id":"ws_stg","name":"staging"}]}`))
		case "/v1/jobs":
			gotJobsQ = r.URL.Query().Get("workspace")
			_, _ = w.Write([]byte(`{"jobs":[{"name":"report","kind":"job","workspace_id":"ws_stg"}]}`))
		default:
			http.NotFound(w, r)
		}
	}))
	t.Cleanup(srv.Close)
	client := &APIClient{base: srv.URL, httpClient: srv.Client()}
	if _, err := runCLI(t, client, "-w", "staging", "job", "list", "--json"); err != nil {
		t.Fatal(err)
	}
	if gotJobsQ != "ws_stg" {
		t.Fatalf("workspace query %q want ws_stg", gotJobsQ)
	}
}

func TestSecretSetFromFile(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "key.txt")
	if err := os.WriteFile(path, []byte("sk-from-file\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	var gotBody string
	client := secretServer(t, &gotBody)
	if _, err := runCLI(t, client, "secret", "set", "--from-file", path, "eval_api_key"); err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(gotBody, `"value":"sk-from-file"`) {
		t.Fatalf("body %s", gotBody)
	}
}

func TestSecretSetFromFileStdin(t *testing.T) {
	var gotBody string
	client := secretServer(t, &gotBody)
	if _, err := runCLIWithInput(t, client, "sk-from-stdin\n", "secret", "set", "--from-file", "-", "--source", "bitwarden", "--folder", "Dev", "--field", "password", "eval_api_key"); err != nil {
		t.Fatal(err)
	}
	for _, want := range []string{`"value":"sk-from-stdin"`, `"source":"bitwarden"`, `"folder":"Dev"`, `"field":"password"`} {
		if !strings.Contains(gotBody, want) {
			t.Fatalf("body %s lacks %s", gotBody, want)
		}
	}
}

func TestSecretSetRefusesPositional(t *testing.T) {
	var gotBody string
	client := secretServer(t, &gotBody)
	_, err := runCLI(t, client, "secret", "set", "eval_api_key", "sk-on-the-line")
	if err == nil || !strings.Contains(err.Error(), "takes no value") {
		t.Fatalf("positional value: %v", err)
	}
	// Piped stdin with no --from-file gives the same error.
	_, err = runCLIWithInput(t, client, "sk-piped\n", "secret", "set", "eval_api_key")
	if err == nil || !strings.Contains(err.Error(), "--from-file -") {
		t.Fatalf("piped stdin: %v", err)
	}
	if gotBody != "" {
		t.Fatalf("a request went out: %s", gotBody)
	}
}

func TestSecretRequest(t *testing.T) {
	var seen []string
	var bodies []string
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		b, _ := io.ReadAll(r.Body)
		seen = append(seen, r.Method+" "+r.URL.Path)
		bodies = append(bodies, string(b))
		w.Header().Set("Content-Type", "application/json")
		switch r.URL.Path {
		case "/v1/secrets/requests":
			w.WriteHeader(http.StatusCreated)
			_, _ = w.Write([]byte(`{"name":"API_KEY","request_id":"01R","state":"waiting"}`))
		default:
			_, _ = w.Write([]byte(`{"actions":[{"action":"set","state":"ask","default":"ask","fixed":false},{"action":"reveal","state":"off","default":"off","fixed":true}]}`))
		}
	}))
	t.Cleanup(srv.Close)
	client := &APIClient{base: srv.URL, httpClient: srv.Client()}
	out, err := runCLI(t, client, "secret", "request", "API_KEY", "--reason", "to call the API", "--source", "bitwarden")
	if err != nil || !strings.Contains(out, "Waiting for the user to type API_KEY in the Inbox.") {
		t.Fatalf("request: %v %q", err, out)
	}
	for _, want := range []string{`"name":"API_KEY"`, `"reason":"to call the API"`, `"source":"bitwarden"`} {
		if !strings.Contains(bodies[0], want) {
			t.Fatalf("body %s lacks %s", bodies[0], want)
		}
	}
	if _, err := runCLI(t, client, "secret", "request", "API_KEY"); err == nil || !strings.Contains(err.Error(), "--reason") {
		t.Fatalf("no reason: %v", err)
	}
	out, err = runCLI(t, client, "secret", "actions", "trebi")
	if err != nil || !strings.Contains(out, "reveal") || !strings.Contains(out, "off (fixed)") {
		t.Fatalf("actions: %v %q", err, out)
	}
	if _, err := runCLI(t, client, "secret", "action", "trebi", "set", "on"); err != nil {
		t.Fatal(err)
	}
	if _, err := runCLI(t, client, "secret", "folders", "bitwarden", "Dev", "Ops"); err != nil {
		t.Fatal(err)
	}
	last := len(seen) - 1
	if seen[last] != "PUT /v1/secrets/sources/bitwarden/folders" || !strings.Contains(bodies[last], `"folders":["Dev","Ops"]`) {
		t.Fatalf("folders: %v %v", seen, bodies)
	}
	if seen[last-1] != "PUT /v1/secrets/sources/trebi/actions/set" || !strings.Contains(bodies[last-1], `"state":"on"`) {
		t.Fatalf("action: %v %v", seen, bodies)
	}
	t.Setenv("TREBI_RUN_TOKEN", "tok")
	if _, err := runCLI(t, client, "secret", "action", "trebi", "set", "on"); err == nil {
		t.Fatal("a run changed an action state")
	}
}

func TestSecretListTableJSON(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(`{"items":[{"name":"alpha","source":"trebi","source_title":"Trebi","ref":"alpha","where":"this machine","used_by":2},` +
			`{"name":"beta","source":"bitwarden","source_title":"Bitwarden","ref":"Dev/Beta#password","where":"Dev/Beta#password","used_by":0,"last_used":"2026-11-01T10:00:00Z"}],"total":3,"next_cursor":"tok"}`))
	}))
	t.Cleanup(srv.Close)
	client := &APIClient{base: srv.URL, httpClient: srv.Client()}
	out, err := runCLI(t, client, "secret", "list", "--json")
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(out, `"items"`) {
		t.Fatalf("%q", out)
	}
	out, err = runCLI(t, client, "secret", "list")
	if err != nil {
		t.Fatal(err)
	}
	for _, want := range []string{"COMES FROM", "USED BY", "LAST USED", "Bitwarden: Dev/Beta#password", "next: tok"} {
		if !strings.Contains(out, want) {
			t.Fatalf("table lacks %q:\n%s", want, out)
		}
	}
}

func TestConfigShowUsesAPIEntries(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/v1/config" {
			http.NotFound(w, r)
			return
		}
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(`{"config":{},"entries":[
			{"key":"defaults.command","value":"grok","source":"config","default":"claude","description":"Default harness CLI when a job omits command"},
			{"key":"terminal","value":"Ghostty","source":"config","default":"Terminal","description":"macOS app"}
		]}`))
	}))
	t.Cleanup(srv.Close)
	client := &APIClient{base: srv.URL, httpClient: srv.Client()}

	out, err := runCLI(t, client, "config", "show")
	if err != nil {
		t.Fatal(err)
	}
	// Server values win over anything in the local file.
	for _, want := range []string{"SOURCE", "DEFAULT", "DESCRIPTION", "grok", "Ghostty", "claude"} {
		if !strings.Contains(out, want) {
			t.Fatalf("missing %q in:\n%s", want, out)
		}
	}

	// --key filters the same entry list.
	out, err = runCLI(t, client, "config", "show", "--key", "terminal")
	if err != nil {
		t.Fatal(err)
	}
	if strings.Contains(out, "defaults.command") || !strings.Contains(out, "Ghostty") {
		t.Fatalf("filter: %s", out)
	}
}

func TestFileListAndPut(t *testing.T) {
	var gotMethod, gotPath string
	var gotBody []byte
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		gotMethod, gotPath = r.Method, r.URL.Path
		gotBody, _ = io.ReadAll(r.Body)
		w.Header().Set("Content-Type", "application/json")
		switch {
		case r.URL.Path == "/v1/workspaces":
			_, _ = w.Write([]byte(`{"workspaces":[{"id":"ws1","name":"one"}]}`))
		case r.Method == "GET" && strings.Contains(r.URL.Path, "/files"):
			_, _ = w.Write([]byte(`{"files":[{"path":"a.py","size_bytes":3,"mtime":"2026-08-28T14:00:00Z"}],"truncated":false}`))
		case r.Method == "PUT":
			w.WriteHeader(201)
			_, _ = w.Write([]byte(`{"path":"a.py","hash":"abc","size_bytes":3,"created":true}`))
		default:
			http.NotFound(w, r)
		}
	}))
	t.Cleanup(srv.Close)
	client := &APIClient{base: srv.URL, httpClient: srv.Client()}
	out, err := runCLI(t, client, "file", "list", "--json")
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(out, `"a.py"`) {
		t.Fatalf("list: %s", out)
	}
	out, err = runCLI(t, client, "file", "put", "a.py")
	if err != nil {
		t.Fatal(err)
	}
	if gotMethod != "PUT" || !strings.HasSuffix(gotPath, "/files/a.py") {
		t.Fatalf("put %s %s body=%q out=%s", gotMethod, gotPath, gotBody, out)
	}
}

func TestFlagsAfterPositional(t *testing.T) {
	var gotPath, gotRawQuery string
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		gotPath, gotRawQuery = r.URL.Path, r.URL.RawQuery
		w.Header().Set("Content-Type", "application/json")
		switch r.URL.Path {
		case "/v1/jobs/report/memory":
			_, _ = w.Write([]byte(`{"content":"ledger text","entries":[]}`))
		case "/v1/jobs/report":
			_, _ = w.Write([]byte(`{"name":"report","workspace_id":"staging"}`))
		default:
			http.NotFound(w, r)
		}
	}))
	t.Cleanup(srv.Close)
	client := &APIClient{base: srv.URL, httpClient: srv.Client()}

	out, err := runCLI(t, client, "job", "memory", "show", "report", "--json")
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(out, `"content": "ledger text"`) {
		t.Fatalf("expected JSON (--json after name); got %q", out)
	}

	out, err = runCLI(t, client, "job", "show", "report", "-w", "staging")
	if err != nil {
		t.Fatal(err)
	}
	if gotPath != "/v1/jobs/report" || !strings.Contains(gotRawQuery, "workspace=staging") {
		t.Fatalf("expected -w after name; path %s query %s out %s", gotPath, gotRawQuery, out)
	}
}

func TestWorkspaceMoveHitsPostRoute(t *testing.T) {
	dir := t.TempDir()
	home.SetBase(dir)
	t.Cleanup(func() { home.SetBase("") })
	if err := home.EnsureDirs(); err != nil {
		t.Fatal(err)
	}
	var gotMethod, gotPath, gotBody, gotQuery string
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		gotMethod, gotPath, gotQuery = r.Method, r.URL.Path, r.URL.RawQuery
		b, _ := io.ReadAll(r.Body)
		gotBody = string(b)
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(`{"id":"ws1","name":"ops","path":"/tmp/dest","rewritten":["alpha/JOB.md"]}`))
	}))
	t.Cleanup(srv.Close)
	client := &APIClient{base: srv.URL, httpClient: srv.Client()}

	if _, err := runCLI(t, client, "workspace", "move", "ops", "/tmp/dest"); err == nil {
		t.Fatal("want confirm error without --force")
	}
	out, err := runCLI(t, client, "workspace", "move", "ops", "/tmp/dest", "--force")
	if err != nil {
		t.Fatal(err)
	}
	if gotMethod != "POST" || gotPath != "/v1/workspaces/ops/move" {
		t.Fatalf("%s %s", gotMethod, gotPath)
	}
	if !strings.Contains(gotQuery, "confirm=1") {
		t.Fatalf("query %s", gotQuery)
	}
	if !strings.Contains(gotBody, `"path":"/tmp/dest"`) {
		t.Fatalf("body %s", gotBody)
	}
	if !strings.Contains(out, "moved") || !strings.Contains(out, "/tmp/dest") {
		t.Fatalf("out %q", out)
	}

	gotQuery = ""
	if _, err := runCLI(t, client, "workspace", "move", "ops", "/tmp/dest", "--dry-run"); err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(gotQuery, "confirm=1") || !strings.Contains(gotBody, `"dry_run":true`) {
		t.Fatalf("dry-run query=%s body=%s", gotQuery, gotBody)
	}
}

func TestEventListAfterFollow(t *testing.T) {
	var gotQuery string
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		gotQuery = r.URL.RawQuery
		if r.URL.Query().Get("follow") == "1" {
			w.Header().Set("Content-Type", "application/x-ndjson")
			_, _ = w.Write([]byte("{\"keepalive\":true}\n{\"id\":\"01B\",\"connector\":\"feed\"}\n{\"id\":\"01C\",\"connector\":\"feed\"}\n"))
			return
		}
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(`{"events":[{"id":"01B"}],"next_after":"01B"}`))
	}))
	t.Cleanup(srv.Close)
	client := &APIClient{base: srv.URL, httpClient: srv.Client()}

	out, err := runCLI(t, client, "event", "list", "--after", "01A", "--follow", "--connector", "feed", "--json")
	if err != nil {
		t.Fatal(err)
	}
	if gotQuery != "after=01A&connector=feed&follow=1&limit=50" {
		t.Fatalf("query %q", gotQuery)
	}
	if out != "{\"id\":\"01B\",\"connector\":\"feed\"}\n{\"id\":\"01C\",\"connector\":\"feed\"}\n" {
		t.Fatalf("follow output %q", out)
	}
	out, err = runCLI(t, client, "event", "list", "--after", "01A", "--json")
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(out, `"next_after": "01B"`) {
		t.Fatalf("after output %q", out)
	}
}

const cliExecValue = "cli-exec-value-12345"

// execServer plays the daemon for secret exec. posts answers each POST in
// order, and polls answers each GET in order.
type execServer struct {
	posts, polls []string
	bodies       []string
	paths        []string
}

func (e *execServer) start(t *testing.T) *APIClient {
	t.Helper()
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		b, _ := io.ReadAll(r.Body)
		e.bodies = append(e.bodies, string(b))
		e.paths = append(e.paths, r.Method+" "+r.URL.RequestURI())
		w.Header().Set("Content-Type", "application/json")
		queue := &e.posts
		if r.Method == "GET" {
			queue = &e.polls
		}
		reply := (*queue)[0]
		if len(*queue) > 1 {
			*queue = (*queue)[1:]
		}
		code, body, _ := strings.Cut(reply, " ")
		n, _ := strconv.Atoi(code)
		w.WriteHeader(n)
		_, _ = w.Write([]byte(body))
	}))
	t.Cleanup(srv.Close)
	return &APIClient{base: srv.URL, httpClient: srv.Client()}
}

// fakeExec records the process replacement instead of doing it.
type fakeExec struct {
	path string
	argv []string
	env  []string
	n    int
}

func (f *fakeExec) exec(path string, argv, env []string) error {
	f.n++
	f.path, f.argv, f.env = path, argv, env
	return nil
}

func TestSecretExecRunsCommandWithValues(t *testing.T) {
	t.Setenv("TOK", "old")
	srv := &execServer{posts: []string{`200 {"env":{"TOK":"` + cliExecValue + `","GH_TOKEN":"` + cliExecValue + `"}}`}}
	fe := &fakeExec{}
	out, err := runCLIOptions(t, srv.start(t), Options{Exec: fe.exec}, "",
		"secret", "exec", "TOK=EXEC_KEY", "GH_TOKEN", "--reason", "deploy", "--", "sh", "-c", "echo hi", "--version")
	if err != nil || out != "" || fe.n != 1 {
		t.Fatalf("%v %q n=%d", err, out, fe.n)
	}
	if !strings.HasSuffix(fe.path, "/sh") || strings.Join(fe.argv, " ") != "sh -c echo hi --version" {
		t.Fatalf("command: %q %v", fe.path, fe.argv)
	}
	if got := strings.Join(fe.env, "\n"); strings.Contains(got, "TOK=old") || !strings.Contains(got, "TOK="+cliExecValue) || !strings.Contains(got, "GH_TOKEN="+cliExecValue) {
		t.Fatal("env does not carry the secrets over the old value")
	}
	for _, want := range []string{`"TOK":"EXEC_KEY"`, `"GH_TOKEN":"GH_TOKEN"`, `"reason":"deploy"`} {
		if !strings.Contains(srv.bodies[0], want) {
			t.Fatalf("body %s lacks %s", srv.bodies[0], want)
		}
	}
}

func TestSecretExecWaitsForTheUser(t *testing.T) {
	srv := &execServer{
		posts: []string{`202 {"state":"pending","request_id":"01R"}`, `200 {"env":{"A":"` + cliExecValue + `"}}`},
		polls: []string{`200 {"state":"pending"}`, `200 {"state":"allowed"}`},
	}
	fe := &fakeExec{}
	out, err := runCLIOptions(t, srv.start(t), Options{Exec: fe.exec}, "", "secret", "exec", "A=EXEC_KEY", "--", "sh")
	if err != nil || fe.n != 1 {
		t.Fatalf("%v n=%d", err, fe.n)
	}
	if strings.TrimSpace(out) != "Waiting for the user to allow EXEC_KEY in the Inbox." || strings.Contains(out, cliExecValue) {
		t.Fatalf("out %q", out)
	}
	if !strings.HasPrefix(srv.paths[1], "GET /v1/secrets/exec/01R?wait_ms=") || len(srv.paths) != 4 {
		t.Fatalf("calls: %v", srv.paths)
	}
}

func TestSecretExecTimeoutExits75(t *testing.T) {
	code := captureExit(t)
	srv := &execServer{posts: []string{`202 {"state":"pending","request_id":"01R"}`}, polls: []string{`200 {"state":"pending"}`}}
	fe := &fakeExec{}
	out, _ := runCLIOptions(t, srv.start(t), Options{Exec: fe.exec}, "", "secret", "exec", "EXEC_KEY", "--wait", "1ms", "--", "sh")
	if *code != 75 || fe.n != 0 || strings.Contains(out, cliExecValue) {
		t.Fatalf("code=%d n=%d out=%q", *code, fe.n, out)
	}
}

func TestSecretExecDeclinedAndErrors(t *testing.T) {
	srv := &execServer{posts: []string{`202 {"state":"pending","request_id":"01R"}`}, polls: []string{`200 {"state":"declined"}`}}
	fe := &fakeExec{}
	client := srv.start(t)
	_, err := runCLIOptions(t, client, Options{Exec: fe.exec}, "", "secret", "exec", "EXEC_KEY", "--", "sh")
	if err == nil || !strings.Contains(err.Error(), "the user declined EXEC_KEY") || fe.n != 0 {
		t.Fatalf("declined: %v n=%d", err, fe.n)
	}
	srv.posts = []string{`403 {"error":{"code":"secret_action_off","message":"Trebi does not let agents use secrets"}}`}
	if _, err = runCLIOptions(t, client, Options{Exec: fe.exec}, "", "secret", "exec", "EXEC_KEY", "--", "sh"); err == nil || !strings.Contains(err.Error(), "secret_action_off") || fe.n != 0 {
		t.Fatalf("off: %v n=%d", err, fe.n)
	}
}

// runCLIOptions runs the CLI with opts.
func runCLIOptions(t *testing.T, client *APIClient, opts Options, input string, args ...string) (string, error) {
	t.Helper()
	var buf bytes.Buffer
	app := NewApp(opts)
	if input != "" {
		app.Reader = strings.NewReader(input)
	}
	app.Writer = &buf
	app.ErrWriter = &buf
	prev := app.Before
	app.Before = func(ctx context.Context, c *cli.Command) (context.Context, error) {
		if prev != nil {
			ctx, _ = prev(ctx, c)
		}
		st := appStateFor(c)
		st.client = client
		if client == nil {
			st.client = nil
			st.clientErr = fmt.Errorf("API client is not configured")
		} else {
			st.clientErr = nil
		}
		return ctx, nil
	}
	err := app.Run(context.Background(), append([]string{"trebi"}, args...))
	return buf.String(), err
}

func secretServer(t *testing.T, got *string) *APIClient {
	t.Helper()
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method != "PUT" || r.URL.Path != "/v1/secrets/eval_api_key" {
			http.NotFound(w, r)
			return
		}
		b, _ := io.ReadAll(r.Body)
		*got = string(b)
		w.WriteHeader(http.StatusOK)
		_, _ = w.Write([]byte(`{"name":"eval_api_key","source":"trebi","ref":"eval_api_key"}`))
	}))
	t.Cleanup(srv.Close)
	return &APIClient{base: srv.URL, httpClient: srv.Client()}
}

func runCLI(t *testing.T, client *APIClient, args ...string) (string, error) {
	t.Helper()
	return runCLIWithInput(t, client, "", args...)
}

// runCLIWithInput runs the CLI with stdin set to input.
func runCLIWithInput(t *testing.T, client *APIClient, input string, args ...string) (string, error) {
	t.Helper()
	return runCLIOptions(t, client, Options{}, input, args...)
}
