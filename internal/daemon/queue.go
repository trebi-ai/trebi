package daemon

import (
	"cmp"
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"maps"
	"math"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"time"

	"github.com/oklog/ulid/v2"

	"github.com/trebi-ai/trebi/internal/audience"
	"github.com/trebi-ai/trebi/internal/chains"
	"github.com/trebi-ai/trebi/internal/config"
	"github.com/trebi-ai/trebi/internal/connectors/protocol"
	"github.com/trebi-ai/trebi/internal/conversations"
	"github.com/trebi-ai/trebi/internal/dispatch"
	"github.com/trebi-ai/trebi/internal/home"
	"github.com/trebi-ai/trebi/internal/job"
	"github.com/trebi-ai/trebi/internal/journal"
	"github.com/trebi-ai/trebi/internal/outbox"
	"github.com/trebi-ai/trebi/internal/pauses"
	"github.com/trebi-ai/trebi/internal/questions"
	"github.com/trebi-ai/trebi/internal/runs"
	"github.com/trebi-ai/trebi/internal/secrets"
	"github.com/trebi-ai/trebi/internal/store"
	"github.com/trebi-ai/trebi/internal/uploads"
	"github.com/trebi-ai/trebi/internal/workspaces"
)

// wakeRecapN is the message count folded into a composed wake recap.
const wakeRecapN = 10

// lane is one FIFO stream of pending queue rows. chat marks a lane whose next
// row is a wake from the chat of an agent.
type lane struct {
	ws, jobID, kind, conv string
	chat                  bool
}

// maxChatLaunches is how many agent chats launch at the same time.
const maxChatLaunches = 4

// launchTable holds the launches of the queue worker that are in progress.
// The wakes of agent chats launch at the same time, one for each
// conversation. All other lanes launch one after the other.
type launchTable struct {
	mu     sync.Mutex
	chats  map[string]bool // chatKey of each conversation that launches
	rows   map[string]bool // the claimed queue rows
	serial bool            // a pass over the other lanes runs
	// freed gives a signal when a launch ends: a row can wait behind it.
	freed chan struct{}
}

func newLaunchTable() *launchTable {
	return &launchTable{chats: map[string]bool{}, rows: map[string]bool{}, freed: make(chan struct{}, 1)}
}

func chatKey(jobID, conv string) string { return jobID + "\x00" + conv }

// takeChat marks a conversation as in launch. It reports false when the
// conversation launches already, or when limit conversations do.
func (t *launchTable) takeChat(key string, limit int) bool {
	t.mu.Lock()
	defer t.mu.Unlock()
	if t.chats[key] || len(t.chats) >= limit {
		return false
	}
	t.chats[key] = true
	return true
}

func (t *launchTable) freeChat(key string) {
	t.mu.Lock()
	delete(t.chats, key)
	t.mu.Unlock()
	t.signal()
}

func (t *launchTable) takeSerial() bool {
	t.mu.Lock()
	defer t.mu.Unlock()
	if t.serial {
		return false
	}
	t.serial = true
	return true
}

func (t *launchTable) freeSerial() {
	t.mu.Lock()
	t.serial = false
	t.mu.Unlock()
	t.signal()
}

func (t *launchTable) signal() {
	select {
	case t.freed <- struct{}{}:
	default:
	}
}

func (t *launchTable) addRow(id string) {
	t.mu.Lock()
	t.rows[id] = true
	t.mu.Unlock()
}

func (t *launchTable) dropRow(id string) {
	t.mu.Lock()
	delete(t.rows, id)
	t.mu.Unlock()
}

func (t *launchTable) liveRows() []string {
	t.mu.Lock()
	defer t.mu.Unlock()
	return slices.Collect(maps.Keys(t.rows))
}

// queueWorker launches the due rows on a new row, at the end of a launch, and
// on each tick. The ticker serves the rows that wait for a time or a block.
func (c *ControlPlane) queueWorker(ctx context.Context) {
	iv := c.Opts.QueueInterval
	if iv <= 0 {
		iv = 2 * time.Second
	}
	t := time.NewTicker(iv)
	defer t.Stop()
	for {
		tick := false
		select {
		case <-ctx.Done():
			return
		case <-t.C:
			tick = true
		case <-c.queue.Wake():
		case <-c.launches.freed:
		}
		if c.draining(ctx) {
			continue
		}
		if tick {
			c.sweepQueue(ctx)
		}
		c.drainQueue(ctx)
	}
}

// Retry policies of the outbox kinds (plan 2026-09-28 A.2).
var (
	channelPolicy = outbox.Policy{Base: 5 * time.Second, Max: 5 * time.Minute, Attempts: 5}   //nolint:gochecknoglobals // static policy
	emailPolicy   = outbox.Policy{Base: 30 * time.Second, Max: 10 * time.Minute, Attempts: 5} //nolint:gochecknoglobals // static policy
)

// outboxPruneEvery is how often the outbox worker prunes old rows.
const outboxPruneEvery = time.Hour

// outboxWorker sends due outbox rows and pulses typing. It skips a tick
// under shadow or drain (plan G.3), and prunes old rows once an hour.
func (c *ControlPlane) outboxWorker(ctx context.Context) {
	iv := c.Opts.OutboxInterval
	if iv <= 0 {
		iv = time.Second
	}
	t := time.NewTicker(iv)
	defer t.Stop()
	var lastPrune time.Time
	for {
		select {
		case <-ctx.Done():
			return
		case <-t.C:
			if c.Opts.Shadow || c.draining(ctx) {
				continue
			}
			now := time.Now()
			if err := c.Outbox.SendDue(ctx, now); err != nil {
				c.log.Warn("outbox send due", "error", err)
			}
			if c.Channels != nil {
				if err := c.Channels.PulseTyping(ctx, now); err != nil {
					c.log.Warn("channel typing", "error", err)
				}
			}
			if now.Sub(lastPrune) >= outboxPruneEvery {
				lastPrune = now
				if err := c.Outbox.Prune(ctx, now); err != nil {
					c.log.Warn("outbox prune", "error", err)
				}
				c.pruneEmailContent(ctx, now)
				c.expireHeldSends(ctx, now)
			}
		}
	}
}

// expireHeldSends cancels the held sends that nobody decided in time and
// closes their inbox items. The hourly tick makes an expiry late by up to
// one hour.
func (c *ControlPlane) expireHeldSends(ctx context.Context, now time.Time) {
	rows, err := c.Outbox.ExpireHeld(ctx, now)
	if err != nil {
		c.log.Warn("outbox expire held", "error", err)
	}
	if c.Alerts == nil {
		return
	}
	for _, r := range rows {
		if err := c.Alerts.ResolveSubject(ctx, "send/held/"+r.ID, outbox.ReasonExpired); err != nil {
			c.log.Warn("send held resolve", "row", r.ID, "error", err)
		}
	}
}

// sweepQueue makes the rows due whose claim or block is over.
func (c *ControlPlane) sweepQueue(ctx context.Context) {
	if c.Policy != nil {
		c.Policy.PruneIdle(c.now())
	}
	if _, err := c.queue.ReclaimStale(ctx, 2*time.Minute, c.launches.liveRows()); err != nil {
		c.log.Warn("queue reclaim", "error", err)
	}
	c.releaseAuthBlocks(ctx)
}

// drainQueue starts the launches of the due lanes and does not wait for them.
func (c *ControlPlane) drainQueue(ctx context.Context) {
	var serial []lane
	for _, l := range c.queueLanes(ctx) {
		if !l.chat {
			serial = append(serial, l)
			continue
		}
		if key := chatKey(l.jobID, l.conv); c.launches.takeChat(key, maxChatLaunches) {
			c.wg.Go(func() {
				defer c.launches.freeChat(key)
				c.dispatchLane(ctx, l)
			})
		}
	}
	if len(serial) == 0 || !c.launches.takeSerial() {
		return
	}
	c.wg.Go(func() {
		defer c.launches.freeSerial()
		for _, l := range serial {
			c.dispatchSerial(ctx, l)
		}
	})
}

// releaseAuthBlocks requeues items blocked on auth_missing or
// limit_exceeded once the harness stamp is ok again, items blocked on
// secrets_locked once their sources are ready, and items blocked on
// tools_missing once the tool asks of the job close. A "Not now" on the ask
// cancels the item. Recovery must drain without a manual requeue.
func (c *ControlPlane) releaseAuthBlocks(ctx context.Context) {
	rows, err := c.Store.DB().QueryContext(ctx, `
		SELECT id, workspace_id, job_id, `+store.JobNameSQL("event_queue.job_id")+`, kind, block_reason, COALESCE(updated_at, '') FROM event_queue
		WHERE status='blocked' AND block_reason IN (?, ?, ?, ?)`,
		string(dispatch.BlockAuthMissing), string(dispatch.BlockLimitExceeded), string(dispatch.BlockSecretsLocked),
		string(dispatch.BlockToolsMissing))
	if err != nil {
		c.log.Warn("list auth-blocked queue", "error", err)
		return
	}
	defer rows.Close()
	type blocked struct{ id, ws, job, name, kind, reason, updated string }
	var list []blocked
	for rows.Next() {
		var r blocked
		if rows.Scan(&r.id, &r.ws, &r.job, &r.name, &r.kind, &r.reason, &r.updated) == nil {
			list = append(list, r)
		}
	}
	if err := rows.Err(); err != nil {
		c.log.Warn("list auth-blocked queue", "error", err)
		return
	}
	for _, r := range list {
		if r.reason == string(dispatch.BlockToolsMissing) {
			c.releaseToolsBlock(ctx, r.id, r.ws, r.job)
			continue
		}
		j, _ := c.findJobKind(ctx, r.ws, r.job, r.kind)
		name := "claude"
		kind := cmp.Or(r.kind, "job")
		var refs []string
		if j != nil {
			kit := c.Workspaces.OwnerKit(ctx, r.ws, r.name)
			name = j.ResolvedHarness(kit)
			name = c.route(ctx, pauses.RouteOpts{WorkspaceID: r.ws, JobID: r.job, Kind: kind, Harness: name}, j, kit).Harness
			refs = j.SecretRefs(kit)
		}
		if r.reason == string(dispatch.BlockSecretsLocked) {
			if !c.secretsReleased(ctx, refs, r.updated) {
				continue
			}
		} else if c.blockedFor(ctx, kind, name) != "" {
			continue
		}
		if err := c.queue.Requeue(ctx, r.id); err != nil {
			c.log.Warn("requeue after auth", "queue_id", r.id, "error", err)
		}
	}
}

// releaseToolsBlock requeues or cancels an item that waits for a tool.
func (c *ControlPlane) releaseToolsBlock(ctx context.Context, id, ws, job string) {
	if c.Toolbed == nil {
		return
	}
	release, drop := c.Toolbed.Released(ctx, ws, job)
	switch {
	case drop:
		if err := c.queue.Cancel(ctx, id); err != nil {
			c.log.Warn("cancel after tool declined", "queue_id", id, "error", err)
		}
	case release:
		if err := c.queue.Requeue(ctx, id); err != nil {
			c.log.Warn("requeue after tool", "queue_id", id, "error", err)
		}
	}
}

// route is the harness that runs a launch of j: its own, or its backup when
// it is near a limit. A failure keeps the harness of the job.
func (c *ControlPlane) route(ctx context.Context, o pauses.RouteOpts, j *job.Job, kit *job.KitYAML) pauses.Route {
	o.NoBackup = !j.BackupAllowed(kit)
	cfg, _ := config.Load()
	rt, err := c.Pauses.Route(ctx, cfg, o)
	if err != nil {
		c.log.Warn("backup route", "job", o.JobID, "harness", o.Harness, "error", err)
		return pauses.Route{Harness: o.Harness}
	}
	return rt
}

// secretsRetryAfter is how long a secrets_locked row waits before one retry,
// when the job names no secret that the status can check.
const secretsRetryAfter = time.Minute

// secretsReleased reports whether a row blocked on a locked source can run
// again. With known secret names, every source must be ready. Otherwise the
// row retries once after secretsRetryAfter, so a lock does not make churn.
func (c *ControlPlane) secretsReleased(ctx context.Context, refs []string, updated string) bool {
	if c.Secrets != nil && len(refs) > 0 {
		states, _, err := c.Secrets.Status(ctx, refs)
		if err == nil {
			for _, st := range states {
				if st != secrets.StateReady {
					return false
				}
			}
			return true
		}
	}
	at, err := time.Parse(time.RFC3339Nano, updated)
	return err != nil || c.now().Sub(at) >= secretsRetryAfter
}

// now is the queue and policy clock.
func (c *ControlPlane) now() time.Time {
	if c.Opts.Now != nil {
		return c.Opts.Now()
	}
	return time.Now()
}

// queueLanes returns distinct lanes with due pending rows. A lane counts
// only when its head row is due (FIFO inside each lane).
func (c *ControlPlane) queueLanes(ctx context.Context) []lane {
	due := c.now().UTC().Format(time.RFC3339)
	rows, err := c.Store.DB().QueryContext(ctx, `
		SELECT DISTINCT workspace_id, job_id, kind, conversation_key,
			kind=? AND connector=? AND conversation_key<>'' AND resume_of IS NULL AND launch_json IS NULL FROM event_queue q
		WHERE status='pending' AND (next_attempt_at IS NULL OR next_attempt_at <= ?)
		AND id = (SELECT MIN(h.id) FROM event_queue h
			WHERE h.status='pending' AND h.job_id=q.job_id
			AND h.kind=q.kind AND h.conversation_key=q.conversation_key)
		LIMIT 50`, dispatch.KindAgent, conversations.ConnectorConversation, due)
	if err != nil {
		c.log.Warn("queue lane query", "error", err)
		return nil
	}
	defer rows.Close()
	var lanes []lane
	for rows.Next() {
		var l lane
		if rows.Scan(&l.ws, &l.jobID, &l.kind, &l.conv, &l.chat) == nil {
			lanes = append(lanes, l)
		}
	}
	return lanes
}

// dispatchSerial launches the next item of a lane that is no chat wake. A
// lane whose conversation launches now waits for the next pass.
func (c *ControlPlane) dispatchSerial(ctx context.Context, l lane) {
	if l.kind == dispatch.KindAgent && l.conv != "" {
		key := chatKey(l.jobID, l.conv)
		if !c.launches.takeChat(key, math.MaxInt) {
			return
		}
		defer c.launches.freeChat(key)
	}
	c.dispatchLane(ctx, l)
}

// dispatchLane claims the next pending item on a lane and launches it.
func (c *ControlPlane) dispatchLane(ctx context.Context, l lane) {
	item, err := c.queue.ClaimNext(ctx, l.jobID, l.kind, l.conv)
	if err != nil || item == nil {
		return
	}
	c.launches.addRow(item.ID)
	defer c.launches.dropRow(item.ID)
	kind := item.Kind
	if kind == "" {
		kind = "job"
	}
	if item.Launch != nil {
		c.launchDeferred(ctx, item)
		return
	}
	// Policy is checked at the claim (plan E.2): a blocked row stays pending
	// with the first allowed attempt time.
	if c.policyDefer(ctx, item) {
		return
	}
	if c.waitMedia(ctx, item) {
		return
	}
	react, ok := c.reactionTurn(ctx, item)
	if !ok {
		return
	}
	if kind == dispatch.KindAssistant {
		// The assistant takes one turn at a time per conversation (plan E.4):
		// the next item waits until the live turn ends.
		if c.assistantTurnActive(ctx, item) {
			_ = c.queue.Defer(ctx, item.ID, c.now().Add(2*time.Second), dispatch.DeferTurn)
			return
		}
		// The assistant is a session; the lane prompts the manager and
		// marks the item done on the result (plan E).
		c.dispatchAssistant(ctx, item, react)
		return
	}
	j, path := c.findJobKind(ctx, l.ws, l.jobID, kind)
	if j == nil || outsideAgent(j) {
		_ = c.queue.MarkBlocked(ctx, item.ID, dispatch.BlockJobMissing)
		return
	}
	if item.ResumeOf != "" {
		c.dispatchResume(ctx, item)
		return
	}
	var batch *batchRun
	if dispatch.IsBatchLane(item.ConversationKey) {
		if batch = c.loadBatch(ctx, item); batch == nil {
			return
		}
	}
	prompt := queuePrompt(item, j)
	if kind != runs.KindJob {
		// The body of an operator is not its message. A channel event
		// carries the message as the text var.
		prompt = cmp.Or(strings.TrimSpace(item.Prompt), strings.TrimSpace(item.Vars["text"]))
		if react != nil {
			prompt = react.text
		}
	}
	if batch != nil {
		prompt = batch.prompt(j.Prompt, kind)
	}
	var continuation *runs.Continuation
	if item.Continues && kind == runs.KindJob {
		continuation = c.continuation(ctx, item, j)
		prompt = continuation.Text
	}
	coalesceText := prompt
	if kind == runs.KindJob && continuation == nil && batch == nil && item.EventID != "" && item.Vars["text"] != "" {
		// A live or continued session has the job prompt; it gets only the message.
		coalesceText = c.messageText(ctx, item)
	}
	convID := c.conversationID(ctx, item.WorkspaceID, item.ConversationKey)
	convKey := item.ConversationKey
	chat := ""  // the chat section of a job that replies in a chat
	msgID := "" // the user row of the message
	fromApp := true
	if item.Connector == conversations.ConnectorConversation && react == nil && convID != "" {
		if m, err := c.Conversations.LastUserMessage(ctx, convID); err == nil && m != nil {
			msgID = m.ID
			fromApp = m.Room == "" || !c.Connectors.IsChannel(m.Instance)
		}
	}
	switch {
	case batch != nil:
		// A batch run has no conversation; the lane key only orders it.
		convID, convKey = "", ""
	case kind == runs.KindJob && item.Connector == conversations.ConnectorConversation && convID != "":
		// A person writes in the app into a chat that this job answers, and the
		// reply stays in the app. Or an answer came back to the chat, and the
		// reply goes to its channel. Send already stored the user row.
		text := item.Prompt
		chat = c.chatSection(ctx, item, convID, fromApp)
		prompt = chat + "\n\n" + expandVars(j.Prompt, item.PromptVars()) + "\n\nMessage: " + text
		coalesceText = text
	default:
		id, key, addr := c.channelConversation(ctx, item, j)
		if id == "" {
			break
		}
		// A channel item of an agent, or of a job that replies in the chat,
		// binds its conversation through the channel pointer, not the lane
		// key (plan G.2). The inbound text becomes the channel-typed user
		// turn, so the reply has a way back (plan G.3).
		convID, convKey = id, key
		if kind == runs.KindAgent && convKey != l.conv {
			// The lane of the channel is not the lane of the chat in the app.
			ck := chatKey(l.jobID, convKey)
			if !c.launches.takeChat(ck, math.MaxInt) {
				_ = c.queue.Defer(ctx, item.ID, c.now().Add(2*time.Second), dispatch.DeferRunActive) // a failure leaves a claim that ReclaimStale takes back
				return
			}
			defer c.launches.freeChat(ck)
		}
		userText := prompt
		if kind == runs.KindJob {
			userText = item.Vars["text"]
			chat = c.chatSection(ctx, item, id, false)
			prompt = chat + "\n\n" + prompt
		}
		// A reaction is not a message: the chat gets no user row.
		if react == nil {
			msgID = c.noteChannelUser(ctx, item, id, addr, userText)
		} else if kind == runs.KindJob {
			prompt += "\n\n" + react.text
		}
	}
	frame, ok := c.chainFrame(ctx, item)
	if !ok {
		return
	}
	// The message of the hot match: the wake message of an operator, or the
	// text of a chat that a job answers. A plain job has none.
	hotMessage := ""
	switch {
	case kind != runs.KindJob:
		hotMessage = prompt
	case chat != "" && item.Connector == conversations.ConnectorConversation:
		hotMessage = item.Prompt
	case chat != "":
		hotMessage = item.Vars["text"]
	}
	viewerID := frame.viewer(ctx, c.Runs)
	var wake *runs.WakeOpts
	var shownQuestions []string
	if kind != runs.KindJob {
		// Operator lane (Part F.3): the item prompt is the wake message; the
		// var-expanded operator body feeds the composer at dispatch time.
		wake = &runs.WakeOpts{
			Body:    expandVars(j.Prompt, item.PromptVars()),
			Message: prompt,
		}
		if batch != nil {
			wake.Body = fillTemplate(j.Prompt, batch.vars)
		} else if meta := c.channelMeta(ctx, item); react == nil && meta != "" {
			// The user turn keeps the plain text; only the agent sees the ids.
			wake.Message += "\n\n" + meta
		}
		if frame != nil {
			wake.Chain = frame.Wake
		}
		wake.Chat = c.wakeChat(ctx, item, convID)
		if convID != "" && c.Conversations != nil {
			wake.Recap = c.Conversations.Recap(ctx, convID, wakeRecapN)
		}
		if kind == runs.KindAgent && batch == nil {
			var quote string
			wake.Questions, quote, shownQuestions = c.questionLines(ctx, item, convID, viewerID)
			if quote != "" {
				// A live session gets only the message, so the quote line goes with it.
				wake.Message += "\n\n" + quote
			}
		}
		prompt = ""
		coalesceText = wake.Message
	}
	if convID != "" && c.Conversations != nil && coalesceText != "" {
		// A live or continued session has no recap, so its text has the messages that Trebi sent.
		if sent := c.Conversations.SentBefore(ctx, convID, msgID); sent != "" {
			coalesceText += "\n\n" + sent
			if continuation != nil {
				continuation.Text = coalesceText
			}
		}
	}
	kit := c.Workspaces.OwnerKit(ctx, item.WorkspaceID, item.JobName)
	rt := c.route(ctx, pauses.RouteOpts{WorkspaceID: item.WorkspaceID, JobID: item.JobID, Kind: kind, Harness: j.ResolvedHarness(kit)}, j, kit)
	harness := rt.Harness
	if c.heldItem(ctx, item, kind, harness, false) {
		return
	}
	if c.waitHarnessUpdate(ctx, item, harness) {
		return
	}
	if reason := c.blockedFor(ctx, kind, harness); reason != "" {
		_ = c.queue.MarkBlocked(ctx, item.ID, reason)
		return
	}
	if !c.markAttempt(ctx, item) {
		return
	}
	c.noteReaction(ctx, convID, react)
	d := j.LaunchDefaultsOn(kit, harness)
	cwd := d.WorkingDir
	if cwd == "" {
		cwd = dirOf(path)
	}
	var trigger *runs.TriggerCapture
	if item.Vars != nil || item.EventID != "" {
		trigger = &runs.TriggerCapture{
			EventID: item.EventID, Connector: item.Connector, Vars: item.Vars,
		}
	}
	var runID string
	var files map[string][]byte
	if batch != nil {
		trigger, runID, files = batch.trigger(item), batch.runID, batch.files()
	}
	run, outcome, err := c.Runs.CreateAndLaunch(ctx, runs.LaunchOpts{
		CreateOpts: runs.CreateOpts{
			ID:              runID,
			WorkspaceID:     item.WorkspaceID,
			JobID:           item.JobID,
			JobName:         item.JobName,
			Kind:            item.Kind,
			Reason:          runsReasonFor(item, frame),
			Harness:         harness,
			BackupFor:       rt.BackupFor,
			Model:           d.Model,
			PromptPreview:   trunc(strings.TrimPrefix(prompt, chat+"\n\n"), 200),
			QueueID:         item.ID,
			ConversationKey: convKey,
			ConversationID:  convID,
			TraceID:         item.TraceID,
			HopID:           item.HopID,
			ChainPath:       frame.path(),
			ViewerID:        viewerID,
			Trigger:         trigger,
			Inputs:          item.Inputs,
			MaxDurationMS:   d.MaxDurationMS,
			IdleTimeoutMS:   d.IdleTimeoutMS,
			KeepAliveMS:     d.KeepAliveMS,
			NudgeMS:         d.NudgeMS,
			WorkingDir:      cwd,
			Runtime:         j.Runtime,
			FolderEnv:       d.FolderEnv,
		},
		Prompt:       prompt,
		CoalesceText: coalesceText,
		Wake:         wake,
		Memory:       c.memoryLaunch(ctx, item.WorkspaceID, j),
		StateDecl:    j.State,
		Kit:          kit,
		JobSkills:    j.Skills, JobConnectors: j.Connectors, JobSend: j.ConnectorSend,
		// A message of a conversation goes into its live run (plan A.6).
		Conversation: convKey != "",
		ContinueMS:   d.ContinueMS,
		Continuation: continuation,
		IfRunning:    d.IfRunning,
		Env:          d.Env,
		Effort:       d.Effort,
		Files:        files,
		Hot:          c.hotInput(ctx, item, batch, kind, hotMessage),
	})
	if err == nil && outcome != "coalesce" && len(shownQuestions) > 0 {
		// A live session got only the message, so only a fresh wake shows the section.
		if serr := c.Questions.Surface(ctx, shownQuestions, c.now()); serr != nil {
			c.log.Warn("question surface", "job_id", item.JobID, "err", serr)
		}
	}
	done := c.finishLaunch(ctx, item, run, outcome, err)
	c.bindHop(ctx, item, run, err, done)
	if !done {
		return
	}
	if item.Kind == runs.KindAgent {
		c.log.Info("agent.woken", "reason", string(runs.ReasonTrigger), "agent", item.JobName)
	}
}

// finishLaunch writes the queue result of one launch. A live run of the
// same job puts the row back to wait; the wait is not an attempt. Only a
// new run counts toward the trigger limit. It reports whether the row is
// done.
func (c *ControlPlane) finishLaunch(ctx context.Context, item *dispatch.QueueItem, run *runs.Run, outcome string, err error) bool {
	if errors.Is(err, runs.ErrRunActive) {
		c.waitRunActive(ctx, item)
		return false
	}
	if errors.Is(err, runs.ErrPaused) {
		if derr := c.queue.Wait(ctx, item.ID, c.now().Add(pauseRecheck), dispatch.DeferPaused); derr != nil {
			c.log.Warn("queue defer for pause", "queue_id", item.ID, "error", derr)
		}
		return false
	}
	if err != nil || run == nil {
		c.log.Warn("queue launch", "job", item.JobName, "queue_id", item.ID, "error", err)
		c.failOrRetry(ctx, item, err, run)
		return false
	}
	if run.Status == runs.StatusFailed && (run.EndReason == runs.EndAuth || run.EndReason == runs.EndLimit ||
		run.EndReason == runs.EndSecretsLocked || run.EndReason == runs.EndToolsMissing) {
		reason := dispatch.BlockAuthMissing
		switch run.EndReason {
		case runs.EndLimit:
			if c.requeueToBackup(ctx, item, run) {
				return false
			}
			reason = dispatch.BlockLimitExceeded
		case runs.EndSecretsLocked:
			reason = dispatch.BlockSecretsLocked
		case runs.EndToolsMissing:
			reason = dispatch.BlockToolsMissing
		}
		_ = c.queue.MarkBlocked(ctx, item.ID, reason)
		return false
	}
	result := run.QueueResult(outcome)
	if result == dispatch.ResultLaunched {
		c.recordPolicy(ctx, item)
	}
	if merr := c.queue.MarkDone(ctx, item.ID, result, run.ID); merr != nil {
		c.log.Warn("queue mark done", "queue_id", item.ID, "error", merr)
	} else {
		c.ackChannel(ctx, item, result)
	}
	return true
}

// requeueToBackup puts a row back to pending when a limit stopped its launch
// and a backup can take it now. The next claim routes the row. It reports
// whether the row went back.
func (c *ControlPlane) requeueToBackup(ctx context.Context, item *dispatch.QueueItem, run *runs.Run) bool {
	kind := cmp.Or(item.Kind, dispatch.KindJob)
	j, _ := c.findJobKind(ctx, item.WorkspaceID, item.JobID, kind)
	if j == nil || (item.Launch != nil && !item.Launch.Routed) {
		return false
	}
	kit := c.Workspaces.OwnerKit(ctx, item.WorkspaceID, item.JobName)
	base := j.ResolvedHarness(kit)
	if item.Launch != nil && item.Launch.Harness != "" {
		base = item.Launch.Harness
	}
	rt := c.route(ctx, pauses.RouteOpts{WorkspaceID: item.WorkspaceID, JobID: item.JobID, Kind: kind, Harness: base}, j, kit)
	if rt.BackupFor == "" || rt.Harness == run.Harness {
		return false
	}
	if err := c.queue.Requeue(ctx, item.ID); err != nil {
		c.log.Warn("requeue to backup", "queue_id", item.ID, "error", err)
		return false
	}
	return true
}

// launchDeferred launches a manual or scheduled request that waited for a
// live run. The launch options come from the current job file; the request
// adds the reason, prompt, wake, inputs, and conversation. The trigger limit
// does not apply.
func (c *ControlPlane) launchDeferred(ctx context.Context, item *dispatch.QueueItem) {
	lr := item.Launch
	j, path := c.findJobKind(ctx, item.WorkspaceID, item.JobID, cmp.Or(item.Kind, dispatch.KindJob))
	if j == nil || outsideAgent(j) {
		_ = c.queue.MarkBlocked(ctx, item.ID, dispatch.BlockJobMissing)
		return
	}
	kit := c.Workspaces.OwnerKit(ctx, item.WorkspaceID, item.JobName)
	harness := cmp.Or(lr.Harness, j.ResolvedHarness(kit))
	var rt pauses.Route
	if lr.Routed {
		rt = c.route(ctx, pauses.RouteOpts{WorkspaceID: item.WorkspaceID, JobID: item.JobID, Kind: cmp.Or(item.Kind, dispatch.KindJob), Harness: harness}, j, kit)
		harness = rt.Harness
	}
	manual := lr.Reason == string(runs.ReasonManual) || lr.Reason == string(runs.ReasonReplay)
	if c.heldItem(ctx, item, cmp.Or(item.Kind, dispatch.KindJob), harness, manual) {
		return
	}
	if c.waitHarnessUpdate(ctx, item, harness) {
		return
	}
	if reason := c.blockedFor(ctx, item.Kind, harness); reason != "" {
		_ = c.queue.MarkBlocked(ctx, item.ID, reason)
		return
	}
	if !c.markAttempt(ctx, item) {
		return
	}
	d := j.LaunchDefaultsOn(kit, harness)
	cwd := cmp.Or(d.WorkingDir, dirOf(path))
	var wake *runs.WakeOpts
	if lr.Wake != nil {
		wake = &runs.WakeOpts{Body: lr.Wake.Body, ExtraPrompt: lr.Wake.ExtraPrompt, Message: lr.Wake.Message}
		if lr.ConversationID != "" && c.Conversations != nil {
			wake.Recap = c.Conversations.Recap(ctx, lr.ConversationID, wakeRecapN)
		}
	}
	runtime := cmp.Or(lr.Runtime, j.Runtime)
	var trigger *runs.TriggerCapture
	if ev := lr.Event; ev != nil {
		trigger = &runs.TriggerCapture{EventID: ev.ID, Connector: ev.Connector, RouteID: ev.RouteID,
			Vars: ev.Vars, Source: runs.TriggerManual}
	}
	run, outcome, err := c.Runs.CreateAndLaunch(ctx, runs.LaunchOpts{
		CreateOpts: runs.CreateOpts{
			WorkspaceID:     item.WorkspaceID,
			JobID:           item.JobID,
			JobName:         item.JobName,
			Kind:            item.Kind,
			Reason:          runs.RunReason(lr.Reason),
			Harness:         harness,
			BackupFor:       rt.BackupFor,
			PreviousRunID:   lr.PreviousRunID,
			ParentRunID:     lr.ParentRunID,
			ParentStepID:    lr.ParentStepID,
			Model:           d.Model,
			PromptPreview:   trunc(lr.Prompt, 200),
			Inputs:          lr.Inputs,
			Trigger:         trigger,
			QueueID:         item.ID,
			FollowUpID:      lr.FollowUpID,
			ConversationKey: item.ConversationKey,
			ConversationID:  lr.ConversationID,
			TraceID:         item.TraceID,
			ChainPath:       lr.ChainPath,
			MaxDurationMS:   d.MaxDurationMS,
			IdleTimeoutMS:   d.IdleTimeoutMS,
			KeepAliveMS:     d.KeepAliveMS,
			NudgeMS:         d.NudgeMS,
			WorkingDir:      cwd,
			Runtime:         runtime,
			FolderEnv:       d.FolderEnv,
		},
		Prompt:    lr.Prompt,
		Wake:      wake,
		Memory:    c.memoryLaunch(ctx, item.WorkspaceID, j),
		StateDecl: j.State,
		Kit:       kit,
		JobSkills: j.Skills, JobConnectors: j.Connectors, JobSend: j.ConnectorSend,
		IfRunning: d.IfRunning,
		Env:       d.Env,
		Effort:    d.Effort,
		Hot:       deferredHot(lr),
	})
	c.finishLaunch(ctx, item, run, outcome, err)
}

// deferredHot is the hot match input of a queued launch. The reason comes
// first: a report fire keeps its report block in Wake.Message, which is not
// a message of a person. A manual launch gets none.
func deferredHot(lr *dispatch.LaunchRequest) *runs.HotInput {
	switch {
	case lr.Reason == string(runs.ReasonSchedule) || lr.Reason == string(runs.ReasonReport):
		return &runs.HotInput{FromNotes: true}
	case lr.Wake != nil && strings.TrimSpace(lr.Wake.Message) != "":
		return &runs.HotInput{Text: lr.Wake.Message}
	}
	return nil
}

// hotTextRunes caps the text of a batch for the hot match.
const hotTextRunes = 4000

// hotInput is the input of the hot match of one queue item: nil for an
// escalation, the events of a batch, the message of an operator or of a
// chat that a job answers, the event of a job, else the own asked notes.
func (c *ControlPlane) hotInput(ctx context.Context, item *dispatch.QueueItem, batch *batchRun, kind, message string) *runs.HotInput {
	switch {
	case item.Connector == "escalation":
		return nil
	case batch != nil:
		var b strings.Builder
		for _, e := range batch.batch.Events {
			b.WriteString(strings.TrimSpace(e.Summary + " " + e.Text))
			b.WriteString("\n")
		}
		text := []rune(b.String())
		return &runs.HotInput{Text: string(text[:min(len(text), hotTextRunes)])}
	case strings.TrimSpace(message) != "":
		return &runs.HotInput{Text: message}
	case kind == runs.KindJob && item.EventID != "":
		var summary, text string
		err := c.Store.DB().QueryRowContext(ctx, `SELECT COALESCE(summary, ''), COALESCE(text, '') FROM events WHERE id = ?`, item.EventID).Scan(&summary, &text)
		if err == nil && strings.TrimSpace(summary+text) != "" {
			return &runs.HotInput{Text: strings.TrimSpace(summary + "\n" + text)}
		}
	}
	return &runs.HotInput{FromNotes: true}
}

// markAttempt counts one launch attempt just before the launch. It marks
// the row dead and returns false when the row has no attempts left.
func (c *ControlPlane) markAttempt(ctx context.Context, item *dispatch.QueueItem) bool {
	n, err := c.queue.MarkAttempt(ctx, item.ID)
	if err != nil {
		c.log.Warn("queue mark attempt", "queue_id", item.ID, "error", err)
		return false
	}
	item.Attempts = n
	if n > dispatch.MaxAttempts {
		if merr := c.queue.MarkDone(ctx, item.ID, dispatch.ResultDead, ""); merr != nil {
			c.log.Warn("queue mark dead", "queue_id", item.ID, "error", merr)
		}
		return false
	}
	return true
}

// waitRunActive puts the row back until the live run of its job ends.
func (c *ControlPlane) waitRunActive(ctx context.Context, item *dispatch.QueueItem) {
	if err := c.queue.Wait(ctx, item.ID, c.now().Add(2*time.Second), dispatch.DeferRunActive); err != nil {
		c.log.Warn("queue wait", "queue_id", item.ID, "error", err)
	}
}

func (c *ControlPlane) dispatchResume(ctx context.Context, item *dispatch.QueueItem) {
	// A live turn of the run makes the resume wait; the wait is not an attempt.
	if prev, err := c.Runs.Get(ctx, item.ResumeOf); err == nil && prev.Status == runs.StatusRunning {
		c.waitRunActive(ctx, item)
		return
	}
	if !c.markAttempt(ctx, item) {
		return
	}
	run, err := c.Launcher.Resume(ctx, item.ResumeOf, runs.ResumeOpts{Reason: runs.ReasonResume, QueueID: item.ID})
	if errors.Is(err, runs.ErrRunActive) {
		c.waitRunActive(ctx, item)
		return
	}
	if err != nil || run == nil {
		c.log.Warn("queue resume", "job", item.JobName, "queue_id", item.ID, "error", err)
		c.failOrRetry(ctx, item, err, run)
		return
	}
	if merr := c.queue.MarkDone(ctx, item.ID, dispatch.ResultLaunched, run.ID); merr != nil {
		c.log.Warn("queue mark done", "queue_id", item.ID, "error", merr)
	}
}

func runsReasonFor(item *dispatch.QueueItem, frame *chainFrame) runs.RunReason {
	if frame != nil {
		return frame.Reason
	}
	if item.Connector == "escalation" {
		return runs.ReasonEscalation
	}
	return runs.ReasonTrigger
}

// chainFrame is the launch frame of a chain hop.
type chainFrame struct{ *chains.LaunchFrame }

func (f *chainFrame) path() []string {
	if f == nil {
		return nil
	}
	return f.Path
}

// viewer returns the viewer id of the run that sent the hop: the hop run
// reads with it. "" takes the viewer of the conversation of the hop run.
func (f *chainFrame) viewer(ctx context.Context, r *runs.Service) string {
	if f == nil || f.FromRunID == "" || r == nil {
		return ""
	}
	from, err := r.Get(ctx, f.FromRunID)
	if err != nil {
		return ""
	}
	v, err := r.ViewerOf(ctx, from)
	if err != nil {
		return ""
	}
	return v.ID
}

// chainFrame reads the frame of a chain row. A row whose hop closed (a
// stopped chain) is skipped, and ok is false.
func (c *ControlPlane) chainFrame(ctx context.Context, item *dispatch.QueueItem) (*chainFrame, bool) {
	if item.HopID == "" || c.Chains == nil {
		return nil, true
	}
	lf, err := c.Chains.LaunchFrame(ctx, item.HopID)
	if errors.Is(err, chains.ErrHopClosed) {
		if merr := c.queue.MarkDone(ctx, item.ID, dispatch.ResultSkipped, ""); merr != nil {
			c.log.Warn("queue mark skipped", "queue_id", item.ID, "error", merr)
		}
		return nil, false
	}
	if err != nil {
		c.log.Warn("chain frame", "hop_id", item.HopID, "error", err)
		return nil, true
	}
	return &chainFrame{lf}, true
}

// bindHop links a chain hop to the run that took it, or fails the hop when
// the launch will not happen.
func (c *ControlPlane) bindHop(ctx context.Context, item *dispatch.QueueItem, run *runs.Run, launchErr error, done bool) {
	if item.HopID == "" || c.Chains == nil {
		return
	}
	if done && run != nil && run.Status != runs.StatusSkipped {
		if err := c.Chains.Bind(ctx, item.HopID, run.ID, run.TurnCount); err != nil {
			c.log.Warn("chain bind", "hop_id", item.HopID, "error", err)
		}
		return
	}
	final := done || errors.Is(launchErr, runs.ErrBudgetExceeded) || errors.Is(launchErr, runs.ErrWorkspaceArchived) ||
		errors.Is(launchErr, runs.ErrJobArchived) || errors.Is(launchErr, runs.ErrActionsInvalid) ||
		errors.Is(launchErr, runs.ErrActionsUnsupported) || item.Attempts >= dispatch.MaxAttempts
	if final && !errors.Is(launchErr, runs.ErrRunActive) && !errors.Is(launchErr, secrets.ErrSourceLocked) &&
		!errors.Is(launchErr, runs.ErrToolsMissing) {
		if launchErr == nil {
			launchErr = errors.New("launch skipped")
		}
		if err := c.Chains.LaunchFailed(ctx, item.HopID, launchErr); err != nil {
			c.log.Warn("chain launch failed", "hop_id", item.HopID, "error", err)
		}
	}
}

func (c *ControlPlane) failOrRetry(ctx context.Context, item *dispatch.QueueItem, err error, run *runs.Run) {
	if run != nil && run.Status == runs.StatusFailed {
		switch run.EndReason {
		case runs.EndAuth:
			_ = c.queue.MarkBlocked(ctx, item.ID, dispatch.BlockAuthMissing)
			return
		case runs.EndLimit:
			_ = c.queue.MarkBlocked(ctx, item.ID, dispatch.BlockLimitExceeded)
			return
		case runs.EndSecretsLocked:
			_ = c.queue.MarkBlocked(ctx, item.ID, dispatch.BlockSecretsLocked)
			return
		case runs.EndToolsMissing:
			_ = c.queue.MarkBlocked(ctx, item.ID, dispatch.BlockToolsMissing)
			return
		}
	}
	if errors.Is(err, secrets.ErrSourceLocked) {
		_ = c.queue.MarkBlocked(ctx, item.ID, dispatch.BlockSecretsLocked)
		return
	}
	// An action error is a config fault: a retry sends the same launch.
	if errors.Is(err, runs.ErrActionsInvalid) || errors.Is(err, runs.ErrActionsUnsupported) {
		if merr := c.queue.MarkDead(ctx, item.ID, err.Error()); merr != nil {
			c.log.Warn("queue mark dead", "queue_id", item.ID, "error", merr)
		}
		return
	}
	// An archived job stays archived: skip the row with no retry.
	if errors.Is(err, runs.ErrJobArchived) {
		if serr := c.queue.Skip(ctx, item.ID, "archived"); serr != nil {
			c.log.Warn("queue skip archived", "queue_id", item.ID, "error", serr)
		}
		return
	}
	if err != nil && item.Attempts < dispatch.MaxAttempts {
		if errors.Is(err, runs.ErrBudgetExceeded) || errors.Is(err, runs.ErrWorkspaceArchived) {
			if merr := c.queue.MarkDone(ctx, item.ID, dispatch.ResultSkipped, ""); merr != nil {
				c.log.Warn("queue mark skipped", "queue_id", item.ID, "error", merr)
			}
			return
		}
		// Back off instead of requeueing at once: 15s << (attempts-1), cap 5m.
		backoff := 15 * time.Second << min(item.Attempts-1, 5)
		if backoff > 5*time.Minute {
			backoff = 5 * time.Minute
		}
		if rerr := c.queue.Defer(ctx, item.ID, c.now().Add(backoff), dispatch.DeferRetry); rerr != nil {
			c.log.Warn("queue defer", "queue_id", item.ID, "error", rerr)
		}
		return
	}
	if merr := c.queue.MarkDone(ctx, item.ID, dispatch.ResultDead, ""); merr != nil {
		c.log.Warn("queue mark dead", "queue_id", item.ID, "error", merr)
	}
}

func (c *ControlPlane) conversationID(ctx context.Context, workspaceID, key string) string {
	if c.Conversations == nil || key == "" {
		return ""
	}
	id, err := c.Conversations.IDByKey(ctx, workspaceID, key)
	if err != nil {
		return ""
	}
	return id
}

// channelConversation resolves the conversation of an item that came from
// a connector channel (plan G.2): an agent item, or a job item whose trigger
// replies in the chat. The chat of a reply job belongs to its owner agent.
// It returns the conversation id and key, and the channel address of the
// event for the reply; an empty id means the item is not a channel item.
func (c *ControlPlane) channelConversation(ctx context.Context, item *dispatch.QueueItem, j *job.Job) (convID, key string, addr conversations.Address) {
	kind := cmp.Or(item.Kind, runs.KindJob)
	if (kind != runs.KindAgent && kind != runs.KindJob) || item.Connector == "" || item.ConversationKey == "" {
		return "", "", addr
	}
	if c.Connectors == nil || c.Conversations == nil {
		return "", "", addr
	}
	if !c.Connectors.IsChannel(item.Connector) {
		return "", "", addr
	}
	addr = c.eventAddress(ctx, item)
	operator, name := item.JobID, item.JobName
	if kind == runs.KindJob {
		owner, ok := c.replyOwner(ctx, item, j, addr.Room)
		if !ok {
			return "", "", addr
		}
		operator, name = owner.OwnerID, owner.OwnerName
	}
	pointer := addr
	pointer.Room = cmp.Or(addr.Room, item.ConversationKey)
	convID, err := c.Conversations.EnsureForChannel(ctx, item.WorkspaceID, operator, pointer)
	if err != nil || convID == "" {
		c.noteOperatorConflict(ctx, err, item, pointer, name)
		return "", "", addr
	}
	conv, err := c.Conversations.Get(ctx, convID)
	if err != nil {
		return convID, "", addr
	}
	return conv.ID, conv.Key, addr
}

// replyOwner returns the index row of a job item whose trigger replies in
// the chat of room, when the room claim is this job. A losing duplicate
// claim stays listen-only.
func (c *ControlPlane) replyOwner(ctx context.Context, item *dispatch.QueueItem, j *job.Job, room string) (workspaces.JobRow, bool) {
	if j == nil || room == "" {
		return workspaces.JobRow{}, false
	}
	if _, tr, ok := c.Connectors.RouteTrigger(ctx, item.WorkspaceID, item.RouteID); !ok || !tr.RepliesInChat() {
		return workspaces.JobRow{}, false
	}
	row, ok := c.Connectors.ReplyJob(ctx, item.WorkspaceID, c.Connectors.SlugOf(item.Connector), room)
	if !ok || row.ID != item.JobID || row.OwnerID == "" {
		return workspaces.JobRow{}, false
	}
	return row, true
}

// HandlerJob returns the job that replies in the chat of conv. The room
// claim is the source, so a job that stops replying stops getting messages.
func (c *ControlPlane) HandlerJob(ctx context.Context, conv *conversations.Conversation) (jobID, jobName string, ok bool) {
	if c.Connectors == nil || c.Conversations == nil || conv == nil || conv.OperatorID == "" {
		return "", "", false
	}
	p, err := c.Conversations.PointerFor(ctx, conv.Workspace, conv.ID)
	if err != nil {
		return "", "", false
	}
	row, found := c.Connectors.ReplyJob(ctx, conv.Workspace, c.Connectors.SlugOf(p.Instance), p.Room)
	if !found || row.OwnerID != conv.OperatorID {
		return "", "", false
	}
	return row.ID, row.Name, true
}

// chatPlace reads the channel instance and the room name of a conversation:
// the pointer instance and room, else item.Connector and item.Vars["room"].
func (c *ControlPlane) chatPlace(ctx context.Context, item *dispatch.QueueItem, conv *conversations.Conversation) (instance, roomName string) {
	instance, room := item.Connector, item.Vars["room"]
	if p, err := c.Conversations.PointerFor(ctx, conv.Workspace, conv.ID); err == nil {
		instance, room = p.Instance, cmp.Or(room, p.Room)
	}
	return instance, cmp.Or(item.Vars["room_name"], conv.Title, room)
}

// wakeQuestions is the most open questions in the section of an agent wake.
const wakeQuestions = 5

// answerElsewhere tells an agent what to write for a question of another chat.
const answerElsewhere = " The answer goes to the chat that asked. Write only the answer."

// questionLines renders the open questions of an agent wake. section lists
// the open questions of the family in the room of the event, or in the app
// chat, and the questions of other chats that wait for the one person of this
// chat. The viewer of the run reads each of them. shown holds their ids, which
// the caller surfaces when the section reaches a fresh wake. quote is the line
// of questionQuote. All are "" with no question service, no family, or no chat.
func (c *ControlPlane) questionLines(ctx context.Context, item *dispatch.QueueItem, convID, viewerID string) (section, quote string, shown []string) {
	if c.Questions == nil || c.Journal == nil || c.Audience == nil || item.JobID == "" {
		return "", "", nil
	}
	addr := c.eventAddress(ctx, item)
	place := audience.Place{Instance: addr.Instance, Room: addr.Room}
	if addr.Room == "" {
		if convID == "" {
			return "", "", nil
		}
		place = audience.UIPlace(convID)
	}
	familyID, family, err := c.Journal.FamilyOf(ctx, item.JobID)
	if err != nil {
		return "", "", nil
	}
	viewer, err := c.Runs.ViewerOf(ctx, &runs.Run{Workspace: item.WorkspaceID, ConversationID: convID, ViewerID: viewerID})
	if err != nil {
		c.log.Warn("question lines", "job_id", item.JobID, "err", err)
		return "", "", nil
	}
	vis, err := c.Audience.Visible(ctx, item.WorkspaceID, viewer)
	if err != nil {
		c.log.Warn("question lines", "job_id", item.JobID, "err", err)
		return "", "", nil
	}
	people, err := c.Audience.People(ctx, item.WorkspaceID)
	if err != nil {
		c.log.Warn("question lines", "job_id", item.JobID, "err", err)
		return "", "", nil
	}
	person, by := "", ""
	if members := people.Resolve(viewer).Members; len(members) == 1 {
		if person = people.Name(members[0]); person != "" {
			by = fmt.Sprintf(" --by %q", person)
		}
	}
	scope := journal.ReadScope{Family: family, Visible: &vis}
	list, err := c.Questions.ForPlace(ctx, familyID, place, person, scope, wakeQuestions)
	if err != nil {
		c.log.Warn("question lines", "job_id", item.JobID, "err", err)
	}
	if len(list) > 0 {
		lines := make([]string, 0, len(list)+1)
		elsewhere := ""
		for _, q := range list {
			line := fmt.Sprintf("- %s · asked %s by %s", q.ID, q.AskedAt.Local().Format("Jan 2"), cmp.Or(q.Owner, q.OwnerID))
			if q.To != "" {
				line += " · waits for " + q.To
			}
			line += ": " + cutText(q.Text, 160)
			if q.RepliedAt != nil {
				line += " (a reply quotes it)"
			}
			lines = append(lines, line)
			shown = append(shown, q.ID)
			if q.Place != place {
				elsewhere = answerElsewhere
			}
		}
		lines = append(lines, "When a message answers one, run `trebi question answer <id> --text \"<the answer>\""+by+"`."+elsewhere+" When it is no longer needed, run `trebi question close <id>`.")
		section = strings.Join(lines, "\n")
	}
	return section, c.questionQuote(ctx, item, place, by, scope), shown
}

// questionQuote names the questions that the message of item quotes and that
// the scope reads, and surfaces them, because the line goes with the message.
// by is the flag that names the one person of the chat, or "".
func (c *ControlPlane) questionQuote(ctx context.Context, item *dispatch.QueueItem, place audience.Place, by string, scope journal.ReadScope) string {
	quoted, err := c.Questions.ByMessage(ctx, place.Instance, item.Vars["reply_to"])
	if err != nil {
		c.log.Warn("question quote", "job_id", item.JobID, "err", err)
	}
	var ids, parts []string
	elsewhere := ""
	for _, q := range quoted {
		if _, err := c.Questions.Get(ctx, q.ID, scope); err != nil {
			continue
		}
		parts = append(parts, fmt.Sprintf("question %s (%s: %s)", q.ID, cmp.Or(q.Owner, q.OwnerID), cutText(q.Text, 120)))
		ids = append(ids, q.ID)
		if q.Place != place {
			elsewhere = answerElsewhere
		}
	}
	if len(ids) == 0 {
		return ""
	}
	id := ids[0]
	if len(ids) > 1 {
		id = "<id>"
	}
	if err := c.Questions.Surface(ctx, ids, c.now()); err != nil {
		c.log.Warn("question surface", "job_id", item.JobID, "err", err)
	}
	return "[trebi] This message quotes " + strings.Join(parts, " and ") + ". If it answers it, run `trebi question answer " + id + " --text \"…\"" + by + "`." + elsewhere
}

const (
	defaultAnswerInterval = 2 * time.Second
	// answerRetry is the wait after an answer that did not reach the chat.
	answerRetry = time.Minute
)

// answerTicker gives each answer to the chat that asked. It does not send
// while the daemon drains.
func (c *ControlPlane) answerTicker(ctx context.Context) {
	t := time.NewTicker(cmp.Or(c.Opts.AnswerInterval, defaultAnswerInterval))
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
		list, err := c.Questions.Unreturned(ctx, c.now())
		if err != nil && ctx.Err() == nil {
			c.log.Warn("answer return", "err", err)
		}
		for _, q := range list {
			c.returnAnswer(ctx, q)
		}
	}
}

// returnAnswer gives one answer to the chat that asked. It tries again later
// after an error, but not when that chat is gone.
func (c *ControlPlane) returnAnswer(ctx context.Context, q questions.Question) {
	who := q.AnsweredBy
	if who == string(audience.Admins) {
		who = "An admin"
	}
	text := fmt.Sprintf("[trebi] %s answered your question \"%s\": %s", who, cutText(q.Text, 300), q.Answer)
	var next time.Time
	if err := c.Conversations.SendAnswer(ctx, q.ConversationID, q.ID, text); err != nil {
		if !errors.Is(err, conversations.ErrNotFound) {
			next = c.now().Add(answerRetry)
		}
		c.log.Warn("answer return", "question_id", q.ID, "err", err)
	}
	if err := c.Questions.MoveReturn(ctx, q.ID, next); err != nil {
		c.log.Warn("answer return", "question_id", q.ID, "err", err)
	}
}

// cutText is s on one line, at most n runes.
func cutText(s string, n int) string {
	s = strings.Join(strings.Fields(s), " ")
	if r := []rune(s); len(r) > n {
		return string(r[:n]) + "…"
	}
	return s
}

// wakeChat names the chat of an operator-lane wake. It returns nil when
// convID is "", when the conversation has no channel pointer, or when the
// instance is not a channel connector.
func (c *ControlPlane) wakeChat(ctx context.Context, item *dispatch.QueueItem, convID string) *runs.WakeChat {
	if convID == "" || c.Conversations == nil || c.Connectors == nil {
		return nil
	}
	conv, err := c.Conversations.Get(ctx, convID)
	if err != nil {
		return nil
	}
	if _, err := c.Conversations.PointerFor(ctx, conv.Workspace, conv.ID); err != nil {
		return nil
	}
	instance, roomName := c.chatPlace(ctx, item, conv)
	if !c.Connectors.IsChannel(instance) {
		return nil
	}
	return &runs.WakeChat{Connector: c.Connectors.Title(instance), Room: roomName}
}

// chatSection tells the run of a reply job where it talks and as whom. app
// marks a message that a person typed in the app.
func (c *ControlPlane) chatSection(ctx context.Context, item *dispatch.QueueItem, convID string, app bool) string {
	conv, err := c.Conversations.Get(ctx, convID)
	if err != nil {
		return ""
	}
	agent := conv.OperatorName
	desc := ""
	if owner, _ := c.findJobKind(ctx, item.WorkspaceID, conv.OperatorID, runs.KindAgent); owner != nil {
		agent = cmp.Or(owner.Title, agent)
		desc = strings.TrimSpace(owner.Description)
	}
	instance, roomName := c.chatPlace(ctx, item, conv)
	connector := c.Connectors.Title(instance)
	lines := []string{"## Chat"}
	if app {
		lines = append(lines, fmt.Sprintf("A person writes to you in the app about the %s chat '%s'. You answer as %s. Your reply shows in the app.", connector, roomName, agent))
	} else {
		lines = append(lines, fmt.Sprintf("You reply in the %s chat '%s' as %s.", connector, roomName, agent))
	}
	if desc != "" {
		lines = append(lines, agent+": "+desc)
	}
	if app {
		lines = append(lines, runs.ChatStyleLine)
	} else {
		lines = append(lines, (&runs.WakeChat{Connector: connector, Room: roomName}).StyleLine())
	}
	if recap := c.Conversations.Recap(ctx, convID, wakeRecapN); recap != "" {
		lines = append(lines, "Recent messages:\n"+recap)
	}
	return strings.Join(lines, "\n")
}

// eventAddress reads the channel address of the event behind a queue item.
// The conversation key is only the lane key; the reply goes to this address.
// An item with no event row has an address with no room.
func (c *ControlPlane) eventAddress(ctx context.Context, item *dispatch.QueueItem) conversations.Address {
	// item.Connector holds the connection id; the event row has the type.
	addr := conversations.Address{Connector: item.Connector, Instance: item.Connector}
	if item.EventID == "" {
		return addr
	}
	// A missing event row means no channel address.
	_ = c.Store.DB().QueryRowContext(ctx,
		`SELECT connector, instance, COALESCE(room,''), COALESCE(thread,'') FROM events WHERE id=?`, item.EventID).
		Scan(&addr.Connector, &addr.Instance, &addr.Room, &addr.Thread)
	return addr
}

// noteOperatorConflict logs a channel that already belongs to another
// operator. The doctor reports the trigger setup that causes it.
func (c *ControlPlane) noteOperatorConflict(ctx context.Context, err error, item *dispatch.QueueItem, addr conversations.Address, operator string) {
	if !errors.Is(err, conversations.ErrOperatorConflict) {
		return
	}
	current := ""
	if p, perr := c.Conversations.GetPointer(ctx, item.WorkspaceID, addr); perr == nil {
		if conv, gerr := c.Conversations.Get(ctx, p.ConversationID); gerr == nil {
			current = conv.OperatorName
		}
	}
	c.log.WarnContext(ctx, "channel operator conflict", "instance", addr.Instance, "room", addr.Room,
		"thread", addr.Thread, "operator", operator, "current_operator", current, "queue_id", item.ID)
}

// noteChannelUser stores the inbound event text as the channel-typed user
// turn of an agent item. The row carries the channel address of the event,
// so the reply path can send the answer back (plan G.3). An address with no
// room gets no reply. The event id is the idempotency key, so a retry writes
// nothing. It returns the id of the row.
func (c *ControlPlane) noteChannelUser(ctx context.Context, item *dispatch.QueueItem, convID string, addr conversations.Address, text string) string {
	if c.Conversations == nil || convID == "" {
		return ""
	}
	noJournal := false
	if strings.TrimSpace(text) == "" {
		text = "Event trigger " + item.Connector + " fired."
		noJournal = true
	}
	// The row keeps the people who heard the event and its sender.
	audienceID, sender := c.eventSender(ctx, item.EventID)
	msg, _, err := c.Conversations.AppendUser(ctx, convID, conversations.UserTurn{
		Text:           text,
		Address:        addr,
		IdempotencyKey: item.EventID,
		AudienceID:     audienceID,
		Sender:         sender,
		NoJournal:      noJournal,
	})
	if err != nil {
		c.log.Warn("channel user turn", "queue_id", item.ID, "error", err)
	}
	return msg.ID
}

// eventSender returns the audience of an event and its raw sender key,
// <instance>:<identity>. An unknown event gives "" for both.
func (c *ControlPlane) eventSender(ctx context.Context, eventID string) (audienceID, sender string) {
	if eventID == "" {
		return "", ""
	}
	var instance, identity string
	err := c.Store.DB().QueryRowContext(ctx, `SELECT audience_id, instance, COALESCE(identity, '') FROM events WHERE id=?`, eventID).
		Scan(&audienceID, &instance, &identity)
	if err != nil || identity == "" {
		return audienceID, ""
	}
	return audienceID, instance + ":" + identity
}

// ackChannel runs the connector's ack command once for a finished queue item
// (plan G.3) in the background, so a slow ack does not hold the queue. A
// failure is logged and changes nothing else. Stop waits for it.
func (c *ControlPlane) ackChannel(ctx context.Context, item *dispatch.QueueItem, result dispatch.QueueResult) {
	if c.Channels == nil {
		return
	}
	switch result {
	case dispatch.ResultLaunched, dispatch.ResultCoalesced, dispatch.ResultSkipped:
	default:
		return
	}
	it := *item
	c.wg.Add(1)
	go func() {
		defer c.wg.Done()
		if err := c.Channels.Ack(ctx, it); err != nil {
			c.log.Warn("channel ack", "queue_id", it.ID, "error", err)
		}
	}()
}

// Busy implements channels.LiveTurns: an assistant turn is in flight, or a
// running run of the conversation is not waiting and not idle.
func (c *ControlPlane) Busy(ctx context.Context, convID string) bool {
	if c.asst != nil && c.asst.TurnActive(ctx, convID) {
		return true
	}
	rows, err := c.Store.DB().QueryContext(ctx,
		`SELECT id FROM runs WHERE conversation_id=? AND status='running'`, convID)
	if err != nil {
		return false
	}
	defer rows.Close()
	for rows.Next() {
		var id string
		if rows.Scan(&id) != nil {
			continue
		}
		if state := c.Runs.SessionState(id); state != runs.SessionWaiting && state != runs.SessionIdle {
			return true
		}
	}
	return false
}

// waitMedia defers a channel item while Trebi copies the files of its event.
// When the files are there, the text var gets the words of a voice message. A
// batch does not wait.
func (c *ControlPlane) waitMedia(ctx context.Context, item *dispatch.QueueItem) bool {
	if item.ResumeOf != "" || dispatch.IsBatchLane(item.ConversationKey) || !c.Connectors.IsChannel(item.Connector) {
		return false
	}
	text, ok := c.media.Ready(ctx, item)
	if !ok {
		if err := c.queue.Defer(ctx, item.ID, c.now().Add(2*time.Second), dispatch.DeferMedia); err != nil {
			c.log.Warn("queue defer for files", "queue_id", item.ID, "error", err)
		}
		return true
	}
	if text != "" && item.Vars != nil {
		item.Vars["text"] = text
	}
	return false
}

// releaseMedia makes the items that wait for files due now.
func (c *ControlPlane) releaseMedia(string) {
	if _, err := c.queue.Release(context.Background(), dispatch.DeferMedia); err != nil {
		c.log.Warn("queue release for files", "error", err)
	}
}

// waitHarnessUpdate defers item while the visor updates its harness.
func (c *ControlPlane) waitHarnessUpdate(ctx context.Context, item *dispatch.QueueItem, harness string) bool {
	if c.Harness == nil || !c.Harness.Updating(ctx, harness) {
		return false
	}
	if err := c.queue.Defer(ctx, item.ID, c.now().Add(10*time.Second), dispatch.DeferHarnessUpdate); err != nil {
		c.log.Warn("queue defer for harness update", "queue_id", item.ID, "error", err)
	}
	return true
}

// blockedFor is the queue auth gate.
func (c *ControlPlane) blockedFor(ctx context.Context, _, harness string) dispatch.BlockReason {
	return c.harnessBlocked(ctx, harness)
}

// harnessBlocked returns a BlockReason when harness_state says not ready.
func (c *ControlPlane) harnessBlocked(ctx context.Context, harness string) dispatch.BlockReason {
	if harness == "" || harness == "fake" {
		return ""
	}
	// Skip gate when using CI fake harness
	if os.Getenv("TREBI_FAKE_HARNESS") != "" {
		return ""
	}
	var authOK, limitExc sql.NullInt64
	err := c.Store.DB().QueryRowContext(ctx,
		`SELECT auth_ok, limit_exceeded FROM harness_state WHERE name=?`, harness).
		Scan(&authOK, &limitExc)
	if err != nil {
		// no row → unknown, allow launch (probe at readiness)
		return ""
	}
	if limitExc.Valid && limitExc.Int64 == 1 {
		return dispatch.BlockLimitExceeded
	}
	if authOK.Valid && authOK.Int64 == 0 {
		return dispatch.BlockAuthMissing
	}
	return ""
}

// The texts of a follow-up (plan A.11, A.16).
const (
	continuationTemplate = "New message in this conversation from {{sender}}:\n\n{{text}}"
	reactionTemplate     = "{{sender}} reacted {{text}} to message {{reply_to}}"
	lookupLine           = "Earlier messages: connection {{connection}}, room {{room}}, thread {{thread}}. Read more with the history command of the connector."
	recapN               = 20
	recapCut             = 500
)

// continuation builds the texts of a continuation item. A resumed session gets the
// message and the lookup line. A fresh session also gets the job prompt with
// the vars of the first run, and a recap of the stored messages.
func (c *ControlPlane) continuation(ctx context.Context, item *dispatch.QueueItem, j *job.Job) *runs.Continuation {
	msg := c.messageText(ctx, item)
	tmpl := lookupLine
	if item.Vars["thread"] == "" {
		tmpl = strings.Replace(tmpl, ", thread {{thread}}", "", 1)
	}
	lookup := fillTemplate(tmpl, item.Vars)
	first, err := c.Runs.FirstTriggerVars(ctx, item.WorkspaceID, item.JobID, item.ConversationKey)
	if err != nil {
		c.log.Warn("continuation first vars", "queue_id", item.ID, "error", err)
	}
	if first == nil {
		first = item.Vars
	}
	parts := []string{expandVars(j.Prompt, first)}
	if recap := c.recap(ctx, item); recap != "" {
		parts = append(parts, recap)
	}
	parts = append(parts, lookup, msg)
	return &runs.Continuation{Text: msg + "\n\n" + lookup, FreshPrompt: strings.Join(parts, "\n\n")}
}

// messageText is the text of the channel event of item for a session that
// already has the job prompt. A reaction quotes the message it reacts to.
func (c *ControlPlane) messageText(ctx context.Context, item *dispatch.QueueItem) string {
	var typ, instance, raw string
	_ = c.Store.DB().QueryRowContext(ctx, `SELECT COALESCE(event_type,''), instance, COALESCE(raw_json,'') FROM events WHERE id=?`,
		item.EventID).Scan(&typ, &instance, &raw) // a missing row is a plain message
	if typ != protocol.EventReaction {
		msg := fillTemplate(continuationTemplate, item.Vars)
		if meta := c.channelMeta(ctx, item); meta != "" {
			msg += "\n\n" + meta
		}
		return msg
	}
	target := item.Vars["reply_to"]
	if target == "" {
		return fillTemplate("{{sender}} reacted {{text}}", item.Vars)
	}
	msg := fillTemplate(reactionTemplate, item.Vars)
	var ev struct {
		Data struct {
			MessageText string `json:"message_text"`
		} `json:"data"`
	}
	_ = json.Unmarshal([]byte(raw), &ev) // a bad payload has no quote
	// The stored text has the words of a voice message. A message that is not
	// stored has only the text of the adapter.
	var quote string
	_ = c.Store.DB().QueryRowContext(ctx, `SELECT COALESCE(text,'') FROM events WHERE instance=? AND source_id=?`,
		instance, target).Scan(&quote)
	return quoted(msg, cmp.Or(strings.TrimSpace(quote), strings.TrimSpace(ev.Data.MessageText)))
}

// quoted is msg with the text of a message under it, cut to the recap length.
func quoted(msg, text string) string {
	text = strings.TrimSpace(text)
	if text == "" {
		return msg
	}
	if r := []rune(text); len(r) > recapCut {
		text = string(r[:recapCut]) + "…"
	}
	return msg + ":\n\n> " + strings.ReplaceAll(text, "\n", "\n> ")
}

// reactionTurn is a reaction that the agent of a chat gets: the sentence, and
// the place that its answer goes to.
type reactionTurn struct {
	text string
	addr conversations.Address
}

// reactionTurn gives the reaction of an item, or nil for another item. A
// reaction of the app that changed or is gone skips the row, and ok is false.
func (c *ControlPlane) reactionTurn(ctx context.Context, item *dispatch.QueueItem) (turn *reactionTurn, ok bool) {
	if c.Conversations == nil || item.ResumeOf != "" || dispatch.IsBatchLane(item.ConversationKey) {
		return nil, true
	}
	id := item.Vars["reaction"]
	if item.Connector != conversations.ConnectorConversation || id == "" {
		var typ string
		_ = c.Store.DB().QueryRowContext(ctx, `SELECT COALESCE(event_type,'') FROM events WHERE id=?`, item.EventID).
			Scan(&typ) // a missing row is no reaction
		if typ != protocol.EventReaction {
			return nil, true
		}
		return &reactionTurn{text: c.messageText(ctx, item), addr: c.eventAddress(ctx, item)}, true
	}
	r, text, found, err := c.Conversations.ReactionByID(ctx, id)
	if err != nil {
		c.failOrRetry(ctx, item, err, nil)
		return nil, false
	}
	if !found {
		if err := c.queue.Skip(ctx, item.ID, "reaction changed or removed"); err != nil {
			c.log.Warn("queue skip", "queue_id", item.ID, "error", err)
		}
		return nil, false
	}
	item.Prompt = quoted(cmp.Or(r.Name, "The user")+" reacted "+r.Emoji+" to a message in this chat", text) +
		"\n\nAn answer is optional. When the reaction needs none, write only " + runs.NoReplyToken + " and no other text in this turn."
	return &reactionTurn{text: item.Prompt, addr: conversations.Address{Connector: conversations.ChannelUI}}, true
}

// noteReaction records the place of a reaction when the agent gets it, so the
// answer goes there.
func (c *ControlPlane) noteReaction(ctx context.Context, convID string, react *reactionTurn) {
	if react == nil || convID == "" || c.Conversations == nil {
		return
	}
	if err := c.Conversations.NoteReaction(ctx, convID, react.addr, react.text); err != nil {
		c.log.Warn("note reaction", "conversation", convID, "error", err)
	}
}

// channelMeta is the id line of a channel message: the sender, the message
// id, the quoted message, the files, and the length of a voice message. It is
// empty without a message id.
func (c *ControlPlane) channelMeta(ctx context.Context, item *dispatch.QueueItem) string {
	id := item.Vars["message_id"]
	if id == "" {
		return ""
	}
	var parts []string
	if from := item.Vars["sender"]; from != "" {
		parts = append(parts, "from "+from)
	}
	parts = append(parts, "message "+id)
	if to := item.Vars["reply_to"]; to != "" {
		parts = append(parts, "reply to "+to)
	}
	var ev struct {
		Attachments []protocol.Attachment `json:"attachments"`
	}
	_ = json.Unmarshal([]byte(item.EventRaw), &ev) // a bad payload has no files
	var files []string
	for _, a := range ev.Attachments {
		if f := strings.TrimSpace(a.ID + " " + a.Name); f != "" {
			files = append(files, f)
		}
	}
	if len(files) > 0 {
		parts = append(parts, "files: "+strings.Join(files, "; "))
	}
	media, err := c.uploads.MediaOf(ctx, item.EventID)
	if err != nil {
		c.log.Warn("read channel files", "event_id", item.EventID, "error", err)
	}
	for _, m := range media[item.EventID] {
		if m.Kind == uploads.KindAudio && m.DurationMS > 0 {
			d := time.Duration(m.DurationMS) * time.Millisecond
			parts = append(parts, fmt.Sprintf("voice message, %d:%02d", int(d.Minutes()), int(d.Seconds())%60))
		}
	}
	return "(" + strings.Join(parts, ", ") + ")"
}

// recap formats the last stored messages of the conversation of item, not
// the item event itself. Lines from the connected account read "you".
func (c *ControlPlane) recap(ctx context.Context, item *dispatch.QueueItem) string {
	if c.Connectors == nil || item.EventID == "" {
		return ""
	}
	var instance, root string
	if err := c.Store.DB().QueryRowContext(ctx, `SELECT instance, COALESCE(root,'') FROM events WHERE id=?`, item.EventID).
		Scan(&instance, &root); err != nil || root == "" {
		return ""
	}
	lines, err := c.Connectors.Recap(ctx, item.WorkspaceID, instance, root, recapN+1)
	if err != nil {
		c.log.Warn("follow-up recap", "queue_id", item.ID, "error", err)
		return ""
	}
	var b strings.Builder
	n := 0
	for _, l := range lines {
		if l.EventID == item.EventID || n == recapN {
			continue
		}
		n++
		who := l.Sender
		if l.Self {
			who = "you"
		}
		text := l.Text
		if r := []rune(text); len(r) > recapCut {
			text = string(r[:recapCut]) + "…"
		}
		fmt.Fprintf(&b, "\n%s: %s", who, text)
	}
	if n == 0 {
		return ""
	}
	return "Messages in this conversation so far:" + b.String()
}

// batchRun is the launch input of a batch row: its events and the run id
// that the path of their events.json names.
type batchRun struct {
	runID string
	batch dispatch.Batch
	vars  map[string]string
	data  []byte
}

// loadBatch reads the events of a batch row. A row with no events is done
// with nothing to launch. A read error retries the row later. Both give nil.
func (c *ControlPlane) loadBatch(ctx context.Context, item *dispatch.QueueItem) *batchRun {
	events, err := c.queue.BatchEvents(ctx, item.ID)
	if err == nil && len(events) == 0 {
		if merr := c.queue.MarkDone(ctx, item.ID, dispatch.ResultSkipped, ""); merr != nil {
			c.log.Warn("queue mark skipped", "queue_id", item.ID, "error", merr)
		}
		return nil
	}
	b := &batchRun{runID: ulid.Make().String()}
	if err == nil {
		b.batch = dispatch.Batch{Events: events, File: filepath.Join(home.RunDir(b.runID), batchFile)}
		b.data, err = b.batch.JSON()
	}
	if err != nil {
		c.log.Warn("batch events", "queue_id", item.ID, "error", err)
		if derr := c.queue.Defer(ctx, item.ID, c.now().Add(15*time.Second), dispatch.DeferRetry); derr != nil {
			c.log.Warn("queue defer", "queue_id", item.ID, "error", derr)
		}
		return nil
	}
	b.vars = b.batch.Vars()
	return b
}

// batchFile is the name of the events file of a batch run.
const batchFile = "events.json"

// prompt is the prompt of a job batch run: the job prompt with the batch
// vars, and the events block at the end when the prompt has no {{events}}.
// An operator gets the events block as its wake message.
func (b *batchRun) prompt(tmpl, kind string) string {
	if kind != runs.KindJob {
		return dispatch.BatchBlock(b.vars)
	}
	p := strings.TrimSpace(fillTemplate(tmpl, b.vars))
	if strings.Contains(tmpl, "{{events}}") {
		return p
	}
	return strings.TrimSpace(p + "\n\n" + dispatch.BatchBlock(b.vars))
}

func (b *batchRun) trigger(item *dispatch.QueueItem) *runs.TriggerCapture {
	return &runs.TriggerCapture{Connector: item.Connector, Vars: b.vars, Batch: &runs.BatchCapture{
		Count: len(b.batch.Events), EventIDs: b.batch.EventIDs(), QueueID: item.ID,
	}}
}

func (b *batchRun) files() map[string][]byte { return map[string][]byte{batchFile: b.data} }

// fillTemplate replaces each {{var}} of a fixed template in one pass, so a
// value that holds {{x}} stays as it is.
func fillTemplate(tmpl string, vars map[string]string) string {
	pairs := make([]string, 0, 2*len(vars))
	for k, v := range vars {
		pairs = append(pairs, "{{"+k+"}}", v)
	}
	return strings.NewReplacer(pairs...).Replace(tmpl)
}

// queuePrompt picks the item prompt (job prompt as fallback) and expands vars.
func queuePrompt(item *dispatch.QueueItem, j *job.Job) string {
	prompt := item.Prompt
	if prompt == "" {
		prompt = j.Prompt
	}
	return expandVars(prompt, item.PromptVars())
}

// expandVars applies {{var}} substitutions from the trigger extract.
func expandVars(prompt string, vars map[string]string) string {
	for k, v := range vars {
		prompt = replaceVar(prompt, k, v)
	}
	return prompt
}

// policyDefer applies the trigger policy window (plan E.2): a blocked row
// stays pending with the first allowed attempt time.
func (c *ControlPlane) policyDefer(ctx context.Context, item *dispatch.QueueItem) bool {
	if c.Policy == nil {
		return false
	}
	rate, key := c.itemPolicy(ctx, item)
	if key == "" {
		return false
	}
	until := c.Policy.NextAllowed(key, rate, c.now())
	if until.IsZero() {
		return false
	}
	if err := c.queue.Defer(ctx, item.ID, until, dispatch.DeferPolicy); err != nil {
		c.log.Warn("queue policy defer", "queue_id", item.ID, "error", err)
	}
	return true
}

// assistantTurnActive reports whether the conversation of one assistant item
// is between message and turn completion. The next turn waits (plan E.4).
func (c *ControlPlane) assistantTurnActive(ctx context.Context, item *dispatch.QueueItem) bool {
	if c.asst == nil || c.Conversations == nil {
		return false
	}
	convID, _, err := c.assistantConversation(ctx, item)
	if err != nil || convID == "" {
		return false
	}
	return c.asst.TurnActive(ctx, convID)
}

// assistantConversation resolves the conversation of one assistant item:
// the channel pointer of the event's channel address. An event with no room
// points by the conversation key and gets no reply room. An item with
// neither shares one trigger conversation per channel; its address keeps an
// empty room, so it gets no reply either.
func (c *ControlPlane) assistantConversation(ctx context.Context, item *dispatch.QueueItem) (convID string, addr conversations.Address, err error) {
	// A reaction of the app names its chat by the lane key.
	if item.Connector == conversations.ConnectorConversation {
		convID, err = c.Conversations.IDByKey(ctx, item.WorkspaceID, item.ConversationKey)
		return convID, conversations.Address{Connector: conversations.ChannelUI}, err
	}
	name := cmp.Or(item.Connector, conversations.ChannelAssistant)
	addr = c.eventAddress(ctx, item)
	addr.Connector, addr.Instance = name, cmp.Or(addr.Instance, name)
	pointer := addr
	switch {
	case addr.Room != "":
	case item.ConversationKey != "":
		pointer.Room = item.ConversationKey
	default:
		pointer.Room = "trigger:" + name
	}
	convID, err = c.Conversations.EnsureForChannel(ctx, item.WorkspaceID, "", pointer)
	if err != nil {
		c.noteOperatorConflict(ctx, err, item, pointer, "")
	}
	return convID, addr, err
}

// recordPolicy notes one fire for the trigger's rate limit.
func (c *ControlPlane) recordPolicy(ctx context.Context, item *dispatch.QueueItem) {
	if c.Policy == nil {
		return
	}
	rate, key := c.itemPolicy(ctx, item)
	if key != "" {
		c.Policy.Record(key, rate, c.now())
	}
}

// itemPolicy returns the rate limit and claim key of the route behind one
// queue item. The key is workspace, job, route id, conversation key. A
// resume item, a waiting launch, or an item with no route, or whose
// connector is not the one of the route (escalation, conversation wake),
// has no policy.
func (c *ControlPlane) itemPolicy(ctx context.Context, item *dispatch.QueueItem) (*dispatch.RateLimit, string) {
	if item.ResumeOf != "" || item.Launch != nil || item.RouteID == "" || c.Connectors == nil {
		return nil, ""
	}
	_, tr, ok := c.Connectors.RouteTrigger(ctx, item.WorkspaceID, item.RouteID)
	if !ok {
		return nil, ""
	}
	// Routes name the slug; the item holds the connection id.
	if slug := cmp.Or(c.Connectors.SlugOf(item.Connector), item.Connector); tr.Event != slug {
		return nil, ""
	}
	return tr.RateLimit(), item.WorkspaceID + "/" + item.JobID + "/" + item.RouteID + "/" + item.ConversationKey
}

// pruneEmailContent clears email text older than email.content_days. It
// runs with the channel off too, so a lower setting still takes effect.
func (c *ControlPlane) pruneEmailContent(ctx context.Context, now time.Time) {
	if c.Email == nil {
		return
	}
	cfg, err := config.Load()
	if err != nil {
		c.log.Warn("email content prune", "error", err)
		return
	}
	if _, err := c.Email.PruneContent(ctx, now, cfg.Email.ContentRetention()); err != nil {
		c.log.Warn("email content prune", "error", err)
	}
}
