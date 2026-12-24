package cli

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"
)

// mobileServer is a daemon that answers each mobile route and keeps the
// method, the path, and the body of each call.
type mobileServer struct {
	mu     sync.Mutex
	calls  []string
	bodies []map[string]any
}

func (m *mobileServer) handle(w http.ResponseWriter, r *http.Request) {
	var body map[string]any
	_ = json.NewDecoder(r.Body).Decode(&body)
	m.mu.Lock()
	m.calls, m.bodies = append(m.calls, r.Method+" "+r.URL.Path), append(m.bodies, body)
	m.mu.Unlock()
	w.Header().Set("Content-Type", "application/json")
	switch {
	case r.Method == http.MethodPost && r.URL.Path == "/v1/mobile/pairings":
		_, _ = w.Write([]byte(`{"id":"01OFFER","person":"Fritz","link":"https://pair.trebi.ai/#v=1","expires_at":"2026-12-20T12:10:00Z","uses":1}`))
	case r.Method == http.MethodPatch && r.URL.Path == "/v1/mobile/clients/01PHONE":
		_, _ = w.Write([]byte(`{"id":"01PHONE","name":"Pixel","platform":"ios","scope":"full","person":"Emma"}`))
	case r.Method == http.MethodGet && r.URL.Path == "/v1/mobile/clients":
		_, _ = w.Write([]byte(`{"items":[{"id":"01PHONE","name":"Pixel","person":"Emma","platform":"ios","scope":"full","connected":false},
			{"id":"01MAC","name":"Studio Mac","person":"","platform":"machine","scope":"full","connected":false}]}`))
	case r.Method == http.MethodGet && r.URL.Path == "/v1/mobile/clients/01PHONE/log":
		_, _ = w.Write([]byte(`{"items":[{"at":"2026-12-24T10:00:00Z","kind":"request","text":"GET /v1/inbox status 0 no answer after 10 s"}]}`))
	default:
		http.NotFound(w, r)
	}
}

// got returns the calls and the bodies that the daemon got.
func (m *mobileServer) got() ([]string, []map[string]any) {
	m.mu.Lock()
	defer m.mu.Unlock()
	return m.calls, m.bodies
}

// TestMobilePairPersonFlag: the person flag rides in the body of a pairing,
// and a call with no flag sends no person. The help names the rule.
func TestMobilePairPersonFlag(t *testing.T) {
	client, m := mobileClient(t)
	if _, err := runCLI(t, client, "mobile", "pair", "--person", "Fritz", "--name", "Pixel", "--no-wait"); err != nil {
		t.Fatal(err)
	}
	if _, err := runCLI(t, client, "mobile", "pair", "--no-wait", "--json"); err != nil {
		t.Fatal(err)
	}
	_, bodies := m.got()
	if len(bodies) != 2 || bodies[0]["person"] != "Fritz" || bodies[0]["name"] != "Pixel" {
		t.Fatalf("bodies: %v", bodies)
	}
	if _, ok := bodies[1]["person"]; ok {
		t.Fatalf("no flag sent a person: %v", bodies[1])
	}
	out, err := runCLI(t, client, "mobile", "pair", "--help")
	if err != nil || !strings.Contains(out, "A link for a phone or a tablet needs --person") || !strings.Contains(out, "A link for another machine has no person") {
		t.Fatalf("help: %v %q", err, out)
	}
}

// TestMobileLogCommand: the log of a phone prints as one line for each entry,
// and as the payload with --json.
func TestMobileLogCommand(t *testing.T) {
	client, _ := mobileClient(t)
	out, err := runCLI(t, client, "mobile", "log", "01PHONE", "-n", "5")
	if err != nil || out != "2026-12-24T10:00:00Z  request   GET /v1/inbox status 0 no answer after 10 s\n" {
		t.Fatalf("text: %v %q", err, out)
	}
	out, err = runCLI(t, client, "mobile", "log", "01PHONE", "--json")
	if err != nil || !strings.Contains(out, `"kind": "request"`) {
		t.Fatalf("json: %v %q", err, out)
	}
}

// mobileClient is a CLI client of a mobileServer.
func mobileClient(t *testing.T) (*APIClient, *mobileServer) {
	t.Helper()
	m := &mobileServer{}
	srv := httptest.NewServer(http.HandlerFunc(m.handle))
	t.Cleanup(srv.Close)
	return &APIClient{base: srv.URL, httpClient: srv.Client()}, m
}
