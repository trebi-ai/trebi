package assistant

import (
	"os"
	"path/filepath"
	"testing"

	"github.com/trebi-ai/trebi/internal/assistant/wire"
	"github.com/trebi-ai/trebi/internal/home"
)

// TestModelForSession pins the model of a harness other than the resolved
// one: the workspace model belongs to the resolved harness, so a session that
// picks another harness takes that harness's own model.
func TestModelForSession(t *testing.T) {
	base := t.TempDir()
	home.SetBase(base)
	t.Cleanup(func() { home.SetBase("") })
	config := `assistant:
  model: opus
tools:
  codex:
    model: glm-5.4
  opencode: {}
  claude-work:
    base: claude
`
	if err := os.WriteFile(filepath.Join(base, "config.yaml"), []byte(config), 0o644); err != nil {
		t.Fatal(err)
	}

	eff := Effective{Settings: Settings{Model: "opus"}, Resolved: "claude"}
	cases := []struct {
		name    string
		harness string
		want    string
	}{
		{"same harness keeps the model", "claude", "opus"},
		{"native keeps the assistant model", wire.HarnessNative, "opus"},
		{"pinned harness uses its own model", "codex", "glm-5.4"},
		{"pinned harness without a model uses the harness default", "opencode", ""},
		{"harness with no tools entry uses the harness default", "opencode2", ""},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			if got := modelForSession(eff, tc.harness); got != tc.want {
				t.Fatalf("modelForSession(%q) = %q, want %q", tc.harness, got, tc.want)
			}
		})
	}
	variant := Effective{Settings: Settings{Model: "opus"}, Resolved: "claude-work"}
	if got := modelForSession(variant, "claude"); got != "opus" {
		t.Fatalf("a harness with the base of the resolved variant: got %q, want opus", got)
	}
}
