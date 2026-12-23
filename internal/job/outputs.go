package job

import "strings"

// Get returns the declared output of a name.
func (o Outputs) Get(name string) (Input, bool) {
	for _, in := range o {
		if in.Name == name {
			return in, true
		}
	}
	return Input{}, false
}

// Names lists the declared outputs in file order.
func (o Outputs) Names() []string {
	out := make([]string, len(o))
	for i, in := range o {
		out[i] = in.Name
	}
	return out
}

// Text is one line for each output in file order: its name, its type, what
// the value must fit, and its help. The prompt of a launch shows it.
func (o Outputs) Text() string {
	lines := make([]string, len(o))
	for i, in := range o {
		lines[i] = "- " + in.Name + ": " + strings.Join(append([]string{in.Type}, in.rule()...), ", ")
		if in.Help != "" {
			lines[i] += " — " + in.Help
		}
	}
	return strings.Join(lines, "\n")
}

// StepValues is what one step of a run gave.
type StepValues struct {
	StepID string
	Values map[string]any
}

// FromSteps gives the job outputs from the values of steps in plan order.
// Each output takes the value of the last step that gives a field with the
// same name. The result is not checked.
func (o Outputs) FromSteps(steps []StepValues) map[string]any {
	out := make(map[string]any, len(o))
	for _, in := range o {
		for _, s := range steps {
			if v, ok := s.Values[in.Name]; ok {
				out[in.Name] = v
			}
		}
	}
	return out
}
