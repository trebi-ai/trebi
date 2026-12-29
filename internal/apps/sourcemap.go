package apps

import (
	"bytes"
	"cmp"
	"context"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"net/url"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/go-sourcemap/sourcemap"
	core "github.com/trebi-ai/trebi-artifacts"

	"github.com/trebi-ai/trebi/internal/home"
)

const (
	mapTimeout   = 30 * time.Second
	keepMaps     = 3 // of each app
	maxFrames    = 20
	maxMapTries  = 1000
	codeAround   = 2 // lines before and after the line of a frame
	maxCodeWidth = 200
	mapSuffix    = ".map"
)

// Frame is one place of a stack.
type Frame struct {
	Function string `json:"function"`
	File     string `json:"file"`
	Line     int    `json:"line"`
	Column   int    `json:"column"`
	// App is false for a file of Trebi, of a package or of the browser.
	App bool `json:"app"`
	// Code has the lines around the place. It is empty when Trebi has no source map.
	Code []CodeLine `json:"code"`

	extension bool
}

// CodeLine is one line of a source file.
type CodeLine struct {
	Line int    `json:"line"`
	Text string `json:"text"`
}

// sourceMaps finds the source of the code of a built page. It makes a map at the first error of a page, one at a time. Only the problem worker of Insights uses it.
type sourceMaps struct {
	apps  *Service
	log   *slog.Logger
	tried map[string]bool
}

// frameRE reads a frame of V8 ("at name (address:1:2)") and of Safari and Firefox ("name@address:1:2").
var frameRE = regexp.MustCompile(`^\s*(?:at (?:async )?(?:(.*?) \()?|([^@]*)@)?((?:[a-z-]+://|/)[^\s()]*?):(\d+):(\d+)\)?\s*$`)

// Resolve gives the places of stack, the newest first. A place in the built page of version is a place in its source when Trebi has the map.
func (m *sourceMaps) Resolve(ctx context.Context, a App, version int, stack string) []Frame {
	var out []Frame
	for line := range strings.Lines(stack) {
		if f, ok := parseFrame(a, line); ok && len(out) < maxFrames {
			out = append(out, f)
		}
	}
	if ctx.Err() != nil || !slices.ContainsFunc(out, Frame.built) {
		return out
	}
	source, err := m.open(ctx, a, version)
	if err != nil {
		m.log.WarnContext(ctx, "app source map", "artifact_id", a.ArtifactID, "version", version, "err", err)
	}
	if source == nil {
		return out
	}
	for i, f := range out {
		if f.built() {
			out[i] = f.in(source)
		}
	}
	return out
}

// open gives the map of the built page of version, or nil when the page has none.
func (m *sourceMaps) open(ctx context.Context, a App, version int) (*sourcemap.Consumer, error) {
	files, err := m.apps.files.Files(ctx, a.ArtifactID, version)
	if err != nil {
		return nil, err
	}
	built := slices.IndexFunc(files, func(f core.File) bool { return f.Path == pageBuilt })
	if built < 0 || !slices.ContainsFunc(files, func(f core.File) bool { return f.Path == pageSource }) {
		return nil, nil
	}
	dir := filepath.Join(home.AppMapsDir(), a.ArtifactID)
	file := filepath.Join(dir, files[built].SHA256+mapSuffix)
	raw, err := os.ReadFile(file)
	if errors.Is(err, os.ErrNotExist) {
		if m.tried[file] {
			return nil, nil
		}
		if len(m.tried) >= maxMapTries {
			clear(m.tried)
		}
		m.tried[file] = true
		if raw, err = m.build(ctx, a, version, files); err == nil {
			err = m.keep(dir, file, raw)
		}
	}
	if err != nil {
		return nil, err
	}
	return sourcemap.Parse("", raw)
}

// build makes the map from the saved files of version. Errors: another Bun, a failed build, and a saved page that is not the build of its source.
func (m *sourceMaps) build(ctx context.Context, a App, version int, files []core.File) ([]byte, error) {
	ctx, cancel := context.WithTimeout(ctx, mapTimeout)
	defer cancel()
	tmp, err := os.MkdirTemp("", "trebi-page-source-")
	if err != nil {
		return nil, err
	}
	defer os.RemoveAll(tmp)
	err = unpack(tmp, pathsOf(files), func(p string) (io.ReadCloser, error) {
		rc, _, err := m.apps.files.OpenFile(ctx, a.ArtifactID, version, p)
		return rc, err
	})
	if err != nil {
		return nil, err
	}
	if slices.ContainsFunc(files, func(f core.File) bool { return f.Path == bunLockFile }) {
		if out, err := m.apps.bun.Install(ctx, tmp); err != nil {
			return nil, fmt.Errorf("%w: %s", err, out)
		}
	}
	js, sourceMap, err := m.apps.bun.BuildPageMap(ctx, tmp)
	if err != nil {
		return nil, err
	}
	saved, err := os.ReadFile(filepath.Join(tmp, filepath.FromSlash(pageBuilt)))
	if err != nil {
		return nil, err
	}
	// Bun adds its debug id to a build with a map.
	if i := bytes.LastIndex(js, []byte("\n//# debugId=")); i >= 0 {
		js = js[:i]
	}
	if !bytes.Equal(bytes.TrimSpace(js), bytes.TrimSpace(saved)) {
		return nil, errors.New("the saved page is not the build of its source")
	}
	return sourceMap, nil
}

// keep writes a new map, and deletes the oldest maps of the app.
func (m *sourceMaps) keep(dir, file string, raw []byte) error {
	if err := os.MkdirAll(dir, 0o700); err != nil {
		return err
	}
	if err := home.WriteAtomic(file, raw, 0o600); err != nil {
		return err
	}
	entries, err := os.ReadDir(dir)
	if err != nil {
		return err
	}
	age := func(e os.DirEntry) time.Time {
		info, err := e.Info()
		if err != nil {
			return time.Time{}
		}
		return info.ModTime()
	}
	slices.SortFunc(entries, func(x, y os.DirEntry) int { return age(y).Compare(age(x)) })
	for _, e := range entries[min(len(entries), keepMaps):] {
		err = errors.Join(err, os.Remove(filepath.Join(dir, e.Name())))
	}
	return err
}

// parseFrame reads one line of a stack of a page, or of the service, of a.
func parseFrame(a App, line string) (Frame, bool) {
	x := frameRE.FindStringSubmatch(strings.TrimRight(line, "\r\n"))
	if x == nil {
		return Frame{}, false
	}
	f := Frame{Function: cmp.Or(x[1], x[2]), Code: []CodeLine{}}
	f.Line, _ = strconv.Atoi(x[4]) // the pattern has digits only
	f.Column, _ = strconv.Atoi(x[5])
	u, err := url.Parse(x[3])
	if err != nil {
		return Frame{}, false
	}
	switch u.Scheme {
	case "http", "https":
		// A cloud address and a phone have a prefix before the address of the app.
		if _, p, ok := strings.Cut(u.Path, appBase(a.Name)); ok {
			f.File, f.App = cmp.Or(p, a.Manifest.Entry), true
			return f, true
		}
		f.File = u.Path
	case "", "file":
		f.File = u.Path
		if _, p, ok := strings.Cut(u.Path, filepath.ToSlash(home.AppDir(a.ArtifactID))+"/v"); ok {
			_, f.File, _ = strings.Cut(p, "/")
			f.App = ownFile(f.File)
		}
	default:
		f.File, f.extension = u.Scheme, strings.HasSuffix(u.Scheme, "-extension") || u.Scheme == "webkit-masked-url"
	}
	return f, true
}

// built reports whether f is in a built page and not in its source.
func (f Frame) built() bool { return f.App && f.File == pageBuilt }

// in is the place of f in the source of the built page.
func (f Frame) in(m *sourcemap.Consumer) Frame {
	source, _, line, column, ok := m.Source(f.Line, f.Column-1)
	if !ok || source == "" {
		return f
	}
	p := strings.TrimPrefix(source, "../")
	out := Frame{Function: f.Function, File: p, Line: line, Column: column + 1, Code: []CodeLine{}, App: ownFile(p)}
	if len(out.Function) <= 2 {
		out.Function = "" // the build made this name
	}
	if !out.App {
		return out
	}
	lines := strings.Split(m.SourceContent(source), "\n")
	for n := max(1, line-codeAround); n <= min(len(lines), line+codeAround); n++ {
		out.Code = append(out.Code, CodeLine{Line: n, Text: cutRunes(lines[n-1], maxCodeWidth)})
	}
	return out
}

// ownFile reports whether the author of the app wrote the file p.
func ownFile(p string) bool {
	return !strings.HasPrefix(p, "node_modules/") && !strings.HasPrefix(p, runtimeFolder+"/")
}
