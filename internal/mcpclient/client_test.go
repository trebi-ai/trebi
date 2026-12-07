package mcpclient

import (
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/trebi-ai/trebi/internal/hometest"
)

func TestMain(m *testing.M) { hometest.Main(m) }

var testTarget = Target{URL: "http://127.0.0.1:7777/mcp", Exe: "/usr/local/bin/trebi"}

func TestTargetBlocks(t *testing.T) {
	t.Parallel()
	for _, id := range []ID{ClaudeDesktop, Claude, Codex, Grok, OpenCode, OpenCode2, Cursor, VSCode, JSON} {
		got, err := testTarget.Block(id)
		if err != nil {
			t.Fatalf("%s: %v", id, err)
		}
		golden := filepath.Join("testdata", "mcp", string(id)+".txt")
		if os.Getenv("UPDATE_GOLDEN") != "" {
			if err := os.WriteFile(golden, []byte(got), 0o644); err != nil { //nolint:gosec // golden file
				t.Fatal(err)
			}
		}
		want, err := os.ReadFile(golden)
		if err != nil {
			t.Fatalf("%s: %v (set UPDATE_GOLDEN=1 to write it)", id, err)
		}
		if got != string(want) {
			t.Errorf("%s config drifted:\ngot:\n%s\nwant:\n%s", id, got, want)
		}
		if id == ClaudeDesktop {
			if !strings.Contains(got, testTarget.Exe) {
				t.Errorf("%s block omits the exe", id)
			}
		} else if !strings.Contains(got, testTarget.URL) {
			t.Errorf("%s block omits the url", id)
		}
	}
	desktop, err := testTarget.Block(OpenCodeDesktop)
	if err != nil {
		t.Fatal(err)
	}
	if want, _ := testTarget.Block(OpenCode); desktop != want { //nolint:errcheck // checked above
		t.Error("opencode-desktop block differs from opencode")
	}
	if _, err := testTarget.Block("nano"); !errors.Is(err, ErrUnknownClient) {
		t.Errorf("unknown client: got %v", err)
	}
	if _, err := (Target{URL: "x"}).Block(ClaudeDesktop); err == nil {
		t.Error("claude-desktop without an exe must be an error")
	}
}

func TestTargetAddCommands(t *testing.T) {
	t.Parallel()
	for _, id := range []ID{Claude, Codex, Grok, OpenCode2} {
		argv, err := testTarget.AddCommand(id)
		if err != nil || len(argv) < 4 {
			t.Fatalf("%s: %v %v", id, argv, err)
		}
		if !strings.Contains(strings.Join(argv, " "), testTarget.URL) {
			t.Errorf("%s command omits the url: %v", id, argv)
		}
		// A typo in the binary name installs nothing.
		if argv[0] != string(id) {
			t.Errorf("%s command runs %q, want the %s binary", id, argv[0], id)
		}
	}
	for _, id := range []ID{ClaudeDesktop, OpenCode, OpenCodeDesktop, Cursor, VSCode, JSON} {
		if _, err := testTarget.AddCommand(id); !errors.Is(err, ErrNoCommand) {
			t.Errorf("%s: got %v, want ErrNoCommand", id, err)
		}
	}
	if _, err := testTarget.AddCommand("nano"); !errors.Is(err, ErrUnknownClient) {
		t.Errorf("unknown client: got %v", err)
	}
}

func TestParseID(t *testing.T) {
	t.Parallel()
	for _, s := range []string{"claude-desktop", "claude", "codex", "grok", "opencode", "opencode-desktop", "opencode2", "cursor", "vscode", "json"} {
		id, err := ParseID(s)
		if err != nil || string(id) != s || id.Label() == "" {
			t.Errorf("%q: %v %v", s, id, err)
		}
	}
	for _, s := range []string{"", "nano", "Claude", "claude "} {
		if _, err := ParseID(s); !errors.Is(err, ErrUnknownClient) {
			t.Errorf("%q: got %v, want ErrUnknownClient", s, err)
		}
	}
}

func TestPreferLink(t *testing.T) {
	t.Parallel()
	dir := t.TempDir()
	exe := filepath.Join(dir, "real")
	other := filepath.Join(dir, "other")
	link := filepath.Join(dir, "trebi")
	for _, p := range []string{exe, other} {
		if err := os.WriteFile(p, []byte("x"), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	if got := preferLink(exe, link); got != exe {
		t.Errorf("no link: got %s", got)
	}
	if err := os.Symlink(exe, link); err != nil {
		t.Fatal(err)
	}
	if got := preferLink(exe, link); got != link {
		t.Errorf("link to the binary: got %s", got)
	}
	if got := preferLink(other, link); got != other {
		t.Errorf("link to another binary: got %s", got)
	}
}
