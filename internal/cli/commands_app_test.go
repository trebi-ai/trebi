package cli

import (
	"encoding/json"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"github.com/trebi-ai/trebi/internal/apps"
)

// fakeAppUV is a stand-in for uv for `trebi app check`. The command looks
// for uv in the bin folder of toolbed first, so the fake lives in the bin
// folder of a toolbed home of the test. Each call adds its folder and its
// arguments to the file calls. The file tests/FAKE_FAIL of the bundle names
// the step that fails.
const fakeAppUV = `#!/bin/sh
d="$(dirname "$0")"
echo "$PWD|$*" >> "$d/../calls"
case "$*" in
"lock --check") step=lock ;;
"sync --frozen") step=sync ;;
"run --frozen ruff format --check") step=format ;;
"run --frozen ruff check") step=lint ;;
"run --frozen ty check") step=types ;;
"run --frozen pytest -q") step=tests ;;
*) step="" ;;
esac
if [ -n "$step" ] && [ "$(cat tests/FAKE_FAIL 2>/dev/null)" = "$step" ]; then
	echo "fake uv: $step failed on purpose" >&2
	exit 1
fi
exit 0
`

// appCheckManifest is the description of an app with a tool and no service.
const appCheckManifest = `{"schema":"trebi-app/1","kind":"app","title":"Shop",
  "description":"A shopping list with its own tool","entry":"web/index.html",
  "runtime":{"uv":{"python":"3.12"}},
  "tools":[{"name":"shop","script":"shop","description":"Keep a shopping list"}],
  "access":"local","skill":"skill/"}`

// appCheckArgv is the call of uv of each command step, in the order of the check.
var appCheckArgv = []string{
	"lock --check",
	"sync --frozen",
	"run --frozen ruff format --check",
	"run --frozen ruff check",
	"run --frozen ty check",
	"run --frozen pytest -q",
}

func TestAppCheckCommand(t *testing.T) {
	dir, calls := writeAppCheckBundle(t)
	exit := captureExit(t) // a failing check exits 1; the capture keeps the test alive

	// The daemon is down. The command runs offline, and each step passes.
	out, err := runCLI(t, nil, "app", "check", dir)
	if err != nil {
		t.Fatalf("app check with no daemon: %v\n%s", err, out)
	}
	for _, want := range []string{"STEP", "STATUS", "bundle", "lock", "sync", "format", "lint", "types", "tests", "health", "skip"} {
		if !strings.Contains(out, want) {
			t.Errorf("no %q in\n%s", want, out)
		}
	}
	if strings.Count(out, "pass") != 7 || strings.Contains(out, "fail") {
		t.Errorf("want 7 steps that pass and none that fails:\n%s", out)
	}
	assertAppCheckCalls(t, calls, dir, appCheckArgv)

	// A step that fails gives exit code 1, and the command shows its output.
	if err := os.WriteFile(filepath.Join(dir, "tests", "FAKE_FAIL"), []byte("lint\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	out, err = runCLI(t, nil, "app", "check", dir)
	if *exit != 1 {
		t.Fatalf("a step that fails: exit code %d, want 1\n%v\n%s", *exit, err, out)
	}
	for _, want := range []string{"fail", "$ uv run --frozen ruff check", "fake uv: lint failed on purpose"} {
		if !strings.Contains(out, want) {
			t.Errorf("no %q in\n%s", want, out)
		}
	}
	if strings.Contains(out, "types") {
		t.Errorf("a step after the failure ran:\n%s", out)
	}
	assertAppCheckCalls(t, calls, dir, appCheckArgv[:4])
	if err := os.Remove(filepath.Join(dir, "tests", "FAKE_FAIL")); err != nil {
		t.Fatal(err)
	}
	*exit = -1

	// --json prints the report.
	out, err = runCLI(t, nil, "app", "check", dir, "--json")
	var report apps.CheckReport
	if err != nil || json.Unmarshal([]byte(out), &report) != nil || !report.Passed || len(report.Steps) != 8 || report.Steps[1].Command != "uv lock --check" {
		t.Fatalf("app check --json: %v\n%s", err, out)
	}

	// With no --name, the bundle step uses the name of the folder: the skill of the app must name it.
	skillPath := filepath.Join(dir, "skill", "SKILL.md")
	skill, err := os.ReadFile(skillPath)
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(skillPath, []byte(strings.Replace(string(skill), "name: shop", "name: notes", 1)), 0o644); err != nil {
		t.Fatal(err)
	}
	out, err = runCLI(t, nil, "app", "check", dir)
	if err == nil || *exit != 1 || !strings.Contains(out, `skill/SKILL.md: its front matter names "notes", but the app is "shop"`) {
		t.Fatalf("a skill that names another app: %v, exit code %d\n%s", err, *exit, out)
	}
	if out, err = runCLI(t, nil, "app", "check", dir, "--name", "notes"); err != nil {
		t.Fatalf("app check with the name of the skill: %v\n%s", err, out)
	}
	if err := os.WriteFile(skillPath, skill, 0o644); err != nil {
		t.Fatal(err)
	}
	*exit = -1

	// The folder is the current folder when the argument is missing.
	t.Chdir(dir)
	if out, err = runCLI(t, nil, "app", "check"); err != nil {
		t.Fatalf("app check of the current folder: %v\n%s", err, out)
	}

	// Errors before a step: no app description, a bad description, and no uv.
	empty := t.TempDir()
	if out, err = runCLI(t, nil, "app", "check", empty); err == nil || !strings.Contains(err.Error(), "is not an app bundle") {
		t.Fatalf("a folder with no app description: %v\n%s", err, out)
	}
	if err := os.WriteFile(filepath.Join(empty, "trebi.json"), []byte(`{"schema":"trebi-app/1","kind":"app"}`), 0o644); err != nil {
		t.Fatal(err)
	}
	if out, err = runCLI(t, nil, "app", "check", empty); err == nil || !strings.Contains(err.Error(), "is not valid:") || !strings.Contains(err.Error(), "manifest.title: is required") {
		t.Fatalf("a bad app description: %v\n%s", err, out)
	}
	// The rules of a save hold here too: a tool needs pyproject.toml and uv.lock.
	if err := os.WriteFile(filepath.Join(empty, "trebi.json"), []byte(`{"schema":"trebi-app/1","kind":"app","title":"Shop","entry":"web/index.html","runtime":{"uv":{"python":"3.12"}},"tools":[{"name":"shop","script":"shop","description":"Shop"}]}`), 0o644); err != nil {
		t.Fatal(err)
	}
	if out, err = runCLI(t, nil, "app", "check", empty); err == nil || !strings.Contains(err.Error(), "is not valid:") || !strings.Contains(err.Error(), "uv.lock") {
		t.Fatalf("a bundle with a tool and no lock file: %v\n%s", err, out)
	}
	t.Setenv("TOOLBED_HOME", t.TempDir())
	t.Setenv("PATH", "")
	if out, err = runCLI(t, nil, "app", "check", dir); err == nil || !strings.Contains(err.Error(), "uv is not on this machine") {
		t.Fatalf("a machine with no uv: %v\n%s", err, out)
	}
	if out, err = runCLI(t, nil, "app", "check", dir, "and-another"); err == nil || !strings.Contains(err.Error(), "usage: trebi app check") {
		t.Fatalf("two folders: %v\n%s", err, out)
	}
}

// writeAppCheckBundle writes a bundle that passes the check to a folder named shop. The fake uv is in the bin folder of the toolbed home of the test. It gives the folder of the bundle and the file of the calls of the fake.
func writeAppCheckBundle(t *testing.T) (dir, calls string) {
	t.Helper()
	toolbed := t.TempDir()
	if err := os.MkdirAll(filepath.Join(toolbed, "bin"), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(toolbed, "bin", "uv"), []byte(fakeAppUV), 0o755); err != nil { //nolint:gosec // the fake must run
		t.Fatal(err)
	}
	t.Setenv("TOOLBED_HOME", toolbed)
	dir = filepath.Join(t.TempDir(), "shop")
	for p, body := range map[string]string{
		"trebi.json":         appCheckManifest,
		"web/index.html":     "<!doctype html><title>Shop</title><h1>Shop</h1>",
		"pyproject.toml":     "[project]\nname = \"shop\"\nversion = \"0.1.0\"\nrequires-python = \">=3.12\"\ndependencies = []\n\n[project.scripts]\nshop = \"shop.cli:main\"\n",
		"uv.lock":            "version = 1\nrequire-python = \">=3.12\"\n",
		"skill/SKILL.md":     "---\nname: shop\ndescription: Keep a shopping list.\n---\n\nUse the shop tool.\n",
		"tests/test_shop.py": "def test_shop():\n    assert True\n",
	} {
		dst := filepath.Join(dir, filepath.FromSlash(p))
		if err := os.MkdirAll(filepath.Dir(dst), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(dst, []byte(body), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	return dir, filepath.Join(toolbed, "calls")
}

// assertAppCheckCalls fails when the calls of the fake uv are not want, each in the folder of the bundle.
func assertAppCheckCalls(t *testing.T, callsFile, dir string, want []string) {
	t.Helper()
	raw, err := os.ReadFile(callsFile)
	if err != nil {
		t.Fatal(err)
	}
	real, err := filepath.EvalSymlinks(dir) // the shell gives the physical folder
	if err != nil {
		t.Fatal(err)
	}
	var got []string
	for _, line := range strings.Split(strings.TrimSpace(string(raw)), "\n") {
		folder, args, _ := strings.Cut(line, "|")
		if folder != real {
			t.Errorf("uv ran in %s, want %s", folder, real)
		}
		got = append(got, args)
	}
	// The file holds the calls of each run of the command; the last ones are of the last run.
	if got = got[max(0, len(got)-len(want)):]; !slices.Equal(got, want) {
		t.Errorf("the calls of uv are %v, want %v", got, want)
	}
}
