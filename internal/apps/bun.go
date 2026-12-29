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
	"sync"
	"time"

	"golang.org/x/sync/errgroup"
	"gopkg.in/yaml.v3"

	atb "github.com/trebi-ai/agent-toolbed"
	core "github.com/trebi-ai/trebi-artifacts"

	"github.com/trebi-ai/trebi/internal/artifacts"
	"github.com/trebi-ai/trebi/internal/connectors/protocol"
	"github.com/trebi-ai/trebi/internal/home"
	"github.com/trebi-ai/trebi/internal/procgroup"
)

// minPackageAge is how old a package version must be. The registry removes most bad versions within that time.
const minPackageAge = 72 * time.Hour

// packageViews is how many requests to the registry run at one time.
const packageViews = 8

// syncOutput is the most output of one install that a caller keeps.
const syncOutput = 64 << 10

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
	aged  agedPackages
}

// NewBun makes the Bun runtime. bunDir is under the Trebi home.
func NewBun(tools exactTools, bunDir string) *Bun {
	return &Bun{tools: tools, dir: bunDir, aged: agedPackages{path: filepath.Join(bunDir, "aged.json")}}
}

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
	return home.WriteAtomic(file, bunLint, 0o600)
}

// Install downloads the packages of the lock of the app in dir, and runs no
// install script. It returns the combined output, at most 64 KiB. Errors:
// artifacts.ErrNoBun, the exit error of Bun, and the end of ctx.
func (b *Bun) Install(ctx context.Context, dir string) ([]byte, error) {
	return b.run(ctx, dir, append(bunInstallArgs(), "--frozen-lockfile")...)
}

// Relock is Install that writes the lock file. It picks no version that is
// less than minPackageAge old, except for a package of runtime.bun.recent. It
// returns the output and the errors as Install does.
func (b *Bun) Relock(ctx context.Context, dir string, m Manifest) ([]byte, error) {
	args := append(bunInstallArgs(), fmt.Sprintf("--minimum-release-age=%d", int(minPackageAge.Seconds())))
	for _, entry := range m.recent() {
		name, _ := splitPackage(entry)
		args = append(args, "--minimum-release-age-excludes="+name)
	}
	return b.run(ctx, dir, args...)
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

// BuildPageMap builds the page of the app in dir as BuildPage does, and gives its bytes and its source map. The map names each file from a folder of dir. Errors: those of Install.
func (b *Bun) BuildPageMap(ctx context.Context, dir string) (js, sourceMap []byte, err error) {
	const out, file = ".map", "app.js"
	log, err := b.run(ctx, dir, append(bunBuildArgs(), "--sourcemap=external", "--outdir="+out, "--entry-naming="+file)...)
	if err != nil {
		return nil, nil, fmt.Errorf("%w: %s", err, log)
	}
	if js, err = os.ReadFile(filepath.Join(dir, out, file)); err != nil {
		return nil, nil, err
	}
	sourceMap, err = os.ReadFile(filepath.Join(dir, out, file+".map"))
	return js, sourceMap, err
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
func (b *Bun) ToolArgs(dir string, t Tool) []string {
	return bunRunArgs(dir, t.Script)
}

// Label is the runtime that a person sees.
func (b *Bun) Label() string { return "bun " + BunVersion }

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
func (b *Bun) checkPlan(fsys fs.FS, m Manifest) []checkCommand {
	types := []string{"check", "--no-script", "--module", "preserve", "--moduleResolution", "bundler", "--allowImportingTsExtensions",
		"--noEmit", "--strict", "--noUncheckedIndexedAccess", "--types", "node", "--lib", "esnext,dom,dom.iterable,dom.asynciterable"}
	plan := []checkCommand{
		{step: StepBundle},
		{step: StepLock, args: append(bunInstallArgs(), "--frozen-lockfile")},
		{step: StepPackages},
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
func (b *Bun) fixPlan(fsys fs.FS) []checkCommand {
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

// bunLockLines refuses a package of the lock with no checksum, from another registry, or with an install script.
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
		// The second item is the address of another registry. The age check asks only npm.
		if len(entry) > 1 {
			if addr, ok := entry[1].(string); ok && addr != "" && addr != sum {
				add("the package " + name + " comes from " + addr + ", and not from the npm registry")
			}
		}
		for _, part := range entry {
			if meta, ok := part.(map[string]any); ok && meta["hasInstallScript"] == true {
				add("the package " + name + " has an install script, and Trebi runs none")
			}
		}
	}
	return lines
}

// bunFileLines refuses a file that changes what Bun reads.
func bunFileLines(fsys fs.FS) []string {
	var lines []string
	paths, err := filesOf(fsys)
	if err != nil {
		return []string{"Bun file check: " + err.Error()}
	}
	for _, p := range paths {
		switch name, dir := path.Base(p), path.Dir(p); {
		case name == "bunfig.toml" || name == ".npmrc" || name == ".env" || strings.HasPrefix(name, ".env."):
			lines = append(lines, p+": is not admitted; Trebi makes each setting of Bun")
		case (name == bunConfig || name == bunLockFile) && dir != "." && dir != runtimeFolder:
			lines = append(lines, p+": is not admitted; an app has one "+name+" at its root")
		}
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

// packageLines is the faults of the installed packages of the app in dir,
// sorted, one line each that starts with the package. Errors: artifacts.ErrNoBun,
// the exit error of Bun with its output, and the end of ctx.
func (b *Bun) packageLines(ctx context.Context, dir string, m Manifest) ([]string, error) {
	lock, err := readBunLock(os.DirFS(dir))
	if err != nil {
		return nil, err
	}
	held := map[string]bool{}
	for _, entry := range lock.Packages {
		if len(entry) > 0 {
			if id, ok := entry[0].(string); ok && id != bunPackageEntry {
				held[id] = true
			}
		}
	}
	lines, err := nativeLines(dir)
	if err != nil {
		return nil, err
	}
	recent := m.recent()
	var young []string // the versions whose age counts
	for id := range held {
		if !slices.Contains(recent, id) {
			young = append(young, id)
		}
	}
	for _, entry := range recent {
		if !held[entry] {
			lines = append(lines, entry+": is in runtime.bun.recent, but bun.lock does not hold it")
		}
	}
	old, err := b.ageLines(ctx, dir, young)
	lines = append(lines, old...)
	slices.Sort(lines)
	return lines, err
}

// ageLines is one line for each version of ids, <name>@<version>, that is not
// minPackageAge old. It asks the registry only about a version that did not
// pass before. Errors: those of packageLines.
func (b *Bun) ageLines(ctx context.Context, dir string, ids []string) ([]string, error) {
	aged, err := b.aged.load()
	if err != nil {
		return nil, err
	}
	ask := map[string][]string{} // the name of a package, and its versions to ask about
	for _, id := range ids {
		if !aged[id] {
			name, version := splitPackage(id)
			ask[name] = append(ask[name], version)
		}
	}
	var (
		mu            sync.Mutex
		lines, passed []string
	)
	g, gctx := errgroup.WithContext(ctx)
	g.SetLimit(packageViews)
	for name, versions := range ask {
		g.Go(func() error {
			times, err := b.published(gctx, dir, name)
			if err != nil {
				return err
			}
			mu.Lock()
			defer mu.Unlock()
			for _, v := range versions {
				id := name + "@" + v
				switch at, ok := times[v]; {
				case !ok:
					lines = append(lines, id+": the registry does not say when it was published")
				case time.Since(at) < minPackageAge:
					lines = append(lines, id+": was published "+at.UTC().Format(time.RFC3339)+", less than 3 days ago. "+
						"Use an older version, wait, or name it in runtime.bun.recent of trebi.json for an urgent update")
				default:
					passed = append(passed, id)
				}
			}
			return nil
		})
	}
	err = g.Wait()
	// The versions that passed stay, also when another request failed.
	if addErr := b.aged.add(passed); err == nil {
		err = addErr
	}
	return lines, err
}

// published gives each version of the package name with its publish time. A
// name that Bun can read as a flag has none. Errors: those of packageLines.
func (b *Bun) published(ctx context.Context, dir, name string) (map[string]time.Time, error) {
	if strings.HasPrefix(name, "-") {
		return nil, nil
	}
	c, err := b.Command(dir, protocol.BaseEnv(os.Environ()), append([]string{"pm", "view", name, "time", "--json"}, bunQuiet()...)...)
	if err != nil {
		return nil, err
	}
	// Stdout is whole: a package with many versions is large. Run gives stderr.
	var out bytes.Buffer
	c.Stdout = &out
	msg, err := c.Run(ctx, syncOutput)
	if err != nil {
		return nil, errors.Join(fmt.Errorf("bun pm view %s: %w: %s", name, err, bytes.TrimSpace(append(msg, out.Bytes()...))), ctx.Err())
	}
	var raw map[string]any
	if err := json.Unmarshal(out.Bytes(), &raw); err != nil {
		return nil, fmt.Errorf("bun pm view %s: %w", name, err)
	}
	times := map[string]time.Time{}
	for version, v := range raw {
		s, _ := v.(string)
		if at, err := time.Parse(time.RFC3339, s); err == nil {
			times[version] = at
		}
	}
	return times, nil
}

// splitPackage splits <name>@<version>. The name of a scoped package starts with @.
func splitPackage(id string) (name, version string) {
	if i := strings.LastIndex(id, "@"); i > 0 {
		return id[:i], id[i+1:]
	}
	return id, ""
}

// nativeLines is one line for each package under node_modules of dir that holds native code.
func nativeLines(dir string) ([]string, error) {
	found := map[string]string{} // the name of a package, and its first native file
	err := fs.WalkDir(os.DirFS(dir), "node_modules", func(p string, d fs.DirEntry, err error) error {
		if err != nil || d.IsDir() || !nativeFile(p) {
			return err
		}
		parts := strings.Split(p[strings.LastIndex(p, "node_modules/")+len("node_modules/"):], "/")
		n := 1
		if strings.HasPrefix(parts[0], "@") {
			n = 2
		}
		name := strings.Join(parts[:min(n, len(parts))], "/")
		if _, ok := found[name]; !ok {
			found[name] = p
		}
		return nil
	})
	if errors.Is(err, fs.ErrNotExist) {
		err = nil // no package is installed
	}
	var lines []string
	for name, file := range found {
		lines = append(lines, name+": holds native code ("+file+"), and an app cannot load it")
	}
	return lines, err
}

// agedPackages is the memory of the package versions that are old enough, which
// stay so. Two processes can lose an entry of each other; the next check asks
// the registry again.
type agedPackages struct {
	path string
	mu   sync.Mutex
}

// load reads the versions. A file that is not there or does not parse holds none.
func (a *agedPackages) load() (map[string]bool, error) {
	raw, err := os.ReadFile(a.path)
	if err != nil && !errors.Is(err, fs.ErrNotExist) {
		return nil, err
	}
	var names []string
	if json.Unmarshal(raw, &names) != nil {
		names = nil
	}
	out := make(map[string]bool, len(names))
	for _, n := range names {
		out[n] = true
	}
	return out, nil
}

func (a *agedPackages) add(names []string) error {
	if len(names) == 0 {
		return nil
	}
	a.mu.Lock()
	defer a.mu.Unlock()
	have, err := a.load()
	if err != nil {
		return err
	}
	for _, n := range names {
		have[n] = true
	}
	raw, err := json.Marshal(slices.Sorted(maps.Keys(have)))
	if err != nil {
		return err
	}
	if err := os.MkdirAll(filepath.Dir(a.path), 0o700); err != nil {
		return err
	}
	return home.WriteAtomic(a.path, raw, 0o600)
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
