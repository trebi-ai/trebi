package daemon

import (
	"context"
	"encoding/json"
	"time"

	"github.com/trebi-ai/trebi/internal/store"
)

// shareTopics make a hosted share send its files again.
//
//nolint:gochecknoglobals // static table
var shareTopics = []string{"artifact.updated", "artifact.data_changed"}

// shareSync follows the artifact events on the bus and keeps each share in
// step with its artifact. It also tries again the shares that failed or that
// wait to stop. It sends nothing in drain mode, and the caller does not start
// it in shadow mode. It ends with ctx.
func (c *ControlPlane) shareSync(ctx context.Context) {
	after, err := c.Store.LatestSeq(ctx)
	if err != nil {
		c.log.Warn("share sync", "err", err)
	}
	poll := c.Opts.ShareInterval
	if poll <= 0 {
		poll = 2 * time.Second
	}
	retry := c.Opts.ShareRetryInterval
	if retry <= 0 {
		retry = 5 * time.Minute
	}
	pt, rt := time.NewTicker(poll), time.NewTicker(retry)
	defer pt.Stop()
	defer rt.Stop()
	for {
		select {
		case <-ctx.Done():
			return
		case <-rt.C:
			if !c.Opts.Drain {
				c.Shares.Retry(ctx)
			}
		case <-pt.C:
			if c.Opts.Drain {
				continue // the events wait for the next tick
			}
			events, err := c.Store.ListBus(ctx, after, shareTopics, 100)
			if err != nil || len(events) == 0 {
				continue
			}
			after = events[len(events)-1].Seq
			c.syncShares(ctx, events)
		}
	}
}

// syncShares sends each artifact once for the events of one poll. A data
// change sends the newest version too.
func (c *ControlPlane) syncShares(ctx context.Context, events []store.StreamEvent) {
	version, data := map[string]int{}, map[string]bool{}
	for _, ev := range events {
		if ev.Topic == "artifact.data_changed" {
			data[ev.ID] = true
			continue
		}
		var attrs struct {
			Version int `json:"version"`
		}
		_ = json.Unmarshal(ev.Attrs, &attrs) // the service writes these attrs
		version[ev.ID] = max(version[ev.ID], attrs.Version)
	}
	for id := range data {
		if err := c.Shares.OnData(ctx, id); err != nil {
			c.log.Warn("share sync", "artifact_id", id, "err", err)
		}
	}
	for id, n := range version {
		if data[id] {
			continue
		}
		if err := c.Shares.OnVersion(ctx, id, n); err != nil {
			c.log.Warn("share sync", "artifact_id", id, "err", err)
		}
	}
}
