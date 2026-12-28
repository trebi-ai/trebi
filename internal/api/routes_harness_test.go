package api_test

import (
	"cmp"
	"context"
	"errors"
	"fmt"
	"maps"
	"net/http"
	"os"
	"path/filepath"
	"reflect"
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
	for _, power := range []string{"sonnet", "off", ""} {
		code, body, _ = doJSON(t, "PATCH", base+"/v1/harnesses/claude", map[string]any{"power_model": power})
		if code != 200 || body["power_model"] != power || body["power_model_default"] != "opus" {
			t.Fatalf("power model %q: %d %v", power, code, body)
		}
	}
	rows := harnessRows(t, base)
	if d, ok := rows["codex"]["power_model_default"]; !ok || d != "" {
		t.Fatalf("codex has an empty power default: %v", rows["codex"])
	}
	if _, ok := rows["fake"]["power_model"]; ok {
		t.Fatalf("fake takes no model: %v", rows["fake"])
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

func TestHarnessPreferences(t *testing.T) {
	_, base := startTestServer(t)
	url := base + "/v1/harnesses/"
	if code, body, _ := doJSON(t, "POST", base+"/v1/harnesses", map[string]any{"name": "claude-work", "base": "claude"}); code != http.StatusCreated {
		t.Fatalf("create %d %v", code, body)
	}
	check := func(name string, want map[string]any) {
		t.Helper()
		if got := harnessRows(t, base)[name]["preferences"]; !reflect.DeepEqual(got, want) {
			t.Fatalf("%s: %v, want %v", name, got, want)
		}
	}
	check("claude", map[string]any{"prefs": "on", "local": "on", "plugins": "on", "hooks": "off", "commands": "on", "status_line": "off"})
	check("claude-work", map[string]any{"prefs": "same", "local": "same", "plugins": "same", "hooks": "same", "commands": "same", "status_line": "same"})
	check("opencode", map[string]any{"prefs": "off", "local": nil, "plugins": "on", "hooks": nil, "commands": nil, "status_line": nil})
	check("omp", map[string]any{"prefs": "always", "local": "always", "plugins": "always", "hooks": "always", "commands": "always", "status_line": "always"})

	for _, tc := range []struct {
		name, pref, value string
		code              int
	}{
		{"claude", "hooks", "on", 200},
		{"claude-work", "hooks", "off", 200},
		{"claude-work", "plugins", "off", 200},
		{"claude-work", "plugins", "same", 200},
		{"claude", "hooks", "same", 400},
		{"claude", "hooks", "maybe", 400},
		{"claude", "colors", "on", 400},
		{"cursor", "hooks", "on", 400},
		{"omp", "hooks", "off", 400},
	} {
		code, body, _ := doJSON(t, "PATCH", url+tc.name, map[string]any{"preferences": map[string]any{tc.pref: tc.value}})
		if code != tc.code {
			t.Fatalf("%+v: %d %v", tc, code, body)
		}
		if code == 400 && (errCode(body) != "validation" || errDetails(body)["field"] != "preferences."+tc.pref) {
			t.Fatalf("%+v: %v", tc, body)
		}
	}
	check("claude", map[string]any{"prefs": "on", "local": "on", "plugins": "on", "hooks": "on", "commands": "on", "status_line": "off"})
	check("claude-work", map[string]any{"prefs": "same", "local": "same", "plugins": "same", "hooks": "off", "commands": "same", "status_line": "same"})
	st := mustOpenStore(t, home.DBPath())
	defer func() { _ = st.Close() }()
	if busCount(t, st, "harness.updated") == 0 {
		t.Fatal("no harness.updated")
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
	if code != 200 || len(list) != 2 {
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

// TestHarnessVariantCRUD covers a variant from create to delete: the env
// with a secret that the API never returns, the env patch, the jobs count,
// the move of the jobs on delete, and a variant with a service.
func TestHarnessVariantCRUD(t *testing.T) {
	_, base := startTestServer(t)
	t.Setenv("CODEX_HOME", t.TempDir())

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
	env := envOf(t, row)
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
		{map[string]any{"name": "cursor-x", "base": "cursor"}, http.StatusBadRequest},
		{map[string]any{"name": "claude-y", "base": "claude", "env": map[string]any{"CLAUDE_CONFIG_DIR": map[string]any{"value": "/x"}}}, http.StatusBadRequest},
		// A service must speak an API of its base.
		{map[string]any{"name": "pi-bad", "base": "pi", "service": map[string]any{"address": "https://api.z.ai/api/v1", "model": "glm-5.4", "speaks": "responses"}}, http.StatusBadRequest},
		// Claude Code takes no service.
		{map[string]any{"name": "claude-svc", "base": "claude", "service": map[string]any{"address": "https://api.z.ai/api/anthropic", "model": "glm-5.4"}}, http.StatusUnprocessableEntity},
	} {
		if code, body, _ := doJSON(t, "POST", base+"/v1/harnesses", tc.body); code != tc.code {
			t.Fatalf("create %v: %d %v", tc.body, code, body)
		}
	}

	// A codex variant with a service: the row has the service, the key is a
	// secret in the env, and a run uses no plan of the vendor.
	const serviceKey = "harness.codex-zai.CODEX_SERVICE_KEY"
	code, row, _ = doJSON(t, "POST", base+"/v1/harnesses", map[string]any{
		"name": "codex-zai", "base": "codex", "label": "Codex (Z.ai)",
		"service": map[string]any{"label": "Z.ai", "address": "https://api.z.ai/api/v1", "model": "glm-5.4", "key": "svc-key-123"},
	})
	if code != http.StatusCreated {
		t.Fatalf("create a variant with a service %d %v", code, row)
	}
	if row["base"] != "codex" || row["label"] != "Codex (Z.ai)" || row["sign_in"] != harness.SignInService ||
		row["auth_mode"] != harness.AuthModeSeparate || row["reports_usage"] != false || row["enabled"] != true {
		t.Fatalf("row of the service variant: %v", row)
	}
	want := map[string]any{"id": "codex-zai", "label": "Z.ai", "address": "https://api.z.ai/api/v1", "model": "glm-5.4", "speaks": "responses", "key": true}
	if !reflect.DeepEqual(row["service"], want) {
		t.Fatalf("service: %v", row["service"])
	}
	if key := envOf(t, row)["CODEX_SERVICE_KEY"]; key["secret"] != true || key["set"] != true || key["value"] != nil {
		t.Fatalf("the key of the service is not a secret of the env: %v", key)
	}
	if strings.Contains(fmt.Sprint(row), "svc-key-123") {
		t.Fatalf("the reply holds the key: %v", row)
	}
	if v, err := secrets.Get(serviceKey); err != nil || string(v) != "svc-key-123" {
		t.Fatalf("secret %q %v", v, err)
	}
	configData, err := os.ReadFile(home.ConfigPath())
	if err != nil || strings.Contains(string(configData), "svc-key-123") {
		t.Fatalf("config.yaml holds the key: %v", err)
	}

	// A patch replaces the service and keeps the key. Null removes the
	// service with its key.
	code, row, _ = doJSON(t, "PATCH", base+"/v1/harnesses/codex-zai", map[string]any{
		"service": map[string]any{"label": "Z.ai", "address": "https://api.z.ai/api/v1", "model": "glm-5.5"},
	})
	if code != http.StatusOK {
		t.Fatalf("patch the service %d %v", code, row)
	}
	want["model"] = "glm-5.5"
	if !reflect.DeepEqual(row["service"], want) {
		t.Fatalf("service after the patch: %v", row["service"])
	}
	if v, err := secrets.Get(serviceKey); err != nil || string(v) != "svc-key-123" {
		t.Fatalf("the patch dropped the key: %q %v", v, err)
	}
	if code, row, _ = doJSON(t, "PATCH", base+"/v1/harnesses/codex-zai", map[string]any{"service": nil}); code != http.StatusOK {
		t.Fatalf("remove the service %d %v", code, row)
	}
	if row["service"] != nil || row["reports_usage"] != true || row["sign_in"] != harness.SignInOwn {
		t.Fatalf("row after the removal: %v", row)
	}
	if _, has := envOf(t, row)["CODEX_SERVICE_KEY"]; has {
		t.Fatalf("the env kept the key of the service: %v", row["env"])
	}
	if _, err := secrets.Get(serviceKey); err == nil {
		t.Fatal("the removed key stays in the secret store")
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

// TestHarnessMachineServiceRoute covers the machine setup of codex: the ZAI
// service with no key value, for the base and for its variants. Another base
// takes no machine setup.
func TestHarnessMachineServiceRoute(t *testing.T) {
	_, base := startTestServer(t)
	dir := writeMachineZAI(t)
	for _, v := range [][2]string{{"codex-work", "codex"}, {"oc-work", "opencode"}} {
		code, body, _ := doJSON(t, "POST", base+"/v1/harnesses", map[string]any{"name": v[0], "base": v[1]})
		if code != http.StatusCreated {
			t.Fatalf("create %s: %d %v", v[0], code, body)
		}
	}
	read := func(name string) map[string]any {
		t.Helper()
		code, body, _ := doJSON(t, "GET", base+"/v1/harnesses/"+name+"/machine-service", nil)
		if code != 200 {
			t.Fatalf("%s: %d %v", name, code, body)
		}
		return body
	}
	want := map[string]any{
		"id": "ZAI", "label": "ZAI", "address": "https://api.z.ai/api/v1", "model": "glm-5.4", "speaks": "responses", "key": true,
	}
	// The base and a variant of codex give the machine setup. The row of the
	// base carries the same service.
	for _, name := range []string{"codex", "codex-work"} {
		body := read(name)
		if body["harness"] != name || !reflect.DeepEqual(body["service"], want) {
			t.Fatalf("%s: %v", name, body)
		}
		if strings.Contains(fmt.Sprint(body), "zai-test-key") {
			t.Fatalf("%s: the reply holds the key: %v", name, body)
		}
	}
	if svc := harnessRows(t, base)["codex"]["service"]; !reflect.DeepEqual(svc, want) {
		t.Fatalf("the row of codex: %v", svc)
	}
	// Another base takes no machine setup.
	for _, name := range []string{"claude", "oc-work"} {
		code, body, _ := doJSON(t, "GET", base+"/v1/harnesses/"+name+"/machine-service", nil)
		if code != http.StatusUnprocessableEntity || errCode(body) != "precondition_failed" {
			t.Fatalf("%s: %d %v", name, code, body)
		}
	}
	if code, body, _ := doJSON(t, "GET", base+"/v1/harnesses/nope/machine-service", nil); code != http.StatusNotFound || errCode(body) != "not_found" {
		t.Fatalf("unknown harness: %d %v", code, body)
	}
	// A machine setup that asks the vendor itself gives no service.
	write := func(name, body string) {
		t.Helper()
		if err := os.WriteFile(filepath.Join(dir, name), []byte(body), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	write("config.toml", "model_provider = \"openai\"\nmodel = \"gpt-5.5\"\n")
	if body := read("codex"); body["service"] != nil {
		t.Fatalf("OpenAI: %v", body)
	}
	// With no key on the machine, the service stays and key is false.
	write("config.toml", fmt.Sprintf(zaiConfigTOML, dir))
	if err := os.Remove(filepath.Join(dir, "auth.json")); err != nil {
		t.Fatal(err)
	}
	want["key"] = false
	if body := read("codex-work"); !reflect.DeepEqual(body["service"], want) {
		t.Fatalf("no key on the machine: %v", body)
	}
}

// TestHarnessLoginTokenVariant covers a key login on a variant of codex: the
// key goes to the variant, which then signs in on its own. The base keeps its
// state.
func TestHarnessLoginTokenVariant(t *testing.T) {
	_, base := startTestServer(t)
	t.Setenv("CODEX_HOME", t.TempDir())
	before := harnessRows(t, base)["codex"]
	code, body, _ := doJSON(t, "POST", base+"/v1/harnesses", map[string]any{"name": "codex-work", "base": "codex"})
	if code != http.StatusCreated {
		t.Fatalf("create %d %v", code, body)
	}
	code, body, _ = doJSON(t, "POST", base+"/v1/harnesses/codex-work/login", map[string]any{"token": "variant-key-123"})
	if code != 200 || body["auth_ok"] != true || body["auth_mode"] != harness.AuthModeSeparate || strings.Contains(fmt.Sprint(body), "variant-key-123") {
		t.Fatalf("login %d %v", code, body)
	}
	rows := harnessRows(t, base)
	if rows["codex-work"]["sign_in"] != harness.SignInOwn || rows["codex-work"]["auth_ok"] != true {
		t.Fatalf("the variant: %v", rows["codex-work"])
	}
	if rows["codex"]["sign_in"] != before["sign_in"] || rows["codex"]["auth_ok"] != before["auth_ok"] {
		t.Fatalf("the base changed: before %v, after %v", before, rows["codex"])
	}
}

// harnessRows gives the rows of GET /v1/harnesses by name.
func harnessRows(t *testing.T, base string) map[string]map[string]any {
	t.Helper()
	code, body, _ := doJSON(t, "GET", base+"/v1/harnesses", nil)
	if code != 200 {
		t.Fatalf("%d %v", code, body)
	}
	out := map[string]map[string]any{}
	list, _ := body["harnesses"].([]any)
	for _, h := range list {
		m := h.(map[string]any)
		out[m["name"].(string)] = m
	}
	return out
}

// envOf gives the env of a harness row by key.
func envOf(t *testing.T, row map[string]any) map[string]map[string]any {
	t.Helper()
	env := map[string]map[string]any{}
	list, _ := row["env"].([]any)
	for _, e := range list {
		m := e.(map[string]any)
		env[m["key"].(string)] = m
	}
	return env
}

// zaiConfigTOML is the machine setup of codex for the ZAI service. %s is the
// folder of the model catalog.
const zaiConfigTOML = "model_provider = \"ZAI\"\nmodel = \"glm-5.4\"\nmodel_catalog_json = \"%s/models.json\"\n\n" +
	"[model_providers.ZAI]\nname = \"ZAI\"\nbase_url = \"https://api.z.ai/api/v1\"\nwire_api = \"responses\"\n"

// writeMachineZAI writes the machine setup of codex for the ZAI service into
// a temporary CODEX_HOME: the config, the model catalog, and the key. It
// gives the folder.
func writeMachineZAI(t *testing.T) string {
	t.Helper()
	dir := t.TempDir()
	t.Setenv("CODEX_HOME", dir)
	t.Setenv("OPENAI_API_KEY", "")
	for name, body := range map[string]string{
		"config.toml": fmt.Sprintf(zaiConfigTOML, dir),
		"models.json": `{"models":[{"slug":"glm-5.4","display_name":"GLM 5.4"}]}`,
		"auth.json":   `{"OPENAI_API_KEY":"zai-test-key"}`,
	} {
		if err := os.WriteFile(filepath.Join(dir, name), []byte(body), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	return dir
}
