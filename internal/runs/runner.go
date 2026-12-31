package runs

import (
	"bufio"
	"bytes"
	"cmp"
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"maps"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/google/uuid"
	"github.com/oklog/ulid/v2"
	agentwire "github.com/trebi-ai/agent-wire"
	"github.com/trebi-ai/trebi/internal/agentcli"
	config "github.com/trebi-ai/trebi/internal/config"
	"github.com/trebi-ai/trebi/internal/dispatch"
	"github.com/trebi-ai/trebi/internal/files"
	"github.com/trebi-ai/trebi/internal/folderenv"
	"github.com/trebi-ai/trebi/internal/harness"
	"github.com/trebi-ai/trebi/internal/home"
	"github.com/trebi-ai/trebi/internal/job"
	"github.com/trebi-ai/trebi/internal/journal"
	"github.com/trebi-ai/trebi/internal/memory"
	"github.com/trebi-ai/trebi/internal/pricing"
	"github.com/trebi-ai/trebi/internal/questions"
	"github.com/trebi-ai/trebi/internal/redact"
	"github.com/trebi-ai/trebi/internal/secrets"
	"github.com/trebi-ai/trebi/internal/skills"
	"github.com/trebi-ai/trebi/internal/state"
	"github.com/trebi-ai/trebi/internal/store"
	"github.com/trebi-ai/trebi/internal/tools"
	"github.com/trebi-ai/trebi/internal/uploads"
	"github.com/trebi-ai/trebi/internal/visor"
)

const (
	readyTimeout       = 90 * time.Second
	resumeReadyTimeout = 90 * time.Second
	CompletionPrefix   = job.CompletionPrefix
)

// CompletionSentinel is the exact token a run must output to signal done.
func CompletionSentinel(runID string) string {
	if runID == "" {
		return CompletionPrefix
	}
	return CompletionPrefix + "_" + runID
}

// PromptSuffix appends the completion instruction for the harness.
func PromptSuffix(runID string) string {
	return fmt.Sprintf("\n\nWhen you have completed this task successfully, output exactly this on its own line (nothing else): %s",
		CompletionSentinel(runID))
}

// FailurePrefix starts the line a job run prints when it cannot do its task.
const FailurePrefix = "TREBI_RUN_FAILED"

// ClassReported is the class of the error event of a reported failure.
const ClassReported = "reported"

// FailureSentinel is the failure token of one turn.
func FailureSentinel(key string) string {
	return FailurePrefix + "_" + key
}

var failureLine = regexp.MustCompile(`(?m)^[^\pL\pN]*` + FailurePrefix + `(?:_([A-Za-z0-9_]+))?:[ \t]*(.*)$`)

// ReportedFailure finds the last failure line in text and returns its reason.
// An empty key accepts any key. The prompt echo has the reason "<reason>" and
// does not count.
func ReportedFailure(text, key string) (string, bool) {
	ms := failureLine.FindAllStringSubmatch(text, -1)
	for i := len(ms) - 1; i >= 0; i-- {
		if key != "" && ms[i][1] != key {
			continue
		}
		reason := strings.TrimSpace(strings.Trim(ms[i][2], " \t`*|│"))
		if reason == "" || strings.HasPrefix(reason, "<") {
			continue
		}
		return reason, true
	}
	return "", false
}

// memoryPromptSentence is the one extra completion instruction for memory runs.
const memoryPromptSentence = "Update MEMORY.md before you print the completion line. The daemon validates the file."

// maxMemoryFixes caps the fix-injection cycle per run (B22 §3.3). The gate
// checks the file again after each fix.
const maxMemoryFixes = 5

// MemoryLaunch is the MEMORY.md seam of one launch: the workspace root
// (the files jail), the file path relative to it, and the resolved options.
type MemoryLaunch struct {
	Root string
	Rel  string
	Opt  memory.Options
}

// NewMemoryLaunch resolves the MEMORY.md launch seam for a parsed job: the
// sibling path under root plus options after config defaults. Nil = off.
func NewMemoryLaunch(j *job.Job, root string) *MemoryLaunch {
	if j == nil || !j.Memory || root == "" {
		return nil
	}
	dir, err := filepath.Rel(root, j.Dir)
	if err != nil || dir == ".." || strings.HasPrefix(dir, ".."+string(filepath.Separator)) {
		return nil
	}
	def := config.DefaultMemory()
	if c, cerr := config.Load(); cerr == nil {
		def = c.Defaults.Memory
	}
	return &MemoryLaunch{Root: root, Rel: filepath.Join(dir, "MEMORY.md"), Opt: j.MemoryOpts.Resolve(def)}
}

// LaunchOpts controls how CreateAndLaunch runs a harness.
type LaunchOpts struct {
	CreateOpts
	// Prompt full body (not just preview).
	Prompt string
	// Attachments are the files of the first prompt. A pane run gets their
	// paths in the prompt text.
	Attachments uploads.Attachments
	// CoalesceText is the text a coalesce delivers to the live run. An
	// operator launch has no Prompt yet at that point. A job launch that
	// continues a session (session.continue) sends it in place of Prompt.
	CoalesceText string
	// Wake asks the composer to build the prompt for an operator launch
	// (Kind assistant|agent). Ignored when Prompt is set.
	Wake *WakeOpts
	// Memory is the MEMORY.md seam; nil = memory off.
	Memory *MemoryLaunch
	// StateDecl is the state collections that the job declares. JobID is
	// the state owner.
	StateDecl map[string]state.Collection
	// Template is the template that the job or agent links to. The launch
	// fills it; nil for an own job.
	Template *TemplateUse
	// Kit is the owning agent's reusable run kit.
	Kit *job.KitYAML
	// JobSkills is the job's own preferred skill list.
	JobSkills []string
	// Skills is the effective skill set of the run. The launch fills it.
	Skills []skills.Resolved
	// JobConnectors is the job's own connector list. It adds to the kit
	// list.
	JobConnectors []string
	// JobSend is the send mode of the job connectors. It wins over the kit.
	JobSend map[string]job.SendMode
	// Actions are the connector actions resolved for this launch (Part F.3).
	Actions []ConnectorAction
	// Tools is the tool view of this launch. The zero value keeps the
	// daemon PATH.
	Tools ToolView
	// Command override (bare harness name or full argv string). Empty → harness name.
	Command string
	// ResumeSessionID warm-resumes that session.
	ResumeSessionID string
	// ReopenRunID makes the launch the next turn of that run, not a new run.
	ReopenRunID string
	// Fake: run a local shell command instead of a real harness (tests/CI).
	FakeCommand []string
	// SkipReady skips WaitReady (tests).
	SkipReady bool
	// Env extra env for the pane. A value can be a "secret:NAME" reference.
	Env map[string]string
	// SecretEnv is Env with the references expanded at run start. It lives in
	// memory only. The runtimes read it in place of Env.
	SecretEnv map[string]string
	// SecretValues are the values that SecretEnv holds, by secret name.
	SecretValues map[string]secrets.Secret
	// Effort overrides the harness default for this run (launch flag).
	// It already includes the harness default; empty = vendor default.
	// CreateOpts.Model is the model flag.
	Effort string
	// IfRunning policy for overlap: queue|skip|replace. Empty resolves to
	// the config default, then queue.
	IfRunning string
	// Conversation sends the prompt into a live run of the same
	// conversation, whatever IfRunning says. The queue lane sets it for an
	// item with a conversation key.
	Conversation bool
	// ContinueMS is session.continue: with Conversation and no live run, the
	// launch continues the session of the newest run of the conversation
	// that ended inside this window. 0 is off.
	ContinueMS int64
	// BypassOverlap launches next to a live run. Only resume paths set it.
	BypassOverlap bool
	// Continuation continues the newest run of the conversation with no time
	// limit when ContinueMS is 0 (plan A.11). It replaces Prompt.
	Continuation *Continuation
	// Files are written to home.RunDir(ID) just before the launch, by file
	// name. A skipped or coalesced launch writes none. They need ID.
	Files map[string][]byte
	// Routed marks a harness that came from the job, not from a person. A
	// deferred launch then routes again to a backup at launch time.
	Routed bool
	// Hot is the input of the related-now match; nil makes none.
	Hot *HotInput
	// Steps says where a step run starts and ends (T1e, T3c); nil runs the
	// whole plan.
	Steps *StepPlan
	// SkipChecks passes the check steps of a launch (T1d).
	SkipChecks bool

	// cfg is the config of this launch. CreateAndLaunch loads it once.
	cfg *config.Config
	// handedOver marks a launch that ended the live run of its conversation.
	// It continues that session, whatever ContinueMS says.
	handedOver bool
	// times are the preparation times of this launch.
	times *launchTimes
}

// launchTimes are the preparation times of one launch for the log line
// run.launch. The nil value records nothing.
type launchTimes struct {
	start time.Time
	attrs []any
}

func (t *launchTimes) add(part string, from time.Time) {
	if t != nil {
		t.attrs = append(t.attrs, part+"_ms", time.Since(from).Milliseconds())
	}
}

// Continuation is a message that continues a conversation (plan A.11).
type Continuation struct {
	Text        string // the prompt when the session resumes
	FreshPrompt string // the prompt when the launch starts a new session
}

// Values of session.if_running.
const (
	IfRunningQueue   = "queue"
	IfRunningSkip    = "skip"
	IfRunningReplace = "replace"
)

// Overlap outcomes that are not if_running values.
const (
	OverlapCoalesce = "coalesce"
)

// ErrRunActive is a queue launch that must wait for a live run of the same
// job and conversation. No run row is created.
var ErrRunActive = errors.New("run active")

// QueueItem returns the queue row of a launch that waits for a live run of
// its job. The queue lane rebuilds the options from the job file and this
// request.
func (o *LaunchOpts) QueueItem(connector string) *dispatch.QueueItem {
	lr := &dispatch.LaunchRequest{
		Reason:         string(o.Reason),
		Harness:        o.Harness,
		Runtime:        o.Runtime,
		Prompt:         o.Prompt,
		Inputs:         o.Inputs,
		ConversationID: o.ConversationID,
		FollowUpID:     o.FollowUpID,
	}
	if o.Wake != nil {
		lr.Wake = &dispatch.LaunchWake{Body: o.Wake.Body, ExtraPrompt: o.Wake.ExtraPrompt, Message: o.Wake.Message}
	}
	if t := o.Trigger; t != nil && t.EventID != "" {
		lr.Event = &dispatch.LaunchEvent{ID: t.EventID, Connector: t.Connector, RouteID: t.RouteID, Vars: t.Vars}
	}
	lr.ChainPath = o.ChainPath
	if o.Routed {
		lr.Routed = true
		lr.Harness = cmp.Or(o.BackupFor, o.Harness)
	}
	return &dispatch.QueueItem{
		Connector:       connector,
		TraceID:         o.TraceID,
		WorkspaceID:     o.WorkspaceID,
		JobID:           o.JobID,
		JobName:         o.JobName,
		Kind:            o.Kind,
		ConversationKey: o.ConversationKey,
		Status:          dispatch.QueuePending,
		Launch:          lr,
	}
}

// config returns the config of the launch, and loads it when unset (tests).
func (o LaunchOpts) config() *config.Config {
	if o.cfg != nil {
		return o.cfg
	}
	cfg, _ := config.Load()
	return cfg
}

// QueueResult maps the overlap outcome of a launch of r to a queue result.
func (r *Run) QueueResult(outcome string) dispatch.QueueResult {
	switch outcome {
	case IfRunningSkip:
		return dispatch.ResultSkipped
	case OverlapCoalesce:
		return dispatch.ResultCoalesced
	}
	// Fail-fast launch (nil error, failed run) is a dead event, not launched.
	if r.Status == StatusFailed {
		return dispatch.ResultDead
	}
	return dispatch.ResultLaunched
}

// writeFiles writes the run input files of a launch.
func (o *LaunchOpts) writeFiles() error {
	if len(o.Files) == 0 {
		return nil
	}
	if o.ID == "" {
		return errors.New("run files need a run id")
	}
	dir := home.RunDir(o.ID)
	if err := os.MkdirAll(dir, 0o700); err != nil {
		return err
	}
	for name, data := range o.Files {
		if err := os.WriteFile(filepath.Join(dir, filepath.Base(name)), data, 0o600); err != nil {
			return fmt.Errorf("run file %s: %w", name, err)
		}
	}
	return nil
}

// wantsFake reports the fake-harness path (contract e2e without real LLM binary).
// harnessName is the harness of the launch. A variant keeps its own name.
func (o *LaunchOpts) harnessName() string {
	if o.Command == "" && o.Harness != "" && harness.Known(o.Harness) {
		return o.Harness
	}
	return agentcli.Detect(cmp.Or(o.harnessCommand(), "claude")).Name()
}

func (o *LaunchOpts) wantsFake() bool {
	return len(o.FakeCommand) > 0 || o.Harness == "fake" || os.Getenv("TREBI_FAKE_HARNESS") != ""
}

func (o *LaunchOpts) fakeTranscriptPath(dir string) string {
	name := o.Harness
	if name == "" || name == "fake" {
		name = agentcli.Claude
	}
	tool, ok := agentcli.ByName(name)
	if !ok {
		return ""
	}
	path, err := tool.TranscriptPath(home.HarnessDir(name), "", o.SessionID)
	if err != nil {
		return ""
	}
	return path
}

// applyResumePlan sets session identity for a resume launch.
func (o *LaunchOpts) applyResumePlan(plan *agentcli.LaunchPlan) {
	if plan.SessionID == "" {
		plan.SessionID = o.ResumeSessionID
	}
	o.SessionID = plan.SessionID
	// A request answer, a message, a chain message, and a conversation event keep their
	// own reason.
	switch o.Reason {
	case ReasonRequest, ReasonMessage, ReasonTrigger, ReasonAsk, ReasonHandoff, ReasonReply, ReasonFollowUp:
	default:
		o.Reason = ReasonResume
	}
}

// CreateAndLaunch inserts a run and starts the harness (in a pane) or fake process.
// The second return is the overlap outcome: "" (no live run or bypass) | skip | coalesce | replace.
// On skip/coalesce the returned run is the skipped row / the live run — no launch happens.
// On queue with a live run it returns ErrRunActive and creates no row.
func (s *Service) CreateAndLaunch(ctx context.Context, opts LaunchOpts) (*Run, string, error) {
	// Decide human status before minting a token: a token identifies the run
	// process, not the human who launched it.
	humanManual := opts.CreateOpts.ActorToken == "" && opts.Reason == ReasonManual
	if err := s.refuseArchived(ctx, opts.WorkspaceID); err != nil {
		return nil, "", err
	}
	if err := s.refuseArchivedJob(ctx, opts); err != nil {
		return nil, "", err
	}
	if err := s.checkPause(ctx, &opts); err != nil {
		return nil, "", err
	}
	// Mint before Create so every runtime branch can pass the plaintext to
	// the process environment; the persisted row gets only the hash.
	if opts.CreateOpts.ActorToken == "" {
		token, _, err := mintActorToken()
		if err != nil {
			return nil, "", err
		}
		opts.CreateOpts.ActorToken = token
	}
	// A human manual wake has no actor token and is deliberately allowed over
	// budget; the gate still gives automated launches and agent calls a vote.
	if s.budgetGate != nil && !humanManual {
		ok, reason, err := s.budgetGate.Allow(ctx, opts.WorkspaceID, opts.JobName, opts.Kind)
		if err != nil {
			return nil, "", err
		}
		if !ok {
			return nil, "", fmt.Errorf("%w: %s", ErrBudgetExceeded, reason)
		}
	}
	opts.times = &launchTimes{start: time.Now()}
	// A missing template stops the launch before it can replace a live run.
	err := s.resolveTemplate(ctx, &opts)
	opts.times.add("template", opts.times.start)
	if err != nil {
		var te *TemplateError
		if errors.As(err, &te) {
			run, ferr := s.FailBeforeLaunch(ctx, opts, EndTemplate, map[string]string{"code": te.Code, "message": te.Message})
			return run, "", ferr
		}
		return nil, "", err
	}
	// Actions resolve before the overlap policy: a launch that then fails
	// must not replace a live run. A step run starts no harness, so the fake
	// one does not change it.
	if opts.Runtime == RuntimeSteps || !opts.wantsFake() {
		if err := s.resolveActions(ctx, &opts); err != nil {
			var le *ConnectorLoginError
			if errors.As(err, &le) {
				run, ferr := s.FailBeforeLaunch(ctx, opts, EndConnectorLogin, map[string]string{
					"connector": le.Connector, "message": "Log in again to " + le.Title,
				})
				return run, "", ferr
			}
			if errors.Is(err, secrets.ErrSourceLocked) {
				run, ferr := s.failSecretsLocked(ctx, opts, err)
				return run, "", ferr
			}
			return nil, "", err
		}
	}
	// Tools resolve before the overlap policy too.
	from := time.Now()
	err = s.resolveTools(ctx, &opts)
	opts.times.add("tools", from)
	if err != nil {
		if errors.Is(err, ErrToolsMissing) {
			run, ferr := s.failToolsMissing(ctx, opts, err)
			return run, "", ferr
		}
		return nil, "", err
	}
	opts.cfg = opts.config()
	if err := s.applyPower(ctx, &opts); err != nil {
		return nil, "", err
	}
	var outcome string
	// Overlap policy against live runs of the same job (assistant: same conversation).
	if opts.JobID != "" && opts.WorkspaceID != "" && !opts.BypassOverlap {
		oc, done, err := s.applyIfRunning(ctx, &opts)
		if err != nil {
			return nil, "", err
		}
		if done != nil {
			return done, oc, nil
		}
		outcome = oc
	}
	if opts.MaxDurationMS == 0 && (opts.Kind == KindJob || opts.Kind == KindAgent || opts.Kind == "") {
		opts.MaxDurationMS = defaultMaxDurationMS(opts.cfg)
	}
	if opts.Runtime == RuntimeSteps {
		return s.launchSteps(ctx, opts)
	}
	// The outputs contract comes from the current job file. A launch that a
	// queue row built reads a file that was valid then, so an error reads as
	// no contract.
	if opts.Outputs == nil && (opts.Kind == KindJob || opts.Kind == "") && opts.JobID != "" && s.outRes != nil {
		o, err := s.outRes.JobOutputs(ctx, opts.JobID)
		if err != nil {
			s.log.Warn("job outputs", "job_id", opts.JobID, "error", err)
		}
		opts.Outputs = o
	}
	var fallback map[string]string
	if opts.Conversation && opts.ResumeSessionID == "" && (opts.ContinueMS > 0 || opts.Continuation != nil || opts.handedOver) {
		fallback = s.continueConversation(ctx, &opts)
	}
	if f := opts.Continuation; f != nil {
		opts.Prompt = f.FreshPrompt
		if opts.ResumeSessionID != "" {
			opts.Prompt = f.Text
		}
	} else if opts.ResumeSessionID != "" && opts.CoalesceText != "" {
		// A continued session holds the job prompt or the wake; it gets only the message.
		opts.Prompt = opts.CoalesceText
	}

	if opts.SessionID == "" && opts.ResumeSessionID == "" {
		opts.SessionID = uuid.NewString()
	}
	from = time.Now()
	related, relatedMode := s.applyRelated(ctx, &opts)
	opts.times.add("related", from)
	from = time.Now()
	s.prepMemory(ctx, &opts)
	opts.times.add("memory", from)
	from = time.Now()
	s.resolveSkills(ctx, &opts)
	s.resolveItems(ctx, &opts)
	opts.times.add("skills", from)
	s.applyWakePrompt(ctx, &opts)
	var hints []string
	if opts.ResumeSessionID == "" {
		if t := agentcli.Detect(cmp.Or(opts.harnessCommand(), "claude")); runRuntimeName(s, t, opts) == "tui" {
			hints = append(hints, opts.Tools.Instructions) // a pane has no other way to get them
		}
		hints = append(hints, connectorHint(opts.Actions), scopedSkillHint(opts.Skills), viewSkillHint(opts.Tools, opts.Skills, opts.Actions), LoginHint(opts.Tools.LeftOut), outputsHint(opts.Outputs))
	}
	for _, hint := range append(hints, s.promptHints(ctx, opts)...) {
		if hint == "" {
			continue
		}
		if strings.TrimSpace(opts.Prompt) == "" {
			opts.Prompt = hint
		} else {
			opts.Prompt = strings.TrimSpace(opts.Prompt) + "\n\n" + hint
		}
	}
	if opts.PromptPreview == "" {
		opts.PromptPreview = opts.Prompt
	}
	opts.CreateOpts.Prompt = opts.Prompt
	if err := opts.writeFiles(); err != nil {
		return nil, "", err
	}

	run, err := s.launch(ctx, opts)
	if err == nil && run != nil {
		s.log.InfoContext(ctx, "run.launch", append([]any{"run_id", run.ID, "total_ms", time.Since(opts.times.start).Milliseconds()}, opts.times.attrs...)...)
	}
	if err == nil && run != nil && fallback != nil {
		s.AddEvent(ctx, run.ID, "continue_fallback", "runner", fallback)
	}
	if err == nil && run != nil && related != nil {
		s.recordRelated(ctx, run.ID, *related, relatedMode)
	}
	return run, outcome, err
}

// applyPower reads the Power setting of the conversation. When it is on, the
// power model of the harness replaces the model of the launch.
func (s *Service) applyPower(ctx context.Context, opts *LaunchOpts) error {
	if opts.ConversationID == "" || opts.Runtime == RuntimeSteps {
		return nil
	}
	err := s.st.DB().QueryRowContext(ctx, `SELECT power FROM conversations WHERE id=?`, opts.ConversationID).Scan(&opts.Power)
	if err != nil && !errors.Is(err, sql.ErrNoRows) {
		return fmt.Errorf("power of conversation %s: %w", opts.ConversationID, err)
	}
	if opts.Power {
		opts.Model = cmp.Or(opts.cfg.HarnessPowerModel(opts.harnessName()), opts.Model)
	}
	return nil
}

// continueConversation points opts at the session of the newest finished run
// of its conversation when that run ended inside the session.continue window.
// A ContinueMS of 0 has no window (a follow-up, or a Power change).
// It returns the run event detail when a session was due but cannot continue.
func (s *Service) continueConversation(ctx context.Context, opts *LaunchOpts) map[string]string {
	rows, err := s.List(ctx, ListOpts{
		Workspace:            opts.WorkspaceID,
		Job:                  opts.JobID,
		Kind:                 opts.Kind,
		ConversationKey:      opts.ConversationKey,
		ConversationKeyExact: true,
		Limit:                20,
	})
	if err != nil {
		s.log.Warn("continue lookup", "job_id", opts.JobID, "error", err)
		return nil
	}
	// A skip row has no session; the newest row with one is the conversation.
	i := slices.IndexFunc(rows, func(r *Run) bool { return r.SessionID != "" })
	if i < 0 {
		return nil
	}
	prev := rows[i]
	switch prev.Status {
	case StatusComplete, StatusExited, StatusTimedOut:
	default:
		return nil
	}
	if prev.EndedAt == nil || (opts.ContinueMS > 0 && time.Since(*prev.EndedAt) > time.Duration(opts.ContinueMS)*time.Millisecond) {
		return nil
	}
	if opts.Harness != "" && prev.Harness != opts.Harness {
		return nil
	}
	if prev.Runtime == "tui" && prev.Power != opts.Power {
		return nil // a resumed pane keeps its model
	}
	if _, path, err := prev.SessionFile(); err == nil {
		if _, statErr := os.Stat(path); statErr != nil {
			opts.PreviousRunID = prev.ID
			return map[string]string{"from": prev.ID, "because": "session file not found"}
		}
	}
	opts.ResumeSessionID = prev.harnessSessionID()
	opts.ReopenRunID = prev.ID
	opts.WorkingDir = cmp.Or(prev.WorkingDir, opts.WorkingDir)
	return nil
}

// harnessSessionID returns the id that the harness resumes. A codex pane run
// stores the trebi id, so the codex id comes from its rollout file name.
func (r *Run) harnessSessionID() string {
	if r.Harness != agentcli.Codex || r.Runtime != "tui" {
		return r.SessionID
	}
	_, path, err := r.SessionFile()
	if err != nil {
		return r.SessionID
	}
	return cmp.Or(agentcli.CodexRolloutID(path), r.SessionID)
}

// open creates the run, or reopens opts.ReopenRunID as its next turn.
func (s *Service) open(ctx context.Context, opts LaunchOpts) (*Run, error) {
	var run *Run
	var err error
	if opts.ReopenRunID == "" {
		run, err = s.Create(ctx, opts.CreateOpts)
	} else {
		run, err = s.Reopen(ctx, opts.ReopenRunID, opts.CreateOpts)
	}
	if err == nil && opts.Template != nil && !opts.DryRun {
		err = s.storeTemplate(ctx, run, opts.Template)
	}
	if err == nil && opts.FolderEnv != nil && !opts.DryRun {
		s.noteFolderEnv(ctx, run.ID, opts.FolderEnv)
	}
	if err == nil && !opts.DryRun {
		for _, a := range opts.Actions {
			if a.Note != "" {
				s.appendRunLog(run.ID, a.Note)
			}
		}
	}
	return run, err
}

// storeTemplate writes the template use into the run row and the timeline.
func (s *Service) storeTemplate(ctx context.Context, run *Run, use *TemplateUse) error {
	_, err := s.st.DB().ExecContext(ctx, `UPDATE runs SET template_id=?, template_ref=?, template_title=?, template_revision=? WHERE id=?`,
		use.ID, use.Ref, use.Title, use.Revision, run.ID)
	run.Template = use
	if err == nil {
		s.recordTemplate(ctx, run.ID, use)
	}
	return err
}

// noteFolderEnv logs the .env load of one launch, with key names only.
func (s *Service) noteFolderEnv(ctx context.Context, runID string, f *folderenv.Summary) {
	s.log.InfoContext(ctx, "folderenv.loaded", "run_id", runID, "path", f.Path,
		"keys", len(f.Keys), "skipped", f.Skipped, "overridden", f.Overridden, "err", f.Error)
	line := fmt.Sprintf("Loaded %d values from .env: %s", len(f.Keys), strings.Join(f.Keys, ", "))
	if f.Error != "" {
		line = "Did not load .env: " + f.Error
	}
	for _, sk := range f.Skipped {
		line += fmt.Sprintf("\nSkipped .env line %d: %s", sk.Line, sk.Reason)
	}
	s.appendRunLog(runID, line)
}

// launch starts the run on the runtime that opts select.
func (s *Service) launch(ctx context.Context, opts LaunchOpts) (run *Run, err error) {
	// A launch that fails after it read its secrets must not keep them.
	defer func() {
		if err != nil {
			s.releaseRunSecrets(opts.ID)
		}
	}()
	if opts.ReopenRunID != "" {
		// The MCP plan and the pane env name the run before it reopens.
		opts.ID = opts.ReopenRunID
	}
	if opts.wantsFake() {
		if err := s.resolveSecrets(ctx, &opts); err != nil {
			return s.failSecretsLocked(ctx, opts, err)
		}
		opts.Prompt, opts.Attachments = opts.Attachments.Inline(opts.Prompt), nil
		return s.launchFake(ctx, opts)
	}
	opts.cfg = opts.config()
	command := opts.harnessCommand()
	name := opts.harnessName()
	if !harnessOn(opts.cfg, name) {
		return s.FailBeforeLaunch(ctx, opts, EndHarnessOff, map[string]string{"message": harness.OffMessage(name)})
	}
	opts.Env = harnessEnvUnder(opts.cfg, name, opts.Env)
	if err := s.resolveSecrets(ctx, &opts); err != nil {
		return s.failSecretsLocked(ctx, opts, err)
	}
	// If binary not on PATH and no pin, fall back to fake when
	// TREBI_ALLOW_FAKE_FALLBACK=1, else fail fast.
	if command != "" && commandUnavailable(command) {
		if os.Getenv("TREBI_ALLOW_FAKE_FALLBACK") == "1" {
			return s.launchFake(ctx, opts)
		}
		return s.failFast(ctx, opts)
	}

	// Subprocess is the default vendor runtime (Part F); runtime: tui, the
	// kill switch, or a harness without a proven wire stays on the pane.
	if s.wantsCLI(agentcli.Detect(command), opts) {
		return s.launchCLI(ctx, opts)
	}
	opts.Prompt, opts.Attachments = opts.Attachments.Inline(opts.Prompt), nil
	return s.launchPane(ctx, opts)
}

// resolveSecrets expands the "secret:NAME" values of the launch env into
// opts.SecretEnv, once, at run start. The values stay in memory. A locked
// source gives a *secrets.LockedError.
func (s *Service) resolveSecrets(ctx context.Context, opts *LaunchOpts) error {
	if opts.ID == "" {
		opts.ID = ulid.Make().String()
	}
	if s.secrets == nil {
		opts.SecretEnv = make(map[string]string, len(opts.Env))
		for k, v := range opts.Env {
			if _, isRef := secrets.RefName(v); !isRef {
				opts.SecretEnv[k] = v
			}
		}
		return nil
	}
	x, err := s.secrets.Expand(ctx, opts.Env, secrets.Use{
		RunID: opts.ID, JobID: opts.JobID, WorkspaceID: opts.WorkspaceID, Actor: "run",
	})
	if err != nil {
		return err
	}
	opts.SecretEnv = x.Env
	opts.SecretValues = x.Used
	s.holdRunSecrets(opts.ID, x.Used)
	return nil
}

// failSecretsLocked ends a launch that could not read its secrets. A locked
// source gives the failed run and the error, so the queue waits for the unlock.
func (s *Service) failSecretsLocked(ctx context.Context, opts LaunchOpts, err error) (*Run, error) {
	var le *secrets.LockedError
	if !errors.As(err, &le) {
		return nil, err
	}
	// The retry of this queue row gets its own turn. A shared queue_id breaks
	// the unique index.
	opts.QueueID = ""
	run, ferr := s.FailBeforeLaunch(ctx, opts, EndSecretsLocked, map[string]string{
		"sources": strings.Join(le.Sources, ","),
		"message": "Waiting for a locked secret source: " + strings.Join(le.Sources, ", "),
	})
	if ferr != nil {
		return nil, ferr
	}
	return run, err
}

// resolveActions resolves the connector names of a launch and checks the
// support matrix (decision 8) before a run row exists. The job list adds to
// the kit list. The email name is built in; the resolver gets the rest. The
// apps of the agent of the run come last. A step run has no harness to check.
func (s *Service) resolveActions(ctx context.Context, opts *LaunchOpts) error {
	names := connectorNames(opts.JobConnectors, opts.Kit)
	trigger := s.triggerConnector(ctx, *opts)
	apps := s.appActions(ctx, *opts)
	if len(names) == 0 && trigger == "" && len(apps) == 0 {
		return nil
	}
	var actions []ConnectorAction
	managed := make([]string, 0, len(names))
	for _, n := range names {
		if n == job.EmailConnector {
			if a, ok := s.emailAction(ctx, *opts); ok {
				actions = append(actions, a)
			} else {
				s.log.Warn("email action skipped: the run has no owner agent", "job", opts.JobName)
			}
			continue
		}
		managed = append(managed, n)
	}
	if len(managed) > 0 {
		if s.actions == nil {
			return fmt.Errorf("%w: no connector resolver is wired", ErrActionsInvalid)
		}
		modes := map[string]job.SendMode{}
		if opts.Kit != nil {
			maps.Copy(modes, opts.Kit.Send)
		}
		maps.Copy(modes, opts.JobSend)
		resolved, err := s.actions.ResolveActions(ctx, opts.WorkspaceID, managed, modes)
		if errors.Is(err, secrets.ErrSourceLocked) {
			return err
		}
		if err != nil {
			return fmt.Errorf("%w: %w", ErrActionsInvalid, err)
		}
		for i, a := range resolved {
			if a.RunToken && a.MCP != nil {
				srv := *a.MCP
				srv.Headers = maps.Clone(srv.Headers)
				if srv.Headers == nil {
					srv.Headers = map[string]string{}
				}
				srv.Headers[tools.HeaderRunToken] = opts.ActorToken
				resolved[i].MCP = &srv
			}
		}
		// A resume names the run's connection ids next to the kit slugs, so
		// one connection can resolve twice.
		for _, a := range resolved {
			if !slices.ContainsFunc(actions, func(b ConnectorAction) bool { return b.ID == a.ID }) {
				actions = append(actions, a)
			}
		}
	}
	opts.Connectors = make([]string, 0, len(actions))
	opts.SendModes = nil
	for _, a := range actions {
		opts.Connectors = append(opts.Connectors, a.ID)
		if a.Send != "" {
			if opts.SendModes == nil {
				opts.SendModes = map[string]job.SendMode{}
			}
			opts.SendModes[a.ID] = a.Send
		}
	}
	if g := s.grantAction(ctx, *opts, trigger, actions); g != nil {
		actions = append(actions, *g)
	}
	// The apps come after the connectors and the grant. They are no connections, so connectors_json and the send modes leave them out.
	actions = append(actions, apps...)
	opts.Actions = actions
	if opts.Runtime == RuntimeSteps {
		return nil
	}
	tool := agentcli.Detect(cmp.Or(opts.harnessCommand(), "claude"))
	return s.ActionsSupported(ctx, tool.Name(), runRuntimeName(s, tool, *opts), hasMCP(actions))
}

// appActions gives the actions of the apps that the agent of the run uses. They are nil for the assistant, for a run with no job, and for a service with no apps. An error is logged and never fails a launch.
func (s *Service) appActions(ctx context.Context, opts LaunchOpts) []ConnectorAction {
	if s.appActs == nil || opts.JobID == "" || (opts.Kind != KindJob && opts.Kind != KindAgent && opts.Kind != "") {
		return nil
	}
	actions, err := s.appActs.RunActions(ctx, opts.WorkspaceID, opts.JobID)
	if err != nil {
		s.log.WarnContext(ctx, "app.actions_skipped", "job", opts.JobName, "err", err)
		return nil
	}
	return actions
}

// grantAction is the read-only action of the trigger connection when the
// kit does not name it. It never fails a launch: a problem skips the grant.
func (s *Service) grantAction(ctx context.Context, opts LaunchOpts, trigger string, kit []ConnectorAction) *ConnectorAction {
	covered := func(id, slug string) bool {
		return slices.ContainsFunc(kit, func(a ConnectorAction) bool { return a.ID == id || a.Slug == slug })
	}
	if trigger == "" || covered(trigger, trigger) {
		return nil
	}
	skip := func(reason string) *ConnectorAction {
		s.log.Info("connector.grant_skipped", "connector", trigger, "job", opts.JobName, "reason", reason)
		return nil
	}
	if s.actions == nil {
		return skip("no connector resolver is wired")
	}
	g, err := s.actions.GrantActions(ctx, opts.WorkspaceID, trigger)
	if err != nil {
		return skip(err.Error())
	}
	if g == nil {
		return skip("the connection has no read-only operation")
	}
	if covered(g.ID, g.Slug) {
		return nil
	}
	g.ReadOnly = true
	return g
}

// applyWakePrompt composes the prompt for an operator launch (Part F.3).
// A set Prompt or nil Wake wins. Without a composer it falls back to the
// var-expanded body plus extra prompt.
func (s *Service) applyWakePrompt(ctx context.Context, opts *LaunchOpts) {
	if opts.Prompt != "" || opts.Wake == nil {
		return
	}
	hint := combinedSkillHint(opts.Kit, opts.JobSkills, usedSkillNames(opts.Skills))
	if opts.Kind != KindJob && opts.Kind != "" && s.composer != nil {
		wake := *opts.Wake
		wake.Memory = opts.Memory
		composed, err := s.composer.ComposeWakePrompt(ctx, WakeScope{
			WorkspaceID: opts.WorkspaceID, Kind: opts.Kind, Name: opts.JobName, OwnerID: opts.JobID,
		}, wake)
		if err != nil {
			s.log.Warn("wake compose failed; using raw body", "job_id", opts.JobID, "err", err)
		} else if strings.TrimSpace(composed) != "" {
			opts.Prompt = strings.TrimSpace(composed + "\n\n" + hint)
			return
		}
	}
	opts.Prompt = joinExtra(opts.Wake.Body, opts.Wake.ExtraPrompt)
	if opts.Wake.Related != "" {
		opts.Prompt = relatedHeading + opts.Wake.Related + "\n\n" + opts.Prompt
	}
	if hint != "" {
		opts.Prompt = strings.TrimSpace(opts.Prompt + "\n\n" + hint)
	}
}

// prepMemory seeds, hashes, and injects MEMORY.md, the state block, and the
// recent notes for one launch (B22 §3.3, plan 2026-10-06 B5). It runs before
// wake composition so the composer reads a settled file. A files error skips
// memory for the launch (logged). Agents get memory and state through the
// wake composer. A resumed session already holds them; it only hears of an
// edit made while it was not running.
func (s *Service) prepMemory(ctx context.Context, opts *LaunchOpts) {
	data, mtime := s.memoryData(ctx, opts.Memory)
	if data != nil {
		opts.MemoryHash = memory.Hash(data)
	}
	if opts.ResumeSessionID != "" {
		if data != nil && s.memoryEditedSince(ctx, opts.ReopenRunID, mtime) {
			opts.Prompt = strings.TrimSpace(memoryEditedNote + "\n\n" + opts.Prompt)
		}
		return
	}
	if opts.Kind == KindAgent {
		return
	}
	var parts []string
	var doc *memory.Doc
	if data != nil {
		doc, _ = memory.Parse(data)
		parts = append(parts, memory.Render(doc))
	}
	if brief := s.stateBrief(ctx, *opts); brief != "" {
		parts = append(parts, strings.TrimSpace(brief))
	}
	if notes := s.recentNotes(ctx, *opts); notes != "" {
		parts = append(parts, notes)
	}
	if qs := s.yourQuestions(ctx, *opts); qs != "" {
		parts = append(parts, qs)
	}
	if data != nil {
		parts = append(parts, memory.Protocol(opts.Memory.Opt, memory.NewProtocolInfo(doc)))
	}
	if len(parts) > 0 {
		opts.Prompt = strings.Join(append(parts, opts.Prompt), "\n\n")
	}
}

// memoryEditedNote tells a resumed session that MEMORY.md changed while the
// session was not running.
const memoryEditedNote = "[trebi] MEMORY.md changed since your last turn. Read it again before you continue."

// memoryData seeds MEMORY.md and returns its bytes and mtime.
// Nil = memory off or not readable.
func (s *Service) memoryData(ctx context.Context, mem *MemoryLaunch) ([]byte, time.Time) {
	if mem == nil || s.fs == nil {
		return nil, time.Time{}
	}
	data, info, err := s.fs.Read(ctx, mem.Root, mem.Rel)
	switch {
	case errors.Is(err, files.ErrNotFound):
		if _, _, werr := s.fs.Write(ctx, mem.Root, mem.Rel, memory.Skeleton(), ""); werr != nil {
			s.log.Warn("memory seed", "rel", mem.Rel, "err", werr)
			return nil, time.Time{}
		}
		return memory.Skeleton(), time.Now()
	case err != nil:
		s.log.Warn("memory read", "rel", mem.Rel, "err", err)
		return nil, time.Time{}
	}
	return data, info.MTime
}

// memoryEditedSince reports a MEMORY.md mtime after the end of the last turn
// of runID. The session wrote its own edits before that turn ended.
func (s *Service) memoryEditedSince(ctx context.Context, runID string, mtime time.Time) bool {
	if runID == "" || mtime.IsZero() {
		return false
	}
	prev, err := s.Get(ctx, runID)
	if err != nil || prev.EndedAt == nil {
		return false
	}
	return mtime.After(*prev.EndedAt)
}

// stateBrief renders the state block of a job launch. "" when no briefer is
// wired, the run has no owner, or the owner has no state.
func (s *Service) stateBrief(ctx context.Context, opts LaunchOpts) string {
	if s.briefer == nil || opts.JobID == "" || (opts.Kind != KindJob && opts.Kind != "") {
		return ""
	}
	brief, err := s.briefer.Brief(ctx, state.Owner{
		ID: opts.JobID, WorkspaceID: opts.WorkspaceID, Collections: opts.StateDecl, Agent: job.OwnerOf(opts.JobName),
	})
	if err != nil {
		s.log.Warn("state brief", "job_id", opts.JobID, "err", err)
		return ""
	}
	return brief
}

// recentNotesMax caps the recent notes block of a job prompt.
const recentNotesMax = 2048

// recentNotes renders the newest 10 own notes of a job launch, newest first,
// at most 2 KiB. They replace the injected Log: the handoff to the next run.
// "" when no journal is wired, the launch is not a job, or it has no notes.
func (s *Service) recentNotes(ctx context.Context, opts LaunchOpts) string {
	if s.jr == nil || opts.JobID == "" || (opts.Kind != KindJob && opts.Kind != "") {
		return ""
	}
	scope, err := s.noteScope(ctx, opts.CreateOpts)
	if err != nil {
		s.log.Warn("recent notes", "job_id", opts.JobID, "err", err)
		return ""
	}
	notes, err := s.jr.Recent(ctx, opts.JobID, scope, 10)
	if err != nil || len(notes) == 0 {
		if err != nil {
			s.log.Warn("recent notes", "job_id", opts.JobID, "err", err)
		}
		return ""
	}
	b := strings.Builder{}
	b.WriteString("## Recent notes")
	for _, n := range notes {
		line := "\n" + journal.NoteLine(n)
		if b.Len()+len(line) > recentNotesMax {
			break
		}
		b.WriteString(line)
	}
	return b.String()
}

// questionSource lists the questions of an owner. *questions.Service
// satisfies it.
type questionSource interface {
	List(ctx context.Context, f questions.ListFilter) ([]questions.Question, string, error)
}

// WithQuestions sets the source of the Your questions block of a job prompt
// and of the terms of a launch with no message.
func (s *Service) WithQuestions(q questionSource) *Service {
	s.qs = q
	return s
}

const (
	// yourQuestionsMax caps the Your questions block of a job prompt.
	yourQuestionsMax = 2048
	// yourQuestionsDays is the window of the answered and closed questions.
	yourQuestionsDays = 7
)

// yourQuestions renders the open questions of a job launch and its
// questions answered or closed in the last 7 days, at most 10 of each, at
// most 2 KiB. The job learns an answer that another session received. ""
// when no source is wired, the launch is not a job, or both lists are empty.
func (s *Service) yourQuestions(ctx context.Context, opts LaunchOpts) string {
	if s.qs == nil || s.jr == nil || opts.JobID == "" || (opts.Kind != KindJob && opts.Kind != "") {
		return ""
	}
	scope, err := s.noteScope(ctx, opts.CreateOpts)
	if err != nil {
		s.log.Warn("your questions", "job_id", opts.JobID, "err", err)
		return ""
	}
	open, _, err := s.qs.List(ctx, questions.ListFilter{Scope: scope, OwnerID: opts.JobID, Statuses: []questions.Status{questions.StatusOpen}, Limit: 10})
	if err != nil {
		s.log.Warn("your questions", "job_id", opts.JobID, "err", err)
		return ""
	}
	done, _, err := s.qs.List(ctx, questions.ListFilter{
		Scope: scope, OwnerID: opts.JobID, Statuses: []questions.Status{questions.StatusAnswered, questions.StatusClosed},
		ClosedSince: time.Now().Add(-yourQuestionsDays * 24 * time.Hour), Limit: 10,
	})
	if err != nil {
		s.log.Warn("your questions", "job_id", opts.JobID, "err", err)
		return ""
	}
	if len(open) == 0 && len(done) == 0 {
		return ""
	}
	b := strings.Builder{}
	b.WriteString("## Your questions")
	for _, q := range append(open, done...) {
		line := "\n- " + questionLine(q)
		if b.Len()+len(line) > yourQuestionsMax {
			break
		}
		b.WriteString(line)
	}
	return b.String()
}

// noteScope is the read scope of a job launch: the family of the job, the
// audiences that its viewer reads, and the legacy notes of the job itself.
func (s *Service) noteScope(ctx context.Context, opts CreateOpts) (journal.ReadScope, error) {
	_, family, err := s.jr.FamilyOf(ctx, opts.JobID)
	if err != nil {
		return journal.ReadScope{}, err
	}
	scope := journal.ReadScope{Family: family, SelfOwner: opts.JobID}
	if s.aud == nil {
		return scope, nil
	}
	viewer, err := s.ViewerOf(ctx, &Run{ID: opts.ID, Workspace: opts.WorkspaceID, ConversationID: opts.ConversationID, ViewerID: opts.ViewerID})
	if err != nil {
		return journal.ReadScope{}, err
	}
	vis, err := s.aud.Visible(ctx, opts.WorkspaceID, viewer)
	if err != nil {
		return journal.ReadScope{}, err
	}
	scope.Visible = &vis
	return scope, nil
}

// memoryFor resolves the gate-time memory seam for a stored run. Nil when the
// run launched without memory or no resolver is wired.
func (s *Service) memoryFor(ctx context.Context, run *Run) *MemoryLaunch {
	if run.MemoryHash == "" || s.memRes == nil {
		return nil
	}
	return s.memRes.MemoryLaunchFor(ctx, run)
}

// noNote is the code of the gate issue of a job run that acted and wrote no
// note. It is not a fault of MEMORY.md.
const noNote = "no_note"

// memoryIssues are the findings of one memory gate.
type memoryIssues []memory.Issue

// lines renders one issue per line. A MEMORY.md issue has the file prefix;
// no_note has none.
func (m memoryIssues) lines() []string {
	out := make([]string, 0, len(m))
	for _, iss := range m {
		if iss.Code == noNote {
			out = append(out, iss.Msg)
			continue
		}
		out = append(out, memory.FormatIssues("MEMORY.md", []memory.Issue{iss})...)
	}
	return out
}

// fix is the fix prompt. then ends its last line. When no_note is the only
// issue, the prompt asks for a note and not for a MEMORY.md fix.
func (m memoryIssues) fix(then string) string {
	if len(m) == 1 && m[0].Code == noNote {
		return noteFixAsk + then
	}
	return strings.Join(m.lines(), "\n") + "\n" + memoryFixAsk + then
}

// detail is the damage for a person: no file name and no note issue, one
// issue per line, each a full sentence.
func (m memoryIssues) detail() string {
	out := make([]string, 0, len(m))
	for _, iss := range m {
		if iss.Code == noNote {
			continue
		}
		// The alert body drops double quotes, so keep the names readable.
		msg := strings.ReplaceAll(iss.Msg, `"`, "'")
		if !strings.HasSuffix(msg, ".") {
			msg += "."
		}
		if iss.Line > 0 {
			msg = fmt.Sprintf("Line %d: %s", iss.Line, msg)
		}
		out = append(out, msg)
	}
	return strings.Join(out, " ")
}

// broken tells if the file itself is damaged. A run that only wrote no
// note has a sound file.
func (m memoryIssues) broken() bool {
	for _, iss := range m {
		if iss.Code != noNote {
			return true
		}
	}
	return false
}

// gateMemory validates MEMORY.md at a completion sentinel. Empty result = pass.
func (s *Service) gateMemory(ctx context.Context, run *Run, mem *MemoryLaunch) memoryIssues {
	if mem == nil || run.MemoryHash == "" || s.fs == nil {
		return nil
	}
	data, _, err := s.fs.Read(ctx, mem.Root, mem.Rel)
	if err != nil {
		if errors.Is(err, files.ErrNotFound) {
			return memoryIssues{{Code: "missing", Msg: "file is missing. Restore it with the two sections."}}
		}
		return memoryIssues{{Code: "read_failed", Msg: fmt.Sprintf("read failed: %v", err)}}
	}
	issues := memoryIssues(memory.Validate(data, mem.Opt))
	if s.wroteNoNote(ctx, run, mem.Opt) {
		issues = append(issues, memory.Issue{Code: noNote,
			Msg: "This run sent a message, changed a record, or saved an artifact, and wrote no note. Write one with trebi note."})
	}
	return issues
}

// wroteNoNote reports a job run with require_note that sent a message,
// changed a record, or saved an artifact, and wrote no note. An agent turn
// needs no note: its messages are journal rows.
func (s *Service) wroteNoNote(ctx context.Context, run *Run, opt memory.Options) bool {
	if !opt.RequireNote || run.Kind != KindJob || s.jr == nil {
		return false
	}
	acted, err := s.jr.RunActed(ctx, run.ID)
	if err != nil || !acted {
		if err != nil {
			s.log.Warn("note gate", "run", run.ID, "err", err)
		}
		return false
	}
	has, err := s.jr.HasNote(ctx, run.ID, run.StartedAt)
	if err != nil {
		s.log.Warn("note gate", "run", run.ID, "err", err)
		return false
	}
	return !has
}

func (s *Service) launchFake(ctx context.Context, opts LaunchOpts) (*Run, error) {
	if opts.PaneSession == "" {
		opts.PaneSession = "trebi-fake-" + strings.ToLower(ulid.Make().String()[:8])
	}
	if opts.ResumeSessionID != "" {
		opts.SessionID = opts.ResumeSessionID
	}
	// Mark before the row turns running, so a sweep never sees a gap.
	if opts.ID == "" {
		opts.ID = ulid.Make().String()
	}
	s.markInProcess(opts.ID, true)
	defer s.markInProcess(opts.ID, false)
	run, err := s.open(ctx, opts)
	if err != nil {
		return nil, err
	}
	if opts.WorkingDir == "" {
		opts.WorkingDir = os.TempDir()
	}
	dir := opts.WorkingDir
	cmdArgs := opts.FakeCommand
	if len(cmdArgs) == 0 {
		cmd := os.Getenv("TREBI_FAKE_HARNESS_CMD")
		if cmd == "" {
			cmd = fmt.Sprintf("echo working; echo %s", CompletionSentinel(run.sentinelKey()))
		}
		cmdArgs = []string{"sh", "-c", cmd}
	}
	cmd := exec.CommandContext(ctx, cmdArgs[0], cmdArgs[1:]...)
	cmd.Dir = dir
	cmd.Env = fakeEnv(run, opts, dir)
	stdin, err := cmd.StdinPipe()
	if err != nil {
		return nil, err
	}
	stdout, err := cmd.StdoutPipe()
	if err != nil {
		return nil, err
	}
	var errBuf bytes.Buffer
	cmd.Stderr = &errBuf
	if err := cmd.Start(); err != nil {
		return nil, err
	}
	out, done := s.driveFake(ctx, run, opts, stdout, stdin)
	_ = stdin.Close()
	_ = cmd.Wait()
	output := out + errBuf.String()
	s.appendRunLog(run.ID, output)
	end, status := EndLaunch, StatusFailed
	switch {
	case done == EndOutput:
		end = EndOutput
	case done != "":
		end, status = done, StatusComplete
	case ctx.Err() != nil:
		end, status = EndMaxDuration, StatusTimedOut
	}
	tokens := &pricing.TokenUsage{Input: 1, Output: 1, Model: cmp.Or(opts.Model, opts.Harness)}
	if termErr := s.TerminateTurn(ctx, run.ID, run.TurnCount, status, end, tokens); termErr != nil {
		return run, fmt.Errorf("terminate: %w", termErr)
	}
	return s.Get(ctx, run.ID)
}

// driveFake streams fake-harness stdout and gates memory at each completion
// sentinel, then the outputs. It returns the captured stdout and how the run
// ended: EndSentinel when it completed, EndOutput when its outputs are not
// valid, and "" when no sentinel came.
// A fix message goes to the fake's stdin. A fake that exits without answering
// a memory fix counts as budget spent (recordMemoryInvalid, complete); one
// that exits without answering an outputs fix fails on its outputs.
func (s *Service) driveFake(ctx context.Context, run *Run, opts LaunchOpts, stdout io.Reader, stdin io.Writer) (string, EndReason) {
	sentinel := CompletionSentinel(run.sentinelKey())
	sc := bufio.NewScanner(stdout)
	sc.Buffer(make([]byte, 0, 64*1024), 1024*1024)
	var b strings.Builder
	attempts := 0
	awaitMemory, awaitOutputs := false, false
	var lastIssues memoryIssues
	for sc.Scan() {
		line := sc.Text()
		b.WriteString(line)
		b.WriteByte('\n')
		if strings.TrimSpace(line) != sentinel {
			continue
		}
		issues := s.gateMemory(ctx, run, opts.Memory)
		switch {
		case len(issues) == 0:
			s.recordMemoryValid(ctx, run)
		case attempts >= maxMemoryFixes:
			s.recordMemoryInvalid(ctx, run, issues, "fake")
		default:
			attempts++
			lastIssues = issues
			s.requestMemoryFix(ctx, run.ID, "fake", attempts, issues)
			if _, werr := io.WriteString(stdin, fixMessage(issues, run.sentinelKey())+"\n"); werr != nil {
				s.recordMemoryInvalid(ctx, run, issues, "fake")
				return b.String(), EndSentinel
			}
			awaitMemory = true
			continue
		}
		if end := s.gateFakeOutputs(ctx, run, stdin); end != "" {
			return b.String(), end
		}
		awaitMemory, awaitOutputs = false, true
	}
	if awaitMemory || awaitOutputs {
		if awaitMemory {
			s.recordMemoryInvalid(ctx, run, lastIssues, "fake")
		}
		// The fake left before it answered the fix: no turn is left, so the outputs are checked once more.
		if ctx.Err() == nil {
			if end := s.gateFakeOutputs(ctx, run, nil); end != "" {
				return b.String(), end
			}
		}
		return b.String(), EndSentinel
	}
	return b.String(), ""
}

// gateFakeOutputs reads the answer file of the fake harness and runs the
// outputs gate at its completion sentinel. It gives EndSentinel when the
// outputs are valid, EndOutput when the run fails on them, and "" when a fix
// went to stdin. A nil stdin gives no fix turn.
func (s *Service) gateFakeOutputs(ctx context.Context, run *Run, stdin io.Writer) EndReason {
	s.takeFakeAnswer(ctx, run)
	cur, problems, fix := s.outputsCheck(ctx, run)
	if len(problems) == 0 {
		return EndSentinel
	}
	text := outputsFixMessage(cur.OutputSpec, problems, run.sentinelKey())
	if fix && stdin != nil && s.requestOutputsFix(ctx, cur, "fake", problems, text) == nil {
		if _, err := io.WriteString(stdin, text+"\n"); err == nil {
			return ""
		}
	}
	s.recordOutputsInvalid(ctx, cur, "fake", problems)
	return EndOutput
}

// fakeAnswerFile is where the script of a fake harness writes the outputs of
// its run, as a JSON object at $TREBI_FAKE_ANSWER, before it prints the
// completion line. The runner removes the file at the end of the run.
const fakeAnswerFile = "fake-answer.json"

// takeFakeAnswer gives the run the answer file of the fake harness when the
// script wrote one, and removes the file.
func (s *Service) takeFakeAnswer(ctx context.Context, run *Run) {
	path := runFiles(run.ID).Path(fakeAnswerFile)
	b, err := os.ReadFile(path)
	if err != nil {
		return
	}
	if err := os.Remove(path); err != nil {
		s.log.Warn("remove the fake answer", "run", run.ID, "error", err)
	}
	var fields map[string]any
	if err := json.Unmarshal(b, &fields); err != nil {
		s.log.Warn("fake answer", "run", run.ID, "error", err)
		return
	}
	if _, err := s.Answer(ctx, run.ID, fields); err != nil {
		s.log.Warn("fake answer", "run", run.ID, "error", err)
	}
}

// launchPane drives a harness inside a pane (explicit runtime: tui).
func (s *Service) launchPane(ctx context.Context, opts LaunchOpts) (*Run, error) {
	opts.Runtime = "tui"
	command := cmp.Or(opts.harnessCommand(), "claude")
	// Prefer pinned binary under TREBI_HOME/bin/<tool>/current.
	command = resolveCommand(command)

	if opts.WorkingDir == "" && opts.ReopenRunID == "" {
		opts.WorkingDir, _ = os.Getwd()
	}
	cwd := opts.WorkingDir

	tool := detectTool(command, &opts)

	resuming := opts.ResumeSessionID != ""
	plan, err := preparePlan(tool, command, &opts)
	if err != nil {
		return nil, err
	}
	if err := injectMCPPlan(tool, &plan, &opts, s.runTrebiMCP(ctx, tool.Name(), "tui", opts.ActorToken)...); err != nil {
		return nil, err
	}
	command = plan.Command

	s.log.Info("open a pane", "job_id", opts.JobID, "cwd", cwd, "harness", tool.Name())
	wsRef, err := s.panes.Open(ctx, visor.PaneSpec{
		Title: sessionTitle(opts.JobName), Dir: cwd,
		Labels: map[string]string{LabelJob: opts.JobID, LabelWorkspace: opts.WorkspaceID},
	})
	if err != nil {
		return nil, err
	}
	opts.PaneSession = wsRef

	// Persist run before readiness so reaper can attribute the session.
	run, err := s.open(ctx, opts)
	if err != nil {
		_ = s.panes.Kill(context.WithoutCancel(ctx), wsRef) // the open error is the one to report
		return nil, err
	}
	s.AddEvent(ctx, run.ID, "launch", "runner", map[string]string{
		"harness": tool.Name(), "session_id": opts.SessionID, "pane": wsRef, "mode": "pane",
	})
	s.recordSkills(ctx, run.ID, opts.Skills)
	s.recordGiven(ctx, run.ID, run.TurnCount, opts)
	s.recordViewSkills(ctx, run.ID, opts.Tools, opts.Skills)
	s.recordAccess(ctx, run.ID, opts.Actions)
	s.recordTools(ctx, run.ID, opts.Tools)

	actEnv := actionEnv(opts.Actions, opts.Tools)
	sourceLine, envPath, err := paneEnvFile(run.WorkingDir, run.ID, opts.ActorToken, opts.Harness, tool.Name(), actEnv, opts.SecretEnv, plan.Env)
	if err != nil {
		return s.failLaunch(ctx, run, wsRef, err)
	}
	if err := s.panes.Send(ctx, wsRef, sourceLine+"\n"); err != nil {
		_ = os.Remove(envPath)
		return s.failLaunch(ctx, run, wsRef, err)
	}
	command = withHarnessPath(command, basePath(actEnv, opts.SecretEnv), os.Getenv("PATH"))
	if err := s.panes.Send(ctx, wsRef, command+"\n"); err != nil {
		return s.failLaunch(ctx, run, wsRef, err)
	}
	s.recordHarnessVersion(run.ID, opts.Harness)

	prompt := run.panePrompt(opts)
	if opts.SkipReady {
		if err := s.sendPrompt(ctx, wsRef, prompt, tool.Name()); err != nil {
			return s.failLaunch(ctx, run, wsRef, err)
		}
		s.SetSessionState(ctx, run.ID, SessionRunning, "launch")
		s.log.Info("run launched", "id", run.ID, "pane", wsRef, "harness", tool.Name())
		return s.Get(ctx, run.ID)
	}

	// WaitReady must not hold the HTTP request: the CLI times out at 30s and
	// cancelling the request used to kill the pane (session_gone / launch).
	go s.finishLaunch(run, wsRef, tool, prompt, resuming)
	return s.Get(ctx, run.ID)
}

// panePrompt is the prompt that a pane run types: the job prompt plus the
// sentinel, memory, and failure sentences.
func (r *Run) panePrompt(opts LaunchOpts) string {
	prompt := opts.Prompt
	if prompt == "" {
		prompt = opts.PromptPreview
	}
	prompt += PromptSuffix(r.sentinelKey())
	if opts.Memory != nil {
		prompt += " " + memoryPromptSentence
	}
	if kindOrDefault(opts.Kind) == KindJob {
		prompt += failurePromptSentence(r.sentinelKey())
	}
	return prompt
}

// finishLaunch waits for the harness composer, then pastes the prompt.
func (s *Service) finishLaunch(run *Run, wsRef string, tool agentcli.Tool, prompt string, resuming bool) {
	ctx := context.Background()
	s.markLaunching(run.ID, true)
	defer s.markLaunching(run.ID, false)
	ready, waitQ := s.waitHarnessReady(ctx, run, wsRef, tool, resuming)
	if !ready {
		return
	}
	if waitQ != "" {
		s.SetSessionState(ctx, run.ID, SessionWaiting, "dialog")
		if _, err := s.OpenApproval(ctx, run.ID, waitQ); err != nil {
			s.log.Warn("open approval", "run", run.ID, "error", err)
		}
		s.stashPendingPrompt(run.ID, pendingPrompt{session: wsRef, prompt: prompt, harness: tool.Name()})
		s.AddEvent(ctx, run.ID, "waiting", "dialog", map[string]string{"question": waitQ})
		s.log.Info("run waiting on dialog", "id", run.ID, "question", waitQ)
		return
	}
	s.deliverPrompt(ctx, run, wsRef, tool.Name(), prompt)
}

func (s *Service) deliverPrompt(ctx context.Context, run *Run, session, harness, prompt string) {
	if err := s.sendPrompt(ctx, session, prompt, harness); err != nil {
		_, _ = s.failLaunch(ctx, run, session, err)
		return
	}
	s.SetSessionState(ctx, run.ID, SessionRunning, "launch")
	s.log.Info("run launched", "id", run.ID, "pane", session, "harness", harness)
}

// FailBeforeLaunch records a terminal failed run without starting the harness.
// Use it when a producer (schedule, queue) has claimed work but cannot launch.
func (s *Service) FailBeforeLaunch(ctx context.Context, opts LaunchOpts, end EndReason, detail map[string]string) (*Run, error) {
	if opts.PromptPreview == "" {
		opts.PromptPreview = opts.Prompt
	}
	// Record the runtime the launch would have used, so a blocked auth/limit
	// row shows the subprocess posture rather than a pane it never opened.
	if opts.Runtime == "" {
		if s.cliDriverFor(opts.Harness) != nil {
			opts.Runtime = "cli"
		}
	}
	if opts.ReopenRunID != "" {
		opts.ID = opts.ReopenRunID
	}
	run, err := s.open(ctx, opts)
	if err != nil {
		return nil, err
	}
	if detail == nil {
		detail = map[string]string{}
	}
	if detail["message"] == "" {
		detail["message"] = "run failed: " + string(end)
	}
	if opts.Harness != "" && detail["harness"] == "" {
		detail["harness"] = opts.Harness
	}
	s.AddEvent(ctx, run.ID, "error", "launch", detail)
	s.appendRunLog(run.ID, detail["message"])
	switch end {
	case EndAuth:
		s.emitAuthProbeFailed(ctx, opts.Harness, run.ID, harness.SourceLaunch)
	case EndLimit:
		s.emitLimitExceeded(ctx, opts.Harness, run.ID)
	}
	_ = s.TerminateTurn(ctx, run.ID, run.TurnCount, StatusFailed, end, nil)
	return s.Get(ctx, run.ID)
}

// failFast records a failed run so the API does not hang on WaitReady.
func (s *Service) failFast(ctx context.Context, opts LaunchOpts) (*Run, error) {
	return s.FailBeforeLaunch(ctx, opts, EndLaunch, map[string]string{
		"message": "harness binary unavailable",
	})
}

// appendRunLog adds chunk to the run log without replacing earlier captures.
func (s *Service) appendRunLog(runID, chunk string) {
	s.appendRunLogWith(s.Redactor(runID), runID, chunk)
}

// appendRunLogWith is appendRunLog with a redactor that the caller took
// before the run ended.
func (s *Service) appendRunLogWith(red *redact.Set, runID, chunk string) {
	chunk = strings.TrimRight(red.String(chunk), "\n")
	if runID == "" || chunk == "" {
		return
	}
	path := filepath.Join(home.RunsLogDir(), runID+".log")
	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		s.log.Warn("run log mkdir", "run_id", runID, "err", err)
		return
	}
	f, err := os.OpenFile(path, os.O_CREATE|os.O_WRONLY|os.O_APPEND, 0o644)
	if err != nil {
		s.log.Warn("run log append", "run_id", runID, "err", err)
		return
	}
	defer f.Close()
	if st, err := f.Stat(); err == nil && st.Size() > 0 {
		chunk = "\n" + chunk
	}
	if _, err := f.WriteString(chunk + "\n"); err != nil {
		s.log.Warn("run log append", "run_id", runID, "err", err)
	}
}

func (s *Service) runLogExists(runID string) bool {
	_, err := os.Stat(filepath.Join(home.RunsLogDir(), runID+".log"))
	return err == nil
}

// closeSession captures the pane before it stops it, so the run log keeps
// what a tui run printed. Every teardown path comes through here. red is the
// redactor of the run, taken before the terminal write releases it.
func (s *Service) closeSession(ctx context.Context, runID, session string, red *redact.Set) {
	if session == "" {
		return
	}
	ctx = context.WithoutCancel(ctx)
	if out, err := s.panes.History(ctx, session); err == nil {
		// Keep the in-run capture; a final alt-screen is often just Ctrl-C chrome.
		if !s.runLogExists(runID) {
			s.appendRunLogWith(red, runID, paneCaptureHeader(out)+"\n"+out)
		}
	} else {
		s.log.Warn("run log capture", "run_id", runID, "session", session, "err", err)
	}
	if err := s.panes.Kill(ctx, session); err != nil {
		s.log.Warn("stop a pane", "run_id", runID, "session", session, "err", err)
	}
}

func (s *Service) failLaunch(ctx context.Context, run *Run, wsRef string, err error) (*Run, error) {
	red := s.Redactor(run.ID)
	_ = s.TerminateTurn(ctx, run.ID, run.TurnCount, StatusFailed, EndLaunch, nil)
	s.closeSession(ctx, run.ID, wsRef, red)
	got, _ := s.Get(ctx, run.ID)
	if got != nil {
		return got, fmt.Errorf("launch: %w", err)
	}
	return run, fmt.Errorf("launch: %w", err)
}

// waitHarnessReady waits for the harness prompt.
// ready=false means the run is already terminal.
// ready=true with a non-empty waitQ means a TUI dialog is stuck: keep the
// session, mark waiting, and let the reaper paste once the composer appears.
func (s *Service) waitHarnessReady(ctx context.Context, run *Run, wsRef string, tool agentcli.Tool, resuming bool) (ready bool, waitQ string) {
	runID := run.ID
	rt := readyTimeout
	if resuming {
		rt = resumeReadyTimeout
	}
	err := agentcli.WaitReadyTool(ctx, s.panes.Pane(wsRef), tool, rt)
	if err == nil {
		time.Sleep(tool.PostReadyDelay())
		s.stampHarnessAuthOK(ctx, cmp.Or(run.Harness, tool.Name()))
		return true, ""
	}
	var dw *agentcli.DialogWaitingError
	if errors.As(err, &dw) {
		q := dw.Question
		if q == "" {
			q = "harness is waiting on a choice"
		}
		return true, q
	}
	end := EndLaunch
	switch {
	case errors.Is(err, agentcli.ErrAuthMissing):
		end = EndAuth
		s.emitAuthProbeFailed(ctx, cmp.Or(run.Harness, tool.Name()), runID, harness.SourceProbe)
	case errors.Is(err, agentcli.ErrLimitExceeded):
		end = EndLimit
		s.emitLimitExceeded(ctx, cmp.Or(run.Harness, tool.Name()), runID)
	}
	red := s.Redactor(runID)
	_ = s.TerminateTurn(ctx, runID, run.TurnCount, StatusFailed, end, nil)
	s.closeSession(ctx, runID, wsRef, red)
	return false, ""
}

// DetectCompletion reports whether the pane shows the sentinel of key (see
// Run.sentinelKey).
func DetectCompletion(screen, runID string) bool {
	if runID == "" {
		return false
	}
	sentinel := CompletionSentinel(runID)
	flat := flattenForDetect(screen)
	const echoMarker = "output exactly"
	const echoWindow = 64
	from := 0
	for {
		idx := strings.Index(flat[from:], sentinel)
		if idx < 0 {
			return false
		}
		pos := from + idx
		start := pos - echoWindow
		if start < 0 {
			start = 0
		}
		if !strings.Contains(flat[start:pos], echoMarker) {
			return true
		}
		from = pos + len(sentinel)
	}
}

// countSentinels counts exact-line sentinel occurrences on a whole screen. A
// fix message quotes the sentinel mid-line, so exact-line matching keeps the
// injected echo from counting as a fresh completion.
func countSentinels(screen, runID string) int {
	sentinel := CompletionSentinel(runID)
	n := 0
	for _, line := range strings.Split(screen, "\n") {
		if strings.TrimSpace(line) == sentinel {
			n++
		}
	}
	return n
}

// memoryFixAsk starts the last line of a MEMORY.md fix prompt.
const memoryFixAsk = "Fix MEMORY.md. Trebi checks the file again when you finish. Then "

// noteFixAsk starts the prompt that asks a job run for its missing note.
const noteFixAsk = "This run sent a message, changed a record, or saved an artifact. Write a note for it: `trebi note \"<what happened>\" --kind done`. Then "

// IsGateFix tells if a session prompt is a memory, note, or outputs fix that
// the daemon wrote.
func IsGateFix(text string) bool {
	return strings.Contains(text, "\n"+memoryFixAsk) || strings.HasPrefix(text, noteFixAsk) || strings.HasPrefix(text, outputsFixAsk)
}

// completionMark matches the sentinel with its key, the markdown marks around
// it, and one closing "." or "!".
var completionMark = regexp.MustCompile("[`*_~]*" + CompletionPrefix + "[A-Za-z0-9_-]*[`*_~]*[.!]?")

// StripCompletion removes the completion sentinel from assistant text. A line
// that holds nothing else is dropped; in any other line, only the sentinel is cut.
func StripCompletion(text string) string {
	if !strings.Contains(text, CompletionPrefix) {
		return text
	}
	lines := strings.Split(text, "\n")
	kept := lines[:0]
	for _, l := range lines {
		if !strings.Contains(l, CompletionPrefix) {
			kept = append(kept, l)
			continue
		}
		rest := completionMark.ReplaceAllString(l, "")
		if strings.Trim(rest, " \t-*+>\u2022`_~") != "" {
			kept = append(kept, rest)
		}
	}
	return strings.TrimSpace(strings.Join(kept, "\n"))
}

// NoReplyToken is the text an agent writes when a chat message needs no reply.
const NoReplyToken = job.NoReplyToken

// IsNoReply reports whether text holds NoReplyToken anywhere.
func IsNoReply(text string) bool { return strings.Contains(text, NoReplyToken) }

// ChannelText is the text that goes to a chat for one assistant block: ""
// when IsNoReply(text); otherwise StripCompletion(text), minus each line that
// contains FailurePrefix, trimmed.
func ChannelText(text string) string {
	if IsNoReply(text) {
		return ""
	}
	text = StripCompletion(text)
	if !strings.Contains(text, FailurePrefix) {
		return strings.TrimSpace(text)
	}
	var kept []string
	for _, l := range strings.Split(text, "\n") {
		if !strings.Contains(l, FailurePrefix) {
			kept = append(kept, l)
		}
	}
	return strings.TrimSpace(strings.Join(kept, "\n"))
}

// harnessOn reports whether the user turned on the harness in config.
func harnessOn(cfg *config.Config, name string) bool {
	if cfg == nil {
		return true // a broken config fails the launch elsewhere with its own text
	}
	return cfg.HarnessEnabled(name)
}

// runRuntimeName names the runtime a launch will use, for error messages.
func runRuntimeName(s *Service, tool agentcli.Tool, opts LaunchOpts) string {
	if s.wantsCLI(tool, opts) {
		return "cli"
	}
	return "tui"
}

// fixMessage is the text injected into the pane when the memory gate fails.
func fixMessage(issues memoryIssues, runID string) string {
	return issues.fix("print the completion line again: `" + CompletionSentinel(runID) + "`")
}

// failurePromptSentence asks a job run to report a task it cannot do.
func failurePromptSentence(key string) string {
	return fmt.Sprintf("\n\nIf you cannot do this task, stop and do not work around the block. End your last message with this line and the reason in one line: %s: <reason>",
		FailureSentinel(key))
}

// MessageResult tells how SendMessage delivered a message. Delivery is
// steered, prompted, held, resumed, or pane.
type MessageResult = DeliverResult

// SendMessage delivers a person's message and its files to the session of
// runID in its current state: the live turn, the next turn, a resume, or the
// pane. The pane gets the paths of the files in the text.
func (s *Service) SendMessage(ctx context.Context, runID, text string, atts ...uploads.Attachment) (MessageResult, error) {
	return s.sendMessage(ctx, runID, ChatMessage{Text: text, Attachments: atts})
}

func (s *Service) sendMessage(ctx context.Context, runID string, m ChatMessage) (MessageResult, error) {
	// The sentinel is how the agent reports it finished. A caller that sends it
	// ends the run as complete without the work being done. Text is validated
	// before run state, so the message is rejected for the real reason.
	if strings.Contains(m.Text, CompletionPrefix) {
		return MessageResult{}, fmt.Errorf("%w: %s", ErrSentinelInMessage, runID)
	}
	run, err := s.Get(ctx, runID)
	if err != nil {
		return MessageResult{}, err
	}
	if run.Status == StatusRunning && s.cliRunFor(runID) == nil {
		if err := s.sendToPane(ctx, run, m.Attachments.Inline(m.Text)); err != nil {
			return MessageResult{}, err
		}
		detail := map[string]string{"text": s.clip(runID, m.Text, maxMessageEventBytes), "origin": OriginMessage, "delivery": DeliveryPane}
		addFiles(detail, m.Attachments)
		s.AddEvent(ctx, runID, "user", "trebi", detail)
		return MessageResult{Delivery: DeliveryPane, RunID: runID, Turn: run.TurnCount}, nil
	}
	p := s.parkerOf()
	if p == nil {
		if run.Status != StatusRunning {
			return MessageResult{}, fmt.Errorf("%w: %s", ErrNotRunning, runID)
		}
		d, err := s.writeLive(ctx, runID, m, OriginMessage)
		return MessageResult{Delivery: string(d), RunID: runID, Turn: run.TurnCount}, err
	}
	return p.Deliver(ctx, runID, ParkDelivery{Gate: GateMessage, Prompt: m.Text, Attachments: m.Attachments, MessageID: m.ID, At: time.Now().UTC()})
}

// SendLive sends a message only to a running run. It never resumes one.
func (s *Service) SendLive(ctx context.Context, runID, text string) error {
	run, err := s.Get(ctx, runID)
	if err != nil {
		return err
	}
	if run.Status != StatusRunning {
		return fmt.Errorf("%w: %s", ErrNotRunning, runID)
	}
	_, err = s.SendMessage(ctx, runID, text)
	return err
}

func (s *Service) sendToPane(ctx context.Context, r *Run, text string) error {
	if r.Harness == "fake" {
		return nil
	}
	if r.PaneSession == "" {
		return fmt.Errorf("run %s has no pane", r.ID)
	}
	if err := s.panes.Send(ctx, r.PaneSession, text); err != nil {
		return err
	}
	time.Sleep(300 * time.Millisecond)
	return s.panes.Key(ctx, r.PaneSession, "enter")
}

func fakeEnv(run *Run, opts LaunchOpts, dir string) []string {
	env := append(os.Environ(),
		"TREBI_RUN_ID="+run.ID,
		"TREBI_RUN_COMPLETE="+CompletionSentinel(run.sentinelKey()),
		"TREBI_SESSION_ID="+opts.SessionID,
		"TREBI_FAKE_PROMPT="+opts.Prompt,
		"TREBI_RESUME_SESSION_ID="+opts.ResumeSessionID,
		"TREBI_FAKE_ANSWER="+runFiles(run.ID).Path(fakeAnswerFile),
	)
	// A script that cannot write its answer file simply gives no answer.
	_ = os.MkdirAll(home.RunsLogDir(), 0o755)
	if opts.ActorToken != "" {
		env = append(env, "TREBI_RUN_TOKEN="+opts.ActorToken)
	}
	for k, v := range opts.SecretEnv {
		env = append(env, k+"="+v)
	}
	if opts.Memory != nil {
		env = append(env, "TREBI_MEMORY_PATH="+filepath.Join(opts.Memory.Root, opts.Memory.Rel))
	}
	if path := opts.fakeTranscriptPath(dir); path != "" {
		_ = os.MkdirAll(filepath.Dir(path), 0o755)
		env = append(env, "TREBI_TRANSCRIPT_PATH="+path)
	}
	return env
}

// Kill terminates a running run (interrupt + graceful close, or Ctrl+C then
// kill session for TUI runs). Idempotent for terminal runs.
func (s *Service) Kill(ctx context.Context, runID string) error {
	run, err := s.Get(ctx, runID)
	if err != nil {
		return err
	}
	if run.Status != StatusRunning {
		// already terminal — success (idempotent)
		return nil
	}
	if cr := s.cliRunFor(runID); cr != nil {
		s.markSeen(ctx, runID, cr.unread.Take())
	}
	usage := s.teardownRuntime(ctx, run)
	return s.Terminate(ctx, runID, StatusExited, EndKill, usage)
}

// MaxResumeAttempts caps the reopens with reason resume of one run. A
// follow-up or a request answer does not count toward it.
const MaxResumeAttempts = 5

// ResumeOpts selects why a session continues and with which prompt.
type ResumeOpts struct {
	Reason      RunReason
	Prompt      string
	Attachments uploads.Attachments
	// QueueID is the queue row that the new turn serves.
	QueueID string
	// The chain frame of the new turn: a reply continues the caller frame.
	TraceID string
	HopID   string
	Path    []string
}

// Resume reopens fromID as its next turn: the harness continues the same
// session. base holds the launch options rebuilt from the job file (model,
// env, memory, kit); Resume sets the session and the working directory from
// the run row.
func (s *Service) Resume(ctx context.Context, fromID string, base LaunchOpts, o ResumeOpts) (*Run, error) {
	prev, err := s.Get(ctx, fromID)
	if err != nil {
		return nil, err
	}
	if prev.SessionID == "" {
		return nil, fmt.Errorf("run %s: %w", fromID, ErrNoSession)
	}
	// A plain resume of a run that finished its job has nothing to continue.
	// A message or a request answer continues the session with new input.
	if prev.Status == StatusComplete && (prev.EndReason == EndResult || prev.EndReason == EndSentinel) &&
		o.Reason != ReasonMessage && o.Reason != ReasonRequest {
		return nil, fmt.Errorf("run %s finished successfully; replay it for a fresh run", fromID)
	}
	if o.Reason == "" {
		o.Reason = ReasonResume
	}
	attempts := prev.ResumeAttempts
	if o.Reason == ReasonResume {
		if prev.ResumeAttempts >= MaxResumeAttempts {
			s.emitResumeExhausted(ctx, prev)
			return nil, fmt.Errorf("run %s reached the resume cap (%d attempts)", fromID, MaxResumeAttempts)
		}
		attempts++
	}
	if o.Prompt == "" {
		o.Prompt = "Continue from where you left off."
	}
	opts := base
	opts.WorkspaceID, opts.JobID, opts.JobName, opts.Kind = prev.Workspace, prev.JobID, prev.JobName, prev.Kind
	opts.Reason = o.Reason
	opts.Harness = prev.Harness
	opts.Runtime = prev.Runtime
	opts.ReopenRunID = fromID
	opts.QueueID = o.QueueID
	opts.TraceID, opts.HopID, opts.ChainPath = cmp.Or(o.TraceID, opts.TraceID), o.HopID, o.Path
	opts.ResumeAttempts = attempts
	opts.ResumeSessionID = prev.harnessSessionID()
	opts.SessionID = ""
	opts.WorkingDir = prev.WorkingDir
	opts.ConversationKey, opts.ConversationID = prev.ConversationKey, prev.ConversationID
	opts.Prompt = o.Prompt
	opts.PromptPreview = o.Prompt
	opts.Attachments = o.Attachments
	opts.BypassOverlap = true
	opts.Wake = nil
	// A resume carries a message that already has its related-now lines, or
	// an answer that gets none.
	opts.Hot = nil
	if opts.MaxDurationMS == 0 && opts.IdleTimeoutMS == 0 && opts.KeepAliveMS == 0 {
		opts.MaxDurationMS, opts.IdleTimeoutMS, opts.KeepAliveMS = prev.Session.MaxDurationMS, prev.Session.IdleTimeoutMS, prev.Session.KeepAliveMS
	}
	if len(opts.JobConnectors) == 0 {
		// Resolve the names again: the run gets the current definitions
		// and fresh secrets.
		opts.JobConnectors = s.RunConnectors(ctx, fromID)
		opts.JobSend = s.RunSendModes(ctx, fromID)
	}
	run, _, err := s.CreateAndLaunch(ctx, opts)
	if err != nil {
		if errors.Is(err, agentwire.ErrResumeUnsupported) || errors.Is(err, agentcli.ErrResumeUnsupported) {
			return run, fmt.Errorf("%w: %w", ErrResumeUnsupported, err)
		}
		return run, err
	}
	return run, nil
}

// RunConnectors reads the connection ids a run launched with. A resume
// resolves the ids, so a slug change does not break it.
func (s *Service) RunConnectors(ctx context.Context, runID string) []string {
	var raw sql.NullString
	if err := s.st.DB().QueryRowContext(ctx, `SELECT connectors_json FROM runs WHERE id = ?`, runID).Scan(&raw); err != nil || !raw.Valid {
		return nil
	}
	var names []string
	_ = json.Unmarshal([]byte(raw.String), &names) // a bad row resumes without actions
	return names
}

// RunSendModes reads the send modes of a run, by connection id.
func (s *Service) RunSendModes(ctx context.Context, runID string) map[string]job.SendMode {
	var raw sql.NullString
	if err := s.st.DB().QueryRowContext(ctx, `SELECT send_json FROM runs WHERE id = ?`, runID).Scan(&raw); err != nil || !raw.Valid {
		return nil
	}
	var modes map[string]job.SendMode
	_ = json.Unmarshal([]byte(raw.String), &modes) // a bad row has no modes
	return modes
}

// commandUnavailable reports a bare command whose binary is not on PATH.
// joinExtra appends extra text to a base body (AppendExtraPrompt semantics;
// request is a leaf this package must not import).
func joinExtra(base, extra string) string {
	extra = strings.TrimSpace(extra)
	if extra == "" {
		return base
	}
	base = strings.TrimRight(base, "\n")
	if base == "" {
		return extra
	}
	return base + "\n" + extra
}

func commandUnavailable(command string) bool {
	resolved := resolveCommand(command)
	bin := strings.Fields(resolved)[0]
	if strings.Contains(bin, "/") {
		return false
	}
	_, err := exec.LookPath(bin)
	return err != nil
}

// detectTool detects the harness tool, stamps opts.Harness, and installs
// hooks. A variant keeps its name and gets the tool with its home.
func detectTool(command string, opts *LaunchOpts) agentcli.Tool {
	tool := agentcli.Detect(command)
	if v, ok := agentcli.ByName(opts.Harness); ok && opts.Command == "" && opts.Harness != "" &&
		opts.Harness != tool.Name() && v.Name() == tool.Name() {
		tool = v
	} else {
		opts.Harness = tool.Name()
	}
	if opts.Harness == "" || opts.Harness == "unknown" {
		opts.Harness = command
	}
	// Install lifecycle hooks into harness home (best-effort).
	if life := tool.Lifecycle(); life != nil {
		_ = life.Install(config.BaseDir(), config.BinDir())
	}
	return tool
}

// preparePlan builds the launch or resume plan and stamps session identity.
func preparePlan(tool agentcli.Tool, command string, opts *LaunchOpts) (agentcli.LaunchPlan, error) {
	if opts.ResumeSessionID != "" {
		plan, err := tool.PrepareResume(command, opts.ResumeSessionID)
		if err != nil {
			return plan, fmt.Errorf("resume: %w", err)
		}
		opts.applyResumePlan(&plan)
		return plan, nil
	}
	plan := tool.PrepareLaunch(command)
	plan.Command = agentcli.ApplyModelEffort(plan.Command, tool.Name(), opts.Model, opts.Effort)
	if plan.SessionID != "" {
		opts.SessionID = plan.SessionID
	}
	return plan, nil
}

// injectMCPPlan hands the MCP actions to a pane tool, for a launch and for a
// resume. The CLI runtime never calls it: agent-wire takes the servers from
// StartRequest.MCPServers. A tool without the injector cannot reach this
// point: resolveActions already refused the launch.
func injectMCPPlan(tool agentcli.Tool, plan *agentcli.LaunchPlan, opts *LaunchOpts, own ...agentwire.MCPServer) error {
	servers := mcpServers(opts.Actions, opts.Tools, own...)
	if len(servers) == 0 {
		return nil
	}
	inj, ok := tool.(agentcli.MCPInjector)
	if !ok {
		return fmt.Errorf("%w: %s cannot take an injected MCP server", ErrActionsUnsupported, tool.Name())
	}
	// The injector sees the job env, so it can merge into a value there
	// (OPENCODE_CONFIG_CONTENT) or refuse a conflict (codex).
	for k, v := range opts.SecretEnv {
		if _, ok := plan.Env[k]; ok {
			continue
		}
		if plan.Env == nil {
			plan.Env = map[string]string{}
		}
		plan.Env[k] = v
	}
	// The private files carry the run id, so the id exists before Create.
	if opts.ID == "" {
		opts.ID = ulid.Make().String()
	}
	if err := inj.InjectMCP(plan, servers, runFiles(opts.ID)); err != nil {
		return fmt.Errorf("%w: %s", ErrActionsInvalid, err)
	}
	return nil
}

// runFiles names the private files of one run. They sit next to the run
// log, never in the job directory.
func runFiles(runID string) agentcli.RunFiles {
	return agentcli.RunFiles{Dir: home.RunsLogDir(), RunID: runID}
}

// RemoveStaleRunFiles removes the private files of runs that are terminal
// or unknown. The daemon calls it at start, after a crash could leave them.
func (s *Service) RemoveStaleRunFiles(ctx context.Context) (int, error) {
	entries, err := os.ReadDir(home.RunsLogDir())
	if err != nil {
		if os.IsNotExist(err) {
			return 0, nil
		}
		return 0, err
	}
	removed := 0
	for _, e := range entries {
		id, _, ok := strings.Cut(e.Name(), "-")
		if !ok || e.IsDir() || len(id) != ulid.EncodedSize {
			continue
		}
		var status string
		err := s.st.DB().QueryRowContext(ctx, `SELECT status FROM runs WHERE id=?`, id).Scan(&status)
		if err != nil && !errors.Is(err, sql.ErrNoRows) {
			return removed, err
		}
		if err == nil && !Status(status).IsTerminal() {
			continue
		}
		if err := os.Remove(filepath.Join(home.RunsLogDir(), e.Name())); err != nil && !os.IsNotExist(err) {
			return removed, err
		}
		removed++
	}
	return removed, nil
}

// sessionTitle labels the pane with the job name and time.
func sessionTitle(jobName string) string {
	title := jobName
	if title == "" {
		title = "trebi"
	}
	return title + " - " + time.Now().Format("01-02 15:04")
}

// paneEnvFile writes launch secrets to a 0600 file and returns one source
// line. The line removes the file after sourcing, so values do not remain in
// shell history or pane scrollback.
func paneEnvFile(runDir, runID, token, harnessName, toolName string, actEnv, optEnv, planEnv map[string]string) (string, string, error) {
	if runDir == "" {
		runDir = "."
	}
	if err := os.MkdirAll(runDir, 0o700); err != nil {
		return "", "", err
	}
	path := filepath.Join(runDir, ".trebi-env-"+runID+".sh")
	f, err := os.OpenFile(path, os.O_CREATE|os.O_EXCL|os.O_WRONLY, 0o600)
	if err != nil {
		return "", "", err
	}
	defer f.Close()
	// Order: harness secret env, action env, opts.Env, plan.Env, then the run
	// identity, which always wins.
	env := map[string]string{}
	if secretEnv, err := harness.LoadSecretEnv(cmp.Or(harnessName, toolName)); err == nil {
		for k, v := range secretEnv {
			env[k] = v
		}
	}
	for k, v := range actEnv {
		env[k] = v
	}
	for k, v := range optEnv {
		env[k] = v
	}
	for k, v := range planEnv {
		env[k] = v
	}
	env["TREBI_RUN_ID"] = runID
	env["TREBI_RUN_TOKEN"] = token
	env["TREBI_HOOK_TOOL"] = toolName
	binCurrent := filepath.Join(config.BinDir(), toolName, "current")
	if st, err := os.Stat(binCurrent); err == nil && st.IsDir() {
		env["PATH"] = binCurrent + ":" + basePath(actEnv, optEnv)
	}
	var b strings.Builder
	for _, k := range slices.Sorted(maps.Keys(env)) {
		fmt.Fprintf(&b, "export %s=%s\n", k, shellQuote(env[k]))
	}
	if _, err := f.WriteString(b.String()); err != nil {
		_ = os.Remove(path)
		return "", "", err
	}
	return " . " + shellQuote(path) + " && rm -f " + shellQuote(path), path, nil
}

func (s *Service) sendPrompt(ctx context.Context, session, prompt, harness string) error {
	if err := s.panes.Send(ctx, session, prompt); err != nil {
		return err
	}
	time.Sleep(500 * time.Millisecond)
	if err := s.panes.Key(ctx, session, "enter"); err != nil {
		return err
	}
	// cursor/grok often need a second Enter
	switch harness {
	case "cursor", "grok":
		time.Sleep(time.Second)
		_ = s.panes.Key(ctx, session, "enter")
	}
	return nil
}

func shellQuote(s string) string {
	return "'" + strings.ReplaceAll(s, "'", `'"'"'`) + "'"
}

func removeRunEnvFile(run *Run) {
	if run == nil || run.WorkingDir == "" || run.ID == "" {
		return
	}
	_ = os.Remove(filepath.Join(run.WorkingDir, ".trebi-env-"+run.ID+".sh"))
}

// harnessCommand is the command of a launch: the command, else the harness.
// A variant runs the program of its base.
func (o LaunchOpts) harnessCommand() string {
	if o.Command != "" || o.Harness == "" {
		return o.Command
	}
	if cfg := o.config(); cfg != nil {
		return cfg.HarnessBase(o.Harness)
	}
	return o.Harness
}

// harnessEnvUnder puts the env of the harness in config.yaml under env. A job
// env already has it; a run with no job gets it here. Values stay as written.
func harnessEnvUnder(cfg *config.Config, name string, env map[string]string) map[string]string {
	if cfg == nil {
		return env
	}
	base := cfg.HarnessEnv(name)
	if len(base) == 0 {
		return env
	}
	out := maps.Clone(base)
	maps.Copy(out, env)
	return out
}

func resolveCommand(command string) string {
	fields := strings.Fields(command)
	if len(fields) == 0 {
		return command
	}
	bin := fields[0]
	if strings.Contains(bin, "/") {
		return command
	}
	// Prefer TREBI_HOME/bin/<tool>/current/<tool>
	current := filepath.Join(config.BinDir(), bin, "current", bin)
	if st, err := os.Stat(current); err == nil && !st.IsDir() {
		fields[0] = current
		return strings.Join(fields, " ")
	}
	// Also try current as file symlink to binary
	link := filepath.Join(config.BinDir(), bin, "current")
	if st, err := os.Stat(link); err == nil && !st.IsDir() {
		fields[0] = link
		return strings.Join(fields, " ")
	}
	return command
}

func flattenForDetect(screen string) string {
	var b strings.Builder
	b.Grow(len(screen))
	prevSpace := false
	for _, r := range screen {
		if isDetectRune(r) {
			b.WriteRune(r)
			prevSpace = false
			continue
		}
		if !prevSpace {
			b.WriteByte(' ')
			prevSpace = true
		}
	}
	return b.String()
}

// isDetectRune keeps characters relevant to sentinel detection.
func isDetectRune(r rune) bool {
	if (r >= 'a' && r <= 'z') || (r >= 'A' && r <= 'Z') || (r >= '0' && r <= '9') {
		return true
	}
	return strings.ContainsRune("_:,.!?-/", r)
}

func (s *Service) emitAuthProbeFailed(ctx context.Context, name, runID, source string) {
	_, _ = harness.New(s.st, nil, harness.Options{}).Stamp(ctx, harness.AuthStatus{
		Tool: name, Status: harness.AuthMissing, Hint: "trebi harness auth login " + name,
	}, source)
	if _, err := s.st.Append(ctx, store.BusEvent{
		Topic: "auth.probe.failed", Entity: "harness", EntityID: name, Action: "updated",
		Attrs: map[string]string{"harness": name, "run_id": runID, "source": source},
	}); err != nil {
		s.log.Warn("auth.probe.failed", "error", err)
	}
}

func (s *Service) stampHarnessAuthOK(ctx context.Context, name string) {
	if name == "" || name == "unknown" || name == "fake" {
		return
	}
	_, _ = harness.New(s.st, nil, harness.Options{}).Stamp(ctx, harness.AuthStatus{Tool: name, Status: harness.AuthOK}, harness.SourceLaunch)
}

// LimitHook hears about a run that a usage limit stopped partway.
type LimitHook interface {
	RunLimited(ctx context.Context, run *Run)
}

// SetLimitHook wires the hook. Nil disables it.
func (s *Service) SetLimitHook(h LimitHook) { s.limitHook = h }

// limitStopped tells the hook about a run that a limit stopped. Call it
// after the run ends. The hook runs on its own goroutine.
func (s *Service) limitStopped(runID string) {
	h := s.limitHook
	if h == nil || runID == "" {
		return
	}
	go func() {
		ctx := context.Background()
		run, err := s.Get(ctx, runID)
		if err != nil {
			s.log.Warn("limit hook", "run_id", runID, "error", err)
			return
		}
		h.RunLimited(ctx, run)
	}()
}

func (s *Service) emitLimitExceeded(ctx context.Context, harness, runID string) {
	s.stampHarnessLimit(ctx, harness, true)
	if _, err := s.st.Append(ctx, store.BusEvent{
		Topic: "harness.limit_exceeded", Entity: "harness", EntityID: harness, Action: "updated",
		Attrs: map[string]string{"harness": harness, "run_id": runID},
	}); err != nil {
		s.log.Warn("harness.limit_exceeded", "error", err)
	}
}

// ClearLimit clears the limit flag of a harness when it is set. The queue
// then releases the rows that the limit blocked.
func (s *Service) ClearLimit(ctx context.Context, harness string) error {
	var hit sql.NullInt64
	err := s.st.DB().QueryRowContext(ctx, `SELECT limit_exceeded FROM harness_state WHERE name=?`, harness).Scan(&hit)
	if errors.Is(err, sql.ErrNoRows) || (err == nil && hit.Int64 != 1) {
		return nil
	}
	if err != nil {
		return err
	}
	s.emitLimitCleared(ctx, harness)
	return nil
}

func (s *Service) emitLimitCleared(ctx context.Context, harness string) {
	s.stampHarnessLimit(ctx, harness, false)
	if _, err := s.st.Append(ctx, store.BusEvent{
		Topic: "harness.limit_cleared", Entity: "harness", EntityID: harness, Action: "updated",
		Attrs: map[string]string{"harness": harness},
	}); err != nil {
		s.log.Warn("harness.limit_cleared", "error", err)
	}
}

func (s *Service) emitResumeExhausted(ctx context.Context, run *Run) {
	if _, err := s.st.Append(ctx, store.BusEvent{
		Topic: "run.resume_exhausted", Entity: "run", EntityID: run.ID, Action: "updated",
		Attrs: map[string]string{
			"run_id": run.ID, "session_id": run.SessionID,
			"workspace": run.Workspace, "job_id": run.JobID, "job_name": run.JobName,
		},
	}); err != nil {
		s.log.Warn("run.resume_exhausted", "error", err)
	}
}

// requestMemoryFix records one completion-gate retry: a run event for the
// transcript/timeline plus an ops record so the run's Log tab shows the gate.
func (s *Service) requestMemoryFix(ctx context.Context, runID, source string, attempt int, issues memoryIssues) {
	joined := strings.Join(issues.lines(), "\n")
	s.AddEvent(ctx, runID, "memory.fix_requested", source, map[string]string{
		"issues": joined, "attempt": strconv.Itoa(attempt),
	})
	s.log.Warn("memory.fix_requested", "id", runID, "attempt", attempt, "issues", joined)
}

// recordMemoryInvalid logs the failed gate: one run event and one ops record.
// Only a damaged file gets the bus event for the alerts consumer. A
// run that only wrote no note counts as valid for the alert.
func (s *Service) recordMemoryInvalid(ctx context.Context, run *Run, issues memoryIssues, source string) {
	joined := strings.Join(issues.lines(), "\n")
	s.AddEvent(ctx, run.ID, "memory.invalid", source, map[string]string{"issues": joined})
	s.log.Warn("memory.invalid", "id", run.ID, "source", source, "issues", joined)
	if !issues.broken() {
		s.recordMemoryValid(ctx, run)
		return
	}
	attrs := run.memoryAttrs()
	attrs["detail"] = issues.detail()
	if _, err := s.st.Append(ctx, store.BusEvent{
		Topic: "memory.invalid", Entity: "run", EntityID: run.ID, Action: "updated",
		Attrs: attrs,
	}); err != nil {
		s.log.Warn("memory.invalid append", "run", run.ID, "error", err)
	}
}

// recordMemoryValid tells the alerts consumer that the memory of the run
// owner is sound again, so it can close an open memory_invalid item.
func (s *Service) recordMemoryValid(ctx context.Context, run *Run) {
	if _, err := s.st.Append(ctx, store.BusEvent{
		Topic: "memory.valid", Entity: "run", EntityID: run.ID, Action: "updated",
		Attrs: run.memoryAttrs(),
	}); err != nil {
		s.log.Warn("memory.valid append", "run", run.ID, "error", err)
	}
}

// memoryAttrs names the memory owner on a memory bus event.
func (r *Run) memoryAttrs() map[string]string {
	return map[string]string{
		"run_id": r.ID, "kind": r.Kind,
		"workspace": r.Workspace, "job_id": r.JobID, "job_name": r.JobName,
	}
}

func (s *Service) stampHarnessLimit(ctx context.Context, name string, exceeded bool) {
	if name == "" {
		return
	}
	now := time.Now().UTC().Format(time.RFC3339Nano)
	flag := 0
	if exceeded {
		flag = 1
	}
	_, _ = s.st.DB().ExecContext(ctx, `INSERT INTO harness_state (name, limit_exceeded, updated_at)
		VALUES (?,?,?) ON CONFLICT(name) DO UPDATE SET limit_exceeded=excluded.limit_exceeded, updated_at=excluded.updated_at`,
		name, flag, now)
}

// applyIfRunning enforces session.if_running against live runs of the same job
// (or, for assistant, the same conversation).
// It returns the outcome ("" when no live run, else skip|coalesce|replace)
// and, for skip/coalesce, the run row the caller must return instead of a launch.
func (s *Service) applyIfRunning(ctx context.Context, opts *LaunchOpts) (string, *Run, error) {
	// Overlap is per conversation (plan E.3): an empty key matches only runs
	// with an empty key, so one busy chat does not block another. A test of
	// a step is no live run of its job: a launch does not wait for it. A run
	// that waits for a person with while_waiting: release does not count.
	live, err := s.List(ctx, ListOpts{
		Workspace:            opts.WorkspaceID,
		Job:                  opts.JobID,
		Status:               string(StatusRunning),
		ConversationKey:      opts.ConversationKey,
		ConversationKeyExact: true,
		Roles:                []string{""},
		Holding:              true,
		Limit:                20,
	})
	if err != nil {
		return "", nil, err
	}
	if len(live) == 0 {
		return "", nil, nil
	}
	if opts.Conversation {
		// A pane with a dialog takes its answer from the message.
		asks := live[0].PaneSession != "" && s.SessionState(live[0].ID) == SessionWaiting
		if live[0].Power != opts.Power && !asks {
			return "", nil, s.handOver(ctx, opts, live[0])
		}
		if err := s.overlapCoalesce(ctx, opts, live[0]); err != nil {
			return "", nil, err
		}
		return OverlapCoalesce, live[0], nil
	}
	switch policy := resolveIfRunning(opts.cfg, opts.IfRunning); policy {
	case IfRunningQueue:
		return "", nil, ErrRunActive
	case IfRunningSkip:
		row, err := s.overlapSkip(ctx, opts, live[0])
		if err != nil {
			return "", nil, err
		}
		return IfRunningSkip, row, nil
	case IfRunningReplace:
		s.overlapReplace(ctx, live)
		return IfRunningReplace, nil, nil
	default:
		return "", nil, fmt.Errorf("unknown if_running policy %q", policy)
	}
}

// handOver ends the idle live run of a conversation, so that opts can continue
// its session with another model. It returns after the old process ended: two
// processes must not write one session. ErrRunActive means that the run is not
// free, and the caller tries again later.
func (s *Service) handOver(ctx context.Context, opts *LaunchOpts, live *Run) error {
	if s.IsLaunching(live.ID) || s.SessionState(live.ID) != SessionIdle || s.mustPark(ctx, live.ID) {
		return ErrRunActive
	}
	cr := s.cliRunFor(live.ID)
	switch {
	case cr != nil:
		if !cr.claimIdle() {
			return ErrRunActive
		}
	case live.PaneSession == "":
		return ErrRunActive
	default:
		// The session state is as old as the last sweep, so read the screen.
		if screen, err := s.panes.Screen(ctx, live.PaneSession); err != nil || !live.screenIdle(screen) {
			return ErrRunActive
		}
	}
	ctx = context.WithoutCancel(ctx)
	// The reaper must not read the end of the process as a lost session.
	s.markLaunching(live.ID, true)
	defer s.markLaunching(live.ID, false)
	usage := s.teardownRuntime(ctx, live)
	if cr != nil && !cr.waitEnd(handOverWait) {
		s.log.Warn("hand over: the session did not stop", "run_id", live.ID)
		return ErrRunActive
	}
	if err := s.TerminateTurn(ctx, live.ID, live.TurnCount, StatusComplete, EndKeepAlive, usage); err != nil {
		return err
	}
	// An item for the run can arrive at the same time. Then the run is parked
	// or has a new turn, and the message waits for it.
	if run, err := s.Get(ctx, live.ID); err != nil || run.Status != StatusComplete {
		return cmp.Or(err, ErrRunActive)
	}
	opts.handedOver = true
	return nil
}

// handOverWait bounds the wait for the end of an idle session.
const handOverWait = 30 * time.Second

// resolveIfRunning returns v, else defaults.session.if_running, else queue.
func resolveIfRunning(cfg *config.Config, v string) string {
	if v != "" {
		return v
	}
	if cfg != nil && cfg.Defaults.Session.IfRunning != "" {
		return cfg.Defaults.Session.IfRunning
	}
	return IfRunningQueue
}

// defaultMaxDurationMS returns defaults.session.max_duration, else 24h.
func defaultMaxDurationMS(cfg *config.Config) int64 {
	if cfg == nil {
		return config.SessionDefaults{}.MaxDurationMS()
	}
	return cfg.Defaults.Session.MaxDurationMS()
}

// overlapSkip records a terminal skipped row instead of a launch.
func (s *Service) overlapSkip(ctx context.Context, opts *LaunchOpts, existing *Run) (*Run, error) {
	skipped, err := s.Create(ctx, CreateOpts{
		WorkspaceID:   opts.WorkspaceID,
		JobID:         opts.JobID,
		JobName:       opts.JobName,
		Kind:          opts.Kind,
		Reason:        opts.Reason,
		Harness:       opts.Harness,
		PromptPreview: opts.PromptPreview,
		TraceID:       opts.TraceID,
		QueueID:       opts.QueueID,
	})
	if err != nil {
		return nil, err
	}
	// The event comes first, so the run.updated frame finds the blocking run.
	s.AddEvent(ctx, skipped.ID, "skip", "runner", map[string]string{
		"because": existing.ID, "policy": IfRunningSkip,
	})
	if err := s.Terminate(ctx, skipped.ID, StatusSkipped, EndSkip, nil); err != nil {
		s.log.Warn("overlap skip terminate", "run", skipped.ID, "error", err)
		return nil, err
	}
	return s.Get(ctx, skipped.ID)
}

// overlapReplace kills every live run so a new launch can start.
func (s *Service) overlapReplace(ctx context.Context, live []*Run) {
	for _, r := range live {
		usage := s.teardownRuntime(ctx, r)
		_ = s.Terminate(ctx, r.ID, StatusExited, EndReplace, usage)
		s.AddEvent(ctx, r.ID, "replace", "runner", map[string]string{"by": "new-launch"})
	}
}

// overlapCoalesce types the new prompt into the live run's pane. A session
// that ends now does not take it: ErrRunActive then keeps the message.
func (s *Service) overlapCoalesce(ctx context.Context, opts *LaunchOpts, existing *Run) error {
	text := opts.CoalesceText
	if text == "" {
		text = opts.Prompt
	}
	if text == "" {
		text = opts.PromptPreview
	}
	if text == "" {
		text = "(coalesced event)"
	}
	send := text
	var related *Related
	if opts.Hot != nil {
		r := s.related(ctx, relatedReq{
			WorkspaceID: opts.WorkspaceID, OwnerID: opts.JobID, Kind: opts.Kind,
			ConversationID: cmp.Or(opts.ConversationID, existing.ConversationID), RunID: existing.ID,
			ViewerID: cmp.Or(opts.ViewerID, existing.ViewerID), In: *opts.Hot, Inject: true,
		})
		send, related = r.inject(text), &r
	}
	if cr := s.cliRunFor(existing.ID); cr != nil {
		if _, err := s.promptCLI(ctx, existing.ID, cr, "coalesce", ChatMessage{Text: send}, OriginCoalesce); errors.Is(err, ErrNotRunning) {
			return ErrRunActive
		} else if err != nil {
			s.log.Warn("coalesce prompt", "run", existing.ID, "error", err)
		}
	} else if existing.PaneSession != "" {
		_ = s.panes.Send(ctx, existing.PaneSession, send)
		_ = s.panes.Key(ctx, existing.PaneSession, "enter")
	}
	if related != nil {
		s.recordRelated(ctx, existing.ID, *related, "coalesce")
	}
	s.AddEvent(ctx, existing.ID, "coalesce", "runner", map[string]string{
		"prompt_preview": trunc(text, 200),
	})
	if _, err := s.st.Append(ctx, store.BusEvent{
		Topic: "run.updated", Entity: "run", EntityID: existing.ID, Action: "updated",
		Attrs: map[string]any{"coalesced": true},
	}); err != nil {
		s.log.Warn("coalesce bus append", "run", existing.ID, "error", err)
	}
	return nil
}

// kitPromptHint is v1's portable skills inheritance hint. Connector actions
// reach a run by injection, not by a prompt line (Part F.4).
func kitPromptHint(kit *job.KitYAML) string {
	if kit == nil || len(kit.Skills) == 0 {
		return ""
	}
	return "Preferred skills: " + strings.Join(kit.Skills, ", ")
}

// combinedSkillHint lists the preferred skills of the job and the kit. A
// non-nil used keeps only the names that the run gets.
func combinedSkillHint(kit *job.KitYAML, jobSkills []string, used map[string]bool) string {
	if kit == nil {
		kit = &job.KitYAML{}
	}
	seen := map[string]bool{}
	skills := make([]string, 0, len(jobSkills)+len(kit.Skills))
	for _, source := range [][]string{jobSkills, kit.Skills} {
		for _, skill := range source {
			key := strings.ToLower(skill)
			if seen[key] || (used != nil && !used[key]) {
				continue
			}
			seen[key] = true
			skills = append(skills, skill)
		}
	}
	return kitPromptHint(&job.KitYAML{Skills: skills})
}

// questionLine is one line of the Your questions block.
func questionLine(q questions.Question) string {
	day := func(t time.Time) string { return t.Local().Format("Jan 2") }
	label := strconv.Quote(q.Label())
	switch q.Status {
	case questions.StatusAnswered:
		by := ""
		if q.AnsweredBy != "" {
			by = " by " + q.AnsweredBy
		}
		return fmt.Sprintf("%s answered%s (%s): %s → %s", q.ID, by, day(*q.ClosedAt), label, oneLineText(q.Answer))
	case questions.StatusClosed:
		reason := ""
		if q.CloseReason != "" {
			reason = ": " + oneLineText(q.CloseReason)
		}
		return fmt.Sprintf("%s closed (%s): %s%s", q.ID, day(*q.ClosedAt), label, reason)
	}
	line := fmt.Sprintf("%s open, asked %s", q.ID, day(q.AskedAt))
	if q.To != "" {
		line += ", waits for " + q.To
	}
	line += ": " + label
	if q.RepliedAt != nil {
		line += " (a reply quotes it)"
	}
	return line
}

func oneLineText(s string) string { return strings.Join(strings.Fields(s), " ") }
