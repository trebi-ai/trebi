package runs

import (
	"cmp"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"maps"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"sync"
	"time"

	agentvisor "github.com/trebi-ai/agent-visor"
	"github.com/trebi-ai/trebi/internal/dispatch"
	"github.com/trebi-ai/trebi/internal/folderenv"
	"github.com/trebi-ai/trebi/internal/home"
	"github.com/trebi-ai/trebi/internal/job"
	"github.com/trebi-ai/trebi/internal/secrets"
	"github.com/trebi-ai/trebi/internal/stepexec"
	"github.com/trebi-ai/trebi/internal/store"
	"github.com/trebi-ai/trebi/internal/visor"
)

// RuntimeSteps is the runtime of a run that holds steps in place of a prompt.
const RuntimeSteps = job.RuntimeSteps

// Roles of a child run (D1). An empty role is a normal run.
const (
	RoleStep = "step"
	RoleTest = "test"
)

// StepStatus is the stored status of a try of a step (D2).
type StepStatus string

// Stored step statuses.
const (
	StepRunning StepStatus = "running"
	StepOK      StepStatus = "ok"
	StepFailed  StepStatus = "failed"
	StepSkipped StepStatus = "skipped"
	StepCopied  StepStatus = "copied"
)

// StepEnd is the reason a try of a step ended.
type StepEnd string

// Step end reasons.
const (
	StepEndExit    StepEnd = "exit"     // the process ended; see ExitCode
	StepEndTimeout StepEnd = "timeout"  // the step timeout
	StepEndOutput  StepEnd = "output"   // the printed outputs are not valid; no retry
	StepEndMatch   StepEnd = "match"    // the match or extract JS failed
	StepEndSpawn   StepEnd = "spawn"    // the session or the process did not start
	StepEndLost    StepEnd = "lost"     // a restart lost the try
	StepEndKill    StepEnd = "kill"     // a person or the run limit stopped it
	StepEndNoMatch StepEnd = "no_match" // a check step gave false
	StepEndIf      StepEnd = "if"       // if: was false
	StepEndBypass  StepEnd = "bypass"   // a check that a launch with SkipChecks passed
	StepEndChild   StepEnd = "child"    // the child run failed
	StepEndAccess  StepEnd = "access"   // Trebi refused a connection that the job does not have; no retry
	StepEndLogin   StepEnd = "login"    // a site or a service needs a login of a person; no retry
	StepEndItems   StepEnd = "items"    // an item of the loop failed

	StepEndAnswered StepEnd = "answered"  // a person answered the question
	StepEndRejected StepEnd = "rejected"  // a person answered Reject
	StepEndNoAnswer StepEnd = "no_answer" // the question expired, or a person dismissed it
	StepEndNoItems  StepEnd = "no_items"  // the list was empty, so Trebi asked nothing
)

// MatchResult is the result of the match of a check step or of a when: gate.
type MatchResult struct {
	Matched bool              `json:"matched"`
	Exit    int               `json:"exit"`
	Stdout  string            `json:"stdout,omitempty"` // first 4 KiB, redacted
	Stderr  string            `json:"stderr,omitempty"` // first 4 KiB, redacted
	Vars    map[string]string `json:"vars,omitempty"`
	Error   string            `json:"error,omitempty"`
	Command string            `json:"command,omitempty"` // the rendered command, redacted
}

// ItemData is what the rows of a loop hold. The row of an item has its name
// and its value; the row of the loop has the full length of the list.
type ItemData struct {
	Label string `json:"label,omitempty"`
	Value any    `json:"value,omitempty"`
	Total int    `json:"total,omitempty"`
}

// RunStep is one try of one step of a run. A loop has one row, each of its
// items has one, and each step of an item has its own, with ids such as
// cause@3.
type RunStep struct {
	RunID        string         `json:"run_id"`
	StepID       string         `json:"step_id"`
	Item         int            `json:"item,omitempty"` // the item of the step id, from 1
	ItemData     *ItemData      `json:"item_data,omitempty"`
	Try          int            `json:"try"`   // 1..n; 0 for a copied row
	Index        int            `json:"index"` // position in the plan, from 0
	Type         job.StepType   `json:"type"`
	Status       StepStatus     `json:"status"`
	EndReason    StepEnd        `json:"end_reason,omitempty"`
	ExitCode     *int           `json:"exit_code,omitempty"`
	StartedAt    time.Time      `json:"started_at"`
	EndedAt      *time.Time     `json:"ended_at,omitempty"`
	DurationMS   int64          `json:"duration_ms"`
	Outputs      map[string]any `json:"outputs,omitempty"`
	Error        string         `json:"error,omitempty"` // plain words (D6)
	LogBytes     int64          `json:"log_bytes"`       // the log (stderr) file
	LogTruncated bool           `json:"log_truncated,omitempty"`
	OutBytes     int64          `json:"out_bytes"` // the printed output (stdout) file (D11)
	OutTruncated bool           `json:"out_truncated,omitempty"`
	RetryAt      *time.Time     `json:"retry_at,omitempty"` // set on a failed try that gets another try
	ChildRunID   string         `json:"child_run_id,omitempty"`
	ChildQueueID string         `json:"child_queue_id,omitempty"` // the queue row of a Job step, until its run starts
	CopiedFrom   string         `json:"copied_from,omitempty"`
	Match        *MatchResult   `json:"match,omitempty"`
	Refused      *AccessEntry   `json:"refused,omitempty"`    // the connection that Trebi refused the try
	RequestID    string         `json:"request_id,omitempty"` // the request that asks a person
	Waiting      bool           `json:"waiting,omitempty"`    // the step waits for the answer
	HeldID       string         `json:"held_id,omitempty"`    // the inbox item of a message that waits for a person

	// session is the visor session of the try. It stays in the package.
	session string
	// final says that the failed try gets no other try.
	final bool
}

// PlannedStep is one step of the plan as the UI lists it. It holds names,
// never values (D9).
type PlannedStep struct {
	ID      string       `json:"id"`
	Name    string       `json:"name,omitempty"`
	Type    job.StepType `json:"type"`
	Index   int          `json:"index"`
	If      string       `json:"if,omitempty"`
	OnFail  job.OnFail   `json:"on_fail,omitempty"`
	Tries   int          `json:"tries"`            // the max tries at launch
	Inputs  []string     `json:"inputs,omitempty"` // input names only
	Secrets []string     `json:"secrets,omitempty"`

	Connection string `json:"connection,omitempty"` // of an action step
	Action     string `json:"action,omitempty"`

	// typed says that a person types the answer of the step as a text.
	typed bool
	// onValue marks a check with no command.
	onValue bool
}

// StepsSummary is the short step state on a run row (D9), so that a list row
// needs no extra read.
type StepsSummary struct {
	Total        int    `json:"total"`
	Done         int    `json:"done"`                    // steps with a final row
	CurrentIndex int    `json:"current_index,omitempty"` // the running or waiting step, 1-based
	CurrentName  string `json:"current_name,omitempty"`
	FailedIndex  int    `json:"failed_index,omitempty"`
	FailedStep   string `json:"failed_step,omitempty"`
	FailedName   string `json:"failed_name,omitempty"`
	FailedTries  int    `json:"failed_tries,omitempty"`
	RetriedName  string `json:"retried_name,omitempty"` // the current step when its try is above 1
	RetriedTry   int    `json:"retried_try,omitempty"`
	NotNeeded    int    `json:"not_needed,omitempty"`  // planned steps with no row after the run ended
	CheckIndex   int    `json:"check_index,omitempty"` // the check or the ask step that ended the run as skipped, 1-based
	Item         int    `json:"item,omitempty"`        // the running item of the current step, 1-based
	Items        int    `json:"items,omitempty"`       // the items of the current or the failed loop
	ItemsFailed  int    `json:"items_failed,omitempty"`
}

// StepRunPlan is the snapshot of the steps at launch. It lives in
// runs.steps_json.
type StepRunPlan struct {
	Steps      job.Steps         `json:"steps"`
	Inputs     job.Inputs        `json:"inputs,omitempty"` // the inputs block of the job; it types a run input
	OnFail     job.OnFail        `json:"on_fail,omitempty"`
	WorkingDir string            `json:"working_dir,omitempty"`
	Env        map[string]string `json:"env,omitempty"` // secret references, never values
	StartAt    string            `json:"start_at,omitempty"`
	StopAfter  string            `json:"stop_after,omitempty"`
	SeedRunID  string            `json:"seed_run_id,omitempty"`
	// Seed holds the outputs of the steps before StartAt that a person typed
	// for a test. A step with no row reads them.
	Seed       StepSeed `json:"seed,omitempty"`
	SkipChecks bool     `json:"skip_checks,omitempty"`
	// Test marks a test of its StopAfter step: a false if: does not skip it.
	Test bool `json:"test,omitempty"`
	// Loop is the part of the loop StopAfter that a test runs.
	Loop *LoopTest `json:"loop,omitempty"`
}

// LoopTest is a test of a loop with the item Item, or of its one step Step.
// Earlier runs the steps before Step in the loop too, for the first item of
// the list.
type LoopTest struct {
	Item    any    `json:"item,omitempty"`
	Step    string `json:"step,omitempty"`
	Earlier bool   `json:"earlier,omitempty"`
}

// StepSeed holds the typed outputs of the steps before StartAt.
type StepSeed map[string]map[string]any

// StepPlan says where a step run starts and ends, and the outputs it starts
// with.
type StepPlan struct {
	StartAt   string // "" is the first step
	StopAfter string // "" is the last step
	Seed      StepSeed
	SeedRunID string // copy the final rows of the steps before StartAt from this run
	Loop      *LoopTest
}

// StepSource loads the current job file of a job and checks its Job steps.
// *workspaces.Service satisfies it.
type StepSource interface {
	StepJob(ctx context.Context, jobID string) (*job.Job, error)
	StepJobErrors(ctx context.Context, j *job.Job) job.IssueList
}

// stepGiven holds the resolved connections and tools of one step run. They
// hold secret values, so they stay in memory.
type stepGiven struct {
	actions []ConnectorAction
	tools   ToolView
}

// stepRun is the loop of one live step run.
type stepRun struct {
	svc    *Service
	run    *Run
	plan   StepRunPlan
	token  string
	given  *stepGiven        // nil until the first try that needs it
	folder map[string]string // the .env values of the launch; memory only
	// resume and resumeSess name the try that a restart found in progress.
	// resumeSess is nil for the child of a step, an ask step and an action step.
	resume     *RunStep
	resumeSess *visor.Session
	cancel     context.CancelFunc
	done       chan struct{}
	// wake gets a signal when the child run of a step ends, or when the
	// request of a step closes.
	wake chan struct{}

	mu  sync.Mutex
	cur *visor.Session
}

// moveKind is what the loop does next.
type moveKind int

// The moves of the loop.
const (
	moveRun  moveKind = iota // run a try
	moveWait                 // wait for the retry time of a failed try
	moveSkip                 // write the row of a step that does not run
	moveEnd                  // end the run
)

// stepMove is one decision of the loop.
type stepMove struct {
	Kind   moveKind
	Step   job.Step
	Index  int
	Try    int
	At     time.Time
	Status Status
	End    EndReason
	// Fault is the error of a step whose condition fails.
	Fault string
	// Bypass is a check step that a launch with SkipChecks passes.
	Bypass bool
	// Scope holds the values that a run move reads, and Rows the rows of the run.
	Scope stepScope
	Rows  []RunStep
	// Note is the first line of the log of the try.
	Note string
}

// stepScope holds the values that a step reads. Steps holds the typed outputs
// of each step that ended, with its status and its exit.
type stepScope struct {
	job.CommandValues
	Failing bool
	Now     time.Time
}

// Intervals of the loop: it reads the output files of a try four times a
// second and writes at most one run.step.output row each second.
const (
	stepTail = 250 * time.Millisecond
	stepEmit = time.Second
)

// Files of the steps folder of a run.
const (
	stepTokenFile    = "token"
	stepSpecSuffix   = ".json"
	stepResultSuffix = ".result.json"
	stepStdinSuffix  = ".in.json"
	stepRawSuffix    = ".raw"
)

// Texts of a step row (D6: plain words).
const (
	stepSpawnText = "The step did not start: "
	stepExitText  = "The step failed"
	stepKillText  = "Trebi stopped this step"
	stepLostText  = "Trebi restarted and this step did not finish"
	stepIfText    = "The condition of this step has an error: "
	stepTimeText  = "The step did not end in its time limit"
	stepCheckText = "The check has an error: "

	// The first line of the log of a step that a test runs.
	stepIfTestTrueText  = "The condition %s is true."
	stepIfTestFalseText = "The condition %s is false. The test runs the step anyway."
)

// logHead is the part of the log (stderr) of a try that the match of a check
// step reads.
const logHead = 64 << 10

var (
	// ErrNoSteps is a launch of the steps runtime for a job that has no steps.
	ErrNoSteps = errors.New("runs: the job has no steps")
	// ErrNotSteps is a step action on a run that is not a step run.
	ErrNotSteps = errors.New("runs: not a step run")
	// cleanupIf matches an if: that reads failed() or always().
	cleanupIf = regexp.MustCompile(`\b(?:failed|always)\s*\(`)
)

// SetStepSource wires the loader of the job file of a step run.
func (s *Service) SetStepSource(src StepSource) { s.stepSrc = src }

// Planned lists each step of the snapshot with its max tries, its input names
// and the names of the secrets that it uses.
func (p StepRunPlan) Planned() []PlannedStep {
	out := make([]PlannedStep, 0, len(p.Steps))
	for i, st := range p.Steps {
		ps := PlannedStep{ID: st.ID, Name: st.Name, Type: st.Type(), Index: i, If: st.If, OnFail: st.OnFail, Tries: st.Retry.Tries(),
			Connection: st.Connection, Action: st.Action, typed: st.Answer == job.AnswerText, onValue: st.ChecksValue()}
		for _, in := range st.Inputs {
			ps.Inputs = append(ps.Inputs, in.Name)
		}
		ps.Secrets = stepSecrets(st)
		out = append(out, ps)
	}
	return out
}

// Issues lists the problems of the plan itself: a start step or a stop step
// that the job does not have, or a stop before the start.
func (p StepRunPlan) Issues() job.IssueList {
	var out job.IssueList
	add := func(key, msg string) {
		out = append(out, job.Issue{Path: "steps." + key, Code: job.CodeStepInvalid, Severity: job.SeverityError, Message: msg})
	}
	start, si, hasStart := p.Steps.Get(p.StartAt)
	_, stopI, hasStop := p.Steps.Get(p.StopAfter)
	switch {
	case p.StartAt != "" && !hasStart:
		add("start_at", "the run starts at step "+p.StartAt+", which is not in this job")
	case p.StopAfter != "" && !hasStop:
		add("stop_after", "the run stops after step "+p.StopAfter+", which is not in this job")
	case hasStart && hasStop && stopI < si:
		add("stop_after", "the run stops after step "+p.StopAfter+", which is before the start step "+start.ID)
	}
	return out
}

// DetachStepRuns lets go of each step run at shutdown. The rows do not
// change, and each session stays alive in the visor for the next daemon.
func (s *Service) DetachStepRuns(ctx context.Context) {
	s.mu.Lock()
	s.stopping = true
	live := maps.Clone(s.stepRuns)
	s.mu.Unlock()
	for _, r := range live {
		r.cancel()
		if sess := r.session(); sess != nil {
			sess.Detach(ctx)
		}
		<-r.done
	}
}

// RecoverSteps is the boot reconcile of the step runs. It rebuilds the loop
// of each running step run. A try that a holder still runs is followed, a
// try with a result file ends from that file, a child run of a step is read
// again, and any other running row is lost. A run that it cannot rebuild
// ends failed with session_gone.
func (s *Service) RecoverSteps(ctx context.Context) {
	list, err := s.List(ctx, ListOpts{Status: string(StatusRunning), Limit: 500})
	if err != nil {
		s.log.Warn("list live runs for steps", "err", err)
		return
	}
	for _, run := range list {
		if run.Runtime != RuntimeSteps || s.StepRunActive(run.ID) {
			continue
		}
		s.markRecovering(run.ID, true)
		err := s.recoverStepRun(ctx, run)
		s.markRecovering(run.ID, false)
		if err != nil {
			s.log.Info("step run not rebuilt", "id", run.ID, "reason", err)
			_ = s.Terminate(ctx, run.ID, StatusFailed, EndSessionGone, nil) // the reaper ends a run that stays open
		}
	}
}

// StepRunActive reports whether this process holds the loop of a step run.
func (s *Service) StepRunActive(runID string) bool {
	s.mu.RLock()
	defer s.mu.RUnlock()
	return s.stepRuns[runID] != nil
}

// IfGlobals binds what the if: expression of a step reads: the steps, the
// inputs, the run and the item of v, then failed(), success() and always(). failing
// says whether a step of the run failed before this one.
func IfGlobals(v job.CommandValues, failing bool) map[string]any {
	inputs := make(map[string]any, len(v.Inputs))
	for k, val := range v.Inputs {
		inputs[k] = val
	}
	return map[string]any{
		"steps": v.Steps, "inputs": inputs, "run": v.Run, "item": v.Item,
		"failed": func() bool { return failing }, "success": func() bool { return !failing }, "always": func() bool { return true },
	}
}

// stepSecrets lists the sorted names of the secrets that a step uses: each
// {{ secrets.X }} of its command and each secret reference of its env.
func stepSecrets(st job.Step) []string {
	var out []string
	add := func(name string) {
		if name != "" && !slices.Contains(out, name) {
			out = append(out, name)
		}
	}
	refs, _ := job.Command(st.Run).Refs()
	for _, ref := range refs {
		if ref.Scope == "secrets" {
			add(ref.Path)
		}
	}
	for _, v := range st.Env {
		if name, ok := secrets.RefName(v); ok {
			add(name)
		}
	}
	slices.Sort(out)
	return out
}

// stepTryPath is a file of one try in the steps folder of its run: its spec,
// its result, its input or its raw printed output.
func stepTryPath(runID, stepID string, try int, suffix string) string {
	return filepath.Join(home.RunStepDir(runID), stepID+"."+strconv.Itoa(try)+suffix)
}

// stepEndedEvent is the bus row of the end of a try.
func stepEndedEvent(run *Run, row RunStep) store.BusEvent {
	attrs := map[string]string{"status": string(row.Status), "job_id": run.JobID, "workspace": run.Workspace}
	if row.EndReason != "" {
		attrs["end_reason"] = string(row.EndReason)
	}
	if row.ExitCode != nil {
		attrs["exit"] = strconv.Itoa(*row.ExitCode)
	}
	if row.RetryAt != nil {
		attrs["retry_at"] = row.RetryAt.UTC().Format(time.RFC3339Nano)
	}
	return stepEvent("run.step.ended", run, row, attrs)
}

// newStepRun builds the loop of one step run.
func newStepRun(s *Service, run *Run, plan StepRunPlan, token string, given *stepGiven, folder map[string]string) *stepRun {
	return &stepRun{svc: s, run: run, plan: plan, token: token, given: given, folder: folder, done: make(chan struct{}), wake: make(chan struct{}, 1)}
}

// launchSteps opens a step run and starts its loop. It returns the run and no
// overlap outcome.
func (s *Service) launchSteps(ctx context.Context, opts LaunchOpts) (*Run, string, error) {
	if s.stepSrc == nil {
		return nil, "", ErrNoSteps
	}
	j, err := s.stepSrc.StepJob(ctx, opts.JobID)
	if err != nil {
		return nil, "", err
	}
	if !j.IsSteps() || len(j.Steps) == 0 {
		return nil, "", ErrNoSteps
	}
	var kit *job.KitYAML
	if s.kits != nil {
		kit = s.kits.OwnerKit(ctx, opts.WorkspaceID, j.Name)
	}
	wd, _ := j.ResolvedWorkingDir(kit)
	plan := newStepRunPlan(j, opts.Steps, cmp.Or(opts.WorkingDir, wd), stepEnv(j, kit))
	plan.SkipChecks, plan.Test = opts.SkipChecks, opts.Role == RoleTest
	is := slices.Concat(j.Issues(false), plan.Issues(), s.stepSrc.StepJobErrors(ctx, j)).Err()
	if is == nil && plan.asks() && (s.asker == nil || !s.asker.Granted()) {
		is = &job.Issue{Message: StepPlanText}
	}
	if is != nil {
		run, ferr := s.FailBeforeLaunch(ctx, opts, EndStep, map[string]string{"message": is.Message})
		return run, "", ferr
	}
	// A test names its step, also when it runs the steps before it.
	opts.Harness, opts.WorkingDir, opts.FromStep = "", plan.WorkingDir, cmp.Or(opts.FromStep, plan.StartAt)
	// A test of one step is no run of the job: it has no outputs contract.
	if opts.Role != RoleTest {
		opts.Outputs = j.Outputs
	}
	if opts.StepsJSON, err = json.Marshal(plan); err != nil {
		return nil, "", err
	}
	run, err := s.open(ctx, opts)
	if err != nil {
		return nil, "", err
	}
	// The token file lets the next daemon give the steps that are left the
	// same run token.
	dir := home.RunStepDir(run.ID)
	if err = os.MkdirAll(dir, 0o700); err == nil {
		err = os.WriteFile(filepath.Join(dir, stepTokenFile), []byte(opts.ActorToken), 0o600)
	}
	// The rows of the steps before StartAt must be there before the loop
	// reads them: an if: of a step reads their outputs.
	if err == nil && plan.SeedRunID != "" {
		err = s.copySeedRows(ctx, run, plan.SeedRunID, plan)
	}
	if err != nil {
		_ = s.TerminateTurn(ctx, run.ID, run.TurnCount, StatusFailed, EndLaunch, nil) // the write error is the one to report
		return nil, "", fmt.Errorf("prepare step run %s: %w", run.ID, err)
	}
	s.recordGiven(ctx, run.ID, run.TurnCount, opts)
	s.recordAccess(ctx, run.ID, opts.Actions)
	s.recordTools(ctx, run.ID, opts.Tools)
	r := newStepRun(s, run, plan, opts.ActorToken, &stepGiven{actions: opts.Actions, tools: opts.Tools}, folderEnv(opts))
	// The turn is open. A request that ends now must not stop the loop.
	if !s.startStepRun(context.WithoutCancel(ctx), r) {
		run, err = s.Get(ctx, run.ID)
		return run, "", err
	}
	s.log.Info("run launched", "id", run.ID, "runtime", RuntimeSteps, "steps", len(plan.Steps))
	run, err = s.Get(ctx, run.ID)
	return run, "", err
}

// newStepRunPlan takes the snapshot of the steps of j for a launch with sp.
func newStepRunPlan(j *job.Job, sp *StepPlan, wd string, env map[string]string) StepRunPlan {
	p := StepRunPlan{Steps: j.Steps, Inputs: j.Inputs, OnFail: j.OnFail, WorkingDir: wd, Env: env}
	if sp != nil {
		p.StartAt, p.StopAfter, p.SeedRunID, p.Seed, p.Loop = sp.StartAt, sp.StopAfter, sp.SeedRunID, sp.Seed, sp.Loop
	}
	return p
}

// stepEnv is the env of the plan: the kit env under the job env. A secret
// stays a reference.
func stepEnv(j *job.Job, kit *job.KitYAML) map[string]string {
	env := map[string]string{}
	if kit != nil {
		maps.Copy(env, kit.Env)
	}
	maps.Copy(env, j.Env)
	if len(env) == 0 {
		return nil
	}
	return env
}

// folderEnv holds the .env values that the launch loaded. They stay in memory.
func folderEnv(opts LaunchOpts) map[string]string {
	out := map[string]string{}
	if opts.FolderEnv != nil {
		for _, k := range opts.FolderEnv.Keys {
			if v, ok := opts.Env[k]; ok {
				out[k] = v
			}
		}
	}
	return out
}

// startStepRun registers r and starts its loop. It gives false when the
// daemon stops.
func (s *Service) startStepRun(ctx context.Context, r *stepRun) bool {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.stopping {
		return false
	}
	if s.stepRuns == nil {
		s.stepRuns = map[string]*stepRun{}
	}
	ctx, r.cancel = context.WithCancel(ctx)
	s.stepRuns[r.run.ID] = r
	go r.loop(ctx)
	return true
}

// unregisterStepRun drops r when the map still holds it.
func (s *Service) unregisterStepRun(runID string, r *stepRun) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.stepRuns[runID] == r {
		delete(s.stepRuns, runID)
	}
}

// recoverStepRun rebuilds the loop of run and starts it.
func (s *Service) recoverStepRun(ctx context.Context, run *Run) error {
	plan, err := s.RunStepPlan(ctx, run.ID)
	if err != nil {
		return err
	}
	token, err := os.ReadFile(filepath.Join(home.RunStepDir(run.ID), stepTokenFile))
	if err != nil {
		return err
	}
	rows, err := s.RunSteps(ctx, run.ID)
	if err != nil {
		return err
	}
	r := newStepRun(s, run, *plan, string(token), nil, recoverFolder(run))
	for _, row := range rows {
		if row.Status != StepRunning {
			continue
		}
		switch st := r.stepOf(row); st.Type() {
		case job.StepEach:
			continue // the loop goes on from its rows
		case job.StepPrompt:
			r.recoverChild(ctx, st, row)
			continue
		case job.StepJob:
			r.recoverJobChild(ctx, row)
			continue
		case job.StepAsk:
			r.resume = &row
			continue
		case job.StepAction:
			r.recoverAction(ctx, st, row)
			continue
		}
		if vs, ok := s.followTry(ctx, row); ok {
			r.resume, r.resumeSess = &row, vs
			continue
		}
		s.endLostTry(ctx, r, row)
	}
	if !s.startStepRun(context.WithoutCancel(ctx), r) {
		return errors.New("the daemon stops")
	}
	s.log.Info("step run attached", "id", run.ID, "steps", len(plan.Steps))
	return nil
}

// endLostTry ends a running row that no holder runs: from its result file
// when there is one, else as lost.
func (s *Service) endLostTry(ctx context.Context, r *stepRun, row RunStep) {
	st := r.stepOf(row)
	res, found, err := stepexec.ReadResult(stepTryPath(row.RunID, row.StepID, row.Try, stepResultSuffix))
	if err != nil || !found {
		res = stepexec.Result{StartedAt: row.StartedAt}
		r.endRow(ctx, st, row, res, StepEndLost)
		return
	}
	r.endRow(ctx, st, row, res, "")
}

// recoverFolder loads the .env of the working dir again when the run loaded
// it at its launch.
func recoverFolder(run *Run) map[string]string {
	out := map[string]string{}
	if run.FolderEnv == nil {
		return out
	}
	if f := folderenv.Load(run.WorkingDir); f != nil {
		for _, k := range run.FolderEnv.Keys {
			if v, ok := f.Values[k]; ok {
				out[k] = v
			}
		}
	}
	return out
}

// followTry follows the visor session of a running row when a holder still
// runs it.
func (s *Service) followTry(ctx context.Context, row RunStep) (*visor.Session, bool) {
	if row.session == "" {
		return nil, false
	}
	host, err := s.SessionHost(ctx)
	if err != nil {
		return nil, false
	}
	sess, err := host.Session(ctx, row.session)
	if err != nil || !visor.Followable(sess.State) {
		return nil, false
	}
	vs, err := visor.Follow(ctx, host, sess, 0)
	return vs, err == nil
}

// stopStepRun stops the loop of a step run and each try that runs. It gives
// false when this process holds no loop of the run.
func (s *Service) stopStepRun(ctx context.Context, runID string) bool {
	s.mu.RLock()
	r := s.stepRuns[runID]
	s.mu.RUnlock()
	if r == nil {
		return false
	}
	r.cancel()
	ctx = context.WithoutCancel(ctx)
	if sess := r.session(); sess != nil {
		if host, err := s.SessionHost(ctx); err == nil {
			_ = host.Stop(ctx, sess.ID()) // killLeft ends the row either way
		}
		sess.Detach(ctx)
	}
	<-r.done
	r.killLeft(ctx)
	return true
}

// session gives the session of the try that runs now.
func (r *stepRun) session() *visor.Session {
	r.mu.Lock()
	defer r.mu.Unlock()
	return r.cur
}

// setCurrent notes the session of the try that runs now.
func (r *stepRun) setCurrent(sess *visor.Session) {
	r.mu.Lock()
	r.cur = sess
	r.mu.Unlock()
}

// stepOf gives the plan step of a row. A step of a loop has the id of its item.
func (r *stepRun) stepOf(row RunStep) job.Step {
	base, _ := job.SplitItemStepID(row.StepID)
	st, _, _ := r.plan.Steps.Find(base)
	st.ID = row.StepID
	return st
}

// loop makes the next move of the run until the run ends or ctx ends. It owns
// nothing after it returns.
func (r *stepRun) loop(ctx context.Context) {
	defer close(r.done)
	defer r.svc.unregisterStepRun(r.run.ID, r)
	if r.resume != nil && r.resumeTry(ctx, *r.resume) {
		return
	}
	for {
		move, err := r.move(ctx)
		if err != nil {
			r.failRun(ctx, err)
			return
		}
		if r.act(ctx, move) {
			return
		}
	}
}

// resumeTry goes on with the try that a restart found in progress. stopped is
// true when ctx ended.
func (r *stepRun) resumeTry(ctx context.Context, row RunStep) (stopped bool) {
	st := r.stepOf(row)
	switch st.Type() {
	case job.StepPrompt, job.StepJob:
		return r.followChild(ctx, st, row)
	case job.StepAsk:
		return r.followAsk(ctx, st, row)
	case job.StepAction:
		return r.resumeAction(ctx, st, row)
	}
	r.setCurrent(r.resumeSess)
	return r.watchTry(ctx, st, row, r.resumeSess, r.paths(row.StepID, row.Try))
}

// move reads the rows and decides the next move. The move holds the values
// that its try reads.
func (r *stepRun) move(ctx context.Context) (stepMove, error) {
	rows, err := r.svc.RunSteps(ctx, r.run.ID)
	if err != nil {
		return stepMove{}, fmt.Errorf("read the steps of run %s: %w", r.run.ID, err)
	}
	sc := r.scope(rows, "")
	m := nextMove(r.plan, rows, sc)
	m.Scope, m.Rows = sc, rows
	return m, nil
}

// act does one move. It gives true when the run ended or ctx ended.
func (r *stepRun) act(ctx context.Context, m stepMove) bool {
	switch m.Kind {
	case moveRun:
		return r.runTry(ctx, m)
	case moveWait:
		return !r.wait(ctx, m.At)
	case moveSkip:
		return r.skipStep(ctx, m)
	case moveEnd:
		if m.Status == StatusComplete && r.endOutputs(ctx) {
			m.Status, m.End = StatusFailed, EndOutput
		}
		_ = r.svc.Terminate(ctx, r.run.ID, m.Status, m.End, nil) // the reaper ends a run that stays open
		return true
	}
	return false
}

// endOutputs gives the run the values that its steps gave, when the job
// declares outputs. Each step gives what its newest ok or copied row holds.
// It gives true when the values do not fit their fields.
func (r *stepRun) endOutputs(ctx context.Context) bool {
	if len(r.run.OutputSpec) == 0 {
		return false
	}
	rows, err := r.svc.RunSteps(ctx, r.run.ID)
	if err != nil {
		r.svc.log.Warn("outputs of the steps", "id", r.run.ID, "err", err)
		return false
	}
	var given []job.StepValues
	for _, st := range r.plan.Steps {
		var values map[string]any
		for _, row := range rows {
			if row.StepID == st.ID && (row.Status == StepOK || row.Status == StepCopied) {
				values = row.Outputs
			}
		}
		given = append(given, job.StepValues{StepID: st.ID, Values: values})
	}
	if problems := r.svc.setOutputs(ctx, r.run.ID, r.run.OutputSpec.FromSteps(given)); len(problems) > 0 {
		r.svc.recordOutputsInvalid(ctx, r.run, "steps", problems)
		return true
	}
	return false
}

// failRun ends the run after an error of the loop that is not a stop.
func (r *stepRun) failRun(ctx context.Context, err error) {
	if ctx.Err() != nil {
		return
	}
	r.svc.log.Warn("step run", "id", r.run.ID, "err", err)
	_ = r.svc.Terminate(ctx, r.run.ID, StatusFailed, EndFailed, nil) // the reaper ends a run that stays open
}

// scope builds the values that the step stepID reads; an empty id is a step
// at the top. The date is in the local time of this machine.
func (r *stepRun) scope(rows []RunStep, stepID string) stepScope {
	v := StepScope(r.run, r.plan.Steps, rows, stepID)
	// A step that a person typed outputs for has no row: the seed is what
	// it gave.
	for id, fields := range r.plan.Seed {
		if len(v.Steps[id]) == 0 {
			v.Steps[id] = fields
		}
	}
	plan := r.plan
	if loop, item := loopOf(plan.Steps, stepID); item > 0 {
		plan = itemPlan(plan, loop, item)
	}
	return stepScope{CommandValues: v, Now: time.Now(), Failing: stepFailing(plan, rows)}
}

// stepFailing reports whether a step of the plan failed with no try after it
// and with on_fail stop or agent.
func stepFailing(plan StepRunPlan, rows []RunStep) bool {
	for _, row := range rows {
		if row.Status != StepFailed || row.RetryAt != nil {
			continue
		}
		if st, _, ok := plan.Steps.Get(row.StepID); ok && st.OnFail != job.OnFailContinue {
			return true
		}
	}
	return false
}

// globals binds the values of the scope for an if: expression.
func (sc stepScope) globals() map[string]any { return IfGlobals(sc.CommandValues, sc.Failing) }

// stdin gives the values that the inputs of a step read.
func (r *stepRun) stdin(sc stepScope) job.StdinValues {
	return job.StdinValues{Inputs: sc.Inputs, Declared: r.plan.Inputs, Steps: sc.Steps, Run: sc.Run, Item: sc.Item}
}

// nextMove is the decision of the loop from the plan, the rows and the scope.
// A failure or a quiet end stops the run early. A quiet end is a false check,
// or a Reject that no later step reads. After a failure, only a step whose
// if: reads failed() or always() runs; after a quiet end, only one with
// always(). The early stop sets the end of the run, and a failure wins.
func nextMove(plan StepRunPlan, rows []RunStep, sc stepScope) stepMove {
	first, last := plan.span()
	latest := latestRows(rows)
	failing, quiet := false, false // before step i
	var rejects []string           // the ask steps before step i with a Reject that a step reads
	for i, st := range plan.Steps[:last+1] {
		row, has := latest[st.ID]
		switch {
		case plan.endsQuiet(row, i):
			quiet = true
		case row.rejected():
			rejects = append(rejects, st.ID)
		}
		if i < first {
			continue
		}
		if has {
			if m, decided := rowMove(plan, row, i, sc.Now); decided {
				return m
			}
			if row.Status == StepFailed && st.OnFail != job.OnFailContinue {
				failing = true
			}
			continue
		}
		if failing && !cleanupIf.MatchString(st.If) || !failing && quiet && !st.Always() || plan.held(st, rejects) {
			continue
		}
		sc.Failing = failing
		note, skip := sc.condition(plan, i)
		if skip != nil {
			return *skip
		}
		if plan.SkipChecks && st.Type() == job.StepCheck {
			return stepMove{Kind: moveSkip, Step: st, Index: i, Bypass: true}
		}
		return stepMove{Kind: moveRun, Step: st, Index: i, Try: 1, Note: note}
	}
	switch {
	case failing:
		return stepMove{Kind: moveEnd, Status: StatusFailed, End: EndStep}
	case quiet:
		return stepMove{Kind: moveEnd, Status: StatusSkipped, End: EndCheck}
	}
	return stepMove{Kind: moveEnd, Status: StatusComplete, End: EndResult}
}

// condition reads the if: or the repairs: of step i. It gives the move that
// skips the step, or the note for the log of a test.
func (sc stepScope) condition(plan StepRunPlan, i int) (string, *stepMove) {
	st := plan.Steps[i]
	if st.Repairs != "" && !plan.tests(st) && sc.Steps[st.Repairs]["status"] != string(StepFailed) {
		return "", &stepMove{Kind: moveSkip, Step: st, Index: i}
	}
	if st.If == "" {
		return "", nil
	}
	ok, err := dispatch.EvalExpr(context.Background(), st.If, sc.globals())
	if err != nil {
		return "", &stepMove{Kind: moveSkip, Step: st, Index: i, Fault: stepIfText + err.Error()}
	}
	// A test runs its step also when the condition is false. The first line
	// of the log of the try says which it was.
	tested := plan.tests(st)
	switch {
	case tested && ok:
		return fmt.Sprintf(stepIfTestTrueText, st.If), nil
	case tested:
		return fmt.Sprintf(stepIfTestFalseText, st.If), nil
	case !ok:
		return "", &stepMove{Kind: moveSkip, Step: st, Index: i}
	}
	return "", nil
}

// planIndex gives the position of a step of the plan. An empty id gives false.
func planIndex(plan StepRunPlan, id string) (int, bool) {
	if id == "" {
		return 0, false
	}
	_, i, ok := plan.Steps.Get(id)
	return i, ok
}

// latestRows gives the last row of each step.
func latestRows(rows []RunStep) map[string]RunStep {
	out := map[string]RunStep{}
	for _, row := range rows {
		if cur, ok := out[row.StepID]; !ok || row.Try >= cur.Try {
			out[row.StepID] = row
		}
	}
	return out
}

// rowMove is the move for a step that has a row. decided is false when the
// step ended and the loop goes on.
func rowMove(plan StepRunPlan, row RunStep, i int, now time.Time) (stepMove, bool) {
	switch {
	case row.Status == StepRunning && plan.Steps[i].Type() == job.StepEach:
		return stepMove{Kind: moveRun, Step: plan.Steps[i], Index: i, Try: row.Try}, true
	case row.Status == StepRunning, stepFinal(row):
		return stepMove{}, false
	case row.RetryAt.After(now):
		return stepMove{Kind: moveWait, At: *row.RetryAt}, true
	}
	return stepMove{Kind: moveRun, Step: plan.Steps[i], Index: i, Try: row.Try + 1}, true
}

// wait sleeps until at, or until ctx ends. It gives false when ctx ended.
func (r *stepRun) wait(ctx context.Context, at time.Time) bool {
	if d := time.Until(at); d > 0 {
		t := time.NewTimer(d)
		defer t.Stop()
		select {
		case <-t.C:
		case <-ctx.Done():
			return false
		}
	}
	return true
}

// skipStep writes the row of a step that does not run: a skipped row for a
// step whose if: was false or for a check step that the launch passed, and a
// failed row for a step whose condition has an error.
func (r *stepRun) skipStep(ctx context.Context, m stepMove) bool {
	now := time.Now().UTC()
	row := RunStep{RunID: r.run.ID, StepID: m.Step.ID, Try: 1, Type: m.Step.Type(), Index: m.Index, StartedAt: now, EndedAt: &now}
	switch {
	case m.Fault != "":
		row.Status, row.EndReason, row.Error = StepFailed, StepEndMatch, m.Fault
	case m.Bypass:
		row.Status, row.EndReason = StepSkipped, StepEndBypass
	default:
		row.Status, row.EndReason = StepSkipped, StepEndIf
	}
	return r.write(ctx, row, false, stepEndedEvent(r.run, row))
}

// runTry runs one try of a step: it writes the spec, the row and the session,
// then it waits for the end. stopped is true when ctx ended.
func (r *stepRun) runTry(ctx context.Context, m stepMove) bool {
	st, idx, try, sc := m.Step, m.Index, m.Try, m.Scope
	now := time.Now().UTC()
	row := RunStep{RunID: r.run.ID, StepID: st.ID, Try: try, Index: idx, Type: st.Type(), Status: StepRunning, StartedAt: now}
	if st.Type() == job.StepEach {
		return r.runEach(ctx, m)
	}
	if st.Type() == job.StepPrompt {
		return r.runPromptTry(ctx, st, idx, try, sc)
	}
	if st.Type() == job.StepJob {
		return r.runJobTry(ctx, st, idx, try, sc)
	}
	if st.Type() == job.StepAsk {
		return r.runAskTry(ctx, st, row, sc)
	}
	if st.Type() == job.StepAction {
		return r.runActionTry(ctx, st, row, m.Note)
	}
	if st.ChecksValue() {
		return r.runValueCheck(ctx, st, row, sc)
	}
	spec, start, err := r.trySpec(ctx, m, now)
	if err != nil {
		return r.spawnFail(ctx, row, stepSpawnText+err.Error(), false)
	}
	started := stepEvent("run.step.started", r.run, row,
		map[string]string{"type": string(row.Type), "job_id": r.run.JobID, "workspace": r.run.Workspace})
	if r.write(ctx, row, false, started) {
		return true
	}
	host, err := r.svc.SessionHost(ctx)
	var sess *visor.Session
	if err == nil {
		sess, err = visor.Start(ctx, host, start)
	}
	if err != nil {
		// A script that ends at once can end its holder before the visor
		// reaches it. The result file is there: the row ends from it.
		if res, found, rerr := stepexec.ReadResult(spec.ResultPath); rerr == nil && found {
			return r.endRow(ctx, st, row, res, "")
		}
		return r.spawnFail(ctx, row, stepSpawnText+err.Error(), true)
	}
	r.setCurrent(sess)
	if err := r.svc.setStepSession(ctx, r.run.ID, st.ID, try, sess.ID()); err != nil {
		// A restart cannot follow the session of this try; it reads the
		// result file or ends the try as lost.
		r.svc.log.Warn("save the visor session of a step", "run_id", r.run.ID, "step", st.ID, "err", err)
	}
	return r.watchTry(ctx, st, row, sess, spec)
}

// trySpec writes the spec of one try and gives it with the start spec of its
// visor session. The spec file holds no secret value.
func (r *stepRun) trySpec(ctx context.Context, m stepMove, now time.Time) (stepexec.Spec, agentvisor.StartSpec, error) {
	st, try := m.Step, m.Try
	run := r.run
	spec, extra, err := r.prepareTry(st, try, m.Scope)
	if err != nil {
		return spec, agentvisor.StartSpec{}, err
	}
	spec.RunID, spec.StepID, spec.Try, spec.Dir, spec.Note = run.ID, st.ID, try, stepDir(st, r.plan.WorkingDir), m.Note
	if d := st.TimeoutD(); d > 0 {
		spec.Deadline = now.Add(d)
	}
	env, secret, err := r.tryEnv(ctx, st, try, extra)
	if err != nil {
		return spec, agentvisor.StartSpec{}, err
	}
	spec.SecretEnv = secret
	specPath := stepTryPath(run.ID, st.ID, try, stepSpecSuffix)
	if err := spec.Write(specPath); err != nil {
		return spec, agentvisor.StartSpec{}, err
	}
	exe, err := os.Executable()
	if err != nil {
		return spec, agentvisor.StartSpec{}, err
	}
	start := agentvisor.StartSpec{
		Kind: agentvisor.KindPTY, Role: agentvisor.RoleScript, Title: run.JobName + " · " + stepLabel(st),
		Command: []string{exe, "step-exec", specPath}, WorkingDir: spec.Dir, Env: env,
		Labels: map[string]string{
			LabelRun: run.ID, LabelJob: run.JobID, LabelWorkspace: run.Workspace,
			LabelStep: st.ID + "." + strconv.Itoa(try),
		},
	}
	return spec, start, nil
}

// paths gives the files of one try of a step.
func (r *stepRun) paths(stepID string, try int) stepexec.Spec {
	return stepexec.Spec{
		LogPath: home.RunStepLogPath(r.run.ID, stepID, try), OutPath: home.RunStepOutPath(r.run.ID, stepID, try),
		ResultPath: stepTryPath(r.run.ID, stepID, try, stepResultSuffix), LogCap: stepexec.DefaultLogCap,
	}
}

// stepDir is the working dir of a step: its cwd, else base, the dir of the
// plan.
func stepDir(st job.Step, base string) string {
	switch {
	case st.Cwd == "":
		return base
	case filepath.IsAbs(st.Cwd):
		return st.Cwd
	}
	return filepath.Join(base, st.Cwd)
}

// resolveGiven gives the connections and the tools of the run. After a restart
// it resolves them again from the row of the run. It keeps no failed result.
// Only the loop calls it.
func (r *stepRun) resolveGiven(ctx context.Context) (*stepGiven, error) {
	if r.given != nil {
		return r.given, nil
	}
	run := r.run
	opts := LaunchOpts{
		CreateOpts: CreateOpts{WorkspaceID: run.Workspace, JobID: run.JobID, JobName: run.JobName, Kind: run.Kind,
			Runtime: RuntimeSteps, WorkingDir: run.WorkingDir, ActorToken: r.token},
		ReopenRunID:   run.ID,
		JobConnectors: r.svc.RunConnectors(ctx, run.ID),
		JobSend:       r.svc.RunSendModes(ctx, run.ID),
	}
	for _, resolve := range []func(context.Context, *LaunchOpts) error{r.svc.resolveTemplate, r.svc.resolveActions, r.svc.resolveTools} {
		if err := resolve(ctx, &opts); err != nil {
			var le *ConnectorLoginError
			if errors.As(err, &le) {
				return nil, le // the plain text, with no wrap
			}
			return nil, err
		}
	}
	r.given = &stepGiven{actions: opts.Actions, tools: opts.Tools}
	return r.given, nil
}

// tryEnv builds the env of a try: the env of the connections and the tools,
// and over it the env of the author with its secret references expanded.
// extra holds the secret references that the command of the step reads. It
// also gives the env keys that hold a secret, by secret name.
func (r *stepRun) tryEnv(ctx context.Context, st job.Step, try int, extra map[string]string) (map[string]string, map[string]string, error) {
	given, err := r.resolveGiven(ctx)
	if err != nil {
		return nil, nil, err
	}
	merged := map[string]string{}
	maps.Copy(merged, r.folder)
	maps.Copy(merged, r.plan.Env)
	maps.Copy(merged, st.Env)
	maps.Copy(merged, extra)
	secret := map[string]string{}
	for k, v := range merged {
		if name, ok := secrets.RefName(v); ok {
			secret[k] = name
		}
	}
	author := map[string]string{}
	if r.svc.secrets == nil {
		for k := range merged {
			if _, isRef := secret[k]; !isRef {
				author[k] = merged[k]
			}
		}
	} else {
		x, err := r.svc.secrets.Expand(ctx, merged, secrets.Use{RunID: r.run.ID, JobID: r.run.JobID, WorkspaceID: r.run.Workspace, Actor: "run"})
		if err != nil {
			return nil, nil, err
		}
		author = x.Env
		r.svc.holdRunSecrets(r.run.ID, x.Used)
	}
	for k := range secret {
		if _, ok := author[k]; !ok {
			delete(secret, k) // a secret with no value leaves the env
		}
	}
	env := actionEnv(given.actions, given.tools)
	path := env["PATH"]
	maps.Copy(env, author)
	held := map[string]secrets.Secret{}
	for _, a := range given.actions {
		for k, name := range a.SecretEnv {
			// A key that a later part replaced does not hold this secret.
			if v := a.Env[k]; secret[k] == "" && env[k] == v {
				secret[k], held[name] = name, secrets.Secret(v)
			}
		}
	}
	r.svc.holdRunSecrets(r.run.ID, held)
	env["PATH"] = path
	env["TREBI_RUN_ID"], env["TREBI_RUN_TOKEN"] = r.run.ID, r.token
	env["TREBI_STEP_ID"], env["TREBI_STEP_TRY"] = st.ID, strconv.Itoa(try)
	return env, secret, nil
}

// spawnFail writes the failed row of a try that did not start. exists says
// whether its running row is in the store.
func (r *stepRun) spawnFail(ctx context.Context, row RunStep, msg string, exists bool) bool {
	now := time.Now().UTC()
	row.Status, row.EndReason, row.Error, row.EndedAt = StepFailed, StepEndSpawn, msg, &now
	row.DurationMS = max(now.Sub(row.StartedAt).Milliseconds(), 0)
	return r.write(ctx, row, exists, stepEndedEvent(r.run, row))
}

// watchTry reads the output files of a running try and ends its row when the
// session ends. stopped is true when ctx ended.
func (r *stepRun) watchTry(ctx context.Context, st job.Step, row RunStep, sess *visor.Session, spec stepexec.Spec) bool {
	defer r.setCurrent(nil)
	events := sess.Events()
	tail := time.NewTicker(stepTail)
	defer tail.Stop()
	var lastLog, lastOut int64
	var emitted time.Time
	for open := true; open; {
		select {
		case <-ctx.Done():
			return true
		case _, ok := <-events:
			open = ok
		case <-tail.C:
			lg, out := fileSizes(spec.LogPath, spec.OutPath)
			if (lg != lastLog || out != lastOut) && time.Since(emitted) >= stepEmit {
				lastLog, lastOut, emitted = lg, out, time.Now()
				r.emit(ctx, row, lg, out)
			}
		}
	}
	// A stop or a detach ends the loop here. The row is theirs: the stop
	// ends it as killed, and the next daemon reads the result file.
	if ctx.Err() != nil {
		return true
	}
	res, found, err := stepexec.ReadResult(spec.ResultPath)
	if err != nil || !found {
		return r.endRow(ctx, st, row, stepexec.Result{StartedAt: row.StartedAt}, StepEndLost)
	}
	return r.endRow(ctx, st, row, res, "")
}

// emit writes the sizes of the output files of a try to the bus. The row is
// a hint for a view: a lost row only delays a refresh.
func (r *stepRun) emit(ctx context.Context, row RunStep, log, out int64) {
	_, _ = r.svc.st.Append(ctx, stepEvent("run.step.output", r.run, row, map[string]string{
		"log_bytes": strconv.FormatInt(log, 10), "out_bytes": strconv.FormatInt(out, 10),
	}))
}

// fileSizes gives the sizes of two files. A missing file is empty.
func fileSizes(paths ...string) (int64, int64) {
	var out [2]int64
	for i, p := range paths {
		if st, err := os.Stat(p); err == nil {
			out[i] = st.Size()
		}
	}
	return out[0], out[1]
}

// fileHead reads the first n bytes of a file. A missing file reads as empty.
func fileHead(path string, n int64) []byte {
	f, err := os.Open(path)
	if err != nil {
		return nil
	}
	defer f.Close()
	b, _ := io.ReadAll(io.LimitReader(f, n))
	return b
}

// endRow writes the end of a try from its result. forced is the end reason of
// a stop, a restart or a missing login; empty maps the result. stopped is true when ctx ended.
func (r *stepRun) endRow(ctx context.Context, st job.Step, row RunStep, res stepexec.Result, forced StepEnd) bool {
	end := res.EndedAt
	if end.IsZero() {
		end = time.Now().UTC()
	}
	row.EndedAt, row.DurationMS, row.Waiting = &end, max(end.Sub(row.StartedAt).Milliseconds(), 0), false
	row.LogBytes, row.LogTruncated, row.OutBytes, row.OutTruncated = res.LogBytes, res.LogTruncated, res.OutBytes, res.OutTruncated
	if exit := res.Exit; forced == "" && res.SpawnError == "" {
		row.ExitCode = &exit
	}
	switch {
	case forced != "":
		row.Status, row.EndReason, row.Error = StepFailed, forced, cmp.Or(row.Error, stepEndText(forced))
	case res.SpawnError != "":
		row.Status, row.EndReason, row.Error = StepFailed, StepEndSpawn, stepSpawnText+res.SpawnError
	case res.TimedOut:
		row.Status, row.EndReason, row.Error = StepFailed, StepEndTimeout, cmp.Or(row.Error, stepTimeText)
	case res.Killed:
		row.Status, row.EndReason, row.Error = StepFailed, StepEndKill, stepKillText
	case st.Type() == job.StepCheck:
		row = r.evalCheck(ctx, st, row, res)
	case res.Exit == 0:
		row.Status, row.EndReason = StepOK, StepEndExit
	default:
		row.Status, row.EndReason, row.Error = StepFailed, StepEndExit, cmp.Or(row.Error, stepExitText)
	}
	if row.Refused = r.svc.stepRefused(ctx, row); row.Refused != nil && row.Status == StepFailed && row.EndReason == StepEndExit {
		row.EndReason, row.Error = StepEndAccess, "This job has no access to "+row.Refused.Title+"."
	}
	switch {
	case row.Status == StepOK:
		row = r.readOutputs(ctx, st, row, res)
	case forced == "" && parses(st):
		_ = os.Remove(stepTryPath(row.RunID, row.StepID, row.Try, stepRawSuffix)) // no read uses the raw copy of a try that failed
	}
	if at, ok := retryAt(st, row, res, forced, end); ok {
		row.RetryAt = &at
	}
	return r.write(ctx, row, true, stepEndedEvent(r.run, row))
}

// evalCheck ends the try of a check step from its result. The match of the
// step reads the printed output, the log, the exit code and the lines as
// event.stdout, event.stderr, event.exit and event.lines. A false match ends
// the row skipped. An exit that allow_exit does not list and a match with an
// error end the row failed. The row keeps the match result.
func (r *stepRun) evalCheck(ctx context.Context, st job.Step, row RunStep, res stepexec.Result) RunStep {
	raw := stepTryPath(row.RunID, row.StepID, row.Try, stepRawSuffix)
	defer func() { _ = os.Remove(raw) }() // a work file; the redacted copy of the printed output stays
	stdout, _ := os.ReadFile(raw)         // a missing file reads as an empty printed output
	m := MatchResult{Exit: res.Exit, Stdout: string(stdout),
		Stderr: string(fileHead(home.RunStepLogPath(row.RunID, row.StepID, row.Try), logHead))}
	if spec, err := stepexec.ReadSpec(stepTryPath(row.RunID, row.StepID, row.Try, stepSpecSuffix)); err == nil {
		m.Command = spec.Script
	}
	if exit := res.Exit; exit != 0 && !slices.Contains(st.AllowExit, exit) {
		row.Status, row.EndReason, row.Error = StepFailed, StepEndExit, stepExitText
	} else {
		out := dispatch.EvalMatch(ctx, st.Match, st.Extract, map[string]any{
			"stdout": m.Stdout, "stderr": m.Stderr, "exit": res.Exit, "lines": strings.Split(m.Stdout, "\n"),
		})
		m.Matched, m.Vars, m.Error = out.Matched, out.Vars, out.Error
		switch {
		case out.Error != "":
			row.Status, row.EndReason, row.Error = StepFailed, StepEndMatch, stepCheckText+out.Error
		case !out.Matched:
			row.Status, row.EndReason = StepSkipped, StepEndNoMatch
		default:
			row.Status, row.EndReason = StepOK, StepEndExit
		}
	}
	red := r.svc.Redactor(r.run.ID)
	m.Stdout, m.Stderr, m.Command = trunc(red.String(m.Stdout), matchCap), trunc(red.String(m.Stderr), matchCap), red.String(m.Command)
	row.Match = &m
	return row
}

// runValueCheck runs a check with no command. Its match reads the values of
// earlier steps, as an if: does. It starts no process and writes one final
// row. stopped is true when ctx ended.
func (r *stepRun) runValueCheck(ctx context.Context, st job.Step, row RunStep, sc stepScope) (stopped bool) {
	ok, err := dispatch.EvalExpr(ctx, st.Match, sc.globals())
	end := time.Now().UTC()
	row.EndedAt, row.DurationMS = &end, end.Sub(row.StartedAt).Milliseconds()
	row.Match = &MatchResult{Matched: ok, Vars: st.MatchVars(sc.CommandValues)}
	red := r.svc.Redactor(r.run.ID)
	for ref, v := range row.Match.Vars {
		row.Match.Vars[ref] = trunc(red.String(v), matchCap)
	}
	switch {
	case err != nil:
		row.Status, row.EndReason, row.Error = StepFailed, StepEndMatch, stepCheckText+err.Error()
		row.Match.Error = err.Error()
	case !ok:
		row.Status, row.EndReason = StepSkipped, StepEndNoMatch
	default:
		row.Status, row.EndReason = StepOK, StepEndExit
	}
	return r.write(ctx, row, false, stepEndedEvent(r.run, row))
}

// stepEndText is the error text of a forced end.
func stepEndText(end StepEnd) string {
	if end == StepEndLost {
		return stepLostText
	}
	return stepKillText
}

// retryAt gives the time of the next try of a failed row when the retry rule
// allows it. A command step tries again after an exit or a timeout; a Prompt
// step or a Job step after its child failed or the time limit of the step
// ended.
func retryAt(st job.Step, row RunStep, res stepexec.Result, forced StepEnd, now time.Time) (time.Time, bool) {
	if row.final || row.Try >= st.Retry.Tries() {
		return time.Time{}, false
	}
	switch forced {
	case StepEndLost:
		return now.Add(st.Retry.Wait(row.Try)), true
	case StepEndKill:
		return time.Time{}, false
	}
	again := row.EndReason == StepEndExit || row.EndReason == StepEndTimeout
	if st.Type() == job.StepPrompt || st.Type() == job.StepJob {
		again = row.EndReason == StepEndChild || row.EndReason == StepEndTimeout
	}
	if row.Status == StepFailed && again && st.Retry.Retries(res.Exit, res.TimedOut) {
		return now.Add(st.Retry.Wait(row.Try)), true
	}
	return time.Time{}, false
}

// killLeft ends each row of the run that still runs, after the loop stopped.
// The child run of a step goes before its row, and the queue row of a Job
// step or the message of an action step that still waits is cancelled. The row
// of a step goes first, then the row of its item, then the row of the loop.
func (r *stepRun) killLeft(ctx context.Context) {
	rows, err := r.svc.RunSteps(ctx, r.run.ID)
	if err != nil {
		return
	}
	rank := func(row RunStep) int {
		if row.Type != job.StepEach {
			return 0
		}
		return 2 - min(row.Item, 1)
	}
	slices.SortStableFunc(rows, func(a, b RunStep) int { return rank(a) - rank(b) })
	for _, row := range rows {
		if row.Status != StepRunning {
			continue
		}
		switch {
		case row.ChildRunID != "":
			r.killChild(ctx, row.ChildRunID)
		case row.ChildQueueID != "":
			r.cancelJobStep(ctx, row.ChildQueueID)
		case row.Type == job.StepAction && r.svc.stepAct != nil:
			r.svc.stepAct.StopAction(ctx, ActionCall{Run: r.run, Step: r.stepOf(row)})
		}
		res, _, _ := stepexec.ReadResult(stepTryPath(row.RunID, row.StepID, row.Try, stepResultSuffix))
		r.endRow(ctx, r.stepOf(row), row, res, StepEndKill)
	}
}

// write stores a step row with its bus row. It gives true when the context
// of the loop ended.
func (r *stepRun) write(ctx context.Context, row RunStep, exists bool, ev store.BusEvent) bool {
	var err error
	if exists {
		err = r.svc.updateStep(ctx, row, ev)
	} else {
		err = r.svc.insertStep(ctx, row, ev)
	}
	if err == nil {
		return false
	}
	if ctx.Err() != nil {
		return true
	}
	r.failRun(ctx, fmt.Errorf("write step %s try %d: %w", row.StepID, row.Try, err))
	return true
}
