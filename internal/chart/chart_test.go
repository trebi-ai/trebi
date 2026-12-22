package chart

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"image"
	"image/png"
	"os"
	"regexp"
	"runtime"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/trebi-ai/trebi-artifacts/elements"
	"github.com/trebi-ai/trebi/internal/waittest"
)

// fakeSource serves testdata/fake-chart.js as ssr@1/chart.js and counts the reads.
type fakeSource struct {
	src   []byte
	err   error
	reads atomic.Int32
}

func (f *fakeSource) ReadFile(key, name string) ([]byte, error) {
	f.reads.Add(1)
	if f.err != nil {
		return nil, f.err
	}
	if key != bundleKey || name != bundleName {
		return nil, elements.ErrNotFound
	}
	return f.src, nil
}

var (
	weekSpec = json.RawMessage(`{"mark":"line","x":"day","y":"v"}`)
	weekRows = json.RawMessage(`[{"day":"Mon","v":0},{"day":"Tue","v":1},{"day":"Wed","v":2},{"day":"Thu","v":3},{"day":"Fri","v":4},{"day":"Sat","v":5},{"day":"Sun","v":6}]`)
)

func TestRendererPNG(t *testing.T) {
	t.Parallel()
	r := sharedRenderer(t)
	start := time.Now()
	out, err := r.PNG(t.Context(), weekSpec, weekRows, DefaultTheme(), 552, 220)
	if err != nil {
		t.Fatal(err)
	}
	t.Logf("first PNG %v, %d bytes", time.Since(start), len(out))
	img := decodePNG(t, out)
	if b := img.Bounds(); b.Dx() != 1104 || b.Dy() != 440 {
		t.Fatalf("size %dx%d, want 1104x440", b.Dx(), b.Dy())
	}
	// The line passes the middle of the plot: (276, 110) in CSS pixels.
	if cr, cg, cb := rgb(img, 552, 220); cr > 0x70 || cg > 0x70 || cb < 0xb0 {
		t.Fatalf("plot pixel is #%02x%02x%02x, want the first palette color #4b4fd6", cr, cg, cb)
	}
	if cr, cg, cb := rgb(img, 1100, 436); cr != 0xff || cg != 0xff || cb != 0xff {
		t.Fatalf("corner pixel is #%02x%02x%02x, want the white background", cr, cg, cb)
	}
}

func TestRendererMaxSize(t *testing.T) {
	t.Parallel()
	r := sharedRenderer(t)
	out, err := r.PNG(t.Context(), weekSpec, weekRows, DefaultTheme(), maxWidth, maxHeight)
	if err != nil {
		t.Fatal(err)
	}
	if b := decodePNG(t, out).Bounds(); b.Dx() != 2*maxWidth || b.Dy() != 2*maxHeight {
		t.Fatalf("size %dx%d", b.Dx(), b.Dy())
	}
	if _, err := r.PNG(t.Context(), weekSpec, weekRows, DefaultTheme(), maxWidth, maxHeight); err != nil {
		t.Fatalf("second max render: %v", err)
	}
}

func TestRendererBadSpec(t *testing.T) {
	t.Parallel()
	r := sharedRenderer(t)
	tests := []struct {
		name   string
		spec   string
		rows   string
		width  int
		height int
		want   string
	}{
		{name: "mark", spec: `{"mark":"nope"}`, rows: `[]`, width: 552, height: 220, want: "/mark"},
		{name: "rows", spec: `{"mark":"line","y":"v"}`, rows: `{}`, width: 552, height: 220, want: "rows"},
		{name: "json", spec: `{"mark":`, rows: `[]`, width: 552, height: 220, want: "SyntaxError"},
		{name: "width", spec: `{"mark":"line"}`, rows: `[]`, width: 20, height: 220, want: "width 20"},
		{name: "height", spec: `{"mark":"line"}`, rows: `[]`, width: 552, height: 5000, want: "height 5000"},
		{name: "empty spec", spec: ``, rows: `[]`, width: 552, height: 220, want: "spec"},
		{name: "big spec", spec: `"` + strings.Repeat("x", maxSpecBytes) + `"`, rows: `[]`, width: 552, height: 220, want: "spec"},
	}
	for _, tt := range tests {
		_, err := r.PNG(t.Context(), json.RawMessage(tt.spec), json.RawMessage(tt.rows), DefaultTheme(), tt.width, tt.height)
		if !errors.Is(err, ErrSpec) || !strings.Contains(err.Error(), tt.want) {
			t.Errorf("%s: err = %v, want ErrSpec with %q", tt.name, err, tt.want)
		}
	}
	// A bad spec keeps the VM.
	if _, err := r.PNG(t.Context(), weekSpec, weekRows, DefaultTheme(), 552, 220); err != nil {
		t.Fatal(err)
	}
}

func TestRendererLazy(t *testing.T) {
	t.Parallel()
	src := newFakeSource(t)
	r := New(src)
	if n := src.reads.Load(); n != 0 {
		t.Fatalf("New read %d times", n)
	}
	for i := range 2 {
		if _, err := r.PNG(t.Context(), weekSpec, weekRows, DefaultTheme(), 552, 220); err != nil {
			t.Fatal(err)
		}
		if n := src.reads.Load(); n != 1 {
			t.Fatalf("call %d: %d reads, want 1", i+1, n)
		}
	}
}

func TestRendererUnavailable(t *testing.T) {
	t.Parallel()
	src := &fakeSource{err: elements.ErrNotFound}
	r := New(src)
	for range 2 {
		if _, err := r.PNG(t.Context(), weekSpec, weekRows, DefaultTheme(), 552, 220); !errors.Is(err, ErrUnavailable) || !errors.Is(err, elements.ErrNotFound) {
			t.Fatalf("err = %v, want ErrUnavailable", err)
		}
	}
	if n := src.reads.Load(); n != 1 {
		t.Fatalf("%d reads, want 1: a missing bundle stays missing", n)
	}
	var nilR *Renderer
	if _, err := nilR.PNG(t.Context(), weekSpec, weekRows, DefaultTheme(), 552, 220); !errors.Is(err, ErrUnavailable) {
		t.Fatalf("nil renderer: err = %v", err)
	}
	if _, err := New(nil).PNG(t.Context(), weekSpec, weekRows, DefaultTheme(), 552, 220); !errors.Is(err, ErrUnavailable) {
		t.Fatalf("nil source: err = %v", err)
	}
	noFunc := &fakeSource{src: []byte("var x = 1;")}
	if _, err := New(noFunc).PNG(t.Context(), weekSpec, weekRows, DefaultTheme(), 552, 220); !errors.Is(err, ErrUnavailable) || !strings.Contains(err.Error(), bundleFunc) {
		t.Fatalf("no function: err = %v", err)
	}
}

func TestRendererTimeout(t *testing.T) {
	t.Parallel()
	src := newFakeSource(t)
	r := New(src)
	done, cancel := context.WithCancel(t.Context())
	cancel()
	if _, err := r.PNG(done, weekSpec, weekRows, DefaultTheme(), 552, 220); !errors.Is(err, context.Canceled) {
		t.Fatalf("done ctx: err = %v", err)
	}
	if _, err := r.PNG(t.Context(), weekSpec, weekRows, DefaultTheme(), 552, 220); err != nil {
		t.Fatal(err)
	}
	// An endless loop: the deadline interrupts the VM, and the next call builds a new one.
	short, stop := context.WithTimeout(t.Context(), waittest.D(200*time.Millisecond))
	defer stop()
	if _, err := r.PNG(short, json.RawMessage(`{"mark":"loop"}`), weekRows, DefaultTheme(), 552, 220); !errors.Is(err, context.DeadlineExceeded) {
		t.Fatalf("loop: err = %v", err)
	}
	r.mu.Lock()
	dropped := r.vm == nil
	r.mu.Unlock()
	if !dropped {
		t.Fatal("the interrupted VM stays")
	}
	if _, err := r.PNG(t.Context(), weekSpec, weekRows, DefaultTheme(), 552, 220); err != nil {
		t.Fatalf("after interrupt: %v", err)
	}
	if n := src.reads.Load(); n != 1 {
		t.Fatalf("%d reads, want 1: a new VM reuses the program", n)
	}
}

func TestRendererConcurrent(t *testing.T) {
	t.Parallel()
	r := sharedRenderer(t)
	var wg sync.WaitGroup
	errs := make(chan error, 8)
	for range 4 {
		wg.Go(func() {
			for range 2 {
				out, err := r.PNG(t.Context(), weekSpec, weekRows, DefaultTheme(), 552, 220)
				if err == nil {
					_, err = png.Decode(bytes.NewReader(out))
				}
				errs <- err
			}
		})
	}
	wg.Wait()
	close(errs)
	n := 0
	for err := range errs {
		if err != nil {
			t.Error(err)
		}
		n++
	}
	if n != 8 {
		t.Fatalf("%d results, want 8", n)
	}
}

func TestRendererLocale(t *testing.T) {
	t.Parallel()
	r := sharedRenderer(t)
	th := DefaultTheme()
	th.Locale = "pt-BR"
	r.mu.Lock()
	defer r.mu.Unlock()
	svg, err := r.svg(t.Context(), weekSpec, json.RawMessage(`[{"v":1234.5}]`), th, 552, 220)
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(svg, "1.234,5") {
		t.Fatalf("svg has no 1.234,5: %s", svg)
	}
}

func TestThemeJSON(t *testing.T) {
	t.Parallel()
	raw, err := Theme{Text: "#000000", Palette: []string{"#111111"}}.json()
	if err != nil {
		t.Fatal(err)
	}
	var got map[string]any
	if err := json.Unmarshal(raw, &got); err != nil {
		t.Fatal(err)
	}
	want := map[string]any{
		"scheme": "light", "text": "#000000", "muted": "#5f6878", "grid": "#e6eaf0", "axis": "#dde2ea",
		"tooltipBg": "#ffffff", "fontSans": "Inter, sans-serif", "fontMono": "monospace", "locale": "en-US", "timeZone": "UTC",
	}
	for k, v := range want {
		if got[k] != v {
			t.Errorf("%s = %v, want %v", k, got[k], v)
		}
	}
	if p, _ := got["palette"].([]any); len(p) != 1 || p[0] != "#111111" {
		t.Errorf("palette = %v", got["palette"])
	}
}

// TestRendererElements runs the real bundle of the embedded elements dist.
func TestRendererElements(t *testing.T) {
	t.Parallel()
	lib, err := elements.New(elements.FS())
	if err != nil {
		t.Fatal(err)
	}
	if !lib.Has("ssr", "1") {
		t.Skip("the committed packs have no ssr@1 build")
	}
	r := New(lib)
	spec := json.RawMessage(`{"mark":"line","x":{"field":"day"},"y":{"field":"v"}}`)
	rows := json.RawMessage(`[{"day":"2026-11-30","v":50.2},{"day":"2026-12-01","v":46.2},{"day":"2026-12-02","v":49.1},{"day":"2026-12-03","v":50.4},{"day":"2026-12-04","v":43},{"day":"2026-12-05","v":45.9},{"day":"2026-12-06","v":1234.5}]`)
	start := time.Now()
	out, err := r.PNG(t.Context(), spec, rows, DefaultTheme(), 552, 220)
	if err != nil {
		t.Fatal(err)
	}
	t.Logf("first PNG %v, %d bytes", time.Since(start), len(out))
	if b := decodePNG(t, out).Bounds(); b.Dx() != 1104 || b.Dy() != 440 {
		t.Fatalf("size %dx%d, want 1104x440", b.Dx(), b.Dy())
	}
	runtime.GC()
	var ms runtime.MemStats
	runtime.ReadMemStats(&ms)
	t.Logf("heap after one render: alloc %d MiB, in use %d MiB, sys %d MiB", ms.HeapAlloc>>20, ms.HeapInuse>>20, ms.Sys>>20)

	th := DefaultTheme()
	th.Locale = "pt-BR"
	r.mu.Lock()
	svg, err := r.svg(t.Context(), spec, rows, th, 552, 220)
	r.mu.Unlock()
	if err != nil {
		t.Fatal(err)
	}
	// The y axis reaches 1234.5, so a compact tick label such as 1,2k has the pt-BR decimal mark.
	if !regexp.MustCompile(`>1,\dk<`).MatchString(svg) {
		t.Errorf("the pt-BR svg has no compact number with a comma decimal mark: %s", svg)
	}
	if _, err := r.PNG(t.Context(), json.RawMessage(`{"mark":"nope"}`), rows, th, 552, 220); !errors.Is(err, ErrSpec) || !strings.Contains(err.Error(), "/mark") {
		t.Fatalf("bad spec: err = %v", err)
	}
}

// fakeRenderer is one renderer for the tests that do not look at its state.
// Each new renderer compiles the wasm again, which is slow with -race.
var fakeRenderer = sync.OnceValues(func() (*Renderer, error) { //nolint:gochecknoglobals // test fixture, built once
	src, err := os.ReadFile("testdata/fake-chart.js")
	return New(&fakeSource{src: src}), err
})

func sharedRenderer(t *testing.T) *Renderer {
	t.Helper()
	r, err := fakeRenderer()
	if err != nil {
		t.Fatal(err)
	}
	return r
}

func newFakeSource(t *testing.T) *fakeSource {
	t.Helper()
	src, err := os.ReadFile("testdata/fake-chart.js")
	if err != nil {
		t.Fatal(err)
	}
	return &fakeSource{src: src}
}

func decodePNG(t *testing.T, b []byte) image.Image {
	t.Helper()
	if !bytes.HasPrefix(b, []byte("\x89PNG\r\n\x1a\n")) {
		t.Fatalf("no PNG magic: % x", b[:min(8, len(b))])
	}
	img, err := png.Decode(bytes.NewReader(b))
	if err != nil {
		t.Fatal(err)
	}
	return img
}

func rgb(img image.Image, x, y int) (uint8, uint8, uint8) {
	r, g, b, _ := img.At(x, y).RGBA()
	return uint8(r >> 8), uint8(g >> 8), uint8(b >> 8) //nolint:gosec // 16-bit channels shifted to 8 bits
}

func TestRendererRasterSVG(t *testing.T) {
	t.Parallel()
	// A tile as apps draw it: a rounded square and a line through the center.
	tile := []byte(`<svg xmlns="http://www.w3.org/2000/svg" width="512" height="512" viewBox="0 0 512 512"><rect width="512" height="512" rx="112" fill="#016cc3"/>` +
		`<svg x="102.4" y="102.4" width="307.2" height="307.2" viewBox="0 0 24 24" fill="none" stroke="#ffffff" stroke-width="2"><path d="M2 12h20"/></svg></svg>`)
	// The source has no bundle.
	r := New(&fakeSource{err: elements.ErrNotFound})
	out, err := r.RasterSVG(t.Context(), tile, 0.375)
	if err != nil {
		t.Fatal(err)
	}
	img := decodePNG(t, out)
	if b := img.Bounds(); b.Dx() != 192 || b.Dy() != 192 {
		t.Fatalf("size %dx%d, want 192x192", b.Dx(), b.Dy())
	}
	if cr, cg, cb := rgb(img, 96, 96); cr != 0xff || cg != 0xff || cb != 0xff {
		t.Fatalf("center pixel is #%02x%02x%02x, want white", cr, cg, cb)
	}
	if _, _, _, a := img.At(0, 0).RGBA(); a != 0 {
		t.Fatalf("corner alpha %d, want transparent", a)
	}
	if _, err := r.RasterSVG(t.Context(), []byte("<svg"), 1); !errors.Is(err, ErrRender) {
		t.Fatalf("bad SVG: %v", err)
	}
	if _, err := r.RasterSVG(t.Context(), make([]byte, maxSVGBytes+1), 1); !errors.Is(err, ErrSpec) {
		t.Fatalf("large SVG: %v", err)
	}
}
