package runs

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"maps"
	"time"

	"github.com/trebi-ai/trebi/internal/job"
	"github.com/trebi-ai/trebi/internal/pricing"
	"github.com/trebi-ai/trebi/internal/stepexec"
	"github.com/trebi-ai/trebi/internal/store"
)

// StepLaunch is what a try of a Prompt step gives the launch of its child
// run: the parent run, the step, the inputs of the step, and the values of
// the workflow that its prompt reads.
type StepLaunch struct {
	Parent     *Run
	Step       job.Step
	Try        int
	StepInputs map[string]any
	Values     job.CommandValues
}

// StepChildren starts the child run of a try of a Prompt step. It gives the
// run, or an error when the child did not start. *launch.Launcher satisfies
// it.
type StepChildren interface {
	PromptStep(ctx context.Context, sl StepLaunch) (*Run, error)
}

// SetStepChildren wires the launcher of the child runs of Prompt steps.
func (s *Service) SetStepChildren(c StepChildren) { s.children = c }

// Texts of the child of a Prompt step (D6: plain words).
const (
	errNoStepChildren  = "the step has no launcher"
	stepChildKillText  = "Trebi stopped the prompt run"
	stepChildEndedText = "The prompt run ended: "
)

// StepScope gives the values that the prompt and the inputs of a step of run
// read: the outputs of the steps that ended, with their status and their
// exit, as the rows hold them.
func StepScope(run *Run, rows []RunStep) job.CommandValues {
	v := job.CommandValues{Inputs: run.Inputs, Steps: map[string]map[string]any{},
		Run: map[string]string{"id": run.ID, "date": run.StartedAt.Local().Format(time.DateOnly), "job": run.JobName}}
	for _, row := range rows {
		st := v.Steps[row.StepID]
		if st == nil {
			st = map[string]any{}
			v.Steps[row.StepID] = st
		}
		maps.Copy(st, row.Outputs)
		st["status"] = string(originStatus(row))
		if row.ExitCode != nil {
			st["exit"] = *row.ExitCode
		}
	}
	return v
}

// sweepRoles are the roles of the runs that a sweep of the live runs reads:
// the normal runs, the tests of steps, and the child runs of steps. The
// default list leaves the children out.
func sweepRoles() []string { return []string{RoleStep, "", RoleTest} }

// runPromptTry runs one try of a Prompt step: it starts the child run of the
// step, links it to the row, and ends the row from the child. stopped is true
// when ctx ended.
func (r *stepRun) runPromptTry(ctx context.Context, st job.Step, idx, try int, sc stepScope) bool {
	now := time.Now().UTC()
	row := RunStep{RunID: r.run.ID, StepID: st.ID, Try: try, Index: idx, Type: st.Type(), Status: StepRunning, StartedAt: now}
	if r.svc.children == nil {
		return r.spawnFail(ctx, row, stepSpawnText+errNoStepChildren, false)
	}
	inputs, err := st.InputValues(job.StdinValues{Inputs: r.run.Inputs, Declared: r.plan.Inputs, Steps: sc.Steps, Run: sc.Run})
	if err != nil {
		return r.spawnFail(ctx, row, stepSpawnText+err.Error(), false)
	}
	started := stepEvent("run.step.started", r.run, row,
		map[string]string{"type": string(row.Type), "job_id": r.run.JobID, "workspace": r.run.Workspace})
	if r.write(ctx, row, false, started) {
		return true
	}
	sl := StepLaunch{Parent: r.run, Step: st, Try: try, StepInputs: inputs, Values: job.CommandValues{Inputs: r.run.Inputs, Steps: sc.Steps, Run: sc.Run}}
	child, err := r.svc.children.PromptStep(ctx, sl)
	if child != nil {
		// The link outlives ctx: a stop kills the child, and the next daemon reads it.
		row.ChildRunID = child.ID
		if r.linkChild(context.WithoutCancel(ctx), row) {
			return true
		}
	}
	switch {
	case ctx.Err() != nil:
		return true // a stop or a detach: the row is theirs
	case err != nil:
		// A child that stays live has no step left to end it.
		if child != nil {
			r.killChild(context.WithoutCancel(ctx), child.ID)
		}
		return r.spawnFail(ctx, row, stepSpawnText+err.Error(), true)
	}
	return r.followChild(ctx, st, row)
}

// killChild stops the child run of a step when it is live. A child that ended
// stays as it is.
func (r *stepRun) killChild(ctx context.Context, childID string) {
	if err := r.svc.Kill(ctx, childID); err != nil && !errors.Is(err, sql.ErrNoRows) {
		r.svc.log.Warn("kill the child of a step", "run_id", r.run.ID, "child", childID, "err", err)
	}
}

// linkChild writes the child of a running row to the store and tells the bus.
// It gives true when the write failed and the loop ended.
func (r *stepRun) linkChild(ctx context.Context, row RunStep) bool {
	if err := r.svc.setStepChild(ctx, row.RunID, row.StepID, row.Try, row.ChildRunID); err != nil {
		r.failRun(ctx, fmt.Errorf("link the child of step %s try %d: %w", row.StepID, row.Try, err))
		return true
	}
	if _, err := r.svc.st.Append(ctx, stepEvent("step.child_started", r.run, row, map[string]string{"child_run_id": row.ChildRunID})); err != nil {
		r.svc.log.Warn("step child started", "run_id", r.run.ID, "step", row.StepID, "err", err)
	}
	return false
}

// followChild waits for the child of a running row of a Prompt step and ends
// the row from it. The time limit of the step counts from the start of the
// try. stopped is true when ctx ended.
func (r *stepRun) followChild(ctx context.Context, st job.Step, row RunStep) bool {
	var deadline time.Time
	if d := st.TimeoutD(); d > 0 {
		deadline = row.StartedAt.Add(d)
	}
	child, end := r.waitChild(ctx, row.ChildRunID, deadline)
	if child == nil && end == "" {
		return true
	}
	return r.endChildRow(ctx, st, row, child, end)
}

// waitChild waits for the end of the child run of a try. It reads the child
// at once: a short child can end before the wait starts. Then it wakes when
// the child ends, at the deadline, or when ctx ends, and reads the child
// again. A child that ended returns. A parked child keeps the wait. At the
// deadline it kills the child and gives a timeout. When ctx ends it gives no
// child and no end: the row is the stop's, or the next daemon reads it.
func (r *stepRun) waitChild(ctx context.Context, childID string, deadline time.Time) (*Run, StepEnd) {
	select {
	case <-r.childDone:
	default: // a signal that came before this wait
	}
	var timeout <-chan time.Time
	if !deadline.IsZero() {
		timer := time.NewTimer(time.Until(deadline))
		defer timer.Stop()
		timeout = timer.C
	}
	for {
		child, err := r.svc.Get(ctx, childID)
		var retry <-chan time.Time
		switch {
		case errors.Is(err, sql.ErrNoRows):
			return &Run{ID: childID, Status: StatusFailed, EndReason: EndSessionGone}, ""
		case err != nil:
			// The read failed: the end of the child can come with no signal, so read again soon.
			if ctx.Err() == nil {
				r.svc.log.Warn("read the child of a step", "run_id", r.run.ID, "child", childID, "err", err)
				timer := time.NewTimer(stepTail)
				defer timer.Stop()
				retry = timer.C
			}
		case child.Status != StatusParked && child.Status.IsTerminal():
			return child, ""
		}
		select {
		case <-ctx.Done():
			return nil, ""
		case <-timeout:
			r.killChild(context.WithoutCancel(ctx), childID)
			return nil, StepEndTimeout
		case <-r.childDone:
		case <-retry:
		}
	}
}

// childResult is the result of a try of a Prompt step from the end of its
// child run. text is the error of the row; a failed outputs check takes its
// text from the child.
func childResult(child *Run) (StepStatus, StepEnd, map[string]any, string) {
	switch {
	case child.Status == StatusComplete && (child.OutputsState == OutputsValid || child.OutputsState == OutputsNone):
		return StepOK, StepEndExit, child.Outputs, ""
	case child.Status == StatusFailed && child.EndReason == EndOutput:
		return StepFailed, StepEndOutput, nil, ""
	case child.Status == StatusExited && child.EndReason == EndKill:
		return StepFailed, StepEndKill, nil, stepChildKillText
	default:
		return StepFailed, StepEndChild, nil, stepChildEndedText + string(child.EndReason) + "."
	}
}

// endChildRow ends the row of a try of a Prompt step from its child run, or
// from the time limit of the step, which killed the child.
func (r *stepRun) endChildRow(ctx context.Context, st job.Step, row RunStep, child *Run, end StepEnd) bool {
	now := time.Now().UTC()
	if child != nil && child.EndedAt != nil {
		now = *child.EndedAt
	}
	row.EndedAt, row.DurationMS = &now, max(now.Sub(row.StartedAt).Milliseconds(), 0)
	if end != "" {
		row.Status, row.EndReason, row.Error = StepFailed, end, stepTimeText
	} else {
		row.Status, row.EndReason, row.Outputs, row.Error = childResult(child)
		if row.EndReason == StepEndOutput {
			row.Error = outputsFailText(r.svc.lastOutputsProblems(ctx, child.ID))
		}
	}
	if at, ok := retryAt(st, row, stepexec.Result{}, "", now); ok {
		row.RetryAt = &at
	}
	return r.write(ctx, row, true, stepEndedEvent(r.run, row))
}

// recoverChild settles a running row of a Prompt step that a restart found.
// A row with no child gets the child that the store has for its try. A child
// that ended gives the result at once; a live child keeps the wait. A row
// with no child is lost, as a command that a restart lost.
func (r *stepRun) recoverChild(ctx context.Context, st job.Step, row RunStep) {
	if row.ChildRunID == "" {
		id, ok := r.svc.findChild(ctx, row)
		if !ok {
			r.svc.endLostTry(ctx, r, row)
			return
		}
		row.ChildRunID = id
		if err := r.svc.setStepChild(ctx, row.RunID, row.StepID, row.Try, id); err != nil {
			r.svc.log.Warn("link the child of a step", "run_id", row.RunID, "step", row.StepID, "err", err)
		}
	}
	if child, err := r.svc.Get(ctx, row.ChildRunID); err == nil && child.Status != StatusParked && child.Status.IsTerminal() {
		r.endChildRow(ctx, st, row, child, "")
		return
	}
	r.resume = &row
}

// findChild gives the newest child run of a try of a Prompt step that the
// store has: it has the parent and the step of the row, and it started at or
// after the row.
func (s *Service) findChild(ctx context.Context, row RunStep) (string, bool) {
	rows, err := s.st.DB().QueryContext(ctx, `SELECT id, started_at FROM runs WHERE parent_run_id = ? AND parent_step_id = ?`,
		row.RunID, row.StepID)
	if err != nil {
		s.log.Warn("find the child of a step", "run_id", row.RunID, "step", row.StepID, "err", err)
		return "", false
	}
	defer rows.Close() //nolint:errcheck // read-only rows
	var id string
	var newest time.Time
	for rows.Next() {
		var cand, started string
		if err := rows.Scan(&cand, &started); err != nil {
			return "", false
		}
		at := store.ParseTS(started)
		if at.Before(row.StartedAt) {
			continue
		}
		if newest.IsZero() || at.After(newest) || (at.Equal(newest) && cand > id) {
			id, newest = cand, at
		}
	}
	return id, id != ""
}

// childEnded wakes the loop of the parent of a child run that ended. A run
// that is not a child, or that did not end, wakes nobody. With no live loop
// it does nothing: a restart reads the child.
func (s *Service) childEnded(ctx context.Context, runID string) {
	var parent, status string
	if err := s.st.DB().QueryRowContext(ctx, `SELECT COALESCE(parent_run_id,''), status FROM runs WHERE id = ?`, runID).Scan(&parent, &status); err != nil {
		return
	}
	if parent == "" || !Status(status).IsTerminal() {
		return
	}
	s.mu.RLock()
	r := s.stepRuns[parent]
	s.mu.RUnlock()
	if r == nil {
		return
	}
	select {
	case r.childDone <- struct{}{}:
	default:
	}
}

// stepCost sums the cost of the child runs of a steps run. The cost stays on
// the child rows; the parent shows the sum when a client reads it.
func (s *Service) stepCost(ctx context.Context, runID string) (float64, error) {
	rows, err := s.st.DB().QueryContext(ctx, `SELECT COALESCE(tokens_input,0), COALESCE(tokens_output,0), COALESCE(tokens_cache_read,0),
		COALESCE(tokens_cache_creation,0), COALESCE(tokens_model,''), COALESCE(tokens_cost_usd,0)
		FROM runs WHERE parent_run_id = ? AND role = ?`, runID, RoleStep)
	if err != nil {
		return 0, err
	}
	defer rows.Close() //nolint:errcheck // read-only rows
	var sum float64
	for rows.Next() {
		var t pricing.TokenUsage
		if err := rows.Scan(&t.Input, &t.Output, &t.CacheRead, &t.CacheCreation, &t.Model, &t.HarnessUSD); err != nil {
			return 0, err
		}
		t.ApplyRates()
		sum += t.CostUSD
	}
	return sum, rows.Err()
}
