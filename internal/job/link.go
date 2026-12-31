package job

import (
	"bytes"
	"fmt"
	"maps"
	"os"
	"slices"
	"strings"

	"gopkg.in/yaml.v3"
)

// UnlinkedFrom is the memory of an unlinked copy: the template, the revision
// that Trebi used last, and when the user unlinked it. An agent also keeps
// its input values.
type UnlinkedFrom struct {
	Ref      string            `yaml:"ref" json:"ref"`
	Revision int               `yaml:"revision" json:"revision"`
	At       string            `yaml:"at,omitempty" json:"at,omitempty"`
	Inputs   map[string]string `yaml:"inputs,omitempty" json:"inputs,omitempty"`
}

// LinkDefaults are the default-tier values of a template. The own value of
// an agent or a job wins.
type LinkDefaults struct {
	Harness     HarnessSpec
	Connectors  []string
	Send        map[string]SendMode
	Skills      []string
	SkillPolicy *SkillPolicyYAML
}

// Link is the link of an agent or a job to a template. Parse fills Ref, Job
// and Inputs. The workspace service fills the rest when it resolves the
// link. Resolved is false while the template is unknown or has an error.
type Link struct {
	Ref    string
	Job    string
	Inputs map[string]string
	// TemplateID, Source, Title and Revision come from the template.
	TemplateID string
	Source     string
	Title      string
	Revision   int
	Defaults   LinkDefaults
	Resolved   bool
	// Missing lists the required inputs that have no saved value.
	Missing []string
	// Issues are the problems of the link.
	Issues IssueList
	// Sources maps a default-tier field (connectors, skills, skill_policy)
	// and steps to "template" when the value came from the template.
	Sources map[string]string
	// IndexHarness is the template harness default for the index row. It is
	// empty when an own or an agent harness applies, and for a step job.
	IndexHarness string
	// ownSteps is true when the file of the job holds steps, outputs or on_fail.
	ownSteps bool
}

// LinkSteps are the steps of a template job with their values filled in.
type LinkSteps struct {
	Steps   Steps
	Outputs Outputs
	OnFail  OnFail
}

// LinkView is the wire form of a link: the template block of a job or agent.
type LinkView struct {
	ID       string            `json:"id,omitempty"`
	Ref      string            `json:"ref"`
	Job      string            `json:"job,omitempty"`
	Source   string            `json:"source,omitempty"`
	Title    string            `json:"title,omitempty"`
	Revision int               `json:"revision,omitempty"`
	Inputs   map[string]string `json:"inputs,omitempty"`
	Missing  []string          `json:"missing_inputs"`
	Issues   IssueList         `json:"issues"`
	Resolved bool              `json:"resolved"`
}

// View is the wire form of the link. A nil link gives nil.
func (l *Link) View() *LinkView {
	if l == nil {
		return nil
	}
	missing := l.Missing
	if missing == nil {
		missing = []string{}
	}
	return &LinkView{ID: l.TemplateID, Ref: l.Ref, Job: l.Job, Source: l.Source, Title: l.Title,
		Revision: l.Revision, Inputs: l.Inputs, Missing: missing, Issues: l.Issues, Resolved: l.Resolved}
}

// agentLinkKeys are the keys of the template map in AGENT.md. The keys
// source and version are for installed templates and are not valid yet.
var agentLinkKeys = []string{"ref", "inputs"} //nolint:gochecknoglobals // static key list

// ComposeNotes joins the rendered template text and the notes of the agent
// or the job. With no notes, it gives the text alone.
func ComposeNotes(text, notes, kind string) string {
	text, notes = strings.TrimSpace(text), strings.TrimSpace(notes)
	if notes == "" {
		return text
	}
	heading := "## Notes for this job"
	if kind == "agent" {
		heading = "## Notes for this agent"
	}
	if text == "" {
		return heading + "\n\n" + notes
	}
	return text + "\n\n" + heading + "\n\n" + notes
}

// ApplyLink merges the template into a linked job: the prompt is the
// template text and the notes, and each default-tier field that the file
// does not set takes the template value. With steps, the job runs them and has
// no prompt. It reads no file.
func (j *Job) ApplyLink(text string, steps *LinkSteps, d LinkDefaults, rev int) {
	if j == nil || j.Link == nil {
		return
	}
	j.Prompt = ComposeNotes(text, j.Notes, j.Kind)
	j.Link.Defaults, j.Link.Revision, j.Link.Resolved = d, rev, true
	if j.Link.Sources == nil {
		j.Link.Sources = map[string]string{}
	}
	if j.Kind == "agent" {
		j.applyKitDefaults(d)
		return
	}
	if steps != nil {
		j.Runtime, j.Prompt = RuntimeSteps, ""
		j.Steps, j.Outputs, j.OnFail = steps.Steps, steps.Outputs, steps.OnFail
		j.Link.Sources["steps"] = ChoiceTemplate
	}
	if len(j.Connectors) == 0 && len(d.Connectors) > 0 {
		j.Connectors = slices.Clone(d.Connectors)
		j.ConnectorSend = maps.Clone(d.Send)
		j.Link.Sources["connectors"] = ChoiceTemplate
	}
	if len(j.Skills) == 0 && len(d.Skills) > 0 {
		j.Skills = slices.Clone(d.Skills)
		j.Link.Sources["skills"] = ChoiceTemplate
	}
}

// applyKitDefaults fills the kit of a linked agent with the template values
// that AGENT.md does not set.
func (j *Job) applyKitDefaults(d LinkDefaults) {
	var kit KitYAML
	if j.Kit != nil {
		kit = *j.Kit
	}
	if len(kit.Connectors) == 0 && len(d.Connectors) > 0 {
		kit.Connectors, kit.Send = slices.Clone(d.Connectors), maps.Clone(d.Send)
		j.Link.Sources["connectors"] = ChoiceTemplate
	}
	if len(kit.Skills) == 0 && len(d.Skills) > 0 {
		kit.Skills = slices.Clone(d.Skills)
		j.Link.Sources["skills"] = ChoiceTemplate
	}
	if kit.SkillPolicy == nil && d.SkillPolicy != nil {
		p := *d.SkillPolicy
		kit.SkillPolicy = &p
		j.Link.Sources["skill_policy"] = ChoiceTemplate
	}
	if len(kit.Connectors)+len(kit.Skills) > 0 || kit.SkillPolicy != nil || j.Kit != nil {
		j.Kit = &kit
	}
}

// JobLinkDefaults reads the default-tier values of a template job. The
// connectors and skills values are the raw YAML values of the template file.
func JobLinkDefaults(h HarnessSpec, connectors, skills any) (LinkDefaults, error) {
	names, send, err := connectorEntries("connectors", connectors)
	if err != nil {
		return LinkDefaults{}, err
	}
	return LinkDefaults{Harness: h, Connectors: names, Send: send, Skills: stringList(skills)}, nil
}

// KitLinkDefaults reads the default-tier values of a template: its harness
// and its kit.
func KitLinkDefaults(h HarnessSpec, kit *KitYAML) LinkDefaults {
	d := LinkDefaults{Harness: h}
	if kit != nil {
		d.Connectors, d.Send, d.Skills, d.SkillPolicy = kit.Connectors, kit.Send, kit.Skills, kit.SkillPolicy
	}
	return d
}

// EditFile rewrites the top-level keys and the body of a definition file. A
// nil value removes a key. A nil body keeps the body. The other bytes stay.
// A value is a scalar, a list, a map or a struct that yaml can write.
func EditFile(path string, keys map[string]any, body *string) error {
	data, err := os.ReadFile(path)
	if err != nil {
		return err
	}
	start, end, err := locateFrontmatter(data)
	if err != nil {
		return fmt.Errorf("%s: %w", path, err)
	}
	var lines []string
	if fm := strings.TrimRight(string(data[start:end]), "\n"); fm != "" {
		lines = strings.Split(fm, "\n")
	}
	for _, k := range slices.Sorted(maps.Keys(keys)) {
		text := ""
		if v := keys[k]; v != nil {
			if text, err = keyText(v); err != nil {
				return fmt.Errorf("%s: %w", k, err)
			}
		}
		lines = setTopLevelInBlock(lines, k, text)
	}
	out := append([]byte{}, data[:start]...)
	if len(lines) > 0 {
		out = append(out, strings.Join(lines, "\n")+"\n"...)
	}
	if body == nil {
		return WriteAtomic(path, append(out, data[end:]...))
	}
	closing := data[end:]
	if i := bytes.IndexByte(closing, '\n'); i >= 0 {
		closing = closing[:i+1]
	} else {
		closing = append(closing, '\n')
	}
	out = append(out, closing...)
	if text := strings.TrimSpace(*body); text != "" {
		out = append(out, "\n"+text+"\n"...)
	}
	return WriteAtomic(path, out)
}

func parseAgentLink(n *yaml.Node) (*Link, error) {
	if n.Kind != yaml.MappingNode {
		return nil, fmt.Errorf("template: an agent takes a {ref, inputs} map")
	}
	for i := 0; i+1 < len(n.Content); i += 2 {
		switch k := n.Content[i].Value; k {
		case "ref", "inputs":
		case "source", "version":
			return nil, fmt.Errorf("template.%s: this key is reserved and not valid yet", k)
		default:
			return nil, fmt.Errorf("template.%s: unknown key; the keys are %s", k, strings.Join(agentLinkKeys, ", "))
		}
	}
	var v struct {
		Ref    string            `yaml:"ref"`
		Inputs map[string]string `yaml:"inputs"`
	}
	if err := n.Decode(&v); err != nil {
		return nil, fmt.Errorf("template: %w", err)
	}
	if strings.TrimSpace(v.Ref) == "" {
		return nil, fmt.Errorf("template.ref: the template name is required")
	}
	return &Link{Ref: strings.TrimSpace(v.Ref), Inputs: v.Inputs}, nil
}

// parseLink reads the template key. An agent holds a {ref, inputs} map and a
// job holds a <ref>/<job> string. Any other shape is an error.
func parseLink(path string, fm *Frontmatter) (*Link, error) {
	n := &fm.Template
	if n.IsZero() {
		if fm.UnlinkedFrom != nil && fm.UnlinkedFrom.Ref == "" {
			return nil, fmt.Errorf("unlinked_from: ref is required")
		}
		return nil, nil
	}
	if fm.UnlinkedFrom != nil {
		return nil, fmt.Errorf("template and unlinked_from: set only one of them")
	}
	if kindFromPath(path) == "agent" {
		return parseAgentLink(n)
	}
	if n.Kind != yaml.ScalarNode {
		return nil, fmt.Errorf("template: a job takes a <template>/<job> string")
	}
	ref, name, ok := strings.Cut(strings.TrimSpace(n.Value), "/")
	if !ok || ref == "" || name == "" || strings.Contains(name, "/") {
		return nil, fmt.Errorf("template: %q must look like <template>/<job>", n.Value)
	}
	return &Link{Ref: ref, Job: name}, nil
}

// keyText is the YAML text of a value after its key. A block starts with a
// line break and sits under the key. A list or a map of one line is a block too.
func keyText(v any) (string, error) {
	var node yaml.Node
	if err := node.Encode(v); err != nil {
		return "", err
	}
	raw, err := yaml.Marshal(&node)
	if err != nil {
		return "", err
	}
	text := strings.TrimRight(string(raw), "\n")
	if node.Kind == yaml.ScalarNode && !strings.Contains(text, "\n") {
		return text, nil
	}
	return blockText([]byte(text)), nil
}
