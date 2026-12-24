package cli

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"

	"github.com/trebi-ai/trebi/internal/request"
)

// tplStub records every request and answers the template routes.
type tplStub struct {
	mu   sync.Mutex
	seen []request.HTTPRequest
	srv  *httptest.Server
}

func (s *tplStub) client() *APIClient { return &APIClient{base: s.srv.URL, httpClient: s.srv.Client()} }

// nonWorkspace counts the requests that are not reads of the workspace list.
func (s *tplStub) nonWorkspace() int {
	s.mu.Lock()
	defer s.mu.Unlock()
	n := 0
	for _, r := range s.seen {
		if r.Path != "/v1/workspaces" {
			n++
		}
	}
	return n
}

// writes returns the requests of one method.
func (s *tplStub) writes(method string) []request.HTTPRequest {
	s.mu.Lock()
	defer s.mu.Unlock()
	var out []request.HTTPRequest
	for _, r := range s.seen {
		if r.Method == method {
			out = append(out, r)
		}
	}
	return out
}

func TestTemplateCLIRoundTrip(t *testing.T) {
	s := newTplStub(t)
	dir := t.TempDir()
	write := func(name, text string) string {
		p := filepath.Join(dir, name)
		if err := os.WriteFile(p, []byte(text), 0o600); err != nil {
			t.Fatal(err)
		}
		return p
	}
	tpl := write("TEMPLATE.md", "---\ntitle: Sales rep\n---\n\nFollow up.\n")
	weekly := write("weekly.md", "---\ntitle: Weekly\n---\n\nSend the report.\n")
	daily := write("daily.md", "---\ntitle: Daily\n---\n\nSend the digest.\n")

	_, err := runCLI(t, s.client(), "template", "set", "sales-rep", "-w", "ws1", "--scope", "workspace",
		"--file", tpl, "--job", "weekly="+weekly, "--job", "daily="+daily, "--remove-job", "old", "--yes", "--if-match", "h1")
	if err != nil {
		t.Fatal(err)
	}
	puts := s.writes("PUT")
	if len(puts) != 1 {
		t.Fatalf("want one PUT, got %d: %+v", len(puts), puts)
	}
	put := puts[0]
	if put.Path != "/v1/templates/sales-rep?scope=workspace&workspace=ws1" || put.IfMatch != "h1" {
		t.Fatalf("put %+v", put)
	}
	body := put.Body.(map[string]any)
	jobs, _ := body["jobs"].(map[string]any)
	if body["content"] != "---\ntitle: Sales rep\n---\n\nFollow up.\n" || len(jobs) != 3 || body["confirm"] != true {
		t.Fatalf("put body %v", body)
	}
	if v, ok := jobs["old"]; !ok || v != nil {
		t.Fatalf("old job must be null: %v", jobs)
	}

	// A removal without --yes stops before any request.
	before := s.nonWorkspace()
	if _, err := runCLI(t, s.client(), "template", "set", "sales-rep", "-w", "ws1", "--remove-job", "old"); err == nil {
		t.Fatal("remove-job without --yes must fail")
	}
	if _, err := runCLI(t, s.client(), "template", "delete", "sales-rep", "-w", "ws1"); err == nil {
		t.Fatal("delete without --yes must fail")
	}
	if s.nonWorkspace() != before {
		t.Fatalf("a refused call sent a request: %+v", s.seen)
	}

	if _, err := runCLI(t, s.client(), "template", "delete", "sales-rep", "-w", "ws1", "--yes"); err != nil {
		t.Fatal(err)
	}
	del := s.writes("DELETE")
	if len(del) != 1 || !strings.Contains(del[0].Path, "/v1/templates/sales-rep?") || !strings.Contains(del[0].Path, "confirm=1") {
		t.Fatalf("delete %+v", del)
	}

	if _, err := runCLI(t, s.client(), "template", "patch", "sales-rep", "-w", "ws1", "--title", "Rep",
		"--input", "company:Company:string!", "--harness", "codex"); err != nil {
		t.Fatal(err)
	}
	patch := s.writes("PATCH")[0].Body.(map[string]any)
	inputs, _ := patch["inputs"].([]any)
	defaults, _ := patch["defaults"].(map[string]any)
	h, _ := defaults["harness"].(map[string]any)
	if patch["title"] != "Rep" || len(inputs) != 1 || h["name"] != "codex" {
		t.Fatalf("patch body %v", patch)
	}
	// A new harness clears the old model and effort.
	if v, ok := h["model"]; !ok || v != nil {
		t.Fatalf("model must be null: %v", h)
	}
	if v, ok := h["effort"]; !ok || v != nil {
		t.Fatalf("effort must be null: %v", h)
	}
}

func TestAgentLinkCLI(t *testing.T) {
	s := newTplStub(t)
	out, err := runCLIWithInput(t, s.client(), "\n", "agent", "link", "cmo", "sales-rep", "-w", "ws1", "--input", "tone=casual")
	if err != nil {
		t.Fatal(err)
	}
	posts := s.writes("POST")
	if len(posts) != 1 || posts[0].Path != "/v1/workspaces/ws1/agents/cmo/link" {
		t.Fatalf("posts %+v", posts)
	}
	inputs, _ := posts[0].Body.(map[string]any)["inputs"].(map[string]any)
	if inputs["company"] != "Acme" || inputs["tone"] != "casual" {
		t.Fatalf("inputs %v", inputs)
	}
	if _, ok := inputs["owner"]; ok {
		t.Fatalf("an input with no default must stay out: %v", inputs)
	}
	for _, want := range []string{"company=Acme", "tone=casual"} {
		if !strings.Contains(out, want) {
			t.Fatalf("output must print %q:\n%s", want, out)
		}
	}

	// A comma stays in the value; a repeated flag gives more values.
	commas := newTplStub(t)
	if _, err := runCLIWithInput(t, commas.client(), "\n", "agent", "link", "cmo", "sales-rep", "-w", "ws1", "--input", "city=Berlin,Paris", "--input", "lang=de"); err != nil {
		t.Fatal(err)
	}
	inputs, _ = commas.writes("POST")[0].Body.(map[string]any)["inputs"].(map[string]any)
	if inputs["city"] != "Berlin,Paris" || inputs["lang"] != "de" {
		t.Fatalf("comma inputs %v", inputs)
	}

	if _, err := runCLI(t, s.client(), "agent", "relink", "cmo", "-w", "ws1", "--no-jobs", "--move-to-notes"); err != nil {
		t.Fatal(err)
	}
	relink := s.writes("POST")[1].Body.(map[string]any)
	if relink["jobs"] != false || relink["move_to_notes"] != true {
		t.Fatalf("relink body %v", relink)
	}

	if _, err := runCLI(t, s.client(), "agent", "inputs", "cmo", "tone=warm", "--unset", "company", "-w", "ws1"); err != nil {
		t.Fatal(err)
	}
	patch := s.writes("PATCH")[0]
	got, _ := patch.Body.(map[string]any)["inputs"].(map[string]any)
	if patch.Path != "/v1/workspaces/ws1/agents/cmo/template" || got["tone"] != "warm" || got["company"] != nil {
		t.Fatalf("inputs patch %+v", patch)
	}
	if _, ok := got["company"]; !ok {
		t.Fatalf("company must be sent as null: %v", got)
	}

	if _, err := runCLI(t, s.client(), "job", "unlink", "cmo/weekly", "-w", "ws1"); err != nil {
		t.Fatal(err)
	}
	if last := s.writes("POST")[2]; last.Path != "/v1/jobs/cmo%2Fweekly/unlink?workspace=ws1" && last.Path != "/v1/jobs/cmo/weekly/unlink?workspace=ws1" {
		t.Fatalf("job unlink %+v", last)
	}
}

func TestTemplateUpdateCLI(t *testing.T) {
	t.Setenv("TREBI_HOME", t.TempDir())
	client, seen := updateStub(t)

	text, err := runCLI(t, client, "template", "update")
	if err != nil || !strings.Contains(text, "weekly") || !strings.Contains(text, "1.1.0") {
		t.Fatalf("check %q %v", text, err)
	}

	text, err = runCLI(t, client, "template", "update", "weekly", "--global", "--value", "ana:tone=warm", "--yes")
	if err != nil || !strings.Contains(text, "The instructions change.") || !strings.Contains(text, "updated template weekly to version 1.1.0") {
		t.Fatalf("update %q %v", text, err)
	}
	last := (*seen)[len(*seen)-1]
	body, _ := last.Body.(map[string]any)
	values, _ := body["values"].(map[string]any)
	ana, _ := values["ws1/ana"].(map[string]any)
	if last.Path != "/v1/templates/weekly/update" || body["check_id"] != "chk_9" || ana["tone"] != "warm" {
		t.Fatalf("apply %+v", last)
	}

	// An unknown agent stops before the apply.
	n := len(*seen)
	if _, err := runCLI(t, client, "template", "update", "weekly", "--value", "bob:tone=x", "--yes"); err == nil {
		t.Fatal("unknown agent accepted")
	}
	for _, r := range (*seen)[n:] {
		if r.Method == http.MethodPost {
			t.Fatal("applied with a bad value")
		}
	}

	// With no answer, nothing applies.
	code := captureExit(t)
	n = len(*seen)
	_, _ = runCLI(t, client, "template", "update", "weekly")
	if *code != 1 {
		t.Fatalf("exit %d", *code)
	}
	for _, r := range (*seen)[n:] {
		if r.Method == http.MethodPost {
			t.Fatal("applied with no answer")
		}
	}
}

// updateStub answers the three update routes and records each request.
func updateStub(t *testing.T) (*APIClient, *[]request.HTTPRequest) {
	t.Helper()
	var seen []request.HTTPRequest
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		req := request.HTTPRequest{Method: r.Method, Path: r.URL.RequestURI()}
		if r.Method == http.MethodPost {
			body := map[string]any{}
			_ = json.NewDecoder(r.Body).Decode(&body)
			req.Body = body
		}
		seen = append(seen, req)
		w.Header().Set("Content-Type", "application/json")
		switch {
		case r.URL.Path == "/v1/templates/check-updates":
			_ = json.NewEncoder(w).Encode(map[string]any{"updates": []map[string]any{{"name": "weekly", "workspace_id": "", "from": "1.0.0", "to": "1.1.0"}}})
		case r.Method == http.MethodGet:
			_ = json.NewEncoder(w).Encode(map[string]any{
				"name": "weekly", "from": "1.0.0", "to": "1.1.0", "check_id": "chk_9",
				"check":   map[string]any{"can_import": true},
				"changes": map[string]any{"instructions": map[string]any{"changed": true}, "inputs": map[string]any{"added": []map[string]any{{"key": "tone", "required": true}}}},
				"agents":  []map[string]any{{"workspace_id": "ws1", "agent": "ana", "jobs": 2, "missing": []string{"tone"}}},
			})
		default:
			_ = json.NewEncoder(w).Encode(map[string]any{"name": "weekly", "value_errors": []any{}})
		}
	}))
	t.Cleanup(srv.Close)
	return &APIClient{base: srv.URL, httpClient: srv.Client()}, &seen
}

func TestTemplateInstallCLI(t *testing.T) {
	t.Setenv("TREBI_HOME", t.TempDir())
	client, seen := catalogStub(t, false, false)
	text, err := runCLI(t, client, "template", "install", "sales-helper@1.2.0", "-w", "ws1", "--as", "mine", "--yes")
	if err != nil || !strings.Contains(text, "installed template mine") || !strings.Contains(text, "Trebi reviewed this template") {
		t.Fatalf("install %q %v", text, err)
	}
	var check, imp request.HTTPRequest
	for _, r := range *seen {
		switch r.Path {
		case "/v1/templates/sources/check":
			check = r
		case "/v1/templates/import":
			imp = r
		}
	}
	cb, _ := check.Body.(map[string]any)
	if cb["catalog"] != "sales-helper" || cb["version"] != "1.2.0" || cb["workspace"] == nil {
		t.Fatalf("check body %v", cb)
	}
	ib, _ := imp.Body.(map[string]any)
	src, _ := ib["source"].(map[string]any)
	if src["check_id"] != "chk_7" || ib["name"] != "mine" || ib["scope"] != "workspace" {
		t.Fatalf("import body %v", ib)
	}

	// A name with no version takes the latest; --global sends no workspace.
	if _, err := runCLI(t, client, "template", "install", "sales-helper", "--global", "--yes"); err != nil {
		t.Fatal(err)
	}
	for _, r := range (*seen)[len(*seen)-2:] {
		b, _ := r.Body.(map[string]any)
		if r.Path == "/v1/templates/sources/check" && (b["version"] != nil || b["workspace"] != nil) || r.Path == "/v1/templates/import" && (b["scope"] != "global" || b["workspace"] != nil) {
			t.Fatalf("global request %+v", r)
		}
	}

	// No answer: nothing installs. No scope: an error.
	code := captureExit(t)
	n := len(*seen)
	_, _ = runCLI(t, client, "template", "install", "sales-helper", "--global")
	if *code != 1 {
		t.Fatalf("exit %d", *code)
	}
	for _, r := range (*seen)[n:] {
		if r.Path == "/v1/templates/import" {
			t.Fatal("installed with no answer")
		}
	}
	if _, err := runCLI(t, client, "template", "install", "sales-helper", "--yes"); err == nil || !strings.Contains(err.Error(), "workspace required") {
		t.Fatalf("no scope: %v", err)
	}

	// An official template is built in.
	builtIn, seenBuiltIn := catalogStub(t, true, false)
	*code = -1
	_, _ = runCLI(t, builtIn, "template", "install", "inbox-triage", "--global", "--yes")
	if *code != 1 {
		t.Fatalf("built-in exit %d", *code)
	}
	for _, r := range *seenBuiltIn {
		if r.Path == "/v1/templates/import" {
			t.Fatal("installed a built-in template")
		}
	}
}

func newTplStub(t *testing.T) *tplStub {
	t.Helper()
	t.Setenv("TREBI_HOME", t.TempDir())
	s := &tplStub{}
	s.srv = httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		body := map[string]any{}
		_ = json.NewDecoder(r.Body).Decode(&body)
		s.mu.Lock()
		s.seen = append(s.seen, request.HTTPRequest{Method: r.Method, Path: r.URL.RequestURI(), Body: body, IfMatch: r.Header.Get("If-Match")})
		s.mu.Unlock()
		switch {
		case r.URL.Path == "/v1/workspaces":
			_ = json.NewEncoder(w).Encode(map[string]any{"workspaces": []any{map[string]any{"id": "ws1", "name": "one"}}})
		case r.Method == http.MethodGet && r.URL.Path == "/v1/templates/sales-rep":
			_ = json.NewEncoder(w).Encode(map[string]any{"name": "sales-rep", "source": "workspace", "revision": 3, "inputs": []any{
				map[string]any{"key": "company", "label": "Company", "default": "Acme"},
				map[string]any{"key": "tone", "label": "Tone", "default": "formal"},
				map[string]any{"key": "owner", "label": "Owner"},
			}})
		default:
			_ = json.NewEncoder(w).Encode(map[string]any{"name": "sales-rep", "source": "workspace", "revision": 4})
		}
	}))
	t.Cleanup(s.srv.Close)
	return s
}

// catalogStub answers the catalog search and the catalog check and import. A
// built-in check carries the row built_in.
func catalogStub(t *testing.T, builtIn bool, offline bool) (*APIClient, *[]request.HTTPRequest) {
	t.Helper()
	var seen []request.HTTPRequest
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		req := request.HTTPRequest{Method: r.Method, Path: r.URL.RequestURI()}
		if r.Method == http.MethodPost {
			body := map[string]any{}
			_ = json.NewDecoder(r.Body).Decode(&body)
			req.Body = body
		}
		seen = append(seen, req)
		w.Header().Set("Content-Type", "application/json")
		switch r.URL.Path {
		case "/v1/templates/catalog":
			_ = json.NewEncoder(w).Encode(map[string]any{
				"offline": offline, "stale": false, "generated_at": "2026-12-01T00:00:00Z",
				"entries": []map[string]any{{"name": "sales-helper", "title": "Sales helper", "trust": "reviewed", "latest": "1.2.0", "tags": []string{"work", "marketing"}, "works_with": true}},
			})
		case "/v1/templates/sources/check":
			results := []map[string]any{{"group": "catalog", "check": "catalog", "status": "pass", "message": "ok"}}
			if builtIn {
				results = append(results, map[string]any{"group": "catalog", "check": "built_in", "status": "fail", "message": "This template comes with Trebi. Use it directly."})
			}
			_ = json.NewEncoder(w).Encode(map[string]any{
				"id": "chk_7", "kind": "catalog", "trust": "reviewed", "updates": "approve", "can_import": !builtIn,
				"manifest": map[string]any{"name": "sales-helper", "version": "1.2.0", "publisher": "acme"}, "results": results,
			})
		case "/v1/templates/import":
			w.WriteHeader(http.StatusCreated)
			_ = json.NewEncoder(w).Encode(map[string]any{"name": "mine", "source": "installed"})
		default:
			_ = json.NewEncoder(w).Encode(map[string]any{})
		}
	}))
	t.Cleanup(srv.Close)
	return &APIClient{base: srv.URL, httpClient: srv.Client()}, &seen
}
