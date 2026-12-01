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

func TestWorkspaceSetAdmins(t *testing.T) {
	var gotMethod, gotURL, gotBody string
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		gotMethod, gotURL = r.Method, r.URL.Path
		b, _ := io.ReadAll(r.Body)
		gotBody = string(b)
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(`{"id":"ws1","name":"acme","admins":["a@example.com"]}`))
	}))
	t.Cleanup(srv.Close)
	client := &APIClient{base: srv.URL, httpClient: srv.Client()}
	if _, err := runCLI(t, client, "workspace", "set", "ws1", "--admins", `["a@example.com"]`); err != nil ||
		gotMethod != "PATCH" || gotURL != "/v1/workspaces/ws1" || !strings.Contains(gotBody, `"admins":["a@example.com"]`) {
		t.Fatalf("set: %v %s %s %s", err, gotMethod, gotURL, gotBody)
	}
	if _, err := runCLI(t, client, "workspace", "set", "ws1", "--admins", `[]`); err != nil || !strings.Contains(gotBody, `"admins":[]`) {
		t.Fatalf("empty list is the daemon's to refuse: %v %s", err, gotBody)
	}
}
