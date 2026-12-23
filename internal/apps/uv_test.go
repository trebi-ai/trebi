package apps

import (
	"cmp"
	"context"
	"errors"
	"os"
	"os/exec"
	"path/filepath"
	"reflect"
	"strconv"
	"strings"
	"testing"

	"github.com/trebi-ai/trebi/internal/artifacts"
	"github.com/trebi-ai/trebi/internal/home"
	"github.com/trebi-ai/trebi/internal/hometest"
)

// fakeUV is a stand-in for uv: a shell script in a temp folder. Each call
// adds one record to the file calls: the folder, the arguments, the
// environment, and the files of the folder. It adds `begin` with its pid to
// the file marks when it starts, and `end` when it ends, so a test sees
// which calls overlapped. The file exit holds the exit code; the fake reads
// FAKE_UV_EXIT when the test makes it. The file hold makes the next call
// wait for the file release. For the checker, the file tests/FAKE_FAIL of
// the bundle names the step that fails, and tests/FAKE_HOLD names the step
// that waits for the file release.
type fakeUV struct {
	dir string
}

// uvCall is one call of the fake uv.
type uvCall struct {
	dir   string
	args  []string
	env   map[string]string
	files []string // the files of the folder, as the call began
}

// mark is the begin or the end of one call of the fake uv.
type mark struct {
	kind string
	pid  int
}

// fakeUVScript is the program of the fake uv. The env of uv holds a few keys only, so the fake reads its orders from files next to it. A `uv run` that is not one of the tools of a check starts the helper service. On `lock --python 3.12`, it writes uv.lock, as the scaffold of a new app calls it.
const fakeUVScript = `#!/bin/sh
d="$(dirname "$0")"
echo "begin $$" >> "$d/marks"
{
	echo "call"
	echo "dir=$PWD"
	for a in "$@"; do echo "arg=$a"; done
	env | LC_ALL=C sort
	find . -type f | LC_ALL=C sort | sed 's|^\./|file=|'
} > "$d/calls.$$"
cat "$d/calls.$$" >> "$d/calls"
rm -f "$d/calls.$$"
if [ -e "$d/hold" ]; then
	rm -f "$d/hold"
	while [ ! -e "$d/release" ]; do sleep 0.02; done
fi
case "$*" in
"lock --check") step=lock ;;
"sync --frozen") step=sync ;;
"run --frozen ruff format --check") step=format ;;
"run --frozen ruff check --extend-select T20") step=lint ;;
"run --frozen ty check") step=types ;;
"run --frozen pytest -q") step=tests ;;
*) step="" ;;
esac
if [ -n "$step" ] && [ "$(cat tests/FAKE_HOLD 2>/dev/null)" = "$step" ]; then
	while [ ! -e "$d/release" ]; do sleep 0.02; done
fi
echo "end $$" >> "$d/marks"
if [ -n "$step" ] && [ "$(cat tests/FAKE_FAIL 2>/dev/null)" = "$step" ]; then
	cat tests/FAKE_OUTPUT >&2 2>/dev/null
	echo "fake uv: $step failed on purpose" >&2
	exit 1
fi
code="$(cat "$d/exit" 2>/dev/null)"
if [ "$1" = run ] && [ -z "$step" ] && [ -f "$d/service" ]; then
	mkdir -p "$TREBI_APP_DATA"
	if [ -f "$d/mode" ]; then cp "$d/mode" "$TREBI_APP_DATA/mode"; fi
	TREBI_TEST_ISOLATED="$(cat "$d/isolated")" exec "$(cat "$d/service")" -test.run=^TestHelperService -- --trebi-test-service "$@"
fi
if [ -n "$code" ] && [ "$code" != "0" ]; then echo "fake uv: the install failed on purpose" >&2; fi
if [ "$*" = "lock --python 3.12" ] && [ "${code:-0}" = 0 ]; then echo "version = 1" > uv.lock; fi
exit "${code:-0}"
`

// exit sets the exit code of the next calls.
func (f *fakeUV) exit(code string) {
	_ = os.WriteFile(filepath.Join(f.dir, "exit"), []byte(code), 0o644)
}

// hold makes the next call wait for release.
func (f *fakeUV) hold() { _ = os.WriteFile(filepath.Join(f.dir, "hold"), nil, 0o644) }

// release ends the wait of the call that hold stopped.
func (f *fakeUV) release() { _ = os.WriteFile(filepath.Join(f.dir, "release"), nil, 0o644) }

// serve makes each `uv run` start the helper service in place of the program of an app. The mode file of the helper comes from mode.
func (f *fakeUV) serve(t *testing.T) {
	t.Helper()
	exe, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	// The marker of hometest makes the helper keep the home of this run: it isolates nothing again.
	for name, body := range map[string]string{"service": exe, "isolated": hometest.Dir()} {
		if err := os.WriteFile(filepath.Join(f.dir, name), []byte(body), 0o644); err != nil {
			t.Fatal(err)
		}
	}
}

// mode sets the mode of each helper service that starts from now.
func (f *fakeUV) mode(mode string) {
	_ = os.WriteFile(filepath.Join(f.dir, "mode"), []byte(mode), 0o644)
}

// calls lists the calls of the fake so far.
func (f *fakeUV) calls(t *testing.T) []uvCall {
	t.Helper()
	raw, err := os.ReadFile(filepath.Join(f.dir, "calls"))
	if errors.Is(err, os.ErrNotExist) {
		return nil
	}
	if err != nil {
		t.Fatal(err)
	}
	var out []uvCall
	for _, record := range strings.Split(string(raw), "call\n") {
		if strings.TrimSpace(record) == "" {
			continue
		}
		c := uvCall{env: map[string]string{}}
		for _, line := range strings.Split(strings.TrimSpace(record), "\n") {
			switch {
			case strings.HasPrefix(line, "dir="):
				c.dir = strings.TrimPrefix(line, "dir=")
			case strings.HasPrefix(line, "arg="):
				c.args = append(c.args, strings.TrimPrefix(line, "arg="))
			case strings.HasPrefix(line, "file="):
				c.files = append(c.files, strings.TrimPrefix(line, "file="))
			default:
				k, v, _ := strings.Cut(line, "=")
				c.env[k] = v
			}
		}
		out = append(out, c)
	}
	return out
}

// marks lists the marks of the calls of the fake so far, in order: begin and end, each with the pid of the call.
func (f *fakeUV) marks(t *testing.T) []mark {
	t.Helper()
	raw, err := os.ReadFile(filepath.Join(f.dir, "marks"))
	if errors.Is(err, os.ErrNotExist) {
		return nil
	}
	if err != nil {
		t.Fatal(err)
	}
	if len(raw) == 0 {
		return nil
	}
	var out []mark
	for _, line := range strings.Split(strings.TrimRight(string(raw), "\n"), "\n") {
		kind, pid, ok := strings.Cut(line, " ")
		n, err := strconv.Atoi(pid)
		if !ok || err != nil {
			t.Fatalf("the fake uv wrote a bad mark %q", line)
		}
		out = append(out, mark{kind: kind, pid: n})
	}
	return out
}

// begun lists the pids of the calls of the fake so far. A call that execs the helper service is the helper.
func (f *fakeUV) begun(t *testing.T) []int {
	t.Helper()
	var out []int
	for _, m := range f.marks(t) {
		if m.kind == "begin" {
			out = append(out, m.pid)
		}
	}
	return out
}

func TestUVBin(t *testing.T) {
	f := newFakeUV(t)
	for _, search := range []string{f.dir, f.dir + string(os.PathListSeparator) + "/no/such/dir"} {
		if bin, err := NewUV(search, "", "").Bin(); err != nil || bin != filepath.Join(f.dir, "uv") {
			t.Errorf("search %q: bin %q, err %v", search, bin, err)
		}
	}
	if _, err := NewUV("", "", "").Bin(); !errors.Is(err, artifacts.ErrNoUV) {
		t.Errorf("no search path: %v, want ErrNoUV", err)
	}
}

func TestUVEnv(t *testing.T) {
	t.Parallel()
	u := NewUV("", home.UVCacheDir(), home.UVPythonDir())
	base := []string{"HOME=/users/x", "UV_CACHE_DIR=/elsewhere/cache", "LANG=en_US"}
	got := map[string]string{}
	for _, kv := range u.Env(base) {
		k, v, _ := strings.Cut(kv, "=")
		got[k] = v
	}
	want := map[string]string{"HOME": "/users/x", "LANG": "en_US", "UV_CACHE_DIR": home.UVCacheDir(),
		"UV_PYTHON_INSTALL_DIR": home.UVPythonDir(), "UV_PYTHON_PREFERENCE": "only-managed", "UV_NO_CONFIG": "1", "UV_NO_PROGRESS": "1"}
	if !reflect.DeepEqual(got, want) {
		t.Fatalf("env %v, want %v", got, want)
	}
	for _, k := range []string{"UV_CACHE_DIR", "UV_PYTHON_INSTALL_DIR"} {
		if !strings.HasPrefix(got[k], home.Base()+string(os.PathSeparator)) {
			t.Errorf("%s = %q is not under the Trebi home %s", k, got[k], home.Base())
		}
	}
	if len(u.Env(nil)) != 5 {
		t.Fatalf("an empty base gives the five uv variables: %v", u.Env(nil))
	}
	// With no folders, the five names are set still, and they replace the base.
	got = map[string]string{}
	for _, kv := range NewUV("", "", "").Env([]string{"UV_CACHE_DIR=/elsewhere/cache", "UV_NO_PROGRESS=0", "NODIRTY"}) {
		k, v, _ := strings.Cut(kv, "=")
		got[k] = v
	}
	if want := map[string]string{"UV_CACHE_DIR": "", "UV_PYTHON_INSTALL_DIR": "", "UV_PYTHON_PREFERENCE": "only-managed", "UV_NO_CONFIG": "1", "UV_NO_PROGRESS": "1"}; !reflect.DeepEqual(got, want) {
		t.Fatalf("env %v, want %v", got, want)
	}
}

func TestUVSyncArgs(t *testing.T) {
	t.Setenv("FAKE_UV_EXIT", "0")
	f := newFakeUV(t)
	dir := t.TempDir()
	u := NewUV(f.dir, home.UVCacheDir(), home.UVPythonDir())
	if out, err := u.Sync(context.Background(), dir, "3.12"); err != nil || len(out) > 0 {
		t.Fatalf("sync: %v %q", err, out)
	}
	calls := f.calls(t)
	if len(calls) != 1 || !reflect.DeepEqual(calls[0].args, []string{"sync", "--frozen", "--python", "3.12"}) || calls[0].dir != realPath(t, dir) {
		t.Fatalf("calls %+v", calls)
	}
	for k, want := range map[string]string{"UV_CACHE_DIR": home.UVCacheDir(), "UV_PYTHON_INSTALL_DIR": home.UVPythonDir(),
		"UV_PYTHON_PREFERENCE": "only-managed", "UV_NO_CONFIG": "1", "UV_NO_PROGRESS": "1"} {
		if calls[0].env[k] != want {
			t.Errorf("env %s = %q, want %q", k, calls[0].env[k], want)
		}
	}
	if _, ok := calls[0].env["FAKE_UV_EXIT"]; ok {
		t.Error("the env of uv holds a key of the test process")
	}

	// The exit code of uv is an error, and the output comes back.
	f.exit("1")
	out, err := u.Sync(context.Background(), dir, "3.12")
	var exit *exec.ExitError
	if !errors.As(err, &exit) || !strings.Contains(string(out), "failed on purpose") {
		t.Fatalf("a failed sync: %v %q", err, out)
	}
	if _, err := NewUV("", "", "").Sync(context.Background(), dir, "3.12"); !errors.Is(err, artifacts.ErrNoUV) {
		t.Fatalf("no uv: %v", err)
	}
}

func newFakeUV(t *testing.T) *fakeUV {
	t.Helper()
	dir := t.TempDir()
	if err := os.WriteFile(filepath.Join(dir, "uv"), []byte(fakeUVScript), 0o755); err != nil { //nolint:gosec // the fake must run
		t.Fatal(err)
	}
	f := &fakeUV{dir: dir}
	f.exit(cmp.Or(os.Getenv("FAKE_UV_EXIT"), "0"))
	return f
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
