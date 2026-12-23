package cli

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"testing"

	atb "github.com/trebi-ai/agent-toolbed"
	"github.com/trebi-ai/trebi-artifacts/chrome"
	"github.com/trebi-ai/trebi/internal/apps"
	"github.com/trebi-ai/trebi/internal/artifacts"
	"github.com/trebi-ai/trebi/internal/request"
	"github.com/urfave/cli/v3"
)

// fakeAppUV is a stand-in for uv for `trebi app check` and `trebi app new`.
// The command looks for uv in the bin folder of toolbed first, so the fake
// lives in the bin folder of a toolbed home of the test. Each call adds its
// folder and its arguments to the file calls. The file tests/FAKE_FAIL of the
// bundle names the step that fails. On `lock --python 3.12`, it writes
// uv.lock, as the scaffold of a new app calls it.
const fakeAppUV = `#!/bin/sh
d="$(dirname "$0")"
echo "$PWD|$*" >> "$d/../calls"
case "$*" in
"lock --check") step=lock ;;
"sync --frozen") step=sync ;;
"run --frozen ruff format --check") step=format ;;
"run --frozen ruff check --extend-select T20") step=lint ;;
"run --frozen ty check") step=types ;;
"run --frozen pytest -q") step=tests ;;
*) step="" ;;
esac
if [ -n "$step" ] && [ "$(cat tests/FAKE_FAIL 2>/dev/null)" = "$step" ]; then
	echo "fake uv: $step failed on purpose" >&2
	exit 1
fi
if [ "$*" = "lock --python 3.12" ]; then echo "version = 1" > uv.lock; fi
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
	"run --frozen ruff check --extend-select T20",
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
	for _, want := range []string{"fail", "$ uv run --frozen ruff check --extend-select T20", "fake uv: lint failed on purpose"} {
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
	if err != nil || json.Unmarshal([]byte(out), &report) != nil || !report.Passed || len(report.Steps) != 9 || report.Steps[1].Command != "uv lock --check" {
		t.Fatalf("app check --json: %v\n%s", err, out)
	}

	// The render step writes the screenshots into --shots, and --no-render skips it.
	shots := t.TempDir()
	opts := Options{Browser: func() (apps.Inspector, error) { return shotInspector{}, nil }}
	out, err = runCLIOptions(t, nil, opts, "", "app", "check", dir, "--shots", shots)
	if err != nil || strings.Count(out, "pass") != 8 || !strings.Contains(out, filepath.Join(shots, "phone.png")) {
		t.Fatalf("app check with a browser: %v\n%s", err, out)
	}
	if raw, err := os.ReadFile(filepath.Join(shots, "phone.png")); err != nil || string(raw) != "png phone" {
		t.Fatalf("the phone shot: %q %v", raw, err)
	}
	if out, err = runCLIOptions(t, nil, opts, "", "app", "check", dir, "--no-render"); err != nil || strings.Count(out, "pass") != 7 || strings.Contains(out, ".png") {
		t.Fatalf("app check --no-render: %v\n%s", err, out)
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
	// The views are checked too.
	if err := os.WriteFile(filepath.Join(empty, "trebi.json"), []byte(`{"schema":"trebi-app/1","kind":"app","title":"Shop","views":[{"name":"Items","type":"list","record":"item"}]}`), 0o644); err != nil {
		t.Fatal(err)
	}
	if out, err = runCLI(t, nil, "app", "check", empty); err == nil || !strings.Contains(err.Error(), "manifest.views[0].record") {
		t.Fatalf("a bad view: %v\n%s", err, out)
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

// shotInspector stands for the browser of the render step: each size gets a shot, and no fault.
type shotInspector struct{}

func (shotInspector) Inspect(_ context.Context, _ string, o chrome.InspectOptions) (chrome.InspectResult, error) {
	res := chrome.InspectResult{Browser: "Fake 1"}
	for _, v := range o.Viewports {
		res.Pages = append(res.Pages, chrome.PageResult{Viewport: v.Name, PNG: []byte("png " + v.Name)})
	}
	return res, nil
}

// TestAppShotsCommand proves that `trebi app shots` writes the screenshots of a version and shows its warnings.
func TestAppShotsCommand(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/v1/apps/art_1/renders/2":
			w.Header().Set("Content-Type", "application/json")
			_, _ = io.WriteString(w, `{"status":"pass","shots":[{"size":"phone","file":"phone.png"}],"warnings":[{"kind":"routes","message":"The check opened 12 of the 15 pages."}]}`)
		case "/v1/apps/art_1/renders/2/phone.png":
			w.Header().Set("Content-Type", "image/png")
			_, _ = io.WriteString(w, "png phone")
		default:
			http.NotFound(w, r)
		}
	}))
	t.Cleanup(srv.Close)
	dir := t.TempDir()
	out, err := runCLI(t, &APIClient{base: srv.URL, httpClient: srv.Client()}, "app", "shots", "art_1", "--version", "2", "--out", dir)
	if err != nil || !strings.Contains(out, "12 of the 15") || !strings.Contains(out, filepath.Join(dir, "phone.png")) {
		t.Fatalf("app shots: %v\n%s", err, out)
	}
	if raw, err := os.ReadFile(filepath.Join(dir, "phone.png")); err != nil || string(raw) != "png phone" {
		t.Fatalf("the phone shot: %q %v", raw, err)
	}
}

// bunBin is the Bun of a test: a shell script.
type bunBin string

func (b bunBin) Exact(context.Context, atb.Exact, bool) (string, error) { return string(b), nil }

// TestAppCheckFix proves that --fix builds the page of a Bun app, and that the check then passes.
func TestAppCheckFix(t *testing.T) {
	bin := filepath.Join(t.TempDir(), "bun")
	const script = `#!/bin/sh
for a in "$@"; do case "$a" in --outfile=*) echo built > "${a#--outfile=}" ;; esac; done
`
	if err := os.WriteFile(bin, []byte(script), 0o755); err != nil { //nolint:gosec // the fake must run
		t.Fatal(err)
	}
	dir := filepath.Join(t.TempDir(), "shop")
	for p, body := range map[string]string{
		"trebi.json":         `{"schema":"trebi-app/1","kind":"app","title":"Shop","entry":"web/index.html","runtime":{"bun":{}},"tools":[{"name":"shop","script":"src/cli.ts","description":"Shop"}]}`,
		"web/index.html":     "<!doctype html><title>Shop</title>",
		"web/src/main.ts":    "export {};\n",
		"web/app.js":         "stale\n",
		"package.json":       "{}",
		"bun.lock":           `{"packages":{}}`,
		"src/cli.ts":         "export {};\n",
		"tests/shop_test.ts": "export {};\n",
		"skill/SKILL.md":     "---\nname: shop\ndescription: Keep a list.\n---\n\nUse the shop tool.\n",
	} {
		dst := filepath.Join(dir, filepath.FromSlash(p))
		if err := os.MkdirAll(filepath.Dir(dst), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(dst, []byte(body), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	exit := captureExit(t)
	opts := Options{ExactTools: bunBin(bin)}
	out, _ := runCLIOptions(t, nil, opts, "", "app", "check", dir)
	if *exit != 1 || !strings.Contains(out, "trebi app check --fix") {
		t.Fatalf("a stale page: exit code %d\n%s", *exit, out)
	}
	*exit = -1
	out, err := runCLIOptions(t, nil, opts, "", "app", "check", dir, "--fix")
	if err != nil || *exit == 1 || !strings.Contains(out, "$ bun fmt --no-script") || strings.Contains(out, "fail") {
		t.Fatalf("app check --fix: %v\n%s", err, out)
	}
}

// TestAppNewRuntime proves `trebi app new`: an app with code has Bun by default, --runtime uv gives the Python files, the daemon is down, the folder is ./<name>, the title comes from the name, the flags change the app, --json lists the files, and each refusal says why.
func TestAppNewRuntime(t *testing.T) {
	_, calls := appUVHome(t)
	// The paths are physical: the command makes its folder absolute, and the shell prints its physical folder.
	parent, err := filepath.EvalSymlinks(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	t.Chdir(parent)
	appFiles := func(service bool) []string {
		files := []string{
			".python-version", "pyproject.toml", "skill/SKILL.md", "src/shop/__init__.py", "src/shop/cli.py",
			"tests/conftest.py", "tests/test_cli.py",
			"trebi-app/pyproject.toml", "trebi-app/src/trebi_app/__init__.py", "trebi-app/src/trebi_app/activity.py",
			"trebi-app/src/trebi_app/database.py", "trebi-app/src/trebi_app/logs.py", "trebi-app/src/trebi_app/notify.py", "trebi-app/src/trebi_app/operations.py", "trebi-app/src/trebi_app/py.typed", "trebi-app/src/trebi_app/records.py",
			"trebi-app/src/trebi_app/settings.py", "trebi-app/src/trebi_app/viewer.py", "trebi.json", "web/icon.svg", "web/index.html",
		}
		if service {
			files = append(files, "api.json", "src/shop/server.py", "tests/test_server.py")
			slices.Sort(files)
		}
		return files
	}
	manifest := func(t *testing.T, dir string) map[string]any {
		t.Helper()
		var m map[string]any
		if err := json.Unmarshal([]byte(appFileText(t, filepath.Join(dir, "trebi.json"))), &m); err != nil {
			t.Fatal(err)
		}
		return m
	}

	// The daemon is down, and the default runtime of the code is Bun.
	bin := filepath.Join(t.TempDir(), "bun")
	if err := os.WriteFile(bin, []byte("#!/bin/sh\n"), 0o755); err != nil { //nolint:gosec // the fake must run
		t.Fatal(err)
	}
	bunOut, err := runCLIOptions(t, nil, Options{ExactTools: bunBin(bin)}, "", "app", "new", "notes", "--level", "code", "--json")
	var bunReply appNewReply
	if err != nil || json.Unmarshal([]byte(bunOut), &bunReply) != nil || bunReply.Runtime != "bun" ||
		!slices.Contains(bunReply.Files, "src/cli.ts") || slices.Contains(bunReply.Files, "pyproject.toml") {
		t.Fatalf("app new with the default runtime: %v\n%s", err, bunOut)
	}

	// --runtime uv: the folder is ./<name>, the title comes from the name, and uv made the lock file.
	out, err := runCLI(t, nil, "app", "new", "shop", "--level", "code", "--runtime", "uv", "--description", "Keep a shopping list")
	if err != nil {
		t.Fatalf("app new with no daemon: %v\n%s", err, out)
	}
	dir := filepath.Join(parent, "shop")
	for _, want := range append(slices.Clone(appFiles(false)), "uv.lock") {
		if _, err := os.Stat(filepath.Join(dir, filepath.FromSlash(want))); err != nil {
			t.Errorf("%s is not in the new app: %v", want, err)
		}
	}
	if m := manifest(t, dir); m["title"] != "Shop" || m["description"] != "Keep a shopping list" || m["service"] != nil {
		t.Fatalf("the app description of a tool app: %v", m)
	}
	for _, want := range []string{"Wrote the app shop in " + dir + ". uv made its lock file there.", "Next steps:", "the save runs the check",
		`trebi artifact put shop --dir ` + dir + ` --mode replace --note "<what changed>"`, "trebi-apps", "  trebi.json\n", "  web/icon.svg\n", "  web/index.html\n"} {
		if !strings.Contains(out, want) {
			t.Errorf("no %q in the output:\n%s", want, out)
		}
	}
	if strings.Contains(out, "trebi app check <dir>") || strings.Contains(out, "trebi app check "+dir) {
		t.Errorf("the next steps tell the assistant to check before the save:\n%s", out)
	}
	// The command names the Python of the app, so uv downloads no other Python.
	if raw, err := os.ReadFile(calls); err != nil || string(raw) != dir+"|lock --python 3.12\n" {
		t.Fatalf("the calls of uv: %q %v, want one lock with the Python in %s", raw, err, dir)
	}

	// --title, --service, and --dir.
	dir = filepath.Join(parent, "with-service")
	out, err = runCLI(t, nil, "app", "new", "shop", "--runtime", "uv", "--service", "--title", "The shop", "--dir", dir)
	if err != nil {
		t.Fatalf("app new with a service: %v\n%s", err, out)
	}
	if m := manifest(t, dir); m["title"] != "The shop" || m["service"] == nil {
		t.Fatalf("the app description of a service app: %v", m)
	}
	for _, want := range appFiles(true) {
		if _, err := os.Stat(filepath.Join(dir, filepath.FromSlash(want))); err != nil {
			t.Errorf("%s is not in the new app with a service: %v", want, err)
		}
	}
	if _, err := os.Stat(filepath.Join(dir, "src", "shop", "server.py")); err != nil {
		t.Fatal(err)
	}

	// --json lists the files.
	dir = filepath.Join(parent, "as-json")
	out, err = runCLI(t, nil, "app", "new", "shop", "--level", "code", "--runtime", "uv", "--json", "--dir", dir)
	var reply appNewReply
	if err != nil || json.Unmarshal([]byte(out), &reply) != nil {
		t.Fatalf("app new --json: %v\n%s", err, out)
	}
	if reply.Name != "shop" || reply.Title != "Shop" || reply.Runtime != "uv" || reply.Level != "code" || reply.Dir != dir || !slices.Equal(reply.Files, appFiles(false)) {
		t.Fatalf("app new --json: %+v", reply)
	}
	// The title of a name with hyphens: each hyphen is a space, and the first letter is a capital.
	if got := appTitle("my-shop"); got != "My shop" {
		t.Errorf("the title of my-shop is %q", got)
	}

	// The refusals: the usage, a bad name, a word of Python, and a folder with a file in it. Each says why.
	for _, tc := range []struct {
		name string
		args []string
		want string
	}{
		{"no name", []string{"app", "new"}, "usage: trebi app new <name>"},
		{"two names", []string{"app", "new", "a", "b"}, "usage: trebi app new <name>"},
		{"a runtime that is gone", []string{"app", "new", "shop", "--level", "code", "--runtime", "deno", "--dir", filepath.Join(parent, "gone")}, "must be bun or uv"},
		{"a name that starts with a digit", []string{"app", "new", "3d", "--dir", filepath.Join(parent, "digit")}, "name: must match"},
		{"a word of Python", []string{"app", "new", "class", "--level", "code", "--runtime", "uv", "--dir", filepath.Join(parent, "word")}, `"class" is a word of Python`},
		{"a folder with a file", []string{"app", "new", "shop", "--level", "code", "--runtime", "uv"}, "the folder is not empty: " + filepath.Join(parent, "shop")},
	} {
		if out, err := runCLI(t, nil, tc.args...); err == nil || !strings.Contains(err.Error(), tc.want) {
			t.Errorf("%s: %v %s, want an error with %q", tc.name, err, out, tc.want)
		}
	}
	for _, gone := range []string{"digit", "gone", "word"} {
		if _, err := os.Stat(filepath.Join(parent, gone)); !errors.Is(err, os.ErrNotExist) {
			t.Errorf("a refused app left a folder %s: %v", gone, err)
		}
	}
	// A machine with no uv writes no file.
	t.Setenv("TOOLBED_HOME", t.TempDir())
	t.Setenv("PATH", "")
	if out, err := runCLI(t, nil, "app", "new", "shop", "--level", "code", "--runtime", "uv", "--dir", filepath.Join(parent, "no-uv")); err == nil || !strings.Contains(err.Error(), "uv is not on this machine") {
		t.Fatalf("a machine with no uv: %v %s", err, out)
	}
	if _, err := os.Stat(filepath.Join(parent, "no-uv")); !errors.Is(err, os.ErrNotExist) {
		t.Errorf("the scaffold wrote files with no uv: %v", err)
	}
}

// TestAppNewLevelFlag proves the levels of `trebi app new`: records is the default and needs no runtime, --service is --level service, and a bad level is refused.
func TestAppNewLevelFlag(t *testing.T) {
	t.Chdir(t.TempDir())
	bin := filepath.Join(t.TempDir(), "bun")
	if err := os.WriteFile(bin, []byte("#!/bin/sh\n"), 0o755); err != nil { //nolint:gosec // the fake must run
		t.Fatal(err)
	}
	run := func(args ...string) (string, error) {
		return runCLIOptions(t, nil, Options{ExactTools: bunBin(bin)}, "", append([]string{"app", "new"}, args...)...)
	}
	for _, tc := range []struct {
		name    string
		args    []string
		level   string
		runtime string
	}{
		{"default", nil, "records", ""},
		{"alias", []string{"--service"}, "service", "bun"},
		{"both", []string{"--service", "--level", "service"}, "service", "bun"},
	} {
		out, err := run(append([]string{tc.name, "--json"}, tc.args...)...)
		var reply appNewReply
		if err != nil || json.Unmarshal([]byte(out), &reply) != nil || reply.Level != tc.level || reply.Runtime != tc.runtime {
			t.Errorf("%s: %v\n%s", tc.name, err, out)
		}
	}
	out, err := run("text")
	if err != nil || !strings.Contains(out, "trebi artifact put text") || !strings.Contains(out, "trebi app records list text item") || strings.Contains(out, "lock file") {
		t.Errorf("the next steps of a records app: %v\n%s", err, out)
	}
	for _, tc := range []struct {
		args []string
		want string
	}{
		{[]string{"a", "--level", "page"}, "level: must be records, code, or service"},
		{[]string{"b", "--service", "--level", "code"}, "give one level"},
		{[]string{"c", "--runtime", "uv"}, "runtime: a records app has no code"},
	} {
		if out, err := run(tc.args...); err == nil || !strings.Contains(err.Error(), tc.want) {
			t.Errorf("%v: %v %s, want an error with %q", tc.args, err, out, tc.want)
		}
	}
}

// appServer is a stand-in for the daemon in the tests of the trebi app commands. It records each request, and answers the view of one app by the route. With a refusal, each request that writes answers 403 with that message. With a refused check, a restore answers 422 with the report of the check. failWith makes the next write answer with that error.
type appServer struct {
	*httptest.Server
	view    apps.View
	network apps.NetworkView
	// launch is the answer of the launch of a tool, and files are the files of each version of the artifact, by path.
	launch   apps.ToolLaunch
	files    map[string]string
	refusing string

	mu           sync.Mutex
	requests     []string // the method and the path with its query, then the body
	checkRefused bool
	fail         *appFailure
}

// appFailure is an error that the stand-in answers to the next request whose path ends with suffix.
type appFailure struct {
	status        int
	code, message string
	suffix        string
}

// refusedCheckReply is the answer of a save whose app check failed, as the daemon writes it.
const refusedCheckReply = `{"error":{"code":"invalid","message":"app check lint failed: F401 unused import","details":{"fields":[{"field":"check.lint","message":"F401 unused import"}],` +
	`"checks":{"passed":false,"steps":[{"step":"lint","status":"fail","command":"uv run --frozen ruff check","exit_code":1,"output":"F401 unused import","took_ms":12}],"took_ms":12}}}}`

// take lists the requests that the stand-in got since its last answer: the method and the path with its query, each with the body.
func (s *appServer) take() [][2]string {
	s.mu.Lock()
	defer s.mu.Unlock()
	out := make([][2]string, 0, len(s.requests)/2)
	for i := 0; i+1 < len(s.requests); i += 2 {
		out = append(out, [2]string{s.requests[i], s.requests[i+1]})
	}
	s.requests = nil
	return out
}

// refuse makes each request that writes answer 403 with the message.
func (s *appServer) refuse(msg string) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.refusing = msg
}

// refuseCheck makes each restore answer 422 with the report of a failed check.
func (s *appServer) refuseCheck() {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.checkRefused = true
}

// failWith makes the next request whose path ends with suffix answer the error of the daemon with this status, code, and message.
func (s *appServer) failWith(status int, code, message, suffix string) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.fail = &appFailure{status: status, code: code, message: message, suffix: suffix}
}

func TestAppCommandNames(t *testing.T) {
	var app *cli.Command
	for _, c := range NewApp(Options{}).Commands {
		if c.Name == "app" {
			app = c
			break
		}
	}
	if app == nil {
		t.Fatal("no app command")
	}
	seen := map[string]bool{}
	for _, c := range app.Commands {
		for _, name := range append([]string{c.Name}, c.Aliases...) {
			if seen[name] {
				t.Fatalf("two app subcommands share the name %q", name)
			}
			seen[name] = true
		}
	}
	for _, name := range []string{"check", "new", "ls", "show", "tool", "agents", "pull", "start", "stop", "restart", "allow", "deny", "logs", "data", "network", "restore", "rename", "activity", "design", "design-options", "records"} {
		if !seen[name] {
			t.Errorf("the app group has no command %q", name)
		}
	}
}

// TestAppLogsCommand proves the request of trebi app logs and of its detail command, and what each prints.
func TestAppLogsCommand(t *testing.T) {
	s := newAppServer(t)
	client := &APIClient{base: s.URL, httpClient: s.Client()}
	for _, tc := range []struct {
		args, request, body, out string
	}{
		{"logs designs", "GET /v1/apps/designs/logs?limit=200", "", "page.error"},
		{"logs designs -n 5 --source page --source trebi --level error --trace tr_1 --thread t1 --since 1h -q boom",
			"GET /v1/apps/designs/logs?level=error&limit=5&q=boom&since=1h&source=page%2Ctrebi&thread=t1&trace=tr_1", "", "tr_01234567"},
		{"logs designs --json", "GET /v1/apps/designs/logs?limit=200", "", `"msg": "boom"`},
		{"logs designs -f", "GET /v1/apps/designs/logs?follow=1&limit=200", "", "page.error  boom"},
		{"logs detail designs", "POST /v1/apps/designs/logs/detail", `{"minutes":30}`, "Detailed logs are on until"},
		{"logs detail designs --off", "POST /v1/apps/designs/logs/detail", `{"minutes":0}`, "Detailed logs are on until"},
	} {
		out, err := runCLI(t, client, append([]string{"app"}, strings.Fields(tc.args)...)...)
		if err != nil || !strings.Contains(out, tc.out) {
			t.Errorf("%s: %v\n%s", tc.args, err, out)
		}
		if got, want := s.take(), [][2]string{{tc.request, tc.body}}; !slices.Equal(got, want) {
			t.Errorf("%s: sent %v, want %v", tc.args, got, want)
		}
	}
}

// TestAppCommandsRequests proves the request of each command of the trebi app group, and what each prints.
func TestAppCommandsRequests(t *testing.T) {
	s := newAppServer(t)
	client := &APIClient{base: s.URL, httpClient: s.Client()}
	// sent runs the command, and proves that the stand-in got the request.
	sent := func(t *testing.T, want [2]string, args ...string) string {
		t.Helper()
		out, err := runCLI(t, client, args...)
		if err != nil {
			t.Fatalf("%v: %v %s", args, err, out)
		}
		if got := s.take(); !slices.Equal(got, [][2]string{want}) {
			t.Fatalf("%v: the stand-in got %v, want %v", args, got, [][2]string{want})
		}
		return out
	}
	// hasText fails when one text is not in the output of a command.
	hasText := func(t *testing.T, out string, want ...string) {
		t.Helper()
		for _, w := range want {
			if !strings.Contains(out, w) {
				t.Errorf("no %q in:\n%s", w, out)
			}
		}
	}

	// The list, with a page, and the view of one app.
	hasText(t, sent(t, [2]string{"GET /v1/apps?cursor=xyz&limit=2&workspace=ws1", ""}, "app", "ls", "--workspace", "ws1", "--limit", "2", "--cursor", "xyz"),
		"NAME", "TITLE", "LEVEL", "STATE", "ADDRESS", "designs", "Designs", "tool", "ready", "Next page: --cursor next")
	var list struct {
		Items      []apps.View `json:"items"`
		NextCursor string      `json:"next_cursor"`
	}
	out := sent(t, [2]string{"GET /v1/apps", ""}, "app", "ls", "--json")
	if json.Unmarshal([]byte(out), &list) != nil || len(list.Items) != 1 || list.NextCursor != "next" {
		t.Fatalf("app ls --json: %s", out)
	}
	hasText(t, sent(t, [2]string{"GET /v1/apps/designs?workspace=ws1", ""}, "app", "show", "designs", "-w", "ws1"),
		"designs  Designs  tool  ready", "id: art_1", "workspace: ws1", "version: 4", "owner: assistant:", "address: ", "tool: designs: Make a design", "skill: skill/", "icon: web/icon.svg")
	var view apps.View
	out = sent(t, [2]string{"GET /v1/apps/art_1", ""}, "app", "show", "art_1", "--json")
	if json.Unmarshal([]byte(out), &view) != nil || view.ID != "art_1" || view.Level != apps.LevelTool {
		t.Fatalf("app show --json: %s", out)
	}
	// The name of the view of the private network reaches no app.
	if out, err := runCLI(t, client, "app", "show", "network"); err == nil || !strings.Contains(err.Error(), "reachable only by the id") {
		t.Fatalf("app show network: %v %s", err, out)
	}
	// The name needs a workspace: with none, the daemon asks for it.
	for _, args := range [][]string{{"app", "show"}, {"app", "start"}, {"app", "restore", "designs"}} {
		if _, err := runCLI(t, client, args...); err == nil || !strings.Contains(err.Error(), "usage: trebi app") {
			t.Errorf("%v: want the usage, got %v", args, err)
		}
	}

	// The three controls.
	for _, verb := range []string{"start", "stop", "restart"} {
		hasText(t, sent(t, [2]string{"POST /v1/apps/designs/" + verb, ""}, "app", verb, "designs"), verb+" designs: ready")
	}
	out = sent(t, [2]string{"POST /v1/apps/designs/stop", ""}, "app", "stop", "designs", "--json")
	if json.Unmarshal([]byte(out), &view) != nil || view.Name != "designs" {
		t.Fatalf("app stop --json: %s", out)
	}

	// The data folder: a folder lists its entries, and a file is written.
	hasText(t, sent(t, [2]string{"GET /v1/apps/designs/data", ""}, "app", "data", "designs"), "PATH", "KIND", "SIZE", "MODIFIED", "app.db", "file", "6")
	var folder struct {
		Items []apps.DataEntry `json:"items"`
	}
	out = sent(t, [2]string{"GET /v1/apps/designs/data?path=designs%2F", ""}, "app", "data", "designs", "designs/", "--json")
	if json.Unmarshal([]byte(out), &folder) != nil || len(folder.Items) != 1 || folder.Items[0].Path != "app.db" || folder.Items[0].Dir || folder.Items[0].SizeBytes != 6 {
		t.Fatalf("app data --json: %s", out)
	}
	file := filepath.Join(t.TempDir(), "a.png")
	sent(t, [2]string{"GET /v1/apps/designs/data?path=designs%2Fa.png", ""}, "app", "data", "designs", "designs/a.png", "--out", file)
	if raw, err := os.ReadFile(file); err != nil || string(raw) != "png-bytes" {
		t.Fatalf("the file of --out: %q %v", raw, err)
	}
	if out = sent(t, [2]string{"GET /v1/apps/designs/data?path=designs%2Fa.png", ""}, "app", "data", "designs", "designs/a.png"); out != "png-bytes" {
		t.Fatalf("app data of a file: %q", out)
	}

	// The private network: with no flag it shows the state. The flags set the mode.
	hasText(t, sent(t, [2]string{"GET /v1/apps/network", ""}, "app", "network"),
		"private network: on (mode tailnet)", "apps on the network: https://mini.tail1234.ts.net/apps/", "apps on this machine: http://127.0.0.1:7435/apps/")
	var net apps.NetworkView
	out = sent(t, [2]string{"PUT /v1/apps/network", `{"mode":"tailnet"}`}, "app", "network", "--on", "--json")
	if json.Unmarshal([]byte(out), &net) != nil || net.State != apps.NetworkOn || net.Address == "" {
		t.Fatalf("app network --on --json: %s", out)
	}
	sent(t, [2]string{"PUT /v1/apps/network", `{"mode":"off"}`}, "app", "network", "--off")
	if _, err := runCLI(t, client, "app", "network", "--on", "--off"); err == nil || !strings.Contains(err.Error(), "not both") {
		t.Fatalf("app network --on --off: %v", err)
	}
	// A failed network shows its cause.
	s.network = apps.NetworkView{Mode: "tailnet", Listen: "127.0.0.1:7435", State: apps.NetworkFailed, Error: "tailscale is not on this machine"}
	hasText(t, sent(t, [2]string{"GET /v1/apps/network", ""}, "app", "network"), "private network: failed (mode tailnet)", "error: tailscale is not on this machine")

	// The way back to a version.
	if out := sent(t, [2]string{"POST /v1/apps/designs/restore", `{"version":1}`}, "app", "restore", "designs", "1"); strings.TrimSpace(out) != "designs: version 5 has the files of version 1" {
		t.Fatalf("app restore: %q", out)
	}
	for _, args := range [][]string{{"app", "restore", "designs", "x"}, {"app", "restore", "designs", "0"}} {
		if _, err := runCLI(t, client, args...); err == nil || !strings.Contains(err.Error(), "must be a number from 1") {
			t.Errorf("%v: want a bad version, got %v", args, err)
		}
	}

	// A refused check of the old version reaches the person: the step that failed, its output, and what to do.
	s.refuseCheck()
	if out, err := runCLI(t, client, "app", "restore", "designs", "1"); err == nil ||
		!strings.Contains(err.Error(), "the app check refused this version: lint failed\nF401 unused import\nThis old version does not pass the check now. Restore another version, or fix the app in its folder and save a new version.") {
		t.Fatalf("a refused check of a restore: %v %s", err, out)
	}
	if got := s.take(); len(got) != 1 || got[0] != [2]string{"POST /v1/apps/designs/restore", `{"version":1}`} {
		t.Fatalf("the refused restore that the stand-in got: %v", got)
	}
	// With no refused check, the restore passes again.
	s.mu.Lock()
	s.checkRefused = false
	s.mu.Unlock()
	sent(t, [2]string{"POST /v1/apps/designs/restore", `{"version":1}`}, "app", "restore", "designs", "1")

	// The rename.
	out = sent(t, [2]string{"POST /v1/apps/designs/rename", `{"name":"designer"}`}, "app", "rename", "designs", "designer")
	if strings.TrimSpace(out) != "designs is now designer: http://127.0.0.1:7435/apps/designer/ (version 5)" {
		t.Fatalf("app rename: %q", out)
	}
	out = sent(t, [2]string{"POST /v1/apps/designs/rename", `{"name":"designer"}`}, "app", "rename", "designs", "designer", "--json")
	var renamed apps.View
	if json.Unmarshal([]byte(out), &renamed) != nil || renamed.Name != "designer" || renamed.URL != "http://127.0.0.1:7435/apps/designer/" {
		t.Fatalf("app rename --json: %s", out)
	}
	if out, err := runCLI(t, client, "app", "rename", "designs"); err == nil || !strings.Contains(err.Error(), "usage: trebi app rename <app> <new-name>") {
		t.Fatalf("app rename with no new name: %v %s", err, out)
	}
	s.refuseCheck()
	if out, err := runCLI(t, client, "app", "rename", "designs", "designer"); err == nil ||
		!strings.Contains(err.Error(), "the app check refused this version: lint failed\nF401 unused import\nThe newest version does not pass the check now. Fix the app in its folder, run `trebi app check <dir>`, save it, and rename again.") {
		t.Fatalf("a refused check of a rename: %v %s", err, out)
	}
	if got := s.take(); len(got) != 1 || got[0] != [2]string{"POST /v1/apps/designs/rename", `{"name":"designer"}`} {
		t.Fatalf("the refused rename that the stand-in got: %v", got)
	}
	s.mu.Lock()
	s.checkRefused = false
	s.mu.Unlock()

	// The activity.
	hasText(t, sent(t, [2]string{"GET /v1/apps/designs/activity?limit=5", ""}, "app", "activity", "designs", "--limit", "5"), "TIME", "KIND", "ACTOR", "TEXT", "opened", "owner", "Opened the app")
	sent(t, [2]string{"GET /v1/apps/designs/activity?before=2026-12-19T10%3A00%3A00Z&limit=5", ""}, "app", "activity", "designs", "--limit", "5", "--before", "2026-12-19T10:00:00Z", "--json")

	// A 403 of the server prints its message: a run cannot start or stop an app.
	s.refuse("a run cannot start or stop an app; ask the user to do it")
	if out, err := runCLI(t, client, "app", "start", "designs"); err == nil || !strings.Contains(err.Error()+out, "a run cannot start or stop an app; ask the user to do it") {
		t.Fatalf("a refused start: %v %s", err, out)
	}
}

// TestAppSaveHTTPPath proves that a restore waits as long as a save: the install of the app runs before the answer.
// TestAppAllowDenyCommand proves `trebi app allow` and `trebi app deny`: the request that each one sends, what each one prints, and that a run cannot decide.
func TestAppAllowDenyCommand(t *testing.T) {
	s := newAppServer(t)
	client := &APIClient{base: s.URL, httpClient: s.Client()}
	sent := func(t *testing.T, want [2]string, args ...string) string {
		t.Helper()
		out, err := runCLI(t, client, args...)
		if err != nil {
			t.Fatalf("%v: %v %s", args, err, out)
		}
		if got := s.take(); !slices.Equal(got, [][2]string{want}) {
			t.Fatalf("%v: the stand-in got %v, want %v", args, got, [][2]string{want})
		}
		return out
	}
	has := func(t *testing.T, out string, want ...string) {
		t.Helper()
		for _, w := range want {
			if !strings.Contains(out, w) {
				t.Errorf("no %q in:\n%s", w, out)
			}
		}
	}

	has(t, sent(t, [2]string{"POST /v1/apps/designs/approval/decide?workspace=ws1", `{"decision":"allow"}`}, "app", "allow", "designs", "-w", "ws1"),
		"designs: allowed", "  Starts when someone opens it")
	has(t, sent(t, [2]string{"POST /v1/apps/designs/approval/decide", `{"decision":"deny"}`}, "app", "deny", "designs"),
		"designs: denied", "  Starts when someone opens it")
	var ap apps.Approval
	if out := sent(t, [2]string{"POST /v1/apps/designs/approval/decide?workspace=ws1", `{"decision":"deny"}`}, "app", "deny", "designs", "--workspace", "ws1", "--json"); json.Unmarshal([]byte(out), &ap) != nil ||
		ap.State != apps.ApprovalDenied || ap.ArtifactID != "art_1" {
		t.Fatalf("app deny --json: %s", out)
	}
	for _, verb := range []string{"allow", "deny"} {
		if _, err := runCLI(t, client, "app", verb); err == nil || !strings.Contains(err.Error(), "usage: trebi app "+verb+" <app>") {
			t.Errorf("app %s with no app: %v, want the usage", verb, err)
		}
	}

	// In a run, the command fails before it sends anything.
	before := len(s.take())
	t.Setenv("TREBI_RUN_TOKEN", "run-token-00000000000000000000")
	for _, verb := range []string{"allow", "deny"} {
		if _, err := runCLI(t, client, "app", verb, "designs"); err == nil || !strings.Contains(err.Error(), "only a person can "+verb+" an app; ask the user to do it") {
			t.Errorf("app %s in a run: %v, want the refusal of a run", verb, err)
		}
	}
	if got := len(s.take()); got != before {
		t.Errorf("a run sent %d requests", got-before)
	}
}

// TestAppToolCommand proves `trebi app tool`: the tool gets the argv of the launch with the arguments of the user, and its flags pass as they are. The env of the launch goes over the env of the command. The output of the tool is the output, its notes go into the report, and the command exits with the code of the tool.
func TestAppToolCommand(t *testing.T) {
	s := newAppServer(t)
	client := &APIClient{base: s.URL, httpClient: s.Client()}
	exit := captureExit(t) // the code of the tool is the code of the command; the capture keeps the test alive
	t.Setenv("TREBI_APP_TOOL_TEST", "from-the-cli")
	t.Setenv("SHOP_TOKEN", "a secret of the run")
	t.Setenv("TREBI_RUN_TOKEN", "rt_test")
	var argv, envOfTool []string
	run := func(_ context.Context, gotArgv, gotEnv []string, out io.Writer) (int, error) {
		argv, envOfTool = gotArgv, gotEnv
		fmt.Fprint(out, "chair 1\n{\"activity\": \"Added a chair\"}\n")
		fmt.Fprint(out, "{\"activity\": \"Added a table\"}\nplain {\"activity\": \"x\"}\nlast line with no end")
		return 3, nil
	}
	out, err := runCLIOptions(t, client, Options{ToolRun: run}, "", "app", "tool", "designs", "list", "--json", "a chair")
	if *exit != 3 || (err != nil && err.Error() != "") {
		t.Fatalf("app tool: %v, exit code %d\n%s", err, *exit, out)
	}
	if want := "/fake/bin/uv|run|--frozen|--project|/apps/art_1/v1|list|--json|a chair"; strings.Join(argv, "|") != want {
		t.Fatalf("the argv of the tool: %v, want %s", argv, want)
	}
	// The tool sees the base env and the PATH of the command with the launch over them, and no other variable.
	seen := map[string]bool{}
	for _, kv := range envOfTool {
		k, v, _ := strings.Cut(kv, "=")
		seen[k] = true
		switch k {
		case "TREBI_APP_DATA":
			if v != "/apps/art_1/data" {
				t.Errorf("TREBI_APP_DATA = %q", v)
			}
		case "TREBI_APP_TOOL_TEST":
			if v != "from-the-launch" {
				t.Errorf("TREBI_APP_TOOL_TEST = %q, want the value of the launch", v)
			}
		}
	}
	for _, k := range []string{"HOME", "PATH"} {
		if !seen[k] {
			t.Errorf("the env of the tool has no %s", k)
		}
	}
	for _, k := range []string{"SHOP_TOKEN", "TREBI_RUN_TOKEN"} {
		if seen[k] {
			t.Errorf("the env of the tool holds %s of the caller", k)
		}
	}
	if out != "chair 1\n{\"activity\": \"Added a chair\"}\n{\"activity\": \"Added a table\"}\nplain {\"activity\": \"x\"}\nlast line with no end" {
		t.Fatalf("the output of the command changed:\n%s", out)
	}
	// The launch comes first, then the report of the end: the launch id, the code, the time, and the two notes.
	got := s.take()
	if len(got) != 2 || got[0] != [2]string{"POST /v1/apps/designs/tools/list/launch", ""} || got[1][0] != "POST /v1/apps/designs/tools/list/end" {
		t.Fatalf("the requests: %v", got)
	}
	var end request.ToolEndBody
	if json.Unmarshal([]byte(got[1][1]), &end) != nil || end.LaunchID != "01LAUNCH" || end.ExitCode != 3 || end.DurationMS < 0 ||
		!slices.Equal(end.Activities, []string{"Added a chair", "Added a table"}) {
		t.Fatalf("the report of the end: %s", got[1][1])
	}
	*exit = -1

	// A flag after the tool goes to the tool, flags of trebi included. The workspace goes before `app`.
	s.mu.Lock()
	s.launch.Argv = s.launch.Argv[:5] // with no script: each argument after the tool comes from the command
	s.mu.Unlock()
	if _, err := runCLIOptions(t, client, Options{ToolRun: run}, "", "-w", "ws1", "app", "tool", "designs", "list", "--json", "-w", "other"); *exit != 3 || (err != nil && err.Error() != "") {
		t.Fatalf("app tool with flags: %v, exit code %d", err, *exit)
	}
	*exit = -1
	if want := "/fake/bin/uv|run|--frozen|--project|/apps/art_1/v1|--json|-w|other"; strings.Join(argv, "|") != want {
		t.Fatalf("the argv of the tool: %v, want %s", argv, want)
	}
	if got := s.take(); len(got) != 2 || got[0] != [2]string{"POST /v1/apps/designs/tools/list/launch?workspace=ws1", ""} ||
		got[1][0] != "POST /v1/apps/designs/tools/list/end?workspace=ws1" {
		t.Fatalf("the requests with a workspace: %v", got)
	}
	if out, err := runCLIOptions(t, client, Options{ToolRun: run}, "", "app", "tool", "designs"); err == nil || !strings.Contains(err.Error(), "usage: trebi app tool <app> <tool> [args...]") {
		t.Fatalf("app tool with no tool: %v %s", err, out)
	}
	if out, err := runCLI(t, client, "app", "tool", "network", "list"); err == nil || !strings.Contains(err.Error(), "reachable only by the id") {
		t.Fatalf("app tool network: %v %s", err, out)
	}

	// The refusals of the daemon tell the run what to do next, and no tool starts.
	for _, c := range []struct {
		name          string
		status        int
		code, message string
		want          string
	}{
		{"another agent", http.StatusForbidden, "not_allowed", "agent ops does not use the app designs; ask a person to add it",
			"agent ops does not use the app designs; ask a person to add it in Settings, under Agents that use it"},
		{"an app that waits", http.StatusConflict, "needs_approval", "app waits for approval", "the app waits for a person in the Inbox"},
		{"an unknown tool", http.StatusNotFound, "not_found", "the app designs has no tool nope; its tools are designs", "the app designs has no tool nope; its tools are designs"},
	} {
		s.failWith(c.status, c.code, c.message, "/launch")
		argv = nil
		if out, err := runCLIOptions(t, client, Options{ToolRun: run}, "", "app", "tool", "designs", "list"); err == nil || !strings.Contains(err.Error()+out, c.want) || argv != nil {
			t.Errorf("%s: %v %s", c.name, err, out)
		}
		if got := s.take(); len(got) != 1 {
			t.Errorf("%s: the stand-in got %v, want the launch only", c.name, got)
		}
	}

	// A report that does not reach the daemon changes nothing: the output and the code of the tool stay.
	s.failWith(http.StatusInternalServerError, "internal", "the store is locked", "/end")
	*exit = -1
	if out, err := runCLIOptions(t, client, Options{ToolRun: run}, "", "app", "tool", "designs", "list"); *exit != 3 || (err != nil && err.Error() != "") || !strings.HasPrefix(out, "chair 1\n") ||
		!strings.Contains(out, "the run of the tool is not recorded in the activity of the app") {
		t.Fatalf("app tool with a report that fails: %v, exit code %d\n%s", err, *exit, out)
	}
	*exit = -1
}

// TestAppAgentsCommand proves `trebi app agents`: with no flag it shows the list; --add and --remove change the list of the agents beside the owner, and the command sends the new list. In a run, a change fails before it sends.
func TestAppAgentsCommand(t *testing.T) {
	s := newAppServer(t)
	client := &APIClient{base: s.URL, httpClient: s.Client()}
	ops := apps.AgentRef{ID: "agt_ops", Name: "ops", Owner: true}
	s.view.Agents = []apps.AgentRef{ops, {ID: "agt_cmo", Name: "cmo"}, {ID: "agt_old", Name: "old"}}
	out, err := runCLI(t, client, "app", "agents", "designs")
	if err != nil {
		t.Fatalf("app agents: %v\n%s", err, out)
	}
	if got := s.take(); !slices.Equal(got, [][2]string{{"GET /v1/apps/designs", ""}}) {
		t.Fatalf("the stand-in got %v, want the view only", got)
	}
	for _, want := range []string{"AGENT", "ROLE", "ops", "owner", "cmo", "uses the app", "old"} {
		if !strings.Contains(out, want) {
			t.Errorf("no %q in:\n%s", want, out)
		}
	}
	// The change reads the list, drops old, adds new, and sends the list without the owner.
	out, err = runCLI(t, client, "app", "agents", "designs", "--remove", "old", "--add", "new", "--add", "cmo")
	if err != nil {
		t.Fatalf("app agents with a change: %v\n%s", err, out)
	}
	if got := s.take(); !slices.Equal(got, [][2]string{{"GET /v1/apps/designs", ""}, {"PUT /v1/apps/designs/agents", `{"agents":["cmo","new"]}`}}) {
		t.Fatalf("the stand-in got %v", got)
	}
	for _, want := range []string{"ops", "owner", "cmo", "new"} {
		if !strings.Contains(out, want) {
			t.Errorf("no %q in:\n%s", want, out)
		}
	}
	if strings.Contains(out, "old") {
		t.Errorf("a removed agent is in the list:\n%s", out)
	}
	// --json is the view with its agents. An agent that the list has already adds nothing.
	if out, err = runCLI(t, client, "app", "agents", "designs", "--json", "--add", "cmo"); err != nil {
		t.Fatalf("app agents --json: %v\n%s", err, out)
	}
	var view apps.View
	if got := s.take(); !slices.Equal(got[1:], [][2]string{{"PUT /v1/apps/designs/agents", `{"agents":["cmo","old"]}`}}) {
		t.Fatalf("the stand-in got %v", got)
	}
	if json.Unmarshal([]byte(out), &view) != nil || view.ID != "art_1" || len(view.Agents) != 3 || view.Agents[0].Name != "ops" || !view.Agents[0].Owner || view.Agents[2].Name != "old" {
		t.Fatalf("app agents --json: %s", out)
	}
	if _, err = runCLI(t, client, "app", "agents", "designs", "-w", "ws1", "--remove", "cmo", "--remove", "old"); err != nil {
		t.Fatalf("app agents that empties the list: %v", err)
	}
	if got := s.take(); !slices.Equal(got, [][2]string{{"GET /v1/apps/designs?workspace=ws1", ""}, {"PUT /v1/apps/designs/agents?workspace=ws1", `{"agents":[]}`}}) {
		t.Fatalf("the stand-in got %v", got)
	}
	// In a run, a change fails before it sends. A run can read the list.
	t.Setenv("TREBI_RUN_TOKEN", "run-token-00000000000000000000")
	before := len(s.take())
	if _, err := runCLI(t, client, "app", "agents", "designs", "--add", "cmo"); err == nil || !strings.Contains(err.Error(), "a run cannot choose the agents of an app; ask the user to do it in Settings, under Agents that use it") {
		t.Fatalf("a change in a run: %v", err)
	}
	if _, err := runCLI(t, client, "app", "agents", "designs"); err != nil || len(s.take()) != before+1 {
		t.Fatalf("the list in a run: %v", err)
	}
	for _, args := range [][]string{{"app", "agents"}, {"app", "agents", "network"}} {
		if _, err := runCLI(t, client, args...); err == nil || !strings.Contains(err.Error(), "usage: trebi app agents <app>") && !strings.Contains(err.Error(), "reachable only by the id") {
			t.Errorf("%v: want the usage or the refusal of the name, got %v", args, err)
		}
	}
}

// TestAppPullCommand proves `trebi app pull`: it writes each file of the newest version, or of the version after @, into the folder. A folder that is not empty needs --force.
func TestAppPullCommand(t *testing.T) {
	s := newAppServer(t)
	client := &APIClient{base: s.URL, httpClient: s.Client()}
	s.files = map[string]string{"trebi.json": `{"schema":"trebi-app/1"}`, "web/index.html": "<!doctype html><title>App</title>", "skill/SKILL.md": "---\nname: designs\n---\n"}
	t.Chdir(t.TempDir())
	out, err := runCLI(t, client, "app", "pull", "designs")
	if err != nil {
		t.Fatalf("app pull: %v\n%s", err, out)
	}
	want := [][2]string{{"GET /v1/apps/designs", ""}, {"GET /v1/artifacts/art_1/versions/4/files", ""},
		{"GET /v1/artifacts/art_1/versions/4/files/skill/SKILL.md", ""}, {"GET /v1/artifacts/art_1/versions/4/files/trebi.json", ""},
		{"GET /v1/artifacts/art_1/versions/4/files/web/index.html", ""}}
	if got := s.take(); !slices.Equal(got, want) {
		t.Fatalf("the stand-in got %v, want %v", got, want)
	}
	for p, body := range s.files {
		if got, err := os.ReadFile(filepath.Join("designs", filepath.FromSlash(p))); err != nil || string(got) != body {
			t.Errorf("%s after the pull: %q %v", p, got, err)
		}
	}
	if !strings.Contains(out, "designs: 3 files of version 4 are in ") || !strings.Contains(out, string(filepath.Separator)+"designs") {
		t.Errorf("app pull prints: %s", out)
	}
	// A folder that is not empty needs --force. A file that changed is written again.
	if out, err = runCLI(t, client, "app", "pull", "designs"); err == nil || !strings.Contains(err.Error(), "is not empty. Give --force") {
		t.Fatalf("a second pull: %v %s", err, out)
	}
	if got := s.take(); len(got) != 1 {
		t.Fatalf("a refused pull read %v, want the view only", got)
	}
	s.mu.Lock()
	s.files["web/index.html"] = "<!doctype html><title>Changed</title>"
	s.mu.Unlock()
	if out, err = runCLI(t, client, "app", "pull", "designs", "--force"); err != nil {
		t.Fatalf("app pull --force: %v\n%s", err, out)
	}
	if got, _ := os.ReadFile(filepath.Join("designs", "web", "index.html")); string(got) != s.files["web/index.html"] {
		t.Fatalf("app pull --force kept the old file: %q", got)
	}
	s.take()
	// --dir writes elsewhere, and @2 reads that version.
	other := filepath.Join(t.TempDir(), "copy")
	if _, err = runCLI(t, client, "app", "pull", "designs@2", "--dir", other); err != nil {
		t.Fatal(err)
	}
	if got := s.take(); got[1][0] != "GET /v1/artifacts/art_1/versions/2/files" {
		t.Fatalf("the version after @: %v", got)
	}
	if got, err := os.ReadFile(filepath.Join(other, "trebi.json")); err != nil || string(got) != s.files["trebi.json"] {
		t.Fatalf("--dir: %q %v", got, err)
	}
	// A path of the bundle that leaves the folder is refused, and nothing lands outside.
	s.mu.Lock()
	s.files["../escape.txt"] = "no"
	s.mu.Unlock()
	out, err = runCLI(t, client, "app", "pull", "designs@2", "--dir", other, "--force")
	if err == nil || !strings.Contains(err.Error(), "escape") {
		t.Fatalf("a path that leaves the folder: %v %s", err, out)
	}
	if _, err := os.Stat(filepath.Join(other, "..", "escape.txt")); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("a file left the folder: %v", err)
	}
	if out, err := runCLI(t, client, "app", "pull", "designs", "2"); err == nil || !strings.Contains(err.Error(), "usage: trebi app pull <app>[@version]") {
		t.Fatalf("two arguments: %v %s", err, out)
	}
}

// TestToolOutput proves the stdout of a tool as the command passes it on: the bytes do not change, and each whole line that is a note joins the report, whatever the chunks of the writes. A line that is too long is no note, and the report holds 20 notes.
func TestToolOutput(t *testing.T) {
	var out bytes.Buffer
	var notes []string
	o := &toolOutput{out: &out, notes: &notes}
	// A note is cut between two writes, a line is too long to be a note, and the last note has no end of line.
	text := "one line\n{\"activity\": \"cut in two\"}\nplain {\"activity\": \"x\"}\n" + strings.Repeat("x", maxNoteLine) + `{"activity": "too long"}` + "\n"
	var want []string
	for i := range maxToolNotes + 2 {
		text += fmt.Sprintf("{\"activity\": \"note %d\"}\n", i)
		if i < maxToolNotes-1 {
			want = append(want, fmt.Sprintf("note %d", i))
		}
	}
	text += `{"activity": "last"}`
	for _, chunk := range []string{text[:7], text[7:60], text[60 : maxNoteLine+80], text[maxNoteLine+80:]} {
		if _, err := o.Write([]byte(chunk)); err != nil {
			t.Fatal(err)
		}
	}
	o.end()
	if out.String() != text {
		t.Fatalf("the output changed:\n%q\nwant\n%q", out.String(), text)
	}
	if wantNotes := append([]string{"cut in two"}, want...); !slices.Equal(notes, wantNotes) {
		t.Fatalf("the notes: %q, want %q", notes, wantNotes)
	}
}

// TestStartTool proves the runner of `trebi app tool` with a child process: the output passes as it is, the exit code is the code of the child, and a child that a signal ends gives 128 and the signal.
func TestStartTool(t *testing.T) {
	for _, c := range []struct {
		name, script string
		want         string
		code         int
	}{
		{"the output", `printf 'one\n{"activity": "a note"}\n'; printf 'last'`, "one\n{\"activity\": \"a note\"}\nlast", 0},
		{"an exit code", `echo out; exit 7`, "out\n", 7},
		{"a signal", `kill -INT $$`, "", 130},
	} {
		var out bytes.Buffer
		code, err := startTool(t.Context(), []string{"/bin/sh", "-c", c.script}, os.Environ(), &out)
		if err != nil || code != c.code || out.String() != c.want {
			t.Errorf("%s: code %d, err %v, output %q; want %d and %q", c.name, code, err, out.String(), c.code, c.want)
		}
	}
	// A program that is not there is an error that names the start.
	if _, err := startTool(t.Context(), []string{"/no/such/program"}, nil, io.Discard); err == nil || !strings.Contains(err.Error(), "start the tool") {
		t.Fatalf("a program that is not there: %v", err)
	}
	// A long line passes whole. The script makes the line itself: Linux limits one argument to 128 KiB.
	var out bytes.Buffer
	const long = 200_000
	script := `head -c 200000 /dev/zero | tr '\000' y; echo`
	if code, err := startTool(t.Context(), []string{"/bin/sh", "-c", script}, nil, &out); err != nil || code != 0 || out.String() != strings.Repeat("y", long)+"\n" {
		t.Fatalf("a long line: code %d, err %v, %d bytes", code, err, out.Len())
	}
}

func TestAppSaveHTTPPath(t *testing.T) {
	t.Parallel()
	for _, c := range []struct {
		method, path string
		want         bool
	}{
		{"POST", "/v1/apps/art_1/restore", true},
		{"POST", "/v1/apps/art_1/restore?workspace=ws1", true},
		{"POST", "/v1/apps/art_1/rename", true},
		{"POST", "/v1/apps/art_1/rename?workspace=ws1", true},
		{"POST", "/v1/apps/art_1/start", false},
		{"GET", "/v1/apps/art_1/restore", false},
	} {
		if got := artifactSaveHTTPPath(c.method, c.path); got != c.want {
			t.Errorf("%s %s: %v, want %v", c.method, c.path, got, c.want)
		}
	}
}

// writeAppCheckBundle writes a bundle that passes the check to a folder named shop. It gives the folder of the bundle and the file of the calls of the fake uv, which appUVHome put on the machine of the test.
func writeAppCheckBundle(t *testing.T) (dir, calls string) {
	t.Helper()
	_, calls = appUVHome(t)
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
	return dir, calls
}

// appUVHome puts the fake uv in the bin folder of a toolbed home of the test, where the commands of the apps look for uv first. It gives that home and the file of the calls of the fake.
func appUVHome(t *testing.T) (toolbed, calls string) {
	t.Helper()
	toolbed = t.TempDir()
	if err := os.MkdirAll(filepath.Join(toolbed, "bin"), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(toolbed, "bin", "uv"), []byte(fakeAppUV), 0o755); err != nil { //nolint:gosec // the fake must run
		t.Fatal(err)
	}
	t.Setenv("TOOLBED_HOME", toolbed)
	return toolbed, filepath.Join(toolbed, "calls")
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

func newAppServer(t *testing.T) *appServer {
	t.Helper()
	s := &appServer{view: apps.View{ID: "art_1", Workspace: "ws1", Name: "designs", Title: "Designs", Level: apps.LevelTool,
		OwnerKind: "assistant", State: apps.StateReady, Access: apps.AccessLocal, Tools: []apps.Tool{{Name: "designs", Script: "designs", Description: "Make a design"}},
		Agents: []apps.AgentRef{}, Skill: "skill/", Icon: "web/icon.svg", Version: 4, Revision: 3},
		launch: apps.ToolLaunch{LaunchID: "01LAUNCH", Dir: "/apps/art_1/v1", Argv: []string{"/fake/bin/uv", "run", "--frozen", "--project", "/apps/art_1/v1", "list"},
			Env: map[string]string{"TREBI_APP_DATA": "/apps/art_1/data", "TREBI_APP_TOOL_TEST": "from-the-launch"}},
		network: apps.NetworkView{Mode: "tailnet", Listen: "127.0.0.1:7435", Address: "https://mini.tail1234.ts.net/apps/", State: apps.NetworkOn}}
	s.Server = httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		raw, _ := io.ReadAll(r.Body)
		s.mu.Lock()
		s.requests = append(s.requests, r.Method+" "+r.URL.RequestURI(), strings.TrimSpace(string(raw)))
		refusing, checkRefused, fail := s.refusing, s.checkRefused, s.fail
		files, launch := s.files, s.launch
		s.mu.Unlock()
		h := w.Header()
		if fail != nil && r.Method != http.MethodGet && strings.HasSuffix(r.URL.Path, fail.suffix) {
			s.mu.Lock()
			s.fail = nil // the failure answers one request
			s.mu.Unlock()
			h.Set("Content-Type", "application/json")
			w.WriteHeader(fail.status)
			_, _ = fmt.Fprintf(w, `{"error":{"code":%q,"message":%q}}`, fail.code, fail.message)
			return
		}
		if checkRefused && (strings.HasSuffix(r.URL.Path, "/restore") || strings.HasSuffix(r.URL.Path, "/rename")) {
			h.Set("Content-Type", "application/json")
			w.WriteHeader(http.StatusUnprocessableEntity)
			_, _ = io.WriteString(w, refusedCheckReply)
			return
		}
		if refusing != "" && r.Method != http.MethodGet {
			h.Set("Content-Type", "application/json")
			w.WriteHeader(http.StatusForbidden)
			_, _ = fmt.Fprintf(w, `{"error":{"code":"forbidden","message":%q}}`, refusing)
			return
		}
		answer := func(v any) {
			h.Set("Content-Type", "application/json")
			_ = json.NewEncoder(w).Encode(v)
		}
		view := s.view
		if strings.HasSuffix(r.URL.Path, "/restore") {
			view.Version = 5
		}
		switch {
		case strings.HasPrefix(r.URL.Path, "/v1/artifacts/"):
			// The files of a version: the list, then each file.
			rest, _ := strings.CutPrefix(r.URL.Path, "/v1/artifacts/"+view.ID+"/versions/")
			_, tail, _ := strings.Cut(rest, "/") // files, or files and a path
			if p, found := strings.CutPrefix(tail, "files/"); found {
				if text, ok := files[p]; ok {
					_, _ = w.Write([]byte(text))
					return
				}
				h.Set("Content-Type", "application/json")
				w.WriteHeader(http.StatusNotFound)
				_, _ = fmt.Fprintf(w, `{"error":{"code":"not_found","message":"file not found: %s"}}`, p)
				return
			}
			if tail != "files" {
				http.NotFound(w, r)
				return
			}
			items := make([]artifacts.File, 0, len(files))
			for p, text := range files {
				items = append(items, artifacts.File{Path: p, SizeBytes: int64(len(text)), MIME: "text/plain", SHA256: "sha"})
			}
			slices.SortFunc(items, func(a, b artifacts.File) int { return strings.Compare(a.Path, b.Path) })
			answer(map[string]any{"items": items, "entry": "web/index.html"})
		case r.URL.Path == "/v1/apps":
			answer(map[string]any{"items": []apps.View{view}, "next_cursor": "next"})
		case r.URL.Path == "/v1/apps/network":
			answer(s.network)
		case strings.HasPrefix(r.URL.Path, "/v1/apps/"):
			switch {
			case strings.HasSuffix(r.URL.Path, "/logs"):
				line := apps.LogLine{TS: view.UpdatedAt, Level: apps.LogError, Source: apps.SourcePage, Event: "page.error", Msg: "boom", Trace: "tr_0123456789abcdef"}
				if r.URL.Query().Get("follow") != "" {
					b, _ := json.Marshal(line)
					h.Set("Content-Type", "text/event-stream")
					fmt.Fprintf(w, ": ping\n\nevent: log\ndata: %s\n\n", b)
					return
				}
				answer(map[string]any{"items": []apps.LogLine{line}})
			case strings.HasSuffix(r.URL.Path, "/logs/detail"):
				answer(map[string]any{"detail_until": view.UpdatedAt})
			case strings.HasSuffix(r.URL.Path, "/data"):
				if p := r.URL.Query().Get("path"); p == "" || strings.HasSuffix(p, "/") {
					answer(map[string]any{"items": []apps.DataEntry{{Path: "app.db", SizeBytes: 6, ModifiedAt: view.UpdatedAt}}})
					return
				}
				h.Set("Content-Type", "image/png")
				h.Set("Content-Disposition", `attachment; filename="a.png"`)
				_, _ = w.Write([]byte("png-bytes"))
			case strings.HasSuffix(r.URL.Path, "/activity"):
				answer(map[string]any{"items": []apps.Activity{{Kind: apps.ActivityOpened, Actor: "owner", Text: "Opened the app"}}})
			case strings.HasSuffix(r.URL.Path, "/approval/decide"):
				// The reply of a decision: the state follows the body, and the lines name what the version asked for.
				ap := apps.Approval{ArtifactID: view.ID, State: apps.ApprovalDenied, Requested: apps.Needs{Service: "on_demand"}, Lines: []string{"Starts when someone opens it"}}
				if strings.Contains(string(raw), `"allow"`) {
					ap.State, ap.Granted = apps.ApprovalAllowed, ap.Requested
				}
				answer(ap)
			case strings.HasSuffix(r.URL.Path, "/launch"):
				answer(launch)
			case strings.HasSuffix(r.URL.Path, "/end"):
				w.WriteHeader(http.StatusNoContent)
			case strings.HasSuffix(r.URL.Path, "/agents"):
				// The reply is the view: the owner stays first, then the agents of the body by name.
				var body struct {
					Agents []string `json:"agents"`
				}
				_ = json.Unmarshal(raw, &body)
				view.Agents = []apps.AgentRef{{ID: "agt_ops", Name: "ops", Owner: true}}
				for _, name := range body.Agents {
					view.Agents = append(view.Agents, apps.AgentRef{ID: "agt_" + name, Name: name})
				}
				answer(view)
			case strings.HasSuffix(r.URL.Path, "/rename"):
				// The reply is the view with the new name and address.
				var body struct {
					Name string `json:"name"`
				}
				_ = json.Unmarshal(raw, &body)
				view.Name = body.Name
				view.URL = "http://127.0.0.1:7435/apps/" + body.Name + "/"
				view.Version++
				answer(view)
			default:
				answer(view)
			}
		default:
			http.NotFound(w, r)
		}
	}))
	t.Cleanup(s.Close)
	return s
}

// appFileText reads one file of the folder of an app.
func appFileText(t *testing.T, path string) string {
	t.Helper()
	raw, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	return string(raw)
}

func TestAppDesignCLI(t *testing.T) {
	s := newAppServer(t)
	client := &APIClient{base: s.URL, httpClient: s.Client()}
	for _, c := range []struct {
		args []string
		want [2]string
	}{
		{[]string{"app", "design", "designs"}, [2]string{"GET /v1/apps/designs", ""}},
		{[]string{"app", "design", "designs", "--color", "blue", "--name", "", "--json"}, [2]string{"PUT /v1/apps/designs/design", `{"color":"blue","short_name":""}`}},
		{[]string{"app", "design", "designs", "--reset"}, [2]string{"DELETE /v1/apps/designs/design", ""}},
	} {
		out, err := runCLI(t, client, c.args...)
		if err != nil {
			t.Fatalf("%v: %v %s", c.args, err, out)
		}
		if got := s.take(); !slices.Equal(got, [][2]string{c.want}) {
			t.Fatalf("%v: the stand-in got %v", c.args, got)
		}
		if slices.Contains(c.args, "--json") {
			var view apps.View
			if json.Unmarshal([]byte(out), &view) != nil || view.ID != "art_1" {
				t.Fatalf("--json: %s", out)
			}
		}
	}
}

func TestAppSpec(t *testing.T) {
	_, _ = appUVHome(t)
	// The fake bun serves a folder as the service of the app notes.
	bin := t.TempDir()
	bun := filepath.Join(bin, "bun")
	script := "#!/bin/sh\nexec python3 -m http.server \"$PORT\" --bind 127.0.0.1 --directory \"" + bin + "/www\"\n"
	writeFiles(t, map[string]string{
		bun: script,
		filepath.Join(bin, "www/apps/notes/healthz"):           "ok",
		filepath.Join(bin, "www/apps/notes/_trebi/operations"): `{"openapi":"3.1.0","paths":{"/a":{"get":{"summary":"A","operationId":"read_a"}}}}`,
	})
	dir := filepath.Join(t.TempDir(), "notes")
	writeFiles(t, map[string]string{filepath.Join(dir, "trebi.json"): `{"schema":"trebi-app/1","kind":"app","title":"Notes","entry":"web/index.html",
		"runtime":{"bun":{}},"service":{"script":"src/server.ts"}}`})
	run := func() (string, error) {
		return runCLIOptions(t, nil, Options{ExactTools: bunBin(bun)}, "", "app", "spec", dir)
	}
	out, err := run()
	if err != nil || out != "api.json: 1 read, 0 write, 0 destructive\nchanged: read_a\n" {
		t.Fatalf("%v %q", err, out)
	}
	raw, err := os.ReadFile(filepath.Join(dir, "api.json"))
	if err != nil || !strings.HasPrefix(string(raw), "{\n  \"openapi\": \"3.1.0\",\n") {
		t.Fatalf("%v %s", err, raw)
	}
}

func TestAppUpgrade(t *testing.T) {
	_, calls := appUVHome(t)
	bun := filepath.Join(t.TempDir(), "bun")
	if err := os.WriteFile(bun, []byte("#!/bin/sh\necho \"$PWD|$*\" >> \"$(dirname \"$0\")/calls\"\n"), 0o755); err != nil { //nolint:gosec // the fake must run
		t.Fatal(err)
	}
	app := func(manifest string) string {
		dir := filepath.Join(t.TempDir(), "shop")
		for p, body := range map[string]string{"trebi.json": manifest, "trebi-app/old.ts": "old"} {
			dst := filepath.Join(dir, p)
			if err := os.MkdirAll(filepath.Dir(dst), 0o755); err != nil {
				t.Fatal(err)
			}
			if err := os.WriteFile(dst, []byte(body), 0o644); err != nil {
				t.Fatal(err)
			}
		}
		return dir
	}
	run := func(args ...string) (string, error) {
		return runCLIOptions(t, nil, Options{ExactTools: bunBin(bun)}, "", append([]string{"app", "upgrade"}, args...)...)
	}
	bunManifest := strings.Replace(appCheckManifest, `"uv":{"python":"3.12"}`, `"bun":{"recent":["hono@5.0.1"]}`, 1)
	bunManifest = strings.Replace(bunManifest, `"script":"shop"`, `"script":"src/cli.ts"`, 1)
	for _, tc := range []struct {
		kind           apps.RuntimeKind
		manifest, copy string
		calls, lock    string
	}{
		{apps.RuntimeUV, appCheckManifest, "trebi-app/pyproject.toml", calls, "lock --python 3.12"},
		{apps.RuntimeBun, bunManifest, "trebi-app/package.json", filepath.Join(filepath.Dir(bun), "calls"), "install --config="},
	} {
		dir := app(tc.manifest)
		out, err := run(dir, "--json")
		var reply appUpgradeReply
		if err != nil || json.Unmarshal([]byte(out), &reply) != nil {
			t.Fatalf("%s: %v\n%s", tc.kind, err, out)
		}
		current, _, err := apps.CurrentPackage(tc.kind)
		if err != nil {
			t.Fatal(err)
		}
		if want := (appUpgradeReply{Name: "shop", Runtime: string(tc.kind), To: current.Version, Dir: dir}); reply != want {
			t.Errorf("%s: reply %+v, want %+v", tc.kind, reply, want)
		}
		if _, err := os.Stat(filepath.Join(dir, "trebi-app", "old.ts")); !errors.Is(err, os.ErrNotExist) {
			t.Errorf("%s: the old copy stays: %v", tc.kind, err)
		}
		if _, err := os.Stat(filepath.Join(dir, tc.copy)); err != nil {
			t.Errorf("%s: %v", tc.kind, err)
		}
		if raw := appFileText(t, tc.calls); !strings.Contains(raw, "|"+tc.lock) || strings.Contains(raw, "--frozen") {
			t.Errorf("%s: calls %q", tc.kind, raw)
		} else if tc.kind == apps.RuntimeBun && !strings.Contains(raw, "--minimum-release-age=259200 --minimum-release-age-excludes=hono") {
			t.Errorf("the age flags: %q", raw)
		}
		// The next upgrade names the version that it replaces.
		if out, err = run(dir); err != nil || !strings.Contains(out, "from version "+current.Version+" to version "+current.Version) {
			t.Errorf("%s: %v\n%s", tc.kind, err, out)
		}
	}
	page := app(`{"schema":"trebi-app/1","kind":"app","title":"Shop","entry":"web/index.html"}`)
	if out, err := run(page); err == nil || err.Error() != "this app has no code" {
		t.Errorf("a page app: %v\n%s", err, out)
	}
	if out, err := run(t.TempDir()); err == nil || !strings.Contains(err.Error(), "it has no trebi.json") {
		t.Errorf("no app: %v\n%s", err, out)
	}
}

func TestAppRecordsCommands(t *testing.T) {
	s := newAppServer(t)
	client := &APIClient{base: s.URL, httpClient: s.Client()}
	for _, tc := range []struct {
		args          []string
		request, body string
	}{
		{[]string{"types", "designs"}, "GET /v1/apps/designs/records", ""},
		{[]string{"list", "designs", "service", "--where", "kind:in:a|b", "--sort", "-cost,kind", "--json"},
			"GET /v1/apps/designs/records/service?sort=-cost%2Ckind&where=kind%3Ain%3Aa%7Cb", ""},
		{[]string{"get", "designs", "service", "r1"}, "GET /v1/apps/designs/records/service/r1", ""},
		{[]string{"add", "designs", "service", "--set", "cost=320", "--set", "tags=a,b", "--id", "r1"},
			"POST /v1/apps/designs/records/service", `{"fields":{"cost":"320","tags":"a,b"},"id":"r1"}`},
		{[]string{"change", "designs", "service", "r1", "--fields", `{"cost":5}`, "--clear", "kind", "--if-revision", "2"},
			"PATCH /v1/apps/designs/records/service/r1", `{"fields":{"cost":5,"kind":null},"if_revision":2}`},
		{[]string{"remove", "designs", "service", "r1"}, "DELETE /v1/apps/designs/records/service/r1", ""},
		{[]string{"aggregate", "designs", "service", "--group", "kind", "--measure", "count"},
			"GET /v1/apps/designs/records/service/aggregate?group=kind&measure=count", ""},
	} {
		if out, err := runCLI(t, client, append([]string{"app", "records"}, tc.args...)...); err != nil {
			t.Errorf("%v: %v\n%s", tc.args, err, out)
		}
		if got, want := s.take(), [][2]string{{tc.request, tc.body}}; !slices.Equal(got, want) {
			t.Errorf("%v: sent %v, want %v", tc.args, got, want)
		}
	}
}

func TestAppOpsCommands(t *testing.T) {
	s := newAppServer(t)
	client := &APIClient{base: s.URL, httpClient: s.Client()}
	for _, tc := range []struct {
		args          []string
		request, body string
	}{
		{[]string{"ops", "designs", "old", "items", "--kind", "api"}, "GET /v1/apps/designs/operations?kind=api&q=old+items", ""},
		{[]string{"call", "designs", "api.add", "--input", `{"a":1}`, "--set", "n=2", "--set", "name=milk", "--yes"},
			"POST /v1/apps/designs/operations/api.add/call", `{"confirm":true,"input":{"a":1,"n":2,"name":"milk"}}`},
	} {
		if out, err := runCLI(t, client, append([]string{"app"}, tc.args...)...); err != nil {
			t.Errorf("%v: %v\n%s", tc.args, err, out)
		}
		if got, want := s.take(), [][2]string{{tc.request, tc.body}}; !slices.Equal(got, want) {
			t.Errorf("%v: sent %v, want %v", tc.args, got, want)
		}
	}
}

func TestAppChatsCLI(t *testing.T) {
	s := newAppServer(t)
	client := &APIClient{base: s.URL, httpClient: s.Client()}
	for _, tc := range []struct {
		args    []string
		request string
	}{
		{[]string{"chats", "designs", "--viewer", "owner", "--limit", "5"}, "GET /v1/apps/designs/chats?limit=5&viewer=owner"},
		{[]string{"chats", "delete", "designs", "cth_1", "--yes"}, "DELETE /v1/apps/designs/chats/cth_1?confirm=1"},
	} {
		if out, err := runCLI(t, client, append([]string{"app"}, tc.args...)...); err != nil {
			t.Errorf("%v: %v\n%s", tc.args, err, out)
		}
		if got, want := s.take(), [][2]string{{tc.request, ""}}; !slices.Equal(got, want) {
			t.Errorf("%v: sent %v, want %v", tc.args, got, want)
		}
	}
}

// writeFiles writes each file, which can run.
func writeFiles(t *testing.T, files map[string]string) {
	t.Helper()
	for p, body := range files {
		if err := os.MkdirAll(filepath.Dir(p), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(p, []byte(body), 0o755); err != nil { //nolint:gosec // a fake must run
			t.Fatal(err)
		}
	}
}
