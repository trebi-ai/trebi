package daemon

import (
	"context"
	"encoding/json"
	"time"

	"github.com/trebi-ai/trebi/internal/apps"
	"github.com/trebi-ai/trebi/internal/store"
)

// shareTopics make a hosted share send its files again, or end the shares
// of a workspace that is deleted or moved.
//
//nolint:gochecknoglobals // static table
var shareTopics = []string{"artifact.updated", "artifact.data_changed", "app.review_changed", "workspace.deleted", "workspace.updated"}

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
// change sends the newest version too, and so does a full security review
// that passed. A workspace that is deleted or archived by a move stops its
// shares once.
func (c *ControlPlane) syncShares(ctx context.Context, events []store.StreamEvent) {
	version, data, gone := map[string]int{}, map[string]bool{}, map[string]bool{}
	for _, ev := range events {
		var attrs struct {
			Version  int    `json:"version"`
			Archived string `json:"archived"`
			Level    string `json:"level"`
			Passed   bool   `json:"passed"`
		}
		_ = json.Unmarshal(ev.Attrs, &attrs) // the services write these attrs
		switch ev.Topic {
		case "artifact.data_changed":
			data[ev.ID] = true
		case "app.review_changed":
			if attrs.Level == string(apps.ReviewFull) && attrs.Passed {
				data[ev.ID] = true
			}
		case "workspace.deleted":
			gone[ev.ID] = true
		case "workspace.updated":
			if attrs.Archived == "true" {
				gone[ev.ID] = true
			}
		default:
			version[ev.ID] = max(version[ev.ID], attrs.Version)
		}
	}
	for ws := range gone {
		if err := c.Shares.StopWorkspace(ctx, ws); err != nil {
			c.log.Warn("share stop", "workspace", ws, "err", err)
		}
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
