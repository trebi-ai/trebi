package cli

import (
	"bytes"
	"encoding/base64"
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

// TestToolInstructionsOutput reads the status, the diff, and a report.
func TestToolInstructionsOutput(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		switch r.Method + " " + r.URL.Path {
		case "GET /v1/tools/instructions":
			_, _ = io.WriteString(w, `{"source":"own","copy":"/atb/instructions/AGENTS.md","hash":"sha256:abcdef0123","notes":["not managed"],
				"files":[{"harness":"claude","path":"/home/u/.claude/CLAUDE.md","state":"linked","installed":true,"target":true},
				{"harness":"codex","path":"/home/u/.codex/AGENTS.md","state":"differs","installed":true,"target":true,"note":"the file has other text; it stays"}]}`)
		case "GET /v1/tools/instructions/diff":
			_, _ = io.WriteString(w, `{"items":[{"harness":"codex","path":"/home/u/.codex/AGENTS.md","state":"differs",
				"before":"`+base64.StdEncoding.EncodeToString([]byte("# One\n"))+`","after":"`+base64.StdEncoding.EncodeToString([]byte("# Two\n"))+`"}]}`)
		case "POST /v1/tools/instructions/import":
			_, _ = io.WriteString(w, `{"harness":"claude","from":"/home/u/.claude/CLAUDE.md","sync":[{"harness":"claude","path":"/home/u/.claude/CLAUDE.md","action":"replace"}]}`)
		case "POST /v1/tools/instructions/scan":
			_, _ = io.WriteString(w, `{"root":"/repo","files":[{"path":"CLAUDE.md","name":"CLAUDE.md","state":"differs","extra":1},
				{"path":"docs/GEMINI.md","name":"GEMINI.md","state":"alone"},{"path":"sub/CLAUDE.md","name":"CLAUDE.md","state":"stub"}]}`)
		case "PUT /v1/tools/instructions":
			_, _ = io.WriteString(w, `{"copy":"/atb/instructions/AGENTS.md","backup":"/atb/backups/1/instructions","config":{"file":"/atb/toolbed.yaml","changed":true},
				"sync":[{"harness":"claude","path":"/home/u/.claude/CLAUDE.md","action":"link"},
				{"harness":"codex","path":"/home/u/.codex/AGENTS.md","action":"release"},
				{"harness":"grok","path":"/home/u/.grok/AGENTS.md","action":"leave"}]}`)
		default:
			_, _ = io.WriteString(w, `{}`)
		}
	}))
	t.Cleanup(srv.Close)
	client := &APIClient{base: srv.URL, httpClient: srv.Client()}

	out, err := runCLI(t, client, "tool", "instructions")
	if err != nil || !strings.Contains(out, "source: own\ncopy: /atb/instructions/AGENTS.md (sha256:abcdef0123)") ||
		!strings.Contains(out, "! not managed") || !strings.Contains(out, "HARNESS") || !strings.Contains(out, "STATE") ||
		!strings.Contains(out, "claude") || !strings.Contains(out, "linked") || !strings.Contains(out, "the file has other text; it stays") {
		t.Fatalf("status: %v\n%s", err, out)
	}
	if out, err = runCLI(t, client, "tool", "instructions", "diff"); err != nil ||
		!strings.Contains(out, "--- the one copy\n+++ /home/u/.codex/AGENTS.md") || !strings.Contains(out, "-# One\n+# Two") ||
		!strings.Contains(out, "Run: trebi tool instructions import <harness>") {
		t.Fatalf("diff: %v\n%s", err, out)
	}
	if out, err = runCLI(t, client, "tool", "instructions", "set", "own"); err != nil || !strings.Contains(out, "config: /atb/toolbed.yaml changes\nbackup: /atb/backups/1/instructions\nclaude: link /home/u/.claude/CLAUDE.md\ncodex: /home/u/.codex/AGENTS.md becomes a plain file again\n! grok: /home/u/.grok/AGENTS.md has other text than the one copy; it stays") {
		t.Fatalf("set: %v\n%s", err, out)
	}
	if out, err = runCLI(t, client, "tool", "instructions", "scan", "/repo"); err != nil ||
		!strings.Contains(out, "root: /repo\n") || !strings.Contains(out, "PATH") || !strings.Contains(out, "STATE") ||
		!strings.Contains(out, "1 not in AGENTS.md") || !strings.Contains(out, "Run: trebi tool instructions scan <root> --fix") {
		t.Fatalf("scan: %v\n%s", err, out)
	}
	if out, err = runCLI(t, client, "tool", "instructions", "import", "claude", "--dry-run"); err != nil ||
		!strings.Contains(out, "instructions: would adopt /home/u/.claude/CLAUDE.md as the one copy\nclaude: replace /home/u/.claude/CLAUDE.md\ndry run: nothing written") {
		t.Fatalf("dry run: %v\n%s", err, out)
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

func TestToolUsedCommand(t *testing.T) {
	var path, query string
	body := `{"since":"2026-11-20T10:00:00Z","later":1,
		"workspaces":[{"id":"ws_1","name":"ocral","runs":9}],
		"tools":[{"name":"poppler","manager":"brew","package":"poppler","version":"24.0.0","path":"/opt/homebrew/bin/pdftoppm",
			"commands":[{"name":"pdftoppm","count":9}],"runs":9,"calls":12,"last_used_at":"2026-12-19T21:11:44Z",
			"workspaces":[{"id":"ws_1","name":"ocral","runs":9}],"target":{"kind":"workspace","workspace_id":"ws_1","workspace_name":"ocral"}},
			{"name":"acme-cli","commands":[{"name":"acme-cli","count":2}],"runs":2,"calls":2,"last_used_at":"2026-12-19T21:11:44Z",
			"workspaces":[],"target":{"kind":"none"}}]}`
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		path, query = r.URL.Path, r.URL.RawQuery
		w.Header().Set("Content-Type", "application/json")
		_, _ = io.WriteString(w, body)
	}))
	t.Cleanup(srv.Close)
	client := &APIClient{base: srv.URL, httpClient: srv.Client()}

	out, err := runCLI(t, client, "tool", "used", "-w", "ws_1", "--since", "7d")
	if err != nil {
		t.Fatal(err)
	}
	if path != "/v1/tools/used" || query != "since=7d&workspace=ws_1" {
		t.Fatalf("path %s?%s", path, query)
	}
	for _, want := range []string{"TOOL", "RUNS", "WORKSPACES", "SOURCE", "ADD TO", "poppler", "ocral", "acme-cli", "none"} {
		if !strings.Contains(out, want) {
			t.Fatalf("output has no %q:\n%s", want, out)
		}
	}
	out, err = runCLI(t, client, "tool", "used", "--json")
	if err != nil || path != "/v1/tools/used" || query != "" || !strings.Contains(out, `"later":1`) && !strings.Contains(out, `"later": 1`) {
		t.Fatalf("--json: %v %s?%s\n%s", err, path, query, out)
	}
}
