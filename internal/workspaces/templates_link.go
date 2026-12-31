package workspaces

import (
	"bytes"
	"cmp"
	"context"
	"database/sql"
	"errors"
	"fmt"
	"io/fs"
	"maps"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strings"
	"time"

	"github.com/trebi-ai/trebi/internal/contacts"
	"github.com/trebi-ai/trebi/internal/job"
	"github.com/trebi-ai/trebi/internal/memory"
	"github.com/trebi-ai/trebi/internal/store"
	"github.com/trebi-ai/trebi/internal/templates"
	"gopkg.in/yaml.v3"
)

// Errors of the link verbs. A caller maps them to a status code.
var (
	ErrTemplateUnknown    = errors.New("template does not exist")
	ErrTemplateJobUnknown = errors.New("template has no such job")
	ErrMismatch           = errors.New("job and agent link to different templates")
	ErrInputMissing       = errors.New("template input has no value")
	ErrInputUndeclared    = errors.New("template does not declare the input")
	ErrAlreadyLinked      = errors.New("already linked to a template")
	ErrNotLinked          = errors.New("not linked to a template")
	ErrNotUnlinked        = errors.New("not an unlinked copy of a template")
	ErrNameReserved       = errors.New("agent name is reserved")
	ErrBadName            = errors.New("bad agent name")
)

// InputsError is ErrInputMissing or ErrInputUndeclared with the input keys.
type InputsError struct {
	Err  error
	Keys []string
}

func (e *InputsError) Error() string { return e.Err.Error() + ": " + strings.Join(e.Keys, ", ") }

func (e *InputsError) Unwrap() error { return e.Err }

// Reasons of the bus events template.linked and template.unlinked.
const (
	LinkReasonUser            = "user"
	LinkReasonJobDeleted      = "template_job_deleted"
	LinkReasonTemplateDeleted = "template_deleted"
	LinkReasonAgentUnlinked   = "agent_unlinked"
	// LinkReasonJobAdded is the reason of a job that Trebi offers after the
	// template got a new job.
	LinkReasonJobAdded = "template_job_added"
)

// LinkOpts is the request of LinkAgent. A new agent takes Title, Description,
// Contacts and ContactsOther. An agent that exists keeps its own values.
type LinkOpts struct {
	WorkspaceID, Agent, Ref string
	Inputs                  map[string]string
	Title, Description      string
	Contacts                []string
	ContactsOther           string
	// MoveToNotes keeps the old text of an existing agent as its notes.
	MoveToNotes bool
}

// LinkResult is the outcome of LinkAgent. Conflicts names the template jobs
// whose folder existed already: Trebi left them as they were.
type LinkResult struct {
	Created   bool     `json:"created"`
	Agent     JobRow   `json:"agent"`
	Jobs      []JobRow `json:"jobs"`
	Conflicts []string `json:"conflicts"`
}

// RelinkOpts is the request of RelinkJob and RelinkAgent. Ref replaces the
// remembered template (<template>/<job> for a job, <template> for an agent).
// Jobs makes RelinkAgent relink the unlinked jobs of the agent too.
type RelinkOpts struct {
	MoveToNotes bool
	Ref         string
	Jobs        bool
}

// UnlinkResult is the outcome of UnlinkAgent.
type UnlinkResult struct {
	Unlinked *job.UnlinkedFrom `json:"unlinked_from"`
	// Jobs are the index names of the jobs that Trebi unlinked with the agent.
	Jobs []string `json:"jobs"`
	// Skills are the template skills that Trebi copied to the agent.
	Skills []string `json:"skills"`
}

// JobCompare sets the current template job against a linked or an unlinked
// job. For a linked job Revision is the current revision.
type JobCompare struct {
	Linked            bool              `json:"linked"`
	Ref               string            `json:"ref"`
	Job               string            `json:"job"`
	Revision          int               `json:"revision"`
	CurrentRevision   int               `json:"current_revision"`
	ChangedSince      int               `json:"changed_since"`
	TemplatePrompt    string            `json:"template_prompt"`
	OwnPrompt         string            `json:"own_prompt"`
	Notes             string            `json:"notes"`
	SuggestedTriggers []job.TriggerYAML `json:"suggested_triggers"`
	TriggersDiffer    bool              `json:"triggers_differ"`
	// TemplateSteps and OwnSteps are empty for a job with a prompt.
	TemplateSteps []templates.StepView `json:"template_steps"`
	OwnSteps      []templates.StepView `json:"own_steps"`
}

// Users are the agents and jobs that use a template.
type Users struct {
	Agents       []JobRow `json:"agents"`
	Jobs         []JobRow `json:"jobs"`
	UnlinkedJobs []JobRow `json:"unlinked_jobs"`
}

// agentLink is the template map of an AGENT.md.
type agentLink struct {
	Ref    string            `yaml:"ref"`
	Inputs map[string]string `yaml:"inputs,omitempty"`
}

var agentNameRE = regexp.MustCompile(`^[a-z0-9][a-z0-9-]*$`)

// templateObserver tells the workspace service about a change of a template
// before the templates service stores it.
type templateObserver struct{ s *Service }

// Replacing unlinks each job that the template drops, from the stored read.
func (o templateObserver) Replacing(ctx context.Context, old, next *templates.Template) {
	o.s.unlinkRemovedJobs(ctx, old, next)
}

// Gone unlinks the agents of a template whose folder is gone.
func (o templateObserver) Gone(ctx context.Context, old *templates.Template) {
	if err := o.s.unlinkUsers(ctx, old); err != nil {
		o.s.log.Warn("template.gone", "template", old.Name, "err", err)
	}
}

// LinkAgent links an agent to a template. A new agent gets the template
// title of each job, the suggested schedules and the first memory. The jobs
// are turned off. An agent that exists keeps its values and gets the link.
func (s *Service) LinkAgent(ctx context.Context, o LinkOpts) (*LinkResult, error) {
	ws, err := s.Get(ctx, o.WorkspaceID)
	if err != nil {
		return nil, err
	}
	if err := checkAgentName(o.Agent); err != nil {
		return nil, err
	}
	t, err := s.linkTemplate(ctx, ws.ID, o.Ref)
	if err != nil {
		return nil, err
	}
	if err := checkInputs(t, o.Inputs, true); err != nil {
		return nil, err
	}
	dir := filepath.Join(ws.Path, job.AgentsDir, o.Agent)
	file := filepath.Join(dir, "AGENT.md")
	res := &LinkResult{Conflicts: []string{}, Jobs: []JobRow{}}
	_, statErr := os.Stat(file)
	switch {
	case errors.Is(statErr, fs.ErrNotExist):
		res.Created = true
		err = s.createLinkedAgent(ws, o, t, dir)
	case statErr == nil:
		err = linkExistingAgent(file, o, t)
	default:
		err = statErr
	}
	if err != nil {
		return nil, err
	}
	if err := s.RebuildIndex(ctx, ws); err != nil {
		return nil, err
	}
	agent, err := s.JobByName(ctx, ws.ID, o.Agent)
	if err != nil {
		return nil, err
	}
	res.Agent = *agent
	s.emitLink(ctx, "template.linked", "agent", ws.ID, agent.ID, agent.Name, t.Name, t.Revision, LinkReasonUser, t.Title)
	created, conflicts := s.offerJobs(ctx, ws, *agent, t, LinkReasonUser)
	res.Conflicts = append(res.Conflicts, conflicts...)
	if len(created) > 0 {
		if err := s.RebuildIndex(ctx, ws); err != nil {
			return nil, err
		}
	}
	for _, name := range created {
		if row, err := s.JobByName(ctx, ws.ID, o.Agent+"/"+name); err == nil {
			res.Jobs = append(res.Jobs, *row)
		}
	}
	s.putLayouts(ctx, ws, *agent, t)
	return res, nil
}

// putLayouts saves the report layout of each linked job of agent whose
// template job has a report. A failure only logs: the link is done, and the
// next change of the template tries again.
func (s *Service) putLayouts(ctx context.Context, ws *Workspace, agent JobRow, t *templates.Template) {
	for _, tj := range t.Jobs {
		if tj.Report == "" {
			continue
		}
		row, err := s.JobByName(ctx, ws.ID, agent.Name+"/"+tj.Name)
		if err != nil || row.TemplateRef != t.Name+"/"+tj.Name {
			continue
		}
		if err := s.putLayout(ctx, ws.ID, agent.ID, row.Name, t, tj); err != nil {
			s.log.Warn("template.layout", "job", row.Name, "template", t.Name, "err", err)
		}
	}
}

// putLayout saves the report layout of template job tj into the report of the
// linked job jobName. It does nothing without a layout store or a folder.
func (s *Service) putLayout(ctx context.Context, wsID, agentID, jobName string, t *templates.Template, tj templates.Job) error {
	if s.layouts == nil || tj.Report == "" || t.Dir == "" {
		return nil
	}
	dir := filepath.Join(t.Dir, "jobs", tj.Name, filepath.FromSlash(tj.Report))
	if _, err := os.Stat(dir); err != nil {
		return nil //nolint:nilerr // the loader warns about a missing report folder
	}
	return s.layouts.PutLayout(ctx, wsID, job.ReportArtifactName(jobName), agentID, os.DirFS(dir))
}

func checkAgentName(name string) error {
	switch {
	case name == job.ReservedAgentNobody || name == job.AssistantName:
		return fmt.Errorf("%w: %q", ErrNameReserved, name)
	case !agentNameRE.MatchString(name) || job.LooksLikeID(name):
		return fmt.Errorf("%w: %q must match %s", ErrBadName, name, agentNameRE)
	}
	return nil
}

// linkTemplate resolves a template name for a workspace.
func (s *Service) linkTemplate(ctx context.Context, workspaceID, ref string) (*templates.Template, error) {
	ref = strings.TrimSpace(ref)
	if templates.ValidName(ref) != nil {
		return nil, fmt.Errorf("%w: %q", ErrTemplateUnknown, ref)
	}
	t, err := s.templates.Resolve(ctx, workspaceID, ref)
	if errors.Is(err, templates.ErrNotFound) {
		return nil, fmt.Errorf("%w: %q", ErrTemplateUnknown, ref)
	}
	return t, err
}

// checkInputs refuses a value for an input that the template does not
// declare. With requireAll it also refuses a required input with no value.
func checkInputs(t *templates.Template, in map[string]string, requireAll bool) error {
	declared := map[string]bool{}
	var missing []string
	for _, d := range t.Inputs {
		declared[d.Key] = true
		if requireAll && d.Required && strings.TrimSpace(in[d.Key]) == "" {
			missing = append(missing, d.Key)
		}
	}
	var undeclared []string
	for k := range in {
		if !declared[k] {
			undeclared = append(undeclared, k)
		}
	}
	slices.Sort(undeclared)
	switch {
	case len(undeclared) > 0:
		return &InputsError{Err: ErrInputUndeclared, Keys: undeclared}
	case len(missing) > 0:
		return &InputsError{Err: ErrInputMissing, Keys: missing}
	}
	return nil
}

// definitionFile composes a new AGENT.md or JOB.md with the YAML writer.
func definitionFile(fm job.Frontmatter, body string) ([]byte, error) {
	block, err := yaml.Marshal(fm)
	if err != nil {
		return nil, err
	}
	out := "---\n" + string(block) + "---\n"
	if body = strings.TrimSpace(body); body != "" {
		out += "\n" + body + "\n"
	}
	return []byte(out), nil
}

func (s *Service) createLinkedAgent(ws *Workspace, o LinkOpts, t *templates.Template, dir string) error {
	desc := cmp.Or(strings.TrimSpace(o.Description), t.AgentDescription)
	if err := job.CheckAgentDescription(desc); err != nil {
		return err
	}
	list, err := contacts.Parse(o.Contacts)
	if err != nil {
		return err
	}
	other, err := contacts.ParseOther(o.ContactsOther)
	if err != nil {
		return err
	}
	var link yaml.Node
	if err := link.Encode(agentLink{Ref: t.Name, Inputs: o.Inputs}); err != nil {
		return err
	}
	fm := job.Frontmatter{
		ID: job.NewID("agent"), Title: cmp.Or(strings.TrimSpace(o.Title), o.Agent), Description: desc,
		Memory: t.Memory, Contacts: list.Strings(), Template: link,
	}
	if other == contacts.OtherBlock {
		fm.ContactsOther = string(other)
	}
	data, err := definitionFile(fm, "")
	if err != nil {
		return err
	}
	if err := os.MkdirAll(dir, 0o755); err != nil {
		return err
	}
	file := filepath.Join(dir, "AGENT.md")
	if err := job.WriteAtomic(file, data); err != nil {
		return err
	}
	seed := t.MemorySeed
	if on, err := job.ParseFile(file); err == nil && on.Memory && len(seed) == 0 {
		seed = memory.Skeleton()
	}
	mem := filepath.Join(dir, "MEMORY.md")
	if _, err := os.Stat(mem); errors.Is(err, fs.ErrNotExist) && len(seed) > 0 {
		return job.WriteAtomic(mem, seed)
	}
	return nil
}

func linkExistingAgent(file string, o LinkOpts, t *templates.Template) error {
	a, err := job.ParseFile(file)
	if err != nil {
		return err
	}
	if a.Link != nil {
		return fmt.Errorf("%w: %s", ErrAlreadyLinked, o.Agent)
	}
	var body *string
	if !o.MoveToNotes {
		body = new(string)
	}
	return job.EditFile(file, map[string]any{"template": agentLink{Ref: t.Name, Inputs: o.Inputs}, "unlinked_from": nil}, body)
}

// offerJobs makes a turned-off linked job of each template job that Trebi
// did not offer to the agent yet. It marks every template job as offered, so
// a job that the user deletes does not come back. It returns the names of
// the new jobs and of the template jobs whose folder existed.
func (s *Service) offerJobs(ctx context.Context, ws *Workspace, agent JobRow, t *templates.Template, reason string) (created, conflicts []string) {
	var marked []string
	for _, tj := range t.Jobs {
		offered, err := s.st.TemplateOffered(ctx, agent.ID, t.ID, tj.Name)
		if err != nil {
			s.log.Warn("template.offer", "agent", agent.Name, "job", tj.Name, "err", err)
			continue
		}
		if offered {
			continue
		}
		marked = append(marked, tj.Name)
		id, ok, err := s.writeLinkedJob(ws, agent.Name, t, tj)
		switch {
		case err != nil:
			s.log.Warn("template.offer", "agent", agent.Name, "job", tj.Name, "err", err)
		case !ok:
			conflicts = append(conflicts, tj.Name)
		default:
			created = append(created, tj.Name)
			s.emitLink(ctx, "template.linked", "job", ws.ID, id, agent.Name+"/"+tj.Name, t.Name+"/"+tj.Name, t.Revision, reason, t.Title)
		}
	}
	if err := s.st.MarkTemplateOffered(ctx, agent.ID, t.ID, marked); err != nil {
		s.log.Warn("template.offer", "agent", agent.Name, "err", err)
	}
	return created, conflicts
}

// writeLinkedJob writes the turned-off linked JOB.md of one template job. It
// writes nothing when the folder exists.
func (s *Service) writeLinkedJob(ws *Workspace, agent string, t *templates.Template, tj templates.Job) (id string, created bool, err error) {
	dir := filepath.Join(ws.Path, job.AgentsDir, agent, tj.Name)
	if _, err := os.Stat(dir); err == nil {
		return "", false, nil
	}
	var link yaml.Node
	if err := link.Encode(t.Name + "/" + tj.Name); err != nil {
		return "", false, err
	}
	id = job.NewID("job")
	fm := job.Frontmatter{ID: id, Title: cmp.Or(tj.Title, tj.Name), Disabled: true, Triggers: tj.SuggestedTriggers, Template: link}
	withMemory := tj.Memory != nil && *tj.Memory
	if withMemory {
		fm.Memory = true
	}
	data, err := definitionFile(fm, "")
	if err != nil {
		return "", false, err
	}
	if err := os.MkdirAll(dir, 0o755); err != nil {
		return "", false, err
	}
	if err := job.WriteAtomic(filepath.Join(dir, "JOB.md"), data); err != nil {
		return "", false, err
	}
	if mem := filepath.Join(dir, "MEMORY.md"); withMemory {
		if _, err := os.Stat(mem); errors.Is(err, fs.ErrNotExist) {
			return id, true, job.WriteAtomic(mem, memory.Skeleton())
		}
	}
	return id, true, nil
}

// emitLink appends template.linked or template.unlinked. A failure only
// logs: the file change is done.
func (s *Service) emitLink(ctx context.Context, topic, kind, wsID, id, name, ref string, rev int, reason, title string) {
	attrs := map[string]any{"kind": kind, "workspace_id": wsID, "name": name, "ref": ref, "revision": rev, "reason": reason}
	if title != "" {
		attrs["title"] = title
	}
	action := strings.TrimPrefix(topic, "template.")
	if _, err := s.st.Append(ctx, store.BusEvent{Topic: topic, Entity: kind, EntityID: id, Action: action, Revision: int64(rev), Attrs: attrs}); err != nil {
		s.log.Warn("template link event", "topic", topic, "name", name, "err", err)
	}
}

// linkRow gives the workspace and the live index row of an agent or a job.
func (s *Service) linkRow(ctx context.Context, workspaceID, name, kind string) (*Workspace, *JobRow, error) {
	ws, err := s.Get(ctx, workspaceID)
	if err != nil {
		return nil, nil, err
	}
	row, err := s.JobByName(ctx, ws.ID, name)
	if err != nil {
		return nil, nil, err
	}
	if row.Kind != kind {
		return nil, nil, fmt.Errorf("%s is not a %s: %w", name, kind, sql.ErrNoRows)
	}
	return ws, row, nil
}

// templateOf reads the template that a row links to, or came from. When the
// folder does not resolve, it takes the last stored read. It gives nil when
// it finds none.
func (s *Service) templateOf(ctx context.Context, wsID string, row JobRow) *templates.Template {
	ref, _, _ := strings.Cut(cmp.Or(row.TemplateRef, row.UnlinkedRef), "/")
	if templates.ValidName(ref) == nil {
		if t, err := s.templates.Resolve(ctx, wsID, ref); err == nil {
			return t
		}
	}
	if row.TemplateID != "" {
		if t, err := s.templates.Snapshot(ctx, row.TemplateID); err == nil {
			return t
		}
	}
	return nil
}

// ownerJob parses the agent of a job row. When the agent links to t, the
// result has the text and the defaults of t.
func (s *Service) ownerJob(ctx context.Context, ws *Workspace, row JobRow, t *templates.Template) *job.Job {
	if row.OwnerID == "" {
		return nil
	}
	or, err := s.JobByID(ctx, row.OwnerID)
	if err != nil {
		return nil
	}
	o, err := job.ParseFile(or.Path)
	if err != nil {
		return nil
	}
	o.WorkspaceID, o.WorkspacePath = ws.ID, ws.Path
	if o.Link != nil && t != nil && o.Link.Ref == t.Name {
		newLinkResolver(s).apply(o, o, t)
	}
	return o
}

// connectorList is the connectors value of a file: a slug, or {name, send}
// for a connection with a send mode.
func connectorList(names []string, send map[string]job.SendMode) []any {
	out := make([]any, 0, len(names))
	for _, n := range names {
		if m, ok := send[n]; ok {
			out = append(out, map[string]string{"name": n, "send": string(m)})
		} else {
			out = append(out, n)
		}
	}
	return out
}

// ownDefaults gives the file keys that hold the default-tier values that a
// linked j took from its template, so an unlinked file owns them. kit is the
// kit that j inherits.
func ownDefaults(j *job.Job, kit *job.KitYAML) map[string]any {
	keys := map[string]any{}
	was := job.HarnessSpec{Name: j.Harness, Model: j.Model, Effort: j.Effort, Backup: j.Backup}
	hs, c := was, j.Choice(kit)
	if c.HarnessSource == job.ChoiceTemplate {
		hs.Name = c.Harness
	}
	if c.ModelSource == job.ChoiceTemplate {
		hs.Model = c.Model
	}
	if c.EffortSource == job.ChoiceTemplate {
		hs.Effort = c.Effort
	}
	if hs != was {
		keys["harness"] = hs
	}
	src := j.Link.Sources
	switch j.Kind {
	case "agent":
		if slices.Contains(slices.Collect(maps.Values(src)), job.ChoiceTemplate) {
			keys["kit"] = j.Kit
		}
	default:
		if src["connectors"] == job.ChoiceTemplate {
			keys["connectors"] = connectorList(j.Connectors, j.ConnectorSend)
		}
		if src["skills"] == job.ChoiceTemplate {
			keys["skills"] = j.Skills
		}
	}
	return keys
}

// UnlinkJob makes a linked job an own copy: the file gets the composed
// prompt, the template defaults that the job used, and unlinked_from.
func (s *Service) UnlinkJob(ctx context.Context, workspaceID, name string) (*job.UnlinkedFrom, error) {
	ws, row, err := s.linkRow(ctx, workspaceID, name, "job")
	if err != nil {
		return nil, err
	}
	if row.TemplateRef == "" {
		return nil, fmt.Errorf("%w: %s", ErrNotLinked, name)
	}
	u, err := s.unlinkJob(ctx, ws, *row, s.templateOf(ctx, ws.ID, *row), LinkReasonUser)
	if err != nil {
		return nil, err
	}
	_, err = s.RebuildIndexPath(ctx, ws, row.Path)
	return u, err
}

// unlinkJob writes the unlinked copy of a linked job from template t. t is
// the current template, or its last stored read; nil keeps the notes only.
// It does not read the store of the templates.
func (s *Service) unlinkJob(ctx context.Context, ws *Workspace, row JobRow, t *templates.Template, reason string) (*job.UnlinkedFrom, error) {
	j, err := job.ParseFile(row.Path)
	if err != nil {
		return nil, err
	}
	if j.Link == nil {
		return nil, fmt.Errorf("%w: %s", ErrNotLinked, row.Name)
	}
	l := j.Link
	j.WorkspaceID, j.WorkspacePath = ws.ID, ws.Path
	rev, body, keys := row.TemplateRev, j.Notes, map[string]any{"template": nil}
	if t != nil {
		owner := s.ownerJob(ctx, ws, row, t)
		newLinkResolver(s).apply(j, owner, t)
		if l.Resolved {
			rev, body = l.Revision, j.Prompt
			maps.Copy(keys, ownDefaults(j, owner.OwnerKit()))
			if len(j.Inputs) > 0 {
				keys["inputs"] = j.Inputs
			}
			if tj := t.JobNamed(l.Job); tj.Steps != nil {
				text, _ := templates.RenderText(tj.Prompt, renderVars(j, owner))
				body = job.ComposeNotes(text, j.Notes, j.Kind)
				maps.Copy(keys, stepKeys(j))
			}
		}
	}
	u := &job.UnlinkedFrom{Ref: l.Ref + "/" + l.Job, Revision: rev, At: time.Now().UTC().Format(time.RFC3339)}
	keys["unlinked_from"] = u
	if err := job.EditFile(row.Path, keys, &body); err != nil {
		return nil, err
	}
	s.emitLink(ctx, "template.unlinked", "job", ws.ID, row.ID, row.Name, l.Ref+"/"+l.Job, rev, reason, titleOf(t))
	return u, nil
}

// stepKeys are the file keys of an own step job with the steps of j. The keys
// that a step job refuses go away.
func stepKeys(j *job.Job) map[string]any {
	keys := map[string]any{"steps": j.Steps, "outputs": nil, "on_fail": nil, "runtime": nil, "harness": nil, "continue_prompt": nil}
	if len(j.Outputs) > 0 {
		keys["outputs"] = j.Outputs
	}
	if j.OnFail != "" {
		keys["on_fail"] = string(j.OnFail)
	}
	return keys
}

func titleOf(t *templates.Template) string {
	if t == nil {
		return ""
	}
	return t.Title
}

// UnlinkAgent makes a linked agent and its linked jobs own copies. It copies
// the template skills to the agent.
func (s *Service) UnlinkAgent(ctx context.Context, workspaceID, agent string) (*UnlinkResult, error) {
	ws, row, err := s.linkRow(ctx, workspaceID, agent, "agent")
	if err != nil {
		return nil, err
	}
	if row.TemplateRef == "" {
		return nil, fmt.Errorf("%w: %s", ErrNotLinked, agent)
	}
	res, err := s.unlinkAgent(ctx, ws, *row, s.templateOf(ctx, ws.ID, *row), LinkReasonUser, LinkReasonAgentUnlinked)
	if err != nil {
		return nil, err
	}
	return res, s.RebuildIndex(ctx, ws)
}

// unlinkAgent writes the unlinked copy of an agent and of its linked jobs
// from template t. The jobs go first, because a job needs the link of its
// agent to read its inputs.
func (s *Service) unlinkAgent(ctx context.Context, ws *Workspace, row JobRow, t *templates.Template, reason, jobReason string) (*UnlinkResult, error) {
	j, err := job.ParseFile(row.Path)
	if err != nil {
		return nil, err
	}
	if j.Link == nil {
		return nil, fmt.Errorf("%w: %s", ErrNotLinked, row.Name)
	}
	res := &UnlinkResult{Jobs: []string{}, Skills: []string{}}
	jobs, err := s.templateRows(ctx, "j.kind='job' AND j.owner_id=? AND j.template_ref<>''", row.ID)
	if err != nil {
		return nil, err
	}
	for _, jr := range jobs {
		if _, err := s.unlinkJob(ctx, ws, jr, t, jobReason); err != nil {
			return res, fmt.Errorf("unlink %s: %w", jr.Name, err)
		}
		res.Jobs = append(res.Jobs, jr.Name)
	}
	l := j.Link
	j.WorkspaceID, j.WorkspacePath = ws.ID, ws.Path
	rev, body, keys := row.TemplateRev, j.Notes, map[string]any{"template": nil}
	if t != nil {
		newLinkResolver(s).apply(j, j, t)
		if l.Resolved {
			rev, body = l.Revision, j.Prompt
			maps.Copy(keys, ownDefaults(j, j.OwnerKit()))
			res.Skills = copyTemplateSkills(t, filepath.Dir(row.Path))
		}
	}
	res.Unlinked = &job.UnlinkedFrom{Ref: l.Ref, Revision: rev, At: time.Now().UTC().Format(time.RFC3339), Inputs: l.Inputs}
	keys["unlinked_from"] = res.Unlinked
	if err := job.EditFile(row.Path, keys, &body); err != nil {
		return res, err
	}
	s.emitLink(ctx, "template.unlinked", "agent", ws.ID, row.ID, row.Name, l.Ref, rev, reason, titleOf(t))
	return res, nil
}

// copyTemplateSkills copies the skills of a template folder to the skills
// folder of an agent. An agent skill with the same name stays. It returns the
// names that it copied.
func copyTemplateSkills(t *templates.Template, agentDir string) []string {
	out := []string{}
	if t.Dir == "" {
		return out
	}
	entries, err := os.ReadDir(filepath.Join(t.Dir, templates.DirSkills))
	if err != nil {
		return out
	}
	for _, e := range entries {
		dst := filepath.Join(agentDir, "skills", e.Name())
		if _, err := os.Stat(dst); !e.IsDir() || err == nil {
			continue
		}
		if err := os.MkdirAll(filepath.Dir(dst), 0o755); err != nil {
			continue
		}
		if err := os.CopyFS(dst, os.DirFS(filepath.Join(t.Dir, templates.DirSkills, e.Name()))); err == nil {
			out = append(out, e.Name())
		}
	}
	return out
}

// RelinkJob links an unlinked job to its template again. The old text goes to
// the notes with MoveToNotes, else it goes away. Own values that equal the
// template defaults go away. The title, the schedules and the memory stay.
func (s *Service) RelinkJob(ctx context.Context, workspaceID, name string, o RelinkOpts) error {
	ws, row, err := s.linkRow(ctx, workspaceID, name, "job")
	if err != nil {
		return err
	}
	j, err := job.ParseFile(row.Path)
	if err != nil {
		return err
	}
	if j.UnlinkedFrom == nil {
		return fmt.Errorf("%w: %s", ErrNotUnlinked, name)
	}
	t, tj, err := s.relinkTarget(ctx, ws, row, j, o.Ref)
	if err != nil {
		return err
	}
	tplName, jobName := t.Name, tj.Name
	keys, err := relinkJobKeys(j, t, tj)
	if err != nil {
		return err
	}
	var body *string
	if !o.MoveToNotes {
		body = new(string)
	}
	if err := job.EditFile(row.Path, keys, body); err != nil {
		return err
	}
	if _, err := s.RebuildIndexPath(ctx, ws, row.Path); err != nil {
		return err
	}
	s.emitLink(ctx, "template.linked", "job", ws.ID, row.ID, row.Name, tplName+"/"+jobName, t.Revision, LinkReasonUser, t.Title)
	if err := s.putLayout(ctx, ws.ID, row.OwnerID, row.Name, t, *tj); err != nil {
		s.log.Warn("template.layout", "job", row.Name, "template", t.Name, "err", err)
	}
	return nil
}

// relinkTarget finds the template and the template job that an unlinked job
// links to again. The ref is empty for the job that it came from.
func (s *Service) relinkTarget(ctx context.Context, ws *Workspace, row *JobRow, j *job.Job, ref string) (*templates.Template, *templates.Job, error) {
	ref = cmp.Or(strings.TrimSpace(ref), j.UnlinkedFrom.Ref)
	tplName, jobName, ok := strings.Cut(ref, "/")
	if !ok || jobName == "" {
		return nil, nil, fmt.Errorf("%w: %q must look like <template>/<job>", ErrTemplateJobUnknown, ref)
	}
	if owner := s.ownerJob(ctx, ws, *row, nil); owner == nil || owner.Link == nil || owner.Link.Ref != tplName {
		return nil, nil, fmt.Errorf("%w: the agent of %s does not link to %q", ErrMismatch, row.Name, tplName)
	}
	t, err := s.linkTemplate(ctx, ws.ID, tplName)
	if err != nil {
		return nil, nil, err
	}
	tj := t.JobNamed(jobName)
	if tj == nil {
		return nil, nil, fmt.Errorf("%w: %q has no job %q", ErrTemplateJobUnknown, tplName, jobName)
	}
	return t, tj, nil
}

// relinkJobKeys sets the link and drops the own values that only repeat the
// defaults of the template job. The own steps go away, because the steps of a
// linked job come from its template.
func relinkJobKeys(j *job.Job, t *templates.Template, tj *templates.Job) (map[string]any, error) {
	keys := map[string]any{"template": t.Name + "/" + tj.Name, "unlinked_from": nil, "inputs": nil}
	d, err := job.JobLinkDefaults(tj.Harness, tj.Connectors, tj.Skills)
	if err != nil {
		return nil, err
	}
	if sameHarness(j.Harness, j.Model, j.Effort, j.Backup, mergeHarness(tj.Harness, t.Defaults.Harness)) {
		keys["harness"] = nil
	}
	if len(j.Connectors) > 0 && slices.Equal(j.Connectors, d.Connectors) && maps.Equal(j.ConnectorSend, d.Send) {
		keys["connectors"] = nil
	}
	if len(j.Skills) > 0 && slices.Equal(j.Skills, d.Skills) {
		keys["skills"] = nil
	}
	if tj.Steps != nil || j.IsSteps() {
		for _, k := range []string{"steps", "outputs", "on_fail", "runtime"} {
			keys[k] = nil
		}
	}
	return keys, nil
}

// mergeHarness is the template harness of a job: the template job value, else
// the template value, field by field.
func mergeHarness(jobSpec, tpl job.HarnessSpec) job.HarnessSpec {
	return job.HarnessSpec{
		Name: cmp.Or(jobSpec.Name, tpl.Name), Model: cmp.Or(jobSpec.Model, tpl.Model), Effort: cmp.Or(jobSpec.Effort, tpl.Effort),
	}
}

// sameHarness reports whether an own harness setting only repeats the template
// default. An empty own field repeats it.
func sameHarness(name, model, effort string, backup *bool, def job.HarnessSpec) bool {
	if backup != nil || (name == "" && model == "" && effort == "") {
		return false
	}
	return (name == "" || name == def.Name) && (model == "" || model == def.Model) && (effort == "" || effort == def.Effort)
}

// RelinkAgent links an unlinked agent to its template again. The old text goes
// to the notes with MoveToNotes, else it goes away. Own values that equal the
// template defaults, and agent skills that equal template skills, go away. With
// Jobs, the unlinked jobs of the agent link again too.
func (s *Service) RelinkAgent(ctx context.Context, workspaceID, agent string, o RelinkOpts) error {
	ws, row, err := s.linkRow(ctx, workspaceID, agent, "agent")
	if err != nil {
		return err
	}
	j, err := job.ParseFile(row.Path)
	if err != nil {
		return err
	}
	if j.UnlinkedFrom == nil {
		return fmt.Errorf("%w: %s", ErrNotUnlinked, agent)
	}
	ref := cmp.Or(strings.TrimSpace(o.Ref), j.UnlinkedFrom.Ref)
	t, err := s.linkTemplate(ctx, ws.ID, ref)
	if err != nil {
		return err
	}
	keys := map[string]any{"template": agentLink{Ref: t.Name, Inputs: j.UnlinkedFrom.Inputs}, "unlinked_from": nil}
	if sameHarness(j.Harness, j.Model, j.Effort, j.Backup, t.Defaults.Harness) {
		keys["harness"] = nil
	}
	if kit, changed := pruneKit(j.Kit, job.KitLinkDefaults(t.Defaults.Harness, t.Defaults.Kit)); changed {
		if kit == nil {
			keys["kit"] = nil
		} else {
			keys["kit"] = kit
		}
	}
	var body *string
	if !o.MoveToNotes {
		body = new(string)
	}
	if err := job.EditFile(row.Path, keys, body); err != nil {
		return err
	}
	removeEqualSkills(t, filepath.Dir(row.Path))
	if err := s.RebuildIndex(ctx, ws); err != nil {
		return err
	}
	s.emitLink(ctx, "template.linked", "agent", ws.ID, row.ID, row.Name, t.Name, t.Revision, LinkReasonUser, t.Title)
	if !o.Jobs {
		return nil
	}
	jobs, err := s.templateRows(ctx, "j.kind='job' AND j.owner_id=? AND substr(j.unlinked_ref, 1, ?) = ?", row.ID, len(t.Name)+1, t.Name+"/")
	if err != nil {
		return err
	}
	var errs []error
	for _, jr := range jobs {
		if err := s.RelinkJob(ctx, ws.ID, jr.Name, RelinkOpts{MoveToNotes: o.MoveToNotes}); err != nil {
			errs = append(errs, fmt.Errorf("relink %s: %w", jr.Name, err))
		}
	}
	return errors.Join(errs...)
}

// pruneKit removes the kit fields that equal the template defaults. It reports
// whether it changed the kit. A kit with no field left is nil.
func pruneKit(kit *job.KitYAML, d job.LinkDefaults) (*job.KitYAML, bool) {
	if kit == nil {
		return nil, false
	}
	k, changed := *kit, false
	if len(k.Connectors) > 0 && slices.Equal(k.Connectors, d.Connectors) && maps.Equal(k.Send, d.Send) {
		k.Connectors, k.Send, changed = nil, nil, true
	}
	if len(k.Skills) > 0 && slices.Equal(k.Skills, d.Skills) {
		k.Skills, changed = nil, true
	}
	if k.SkillPolicy != nil && d.SkillPolicy != nil && *k.SkillPolicy == *d.SkillPolicy {
		k.SkillPolicy, changed = nil, true
	}
	if len(k.Env) == 0 && len(k.Skills) == 0 && len(k.Connectors) == 0 && k.EnvFile == nil && k.SkillPolicy == nil {
		return nil, changed
	}
	return &k, changed
}

// removeEqualSkills removes the agent skills that are byte-equal to a skill of
// the template, because the template gives them again.
func removeEqualSkills(t *templates.Template, agentDir string) {
	if t.Dir == "" {
		return
	}
	entries, err := os.ReadDir(filepath.Join(t.Dir, templates.DirSkills))
	if err != nil {
		return
	}
	for _, e := range entries {
		mine := filepath.Join(agentDir, "skills", e.Name())
		if e.IsDir() && treesEqual(mine, filepath.Join(t.Dir, templates.DirSkills, e.Name())) {
			_ = os.RemoveAll(mine) // a failed removal leaves an equal copy, which is harmless
		}
	}
}

// treesEqual reports whether two folders hold the same files with the same bytes.
func treesEqual(a, b string) bool {
	read := func(root string) (map[string][]byte, bool) {
		out := map[string][]byte{}
		err := filepath.WalkDir(root, func(p string, d fs.DirEntry, err error) error {
			if err != nil || d.IsDir() {
				return err
			}
			data, err := os.ReadFile(p)
			rel, _ := filepath.Rel(root, p)
			out[rel] = data
			return err
		})
		return out, err == nil
	}
	fa, okA := read(a)
	fb, okB := read(b)
	if !okA || !okB || len(fa) != len(fb) {
		return false
	}
	for k, v := range fa {
		if w, ok := fb[k]; !ok || !bytes.Equal(v, w) {
			return false
		}
	}
	return true
}

// SetTemplateInputs changes the input values of a linked agent. A nil value
// removes a key. It returns the new hash of AGENT.md. A stale ifMatch is
// ErrPrecondition.
func (s *Service) SetTemplateInputs(ctx context.Context, workspaceID, agent string, patch map[string]*string, ifMatch string) (string, error) {
	ws, row, err := s.linkRow(ctx, workspaceID, agent, "agent")
	if err != nil {
		return "", err
	}
	data, err := os.ReadFile(row.Path)
	if err != nil {
		return "", err
	}
	if ifMatch != "" && ifMatch != job.ContentHash(data) {
		return "", ErrPrecondition
	}
	j, err := job.ParseBytes(row.Path, data)
	if err != nil {
		return "", err
	}
	if j.Link == nil {
		return "", fmt.Errorf("%w: %s", ErrNotLinked, agent)
	}
	t, err := s.linkTemplate(ctx, ws.ID, j.Link.Ref)
	if err != nil {
		return "", err
	}
	set := map[string]string{}
	inputs := maps.Clone(j.Link.Inputs)
	if inputs == nil {
		inputs = map[string]string{}
	}
	for k, v := range patch {
		if v == nil {
			delete(inputs, k)
			continue
		}
		set[k], inputs[k] = *v, *v
	}
	if err := checkInputs(t, set, false); err != nil {
		return "", err
	}
	if err := job.EditFile(row.Path, map[string]any{"template": agentLink{Ref: j.Link.Ref, Inputs: inputs}}, nil); err != nil {
		return "", err
	}
	if _, err := s.RebuildIndexPath(ctx, ws, row.Path); err != nil {
		return "", err
	}
	next, err := os.ReadFile(row.Path)
	return job.ContentHash(next), err
}

// CompareJob sets the current template job against a linked or an unlinked
// job, for the review of a template change.
func (s *Service) CompareJob(ctx context.Context, workspaceID, name string) (*JobCompare, error) {
	ws, row, err := s.linkRow(ctx, workspaceID, name, "job")
	if err != nil {
		return nil, err
	}
	j, err := job.ParseFile(row.Path)
	if err != nil {
		return nil, err
	}
	var ref string
	c := &JobCompare{}
	switch {
	case j.Link != nil:
		c.Linked, ref = true, j.Link.Ref+"/"+j.Link.Job
	case j.UnlinkedFrom != nil:
		ref, c.Revision = j.UnlinkedFrom.Ref, j.UnlinkedFrom.Revision
	default:
		return nil, fmt.Errorf("%w: %s", ErrNotLinked, name)
	}
	tplName, jobName, _ := strings.Cut(ref, "/")
	c.Ref, c.Job = tplName, jobName
	t, err := s.linkTemplate(ctx, ws.ID, tplName)
	if err != nil {
		return nil, err
	}
	var tj *templates.Job
	for i := range t.Jobs {
		if t.Jobs[i].Name == jobName {
			tj = &t.Jobs[i]
		}
	}
	if tj == nil {
		return nil, fmt.Errorf("%w: %q has no job %q", ErrTemplateJobUnknown, tplName, jobName)
	}
	c.CurrentRevision, c.SuggestedTriggers = t.Revision, tj.SuggestedTriggers
	vars := templates.RenderVars{Declared: map[string]bool{}}
	for _, in := range t.Inputs {
		vars.Declared[in.Key] = true
	}
	if owner := s.ownerJob(ctx, ws, *row, nil); owner != nil {
		vars.AgentTitle, vars.AgentDescription = owner.Title, owner.Description
		switch {
		case owner.Link != nil:
			vars.Inputs = owner.Link.Inputs
		case owner.UnlinkedFrom != nil:
			vars.Inputs = owner.UnlinkedFrom.Inputs
		}
	}
	c.TemplatePrompt, _ = templates.RenderText(tj.Prompt, vars)
	steps, _ := templates.RenderSteps(tj.Steps, vars)
	c.TemplateSteps, c.OwnSteps = templates.StepViews(&job.Job{Steps: steps, OnFail: tj.OnFail, Owner: j.Owner}), []templates.StepView{}
	if c.Linked {
		c.Revision, c.Notes = t.Revision, j.Notes
	} else {
		c.OwnPrompt, c.OwnSteps, c.ChangedSince = j.Prompt, templates.StepViews(j), max(0, t.Revision-c.Revision)
	}
	c.TriggersDiffer = !sameSchedules(j.Triggers, tj.SuggestedTriggers)
	return c, nil
}

// sameSchedules reports whether the schedules of a job equal the suggested
// ones, in any order. Event triggers do not count.
func sameSchedules(have []job.Trigger, want []job.TriggerYAML) bool {
	key := func(t job.TriggerYAML) string { return t.Cron + "|" + t.Every + "|" + t.Timezone }
	var a, b []string
	for _, t := range have {
		if t.Raw.Event == "" {
			a = append(a, key(t.Raw))
		}
	}
	for _, t := range want {
		b = append(b, key(t))
	}
	slices.Sort(a)
	slices.Sort(b)
	return slices.Equal(a, b)
}

// templateRows lists the live index rows that match a condition on j.
func (s *Service) templateRows(ctx context.Context, where string, args ...any) ([]JobRow, error) {
	return s.queryJobRows(ctx, jobRowSelect+` WHERE j.retired_at IS NULL AND `+where+` ORDER BY j.workspace_id, j.name`, args...)
}

// TemplateUsers lists the agents and jobs that link to a template, and the
// unlinked jobs that came from it.
func (s *Service) TemplateUsers(ctx context.Context, templateID string) (*Users, error) {
	t, err := s.templates.Snapshot(ctx, templateID)
	if err != nil {
		return nil, err
	}
	u := &Users{Agents: []JobRow{}, Jobs: []JobRow{}, UnlinkedJobs: []JobRow{}}
	linked, err := s.templateRows(ctx, "j.template_id=?", t.ID)
	if err != nil {
		return nil, err
	}
	for _, r := range linked {
		if r.Kind == "agent" {
			u.Agents = append(u.Agents, r)
		} else {
			u.Jobs = append(u.Jobs, r)
		}
	}
	where, args := "j.kind='job' AND substr(j.unlinked_ref, 1, ?) = ?", []any{len(t.Name) + 1, t.Name + "/"}
	if t.WorkspaceID != "" {
		where, args = where+" AND j.workspace_id=?", append(args, t.WorkspaceID)
	}
	if u.UnlinkedJobs, err = s.templateRows(ctx, where, args...); err != nil {
		return nil, err
	}
	return u, nil
}

// TemplateChanged follows a change of a template. It is idempotent. It
// reads the folder, indexes each workspace that uses the template, offers
// each new template job to each linked agent as a job that is turned off, one
// time, and saves the report layouts of the linked jobs. A job that the
// template dropped became an own copy while the service stored the change
// (see templateObserver).
func (s *Service) TemplateChanged(ctx context.Context, templateID string) error {
	if _, err := s.templates.Sync(ctx, templateID); err != nil {
		if errors.Is(err, templates.ErrNotFound) {
			return nil
		}
		return err
	}
	t, err := s.templates.Snapshot(ctx, templateID)
	if err != nil {
		return err
	}
	agents, err := s.templateRows(ctx, "j.kind='agent' AND (j.template_id=? OR (j.template_id='' AND j.template_ref=?))", t.ID, t.Name)
	if err != nil {
		return err
	}
	touched := map[string]*Workspace{}
	var current []JobRow
	for _, a := range agents {
		ws, err := s.Get(ctx, a.WorkspaceID)
		if err != nil {
			return err
		}
		touched[ws.ID] = ws
		if cur, err := s.templates.Resolve(ctx, ws.ID, t.Name); err != nil || cur.ID != t.ID {
			continue
		}
		s.offerJobs(ctx, ws, a, t, LinkReasonJobAdded)
		current = append(current, a)
	}
	for _, ws := range touched {
		if err := s.RebuildIndex(ctx, ws); err != nil {
			return err
		}
	}
	for _, a := range current {
		s.putLayouts(ctx, touched[a.WorkspaceID], a, t)
	}
	return nil
}

// TemplateDeleted unlinks each agent and job of a template, from the last
// stored read. The caller removes the template after that.
func (s *Service) TemplateDeleted(ctx context.Context, templateID string) error {
	t, err := s.templates.Snapshot(ctx, templateID)
	if errors.Is(err, templates.ErrNotFound) {
		return nil
	}
	if err != nil {
		return err
	}
	return s.unlinkUsers(ctx, t)
}

// TemplateGone follows a template folder that vanished: it unlinks the users
// and drops the stored row. A workspace folder that is not there does not
// count.
func (s *Service) TemplateGone(ctx context.Context, tg templates.Target) error {
	wsID := ""
	if tg.Source == templates.SourceWorkspace || tg.Source == templates.SourceInstalled {
		wsID = tg.WorkspaceID
	}
	if tg.Source == templates.SourceWorkspace {
		root, err := s.WorkspaceRoot(ctx, wsID)
		if err != nil {
			return nil //nolint:nilerr // an unknown workspace has no templates to drop
		}
		if _, err := os.Stat(root); err != nil {
			return nil //nolint:nilerr // an unmounted workspace is not a deleted template
		}
	}
	row, err := s.st.TemplateByKey(ctx, string(tg.Source), wsID, tg.Name)
	if errors.Is(err, sql.ErrNoRows) {
		return nil
	}
	if err != nil {
		return err
	}
	if err := s.TemplateDeleted(ctx, row.ID); err != nil {
		return err
	}
	return s.templates.Delete(ctx, tg)
}

// unlinkUsers unlinks each agent that links to t, then each job that is left.
func (s *Service) unlinkUsers(ctx context.Context, t *templates.Template) error {
	var errs []error
	touched := map[string]*Workspace{}
	for _, kind := range []string{"agent", "job"} {
		rows, err := s.templateRows(ctx, "j.kind=? AND j.template_id=?", kind, t.ID)
		if err != nil {
			return err
		}
		for _, r := range rows {
			ws, err := s.Get(ctx, r.WorkspaceID)
			if err != nil {
				errs = append(errs, err)
				continue
			}
			touched[ws.ID] = ws
			if kind == "agent" {
				_, err = s.unlinkAgent(ctx, ws, r, t, LinkReasonTemplateDeleted, LinkReasonTemplateDeleted)
			} else {
				_, err = s.unlinkJob(ctx, ws, r, t, LinkReasonTemplateDeleted)
			}
			if err != nil {
				errs = append(errs, fmt.Errorf("unlink %s: %w", r.Name, err))
			}
		}
		for _, ws := range touched {
			if err := s.RebuildIndex(ctx, ws); err != nil {
				errs = append(errs, err)
			}
		}
	}
	return errors.Join(errs...)
}

// unlinkRemovedJobs makes an own copy of each linked job whose template job
// is in old and not in next. old is the last stored read, so the copy holds
// the last text.
func (s *Service) unlinkRemovedJobs(ctx context.Context, old, next *templates.Template) {
	keep := map[string]bool{}
	for _, tj := range next.Jobs {
		keep[tj.Name] = true
	}
	for _, tj := range old.Jobs {
		if keep[tj.Name] {
			continue
		}
		rows, err := s.templateRows(ctx, "j.kind='job' AND j.template_id=? AND j.template_ref=?", old.ID, old.Name+"/"+tj.Name)
		if err != nil {
			s.log.Warn("template.job_removed", "template", old.Name, "job", tj.Name, "err", err)
			continue
		}
		for _, r := range rows {
			ws, err := s.Get(ctx, r.WorkspaceID)
			if err == nil {
				_, err = s.unlinkJob(ctx, ws, r, old, LinkReasonJobDeleted)
			}
			if err != nil {
				s.log.Warn("template.job_removed", "template", old.Name, "job", r.Name, "err", err)
			}
		}
	}
}
