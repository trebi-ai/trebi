package cli

import (
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
)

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
