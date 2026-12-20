package followups_test

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"path/filepath"
	"strings"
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

func TestAddValidates(t *testing.T) {
	t.Parallel()
	f := newFixture(t)
	ctx := context.Background()
	cases := []struct {
		name string
		o    followups.AddOpts
		want error
	}{
		{"empty text", followups.AddOpts{WorkspaceID: "ws_1", AgentID: "ag_1", Text: "  ", DueAt: f.now.Add(time.Hour)}, followups.ErrInvalid},
		{"text too long", followups.AddOpts{WorkspaceID: "ws_1", AgentID: "ag_1", Text: strings.Repeat("x", 8001), DueAt: f.now.Add(time.Hour)}, followups.ErrInvalid},
		{"bad if_missed", followups.AddOpts{WorkspaceID: "ws_1", AgentID: "ag_1", Text: "x", DueAt: f.now.Add(time.Hour), IfMissed: "later"}, followups.ErrInvalid},
		{"bad session", followups.AddOpts{WorkspaceID: "ws_1", AgentID: "ag_1", Text: "x", DueAt: f.now.Add(time.Hour), Session: "same"}, followups.ErrInvalid},
		{"past due", followups.AddOpts{WorkspaceID: "ws_1", AgentID: "ag_1", Text: "x", DueAt: f.now.Add(-2 * time.Hour)}, followups.ErrInvalid},
		{"unknown agent", followups.AddOpts{WorkspaceID: "ws_1", AgentID: "ag_nope", Text: "x", DueAt: f.now.Add(time.Hour)}, followups.ErrNotFound},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			_, err := f.svc.Add(ctx, tc.o)
			if !errors.Is(err, tc.want) {
				t.Fatalf("err=%v, want %v", err, tc.want)
			}
		})
	}
}

func TestAddRecordsSource(t *testing.T) {
	t.Parallel()
	f := newFixture(t)
	due := f.now.Add(2 * time.Hour)
	src := followups.Source{Kind: "mcp", App: "claude-code", Session: "s1", Folder: "/tmp/project", RunID: "run_1", AgentID: "ag_1", ConversationID: "conv_1"}
	fu := f.add(t, followups.AddOpts{DueAt: due, TimeZone: "America/Sao_Paulo", IfMissed: followups.MissedSkip, Session: followups.SessionContinue, Source: src})
	if !strings.HasPrefix(fu.ID, "fu_") || fu.State != followups.StateWaiting || fu.Revision != 1 {
		t.Fatalf("follow-up %+v", fu)
	}
	if fu.Workspace != "Home" || fu.Agent != "ellis" || !fu.DueAt.Equal(due) || fu.TimeZone != "America/Sao_Paulo" ||
		fu.IfMissed != followups.MissedSkip || fu.Session != followups.SessionContinue {
		t.Fatalf("follow-up %+v", fu)
	}
	if fu.Source != src {
		t.Fatalf("source=%+v want %+v", fu.Source, src)
	}
	got, err := f.svc.Get(context.Background(), fu.ID)
	if err != nil || got.Source != src || !got.DueAt.Equal(due) {
		t.Fatalf("get=%+v err=%v", got, err)
	}
	b, _ := json.Marshal(got)
	for _, field := range []string{`"workspace_id":"ws_1"`, `"agent_id":"ag_1"`, `"if_missed":"skip"`, `"conversation_id":"conv_1"`, `"due_at":`} {
		if !strings.Contains(string(b), field) {
			t.Fatalf("json %s missing %s", b, field)
		}
	}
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

func TestCancelKeepsRow(t *testing.T) {
	t.Parallel()
	f := newFixture(t)
	ctx := context.Background()
	fu := f.add(t, followups.AddOpts{})
	got, err := f.svc.Cancel(ctx, fu.ID)
	if err != nil || got.State != followups.StateCanceled || got.CloseReason != "canceled" || got.ClosedAt == nil {
		t.Fatalf("cancel=%+v err=%v", got, err)
	}
	if _, err := f.svc.Cancel(ctx, fu.ID); !errors.Is(err, followups.ErrConflict) {
		t.Fatalf("second cancel err=%v", err)
	}
	list, _, err := f.svc.List(ctx, followups.ListOpts{WorkspaceID: "ws_1", States: []followups.State{followups.StateCanceled}})
	if err != nil || len(list) != 1 || list[0].ID != fu.ID {
		t.Fatalf("list=%+v err=%v", list, err)
	}
	if one, err := f.svc.Get(ctx, fu.ID); err != nil || one.State != followups.StateCanceled {
		t.Fatalf("row gone: %+v %v", one, err)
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

func TestListFilters(t *testing.T) {
	t.Parallel()
	f := newFixture(t)
	ctx := context.Background()
	a := f.add(t, followups.AddOpts{Text: "a", DueAt: f.now.Add(1 * time.Hour)})
	b := f.add(t, followups.AddOpts{Text: "b", DueAt: f.now.Add(2 * time.Hour)})
	c := f.add(t, followups.AddOpts{Text: "c", DueAt: f.now.Add(3 * time.Hour), WorkspaceID: "ws_2", AgentID: "ag_2"})
	if _, err := f.svc.Cancel(ctx, b.ID); err != nil {
		t.Fatal(err)
	}
	list, _, err := f.svc.List(ctx, followups.ListOpts{WorkspaceID: "ws_1"})
	if err != nil || len(list) != 2 {
		t.Fatalf("workspace list=%+v err=%v", list, err)
	}
	list, _, err = f.svc.List(ctx, followups.ListOpts{AgentID: "ag_2"})
	if err != nil || len(list) != 1 || list[0].ID != c.ID {
		t.Fatalf("agent list=%+v err=%v", list, err)
	}
	list, _, err = f.svc.List(ctx, followups.ListOpts{States: []followups.State{followups.StateWaiting}})
	if err != nil || len(list) != 2 || list[0].ID != a.ID || list[1].ID != c.ID {
		t.Fatalf("state list=%+v err=%v", list, err)
	}
	before := f.now.Add(90 * time.Minute)
	list, _, err = f.svc.List(ctx, followups.ListOpts{DueBefore: &before})
	if err != nil || len(list) != 1 || list[0].ID != a.ID {
		t.Fatalf("due_before list=%+v err=%v", list, err)
	}
	page, next, err := f.svc.List(ctx, followups.ListOpts{WorkspaceID: "ws_1", Limit: 1})
	if err != nil || len(page) != 1 || page[0].ID != a.ID || next != a.ID {
		t.Fatalf("page=%+v next=%q err=%v", page, next, err)
	}
	page, next, err = f.svc.List(ctx, followups.ListOpts{WorkspaceID: "ws_1", Limit: 1, After: next})
	if err != nil || len(page) != 1 || page[0].ID != b.ID || next != "" {
		t.Fatalf("page2=%+v next=%q err=%v", page, next, err)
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
