package cli

import (
	"errors"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
)

func TestSetupCommands(t *testing.T) {
	var gotMethod, gotPath, gotBody string
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		gotMethod, gotPath = r.Method, r.URL.Path
		b, _ := io.ReadAll(r.Body)
		gotBody = string(b)
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(`{"step":"ai","hidden":["pro"],"revision":2}`))
	}))
	t.Cleanup(srv.Close)
	client := &APIClient{base: srv.URL, httpClient: srv.Client()}

	out, err := runCLI(t, client, "setup")
	if err != nil || gotMethod != "GET" || gotPath != "/v1/onboarding" || !strings.Contains(out, "step: ai") || !strings.Contains(out, "hidden: pro") {
		t.Fatalf("status: %v %s %s %q", err, gotMethod, gotPath, out)
	}
	if _, err := runCLI(t, client, "setup", "update", "--step", "done", "--completed", "--hide", "pro", "--revision", "2"); err != nil {
		t.Fatal(err)
	}
	for _, want := range []string{`"step":"done"`, `"completed":true`, `"hide":["pro"]`, `"revision":2`} {
		if gotMethod != "PATCH" || !strings.Contains(gotBody, want) {
			t.Fatalf("update body %s %s", gotMethod, gotBody)
		}
	}
	if _, err := runCLI(t, client, "setup", "update"); err == nil {
		t.Fatal("update with no field must fail")
	}
	if _, err := runCLI(t, client, "setup", "restart"); err != nil || gotMethod != "POST" || gotPath != "/v1/onboarding/restart" {
		t.Fatalf("restart: %v %s %s", err, gotMethod, gotPath)
	}
}

func TestWorkspaceHandleCheckAndSetHandle(t *testing.T) {
	var gotMethod, gotURL, gotBody string
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		gotMethod, gotURL = r.Method, r.URL.RequestURI()
		b, _ := io.ReadAll(r.Body)
		gotBody = string(b)
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(`{"ok":false,"reason":"taken"}`))
	}))
	t.Cleanup(srv.Close)
	client := &APIClient{base: srv.URL, httpClient: srv.Client()}

	out, err := runCLI(t, client, "workspace", "handle-check", "acme", "--workspace", "ws1")
	if err != nil || gotMethod != "GET" || gotURL != "/v1/workspaces/handle-check?handle=acme&workspace=ws1" || !strings.Contains(out, "taken") {
		t.Fatalf("check: %v %s %s %q", err, gotMethod, gotURL, out)
	}
	if _, err := runCLI(t, client, "workspace", "set", "ws1", "--handle", "acme"); err != nil || gotMethod != "PATCH" || !strings.Contains(gotBody, `"handle":"acme"`) {
		t.Fatalf("set: %v %s %s", err, gotMethod, gotBody)
	}
}

func TestWorkspaceCreateAdminFlag(t *testing.T) {
	client := &APIClient{base: "http://127.0.0.1:1", httpClient: http.DefaultClient}
	cases := []struct {
		name     string
		args     []string
		wantGate bool
	}{
		{"local, no admin", []string{"workspace", "add", "/tmp/x"}, true},
		{"pathless, no admin", []string{"workspace", "add", "--create", "--name", "x"}, true},
		{"remote path, no admin", []string{"workspace", "add", "--url", "http://127.0.0.1:1", "/tmp/x"}, true},
		{"remote link has no admin", []string{"workspace", "add", "--url", "http://127.0.0.1:1", "--id", "ws1"}, false},
	}
	for _, tc := range cases {
		_, err := runCLI(t, client, tc.args...)
		if got := errors.Is(err, errAdminRequired); got != tc.wantGate {
			t.Errorf("%s: gate = %v, err = %v", tc.name, got, err)
		}
	}
}

// TestWorkspaceSetPeople proves --people reaches the patch with the roles,
// and that the removed --admins flag fails.
func TestWorkspaceSetPeople(t *testing.T) {
	var gotMethod, gotURL, gotBody string
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		gotMethod, gotURL = r.Method, r.URL.Path
		b, _ := io.ReadAll(r.Body)
		gotBody = string(b)
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(`{"id":"ws1","name":"acme","people":[{"name":"a","ids":["a@example.com"],"role":"admin"}]}`))
	}))
	t.Cleanup(srv.Close)
	client := &APIClient{base: srv.URL, httpClient: srv.Client()}
	people := `[{"name":"a","ids":["a@example.com"],"role":"admin"}]`
	if _, err := runCLI(t, client, "workspace", "set", "ws1", "--people", people); err != nil ||
		gotMethod != "PATCH" || gotURL != "/v1/workspaces/ws1" || !strings.Contains(gotBody, `"people":[{"ids":["a@example.com"],"name":"a","role":"admin"}]`) {
		t.Fatalf("set: %v %s %s %s", err, gotMethod, gotURL, gotBody)
	}
	if _, err := runCLI(t, client, "workspace", "set", "ws1", "--admins", `["a@example.com"]`); err == nil {
		t.Fatal("--admins is gone and must fail")
	}
}

// TestWorkspaceAddAdminName proves each --admin address makes one admin
// person: the first takes --admin-name, and each other name is the local
// part of its address. A remote add takes the injected client.
func TestWorkspaceAddAdminName(t *testing.T) {
	var gotPath string
	var gotBody []byte
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		gotPath = r.URL.Path
		gotBody, _ = io.ReadAll(r.Body)
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(`{"id":"ws1","name":"acme","path":"/tmp/x"}`))
	}))
	t.Cleanup(srv.Close)
	client := &APIClient{base: srv.URL, httpClient: srv.Client()}
	// A remote add links the workspace and makes it sticky: undo both, so the
	// next test starts with no remote context.
	t.Cleanup(func() {
		if err := RemoveLinkedWorkspace("ws1"); err != nil {
			t.Error(err)
		}
		if err := ClearStickyContext(); err != nil {
			t.Error(err)
		}
	})
	add := "workspace add /tmp/x --url " + srv.URL + " --skip-check "
	for _, tc := range []struct {
		name string
		args string
		want string
	}{
		{"local part", "--admin you@acme.com", `"people":[{"name":"you","ids":["you@acme.com"],"role":"admin"}]`},
		{"admin name", "--admin you@acme.com --admin-name You", `"people":[{"name":"You","ids":["you@acme.com"],"role":"admin"}]`},
		{"two admins", "--admin you@acme.com --admin me@acme.com --admin-name You",
			`"people":[{"name":"You","ids":["you@acme.com"],"role":"admin"},{"name":"me","ids":["me@acme.com"],"role":"admin"}]`},
	} {
		if _, err := runCLI(t, client, strings.Fields(add+tc.args)...); err != nil || gotPath != "/v1/workspaces" || !strings.Contains(string(gotBody), tc.want) {
			t.Errorf("%s: %v %s %s", tc.name, err, gotPath, gotBody)
		}
	}
}

// TestWorkspacePersonSet proves the person command sends the role or the
// ids of one person to its route, with confirm for --yes.
func TestWorkspacePersonSet(t *testing.T) {
	var gotMethod, gotURL, gotBody string
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		gotMethod, gotURL = r.Method, r.URL.RequestURI()
		b, _ := io.ReadAll(r.Body)
		gotBody = string(b)
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(`{"name":"Fritz","ids":["fritz@example.com"],"role":"member"}`))
	}))
	t.Cleanup(srv.Close)
	client := &APIClient{base: srv.URL, httpClient: srv.Client()}
	for _, tc := range []struct {
		name string
		args []string
		url  string
		body string
	}{
		{"role", []string{"workspace", "person", "set", "ws1", "Fritz", "--role", "member"}, "/v1/workspaces/ws1/people/Fritz", `{"role":"member"}`},
		{"ids", []string{"workspace", "person", "set", "ws1", "Fritz", "--ids", "a@x.io, b@x.io"}, "/v1/workspaces/ws1/people/Fritz", `{"ids":["a@x.io","b@x.io"]}`},
		{"yes", []string{"workspace", "person", "set", "ws1", "Fritz", "--role", "admin", "--yes"}, "/v1/workspaces/ws1/people/Fritz?confirm=1", `{"role":"admin"}`},
		{"the workspace flag", []string{"-w", "ws1", "workspace", "person", "set", "Fritz", "--role", "admin"}, "/v1/workspaces/ws1/people/Fritz", `{"role":"admin"}`},
	} {
		out, err := runCLI(t, client, tc.args...)
		if err != nil || gotMethod != "PATCH" || gotURL != tc.url || gotBody != tc.body || !strings.Contains(out, "updated Fritz: role member, ids fritz@example.com") {
			t.Errorf("%s: %v %s %s %s %q", tc.name, err, gotMethod, gotURL, gotBody, out)
		}
	}
	for _, args := range [][]string{
		{"workspace", "person", "set", "ws1", "Fritz"},
		{"workspace", "person", "set"},
	} {
		if _, err := runCLI(t, client, args...); err == nil {
			t.Errorf("%v: must fail", args)
		}
	}
}
