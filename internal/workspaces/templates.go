package workspaces

import (
	"cmp"
	"context"
	"database/sql"
	"errors"
	"fmt"
	"io/fs"
	"maps"
	"path/filepath"
	"slices"
	"strconv"
	"strings"

	"github.com/trebi-ai/trebi/internal/job"
	"github.com/trebi-ai/trebi/internal/runs"
	"github.com/trebi-ai/trebi/internal/templates"
)

// ReportLayouts saves the report layout of a linked job into its report
// artifact. The artifacts service implements it.
type ReportLayouts interface {
	PutLayout(ctx context.Context, workspaceID, artifact, agentID string, layout fs.FS) error
}

// WithReportLayouts sets the store of the report layouts of linked jobs.
func (s *Service) WithReportLayouts(r ReportLayouts) *Service {
	s.layouts = r
	return s
}

var _ templates.Roots = (*Service)(nil)

var _ runs.TemplateResolver = (*Service)(nil)

// Load reads the definition file of an index row. For a linked agent or job
// it also reads the template: the prompt is the rendered template text and
// the notes, and the default-tier values come from the template. A link that
// does not resolve is not an error: the job has Link.Resolved false and the
// issues in Link.Issues. The error is the parse error of the file.
func (s *Service) Load(ctx context.Context, row JobRow) (*job.Job, error) {
	return s.load(ctx, row.WorkspaceID, row.Path, row.Name)
}

// LoadPath is Load for a caller that has a path and no row.
func (s *Service) LoadPath(ctx context.Context, workspaceID, path string) (*job.Job, error) {
	ws, err := s.Get(ctx, workspaceID)
	if err != nil {
		return nil, err
	}
	kind := "job"
	if strings.EqualFold(filepath.Base(path), "AGENT.md") {
		kind = "agent"
	}
	rel, err := filepath.Rel(ws.Path, filepath.Dir(path))
	if err != nil {
		return nil, err
	}
	return s.load(ctx, workspaceID, path, job.IndexName(kind, rel))
}

func (s *Service) load(ctx context.Context, workspaceID, path, name string) (*job.Job, error) {
	j, err := job.ParseFile(path)
	if j == nil {
		return nil, err
	}
	if ws, werr := s.Get(ctx, workspaceID); werr == nil {
		j.WorkspacePath = ws.Path
	}
	j.WorkspaceID = workspaceID
	if j.Kind == "job" {
		j.Name = name
		j.Owner = job.OwnerOf(name)
	}
	if err != nil {
		return j, err
	}
	if j.Link != nil {
		r := newLinkResolver(s)
		if rerr := r.resolve(ctx, j, r.ownerOf(j)); rerr != nil {
			return j, rerr
		}
	}
	substituteVars(j)
	return j, nil
}

// substituteVars fills the path variables of the prompt of a job or agent.
func substituteVars(j *job.Job) {
	switch j.Kind {
	case "agent":
		j.Prompt = job.SubstituteAgentVars(j.Prompt, j.Dir, j.WorkspacePath)
	case "job":
		j.Prompt = job.SubstituteJobVars(j.Prompt, j.Dir, j.WorkspacePath, j.Name)
		j.ContinuePrompt = job.SubstituteJobVars(j.ContinuePrompt, j.Dir, j.WorkspacePath, j.Name)
	}
}

// TemplateFor gives the template use of a job or agent for a launch. It
// returns nil for an own job. A link that does not resolve, or a required
// input that has no value, is a *runs.TemplateError.
func (s *Service) TemplateFor(ctx context.Context, jobID string) (*runs.TemplateUse, error) {
	row, err := s.JobByID(ctx, jobID)
	if errors.Is(err, sql.ErrNoRows) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	if row.TemplateRef == "" {
		return nil, nil
	}
	j, _ := s.Load(ctx, *row)
	if j == nil || j.Link == nil {
		return nil, nil
	}
	l := j.Link
	if !l.Resolved {
		for _, is := range l.Issues {
			if is.Severity == job.SeverityError {
				return nil, &runs.TemplateError{Code: is.Code, Message: is.Message}
			}
		}
		return nil, &runs.TemplateError{Code: job.CodeTemplateUnknown, Message: fmt.Sprintf("The template %q does not resolve.", l.Ref)}
	}
	if len(l.Missing) > 0 {
		return nil, &runs.TemplateError{
			Code:    job.CodeTemplateInputMissing,
			Message: "The agent needs a value for the template input: " + strings.Join(l.Missing, ", ") + ".",
		}
	}
	use := &runs.TemplateUse{ID: l.TemplateID, Ref: l.Ref, Source: l.Source, Title: l.Title, Revision: l.Revision}
	if t, err := s.templates.Snapshot(ctx, l.TemplateID); err == nil {
		use.Dir = t.Dir
	}
	return use, nil
}

// RunAgentDir gives the folder of the owner agent of a run's job. An agent
// run gives its own folder.
func (s *Service) RunAgentDir(ctx context.Context, workspaceID, jobName string) string {
	ws, err := s.Get(ctx, workspaceID)
	if err != nil {
		return ""
	}
	agent := jobName
	if i := strings.IndexByte(agent, '/'); i >= 0 {
		agent = agent[:i]
	}
	if agent == "" {
		return ""
	}
	return filepath.Join(ws.Path, job.AgentsDir, agent)
}

// linkResolver resolves the links of the jobs of one workspace. It reads a
// template one time for each name.
type linkResolver struct {
	s     *Service
	cache map[string]cachedTemplate
	// agents holds the parsed agents by index name.
	agents map[string]*job.Job
}

type cachedTemplate struct {
	t   *templates.Template
	err error
}

func newLinkResolver(s *Service) *linkResolver {
	return &linkResolver{s: s, cache: map[string]cachedTemplate{}, agents: map[string]*job.Job{}}
}

// ownerOf gives the parsed owner agent of a job, or j itself for an agent.
func (r *linkResolver) ownerOf(j *job.Job) *job.Job {
	if j.Kind == "agent" {
		return j
	}
	if j.Owner == "" {
		return nil
	}
	if a, ok := r.agents[j.Owner]; ok {
		return a
	}
	a, _ := job.ParseFile(filepath.Join(j.WorkspacePath, job.AgentsDir, j.Owner, "AGENT.md"))
	r.agents[j.Owner] = a
	return a
}

func (r *linkResolver) template(ctx context.Context, wsID, ref string) (*templates.Template, error) {
	if c, ok := r.cache[wsID+"\x00"+ref]; ok {
		return c.t, c.err
	}
	t, err := r.s.templates.Resolve(ctx, wsID, ref)
	r.cache[wsID+"\x00"+ref] = cachedTemplate{t, err}
	return t, err
}

// linkIssue adds one issue to a link.
func linkIssue(l *job.Link, code, sev, path, format string, args ...any) {
	l.Issues = append(l.Issues, job.Issue{Path: path, Code: code, Severity: sev, Message: fmt.Sprintf(format, args...)})
}

// resolve reads the template of the link of j and applies it. owner is the
// agent of j (j itself for an agent). The error is a store error: a link
// that does not resolve leaves Link.Resolved false and issues in Link.Issues.
func (r *linkResolver) resolve(ctx context.Context, j, owner *job.Job) error {
	l := j.Link
	l.Resolved, l.Issues, l.Missing = false, nil, nil
	unresolved := func() error {
		j.Prompt = j.Notes
		return nil
	}
	if j.Kind == "job" {
		switch {
		case owner == nil || owner.Link == nil:
			linkIssue(l, job.CodeTemplateMismatch, job.SeverityError, "template", "The job links to the template %q, but its agent has no template.", l.Ref)
			return unresolved()
		case owner.Link.Ref != l.Ref:
			linkIssue(l, job.CodeTemplateMismatch, job.SeverityError, "template", "The job links to the template %q, but its agent links to %q.", l.Ref, owner.Link.Ref)
			return unresolved()
		}
	}
	t, err := r.template(ctx, j.WorkspaceID, l.Ref)
	var inv *templates.InvalidError
	switch {
	case errors.Is(err, templates.ErrNotFound):
		linkIssue(l, job.CodeTemplateUnknown, job.SeverityError, "template", "The template %q does not exist.", l.Ref)
		return unresolved()
	case errors.As(err, &inv):
		linkIssue(l, job.CodeTemplateFileInvalid, job.SeverityError, "template", "The template %q has an error: %s", l.Ref, inv.Error())
		return unresolved()
	case err != nil:
		return err
	}
	r.apply(j, owner, t)
	substituteVars(j)
	return nil
}

// apply puts the text and the defaults of template t into the linked j. It
// does not read the store, so it also works with a snapshot. It leaves the
// path variables in the prompt. owner is the agent of j (j itself for an
// agent).
func (r *linkResolver) apply(j, owner *job.Job, t *templates.Template) {
	l := j.Link
	unresolved := func() {
		l.Resolved = false
		j.Prompt = j.Notes
	}
	isJob := j.Kind == "job"
	l.TemplateID, l.Source, l.Title, l.Revision = t.ID, string(t.Source), t.Title, t.Revision
	body, defaults, rev := t.Body, job.KitLinkDefaults(t.Defaults.Harness, t.Defaults.Kit), t.Revision
	vars := renderVars(j, owner)
	checkLinkInputs(l, t, vars)
	textPath := templates.FileTemplate
	var tj *templates.Job
	if isJob {
		if tj, defaults = jobTemplate(l, t); tj == nil {
			unresolved()
			return
		}
		body, textPath = tj.Prompt, "jobs/"+tj.Name+"/"+templates.FileJob
	} else {
		for _, key := range slices.Sorted(maps.Keys(l.Inputs)) {
			if !vars.Declared[key] {
				linkIssue(l, job.CodeTemplateInputUndeclared, job.SeverityWarning, "template.inputs."+key, "The template does not declare the input %q.", key)
			}
		}
	}
	text, undeclared := templates.RenderText(body, vars)
	for _, key := range undeclared {
		linkIssue(l, job.CodeTemplateInputUndeclared, job.SeverityWarning, textPath, "The template text uses the input %q, but the template does not declare it.", key)
	}
	var steps *job.LinkSteps
	if isJob && tj.Steps != nil {
		filled, undeclared := templates.RenderSteps(tj.Steps, vars)
		for _, key := range undeclared {
			linkIssue(l, job.CodeTemplateInputUndeclared, job.SeverityWarning, textPath, "The template steps use the input %q, but the template does not declare it.", key)
		}
		steps = &job.LinkSteps{Steps: filled, Outputs: tj.Outputs, OnFail: tj.OnFail}
	}
	j.ApplyLink(text, steps, defaults, rev)
	if isJob {
		j.Inputs = tj.Inputs
	}
	switch {
	case j.IsSteps(): // each prompt step picks its harness
	case isJob && j.Harness == "" && (owner == nil || owner.Harness == ""):
		l.IndexHarness = cmp.Or(tj.Harness.Name, t.Defaults.Harness.Name)
	case !isJob && j.Harness == "":
		l.IndexHarness = t.Defaults.Harness.Name
	}
}

// checkLinkInputs marks the declared inputs and flags each required input
// with no value.
func checkLinkInputs(l *job.Link, t *templates.Template, vars templates.RenderVars) {
	for _, in := range t.Inputs {
		vars.Declared[in.Key] = true
		if in.Required && strings.TrimSpace(vars.Inputs[in.Key]) == "" {
			l.Missing = append(l.Missing, in.Key)
			linkIssue(l, job.CodeTemplateInputMissing, job.SeverityError, "template.inputs."+in.Key, "The template input %q has no value.", in.Key)
		}
	}
}

// jobTemplate gives the template job of a link and its defaults. It adds an
// issue and gives nil when the job is not there or has an error.
func jobTemplate(l *job.Link, t *templates.Template) (*templates.Job, job.LinkDefaults) {
	tj := t.JobNamed(l.Job)
	if tj == nil {
		linkIssue(l, job.CodeTemplateJobUnknown, job.SeverityError, "template", "The template %q has no job %q.", l.Ref, l.Job)
		return nil, job.LinkDefaults{}
	}
	d, err := job.JobLinkDefaults(tj.Harness, tj.Connectors, tj.Skills)
	if err != nil {
		linkIssue(l, job.CodeTemplateFileInvalid, job.SeverityError, "jobs/"+tj.Name+"/"+templates.FileJob, "The template job has an error: %v", err)
		return nil, job.LinkDefaults{}
	}
	return tj, d
}

// renderVars gives the values that a template text can use. A job takes the
// title, the description and the inputs of its agent.
func renderVars(j, owner *job.Job) templates.RenderVars {
	if j.Kind != "job" {
		return templates.RenderVars{Inputs: j.Link.Inputs, AgentTitle: j.Title, AgentDescription: j.Description, Declared: map[string]bool{}}
	}
	vars := templates.RenderVars{Declared: map[string]bool{}}
	if owner != nil {
		vars.AgentTitle, vars.AgentDescription = owner.Title, owner.Description
		if owner.Link != nil {
			vars.Inputs = owner.Link.Inputs
		}
	}
	return vars
}

// isParseErrorCode reports the link issues that make a row a parse error. A
// missing input is not one: the agent stays open, and its launch refuses.
func isParseErrorCode(code string) bool {
	switch code {
	case job.CodeTemplateUnknown, job.CodeTemplateJobUnknown, job.CodeTemplateMismatch, job.CodeTemplateFileInvalid:
		return true
	}
	return false
}

// resolveLinks resolves the link of each linked job of one index pass, and
// sets the parse error of a link that does not resolve.
func (s *Service) resolveLinks(ctx context.Context, wsID string, jobs []*job.Job) error {
	r := newLinkResolver(s)
	for _, j := range jobs {
		if j.Kind == "agent" {
			r.agents[j.Name] = j
		}
	}
	for _, j := range jobs {
		if j.Link == nil || j.ParseError != "" {
			continue
		}
		j.WorkspaceID = wsID
		if err := r.resolve(ctx, j, r.ownerOf(j)); err != nil {
			return err
		}
		for _, is := range j.Link.Issues {
			if is.Severity == job.SeverityError && isParseErrorCode(is.Code) {
				j.ParseError = job.JoinParseError(j.ParseError, is.Code+": "+is.Message)
				break
			}
		}
	}
	return nil
}

// templateStamp is the part of the index fingerprint that follows the
// templates that a workspace sees: the id and the revision of each.
func (s *Service) templateStamp(ctx context.Context, workspaceID string) string {
	rows, err := s.st.TemplateRows(ctx)
	if err != nil {
		return ""
	}
	var parts []string
	for _, row := range rows {
		if row.WorkspaceID == "" || row.WorkspaceID == workspaceID {
			parts = append(parts, row.ID+"@"+strconv.Itoa(row.Revision))
		}
	}
	slices.Sort(parts)
	return strings.Join(parts, ",")
}

// UpdateAgent is a linked agent that an update touches. Jobs counts its
// linked jobs. UnlinkedJobs counts its jobs that came from the template and
// are own copies. Missing lists the new required inputs that have no value.
type UpdateAgent struct {
	WorkspaceID  string   `json:"workspace_id"`
	Agent        string   `json:"agent"`
	Jobs         int      `json:"jobs"`
	UnlinkedJobs int      `json:"unlinked_jobs"`
	Missing      []string `json:"missing"`
}

// TemplateUpdate is the preview of an update: the changes and the agents
// that follow the template.
type TemplateUpdate struct {
	templates.Update
	Agents []UpdateAgent `json:"agents"`
}

// ValueError is an input value that an update could not save. Key is empty
// when the whole agent failed.
type ValueError struct {
	Agent   string `json:"agent"`
	Key     string `json:"key,omitempty"`
	Message string `json:"message"`
}

// TemplateUpdatePreview stages the pending version of an installed template
// and lists, for each linked agent, the new required inputs with no value.
// It changes no agent and no template.
func (s *Service) TemplateUpdatePreview(ctx context.Context, t templates.Target) (*TemplateUpdate, error) {
	u, err := s.templates.PrepareUpdate(ctx, t)
	if err != nil {
		return nil, err
	}
	out := &TemplateUpdate{Update: *u, Agents: []UpdateAgent{}}
	cur, err := s.templates.Get(ctx, u.WorkspaceID, templates.SourceInstalled, u.Name)
	if cur == nil {
		return nil, err
	}
	users, err := s.TemplateUsers(ctx, cur.ID)
	if err != nil {
		return nil, err
	}
	need := u.NewRequired()
	for _, a := range users.Agents {
		ua := UpdateAgent{WorkspaceID: a.WorkspaceID, Agent: a.Name, Missing: []string{}}
		for _, j := range users.Jobs {
			if j.WorkspaceID == a.WorkspaceID && j.OwnerName == a.Name {
				ua.Jobs++
			}
		}
		for _, j := range users.UnlinkedJobs {
			if j.WorkspaceID == a.WorkspaceID && j.OwnerName == a.Name {
				ua.UnlinkedJobs++
			}
		}
		have := map[string]string{}
		if parsed, perr := job.ParseFile(a.Path); perr == nil && parsed.Link != nil {
			have = parsed.Link.Inputs
		}
		for _, key := range need {
			if strings.TrimSpace(have[key]) == "" {
				ua.Missing = append(ua.Missing, key)
			}
		}
		out.Agents = append(out.Agents, ua)
	}
	return out, nil
}

// ApplyTemplateUpdate installs the checked version of an installed template,
// saves the input values that the user gave (keyed <workspace_id>/<agent>),
// and follows the change: new jobs come in turned off, removed jobs become
// own copies, and the report layouts follow. A value that fails goes into
// the returned list, and the update stays.
func (s *Service) ApplyTemplateUpdate(ctx context.Context, t templates.Target, checkID string, values map[string]map[string]string) (*templates.Template, []ValueError, error) {
	tpl, err := s.templates.ApplyUpdate(ctx, t, checkID)
	if err != nil {
		return nil, nil, err
	}
	users, err := s.TemplateUsers(ctx, tpl.ID)
	if err != nil {
		return tpl, nil, err
	}
	linked := map[string]bool{}
	for _, a := range users.Agents {
		linked[a.WorkspaceID+"/"+a.Name] = true
	}
	var bad []ValueError
	for _, agent := range slices.Sorted(maps.Keys(values)) {
		if !linked[agent] {
			bad = append(bad, ValueError{Agent: agent, Message: "The agent does not use this template."})
			continue
		}
		wsID, name, _ := strings.Cut(agent, "/")
		patch := map[string]*string{}
		for k, v := range values[agent] {
			patch[k] = &v
		}
		if _, err := s.SetTemplateInputs(ctx, wsID, name, patch, ""); err != nil {
			bad = append(bad, valueErrors(agent, err)...)
		}
	}
	return tpl, bad, s.TemplateChanged(ctx, tpl.ID)
}

// valueErrors turns the error of SetTemplateInputs into one row for each
// input key, or one row for the agent.
func valueErrors(agent string, err error) []ValueError {
	var ie *InputsError
	if !errors.As(err, &ie) {
		return []ValueError{{Agent: agent, Message: err.Error()}}
	}
	rows := make([]ValueError, 0, len(ie.Keys))
	for _, k := range ie.Keys {
		rows = append(rows, ValueError{Agent: agent, Key: k, Message: ie.Err.Error()})
	}
	return rows
}
