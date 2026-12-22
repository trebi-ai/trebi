package apps

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	atb "github.com/trebi-ai/agent-toolbed"

	"github.com/trebi-ai/trebi/internal/artifacts"
)

// fakeDeno is a stand-in for Deno: a shell script that records each call and
// its DENO_DIR. It is also the exactTools that gives the script.
type fakeDeno struct {
	dir string
	err error
}

func newFakeDeno(t *testing.T) *fakeDeno {
	t.Helper()
	f := &fakeDeno{dir: t.TempDir()}
	script := "#!/bin/sh\necho \"$DENO_DIR $*\" >> \"$(dirname \"$0\")/calls\"\n"
	if err := os.WriteFile(filepath.Join(f.dir, "deno"), []byte(script), 0o755); err != nil {
		t.Fatal(err)
	}
	return f
}

func (f *fakeDeno) Exact(context.Context, atb.Exact, bool) (string, error) {
	return filepath.Join(f.dir, "deno"), f.err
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
	calls, err := os.ReadFile(filepath.Join(f.dir, "calls"))
	if err != nil {
		t.Fatal(err)
	}
	if strings.Count(string(calls), "\n") != 1 || !strings.HasPrefix(string(calls), dir+" bundle --platform browser ") {
		t.Fatalf("calls = %q", calls)
	}
	if _, err := os.Stat(filepath.Join(dir, "trebi-warm-2.9.9")); err != nil {
		t.Fatal(err)
	}
}
