package daemon

import (
	"cmp"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"sync"
	"time"

	"github.com/trebi-ai/trebi/internal/apps"
)

const (
	defaultAppEventsInterval = 5 * time.Second
	appEventsBatch           = 50
	appEventsPage            = 200
	appEventsGiveUp          = 24 * time.Hour
	// appEventsHourly is the most deliveries to one entry in an hour. It ends the loop of an app that reacts to its own events.
	appEventsHourly = 300
	// busConsumer is the cursor, with no artifact, where a new on entry starts.
	busConsumer = "bus"
	onConsumer  = "on:"
)

// appBackend gives the address of the service of an app. *apps.Supervisor implements it.
type appBackend interface {
	Acquire(ctx context.Context, artifactID string) (addr string, release func(), err error)
}

// appEvents holds the deliveries of the events of the apps.
type appEvents struct {
	backend appBackend
	mu      sync.Mutex
	entries map[string]*appEntry
}

// appEntry is the delivery state of one on entry. A restart of Trebi starts its retries again.
type appEntry struct {
	busy        bool
	fails       int
	since, next time.Time // the first failure and the next try
	hour        time.Time // the start of the hour that calls counts
	calls       int
	limited     bool // the activity tells about the limit of this hour
}

// claim gives the state of an entry, or nil while another pass delivers to it.
func (e *appEvents) claim(key string) *appEntry {
	e.mu.Lock()
	defer e.mu.Unlock()
	if e.entries == nil {
		e.entries = map[string]*appEntry{}
	}
	s := e.entries[key]
	if s == nil {
		s = &appEntry{}
		e.entries[key] = s
	}
	if s.busy {
		return nil
	}
	s.busy = true
	return s
}

func (e *appEvents) release(s *appEntry) {
	e.mu.Lock()
	defer e.mu.Unlock()
	s.busy = false
}

// appEventsTicker starts a pass at each tick. A pass does not wait for the one before, so a slow app does not hold the others.
func (c *ControlPlane) appEventsTicker(ctx context.Context) {
	t := time.NewTicker(cmp.Or(c.Opts.AppEventsInterval, defaultAppEventsInterval))
	defer t.Stop()
	var passes sync.WaitGroup
	defer passes.Wait()
	for {
		select {
		case <-ctx.Done():
			return
		case <-t.C:
		}
		passes.Go(func() {
			if err := c.AppEventsOnce(ctx); err != nil && ctx.Err() == nil {
				c.log.Warn("app events", "error", err)
			}
		})
	}
}

// AppEventsOnce gives the new events of the bus to the on entries of the apps. A failed app does not stop the others.
func (c *ControlPlane) AppEventsOnce(ctx context.Context) error {
	head, err := c.Store.LatestSeq(ctx)
	if err != nil {
		return err
	}
	start, err := c.AppFeed.Cursor(ctx, "", busConsumer)
	if err != nil {
		return err
	}
	if head > start {
		if err := c.AppFeed.Move(ctx, "", busConsumer, head); err != nil {
			return err
		}
	}
	start = cmp.Or(start, head)
	var errs []error
	opts := apps.ListOpts{Limit: 200}
	for {
		page, next, err := c.Apps.List(ctx, opts)
		if err != nil {
			return errors.Join(append(errs, err)...)
		}
		for _, a := range page {
			consumers := make([]string, len(a.Manifest.On))
			for i, on := range a.Manifest.On {
				consumers[i] = onPosition(on)
				errs = append(errs, c.feedAppEvents(ctx, a, consumers[i], on, start, head))
			}
			errs = append(errs, c.AppFeed.Keep(ctx, a.ArtifactID, onConsumer, consumers))
		}
		if next == "" {
			return errors.Join(errs...)
		}
		opts.Cursor = next
	}
}

// onPosition names the position of an entry by its content, so that a version that reorders the entries moves no position.
func onPosition(on apps.OnSpec) string {
	raw, _ := json.Marshal(on) // strings only
	sum := sha256.Sum256(raw)
	return onConsumer + hex.EncodeToString(sum[:8])
}

// feedAppEvents delivers the events of one entry after its position, in batches. After a day of failures, it skips them.
func (c *ControlPlane) feedAppEvents(ctx context.Context, a apps.App, consumer string, on apps.OnSpec, start, head int64) error {
	state := c.events.claim(a.ArtifactID + "/" + consumer)
	if state == nil {
		return nil
	}
	defer c.events.release(state)
	cursor, err := c.AppFeed.Cursor(ctx, a.ArtifactID, consumer)
	if err != nil {
		return err
	}
	d := &appDelivery{c: c, app: a, on: on, consumer: consumer, state: state, cursor: cursor, now: c.Opts.Now()}
	if cursor == 0 {
		if err := d.move(ctx, start); err != nil {
			return err
		}
	}
	if d.now.Before(state.next) {
		return nil
	}
	granted, _, err := c.AppApprovals.Granted(ctx, a.ArtifactID)
	if err != nil {
		return err
	}
	if patterns := on.Patterns(a.Name, granted.Events); len(patterns) > 0 {
		if err := d.run(ctx, patterns); err != nil {
			return err
		}
	}
	return d.move(ctx, head)
}

// appDelivery is one pass over the events of one on entry.
type appDelivery struct {
	c        *ControlPlane
	app      apps.App
	on       apps.OnSpec
	consumer string
	state    *appEntry
	cursor   int64
	now      time.Time
	giveUp   bool
	batch    []apps.EventFrame
	skipped  int
	over     bool // the limit of the hour dropped a batch
}

func (d *appDelivery) move(ctx context.Context, seq int64) error {
	if seq <= d.cursor {
		return nil
	}
	d.cursor = seq
	return d.c.AppFeed.Move(ctx, d.app.ArtifactID, d.consumer, seq)
}

// run delivers the events after the position that one of the patterns names.
func (d *appDelivery) run(ctx context.Context, patterns []string) error {
	oldest, err := d.c.Store.OldestSeq(ctx)
	if err != nil {
		return err
	}
	// The bus dropped events that the entry did not get.
	if oldest > d.cursor+1 {
		if err := d.skip(ctx, "Skipped events that are too old", nil); err != nil {
			return err
		}
		if err := d.move(ctx, oldest-1); err != nil {
			return err
		}
	}
	d.giveUp = !d.state.since.IsZero() && d.now.Sub(d.state.since) >= appEventsGiveUp
	if err := d.read(ctx, patterns); err != nil {
		return err
	}
	if err := d.send(ctx); err != nil {
		return err
	}
	if d.over && !d.state.limited {
		d.state.limited = true
		if err := d.skip(ctx, "Skipped events: the app got too many in one hour", nil); err != nil {
			return err
		}
	}
	if !d.giveUp {
		return nil
	}
	d.state.fails, d.state.since, d.state.next = 0, time.Time{}, time.Time{}
	if d.skipped == 0 {
		return nil
	}
	return d.skip(ctx, fmt.Sprintf("Skipped %d events that did not arrive", d.skipped), map[string]any{"count": d.skipped})
}

// read takes the events after the position, and sends each full batch.
func (d *appDelivery) read(ctx context.Context, patterns []string) error {
	topics := []string{"app.record_created", "app.record_changed", "app.record_removed", "run.failed"}
	for after := d.cursor; ; {
		frames, err := d.c.Store.ListBus(ctx, after, topics, appEventsPage)
		if err != nil {
			return err
		}
		for _, f := range frames {
			after = f.Seq
			var attrs struct{ Workspace string }
			frame := apps.EventFrame{Seq: f.Seq, Topic: f.Topic, Entity: f.Entity, ID: f.ID, Action: f.Action, Attrs: f.Attrs, At: f.TS}
			if json.Unmarshal(f.Attrs, &attrs) != nil || attrs.Workspace != d.app.Workspace || !frame.Matches(patterns) {
				continue
			}
			if d.batch = append(d.batch, frame); len(d.batch) == appEventsBatch {
				if err := d.send(ctx); err != nil {
					return err
				}
			}
		}
		if len(frames) < appEventsPage {
			return nil
		}
	}
}

// send delivers the batch, or counts it as skipped, and moves the position after it. A failure sets the time of the next try.
func (d *appDelivery) send(ctx context.Context) error {
	if len(d.batch) == 0 {
		return nil
	}
	last := d.batch[len(d.batch)-1].Seq
	if d.now.Sub(d.state.hour) >= time.Hour {
		d.state.hour, d.state.calls, d.state.limited = d.now, 0, false
	}
	if d.giveUp {
		d.skipped += len(d.batch)
	} else if d.state.calls >= appEventsHourly {
		d.over = true
	} else if err := d.c.Apps.DeliverEvents(ctx, d.c.events.backend, d.app, d.on, d.batch); err != nil {
		if ctx.Err() == nil { // a stop of Trebi is not a failure of the app
			if d.state.since.IsZero() {
				d.state.since = d.now
			}
			d.state.next = d.now.Add(appEventsBackoff(d.state.fails))
			d.state.fails++
		}
		return fmt.Errorf("events of %s: %w", d.app.Name, err)
	} else {
		d.state.fails, d.state.since, d.state.next = 0, time.Time{}, time.Time{}
		d.state.calls++
	}
	d.batch = d.batch[:0]
	return d.move(ctx, last)
}

func (d *appDelivery) skip(ctx context.Context, text string, attrs map[string]any) error {
	return d.c.Apps.RecordActivity(ctx, d.app.ArtifactID, apps.Activity{Kind: apps.ActivityEventsSkipped, Actor: "trebi", Text: text}, attrs)
}

// appEventsBackoff is the wait after a number of failures before this one.
func appEventsBackoff(fails int) time.Duration {
	waits := []time.Duration{30 * time.Second, 2 * time.Minute, 10 * time.Minute, time.Hour}
	return waits[min(fails, len(waits)-1)]
}
