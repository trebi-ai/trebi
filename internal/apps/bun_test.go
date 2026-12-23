package apps

import (
	"context"
	"errors"
	"slices"
	"testing"

	"github.com/trebi-ai/trebi/internal/artifacts"
)

func TestBunBinNoTool(t *testing.T) {
	t.Parallel()
	cause := errors.New("no download")
	b := NewBun(&fakeDeno{err: cause}, t.TempDir())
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
	g := Grant{Bundle: "/b", Data: "/d", Tmp: "/t", Port: 4000, WorkDir: "/w"}
	for name, tc := range map[string]struct{ got, want []string }{
		"a service": {b.ServeArgs("/b", a, g), append(slices.Clone(head), "/b/src/server.ts")},
		"a tool":    {b.ToolArgs("/b", a, Tool{Script: "src/cli.ts"}, g), append(slices.Clone(head), "/b/src/cli.ts")},
	} {
		if !slices.Equal(tc.got, tc.want) {
			t.Errorf("%s:\n got %q\nwant %q", name, tc.got, tc.want)
		}
	}
}

// newFakeBun is the fake of Deno: the fake gives the same script for each pin.
func newFakeBun(t *testing.T) *fakeDeno { return newFakeDeno(t) }
