package daemon

import (
	"cmp"
	"context"
	"errors"
	"fmt"
	"slices"
	"time"

	"github.com/trebi-ai/trebi/internal/apps"
	"github.com/trebi-ai/trebi/internal/connectors"
	"github.com/trebi-ai/trebi/internal/store"
)

const (
	defaultAppFeedInterval = 5 * time.Second
	appFeedBatch           = 500
	emitConsumer           = "emit"

	defaultReminderInterval = 30 * time.Second
	defaultReviewInterval   = 5 * time.Second
	reminderBatch           = 50
)

// KickAppFeed reads the change feeds now, after a write of records.
func (c *ControlPlane) KickAppFeed(string) {
	select {
	case c.appFeedKick <- struct{}{}:
	default: // a read is due
	}
}

func (c *ControlPlane) appFeedTicker(ctx context.Context) {
	t := time.NewTicker(cmp.Or(c.Opts.AppFeedInterval, defaultAppFeedInterval))
	defer t.Stop()
	for {
		select {
		case <-ctx.Done():
			return
		case <-t.C:
		case <-c.appFeedKick:
		}
		if err := c.AppFeedOnce(ctx); err != nil && ctx.Err() == nil {
			c.log.Warn("app feed", "error", err)
		}
	}
}

// AppFeedOnce gives the new changes of the records of each app to their readers. A failed app does not stop the others.
func (c *ControlPlane) AppFeedOnce(ctx context.Context) error {
	var errs []error
	opts := apps.ListOpts{Limit: 200}
	for {
		page, next, err := c.Apps.List(ctx, opts)
		if err != nil {
			return errors.Join(append(errs, err)...)
		}
		for _, a := range page {
			if a.Manifest.HasRecords() {
				errs = append(errs, c.feedApp(ctx, a), c.AppReminders.Follow(ctx, a), c.AppRecords.SyncPeople(ctx, a))
			}
		}
		if next == "" {
			return errors.Join(errs...)
		}
		opts.Cursor = next
	}
}

// reminderTicker sends the reminders that are due. It does not send while the daemon drains.
func (c *ControlPlane) reminderTicker(ctx context.Context) {
	t := time.NewTicker(cmp.Or(c.Opts.ReminderInterval, defaultReminderInterval))
	defer t.Stop()
	for {
		select {
		case <-ctx.Done():
			return
		case <-t.C:
		}
		if c.draining(ctx) {
			continue
		}
		if _, err := c.AppReminders.FireDue(ctx, c.Opts.Now(), reminderBatch); err != nil && ctx.Err() == nil {
			c.log.Warn("app reminders", "error", err)
		}
	}
}

// reviewTicker runs the security reviews of the apps that wait, one at a time. It starts none while the daemon drains.
func (c *ControlPlane) reviewTicker(ctx context.Context) {
	if err := c.AppReviews.Recover(ctx); err != nil {
		c.log.Warn("app reviews recover", "error", err)
	}
	t := time.NewTicker(cmp.Or(c.Opts.ReviewInterval, defaultReviewInterval))
	defer t.Stop()
	for {
		select {
		case <-ctx.Done():
			return
		case <-t.C:
		}
		if c.draining(ctx) {
			continue
		}
		if _, err := c.AppReviews.RunNext(ctx); err != nil && ctx.Err() == nil {
			c.log.Warn("app review", "error", err)
		}
	}
}

func (c *ControlPlane) feedApp(ctx context.Context, a apps.App) error {
	after, err := c.AppFeed.Cursor(ctx, a.ArtifactID, emitConsumer)
	if err != nil {
		return err
	}
	// With no event to send, the cursor follows the head, so that a later `emit` does not send old changes.
	if !a.Manifest.Records.Emits() {
		head, err := c.AppFeed.Head(ctx, a)
		if err != nil || head == after {
			return err
		}
		return c.AppFeed.Move(ctx, a.ArtifactID, emitConsumer, head)
	}
	changes, err := c.AppFeed.Since(ctx, a, after, appFeedBatch)
	var gap *apps.FeedGapError
	switch {
	case errors.As(err, &gap):
		if gap.Lost > 0 {
			if err := c.Apps.RecordActivity(ctx, a.ArtifactID, apps.Activity{Kind: apps.ActivityEventsSkipped, Actor: "trebi",
				Text: fmt.Sprintf("Skipped the events of %d record changes", gap.Lost)}, map[string]any{"count": gap.Lost}); err != nil {
				return err
			}
		}
		return c.AppFeed.Move(ctx, a.ArtifactID, emitConsumer, gap.Resume)
	case err != nil || len(changes) == 0:
		return err
	}
	done, err := c.emitChanges(ctx, a, changes)
	if done > after {
		err = errors.Join(err, c.AppFeed.Move(ctx, a.ArtifactID, emitConsumer, done))
	}
	return err
}

// emitChanges sends each change that `emit` names to the bus and to the triggers. It gives the last change that is done.
func (c *ControlPlane) emitChanges(ctx context.Context, a apps.App, changes []apps.Change) (done int64, err error) {
	for _, ch := range changes {
		rt, ok := a.Manifest.Records.Type(ch.Type)
		action := string(ch.Action)
		if !ok || !slices.Contains(rt.Emit, action) {
			done = ch.Seq
			continue
		}
		record, err := c.AppFeed.Record(ctx, a, ch)
		if err != nil {
			return done, fmt.Errorf("event of %s: %w", a.Name, err)
		}
		if _, err := c.Store.Append(ctx, store.BusEvent{Topic: "app.record_" + action, Entity: "app_record",
			EntityID: a.ArtifactID + "/" + ch.Type + "/" + ch.RecordID, Action: action, Revision: ch.Revision,
			Attrs: map[string]any{"app": a.Name, "type": ch.Type, "record_id": ch.RecordID, "workspace": a.Workspace}}); err != nil {
			return done, err
		}
		title := ""
		if record != nil {
			title = record.Title
		}
		payload := map[string]any{"workspace_id": a.Workspace, "app": a.Name, "type": ch.Type, "action": action, "record_id": ch.RecordID, "record": record}
		if _, err := c.Connectors.InjectNative(ctx, connectors.NativeApp, payload, connectors.NativeMeta{
			SourceID: fmt.Sprintf("%s:%d:%d", a.ArtifactID, ch.Seq, ch.At.UnixMilli()), Type: a.Name + "." + ch.Type + "." + action, Subject: title, Room: a.Name}); err != nil {
			return done, fmt.Errorf("event of %s: %w", a.Name, err)
		}
		done = ch.Seq
	}
	return done, nil
}
