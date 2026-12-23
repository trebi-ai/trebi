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
	"regexp"
	"slices"
	"strconv"
	"strings"
	"sync/atomic"
	"testing"
	"time"
	"unicode/utf8"

	config "github.com/trebi-ai/trebi/internal/config"
	"github.com/trebi-ai/trebi/internal/home"
	"github.com/urfave/cli/v3"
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

// TestRunsChildPlace: runs show says where a child run stands and what the
// Prompt steps of a steps run cost. runs list --parent lists the children.
func TestRunsChildPlace(t *testing.T) {
	var query string
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		switch r.URL.Path {
		case "/v1/runs/01CHILD":
			_, _ = w.Write([]byte(`{"id":"01CHILD","status":"complete","role":"step","parent_run_id":"01PARENT","parent_step_id":"triage"}`))
		case "/v1/runs/01PARENT":
			_, _ = w.Write([]byte(`{"id":"01PARENT","status":"complete","runtime":"steps","step_cost_usd":0.125}`))
		case "/v1/runs":
			query = r.URL.Query().Get("parent")
			_, _ = w.Write([]byte(`{"runs":[{"id":"01CHILD","job":"ops/triage","status":"complete"}]}`))
		default:
			http.NotFound(w, r)
		}
	}))
	t.Cleanup(srv.Close)
	client := &APIClient{base: srv.URL, httpClient: srv.Client()}
	for _, tc := range []struct{ id, want string }{
		{"01CHILD", "step: triage of run 01PARENT\n"},
		{"01PARENT", "prompt steps cost: $0.1250\n"},
	} {
		out, err := runCLI(t, client, "runs", "show", tc.id)
		if err != nil || !strings.HasPrefix(out, tc.want) || !strings.Contains(out, `"id": "`+tc.id+`"`) {
			t.Fatalf("runs show %s = %q, %v; want %q then the JSON", tc.id, out, err, tc.want)
		}
	}
	out, err := runCLI(t, client, "runs", "list", "--parent", "01PARENT")
	if err != nil || query != "01PARENT" || !strings.Contains(out, "01CHILD") {
		t.Fatalf("runs list --parent: query %q out %q err %v", query, out, err)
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

func TestRunsTranscript(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method != "GET" || r.URL.Path != "/v1/runs/01ABC/transcript" {
			http.NotFound(w, r)
			return
		}
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(`{"run_id":"01ABC","turns":[{"role":"assistant","text":"hi"}]}`))
	}))
	t.Cleanup(srv.Close)
	client := &APIClient{base: srv.URL, httpClient: srv.Client()}
	out, err := runCLI(t, client, "runs", "transcript", "01ABC")
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(out, `"run_id": "01ABC"`) {
		t.Fatalf("out %q", out)
	}
}

func TestRunsTurnsTable(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		switch r.URL.Path {
		case "/v1/runs/01ABC/turns":
			_, _ = w.Write([]byte(`{"turns":[
				{"n":1,"reason":"manual","status":"complete","end_reason":"result","started_at":"2026-09-30T12:00:00Z","duration_ms":61000,"session_id":"sess-a","tokens":{"cost_usd":0.0123}},
				{"n":2,"reason":"request","status":"running","started_at":"2026-09-30T14:00:00Z","session_id":"sess-a","tokens":{}}]}`))
		case "/v1/runs":
			_, _ = w.Write([]byte(`{"runs":[{"id":"01ABC","job":"demo","status":"complete","turn_count":2}]}`))
		default:
			http.NotFound(w, r)
		}
	}))
	t.Cleanup(srv.Close)
	client := &APIClient{base: srv.URL, httpClient: srv.Client()}

	out, err := runCLI(t, client, "runs", "turns", "01ABC")
	if err != nil {
		t.Fatal(err)
	}
	for _, want := range []string{"TURN", "REASON", "SESSION", "manual", "request", "1m1s", "0.0123", "sess-a"} {
		if !strings.Contains(strings.ToUpper(out), strings.ToUpper(want)) {
			t.Fatalf("turns table lacks %q:\n%s", want, out)
		}
	}
	if strings.Index(out, "manual") > strings.Index(out, "request") {
		t.Fatalf("turns out of order:\n%s", out)
	}

	out, err = runCLI(t, client, "runs", "turns", "--json", "01ABC")
	if err != nil {
		t.Fatal(err)
	}
	var body struct {
		Turns []map[string]any `json:"turns"`
	}
	if err := json.Unmarshal([]byte(out), &body); err != nil || len(body.Turns) != 2 {
		t.Fatalf("turns json %q err %v", out, err)
	}

	out, err = runCLI(t, client, "runs", "list")
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(strings.ToUpper(out), "TURNS") || !strings.Contains(out, "2") {
		t.Fatalf("runs list lacks the turns column:\n%s", out)
	}
}

func TestRunsMessageJoinAndError(t *testing.T) {

	var gotBody string
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method != "POST" || !strings.HasSuffix(r.URL.Path, "/message") {
			t.Errorf("unexpected %s %s", r.Method, r.URL.Path)
			http.NotFound(w, r)
			return
		}
		b, _ := io.ReadAll(r.Body)
		gotBody = string(b)
		w.WriteHeader(http.StatusOK)
		_, _ = w.Write([]byte(`{"ok":true}`))
	}))
	t.Cleanup(srv.Close)
	client := &APIClient{base: srv.URL, httpClient: srv.Client()}
	if _, err := runCLI(t, client, "runs", "message", "01ABC", "deploy", "the", "branch"); err != nil {
		t.Fatal(err)
	}
	if gotBody != `{"text":"deploy the branch"}` {
		t.Fatalf("body %s", gotBody)
	}

	srv400 := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(http.StatusBadRequest)
		_, _ = w.Write([]byte(`{"error":{"code":"validation","message":"not running"}}`))
	}))
	t.Cleanup(srv400.Close)
	c400 := &APIClient{base: srv400.URL, httpClient: srv400.Client()}
	_, err := runCLI(t, c400, "runs", "message", "01ABC", "hi")
	if err == nil || !strings.Contains(err.Error(), "not running") {
		t.Fatalf("want server message, got %v", err)
	}
}

func TestJobListKind(t *testing.T) {

	var jobsHits, wsHits atomic.Int32
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		switch {
		case r.URL.Path == "/v1/jobs":
			jobsHits.Add(1)
			_, _ = w.Write([]byte(`{"jobs":[{"name":"demo","kind":"job","workspace_id":"ws1","harness":"claude","active":true},{"name":"cmo","kind":"agent","workspace_id":"ws1"}]}`))
		case r.URL.Path == "/v1/workspaces":
			wsHits.Add(1)
			_, _ = w.Write([]byte(`{"workspaces":[{"id":"ws1","name":"one"},{"id":"ws2","name":"two"}]}`))
		default:
			http.NotFound(w, r)
		}
	}))
	t.Cleanup(srv.Close)
	client := &APIClient{base: srv.URL, httpClient: srv.Client()}

	out, err := runCLI(t, client, "job", "list")
	if err != nil {
		t.Fatal(err)
	}
	if strings.Contains(out, "cmo") {
		t.Fatalf("default kind=job leaked agent rows: %q", out)
	}
	if strings.Contains(out, "KIND") {
		t.Fatalf("kind column present for default: %q", out)
	}

	jobsHits.Store(0)
	wsHits.Store(0)
	out, err = runCLI(t, client, "job", "list", "--kind", "all")
	if err != nil {
		t.Fatal(err)
	}
	if jobsHits.Load() == 0 {
		t.Fatal("--kind all should hit /v1/jobs")
	}
	if !strings.Contains(strings.ToUpper(out), "KIND") {
		t.Fatalf("kind column missing for --kind all: %q", out)
	}

	if _, err = runCLI(t, client, "job", "list", "--kind", "assistant"); err == nil {
		t.Fatal("assistant must no longer be a job list kind")
	}
	_, err = runCLI(t, client, "job", "list", "--kind", "bogus")
	if err == nil {
		t.Fatal("bogus kind")
	}
}

func TestJobListKindBogusNoHTTP(t *testing.T) {

	var called atomic.Bool
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		called.Store(true)
		w.WriteHeader(200)
	}))
	t.Cleanup(srv.Close)
	client := &APIClient{base: srv.URL, httpClient: srv.Client()}
	if _, err := runCLI(t, client, "job", "list", "--kind", "bogus"); err == nil {
		t.Fatal("expected usage error")
	}
	if called.Load() {
		t.Fatal("HTTP request made")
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

func TestRenderConnectorLog(t *testing.T) {
	t.Parallel()
	loc := time.FixedZone("UTC-3", -3*3600)
	row := `{"t":"2026-11-17T14:28:54.123Z","stream":"stderr","line":"x"}`
	for _, tc := range []struct {
		name  string
		data  string
		jsonl bool
		want  string
	}{
		{"local time", row, false, "2026-11-17 11:28:54  x\n"},
		{"empty t", `{"t":"","stream":"stderr","line":"x"}`, false, "x\n"},
		{"bad t", `{"t":"soon","stream":"stderr","line":"x"}`, false, "x\n"},
		{"not json", "plain text", false, "plain text\n"},
		{"jsonl", row, true, row + "\n"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			var buf bytes.Buffer
			if err := renderConnectorLog(&buf, tc.data, tc.jsonl, loc); err != nil {
				t.Fatal(err)
			}
			if buf.String() != tc.want {
				t.Fatalf("got %q, want %q", buf.String(), tc.want)
			}
		})
	}
}

func TestConnectorLogsHuman(t *testing.T) {
	rows := []string{
		`{"t":"2026-11-17T14:28:54.123Z","stream":"stderr","line":"first"}`,
		`{"t":"2026-11-17T14:28:55Z","stream":"stdout","line":"second"}`,
	}
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method+" "+r.URL.Path != "GET /v1/connectors/mail/logs" {
			http.NotFound(w, r)
			return
		}
		w.Header().Set("Content-Type", "text/event-stream")
		fmt.Fprint(w, "event: ready\ndata: {}\n\n")
		for _, row := range rows {
			fmt.Fprintf(w, "data: %s\n\n", row)
		}
	}))
	t.Cleanup(srv.Close)
	client := &APIClient{base: srv.URL, httpClient: srv.Client()}

	out, err := runCLI(t, client, "connector", "logs", "mail")
	if err != nil {
		t.Fatal(err)
	}
	lines := strings.Split(strings.TrimSpace(out), "\n")
	if len(lines) != 2 || strings.Contains(out, "data:") || strings.Contains(out, "ready") {
		t.Fatalf("out %q", out)
	}
	re := regexp.MustCompile(`^\d{4}-\d{2}-\d{2} \d{2}:\d{2}:\d{2}  (first|second)$`)
	for _, l := range lines {
		if !re.MatchString(l) {
			t.Fatalf("line %q", l)
		}
	}

	out, err = runCLI(t, client, "connector", "logs", "--json", "mail")
	if err != nil {
		t.Fatal(err)
	}
	if out != rows[0]+"\n"+rows[1]+"\n" {
		t.Fatalf("json out %q", out)
	}
}

func TestConnectorCursorBodies(t *testing.T) {

	var gotMethod, gotPath, gotBody string
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		gotMethod, gotPath = r.Method, r.URL.Path
		b, _ := io.ReadAll(r.Body)
		gotBody = string(b)
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(`{"id":"con_01k6abcdefghjkmnpqrstvwxyz","slug":"mail","last_event_id":"evt-1"}`))
	}))
	t.Cleanup(srv.Close)
	client := &APIClient{base: srv.URL, httpClient: srv.Client()}
	if _, err := runCLI(t, client, "connector", "cursor", "reset", "mail"); err != nil {
		t.Fatal(err)
	}
	if gotMethod != "PUT" || gotPath != "/v1/connectors/mail/cursor" || gotBody != "" {
		t.Fatalf("reset %s %s body=%q", gotMethod, gotPath, gotBody)
	}
	if _, err := runCLI(t, client, "connector", "cursor", "set", "mail", "evt-9"); err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(gotBody, `"last_event_id":"evt-9"`) {
		t.Fatalf("set body %s", gotBody)
	}
	out, err := runCLI(t, client, "connector", "cursor", "show", "mail")
	if err != nil {
		t.Fatal(err)
	}
	for _, want := range []string{"SLUG", "ID", "con_01k6abcdefghjkmnpqrstvwxyz", "evt-1"} {
		if !strings.Contains(strings.ToUpper(out), strings.ToUpper(want)) {
			t.Fatalf("cursor show missing %q:\n%s", want, out)
		}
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
	if patchBody != `{"inputs":{"REGION":"eu","TOKEN":"***"},"track":"minor"}` {
		t.Fatalf("patch body %s", patchBody)
	}
}

// TestConnectorSetCreatesInline proves set with --manifest-file creates an
// inline entry when the connector does not exist.
func TestConnectorSetCreatesInline(t *testing.T) {
	var method, body string
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		if r.Method == "GET" {
			w.WriteHeader(http.StatusNotFound)
			_, _ = w.Write([]byte(`{"error":{"code":"not_found","message":"no"}}`))
			return
		}
		b, _ := io.ReadAll(r.Body)
		method, body = r.Method+" "+r.URL.Path, string(b)
		_, _ = w.Write([]byte(`{"name":"tick"}`))
	}))
	t.Cleanup(srv.Close)
	client := &APIClient{base: srv.URL, httpClient: srv.Client()}
	path := filepath.Join(t.TempDir(), "m.yaml")
	if err := os.WriteFile(path, []byte("name: tick\nevents:\n  command: tick.sh\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	if _, err := runCLI(t, client, "connector", "set", "tick", "--manifest-file", path); err != nil {
		t.Fatal(err)
	}
	if method != "POST /v1/connectors" || body != `{"from":"inline","manifest":{"events":{"command":"tick.sh"},"name":"tick"},"slug":"tick"}` {
		t.Fatalf("%s %s", method, body)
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
		`PATCH /v1/connectors/con_01k6abcdefghjkmnpqrstvwxyz {"title":"Work phone","track":"minor","version":"0.7.0"}`,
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

// TestConnectorAddSendsSlugAndTitle proves add sends the slug and title of
// the new connection, and install stays an alias.
func TestConnectorAddSendsSlugAndTitle(t *testing.T) {
	var got []string
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		b, _ := io.ReadAll(r.Body)
		got = append(got, r.Method+" "+r.URL.Path+" "+string(b))
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(`{"id":"con_01k6abcdefghjkmnpqrstvwxyz","slug":"wa-work"}`))
	}))
	t.Cleanup(srv.Close)
	client := &APIClient{base: srv.URL, httpClient: srv.Client()}
	out, err := runCLI(t, client, "connector", "add", "whatsapp", "--slug", "wa-work", "--title", "Work phone")
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(out, "wa-work") || !strings.Contains(out, "con_01k6abcdefghjkmnpqrstvwxyz") {
		t.Fatalf("out = %s", out)
	}
	if _, err := runCLI(t, client, "connector", "install", "whatsapp"); err != nil {
		t.Fatalf("install alias: %v", err)
	}
	if len(got) != 2 || !strings.HasPrefix(got[0], "POST /v1/connectors/install ") ||
		!strings.Contains(got[0], `"slug":"wa-work"`) || !strings.Contains(got[0], `"title":"Work phone"`) {
		t.Fatalf("requests %q", got)
	}
	if strings.Contains(got[1], `"slug"`) || strings.Contains(got[1], `"as"`) {
		t.Fatalf("add with no slug must let the daemon pick it: %s", got[1])
	}
	if _, err := runCLI(t, client, "connector", "add", "whatsapp", "--as", "x"); err == nil {
		t.Fatal("--as must be gone")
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
	if want := `{"force":true,"slug":"vitally","source":{"url":"acme/tools/vitally","check_id":"chk_1"}}`; got[1] != "/v1/connectors/install "+want {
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

// TestConnectorSetSlug proves set --slug sends the new slug and names it.
func TestConnectorSetSlug(t *testing.T) {
	var body string
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		b, _ := io.ReadAll(r.Body)
		if r.Method == "PATCH" && r.URL.Path == "/v1/connectors/wa" {
			body = string(b)
		}
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(`{}`))
	}))
	t.Cleanup(srv.Close)
	client := &APIClient{base: srv.URL, httpClient: srv.Client()}
	out, err := runCLI(t, client, "connector", "set", "wa", "--slug", "wa-work", "--title", "Work phone")
	if err != nil {
		t.Fatal(err)
	}
	if body != `{"slug":"wa-work","title":"Work phone"}` || !strings.Contains(out, "connector wa-work set") {
		t.Fatalf("body %s out %s", body, out)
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

func TestRunsAgentsEmptyNote(t *testing.T) {

	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(`{"sessions":{}}`))
	}))
	t.Cleanup(srv.Close)
	client := &APIClient{base: srv.URL, httpClient: srv.Client()}
	out, err := runCLI(t, client, "runs", "sessions")
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(out, "fresh daemon") && !strings.Contains(out, "in-memory") {
		t.Fatalf("missing empty note: %q", out)
	}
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

// A ref with no value binds the name to the item: the body has no value.
func TestSecretSetBindsRef(t *testing.T) {
	var gotBody string
	client := secretServer(t, &gotBody)
	if _, err := runCLI(t, client, "secret", "set", "--ref", "bitwarden:Dev/Github#password", "eval_api_key"); err != nil {
		t.Fatal(err)
	}
	if strings.Contains(gotBody, `"value"`) || !strings.Contains(gotBody, `"source":"bitwarden"`) || !strings.Contains(gotBody, `"ref":"Dev/Github#password"`) {
		t.Fatalf("body %s", gotBody)
	}
}

func TestSecretSetPendingMessage(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		w.WriteHeader(http.StatusAccepted)
		_, _ = w.Write([]byte(`{"name":"eval_api_key","state":"pending","request_id":"01R"}`))
	}))
	t.Cleanup(srv.Close)
	client := &APIClient{base: srv.URL, httpClient: srv.Client()}
	out, err := runCLIWithInput(t, client, "sk-x\n", "secret", "set", "--from-file", "-", "eval_api_key")
	if err != nil || strings.TrimSpace(out) != "Waiting for the user to approve eval_api_key in the Inbox." {
		t.Fatalf("set: %v %q", err, out)
	}
	if strings.Contains(out, "sk-x") {
		t.Fatal("output has the value")
	}
	out, err = runCLI(t, client, "secret", "delete", "--force", "eval_api_key")
	if err != nil || !strings.Contains(out, "Waiting for the user to approve eval_api_key in the Inbox.") {
		t.Fatalf("delete: %v %q", err, out)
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

func TestSecretListFlags(t *testing.T) {
	var gotQuery string
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		gotQuery = r.URL.RawQuery
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(`{"items":[],"total":0,"next_cursor":""}`))
	}))
	t.Cleanup(srv.Close)
	client := &APIClient{base: srv.URL, httpClient: srv.Client()}
	if _, err := runCLI(t, client, "secret", "list", "--query", "git", "--source", "bitwarden", "--folder", "Dev", "--limit", "5", "--cursor", "abc", "--managed"); err != nil {
		t.Fatal(err)
	}
	for _, want := range []string{"query=git", "source=bitwarden", "folder=Dev", "limit=5", "cursor=abc", "managed=true"} {
		if !strings.Contains(gotQuery, want) {
			t.Fatalf("query %q lacks %s", gotQuery, want)
		}
	}
}

func TestSecretSourcesItemsActivityRefresh(t *testing.T) {
	var seen []string
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		seen = append(seen, r.Method+" "+r.URL.RequestURI())
		w.Header().Set("Content-Type", "application/json")
		switch r.URL.Path {
		case "/v1/secrets/sources":
			_, _ = w.Write([]byte(`{"sources":[{"id":"trebi","title":"Trebi","state":"ready"}]}`))
		default:
			_, _ = w.Write([]byte(`{"items":[],"total":0,"next_cursor":""}`))
		}
	}))
	t.Cleanup(srv.Close)
	client := &APIClient{base: srv.URL, httpClient: srv.Client()}
	out, err := runCLI(t, client, "secret", "sources")
	if err != nil || !strings.Contains(out, "Trebi") {
		t.Fatalf("sources %v %q", err, out)
	}
	for _, args := range [][]string{
		{"secret", "items", "bitwarden", "--query", "x"},
		{"secret", "activity", "--name", "A", "--source", "trebi"},
		{"secret", "refresh", "bitwarden"},
	} {
		if _, err := runCLI(t, client, args...); err != nil {
			t.Fatalf("%v: %v", args, err)
		}
	}
	want := []string{
		"GET /v1/secrets/sources/bitwarden/items?query=x",
		"GET /v1/secrets/activity?name=A&source=trebi",
		"POST /v1/secrets/sources/bitwarden/refresh",
	}
	for _, w := range want {
		found := false
		for _, s := range seen {
			found = found || s == w
		}
		if !found {
			t.Fatalf("no request %q in %v", w, seen)
		}
	}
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

func TestConfigShowOfflineListsAllKeys(t *testing.T) {
	dir := t.TempDir()
	home.SetBase(dir)
	t.Cleanup(func() { home.SetBase("") })

	out, err := runCLI(t, nil, "config", "show", "--json")
	if err != nil {
		t.Fatal(err)
	}
	var entries []config.PathEntry
	if err := json.Unmarshal([]byte(out), &entries); err != nil {
		t.Fatalf("%v: %s", err, out)
	}
	if len(entries) != len(config.SortedPaths()) {
		t.Fatalf("got %d entries, want %d", len(entries), len(config.SortedPaths()))
	}
	for _, e := range entries {
		if e.Description == "" || e.Source == "" || e.Default == "" || e.Value == "" {
			t.Fatalf("incomplete row: %+v", e)
		}
	}
}

func TestConfigBareShowsHelp(t *testing.T) {
	dir := t.TempDir()
	home.SetBase(dir)
	t.Cleanup(func() { home.SetBase("") })

	out, err := runCLI(t, nil, "config")
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(out, "COMMANDS") || !strings.Contains(out, "show") {
		t.Fatalf("want help, got: %s", out)
	}
	// Bare config must not render the table.
	if strings.Contains(out, "DESCRIPTION") {
		t.Fatalf("bare config ran show: %s", out)
	}
}

func TestTruncateDisplay(t *testing.T) {
	t.Parallel()
	cases := []struct {
		in   string
		max  int
		want string
	}{
		{"short", 40, "short"},
		{"exactly-ten", 11, "exactly-ten"},
		{"abcdefghij", 5, "ab..."},
		{"abcdefghij", 3, "abc"},
		{"abcdefghij", 0, "abcdefghij"},
		// Multi-byte runes must not be split mid-character.
		{"→→→→→→→→→→", 5, "→→..."},
		{"日本語のテキストです", 6, "日本語..."},
	}
	for _, c := range cases {
		if got := truncateDisplay(c.in, c.max); got != c.want {
			t.Errorf("truncateDisplay(%q, %d) = %q, want %q", c.in, c.max, got, c.want)
		}
		if !utf8.ValidString(truncateDisplay(c.in, c.max)) {
			t.Errorf("truncateDisplay(%q, %d) split a rune", c.in, c.max)
		}
	}
}

func TestConfigShowTruncatesValue(t *testing.T) {
	long := strings.Repeat("x", 120)
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(`{"config":{},"entries":[
			{"key":"notify.email","value":"` + long + `","source":"config","default":"-","description":"Shell cmd"}
		]}`))
	}))
	t.Cleanup(srv.Close)
	client := &APIClient{base: srv.URL, httpClient: srv.Client()}

	out, err := runCLI(t, client, "config", "show")
	if err != nil {
		t.Fatal(err)
	}
	if strings.Contains(out, long) {
		t.Fatal("table printed the untruncated value")
	}
	if !strings.Contains(out, "...") {
		t.Fatalf("want ellipsis: %s", out)
	}

	// --json keeps the full value.
	out, err = runCLI(t, client, "config", "show", "--json")
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(out, long) {
		t.Fatal("--json truncated the value")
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

func TestJobFileListAndPut(t *testing.T) {
	var gotMethod, gotPath, gotRawQuery string
	var gotBody []byte
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		gotMethod, gotPath, gotRawQuery = r.Method, r.URL.Path, r.URL.RawQuery
		gotBody, _ = io.ReadAll(r.Body)
		w.Header().Set("Content-Type", "application/json")
		switch {
		case r.Method == "GET" && strings.Contains(r.URL.Path, "/jobs/report/files"):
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

	out, err := runCLI(t, client, "--workspace", "ws1", "job", "file", "list", "--json", "report")
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(out, `"a.py"`) {
		t.Fatalf("list: %s", out)
	}
	if gotPath != "/v1/jobs/report/files" || !strings.Contains(gotRawQuery, "workspace=ws1") {
		t.Fatalf("list path %s query %s", gotPath, gotRawQuery)
	}

	out, err = runCLI(t, client, "--workspace", "ws1", "job", "file", "put", "report", "a.py")
	if err != nil {
		t.Fatal(err)
	}
	if gotMethod != "PUT" || gotPath != "/v1/jobs/report/files/a.py" {
		t.Fatalf("put %s %s body=%q out=%s", gotMethod, gotPath, gotBody, out)
	}
	if !strings.Contains(gotRawQuery, "workspace=ws1") {
		t.Fatalf("put missing workspace: %s", gotRawQuery)
	}
}

func TestFileFolderVerbs(t *testing.T) {
	var gotMethod, gotURL string
	var gotBody []byte
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		if r.URL.Path == "/v1/workspaces" {
			_, _ = w.Write([]byte(`{"workspaces":[{"id":"ws1","name":"one"}]}`))
			return
		}
		gotMethod, gotURL = r.Method, r.URL.RequestURI()
		gotBody, _ = io.ReadAll(r.Body)
		_, _ = w.Write([]byte(`{"path":"b/a.md","dir":true,"files_removed":2}`))
	}))
	t.Cleanup(srv.Close)
	client := &APIClient{base: srv.URL, httpClient: srv.Client()}
	cases := []struct {
		args       []string
		method     string
		url        string
		body, want string
	}{
		{[]string{"--workspace", "ws1", "file", "mkdir", "reports/q1"}, "POST", "/v1/workspaces/ws1/folders/reports/q1", "", "made folder reports/q1"},
		{[]string{"--workspace", "ws1", "job", "file", "mkdir", "report", "out"}, "POST", "/v1/jobs/report/folders/out?workspace=ws1", "", "made folder out"},
		{[]string{"skill", "file", "mkdir", "deploy", "scripts"}, "POST", "/v1/skills/deploy/folders/scripts", "", "made folder scripts"},
		{[]string{"--workspace", "ws1", "file", "mv", "a.md", "b/a.md", "--overwrite"}, "POST", "/v1/workspaces/ws1/files/move", `"overwrite":true`, "moved a.md to b/a.md"},
		{[]string{"--workspace", "ws1", "job", "file", "mv", "report", "a.md", "b/a.md"}, "POST", "/v1/jobs/report/files/move?workspace=ws1", `"to":"b/a.md"`, "moved a.md"},
		{[]string{"skill", "file", "move", "deploy", "a.md", "b/a.md"}, "POST", "/v1/skills/deploy/files/move", `"from":"a.md"`, "moved a.md"},
		{[]string{"--workspace", "ws1", "file", "rmdir", "reports", "--force"}, "DELETE", "/v1/workspaces/ws1/folders/reports?confirm=1", "", "deleted folder reports and 2 files"},
		{[]string{"--workspace", "ws1", "job", "file", "rmdir", "report", "out", "--force"}, "DELETE", "/v1/jobs/report/folders/out?confirm=1&workspace=ws1", "", "deleted folder out"},
		{[]string{"skill", "file", "rmdir", "deploy", "scripts", "--force"}, "DELETE", "/v1/skills/deploy/folders/scripts?confirm=1", "", "deleted folder scripts"},
	}
	for _, c := range cases {
		gotMethod, gotURL, gotBody = "", "", nil
		out, err := runCLI(t, client, c.args...)
		if err != nil {
			t.Fatalf("%v: %v", c.args, err)
		}
		if gotMethod != c.method || gotURL != c.url || !strings.Contains(string(gotBody), c.body) || !strings.Contains(out, c.want) {
			t.Errorf("%v: %s %s body=%s out=%q", c.args, gotMethod, gotURL, gotBody, out)
		}
	}
	if _, err := runCLI(t, client, "--workspace", "ws1", "file", "rmdir", "reports"); err == nil || !strings.Contains(err.Error(), "--force") {
		t.Fatalf("rmdir without --force: %v", err)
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

func TestRenderLocalOnly(t *testing.T) {
	t.Parallel()
	var buf bytes.Buffer
	app := &cli.Command{Writer: &buf}
	err := renderLocalOnly(app, fmt.Errorf("precondition_failed: cursor login needs a browser on the daemon machine"))
	if err == nil {
		t.Fatal("expected error")
	}
	if !strings.Contains(buf.String(), "log in on the daemon machine") {
		t.Fatalf("output %q", buf.String())
	}
}

// `trebi workspace set --git-enabled` must send git_enabled, so a rename plus
// git tracking in one call reaches the API as both fields.
func TestWorkspaceSetSendsGitEnabled(t *testing.T) {
	var gotBody string
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		b, _ := io.ReadAll(r.Body)
		gotBody = string(b)
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(`{"id":"ws1","name":"platform-ops","git_enabled":true}`))
	}))
	t.Cleanup(srv.Close)
	client := &APIClient{base: srv.URL, httpClient: srv.Client()}

	if _, err := runCLI(t, client, "workspace", "set", "ws1", "--name", "platform-ops", "--git-enabled"); err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(gotBody, `"git_enabled":true`) || !strings.Contains(gotBody, `"name":"platform-ops"`) {
		t.Fatalf("body %s", gotBody)
	}
}

// `workspace show` must reach GET /v1/workspaces/{id}. An alias on a sibling
// command once shadowed it, so the call silently listed instead.
func TestWorkspaceShowHitsGetRoute(t *testing.T) {
	var gotPath string
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		gotPath = r.URL.Path
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(`{"id":"ws1","name":"ops","git_enabled":true}`))
	}))
	t.Cleanup(srv.Close)
	client := &APIClient{base: srv.URL, httpClient: srv.Client()}

	out, err := runCLI(t, client, "workspace", "show", "ops", "--json")
	if err != nil {
		t.Fatal(err)
	}
	if gotPath != "/v1/workspaces/ops" {
		t.Fatalf("path %q", gotPath)
	}
	if !strings.Contains(out, `"git_enabled": true`) {
		t.Fatalf("out %q", out)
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

func TestConnectorEntryAndSearchCursor(t *testing.T) {
	var paths []string
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		paths = append(paths, r.URL.RequestURI())
		w.Header().Set("Content-Type", "application/json")
		switch r.URL.Path {
		case "/v1/connectors/catalog/entry":
			_, _ = w.Write([]byte(`{"registry":"official","name":"acme/weather","version":"1.2.0",
				"packages":[{"identifier":"@acme/weather"}],"remotes":[{"url":"https://w.example/mcp"}],
				"package_inputs":[[{"name":"WEATHER_API_KEY","kind":"env","required":true}]],"remote_inputs":[[]]}`))
		case "/v1/connectors/catalog":
			_, _ = w.Write([]byte(`{"entries":[{"registry":"official","name":"acme/weather"}],"next_cursor":"p2"}`))
		default:
			http.NotFound(w, r)
		}
	}))
	t.Cleanup(srv.Close)
	client := &APIClient{base: srv.URL, httpClient: srv.Client()}

	out, err := runCLI(t, client, "connector", "entry", "acme/weather", "--registry", "official", "--version", "1.2.0")
	if err != nil {
		t.Fatal(err)
	}
	for _, want := range []string{"@acme/weather", "WEATHER_API_KEY*", "https://w.example/mcp"} {
		if !strings.Contains(out, want) {
			t.Fatalf("entry output missing %q:\n%s", want, out)
		}
	}
	if !strings.Contains(paths[0], "name=acme%2Fweather") || !strings.Contains(paths[0], "version=1.2.0") || !strings.Contains(paths[0], "registry=official") {
		t.Fatalf("entry path %s", paths[0])
	}

	out, err = runCLI(t, client, "connector", "search", "weather", "--cursor", "p1")
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(paths[1], "cursor=p1") {
		t.Fatalf("search path %s", paths[1])
	}
	if !strings.Contains(out, "more: --cursor p2") {
		t.Fatalf("search output:\n%s", out)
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

func TestMemoryValidateFixSeedsSkeleton(t *testing.T) {
	path := filepath.Join(t.TempDir(), "MEMORY.md")
	if _, err := runCLI(t, nil, "memory", "validate", path); err == nil {
		t.Fatal("a missing file must fail without --fix")
	}
	out, err := runCLI(t, nil, "memory", "validate", "--fix", path)
	if err != nil || !strings.Contains(out, "seeded") {
		t.Fatalf("fix: %v %q", err, out)
	}
	data, err := os.ReadFile(path)
	if err != nil || !strings.Contains(string(data), "## Context") {
		t.Fatalf("file: %v %q", err, data)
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

func TestSecretExecNeedsCommand(t *testing.T) {
	srv := &execServer{posts: []string{`200 {"env":{}}`}}
	fe := &fakeExec{}
	client := srv.start(t)
	for _, args := range [][]string{{"EXEC_KEY"}, {"EXEC_KEY", "--"}, {"EXEC_KEY", "sh"}} {
		_, err := runCLIOptions(t, client, Options{Exec: fe.exec}, "", append([]string{"secret", "exec"}, args...)...)
		if err == nil || !strings.Contains(err.Error(), "trebi secret exec needs a command after --; it never prints a value") {
			t.Fatalf("%v: %v", args, err)
		}
	}
	if _, err := runCLIOptions(t, client, Options{Exec: fe.exec}, "", "secret", "exec", "--", "sh"); err == nil {
		t.Fatal("no secret")
	}
	if _, err := runCLIOptions(t, client, Options{Exec: fe.exec}, "", "secret", "exec", "A=X", "A=Y", "--", "sh"); err == nil || !strings.Contains(err.Error(), "twice") {
		t.Fatalf("duplicate: %v", err)
	}
	if _, err := runCLIOptions(t, client, Options{Exec: fe.exec}, "", "secret", "exec", "EXEC_KEY", "--", "no-such-program-trebi"); err == nil || !strings.Contains(err.Error(), "command not found") {
		t.Fatalf("lookup: %v", err)
	}
	if len(srv.paths) != 0 || fe.n != 0 {
		t.Fatalf("calls %v n=%d", srv.paths, fe.n)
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

// TestInboxLsPerson: --person goes into the query of GET /v1/inbox. The
// JSON output passes the people of each item through unchanged.
func TestInboxLsPerson(t *testing.T) {
	var gotMethod, gotPath, gotPerson string
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method != http.MethodGet || r.URL.Path != "/v1/inbox" {
			http.NotFound(w, r)
			return
		}
		gotMethod, gotPath, gotPerson = r.Method, r.URL.Path, r.URL.Query().Get("person")
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(`{"items":[{"id":"01ABC","kind":"request","read":false,"done":false,"needs_action":true,` +
			`"title":"Send a reply?","people":[{"name":"Emma","role":"member"}],"actions":[],` +
			`"created_at":"2026-12-20T12:00:00Z","trace_id":"","revision":1}],"counts":{"inbox":1,"done":0,"unread":{"approval":0}}}`))
	}))
	t.Cleanup(srv.Close)
	client := &APIClient{base: srv.URL, httpClient: srv.Client()}

	out, err := runCLI(t, client, "inbox", "ls", "--person", "Emma", "--json")
	if err != nil {
		t.Fatal(err)
	}
	if gotMethod != http.MethodGet || gotPath != "/v1/inbox" || gotPerson != "Emma" {
		t.Fatalf("request %s %s?person=%q", gotMethod, gotPath, gotPerson)
	}
	for _, want := range []string{`"name": "Emma"`, `"role": "member"`, `"Send a reply?"`} {
		if !strings.Contains(out, want) {
			t.Errorf("the JSON output lacks %q:\n%s", want, out)
		}
	}
	// The table shows the items of the person.
	if out, err = runCLI(t, client, "inbox", "ls", "--person", "Emma"); err != nil || !strings.Contains(out, "Send a reply?") {
		t.Fatalf("table: %v\n%s", err, out)
	}
	// With no flag, the query has no person.
	if _, err = runCLI(t, client, "inbox", "ls"); err != nil || gotPerson != "" {
		t.Fatalf("no flag: person %q, %v", gotPerson, err)
	}
}

func TestWorkspaceUsageCommand(t *testing.T) {
	var path, query string
	body := `{"workspace_id":"ws_1","since":"2026-11-20T10:00:00Z","runs":3,"later":1,
		"skills":[{"kind":"skill","name":"deploy","ref":"global/deploy","scope":"global","hash":"h1","given_runs":3,"used_runs":2,"calls":4}],
		"connectors":[],"mcp":[{"kind":"tool","name":"linear","tool":"linear","used_runs":3,"calls":7}],
		"tools":[{"name":"jq","manager":"brew","package":"jq","source":"brew:jq","version":"1.7.1","path":"/opt/homebrew/bin/jq","coverage":"local",
			"commands":[{"name":"jq","count":7}],"runs":3,"calls":7,"last_at":"2026-12-19T21:00:14Z","workspaces":{"ws_1":3}}]}`
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		path, query = r.URL.Path, r.URL.RawQuery
		w.Header().Set("Content-Type", "application/json")
		_, _ = io.WriteString(w, body)
	}))
	t.Cleanup(srv.Close)
	client := &APIClient{base: srv.URL, httpClient: srv.Client()}

	out, err := runCLI(t, client, "workspace", "usage", "ws_1", "--since", "7d")
	if err != nil {
		t.Fatal(err)
	}
	if path != "/v1/workspaces/ws_1/usage" || query != "since=7d" {
		t.Fatalf("path %s?%s", path, query)
	}
	for _, want := range []string{"3 runs since", "Skills", "deploy", "MCP servers", "linear", "Tools", "jq", "local"} {
		if !strings.Contains(out, want) {
			t.Fatalf("output has no %q:\n%s", want, out)
		}
	}
	out, err = runCLI(t, client, "workspace", "usage", "ws_1", "--json")
	if err != nil || query != "" || !strings.Contains(out, `"later":1`) && !strings.Contains(out, `"later": 1`) {
		t.Fatalf("--json: %v %s?%s\n%s", err, path, query, out)
	}
}

func TestWorkspaceMoveCheckHitsRoutes(t *testing.T) {
	var calls []string
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		b, _ := io.ReadAll(r.Body)
		calls = append(calls, r.Method+" "+r.URL.RequestURI()+" "+string(b))
		w.Header().Set("Content-Type", "application/json")
		switch r.URL.Path {
		case "/v1/workspaces/ops/move-check":
			_, _ = w.Write([]byte(`{"workspace_id":"ops","machine":"mini","state":"fix","since":"2026-11-20T00:00:00Z",
				"items":[{"kind":"tool","name":"nodex","state":"has_source","action":"get","source":"npm:nodex"},
				{"kind":"skill","name":"axiom","state":"missing","action":"copy"}],"fix":2,"notes":0}`))
		case "/v1/workspaces/ops/move-fix":
			_, _ = w.Write([]byte(`{"tools":[{"name":"nodex","state":"listed","source":"npm:nodex"}]}`))
		default:
			http.NotFound(w, r)
		}
	}))
	t.Cleanup(srv.Close)
	client := &APIClient{base: srv.URL, httpClient: srv.Client()}

	out, err := runCLI(t, client, "workspace", "move-check", "ops", "mini", "--since", "7d")
	if err != nil {
		t.Fatal(err)
	}
	if len(calls) != 1 || calls[0] != `POST /v1/workspaces/ops/move-check {"machine":"mini","since":"7d"}` {
		t.Fatalf("calls %q", calls)
	}
	for _, want := range []string{"2 things to fix on mini, 0 notes.", "nodex", "has_source", "get", "axiom", "copy"} {
		if !strings.Contains(out, want) {
			t.Fatalf("output lacks %q:\n%s", want, out)
		}
	}

	// The fix writes into the tool file of the workspace, so it needs --force.
	calls = nil
	if _, err := runCLI(t, client, "workspace", "move-check", "ops", "mini", "--fix", "nodex"); err == nil {
		t.Fatal("want confirm error without --force")
	}
	if len(calls) != 0 {
		t.Fatalf("the fix ran without --force: %q", calls)
	}
	out, err = runCLI(t, client, "workspace", "move-check", "ops", "mini", "--fix", "nodex", "--force")
	if err != nil {
		t.Fatal(err)
	}
	want := []string{`POST /v1/workspaces/ops/move-fix?confirm=1 {"machine":"mini","tools":["nodex"]}`, `POST /v1/workspaces/ops/move-check {"machine":"mini"}`}
	if !slices.Equal(calls, want) {
		t.Fatalf("calls %q", calls)
	}
	if !strings.Contains(out, "nodex: npm:nodex") {
		t.Fatalf("output:\n%s", out)
	}

	// doctor shows the gaps as findings.
	calls = nil
	out, err = runCLI(t, client, "-w", "ops", "doctor", "--move-to", "mini")
	if err != nil {
		t.Fatal(err)
	}
	// The name ops is resolved to its id first.
	if !slices.Equal(calls, []string{"GET /v1/workspaces ", `POST /v1/workspaces/ops/move-check {"machine":"mini"}`}) {
		t.Fatalf("doctor calls %q", calls)
	}
	for _, want := range []string{"warn   tool nodex: has_source on mini (get)", "warn   skill axiom: missing on mini (copy)", "2 things to fix on mini"} {
		if !strings.Contains(out, want) {
			t.Fatalf("doctor output lacks %q:\n%s", want, out)
		}
	}
}
