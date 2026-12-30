package daemon

import (
	"context"

	"github.com/trebi-ai/trebi/internal/moves"
	"github.com/trebi-ai/trebi/internal/runs"
)

// workspaceGate refuses the start of a run or a chat in a workspace that a
// restore changes.
func (c *ControlPlane) workspaceGate(ctx context.Context, wsID string) error {
	restoring, err := moves.Restoring(ctx, c.Store, wsID)
	if err == nil && restoring {
		err = runs.ErrWorkspaceHeld
	}
	return err
}

// chats ends the sessions of the assistant, which comes after the backups.
type chats struct{ c *ControlPlane }

func (x chats) Close(ctx context.Context, convID string) error { return x.c.asst.Close(ctx, convID) }
