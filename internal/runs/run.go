package runs

import (
	"encoding/json"
	"strconv"
	"strings"
	"time"

	"github.com/trebi-ai/trebi/internal/dispatch"
	"github.com/trebi-ai/trebi/internal/folderenv"
	"github.com/trebi-ai/trebi/internal/job"
	"github.com/trebi-ai/trebi/internal/pricing"
)

// Run status — trebi's taxonomy, verbatim (B2).
// LIVE = {running}. A run shows the status of its latest turn. `parked` is
// terminal: the run waits for the answer to a request.
type Status string

const (
	StatusRunning  Status = "running"
	StatusComplete Status = "complete"
	StatusFailed   Status = "failed"
	StatusExited   Status = "exited"
	StatusSkipped  Status = "skipped"
	StatusTimedOut Status = "timed_out"
	StatusParked   Status = "parked"
)

// IsLive reports whether status counts as an active run.
func (s Status) IsLive() bool { return s == StatusRunning }

// IsTerminal reports a finished run, or a run between two turns.
func (s Status) IsTerminal() bool {
	switch s {
	case StatusComplete, StatusFailed, StatusExited, StatusSkipped, StatusTimedOut, StatusParked:
		return true
	}
	return false
}

// SessionState — separate from Status (B1).
type SessionState string

const (
	SessionRunning SessionState = "running"
	SessionWaiting SessionState = "waiting"
	SessionIdle    SessionState = "idle"
)

// EndReason — D7 failure classifier.
type EndReason string

const (
	EndSentinel      EndReason = "sentinel"
	EndResult        EndReason = "result"
	EndKeepAlive     EndReason = "keep_alive"
	EndKeepAliveIdle EndReason = "keep_alive_idle"
	EndIdleTimeout   EndReason = "idle_timeout"
	EndMaxDuration   EndReason = "max_duration"
	EndAuth          EndReason = "auth"
	EndLimit         EndReason = "limit"
	EndKill          EndReason = "kill"
	EndReplace       EndReason = "replace"
	EndSkip          EndReason = "skip"
	EndLaunch        EndReason = "launch"
	EndFailed        EndReason = "failed"
	EndSessionGone   EndReason = "session_gone"
	EndUpdate        EndReason = "update"
	EndHarnessOff    EndReason = "harness_off"
	// EndConnectorLogin is a launch that needs a connection with no login.
	EndConnectorLogin EndReason = "connector_login"
	// EndSecretsLocked is a launch that waits for a locked secret source.
	EndSecretsLocked EndReason = "secrets_locked"
	// EndToolsMissing is a launch that waits for a tool.
	EndToolsMissing EndReason = "tools_missing"
	// EndTool parks a run that waits for an answer about a tool.
	EndTool EndReason = "tool"
	// EndToolDeclined completes a parked run whose tool the user did not add.
	EndToolDeclined EndReason = "tool_declined"
	// EndRequest parks a run that waits for the answer to a request.
	EndRequest EndReason = "request"
	// EndAsk parks a run that waits for the reply of another agent.
	EndAsk EndReason = "ask"
	// EndRequestDismissed completes a parked run whose request was dismissed.
	EndRequestDismissed EndReason = "request_dismissed"
	// EndRestart parks a run that a daemon restart stopped. It resumes after boot.
	EndRestart EndReason = "restart"
	// EndTemplate is a launch that stops because the template of the agent
	// or the job does not resolve, or a required input has no value.
	EndTemplate EndReason = "template"
	// EndStep is a run that a failed step stopped.
	EndStep EndReason = "step"
	// EndCheck is a run that a check step ended as skipped.
	EndCheck EndReason = "check"
	// EndWhen is a run that a when: gate ended as skipped.
	EndWhen EndReason = "when"
	// EndOutput is a run whose outputs are not valid.
	EndOutput EndReason = "output"
)

// RunReason — launch producer.
type RunReason string

const (
	ReasonManual     RunReason = "manual"
	ReasonSchedule   RunReason = "schedule"
	ReasonTrigger    RunReason = "trigger"
	ReasonResume     RunReason = "resume"
	ReasonReplay     RunReason = "replay"
	ReasonEscalation RunReason = "escalation"
	ReasonReport     RunReason = "report"
	// ReasonRequest continues a parked session with the answer to a request.
	ReasonRequest RunReason = "request"
	// ReasonAsk and ReasonHandoff start a turn with a message of another
	// agent. ReasonReply continues a parked caller with the reply.
	ReasonAsk     RunReason = "ask"
	ReasonHandoff RunReason = "handoff"
	ReasonReply   RunReason = "reply"
	// ReasonMessage continues an ended or parked session with a message of
	// a person.
	ReasonMessage RunReason = "message"
	// ReasonFollowUp starts an agent wake when a follow-up is due.
	ReasonFollowUp RunReason = "follow_up"
	// ReasonRetry starts a run again from one of its steps.
	ReasonRetry RunReason = "retry"
	// ReasonStep is the child run of a Prompt step.
	ReasonStep RunReason = "step"
)

// Kind for runs: job | agent. Declared in dispatch, the lowest
// consumer, so event_queue.kind and runs.kind share one spelling.
const (
	KindJob   = dispatch.KindJob
	KindAgent = dispatch.KindAgent
)

// JobDisplayStatus — derived for lists (not run Status).
type JobDisplayStatus string

const (
	JobDisplayRunning JobDisplayStatus = "running"
	JobDisplayWaiting JobDisplayStatus = "waiting"
	JobDisplayOK      JobDisplayStatus = "ok"
	JobDisplayFailed  JobDisplayStatus = "failed"
	JobDisplayIdle    JobDisplayStatus = "idle"
	JobDisplayPaused  JobDisplayStatus = "paused"
	// JobDisplayHeld is an active job that a pause holds.
	JobDisplayHeld JobDisplayStatus = "held"
	// JobDisplayArchived is an archived job with no live run.
	JobDisplayArchived JobDisplayStatus = "archived"
)

// DeriveJobDisplayStatus applies the §3.2 derivation: a live run of an
// archived job shows waiting or running; archived if no live run; paused if
// inactive; waiting if a live run waits on a human; running if any live run;
// else map the last run (complete → ok, failed|timed_out → failed); idle
// otherwise.
func DeriveJobDisplayStatus(archived, active bool, liveCount int, liveWaiting bool, last Status) JobDisplayStatus {
	switch {
	case archived && liveWaiting:
		return JobDisplayWaiting
	case archived && liveCount > 0:
		return JobDisplayRunning
	case archived:
		return JobDisplayArchived
	case !active:
		return JobDisplayPaused
	case liveWaiting:
		return JobDisplayWaiting
	case liveCount > 0:
		return JobDisplayRunning
	case last == StatusComplete:
		return JobDisplayOK
	case last == StatusFailed || last == StatusTimedOut:
		return JobDisplayFailed
	}
	return JobDisplayIdle
}

// ValidStatus reports whether s is a known run status.
func ValidStatus(s string) bool {
	switch Status(s) {
	case StatusRunning, StatusComplete, StatusFailed, StatusExited, StatusSkipped, StatusTimedOut, StatusParked:
		return true
	}
	return false
}

// ValidEndReason reports whether r is a known end reason.
func ValidEndReason(r string) bool {
	switch EndReason(r) {
	case EndSentinel, EndResult, EndKeepAlive, EndKeepAliveIdle, EndIdleTimeout, EndMaxDuration,
		EndAuth, EndLimit, EndKill, EndReplace, EndSkip, EndLaunch, EndFailed, EndSessionGone, EndUpdate,
		EndRequest, EndAsk, EndRequestDismissed, EndHarnessOff, EndRestart, EndConnectorLogin, EndSecretsLocked,
		EndToolsMissing, EndTool, EndToolDeclined, EndTemplate, EndStep, EndCheck, EndWhen, EndOutput:
		return true
	}
	return false
}

// RunSummary embeds in job rows and Home cards.
type RunSummary struct {
	ID         string             `json:"id"`
	Status     Status             `json:"status"`
	EndReason  EndReason          `json:"end_reason,omitempty"`
	StartedAt  time.Time          `json:"started_at"`
	DurationMS int64              `json:"duration_ms"`
	CostUSD    float64            `json:"cost_usd"`
	Tokens     pricing.TokenUsage `json:"tokens"`
	// Template is the template that the run used; nil for an own job.
	Template *TemplateUse `json:"template,omitempty"`
}

// Turn is one launch of the harness inside a run.
type Turn struct {
	N             int                `json:"n"`
	Reason        RunReason          `json:"reason"`
	Status        Status             `json:"status"`
	EndReason     EndReason          `json:"end_reason,omitempty"`
	QueueID       string             `json:"queue_id,omitempty"`
	TriggerEvent  string             `json:"trigger_event_id,omitempty"`
	PromptPreview string             `json:"prompt_preview"`
	SessionID     string             `json:"session_id,omitempty"`
	StartedAt     time.Time          `json:"started_at"`
	EndedAt       *time.Time         `json:"ended_at,omitempty"`
	DurationMS    int64              `json:"duration_ms"`
	Tokens        pricing.TokenUsage `json:"tokens"`
	// TraceID is the chain of this turn; HopID is the hop that started it.
	// Path holds the agent IDs from the chain root to this agent.
	TraceID string   `json:"trace_id"`
	HopID   string   `json:"hop_id,omitempty"`
	Depth   int      `json:"depth"`
	Path    []string `json:"path,omitempty"`
}

// Outcome is a human verdict over a terminal run's machine status. The
// reaper's status/end_reason stay as recorded; display, job health, and the
// inbox read the outcome instead.
type Outcome struct {
	Status Status    `json:"status"`
	Note   string    `json:"note,omitempty"`
	At     time.Time `json:"at"`
}

// ValidOutcomeStatus reports whether s may be set as a human outcome.
func ValidOutcomeStatus(s Status) bool {
	switch s {
	case StatusComplete, StatusFailed, StatusSkipped:
		return true
	}
	return false
}

// OutcomeStatus normalizes a human outcome word: "success" is the UI word for
// complete, and complete|failed|skipped pass through. Unknown words return "".
func OutcomeStatus(word string) Status {
	switch strings.ToLower(strings.TrimSpace(word)) {
	case "success", "complete":
		return StatusComplete
	case "failed":
		return StatusFailed
	case "skipped":
		return StatusSkipped
	}
	return ""
}

// SessionSpec — effective per-run session knobs (wire + frontmatter).
type SessionSpec struct {
	MaxDuration string `json:"max_duration,omitempty" yaml:"max_duration,omitempty"`
	IdleTimeout string `json:"idle_timeout,omitempty" yaml:"idle_timeout,omitempty"`
	KeepAlive   string `json:"keep_alive,omitempty" yaml:"keep_alive,omitempty"`
	Nudge       string `json:"nudge,omitempty" yaml:"nudge,omitempty"`
	Resumable   string `json:"resumable,omitempty" yaml:"resumable,omitempty"`
	IfRunning   string `json:"if_running,omitempty" yaml:"if_running,omitempty"`
	// Duration fields in ms for wire runs (when populated from DB).
	MaxDurationMS int64 `json:"max_duration_ms,omitempty" yaml:"-"`
	IdleTimeoutMS int64 `json:"idle_timeout_ms,omitempty" yaml:"-"`
	KeepAliveMS   int64 `json:"keep_alive_ms,omitempty" yaml:"-"`
	NudgeMS       int64 `json:"nudge_ms,omitempty" yaml:"-"`
	ResumableMS   int64 `json:"resumable_ms,omitempty" yaml:"-"`
}

// AttachInfo — how to attach to a live run.
type AttachInfo struct {
	Kind    string `json:"kind"` // pane|events|web|none
	Session string `json:"session,omitempty"`
	WSURL   string `json:"ws_url,omitempty"`
}

// TriggerCapture — replay input (D4).
type TriggerCapture struct {
	EventID   string `json:"event_id,omitempty"`
	Connector string `json:"connector,omitempty"`
	// RouteID is the route that took the event.
	RouteID string            `json:"route_id,omitempty"`
	Vars    map[string]string `json:"vars,omitempty"`
	Event   json.RawMessage   `json:"event,omitempty"`
	Batch   *BatchCapture     `json:"batch,omitempty"`
	// Source is TriggerManual when a person started the run from the event.
	Source string `json:"source,omitempty"`
}

// TriggerManual is the source of a run that a person starts from an event.
const TriggerManual = "manual"

// BatchCapture is the trigger of a batch run: the events of one batch row.
// QueueID is the row, so a rerun can read the events again.
type BatchCapture struct {
	Count    int      `json:"count"`
	EventIDs []string `json:"event_ids"`
	QueueID  string   `json:"queue_id,omitempty"`
}

// Run — one execution (wire shape §3.4).
type Run struct {
	ID                string       `json:"id"`
	Workspace         string       `json:"workspace"`
	JobID             string       `json:"job_id"`
	JobName           string       `json:"job_name"`
	Kind              string       `json:"kind"`
	Reason            RunReason    `json:"reason,omitempty"`
	Status            Status       `json:"status"`
	EndReason         EndReason    `json:"end_reason,omitempty"`
	SessionState      SessionState `json:"session_state,omitempty"`
	SessionStateSince *time.Time   `json:"session_state_since,omitempty"`
	StartedAt         time.Time    `json:"started_at"`
	EndedAt           *time.Time   `json:"ended_at,omitempty"`
	// DurationMS is active time: the sum of the turn durations.
	DurationMS int64 `json:"duration_ms"`
	// TurnCount is the number of harness launches of the run.
	TurnCount       int               `json:"turn_count"`
	TurnStartedAt   *time.Time        `json:"turn_started_at,omitempty"`
	Harness         string            `json:"harness"`
	HarnessVersion  string            `json:"harness_version,omitempty"`
	Runtime         string            `json:"runtime"`
	Model           string            `json:"model,omitempty"`
	SessionID       string            `json:"session_id,omitempty"`
	PaneSession     string            `json:"pane_session,omitempty"`
	Attach          *AttachInfo       `json:"attach,omitempty"`
	PromptPreview   string            `json:"prompt_preview"`
	Inputs          map[string]string `json:"inputs,omitempty"`
	Trigger         *TriggerCapture   `json:"trigger,omitempty"`
	ConversationKey string            `json:"conversation_key,omitempty"`
	ConversationID  string            `json:"conversation_id,omitempty"`
	WorkingDir      string            `json:"working_dir,omitempty"`
	// Template is the template that the run used; nil for an own job.
	Template *TemplateUse `json:"template,omitempty"`
	// FolderEnv is the working dir .env that the first turn loaded: key
	// names only.
	FolderEnv      *folderenv.Summary `json:"folder_env,omitempty"`
	Tokens         pricing.TokenUsage `json:"tokens"`
	CoalescedCount int                `json:"coalesced_count,omitempty"`
	Session        SessionSpec        `json:"session"`
	// PreviousRunID is the run that a new session follows (a fresh start
	// or a rerun).
	PreviousRunID  string   `json:"previous_run_id,omitempty"`
	ResumeAttempts int      `json:"resume_attempts,omitempty"`
	Outcome        *Outcome `json:"outcome,omitempty"`
	// BlockedBy is the live run that made a skipped run skip.
	BlockedBy *SkipBlock `json:"blocked_by,omitempty"`
	QueueID   string     `json:"queue_id,omitempty"`
	// FollowUpID is the follow-up that started this run.
	FollowUpID string `json:"follow_up_id,omitempty"`
	TraceID    string `json:"trace_id"`
	// BackupFor is the harness that this run stands in for: its limit moved
	// the job to this harness.
	BackupFor string `json:"backup_for,omitempty"`
	// MemoryHash is the launch-time MEMORY.md hash; empty when memory is off.
	MemoryHash string `json:"memory_hash,omitempty"`
	// RuntimePID is the subprocess child pid for runtime=cli runs.
	RuntimePID int `json:"runtime_pid,omitempty"`
	// PrunedAt is when the run lost its events and files to keep_runs.
	PrunedAt *time.Time `json:"pruned_at,omitempty"`
	// Access is the connections of the last launch. Only Get fills it.
	Access []AccessEntry `json:"access,omitempty"`
	// Tools is the tools of the last launch. Only Get fills it.
	Tools    *RunTools `json:"tools,omitempty"`
	Revision int64     `json:"revision"`
	// AudienceID is the audience of what the run heard; ViewerID is the
	// audience that the run reads with. Neither is on the wire.
	AudienceID string `json:"-"`
	ViewerID   string `json:"-"`
	// Role is the role of a child run: step or test. Empty is a normal run.
	Role string `json:"role,omitempty"`
	// ParentRunID and ParentStepID name the run and the step that started a
	// child run.
	ParentRunID  string `json:"parent_run_id,omitempty"`
	ParentStepID string `json:"parent_step_id,omitempty"`
	// FromStep is the step that a retry of a step run starts at.
	FromStep string `json:"from_step,omitempty"`
	// Steps is the step summary of a step run. Get and List fill it.
	Steps *StepsSummary `json:"steps,omitempty"`
	// Outputs is the output contract of the run.
	Outputs map[string]any `json:"outputs,omitempty"`
	// OutputsState is pending, valid or invalid for a run that declares
	// outputs, and empty for a run that declares none. OutputSpec is the
	// contract at launch. OutputFixes counts the fix turns that the run got.
	// Neither is on the wire.
	OutputsState OutputsState `json:"outputs_state,omitempty"`
	OutputSpec   job.Outputs  `json:"-"`
	OutputFixes  int          `json:"-"`
	// StepCostUSD is the sum of the cost of the child runs of a steps run.
	// Only Get fills it.
	StepCostUSD float64 `json:"step_cost_usd,omitempty"`
}

// OutputsState is the state of the outputs of a run.
type OutputsState string

// The states of the outputs of a run. A run that declares no outputs has none.
const (
	OutputsNone    OutputsState = ""
	OutputsPending OutputsState = "pending"
	OutputsValid   OutputsState = "valid"
	OutputsInvalid OutputsState = "invalid"
)

// SkipBlock is the run that blocked a skipped run, as it is now.
type SkipBlock struct {
	RunID     string    `json:"run_id"`
	Status    Status    `json:"status"`
	StartedAt time.Time `json:"started_at"`
}

// attachKindFor derives the persisted attach kind from the launch options.
func attachKindFor(opts CreateOpts) string {
	switch {
	case opts.PaneSession != "":
		return "pane"
	case opts.Runtime == "native":
		return "none"
	case opts.Runtime == "cli":
		return "events"
	}
	return ""
}

// EffectiveStatus is the human outcome when one is set, else the machine
// status the reaper recorded.
func (r *Run) EffectiveStatus() Status {
	if r.Outcome != nil {
		return r.Outcome.Status
	}
	return r.Status
}

// sentinelKey names the completion sentinel of the current turn. A resumed
// pane shows the earlier turns again, so each turn after the first has its
// own sentinel.
func (r *Run) sentinelKey() string {
	if r.TurnCount > 1 {
		return r.ID + "_" + strconv.Itoa(r.TurnCount)
	}
	return r.ID
}

// Timeline — two-layer segments + point events.
type Timeline struct {
	RunID    string            `json:"run_id"`
	Segments []TimelineSegment `json:"segments"`
	Events   []TimelinePoint   `json:"events"`
}

type TimelineSegment struct {
	Layer      string          `json:"layer"` // run|session
	State      string          `json:"state"`
	Start      time.Time       `json:"start"`
	End        *time.Time      `json:"end,omitempty"`
	DurationMS *int64          `json:"duration_ms,omitempty"`
	Reason     string          `json:"reason,omitempty"`
	Source     string          `json:"source,omitempty"`
	Detail     json.RawMessage `json:"detail,omitempty"`
}

type TimelinePoint struct {
	Kind   string          `json:"kind"`
	At     time.Time       `json:"at"`
	Source string          `json:"source,omitempty"`
	Detail json.RawMessage `json:"detail,omitempty"`
}
