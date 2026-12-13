package templates

import (
	"regexp"
	"slices"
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
