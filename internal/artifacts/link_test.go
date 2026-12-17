package artifacts

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/trebi-ai/trebi-artifacts/elements"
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
	csp := ContentCSP(base, false, false)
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
		if !strings.Contains(dirs["style-src"], h) || !strings.Contains(dirs["font-src"], h) {
			t.Errorf("style-src or font-src misses %s: %v", h, dirs)
		}
	}
	if strings.Contains(dirs["img-src"], "https://") {
		t.Errorf("img-src = %q", dirs["img-src"])
	}
	none := ContentCSP("", true, false)
	if !strings.Contains(none, "connect-src 'none'") || strings.Contains(none, "_t/") || strings.Contains(none, "  ") ||
		!strings.HasSuffix(none, "frame-src 'none'") {
		t.Errorf("empty base: %s", none)
	}
	if framed := ContentCSP(base, true, false); !strings.HasSuffix(framed, "frame-src "+base) || !strings.HasPrefix(framed, "sandbox allow-scripts; ") {
		t.Errorf("frames: %s", framed)
	}
	if plain := ContentCSP("", false, false); !strings.HasPrefix(plain, "sandbox allow-scripts; ") {
		t.Errorf("no popups: %s", plain)
	}
	popups := ContentCSP(base, false, true)
	if !strings.HasPrefix(popups, "sandbox allow-scripts allow-popups allow-popups-to-escape-sandbox; ") ||
		strings.TrimPrefix(popups, "sandbox allow-scripts allow-popups allow-popups-to-escape-sandbox") != strings.TrimPrefix(csp, "sandbox allow-scripts") {
		t.Errorf("popups: %s", popups)
	}
}

// TestOpenLinkPopups gives only the doc viewer page the right to open a new tab.
func TestOpenLinkPopups(t *testing.T) {
	t.Parallel()
	s := newTestService(t, nil, nil).WithLinker(NewLinker(bytes.Repeat([]byte{4}, 32))).
		WithElements(fakeViewer{"elements@1/doc.html": []byte("<title>doc</title>"), "elements@1/canvas.html": []byte("<title>canvas</title>")})
	ctx := context.Background()
	open := func(files []FileInput, path string) File {
		t.Helper()
		v, err := putFiles(t, s, PutOpts{Files: files})
		if err != nil {
			t.Fatal(err)
		}
		l, err := s.Link(ctx, v.ArtifactID, 0, "ui", 0)
		if err != nil {
			t.Fatal(err)
		}
		rc, f, _, err := s.OpenLink(ctx, strings.Split(l.URL, "/")[2], path, OpenOpts{})
		if err != nil {
			t.Fatalf("%q: %v", path, err)
		}
		body, _ := io.ReadAll(rc)
		rc.Close()
		if bytes.Contains(body, []byte("board.js")) {
			t.Errorf("%q gets the board script", path)
		}
		return f
	}
	doc := fset("trebi.json", `{"type":"doc"}`, DocEntry, "# Plan\n\n![a](assets/a.png)\n", "assets/a.png", "png")
	for path, want := range map[string]bool{"": true, DocEntry: false, "assets/a.png": false} {
		if f := open(doc, path); f.Popups != want {
			t.Errorf("doc %q: popups=%v", path, f.Popups)
		}
	}
	canvas := fset("trebi.json", `{"type":"canvas"}`, CanvasEntry, `{"boards":{"a.html":{"x":0,"y":0,"w":10,"h":10}}}`, "a.html", "<p>A</p>")
	if f := open(canvas, ""); f.Popups || !f.Frames {
		t.Errorf("canvas viewer: %+v", f)
	}
}

// TestOpenLinkDocViewer serves the doc viewer page of the embedded build with
// the rendered text and the preload tags.
func TestOpenLinkDocViewer(t *testing.T) {
	t.Parallel()
	lib, err := elements.New(elements.FS())
	if err != nil {
		t.Fatal(err)
	}
	s := newTestService(t, nil, nil).WithLinker(NewLinker(bytes.Repeat([]byte{5}, 32))).WithElements(lib)
	ctx := context.Background()
	v, err := putFiles(t, s, PutOpts{Name: "plan", Files: fset("trebi.json", `{"type":"doc"}`,
		DocEntry, "# Launch plan\n\nRevenue grows.\n\n```t-chart #c\n{\"mark\":\"bar\",\"data\":\"deals\"}\n```\n")})
	if err != nil {
		t.Fatal(err)
	}
	l, err := s.Link(ctx, v.ArtifactID, 0, "ui", 0)
	if err != nil {
		t.Fatal(err)
	}
	rc, f, _, err := s.OpenLink(ctx, strings.Split(l.URL, "/")[2], "", OpenOpts{})
	if err != nil {
		t.Fatal(err)
	}
	body, _ := io.ReadAll(rc)
	rc.Close()
	g, _ := lib.Preload("elements@1")
	sum := sha256.Sum256(body)
	for _, want := range []string{
		`<div data-prerender><h1>Launch plan</h1>`,
		`<div class="t-skel" data-el="t-chart" style="height:280px"></div>`,
		`<link rel="modulepreload" href="/_t/elements@1/doc.js">`,
		`<link rel="modulepreload" href="/_t/elements@1/` + g.Lazy["chart:bar"][0] + `">`,
		`<link rel="preload" as="fetch" crossorigin="anonymous" href="doc.md">`,
	} {
		if !bytes.Contains(body, []byte(want)) {
			t.Errorf("no %s in the viewer page", want)
		}
	}
	if bytes.Contains(body, []byte(docMarker)) || f.SHA256 != hex.EncodeToString(sum[:]) || f.SizeBytes != int64(len(body)) {
		t.Fatalf("file %+v for %d bytes", f, len(body))
	}
	if bytes.Contains(body, []byte("trebi-report-theme")) {
		t.Fatal("a doc with no report theme has a theme tag")
	}

	// The theme of a report goes first in the head.
	manifest := `{"type":"doc","report":{"locale":"pt-BR","theme":{"palette":["#123456"],"font":"Lora","radius":2}}}`
	rv, err := putFiles(t, s, PutOpts{Name: "cars", Files: append(fset(ManifestPath, manifest, DefaultReportTemplate, carTemplate, ReportSchema, carSchema),
		FileInput{Path: ReportData, Data: []byte(carData)})})
	if err != nil {
		t.Fatal(err)
	}
	if l, err = s.Link(ctx, rv.ArtifactID, 0, "ui", 0); err != nil {
		t.Fatal(err)
	}
	if rc, _, _, err = s.OpenLink(ctx, strings.Split(l.URL, "/")[2], "", OpenOpts{}); err != nil {
		t.Fatal(err)
	}
	body, _ = io.ReadAll(rc)
	rc.Close()
	tag := `<style id="trebi-report-theme">html:root:root{--t-chart-1:#123456;--t-font-sans:"Lora",`
	if i := bytes.Index(body, []byte(tag)); i < 0 || !bytes.Contains(body[i:], []byte("--t-radius:2px;}</style><link")) ||
		bytes.Contains(body[:i], []byte("<link")) {
		t.Fatalf("theme tag not first in the head:\n%s", body[:min(len(body), 1200)])
	}
}

// TestOpenLinkCanvas opens the viewer page of a canvas at the root of its
// link, and its entry at canvas.json when the entry has another name.
func TestOpenLinkCanvas(t *testing.T) {
	t.Parallel()
	const viewer = "<!doctype html><title>canvas</title>"
	s := newTestService(t, nil, nil).WithLinker(NewLinker(bytes.Repeat([]byte{3}, 32))).
		WithElements(fakeViewer{"elements@1/canvas.html": []byte(viewer)})
	const plan = `{"boards":{"boards/a.html":{"x":0,"y":0,"w":1440,"h":900,"title":"A"}}}`
	v, err := putFiles(t, s, PutOpts{Name: "plan", Files: fset("trebi.json", `{"type":"canvas","entry":"plan/layout.json"}`,
		"plan/layout.json", plan, "boards/a.html", "<p>A</p>")})
	if err != nil {
		t.Fatal(err)
	}
	ctx := context.Background()
	l, err := s.Link(ctx, v.ArtifactID, 0, "ui", 0)
	if err != nil || !strings.HasSuffix(l.URL, "/") || strings.Count(l.URL, "/") != 3 {
		t.Fatalf("the link of a canvas ends at the root: %+v %v", l, err)
	}
	tok := strings.Split(l.URL, "/")[2]
	board := `<script type="module" src="/_t/elements@1/board.js"></script><p>A</p>`
	for path, want := range map[string]struct {
		body   string
		frames bool
	}{"": {viewer, true}, CanvasEntry: {plan, false}, "boards/a.html": {board, false}} {
		rc, f, _, err := s.OpenLink(ctx, tok, path, OpenOpts{})
		if err != nil {
			t.Fatalf("%q: %v", path, err)
		}
		body, _ := io.ReadAll(rc)
		rc.Close()
		sum := sha256.Sum256(body)
		if string(body) != want.body || f.Frames != want.frames || f.SHA256 != hex.EncodeToString(sum[:]) || f.SizeBytes != int64(len(body)) {
			t.Errorf("%q: %q %+v", path, body, f)
		}
	}
	if _, _, _, err := s.OpenLink(ctx, tok, DocEntry, OpenOpts{}); !errors.Is(err, ErrNotFound) {
		t.Fatalf("doc.md of a canvas: %v", err)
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
		rc, f, c, err := s.OpenLink(ctx, tok, path, OpenOpts{})
		if err != nil || c.ArtifactID != v.ArtifactID || c.N != 1 || f.SizeBytes != int64(len(want)) {
			t.Fatalf("%q: %+v %+v %v", path, f, c, err)
		}
		body, _ := io.ReadAll(rc)
		rc.Close()
		if string(body) != want {
			t.Errorf("%q: an app page gets no board script: %q", path, body)
		}
	}
	if _, _, _, err := s.OpenLink(ctx, tok, "nope", OpenOpts{}); !errors.Is(err, ErrNotFound) {
		t.Fatalf("missing: %v", err)
	}
	if _, err := s.Link(ctx, v.ArtifactID, 9, "ui", 0); !errors.Is(err, ErrNotFound) {
		t.Fatalf("missing version: %v", err)
	}
}

// TestOpenLinkTheme sets data-theme on a plain page at serve time.
func TestOpenLinkTheme(t *testing.T) {
	t.Parallel()
	s := NewService(openStore(t), NewBlobs(t.TempDir(), 8<<20), nil, nil,
		Config{MaxBytes: 8 << 20, KeepVersions: 3}).WithLinker(NewLinker(bytes.Repeat([]byte{5}, 32)))
	big := append([]byte("<html>"), bytes.Repeat([]byte("x"), maxBoardPage)...)
	cases := []struct {
		name  string
		files []FileInput
		path  string
		theme string
		want  string
	}{
		{name: "plain page", files: []FileInput{{Path: "index.html", Data: []byte("<html lang=\"en\"><body>x</body></html>")}},
			theme: "dark", want: "<html data-theme=\"dark\" lang=\"en\"><body>x</body></html>"},
		{name: "trebi.js sets its own theme", files: []FileInput{{Path: "index.html",
			Data: []byte("<html><head><script src=\"/_t/elements@1/trebi.js\"></script></head><body></body></html>")}},
			theme: "dark", want: "<html><head><script src=\"/_t/elements@1/trebi.js\"></script></head><body></body></html>"},
		{name: "a page with a theme", files: []FileInput{{Path: "index.html", Data: []byte("<html data-theme=\"light\" lang=\"en\"></html>")}},
			theme: "dark", want: "<html data-theme=\"light\" lang=\"en\"></html>"},
		{name: "a style sheet", files: []FileInput{{Path: "a.css", Data: []byte("<html>")}},
			theme: "dark", want: "<html>"},
		{name: "no theme", files: []FileInput{{Path: "index.html", Data: []byte("<html lang=\"en\"></html>")}},
			want: "<html lang=\"en\"></html>"},
		{name: "a page over the limit", files: []FileInput{{Path: "index.html", Data: big}},
			theme: "dark", want: string(big)},
	}
	for i, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			v, err := putFiles(t, s, PutOpts{Name: fmt.Sprintf("theme-%d", i), Files: c.files})
			if err != nil {
				t.Fatal(err)
			}
			ctx := context.Background()
			l, err := s.Link(ctx, v.ArtifactID, 0, "ui", 0)
			if err != nil {
				t.Fatal(err)
			}
			tok := strings.Split(l.URL, "/")[2]
			rc, f, _, err := s.OpenLink(ctx, tok, c.path, OpenOpts{Theme: c.theme})
			if err != nil {
				t.Fatal(err)
			}
			body, _ := io.ReadAll(rc)
			rc.Close()
			if string(body) != c.want {
				t.Fatalf("body = %q, want %q", body, c.want)
			}
			sum := sha256.Sum256(body)
			if f.SHA256 != hex.EncodeToString(sum[:]) || f.SizeBytes != int64(len(body)) {
				t.Errorf("file = %+v, body is %d bytes", f, len(body))
			}
			src, stored, err := s.OpenFile(ctx, v.ArtifactID, 0, c.files[0].Path)
			if err != nil {
				t.Fatal(err)
			}
			src.Close()
			if changed := string(c.files[0].Data) != c.want; changed == (f.SHA256 == stored.SHA256) {
				t.Errorf("changed = %v but stored sha %s, served sha %s", changed, stored.SHA256, f.SHA256)
			}
		})
	}
}
