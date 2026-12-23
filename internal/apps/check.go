package apps

import (
	"bytes"
	"cmp"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"log/slog"
	"maps"
	"net"
	"net/http"
	"os"
	"os/exec"
	"path"
	"path/filepath"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/BurntSushi/toml"
	"github.com/adrg/frontmatter"
	"gopkg.in/yaml.v3"

	"github.com/trebi-ai/trebi/internal/apps/records"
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
	// Render is set when the render step ran.
	Render *RenderReport `json:"render,omitempty"`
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
	// Render runs the render step. Nil skips it.
	Render *Renderer
}

// healthProber starts the service of an app for the health step, asks its health path, calls while with its address and its database, and stops the service. *Supervisor implements it.
type healthProber interface {
	Probe(ctx context.Context, dir string, a App, seed string, while func(ctx context.Context, addr, db string) error) ([]byte, error)
}

// checkCommand is one step of a plan: the step, and the arguments of the program of the runtime. The bundle step, the health step, and the render step have no arguments.
type checkCommand struct {
	step CheckStep
	args []string
	// compare is the bundle file that the output file of the command must equal, or empty.
	compare string
	// out is the flag of the output file of a command with compare. A flag that ends with = takes the path in the same argument.
	out string
}

// checkBundle is the bundle of one check: its folder, its files, the name of the app, and its manifest.
type checkBundle struct {
	dir  string
	fsys fs.FS
	name string
	m    Manifest
	run  CheckRun
	// render is the state of the render step. It is nil when the step does not run.
	render *renderRun
}

// renderRun holds the result of the render step. The health step runs it while the service runs.
type renderRun struct {
	db     string // the records of the check
	result *CheckResult
	report *RenderReport
}

// CheckRun holds the input of one check.
type CheckRun struct {
	// SeedDB is a copy of the data of the app that the check runs on; empty runs on no data.
	SeedDB string
	// ID is the artifact of the app; the render step shows a copy of its records. It is empty for a new app.
	ID string
	// Out is the folder of the screenshots. Empty skips the render step.
	Out string
}

// Checker runs the check of an app version: the rules of the bundle files, then the commands of the runtime, then the health of a service. At most CheckOptions.Parallel checks run at one time. It keeps the keys of the checks that passed in this process.
type Checker struct {
	tc     Toolchains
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
	StepRecords CheckStep = "records" // only with CheckRun.SeedDB
	StepBundle  CheckStep = "bundle"
	StepLock    CheckStep = "lock"
	StepSync    CheckStep = "sync"
	StepFormat  CheckStep = "format"
	StepLint    CheckStep = "lint"
	StepTypes   CheckStep = "types"
	StepTests   CheckStep = "tests"
	StepPage    CheckStep = "page"
	StepHealth  CheckStep = "health"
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
	useLog      = "Use log from trebi-app, not print or console."
	stalePage   = denoBundle + " is not the build of " + denoPage + ". Run `trebi app check --fix <dir>`, then save again."
)

var (
	_ healthProber = (*Supervisor)(nil)

	// migrationName is the name of a file of migrations: three digits, an underscore, and a lower-case name.
	migrationName = regexp.MustCompile(`^[0-9]{3}_[a-z0-9_]+\.sql$`)
	sqlComment    = regexp.MustCompile(`--[^\n]*|/\*(?s:.*?)\*/`)
	// printRule is the name of a lint rule that refuses print or console, in the output of a linter.
	printRule = regexp.MustCompile(`no-console|\bT20[13]\b`)
	// madeTable finds the name of each table that a SQL text makes. A temporary table is not one.
	madeTable = regexp.MustCompile(`(?i)\bcreate\s+(?:virtual\s+)?table\s+(?:if\s+not\s+exists\s+)?(?:main\s*\.\s*)?["'\x60\[]?(\w+)`)
)

// NewChecker makes the checker. tc holds the runtimes. probe starts the service for the health step, and nil skips the step.
func NewChecker(tc Toolchains, probe healthProber, o CheckOptions) *Checker {
	o = o.withDefaults()
	return &Checker{
		tc:    tc,
		probe: probe,
		sem:   make(chan struct{}, o.Parallel),
		opts:  o,
		log:   slog.Default().With("source", "apps"),
	}
}

// Check runs the check of the bundle in dir. name is the name of the app. The steps run in the order of the plan of the runtime and stop at the first failure. A bundle with no tool, no service, and no pyproject.toml passes, and each step is skip; with a render step, its bundle step and its render step run. A check waits for a free slot of Parallel within Timeout. Errors: *CheckError (a step failed or timed out), the end of the context of the caller (or no free slot within Timeout), artifacts.ErrNoUV, artifacts.ErrNoDeno, artifacts.ErrNoBun.
func (c *Checker) Check(ctx context.Context, dir, name string, m Manifest, o CheckRun) (CheckReport, error) {
	start := c.opts.Now()
	report := CheckReport{Passed: true}
	// Deno compares its permissions with resolved paths, and the temp folder of macOS is a link.
	dir, err := filepath.EvalSymlinks(dir)
	if err != nil {
		return report, err
	}
	b := c.bundle(dir, name, m, o)
	if o.SeedDB != "" && m.HasRecords() {
		r := c.recordsStep(ctx, b)
		report.Steps = append(report.Steps, r)
		if r.failed() {
			report.Passed, report.TookMS = false, c.took(start)
			return report, &CheckError{Report: report}
		}
	}
	if !b.hasCode() && b.render == nil {
		skipped := c.skipped(start, b)
		skipped.Steps = append(report.Steps, skipped.Steps...)
		return skipped, nil
	}
	caller := ctx
	var tc toolchain
	var done func()
	if b.hasCode() {
		ctx, tc, done, err = c.open(ctx, m)
	} else {
		tc = m.planner()
		ctx, done, err = c.slot(ctx)
	}
	if err != nil {
		return report, err
	}
	defer done()
	return c.steps(caller, ctx, start, tc, b, tc.checkPlan(b.fsys, dir, m), report)
}

// Fix formats the code of the bundle in dir and builds its page, in place. A failed command gives a fail result, and the next command runs. Errors: artifacts.ErrNoUV, artifacts.ErrNoDeno, a command that does not start, and the end of ctx.
func (c *Checker) Fix(ctx context.Context, dir string, m Manifest) ([]CheckResult, error) {
	b := checkBundle{dir: dir, fsys: os.DirFS(dir), m: m}
	if !b.hasCode() {
		return nil, nil
	}
	caller := ctx
	ctx, tc, done, err := c.open(ctx, m)
	if err != nil {
		return nil, err
	}
	defer done()
	var out []CheckResult
	for _, cmd := range tc.fixPlan(b.fsys, dir, m) {
		r, err := c.commandStep(ctx, tc, b, cmd)
		out = append(out, r)
		if err := cmp.Or(caller.Err(), err); err != nil {
			return out, err
		}
	}
	return out, nil
}

// hasCode reports whether the bundle has code to check.
func (b checkBundle) hasCode() bool {
	if b.m.HasCode() {
		return true
	}
	_, err := fs.Stat(b.fsys, projectFile)
	return !errors.Is(err, fs.ErrNotExist)
}

// CheckSave runs the check of a save. When key is not empty and a check of the same key passed in this process, the code did not change: it runs the bundle step, and the render step with the start of the service that it needs, and sets Reused. Else it runs Check, and keeps key after a full pass. Errors: *CheckError, the errors of Check.
func (c *Checker) CheckSave(ctx context.Context, dir, name string, m Manifest, key string, o CheckRun) (CheckReport, error) {
	if key == "" || !c.memory.passed(key) {
		report, err := c.Check(ctx, dir, name, m, o)
		if err == nil && report.Passed {
			c.memory.add(key)
		}
		return report, err
	}
	start := c.opts.Now()
	report := CheckReport{Passed: true, Reused: true}
	// Deno compares its permissions with resolved paths, and the temp folder of macOS is a link.
	dir, err := filepath.EvalSymlinks(dir)
	if err != nil {
		return report, err
	}
	b := c.bundle(dir, name, m, o)
	plan := []checkCommand{{step: StepBundle}}
	caller, tc := ctx, m.planner()
	if b.render != nil {
		var done func()
		if m.Service != nil {
			plan = append(plan, checkCommand{step: StepHealth})
			ctx, tc, done, err = c.open(ctx, m)
		} else {
			ctx, done, err = c.slot(ctx)
		}
		if err != nil {
			return report, err
		}
		defer done()
		plan = append(plan, checkCommand{step: StepRender})
	}
	return c.steps(caller, ctx, start, tc, b, plan, report)
}

// planner is the toolchain of m for its plan only. A plan reads no field of its toolchain.
func (m Manifest) planner() toolchain {
	switch m.RuntimeKind() {
	case RuntimeDeno:
		return (*Deno)(nil)
	case RuntimeBun:
		return (*Bun)(nil)
	}
	return (*UV)(nil)
}

// codeKey is the key of the code of a bundle: sha256 in hex over the format tag "code/1", the app name, and the sum of each file that the code can read. For uv, it leaves out the files under WebRoot() that are not Python. It gives "" for nil sums, an empty WebRoot(), or a WebRoot() in or above src/, tests/, migrations/, or the skill folder.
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
	// The check of Deno and of Bun reads each page file, so each one is in the key.
	python := m.RuntimeKind() != RuntimeDeno && m.RuntimeKind() != RuntimeBun
	for _, p := range slices.Sorted(maps.Keys(sums)) {
		if python && strings.HasPrefix(p, root) && !strings.HasSuffix(p, ".py") &&
			!strings.HasSuffix(p, ".pyi") && !strings.HasSuffix(p, ".ipynb") {
			continue
		}
		h.Write([]byte("\x00" + p + "\x00" + sums[p]))
	}
	return hex.EncodeToString(h.Sum(nil))
}

// bundleStep is the static step: it reads the files of the bundle and runs no command. Each line of the output names the file of one failure.
func (c *Checker) bundleStep(fsys fs.FS, name string, m Manifest) CheckResult {
	start := c.opts.Now()
	r := c.result(StepBundle, start)
	rules := []func(fs.FS, string, Manifest) []string{skillLines, testLines, migrationLines, dependencyLines, moduleLines, warningLines, runtimePackageLines, colorLines}
	switch m.RuntimeKind() {
	case RuntimeDeno:
		rules = []func(fs.FS, string, Manifest) []string{skillLines, testLines, migrationLines, dependencyLines, moduleLines, denoConfigLines, denoReferenceLines, runtimePackageLines, colorLines}
	case RuntimeBun: // CheckBundle holds the rules of the config, because they run before the install
		rules = []func(fs.FS, string, Manifest) []string{skillLines, testLines, migrationLines, dependencyLines, moduleLines, runtimePackageLines, colorLines}
	}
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

// holds reports whether the bundle file has the bytes of the file at built.
func (b checkBundle) holds(file, built string) bool {
	want, err := os.ReadFile(built)
	if err != nil {
		return false
	}
	got, err := fs.ReadFile(b.fsys, file)
	return err == nil && bytes.Equal(got, want)
}

// apiFault is a sentence that the person of a check reads as it is.
type apiFault string

func (f apiFault) Error() string { return string(f) }

const errNoOperationsList apiFault = "The service does not list its operations. Use the route helper of trebi-app."

// compareAPI fails when the routes that the service lists are not those of api.json.
func (b checkBundle) compareAPI(ctx context.Context, addr string) error {
	live, err := liveAPI(ctx, addr, b.name)
	if err != nil {
		return err
	}
	file, err := fs.ReadFile(b.fsys, apiFile)
	if err != nil {
		return apiFault(apiFile + " is missing. Run `trebi app spec <dir>`.")
	}
	want, err := CanonicalAPI(file)
	if err != nil {
		return fmt.Errorf("%s: %w", apiFile, err)
	}
	if got, err := CanonicalAPI(live); err == nil && bytes.Equal(got, want) {
		return nil
	}
	msg := apiFile + " is not the same as the routes of the service. Run `trebi app spec <dir>`."
	if ids := ChangedOperations(file, live); len(ids) > 0 {
		msg += " Different: " + strings.Join(ids[:min(len(ids), nearOperations)], ", ")
	}
	return apiFault(msg)
}

// liveAPI reads the list of operations of the service of the app name on addr.
func liveAPI(ctx context.Context, addr, name string) ([]byte, error) {
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, "http://"+addr+appBase(name)+trebiFolder+"operations", nil)
	if err != nil {
		return nil, err
	}
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		return nil, fmt.Errorf("the list of operations of the service: %w", err)
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		return nil, errNoOperationsList
	}
	raw, err := io.ReadAll(io.LimitReader(resp.Body, maxAPIBytes+1))
	if err != nil {
		return nil, fmt.Errorf("the list of operations of the service: %w", err)
	}
	if len(raw) > maxAPIBytes {
		return nil, errors.New("the list of operations of the service is more than 256 KiB")
	}
	return raw, nil
}

// Spec starts the service of the bundle in dir and gives the text of api.json from its routes. Errors: ErrNoService, the faults of the list (*artifacts.InvalidError), the errors of the probe, artifacts.ErrNoUV, artifacts.ErrNoDeno.
func (c *Checker) Spec(ctx context.Context, dir, name string, m Manifest) ([]byte, error) {
	if m.Service == nil {
		return nil, ErrNoService
	}
	ctx, _, done, err := c.open(ctx, m)
	if err != nil {
		return nil, err
	}
	defer done()
	ctx, cancel := context.WithTimeout(ctx, c.opts.HealthWait)
	defer cancel()
	var live []byte
	if _, err := c.probe.Probe(ctx, dir, App{Name: name, Manifest: m}, "", func(ctx context.Context, addr, _ string) (err error) {
		live, err = liveAPI(ctx, addr, name)
		return err
	}); err != nil {
		return nil, err
	}
	if _, errs := ParseAPI(live); len(errs) > 0 {
		return nil, &artifacts.InvalidError{Fields: errs}
	}
	canonical, err := CanonicalAPI(live)
	if err != nil {
		return nil, err
	}
	var out bytes.Buffer
	if err := json.Indent(&out, canonical, "", "  "); err != nil {
		return nil, err
	}
	out.WriteByte('\n')
	return out.Bytes(), nil
}

// open gives the toolchain of m with its program ready, and a free slot of Parallel. The context has the limit of Timeout. done frees the slot.
func (c *Checker) open(ctx context.Context, m Manifest) (context.Context, toolchain, func(), error) {
	if m.RuntimeKind() == "" {
		m.Runtime.UV = &UVRuntime{} // a page with pyproject.toml
	}
	tc, err := c.tc.For(m)
	if err != nil {
		return nil, nil, nil, err
	}
	ctx, done, err := c.slot(ctx)
	if err != nil {
		return nil, nil, nil, err
	}
	if err := tc.Ready(ctx, true); err != nil {
		done()
		return nil, nil, nil, err
	}
	return ctx, tc, done, nil
}

// recordsStep checks that the tables of the data hold each type and field that the version names.
func (c *Checker) recordsStep(ctx context.Context, b checkBundle) CheckResult {
	start := c.opts.Now()
	r := c.result(StepRecords, start)
	applied, _, err := records.NewMigrator(nil).Applied(ctx, b.run.SeedDB) // a read uses no pool
	if err != nil {
		r.Status, r.Output = CheckFail, err.Error()
	} else if misses := records.RestoreFits(applied, b.m.Records); len(misses) > 0 {
		lines := make([]string, len(misses))
		for i, miss := range misses {
			lines[i] = miss.String()
		}
		r.Status, r.Output = CheckFail, strings.Join(lines, "\n")
	}
	r.TookMS = c.took(start)
	return r
}

// step runs one step of the plan. The health step is skip when the app has no service or the checker has no prober, and each code step is skip for an app with no code. Errors: a command that does not start.
func (c *Checker) step(ctx context.Context, tc toolchain, b checkBundle, cmd checkCommand) (CheckResult, error) {
	skip := c.result(cmd.step, c.opts.Now())
	skip.Status = CheckSkip
	switch {
	case cmd.step == StepBundle:
		return c.bundleStep(b.fsys, b.name, b.m), nil
	case cmd.step == StepRender:
		switch {
		case b.render == nil:
			return skip, nil
		case b.render.result != nil:
			return *b.render.result, nil // it ran with the service
		}
		return c.renderStep(ctx, b, 0, b.render.db), nil
	case !b.hasCode():
		return skip, nil
	case cmd.step == StepHealth:
		if b.m.Service == nil || c.probe == nil {
			return skip, nil
		}
		return c.health(ctx, tc, b), nil
	default:
		return c.commandStep(ctx, tc, b, cmd)
	}
}

// commandStep runs one command of tc in the folder of b. A command that ends with an error gives fail, and a command that the limit of the check ends gives timeout. With compare, the command writes its output file to a temporary folder, and other bytes than the bundle file give fail. The result carries each failure of the command. Errors: a command that does not start.
func (c *Checker) commandStep(ctx context.Context, tc toolchain, b checkBundle, cmd checkCommand) (CheckResult, error) {
	start := c.opts.Now()
	r := c.result(cmd.step, start)
	r.Command = tc.Name() + " " + strings.Join(cmd.args, " ")
	args, built := cmd.args, ""
	if cmd.compare != "" {
		tmp, err := os.MkdirTemp("", "trebi-app-build-")
		if err != nil {
			return r, err
		}
		defer func() { _ = os.RemoveAll(tmp) }() // a temporary folder
		built = filepath.Join(tmp, path.Base(cmd.compare))
		args = slices.Clone(args)
		if strings.HasSuffix(cmd.out, "=") {
			args = append(args, cmd.out+built)
		} else {
			args = append(args, cmd.out, built)
		}
	}
	run, err := tc.Command(b.dir, c.env(b.m.python()), args...)
	if err != nil {
		return r, err
	}
	out, err := run.Run(ctx, checkOutput)
	r.Output, r.TookMS = strings.TrimSpace(string(out)), c.took(start)
	if err == nil {
		if built != "" && !b.holds(cmd.compare, built) {
			r.Status, r.Output = CheckFail, stalePage
		}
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
	if cmd.step == StepLint && r.Status == CheckFail && printRule.MatchString(r.Output) {
		r.Output = useLog + "\n" + r.Output
	}
	return r, nil
}

// health is the health step: the prober starts the service, asks its health path, and stops the service. With a render step, the render runs while the service runs, with no limit of HealthWait. A service that crashes gives fail, and the end of HealthWait gives timeout. The result carries the failure: the step gives no error.
func (c *Checker) health(ctx context.Context, tc toolchain, b checkBundle) CheckResult {
	start := c.opts.Now()
	r := c.result(StepHealth, start)
	a := App{Name: b.name, Manifest: b.m}
	// The probe makes the folders, so the command shows their place only.
	r.Command = tc.Name() + " " + strings.Join(tc.ServeArgs(b.dir, a, Grant{Bundle: b.dir, Data: "<data>", Tmp: "<tmp>"}), " ")
	hctx, cancel := context.WithCancelCause(ctx)
	defer cancel(nil)
	limit := time.AfterFunc(c.opts.HealthWait, func() { cancel(context.DeadlineExceeded) })
	defer limit.Stop()
	seed := b.run.SeedDB
	if b.render != nil {
		seed = cmp.Or(seed, b.render.db)
	}
	healthy := int64(-1)
	var fault error
	out, err := c.probe.Probe(hctx, b.dir, a, seed, func(hctx context.Context, addr, db string) error {
		if fault = b.compareAPI(hctx, addr); fault != nil || b.render == nil {
			return fault
		}
		limit.Stop() // the render has the limit of the check only
		healthy = c.took(start)
		_, p, err := net.SplitHostPort(addr)
		if err != nil {
			return err
		}
		port, err := strconv.Atoi(p)
		if err != nil {
			return err
		}
		if !b.m.HasRecords() {
			db = ""
		}
		res := c.renderStep(ctx, b, port, db)
		b.render.result = &res
		return nil
	})
	r.Output, r.TookMS = strings.TrimSpace(string(out)), c.took(start)
	if healthy >= 0 {
		r.TookMS = healthy
	}
	switch {
	case fault != nil:
		r.Status, r.Output = CheckFail, strings.TrimSpace(fault.Error()+"\n"+r.Output)
	case err == nil:
	case errors.Is(context.Cause(hctx), context.DeadlineExceeded):
		r.Status, r.ExitCode = CheckTimeout, killed
	default:
		r.Status = CheckFail
	}
	return r
}

// bundle is the input of one check of the bundle in dir.
func (c *Checker) bundle(dir, name string, m Manifest, o CheckRun) checkBundle {
	b := checkBundle{dir: dir, fsys: os.DirFS(dir), name: name, m: m, run: o}
	if c.opts.Render != nil && o.Out != "" {
		b.render = &renderRun{}
	}
	return b
}

// steps runs the plan and adds its results to report. It stops at the first failure.
func (c *Checker) steps(caller, ctx context.Context, start time.Time, tc toolchain, b checkBundle, plan []checkCommand, report CheckReport) (CheckReport, error) {
	if b.render != nil && b.m.HasRecords() {
		tmp, err := os.MkdirTemp("", "trebi-app-render-")
		if err != nil {
			return report, err
		}
		defer func() { _ = os.RemoveAll(tmp) }() // a temporary folder
		// Data that the check cannot copy leaves the pages with no records, and their errors say so.
		if b.render.db, err = checkData(ctx, b.run.ID, b.name, b.m, tmp); err != nil {
			c.log.WarnContext(ctx, "app render data", "name", b.name, "err", err)
		}
	}
	for _, cmd := range plan {
		r, err := c.step(ctx, tc, b, cmd)
		report.Steps = append(report.Steps, r)
		if cmd.step == StepRender && b.render != nil {
			report.Render = b.render.report
		}
		c.log.DebugContext(ctx, "app check step", "name", b.name, "step", r.Step, "status", r.Status, "took_ms", r.TookMS)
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

// slot waits for a free slot of Parallel. The context has the limit of Timeout. done frees the slot.
func (c *Checker) slot(ctx context.Context) (context.Context, func(), error) {
	ctx, cancel := context.WithTimeout(ctx, c.opts.Timeout)
	select {
	case c.sem <- struct{}{}:
	case <-ctx.Done():
		cancel()
		return nil, nil, ctx.Err()
	}
	return ctx, func() {
		<-c.sem
		cancel()
	}, nil
}

// renderStep opens the pages of the bundle. port is the port of the running service, or 0.
func (c *Checker) renderStep(ctx context.Context, b checkBundle, port int, db string) CheckResult {
	start := c.opts.Now()
	r := c.result(StepRender, start)
	rep, err := c.opts.Render.Render(ctx, b.dir, App{ArtifactID: b.run.ID, Name: b.name, Manifest: b.m}, port, db, b.run.Out)
	r.TookMS = c.took(start)
	switch {
	case ctx.Err() != nil || errors.Is(err, context.DeadlineExceeded):
		r.Status, r.ExitCode = CheckTimeout, killed
	case err != nil:
		r.Status, r.Output = CheckFail, err.Error()
	default:
		b.render.report = &rep
		out := strings.Join(rep.Lines(), "\n")
		r.Status, r.Output = rep.Status, out[:min(len(out), checkOutput)]
	}
	return r
}

// env is the environment of each command of a check: the base environment of a connector process, the PATH of this process, the cache folder of the tools, and UV_PYTHON when python is not empty. UV_PYTHON is the Python of the app, because UV_NO_CONFIG stops uv from reading .python-version. The toolchain adds its own variables. The environment holds no secret and no address of the daemon.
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
func (c *Checker) skipped(start time.Time, b checkBundle) CheckReport {
	report := CheckReport{Passed: true}
	for _, cmd := range b.m.planner().checkPlan(b.fsys, b.dir, b.m) {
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

// logLine is the line of the check of a save in the log of the app. err is the error of the check.
func (r CheckReport) logLine(err error) LogLine {
	if err == nil {
		return LogLine{Level: LogInfo, Event: "check.pass", Msg: "The check passed."}
	}
	x := LogLine{Level: LogError, Event: "check.fail", Msg: err.Error()}
	if failed, ok := r.Failed(); ok {
		x.Err, x.Fields = failed.message(), map[string]any{"step": failed.Step}
	}
	return x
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
func testLines(fsys fs.FS, _ string, m Manifest) []string {
	if !(checkBundle{fsys: fsys, m: m}).hasCode() {
		return nil // the render step checks a bundle with no code
	}
	glob := testsGlob
	if kind := m.RuntimeKind(); kind == RuntimeDeno || kind == RuntimeBun {
		glob = denoTests
	}
	tests, err := fs.Glob(fsys, glob)
	if err != nil {
		return []string{glob + ": " + err.Error()}
	}
	if len(tests) == 0 {
		return []string{glob + ": the bundle has no test; an app with code has one"}
	}
	return nil
}

// migrationLines requires each file of migrations to have the name of a migration, and the numbers to run 001, 002, 003, with no gap. A file must not make the table of a record type.
func migrationLines(fsys fs.FS, _ string, m Manifest) []string {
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
		raw, err := fs.ReadFile(fsys, p)
		if err != nil {
			lines = append(lines, p+": "+err.Error())
			continue
		}
		for _, made := range madeTable.FindAllSubmatch(sqlComment.ReplaceAll(raw, []byte(" ")), -1) {
			table := strings.ToLower(string(made[1])) // SQLite ignores the case of a name
			if _, ok := m.Records.Type(table); ok {
				lines = append(lines, fmt.Sprintf("%s: this app makes its own table %s, which a record type also names", p, table))
			}
		}
	}
	return lines
}

// dependencyLines refuses the dependency files that the runtime does not read. For Deno, denoBundleLines refuses package.json.
// Bun reads package.json and bun.lock only.
func dependencyLines(fsys fs.FS, _ string, m Manifest) []string {
	holds := projectFile + " and uv.lock hold"
	var others []string // the files of another runtime
	switch m.RuntimeKind() {
	case RuntimeDeno:
		holds, others = denoConfig+" holds", []string{projectFile, "uv.lock"}
	case RuntimeBun:
		holds, others = bunConfig+" and "+bunLockFile+" hold", []string{denoConfig, denoLock, projectFile, "uv.lock", "package-lock.json", "yarn.lock", "pnpm-lock.yaml"}
	}
	entries, err := fs.ReadDir(fsys, ".")
	if err != nil {
		return []string{".: " + err.Error()}
	}
	var lines []string
	for _, e := range entries {
		if e.IsDir() || !slices.Contains(others, e.Name()) && !otherDependency(e.Name()) {
			continue
		}
		lines = append(lines, e.Name()+": is not admitted; "+holds+" each dependency of an app")
	}
	return lines
}

// otherDependency reports whether a file at the root of a bundle is a dependency file that uv does not read.
func otherDependency(name string) bool {
	return name == "setup.py" || name == "setup.cfg" || name == "Pipfile" ||
		(strings.HasPrefix(name, "requirements") && strings.HasSuffix(name, ".txt"))
}

// moduleLines refuses a module of src with a name that says nothing: utils or helpers.
func moduleLines(fsys fs.FS, _ string, m Manifest) []string {
	ext := ".py"
	if kind := m.RuntimeKind(); kind == RuntimeDeno || kind == RuntimeBun {
		ext = ".ts"
	}
	var lines []string
	err := fs.WalkDir(fsys, srcFolder, func(p string, d fs.DirEntry, err error) error {
		if err != nil {
			return err
		}
		if !d.IsDir() && (d.Name() == "utils"+ext || d.Name() == "helpers"+ext) {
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
