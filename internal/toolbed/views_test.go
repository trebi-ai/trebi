package toolbed

import (
	"errors"
	"path/filepath"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	atb "github.com/trebi-ai/agent-toolbed"
	"github.com/trebi-ai/trebi/internal/runs"
)

// TestViewCacheOneBuild: launches of one key wait for one build, an error is
// not kept, and the view expires after viewTTL.
func TestViewCacheOneBuild(t *testing.T) {
	t.Parallel()
	now := time.Unix(0, 0)
	c := newViewCache(func() time.Time { return now })
	var builds atomic.Int32
	release := make(chan struct{})
	build := func() (string, error) {
		builds.Add(1)
		<-release
		return "/views/a", nil
	}
	var wg sync.WaitGroup
	for range 8 {
		wg.Go(func() {
			if dir, err := c.get("k", build); err != nil || dir != "/views/a" {
				t.Errorf("get = %q, %v", dir, err)
			}
		})
	}
	for builds.Load() == 0 {
		time.Sleep(time.Millisecond)
	}
	close(release)
	wg.Wait()
	if n := builds.Load(); n != 1 {
		t.Fatalf("builds = %d, want 1", n)
	}

	fail := func() (string, error) { builds.Add(1); return "", errors.New("list failed") }
	if _, err := c.get("e", fail); err == nil {
		t.Fatal("want the build error")
	}
	if _, err := c.get("e", fail); err == nil || builds.Load() != 3 {
		t.Fatalf("an error was kept: builds %d", builds.Load())
	}

	now = now.Add(viewTTL)
	if _, err := c.get("k", build); err != nil || builds.Load() != 4 {
		t.Fatalf("expired view not built again: builds %d err %v", builds.Load(), err)
	}
}

// TestResolveToolsAppendKeepsView: a second launch uses the view of the
// first, and a change to the needs makes a new one.
func TestResolveToolsAppendKeepsView(t *testing.T) {
	t.Parallel()
	f := newFixture(t)
	f.svc.opts.Strict = false
	writeFile(t, filepath.Join(f.ws["ws1"], atb.RepoFileName), "needs: [jq]\n")
	n := runs.ToolNeeds{RunID: "r1", WorkspaceID: "ws1"}
	for range 2 {
		if v, err := f.svc.ResolveTools(t.Context(), n); err != nil || v.Dir != "/views/jq" {
			t.Fatalf("view = %+v, err %v", v, err)
		}
	}
	if len(f.bed.opens) != 1 {
		t.Fatalf("opens = %d, want 1", len(f.bed.opens))
	}
	if _, err := f.svc.AddNeed(t.Context(), "ws1", "ffmpeg"); err != nil {
		t.Fatal(err)
	}
	opens := len(f.bed.opens)
	if v, err := f.svc.ResolveTools(t.Context(), n); err != nil || v.Dir == "/views/jq" || len(f.bed.opens) != opens+1 {
		t.Fatalf("view = %+v, opens %d, err %v", v, len(f.bed.opens), err)
	}
}
