package proposals_test

import (
	"strings"
	"testing"

	"github.com/trebi-ai/trebi/internal/proposals"
)

// TestUnifiedDiffFiles: the headers carry the given names, and UnifiedDiff
// keeps the headers of AGENT.md.
func TestUnifiedDiffFiles(t *testing.T) {
	t.Parallel()
	base := "---\nsteps:\n  - {id: dump, run: pg_dump}\n---\n"
	next := "---\nsteps:\n  - {id: dump, run: pg_dump -Fc}\n---\n"
	diff := proposals.UnifiedDiffFiles("JOB.md (before)", "JOB.md (after)", base, next)
	for _, want := range []string{"--- JOB.md (before)\n", "+++ JOB.md (after)\n", "-  - {id: dump, run: pg_dump}", "+  - {id: dump, run: pg_dump -Fc}"} {
		if !strings.Contains(diff, want) {
			t.Errorf("the diff lacks %q:\n%s", want, diff)
		}
	}
	old := proposals.UnifiedDiff(base, next)
	if !strings.Contains(old, "--- AGENT.md (reviewed)\n") || !strings.Contains(old, "+++ AGENT.md (proposed)\n") {
		t.Errorf("UnifiedDiff changed its headers:\n%s", old)
	}
	if added, removed := proposals.DiffStats(base, next); added != 1 || removed != 1 {
		t.Errorf("stats: added %d removed %d, want 1 and 1", added, removed)
	}
	if proposals.UnifiedDiffFiles("a", "b", base, base) != "" {
		t.Error("equal texts give a diff")
	}
}
