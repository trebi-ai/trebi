package mcpclient

import (
	"context"
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestInstallerList(t *testing.T) {
	t.Parallel()
	e := newEnv(t)
	in := e.installer()
	for _, id := range listed {
		if s := statusOf(t, in, id); s.Present || s.Added || s.Local || s.Entry != "" || !s.CanAdd {
			t.Errorf("%s with nothing on disk: %+v", id, s)
		}
	}

	// Other servers only.
	write(t, e.desktopFile(), `{"mcpServers":{"other":{"command":"x"}}}`, 0o600)
	write(t, filepath.Join(e.home, ".claude.json"), `{"mcpServers":{"other":{"type":"http","url":"http://x"}}}`, 0o600)
	write(t, filepath.Join(e.home, ".codex", "config.toml"), "[mcp_servers.other]\nurl = \"http://x\"\n", 0o600)
	if s := statusOf(t, in, ClaudeDesktop); !s.Present || s.Added {
		t.Errorf("claude-desktop other only: %+v", s)
	}
	if s := statusOf(t, in, Claude); !s.Present || s.Added {
		t.Errorf("claude other only: %+v", s)
	}
	if s := statusOf(t, in, Codex); !s.Present || s.Added {
		t.Errorf("codex other only: %+v", s)
	}

	// A trebi entry at this address.
	write(t, e.desktopFile(), `{"mcpServers":{"trebi":{"command":"/usr/local/bin/trebi","args":["mcp","serve"]}}}`, 0o600)
	write(t, filepath.Join(e.home, ".claude.json"), `{"mcpServers":{"trebi":{"type":"http","url":"`+testTarget.URL+`"}}}`, 0o600)
	write(t, filepath.Join(e.home, ".codex", "config.toml"), "[mcp_servers.trebi]\nurl = \""+testTarget.URL+"\"\n", 0o600)
	write(t, filepath.Join(e.home, ".grok", "config.toml"), "[mcp_servers.trebi]\nurl = \"http://127.0.0.1:1/mcp\"\nenabled = true\n", 0o600)
	write(t, filepath.Join(e.cfg, "opencode", "opencode.json"), `{"mcp":{"servers":{"trebi":{"type":"remote","url":"`+testTarget.URL+`"}}}}`, 0o600)
	if err := os.MkdirAll(filepath.Join(e.apps, "OpenCode.app"), 0o750); err != nil {
		t.Fatal(err)
	}
	want := map[ID]Status{
		ClaudeDesktop:   {Present: true, Added: true, Local: true, Entry: "/usr/local/bin/trebi mcp serve"},
		Claude:          {Present: true, Added: true, Local: true, Entry: testTarget.URL},
		Codex:           {Present: true, Added: true, Local: true, Entry: testTarget.URL},
		Grok:            {Present: true, Added: true, Local: false, Entry: "http://127.0.0.1:1/mcp"},
		OpenCode:        {Present: true, Added: true, Local: true, Entry: testTarget.URL},
		OpenCodeDesktop: {Present: true, Added: true, Local: true, Entry: testTarget.URL},
	}
	for id, w := range want {
		s := statusOf(t, in, id)
		if s.Present != w.Present || s.Added != w.Added || s.Local != w.Local || s.Entry != w.Entry {
			t.Errorf("%s: got %+v, want %+v", id, s, w)
		}
	}

	// A binary on a tool folder counts as present.
	e2 := newEnv(t)
	write(t, filepath.Join(e2.home, ".grok", "bin", "grok"), "#!/bin/sh\n", 0o700)
	if s := statusOf(t, e2.installer(), Grok); !s.Present {
		t.Errorf("grok in ~/.grok/bin: %+v", s)
	}
	e2.loc["claude"] = "/somewhere/claude"
	if s := statusOf(t, e2.installer(), Claude); !s.Present {
		t.Errorf("claude located: %+v", s)
	}
}

func TestInstallerAddClaudeDesktopMerges(t *testing.T) {
	t.Parallel()
	e := newEnv(t)
	orig := `{
  "mcpServers": {
    "a": {"command": "a", "args": ["--x=1&y"]},
    "b": {"url": "http://b"}
  },
  "preferences": {"theme": "dark", "n": 3}
}
`
	write(t, e.desktopFile(), orig, 0o640)
	res, err := e.installer().Add(context.Background(), ClaudeDesktop, testTarget, false)
	if err != nil {
		t.Fatal(err)
	}
	if !res.Restart || res.Already || !res.Added || !res.Local {
		t.Errorf("result: %+v", res)
	}
	b, err := os.ReadFile(e.desktopFile())
	if err != nil {
		t.Fatal(err)
	}
	var got, before map[string]json.RawMessage
	if err := json.Unmarshal(b, &got); err != nil {
		t.Fatal(err)
	}
	if err := json.Unmarshal([]byte(orig), &before); err != nil {
		t.Fatal(err)
	}
	if !jsonEqual(got["preferences"], before["preferences"]) {
		t.Errorf("preferences changed: %s", got["preferences"])
	}
	var servers, oldServers map[string]json.RawMessage
	if err := json.Unmarshal(got["mcpServers"], &servers); err != nil {
		t.Fatal(err)
	}
	if err := json.Unmarshal(before["mcpServers"], &oldServers); err != nil {
		t.Fatal(err)
	}
	for _, k := range []string{"a", "b"} {
		if !jsonEqual(servers[k], oldServers[k]) {
			t.Errorf("server %s changed: %s", k, servers[k])
		}
	}
	if !strings.Contains(string(b), "--x=1&y") {
		t.Error("an ampersand was escaped")
	}
	if want := `{"command":"/usr/local/bin/trebi","args":["mcp","serve"]}`; !jsonEqual(servers["trebi"], json.RawMessage(want)) {
		t.Errorf("trebi entry: %s", servers["trebi"])
	}
	st, err := os.Stat(e.desktopFile())
	if err != nil {
		t.Fatal(err)
	}
	if st.Mode().Perm() != 0o640 {
		t.Errorf("mode %v, want 0640", st.Mode().Perm())
	}
	bak, err := os.ReadFile(e.desktopFile() + ".trebi.bak")
	if err != nil || string(bak) != orig {
		t.Errorf("backup: %v %q", err, bak)
	}
	// A second change keeps the first backup.
	if _, err := e.installer().Add(context.Background(), ClaudeDesktop, Target{URL: testTarget.URL, Exe: "/other/trebi"}, true); err != nil {
		t.Fatal(err)
	}
	if bak2, _ := os.ReadFile(e.desktopFile() + ".trebi.bak"); string(bak2) != orig { //nolint:errcheck // compared below
		t.Error("the backup was overwritten")
	}
}

func TestInstallerAddNotPresent(t *testing.T) {
	t.Parallel()
	e := newEnv(t)
	in := e.installer()
	for _, id := range []ID{ClaudeDesktop, OpenCodeDesktop, Claude, Grok} {
		if _, err := in.Add(context.Background(), id, testTarget, false); !errors.Is(err, ErrNotPresent) {
			t.Errorf("%s: got %v, want ErrNotPresent", id, err)
		}
	}
	if _, err := os.Stat(e.home); !os.IsNotExist(err) {
		t.Errorf("home was made: %v", err)
	}
	for _, id := range []ID{Cursor, VSCode, JSON} {
		if _, err := in.Add(context.Background(), id, testTarget, false); !errors.Is(err, ErrNoAdd) {
			t.Errorf("%s: got %v, want ErrNoAdd", id, err)
		}
		if _, err := in.Plan(id, testTarget); !errors.Is(err, ErrNoAdd) {
			t.Errorf("plan %s: got %v, want ErrNoAdd", id, err)
		}
	}
	if _, err := in.Add(context.Background(), "nano", testTarget, false); !errors.Is(err, ErrUnknownClient) {
		t.Errorf("unknown: got %v", err)
	}
}

func TestInstallerAddOpenCodeFile(t *testing.T) {
	t.Parallel()
	e := newEnv(t)
	file := filepath.Join(e.cfg, "opencode", "opencode.json")
	write(t, file, `{"theme":"x","mcp":{"other":{"type":"remote","url":"http://o"}}}`, 0o600)
	res, err := e.installer().Add(context.Background(), OpenCode, testTarget, false)
	if err != nil {
		t.Fatal(err)
	}
	if !res.Restart || !res.Local {
		t.Errorf("result: %+v", res)
	}
	var doc struct {
		Theme string                     `json:"theme"`
		MCP   map[string]json.RawMessage `json:"mcp"`
	}
	b, err := os.ReadFile(file)
	if err != nil {
		t.Fatal(err)
	}
	if err := json.Unmarshal(b, &doc); err != nil {
		t.Fatal(err)
	}
	if doc.Theme != "x" || doc.MCP["other"] == nil {
		t.Errorf("other keys lost: %s", b)
	}
	if !jsonEqual(doc.MCP["trebi"], json.RawMessage(`{"type":"remote","url":"`+testTarget.URL+`","oauth":false}`)) {
		t.Errorf("trebi entry: %s", doc.MCP["trebi"])
	}

	// The desktop app writes the same file.
	e2 := newEnv(t)
	if err := os.MkdirAll(filepath.Join(e2.apps, "OpenCode.app"), 0o750); err != nil {
		t.Fatal(err)
	}
	if _, err := e2.installer().Add(context.Background(), OpenCodeDesktop, testTarget, false); err != nil {
		t.Fatal(err)
	}
	if _, err := os.Stat(filepath.Join(e2.cfg, "opencode", "opencode.json")); err != nil {
		t.Errorf("desktop wrote no file: %v", err)
	}

	// A file with comments stays untouched.
	e3 := newEnv(t)
	jsonc := filepath.Join(e3.cfg, "opencode", "opencode.jsonc")
	write(t, jsonc, "// note\n{}\n", 0o600)
	if _, err := e3.installer().Add(context.Background(), OpenCode, testTarget, false); !errors.Is(err, ErrJSONC) {
		t.Errorf("got %v, want ErrJSONC", err)
	}
	if b, _ := os.ReadFile(jsonc); string(b) != "// note\n{}\n" { //nolint:errcheck // compared
		t.Error("jsonc file changed")
	}
}

func TestInstallerAddRunsCommand(t *testing.T) {
	t.Parallel()
	e := newEnv(t)
	bins := t.TempDir()
	for _, id := range []ID{Claude, Codex, Grok} {
		e.loc[string(id)] = fakeBin(t, bins, string(id), 0, "ok")
	}
	in := e.installer()
	for _, id := range []ID{Claude, Codex, Grok} {
		res, err := in.Add(context.Background(), id, testTarget, false)
		if err != nil {
			t.Fatalf("%s: %v", id, err)
		}
		if res.Already {
			t.Errorf("%s: already", id)
		}
		argv, _ := testTarget.AddCommand(id) //nolint:errcheck // fixed client
		got := calls(t, e.loc[string(id)])
		if len(got) != 1 || got[0] != strings.Join(argv[1:], " ") {
			t.Errorf("%s ran %q, want %q", id, got, strings.Join(argv[1:], " "))
		}
	}

	e.loc["claude"] = fakeBin(t, bins, "claude-bad", 1, "boom")
	var ce *CommandError
	_, err := in.Add(context.Background(), Claude, testTarget, false)
	if !errors.As(err, &ce) || !strings.Contains(ce.Output, "boom") || ce.Argv[0] != "claude" {
		t.Errorf("got %v, want a CommandError with the output", err)
	}
	// A binary that is not located gives ErrNotPresent, never a PATH search.
	delete(e.loc, "codex")
	if _, err := in.Add(context.Background(), Codex, testTarget, false); !errors.Is(err, ErrNotPresent) {
		t.Errorf("codex missing: got %v", err)
	}
}

func TestInstallerAddAlreadyAndReplace(t *testing.T) {
	t.Parallel()
	e := newEnv(t)
	bins := t.TempDir()
	e.loc["codex"] = fakeBin(t, bins, "codex", 0, "ok")
	in := e.installer()
	cfg := filepath.Join(e.home, ".codex", "config.toml")

	write(t, cfg, "[mcp_servers.trebi]\nurl = \""+testTarget.URL+"\"\n", 0o600)
	res, err := in.Add(context.Background(), Codex, testTarget, false)
	if err != nil || !res.Already {
		t.Fatalf("same address: %+v %v", res, err)
	}
	if got := calls(t, e.loc["codex"]); got != nil {
		t.Errorf("the command ran: %q", got)
	}

	write(t, cfg, "[mcp_servers.trebi]\nurl = \"http://127.0.0.1:1/mcp\"\n", 0o600)
	var oe *OtherEntryError
	if _, err := in.Add(context.Background(), Codex, testTarget, false); !errors.As(err, &oe) || oe.Entry != "http://127.0.0.1:1/mcp" {
		t.Fatalf("other address: got %v", err)
	}
	if got := calls(t, e.loc["codex"]); got != nil {
		t.Errorf("the command ran: %q", got)
	}
	if _, err := in.Add(context.Background(), Codex, testTarget, true); err != nil {
		t.Fatal(err)
	}
	got := calls(t, e.loc["codex"])
	if len(got) != 2 || got[0] != "mcp remove trebi" || !strings.HasPrefix(got[1], "mcp add trebi") {
		t.Errorf("replace ran %q", got)
	}

	// A file entry is replaced in place.
	e2 := newEnv(t)
	write(t, e2.desktopFile(), `{"mcpServers":{"trebi":{"command":"/old/trebi","args":["serve"]}}}`, 0o600)
	var oe2 *OtherEntryError
	if _, err := e2.installer().Add(context.Background(), ClaudeDesktop, testTarget, false); !errors.As(err, &oe2) {
		t.Fatalf("got %v, want OtherEntryError", err)
	}
	res, err = e2.installer().Add(context.Background(), ClaudeDesktop, testTarget, true)
	if err != nil || !res.Local || res.Entry != "/usr/local/bin/trebi mcp serve" {
		t.Errorf("replace: %+v %v", res, err)
	}
}

type fakeLocator map[string]string

func (f fakeLocator) Locate(name string) string { return f[name] }

// fakeBin writes a script that records its argv and prints out.
func fakeBin(t *testing.T, dir, name string, exit int, out string) string {
	t.Helper()
	p := filepath.Join(dir, name)
	script := "#!/bin/sh\necho \"$@\" >> '" + p + ".log'\necho '" + out + "'\nexit " + string(rune('0'+exit)) + "\n"
	if err := os.WriteFile(p, []byte(script), 0o700); err != nil { //nolint:gosec // test script
		t.Fatal(err)
	}
	return p
}

func calls(t *testing.T, bin string) []string {
	t.Helper()
	b, err := os.ReadFile(bin + ".log")
	if errors.Is(err, os.ErrNotExist) {
		return nil
	}
	if err != nil {
		t.Fatal(err)
	}
	return strings.Split(strings.TrimSpace(string(b)), "\n")
}

func write(t *testing.T, path, content string, mode os.FileMode) {
	t.Helper()
	if err := os.MkdirAll(filepath.Dir(path), 0o750); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path, []byte(content), mode); err != nil {
		t.Fatal(err)
	}
}

type env struct {
	home, apps, cfg string
	loc             fakeLocator
}

func newEnv(t *testing.T) env {
	t.Helper()
	d := t.TempDir()
	return env{home: filepath.Join(d, "home"), apps: filepath.Join(d, "apps"), cfg: filepath.Join(d, "xdg"), loc: fakeLocator{}}
}

func (e env) installer() *Installer {
	return NewInstaller(Options{Home: e.home, ConfigHome: e.cfg, AppsDir: e.apps, Path: "/usr/bin:/bin", Locator: e.loc})
}

func (e env) desktopFile() string {
	return filepath.Join(e.home, "Library", "Application Support", "Claude", "claude_desktop_config.json")
}

func statusOf(t *testing.T, in *Installer, id ID) Status {
	t.Helper()
	for _, s := range in.List(context.Background(), testTarget) {
		if s.Client == id {
			return s
		}
	}
	t.Fatalf("no row for %s", id)
	return Status{}
}

func jsonEqual(a, b json.RawMessage) bool {
	var x, y any
	if json.Unmarshal(a, &x) != nil || json.Unmarshal(b, &y) != nil {
		return false
	}
	xa, _ := json.Marshal(x) //nolint:errcheck // decoded above
	ya, _ := json.Marshal(y) //nolint:errcheck // decoded above
	return string(xa) == string(ya)
}
