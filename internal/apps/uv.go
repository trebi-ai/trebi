package apps

import (
	"context"
	"errors"
	"io/fs"
	"os"
	"os/exec"
	"path/filepath"

	"github.com/trebi-ai/trebi/internal/artifacts"
	"github.com/trebi-ai/trebi/internal/connectors/protocol"
	"github.com/trebi-ai/trebi/internal/home"
	"github.com/trebi-ai/trebi/internal/procgroup"
)

// ToolbedUV is the uv runtime of this machine. Trebi looks for uv in the bin
// folder of toolbed first, then on the PATH of the process. The cache and
// the Python are in the Trebi home.
func ToolbedUV() *UV {
	return NewUV(filepath.Join(home.ToolbedDir(), "bin")+string(os.PathListSeparator)+os.Getenv("PATH"), home.UVCacheDir(), home.UVPythonDir())
}

// syncOutput is the most output of one uv sync that a caller keeps.
const syncOutput = 64 << 10

// UV runs uv, which installs the Python part of an app. The cache and the
// Python installs are in the Trebi home, so no app reads a cache on an
// external disk.
type UV struct {
	search    string // a PATH value: Trebi looks for uv in each folder
	cacheDir  string
	pythonDir string
}

// NewUV makes the uv runtime. search is a PATH value: the daemon passes the
// bin folder of toolbed and then its own PATH. cacheDir and pythonDir are
// under the Trebi home.
func NewUV(search, cacheDir, pythonDir string) *UV {
	return &UV{search: search, cacheDir: cacheDir, pythonDir: pythonDir}
}

// Bin returns the path of uv. It looks again at each call, so an install of
// uv after the start works. Errors: artifacts.ErrNoUV.
func (u *UV) Bin() (string, error) {
	for _, dir := range filepath.SplitList(u.search) {
		if dir == "" {
			continue
		}
		if bin, err := exec.LookPath(filepath.Join(dir, "uv")); err == nil {
			return bin, nil
		}
	}
	return "", artifacts.ErrNoUV
}

// Env returns base plus the variables of uv. Each variable of base with the
// same name is replaced. UV_NO_CONFIG stops a uv.toml of the user, and
// only-managed stops every Python that Trebi does not manage.
func (u *UV) Env(base []string) []string {
	own := map[string]string{
		"UV_CACHE_DIR":          u.cacheDir,
		"UV_PYTHON_INSTALL_DIR": u.pythonDir,
		"UV_PYTHON_PREFERENCE":  "only-managed",
		"UV_NO_CONFIG":          "1",
		"UV_NO_PROGRESS":        "1",
	}
	return mergeEnv(base, own)
}

// Sync runs `uv sync --frozen` in dir with the Python of the app. It
// returns the combined output, at most 64 KiB. Errors: artifacts.ErrNoUV,
// the exit error of uv, and the end of ctx.
func (u *UV) Sync(ctx context.Context, dir, python string) ([]byte, error) {
	return u.run(ctx, dir, "sync", "--frozen", "--python", python)
}

// Lock writes uv.lock of the app in dir. It returns the output and the errors
// as Sync does.
func (u *UV) Lock(ctx context.Context, dir string, m Manifest) ([]byte, error) {
	return u.run(ctx, dir, "lock", "--python", m.python())
}

// Command is a command of uv in dir: `uv` and args. The caller runs it.
// Errors: artifacts.ErrNoUV.
func (u *UV) Command(dir string, env []string, args ...string) (procgroup.Command, error) {
	bin, err := u.Bin()
	if err != nil {
		return procgroup.Command{}, err
	}
	return procgroup.Command{Args: append([]string{bin}, args...), Dir: dir, Env: u.Env(env)}, nil
}

func (u *UV) Name() string { return string(RuntimeUV) }

// Ready finds uv. Trebi does not install it. Errors: artifacts.ErrNoUV.
func (u *UV) Ready(context.Context, bool) error {
	_, err := u.Bin()
	return err
}

// Install installs the packages of the app in dir.
func (u *UV) Install(ctx context.Context, dir string, m Manifest) ([]byte, error) {
	return u.Sync(ctx, dir, m.python())
}

// ServeArgs runs the service of a. uv has no sandbox.
func (u *UV) ServeArgs(_ string, a App, _ Grant) []string {
	return []string{"run", "--frozen", a.Manifest.Service.Script}
}

// ToolArgs runs the tool t from any folder.
func (u *UV) ToolArgs(dir string, _ App, t Tool, _ Grant) []string {
	return []string{"run", "--frozen", "--project", dir, t.Script}
}

// Label is the runtime that a person sees.
func (u *UV) Label(m Manifest) string {
	if p := m.python(); p != "" {
		return "uv " + p
	}
	return ""
}

// checkPlan is the plan of a check of a Python app.
func (u *UV) checkPlan(fs.FS, string, Manifest) []checkCommand {
	return []checkCommand{
		{step: StepBundle},
		{step: StepLock, args: []string{"lock", "--check"}},
		{step: StepSync, args: []string{"sync", "--frozen"}},
		{step: StepFormat, args: []string{"run", "--frozen", "ruff", "format", "--check"}},
		{step: StepLint, args: []string{"run", "--frozen", "ruff", "check", "--extend-select", "T20"}},
		{step: StepTypes, args: []string{"run", "--frozen", "ty", "check"}},
		{step: StepTests, args: []string{"run", "--frozen", "pytest", "-q"}},
		{step: StepHealth},
		{step: StepRender},
	}
}

// fixPlan formats the code.
func (u *UV) fixPlan(fs.FS, string, Manifest) []checkCommand {
	return []checkCommand{
		{step: StepFormat, args: []string{"run", "--frozen", "ruff", "format"}},
		{step: StepLint, args: []string{"run", "--frozen", "ruff", "check", "--fix"}},
	}
}

func (u *UV) run(ctx context.Context, dir string, args ...string) ([]byte, error) {
	c, err := u.Command(dir, protocol.BaseEnv(os.Environ()), args...)
	if err != nil {
		return nil, err
	}
	out, err := c.Run(ctx, syncOutput)
	if err != nil && ctx.Err() != nil {
		// The deadline killed uv: its exit error alone does not show why.
		err = errors.Join(err, ctx.Err())
	}
	return out, err
}
