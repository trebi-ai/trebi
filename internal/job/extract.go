package job

import (
	"cmp"
	"errors"
	"fmt"
	"path"
	"path/filepath"
	"slices"
	"strconv"
	"strings"

	"gopkg.in/yaml.v3"
)

// ExtractOpts is one move of a Prompt step into a new job. Name is the short
// name of the new job. PromptFileText is the content of the prompt_file of
// the step, when it has one. SourceDirRel is the folder of the source job
// relative to the folder of the new job. SourceText is the content of the
// source JOB.md: the new job copies the keys that the parsed job holds in
// another form. AgentWorkingDir is the working_dir of the owner agent; empty
// when the agent sets none.
type ExtractOpts struct {
	StepID          string
	Name            string
	PromptFileText  string
	SourceDirRel    string
	SourceText      string
	AgentWorkingDir string
}

// Extraction is what ExtractStep makes. JobMarkdown is the new JOB.md. Set is
// the edit that turns the Prompt step into a Job step. Inputs is the inputs
// block of the new job, StepInputs the inputs of the Job step, and Outputs
// the outputs of the step. Warnings is text for the person.
type Extraction struct {
	JobMarkdown string
	Set         map[string]any
	Inputs      Inputs
	StepInputs  StepInputs
	Outputs     Outputs
	Warnings    []string
}

var (
	// ErrNotPromptStep says that only a Prompt step can become a job.
	ErrNotPromptStep = errors.New("only a Prompt step can become a job")
	// ErrBadJobName says that the name of the new job is empty, has a slash,
	// or starts with a dot.
	ErrBadJobName = errors.New("the name is empty, has a slash, or starts with a dot")
)

// ExtractError refuses a prompt that a called job cannot run as it is. Refs
// lists each value of the prompt that the step must give as an input.
type ExtractError struct {
	Refs    []string
	Message string
}

func (e *ExtractError) Error() string { return e.Message }

// ExtractStep moves the Prompt step o.StepID of j into a new job. It reads
// no file and writes no file: the caller gives the content of the files. The
// new job gets the prompt and the outputs of the step. Each value that the
// prompt read becomes an input of the new job, and the step becomes a Job
// step that passes them.
func (j *Job) ExtractStep(o ExtractOpts) (*Extraction, error) {
	st, loop, ok := j.Steps.Find(o.StepID)
	if !ok {
		return nil, ErrUnknownStep
	}
	if st.Type() != StepPrompt {
		return nil, ErrNotPromptStep
	}
	if o.Name == "" || strings.ContainsAny(o.Name, `/\`) || strings.HasPrefix(o.Name, ".") {
		return nil, ErrBadJobName
	}
	copied, err := settingsOf(o.SourceText)
	if err != nil {
		return nil, err
	}
	e := &extract{j: j, newName: o.Name, nested: loop.Type() == StepEach, stepIn: slices.Clone(st.Inputs),
		taken: map[string]bool{"job_dir": true, "workspace_dir": true}, stepNames: map[string]bool{}, byRef: map[string]string{}}
	for _, in := range st.Inputs {
		e.taken[in.Name], e.stepNames[in.Name] = true, true
		if in.Ref != "" {
			e.byRef[in.Ref] = in.Name
		}
		field := j.stepInput(in)
		if field.Type == InputList {
			return nil, listRefused(in.Ref)
		}
		e.inputs = append(e.inputs, field)
	}
	prompt, err := e.rewrite(cmp.Or(o.PromptFileText, st.Prompt))
	if err != nil {
		return nil, err
	}
	md, err := Spec{
		Prompt: prompt, Harness: st.Harness.Name, Model: cmp.Or(st.Model, st.Harness.Model),
		Effort: st.Harness.Effort, Backup: st.Harness.Backup,
		Description: "Made from step " + st.ID + " of " + j.Name + ".",
		Session:     SessionYAML{MaxDuration: st.Timeout}, Inputs: e.inputs, Outputs: st.Outputs,
		WorkingDir: j.extractedWorkingDir(o), EnvFile: j.EnvFile, Env: j.Env,
		Skills: copied.Skills, Connectors: copied.Connectors, Memory: copied.Memory, State: copied.State,
	}.Render()
	if err != nil {
		return nil, err
	}
	if _, err := ParseBytes(filepath.Join(o.Name, "JOB.md"), []byte(md)); err != nil {
		return nil, fmt.Errorf("the new job does not parse: %w", err)
	}
	set := map[string]any{"job": o.Name, "prompt": nil, "prompt_file": nil, "outputs": nil, "harness": nil, "model": nil}
	if len(e.stepIn) > 0 {
		set["inputs"] = e.stepIn
	}
	return &Extraction{JobMarkdown: md, Set: set, Inputs: e.inputs, StepInputs: e.stepIn, Outputs: st.Outputs, Warnings: e.warnings}, nil
}

// extractSettings holds the keys of a source JOB.md that the parsed job holds
// in another form. The new job gets them as the file has them.
type extractSettings struct{ Skills, Connectors, Memory, State any }

// settingsOf reads the settings of the front matter of a JOB.md text.
func settingsOf(text string) (extractSettings, error) {
	var s extractSettings
	start, end, err := locateFrontmatter([]byte(text))
	if err != nil {
		return s, err
	}
	return s, yaml.Unmarshal([]byte(text[start:end]), &s)
}

// extractedWorkingDir is the working_dir of the new job, so that its prompt
// reads the files of the source job. A relative folder of the source starts
// at the folder of the new job. With no folder on the source, and none on
// the agent, the new job runs in the folder of the source.
func (j *Job) extractedWorkingDir(o ExtractOpts) string {
	switch {
	case j.WorkingDir != "":
		wd := filepath.ToSlash(j.WorkingDir)
		if strings.HasPrefix(wd, "~") || filepath.IsAbs(wd) {
			return wd
		}
		return path.Clean(o.SourceDirRel + "/" + wd)
	case o.AgentWorkingDir == "":
		return o.SourceDirRel
	}
	return ""
}

// extract is the state of one extraction: the inputs of the new job, the
// names that they and the built-ins take, the value that each one reads, and
// the inputs of the Job step.
type extract struct {
	j         *Job
	newName   string
	nested    bool // the step runs for each item of a loop
	inputs    Inputs
	stepIn    StepInputs
	taken     map[string]bool
	stepNames map[string]bool
	byRef     map[string]string
	warnings  []string
}

// rewrite replaces each {{ }} part of the prompt with the input of the new
// job that takes its value.
func (e *extract) rewrite(text string) (string, error) {
	refs, issues := PromptRefs(text)
	for _, is := range issues {
		if is.Code != CodeStepRef {
			return "", &ExtractError{Message: is.Message}
		}
	}
	var refused []string
	for _, ref := range refs {
		if ref.Path != "" && !(stepInputRefRe.MatchString(ref.Scope+"."+ref.Path) && (e.nested || ref.Scope != itemScope)) {
			refused = append(refused, ref.Scope+"."+ref.Path)
		}
	}
	if len(refused) > 0 {
		return "", &ExtractError{Refs: refused, Message: "The prompt uses " + refused[0] + ", which a called job cannot get. Give it to the step as an input first."}
	}
	var b strings.Builder
	last := 0
	for _, ref := range refs {
		name, err := e.name(ref)
		if err != nil {
			return "", err
		}
		b.WriteString(text[last:ref.Start])
		b.WriteString("{{" + name + "}}")
		last = ref.End
	}
	b.WriteString(text[last:])
	return b.String(), nil
}

// name is the input of the new job that takes the value of one {{ }} part of
// the prompt. A built-in keeps its name.
func (e *extract) name(ref CommandRef) (string, error) {
	if ref.Path == "" {
		return e.bare(ref.Scope)
	}
	key := ref.Scope + "." + ref.Path
	switch ref.Scope {
	case itemScope:
		base := ref.Path
		if e.taken[base] {
			base = "item_" + base
		}
		return e.input(base, Input{Type: InputString, Required: true}, key), nil
	case "steps":
		id, field, _ := strings.Cut(ref.Path, ".")
		typ := e.j.outputType(id, field)
		if typ == InputList {
			return "", listRefused(key)
		}
		base := strings.ReplaceAll(field, ".", "_")
		if e.taken[base] {
			base = id + "_" + base
		}
		return e.input(base, Input{Type: typ, Required: true}, key), nil
	case "inputs":
		return e.jobInput(ref.Path), nil
	}
	return e.input("run_"+ref.Path, Input{Type: InputString, Required: true}, key), nil
}

// bare is the input of the new job that takes the value of a name with no
// scope in the prompt. A name is an input of the step, a built-in, or an
// input of the job.
func (e *extract) bare(name string) (string, error) {
	switch {
	case promptBuiltins[name]:
		if name == "job_dir" {
			e.warnings = append(e.warnings, "The prompt uses job_dir. It now points to the folder of "+e.newName+".")
		}
		return name, nil
	case e.nested && name == itemScope:
		// The step gives the whole item as a text.
		return e.input(name, Input{Type: InputString, Required: true}, "{{ item }}"), nil
	case e.stepNames[name]:
		return name, nil
	}
	if _, ok := e.j.Inputs.Get(name); ok {
		return e.jobInput(name), nil
	}
	return "", &ExtractError{Refs: []string{name}, Message: "The prompt uses " + name + ", which no value gives. Give it to the step as an input first."}
}

// jobInput is the input of the new job that takes the job input name.
func (e *extract) jobInput(name string) string {
	base := name
	if e.taken[base] {
		base = "inputs_" + name
	}
	return e.input(base, e.j.inputContract(name), "inputs."+name)
}

// input makes an input of the new job for the value ref, with the input of
// the Job step that passes it. An input that reads ref is there already:
// input gives its name.
func (e *extract) input(base string, in Input, ref string) string {
	if name, ok := e.byRef[ref]; ok {
		return name
	}
	name := e.free(base)
	in.Name, in.Declared, in.faults = name, true, nil
	e.taken[name], e.byRef[ref] = true, name
	given := StepInput{Name: name, Value: ref} // the text {{ item }}
	if readsAsRef(ref) {
		given = StepInput{Name: name, Ref: ref}
	}
	e.inputs, e.stepIn = append(e.inputs, in), append(e.stepIn, given)
	return name
}

// free gives base, or base_2, base_3, and so on when an input has the name.
func (e *extract) free(base string) string {
	for n := 2; e.taken[base]; n++ {
		if next := base + "_" + strconv.Itoa(n); !e.taken[next] {
			return next
		}
	}
	return base
}

// stepInput is the input of the new job that takes one input of the step.
// It is required. The job input that it reads gives it the full contract.
func (j *Job) stepInput(in StepInput) Input {
	out := Input{Name: in.Name, Type: InputString, Required: true, Declared: true}
	scope, path, _ := strings.Cut(in.Ref, ".")
	switch scope {
	case "steps":
		id, field, _ := strings.Cut(path, ".")
		out.Type = j.outputType(id, field)
	case "inputs":
		if src, ok := j.Inputs.Get(path); ok {
			src.Declared, src.faults = true, nil
			return src
		}
		out.Required = false
	case "":
		out.Type = literalType(in.Value)
	}
	return out
}

// listRefused refuses a step that reads the whole list ref.
func listRefused(ref string) error {
	return &ExtractError{Refs: []string{ref}, Message: "The step reads " + ref + ", which is a list. A job input cannot be a list."}
}

// outputType is the type of the output field of the step id. The count of a
// list is an integer. A step that is not there, or a field that it does not
// declare, gives string.
func (j *Job) outputType(id, field string) string {
	if strings.HasSuffix(field, "."+listCount) {
		return InputInteger
	}
	if st, _, ok := j.Steps.Find(id); ok {
		if f, ok := st.Gives().Get(field); ok {
			return f.Type
		}
	}
	return InputString
}

// inputContract is the contract of the job input name, or a string input
// that no value must give when the job does not declare it.
func (j *Job) inputContract(name string) Input {
	if in, ok := j.Inputs.Get(name); ok {
		in.Declared, in.faults = true, nil
		return in
	}
	return Input{Type: InputString}
}

// literalType is the type of the YAML value of a literal input.
func literalType(v any) string {
	switch v.(type) {
	case int, int64, uint64:
		return InputInteger
	case float32, float64:
		return InputNumber
	case bool:
		return InputBoolean
	}
	return InputString
}
