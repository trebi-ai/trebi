package apps

import (
	"bytes"
	"cmp"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"io/fs"
	"log/slog"
	"maps"
	"os"
	"os/exec"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/BurntSushi/toml"
	"github.com/adrg/frontmatter"
	"gopkg.in/yaml.v3"

	"github.com/trebi-ai/trebi/internal/artifacts"
	"github.com/trebi-ai/trebi/internal/connectors/protocol"
	"github.com/trebi-ai/trebi/internal/home"
)

// CheckStep is one step of the check of an app version.
type CheckStep string

// CheckStatus is the result of one step of a check.
type CheckStatus string

// CheckResult is one step of a check. Output holds the first 16 KiB of the output of the command.
type CheckResult struct {
	Step     CheckStep   `json:"step"`
	Status   CheckStatus `json:"status"`
	Command  string      `json:"command,omitempty"`
	ExitCode int         `json:"exit_code"`
	Output   string      `json:"output,omitempty"`
	TookMS   int64       `json:"took_ms"`
}

// CheckReport is the result of one check. Steps holds the steps in the order of the check, and it stops at the step that failed. With Reused, Steps holds the bundle step only.
type CheckReport struct {
	Passed bool          `json:"passed"`
	Steps  []CheckResult `json:"steps"`
	TookMS int64         `json:"took_ms"`
	Reused bool          `json:"reused,omitempty"`
}

// CheckError is a check that failed. Report holds each step that ran.
type CheckError struct{ Report CheckReport }

// CheckOptions holds the limits of a check. The zero value gives the defaults.
type CheckOptions struct {
	// Timeout is the limit of all steps of one check.
	Timeout time.Duration
	// HealthWait is how long the health step waits for the answer of the service.
	HealthWait time.Duration
	// Parallel is how many checks run at one time.
	Parallel int
	// Now is the clock of a check. Nil is time.Now.
	Now func() time.Time
}

// healthProber starts the service of an app for the health step, asks its health path, and stops the service. *Supervisor implements it.
type healthProber interface {
	Probe(ctx context.Context, dir string, a App) ([]byte, error)
}

// checkCommand is one step of the plan of a check: the step, and the arguments of uv. The bundle step and the health step run no command of uv.
type checkCommand struct {
	step CheckStep
	args []string
}

// checkBundle is the bundle of one check: its folder, its files, the name of the app, and its manifest.
type checkBundle struct {
	dir  string
	fsys fs.FS
	name string
	m    Manifest
}

// Checker runs the check of an app version: the rules of the bundle files, then the commands of uv, then the health of a service. At most CheckOptions.Parallel checks run at one time. It keeps the keys of the checks that passed in this process.
type Checker struct {
	uv     *UV
	probe  healthProber
	sem    chan struct{}
	opts   CheckOptions
	log    *slog.Logger
	memory checkMemory
}

// checkMemory keeps the keys of the checks that passed in this process, at most passedChecks; the oldest goes first.
type checkMemory struct {
	mu   sync.Mutex
	keys []string
}

// passed reports whether the key is in the memory.
func (m *checkMemory) passed(key string) bool {
	m.mu.Lock()
	defer m.mu.Unlock()
	return slices.Contains(m.keys, key)
}

// add keeps the key in the memory. An empty key is not kept.
func (m *checkMemory) add(key string) {
	if key == "" {
		return
	}
	m.mu.Lock()
	defer m.mu.Unlock()
	if slices.Contains(m.keys, key) {
		return
	}
	if len(m.keys) >= passedChecks {
		m.keys = m.keys[len(m.keys)-passedChecks+1:]
	}
	m.keys = append(m.keys, key)
}

// The steps of a check, in the order of the check.
const (
	StepBundle CheckStep = "bundle"
	StepLock   CheckStep = "lock"
	StepSync   CheckStep = "sync"
	StepFormat CheckStep = "format"
	StepLint   CheckStep = "lint"
	StepTypes  CheckStep = "types"
	StepTests  CheckStep = "tests"
	StepHealth CheckStep = "health"
)

// The results of one step of a check. A step that does not apply to an app is skip.
const (
	CheckPass    CheckStatus = "pass"
	CheckFail    CheckStatus = "fail"
	CheckSkip    CheckStatus = "skip"
	CheckTimeout CheckStatus = "timeout"
)

// Limits, names, and texts of a check.
const (
	defaultCheckTimeout = 10 * time.Minute
	defaultHealthWait   = 30 * time.Second
	defaultParallel     = 2
	// checkOutput is the most output of one step that a result keeps.
	checkOutput = 16 << 10
	// passedChecks is the most keys of passed checks that one Checker keeps.
	passedChecks = 64
	// checkField starts the field of a failed step: check.<step>.
	checkField = "check."
	// killed is the exit code of a command that a signal ended.
	killed = -1

	testsGlob     = "tests/test_*.py"
	migrationsDir = "migrations"
	srcFolder     = "src"
	projectFile   = "pyproject.toml"
	// timeoutNote ends the message of a step that timed out.
	timeoutNote = "This step did not end in time."
)

var (
	_ healthProber = (*Supervisor)(nil)

	// migrationName is the name of a file of migrations: three digits, an underscore, and a lower-case name.
	migrationName = regexp.MustCompile(`^[0-9]{3}_[a-z0-9_]+\.sql$`)
)

// checkCommands is the plan of a check: each step in its order.
var checkCommands = []checkCommand{ //nolint:gochecknoglobals // the static plan of a check, never mutated
	{StepBundle, nil},
	{StepLock, []string{"lock", "--check"}},
	{StepSync, []string{"sync", "--frozen"}},
	{StepFormat, []string{"run", "--frozen", "ruff", "format", "--check"}},
	{StepLint, []string{"run", "--frozen", "ruff", "check"}},
	{StepTypes, []string{"run", "--frozen", "ty", "check"}},
	{StepTests, []string{"run", "--frozen", "pytest", "-q"}},
	{StepHealth, nil},
}

// NewChecker makes the checker. uv is the runtime of uv. probe starts the service for the health step, and nil skips the step.
func NewChecker(uv *UV, probe healthProber, o CheckOptions) *Checker {
	o = o.withDefaults()
	return &Checker{
		uv:    uv,
		probe: probe,
		sem:   make(chan struct{}, o.Parallel),
		opts:  o,
		log:   slog.Default().With("source", "apps"),
	}
}

// Check runs the check of the bundle in dir. name is the name of the app. The steps run in the order of the plan and stop at the first failure. A bundle with no tool, no service, and no pyproject.toml passes, and each step is skip. A check waits for a free slot of Parallel within Timeout. Errors: *CheckError (a step failed or timed out), the end of the context of the caller (or no free slot within Timeout), artifacts.ErrNoUV.
func (c *Checker) Check(ctx context.Context, dir, name string, m Manifest) (CheckReport, error) {
	start := c.opts.Now()
	report := CheckReport{Passed: true}
	if _, err := os.Stat(dir); err != nil {
		return report, err
	}
	b := checkBundle{dir: dir, fsys: os.DirFS(dir), name: name, m: m}
	if !m.HasCode() {
		if _, err := fs.Stat(b.fsys, projectFile); errors.Is(err, fs.ErrNotExist) {
			return c.skipped(start), nil
		}
	}
	if c.uv == nil {
		return report, artifacts.ErrNoUV
	}
	caller := ctx
	ctx, cancel := context.WithTimeout(ctx, c.opts.Timeout)
	defer cancel()
	select {
	case c.sem <- struct{}{}:
		defer func() { <-c.sem }()
	case <-ctx.Done():
		return report, ctx.Err()
	}
	for _, cmd := range checkCommands {
		r, err := c.step(ctx, b, cmd)
		report.Steps = append(report.Steps, r)
		c.log.DebugContext(ctx, "app check step", "name", name, "step", r.Step, "status", r.Status, "took_ms", r.TookMS)
		if err := caller.Err(); err != nil {
			return report, err // the caller ended the check
		}
		if err == nil && !r.failed() {
			continue
		}
		report.Passed, report.TookMS = false, c.took(start)
		if err != nil {
			return report, err
		}
		return report, &CheckError{Report: report}
	}
	report.TookMS = c.took(start)
	return report, nil
}

// CheckSave runs the check of a save. When key is not empty and a check of the same key passed in this process, it runs only the bundle step and sets Reused. Else it runs Check, and keeps key after a full pass. Errors: *CheckError, the errors of Check.
func (c *Checker) CheckSave(ctx context.Context, dir, name string, m Manifest, key string) (CheckReport, error) {
	if key == "" || !c.memory.passed(key) {
		report, err := c.Check(ctx, dir, name, m)
		if err == nil && report.Passed {
			c.memory.add(key)
		}
		return report, err
	}
	start := c.opts.Now()
	report := CheckReport{Passed: true, Reused: true}
	if _, err := os.Stat(dir); err != nil {
		return report, err
	}
	b := checkBundle{dir: dir, fsys: os.DirFS(dir), name: name, m: m}
	r := c.bundleStep(b.fsys, b.name, b.m)
	report.Steps = []CheckResult{r}
	c.log.DebugContext(ctx, "app check step", "name", name, "step", r.Step, "status", r.Status, "took_ms", r.TookMS)
	report.TookMS = c.took(start)
	if err := ctx.Err(); err != nil {
		return report, err
	}
	if r.failed() {
		report.Passed = false
		return report, &CheckError{Report: report}
	}
	return report, nil
}

// codeKey is the key of the code of a bundle: sha256 in hex over the format tag "code/1", the app name, and the sum of each file that the code can read. It leaves out the files under WebRoot() that are not Python. It gives "" for nil sums, an empty WebRoot(), or a WebRoot() in or above src/, tests/, migrations/, or the skill folder.
func (m Manifest) codeKey(name string, sums map[string]string) string {
	root := m.WebRoot()
	if sums == nil || root == "" {
		return ""
	}
	skill := strings.TrimSuffix(cmp.Or(m.Skill, defaultSkill), "/") + "/"
	for _, folder := range []string{srcFolder + "/", "tests/", migrationsDir + "/", skill} {
		if strings.HasPrefix(root, folder) || strings.HasPrefix(folder, root) {
			return ""
		}
	}
	h := sha256.New()
	h.Write([]byte("code/1\x00" + name))
	for _, p := range slices.Sorted(maps.Keys(sums)) {
		if strings.HasPrefix(p, root) && !strings.HasSuffix(p, ".py") &&
			!strings.HasSuffix(p, ".pyi") && !strings.HasSuffix(p, ".ipynb") {
			continue
		}
		h.Write([]byte("\x00" + p + "\x00" + sums[p]))
	}
	return hex.EncodeToString(h.Sum(nil))
}

// step runs one step of the plan. The health step is skip when the app has no service or the checker has no prober. Errors: artifacts.ErrNoUV, and a command that does not start.
func (c *Checker) step(ctx context.Context, b checkBundle, cmd checkCommand) (CheckResult, error) {
	switch cmd.step {
	case StepBundle:
		return c.bundleStep(b.fsys, b.name, b.m), nil
	case StepHealth:
		if b.m.Service == nil || c.probe == nil {
			r := c.result(StepHealth, c.opts.Now())
			r.Status = CheckSkip
			return r, nil
		}
		return c.health(ctx, b.dir, b.name, b.m), nil
	default:
		return c.commandStep(ctx, b, cmd)
	}
}

// bundleStep is the static step: it reads the files of the bundle and runs no command. Each line of the output names the file of one failure.
func (c *Checker) bundleStep(fsys fs.FS, name string, m Manifest) CheckResult {
	start := c.opts.Now()
	r := c.result(StepBundle, start)
	rules := []func(fs.FS, string, Manifest) []string{skillLines, testLines, migrationLines, dependencyLines, moduleLines, warningLines, runtimePackageLines}
	var lines []string
	for _, rule := range rules {
		lines = append(lines, rule(fsys, name, m)...)
	}
	if len(lines) > 0 {
		r.Status, r.Output = CheckFail, strings.Join(lines, "\n")
	} else {
		_, r.Output = runtimePackage(fsys, m) // a note of a pass
	}
	return r
}

// commandStep runs one command of uv in the folder of b, with the Python of its app. A command that ends with an error gives fail, and a command that the limit of the check ends gives timeout. The result carries each failure of the command. Errors: artifacts.ErrNoUV, and a command that does not start.
func (c *Checker) commandStep(ctx context.Context, b checkBundle, cmd checkCommand) (CheckResult, error) {
	start := c.opts.Now()
	r := c.result(cmd.step, start)
	r.Command = "uv " + strings.Join(cmd.args, " ")
	run, err := c.uv.Command(b.dir, c.env(b.m.python()), cmd.args...)
	if err != nil {
		return r, err
	}
	out, err := run.Run(ctx, checkOutput)
	r.Output, r.TookMS = strings.TrimSpace(string(out)), c.took(start)
	if err == nil {
		return r, nil
	}
	var exit *exec.ExitError
	switch {
	case ctx.Err() != nil:
		r.Status, r.ExitCode = CheckTimeout, killed
	case errors.As(err, &exit):
		r.Status, r.ExitCode = CheckFail, exit.ExitCode()
	default:
		r.Status = CheckFail
		r.Output = cmp.Or(r.Output, err.Error()) // the command did not start
	}
	return r, nil
}

// health is the health step: the prober starts the service, asks its health path, and stops the service. A service that crashes gives fail, and the end of HealthWait gives timeout. The result carries the failure: the step gives no error.
func (c *Checker) health(ctx context.Context, dir, name string, m Manifest) CheckResult {
	start := c.opts.Now()
	r := c.result(StepHealth, start)
	r.Command = "uv run --frozen " + m.Service.Script
	hctx, cancel := context.WithTimeout(ctx, c.opts.HealthWait)
	defer cancel()
	out, err := c.probe.Probe(hctx, dir, App{Name: name, Manifest: m})
	r.Output, r.TookMS = strings.TrimSpace(string(out)), c.took(start)
	switch {
	case err == nil:
	case errors.Is(err, context.DeadlineExceeded):
		r.Status, r.ExitCode = CheckTimeout, killed
	default:
		r.Status = CheckFail
	}
	return r
}

// env is the environment of each command of a check: the base environment of a connector process, the PATH of this process, the cache folder of the tools, and UV_PYTHON when python is not empty. UV_PYTHON is the Python of the app, because UV_NO_CONFIG stops uv from reading .python-version. UV.Env adds the variables of uv. The environment holds no secret and no address of the daemon.
func (c *Checker) env(python string) []string {
	env := append(protocol.BaseEnv(os.Environ()), "PATH="+os.Getenv("PATH"), "XDG_CACHE_HOME="+home.AppsCacheDir())
	if python != "" {
		env = append(env, "UV_PYTHON="+python)
	}
	return env
}

// result is a step that passed. start is the time of the start of the step.
func (c *Checker) result(step CheckStep, start time.Time) CheckResult {
	return CheckResult{Step: step, Status: CheckPass, TookMS: c.took(start)}
}

// skipped is the report of a bundle with no code to check: the check passes, and each step is skip.
func (c *Checker) skipped(start time.Time) CheckReport {
	report := CheckReport{Passed: true, Steps: make([]CheckResult, 0, len(checkCommands))}
	for _, cmd := range checkCommands {
		report.Steps = append(report.Steps, CheckResult{Step: cmd.step, Status: CheckSkip})
	}
	report.TookMS = c.took(start)
	return report
}

// took is the time from start to now, in milliseconds.
func (c *Checker) took(start time.Time) int64 {
	return max(0, c.opts.Now().Sub(start).Milliseconds())
}

// Failed is the first step that failed or timed out.
func (r CheckReport) Failed() (CheckResult, bool) {
	for _, s := range r.Steps {
		if s.failed() {
			return s, true
		}
	}
	return CheckResult{}, false
}

// Error is one line: the step that failed, and the first line of its output.
func (e *CheckError) Error() string {
	r, ok := e.Report.Failed()
	if !ok {
		return "app check failed"
	}
	verb := "failed"
	if r.Status == CheckTimeout {
		verb = "timed out"
	}
	first, _, _ := strings.Cut(r.Output, "\n")
	return fmt.Sprintf("app check %s %s: %s", r.Step, verb, cmp.Or(first, "no output"))
}

// Fields is each failed step as one field error, check.<step>. The message is the output of the step. The API and the CLI show the fields.
func (e *CheckError) Fields() []artifacts.FieldError {
	var out []artifacts.FieldError
	for _, r := range e.Report.Steps {
		if r.failed() {
			out = append(out, artifacts.FieldError{Field: checkField + string(r.Step), Message: r.message()})
		}
	}
	return out
}

// failed reports whether the step failed or timed out.
func (r CheckResult) failed() bool { return r.Status == CheckFail || r.Status == CheckTimeout }

// message is the output of a failed step. A step that timed out says so, and a step with no output names its exit code.
func (r CheckResult) message() string {
	if r.Status == CheckTimeout {
		return strings.TrimSpace(r.Output + "\n" + timeoutNote)
	}
	return cmp.Or(r.Output, "exit code "+strconv.Itoa(r.ExitCode))
}

// withDefaults fills the limits that are not set.
func (o CheckOptions) withDefaults() CheckOptions {
	if o.Timeout <= 0 {
		o.Timeout = defaultCheckTimeout
	}
	if o.HealthWait <= 0 {
		o.HealthWait = defaultHealthWait
	}
	if o.Parallel <= 0 {
		o.Parallel = defaultParallel
	}
	if o.Now == nil {
		o.Now = time.Now
	}
	return o
}

// skillLines requires SKILL.md in the skill folder of an app with a tool or a service. Its front matter names the app and describes it.
func skillLines(fsys fs.FS, name string, m Manifest) []string {
	if !m.HasCode() {
		return nil
	}
	p := m.skillPath()
	raw, err := fs.ReadFile(fsys, p)
	if err != nil {
		return []string{p + ": is not in the bundle; an app with a tool or a service has it"}
	}
	var fm struct{ Name, Description string }
	yamlFront := frontmatter.NewFormat("---", "---", yaml.Unmarshal)
	if _, err := frontmatter.MustParse(bytes.NewReader(raw), &fm, yamlFront); err != nil {
		return []string{p + ": the front matter between the --- lines is missing or is not valid: " + err.Error()}
	}
	fm.Name, fm.Description = strings.TrimSpace(fm.Name), strings.TrimSpace(fm.Description)
	switch {
	case fm.Name != name:
		return []string{fmt.Sprintf("%s: its front matter names %q, but the app is %q", p, fm.Name, name)}
	case fm.Description == "":
		return []string{p + ": its front matter has no description"}
	}
	return nil
}

// nameLine is the name line of the front matter of a skill file, in parts.
type nameLine struct {
	i      int    // the index of the line in the file
	head   string // the text up to the colon, with the colon
	space  string // the text between the colon and the value
	quote  string // the quote of the value, or empty
	ending string // the line ending
}

// findNameLine finds the name line of the front matter of a skill file, and
// reads its value with no quotes. ok is false when the file has no front
// matter, no name line, or its name is not from.
func findNameLine(lines [][]byte, from string) (nameLine, bool) {
	if len(lines) == 0 || strings.TrimRight(string(lines[0]), "\r\n") != "---" {
		return nameLine{}, false
	}
	for i := 1; i < len(lines); i++ {
		line := string(lines[i])
		trimmed := strings.TrimRight(line, "\r\n")
		if trimmed == "---" || trimmed == "..." {
			return nameLine{}, false
		}
		key, val, ok := strings.Cut(trimmed, ":")
		if !ok || strings.TrimSpace(key) != "name" {
			continue
		}
		val, quote := unquoteName(strings.TrimSpace(val))
		if val != from {
			return nameLine{}, false
		}
		colon := strings.Index(trimmed, ":")
		rest := trimmed[colon+1:]
		space := rest[:len(rest)-len(strings.TrimLeft(rest, " \t"))]
		if space == "" {
			space = " "
		}
		return nameLine{i: i, head: trimmed[:colon+1], space: space, quote: quote, ending: line[len(trimmed):]}, true
	}
	return nameLine{}, false
}

// unquoteName removes a pair of quotes from a name. It gives the quote, or
// empty.
func unquoteName(val string) (string, string) {
	if len(val) >= 2 && (val[0] == '"' || val[0] == '\'') && val[len(val)-1] == val[0] {
		return val[1 : len(val)-1], string(val[0])
	}
	return val, ""
}

// renameSkill changes the name line of the front matter of a skill file to to.
// It replaces the line that names from, quoted or not, and keeps every other
// byte. It returns false when the file has no front matter or names another
// app.
func renameSkill(raw []byte, from, to string) ([]byte, bool) {
	lines := bytes.SplitAfter(raw, []byte("\n"))
	nl, ok := findNameLine(lines, from)
	if !ok {
		return raw, false
	}
	out := make([]byte, 0, len(raw))
	for _, line := range lines[:nl.i] {
		out = append(out, line...)
	}
	out = append(out, nl.head+nl.space+nl.quote+to+nl.quote+nl.ending...)
	for _, line := range lines[nl.i+1:] {
		out = append(out, line...)
	}
	return out, true
}

// testLines requires a test file in tests: an app with code has a test.
func testLines(fsys fs.FS, _ string, _ Manifest) []string {
	tests, err := fs.Glob(fsys, testsGlob)
	if err != nil {
		return []string{testsGlob + ": " + err.Error()}
	}
	if len(tests) == 0 {
		return []string{testsGlob + ": the bundle has no test; an app with code has one"}
	}
	return nil
}

// migrationLines requires each file of migrations to have the name of a migration, and the numbers to run 001, 002, 003, with no gap.
func migrationLines(fsys fs.FS, _ string, _ Manifest) []string {
	entries, err := fs.ReadDir(fsys, migrationsDir)
	if errors.Is(err, fs.ErrNotExist) {
		return nil
	}
	if err != nil {
		return []string{migrationsDir + "/: " + err.Error()}
	}
	var lines []string
	want := 1
	for _, e := range entries {
		p := migrationsDir + "/" + e.Name()
		if !migrationName.MatchString(e.Name()) {
			lines = append(lines, fmt.Sprintf("%s: the name must match %s, such as 001_init.sql", p, migrationName))
			continue
		}
		n := atoi(e.Name()[:3]) // the pattern admits digits only
		if n != want {
			lines = append(lines, fmt.Sprintf("%s: its number is not %03d; the migrations run 001, 002, 003, with no gap", p, want))
		}
		want = n + 1
	}
	return lines
}

// dependencyLines refuses the dependency files that uv does not read. pyproject.toml and uv.lock hold each dependency of an app.
func dependencyLines(fsys fs.FS, _ string, _ Manifest) []string {
	entries, err := fs.ReadDir(fsys, ".")
	if err != nil {
		return []string{".: " + err.Error()}
	}
	var lines []string
	for _, e := range entries {
		if e.IsDir() || !otherDependency(e.Name()) {
			continue
		}
		lines = append(lines, e.Name()+": is not admitted; pyproject.toml and uv.lock hold each dependency of an app")
	}
	return lines
}

// otherDependency reports whether a file at the root of a bundle is a dependency file that uv does not read.
func otherDependency(name string) bool {
	return name == "setup.py" || name == "setup.cfg" || name == "Pipfile" ||
		(strings.HasPrefix(name, "requirements") && strings.HasSuffix(name, ".txt"))
}

// moduleLines refuses a module of src with a name that says nothing: utils.py or helpers.py.
func moduleLines(fsys fs.FS, _ string, _ Manifest) []string {
	var lines []string
	err := fs.WalkDir(fsys, srcFolder, func(p string, d fs.DirEntry, err error) error {
		if err != nil {
			return err
		}
		if !d.IsDir() && (d.Name() == "utils.py" || d.Name() == "helpers.py") {
			lines = append(lines, p+": the name is not admitted; the name of a module says what the module holds")
		}
		return nil
	})
	if errors.Is(err, fs.ErrNotExist) {
		return nil
	}
	if err != nil {
		return append(lines, srcFolder+"/: "+err.Error())
	}
	return lines
}

// warningLines refuses a pyproject.toml that turns off the failure of the type check on a warning.
func warningLines(fsys fs.FS, _ string, _ Manifest) []string {
	raw, err := fs.ReadFile(fsys, projectFile)
	switch {
	case errors.Is(err, fs.ErrNotExist):
		return nil // the lock step names the file that uv needs
	case err != nil:
		return []string{projectFile + ": " + err.Error()}
	}
	var project struct {
		Tool struct {
			Ty struct {
				Terminal struct {
					ErrorOnWarning *bool `toml:"error-on-warning"`
				} `toml:"terminal"`
			} `toml:"ty"`
		} `toml:"tool"`
	}
	if err := toml.Unmarshal(raw, &project); err != nil {
		return []string{projectFile + ": is not valid: " + err.Error()}
	}
	if on := project.Tool.Ty.Terminal.ErrorOnWarning; on != nil && !*on {
		return []string{projectFile + ": [tool.ty.terminal] error-on-warning must not be false; the type check fails on a warning"}
	}
	return nil
}
