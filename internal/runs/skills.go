package runs

import (
	"context"
	"strings"

	agentwire "github.com/trebi-ai/agent-wire"
	"github.com/trebi-ai/trebi/internal/skills"
)

// SkillResolver returns the effective skills of one run, narrow first.
type SkillResolver interface {
	Resolve(ctx context.Context, rs skills.RunScope) ([]skills.Resolved, error)
}

// WithSkills wires the skill resolver. Nil keeps global skills only.
func (s *Service) WithSkills(r SkillResolver) *Service {
	s.skills = r
	return s
}

// resolveSkills sets the effective skill set of a launch: the skills of the
// job, its agent, its workspace, and the global skills.
func (s *Service) resolveSkills(ctx context.Context, opts *LaunchOpts) {
	if s.skills == nil || opts.WorkspaceID == "" {
		return
	}
	rs := skills.RunScope{WorkspaceID: opts.WorkspaceID}
	if opts.Template != nil {
		rs.TemplateID = opts.Template.ID
	}
	switch opts.Kind {
	case KindAgent:
		rs.AgentID = opts.JobID
	case KindJob, "":
		rs.JobID = opts.JobID
	}
	list, err := s.skills.Resolve(ctx, rs)
	if err != nil {
		s.log.Warn("resolve skills", "job_id", opts.JobID, "err", err)
		return
	}
	opts.Skills = list
}

// usedSkills are the used skills of every scope.
func usedSkills(list []skills.Resolved) []skills.Resolved {
	var out []skills.Resolved
	for _, r := range list {
		if r.Used {
			out = append(out, r)
		}
	}
	return out
}

// wireSkills are the used skills as agent-wire session skills.
func wireSkills(list []skills.Resolved) []agentwire.Skill {
	var out []agentwire.Skill
	for _, r := range usedSkills(list) {
		out = append(out, agentwire.Skill{Name: r.Name, Dir: r.Path})
	}
	return out
}

func requestSkills(opts LaunchOpts) []agentwire.Skill {
	return mergeSkills(actionSkills(opts.Actions), wireSkills(opts.Skills), viewSkills(opts.Tools))
}

// viewSkills are the skills of the agent tool set as session skills.
func viewSkills(v ToolView) []agentwire.Skill {
	var out []agentwire.Skill
	for _, s := range v.Skills {
		if s.Name != "" && s.Dir != "" {
			out = append(out, agentwire.Skill{Name: s.Name, Dir: s.Dir})
		}
	}
	return out
}

// scopedSkillHint names the used skills in the prompt. A pane run has no
// other way to get them, and the note tells a session that loaded a skill of
// the same name elsewhere which copy wins.
func scopedSkillHint(list []skills.Resolved) string {
	used := usedSkills(list)
	if len(used) == 0 {
		return ""
	}
	lines := []string{"Skills for this run. Read SKILL.md in the folder before you use one. When a skill of the same name is also installed elsewhere, use the copy here:"}
	for _, r := range used {
		line := "- " + r.Name + " (" + string(r.Scope) + " skill, " + r.Path + ")"
		if r.Description != "" {
			line += ": " + r.Description
		}
		lines = append(lines, line)
	}
	return strings.Join(lines, "\n")
}

// mergeSkills keeps the first skill of each name in the given source order.
func mergeSkills(groups ...[]agentwire.Skill) []agentwire.Skill {
	seen := map[string]bool{}
	var out []agentwire.Skill
	for _, group := range groups {
		for _, s := range group {
			if seen[s.Name] {
				continue
			}
			seen[s.Name] = true
			out = append(out, s)
		}
	}
	return out
}

// viewSkillHint names the set skills that a run may use. A Trebi skill of
// the same name wins and is not repeated.
func viewSkillHint(v ToolView, trebi []skills.Resolved, actions []ConnectorAction) string {
	taken := usedSkillNames(trebi)
	if taken == nil {
		taken = map[string]bool{}
	}
	for _, a := range actions {
		if a.Skill != "" {
			taken[strings.ToLower(a.Skill)] = true
		}
	}
	var lines []string
	for _, s := range v.Skills {
		if s.Name == "" || s.Dir == "" || taken[strings.ToLower(s.Name)] {
			continue
		}
		lines = append(lines, "- "+s.Name+" ("+s.Dir+")")
	}
	if len(lines) == 0 {
		return ""
	}
	return "Skills of the agent tool set. Read SKILL.md in the folder before you use one:\n" + strings.Join(lines, "\n")
}

// recordViewSkills writes the clash note of a launch when a set skill has
// the name of a Trebi skill.
func (s *Service) recordViewSkills(ctx context.Context, runID string, v ToolView, trebi []skills.Resolved) {
	taken := usedSkillNames(trebi)
	if len(taken) == 0 || len(v.Skills) == 0 {
		return
	}
	var clash []string
	for _, skill := range v.Skills {
		if taken[strings.ToLower(skill.Name)] {
			clash = append(clash, skill.Name)
		}
	}
	if len(clash) == 0 {
		return
	}
	s.AddEvent(ctx, runID, "skills", "runner", map[string]any{
		"clash": clash, "note": "The AGENT.md skills win over the tool set skills of the same name.",
	})
}

// usedSkillNames are the names of the effective skill set, or nil when the
// set is unknown.
func usedSkillNames(list []skills.Resolved) map[string]bool {
	if list == nil {
		return nil
	}
	out := map[string]bool{}
	for _, r := range list {
		if r.Used {
			out[strings.ToLower(r.Name)] = true
		}
	}
	return out
}

// WithTemplates wires the template resolver. Nil turns the launch check off.
func (s *Service) WithTemplates(r TemplateResolver) *Service {
	s.templates = r
	return s
}

// resolveTemplate keeps the template use of a linked job or agent on the
// launch. A *TemplateError means that the launch must stop.
func (s *Service) resolveTemplate(ctx context.Context, opts *LaunchOpts) error {
	if s.templates == nil || opts.JobID == "" || opts.DryRun {
		return nil
	}
	use, err := s.templates.TemplateFor(ctx, opts.JobID)
	if err != nil {
		return err
	}
	opts.Template = use
	return nil
}

// recordTemplate keeps the template use on the run as an event.
func (s *Service) recordTemplate(ctx context.Context, runID string, use *TemplateUse) {
	if use == nil {
		return
	}
	s.AddEvent(ctx, runID, "template", "runner", map[string]any{
		"id": use.ID, "ref": use.Ref, "source": use.Source, "title": use.Title, "revision": use.Revision,
	})
}

// recordSkills keeps the refs of the effective skill set on the run.
func (s *Service) recordSkills(ctx context.Context, runID string, list []skills.Resolved) {
	var refs []string
	for _, r := range list {
		if r.Used {
			refs = append(refs, r.Ref)
		}
	}
	if len(refs) == 0 {
		return
	}
	s.AddEvent(ctx, runID, "skills", "runner", map[string]any{"refs": refs})
}
