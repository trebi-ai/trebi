package job

import (
	"cmp"
	"fmt"
	"slices"
	"strconv"
	"strings"
	"time"
)

// StepView is one step of a job as the routes read it.
type StepView struct {
	ID         string            `json:"id"`
	Index      int               `json:"index"` // 1-based, in file order
	Name       string            `json:"name"`
	Type       StepType          `json:"type"`
	Run        string            `json:"run"`
	Match      string            `json:"match"`
	Extract    string            `json:"extract"`
	AllowExit  []int             `json:"allow_exit"`
	Prompt     string            `json:"prompt"`
	PromptFile string            `json:"prompt_file"`
	Job        string            `json:"job"`
	JobAgent   string            `json:"job_agent"` // the owner agent of the called job; the route fills it
	Ask        string            `json:"ask"`
	Items      string            `json:"items"`
	Label      string            `json:"label"`
	Fields     []AskField        `json:"fields"`
	Options    []string          `json:"options"`
	Answer     string            `json:"answer"`
	NoAnswer   NoAnswer          `json:"no_answer"`
	ForEach    string            `json:"for_each,omitempty"`
	Max        int               `json:"max,omitempty"`
	OnItemFail ItemFail          `json:"on_item_fail,omitempty"`
	Steps      []StepView        `json:"steps,omitempty"` // the steps of a loop; Index counts in the loop
	Connection string            `json:"connection"`
	Action     string            `json:"action"`
	Harness    string            `json:"harness"`
	Model      string            `json:"model"`
	Inputs     map[string]string `json:"inputs"` // input name to its reference or its value as text
	// InputValues has each input as the file has it, so a list or a map stays one.
	InputValues map[string]any `json:"input_values"`
	Outputs     Outputs        `json:"outputs"`
	Retry       *Retry         `json:"retry"`
	Timeout     string         `json:"timeout"`
	OnFail      OnFail         `json:"on_fail"`
	If          string         `json:"if"`
	Repairs     string         `json:"repairs"`
	Rules       string         `json:"rules"`
	UsedBy      []StepUse      `json:"used_by"`
	ChangedBy   *StepChange    `json:"changed_by"`
	// Tested has the type of each value of the last good test. Only the route of one step fills it.
	Tested map[string]string `json:"tested,omitempty"`

	// OptionsFrom is the reference in the options key of the file.
	OptionsFrom  string       `json:"options_from,omitempty"`
	WhileWaiting WhileWaiting `json:"while_waiting"`
}

// StepUse names a step that reads a value of another step.
type StepUse struct {
	Step   string   `json:"step"`
	Fields []string `json:"fields"` // empty for a repair
}

// StepChange is the change record of the last write of a step. T3b fills it.
type StepChange struct {
	ChangeID   string    `json:"change_id"`
	AuthorKind string    `json:"author_kind"`
	AuthorName string    `json:"author_name"`
	At         time.Time `json:"at"`
}

// StepViews lists the steps of the job in file order, each with the steps
// that read a value of it.
func (j *Job) StepViews() []StepView {
	uses := map[string][]StepUse{}
	for _, r := range j.StepRefs() {
		list := uses[r.Step]
		i := slices.IndexFunc(list, func(u StepUse) bool { return u.Step == r.From })
		if i < 0 {
			i, list = len(list), append(list, StepUse{Step: r.From, Fields: []string{}})
		}
		if r.Field != "" && !slices.Contains(list[i].Fields, r.Field) {
			list[i].Fields = append(list[i].Fields, r.Field)
		}
		uses[r.Step] = list
	}
	return j.views(j.Steps, uses)
}

// views are the views of one list of steps of the job.
func (j *Job) views(steps Steps, uses map[string][]StepUse) []StepView {
	out := make([]StepView, 0, len(steps))
	for i, s := range steps {
		v := StepView{
			ID: s.ID, Index: i + 1, Name: s.Name, Type: s.Type(), Run: s.Run, Match: s.Match, Extract: s.Extract,
			Prompt: s.Prompt, PromptFile: s.PromptFile, Job: s.Job, Harness: s.Harness.Name, Model: s.Model,
			Ask: s.Ask, Options: append([]string{}, s.Options...), Answer: s.Answer, NoAnswer: s.NoAnswer,
			Items: s.Items, Label: s.Label, Fields: append([]AskField{}, s.Fields...), OptionsFrom: s.OptionsFrom, WhileWaiting: s.WhileWaiting,
			Connection: s.Connection, Action: s.Action,
			Inputs: map[string]string{}, InputValues: map[string]any{}, Outputs: s.Gives(), Timeout: s.Timeout, OnFail: cmp.Or(s.OnFail, OnFailStop),
			If: s.If, Repairs: s.Repairs, Rules: s.RulesText(j.OnFail, j.Steps),
		}
		for _, in := range s.Inputs {
			v.Inputs[in.Name] = cmp.Or(in.Ref, RenderValue(in.Value))
			v.InputValues[in.Name] = in.fileValue()
		}
		if v.AllowExit, v.UsedBy = s.AllowExit, uses[s.ID]; v.AllowExit == nil {
			v.AllowExit = []int{}
		}
		if v.UsedBy == nil {
			v.UsedBy = []StepUse{}
		}
		if r := s.Retry; !r.isZero() {
			v.Retry = &r
		}
		if v.Type == StepEach {
			v.ForEach, v.Max, v.OnItemFail, v.Steps = s.ForEach, s.MaxItems(), cmp.Or(s.OnItemFail, ItemFailContinue), j.views(s.Steps, uses)
		}
		out = append(out, v)
	}
	return out
}

// RulesText is the short text of the retry, time limit, failure, and
// condition rules of a step. It joins one part for each rule. jobOnFail is
// the on_fail key of the job: a stop wakes the agent, or sends an alert
// with on_fail: alert. steps are the steps of the job: they give the name of
// a repaired step and the loop of the step.
func (s Step) RulesText(jobOnFail OnFail, steps Steps) string {
	_, loop, _ := steps.Find(s.ID)
	nested := loop.Type() == StepEach
	parts := []string{s.retryRule(), s.timeRule(), s.failRule(jobOnFail, nested)}
	switch {
	case s.Type() == StepEach && s.OnItemFail == ItemFailStop:
		parts = []string{"Stops the run if an item fails"}
	case s.Type() == StepEach:
		parts = []string{"Goes on with the next item if one fails"}
	case s.ChecksValue():
		parts = parts[2:] // one try, with no process
	case s.Type() == StepAsk:
		parts = []string{"Waits at most " + RuleTime(s.AskLimit().String()), s.noAnswerRule(jobOnFail)}
		if s.WhileWaiting == WhileWaitingRelease {
			parts = append(parts, "Lets the next runs start while it waits")
		}
	}
	switch {
	case s.If == "":
	case nested && s.Always() && !strings.Contains(s.If, "failed("):
		parts = append(parts, "Also when the item fails")
	default:
		parts = append(parts, s.ifRule())
	}
	if s.Repairs != "" {
		target, _, _ := steps.Find(s.Repairs)
		parts = append(parts, "Only when "+cmp.Or(target.Name, s.Repairs)+" fails")
	}
	return strings.Join(parts, " · ")
}

// noAnswerRule is what happens when no answer comes to an ask step.
func (s Step) noAnswerRule(jobOnFail OnFail) string {
	if s.NoAnswer == NoAnswerReject {
		return "With no answer, goes on as if the answer is Reject"
	}
	return "With no answer, stops the run, then " + s.afterStop(jobOnFail)
}

// retryRule is the retry rule of a step.
func (s Step) retryRule() string {
	r, n := s.Retry, s.Retry.Tries()
	if n <= 1 && len(r.OnExit) == 0 {
		return "No retry"
	}
	parts := []string{fmt.Sprintf("Tries %s", plural(n, "time"))}
	if r.Delay != "" {
		parts = append(parts, RuleTime(r.Delay)+" apart")
	}
	if r.Backoff > 1 {
		parts = append(parts, "then "+backoffText(r.Backoff))
	}
	if len(r.OnExit) > 0 {
		codes := make([]string, len(r.OnExit))
		for i, c := range r.OnExit {
			codes[i] = strconv.Itoa(c)
		}
		parts = append(parts, "only for exit "+strings.Join(codes, ", "))
	}
	return strings.Join(parts, ", ")
}

// backoffText names how much longer each next wait is.
func backoffText(backoff float64) string {
	if backoff == 2 {
		return "twice as long"
	}
	if backoff == float64(int64(backoff)) {
		return fmt.Sprintf("%d times as long", int64(backoff))
	}
	return fmt.Sprintf("%g times as long", backoff)
}

// timeRule is the time limit of a step.
func (s Step) timeRule() string {
	switch {
	case s.Type() == StepAction:
		return "Time limit " + RuleTime(s.ActionLimit().String())
	case s.Timeout == "":
		return "No time limit for the step"
	}
	return "Time limit " + RuleTime(s.Timeout)
}

// failRule is what happens after the step fails.
func (s Step) failRule(jobOnFail OnFail, nested bool) string {
	switch {
	case nested && s.Type() == StepCheck:
		return "Else the item is Skipped"
	case s.ChecksValue():
		return "Else the run is Skipped, with no alert"
	case s.Type() == StepCheck:
		return "Goes on when the result is true. Else the run is Skipped."
	case s.OnFail == OnFailContinue:
		return "Goes on if it fails"
	case nested:
		return "Stops the item if it fails"
	}
	return "Stops the run if it fails, then " + s.afterStop(jobOnFail)
}

// afterStop is what Trebi does after the step stops the run.
func (s Step) afterStop(jobOnFail OnFail) string {
	if s.OnFail != OnFailAgent && jobOnFail == OnFailAlert {
		return "sends an alert"
	}
	return "wakes the agent"
}

// ifRule is the condition of a step.
func (s Step) ifRule() string {
	switch {
	case strings.Contains(s.If, "failed("):
		return "Only after a failure"
	case s.Always():
		return "Also when the run stops early"
	}
	return "Only when " + s.If
}

// RuleTime writes a duration of a rule in plain words.
func RuleTime(text string) string {
	d, err := time.ParseDuration(text)
	if err != nil || d <= 0 {
		return text
	}
	switch {
	case d < time.Minute || d%time.Minute != 0:
		return fmt.Sprintf("%d s", d/time.Second)
	case d < time.Hour:
		return fmt.Sprintf("%d min", d/time.Minute)
	case d%time.Hour == 0:
		return fmt.Sprintf("%d h", d/time.Hour)
	}
	return fmt.Sprintf("%d h %d min", d/time.Hour, d%time.Hour/time.Minute)
}

// plural is n with the word, plural when n is above one.
func plural(n int, word string) string {
	if n == 1 {
		return "1 " + word
	}
	return fmt.Sprintf("%d %ss", n, word)
}
