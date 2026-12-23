package skills_test

import (
	"context"
	"encoding/json"
	"errors"
	"maps"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"testing/fstest"
	"time"

	tbh "github.com/trebi-ai/agent-toolbed/harness"
	"github.com/trebi-ai/trebi/internal/home"
	"github.com/trebi-ai/trebi/internal/skills"
	"github.com/trebi-ai/trebi/internal/store"
	"github.com/trebi-ai/trebi/internal/storetest"
)

func TestSkillCRUDAndProjection(t *testing.T) {
	dir := t.TempDir()
	home.SetBase(dir)
	_ = home.EnsureDirs()
	st, err := storetest.OpenPath(filepath.Join(dir, "t.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer st.Close()
	svc := skills.New(st)
	ctx := context.Background()

	sk, err := svc.Create(ctx, skills.CreateOpts{Ref: skills.GlobalRef("demo-skill"), SkillMD: "# Demo\n\n- bin: sh\n", Provenance: skills.ProvenanceLocal})
	if err != nil {
		t.Fatal(err)
	}
	if sk.Name != "demo-skill" || sk.Hash == "" {
		t.Fatalf("%+v", sk)
	}
	if len(sk.Requires) != 1 || !sk.Requires[0].Satisfied {
		t.Fatalf("requires=%+v", sk.Requires)
	}

	list, err := svc.List(ctx, skills.ListOpts{})
	if err != nil || len(list) != 1 {
		t.Fatalf("list=%v err=%v", list, err)
	}

	got, err := svc.Get(ctx, skills.GlobalRef("demo-skill"), true)
	if err != nil || got.SkillMD == "" {
		t.Fatalf("%v %v", got, err)
	}

	_, err = svc.Update(ctx, skills.GlobalRef("demo-skill"), "# Demo v2\n", got.Hash, nil)
	if err != nil {
		t.Fatal(err)
	}

	proj, err := svc.ProjectForRun(ctx, skills.RunScope{}, []string{"demo-skill"}, nil)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := os.Lstat(filepath.Join(proj, "demo-skill")); err != nil {
		t.Fatal(err)
	}

	if err := svc.Delete(ctx, skills.GlobalRef("demo-skill")); err != nil {
		t.Fatal(err)
	}
	list, _ = svc.List(ctx, skills.ListOpts{})
	if len(list) != 0 {
		t.Fatalf("after delete: %v", list)
	}
}

// fakeSkillsPlacer keeps the links of each skill by name. harnesses is the
// installed harnesses of SkillHarnesses, and harnessesErr makes that call fail.
type fakeSkillsPlacer struct {
	placed       map[string][]tbh.ID
	harnesses    []tbh.ID
	harnessesErr error
	calls        []string
}

func (p *fakeSkillsPlacer) PlaceSkill(_ context.Context, name, _ string, harnesses []tbh.ID) error {
	if p.placed == nil {
		p.placed = map[string][]tbh.ID{}
	}
	p.placed[name] = slices.Clone(harnesses)
	p.calls = append(p.calls, "place:"+name)
	return nil
}

func (p *fakeSkillsPlacer) UnplaceSkill(_ context.Context, name string) error {
	delete(p.placed, name)
	p.calls = append(p.calls, "unplace:"+name)
	return nil
}

func (p *fakeSkillsPlacer) SkillPlacement(_ context.Context, name string) (map[tbh.ID]bool, error) {
	out := map[tbh.ID]bool{}
	for _, h := range p.placed[name] {
		out[h] = true
	}
	return out, nil
}

func (p *fakeSkillsPlacer) SkillHarnesses(context.Context) (map[tbh.ID]bool, error) {
	out := map[tbh.ID]bool{}
	for _, h := range p.harnesses {
		out[h] = true
	}
	return out, p.harnessesErr
}

type fakeToolbedSource struct{ list []skills.ExternalSkill }

func (f fakeToolbedSource) ExternalSkills(context.Context) ([]skills.ExternalSkill, error) {
	return f.list, nil
}

// fakeUsage is a usage source. It gives fixed counts or an error, and it
// keeps the start of the window of each read.
type fakeUsage struct {
	counts map[string]int
	err    error
	sinces []time.Time
}

func (f *fakeUsage) SkillRuns(_ context.Context, since time.Time) (map[string]int, error) {
	f.sinces = append(f.sinces, since)
	return f.counts, f.err
}

func TestToolbedSkillSource(t *testing.T) {
	dir := t.TempDir()
	home.SetBase(dir)
	_ = home.EnsureDirs()
	st, err := storetest.OpenPath(filepath.Join(dir, "t.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer st.Close()
	skillDir := filepath.Join(t.TempDir(), "notes")
	if err := os.MkdirAll(skillDir, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(skillDir, "SKILL.md"), []byte("---\nname: notes\ndescription: Notes from toolbed\n---\n# Notes\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	svc := skills.New(st).WithToolbed(fakeToolbedSource{list: []skills.ExternalSkill{
		{Name: "notes", Dir: skillDir, Source: "local:" + skillDir, Layer: "yours", Hash: "h1", Version: "1.0.0"},
	}})
	ctx := context.Background()
	list, err := svc.List(ctx, skills.ListOpts{})
	if err != nil || len(list) != 1 {
		t.Fatalf("list=%v err=%v", list, err)
	}
	if list[0].Name != "notes" || list[0].Provenance != skills.ProvenanceToolbed || list[0].Description != "Notes from toolbed" {
		t.Fatalf("row %+v", list[0])
	}
	resolved, err := svc.Resolve(ctx, skills.RunScope{})
	if err != nil {
		t.Fatal(err)
	}
	for _, r := range resolved {
		if r.Name == "notes" && r.Used {
			t.Fatalf("toolbed skill reached the global run set: %+v", r)
		}
	}
	if _, err := svc.Update(ctx, skills.GlobalRef("notes"), "# no\n", "", nil); !errors.Is(err, skills.ErrToolbed) {
		t.Fatalf("update toolbed: %v", err)
	}
}

// TestSkillGetListsEachHarness: a global skill has one harness key for each
// harness with a skill folder. Only the links of the skill are on.
func TestSkillGetListsEachHarness(t *testing.T) {
	each := map[string]bool{}
	for _, id := range tbh.IDs() {
		each[string(id)] = false
	}
	for _, tc := range []struct {
		name   string
		placer *fakeSkillsPlacer
		want   map[string]bool
	}{
		{"a new skill has each harness off",
			&fakeSkillsPlacer{harnesses: []tbh.ID{tbh.Claude, tbh.Codex, tbh.Pi}},
			map[string]bool{"claude": false, "codex": false, "pi": false}},
		{"a link to a harness outside the list keeps its key",
			&fakeSkillsPlacer{harnesses: []tbh.ID{tbh.Claude}, placed: map[string][]tbh.ID{"fresh": {tbh.Codex, tbh.Pi}}},
			map[string]bool{"claude": false, "codex": true, "pi": true}},
		{"a failed list gives each harness of tbh.IDs",
			&fakeSkillsPlacer{harnessesErr: errors.New("no bed")},
			each},
	} {
		t.Run(tc.name, func(t *testing.T) {
			svc, _ := newCacheEnv(t)
			svc.WithPlacer(tc.placer)
			sk, err := svc.Create(t.Context(), skills.CreateOpts{Ref: skills.GlobalRef("fresh"), SkillMD: "# Fresh\n"})
			if err != nil {
				t.Fatal(err)
			}
			if !maps.Equal(sk.Harnesses, tc.want) {
				t.Fatalf("harnesses %v, want %v", sk.Harnesses, tc.want)
			}
		})
	}
}

// TestUpdateOneHarnessKeepsOthers: a change to one harness keeps the links
// of the other harnesses.
func TestUpdateOneHarnessKeepsOthers(t *testing.T) {
	svc, _ := newCacheEnv(t)
	p := &fakeSkillsPlacer{harnesses: []tbh.ID{tbh.Claude, tbh.Codex, tbh.Pi}, placed: map[string][]tbh.ID{"deploy": {tbh.Codex}}}
	svc.WithPlacer(p)
	ref := skills.GlobalRef("deploy")
	if _, err := svc.Create(t.Context(), skills.CreateOpts{Ref: ref, SkillMD: "# Deploy\n"}); err != nil {
		t.Fatal(err)
	}
	if _, err := svc.Update(t.Context(), ref, "", "", map[string]bool{"claude": true}); err != nil {
		t.Fatal(err)
	}
	if got := p.placed["deploy"]; !slices.Equal(got, []tbh.ID{tbh.Claude, tbh.Codex}) {
		t.Fatalf("placed %v, want [claude codex]", got)
	}
	want := map[string]bool{"claude": true, "codex": true, "pi": false}
	if sk := getSkill(t, svc, ref); !maps.Equal(sk.Harnesses, want) {
		t.Fatalf("harnesses %v, want %v", sk.Harnesses, want)
	}
}

// TestUpdateLastHarnessOffRemoves: a change that turns the last harness off
// gives the placer an empty list. The placer then removes the links, and the
// page keeps one switch for each harness.
func TestUpdateLastHarnessOffRemoves(t *testing.T) {
	svc, _ := newCacheEnv(t)
	p := &fakeSkillsPlacer{harnesses: []tbh.ID{tbh.Claude, tbh.Codex}, placed: map[string][]tbh.ID{"deploy": {tbh.Claude}}}
	svc.WithPlacer(p)
	ref := skills.GlobalRef("deploy")
	if _, err := svc.Create(t.Context(), skills.CreateOpts{Ref: ref, SkillMD: "# Deploy\n"}); err != nil {
		t.Fatal(err)
	}
	if _, err := svc.Update(t.Context(), ref, "", "", map[string]bool{"claude": false}); err != nil {
		t.Fatal(err)
	}
	if got := p.placed["deploy"]; len(got) != 0 {
		t.Fatalf("placed %v, want an empty list", got)
	}
	if len(p.calls) != 1 || p.calls[0] != "place:deploy" {
		t.Fatalf("calls %v, want one place", p.calls)
	}
	want := map[string]bool{"claude": false, "codex": false}
	if sk := getSkill(t, svc, ref); !maps.Equal(sk.Harnesses, want) {
		t.Fatalf("harnesses %v, want %v", sk.Harnesses, want)
	}
}

func TestInheritedSkipsToolbedLinks(t *testing.T) {
	dir := t.TempDir()
	home.SetBase(filepath.Join(dir, ".trebi"))
	_ = home.EnsureDirs()
	st, err := storetest.OpenPath(filepath.Join(dir, ".trebi", "t.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer st.Close()
	t.Setenv("HOME", dir)
	t.Setenv("TREBI_HOME", filepath.Join(dir, ".trebi"))
	user := t.TempDir()
	t.Setenv("HOME", user)
	toolbedSkill := filepath.Join(home.ToolbedDir(), "skills", "notes")
	if err := os.MkdirAll(toolbedSkill, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(toolbedSkill, "SKILL.md"), []byte("# Notes\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	userSkills := filepath.Join(user, ".claude", "skills")
	if err := os.MkdirAll(userSkills, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(toolbedSkill, filepath.Join(userSkills, "notes")); err != nil {
		t.Fatal(err)
	}
	svc := skills.New(st).WithUserHome(user)
	list, err := svc.List(context.Background(), skills.ListOpts{})
	if err != nil {
		t.Fatal(err)
	}
	for _, sk := range list {
		if sk.Name == "notes" {
			t.Fatalf("toolbed link listed as inherited: %+v", sk)
		}
	}
}

func TestSkills_InheritedUnionAndGuard(t *testing.T) {
	dir := t.TempDir()
	home.SetBase(dir)
	_ = home.EnsureDirs()
	st, err := storetest.OpenPath(filepath.Join(dir, "t.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer st.Close()
	svc := skills.New(st)
	ctx := context.Background()

	user := t.TempDir()
	claude := filepath.Join(user, ".claude", "skills", "sling")
	if err := os.MkdirAll(claude, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(claude, "SKILL.md"), []byte("# Sling\n\nInherited.\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	svc.WithUserHome(user)

	list, err := svc.List(ctx, skills.ListOpts{})
	if err != nil || len(list) != 1 {
		t.Fatalf("list=%v err=%v", list, err)
	}
	row := list[0]
	if row.Name != "sling" || row.Provenance != skills.ProvenanceInherited {
		t.Fatalf("row %+v", row)
	}
	if len(row.Origins) != 1 || row.Origins[0].Tool != "claude" {
		t.Fatalf("origins %+v", row.Origins)
	}
	got, err := svc.Get(ctx, skills.GlobalRef("sling"), true)
	if err != nil {
		t.Fatal(err)
	}
	if got.SkillMD == "" || got.Path != claude {
		t.Fatalf("get %+v", got)
	}
	if _, err := svc.Update(ctx, skills.GlobalRef("sling"), "# no\n", "", nil); !errors.Is(err, skills.ErrInherited) {
		t.Fatalf("update inherited: %v", err)
	}
	if err := svc.Delete(ctx, skills.GlobalRef("sling")); !errors.Is(err, skills.ErrInherited) {
		t.Fatalf("delete inherited: %v", err)
	}
	if _, _, err := svc.Refresh(ctx, skills.GlobalRef("sling")); !errors.Is(err, skills.ErrInherited) {
		t.Fatalf("refresh inherited: %v", err)
	}

	sk, err := svc.Create(ctx, skills.CreateOpts{Ref: skills.GlobalRef("local-one"), SkillMD: "# Local\n", Provenance: skills.ProvenanceLocal})
	if err != nil {
		t.Fatal(err)
	}
	if sk.Provenance != skills.ProvenanceLocal {
		t.Fatalf("managed %+v", sk)
	}
	list, err = svc.List(ctx, skills.ListOpts{})
	if err != nil || len(list) != 2 {
		t.Fatalf("managed+inherited %d %v", len(list), list)
	}

	// Same name as inherited becomes one managed row with origins attached.
	if _, err := svc.Create(ctx, skills.CreateOpts{Ref: skills.GlobalRef("sling"), SkillMD: "# Managed sling\n", Provenance: skills.ProvenanceLocal}); err != nil {
		t.Fatal(err)
	}
	list, err = svc.List(ctx, skills.ListOpts{})
	if err != nil || len(list) != 2 {
		t.Fatalf("merged %d %v", len(list), list)
	}
	var merged *skills.Skill
	for i := range list {
		if list[i].Name == "sling" {
			merged = &list[i]
		}
	}
	if merged == nil || merged.Provenance != skills.ProvenanceLocal || len(merged.Origins) != 1 {
		t.Fatalf("want merged managed+origins, got %+v", merged)
	}
}

func TestSkills_InheritedPointerFollows(t *testing.T) {
	dir := t.TempDir()
	home.SetBase(dir)
	_ = home.EnsureDirs()
	st, err := storetest.OpenPath(filepath.Join(dir, "t.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer st.Close()
	svc := skills.New(st)
	ctx := context.Background()

	user := t.TempDir()
	realDir := filepath.Join(user, ".agents", "skills", "sling-api-specs")
	if err := os.MkdirAll(realDir, 0o755); err != nil {
		t.Fatal(err)
	}
	body := "# API Specifications\n\nReal body.\n"
	if err := os.WriteFile(filepath.Join(realDir, "SKILL.md"), []byte(body), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(realDir, "AUTHENTICATION.md"), []byte("auth\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	ptrDir := filepath.Join(user, ".claude", "skills", "sling-api-specs")
	if err := os.MkdirAll(ptrDir, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(ptrDir, "SKILL.md"), []byte("@"+filepath.Join(realDir, "SKILL.md")+"\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	svc.WithUserHome(user)

	got, err := svc.Get(ctx, skills.GlobalRef("sling-api-specs"), true)
	if err != nil {
		t.Fatal(err)
	}
	if got.Provenance != skills.ProvenanceInherited || got.Path != realDir {
		t.Fatalf("got %+v", got)
	}
	if got.SkillMD != body {
		t.Fatalf("skill_md %q", got.SkillMD)
	}
	if len(got.Origins) != 2 {
		t.Fatalf("origins %+v", got.Origins)
	}
}

// TestSyncConnectorSkillRoot proves a skill at the connector root copies only
// SKILL.md and the skill folders, and a skill sub-folder copies whole.
func TestSyncConnectorSkillRoot(t *testing.T) {
	dir := t.TempDir()
	home.SetBase(dir)
	_ = home.EnsureDirs()
	st, err := storetest.OpenPath(filepath.Join(dir, "t.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer st.Close()
	svc := skills.New(st)
	src := t.TempDir()
	for name, body := range map[string]string{
		"SKILL.md": "---\nname: vitally\ndescription: x\n---\n# Vitally\n", "main.go": "package main\n",
		"go.mod": "module x\n", "trebi-connector.yaml": "name: vitally\n",
		"references/api.md": "# API\n", "scripts/run.sh": "#!/bin/sh\n", "internal/x.go": "package x\n",
	} {
		if err := os.MkdirAll(filepath.Dir(filepath.Join(src, name)), 0o700); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(filepath.Join(src, name), []byte(body), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	for _, tc := range []struct {
		root bool
		want []string
	}{
		{true, []string{"SKILL.md", "references", "scripts"}},
		{false, []string{"SKILL.md", "go.mod", "internal", "main.go", "references", "scripts", "trebi-connector.yaml"}},
	} {
		if _, err := svc.SyncConnectorSkill(context.Background(), "vitally", src, "vitally", tc.root); err != nil {
			t.Fatal(err)
		}
		ents, err := os.ReadDir(filepath.Join(home.SkillsDir(), "vitally"))
		if err != nil {
			t.Fatal(err)
		}
		var got []string
		for _, e := range ents {
			got = append(got, e.Name())
		}
		if !slices.Equal(got, tc.want) {
			t.Fatalf("root=%v: copied %v, want %v", tc.root, got, tc.want)
		}
	}
}

// builtinFiles are two texts of a builtin skill: the first one, and one with a changed SKILL.md and one more file.
var builtinFiles = []map[string]string{
	{"SKILL.md": "---\nname: trebi-apps\ndescription: The rules of an app.\n---\n# Rules\n"},
	{"SKILL.md": "---\nname: trebi-apps\ndescription: The rules of any app.\n---\n# Rules\n", "references/rules.md": "# Rules\n"},
}

// TestSyncBuiltinSkill proves the sync of a skill that Trebi ships: the first sync writes the folder and the row, the same files write nothing, new files replace the folder, and a person can archive the skill but not change it.
func TestSyncBuiltinSkill(t *testing.T) {
	svc, st := newCacheEnv(t)
	ctx := context.Background()
	ref := skills.GlobalRef("trebi-apps")
	dir := filepath.Join(home.SkillsDir(), "trebi-apps")
	row := func() (prov, kind, updated string) {
		t.Helper()
		if err := st.DB().QueryRow(`SELECT provenance, source_kind, updated_at FROM skill_index WHERE ref=?`, ref.String()).Scan(&prov, &kind, &updated); err != nil {
			t.Fatal(err)
		}
		return prov, kind, updated
	}

	// The first sync writes the folder and the row, and emits skill.created.
	sk, err := svc.SyncBuiltinSkill(ctx, "trebi-apps", builtinSource(builtinFiles[0]))
	if err != nil {
		t.Fatal(err)
	}
	if sk.Provenance != skills.ProvenanceBuiltin || sk.Scope != skills.ScopeGlobal || sk.Path != dir || sk.Description != "The rules of an app." {
		t.Fatalf("the skill: %+v", sk)
	}
	if sk.Source == nil || sk.Source.Kind != "builtin" {
		t.Fatalf("the source of the skill: %+v", sk.Source)
	}
	if got := readMD(t, dir); got != builtinFiles[0]["SKILL.md"] {
		t.Fatalf("SKILL.md: %q", got)
	}
	if prov, kind, _ := row(); prov != "builtin" || kind != "builtin" {
		t.Fatalf("the row: provenance %q, source kind %q", prov, kind)
	}
	if got := skillTopics(t, st, ref); !slices.Equal(got, []string{"skill.created"}) {
		t.Fatalf("the events: %v", got)
	}
	if _, err := os.Stat(dir + ".sync"); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("the temp folder stays: %v", err)
	}

	// A second sync with the same files emits nothing and writes no row.
	_, _, before := row()
	if _, err := svc.SyncBuiltinSkill(ctx, "trebi-apps", builtinSource(builtinFiles[0])); err != nil {
		t.Fatal(err)
	}
	if got := skillTopics(t, st, ref); !slices.Equal(got, []string{"skill.created"}) {
		t.Fatalf("a sync with the same files emitted %v", got)
	}
	if _, _, after := row(); after != before {
		t.Fatalf("the row moved from %q to %q", before, after)
	}

	// A changed file replaces the folder and emits skill.updated.
	if _, err := svc.SyncBuiltinSkill(ctx, "trebi-apps", builtinSource(builtinFiles[1])); err != nil {
		t.Fatal(err)
	}
	if got := readMD(t, dir); got != builtinFiles[1]["SKILL.md"] {
		t.Fatalf("SKILL.md: %q", got)
	}
	if body, err := os.ReadFile(filepath.Join(dir, "references", "rules.md")); err != nil || string(body) != "# Rules\n" {
		t.Fatalf("the new file: %q %v", body, err)
	}
	if got := skillTopics(t, st, ref); !slices.Equal(got, []string{"skill.created", "skill.updated"}) {
		t.Fatalf("the events: %v", got)
	}

	// A person can archive the skill. A sync with a changed file keeps the archive.
	at := time.Date(2026, 12, 19, 9, 0, 0, 0, time.UTC)
	if sk, err := svc.Archive(ctx, ref, "", at); err != nil || sk.ArchivedAt != "2026-12-19T09:00:00Z" {
		t.Fatalf("archive: %+v %v", sk, err)
	}
	third := map[string]string{"SKILL.md": strings.Replace(builtinFiles[1]["SKILL.md"], "# Rules", "# The rules", 1)}
	sk, err = svc.SyncBuiltinSkill(ctx, "trebi-apps", builtinSource(third))
	if err != nil {
		t.Fatal(err)
	}
	if sk.ArchivedAt != "2026-12-19T09:00:00Z" {
		t.Fatalf("the sync removed the archive: %+v", sk)
	}
	if md := readMD(t, dir); !strings.Contains(md, "archived_at: 2026-12-19T09:00:00Z") || !strings.Contains(md, "# The rules") {
		t.Fatalf("SKILL.md after the sync: %q", md)
	}
	// The same files after the archive emit nothing: the archive keys are part of the comparison.
	events := skillTopics(t, st, ref)
	if _, err := svc.SyncBuiltinSkill(ctx, "trebi-apps", builtinSource(third)); err != nil {
		t.Fatal(err)
	}
	if got := skillTopics(t, st, ref); !slices.Equal(got, events) {
		t.Fatalf("a sync with the same files emitted %v", got)
	}
	// An archived skill leaves the runs, and a person can unarchive it.
	list, err := svc.List(ctx, skills.ListOpts{})
	if err != nil || len(list) != 0 {
		t.Fatalf("an archived skill is in the list: %v %v", list, err)
	}
	if sk, err := svc.Unarchive(ctx, ref, ""); err != nil || sk.ArchivedAt != "" {
		t.Fatalf("unarchive: %+v %v", sk, err)
	}
	if md := readMD(t, dir); strings.Contains(md, "archived_at") {
		t.Fatalf("SKILL.md keeps the archive keys: %q", md)
	}

	// A person cannot change the skill or delete it. Each write gives ErrBuiltin, and the folder stays.
	cur := getSkill(t, svc, ref)
	target := skills.Target{Scope: skills.ScopeWorkspace, Owner: "ws"}
	for name, write := range map[string]func() error{
		"update":  func() error { _, err := svc.Update(ctx, ref, "# Mine\n", cur.Hash, nil); return err },
		"delete":  func() error { return svc.Delete(ctx, ref) },
		"refresh": func() error { _, _, err := svc.Refresh(ctx, ref); return err },
		"move":    func() error { _, err := svc.Move(ctx, ref, target, skills.MoveOpts{}); return err },
		"guard":   func() error { return svc.GuardMutate(ctx, ref) },
	} {
		if err := write(); !errors.Is(err, skills.ErrBuiltin) {
			t.Errorf("%s: %v, want ErrBuiltin", name, err)
		}
	}
	if got := readMD(t, dir); got != third["SKILL.md"] {
		t.Fatalf("a write changed SKILL.md: %q", got)
	}
}

// TestSyncBuiltinSkillRefused proves that the sync gives up a name that another owner holds, and that a row lost does not give the skill away.
func TestSyncBuiltinSkillRefused(t *testing.T) {
	ctx := context.Background()
	ref := skills.GlobalRef("trebi-apps")
	// builtinDir is the folder of the skill in the Trebi home of this test.
	builtinDir := func() string { return filepath.Join(home.SkillsDir(), "trebi-apps") }
	for name, hold := range map[string]func(t *testing.T, svc *skills.Service){
		"a person": func(t *testing.T, svc *skills.Service) {
			if _, err := svc.Create(ctx, skills.CreateOpts{Ref: ref, SkillMD: "# Mine\n"}); err != nil {
				t.Fatal(err)
			}
		},
		"an agent": func(t *testing.T, svc *skills.Service) {
			if _, err := svc.Create(ctx, skills.CreateOpts{Ref: ref, SkillMD: "# Mine\n", Provenance: skills.ProvenanceAgent}); err != nil {
				t.Fatal(err)
			}
		},
		"a connector": func(t *testing.T, svc *skills.Service) {
			if _, err := svc.AddConnectorSkill(ctx, "trebi-apps", "# Plane\n", "plane"); err != nil {
				t.Fatal(err)
			}
		},
		"a file copy with no row": func(t *testing.T, _ *skills.Service) {
			writeFile(t, filepath.Join(builtinDir(), "SKILL.md"), "# Mine\n")
		},
	} {
		t.Run(name, func(t *testing.T) {
			svc, st := newCacheEnv(t)
			hold(t, svc)
			before, events := readMD(t, builtinDir()), skillTopics(t, st, ref)
			if _, err := svc.SyncBuiltinSkill(ctx, "trebi-apps", builtinSource(builtinFiles[0])); !errors.Is(err, skills.ErrExists) {
				t.Fatalf("the sync: %v, want ErrExists", err)
			}
			if got := readMD(t, builtinDir()); got != before {
				t.Fatalf("the sync changed the skill: %q", got)
			}
			if got := skillTopics(t, st, ref); !slices.Equal(got, events) {
				t.Fatalf("the sync emitted %v", got)
			}
		})
	}

	// A folder of the builtin skill that lost its row is still ours: the sync writes the row again.
	svc, st := newCacheEnv(t)
	if _, err := svc.SyncBuiltinSkill(ctx, "trebi-apps", builtinSource(builtinFiles[0])); err != nil {
		t.Fatal(err)
	}
	if _, err := st.DB().Exec(`DELETE FROM skill_index WHERE ref=?`, ref.String()); err != nil {
		t.Fatal(err)
	}
	if sk, err := svc.SyncBuiltinSkill(ctx, "trebi-apps", builtinSource(builtinFiles[0])); err != nil || sk.Provenance != skills.ProvenanceBuiltin {
		t.Fatalf("the sync on a folder without its row: %+v %v", sk, err)
	}
	if got := skillTopics(t, st, ref); !slices.Equal(got, []string{"skill.created", "skill.created"}) {
		t.Fatalf("the events: %v", got)
	}

	// A source with no SKILL.md makes no skill.
	svc, _ = newCacheEnv(t)
	if _, err := svc.SyncBuiltinSkill(ctx, "trebi-apps", builtinSource(map[string]string{"references/rules.md": "# Rules\n"})); err == nil {
		t.Fatal("a source with no SKILL.md gave no error")
	}
	if _, err := os.Stat(builtinDir()); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("the sync wrote a folder: %v", err)
	}

	// The provenance builtin is not for a create: Trebi writes it, so a person could not change the skill after.
	svc, _ = newCacheEnv(t)
	if _, err := svc.Create(ctx, skills.CreateOpts{Ref: ref, SkillMD: "# Mine\n", Provenance: skills.ProvenanceBuiltin}); err == nil {
		t.Fatal("a create with the provenance builtin gave no error")
	}
	if _, err := os.Stat(builtinDir()); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("the create wrote a folder: %v", err)
	}
}

// TestSkillCacheOutsideEdit: an edit on disk with no service call shows in
// the next read.
func TestSkillCacheOutsideEdit(t *testing.T) {
	ref := skills.GlobalRef("demo")
	for _, tc := range []struct {
		name  string
		edit  func(t *testing.T, dir string)
		check func(t *testing.T, svc *skills.Service, before *skills.Skill)
	}{
		{"script edit in place", func(t *testing.T, dir string) {
			t.Helper()
			writeFile(t, filepath.Join(dir, "scripts", "run.sh"), "echo two\n")
		}, func(t *testing.T, svc *skills.Service, before *skills.Skill) {
			t.Helper()
			if got := getSkill(t, svc, ref); got.Hash == before.Hash {
				t.Fatal("hash did not move")
			}
		}},
		{"new script", func(t *testing.T, dir string) {
			t.Helper()
			writeFile(t, filepath.Join(dir, "scripts", "new.py"), "print()\n")
		}, func(t *testing.T, svc *skills.Service, _ *skills.Skill) {
			t.Helper()
			if got := getSkill(t, svc, ref); !slices.Contains(got.Scripts, filepath.Join("scripts", "new.py")) {
				t.Fatalf("scripts %v", got.Scripts)
			}
		}},
		{"description edit", func(t *testing.T, dir string) {
			t.Helper()
			writeFile(t, filepath.Join(dir, "SKILL.md"), "---\ndescription: Two\n---\n# Demo\n")
		}, func(t *testing.T, svc *skills.Service, _ *skills.Skill) {
			t.Helper()
			if got := getSkill(t, svc, ref); got.Description != "Two" {
				t.Fatalf("description %q", got.Description)
			}
		}},
		{"new folder", func(t *testing.T, _ string) {
			t.Helper()
			writeFile(t, filepath.Join(home.SkillsDir(), "other", "SKILL.md"), "# Other\n")
		}, func(t *testing.T, svc *skills.Service, _ *skills.Skill) {
			t.Helper()
			if got := listNames(t, svc); !slices.Equal(got, []string{"demo", "other"}) {
				t.Fatalf("list %v", got)
			}
		}},
		{"folder removed", func(t *testing.T, dir string) {
			t.Helper()
			if err := os.RemoveAll(dir); err != nil {
				t.Fatal(err)
			}
		}, func(t *testing.T, svc *skills.Service, _ *skills.Skill) {
			t.Helper()
			if got := listNames(t, svc); len(got) != 0 {
				t.Fatalf("list %v", got)
			}
			if _, err := svc.Get(context.Background(), ref, false); err == nil {
				t.Fatal("get of a removed skill gave no error")
			}
		}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			svc, _ := newCacheEnv(t)
			sk, err := svc.Create(context.Background(), skills.CreateOpts{Ref: ref, SkillMD: "---\ndescription: One\n---\n# Demo\n"})
			if err != nil {
				t.Fatal(err)
			}
			writeFile(t, filepath.Join(sk.Path, "scripts", "run.sh"), "echo one\n")
			ageTree(t, sk.Path)
			before := getSkill(t, svc, ref)
			tc.edit(t, sk.Path)
			tc.check(t, svc, before)
		})
	}
}

// TestSkillCacheServiceWrites: each write through the service shows at once.
func TestSkillCacheServiceWrites(t *testing.T) {
	svc, _ := newCacheEnv(t)
	ctx := context.Background()
	ref := skills.GlobalRef("demo")
	sk, err := svc.Create(ctx, skills.CreateOpts{Ref: ref, SkillMD: "# One\n"})
	if err != nil {
		t.Fatal(err)
	}
	ageTree(t, sk.Path)
	cur := getSkill(t, svc, ref)
	if _, err := svc.Update(ctx, ref, "# Two\n", cur.Hash, nil); err != nil {
		t.Fatal(err)
	}
	if got, _ := svc.Get(ctx, ref, true); got.SkillMD != "# Two\n" || got.Hash == cur.Hash {
		t.Fatalf("after update %+v", got)
	}
	ageTree(t, sk.Path)
	if _, err := svc.Archive(ctx, ref, "", time.Now()); err != nil {
		t.Fatal(err)
	}
	if got := getSkill(t, svc, ref); got.ArchivedAt == "" {
		t.Fatal("archive did not show")
	}
	ageTree(t, sk.Path)
	if _, err := svc.Unarchive(ctx, ref, ""); err != nil {
		t.Fatal(err)
	}
	if got := getSkill(t, svc, ref); got.ArchivedAt != "" {
		t.Fatal("unarchive did not show")
	}
	if err := svc.Delete(ctx, ref); err != nil {
		t.Fatal(err)
	}
	if got := listNames(t, svc); len(got) != 0 {
		t.Fatalf("after delete %v", got)
	}
}

// TestListWritesIndexOnlyOnChange: a List with no change writes no index row.
func TestListWritesIndexOnlyOnChange(t *testing.T) {
	svc, st := newCacheEnv(t)
	ctx := context.Background()
	ref := skills.GlobalRef("demo")
	sk, err := svc.Create(ctx, skills.CreateOpts{Ref: ref, SkillMD: "# One\n"})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := st.DB().Exec(`UPDATE skill_index SET updated_at='mark' WHERE ref=?`, ref.String()); err != nil {
		t.Fatal(err)
	}
	updated := func() string {
		t.Helper()
		var at string
		if err := st.DB().QueryRow(`SELECT updated_at FROM skill_index WHERE ref=?`, ref.String()).Scan(&at); err != nil {
			t.Fatal(err)
		}
		return at
	}
	listNames(t, svc)
	listNames(t, svc)
	if got := updated(); got != "mark" {
		t.Fatalf("list with no change wrote the row: %q", got)
	}
	writeFile(t, filepath.Join(sk.Path, "SKILL.md"), "# Two, longer\n")
	listNames(t, svc)
	if got := updated(); got == "mark" {
		t.Fatal("list after an edit did not write the row")
	}
}

// TestSnapshotListDoesNotAlias: one filter does not change what a second
// filter of the same snapshot sees.
func TestSnapshotListDoesNotAlias(t *testing.T) {
	svc, _ := newCacheEnv(t)
	ctx := context.Background()
	for _, n := range []string{"one", "two"} {
		if _, err := svc.Create(ctx, skills.CreateOpts{Ref: skills.GlobalRef(n), SkillMD: "# s\n"}); err != nil {
			t.Fatal(err)
		}
	}
	if _, err := svc.Archive(ctx, skills.GlobalRef("one"), "", time.Now()); err != nil {
		t.Fatal(err)
	}
	sn, err := svc.Snapshot(ctx)
	if err != nil {
		t.Fatal(err)
	}
	if got := sn.List(skills.ListOpts{}); len(got) != 1 || got[0].Name != "two" {
		t.Fatalf("live %v", got)
	}
	if got := sn.List(skills.ListOpts{Archived: skills.ArchivedAll}); len(got) != 2 {
		t.Fatalf("all %v", got)
	}
}

// TestListUsed30dFromUsage proves that used_30d comes from the usage source,
// by ref: one read for a list, the same count on one skill, 0 with no
// source, and a list that still answers when the source fails.
func TestListUsed30dFromUsage(t *testing.T) {
	e := newArchiveEnv(t)
	deploy := skills.Ref{Scope: skills.ScopeWorkspace, Owner: "ws", Name: "deploy"}
	e.create(t, skills.GlobalRef("acme"), "# Acme\n")
	e.create(t, skills.GlobalRef("beta"), "# Beta\n")
	e.create(t, deploy, "# Deploy\n")
	want := map[string]int{"global/acme": 3, "global/beta": 0, deploy.String(): 5}
	usage := &fakeUsage{counts: map[string]int{"global/acme": 3, deploy.String(): 5, "global/gone": 9}}
	e.svc.WithUsage(usage)

	// One List reads the source one time, over the last 30 days.
	list, err := e.svc.List(e.ctx, skills.ListOpts{})
	if err != nil {
		t.Fatal(err)
	}
	got := map[string]int{}
	for _, sk := range list {
		got[sk.Ref] = sk.Used30d
	}
	if !maps.Equal(got, want) {
		t.Fatalf("used_30d by ref: %v, want %v", got, want)
	}
	if len(usage.sinces) != 1 {
		t.Fatalf("List read the source %d times", len(usage.sinces))
	}
	if d := time.Since(usage.sinces[0]); d < 30*24*time.Hour-time.Minute || d > 30*24*time.Hour+time.Minute {
		t.Fatalf("the window of the read is %v, want 30 days", d)
	}
	// The wire field is used_30d. A count of 0 stays out.
	body, err := json.Marshal(list)
	if err != nil {
		t.Fatal(err)
	}
	for _, part := range []string{`"used_30d":3`, `"used_30d":5`} {
		if !strings.Contains(string(body), part) {
			t.Fatalf("the wire has no %s: %s", part, body)
		}
	}
	if strings.Contains(string(body), `"used_30d":0`) {
		t.Fatalf("a count of 0 is on the wire: %s", body)
	}

	// One skill gives the same count.
	for _, tc := range []struct {
		ref  skills.Ref
		want int
	}{{skills.GlobalRef("acme"), 3}, {skills.GlobalRef("beta"), 0}, {deploy, 5}} {
		if got := getSkill(t, e.svc, tc.ref).Used30d; got != tc.want {
			t.Fatalf("Get(%s).used_30d = %d, want %d", tc.ref, got, tc.want)
		}
	}
	// No source and a failed source leave the count at 0. The list still answers.
	atZero := func(step string) {
		t.Helper()
		list, err := e.svc.List(e.ctx, skills.ListOpts{})
		if err != nil || len(list) != len(want) {
			t.Fatalf("%s: the list is %v, err %v", step, list, err)
		}
		for _, sk := range list {
			if sk.Used30d != 0 {
				t.Fatalf("%s: %s has used_30d %d", step, sk.Ref, sk.Used30d)
			}
		}
		if got := getSkill(t, e.svc, skills.GlobalRef("acme")).Used30d; got != 0 {
			t.Fatalf("%s: Get gives used_30d %d", step, got)
		}
	}
	e.svc.WithUsage(nil)
	atZero("no source")
	failed := &fakeUsage{err: errors.New("no runs")}
	e.svc.WithUsage(failed)
	atZero("a failed source")
	if len(failed.sinces) == 0 {
		t.Fatal("a failed source gave 0 and was never read")
	}

	// An inherited skill gets its count too.
	user := t.TempDir()
	writeFile(t, filepath.Join(user, ".claude", "skills", "sling", "SKILL.md"), "# Sling\n")
	e.svc.WithUserHome(user).WithUsage(&fakeUsage{counts: map[string]int{"global/sling": 2, "global/acme": 3}})
	if got := getSkill(t, e.svc, skills.GlobalRef("sling")); got.Used30d != 2 || got.Provenance != skills.ProvenanceInherited {
		t.Fatalf("the inherited skill: %+v", got)
	}
}

// TestWatchDirsGlobal: the watcher covers the global skills folder, and a
// path in it maps to its global skill.
func TestWatchDirsGlobal(t *testing.T) {
	svc, _ := newCacheEnv(t)
	ctx := context.Background()
	if _, err := svc.Create(ctx, skills.CreateOpts{Ref: skills.GlobalRef("demo"), SkillMD: "# s\n"}); err != nil {
		t.Fatal(err)
	}
	dirs := svc.WatchDirs(ctx)
	for _, want := range []string{home.SkillsDir(), filepath.Join(home.SkillsDir(), "demo")} {
		if !slices.Contains(dirs, want) {
			t.Fatalf("watch dirs %v miss %s", dirs, want)
		}
	}
	for _, p := range []string{filepath.Join(home.SkillsDir(), "demo", "SKILL.md"), filepath.Join(home.SkillsDir(), "demo", "scripts", "x.sh")} {
		if ref, ok := svc.RefFor(ctx, p); !ok || ref != skills.GlobalRef("demo") {
			t.Fatalf("RefFor(%s) = %v %v", p, ref, ok)
		}
	}
	if _, ok := svc.RefFor(ctx, filepath.Join(home.Base(), "other", "x")); ok {
		t.Fatal("RefFor mapped a path outside the skills folders")
	}
}

func writeFile(t *testing.T, path, body string) {
	t.Helper()
	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path, []byte(body), 0o644); err != nil {
		t.Fatal(err)
	}
}

func getSkill(t *testing.T, svc *skills.Service, ref skills.Ref) *skills.Skill {
	t.Helper()
	sk, err := svc.Get(context.Background(), ref, false)
	if err != nil {
		t.Fatal(err)
	}
	return sk
}

func listNames(t *testing.T, svc *skills.Service) []string {
	t.Helper()
	list, err := svc.List(context.Background(), skills.ListOpts{})
	if err != nil {
		t.Fatal(err)
	}
	var out []string
	for _, sk := range list {
		out = append(out, sk.Name)
	}
	slices.Sort(out)
	return out
}

func newCacheEnv(t *testing.T) (*skills.Service, *store.Store) {
	t.Helper()
	dir := t.TempDir()
	home.SetBase(dir)
	_ = home.EnsureDirs()
	st, err := storetest.OpenPath(filepath.Join(dir, "t.db"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { st.Close() })
	return skills.New(st), st
}

// ageTree moves every mtime under dir one hour back, so the cache trusts it.
func ageTree(t *testing.T, dir string) {
	t.Helper()
	at := time.Now().Add(-time.Hour)
	err := filepath.Walk(dir, func(p string, _ os.FileInfo, err error) error {
		if err != nil {
			return err
		}
		return os.Chtimes(p, at, at)
	})
	if err != nil {
		t.Fatal(err)
	}
}

// builtinSource is a folder of a builtin skill as a file system.
func builtinSource(files map[string]string) fstest.MapFS {
	fsys := fstest.MapFS{}
	for p, body := range files {
		fsys[p] = &fstest.MapFile{Data: []byte(body)}
	}
	return fsys
}

// skillTopics lists the topics that the bus holds for ref, oldest first.
func skillTopics(t *testing.T, st *store.Store, ref skills.Ref) []string {
	t.Helper()
	evs, err := st.ListBus(context.Background(), 0, []string{"skill.created", "skill.updated", "skill.deleted", "skill.moved"}, 500)
	if err != nil {
		t.Fatal(err)
	}
	var out []string
	for _, ev := range evs {
		if ev.ID == ref.String() {
			out = append(out, ev.Topic)
		}
	}
	return out
}
