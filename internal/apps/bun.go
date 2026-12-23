package apps

import (
	"bytes"
	"context"
	_ "embed"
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
	"strings"

	"gopkg.in/yaml.v3"

	atb "github.com/trebi-ai/agent-toolbed"
	core "github.com/trebi-ai/trebi-artifacts"

	"github.com/trebi-ai/trebi/internal/artifacts"
	"github.com/trebi-ai/trebi/internal/connectors/protocol"
	"github.com/trebi-ai/trebi/internal/home"
	"github.com/trebi-ai/trebi/internal/procgroup"
)

// BunVersion is the one Bun that Trebi runs.
const BunVersion = "1.5.0"

const bunRelease = "https://github.com/oven-sh/bun/releases/download/bun-v" + BunVersion + "/bun-"

var bunPin = atb.Exact{ //nolint:gochecknoglobals // pinned release facts
	Name: "bun", Source: "github:oven-sh/bun", Version: BunVersion, Bin: "bun",
	Assets: map[atb.Platform]atb.Asset{
		"darwin-arm64": {URL: bunRelease + "darwin-aarch64.zip", SHA256: "f194c2c97c18cf3b1e55b5be86bcc6f31d8fb614e196da266986df44027e6e67"},
		"darwin-amd64": {URL: bunRelease + "darwin-x64.zip", SHA256: "02fc11bf84ae4fc0ff8b63e744f4e25599a277109e144f65b0e2f491bc9e29d5"},
		"linux-arm64":  {URL: bunRelease + "linux-aarch64.zip", SHA256: "24f0230bcb70747cf48920197a22ba4e057d67636381a3a764b6a77f7062f159"},
		"linux-amd64":  {URL: bunRelease + "linux-x64.zip", SHA256: "a88270d43012c3dd0bf41f1977af753851c383b179c889ae1dba822c43533b8e"},
	},
}

// The files of a Bun app that Trebi reads.
const (
	pageSource  = "web/src/main.ts"
	pageBuilt   = "web/app.js"
	testFiles   = "tests/*_test.ts"
	bunConfig   = "package.json"
	bunLockFile = "bun.lock"
	bunLintFile = "lint.json"
	// bunPackage is the one workspace of an app: the copy of the package of Trebi.
	bunPackage      = "@trebi/app"
	bunPackageEntry = bunPackage + "@workspace:" + runtimeFolder
)

// bunReferenceRE finds a reference directive to the Bun types, by name or by path.
var bunReferenceRE = regexp.MustCompile(`(?m)^\s*///\s*<reference\s+(types\s*=\s*["']bun|path\s*=\s*["'][^"']*\bbun\b)`)

//go:embed bun_lint.json
var bunLint []byte

// bunRangeRE admits a version or a range of the npm registry, and no tag, path, or address.
var bunRangeRE = regexp.MustCompile(`^(\s*(\|\||-|[<>=^~]*\s*v?(\d+|[xX*])(\.(\d+|[xX*])){0,2}(-[0-9A-Za-z.-]+)?(\+[0-9A-Za-z.-]+)?))+\s*$`)

type exactTools interface {
	Exact(ctx context.Context, e atb.Exact, install bool) (string, error)
}

// Bun is the pinned Bun of Trebi. All apps share the caches of its folder.
type Bun struct {
	tools exactTools
	dir   string
}

// NewBun makes the Bun runtime. bunDir is under the Trebi home.
func NewBun(tools exactTools, bunDir string) *Bun { return &Bun{tools: tools, dir: bunDir} }

// Bin returns the path of Bun. With install, it installs a missing Bun.
// Errors: artifacts.ErrNoBun and the end of ctx.
func (b *Bun) Bin(ctx context.Context, install bool) (string, error) {
	bin, err := b.tools.Exact(ctx, bunPin, install)
	switch {
	case err == nil:
		return bin, nil
	case ctx.Err() != nil:
		return "", ctx.Err()
	}
	return "", fmt.Errorf("%w: %w", artifacts.ErrNoBun, err)
}

// Env returns base plus the variables of Bun. Each variable of base with the
// same name is replaced. An empty BUN_OPTIONS stops the options of the
// machine, which can run code in spite of each flag.
func (b *Bun) Env(base []string) []string {
	return mergeEnv(base, map[string]string{
		"BUN_INSTALL_CACHE_DIR":             filepath.Join(b.dir, "cache"),
		"BUN_RUNTIME_TRANSPILER_CACHE_PATH": filepath.Join(b.dir, "transpiled"),
		"BUN_OPTIONS":                       "",
		"DO_NOT_TRACK":                      "1",
		"NO_COLOR":                          "1",
	})
}

func (b *Bun) Name() string { return string(RuntimeBun) }

// Ready finds Bun. With install, it installs Bun and writes the lint config
// of Trebi. Errors: those of Bin and of the write.
func (b *Bun) Ready(ctx context.Context, install bool) error {
	if _, err := b.Bin(ctx, install); err != nil || !install {
		return err
	}
	file := filepath.Join(b.dir, bunLintFile)
	if have, err := os.ReadFile(file); err == nil && bytes.Equal(have, bunLint) {
		return nil
	}
	if err := os.MkdirAll(b.dir, 0o700); err != nil {
		return err
	}
	// A rename, so that a check that runs now never reads a part of the file.
	tmp, err := os.CreateTemp(b.dir, bunLintFile+"-")
	if err != nil {
		return err
	}
	defer func() { _ = os.Remove(tmp.Name()) }() // gone after the rename
	_, werr := tmp.Write(bunLint)
	if err := errors.Join(werr, tmp.Close()); err != nil {
		return err
	}
	return os.Rename(tmp.Name(), file)
}

// Install downloads the packages of the lock of the app in dir, and runs no
// install script. It returns the combined output, at most 64 KiB. Errors:
// artifacts.ErrNoBun, the exit error of Bun, and the end of ctx.
func (b *Bun) Install(ctx context.Context, dir string, _ Manifest) ([]byte, error) {
	return b.run(ctx, dir, append(bunInstallArgs(), "--frozen-lockfile")...)
}

// Relock is Install that writes the lock file. It returns the output and the
// errors as Install does.
func (b *Bun) Relock(ctx context.Context, dir string) ([]byte, error) {
	return b.run(ctx, dir, bunInstallArgs()...)
}

// Format formats the files of the app in dir. It returns the output and the
// errors as Install does.
func (b *Bun) Format(ctx context.Context, dir string) ([]byte, error) {
	return b.run(ctx, dir, bunFormatArgs()...)
}

// BuildPage writes the built page of the app in dir. It returns the output and
// the errors as Install does.
func (b *Bun) BuildPage(ctx context.Context, dir string) ([]byte, error) {
	return b.run(ctx, dir, append(bunBuildArgs(), "--outfile="+pageBuilt)...)
}

// Command is a command of the installed Bun in dir. It installs nothing.
// Errors: artifacts.ErrNoBun.
func (b *Bun) Command(dir string, env []string, args ...string) (procgroup.Command, error) {
	bin, err := b.Bin(context.Background(), false) // a local lookup
	if err != nil {
		return procgroup.Command{}, err
	}
	return procgroup.Command{Args: append([]string{bin}, args...), Dir: dir, Env: b.Env(env)}, nil
}

// ServeArgs runs the service of a. Bun has no sandbox.
func (b *Bun) ServeArgs(dir string, a App) []string {
	return bunRunArgs(dir, a.Manifest.Service.Script)
}

// ToolArgs runs the tool t.
func (b *Bun) ToolArgs(dir string, _ App, t Tool) []string {
	return bunRunArgs(dir, t.Script)
}

func (b *Bun) Label(Manifest) string { return "bun " + BunVersion }

func (b *Bun) run(ctx context.Context, dir string, args ...string) ([]byte, error) {
	c, err := b.Command(dir, protocol.BaseEnv(os.Environ()), args...)
	if err != nil {
		return nil, err
	}
	out, err := c.Run(ctx, syncOutput)
	if err != nil && ctx.Err() != nil {
		err = errors.Join(err, ctx.Err())
	}
	return out, err
}

// checkPlan is the plan of a check of a Bun app. Trebi names each file and each option, so no config of the app changes a step.
func (b *Bun) checkPlan(fsys fs.FS, _ string, m Manifest) []checkCommand {
	types := []string{"check", "--no-script", "--module", "preserve", "--moduleResolution", "bundler", "--allowImportingTsExtensions",
		"--noEmit", "--strict", "--noUncheckedIndexedAccess", "--types", "node", "--lib", "esnext,dom,dom.iterable,dom.asynciterable"}
	plan := []checkCommand{
		{step: StepBundle},
		{step: StepLock, args: append(bunInstallArgs(), "--frozen-lockfile")},
		{step: StepFormat, args: append(bunFormatArgs(), "--check")},
		{step: StepLint, args: bunLintArgs()},
		{step: StepTypes, args: append(types, bunSources(fsys)...)},
		{step: StepTests, args: append(append([]string{"test"}, bunQuiet()...), "--no-install", "--no-macros", "./tests")},
	}
	if _, err := fs.Stat(fsys, pageSource); err == nil {
		plan = append(plan, checkCommand{step: StepPage, args: bunBuildArgs(), compare: pageBuilt})
	}
	if m.Service != nil {
		plan = append(plan, checkCommand{step: StepHealth})
	}
	return append(plan, checkCommand{step: StepRender})
}

// fixPlan formats the code and builds the page.
func (b *Bun) fixPlan(fsys fs.FS, _ string, _ Manifest) []checkCommand {
	plan := []checkCommand{
		{step: StepFormat, args: bunFormatArgs()},
		{step: StepLint, args: append(bunLintArgs(), "--fix")},
	}
	if _, err := fs.Stat(fsys, pageSource); err == nil {
		plan = append(plan, checkCommand{step: StepPage, args: append(bunBuildArgs(), "--outfile="+pageBuilt)})
	}
	return plan
}

// bunQuiet stops Bun from the read of bunfig.toml and .env of the current folder.
func bunQuiet() []string { return []string{"--config=/dev/null", "--no-env-file"} }

// bunInstallArgs installs the packages and runs no install script.
func bunInstallArgs() []string {
	return append(append([]string{"install"}, bunQuiet()...), "--ignore-scripts", "--no-progress")
}

func bunFormatArgs() []string {
	return []string{"fmt", "--no-script", "--no-config", "--no-editorconfig", "--ignore-path=/dev/null", "--print-width=100",
		"--ignore-pattern", runtimeFolder + "/**", "--ignore-pattern", pageBuilt, "--ignore-pattern", apiFile}
}

func bunLintArgs() []string {
	return []string{"lint", "--no-script", "--config=" + filepath.Join(home.BunDir(), bunLintFile), "--no-inline-config",
		"--max-warnings=0", "--ignore-path=/dev/null", "--ignore-pattern", "node_modules/**",
		"--ignore-pattern", runtimeFolder + "/**", "--ignore-pattern", pageBuilt}
}

// bunBuildArgs builds a page. The check and the fix must give the same bytes.
func bunBuildArgs() []string {
	return []string{"build", "--no-macros", "--target=browser", "--minify", pageSource}
}

// bunRunArgs runs a script. The path is absolute, because a tool runs in the folder of its caller.
func bunRunArgs(dir, script string) []string {
	args := append([]string{"run"}, bunQuiet()...)
	return append(args, "--no-install", "--no-macros", "--no-addons", "--no-ffi-cc", "--no-orphans",
		filepath.Join(dir, filepath.FromSlash(script)))
}

// bunSources lists each TypeScript file of the app, sorted.
func bunSources(fsys fs.FS) []string {
	var out []string
	for _, root := range []string{srcFolder, "tests", path.Dir(pageSource)} {
		// A folder that is not there holds no file, and the bundle step reads the same files.
		_ = fs.WalkDir(fsys, root, func(p string, d fs.DirEntry, err error) error {
			if err == nil && !d.IsDir() && path.Ext(p) == ".ts" {
				out = append(out, p)
			}
			return nil
		})
	}
	slices.Sort(out)
	return out
}

// checkBunBundle is CheckBundle for the code of a Bun app.
func (m Manifest) checkBunBundle(fsys fs.FS) []core.FieldError {
	return m.codeBundleErrors(fsys, m.bunBundleLines(fsys), bunConfig, bunLockFile)
}

// bunBundleLines refuses the files and the settings that change what Bun
// installs or runs. Each line is "<file>: <fault>". A missing file gives no line.
func (m Manifest) bunBundleLines(fsys fs.FS) []string {
	return slices.Concat(bunConfigLines(fsys), bunFileLines(fsys), bunLockLines(fsys))
}

// bunConfigLines is the rules of package.json.
func bunConfigLines(fsys fs.FS) []string {
	raw, err := fs.ReadFile(fsys, bunConfig)
	if err != nil {
		return nil
	}
	var lines []string
	add := func(msg string) { lines = append(lines, bunConfig+": "+msg) }
	// A map, because a struct also takes a key in another case, which Bun does not read.
	var c map[string]json.RawMessage
	if err := json.Unmarshal(raw, &c); err != nil {
		add("must be plain JSON with no comment: " + err.Error())
	}
	if _, ok := c["trustedDependencies"]; ok {
		add(`"trustedDependencies" is not admitted; Trebi runs no install script`)
	}
	var scripts map[string]json.RawMessage
	if v, ok := c["scripts"]; ok && json.Unmarshal(v, &scripts) != nil {
		add(`"scripts" must be an object`)
	}
	for _, name := range []string{"check", "fmt", "lint"} {
		if _, ok := scripts[name]; ok {
			add(`remove the script "` + name + `"; Trebi runs its own`)
		}
	}
	if v, ok := c["workspaces"]; ok {
		var w []string
		if json.Unmarshal(v, &w) != nil || !slices.Equal(w, []string{runtimeFolder}) {
			add(`"workspaces" must be ["` + runtimeFolder + `"] or absent`)
		}
	}
	return append(lines, bunDependencyLines(c)...)
}

// bunDependencyLines refuses a dependency that does not come from the npm registry.
func bunDependencyLines(c map[string]json.RawMessage) []string {
	var lines []string
	add := func(msg string) { lines = append(lines, bunConfig+": "+msg) }
	for _, key := range []string{"dependencies", "devDependencies"} {
		var deps map[string]string
		if v, ok := c[key]; ok && json.Unmarshal(v, &deps) != nil {
			add(`"` + key + `" must be an object of versions`)
		}
		for _, name := range slices.Sorted(maps.Keys(deps)) {
			if v := deps[name]; !bunRangeRE.MatchString(v) && (name != bunPackage || v != "workspace:*") {
				add(fmt.Sprintf("the version %q of %s is not a version or a range of the npm registry", v, name))
			}
		}
	}
	return lines
}

// bunLockLines refuses a package of the lock with no checksum or with an install script.
func bunLockLines(fsys fs.FS) []string {
	var lines []string
	add := func(msg string) { lines = append(lines, bunLockFile+": "+msg) }
	lock, err := readBunLock(fsys)
	switch {
	case errors.Is(err, fs.ErrNotExist):
		return nil
	case err != nil:
		add("is not valid: " + strings.ReplaceAll(err.Error(), "\n", " "))
	}
	for _, name := range slices.Sorted(maps.Keys(lock.Packages)) {
		entry := lock.Packages[name]
		if len(entry) == 1 && entry[0] == bunPackageEntry {
			continue
		}
		var sum string
		if len(entry) > 0 {
			sum, _ = entry[len(entry)-1].(string) // not a string is no checksum
		}
		if !strings.HasPrefix(sum, "sha512-") {
			add("the package " + name + " has no sha512 checksum of the npm registry")
		}
		for _, part := range entry {
			if meta, ok := part.(map[string]any); ok && meta["hasInstallScript"] == true {
				add("the package " + name + " has an install script, and Trebi runs none")
			}
		}
	}
	return lines
}

// bunFileLines refuses a file that changes what Bun reads. It leaves out each
// path that a save leaves out, such as node_modules.
func bunFileLines(fsys fs.FS) []string {
	var lines []string
	err := fs.WalkDir(fsys, ".", func(p string, d fs.DirEntry, err error) error {
		switch {
		case err != nil:
			return err
		case core.Skip(p) && d.IsDir():
			return fs.SkipDir
		case core.Skip(p) || d.IsDir():
			return nil
		}
		switch name, dir := d.Name(), path.Dir(p); {
		case name == "bunfig.toml" || name == ".npmrc" || name == ".env" || strings.HasPrefix(name, ".env."):
			lines = append(lines, p+": is not admitted; Trebi makes each setting of Bun")
		case (name == bunConfig || name == bunLockFile) && dir != "." && dir != runtimeFolder:
			lines = append(lines, p+": is not admitted; an app has one "+name+" at its root")
		}
		return nil
	})
	if err != nil {
		lines = append(lines, "Bun file check: "+err.Error())
	}
	return lines
}

// bunLock is the part of bun.lock that Trebi reads.
type bunLock struct {
	Packages map[string][]any `yaml:"packages"`
}

// readBunLock reads bun.lock. It is JSON with a comma after the last item, which YAML reads.
func readBunLock(fsys fs.FS) (bunLock, error) {
	var lock bunLock
	raw, err := fs.ReadFile(fsys, bunLockFile)
	if err != nil {
		return lock, err
	}
	return lock, yaml.Unmarshal(raw, &lock)
}

// referenceLines refuses a line that brings the Bun types into app code: the
// types step then admits the Bun global. The sum of the package protects its folder.
func referenceLines(fsys fs.FS, _ string, _ Manifest) []string {
	var lines []string
	err := fs.WalkDir(fsys, ".", func(p string, d fs.DirEntry, err error) error {
		switch {
		case err != nil:
			return err
		case d.IsDir() && (core.Skip(p+"/") || p == runtimeFolder):
			return fs.SkipDir
		case d.IsDir() || core.Skip(p) || path.Ext(p) != ".ts" && path.Ext(p) != ".tsx":
			return nil
		}
		raw, err := fs.ReadFile(fsys, p)
		if err == nil && bunReferenceRE.Match(raw) {
			lines = append(lines, p+`: remove the "/// <reference" line of the Bun types; app code does not use the Bun API`)
		}
		return err
	})
	if err != nil {
		return append(lines, "Bun reference check: "+err.Error())
	}
	return lines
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
