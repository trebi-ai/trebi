package job

import (
	"bytes"
	"cmp"
	"encoding/json"
	"errors"
	"fmt"
	"maps"
	"math"
	"regexp"
	"slices"
	"strconv"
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

// WhileWaiting says what the next starts of the job do while an ask step
// waits. Empty is WhileWaitingHold.
type WhileWaiting string

// AskField is one text that a person can change in the answer of an ask step.
type AskField struct {
	Name      string `json:"name" yaml:"name"`
	Label     string `json:"label,omitempty" yaml:"label,omitempty"` // the words of the name when empty
	Multiline bool   `json:"multiline,omitempty" yaml:"multiline,omitempty"`
}

// ItemFail says what a For each step does after an item fails. Empty is
// ItemFailContinue.
type ItemFail string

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
	Ref   string `json:"ref,omitempty"`   // steps.<id>.<field> | inputs.<name> | run.<key> | item.<field>
	Value any    `json:"value,omitempty"` // a literal when Ref is empty: a scalar, a list, or a flat map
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
	Items      string            `json:"items,omitempty"`       // ask: the list of an earlier step, with one answer for each item
	Label      string            `json:"label,omitempty"`       // ask, for each: the name of an item, with {{ item.<field> }}
	Fields     []AskField        `json:"fields,omitempty"`      // ask: the texts that the person can change
	Options    []string          `json:"options,omitempty"`     // ask: pick one of these
	Answer     string            `json:"answer,omitempty"`      // ask: "text" to type a text
	NoAnswer   NoAnswer          `json:"no_answer,omitempty"`   // ask: NoAnswerStop when empty
	Connection string            `json:"connection,omitempty"`  // the connection that does the action
	Action     string            `json:"action,omitempty"`      // an action of the connection
	Inputs     StepInputs        `json:"inputs,omitempty"`
	Outputs    Outputs           `json:"outputs,omitempty"`
	Retry      Retry             `json:"retry,omitempty"`
	Timeout    string            `json:"timeout,omitempty"` // no default; the run max_duration stops a step that hangs
	OnFail     OnFail            `json:"on_fail,omitempty"`
	If         string            `json:"if,omitempty"`
	Repairs    string            `json:"repairs,omitempty"` // runs only when this earlier step failed, and gives its outputs
	Cwd        string            `json:"cwd,omitempty"`
	Env        map[string]string `json:"env,omitempty"`

	ForEach    string   `json:"for_each,omitempty"`     // the list of an earlier step, or EventList
	Max        int      `json:"max,omitempty"`          // for each: the most items of one run; DefaultMaxItems when 0
	OnItemFail ItemFail `json:"on_item_fail,omitempty"` // for each: ItemFailContinue when empty
	Steps      Steps    `json:"steps,omitempty"`        // for each: the steps that run for each item

	// OptionsFrom is the list of an earlier step that gives the options of an
	// ask step. The file has it in the options key.
	OptionsFrom string `json:"options_from,omitempty"`
	// WhileWaiting is of an ask step. WhileWaitingHold when empty.
	WhileWaiting WhileWaiting `json:"while_waiting,omitempty"`

	// faults are the problems of the step in the file. Issues reports them.
	faults []Issue
}

// Steps is the steps block in file order.
type Steps []Step

// stepPlace is one step with the steps that it can read. For a step of a
// loop, those are the steps before the loop, then the steps of the loop.
type stepPlace struct {
	Step
	at, label string // its path and its name in an issue
	list      Steps
	i, first  int // its position in list, and that of the first step next to it
	nested    bool
}

// OutputMode is how a step gives its outputs.
type OutputMode string

// StdinValues are the values that the inputs block of a step reads. Declared
// is the inputs block of the job: it gives the type of a run input.
type StdinValues struct {
	Inputs   map[string]string
	Declared Inputs
	Steps    map[string]map[string]any
	Run      map[string]string
	Item     any // the item of the loop that runs the step
}

// StepRef is one value of a step that another step reads.
type StepRef struct {
	From  string // the step that reads the value
	Key   string // "run" | "if" | "match" | "repairs" | "inputs.<name>" | "prompt" | "ask" | "items" | "options" | "label" | "for_each"
	Step  string // the step that gives the value
	Field string // the output field; empty for repairs
}

// valueRef is one value that a step reads: a scope and a path.
type valueRef struct {
	key   string // the key of a StepRef
	scope string // inputs, steps, run, secrets, or item
	path  string // the input name, <id>.<field>, the run key, or the secret name
}

// step splits the path of a steps reference: the id of the step, the output
// field, and the part after the field.
func (r valueRef) step() (id, field, part string) {
	id, field, _ = strings.Cut(r.path, ".")
	field, part, _ = strings.Cut(field, ".")
	return id, field, part
}

// readsState reports whether the reference is the status or the exit of a
// step. Only an expression reads them.
func (r valueRef) readsState() bool {
	_, field, _ := r.step()
	return (r.key == "if" || r.key == "match") && (field == "status" || field == "exit")
}

// stepParser reads one step. at and label name the step in its issues.
type stepParser struct {
	Step
	at, label string
}

const (
	StepCommand StepType = "command" // run:
	StepCheck   StepType = "check"   // match:, with or without run:
	StepPrompt  StepType = "prompt"  // prompt: or prompt_file:
	StepJob     StepType = "job"     // job:
	StepAsk     StepType = "ask"     // ask:
	StepAction  StepType = "action"  // connection: and action:
	StepEach    StepType = "each"    // for_each: and steps:
)

const (
	ItemFailContinue ItemFail = "continue" // the next item runs; the default
	ItemFailStop     ItemFail = "stop"     // the loop ends
)

// EventList is the for_each key of a loop over the events that started the run.
const EventList = "run.events"

// Limits of the max key.
const (
	DefaultMaxItems = 50
	maxLoopItems    = 500
)

const (
	NoAnswerStop   NoAnswer = "stop"   // the step fails; the default
	NoAnswerReject NoAnswer = "reject" // the step goes on as if the person rejects
)

const (
	WhileWaitingHold    WhileWaiting = "hold"    // the run counts as live; the default
	WhileWaitingRelease WhileWaiting = "release" // the next runs of the job can start
)

// MaxAskItems is the most items that one question holds.
const MaxAskItems = 200

// The words of the answers of an ask step.
const (
	AnswerText    = "text" // the answer key: the person types a text
	AnswerApprove = "approve"
	AnswerReject  = "reject"
)

// DefaultAskTimeout is the longest wait of an ask step that sets no timeout.
const DefaultAskTimeout = 24 * time.Hour

// DefaultActionTimeout is the time limit of an action step that sets no
// timeout. The attempts of an email take about 7.5 minutes.
const DefaultActionTimeout = 10 * time.Minute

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

// actionRunScript is the browser action whose input script runs as code.
const actionRunScript = "run_script"

// StepWhenID is the id of the step row of a when: gate. A step cannot use it.
const StepWhenID = "when"

// Limits of the retry key.
const (
	maxStepTries = 10
	retryDelay   = 10 * time.Second

	minAskOptions = 2
	// MaxAskOptions is the most options that one question holds.
	MaxAskOptions = 50
)

var (
	stepIDRe       = regexp.MustCompile(`^[a-z][a-z0-9_]{0,39}$`)
	stepInputRefRe = regexp.MustCompile(`^(steps\.[a-z][a-z0-9_]*\.[A-Za-z_]\w*(\.count)?|inputs\.[A-Za-z_]\w*|run\.(id|date|job)|item\.[A-Za-z_]\w*)$`)
	stepListRefRe  = regexp.MustCompile(`^steps\.[a-z][a-z0-9_]*\.[A-Za-z_]\w*$`)
	ifStepRefRe    = regexp.MustCompile(`\bsteps\.([a-z][a-z0-9_]*)\.([A-Za-z_][A-Za-z0-9_]*(?:\.count\b)?)`)
	ifAlwaysRe     = regexp.MustCompile(`\balways\s*\(`)
	ifItemRefRe    = regexp.MustCompile(`(?:^|[^\w.$'"])item\.([A-Za-z_]\w*)`)
	ifItemArgRe    = regexp.MustCompile(`\bitem\b[^()]*\)?\s*=>`) // an expression can name its own item

	// ErrStepValueMissing is an input of a step that reads a value which no earlier step gave.
	ErrStepValueMissing = errors.New("the step needs a value that is not there")

	errSecretInput = errors.New("a secret cannot go into the input of a step; only a command step takes one, with env")
)

// stepKeys are the keys of one step, in the order that the writer uses.
var stepKeys = []string{ //nolint:gochecknoglobals // static key list
	"id", "name", "run", "match", "extract", "allow_exit", "prompt", "prompt_file", "harness", "model",
	"job", "ask", "for_each", "items", "label", "max", "on_item_fail", "fields", "options", "answer", "no_answer", "while_waiting", "connection", "action",
	"inputs", "outputs", "if", "repairs", "timeout", "retry", "on_fail", "cwd", "env", "steps",
}

// IsSteps reports whether the job runs steps in place of a prompt.
func (j *Job) IsSteps() bool { return j != nil && j.Runtime == RuntimeSteps }

// StepRefs lists each value of a step that another step reads, in file order.
func (j *Job) StepRefs() []StepRef {
	var out []StepRef
	for _, s := range j.Steps.All() {
		refs, _ := s.refs()
		for _, r := range refs {
			if r.scope != "steps" {
				continue
			}
			id, field, _ := r.step()
			out = append(out, StepRef{From: s.ID, Key: r.key, Step: id, Field: field})
		}
	}
	return out
}

// ItemRefs lists each value of the item that the step reads: item, or
// item.<field>.
func (s Step) ItemRefs() []string {
	var out []string
	refs, _ := s.refs()
	for _, r := range refs {
		if ref := strings.TrimSuffix(itemScope+"."+r.path, "."); r.scope == itemScope && !slices.Contains(out, ref) {
			out = append(out, ref)
		}
	}
	return out
}

// Type reads the type of the step from its keys. Empty when no key gives a type.
func (s Step) Type() StepType {
	switch {
	case s.ForEach != "" || s.Steps != nil:
		return StepEach
	case s.Connection != "" || s.Action != "":
		return StepAction
	case s.Ask != "":
		return StepAsk
	case s.Job != "":
		return StepJob
	case s.Prompt != "" || s.PromptFile != "":
		return StepPrompt
	case s.Match != "":
		return StepCheck
	case s.Run == "":
		return ""
	}
	return StepCommand
}

// ChecksValue reports whether the step is a check with no command: its match
// reads the values of earlier steps.
func (s Step) ChecksValue() bool { return s.Type() == StepCheck && s.Run == "" }

// MatchVars gives the values of earlier steps and of the item that the match
// of a check on a value reads, as text by their reference. A value that is
// absent has no entry.
func (s Step) MatchVars(v CommandValues) map[string]string {
	out := map[string]string{}
	refs, _ := s.refs()
	for _, r := range refs {
		if r.key == "match" {
			if text, err := v.text(r.scope, r.path); err == nil {
				out[r.scope+"."+r.path] = text
			}
		}
	}
	return out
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

// ActionLimit is the longest time of one try of an action step.
func (s Step) ActionLimit() time.Duration { return cmp.Or(s.TimeoutD(), DefaultActionTimeout) }

// MaxItems is the most items that one run of a loop takes.
func (s Step) MaxItems() int { return cmp.Or(s.Max, DefaultMaxItems) }

// Gives lists the outputs that a later step can read: those that the step
// declares, or the fixed outputs of a loop, of an ask step, or of a records step.
func (s Step) Gives() Outputs {
	if s.Type() == StepEach {
		return Outputs{{Name: "done", Type: InputInteger, Required: true}, {Name: "failed", Type: InputInteger, Required: true},
			{Name: "results", Type: InputList, Required: true}}
	}
	if s.Connection == RecordsConnector {
		out := Outputs{{Name: "items", Type: InputList, Required: true}, {Name: "count", Type: InputInteger, Required: true}}
		switch s.Action {
		case RecordsKeepNew:
			return append(out, Input{Name: "total", Type: InputInteger, Required: true})
		case RecordsFind:
			return out
		}
		return nil // a save gives nothing
	}
	if s.Type() != StepAsk {
		return s.Outputs
	}
	note := Input{Name: "note", Type: InputString, Format: FormatMultiline}
	if s.Items != "" {
		return Outputs{{Name: "approved", Type: InputList, Required: true}, {Name: "rejected", Type: InputList, Required: true}, note}
	}
	answer := Input{Name: "answer", Type: InputString, Required: true}
	switch {
	case s.OptionsFrom != "": // the options are known only at run time
	case len(s.Options) > 0:
		answer.Enum = append(slices.Clone(s.Options), AnswerReject)
	case s.Answer == AnswerText:
		answer.Format = FormatMultiline
	default:
		answer.Enum = []string{AnswerApprove, AnswerReject}
	}
	out := Outputs{answer, note}
	for _, f := range s.Fields { // a Reject gives none of them
		out = append(out, Input{Name: f.Name, Label: f.Label, Type: InputString, Format: FormatMultiline})
	}
	return out
}

// Title is the label of the field, else the words of its name.
func (f AskField) Title() string {
	words := strings.TrimSpace(strings.ReplaceAll(f.Name, "_", " "))
	if f.Label != "" || words == "" {
		return f.Label
	}
	return strings.ToUpper(words[:1]) + words[1:]
}

// MarshalYAML writes a field with only a name as that name.
func (f AskField) MarshalYAML() (any, error) {
	if f == (AskField{Name: f.Name}) {
		return f.Name, nil
	}
	type plain AskField
	return plain(f), nil
}

// UnmarshalYAML reads a field: its name, or a mapping of its keys.
func (f *AskField) UnmarshalYAML(n *yaml.Node) error {
	if n.Kind == yaml.ScalarNode {
		return n.Decode(&f.Name)
	}
	for i := 0; i+1 < len(n.Content); i += 2 {
		if k := n.Content[i].Value; k != "name" && k != "label" && k != "multiline" {
			return fmt.Errorf("a field has no key %q", k)
		}
	}
	type plain AskField
	return n.Decode((*plain)(f))
}

// Always reports whether the step also runs after the run stopped early: its
// if: calls always().
func (s Step) Always() bool { return ifAlwaysRe.MatchString(s.If) }

// HandlesAnswer reports whether the step runs after a reject of the ask step
// askID.
func (s Step) HandlesAnswer(askID string) bool { return s.Always() || s.ReadsAnswer(askID) }

// ReadsAnswer reports whether the if: of the step, or of a step in it, reads a
// value of the ask step askID, or another key reads its rejected items.
func (s Step) ReadsAnswer(askID string) bool {
	refs, _ := s.refs()
	return slices.ContainsFunc(s.Steps, func(n Step) bool { return n.ReadsAnswer(askID) }) || slices.ContainsFunc(refs, func(r valueRef) bool {
		id, field, _ := r.step()
		return r.scope == "steps" && id == askID && (r.key == "if" || field == "rejected")
	})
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

// ItemStepID is the id of a step of a loop, or of the loop, for one item:
// cause@3. The items count from 1.
func ItemStepID(id string, item int) string { return id + "@" + strconv.Itoa(item) }

// SplitItemStepID reads the id of ItemStepID. An id with no item gives 0.
func SplitItemStepID(id string) (base string, item int) {
	base, num, _ := strings.Cut(id, "@")
	item, _ = strconv.Atoi(num)
	return base, item
}

// All lists each step and the steps of each loop in the order of the file.
func (l Steps) All() Steps {
	out := make(Steps, 0, len(l))
	for _, s := range l {
		out = append(append(out, s), s.Steps.All()...)
	}
	return out
}

// Find returns the step of an id at the top or in a loop. loop is its loop;
// it is empty for a step at the top.
func (l Steps) Find(id string) (st, loop Step, ok bool) {
	for _, s := range l {
		if s.ID == id {
			return s, Step{}, true
		}
		if n, _, ok := s.Steps.Get(id); ok {
			return n, s, true
		}
	}
	return Step{}, Step{}, false
}

// Get returns the step of an id with its position in the list. It does not
// look into a loop.
func (l Steps) Get(id string) (Step, int, bool) {
	for i, s := range l {
		if s.ID == id {
			return s, i, true
		}
	}
	return Step{}, 0, false
}

// MapText gives a deep copy of the steps in which each text went through fn.
// path is steps.<id>.<key>. raw is true for a text that a program, an
// expression, or Trebi reads, and false for a text that a person or an agent
// reads. The ids, the time limits, and the fixed words of a step do not go
// through fn.
func (l Steps) MapText(fn func(path, text string, raw bool) string) Steps {
	return l.mapText("", fn)
}

// UnmarshalYAML reads a list of steps in file order. A fault in one step
// stays on the step for Issues.
func (l *Steps) UnmarshalYAML(n *yaml.Node) error {
	if n.Kind != yaml.SequenceNode {
		return errors.New("steps: want a list of steps")
	}
	*l = parseSteps("", n)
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

// places lists the place of each step in the order of the file.
func (l Steps) places() []stepPlace {
	var out []stepPlace
	for i, s := range l {
		p := stepPlace{Step: s, list: l, i: i}
		p.at, p.label = stepPos("", i, s.ID)
		out = append(out, p)
		inner := append(slices.Clone(l[:i]), s.Steps...)
		for k, n := range s.Steps {
			np := stepPlace{Step: n, list: inner, i: i + k, first: i, nested: true}
			np.at, np.label = stepPos(p.at+".", k, n.ID)
			out = append(out, np)
		}
	}
	return out
}

// mapText is MapText for the steps of the loop at the path parent.
func (l Steps) mapText(parent string, fn func(path, text string, raw bool) string) Steps {
	if l == nil {
		return nil
	}
	out := make(Steps, len(l))
	for i, s := range l {
		at, _ := stepPos(parent, i, s.ID)
		runsScript := s.Action == actionRunScript
		for _, k := range []struct {
			key  string
			text *string
			raw  bool
		}{
			{"name", &s.Name, false}, {"run", &s.Run, true}, {"match", &s.Match, true}, {"extract", &s.Extract, true},
			{"prompt", &s.Prompt, false}, {"harness", &s.Harness.Name, true}, {"harness.model", &s.Harness.Model, true},
			{"harness.effort", &s.Harness.Effort, true}, {"model", &s.Model, true}, {"job", &s.Job, true}, {"ask", &s.Ask, false},
			{"for_each", &s.ForEach, true}, {"items", &s.Items, true}, {"label", &s.Label, false}, {"options", &s.OptionsFrom, true},
			{"connection", &s.Connection, true}, {"action", &s.Action, true}, {"if", &s.If, true}, {"cwd", &s.Cwd, true},
		} {
			if *k.text != "" {
				*k.text = fn(at+"."+k.key, *k.text, k.raw)
			}
		}
		s.Options = slices.Clone(s.Options)
		for n, o := range s.Options {
			s.Options[n] = fn(fmt.Sprintf("%s.options[%d]", at, n), o, false)
		}
		s.Fields = slices.Clone(s.Fields)
		for n, f := range s.Fields {
			path := fmt.Sprintf("%s.fields[%d]", at, n)
			if f.Label != "" {
				s.Fields[n].Label = fn(path+".label", f.Label, false)
			}
			s.Fields[n].Name = fn(path+".name", f.Name, true)
		}
		s.Inputs = slices.Clone(s.Inputs)
		for n, in := range s.Inputs {
			s.Inputs[n] = in.mapText(at+".inputs."+in.Name, runsScript && in.Name == "script", fn)
		}
		s.Env = maps.Clone(s.Env)
		for _, k := range slices.Sorted(maps.Keys(s.Env)) {
			s.Env[k] = fn(at+".env."+k, s.Env[k], true)
		}
		s.Steps = s.Steps.mapText(at+".", fn)
		s.AllowExit, s.Retry.OnExit = slices.Clone(s.AllowExit), slices.Clone(s.Retry.OnExit)
		s.Outputs, s.faults = slices.Clone(s.Outputs), slices.Clone(s.faults)
		out[i] = s
	}
	return out
}

// Open reports whether the run alone knows the value of the input: it reads
// a value, or a text in it does.
func (in StepInput) Open() bool { return len(in.refs()) > 0 }

// MarshalYAML writes the map in order, each value as the file has it.
func (m StepInputs) MarshalYAML() (any, error) {
	node := &yaml.Node{Kind: yaml.MappingNode}
	for _, in := range m {
		val := &yaml.Node{}
		if err := val.Encode(in.fileValue()); err != nil {
			return nil, err
		}
		if in.forced() {
			val.Style = yaml.FlowStyle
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
		if _, isList := v.([]any); !ok || blank(v) && (!isList || in.Type != InputList) {
			if in.Required {
				problems = append(problems, FieldProblem{Field: in.Name, Code: "missing", Message: "is required and has no value"})
			}
			continue
		}
		typed, fault := in.coerce(v)
		switch {
		case fault != nil:
			problems = append(problems, FieldProblem{Field: in.Name, Code: fault.code, Message: fault.msg})
		case in.Format != FormatMultiline && in.Type != InputList && strings.Contains(RenderValue(v), "\n"):
			problems = append(problems, FieldProblem{Field: in.Name, Code: "format", Message: "has more than one line; the field takes one line"})
		default:
			values[in.Name] = typed
		}
	}
	return values, problems
}

// readFault says why a later step cannot read the field, or the part of it,
// from the step id. It is empty when the step can.
func (o Outputs) readFault(id, field, part string) string {
	f, ok := o.Get(field)
	switch {
	case !ok:
		return fmt.Sprintf("a value from step %s that it does not give (%s)", id, field)
	case part != "" && f.Type != InputList:
		return fmt.Sprintf("reads the %s of %s from step %s, and %[2]s is not a list", part, field, id)
	case part != "" && part != listCount:
		return fmt.Sprintf("reads %s.%s from step %s; a list has only a count", field, part, id)
	}
	return ""
}

// listFault says why items, options, or for_each cannot read r: the field is no list.
func (o Outputs) listFault(r valueRef) string {
	id, field, _ := r.step()
	if f, ok := o.Get(field); slices.Contains([]string{"items", "options", "for_each"}, r.key) && ok && f.Type != InputList {
		return fmt.Sprintf("%s reads %s from step %s, which is not a list", r.key, field, id)
	}
	return ""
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
	case s.Connection == RecordsConnector && len(s.Gives()) > 0:
		return OutputJSON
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

// mapText is MapText for one input. script is true for an input that runs as
// code.
func (in StepInput) mapText(path string, script bool, fn func(path, text string, raw bool) string) StepInput {
	if in.Ref != "" {
		in.Ref = fn(path, in.Ref, true)
	}
	entry := func(path string, v any) any {
		if text, ok := v.(string); ok {
			return fn(path, text, script || readsAsRef(v))
		}
		return v
	}
	switch x := in.Value.(type) {
	case string:
		in.Value = fn(path, x, script)
	case []any:
		list := slices.Clone(x)
		for i, v := range list {
			list[i] = entry(fmt.Sprintf("%s[%d]", path, i), v)
		}
		in.Value = list
	case map[string]any:
		m := maps.Clone(x)
		for _, k := range slices.Sorted(maps.Keys(m)) {
			m[k] = entry(path+"."+k, m[k])
		}
		in.Value = m
	}
	return in
}

// forced reports whether the literal reads as another value in the file, so
// that it needs the form {value: <literal>}.
func (in StepInput) forced() bool {
	m, ok := in.Value.(map[string]any)
	_, has := m["value"]
	return readsAsRef(in.Value) || (ok && has && len(m) == 1)
}

// fileValue is the value of the input as the file has it.
func (in StepInput) fileValue() any {
	switch {
	case in.Ref != "":
		return in.Ref
	case in.forced():
		return map[string]any{"value": in.Value}
	}
	return in.Value
}

// entry is one value of a list or a map as an input: it follows the rule of
// a value at the top.
func (in StepInput) entry(v any) StepInput {
	if readsAsRef(v) {
		return StepInput{Name: in.Name, Ref: v.(string)}
	}
	return StepInput{Name: in.Name, Value: v}
}

// refs lists the values that the input reads.
func (in StepInput) refs() []valueRef {
	var out []valueRef
	names := []string{in.Ref}
	switch x := in.Value.(type) {
	case string:
		names = TemplateNames(x)
	case []any:
		for _, v := range x {
			out = append(out, in.entry(v).refs()...)
		}
	case map[string]any:
		for _, k := range slices.Sorted(maps.Keys(x)) {
			out = append(out, in.entry(x[k]).refs()...)
		}
	}
	for _, name := range names {
		if scope, path, _ := strings.Cut(name, "."); scope != "" {
			out = append(out, valueRef{key: "inputs." + in.Name, scope: scope, path: path})
		}
	}
	return out
}

// List gives the list that a reference of the form steps.<id>.<list> reads.
func (v StdinValues) List(ref string) ([]any, error) {
	val, err := stepValue(v.Steps, ref, ErrStepValueMissing)
	if err != nil {
		return nil, err
	}
	list, ok := val.([]any)
	if !ok {
		return nil, fmt.Errorf("%s is not a list", ref)
	}
	return list, nil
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
		case itemScope:
			return itemValue(v.Item, path, ErrStepValueMissing)
		}
		return nil, fmt.Errorf("%w: %s", ErrStepValueMissing, in.Ref)
	}
	switch x := in.Value.(type) {
	case string:
		return v.render(x)
	case []any:
		out := make([]any, len(x))
		for i, e := range x {
			val, err := v.inputValue(in.entry(e))
			if err != nil {
				return nil, err
			}
			out[i] = val
		}
		return out, nil
	case map[string]any:
		out := make(map[string]any, len(x))
		for k, e := range x {
			val, err := v.inputValue(in.entry(e))
			if err != nil {
				return nil, err
			}
			out[k] = val
		}
		return out, nil
	}
	return in.Value, nil
}

// render fills the {{ }} parts of a literal with their values as plain text.
// A secret has no text: it goes in with env and never into the input.
func (v StdinValues) render(text string) (string, error) {
	c := CommandValues{Inputs: v.Inputs, Steps: v.Steps, Run: v.Run, Item: v.Item}
	var err error
	out := templateRe.ReplaceAllStringFunc(text, func(m string) string {
		scope, path, _ := strings.Cut(strings.TrimSpace(m[2:len(m)-2]), ".")
		if scope == "secrets" {
			err = errSecretInput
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
	for _, s := range l.places() {
		at, label := s.at, s.label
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
		out = append(out, s.loopIssues()...)
		out = append(out, s.ruleIssues(at, label)...)
		out = append(out, s.exprIssues(at, label)...)
		out = append(out, s.promptIssues(inputs)...)
		for _, r := range refs {
			out = append(out, s.refIssues(l, r, inputs)...)
		}
	}
	return out
}

// refIssues checks one value that the step reads. all are the steps of the
// job. It gives nil when the value is fine.
func (p stepPlace) refIssues(all Steps, r valueRef, inputs Inputs) IssueList { //nolint:gocyclo // one branch per scope of a value
	one := func(code, sev, msg string) IssueList {
		return IssueList{stepIssue(p.at, p.label, r.key, code, sev, msg)}
	}
	switch r.scope {
	case "steps":
		if r.key == "repairs" {
			return p.repairIssues()
		}
		id, field, part := r.step()
		target, ti, ok := p.list.Get(id)
		_, loop, inJob := all.Find(id)
		switch {
		case !inJob:
			return one(CodeStepRef, SeverityError, fmt.Sprintf("reads a value from step %s, which is not in this job", id))
		case !ok && loop.ID != "":
			return one(CodeStepRef, SeverityError, fmt.Sprintf("reads a value from step %s, which runs for each item of step %s; read steps.%[2]s.results", id, loop.ID))
		case !ok || ti >= p.i:
			return one(CodeStepRef, SeverityError, fmt.Sprintf("reads a value from step %s, which is not before this step; a step reads only the steps before it", id))
		}
		if r.readsState() {
			return nil
		}
		// The outputs of a Job step are those of the job that it calls. This
		// check cannot see that job: StepJobIssues reads them.
		if target.Type() != StepJob {
			if msg := target.Gives().readFault(id, field, part); msg != "" {
				return one(CodeStepOutputUnknown, SeverityError, msg)
			}
			if msg := target.Gives().listFault(r); msg != "" && r.key == "for_each" {
				return one(CodeStepLoop, SeverityError, msg)
			} else if msg != "" {
				return one(CodeStepInvalid, SeverityError, msg)
			}
		}
		// A loop with a failed item keeps its outputs.
		goesOn := target.OnFail == OnFailContinue && target.Type() != StepEach
		if target.If != "" || target.Repairs != "" || goesOn && !p.list[:p.i].repaired(id) {
			return one(CodeStepRefMaybeEmpty, SeverityWarning, fmt.Sprintf("a value from step %s, which can fail and go on or can be skipped; the value can be empty", id))
		}
	case "inputs":
		if _, ok := inputs.Get(r.path); !ok {
			return one(CodeStepRef, SeverityWarning, fmt.Sprintf("inputs.%s is not an input of this job; the run form shows it as free text", r.path))
		}
	case "run":
	case itemScope:
		// promptIssues checks a text, and the label of a list always has an item.
		switch isText := r.key == "prompt" || r.key == "ask" || r.key == "label"; {
		case !p.nested && !isText:
			return one(CodeStepRef, SeverityError, "reads a value of an item; only a step in a For each step has an item")
		case p.nested && strings.Contains(r.path, "."):
			return one(CodeStepRef, SeverityError, fmt.Sprintf("{{ item.%s }} goes too deep; use item.<field>", r.path))
		}
	default:
		// The scan of run: and of a prompt reports the other scopes there.
		if strings.HasPrefix(r.key, "inputs.") {
			if r.scope == "secrets" {
				return one(CodeStepRef, SeverityError, errSecretInput.Error())
			}
			return one(CodeStepRef, SeverityError, fmt.Sprintf("{{ %s }} is not a value that an input can read; use inputs.<name>, steps.<id>.<field>, run.<key>, or item.<field>", strings.TrimSuffix(r.scope+"."+r.path, ".")))
		}
	}
	return nil
}

// repaired reports whether one of the steps repairs the step id. A repair
// that can fail and go on does not count.
func (l Steps) repaired(id string) bool {
	return slices.ContainsFunc(l, func(s Step) bool { return s.Repairs == id && s.OnFail != OnFailContinue })
}

// repairIssues checks the repairs key of the step. The outputs of a Job
// step are those of the job that it calls: StepJobIssues checks them.
func (p stepPlace) repairIssues() IssueList {
	s, l, i := p.Step, p.list, p.i
	var out IssueList
	add := func(code, msg string) {
		out = append(out, stepIssue(p.at, p.label, "repairs", code, SeverityError, msg))
	}
	target, ti, ok := l.Get(s.Repairs)
	switch {
	case !ok || ti < p.first:
		add(CodeStepRef, fmt.Sprintf("repairs step %s, which is not in this job or not in the same For each step", s.Repairs))
		return out
	case ti >= i:
		add(CodeStepRef, fmt.Sprintf("repairs step %s, which is not before this step", s.Repairs))
		return out
	}
	if target.OnFail != OnFailContinue {
		add(CodeStepInvalid, fmt.Sprintf("step %s stops the run when it fails; set its on_fail to continue", target.ID))
	}
	if k := slices.IndexFunc(l[:i], func(o Step) bool { return o.Repairs == target.ID }); k >= 0 {
		add(CodeStepInvalid, fmt.Sprintf("step %s repairs step %s already", l[k].ID, target.ID))
	}
	if s.If != "" {
		add(CodeStepInvalid, fmt.Sprintf("a repair runs only when step %s failed; remove if", target.ID))
	}
	if s.Type() != StepJob && target.Type() != StepJob {
		for _, msg := range s.Gives().repairFaults(target.ID, target.Gives()) {
			add(CodeStepInvalid, msg)
		}
	}
	return out
}

// repairFaults lists the required outputs of the step id that a repair with
// the outputs o does not give with the same type.
func (o Outputs) repairFaults(id string, want Outputs) []string {
	var out []string
	for _, w := range want {
		if f, ok := o.Get(w.Name); w.Required && (!ok || f.Type != w.Type) {
			out = append(out, fmt.Sprintf("the repair must give %s (%s), as step %s does", w.Name, w.Type, id))
		}
	}
	return out
}

// stepText is one text of a step that takes values as a prompt does.
type stepText struct{ key, text string }

// refs is PromptRefs of the text. A label also reads the item that it names,
// and a step of a loop reads its item.
func (t stepText) refs(nested bool) ([]CommandRef, []Issue) {
	if t.key == "label" || nested {
		return PromptRefs(t.text, itemScope)
	}
	return PromptRefs(t.text)
}

// texts lists the texts of the step that take values as a prompt does: the
// inline prompt, the question of an ask step, and the label of the items.
func (s Step) texts() []stepText {
	switch s.Type() {
	case StepPrompt:
		return []stepText{{"prompt", s.Prompt}}
	case StepAsk:
		return []stepText{{"ask", s.Ask}, {"label", s.Label}}
	case StepEach:
		return []stepText{{"label", s.Label}}
	}
	return nil
}

// refs lists the values that the step reads: run:, the parts of an inline
// prompt:, of ask: or of label: that have a scope, the lists of an ask step or of a loop, then if:, then match: of a check on
// a value, then repairs:, then inputs: with the {{ }} parts of its texts. The issues are those of the run: text.
func (s Step) refs() ([]valueRef, []Issue) {
	cmd, issues := Command(s.Run).Refs()
	var out []valueRef
	for _, r := range cmd {
		out = append(out, valueRef{key: "run", scope: r.Scope, path: r.Path})
	}
	for _, t := range s.texts() {
		parts, _ := t.refs(false)
		for _, r := range parts {
			if r.Path != "" {
				out = append(out, valueRef{key: t.key, scope: r.Scope, path: r.Path})
			}
		}
	}
	for _, l := range []struct{ key, ref string }{{"items", s.Items}, {"options", s.OptionsFrom}, {"for_each", s.ForEach}} {
		if stepListRefRe.MatchString(l.ref) { // askIssues and loopIssues report another text
			out = append(out, valueRef{key: l.key, scope: "steps", path: strings.TrimPrefix(l.ref, "steps.")})
		}
	}
	exprs := []struct{ key, text string }{{"if", s.If}}
	if s.ChecksValue() {
		exprs = append(exprs, struct{ key, text string }{"match", s.Match})
	}
	for _, e := range exprs {
		for _, m := range ifStepRefRe.FindAllStringSubmatch(e.text, -1) {
			out = append(out, valueRef{key: e.key, scope: "steps", path: m[1] + "." + m[2]})
		}
		if ifItemArgRe.MatchString(e.text) {
			continue
		}
		for _, m := range ifItemRefRe.FindAllStringSubmatch(e.text, -1) {
			out = append(out, valueRef{key: e.key, scope: itemScope, path: m[1]})
		}
	}
	if s.Repairs != "" {
		out = append(out, valueRef{key: "repairs", scope: "steps", path: s.Repairs})
	}
	for _, in := range s.Inputs {
		out = append(out, in.refs()...)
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
	action := s.Connection != "" || s.Action != ""
	for _, has := range []bool{s.Job != "", s.Prompt != "" || s.PromptFile != "", s.Run != "", s.Ask != "", action, s.Type() == StepEach} {
		if has {
			kinds++
		}
	}
	switch {
	case s.Type() == "":
		add("", "set run, prompt, job, ask, connection, for_each, or match to say what the step does")
	case kinds > 1:
		add("", "use only one of run, prompt, job, ask, connection, and for_each in a step")
	case s.Action == "" && action:
		add("action", "add the action that the connection does")
	case s.Connection == "" && action:
		add("connection", "add the connection that does the action")
	case s.Connection == RecordsConnector && len(s.Outputs) > 0:
		add("outputs", "a records step has fixed outputs; remove outputs")
	case s.Type() == StepCheck && len(s.Outputs) > 0:
		add("outputs", "a check step gives no outputs; remove outputs")
	case s.Type() == StepCommand && s.Extract != "" && len(s.Outputs) == 0:
		add("extract", "extract needs outputs; declare the fields that extract gives")
	}
	if s.Type() == StepEach {
		return out // loopIssues checks the other keys
	}
	for _, k := range []struct{ key, text string }{{"match", s.Match}, {"extract", s.Extract}} {
		if s.Run == "" && k.text != "" && (k.key != "match" || !s.ChecksValue()) {
			add(k.key, k.key+" needs run")
		}
	}
	type setKey struct {
		key string
		set bool
	}
	command := []setKey{{"cwd", s.Cwd != ""}, {"env", len(s.Env) > 0}, {"allow_exit", len(s.AllowExit) > 0}}
	text := "a connection step runs no command; remove "
	switch {
	case s.ChecksValue():
		text = "a check on a value runs no command; remove "
		command = append(command, setKey{"retry", !s.Retry.isZero()}, setKey{"timeout", s.Timeout != ""}, setKey{"inputs", len(s.Inputs) > 0})
	case !action || kinds != 1:
		command = nil
	}
	for _, k := range command {
		if k.set {
			add(k.key, text+k.key)
		}
	}
	return append(out, s.askIssues(at, label)...)
}

// loopIssues checks the keys of a loop, that no other step has them, and what
// a step in a loop cannot do.
func (p stepPlace) loopIssues() IssueList {
	var out IssueList
	add := func(key, msg string) {
		out = append(out, stepIssue(p.at, p.label, key, CodeStepLoop, SeverityError, msg))
	}
	type setKey struct {
		key string
		set bool
	}
	keys, text := []setKey{{"max", p.Max != 0}, {"on_item_fail", p.OnItemFail != ""}}, "%s needs for_each"
	if p.Type() == StepEach {
		text = "a For each step has no %s; set it on the steps in it"
		keys = []setKey{{"retry", !p.Retry.isZero()}, {"timeout", p.Timeout != ""}, {"inputs", len(p.Inputs) > 0}, {"outputs", len(p.Outputs) > 0},
			{"cwd", p.Cwd != ""}, {"env", len(p.Env) > 0}, {"match", p.Match != ""}, {"extract", p.Extract != ""}, {"allow_exit", len(p.AllowExit) > 0},
			{"harness", p.Harness.Name != ""}, {"model", p.Model != ""}, {"items", p.Items != ""}, {"fields", len(p.Fields) > 0},
			{"options", len(p.Options) > 0 || p.OptionsFrom != ""}, {"answer", p.Answer != ""}, {"no_answer", p.NoAnswer != ""},
			{"while_waiting", p.WhileWaiting != ""}}
		if p.ForEach != EventList && !stepListRefRe.MatchString(p.ForEach) {
			add("for_each", "use the list of an earlier step, steps.<id>.<list>, or "+EventList)
		}
		if len(p.Steps) == 0 {
			add("steps", "add a step that runs for each item")
		}
		switch p.OnItemFail {
		case "", ItemFailContinue, ItemFailStop:
		default:
			add("on_item_fail", "use continue or stop")
		}
	}
	for _, k := range keys {
		if k.set {
			add(k.key, fmt.Sprintf(text, k.key))
		}
	}
	switch {
	case !p.nested:
	case p.Type() == StepEach:
		add("", "a For each step cannot be in another one")
	case p.Type() == StepAsk:
		add("", "a step in a For each step cannot ask a person; ask before it, with items")
	case p.OnFail == OnFailAgent:
		add("on_fail", "use stop or continue; the on_fail of the For each step can wake the agent")
	}
	return out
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
		}{{"items", s.Items != ""}, {"label", s.Label != ""}, {"fields", len(s.Fields) > 0}, {"options", len(s.Options) > 0 || s.OptionsFrom != ""},
			{"answer", s.Answer != ""}, {"no_answer", s.NoAnswer != ""}, {"while_waiting", s.WhileWaiting != ""}} {
			if k.set {
				add(k.key, k.key+" needs ask")
			}
		}
		return out
	}
	picks := len(s.Options) > 0 || s.OptionsFrom != ""
	switch {
	case s.Items != "" && (picks || s.Answer != ""):
		add("items", "a question about items takes Approve or Reject for each item; remove options and answer")
	case len(s.Fields) > 0 && (picks || s.Answer != ""):
		add("fields", "a question with fields takes Approve or Reject; remove options and answer")
	case picks && s.Answer != "":
		add("answer", "use only one of options and answer")
	case s.Answer != "" && s.Answer != AnswerText:
		add("answer", "use text, or remove answer to ask for approve or reject")
	}
	if msg := s.optionsFault(); msg != "" {
		add("options", msg)
	}
	if s.Items != "" && !stepListRefRe.MatchString(s.Items) {
		add("items", "use the list of an earlier step: steps.<id>.<list>")
	}
	if s.Label != "" && s.Items == "" {
		add("label", "label needs items")
	}
	if msg := s.fieldsFault(); msg != "" {
		add("fields", msg)
	}
	switch s.WhileWaiting {
	case "", WhileWaitingHold, WhileWaitingRelease:
	default:
		add("while_waiting", "use hold or release")
	}
	switch s.NoAnswer {
	case "", NoAnswerStop, NoAnswerReject:
	default:
		add("no_answer", "use stop or reject")
	}
	if len(s.Outputs) > 0 {
		add("outputs", "an ask step has fixed outputs; remove outputs")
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
	if s.OptionsFrom != "" && !stepListRefRe.MatchString(s.OptionsFrom) {
		return "use a list of options, or the list of an earlier step: steps.<id>.<list>"
	}
	if s.Options == nil {
		return ""
	}
	if n := len(s.Options); n < minAskOptions || n > MaxAskOptions {
		return fmt.Sprintf("give %d to %d options", minAskOptions, MaxAskOptions)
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

// fieldsFault is the first problem of the fields of an ask step. With no
// items, a field starts with the value of the input that has its name.
func (s Step) fieldsFault() string {
	seen := map[string]bool{}
	for _, f := range s.Fields {
		switch {
		case f.Name == "":
			return "a field has no name"
		case seen[f.Name]:
			return "the field " + f.Name + " is there two times"
		case slices.Contains([]string{"answer", "note", "status", "exit"}, f.Name):
			return f.Name + " is a name that Trebi uses; use another name for this field"
		case s.Items == "" && !slices.ContainsFunc(s.Inputs, func(in StepInput) bool { return in.Name == f.Name }):
			return "the field " + f.Name + " needs an input of the same name; its value is the start text"
		}
		seen[f.Name] = true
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
	var options any = s.Options
	if s.OptionsFrom != "" {
		options = s.OptionsFrom
	}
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
		{"for_each", s.ForEach, s.ForEach != ""},
		{"items", s.Items, s.Items != ""},
		{"label", s.Label, s.Label != ""},
		{"max", s.Max, s.Max != 0},
		{"on_item_fail", string(s.OnItemFail), s.OnItemFail != ""},
		{"fields", s.Fields, len(s.Fields) > 0},
		{"options", options, len(s.Options) > 0 || s.OptionsFrom != ""},
		{"answer", s.Answer, s.Answer != ""},
		{"no_answer", string(s.NoAnswer), s.NoAnswer != ""},
		{"while_waiting", string(s.WhileWaiting), s.WhileWaiting != ""},
		{"connection", s.Connection, s.Connection != ""},
		{"action", s.Action, s.Action != ""},
		{"inputs", s.Inputs, len(s.Inputs) > 0},
		{"outputs", s.Outputs, len(s.Outputs) > 0},
		{"if", s.If, s.If != ""},
		{"repairs", s.Repairs, s.Repairs != ""},
		{"timeout", s.Timeout, s.Timeout != ""},
		{"retry", retry, retrySet},
		{"on_fail", string(s.OnFail), s.OnFail != ""},
		{"cwd", s.Cwd, s.Cwd != ""},
		{"env", s.Env, len(s.Env) > 0},
		{"steps", s.Steps, len(s.Steps) > 0},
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
		"ask": &p.Ask, "for_each": &p.ForEach, "items": &p.Items, "label": &p.Label, "answer": &p.Answer, "connection": &p.Connection, "action": &p.Action,
		"if": &p.If, "repairs": &p.Repairs, "timeout": &p.Timeout, "cwd": &p.Cwd,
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
		if val.Kind == yaml.ScalarNode && val.ShortTag() == "!!str" && val.Value != "" {
			p.OptionsFrom = val.Value
		} else {
			err = val.Decode(&p.Options)
		}
	case "fields":
		if err = val.Decode(&p.Fields); err != nil {
			p.Fields = nil
		}
	case "max":
		if err = val.Decode(&p.Max); err == nil && (p.Max < 1 || p.Max > maxLoopItems) {
			p.faults = append(p.faults, stepIssue(p.at, p.label, key, CodeStepLoop, SeverityError, fmt.Sprintf("use a number from 1 to %d", maxLoopItems)))
		}
	case "on_item_fail":
		err = val.Decode(&p.OnItemFail)
	case "steps":
		if val.Kind != yaml.SequenceNode {
			return true, errors.New("steps is not a list")
		}
		p.Steps = parseSteps(p.at+".", val)
	case "while_waiting":
		err = val.Decode(&p.WhileWaiting)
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

// parseSteps reads a list of steps. parent is the path of the loop that has
// them, with a dot.
func parseSteps(parent string, n *yaml.Node) Steps {
	out := make(Steps, 0, len(n.Content))
	for i, item := range n.Content {
		out = append(out, parseStep(parent, i, item))
	}
	return out
}

// parseStep reads one step. A bad key or value becomes a fault; the step
// keeps the parts that parse.
func parseStep(parent string, i int, n *yaml.Node) Step {
	p := stepParser{}
	if id := mapValue(n, "id"); id != nil && id.Kind == yaml.ScalarNode {
		p.ID = id.Value
	}
	p.at, p.label = stepPos(parent, i, p.ID)
	p.read(n)
	return p.Step
}

// parseStepInput reads one input. bad is the message of a fault of the entry.
func parseStepInput(name string, n *yaml.Node) (in StepInput, bad string) {
	in.Name = name
	forced := n.Kind == yaml.MappingNode && len(n.Content) == 2 && n.Content[0].Value == "value"
	if forced {
		n = n.Content[1]
	}
	notFlat := func(c *yaml.Node) bool { return c.Kind != yaml.ScalarNode }
	var err error
	switch {
	case n.Kind == yaml.ScalarNode && !forced && stepInputRefRe.MatchString(n.Value):
		in.Ref = n.Value
	case n.Kind == yaml.AliasNode || slices.ContainsFunc(n.Content, notFlat):
		return in, fmt.Sprintf("input %q must be one value, a list of values, or a map of names to values; a list or a map holds no other list or map", name)
	case n.Kind == yaml.MappingNode:
		m := map[string]any{}
		err = n.Decode(&m)
		in.Value = m
	default:
		err = n.Decode(&in.Value)
	}
	if err != nil {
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
// and "step <id>", or steps[<i>] and "step <i+1>" when the id is missing. The
// last form starts with parent, the path of the loop of the step with a dot.
func stepPos(parent string, i int, id string) (at, label string) {
	if id == "" {
		return fmt.Sprintf("%ssteps[%d]", parent, i), fmt.Sprintf("step %d", i+1)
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
