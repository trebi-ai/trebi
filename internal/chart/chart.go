// Package chart draws a trebi-chart/1 spec as a PNG for a mail. The SSR build
// of trebi-elements (ssr@1/chart.js) runs in goja and gives SVG. resvg, built
// to wasm and run by wazero, turns the SVG into a PNG.
package chart

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"sync"
	"time"

	"github.com/dop251/goja"
)

var (
	ErrUnavailable = errors.New("chart: renderer unavailable")
	ErrSpec        = errors.New("chart: bad spec")
	ErrRender      = errors.New("chart: render failed")
)

const (
	renderTimeout = 5 * time.Second
	bundleKey     = "ssr@1"
	bundleName    = "chart.js"
	bundleFunc    = "renderChartSVG"
	pngScale      = 2

	minWidth, maxWidth   = 100, 1200 // the 64 MiB of the wasm hold a 2400×1600 PNG
	minHeight, maxHeight = 60, 800
	maxSpecBytes         = 64 << 10
	maxRowsBytes         = 2 << 20
	maxSVGBytes          = 4 << 20
)

// bundleSource reads a file of an elements build. *elements.Library is one.
type bundleSource interface {
	ReadFile(key, name string) ([]byte, error)
}

// Renderer holds one goja VM and one wasm module behind a mutex. It builds
// them at the first call. After an interrupt or a wasm fault it drops them,
// and the next call builds them again from the kept program.
type Renderer struct {
	src       bundleSource
	mu        sync.Mutex
	prog      *goja.Program
	bundleErr error // a bundle that does not read or compile stays unavailable
	vm        *goja.Runtime
	draw      goja.Callable
	raster    *rasterizer
	log       *slog.Logger
}

// New stores the source. It reads and compiles nothing until the first call.
func New(src bundleSource) *Renderer {
	return &Renderer{src: src, log: slog.Default().With("source", "chart")}
}

// PNG draws spec over rows at width × height CSS pixels. The PNG is 2× that size.
func (r *Renderer) PNG(ctx context.Context, spec, rows json.RawMessage, t Theme, width, height int) ([]byte, error) {
	if r == nil {
		return nil, ErrUnavailable
	}
	if err := checkInput(spec, rows, width, height); err != nil {
		return nil, err
	}
	r.mu.Lock()
	defer r.mu.Unlock()
	if err := ctx.Err(); err != nil {
		return nil, fmt.Errorf("chart: %w", err)
	}
	// The build of the VM and the wasm module does not count toward the render timeout.
	if err := r.init(ctx); err != nil {
		return nil, err
	}
	ctx, cancel := context.WithTimeout(ctx, renderTimeout)
	defer cancel()
	svg, err := r.svg(ctx, spec, rows, t, width, height)
	if err != nil {
		return nil, err
	}
	return r.paint(ctx, []byte(svg), pngScale)
}

// RasterSVG draws an SVG as a PNG at scale. It needs no chart bundle. Apps
// use it for their icons.
func (r *Renderer) RasterSVG(ctx context.Context, svg []byte, scale float32) ([]byte, error) {
	if r == nil {
		return nil, ErrUnavailable
	}
	if len(svg) > maxSVGBytes {
		return nil, fmt.Errorf("%w: the SVG has %d bytes, more than %d", ErrSpec, len(svg), maxSVGBytes)
	}
	r.mu.Lock()
	defer r.mu.Unlock()
	if err := r.initRaster(ctx); err != nil {
		return nil, err
	}
	return r.paint(ctx, svg, scale)
}

// paint runs the rasterizer. The caller holds r.mu and built it.
func (r *Renderer) paint(ctx context.Context, svg []byte, scale float32) ([]byte, error) {
	png, err := r.raster.png(ctx, svg, scale)
	if err == nil || errors.Is(err, ErrRender) {
		return png, err
	}
	r.closeRaster()
	if ctx.Err() != nil {
		return nil, fmt.Errorf("chart: %w", ctx.Err())
	}
	return nil, fmt.Errorf("%w: %w", ErrRender, err)
}

// svg runs the bundle. The caller holds r.mu and checked the input.
func (r *Renderer) svg(ctx context.Context, spec, rows json.RawMessage, t Theme, width, height int) (string, error) {
	theme, err := t.json()
	if err != nil {
		return "", fmt.Errorf("%w: theme: %w", ErrSpec, err)
	}
	if err := ctx.Err(); err != nil {
		return "", fmt.Errorf("chart: %w", err)
	}
	if err := r.init(ctx); err != nil {
		return "", err
	}
	vm := r.vm
	stop := context.AfterFunc(ctx, func() { vm.Interrupt(ctx.Err()) })
	out, err := r.draw(goja.Undefined(), vm.ToValue(string(spec)), vm.ToValue(string(rows)), vm.ToValue(string(theme)), vm.ToValue(width), vm.ToValue(height))
	if !stop() {
		r.dropVM() // the interrupt fired or is pending
	}
	var exc *goja.Exception
	switch {
	case ctx.Err() != nil:
		return "", fmt.Errorf("chart: %w", ctx.Err())
	case errors.As(err, &exc):
		return "", fmt.Errorf("%w: %s", ErrSpec, exc.Value())
	case err != nil:
		r.dropVM()
		return "", fmt.Errorf("%w: %w", ErrRender, err)
	}
	s, ok := out.Export().(string)
	switch {
	case !ok:
		return "", fmt.Errorf("%w: %s returned no string", ErrRender, bundleFunc)
	case len(s) > maxSVGBytes:
		return "", fmt.Errorf("%w: the SVG has %d bytes, more than %d", ErrSpec, len(s), maxSVGBytes)
	}
	return s, nil
}

// init builds the VM and the rasterizer that are missing. The caller holds r.mu.
func (r *Renderer) init(ctx context.Context) error {
	if r.prog == nil && r.bundleErr == nil {
		r.prog, r.bundleErr = r.compile()
	}
	if r.bundleErr != nil {
		return r.bundleErr
	}
	if r.vm == nil {
		start := time.Now()
		vm := goja.New()
		noop := func(goja.FunctionCall) goja.Value { return goja.Undefined() }
		for _, name := range []string{"setTimeout", "clearTimeout"} {
			if err := vm.Set(name, noop); err != nil {
				return fmt.Errorf("%w: %w", ErrUnavailable, err)
			}
		}
		if _, err := vm.RunProgram(r.prog); err != nil {
			return fmt.Errorf("%w: run %s/%s: %w", ErrUnavailable, bundleKey, bundleName, err)
		}
		draw, ok := goja.AssertFunction(vm.Get(bundleFunc))
		if !ok {
			return fmt.Errorf("%w: %s/%s defines no %s", ErrUnavailable, bundleKey, bundleName, bundleFunc)
		}
		r.vm, r.draw = vm, draw
		r.log.DebugContext(ctx, "chart.vm_ready", "ms", time.Since(start).Milliseconds())
	}
	return r.initRaster(ctx)
}

// initRaster builds the rasterizer when it is missing. The caller holds r.mu.
func (r *Renderer) initRaster(ctx context.Context) error {
	if r.raster == nil {
		start := time.Now()
		z, err := newRasterizer(ctx)
		if err != nil {
			return fmt.Errorf("%w: %w", ErrUnavailable, err)
		}
		r.raster = z
		r.log.DebugContext(ctx, "chart.raster_ready", "ms", time.Since(start).Milliseconds())
	}
	return nil
}

func (r *Renderer) compile() (*goja.Program, error) {
	if r.src == nil {
		return nil, fmt.Errorf("%w: no elements library", ErrUnavailable)
	}
	src, err := r.src.ReadFile(bundleKey, bundleName)
	if err != nil {
		return nil, fmt.Errorf("%w: read %s/%s: %w", ErrUnavailable, bundleKey, bundleName, err)
	}
	prog, err := goja.Compile(bundleKey+"/"+bundleName, string(src), false)
	if err != nil {
		return nil, fmt.Errorf("%w: compile %s/%s: %w", ErrUnavailable, bundleKey, bundleName, err)
	}
	return prog, nil
}

func (r *Renderer) dropVM() { r.vm, r.draw = nil, nil }

func (r *Renderer) closeRaster() {
	if r.raster == nil {
		return
	}
	if err := r.raster.close(context.Background()); err != nil {
		r.log.Warn("chart.raster_close", "err", err)
	}
	r.raster = nil
}

// Theme holds the colors, the font and the number format of a chart. An
// empty field takes the value of DefaultTheme.
type Theme struct {
	Palette    []string
	Text       string
	Muted      string
	Grid       string
	Axis       string
	Background string
	Font       string
	Locale     string
	TimeZone   string
}

// DefaultTheme is the light house style.
func DefaultTheme() Theme {
	return Theme{
		Palette:    []string{"#4b4fd6", "#1d9a6c", "#2668b8", "#b9801a", "#d0343a", "#2b8fa3", "#a03aa6"},
		Text:       "#1d2433",
		Muted:      "#5f6878",
		Grid:       "#e6eaf0",
		Axis:       "#dde2ea",
		Background: "#ffffff",
		Font:       "Inter, sans-serif",
		Locale:     "en-US",
		TimeZone:   "UTC",
	}
}

// json gives the themeJSON argument of renderChartSVG.
func (t Theme) json() ([]byte, error) {
	d := DefaultTheme()
	or := func(v, def string) string {
		if v == "" {
			return def
		}
		return v
	}
	palette := t.Palette
	if len(palette) == 0 {
		palette = d.Palette
	}
	return json.Marshal(struct {
		Scheme    string   `json:"scheme"`
		Palette   []string `json:"palette"`
		Text      string   `json:"text"`
		Muted     string   `json:"muted"`
		Grid      string   `json:"grid"`
		Axis      string   `json:"axis"`
		TooltipBg string   `json:"tooltipBg"`
		FontSans  string   `json:"fontSans"`
		FontMono  string   `json:"fontMono"`
		Locale    string   `json:"locale"`
		TimeZone  string   `json:"timeZone"`
	}{
		Scheme:    "light",
		Palette:   palette,
		Text:      or(t.Text, d.Text),
		Muted:     or(t.Muted, d.Muted),
		Grid:      or(t.Grid, d.Grid),
		Axis:      or(t.Axis, d.Axis),
		TooltipBg: or(t.Background, d.Background),
		FontSans:  or(t.Font, d.Font),
		FontMono:  "monospace",
		Locale:    or(t.Locale, d.Locale),
		TimeZone:  or(t.TimeZone, d.TimeZone),
	})
}

func checkInput(spec, rows json.RawMessage, width, height int) error {
	switch {
	case width < minWidth || width > maxWidth:
		return fmt.Errorf("%w: width %d is not %d to %d", ErrSpec, width, minWidth, maxWidth)
	case height < minHeight || height > maxHeight:
		return fmt.Errorf("%w: height %d is not %d to %d", ErrSpec, height, minHeight, maxHeight)
	case len(spec) == 0 || len(spec) > maxSpecBytes:
		return fmt.Errorf("%w: the spec has %d bytes; the limit is 1 to %d", ErrSpec, len(spec), maxSpecBytes)
	case len(rows) > maxRowsBytes:
		return fmt.Errorf("%w: the rows have %d bytes, more than %d", ErrSpec, len(rows), maxRowsBytes)
	}
	return nil
}
