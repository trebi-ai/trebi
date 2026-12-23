package apps

import (
	"context"
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync/atomic"
	"testing"
	"testing/fstest"

	atb "github.com/trebi-ai/agent-toolbed"

	"github.com/trebi-ai/trebi/internal/artifacts"
	"github.com/trebi-ai/trebi/internal/hometest"
)

// fakeDeno is a stand-in for Deno: a shell script that records each call with
// its folder and DENO_DIR. It is also the exactTools that gives the script.
// The file fail makes an install fail. After serve, `run` starts the helper
// service. For the checker, the file tests/FAKE_FAIL of the bundle names the
// step that fails. A page build writes "built".
type fakeDeno struct {
	dir       string
	err       error
	gone      atomic.Bool  // no Deno is on the machine
	downloads atomic.Int32 // the calls that asked for a download while gone
}

type denoCall struct{ dir, denoDir, check, url, args string }

const fakeDenoScript = `#!/bin/sh
d="$(dirname "$0")"
echo "$PWD|$DENO_DIR|$TREBI_APP_CHECK|$TREBI_URL|$*" >> "$d/calls"
if [ "$1" = install ] && [ -e "$d/fail" ]; then echo "fake deno: failed on purpose" >&2; exit 1; fi
case "$*" in
"install "*) step=lock ;;
"fmt --check") step=format ;;
"lint "*) step=lint ;;
"check "*) step=types ;;
"test "*) step=tests ;;
"bundle "*|"build "*) step=page ;;
*) step="" ;;
esac
if [ -n "$step" ] && [ "$(cat tests/FAKE_FAIL 2>/dev/null)" = "$step" ]; then cat tests/FAKE_OUTPUT >&2 2>/dev/null; echo "fake deno: $step failed on purpose" >&2; exit 1; fi
if [ "$1" = bundle ]; then
	out=""
	for a in "$@"; do
		if [ "$out" = -o ]; then echo built > "$a"; fi
		out="$a"
	done
fi
for a in "$@"; do case "$a" in --outfile=*) echo built > "${a#--outfile=}" ;; esac; done
if [ "$1" = run ] && [ -f "$d/echo" ]; then echo '{"activity":"Drew one"}'; cat; exit 0; fi
if [ "$1" = run ] && [ -f "$d/service" ]; then
	mkdir -p "$TREBI_APP_DATA"
	TREBI_TEST_ISOLATED="$(cat "$d/isolated")" exec "$(cat "$d/service")" -test.run=^TestHelperService -- --trebi-test-service "$@"
fi
`

func (f *fakeDeno) Exact(_ context.Context, _ atb.Exact, install bool) (string, error) {
	if f.gone.Load() {
		if install {
			f.downloads.Add(1)
		}
		return "", errors.New("no copy")
	}
	return filepath.Join(f.dir, "deno"), f.err
}

func (f *fakeDeno) serve(t *testing.T) {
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

func (f *fakeDeno) fail(t *testing.T) {
	t.Helper()
	if err := os.WriteFile(filepath.Join(f.dir, "fail"), nil, 0o644); err != nil {
		t.Fatal(err)
	}
}

// all lists the arguments of each call.
func (f *fakeDeno) all(t *testing.T) []string {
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
func (f *fakeDeno) calls(t *testing.T, verb string) []denoCall {
	t.Helper()
	raw, err := os.ReadFile(filepath.Join(f.dir, "calls"))
	if err != nil {
		t.Fatal(err)
	}
	var out []denoCall
	for _, line := range strings.Split(strings.TrimSpace(string(raw)), "\n") {
		p := strings.SplitN(line, "|", 5)
		if strings.HasPrefix(p[4], verb+" ") {
			out = append(out, denoCall{p[0], p[1], p[2], p[3], p[4]})
		}
	}
	return out
}

func TestDenoBinNoTool(t *testing.T) {
	cause := errors.New("no download")
	_, err := NewDeno(&fakeDeno{err: cause}, t.TempDir()).Bin(t.Context(), false)
	if !errors.Is(err, artifacts.ErrNoDeno) || !errors.Is(err, cause) {
		t.Fatalf("err = %v", err)
	}
}

func TestDenoEnv(t *testing.T) {
	got := NewDeno(nil, "/d").Env([]string{"HOME=/h", "DENO_DIR=/other", "NO_COLOR=0"})
	want := []string{"HOME=/h", "DENO_DIR=/d", "DENO_NO_PROMPT=1", "DENO_NO_UPDATE_CHECK=1", "NO_COLOR=1"}
	if !slices.Equal(got, want) {
		t.Fatalf("env = %q, want %q", got, want)
	}
}

func TestDenoWarmOnce(t *testing.T) {
	f := newFakeDeno(t)
	dir := filepath.Join(t.TempDir(), "deno")
	d := NewDeno(f, dir)
	for range 2 {
		if err := d.Warm(t.Context()); err != nil {
			t.Fatal(err)
		}
	}
	calls := f.calls(t, "bundle")
	if len(calls) != 1 || calls[0].denoDir != dir || !strings.HasPrefix(calls[0].args, "bundle --platform browser ") {
		t.Fatalf("calls = %+v", calls)
	}
	if _, err := os.Stat(filepath.Join(dir, "trebi-warm-2.9.9")); err != nil {
		t.Fatal(err)
	}
}

func TestDenoBundleLines(t *testing.T) {
	t.Parallel()
	const good = `{"workspace":["./web"],"compilerOptions":{"strict":true},"imports":{"@std/assert":"jsr:@std/assert@^1"}}`
	for _, tc := range []struct {
		name, config, file, body string
		want                     int
	}{
		{name: "a plain config", config: good},
		{name: "the lock kept by name", config: `{"lock":{"path":"./deno.lock","frozen":true},"nodeModulesDir":"none","vendor":false}`},
		{name: "no lock", config: `{"lock":false}`, want: 1},
		{name: "another lock", config: `{"lock":"x.lock"}`, want: 1},
		{name: "another lock in the object", config: `{"lock":{"path":"x.lock"}}`, want: 1},
		{name: "a modules folder", config: `{"nodeModulesDir":"auto"}`, want: 1},
		{name: "vendor", config: `{"vendor":true}`, want: 1},
		{name: "an import map", config: `{"importMap":"map.json"}`, want: 1},
		{name: "a comment", config: "{ // no\n}", want: 1},
		{name: "package.json", config: good, file: "package.json", body: "{}", want: 1},
		{name: "an install script", config: good, file: "deno.lock", body: `{"npm":{"esbuild@0.25.0":{"scripts":true},"zod@3.0.0":{}}}`, want: 1},
	} {
		fsys := fstest.MapFS{"deno.json": {Data: []byte(tc.config)}}
		if tc.file != "" {
			fsys[tc.file] = &fstest.MapFile{Data: []byte(tc.body)}
		}
		if got := (Manifest{}).denoBundleLines(fsys); len(got) != tc.want {
			t.Errorf("%s: %q, want %d lines", tc.name, got, tc.want)
		}
	}
}

func TestDenoServeArgs(t *testing.T) {
	t.Parallel()
	head := []string{"run", "--no-prompt", "--cached-only", "--frozen", "--config=/b/deno.json", "--lock=/b/deno.lock"}
	const (
		base    = "PORT,TMPDIR,TREBI_APP_BASE,TREBI_APP_CHECK,TREBI_APP_DATA,TREBI_APP_DB,TREBI_APP_ID,TREBI_APP_TOKEN,TREBI_APP_URL,TREBI_URL"
		service = "/b/src/server.ts"
		tool    = "/b/src/cli.ts"
	)
	own := []string{"--allow-read=/b,/d,/t", "--allow-write=/d,/t"}
	d := NewDeno(nil, "/deno")
	sup := NewSupervisor(nil, nil, Toolchains{Deno: d}, nil, nil, SupervisorOptions{})
	sup.SetLocalURL("http://127.0.0.1:7433")
	for _, tc := range []struct {
		name          string
		secrets       []string
		ask, connects bool
		tool          bool
		o             EnvOpts
		want          []string
	}{
		{name: "a service", o: EnvOpts{Port: 4000, Token: "t"}, want: append(own, "--allow-env="+base, "--allow-net=127.0.0.1:4000", service)},
		{name: "secrets", secrets: []string{"A_KEY"}, o: EnvOpts{Port: 4000, Token: "t"}, want: append(own, "--allow-env=A_KEY,"+base, "--allow-net=127.0.0.1:4000", service)},
		{name: "check mode", ask: true, o: EnvOpts{Port: 4000, Check: true}, want: append(own, "--allow-env="+base, "--allow-net=127.0.0.1:4000", service)},
		{name: "ask", ask: true, o: EnvOpts{Port: 4000, Token: "t"}, want: append(own, "--allow-env="+base, "--allow-net=127.0.0.1:4000,127.0.0.1:7433", service)},
		{name: "connectors", connects: true, o: EnvOpts{Port: 4000, Token: "t"}, want: append(own, "--allow-env="+base, "--allow-net=127.0.0.1:4000,127.0.0.1:7433", service)},
		{name: "a tool", tool: true, o: EnvOpts{Token: "t"}, want: append(own, "--allow-env="+base, tool)},
		{name: "a tool with a work folder", tool: true, o: EnvOpts{Token: "t", WorkDir: "/w,/"},
			want: []string{"--allow-read=/b,/d,/t,/w,,/", "--allow-write=/d,/t,/w,,/", "--allow-env=" + base, tool}},
	} {
		a := App{Manifest: Manifest{Secrets: tc.secrets, Service: &ServiceSpec{Script: "src/server.ts"}}}
		a.Manifest.Capabilities.Ask = tc.ask
		if tc.connects {
			a.Manifest.Capabilities.Connectors.Read = []json.RawMessage{[]byte(`"x"`)}
		}
		o := tc.o
		o.DataDir = "/d"
		g := sup.grant(a, "/b", o)
		g.Tmp = "/t"
		got := d.ServeArgs("/b", a, g)
		if tc.tool {
			got = d.ToolArgs("/b", a, Tool{Script: "src/cli.ts"}, g)
		}
		if want := append(slices.Clone(head), tc.want...); !slices.Equal(got, want) {
			t.Errorf("%s:\n got %q\nwant %q", tc.name, got, want)
		}
	}
}

func TestDenoEntrypoints(t *testing.T) {
	t.Parallel()
	m := Manifest{Tools: []Tool{{Script: "src/cli.ts"}}, Service: &ServiceSpec{Script: "src/server.ts"}}
	fsys := fstest.MapFS{"web/src/main.ts": {}, "tests/b_test.ts": {}, "tests/a_test.ts": {}, "tests/data.ts": {}}
	want := []string{"src/cli.ts", "src/server.ts", "tests/a_test.ts", "tests/b_test.ts", "web/src/main.ts"}
	if got := denoEntrypoints(fsys, m); !slices.Equal(got, want) {
		t.Fatalf("entry points %q, want %q", got, want)
	}
}

func newFakeDeno(t *testing.T) *fakeDeno {
	t.Helper()
	f := &fakeDeno{dir: t.TempDir()}
	if err := os.WriteFile(filepath.Join(f.dir, "deno"), []byte(fakeDenoScript), 0o755); err != nil {
		t.Fatal(err)
	}
	return f
}
