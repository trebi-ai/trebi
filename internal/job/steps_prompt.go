package job

import (
	"cmp"
	"errors"
	"fmt"
	"slices"
	"strings"
)

// PromptValues are the values that the {{ }} parts of the prompt of a
// Prompt step read: the inputs of the step, the values of the workflow, and
// the two folders that a built-in name gives.
type PromptValues struct {
	StepInputs map[string]any
	// Item is the item that a label names. A field that it does not have is
	// empty. The item of a step in a loop is in Values.
	Item                 any
	Values               CommandValues
	JobDir, WorkspaceDir string
}

// itemScope is the scope that reads the item of a label or of a loop.
const itemScope = "item"

// promptBuiltins are the names that the prompt of a step reads with no scope.
var promptBuiltins = map[string]bool{"job_dir": true, "workspace_dir": true} //nolint:gochecknoglobals // static set

// promptReserved are the names that an input of a Prompt step cannot have:
// the built-ins and the scopes.
var promptReserved = map[string]bool{ //nolint:gochecknoglobals // static set
	"job_dir": true, "workspace_dir": true, "steps": true, "inputs": true, "run": true, "secrets": true,
}

// PromptRefs lists each {{ }} part of the prompt of a Prompt step. A prompt
// is not a command: a quote is text, and a bare name is an input of the
// step. It reads the scopes inputs, steps, run and those of extra. The issues
// have no path: the caller sets it.
func PromptRefs(text string, extra ...string) ([]CommandRef, []Issue) {
	s := commandScan{text: text}
	for ; s.i < len(s.text); s.i++ {
		if strings.HasPrefix(s.text[s.i:], "{{") {
			s.template()
		}
	}
	var issues []Issue
	// The scanner faults each scope that a command cannot read. A prompt
	// reads other scopes, so the issue of a scope starts here.
	for _, is := range s.issues {
		if is.Code != CodeStepRef {
			issues = append(issues, is)
		}
	}
	for _, ref := range s.refs {
		switch {
		case ref.Path == "", slices.Contains(extra, ref.Scope):
		case ref.Scope == "secrets":
			issues = append(issues, Issue{Code: CodeStepRef, Severity: SeverityError, Message: "a prompt cannot read a secret"})
		case ref.Scope != "inputs" && ref.Scope != "steps" && ref.Scope != "run":
			issues = append(issues, Issue{Code: CodeStepRef, Severity: SeverityError,
				Message: fmt.Sprintf("{{ %s.%s }} is not a value that a prompt can read; use an input of the step, steps.<id>.<field>, inputs.<name>, or run.<key>", ref.Scope, ref.Path)})
		}
	}
	return s.refs, issues
}

// RenderPrompt replaces each {{ }} part of the prompt of a Prompt step with
// its value as plain text: an input of the step by its name, steps.<id>.<field>,
// inputs.<name>, run.<key>, and the folders job_dir and workspace_dir. A
// name that no value gives stays as it is. A value that an earlier step did
// not give is ErrCommandRef. A prompt cannot read a secret.
func RenderPrompt(text string, v PromptValues) (string, error) {
	var extra []string
	if v.Item != nil || v.Values.Item != nil {
		extra = append(extra, itemScope)
	}
	refs, issues := PromptRefs(text, extra...)
	for _, is := range issues {
		if is.Code == CodeStepRef {
			return "", errors.New(is.Message)
		}
	}
	var b strings.Builder
	last := 0
	for _, ref := range refs {
		part, err := v.part(ref)
		if err != nil {
			return "", err
		}
		if part == nil {
			continue // a name that no value gives stays as it is
		}
		b.WriteString(text[last:ref.Start])
		b.WriteString(*part)
		last = ref.End
	}
	b.WriteString(text[last:])
	return b.String(), nil
}

// part is the text that takes the place of one reference of a prompt. A
// bare name is an input of the step, a built-in, or an input of the job.
func (v PromptValues) part(ref CommandRef) (*string, error) {
	if ref.Scope == itemScope && v.Item != nil {
		val := v.Item
		if ref.Path != "" {
			obj, _ := val.(map[string]any)
			val = obj[ref.Path] // a field that is not there is empty
		}
		s := RenderValue(val)
		return &s, nil
	}
	if ref.Path != "" || ref.Scope == itemScope && v.Values.Item != nil {
		s, err := v.Values.text(ref.Scope, ref.Path)
		return &s, err
	}
	if val, ok := v.StepInputs[ref.Scope]; ok {
		s := RenderValue(val)
		return &s, nil
	}
	switch ref.Scope {
	case "job_dir":
		return &v.JobDir, nil
	case "workspace_dir":
		return &v.WorkspaceDir, nil
	}
	if s, ok := v.Values.Inputs[ref.Scope]; ok {
		return &s, nil
	}
	return nil, nil
}

// promptIssues checks the inline prompt of a Prompt step, or the question of
// an ask step: the parts that a prompt cannot read, the names that no value gives, the names of its inputs
// that a prompt uses, and on_exit, which a command step alone can use.
func (s stepPlace) promptIssues(inputs Inputs) IssueList { //nolint:gocyclo // one branch per rule of a text
	texts := s.texts()
	if len(texts) == 0 {
		return nil
	}
	var out IssueList
	add := func(key, code, sev, msg string) {
		out = append(out, stepIssue(s.at, s.label, key, code, sev, msg))
	}
	declared := map[string]bool{}
	for _, in := range s.Inputs {
		declared[in.Name] = true
		if promptReserved[in.Name] || s.nested && in.Name == itemScope {
			add("inputs."+in.Name, CodeStepInvalid, SeverityError, in.Name+" is a name that Trebi uses in a prompt; use another name for this input")
		}
	}
	for _, t := range texts {
		refs, issues := t.refs(s.nested)
		for _, is := range issues {
			add(t.key, is.Code, is.Severity, is.Message)
		}
		for _, ref := range refs {
			if ref.Path != "" || declared[ref.Scope] || promptBuiltins[ref.Scope] || (s.nested || t.key == "label") && ref.Scope == itemScope {
				continue
			}
			if _, ok := inputs.Get(ref.Scope); !ok {
				add(t.key, CodeStepRef, SeverityWarning, fmt.Sprintf("the text uses %s, which no input gives", ref.Scope))
			}
		}
	}
	if s.Type() == StepPrompt && len(s.Retry.OnExit) > 0 {
		add("retry.on_exit", CodeStepInvalid, SeverityError, "on_exit applies only to command steps")
	}
	return out
}

// StepChoice is the harness, model, and effort of a Prompt step: the values
// of the step in the place of the job values, then the order of Choice.
func (j *Job) StepChoice(kit *KitYAML, st Step) HarnessChoice {
	if j == nil {
		return HarnessChoice{}
	}
	s := *j
	s.Runtime = ""
	s.Harness, s.Effort, s.Backup = st.Harness.Name, st.Harness.Effort, st.Harness.Backup
	s.Model = cmp.Or(st.Model, st.Harness.Model)
	return s.Choice(kit)
}
