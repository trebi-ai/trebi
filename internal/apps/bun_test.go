package apps

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"slices"
	"strconv"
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
		"a tool":    {b.ToolArgs("/b", Tool{Script: "src/cli.ts"}), append(slices.Clone(head), "/b/src/cli.ts")},
	} {
		if !slices.Equal(tc.got, tc.want) {
			t.Errorf("%s:\n got %q\nwant %q", name, tc.got, tc.want)
		}
	}
}

// fakeBun is a stand-in for Bun: a shell script that records each call. It is
// also the exactTools that gives the script. Files next to the script are its
// orders: fail makes an install fail, hold makes the next call wait for
// release, service makes `run` start the helper service, and echo makes `run`
// give its input back. For the checker, the file tests/FAKE_FAIL of the bundle
// names the step that fails. A page build writes "built".
type fakeBun struct {
	dir       string
	err       error
	gone      atomic.Bool  // no Bun is on the machine
	downloads atomic.Int32 // the calls that asked for a download while gone
}

type bunCall struct {
	dir  string
	args string // joined with spaces
	env  map[string]string
}

const fakeBunScript = `#!/bin/sh
d="$(dirname "$0")"
echo "$$" >> "$d/begun"
{ echo "call"; echo "dir=$PWD"; echo "args=$*"; env; } > "$d/calls.$$"
cat "$d/calls.$$" >> "$d/calls"
rm -f "$d/calls.$$"
if [ -e "$d/hold" ]; then
	rm -f "$d/hold"
	while [ ! -e "$d/release" ]; do sleep 0.02; done
fi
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
if [ -n "$step" ] && [ "$(cat tests/FAKE_FAIL 2>/dev/null)" = "$step" ]; then echo "fake bun: $step failed on purpose" >&2; exit 1; fi
for a in "$@"; do case "$a" in --outfile=*) echo built > "${a#--outfile=}" ;; esac; done
if [ "$1" = run ] && [ -f "$d/echo" ]; then echo '{"activity":"Drew one"}'; cat; exit 0; fi
if [ "$1" = run ] && [ -f "$d/service" ]; then
	mkdir -p "$TREBI_APP_DATA"
	if [ -f "$d/mode" ]; then cp "$d/mode" "$TREBI_APP_DATA/mode"; fi
	TREBI_TEST_ISOLATED="$(cat "$d/isolated")" exec "$(cat "$d/service")" -test.run=^TestHelperService -- --trebi-test-service "$@"
fi
`

func newFakeBun(t *testing.T) *fakeBun {
	t.Helper()
	f := &fakeBun{dir: t.TempDir()}
	if err := os.WriteFile(filepath.Join(f.dir, "bun"), []byte(fakeBunScript), 0o755); err != nil {
		t.Fatal(err)
	}
	return f
}

func (f *fakeBun) Exact(_ context.Context, _ atb.Exact, install bool) (string, error) {
	if f.gone.Load() {
		if install {
			f.downloads.Add(1)
		}
		return "", errors.New("no copy")
	}
	return filepath.Join(f.dir, "bun"), f.err
}

// bun is the runtime on the fake, with caches of its own.
func (f *fakeBun) bun() *Bun { return NewBun(f, filepath.Join(f.dir, "caches")) }

func (f *fakeBun) write(name, body string) {
	_ = os.WriteFile(filepath.Join(f.dir, name), []byte(body), 0o644)
}

// serve makes each `run` start the helper service in place of the program of an app.
func (f *fakeBun) serve(t *testing.T) {
	t.Helper()
	exe, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	f.write("service", exe)
	// The marker of hometest makes the helper keep the home of this run: it isolates nothing again.
	f.write("isolated", hometest.Dir())
}

// mode sets the mode of each helper service that starts from now.
func (f *fakeBun) mode(mode string) { f.write("mode", mode) }

// fail makes each install fail, until heal.
func (f *fakeBun) fail() { f.write("fail", "") }

func (f *fakeBun) heal() { _ = os.Remove(filepath.Join(f.dir, "fail")) }

// hold makes the next call wait for release.
func (f *fakeBun) hold() { f.write("hold", "") }

func (f *fakeBun) release() { f.write("release", "") }

// calls lists the calls so far. With verb, only those of that subcommand.
func (f *fakeBun) calls(t *testing.T, verb ...string) []bunCall {
	t.Helper()
	var out []bunCall
	for _, record := range strings.Split(f.read(t, "calls"), "call\n") {
		if record == "" {
			continue
		}
		c := bunCall{env: map[string]string{}}
		for _, line := range strings.Split(strings.TrimSpace(record), "\n") {
			k, v, _ := strings.Cut(line, "=")
			switch k {
			case "dir":
				c.dir = v
			case "args":
				c.args = v
			default:
				c.env[k] = v
			}
		}
		if len(verb) == 0 || slices.Contains(verb, c.verb()) {
			out = append(out, c)
		}
	}
	return out
}

// begun lists the pids of the calls so far. A call that starts the helper service is the helper.
func (f *fakeBun) begun(t *testing.T) []int {
	t.Helper()
	var out []int
	for _, line := range strings.Fields(f.read(t, "begun")) {
		pid, err := strconv.Atoi(line)
		if err != nil {
			t.Fatal(err)
		}
		out = append(out, pid)
	}
	return out
}

// read is a record of the fake. It is empty before the first call.
func (f *fakeBun) read(t *testing.T, name string) string {
	t.Helper()
	raw, err := os.ReadFile(filepath.Join(f.dir, name))
	if err != nil && !errors.Is(err, os.ErrNotExist) {
		t.Fatal(err)
	}
	return string(raw)
}

// verb is the subcommand of the call.
func (c bunCall) verb() string {
	verb, _, _ := strings.Cut(c.args, " ")
	return verb
}

// verbs lists the subcommand of each call.
func verbs(calls []bunCall) string {
	out := make([]string, len(calls))
	for i, c := range calls {
		out[i] = c.verb()
	}
	return strings.Join(out, " ")
}

// realPath is p with its symbolic links resolved, as the process sees its folder.
func realPath(t *testing.T, p string) string {
	t.Helper()
	real, err := filepath.EvalSymlinks(p)
	if err != nil {
		t.Fatal(err)
	}
	return real
}
