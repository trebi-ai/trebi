package cli

import (
	"encoding/json"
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

	"github.com/urfave/cli/v3"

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

// appServer is a stand-in for the daemon in the tests of the trebi app commands. It records each request, and answers the view of one app by the route. With a refusal, each request that writes answers 403 with that message. With a refused check, a restore answers 422 with the report of the check.
type appServer struct {
	*httptest.Server
	view     apps.View
	network  apps.NetworkView
	refusing string

	mu           sync.Mutex
	requests     []string // the method and the path with its query, then the body
	checkRefused bool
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
	for _, name := range []string{"check", "ls", "show", "start", "stop", "restart", "allow", "deny", "logs", "data", "network", "restore", "activity"} {
		if !seen[name] {
			t.Errorf("the app group has no command %q", name)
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
		"designs  Designs  tool  ready", "id: art_1", "workspace: ws1", "version: 4", "owner: assistant:", "address: ", "tool: designs: Make a design", "skill: skill/")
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

	// The log: each line is one row of the log.
	hasText(t, sent(t, [2]string{"GET /v1/apps/designs/logs?lines=5", ""}, "app", "logs", "designs", "--lines", "5"), `"line":"one"`, `"line":"two"`)
	out = sent(t, [2]string{"GET /v1/apps/designs/logs?lines=200", ""}, "app", "logs", "designs", "--json")
	var lines struct {
		Lines []string `json:"lines"`
	}
	if json.Unmarshal([]byte(out), &lines) != nil || len(lines.Lines) != 2 {
		t.Fatalf("app logs --json: %s", out)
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
		!strings.Contains(err.Error(), "the app check refused this version: lint failed\nF401 unused import\nThis old version does not pass the check now. Restore another version, or fix the app in its folder, run `trebi app check <dir>`, and save a new version.") {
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

func TestAppSaveHTTPPath(t *testing.T) {
	t.Parallel()
	for _, c := range []struct {
		method, path string
		want         bool
	}{
		{"POST", "/v1/apps/art_1/restore", true},
		{"POST", "/v1/apps/art_1/restore?workspace=ws1", true},
		{"POST", "/v1/apps/art_1/start", false},
		{"GET", "/v1/apps/art_1/restore", false},
	} {
		if got := artifactSaveHTTPPath(c.method, c.path); got != c.want {
			t.Errorf("%s %s: %v, want %v", c.method, c.path, got, c.want)
		}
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

func newAppServer(t *testing.T) *appServer {
	t.Helper()
	s := &appServer{view: apps.View{ID: "art_1", Workspace: "ws1", Name: "designs", Title: "Designs", Level: apps.LevelTool,
		OwnerKind: "assistant", State: apps.StateReady, Access: apps.AccessLocal, Tools: []apps.Tool{{Name: "designs", Script: "designs", Description: "Make a design"}},
		Agents: []apps.AgentRef{}, Skill: "skill/", Version: 4, Revision: 3},
		network: apps.NetworkView{Mode: "tailnet", Listen: "127.0.0.1:7435", Address: "https://mini.tail1234.ts.net/apps/", State: apps.NetworkOn}}
	s.Server = httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		raw, _ := io.ReadAll(r.Body)
		s.mu.Lock()
		s.requests = append(s.requests, r.Method+" "+r.URL.RequestURI(), strings.TrimSpace(string(raw)))
		refusing, checkRefused := s.refusing, s.checkRefused
		s.mu.Unlock()
		h := w.Header()
		if checkRefused && strings.HasSuffix(r.URL.Path, "/restore") {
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
		case r.URL.Path == "/v1/apps":
			answer(map[string]any{"items": []apps.View{view}, "next_cursor": "next"})
		case r.URL.Path == "/v1/apps/network":
			answer(s.network)
		case strings.HasPrefix(r.URL.Path, "/v1/apps/"):
			switch {
			case strings.HasSuffix(r.URL.Path, "/logs"):
				answer(map[string]any{"lines": []string{`{"t":"2026-12-19T10:00:00Z","stream":"stdout","line":"one"}`, `{"t":"2026-12-19T10:00:01Z","stream":"stderr","line":"two"}`}})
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
