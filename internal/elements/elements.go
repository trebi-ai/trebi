// Package elements embeds the vendored builds of trebi-elements and serves
// them at /_t/<lib>@<major>/. The files are the output of scripts/pack.mjs,
// copied byte-identical by scripts/vendor-elements.sh.
package elements

import (
	"bytes"
	"compress/gzip"
	"embed"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"mime"
	"net/http"
	"path"
	"slices"
	"strconv"
	"strings"
)

//go:embed all:dist
var dist embed.FS

// FS is the embedded tree: one folder for each build, named <lib>@<major>.
func FS() fs.FS {
	sub, err := fs.Sub(dist, "dist")
	if err != nil {
		panic(err) // the embedded folder always exists
	}
	return sub
}

// ErrNotFound means an unknown build, an unknown file, or a path that leaves the build.
var ErrNotFound = errors.New("elements: not found")

const (
	manifestName = "manifest.json"
	preloadName  = "preload.json"
)

// File is one entry of a manifest. SHA256 and Size describe the stored bytes.
// A gzip file also has RawSHA256, the hash of the bytes after decoding.
type File struct {
	SHA256    string `json:"sha256"`
	RawSHA256 string `json:"raw_sha256,omitempty"`
	Size      int64  `json:"size"`
	Encoding  string `json:"encoding,omitempty"`
	Immutable bool   `json:"immutable"`
}

// Build is the manifest of one folder.
type Build struct {
	Lib     string          `json:"lib"`
	Major   string          `json:"major"`
	Version string          `json:"version"`
	Files   map[string]File `json:"files"`
}

// Key is the folder name and the URL segment: <lib>@<major>.
func (b Build) Key() string { return b.Lib + "@" + b.Major }

// Preload is the preload.json of a build: the static import closure of each
// entry and of each lazy part, such as "markdown" or "chart:bar". Each list
// starts with the file itself. The paths are relative to the build folder.
type Preload struct {
	V       int                 `json:"v"`
	Entries map[string][]string `json:"entries"`
	Lazy    map[string][]string `json:"lazy"`
}

// Library serves a set of builds.
type Library struct {
	fsys     fs.FS
	builds   map[string]Build
	preloads map[string]Preload
}

// New reads the manifest of each <lib>@<major> folder of fsys, and its
// preload.json when the manifest lists one. It fails when a manifest does not
// parse, does not match its folder, or lists a missing file, and when a
// preload.json does not parse or names a file that the manifest does not list.
func New(fsys fs.FS) (*Library, error) {
	entries, err := fs.ReadDir(fsys, ".")
	if err != nil {
		return nil, fmt.Errorf("elements: %w", err)
	}
	l := &Library{fsys: fsys, builds: map[string]Build{}, preloads: map[string]Preload{}}
	for _, e := range entries {
		if !e.IsDir() {
			continue
		}
		raw, err := fs.ReadFile(fsys, path.Join(e.Name(), manifestName))
		if err != nil {
			return nil, fmt.Errorf("elements: %s: %w", e.Name(), err)
		}
		var b Build
		if err := json.Unmarshal(raw, &b); err != nil {
			return nil, fmt.Errorf("elements: %s manifest: %w", e.Name(), err)
		}
		if b.Key() != e.Name() {
			return nil, fmt.Errorf("elements: folder %s holds the manifest of %s", e.Name(), b.Key())
		}
		for name := range b.Files {
			if _, err := fs.Stat(fsys, path.Join(e.Name(), name)); err != nil {
				return nil, fmt.Errorf("elements: %s lists %s: %w", e.Name(), name, err)
			}
		}
		l.builds[b.Key()] = b
		if _, ok := b.Files[preloadName]; ok {
			p, err := l.readPreload(b)
			if err != nil {
				return nil, err
			}
			l.preloads[b.Key()] = p
		}
	}
	return l, nil
}

// Has reports whether the library holds the build lib@major.
func (l *Library) Has(lib, major string) bool {
	if l == nil {
		return false
	}
	_, ok := l.builds[lib+"@"+major]
	return ok
}

// Build returns the manifest of build key, such as "elements@1".
func (l *Library) Build(key string) (Build, bool) {
	if l == nil {
		return Build{}, false
	}
	b, ok := l.builds[key]
	return b, ok
}

// Preload returns the preload.json of build key. ok is false for an older
// build with no such file.
func (l *Library) Preload(key string) (Preload, bool) {
	if l == nil {
		return Preload{}, false
	}
	p, ok := l.preloads[key]
	return p, ok
}

// OpenStored opens the stored bytes of file name of build key. A gzip file stays gzip.
func (l *Library) OpenStored(key, name string) (io.ReadCloser, error) {
	if l == nil {
		return nil, ErrNotFound
	}
	if _, ok := l.builds[key].Files[name]; !ok || !fs.ValidPath(name) {
		return nil, ErrNotFound
	}
	return l.fsys.Open(path.Join(key, name))
}

// ReadFile returns the decoded bytes of file name of build key.
func (l *Library) ReadFile(key, name string) ([]byte, error) {
	if l == nil {
		return nil, ErrNotFound
	}
	f, ok := l.builds[key].Files[name]
	if !ok || !fs.ValidPath(name) {
		return nil, ErrNotFound
	}
	raw, err := fs.ReadFile(l.fsys, path.Join(key, name))
	if err != nil || f.Encoding != "gzip" {
		return raw, err
	}
	zr, err := gzip.NewReader(bytes.NewReader(raw))
	if err != nil {
		return nil, fmt.Errorf("elements: %s/%s: %w", key, name, err)
	}
	defer zr.Close()
	return io.ReadAll(zr)
}

// Builds lists the builds, sorted by key.
func (l *Library) Builds() []Build {
	if l == nil {
		return nil
	}
	out := make([]Build, 0, len(l.builds))
	for _, b := range l.builds {
		out = append(out, b)
	}
	slices.SortFunc(out, func(a, b Build) int { return strings.Compare(a.Key(), b.Key()) })
	return out
}

// Serve writes file name of build key (such as "elements@1"). It returns
// ErrNotFound before it writes anything when there is no such file.
func (l *Library) Serve(w http.ResponseWriter, r *http.Request, key, name string) error {
	if l == nil {
		return ErrNotFound
	}
	b, ok := l.builds[key]
	if !ok {
		return ErrNotFound
	}
	f, ok := b.Files[name]
	if !ok || !fs.ValidPath(name) {
		return ErrNotFound
	}
	src, err := l.fsys.Open(path.Join(key, name))
	if err != nil {
		return ErrNotFound
	}
	defer src.Close()

	gz := f.Encoding == "gzip"
	decode := gz && !acceptsGzip(r.Header.Get("Accept-Encoding"))
	etag := f.SHA256
	if decode {
		etag = f.RawSHA256
	}
	etag = `"` + etag + `"`

	h := w.Header()
	h.Set("Access-Control-Allow-Origin", "*")
	h.Set("Cross-Origin-Resource-Policy", "cross-origin")
	h.Set("X-Content-Type-Options", "nosniff")
	h.Set("Content-Type", contentType(name))
	h.Set("ETag", etag)
	if f.Immutable {
		h.Set("Cache-Control", "public, max-age=31536000, immutable")
	} else {
		h.Set("Cache-Control", "no-cache")
	}
	if gz {
		h.Add("Vary", "Accept-Encoding")
	}
	if matchesETag(r.Header.Get("If-None-Match"), etag) {
		w.WriteHeader(http.StatusNotModified)
		return nil
	}
	var body io.Reader = src
	switch {
	case decode:
		zr, err := gzip.NewReader(src)
		if err != nil {
			return fmt.Errorf("elements: %s/%s: %w", key, name, err)
		}
		defer zr.Close()
		body = zr
	case gz:
		h.Set("Content-Encoding", "gzip")
		h.Set("Content-Length", strconv.FormatInt(f.Size, 10))
	default:
		h.Set("Content-Length", strconv.FormatInt(f.Size, 10))
	}
	w.WriteHeader(http.StatusOK)
	if r.Method != http.MethodHead {
		_, _ = io.Copy(w, body) // the client went away
	}
	return nil
}

func contentType(name string) string {
	switch ext := strings.ToLower(path.Ext(name)); ext {
	case ".js", ".mjs":
		return "text/javascript"
	case ".css":
		return "text/css"
	case ".json":
		return "application/json"
	case ".wasm":
		return "application/wasm"
	case ".woff2":
		return "font/woff2"
	case ".svg":
		return "image/svg+xml"
	default:
		if t := mime.TypeByExtension(ext); t != "" {
			return t
		}
		return "application/octet-stream"
	}
}

// acceptsGzip reports whether an Accept-Encoding header allows gzip.
func acceptsGzip(header string) bool {
	for _, part := range strings.Split(header, ",") {
		coding, params, _ := strings.Cut(strings.TrimSpace(part), ";")
		if !strings.EqualFold(strings.TrimSpace(coding), "gzip") {
			continue
		}
		if q, ok := strings.CutPrefix(strings.ReplaceAll(params, " ", ""), "q="); ok {
			v, err := strconv.ParseFloat(q, 64)
			return err != nil || v > 0
		}
		return true
	}
	return false
}

// matchesETag reports whether an If-None-Match header names etag.
func matchesETag(header, etag string) bool {
	for _, part := range strings.Split(header, ",") {
		p := strings.TrimPrefix(strings.TrimSpace(part), "W/")
		if p == "*" || p == etag {
			return true
		}
	}
	return false
}

func (l *Library) readPreload(b Build) (Preload, error) {
	raw, err := l.ReadFile(b.Key(), preloadName)
	if err != nil {
		return Preload{}, fmt.Errorf("elements: %s %s: %w", b.Key(), preloadName, err)
	}
	var p Preload
	if err := json.Unmarshal(raw, &p); err != nil {
		return Preload{}, fmt.Errorf("elements: %s %s: %w", b.Key(), preloadName, err)
	}
	if p.V != 1 {
		return Preload{}, fmt.Errorf("elements: %s %s has version %d, want 1", b.Key(), preloadName, p.V)
	}
	for _, group := range []map[string][]string{p.Entries, p.Lazy} {
		for name, list := range group {
			for _, f := range list {
				if _, ok := b.Files[f]; !ok {
					return Preload{}, fmt.Errorf("elements: %s %s: %q names %s, which the manifest does not list", b.Key(), preloadName, name, f)
				}
			}
		}
	}
	return p, nil
}
