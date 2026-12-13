package registry

import (
	"context"
	"crypto/ed25519"
	"crypto/sha256"
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"slices"
	"strings"
	"time"
)

// TemplateIndexFormat is the format string of the template index. It keeps a
// signed connector index from parsing as a template index.
const TemplateIndexFormat = "trebi-template-index/1"

// maxTemplateSnapshot caps one template bundle download.
const maxTemplateSnapshot = 8 << 20

// templatesSuffix marks the template index in the signature errors of a URL.
const templatesSuffix = "#templates"

// TemplateIndex is the signed templates/index.json of the Trebi catalog.
type TemplateIndex struct {
	Format      string               `json:"format"`
	GeneratedAt string               `json:"generated_at"`
	Entries     []TemplateIndexEntry `json:"entries"`
}

// TemplateIndexEntry is one template of the catalog.
type TemplateIndexEntry struct {
	Name        string               `json:"name"`
	Title       string               `json:"title"`
	Description string               `json:"description"`
	Icon        string               `json:"icon"`
	Publisher   string               `json:"publisher"`
	Trust       string               `json:"trust"`
	Tags        []string             `json:"tags"`
	Featured    bool                 `json:"featured"`
	Connectors  []string             `json:"connectors"`
	Inputs      []TemplateIndexInput `json:"inputs"`
	Jobs        []TemplateIndexJob   `json:"jobs"`
	Latest      string               `json:"latest"`
	Versions    []IndexVersion       `json:"versions"`
}

// TemplateIndexInput is one input of a template in the index.
type TemplateIndexInput struct {
	Key      string `json:"key"`
	Label    string `json:"label"`
	Type     string `json:"type"`
	Required bool   `json:"required"`
}

// TemplateIndexJob is one job of a template in the index.
type TemplateIndexJob struct {
	Name              string                 `json:"name"`
	Title             string                 `json:"title"`
	SuggestedTriggers []TemplateIndexTrigger `json:"suggested_triggers"`
}

// TemplateIndexTrigger is a suggested schedule.
type TemplateIndexTrigger struct {
	Cron     string `json:"cron,omitempty"`
	Every    string `json:"every,omitempty"`
	Timezone string `json:"timezone,omitempty"`
}

// Version returns the named version of e.
func (e TemplateIndexEntry) Version(v string) (IndexVersion, bool) {
	i := slices.IndexFunc(e.Versions, func(x IndexVersion) bool { return x.Version == v })
	if i < 0 {
		return IndexVersion{}, false
	}
	return e.Versions[i], true
}

// ParseTemplateIndex decodes a template index. It needs the index format.
// The lists of each entry are never nil.
func ParseTemplateIndex(body []byte) (TemplateIndex, error) {
	var idx TemplateIndex
	if err := json.Unmarshal(body, &idx); err != nil {
		return TemplateIndex{}, fmt.Errorf("decode template index: %w", err)
	}
	if idx.Format != TemplateIndexFormat {
		return TemplateIndex{}, fmt.Errorf("%w: the template index needs the format %q", ErrInvalidEntry, TemplateIndexFormat)
	}
	if idx.Entries == nil {
		idx.Entries = []TemplateIndexEntry{}
	}
	for i := range idx.Entries {
		e := &idx.Entries[i]
		e.Tags = nonNil(e.Tags)
		e.Connectors = nonNil(e.Connectors)
		e.Versions = nonNil(e.Versions)
		e.Inputs = nonNil(e.Inputs)
		e.Jobs = nonNil(e.Jobs)
		for j := range e.Jobs {
			e.Jobs[j].SuggestedTriggers = nonNil(e.Jobs[j].SuggestedTriggers)
		}
	}
	return idx, nil
}

// VerifyCatalogWith reports whether one of keys signed data. Nil keys are
// the embedded keys.
func VerifyCatalogWith(keys []ed25519.PublicKey, data, sig []byte) bool {
	if keys == nil {
		keys = catalogKeys()
	}
	raw, err := base64.StdEncoding.DecodeString(strings.TrimSpace(string(sig)))
	if err != nil {
		return false
	}
	for _, k := range keys {
		if ed25519.Verify(k, data, raw) {
			return true
		}
	}
	return false
}

// VerifyCatalog is VerifyCatalogWith for the embedded keys.
func VerifyCatalog(data, sig []byte) bool { return VerifyCatalogWith(nil, data, sig) }

// templatesLoaded is the last good template index of one catalog URL.
type templatesLoaded struct {
	at  time.Time
	idx TemplateIndex
}

// TemplateIndex returns the signed template index of the Trebi catalog. It
// comes from the cache while it is fresh. A failed fetch or a bad signature
// serves the last good index with stale set.
func (s *Service) TemplateIndex(ctx context.Context) (TemplateIndex, bool, error) {
	t, err := s.trebiRegistry()
	if err != nil {
		return TemplateIndex{}, false, err
	}
	key := t.reg.URL
	s.mu.Lock()
	cached, ok := s.tindex[key]
	s.mu.Unlock()
	if ok && time.Since(cached.at) < catalogTTL {
		return cached.idx, false, nil
	}
	idx, err := s.fetchTemplateIndex(ctx, t)
	s.mu.Lock()
	defer s.mu.Unlock()
	switch {
	case errors.Is(err, ErrBadSignature):
		s.sigErr[key+templatesSuffix] = err
	case err == nil:
		delete(s.sigErr, key+templatesSuffix)
	}
	if err != nil {
		if ok {
			s.Log.Warn("template index", "registry", t.reg.Name, "error", err)
			return cached.idx, true, nil
		}
		return TemplateIndex{}, false, err
	}
	s.tindex[key] = templatesLoaded{at: time.Now(), idx: idx}
	return idx, false, nil
}

// fetchTemplateIndex downloads templates/index.json and its signature and
// checks them.
func (s *Service) fetchTemplateIndex(ctx context.Context, t trebiCatalog) (TemplateIndex, error) {
	base := strings.TrimRight(t.reg.URL, "/") + "/templates"
	body, err := s.fetch(ctx, t.reg, base+"/index.json", "application/json")
	if err != nil {
		return TemplateIndex{}, err
	}
	sig, err := s.fetch(ctx, t.reg, base+"/index.json.sig", "text/plain")
	if err != nil {
		return TemplateIndex{}, fmt.Errorf("registry %s: template index signature: %w", t.reg.Name, err)
	}
	if !VerifyCatalogWith(s.catalogKeys, body, sig) {
		return TemplateIndex{}, fmt.Errorf("registry %s: template index: %w", t.reg.Name, ErrBadSignature)
	}
	idx, err := ParseTemplateIndex(body)
	if err != nil {
		return TemplateIndex{}, fmt.Errorf("registry %s: %w", t.reg.Name, err)
	}
	return idx, nil
}

// TemplateSnapshot downloads the bundle of one template version and checks
// it against the digest of the signed index.
func (s *Service) TemplateSnapshot(ctx context.Context, name, version string) ([]byte, error) {
	idx, _, err := s.TemplateIndex(ctx)
	if err != nil {
		return nil, err
	}
	i := slices.IndexFunc(idx.Entries, func(e TemplateIndexEntry) bool { return e.Name == name })
	if i < 0 {
		return nil, fmt.Errorf("%w: template %s", ErrNotFound, name)
	}
	v, ok := idx.Entries[i].Version(version)
	if !ok {
		return nil, fmt.Errorf("%w: template %s@%s", ErrNotFound, name, version)
	}
	t, _ := s.trebiRegistry() // TemplateIndex found it
	body, err := s.fetchCapped(ctx, t.reg, v.URL, "application/gzip", maxTemplateSnapshot)
	if err != nil {
		return nil, err
	}
	sum := sha256.Sum256(body)
	if got := "sha256:" + hex.EncodeToString(sum[:]); got != v.Digest {
		return nil, fmt.Errorf("%w: template %s@%s has digest %s, the index says %s", ErrInvalidEntry, name, version, got, v.Digest)
	}
	return body, nil
}

func nonNil[T any](s []T) []T {
	if s == nil {
		return []T{}
	}
	return s
}
