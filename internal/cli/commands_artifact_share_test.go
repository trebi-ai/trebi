package cli

import (
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"
)

// shareServer is a daemon with one share route. A PUT makes the share.
type shareServer struct {
	srv    *httptest.Server
	shared bool
	calls  []string
	bodies []map[string]any
}

const shareReply = `{"artifact_id":"art_1","id":"shr_1","url":"https://share.example/s/shr_1","follow":"newest","version":0,"data":"live",
"actions":["data:deals"],"state":"active","uploaded_version":2,"revision":3}`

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
	if put["password"] != "correct horse" || put["data"] != "live" || strings.Join(toStrings(put["actions"]), "|") != "data:deals|db:notes" ||
		put["follow"] != nil || time.Until(at) < 29*24*time.Hour {
		t.Fatalf("put body %v", put)
	}

	s.calls, s.bodies = nil, nil
	if _, err = runCLI(t, s.client(), "artifact", "share", "site", "--version", "3", "--expires", "never"); err != nil {
		t.Fatal(err)
	}
	patch := s.bodies[1]
	if s.calls[1] != "PATCH /v1/artifacts/site/share" || patch["follow"] != "version" || patch["version"] != float64(3) ||
		patch["expires_at"] != "" || patch["password"] != nil {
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
}

func TestParseShareExpiry(t *testing.T) {
	now := time.Date(2026, 12, 6, 12, 0, 0, 0, time.UTC)
	for in, want := range map[string]string{
		"never":                "",
		"7d":                   "2026-12-13T12:00:00Z",
		"30d":                  "2027-01-05T12:00:00Z",
		"36h":                  "2026-12-08T00:00:00Z",
		"2027-02-01T08:00:00Z": "2027-02-01T08:00:00Z",
	} {
		got, err := parseShareExpiry(in, now)
		if err != nil || got != want {
			t.Errorf("%q: got %q, %v; want %q", in, got, err, want)
		}
	}
	for _, bad := range []string{"", "0d", "-3d", "soon", "7"} {
		if got, err := parseShareExpiry(bad, now); err == nil {
			t.Errorf("%q: want an error, got %q", bad, got)
		}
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
		switch {
		case r.Method == http.MethodGet && !s.shared:
			w.WriteHeader(http.StatusNotFound)
			_, _ = w.Write([]byte(`{"error":{"code":"not_found","message":"the artifact is not shared"}}`))
		case r.Method == http.MethodPut:
			s.shared = true
			w.WriteHeader(http.StatusCreated)
			_, _ = w.Write([]byte(shareReply))
		case r.Method == http.MethodDelete:
			s.shared = false
			w.WriteHeader(http.StatusNoContent)
		default:
			_, _ = w.Write([]byte(shareReply))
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
