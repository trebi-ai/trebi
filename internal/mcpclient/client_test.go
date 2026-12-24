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
