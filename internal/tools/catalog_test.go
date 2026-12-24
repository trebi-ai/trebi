package tools

import (
	"encoding/json"
	"strings"
	"testing"
)

func TestCatalogSamplesBuild(t *testing.T) {
	t.Parallel()
	for tool, actions := range NewCatalog() {
		for name, entry := range actions {
			samples := append([]Input{entry.Sample}, entry.Samples...)
			for i, sample := range samples {
				if _, err := entry.Build(sample); err != nil {
					t.Errorf("%s.%s sample %d: build: %v", tool, name, i, err)
				}
			}
		}
	}
}

// TestHarnessEnvRefusesSecretValue covers the rule that a secret value never
// passes through the chat: the value of a secret env, and the key of a
// service.
func TestHarnessEnvRefusesSecretValue(t *testing.T) {
	t.Parallel()
	harness := NewCatalog()["harness"]
	secret := map[string]any{"ANTHROPIC_AUTH_TOKEN": map[string]any{"value": "tok", "secret": true}}
	for action, in := range map[string]Input{
		"patch":  {"name": "claude-zai", "env": secret},
		"create": {"name": "claude-zai", "base": "claude", "env": secret},
	} {
		_, err := harness[action].Build(in)
		if err == nil || !strings.Contains(err.Error(), "/settings/harnesses?") {
			t.Fatalf("%s: err=%v", action, err)
		}
	}
	ok := Input{"name": "claude-zai", "env": map[string]any{"ANTHROPIC_AUTH_TOKEN": map[string]any{"secret": true}, "ANTHROPIC_MODEL": map[string]any{"value": "glm-5"}}}
	if _, err := harness["patch"].Build(ok); err != nil {
		t.Fatalf("patch with no secret value: %v", err)
	}
	// The key of a service is a secret too. The error names the page where
	// the user types it, and never the key.
	key := map[string]any{"address": "https://api.z.ai/api/v1", "model": "glm-5.4", "key": "svc-key-123"}
	for action, want := range map[string]string{
		"patch": "/settings/harnesses?configure=codex-zai", "create": "/settings/harnesses?create=codex",
	} {
		in := Input{"name": "codex-zai", "service": key}
		if action == "create" {
			in["base"] = "codex"
		}
		_, err := harness[action].Build(in)
		if err == nil || !strings.Contains(err.Error(), want) || strings.Contains(err.Error(), "svc-key-123") {
			t.Fatalf("%s: err=%v, want the page %s", action, err, want)
		}
	}
	// A null key holds no value: it passes as it came.
	req, err := harness["patch"].Build(Input{"name": "codex-zai", "service": map[string]any{"address": "https://api.z.ai/api/v1", "model": "glm-5.4", "key": nil}})
	if err != nil {
		t.Fatalf("patch with a null key: %v", err)
	}
	if b, _ := json.Marshal(req.Body); !strings.Contains(string(b), `"key":null`) {
		t.Fatalf("a null key must pass as it came: %s", b)
	}
}
