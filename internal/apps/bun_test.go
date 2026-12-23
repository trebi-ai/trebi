package apps

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync/atomic"
	"testing"

	atb "github.com/trebi-ai/agent-toolbed"

	"github.com/trebi-ai/trebi/internal/artifacts"
	"github.com/trebi-ai/trebi/internal/hometest"
)

func TestBunBinNoTool(t *testing.T) {
	t.Parallel()
	cause := errors.New("no download")
	b := NewBun(&fakeBun{err: cause}, t.TempDir())
	if _, err := b.Bin(t.Context(), false); !errors.Is(err, artifacts.ErrNoBun) || !errors.Is(err, cause) {
		t.Fatalf("err = %v", err)
	}
	ctx, cancel := context.WithCancel(t.Context())
	cancel()
	if _, err := b.Bin(ctx, false); !errors.Is(err, context.Canceled) || errors.Is(err, artifacts.ErrNoBun) {
		t.Fatalf("an ended context: %v", err)
	}
}

func TestBunEnv(t *testing.T) {
	t.Parallel()
	got := NewBun(nil, "/b").Env([]string{"HOME=/h", "BUN_OPTIONS=--preload=/x.ts", "NO_COLOR=0"})
	want := []string{"HOME=/h", "BUN_INSTALL_CACHE_DIR=/b/cache", "BUN_OPTIONS=", "BUN_RUNTIME_TRANSPILER_CACHE_PATH=/b/transpiled", "DO_NOT_TRACK=1", "NO_COLOR=1"}
	if !slices.Equal(got, want) {
		t.Fatalf("env = %q, want %q", got, want)
	}
}

func TestBunServeArgs(t *testing.T) {
	t.Parallel()
	head := []string{"run", "--config=/dev/null", "--no-env-file", "--no-install", "--no-macros", "--no-addons", "--no-ffi-cc", "--no-orphans"}
	b := NewBun(nil, "/bun")
	a := App{Manifest: Manifest{Service: &ServiceSpec{Script: "src/server.ts"}}}
	for name, tc := range map[string]struct{ got, want []string }{
		"a service": {b.ServeArgs("/b", a), append(slices.Clone(head), "/b/src/server.ts")},
		"a tool":    {b.ToolArgs("/b", a, Tool{Script: "src/cli.ts"}), append(slices.Clone(head), "/b/src/cli.ts")},
	} {
		if !slices.Equal(tc.got, tc.want) {
			t.Errorf("%s:\n got %q\nwant %q", name, tc.got, tc.want)
		}
	}
}

// fakeBun is a stand-in for Bun: a shell script that records each call with
// its folder and its cache folder. It is also the exactTools that gives the script.
// The file fail makes an install fail. After serve, `run` starts the helper
// service. For the checker, the file tests/FAKE_FAIL of the bundle names the
// step that fails. A page build writes "built".
type fakeBun struct {
	dir       string
	err       error
	gone      atomic.Bool  // no Bun is on the machine
	downloads atomic.Int32 // the calls that asked for a download while gone
}

type bunCall struct{ dir, cacheDir, check, url, args string }

const fakeBunScript = `#!/bin/sh
d="$(dirname "$0")"
echo "$PWD|$BUN_INSTALL_CACHE_DIR|$TREBI_APP_CHECK|$TREBI_URL|$*" >> "$d/calls"
if [ "$1" = install ] && [ -e "$d/fail" ]; then echo "fake bun: failed on purpose" >&2; exit 1; fi
if [ "$1 $2" = "pm view" ]; then cat "$d/times" 2>/dev/null || { echo "fake bun: no network" >&2; exit 1; }; exit 0; fi
case "$*" in *--frozen-lockfile) ;; "install "*) echo '{"packages":{}}' > bun.lock ;; esac
case "$*" in
"install "*) step=lock ;;
"fmt "*--check) step=format ;;
"lint "*) step=lint ;;
"check "*) step=types ;;
"test "*) step=tests ;;
"build "*) step=page ;;
*) step="" ;;
esac
if [ -n "$step" ] && [ "$(cat tests/FAKE_FAIL 2>/dev/null)" = "$step" ]; then cat tests/FAKE_OUTPUT >&2 2>/dev/null; echo "fake bun: $step failed on purpose" >&2; exit 1; fi
for a in "$@"; do case "$a" in --outfile=*) echo built > "${a#--outfile=}" ;; esac; done
if [ "$1" = run ] && [ -f "$d/echo" ]; then echo '{"activity":"Drew one"}'; cat; exit 0; fi
if [ "$1" = run ] && [ -f "$d/service" ]; then
	mkdir -p "$TREBI_APP_DATA"
	TREBI_TEST_ISOLATED="$(cat "$d/isolated")" exec "$(cat "$d/service")" -test.run=^TestHelperService -- --trebi-test-service "$@"
fi
`

func (f *fakeBun) Exact(_ context.Context, _ atb.Exact, install bool) (string, error) {
	if f.gone.Load() {
		if install {
			f.downloads.Add(1)
		}
		return "", errors.New("no copy")
	}
	return filepath.Join(f.dir, "bun"), f.err
}

func (f *fakeBun) serve(t *testing.T) {
	t.Helper()
	exe, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	for name, body := range map[string]string{"service": exe, "isolated": hometest.Dir()} {
		if err := os.WriteFile(filepath.Join(f.dir, name), []byte(body), 0o644); err != nil {
			t.Fatal(err)
		}
	}
}

func (f *fakeBun) fail(t *testing.T) {
	t.Helper()
	if err := os.WriteFile(filepath.Join(f.dir, "fail"), nil, 0o644); err != nil {
		t.Fatal(err)
	}
}

// all lists the arguments of each call.
func (f *fakeBun) all(t *testing.T) []string {
	t.Helper()
	raw, err := os.ReadFile(filepath.Join(f.dir, "calls"))
	if err != nil {
		t.Fatal(err)
	}
	var out []string
	for _, line := range strings.Split(strings.TrimSpace(string(raw)), "\n") {
		out = append(out, strings.SplitN(line, "|", 5)[4])
	}
	return out
}

// calls lists the calls of the subcommand verb.
func (f *fakeBun) calls(t *testing.T, verb string) []bunCall {
	t.Helper()
	raw, err := os.ReadFile(filepath.Join(f.dir, "calls"))
	if err != nil {
		t.Fatal(err)
	}
	var out []bunCall
	for _, line := range strings.Split(strings.TrimSpace(string(raw)), "\n") {
		p := strings.SplitN(line, "|", 5)
		if strings.HasPrefix(p[4], verb+" ") {
			out = append(out, bunCall{p[0], p[1], p[2], p[3], p[4]})
		}
	}
	return out
}

func newFakeBun(t *testing.T) *fakeBun {
	t.Helper()
	f := &fakeBun{dir: t.TempDir()}
	if err := os.WriteFile(filepath.Join(f.dir, "bun"), []byte(fakeBunScript), 0o755); err != nil {
		t.Fatal(err)
	}
	return f
}
