package api

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"os"
	"path"
	"path/filepath"
	"slices"
	"strings"

	"github.com/trebi-ai/trebi/internal/files"
	"github.com/trebi-ai/trebi/internal/job"
	"github.com/trebi-ai/trebi/internal/tools"
	"github.com/trebi-ai/trebi/internal/workspaces"
)

// stepExtractRequest is one move of a Prompt step into a new job. Name is
// the short name of the new job. IfMatch is the hash of the source job;
// empty makes no check.
type stepExtractRequest struct {
	Name    string
	IfMatch string
}

// stepExtractResult is the reply of an extraction. Job is the full name of
// the new job, Hash is the hash of its file, and SourceHash is the new hash
// of the source. ChangeID is the change record of the write of the source.
type stepExtractResult struct {
	Job        string      `json:"job"`
	Path       string      `json:"path"`
	Hash       string      `json:"hash"`
	Step       string      `json:"step"`
	SourceHash string      `json:"source_hash"`
	Inputs     []job.Input `json:"inputs"`
	Outputs    job.Outputs `json:"outputs"`
	Warnings   []string    `json:"warnings"`
	ChangeID   string      `json:"change_id"`
}

var errExtractExists = errors.New("api: job exists")

// extractForbiddenError refuses an extraction that only a person may make.
type extractForbiddenError struct{ Message string }

func (e *extractForbiddenError) Error() string { return e.Message }

// writeExtractErr maps an error of an extraction to its answer. The errors of
// the write of the source keep the answers of writeStepsErr.
func writeExtractErr(w http.ResponseWriter, row workspaces.JobRow, err error) {
	var refused *job.ExtractError
	var forbidden *extractForbiddenError
	switch {
	case errors.As(err, &refused):
		writeErrDetails(w, http.StatusBadRequest, "validation", refused.Message, map[string]any{"refs": append([]string{}, refused.Refs...)})
	case errors.Is(err, job.ErrBadJobName):
		writeErr(w, http.StatusBadRequest, "validation", "The name of the new job cannot be empty, hold a slash, or start with a dot.")
	case errors.Is(err, errExtractExists):
		name, _ := strings.CutPrefix(err.Error(), errExtractExists.Error()+": ")
		writeErr(w, http.StatusConflict, "conflict", "A job named "+name+" already exists.")
	case errors.Is(err, job.ErrNotPromptStep):
		writeErr(w, http.StatusConflict, "conflict", err.Error())
	case errors.As(err, &forbidden):
		writeForbidden(w, forbidden.Message)
	case errors.Is(err, errJobNotFound):
		writeErr(w, http.StatusNotFound, "not_found", "agent not found")
	default:
		writeStepsErr(w, row, err)
	}
}

// extractStep moves the Prompt step stepID of the job row into a new job of
// the same agent, and turns the step into a Job step that calls it. The
// caller has checked the scope of the source job. The source goes through
// writeSteps, so a write by an agent or the assistant gets a change record.
// When a write fails after the new job is there, its files go away again.
func (s *Server) extractStep(ctx context.Context, row workspaces.JobRow, stepID string, req stepExtractRequest) (*stepExtractResult, error) {
	doc, err := s.readIndexedDoc(ctx, row)
	if err != nil {
		return nil, err
	}
	if doc.Job.ParseError != "" || !doc.Job.IsSteps() {
		return nil, job.ErrNotStepJob
	}
	st, _, ok := doc.Job.Steps.Find(stepID)
	if !ok {
		return nil, fmt.Errorf("%w: %s", job.ErrUnknownStep, stepID)
	}
	promptFile, err := promptFileText(doc.Job, st)
	if err != nil {
		return nil, err
	}
	ws, err := s.ws.Get(ctx, row.WorkspaceID)
	if err != nil {
		return nil, err
	}
	agent, opts, err := s.extractOpts(ctx, ws, row, req.Name)
	if err != nil {
		return nil, err
	}
	opts.StepID, opts.PromptFileText, opts.SourceText = stepID, promptFile, string(doc.Data)
	ex, err := doc.Job.ExtractStep(opts)
	if err != nil {
		return nil, err
	}
	dir := filepath.ToSlash(filepath.Join(job.Dir(agent.Name), req.Name))
	newPath := filepath.Join(ws.Path, filepath.FromSlash(dir), "JOB.md")
	name := agent.Name + "/" + req.Name
	newJob, err := extractedJob(ctx, newPath, name, ex.JobMarkdown)
	if err != nil {
		return nil, err
	}
	// The new file of the source is checked before any write.
	source, _, err := (job.StepEdit{Op: job.StepOpSet, Step: stepID, Set: ex.Set}).Apply(doc.Data)
	if err != nil {
		return nil, err
	}
	if err := s.ws.StepJobCheck(ctx, row, source, newJob); err != nil {
		return nil, err
	}
	written, err := s.writeExtracted(ctx, ws, dir, ex.JobMarkdown, newJob.Memory)
	if err != nil {
		return nil, err
	}
	out, err := s.extractWrite(ctx, ws, row, dir, written, source, req.IfMatch)
	if err != nil {
		return nil, err
	}
	return &stepExtractResult{
		// The index gives the new file its id: the hash is of the file as it is now.
		Job: name, Path: newPath, Hash: fileHash(newPath), Step: stepID, SourceHash: out.Write.AfterHash, ChangeID: out.ChangeID,
		Inputs:   append(job.Inputs{}, ex.Inputs...),
		Outputs:  append(job.Outputs{}, ex.Outputs...),
		Warnings: append(slices.Clone(ex.Warnings), "Undo puts back the step. The job "+req.Name+" stays."),
	}, nil
}

// promptFileText is the content of the prompt_file of a Prompt step, or ""
// when the step has none. A missing file is a *job.ExtractError.
func promptFileText(j *job.Job, st job.Step) (string, error) {
	if st.PromptFile == "" {
		return "", nil
	}
	b, err := os.ReadFile(j.ExpandPath(st.PromptFile))
	if errors.Is(err, os.ErrNotExist) {
		return "", &job.ExtractError{Message: "The prompt file " + st.PromptFile + " is missing."}
	}
	return string(b), err
}

// extractOpts is what ExtractStep needs to move a step of the job row into
// the job name: the agent that owns both, and the folders that tell the new
// job where the files of the source are.
func (s *Server) extractOpts(ctx context.Context, ws *workspaces.Workspace, row workspaces.JobRow, name string) (workspaces.JobRow, job.ExtractOpts, error) {
	agent, err := s.findAgentRow(ctx, row.WorkspaceID, job.OwnerOf(row.Name))
	if err != nil {
		return workspaces.JobRow{}, job.ExtractOpts{}, err
	}
	sourceRel, err := filepath.Rel(filepath.Join(ws.Path, job.Dir(agent.Name), name), filepath.Dir(row.Path))
	if err != nil {
		return workspaces.JobRow{}, job.ExtractOpts{}, err
	}
	opts := job.ExtractOpts{Name: name, SourceDirRel: filepath.ToSlash(sourceRel)}
	if kit := s.ws.OwnerKit(ctx, row.WorkspaceID, row.Name); kit != nil {
		opts.AgentWorkingDir = kit.WorkingDir
	}
	return agent, opts, nil
}

// extractedJob is the new job of an extraction, as the index names it. A
// caller that is not a person, the assistant, a remote client, or the mobile
// app cannot copy a connection that sends directly.
func extractedJob(ctx context.Context, path, name, md string) (*job.Job, error) {
	newJob, err := job.ParseBytes(path, []byte(md))
	if err != nil {
		return nil, err
	}
	newJob.Name = name
	a, ok := tools.ActorFrom(ctx)
	if person := !ok || a.Kind == "assistant" || a.Kind == tools.ActorRemote || a.Kind == tools.ActorMobile; !person {
		if slug, loosened := job.SendLoosened(nil, newJob.ConnectorSend); loosened {
			return nil, &extractForbiddenError{Message: "Only a person can set " + slug + " to send directly."}
		}
	}
	return newJob, nil
}

// writeExtracted writes the JOB.md of a new job into dir, a folder of the
// workspace, and seeds its MEMORY.md when the job has memory. It gives the
// paths that it wrote, relative to the workspace. A job that is there is
// errExtractExists.
func (s *Server) writeExtracted(ctx context.Context, ws *workspaces.Workspace, dir, md string, memory bool) ([]string, error) {
	rel := dir + "/JOB.md"
	if _, err := s.files.Stat(ctx, ws.Path, rel); err == nil {
		return nil, fmt.Errorf("%w: %s", errExtractExists, path.Base(dir))
	} else if !errors.Is(err, files.ErrNotFound) {
		return nil, err
	}
	if _, _, err := s.files.Write(ctx, ws.Path, rel, []byte(md), ""); err != nil {
		return nil, err
	}
	written := []string{rel}
	if m := dir + "/MEMORY.md"; memory {
		// A MEMORY.md that the folder had is not ours.
		if _, err := s.files.Stat(ctx, ws.Path, m); errors.Is(err, files.ErrNotFound) {
			s.seedMemory(ctx, ws, m)
			written = append(written, m)
		}
	}
	return written, nil
}

// extractWrite makes the index know the new job, then writes the source
// through writeSteps. The index comes first: the check of the Job steps of
// the source reads it. When one of the two fails, the files of the new job go
// away again.
func (s *Server) extractWrite(ctx context.Context, ws *workspaces.Workspace, row workspaces.JobRow, dir string, written []string, source []byte, ifMatch string) (stepWriteOutcome, error) {
	if err := s.ws.RebuildIndex(ctx, ws); err != nil {
		s.removeExtracted(ctx, ws, dir, written...)
		return stepWriteOutcome{}, err
	}
	out, err := s.writeSteps(ctx, row, job.StepEdit{Op: job.StepOpFile, Content: source},
		stepWriteOpts{IfMatch: ifMatch, Note: stepNoteFrom(ctx), Action: "step_extract"})
	if err != nil {
		s.removeExtracted(ctx, ws, dir, written...)
	}
	return out, err
}

// removeExtracted takes the files away that an extraction wrote, after its
// write of the source failed. An empty path is no file. The folder of the new
// job goes when it is empty, and the index reads the workspace again.
func (s *Server) removeExtracted(ctx context.Context, ws *workspaces.Workspace, dir string, rel ...string) {
	for _, path := range rel {
		if path != "" {
			if err := s.files.Delete(ctx, ws.Path, path, ""); err != nil && !errors.Is(err, files.ErrNotFound) {
				s.log.Warn("extract.remove_failed", "path", path, "err", err)
			}
		}
	}
	if n, err := s.countFiles(ctx, filepath.Join(ws.Path, filepath.FromSlash(dir))); err == nil && n == 0 {
		if _, err := s.files.DeleteDir(ctx, ws.Path, dir); err != nil {
			s.log.Warn("extract.remove_failed", "path", dir, "err", err)
		}
	}
	if err := s.ws.RebuildIndex(ctx, ws); err != nil {
		s.log.Warn("extract.reindex_failed", "err", err)
	}
}
