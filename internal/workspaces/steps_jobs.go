package workspaces

import (
	"context"
	"slices"
	"strings"

	"github.com/trebi-ai/trebi/internal/job"
)

// stepJobs resolves the refs of the Job steps of one workspace over the jobs
// that the index holds.
type stepJobs struct{ byName map[string]*job.Job }

// StepJob gives the live job of a full name. An agent and a job with no owner
// are not found.
func (s stepJobs) StepJob(ref string) (*job.Job, bool) {
	j, ok := s.byName[ref]
	return j, ok
}

// stepJobsWith is the resolver of a workspace and one job that is not on
// disk yet.
type stepJobsWith struct {
	job.StepJobs
	extra *job.Job
}

func (s stepJobsWith) StepJob(ref string) (*job.Job, bool) {
	if ref == s.extra.Name {
		return s.extra, true
	}
	return s.StepJobs.StepJob(ref)
}

// newStepJobs builds the resolver of a workspace over its parsed jobs.
func newStepJobs(jobs []*job.Job) stepJobs {
	byName := make(map[string]*job.Job, len(jobs))
	for _, j := range jobs {
		if j.Kind != "agent" && job.OwnerOf(j.Name) != "" {
			byName[j.Name] = j
		}
	}
	return stepJobs{byName: byName}
}

// StepJobs gives the resolver of the Job steps of the jobs of a workspace. It
// reads the parsed jobs that the index holds, and builds the index when it
// holds none. A workspace whose index cannot be read gives nil: the Job steps
// of its jobs get no check there.
func (s *Service) StepJobs(ctx context.Context, workspaceID string) job.StepJobs {
	jobs, err := s.parsedJobs(ctx, workspaceID)
	if err != nil {
		s.log.Warn("read the jobs of a workspace", "workspace", workspaceID, "err", err)
		return nil
	}
	return newStepJobs(jobs)
}

// StepActionCheck lists the issues of the action steps of the job at the
// index name. With live, the check can wait for an MCP server. The connections
// service has it: this package cannot import it.
type StepActionCheck func(ctx context.Context, wsID, name string, j *job.Job, live bool) job.IssueList

// WithStepActions sets the check of the action steps.
func (s *Service) WithStepActions(c StepActionCheck) *Service {
	s.stepActions = c
	return s
}

// StepJobErrors gives the issues of the Job steps and of the action steps of
// j. Each is an error. The jobs of the workspace that cannot be read give none.
// A launch calls it, so it asks no MCP server.
func (s *Service) StepJobErrors(ctx context.Context, j *job.Job) job.IssueList {
	if j == nil {
		return nil
	}
	return append(j.StepJobIssues(s.StepJobs(ctx, j.WorkspaceID)), s.stepActionErrors(ctx, j, nil, false)...)
}

// StepCaller is one Job step of the workspace that calls a job. Issues are
// the problems of the caller that the called job causes.
type StepCaller struct {
	JobID  string        `json:"job_id"`
	Job    string        `json:"job"`
	Owner  string        `json:"owner"`
	StepID string        `json:"step"`
	OK     bool          `json:"ok"`
	Issues job.IssueList `json:"issues,omitempty"`
}

// StepCallers lists the Job steps of the jobs of a workspace that call
// target, by job name and then in step order. Each entry says whether the
// caller still fits target: OK is false when the step, a later step that
// reads it, or a job output has an issue.
func (s *Service) StepCallers(ctx context.Context, workspaceID, target string) ([]StepCaller, error) {
	ws, err := s.Get(ctx, workspaceID)
	if err != nil {
		return nil, err
	}
	jobs, err := s.RebuildIndexJobs(ctx, ws)
	if err != nil {
		return nil, err
	}
	res := newStepJobs(jobs)
	var out []StepCaller
	for _, j := range jobs {
		if j.Kind == "agent" {
			continue
		}
		for _, st := range j.Steps.All() {
			if st.Type() != job.StepJob || job.ResolveStepRef(j.Name, st.Job) != target {
				continue
			}
			issues := j.StepCallIssues(res, st.ID)
			out = append(out, StepCaller{JobID: j.ID, Job: j.Name, Owner: job.OwnerOf(j.Name), StepID: st.ID, OK: len(issues) == 0, Issues: issues})
		}
	}
	slices.SortStableFunc(out, func(a, b StepCaller) int { return strings.Compare(a.Job, b.Job) })
	return out, nil
}

// parsedJobs gives the parsed jobs that the index of a workspace holds. It
// builds the index when it holds none.
func (s *Service) parsedJobs(ctx context.Context, workspaceID string) ([]*job.Job, error) {
	s.mu.Lock()
	jobs := s.jobs[workspaceID]
	s.mu.Unlock()
	if jobs != nil {
		return jobs, nil
	}
	ws, err := s.Get(ctx, workspaceID)
	if err != nil {
		return nil, err
	}
	return s.RebuildIndexJobs(ctx, ws)
}
