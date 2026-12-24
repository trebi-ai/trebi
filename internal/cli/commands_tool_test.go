package cli

import (
	"bytes"
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"github.com/trebi-ai/trebi/internal/home"
)

func TestToolCommands(t *testing.T) {
	type call struct{ method, path, body string }
	var calls []call
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		b, _ := io.ReadAll(r.Body)
		calls = append(calls, call{r.Method, r.URL.RequestURI(), strings.TrimSpace(string(b))})
		switch {
		case r.Method == "DELETE" && r.URL.Path == "/v1/tools/jq":
			w.WriteHeader(http.StatusNoContent)
		case r.URL.Path == "/v1/tools":
			_, _ = io.WriteString(w, `{"items":[{"name":"ffmpeg","version":"8.1.1","state":"ready","layer":"trebi","used_by":["ws1"]}],"hooks":{"state":"off"}}`)
		case r.Method == "GET" && r.URL.Path == "/v1/tool-items":
			_, _ = io.WriteString(w, `{"items":[{"id":"mcp_1","kind":"mcp","name":"docs"},{"id":"ins_1","kind":"instruction","name":"Style"},{"id":"skill_1","kind":"skill","name":"style"}]}`)
		case r.URL.Path == "/v1/tool-items/ins_1":
			_, _ = io.WriteString(w, `{"id":"ins_1","hash":"h1"}`)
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
		{[]string{"tool", "instructions"}, call{"GET", "/v1/tools/instructions", ""}},
		{[]string{"tool", "instructions", "diff"}, call{"GET", "/v1/tools/instructions/diff", ""}},
		{[]string{"tool", "instructions", "diff", "codex"}, call{"GET", "/v1/tools/instructions/diff?harness=codex", ""}},
		{[]string{"tool", "instructions", "set", "own", "--harness", "claude", "--harness", "codex"}, call{"PUT", "/v1/tools/instructions", `{"from":"own","harnesses":["claude","codex"]}`}},
		{[]string{"tool", "instructions", "set", "own", "--dry-run"}, call{"PUT", "/v1/tools/instructions", `{"from":"own","dry_run":true}`}},
		{[]string{"tool", "instructions", "set", "--off"}, call{"PUT", "/v1/tools/instructions", `{"off":true}`}},
		{[]string{"tool", "instructions", "import", "claude", "--yes"}, call{"POST", "/v1/tools/instructions/import", `{"harness":"claude","confirm":true}`}},
		{[]string{"tool", "instructions", "import", "claude", "--dry-run"}, call{"POST", "/v1/tools/instructions/import", `{"harness":"claude","dry_run":true}`}},
		{[]string{"tool", "instructions", "scan", "/repo"}, call{"POST", "/v1/tools/instructions/scan", `{"root":"/repo"}`}},
		{[]string{"tool", "instructions", "scan", "/repo", "--fix", "--yes"}, call{"POST", "/v1/tools/instructions/scan", `{"root":"/repo","fix":true,"confirm":true}`}},
		{[]string{"tool", "instructions", "scan", "/repo", "--fix", "--dry-run"}, call{"POST", "/v1/tools/instructions/scan", `{"root":"/repo","fix":true,"dry_run":true}`}},
		{[]string{"tool", "need", "ls", "-w", "ws1"}, call{"GET", "/v1/workspaces/ws1/tools", ""}},
		{[]string{"tool", "need", "add", "jq", "-w", "ws1"}, call{"POST", "/v1/workspaces/ws1/tools", `{"name":"jq"}`}},
		{[]string{"tool", "need", "rm", "jq", "-w", "ws1"}, call{"DELETE", "/v1/workspaces/ws1/tools/jq", ""}},
		{[]string{"tool", "ask", "add", "ta_1"}, call{"POST", "/v1/tools/asks/ta_1/add", ""}},
		{[]string{"tool", "ask", "dismiss", "ta_1", "--json"}, call{"POST", "/v1/tools/asks/ta_1/dismiss", ""}},
		{[]string{"tool", "items", "ls", "--refresh"}, call{"GET", "/v1/tool-items?refresh=1", ""}},
		{[]string{"tool", "items", "show", "docs"}, call{"GET", "/v1/tool-items/mcp_1", ""}},
		{[]string{"tool", "items", "off", "--harness", "codex", "docs", "ins_1"}, call{"PATCH", "/v1/tool-items", `{"changes":[{"id":"mcp_1","on":false,"harness":"codex"},{"id":"ins_1","on":false,"harness":"codex"}]}`}},
		{[]string{"tool", "items", "on", "docs"}, call{"PATCH", "/v1/tool-items", `{"changes":[{"id":"mcp_1","on":true}]}`}},
		{[]string{"tool", "items", "add", "mcp", "files", "npx files"}, call{"POST", "/v1/tool-items", `{"kind":"mcp","name":"files","source":"npx files"}`}},
		{[]string{"tool", "items", "edit", "ins_1", "Short."}, call{"PUT", "/v1/tool-items/ins_1/text", `{"hash":"h1","text":"Short."}`}},
		{[]string{"tool", "items", "rm", "docs"}, call{"DELETE", "/v1/tool-items/mcp_1", ""}},
		{[]string{"tool", "items", "copy", "ins_1", "Mine"}, call{"POST", "/v1/tool-items/ins_1/copy", `{"name":"Mine"}`}},
		{[]string{"tool", "items", "login", "docs"}, call{"POST", "/v1/tool-items/mcp_1/login", ""}},
		{[]string{"tool", "items", "logout", "docs"}, call{"POST", "/v1/tool-items/mcp_1/logout", ""}},
		{[]string{"tool", "items", "preview", "codex"}, call{"GET", "/v1/tool-items/preview?harness=codex", ""}},
		{[]string{"tool", "items", "seen", "--reviewed"}, call{"POST", "/v1/tool-items/seen", `{"reviewed":true}`}},
		{[]string{"mcp", "remove", "--client", "claude"}, call{"DELETE", "/v1/mcp/clients/claude", ""}},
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
	for _, args := range [][]string{
		{"tool", "instructions", "set"}, {"tool", "instructions", "set", "own", "--off"},
		{"tool", "instructions", "import"}, {"tool", "instructions", "diff", "a", "b"},
		{"tool", "instructions", "scan", "a", "b"},
	} {
		if _, err := runCLI(t, client, args...); err == nil {
			t.Fatalf("%v passed", args)
		}
	}
	// A scan with no root sends the current folder as an absolute path.
	calls = nil
	if _, err := runCLI(t, client, "tool", "instructions", "scan"); err != nil || len(calls) != 1 {
		t.Fatalf("scan: %v %v", err, calls)
	}
	var sent struct {
		Root string `json:"root"`
	}
	if err := json.Unmarshal([]byte(calls[0].body), &sent); err != nil || !filepath.IsAbs(sent.Root) {
		t.Fatalf("scan sent %s", calls[0].body)
	}
}

// TestToolInstructionsApply proves that a write with no --yes shows the plan
// of a confirm_required reply, asks once, and sends confirm only after a
// yes. A reply that needs no confirm prints the result and asks nothing.
func TestToolInstructionsApply(t *testing.T) {
	const (
		claude = "/home/u/.claude/CLAUDE.md"
		plan   = `{"harness":"claude","from":"` + claude + `","sync":[{"harness":"claude","path":"` + claude + `","action":"replace"}]}`
		done   = `{"harness":"claude","from":"` + claude + `","backup":"/atb/backups/1/instructions"}`
	)
	var bodies []string
	accept := false // the daemon has nothing to write and answers the first call
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		raw, _ := io.ReadAll(r.Body)
		bodies = append(bodies, string(raw))
		w.Header().Set("Content-Type", "application/json")
		switch body := string(raw); {
		case strings.Contains(body, `"confirm":true`), accept:
			_, _ = io.WriteString(w, done)
		case strings.Contains(body, `"dry_run":true`):
			_, _ = io.WriteString(w, plan)
		default:
			w.WriteHeader(http.StatusBadRequest)
			_, _ = io.WriteString(w, `{"error":{"code":"validation","message":"repeat it with confirm: true once the user agrees","details":{"confirm_required":true,"plan":`+plan+`}}}`)
		}
	}))
	t.Cleanup(srv.Close)
	client := &APIClient{base: srv.URL, httpClient: srv.Client()}
	ask, dry, confirm := `{"harness":"claude"}`, `{"dry_run":true,"harness":"claude"}`, `{"confirm":true,"harness":"claude"}`
	args := []string{"tool", "instructions", "import", "claude"}

	// With no terminal, the command names the line with --yes and exits 2.
	noTerminal(t)
	code := captureExit(t)
	out, err := runCLI(t, client, args...)
	if err == nil || *code != 2 || !slices.Equal(bodies, []string{ask}) ||
		!strings.Contains(out, "would adopt "+claude+" as the one copy") ||
		!strings.Contains(out, "No terminal. Run again with --yes: trebi tool instructions import claude --yes") {
		t.Fatalf("no terminal: %v %d\n%s\n%v", err, *code, out, bodies)
	}

	// A yes sends confirm after the plan. A no sends nothing more.
	for answer, want := range map[string][]string{"y\n": {ask, confirm}, "n\n": {ask}} {
		code = captureExit(t)
		bodies = nil
		out, err = runCLIWithInput(t, client, answer, args...)
		if len(want) == 2 && (err != nil || *code != -1 || !strings.Contains(out, "adopted "+claude)) ||
			len(want) == 1 && (err == nil || !strings.Contains(err.Error(), "cancelled")) || !slices.Equal(bodies, want) ||
			!strings.Contains(out, "would adopt "+claude+" as the one copy") || !strings.Contains(out, "Apply? [y/N]") {
			t.Fatalf("%q: %v %d\n%s\nwant %v, got %v", answer, err, *code, out, want, bodies)
		}
	}

	// --dry-run shows the plan and writes nothing.
	bodies = nil
	if out, err = runCLI(t, client, "tool", "instructions", "import", "claude", "--dry-run"); err != nil ||
		!slices.Equal(bodies, []string{dry}) || !strings.Contains(out, "dry run: nothing written") {
		t.Fatalf("dry run: %v\n%s\n%v", err, out, bodies)
	}

	// A write that needs no confirm prints the result and asks nothing.
	accept, bodies = true, nil
	code = captureExit(t)
	out, err = runCLIWithInput(t, client, "y\n", args...)
	if err != nil || *code != -1 || !slices.Equal(bodies, []string{ask}) || strings.Contains(out, "Apply?") ||
		!strings.Contains(out, "backup: /atb/backups/1/instructions") {
		t.Fatalf("no confirm needed: %v %d\n%s\n%v", err, *code, out, bodies)
	}
}

// TestToolInstructionsScanApply proves that a scan writes only with --fix,
// and that the line with --yes repeats --fix.
func TestToolInstructionsScanApply(t *testing.T) {
	var bodies []string
	accept := false // the daemon finds no file to fix and answers the first call
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		raw, _ := io.ReadAll(r.Body)
		bodies = append(bodies, string(raw))
		w.Header().Set("Content-Type", "application/json")
		switch body := string(raw); {
		case strings.Contains(body, `"confirm":true`):
			_, _ = io.WriteString(w, `{"root":"/repo","files":[{"path":"CLAUDE.md","state":"stub"}],"fixed":[{"path":"/repo/CLAUDE.md","backup":"/atb/backups/1/CLAUDE.md"}]}`)
		case strings.Contains(body, `"dry_run":true`), accept:
			_, _ = io.WriteString(w, `{"root":"/repo","files":[{"path":"CLAUDE.md","state":"stub"}]}`)
		case strings.Contains(body, `"fix":true`):
			w.WriteHeader(http.StatusBadRequest)
			_, _ = io.WriteString(w, `{"error":{"code":"validation","message":"repeat it with confirm: true once the user agrees","details":{"confirm_required":true,"plan":{"root":"/repo","files":[{"path":"CLAUDE.md","state":"differs"}],"fixed":[{"path":"/repo/CLAUDE.md"}]}}}}`)
		default:
			_, _ = io.WriteString(w, `{"root":"/repo","files":[{"path":"CLAUDE.md","state":"differs"}]}`)
		}
	}))
	t.Cleanup(srv.Close)
	client := &APIClient{base: srv.URL, httpClient: srv.Client()}
	scan, ask, fix := `{"root":"/repo"}`, `{"fix":true,"root":"/repo"}`, `{"confirm":true,"fix":true,"root":"/repo"}`
	fixArgs := []string{"tool", "instructions", "scan", "/repo", "--fix"}

	// With no fix, a scan is a read: it asks nothing.
	code := captureExit(t)
	if out, err := runCLI(t, client, "tool", "instructions", "scan", "/repo"); err != nil || *code != -1 ||
		!slices.Equal(bodies, []string{scan}) || strings.Contains(out, "Apply?") || !strings.Contains(out, "Run: trebi tool instructions scan <root> --fix") {
		t.Fatalf("scan: %v %d\n%s\n%v", err, *code, out, bodies)
	}

	// With no terminal, the line with --yes repeats --fix.
	noTerminal(t)
	code = captureExit(t)
	bodies = nil
	out, err := runCLI(t, client, fixArgs...)
	if err == nil || *code != 2 || !slices.Equal(bodies, []string{ask}) || !strings.Contains(out, "would fix: /repo/CLAUDE.md") ||
		!strings.Contains(out, "No terminal. Run again with --yes: trebi tool instructions scan /repo --fix --yes") {
		t.Fatalf("no terminal: %v %d\n%s\n%v", err, *code, out, bodies)
	}

	// A yes sends confirm after the plan.
	code = captureExit(t)
	bodies = nil
	out, err = runCLIWithInput(t, client, "y\n", fixArgs...)
	if err != nil || *code != -1 || !slices.Equal(bodies, []string{ask, fix}) || !strings.Contains(out, "would fix: /repo/CLAUDE.md") ||
		!strings.Contains(out, "fixed: /repo/CLAUDE.md (backup /atb/backups/1/CLAUDE.md)") {
		t.Fatalf("fix: %v %d\n%s\n%v", err, *code, out, bodies)
	}

	// A fix that has nothing to change prints the scan and asks nothing.
	accept, bodies = true, nil
	code = captureExit(t)
	out, err = runCLIWithInput(t, client, "y\n", fixArgs...)
	if err != nil || *code != -1 || !slices.Equal(bodies, []string{ask}) || strings.Contains(out, "Apply?") {
		t.Fatalf("nothing to fix: %v %d\n%s\n%v", err, *code, out, bodies)
	}
}

func TestRunToolbed(t *testing.T) {
	var out, errOut bytes.Buffer
	if code := RunToolbed(t.Context(), []string{"toolbed", "--help"}, strings.NewReader(""), &out, &errOut); code != 0 {
		t.Fatalf("help exit %d: %s", code, errOut.String())
	}
	for _, want := range []string{"sync", "pin", "skills", "instructions", home.ToolbedDir()} {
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

// noTerminal replaces os.Stdin with a pipe, so a command sees no terminal.
func noTerminal(t *testing.T) {
	t.Helper()
	r, w, err := os.Pipe()
	if err != nil {
		t.Fatal(err)
	}
	prev := os.Stdin
	os.Stdin = r
	t.Cleanup(func() { os.Stdin = prev; _ = r.Close(); _ = w.Close() })
}
