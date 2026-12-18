package skills

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"testing"

	"github.com/trebi-ai/trebi/internal/home"
	"github.com/trebi-ai/trebi/internal/store"
)

func TestProjectionRefusesSharedFolder(t *testing.T) {
	svc, userHome := newProjectionService(t)
	ctx := context.Background()
	ref := GlobalRef("shared")
	if _, err := svc.Create(ctx, CreateOpts{Ref: ref, SkillMD: "# Shared\n", Provenance: ProvenanceLocal}); err != nil {
		t.Fatal(err)
	}
	shared := filepath.Join(userHome, ".claude", "skills")
	linkHarnessSkills(t, "claude", shared)

	if _, err := svc.Update(ctx, ref, "", "", map[string]bool{"claude": true}); !errors.Is(err, ErrSharedFolder) {
		t.Fatalf("update shared folder: %v", err)
	}
	if _, err := os.Lstat(filepath.Join(shared, "shared")); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("user folder changed: %v", err)
	}
	if state := projectionState("shared"); state["claude"] {
		t.Fatalf("projection state marks shared folder on: %v", state)
	}
}

func TestDeleteKeepsUserEntry(t *testing.T) {
	svc, userHome := newProjectionService(t)
	ctx := context.Background()
	ref := GlobalRef("foo")
	if _, err := svc.Create(ctx, CreateOpts{Ref: ref, SkillMD: "# Foo\n", Provenance: ProvenanceLocal}); err != nil {
		t.Fatal(err)
	}
	shared := filepath.Join(userHome, ".claude", "skills")
	linkHarnessSkills(t, "claude", shared)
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

func TestProjectionInsideTrebiHome(t *testing.T) {
	svc, _ := newProjectionService(t)
	ctx := context.Background()
	ref := GlobalRef("plain")
	if _, err := svc.Create(ctx, CreateOpts{Ref: ref, SkillMD: "# Plain\n", Provenance: ProvenanceLocal}); err != nil {
		t.Fatal(err)
	}
	claudeDir := filepath.Join(home.HarnessDir("claude"), harnessSkillsDir("claude"))
	if err := os.MkdirAll(claudeDir, 0o755); err != nil {
		t.Fatal(err)
	}
	if _, err := svc.Update(ctx, ref, "", "", map[string]bool{"claude": true}); err != nil {
		t.Fatal(err)
	}
	link := filepath.Join(claudeDir, "plain")
	want := filepath.Join(home.SkillsDir(), "plain")
	if target, err := os.Readlink(link); err != nil || target != want {
		t.Fatalf("projection link: target %q want %q err %v", target, want, err)
	}
	if state := projectionState("plain"); !state["claude"] || state["codex"] {
		t.Fatalf("projection state: %v", state)
	}
	if _, err := svc.Update(ctx, ref, "", "", map[string]bool{"claude": false}); err != nil {
		t.Fatal(err)
	}
	if _, err := os.Lstat(link); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("projection link stays: %v", err)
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
	st, err := store.OpenPath(filepath.Join(trebiHome, "trebi.db"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { st.Close() })
	return New(st), userHome
}

func linkHarnessSkills(t *testing.T, harness, dir string) {
	t.Helper()
	link := filepath.Join(home.HarnessDir(harness), harnessSkillsDir(harness))
	if err := os.MkdirAll(filepath.Dir(link), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(dir, link); err != nil {
		t.Fatal(err)
	}
}
