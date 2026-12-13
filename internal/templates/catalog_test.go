package templates

import (
	"context"
	"crypto/ed25519"
	"encoding/base64"
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"testing/fstest"

	"github.com/trebi-ai/trebi/internal/home"
	"github.com/trebi-ai/trebi/internal/registry"
	"github.com/trebi-ai/trebi/internal/store"
)

// fakeIndex is a template catalog in memory. Down makes the index fail.
// Stale marks the index as served from the cache.
type fakeIndex struct {
	t       *testing.T
	idx     registry.TemplateIndex
	bundles map[string][]byte
	down    bool
	stale   bool
	body    string // the TEMPLATE.md of the next add; empty is weeklyTpl
}

func (f *fakeIndex) TemplateIndex(context.Context) (registry.TemplateIndex, bool, error) {
	if f.down {
		return registry.TemplateIndex{}, false, errors.New("the catalog is down")
	}
	return f.idx, f.stale, nil
}

func (f *fakeIndex) TemplateSnapshot(_ context.Context, name, version string) ([]byte, error) {
	if f.down {
		return nil, errors.New("the catalog is down")
	}
	b, ok := f.bundles[name+"@"+version]
	if !ok {
		return nil, registry.ErrNotFound
	}
	return b, nil
}

// add publishes one version of a template. The bundle has the given manifest
// fields; mutate changes the manifest after the files give it.
func (f *fakeIndex) add(name, version, publisher string, mutate func(*Manifest)) []byte {
	f.t.Helper()
	body := weeklyTpl
	if f.body != "" {
		body = f.body
	}
	data := bundleOf(f.t, name, version, map[string]string{FileTemplate: body, "jobs/brief/JOB.md": briefJob}, func(m *Manifest) {
		m.Publisher = publisher
		if mutate != nil {
			mutate(m)
		}
	})
	f.bundles[name+"@"+version] = data
	i := slices.IndexFunc(f.idx.Entries, func(e registry.TemplateIndexEntry) bool { return e.Name == name })
	if i < 0 {
		f.idx.Entries = append(f.idx.Entries, registry.TemplateIndexEntry{
			Name: name, Title: strings.ToUpper(name[:1]) + name[1:], Description: "Plan the week for " + name, Publisher: publisher,
			Trust: "official", Tags: []string{}, Connectors: []string{"email"}, Inputs: []registry.TemplateIndexInput{}, Jobs: []registry.TemplateIndexJob{},
		})
		i = len(f.idx.Entries) - 1
	}
	e := &f.idx.Entries[i]
	e.Versions = append(e.Versions, registry.IndexVersion{Version: version, Digest: digestOf(data), URL: "https://example.test/" + name + "/" + version})
	e.Latest = version
	return data
}

func (f *fakeIndex) entry(name string) *registry.TemplateIndexEntry {
	i := slices.IndexFunc(f.idx.Entries, func(e registry.TemplateIndexEntry) bool { return e.Name == name })
	return &f.idx.Entries[i]
}

func (e *env) catalogEnv(f *fakeIndex) {
	e.svc.WithSources(Sources{Catalog: f, Connections: fakeTypes{"gmail": {"gmail"}}})
}

func TestSearchFilters(t *testing.T) {
	e := newEnv(t)
	ctx := context.Background()
	f := newFakeIndex(t)
	f.add("inbox", "1.0.0", "trebi", nil)
	f.add("repo", "1.0.0", "trebi", nil)
	f.add("sales", "2.0.0", "acme", nil)
	f.add("mailer", "1.0.0", "acme", nil)
	f.entry("inbox").Featured = true
	f.entry("inbox").Tags = []string{"work", "home"}
	f.entry("repo").Tags = []string{"developer"}
	f.entry("sales").Tags = []string{"work", "marketing"}
	f.entry("sales").Connectors = []string{"email", "hubspot"}
	f.entry("mailer").Connectors = []string{"email", "gmail"}
	e.catalogEnv(f)

	names := func(r *SearchResult) []string {
		var out []string
		for _, en := range r.Entries {
			out = append(out, en.Name)
		}
		return out
	}
	for _, c := range []struct {
		name string
		o    SearchOpts
		want []string
	}{
		{"all, featured first", SearchOpts{}, []string{"inbox", "mailer", "repo", "sales"}},
		{"words", SearchOpts{Q: "SALES week"}, []string{"sales"}},
		{"tag in the text", SearchOpts{Q: "marketing"}, []string{"sales"}},
		{"two tags", SearchOpts{Tags: []string{"work", "marketing"}}, []string{"sales"}},
		{"one tag", SearchOpts{Tags: []string{"work"}}, []string{"inbox", "sales"}},
		{"publisher", SearchOpts{Publisher: "trebi"}, []string{"inbox", "repo"}},
		{"featured", SearchOpts{Featured: true}, []string{"inbox"}},
		{"works with", SearchOpts{WorksWith: true, WorkspaceID: e.ws}, []string{"inbox", "mailer", "repo"}},
		{"limit", SearchOpts{Limit: 2}, []string{"inbox", "mailer"}},
		{"cursor", SearchOpts{Limit: 2, Cursor: "2"}, []string{"repo", "sales"}},
	} {
		got, err := e.svc.Search(ctx, c.o)
		if err != nil || !slices.Equal(names(got), c.want) {
			t.Errorf("%s: %v %v", c.name, names(got), err)
		}
	}
	page, _ := e.svc.Search(ctx, SearchOpts{Limit: 3})
	if page.Next != "3" || page.Offline || page.Stale || page.GeneratedAt == "" {
		t.Fatalf("page: %+v", page)
	}
	if _, err := e.svc.Search(ctx, SearchOpts{WorksWith: true}); !errors.Is(err, ErrBadRequest) {
		t.Fatalf("works with and no workspace: %v", err)
	}
	if _, err := e.svc.Search(ctx, SearchOpts{Cursor: "x"}); !errors.Is(err, ErrBadRequest) {
		t.Fatalf("bad cursor: %v", err)
	}
	all, _ := e.svc.Search(ctx, SearchOpts{WorkspaceID: e.ws})
	for _, en := range all.Entries {
		if en.Name == "mailer" && (!en.WorksWith || len(en.Needs) != 2 || !en.Needs[1].Installed) {
			t.Fatalf("mailer: %+v", en)
		}
		if en.Name == "sales" && (en.WorksWith || en.Needs[1].Installed) {
			t.Fatalf("sales: %+v", en)
		}
	}
	f.stale = true
	if got, err := e.svc.Search(ctx, SearchOpts{}); err != nil || !got.Stale {
		t.Fatalf("stale: %+v %v", got, err)
	}
}

func TestSearchOfflineUsesEmbedded(t *testing.T) {
	e := newEnv(t)
	ctx := context.Background()
	f := newFakeIndex(t)
	f.add("inbox", "1.0.0", "trebi", nil)
	f.add("sales", "2.0.0", "acme", nil)
	snap, keys := signedOfficial(t, f.idx, map[string][]byte{"inbox@1.0.0": f.bundles["inbox@1.0.0"]}, registry.TemplateIndexFormat)
	e.svc.WithOfficial(snap, keys)
	f.down = true
	e.catalogEnv(f)
	got, err := e.svc.Search(ctx, SearchOpts{})
	if err != nil || !got.Offline || len(got.Entries) != 1 || got.Entries[0].Name != "inbox" || got.Entries[0].BuiltIn != "1.0.0" {
		t.Fatalf("offline: %+v %v", got, err)
	}
	f.down = false
	if got, err = e.svc.Search(ctx, SearchOpts{}); err != nil || got.Offline || len(got.Entries) != 2 {
		t.Fatalf("online: %+v %v", got, err)
	}
	if got.Entries[0].BuiltIn != "1.0.0" || got.Entries[1].BuiltIn != "" {
		t.Fatalf("built in: %+v", got.Entries)
	}
}

func TestEmbeddedNeedsFormat(t *testing.T) {
	e := newEnv(t)
	f := newFakeIndex(t)
	f.add("inbox", "1.0.0", "trebi", nil)
	snap, keys := signedOfficial(t, f.idx, nil, "")
	e.svc.WithOfficial(snap, keys)
	if idx, bundles, err := e.svc.embedded(); err == nil || len(idx.Entries) != 0 || len(bundles) != 0 {
		t.Fatalf("no format: %+v %v", idx, err)
	}
	snap, keys = signedOfficial(t, f.idx, nil, registry.TemplateIndexFormat)
	snap["index.json"].Data = append(snap["index.json"].Data, ' ')
	e.svc.WithOfficial(snap, keys)
	if _, _, err := e.svc.embedded(); !errors.Is(err, registry.ErrBadSignature) {
		t.Fatalf("changed index: %v", err)
	}
	snap, keys = signedOfficial(t, f.idx, map[string][]byte{"inbox@1.0.0": []byte("other bytes")}, registry.TemplateIndexFormat)
	e.svc.WithOfficial(snap, keys)
	if _, _, err := e.svc.embedded(); err == nil {
		t.Fatal("a bundle with another digest loads")
	}
	e.svc.WithOfficial(fstest.MapFS{}, nil)
	if idx, _, err := e.svc.embedded(); err != nil || len(idx.Entries) != 0 {
		t.Fatalf("empty folder: %+v %v", idx, err)
	}
}

func TestCheckCatalogTrust(t *testing.T) {
	e := newEnv(t)
	ctx := context.Background()
	f := newFakeIndex(t)
	f.add("sales", "1.0.0", "acme", nil)
	f.entry("sales").Trust = "official" // the index field does not count
	f.add("hello", "1.0.0", "acme", nil)
	e.catalogEnv(f)
	chk, err := e.svc.CheckSource(ctx, CheckRequest{Catalog: "sales"})
	if err != nil || !chk.CanImport || chk.Kind != InstallCatalog || chk.Trust != TrustReviewed || chk.Updates != UpdatesApprove ||
		chk.Catalog == nil || *chk.Catalog != (CatalogRef{Name: "sales", Version: "1.0.0"}) || chk.File != nil || chk.Manifest.Trust != TrustReviewed {
		t.Fatalf("check: %+v %v", chk, err)
	}
	for _, r := range chk.Results {
		if r.Check == "trust" && r.Status != ResultPass {
			t.Fatalf("trust row: %+v", r)
		}
	}
	if _, err := e.svc.CheckSource(ctx, CheckRequest{Catalog: "nope"}); !errors.Is(err, ErrNotFound) {
		t.Fatalf("unknown: %v", err)
	}
	if _, err := e.svc.CheckSource(ctx, CheckRequest{Catalog: "sales", Version: "9.9.9"}); !errors.Is(err, ErrNotFound) {
		t.Fatalf("unknown version: %v", err)
	}
	if _, err := e.svc.CheckSource(ctx, CheckRequest{Catalog: "sales", URL: "acme/pack/tpl"}); !errors.Is(err, ErrBadRequest) {
		t.Fatalf("two sources: %v", err)
	}
	f.entry("hello").Versions[0].Yanked = true
	if _, err := e.svc.CheckSource(ctx, CheckRequest{Catalog: "hello", Version: "1.0.0"}); !errors.Is(err, ErrBadRequest) {
		t.Fatalf("yanked: %v", err)
	}
	f.down = true
	if _, err := e.svc.CheckSource(ctx, CheckRequest{Catalog: "sales"}); !errors.Is(err, ErrCatalogUnavailable) {
		t.Fatalf("down: %v", err)
	}
}

func TestCheckCatalogMismatch(t *testing.T) {
	e := newEnv(t)
	ctx := context.Background()
	f := newFakeIndex(t)
	f.add("sales", "1.0.0", "acme", func(m *Manifest) { m.Version = "1.0.1" })
	f.add("other", "1.0.0", "acme", func(m *Manifest) { m.Publisher = "evil" })
	e.catalogEnv(f)
	for _, name := range []string{"sales", "other"} {
		chk, err := e.svc.CheckSource(ctx, CheckRequest{Catalog: name})
		if err != nil || chk.CanImport {
			t.Fatalf("%s: %+v %v", name, chk, err)
		}
		if !slices.ContainsFunc(chk.Results, func(r CheckResult) bool {
			return r.Group == groupCatalog && r.Check == "catalog_mismatch" && r.Status == ResultFail
		}) {
			t.Fatalf("%s rows: %+v", name, chk.Results)
		}
		_, err = e.svc.Import(ctx, ImportOpts{CheckID: chk.ID, Scope: SourceGlobal})
		var failed *CheckFailedError
		if !errors.As(err, &failed) {
			t.Fatalf("%s import: %v", name, err)
		}
	}
}

func TestImportCatalogPinned(t *testing.T) {
	e := newEnv(t)
	ctx := context.Background()
	f := newFakeIndex(t)
	f.add("acme-helper", "1.0.0", "acme", nil)
	f.add("acme-helper", "1.1.0", "acme", nil)
	e.catalogEnv(f)
	tpl, err := e.svc.Import(ctx, ImportOpts{Catalog: "acme-helper", Version: "1.0.0", Scope: SourceGlobal, Name: "helper"})
	if err != nil {
		t.Fatal(err)
	}
	in := tpl.Install
	if tpl.Name != "helper" || tpl.Source != SourceInstalled || !tpl.ReadOnly || tpl.Trust != TrustReviewed || in == nil ||
		in.Kind != InstallCatalog || in.Catalog != "acme-helper" || in.Version != "1.0.0" || in.Package != "acme-helper/1.0.0" || in.Publisher != "acme" || in.Link != nil {
		t.Fatalf("template: %+v install %+v", tpl, in)
	}
	if _, err := os.Stat(filepath.Join(home.TemplatePackagesDir(), "acme-helper", "1.0.0", "template", FileTemplate)); err != nil {
		t.Fatal(err)
	}
	if _, err := e.svc.Import(ctx, ImportOpts{Catalog: "acme-helper", Scope: SourceGlobal, Name: "helper"}); !errors.Is(err, ErrExists) {
		t.Fatalf("same name: %v", err)
	}
	// The same version in a workspace shares the package folder.
	again, err := e.svc.Import(ctx, ImportOpts{Catalog: "acme-helper", Version: "1.0.0", Scope: SourceWorkspace, WorkspaceID: e.ws})
	if err != nil || again.Install.Package != "acme-helper/1.0.0" || again.Name != "acme-helper" {
		t.Fatalf("workspace: %+v %v", again, err)
	}
	if e.count("template.installed") != 2 {
		t.Fatalf("events: %d", e.count("template.installed"))
	}
	res, err := e.svc.Search(ctx, SearchOpts{WorkspaceID: e.ws})
	if err != nil || len(res.Entries) != 1 || len(res.Entries[0].Installed) != 2 {
		t.Fatalf("installed: %+v %v", res, err)
	}
}

func TestInstallOfficialRefused(t *testing.T) {
	e := newEnv(t)
	ctx := context.Background()
	f := newFakeIndex(t)
	f.add("inbox", "1.0.0", "trebi", nil)
	e.catalogEnv(f)
	chk, err := e.svc.CheckSource(ctx, CheckRequest{Catalog: "inbox"})
	if err != nil || chk.CanImport || chk.Trust != TrustOfficial {
		t.Fatalf("check: %+v %v", chk, err)
	}
	if !slices.ContainsFunc(chk.Results, func(r CheckResult) bool {
		return r.Check == "built_in" && r.Status == ResultFail && r.Group == groupCatalog
	}) {
		t.Fatalf("rows: %+v", chk.Results)
	}
	if _, err := e.svc.Import(ctx, ImportOpts{Catalog: "inbox", Scope: SourceGlobal}); !errors.Is(err, ErrBuiltIn) {
		t.Fatalf("import: %v", err)
	}
	if _, err := e.svc.Import(ctx, ImportOpts{CheckID: chk.ID, Scope: SourceGlobal}); !errors.Is(err, ErrBuiltIn) {
		t.Fatalf("import by check: %v", err)
	}
}

func TestCatalogUpdateCheck(t *testing.T) {
	e := newEnv(t)
	ctx := context.Background()
	f := newFakeIndex(t)
	f.add("sales", "1.0.0", "acme", nil)
	e.catalogEnv(f)
	if _, err := e.svc.Import(ctx, ImportOpts{Catalog: "sales", Scope: SourceGlobal}); err != nil {
		t.Fatal(err)
	}
	row := func() Install {
		r, err := e.st.TemplateInstall(ctx, "", "sales")
		if err != nil {
			t.Fatal(err)
		}
		return installOf(*r)
	}
	if res, err := e.svc.CheckUpdates(ctx, Target{}); err != nil || len(res) != 0 || row().Update != nil || row().CheckedAt == "" {
		t.Fatalf("current: %v %v %+v", res, err, row())
	}
	f.add("sales", "1.1.0", "acme", nil)
	res, err := e.svc.CheckUpdates(ctx, Target{})
	if want := (UpdateResult{Name: "sales", From: "1.0.0", To: "1.1.0"}); err != nil || len(res) != 1 || res[0] != want {
		t.Fatalf("update: %+v %v", res, err)
	}
	if in := row(); in.Update == nil || in.Update.Version != "1.1.0" || in.Update.Commit != "" || in.Version != "1.0.0" {
		t.Fatalf("pending: %+v", row())
	}
	if _, err := e.svc.CheckUpdates(ctx, Target{}); err != nil || e.count("template.update.available") != 1 {
		t.Fatalf("again: %v events %d", err, e.count("template.update.available"))
	}
	// A yanked latest clears the update.
	f.entry("sales").Versions[1].Yanked = true
	f.entry("sales").Latest = "1.0.0"
	if _, err := e.svc.CheckUpdates(ctx, Target{}); err != nil || row().Update != nil {
		t.Fatalf("yanked: %v %+v", err, row())
	}
	f.entry("sales").Latest = "0.9.0" // an older latest is no update
	f.entry("sales").Versions = append(f.entry("sales").Versions, registry.IndexVersion{Version: "0.9.0"})
	if res, err := e.svc.CheckUpdates(ctx, Target{}); err != nil || len(res) != 0 || row().Update != nil {
		t.Fatalf("older: %v %v", res, err)
	}
	// A failed fetch records the code and keeps nothing else.
	f.down = true
	if _, err := e.svc.CheckUpdates(ctx, Target{Source: SourceInstalled, Name: "sales"}); !errors.Is(err, ErrCatalogUnavailable) {
		t.Fatalf("down: %v", err)
	}
	if in := row(); in.CheckError != checkUnavailable {
		t.Fatalf("check error: %+v", in)
	}
	f.down, f.entry("sales").Name = false, "renamed"
	if _, err := e.svc.CheckUpdates(ctx, Target{Source: SourceInstalled, Name: "sales"}); !errors.Is(err, ErrNotFound) || row().CheckError != checkNotFound {
		t.Fatalf("gone: %v %+v", err, row())
	}
}

func TestCatalogUpdateApply(t *testing.T) {
	e := newEnv(t)
	ctx := context.Background()
	f := newFakeIndex(t)
	f.add("sales", "1.0.0", "acme", nil)
	e.catalogEnv(f)
	before, err := e.svc.Import(ctx, ImportOpts{Catalog: "sales", Scope: SourceGlobal})
	if err != nil {
		t.Fatal(err)
	}
	tg := Target{Source: SourceInstalled, Name: "sales"}
	if _, err := e.svc.PrepareUpdate(ctx, tg); !errors.Is(err, ErrNoUpdate) {
		t.Fatalf("no update yet: %v", err)
	}
	f.body = strings.Replace(weeklyTpl, "Plan the week.", "Plan the week and the month.", 1)
	f.add("sales", "1.1.0", "acme", nil)
	if _, err := e.svc.CheckUpdates(ctx, Target{}); err != nil {
		t.Fatal(err)
	}
	u, err := e.svc.PrepareUpdate(ctx, tg)
	if err != nil || u.From != "1.0.0" || u.To != "1.1.0" || u.Commit != "" || u.Check == nil || !u.Check.CanImport || u.Check.Catalog.Version != "1.1.0" {
		t.Fatalf("preview: %+v %v", u, err)
	}
	// A check of another version does not apply.
	other, err := e.svc.CheckSource(ctx, CheckRequest{Catalog: "sales", Version: "1.0.0"})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := e.svc.ApplyUpdate(ctx, tg, other.ID); !errors.Is(err, ErrCheckExpired) {
		t.Fatalf("other check: %v", err)
	}
	oldPkg := installOf(storeRow(t, e, "sales")).dir()
	after, err := e.svc.ApplyUpdate(ctx, tg, u.CheckID)
	if err != nil {
		t.Fatal(err)
	}
	in := after.Install
	if after.ID != before.ID || after.Revision != before.Revision+1 || in.Version != "1.1.0" || in.Update != nil || in.Package != "sales/1.1.0" || in.Catalog != "sales" || in.Trust != TrustReviewed {
		t.Fatalf("applied: %+v install %+v", after, in)
	}
	if _, err := os.Stat(oldPkg); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("old package stays: %v", err)
	}
	if e.count("template.updated.version") != 1 {
		t.Fatalf("events: %d", e.count("template.updated.version"))
	}
}

func storeRow(t *testing.T, e *env, name string) (r store.TemplateInstallRow) {
	t.Helper()
	row, err := e.st.TemplateInstall(context.Background(), "", name)
	if err != nil {
		t.Fatal(err)
	}
	return *row
}

func newFakeIndex(t *testing.T) *fakeIndex {
	return &fakeIndex{t: t, idx: registry.TemplateIndex{Format: registry.TemplateIndexFormat, GeneratedAt: "2026-12-01T00:00:00Z", Entries: []registry.TemplateIndexEntry{}}, bundles: map[string][]byte{}}
}

// officialFS is a signed snapshot of the build for a test key.
func signedOfficial(t *testing.T, idx registry.TemplateIndex, bundles map[string][]byte, format string) (fstest.MapFS, []ed25519.PublicKey) {
	t.Helper()
	pub, key, err := ed25519.GenerateKey(nil)
	if err != nil {
		t.Fatal(err)
	}
	idx.Format = format
	body, err := json.Marshal(idx)
	if err != nil {
		t.Fatal(err)
	}
	out := fstest.MapFS{
		"index.json":     {Data: body},
		"index.json.sig": {Data: []byte(base64.StdEncoding.EncodeToString(ed25519.Sign(key, body)))},
	}
	for k, v := range bundles {
		name, version, _ := strings.Cut(k, "@")
		out["snapshots/"+name+"/"+version+".tar.gz"] = &fstest.MapFile{Data: v}
	}
	return out, []ed25519.PublicKey{pub}
}
