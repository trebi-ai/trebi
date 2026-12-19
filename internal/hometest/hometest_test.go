package hometest

import (
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	mcpauth "github.com/trebi-ai/agent-toolbed/mcpauth"
	"github.com/trebi-ai/trebi/internal/home"
)

func TestMain(m *testing.M) { Main(m) }

func TestIsolated(t *testing.T) {
	real := realBase()
	if err := guard(real); err != nil {
		t.Fatal(err)
	}
	if h, _ := os.UserHomeDir(); filepath.Join(h, ".trebi") == real {
		t.Fatalf("HOME is the real user home %s", h)
	}
	for _, name := range vendorBins() {
		out, err := exec.Command(name, "--version").CombinedOutput()
		if err == nil || !strings.Contains(string(out), "hometest") {
			t.Errorf("%s ran: %v %s", name, err, out)
		}
	}
	if !slices.Contains(vendorBins(), "opencode2") || !slices.Contains(vendorBins(), "cursor-agent") {
		t.Fatalf("vendorBins misses a harness: %v", vendorBins())
	}
}

func TestGuardRejectsRealHome(t *testing.T) {
	real := realBase()
	t.Cleanup(func() { home.SetBase(os.Getenv("TREBI_HOME")) })
	for _, dir := range []string{real, filepath.Join(real, "visor")} {
		home.SetBase(dir)
		if guard(real) == nil {
			t.Fatalf("guard accepts %s", dir)
		}
	}
}

func TestDirIsTempDir(t *testing.T) {
	d := Dir()
	if d == "" {
		t.Fatal("Dir is empty in an isolated run")
	}
	rel, err := filepath.Rel(os.TempDir(), d)
	if err != nil || strings.HasPrefix(rel, "..") {
		t.Fatalf("Dir %s is not under %s", d, os.TempDir())
	}
	if _, err := os.Stat(filepath.Join(d, "bin")); err != nil {
		t.Fatalf("Dir is not the isolation dir: %v", err)
	}
}

func TestStoreUsesFileInTests(t *testing.T) {
	st, err := mcpauth.OpenStore(t.TempDir(), mcpauth.StoreOptions{Path: os.Getenv("PATH")})
	if err != nil {
		t.Fatal(err)
	}
	if got := st.Backend(); got != mcpauth.BackendFile {
		t.Fatalf("store backend = %q, want %q", got, mcpauth.BackendFile)
	}
}

func TestVendorBinsHasToolbed(t *testing.T) {
	for _, name := range []string{"brew", "mise", "toolbed"} {
		if !slices.Contains(vendorBins(), name) {
			t.Errorf("vendorBins misses %s: %v", name, vendorBins())
		}
	}
	if os.Getenv("TOOLBED_HOME") != "" || os.Getenv("TOOLBED_READ_ONLY") != "" {
		t.Fatal("TOOLBED_HOME or TOOLBED_READ_ONLY is set in an isolated run")
	}
	if got, err := filepath.Rel(os.TempDir(), home.ToolbedDir()); err != nil || strings.HasPrefix(got, "..") {
		t.Fatalf("ToolbedDir %s is not under %s", home.ToolbedDir(), os.TempDir())
	}
}

// TestVendorBinsHasTailscale proves that a test cannot change the rules of
// the real private network.
func TestVendorBinsHasTailscale(t *testing.T) {
	if !slices.Contains(vendorBins(), "tailscale") {
		t.Fatalf("vendorBins misses tailscale: %v", vendorBins())
	}
	out, err := exec.Command("tailscale", "serve", "status").CombinedOutput()
	if err == nil || !strings.Contains(string(out), "hometest") {
		t.Errorf("tailscale ran: %v %s", err, out)
	}
}

// TestVendorBinsHasUV proves that a test cannot start the real uv.
func TestVendorBinsHasUV(t *testing.T) {
	if !slices.Contains(vendorBins(), "uv") {
		t.Fatalf("vendorBins misses uv: %v", vendorBins())
	}
	out, err := exec.Command("uv", "--version").CombinedOutput()
	if err == nil || !strings.Contains(string(out), "hometest") {
		t.Errorf("uv ran: %v %s", err, out)
	}
}
