package runs

import (
	"context"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"strings"

	"github.com/trebi-ai/trebi/internal/job"
	"github.com/trebi-ai/trebi/internal/secrets"
	"github.com/trebi-ai/trebi/internal/stepexec"
)

// ActionCall is one call of the action of a step.
type ActionCall struct {
	Run   *Run
	Step  job.Step
	Try   int
	Input map[string]any
	Item  string // the name of the item, for a step of a loop
	// RequestID is the id of the approval request that this call opens. Such
	// a call never does the action.
	RequestID string
	// AfterTimeout says that the try before ended at its time limit.
	AfterTimeout bool
}

// ActionResult is the end of a call that did not fail. Output is one JSON
// object. HeldID is the inbox item of a message that waits for a person.
type ActionResult struct {
	Output        []byte
	NeedsApproval bool
	HeldID        string
	Note          string // the result in the log of the step
}

// ActionError is a failed action. Final means no other try. Login means that
// a person must log in; it is always final.
type ActionError struct {
	Text                   string
	ExitCode               *int
	TimedOut, Final, Login bool
	Refused                *AccessEntry // the connection that the job does not have
}

func (e *ActionError) Error() string { return e.Text }

// StepActions does the actions of connections for steps.
// *stepactions.Service satisfies it.
type StepActions interface {
	// RunAction gives *ActionError for a failed action.
	RunAction(ctx context.Context, c ActionCall) (ActionResult, error)
	// CanRepeat reports whether a second call after a restart does no harm.
	CanRepeat(ctx context.Context, c ActionCall) bool
	// StopAction drops the message of a stopped step that did not go out.
	StopAction(ctx context.Context, c ActionCall)
}

// Texts of an action step.
const (
	actionNoneText     = "this Trebi has no connections"
	actionRejectText   = "A person rejected the action"
	actionLostText     = "Trebi restarted during the action. Look at %s before you retry: the action can be done."
	actionApprovalText = "The action needs an approval again."
	actionLogFormat    = "Connection: %s\nAction: %s\nInputs: %s\nResult: %s\n"
	heldSummary        = "Held for a person"
)

// errAskEnded ends the wait for an approval whose call ended with no request.
var errAskEnded = errors.New("runs: the action opened no request")

// SetStepActions wires the service that does the actions of connections.
func (s *Service) SetStepActions(a StepActions) { s.stepAct = a }

// runActionTry runs the try of an action step: it renders the inputs, writes
// the row and does the action. stopped is true when ctx ended.
func (r *stepRun) runActionTry(ctx context.Context, st job.Step, row RunStep, note string) (stopped bool) {
	c, err := r.actionCall(ctx, st, row)
	if err != nil {
		return r.spawnFail(ctx, row, stepSpawnText+err.Error(), false)
	}
	started := stepEvent("run.step.started", r.run, row,
		map[string]string{"type": string(row.Type), "job_id": r.run.JobID, "workspace": r.run.Workspace})
	return r.write(ctx, row, false, started) || r.followAction(ctx, c, row, note)
}

// resumeAction goes on with the action that a restart found in progress.
func (r *stepRun) resumeAction(ctx context.Context, st job.Step, row RunStep) (stopped bool) {
	c, err := r.actionCall(ctx, st, row)
	if err != nil {
		return r.spawnFail(ctx, row, stepSpawnText+err.Error(), true)
	}
	return r.followAction(ctx, c, row, "")
}

// actionCall renders the inputs of a try from the values of the steps before
// it.
func (r *stepRun) actionCall(ctx context.Context, st job.Step, row RunStep) (ActionCall, error) {
	if r.svc.stepAct == nil {
		return ActionCall{}, errors.New(actionNoneText)
	}
	rows, err := r.svc.RunSteps(ctx, r.run.ID)
	if err != nil {
		return ActionCall{}, err
	}
	in, err := st.InputValues(r.stdin(r.scope(rows, st.ID)))
	var item string
	if loop, n := loopOf(r.plan.Steps, st.ID); n > 0 {
		if data := latestRows(rows)[job.ItemStepID(loop.ID, n)].ItemData; data != nil {
			item = data.Label
		}
	}
	return ActionCall{Run: r.run, Step: st, Try: row.Try, Input: in, Item: item,
		AfterTimeout: slices.ContainsFunc(rows, func(b RunStep) bool {
			return b.StepID == st.ID && b.Try == row.Try-1 && b.EndReason == StepEndTimeout
		})}, err
}

// recoverAction decides what a restart does with a running row of an action
// step. An action that can be done already is not done again.
func (r *stepRun) recoverAction(ctx context.Context, st job.Step, row RunStep) {
	if row.Waiting || r.svc.stepAct != nil && r.svc.stepAct.CanRepeat(ctx, ActionCall{Run: r.run, Step: st}) {
		r.resume = &row
		return
	}
	row.final, row.Error = true, fmt.Sprintf(actionLostText, st.Connection)
	r.endRow(ctx, st, row, stepexec.Result{StartedAt: row.StartedAt}, StepEndLost)
}

// followAction does the action of a running row and ends the row. When the
// action needs an approval, it waits for the person first. stopped is true
// when ctx ended.
func (r *stepRun) followAction(ctx context.Context, c ActionCall, row RunStep, note string) (stopped bool) {
	var res ActionResult
	var err error
	if !row.Waiting {
		res, err = r.doAction(ctx, c)
	}
	var forced StepEnd
	if row.Waiting || (err == nil && res.NeedsApproval) {
		res, forced, err = r.approveAction(ctx, c, &row)
	}
	switch {
	case err != nil && ctx.Err() != nil, forced == StepEndKill:
		return true // the end of the run or the next daemon writes the row
	case err == nil && forced == "" && res.NeedsApproval:
		err = &ActionError{Text: actionApprovalText, Final: true}
	}
	done := context.WithoutCancel(ctx) // a stop now does not lose the end of the action
	stopped = r.endAction(done, c, row, note, res, err, forced)
	if row.RequestID != "" && !stopped {
		if err := r.svc.asker.AnswerTaken(done, row.RequestID); err != nil {
			r.svc.log.Warn("mark the answer of a step", "run_id", r.run.ID, "request_id", row.RequestID, "err", err)
		}
	}
	return stopped || ctx.Err() != nil
}

// approveAction waits for the approval of the action, and then does the
// action one time. forced is the end reason when no person approved.
func (r *stepRun) approveAction(ctx context.Context, c ActionCall, row *RunStep) (res ActionResult, forced StepEnd, err error) {
	var opened error
	ans, err := r.askPerson(ctx, row, func(ctx context.Context, requestID string) error {
		ask := c
		ask.RequestID = requestID
		if res, opened = r.svc.stepAct.RunAction(ctx, ask); opened == nil && res.NeedsApproval {
			return nil
		}
		return errAskEnded
	})
	switch {
	case errors.Is(err, errAskEnded) && opened == nil && len(res.Output) == 0:
		res, err = r.doAction(ctx, c) // the action needs no approval now
	case errors.Is(err, errAskEnded):
		err = opened
	case err != nil:
	case ans.State == StepAskCancelled:
		forced = StepEndKill
	case ans.State == StepAskAnswered && ans.Answer == job.AnswerApprove:
		res, err = r.doAction(ctx, c)
	case ans.State == StepAskAnswered:
		row.Error, forced = actionRejectText, StepEndRejected
		if ans.Note != "" {
			row.Error += ": " + ans.Note
		}
	default:
		row.Error, forced = askDismissText, StepEndNoAnswer
		if ans.State == StepAskExpired {
			row.Error = askExpiredText + job.RuleTime(job.DefaultAskTimeout.String())
		}
	}
	return res, forced, err
}

// doAction calls the service. It gives the secrets of the connections to the
// redactor first, because a program can print its own token.
func (r *stepRun) doAction(ctx context.Context, c ActionCall) (ActionResult, error) {
	given, err := r.resolveGiven(ctx)
	if err != nil {
		r.svc.stepAct.StopAction(ctx, c)
		return ActionResult{}, &ActionError{Text: stepSpawnText + err.Error()}
	}
	held := map[string]secrets.Secret{}
	for _, a := range given.actions {
		for k, name := range a.SecretEnv {
			held[name] = secrets.Secret(a.Env[k])
		}
	}
	r.svc.holdRunSecrets(r.run.ID, held)
	return r.svc.stepAct.RunAction(ctx, c)
}

// endAction writes the files of the try and ends its row. The log has the
// names of the inputs, never a value.
func (r *stepRun) endAction(ctx context.Context, c ActionCall, row RunStep, note string, res ActionResult, err error, forced StepEnd) bool {
	end := stepexec.Result{StartedAt: row.StartedAt}
	result := "ok"
	var failed *ActionError
	switch {
	case forced != "":
		row.final, result = true, row.Error
	case errors.As(err, &failed):
		row.final, end.TimedOut, end.Exit = failed.Final || failed.Login, failed.TimedOut, 1
		if failed.Login {
			forced = StepEndLogin
		}
		if failed.ExitCode != nil {
			end.Exit = *failed.ExitCode
		}
		if failed.Refused != nil {
			r.svc.RecordRefused(ctx, r.run.ID, *failed.Refused)
		}
		row.Error = r.svc.clip(r.run.ID, failed.Text, matchCap)
		result = row.Error
	case err != nil:
		return r.spawnFail(ctx, row, stepSpawnText+err.Error(), true)
	case res.HeldID != "":
		row.HeldID, result = res.HeldID, heldSummary
	case res.Note != "":
		result = res.Note
	}
	names := make([]string, 0, len(c.Step.Inputs))
	for _, in := range c.Step.Inputs {
		names = append(names, in.Name)
	}
	if note != "" {
		note += "\n"
	}
	red, files := r.svc.Redactor(r.run.ID), r.paths(row.StepID, row.Try)
	log := red.String(note + fmt.Sprintf(actionLogFormat, c.Step.Connection, c.Step.Action, strings.Join(names, ", "), result))
	out := red.String(string(res.Output))
	werr := errors.Join(os.MkdirAll(filepath.Dir(files.LogPath), 0o700), os.WriteFile(files.LogPath, []byte(log), 0o600), os.WriteFile(files.OutPath, []byte(out), 0o600))
	if parses(c.Step) && len(res.Output) > 0 {
		werr = errors.Join(werr, os.WriteFile(stepTryPath(r.run.ID, row.StepID, row.Try, stepRawSuffix), res.Output, 0o600))
	}
	if werr != nil {
		r.svc.log.Warn("write the files of a step", "run_id", r.run.ID, "step", row.StepID, "err", werr)
	}
	end.LogBytes, end.OutBytes = int64(len(log)), int64(len(out))
	return r.endRow(ctx, c.Step, row, end, forced)
}
