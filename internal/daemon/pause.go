package daemon

import (
	"cmp"
	"context"
	"fmt"
	"strconv"
	"strings"
	"time"

	"github.com/trebi-ai/trebi/internal/alerts"
	"github.com/trebi-ai/trebi/internal/config"
	"github.com/trebi-ai/trebi/internal/dispatch"
	"github.com/trebi-ai/trebi/internal/harness"
	"github.com/trebi-ai/trebi/internal/pauses"
	"github.com/trebi-ai/trebi/internal/runs"
	"github.com/trebi-ai/trebi/internal/schedule"
)

// defaultPauseInterval is the tick of the pause worker.
const defaultPauseInterval = 10 * time.Second

// pauseRecheck is the longest defer of a held queue row. A row of a pause
// with no end looks again at this interval.
const pauseRecheck = time.Minute

// pauseWorker ends the pauses whose end time is past and pauses a harness
// near its usage limit.
func (c *ControlPlane) pauseWorker(ctx context.Context) {
	every := c.Opts.PauseInterval
	if every <= 0 {
		every = defaultPauseInterval
	}
	t := time.NewTicker(every)
	defer t.Stop()
	for {
		c.pauseTick(ctx)
		select {
		case <-ctx.Done():
			return
		case <-t.C:
		}
	}
}

func (c *ControlPlane) pauseTick(ctx context.Context) {
	if _, err := c.Pauses.ExpireDue(ctx); err != nil {
		c.log.Warn("pause expiry", "error", err)
	}
	if c.Store.IsDraining() {
		return
	}
	c.autoPause(ctx)
}

// autoPause ends the limit pauses that a new read shows below their
// percent, and pauses each harness with a usage window at its pause_at
// percent, or with a hard limit.
func (c *ControlPlane) autoPause(ctx context.Context) {
	cfg, _ := config.Load()
	limits, err := c.harnessLimits(ctx)
	if err != nil {
		c.log.Warn("auto pause", "error", err)
		return
	}
	for _, l := range limits {
		c.limitStep(ctx, cfg, *l)
	}
}

// harnessLimits reads the stored usage windows and hard limits by harness.
func (c *ControlPlane) harnessLimits(ctx context.Context) (map[string]*pauses.Limit, error) {
	limits := map[string]*pauses.Limit{}
	get := func(name string) *pauses.Limit {
		if limits[name] == nil {
			limits[name] = &pauses.Limit{Harness: name}
		}
		return limits[name]
	}
	if c.Usage != nil {
		usage, err := c.Usage.Store().List(ctx)
		if err != nil {
			return nil, fmt.Errorf("usage: %w", err)
		}
		for _, u := range usage {
			get(u.Harness).Windows = u.Windows
		}
	}
	rows, err := c.Store.DB().QueryContext(ctx, `SELECT name FROM harness_state WHERE limit_exceeded = 1`)
	if err != nil {
		return nil, fmt.Errorf("limits: %w", err)
	}
	defer rows.Close()
	for rows.Next() {
		var name string
		if rows.Scan(&name) == nil {
			get(name).Hit = true
		}
	}
	return limits, rows.Err()
}

// limitStep ends the limit pause of one harness when its read is below the
// pause percent, else pauses it near its limit. It reports whether a pause
// ended.
func (c *ControlPlane) limitStep(ctx context.Context, cfg *config.Config, l pauses.Limit) (ended bool) {
	pauseAt := cfg.HarnessPauseAt(l.Harness)
	if pauseAt == 0 && cfg.HarnessBackup(l.Harness) != "" {
		pauseAt = 100
	}
	if _, ended, err := c.Pauses.EndOnRead(ctx, l, pauseAt); err != nil {
		c.log.Warn("end pause on read", "harness", l.Harness, "error", err)
	} else if ended {
		return true
	}
	p, changed, err := c.Pauses.AutoPause(ctx, l, pauseAt)
	if err != nil {
		c.log.Warn("auto pause", "harness", l.Harness, "error", err)
		return false
	}
	if changed && !c.backupTakes(ctx, cfg, p) {
		c.raiseHarnessPaused(ctx, p)
	}
	return false
}

var _ harness.ReadHook = (*ControlPlane)(nil)

// LimitsRead runs the pause rules for one harness after a limits read. It
// returns true when the read ended a pause.
func (c *ControlPlane) LimitsRead(ctx context.Context, name string) bool {
	limits, err := c.harnessLimits(ctx)
	if err != nil {
		c.log.Warn("limits read", "harness", name, "error", err)
		return false
	}
	l := limits[name]
	if l == nil {
		return false
	}
	cfg, _ := config.Load()
	return c.limitStep(ctx, cfg, *l)
}

// backupTakes reports whether a backup of the paused harness can run its
// jobs now. The jobs then move, and the pause needs no alert of its own.
func (c *ControlPlane) backupTakes(ctx context.Context, cfg *config.Config, p pauses.Pause) bool {
	rt, err := c.Pauses.Route(ctx, cfg, pauses.RouteOpts{Kind: runs.KindJob, Harness: p.Target})
	return err == nil && rt.BackupFor != ""
}

func (c *ControlPlane) raiseHarnessPaused(ctx context.Context, p pauses.Pause) {
	if c.Alerts == nil {
		return
	}
	var until time.Time
	if p.Until != nil {
		until, _ = time.Parse(time.RFC3339, *p.Until)
	}
	body := c.Alerts.PausedBody(p.Target, until)
	if _, err := c.Alerts.Raise(ctx, alerts.RaiseOpts{Kind: alerts.KindHarnessPaused, Harness: p.Target, PauseID: p.ID,
		Body: body, TrayOnly: true}); err != nil {
		c.log.Warn("raise harness_paused", "harness", p.Target, "error", err)
	}
}

// PauseEnded releases the work that p held: the waiting queue rows, the
// kept schedule fires, and the limit flag of a limit pause.
func (c *ControlPlane) PauseEnded(ctx context.Context, p pauses.Pause) {
	if _, err := c.queue.Release(ctx, dispatch.DeferPaused); err != nil {
		c.log.Warn("release paused queue", "pause", p.ID, "error", err)
	}
	misses := c.runMisses(ctx, p)
	if p.Scope == pauses.ScopeHarness && p.Source == pauses.SourceLimit {
		if err := c.Runs.ClearLimit(ctx, p.Target); err != nil {
			c.log.Warn("clear harness limit", "harness", p.Target, "error", err)
		}
	}
	if c.Alerts == nil {
		return
	}
	if p.Scope == pauses.ScopeHarness {
		if err := c.Alerts.ResolveSubject(ctx, "pause/"+p.Target, "auto"); err != nil {
			c.log.Warn("close harness_paused", "harness", p.Target, "error", err)
		}
		if p.Source == pauses.SourceLimit {
			if err := c.Alerts.ResolveSubject(ctx, "backup/"+p.Target, "auto"); err != nil {
				c.log.Warn("close harness_backup", "harness", p.Target, "error", err)
			}
		}
	}
	if p.EndedBy == pauses.EndedByExpiry || p.EndedBy == pauses.EndedByRead {
		c.raisePauseEnded(ctx, p, misses)
	}
}

// runMisses makes each schedule that p kept due now. It returns the count.
func (c *ControlPlane) runMisses(ctx context.Context, p pauses.Pause) int {
	misses, err := c.Pauses.TakeMisses(ctx, p.ID)
	if err != nil {
		c.log.Warn("pause misses", "pause", p.ID, "error", err)
	}
	for _, m := range misses {
		if err := c.Schedule.DueNow(ctx, m.WorkspaceID, m.JobID, m.Idx, c.now()); err != nil {
			c.log.Warn("pause miss due", "pause", p.ID, "job_id", m.JobID, "error", err)
		}
	}
	return len(misses)
}

func (c *ControlPlane) raisePauseEnded(ctx context.Context, p pauses.Pause, misses int) {
	body := "No runs were skipped."
	switch {
	case p.SkippedFires == 1:
		body = "1 scheduled run was skipped."
	case p.SkippedFires > 1:
		body = strconv.Itoa(p.SkippedFires) + " scheduled runs were skipped."
	}
	switch {
	case misses == 1:
		body += " 1 job runs now, one time."
	case misses > 1:
		body += fmt.Sprintf(" %d jobs run now, one time each.", misses)
	}
	if _, err := c.Alerts.Raise(ctx, alerts.RaiseOpts{Kind: alerts.KindPauseEnded, Subject: "pause-ended/" + p.ID,
		Title: p.Label + " resumed", Body: body, TrayOnly: true}); err != nil {
		c.log.Warn("raise pause_ended", "pause", p.ID, "error", err)
	}
}

// heldFire skips a schedule fire that a pause holds. It counts the skip
// and, with missed once, keeps the fire for the end of the pause.
func (c *ControlPlane) heldFire(ctx context.Context, r schedule.Row, kind, harnessName string) bool {
	p, err := c.Pauses.Cover(ctx, r.WorkspaceID, r.JobID, kind, harnessName)
	if err != nil {
		c.log.Warn("pause check", "job", r.JobName, "error", err)
		return false
	}
	if p == nil {
		return false
	}
	if err := c.Pauses.Skipped(ctx, *p, r.WorkspaceID, r.JobID, r.Idx); err != nil {
		c.log.Warn("pause skip", "job", r.JobName, "error", err)
	}
	c.log.InfoContext(ctx, "schedule.paused", "workspace", r.WorkspaceID, "job", r.JobName, "idx", r.Idx,
		"pause", p.ID, "missed", p.Missed)
	return true
}

// heldItem defers a queue row that a pause holds, until the pause ends or
// for pauseRecheck. A launch by a person passes.
func (c *ControlPlane) heldItem(ctx context.Context, item *dispatch.QueueItem, kind, harnessName string, manual bool) bool {
	if manual {
		return false
	}
	p, err := c.Pauses.Cover(ctx, item.WorkspaceID, item.JobID, kind, harnessName)
	if err != nil {
		c.log.Warn("pause check", "queue_id", item.ID, "error", err)
		return false
	}
	if p == nil {
		return false
	}
	until := c.now().Add(pauseRecheck)
	if p.Until != nil {
		if end, err := time.Parse(time.RFC3339, *p.Until); err == nil && end.Before(until) {
			until = end
		}
	}
	if err := c.queue.Defer(ctx, item.ID, until, dispatch.DeferPaused); err != nil {
		c.log.Warn("queue defer for pause", "queue_id", item.ID, "error", err)
	}
	return true
}

var _ pauses.EndHook = (*ControlPlane)(nil)

// backupTakesRun reports whether the backup of harness takes the jobs of the
// run that hit its limit.
func (c *ControlPlane) backupTakesRun(ctx context.Context, harness, runID string) bool {
	run, err := c.Runs.Get(ctx, runID)
	if err != nil || run.JobID == "" {
		return false
	}
	kind := cmp.Or(run.Kind, dispatch.KindJob)
	j, _ := c.findJobKind(ctx, run.Workspace, run.JobID, kind)
	if j == nil {
		return false
	}
	kit := c.Workspaces.OwnerKit(ctx, run.Workspace, run.JobName)
	rt := c.route(ctx, pauses.RouteOpts{WorkspaceID: run.Workspace, JobID: run.JobID, Kind: kind, Harness: harness}, j, kit)
	return rt.BackupFor != ""
}

// RunLimited reruns a run that a usage limit stopped partway on the backup
// of its harness. It queues a launch that routes when it starts. The hop
// count stops a chain of limited backups.
func (c *ControlPlane) RunLimited(ctx context.Context, run *runs.Run) {
	kind := cmp.Or(run.Kind, dispatch.KindJob)
	j, _ := c.findJobKind(ctx, run.Workspace, run.JobID, kind)
	if run.JobID == "" || j == nil || outsideAgent(j) {
		return
	}
	kit := c.Workspaces.OwnerKit(ctx, run.Workspace, run.JobName)
	rt := c.route(ctx, pauses.RouteOpts{WorkspaceID: run.Workspace, JobID: run.JobID, Kind: kind, Harness: j.ResolvedHarness(kit)}, j, kit)
	if rt.BackupFor == "" || rt.Harness == run.Harness {
		return
	}
	cfg, _ := config.Load()
	chain, _ := cfg.BackupChain(rt.BackupFor)
	if c.backupHops(ctx, run) > len(chain) {
		c.log.Info("backup rerun stopped: hop limit", "run_id", run.ID, "job", run.JobName)
		return
	}
	lopts, err := c.Launcher.FromRun(ctx, run, run.Reason)
	if err != nil {
		c.log.Warn("backup rerun", "run_id", run.ID, "error", err)
		return
	}
	// The rerun keeps the chat, so its reply goes back to the channel.
	lopts.ConversationID = run.ConversationID
	first, latest := "", ""
	if run.Trigger != nil {
		first = run.Trigger.Vars["text"]
	}
	if run.ConversationID != "" && c.Conversations != nil {
		// A reopened turn answers a later message than the first trigger.
		if m, err := c.Conversations.LastUserMessage(ctx, run.ConversationID); err == nil && m != nil {
			latest = m.Text
		}
	}
	switch {
	case kind != runs.KindJob:
		lopts.Wake = &runs.WakeOpts{Body: lopts.Prompt, Message: cmp.Or(latest, first)}
		lopts.Prompt = ""
	case latest != "" && latest != first:
		lopts.Prompt = strings.TrimSpace(lopts.Prompt + "\n\nLatest message: " + latest)
	}
	lopts.Routed, lopts.BackupFor, lopts.Harness = true, "", ""
	lopts.TraceID = run.TraceID
	item := lopts.QueueItem(dispatch.ConnectorManual)
	item.Launch.PreviousRunID = run.ID
	if err := c.queue.Enqueue(ctx, item); err != nil {
		c.log.Warn("backup rerun queue", "run_id", run.ID, "error", err)
	}
}

// backupHops counts the runs of a rerun chain that ran on a backup.
func (c *ControlPlane) backupHops(ctx context.Context, run *runs.Run) int {
	n := 0
	for i := 0; run != nil && i < 16; i++ {
		if run.BackupFor != "" {
			n++
		}
		if run.PreviousRunID == "" {
			break
		}
		run, _ = c.Runs.Get(ctx, run.PreviousRunID)
	}
	return n
}

var _ runs.LimitHook = (*ControlPlane)(nil)
