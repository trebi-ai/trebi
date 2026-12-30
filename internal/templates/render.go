package templates

import (
	"regexp"
	"slices"

	"github.com/trebi-ai/trebi/internal/job"
)

// RenderVars are the values of the template placeholders.
type RenderVars struct {
	Inputs           map[string]string
	AgentTitle       string
	AgentDescription string
	// Declared holds the input keys that the template declares.
	Declared map[string]bool
}

var placeholderRe = regexp.MustCompile(`\{\{(input\.([A-Za-z0-9_]+)|agent_title|agent_description)\}\}`)

// RenderText fills the placeholders of template text in one pass. A value
// goes in as plain text and Trebi does not expand a placeholder inside it.
// It returns the input keys that the text uses and the template does not
// declare. It never reads frontmatter: pass the body only.
func RenderText(text string, in RenderVars) (string, []string) {
	var undeclared []string
	out := placeholderRe.ReplaceAllStringFunc(text, func(m string) string {
		sub := placeholderRe.FindStringSubmatch(m)
		switch sub[1] {
		case "agent_title":
			if in.AgentTitle == "" {
				return "Agent"
			}
			return in.AgentTitle
		case "agent_description":
			return in.AgentDescription
		}
		key := sub[2]
		if !in.Declared[key] && !slices.Contains(undeclared, key) {
			undeclared = append(undeclared, key)
		}
		return in.Inputs[key]
	})
	slices.Sort(undeclared)
	return out, undeclared
}

// RenderSteps fills the placeholders in the texts of the steps that a person
// or an agent reads. The loader refuses a placeholder in the other texts, so
// a value never becomes a part of a command. It returns the input keys as
// RenderText does.
func RenderSteps(steps job.Steps, in RenderVars) (job.Steps, []string) {
	var undeclared []string
	out := steps.MapText(func(_, text string, raw bool) string {
		if raw {
			return text
		}
		text, keys := RenderText(text, in)
		undeclared = append(undeclared, keys...)
		return text
	})
	slices.Sort(undeclared)
	return out, slices.Compact(undeclared)
}
