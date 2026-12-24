package daemon

import (
	"context"

	"github.com/trebi-ai/trebi/internal/channels"
	"github.com/trebi-ai/trebi/internal/dispatch"
	"github.com/trebi-ai/trebi/internal/speech"
)

// TurnWatchTick runs one turn-watch pass, so a test needs no restart.
func (c *ControlPlane) TurnWatchTick(ctx context.Context) { c.turnWatchTick(ctx) }

// ImportMemoryLogs runs the one-time import of the MEMORY.md Log entries.
func (c *ControlPlane) ImportMemoryLogs(ctx context.Context) error { return c.importMemoryLogs(ctx) }

// FakeMedia replaces the speech engine and the audio program of the channel
// files. Call it before Start.
func (c *ControlPlane) FakeMedia(sp interface {
	Status() speech.Status
	Transcribe(context.Context, []byte) (string, error)
}, conv interface {
	WAV(ctx context.Context, src, dst string) error
	M4A(ctx context.Context, src, dst string) error
}) {
	c.media = channels.NewMedia(c.Store, c.uploads, c.Channels, sp, conv, c.log)
	c.media.OnReady(c.releaseMedia)
}

// MessageText is the text of a channel item for a session with the job prompt.
func (c *ControlPlane) MessageText(ctx context.Context, item *dispatch.QueueItem) string {
	return c.messageText(ctx, item)
}
