package cli

import (
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

// TestConnectorScopeCommands proves scope shows names, sets a list or
// global, and add and apply send --scope.
func TestConnectorScopeCommands(t *testing.T) {
	var got []string
	scope := `["ws_aaaa1111"]`
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		b, _ := io.ReadAll(r.Body)
		w.Header().Set("Content-Type", "application/json")
		switch {
		case r.URL.Path == "/v1/workspaces":
			_, _ = w.Write([]byte(`{"workspaces":[{"id":"ws_aaaa1111","name":"ocral"},{"id":"ws_bbbb2222","name":"btd"}]}`))
			return
		case r.Method == "GET" && strings.HasPrefix(r.URL.Path, "/v1/connectors/"):
			_, _ = w.Write([]byte(`{"id":"con_01k6abcdefghjkmnpqrstvwxyz","slug":"wa","scope":` + scope + `}`))
			return
		}
		got = append(got, r.Method+" "+r.URL.Path+" "+string(b))
		_, _ = w.Write([]byte(`{"id":"con_01k6abcdefghjkmnpqrstvwxyz","slug":"wa","scope":["global"]}`))
	}))
	t.Cleanup(srv.Close)
	client := &APIClient{base: srv.URL, httpClient: srv.Client()}

	out, err := runCLI(t, client, "connector", "scope", "wa")
	if err != nil || strings.TrimSpace(out) != "wa: ocral" {
		t.Fatalf("show %q %v", out, err)
	}
	out, err = runCLI(t, client, "connector", "scope", "wa", "global")
	if err != nil || strings.TrimSpace(out) != "wa: global" {
		t.Fatalf("set global %q %v", out, err)
	}
	if _, err := runCLI(t, client, "connector", "scope", "wa", "ocral, btd"); err != nil {
		t.Fatal(err)
	}
	if _, err := runCLI(t, client, "connector", "add", "whatsapp", "--scope", "global"); err != nil {
		t.Fatal(err)
	}
	path := filepath.Join(t.TempDir(), "c.yaml")
	if err := os.WriteFile(path, []byte("type: whatsapp\nslug: wa\nfrom: catalog\nscope: [ocral]\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	if _, err := runCLI(t, client, "connector", "apply", "--file", path); err != nil {
		t.Fatal(err)
	}
	if _, err := runCLI(t, client, "connector", "apply", "--file", path, "--scope", "btd"); err != nil {
		t.Fatal(err)
	}
	want := []string{
		`PATCH /v1/connectors/wa {"scope":["global"]}`,
		`PATCH /v1/connectors/wa {"scope":["ocral","btd"]}`,
		`"scope":["global"]`,
		`PATCH /v1/connectors/con_01k6abcdefghjkmnpqrstvwxyz {"scope":["ocral"]}`,
		`PATCH /v1/connectors/con_01k6abcdefghjkmnpqrstvwxyz {"scope":["btd"]}`,
	}
	if len(got) != len(want) {
		t.Fatalf("requests %q", got)
	}
	for i, w := range want {
		if !strings.Contains(got[i], w) {
			t.Fatalf("request %d = %s; want %s", i, got[i], w)
		}
	}
	if !strings.HasPrefix(got[2], "POST /v1/connectors/install ") {
		t.Fatalf("add %s", got[2])
	}
}

// TestConnectorAddLogin proves add sends --login own for each kind of
// connector, and refuses another value before it asks the server.
func TestConnectorAddLogin(t *testing.T) {
	for name, tc := range map[string]struct {
		args  []string
		path  string
		login any
		err   string
	}{
		"catalog name":   {args: []string{"whatsapp", "--login", "own"}, path: "/v1/connectors/install", login: "own"},
		"GitHub link":    {args: []string{"acme/tools/vitally", "--yes", "--login", "own"}, path: "/v1/connectors/install", login: "own"},
		"online address": {args: []string{"https://mcp.example.test/mcp", "--login", "own"}, path: "/v1/connectors", login: "own"},
		"no flag":        {args: []string{"whatsapp"}, path: "/v1/connectors/install"},
		"machine":        {args: []string{"whatsapp", "--login", "machine"}, err: "login must be own"},
	} {
		t.Run(name, func(t *testing.T) {
			var path string
			var body map[string]any
			srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				path, body = r.URL.Path, nil
				_ = json.NewDecoder(r.Body).Decode(&body)
				w.Header().Set("Content-Type", "application/json")
				_, _ = w.Write([]byte(`{"id":"chk_1","slug":"wa","can_install":true}`))
			}))
			t.Cleanup(srv.Close)
			client := &APIClient{base: srv.URL, httpClient: srv.Client()}
			_, err := runCLI(t, client, append([]string{"connector", "add"}, tc.args...)...)
			if tc.err != "" {
				if err == nil || err.Error() != tc.err || path != "" {
					t.Fatalf("err %v, request %s", err, path)
				}
				return
			}
			if err != nil || path != tc.path || body["login"] != tc.login {
				t.Fatalf("err %v, request %s %v", err, path, body)
			}
		})
	}
}
