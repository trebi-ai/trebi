package skills

import (
	"context"
	"os"
	"path/filepath"
	"slices"
	"testing"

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

func (p *fakePlacer) SkillHarnesses(context.Context) (map[tbh.ID]bool, error) {
	return map[tbh.ID]bool{}, nil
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
