package runs

import (
	"cmp"
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"strconv"
	"strings"
	"time"

	"github.com/trebi-ai/trebi/internal/dispatch"
	"github.com/trebi-ai/trebi/internal/home"
	"github.com/trebi-ai/trebi/internal/job"
	"github.com/trebi-ai/trebi/internal/store"
)

// stepCols is the select list that scanStep reads.
const stepCols = `SELECT run_id, step_id, try, idx, type, status, end_reason, exit_code, started_at, ended_at, duration_ms,
	COALESCE(outputs_json,''), error, log_bytes, log_truncated, out_bytes, out_truncated, retry_at, visor_session_id,
	child_run_id, COALESCE(child_queue_id,''), copied_from, COALESCE(match_json,''), request_id, waiting, held_id, refused_json, COALESCE(item_json,'')`

// RunSteps lists the tries of the steps of a run, in the order of the plan and
// of the tries.
func (s *Service) RunSteps(ctx context.Context, runID string) ([]RunStep, error) {
	out, err := s.stepsOf(ctx, []string{runID}, "")
	return out[runID], err
}

// RunStepPlan gives the plan snapshot of a step run. A run with no plan gives
// sql.ErrNoRows.
func (s *Service) RunStepPlan(ctx context.Context, runID string) (*StepRunPlan, error) {
	var raw sql.NullString
	err := s.st.DB().QueryRowContext(ctx, `SELECT steps_json FROM runs WHERE id = ?`, runID).Scan(&raw)
	if errors.Is(err, sql.ErrNoRows) {
		return nil, err
	}
	if err != nil {
		return nil, fmt.Errorf("step plan of %s: %w", runID, err)
	}
	if !raw.Valid || raw.String == "" {
		return nil, sql.ErrNoRows
	}
	var p StepRunPlan
	if err := json.Unmarshal([]byte(raw.String), &p); err != nil {
		return nil, fmt.Errorf("step plan of %s: %w", runID, err)
	}
	return &p, nil
}

// StepLog gives the path of the log (stderr) file of one try of a step, and
// whether that try is live. Try 0 is the newest try. An unknown step or try
// gives sql.ErrNoRows. The path stays also when the file is gone.
func (s *Service) StepLog(ctx context.Context, runID, stepID string, try int) (string, bool, error) {
	return s.stepFile(ctx, runID, stepID, try, home.RunStepLogPath)
}

// StepStdout is StepLog for the printed output (stdout) file.
func (s *Service) StepStdout(ctx context.Context, runID, stepID string, try int) (string, bool, error) {
	return s.stepFile(ctx, runID, stepID, try, home.RunStepOutPath)
}

// FirstFailedStep gives the first step that failed and stopped the run, else
// the last step that failed, else the step of the last running row (the run
// limit or a restart ended that run). It is false when there is none.
func FirstFailedStep(steps job.Steps, rows []RunStep) (string, bool) {
	return failedStep(steps, rows, true)
}

// RetryStep gives the step where a plain retry of a failed run starts: the
// first failed step. After a quiet end only steps with always() ran and the
// steps between have no row, so the retry starts at the first step.
func RetryStep(steps job.Steps, rows []RunStep) (string, bool) {
	id, ok := FirstFailedStep(steps, rows)
	if !ok {
		return "", false
	}
	_, failed, _ := steps.Get(id)
	if i, quiet := (StepRunPlan{Steps: steps}).quietEnd(rows); quiet && i < failed {
		return steps[0].ID, true
	}
	return id, true
}

// fillStepSummaries sets Steps on each step run of list. It reads the plans
// and the rows of all of them in one query each.
func (s *Service) fillStepSummaries(ctx context.Context, list []*Run) error {
	ids := make([]string, 0, len(list))
	for _, r := range list {
		if r.Runtime == RuntimeSteps {
			ids = append(ids, r.ID)
		}
	}
	if len(ids) == 0 {
		return nil
	}
	plans, err := s.stepPlans(ctx, ids)
	if err != nil {
		return err
	}
	rows, err := s.stepsOf(ctx, ids, `AND (type = '`+string(job.StepEach)+`' OR step_id NOT LIKE '%@%')`) // not the steps of an item
	if err != nil {
		return err
	}
	for _, r := range list {
		if p, ok := plans[r.ID]; ok {
			sum := stepsSummary(*p, rows[r.ID], r.Status)
			r.Steps = &sum
		}
	}
	return nil
}

func (s *Service) stepFile(ctx context.Context, runID, stepID string, try int, path func(string, string, int) string) (string, bool, error) {
	if try <= 0 {
		var newest sql.NullInt64
		err := s.st.DB().QueryRowContext(ctx, `SELECT MAX(try) FROM run_steps WHERE run_id = ? AND step_id = ?`, runID, stepID).Scan(&newest)
		if err != nil {
			return "", false, err
		}
		if !newest.Valid {
			return "", false, sql.ErrNoRows
		}
		try = int(newest.Int64)
	}
	var status string
	err := s.st.DB().QueryRowContext(ctx, `SELECT status FROM run_steps WHERE run_id = ? AND step_id = ? AND try = ?`,
		runID, stepID, try).Scan(&status)
	if err != nil {
		return "", false, err
	}
	return path(runID, stepID, try), StepStatus(status) == StepRunning, nil
}

// insertStep writes a new step row with its bus row in one transaction.
func (s *Service) insertStep(ctx context.Context, row RunStep, ev store.BusEvent) error {
	_, err := s.st.AppendEntity(ctx, func(tx *sql.Tx) error { return insertStepTx(ctx, tx, row) }, ev)
	return err
}

// insertStepTx writes a new step row in the transaction of the caller.
func insertStepTx(ctx context.Context, tx *sql.Tx, row RunStep) error {
	args := append(append([]any{row.RunID, row.StepID, row.Try}, stepArgs(row)...), stepJSON(row.Refused), stepJSON(row.ItemData))
	_, err := tx.ExecContext(ctx, `INSERT INTO run_steps (run_id, step_id, try, idx, type, status, end_reason, exit_code,
		started_at, ended_at, duration_ms, outputs_json, error, log_bytes, log_truncated, out_bytes, out_truncated,
		retry_at, visor_session_id, child_run_id, child_queue_id, copied_from, match_json, request_id, waiting, held_id, refused_json, item_json) VALUES (`+inMarks(len(args))+`)`, args...)
	return err
}

// updateStep writes a step row with its bus row in one transaction. It gives
// sql.ErrNoRows when the row is not there. RecordRefused alone writes
// refused_json, so a row that the loop holds does not clear it. item_json
// never changes.
func (s *Service) updateStep(ctx context.Context, row RunStep, ev store.BusEvent) error {
	_, err := s.st.AppendEntity(ctx, func(tx *sql.Tx) error {
		args := append(stepArgs(row), row.RunID, row.StepID, row.Try)
		res, err := tx.ExecContext(ctx, `UPDATE run_steps SET idx=?, type=?, status=?, end_reason=?, exit_code=?,
			started_at=?, ended_at=?, duration_ms=?, outputs_json=?, error=?, log_bytes=?, log_truncated=?,
			out_bytes=?, out_truncated=?, retry_at=?, visor_session_id=?, child_run_id=?, child_queue_id=?, copied_from=?, match_json=?,
			request_id=?, waiting=?, held_id=?
			WHERE run_id=? AND step_id=? AND try=?`, args...)
		if err != nil {
			return err
		}
		if n, _ := res.RowsAffected(); n == 0 {
			return sql.ErrNoRows
		}
		return nil
	}, ev)
	return err
}

// setStepSession records the visor session of one try.
func (s *Service) setStepSession(ctx context.Context, runID, stepID string, try int, sessionID string) error {
	_, err := s.st.DB().ExecContext(ctx, `UPDATE run_steps SET visor_session_id=? WHERE run_id=? AND step_id=? AND try=?`,
		sessionID, runID, stepID, try)
	return err
}

// setStepChild records the child run of one try of a step.
func (s *Service) setStepChild(ctx context.Context, runID, stepID string, try int, childID string) error {
	_, err := s.st.DB().ExecContext(ctx, `UPDATE run_steps SET child_run_id=? WHERE run_id=? AND step_id=? AND try=?`,
		childID, runID, stepID, try)
	return err
}

// setStepQueue records the queue row of one try of a Job step.
func (s *Service) setStepQueue(ctx context.Context, runID, stepID string, try int, queueID string) error {
	_, err := s.st.DB().ExecContext(ctx, `UPDATE run_steps SET child_queue_id=? WHERE run_id=? AND step_id=? AND try=?`,
		queueID, runID, stepID, try)
	return err
}

// setStepWait records the request of one try and whether the try waits for
// its answer.
func (s *Service) setStepWait(ctx context.Context, row RunStep) error {
	_, err := s.st.DB().ExecContext(ctx, `UPDATE run_steps SET request_id=?, waiting=? WHERE run_id=? AND step_id=? AND try=?`,
		row.RequestID, row.Waiting, row.RunID, row.StepID, row.Try)
	return err
}

// stepQueueRow finds the queue row that a try of a Job step started: the
// newest row of the step connector whose launch names the run and the step.
func (s *Service) stepQueueRow(ctx context.Context, row RunStep) (string, bool) {
	var id string
	err := s.st.DB().QueryRowContext(ctx, `SELECT id FROM event_queue WHERE connector = ?
		AND json_extract(launch_json, '$.parent_run_id') = ? AND json_extract(launch_json, '$.parent_step_id') = ?
		ORDER BY id DESC LIMIT 1`, dispatch.ConnectorStep, row.RunID, row.StepID).Scan(&id)
	if err != nil && !errors.Is(err, sql.ErrNoRows) {
		s.log.Warn("find the queue row of a step", "run_id", row.RunID, "step", row.StepID, "err", err)
	}
	return id, id != ""
}

func scanStep(row rowScanner) (RunStep, error) {
	var r RunStep
	var kind, status, end, started, ended, errText, session, retry, outputs, match, refused, item sql.NullString
	err := row.Scan(&r.RunID, &r.StepID, &r.Try, &r.Index, &kind, &status, &end, &r.ExitCode, &started, &ended, &r.DurationMS,
		&outputs, &errText, &r.LogBytes, &r.LogTruncated, &r.OutBytes, &r.OutTruncated, &retry, &session,
		&r.ChildRunID, &r.ChildQueueID, &r.CopiedFrom, &match, &r.RequestID, &r.Waiting, &r.HeldID, &refused, &item)
	if err != nil {
		return r, err
	}
	r.Type, r.Status, r.EndReason = job.StepType(kind.String), StepStatus(status.String), StepEnd(end.String)
	r.StartedAt = store.ParseTS(started.String)
	if ended.Valid {
		t := store.ParseTS(ended.String)
		r.EndedAt = &t
	}
	if retry.Valid {
		t := store.ParseTS(retry.String)
		r.RetryAt = &t
	}
	r.Error, r.session = errText.String, session.String
	if outputs.String != "" && outputs.String != "null" {
		_ = json.Unmarshal([]byte(outputs.String), &r.Outputs)
	}
	if match.String != "" && match.String != "null" {
		r.Match = &MatchResult{}
		_ = json.Unmarshal([]byte(match.String), r.Match)
	}
	r.Refused = parseRefused(refused.String)
	_, r.Item = job.SplitItemStepID(r.StepID)
	_ = json.Unmarshal([]byte(item.String), &r.ItemData) // a row of a step has no item data
	return r, nil
}

// stepsOf lists the rows of each run of ids, in the order of the plan and of
// the tries. A run with no rows has no entry. and is one more condition, or "".
func (s *Service) stepsOf(ctx context.Context, ids []string, and string) (map[string][]RunStep, error) {
	out := map[string][]RunStep{}
	if len(ids) == 0 {
		return out, nil
	}
	rows, err := s.st.DB().QueryContext(ctx, stepCols+` FROM run_steps WHERE run_id IN (`+inMarks(len(ids))+`) `+and+` ORDER BY run_id, idx, try`, idArgs(ids)...)
	if err != nil {
		return nil, fmt.Errorf("step rows: %w", err)
	}
	defer rows.Close()
	for rows.Next() {
		r, err := scanStep(rows)
		if err != nil {
			return nil, err
		}
		out[r.RunID] = append(out[r.RunID], r)
	}
	return out, rows.Err()
}

// stepPlans reads the plan snapshot of each run of ids. A run with no plan has
// no entry.
func (s *Service) stepPlans(ctx context.Context, ids []string) (map[string]*StepRunPlan, error) {
	out := map[string]*StepRunPlan{}
	if len(ids) == 0 {
		return out, nil
	}
	rows, err := s.st.DB().QueryContext(ctx, `SELECT id, steps_json FROM runs
		WHERE steps_json IS NOT NULL AND steps_json <> '' AND id IN (`+inMarks(len(ids))+`)`, idArgs(ids)...)
	if err != nil {
		return nil, fmt.Errorf("step plans: %w", err)
	}
	defer rows.Close()
	for rows.Next() {
		var id string
		var raw []byte
		if err := rows.Scan(&id, &raw); err != nil {
			return nil, err
		}
		p := &StepRunPlan{}
		if err := json.Unmarshal(raw, p); err != nil {
			return nil, fmt.Errorf("step plan of %s: %w", id, err)
		}
		out[id] = p
	}
	return out, rows.Err()
}

// stepsSummary is the step state of a run from its plan and its rows. Done
// counts the steps that ended well; a failed step is in the Failed fields.
func stepsSummary(plan StepRunPlan, rows []RunStep, status Status) StepsSummary {
	sum := StepsSummary{Total: len(plan.Steps)}
	latest := latestRows(rows)
	for i, st := range plan.Steps {
		row, has := latest[st.ID]
		if !has {
			if status.IsTerminal() {
				sum.NotNeeded++
			}
			continue
		}
		switch {
		case row.Status == StepRunning || (row.Status == StepFailed && row.RetryAt != nil):
			sum.CurrentIndex, sum.CurrentName = i+1, stepLabel(st)
			sum.countItems(st, latest)
			if row.Try > 1 {
				sum.RetriedName, sum.RetriedTry = sum.CurrentName, row.Try
			}
		case row.Status != StepFailed:
			sum.Done++
		}
	}
	// A try that still runs is a failed step only after the run ended: the
	// run limit or a restart stopped it.
	if id, ok := failedStep(plan.Steps, rows, status.IsTerminal()); ok {
		if st, i, found := plan.Steps.Get(id); found {
			sum.FailedIndex, sum.FailedName = i+1, stepLabel(st)
			sum.countItems(st, latest)
		}
		sum.FailedStep, sum.FailedTries = id, latest[id].Try
	}
	if i, quiet := plan.quietEnd(rows); quiet && status == StatusSkipped {
		sum.CheckIndex = i + 1
	}
	return sum
}

// countItems sets the item counts from the rows of the loop st. A step of
// another type has none.
func (sum *StepsSummary) countItems(st job.Step, latest map[string]RunStep) {
	sum.Item, sum.Items, sum.ItemsFailed = 0, loopTotal(st, latest[st.ID]), 0
	for n := 1; n <= sum.Items; n++ {
		switch row, has := latest[job.ItemStepID(st.ID, n)]; {
		case !has:
			return
		case row.Status == StepRunning:
			sum.Item = n
		case itemState(row) == "failed":
			sum.ItemsFailed++
		}
	}
}

// failedStep is FirstFailedStep. A running row counts only when live is set.
func failedStep(steps job.Steps, rows []RunStep, live bool) (string, bool) {
	id, running := "", ""
	for _, r := range rows {
		switch {
		case r.Status == StepFailed && r.RetryAt == nil:
			st, _, ok := steps.Get(r.StepID)
			if !ok && r.Item > 0 {
				continue // the row of the loop tells about its items
			}
			id = r.StepID
			if st.OnFail != job.OnFailContinue {
				return id, true
			}
		case r.Status == StepRunning && r.Item == 0:
			running = r.StepID
		}
	}
	if id == "" && live {
		id = running
	}
	return id, id != ""
}

// stepFinal reports whether a row ends its step: no try follows it.
func stepFinal(r RunStep) bool {
	return r.Status != StepRunning && (r.Status != StepFailed || r.RetryAt == nil)
}

// stepLabel is the name that a list shows for a step.
func stepLabel(st job.Step) string { return cmp.Or(st.Name, st.ID) }

// stepTime writes a time as the store reads it. A nil or zero time is NULL.
func stepTime(t *time.Time) any {
	if t == nil || t.IsZero() {
		return nil
	}
	return t.UTC().Format(time.RFC3339Nano)
}

// stepJSON writes a value as the store reads it. A nil value is NULL.
func stepJSON(v any) any {
	if v == nil {
		return nil
	}
	b, err := json.Marshal(v)
	if err != nil {
		return nil
	}
	return string(b)
}

// stepArgs are the values of a step row after run_id, step_id and try.
func stepArgs(r RunStep) []any {
	return []any{r.Index, string(r.Type), string(r.Status), string(r.EndReason), r.ExitCode,
		r.StartedAt.UTC().Format(time.RFC3339Nano), stepTime(r.EndedAt), r.DurationMS, stepJSON(r.Outputs), r.Error,
		r.LogBytes, r.LogTruncated, r.OutBytes, r.OutTruncated, stepTime(r.RetryAt), r.session,
		r.ChildRunID, r.ChildQueueID, r.CopiedFrom, stepJSON(r.Match), r.RequestID, r.Waiting, r.HeldID}
}

// inMarks builds the placeholders of an IN list.
func inMarks(n int) string { return strings.TrimSuffix(strings.Repeat("?,", n), ",") }

func idArgs(ids []string) []any {
	args := make([]any, len(ids))
	for i, id := range ids {
		args[i] = id
	}
	return args
}

// stepEvent is the bus row of one try of a step of run.
func stepEvent(topic string, run *Run, row RunStep, attrs map[string]string) store.BusEvent {
	for k, v := range map[string]string{"step": row.StepID, "try": strconv.Itoa(row.Try)} {
		attrs[k] = v
	}
	return store.BusEvent{Topic: topic, Entity: "run", EntityID: run.ID, Attrs: attrs}
}
