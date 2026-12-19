package cli

import (
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"reflect"
	"strings"
	"testing"
)

// machineServiceJSON is the reply of the machine-service route for codex.
const machineServiceJSON = `{"harness":"codex","service":{"id":"ZAI","label":"ZAI","address":"https://api.z.ai/api/v1","model":"glm-5.4","speaks":"responses","key":true}}`

// TestHarnessAddService covers the service flags of harness add and the
// machine-service read. The key from stdin goes into the env as a secret and
// never into the service, the output, or an error.
func TestHarnessAddService(t *testing.T) {
	var method, path string
	var body map[string]any
	calls := 0
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		b, _ := io.ReadAll(r.Body)
		method, path, body = r.Method, r.URL.Path, nil
		calls++
		_ = json.Unmarshal(b, &body)
		switch path {
		case "/v1/harnesses/codex/machine-service":
			_, _ = io.WriteString(w, machineServiceJSON)
		case "/v1/harnesses/pi/machine-service":
			_, _ = io.WriteString(w, `{"harness":"pi","service":null}`)
		case "/v1/harnesses/claude/machine-service":
			w.WriteHeader(http.StatusUnprocessableEntity)
			_, _ = io.WriteString(w, `{"error":{"code":"precondition_failed","message":"not supported: only codex names a service in its machine setup"}}`)
		default:
			w.WriteHeader(http.StatusCreated)
			_, _ = io.WriteString(w, `{"name":"codex-zai","enabled":true}`)
		}
	}))
	t.Cleanup(srv.Close)
	client := &APIClient{base: srv.URL, httpClient: srv.Client()}

	const addr = "https://api.z.ai/api/v1"
	out, err := runCLIWithInput(t, client, "svc-key-123\n", "harness", "add", "codex-zai", "--base", "codex",
		"--service-address", addr, "--service-model", "glm-5.4", "--service-label", "Z.ai",
		"--service-speaks", "responses", "--service-key-stdin")
	if err != nil || !strings.Contains(out, "codex-zai added (based on codex)") {
		t.Fatalf("add: %v\n%s", err, out)
	}
	if method != "POST" || path != "/v1/harnesses" || body["base"] != "codex" {
		t.Fatalf("%s %s %v", method, path, body)
	}
	svc, _ := body["service"].(map[string]any)
	if svc["address"] != addr || svc["model"] != "glm-5.4" || svc["label"] != "Z.ai" || svc["speaks"] != "responses" {
		t.Fatalf("service: %v", body["service"])
	}
	if _, has := svc["key"]; has {
		t.Fatalf("the key must not be in the service: %v", svc)
	}
	wantKey := func(env any, key string) {
		t.Helper()
		changes, _ := env.(map[string]any)
		change, _ := changes[key].(map[string]any)
		if len(changes) != 1 || change["value"] != "svc-key-123" || change["secret"] != true {
			t.Fatalf("env must hold only the secret %s: %v", key, env)
		}
	}
	wantKey(body["env"], "CODEX_SERVICE_KEY")
	if strings.Contains(out, "svc-key-123") {
		t.Fatalf("the output shows the key: %s", out)
	}

	// The key env follows the base of the variant.
	if _, err := runCLIWithInput(t, client, "svc-key-123\n", "harness", "add", "oc-x", "--base", "opencode",
		"--service-address", addr, "--service-model", "glm-5.4", "--service-key-stdin"); err != nil {
		t.Fatal(err)
	}
	wantKey(body["env"], "OPENCODE_SERVICE_KEY")
	if _, err := runCLIWithInput(t, client, "svc-key-123\n", "harness", "add", "omp-x", "--base", "omp",
		"--service-address", addr, "--service-model", "glm-5.4", "--service-key-stdin"); err != nil {
		t.Fatal(err)
	}
	wantKey(body["env"], "OMP_SERVICE_KEY")

	// With no key flag, the body has the service and no env.
	if _, err := runCLI(t, client, "harness", "add", "codex-open", "--base", "codex", "--service-address", addr, "--service-model", "glm-5.4"); err != nil {
		t.Fatal(err)
	}
	svc, _ = body["service"].(map[string]any)
	if _, has := body["env"]; has || len(svc) != 2 || svc["address"] != addr || svc["model"] != "glm-5.4" {
		t.Fatalf("service with no key: %v", body)
	}
	// With no service flag, the body is the one of a plain variant.
	if _, err := runCLI(t, client, "harness", "add", "codex-plain", "--base", "codex", "--label", "Plain"); err != nil {
		t.Fatal(err)
	}
	if _, has := body["service"]; has || body["label"] != "Plain" {
		t.Fatalf("plain variant: %v", body)
	}

	// A key with no model, a base that takes no service, and an empty key
	// fail before the daemon is called.
	for _, tc := range []struct {
		input string
		args  []string
	}{
		{"svc-key-123\n", []string{"harness", "add", "no-model", "--base", "codex", "--service-address", addr, "--service-key-stdin"}},
		{"svc-key-123\n", []string{"harness", "add", "claude-key", "--service-address", addr, "--service-model", "m", "--service-key-stdin"}},
		{"\n", []string{"harness", "add", "empty-key", "--base", "codex", "--service-address", addr, "--service-model", "m", "--service-key-stdin"}},
	} {
		before := calls
		_, err := runCLIWithInput(t, client, tc.input, tc.args...)
		if err == nil || calls != before || strings.Contains(err.Error(), "svc-key-123") {
			t.Fatalf("%v: err=%v calls=%d", tc.args, err, calls-before)
		}
	}

	// The read of the machine setup: a table, or the payload as it came.
	out, err = runCLI(t, client, "harness", "machine-service", "codex")
	if err != nil || method != "GET" || path != "/v1/harnesses/codex/machine-service" {
		t.Fatalf("machine-service: %v %s %s", err, method, path)
	}
	for _, want := range []string{"ZAI", "https://api.z.ai/api/v1", "glm-5.4", "responses", "yes"} {
		if !strings.Contains(out, want) {
			t.Errorf("output lacks %q:\n%s", want, out)
		}
	}
	out, err = runCLI(t, client, "harness", "machine-service", "codex", "--json")
	var got, want map[string]any
	if err != nil || json.Unmarshal([]byte(out), &got) != nil || json.Unmarshal([]byte(machineServiceJSON), &want) != nil {
		t.Fatalf("--json: %v\n%s", err, out)
	}
	if !reflect.DeepEqual(got, want) {
		t.Fatalf("--json changed the payload:\n%s", out)
	}
	if out, err = runCLI(t, client, "harness", "machine-service", "pi"); err != nil || !strings.Contains(out, "pi: its machine setup names no service") {
		t.Fatalf("no service: %v\n%s", err, out)
	}
	if _, err := runCLI(t, client, "harness", "machine-service", "claude"); err == nil || !strings.Contains(err.Error(), "only codex names a service") {
		t.Fatalf("another base: %v", err)
	}
	if _, err := runCLI(t, client, "harness", "machine-service"); err == nil {
		t.Fatal("a name is required")
	}
}

func TestHarnessUsageRefreshHarnessFlag(t *testing.T) {
	var method, path, body string
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		b, _ := io.ReadAll(r.Body)
		method, path, body = r.Method, r.URL.Path, strings.TrimSpace(string(b))
		_, _ = io.WriteString(w, `{"harnesses":[{"harness":"claude","plan":"max","windows":[`+
			`{"key":"five_hour","used_percent":0,"below_percent":90,"observed_at":"2026-12-04T09:00:00Z"},`+
			`{"key":"weekly","used_percent":42,"below_percent":0,"observed_at":"2026-12-04T09:00:00Z"}]}],`+
			`"refresh_errors":{"codex":"child died"},"resumed":["claude"]}`)
	}))
	t.Cleanup(srv.Close)
	client := &APIClient{base: srv.URL, httpClient: srv.Client()}
	out, err := runCLI(t, client, "harness", "usage", "--refresh", "--harness", "claude")
	if err != nil || method != "POST" || path != "/v1/harnesses/usage/refresh" || body != `{"harness":"claude"}` {
		t.Fatalf("named refresh: %v %s %s %q", err, method, path, body)
	}
	for _, want := range []string{"refresh failed for codex: child died", "resumed: claude", "<90%", "42%"} {
		if !strings.Contains(out, want) {
			t.Errorf("output lacks %q:\n%s", want, out)
		}
	}
	if _, err = runCLI(t, client, "harness", "usage", "--refresh"); err != nil || body != "" {
		t.Fatalf("refresh all: %v %q", err, body)
	}
	if _, err = runCLI(t, client, "harness", "usage"); err != nil || method != "GET" {
		t.Fatalf("plain read: %v %s", err, method)
	}
}
