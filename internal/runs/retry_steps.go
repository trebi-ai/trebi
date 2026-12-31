package runs

import (
	"cmp"
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"reflect"

	"github.com/trebi-ai/trebi/internal/job"
)

var (
	// ErrStepNotDone is a retry from a step when a step before it has no
	// result in the run.
	ErrStepNotDone = errors.New("runs: an earlier step has no result in that run")
	// ErrRunLive is a retry of a run that has not ended.
	ErrRunLive = errors.New("runs: the run has not ended")
	// ErrStepInLoop is a retry from a step of a loop.
	ErrStepInLoop = errors.New("runs: the step is in a loop")
	// ErrStepRejected is a retry from a step that a Reject of an earlier step
	// holds.
	ErrStepRejected = errors.New("runs: an earlier step was rejected")
)

// stepRejectedError is ErrStepRejected with the number of the rejected step.
type stepRejectedError int

func (e stepRejectedError) Error() string {
	return fmt.Sprintf("Step %d was rejected. Start again from step %[1]d to ask again.", int(e))
}

func (stepRejectedError) Unwrap() error { return ErrStepRejected }

// stepInLoopError is ErrStepInLoop with the step and its loop.
type stepInLoopError struct{ step, loop string }

func (e stepInLoopError) Error() string {
	return fmt.Sprintf("Step %s runs for each item of step %s. Start at the loop step %[2]s.", e.step, e.loop)
}

func (stepInLoopError) Unwrap() error { return ErrStepInLoop }

// RetryFrom starts a new run of the job of prev at stepID. An empty stepID
// is that of RetryStep. The new run starts with the final rows of the
// steps before stepID of prev, so it has their outputs. It reads the current
// job file. prev does not change.
func (s *Service) RetryFrom(ctx context.Context, prev *Run, stepID string, base LaunchOpts) (*Run, error) {
	switch {
	case prev.Runtime != RuntimeSteps:
		return nil, ErrNotSteps
	case !prev.Status.IsTerminal():
		return nil, ErrRunLive
	case s.stepSrc == nil:
		return nil, ErrNoSteps
	}
	j, err := s.stepSrc.StepJob(ctx, prev.JobID)
	if err != nil {
		return nil, err
	}
	if !j.IsSteps() || len(j.Steps) == 0 {
		return nil, ErrNoSteps
	}
	rows, err := s.RunSteps(ctx, prev.ID)
	if err != nil {
		return nil, err
	}
	if stepID == "" {
		// A run that no step failed, but the outputs check ended, starts
		// again at its first step.
		if stepID, _ = RetryStep(j.Steps, rows); stepID == "" && prev.EndReason == EndOutput {
			stepID = j.Steps[0].ID
		}
	}
	plain, _ := job.SplitItemStepID(stepID)
	if _, loop, ok := j.Steps.Find(plain); ok && loop.ID != "" {
		return nil, stepInLoopError{plain, loop.ID}
	}
	if _, _, ok := j.Steps.Get(stepID); !ok {
		return nil, fmt.Errorf("%w: %s", ErrStepUnknown, cmp.Or(stepID, "none"))
	}
	if err := SeedErr(j.Steps, stepID, rows); err != nil {
		return nil, err
	}
	before, latest := stepsBefore(j.Steps, stepID), latestRows(rows)
	start := j.Steps[len(before)]
	for i, st := range before {
		if latest[st.ID].rejected() && !start.HandlesAnswer(st.ID) {
			return nil, stepRejectedError(i + 1)
		}
	}
	base.Reason, base.PreviousRunID, base.FromStep = ReasonRetry, prev.ID, stepID
	base.Steps = &StepPlan{StartAt: stepID, SeedRunID: prev.ID}
	base.Inputs, base.Trigger, base.TraceID = prev.Inputs, prev.Trigger, prev.TraceID
	base.BypassOverlap = true
	run, _, err := s.CreateAndLaunch(ctx, base)
	return run, err
}

// copySeedRows copies the final row of each step before plan.StartAt from
// fromRunID into run, with the rows of seedItems. A copy has try 0 and the
// status copied. It keeps the outputs, the exit code and the times of its row,
// and names the run that ran the step. It writes no bus row: run.created of
// the new run covers it.
func (s *Service) copySeedRows(ctx context.Context, run *Run, fromRunID string, plan StepRunPlan) error {
	rows, err := s.RunSteps(ctx, fromRunID)
	if err != nil {
		return err
	}
	before := stepsBefore(plan.Steps, plan.StartAt)
	latest := latestRows(rows)
	if err := seedErr(before, latest); err != nil {
		return err
	}
	seed := make([]RunStep, len(before))
	for i, st := range before {
		seed[i] = latest[st.ID]
		seed[i].Index = i
	}
	seed = append(seed, s.seedItems(ctx, run, plan, seed, rows)...)
	return s.st.WithTx(ctx, func(tx *sql.Tx) error {
		for _, row := range seed {
			row.RunID, row.Try, row.Status = run.ID, 0, StepCopied
			row.CopiedFrom, row.session = cmp.Or(row.CopiedFrom, fromRunID), ""
			if err := insertStepTx(ctx, tx, row); err != nil {
				return fmt.Errorf("copy step %s of run %s: %w", row.StepID, fromRunID, err)
			}
		}
		return nil
	})
}

// seedItems gives the rows that a retry at a loop does not run again: each
// item that ended done or skipped, and the steps of a failed item before its
// failed step. An item counts only when its value did not change. When the old
// loop ended well, all items run again. seed holds the rows before the loop,
// and rows are those of the old run.
func (s *Service) seedItems(ctx context.Context, run *Run, plan StepRunPlan, seed, rows []RunStep) []RunStep {
	loop, index, _ := plan.Steps.Get(plan.StartAt)
	latest := latestRows(rows)
	old, has := latest[loop.ID]
	if loop.Type() != job.StepEach || plan.Test || !has || originStatus(old) == StepOK {
		return nil
	}
	list, err := s.loopItems(ctx, run, loop, StepScope(run, plan.Steps, seed, ""))
	if err != nil {
		return nil // the loop reads the list again and fails with this error
	}
	var out []RunStep
	for i, value := range list[:min(len(list), loop.MaxItems())] {
		item, has := latest[job.ItemStepID(loop.ID, i+1)]
		if !has || item.ItemData == nil || !reflect.DeepEqual(item.ItemData.Value, value) {
			continue
		}
		p := itemPlan(plan, loop, i+1)
		end := p.seedEnd(itemRows(rows, i+1))
		if itemState(item) != "failed" {
			end, item.Index = len(p.Steps), index
			out = append(out, item)
		}
		for at, st := range p.Steps[:end] {
			row, has := latest[st.ID]
			if has {
				row.Index = at
				out = append(out, row)
				continue
			}
			if itemState(item) == "failed" {
				break // a step that is new in the file runs before the ones after it
			}
		}
	}
	return out
}

// seedEnd gives the position of the step where a retry of a failed item goes
// on.
func (p StepRunPlan) seedEnd(rows []RunStep) int {
	latest := latestRows(rows)
	for i, st := range p.Steps {
		if row := latest[st.ID]; row.Status == StepFailed && row.EndReason == StepEndLogin {
			return i
		}
	}
	if id, failed := RetryStep(p.Steps, rows); failed {
		_, i, _ := p.Steps.Get(id)
		return i
	}
	if _, quiet := p.quietEnd(rows); quiet {
		return 0
	}
	return len(p.Steps)
}

// HelpRunID gives the id of the run that answers the help message about the
// failure of runID. It gives "" when the failure woke no agent, or when that
// run did not start.
func (s *Service) HelpRunID(ctx context.Context, runID string) (string, error) {
	read := func(q, arg string) (string, error) {
		var v sql.NullString
		err := s.st.DB().QueryRowContext(ctx, q, arg).Scan(&v)
		if errors.Is(err, sql.ErrNoRows) {
			return "", nil
		}
		return v.String, err
	}
	detail, err := read(`SELECT detail_json FROM run_events WHERE run_id=? AND kind='failure_routed' ORDER BY id DESC LIMIT 1`, runID)
	if err != nil || detail == "" {
		return "", err
	}
	var d struct {
		QueueID string `json:"queue_id"`
	}
	if json.Unmarshal([]byte(detail), &d) != nil || d.QueueID == "" {
		return "", nil
	}
	return read(`SELECT id FROM runs WHERE queue_id=? ORDER BY started_at DESC, id DESC LIMIT 1`, d.QueueID)
}

// FailedRunForQueue gives the run whose failure_routed event holds queueID:
// the failed run that woke the agent of that queue row. It gives "" when
// there is none. It is the reverse of HelpRunID.
func (s *Service) FailedRunForQueue(ctx context.Context, queueID string) (string, error) {
	if queueID == "" {
		return "", nil
	}
	// AddEvent stores the detail as compact JSON, so the key and the value are one text.
	var runID string
	err := s.st.DB().QueryRowContext(ctx, `SELECT run_id FROM run_events WHERE kind='failure_routed' AND detail_json LIKE ?
		ORDER BY id DESC LIMIT 1`, `%"queue_id":"`+queueID+`"%`).Scan(&runID)
	if errors.Is(err, sql.ErrNoRows) {
		return "", nil
	}
	return runID, err
}

// SeedErr reports whether rows can start a new run of steps at start: each
// step before it has a final row, or failed and goes on. Else it is
// ErrStepNotDone, which names the first step that cannot. A start such as
// cause@3 also needs the steps before it in item 3.
func SeedErr(steps job.Steps, start string, rows []RunStep) error {
	latest := latestRows(rows)
	loop, item := loopOf(steps, start)
	if item == 0 {
		return seedErr(stepsBefore(steps, start), latest)
	}
	return errors.Join(seedErr(stepsBefore(steps, loop.ID), latest), seedErr(stepsBefore(itemPlan(StepRunPlan{}, loop, item).Steps, start), latest))
}

// stepsBefore gives the steps of the plan before start.
func stepsBefore(steps job.Steps, start string) job.Steps {
	_, at, _ := steps.Get(start)
	return steps[:at]
}

// seedErr is nil when each step of plan has a final row in latest: a step
// that ended, or a step that failed and goes on. Else ErrStepNotDone names
// the first step that has none.
func seedErr(plan job.Steps, latest map[string]RunStep) error {
	for _, st := range plan {
		row, has := latest[st.ID]
		if !has || !stepFinal(row) || (row.Status == StepFailed && st.OnFail != job.OnFailContinue) {
			return fmt.Errorf("%w: step %s", ErrStepNotDone, st.ID)
		}
	}
	return nil
}

// originStatus is the status that an if: expression reads for a row. A
// copied row gives the status of the row it copies, so that steps.<id>.status
// keeps its value in a run that starts at a later step.
func originStatus(r RunStep) StepStatus {
	if r.CopiedFrom == "" {
		return r.Status
	}
	switch r.EndReason {
	case StepEndIf, StepEndNoMatch, StepEndBypass:
		return StepSkipped
	case StepEndAnswered, StepEndRejected, StepEndNoAnswer, StepEndNoItems:
		return StepOK
	case StepEndExit:
		// A step with a child run has no exit code.
		if r.ExitCode == nil || *r.ExitCode == 0 {
			return StepOK
		}
	}
	return StepFailed
}
