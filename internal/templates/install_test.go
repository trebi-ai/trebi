package templates

import (
	"bytes"
	"context"
	"database/sql"
	"errors"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"testing/fstest"
	"time"

	"github.com/trebi-ai/trebi/internal/githublink"
	"github.com/trebi-ai/trebi/internal/githublink/ghfake"
	"github.com/trebi-ai/trebi/internal/home"
	"github.com/trebi-ai/trebi/internal/registry"
	"github.com/trebi-ai/trebi/internal/store"
)

const weeklyTpl = "---\ntitle: Weekly\ndescription: A weekly template.\ndefaults:\n  kit:\n    connectors:\n      - email\n---\n\nPlan the week.\n"
const briefJob = "---\ntitle: Brief\nsuggested_triggers:\n  - every: 24h\n---\n\nWrite the brief.\n"

// importFile checks and imports a bundle.
func (e *env) importFile(data []byte, o ImportOpts) (*Template, error) {
	e.t.Helper()
	chk, err := e.svc.CheckSource(context.Background(), CheckRequest{Data: data, FileName: "weekly.trebi-template"})
	if err != nil {
		e.t.Fatal(err)
	}
	o.CheckID = chk.ID
	return e.svc.Import(context.Background(), o)
}

func TestCheckFileRunsNothing(t *testing.T) {
	e := newEnv(t)
	ctx := context.Background()
	marker := filepath.Join(t.TempDir(), "ran")
	data := bundleOf(t, "weekly", "1.0.0", map[string]string{
		FileTemplate:            weeklyTpl,
		"skills/s/SKILL.md":     "# s\n",
		"skills/s/run.sh":       "#!/bin/sh\ntouch " + marker + "\n",
		"jobs/brief/JOB.md":     briefJob,
		"skills/s/scripts/x.py": "open('" + marker + "', 'w')\n",
	}, nil)
	chk, err := e.svc.CheckSource(ctx, CheckRequest{Data: data, FileName: "w.trebi-template"})
	if err != nil {
		t.Fatal(err)
	}
	if !chk.CanImport || chk.Kind != InstallFile || chk.Trust != TrustCommunity || chk.Updates != UpdatesNone || chk.File.Name != "w.trebi-template" {
		t.Fatalf("check: %+v", chk)
	}
	if chk.Template == nil || chk.Template.ID != "" || chk.Template.Source != SourceInstalled || !chk.Template.ReadOnly {
		t.Fatalf("staged template: %+v", chk.Template)
	}
	var prog, trust bool
	for _, r := range chk.Results {
		prog = prog || (r.Group == groupSkills && r.Status == ResultWarn && r.Field == "s")
		trust = trust || (r.Check == "trust" && r.Message == "Trebi did not review this template.")
	}
	if !prog || !trust {
		t.Fatalf("rows: %+v", chk.Results)
	}
	if _, err := e.importFile(data, ImportOpts{Scope: SourceGlobal}); err != nil {
		t.Fatal(err)
	}
	if _, err := os.Stat(marker); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("a script ran: %v", err)
	}
}

func TestCheckLinkStaging(t *testing.T) {
	e := newEnv(t)
	ctx := context.Background()
	gh := ghfake.New()
	t.Cleanup(gh.Close)
	e.svc.WithSources(Sources{GitHub: githublink.NewClient(nil, gh.API.URL, nil)})
	files := map[string]ghfake.File{
		"tpl/TEMPLATE.md":         {Body: weeklyTpl},
		"tpl/jobs/brief/JOB.md":   {Body: briefJob},
		"tpl/trebi-template.yaml": {Body: "version: 1.2.0\npublisher: Acme\n"},
		"tpl/notes.txt":           {Body: "outside the layout"},
		"other/docs/readme.md":    {Body: "no template"},
		"multi/a/TEMPLATE.md":     {Body: weeklyTpl},
		"multi/b/c/TEMPLATE.md":   {Body: weeklyTpl},
	}
	sha := gh.Push("acme/pack", "main", files)
	chk, err := e.svc.CheckSource(ctx, CheckRequest{URL: "acme/pack/tpl@main"})
	if err != nil {
		t.Fatal(err)
	}
	if !strings.HasPrefix(chk.ID, "chk_") || !chk.CanImport || chk.Kind != InstallLink || chk.Updates != UpdatesApprove || chk.Link.Commit != sha {
		t.Fatalf("check: %+v", chk)
	}
	if chk.Manifest.Name != "tpl" || chk.Manifest.Version != "1.2.0" || chk.Manifest.Publisher != "Acme" || chk.Manifest.Trust != TrustCommunity {
		t.Fatalf("manifest: %+v", chk.Manifest)
	}
	if d := chk.ExpiresAt.Sub(e.svc.now()); d < 59*time.Minute || d > time.Hour {
		t.Fatalf("expires in %v", d)
	}
	dir := home.TemplateStagingDir(chk.ID)
	if _, err := os.Stat(filepath.Join(dir, "template", FileTemplate)); err != nil {
		t.Fatal(err)
	}
	if _, err := os.Stat(filepath.Join(dir, "template", "notes.txt")); !errors.Is(err, os.ErrNotExist) {
		t.Fatal("a file outside the layout is in the staging folder")
	}
	if _, err := os.Stat(filepath.Join(dir, manifestFile)); err != nil {
		t.Fatal(err)
	}
	pin, err := e.svc.CheckSource(ctx, CheckRequest{URL: "acme/pack/tpl@" + sha})
	if err != nil || pin.Updates != UpdatesNone {
		t.Fatalf("pinned: %+v %v", pin, err)
	}
	none, err := e.svc.CheckSource(ctx, CheckRequest{URL: "acme/pack/multi@main"})
	if err != nil || none.CanImport || none.Template != nil || !slices.Equal(none.Found, []string{"a", "b/c"}) {
		t.Fatalf("no template: %+v %v", none, err)
	}
	if got, err := e.svc.GetCheck(ctx, chk.ID); err != nil || got.ID != chk.ID {
		t.Fatalf("get check: %v", err)
	}
}

type fakeCatalog map[string][]registry.IndexVersion

func (f fakeCatalog) Versions(_ context.Context, name string) ([]registry.IndexVersion, error) {
	return f[name], nil
}

func TestCheckNeeds(t *testing.T) {
	e := newEnv(t)
	e.svc.WithSources(Sources{
		Connections: fakeTypes{"gmail": {"gmail", "gmail-2"}},
		Connectors:  fakeCatalog{"slack": {{Version: "1.0.0"}}},
	})
	tpl := "---\ntitle: N\ndefaults:\n  kit:\n    connectors: [gmail, slack, notion, email]\n---\n\nx\n"
	data := bundleOf(t, "needs", "1.0.0", map[string]string{FileTemplate: tpl}, nil)
	chk, err := e.svc.CheckSource(context.Background(), CheckRequest{Data: data})
	if err != nil {
		t.Fatal(err)
	}
	by := map[string]Need{}
	for _, n := range chk.Needs {
		by[n.Name] = n
	}
	if n := by["gmail"]; !n.Installed || !slices.Equal(n.Slugs, []string{"gmail", "gmail-2"}) {
		t.Fatalf("gmail: %+v", n)
	}
	if n := by["email"]; !n.Installed {
		t.Fatalf("email: %+v", n)
	}
	if n := by["slack"]; n.Installed || !n.InCatalog {
		t.Fatalf("slack: %+v", n)
	}
	if n := by["notion"]; n.Installed || n.InCatalog {
		t.Fatalf("notion: %+v", n)
	}
	status := map[string]string{}
	msg := map[string]string{}
	for _, r := range chk.Results {
		if r.Group == groupConnectors {
			status[r.Field], msg[r.Field] = r.Status, r.Message
		}
	}
	if status["gmail"] != ResultPass || status["slack"] != ResultWarn || !strings.Contains(msg["slack"], "Trebi can install it") ||
		status["notion"] != ResultWarn || !strings.Contains(msg["notion"], "not in the catalog") {
		t.Fatalf("rows: %v %v", status, msg)
	}
}

func TestImportFilePinnedReadOnly(t *testing.T) {
	e := newEnv(t)
	ctx := context.Background()
	tpl, err := e.importFile(weeklyBundle(t, "1.0.0"), ImportOpts{Scope: SourceGlobal})
	if err != nil {
		t.Fatal(err)
	}
	if tpl.Source != SourceInstalled || tpl.Trust != TrustCommunity || !tpl.ReadOnly || tpl.Install == nil || tpl.Install.Kind != InstallFile ||
		tpl.Install.Version != "1.0.0" || tpl.Install.Scope() != SourceGlobal || !ValidID(tpl.ID) || tpl.Install.ID != tpl.ID {
		t.Fatalf("template: %+v install %+v", tpl, tpl.Install)
	}
	pkgs, _ := os.ReadDir(filepath.Join(home.TemplatePackagesDir(), "weekly"))
	if len(pkgs) != 1 || !strings.HasPrefix(pkgs[0].Name(), "1.0.0+f") || len(pkgs[0].Name()) != len("1.0.0+f")+12 {
		t.Fatalf("package folders: %v", pkgs)
	}
	for _, f := range []string{manifestFile, "template/" + FileTemplate, "template/jobs/brief/JOB.md"} {
		if _, err := os.Stat(filepath.Join(home.TemplatePackagesDir(), "weekly", pkgs[0].Name(), filepath.FromSlash(f))); err != nil {
			t.Fatal(err)
		}
	}
	list, err := e.svc.List(ctx, ListOpts{Source: SourceInstalled})
	if err != nil || len(list) != 1 || list[0].Name != "weekly" || list[0].Trust != TrustCommunity {
		t.Fatalf("list: %v %v", list, err)
	}
	if _, err := e.svc.Write(ctx, Target{Source: SourceInstalled, Name: "weekly"}, "TEMPLATE.md", []byte("x"), ""); !errors.Is(err, ErrReadOnly) {
		t.Fatalf("write: %v", err)
	}
	evs, err := e.st.ListBusWith(ctx, store.ListBusOpts{Topics: []string{"template.created"}, Exact: true, Limit: 1000})
	created := slices.ContainsFunc(evs, func(ev store.StreamEvent) bool { return ev.ID == tpl.ID })
	if err != nil || e.count("template.installed") != 1 || !created {
		t.Fatalf("events: installed %d created %v %v", e.count("template.installed"), created, err)
	}
}

func TestImportIgnoresManifestTrust(t *testing.T) {
	e := newEnv(t)
	data := bundleOf(t, "weekly", "1.0.0", map[string]string{FileTemplate: weeklyTpl}, func(m *Manifest) { m.Trust = TrustOfficial })
	tpl, err := e.importFile(data, ImportOpts{Scope: SourceGlobal})
	if err != nil || tpl.Trust != TrustCommunity || tpl.Install.Trust != TrustCommunity {
		t.Fatalf("trust: %+v %v", tpl, err)
	}
}

func TestImportLevels(t *testing.T) {
	e := newEnv(t)
	ctx := context.Background()
	if _, err := e.importFile(weeklyBundle(t, "1.0.0"), ImportOpts{Scope: SourceWorkspace, WorkspaceID: e.ws}); err != nil {
		t.Fatal(err)
	}
	if _, err := e.svc.Get(ctx, "ws_other", SourceInstalled, "weekly"); !errors.Is(err, ErrNotFound) {
		t.Fatalf("other workspace: %v", err)
	}
	if _, err := e.svc.Get(ctx, "", SourceInstalled, "weekly"); !errors.Is(err, ErrNotFound) {
		t.Fatalf("global level: %v", err)
	}
	var ce *ConflictError
	if _, err := e.importFile(weeklyBundle(t, "1.1.0"), ImportOpts{Scope: SourceWorkspace, WorkspaceID: e.ws}); !errors.Is(err, ErrExists) || !errors.As(err, &ce) ||
		ce.Conflict.Scope != SourceWorkspace || ce.Conflict.Source != SourceInstalled {
		t.Fatalf("name taken: %v", err)
	}
	if _, err := e.importFile(weeklyBundle(t, "1.1.0"), ImportOpts{Scope: SourceWorkspace, WorkspaceID: e.ws, Name: "weekly-2"}); err != nil {
		t.Fatalf("as: %v", err)
	}
	if _, err := e.importFile(weeklyBundle(t, "1.1.0"), ImportOpts{Scope: SourceGlobal}); err != nil {
		t.Fatalf("global: %v", err)
	}
	if got, err := e.svc.Resolve(ctx, "ws_other", "weekly"); err != nil || got.Install.Scope() != SourceGlobal {
		t.Fatalf("global seen from another workspace: %+v %v", got, err)
	}
	res, err := e.svc.Resolve(ctx, e.ws, "weekly")
	if err != nil || res.Install.Scope() != SourceWorkspace || res.Install.Version != "1.0.0" {
		t.Fatalf("resolve: %+v %v", res, err)
	}
	if _, err := e.importFile(weeklyBundle(t, "1.0.0"), ImportOpts{Scope: "everywhere"}); !errors.Is(err, ErrBadScope) {
		t.Fatalf("scope: %v", err)
	}
	if _, err := e.importFile(weeklyBundle(t, "1.0.0"), ImportOpts{Scope: SourceGlobal, Name: "Bad Name"}); !errors.Is(err, ErrBadName) {
		t.Fatalf("name: %v", err)
	}
}

func TestImportExpiredCheck(t *testing.T) {
	e := newEnv(t)
	ctx := context.Background()
	chk, err := e.svc.CheckSource(ctx, CheckRequest{Data: weeklyBundle(t, "1.0.0")})
	if err != nil {
		t.Fatal(err)
	}
	now := time.Now().Add(2 * time.Hour)
	e.svc.now = func() time.Time { return now }
	if _, err := e.svc.Import(ctx, ImportOpts{CheckID: chk.ID, Scope: SourceGlobal}); !errors.Is(err, ErrCheckExpired) {
		t.Fatalf("import: %v", err)
	}
	if _, err := e.svc.GetCheck(ctx, chk.ID); !errors.Is(err, ErrCheckExpired) {
		t.Fatalf("get: %v", err)
	}
	e.svc.SweepStaging()
	if _, err := os.Stat(home.TemplateStagingDir(chk.ID)); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("staging folder stays: %v", err)
	}
}

func TestInstalledIDStable(t *testing.T) {
	e := newEnv(t)
	ctx := context.Background()
	data := bundleOf(t, "weekly", "1.0.0", map[string]string{FileTemplate: "---\nid: tpl_ffffffffff\ntitle: W\nfrom:\n  source: global\n  name: x\n---\n\nbody\n"}, nil)
	tpl, err := e.importFile(data, ImportOpts{Scope: SourceGlobal})
	if err != nil || tpl.ID == "tpl_ffffffffff" || tpl.From != nil {
		t.Fatalf("import: %+v %v", tpl, err)
	}
	again, _, err := e.svc.SyncKey(ctx, SourceInstalled, "", "weekly")
	if err != nil || again != tpl.ID {
		t.Fatalf("id after a sync: %q %v", again, err)
	}
}

func TestCopyInstalledWritesFrom(t *testing.T) {
	e := newEnv(t)
	ctx := context.Background()
	inst, err := e.importFile(weeklyBundle(t, "1.0.0"), ImportOpts{Scope: SourceGlobal})
	if err != nil {
		t.Fatal(err)
	}
	cp, err := e.svc.Copy(ctx, CopyOpts{FromSource: SourceInstalled, Name: "weekly", To: SourceWorkspace, ToWorkspaceID: e.ws, NewName: "mine"})
	if err != nil {
		t.Fatal(err)
	}
	want := From{Source: "installed", Name: "weekly", Revision: inst.Revision, Version: "1.0.0", Kind: "file"}
	if cp.From == nil || *cp.From != want || cp.ID == inst.ID || cp.Source != SourceWorkspace || cp.ReadOnly {
		t.Fatalf("copy: %+v from %+v", cp, cp.From)
	}
	if len(cp.Jobs) != 1 {
		t.Fatalf("jobs: %+v", cp.Jobs)
	}
}

func TestResolveOrderWithInstalls(t *testing.T) {
	e := newEnv(t)
	ctx := context.Background()
	if _, err := e.importFile(weeklyBundle(t, "1.0.0"), ImportOpts{Scope: SourceGlobal}); err != nil {
		t.Fatal(err)
	}
	if _, err := e.importFile(weeklyBundle(t, "2.0.0"), ImportOpts{Scope: SourceWorkspace, WorkspaceID: e.ws}); err != nil {
		t.Fatal(err)
	}
	got, err := e.svc.Resolve(ctx, e.ws, "weekly")
	if err != nil || got.Install.Version != "2.0.0" {
		t.Fatalf("workspace install first: %+v %v", got, err)
	}
	e.write(e.wsTpl("weekly", FileTemplate), basicTpl)
	if got, err = e.svc.Resolve(ctx, e.ws, "weekly"); err != nil || got.Source != SourceWorkspace {
		t.Fatalf("workspace folder first: %+v %v", got, err)
	}
	if got, err = e.svc.Resolve(ctx, "", "weekly"); err != nil || got.Install == nil || got.Install.Version != "1.0.0" {
		t.Fatalf("no workspace: %+v %v", got, err)
	}
	all, err := e.svc.List(ctx, ListOpts{WorkspaceID: e.ws})
	list := slices.DeleteFunc(all, func(t *Template) bool { return t.Name != "weekly" })
	if err != nil || len(list) != 3 {
		t.Fatalf("list: %d %v", len(list), err)
	}
	if list[1].ShadowedBy == "" || list[2].ShadowedBy == "" {
		t.Fatalf("shadowed: %q %q", list[1].ShadowedBy, list[2].ShadowedBy)
	}
}

func TestCreateRefusesInstalledName(t *testing.T) {
	e := newEnv(t)
	ctx := context.Background()
	if _, err := e.importFile(weeklyBundle(t, "1.0.0"), ImportOpts{Scope: SourceGlobal}); err != nil {
		t.Fatal(err)
	}
	if _, err := e.svc.Create(ctx, CreateOpts{Source: SourceGlobal, Name: "weekly", Title: "x"}); !errors.Is(err, ErrExists) {
		t.Fatalf("create: %v", err)
	}
	if _, err := e.svc.Create(ctx, CreateOpts{Source: SourceWorkspace, WorkspaceID: e.ws, Name: "weekly", Title: "x"}); err != nil {
		t.Fatalf("create at the other level: %v", err)
	}
	if _, err := e.svc.Copy(ctx, CopyOpts{FromSource: SourceOfficial, Name: "research", To: SourceGlobal, NewName: "weekly"}); !errors.Is(err, ErrExists) {
		t.Fatalf("copy: %v", err)
	}
}

func TestUninstallRemovesPackage(t *testing.T) {
	e := newEnv(t)
	ctx := context.Background()
	if _, err := e.importFile(weeklyBundle(t, "1.0.0"), ImportOpts{Scope: SourceGlobal}); err != nil {
		t.Fatal(err)
	}
	if _, err := e.importFile(weeklyBundle(t, "1.0.0"), ImportOpts{Scope: SourceWorkspace, WorkspaceID: e.ws}); err != nil {
		t.Fatal(err)
	}
	pkg := filepath.Join(home.TemplatePackagesDir(), "weekly")
	if ents, _ := os.ReadDir(pkg); len(ents) != 1 {
		t.Fatalf("two installs of one file share one package: %v", ents)
	}
	if err := e.svc.Delete(ctx, Target{Source: SourceInstalled, WorkspaceID: e.ws, Name: "weekly"}); err != nil {
		t.Fatal(err)
	}
	if _, err := os.Stat(pkg); err != nil {
		t.Fatalf("the global install still names the package: %v", err)
	}
	if err := e.svc.Delete(ctx, Target{Source: SourceInstalled, Name: "weekly"}); err != nil {
		t.Fatal(err)
	}
	if _, err := os.Stat(pkg); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("package after the last uninstall: %v", err)
	}
	if _, err := e.st.TemplateInstall(ctx, "", "weekly"); !errors.Is(err, sql.ErrNoRows) {
		t.Fatalf("row: %v", err)
	}
	if e.count("template.deleted") != 2 {
		t.Fatalf("deleted events: %d", e.count("template.deleted"))
	}
	if err := e.svc.Delete(ctx, Target{Source: SourceInstalled, Name: "weekly"}); !errors.Is(err, ErrNotFound) {
		t.Fatalf("second delete: %v", err)
	}
}

func TestGCAndVerifyPackages(t *testing.T) {
	e := newEnv(t)
	ctx := context.Background()
	if _, err := e.importFile(weeklyBundle(t, "1.0.0"), ImportOpts{Scope: SourceGlobal}); err != nil {
		t.Fatal(err)
	}
	stray := home.TemplatePackageDir("old", "0.1.0+fabcdefabcdef")
	if err := os.MkdirAll(stray, 0o755); err != nil {
		t.Fatal(err)
	}
	removed, err := e.svc.GC(ctx)
	if err != nil || !slices.Equal(removed, []string{"old/0.1.0+fabcdefabcdef"}) {
		t.Fatalf("gc: %v %v", removed, err)
	}
	if got := e.svc.VerifyPackages(ctx); len(got) != 0 {
		t.Fatalf("clean: %+v", got)
	}
	row, _ := e.st.TemplateInstall(ctx, "", "weekly")
	in := installOf(*row)
	if err := os.WriteFile(filepath.Join(in.templateDir(), "jobs", "brief", "JOB.md"), []byte("changed"), 0o644); err != nil {
		t.Fatal(err)
	}
	if got := e.svc.VerifyPackages(ctx); len(got) != 1 || got[0].Code != CodePackageChanged {
		t.Fatalf("changed: %+v", got)
	}
	e.write(e.globalTpl("weekly", FileTemplate), basicTpl)
	if got := e.svc.VerifyPackages(ctx); len(got) != 2 || got[1].Code != CodeNameClash {
		t.Fatalf("clash: %+v", got)
	}
	if err := os.RemoveAll(in.dir()); err != nil {
		t.Fatal(err)
	}
	if got := e.svc.VerifyPackages(ctx); len(got) == 0 || got[0].Code != CodePackageMissing {
		t.Fatalf("missing: %+v", got)
	}
	// A missing package keeps the template row: the agents stay linked.
	if _, err := e.svc.Get(ctx, "", SourceInstalled, "weekly"); err == nil {
		t.Fatal("a missing package loads")
	}
	if _, err := e.st.TemplateByKey(ctx, "installed", "", "weekly"); err != nil {
		t.Fatalf("row after a missing package: %v", err)
	}
}

// bundleOf packs a template tree into a bundle file.
func bundleOf(t *testing.T, name, version string, files map[string]string, mutate func(*Manifest)) []byte {
	t.Helper()
	tree := fstest.MapFS{}
	for p, body := range files {
		tree[p] = &fstest.MapFile{Data: []byte(body), Mode: 0o644}
	}
	tpl, err := LoadFS(tree, name)
	if err != nil {
		t.Fatal(err)
	}
	m := tpl.Manifest(version, nil)
	if mutate != nil {
		mutate(&m)
	}
	var buf bytes.Buffer
	if _, err := Pack(&buf, tree, m); err != nil {
		t.Fatal(err)
	}
	return buf.Bytes()
}

func weeklyBundle(t *testing.T, version string) []byte {
	t.Helper()
	return bundleOf(t, "weekly", version, map[string]string{FileTemplate: weeklyTpl, "jobs/brief/JOB.md": briefJob}, nil)
}
