package artifacts

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"io"
	"strings"
	"testing"
	"time"

	"github.com/trebi-ai/trebi-artifacts/elements"
)

// TestOpenLinkPopups gives only the doc viewer page the right to open a new tab.
func TestOpenLinkPopups(t *testing.T) {
	t.Parallel()
	s := newTestService(t, nil, nil).
		WithElements(testLibrary(t, map[string][]byte{"elements@1/doc.html": []byte("<title>doc</title>"), "elements@1/canvas.html": []byte("<title>canvas</title>")}))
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
	s := newTestService(t, nil, nil).WithElements(lib)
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
	s := newTestService(t, nil, nil).
		WithElements(testLibrary(t, map[string][]byte{"elements@1/canvas.html": []byte(viewer)}))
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

// TestOpenAppFile opens a file of a version by id with no content link. A
// React entry gives its built shell. A service with no host refuses.
func TestOpenAppFile(t *testing.T) {
	t.Parallel()
	s := newTestService(t, nil, nil)
	ctx := context.Background()
	v, err := putFiles(t, s, PutOpts{Files: fset("trebi.json", `{"type":"app","entry":"web/index.html"}`,
		"web/index.html", "<p>1</p>", "web/app.js", "a")})
	if err != nil {
		t.Fatal(err)
	}
	read := func(id string, n int, p string) (string, File, error) {
		t.Helper()
		rc, f, err := s.OpenAppFile(ctx, id, n, p)
		if err != nil {
			return "", File{}, err
		}
		body, err := io.ReadAll(rc)
		rc.Close()
		return string(body), f, err
	}
	for path, want := range map[string]string{"": "<p>1</p>", "web/app.js": "a"} {
		body, f, err := read(v.ArtifactID, v.N, path)
		sum := sha256.Sum256([]byte(body))
		if err != nil || body != want || f.SizeBytes != int64(len(want)) || f.SHA256 != hex.EncodeToString(sum[:]) {
			t.Errorf("%q: %q %+v %v", path, body, f, err)
		}
	}
	// A save after the open session makes the next version.
	tick(s, time.Hour)
	v2, err := putFiles(t, s, PutOpts{Files: fset("web/index.html", "<p>2</p>")})
	if err != nil || v2.N != 2 || v2.ArtifactID != v.ArtifactID {
		t.Fatalf("second save = %+v, %v", v2, err)
	}
	for n, want := range map[int]string{0: "<p>2</p>", 1: "<p>1</p>"} {
		if body, _, err := read(v.ArtifactID, n, ""); err != nil || body != want {
			t.Errorf("version %d: %q %v, want %q", n, body, err, want)
		}
	}
	for _, c := range []struct {
		id string
		n  int
		p  string
	}{{v.ArtifactID, v.N, "nope"}, {v.ArtifactID, 9, ""}, {"art_nope", 0, ""}} {
		if _, _, err := s.OpenAppFile(ctx, c.id, c.n, c.p); !errors.Is(err, ErrNotFound) {
			t.Errorf("%s %d %q: %v, want ErrNotFound", c.id, c.n, c.p, err)
		}
	}

	jsx := newJSXService(t)
	rv, err := putFiles(t, jsx, PutOpts{Name: "dash", Files: []FileInput{{Path: "App.jsx", Data: []byte(claudeSample)}}})
	if err != nil {
		t.Fatal(err)
	}
	rc, f, err := jsx.OpenAppFile(ctx, rv.ArtifactID, rv.N, "")
	if err != nil {
		t.Fatal(err)
	}
	shell, _ := io.ReadAll(rc)
	rc.Close()
	if f.MIME != "text/html; charset=utf-8" || !strings.Contains(string(shell), `"/_t/react@1/boot.js"`) {
		t.Fatalf("shell: %+v\n%s", f, shell)
	}
	if rc, f, err = jsx.OpenAppFile(ctx, rv.ArtifactID, rv.N, buildJS); err != nil || f.MIME != "text/javascript" {
		t.Fatalf("%s: %+v %v", buildJS, f, err)
	}
	rc.Close()

	bare := NewService(openStore(t), NewBlobs(t.TempDir(), 1<<20), nil, nil, Config{MaxBytes: 1 << 20, KeepVersions: 3})
	if _, _, err := bare.OpenAppFile(ctx, v.ArtifactID, v.N, ""); !errors.Is(err, ErrBadCap) {
		t.Fatalf("no host: %v", err)
	}
}

// maxBoardPage is the largest page that the host of the module themes, or
// gives the board script. It serves a larger page as stored.
const maxBoardPage = 4 << 20

// TestOpenLinkTheme sets data-theme on a plain page at serve time.
func TestOpenLinkTheme(t *testing.T) {
	t.Parallel()
	s, err := NewService(openStore(t), NewBlobs(t.TempDir(), 8<<20), nil, nil,
		Config{MaxBytes: 8 << 20, KeepVersions: 3}).WithHost(bytes.Repeat([]byte{5}, 32))
	if err != nil {
		t.Fatal(err)
	}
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
