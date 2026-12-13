package templates

import (
	"context"
	"crypto/ed25519"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"io/fs"
	"slices"
	"strconv"
	"strings"
	"sync"

	"github.com/trebi-ai/trebi/internal/registry"
)

// officialPublisher is the publisher of the official templates. Only this
// publisher gives the trust official.
const officialPublisher = "trebi"

// Catalog is the template index and the bundles of the Trebi catalog.
// registry.Live implements it.
type Catalog interface {
	TemplateIndex(ctx context.Context) (registry.TemplateIndex, bool, error)
	TemplateSnapshot(ctx context.Context, name, version string) ([]byte, error)
}

// ErrBuiltIn is the import of an official template. The build holds it.
var ErrBuiltIn = errors.New("this template comes with Trebi")

// ErrCatalogUnavailable is a catalog that Trebi cannot read.
var ErrCatalogUnavailable = errors.New("the template catalog is not available")

// embeddedSnapshot is the signed index of the build and its bundles, read
// once.
type embeddedSnapshot struct {
	once    sync.Once
	idx     registry.TemplateIndex
	bundles map[string][]byte // "<name>@<version>" to the bundle bytes
	err     error
}

// WithOfficial sets the folder of the official snapshot and the keys that
// verify it. With no call, the folder is the one in the binary and the keys
// are the embedded keys. Call it once, before the first use.
func (s *Service) WithOfficial(fsys fs.FS, keys []ed25519.PublicKey) *Service {
	s.official, s.officialKeys = fsys, keys
	s.emb = &embeddedSnapshot{}
	return s
}

// embedded reads the snapshot of the build: the signed index and the
// bundles. A folder with no index.json is an empty snapshot. Each bundle
// must have the digest that the index names.
func (s *Service) embedded() (registry.TemplateIndex, map[string][]byte, error) {
	e := s.emb
	e.once.Do(func() { e.idx, e.bundles, e.err = s.readEmbedded() })
	return e.idx, e.bundles, e.err
}

func (s *Service) readEmbedded() (registry.TemplateIndex, map[string][]byte, error) {
	empty := registry.TemplateIndex{Format: registry.TemplateIndexFormat, Entries: []registry.TemplateIndexEntry{}}
	body, err := fs.ReadFile(s.official, "index.json")
	if errors.Is(err, fs.ErrNotExist) {
		return empty, map[string][]byte{}, nil
	}
	if err != nil {
		return empty, nil, err
	}
	sig, err := fs.ReadFile(s.official, "index.json.sig")
	if err != nil {
		return empty, nil, fmt.Errorf("official templates: %w", err)
	}
	if !registry.VerifyCatalogWith(s.officialKeys, body, sig) {
		return empty, nil, fmt.Errorf("official templates: %w", registry.ErrBadSignature)
	}
	idx, err := registry.ParseTemplateIndex(body)
	if err != nil {
		return empty, nil, fmt.Errorf("official templates: %w", err)
	}
	bundles := map[string][]byte{}
	for _, e := range idx.Entries {
		for _, v := range e.Versions {
			data, err := fs.ReadFile(s.official, "snapshots/"+e.Name+"/"+v.Version+".tar.gz")
			if errors.Is(err, fs.ErrNotExist) {
				continue
			}
			if err != nil {
				return empty, nil, err
			}
			if got := digestOf(data); got != v.Digest {
				return empty, nil, fmt.Errorf("official templates: %s@%s has digest %s, the index says %s", e.Name, v.Version, got, v.Digest)
			}
			bundles[e.Name+"@"+v.Version] = data
		}
	}
	return idx, bundles, nil
}

func digestOf(b []byte) string {
	sum := sha256.Sum256(b)
	return "sha256:" + hex.EncodeToString(sum[:])
}

// catalogIndex is the template index for a read. It comes from the live
// catalog. When that fails, it comes from the build, with the official
// entries only, and offline is true.
func (s *Service) catalogIndex(ctx context.Context) (idx registry.TemplateIndex, stale, offline bool, err error) {
	if s.src.Catalog != nil {
		if idx, stale, err = s.src.Catalog.TemplateIndex(ctx); err == nil {
			return idx, stale, false, nil
		}
	} else {
		err = errors.New("no catalog is set up")
	}
	emb, _, eerr := s.embedded()
	if eerr != nil {
		return registry.TemplateIndex{}, false, false, fmt.Errorf("%w: %w", ErrCatalogUnavailable, errors.Join(err, eerr))
	}
	idx = registry.TemplateIndex{Format: emb.Format, GeneratedAt: emb.GeneratedAt, Entries: []registry.TemplateIndexEntry{}}
	for _, e := range emb.Entries {
		if e.Publisher == officialPublisher {
			idx.Entries = append(idx.Entries, e)
		}
	}
	return idx, false, true, nil
}

// SearchOpts is one search of the catalog. WorksWith needs a workspace.
type SearchOpts struct {
	WorkspaceID, Q, Publisher string
	Tags                      []string
	Featured, WorksWith       bool
	Limit                     int
	Cursor                    string
}

// InstalledAt is an install of a catalog template.
type InstalledAt struct {
	Scope       Source `json:"scope"`
	WorkspaceID string `json:"workspace_id"`
	Version     string `json:"version"`
}

// CatalogEntry is one template of the catalog. Needs are its connectors
// against the connections of the scope. BuiltIn is the version in the build,
// for an official entry. Installed lists the installs of the entry.
type CatalogEntry struct {
	registry.TemplateIndexEntry
	Needs     []Need        `json:"needs"`
	WorksWith bool          `json:"works_with"`
	BuiltIn   string        `json:"built_in,omitempty"`
	Installed []InstalledAt `json:"installed"`
}

// SearchResult is one page of a search. Stale marks an index from the cache
// after a fetch failed. Offline marks the snapshot of the build.
type SearchResult struct {
	Entries     []CatalogEntry `json:"entries"`
	Next        string         `json:"next_cursor,omitempty"`
	Stale       bool           `json:"stale"`
	Offline     bool           `json:"offline"`
	GeneratedAt string         `json:"generated_at"`
}

const (
	defaultSearchLimit = 50
	maxSearchLimit     = 200
)

// Search filters the catalog. Words must all match the name, the title, the
// description, or a tag. Each tag must be on the entry. Featured entries come
// first, then the others by title. The cursor is an offset.
func (s *Service) Search(ctx context.Context, o SearchOpts) (*SearchResult, error) {
	if o.WorksWith && o.WorkspaceID == "" {
		return nil, fmt.Errorf("%w: works_with needs a workspace", ErrBadRequest)
	}
	start, limit, err := o.page()
	if err != nil {
		return nil, err
	}
	idx, stale, offline, err := s.catalogIndex(ctx)
	if err != nil {
		return nil, err
	}
	byType := s.connectionTypes(ctx, o.WorkspaceID)
	words := strings.Fields(strings.ToLower(o.Q))
	var hits []CatalogEntry
	for _, e := range idx.Entries {
		if !matchEntry(e, words, o) {
			continue
		}
		works := worksWith(e, byType)
		if o.WorksWith && !works {
			continue
		}
		hits = append(hits, CatalogEntry{TemplateIndexEntry: e, WorksWith: works})
	}
	slices.SortStableFunc(hits, compareEntries)
	start = min(start, len(hits))
	end := min(start+limit, len(hits))
	res := &SearchResult{Entries: []CatalogEntry{}, Stale: stale, Offline: offline, GeneratedAt: idx.GeneratedAt}
	if end < len(hits) {
		res.Next = strconv.Itoa(end)
	}
	if err := s.decorateEntries(ctx, hits[start:end], o.WorkspaceID, byType); err != nil {
		return nil, err
	}
	res.Entries = append(res.Entries, hits[start:end]...)
	return res, nil
}

// page reads the cursor offset and the page size.
func (o SearchOpts) page() (start, limit int, err error) {
	if o.Cursor != "" {
		n, err := strconv.Atoi(o.Cursor)
		if err != nil || n < 0 {
			return 0, 0, fmt.Errorf("%w: bad cursor", ErrBadRequest)
		}
		start = n
	}
	limit = o.Limit
	if limit <= 0 {
		limit = defaultSearchLimit
	}
	return start, min(limit, maxSearchLimit), nil
}

func compareEntries(a, b CatalogEntry) int {
	if a.Featured != b.Featured {
		if a.Featured {
			return -1
		}
		return 1
	}
	return strings.Compare(strings.ToLower(a.Title+"\x00"+a.Name), strings.ToLower(b.Title+"\x00"+b.Name))
}

func matchEntry(e registry.TemplateIndexEntry, words []string, o SearchOpts) bool {
	if o.Publisher != "" && e.Publisher != o.Publisher || o.Featured && !e.Featured {
		return false
	}
	for _, t := range o.Tags {
		if !slices.ContainsFunc(e.Tags, func(x string) bool { return strings.EqualFold(x, t) }) {
			return false
		}
	}
	text := strings.ToLower(e.Name + "\n" + e.Title + "\n" + e.Description + "\n" + strings.Join(e.Tags, "\n"))
	for _, w := range words {
		if !strings.Contains(text, w) {
			return false
		}
	}
	return true
}

// connectionTypes lists the connections of the scope, or none when the
// service cannot read them.
func (s *Service) connectionTypes(ctx context.Context, workspaceID string) map[string][]string {
	if s.src.Connections == nil {
		return nil
	}
	m, err := s.src.Connections.ConnectionTypes(ctx, workspaceID)
	if err != nil {
		return nil
	}
	return m
}

// worksWith reports whether each connector of the entry has a connection.
// The email connector is always there.
func worksWith(e registry.TemplateIndexEntry, byType map[string][]string) bool {
	for _, c := range e.Connectors {
		if c != "email" && len(byType[c]) == 0 {
			return false
		}
	}
	return true
}

// decorateEntries sets needs, the version in the build, and the installs.
func (s *Service) decorateEntries(ctx context.Context, entries []CatalogEntry, workspaceID string, byType map[string][]string) error {
	if len(entries) == 0 {
		return nil
	}
	emb, _, err := s.embedded()
	if err != nil {
		emb = registry.TemplateIndex{}
	}
	rows, err := s.st.AllTemplateInstalls(ctx)
	if err != nil {
		return err
	}
	for i := range entries {
		e := &entries[i]
		conns := make([]ManifestConnector, 0, len(e.Connectors))
		for _, c := range e.Connectors {
			conns = append(conns, ManifestConnector{Name: c, Type: c})
		}
		e.Needs, _ = s.needsOf(ctx, byType, conns)
		e.Installed = []InstalledAt{}
		if e.Publisher == officialPublisher {
			if j := slices.IndexFunc(emb.Entries, func(x registry.TemplateIndexEntry) bool { return x.Name == e.Name }); j >= 0 {
				e.BuiltIn = emb.Entries[j].Latest
			}
		}
		for _, r := range rows {
			in := installOf(r)
			if in.Kind != InstallCatalog || in.Catalog != e.Name || workspaceID != "" && in.WorkspaceID != "" && in.WorkspaceID != workspaceID {
				continue
			}
			e.Installed = append(e.Installed, InstalledAt{Scope: in.Scope(), WorkspaceID: in.WorkspaceID, Version: in.Version})
		}
	}
	return nil
}

// catalogPick is the entry and the version that a catalog check reads.
type catalogPick struct {
	entry   registry.TemplateIndexEntry
	version registry.IndexVersion
	data    []byte
}

// trust is official only for the official publisher. The index field does
// not count.
func (p *catalogPick) trust() Trust {
	if p.entry.Publisher == officialPublisher {
		return TrustOfficial
	}
	return TrustReviewed
}

// pickCatalog finds an entry and a version in the index and reads the bundle.
// An empty version is the latest. The build gives the bundle when its digest
// is the one of the index.
func (s *Service) pickCatalog(ctx context.Context, name, version string) (*catalogPick, error) {
	idx, _, offline, err := s.catalogIndex(ctx)
	if err != nil {
		return nil, err
	}
	i := slices.IndexFunc(idx.Entries, func(e registry.TemplateIndexEntry) bool { return e.Name == name })
	if i < 0 {
		if offline {
			return nil, fmt.Errorf("%w: Trebi cannot read the catalog now", ErrCatalogUnavailable)
		}
		return nil, fmt.Errorf("%w: %q is not in the catalog", ErrNotFound, name)
	}
	p := &catalogPick{entry: idx.Entries[i]}
	version = strings.TrimPrefix(strings.TrimSpace(version), "v")
	if version == "" || version == "latest" {
		version = p.entry.Latest
	}
	v, ok := p.entry.Version(version)
	if !ok {
		return nil, fmt.Errorf("%w: %s has no version %q", ErrNotFound, name, version)
	}
	if v.Yanked {
		return nil, fmt.Errorf("%w: %s %s is withdrawn", ErrBadRequest, name, version)
	}
	p.version = v
	if _, bundles, err := s.embedded(); err == nil {
		if data, ok := bundles[name+"@"+version]; ok && digestOf(data) == v.Digest {
			p.data = data
			return p, nil
		}
	}
	if offline || s.src.Catalog == nil {
		return nil, fmt.Errorf("%w: %s %s is not in this build", ErrCatalogUnavailable, name, version)
	}
	if p.data, err = s.src.Catalog.TemplateSnapshot(ctx, name, version); err != nil {
		if errors.Is(err, registry.ErrNotFound) {
			return nil, fmt.Errorf("%w: %v", ErrNotFound, err)
		}
		return nil, fmt.Errorf("%w: %w", ErrCatalogUnavailable, err)
	}
	return p, nil
}

// catalogRows are the rows of a catalog check: the manifest must say what
// the index says, and an official entry is built in.
func (p *catalogPick) rows(m Manifest) []CheckResult {
	var out []CheckResult
	if m.Name != p.entry.Name || m.Version != p.version.Version || m.Publisher != p.entry.Publisher {
		out = append(out, CheckResult{
			Group: groupCatalog, Check: "catalog_mismatch", Status: ResultFail,
			Message: "The bundle does not match the catalog entry " + p.entry.Name + " " + p.version.Version + ".",
		})
	} else {
		out = append(out, CheckResult{Group: groupCatalog, Check: "catalog", Status: ResultPass, Message: "The bundle matches the catalog entry."})
	}
	if p.entry.Publisher == officialPublisher {
		out = append(out, CheckResult{Group: groupCatalog, Check: "built_in", Status: ResultFail, Message: "This template comes with Trebi. Use it directly."})
	}
	return out
}
