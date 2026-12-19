package artifacts

import (
	"context"
	"errors"
	"io"
	"net/http"
	"time"

	core "github.com/trebi-ai/trebi-artifacts"
)

var (
	// ErrBadCap is a content link that is malformed or has a wrong signature.
	ErrBadCap = core.ErrBadCap
	// ErrCapExpired is a content link that is past its expiry.
	ErrCapExpired = core.ErrCapExpired
)

type (
	// Cap is what a content link signs: one version of one artifact, for one
	// viewer, until Expires.
	Cap = core.Cap
	// Link is a content link that a viewer opens. URL is a path on the daemon.
	Link = core.Link
	// OpenOpts are the serve-time options of a content link.
	OpenOpts = core.OpenOpts
	// HostPageOptions are the options of the host page of a content link.
	HostPageOptions = core.HostPageOptions
)

// LoadLinkKey reads the signing key at path. It creates the file with 32
// random bytes and mode 0600 when it is missing.
func LoadLinkKey(path string) ([]byte, error) {
	return core.LoadLinkKey(path)
}

// WithHost sets the page host of the service: the content links, the
// runtime, and the bridge routes. key signs the links; it must be 32 bytes.
func (s *Service) WithHost(key []byte) (*Service, error) {
	h, err := core.NewHost(hostStore{s}, key, core.HostOptions{Builds: hostStore{s}})
	if err != nil {
		return nil, err
	}
	s.host, s.linkKey = h, key
	s.linker = core.NewLinker(key)
	if s.majors != nil {
		s.host.SetElements(s.majors)
	}
	return s, nil
}

// Link makes a content link to version n of id. n 0 is the newest version.
// A zero ttl is the default. The URL ends with the entry file when it is in
// a folder, so the relative paths of the page resolve.
func (s *Service) Link(ctx context.Context, id string, n int, viewer string, ttl time.Duration) (Link, error) {
	if s.host == nil {
		return Link{}, errors.New("content links are not set up")
	}
	return s.host.Link(ctx, id, n, viewer, ttl)
}

// OpenLink returns one file of the version that token names. An empty path
// is the entry file. A plain HTML page gets the theme of o.
func (s *Service) OpenLink(ctx context.Context, token, path string, o OpenOpts) (io.ReadCloser, File, Cap, error) {
	if s.host == nil {
		return nil, File{}, Cap{}, ErrBadCap
	}
	return s.host.OpenLink(ctx, token, path, o)
}

// OpenAppFile returns one file of version n of id with no content link. An
// empty path is the entry file. A React entry gives its built shell, and any
// other path gives a bundle file.
func (s *Service) OpenAppFile(ctx context.Context, id string, n int, p string) (io.ReadCloser, File, error) {
	if s.host == nil {
		return nil, File{}, ErrBadCap
	}
	return s.host.Open(ctx, id, n, p, OpenOpts{})
}

// ServeContent serves one file of the content link token. It writes the
// isolation headers first and no body on an error; the caller maps the error.
func (s *Service) ServeContent(w http.ResponseWriter, r *http.Request, token, path string) error {
	if s.host == nil {
		return ErrBadCap
	}
	return s.host.ServeContent(w, r, token, path)
}

// ServeHost serves the host page of the content link token. It writes the
// host CSP and its headers first and no body on an error; the caller maps the
// error.
func (s *Service) ServeHost(w http.ResponseWriter, r *http.Request, token string, o HostPageOptions) error {
	if s.host == nil {
		return ErrBadCap
	}
	return s.host.ServeHost(w, r, token, o)
}

// defaultViewerMajor is the elements build whose viewer page opens a doc or
// a canvas when the manifest names no major.
const defaultViewerMajor = "1"

// viewerMajor is the elements major of the viewer page of v.
func viewerMajor(v Version) string {
	if v.Manifest != nil && v.Manifest.Elements != "" {
		return v.Manifest.Elements
	}
	return defaultViewerMajor
}

// viewerKind reports whether a kind opens in a viewer page of the elements.
func viewerKind(k Kind) bool {
	return k == KindDoc || k == KindMarkdown || k == KindCanvas
}

// shareType is the type that the cloud shows a share of k as.
func shareType(k Kind) string {
	switch k {
	case KindDoc, KindMarkdown:
		return string(KindDoc)
	case KindCanvas:
		return string(KindCanvas)
	}
	return string(k)
}
