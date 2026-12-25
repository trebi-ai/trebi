package job

import (
	"bytes"
	"cmp"
	"encoding/json"
	"errors"
	"fmt"
	"math"
	"regexp"
	"slices"
	"strings"
	"time"

	"github.com/trebi-ai/trebi/internal/dispatch"
	"gopkg.in/yaml.v3"
)

// StepType is the type of a step. Step.Type() reads it from the keys of the
// step; the file does not hold it.
type StepType string

// NoAnswer says what an ask step does when no answer comes in time.
type NoAnswer string

// OnFail says what happens after a step fails, or after a step job fails.
type OnFail string

// Retry is the retry rule of a step. Attempts is the total number of tries.
type Retry struct {
	Attempts int     `json:"attempts,omitempty" yaml:"attempts,omitempty"` // 1..maxStepTries; 0 means 1
	Delay    string  `json:"delay,omitempty" yaml:"delay,omitempty"`       // a Go duration; the default is 10s
	Backoff  float64 `json:"backoff,omitempty" yaml:"backoff,omitempty"`   // 1 or more; the default is 1
	OnExit   []int   `json:"on_exit,omitempty" yaml:"on_exit,omitempty"`   // retry only these exit codes
}

// StepInput is one input of a step: a reference to a value, or a literal.
type StepInput struct {
	Name  string `json:"name"`
	Ref   string `json:"ref,omitempty"`   // steps.<id>.<field> | inputs.<name> | run.<key>
	Value any    `json:"value,omitempty"` // a literal scalar when Ref is empty
}

// StepInputs is the inputs block of a step in file order.
type StepInputs []StepInput

// Outputs is the field contract of the outputs of a step. The keys are the
// keys of an input. An output has no default.
type Outputs []Input

// FieldProblem is one output that does not fit its field. Code is missing,
// type, enum, min, max, format, not_object, or too_large.
type FieldProblem struct {
	Field   string `json:"field"`
	Code    string `json:"code"`
	Message string `json:"message"`
}

// FieldProblems is the list of the output problems of one step or run.
type FieldProblems []FieldProblem

// Step is one step of the steps block. A step job has steps in place of a
// prompt.
type Step struct {
	ID         string            `json:"id"`
	Name       string            `json:"name,omitempty"`
	Run        string            `json:"run,omitempty"`
	Match      string            `json:"match,omitempty"`
	Extract    string            `json:"extract,omitempty"`
	AllowExit  []int             `json:"allow_exit,omitempty"`
	Prompt     string            `json:"prompt,omitempty"`      // T2b
	PromptFile string            `json:"prompt_file,omitempty"` // T2b
	Harness    HarnessSpec       `json:"harness,omitempty"`     // T2b
	Model      string            `json:"model,omitempty"`       // T2b
	Job        string            `json:"job,omitempty"`         // T2c
	Ask        string            `json:"ask,omitempty"`         // the question to a person
	Options    []string          `json:"options,omitempty"`     // ask: pick one of these
	Answer     string            `json:"answer,omitempty"`      // ask: "text" to type a text
	NoAnswer   NoAnswer          `json:"no_answer,omitempty"`   // ask: NoAnswerStop when empty
	Inputs     StepInputs        `json:"inputs,omitempty"`
	Outputs    Outputs           `json:"outputs,omitempty"`
	Retry      Retry             `json:"retry,omitempty"`
	Timeout    string            `json:"timeout,omitempty"` // no default; the run max_duration stops a step that hangs
	OnFail     OnFail            `json:"on_fail,omitempty"`
	If         string            `json:"if,omitempty"`
	Cwd        string            `json:"cwd,omitempty"`
	Env        map[string]string `json:"env,omitempty"`

	// faults are the problems of the step in the file. Issues reports them.
	faults []Issue
}

// Steps is the steps block in file order.
type Steps []Step

// OutputMode is how a step gives its outputs.
type OutputMode string

// StdinValues are the values that the inputs block of a step reads. Declared
// is the inputs block of the job: it gives the type of a run input.
type StdinValues struct {
	Inputs   map[string]string
	Declared Inputs
	Steps    map[string]map[string]any
	Run      map[string]string
}

// StepRef is one value of a step that another step reads.
type StepRef struct {
	From  string // the step that reads the value
	Key   string // "run" | "if" | "inputs.<name>" | "prompt" | "ask"
	Step  string // the step that gives the value
	Field string // the output field
}

// valueRef is one value that a step reads: a scope and a path.
type valueRef struct {
	key   string // "run", "if", or "inputs.<name>"
	scope string // inputs, steps, run, or secrets
	path  string // the input name, <id>.<field>, the run key, or the secret name
}

// stepParser reads one step. at and label name the step in its issues.
type stepParser struct {
	Step
	at, label string
}

const (
	StepCommand StepType = "command" // run:
	StepCheck   StepType = "check"   // run: and match:
	StepPrompt  StepType = "prompt"  // prompt: or prompt_file:
	StepJob     StepType = "job"     // job:
	StepAsk     StepType = "ask"     // ask:
)

const (
	NoAnswerStop   NoAnswer = "stop"   // the step fails; the default
	NoAnswerReject NoAnswer = "reject" // the step goes on as if the person rejects
)

// The words of the answers of an ask step.
const (
	AnswerText    = "text" // the answer key: the person types a text
	AnswerApprove = "approve"
	AnswerReject  = "reject"
)

// DefaultAskTimeout is the longest wait of an ask step that sets no timeout.
const DefaultAskTimeout = 24 * time.Hour

const (
	OnFailStop     OnFail = "stop"     // step level; the default
	OnFailContinue OnFail = "continue" // step level
	OnFailAgent    OnFail = "agent"    // step and job level; the job default when the job has an owner
	OnFailAlert    OnFail = "alert"    // job level only: no wake, the inbox alert as today
)

// The output modes of a step.
const (
	OutputNone OutputMode = "none" // no outputs; the printed output is kept as it is
	OutputJSON OutputMode = "json" // the printed output is one object
	OutputText OutputMode = "text" // extract reads the printed output
)

// MaxStepInput is the most that the input of a step holds.
const MaxStepInput = 1 << 20

// RuntimeSteps is the runtime of a job that holds steps in place of a prompt.
const RuntimeSteps = "steps"

// StepWhenID is the id of the step row of a when: gate. A step cannot use it.
const StepWhenID = "when"

// Limits of the retry key.
const (
	maxStepTries = 10
	retryDelay   = 10 * time.Second

	minAskOptions = 2
	maxAskOptions = 50
)

var (
	stepIDRe       = regexp.MustCompile(`^[a-z][a-z0-9_]{0,39}$`)
	stepInputRefRe = regexp.MustCompile(`^(steps\.[a-z][a-z0-9_]*\.[A-Za-z_]\w*|inputs\.[A-Za-z_]\w*|run\.(id|date|job))$`)
	ifStepRefRe    = regexp.MustCompile(`\bsteps\.([a-z][a-z0-9_]*)\.([A-Za-z_][A-Za-z0-9_]*)`)
	ifAlwaysRe     = regexp.MustCompile(`\balways\s*\(`)

	// ErrStepValueMissing is an input of a step that reads a value which no earlier step gave.
	ErrStepValueMissing = errors.New("the step needs a value that is not there")
)

// stepKeys are the keys of one step, in the order that the writer uses.
var stepKeys = []string{ //nolint:gochecknoglobals // static key list
	"id", "name", "run", "match", "extract", "allow_exit", "prompt", "prompt_file", "harness", "model",
	"job", "ask", "options", "answer", "no_answer", "inputs", "outputs", "if", "timeout", "retry", "on_fail", "cwd", "env",
}

// IsSteps reports whether the job runs steps in place of a prompt.
func (j *Job) IsSteps() bool { return j != nil && j.Runtime == RuntimeSteps }

// StepRefs lists each value of a step that another step reads, in file order.
func (j *Job) StepRefs() []StepRef {
	var out []StepRef
	for _, s := range j.Steps {
		refs, _ := s.refs()
		for _, r := range refs {
			if r.scope != "steps" {
				continue
			}
			id, field, _ := strings.Cut(r.path, ".")
			out = append(out, StepRef{From: s.ID, Key: r.key, Step: id, Field: field})
		}
	}
	return out
}

// Type reads the type of the step from its keys. Empty when no key gives a type.
func (s Step) Type() StepType {
	switch {
	case s.Ask != "":
		return StepAsk
	case s.Job != "":
		return StepJob
	case s.Prompt != "" || s.PromptFile != "":
		return StepPrompt
	case s.Run == "":
		return ""
	case s.Match != "":
		return StepCheck
	}
	return StepCommand
}

// TimeoutD is the time limit of the step. Zero when the step sets none: the
// run max_duration stops the step.
func (s Step) TimeoutD() time.Duration {
	if d, err := time.ParseDuration(s.Timeout); err == nil && d > 0 {
		return d
	}
	return 0
}

// AskLimit is the longest wait of an ask step.
func (s Step) AskLimit() time.Duration { return cmp.Or(s.TimeoutD(), DefaultAskTimeout) }

// Gives lists the outputs that a later step can read: those that the step
// declares, or the answer and the note of an ask step.
func (s Step) Gives() Outputs {
	if s.Type() != StepAsk {
		return s.Outputs
	}
	answer := Input{Name: "answer", Type: InputString, Required: true}
	switch {
	case len(s.Options) > 0:
		answer.Enum = append(slices.Clone(s.Options), AnswerReject)
	case s.Answer == AnswerText:
		answer.Format = FormatMultiline
	default:
		answer.Enum = []string{AnswerApprove, AnswerReject}
	}
	return Outputs{answer, {Name: "note", Type: InputString, Format: FormatMultiline}}
}

// HandlesAnswer reports whether the step runs after a reject of the ask step
// askID: its if: reads a value of that step, or calls always().
func (s Step) HandlesAnswer(askID string) bool {
	if ifAlwaysRe.MatchString(s.If) {
		return true
	}
	return slices.ContainsFunc(ifStepRefRe.FindAllStringSubmatch(s.If, -1), func(m []string) bool { return m[1] == askID })
}

// Tries is the total number of tries of the step. One when the step sets none.
func (r Retry) Tries() int {
	if r.Attempts > 0 {
		return r.Attempts
	}
	return 1
}

// Wait is the time between the end of try failedTry and the start of the next
// try. Each next wait is Backoff times longer.
func (r Retry) Wait(failedTry int) time.Duration {
	delay := retryDelay
	if d, err := time.ParseDuration(r.Delay); err == nil {
		delay = d
	}
	return time.Duration(float64(delay) * math.Pow(max(r.Backoff, 1), float64(failedTry-1)))
}

// Retries reports whether a failed try gets another try. A timeout gets one
// only when on_exit is empty.
func (r Retry) Retries(exit int, timedOut bool) bool {
	if len(r.OnExit) == 0 {
		return true
	}
	return !timedOut && slices.Contains(r.OnExit, exit)
}

// isZero reports whether the file sets no retry key.
func (r Retry) isZero() bool {
	return r.Attempts == 0 && r.Delay == "" && r.Backoff == 0 && len(r.OnExit) == 0
}

// Get returns the step of an id with its position in the list.
func (l Steps) Get(id string) (Step, int, bool) {
	for i, s := range l {
		if s.ID == id {
			return s, i, true
		}
	}
	return Step{}, 0, false
}

// UnmarshalYAML reads a list of steps in file order. A fault in one step
// stays on the step for Issues.
func (l *Steps) UnmarshalYAML(n *yaml.Node) error {
	if n.Kind != yaml.SequenceNode {
		return errors.New("steps: want a list of steps")
	}
	out := make(Steps, 0, len(n.Content))
	for i, item := range n.Content {
		out = append(out, parseStep(i, item))
	}
	*l = out
	return nil
}

// MarshalYAML writes each step as a block mapping in the order of stepKeys.
func (l Steps) MarshalYAML() (any, error) {
	node := &yaml.Node{Kind: yaml.SequenceNode}
	for _, s := range l {
		item, err := s.yamlNode()
		if err != nil {
			return nil, err
		}
		node.Content = append(node.Content, item)
	}
	return node, nil
}

// MarshalYAML writes the map in order. A reference is its text. A literal
// that reads as a reference is {value: <text>}.
func (m StepInputs) MarshalYAML() (any, error) {
	node := &yaml.Node{Kind: yaml.MappingNode}
	for _, in := range m {
		val := &yaml.Node{}
		switch {
		case in.Ref != "":
			val.Kind, val.Value = yaml.ScalarNode, in.Ref
		case readsAsRef(in.Value):
			val.Kind, val.Style = yaml.MappingNode, yaml.FlowStyle
			val.Content = []*yaml.Node{{Kind: yaml.ScalarNode, Value: "value"}, {}}
			if err := val.Content[1].Encode(in.Value); err != nil {
				return nil, err
			}
		default:
			if err := val.Encode(in.Value); err != nil {
				return nil, err
			}
		}
		node.Content = append(node.Content, &yaml.Node{Kind: yaml.ScalarNode, Value: in.Name}, val)
	}
	return node, nil
}

// UnmarshalYAML reads a mapping of input name to a value in order.
func (m *StepInputs) UnmarshalYAML(n *yaml.Node) error {
	faults, err := m.parse("inputs", "inputs", n)
	if err != nil {
		return err
	}
	if len(faults) > 0 {
		return errors.New(faults[0].Message)
	}
	return nil
}

// MarshalJSON writes an object in order: each input name with its reference
// or its value.
func (m StepInputs) MarshalJSON() ([]byte, error) {
	var b bytes.Buffer
	b.WriteByte('{')
	for i, in := range m {
		if i > 0 {
			b.WriteByte(',')
		}
		k, _ := json.Marshal(in.Name)
		v, err := json.Marshal(struct {
			Ref   string `json:"ref,omitempty"`
			Value any    `json:"value,omitempty"`
		}{in.Ref, in.Value})
		if err != nil {
			return nil, err
		}
		b.Write(k)
		b.WriteByte(':')
		b.Write(v)
	}
	b.WriteByte('}')
	return b.Bytes(), nil
}

// UnmarshalJSON reads an object in order. Each value is {ref} or {value}.
func (m *StepInputs) UnmarshalJSON(data []byte) error {
	dec := json.NewDecoder(bytes.NewReader(data))
	tok, err := dec.Token()
	if err != nil {
		return err
	}
	if tok == nil {
		*m = nil
		return nil
	}
	if d, ok := tok.(json.Delim); !ok || d != '{' {
		return errors.New("inputs: want an object of input name to {ref} or {value}")
	}
	out := StepInputs{}
	for dec.More() {
		name, err := dec.Token()
		if err != nil {
			return err
		}
		var in StepInput
		if err := dec.Decode(&in); err != nil {
			return err
		}
		in.Name = name.(string)
		out = append(out, in)
	}
	*m = out
	return nil
}

// UnmarshalYAML reads a mapping of output name to its keys in file order.
func (o *Outputs) UnmarshalYAML(n *yaml.Node) error {
	fields, err := parseFields(fieldOutput, "outputs", n)
	if err != nil {
		return err
	}
	*o = fields
	return nil
}

// MarshalYAML writes the block as the inputs block writes it.
func (o Outputs) MarshalYAML() (any, error) { return fieldMap(o), nil }

// Validate checks the outputs of a step against the contract. It returns the
// typed values of the declared fields; the other keys of raw are dropped. An
// empty contract takes raw as it is.
func (o Outputs) Validate(raw map[string]any) (map[string]any, FieldProblems) {
	if len(o) == 0 {
		return raw, nil
	}
	values := make(map[string]any, len(o))
	var problems FieldProblems
	for _, in := range o {
		v, ok := raw[in.Name]
		if !ok || blank(v) {
			if in.Required {
				problems = append(problems, FieldProblem{Field: in.Name, Code: "missing", Message: "is required and has no value"})
			}
			continue
		}
		typed, fault := in.coerce(v)
		switch {
		case fault != nil:
			problems = append(problems, FieldProblem{Field: in.Name, Code: fault.code, Message: fault.msg})
		case in.Format != FormatMultiline && strings.Contains(RenderValue(v), "\n"):
			problems = append(problems, FieldProblem{Field: in.Name, Code: "format", Message: "has more than one line; the field takes one line"})
		default:
			values[in.Name] = typed
		}
	}
	return values, problems
}

// Error joins the problems, one line for each.
func (p FieldProblems) Error() string {
	lines := make([]string, len(p))
	for i, pr := range p {
		lines[i] = "outputs." + pr.Field + ": " + pr.Message
	}
	return strings.Join(lines, "\n")
}

// OutputMode says how the step gives its outputs. A step with no outputs
// gives none; that is also a check step.
func (s Step) OutputMode() OutputMode {
	switch {
	case len(s.Outputs) == 0:
		return OutputNone
	case s.Extract != "":
		return OutputText
	}
	return OutputJSON
}

// Stdin is the input of the step: one object with a value for each entry of
// its inputs block. It is nil when the step has no inputs.
func (s Step) Stdin(v StdinValues) ([]byte, error) {
	obj, err := s.InputValues(v)
	if err != nil || obj == nil {
		return nil, err
	}
	b, err := json.Marshal(obj)
	if err != nil {
		return nil, fmt.Errorf("the input of the step: %w", err)
	}
	if len(b) > MaxStepInput {
		return nil, errors.New("the input of the step is over 1 MiB")
	}
	return b, nil
}

// InputValues is the input of the step as a map: one value for each entry
// of its inputs block. It is nil when the step has no inputs.
func (s Step) InputValues(v StdinValues) (map[string]any, error) {
	if len(s.Inputs) == 0 {
		return nil, nil
	}
	obj := make(map[string]any, len(s.Inputs))
	for _, in := range s.Inputs {
		val, err := v.inputValue(in)
		if err != nil {
			return nil, err
		}
		obj[in.Name] = val
	}
	return obj, nil
}

// inputValue is the value of one entry of the inputs block. A reference keeps
// the type of its value; a literal keeps the type that the file gives it.
func (v StdinValues) inputValue(in StepInput) (any, error) {
	if in.Ref != "" {
		scope, path, _ := strings.Cut(in.Ref, ".")
		switch scope {
		case "steps":
			return stepValue(v.Steps, in.Ref, ErrStepValueMissing)
		case "inputs":
			if d, ok := v.Declared.Get(path); ok {
				return d.Coerce(v.Inputs[path])
			}
			return v.Inputs[path], nil
		case "run":
			return v.Run[path], nil
		}
		return nil, fmt.Errorf("%w: %s", ErrStepValueMissing, in.Ref)
	}
	if text, ok := in.Value.(string); ok && strings.Contains(text, "{{") {
		return v.render(text)
	}
	return in.Value, nil
}

// render fills the {{ }} parts of a literal with their values as plain text.
// A secret has no text: it goes in with env and never into the input.
func (v StdinValues) render(text string) (string, error) {
	c := CommandValues{Inputs: v.Inputs, Steps: v.Steps, Run: v.Run}
	var err error
	out := templateRe.ReplaceAllStringFunc(text, func(m string) string {
		scope, path, _ := strings.Cut(strings.TrimSpace(m[2:len(m)-2]), ".")
		if scope == "secrets" {
			err = errors.New("a secret cannot go into the input of a step; pass it with env")
			return ""
		}
		var s string
		if s, err = c.text(scope, path); err != nil {
			return ""
		}
		return s
	})
	return out, err
}

// issues checks each step and each value that a step reads. inputs are the
// declared inputs of the job.
func (l Steps) issues(inputs Inputs) IssueList {
	var out IssueList
	seen := map[string]bool{}
	for i, s := range l {
		at, label := stepPos(i, s.ID)
		add := func(key, code, sev, msg string) {
			out = append(out, stepIssue(at, label, key, code, sev, msg))
		}
		refs, faults := s.refs()
		out = append(out, s.faults...)
		for _, f := range s.Outputs {
			out = append(out, f.faults...)
		}
		for _, is := range faults {
			add("run", is.Code, is.Severity, is.Message)
		}
		out = append(out, s.idIssues(at, label, seen)...)
		out = append(out, s.typeIssues(at, label)...)
		out = append(out, s.ruleIssues(at, label)...)
		out = append(out, s.exprIssues(at, label)...)
		out = append(out, s.promptIssues(i, inputs)...)
		for _, r := range refs {
			out = append(out, l.refIssues(i, r, inputs)...)
		}
	}
	return out
}

// refIssues checks one value that the step at i reads. It gives nil when the
// value is fine.
func (l Steps) refIssues(i int, r valueRef, inputs Inputs) IssueList {
	at, label := stepPos(i, l[i].ID)
	one := func(code, sev, msg string) IssueList {
		return IssueList{stepIssue(at, label, r.key, code, sev, msg)}
	}
	switch r.scope {
	case "steps":
		id, field, _ := strings.Cut(r.path, ".")
		target, ti, ok := l.Get(id)
		switch {
		case !ok:
			return one(CodeStepRef, SeverityError, fmt.Sprintf("reads a value from step %s, which is not in this job", id))
		case ti >= i:
			return one(CodeStepRef, SeverityError, fmt.Sprintf("reads a value from step %s, which is not before this step; a step reads only the steps before it", id))
		}
		// An if: expression also reads the status and the exit of a step.
		if r.key == "if" && (field == "status" || field == "exit") {
			return nil
		}
		// The outputs of a Job step are those of the job that it calls. This
		// check cannot see that job: StepJobIssues reads them.
		if target.Type() != StepJob {
			if _, ok := target.Gives().Get(field); !ok {
				return one(CodeStepOutputUnknown, SeverityError, fmt.Sprintf("a value from step %s that it does not give (%s)", id, field))
			}
		}
		if target.OnFail == OnFailContinue || target.If != "" {
			return one(CodeStepRefMaybeEmpty, SeverityWarning, fmt.Sprintf("a value from step %s, which can fail and go on or can be skipped; the value can be empty", id))
		}
	case "inputs":
		if _, ok := inputs.Get(r.path); !ok {
			return one(CodeStepRef, SeverityWarning, fmt.Sprintf("inputs.%s is not an input of this job; the run form shows it as free text", r.path))
		}
	}
	return nil
}

// text is the key and the text of the step that takes values as a prompt
// does: the inline prompt, or the question of an ask step.
func (s Step) text() (key, text string) {
	switch s.Type() {
	case StepPrompt:
		return "prompt", s.Prompt
	case StepAsk:
		return "ask", s.Ask
	}
	return "", ""
}

// refs lists the values that the step reads: run:, the parts of an inline
// prompt: or of ask: that have a scope, then if:, then inputs:. The issues are those of
// the run: text.
func (s Step) refs() ([]valueRef, []Issue) {
	cmd, issues := Command(s.Run).Refs()
	var out []valueRef
	for _, r := range cmd {
		out = append(out, valueRef{key: "run", scope: r.Scope, path: r.Path})
	}
	key, text := s.text()
	parts, _ := PromptRefs(text)
	for _, r := range parts {
		if r.Path != "" {
			out = append(out, valueRef{key: key, scope: r.Scope, path: r.Path})
		}
	}
	for _, m := range ifStepRefRe.FindAllStringSubmatch(s.If, -1) {
		out = append(out, valueRef{key: "if", scope: "steps", path: m[1] + "." + m[2]})
	}
	for _, in := range s.Inputs {
		if scope, path, ok := strings.Cut(in.Ref, "."); ok {
			out = append(out, valueRef{key: "inputs." + in.Name, scope: scope, path: path})
		}
	}
	return out, issues
}

// idIssues checks the id of the step. seen holds the ids of the steps before it.
func (s Step) idIssues(at, label string, seen map[string]bool) IssueList {
	msg := ""
	switch {
	case s.ID == "":
		msg = "add an id"
	case !stepIDRe.MatchString(s.ID):
		msg = "the id must start with a lowercase letter, use lowercase letters, digits, and _ only, and have at most 40 characters"
	case s.ID == StepWhenID:
		msg = `"when" is a name that Trebi uses; use another id`
	case seen[s.ID]:
		msg = "another step has this id; each step needs its own"
	}
	seen[s.ID] = true
	if msg == "" {
		return nil
	}
	return IssueList{stepIssue(at, label, "id", CodeStepInvalid, SeverityError, msg)}
}

// typeIssues checks that the step has one type and that its keys fit the type.
func (s Step) typeIssues(at, label string) IssueList {
	var out IssueList
	add := func(key, msg string) {
		out = append(out, stepIssue(at, label, key, CodeStepInvalid, SeverityError, msg))
	}
	kinds := 0
	for _, has := range []bool{s.Job != "", s.Prompt != "" || s.PromptFile != "", s.Run != "", s.Ask != ""} {
		if has {
			kinds++
		}
	}
	switch {
	case kinds == 0:
		add("", "set run, prompt, job, or ask to say what the step does")
	case kinds > 1:
		add("", "use only one of run, prompt, job, and ask in a step")
	case s.Type() == StepCheck && len(s.Outputs) > 0:
		add("outputs", "a check step gives no outputs; remove outputs")
	case s.Type() == StepCommand && s.Extract != "" && len(s.Outputs) == 0:
		add("extract", "extract needs outputs; declare the fields that extract gives")
	}
	for _, k := range []struct{ key, text string }{{"match", s.Match}, {"extract", s.Extract}} {
		if s.Run == "" && k.text != "" {
			add(k.key, k.key+" needs run")
		}
	}
	return append(out, s.askIssues(at, label)...)
}

// askIssues checks the keys of an ask step, and that no other step has them.
func (s Step) askIssues(at, label string) IssueList {
	var out IssueList
	add := func(key, msg string) {
		out = append(out, stepIssue(at, label, key, CodeStepInvalid, SeverityError, msg))
	}
	if s.Ask == "" {
		for _, k := range []struct {
			key string
			set bool
		}{{"options", len(s.Options) > 0}, {"answer", s.Answer != ""}, {"no_answer", s.NoAnswer != ""}} {
			if k.set {
				add(k.key, k.key+" needs ask")
			}
		}
		return out
	}
	switch {
	case len(s.Options) > 0 && s.Answer != "":
		add("answer", "use only one of options and answer")
	case s.Answer != "" && s.Answer != AnswerText:
		add("answer", "use text, or remove answer to ask for approve or reject")
	}
	if msg := s.optionsFault(); msg != "" {
		add("options", msg)
	}
	switch s.NoAnswer {
	case "", NoAnswerStop, NoAnswerReject:
	default:
		add("no_answer", "use stop or reject")
	}
	if len(s.Outputs) > 0 {
		add("outputs", "an ask step gives answer and note; remove outputs")
	}
	if !s.Retry.isZero() {
		add("retry", "an ask step asks one time; remove retry")
	}
	if s.OnFail == OnFailContinue {
		add("on_fail", "an ask step cannot use continue; use no_answer: reject to go on with no answer")
	}
	return out
}

// optionsFault is the first problem of the options of an ask step.
func (s Step) optionsFault() string {
	if s.Options == nil {
		return ""
	}
	if n := len(s.Options); n < minAskOptions || n > maxAskOptions {
		return fmt.Sprintf("give %d to %d options", minAskOptions, maxAskOptions)
	}
	seen := map[string]bool{}
	for _, o := range s.Options {
		switch o = strings.TrimSpace(o); {
		case o == "":
			return "an option has no text"
		case strings.EqualFold(o, AnswerReject):
			return "each question has Reject; remove the option " + o
		case seen[o]:
			return "the option " + o + " is there two times"
		}
		seen[o] = true
	}
	return ""
}

// ruleIssues checks the retry, the time limit, and on_fail of the step.
func (s Step) ruleIssues(at, label string) IssueList {
	var out IssueList
	add := func(key, msg string) {
		out = append(out, stepIssue(at, label, key, CodeStepInvalid, SeverityError, msg))
	}
	if s.Timeout != "" && !positiveDuration(s.Timeout) {
		add("timeout", "use a time such as 20m or 1h30m")
	}
	if r := s.Retry; r.Delay != "" && !positiveDuration(r.Delay) {
		add("retry.delay", "use a time such as 30s or 1m")
	}
	if r := s.Retry; r.Attempts < 0 || r.Attempts > maxStepTries {
		add("retry.attempts", fmt.Sprintf("use a number from 1 to %d", maxStepTries))
	}
	if r := s.Retry; r.Backoff != 0 && r.Backoff < 1 {
		add("retry.backoff", "use 1 or more")
	}
	switch s.OnFail {
	case "", OnFailStop, OnFailContinue, OnFailAgent:
	case OnFailAlert:
		add("on_fail", "a step cannot use alert; use stop, continue, or agent")
	default:
		add("on_fail", "use stop, continue, or agent")
	}
	return out
}

// exprIssues checks that if, match, and extract are one expression that parses.
func (s Step) exprIssues(at, label string) IssueList {
	var out IssueList
	for _, k := range []struct{ key, text string }{{"if", s.If}, {"match", s.Match}, {"extract", s.Extract}} {
		if k.text == "" {
			continue
		}
		if err := dispatch.CompileExpr(k.text); err != nil {
			out = append(out, stepIssue(at, label, k.key, CodeStepInvalid, SeverityError, fmt.Sprintf("the %s expression has an error: %v", k.key, err)))
		}
	}
	return out
}

// yamlNode writes the keys of the step that are set, in the order of stepKeys.
func (s Step) yamlNode() (*yaml.Node, error) {
	node := &yaml.Node{Kind: yaml.MappingNode}
	retry, retrySet := s.Retry.yamlValue()
	for _, k := range []struct {
		key string
		val any
		set bool
	}{
		{"id", s.ID, s.ID != ""},
		{"name", s.Name, s.Name != ""},
		{"run", s.Run, s.Run != ""},
		{"match", s.Match, s.Match != ""},
		{"extract", s.Extract, s.Extract != ""},
		{"allow_exit", s.AllowExit, len(s.AllowExit) > 0},
		{"prompt", s.Prompt, s.Prompt != ""},
		{"prompt_file", s.PromptFile, s.PromptFile != ""},
		{"harness", s.Harness, s.Harness.Name != ""},
		{"model", s.Model, s.Model != ""},
		{"job", s.Job, s.Job != ""},
		{"ask", s.Ask, s.Ask != ""},
		{"options", s.Options, len(s.Options) > 0},
		{"answer", s.Answer, s.Answer != ""},
		{"no_answer", string(s.NoAnswer), s.NoAnswer != ""},
		{"inputs", s.Inputs, len(s.Inputs) > 0},
		{"outputs", s.Outputs, len(s.Outputs) > 0},
		{"if", s.If, s.If != ""},
		{"timeout", s.Timeout, s.Timeout != ""},
		{"retry", retry, retrySet},
		{"on_fail", string(s.OnFail), s.OnFail != ""},
		{"cwd", s.Cwd, s.Cwd != ""},
		{"env", s.Env, len(s.Env) > 0},
	} {
		if !k.set {
			continue
		}
		var val yaml.Node
		if err := val.Encode(k.val); err != nil {
			return nil, fmt.Errorf("steps.%s.%s: %w", s.ID, k.key, err)
		}
		node.Content = append(node.Content, &yaml.Node{Kind: yaml.ScalarNode, Value: k.key}, &val)
	}
	return node, nil
}

// yamlValue is the value of the retry key in the file. Retry with only
// attempts writes as one number.
func (r Retry) yamlValue() (any, bool) {
	if r.Delay != "" || r.Backoff != 0 || len(r.OnExit) > 0 {
		return r, true
	}
	return r.Attempts, r.Attempts != 0
}

// parse reads the retry key: one number (the attempts), or a map of the keys.
func (r *Retry) parse(n *yaml.Node) error {
	if n.Kind == yaml.MappingNode {
		return n.Decode(r)
	}
	if n.Kind != yaml.ScalarNode {
		return errors.New("retry is not a number or a map")
	}
	return n.Decode(&r.Attempts)
}

// parse reads a mapping of input name to a value in order. A bad entry is a
// fault at prefix.<name>. A node that is not a mapping is an error.
func (m *StepInputs) parse(prefix, label string, n *yaml.Node) ([]Issue, error) {
	if n.Kind != yaml.MappingNode {
		return nil, errors.New("want a map of input name to a value")
	}
	var faults []Issue
	out := make(StepInputs, 0, len(n.Content)/2)
	for i := 0; i+1 < len(n.Content); i += 2 {
		name, val := n.Content[i].Value, n.Content[i+1]
		in, bad := parseStepInput(name, val)
		out = append(out, in)
		if bad != "" {
			faults = append(faults, Issue{Path: prefix + "." + name, Code: CodeStepInvalid, Severity: SeverityError, Message: label + ": " + bad})
		}
	}
	*m = out
	return faults, nil
}

// bad adds one fault of the step. An empty key puts it on the step itself.
func (p *stepParser) bad(key, msg string) {
	p.faults = append(p.faults, stepIssue(p.at, p.label, key, CodeStepInvalid, SeverityError, msg))
}

// read reads the keys of the step mapping.
func (p *stepParser) read(n *yaml.Node) {
	if n.Kind != yaml.MappingNode {
		p.bad("", "want a map of keys such as id and run")
		return
	}
	for i := 0; i+1 < len(n.Content); i += 2 {
		key, val := n.Content[i].Value, n.Content[i+1]
		known, err := p.setKey(key, val)
		switch {
		case !known:
			p.bad(key, fmt.Sprintf("the key %q is not known; the keys are %s", key, strings.Join(stepKeys, ", ")))
		case err != nil:
			p.bad(key, key+" has a bad value")
		}
	}
}

// setKey sets one key of the step. known is false for a key that a step
// does not have.
func (p *stepParser) setKey(key string, val *yaml.Node) (known bool, err error) {
	if f, ok := map[string]*string{
		"name": &p.Name, "run": &p.Run, "match": &p.Match, "extract": &p.Extract,
		"prompt": &p.Prompt, "prompt_file": &p.PromptFile, "model": &p.Model, "job": &p.Job,
		"ask": &p.Ask, "answer": &p.Answer,
		"if": &p.If, "timeout": &p.Timeout, "cwd": &p.Cwd,
	}[key]; ok {
		return true, val.Decode(f)
	}
	switch key {
	case "id":
		if val.Kind != yaml.ScalarNode {
			return true, errors.New("id is not a name")
		}
	case "allow_exit":
		err = val.Decode(&p.AllowExit)
	case "harness":
		err = val.Decode(&p.Harness)
	case "retry":
		err = p.Retry.parse(val)
	case "on_fail":
		err = val.Decode(&p.OnFail)
	case "options":
		err = val.Decode(&p.Options)
	case "no_answer":
		err = val.Decode(&p.NoAnswer)
	case "env":
		err = val.Decode(&p.Env)
	case "inputs":
		var faults []Issue
		faults, err = p.Inputs.parse(p.at+".inputs", p.label, val)
		p.faults = append(p.faults, faults...)
	case "outputs":
		p.Outputs, err = parseFields(fieldOutput, p.at+".outputs", val)
	default:
		return false, nil
	}
	return true, err
}

// parseStep reads one step. A bad key or value becomes a fault; the step
// keeps the parts that parse.
func parseStep(i int, n *yaml.Node) Step {
	p := stepParser{}
	p.at, p.label = stepPos(i, "")
	if id := mapValue(n, "id"); id != nil && id.Kind == yaml.ScalarNode {
		p.ID = id.Value
		p.at, p.label = stepPos(i, id.Value)
	}
	p.read(n)
	return p.Step
}

// parseStepInput reads one input. bad is the message of a fault of the entry.
func parseStepInput(name string, n *yaml.Node) (in StepInput, bad string) {
	in.Name = name
	literal := n.Kind == yaml.MappingNode && len(n.Content) == 2 && n.Content[0].Value == "value" && n.Content[1].Kind == yaml.ScalarNode
	if n.Kind != yaml.ScalarNode && !literal {
		return in, fmt.Sprintf("input %q must be one value, or {value: <text>} to force text", name)
	}
	node := n
	if literal {
		node = n.Content[1]
	}
	if s := node.Value; !literal && stepInputRefRe.MatchString(s) {
		in.Ref = s
		return in, ""
	}
	if err := node.Decode(&in.Value); err != nil {
		return in, fmt.Sprintf("input %q has a bad value", name)
	}
	return in, ""
}

// stepIssue is one issue of a step at at.key, or at the step when key is
// empty. The message starts with the name of the step.
func stepIssue(at, label, key, code, sev, msg string) Issue {
	return Issue{Path: joinPath(at, key), Code: code, Severity: sev, Message: label + ": " + msg}
}

// stepPos gives the path and the name of the step at i in an issue: steps.<id>
// and "step <id>", or steps[<i>] and "step <i+1>" when the id is missing.
func stepPos(i int, id string) (at, label string) {
	if id == "" {
		return fmt.Sprintf("steps[%d]", i), fmt.Sprintf("step %d", i+1)
	}
	return "steps." + id, "step " + id
}

// joinPath is at.key. An empty key gives at.
func joinPath(at, key string) string {
	if key == "" {
		return at
	}
	return at + "." + key
}

// positiveDuration reports whether text is a Go duration above zero.
func positiveDuration(text string) bool {
	d, err := time.ParseDuration(text)
	return err == nil && d > 0
}

// readsAsRef reports whether v is a text that reads as a reference.
func readsAsRef(v any) bool {
	s, ok := v.(string)
	return ok && stepInputRefRe.MatchString(s)
}

// mapValue returns the value node of a key of a mapping, or nil.
func mapValue(n *yaml.Node, key string) *yaml.Node {
	if n.Kind != yaml.MappingNode {
		return nil
	}
	for i := 0; i+1 < len(n.Content); i += 2 {
		if n.Content[i].Value == key {
			return n.Content[i+1]
		}
	}
	return nil
}
