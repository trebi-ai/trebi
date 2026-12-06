package daemon

import (
	"context"
	"strings"

	"github.com/trebi-ai/trebi/internal/contacts"
	"github.com/trebi-ai/trebi/internal/email"
	"github.com/trebi-ai/trebi/internal/runs"
	"github.com/trebi-ai/trebi/internal/workspaces"
)

// sendReportIfDue mails the final assistant turn of a portfolio report run.
func (c *ControlPlane) sendReportIfDue(ctx context.Context, run *runs.Run) {
	if run.Reason != runs.ReasonReport || run.ConversationID == "" ||
		c.Email == nil || !c.Email.Configured() {
		return
	}
	agent, _ := c.findJobKind(ctx, run.Workspace, run.JobID, runs.KindAgent)
	if agent == nil || agent.Report == nil {
		return
	}
	to, err := agent.Report.Recipients()
	if err != nil {
		c.log.Warn("report recipients", "job_id", run.JobID, "error", err)
		return
	}
	recipients, err := c.Email.ResolveRecipients(ctx, run.Workspace, to)
	if err != nil || len(recipients) == 0 {
		c.log.Warn("report recipients", "job_id", run.JobID, "error", err)
		return
	}
	ws, err := c.Workspaces.Get(ctx, run.Workspace)
	if err != nil {
		c.log.Warn("report workspace", "job_id", run.JobID, "error", err)
		return
	}
	targets := make([]contacts.Target, len(recipients))
	for i, addr := range recipients {
		targets[i] = contacts.Email(addr)
	}
	// A report keeps the default gate: the admins and the workspace contacts.
	_, verdict, err := c.Workspaces.CheckSend(ctx, ws, workspaces.Sender{Kind: workspaces.SenderPerson}, targets)
	if err != nil || verdict.Decision != contacts.DecisionSend {
		c.log.Warn("report send refused", "job_id", run.JobID, "outside", verdict.Outside, "error", err)
		return
	}
	turn, err := c.Conversations.LastAssistantTurn(ctx, run.ConversationID, run.ID)
	if err != nil || turn == nil || strings.TrimSpace(turn.Text) == "" {
		return
	}
	subject := "Portfolio report"
	if agent.Title != "" {
		subject = agent.Title + " portfolio report"
	}
	var inReplyTo string
	_ = c.Store.DB().QueryRowContext(ctx, `
SELECT message_id FROM email_messages
WHERE direction='out' AND disposition='sent' AND workspace_id=? AND agent_id=? AND purpose='report'
ORDER BY created_at DESC, id DESC LIMIT 1`, run.Workspace, run.JobID).Scan(&inReplyTo)
	var existing int
	_ = c.Store.DB().QueryRowContext(ctx, `SELECT 1 FROM email_messages WHERE run_id=? AND purpose='report' LIMIT 1`, run.ID).Scan(&existing)
	if existing == 1 {
		return
	}
	if _, err := c.Email.Send(ctx, email.SendOpts{
		WorkspaceID: run.Workspace, Agent: run.JobName,
		To: recipients, Subject: subject, Text: turn.Text,
		InReplyTo: inReplyTo, RunID: run.ID, ConversationID: run.ConversationID,
		FromName: agent.Title, Purpose: "report", DedupeKey: "report/" + run.ID,
		By: email.Sender{Kind: email.SenderAgent, Name: run.JobName},
	}); err != nil {
		c.log.Warn("report send", "job_id", run.JobID, "error", err)
	}
}
