package toolbed

import (
	"context"
	"errors"
	"fmt"
	"path/filepath"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	atb "github.com/trebi-ai/agent-toolbed"
	"github.com/trebi-ai/trebi/internal/runs"
	"github.com/trebi-ai/trebi/internal/waittest"
)

// TestViewCacheOneBuild: launches of one key wait for one build, an error is
// not kept, and an old view is used while one refresh runs.
func TestViewCacheOneBuild(t *testing.T) {
	t.Parallel()
	now := time.Unix(0, 0)
	c := newViewCache(func() time.Time { return now })
	var builds atomic.Int32
	var gone atomic.Bool
	usable := func(string) bool { return !gone.Load() }
	release := make(chan struct{})
	build := func(ctx context.Context) (string, error) {
		n := builds.Add(1)
		select {
		case <-release:
		case <-ctx.Done():
			return "", ctx.Err()
		}
		return fmt.Sprintf("/views/%d", n), nil
	}
	get := func(want string) {
		t.Helper()
		if dir, err := c.get("k", usable, build); err != nil || dir != want {
			t.Errorf("get = %q, %v, want %q", dir, err, want)
		}
	}
	var wg sync.WaitGroup
	for range 8 {
		wg.Go(func() { get("/views/1") })
	}
	waittest.Until(t, "the first build", func() bool { return builds.Load() == 1 })
	close(release)
	wg.Wait()
	if n := builds.Load(); n != 1 {
		t.Fatalf("builds = %d, want 1", n)
	}

	fail := func(context.Context) (string, error) { builds.Add(1); return "", errors.New("list failed") }
	for range 2 {
		if _, err := c.get("e", usable, fail); err == nil {
			t.Fatal("want the build error")
		}
	}
	if n := builds.Load(); n != 3 {
		t.Fatalf("an error was kept: builds %d", n)
	}

	// An old view comes back before its one refresh ends.
	release = make(chan struct{})
	now = now.Add(viewTTL)
	get("/views/1")
	get("/views/1")
	close(release)
	c.work.Wait()
	get("/views/4")

	// A failed refresh keeps the old view.
	now = now.Add(viewTTL)
	if dir, err := c.get("k", usable, fail); err != nil || dir != "/views/4" {
		t.Fatalf("get = %q, %v", dir, err)
	}
	c.work.Wait()
	now = now.Add(-viewTTL)
	get("/views/4")

	gone.Store(true)
	get("/views/6")
	gone.Store(false)
	c.clear()
	get("/views/7")

	// close ends a refresh that runs.
	release = make(chan struct{})
	now = now.Add(viewTTL)
	get("/views/7")
	c.close()
	get("/views/7")
	if n := builds.Load(); n != 8 {
		t.Fatalf("builds = %d, want 8", n)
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
	first := t.TempDir()
	f.bed.view = first
	for range 2 {
		if v, err := f.svc.ResolveTools(t.Context(), n); err != nil || v.Dir != first {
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
	f.bed.view = t.TempDir()
	if v, err := f.svc.ResolveTools(t.Context(), n); err != nil || v.Dir != f.bed.view || len(f.bed.opens) != opens+1 {
		t.Fatalf("view = %+v, opens %d, err %v", v, len(f.bed.opens), err)
	}
}
