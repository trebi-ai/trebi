package daemon

import (
	"context"

	"github.com/trebi-ai/trebi/internal/alerts"
	"github.com/trebi-ai/trebi/internal/moves"
	"github.com/trebi-ai/trebi/internal/runs"
)

// workspaceGate refuses the start of a run or a chat in a workspace that a
// restore changes, or that another machine took.
func (c *ControlPlane) workspaceGate(ctx context.Context, wsID string) error {
	restoring, err := moves.Restoring(ctx, c.Store, wsID)
	if err != nil {
		return err
	}
	if restoring {
		return runs.ErrWorkspaceHeld
	}
	if c.Opts.Shadow {
		return nil
	}
	return c.moves.Gate(ctx, wsID)
}

// kickTaken asks the cloud soon if another machine took a workspace.
func (c *ControlPlane) kickTaken(context.Context) {
	select {
	case c.takenKick <- struct{}{}:
	default: // a check waits already
	}
}

// takenWorker does the checks of kickTaken. It ends with ctx.
func (c *ControlPlane) takenWorker(ctx context.Context) {
	for {
		select {
		case <-ctx.Done():
			return
		case <-c.takenKick:
			c.checkTaken(ctx)
		}
	}
}

// checkTaken stops the workspaces that another machine took. With no answer
// of the cloud, the work goes on.
func (c *ControlPlane) checkTaken(ctx context.Context) {
	if err := c.moves.CheckTaken(ctx); err != nil {
		c.log.Warn("workspace.taken", "err", err)
	}
}

func (c *ControlPlane) tellTaken(ctx context.Context, wsID, name, machine string) {
	if _, err := c.Alerts.Raise(ctx, alerts.RaiseOpts{
		Kind: alerts.KindWorkspaceTaken, Subject: "workspace/taken/" + wsID, WorkspaceID: wsID,
		Title: name + " now runs on " + machine + ". This machine keeps a read-only copy.",
	}); err != nil {
		c.log.Warn("workspace.taken", "step", "tell", "err", err)
	}
}

// chats ends the sessions of the assistant, which comes after the backups.
type chats struct{ c *ControlPlane }

func (x chats) Close(ctx context.Context, convID string) error { return x.c.asst.Close(ctx, convID) }
