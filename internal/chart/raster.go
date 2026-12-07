package chart

import (
	"bytes"
	"context"
	"embed"
	"errors"
	"fmt"

	"github.com/klauspost/compress/zstd"
	"github.com/tetratelabs/wazero"
	"github.com/tetratelabs/wazero/api"
)

// resvgWasm is the zstd output of scripts/build-chart-assets.sh. The source is resvg/.
//
//go:embed resvg.wasm.zst
var resvgWasm []byte

//go:embed fonts/Inter-Regular.ttf fonts/Inter-SemiBold.ttf
var fonts embed.FS

// wasmMemoryPages caps the linear memory at 64 MiB. A PNG of 2400×1600 takes about 34 MiB.
const wasmMemoryPages = 1024

// rasterizer runs the resvg wasm. One call at a time: the caller serializes.
type rasterizer struct {
	rt                                         wazero.Runtime
	mod                                        api.Module
	alloc, dealloc, addFont, render, resultPtr api.Function
}

// newRasterizer instantiates the wasm and loads the embedded fonts.
//
// The runtime does not close the module on a done ctx: that check makes a
// render about 10 times slower. A render cannot stop in the middle. The input
// bounds of Renderer.PNG keep it below about 0.2 s, and png checks ctx first.
func newRasterizer(ctx context.Context) (*rasterizer, error) {
	bin, err := wasmBinary()
	if err != nil {
		return nil, err
	}
	rt := wazero.NewRuntimeWithConfig(ctx, wazero.NewRuntimeConfig().WithMemoryLimitPages(wasmMemoryPages))
	mod, err := rt.Instantiate(ctx, bin)
	if err != nil {
		return nil, errors.Join(fmt.Errorf("instantiate resvg: %w", err), rt.Close(ctx))
	}
	z := &rasterizer{rt: rt, mod: mod}
	if err := z.load(ctx); err != nil {
		return nil, errors.Join(err, z.close(ctx))
	}
	return z, nil
}

func (z *rasterizer) load(ctx context.Context) error {
	for name, fn := range map[string]*api.Function{
		"alloc": &z.alloc, "dealloc": &z.dealloc, "add_font": &z.addFont, "render": &z.render, "result_ptr": &z.resultPtr,
	} {
		if *fn = z.mod.ExportedFunction(name); *fn == nil {
			return fmt.Errorf("resvg exports no %s", name)
		}
	}
	for _, name := range []string{"fonts/Inter-Regular.ttf", "fonts/Inter-SemiBold.ttf"} {
		data, err := fonts.ReadFile(name)
		if err != nil {
			return fmt.Errorf("read %s: %w", name, err)
		}
		ptr, err := z.put(ctx, data)
		if err != nil {
			return fmt.Errorf("font %s: %w", name, err)
		}
		res, err := z.addFont.Call(ctx, uint64(ptr), uint64(len(data)))
		if err != nil {
			return fmt.Errorf("add font %s: %w", name, err)
		}
		if _, err := z.dealloc.Call(ctx, uint64(ptr), uint64(len(data))); err != nil {
			return fmt.Errorf("font %s: %w", name, err)
		}
		if uint32(res[0]) == 0 {
			return fmt.Errorf("font %s adds no face", name)
		}
	}
	return nil
}

// png renders svg at scale. A negative code of render gives ErrRender, and
// the module stays usable. Any other error is a fault of the module.
func (z *rasterizer) png(ctx context.Context, svg []byte, scale float32) ([]byte, error) {
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	ptr, err := z.put(ctx, svg)
	if err != nil {
		return nil, err
	}
	res, err := z.render.Call(ctx, uint64(ptr), uint64(len(svg)), api.EncodeF32(scale))
	if err != nil {
		return nil, fmt.Errorf("render: %w", err)
	}
	if _, err := z.dealloc.Call(ctx, uint64(ptr), uint64(len(svg))); err != nil {
		return nil, fmt.Errorf("dealloc: %w", err)
	}
	n := int32(uint32(res[0])) //nolint:gosec // the wasm returns an i32
	if n < 0 {
		return nil, fmt.Errorf("%w: code %d (%s)", ErrRender, n, renderCode(n))
	}
	at, err := z.resultPtr.Call(ctx)
	if err != nil {
		return nil, fmt.Errorf("result_ptr: %w", err)
	}
	out, ok := z.mod.Memory().Read(uint32(at[0]), uint32(n)) //nolint:gosec // wasm32 pointers and n >= 0
	if !ok {
		return nil, fmt.Errorf("the PNG at %d (%d bytes) is out of range", at[0], n)
	}
	return bytes.Clone(out), nil
}

// put copies b into a new buffer of the module.
func (z *rasterizer) put(ctx context.Context, b []byte) (uint32, error) {
	res, err := z.alloc.Call(ctx, uint64(len(b)))
	if err != nil {
		return 0, fmt.Errorf("alloc %d bytes: %w", len(b), err)
	}
	ptr := uint32(res[0]) //nolint:gosec // a wasm32 pointer
	if !z.mod.Memory().Write(ptr, b) {
		return 0, fmt.Errorf("alloc %d bytes: out of range", len(b))
	}
	return ptr, nil
}

func (z *rasterizer) close(ctx context.Context) error {
	return z.rt.Close(ctx)
}

func renderCode(n int32) string {
	switch n {
	case -1:
		return "parse"
	case -2:
		return "size"
	case -3:
		return "encode"
	}
	return "unknown"
}

// wasmBinary decodes the embedded wasm.
func wasmBinary() ([]byte, error) {
	dec, err := zstd.NewReader(nil, zstd.WithDecoderConcurrency(1))
	if err != nil {
		return nil, fmt.Errorf("resvg: %w", err)
	}
	defer dec.Close()
	bin, err := dec.DecodeAll(resvgWasm, nil)
	if err != nil {
		return nil, fmt.Errorf("resvg: decode: %w", err)
	}
	return bin, nil
}
