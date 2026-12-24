package artifacts

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"io"
	"strings"
	"testing"
	"time"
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
