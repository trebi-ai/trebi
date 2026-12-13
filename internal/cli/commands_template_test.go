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
	if patch["title"] != "Rep" || len(inputs) != 1 || defaults["harness"] != "codex" {
		t.Fatalf("patch body %v", patch)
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
