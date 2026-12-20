package templates

import (
	"archive/tar"
	"bytes"
	"compress/gzip"
	"context"
	"crypto/ed25519"
	"crypto/sha256"
	"database/sql"
	"encoding/hex"
	"encoding/json"
	"errors"
	"io/fs"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"testing"
	"testing/fstest"
	"time"

	"github.com/trebi-ai/trebi/internal/home"
	"github.com/trebi-ai/trebi/internal/job"
	"github.com/trebi-ai/trebi/internal/registry"
	"github.com/trebi-ai/trebi/internal/store"
	"github.com/trebi-ai/trebi/internal/storetest"
)

type fakeRoots map[string]string

func (r fakeRoots) WorkspaceRoot(_ context.Context, id string) (string, error) {
	if p, ok := r[id]; ok {
		return p, nil
	}
	return "", sql.ErrNoRows
}

type env struct {
	t     *testing.T
	svc   *Service
	st    *store.Store
	ws    string // workspace id
	wsDir string
}

func (e *env) write(path, content string) {
	e.t.Helper()
	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		e.t.Fatal(err)
	}
	if err := os.WriteFile(path, []byte(content), 0o644); err != nil {
		e.t.Fatal(err)
	}
}

func (e *env) wsTpl(name, rel string) string { return filepath.Join(e.wsDir, "templates", name, rel) }
func (e *env) globalTpl(name, rel string) string {
	return filepath.Join(home.TemplatesDir(), name, rel)
}

// count returns the number of bus events of one topic.
func (e *env) count(topic string) int {
	e.t.Helper()
	evs, err := e.st.ListBusWith(context.Background(), store.ListBusOpts{Topics: []string{topic}, Exact: true, Limit: 1000})
	if err != nil {
		e.t.Fatal(err)
	}
	return len(evs)
}

const basicTpl = "---\ntitle: Basic\ndescription: A basic template.\n---\n\nYou are {{agent_title}}.\n"

func TestOfficialTemplatesLoad(t *testing.T) {
	e := newEnv(t)
	origin := officialOrigin{svc: e.svc}
	names, _ := origin.Names(context.Background(), "")
	if len(names) != 5 {
		t.Fatalf("official templates = %v, want 5", names)
	}
	ids := map[string]bool{}
	for _, name := range names {
		fsys, _, err := origin.Open(context.Background(), "", name)
		if err != nil {
			t.Fatal(err)
		}
		tpl, err := LoadFS(fsys, name)
		if err != nil {
			t.Fatalf("%s: %v", name, err)
		}
		if len(tpl.Issues) != 0 {
			t.Errorf("%s: issues %v", name, tpl.Issues)
		}
		if !ValidID(tpl.ID) || ids[tpl.ID] {
			t.Errorf("%s: id %q is bad or used twice", name, tpl.ID)
		}
		ids[tpl.ID] = true
		if len(tpl.MemorySeed) == 0 {
			t.Errorf("%s: no MEMORY.md", name)
		}
		if len(tpl.Skills) != 0 {
			t.Errorf("%s: skills %v", name, tpl.Skills)
		}
		for _, j := range tpl.Jobs {
			if j.Report != "" {
				t.Errorf("%s/%s: report %q", name, j.Name, j.Report)
			}
		}
		if tpl.Defaults.Kit == nil || !reflect.DeepEqual(tpl.Defaults.Kit.Connectors, []string{"email"}) {
			t.Errorf("%s: kit %+v", name, tpl.Defaults.Kit)
		}
	}
	tpl, err := e.svc.Get(context.Background(), "", SourceOfficial, "research")
	if err != nil || !tpl.ReadOnly || tpl.Revision != 1 || len(tpl.Jobs) != 1 || tpl.Jobs[0].Name != "weekly-brief" {
		t.Fatalf("research: %+v %v", tpl, err)
	}
}

func TestIDPattern(t *testing.T) {
	for i := 0; i < 50; i++ {
		id := NewID()
		if !ValidID(id) || job.LooksLikeID(id) {
			t.Fatalf("id %q", id)
		}
	}
	for _, bad := range []string{"", "tpl_", "tpl_ABCDEF0123", "tpl_0123456789a", "agt_0123456789", "tpl_012345678g"} {
		if ValidID(bad) {
			t.Errorf("%q is valid", bad)
		}
	}
}

func TestResolveNarrowFirst(t *testing.T) {
	e := newEnv(t)
	ctx := context.Background()
	e.write(e.wsTpl("research", FileTemplate), "---\ntitle: Mine\n---\n")
	e.write(e.globalTpl("research", FileTemplate), "---\ntitle: Global\n---\n")
	e.write(e.globalTpl("only-global", FileTemplate), "---\ntitle: OG\n---\n")

	got, err := e.svc.Resolve(ctx, e.ws, "research")
	if err != nil || got.Source != SourceWorkspace || got.Title != "Mine" {
		t.Fatalf("resolve: %+v %v", got, err)
	}
	if got, err = e.svc.Resolve(ctx, "", "research"); err != nil || got.Source != SourceGlobal {
		t.Fatalf("no workspace: %+v %v", got, err)
	}
	if got, err = e.svc.Resolve(ctx, e.ws, "only-global"); err != nil || got.Source != SourceGlobal {
		t.Fatalf("only-global: %+v %v", got, err)
	}
	if _, err = e.svc.Resolve(ctx, e.ws, "nope"); !errors.Is(err, ErrNotFound) {
		t.Fatalf("missing: %v", err)
	}
	if got, err = e.svc.Get(ctx, e.ws, SourceOfficial, "research"); err != nil || got.Source != SourceOfficial {
		t.Fatalf("get official: %+v %v", got, err)
	}

	list, err := e.svc.List(ctx, ListOpts{WorkspaceID: e.ws})
	if err != nil {
		t.Fatal(err)
	}
	shadow := map[string]Source{}
	for _, x := range list {
		if x.Name == "research" {
			shadow[string(x.Source)] = x.ShadowedBy
		}
	}
	want := map[string]Source{"workspace": "", "global": SourceWorkspace, "official": SourceWorkspace}
	if !reflect.DeepEqual(shadow, want) {
		t.Fatalf("shadowed_by = %v, want %v", shadow, want)
	}
	only, _ := e.svc.List(ctx, ListOpts{WorkspaceID: e.ws, Source: SourceGlobal, Q: "OG"})
	if len(only) != 1 || only[0].Name != "only-global" {
		t.Fatalf("filtered list: %v", only)
	}
}

func TestRevisionCounter(t *testing.T) {
	e := newEnv(t)
	ctx := context.Background()
	e.write(e.wsTpl("t", FileTemplate), basicTpl)
	e.write(e.wsTpl("t", "jobs/j/JOB.md"), "---\ntitle: J\n---\n\nDo it.\n")

	tpl, err := e.svc.Resolve(ctx, e.ws, "t")
	if err != nil || tpl.Revision != 1 {
		t.Fatalf("first: %+v %v", tpl, err)
	}
	if e.count("template.created") != 1 {
		t.Fatalf("created events = %d", e.count("template.created"))
	}
	again, err := e.svc.Resolve(ctx, e.ws, "t")
	if err != nil || again.Revision != 1 || again.ID != tpl.ID || e.count("template.updated") != 0 {
		t.Fatalf("same content: %+v %v updated=%d", again, err, e.count("template.updated"))
	}
	e.write(e.wsTpl("t", "jobs/j/JOB.md"), "---\ntitle: J\n---\n\nDo it better.\n")
	id, changed, err := e.svc.SyncKey(ctx, SourceWorkspace, e.ws, "t")
	if err != nil || !changed || id != tpl.ID {
		t.Fatalf("SyncKey: %q %v %v", id, changed, err)
	}
	if changed, err = e.svc.Sync(ctx, tpl.ID); err != nil || changed {
		t.Fatalf("Sync again: %v %v", changed, err)
	}
	third, _ := e.svc.Resolve(ctx, e.ws, "t")
	if third.Revision != 2 || e.count("template.updated") != 1 {
		t.Fatalf("after change: rev %d updated %d", third.Revision, e.count("template.updated"))
	}
	snap, err := e.svc.Snapshot(ctx, tpl.ID)
	if err != nil || snap.Revision != 2 || len(snap.Jobs) != 1 || snap.Jobs[0].Prompt != "Do it better." || snap.Title != "Basic" {
		t.Fatalf("snapshot: %+v %v", snap, err)
	}
	if _, err := e.svc.Snapshot(ctx, "tpl_0000000000"); !errors.Is(err, ErrNotFound) {
		t.Fatalf("snapshot of unknown id: %v", err)
	}
}

func TestHashAfterIDWrite(t *testing.T) {
	e := newEnv(t)
	ctx := context.Background()
	e.write(e.wsTpl("t", FileTemplate), basicTpl)
	tpl, err := e.svc.Resolve(ctx, e.ws, "t")
	if err != nil || !ValidID(tpl.ID) {
		t.Fatalf("resolve: %+v %v", tpl, err)
	}
	data, _ := os.ReadFile(e.wsTpl("t", FileTemplate))
	if !strings.Contains(string(data), "id: "+tpl.ID) {
		t.Fatalf("id not written:\n%s", data)
	}
	if changed, err := e.svc.Sync(ctx, tpl.ID); err != nil || changed {
		t.Fatalf("second sync: %v %v", changed, err)
	}
	if again, _ := e.svc.Resolve(ctx, e.ws, "t"); again.Revision != 1 || again.Hash != tpl.Hash {
		t.Fatalf("revision %d", again.Revision)
	}
	// A folder that lost its id line gets the same id back.
	e.write(e.wsTpl("t", FileTemplate), basicTpl)
	back, err := e.svc.Resolve(ctx, e.ws, "t")
	if err != nil || back.ID != tpl.ID {
		t.Fatalf("id after loss: %+v %v", back, err)
	}
	// A copied folder with a used id gets a new id.
	data, _ = os.ReadFile(e.wsTpl("t", FileTemplate))
	e.write(e.wsTpl("dup", FileTemplate), string(data))
	dup, err := e.svc.Resolve(ctx, e.ws, "dup")
	if err != nil || dup.ID == back.ID || !ValidID(dup.ID) {
		t.Fatalf("duplicate id: %+v %v", dup, err)
	}
}

func TestLoadRejects(t *testing.T) {
	ok := "---\ntitle: T\n---\n"
	cases := map[string]fstest.MapFS{
		"unknown key":      {"TEMPLATE.md": {Data: []byte("---\ntitle: T\ncolor: red\n---\n")}},
		"no title":         {"TEMPLATE.md": {Data: []byte("---\ndescription: d\n---\n")}},
		"no frontmatter":   {"TEMPLATE.md": {Data: []byte("text only")}},
		"bad id":           {"TEMPLATE.md": {Data: []byte("---\nid: abc\ntitle: T\n---\n")}},
		"bad input key":    {"TEMPLATE.md": {Data: []byte("---\ntitle: T\ninputs:\n  - key: Bad-Key\n---\n")}},
		"duplicate input":  {"TEMPLATE.md": {Data: []byte("---\ntitle: T\ninputs:\n  - key: a\n  - key: a\n---\n")}},
		"bad input type":   {"TEMPLATE.md": {Data: []byte("---\ntitle: T\ninputs:\n  - key: a\n    type: number\n---\n")}},
		"bad job folder":   {"TEMPLATE.md": {Data: []byte(ok)}, "jobs/Bad_Name/JOB.md": {Data: []byte("do")}},
		"webhook trigger":  {"TEMPLATE.md": {Data: []byte(ok)}, "jobs/j/JOB.md": {Data: []byte("---\nsuggested_triggers:\n  - event: hook\n---\n")}},
		"trigger no spec":  {"TEMPLATE.md": {Data: []byte(ok)}, "jobs/j/JOB.md": {Data: []byte("---\nsuggested_triggers:\n  - timezone: UTC\n---\n")}},
		"template source":  {"TEMPLATE.md": {Data: []byte("---\ntitle: T\ntemplate:\n  source: x\n---\n")}},
		"job template key": {"TEMPLATE.md": {Data: []byte(ok)}, "jobs/j/JOB.md": {Data: []byte("---\ntemplate: a/b\n---\n")}},
		"job unknown key":  {"TEMPLATE.md": {Data: []byte(ok)}, "jobs/j/JOB.md": {Data: []byte("---\ndisabled: true\n---\n")}},
		"report leaves":    {"TEMPLATE.md": {Data: []byte(ok)}, "jobs/j/JOB.md": {Data: []byte("---\nreport: ../x\n---\n")}},
		"kit env":          {"TEMPLATE.md": {Data: []byte("---\ntitle: T\ndefaults:\n  kit:\n    env:\n      A: b\n---\n")}},
		"bad memory":       {"TEMPLATE.md": {Data: []byte("---\ntitle: T\nmemory: lots\n---\n")}},
		"from no name":     {"TEMPLATE.md": {Data: []byte("---\ntitle: T\nfrom:\n  source: global\n---\n")}},
	}
	for name, fsys := range cases {
		t.Run(name, func(t *testing.T) {
			tpl, err := LoadFS(fsys, "t")
			var inv *InvalidError
			if !errors.As(err, &inv) || tpl == nil {
				t.Fatalf("err = %v, tpl = %v", err, tpl)
			}
			if e := inv.Issues.Err(); e == nil || e.Code != job.CodeTemplateFileInvalid {
				t.Fatalf("issues = %+v", inv.Issues)
			}
		})
	}
	if _, err := LoadFS(fstest.MapFS{"TEMPLATE.md": {Data: []byte(ok)}}, "Bad Name"); err == nil {
		t.Fatal("a bad folder name loads")
	}
	if _, err := LoadFS(fstest.MapFS{}, "t"); err == nil {
		t.Fatal("a folder with no TEMPLATE.md loads")
	}
}

func TestLoadSuggestedTimezone(t *testing.T) {
	job := func(tz string) fstest.MapFS {
		return fstest.MapFS{
			"TEMPLATE.md":   {Data: []byte("---\ntitle: T\n---\n")},
			"jobs/j/JOB.md": {Data: []byte("---\ntitle: J\nsuggested_triggers:\n  - cron: \"0 2 * * *\"\n    timezone: " + tz + "\n---\n\nGo.\n")},
		}
	}
	tpl, err := LoadFS(job("America/Sao_Paulo"), "t")
	if err != nil || len(tpl.Jobs) != 1 {
		t.Fatalf("good timezone: %v", err)
	}
	if st := tpl.Jobs[0].SuggestedTriggers; len(st) != 1 || st[0].Cron != "0 2 * * *" || st[0].Timezone != "America/Sao_Paulo" {
		t.Fatalf("triggers = %+v", st)
	}
	_, err = LoadFS(job("Mars/Base"), "t")
	var inv *InvalidError
	if !errors.As(err, &inv) || inv.Issues.Err().Code != jobCodeInvalid {
		t.Fatalf("bad timezone: %v", err)
	}
}

const jobCodeInvalid = "template_file_invalid"

func TestReservedNames(t *testing.T) {
	e := newEnv(t)
	for _, name := range []string{"catalog", "sources", "import", "check-updates"} {
		if err := ValidName(name); !errors.Is(err, ErrBadName) {
			t.Errorf("ValidName(%q) = %v", name, err)
		}
		if _, err := e.svc.Create(context.Background(), CreateOpts{Source: SourceGlobal, Name: name, Title: "T"}); !errors.Is(err, ErrBadName) {
			t.Errorf("Create(%q) = %v", name, err)
		}
		if _, err := e.svc.Copy(context.Background(), CopyOpts{FromSource: SourceOfficial, Name: "blank", To: SourceGlobal, NewName: name}); !errors.Is(err, ErrBadName) {
			t.Errorf("Copy(%q) = %v", name, err)
		}
		_, err := LoadFS(fstest.MapFS{"TEMPLATE.md": {Data: []byte("---\ntitle: T\n---\n")}}, name)
		var inv *InvalidError
		if !errors.As(err, &inv) || inv.Issues.Err().Code != jobCodeInvalid {
			t.Errorf("LoadFS(%q) = %v", name, err)
		}
	}
	for _, ok := range []string{"a", "research", "a-b-1", "9lives"} {
		if err := ValidName(ok); err != nil {
			t.Errorf("ValidName(%q) = %v", ok, err)
		}
	}
	for _, bad := range []string{"", "-a", "A", "a_b", "a b", "../x", strings.Repeat("a", 65)} {
		if err := ValidName(bad); err == nil {
			t.Errorf("ValidName(%q) passes", bad)
		}
	}
}

func TestLoadFSPure(t *testing.T) {
	e := newEnv(t)
	fsys := fstest.MapFS{
		"TEMPLATE.md":         {Data: []byte("---\nid: tpl_0123456789\ntitle: T\nfrom:\n  source: installed\n  name: x\n  revision: 4\n  version: 1.2.0\n  kind: git\n  url: https://example.com/x\n---\n\nBody.\n")},
		"trebi-template.yaml": {Data: []byte("version: 1.0.0\n")},
		"MEMORY.md":           {Data: []byte("# Memory\n")},
		"skills/s/SKILL.md":   {Data: []byte("skill")},
		".hidden":             {Data: []byte("x")},
	}
	tpl, err := LoadFS(fsys, "t")
	if err != nil {
		t.Fatal(err)
	}
	if tpl.ID != "tpl_0123456789" || tpl.From == nil || tpl.From.Version != "1.2.0" || tpl.From.Kind != "git" || tpl.From.URL == "" || tpl.From.Revision != 4 {
		t.Fatalf("template = %+v from %+v", tpl, tpl.From)
	}
	if !reflect.DeepEqual(tpl.Skills, []string{"s"}) || string(tpl.MemorySeed) != "# Memory\n" || tpl.Body != "Body." {
		t.Fatalf("parts: %+v", tpl)
	}
	h1 := tpl.Hash
	delete(fsys, ".hidden")
	if tpl2, _ := LoadFS(fsys, "t"); tpl2.Hash != h1 {
		t.Fatal("a dot file changes the hash")
	}
	fsys["trebi-template.yaml"] = &fstest.MapFile{Data: []byte("version: 1.0.1\n")}
	if tpl3, _ := LoadFS(fsys, "t"); tpl3.Hash == h1 {
		t.Fatal("trebi-template.yaml is not in the hash")
	}
	var n int
	if err := e.st.DB().QueryRow(`SELECT count(*) FROM templates`).Scan(&n); err != nil || n != 0 {
		t.Fatalf("LoadFS touched the store: %d %v", n, err)
	}
}

// fakeOrigin is a read-only origin with the two seams of the installed source.
type fakeOrigin struct {
	fsys    fstest.MapFS
	removed []string
}

func (o *fakeOrigin) Kind() Source   { return "installed" }
func (o *fakeOrigin) ReadOnly() bool { return true }
func (o *fakeOrigin) Names(context.Context, string) ([]string, error) {
	return []string{"pkg"}, nil
}
func (o *fakeOrigin) Open(_ context.Context, _, name string) (fs.FS, string, error) {
	if name != "pkg" {
		return nil, "", ErrNotFound
	}
	return o.fsys, "/pkg/path", nil
}
func (o *fakeOrigin) Remove(_ context.Context, _, name string) error {
	o.removed = append(o.removed, name)
	return nil
}

func TestOriginSeams(t *testing.T) {
	e := newEnv(t)
	ctx := context.Background()
	o := &fakeOrigin{fsys: fstest.MapFS{"TEMPLATE.md": {Data: []byte("---\nid: tpl_bbbbbbbbbb\ntitle: Pkg\nfrom:\n  source: x\n---\n")}}}
	e.svc.origins = append([]Origin{o}, e.svc.origins...)

	tpl, err := e.svc.Get(ctx, "", "installed", "pkg")
	if err != nil || tpl.ID != "tpl_aaaaaaaaaa" || tpl.From != nil || !tpl.ReadOnly {
		t.Fatalf("installed: %+v %v", tpl, err)
	}
	if o.fsys["TEMPLATE.md"] == nil || strings.Contains(string(o.fsys["TEMPLATE.md"].Data), "tpl_aaaaaaaaaa") {
		t.Fatal("Trebi wrote an id into a read-only origin")
	}
	if _, err := e.svc.Write(ctx, Target{Source: "installed", Name: "pkg"}, "x.md", nil, ""); !errors.Is(err, ErrReadOnly) {
		t.Fatalf("write to a read-only origin: %v", err)
	}
	if err := e.svc.Delete(ctx, Target{Source: "installed", Name: "pkg"}); err != nil || !reflect.DeepEqual(o.removed, []string{"pkg"}) {
		t.Fatalf("delete: %v removed %v", err, o.removed)
	}
	if _, err := e.st.TemplateByID(ctx, "tpl_aaaaaaaaaa"); !errors.Is(err, sql.ErrNoRows) {
		t.Fatalf("row after delete: %v", err)
	}
	if e.count("template.deleted") != 1 {
		t.Fatalf("deleted events = %d", e.count("template.deleted"))
	}
	if err := e.svc.Delete(ctx, Target{Source: SourceOfficial, Name: "blank"}); !errors.Is(err, ErrReadOnly) {
		t.Fatalf("delete official: %v", err)
	}
}

func TestCreateCopyReadOnly(t *testing.T) {
	e := newEnv(t)
	ctx := context.Background()
	ws, err := e.svc.Create(ctx, CreateOpts{Source: SourceWorkspace, WorkspaceID: e.ws, Name: "mine", Title: "Mine", Description: "d: with colon"})
	if err != nil || ws.Revision != 1 || ws.Title != "Mine" || ws.Description != "d: with colon" || !ValidID(ws.ID) {
		t.Fatalf("create workspace: %+v %v", ws, err)
	}
	if _, err := os.Stat(e.wsTpl("mine", FileTemplate)); err != nil {
		t.Fatal(err)
	}
	gl, err := e.svc.Create(ctx, CreateOpts{Source: SourceGlobal, Name: "mine", Content: basicTpl})
	if err != nil || gl.Source != SourceGlobal || gl.Title != "Basic" || gl.ID == ws.ID {
		t.Fatalf("create global: %+v %v", gl, err)
	}
	if _, err := e.svc.Create(ctx, CreateOpts{Source: SourceGlobal, Name: "mine", Title: "x"}); !errors.Is(err, ErrExists) {
		t.Fatalf("duplicate: %v", err)
	}
	if _, err := e.svc.Create(ctx, CreateOpts{Source: SourceOfficial, Name: "x", Title: "x"}); !errors.Is(err, ErrReadOnly) {
		t.Fatalf("create official: %v", err)
	}
	var inv *InvalidError
	if _, err := e.svc.Create(ctx, CreateOpts{Source: SourceGlobal, Name: "bad", Content: "no frontmatter"}); !errors.As(err, &inv) {
		t.Fatalf("create bad content: %v", err)
	}
	if _, err := os.Stat(e.globalTpl("bad", "")); !errors.Is(err, os.ErrNotExist) {
		t.Fatal("a failed create left a folder")
	}

	off, _ := e.svc.Get(ctx, "", SourceOfficial, "research")
	cp, err := e.svc.Copy(ctx, CopyOpts{FromSource: SourceOfficial, Name: "research", To: SourceWorkspace, ToWorkspaceID: e.ws, NewName: "my-research"})
	if err != nil || cp.ID == off.ID || cp.From == nil || cp.From.Source != "official" || cp.From.Name != "research" || cp.From.Revision != off.Revision {
		t.Fatalf("copy: %+v %v", cp, err)
	}
	if len(cp.Jobs) != 1 || len(cp.MemorySeed) == 0 || cp.Source != SourceWorkspace {
		t.Fatalf("copied parts: %+v", cp)
	}
	if _, err := e.svc.Copy(ctx, CopyOpts{FromSource: SourceOfficial, Name: "research", To: SourceWorkspace, ToWorkspaceID: e.ws, NewName: "my-research"}); !errors.Is(err, ErrExists) {
		t.Fatalf("copy over: %v", err)
	}
	if _, err := e.svc.Copy(ctx, CopyOpts{FromSource: SourceWorkspace, FromWorkspaceID: e.ws, Name: "mine", To: SourceOfficial}); !errors.Is(err, ErrReadOnly) {
		t.Fatalf("copy to official: %v", err)
	}
	if _, err := e.svc.Copy(ctx, CopyOpts{FromSource: SourceGlobal, Name: "none", To: SourceGlobal, NewName: "x"}); !errors.Is(err, ErrNotFound) {
		t.Fatalf("copy missing: %v", err)
	}
	if _, err := e.svc.Write(ctx, Target{Source: SourceOfficial, Name: "research"}, "x.md", []byte("x"), ""); !errors.Is(err, ErrReadOnly) {
		t.Fatalf("write official: %v", err)
	}
	if _, err := e.svc.Remove(ctx, Target{Source: SourceOfficial, Name: "research"}, "MEMORY.md"); !errors.Is(err, ErrReadOnly) {
		t.Fatalf("remove official: %v", err)
	}
}

func TestWriteRemove(t *testing.T) {
	e := newEnv(t)
	ctx := context.Background()
	tg := Target{Source: SourceWorkspace, WorkspaceID: e.ws, Name: "t"}
	e.write(e.wsTpl("t", FileTemplate), basicTpl)
	cur, _ := e.svc.Resolve(ctx, e.ws, "t")

	for _, rel := range []string{"", ".", "../x", "/etc/passwd", "a/../../x", ".hidden"} {
		if _, err := e.svc.Write(ctx, tg, rel, []byte("x"), ""); !errors.Is(err, ErrBadPath) {
			t.Errorf("Write(%q) = %v", rel, err)
		}
	}
	got, err := e.svc.Write(ctx, tg, "skills/s/SKILL.md", []byte("skill"), cur.Hash)
	if err != nil || got.Revision != 2 || !reflect.DeepEqual(got.Skills, []string{"s"}) {
		t.Fatalf("write: %+v %v", got, err)
	}
	if _, err := e.svc.Write(ctx, tg, "x.md", []byte("x"), cur.Hash); !errors.Is(err, ErrPrecondition) {
		t.Fatalf("stale If-Match: %v", err)
	}
	// TEMPLATE.md keeps its id when the new text has none.
	if got, err = e.svc.Write(ctx, tg, FileTemplate, []byte("---\ntitle: New\n---\n"), ""); err != nil || got.ID != cur.ID || got.Title != "New" {
		t.Fatalf("write TEMPLATE.md: %+v %v", got, err)
	}
	// A write that breaks TEMPLATE.md is refused.
	var inv *InvalidError
	if _, err = e.svc.Write(ctx, tg, FileTemplate, []byte("---\ncolor: red\n---\n"), ""); !errors.As(err, &inv) {
		t.Fatalf("broken TEMPLATE.md: %v", err)
	}
	if _, err = e.svc.Remove(ctx, tg, FileTemplate); !errors.As(err, &inv) {
		t.Fatalf("remove TEMPLATE.md: %v", err)
	}
	if got, err = e.svc.Remove(ctx, tg, "skills"); err != nil || len(got.Skills) != 0 {
		t.Fatalf("remove folder: %+v %v", got, err)
	}
	if _, err = e.svc.Remove(ctx, tg, "nothing.md"); !errors.Is(err, ErrNotFound) {
		t.Fatalf("remove missing: %v", err)
	}
	if _, err = e.svc.Write(ctx, Target{Source: SourceWorkspace, WorkspaceID: e.ws, Name: "zzz"}, "a.md", nil, ""); !errors.Is(err, ErrNotFound) {
		t.Fatalf("write to missing template: %v", err)
	}
	// A link in the folder is not followed.
	outside := t.TempDir()
	if err := os.Symlink(outside, e.wsTpl("t", "link")); err != nil {
		t.Fatal(err)
	}
	if _, err = e.svc.Write(ctx, tg, "link/x.md", []byte("x"), ""); !errors.Is(err, ErrBadPath) {
		t.Fatalf("write through link: %v", err)
	}
}

func TestSaveOneRevision(t *testing.T) {
	e := newEnv(t)
	ctx := context.Background()
	tg := Target{Source: SourceWorkspace, WorkspaceID: e.ws, Name: "t"}
	e.write(e.wsTpl("t", FileTemplate), basicTpl)
	e.write(e.wsTpl("t", "jobs/keep/JOB.md"), "---\ntitle: Keep\n---\n\nOld.\n")
	e.write(e.wsTpl("t", "jobs/gone/JOB.md"), "---\ntitle: Gone\n---\n\nBye.\n")
	e.write(e.wsTpl("t", "jobs/gone/report/trebi.json"), "{}")
	cur, err := e.svc.Resolve(ctx, e.ws, "t")
	if err != nil || cur.Revision != 1 {
		t.Fatalf("resolve: %+v %v", cur, err)
	}
	str := func(s string) *string { return &s }
	updated := e.count("template.updated")

	got, err := e.svc.Save(ctx, tg, SaveOpts{
		Content: str("---\ntitle: Basic 2\n---\n\nNew body.\n"),
		Jobs:    map[string]*string{"keep": str("---\ntitle: Keep\n---\n\nNew.\n"), "fresh": str("---\ntitle: Fresh\n---\n\nHi.\n"), "gone": nil},
		IfMatch: cur.Hash,
	})
	if err != nil {
		t.Fatal(err)
	}
	if got.Revision != 2 || got.ID != cur.ID || got.Title != "Basic 2" || len(got.Jobs) != 2 || e.count("template.updated") != updated+1 {
		t.Fatalf("save: rev %d id %s jobs %d updated %d", got.Revision, got.ID, len(got.Jobs), e.count("template.updated")-updated)
	}
	if _, err := os.Stat(e.wsTpl("t", "jobs/gone")); !errors.Is(err, os.ErrNotExist) {
		t.Fatal("the removed job folder is still there")
	}
	// A stale If-Match writes nothing.
	hashBefore, _ := Hash(os.DirFS(filepath.Dir(e.wsTpl("t", FileTemplate))))
	if _, err := e.svc.Save(ctx, tg, SaveOpts{Content: str("---\ntitle: X\n---\n"), IfMatch: cur.Hash}); !errors.Is(err, ErrPrecondition) {
		t.Fatalf("stale If-Match: %v", err)
	}
	// A job file with an error writes nothing, not even the good files.
	var inv *InvalidError
	_, err = e.svc.Save(ctx, tg, SaveOpts{
		Content: str("---\ntitle: Good\n---\n"),
		Jobs:    map[string]*string{"fresh": str("---\nunknown: 1\n---\n"), "other": str("---\ntitle: O\n---\n\nx\n")},
	})
	if !errors.As(err, &inv) {
		t.Fatalf("bad job file: %v", err)
	}
	if hashAfter, _ := Hash(os.DirFS(filepath.Dir(e.wsTpl("t", FileTemplate)))); hashAfter != hashBefore {
		t.Fatal("a refused save changed files")
	}
	if _, err := e.svc.Save(ctx, tg, SaveOpts{Jobs: map[string]*string{"Bad Name": str("x")}}); !errors.Is(err, ErrBadName) {
		t.Fatalf("bad job name: %v", err)
	}
	if e.count("template.updated") != updated+1 {
		t.Fatal("a refused save emitted an event")
	}
}

func TestDeleteAndSyncAll(t *testing.T) {
	e := newEnv(t)
	ctx := context.Background()
	e.write(e.wsTpl("a", FileTemplate), basicTpl)
	e.write(e.globalTpl("b", FileTemplate), basicTpl)
	e.write(e.globalTpl("broken", FileTemplate), "no frontmatter")
	ids, err := e.svc.SyncAll(ctx)
	if err != nil || len(ids) != 7 { // 5 official, a, b
		t.Fatalf("SyncAll: %v %v", ids, err)
	}
	if ids, _ = e.svc.SyncAll(ctx); len(ids) != 0 {
		t.Fatalf("second SyncAll changed %v", ids)
	}
	a, _ := e.svc.Resolve(ctx, e.ws, "a")
	if err := os.RemoveAll(filepath.Dir(e.wsTpl("a", FileTemplate))); err != nil {
		t.Fatal(err)
	}
	if ids, _ = e.svc.SyncAll(ctx); len(ids) != 1 || ids[0] != a.ID || e.count("template.deleted") != 1 {
		t.Fatalf("after removal: %v deleted=%d", ids, e.count("template.deleted"))
	}
	if err := e.svc.Delete(ctx, Target{Source: SourceGlobal, Name: "b"}); err != nil {
		t.Fatal(err)
	}
	if _, err := e.svc.Resolve(ctx, e.ws, "b"); !errors.Is(err, ErrNotFound) || e.count("template.deleted") != 2 {
		t.Fatalf("after delete: %v", err)
	}
	if err := e.svc.Delete(ctx, Target{Source: SourceGlobal, Name: "b"}); !errors.Is(err, ErrNotFound) {
		t.Fatalf("second delete: %v", err)
	}
	// A workspace folder that is not there does not delete its templates.
	e.write(e.wsTpl("c", FileTemplate), basicTpl)
	c, _ := e.svc.Resolve(ctx, e.ws, "c")
	if err := os.RemoveAll(e.wsDir); err != nil {
		t.Fatal(err)
	}
	if ids, _ = e.svc.SyncAll(ctx); len(ids) != 0 {
		t.Fatalf("gone workspace folder: %v", ids)
	}
	if _, err := e.svc.Snapshot(ctx, c.ID); err != nil {
		t.Fatalf("snapshot of c: %v", err)
	}
	list, err := e.svc.List(ctx, ListOpts{Source: SourceGlobal})
	if err != nil {
		t.Fatal(err)
	}
	var broken *Template
	for _, x := range list {
		if x.Name == "broken" {
			broken = x
		}
	}
	if broken == nil || broken.Issues.Err() == nil {
		t.Fatalf("broken template in the list: %+v", broken)
	}
}

func TestWatchDirsAndNameUnder(t *testing.T) {
	e := newEnv(t)
	e.write(e.wsTpl("a", "jobs/j/JOB.md"), "x")
	e.write(e.globalTpl("g", FileTemplate), basicTpl)
	e.write(e.globalTpl(".tmp", "x"), "x")
	dirs := map[string]bool{}
	for _, d := range e.svc.WatchDirs(context.Background()) {
		dirs[d] = true
	}
	for _, want := range []string{home.TemplatesDir(), filepath.Join(e.wsDir, "templates", "a", "jobs", "j"), e.globalTpl("g", "")} {
		if !dirs[strings.TrimSuffix(want, "/")] {
			t.Errorf("WatchDirs misses %s: %v", want, dirs)
		}
	}
	if dirs[e.globalTpl(".tmp", "")] {
		t.Error("WatchDirs holds a dot folder")
	}
	root := home.TemplatesDir()
	if name, ok := NameUnder(root, filepath.Join(root, "g", "x.md")); !ok || name != "g" {
		t.Fatalf("NameUnder = %q %v", name, ok)
	}
	if _, ok := NameUnder(root, root); ok {
		t.Fatal("NameUnder accepts the root")
	}
	if _, ok := NameUnder(root, filepath.Join(filepath.Dir(root), "other")); ok {
		t.Fatal("NameUnder accepts a path outside")
	}
}

func TestRenderText(t *testing.T) {
	declared := map[string]bool{"project": true, "x": true}
	got, undeclared := RenderText("{{agent_title}} / {{agent_description}} / {{input.project}} / {{input.empty}} / {{input.x}} / {{input.who}} / {{agent_dir}}", RenderVars{
		Inputs:           map[string]string{"project": "Acme", "x": "{{input.project}}"},
		AgentTitle:       "",
		AgentDescription: `Say "hi": ok`,
		Declared:         declared,
	})
	want := `Agent / Say "hi": ok / Acme /  / {{input.project}} /  / {{agent_dir}}`
	if got != want {
		t.Fatalf("got  %q\nwant %q", got, want)
	}
	if !reflect.DeepEqual(undeclared, []string{"empty", "who"}) {
		t.Fatalf("undeclared = %v", undeclared)
	}
	if got, _ = RenderText("{{agent_title}}", RenderVars{AgentTitle: "CFO"}); got != "CFO" {
		t.Fatalf("title = %q", got)
	}
	// Frontmatter is not special: the caller passes the body only.
	if got, _ = RenderText("title: {{agent_title}}", RenderVars{AgentTitle: "A: b"}); got != "title: A: b" {
		t.Fatalf("plain text = %q", got)
	}
}

// newEnv makes a store, one workspace folder and a temporary Trebi home.
func newEnv(t *testing.T) *env {
	t.Helper()
	home.SetBase(t.TempDir())
	t.Cleanup(func() { home.SetBase("") })
	st, err := storetest.OpenPath(filepath.Join(t.TempDir(), "trebi.db"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { st.Close() })
	e := &env{t: t, st: st, ws: "ws_1", wsDir: t.TempDir()}
	if _, err := st.DB().Exec(`INSERT INTO workspaces (id, name, path, created_at, updated_at) VALUES (?, 'w', ?, 't', 't')`, e.ws, e.wsDir); err != nil {
		t.Fatal(err)
	}
	e.svc = New(st, fakeRoots{e.ws: e.wsDir})
	snap, keys := officialFixture(t)
	e.svc.WithOfficial(snap, keys)
	return e
}

func (o *fakeOrigin) templateID(context.Context, string, string) (string, error) {
	return "tpl_aaaaaaaaaa", nil
}

func TestOfficialFromSnapshot(t *testing.T) {
	e := newEnv(t)
	ctx := context.Background()
	tree := fstest.MapFS{
		FileTemplate: {Data: []byte("---\nid: tpl_0123456789\ntitle: Inbox triage\n---\n\nSort the inbox of {{agent_title}}.\n")},
		"MEMORY.md":  {Data: []byte("# Memory\n")},
	}
	other := fstest.MapFS{FileTemplate: {Data: []byte("---\ntitle: Acme\n---\n\nText.\n")}}
	idx := registry.TemplateIndex{Entries: []registry.TemplateIndexEntry{}}
	bundles := map[string][]byte{}
	for name, c := range map[string]struct {
		tree      fs.FS
		publisher string
	}{"inbox-triage": {tree, officialPublisher}, "acme": {other, "acme"}} {
		tpl, err := LoadFS(c.tree, name)
		if err != nil {
			t.Fatal(err)
		}
		m := tpl.Manifest("1.0.0", nil)
		m.Publisher = c.publisher
		data, digest := packKeepingID(t, c.tree, m)
		bundles[name+"@1.0.0"] = data
		idx.Entries = append(idx.Entries, registry.TemplateIndexEntry{
			Name: name, Title: m.Title, Publisher: c.publisher, Latest: "1.0.0",
			Versions: []registry.IndexVersion{{Version: "1.0.0", Digest: digest}},
		})
	}
	snap, keys := signedOfficial(t, idx, bundles, registry.TemplateIndexFormat)
	e.svc.WithOfficial(snap, keys)

	got, err := e.svc.Resolve(ctx, e.ws, "inbox-triage")
	if err != nil || got.Source != SourceOfficial || !got.ReadOnly || got.Trust != TrustOfficial || got.ID != "tpl_0123456789" {
		t.Fatalf("resolve: %+v %v", got, err)
	}
	if !strings.Contains(got.Body, "Sort the inbox") || string(got.MemorySeed) != "# Memory\n" {
		t.Fatalf("text %q seed %q", got.Body, got.MemorySeed)
	}
	// Only the publisher trebi owns an official template.
	if _, err := e.svc.Resolve(ctx, e.ws, "acme"); !errors.Is(err, ErrNotFound) {
		t.Fatalf("acme: %v", err)
	}

	// A snapshot with a wrong key gives no official template.
	_, otherKeys := signedOfficial(t, idx, bundles, registry.TemplateIndexFormat)
	e.svc.WithOfficial(snap, otherKeys)
	if _, err := e.svc.Resolve(ctx, e.ws, "inbox-triage"); err == nil || errors.Is(err, ErrNotFound) {
		t.Fatalf("wrong key: %v", err)
	}
}

func TestEmbeddedOfficialVerifies(t *testing.T) {
	if _, err := fs.Stat(officialFS, "official/index.json"); err != nil {
		t.Skip("internal/templates/official/index.json is not vendored yet: run scripts/vendor-templates.sh")
	}
	e := newEnv(t)
	svc := New(e.st, fakeRoots{})
	idx, bundles, err := svc.embedded()
	if err != nil {
		t.Fatalf("the embedded snapshot does not verify: %v", err)
	}
	ids := map[string]bool{}
	for _, entry := range idx.Entries {
		if entry.Publisher != officialPublisher {
			continue
		}
		data, ok := bundles[entry.Name+"@"+entry.Latest]
		if !ok {
			t.Errorf("%s: no bundle for the latest version %q", entry.Name, entry.Latest)
			continue
		}
		b, err := ReadBundle(bytes.NewReader(data))
		if err != nil {
			t.Errorf("%s: %v", entry.Name, err)
			continue
		}
		tpl, err := LoadFS(b.Tree, entry.Name)
		if err != nil || len(tpl.Issues) != 0 {
			t.Errorf("%s: %v %v", entry.Name, err, tpl.Issues)
			continue
		}
		if !ValidID(tpl.ID) || ids[tpl.ID] {
			t.Errorf("%s: id %q is bad or used twice", entry.Name, tpl.ID)
		}
		ids[tpl.ID] = true
		if len(tpl.MemorySeed) == 0 {
			t.Errorf("%s: no MEMORY.md", entry.Name)
		}
	}
	if len(ids) == 0 {
		t.Fatal("the snapshot has no official template")
	}
}

// officialFixture is a signed snapshot of the folders in
// templatestest/official, all of them from the publisher trebi.
func officialFixture(t *testing.T) (fstest.MapFS, []ed25519.PublicKey) {
	t.Helper()
	root := os.DirFS("templatestest/official")
	dirs, err := fs.ReadDir(root, ".")
	if err != nil {
		t.Fatal(err)
	}
	idx := registry.TemplateIndex{Entries: []registry.TemplateIndexEntry{}}
	bundles := map[string][]byte{}
	for _, d := range dirs {
		tree, err := fs.Sub(root, d.Name())
		if err != nil {
			t.Fatal(err)
		}
		tpl, err := LoadFS(tree, d.Name())
		if err != nil {
			t.Fatal(err)
		}
		m := tpl.Manifest("1.0.0", nil)
		m.Publisher = officialPublisher
		data, digest := packKeepingID(t, tree, m)
		bundles[d.Name()+"@1.0.0"] = data
		idx.Entries = append(idx.Entries, registry.TemplateIndexEntry{
			Name: d.Name(), Title: m.Title, Publisher: officialPublisher, Trust: "official", Tags: m.Tags, Featured: d.Name() != "blank",
			Connectors: []string{"email"}, Inputs: []registry.TemplateIndexInput{}, Jobs: []registry.TemplateIndexJob{}, Latest: "1.0.0",
			Versions: []registry.IndexVersion{{Version: "1.0.0", Digest: digest}},
		})
	}
	return signedOfficial(t, idx, bundles, registry.TemplateIndexFormat)
}

// packKeepingID packs a template folder the way the catalog does for the
// publisher trebi: TEMPLATE.md keeps its id. Pack drops the id.
func packKeepingID(t testing.TB, tree fs.FS, m Manifest) ([]byte, string) {
	t.Helper()
	var buf bytes.Buffer
	gz := gzip.NewWriter(&buf)
	tw := tar.NewWriter(gz)
	put := func(name string, data []byte) {
		hdr := &tar.Header{Typeflag: tar.TypeReg, Name: name, Mode: 0o644, Size: int64(len(data)), ModTime: time.Unix(0, 0), Format: tar.FormatUSTAR}
		if err := tw.WriteHeader(hdr); err != nil {
			t.Fatal(err)
		}
		if _, err := tw.Write(data); err != nil {
			t.Fatal(err)
		}
	}
	head, err := m.JSON()
	if err != nil {
		t.Fatal(err)
	}
	put("manifest.json", head)
	err = fs.WalkDir(tree, ".", func(p string, d fs.DirEntry, err error) error {
		if err != nil || !d.Type().IsRegular() {
			return err
		}
		data, err := fs.ReadFile(tree, p)
		put("template/"+p, data)
		return err
	})
	if err != nil {
		t.Fatal(err)
	}
	if err := tw.Close(); err != nil {
		t.Fatal(err)
	}
	if err := gz.Close(); err != nil {
		t.Fatal(err)
	}
	sum := sha256.Sum256(buf.Bytes())
	return buf.Bytes(), "sha256:" + hex.EncodeToString(sum[:])
}

func TestTemplatePublishVersion(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name string
		pub  *PublishFile
		want string
	}{
		{"no publish file", nil, "0.0.7"},
		{"version", &PublishFile{Version: "1.2.0"}, "1.2.0"},
		{"empty version", &PublishFile{Publisher: "acme"}, "0.0.7"},
	} {
		tpl := &Template{Revision: 7, Publish: tc.pub}
		if got := tpl.PublishVersion(); got != tc.want {
			t.Errorf("%s: got %q want %q", tc.name, got, tc.want)
		}
	}
}

func TestLoadJobMemory(t *testing.T) {
	yes, no := true, false
	cases := []struct {
		name, fm string
		want     *bool
		bad      bool
	}{
		{"true", "memory: true\n", &yes, false},
		{"false", "memory: false\n", &no, false},
		{"absent", "", nil, false},
		{"bad", "memory: yes please\n", nil, true},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			fsys := fstest.MapFS{
				"TEMPLATE.md":   {Data: []byte("---\ntitle: T\n---\n")},
				"jobs/a/JOB.md": {Data: []byte("---\ntitle: A\n" + c.fm + "---\n\nGo.\n")},
			}
			tpl, err := LoadFS(fsys, "t")
			if c.bad {
				var inv *InvalidError
				if !errors.As(err, &inv) || inv.Issues.Err().Path != "jobs/a/JOB.md:memory" || inv.Issues.Err().Message != "memory must be true or false" {
					t.Fatalf("err = %v", err)
				}
				return
			}
			if err != nil || len(tpl.Jobs) != 1 {
				t.Fatalf("load: %v", err)
			}
			if got := tpl.Jobs[0].Memory; !reflect.DeepEqual(got, c.want) {
				t.Fatalf("memory = %v, want %v", got, c.want)
			}
			b, _ := json.Marshal(tpl.Jobs[0])
			if has := strings.Contains(string(b), `"memory"`); has != (c.want != nil) {
				t.Fatalf("json = %s", b)
			}
		})
	}
}

func TestPatchJob(t *testing.T) {
	e := newEnv(t)
	ctx := context.Background()
	tg := Target{Source: SourceWorkspace, WorkspaceID: e.ws, Name: "t"}
	e.write(e.wsTpl("t", FileTemplate), basicTpl)
	e.write(e.wsTpl("t", "jobs/a/JOB.md"), "---\ntitle: A\nharness: claude\nmemory: true\n---\n\nOld prompt.\n")
	cur, err := e.svc.Resolve(ctx, e.ws, "t")
	if err != nil {
		t.Fatal(err)
	}
	updated := e.count("template.updated")
	got, err := e.svc.PatchJob(ctx, tg, "a", JobPatchOpts{Fields: map[string]any{"harness": map[string]any{"model": "opus"}, "memory": nil}, IfMatch: cur.Hash})
	if err != nil {
		t.Fatal(err)
	}
	j := got.JobNamed("a")
	if j.Harness.Name != "claude" || j.Harness.Model != "opus" || j.Memory != nil || j.Prompt != "Old prompt." {
		t.Fatalf("job = %+v", j)
	}
	if got.Revision != cur.Revision+1 || e.count("template.updated") != updated+1 {
		t.Fatalf("revision %d, events %d", got.Revision, e.count("template.updated")-updated)
	}
	prompt := "New prompt."
	if got, err = e.svc.PatchJob(ctx, tg, "a", JobPatchOpts{Prompt: &prompt}); err != nil || got.JobNamed("a").Prompt != "New prompt." || got.JobNamed("a").Harness.Model != "opus" {
		t.Fatalf("prompt: %+v %v", got, err)
	}
	before, _ := os.ReadFile(e.wsTpl("t", "jobs/a/JOB.md"))
	var inv *InvalidError
	if _, err := e.svc.PatchJob(ctx, tg, "a", JobPatchOpts{Fields: map[string]any{"memory": "lots"}}); !errors.As(err, &inv) {
		t.Fatalf("bad result: %v", err)
	}
	if after, _ := os.ReadFile(e.wsTpl("t", "jobs/a/JOB.md")); !bytes.Equal(before, after) {
		t.Fatal("a refused patch wrote the file")
	}
	if _, err := e.svc.PatchJob(ctx, tg, "a", JobPatchOpts{Fields: map[string]any{"title": "X"}, IfMatch: cur.Hash}); !errors.Is(err, ErrPrecondition) {
		t.Fatalf("stale If-Match: %v", err)
	}
	if _, err := e.svc.PatchJob(ctx, tg, "none", JobPatchOpts{Fields: map[string]any{"title": "X"}}); !errors.Is(err, ErrNotFound) {
		t.Fatalf("missing job: %v", err)
	}
	if _, err := e.svc.PatchJob(ctx, Target{Source: SourceOfficial, Name: "research"}, "a", JobPatchOpts{Fields: map[string]any{"title": "X"}}); !errors.Is(err, ErrReadOnly) {
		t.Fatalf("official: %v", err)
	}
}

func TestPatchExpandsScalarHarness(t *testing.T) {
	e := newEnv(t)
	ctx := context.Background()
	tg := Target{Source: SourceWorkspace, WorkspaceID: e.ws, Name: "t"}
	e.write(e.wsTpl("t", FileTemplate), "---\ntitle: T\ndefaults:\n  harness: claude\n---\n")
	got, err := e.svc.Patch(ctx, tg, PatchOpts{Fields: map[string]any{"defaults": map[string]any{"harness": map[string]any{"effort": "high"}}}})
	if err != nil {
		t.Fatal(err)
	}
	if h := got.Defaults.Harness; h.Name != "claude" || h.Effort != "high" {
		t.Fatalf("harness = %+v", h)
	}
	got, err = e.svc.Patch(ctx, tg, PatchOpts{Fields: map[string]any{"defaults": map[string]any{"harness": map[string]any{"name": "codex", "effort": nil}}}})
	if err != nil || got.Defaults.Harness.Name != "codex" || got.Defaults.Harness.Effort != "" {
		t.Fatalf("switch: %+v %v", got.Defaults.Harness, err)
	}
}
