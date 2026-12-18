package daemon

import (
	"context"
	"time"

	"github.com/trebi-ai/trebi/internal/config"
	"github.com/trebi-ai/trebi/internal/home"
)

// startTools links the Trebi binary for runs, seeds the tools of past runs,
// and starts the tool check and the install worker. Shadow mode only links.
func (c *ControlPlane) startTools(ctx context.Context) {
	if c.Toolbed == nil {
		return
	}
	if exe := home.SelfExe(); exe != "" {
		if err := c.Toolbed.EnsureLinks(ctx, exe); err != nil {
			c.log.Warn("tool links", "err", err)
		}
	}
	if c.Opts.Shadow {
		return
	}
	c.wg.Add(2)
	go func() {
		defer c.wg.Done()
		c.toolsCheck(ctx)
	}()
	go func() {
		defer c.wg.Done()
		c.toolInstalls(ctx)
	}()
}

// toolsCheck seeds the tools of past runs once, then raises one item for
// each tool that changed on this machine. It stops on ctx.Done().
func (c *ControlPlane) toolsCheck(ctx context.Context) {
	if err := c.Toolbed.Seed(ctx); err != nil {
		c.log.Warn("tools seed", "err", err)
	}
	t := time.NewTicker(c.Opts.toolsCheckInterval())
	defer t.Stop()
	for {
		select {
		case <-ctx.Done():
			return
		case <-t.C:
		}
		if err := c.Toolbed.Check(ctx); err != nil {
			c.log.Warn("tools check", "err", err)
		}
	}
}

// toolInstalls runs the system installs that a launch waits for, at start
// and on each wake. It stops on ctx.Done().
func (c *ControlPlane) toolInstalls(ctx context.Context) {
	for {
		c.Toolbed.RunInstalls(ctx)
		select {
		case <-ctx.Done():
			return
		case <-c.Toolbed.Installs():
		}
	}
}

func (o Options) toolsCheckInterval() time.Duration {
	if o.ToolsCheckInterval > 0 {
		return o.ToolsCheckInterval
	}
	return config.DefaultToolsCheckInterval
}
