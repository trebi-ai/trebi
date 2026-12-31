package runs

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"maps"
	"slices"
	"strconv"
	"strings"

	"github.com/trebi-ai/trebi/internal/job"
	"github.com/trebi-ai/trebi/internal/store"
)

// OutputsResolver gives the outputs contract of the current file of a job.
// *workspaces.Service satisfies it; nil gives a launch no contract.
type OutputsResolver interface {
	JobOutputs(ctx context.Context, jobID string) (job.Outputs, error)
}

// AnswerResult is the reply to one answer of a run.
type AnswerResult struct {
	Valid   bool     `json:"valid"`
	Given   int      `json:"given"`
	Total   int      `json:"total"`
	Missing []string `json:"missing,omitempty"`
	Message string   `json:"message"`
}

// OutputsQuery selects the outputs of a run, or of one step of a steps run.
type OutputsQuery struct {
	Step string // a step id; "" is the run
	Try  int    // 0 is the last try
}

// RunOutputs is what a run gave, or what one step of a steps run gave.
type RunOutputs struct {
	RunID    string            `json:"run_id"`
	Step     string            `json:"step,omitempty"`
	Try      int               `json:"try,omitempty"`
	State    OutputsState      `json:"state"`
	Values   map[string]any    `json:"values"`
	Fields   job.Outputs       `json:"fields"`
	Problems job.FieldProblems `json:"problems,omitempty"`
}

// OutputsError is the answer of a run that names an output it does not
// declare, or gives a value that does not fit its field. Nothing is saved.
type OutputsError struct{ Problems job.FieldProblems }

// maxOutputFixes is the count of fix turns that one run gets for its outputs.
const maxOutputFixes = 1

// maxOutputsEvent cuts the stored values of one outputs event.
const maxOutputsEvent = 4 << 10

// outputsFixAsk starts the fix prompt of the outputs gate. IsGateFix finds it.
const outputsFixAsk = "Your outputs do not match this step."

var (
	// ErrNoOutputs reports an answer to a run that declares no outputs.
	ErrNoOutputs = errors.New("this run has no outputs")
)

func (e *OutputsError) Error() string { return e.Problems.Error() }

// noOutputsGiven is the problem of a run that declares outputs and gave none.
func noOutputsGiven() job.FieldProblems {
	return job.FieldProblems{{Code: "missing", Message: "no outputs given"}}
}

// SetOutputsResolver wires the reader of the outputs contract of a launch.
func (s *Service) SetOutputsResolver(r OutputsResolver) { s.outRes = r }

// Answer gives values to the outputs of a running run. A field of the call
// replaces the stored one, and null removes it. A name that the contract does
// not declare, or a value of the call that does not fit its field, gives an
// *OutputsError and saves nothing. A required field that the call leaves out
// is in Missing, and the run goes on.
func (s *Service) Answer(ctx context.Context, runID string, fields map[string]any) (*AnswerResult, error) {
	run, err := s.Get(ctx, runID)
	if err != nil {
		return nil, err
	}
	if len(run.OutputSpec) == 0 {
		return nil, ErrNoOutputs
	}
	if run.Status.IsTerminal() {
		return nil, ErrNotRunning
	}
	merged := make(map[string]any, len(run.Outputs)+len(fields))
	maps.Copy(merged, run.Outputs)
	given := map[string]bool{}
	var bad job.FieldProblems
	for _, name := range slices.Sorted(maps.Keys(fields)) {
		v := fields[name]
		if _, ok := run.OutputSpec.Get(name); !ok {
			bad = append(bad, job.FieldProblem{Field: name, Code: "unknown", Message: "this run has no output " + name})
			continue
		}
		given[name] = true
		if v == nil {
			delete(merged, name)
			continue
		}
		merged[name] = v
	}
	values, problems := run.OutputSpec.Validate(merged)
	for _, p := range problems {
		if given[p.Field] {
			bad = append(bad, p)
		}
	}
	if len(bad) > 0 {
		return nil, &OutputsError{Problems: bad}
	}
	res := &AnswerResult{Given: len(values), Total: len(run.OutputSpec), Valid: len(problems) == 0}
	state := OutputsValid
	if res.Valid {
		res.Message = fmt.Sprintf("Outputs valid (%d of %d). End your turn.", res.Given, res.Total)
	} else {
		state = OutputsPending
		for _, p := range problems {
			res.Missing = append(res.Missing, p.Field)
		}
		res.Message = fmt.Sprintf("Saved %d of %d. Still missing: %s.", res.Given, res.Total, strings.Join(res.Missing, ", "))
	}
	if err := s.storeOutputs(ctx, runID, values, state); err != nil {
		return nil, err
	}
	s.AddEvent(ctx, runID, "outputs.answered", "trebi", map[string]string{
		"fields": strings.Join(slices.Sorted(maps.Keys(given)), ","), "missing": strings.Join(res.Missing, ","),
	})
	return res, nil
}

// Outputs gives the outputs of a run, or of one step of a steps run. The
// problems of a run are those of its last outputs.invalid event. An unknown
// run, step or try gives sql.ErrNoRows. A run or a step with no contract
// gives ErrNoOutputs.
func (s *Service) Outputs(ctx context.Context, runID string, o OutputsQuery) (*RunOutputs, error) {
	run, err := s.Get(ctx, runID)
	if err != nil {
		return nil, err
	}
	if o.Step == "" {
		if len(run.OutputSpec) == 0 {
			return nil, ErrNoOutputs
		}
		return &RunOutputs{
			RunID: runID, State: run.OutputsState, Values: orEmptyMap(run.Outputs), Fields: run.OutputSpec,
			Problems: s.lastOutputsProblems(ctx, runID),
		}, nil
	}
	plan, err := s.RunStepPlan(ctx, runID)
	if err != nil {
		return nil, err
	}
	base, _ := job.SplitItemStepID(o.Step)
	st, _, ok := plan.Steps.Find(base)
	if !ok {
		return nil, sql.ErrNoRows
	}
	rows, err := s.RunSteps(ctx, runID)
	if err != nil {
		return nil, err
	}
	var row *RunStep
	for i := range rows {
		r := &rows[i]
		if r.StepID != o.Step {
			continue
		}
		if o.Try > 0 {
			if r.Try == o.Try {
				row = r
			}
			continue
		}
		if row == nil || r.Try > row.Try {
			row = r
		}
	}
	if row == nil {
		return nil, sql.ErrNoRows
	}
	fields := st.Gives()
	if len(fields) == 0 {
		return nil, ErrNoOutputs
	}
	return &RunOutputs{
		RunID: runID, Step: o.Step, Try: row.Try, State: stepOutputsState(*row),
		Values: orEmptyMap(row.Outputs), Fields: fields,
	}, nil
}

// lastOutputsProblems gives the problems of the last outputs.invalid event of
// a run. A run with no such event gives nil.
func (s *Service) lastOutputsProblems(ctx context.Context, runID string) job.FieldProblems {
	var raw string
	if err := s.st.DB().QueryRowContext(ctx, `SELECT detail_json FROM run_events
		WHERE run_id = ? AND kind = 'outputs.invalid' ORDER BY id DESC LIMIT 1`, runID).Scan(&raw); err != nil {
		return nil
	}
	var d struct {
		Problems job.FieldProblems `json:"problems"`
	}
	if json.Unmarshal([]byte(raw), &d) != nil {
		return nil
	}
	return d.Problems
}

// gateOutputs checks the stored values of a run against its contract. A run
// that declares no outputs gives nil. A run that gave none gives one problem.
func (s *Service) gateOutputs(_ context.Context, run *Run) job.FieldProblems {
	if len(run.OutputSpec) == 0 {
		return nil
	}
	if len(run.Outputs) == 0 {
		return noOutputsGiven()
	}
	_, problems := run.OutputSpec.Validate(run.Outputs)
	return problems
}

// outputsCheck is the outputs gate at the end of a turn. A turn that parks
// (a request or a reply waits) is not checked: the turn after the park is.
// cur is the run as the gate read it from the store, so an answer that
// landed a moment ago counts. fix is true when the run may get one more turn
// for its outputs.
func (s *Service) outputsCheck(ctx context.Context, run *Run) (cur *Run, problems job.FieldProblems, fix bool) {
	if s.mustPark(ctx, run.ID) {
		return run, nil, false
	}
	if cur, err := s.Get(ctx, run.ID); err == nil {
		run = cur
	}
	if problems = s.gateOutputs(ctx, run); len(problems) == 0 {
		if len(run.OutputSpec) > 0 {
			s.recordOutputsValid(ctx, run)
		}
		return run, nil, false
	}
	return run, problems, s.outputsFixAllowed(run)
}

// outputsFixAllowed reports whether the run may get one more turn for its
// outputs. The count is in the store, so a daemon restart allows no second fix.
func (s *Service) outputsFixAllowed(run *Run) bool {
	return run.OutputFixes < maxOutputFixes
}

// requestOutputsFix counts one fix turn of the outputs, then writes its run
// event. The count comes first: a crash after the send allows no second fix.
func (s *Service) requestOutputsFix(ctx context.Context, run *Run, source string, problems job.FieldProblems, text string) error {
	res, err := s.st.DB().ExecContext(ctx, `UPDATE runs SET output_fixes=output_fixes+1 WHERE id=?`, run.ID)
	if err != nil {
		return err
	}
	if n, _ := res.RowsAffected(); n == 0 {
		return sql.ErrNoRows
	}
	run.OutputFixes++
	b, _ := json.Marshal(run.Outputs)
	joined := strings.Join(problemLines(problems), "\n")
	s.AddEvent(ctx, run.ID, "outputs.fix_requested", source, map[string]string{
		"problems": joined, "attempt": strconv.Itoa(run.OutputFixes),
		"values": s.clip(run.ID, string(b), maxOutputsEvent), "message": text,
	})
	s.log.Warn("outputs.fix_requested", "id", run.ID, "attempt", run.OutputFixes, "problems", joined)
	return nil
}

// recordOutputsValid marks the outputs of a run as valid.
func (s *Service) recordOutputsValid(ctx context.Context, run *Run) {
	if _, err := s.st.DB().ExecContext(ctx, `UPDATE runs SET outputs_state=? WHERE id=?`, OutputsValid, run.ID); err != nil {
		s.log.Warn("outputs checked", "id", run.ID, "err", err)
	}
	s.AddEvent(ctx, run.ID, "outputs.checked", "trebi", map[string]string{"state": string(OutputsValid)})
	s.log.Info("outputs.checked", "id", run.ID, "state", OutputsValid)
}

// recordOutputsInvalid marks the outputs of a run as invalid, keeps why, and
// tells the run alert the reason.
func (s *Service) recordOutputsInvalid(ctx context.Context, run *Run, source string, problems job.FieldProblems) {
	if _, err := s.st.DB().ExecContext(ctx, `UPDATE runs SET outputs_state=? WHERE id=?`, OutputsInvalid, run.ID); err != nil {
		s.log.Warn("outputs invalid", "id", run.ID, "err", err)
	}
	s.AddEvent(ctx, run.ID, "outputs.invalid", source, map[string]any{"problems": problems, "values": run.Outputs})
	s.reportFailure(ctx, run.ID, source, outputsFailText(problems))
	s.log.Warn("outputs.invalid", "id", run.ID, "source", source, "problems", outputsFailText(problems))
	attrs := run.memoryAttrs()
	attrs["detail"] = outputsFailText(problems)
	if _, err := s.st.Append(ctx, store.BusEvent{
		Topic: "outputs.invalid", Entity: "run", EntityID: run.ID, Action: "updated",
		Attrs: attrs,
	}); err != nil {
		s.log.Warn("outputs.invalid append", "run", run.ID, "error", err)
	}
}

// setOutputs gives a run the values that its steps gave. It checks them and
// saves the valid ones. It writes no event: no agent answers.
func (s *Service) setOutputs(ctx context.Context, runID string, values map[string]any) job.FieldProblems {
	run, err := s.Get(ctx, runID)
	if err != nil {
		return job.FieldProblems{{Code: "read_failed", Message: err.Error()}}
	}
	typed, problems := run.OutputSpec.Validate(values)
	if len(values) == 0 {
		problems = noOutputsGiven()
	}
	state := OutputsPending
	if len(problems) == 0 {
		state = OutputsValid
	}
	if err := s.storeOutputs(ctx, runID, typed, state); err != nil {
		problems = append(problems, job.FieldProblem{Code: "store_failed", Message: err.Error()})
	}
	return problems
}

// storeOutputs saves the values of the outputs of a run, with its secrets
// hidden, and their state.
func (s *Service) storeOutputs(ctx context.Context, runID string, values map[string]any, state OutputsState) error {
	if values == nil {
		values = map[string]any{}
	}
	b, err := json.Marshal(values)
	if err != nil {
		return err
	}
	_, err = s.st.DB().ExecContext(ctx, `UPDATE runs SET outputs_json=?, outputs_state=? WHERE id=?`,
		string(s.Redactor(runID).Bytes(b)), string(state), runID)
	return err
}

// launchOutputsState is the outputs state of a new run with the contract spec.
func launchOutputsState(spec job.Outputs) OutputsState {
	if len(spec) == 0 {
		return OutputsNone
	}
	return OutputsPending
}

// stepOutputsState is the outputs state of one row of a step.
func stepOutputsState(r RunStep) OutputsState {
	switch {
	case r.Status == StepRunning:
		return OutputsPending
	case r.Status == StepFailed && r.EndReason == StepEndOutput:
		return OutputsInvalid
	case r.Status == StepOK || r.Status == StepCopied:
		return OutputsValid
	}
	return OutputsNone
}

// problemLines renders one problem for each line: the field, then the message.
func problemLines(problems job.FieldProblems) []string {
	out := make([]string, len(problems))
	for i, p := range problems {
		out[i] = p.Message
		if p.Field != "" {
			out[i] = p.Field + ": " + p.Message
		}
	}
	return out
}

// orEmptyMap gives an empty map for nil, so that the wire shows an object.
func orEmptyMap(m map[string]any) map[string]any {
	if m == nil {
		return map[string]any{}
	}
	return m
}

// outputsFixMessage is the prompt of one fix turn: one line for each problem,
// then the call that gives every declared output. A sentinel key adds the
// completion line of a pane or a fake harness.
func outputsFixMessage(spec job.Outputs, problems job.FieldProblems, sentinelKey string) string {
	lines := []string{outputsFixAsk}
	for _, p := range problems {
		line := p.Message
		if p.Field != "" {
			in, _ := spec.Get(p.Field)
			line = p.Field + ": " + in.Rule()
			if p.Code != "missing" {
				line += "; " + p.Message
			}
		}
		lines = append(lines, "- "+line+".")
	}
	last := "Call run.answer again with " + joinNames(spec.Names()) + "."
	if sentinelKey != "" {
		last += " Then print the completion line again: `" + CompletionSentinel(sentinelKey) + "`"
	}
	return strings.Join(append(lines, last), "\n")
}

// outputsFailText is the reason of a run that failed on its outputs, in plain
// words for the alert.
func outputsFailText(problems job.FieldProblems) string {
	parts := make([]string, len(problems))
	for i, p := range problems {
		if p.Field != "" {
			parts[i] = p.Field + " " + p.Message
		} else {
			parts[i] = p.Message
		}
	}
	text := "Outputs do not match: " + strings.Join(parts, "; ")
	if !strings.HasSuffix(text, ".") {
		text += "."
	}
	return text
}

// outputsHint is the prompt line of a launch of a job that declares outputs.
func outputsHint(spec job.Outputs) string {
	if len(spec) == 0 {
		return ""
	}
	return "When you finish, give these outputs with the tool action run.answer, or with `trebi run answer --field name=value`:\n" +
		spec.Text() + "\nEach call checks the values. End your turn only after the reply says \"Outputs valid\"."
}
