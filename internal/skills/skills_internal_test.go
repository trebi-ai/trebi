package skills

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"slices"
	"testing"
	"time"

	tbh "github.com/trebi-ai/agent-toolbed/harness"
	"github.com/trebi-ai/trebi/internal/home"
	"github.com/trebi-ai/trebi/internal/storetest"
)

type placerCall struct {
	method    string
	name      string
	dir       string
	harnesses []tbh.ID
}

type fakePlacer struct {
	calls     []placerCall
	placement map[tbh.ID]bool
	harnesses []tbh.ID
}

func (p *fakePlacer) PlaceSkill(_ context.Context, name, dir string, harnesses []tbh.ID) error {
	p.calls = append(p.calls, placerCall{method: "place", name: name, dir: dir, harnesses: slices.Clone(harnesses)})
	p.placement = map[tbh.ID]bool{}
	for _, h := range harnesses {
		p.placement[h] = true
	}
	return nil
}

func (p *fakePlacer) UnplaceSkill(_ context.Context, name string) error {
	p.calls = append(p.calls, placerCall{method: "unplace", name: name})
	p.placement = map[tbh.ID]bool{}
	return nil
}

func (p *fakePlacer) SkillPlacement(context.Context, string) (map[tbh.ID]bool, error) {
	out := map[tbh.ID]bool{}
	for h, on := range p.placement {
		out[h] = on
	}
	return out, nil
}

func (p *fakePlacer) SkillHarnesses(context.Context) ([]tbh.ID, error) { return p.harnesses, nil }

type fakeOwners struct{ dir string }

func (o fakeOwners) SkillOwner(_ context.Context, scope Scope, id string) (Owner, error) {
	if scope == ScopeGlobal {
		return Owner{Kind: ScopeGlobal}, nil
	}
	return Owner{Kind: scope, ID: id, Name: id, Dir: filepath.Join(o.dir, id)}, nil
}

func (o fakeOwners) SkillOwners(context.Context) ([]Owner, error) { return nil, nil }

func TestSkillUpdateUsesPlacer(t *testing.T) {
	svc, _ := newProjectionService(t)
	ctx := context.Background()
	owners := fakeOwners{dir: t.TempDir()}
	svc.WithOwners(owners)
	p := &fakePlacer{}
	svc.WithPlacer(p)
	ref := GlobalRef("foo")
	if _, err := svc.Create(ctx, CreateOpts{Ref: ref, SkillMD: "# Foo\n", Provenance: ProvenanceLocal}); err != nil {
		t.Fatal(err)
	}
	if _, err := svc.Update(ctx, ref, "", "", map[string]bool{"claude": true, "codex": true}); err != nil {
		t.Fatal(err)
	}
	if len(p.calls) != 1 || p.calls[0].method != "place" || p.calls[0].name != "foo" ||
		!slices.Equal(p.calls[0].harnesses, []tbh.ID{tbh.Claude, tbh.Codex}) ||
		p.calls[0].dir != filepath.Join(home.SkillsDir(), "foo") {
		t.Fatalf("place calls = %+v", p.calls)
	}
	if _, err := svc.Archive(ctx, ref, "", time.Now()); err != nil {
		t.Fatal(err)
	}
	if len(p.calls) != 2 || p.calls[1].method != "unplace" {
		t.Fatalf("archive calls = %+v", p.calls)
	}
	if _, err := svc.Unarchive(ctx, ref, ""); err != nil {
		t.Fatal(err)
	}
	if len(p.calls) != 3 || p.calls[2].method != "place" || !slices.Equal(p.calls[2].harnesses, []tbh.ID{tbh.Claude, tbh.Codex}) {
		t.Fatalf("unarchive calls = %+v", p.calls)
	}
	if err := svc.Delete(ctx, ref); err != nil {
		t.Fatal(err)
	}
	if len(p.calls) != 4 || p.calls[3].method != "unplace" {
		t.Fatalf("delete calls = %+v", p.calls)
	}

	ref2 := GlobalRef("bar")
	if _, err := svc.Create(ctx, CreateOpts{Ref: ref2, SkillMD: "# Bar\n", Provenance: ProvenanceLocal}); err != nil {
		t.Fatal(err)
	}
	if _, err := svc.Move(ctx, ref2, Target{Scope: ScopeWorkspace, Owner: "ws"}, MoveOpts{}); err != nil {
		t.Fatal(err)
	}
	if len(p.calls) != 5 || p.calls[4].method != "unplace" || p.calls[4].name != "bar" {
		t.Fatalf("move calls = %+v", p.calls)
	}
}

func TestSkillUpdateWithoutPlacerFails(t *testing.T) {
	svc, _ := newProjectionService(t)
	ctx := context.Background()
	ref := GlobalRef("ready")
	if _, err := svc.Create(ctx, CreateOpts{Ref: ref, SkillMD: "# Ready\n", Provenance: ProvenanceLocal}); err != nil {
		t.Fatal(err)
	}
	if _, err := svc.Update(ctx, ref, "", "", map[string]bool{"claude": true}); !errors.Is(err, ErrToolsNotReady) {
		t.Fatalf("err = %v, want ErrToolsNotReady", err)
	}
}

// TestMergeHarnesses: the change of a request goes on top of the links that
// are placed. An unknown name is skipped, and the output is sorted with no
// duplicate.
func TestMergeHarnesses(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name   string
		placed map[tbh.ID]bool
		change map[string]bool
		want   []tbh.ID
	}{
		{"a change adds a harness", map[tbh.ID]bool{tbh.Codex: true}, map[string]bool{"claude": true}, []tbh.ID{tbh.Claude, tbh.Codex}},
		{"a change turns one harness off", map[tbh.ID]bool{tbh.Claude: true, tbh.Codex: true}, map[string]bool{"claude": false}, []tbh.ID{tbh.Codex}},
		{"an off harness stays off", map[tbh.ID]bool{tbh.Pi: false}, map[string]bool{"claude": true}, []tbh.ID{tbh.Claude}},
		{"an unknown name is skipped", map[tbh.ID]bool{tbh.Codex: true}, map[string]bool{"gemini": true, "bogus": true}, []tbh.ID{tbh.Codex}},
		{"the output is sorted", nil, map[string]bool{"pi": true, "claude-desktop": true, "codex": true, "claude": true},
			[]tbh.ID{tbh.Claude, tbh.ClaudeDesktop, tbh.Codex, tbh.Pi}},
		{"a harness in both is one entry", map[tbh.ID]bool{tbh.Claude: true}, map[string]bool{"claude": true}, []tbh.ID{tbh.Claude}},
		{"the last harness off gives an empty list", map[tbh.ID]bool{tbh.Claude: true}, map[string]bool{"claude": false}, nil},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			if got := mergeHarnesses(tc.placed, tc.change); !slices.Equal(got, tc.want) {
				t.Fatalf("mergeHarnesses(%v, %v) = %v, want %v", tc.placed, tc.change, got, tc.want)
			}
		})
	}
}

func TestDeleteSkillKeepsUserEntry(t *testing.T) {
	svc, userHome := newProjectionService(t)
	ctx := context.Background()
	p := &fakePlacer{}
	svc.WithPlacer(p)
	ref := GlobalRef("foo")
	if _, err := svc.Create(ctx, CreateOpts{Ref: ref, SkillMD: "# Foo\n", Provenance: ProvenanceLocal}); err != nil {
		t.Fatal(err)
	}
	shared := filepath.Join(userHome, ".claude", "skills")
	elsewhere := filepath.Join(userHome, "elsewhere")
	if err := os.MkdirAll(elsewhere, 0o755); err != nil {
		t.Fatal(err)
	}
	userLink := filepath.Join(shared, "foo")
	if err := os.Symlink(elsewhere, userLink); err != nil {
		t.Fatal(err)
	}
	if err := svc.Delete(ctx, ref); err != nil {
		t.Fatal(err)
	}
	if target, err := os.Readlink(userLink); err != nil || target != elsewhere {
		t.Fatalf("user link changed: target %q err %v", target, err)
	}
}

func TestSetFrontmatterKey(t *testing.T) {
	t.Parallel()
	cases := []struct{ name, md, key, value, want string }{
		{"add to frontmatter", "---\ndescription: x\n---\n# T\n", "archived_at", "2026", "---\ndescription: x\narchived_at: 2026\n---\n# T\n"},
		{"replace", "---\narchived_at: old\ndescription: x\n---\n# T\n", "archived_at", "new", "---\ndescription: x\narchived_at: new\n---\n# T\n"},
		{"remove", "---\ndescription: x\narchived_at: old\n---\n# T\n", "archived_at", "", "---\ndescription: x\n---\n# T\n"},
		{"remove last key drops the block", "---\narchived_at: old\n---\n# T\n", "archived_at", "", "# T\n"},
		{"no frontmatter adds one", "# T\n", "archived_at", "2026", "---\narchived_at: 2026\n---\n# T\n"},
		{"no frontmatter, remove", "# T\n", "archived_at", "", "# T\n"},
		{"indented key stays", "---\nmetadata:\n  archived_at: x\n---\n# T\n", "archived_at", "", "---\nmetadata:\n  archived_at: x\n---\n# T\n"},
		{"time value", "---\nname: a\n---\nbody\n", "archived_at", "2026-11-18T09:00:00Z", "---\nname: a\narchived_at: 2026-11-18T09:00:00Z\n---\nbody\n"},
	}
	for _, c := range cases {
		if got := setFrontmatterKey(c.md, c.key, c.value); got != c.want {
			t.Errorf("%s:\n got %q\nwant %q", c.name, got, c.want)
		}
	}
}

func TestKeepArchiveKeys(t *testing.T) {
	t.Parallel()
	old := "---\narchived_at: T\narchived_links: claude\n---\n# Old\n"
	if got := keepArchiveKeys(old, "# New\n"); got != "---\narchived_at: T\narchived_links: claude\n---\n# New\n" {
		t.Fatalf("got %q", got)
	}
	// The new text wins when it names the key.
	if got := keepArchiveKeys(old, "---\narchived_at: U\n---\n# New\n"); got != "---\narchived_at: U\narchived_links: claude\n---\n# New\n" {
		t.Fatalf("got %q", got)
	}
}

func TestFrontmatter(t *testing.T) {
	t.Parallel()
	cases := []struct {
		name, md, key, want string
	}{
		{"plain", "---\ndescription: Query logs\n---\n# T\n", "description", "Query logs"},
		{"quoted", "---\ndescription: \"Query: logs\"\n---\n", "description", "Query: logs"},
		{"folded", "---\nname: axiom\ndescription: >\n  Query logs\n  and traces.\n---\n", "description", "Query logs and traces."},
		{"folded strip", "---\ndescription: >-\n  Query logs\n---\n", "description", "Query logs"},
		{"literal", "---\ndescription: |\n  Line one\n  Line two\n---\n", "description", "Line one\nLine two"},
		{"not yaml", "---\ndescription: Use when: the user asks\nname: x\n---\n", "description", "Use when: the user asks"},
		{"not yaml folded", "---\nname: a: b\ndescription: >\n  Query logs\n  and traces.\n---\n", "description", "Query logs and traces."},
		{"nested key does not leak", "---\nmetadata:\n  version: 2\n---\n", "version", ""},
		{"number stays as written", "---\nversion: 1.10\n---\n", "version", "1.10"},
		{"key in lower case", "---\nDescription: x\n---\n", "description", "x"},
		{"no front matter", "# T\n", "description", ""},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			meta, _ := frontmatter(tc.md)
			if got := meta[tc.key]; got != tc.want {
				t.Fatalf("%s = %q, want %q", tc.key, got, tc.want)
			}
		})
	}
}

func TestSkillDescription(t *testing.T) {
	t.Parallel()
	if got := skillDescription("---\ndescription: |\n  Line one\n  Line two\n---\n# T\n"); got != "Line one Line two" {
		t.Fatalf("got %q", got)
	}
	if got := skillDescription("---\nname: x\n---\n# Title\n"); got != "Title" {
		t.Fatalf("got %q", got)
	}
}

func newProjectionService(t *testing.T) (*Service, string) {
	t.Helper()
	root := t.TempDir()
	userHome := filepath.Join(root, "user")
	trebiHome := filepath.Join(userHome, ".trebi")
	userSkills := filepath.Join(userHome, ".claude", "skills")
	if err := os.MkdirAll(userSkills, 0o755); err != nil {
		t.Fatal(err)
	}
	t.Setenv("HOME", userHome)
	t.Setenv("TREBI_HOME", trebiHome)
	home.SetBase(trebiHome)
	t.Cleanup(func() { home.SetBase("") })
	if err := home.EnsureDirs(); err != nil {
		t.Fatal(err)
	}
	st, err := storetest.OpenPath(filepath.Join(trebiHome, "trebi.db"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { st.Close() })
	return New(st).WithUserHome(userHome), userHome
}
