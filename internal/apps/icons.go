package apps

import (
	"context"
	"errors"
	"fmt"
	"io/fs"
	"log/slog"
	"os"
	"path/filepath"
	"sync"

	"github.com/trebi-ai/trebi/internal/chart"
	"github.com/trebi-ai/trebi/internal/home"
)

// rasterizer draws an SVG as a PNG. *chart.Renderer is one.
type rasterizer interface {
	RasterSVG(ctx context.Context, svg []byte, scale float32) ([]byte, error)
}

// Icons draws the icon files of the apps and caches them for each look.
type Icons struct {
	kit    *DesignKit
	raster rasterizer
	mu     sync.Mutex
	log    *slog.Logger
}

// IconFile is the name of one icon file of an app.
type IconFile string

const (
	IconSVG      IconFile = "icon.svg"
	Icon32       IconFile = "icon-32.png"
	IconApple    IconFile = "apple-touch-icon.png"
	Icon192      IconFile = "icon-192.png"
	Icon512      IconFile = "icon-512.png"
	IconMaskable IconFile = "icon-maskable-512.png"
)

// NewIcons makes the icon files with r. A nil r draws the SVG file only.
func NewIcons(kit *DesignKit, r rasterizer) *Icons {
	return &Icons{kit: kit, raster: r, log: slog.Default().With("source", "apps.icons")}
}

// File gives one icon file of the look d with the glyph g. It draws the file
// one time and reads the cache after that.
func (i *Icons) File(ctx context.Context, artifactID string, d Design, g Glyph, f IconFile) ([]byte, error) {
	shape, size := f.draw()
	if size == 0 {
		return nil, fmt.Errorf("apps: unknown icon file %q", f)
	}
	i.mu.Lock()
	defer i.mu.Unlock()
	dir := home.AppDesignDir(artifactID, d.Hash)
	path := filepath.Join(dir, string(f))
	out, err := os.ReadFile(path)
	if !errors.Is(err, fs.ErrNotExist) {
		return out, err
	}
	out = i.kit.TileSVG(d, g, shape)
	if f != IconSVG {
		if i.raster == nil {
			return nil, chart.ErrUnavailable
		}
		if out, err = i.raster.RasterSVG(ctx, out, float32(size)/tileSize); err != nil {
			return nil, fmt.Errorf("apps: draw %s: %w: %w", f, chart.ErrUnavailable, err)
		}
	}
	if err := os.MkdirAll(dir, 0o700); err != nil {
		return nil, err
	}
	tmp, err := os.CreateTemp(dir, ".draw-*")
	if err != nil {
		return nil, err
	}
	defer func() { _ = os.Remove(tmp.Name()) }() // gone after the rename
	_, err = tmp.Write(out)
	if err = errors.Join(err, tmp.Close()); err != nil {
		return nil, err
	}
	return out, os.Rename(tmp.Name(), path)
}

// Warm draws each file of the look and removes the files of the older looks.
func (i *Icons) Warm(ctx context.Context, artifactID string, d Design, g Glyph) {
	for _, f := range [...]IconFile{IconSVG, Icon32, IconApple, Icon192, Icon512, IconMaskable} {
		if _, err := i.File(ctx, artifactID, d, g, f); err != nil {
			i.log.WarnContext(ctx, "app icon draw", "artifact_id", artifactID, "file", f, "err", err)
		}
	}
	i.mu.Lock()
	defer i.mu.Unlock()
	root := filepath.Dir(home.AppDesignDir(artifactID, d.Hash))
	entries, err := os.ReadDir(root)
	if err != nil && !errors.Is(err, fs.ErrNotExist) {
		i.log.WarnContext(ctx, "app icon cache", "artifact_id", artifactID, "err", err)
	}
	for _, e := range entries {
		if e.Name() == d.Hash {
			continue
		}
		if err := os.RemoveAll(filepath.Join(root, e.Name())); err != nil {
			i.log.WarnContext(ctx, "app icon cache", "artifact_id", artifactID, "err", err)
		}
	}
}

// draw gives the shape and the pixel size of a file. The size of an unknown
// name is 0.
func (f IconFile) draw() (TileShape, int) {
	switch f {
	case IconSVG, Icon512:
		return TileRounded, 512
	case Icon32:
		return TileRounded, 32
	case IconApple:
		return TileSquare, 180
	case Icon192:
		return TileRounded, 192
	case IconMaskable:
		return TileMaskable, 512
	}
	return TileRounded, 0
}
