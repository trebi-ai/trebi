package harness

import (
	"path/filepath"
	"testing"
)

func TestReadSkillMD_FollowsPointer(t *testing.T) {
	home := t.TempDir()
	real := filepath.Join(home, "repo", "sling")
	write(t, filepath.Join(real, "SKILL.md"), "# Real sling\n\nBody.\n")
	dir := filepath.Join(home, ".claude", "skills", "sling")
	write(t, filepath.Join(dir, "SKILL.md"), "@~/repo/sling/SKILL.md\n")
	if got := ResolveSkillDir(dir, home); got != real {
		t.Fatalf("dir %q", got)
	}
	if md := ReadSkillMD(dir, home); string(md) != "# Real sling\n\nBody.\n" {
		t.Fatalf("md %q", md)
	}
}

func TestReadSkillMD_RefusesEscape(t *testing.T) {
	home := t.TempDir()
	outside := t.TempDir()
	write(t, filepath.Join(outside, "secret.md"), "nope\n")
	dir := filepath.Join(home, ".claude", "skills", "x")
	ptr := "@" + filepath.Join(outside, "secret.md") + "\n"
	write(t, filepath.Join(dir, "SKILL.md"), ptr)
	md := ReadSkillMD(dir, home)
	if string(md) != ptr {
		t.Fatalf("want unfollowed pointer, got %q", md)
	}
	if ResolveSkillDir(dir, home) != dir {
		t.Fatalf("resolve escaped")
	}
}
