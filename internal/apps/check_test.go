package apps

import (
	"context"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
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

// TestCodeKey proves the key of the code of a bundle: it keeps the name, the
// files outside web/, and the Python files under web/. It gives no key for
// nil sums or a web root in code folders.
func TestCodeKey(t *testing.T) {
	t.Parallel()
	m := mustManifest(t, designsManifest)
	sums := map[string]string{
		"trebi.json":            "s0",
		"uv.lock":               "s1",
		"skill/SKILL.md":        "s2",
		"web/index.html":        "s3",
		"web/icon.png":          "s4",
		"web/x.py":              "s5",
		"src/designs/cli.py":    "s6",
		"tests/test_designs.py": "s7",
	}
	key := m.codeKey("designs", sums)
	if key == "" || len(key) != 64 {
		t.Fatalf("the key of the code: %q", key)
	}
	for _, tc := range []struct {
		name string
		app  string
		sums map[string]string
		same bool
	}{
		{"the same sums", "designs", sums, true},
		{"a page file", "designs", withFile(sums, "web/index.html", "<p>New</p>"), true},
		{"an icon", "designs", withFile(sums, "web/icon.png", "new icon"), true},
		{"a new page file", "designs", withFile(sums, "web/about.html", "<p>About</p>"), true},
		{"a web Python file", "designs", withFile(sums, "web/x.py", "x = 2\n"), false},
		{"a source file", "designs", withFile(sums, "src/designs/cli.py", "def main():\n    pass\n"), false},
		{"a test file", "designs", withFile(sums, "tests/test_designs.py", "def test_designs():\n    assert 1\n"), false},
		{"the skill file", "designs", withFile(sums, "skill/SKILL.md", "---\nname: designs\n---\n"), false},
		{"the description", "designs", withFile(sums, "trebi.json", "{}"), false},
		{"the lock file", "designs", withFile(sums, "uv.lock", "version = 2\n"), false},
		{"another name", "designer", sums, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			got := m.codeKey(tc.app, tc.sums)
			if (got == key) != tc.same {
				t.Errorf("codeKey = %q; same as %q: %v, want %v", got, key, got == key, tc.same)
			}
		})
	}
	deno := mustManifest(t, denoCheckManifest)
	if deno.codeKey("shop", withFile(sums, "web/src/main.ts", "a")) == deno.codeKey("shop", withFile(sums, "web/src/main.ts", "b")) {
		t.Error("a page file of a Deno app is not in the key")
	}
	if got := m.codeKey("designs", nil); got != "" {
		t.Errorf("nil sums: %q, want \"\"", got)
	}
	page := mustManifest(t, pageManifest)
	if got := page.codeKey("notes", sums); got != "" {
		t.Errorf("an entry at the root: %q, want \"\"", got)
	}
	for _, entry := range []string{"src/index.html", "tests/index.html", "migrations/index.html", "skill/index.html", "src/web/index.html"} {
		raw := withManifest(t, designsManifest, func(mm map[string]any) { mm["entry"] = entry })
		other := mustManifest(t, raw)
		if got := other.codeKey("designs", sums); got != "" {
			t.Errorf("web root %q: %q, want \"\"", other.WebRoot(), got)
		}
	}
	raw := withManifest(t, designsManifest, func(mm map[string]any) { mm["skill"] = "web/skill/" })
	if got := mustManifest(t, raw).codeKey("designs", sums); got != "" {
		t.Errorf("web root above the skill folder: %q, want \"\"", got)
	}
}

// TestCheckerReusesPassedCheck proves that a passed key runs only the bundle
// step on the next CheckSave, and that an empty key runs all steps each time.
func TestCheckerReusesPassedCheck(t *testing.T) {
	m := mustManifest(t, designsManifest)
	ctx := context.Background()
	c, f := newChecker(t, CheckOptions{})
	dir := writeBundle(t, checkFiles())
	const key = "the code key"
	first, err := c.CheckSave(ctx, dir, "designs", m, key, CheckRun{})
	if err != nil || !first.Passed || first.Reused || len(first.Steps) != uvSteps {
		t.Fatalf("the first check: %v\n%s", err, reportText(first))
	}
	calls := len(f.calls(t))
	second, err := c.CheckSave(ctx, dir, "designs", m, key, CheckRun{})
	if err != nil || !second.Passed || !second.Reused {
		t.Fatalf("the second check: %v\n%s", err, reportText(second))
	}
	if got := stepStatuses(second); !slices.Equal(got, []string{"bundle pass"}) {
		t.Fatalf("the steps of the reused check are %v, want [bundle pass]", got)
	}
	if got := len(f.calls(t)); got != calls {
		t.Fatalf("uv ran for a reused check: %d calls, want %d", got, calls)
	}

	c, f = newChecker(t, CheckOptions{})
	for i := range 2 {
		report, err := c.CheckSave(ctx, dir, "designs", m, "", CheckRun{})
		if err != nil || !report.Passed || report.Reused || len(report.Steps) != uvSteps {
			t.Fatalf("check %d with an empty key: %v\n%s", i+1, err, reportText(report))
		}
	}
	if got := len(f.calls(t)); got != 2*len(checkArgv) {
		t.Fatalf("%d calls of uv with an empty key, want %d", got, 2*len(checkArgv))
	}
}

// TestCheckerReuseStillRunsBundleStep proves that a reused check runs the
// bundle step and gives its failure.
func TestCheckerReuseStillRunsBundleStep(t *testing.T) {
	m := mustManifest(t, designsManifest)
	ctx := context.Background()
	c, f := newChecker(t, CheckOptions{})
	const key = "the code key"
	if report, err := c.CheckSave(ctx, writeBundle(t, checkFiles()), "designs", m, key, CheckRun{}); err != nil || !report.Passed || report.Reused {
		t.Fatalf("the check that passed: %v\n%s", err, reportText(report))
	}
	calls := len(f.calls(t))
	bad := withFile(checkFiles(), "skill/SKILL.md",
		strings.Replace(designsFiles()["skill/SKILL.md"], "name: designs", "name: notes", 1))
	report, err := c.CheckSave(ctx, writeBundle(t, bad), "designs", m, key, CheckRun{})
	var chk *CheckError
	if !errors.As(err, &chk) {
		t.Fatalf("the reused check of a bad skill: %v\n%s", err, reportText(report))
	}
	if !report.Reused || !chk.Report.Reused {
		t.Fatalf("the reused check did not report reused: %+v %+v", report, chk.Report)
	}
	failed, ok := report.Failed()
	if !ok || failed.Step != StepBundle || !strings.Contains(failed.Output, "its front matter names") {
		t.Fatalf("the failed step: %+v", failed)
	}
	if got := stepStatuses(report); !slices.Equal(got, []string{"bundle fail"}) {
		t.Fatalf("the steps of the reused check are %v, want [bundle fail]", got)
	}
	if got := len(f.calls(t)); got != calls {
		t.Fatalf("uv ran for a reused check: %d calls, want %d", got, calls)
	}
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

// TestCheckMemoryKeepsNewest proves that checkMemory keeps the newest keys
// and drops the oldest.
func TestCheckMemoryKeepsNewest(t *testing.T) {
	var m checkMemory
	for i := range passedChecks {
		m.add(fmt.Sprintf("key-%d", i))
	}
	if !m.passed("key-0") || !m.passed(fmt.Sprintf("key-%d", passedChecks-1)) {
		t.Fatal("the memory lost a key before it was full")
	}
	m.add("key-last")
	if m.passed("key-0") {
		t.Fatal("the memory kept the oldest key after it was full")
	}
	if !m.passed("key-1") || !m.passed("key-last") {
		t.Fatal("the memory lost a current key")
	}
}

func TestCheckerStopsAtFirstFailure(t *testing.T) {
	m := mustManifest(t, designsManifest)
	for i, step := range []CheckStep{StepLock, StepSync, StepFormat, StepLint, StepTypes, StepTests} {
		t.Run(string(step), func(t *testing.T) {
			c, f := newChecker(t, CheckOptions{})
			dir := writeBundle(t, withFile(checkFiles(), "tests/FAKE_FAIL", string(step)+"\n"))
			report, err := c.Check(context.Background(), dir, "designs", m, CheckRun{})
			var chk *CheckError
			if !errors.As(err, &chk) {
				t.Fatalf("the check of a bundle whose %s step fails: %v\n%s", step, err, reportText(report))
			}
			failed, ok := report.Failed()
			if !ok || failed.Step != step || failed.Status != CheckFail || failed.ExitCode != 1 || failed.Output != "fake uv: "+string(step)+" failed on purpose" {
				t.Fatalf("the failed step: %+v", failed)
			}
			if report.Passed || len(report.Steps) != i+2 {
				t.Fatalf("the steps after the failure of %s ran too: %v", step, stepStatuses(report))
			}
			if calls := f.calls(t); len(calls) != i+1 {
				t.Fatalf("uv ran after the failure of %s: %v", step, argv(calls))
			}
			// The error is one line, and its one field names the step.
			if want := "app check " + string(step) + " failed: fake uv: " + string(step) + " failed on purpose"; chk.Error() != want {
				t.Errorf("Error() = %q, want %q", chk.Error(), want)
			}
			fields := chk.Fields()
			if len(fields) != 1 || fields[0].Field != "check."+string(step) || fields[0].Message != failed.Output {
				t.Errorf("Fields() = %+v", fields)
			}
		})
	}

	// A bad bundle stops the check before uv runs.
	t.Run("bundle", func(t *testing.T) {
		c, f := newChecker(t, CheckOptions{})
		report, err := c.Check(context.Background(), writeBundle(t, designsFiles()), "designs", m, CheckRun{}) // no test
		var chk *CheckError
		got := stepStatuses(report)
		if !errors.As(err, &chk) || !slices.Equal(got, []string{"bundle fail"}) {
			t.Fatalf("the check of a bundle with no test: %v %v", err, got)
		}
		if calls := f.calls(t); len(calls) != 0 {
			t.Fatalf("uv ran for a bad bundle: %v", argv(calls))
		}
		fields := chk.Fields()
		if len(fields) != 1 || fields[0].Field != "check.bundle" || !strings.Contains(fields[0].Message, "tests/test_*.py") {
			t.Fatalf("Fields() = %+v", fields)
		}
	})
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
}

func TestCheckerPageOnlySkips(t *testing.T) {
	m := mustManifest(t, pageManifest)
	c, f := newChecker(t, CheckOptions{})
	report, err := c.Check(context.Background(), writeBundle(t, pageFiles()), "notes", m, CheckRun{})
	if err != nil || !report.Passed || len(report.Steps) != uvSteps {
		t.Fatalf("the check of a page with no code: %v %v", err, stepStatuses(report))
	}
	for _, s := range report.Steps {
		if s.Status != CheckSkip {
			t.Errorf("%s is %s, want skip", s.Step, s.Status)
		}
	}
	if calls := f.calls(t); len(calls) != 0 {
		t.Fatalf("uv ran for a page with no code: %v", argv(calls))
	}

	// A page that brings pyproject.toml has code to check. The skill rule is for an app with a tool or a service.
	withCode := withFile(withFile(pageFiles(), "pyproject.toml", "[project]\nname = \"notes\"\nversion = \"0.1.0\"\n"), "tests/test_notes.py", "def test_notes():\n    assert True\n")
	report, err = c.Check(context.Background(), writeBundle(t, withCode), "notes", m, CheckRun{})
	if err != nil || !report.Passed || len(report.Steps) != uvSteps {
		t.Fatalf("the check of a page with code: %v %v", err, stepStatuses(report))
	}
	if calls := f.calls(t); len(calls) != len(checkArgv) {
		t.Fatalf("uv calls: %v", argv(calls))
	}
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
	for _, file := range []string{"", "deno.json", "package-lock.json"} {
		files, status := mapFS(bunFiles()), CheckPass
		if file != "" {
			with(files, file, "{}")
			status = CheckFail
		}
		if r := c.bundleStep(files, shopName, bun); r.Status != status || file != "" && r.Output != file+": is not admitted; package.json and bun.lock hold each dependency of an app" {
			t.Errorf("Bun %q: %s %q", file, r.Status, r.Output)
		}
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

// TestColorLines proves which styles hold a fixed color, and the line of each.
func TestColorLines(t *testing.T) {
	t.Parallel()
	m := Manifest{Entry: "web/index.html", Data: DataSpec{Serve: []string{"files/"}}}
	line := func(file string, n int, text string) string {
		return fmt.Sprintf("web/%s:%d: a fixed color %q; use a var(--t-…) token", file, n, text)
	}
	for _, tc := range []struct {
		name, file, body string
		want             []string
	}{
		{"hex", "a.css", "p {\n  color: #fff;\n}", []string{line("a.css", 2, "#fff")}},
		{"a function", "a.css", "p { background: rgb(0 0 0) }", []string{line("a.css", 1, "rgb(0 0 0)")}},
		{"a name", "a.css", "a:hover { color: red !important }", []string{line("a.css", 1, "red")}},
		{"a custom property", "a.css", ":root { --bg: oklch(1 0 90) }", []string{line("a.css", 1, "oklch(1 0 90)")}},
		{"a mix", "a.css", "p { border: 1px solid color-mix(in oklch, White 50%, var(--t-border)) }", []string{line("a.css", 1, "White")}},
		{"a fallback", "a.css", "p { border-color: var(--t-border, #333); color: var(--t-foreground, rgb(1 2 3)) }", nil},
		{"the fallback of another variable", "a.css", "p { color: var(--mine, #333) }", []string{line("a.css", 1, "#333")}},
		{"keywords", "a.css", "p { color: currentColor; background: transparent; fill: inherit; white-space: nowrap; color: var(--t-red) }", nil},
		{"no value", "a.css", "#add, #bad:hover { margin: 0 } /* color: #000 */\n@media (max-width: 1px) { p::after { content: \"#fff red\"; background: url(#add) } }", nil},
		{"a style block and an attribute", "a.html", "<p>\n<style>\np { color: hsl(0 0% 0%) }\n</style>\n<p style=\"color:#000\">", []string{line("a.html", 3, "hsl(0 0% 0%)"), line("a.html", 5, "#000")}},
		{"a script and text", "a.html", "<script>const c = \"color: #fff\";</script><p>color: red</p>", nil},
		{"a React build", "__build/app.css", "p { color: #fff }", nil},
		{"served data", "files/a.css", "p { color: #fff }", nil},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			fsys := mapFS(map[string]string{"web/" + tc.file: tc.body, "src/a.css": "p { color: #fff }"})
			if got := colorLines(fsys, "", m); !slices.Equal(got, tc.want) {
				t.Fatalf("got %q, want %q", got, tc.want)
			}
		})
	}
}

// TestRenameSkill proves that renameSkill replaces only the name line of the
// first front matter block, keeps every other byte, and refuses a file that
// names another app or has no front matter.
func TestRenameSkill(t *testing.T) {
	t.Parallel()
	const from, to = "designs", "designer"
	for _, c := range []struct {
		name string
		raw  string
		want string
		ok   bool
	}{
		{"plain line", "---\nname: designs\ndescription: Make a design.\n---\n\nUse the tool.\n",
			"---\nname: designer\ndescription: Make a design.\n---\n\nUse the tool.\n", true},
		{"quoted value", "---\nname: \"designs\"\ndescription: Make a design.\n---\n",
			"---\nname: \"designer\"\ndescription: Make a design.\n---\n", true},
		{"single-quoted value", "---\nname: 'designs'\n---\n", "---\nname: 'designer'\n---\n", true},
		{"other keys kept", "---\ndescription: Make a design.\nname: designs\nversion: 2\n---\n\nBody.\n",
			"---\ndescription: Make a design.\nname: designer\nversion: 2\n---\n\nBody.\n", true},
		{"name not from", "---\nname: notes\n---\n", "---\nname: notes\n---\n", false},
		{"no front matter", "# Designs\n\nname: designs\n", "# Designs\n\nname: designs\n", false},
		{"name line in the body", "---\ndescription: A page.\n---\nname: designs\n", "---\ndescription: A page.\n---\nname: designs\n", false},
		{"name line in the body kept", "---\nname: designs\ndescription: A page.\n---\nname: designs\n",
			"---\nname: designer\ndescription: A page.\n---\nname: designs\n", true},
	} {
		t.Run(c.name, func(t *testing.T) {
			got, ok := renameSkill([]byte(c.raw), from, to)
			if ok != c.ok || string(got) != c.want {
				t.Errorf("renameSkill = %q, %v; want %q, %v", got, ok, c.want, c.ok)
			}
		})
	}
}

func TestCheckerParallelLimit(t *testing.T) {
	m := mustManifest(t, designsManifest)
	c, f := newChecker(t, CheckOptions{Parallel: 1})
	f.hold()
	defer f.release() // lets the held call end, when the test fails before it
	dirs := []string{writeBundle(t, checkFiles()), writeBundle(t, checkFiles()), writeBundle(t, checkFiles())}
	results := make(chan error, len(dirs))
	for _, dir := range dirs {
		go func() { // ends when the check returns; the test reads results
			_, err := c.Check(context.Background(), dir, "designs", m, CheckRun{})
			results <- err
		}()
	}
	waittest.Until(t, "the first step of the first check", func() bool { return len(f.calls(t)) == 1 })
	quiet(300 * time.Millisecond)
	if got := len(f.calls(t)); got != 1 {
		t.Fatalf("%d steps ran while the first one was held; Parallel is 1", got)
	}
	f.release()
	for range dirs {
		if err := <-results; err != nil {
			t.Fatal(err)
		}
	}
	if calls := f.calls(t); len(calls) != len(dirs)*len(checkArgv) {
		t.Fatalf("%d calls of uv, want %d", len(calls), len(dirs)*len(checkArgv))
	}
	// Each call began after the call before it ended.
	var running int
	for _, mk := range f.marks(t) {
		switch mk.kind {
		case "begin":
			if running != 0 {
				t.Fatalf("the process %d began while another call of uv ran", mk.pid)
			}
			running = mk.pid
		case "end":
			if running != mk.pid {
				t.Fatalf("the process %d ended, but the call in flight is %d", mk.pid, running)
			}
			running = 0
		}
	}
	if running != 0 {
		t.Fatalf("the call %d never ended", running)
	}
}

const denoCheckManifest = `{"schema":"trebi-app/1","kind":"app","title":"Shop","entry":"web/index.html","runtime":{"deno":{}},
	"tools":[{"name":"shop","script":"src/cli.ts","description":"Shop"}],"service":{"script":"src/server.ts"}}`

const bunCheckManifest = `{"schema":"trebi-app/1","kind":"app","title":"Shop","entry":"web/index.html","runtime":{"bun":{}},
	"tools":[{"name":"shop","script":"src/cli.ts","description":"Shop"}],"service":{"script":"src/server.ts"}}`

const denoCheckConfig = `{"compilerOptions":{"lib":["esnext","dom","dom.iterable","dom.asynciterable"],"strict":true},"lint":{"rules":{"include":["explicit-function-return-type","explicit-module-boundary-types"]}}}`

func TestDenoCheckPlan(t *testing.T) {
	t.Parallel()
	const (
		bundle  = "bundle"
		lock    = "lock install --frozen --config=deno.json --lock=deno.lock --entrypoint src/cli.ts "
		rules   = "format fmt --check;lint lint --rules-include=no-console;types check --frozen --lock=deno.lock;tests test --no-prompt --frozen --cached-only --lock=deno.lock --allow-read=/b"
		page    = "page bundle --frozen --lock=deno.lock --platform browser --minify web/src/main.ts =web/app.js"
		health  = "health"
		render  = "render"
		service = "src/server.ts "
	)
	both := mustManifest(t, denoCheckManifest)
	tools := both
	tools.Service = nil
	for _, tc := range []struct {
		name  string
		m     Manifest
		files fstest.MapFS
		want  []string
	}{
		{"a service with a page", both, fstest.MapFS{"web/src/main.ts": {}},
			[]string{bundle, lock + service + "web/src/main.ts", rules, page, health, render}},
		{"no page", both, fstest.MapFS{}, []string{bundle, lock + "src/server.ts", rules, health, render}},
		{"tools only", tools, fstest.MapFS{}, []string{bundle, strings.TrimSpace(lock), rules, render}},
	} {
		var got []string
		for _, cmd := range (*Deno)(nil).checkPlan(tc.files, "/b", tc.m) {
			line := strings.TrimSpace(string(cmd.step) + " " + strings.Join(cmd.args, " "))
			if cmd.compare != "" {
				line += " =" + cmd.compare
			}
			got = append(got, line)
		}
		if want := strings.Join(tc.want, ";"); strings.Join(got, ";") != want {
			t.Errorf("%s:\n got %s\nwant %s", tc.name, strings.Join(got, ";"), want)
		}
	}
}

func TestBunCheckPlan(t *testing.T) {
	t.Parallel()
	lint := " --config=" + filepath.Join(home.BunDir(), "lint.json")
	const (
		lock  = "lock install --config=/dev/null --no-env-file --ignore-scripts --no-progress --frozen-lockfile"
		form  = "format fmt --no-script --no-config --no-editorconfig --ignore-path=/dev/null --print-width=100 --ignore-pattern trebi-app/** --ignore-pattern web/app.js --ignore-pattern api.json --check"
		rest  = " --no-inline-config --max-warnings=0 --ignore-path=/dev/null --ignore-pattern node_modules/** --ignore-pattern trebi-app/** --ignore-pattern web/app.js"
		types = "types check --no-script --module preserve --moduleResolution bundler --allowImportingTsExtensions --noEmit --strict --noUncheckedIndexedAccess --types node --lib esnext,dom,dom.iterable,dom.asynciterable "
		tests = "tests test --config=/dev/null --no-env-file --no-install --no-macros ./tests"
		page  = "page build --no-macros --target=browser --minify web/src/main.ts =web/app.js --outfile="
	)
	rules := []string{"bundle", lock, form, "lint lint --no-script" + lint + rest}
	both := mustManifest(t, bunCheckManifest)
	tools := both
	tools.Service = nil
	for _, tc := range []struct {
		name  string
		m     Manifest
		files map[string]string
		want  []string
	}{
		{"a service with a page", both, map[string]string{"web/src/main.ts": "", "src/server.ts": "", "src/a/b.ts": "", "tests/shop_test.ts": "", "src/notes.md": ""},
			[]string{types + "src/a/b.ts src/server.ts tests/shop_test.ts web/src/main.ts", tests, page, "health", "render"}},
		{"tools only", tools, map[string]string{"src/cli.ts": ""}, []string{types + "src/cli.ts", tests, "render"}},
	} {
		var got []string
		for _, cmd := range (*Bun)(nil).checkPlan(mapFS(tc.files), "/b", tc.m) {
			line := strings.TrimSpace(string(cmd.step) + " " + strings.Join(cmd.args, " "))
			if cmd.compare != "" {
				line += " =" + cmd.compare + " " + cmd.out
			}
			got = append(got, line)
		}
		if want := strings.Join(append(slices.Clone(rules), tc.want...), ";"); strings.Join(got, ";") != want {
			t.Errorf("%s:\n got %s\nwant %s", tc.name, strings.Join(got, ";"), want)
		}
	}
}

func TestCheckerDenoAllPass(t *testing.T) {
	c, f := newDenoChecker(t)
	dir := writeBundle(t, denoFiles())
	report, err := c.Check(context.Background(), dir, shopName, mustManifest(t, denoCheckManifest), CheckRun{})
	want := []string{"bundle pass", "lock pass", "format pass", "lint pass", "types pass", "tests pass", "page pass", "health pass", "render skip"}
	if got := stepStatuses(report); err != nil || !slices.Equal(got, want) {
		t.Fatalf("the check: %v\n%s", err, reportText(report))
	}
	// The first call warms the page build tool.
	calls := f.all(t)
	verbs := make([]string, len(calls))
	for i, call := range calls {
		verbs[i], _, _ = strings.Cut(call, " ")
	}
	if got := strings.Join(verbs, " "); got != "bundle install fmt lint check test bundle run" {
		t.Fatalf("the calls of Deno: %s", got)
	}
	if cmd := report.Steps[1].Command; !strings.HasPrefix(cmd, "deno install --frozen ") {
		t.Errorf("the command of the lock step: %s", cmd)
	}
	if cmd := lastStep(report).Command; !strings.HasPrefix(cmd, "deno run --no-prompt --cached-only ") {
		t.Errorf("the command of the health step: %s", cmd)
	}
}

func TestCheckerDenoStopsAtFirstFailure(t *testing.T) {
	m := mustManifest(t, denoCheckManifest)
	for i, step := range []CheckStep{StepLock, StepFormat, StepLint, StepTypes, StepTests, StepPage} {
		c, _ := newDenoChecker(t)
		dir := writeBundle(t, withFile(denoFiles(), "tests/FAKE_FAIL", string(step)+"\n"))
		report, err := c.Check(context.Background(), dir, shopName, m, CheckRun{})
		var chk *CheckError
		failed, ok := report.Failed()
		if !errors.As(err, &chk) || !ok || failed.Step != step || failed.ExitCode != 1 || len(report.Steps) != i+2 {
			t.Errorf("%s: %v %v\n%s", step, err, stepStatuses(report), reportText(report))
		}
	}
}

func TestCheckerPageCompare(t *testing.T) {
	m, bun := mustManifest(t, denoCheckManifest), mustManifest(t, bunCheckManifest)
	m.Service, bun.Service = nil, nil
	missing := denoFiles()
	delete(missing, "web/app.js")
	for _, tc := range []struct {
		name  string
		m     Manifest
		files map[string]string
		want  CheckStatus
	}{
		{"equal bytes", m, denoFiles(), CheckPass},
		{"other bytes", m, withFile(denoFiles(), "web/app.js", "stale\n"), CheckFail},
		{"no file", m, missing, CheckFail},
		{"equal bytes of Bun", bun, bunFiles(), CheckPass},
		{"other bytes of Bun", bun, withFile(bunFiles(), "web/app.js", "stale\n"), CheckFail},
	} {
		c, _ := newDenoChecker(t)
		report, _ := c.Check(context.Background(), writeBundle(t, tc.files), shopName, tc.m, CheckRun{})
		last := lastStep(report)
		if last.Step != StepPage || last.Status != tc.want || (tc.want == CheckFail && last.Output != stalePage) {
			t.Errorf("%s:\n%s", tc.name, reportText(report))
		}
	}
}

func TestBundleStepDeno(t *testing.T) {
	t.Parallel()
	m := mustManifest(t, denoCheckManifest)
	c := NewChecker(Toolchains{}, nil, CheckOptions{})
	config := func(body string) fstest.MapFS { return with(mapFS(denoFiles()), "deno.json", body) }
	for _, tc := range []struct {
		name  string
		files fstest.MapFS
		want  string // the one line of the output; "" when the bundle passes
	}{
		{"a good bundle", mapFS(denoFiles()), ""},
		{"no test", without(mapFS(denoFiles()), "tests/shop_test.ts"), "tests/*_test.ts: the bundle has no test"},
		{"a utils module", with(mapFS(denoFiles()), "src/utils.ts", ""), "src/utils.ts:"},
		{"package.json", with(mapFS(denoFiles()), "package.json", "{}"), "package.json:"},
		{"pyproject.toml", with(mapFS(denoFiles()), "pyproject.toml", ""), "pyproject.toml: is not admitted; deno.json holds"},
		{"strict false", config(strings.Replace(denoCheckConfig, `"strict":true`, `"strict":false`, 1)), `"compilerOptions.strict" must not be false`},
		{"an excluded rule", config(strings.Replace(denoCheckConfig, `"include"`, `"exclude":["no-explicit-any"],"include"`, 1)), "must not name no-explicit-any"},
		{"no-console off", config(strings.Replace(denoCheckConfig, `"include"`, `"exclude":["no-console"],"include"`, 1)), "must not name no-console"},
		{"a missing rule", config(strings.Replace(denoCheckConfig, `"explicit-function-return-type",`, "", 1)), "must name explicit-function-return-type"},
		{"a migration gap", with(mapFS(denoFiles()), "migrations/002_b.sql", ""), "migrations/002_b.sql: its number is not 001"},
		{"no lib", config(strings.Replace(denoCheckConfig, `"lib":["esnext","dom","dom.iterable","dom.asynciterable"],`, "", 1)), `"compilerOptions.lib" must name no Deno library`},
		{"a Deno lib", config(strings.Replace(denoCheckConfig, `"esnext"`, `"deno.window"`, 1)), `"compilerOptions.lib" must name no Deno library`},
		{"a member with a lib", with(mapFS(denoFiles()), "web/deno.json", `{"compilerOptions":{"lib":["deno.window"]}}`), `web/deno.json: remove "compilerOptions"`},
		{"a member with lint", with(mapFS(denoFiles()), "src/deno.json", `{"lint":{"exclude":["."]}}`), `src/deno.json: remove "lint"`},
		{"a jsonc config", with(mapFS(denoFiles()), "web/deno.jsonc", "{}"), "web/deno.jsonc: is not admitted"},
		{"a member with imports", with(mapFS(denoFiles()), "web/deno.json", `{"imports":{}}`), ""},
		{"the generated files excluded", config(strings.Replace(denoCheckConfig, `"rules"`, `"exclude":["trebi-app/","./web/app.js"],"rules"`, 1)), ""},
		{"a lint exclude", config(strings.Replace(denoCheckConfig, `"rules"`, `"exclude":["src/"],"rules"`, 1)), `"exclude" must name only`},
		{"a lint include", config(strings.Replace(denoCheckConfig, `"rules"`, `"include":["web/"],"rules"`, 1)), `"lint.include" is not admitted`},
		{"no recommended rules", config(strings.Replace(denoCheckConfig, `"include"`, `"tags":[],"include"`, 1)), `"lint.rules.tags" must name recommended`},
		{"a Deno reference", with(mapFS(denoFiles()), "src/cli.ts", "/// <reference lib=\"deno.ns\" />\n"), "src/cli.ts: remove"},
	} {
		r := c.bundleStep(tc.files, shopName, m)
		if tc.want == "" && r.Status != CheckPass || tc.want != "" && (r.Status != CheckFail || !strings.Contains(r.Output, tc.want) || strings.Contains(r.Output, "\n")) {
			t.Errorf("%s: %s %q, want %q", tc.name, r.Status, r.Output, tc.want)
		}
	}
}

func TestCheckerFix(t *testing.T) {
	uv, f := newChecker(t, CheckOptions{})
	m := mustManifest(t, designsManifest)
	if _, err := uv.Fix(context.Background(), writeBundle(t, checkFiles()), m); err != nil {
		t.Fatal(err)
	}
	want := [][]string{{"run", "--frozen", "ruff", "format"}, {"run", "--frozen", "ruff", "check", "--fix"}}
	if got := argv(f.calls(t)); !sameArgv(got, want) {
		t.Fatalf("the calls of uv: %v", got)
	}

	deno, d := newDenoChecker(t)
	dir := writeBundle(t, withFile(denoFiles(), "tests/FAKE_FAIL", "page\n"))
	fixed, err := deno.Fix(context.Background(), dir, mustManifest(t, denoCheckManifest))
	if err != nil {
		t.Fatal(err)
	}
	got := make([]string, len(fixed))
	for i, r := range fixed {
		got[i] = r.Command + " " + string(r.Status)
	}
	wantFix := []string{"deno fmt pass", "deno lint --fix pass",
		"deno bundle --frozen --lock=deno.lock --platform browser --minify -o web/app.js web/src/main.ts fail"}
	if !slices.Equal(got, wantFix) || len(d.all(t)) != 4 {
		t.Fatalf("the fix of Deno: %q %q", got, d.all(t))
	}
}

// TestCheckNoConsole proves that each runtime refuses print and console on the command line, and says what to use.
func TestCheckNoConsole(t *testing.T) {
	uv, _ := newChecker(t, CheckOptions{})
	deno, _ := newDenoChecker(t)
	for _, tc := range []struct {
		c            *Checker
		name, raw    string
		files        map[string]string
		output, args string
	}{
		{uv, "designs", designsManifest, checkFiles(), "T201 `print` found", "--extend-select T20"},
		{deno, shopName, denoCheckManifest, denoFiles(), "error[no-console]", "--rules-include=explicit-function-return-type,explicit-module-boundary-types,no-console"},
	} {
		files := withFile(withFile(tc.files, "tests/FAKE_FAIL", "lint\n"), "tests/FAKE_OUTPUT", tc.output+"\n")
		report, _ := tc.c.Check(context.Background(), writeBundle(t, files), tc.name, mustManifest(t, tc.raw), CheckRun{})
		failed, ok := report.Failed()
		if !ok || failed.Step != StepLint || !strings.HasSuffix(failed.Command, tc.args) || !strings.HasPrefix(failed.Output, useLog+"\n") {
			t.Errorf("%s:\n%s", tc.name, reportText(report))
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

// seedProber keeps the seed of the last probe.
type seedProber struct{ seed string }

func (p *seedProber) Probe(_ context.Context, _ string, _ App, seed string, _ func(context.Context, string, string) error) ([]byte, error) {
	p.seed = seed
	return nil, nil
}

// apiProber is a service that lists doc, or answers 404 when doc is empty.
type apiProber struct{ doc string }

func (p *apiProber) Probe(ctx context.Context, _ string, a App, _ string, while func(context.Context, string, string) error) ([]byte, error) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if p.doc == "" || r.URL.Path != appBase(a.Name)+"_trebi/operations" {
			w.WriteHeader(http.StatusNotFound)
			return
		}
		_, _ = io.WriteString(w, p.doc)
	}))
	defer srv.Close()
	return nil, while(ctx, strings.TrimPrefix(srv.URL, "http://"), "")
}

func TestCheckAPICompare(t *testing.T) {
	f := newFakeDeno(t)
	p := &apiProber{}
	c := NewChecker(Toolchains{Deno: NewDeno(f, filepath.Join(t.TempDir(), "deno"))}, p, CheckOptions{})
	m := mustManifest(t, denoCheckManifest)
	dir := writeBundle(t, denoFiles())
	const added = `{"openapi":"3.1.0","paths":{"/x":{"get":{"operationId":"new_x","summary":"New"}}}}`
	for _, tc := range []struct {
		name, live string
		want       []string
	}{
		{"equal", "{ \"paths\": {}, \"openapi\": \"3.1.0\" }", nil},
		{"a new route", added, []string{"trebi app spec", "new_x"}},
		{"no list", "", []string{"Use the route helper of trebi-app."}},
	} {
		p.doc = tc.live
		report, err := c.Check(context.Background(), dir, shopName, m, CheckRun{})
		last := lastStep(report)
		if last.Step != StepHealth || (err == nil) != (tc.want == nil) {
			t.Fatalf("%s: %v\n%s", tc.name, err, reportText(report))
		}
		for _, want := range tc.want {
			if !strings.Contains(last.Output, want) {
				t.Errorf("%s: %q does not hold %q", tc.name, last.Output, want)
			}
		}
	}
}

func TestCheckSeedDB(t *testing.T) {
	f := newFakeUV(t)
	p := &seedProber{}
	c := NewChecker(Toolchains{UV: NewUV(f.dir, home.UVCacheDir(), home.UVPythonDir())}, p, CheckOptions{})
	m := mustManifest(t, shopManifest)
	if _, err := c.Check(context.Background(), writeBundle(t, shopCheckFiles()), "shop", m, CheckRun{SeedDB: "seed.db"}); err != nil || p.seed != "seed.db" {
		t.Fatal(p.seed, err)
	}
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

// With a service, the render step runs while the service of the health step runs.
func TestCheckerRenderWithService(t *testing.T) {
	f := newFakeUV(t)
	browser := &fakeInspector{}
	files := shopCheckFiles()
	c := NewChecker(Toolchains{UV: NewUV(f.dir, home.UVCacheDir(), home.UVPythonDir())}, &apiProber{doc: files[apiFile]}, CheckOptions{Render: testRenderer(t, browser)})
	report, err := c.Check(context.Background(), writeBundle(t, files), shopName, mustManifest(t, shopManifest), CheckRun{Out: t.TempDir()})
	if err != nil || report.Render == nil || len(browser.runs) != 2 || lastStep(report).Step != StepRender || lastStep(report).Status != CheckPass {
		t.Fatalf("the check of a service app: %v\n%s", err, reportText(report))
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

// denoFiles is a Deno bundle of the app shop that passes each rule of the bundle step. Its web/app.js is the build of the fake.
func denoFiles() map[string]string {
	return map[string]string{
		"web/index.html":     "<!doctype html><title>Shop</title>",
		"web/src/main.ts":    "export {};\n",
		"web/app.js":         "built\n",
		"api.json":           emptyAPI,
		"deno.json":          denoCheckConfig,
		"deno.lock":          `{"version":"5"}`,
		"src/cli.ts":         "export {};\n",
		"src/server.ts":      "export {};\n",
		"tests/shop_test.ts": "export {};\n",
		"skill/SKILL.md":     "---\nname: shop\ndescription: Keep a list.\n---\n\nUse the shop tool.\n",
	}
}

// newDenoChecker makes the checker on the fake Deno. The supervisor is its prober.
func newDenoChecker(t *testing.T) (*Checker, *fakeDeno) {
	t.Helper()
	f := newFakeDeno(t)
	f.serve(t)
	tc := Toolchains{Deno: NewDeno(f, filepath.Join(t.TempDir(), "deno")), Bun: NewBun(f, filepath.Join(t.TempDir(), "bun"))}
	return NewChecker(tc, NewSupervisor(nil, nil, tc, nil, nil, testSupOptions()), CheckOptions{}), f
}

// lastStep is the last step of a report.
func lastStep(r CheckReport) CheckResult {
	// A skip of the render step at the end does not count.
	if last := r.Steps[len(r.Steps)-1]; last.Step != StepRender || last.Status != CheckSkip {
		return last
	}
	return r.Steps[len(r.Steps)-2]
}

// bunFiles is denoFiles on Bun.
func bunFiles() map[string]string {
	files := withoutFile(withoutFile(denoFiles(), "deno.json"), "deno.lock")
	return withFile(withFile(files, "package.json", "{}"), "bun.lock", `{"packages":{}}`)
}
