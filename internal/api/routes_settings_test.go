package api_test

import (
	"context"
	"errors"
	"log/slog"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/trebi-ai/trebi/internal/apps"
	config "github.com/trebi-ai/trebi/internal/config"
	"github.com/trebi-ai/trebi/internal/waittest"
)

// TestConfigSchemaDraftYAML covers plan Part F.1: the schema rows, a draft
// check that writes nothing, and the masked YAML view.
func TestConfigSchemaDraftYAML(t *testing.T) {
	_, base, dir := startAPI(t)
	cfgPath := filepath.Join(dir, "config.yaml")
	text := "defaults:\n  command: claude\n"
	if err := os.WriteFile(cfgPath, []byte(text), 0o644); err != nil {
		t.Fatal(err)
	}

	code, body, _ := doJSON(t, "GET", base+"/v1/config/schema", nil)
	if code != 200 {
		t.Fatalf("schema %d %v", code, body)
	}
	keys, _ := body["keys"].([]any)
	byKey := map[string]map[string]any{}
	for _, k := range keys {
		m, _ := k.(map[string]any)
		byKey[m["key"].(string)] = m
	}
	if r := byKey["notify.route"]; r == nil || r["type"] != "json" || r["section"] != "notify" {
		t.Fatalf("notify.route = %v", r)
	}
	if r := byKey["api.port"]; r == nil || r["type"] != "int" || r["restart"] != true || r["default"] != "7433" {
		t.Fatalf("api.port = %v", r)
	}
	if r := byKey["assistant.api_key"]; r == nil || r["secret"] != true {
		t.Fatalf("assistant.api_key = %v", r)
	}
	if secs, _ := body["sections"].([]any); len(secs) != 23 {
		t.Fatalf("sections = %v", body["sections"])
	}

	code, body, _ = doJSON(t, "POST", base+"/v1/config/validate", map[string]any{
		"set": map[string]any{"notify.route": []any{map[string]any{"via": "email", "to": "ops@acme.com"}}},
	})
	if code != 200 || body["ok"] != true {
		t.Fatalf("good draft %d %v", code, body)
	}
	code, body, _ = doJSON(t, "POST", base+"/v1/config/validate", map[string]any{
		"set": map[string]any{"api.port": 70000, "terminal": "xterm"},
	})
	errs, _ := body["errors"].([]any)
	if code != 200 || body["ok"] != false || len(errs) != 2 {
		t.Fatalf("bad draft %d %v", code, body)
	}
	code, body, _ = doJSON(t, "POST", base+"/v1/config/validate", map[string]any{"yaml": "bogus: 1\n"})
	if code != 200 || body["ok"] != false {
		t.Fatalf("bad yaml %d %v", code, body)
	}
	if b, _ := os.ReadFile(cfgPath); string(b) != text {
		t.Fatalf("draft wrote config.yaml: %q", b)
	}

	// The loader rejects a flat key; the masked view reads the raw file.
	withKey := text + "assistant:\n  api_key: sk-live-123\n"
	if err := os.WriteFile(cfgPath, []byte(withKey), 0o644); err != nil {
		t.Fatal(err)
	}
	code, body, _ = doJSON(t, "GET", base+"/v1/config/yaml", nil)
	if code != 200 {
		t.Fatalf("yaml %d %v", code, body)
	}
	y, _ := body["yaml"].(string)
	if strings.Contains(y, "sk-live-123") || !strings.Contains(y, "***") || body["hash"] == "" {
		t.Fatalf("yaml = %v", body)
	}
}

// TestSecretsOwners checks that a harness secret lists with its owner and
// that a user write or delete of it is refused.
func TestSecretsOwners(t *testing.T) {
	_, base := startTestServer(t)
	code, row, _ := doJSON(t, "POST", base+"/v1/harnesses", map[string]any{
		"name": "claude-zai", "base": "claude", "label": "Claude Z.ai",
		"env": map[string]any{"ANTHROPIC_AUTH_TOKEN": map[string]any{"value": "tok-123", "secret": true}},
	})
	if code != 201 {
		t.Fatalf("harness create %d %v", code, row)
	}
	if code, body, _ := doJSON(t, "PUT", base+"/v1/secrets/MY_TOKEN", map[string]any{"value": "v"}); code/100 != 2 {
		t.Fatalf("user secret put %d %v", code, body)
	}
	const owned = "harness.claude-zai.ANTHROPIC_AUTH_TOKEN"
	code, body, _ := doJSON(t, "GET", base+"/v1/secrets", nil)
	if code != 200 {
		t.Fatalf("list %d %v", code, body)
	}
	if listedSecret(t, body, owned) != nil {
		t.Fatalf("owned name in the default list: %v", body)
	}
	code, body, _ = doJSON(t, "GET", base+"/v1/secrets?managed=true", nil)
	if code != 200 {
		t.Fatalf("managed list %d %v", code, body)
	}
	o, _ := listedSecret(t, body, owned)["owner"].(map[string]any)
	if o["kind"] != "harness" || o["label"] != "Claude Z.ai" || o["link"] != "/settings/harnesses?configure=claude-zai" {
		t.Fatalf("owner of %s = %v", owned, body)
	}
	if listedSecret(t, body, "MY_TOKEN") != nil {
		t.Fatalf("user secret in the managed list: %v", body)
	}
	code, body, _ = doJSON(t, "PUT", base+"/v1/secrets/"+owned, map[string]any{"value": "x"})
	if msg, _ := body["error"].(map[string]any)["message"].(string); code != 409 || errCode(body) != "conflict" || !strings.Contains(msg, "Claude Z.ai") {
		t.Fatalf("owned put %d %v", code, body)
	}
	if code, body, _ := doJSON(t, "DELETE", base+"/v1/secrets/"+owned+"?confirm=1", nil); code != 409 || errCode(body) != "conflict" {
		t.Fatalf("owned delete %d %v", code, body)
	}
	if code, body, _ := doJSON(t, "DELETE", base+"/v1/secrets/MY_TOKEN?confirm=1", nil); code != 200 {
		t.Fatalf("user delete %d %v", code, body)
	}
}

// TestConfigPatchAppliesNetwork proves that a write of apps.network applies
// at once through the program of Tailscale. A failure keeps the config and
// logs apps.network_failed.
func TestConfigPatchAppliesNetwork(t *testing.T) {
	sink := &syncLogBuf{}
	prev := slog.Default()
	slog.SetDefault(slog.New(slog.NewTextHandler(sink, nil)))
	t.Cleanup(func() { slog.SetDefault(prev) })

	// A stand-in for the program of Tailscale: each call adds its arguments
	// to the file calls, then a line --. The file out holds its output and
	// the file exit its exit code.
	bin := t.TempDir()
	const script = `#!/bin/sh
d="$(dirname "$0")"
for a in "$@"; do echo "$a" >> "$d/calls"; done
echo "--" >> "$d/calls"
[ -f "$d/out" ] && cat "$d/out"
exit "$(cat "$d/exit" 2>/dev/null || echo 0)"
`
	if err := os.WriteFile(filepath.Join(bin, "tailscale"), []byte(script), 0o755); err != nil { //nolint:gosec // the fake must run
		t.Fatal(err)
	}
	put := func(name, body string) {
		t.Helper()
		if err := os.WriteFile(filepath.Join(bin, name), []byte(body), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	// calls is what the stand-in got: the text and the number of calls.
	calls := func() (string, int) {
		t.Helper()
		raw, err := os.ReadFile(filepath.Join(bin, "calls"))
		if errors.Is(err, os.ErrNotExist) {
			return "", 0
		}
		if err != nil {
			t.Fatal(err)
		}
		return string(raw), strings.Count(string(raw), "--\n")
	}

	s, base, _ := startAPI(t)
	patch := func(mode string) {
		t.Helper()
		code, body, _ := doJSON(t, http.MethodPatch, base+"/v1/config", map[string]any{"apps.network": mode})
		if code != http.StatusOK {
			t.Fatalf("patch apps.network %s: %d %v", mode, code, body)
		}
	}
	saved := func(want string) bool {
		cfg, err := config.Load()
		return err == nil && cfg.Apps.NetworkMode() == want
	}

	// With no bound app listener, a write of apps.network only saves the config.
	patch("tailnet")
	if raw, n := calls(); n != 0 || !saved("tailnet") {
		t.Fatalf("a write with no app listener: %d calls\n%s", n, raw)
	}

	apl := apps.NewListener(nil, nil, apps.ListenerOptions{Tailnet: apps.NewTailnet(bin)})
	addr, err := apl.ListenAndServe("127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		ctx, cancel := context.WithTimeout(context.Background(), waittest.D(waittest.Default))
		defer cancel()
		_ = apl.Shutdown(ctx)
	})
	s.BindAppsListener(apl)
	// The program answers that the two rules are on for the address of the listener.
	put("out", `{"Web":{"mini.tail1234.ts.net:443":{"Handlers":{"/apps":{"Proxy":"http://`+addr+`/_tailnet/apps"},`+
		`"/_t":{"Proxy":"http://`+addr+`/_t"}}}}}`)
	const remove = "serve\n--yes\n--set-path\n/apps\noff\n--\n"

	// A change applies at once. The mode off reads the rules, then runs the commands that remove them.
	patch("off")
	raw, n := calls()
	if n != 3 || !strings.Contains(raw, remove) || !strings.Contains(raw, "serve\n--yes\n--set-path\n/_t\noff\n--\n") {
		t.Errorf("after the write of off, the program got %d calls:\n%s", n, raw)
	}
	// The mode tailnet runs the commands that set the rules, then reads them.
	patch("tailnet")
	raw, n = calls()
	set := "serve\n--bg\n--yes\n--set-path\n/apps\nhttp://" + addr + "/_tailnet/apps\n--\n"
	if n != 6 || strings.Count(raw, set) != 1 || !strings.Contains(raw, "serve\n--bg\n--yes\n--set-path\n/_t\nhttp://"+addr+"/_t\n--\n") ||
		!strings.HasSuffix(raw, "serve\nstatus\n--json\n--\n") {
		t.Errorf("after the write of tailnet, the program got %d calls:\n%s", n, raw)
	}
	if !saved("tailnet") {
		t.Error("the config does not keep apps.network tailnet")
	}
	if log := sink.String(); strings.Count(log, "apps.network_applied") != 2 || strings.Contains(log, "apps.network_failed") {
		t.Errorf("the log after two good applies:\n%s", log)
	}

	// A write that does not change apps.network runs no command.
	patch("tailnet")
	if _, got := calls(); got != n {
		t.Errorf("a write with the same mode ran the program: %d calls, want %d", got, n)
	}

	// A failure keeps the config and logs apps.network_failed. The node cannot be read,
	// so the mode off runs no command that removes a rule.
	put("exit", "1")
	put("out", "error: Tailscale is stopped.")
	patch("off")
	raw, got := calls()
	if got != n+1 || strings.Count(raw, remove) != 1 {
		t.Errorf("after a node that cannot be read, the program got %d calls:\n%s", got, raw)
	}
	if !saved("off") {
		t.Error("a failure undid apps.network in the config")
	}
	if log := sink.String(); !strings.Contains(log, "apps.network_failed") {
		t.Errorf("the log has no apps.network_failed:\n%s", log)
	}
}

// listedSecret returns the list row of a name, or nil.
func listedSecret(t *testing.T, body map[string]any, name string) map[string]any {
	t.Helper()
	items, _ := body["items"].([]any)
	for _, it := range items {
		if row, _ := it.(map[string]any); row["name"] == name {
			return row
		}
	}
	return nil
}
