package harness

import (
	"os"
	"path/filepath"
	"strings"
)

// Origin is one harness file or folder of this machine that holds an item.
type Origin struct {
	Kind string `json:"kind"` // user
	Tool string `json:"tool"`
	Path string `json:"path"`
	Key  string `json:"key"`
}

// MachineSkill is a skill in the skill folders of the harnesses.
type MachineSkill struct {
	Name    string
	Dir     string // the folder with the real SKILL.md
	Origins []Origin
}

func skillPointerTarget(md []byte) string {
	s := strings.TrimSpace(string(md))
	if !strings.HasPrefix(s, "@") || strings.Contains(s, "\n") {
		return ""
	}
	return strings.TrimSpace(strings.TrimPrefix(s, "@"))
}

// ResolveSkillDir returns dir, or the directory a one-line @path SKILL.md points at.
func ResolveSkillDir(dir, userHome string) string {
	b, err := os.ReadFile(filepath.Join(dir, "SKILL.md"))
	if err != nil {
		return dir
	}
	tgt := skillPointerTarget(b)
	if tgt == "" {
		return dir
	}
	resolved, _, ok := resolveSkillPointer(dir, tgt, userHome)
	if !ok {
		return dir
	}
	return resolved
}

// ReadSkillMD reads SKILL.md, following a one-line @path pointer under userHome.
func ReadSkillMD(dir, userHome string) []byte {
	b, err := os.ReadFile(filepath.Join(dir, "SKILL.md"))
	if err != nil {
		return nil
	}
	for i := 0; i < 4; i++ {
		tgt := skillPointerTarget(b)
		if tgt == "" {
			return b
		}
		nextDir, mdPath, ok := resolveSkillPointer(dir, tgt, userHome)
		if !ok {
			return b
		}
		next, err := os.ReadFile(mdPath)
		if err != nil {
			return b
		}
		dir, b = nextDir, next
	}
	return b
}

func resolveSkillPointer(fromDir, target, userHome string) (dir, mdPath string, ok bool) {
	if userHome == "" || target == "" {
		return "", "", false
	}
	if strings.HasPrefix(target, "~/") {
		target = filepath.Join(userHome, strings.TrimPrefix(target, "~/"))
	} else if !filepath.IsAbs(target) {
		target = filepath.Join(fromDir, target)
	}
	target = filepath.Clean(target)
	rel, err := filepath.Rel(filepath.Clean(userHome), target)
	if err != nil || !filepath.IsLocal(rel) {
		return "", "", false
	}
	st, err := os.Stat(target)
	if err != nil || st.IsDir() {
		return "", "", false
	}
	return filepath.Dir(target), target, true
}
