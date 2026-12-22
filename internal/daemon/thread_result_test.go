package daemon_test

import (
	"os"
	"path/filepath"
	"testing"

	"github.com/trebi-ai/trebi/internal/conversations"
	"github.com/trebi-ai/trebi/internal/runs"
	"github.com/trebi-ai/trebi/internal/waittest"
)

// TestJobThreadKeyPostsResult: a complete run of a job with a thread key adds
// its answer to that thread one time.
func TestJobThreadKeyPostsResult(t *testing.T) {
	p := startMailPlane(t)
	ctx := t.Context()
	p.cp.Stop() // one plane owns the runs
	cp := p.restart(t)
	agent, err := cp.Workspaces.JobByName(ctx, p.wsID, "research")
	if err != nil {
		t.Fatal(err)
	}
	conv, err := cp.Conversations.Create(ctx, conversations.CreateOpts{Workspace: p.wsID, OriginChannel: "ui", OperatorID: agent.ID})
	if err != nil {
		t.Fatal(err)
	}
	dir := filepath.Join(p.wsPath, "agents", "research", "daily")
	if err := os.MkdirAll(dir, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dir, "JOB.md"), []byte("---\nharness: fake\nthread: "+conv.ID+"\n---\n\nGo.\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	ws, err := cp.Workspaces.Get(ctx, p.wsID)
	if err != nil {
		t.Fatal(err)
	}
	if err := cp.Workspaces.RebuildIndex(ctx, ws); err != nil {
		t.Fatal(err)
	}
	row, err := cp.Workspaces.JobByName(ctx, p.wsID, "research/daily")
	if err != nil {
		t.Fatal(err)
	}
	run, err := cp.Runs.Create(ctx, runs.CreateOpts{
		WorkspaceID: p.wsID, JobID: row.ID, JobName: "research/daily", Kind: runs.KindJob, Reason: runs.ReasonManual,
	})
	if err != nil {
		t.Fatal(err)
	}
	cp.Runs.AddEvent(ctx, run.ID, "assistant", "test", map[string]string{"text": "Three invoices are open."})
	if err := cp.Runs.Terminate(ctx, run.ID, runs.StatusComplete, runs.EndResult, nil); err != nil {
		t.Fatal(err)
	}
	var got []conversations.Message
	waittest.Until(t, "the result in the thread", func() bool {
		got, err = cp.Conversations.ListMessages(ctx, conv.ID, conversations.MessageListOpts{})
		if err != nil {
			t.Fatal(err)
		}
		return len(got) > 0
	})
	if len(got) != 1 || got[0].Role != conversations.RoleAssistant || got[0].Text != "Three invoices are open." || got[0].RunID != run.ID {
		t.Fatalf("messages = %+v", got)
	}
}
