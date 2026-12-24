package agentcli_test

import (
	"strings"
	"testing"

	"github.com/trebi-ai/trebi/internal/agentcli"
)

func TestModelEffortFlags(t *testing.T) {
	t.Parallel()
	cases := []struct {
		tool          string
		model, effort string
		want          []string
	}{
		{"claude", "sonnet", "high", []string{"--model", "sonnet", "--effort", "high"}},
		{"grok", "grok-4.6", "low", []string{"--model", "grok-4.6", "--effort", "low"}},
		{"codex", "gpt-5.4", "xhigh", []string{"--model", "gpt-5.4", "-c", "model_reasoning_effort=xhigh"}},
		{"opencode", "anthropic/claude-sonnet-4-5", "high", []string{"--model", "anthropic/claude-sonnet-4-5", "--variant", "high"}},
		{"copilot", "auto", "medium", []string{"--model", "auto", "--effort", "medium"}},
		{"pi", "claude-sonnet-4-5", "off", []string{"--model", "claude-sonnet-4-5", "--effort", "off"}},
		{"cursor", "gpt-5", "", []string{"--model", "gpt-5"}},
		{"cursor", "gpt-5", "high", []string{"--model", "gpt-5"}}, // cursor has no effort flag
		{"gemini", "gemini-2.5-flash", "", []string{"--model", "gemini-2.5-flash"}},
		{"claude", "", "", nil},
		{"fake", "x", "high", nil},
	}
	for _, tc := range cases {
		got := agentcli.ModelEffortFlags(tc.tool, tc.model, tc.effort)
		if strings.Join(got, "\x00") != strings.Join(tc.want, "\x00") {
			t.Errorf("%s %q %q: got %v want %v", tc.tool, tc.model, tc.effort, got, tc.want)
		}
	}
}
