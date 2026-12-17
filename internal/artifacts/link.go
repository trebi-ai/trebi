package artifacts

import (
	"bytes"
	"context"
	"crypto/hmac"
	"crypto/rand"
	"crypto/sha256"
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/url"
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"time"

	core "github.com/trebi-ai/trebi-artifacts"
)

var (
	// ErrBadCap is a content link that is malformed or has a wrong signature.
	ErrBadCap = errors.New("content link is not valid")
	// ErrCapExpired is a content link that is past its expiry.
	ErrCapExpired = errors.New("content link has expired")
)

// DefaultLinkTTL is how long a content link works.
const DefaultLinkTTL = 12 * time.Hour

const linkKeyBytes = 32

// cdnHosts are the script, style and font hosts that a page may use.
const cdnHosts = "https://cdnjs.cloudflare.com https://cdn.jsdelivr.net https://unpkg.com https://cdn.tailwindcss.com https://fonts.googleapis.com https://fonts.gstatic.com https://code.jquery.com https://cdn.plot.ly"

// Cap is what a content link signs: one version of one artifact, for one
// viewer, until Expires.
type Cap struct {
	ArtifactID string
	N          int
	Viewer     string
	Expires    time.Time
}

type capWire struct {
	A string `json:"a"`
	N int    `json:"n"`
	V string `json:"v,omitempty"`
	X int64  `json:"x"`
}

// Linker signs and checks content links.
type Linker struct {
	key []byte
	now func() time.Time
}

func NewLinker(key []byte) *Linker {
	return &Linker{key: key, now: func() time.Time { return time.Now().UTC() }}
}

// Mint returns the token of c: base64url(json) "." base64url(HMAC-SHA256).
func (l *Linker) Mint(c Cap) string {
	raw, _ := json.Marshal(capWire{A: c.ArtifactID, N: c.N, V: c.Viewer, X: c.Expires.Unix()}) // plain struct
	enc := base64.RawURLEncoding
	return enc.EncodeToString(raw) + "." + enc.EncodeToString(l.sign(raw))
}

// Verify checks the signature and the expiry of token.
func (l *Linker) Verify(token string) (Cap, error) {
	body, sig, ok := strings.Cut(token, ".")
	if !ok {
		return Cap{}, ErrBadCap
	}
	enc := base64.RawURLEncoding
	raw, err := enc.DecodeString(body)
	if err != nil {
		return Cap{}, ErrBadCap
	}
	want, err := enc.DecodeString(sig)
	if err != nil || !hmac.Equal(want, l.sign(raw)) {
		return Cap{}, ErrBadCap
	}
	var w capWire
	if err := json.Unmarshal(raw, &w); err != nil || w.A == "" || w.N < 1 {
		return Cap{}, ErrBadCap
	}
	c := Cap{ArtifactID: w.A, N: w.N, Viewer: w.V, Expires: time.Unix(w.X, 0).UTC()}
	if !l.now().Before(c.Expires) {
		return Cap{}, ErrCapExpired
	}
	return c, nil
}

func (l *Linker) sign(payload []byte) []byte {
	m := hmac.New(sha256.New, l.key)
	m.Write(payload)
	return m.Sum(nil)
}

// LoadLinkKey reads the signing key at path. It creates the file with 32
// random bytes and mode 0600 when it is missing.
func LoadLinkKey(path string) ([]byte, error) {
	if key, err := readLinkKey(path); !errors.Is(err, os.ErrNotExist) {
		return key, err
	}
	if err := os.MkdirAll(filepath.Dir(path), 0o700); err != nil {
		return nil, fmt.Errorf("make link key folder: %w", err)
	}
	key := make([]byte, linkKeyBytes)
	if _, err := rand.Read(key); err != nil {
		return nil, fmt.Errorf("make link key: %w", err)
	}
	tmp, err := os.CreateTemp(filepath.Dir(path), ".link.key.*")
	if err != nil {
		return nil, fmt.Errorf("write link key: %w", err)
	}
	defer os.Remove(tmp.Name()) //nolint:errcheck // the temp file may be gone
	if _, err := tmp.Write(key); err != nil {
		tmp.Close()
		return nil, fmt.Errorf("write link key: %w", err)
	}
	if err := tmp.Close(); err != nil {
		return nil, fmt.Errorf("write link key: %w", err)
	}
	// Link fails when another process made the file first. Then read its key.
	if err := os.Link(tmp.Name(), path); err != nil {
		if errors.Is(err, os.ErrExist) {
			return readLinkKey(path)
		}
		return nil, fmt.Errorf("write link key: %w", err)
	}
	return key, nil
}

// Link is a content link that a viewer opens. URL is a path on the daemon.
type Link struct {
	URL       string    `json:"url"`
	Entry     string    `json:"entry"`
	ExpiresAt time.Time `json:"expires_at"`
}

// WithLinker sets the signer of content links.
func (s *Service) WithLinker(l *Linker) *Service {
	s.linker = l
	return s
}

// Link makes a content link to version n of id. n 0 is the newest version.
// A zero ttl is DefaultLinkTTL. The URL ends with the entry file when it is
// in a folder, so the relative paths of the page resolve.
func (s *Service) Link(ctx context.Context, id string, n int, viewer string, ttl time.Duration) (Link, error) {
	if s.linker == nil {
		return Link{}, errors.New("content links are not set up")
	}
	n, err := s.versionN(ctx, id, n)
	if err != nil {
		return Link{}, err
	}
	v, err := s.Version(ctx, id, n)
	if err != nil {
		return Link{}, err
	}
	if ttl <= 0 {
		ttl = DefaultLinkTTL
	}
	exp := s.linker.now().Add(ttl).Truncate(time.Second)
	u := "/a/" + s.linker.Mint(Cap{ArtifactID: id, N: n, Viewer: viewer, Expires: exp}) + "/"
	page, err := s.isPage(ctx, id, v)
	if err != nil {
		return Link{}, err
	}
	kind, err := s.kindOf(ctx, id)
	if err != nil {
		return Link{}, err
	}
	// The shell page of a React page and the viewer of a doc or a canvas are at the root.
	if _, viewer := viewers[kind]; strings.Contains(v.Entry, "/") && !page && !viewer {
		segs := strings.Split(v.Entry, "/")
		for i, seg := range segs {
			segs[i] = url.PathEscape(seg)
		}
		u += strings.Join(segs, "/")
	}
	return Link{URL: u, Entry: v.Entry, ExpiresAt: exp}, nil
}

// OpenOpts are the serve-time options of a content link.
type OpenOpts struct {
	// Theme sets the theme of a plain HTML page: "light" or "dark".
	Theme string
}

// OpenLink returns one file of the version that token names. An empty path
// is the entry file. A plain HTML page gets the theme of o.
func (s *Service) OpenLink(ctx context.Context, token, path string, o OpenOpts) (io.ReadCloser, File, Cap, error) {
	if s.linker == nil {
		return nil, File{}, Cap{}, ErrBadCap
	}
	c, err := s.linker.Verify(token)
	if err != nil {
		return nil, File{}, Cap{}, err
	}
	v, err := s.Version(ctx, c.ArtifactID, c.N)
	if err != nil {
		return nil, File{}, Cap{}, err
	}
	if rc, f, ok, err := s.openPage(ctx, v, path); ok || err != nil {
		return rc, f, c, err
	}
	if rc, f, ok, err := s.openViewer(ctx, v, path); ok || err != nil {
		return rc, f, c, err
	}
	if rc, f, ok, err := s.openBoard(ctx, v, path); ok || err != nil {
		return rc, f, c, err
	}
	if path == "" {
		path = v.Entry
	}
	rc, f, err := s.OpenFile(ctx, c.ArtifactID, c.N, path)
	if err != nil {
		return nil, File{}, Cap{}, err
	}
	if o.Theme != "" && strings.HasPrefix(f.MIME, "text/html") && f.SizeBytes <= maxBoardPage {
		body, err := io.ReadAll(io.LimitReader(rc, maxBoardPage+1))
		rc.Close()
		if err != nil {
			return nil, File{}, Cap{}, err
		}
		if len(body) > maxBoardPage {
			return io.NopCloser(bytes.NewReader(body)), f, c, nil
		}
		if themed, ok := themeHTML(body, o.Theme); ok {
			body = themed
			sum := sha256.Sum256(body)
			f.SHA256, f.SizeBytes = hex.EncodeToString(sum[:]), int64(len(body))
		}
		return io.NopCloser(bytes.NewReader(body)), f, c, nil
	}
	return rc, f, c, nil
}

// trebiScriptSrc matches a script tag whose src ends in trebi.js. That
// script sets the theme itself.
var trebiScriptSrc = regexp.MustCompile(`(?i)<script\b[^>]*\bsrc\s*=\s*["']?([^\s"'>]*trebi\.js)["']?`)

// themeHTML adds data-theme to the <html> tag of a plain page. It reports
// false when the page has no <html> tag, names a theme already, or loads
// trebi.js.
func themeHTML(body []byte, theme string) ([]byte, bool) {
	lower := bytes.ToLower(body)
	i := bytes.Index(lower, []byte("<html"))
	if i < 0 {
		return nil, false
	}
	j := bytes.IndexByte(lower[i:], '>')
	if j < 0 {
		return nil, false
	}
	if bytes.Contains(lower[i:i+j], []byte("data-theme")) || trebiScriptSrc.Match(body) {
		return nil, false
	}
	out := make([]byte, 0, len(body)+len(theme)+16)
	out = append(out, body[:i+len("<html")]...)
	out = append(out, ` data-theme="`...)
	out = append(out, theme...)
	out = append(out, '"')
	out = append(out, body[i+len("<html"):]...)
	return out, true
}

// isPage reports whether version v is a React page that Trebi builds.
func (s *Service) isPage(ctx context.Context, id string, v Version) (bool, error) {
	if s.jsx == nil || !core.IsJSXEntry(v.Entry) {
		return false, nil
	}
	kind, err := s.kindOf(ctx, id)
	return kind == KindApp, err
}

func (s *Service) kindOf(ctx context.Context, id string) (Kind, error) {
	var kind string
	err := s.st.DB().QueryRowContext(ctx, `SELECT kind FROM artifacts WHERE id=?`, id).Scan(&kind)
	return Kind(kind), err
}

// viewerPage is the page of trebi-elements that opens a kind, and the path
// at which the viewer reads the entry.
type viewerPage struct {
	page, entry string
	share       Kind // the type of a share of the kind
	frames      bool // the page shows the files of its link in frames
	popups      bool // a link of the page opens a new tab
}

// A Markdown file opens in the doc viewer, and its share shows as a doc.
//
//nolint:gochecknoglobals // static table, never mutated
var viewers = map[Kind]viewerPage{
	KindDoc:      {page: "doc.html", entry: DocEntry, share: KindDoc, popups: true},
	KindMarkdown: {page: "doc.html", entry: DocEntry, share: KindDoc, popups: true},
	KindCanvas:   {page: "canvas.html", entry: CanvasEntry, share: KindCanvas, frames: true},
}

// defaultViewerMajor is the elements build whose viewer page opens a doc or
// a canvas when the manifest names no major.
const defaultViewerMajor = "1"

// openViewer serves the viewer page of a doc, a Markdown file, or a canvas at the root of its
// link. The viewer reads the entry at a fixed name (doc.md, canvas.json), so
// that name gives the entry when the entry has another path. It reports ok
// false when v has no viewer or p names a bundle file.
func (s *Service) openViewer(ctx context.Context, v Version, p string) (rc io.ReadCloser, f File, ok bool, err error) {
	if p != "" && p != DocEntry && p != CanvasEntry {
		return nil, File{}, false, nil
	}
	kind, err := s.kindOf(ctx, v.ArtifactID)
	if err != nil {
		return nil, File{}, false, err
	}
	vp, ok := viewers[kind]
	if !ok || (p != "" && p != vp.entry) {
		return nil, File{}, false, nil
	}
	if p == vp.entry {
		if v.Entry == vp.entry {
			return nil, File{}, false, nil
		}
		rc, f, err = s.OpenFile(ctx, v.ArtifactID, v.N, v.Entry)
		return rc, f, true, err
	}
	major := viewerMajor(v)
	var body []byte
	if s.majors != nil {
		body, err = s.majors.ReadFile("elements@"+major, vp.page)
	} else {
		err = ErrNotFound
	}
	if err != nil {
		return nil, File{}, true, fmt.Errorf("%w: the viewer of elements %s", ErrNotFound, major)
	}
	if vp.share == KindDoc {
		if body, err = s.docViewer(ctx, v, body, major); err != nil {
			return nil, File{}, true, err
		}
	}
	sum := sha256.Sum256(body)
	f = File{Path: vp.page, MIME: "text/html; charset=utf-8", SHA256: hex.EncodeToString(sum[:]), SizeBytes: int64(len(body)), Frames: vp.frames, Popups: vp.popups}
	return io.NopCloser(bytes.NewReader(body)), f, true, nil
}

// docViewer gives the doc viewer page of v: the rendered text of the doc in
// place of the marker, and the report theme and the preload tags of the
// build in the head. An older build with no preload graph gets no preload
// tags.
func (s *Service) docViewer(ctx context.Context, v Version, page []byte, major string) ([]byte, error) {
	rc, _, err := s.OpenFile(ctx, v.ArtifactID, v.N, v.Entry)
	if err != nil {
		return nil, err
	}
	src, err := io.ReadAll(io.LimitReader(rc, maxDocPreview+1))
	rc.Close()
	if err != nil {
		return nil, err
	}
	var blocks []Block
	var preview []byte
	if len(src) <= maxDocPreview {
		var errs []FieldError
		if blocks, errs = ParseDoc(src); len(errs) == 0 {
			preview = docPreview(src)
		}
	}
	var head []string
	if g, ok := s.majors.Preload("elements@" + major); ok {
		var names []string
		if sets, err := s.Datasets(ctx, v.ArtifactID); err == nil { // the preload of a dataset is an extra
			for _, d := range sets {
				names = append(names, d.Name)
			}
		}
		head = docPreloads(blocks, g, major, names)
	}
	if v.Manifest != nil && v.Manifest.Report != nil {
		if tag := themeTag(v.Manifest.Report.Theme); tag != "" {
			head = append([]string{tag}, head...)
		}
	}
	return docViewerPage(page, preview, head), nil
}

// maxBoardPage is the largest board page that gets the board script. A
// larger page is served as stored.
const maxBoardPage = 4 << 20

// openBoard serves an HTML file of a canvas with the board script of
// trebi-elements. It reports ok false for another kind, another file type,
// or a larger file.
func (s *Service) openBoard(ctx context.Context, v Version, p string) (rc io.ReadCloser, f File, ok bool, err error) {
	if p == "" {
		return nil, File{}, false, nil
	}
	kind, err := s.kindOf(ctx, v.ArtifactID)
	if err != nil || kind != KindCanvas {
		return nil, File{}, false, err
	}
	rc, f, err = s.OpenFile(ctx, v.ArtifactID, v.N, p)
	if err != nil {
		return nil, File{}, false, err
	}
	defer rc.Close()
	if !strings.HasPrefix(f.MIME, "text/html") || f.SizeBytes > maxBoardPage {
		return nil, File{}, false, nil
	}
	raw, err := io.ReadAll(rc)
	if err != nil {
		return nil, File{}, false, err
	}
	body := boardPage(raw, viewerMajor(v))
	sum := sha256.Sum256(body)
	f.SHA256, f.SizeBytes = hex.EncodeToString(sum[:]), int64(len(body))
	return io.NopCloser(bytes.NewReader(body)), f, true, nil
}

// openPage serves the shell page and the build files of a React page. It
// reports ok false when v is not a React page or p names a bundle file.
func (s *Service) openPage(ctx context.Context, v Version, p string) (rc io.ReadCloser, f File, ok bool, err error) {
	if p != "" && !strings.HasPrefix(p, buildFolder) {
		return nil, File{}, false, nil
	}
	if ok, err = s.isPage(ctx, v.ArtifactID, v); !ok || err != nil {
		return nil, File{}, false, err
	}
	build, err := s.pageBuild(ctx, v)
	if err != nil {
		return nil, File{}, true, err
	}
	var body []byte
	switch p {
	case "":
		a, err := s.Get(ctx, v.ArtifactID)
		if err != nil {
			return nil, File{}, true, err
		}
		body = s.jsx.Page(a.Title, build)
		f = File{Path: v.Entry, MIME: "text/html; charset=utf-8"}
	case buildJS:
		body, f = build.JS, File{Path: p, MIME: "text/javascript"}
	case buildCSS:
		body, f = build.CSS, File{Path: p, MIME: "text/css"}
	}
	if len(body) == 0 {
		return nil, File{}, true, fmt.Errorf("%w: file %s is not in version %d", ErrNotFound, p, v.N)
	}
	sum := sha256.Sum256(body)
	f.SHA256, f.SizeBytes = hex.EncodeToString(sum[:]), int64(len(body))
	return io.NopCloser(bytes.NewReader(body)), f, true, nil
}

// pageBuild reads the build of version v. A version saved before the build
// existed is built on its first read and stored.
func (s *Service) pageBuild(ctx context.Context, v Version) (Build, error) {
	var sha string
	if err := s.st.DB().QueryRowContext(ctx, `SELECT build_sha256 FROM artifact_versions WHERE artifact_id=? AND n=?`,
		v.ArtifactID, v.N).Scan(&sha); err != nil {
		return Build{}, err
	}
	if sha == "" {
		list, err := s.Files(ctx, v.ArtifactID, v.N)
		if err != nil {
			return Build{}, err
		}
		files, err := s.sources(list)
		if err != nil {
			return Build{}, err
		}
		if sha, err = s.storeBuild(ctx, files, v.Entry); err != nil {
			return Build{}, err
		}
		if _, err := s.st.DB().ExecContext(ctx, `UPDATE artifact_versions SET build_sha256=? WHERE artifact_id=? AND n=?`,
			sha, v.ArtifactID, v.N); err != nil {
			return Build{}, err
		}
	}
	raw, err := s.readBlob(sha)
	if err != nil {
		return Build{}, err
	}
	var b Build
	return b, json.Unmarshal(raw, &b)
}

// ContentCSP is the policy of a content response. base is
// scheme://host/a/<cap>/, the folder of the page. The runtime folder
// <origin>/_t/ is allowed from the start. An empty base gives a page no
// files of its own: the /v1 routes use it. frames lets the page show the
// files of base in frames: the canvas viewer uses it. A frame keeps the
// sandbox of the page. popups lets a link of the page open a new tab with no
// sandbox: the doc viewer uses it.
func ContentCSP(base string, frames, popups bool) string {
	var runtime string
	if u, err := url.Parse(base); err == nil && u.Host != "" {
		runtime = u.Scheme + "://" + u.Host + "/_t/"
	}
	src := func(first string, rest ...string) string {
		out := []string{first}
		for _, r := range rest {
			if r != "" {
				out = append(out, r)
			}
		}
		return strings.Join(out, " ")
	}
	connect := src(base, runtime)
	if connect == "" {
		connect = "'none'"
	}
	frameSrc := "'none'"
	if frames && base != "" {
		frameSrc = base
	}
	sandbox := "sandbox allow-scripts"
	if popups {
		sandbox += " allow-popups allow-popups-to-escape-sandbox"
	}
	return strings.Join([]string{
		sandbox,
		"default-src 'none'",
		"script-src " + src("'unsafe-inline' 'unsafe-eval' 'wasm-unsafe-eval'", base, runtime, cdnHosts),
		"style-src " + src("'unsafe-inline'", base, runtime, cdnHosts),
		"font-src " + src("data:", base, runtime, cdnHosts),
		"img-src " + src("data: blob:", base),
		"media-src " + src("data: blob:", base),
		"worker-src " + src("blob:", base, runtime),
		"connect-src " + connect,
		"form-action 'none'",
		"base-uri 'none'",
		"frame-src " + frameSrc,
	}, "; ")
}

// shareType is the type that the cloud shows a share of k as.
func shareType(k Kind) string {
	if vp, ok := viewers[k]; ok {
		return string(vp.share)
	}
	return string(k)
}

func readLinkKey(path string) ([]byte, error) {
	key, err := os.ReadFile(path)
	if err != nil {
		return nil, err
	}
	if len(key) != linkKeyBytes {
		return nil, fmt.Errorf("link key %s must be %d bytes", path, linkKeyBytes)
	}
	return key, nil
}

// viewerMajor is the elements major of the viewer page of v.
func viewerMajor(v Version) string {
	if v.Manifest != nil && v.Manifest.Elements != "" {
		return v.Manifest.Elements
	}
	return defaultViewerMajor
}
