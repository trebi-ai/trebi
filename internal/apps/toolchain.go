package apps

import (
	"context"
	"errors"
	"io/fs"
	"path/filepath"

	"github.com/trebi-ai/trebi/internal/artifacts"
	"github.com/trebi-ai/trebi/internal/home"
	"github.com/trebi-ai/trebi/internal/procgroup"
)

// toolchain is the program that installs and runs the code of one runtime.
type toolchain interface {
	Name() string
	// Ready checks that the program is here. With install, it can download it.
	Ready(ctx context.Context, install bool) error
	Install(ctx context.Context, dir string, m Manifest) ([]byte, error)
	Env(base []string) []string
	// checkPlan is the steps of a check in their order. fixPlan is the commands that change the files.
	checkPlan(fsys fs.FS, dir string, m Manifest) []checkCommand
	fixPlan(fsys fs.FS, dir string, m Manifest) []checkCommand
	Command(dir string, env []string, args ...string) (procgroup.Command, error)
	ServeArgs(dir string, a App) []string
	ToolArgs(dir string, a App, t Tool) []string
	Label(m Manifest) string
}

// Toolchains holds the runtimes of this machine.
type Toolchains struct {
	UV   *UV
	Bun  *Bun
}

var (
	_ toolchain = (*UV)(nil)
	_ toolchain = (*Bun)(nil)

	errNoRuntime = errors.New("the app names no runtime")
)

// For gives the toolchain of the runtime of m. Errors: artifacts.ErrNoUV,
// artifacts.ErrNoBun, errNoRuntime.
func (t Toolchains) For(m Manifest) (toolchain, error) { //nolint:revive // callers use only its methods
	switch m.RuntimeKind() {
	case RuntimeUV:
		if t.UV == nil {
			return nil, artifacts.ErrNoUV
		}
		return t.UV, nil
	case RuntimeBun:
		if t.Bun == nil {
			return nil, artifacts.ErrNoBun
		}
		return t.Bun, nil
	}
	return nil, errNoRuntime
}

// folders gives the data folder and the temporary folder of a process.
func (o EnvOpts) folders(artifactID string) (data, tmp string) {
	if o.DataDir != "" {
		// A probe gets its data folder from the check. Its temporary folder sits in it, so the removal of the folder removes both.
		return o.DataDir, filepath.Join(o.DataDir, "tmp")
	}
	return home.AppDataDir(artifactID), home.AppTmpDir(artifactID)
}
