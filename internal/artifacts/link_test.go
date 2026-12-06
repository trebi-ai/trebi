package artifacts

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"
)

func TestLinker(t *testing.T) {
	t.Parallel()
	now := time.Date(2026, 12, 5, 10, 0, 0, 0, time.UTC)
	l := NewLinker([]byte("0123456789abcdef0123456789abcdef"))
	l.now = func() time.Time { return now }
	c := Cap{ArtifactID: "art_1", N: 3, Viewer: "ui", Expires: now.Add(time.Hour)}
	tok := l.Mint(c)

	got, err := l.Verify(tok)
	if err != nil || got != c {
		t.Fatalf("round trip = %+v, %v", got, err)
	}
	body, sig, _ := strings.Cut(tok, ".")
	other := NewLinker([]byte("another key another key another!"))
	other.now = l.now
	for name, bad := range map[string]string{
		"changed body": "x" + body[1:] + "." + sig,
		"changed sig":  body + "." + sig[:len(sig)-1] + "A",
		"no dot":       body,
		"empty":        "",
	} {
		if _, err := l.Verify(bad); !errors.Is(err, ErrBadCap) {
			t.Errorf("%s: err = %v, want ErrBadCap", name, err)
		}
	}
	if _, err := other.Verify(tok); !errors.Is(err, ErrBadCap) {
		t.Errorf("another key: err = %v", err)
	}
	l.now = func() time.Time { return now.Add(time.Hour) }
	if _, err := l.Verify(tok); !errors.Is(err, ErrCapExpired) {
		t.Errorf("expired: err = %v", err)
	}
}

func TestLoadLinkKey(t *testing.T) {
	t.Parallel()
	path := filepath.Join(t.TempDir(), "sub", "link.key")
	first, err := LoadLinkKey(path)
	if err != nil || len(first) != 32 {
		t.Fatalf("first = %d bytes, %v", len(first), err)
	}
	if fi, err := os.Stat(path); err != nil || fi.Mode().Perm() != 0o600 {
		t.Fatalf("mode = %v, %v", fi, err)
	}
	second, err := LoadLinkKey(path)
	if err != nil || !slices.Equal(first, second) {
		t.Fatalf("second differs: %v", err)
	}
	if err := os.WriteFile(path, []byte("short"), 0o600); err != nil {
		t.Fatal(err)
	}
	if _, err := LoadLinkKey(path); err == nil {
		t.Fatal("a short key must fail")
	}
}

func TestContentCSP(t *testing.T) {
	t.Parallel()
	const base = "http://127.0.0.1:7433/a/tok.sig/"
	csp := ContentCSP(base)
	if !strings.HasPrefix(csp, "sandbox allow-scripts; ") || !strings.Contains(csp, "frame-src 'none'") {
		t.Fatalf("csp = %s", csp)
	}
	dirs := map[string]string{}
	for _, d := range strings.Split(csp, "; ") {
		name, val, _ := strings.Cut(d, " ")
		dirs[name] = val
	}
	runtime := "http://127.0.0.1:7433/_t/"
	for _, name := range []string{"script-src", "style-src", "font-src", "connect-src", "worker-src"} {
		if !strings.Contains(dirs[name], runtime) {
			t.Errorf("%s misses %s: %s", name, runtime, dirs[name])
		}
	}
	// DuckDB-WASM compiles WASM and starts its worker from a blob: URL.
	if !strings.Contains(dirs["script-src"], "'wasm-unsafe-eval'") || !strings.Contains(dirs["worker-src"], "blob:") {
		t.Errorf("wasm or worker source is missing: %v", dirs)
	}
	if dirs["connect-src"] != base+" "+runtime {
		t.Errorf("connect-src = %q", dirs["connect-src"])
	}
	for _, h := range strings.Fields(cdnHosts) {
		if !strings.Contains(dirs["script-src"], h) {
			t.Errorf("script-src misses %s", h)
		}
	}
	if strings.Contains(dirs["img-src"], "https://") {
		t.Errorf("img-src = %q", dirs["img-src"])
	}
	none := ContentCSP("")
	if !strings.Contains(none, "connect-src 'none'") || strings.Contains(none, "_t/") || strings.Contains(none, "  ") {
		t.Errorf("empty base: %s", none)
	}
}

func TestOpenLink(t *testing.T) {
	t.Parallel()
	s := newTestService(t, nil, nil)
	s.WithLinker(NewLinker([]byte("0123456789abcdef0123456789abcdef")))
	v, err := putFiles(t, s, PutOpts{Files: []FileInput{{Path: "web/index.html", Data: []byte("<p>1</p>")},
		{Path: "web/app.js", Data: []byte("a")}, {Path: "trebi.json", Data: []byte(`{"type":"app","entry":"web/index.html"}`)}}})
	if err != nil {
		t.Fatal(err)
	}
	ctx := context.Background()
	l, err := s.Link(ctx, v.ArtifactID, 0, "ui", 0)
	if err != nil || !strings.HasSuffix(l.URL, "/web/index.html") || l.Entry != "web/index.html" {
		t.Fatalf("link = %+v, %v", l, err)
	}
	tok := strings.Split(l.URL, "/")[2]
	for path, want := range map[string]string{"": "<p>1</p>", "web/app.js": "a"} {
		rc, f, c, err := s.OpenLink(ctx, tok, path)
		if err != nil || c.ArtifactID != v.ArtifactID || c.N != 1 || f.SizeBytes != int64(len(want)) {
			t.Fatalf("%q: %+v %+v %v", path, f, c, err)
		}
		rc.Close()
	}
	if _, _, _, err := s.OpenLink(ctx, tok, "nope"); !errors.Is(err, ErrNotFound) {
		t.Fatalf("missing: %v", err)
	}
	if _, err := s.Link(ctx, v.ArtifactID, 9, "ui", 0); !errors.Is(err, ErrNotFound) {
		t.Fatalf("missing version: %v", err)
	}
}
