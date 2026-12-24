package platform

import (
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strconv"
	"strings"
	"testing"

	"github.com/trebi-ai/trebi/internal/home"
)

// fileLimitEnv names the mode of TestHelperFileLimit: plain, or raise.
const fileLimitEnv = "TREBI_TEST_FILE_LIMIT"

func TestRenderPlist_AbsoluteProgramArguments(t *testing.T) {
	t.Parallel()
	// Under the tray, launchd neither starts nor restarts the daemon.
	def := DaemonAgent(true)
	def.LogPath = "/tmp/trebid.log"
	def.BundleID = "ai.trebi.app"
	bin := "/Users/me/Applications/Trebi.app/Contents/MacOS/trebi"
	got := def.Render(bin, "/usr/bin:/bin", "/Users/me")

	mustContain(t, got, "<string>ai.trebi.daemon</string>")
	mustContain(t, got, "<string>/Users/me/Applications/Trebi.app/Contents/MacOS/trebi</string>")
	mustContain(t, got, "<string>service</string>")
	mustContain(t, got, "<string>daemon</string>")
	mustContain(t, got, "<string>/Users/me</string>")
	mustContain(t, got, "<string>/tmp/trebid.log</string>")
	mustContain(t, got, "<key>RunAtLoad</key>\n    <false/>")
	mustContain(t, got, "<key>AssociatedBundleIdentifiers</key>\n    <array>\n        <string>ai.trebi.app</string>")
	if strings.Contains(got, "KeepAlive") {
		t.Fatalf("daemon under the tray must have no KeepAlive:\n%s", got)
	}
	if strings.Contains(got, "--listen") {
		t.Fatalf("install must not hardcode --listen; bind comes from api.host/api.port:\n%s", got)
	}

	// Absolute path must appear before subcommands.
	idxBin := strings.Index(got, bin)
	idxSvc := strings.Index(got, "<string>service</string>")
	if idxBin < 0 || idxSvc < 0 || idxBin > idxSvc {
		t.Fatalf("absolute bin must precede service args\n%s", got)
	}

	headless := DaemonAgent(false)
	gotH := headless.Render(bin, "/usr/bin:/bin", "/Users/me")
	mustContain(t, gotH, "<key>RunAtLoad</key>\n    <true/>")
	mustContain(t, gotH, "<key>KeepAlive</key>\n    <true/>")
	if strings.Contains(gotH, "AssociatedBundleIdentifiers") {
		t.Fatalf("no bundle id, no association:\n%s", gotH)
	}

	tray := TrayAgent()
	gotT := tray.Render(bin, "", "/Users/me")
	mustContain(t, gotT, "<string>ai.trebi.tray</string>")
	mustContain(t, gotT, "<string>tray</string>")
	mustContain(t, gotT, "<key>RunAtLoad</key>\n    <true/>")
	mustContain(t, gotT, "<key>SuccessfulExit</key>\n        <false/>")
	mustContain(t, gotT, "<key>LimitLoadToSessionType</key>\n    <string>Aqua</string>")
}

func TestRenderPlist_XMLEscapeAndKeepAliveOnFailure(t *testing.T) {
	t.Parallel()
	def := PlistDef{
		Label:     "ai.trebi.daemon",
		FileName:  DaemonPlistName,
		Args:      []string{"service", "daemon"},
		KeepAlive: false,
		LogPath:   "/tmp/a&b<c>.log",
	}
	got := def.Render("/opt/bin/trebi", "a&b:/bin", "/Users/a&b")
	mustContain(t, got, "<string>a&amp;b:/bin</string>")
	mustContain(t, got, "<string>/Users/a&amp;b</string>")
	mustContain(t, got, "<string>/tmp/a&amp;b&lt;c&gt;.log</string>")
	mustContain(t, got, "<key>SuccessfulExit</key>")
}

func TestResolveDaemonBinary_OverrideBeatsEnv(t *testing.T) {
	dir := t.TempDir()
	envBin := filepath.Join(dir, "env-trebi")
	optBin := filepath.Join(dir, "opt-trebi")
	for _, p := range []string{envBin, optBin} {
		if err := os.WriteFile(p, []byte("#!/bin/sh\n"), 0o755); err != nil {
			t.Fatal(err)
		}
	}
	t.Setenv("TREBI_BIN", envBin)
	got, err := ResolveDaemonBinary(optBin)
	if err != nil {
		t.Fatal(err)
	}
	if filepath.Base(got) != "opt-trebi" {
		t.Fatalf("override should win: got %q", got)
	}
}

func TestInstallWritesAbsoluteProgramPath(t *testing.T) {
	if runtime.GOOS != "darwin" {
		t.Skip("install is darwin-only")
	}
	agents := t.TempDir()
	svc := NewService(agents)

	home.SetBase(t.TempDir())
	t.Cleanup(func() { home.SetBase("") })

	binDir := t.TempDir()
	bin := filepath.Join(binDir, "trebi")
	if err := os.WriteFile(bin, []byte("#!/bin/sh\n"), 0o755); err != nil {
		t.Fatal(err)
	}

	if err := svc.Install(InstallOpts{Bin: bin}); err != nil {
		t.Fatal(err)
	}
	path := filepath.Join(agents, DaemonPlistName)
	if _, err := os.Stat(filepath.Join(agents, TrayPlistName)); err != nil {
		t.Fatalf("default install writes the tray agent: %v", err)
	}
	data, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	body := string(data)
	abs, _ := filepath.Abs(bin)
	if resolved, err := filepath.EvalSymlinks(abs); err == nil {
		abs = resolved
	}
	mustContain(t, body, "<string>"+abs+"</string>")
	mustContain(t, body, "<string>service</string>")
	mustContain(t, body, "<string>daemon</string>")
	if strings.Contains(body, "KeepAlive") {
		t.Fatal("default install: the tray restarts the daemon, not launchd")
	}
	mustContain(t, body, home.DaemonLogPath())

	// Uninstall removes the test plist only.
	if err := svc.Uninstall(); err != nil {
		t.Fatal(err)
	}
	for _, name := range []string{DaemonPlistName, TrayPlistName} {
		if _, err := os.Stat(filepath.Join(agents, name)); !os.IsNotExist(err) {
			t.Fatalf("%s should be removed, err=%v", name, err)
		}
	}
}

// TestRaiseFileLimitChildGetsIt starts the helper with the soft limit of 256
// that launchd gives. A child of the helper gets 256 without the call, and the
// raised limit after it.
func TestRaiseFileLimitChildGetsIt(t *testing.T) {
	t.Parallel()
	const lowerLimit = "ulimit -S -n 256"
	if err := exec.Command("/bin/sh", "-c", lowerLimit).Run(); err != nil {
		t.Skipf("/bin/sh cannot set a soft open-file limit of 256: %v", err)
	}
	exe, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	for _, tc := range []struct {
		mode string
		want string
		ok   func(limit string) bool
	}{
		// Go gives a child the old soft limit of its parent.
		{"plain", "256", func(limit string) bool { return limit == "256" }},
		{"raise", "a value over 256", func(limit string) bool {
			n, err := strconv.ParseUint(limit, 10, 64)
			return limit == "unlimited" || (err == nil && n > 256)
		}},
	} {
		t.Run(tc.mode, func(t *testing.T) {
			t.Parallel()
			cmd := exec.Command("/bin/sh", "-c", lowerLimit+` && exec "$0" -test.run=^TestHelperFileLimit$`, exe)
			cmd.Env = append(os.Environ(), fileLimitEnv+"="+tc.mode)
			out, err := cmd.CombinedOutput()
			if err != nil {
				t.Fatalf("helper: %v\n%s", err, out)
			}
			// The helper prints the limit before the test framework prints its result.
			limit, _, _ := strings.Cut(string(out), "\n")
			if !tc.ok(limit) {
				t.Fatalf("a child of the helper gets the soft open-file limit %q, want %s\n%s", limit, tc.want, out)
			}
		})
	}
}

// TestHelperFileLimit is not a test. It is the helper of TestRaiseFileLimitChildGetsIt: it prints the soft open-file limit that a child process of it gets. It skips when the env names no mode.
func TestHelperFileLimit(t *testing.T) {
	switch os.Getenv(fileLimitEnv) {
	case "":
		t.Skip("only TestRaiseFileLimitChildGetsIt starts the helper")
	case "raise":
		lim, err := RaiseFileLimit()
		if err != nil || lim.Cur <= 256 {
			t.Fatalf("RaiseFileLimit() = %+v, %v; want a soft limit over 256", lim, err)
		}
	}
	out, err := exec.Command("/bin/sh", "-c", "ulimit -S -n").Output()
	if err != nil {
		t.Fatal(err)
	}
	fmt.Print(string(out))
}

func mustContain(t *testing.T, got, want string) {
	t.Helper()
	if !strings.Contains(got, want) {
		t.Fatalf("missing %q\nfull:\n%s", want, got)
	}
}

func TestZoneName(t *testing.T) {
	t.Parallel()
	tests := []struct{ name, env, link, etc, want string }{
		{"env", "America/Sao_Paulo", "", "", "America/Sao_Paulo"},
		{"env colon", ":America/Sao_Paulo", "", "", "America/Sao_Paulo"},
		{"macOS link", "", "/var/db/timezone/zoneinfo/Europe/Berlin", "", "Europe/Berlin"},
		{"linux link", "", "/usr/share/zoneinfo/Asia/Tokyo", "", "Asia/Tokyo"},
		{"etc timezone", "", "", "Europe/Lisbon\n", "Europe/Lisbon"},
		{"bogus env", "Bogus/Zone", "", "", ""},
		{"local env", "Local", "", "", ""},
		{"utc env", "UTC", "", "", "UTC"},
		{"link without zoneinfo", "", "/etc/localtime.copy", "", ""},
		{"all empty", "", "", "", ""},
		{"path env", "/usr/share/zoneinfo/Asia/Tokyo", "", "", ""},
		{"bad env falls through", "Bogus/Zone", "/usr/share/zoneinfo/Asia/Tokyo", "", "Asia/Tokyo"},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			if got := zoneName(tc.env, tc.link, tc.etc); got != tc.want {
				t.Errorf("zoneName(%q, %q, %q) = %q, want %q", tc.env, tc.link, tc.etc, got, tc.want)
			}
		})
	}
}

func TestUserPath(t *testing.T) {
	t.Parallel()
	root := t.TempDir()
	write := func(name, body string) {
		t.Helper()
		p := filepath.Join(root, name)
		if err := os.MkdirAll(filepath.Dir(p), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(p, []byte(body), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	write("etc/paths", "/usr/local/bin\n/usr/bin\n")
	write("etc/paths.d/10-a", "/opt/a/bin\n")
	write("etc/paths.d/20-b", "/opt/b/bin\n/usr/bin\n")

	got := userPath(root, "/Users/me", "/x/bin::/usr/bin")
	want := "/x/bin:/usr/bin:/usr/local/bin:/opt/a/bin:/opt/b/bin:/opt/homebrew/bin:/opt/homebrew/sbin:/Users/me/.local/bin:/bin:/usr/sbin:/sbin"
	if got != want {
		t.Errorf("userPath = %q, want %q", got, want)
	}
	if got := userPath(t.TempDir(), "", ""); got != "/opt/homebrew/bin:/opt/homebrew/sbin:/usr/local/bin:/usr/bin:/bin:/usr/sbin:/sbin" {
		t.Errorf("empty input = %q", got)
	}
}

func TestInstallRemovesAppOnly(t *testing.T) {
	if runtime.GOOS != "darwin" {
		t.Skip("install is darwin-only")
	}
	home.SetBase(t.TempDir())
	t.Cleanup(func() { home.SetBase("") })
	bin := filepath.Join(t.TempDir(), "trebi")
	for _, path := range []string{bin, home.AppOnlyPath()} {
		if err := os.WriteFile(path, nil, 0o755); err != nil {
			t.Fatal(err)
		}
	}
	if err := NewService(t.TempDir()).Install(InstallOpts{Bin: bin}); err != nil {
		t.Fatal(err)
	}
	if _, err := os.Stat(home.AppOnlyPath()); !os.IsNotExist(err) {
		t.Fatalf("the marker stays: %v", err)
	}
}
