package cli

import (
	"bytes"
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/trebi-ai/trebi/internal/home"
)

func TestToolCommands(t *testing.T) {
	type call struct{ method, path, body string }
	var calls []call
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		b, _ := io.ReadAll(r.Body)
		calls = append(calls, call{r.Method, r.URL.Path, strings.TrimSpace(string(b))})
		switch {
		case r.Method == "DELETE" && r.URL.Path == "/v1/tools/jq":
			w.WriteHeader(http.StatusNoContent)
		case r.URL.Path == "/v1/tools":
			_, _ = io.WriteString(w, `{"items":[{"name":"ffmpeg","version":"8.1.1","state":"ready","layer":"trebi","used_by":["ws1"]}],"hooks":{"state":"off"}}`)
		default:
			_, _ = io.WriteString(w, `{}`)
		}
	}))
	t.Cleanup(srv.Close)
	client := &APIClient{base: srv.URL, httpClient: srv.Client()}

	out, err := runCLI(t, client, "tool", "ls")
	if err != nil || !strings.Contains(out, "ffmpeg") || !strings.Contains(out, "8.1.1") || !strings.Contains(out, "outside Trebi: off") ||
		!strings.Contains(out, "SKILL") || !strings.Contains(out, "MCP") || !strings.Contains(out, "LOGIN") {
		t.Fatalf("ls: %v\n%s", err, out)
	}
	cases := []struct {
		args []string
		want call
	}{
		{[]string{"tool", "show", "ffmpeg"}, call{"GET", "/v1/tools/ffmpeg", ""}},
		{[]string{"tool", "add", "rg", "--from", "aqua:BurntSushi/ripgrep"}, call{"POST", "/v1/tools", `{"name":"rg","from":"aqua:BurntSushi/ripgrep"}`}},
		{[]string{"tool", "rm", "jq"}, call{"DELETE", "/v1/tools/jq", ""}},
		{[]string{"tool", "pin", "node", "--keep"}, call{"POST", "/v1/tools/node/pin", `{"keep":true}`}},
		{[]string{"tool", "sync"}, call{"POST", "/v1/tools/sync", `{}`}},
		{[]string{"tool", "import", "--from", "runs"}, call{"POST", "/v1/tools/import", `{"from":["runs"],"dry_run":true}`}},
		{[]string{"tool", "import", "--from", "claude", "--select", "jq", "--yes"}, call{"POST", "/v1/tools/import", `{"from":["claude"],"select":["jq"]}`}},
		{[]string{"tool", "hooks"}, call{"GET", "/v1/tools/hooks", ""}},
		{[]string{"tool", "hooks", "--on"}, call{"PUT", "/v1/tools/hooks", `{"on":true}`}},
		{[]string{"tool", "need", "ls", "-w", "ws1"}, call{"GET", "/v1/workspaces/ws1/tools", ""}},
		{[]string{"tool", "need", "add", "jq", "-w", "ws1"}, call{"POST", "/v1/workspaces/ws1/tools", `{"name":"jq"}`}},
		{[]string{"tool", "need", "rm", "jq", "-w", "ws1"}, call{"DELETE", "/v1/workspaces/ws1/tools/jq", ""}},
		{[]string{"tool", "ask", "add", "ta_1"}, call{"POST", "/v1/tools/asks/ta_1/add", ""}},
		{[]string{"tool", "ask", "dismiss", "ta_1", "--json"}, call{"POST", "/v1/tools/asks/ta_1/dismiss", ""}},
		{[]string{"tool", "login", "himalaya"}, call{"POST", "/v1/tools/himalaya/login", ""}},
		{[]string{"tool", "logout", "himalaya"}, call{"POST", "/v1/tools/himalaya/logout", ""}},
		{[]string{"tool", "env", "rm", "slack-cli", "SLACK_TOKEN"}, call{"DELETE", "/v1/tools/slack-cli/env/SLACK_TOKEN", ""}},
	}
	for _, tc := range cases {
		calls = nil
		if out, err := runCLI(t, client, tc.args...); err != nil {
			t.Fatalf("%v: %v\n%s", tc.args, err, out)
		}
		if len(calls) == 0 {
			t.Fatalf("%v: no request", tc.args)
		}
		got := calls[len(calls)-1]
		if got.method != tc.want.method || got.path != tc.want.path || !sameJSON(got.body, tc.want.body) {
			t.Fatalf("%v: got %+v, want %+v", tc.args, got, tc.want)
		}
	}
	valueFile := filepath.Join(t.TempDir(), "token.txt")
	if err := os.WriteFile(valueFile, []byte("xoxb-tok\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	calls = nil
	if out, err := runCLI(t, client, "tool", "env", "set", "slack-cli", "SLACK_TOKEN", "--value-file", valueFile); err != nil {
		t.Fatalf("env set: %v\n%s", err, out)
	}
	if got := calls[len(calls)-1]; got.method != "PUT" || got.path != "/v1/tools/slack-cli/env/SLACK_TOKEN" || !sameJSON(got.body, `{"value":"xoxb-tok"}`) {
		t.Fatalf("env set call %+v", got)
	}
	if _, err := runCLI(t, client, "tool", "hooks", "--on", "--off"); err == nil {
		t.Fatal("hooks --on --off passed")
	}
	if _, err := runCLI(t, client, "tool", "show"); err == nil {
		t.Fatal("show with no name passed")
	}
}

func TestRunToolbed(t *testing.T) {
	var out, errOut bytes.Buffer
	if code := RunToolbed(t.Context(), []string{"toolbed", "--help"}, strings.NewReader(""), &out, &errOut); code != 0 {
		t.Fatalf("help exit %d: %s", code, errOut.String())
	}
	for _, want := range []string{"sync", "pin", "skills", home.ToolbedDir()} {
		if !strings.Contains(out.String(), want) {
			t.Fatalf("help lacks %q:\n%s", want, out.String())
		}
	}
	out.Reset()
	if code := RunToolbed(t.Context(), []string{"toolbed", "nosuch"}, strings.NewReader(""), &out, &errOut); code != 2 {
		t.Fatalf("usage exit %d", code)
	}
}

func TestIsToolbed(t *testing.T) {
	for argv0, want := range map[string]bool{
		"toolbed": true, "/x/bin/toolbed": true, "toolbed.exe": true,
		"agent-toolbed": false, "trebi": false,
	} {
		if got := IsToolbed(argv0); got != want {
			t.Errorf("IsToolbed(%q) = %v", argv0, got)
		}
	}
}

func sameJSON(a, b string) bool {
	if a == "" || b == "" {
		return a == b
	}
	var x, y any
	if json.Unmarshal([]byte(a), &x) != nil || json.Unmarshal([]byte(b), &y) != nil {
		return false
	}
	xa, _ := json.Marshal(x)
	ya, _ := json.Marshal(y)
	return bytes.Equal(xa, ya)
}
