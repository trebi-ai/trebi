package channels

import (
	"os"
	"path/filepath"
	"testing"
)

func TestInsideAny(t *testing.T) {
	t.Parallel()
	dir := t.TempDir()
	state, other := filepath.Join(dir, "state"), filepath.Join(dir, "other")
	for _, d := range []string{state, other} {
		if err := os.MkdirAll(d, 0o755); err != nil {
			t.Fatal(err)
		}
	}
	in, out, link := filepath.Join(state, "a.txt"), filepath.Join(other, "b.txt"), filepath.Join(state, "link.txt")
	for _, p := range []string{in, out} {
		if err := os.WriteFile(p, []byte("x"), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	if err := os.Symlink(out, link); err != nil {
		t.Fatal(err)
	}
	for _, tc := range []struct {
		path string
		want bool
	}{
		{in, true}, {out, false}, {link, false}, {"a.txt", false}, {"", false},
		{filepath.Join(state, "..", "other", "b.txt"), false}, {filepath.Join(state, "missing.txt"), false},
	} {
		if got := insideAny(tc.path, state, filepath.Join(dir, "cache")); got != tc.want {
			t.Errorf("insideAny(%q) = %v, want %v", tc.path, got, tc.want)
		}
	}
}
