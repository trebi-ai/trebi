package workspaces

import (
	"context"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"strings"

	"github.com/trebi-ai/trebi/internal/job"
)

// CreatedFile is a new job file that an extract makes (T2d): its path is
// relative to the workspace.
type CreatedFile struct {
	Path string
	Hash string
}

// StepsWrite is one write to the steps of a job file. Before and After are
// for the change record (T3b).
type StepsWrite struct {
	Job, JobID            string
	Rel                   string // the job file, relative to the workspace
	Op, Step              string
	Index                 int
	Changed               []string
	Steps                 []string
	Before, After         []byte
	BeforeHash, AfterHash string
	// Issues holds the issues of the new file. An error issue stops the write.
	Issues job.IssueList
}

// StepsCheckError refuses a job file whose steps have an error.
type StepsCheckError struct {
	Issues job.IssueList
}

func (e *StepsCheckError) Error() string {
	if is := e.Issues.Err(); is != nil {
		return is.Path + ": " + is.Message
	}
	return "the job has an error"
}

var ErrLinkedJob = errors.New("job follows a template")

// EditSteps applies one edit to the steps of a job file. It refuses a job
// that follows a template, and a stale ifMatch. It checks the new file
// before it writes it: an error in the steps of the new file gives a
// *StepsCheckError and the file does not change. The index is rebuilt after
// the write, so the change emits job.updated.
func (s *Service) EditSteps(ctx context.Context, row JobRow, edit job.StepEdit, ifMatch string) (StepsWrite, error) {
	s.stepsMu.Lock()
	defer s.stepsMu.Unlock()
	if row.TemplateRef != "" {
		return StepsWrite{}, ErrLinkedJob
	}
	ws, err := s.Get(ctx, row.WorkspaceID)
	if err != nil {
		return StepsWrite{}, err
	}
	before, err := os.ReadFile(row.Path)
	if err != nil {
		return StepsWrite{}, fmt.Errorf("read %s: %w", row.Path, err)
	}
	w := StepsWrite{Job: row.Name, JobID: row.ID, Rel: relPath(ws.Path, row.Path), Op: edit.Op, Step: edit.Step,
		Before: before, BeforeHash: job.ContentHash(before)}
	if ifMatch != "" && ifMatch != w.BeforeHash {
		return w, ErrPrecondition
	}
	after, res, err := edit.Apply(before)
	if err != nil {
		return w, err
	}
	w.Index, w.Changed, w.Steps = res.Index, res.Changed, res.Steps
	if res.Step != "" {
		w.Step = res.Step
	}
	w.Issues, _ = s.stepFileIssues(ctx, row, after, res.Steps)
	if err := stepsRefused(w.Issues); err != nil {
		return w, err
	}
	if err := job.WriteAtomic(row.Path, after); err != nil {
		return w, fmt.Errorf("write %s: %w", row.Path, err)
	}
	w.After, w.AfterHash = after, job.ContentHash(after)
	return w, s.RebuildIndex(ctx, ws)
}

// RestoreSteps puts the old bytes of a job file back. It is the undo of a
// change record: the file must still have the hash ifHash (ErrPrecondition
// when it does not), and a job that follows a template refuses. The old file
// parsed when it was written, so the step reference check does not run again.
// The index is rebuilt after the write, so the change emits job.updated.
func (s *Service) RestoreSteps(ctx context.Context, row JobRow, before []byte, ifHash string) error {
	s.stepsMu.Lock()
	defer s.stepsMu.Unlock()
	if row.TemplateRef != "" {
		return ErrLinkedJob
	}
	ws, err := s.Get(ctx, row.WorkspaceID)
	if err != nil {
		return err
	}
	current, err := os.ReadFile(row.Path)
	if err != nil {
		return fmt.Errorf("read %s: %w", row.Path, err)
	}
	if hash := job.ContentHash(current); ifHash != "" && ifHash != hash {
		return ErrPrecondition
	}
	if _, err := job.ParseBytes(row.Path, before); err != nil {
		return err
	}
	if err := job.WriteAtomic(row.Path, before); err != nil {
		return fmt.Errorf("write %s: %w", row.Path, err)
	}
	return s.RebuildIndex(ctx, ws)
}

// CreateStepsCheck is the step check of EditSteps for a new job file. It
// runs before createJob writes the file. row gives the workspace, the name
// that the job will have, and the path where the file lands.
func (s *Service) CreateStepsCheck(ctx context.Context, row JobRow, md []byte) error {
	issues, _ := s.stepFileIssues(ctx, row, md, nil)
	return stepsRefused(issues)
}

// StepJobCheck is the check of the Job steps for a new file of a job that is
// not on disk yet. It runs each Job step against the job that it calls, with
// the jobs of the workspace and extra, a job that is not on disk yet. An
// error issue gives a *StepsCheckError. The rest of the file is not checked:
// it was on disk before.
func (s *Service) StepJobCheck(ctx context.Context, row JobRow, data []byte, extra *job.Job) error {
	j, err := job.ParseBytes(row.Path, data)
	if err != nil {
		return err
	}
	j.Name, j.Owner, j.WorkspaceID = row.Name, job.OwnerOf(row.Name), row.WorkspaceID
	res := s.StepJobs(ctx, row.WorkspaceID)
	if res == nil {
		return nil
	}
	return stepsRefused(j.StepJobIssues(stepJobsWith{res, extra}))
}

// relPath gives path relative to the workspace root, in slash form.
func relPath(root, path string) string {
	rel, err := filepath.Rel(root, path)
	if err != nil {
		return path
	}
	return filepath.ToSlash(rel)
}

// stepsRefused gives a *StepsCheckError when the file does not parse or an
// error issue is in its steps.
func stepsRefused(issues job.IssueList) error {
	if stepError(issues) == nil {
		return nil
	}
	return &StepsCheckError{Issues: issues}
}

// stepFileIssues lists the issues of a job file text that is not on disk:
// the file checks, then each Job step against the job that it calls, with
// the jobs of the workspace as the resolver. A file that does not parse
// gives one error issue at steps. row gives the path and the index name of
// the job (the name gives the owner agent), and its workspace. An action
// step that is not in changed gives no issue of its connection, so a person
// can repair the steps one at a time. A nil changed means each step.
func (s *Service) stepFileIssues(ctx context.Context, row JobRow, data []byte, changed []string) (job.IssueList, error) {
	j, err := job.ParseBytes(row.Path, data)
	if err != nil {
		return job.IssueList{{Path: "steps", Code: job.CodeStepInvalid, Severity: job.SeverityError, Message: err.Error()}}, err
	}
	j.Name, j.Owner, j.WorkspaceID = row.Name, job.OwnerOf(row.Name), row.WorkspaceID
	return slices.Concat(j.Issues(false), j.StepJobIssues(s.StepJobs(ctx, j.WorkspaceID)), s.stepActionErrors(ctx, j, changed, true)), nil
}

// stepActionErrors gives the errors of the action steps of j that are in
// changed. A nil changed means each step.
func (s *Service) stepActionErrors(ctx context.Context, j *job.Job, changed []string, live bool) job.IssueList {
	if s.stepActions == nil {
		return nil
	}
	return slices.DeleteFunc(s.stepActions(ctx, j.WorkspaceID, j.Name, j, live), func(is job.Issue) bool {
		step, _, _ := strings.Cut(strings.TrimPrefix(is.Path, "steps."), ".")
		return is.Severity != job.SeverityError || (changed != nil && !slices.Contains(changed, step))
	})
}

// stepError gives the first error issue of the steps of a job, or nil.
func stepError(issues job.IssueList) *job.Issue {
	for i := range issues {
		is := &issues[i]
		if is.Severity == job.SeverityError && (strings.HasPrefix(is.Path, "steps") || is.Code == job.CodeStepsConflict) {
			return is
		}
	}
	return nil
}
