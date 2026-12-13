package daemon

import (
	"context"

	"github.com/trebi-ai/trebi/internal/dispatch"
	"github.com/trebi-ai/trebi/internal/runs"
)

// TurnWatchTick runs one turn-watch pass, so a test needs no restart.
func (c *ControlPlane) TurnWatchTick(ctx context.Context) { c.turnWatchTick(ctx) }

// ImportMemoryLogs runs the one-time import of the MEMORY.md Log entries.
func (c *ControlPlane) ImportMemoryLogs(ctx context.Context) error { return c.importMemoryLogs(ctx) }

// HotInputForTest runs hotInput with a batch of the events when batch is set.
func (c *ControlPlane) HotInputForTest(ctx context.Context, item *dispatch.QueueItem, batch []dispatch.BatchEvent, kind, message string) *runs.HotInput {
	var b *batchRun
	if batch != nil {
		b = &batchRun{batch: dispatch.Batch{Events: batch}}
	}
	return c.hotInput(ctx, item, b, kind, message)
}

func (c *ControlPlane) TemplateUpdates(ctx context.Context) { c.templateUpdates(ctx) }
