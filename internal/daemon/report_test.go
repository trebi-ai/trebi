package daemon_test

import (
	"os"
	"path/filepath"
	"testing"
	"time"

	"github.com/trebi-ai/trebi/internal/conversations"
	"github.com/trebi-ai/trebi/internal/runs"
)

// TestReportSendKeepsDefaultGate: a report to an address outside the admins
// and the workspace contacts sends no mail.
func TestReportSendKeepsDefaultGate(t *testing.T) {
	p := startMailPlane(t)
	ctx := t.Context()
	agentFile := filepath.Join(p.wsPath, "agents", "research", "AGENT.md")
	body := "---\ntitle: Research\nharness: fake\nreport:\n  every: 168h\n  to: [outsider@other.net]\n---\n\nResearch things.\n"
	if err := os.WriteFile(agentFile, []byte(body), 0o644); err != nil {
		t.Fatal(err)
	}
	ws, err := p.cp.Workspaces.Get(ctx, p.wsID)
	if err != nil {
		t.Fatal(err)
	}
	if err := p.cp.Workspaces.RebuildIndex(ctx, ws); err != nil {
		t.Fatal(err)
	}
	row, err := p.cp.Workspaces.JobByName(ctx, p.wsID, "research")
	if err != nil {
		t.Fatal(err)
	}
	conv, err := p.cp.Conversations.Create(ctx, conversations.CreateOpts{Workspace: p.wsID, OriginChannel: "ui"})
	if err != nil {
		t.Fatal(err)
	}
	run, err := p.cp.Runs.Create(ctx, runs.CreateOpts{
		WorkspaceID: p.wsID, JobID: row.ID, JobName: "research", Kind: runs.KindAgent,
		Reason: runs.ReasonReport, ConversationID: conv.ID,
	})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := p.cp.Conversations.IngestAssistantTurns(ctx, run.ID, conv.ID, []conversations.IncomingTurn{{
		Role: conversations.RoleAssistant, Text: "Three leads look strong.", At: time.Now(),
	}}); err != nil {
		t.Fatal(err)
	}
	if err := p.cp.Runs.Terminate(ctx, run.ID, runs.StatusComplete, runs.EndResult, nil); err != nil {
		t.Fatal(err)
	}
	p.restart(t)
	time.Sleep(time.Second)
	var n int
	if err := p.st.DB().QueryRowContext(ctx,
		`SELECT COUNT(*) FROM email_messages WHERE run_id=? AND purpose='report'`, run.ID).Scan(&n); err != nil || n != 0 {
		t.Fatalf("report rows = %d, %v; want 0", n, err)
	}
	if sent := len(p.fw.sent()); sent != 0 {
		t.Fatalf("sent %d mails", sent)
	}
}
