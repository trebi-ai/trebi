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

// TestMobilePerson: mobile person sends the name in a patch of the phone and
// nothing else. A call with no name sends nothing.
func TestMobilePerson(t *testing.T) {
	client, m := mobileClient(t)
	out, err := runCLI(t, client, "mobile", "person", "01PHONE", "Emma")
	if err != nil {
		t.Fatal(err)
	}
	calls, bodies := m.got()
	if len(calls) != 1 || calls[0] != "PATCH /v1/mobile/clients/01PHONE" || len(bodies[0]) != 1 || bodies[0]["person"] != "Emma" {
		t.Fatalf("calls %v bodies %v", calls, bodies)
	}
	if !strings.Contains(out, "person Emma") {
		t.Fatalf("output: %q", out)
	}
	for _, args := range [][]string{{"mobile", "person"}, {"mobile", "person", "01PHONE"}} {
		if _, err := runCLI(t, client, args...); err == nil || !strings.Contains(err.Error(), "usage: trebi mobile person <id> <name>") {
			t.Errorf("%v: %v", args, err)
		}
	}
	if calls, _ = m.got(); len(calls) != 1 {
		t.Fatalf("a call with no name sent a request: %v", calls)
	}
}

// TestMobileListPerson: the phone list has a Person column, and a machine
// shows none.
func TestMobileListPerson(t *testing.T) {
	client, _ := mobileClient(t)
	out, err := runCLI(t, client, "mobile", "ls")
	if err != nil {
		t.Fatal(err)
	}
	for _, want := range []string{"PERSON", "Emma", "Studio Mac"} {
		if !strings.Contains(out, want) {
			t.Errorf("list lacks %q:\n%s", want, out)
		}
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
