package artifacts

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"html"
	"maps"
	"path"
	"slices"
	"strings"

	"github.com/evanw/esbuild/pkg/api"
)

// Paths of the build outputs in a content link. A bundle never holds them.
const (
	buildFolder = "__build/"
	buildJS     = buildFolder + "app.js"
	buildCSS    = buildFolder + "app.css"

	// libReact is the folder of the react build of trebi-elements.
	libReact = "/_t/react@1/"

	uiPrefix  = "@/components/ui/"
	maxErrors = 10
	bundleNS  = "trebi"
)

// ImportMap is the import map of a React page: the bare names that a page
// can import and the URLs that serve them.
type ImportMap struct {
	Imports map[string]string `json:"imports"`
}

// Build is the output of one JSX build. The service stores it as one blob.
type Build struct {
	JS       []byte   `json:"js"`
	CSS      []byte   `json:"css,omitempty"`
	Warnings []string `json:"warnings,omitempty"`
}

// JSXBuilder compiles a React page with esbuild. Bare imports stay external
// and resolve through the import map in the shell page.
type JSXBuilder struct {
	imports ImportMap
}

func NewJSXBuilder(m ImportMap) *JSXBuilder { return &JSXBuilder{imports: m} }

// isJSXEntry reports whether the entry file is a React page.
func isJSXEntry(p string) bool {
	ext := strings.ToLower(path.Ext(p))
	return ext == ".jsx" || ext == ".tsx"
}

// jsxLoaders maps the extension of a file that a build can read to its loader.
//
//nolint:gochecknoglobals // static table, never mutated
var jsxLoaders = map[string]api.Loader{
	".jsx": api.LoaderJSX, ".tsx": api.LoaderTSX, ".ts": api.LoaderTS,
	".js": api.LoaderJS, ".mjs": api.LoaderJS, ".css": api.LoaderCSS, ".json": api.LoaderJSON,
	".png": api.LoaderDataURL, ".jpg": api.LoaderDataURL, ".jpeg": api.LoaderDataURL, ".gif": api.LoaderDataURL,
	".webp": api.LoaderDataURL, ".svg": api.LoaderDataURL, ".woff": api.LoaderDataURL, ".woff2": api.LoaderDataURL,
}

// isBuildInput reports whether the build can read the file p.
func isBuildInput(p string) bool {
	_, ok := jsxLoaders[strings.ToLower(path.Ext(p))]
	return ok
}

// resolveExts is the order of the extensions that a relative import can omit.
//
//nolint:gochecknoglobals // static table, never mutated
var resolveExts = []string{".tsx", ".ts", ".jsx", ".js", ".mjs", ".json", ".css"}

// Build compiles the entry file and the files that it imports. A relative
// import comes from files. A bare import must name a key of the import map.
func (b *JSXBuilder) Build(ctx context.Context, files map[string][]byte, entry string) (Build, error) {
	if err := ctx.Err(); err != nil {
		return Build{}, err
	}
	if _, ok := files[entry]; !ok {
		return Build{}, &InvalidError{Fields: []FieldError{{Field: "files." + entry, Message: "is not in the bundle"}}}
	}
	res := api.Build(api.BuildOptions{
		EntryPoints:   []string{entry},
		Bundle:        true,
		Write:         false,
		Format:        api.FormatESModule,
		Target:        api.ES2022,
		JSX:           api.JSXAutomatic,
		JSXDev:        false,
		Charset:       api.CharsetUTF8,
		Outfile:       buildJS,
		LogLevel:      api.LogLevelSilent,
		LegalComments: api.LegalCommentsNone,
		Define:        map[string]string{"process.env.NODE_ENV": `"production"`},
		Plugins:       []api.Plugin{{Name: "trebi-bundle", Setup: (&jsxResolver{b: b, files: files, entry: entry}).setup}},
	})
	if len(res.Errors) > 0 {
		return Build{}, &InvalidError{Fields: fieldErrors(res.Errors)}
	}
	var out Build
	for _, f := range res.OutputFiles {
		switch path.Ext(f.Path) {
		case ".js":
			out.JS = f.Contents
		case ".css":
			out.CSS = f.Contents
		}
	}
	for _, w := range res.Warnings {
		out.Warnings = append(out.Warnings, fieldError(w).String())
	}
	if len(out.JS) == 0 {
		return Build{}, &InvalidError{Fields: []FieldError{{Field: "files." + entry, Message: "the build made no output"}}}
	}
	return out, ctx.Err()
}

func (f FieldError) String() string { return f.Field + ": " + f.Message }

// fieldErrors turns esbuild messages into field errors. Each field names the
// file with its line and column, such as files.App.jsx:12:5.
func fieldErrors(msgs []api.Message) []FieldError {
	var out []FieldError
	for _, m := range msgs {
		if len(out) == maxErrors {
			out = append(out, FieldError{Field: "files", Message: fmt.Sprintf("%d more errors", len(msgs)-maxErrors)})
			break
		}
		out = append(out, fieldError(m))
	}
	return out
}

func fieldError(m api.Message) FieldError {
	field := "files"
	if l := m.Location; l != nil && l.File != "" {
		file := strings.TrimPrefix(l.File, bundleNS+":")
		field = fmt.Sprintf("files.%s:%d:%d", file, l.Line, l.Column+1)
	}
	return FieldError{Field: field, Message: m.Text}
}

// jsxResolver is the esbuild plugin of one build. It reads the files of the
// bundle and never touches the disk.
type jsxResolver struct {
	b     *JSXBuilder
	files map[string][]byte
	entry string
}

func (r *jsxResolver) setup(pb api.PluginBuild) {
	pb.OnResolve(api.OnResolveOptions{Filter: ".*"}, r.resolve)
	pb.OnLoad(api.OnLoadOptions{Filter: ".*", Namespace: bundleNS}, r.load)
}

func (r *jsxResolver) resolve(a api.OnResolveArgs) (api.OnResolveResult, error) {
	if a.Kind == api.ResolveEntryPoint {
		// esbuild can pass "./<entry>" when a file of that name is in the working folder.
		return api.OnResolveResult{Path: r.entry, Namespace: bundleNS}, nil
	}
	p := a.Path
	switch {
	case strings.HasPrefix(p, "./") || strings.HasPrefix(p, "../") || p == "." || p == "..":
		return r.relative(a)
	case strings.HasPrefix(p, "data:") || strings.HasPrefix(p, "#"):
		return api.OnResolveResult{Path: p, External: true}, nil
	case a.Kind == api.ResolveCSSURLToken && (strings.HasPrefix(p, "/") || strings.Contains(p, "://")):
		return api.OnResolveResult{Path: p, External: true}, nil
	case strings.HasPrefix(p, "/") || strings.Contains(p, "://"):
		return api.OnResolveResult{Errors: []api.Message{{Text: fmt.Sprintf("import %q must be a relative path or a package name", p)}}}, nil
	}
	if _, ok := r.b.imports.Imports[p]; ok {
		return api.OnResolveResult{Path: p, External: true}, nil
	}
	return api.OnResolveResult{Errors: []api.Message{{Text: r.b.unknownPackage(p)}}}, nil
}

// relative finds the bundle file that a relative import names.
func (r *jsxResolver) relative(a api.OnResolveArgs) (api.OnResolveResult, error) {
	base := path.Join(path.Dir(a.Importer), a.Path)
	if base == ".." || strings.HasPrefix(base, "../") {
		return api.OnResolveResult{Errors: []api.Message{{Text: fmt.Sprintf("import %q leaves the bundle", a.Path)}}}, nil
	}
	cands := []string{base}
	for _, ext := range resolveExts {
		cands = append(cands, base+ext)
	}
	for _, ext := range resolveExts {
		cands = append(cands, path.Join(base, "index"+ext))
	}
	for _, c := range cands {
		if _, ok := r.files[c]; ok {
			return api.OnResolveResult{Path: c, Namespace: bundleNS}, nil
		}
	}
	return api.OnResolveResult{Errors: []api.Message{{Text: fmt.Sprintf("file %q is not in the bundle", base)}}}, nil
}

func (r *jsxResolver) load(a api.OnLoadArgs) (api.OnLoadResult, error) {
	data, ok := r.files[a.Path]
	if !ok {
		return api.OnLoadResult{}, fmt.Errorf("file %s is not in the bundle", a.Path)
	}
	ld, ok := jsxLoaders[strings.ToLower(path.Ext(a.Path))]
	if !ok {
		return api.OnLoadResult{}, fmt.Errorf("file %s has a type that a page cannot import", a.Path)
	}
	s := string(data)
	return api.OnLoadResult{Contents: &s, Loader: ld}, nil
}

// Page returns the shell HTML of a React page: the import map, the theme, the
// Tailwind script, the root element and a module that mounts the build.
func (b *JSXBuilder) Page(title string, build Build) []byte {
	m, _ := json.Marshal(b.imports) // a map of strings; the encoder escapes < and >
	var w bytes.Buffer
	w.WriteString("<!doctype html>\n<html lang=\"en\">\n<head>\n<meta charset=\"utf-8\">\n")
	w.WriteString("<meta name=\"viewport\" content=\"width=device-width, initial-scale=1\">\n")
	fmt.Fprintf(&w, "<title>%s</title>\n", html.EscapeString(title))
	fmt.Fprintf(&w, "<script type=\"importmap\">%s</script>\n", m)
	fmt.Fprintf(&w, "<link rel=\"stylesheet\" href=\"%stheme.css\">\n", libReact)
	if len(build.CSS) > 0 {
		fmt.Fprintf(&w, "<link rel=\"stylesheet\" href=\"%s\">\n", buildCSS)
	}
	fmt.Fprintf(&w, "<script src=\"%stailwind.js\"></script>\n</head>\n<body>\n<div id=\"root\"></div>\n", libReact)
	fmt.Fprintf(&w, "<script type=\"module\">\nimport { mount } from \"%sboot.js\";\nimport * as page from \"./%s\";\n", libReact, buildJS)
	w.WriteString("mount(page, document.getElementById(\"root\"));\n</script>\n</body>\n</html>\n")
	return w.Bytes()
}

// unknownPackage is the error text of a bare import that the import map lacks.
func (b *JSXBuilder) unknownPackage(name string) string {
	var names []string
	ui := false
	for _, k := range slices.Sorted(maps.Keys(b.imports.Imports)) {
		if strings.HasPrefix(k, uiPrefix) {
			ui = true
			continue
		}
		names = append(names, k)
	}
	if ui {
		names = append(names, uiPrefix+"<name>")
	}
	return fmt.Sprintf("package %s is not available in Trebi; use one of: %s", name, strings.Join(names, ", "))
}
