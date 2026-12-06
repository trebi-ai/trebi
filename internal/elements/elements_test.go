package elements

import (
	"bytes"
	"compress/gzip"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"maps"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"testing/fstest"
)

func TestLibraryServe(t *testing.T) {
	t.Parallel()
	fsys, raw := testFS(t)
	lib, err := New(fsys)
	if err != nil {
		t.Fatal(err)
	}
	tests := []struct {
		name       string
		key, file  string
		method     string
		header     map[string]string
		wantCode   int
		wantType   string
		wantCache  string
		wantEnc    string
		wantBody   []byte // nil skips the body check
		wantETagOf string // raw or stored bytes of this file
		notFound   bool
	}{
		{name: "entry is no-cache with an etag", key: "elements@1", file: "trebi.js", wantCode: 200, wantType: "text/javascript", wantCache: "no-cache", wantBody: raw["trebi.js"], wantETagOf: "trebi.js"},
		{name: "hashed chunk is immutable", key: "elements@1", file: "chunks/x-abc.js", wantCode: 200, wantCache: "public, max-age=31536000, immutable", wantBody: raw["chunks/x-abc.js"]},
		{name: "wasm has its type", key: "elements@1", file: "assets/engine.wasm", header: map[string]string{"Accept-Encoding": "gzip"}, wantCode: 200, wantType: "application/wasm", wantEnc: "gzip", wantCache: "immutable"},
		{name: "gzip goes as stored", key: "elements@1", file: "index.js", header: map[string]string{"Accept-Encoding": "br, gzip;q=0.8"}, wantCode: 200, wantEnc: "gzip", wantCache: "no-cache"},
		{name: "gzip is decoded without Accept-Encoding", key: "elements@1", file: "index.js", wantCode: 200, wantBody: raw["index.js"], wantETagOf: "index.js"},
		{name: "gzip is decoded when q is zero", key: "elements@1", file: "index.js", header: map[string]string{"Accept-Encoding": "gzip;q=0"}, wantCode: 200, wantBody: raw["index.js"]},
		{name: "matching etag gives 304", key: "elements@1", file: "trebi.js", header: map[string]string{"If-None-Match": `"` + hexSum(raw["trebi.js"]) + `"`}, wantCode: 304},
		{name: "head has no body", key: "elements@1", file: "trebi.js", method: http.MethodHead, wantCode: 200, wantBody: []byte{}},
		{name: "unknown major", key: "elements@9", file: "trebi.js", notFound: true},
		{name: "unknown file", key: "elements@1", file: "nope.js", notFound: true},
		{name: "dot dot", key: "elements@1", file: "../elements@1/trebi.js", notFound: true},
		{name: "manifest is not served", key: "elements@1", file: "manifest.json", notFound: true},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			method := tc.method
			if method == "" {
				method = http.MethodGet
			}
			req := httptest.NewRequest(method, "/_t/"+tc.key+"/"+tc.file, nil)
			for k, v := range tc.header {
				req.Header.Set(k, v)
			}
			rec := httptest.NewRecorder()
			err := lib.Serve(rec, req, tc.key, tc.file)
			if tc.notFound {
				if !errors.Is(err, ErrNotFound) || rec.Body.Len() != 0 {
					t.Fatalf("err = %v, body = %d bytes", err, rec.Body.Len())
				}
				return
			}
			if err != nil {
				t.Fatal(err)
			}
			res := rec.Result()
			if res.StatusCode != tc.wantCode {
				t.Fatalf("code = %d", res.StatusCode)
			}
			h := res.Header
			if h.Get("Access-Control-Allow-Origin") != "*" || h.Get("Cross-Origin-Resource-Policy") != "cross-origin" || h.Get("X-Content-Type-Options") != "nosniff" {
				t.Fatalf("headers = %v", h)
			}
			if tc.wantType != "" && h.Get("Content-Type") != tc.wantType {
				t.Fatalf("type = %q", h.Get("Content-Type"))
			}
			if !strings.Contains(h.Get("Cache-Control"), tc.wantCache) {
				t.Fatalf("cache-control = %q, want %q", h.Get("Cache-Control"), tc.wantCache)
			}
			if h.Get("Content-Encoding") != tc.wantEnc {
				t.Fatalf("encoding = %q", h.Get("Content-Encoding"))
			}
			if tc.wantETagOf != "" && h.Get("ETag") != `"`+hexSum(raw[tc.wantETagOf])+`"` {
				t.Fatalf("etag = %q", h.Get("ETag"))
			}
			if tc.wantBody != nil && !bytes.Equal(rec.Body.Bytes(), tc.wantBody) {
				t.Fatalf("body = %q", rec.Body.Bytes())
			}
			if tc.wantEnc == "gzip" {
				zr, err := gzip.NewReader(rec.Body)
				if err != nil {
					t.Fatal(err)
				}
				got, _ := io.ReadAll(zr)
				if !bytes.Equal(got, raw[tc.file]) {
					t.Fatalf("decoded body differs for %s", tc.file)
				}
			}
		})
	}
}

func TestNewRejectsBrokenFolders(t *testing.T) {
	t.Parallel()
	tests := map[string]fstest.MapFS{
		"bad manifest":     {"elements@1/manifest.json": {Data: []byte("{")}},
		"missing file":     {"elements@1/manifest.json": {Data: []byte(`{"lib":"elements","major":"1","files":{"a.js":{}}}`)}},
		"wrong folder key": {"elements@2/manifest.json": {Data: []byte(`{"lib":"elements","major":"1","files":{}}`)}},
		"no manifest":      {"elements@1/a.js": {Data: []byte("x")}},
	}
	for name, m := range tests {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			if _, err := New(m); err == nil {
				t.Fatal("want an error")
			}
		})
	}
}

func TestLibraryHasAndBuilds(t *testing.T) {
	t.Parallel()
	fsys, _ := testFS(t)
	lib, err := New(fsys)
	if err != nil {
		t.Fatal(err)
	}
	if !lib.Has("elements", "1") || lib.Has("elements", "2") || lib.Has("react", "1") {
		t.Fatal("Has answers wrong")
	}
	if b := lib.Builds(); len(b) != 1 || b[0].Key() != "elements@1" || b[0].Version != "1.0.0" {
		t.Fatalf("builds = %+v", b)
	}
	var none *Library
	if none.Has("elements", "1") || len(none.Builds()) != 0 {
		t.Fatal("a nil library holds nothing")
	}
}

func TestLibraryPreload(t *testing.T) {
	t.Parallel()
	graph := `{"v":1,"entries":{"index.js":["index.js","chunks/x-abc.js","trebi.js"]},"lazy":{"chart":["chunks/x-abc.js"]}}`
	fsys, _ := testFS(t, map[string][]byte{preloadName: []byte(graph)})
	lib, err := New(fsys)
	if err != nil {
		t.Fatal(err)
	}
	p, ok := lib.Preload("elements@1")
	if !ok || p.V != 1 || strings.Join(p.Entries["index.js"], ",") != "index.js,chunks/x-abc.js,trebi.js" || len(p.Lazy["chart"]) != 1 {
		t.Fatalf("preload = %+v, %v", p, ok)
	}
	if _, ok := lib.Preload("react@1"); ok {
		t.Fatal("an unknown build has no preload")
	}

	plain, _ := testFS(t)
	if lib, err = New(plain); err != nil {
		t.Fatal(err)
	}
	if _, ok := lib.Preload("elements@1"); ok {
		t.Fatal("a build with no preload.json gives false")
	}
	var none *Library
	if _, ok := none.Preload("elements@1"); ok {
		t.Fatal("a nil library has no preload")
	}

	for name, bad := range map[string]string{
		"not json":      `{`,
		"wrong version": `{"v":2,"entries":{},"lazy":{}}`,
		"unlisted file": `{"v":1,"entries":{"index.js":["index.js","chunks/gone.js"]},"lazy":{}}`,
	} {
		fsys, _ := testFS(t, map[string][]byte{preloadName: []byte(bad)})
		if _, err := New(fsys); err == nil {
			t.Errorf("%s: want an error", name)
		}
	}
}

// TestEmbeddedPreloadMatchesFiles checks that each path of the embedded
// preload.json is a file of the manifest of its build.
func TestEmbeddedPreloadMatchesFiles(t *testing.T) {
	t.Parallel()
	lib, err := New(FS())
	if err != nil {
		t.Fatal(err)
	}
	p, ok := lib.Preload("elements@1")
	if !ok || len(p.Entries["doc.js"]) == 0 || len(p.Lazy["markdown"]) == 0 || len(p.Lazy["chart:bar"]) == 0 {
		t.Fatalf("elements@1 preload = %+v, %v", p, ok)
	}
	b, _ := lib.Build("elements@1")
	for _, group := range []map[string][]string{p.Entries, p.Lazy} {
		for name, list := range group {
			for _, f := range list {
				if _, ok := b.Files[f]; !ok {
					t.Errorf("%s names %s, which is not in the manifest", name, f)
				}
			}
		}
	}
}

// TestEmbeddedManifestMatchesFiles checks each embedded file against its
// manifest: the hash and the size of the stored bytes, and the hash of the
// decoded bytes of a gzip file.
func TestEmbeddedManifestMatchesFiles(t *testing.T) {
	t.Parallel()
	lib, err := New(FS())
	if err != nil {
		t.Fatal(err)
	}
	for _, name := range []string{"elements", "react"} {
		if !lib.Has(name, "1") {
			t.Fatalf("build %s@1 is not embedded", name)
		}
	}
	listed := map[string]bool{}
	for _, b := range lib.Builds() {
		for name, f := range b.Files {
			listed[b.Key()+"/"+name] = true
			stored, err := fs.ReadFile(FS(), b.Key()+"/"+name)
			if err != nil {
				t.Fatal(err)
			}
			if hexSum(stored) != f.SHA256 || int64(len(stored)) != f.Size {
				t.Errorf("%s/%s: stored bytes differ from the manifest", b.Key(), name)
			}
			if f.Encoding == "gzip" {
				zr, err := gzip.NewReader(bytes.NewReader(stored))
				if err != nil {
					t.Fatalf("%s/%s: %v", b.Key(), name, err)
				}
				raw, err := io.ReadAll(zr)
				if err != nil {
					t.Fatalf("%s/%s: %v", b.Key(), name, err)
				}
				if hexSum(raw) != f.RawSHA256 {
					t.Errorf("%s/%s: decoded bytes differ from raw_sha256", b.Key(), name)
				}
			}
		}
	}
	// No file sits outside its manifest.
	err = fs.WalkDir(FS(), ".", func(p string, d fs.DirEntry, err error) error {
		if err != nil || d.IsDir() || strings.HasSuffix(p, "/manifest.json") {
			return err
		}
		if !listed[p] {
			return fmt.Errorf("%s is not in a manifest", p)
		}
		return nil
	})
	if err != nil {
		t.Fatal(err)
	}
}

// TestEmbeddedServesThePack serves two files of the real build.
func TestEmbeddedServesThePack(t *testing.T) {
	t.Parallel()
	lib, err := New(FS())
	if err != nil {
		t.Fatal(err)
	}
	for key, files := range map[string][]string{"elements@1": {"trebi.js", "index.js"}, "react@1": {"boot.js", "importmap.json"}} {
		for _, name := range files {
			rec := httptest.NewRecorder()
			req := httptest.NewRequest(http.MethodGet, "/", nil)
			if err := lib.Serve(rec, req, key, name); err != nil || rec.Code != 200 || rec.Body.Len() == 0 {
				t.Fatalf("%s/%s: %v %d", key, name, err, rec.Code)
			}
		}
	}
}

func hexSum(b []byte) string {
	s := sha256.Sum256(b)
	return hex.EncodeToString(s[:])
}

func gz(t *testing.T, b []byte) []byte {
	t.Helper()
	var buf bytes.Buffer
	w := gzip.NewWriter(&buf)
	if _, err := w.Write(b); err != nil {
		t.Fatal(err)
	}
	if err := w.Close(); err != nil {
		t.Fatal(err)
	}
	return buf.Bytes()
}

// testFS holds one build, elements@1, with a plain entry, a gzip entry, a
// hashed chunk and a gzip WASM file, plus the extra files.
func testFS(t *testing.T, extra ...map[string][]byte) (fs.FS, map[string][]byte) {
	t.Helper()
	raw := map[string][]byte{
		"trebi.js":           []byte("export const a = 1;\n"),
		"index.js":           bytes.Repeat([]byte("export const b = 2;\n"), 100),
		"chunks/x-abc.js":    []byte("export const c = 3;\n"),
		"assets/engine.wasm": bytes.Repeat([]byte{0, 'a', 's', 'm'}, 500),
	}
	for _, e := range extra {
		maps.Copy(raw, e)
	}
	b := Build{Lib: "elements", Major: "1", Version: "1.0.0", Files: map[string]File{}}
	m := fstest.MapFS{}
	for name, data := range raw {
		f := File{SHA256: hexSum(data), Size: int64(len(data)), Immutable: strings.HasPrefix(name, "chunks/") || strings.HasPrefix(name, "assets/")}
		stored := data
		if name == "index.js" || strings.HasSuffix(name, ".wasm") || name == preloadName {
			stored = gz(t, data)
			f = File{SHA256: hexSum(stored), RawSHA256: hexSum(data), Size: int64(len(stored)), Encoding: "gzip", Immutable: f.Immutable}
		}
		b.Files[name] = f
		m["elements@1/"+name] = &fstest.MapFile{Data: stored}
	}
	mf, err := json.Marshal(b)
	if err != nil {
		t.Fatal(err)
	}
	m["elements@1/manifest.json"] = &fstest.MapFile{Data: mf}
	return m, raw
}
