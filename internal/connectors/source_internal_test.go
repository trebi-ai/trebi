package connectors

import (
	"strings"
	"testing"
	"time"

	"github.com/trebi-ai/trebi/internal/githublink"
)

// TestStagedCheckExpiry proves a check is reused only before it expires and
// only for its commit.
func TestStagedCheckExpiry(t *testing.T) {
	t.Parallel()
	now := time.Date(2026, 10, 12, 9, 0, 0, 0, time.UTC)
	sha := strings.Repeat("ab", 20)
	s := &Service{checks: map[string]staged{}, now: func() time.Time { return now }}
	s.checks["chk_1"] = staged{dir: t.TempDir(), check: SourceCheck{ID: "chk_1", Source: githublink.Source{Repo: "a/b", Commit: sha}, ExpiresAt: now.Add(checkTTL)}}
	if _, ok := s.stagedCheck("chk_1", sha); !ok {
		t.Fatal("a live check is not reused")
	}
	if _, ok := s.stagedCheck("chk_1", strings.Repeat("cd", 20)); ok {
		t.Fatal("a check of another commit is reused")
	}
	now = now.Add(checkTTL + time.Second)
	if _, ok := s.stagedCheck("chk_1", sha); ok {
		t.Fatal("an expired check is reused")
	}
}
