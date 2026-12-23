package apps

import (
	"context"
	"errors"
	"os"
	"testing"

	"github.com/trebi-ai/trebi/internal/chart"
	"github.com/trebi-ai/trebi/internal/home"
)

type fakeRaster struct{ calls int }

func (f *fakeRaster) RasterSVG(context.Context, []byte, float32) ([]byte, error) {
	f.calls++
	return []byte("png"), nil
}

func TestIconsCacheAndWarm(t *testing.T) {
	k := DefaultDesignKit()
	r := &fakeRaster{}
	icons := NewIcons(k, r)
	g, _ := k.Glyph("car")
	old := k.Resolve("Car", DesignSpec{}, Glyph{}, DesignSetting{})
	for range 2 {
		out, err := icons.File(t.Context(), "art_icons", old, g, Icon192)
		if err != nil || string(out) != "png" || r.calls != 1 {
			t.Fatalf("File: %q %v, %d renders", out, err, r.calls)
		}
	}
	d := k.Resolve("Car", DesignSpec{Color: "red"}, Glyph{}, DesignSetting{})
	icons.Warm(t.Context(), "art_icons", d, g)
	files, err := os.ReadDir(home.AppDesignDir("art_icons", d.Hash))
	if err != nil || len(files) != 6 {
		t.Fatalf("Warm wrote %v %v", files, err)
	}
	if _, err := os.Stat(home.AppDesignDir("art_icons", old.Hash)); !os.IsNotExist(err) {
		t.Fatalf("the old look stays: %v", err)
	}
	bare := NewIcons(k, nil)
	if _, err := bare.File(t.Context(), "art_bare", d, g, IconSVG); err != nil {
		t.Fatalf("SVG with no renderer: %v", err)
	}
	if _, err := bare.File(t.Context(), "art_bare", d, g, IconApple); !errors.Is(err, chart.ErrUnavailable) {
		t.Fatalf("PNG with no renderer: %v", err)
	}
}
