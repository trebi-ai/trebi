package apps

import (
	"context"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"syscall"
	"testing"
	"testing/fstest"
	"time"

	"github.com/trebi-ai/trebi-artifacts/chrome"

	"github.com/trebi-ai/trebi/internal/apps/records"
	"github.com/trebi-ai/trebi/internal/artifacts"
	"github.com/trebi-ai/trebi/internal/home"
	"github.com/trebi-ai/trebi/internal/waittest"
)

// uvSteps is the number of steps of a check of a Python app.
const uvSteps = 9

// checkArgv is the call of uv of each command step of a check, in the order of the check.
var checkArgv = [][]string{
	{"lock", "--check"},
	{"sync", "--frozen"},
	{"run", "--frozen", "ruff", "format", "--check"},
	{"run", "--frozen", "ruff", "check", "--extend-select", "T20"},
	{"run", "--frozen", "ty", "check"},
	{"run", "--frozen", "pytest", "-q"},
}

func TestCheckerAllPass(t *testing.T) {
	t.Setenv("TREBI_CHECK_TEST_ONLY", "a value of the test process")
	m := mustManifest(t, designsManifest)
	c, f := newChecker(t, CheckOptions{})
	dir := writeBundle(t, checkFiles())
	report, err := c.Check(context.Background(), dir, "designs", m, CheckRun{})
	if err != nil || !report.Passed {
		t.Fatalf("the check of a good bundle: %v\n%s", err, reportText(report))
	}
	// The app has no service, so the health step is skip.
	want := []string{"bundle pass", "lock pass", "sync pass", "format pass", "lint pass", "types pass", "tests pass", "health skip", "render skip"}
	if got := stepStatuses(report); !slices.Equal(got, want) {
		t.Fatalf("the steps are %v, want %v", got, want)
	}
	calls := f.calls(t)
	if got := argv(calls); !sameArgv(got, checkArgv) {
		t.Fatalf("the calls of uv are %v, want %v", got, checkArgv)
	}
	real := realPath(t, dir)
	for i, call := range calls {
		env := call.env
		if call.dir != real || env["UV_CACHE_DIR"] != home.UVCacheDir() || env["UV_PYTHON_INSTALL_DIR"] != home.UVPythonDir() ||
			env["UV_PYTHON"] != "3.12" || env["XDG_CACHE_HOME"] != home.AppsCacheDir() || env["PATH"] != os.Getenv("PATH") || env["TREBI_CHECK_TEST_ONLY"] != "" {
			t.Errorf("call %d: the folder or the environment is wrong: %q %v", i, call.dir, env)
		}
	}
	if len(report.Steps) != 9 || report.Steps[0].Command != "" || report.Steps[1].Command != "uv lock --check" || report.Steps[6].Command != "uv run --frozen pytest -q" {
		t.Fatalf("the commands of the steps: %v", stepStatuses(report))
	}
	// With no uv on the machine, a check of a bundle with code gives ErrNoUV.
	for _, none := range []*Checker{NewChecker(Toolchains{UV: NewUV("", "", "")}, nil, CheckOptions{}), NewChecker(Toolchains{}, nil, CheckOptions{})} {
		if _, err := none.Check(context.Background(), dir, "designs", m, CheckRun{}); !errors.Is(err, artifacts.ErrNoUV) {
			t.Errorf("a check with no uv: %v, want ErrNoUV", err)
		}
	}
}

func TestCheckerTimeout(t *testing.T) {
	m := mustManifest(t, designsManifest)
	c, f := newChecker(t, CheckOptions{Timeout: waittest.D(2 * time.Second)})
	f.hold()
	defer f.release() // lets the held call end, when the kill did not reach it
	report, err := c.Check(context.Background(), writeBundle(t, checkFiles()), "designs", m, CheckRun{})
	var chk *CheckError
	if !errors.As(err, &chk) {
		t.Fatalf("the check past its limit: %v\n%s", err, reportText(report))
	}
	failed, ok := report.Failed()
	if !ok || failed.Step != StepLock || failed.Status != CheckTimeout || failed.ExitCode != killed {
		t.Fatalf("the step that timed out: %+v", failed)
	}
	fields := chk.Fields()
	if len(fields) != 1 || !strings.HasSuffix(fields[0].Message, timeoutNote) || !strings.HasPrefix(chk.Error(), "app check lock timed out") {
		t.Fatalf("the error of the timeout: %q %q", chk.Error(), fields)
	}
	// No later step ran, and the process group of the step is gone.
	if calls := f.calls(t); len(calls) != 1 {
		t.Fatalf("uv ran after the limit: %v", argv(calls))
	}
	begun := f.begun(t)
	if len(begun) != 1 {
		t.Fatalf("the calls of the fake: %v", f.marks(t))
	}
	waitGroupGone(t, begun[0])

	// The end of the context of the caller is not a failure of a step. It ends the process group too.
	c, f = newChecker(t, CheckOptions{})
	f.hold()
	defer f.release() // lets the held call end, when the cancel did not reach it
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	done := make(chan error, 1)
	go func() { // ends when the check returns; the test reads done
		_, err := c.Check(ctx, writeBundle(t, checkFiles()), "designs", m, CheckRun{})
		done <- err
	}()
	waittest.Until(t, "the first step of the check", func() bool { return len(f.calls(t)) == 1 })
	cancel()
	if err := <-done; !errors.Is(err, context.Canceled) {
		t.Fatalf("the check after the end of its context: %v, want context.Canceled", err)
	}
	waitGroupGone(t, f.begun(t)[0])
}

func TestCheckerHealth(t *testing.T) {
	m := mustManifest(t, shopManifest)

	// With no prober, the health step is skip.
	c, f := newChecker(t, CheckOptions{})
	dir := writeBundle(t, shopCheckFiles())
	report, err := c.Check(context.Background(), dir, shopName, m, CheckRun{})
	if last := lastStep(report); err != nil || !report.Passed || last.Step != StepHealth || last.Status != CheckSkip {
		t.Fatalf("the check of a service with no prober: %v\n%s", err, reportText(report))
	}
	if calls := f.calls(t); len(calls) != len(checkArgv) {
		t.Fatalf("uv calls: %v", argv(calls))
	}

	// The supervisor of the services is the prober. The helper answers the health path.
	c, f = newProbingChecker(t, CheckOptions{})
	report, err = c.Check(context.Background(), dir, shopName, m, CheckRun{})
	last := lastStep(report)
	if err != nil || !report.Passed || last.Step != StepHealth || last.Status != CheckPass || last.Command != "uv run --frozen shop" ||
		!strings.Contains(last.Output, "listening on port") {
		t.Fatalf("the check of a healthy service: %v\n%s", err, reportText(report))
	}
	calls := f.calls(t)
	if len(calls) != len(checkArgv)+1 || !slices.Equal(calls[6].args, []string{"run", "--frozen", "shop"}) || calls[6].dir != realPath(t, dir) {
		t.Fatalf("the calls of uv: %v", argv(calls))
	}
	// The probe stopped the helper service: no process of the check is left.
	assertGone(t, "the check of a service", f.begun(t))
}

func TestBundleStep(t *testing.T) {
	t.Parallel()
	m := mustManifest(t, designsManifest)
	c := NewChecker(Toolchains{}, nil, CheckOptions{})
	skill := designsFiles()["skill/SKILL.md"]
	project := designsFiles()["pyproject.toml"]
	for _, tc := range []struct {
		name  string
		files fstest.MapFS
		want  string // a part of the output of a failure; "" when the bundle passes
	}{
		{name: "a good bundle", files: mapFS(checkFiles())},
		{name: "no skill", files: without(mapFS(designsFiles()), "skill/SKILL.md"), want: "skill/SKILL.md: is not in the bundle"},
		{name: "another name", files: with(mapFS(designsFiles()), "skill/SKILL.md", strings.Replace(skill, "name: designs", "name: notes", 1)),
			want: `skill/SKILL.md: its front matter names "notes", but the app is "designs"`},
		{name: "no description", files: with(mapFS(designsFiles()), "skill/SKILL.md", strings.Replace(skill, "description: Make, check and build a furniture design.", "description:", 1)),
			want: "skill/SKILL.md: its front matter has no description"},
		{name: "no front matter", files: with(mapFS(designsFiles()), "skill/SKILL.md", "# Designs\n\nUse the designs tool.\n"), want: "skill/SKILL.md: the front matter"},
		{name: "no tests", files: mapFS(designsFiles()), want: "tests/test_*.py: the bundle has no test"},
		{name: "a migration gap", files: with(with(mapFS(designsFiles()), "migrations/001_init.sql", "CREATE TABLE a (id INTEGER);\n"),
			"migrations/003_add_kids.sql", "ALTER TABLE a ADD COLUMN kids INTEGER;\n"), want: "migrations/003_add_kids.sql: its number is not 002"},
		{name: "a bad migration name", files: with(mapFS(designsFiles()), "migrations/1_init.sql", "CREATE TABLE a (id INTEGER);\n"),
			want: "migrations/1_init.sql: the name must match " + migrationName.String()},
		{name: "two migrations in order", files: with(with(mapFS(checkFiles()), "migrations/001_init.sql", "CREATE TABLE a (id INTEGER);\n"),
			"migrations/002_add_kids.sql", "ALTER TABLE a ADD COLUMN kids INTEGER;\n")},
		{name: "requirements.txt", files: with(mapFS(designsFiles()), "requirements.txt", "fastapi\n"), want: "requirements.txt:"},
		{name: "requirements-dev.txt", files: with(mapFS(designsFiles()), "requirements-dev.txt", "pytest\n"), want: "requirements-dev.txt:"},
		{name: "setup.py", files: with(mapFS(designsFiles()), "setup.py", ""), want: "setup.py:"},
		{name: "setup.cfg", files: with(mapFS(designsFiles()), "setup.cfg", ""), want: "setup.cfg:"},
		{name: "Pipfile", files: with(mapFS(designsFiles()), "Pipfile", ""), want: "Pipfile:"},
		{name: "a utils module", files: with(mapFS(designsFiles()), "src/designs/utils.py", ""), want: "src/designs/utils.py:"},
		{name: "a helpers module", files: with(mapFS(designsFiles()), "src/helpers.py", ""), want: "src/helpers.py:"},
		{name: "error-on-warning false", files: with(mapFS(designsFiles()), "pyproject.toml", project+"\n[tool.ty.terminal]\nerror-on-warning = false\n"),
			want: "pyproject.toml: [tool.ty.terminal] error-on-warning must not be false"},
		{name: "error-on-warning true", files: with(mapFS(checkFiles()), "pyproject.toml", project+"\n[tool.ty.terminal]\nerror-on-warning = true\n")},
		{name: "a fixed color", files: with(mapFS(checkFiles()), "web/index.html", "<style>\nbody { color: #fff }\n</style>\n"),
			want: `web/index.html:2: a fixed color "#fff"; use a var(--t-…) token`},
		{name: "a pyproject that does not parse", files: with(mapFS(designsFiles()), "pyproject.toml", "[project\n"), want: "pyproject.toml: is not valid"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			r := c.bundleStep(tc.files, "designs", m)
			if tc.want == "" {
				if r.Step != StepBundle || r.Status != CheckPass || r.Output != "" || r.Command != "" {
					t.Fatalf("a good bundle: %+v", r)
				}
				return
			}
			if r.Status != CheckFail || !strings.Contains(r.Output, tc.want) {
				t.Fatalf("the step: %+v, want a line with %q", r, tc.want)
			}
		})
	}
	bun := mustManifest(t, bunCheckManifest)
	for _, file := range []string{"", "package-lock.json"} {
		files, status := mapFS(bunFiles()), CheckPass
		if file != "" {
			with(files, file, "{}")
			status = CheckFail
		}
		if r := c.bundleStep(files, shopName, bun); r.Status != status || file != "" && r.Output != file+": is not admitted; package.json and bun.lock hold each dependency of an app" {
			t.Errorf("Bun %q: %s %q", file, r.Status, r.Output)
		}
	}
	ref := with(mapFS(bunFiles()), "src/cli.ts", "/// <reference types=\"bun-types\" />\n")
	with(ref, "node_modules/x/index.d.ts", "/// <reference types=\"bun\" />\n")
	if r := c.bundleStep(ref, shopName, bun); r.Status != CheckFail || !strings.HasPrefix(r.Output, "src/cli.ts: remove") || strings.Contains(r.Output, "\n") {
		t.Errorf("a reference to the Bun types: %s %q", r.Status, r.Output)
	}
	// Each line of the output names its file.
	both := without(with(mapFS(checkFiles()), "requirements.txt", "fastapi\n"), "skill/SKILL.md")
	if r := c.bundleStep(both, "designs", m); r.Status != CheckFail || strings.Count(r.Output, "\n") != 1 ||
		!strings.Contains(r.Output, "skill/SKILL.md:") || !strings.Contains(r.Output, "requirements.txt:") {
		t.Fatalf("two failures: %+v", r)
	}
	// The skill names the app of the check.
	if r := c.bundleStep(mapFS(checkFiles()), "notes", m); r.Status != CheckFail || !strings.Contains(r.Output, `its front matter names "designs", but the app is "notes"`) {
		t.Fatalf("another app: %+v", r)
	}
	// A page app has no skill rule, needs no skill folder, and needs no test.
	page, _ := ParseManifest([]byte(pageManifest))
	if r := c.bundleStep(mapFS(pageFiles()), "notes", page); r.Status != CheckPass {
		t.Fatalf("a page: %+v", r)
	}
}

const bunCheckManifest = `{"schema":"trebi-app/1","kind":"app","title":"Shop","entry":"web/index.html","runtime":{"bun":{}},
	"tools":[{"name":"shop","script":"src/cli.ts","description":"Shop"}],"service":{"script":"src/server.ts"}}`

func TestCheckerBunAllPass(t *testing.T) {
	c, f := newBunChecker(t)
	dir := writeBundle(t, bunFiles())
	report, err := c.Check(context.Background(), dir, shopName, mustManifest(t, bunCheckManifest), CheckRun{})
	want := []string{"bundle pass", "lock pass", "packages pass", "format pass", "lint pass", "types pass", "tests pass", "page pass", "health pass", "render skip"}
	if got := stepStatuses(report); err != nil || !slices.Equal(got, want) {
		t.Fatalf("the check: %v\n%s", err, reportText(report))
	}
	calls := f.all(t)
	verbs := make([]string, len(calls))
	for i, call := range calls {
		verbs[i], _, _ = strings.Cut(call, " ")
	}
	if got := strings.Join(verbs, " "); got != "install fmt lint check test build run" {
		t.Fatalf("the calls of Bun: %s", got)
	}
	if cmd := report.Steps[1].Command; !strings.HasPrefix(cmd, "bun install ") {
		t.Errorf("the command of the lock step: %s", cmd)
	}
	if cmd := lastStep(report).Command; !strings.HasPrefix(cmd, "bun run --config=/dev/null ") {
		t.Errorf("the command of the health step: %s", cmd)
	}
}

func TestCheckerBunStopsAtFirstFailure(t *testing.T) {
	m := mustManifest(t, bunCheckManifest)
	for i, step := range []CheckStep{StepLock, StepFormat, StepLint, StepTypes, StepTests, StepPage} {
		c, _ := newBunChecker(t)
		dir := writeBundle(t, withFile(bunFiles(), "tests/FAKE_FAIL", string(step)+"\n"))
		report, err := c.Check(context.Background(), dir, shopName, m, CheckRun{})
		var chk *CheckError
		failed, ok := report.Failed()
		steps := i + 2
		if i > 0 {
			steps++ // the packages step runs no command that fails here
		}
		if !errors.As(err, &chk) || !ok || failed.Step != step || failed.ExitCode != 1 || len(report.Steps) != steps {
			t.Errorf("%s: %v %v\n%s", step, err, stepStatuses(report), reportText(report))
		}
	}
}

// checkFiles is the bundle of the app designs with its test. It passes each rule of the bundle step.
func checkFiles() map[string]string {
	return withFile(designsFiles(), "tests/test_designs.py", "def test_designs():\n    assert True\n")
}

// shopCheckFiles is the bundle of the shop app with its test.
func shopCheckFiles() map[string]string {
	return withFile(shopFiles(), "tests/test_shop.py", "def test_shop():\n    assert True\n")
}

// writeBundle writes the files of a bundle to a new folder, and gives the folder.
func writeBundle(t *testing.T, files map[string]string) string {
	t.Helper()
	dir := t.TempDir()
	for p, body := range files {
		dst := filepath.Join(dir, filepath.FromSlash(p))
		if err := os.MkdirAll(filepath.Dir(dst), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(dst, []byte(body), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	return dir
}

// mapFS is a file map as a file system.
func mapFS(files map[string]string) fstest.MapFS {
	fsys := fstest.MapFS{}
	for p, body := range files {
		fsys[p] = &fstest.MapFile{Data: []byte(body)}
	}
	return fsys
}

// mustManifest parses an app description that is valid.
func mustManifest(t *testing.T, raw string) Manifest {
	t.Helper()
	m, errs := ParseManifest([]byte(raw))
	if len(errs) > 0 {
		t.Fatalf("the app description: %v", errs)
	}
	return m
}

// newChecker makes the checker on the fake uv. It has no prober, so its health step is skip.
func newChecker(t *testing.T, o CheckOptions) (*Checker, *fakeUV) {
	t.Helper()
	f := newFakeUV(t)
	return NewChecker(Toolchains{UV: NewUV(f.dir, home.UVCacheDir(), home.UVPythonDir())}, nil, o), f
}

// newProbingChecker makes the checker on the fake uv, whose `uv run` starts the helper service. The supervisor is its prober.
func newProbingChecker(t *testing.T, o CheckOptions) (*Checker, *fakeUV) {
	t.Helper()
	f := newFakeUV(t)
	f.serve(t)
	uv := NewUV(f.dir, home.UVCacheDir(), home.UVPythonDir())
	tc := Toolchains{UV: uv}
	return NewChecker(tc, NewSupervisor(nil, nil, tc, nil, nil, testSupOptions()), o), f
}

// stepStatuses lists "<step> <status>" for each step of a report.
func stepStatuses(r CheckReport) []string {
	out := make([]string, len(r.Steps))
	for i, s := range r.Steps {
		out[i] = string(s.Step) + " " + string(s.Status)
	}
	return out
}

// reportText is the report as text: each step with its status and its output.
func reportText(r CheckReport) string {
	var b strings.Builder
	for _, s := range r.Steps {
		fmt.Fprintf(&b, "%s %s exit=%d\n%s\n", s.Step, s.Status, s.ExitCode, s.Output)
	}
	return b.String()
}

// argv lists the arguments of each call.
func argv(calls []uvCall) [][]string {
	out := make([][]string, len(calls))
	for i, c := range calls {
		out[i] = c.args
	}
	return out
}

// sameArgv reports whether two lists of calls have the same arguments.
func sameArgv(a, b [][]string) bool {
	return slices.EqualFunc(a, b, slices.Equal)
}

// assertGone fails when a process of pids still runs.
func assertGone(t *testing.T, what string, pids []int) {
	t.Helper()
	for _, pid := range pids {
		if alive(pid) {
			t.Errorf("%s: the process %d is still there", what, pid)
		}
	}
}

// waitGroupGone waits until no process of the group of pid is left.
func waitGroupGone(t *testing.T, pid int) {
	t.Helper()
	waittest.Until(t, "the process group is gone", func() bool { return errors.Is(syscall.Kill(-pid, 0), syscall.ESRCH) })
}

// The render step runs after the health step. An app with no code runs its bundle step and its render step.
func TestCheckerRender(t *testing.T) {
	m := mustManifest(t, pageManifest)
	dir := writeBundle(t, pageFiles())
	fault := chrome.Finding{Viewport: "phone", Kind: "overflow", Message: "too wide"}
	for name, tc := range map[string]struct {
		render *Renderer
		out    string
		status CheckStatus
	}{
		"a pass":        {testRenderer(t, &fakeInspector{}), t.TempDir(), CheckPass},
		"a fault":       {testRenderer(t, &fakeInspector{findings: []chrome.Finding{fault}}), t.TempDir(), CheckFail},
		"no renderer":   {nil, t.TempDir(), CheckSkip},
		"no out folder": {testRenderer(t, &fakeInspector{}), "", CheckSkip},
	} {
		t.Run(name, func(t *testing.T) {
			report, err := NewChecker(Toolchains{}, nil, CheckOptions{Render: tc.render}).Check(context.Background(), dir, "notes", m, CheckRun{Out: tc.out})
			var failed *CheckError
			if errors.As(err, &failed) != (tc.status == CheckFail) || (err != nil && failed == nil) {
				t.Fatal(err)
			}
			last := report.Steps[len(report.Steps)-1]
			if last.Step != StepRender || last.Status != tc.status || report.Passed != (tc.status != CheckFail) || (report.Render != nil) != (tc.status != CheckSkip) {
				t.Fatalf("the report: %+v", report)
			}
		})
	}
}

func TestCheckRecordsIncompatible(t *testing.T) {
	t.Parallel()
	block := func(typ string) Manifest {
		return mustManifest(t, `{"schema":"trebi-app/1","kind":"app","title":"Car","entry":"index.html","records":{"service":{"fields":{"cost":`+typ+`}}}}`)
	}
	seed := filepath.Join(t.TempDir(), "seed.db")
	if err := records.Prepare(context.Background(), seed, block(`{"type":"text"}`).Records); err != nil {
		t.Fatal(err)
	}
	c := NewChecker(Toolchains{}, nil, CheckOptions{})
	report, err := c.Check(context.Background(), t.TempDir(), "car", block(`{"type":"money","currency":"BRL"}`), CheckRun{SeedDB: seed})
	var failed *CheckError
	if !errors.As(err, &failed) || report.Passed || report.Steps[0].Step != StepRecords || !strings.Contains(report.Steps[0].Output, "cost") {
		t.Fatal(report, err)
	}
}

// TestMigrationLinesWarnsOnRecordTable proves that a migration of an app must not make the table of a record type.
func TestMigrationLinesWarnsOnRecordTable(t *testing.T) {
	m := mustManifest(t, `{"schema":"trebi-app/1","kind":"app","title":"Shop","entry":"web/index.html","records":{"item":{"fields":{"name":{"type":"text"}}}}}`)
	for _, tc := range []struct {
		sql  string
		made bool
	}{
		{"CREATE TABLE item (id TEXT);", true},
		{`create table if not exists main."Item"(id TEXT);`, true},
		{"CREATE TABLE [item] (id TEXT);", true},
		{"-- CREATE TABLE item\n/* CREATE TABLE item\n*/ CREATE TABLE items (id TEXT);", false},
		{"CREATE TEMP TABLE item (id TEXT); CREATE INDEX item ON other(id);", false},
	} {
		lines := migrationLines(mapFS(map[string]string{"migrations/001_init.sql": tc.sql}), "shop", m)
		want := []string(nil)
		if tc.made {
			want = []string{"migrations/001_init.sql: this app makes its own table item, which a record type also names"}
		}
		if !slices.Equal(lines, want) {
			t.Errorf("%q: %q, want %q", tc.sql, lines, want)
		}
	}
}

// lastStep is the last step of a report.
func lastStep(r CheckReport) CheckResult {
	// A skip of the render step at the end does not count.
	if last := r.Steps[len(r.Steps)-1]; last.Step != StepRender || last.Status != CheckSkip {
		return last
	}
	return r.Steps[len(r.Steps)-2]
}

// TestCheckerFailedCheckIsNotReused proves that a failed check adds no key:
// the same key runs all steps again after the failure goes.
func TestCheckerFailedCheckIsNotReused(t *testing.T) {
	m := mustManifest(t, designsManifest)
	ctx := context.Background()
	c, f := newChecker(t, CheckOptions{})
	const key = "the code key"
	dir := writeBundle(t, withFile(checkFiles(), "tests/FAKE_FAIL", "tests\n"))
	first, err := c.CheckSave(ctx, dir, "designs", m, key, CheckRun{})
	var chk *CheckError
	if !errors.As(err, &chk) || first.Passed || first.Reused {
		t.Fatalf("the check that failed: %v\n%s", err, reportText(first))
	}
	if failed, ok := first.Failed(); !ok || failed.Step != StepTests {
		t.Fatalf("the failed step: %+v", failed)
	}
	if err := os.Remove(filepath.Join(dir, "tests", "FAKE_FAIL")); err != nil {
		t.Fatal(err)
	}
	before := len(f.calls(t))
	second, err := c.CheckSave(ctx, dir, "designs", m, key, CheckRun{})
	if err != nil || !second.Passed || second.Reused || len(second.Steps) != uvSteps {
		t.Fatalf("the second check: %v\n%s", err, reportText(second))
	}
	if got := len(f.calls(t)) - before; got != len(checkArgv) {
		t.Fatalf("the second check made %d calls of uv, want %d", got, len(checkArgv))
	}
}

func TestCheckerHealthFails(t *testing.T) {
	m := mustManifest(t, shopManifest)
	t.Run("crash", func(t *testing.T) {
		c, f := newProbingChecker(t, CheckOptions{})
		f.mode(modeCrash)
		report, err := c.Check(context.Background(), writeBundle(t, shopCheckFiles()), shopName, m, CheckRun{})
		var chk *CheckError
		if !errors.As(err, &chk) {
			t.Fatalf("the check of a service that crashes: %v\n%s", err, reportText(report))
		}
		last := lastStep(report)
		if last.Status != CheckFail || !strings.Contains(last.Output, "crashes on purpose") {
			t.Fatalf("the health step of a crash: %+v", last)
		}
		if fields := chk.Fields(); len(fields) != 1 || fields[0].Field != "check.health" {
			t.Fatalf("Fields() = %+v", fields)
		}
		assertGone(t, "a service that crashes", f.begun(t))
	})
	t.Run("no answer", func(t *testing.T) {
		// The limit of the health step ends before the start limit of the supervisor.
		c, f := newProbingChecker(t, CheckOptions{HealthWait: waittest.D(1500 * time.Millisecond)})
		f.mode(modeSlow)
		report, err := c.Check(context.Background(), writeBundle(t, shopCheckFiles()), shopName, m, CheckRun{})
		var chk *CheckError
		if !errors.As(err, &chk) {
			t.Fatalf("the check of a service with no answer: %v\n%s", err, reportText(report))
		}
		last := lastStep(report)
		if last.Step != StepHealth || last.Status != CheckTimeout || last.ExitCode != killed || !strings.Contains(last.Output, "listening on port") {
			t.Fatalf("the health step with no answer: %+v", last)
		}
		if fields := chk.Fields(); len(fields) != 1 || !strings.HasSuffix(fields[0].Message, timeoutNote) {
			t.Fatalf("Fields() = %+v", fields)
		}
		assertGone(t, "a service with no answer", f.begun(t))
	})
	t.Run("a second port", func(t *testing.T) {
		c, f := newProbingChecker(t, CheckOptions{})
		f.mode(modePortLocal)
		report, err := c.Check(context.Background(), writeBundle(t, shopCheckFiles()), shopName, m, CheckRun{})
		var chk *CheckError
		if !errors.As(err, &chk) {
			t.Fatalf("the check of a service with a second port: %v\n%s", err, reportText(report))
		}
		last := lastStep(report)
		if last.Status != CheckFail || !strings.Contains(last.Output, "The service listens on 127.0.0.1:") {
			t.Fatalf("the health step of a second port: %+v", last)
		}
		assertGone(t, "a service with a second port", f.begun(t))
	})
}

func TestCheckerPackages(t *testing.T) {
	m := mustManifest(t, bunCheckManifest)
	m.Service = nil
	at := func(age time.Duration) string {
		return time.Now().Add(-age).UTC().Format("2006-01-02T15:04:05.000Z07:00")
	}
	times := fmt.Sprintf(`{"created":%q,"1.0.0":%q,"2.0.0":%q}`, at(1000*time.Hour), at(100*time.Hour), at(time.Hour))
	lock := func(ids ...string) string {
		entries := make([]string, len(ids))
		for i, id := range ids {
			entries[i] = fmt.Sprintf(`"p%d": [%q, "", {}, "sha512-a=="],`, i, id)
		}
		return `{"packages":{"@trebi/app": ["@trebi/app@workspace:trebi-app"],` + strings.Join(entries, "") + `}}`
	}
	for _, tc := range []struct {
		name, lock, times, native string
		recent                    []string
		want                      []string // a part of each line of the output
	}{
		{name: "all old", lock: lock("ms@1.0.0", "@a/b@1.0.0"), times: times},
		{name: "one new", lock: lock("ms@1.0.0", "hono@2.0.0"), times: times, want: []string{"hono@2.0.0: was published "}},
		{name: "a new one that recent names", lock: lock("hono@2.0.0"), times: times, recent: []string{"hono@2.0.0"}},
		{name: "recent not in the lock", lock: lock("ms@1.0.0"), times: times, recent: []string{"hono@2.0.0"},
			want: []string{"hono@2.0.0: is in runtime.bun.recent, but bun.lock does not hold it"}},
		{name: "no time", lock: lock("ms@3.0.0"), times: times, want: []string{"ms@3.0.0: the registry does not say"}},
		{name: "native code", lock: lock("ms@1.0.0"), times: times, native: "node_modules/.bun/x/node_modules/@a/b/lib/x.node",
			want: []string{"@a/b: holds native code ("}},
		{name: "no network", lock: lock("ms@1.0.0"), want: []string{"fake bun: no network"}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			c, f := newBunChecker(t)
			if tc.times != "" {
				if err := os.WriteFile(filepath.Join(f.dir, "times"), []byte(tc.times), 0o644); err != nil {
					t.Fatal(err)
				}
			}
			files := withFile(bunFiles(), "bun.lock", tc.lock)
			if tc.native != "" {
				files = withFile(files, tc.native, "x")
			}
			m := m
			m.Runtime.Bun = &BunRuntime{Recent: tc.recent}
			report, _ := c.Check(context.Background(), writeBundle(t, files), shopName, m, CheckRun{})
			i := slices.IndexFunc(report.Steps, func(r CheckResult) bool { return r.Step == StepPackages })
			if i < 0 {
				t.Fatalf("no packages step:\n%s", reportText(report))
			}
			r := report.Steps[i]
			var lines []string
			if r.Output != "" {
				lines = strings.Split(r.Output, "\n")
			}
			if (r.Status == CheckPass) != (len(tc.want) == 0) || len(lines) != len(tc.want) {
				t.Fatalf("%s %q, want %q", r.Status, r.Output, tc.want)
			}
			for i, want := range tc.want {
				if !strings.Contains(lines[i], want) {
					t.Errorf("line %q, want %q", lines[i], want)
				}
			}
		})
	}
}

// TestCheckerPackagesMemory proves that a version that passed is not asked again.
func TestCheckerPackagesMemory(t *testing.T) {
	c, f := newBunChecker(t)
	m := mustManifest(t, bunCheckManifest)
	m.Service = nil
	if err := os.WriteFile(filepath.Join(f.dir, "times"), []byte(`{"1.0.0":"2020-01-01T00:00:00.000Z"}`), 0o644); err != nil {
		t.Fatal(err)
	}
	dir := writeBundle(t, withFile(bunFiles(), "bun.lock", `{"packages":{"ms":["ms@1.0.0","",{},"sha512-a=="]}}`))
	for range 2 {
		if report, err := c.Check(context.Background(), dir, shopName, m, CheckRun{}); err != nil {
			t.Fatalf("%v\n%s", err, reportText(report))
		}
	}
	if calls := f.calls(t, "pm"); len(calls) != 1 || !strings.HasPrefix(calls[0].args, "pm view ms time --json ") {
		t.Fatalf("the calls of pm view: %+v", calls)
	}
}

// bunFiles is a Bun bundle of the app shop that passes each rule of the bundle step. Its web/app.js is the build of the fake.
func bunFiles() map[string]string {
	return map[string]string{
		"web/index.html":     "<!doctype html><title>Shop</title>",
		"web/src/main.ts":    "export {};\n",
		"web/app.js":         "built\n",
		"api.json":           emptyAPI,
		"package.json":       "{}",
		"bun.lock":           `{"packages":{}}`,
		"src/cli.ts":         "export {};\n",
		"src/server.ts":      "export {};\n",
		"tests/shop_test.ts": "export {};\n",
		"skill/SKILL.md":     "---\nname: shop\ndescription: Keep a list.\n---\n\nUse the shop tool.\n",
	}
}

// newBunChecker makes the checker on the fake Bun. The supervisor is its prober.
func newBunChecker(t *testing.T) (*Checker, *fakeBun) {
	t.Helper()
	f := newFakeBun(t)
	f.serve(t)
	tc := Toolchains{Bun: NewBun(f, filepath.Join(t.TempDir(), "bun"))}
	return NewChecker(tc, NewSupervisor(nil, nil, tc, nil, nil, testSupOptions()), CheckOptions{}), f
}
