// Package launch builds the launch options of a run that already exists from
// its current job file. Retry, replay, the queue, and requests share it.
package launch

import (
	"cmp"
	"context"
	"database/sql"
	"errors"
	"fmt"
	"os"
	"strings"

	"github.com/trebi-ai/trebi/internal/chains"
	"github.com/trebi-ai/trebi/internal/dispatch"
	"github.com/trebi-ai/trebi/internal/followups"
	"github.com/trebi-ai/trebi/internal/job"
	"github.com/trebi-ai/trebi/internal/runs"
	"github.com/trebi-ai/trebi/internal/workspaces"
)

// ErrJobMissing reports a run whose job file is gone or does not parse.
var ErrJobMissing = errors.New("job file for run no longer resolvable")

// ErrNoStepQueue reports a Job step of a launcher that has no queue.
var ErrNoStepQueue = errors.New("the step has no queue")

type Launcher struct {
	ws        *workspaces.Service
	runs      *runs.Service
	followUps *followups.Service
	queue     *dispatch.Queue
	chains    StepChains
}

func NewLauncher(ws *workspaces.Service, rs *runs.Service) *Launcher {
	return &Launcher{ws: ws, runs: rs}
}

// WithFollowUps sets the follow-up service that replay reads.
func (l *Launcher) WithFollowUps(f *followups.Service) *Launcher {
	l.followUps = f
	return l
}

// StepChains checks the call of a job from a Job step. *chains.Service
// satisfies it.
type StepChains interface {
	StepCall(ctx context.Context, o chains.StepCallOpts) (*chains.StepCall, error)
}

// WithSteps wires the queue and the chain service that a Job step uses.
func (l *Launcher) WithSteps(q *dispatch.Queue, c StepChains) *Launcher {
	l.queue, l.chains = q, c
	return l
}

// FromRun rebuilds the launch options of prev from its current job file: the
// prompt with trigger vars and inputs applied, the working dir, the env, the
// model, the session knobs, the memory, and the kit. The trigger capture and
// the conversation key carry over. The child of a Prompt step gets the prompt
// of its step, with the values of the rows of its parent.
func (l *Launcher) FromRun(ctx context.Context, prev *runs.Run, reason runs.RunReason) (runs.LaunchOpts, error) {
	j, err := l.jobOf(ctx, prev)
	if err != nil {
		return runs.LaunchOpts{}, err
	}
	if prev.Role == runs.RoleStep {
		return l.stepChild(ctx, prev, j, reason)
	}
	wsPath := l.wsPath(ctx, prev.Workspace)
	extra := map[string]string{}
	if prev.Trigger != nil {
		for k, v := range prev.Trigger.Vars {
			extra[k] = v
		}
	}
	for k, v := range prev.Inputs {
		extra[k] = v
	}
	prompt := job.ExpandPrompt(j.Prompt, j.Dir, wsPath, extra)
	if prev.Trigger != nil && prev.Trigger.Batch != nil && !strings.Contains(j.Prompt, "{{events}}") {
		// A rerun of a batch run gets the same events and events file.
		prompt = strings.TrimSpace(prompt + "\n\n" + dispatch.BatchBlock(prev.Trigger.Vars))
	}
	lopts := runs.LaunchOpts{
		CreateOpts: runs.CreateOpts{
			WorkspaceID: prev.Workspace, JobID: prev.JobID, JobName: prev.JobName, Kind: prev.Kind,
			Reason: reason, Harness: prev.Harness,
			PromptPreview:   prompt,
			Inputs:          prev.Inputs,
			Trigger:         prev.Trigger,
			ConversationKey: prev.ConversationKey,
			ConversationID:  prev.ConversationID,
			BackupFor:       prev.BackupFor,
		},
		Prompt: prompt,
	}
	kit := l.ws.OwnerKit(ctx, prev.Workspace, prev.JobName)
	d := j.LaunchDefaultsOn(kit, prev.Harness)
	lopts.WorkingDir = d.WorkingDir
	lopts.Env, lopts.FolderEnv = d.Env, d.FolderEnv
	lopts.Model, lopts.Effort = d.Model, d.Effort
	lopts.IfRunning = d.IfRunning
	lopts.MaxDurationMS, lopts.IdleTimeoutMS, lopts.KeepAliveMS, lopts.NudgeMS = d.MaxDurationMS, d.IdleTimeoutMS, d.KeepAliveMS, d.NudgeMS
	// A replay or retry honors the document runtime (Part J): a job that says
	// runtime: tui reopens the pane instead of silently flipping to the wire.
	lopts.Runtime = j.Runtime
	if wsPath != "" {
		lopts.Memory = runs.NewMemoryLaunch(j, wsPath)
	}
	lopts.StateDecl = j.State
	lopts.Kit = kit
	lopts.JobSkills = j.Skills
	lopts.JobConnectors, lopts.JobSend = j.Connectors, j.ConnectorSend
	if prev.FollowUpID != "" && prev.Reason == runs.ReasonFollowUp {
		var text string
		if l.followUps != nil {
			f, err := l.followUps.Get(ctx, prev.FollowUpID)
			if err != nil {
				return runs.LaunchOpts{}, fmt.Errorf("follow-up %s: %w", prev.FollowUpID, err)
			}
			text = f.Text
		} else {
			var err error
			text, err = l.runs.FollowUpText(ctx, prev.FollowUpID)
			if err != nil {
				return runs.LaunchOpts{}, fmt.Errorf("follow-up %s: %w", prev.FollowUpID, err)
			}
		}
		lopts.Wake = &runs.WakeOpts{Message: text}
		lopts.FollowUpID = prev.FollowUpID
	}
	return lopts, nil
}

// Resume continues the vendor session of prevID with o.Prompt.
func (l *Launcher) Resume(ctx context.Context, prevID string, o runs.ResumeOpts) (*runs.Run, error) {
	prev, err := l.runs.Get(ctx, prevID)
	if err != nil {
		return nil, err
	}
	base, err := l.FromRun(ctx, prev, o.Reason)
	if err != nil {
		return nil, err
	}
	return l.runs.Resume(ctx, prevID, base, o)
}

// Fresh starts a new run of the job of prevID with o.Prompt and no session.
func (l *Launcher) Fresh(ctx context.Context, prevID string, o runs.ResumeOpts) (*runs.Run, error) {
	prev, err := l.runs.Get(ctx, prevID)
	if err != nil {
		return nil, err
	}
	lopts, err := l.FromRun(ctx, prev, o.Reason)
	if err != nil {
		return nil, err
	}
	lopts.PreviousRunID = prev.ID
	lopts.ResumeAttempts = prev.ResumeAttempts
	lopts.ConversationID = prev.ConversationID
	lopts.Prompt, lopts.PromptPreview = o.Prompt, o.Prompt
	lopts.TraceID, lopts.HopID, lopts.ChainPath = cmp.Or(o.TraceID, lopts.TraceID), o.HopID, o.Path
	lopts.BypassOverlap = true
	run, _, err := l.runs.CreateAndLaunch(ctx, lopts)
	return run, err
}

// PromptStep starts the child run of a try of a Prompt step: the owner agent
// with the prompt of the step, in a child run of the parent.
func (l *Launcher) PromptStep(ctx context.Context, sl runs.StepLaunch) (*runs.Run, error) {
	j, err := l.jobOf(ctx, sl.Parent)
	if err != nil {
		return nil, err
	}
	lopts, err := l.stepLaunch(ctx, sl.Parent, j, sl.Step, sl.StepInputs, sl.Values, "")
	if err != nil {
		return nil, err
	}
	run, _, err := l.runs.CreateAndLaunch(ctx, lopts)
	return run, err
}

// JobStep queues the run of the job that a Job step calls. The called job
// runs as its own owner agent, in the chain of the parent run, and starts
// when the queue takes its row. It gives the id of the queue row.
func (l *Launcher) JobStep(ctx context.Context, sl runs.StepLaunch) (string, error) {
	if l.queue == nil || l.chains == nil {
		return "", ErrNoStepQueue
	}
	parent, st := sl.Parent, sl.Step
	ref := job.ResolveStepRef(parent.JobName, st.Job)
	row, err := l.ws.JobByName(ctx, parent.Workspace, ref)
	switch {
	case errors.Is(err, sql.ErrNoRows), err == nil && row.Kind == "agent":
		return "", fmt.Errorf("job %s is gone", ref)
	case err != nil:
		return "", err
	}
	target, err := l.ws.Load(ctx, *row)
	if err != nil || target == nil {
		return "", fmt.Errorf("job %s does not parse: %w", ref, err)
	}
	if target.Disabled {
		return "", fmt.Errorf("job %s is paused", ref)
	}
	filled := target.Fill(nil, nil, sl.StepInputs)
	if msg := filled.Problem(target.InputList(false)); msg != "" {
		return "", errors.New(msg)
	}
	call, err := l.chains.StepCall(ctx, chains.StepCallOpts{ParentRunID: parent.ID, Target: *row})
	if err != nil {
		return "", err
	}
	text := filled.Text()
	prompt := ""
	if !target.IsSteps() {
		prompt = job.ExpandPrompt(target.Prompt, target.Dir, l.wsPath(ctx, parent.Workspace), text)
	}
	item := dispatch.QueueItem{
		Connector: dispatch.ConnectorStep, WorkspaceID: parent.Workspace, JobID: row.ID, JobName: row.Name, Kind: dispatch.KindJob,
		TraceID: call.TraceID, Inputs: text,
		Launch: &dispatch.LaunchRequest{
			Reason: string(runs.ReasonStep), Prompt: prompt, Inputs: text, ChainPath: call.Path, Routed: true,
			ParentRunID: parent.ID, ParentStepID: st.ID,
		},
	}
	if err := l.queue.Enqueue(ctx, &item); err != nil {
		return "", err
	}
	return item.ID, nil
}

// JobStepState reads the queue row of a called job.
func (l *Launcher) JobStepState(ctx context.Context, queueID string) (dispatch.QueueState, error) {
	return l.queue.State(ctx, queueID)
}

// CancelJobStep cancels the queue row of a called job.
func (l *Launcher) CancelJobStep(ctx context.Context, queueID string) error {
	return l.queue.Cancel(ctx, queueID)
}

// stepPrompt is the prompt of a Prompt step: the text of the step, or the
// file that it names in the job folder, with the values of the try.
func stepPrompt(j *job.Job, st job.Step, wsPath string, inputs map[string]any, values job.CommandValues) (string, error) {
	text := st.Prompt
	if st.PromptFile != "" {
		b, err := os.ReadFile(j.ExpandPath(st.PromptFile))
		if err != nil {
			return "", fmt.Errorf("prompt_file %s: not found", st.PromptFile)
		}
		text = string(b)
	}
	return job.RenderPrompt(text, job.PromptValues{StepInputs: inputs, Values: values, JobDir: j.Dir, WorkspaceDir: wsPath})
}

// RetryFromStep starts a new run of the job of prevID at stepID, with the
// current job file. An empty stepID is the step that failed.
func (l *Launcher) RetryFromStep(ctx context.Context, prevID, stepID string) (*runs.Run, error) {
	prev, err := l.runs.Get(ctx, prevID)
	if err != nil {
		return nil, err
	}
	base, err := l.FromRun(ctx, prev, runs.ReasonRetry)
	if err != nil {
		return nil, err
	}
	return l.runs.RetryFrom(ctx, prev, stepID, base)
}

// stepChild is FromRun for the child of a Prompt step: the launch of the step
// of the current job file, with the values of the rows of the parent. The run
// keeps its link to the parent, the outputs of its launch, and its runtime.
func (l *Launcher) stepChild(ctx context.Context, prev *runs.Run, j *job.Job, reason runs.RunReason) (runs.LaunchOpts, error) {
	parent, err := l.runs.Get(ctx, prev.ParentRunID)
	if err != nil {
		return runs.LaunchOpts{}, err
	}
	stepID, _ := job.SplitItemStepID(prev.ParentStepID)
	st, _, ok := j.Steps.Find(stepID)
	if !ok || st.Type() != job.StepPrompt {
		return runs.LaunchOpts{}, fmt.Errorf("%w: the job has no prompt step %s", ErrJobMissing, prev.ParentStepID)
	}
	st.ID = prev.ParentStepID
	rows, err := l.runs.RunSteps(ctx, parent.ID)
	if err != nil {
		return runs.LaunchOpts{}, err
	}
	values := runs.StepScope(parent, j.Steps, rows, st.ID)
	inputs, err := st.InputValues(job.StdinValues{Inputs: parent.Inputs, Declared: j.Inputs, Steps: values.Steps, Run: values.Run, Item: values.Item})
	if err != nil {
		return runs.LaunchOpts{}, err
	}
	lopts, err := l.stepLaunch(ctx, parent, j, st, inputs, values, prev.Runtime)
	if err != nil {
		return runs.LaunchOpts{}, err
	}
	lopts.Reason = reason
	lopts.Outputs = prev.OutputSpec
	if lopts.Outputs == nil {
		lopts.Outputs = job.Outputs{}
	}
	return lopts, nil
}

// stepLaunch builds the launch of a child run of the Prompt step st of the
// parent run: the prompt of the step with its values, the kit of the owner
// agent, and the link to the parent. runtime is the runtime of an earlier
// child run; empty lets the launch choose.
func (l *Launcher) stepLaunch(ctx context.Context, parent *runs.Run, j *job.Job, st job.Step, inputs map[string]any, values job.CommandValues, runtime string) (runs.LaunchOpts, error) {
	wsPath := l.wsPath(ctx, parent.Workspace)
	prompt, err := stepPrompt(j, st, wsPath, inputs, values)
	if err != nil {
		return runs.LaunchOpts{}, err
	}
	kit := l.ws.OwnerKit(ctx, parent.Workspace, parent.JobName)
	c := j.StepChoice(kit, st)
	d := j.LaunchDefaultsOn(kit, c.Harness)
	maxMS := d.MaxDurationMS
	if td := st.TimeoutD(); td > 0 {
		maxMS = td.Milliseconds()
	}
	outputs := st.Outputs
	if outputs == nil {
		// A nil contract makes the launch read the outputs of the job.
		outputs = job.Outputs{}
	}
	var path []string
	if turn, err := l.runs.Turn(ctx, parent.ID, parent.TurnCount); err == nil {
		path = turn.Path
	}
	return runs.LaunchOpts{
		CreateOpts: runs.CreateOpts{
			WorkspaceID: parent.Workspace, JobID: parent.JobID, JobName: parent.JobName, Kind: runs.KindJob,
			Role: runs.RoleStep, Reason: runs.ReasonStep, Harness: c.Harness, Model: c.Model,
			PromptPreview: prompt, Inputs: parent.Inputs,
			ParentRunID: parent.ID, ParentStepID: st.ID, Outputs: outputs,
			TraceID: parent.TraceID, ChainPath: path, Runtime: runtime,
			MaxDurationMS: maxMS, IdleTimeoutMS: d.IdleTimeoutMS, NudgeMS: d.NudgeMS,
			WorkingDir: d.WorkingDir, FolderEnv: d.FolderEnv,
		},
		Prompt: prompt, Env: d.Env, Effort: c.Effort,
		Memory: runs.NewMemoryLaunch(j, wsPath), StateDecl: j.State, Kit: kit,
		JobSkills: j.Skills, JobConnectors: j.Connectors, JobSend: j.ConnectorSend,
		// The parent is a live run of the same job.
		BypassOverlap: true,
	}, nil
}

// jobOf loads the current job file of prev.
func (l *Launcher) jobOf(ctx context.Context, prev *runs.Run) (*job.Job, error) {
	row, err := l.jobRow(ctx, prev)
	if err != nil {
		return nil, err
	}
	j, err := l.ws.Load(ctx, row)
	if err != nil || j == nil {
		return nil, fmt.Errorf("%w: %s", ErrJobMissing, prev.JobName)
	}
	return j, nil
}

// wsPath is the folder of a workspace on this machine, or empty.
func (l *Launcher) wsPath(ctx context.Context, workspaceID string) string {
	if ws, err := l.ws.Get(ctx, workspaceID); err == nil {
		return ws.Path
	}
	return ""
}

// jobRow resolves the markdown that produced prev: JOB.md for a job run,
// AGENT.md for an agent run.
func (l *Launcher) jobRow(ctx context.Context, prev *runs.Run) (workspaces.JobRow, error) {
	row, err := l.ws.JobByID(ctx, prev.JobID)
	if err != nil {
		return workspaces.JobRow{}, err
	}
	if row == nil || row.RetiredAt != "" {
		return workspaces.JobRow{}, fmt.Errorf("%w: %s", ErrJobMissing, prev.JobName)
	}
	return *row, nil
}
