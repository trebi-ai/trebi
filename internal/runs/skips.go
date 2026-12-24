package runs

import (
	"cmp"
	"context"
	"database/sql"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"time"

	"github.com/oklog/ulid/v2"
	"github.com/trebi-ai/trebi/internal/home"
	"github.com/trebi-ai/trebi/internal/job"
	"github.com/trebi-ai/trebi/internal/redact"
	"github.com/trebi-ai/trebi/internal/store"
)

// Texts of the row of a when: gate (D6: plain words).
const (
	whenErrText   = "The start check has an error: "
	whenExitText  = "The start check ended with code "
	whenTimeText  = "The start check did not finish in time."
	whenSpawnText = "The start check did not start: "
	whenNoMatch   = "The match gave false."
)

// matchCap is the most of the printed output and of the log that a match
// result keeps.
const matchCap = 4 << 10

// SkipRecord is a when: gate of a schedule that did not fire.
type SkipRecord struct {
	WorkspaceID string
	JobID       string
	JobName     string
	Kind        string
	Reason      RunReason
	Runtime     string
	Harness     string
	Trigger     *TriggerCapture
	Inputs      map[string]string
	TraceID     string
	When        job.WhenResult
}

// RecordSkip writes a Skipped run for a when: gate that did not fire: the run
// row, the step row of the gate with its match result, and one run.skipped
// frame, in one transaction. It writes no run.created frame and no journal
// row. Then it writes the printed output of the gate and its log (D11). A
// failed write of a file is a log line. The store error is the error of the
// call.
func (s *Service) RecordSkip(ctx context.Context, rec SkipRecord) (*Run, error) {
	opts := CreateOpts{
		WorkspaceID: rec.WorkspaceID, JobID: rec.JobID, JobName: rec.JobName,
		Kind: cmp.Or(rec.Kind, KindJob), Reason: cmp.Or(rec.Reason, ReasonManual),
		Harness: rec.Harness, Runtime: cmp.Or(rec.Runtime, "tui"),
		Trigger: rec.Trigger, Inputs: rec.Inputs, TraceID: cmp.Or(rec.TraceID, ulid.Make().String()),
	}
	id := ulid.Make().String()
	started, ended := rec.When.StartedAt.UTC(), rec.When.EndedAt.UTC()
	opts.ViewerID = s.viewerFor(ctx, opts)
	run := newRun(id, started, opts)
	run.Status, run.EndReason, run.EndedAt = StatusSkipped, EndWhen, &ended
	red := s.Redactor(id)
	row := whenRow(id, rec.When, red)
	out, log := red.Bytes([]byte(rec.When.Stdout)), red.Bytes(whenLog(rec.When, row.Error))
	row.OutBytes, row.LogBytes = int64(len(out)), int64(len(log))
	startedStr, rev := started.Format(time.RFC3339Nano), run.Revision+1
	var owner string
	if err := s.st.DB().QueryRowContext(ctx, `SELECT COALESCE(owner_id,'') FROM job_index WHERE id = ?`, opts.JobID).Scan(&owner); err != nil && !errors.Is(err, sql.ErrNoRows) {
		return nil, fmt.Errorf("owner of job %s: %w", opts.JobID, err)
	}
	frame := endFrame{jobID: opts.JobID, jobName: opts.JobName, ws: opts.WorkspaceID, harness: opts.Harness, kind: opts.Kind,
		owner: owner, runtime: opts.Runtime}
	_, err := s.st.AppendEntity(ctx, func(tx *sql.Tx) error {
		if err := insertRunRow(tx, run, opts, startedStr); err != nil {
			return err
		}
		end := turnEnd{id: id, n: 1, status: StatusSkipped, end: EndWhen, start: startedStr, now: ended, rev: rev}
		if err := end.write(tx); err != nil {
			return err
		}
		return insertStepTx(ctx, tx, row)
	}, store.BusEvent{Topic: "run.skipped", TraceID: opts.TraceID, Entity: "run", EntityID: id, Action: "updated",
		Revision: rev, Attrs: frame.attrs(StatusSkipped, EndWhen, 1)})
	if err != nil {
		return nil, err
	}
	files := map[string][]byte{home.RunStepOutPath(id, row.StepID, row.Try): out, home.RunStepLogPath(id, row.StepID, row.Try): log}
	for path, b := range files {
		err := os.MkdirAll(filepath.Dir(path), 0o700)
		if err == nil {
			err = os.WriteFile(path, b, 0o600)
		}
		if err != nil {
			s.log.Warn("write step file", "id", id, "step", row.StepID, "err", err)
		}
	}
	s.log.Info("run finished", "id", id, "status", string(StatusSkipped), "end_reason", string(EndWhen))
	return s.Get(ctx, id)
}

// CountByStatus gives the count of the runs of each status that match the
// filter of List. A human outcome wins, as in List. The cursor and the limit
// do not apply, and the idle and waiting filters count the running runs.
func (s *Service) CountByStatus(ctx context.Context, opts ListOpts) (map[Status]int, error) {
	where, args := opts.where()
	rows, err := s.st.DB().QueryContext(ctx, `SELECT COALESCE(NULLIF(outcome,''), status), COUNT(*)`+where+` GROUP BY 1`, args...)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := map[Status]int{}
	for _, st := range []Status{StatusRunning, StatusComplete, StatusFailed, StatusExited, StatusSkipped, StatusTimedOut, StatusParked} {
		out[st] = 0
	}
	for rows.Next() {
		var status string
		var n int
		if err := rows.Scan(&status, &n); err != nil {
			return nil, err
		}
		out[Status(status)] = n
	}
	return out, rows.Err()
}

// gateSkip reports whether a run ended as skipped by a when: gate or by a
// check step. Such an end is no failure and no work: it rides run.skipped,
// and the journal has no row for it.
func gateSkip(status Status, end EndReason) bool {
	return status == StatusSkipped && (end == EndWhen || end == EndCheck)
}

// endTopic is the bus topic of the end of a run.
func endTopic(status Status, end EndReason) string {
	switch {
	case gateSkip(status, end):
		return "run.skipped"
	case status == StatusFailed:
		return "run.failed"
	}
	return "run.updated"
}

// endFrame is what the end frame of a run says about it.
type endFrame struct{ jobID, jobName, ws, harness, kind, owner, runtime, role string }

// attrs are the attrs of the bus frame of the end of a run.
func (f endFrame) attrs(status Status, end EndReason, turn int) map[string]string {
	return map[string]string{
		"end_reason": string(end), "status": string(status), "turn": strconv.Itoa(turn),
		"job_id": f.jobID, "job_name": f.jobName, "workspace": f.ws, "harness": f.harness, "kind": f.kind, "owner_id": f.owner,
		"runtime": f.runtime, "role": f.role,
	}
}

// whenRow is the step row of the when: gate of a Skipped run. A false match
// ends the row skipped. Each other end is an error of the gate. The match
// result keeps the first matchCap of what the command wrote.
func whenRow(runID string, wr job.WhenResult, red *redact.Set) RunStep {
	end := wr.EndedAt.UTC()
	row := RunStep{
		RunID: runID, StepID: job.StepWhenID, Try: 1, Type: job.StepCheck, StartedAt: wr.StartedAt.UTC(), EndedAt: &end,
		DurationMS: max(end.Sub(wr.StartedAt).Milliseconds(), 0),
		Match: &MatchResult{Matched: wr.Matched, Exit: wr.Exit, Stdout: trunc(red.String(wr.Stdout), matchCap),
			Stderr: trunc(red.String(wr.Stderr), matchCap), Vars: wr.Vars, Error: wr.Error, Command: red.String(wr.Command)},
	}
	if wr.End != job.WhenSpawn {
		row.ExitCode = &wr.Exit
	}
	switch wr.End {
	case job.WhenNoMatch:
		row.Status, row.EndReason = StepSkipped, StepEndNoMatch
	case job.WhenMatchErr:
		row.Status, row.EndReason, row.Error = StepFailed, StepEndMatch, whenErrText+wr.Error
	case job.WhenExit:
		row.Status, row.EndReason, row.Error = StepFailed, StepEndExit, fmt.Sprintf("%s%d.", whenExitText, wr.Exit)
	case job.WhenTimeout:
		row.Status, row.EndReason, row.Error = StepFailed, StepEndTimeout, whenTimeText
	case job.WhenSpawn:
		row.Status, row.EndReason, row.Error = StepFailed, StepEndSpawn, whenSpawnText+wr.Error
	}
	return row
}

// whenLog is the log of a when: gate: its command, what it wrote to its error
// output, and how it ended. An empty verdict is a false match.
func whenLog(wr job.WhenResult, verdict string) []byte {
	var b strings.Builder
	fmt.Fprintf(&b, "$ %s\n", wr.Command)
	b.WriteString(wr.Stderr)
	if wr.Stderr != "" && !strings.HasSuffix(wr.Stderr, "\n") {
		b.WriteByte('\n')
	}
	fmt.Fprintf(&b, "[trebi: %s]\n", cmp.Or(verdict, whenNoMatch))
	return []byte(b.String())
}
