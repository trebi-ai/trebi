package runs

import (
	"cmp"
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"

	"github.com/trebi-ai/trebi/internal/job"
)

var (
	// ErrStepNotDone is a retry from a step when a step before it has no
	// result in the run.
	ErrStepNotDone = errors.New("runs: an earlier step has no result in that run")
	// ErrRunLive is a retry of a run that has not ended.
	ErrRunLive = errors.New("runs: the run has not ended")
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
// fromRunID into newRunID. A copy has try 0 and the status copied. It keeps
// the outputs, the exit code and the times of its row. It writes no bus row:
// run.created of the new run covers it.
func (s *Service) copySeedRows(ctx context.Context, newRunID, fromRunID string, plan StepRunPlan) error {
	rows, err := s.RunSteps(ctx, fromRunID)
	if err != nil {
		return err
	}
	before := stepsBefore(plan.Steps, plan.StartAt)
	latest := latestRows(rows)
	if err := seedErr(before, latest); err != nil {
		return err
	}
	return s.st.WithTx(ctx, func(tx *sql.Tx) error {
		for i, st := range before {
			row := latest[st.ID]
			row.RunID, row.Try, row.Index, row.Status = newRunID, 0, i, StepCopied
			row.CopiedFrom, row.session = fromRunID, ""
			if err := insertStepTx(ctx, tx, row); err != nil {
				return fmt.Errorf("copy step %s of run %s: %w", st.ID, fromRunID, err)
			}
		}
		return nil
	})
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
// ErrStepNotDone, which names the first step that cannot.
func SeedErr(steps job.Steps, start string, rows []RunStep) error {
	return seedErr(stepsBefore(steps, start), latestRows(rows))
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
