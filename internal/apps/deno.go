package apps

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io/fs"
	"maps"
	"os"
	"path"
	"path/filepath"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"sync"

	atb "github.com/trebi-ai/agent-toolbed"

	core "github.com/trebi-ai/trebi-artifacts"

	"github.com/trebi-ai/trebi/internal/artifacts"
	"github.com/trebi-ai/trebi/internal/connectors/protocol"
	"github.com/trebi-ai/trebi/internal/procgroup"
)

// DenoVersion is the one Deno that Trebi runs.
const DenoVersion = "2.9.9"

const denoRelease = "https://github.com/denoland/deno/releases/download/v" + DenoVersion + "/deno-"

var denoPin = atb.Exact{ //nolint:gochecknoglobals // pinned release facts
	Name: "deno", Source: "github:denoland/deno", Version: DenoVersion, Bin: "deno",
	Assets: map[atb.Platform]atb.Asset{
		"darwin-arm64": {URL: denoRelease + "aarch64-apple-darwin.zip", SHA256: "09a92f9c78ae8f6215631156dd5585f038aa81f9e20d185d6f8a7dcfe925e17f"},
		"darwin-amd64": {URL: denoRelease + "x86_64-apple-darwin.zip", SHA256: "a9b39ef1fb1839eb3a5c37573f3967ce43be4ea0cc0592cacec7a924b2f9e6cb"},
		"linux-amd64":  {URL: denoRelease + "x86_64-unknown-linux-gnu.zip", SHA256: "96d071a7efe3104f3aab665ea4cfd7be8268a9b0e1ecdb4648b0108da91dd909"},
		"linux-arm64":  {URL: denoRelease + "aarch64-unknown-linux-gnu.zip", SHA256: "038787cef2029b4c8260abfea17bbfd7b7af2d62e023d4d629d0006848c36df1"},
	},
}

// warmModule makes `deno bundle` run once, which puts esbuild in DENO_DIR.
const warmModule = "console.log(1);\n"

// The files of a Deno app that Trebi reads.
const (
	denoConfig = "deno.json"
	denoLock   = "deno.lock"
	denoPage   = "web/src/main.ts"
	denoTests  = "tests/*_test.ts"
	denoBundle = "web/app.js"
)

// denoStandardLib is the lib of an app: it has no type of Deno.
const denoStandardLib = `["esnext", "dom", "dom.iterable", "dom.asynciterable"]`

var denoReferenceRE = regexp.MustCompile(`(?m)^\s*///\s*<reference\s+lib\s*=\s*["']deno`)

// denoExplicitRules are the lint rules that are off unless an app includes them.
var denoExplicitRules = []string{"explicit-function-return-type", "explicit-module-boundary-types"} //nolint:gochecknoglobals // static list

type exactTools interface {
	Exact(ctx context.Context, e atb.Exact, install bool) (string, error)
}

// Deno is the pinned Deno of Trebi. All apps share the one DENO_DIR.
type Deno struct {
	tools  exactTools
	dir    string
	warmMu sync.Mutex
}

// NewDeno makes the Deno runtime. denoDir is under the Trebi home.
func NewDeno(tools exactTools, denoDir string) *Deno {
	return &Deno{tools: tools, dir: denoDir}
}

// Bin returns the path of Deno. With install, it installs a missing Deno.
// Errors: artifacts.ErrNoDeno and the end of ctx.
func (d *Deno) Bin(ctx context.Context, install bool) (string, error) {
	bin, err := d.tools.Exact(ctx, denoPin, install)
	switch {
	case err == nil:
		return bin, nil
	case ctx.Err() != nil:
		return "", ctx.Err()
	}
	return "", fmt.Errorf("%w: %w", artifacts.ErrNoDeno, err)
}

// Env returns base plus the variables of Deno. Each variable of base with
// the same name is replaced.
func (d *Deno) Env(base []string) []string {
	return mergeEnv(base, map[string]string{
		"DENO_DIR":             d.dir,
		"DENO_NO_UPDATE_CHECK": "1",
		"DENO_NO_PROMPT":       "1",
		"NO_COLOR":             "1",
	})
}

// Warm puts the page build tool in DENO_DIR, once per Deno version, so that
// a page build needs no network. Errors: artifacts.ErrNoDeno, the exit error
// of Deno with its output, and the end of ctx.
func (d *Deno) Warm(ctx context.Context) error {
	d.warmMu.Lock()
	defer d.warmMu.Unlock()
	marker := filepath.Join(d.dir, "trebi-warm-"+DenoVersion)
	if _, err := os.Stat(marker); err == nil {
		return nil
	}
	bin, err := d.Bin(ctx, true)
	if err != nil {
		return err
	}
	tmp, err := os.MkdirTemp("", "trebi-deno-warm-")
	if err != nil {
		return err
	}
	defer func() { _ = os.RemoveAll(tmp) }() // a temporary folder
	main := filepath.Join(tmp, "main.ts")
	if err := os.WriteFile(main, []byte(warmModule), 0o600); err != nil {
		return err
	}
	c := procgroup.Command{
		Args: []string{bin, "bundle", "--platform", "browser", "-o", filepath.Join(tmp, "out.js"), main},
		Dir:  tmp, Env: d.Env(protocol.BaseEnv(os.Environ())),
	}
	if out, err := c.Run(ctx, syncOutput); err != nil {
		return fmt.Errorf("deno bundle: %w: %s", errors.Join(err, ctx.Err()), strings.TrimSpace(string(out)))
	}
	if err := os.MkdirAll(d.dir, 0o700); err != nil {
		return err
	}
	return os.WriteFile(marker, nil, 0o600)
}

func (d *Deno) Name() string { return string(RuntimeDeno) }

// Ready finds Deno. With install, it installs Deno and the page build tool.
// Errors: those of Bin and Warm.
func (d *Deno) Ready(ctx context.Context, install bool) error {
	if _, err := d.Bin(ctx, install); err != nil || !install {
		return err
	}
	return d.Warm(ctx)
}

// Install downloads the packages of the app in dir into DENO_DIR. With no
// --allow-scripts, no npm install script runs. It returns the combined
// output, at most 64 KiB. Errors: artifacts.ErrNoDeno, the exit error of
// Deno, and the end of ctx.
func (d *Deno) Install(ctx context.Context, dir string, m Manifest) ([]byte, error) {
	return d.install(ctx, dir, m, "--frozen")
}

// Relock is Install that can change the lock file.
func (d *Deno) Relock(ctx context.Context, dir string, m Manifest) ([]byte, error) {
	return d.install(ctx, dir, m)
}

// Format formats the files of the app in dir. It returns the output and the
// errors as Install does.
func (d *Deno) Format(ctx context.Context, dir string) ([]byte, error) {
	return d.run(ctx, dir, "fmt")
}

// BuildPage writes the built page of the app in dir. It returns the output and
// the errors as Install does.
func (d *Deno) BuildPage(ctx context.Context, dir string) ([]byte, error) {
	return d.run(ctx, dir, append(denoBundleArgs(), "-o", denoBundle, denoPage)...)
}

// denoLintInclude adds no-console to the rules of the config of the bundle. The flag replaces the include list of the config, so it holds that list too.
func denoLintInclude(fsys fs.FS) string {
	var c struct {
		Lint struct {
			Rules struct {
				Include []string `json:"include"`
			} `json:"rules"`
		} `json:"lint"`
	}
	if raw, err := fs.ReadFile(fsys, denoConfig); err == nil {
		_ = json.Unmarshal(raw, &c) // the bundle step names a config that is not valid
	}
	return "--rules-include=" + strings.Join(append(c.Lint.Rules.Include, "no-console"), ",")
}

// Command is a command of the installed Deno in dir. It installs nothing.
// Errors: artifacts.ErrNoDeno.
func (d *Deno) Command(dir string, env []string, args ...string) (procgroup.Command, error) {
	bin, err := d.Bin(context.Background(), false) // a local lookup
	if err != nil {
		return procgroup.Command{}, err
	}
	return procgroup.Command{Args: append([]string{bin}, args...), Dir: dir, Env: d.Env(env)}, nil
}

// ServeArgs runs the service of a in the sandbox of g.
func (d *Deno) ServeArgs(dir string, a App, g Grant) []string {
	return d.runArgs(dir, a.Manifest.Service.Script, g)
}

// ToolArgs runs the tool t in the sandbox of g.
func (d *Deno) ToolArgs(dir string, _ App, t Tool, g Grant) []string {
	return d.runArgs(dir, t.Script, g)
}

func (d *Deno) Label(Manifest) string { return "deno " + DenoVersion }

// checkPlan is the plan of a check of a Deno app.
func (d *Deno) checkPlan(fsys fs.FS, dir string, m Manifest) []checkCommand {
	lock := "--lock=" + denoLock
	plan := []checkCommand{
		{step: StepBundle},
		{step: StepLock, args: denoInstallArgs(denoConfig, denoLock, denoEntrypoints(fsys, m), "--frozen")},
		{step: StepFormat, args: []string{"fmt", "--check"}},
		{step: StepLint, args: []string{"lint", denoLintInclude(fsys)}},
		{step: StepTypes, args: []string{"check", "--frozen", lock}},
		{step: StepTests, args: []string{"test", "--no-prompt", "--frozen", "--cached-only", lock, "--allow-read=" + denoList([]string{dir})}},
	}
	if _, err := fs.Stat(fsys, denoPage); err == nil {
		plan = append(plan, checkCommand{step: StepPage, args: append(denoBundleArgs(), denoPage), compare: denoBundle})
	}
	if m.Service != nil {
		plan = append(plan, checkCommand{step: StepHealth})
	}
	return append(plan, checkCommand{step: StepRender})
}

// fixPlan formats the code and builds the page.
func (d *Deno) fixPlan(fsys fs.FS, _ string, _ Manifest) []checkCommand {
	plan := []checkCommand{
		{step: StepFormat, args: []string{"fmt"}},
		{step: StepLint, args: []string{"lint", "--fix"}},
	}
	if _, err := fs.Stat(fsys, denoPage); err == nil {
		plan = append(plan, checkCommand{step: StepPage, args: append(denoBundleArgs(), "-o", denoBundle, denoPage)})
	}
	return plan
}

func (d *Deno) install(ctx context.Context, dir string, m Manifest, flags ...string) ([]byte, error) {
	// The entry points are necessary: without them, Deno downloads nothing and exits 0.
	args := denoInstallArgs(filepath.Join(dir, denoConfig), filepath.Join(dir, denoLock), denoEntrypoints(os.DirFS(dir), m), flags...)
	return d.run(ctx, dir, args...)
}

func (d *Deno) run(ctx context.Context, dir string, args ...string) ([]byte, error) {
	c, err := d.Command(dir, protocol.BaseEnv(os.Environ()), args...)
	if err != nil {
		return nil, err
	}
	out, err := c.Run(ctx, syncOutput)
	if err != nil && ctx.Err() != nil {
		err = errors.Join(err, ctx.Err())
	}
	return out, err
}

// runArgs is the whole sandbox: Trebi makes each flag, and no setting of the
// app adds one. --cached-only stops a remote import at run time.
func (d *Deno) runArgs(dir, script string, g Grant) []string {
	write := []string{g.Data, g.Tmp}
	if g.WorkDir != "" {
		write = append(write, g.WorkDir)
	}
	args := []string{
		"run", "--no-prompt", "--cached-only", "--frozen",
		"--config=" + filepath.Join(dir, denoConfig), "--lock=" + filepath.Join(dir, denoLock),
		"--allow-read=" + denoList(append([]string{g.Bundle}, write...)),
		"--allow-write=" + denoList(write),
		"--allow-env=" + denoList(g.Env),
	}
	var net []string
	if g.Port > 0 {
		net = append(net, "127.0.0.1:"+strconv.Itoa(g.Port))
	}
	if g.Daemon != "" {
		net = append(net, g.Daemon)
	}
	if len(net) > 0 {
		args = append(args, "--allow-net="+denoList(net))
	}
	return append(args, filepath.Join(dir, filepath.FromSlash(script)))
}

// denoInstallArgs installs the packages of the entry points. With --frozen, the lock does not change.
func denoInstallArgs(config, lock string, entries []string, flags ...string) []string {
	args := append([]string{"install"}, flags...)
	return append(append(args, "--config="+config, "--lock="+lock, "--entrypoint"), entries...)
}

// denoBundleArgs builds a page. The check and the fix must give the same bytes.
func denoBundleArgs() []string {
	return []string{"bundle", "--frozen", "--lock=" + denoLock, "--platform", "browser", "--minify"}
}

// denoList is the value of an allow flag. Deno reads ",," as one comma, so a
// folder with a comma in its name does not allow another folder.
func denoList(items []string) string {
	out := make([]string, len(items))
	for i, s := range items {
		out[i] = strings.ReplaceAll(s, ",", ",,")
	}
	return strings.Join(out, ",")
}

// denoEntrypoints lists each module that Deno starts from, sorted.
func denoEntrypoints(fsys fs.FS, m Manifest) []string {
	out := m.scripts()
	if _, err := fs.Stat(fsys, denoPage); err == nil {
		out = append(out, denoPage)
	}
	tests, _ := fs.Glob(fsys, denoTests) // the pattern is valid
	out = append(out, tests...)
	slices.Sort(out)
	return slices.Compact(out)
}

// checkDenoBundle is CheckBundle for the code of a Deno app.
func (m Manifest) checkDenoBundle(fsys fs.FS) []core.FieldError {
	var errs []core.FieldError
	scripts := m.scripts()
	slices.Sort(scripts)
	for _, p := range append([]string{denoConfig, denoLock}, slices.Compact(scripts)...) {
		if _, err := fs.Stat(fsys, p); err != nil {
			errs = append(errs, core.FieldError{Field: p, Message: "is not in the bundle; an app with a tool or a service needs it"})
		}
	}
	for _, line := range m.denoBundleLines(fsys) {
		file, msg, _ := strings.Cut(line, ": ")
		errs = append(errs, core.FieldError{Field: file, Message: msg})
	}
	return errs
}

// denoBundleLines refuses the settings that change what Deno installs or
// loads. Each line is "<file>: <fault>". A missing file gives no line.
func (m Manifest) denoBundleLines(fsys fs.FS) []string {
	var lines []string
	add := func(file, msg string) { lines = append(lines, file+": "+msg) }
	if raw, err := fs.ReadFile(fsys, denoConfig); err == nil {
		// Deno also reads comments. This check does not, so it can read each setting.
		var c map[string]json.RawMessage
		if err := json.Unmarshal(raw, &c); err != nil {
			add(denoConfig, "must be plain JSON with no comment: "+err.Error())
		}
		if v, ok := c["lock"]; ok && !denoLockKept(v) {
			add(denoConfig, `"lock" must not be false or name a file other than `+denoLock)
		}
		if v, ok := c["nodeModulesDir"]; ok && string(v) != `"none"` {
			add(denoConfig, `"nodeModulesDir" must be "none" or absent`)
		}
		if string(c["vendor"]) == "true" {
			add(denoConfig, `"vendor" must not be true`)
		}
		if _, ok := c["importMap"]; ok {
			add(denoConfig, `"importMap" is not admitted; "imports" holds each import`)
		}
	}
	if _, err := fs.Stat(fsys, "package.json"); err == nil {
		add("package.json", "is not admitted; "+denoConfig+" holds each dependency of an app")
	}
	if raw, err := fs.ReadFile(fsys, denoLock); err == nil {
		var lock struct {
			NPM map[string]struct {
				Scripts bool `json:"scripts"`
			} `json:"npm"`
		}
		if err := json.Unmarshal(raw, &lock); err != nil {
			add(denoLock, "is not valid: "+err.Error())
		}
		for _, name := range slices.Sorted(maps.Keys(lock.NPM)) {
			if lock.NPM[name].Scripts {
				add(denoLock, "the npm package "+name+" has an install script, and Trebi runs none")
			}
		}
	}
	return lines
}

// denoMemberLines refuses a config in a subfolder that changes the rules of the
// root. Deno merges the config of a workspace member over the root.
func denoMemberLines(fsys fs.FS) []string {
	var lines []string
	err := fs.WalkDir(fsys, ".", func(p string, d fs.DirEntry, err error) error {
		switch {
		case err != nil:
			return err
		case d.IsDir() && p == runtimeFolder: // the sum of the package protects it
			return fs.SkipDir
		case d.Name() == denoConfig+"c":
			lines = append(lines, p+": is not admitted; name it "+denoConfig)
			return nil
		case d.IsDir() || d.Name() != denoConfig || p == denoConfig:
			return nil
		}
		raw, err := fs.ReadFile(fsys, p)
		if err != nil {
			return err
		}
		var c map[string]json.RawMessage
		if err := json.Unmarshal(raw, &c); err != nil {
			lines = append(lines, p+": must be plain JSON with no comment: "+err.Error())
		}
		for _, key := range []string{"compilerOptions", "lint", "exclude"} {
			if _, ok := c[key]; ok {
				lines = append(lines, p+`: remove "`+key+`"; only the root `+denoConfig+" sets it")
			}
		}
		return nil
	})
	if err != nil {
		lines = append(lines, "Deno config check: "+err.Error())
	}
	return lines
}

// denoRuleLines names the strict lint rules that the lists of deno.json turn off.
func denoRuleLines(include, exclude []string) []string {
	var lines []string
	for _, rule := range append([]string{"no-explicit-any", "no-console"}, denoExplicitRules...) {
		if slices.Contains(exclude, rule) {
			lines = append(lines, `"lint.rules.exclude" must not name `+rule)
		}
	}
	for _, rule := range denoExplicitRules {
		if !slices.Contains(include, rule) {
			lines = append(lines, `"lint.rules.include" must name `+rule)
		}
	}
	return lines
}

// denoConfigLines is denoBundleLines plus the settings of deno.json that turn
// a strict rule off.
func denoConfigLines(fsys fs.FS, _ string, m Manifest) []string {
	lines := append(m.denoBundleLines(fsys), denoMemberLines(fsys)...)
	raw, err := fs.ReadFile(fsys, denoConfig)
	if err != nil {
		return lines
	}
	var c struct {
		CompilerOptions struct {
			Strict        *bool    `json:"strict"`
			NoImplicitAny *bool    `json:"noImplicitAny"`
			Lib           []string `json:"lib"`
		} `json:"compilerOptions"`
		Lint struct {
			Include []string `json:"include"`
			Exclude []string `json:"exclude"`
			Rules   struct {
				Tags    *[]string `json:"tags"`
				Include []string  `json:"include"`
				Exclude []string  `json:"exclude"`
			} `json:"rules"`
		} `json:"lint"`
		Exclude []string `json:"exclude"`
	}
	if err := json.Unmarshal(raw, &c); err != nil {
		var syntax *json.SyntaxError
		if errors.As(err, &syntax) {
			return lines // denoBundleLines names it
		}
		return append(lines, denoConfig+": is not valid: "+err.Error())
	}
	add := func(msg string) { lines = append(lines, denoConfig+": "+msg) }
	off := func(name string, on *bool) {
		if on != nil && !*on {
			add(`"compilerOptions.` + name + `" must not be false`)
		}
	}
	off("strict", c.CompilerOptions.Strict)
	off("noImplicitAny", c.CompilerOptions.NoImplicitAny)
	// With no lib, or with a Deno lib, the types step accepts the Deno global.
	lib := c.CompilerOptions.Lib
	if len(lib) == 0 || slices.ContainsFunc(lib, func(n string) bool { return strings.HasPrefix(strings.ToLower(n), "deno") }) {
		add(`"compilerOptions.lib" must name no Deno library; use ` + denoStandardLib)
	}
	for _, msg := range denoRuleLines(c.Lint.Rules.Include, c.Lint.Rules.Exclude) {
		add(msg)
	}
	// Each of these hides code or rules from the lint step.
	if tags := c.Lint.Rules.Tags; tags != nil && !slices.Contains(*tags, "recommended") {
		add(`"lint.rules.tags" must name recommended`)
	}
	if c.Lint.Include != nil {
		add(`"lint.include" is not admitted; the lint step reads each file`)
	}
	for _, e := range slices.Concat(c.Exclude, c.Lint.Exclude) {
		if clean := path.Clean(e); clean != runtimeFolder && clean != denoBundle {
			add(`"exclude" must name only ` + runtimeFolder + "/ and " + denoBundle)
			break
		}
	}
	return lines
}

// denoReferenceLines refuses a line that brings the Deno types back. The sum of the package protects its folder.
func denoReferenceLines(fsys fs.FS, _ string, _ Manifest) []string {
	var lines []string
	err := fs.WalkDir(fsys, ".", func(p string, d fs.DirEntry, err error) error {
		switch {
		case err != nil:
			return err
		case d.IsDir() && p == runtimeFolder:
			return fs.SkipDir
		case d.IsDir() || path.Ext(p) != ".ts" && path.Ext(p) != ".tsx":
			return nil
		}
		raw, err := fs.ReadFile(fsys, p)
		if err == nil && denoReferenceRE.Match(raw) {
			lines = append(lines, p+`: remove the "/// <reference lib" line of Deno; app code does not use the Deno API`)
		}
		return err
	})
	if err != nil {
		return append(lines, "Deno reference check: "+err.Error())
	}
	return lines
}

// denoLockKept reports whether the "lock" setting keeps the lock in deno.lock.
func denoLockKept(raw json.RawMessage) bool {
	var v any
	_ = json.Unmarshal(raw, &v) // the decode of the file read the same bytes
	if o, ok := v.(map[string]any); ok {
		if v, ok = o["path"]; !ok {
			return true
		}
	}
	if s, ok := v.(string); ok {
		return path.Clean(s) == denoLock
	}
	return v == true
}

// mergeEnv returns base plus own. A variable of own replaces that of base.
func mergeEnv(base []string, own map[string]string) []string {
	out := make([]string, 0, len(base)+len(own))
	for _, kv := range base {
		k, _, ok := strings.Cut(kv, "=")
		_, mine := own[k]
		if !ok || mine {
			continue
		}
		out = append(out, kv)
	}
	for _, k := range slices.Sorted(maps.Keys(own)) {
		out = append(out, k+"="+own[k])
	}
	return out
}
