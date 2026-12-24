package skills_test

import (
	"context"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	tbh "github.com/trebi-ai/agent-toolbed/harness"

	"github.com/trebi-ai/trebi/internal/home"
	"github.com/trebi-ai/trebi/internal/skills"
	"github.com/trebi-ai/trebi/internal/store"
	"github.com/trebi-ai/trebi/internal/storetest"
)

// fakeOwners serves one workspace, one agent, and one job from temp folders.
type fakeOwners struct{ list []skills.Owner }

func (f fakeOwners) SkillOwners(context.Context) ([]skills.Owner, error) { return f.list, nil }

func (f fakeOwners) SkillOwner(_ context.Context, scope skills.Scope, id string) (skills.Owner, error) {
	for _, o := range f.list {
		if o.Kind == scope && o.ID == id {
			return o, nil
		}
	}
	return skills.Owner{}, os.ErrNotExist
}

type archiveEnv struct {
	svc *skills.Service
	st  *store.Store
	ctx context.Context
}

func (e archiveEnv) create(t *testing.T, ref skills.Ref, md string) {
	t.Helper()
	if _, err := e.svc.Create(e.ctx, skills.CreateOpts{Ref: ref, SkillMD: md, Provenance: skills.ProvenanceLocal}); err != nil {
		t.Fatal(err)
	}
}

func (e archiveEnv) indexArchived(t *testing.T, ref skills.Ref) string {
	t.Helper()
	var at *string
	if err := e.st.DB().QueryRow(`SELECT archived_at FROM skill_index WHERE ref=?`, ref.String()).Scan(&at); err != nil {
		t.Fatal(err)
	}
	if at == nil {
		return ""
	}
	return *at
}

func TestSkillArchive(t *testing.T) {
	e := newArchiveEnv(t)
	ref := skills.GlobalRef("deploy")
	e.create(t, ref, "---\ndescription: Deploy\n---\n# Deploy\n")
	at := time.Date(2026, 11, 18, 9, 0, 0, 0, time.UTC)
	sk, err := e.svc.Archive(e.ctx, ref, "", at)
	if err != nil {
		t.Fatal(err)
	}
	if sk.ArchivedAt != "2026-11-18T09:00:00Z" || sk.Description != "Deploy" {
		t.Fatalf("skill %+v", sk)
	}
	if md := readMD(t, sk.Path); !strings.Contains(md, "archived_at: 2026-11-18T09:00:00Z\n") || !strings.Contains(md, "description: Deploy") {
		t.Fatalf("SKILL.md %q", md)
	}
	if got := e.indexArchived(t, ref); got != "2026-11-18T09:00:00Z" {
		t.Fatalf("index archived_at %q", got)
	}
	var attrs string
	if err := e.st.DB().QueryRow(`SELECT attrs_json FROM event_log WHERE topic='skill.updated' ORDER BY seq DESC LIMIT 1`).Scan(&attrs); err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(attrs, `"archived":"true"`) || !strings.Contains(attrs, "2026-11-18T09:00:00Z") {
		t.Fatalf("attrs %s", attrs)
	}
	// A second archive keeps the first time.
	sk, err = e.svc.Archive(e.ctx, ref, "", at.Add(time.Hour))
	if err != nil || sk.ArchivedAt != "2026-11-18T09:00:00Z" {
		t.Fatalf("second archive: %+v %v", sk, err)
	}
	sk, err = e.svc.Unarchive(e.ctx, ref, "")
	if err != nil || sk.ArchivedAt != "" {
		t.Fatalf("unarchive: %+v %v", sk, err)
	}
	if md := readMD(t, sk.Path); md != "---\ndescription: Deploy\n---\n# Deploy\n" {
		t.Fatalf("SKILL.md after unarchive %q", md)
	}
	if got := e.indexArchived(t, ref); got != "" {
		t.Fatalf("index archived_at %q", got)
	}
	if err := e.st.DB().QueryRow(`SELECT attrs_json FROM event_log WHERE topic='skill.updated' ORDER BY seq DESC LIMIT 1`).Scan(&attrs); err != nil || !strings.Contains(attrs, `"archived":"false"`) {
		t.Fatalf("attrs %s %v", attrs, err)
	}
}

func TestSkillArchiveGlobalLinks(t *testing.T) {
	e := newArchiveEnv(t)
	p := &fakeSkillsPlacer{}
	e.svc.WithPlacer(p)
	ref := skills.GlobalRef("deploy")
	e.create(t, ref, "# Deploy\n")
	if _, err := e.svc.Update(e.ctx, ref, "", "", map[string]bool{"claude": true, "codex": true}); err != nil {
		t.Fatal(err)
	}
	sk, err := e.svc.Archive(e.ctx, ref, "", time.Now())
	if err != nil {
		t.Fatal(err)
	}
	if len(p.placed["deploy"]) != 0 {
		t.Fatalf("links stay: %v", p.placed)
	}
	if md := readMD(t, sk.Path); !strings.Contains(md, "archived_links: claude,codex\n") {
		t.Fatalf("SKILL.md %q", md)
	}
	if sk.Harnesses["claude"] || sk.Harnesses["codex"] {
		t.Fatalf("harnesses %v", sk.Harnesses)
	}
	sk, err = e.svc.Unarchive(e.ctx, ref, "")
	if err != nil {
		t.Fatal(err)
	}
	if got := p.placed["deploy"]; len(got) != 2 || !slices.Contains(got, tbh.Claude) || !slices.Contains(got, tbh.Codex) {
		t.Fatalf("unarchive placed %v", got)
	}
	if md := readMD(t, sk.Path); strings.Contains(md, "archived") {
		t.Fatalf("keys stay: %q", md)
	}
}

func TestSkillRefreshKeepsArchived(t *testing.T) {
	e := newArchiveEnv(t)
	e.svc.WithPlacer(&fakeSkillsPlacer{})
	src := t.TempDir()
	if err := os.WriteFile(filepath.Join(src, "SKILL.md"), []byte("# Src\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	ref := skills.GlobalRef("synced")
	if _, err := e.svc.Create(e.ctx, skills.CreateOpts{Ref: ref, Source: &skills.Source{Kind: "folder", Path: src}}); err != nil {
		t.Fatal(err)
	}
	if _, err := e.svc.Update(e.ctx, ref, "", "", map[string]bool{"cursor": true}); err != nil {
		t.Fatal(err)
	}
	if _, err := e.svc.Archive(e.ctx, ref, "", time.Now()); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(src, "SKILL.md"), []byte("# Src v2\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	sk, updated, err := e.svc.Refresh(e.ctx, ref)
	if err != nil || !updated {
		t.Fatalf("refresh: updated=%v err=%v", updated, err)
	}
	md := readMD(t, sk.Path)
	if sk.ArchivedAt == "" || !strings.Contains(md, "archived_links: cursor") || !strings.Contains(md, "# Src v2") {
		t.Fatalf("skill %+v md %q", sk, md)
	}
	// A refresh with no change in the source is no change.
	if _, updated, err := e.svc.Refresh(e.ctx, ref); err != nil || updated {
		t.Fatalf("second refresh: updated=%v err=%v", updated, err)
	}
}

func TestResolveSkipsArchived(t *testing.T) {
	e := newArchiveEnv(t)
	e.create(t, skills.GlobalRef("deploy"), "# Global\n")
	narrow := skills.Ref{Scope: skills.ScopeJob, Owner: "job", Name: "deploy"}
	e.create(t, narrow, "# Job\n")
	rs := skills.RunScope{WorkspaceID: "ws", JobID: "job"}
	used := func() string {
		list, err := e.svc.Resolve(e.ctx, rs)
		if err != nil {
			t.Fatal(err)
		}
		var refs []string
		for _, r := range list {
			if r.Used {
				refs = append(refs, r.Ref)
			}
		}
		return strings.Join(refs, ",")
	}
	if got := used(); got != narrow.String() {
		t.Fatalf("before: %q", got)
	}
	if _, err := e.svc.Archive(e.ctx, narrow, "", time.Now()); err != nil {
		t.Fatal(err)
	}
	if got := used(); got != "global/deploy" {
		t.Fatalf("archived: %q", got)
	}
	dir, err := e.svc.ProjectForRun(e.ctx, rs, nil, nil)
	if err != nil {
		t.Fatal(err)
	}
	target, err := os.Readlink(filepath.Join(dir, "deploy"))
	if err != nil || target != filepath.Join(home.SkillsDir(), "deploy") {
		t.Fatalf("projected %q %v", target, err)
	}
	if _, err := e.svc.Unarchive(e.ctx, narrow, ""); err != nil {
		t.Fatal(err)
	}
	if got := used(); got != narrow.String() {
		t.Fatalf("after unarchive: %q", got)
	}
}

func newArchiveEnv(t *testing.T) archiveEnv {
	t.Helper()
	dir := t.TempDir()
	home.SetBase(dir)
	_ = home.EnsureDirs()
	st, err := storetest.OpenPath(filepath.Join(dir, "t.db"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { st.Close() })
	owners := fakeOwners{list: []skills.Owner{
		{Kind: skills.ScopeWorkspace, WorkspaceID: "ws", ID: "ws", Name: "ws", Dir: filepath.Join(dir, "ws")},
		{Kind: skills.ScopeAgent, WorkspaceID: "ws", ID: "agt", Name: "agents/a", Dir: filepath.Join(dir, "ws", "agents", "a")},
		{Kind: skills.ScopeJob, WorkspaceID: "ws", ID: "job", Name: "agents/a/j", AgentID: "agt", Dir: filepath.Join(dir, "ws", "agents", "a", "j")},
	}}
	return archiveEnv{svc: skills.New(st).WithOwners(owners), st: st, ctx: context.Background()}
}

func readMD(t *testing.T, dir string) string {
	t.Helper()
	b, err := os.ReadFile(filepath.Join(dir, "SKILL.md"))
	if err != nil {
		t.Fatal(err)
	}
	return string(b)
}

func TestResolveTemplateScopeOrder(t *testing.T) {
	e := newTemplateEnv(t)
	tpl := skills.Ref{Scope: skills.ScopeTemplate, Owner: "tpl_aaaaaaaaaa", Name: "deploy"}
	e.create(t, skills.GlobalRef("deploy"), "# G\n")
	e.create(t, skills.Ref{Scope: skills.ScopeWorkspace, Owner: "ws", Name: "deploy"}, "# W\n")
	e.create(t, tpl, "# T\n")
	used := func(rs skills.RunScope) string {
		list, err := e.svc.Resolve(e.ctx, rs)
		if err != nil {
			t.Fatal(err)
		}
		var refs []string
		for _, r := range list {
			if r.Used {
				refs = append(refs, r.Ref)
			}
		}
		return strings.Join(refs, ",")
	}
	// A job and an agent see the skills of their template, with no TemplateID in the scope.
	if got := used(skills.RunScope{WorkspaceID: "ws", JobID: "job"}); got != tpl.String() {
		t.Fatalf("job: %q", got)
	}
	if got := used(skills.RunScope{WorkspaceID: "ws", AgentID: "agt"}); got != tpl.String() {
		t.Fatalf("agent: %q", got)
	}
	agt := skills.Ref{Scope: skills.ScopeAgent, Owner: "agt", Name: "deploy"}
	e.create(t, agt, "# A\n")
	if got := used(skills.RunScope{WorkspaceID: "ws", JobID: "job"}); got != agt.String() {
		t.Fatalf("agent over template: %q", got)
	}
	job := skills.Ref{Scope: skills.ScopeJob, Owner: "job", Name: "deploy"}
	e.create(t, job, "# J\n")
	if got := used(skills.RunScope{WorkspaceID: "ws", JobID: "job"}); got != job.String() {
		t.Fatalf("job first: %q", got)
	}
	// Another agent with no template gets the workspace skill.
	if got := used(skills.RunScope{WorkspaceID: "ws"}); got != "workspace/ws/deploy" {
		t.Fatalf("no template: %q", got)
	}
}

func newTemplateEnv(t *testing.T) archiveEnv {
	t.Helper()
	dir := t.TempDir()
	home.SetBase(dir)
	_ = home.EnsureDirs()
	st, err := storetest.OpenPath(filepath.Join(dir, "t.db"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { st.Close() })
	owners := fakeOwners{list: []skills.Owner{
		{Kind: skills.ScopeWorkspace, WorkspaceID: "ws", ID: "ws", Name: "ws", Dir: filepath.Join(dir, "ws")},
		{Kind: skills.ScopeTemplate, WorkspaceID: "ws", ID: "tpl_aaaaaaaaaa", Name: "rep", Dir: filepath.Join(dir, "ws", "templates", "rep")},
		{Kind: skills.ScopeAgent, WorkspaceID: "ws", ID: "agt", Name: "a", TemplateID: "tpl_aaaaaaaaaa", Dir: filepath.Join(dir, "ws", "agents", "a")},
		{Kind: skills.ScopeJob, WorkspaceID: "ws", ID: "job", Name: "a/j", AgentID: "agt", TemplateID: "tpl_aaaaaaaaaa", Dir: filepath.Join(dir, "ws", "agents", "a", "j")},
	}}
	return archiveEnv{svc: skills.New(st).WithOwners(owners), st: st, ctx: context.Background()}
}
