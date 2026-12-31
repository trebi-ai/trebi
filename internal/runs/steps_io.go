package runs

import (
	"bytes"
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"maps"
	"os"
	"slices"
	"strings"
	"time"

	"github.com/trebi-ai/trebi/internal/dispatch"
	"github.com/trebi-ai/trebi/internal/home"
	"github.com/trebi-ai/trebi/internal/job"
	"github.com/trebi-ai/trebi/internal/redact"
	"github.com/trebi-ai/trebi/internal/stepexec"
)

// StepPreview is what a try of a step starts with. A preview runs nothing,
// and its command shows a secret as the env key that holds it.
type StepPreview struct {
	StepID     string          `json:"step_id"`
	Type       job.StepType    `json:"type"`
	Command    string          `json:"command"`
	Stdin      json.RawMessage `json:"stdin,omitempty"`
	EnvKeys    []string        `json:"env_keys,omitempty"`
	Dir        string          `json:"dir"`
	OutputMode job.OutputMode  `json:"output_mode"`
}

// tryInput is what one try of a step starts with.
type tryInput struct {
	script string
	stdin  []byte
	env    map[string]string
}

// Texts of the outputs of a try (D6: plain words) and the part of the printed
// output that a read error shows.
const (
	stepOverText   = "The printed output is over 1 MiB."
	stepReadText   = "Trebi cannot read the outputs from the printed output: "
	stepExtractErr = "Read the text has an error: "
	stepNoOutputs  = "Read the text gave no outputs."
	stepDropped    = "[trebi: these outputs are not declared and are dropped: "
	stepHead       = 200
)

// ErrStepUnknown is a step id that the job does not have.
var ErrStepUnknown = errors.New("runs: unknown step")

// PreviewStep is the pure form of prepareTry: it renders the command and the
// input of a step, with seed as the outputs of the steps before it, and runs
// nothing.
func PreviewStep(j *job.Job, stepID string, seed StepSeed, inputs map[string]string, runID string) (StepPreview, error) {
	st, _, ok := j.Steps.Get(stepID)
	switch {
	case !j.IsSteps():
		return StepPreview{}, ErrNotSteps
	case !ok:
		return StepPreview{}, ErrStepUnknown
	}
	in, err := renderStep(st, job.StdinValues{Inputs: inputs, Declared: j.Inputs, Steps: seed,
		Run: map[string]string{"id": runID, "date": time.Now().Format(time.DateOnly), "job": j.Name}})
	if err != nil {
		return StepPreview{}, err
	}
	keys := slices.Sorted(maps.Keys(in.env))
	keys = append(keys, slices.Sorted(maps.Keys(st.Env))...)
	slices.Sort(keys)
	wd, _ := j.ResolvedWorkingDir(nil)
	return StepPreview{
		StepID: st.ID, Type: st.Type(), Command: in.script, Stdin: in.stdin, EnvKeys: keys,
		Dir: stepDir(st, wd), OutputMode: st.OutputMode(),
	}, nil
}

// renderStep is the command, the input and the env of one try of a step.
func renderStep(st job.Step, v job.StdinValues) (tryInput, error) {
	cmd, err := job.Command(st.Run).Render(job.CommandValues{Inputs: v.Inputs, Steps: v.Steps, Run: v.Run})
	if err != nil {
		return tryInput{}, err
	}
	stdin, err := st.Stdin(v)
	return tryInput{script: cmd.Script, stdin: stdin, env: cmd.Env}, err
}

// extractOutputs runs the extract expression of a step on its printed output.
// text is the error of the expression, or empty.
func extractOutputs(ctx context.Context, extract, stdout string, exit int) (map[string]any, string) {
	res := dispatch.EvalMatch(ctx, "", extract, map[string]any{"stdout": stdout, "exit": exit, "lines": strings.Split(stdout, "\n")})
	if res.Error != "" {
		return nil, stepExtractErr + res.Error
	}
	obj, _ := res.Extracted.(map[string]any)
	if obj == nil {
		return nil, stepNoOutputs
	}
	return obj, ""
}

// jsonOutputs reads one object from the printed output of a step. reason is
// empty when the object is read; else it says what is wrong with b.
func jsonOutputs(b []byte) (obj map[string]any, reason string) {
	b = bytes.TrimSpace(b)
	switch {
	case len(b) == 0:
		return nil, "it is empty"
	case b[0] != '{':
		return nil, "it is not one object in braces"
	}
	dec := json.NewDecoder(bytes.NewReader(b))
	dec.UseNumber()
	var val, more any
	if err := dec.Decode(&val); err != nil {
		var syn *json.SyntaxError
		if errors.As(err, &syn) && syn.Offset < int64(len(b)) {
			return nil, fmt.Sprintf("there is a character that does not fit at position %d", syn.Offset)
		}
		return nil, "it ends before the object is complete"
	}
	if err := dec.Decode(&more); !errors.Is(err, io.EOF) {
		return nil, "there is more text after the object"
	}
	obj, _ = val.(map[string]any) // b starts with { and parses: the value is an object
	return obj, ""
}

// TestedOutputs gives the output types of the values that the last good test
// of a step printed, also of those that the step does not declare. It reads the
// redacted copy. A prompt prints nothing, so its outputs count. A test of
// another action does not count.
func (s *Service) TestedOutputs(ctx context.Context, jobID string, st job.Step) (map[string]string, error) {
	row, err := scanStep(s.st.DB().QueryRowContext(ctx, stepCols+` FROM run_steps WHERE step_id = ? AND status = ?
		AND run_id IN (SELECT id FROM runs WHERE job_id = ? AND role = ? AND from_step = ?) ORDER BY run_id DESC, try DESC LIMIT 1`,
		st.ID, StepOK, jobID, RoleTest, st.ID))
	if errors.Is(err, sql.ErrNoRows) {
		return nil, nil
	} else if err != nil {
		return nil, err
	}
	plan, err := s.RunStepPlan(ctx, row.RunID)
	if err != nil {
		return nil, err
	}
	was, _, _ := plan.Steps.Get(st.ID)
	if was.Type() != st.Type() || was.Connection != st.Connection || was.Action != st.Action {
		return nil, nil
	}
	out := fileHead(home.RunStepOutPath(row.RunID, st.ID, row.Try), stepexec.DefaultParseCap)
	values, _ := jsonOutputs(out)
	if was.OutputMode() == job.OutputText {
		exit := 0
		if row.ExitCode != nil {
			exit = *row.ExitCode
		}
		values, _ = extractOutputs(ctx, was.Extract, string(out), exit)
	}
	if values == nil {
		values = row.Outputs
	}
	return job.OutputTypes(values), nil
}

// prepareTry renders the command of a try, writes the file of its input and
// gives its spec with the env that holds the secret references of the
// command. A raw copy of the printed output serves the outputs of the step,
// or the match of a check step.
func (r *stepRun) prepareTry(st job.Step, try int, sc stepScope) (stepexec.Spec, map[string]string, error) {
	in, err := renderStep(st, job.StdinValues{Inputs: r.run.Inputs, Declared: r.plan.Inputs, Steps: sc.Steps, Run: sc.Run})
	if err != nil {
		return stepexec.Spec{}, nil, err
	}
	spec := r.paths(st.ID, try)
	spec.Script = in.script
	if in.stdin != nil {
		spec.StdinPath = stepTryPath(r.run.ID, st.ID, try, stepStdinSuffix)
		if err := os.WriteFile(spec.StdinPath, in.stdin, 0o600); err != nil {
			return spec, nil, err
		}
	}
	if parses(st) {
		spec.ParsePath = stepTryPath(r.run.ID, st.ID, try, stepRawSuffix)
	}
	return spec, in.env, nil
}

// parses reports whether a try of the step keeps a raw copy of its printed
// output: for its outputs, or for the match of a check step.
func parses(st job.Step) bool {
	return st.OutputMode() != job.OutputNone || st.Type() == job.StepCheck
}

// readOutputs reads the outputs of a try that ended with exit 0 from its raw
// printed output, checks them against the outputs of the step and puts them
// on the row. A printed output that does not fit ends the try failed with
// end output, which gets no retry. The raw copy is removed after the read;
// the redacted copy of the printed output stays (D11).
func (r *stepRun) readOutputs(ctx context.Context, st job.Step, row RunStep, res stepexec.Result) RunStep {
	if st.OutputMode() == job.OutputNone {
		return row
	}
	raw := stepTryPath(row.RunID, row.StepID, row.Try, stepRawSuffix)
	defer func() { _ = os.Remove(raw) }() // a work file; the redacted copy stays
	fail := func(text string) RunStep {
		row.Status, row.EndReason, row.Error = StepFailed, StepEndOutput, text
		return row
	}
	if res.ParseOver {
		return fail(stepOverText)
	}
	b, _ := os.ReadFile(raw) // a missing file reads as an empty printed output
	var obj map[string]any
	var reason string
	if st.OutputMode() == job.OutputText {
		if obj, reason = extractOutputs(ctx, st.Extract, string(b), res.Exit); reason != "" {
			return fail(reason)
		}
	} else if obj, reason = jsonOutputs(b); reason != "" {
		text := stepReadText + reason
		if head := strings.TrimRight(r.svc.clip(r.run.ID, string(b), stepHead), "\n"); head != "" {
			text += "\n" + head
		}
		return fail(text)
	}
	values, problems := st.Gives().Validate(obj)
	if len(problems) > 0 {
		return fail(problems.Error())
	}
	red := r.svc.Redactor(r.run.ID)
	for k, v := range values {
		values[k] = redactValue(red, v)
	}
	row.Outputs, row.LogBytes = values, row.LogBytes+r.noteDropped(st, row, obj)
	return row
}

// redactValue hides the secrets in the text of v, also in a list or a map at
// any depth.
func redactValue(red *redact.Set, v any) any {
	switch x := v.(type) {
	case string:
		return red.String(x)
	case []any:
		for i := range x {
			x[i] = redactValue(red, x[i])
		}
	case map[string]any:
		for k := range x {
			x[k] = redactValue(red, x[k])
		}
	}
	return v
}

// noteDropped writes one line at the end of the log of a try for each output
// that the step does not declare. It gives the size of the line.
func (r *stepRun) noteDropped(st job.Step, row RunStep, obj map[string]any) int64 {
	var dropped []string
	gives := st.Gives()
	for k := range obj {
		if _, ok := gives.Get(k); !ok {
			dropped = append(dropped, k)
		}
	}
	if len(dropped) == 0 {
		return 0
	}
	slices.Sort(dropped)
	line := r.svc.Redactor(r.run.ID).String(stepDropped+strings.Join(dropped, ", ")+"]") + "\n"
	f, err := os.OpenFile(home.RunStepLogPath(row.RunID, row.StepID, row.Try), os.O_APPEND|os.O_CREATE|os.O_WRONLY, 0o600)
	if err != nil {
		return 0
	}
	defer f.Close()
	_, _ = f.WriteString(line) // the note helps a person; a lost note changes no result
	return int64(len(line))
}
