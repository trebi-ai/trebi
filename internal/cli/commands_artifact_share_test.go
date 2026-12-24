package cli

import (
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"
)

// shareServer is a daemon with the share and saved password routes. A PUT makes the share.
type shareServer struct {
	refusal string // the 409 body of a new share; "" makes the share
	srv     *httptest.Server
	shared  bool
	access  string
	patch   string // the access of a PATCH answer, when it differs from access
	calls   []string
	bodies  []map[string]any
}

const shareReply = `{"artifact_id":"art_1","id":"shr_1","url":"https://share.example/s/shr_1","follow":"newest","version":0,"data":"live",
"actions":["data:deals"],"state":"active","uploaded_version":2,"revision":3,%s}`

const sharePasswordReply = `{"id":"spw_1","name":"Clients","used_by":2,"password_version":1,"revision":1,
"changed_at":"2026-12-01T10:00:00Z","created_at":"2026-12-01T10:00:00Z","updated_at":"2026-12-01T10:00:00Z"}`

func TestArtifactShareCommand(t *testing.T) {
	s := newShareServer(t)
	if _, err := runCLI(t, s.client(), "artifact", "share", "site"); err == nil || len(s.calls) != 1 {
		t.Fatalf("a new share with no password: err %v calls %v", err, s.calls)
	}

	s.calls, s.bodies = nil, nil
	out, err := runCLIWithInput(t, s.client(), "correct horse\n", "artifact", "share", "site", "--password-stdin", "--expires", "30d",
		"--data", "live", "--actions", "data:deals, db:notes", "--yes")
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(out, "https://share.example/s/shr_1") || strings.Contains(out, "correct horse") {
		t.Fatalf("out %q", out)
	}
	if len(s.calls) != 2 || s.calls[0] != "GET /v1/artifacts/site/share" || s.calls[1] != "PUT /v1/artifacts/site/share?confirm=1" {
		t.Fatalf("calls %v", s.calls)
	}
	put := s.bodies[1]
	at, _ := time.Parse(time.RFC3339, put["expires_at"].(string))
	if put["access"] != "password" || put["password"] != "correct horse" || put["data"] != "live" || strings.Join(toStrings(put["actions"]), "|") != "data:deals|db:notes" ||
		put["follow"] != nil || time.Until(at) < 29*24*time.Hour {
		t.Fatalf("put body %v", put)
	}

	s.calls, s.bodies = nil, nil
	if _, err = runCLI(t, s.client(), "artifact", "share", "site", "--version", "3", "--expires", "never"); err != nil {
		t.Fatal(err)
	}
	patch := s.bodies[1]
	if s.calls[1] != "PATCH /v1/artifacts/site/share" || patch["follow"] != "version" || patch["version"] != float64(3) ||
		patch["expires_at"] != "" || patch["password"] != nil || patch["access"] != nil {
		t.Fatalf("patch %v %v", s.calls, patch)
	}
	if _, err = runCLI(t, s.client(), "artifact", "share", "site", "--newest", "--version", "3"); err == nil {
		t.Fatal("--newest and --version together must fail")
	}

	s.calls = nil
	if out, err = runCLI(t, s.client(), "artifact", "share", "stop", "site", "--yes"); err != nil || !strings.Contains(out, "stopped sharing site") ||
		s.calls[0] != "DELETE /v1/artifacts/site/share?confirm=1" {
		t.Fatalf("stop: %q %v %v", out, err, s.calls)
	}
	if out, err = runCLI(t, s.client(), "artifact", "share", "sync", "site"); err != nil || !strings.Contains(out, "state:    active") {
		t.Fatalf("sync: %q %v", out, err)
	}

	const refused = `{"error":{"code":"review_required","message":"Not yet.","details":{"version":1,"state":"%s","reason":"","high":0}}}`
	for state, want := range map[string]string{
		"none":    "Not yet.\nStart it: trebi app review site --full --wait -w ws1",
		"blocked": "Not yet.",
	} {
		s.shared, s.refusal = false, fmt.Sprintf(refused, state)
		if _, err = runCLI(t, s.client(), "artifact", "share", "site", "--public", "-w", "ws1"); err == nil || err.Error() != want {
			t.Fatalf("a refused share, %s: %v", state, err)
		}
	}
}

func TestArtifactShareAccessFlags(t *testing.T) {
	s := newShareServer(t)
	s.access = "public"
	out, err := runCLI(t, s.client(), "artifact", "share", "site", "--public")
	if err != nil || s.bodies[1]["access"] != "public" || s.bodies[1]["password"] != nil {
		t.Fatalf("public: %v %v", err, s.bodies)
	}
	if !strings.Contains(out, "access:   anyone with the link") {
		t.Fatalf("public out %q", out)
	}
	if a, ok := s.bodies[1]["actions"].([]any); !ok || len(a) != 0 {
		t.Fatalf("public must clear the actions: %v", s.bodies[1])
	}
	s.calls, s.bodies = nil, nil
	if _, err = runCLI(t, s.client(), "artifact", "share", "site", "--public", "--actions", "data:deals"); err != nil {
		t.Fatal(err)
	}
	if a, _ := s.bodies[1]["actions"].([]any); len(a) != 1 || a[0] != "data:deals" {
		t.Fatalf("explicit actions: %v", s.bodies[1])
	}

	s.calls, s.bodies, s.access, s.shared, s.patch = nil, nil, "", true, "public"
	out, err = runCLI(t, s.client(), "artifact", "share", "site", "--public", "--json")
	if err != nil || strings.Contains(out, "spw_1") || strings.Contains(out, "Clients") {
		t.Fatalf("a public answer must not keep the saved password of the GET: %v %s", err, out)
	}
	s.patch = ""

	s.calls, s.bodies, s.access = nil, nil, "password"
	out, err = runCLI(t, s.client(), "artifact", "share", "site", "--generate")
	if err != nil {
		t.Fatal(err)
	}
	if s.calls[0] != "GET /v1/share-passwords/generate" || s.calls[2] != "PATCH /v1/artifacts/site/share" ||
		s.bodies[2]["access"] != "password" || s.bodies[2]["password"] != "plum orbit" {
		t.Fatalf("generate: %v %v", s.calls, s.bodies)
	}
	if !strings.Contains(out, "password: plum orbit\n") || !strings.Contains(out, "link with password: https://share.example/s/shr_1#pw=plum%20orbit") {
		t.Fatalf("generate out %q", out)
	}

	s.calls, s.bodies = nil, nil
	if _, err = runCLI(t, s.client(), "artifact", "share", "site", "--saved-password", "Clients"); err != nil {
		t.Fatal(err)
	}
	if b := s.bodies[1]; b["access"] != "saved" || b["saved_password"] != "Clients" || b["password"] != nil {
		t.Fatalf("saved body %v", b)
	}

	s.calls = nil
	if _, err = runCLI(t, s.client(), "artifact", "share", "site", "--public", "--saved-password", "Clients"); err == nil || len(s.calls) != 0 {
		t.Fatalf("two access flags: err %v calls %v", err, s.calls)
	}
}

func TestSharePasswordCommands(t *testing.T) {
	s := newShareServer(t)
	out, err := runCLI(t, s.client(), "artifact", "share", "password", "list")
	if err != nil || !strings.Contains(out, "Clients") || !strings.Contains(out, "2 shares") || strings.Contains(out, "plum") {
		t.Fatalf("list: %q %v", out, err)
	}

	s.calls, s.bodies = nil, nil
	if out, err = runCLI(t, s.client(), "artifact", "share", "password", "add", "Clients"); err != nil || strings.Contains(out, "password:") {
		t.Fatalf("add: %q %v", out, err)
	}
	if s.calls[0] != "POST /v1/share-passwords" || s.bodies[0]["name"] != "Clients" || s.bodies[0]["password"] != nil {
		t.Fatalf("add: %v %v", s.calls, s.bodies)
	}

	s.calls, s.bodies = nil, nil
	if out, err = runCLI(t, s.client(), "artifact", "share", "password", "add", "Clients", "--generate"); err != nil ||
		!strings.Contains(out, "password: plum orbit") || s.bodies[1]["password"] != "plum orbit" {
		t.Fatalf("add generate: %q %v %v", out, err, s.bodies)
	}

	s.calls, s.bodies = nil, nil
	if _, err = runCLIWithInput(t, s.client(), "fig lamp\n", "artifact", "share", "password", "change", "Clients", "--password-stdin", "--yes"); err != nil {
		t.Fatal(err)
	}
	if s.calls[0] != "PATCH /v1/share-passwords/Clients?confirm=1" || s.bodies[0]["password"] != "fig lamp" || s.bodies[0]["name"] != nil {
		t.Fatalf("change: %v %v", s.calls, s.bodies)
	}
	if _, err = runCLI(t, s.client(), "artifact", "share", "password", "change", "Clients"); err == nil {
		t.Fatal("change with no value flag must fail")
	}

	s.calls, s.bodies = nil, nil
	if _, err = runCLI(t, s.client(), "artifact", "share", "password", "rename", "Clients", "Partners"); err != nil ||
		s.calls[0] != "PATCH /v1/share-passwords/Clients" || s.bodies[0]["name"] != "Partners" || s.bodies[0]["password"] != nil {
		t.Fatalf("rename: %v %v %v", err, s.calls, s.bodies)
	}

	s.calls = nil
	if out, err = runCLI(t, s.client(), "artifact", "share", "password", "delete", "Clients", "--yes"); err != nil ||
		s.calls[0] != "DELETE /v1/share-passwords/Clients?confirm=1" || !strings.Contains(out, "deleted saved password Clients") {
		t.Fatalf("delete: %q %v %v", out, err, s.calls)
	}

	if out, err = runCLI(t, s.client(), "artifact", "share", "password", "reveal", "Clients"); err != nil || out != "plum orbit\n" {
		t.Fatalf("reveal: %q %v", out, err)
	}
	if out, err = runCLI(t, s.client(), "artifact", "share", "password", "generate", "--json"); err != nil || !strings.Contains(out, `"password": "plum orbit"`) {
		t.Fatalf("generate: %q %v", out, err)
	}
}

func newShareServer(t *testing.T) *shareServer {
	t.Helper()
	s := &shareServer{}
	s.srv = httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		raw, _ := io.ReadAll(r.Body)
		var body map[string]any
		_ = json.Unmarshal(raw, &body)
		s.calls = append(s.calls, r.Method+" "+r.URL.RequestURI())
		s.bodies = append(s.bodies, body)
		w.Header().Set("Content-Type", "application/json")
		access := `"access":"saved","password_id":"spw_1","password_name":"Clients"`
		if s.access != "" {
			access = `"access":"` + s.access + `"`
		}
		if r.Method == http.MethodPatch && s.patch != "" {
			access = `"access":"` + s.patch + `"`
		}
		switch path := r.URL.Path; {
		case path == "/v1/share-passwords/generate" || strings.HasSuffix(path, "/reveal"):
			_, _ = w.Write([]byte(`{"password":"plum orbit"}`))
		case path == "/v1/share-passwords" && r.Method == http.MethodGet:
			_, _ = w.Write([]byte(`{"items":[` + sharePasswordReply + `]}`))
		case strings.HasPrefix(path, "/v1/share-passwords") && r.Method == http.MethodDelete:
			w.WriteHeader(http.StatusNoContent)
		case strings.HasPrefix(path, "/v1/share-passwords"):
			_, _ = w.Write([]byte(sharePasswordReply))
		case path == "/v1/artifacts/site":
			_, _ = w.Write([]byte(`{"id":"art_1","name":"site","title":"Q3 deals"}`))
		case r.Method == http.MethodGet && !s.shared:
			w.WriteHeader(http.StatusNotFound)
			_, _ = w.Write([]byte(`{"error":{"code":"not_found","message":"the artifact is not shared"}}`))
		case r.Method == http.MethodPut && s.refusal != "":
			w.WriteHeader(http.StatusConflict)
			_, _ = w.Write([]byte(s.refusal))
		case r.Method == http.MethodPut:
			s.shared = true
			w.WriteHeader(http.StatusCreated)
			_, _ = fmt.Fprintf(w, shareReply, access)
		case r.Method == http.MethodDelete:
			s.shared = false
			w.WriteHeader(http.StatusNoContent)
		default:
			_, _ = fmt.Fprintf(w, shareReply, access)
		}
	}))
	t.Cleanup(s.srv.Close)
	return s
}

func (s *shareServer) client() *APIClient {
	return &APIClient{base: s.srv.URL, httpClient: s.srv.Client()}
}

func toStrings(v any) []string {
	var out []string
	for _, x := range v.([]any) {
		out = append(out, x.(string))
	}
	return out
}
