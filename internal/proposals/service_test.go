package proposals_test

import (
	"context"
	"database/sql"
	"errors"
	"os"
	"path/filepath"
	"testing"

	"github.com/trebi-ai/trebi/internal/alerts"
	"github.com/trebi-ai/trebi/internal/files"
	"github.com/trebi-ai/trebi/internal/proposals"
	"github.com/trebi-ai/trebi/internal/store"
	"github.com/trebi-ai/trebi/internal/storetest"
	"github.com/trebi-ai/trebi/internal/workspaces"
)

type fakeRuns struct{ messages []string }

func (f *fakeRuns) SendLive(_ context.Context, _ string, text string) error {
	f.messages = append(f.messages, text)
	return nil
}

type fakeIndex struct{ ws *workspaces.Workspace }

func (f fakeIndex) Get(_ context.Context, _ string) (*workspaces.Workspace, error) { return f.ws, nil }
func (fakeIndex) RebuildIndex(context.Context, *workspaces.Workspace) error        { return nil }
func (fakeIndex) JobByName(_ context.Context, ws, name string) (*workspaces.JobRow, error) {
	if name != "research" {
		return nil, sql.ErrNoRows
	}
	return &workspaces.JobRow{ID: agentID, WorkspaceID: ws, Name: name, Kind: "agent"}, nil
}

const agentID = "agt_0000000001"

const baseAgent = "---\nid: " + agentID + "\ntitle: Research\ndescription: Market research.\ncontacts: []\n---\n\nRead only.\n"
const nextAgent = "---\nid: " + agentID + "\ntitle: Research\ndescription: Market research.\ncontacts:\n  - \"ops@example.com\"\n---\n\nRead less.\n"

func seedFile(t *testing.T, dir, content string) string {
	t.Helper()
	path := filepath.Join(dir, "agents", "research", "AGENT.md")
	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path, []byte(content), 0o644); err != nil {
		t.Fatal(err)
	}
	return path
}

func TestProposalLifecycle(t *testing.T) {
	ctx := context.Background()
	svc, ws, st, runMessenger, dir := newTestService(t)
	inbox := alerts.New(st, alerts.Options{})
	// decided checks that one decision of the proposal is on the bus, with the
	// revision of its row, and that the bus closes its Inbox item.
	decided := func(id string, want proposals.Status) {
		t.Helper()
		p, err := svc.Get(ctx, id)
		if err != nil || p.Status != want || p.Revision != 2 {
			t.Fatalf("proposal %s: %+v %v, want %s", id, p, err, want)
		}
		var n, rev int
		var decision, agent string
		if err := st.DB().QueryRow(`SELECT COUNT(*), COALESCE(MAX(revision),0), COALESCE(MAX(json_extract(attrs_json,'$.decision')),''),
			COALESCE(MAX(json_extract(attrs_json,'$.agent_id')),'') FROM event_log WHERE topic='proposal.decided' AND entity_id=?`, id).
			Scan(&n, &rev, &decision, &agent); err != nil {
			t.Fatal(err)
		}
		if n != 1 || rev != p.Revision || decision != string(want) || agent != agentID {
			t.Fatalf("events of %s: %d, revision %d, decision %q, agent %q; want one %s", id, n, rev, decision, agent, want)
		}
		inbox.Consume(ctx)
		if itemOpen(t, st, id) {
			t.Fatalf("the Inbox item of %s proposal %s is open", want, id)
		}
	}
	seedFile(t, dir, baseAgent)

	p, err := svc.Create(ctx, proposals.CreateOpts{WorkspaceID: ws.ID, Agent: "research", RunID: "run1", Proposed: []byte(nextAgent), Note: "trust ops"})
	if err != nil {
		t.Fatal(err)
	}
	if p.BaseHash == "" || p.BaseContent != baseAgent || len(p.ProtectedKeys) != 1 || p.ProtectedKeys[0] != "contacts" {
		t.Fatalf("proposal=%+v", p)
	}
	inbox.Consume(ctx)
	if !itemOpen(t, st, p.ID) {
		t.Fatal("a new proposal has no open Inbox item")
	}

	same, err := svc.Create(ctx, proposals.CreateOpts{WorkspaceID: ws.ID, Agent: "research", Proposed: []byte(baseAgent)})
	if !errors.Is(err, proposals.ErrNoChange) || same.ID != "" {
		t.Fatalf("same create: %v %+v", err, same)
	}

	second, err := svc.Create(ctx, proposals.CreateOpts{WorkspaceID: ws.ID, Agent: "research", Proposed: []byte(nextAgent + "\nMore.\n")})
	if err != nil {
		t.Fatal(err)
	}
	first, err := svc.Get(ctx, p.ID)
	if err != nil || first.Status != proposals.StatusSuperseded {
		t.Fatalf("first=%+v err=%v", first, err)
	}
	decided(p.ID, proposals.StatusSuperseded)
	if _, err := svc.Decide(ctx, first.ID, proposals.Decision{Allow: true, By: "ui"}); !errors.Is(err, proposals.ErrNotPending) {
		t.Fatalf("superseded decide err=%v", err)
	}

	seedFile(t, dir, baseAgent+"\n\nChanged behind the reviewer.\n")
	if _, err := svc.Decide(ctx, second.ID, proposals.Decision{Allow: true, By: "ui"}); !errors.Is(err, proposals.ErrStale) {
		t.Fatalf("stale decide err=%v", err)
	}
	decided(second.ID, proposals.StatusStale)
	if got, _ := os.ReadFile(filepath.Join(dir, "agents", "research", "AGENT.md")); string(got) == nextAgent {
		t.Fatal("stale proposal was applied")
	}

	third, err := svc.Create(ctx, proposals.CreateOpts{WorkspaceID: ws.ID, Agent: "research", RunID: "run2", Proposed: []byte(nextAgent)})
	if err != nil {
		t.Fatal(err)
	}
	if got, err := svc.Decide(ctx, third.ID, proposals.Decision{Allow: true, By: "ui"}); err != nil || got.Revision != 2 {
		t.Fatalf("decide=%+v err=%v", got, err)
	}
	got, err := os.ReadFile(filepath.Join(dir, "agents", "research", "AGENT.md"))
	if err != nil || string(got) != nextAgent {
		t.Fatalf("after allow=%q err=%v", got, err)
	}
	if _, err := svc.Decide(ctx, third.ID, proposals.Decision{Allow: true, By: "ui"}); !errors.Is(err, proposals.ErrNotPending) {
		t.Fatalf("applied decide err=%v", err)
	}
	decided(third.ID, proposals.StatusApplied)

	denied, err := svc.Create(ctx, proposals.CreateOpts{WorkspaceID: ws.ID, Agent: "research", RunID: "run3", Proposed: []byte("---\ndescription: Changed.\n---\n\nchanged\n")})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := svc.Decide(ctx, denied.ID, proposals.Decision{Allow: false, By: "ui"}); err != nil {
		t.Fatal(err)
	}
	decided(denied.ID, proposals.StatusDenied)
	if len(runMessenger.messages) != 2 {
		t.Fatalf("run messages=%v", runMessenger.messages)
	}
}

func newTestService(t *testing.T) (*proposals.Service, *workspaces.Workspace, *store.Store, *fakeRuns, string) {
	t.Helper()
	dir := t.TempDir()
	st, err := storetest.OpenPath(filepath.Join(dir, "test.db"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = st.Close() })
	ws := &workspaces.Workspace{ID: "ws1", Name: "one", Path: dir}
	fs := files.New(0)
	runs := &fakeRuns{}
	return proposals.NewService(st, fs, fakeIndex{ws}, runs), ws, st, runs, dir
}

func itemOpen(t *testing.T, st *store.Store, proposalID string) bool {
	t.Helper()
	var n int
	if err := st.DB().QueryRow(`SELECT COUNT(*) FROM inbox_items WHERE subject=? AND done_at IS NULL`, "proposal/"+proposalID).Scan(&n); err != nil {
		t.Fatal(err)
	}
	return n == 1
}
