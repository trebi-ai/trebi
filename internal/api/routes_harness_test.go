package api_test

import (
	"cmp"
	"context"
	"errors"
	"fmt"
	"maps"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	agentvisor "github.com/trebi-ai/agent-visor"
	agentwire "github.com/trebi-ai/agent-wire"
	"github.com/trebi-ai/trebi/internal/api"
	"github.com/trebi-ai/trebi/internal/harness"
	"github.com/trebi-ai/trebi/internal/home"
	"github.com/trebi-ai/trebi/internal/secrets"
	"github.com/trebi-ai/trebi/internal/store"
)

func TestHarnessAuthGetMode(t *testing.T) {
	_, base := startTestServer(t)

	code, body, _ := doJSON(t, "GET", base+"/v1/harnesses/claude/auth", nil)
	if code != 200 {
		t.Fatalf("%d %v", code, body)
	}
	if body["auth_mode"] != "shared" && body["mode"] != "shared" {
		// auth_mode is the field
		if body["auth_mode"] != harness.AuthModeShared {
			t.Fatalf("mode=%v (must not be hard-coded incorrectly when config missing; default shared)", body["auth_mode"])
		}
	}
	if _, ok := body["login_modes"]; !ok {
		t.Fatalf("login_modes missing: %v", body)
	}
	if _, ok := body["keychain_bound"]; !ok {
		t.Fatalf("keychain_bound missing: %v", body)
	}

	code, body, _ = doJSON(t, "GET", base+"/v1/harnesses/nope/auth", nil)
	if code != 404 {
		t.Fatalf("unknown %d %v", code, body)
	}
}

func TestHarnessAuthMarkGone(t *testing.T) {
	_, base := startTestServer(t)
	code, _, _ := doJSON(t, "POST", base+"/v1/harnesses/claude/auth", map[string]any{})
	if code != 404 && code != 405 {
		t.Fatalf("POST /auth should be gone, got %d", code)
	}
}

func TestHarnessListAuthFields(t *testing.T) {
	_, base := startTestServer(t)
	code, body, _ := doJSON(t, "GET", base+"/v1/harnesses", nil)
	if code != 200 {
		t.Fatalf("%d %v", code, body)
	}
	list, _ := body["harnesses"].([]any)
	if len(list) == 0 {
		t.Fatal("empty")
	}
	row, _ := list[0].(map[string]any)
	for _, k := range []string{"auth_mode", "login_modes", "keychain_bound", "source"} {
		if _, ok := row[k]; !ok {
			t.Fatalf("missing %s in %v", k, row)
		}
	}
}

// TestHarnessRowCodexMachineService covers the base codex in shared mode: its
// row has the service of the user config, and such a run reports no usage.
func TestHarnessRowCodexMachineService(t *testing.T) {
	_, base := startTestServer(t)
	codexHome := t.TempDir()
	t.Setenv("CODEX_HOME", codexHome)
	write := func(body string) {
		t.Helper()
		if err := os.WriteFile(filepath.Join(codexHome, "config.toml"), []byte(body), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	rows := func() map[string]map[string]any {
		code, body, _ := doJSON(t, "GET", base+"/v1/harnesses", nil)
		if code != 200 {
			t.Fatalf("%d %v", code, body)
		}
		out := map[string]map[string]any{}
		list, _ := body["harnesses"].([]any)
		for _, h := range list {
			m, _ := h.(map[string]any)
			out[m["name"].(string)] = m
		}
		return out
	}

	write("model_provider = \"ZAI\"\nmodel = \"glm-5.4\"\n\n[model_providers.ZAI]\nname = \"ZAI\"\nbase_url = \"https://api.z.ai/codex\"\n")
	r := rows()
	svc, _ := r["codex"]["service"].(map[string]any)
	if svc["id"] != "ZAI" || svc["label"] != "ZAI" || svc["address"] != "https://api.z.ai/codex" || svc["model"] != "glm-5.4" {
		t.Fatalf("service: %v", r["codex"]["service"])
	}
	if r["codex"]["reports_usage"] != false {
		t.Fatalf("reports_usage: %v", r["codex"]["reports_usage"])
	}
	// Every row has the key. Only the base codex has a service.
	for name, row := range r {
		if _, ok := row["service"]; !ok {
			t.Fatalf("%s has no service key: %v", name, row)
		}
		if name != "codex" && row["service"] != nil {
			t.Errorf("%s has a service: %v", name, row["service"])
		}
	}

	write("model_provider = \"openai\"\nmodel = \"gpt-5.5\"\n")
	if r = rows(); r["codex"]["service"] != nil {
		t.Fatalf("OpenAI: %v", r["codex"]["service"])
	}

	// A separate codex has its own login and its own folder: no service.
	write("model_provider = \"ZAI\"\nmodel = \"glm-5.4\"\n")
	code, body, _ := doJSON(t, "PATCH", base+"/v1/harnesses/codex", map[string]any{"auth_mode": "separate"})
	if code != 200 {
		t.Fatalf("%d %v", code, body)
	}
	if body["service"] != nil || body["reports_usage"] != true {
		t.Fatalf("separate codex: service %v, reports_usage %v", body["service"], body["reports_usage"])
	}
}

func TestHarnessLocalOnlyRefusal(t *testing.T) {
	_, base := startTestServer(t)
	code, body, _ := doJSON(t, "POST", base+"/v1/harnesses/cursor/login", map[string]any{})
	if code != 422 {
		t.Fatalf("want 422 got %d %v", code, body)
	}
	if errCode(body) != "precondition_failed" {
		t.Fatalf("code %v", body)
	}
	err, _ := body["error"].(map[string]any)
	details, _ := err["details"].(map[string]any)
	if details["local_cmd"] == nil || details["hint"] == nil {
		t.Fatalf("details %v", details)
	}
}

func TestHarnessLoginCodeNoSession(t *testing.T) {
	_, base := startTestServer(t)
	code, body, _ := doJSON(t, "POST", base+"/v1/harnesses/claude/login", map[string]any{"code": "ABCD"})
	if code != 409 || errCode(body) != "conflict" {
		t.Fatalf("%d %v", code, body)
	}
}

func TestHarnessLogoutSharedRequiresConfirm(t *testing.T) {
	_, base := startTestServer(t)
	code, body, _ := doJSON(t, "POST", base+"/v1/harnesses/claude/logout", map[string]any{})
	if code != 400 || errCode(body) != "validation" {
		t.Fatalf("%d %v", code, body)
	}
}

func TestHarnessLoginToken(t *testing.T) {
	_, base := startTestServer(t)
	code, body, _ := doJSON(t, "POST", base+"/v1/harnesses/claude/login", map[string]any{
		"token": "sk-test",
	})
	if code != 200 {
		t.Fatalf("%d %v", code, body)
	}
	if body["auth_status"] != "ok" && body["auth_ok"] != true {
		t.Fatalf("token login should probe ok via L1: %v", body)
	}
}

func TestHarnessPatchMode(t *testing.T) {
	_, base := startTestServer(t)
	code, body, _ := doJSON(t, "PATCH", base+"/v1/harnesses/claude", map[string]any{
		"auth_mode": "separate",
	})
	if code != 200 {
		t.Fatalf("%d %v", code, body)
	}
	if body["auth_mode"] != "separate" {
		t.Fatalf("%v", body)
	}
}

// TestHarnessPatchGemini proves that gemini takes the on/off setting: the
// patch returns 200 and the row has the new value.
func TestHarnessPatchGemini(t *testing.T) {
	_, base := startTestServer(t)
	for _, on := range []bool{true, false} {
		code, body, _ := doJSON(t, "PATCH", base+"/v1/harnesses/gemini", map[string]any{
			"enabled": on,
		})
		if code != 200 || body["enabled"] != on {
			t.Fatalf("enabled %v: %d %v", on, code, body)
		}
	}
}

func TestHarnessPatchModeFakeNotPersisted(t *testing.T) {
	_, base := startTestServer(t)
	code, body, _ := doJSON(t, "PATCH", base+"/v1/harnesses/fake", map[string]any{
		"auth_mode": "separate",
	})
	if code != 422 || errCode(body) != "precondition_failed" {
		t.Fatalf("%d %v", code, body)
	}
}

func TestHarnessEnsureFake(t *testing.T) {
	_, base := startTestServer(t)
	code, body, _ := doJSON(t, "POST", base+"/v1/harnesses/fake/ensure", nil)
	if code != 200 {
		t.Fatalf("%d %v", code, body)
	}
	if body["ensured"] != true {
		t.Fatalf("%v", body)
	}
}

func TestHarnessEnsureInstallError(t *testing.T) {
	_, base := startTestServer(t)
	dir := home.HarnessDir("claude")
	if err := os.MkdirAll(filepath.Join(dir, "trebi-settings.json"), 0o755); err != nil {
		t.Fatal(err)
	}
	code, body, _ := doJSON(t, "POST", base+"/v1/harnesses/claude/ensure", nil)
	if code != 200 {
		t.Fatalf("%d %v", code, body)
	}
	if body["ensured"] != false {
		t.Fatalf("want ensured false got %v", body)
	}
	if body["error"] == nil || body["error"] == "" {
		t.Fatalf("want error got %v", body)
	}
}

// fakeUsageSource is the limits source of the poller: a result for each name.
type fakeUsageSource struct{ reads map[string]error }

func (f fakeUsageSource) LimitTargets(context.Context) ([]string, error) {
	return slices.Sorted(maps.Keys(f.reads)), nil
}

func (f fakeUsageSource) ReadLimits(_ context.Context, name string) (agentwire.Limits, error) {
	if err, ok := f.reads[name]; !ok || err != nil {
		return agentwire.Limits{}, cmp.Or(err, harness.ErrNotFound)
	}
	return agentwire.Limits{Plan: "plus", Windows: []agentwire.LimitWindow{
		{Key: agentwire.WindowWeekly, Minutes: 10080, UsedPercent: 42, ResetsAt: time.Now().Add(time.Hour)},
		{Key: agentwire.WindowFiveHour, Minutes: 300, Below: 90},
	}}, nil
}

func (f fakeUsageSource) Version(context.Context, string) (agentvisor.Harness, error) {
	return agentvisor.Harness{}, nil
}

// resumeHook says that a read of each named harness ended its pause.
type resumeHook map[string]bool

func (h resumeHook) LimitsRead(_ context.Context, name string) bool { return h[name] }

func TestHarnessUsageRoutes(t *testing.T) {
	var st *store.Store
	srv, base := startTestServerSeeded(t, api.Options{}, func(s *store.Store) { st = s })
	src := fakeUsageSource{reads: map[string]error{
		"codex": nil, "fake": nil, "claude": harness.ErrLimitsUnavailable, "grok": errors.New("child died"),
	}}
	srv.BindUsage(harness.NewUsagePoller(harness.NewUsageStore(st), src, time.Hour).WithSessionDirs(t.TempDir()).
		WithReadHook(resumeHook{"fake": true}))

	rows := func() map[string]map[string]any {
		_, list, _ := doJSON(t, "GET", base+"/v1/harnesses", nil)
		out := map[string]map[string]any{}
		for _, h := range list["harnesses"].([]any) {
			m := h.(map[string]any)
			out[m["name"].(string)] = m
		}
		return out
	}
	if r := rows(); r["codex"]["limits_read"] != nil || r["fake"]["reports_usage"] != false {
		t.Fatalf("before a read: %v %v", r["codex"], r["fake"])
	}
	code, body, _ := doJSON(t, "GET", base+"/v1/harnesses/usage", nil)
	if list, _ := body["harnesses"].([]any); code != 200 || list == nil || len(list) != 0 {
		t.Fatalf("empty: %d %v", code, body)
	}
	if _, has := body["refresh_errors"]; has {
		t.Fatalf("a plain read has no refresh_errors: %v", body)
	}

	// A named read: 404, then the read, then the gap.
	code, body, _ = doJSON(t, "POST", base+"/v1/harnesses/usage/refresh", map[string]any{"harness": "nope"})
	if code != 404 || errCode(body) != "not_found" {
		t.Fatalf("unknown harness: %d %v", code, body)
	}
	code, body, _ = doJSON(t, "POST", base+"/v1/harnesses/usage/refresh", map[string]any{"harness": "codex"})
	if code != 200 {
		t.Fatalf("refresh codex: %d %v", code, body)
	}
	list, _ := body["harnesses"].([]any)
	if len(list) != 1 || len(body["refresh_errors"].(map[string]any)) != 0 || len(body["resumed"].([]any)) != 0 {
		t.Fatalf("refresh body %v", body)
	}
	h, _ := list[0].(map[string]any)
	wins, _ := h["windows"].([]any)
	if h["harness"] != "codex" || h["plan"] != "plus" || len(wins) != 2 {
		t.Fatalf("usage %v", h)
	}
	five, _ := wins[0].(map[string]any)
	weekly, _ := wins[1].(map[string]any)
	if weekly["key"] != "weekly" || weekly["used_percent"] != 42.0 || weekly["below_percent"] != 0.0 || weekly["source"] != "probe" ||
		five["key"] != "five_hour" || five["used_percent"] != 0.0 || five["below_percent"] != 90.0 {
		t.Fatalf("windows %v", wins)
	}
	code, body, _ = doJSON(t, "POST", base+"/v1/harnesses/usage/refresh", map[string]any{"harness": "codex"})
	if code != 429 || errCode(body) != "rate_limited" {
		t.Fatalf("second named refresh: %d %v", code, body)
	}

	// No name: the other targets are read; codex is in its gap.
	code, body, _ = doJSON(t, "POST", base+"/v1/harnesses/usage/refresh", nil)
	if code != 200 {
		t.Fatalf("refresh all: %d %v", code, body)
	}
	errs, _ := body["refresh_errors"].(map[string]any)
	if len(errs) != 1 || errs["grok"] != "child died" || body["refresh_error"] != "child died" {
		t.Fatalf("errors: %v", body)
	}
	if list, _ := body["harnesses"].([]any); len(list) != 2 {
		t.Fatalf("harnesses after refresh all: %v", body)
	}
	if resumed, _ := body["resumed"].([]any); len(resumed) != 1 || resumed[0] != "fake" {
		t.Fatalf("resumed: %v", body["resumed"])
	}
	code, body, _ = doJSON(t, "POST", base+"/v1/harnesses/usage/refresh", map[string]any{})
	if code != 429 {
		t.Fatalf("all in the gap: %d %v", code, body)
	}

	r := rows()
	if r["codex"]["limits_read"] != "ok" || r["fake"]["limits_read"] != "ok" || r["fake"]["reports_usage"] != true {
		t.Fatalf("ok rows: %v %v", r["codex"], r["fake"])
	}
	if r["claude"]["limits_read"] != "unavailable" || r["claude"]["reports_usage"] != true {
		t.Fatalf("claude row: %v", r["claude"])
	}
	if r["grok"]["limits_read"] != "failed" || r["grok"]["reports_usage"] != true {
		t.Fatalf("grok row: %v", r["grok"])
	}
}

func TestHarnessPatchSettings(t *testing.T) {
	_, base := startTestServer(t)
	code, body, _ := doJSON(t, "PATCH", base+"/v1/harnesses/codex", map[string]any{
		"enabled": true, "model": "gpt-5.5", "effort": "high",
	})
	if code != 200 || body["model"] != "gpt-5.5" || body["effort"] != "high" || body["enabled"] != true {
		t.Fatalf("round trip: %d %v", code, body)
	}
	code, body, _ = doJSON(t, "PATCH", base+"/v1/harnesses/codex", map[string]any{"effort": "huge"})
	if code != 400 || errCode(body) != "validation" {
		t.Fatalf("bad effort: %d %v", code, body)
	}
	code, body, _ = doJSON(t, "PATCH", base+"/v1/harnesses/fake", map[string]any{"model": "x"})
	if code != 422 || errCode(body) != "precondition_failed" {
		t.Fatalf("model on a harness with no model setting: %d %v", code, body)
	}
	code, body, _ = doJSON(t, "PATCH", base+"/v1/harnesses/codex", map[string]any{"enabled": false})
	if code != 200 || body["enabled"] != false {
		t.Fatalf("turn off: %d %v", code, body)
	}
	code, body, _ = doJSON(t, "PATCH", base+"/v1/harnesses/grok", map[string]any{"approval": "auto"})
	if code != 200 || body["approval"] != "auto" || body["asks_approval"] != false {
		t.Fatalf("grok approval: %d %v", code, body)
	}
	code, body, _ = doJSON(t, "PATCH", base+"/v1/harnesses/grok", map[string]any{"approval": "always"})
	if code != 400 || errCode(body) != "validation" {
		t.Fatalf("bad approval: %d %v", code, body)
	}
}

func TestHarnessPatchBackup(t *testing.T) {
	_, base := startTestServer(t)
	for _, n := range []string{"claude", "codex"} {
		if code, body, _ := doJSON(t, "PATCH", base+"/v1/harnesses/"+n, map[string]any{"enabled": true}); code != 200 {
			t.Fatalf("enable %s: %d %v", n, code, body)
		}
	}
	code, body, _ := doJSON(t, "PATCH", base+"/v1/harnesses/claude", map[string]any{"backup": "codex"})
	if code != 200 || body["backup"] != "codex" {
		t.Fatalf("set backup: %d %v", code, body)
	}
	for _, c := range []struct {
		name, backup string
	}{{"codex", "claude"}, {"claude", "claude"}, {"claude", "nope"}} {
		code, body, _ = doJSON(t, "PATCH", base+"/v1/harnesses/"+c.name, map[string]any{"backup": c.backup})
		if code != 400 {
			t.Fatalf("%s backup %s: %d %v", c.name, c.backup, code, body)
		}
	}
	_, list, _ := doJSON(t, "GET", base+"/v1/harnesses", nil)
	rows := map[string]map[string]any{}
	for _, h := range list["harnesses"].([]any) {
		m := h.(map[string]any)
		rows[m["name"].(string)] = m
	}
	if rows["claude"]["backup"] != "codex" || rows["claude"]["backup_active"] != nil {
		t.Fatalf("claude row: %v", rows["claude"])
	}
	if rows["codex"]["backup"] != nil {
		t.Fatalf("other row: %v", rows["codex"])
	}
	code, body, _ = doJSON(t, "PATCH", base+"/v1/harnesses/claude", map[string]any{"backup": ""})
	if code != 200 || body["backup"] != nil {
		t.Fatalf("clear backup: %d %v", code, body)
	}
}

func TestDeleteVariantRelinksBackup(t *testing.T) {
	_, base := startTestServer(t)
	for _, n := range []string{"claude", "codex"} {
		doJSON(t, "PATCH", base+"/v1/harnesses/"+n, map[string]any{"enabled": true})
	}
	if code, body, _ := doJSON(t, "POST", base+"/v1/harnesses", map[string]any{"name": "claude-zai", "base": "claude"}); code != http.StatusCreated {
		t.Fatalf("create %d %v", code, body)
	}
	for n, b := range map[string]string{"claude-zai": "codex", "codex": ""} {
		if code, body, _ := doJSON(t, "PATCH", base+"/v1/harnesses/"+n, map[string]any{"backup": b}); code != 200 {
			t.Fatalf("backup of %s: %d %v", n, code, body)
		}
	}
	if code, body, _ := doJSON(t, "PATCH", base+"/v1/harnesses/claude", map[string]any{"backup": "claude-zai"}); code != 200 {
		t.Fatalf("claude backup: %d %v", code, body)
	}
	if code, body, _ := doJSON(t, "DELETE", base+"/v1/harnesses/claude-zai", nil); code != http.StatusNoContent {
		t.Fatalf("delete %d %v", code, body)
	}
	_, list, _ := doJSON(t, "GET", base+"/v1/harnesses", nil)
	for _, h := range list["harnesses"].([]any) {
		if m := h.(map[string]any); m["name"] == "claude" && m["backup"] != "codex" {
			t.Fatalf("claude backup after delete: %v", m["backup"])
		}
	}
}

func TestHarnessFilesRoutes(t *testing.T) {
	t.Setenv("HOME", t.TempDir())
	_, base := startTestServer(t)
	files := base + "/v1/harnesses/claude/files"
	code, body, _ := doJSON(t, "GET", files, nil)
	list, _ := body["files"].([]any)
	if code != 200 || len(list) != 4 {
		t.Fatalf("list: %d %v", code, body)
	}
	if code, body, _ = doJSON(t, "PUT", files+"/settings_prefs", map[string]any{"content": "{}"}); code != 409 {
		t.Fatalf("write in yours mode: %d %v", code, body)
	}
	if code, body, _ = doJSON(t, "POST", files+"/settings_prefs/own", map[string]any{"start": "empty"}); code != 200 {
		t.Fatalf("own: %d %v", code, body)
	}
	code, body, hdr := doJSON(t, "GET", files+"/settings_prefs", nil)
	etag, _ := body["etag"].(string)
	if code != 200 || etag == "" || hdr.Get("ETag") == "" {
		t.Fatalf("read: %d %v", code, body)
	}
	code, body, _ = doJSON(t, "PUT", files+"/settings_prefs", map[string]any{"content": "{\n  \"a\": ,\n}"})
	details, _ := body["error"].(map[string]any)["details"].(map[string]any)
	if code != 422 || details["line"] != float64(2) {
		t.Fatalf("parse error: %d %v", code, body)
	}
	code, body, _ = doJSONHeaders(t, "PUT", files+"/settings_prefs", map[string]any{"content": "{}\n"}, map[string]string{"If-Match": `"stale"`})
	if code != 412 {
		t.Fatalf("stale: %d %v", code, body)
	}
	code, body, _ = doJSONHeaders(t, "PUT", files+"/settings_prefs", map[string]any{"content": "{\"model\": \"opus\"}\n"}, map[string]string{"If-Match": `"` + etag + `"`})
	if code != 200 {
		t.Fatalf("write: %d %v", code, body)
	}
	if code, body, _ = doJSON(t, "DELETE", files+"/settings_prefs/own", nil); code != 400 {
		t.Fatalf("reset needs confirm: %d %v", code, body)
	}
	if code, body, _ = doJSON(t, "DELETE", files+"/settings_prefs/own?confirm=1", nil); code != 200 {
		t.Fatalf("reset: %d %v", code, body)
	}
	if code, _, _ = doJSON(t, "GET", files+"/nope", nil); code != 404 {
		t.Fatalf("unknown key: %d", code)
	}
}

func TestHarnessRowUsesVisorInstall(t *testing.T) {
	dir := t.TempDir()
	bin := filepath.Join(dir, "fake")
	if err := os.WriteFile(bin, []byte("#!/bin/sh\nexit 0\n"), 0o755); err != nil {
		t.Fatal(err)
	}
	t.Setenv("PATH", dir+string(os.PathListSeparator)+os.Getenv("PATH"))
	_, base := startTestServer(t)
	code, list, _ := doJSON(t, "GET", base+"/v1/harnesses", nil)
	if code != 200 {
		t.Fatalf("%d %v", code, list)
	}
	var body map[string]any
	for _, r := range list["harnesses"].([]any) {
		if row, _ := r.(map[string]any); row["name"] == "fake" {
			body = row
		}
	}
	if body["installed"] != true || body["bin_path"] != bin || body["source"] != "system" {
		t.Fatalf("installed=%v bin_path=%v source=%v", body["installed"], body["bin_path"], body["source"])
	}
}

// TestHarnessVariantCRUD covers a variant from create to delete: the env
// with a secret that the API never returns, the env patch, the jobs count,
// and the move of the jobs on delete.
func TestHarnessVariantCRUD(t *testing.T) {
	_, base := startTestServer(t)

	code, row, _ := doJSON(t, "POST", base+"/v1/harnesses", map[string]any{
		"name": "claude-zai", "base": "claude", "label": "Claude (Z.ai)", "model": "glm-5",
		"env": map[string]any{
			"ANTHROPIC_BASE_URL":   map[string]any{"value": "https://api.z.ai/api/anthropic"},
			"ANTHROPIC_AUTH_TOKEN": map[string]any{"value": "tok-123", "secret": true},
		},
	})
	if code != http.StatusCreated {
		t.Fatalf("create %d %v", code, row)
	}
	if row["base"] != "claude" || row["label"] != "Claude (Z.ai)" || row["sign_in"] != harness.SignInService || row["enabled"] != true {
		t.Fatalf("row: %v", row)
	}
	env := map[string]map[string]any{}
	for _, e := range row["env"].([]any) {
		m := e.(map[string]any)
		env[m["key"].(string)] = m
	}
	if tok := env["ANTHROPIC_AUTH_TOKEN"]; tok["secret"] != true || tok["set"] != true || tok["value"] != nil {
		t.Fatalf("secret env: %v", tok)
	}
	if env["ANTHROPIC_BASE_URL"]["value"] != "https://api.z.ai/api/anthropic" {
		t.Fatalf("plain env: %v", env)
	}
	if v, err := secrets.Get("harness.claude-zai.ANTHROPIC_AUTH_TOKEN"); err != nil || v != "tok-123" {
		t.Fatalf("secret %q %v", v, err)
	}

	for _, tc := range []struct {
		body map[string]any
		code int
	}{
		{map[string]any{"name": "claude-zai", "base": "claude"}, http.StatusConflict},
		{map[string]any{"name": "codex", "base": "claude"}, http.StatusBadRequest},
		{map[string]any{"name": "Bad Name", "base": "claude"}, http.StatusBadRequest},
		{map[string]any{"name": "codex-x", "base": "codex"}, http.StatusBadRequest},
		{map[string]any{"name": "claude-y", "base": "claude", "env": map[string]any{"CLAUDE_CONFIG_DIR": map[string]any{"value": "/x"}}}, http.StatusBadRequest},
	} {
		if code, body, _ := doJSON(t, "POST", base+"/v1/harnesses", tc.body); code != tc.code {
			t.Fatalf("create %v: %d %v", tc.body, code, body)
		}
	}

	// A secret becomes plain only with a new value. A removed secret is gone.
	if code, body, _ := doJSON(t, "PATCH", base+"/v1/harnesses/claude-zai", map[string]any{"env": map[string]any{"ANTHROPIC_AUTH_TOKEN": map[string]any{"secret": false}}}); code != http.StatusBadRequest {
		t.Fatalf("secret to plain with no value: %d %v", code, body)
	}
	if code, body, _ := doJSON(t, "PATCH", base+"/v1/harnesses/claude-zai", map[string]any{"env": map[string]any{"ANTHROPIC_AUTH_TOKEN": map[string]any{"value": " \n", "secret": true}}}); code != http.StatusBadRequest {
		t.Fatalf("empty secret: %d %v", code, body)
	}
	code, row, _ = doJSON(t, "PATCH", base+"/v1/harnesses/claude-zai", map[string]any{
		"label": "Z.ai", "env": map[string]any{"ANTHROPIC_AUTH_TOKEN": nil, "ANTHROPIC_MODEL": map[string]any{"value": "glm-5"}},
	})
	if code != http.StatusOK || row["label"] != "Z.ai" {
		t.Fatalf("patch %d %v", code, row)
	}
	if _, err := secrets.Get("harness.claude-zai.ANTHROPIC_AUTH_TOKEN"); err == nil {
		t.Fatal("the removed secret stays")
	}
	if code, body, _ := doJSON(t, "PATCH", base+"/v1/harnesses/claude-zai", map[string]any{"updates": "keep"}); code == http.StatusOK {
		t.Fatalf("a variant took updates: %v", body)
	}

	wsDir := t.TempDir()
	writeFiles(t, map[string]string{
		filepath.Join(wsDir, "agents", "ops", "AGENT.md"):      "---\ndescription: Ops agent.\n---\n\nRun ops.\n",
		filepath.Join(wsDir, "agents", "ops", "zai", "JOB.md"): "---\nharness: claude-zai\n---\n\nDo work.\n",
	})
	wsID := addWorkspace(t, base, wsDir, "variant-ws")
	if j := listJobs(t, base, "workspace="+wsID)["ops/zai"]; j["harness"] != "claude-zai" {
		t.Fatalf("job harness: %v", j)
	}
	_, list, _ := doJSON(t, "GET", base+"/v1/harnesses", nil)
	for _, h := range list["harnesses"].([]any) {
		if m := h.(map[string]any); m["name"] == "claude-zai" && m["jobs"] != float64(1) {
			t.Fatalf("jobs count: %v", m)
		}
	}

	code, body, _ := doJSON(t, "DELETE", base+"/v1/harnesses/claude-zai", nil)
	if code != http.StatusConflict {
		t.Fatalf("delete in use %d %v", code, body)
	}
	if e, _ := body["error"].(map[string]any); e["code"] != "in_use" || e["details"].(map[string]any)["jobs"] != float64(1) {
		t.Fatalf("in_use: %v", body)
	}
	if code, body, _ := doJSON(t, "DELETE", base+"/v1/harnesses/claude", nil); code != http.StatusUnprocessableEntity {
		t.Fatalf("delete built-in %d %v", code, body)
	}
	if code, body, _ := doJSON(t, "DELETE", base+"/v1/harnesses/claude-zai?move_to=claude", nil); code != http.StatusNoContent {
		t.Fatalf("delete %d %v", code, body)
	}
	if j := listJobs(t, base, "workspace="+wsID)["ops/zai"]; j["harness"] != "claude" {
		t.Fatalf("moved job: %v", j)
	}
	data, err := os.ReadFile(filepath.Join(wsDir, "agents", "ops", "zai", "JOB.md"))
	if err != nil || !strings.Contains(string(data), "harness: claude\n") {
		t.Fatalf("JOB.md: %q %v", data, err)
	}
	if code, _, _ := doJSON(t, "GET", base+"/v1/harnesses/claude-zai/auth", nil); code != http.StatusNotFound {
		t.Fatalf("deleted variant answers %d", code)
	}
}

func TestWriteVisorErrDownload(t *testing.T) {
	cases := []struct {
		err    error
		status int
		code   string
	}{
		{fmt.Errorf("install claude: %w", agentvisor.ErrDownload), http.StatusBadGateway, "download_failed"},
		{fmt.Errorf("install claude: %w", agentvisor.ErrUnsupported), http.StatusUnprocessableEntity, "precondition_failed"},
		{harness.ErrNoVisor, http.StatusServiceUnavailable, "unavailable"},
	}
	for _, c := range cases {
		rec := httptest.NewRecorder()
		api.WriteVisorErr(rec, c.err)
		if rec.Code != c.status || !strings.Contains(rec.Body.String(), `"code":"`+c.code+`"`) {
			t.Errorf("%v: got %d %s, want %d %s", c.err, rec.Code, rec.Body.String(), c.status, c.code)
		}
	}
}
