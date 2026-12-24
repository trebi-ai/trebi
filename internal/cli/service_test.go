package cli

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"log/slog"
	"net"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/trebi-ai/trebi/internal/config"
	"github.com/trebi-ai/trebi/internal/home"
	"github.com/trebi-ai/trebi/internal/platform"
	"github.com/trebi-ai/trebi/internal/waittest"
)

func TestStreamServiceLog_Filters(t *testing.T) {
	t.Parallel()
	in := strings.Join([]string{
		`{"level":"DEBUG","msg":"skip"}`,
		`{"level":"INFO","msg":"keep-me"}`,
		`{"level":"ERROR","msg":"other"}`,
		``,
		`noise without level`,
	}, "\n")
	var buf bytes.Buffer
	streamServiceLog(&buf, strings.NewReader(in), "info", "keep", false)
	got := buf.String()
	if !strings.Contains(got, "keep-me") {
		t.Fatalf("expected keep-me, got %q", got)
	}
	if strings.Contains(got, "skip") || strings.Contains(got, "other") || strings.Contains(got, "noise") {
		t.Fatalf("unexpected lines: %q", got)
	}
}

func TestServiceAutoUpdate(t *testing.T) {
	user := t.TempDir()
	t.Setenv("HOME", user)
	home.SetBase(t.TempDir())
	t.Cleanup(func() { home.SetBase("") })
	run := func(want string, args ...string) {
		t.Helper()
		out, err := runCLI(t, nil, append([]string{"service", "auto-update"}, args...)...)
		if err != nil || out != want {
			t.Fatalf("auto-update %v: %q, %v; want %q", args, out, err, want)
		}
	}
	// No service: the command saves the file.
	run("on\n")
	run("off\n", "off")
	run("off\n")
	run("on\n", "on")
	run("on\n")
	if _, err := runCLI(t, nil, "service", "auto-update", "maybe"); err == nil {
		t.Fatal("bad value accepted")
	}

	// With a service, the daemon of this machine writes the config.
	var got string
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		b, _ := io.ReadAll(r.Body)
		got = r.Method + " " + r.URL.Path + " " + strings.TrimSpace(string(b))
		_, _ = w.Write([]byte("{}"))
	}))
	t.Cleanup(srv.Close)
	agents := filepath.Join(user, "Library", "LaunchAgents")
	if err := os.MkdirAll(agents, 0o755); err != nil {
		t.Fatal(err)
	}
	for path, text := range map[string]string{
		filepath.Join(agents, platform.DaemonPlistName): "",
		home.APIJSONPath(): fmt.Sprintf(`{"url":%q}`, srv.URL),
	} {
		if err := os.WriteFile(path, []byte(text), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	run("off\n", "off")
	if want := `PATCH /v1/config {"set":{"update.auto":"off"}}`; got != want {
		t.Fatalf("request %s, want %s", got, want)
	}
	run("on\n") // the file did not change
}

func TestResolveDaemonBind_FlagAndGuard(t *testing.T) {
	dir := t.TempDir()
	home.SetBase(dir)
	t.Cleanup(func() { home.SetBase("") })

	bind, err := resolveDaemonBind("127.0.0.1:9")
	if err != nil {
		t.Fatal(err)
	}
	if bind.Addr != "127.0.0.1:9" || bind.Scheme != "http" {
		t.Fatalf("%+v", bind)
	}
	if _, err := resolveDaemonBind("0.0.0.0:9"); err == nil {
		t.Fatal("want bind guard on non-loopback without tls/insecure")
	}
}

func TestResolveDaemonBind_KeepsConfig(t *testing.T) {
	dir := t.TempDir()
	home.SetBase(dir)
	t.Cleanup(func() { home.SetBase("") })
	configYAML := "apps:\n  listen: 127.0.0.1:7444\n  network: tailnet\n"
	if err := os.WriteFile(config.ConfigPath(), []byte(configYAML), 0o644); err != nil {
		t.Fatal(err)
	}

	bind, err := resolveDaemonBind("127.0.0.1:9")
	if err != nil {
		t.Fatal(err)
	}
	if bind.Cfg == nil {
		t.Fatal("the bind drops the loaded config")
	}
	if bind.Cfg.Apps.ListenAddr() != "127.0.0.1:7444" || bind.Cfg.Apps.NetworkMode() != config.AppsNetworkTailnet {
		t.Fatalf("apps = %+v", bind.Cfg.Apps)
	}
}

// TestListenerBindFailureKeepsDaemon starts the daemon while another
// listener holds the port of the apps. The daemon logs apps.listen_failed and
// still answers /v1.
func TestListenerBindFailureKeepsDaemon(t *testing.T) {
	dir := t.TempDir()
	home.SetBase(dir)
	t.Cleanup(func() { home.SetBase("") })
	// The visor of a test daemon runs in its process. It never replaces the service of the user.
	t.Setenv("TREBI_VISOR", "embedded")
	busy, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { busy.Close() })
	appsYAML := fmt.Sprintf("apps:\n  listen: %s\n", busy.Addr())
	if err := os.WriteFile(config.ConfigPath(), []byte(appsYAML), 0o644); err != nil {
		t.Fatal(err)
	}
	// The daemon logs to os.Stderr. A file of this test holds that output.
	logs, err := os.CreateTemp(dir, "trebid.log")
	if err != nil {
		t.Fatal(err)
	}
	stderr, logger := os.Stderr, slog.Default()
	os.Stderr = logs
	t.Cleanup(func() {
		os.Stderr = stderr
		slog.SetDefault(logger)
		logs.Close()
		if t.Failed() {
			raw, _ := os.ReadFile(logs.Name())
			t.Logf("the log of the daemon:\n%s", raw)
		}
	})

	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan error, 1)
	go func() { // ends when the daemon stops
		done <- NewApp(Options{}).Run(ctx, []string{"trebi", "service", "daemon", "--listen", "127.0.0.1:0", "--shadow"})
	}()
	t.Cleanup(func() {
		cancel()
		select {
		case <-done:
		case <-time.After(waittest.D(waittest.Default)):
			t.Error("the daemon did not stop")
		}
	})

	var base string
	waittest.Until(t, "api.json of the daemon", func() bool {
		raw, err := os.ReadFile(home.APIJSONPath())
		var doc struct {
			URL string `json:"url"`
		}
		if err != nil || json.Unmarshal(raw, &doc) != nil {
			return false
		}
		base = doc.URL
		return base != ""
	})
	client := &http.Client{Timeout: waittest.D(waittest.Default)}
	res, err := client.Get(base + "/v1/system/health")
	if err != nil {
		t.Fatal(err)
	}
	res.Body.Close()
	if res.StatusCode != http.StatusOK {
		t.Fatalf("the daemon answers /v1/system/health with %d", res.StatusCode)
	}
	waittest.Until(t, "apps.listen_failed in the log of the daemon", func() bool {
		raw, err := os.ReadFile(logs.Name())
		return err == nil && strings.Contains(string(raw), "apps.listen_failed")
	})
}

// TestDaemonAppliesNetwork starts the daemon with apps.network tailnet. A
// stand-in for the program of Tailscale is first on the PATH. After the app
// address binds, the daemon applies the mode: the stand-in gets the command
// that sets the rule for that address. The daemon is not in shadow mode: a
// shadow daemon changes no rule of the node.
func TestDaemonAppliesNetwork(t *testing.T) {
	dir := t.TempDir()
	home.SetBase(dir)
	t.Cleanup(func() { home.SetBase("") })
	// The visor of a test daemon runs in its process. It never replaces the service of the user.
	t.Setenv("TREBI_VISOR", "embedded")

	// The stand-in holds both names of the program, so that no search reaches the real one.
	const script = `#!/bin/sh
d="$(dirname "$0")"
for a in "$@"; do echo "$a" >> "$d/calls"; done
echo "--" >> "$d/calls"
[ -f "$d/out" ] && cat "$d/out"
`
	bin := t.TempDir()
	for _, name := range []string{"tailscale", "Tailscale"} {
		if err := os.WriteFile(filepath.Join(bin, name), []byte(script), 0o755); err != nil { //nolint:gosec // the fake must run
			t.Fatal(err)
		}
	}
	t.Setenv("PATH", bin+string(os.PathListSeparator)+os.Getenv("PATH"))

	free, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	appsAddr := free.Addr().String()
	free.Close()
	// The stand-in answers that the rule is on for the address of the apps.
	rule := `{"Web":{"mini.tail1234.ts.net:443":{"Handlers":{"/apps":{"Proxy":"http://` + appsAddr + `/_tailnet/apps"}}}}}`
	if err := os.WriteFile(filepath.Join(bin, "out"), []byte(rule), 0o644); err != nil {
		t.Fatal(err)
	}
	appsYAML := fmt.Sprintf("apps:\n  listen: %s\n  network: tailnet\n", appsAddr)
	if err := os.WriteFile(config.ConfigPath(), []byte(appsYAML), 0o644); err != nil {
		t.Fatal(err)
	}

	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan error, 1)
	go func() { // ends when the daemon stops
		done <- NewApp(Options{}).Run(ctx, []string{"trebi", "service", "daemon", "--listen", "127.0.0.1:0"})
	}()
	t.Cleanup(func() {
		cancel()
		select {
		case <-done:
		case <-time.After(waittest.D(waittest.Default)):
			t.Error("the daemon did not stop")
		}
	})

	want := "serve\n--bg\n--yes\n--set-path\n/apps\nhttp://" + appsAddr + "/_tailnet/apps\n--\n"
	waittest.Until(t, "the command that sets the rule", func() bool {
		raw, err := os.ReadFile(filepath.Join(bin, "calls"))
		return err == nil && strings.Contains(string(raw), want)
	})
}

func TestCloudLinkByEmail(t *testing.T) {
	var gotMethod, gotPath, gotBody string
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		gotMethod, gotPath = r.Method, r.URL.Path
		b, _ := io.ReadAll(r.Body)
		gotBody = string(b)
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(`{"linked":false,"status":"not_linked","pending":{"request_id":"req1","email":"a@b.co","status":"pending"}}`))
	}))
	t.Cleanup(srv.Close)
	client := &APIClient{base: srv.URL, httpClient: srv.Client()}

	out, err := runCLI(t, client, "cloud", "link", "--email", "a@b.co", "--name", "mini", "--no-wait", "--json")
	if err != nil || gotMethod != "POST" || gotPath != "/v1/cloud/link-request" || !strings.Contains(gotBody, `"email":"a@b.co"`) || !strings.Contains(gotBody, `"name":"mini"`) {
		t.Fatalf("request: %v %s %s %s", err, gotMethod, gotPath, gotBody)
	}
	if !strings.Contains(out, `"request_id": "req1"`) && !strings.Contains(out, `"request_id":"req1"`) {
		t.Fatalf("json output has no request_id: %s", out)
	}
	if _, err := runCLI(t, client, "cloud", "link"); err == nil {
		t.Fatal("link with no --email and no --code must fail")
	}
	if _, err := runCLI(t, client, "cloud", "link", "--email", "a@b.co", "--code", "abcd"); err == nil {
		t.Fatal("link with --email and --code must fail")
	}
}
