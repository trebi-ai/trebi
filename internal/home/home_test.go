package home

import (
	"os"
	"path/filepath"
	"slices"
	"testing"
)

func TestBasePrecedence(t *testing.T) {
	t.Cleanup(func() { SetBase("") })

	// No SetBase, no env → ~/.trebi.
	SetBase("")
	t.Setenv("TREBI_HOME", "")
	h, err := os.UserHomeDir()
	if err != nil {
		t.Skip("no user home dir")
	}
	if got, want := Base(), filepath.Join(h, ".trebi"); got != want {
		t.Fatalf("Base() = %q, want %q", got, want)
	}

	// TREBI_HOME wins over ~/.trebi.
	t.Setenv("TREBI_HOME", "/env/trebi")
	if got := Base(); got != "/env/trebi" {
		t.Fatalf("Base() = %q, want /env/trebi", got)
	}

	// SetBase wins over TREBI_HOME.
	SetBase("/set/trebi")
	if got := Base(); got != "/set/trebi" {
		t.Fatalf("Base() = %q, want /set/trebi", got)
	}
}

func TestEnsureDirsSecretsMode(t *testing.T) {
	t.Parallel()
	SetBase(t.TempDir())
	t.Cleanup(func() { SetBase("") })

	if err := EnsureDirs(); err != nil {
		t.Fatal(err)
	}
	fi, err := os.Stat(SecretsDir())
	if err != nil {
		t.Fatal(err)
	}
	if fi.Mode().Perm() != 0o700 {
		t.Fatalf("secrets dir mode = %o, want 0700", fi.Mode().Perm())
	}

	// EnsureDirs fixes a wrong existing mode.
	if err := os.Chmod(SecretsDir(), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := EnsureDirs(); err != nil {
		t.Fatal(err)
	}
	fi, err = os.Stat(SecretsDir())
	if err != nil {
		t.Fatal(err)
	}
	if fi.Mode().Perm() != 0o700 {
		t.Fatalf("secrets dir mode after fix = %o, want 0700", fi.Mode().Perm())
	}
}

func TestMoveHarnessDirs(t *testing.T) {
	base := t.TempDir()
	SetBase(base)
	t.Cleanup(func() { SetBase("") })
	write := func(path string) {
		t.Helper()
		if err := os.MkdirAll(filepath.Dir(path), 0o700); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(path, []byte("x"), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	write(filepath.Join(base, "harness", "claude", ".credentials.json"))
	write(filepath.Join(base, "harness", "codex", "auth.json"))
	write(filepath.Join(HarnessDir("codex"), "auth.json"))
	moved, err := MoveHarnessDirs()
	if err != nil || !slices.Equal(moved, []string{"claude"}) {
		t.Fatalf("moved %v, %v", moved, err)
	}
	if _, err := os.Stat(filepath.Join(HarnessDir("claude"), ".credentials.json")); err != nil {
		t.Fatalf("claude not moved: %v", err)
	}
	if _, err := os.Stat(filepath.Join(base, "harness", "codex", "auth.json")); err != nil {
		t.Fatalf("a home that is there already must keep the old one: %v", err)
	}
	if moved, err := MoveHarnessDirs(); err != nil || len(moved) != 0 {
		t.Fatalf("second move: %v, %v", moved, err)
	}
}

func TestToolbedDir(t *testing.T) {
	t.Cleanup(func() { SetBase("") })
	h, err := os.UserHomeDir()
	if err != nil {
		t.Skip("no user home dir")
	}

	// TOOLBED_HOME wins.
	SetBase("/set/trebi")
	t.Setenv("TOOLBED_HOME", "/env/toolbed")
	t.Setenv("AGENT_TOOLBED_HOME", "/old/toolbed")
	if got := ToolbedDir(); got != "/env/toolbed" {
		t.Fatalf("ToolbedDir() = %q, want /env/toolbed", got)
	}

	// A home that is not ~/.trebi keeps the toolbed under it.
	t.Setenv("TOOLBED_HOME", "")
	if got, want := ToolbedDir(), filepath.Join("/set/trebi", "toolbed"); got != want {
		t.Fatalf("ToolbedDir() = %q, want %q", got, want)
	}

	// The default home shares ~/.toolbed with the standalone binary.
	SetBase(filepath.Join(h, ".trebi"))
	if got, want := ToolbedDir(), filepath.Join(h, ".toolbed"); got != want {
		t.Fatalf("ToolbedDir() = %q, want %q", got, want)
	}
}

func TestEnsureDirsSelfBin(t *testing.T) {
	SetBase(t.TempDir())
	t.Cleanup(func() { SetBase("") })
	if err := EnsureDirs(); err != nil {
		t.Fatal(err)
	}
	if fi, err := os.Stat(SelfBinDir()); err != nil || !fi.IsDir() {
		t.Fatalf("self bin dir: %v", err)
	}
}

func TestTemplatesDirUnderBase(t *testing.T) {
	SetBase(t.TempDir())
	t.Cleanup(func() { SetBase("") })
	if got, want := TemplatesDir(), filepath.Join(Base(), "templates"); got != want {
		t.Fatalf("TemplatesDir() = %q, want %q", got, want)
	}
}

func TestTemplatePackageDirsUnderBase(t *testing.T) {
	SetBase(t.TempDir())
	t.Cleanup(func() { SetBase("") })
	pkgs := filepath.Join(Base(), "packages", "templates")
	for got, want := range map[string]string{
		TemplatePackagesDir():                 pkgs,
		TemplatePackageDir("weekly", "1.0.0"): filepath.Join(pkgs, "weekly", "1.0.0"),
		TemplateStagingRoot():                 filepath.Join(pkgs, ".staging"),
		TemplateStagingDir("chk_a"):           filepath.Join(pkgs, ".staging", "chk_a"),
	} {
		if got != want {
			t.Fatalf("got %q, want %q", got, want)
		}
	}
}

// TestAppPaths proves that each folder of an app and of uv is under the Trebi home.
func TestAppPaths(t *testing.T) {
	SetBase(t.TempDir())
	t.Cleanup(func() { SetBase("") })
	for got, want := range map[string]string{
		AppsDir():                 filepath.Join(Base(), "apps"),
		AppDir("art_1"):           filepath.Join(Base(), "apps", "art_1"),
		AppDataDir("art_1"):       filepath.Join(Base(), "apps", "art_1", "data"),
		AppVersionDir("art_1", 3): filepath.Join(Base(), "apps", "art_1", "v3"),
		AppTrashDir("art_1"):      filepath.Join(Base(), "apps", "art_1", ".trash"),
		AppStagingRoot():          filepath.Join(Base(), "apps", ".staging"),
		AppStagingDir("01ABC"):    filepath.Join(Base(), "apps", ".staging", "01ABC"),
		UVCacheDir():              filepath.Join(Base(), "uv", "cache"),
		UVPythonDir():             filepath.Join(Base(), "uv", "python"),
		DenoDir():                 filepath.Join(Base(), "deno"),
		BunDir():                  filepath.Join(Base(), "bun"),
		AppsCacheDir():            filepath.Join(Base(), "uv", "tools"),
		AppTmpDir("art_1"):        filepath.Join(Base(), "apps", "art_1", "tmp"),
		AppLogPath("art_1"):       filepath.Join(Base(), "apps", "art_1", "logs", "service.jsonl"),
		AppProcessPath("art_1"):   filepath.Join(Base(), "apps", "art_1", "process.json"),
	} {
		if got != want {
			t.Errorf("got %q, want %q", got, want)
		}
	}
}
