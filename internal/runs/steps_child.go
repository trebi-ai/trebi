package runs

import (
	"cmp"
	"context"
	"database/sql"
	"errors"
	"fmt"
	"maps"
	"slices"
	"time"

	"github.com/trebi-ai/trebi/internal/dispatch"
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

// StepChildren starts the child run of a try of a step. A Prompt step gives
// its run, or an error when the child did not start. A Job step gives the
// queue row of the called job, reads that row, and cancels it.
// *launch.Launcher satisfies it.
type StepChildren interface {
	PromptStep(ctx context.Context, sl StepLaunch) (*Run, error)
	JobStep(ctx context.Context, sl StepLaunch) (string, error)
	JobStepState(ctx context.Context, queueID string) (dispatch.QueueState, error)
	CancelJobStep(ctx context.Context, queueID string) error
}

// SetStepChildren wires the launcher of the child runs of steps.
func (s *Service) SetStepChildren(c StepChildren) { s.children = c }

// Time and texts of the child of a step (D6: plain words). A Job step that
// sets no time limit waits defaultJobStepTimeout. The queue row of a Job step
// is read again on each bus event and at least each stepQueuePoll.
const (
	defaultJobStepTimeout = 10 * time.Minute
	stepQueuePoll         = 5 * time.Second

	errNoStepChildren = "the step has no launcher"
	stepChildKillText = "Trebi stopped the prompt run"
	stepChildEndText  = "The prompt run ended: "
	stepJobKillText   = "Trebi stopped the called job"
	stepJobEndText    = "The called job ended: "
	stepQueueGoneText = "the start of the job was lost"
	stepQueueNoRun    = "the job did not start"
)

// StepScope gives the values that the prompt and the inputs of a step of run
// read: the outputs of the steps that ended, with their status and their
// exit, as the rows hold them. A failed step also gives the outputs of its
// repair. steps are the steps of the plan. The id of a step of a loop, such as
// cause@3, adds the item and the steps of that item under their plain ids.
func StepScope(run *Run, steps job.Steps, rows []RunStep, stepID string) job.CommandValues { //nolint:gocyclo // one branch per kind of row
	loop, item := loopOf(steps, stepID)
	v := job.CommandValues{Inputs: run.Inputs, Steps: map[string]map[string]any{},
		Run: map[string]string{"id": run.ID, "date": run.StartedAt.Local().Format(time.DateOnly), "job": run.JobName}}
	for _, row := range rows {
		id := row.StepID
		if row.Item > 0 {
			var base string
			base, _ = job.SplitItemStepID(id)
			_, _, inLoop := loop.Steps.Get(base)
			switch {
			case row.Item != item || base != loop.ID && !inLoop:
				continue
			case base == loop.ID:
				if row.ItemData != nil {
					v.Item = row.ItemData.Value
				}
				continue
			}
			id = base
		}
		st := v.Steps[id]
		if st == nil {
			st = map[string]any{}
			v.Steps[id] = st
		}
		maps.Copy(st, row.Outputs)
		st["status"] = string(originStatus(row))
		if row.ExitCode != nil {
			st["exit"] = *row.ExitCode
		}
	}
	for _, st := range slices.Concat(steps, loop.Steps) {
		repair, failed := v.Steps[st.ID], v.Steps[st.Repairs]
		if repair["status"] != string(StepOK) || failed["status"] != string(StepFailed) {
			continue
		}
		for k, val := range repair {
			if k != "status" && k != "exit" {
				failed[k] = val
			}
		}
	}
	return v
}

// sweepRoles are the roles of the runs that a sweep of the live runs reads:
// the normal runs, the tests of steps, and the child runs of steps. The
// default list leaves the children out.
func sweepRoles() []string { return []string{RoleStep, "", RoleTest} }

// startChildTry opens the row of a try of a step that runs a child run: a
// Prompt step or a Job step. It gives the row and what the launch of the
// child needs. started is false when the child must not start; then stopped is
// true when ctx ended.
func (r *stepRun) startChildTry(ctx context.Context, st job.Step, idx, try int, sc stepScope) (row RunStep, sl StepLaunch, started, stopped bool) {
	row = RunStep{RunID: r.run.ID, StepID: st.ID, Try: try, Index: idx, Type: st.Type(), Status: StepRunning, StartedAt: time.Now().UTC()}
	if r.svc.children == nil {
		return row, sl, false, r.spawnFail(ctx, row, stepSpawnText+errNoStepChildren, false)
	}
	inputs, err := st.InputValues(r.stdin(sc))
	if err != nil {
		return row, sl, false, r.spawnFail(ctx, row, stepSpawnText+err.Error(), false)
	}
	ev := stepEvent("run.step.started", r.run, row,
		map[string]string{"type": string(row.Type), "job_id": r.run.JobID, "workspace": r.run.Workspace})
	if r.write(ctx, row, false, ev) {
		return row, sl, false, true
	}
	return row, StepLaunch{Parent: r.run, Step: st, Try: try, StepInputs: inputs, Values: sc.CommandValues}, true, false
}

// runPromptTry runs one try of a Prompt step: it starts the child run of the
// step, links it to the row, and ends the row from the child. stopped is true
// when ctx ended.
func (r *stepRun) runPromptTry(ctx context.Context, st job.Step, idx, try int, sc stepScope) bool {
	row, sl, started, stopped := r.startChildTry(ctx, st, idx, try, sc)
	if !started {
		return stopped
	}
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

// runJobTry runs one try of a Job step: it queues the called job, links the
// queue row to the row, and ends the row from the called run. stopped is true
// when ctx ended.
func (r *stepRun) runJobTry(ctx context.Context, st job.Step, idx, try int, sc stepScope) bool {
	row, sl, started, stopped := r.startChildTry(ctx, st, idx, try, sc)
	if !started {
		return stopped
	}
	queueID, err := r.svc.children.JobStep(ctx, sl)
	if err != nil {
		// The call was refused: a launch rule, a chain limit, or an input that does not fit.
		return r.spawnFail(ctx, row, stepSpawnText+err.Error(), true)
	}
	row.ChildQueueID = queueID
	// The link outlives ctx: a stop cancels the queue row, and the next daemon reads it.
	if err := r.svc.setStepQueue(context.WithoutCancel(ctx), row.RunID, row.StepID, row.Try, queueID); err != nil {
		r.failRun(ctx, fmt.Errorf("link the queue row of step %s try %d: %w", row.StepID, row.Try, err))
		return true
	}
	ref := job.ResolveStepRef(r.run.JobName, st.Job)
	if _, err := r.svc.st.Append(ctx, stepEvent("step.job_queued", r.run, row, map[string]string{
		"queue_id": queueID, "job": ref, "owner": job.OwnerOf(ref),
	})); err != nil {
		r.svc.log.Warn("step job queued", "run_id", r.run.ID, "step", st.ID, "err", err)
	}
	return r.followJobChild(ctx, st, &row)
}

// killChild stops the child run of a step when it is live. A child that ended
// stays as it is.
func (r *stepRun) killChild(ctx context.Context, childID string) {
	if err := r.svc.Kill(ctx, childID); err != nil && !errors.Is(err, sql.ErrNoRows) {
		r.svc.log.Warn("kill the child of a step", "run_id", r.run.ID, "child", childID, "err", err)
	}
}

// cancelJobStep cancels the queue row of a try of a Job step. A row that
// ended, or that is gone, stays as it is.
func (r *stepRun) cancelJobStep(ctx context.Context, queueID string) {
	if r.svc.children == nil {
		return
	}
	if err := r.svc.children.CancelJobStep(ctx, queueID); err != nil && !errors.Is(err, dispatch.ErrDone) && !errors.Is(err, dispatch.ErrNotFound) {
		r.svc.log.Warn("cancel the queue row of a step", "run_id", r.run.ID, "queue_id", queueID, "err", err)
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

// followChild waits for the child of a running row of a step and ends the row
// from it. The time limit of the step counts from the start of the try; a
// Job step has a default. stopped is true when ctx ended.
func (r *stepRun) followChild(ctx context.Context, st job.Step, row RunStep) bool {
	if st.Type() == job.StepJob {
		return r.followJobChild(ctx, st, &row)
	}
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

// followJobChild waits for the called run of a running row of a Job step and
// ends the row from it. The row gets the id of the called run. A queue row
// that ends with no run fails the step. stopped is true when ctx ended.
func (r *stepRun) followJobChild(ctx context.Context, st job.Step, row *RunStep) bool {
	child, end, text := r.waitJobChild(ctx, row, jobStepDeadline(st, row.StartedAt))
	switch {
	case child == nil && end == "":
		return true // a stop or a detach: the row is theirs
	case end == StepEndSpawn:
		return r.spawnFail(ctx, *row, stepSpawnText+text, true)
	}
	return r.endChildRow(ctx, st, *row, child, end)
}

// jobStepDeadline is the end of the wait of a Job step: the time limit of
// the step, else the default.
func jobStepDeadline(st job.Step, started time.Time) time.Time {
	return started.Add(cmp.Or(st.TimeoutD(), defaultJobStepTimeout))
}

// waitChild waits for the end of the child run of a try. It reads the child
// at once: a short child can end before the wait starts. Then it wakes when
// the child ends, at the deadline, or when ctx ends, and reads the child
// again. A child that ended returns. A parked child keeps the wait. At the
// deadline it kills the child and gives a timeout; the time that the child
// waits for a person moves the deadline. When ctx ends it gives no
// child and no end: the row is the stop's, or the next daemon reads it.
func (r *stepRun) waitChild(ctx context.Context, childID string, deadline time.Time) (*Run, StepEnd) {
	select {
	case <-r.wake:
	default: // a signal that came before this wait
	}
	timeout := time.NewTimer(time.Until(deadline))
	defer timeout.Stop()
	if deadline.IsZero() {
		timeout.Stop()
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
		case <-timeout.C:
			if left := r.childTimeLeft(ctx, childID, deadline); left > 0 {
				timeout.Reset(left)
				continue
			}
			r.killChild(context.WithoutCancel(ctx), childID)
			return nil, StepEndTimeout
		case <-r.wake:
		case <-retry:
		}
	}
}

// childTimeLeft gives the time to the next check of a deadline that passed. It
// is 0 or less when the child used its time, without its waits for a person.
func (r *stepRun) childTimeLeft(ctx context.Context, childID string, deadline time.Time) time.Duration {
	now := time.Now()
	wait, open, err := r.svc.personWait(ctx, childID, time.Time{}, now)
	if err != nil {
		if ctx.Err() == nil {
			r.svc.log.Warn("read the wait of the child of a step", "run_id", r.run.ID, "child", childID, "err", err)
		}
		return stepTail
	}
	left := deadline.Add(wait).Sub(now)
	if open && left > 0 {
		return stepQueuePoll
	}
	return left
}

// waitJobChild waits for the called run of a running row of a Job step and
// gives it as waitChild does. With no linked run it first waits for the queue
// row of the step, and the row gets the id of the run. text is the error of a
// queue row that ended with no run. When ctx ends it gives no child and no
// end.
func (r *stepRun) waitJobChild(ctx context.Context, row *RunStep, deadline time.Time) (*Run, StepEnd, string) {
	if row.ChildRunID == "" {
		runID, end, text := r.waitQueuedChild(ctx, row.ChildQueueID, deadline)
		if runID == "" {
			return nil, end, text
		}
		row.ChildRunID = runID
		if r.linkChild(context.WithoutCancel(ctx), *row) {
			return nil, "", ""
		}
	}
	child, end := r.waitChild(ctx, row.ChildRunID, deadline)
	return child, end, ""
}

// waitQueuedChild waits for the queue row of a try of a Job step to link the
// called run. A row that ends with a run gives the id of the run. A row that
// ends with no run gives StepEndSpawn and the error of the row. A row that
// waits keeps the wait: the called job follows its own rules and its holds.
// At the deadline it cancels the row and gives StepEndTimeout. When ctx ends
// it gives no end: the row is the stop's, or the next daemon reads it.
func (r *stepRun) waitQueuedChild(ctx context.Context, queueID string, deadline time.Time) (string, StepEnd, string) {
	var timeout <-chan time.Time
	if !deadline.IsZero() {
		timer := time.NewTimer(time.Until(deadline))
		defer timer.Stop()
		timeout = timer.C
	}
	tick := time.NewTicker(stepQueuePoll)
	defer tick.Stop()
	retryTimer := time.NewTimer(time.Hour)
	defer retryTimer.Stop()
	for {
		// The bus wakes the wait when the queue changes the row.
		wake := r.svc.st.BusWake()
		runID, end, text, again := r.readQueueRow(ctx, queueID)
		if runID != "" || end != "" {
			return runID, end, text
		}
		var retry <-chan time.Time
		if again {
			retryTimer.Reset(stepTail)
			retry = retryTimer.C
		}
		select {
		case <-ctx.Done():
			return "", "", ""
		case <-timeout:
			// The queue can take the row before the cancel: the run that it started must not stay with no step.
			ctx = context.WithoutCancel(ctx)
			r.cancelJobStep(ctx, queueID)
			if runID, _, _, _ := r.readQueueRow(ctx, queueID); runID != "" {
				r.killChild(ctx, runID)
			}
			return "", StepEndTimeout, ""
		case <-wake:
		case <-tick.C:
		case <-retry:
		}
	}
}

// readQueueRow reads the queue row of a Job step. A row that ends with a run
// gives its id. A row that ends with no run, or that is gone, gives the end
// of the step and its error. again is true when the read failed: the row can
// change with no signal, so it must be read again soon.
func (r *stepRun) readQueueRow(ctx context.Context, queueID string) (runID string, end StepEnd, text string, again bool) {
	state, err := r.svc.children.JobStepState(ctx, queueID)
	switch {
	case errors.Is(err, dispatch.ErrNotFound):
		return "", StepEndSpawn, stepQueueGoneText, false
	case err != nil:
		if ctx.Err() == nil {
			r.svc.log.Warn("read the queue row of a step", "run_id", r.run.ID, "queue_id", queueID, "err", err)
			again = true
		}
	case state.Status == dispatch.QueueDone || state.Status == dispatch.QueueDead:
		if state.Result == dispatch.ResultLaunched && state.RunID != "" {
			return state.RunID, "", "", false
		}
		return "", StepEndSpawn, queueFailText(state), false
	}
	return "", "", "", again
}

// queueFailText is the error of a queue row of a Job step that ended with no
// run: the error of the row, else its block reason, else a plain text.
func queueFailText(state dispatch.QueueState) string {
	switch {
	case state.ErrorMessage != "":
		return state.ErrorMessage
	case state.BlockReason != "":
		return string(state.BlockReason)
	}
	return stepQueueNoRun
}

// childResult is the result of a try of a Prompt step or of a Job step from
// the end of its child run. text is the error of the row; a failed outputs
// check takes its text from the child.
func childResult(st job.Step, child *Run) (StepStatus, StepEnd, map[string]any, string) {
	killed, ended := stepChildKillText, stepChildEndText
	if st.Type() == job.StepJob {
		killed, ended = stepJobKillText, stepJobEndText
	}
	switch {
	case child.Status == StatusComplete && (child.OutputsState == OutputsValid || child.OutputsState == OutputsNone):
		return StepOK, StepEndExit, child.Outputs, ""
	case child.Status == StatusFailed && child.EndReason == EndOutput:
		return StepFailed, StepEndOutput, nil, ""
	case child.Status == StatusExited && child.EndReason == EndKill:
		return StepFailed, StepEndKill, nil, killed
	default:
		return StepFailed, StepEndChild, nil, ended + string(child.EndReason) + "."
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
		row.Status, row.EndReason, row.Outputs, row.Error = childResult(st, child)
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

// recoverJobChild settles a running row of a Job step that a restart found.
// The wait goes on from the queue row or from the linked run. A row that the
// last daemon wrote before its enqueue takes the queue row of its try; with
// none, the try starts again, as a command that a restart lost.
func (r *stepRun) recoverJobChild(ctx context.Context, row RunStep) {
	if row.ChildQueueID == "" && row.ChildRunID == "" {
		id, ok := r.svc.stepQueueRow(ctx, row)
		if !ok {
			r.svc.endLostTry(ctx, r, row)
			return
		}
		row.ChildQueueID = id
		if err := r.svc.setStepQueue(ctx, row.RunID, row.StepID, row.Try, id); err != nil {
			r.svc.log.Warn("link the queue row of a step", "run_id", row.RunID, "step", row.StepID, "err", err)
		}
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
	if parent != "" && Status(status).IsTerminal() {
		s.wakeStepRun(parent)
	}
}

// wakeStepRun wakes the wait of the live loop of a step run. It gives false
// when this process holds no loop of the run.
func (s *Service) wakeStepRun(runID string) bool {
	s.mu.RLock()
	r := s.stepRuns[runID]
	s.mu.RUnlock()
	if r == nil {
		return false
	}
	select {
	case r.wake <- struct{}{}:
	default: // a signal waits already
	}
	return true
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
