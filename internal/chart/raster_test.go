package chart

import (
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"os"
	"strings"
	"testing"
)

func TestRasterizerText(t *testing.T) {
	t.Parallel()
	ctx := t.Context()
	z, err := newRasterizer(ctx)
	if err != nil {
		t.Fatal(err)
	}
	defer func() {
		if err := z.close(ctx); err != nil {
			t.Error(err)
		}
	}()
	tests := []struct{ name, family string }{
		{name: "Inter", family: "Inter"},
		{name: "unknown family falls back to Inter", family: "Nope Sans, Arial"},
	}
	for _, tt := range tests {
		svg := `<svg xmlns="http://www.w3.org/2000/svg" width="120" height="60"><rect width="120" height="60" fill="#fff"/>` +
			`<text x="10" y="45" font-family="` + tt.family + `" font-weight="600" font-size="40" fill="#000">Hg</text></svg>`
		out, err := z.png(ctx, []byte(svg), 2)
		if err != nil {
			t.Fatalf("%s: %v", tt.name, err)
		}
		img := decodePNG(t, out)
		dark := 0
		for y := 20; y < 100; y++ {
			for x := 20; x < 140; x++ {
				if r, _, _ := rgb(img, x, y); r < 0x40 {
					dark++
				}
			}
		}
		if dark < 300 {
			t.Errorf("%s: %d dark pixels in the text box; the font did not load", tt.name, dark)
		}
	}
	_, err = z.png(ctx, []byte("<svg"), 2)
	if !errors.Is(err, ErrRender) || !strings.Contains(err.Error(), "code -1") {
		t.Fatalf("bad svg: err = %v, want ErrRender code -1", err)
	}
	// The module stays usable after a code.
	if _, err := z.png(ctx, []byte(`<svg xmlns="http://www.w3.org/2000/svg" width="10" height="10"/>`), 1); err != nil {
		t.Fatalf("after code -1: %v", err)
	}
}

func TestResvgDigest(t *testing.T) {
	t.Parallel()
	bin, err := wasmBinary()
	if err != nil {
		t.Fatal(err)
	}
	want, err := os.ReadFile("resvg.wasm.sha256")
	if err != nil {
		t.Fatal(err)
	}
	sum := sha256.Sum256(bin)
	if got := hex.EncodeToString(sum[:]); got != strings.TrimSpace(string(want)) {
		t.Fatalf("resvg wasm sha256 %s, want %s; run scripts/build-chart-assets.sh", got, want)
	}
}
