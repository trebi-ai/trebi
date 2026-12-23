package daemon

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/url"
	"time"

	"github.com/trebi-ai/trebi/internal/alerts"
	"github.com/trebi-ai/trebi/internal/artifacts"
	"github.com/trebi-ai/trebi/internal/connectors"
	"github.com/trebi-ai/trebi/internal/conversations"
	"github.com/trebi-ai/trebi/internal/dispatch"
	"github.com/trebi-ai/trebi/internal/email"
	"github.com/trebi-ai/trebi/internal/job"
	"github.com/trebi-ai/trebi/internal/pauses"
	"github.com/trebi-ai/trebi/internal/runs"
	"github.com/trebi-ai/trebi/internal/schedule"
	"github.com/trebi-ai/trebi/internal/secrets"
)

// FireDue claims due schedule rows and launches runs (exported for tests).
func (c *ControlPlane) FireDue(ctx context.Context) {
	due, err := c.Schedule.ClaimDue(ctx, time.Now().UTC(), 20)
	if err != nil {
		c.log.Warn("schedule claim", "error", err)
		return
	}
	for _, r := range due {
		c.fireOne(ctx, r)
	}
}

func (c *ControlPlane) scheduleTicker(ctx context.Context) {
	iv := c.Opts.ScheduleInterval
	if iv <= 0 {
		iv = 15 * time.Second
	}
	t := time.NewTicker(iv)
	defer t.Stop()
	for {
		select {
		case <-ctx.Done():
			return
		case <-t.C:
			if c.draining(ctx) {
				continue
			}
			c.FireDue(ctx)
		}
	}
}

// fireOne launches one claimed schedule entry. ClaimDue already advanced next_due_at.
// The lookup carries no kind filter: assistant and agent rows fire with their own
// kind instead of being orphan-deleted. Auth/limit gates create a failed run so
// the attempt is visible; a false when: gate ends a Skipped run and launches nothing.
func (c *ControlPlane) fireOne(ctx context.Context, r schedule.Row) {
	if r.ArtifactID != "" {
		c.fireArtifact(ctx, r)
		return
	}
	j, path := c.findJob(ctx, r.WorkspaceID, r.JobID)
	if j == nil {
		c.log.Info("schedule orphan deleted", "workspace", r.WorkspaceID, "job", r.JobName, "idx", r.Idx)
		if err := c.Schedule.Delete(ctx, r.WorkspaceID, r.JobID, r.Idx); err != nil {
			c.log.Warn("schedule orphan delete", "job", r.JobName, "error", err)
		}
		return
	}
	if j.Disabled {
		return
	}
	if outsideAgent(j) {
		c.log.Warn("schedule skipped: the job is not in an agent", "workspace", r.WorkspaceID, "job", r.JobName)
		return
	}
	kit := c.Workspaces.OwnerKit(ctx, r.WorkspaceID, r.JobName)
	rt := c.route(ctx, pauses.RouteOpts{WorkspaceID: r.WorkspaceID, JobID: r.JobID, Kind: j.Kind, Harness: j.ResolvedHarness(kit)}, j, kit)
	if c.heldFire(ctx, r, j.Kind, rt.Harness) {
		return
	}
	if r.Idx == -1 {
		since := time.Now().UTC().AddDate(0, 0, -7)
		if r.LastFiredAt != "" {
			if parsed, err := time.Parse(time.RFC3339, r.LastFiredAt); err == nil {
				since = parsed
			}
		}
		block, err := c.Workspaces.ReportBlock(ctx, r.WorkspaceID, r.JobName, since)
		if err != nil {
			c.log.Warn("report block", "job", r.JobName, "error", err)
			return
		}
		if _, _, wr := c.evalWhenGate(ctx, j, r, path); wr != nil {
			c.recordWhenSkip(ctx, j, r, *wr)
			return
		}
		_, _, err = c.launchAgentWake(ctx, agentWake{
			WorkspaceID: r.WorkspaceID, AgentID: r.JobID, Reason: runs.ReasonReport,
			Message: block, Connector: dispatch.ConnectorSchedule,
		})
		if errors.Is(err, runs.ErrJobArchived) {
			c.log.Debug("report fire skipped: archived", "job", r.JobName)
		} else if err != nil {
			c.log.Warn("report fire", "job", r.JobName, "error", err)
			c.raiseActionsFault(ctx, r, err)
		}
		c.markFired(ctx, r)
		return
	}
	prompt, inputs, gate := c.evalWhenGate(ctx, j, r, path)
	if gate != nil {
		c.recordWhenSkip(ctx, j, r, *gate)
		return
	}
	d := j.LaunchDefaultsOn(kit, rt.Harness)
	harness := d.Harness
	cwd := d.WorkingDir
	if cwd == "" {
		cwd = dirOf(path)
	}
	// Operators (assistant, agent) wake through the composer; the gate has
	// already var-expanded the body (Part F.3).
	var wake *runs.WakeOpts
	if j.Kind != runs.KindJob {
		wake = &runs.WakeOpts{Body: prompt}
		prompt = ""
	}
	lopts := runs.LaunchOpts{
		CreateOpts: runs.CreateOpts{
			WorkspaceID:   r.WorkspaceID,
			JobID:         r.JobID,
			JobName:       r.JobName,
			Kind:          j.Kind,
			Reason:        runs.ReasonSchedule,
			Harness:       harness,
			BackupFor:     rt.BackupFor,
			Model:         d.Model,
			PromptPreview: trunc(prompt, 200),
			Inputs:        inputs,
			MaxDurationMS: d.MaxDurationMS,
			IdleTimeoutMS: d.IdleTimeoutMS,
			KeepAliveMS:   d.KeepAliveMS,
			NudgeMS:       d.NudgeMS,
			WorkingDir:    cwd,
			Runtime:       j.Runtime,
			FolderEnv:     d.FolderEnv,
		},
		Prompt:    prompt,
		Wake:      wake,
		Memory:    c.memoryLaunch(ctx, r.WorkspaceID, j),
		StateDecl: j.State,
		Kit:       kit,
		JobSkills: j.Skills, JobConnectors: j.Connectors, JobSend: j.ConnectorSend,
		IfRunning: d.IfRunning,
		Env:       d.Env,
		Effort:    d.Effort,
		Routed:    true,
		Hot:       &runs.HotInput{FromNotes: true},
	}
	if reason := c.harnessBlocked(ctx, harness); reason != "" {
		end := runs.EndAuth
		if reason == dispatch.BlockLimitExceeded {
			end = runs.EndLimit
		}
		c.log.Info("schedule skip harness", "job", r.JobName, "harness", harness, "reason", reason)
		if _, err := c.Runs.FailBeforeLaunch(ctx, lopts, end, map[string]string{
			"harness": harness,
			"reason":  string(reason),
			"message": "schedule: harness " + harness + " blocked (" + string(reason) + ")",
		}); err != nil {
			c.log.Warn("schedule fail before launch", "job", r.JobName, "error", err)
		}
		c.markFired(ctx, r)
		return
	}
	run, _, err := c.Runs.CreateAndLaunch(ctx, lopts)
	if errors.Is(err, runs.ErrRunActive) {
		if _, qerr := c.queueFire(ctx, &lopts, dispatch.ConnectorSchedule); qerr != nil {
			c.log.Warn("schedule queue", "job", r.JobName, "error", qerr)
		}
		c.markFired(ctx, r)
		return
	}
	if errors.Is(err, secrets.ErrSourceLocked) {
		if _, qerr := c.queueFireBlocked(ctx, &lopts, dispatch.BlockSecretsLocked, dispatch.ConnectorSchedule); qerr != nil {
			c.log.Warn("schedule queue", "job", r.JobName, "error", qerr)
		}
		c.markFired(ctx, r)
		return
	}
	if errors.Is(err, runs.ErrToolsMissing) {
		if _, qerr := c.queueFireBlocked(ctx, &lopts, dispatch.BlockToolsMissing, dispatch.ConnectorSchedule); qerr != nil {
			c.log.Warn("schedule queue", "job", r.JobName, "error", qerr)
		}
		c.markFired(ctx, r)
		return
	}
	if errors.Is(err, runs.ErrPaused) {
		return
	}
	if errors.Is(err, runs.ErrJobArchived) {
		c.log.Debug("schedule fire skipped: archived", "job", r.JobName)
		return
	}
	if err != nil {
		c.log.Warn("schedule fire", "job", r.JobName, "error", err)
		if c.raiseActionsFault(ctx, r, err) {
			c.markFired(ctx, r)
			return
		}
		if run == nil {
			if _, ferr := c.Runs.FailBeforeLaunch(ctx, lopts, runs.EndLaunch, map[string]string{
				"message": err.Error(),
			}); ferr != nil {
				c.log.Warn("schedule fail before launch", "job", r.JobName, "error", ferr)
			}
		}
	}
	c.markFired(ctx, r)
}

// queueFire puts a schedule or follow-up fire in the queue behind the live
// run of its job. The when: gate already ran, so the row holds the gated
// prompt. A full queue drops the fire and raises the flood alert.
func (c *ControlPlane) queueFire(ctx context.Context, lopts *runs.LaunchOpts, connector string) (string, error) {
	item := lopts.QueueItem(connector)
	if err := c.queue.Enqueue(ctx, item); err != nil {
		if errors.Is(err, dispatch.ErrLaneFull) {
			c.raiseFlood(ctx, lopts.WorkspaceID, lopts.JobName, connector)
		} else {
			c.log.Warn("schedule queue", "job", lopts.JobName, "error", err)
		}
		return "", err
	}
	return item.ID, nil
}

// queueFireBlocked queues a schedule or follow-up fire as a blocked row. The
// row waits for the reason to clear, and the drain loop then releases it.
func (c *ControlPlane) queueFireBlocked(ctx context.Context, lopts *runs.LaunchOpts, reason dispatch.BlockReason, connector string) (string, error) {
	item := lopts.QueueItem(connector)
	if err := c.queue.Enqueue(ctx, item); err != nil {
		if errors.Is(err, dispatch.ErrLaneFull) {
			c.raiseFlood(ctx, lopts.WorkspaceID, lopts.JobName, connector)
		} else {
			c.log.Warn("schedule queue", "job", lopts.JobName, "error", err)
		}
		return "", err
	}
	if err := c.queue.MarkBlocked(ctx, item.ID, reason); err != nil {
		c.log.Warn("schedule block", "job", lopts.JobName, "error", err)
	}
	return item.ID, nil
}

// agentWake is one agent (or report) wake built by the schedule and
// follow-up fire paths.
type agentWake struct {
	WorkspaceID, AgentID string
	Reason               runs.RunReason
	Message              string
	FollowUpID           string
	ContinueLast         bool
	Connector            string
}

// followUpContinueMS is the session.continue window of a follow-up: it
// continues the newest session of the agent with no time limit.
const followUpContinueMS = int64(365 * 24 * 60 * 60 * 1000)

// launchAgentWake builds and launches one agent wake (or report fire). It
// returns the run id or the queue item id that holds the wake.
func (c *ControlPlane) launchAgentWake(ctx context.Context, w agentWake) (runID, queueID string, err error) { //nolint:gocyclo,funlen // one branch per wake reason
	row, err := c.Workspaces.JobByID(ctx, w.AgentID)
	if err != nil {
		return "", "", err
	}
	if row.WorkspaceID != w.WorkspaceID {
		return "", "", fmt.Errorf("job %s is not in workspace %s", w.AgentID, w.WorkspaceID)
	}
	j := c.parseJob(ctx, *row)
	if j == nil {
		return "", "", fmt.Errorf("parse job %s", row.Name)
	}
	kit := c.Workspaces.OwnerKit(ctx, w.WorkspaceID, row.Name)
	rt := c.route(ctx, pauses.RouteOpts{WorkspaceID: w.WorkspaceID, JobID: row.ID, Kind: j.Kind, Harness: j.ResolvedHarness(kit)}, j, kit)
	d := j.LaunchDefaultsOn(kit, rt.Harness)
	cwd := d.WorkingDir
	if cwd == "" {
		cwd = dirOf(row.Path)
	}
	convID, convKey := "", ""
	var continueMS int64
	var coalesce string
	switch {
	case w.Reason == runs.ReasonReport:
		if c.Conversations != nil {
			if id, err := c.Conversations.EnsureForChannel(ctx, w.WorkspaceID, row.ID,
				conversations.Address{Connector: conversations.ChannelEmail, Room: "report:" + row.ID}); err == nil {
				if conv, err := c.Conversations.Get(ctx, id); err == nil {
					convID, convKey = conv.ID, conv.Key
				}
			}
		}
	case w.ContinueLast:
		if err := c.Store.DB().QueryRowContext(ctx, `SELECT id, key FROM conversations
			WHERE workspace_id = ? AND operator_id = ? ORDER BY COALESCE(last_activity_at, created_at) DESC, id DESC LIMIT 1`,
			w.WorkspaceID, row.ID).Scan(&convID, &convKey); err == nil && convKey != "" {
			continueMS = followUpContinueMS
			coalesce = w.Message
		} else {
			convID, convKey = "", ""
		}
	}
	kind := j.Kind
	if kind == "" {
		kind = runs.KindAgent
	}
	var hot *runs.HotInput
	switch w.Reason {
	case runs.ReasonReport:
		hot = &runs.HotInput{FromNotes: true}
	case runs.ReasonFollowUp:
		hot = &runs.HotInput{Text: w.Message}
	}
	lopts := runs.LaunchOpts{
		CreateOpts: runs.CreateOpts{
			WorkspaceID: w.WorkspaceID, JobID: row.ID, JobName: row.Name, Kind: kind,
			Reason: w.Reason, Harness: d.Harness, BackupFor: rt.BackupFor, Model: d.Model,
			ConversationID: convID, ConversationKey: convKey,
			MaxDurationMS: d.MaxDurationMS, IdleTimeoutMS: d.IdleTimeoutMS,
			KeepAliveMS: d.KeepAliveMS, NudgeMS: d.NudgeMS,
			WorkingDir: cwd, Runtime: j.Runtime, FolderEnv: d.FolderEnv,
			FollowUpID: w.FollowUpID,
		},
		Wake: &runs.WakeOpts{Message: w.Message}, CoalesceText: coalesce,
		Conversation: convKey != "", ContinueMS: continueMS,
		Memory: c.memoryLaunch(ctx, w.WorkspaceID, j), StateDecl: j.State,
		Kit: kit, JobSkills: j.Skills, JobConnectors: j.Connectors, JobSend: j.ConnectorSend,
		IfRunning: d.IfRunning, Env: d.Env, Effort: d.Effort, Routed: true, Hot: hot,
	}
	run, _, lerr := c.Runs.CreateAndLaunch(ctx, lopts)
	switch {
	case errors.Is(lerr, runs.ErrRunActive):
		qid, qerr := c.queueFire(ctx, &lopts, w.Connector)
		if qerr != nil {
			return "", qid, qerr
		}
		return "", qid, nil
	case errors.Is(lerr, secrets.ErrSourceLocked):
		qid, qerr := c.queueFireBlocked(ctx, &lopts, dispatch.BlockSecretsLocked, w.Connector)
		return "", qid, qerr
	case errors.Is(lerr, runs.ErrToolsMissing):
		qid, qerr := c.queueFireBlocked(ctx, &lopts, dispatch.BlockToolsMissing, w.Connector)
		return "", qid, qerr
	case errors.Is(lerr, runs.ErrJobArchived):
		return "", "", lerr
	case lerr != nil:
		return "", "", lerr
	}
	return run.ID, "", nil
}

// raiseFlood opens one inbox item for a job whose queue is full. The alert
// cooldown keeps it to one item for each job and hour.
func (c *ControlPlane) raiseFlood(ctx context.Context, workspaceID, jobName, source string) {
	if c.Alerts == nil {
		return
	}
	if _, err := c.Alerts.Raise(ctx, alerts.RaiseOpts{
		Kind:        alerts.KindTriggerFlood,
		WorkspaceID: workspaceID,
		JobName:     jobName,
		For:         alerts.For{Agent: jobName},
		Body:        fmt.Sprintf("%d runs of this job already wait to start, so Trebi drops the new ones.", dispatch.LaneCap),
		Hint:        "Let the job run less often, or make its runs shorter.",
	}); err != nil {
		c.log.Warn("flood alert", "job", jobName, "source", source, "error", err)
	}
}

// raiseRouteWait asks a person to choose a route for a conversation. It
// returns the id of the Inbox item.
func (c *ControlPlane) raiseRouteWait(ctx context.Context, w connectors.RouteWait) (string, error) {
	if c.Alerts == nil {
		return "", nil
	}
	reroute := "/v1/events/" + url.PathEscape(w.EventID) + "/reroute"
	choose := func(to, label string) alerts.InboxAction {
		body, _ := json.Marshal(map[string]string{"workspace": w.Workspace, "to": to})
		return alerts.InboxAction{Kind: alerts.ActionRouteChoose, Route: reroute, Label: label, Body: body}
	}
	var acts []alerts.InboxAction
	for _, ch := range w.Choices {
		verb := "Wake "
		if ch.TargetKind == "job" {
			verb = "Run "
		}
		acts = append(acts, choose(ch.RouteID, verb+ch.Target))
	}
	ignore, _ := json.Marshal(map[string]any{"workspace": w.Workspace, "to": "nobody", "ignore": true})
	acts = append(acts,
		alerts.InboxAction{Kind: alerts.ActionRouteChoose, Route: reroute, Label: "Ignore", Body: ignore},
		alerts.InboxAction{Kind: alerts.ActionRouteReview, Label: "Improve routing…",
			Route: "/routing/" + url.PathEscape(w.Connection) + "?workspace=" + url.QueryEscape(w.Workspace) + "&decision=" + url.QueryEscape(w.DecisionID)})
	opts := alerts.RaiseOpts{
		Kind: alerts.KindRouteWait, Subject: alerts.RouteWaitSubject(w.DecisionID, w.EventID),
		Body: w.Summary, WorkspaceID: w.Workspace, Connector: w.Connection, TraceID: w.TraceID, Actions: acts,
	}
	if w.ConnectionTitle != "" {
		opts.Title = "Choose who gets a " + w.ConnectionTitle + " message"
	}
	if w.Failed {
		opts.Hint = "Trebi could not check this message by itself."
	}
	return c.Alerts.Raise(ctx, opts)
}

// raiseActionsFault opens one inbox item for a schedule fire that fails on
// its connector actions, in place of a failed run row. The alert cooldown
// keeps it to one item per job per hour. It reports whether err was an
// action error.
func (c *ControlPlane) raiseActionsFault(ctx context.Context, r schedule.Row, err error) bool {
	if !errors.Is(err, runs.ErrActionsInvalid) && !errors.Is(err, runs.ErrActionsUnsupported) {
		return false
	}
	if c.Alerts == nil {
		return true
	}
	if _, aerr := c.Alerts.Raise(ctx, alerts.RaiseOpts{
		Kind:        alerts.KindActionsInvalid,
		WorkspaceID: r.WorkspaceID,
		JobID:       r.JobID,
		JobName:     r.JobName,
		For:         alerts.For{Agent: r.JobName},
		Body:        actionsFaultText(err),
		Hint:        "Open the job and fix its connections.",
	}); aerr != nil {
		c.log.Warn("actions fault alert", "job", r.JobName, "error", aerr)
	}
	return true
}

// actionsFaultText tells why a job cannot use its connections. The raw
// error goes last.
func actionsFaultText(err error) string {
	why := "A connection in its list is missing, or it cannot do what the job needs."
	if errors.Is(err, runs.ErrActionsUnsupported) {
		why = "Its AI app cannot use connections in this setup."
	}
	return "The job did not start. " + why + " Details: " + err.Error()
}

func (c *ControlPlane) markFired(ctx context.Context, r schedule.Row) {
	if err := c.Schedule.MarkFired(ctx, r, time.Now().UTC()); err != nil {
		c.log.Warn("schedule mark fired", "job", r.JobName, "error", err)
	}
}

// evalWhenGate runs the when: gate of the matching cron/every trigger, and
// fills the prompt with the when vars and the fixed inputs of the trigger.
// The result is nil when the gate fired or the trigger has none. Else it is
// the result of the gate, for the Skipped run row.
func (c *ControlPlane) evalWhenGate(ctx context.Context, j *job.Job, r schedule.Row, path string) (string, map[string]string, *job.WhenResult) {
	prompt := j.Prompt
	cwd, _ := j.ResolvedWorkingDir(c.Workspaces.OwnerKit(ctx, r.WorkspaceID, r.JobName))
	if cwd == "" {
		cwd = dirOf(path)
	}
	for _, tr := range j.Triggers {
		if (tr.Family != "cron" && tr.Family != "every") || tr.Index != r.Idx {
			continue
		}
		if tr.When != nil {
			wr := job.EvalWhen(ctx, tr.When, cwd, j.Env)
			if wr.Error != "" {
				c.log.Warn("when gate error", "job", r.JobName, "error", wr.Error)
				return prompt, nil, &wr
			}
			if wr.Skip || !wr.Fire {
				c.log.Info("when gate skip", "job", r.JobName)
				return prompt, nil, &wr
			}
			for k, v := range wr.Vars {
				prompt = replaceVar(prompt, k, v)
			}
		}
		inputs := j.Fill(&tr, nil, nil).Declared(j.Inputs)
		for k, v := range inputs {
			prompt = replaceVar(prompt, k, v)
		}
		return prompt, inputs, nil
	}
	return prompt, nil, nil
}

// recordWhenSkip writes the Skipped run of a when: gate that did not fire. A
// store error is a log line: the schedule goes on as before the row.
func (c *ControlPlane) recordWhenSkip(ctx context.Context, j *job.Job, r schedule.Row, wr job.WhenResult) {
	reason := runs.ReasonSchedule
	if r.Idx == -1 {
		reason = runs.ReasonReport
	}
	_, err := c.Runs.RecordSkip(ctx, runs.SkipRecord{
		WorkspaceID: r.WorkspaceID, JobID: r.JobID, JobName: r.JobName, Kind: j.Kind, Reason: reason,
		Runtime: j.Runtime, Harness: j.LaunchDefaultsOn(c.Workspaces.OwnerKit(ctx, r.WorkspaceID, r.JobName), "").Harness,
		Trigger: &runs.TriggerCapture{Connector: dispatch.ConnectorSchedule}, When: wr,
	})
	if err != nil {
		c.log.Warn("when gate skip row", "job", r.JobName, "error", err)
	}
}

// fireArtifact refreshes the datasets of an artifact with no LLM. A dataset
// row refreshes that dataset alone and sends nothing. The send row refreshes
// all datasets with a source, then mails the page when the schedule names a
// delivery. A deleted artifact drops its rows.
func (c *ControlPlane) fireArtifact(ctx context.Context, r schedule.Row) {
	defer c.markFired(ctx, r)
	if r.AppSchedule != "" {
		c.AppSchedules.Fire(ctx, r.ArtifactID, r.AppSchedule)
		return
	}
	a, err := c.Artifacts.Get(ctx, r.ArtifactID)
	if errors.Is(err, artifacts.ErrNotFound) {
		if err := c.Schedule.DeleteArtifact(ctx, r.ArtifactID); err != nil {
			c.log.Warn("schedule orphan delete", "artifact_id", r.ArtifactID, "error", err)
		}
		return
	}
	if err != nil {
		c.log.Warn("artifact schedule", "artifact_id", r.ArtifactID, "error", err)
		return
	}
	ro := artifacts.RefreshOpts{ID: a.ID, Dataset: r.Dataset, Reason: artifacts.ReasonSchedule, Actor: "schedule"}
	if r.Dataset == "" {
		ro.Reason = artifacts.ReasonSend
	}
	var invalid *artifacts.InvalidError
	if r.Dataset != "" || a.DatasetCount > 0 {
		// An artifact with datasets but no source has nothing to refresh before it sends.
		if _, err := c.Artifacts.Refresh(ctx, ro); err != nil && (r.Dataset != "" || !errors.As(err, &invalid)) {
			c.log.Warn("artifact refresh", "artifact_id", a.ID, "dataset", r.Dataset, "error", err)
			return
		}
	}
	if r.Dataset != "" || a.Deliver == nil || a.Deliver.Email == nil || c.Email == nil {
		return
	}
	ws, err := c.Workspaces.Get(ctx, a.Workspace)
	if err != nil {
		c.log.Warn("artifact delivery", "artifact_id", a.ID, "error", err)
		return
	}
	if _, err := c.Email.EnsureAddress(ctx, ws.ID, ws.Handle); err != nil {
		c.log.Warn("artifact delivery", "artifact_id", a.ID, "error", err)
		return
	}
	agent := c.artifactAgent(ctx, a)
	if agent == "" && a.OwnerKind == artifacts.OwnerJob {
		c.log.Warn("artifact delivery skipped: the job has no owner agent", "artifact_id", a.ID)
		return
	}
	// No gate: the user set the recipients.
	opts := email.SendOpts{
		WorkspaceID: ws.ID, To: a.Deliver.Email.To, Subject: a.Deliver.Email.Subject,
		Artifact: &email.ArtifactRef{ID: a.ID, Version: a.LatestVersion},
		Agent:    agent, By: email.Sender{Kind: email.SenderAssistant},
	}
	if agent != "" {
		opts.By = email.Sender{Kind: email.SenderAgent, Name: agent}
	}
	if _, err := c.Email.Send(ctx, opts); err != nil {
		c.log.Warn("artifact delivery", "artifact_id", a.ID, "error", err)
	}
}

// artifactAgent is the agent that sends a: the agent that owns it, or the
// owner agent of the job that owns it. The assistant has no agent; it
// sends from the workspace address.
func (c *ControlPlane) artifactAgent(ctx context.Context, a artifacts.Artifact) string {
	if a.OwnerKind == artifacts.OwnerAssistant || a.OwnerID == "" {
		return ""
	}
	row, err := c.Workspaces.JobByID(ctx, a.OwnerID)
	if err != nil {
		return ""
	}
	name := row.Name
	if row.Kind != "agent" {
		name = job.OwnerOf(row.Name)
	}
	return name
}
