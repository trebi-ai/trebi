package apps

import (
	"context"
	"errors"
	"io/fs"
	"net/url"
	"path/filepath"
	"slices"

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
	ServeArgs(dir string, a App, g Grant) []string
	ToolArgs(dir string, a App, t Tool, g Grant) []string
	Label(m Manifest) string
}

// Grant is what one process of an app may use.
type Grant struct {
	Bundle, Data, Tmp string
	Port              int      // zero for a tool
	Daemon            string   // host:port of Trebi, or empty
	Env               []string // the names that the process can read, sorted
	WorkDir           string   // the folder of the caller of a tool, or empty
}

// Toolchains holds the runtimes of this machine.
type Toolchains struct {
	UV   *UV
	Deno *Deno
	Bun  *Bun
}

var (
	_ toolchain = (*UV)(nil)
	_ toolchain = (*Deno)(nil)
	_ toolchain = (*Bun)(nil)

	errNoRuntime = errors.New("the app names no runtime")
)

// For gives the toolchain of the runtime of m. Errors: artifacts.ErrNoUV,
// artifacts.ErrNoDeno, artifacts.ErrNoBun, errNoRuntime.
func (t Toolchains) For(m Manifest) (toolchain, error) { //nolint:revive // callers use only its methods
	switch m.RuntimeKind() {
	case RuntimeUV:
		if t.UV == nil {
			return nil, artifacts.ErrNoUV
		}
		return t.UV, nil
	case RuntimeDeno:
		if t.Deno == nil {
			return nil, artifacts.ErrNoDeno
		}
		return t.Deno, nil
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

// grant is what the process of a in dir may use. The names of the
// environment do not depend on the values, because Deno throws on a read of a
// name that it does not allow. The process reaches Trebi only when the app
// declares a use of it.
func (s *Supervisor) grant(a App, dir string, o EnvOpts) Grant {
	data, tmp := o.folders(a.ArtifactID)
	g := Grant{Bundle: dir, Data: data, Tmp: tmp, Port: o.Port, WorkDir: o.WorkDir, Env: append([]string{
		"PORT", "TMPDIR", "TREBI_URL", "TREBI_APP_BASE", checkFlag, "TREBI_APP_DATA",
		"TREBI_APP_DB", "TREBI_APP_ID", "TREBI_APP_TOKEN", "TREBI_APP_URL",
	}, a.Manifest.Secrets...)}
	slices.Sort(g.Env)
	c := a.Manifest.Capabilities
	if o.Check || o.Token == "" || (!c.Ask && c.Notify == nil && len(c.Connectors.Read)+len(c.Connectors.Write) == 0) {
		return g
	}
	s.mu.Lock()
	localURL := s.localURL
	s.mu.Unlock()
	if u, err := url.Parse(localURL); err == nil {
		g.Daemon = u.Host
	}
	return g
}
