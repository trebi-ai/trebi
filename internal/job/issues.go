package job

import (
	"encoding/json"
	"fmt"
	"regexp"
	"slices"
	"strings"
	"time"
)

// Severities of an issue.
const (
	SeverityError   = "error"
	SeverityWarning = "warning"
	SeverityInfo    = "info"
)

// Issue codes. An error stops validate; a warning and an info do not.
const (
	CodeThreadUnknown         = "thread_unknown"
	CodeInputInvalid          = "input_invalid"
	CodeInputType             = "input_type"
	CodeInputUnknown          = "input_unknown"
	CodeTemplateInvalid       = "template_invalid"
	CodeEventTypeUnknown      = "event_type_unknown"
	CodeTriggerConflict       = "trigger_conflict"
	CodeReplyRoomTaken        = "reply_room_taken"
	CodeRequiredUnfilled      = "required_unfilled"
	CodeMayBeEmpty            = "may_be_empty"
	CodeFieldUnknown          = "field_unknown"
	CodePlaceholderUndeclared = "placeholder_undeclared"
	CodeInputUnused           = "input_unused"
	CodeTriggerAccessReadOnly = "trigger_access_read_only"
	CodeTriggerAccessNone     = "trigger_access_none"
	CodeArchivedAtInvalid     = "archived_at_invalid"
	CodeCompletionSentinel    = "completion_sentinel"
	CodeSendUnchecked         = "send_unchecked"
	CodeSendToolHidden        = "send_tool_hidden"
	CodeSendModeUnused        = "send_mode_unused"
	CodeEmailHTMLByHand       = "email_html_by_hand"

	// Codes of the steps block.
	CodeStepInvalid       = "step_invalid"
	CodeStepRef           = "step_ref"
	CodeStepOutputUnknown = "step_output_unknown"
	CodeStepQuote         = "step_quote"
	CodeStepRefMaybeEmpty = "step_ref_maybe_empty"
	CodeStepsConflict     = "steps_conflict"
	CodeOutputSource      = "output_source"
	CodePlanRequired      = "plan_required"
	CodeStepLoop          = "step_loop"

	// Codes of a Job step against the job that it calls.
	CodeStepJobMissing  = "step_job_missing"
	CodeStepJobSelf     = "step_job_self"
	CodeStepJobCycle    = "step_job_cycle"
	CodeStepJobInput    = "step_job_input"
	CodeStepJobRequired = "step_job_required"

	// Codes of an action step against its connection.
	CodeStepConnection  = "step_connection"
	CodeStepAction      = "step_action"
	CodeStepActionInput = "step_action_input"

	// Codes of the link of an agent or a job to a template.
	CodeTemplateUnknown         = "template_unknown"
	CodeTemplateJobUnknown      = "template_job_unknown"
	CodeTemplateMismatch        = "template_mismatch"
	CodeTemplateInputMissing    = "template_input_missing"
	CodeTemplateInputUndeclared = "template_input_undeclared"
	CodeTemplateFileInvalid     = "template_file_invalid"
)

// Issue is one problem of a job file. Path names the key, for example
// inputs.tone.default or triggers[2].inputs.body.
type Issue struct {
	Path     string `json:"path"`
	Code     string `json:"code"`
	Severity string `json:"severity"`
	Message  string `json:"message"`
}

// IssueList is the issues of one job.
type IssueList []Issue

// MarshalJSON writes a nil list as [].
func (l IssueList) MarshalJSON() ([]byte, error) {
	if l == nil {
		return []byte("[]"), nil
	}
	return json.Marshal([]Issue(l))
}

// Err returns the first error issue.
func (l IssueList) Err() *Issue {
	for i := range l {
		if l[i].Severity == SeverityError {
			return &l[i]
		}
	}
	return nil
}

// Messages lists the messages of one severity.
func (l IssueList) Messages(severity string) []string {
	var out []string
	for _, is := range l {
		if is.Severity == severity {
			out = append(out, is.Message)
		}
	}
	return out
}

// Issues lists the problems of a parsed job that need no connection: the
// inputs block, the steps block, the schedule keys, and the prompt
// placeholders. routed is true when a route names the job, so the prompt may
// use the event vars. The checks that read a connector manifest are in the
// connectors package.
func (j *Job) Issues(routed bool) IssueList {
	var out IssueList
	if _, err := time.Parse(time.RFC3339, j.ArchivedAt); j.ArchivedAt != "" && err != nil {
		out = append(out, Issue{Path: "archived_at", Code: CodeArchivedAtInvalid, Severity: SeverityError, Message: "archived_at must be an RFC3339 time"})
	}
	for _, in := range j.Inputs {
		out = append(out, in.faults...)
	}
	for _, in := range j.Outputs {
		out = append(out, in.faults...)
	}
	out = append(out, j.outputsIssues()...)
	out = append(out, j.stepsIssues()...)
	for i, tr := range j.Triggers {
		out = append(out, j.triggerIssues(fmt.Sprintf("triggers[%d]", i), tr, false)...)
	}
	out = append(out, j.promptIssues(routed)...)
	out = append(out, j.SentinelIssues()...)
	out = append(out, j.ReportIssues()...)
	return out
}

// outputsIssues checks that a step job has a step that can give each job
// output: a prompt or command step that declares the field, or a job step.
// The outputs of a job step are those of the job that it calls: StepJobIssues
// checks them when that job is known.
func (j *Job) outputsIssues() IssueList {
	if !j.IsSteps() {
		return nil
	}
	var out IssueList
	for _, o := range j.Outputs {
		if !j.stepGives(o.Name, true) {
			out = append(out, Issue{Path: "outputs." + o.Name, Code: CodeOutputSource, Severity: SeverityError, Message: "no step gives this output"})
		}
	}
	return out
}

// stepGives reports whether a step declares the job output name: a prompt,
// command, or action step in its outputs block, an ask step with its answer or
// note, a loop with its fixed outputs, and a job step when jobSteps is set.
func (j *Job) stepGives(name string, jobSteps bool) bool {
	for _, s := range j.Steps {
		switch s.Type() {
		case StepJob:
			if jobSteps {
				return true
			}
		case StepPrompt, StepCommand, StepAsk, StepAction, StepEach:
			if _, ok := s.Gives().Get(name); ok {
				return true
			}
		}
	}
	return false
}

// stepsIssues checks the job keys that a step job refuses, then the steps. A
// job with steps is a step job, also when its runtime key says another
// runtime: the conflict is an issue.
func (j *Job) stepsIssues() IssueList {
	var out IssueList
	hasSteps, isSteps := len(j.Steps) > 0, j.IsSteps()
	if isSteps && !hasSteps {
		out = append(out, Issue{Path: "steps", Code: CodeStepsConflict, Severity: SeverityWarning, Message: "add a step; the job does not run until it has one"})
	}
	if hasSteps {
		switch {
		case j.Kind != "job":
			out = append(out, Issue{Path: "steps", Code: CodeStepsConflict, Severity: SeverityError, Message: "steps belong in a job; an agent has no steps"})
		case j.Link != nil && j.Link.ownSteps:
			out = append(out, Issue{Path: "steps", Code: CodeStepsConflict, Severity: SeverityError, Message: "the steps come from the template; unlink the job to change them"})
		}
		if !isSteps && j.Runtime != "" {
			out = append(out, Issue{Path: "steps", Code: CodeStepsConflict, Severity: SeverityError, Message: "a job with runtime: " + j.Runtime + " cannot hold steps; remove the runtime key"})
		}
	}
	if hasSteps || isSteps {
		out = append(out, j.stepJobIssues()...)
		out = append(out, j.Steps.issues(j.Inputs)...)
	}
	return append(out, j.onFailIssues(hasSteps || isSteps)...)
}

// stepJobIssues checks the keys of a step job that need a conversation or a
// harness at the job level. They are only warnings when the steps come from a
// template: an update of the template must not stop the job.
func (j *Job) stepJobIssues() IssueList {
	var out IssueList
	fromTemplate := j.Link != nil && j.Link.Sources["steps"] == ChoiceTemplate
	add := func(path, msg string) {
		sev := SeverityError
		if fromTemplate {
			sev, msg = SeverityWarning, "the job runs the steps of its template, so "+path+" has no effect"
		}
		out = append(out, Issue{Path: path, Code: CodeStepsConflict, Severity: sev, Message: msg})
	}
	if j.Harness != "" {
		add("harness", "a step job has no harness; set the harness on the prompt step")
	}
	if j.ContinuePrompt != "" {
		add("continue_prompt", "a step job has no conversation to continue; remove continue_prompt")
	}
	for i, tr := range j.Triggers {
		switch {
		case tr.Continues():
			add(fmt.Sprintf("triggers[%d].replies", i), "a step job has no conversation to continue; remove replies: continue")
		case tr.RepliesInChat():
			add(fmt.Sprintf("triggers[%d].chat", i), "a step job has no chat to answer in; remove chat: reply")
		}
	}
	return out
}

// onFailIssues checks the job on_fail key. stepJob is true for a job with
// steps or with runtime: steps.
func (j *Job) onFailIssues(stepJob bool) IssueList {
	switch j.OnFail {
	case "":
	case OnFailAgent, OnFailAlert:
		switch {
		case !stepJob:
			return IssueList{{Path: "on_fail", Code: CodeStepInvalid, Severity: SeverityWarning, Message: "on_fail applies only to step jobs"}}
		case j.OnFail == OnFailAgent && j.Owner == "":
			return IssueList{{Path: "on_fail", Code: CodeStepInvalid, Severity: SeverityWarning, Message: "no agent owns this job; failures go to the inbox"}}
		}
	default:
		return IssueList{{Path: "on_fail", Code: CodeStepInvalid, Severity: SeverityError, Message: "use agent or alert"}}
	}
	return nil
}

// ThreadIssues gives an error when known does not take the thread key.
func (j *Job) ThreadIssues(known func(id string) bool) IssueList {
	if j.Thread == "" || known(j.Thread) {
		return nil
	}
	return IssueList{{Path: "thread", Code: CodeThreadUnknown, Severity: SeverityError, Message: "thread " + j.Thread + " is not a chat that this job can post in"}}
}

// CompletionPrefix is the start of the run completion sentinel. The runtime
// adds it; a prompt must not hold it.
const CompletionPrefix = "TREBI_RUN_COMPLETE"

// NoReplyToken is the text an agent writes when a chat message needs no reply.
const NoReplyToken = "TREBI_NO_REPLY"

// SentinelIssues gives one warning for each prompt field that holds
// CompletionPrefix: path "prompt" (the JOB.md or AGENT.md body) and
// "continue_prompt".
func (j *Job) SentinelIssues() IssueList {
	var out IssueList
	for _, f := range []struct{ path, text string }{{"prompt", j.Prompt}, {"continue_prompt", j.ContinuePrompt}} {
		if strings.Contains(f.text, CompletionPrefix) {
			out = append(out, Issue{Path: f.path, Code: CodeCompletionSentinel, Severity: SeverityWarning,
				Message: "the prompt holds " + CompletionPrefix + "; the runtime adds it, so the run can end early or the token can go to a chat. Remove it."})
		}
	}
	return out
}

// emailHTMLRE finds a prompt that tells the run to make its own mail HTML:
// a send with --html or --html-file, an inbox-cli send, "email ... as HTML",
// "HTML email", and "write ... HTML" within 40 characters in a sentence that
// also says email, Gmail, or by hand. A gap does not cross the end of a
// sentence, so "Write an HTML report to x.html" and "the page is
// server-rendered HTML" do not match.
const (
	reWrite = `\bwrit(?:e|es|ing|ten)\b`
	reGap   = `(?:[^\n.!?]|\.\S)` // one character that does not end a sentence
	reHTML  = `\.?\bhtml\b`
	reEmail = `(?:\b(?:e-?mail|g?mail)\b|\bby hand\b)`
)

var emailHTMLRE = regexp.MustCompile(`(?i)(?:^|[^\w-])--html(?:-file)?\b` +
	`|\binbox-cli\b[^\n]*\bsend\b` +
	`|\b(?:e-?mail|mail|send)\b` + reGap + `{0,40}\bas (?:an? )?html\b` +
	`|\bhtml (?:e-?mails?|mails?|newsletters?)\b` +
	`|` + reEmail + reGap + `*` + reWrite + reGap + `{0,40}` + reHTML +
	`|` + reWrite + reGap + `{0,40}` + reHTML + reGap + `*` + reEmail +
	`|` + reWrite + reGap + `{0,40}` + reEmail + reGap + `{0,40}` + reHTML)

// negatedRE ends a text before a match that forbids it: "Do not write HTML"
// and "Never use --html" are rules against hand HTML, not hand HTML.
var negatedRE = regexp.MustCompile(`(?i)\b(?:not|never|don't)(?:\s+use)?\s*$`)

// ReportIssues gives one warning for each prompt field that tells the run to
// write its own email HTML. Such a mail changes from run to run; a report
// template does not.
func (j *Job) ReportIssues() IssueList {
	var out IssueList
	for _, f := range []struct{ path, text string }{{"prompt", j.Prompt}, {"continue_prompt", j.ContinuePrompt}} {
		hit := false
		for _, m := range emailHTMLRE.FindAllStringIndex(f.text, -1) {
			if !negatedRE.MatchString(f.text[max(0, m[0]-20):m[0]]) {
				hit = true
				break
			}
		}
		if hit {
			out = append(out, Issue{Path: f.path, Code: CodeEmailHTMLByHand, Severity: SeverityWarning,
				Message: "the job writes its own email HTML; use a report template: trebi guide reports"})
		}
	}
	return out
}

// Warnings lists the warning messages of Issues.
func (j *Job) Warnings(routed bool) []string { return j.Issues(routed).Messages(SeverityWarning) }

// RouteIssues checks the event trigger that a route gives for j, under
// path: the conflicts, the inputs map, and the batch vars of the prompt.
func (j *Job) RouteIssues(path string, tr Trigger) IssueList {
	out := j.triggerIssues(path, tr, true)
	if tr.Batched() {
		out = append(out, j.batchIssues(path+".batch", tr)...)
	}
	return out
}

// triggerIssues checks the keys of one trigger and its inputs map.
func (j *Job) triggerIssues(path string, tr Trigger, routed bool) IssueList {
	var out IssueList
	add := func(p, code, sev, msg string) {
		out = append(out, Issue{Path: p, Code: code, Severity: sev, Message: msg})
	}
	if key, msg := tr.conflict(); key != "" {
		add(path+"."+key, CodeTriggerConflict, SeverityError, msg)
	}
	schedule := tr.Family != "event"
	list := j.InputList(routed)
	for _, mv := range tr.Inputs {
		p := path + ".inputs." + mv.Name
		in, ok := list.Get(mv.Name)
		var code, msg string
		switch {
		case !ok:
			code, msg = CodeInputUnknown, fmt.Sprintf("%q is not an input of this job", mv.Name)
		case !mv.IsTemplate():
			if _, err := in.Coerce(mv.Value); err != nil {
				code, msg = CodeInputInvalid, err.Error()
			}
		case schedule:
			code, msg = CodeTemplateInvalid, fmt.Sprintf("%s: a schedule has no event; use a fixed value", in.Title())
		case templateFault(mv.Value) != "":
			code, msg = CodeTemplateInvalid, fmt.Sprintf("%s: %s", in.Title(), templateFault(mv.Value))
		}
		if code != "" {
			add(p, code, SeverityError, msg)
		}
	}
	for _, in := range list {
		if _, ok := tr.Inputs.Get(in.Name); ok || !in.Required || in.Default != nil {
			continue
		}
		switch {
		case schedule:
			add(path+".inputs."+in.Name, CodeRequiredUnfilled, SeverityError,
				fmt.Sprintf("%s is required, but this schedule does not fill it; add a fixed value or a default", in.Title()))
		case tr.Manual:
			add(path+".inputs."+in.Name, CodeRequiredUnfilled, SeverityInfo,
				fmt.Sprintf("%s: the run form asks for it when the event does not fill it", in.Title()))
		}
	}
	return out
}

// promptIssues checks the placeholders of the prompt against the inputs
// block. A step job has no prompt: it checks that a step reads each input.
func (j *Job) promptIssues(routed bool) IssueList {
	var out IssueList
	if len(j.Inputs) == 0 {
		return out
	}
	if j.IsSteps() {
		return j.stepInputIssues()
	}
	keys := DiscoverInputKeys(j.Prompt)
	for _, k := range j.undeclaredPlaceholders(routed) {
		out = append(out, Issue{Path: "prompt", Code: CodePlaceholderUndeclared, Severity: SeverityWarning,
			Message: fmt.Sprintf("{{%s}} is not in inputs; the run form shows it as free text", k)})
	}
	for _, in := range j.Inputs {
		if !slices.Contains(keys, in.Name) {
			out = append(out, Issue{Path: "inputs." + in.Name, Code: CodeInputUnused, Severity: SeverityWarning,
				Message: fmt.Sprintf("the prompt does not use {{%s}}", in.Name)})
		}
	}
	return out
}

// stepInputIssues warns about each input that no step reads.
func (j *Job) stepInputIssues() IssueList {
	var out IssueList
	used := map[string]bool{}
	for _, s := range j.Steps.All() {
		refs, _ := s.refs()
		for _, r := range refs {
			if r.scope == "inputs" {
				used[r.path] = true
			}
		}
		// The prompt or the question also reads an input of the job by its name.
		for _, t := range s.texts() {
			parts, _ := t.refs(false)
			for _, r := range parts {
				if r.Path == "" {
					used[r.Scope] = true
				}
			}
		}
	}
	for _, in := range j.Inputs {
		if !used[in.Name] {
			out = append(out, Issue{Path: "inputs." + in.Name, Code: CodeInputUnused, Severity: SeverityWarning,
				Message: "no step uses inputs." + in.Name})
		}
	}
	return out
}

// batchIssues warns about the prompt vars that stay empty in a batch run.
func (j *Job) batchIssues(path string, tr Trigger) IssueList {
	var out IssueList
	for _, k := range DiscoverInputKeys(j.Prompt) {
		if singleEventVars[k] || (tr.Extract != "" && !batchVars[k]) {
			out = append(out, Issue{Path: path, Code: CodeMayBeEmpty, Severity: SeverityWarning,
				Message: fmt.Sprintf("{{%s}} is empty in a batch run; use {{events}} or {{events_file}}", k)})
		}
	}
	return out
}

// conflict returns the key and the message of a trigger_conflict issue.
func (t Trigger) conflict() (key, msg string) {
	schedule := t.Family != "event"
	switch {
	case schedule && t.Manual:
		return "manual", `"manual" applies only to an event trigger`
	case schedule && len(t.Types) > 0:
		return "types", `"types" applies only to an event trigger`
	case t.Manual && t.Batched():
		return "manual", `"manual" cannot be used with "batch"; a person starts one run for one event`
	case t.Manual && t.Continues():
		return "manual", `"manual" cannot be used with "replies: continue"`
	case t.Manual && t.Chat == ChatReply:
		return "manual", `"manual" cannot be used with "chat: reply"; a run that a person starts has no chat`
	}
	return "", ""
}
