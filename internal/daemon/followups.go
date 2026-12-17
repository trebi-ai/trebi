package daemon

import (
	"context"
	"errors"
	"time"

	"github.com/trebi-ai/trebi/internal/chains"
	"github.com/trebi-ai/trebi/internal/dispatch"
	"github.com/trebi-ai/trebi/internal/followups"
	"github.com/trebi-ai/trebi/internal/pauses"
	"github.com/trebi-ai/trebi/internal/runs"
	"github.com/trebi-ai/trebi/internal/workspaces"
)

// followUpTicker claims and fires due follow-ups every FollowUpInterval. The
// first tick after start catches up the ones that were due while Trebi was
// off.
func (c *ControlPlane) followUpTicker(ctx context.Context) {
	iv := c.Opts.FollowUpInterval
	if iv <= 0 {
		iv = 15 * time.Second
	}
	first := true
	run := func() {
		if c.draining(ctx) {
			return
		}
		if _, err := c.FireFollowUps(ctx, c.now(), first); err != nil {
			c.log.Warn("follow-up fire", "error", err)
		}
		first = false
	}
	run()
	t := time.NewTicker(iv)
	defer t.Stop()
	for {
		select {
		case <-ctx.Done():
			return
		case <-t.C:
			run()
		}
	}
}

// FireFollowUps claims the due follow-ups and fires each one as an agent
// wake. At start, a row due before the process started is missed: it runs
// once or is skipped with reason missed. It returns the count of fired rows.
func (c *ControlPlane) FireFollowUps(ctx context.Context, now time.Time, atStart bool) (int, error) { //nolint:gocyclo // one branch per follow-up outcome
	if c.FollowUps == nil {
		return 0, nil
	}
	due, err := c.FollowUps.ClaimDue(ctx, now, 20)
	if err != nil {
		return 0, err
	}
	start := c.startedAt
	if start.IsZero() {
		start = now
	}
	fired := 0
	for _, f := range due {
		if c.followUpPaused(ctx, f) {
			if err := c.FollowUps.ReleaseClaim(ctx, f.ID); err != nil {
				c.log.Warn("follow-up release", "id", f.ID, "error", err)
			}
			continue
		}
		if atStart && (f.DueAt.Before(start) || f.DueAt.Before(now)) && f.IfMissed == followups.MissedSkip {
			if _, err := c.FollowUps.MarkSkipped(ctx, f.ID, "missed"); err != nil {
				c.log.Warn("follow-up skip", "id", f.ID, "error", err)
			}
			continue
		}
		if reason := c.followUpSkipReason(ctx, f); reason != "" {
			if _, err := c.FollowUps.MarkSkipped(ctx, f.ID, reason); err != nil {
				c.log.Warn("follow-up skip", "id", f.ID, "error", err)
			}
			continue
		}
		runID, queueID, err := c.launchAgentWake(ctx, agentWake{
			WorkspaceID: f.WorkspaceID, AgentID: f.AgentID, Reason: runs.ReasonFollowUp,
			Message: f.Text, FollowUpID: f.ID, ContinueLast: f.Session == followups.SessionContinue,
			Connector: dispatch.ConnectorFollowUp,
		})
		if err != nil {
			if errors.Is(err, runs.ErrJobArchived) {
				if _, serr := c.FollowUps.MarkSkipped(ctx, f.ID, "agent_archived"); serr != nil {
					c.log.Warn("follow-up skip", "id", f.ID, "error", serr)
				}
				continue
			}
			c.log.Warn("follow-up launch", "id", f.ID, "agent_id", f.AgentID, "error", err)
			if rerr := c.FollowUps.ReleaseClaim(ctx, f.ID); rerr != nil {
				c.log.Warn("follow-up release", "id", f.ID, "error", rerr)
			}
			continue
		}
		if _, err := c.FollowUps.MarkFired(ctx, f.ID, runID, queueID, "fired"); err != nil {
			c.log.Warn("follow-up mark fired", "id", f.ID, "error", err)
			continue
		}
		fired++
	}
	return fired, nil
}

// followUpSkipReason re-checks the agent and the caller permission of a due
// follow-up. It returns the close reason, or "" when the follow-up may fire.
func (c *ControlPlane) followUpSkipReason(ctx context.Context, f followups.FollowUp) string {
	row, err := c.Workspaces.JobByID(ctx, f.AgentID)
	if err != nil || row.WorkspaceID != f.WorkspaceID || row.RetiredAt != "" || row.Kind != runs.KindAgent {
		return "agent_deleted"
	}
	if row.Archived() {
		return "agent_archived"
	}
	j := c.parseJob(ctx, *row)
	if j == nil || j.Disabled || !row.Active {
		return "agent_disabled"
	}
	team, err := c.Workspaces.TeamAgents(ctx, f.WorkspaceID)
	if err != nil {
		c.log.Warn("follow-up team", "id", f.ID, "error", err)
		return "agent_disabled"
	}
	target := findTeamAgent(team, f.AgentID)
	if target == nil {
		return "agent_deleted"
	}
	if c.Chains != nil {
		if err := c.Chains.MayFollowUp(ctx, followUpCaller(f.Source), *target); err != nil {
			var ce *chains.Error
			if errors.As(err, &ce) && ce.Code == chains.CodeArchived {
				return "agent_archived"
			}
			c.log.Info("follow-up refused", "id", f.ID, "agent_id", f.AgentID, "error", err)
			return "agent_disabled"
		}
	}
	return ""
}

func findTeamAgent(team []workspaces.TeamAgent, id string) *workspaces.TeamAgent {
	for i := range team {
		if team[i].ID == id {
			return &team[i]
		}
	}
	return nil
}

func followUpCaller(src followups.Source) chains.FollowUpCaller {
	return chains.FollowUpCaller{Actor: src.Kind, RunID: src.RunID, Kind: src.Kind}
}

// followUpPaused reports whether a pause holds the workspace or the agent of
// a follow-up. The row then stays waiting.
func (c *ControlPlane) followUpPaused(ctx context.Context, f followups.FollowUp) bool {
	if c.Pauses == nil {
		return false
	}
	harness := ""
	if row, err := c.Workspaces.JobByID(ctx, f.AgentID); err == nil && row.WorkspaceID == f.WorkspaceID {
		if j := c.parseJob(ctx, *row); j != nil {
			kit := c.Workspaces.OwnerKit(ctx, f.WorkspaceID, row.Name)
			rt := c.route(ctx, pauses.RouteOpts{WorkspaceID: f.WorkspaceID, JobID: f.AgentID, Kind: runs.KindAgent, Harness: j.ResolvedHarness(kit)}, j, kit)
			harness = rt.Harness
		}
	}
	p, err := c.Pauses.Cover(ctx, f.WorkspaceID, f.AgentID, runs.KindAgent, harness)
	if err != nil {
		c.log.Warn("follow-up pause", "id", f.ID, "error", err)
		return false
	}
	return p != nil
}
