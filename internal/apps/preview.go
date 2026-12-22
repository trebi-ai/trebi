package apps

import (
	"bytes"
	"cmp"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"image"
	"image/png"
	"io"
	"io/fs"
	"log/slog"
	"net"
	"net/http"
	"net/http/httputil"
	"net/url"
	"path"
	"path/filepath"
	"slices"
	"strconv"
	"strings"

	core "github.com/trebi-ai/trebi-artifacts"
	"github.com/trebi-ai/trebi-artifacts/elements"

	"github.com/trebi-ai/trebi/internal/apps/records"
	"github.com/trebi-ai/trebi/internal/audience"
)

// PreviewOptions is what the address of a check serves.
type PreviewOptions struct {
	// Files is the bundle of the version.
	Files    fs.FS
	Elements *elements.Library
	// ServicePort is the port of the running service of the app, or 0.
	ServicePort int
	// Records serves the records of the check. Nil answers 404.
	Records http.Handler
}

// preview is the address of one check: one version of one app, as the listener serves it. It records no open and no activity, and it asks for no approval.
type preview struct {
	a      App
	o      PreviewOptions
	files  *core.Host
	design Design
	// base has the handlers of the listener that read no store.
	base *Listener
}

// previewStore is the bundle as one version for the page host, which builds a React page.
type previewStore struct {
	a    App
	fsys fs.FS
	lib  *elements.Library
}

const (
	previewID = "preview"
	// sampleFiles is the folder of the files of the sample records.
	sampleFiles = filesFolder + "/sample/"
	// sampleCount is the number of sample records of each type, when no choice has more options.
	sampleCount = 12
)

// NewPreview serves /apps/<name>/ and /_t/ of a, and nothing else.
func NewPreview(a App, o PreviewOptions) http.Handler {
	store := previewStore{a: a, fsys: o.Files, lib: o.Elements}
	host, err := core.NewHost(store, make([]byte, 32), core.HostOptions{Elements: o.Elements, Builds: store}) // no content link is made
	if err != nil {
		return http.NotFoundHandler()
	}
	return &preview{a: a, o: o, files: host,
		design: DefaultDesignKit().Resolve(a.Manifest.Title, a.Manifest.Design, Glyph{}, DesignSetting{}),
		base:   &Listener{csp: pageCSP(nil), opts: ListenerOptions{Elements: o.Elements}, log: slog.Default().With("source", "apps")}}
}

func (p *preview) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	// A name that resolves to this machine does not reach the check.
	if host, _, err := net.SplitHostPort(r.Host); err != nil || !net.ParseIP(host).IsLoopback() {
		p.base.notFound(w)
		return
	}
	if rest, ok := strings.CutPrefix(r.URL.Path, libraryPrefix); ok && p.o.Elements != nil {
		p.base.serveLibrary(w, r, rest)
		return
	}
	p.app(w, r)
}

// app serves /apps/<name>/.
func (p *preview) app(w http.ResponseWriter, r *http.Request) {
	rest, ok := strings.CutPrefix(r.URL.Path, appsPrefix+p.a.Name+"/")
	if !ok || !cleanFile(rest) {
		p.base.notFound(w)
		return
	}
	m := p.a.Manifest
	switch {
	case strings.HasPrefix(rest, trebiFolder):
		p.trebi(w, r, rest)
	case p.o.ServicePort > 0 && m.Service != nil && slices.ContainsFunc(m.Service.Routes, func(route string) bool { return strings.HasPrefix("/"+rest, route) }):
		p.proxy(w, r)
	case strings.HasPrefix(rest, sampleFiles): // the check made the record that names it
		blankImage(w)
	// A new app has no data.
	case p.a.ArtifactID != "" && slices.ContainsFunc(m.Data.Serve, func(dir string) bool { return strings.HasPrefix(rest, dir) }):
		p.base.serveData(w, r, p.a, rest)
	case strings.HasPrefix(rest, filesFolder+"/"): // the file of a copied record
		blankImage(w)
	default:
		p.page(w, r, rest)
	}
}

// trebi serves the routes of Trebi under _trebi/.
func (p *preview) trebi(w http.ResponseWriter, r *http.Request, rest string) {
	switch {
	case strings.HasPrefix(rest, filesRoute+"/"): // the check reads no file of the app
		blankImage(w)
	case rest == bridgePath:
		p.bridge(w, r)
	case rest == core.ChatStreamPath:
		w.WriteHeader(http.StatusNoContent)
	case rest == liveRoute || rest == recordsRoute || strings.HasPrefix(rest, recordsRoute+"/"):
		if p.o.Records == nil {
			p.base.notFound(w)
			return
		}
		p.o.Records.ServeHTTP(w, r)
	default:
		p.look(w, r, strings.TrimPrefix(rest, trebiFolder))
	}
}

// page serves the entry, the views page, and each file of the web root.
func (p *preview) page(w http.ResponseWriter, r *http.Request, rest string) {
	m := p.a.Manifest
	var (
		body  []byte
		ctype string
		err   error
	)
	switch {
	case m.HasViewsPage() && rest == "":
		body, err = viewsPage(p.o.Elements, p.a, p.design.Icon)
		ctype = "text/html; charset=utf-8"
	case m.HasViewsPage() && !strings.HasPrefix(rest, viewsFolder):
		err = core.ErrNotFound
	default:
		name := rest
		if rest != "" && !strings.HasPrefix(rest, buildPrefix) {
			name = m.WebRoot() + rest
		}
		var rc io.ReadCloser
		var f core.File
		if rc, f, err = p.files.Open(r.Context(), previewID, 1, name, core.OpenOpts{}); err == nil {
			body, err = io.ReadAll(rc)
			ctype = f.MIME
			_ = rc.Close()
		}
	}
	switch {
	case errors.Is(err, core.ErrNotFound), errors.Is(err, fs.ErrNotExist), errors.Is(err, elements.ErrNotFound):
		p.base.notFound(w)
		return
	case err != nil:
		p.base.writeError(w, http.StatusInternalServerError, "internal", err.Error())
		return
	}
	if strings.HasPrefix(ctype, "text/html") && len(body) <= maxDesignPage {
		body = injectDesignHead(body, p.design, strings.Repeat("../", strings.Count(rest, "/")))
	}
	w.Header().Set("Content-Security-Policy", p.base.csp)
	w.Header().Set("Content-Type", ctype)
	_, _ = w.Write(body) // the browser went away
}

// look serves the files of the default look of a. A PNG icon is a blank one.
func (p *preview) look(w http.ResponseWriter, r *http.Request, file string) {
	var ctype string
	var body []byte
	switch file {
	case string(IconSVG):
		ctype, body = "image/svg+xml", []byte(p.design.IconSVG)
	case string(Icon32), string(IconApple), string(Icon192), string(Icon512), string(IconMaskable):
		ctype, body = "image/png", blankPNG()
	case webManifestFile:
		ctype, body = "application/manifest+json", DefaultDesignKit().WebManifest(p.design, p.a.Manifest.Title, appBase(p.a.Name))
	case designCSSFile:
		ctype, body = "text/css; charset=utf-8", DefaultDesignKit().CSS(p.design)
	default:
		p.base.notFound(w)
		return
	}
	w.Header().Set("Content-Type", ctype)
	_, _ = w.Write(body) // the browser went away
}

// bridge answers hello with a ready frame that has no capability. It refuses each call with status 200: a failed status is an error line of the browser, which is a fault of the page.
func (p *preview) bridge(w http.ResponseWriter, r *http.Request) {
	var call core.BridgeCall
	if err := json.NewDecoder(http.MaxBytesReader(w, r.Body, maxRecordsBody)).Decode(&call); err != nil {
		p.base.writeError(w, http.StatusBadRequest, "validation", err.Error())
		return
	}
	if call.Hello == nil {
		p.base.writeError(w, http.StatusOK, "not_allowed", "The check of the app gives no access.")
		return
	}
	w.Header().Set("Content-Type", "application/json")
	_ = json.NewEncoder(w).Encode(core.Ready{V: core.Protocol, Type: core.FrameReady, Capabilities: []core.Capability{},
		Artifact: core.ReadyArtifact{ID: previewID, Version: 1, Title: p.a.Manifest.Title, Type: string(core.KindApp)}}) // the browser went away
}

func (p *preview) proxy(w http.ResponseWriter, r *http.Request) {
	target := &url.URL{Scheme: "http", Host: net.JoinHostPort("127.0.0.1", strconv.Itoa(p.o.ServicePort))}
	(&httputil.ReverseProxy{Rewrite: func(pr *httputil.ProxyRequest) {
		pr.SetURL(target)
		pr.SetXForwarded()
		pr.Out.Header.Set("X-Forwarded-Prefix", appsPrefix+p.a.Name)
	}}).ServeHTTP(w, r)
}

func (s previewStore) Version(context.Context, string, int) (core.Version, error) {
	return core.Version{ArtifactID: previewID, N: 1, Kind: core.KindApp, Title: s.a.Manifest.Title, Entry: s.a.Manifest.Entry}, nil
}

func (s previewStore) OpenFile(_ context.Context, _ string, _ int, name string) (io.ReadCloser, core.File, error) {
	raw, err := fs.ReadFile(s.fsys, name)
	if err != nil {
		return nil, core.File{}, core.ErrNotFound
	}
	return io.NopCloser(bytes.NewReader(raw)), core.File{Path: name, MIME: core.FileMIME(name), SizeBytes: int64(len(raw))}, nil
}

func (s previewStore) LoadBuild(ctx context.Context, _ string, _ int) (core.Build, bool, error) {
	var imports core.ImportMap
	if s.lib != nil {
		raw, err := s.lib.ReadFile("react@1", "importmap.json")
		if err != nil {
			return core.Build{}, false, err
		}
		if err := json.Unmarshal(raw, &imports); err != nil {
			return core.Build{}, false, err
		}
	}
	files := map[string][]byte{}
	err := fs.WalkDir(s.fsys, ".", func(name string, d fs.DirEntry, err error) error {
		if err != nil || d.IsDir() || !core.IsBuildInput(name) {
			return err
		}
		files[name], err = fs.ReadFile(s.fsys, name)
		return err
	})
	if err != nil {
		return core.Build{}, false, err
	}
	b, err := core.NewJSXBuilder(imports).Build(ctx, files, s.a.Manifest.Entry)
	return b, err == nil, err
}

func (s previewStore) SaveBuild(context.Context, string, int, core.Build) error { return nil }

// previewRecords serves the records API of the app name on the file db, with no approval and no limit. done closes the file.
func previewRecords(name, db string, m Manifest) (http.Handler, func()) {
	pool := records.NewPool()
	r := NewRecords(nil, pool)
	r.fixed = &records.Target{Path: db, Spec: m.Records}
	h := http.HandlerFunc(func(w http.ResponseWriter, req *http.Request) {
		// The routes of the listener, for this one address.
		l := &Listener{addr: req.Host, opts: ListenerOptions{Records: r}, log: r.log}
		rest := strings.TrimPrefix(req.URL.Path, appsPrefix+name+"/")
		viewer := Viewer{Via: ViaLocal, Kind: ViewerPerson, Role: audience.RoleAdmin}
		if rest == liveRoute {
			l.serveLive(w, req, App{Name: name}, viewer)
			return
		}
		l.serveRecords(w, req, App{Name: name}, rest, viewer)
	})
	return h, func() {
		r.hub.CloseAll(core.CloseGone)
		pool.CloseAll()
	}
}

// checkData makes the records of a check in dir, and gives the file: a copy of the records of the app with the tables of m, or else sample records. The data folder of the app does not change. id is empty for a new app.
func checkData(ctx context.Context, id, name string, m Manifest, dir string) (string, error) {
	db := filepath.Join(dir, cmp.Or(path.Base(m.Data.Database), "app.db"))
	pool := records.NewPool()
	defer pool.CloseAll()
	if id != "" {
		err := records.Copy(ctx, m.recordsPath(id), db)
		if err == nil {
			_, err = records.NewMigrator(pool).Apply(ctx, db, m.Records, 0, "", true)
			return db, err
		}
		if !errors.Is(err, fs.ErrNotExist) {
			return "", err
		}
	}
	if err := records.Prepare(ctx, db, m.Records); err != nil {
		return "", err
	}
	return db, addSamples(ctx, db, name, m.Records)
}

// addSamples adds the sample records of spec to the file db.
func addSamples(ctx context.Context, db, name string, spec records.Spec) error {
	samples := sampleRecords(spec, sampleCount)
	pool := records.NewPool()
	defer pool.CloseAll()
	if err := addSampleFiles(ctx, pool, db, spec); err != nil {
		return err
	}
	store, target := records.NewStore(pool), records.Target{Path: db, Spec: spec, Reader: records.Reader{Admin: true}}
	done := map[string]bool{}
	var add func(typ records.Type) error
	add = func(typ records.Type) error {
		if done[typ.Name] {
			return nil
		}
		done[typ.Name] = true
		for _, f := range typ.Fields { // the records of a link come first
			if to, ok := spec.Type(f.To); ok && f.Type == records.FieldLink {
				if err := add(to); err != nil {
					return err
				}
			}
		}
		for i, fields := range samples[typ.Name] {
			w := core.RecordWrite{ID: sampleID(typ.Name, i), Fields: map[string]json.RawMessage{}}
			for k, v := range fields {
				raw, err := json.Marshal(v)
				if err != nil {
					return err
				}
				w.Fields[k] = raw
			}
			if _, err := store.Add(ctx, target, typ.Name, w); err != nil {
				// A rule of the app can refuse a sample. The page then shows fewer records.
				slog.DebugContext(ctx, "app sample record", "source", "apps", "name", name, "type", typ.Name, "err", err)
			}
		}
		return nil
	}
	for _, t := range spec.Types() {
		if err := add(t); err != nil {
			return err
		}
	}
	return nil
}

// addSampleFiles enters the file of each file and image field as sent, because the store takes no other path.
func addSampleFiles(ctx context.Context, pool *records.Pool, db string, spec records.Spec) error {
	h, err := pool.Open(ctx, db)
	if err != nil {
		return err
	}
	if _, err := h.ExecContext(ctx, records.FilesSchema); err != nil {
		return err
	}
	for _, t := range spec.Types() {
		for _, f := range t.Fields {
			if f.Type != records.FieldImage && f.Type != records.FieldFile {
				continue
			}
			if _, err := h.ExecContext(ctx, `INSERT OR IGNORE INTO _trebi_files (path,type,field,mime,size,sha256,"by",created_at) VALUES (?,?,?,'image/png',0,'','','')`,
				samplePath(t.Name, f.Name), t.Name, f.Name); err != nil {
				return err
			}
		}
	}
	return nil
}

// samplePath is the file of one file or image field of the sample records.
func samplePath(typ, field string) string { return sampleFiles + typ + "." + field + ".png" }

func sampleID(typ string, i int) string { return typ + "-" + strconv.Itoa(i+1) }

// sampleRecords gives at least n records of each type: long texts, large amounts, and each choice, so that a fault of the layout shows.
func sampleRecords(spec records.Spec, n int) map[string][]map[string]any {
	out := map[string][]map[string]any{}
	for _, t := range spec.Types() {
		count := n
		for _, f := range t.Fields {
			count = max(count, len(f.Options))
		}
		for i := range count {
			rec := map[string]any{}
			for _, f := range t.Fields {
				v := sampleValue(f, i)
				if f.Type == records.FieldImage || f.Type == records.FieldFile {
					v = samplePath(t.Name, f.Name)
				}
				if v != nil {
					rec[f.Name] = v
				}
			}
			out[t.Name] = append(out[t.Name], rec)
		}
	}
	return out
}

// sampleValue is the value of the field f of sample record i, or nil.
func sampleValue(f records.Field, i int) any {
	const long = "A very long sample text that shows how the page wraps a name with many words"
	short := func(s string) string {
		r := []rune(s)
		if f.MaxRunes > 0 && len(r) > f.MaxRunes {
			r = r[:f.MaxRunes]
		}
		return strings.TrimSpace(string(r))
	}
	// These types have one value for all records.
	fixed := map[records.FieldType]any{records.FieldMoney: 12345678, records.FieldDuration: "90h",
		records.FieldRepeat: "FREQ=MONTHLY;INTERVAL=6"}
	switch f.Type {
	case records.FieldText:
		return short(fmt.Sprintf("%d %s", i+1, long))
	case records.FieldLongText:
		return short(strings.Repeat(long+". ", 6))
	case records.FieldNumber:
		return sampleNumber(f)
	case records.FieldDate:
		return fmt.Sprintf("2026-12-%02d", i%28+1)
	case records.FieldDatetime:
		return fmt.Sprintf("2026-12-%02dT13:05:00Z", i%28+1)
	case records.FieldChoice:
		if len(f.Options) > 0 {
			return f.Options[i%len(f.Options)]
		}
	case records.FieldYesNo:
		return i%2 == 0
	case records.FieldLink:
		return sampleID(f.To, i%sampleCount)
	case records.FieldTags:
		if len(f.Options) > 0 {
			return []string{f.Options[i%len(f.Options)]}
		}
		return []string{"sample", "a longer sample tag"}
	}
	return fixed[f.Type]
}

// sampleNumber is a large number inside the limits of f.
func sampleNumber(f records.Field) float64 {
	v := 1234567.0
	if f.Max != nil {
		v = min(v, *f.Max)
	}
	if f.Min != nil {
		v = max(v, *f.Min)
	}
	return v
}

// blankImage answers with one clear pixel.
func blankImage(w http.ResponseWriter) {
	w.Header().Set("Content-Type", "image/png")
	_, _ = w.Write(blankPNG()) // the browser went away
}

// blankPNG is an image of one clear pixel.
func blankPNG() []byte {
	var b bytes.Buffer
	_ = png.Encode(&b, image.NewNRGBA(image.Rect(0, 0, 1, 1))) // a buffer does not fail
	return b.Bytes()
}
