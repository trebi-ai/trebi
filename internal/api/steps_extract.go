package api

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"os"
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
	st, _, ok := doc.Job.Steps.Get(stepID)
	if !ok {
		return nil, fmt.Errorf("%w: %s", job.ErrUnknownStep, stepID)
	}
	promptFile := ""
	if st.PromptFile != "" {
		b, err := os.ReadFile(doc.Job.ExpandPath(st.PromptFile))
		if errors.Is(err, os.ErrNotExist) {
			return nil, &job.ExtractError{Message: "The prompt file " + st.PromptFile + " is missing."}
		} else if err != nil {
			return nil, err
		}
		promptFile = string(b)
	}
	ws, err := s.ws.Get(ctx, row.WorkspaceID)
	if err != nil {
		return nil, err
	}
	agent, err := s.findAgentRow(ctx, row.WorkspaceID, job.OwnerOf(row.Name))
	if err != nil {
		return nil, err
	}
	dir := filepath.ToSlash(filepath.Join(job.Dir(agent.Name), req.Name))
	newPath := filepath.Join(ws.Path, filepath.FromSlash(dir))
	sourceRel, err := filepath.Rel(newPath, filepath.Dir(row.Path))
	if err != nil {
		return nil, err
	}
	agentWorkingDir := ""
	if kit := s.ws.OwnerKit(ctx, row.WorkspaceID, row.Name); kit != nil {
		agentWorkingDir = kit.WorkingDir
	}
	ex, err := doc.Job.ExtractStep(job.ExtractOpts{
		StepID: stepID, Name: req.Name, PromptFileText: promptFile, SourceText: string(doc.Data),
		SourceDirRel: filepath.ToSlash(sourceRel), AgentWorkingDir: agentWorkingDir,
	})
	if err != nil {
		return nil, err
	}
	if _, err := s.files.Stat(ctx, ws.Path, dir+"/JOB.md"); err == nil {
		return nil, fmt.Errorf("%w: %s", errExtractExists, req.Name)
	} else if !errors.Is(err, files.ErrNotFound) {
		return nil, err
	}
	newJob, err := job.ParseBytes(newPath, []byte(ex.JobMarkdown))
	if err != nil {
		return nil, err
	}
	newJob.Name = agent.Name + "/" + req.Name
	// Only a person, the assistant, a remote client, or the mobile app copies
	// a connection that sends directly.
	if a, ok := tools.ActorFrom(ctx); ok && a.Kind != "assistant" && a.Kind != tools.ActorRemote && a.Kind != tools.ActorMobile {
		if slug, loosened := job.SendLoosened(nil, newJob.ConnectorSend); loosened {
			return nil, &extractForbiddenError{Message: "Only a person can set " + slug + " to send directly."}
		}
	}
	// The new file of the source is checked before any write.
	d, err := job.ParseStepsDoc(doc.Data)
	if err != nil {
		return nil, err
	}
	if _, err := d.Set(stepID, ex.Set); err != nil {
		return nil, err
	}
	source, err := d.Bytes()
	if err != nil {
		return nil, err
	}
	if err := s.ws.StepJobCheck(ctx, row, source, newJob); err != nil {
		return nil, err
	}
	rel := dir + "/JOB.md"
	if _, _, err := s.files.Write(ctx, ws.Path, rel, []byte(ex.JobMarkdown), ""); err != nil {
		return nil, err
	}
	memory := ""
	if newJob.Memory {
		memory = dir + "/MEMORY.md"
		// A MEMORY.md that the folder had is not ours.
		if _, err := s.files.Stat(ctx, ws.Path, memory); err == nil {
			memory = ""
		} else {
			s.seedMemory(ctx, ws, memory)
		}
	}
	// The index must know the new job before the edit of the source: the
	// check of the Job steps of that edit reads the index.
	if err := s.ws.RebuildIndex(ctx, ws); err != nil {
		s.removeExtracted(ctx, ws, dir, rel, memory)
		return nil, err
	}
	out, werr := s.writeSteps(ctx, row, job.StepEdit{Op: job.StepOpFile, Content: source},
		stepWriteOpts{IfMatch: req.IfMatch, Note: stepNoteFrom(ctx), Action: "step_extract"})
	if werr != nil {
		s.removeExtracted(ctx, ws, dir, rel, memory)
		return nil, werr
	}
	return &stepExtractResult{
		// The index gives the new file its id: the hash is of the file as it is now.
		Job: newJob.Name, Path: filepath.Join(newPath, "JOB.md"), Hash: fileHash(filepath.Join(newPath, "JOB.md")), Step: stepID, SourceHash: out.Write.AfterHash, ChangeID: out.ChangeID,
		Inputs:   append(job.Inputs{}, ex.Inputs...),
		Outputs:  append(job.Outputs{}, ex.Outputs...),
		Warnings: append(slices.Clone(ex.Warnings), "Undo puts back the step. The job "+req.Name+" stays."),
	}, nil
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
