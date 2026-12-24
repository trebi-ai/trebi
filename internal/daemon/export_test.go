package daemon

import (
	"context"
)

// TurnWatchTick runs one turn-watch pass, so a test needs no restart.
func (c *ControlPlane) TurnWatchTick(ctx context.Context) { c.turnWatchTick(ctx) }

// ImportMemoryLogs runs the one-time import of the MEMORY.md Log entries.
func (c *ControlPlane) ImportMemoryLogs(ctx context.Context) error { return c.importMemoryLogs(ctx) }
