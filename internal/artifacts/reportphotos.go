package artifacts

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/netip"
	"net/url"
	"slices"
	"sync"
	"syscall"
	"time"

	core "github.com/trebi-ai/trebi-artifacts"
)

// Limits of the card photos that a report fill downloads.
const (
	maxPhotos         = 30
	maxPhotoBytes     = 2 << 20
	photoTimeout      = 10 * time.Second
	photoParallel     = 4
	maxPhotoRedirects = 5
	// photoPrefix is the path of a downloaded photo: assets/img-<sha12>.<ext>.
	photoPrefix = AssetFolder + "img-"
)

// photoTypes maps each photo type that a fill keeps to its extension.
//
//nolint:gochecknoglobals // static table, never mutated
var photoTypes = map[string]string{"image/png": ".png", "image/jpeg": ".jpg", "image/gif": ".gif", "image/webp": ".webp"}

var errPrivateHost = errors.New("the photo host is not a public address")

// newPhotoClient is the HTTP client of the photo downloads. It dials only
// public addresses, after the DNS lookup and on each redirect, and follows
// only https redirects.
func newPhotoClient() *http.Client {
	d := &net.Dialer{Timeout: photoTimeout, Control: func(_, address string, _ syscall.RawConn) error {
		host, _, err := net.SplitHostPort(address)
		if err != nil {
			return err
		}
		ip, err := netip.ParseAddr(host)
		if err != nil || !publicAddr(ip) {
			return errPrivateHost
		}
		return nil
	}}
	tr := &http.Transport{DialContext: d.DialContext, TLSHandshakeTimeout: photoTimeout, MaxResponseHeaderBytes: 64 << 10}
	return &http.Client{Transport: tr, CheckRedirect: func(req *http.Request, via []*http.Request) error {
		if len(via) >= maxPhotoRedirects {
			return errors.New("too many redirects")
		}
		if req.URL.Scheme != "https" {
			return errors.New("a photo redirect must stay on https")
		}
		return nil
	}}
}

// cgnat is the shared address space of RFC 6598.
var cgnat = netip.MustParsePrefix("100.64.0.0/10") //nolint:gochecknoglobals // constant prefix

// publicAddr reports whether ip is a public unicast address.
func publicAddr(ip netip.Addr) bool {
	ip = ip.Unmap()
	return ip.IsGlobalUnicast() && !ip.IsPrivate() && !ip.IsLoopback() && !ip.IsLinkLocalUnicast() && !cgnat.Contains(ip)
}

// WithPhotoClient sets the HTTP client of the photo downloads. Tests use it.
func (s *Service) WithPhotoClient(c *http.Client) *Service {
	s.photos = c
	return s
}

// reportPhotos downloads the https photos of the cards that a save of a
// report makes. It reads the store outside the save transaction, so the
// downloads do not hold the store; build fills the template again. A save
// that is not a report, or that fails, downloads nothing.
func (s *Service) reportPhotos(ctx context.Context, o PutOpts, in []staged) map[string]staged {
	db := s.st.DB()
	cur, err := s.current(ctx, db, o)
	if err != nil {
		return nil
	}
	var h *head
	if cur != nil {
		if h, err = s.latestHead(ctx, db, cur); err != nil {
			return nil
		}
	}
	touches := h.report() != nil
	for _, st := range in {
		touches = touches || st.path == ManifestPath
	}
	if !touches {
		return nil
	}
	set, _, err := s.mergeFiles(ctx, db, cur, h, o, in)
	if err != nil {
		return nil
	}
	m, _, err := s.setManifest(set)
	if err != nil || m == nil || m.Report == nil {
		return nil
	}
	b, err := core.LoadReport(s.fileSet(set), *m.Report)
	if err != nil {
		return nil
	}
	data, err := s.reportFile(set, m.Report.Data)
	if err != nil {
		return nil
	}
	out, err := renderReportData(b, data)
	if err != nil || out.NoData {
		return nil
	}
	return s.fetchPhotos(ctx, photoURLs(out))
}

// photoURLs lists the photo addresses of the cards, each one time, at most
// maxPhotos.
func photoURLs(o ReportOutput) []string {
	var urls []string
	blocks, _ := ParseDoc(o.Markdown)
	for _, blk := range blocks {
		if blk.Element != cardElement {
			continue
		}
		if _, src, ok := cardImage(blk.Body); ok && !slices.Contains(urls, src) && len(urls) < maxPhotos {
			urls = append(urls, src)
		}
	}
	return urls
}

// fetchPhotos downloads urls, photoParallel at a time, and stores each photo
// as a blob. A photo that fails stays out of the result.
func (s *Service) fetchPhotos(ctx context.Context, urls []string) map[string]staged {
	if len(urls) == 0 {
		return nil
	}
	got := make([]*staged, len(urls))
	sem := make(chan struct{}, photoParallel)
	var wg sync.WaitGroup
	for i, u := range urls {
		wg.Add(1)
		go func() { // stops when the download returns; wg.Wait below
			defer wg.Done()
			sem <- struct{}{}
			defer func() { <-sem }()
			st, err := s.fetchPhoto(ctx, u)
			if err != nil {
				s.log.WarnContext(ctx, "report photo", "url", u, "err", err)
				return
			}
			got[i] = &st
		}()
	}
	wg.Wait()
	out := map[string]staged{}
	for i, st := range got {
		if st != nil {
			out[urls[i]] = *st
		}
	}
	return out
}

// fetchPhoto downloads one photo and stores it as a blob.
func (s *Service) fetchPhoto(ctx context.Context, raw string) (staged, error) {
	u, err := url.Parse(raw)
	if err != nil || u.Scheme != "https" || u.Host == "" {
		return staged{}, fmt.Errorf("%q is not an https address", raw)
	}
	ctx, cancel := context.WithTimeout(ctx, photoTimeout)
	defer cancel()
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, u.String(), nil)
	if err != nil {
		return staged{}, err
	}
	req.Header.Set("Accept", "image/png, image/jpeg, image/webp, image/gif")
	resp, err := s.photos.Do(req)
	if err != nil {
		return staged{}, err
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		return staged{}, fmt.Errorf("status %d", resp.StatusCode)
	}
	data, err := io.ReadAll(io.LimitReader(resp.Body, maxPhotoBytes+1))
	if err != nil {
		return staged{}, err
	}
	if len(data) > maxPhotoBytes {
		return staged{}, fmt.Errorf("the photo is larger than %d bytes", maxPhotoBytes)
	}
	ext, ok := photoTypes[http.DetectContentType(data)]
	if !ok {
		return staged{}, errors.New("the photo is not png, jpeg, webp, or gif")
	}
	sum := sha256.Sum256(data)
	return s.putBlob(photoPrefix+hex.EncodeToString(sum[:6])+ext, data)
}
