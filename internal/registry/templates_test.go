package registry

import (
	"context"
	"crypto/ed25519"
	"crypto/sha256"
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"sync"
	"testing"

	"github.com/trebi-ai/trebi/internal/config"
)

// templateServer serves a signed template index, a bundle, and a signed
// connector index at the template path when raw is set.
type templateServer struct {
	mu     sync.Mutex
	key    ed25519.PrivateKey
	idx    TemplateIndex
	raw    []byte // served in place of the index
	bundle []byte
	tamper bool
	down   bool
	hits   int
}

func (c *templateServer) body(t *testing.T) []byte {
	c.mu.Lock()
	defer c.mu.Unlock()
	if c.raw != nil {
		return c.raw
	}
	b, err := json.Marshal(c.idx)
	if err != nil {
		t.Fatal(err)
	}
	return b
}

func (c *templateServer) handler(t *testing.T) http.Handler {
	mux := http.NewServeMux()
	mux.HandleFunc("/v1/templates/index.json", func(w http.ResponseWriter, _ *http.Request) {
		b := c.body(t)
		c.mu.Lock()
		c.hits++
		if c.tamper {
			b = append(b, ' ')
		}
		c.mu.Unlock()
		_, _ = w.Write(b)
	})
	mux.HandleFunc("/v1/templates/index.json.sig", func(w http.ResponseWriter, _ *http.Request) {
		_, _ = w.Write([]byte(base64.StdEncoding.EncodeToString(ed25519.Sign(c.key, c.body(t)))))
	})
	mux.HandleFunc("/v1/templates/snapshots/demo/1.0.0.tar.gz", func(w http.ResponseWriter, _ *http.Request) {
		_, _ = w.Write(c.bundle)
	})
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		c.mu.Lock()
		down := c.down
		c.mu.Unlock()
		if down {
			http.Error(w, "down", http.StatusServiceUnavailable)
			return
		}
		mux.ServeHTTP(w, r)
	})
}

func (s *Service) ageTemplates() {
	s.mu.Lock()
	defer s.mu.Unlock()
	for k, v := range s.tindex {
		v.at = v.at.Add(-2 * catalogTTL)
		s.tindex[k] = v
	}
}

func TestTemplateIndexVerify(t *testing.T) {
	ctx := context.Background()
	svc, ts := newTemplateService(t)
	idx, stale, err := svc.TemplateIndex(ctx)
	if err != nil || stale || len(idx.Entries) != 1 {
		t.Fatalf("index: %+v %v %v", idx, stale, err)
	}
	e := idx.Entries[0]
	if e.Tags == nil || e.Connectors == nil || e.Inputs == nil || e.Jobs == nil {
		t.Fatalf("nil lists: %+v", e)
	}
	if _, _, err := svc.TemplateIndex(ctx); err != nil || ts.hits != 1 {
		t.Fatalf("cache: hits %d %v", ts.hits, err)
	}
	// A bad signature serves the last good index and reports the problem.
	svc.ageTemplates()
	ts.mu.Lock()
	ts.tamper = true
	ts.mu.Unlock()
	idx, stale, err = svc.TemplateIndex(ctx)
	if err != nil || !stale || len(idx.Entries) != 1 {
		t.Fatalf("stale: %+v %v %v", idx, stale, err)
	}
	if p := svc.CatalogProblems(); !errors.Is(p["trebi/templates"], ErrBadSignature) || p["trebi"] != nil {
		t.Fatalf("problems: %v", p)
	}
	// A later good fetch clears the problem. A failed fetch serves the cache.
	ts.mu.Lock()
	ts.tamper, ts.down = false, true
	ts.mu.Unlock()
	svc.ageTemplates()
	if _, stale, err = svc.TemplateIndex(ctx); err != nil || !stale {
		t.Fatalf("down: %v %v", stale, err)
	}
	ts.mu.Lock()
	ts.down = false
	ts.mu.Unlock()
	svc.ageTemplates()
	if _, stale, err = svc.TemplateIndex(ctx); err != nil || stale || len(svc.CatalogProblems()) != 0 {
		t.Fatalf("good again: %v %v %v", stale, err, svc.CatalogProblems())
	}
}

func TestTemplateIndexRefusesUnsigned(t *testing.T) {
	svc, ts := newTemplateService(t)
	ts.tamper = true
	if _, _, err := svc.TemplateIndex(context.Background()); !errors.Is(err, ErrBadSignature) {
		t.Fatalf("err = %v", err)
	}
}

func TestTemplateIndexFormat(t *testing.T) {
	svc, ts := newTemplateService(t)
	connector, err := json.Marshal(Index{GeneratedAt: "2026-12-01T00:00:00Z", Entries: []IndexEntry{{Name: "demo", Latest: "1.0.0"}}})
	if err != nil {
		t.Fatal(err)
	}
	ts.raw = connector
	if _, _, err := svc.TemplateIndex(context.Background()); !errors.Is(err, ErrInvalidEntry) {
		t.Fatalf("a connector index at the template path: %v", err)
	}
}

func TestVerifyCatalogWith(t *testing.T) {
	pub, key, err := ed25519.GenerateKey(nil)
	if err != nil {
		t.Fatal(err)
	}
	data := []byte("index")
	sig := []byte(base64.StdEncoding.EncodeToString(ed25519.Sign(key, data)))
	if !VerifyCatalogWith([]ed25519.PublicKey{pub}, data, sig) {
		t.Fatal("the test key must verify its signature")
	}
	if VerifyCatalog(data, sig) || VerifyCatalogWith(nil, data, sig) {
		t.Fatal("the embedded key must not verify a test signature")
	}
	if VerifyCatalogWith([]ed25519.PublicKey{pub}, []byte("other"), sig) || VerifyCatalogWith([]ed25519.PublicKey{pub}, data, []byte("%%")) {
		t.Fatal("a changed text or a bad signature must fail")
	}
}

func TestTemplateIndexSeparate(t *testing.T) {
	ctx := context.Background()
	svc, cs := newCatalogService(t)
	if _, err := svc.Search(ctx, SearchOpts{}); err != nil {
		t.Fatal(err)
	}
	// The connector server has no template index: only the template cache fails.
	if _, _, err := svc.TemplateIndex(ctx); !errors.Is(err, ErrNotFound) {
		t.Fatalf("no template index: %v", err)
	}
	if len(svc.CatalogProblems()) != 0 {
		t.Fatalf("problems: %v", svc.CatalogProblems())
	}
	cs.mu.Lock()
	cs.tamper = true
	cs.mu.Unlock()
	svc.mu.Lock()
	svc.trebi = map[string]trebiLoaded{}
	svc.mu.Unlock()
	if _, err := svc.Search(ctx, SearchOpts{Query: "demo"}); !errors.Is(err, ErrBadSignature) {
		t.Fatal(err)
	}
	if p := svc.CatalogProblems(); p["trebi"] == nil || p["trebi/templates"] != nil {
		t.Fatalf("problems: %v", p)
	}
}

func TestTemplateSnapshotDigest(t *testing.T) {
	ctx := context.Background()
	svc, ts := newTemplateService(t)
	b, err := svc.TemplateSnapshot(ctx, "demo", "1.0.0")
	if err != nil || string(b) != "bundle bytes" {
		t.Fatalf("snapshot: %q %v", b, err)
	}
	if _, err := svc.TemplateSnapshot(ctx, "demo", "9.9.9"); !errors.Is(err, ErrNotFound) {
		t.Fatalf("version: %v", err)
	}
	if _, err := svc.TemplateSnapshot(ctx, "none", "1.0.0"); !errors.Is(err, ErrNotFound) {
		t.Fatalf("name: %v", err)
	}
	ts.mu.Lock()
	ts.bundle = []byte("bundle bytez")
	ts.mu.Unlock()
	if _, err := svc.TemplateSnapshot(ctx, "demo", "1.0.0"); !errors.Is(err, ErrInvalidEntry) {
		t.Fatalf("changed byte: %v", err)
	}
}

func newTemplateService(t *testing.T) (*Service, *templateServer) {
	t.Helper()
	pub, key, err := ed25519.GenerateKey(nil)
	if err != nil {
		t.Fatal(err)
	}
	bundle := []byte("bundle bytes")
	sum := sha256.Sum256(bundle)
	ts := &templateServer{key: key, bundle: bundle}
	srv := httptest.NewServer(ts.handler(t))
	t.Cleanup(srv.Close)
	ts.idx = TemplateIndex{Format: TemplateIndexFormat, GeneratedAt: "2026-12-01T00:00:00Z", Entries: []TemplateIndexEntry{{
		Name: "demo", Title: "Demo", Publisher: "trebi", Trust: "official", Latest: "1.0.0",
		Versions: []IndexVersion{{Version: "1.0.0", Digest: "sha256:" + hex.EncodeToString(sum[:]), URL: srv.URL + "/v1/templates/snapshots/demo/1.0.0.tar.gz"}},
	}}}
	svc := New(Config{
		Registries:  []config.Registry{{Name: "trebi", URL: srv.URL + "/v1", Kind: config.RegistryTrebi}},
		CatalogKeys: []ed25519.PublicKey{pub},
	})
	return svc, ts
}
