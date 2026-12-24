package followups_test

import (
	"context"
	"errors"
	"fmt"
	"path/filepath"
	"sync"
	"testing"
	"time"

	"github.com/trebi-ai/trebi/internal/followups"
	"github.com/trebi-ai/trebi/internal/store"
	"github.com/trebi-ai/trebi/internal/storetest"
)

type fixture struct {
	st  *store.Store
	svc *followups.Service
	now time.Time
}

func (f *fixture) add(t *testing.T, o followups.AddOpts) followups.FollowUp {
	t.Helper()
	if o.WorkspaceID == "" {
		o.WorkspaceID = "ws_1"
	}
	if o.AgentID == "" {
		o.AgentID = "ag_1"
	}
	if o.DueAt.IsZero() {
		o.DueAt = f.now.Add(time.Hour)
	}
	if o.Text == "" {
		o.Text = "check the release"
	}
	fu, err := f.svc.Add(context.Background(), o)
	if err != nil {
		t.Fatal(err)
	}
	return fu
}

func TestEditOnlyWaiting(t *testing.T) {
	t.Parallel()
	f := newFixture(t)
	ctx := context.Background()
	fu := f.add(t, followups.AddOpts{})
	newText := "updated text"
	due := f.now.Add(3 * time.Hour)
	got, err := f.svc.Edit(ctx, fu.ID, followups.EditOpts{Text: &newText, DueAt: &due, Revision: fu.Revision})
	if err != nil || got.Text != newText || !got.DueAt.Equal(due) || got.Revision != 2 {
		t.Fatalf("edit=%+v err=%v", got, err)
	}
	_, err = f.svc.Edit(ctx, fu.ID, followups.EditOpts{Text: &newText, Revision: fu.Revision})
	if !errors.Is(err, followups.ErrConflict) {
		t.Fatalf("stale revision err=%v", err)
	}
	if _, err := f.svc.Cancel(ctx, fu.ID); err != nil {
		t.Fatal(err)
	}
	_, err = f.svc.Edit(ctx, fu.ID, followups.EditOpts{Text: &newText})
	if !errors.Is(err, followups.ErrConflict) {
		t.Fatalf("done edit err=%v", err)
	}
}

func TestClaimDueOnce(t *testing.T) {
	t.Parallel()
	f := newFixture(t)
	ctx := context.Background()
	for i := 0; i < 5; i++ {
		f.add(t, followups.AddOpts{Text: fmt.Sprintf("item %d", i), DueAt: f.now.Add(time.Minute)})
	}
	due := f.now.Add(2 * time.Minute)
	var wg sync.WaitGroup
	got := make(chan string, 10)
	for i := 0; i < 2; i++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			list, err := f.svc.ClaimDue(ctx, due, 10)
			if err != nil {
				t.Errorf("claim: %v", err)
				return
			}
			for _, x := range list {
				got <- x.ID
			}
		}()
	}
	wg.Wait()
	close(got)
	seen := map[string]int{}
	for id := range got {
		seen[id]++
	}
	if len(seen) != 5 {
		t.Fatalf("claimed %d unique rows, want 5", len(seen))
	}
	for id, n := range seen {
		if n != 1 {
			t.Fatalf("row %s claimed %d times", id, n)
		}
	}
}

func newFixture(t *testing.T) *fixture {
	t.Helper()
	st, err := storetest.OpenPath(filepath.Join(t.TempDir(), "trebi.db"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = st.Close() })
	now := time.Date(2026, 12, 17, 15, 0, 0, 0, time.UTC)
	for _, q := range []string{
		`INSERT INTO workspaces (id, name, path, created_at, updated_at) VALUES ('ws_1', 'Home', '/tmp/home', 't', 't')`,
		`INSERT INTO workspaces (id, name, path, created_at, updated_at) VALUES ('ws_2', 'Other', '/tmp/other', 't', 't')`,
		`INSERT INTO job_index (id, workspace_id, name, path, kind, active, updated_at) VALUES ('ag_1', 'ws_1', 'ellis', 'agents/ellis/AGENT.md', 'agent', 1, 't')`,
		`INSERT INTO job_index (id, workspace_id, name, path, kind, active, updated_at) VALUES ('ag_2', 'ws_2', 'other', 'agents/other/AGENT.md', 'agent', 1, 't')`,
	} {
		if _, err := st.DB().Exec(q); err != nil {
			t.Fatal(err)
		}
	}
	svc := followups.New(st, followups.WithDefaultTimeZone(func() string { return "UTC" })).
		WithClock(func() time.Time { return now })
	return &fixture{st: st, svc: svc, now: now}
}
