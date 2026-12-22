package apps

import (
	"context"
	"errors"
	"fmt"
	"maps"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync"

	atb "github.com/trebi-ai/agent-toolbed"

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
