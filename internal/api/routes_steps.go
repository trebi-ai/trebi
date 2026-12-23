package api

import (
	"cmp"
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"os"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/trebi-ai/trebi/internal/job"
	"github.com/trebi-ai/trebi/internal/jobchanges"
	"github.com/trebi-ai/trebi/internal/runs"
	"github.com/trebi-ai/trebi/internal/tools"
	"github.com/trebi-ai/trebi/internal/workspaces"
)

// The steps of a job that runs steps: the steps of its file, and the steps
// and tries of its runs.
func (s *Server) routeSteps(mux *http.ServeMux) {
	mux.HandleFunc("GET /v1/jobs/{name}/steps", s.handleJobStepsList)
	mux.HandleFunc("POST /v1/jobs/{name}/steps", s.handleJobStepAdd)
	mux.HandleFunc("GET /v1/jobs/{name}/steps/{id}", s.handleJobStepGet)
	mux.HandleFunc("PATCH /v1/jobs/{name}/steps/{id}", s.handleJobStepSet)
	mux.HandleFunc("DELETE /v1/jobs/{name}/steps/{id}", s.handleJobStepDelete)
	mux.HandleFunc("POST /v1/jobs/{name}/steps/{id}/move", s.handleJobStepMove)
	mux.HandleFunc("GET /v1/runs/{id}/steps", s.handleRunSteps)
	mux.HandleFunc("GET /v1/runs/{id}/steps/{step}/log", s.handleRunStepLog)
}

// stepWriteOpts holds the guards and the labels of a write to the steps.
type stepWriteOpts struct {
	IfMatch string
	// Note is why the steps changed. Action names the change (T3b keeps it).
	Note, Action string
}

// stepWriteOutcome is the reply of a write to the steps. ChangeID is the
// change record of the write (T3b).
type stepWriteOutcome struct {
	Write    workspaces.StepsWrite
	ChangeID string
}

// stepWriteResult is the JSON of a write to the steps.
type stepWriteResult struct {
	Job      string        `json:"job"`
	Step     string        `json:"step"`
	Action   string        `json:"action"`
	Changed  []string      `json:"changed"`
	Index    int           `json:"index"`
	Hash     string        `json:"hash"`
	Issues   job.IssueList `json:"issues"`
	ChangeID string        `json:"change_id"`
	Undo     any           `json:"undo"`
}

// stepAddRequest is the body of POST /v1/jobs/{name}/steps.
type stepAddRequest struct {
	Definition map[string]any `json:"definition"`
	After      string         `json:"after"`
	Before     string         `json:"before"`
	To         string         `json:"to"`
	Note       string         `json:"note"`
}

// stepMoveRequest is the body of the move route and of a step set.
type stepMoveRequest struct {
	Set                     map[string]any `json:"set"`
	After, Before, To, Note string
}

// runHelp is the run that answers the help message about the failure of
// a run: the run of the owner agent.
type runHelp struct {
	RunID      string         `json:"run_id"`
	Agent      string         `json:"agent"`
	Status     runs.Status    `json:"status"`
	EndReason  runs.EndReason `json:"end_reason"`
	DurationMS int64          `json:"duration_ms"`
	CostUSD    float64        `json:"cost_usd"`
	Text       string         `json:"text"`
}

// stepLog is one log file of a try of a step.
type stepLog struct {
	text  string
	try   int // the try of the file; 0 for a copied step
	tries int
	live  bool
}

// stepJob resolves the job of a step route and reads its file. A job that
// runs a prompt gives 409.
func (s *Server) stepJob(w http.ResponseWriter, r *http.Request) (workspaces.JobRow, indexedDoc, bool) {
	row, ok := s.resolveJob(w, r, r.PathValue("name"))
	if !ok {
		return row, indexedDoc{}, false
	}
	doc, err := s.readIndexedDoc(r.Context(), row)
	if err != nil {
		writeErr(w, http.StatusInternalServerError, "internal", err.Error())
		return row, indexedDoc{}, false
	}
	if doc.Job.ParseError != "" {
		writeErr(w, http.StatusConflict, "conflict", "job "+row.Name+" has an error in its file: "+doc.Job.ParseError)
		return row, indexedDoc{}, false
	}
	if !doc.Job.IsSteps() {
		writeErr(w, http.StatusConflict, "conflict", "job "+row.Name+" runs a prompt; it has no steps")
		return row, indexedDoc{}, false
	}
	return row, doc, true
}

// requireStepScope passes a person, the assistant of the workspace, and an
// agent run on a job of its agent.
func (s *Server) requireStepScope(w http.ResponseWriter, r *http.Request, row workspaces.JobRow) bool {
	return s.requireAgentJobScope(w, r, row) && s.assistantScoped(w, r, row.WorkspaceID)
}

// writeSteps is the one write path of each step write (D5): the step
// routes, PUT and PATCH of a step job, and the extract of T2d. It checks no
// scope: each handler checks the scope before it calls. It writes no HTTP
// answer.
func (s *Server) writeSteps(ctx context.Context, row workspaces.JobRow, edit job.StepEdit, o stepWriteOpts) (stepWriteOutcome, error) {
	w, err := s.ws.EditSteps(ctx, row, edit, o.IfMatch)
	if err != nil {
		return stepWriteOutcome{Write: w}, err
	}
	s.log.Debug("job.updated", "job", w.Job, "action", o.Action, "step", w.Step, "note", o.Note)
	return stepWriteOutcome{Write: w, ChangeID: s.recordChange(ctx, row, w, o)}, nil
}

// recordChange keeps the change record of a write that an agent or the
// assistant made. A person makes no record. A record that fails is logged: the
// write stays, and the id is "".
func (s *Server) recordChange(ctx context.Context, row workspaces.JobRow, wr workspaces.StepsWrite, o stepWriteOpts) string {
	author, trigger, ok := s.changeAuthor(ctx)
	if !ok {
		return ""
	}
	c, err := s.changes.Record(ctx, jobchanges.RecordOpts{
		WorkspaceID: row.WorkspaceID, JobID: row.ID, Job: row.Name, Path: wr.Rel, Author: author, TriggerRunID: trigger,
		Action: o.Action, StepIDs: wr.Steps, Keys: wr.Changed, Note: o.Note,
		Before: wr.Before, After: wr.After, BeforeHash: wr.BeforeHash, AfterHash: wr.AfterHash,
	})
	if err != nil {
		if !errors.Is(err, jobchanges.ErrNoChange) {
			s.log.Warn("jobchanges.record_failed", "job", row.Name, "action", o.Action, "err", err)
		}
		return ""
	}
	return c.ID
}

// changeAuthor is the author of a change record for the caller, with the
// failed run that woke the caller. ok is false for a person: on this machine,
// and on a phone. A remote client is recorded as the assistant.
func (s *Server) changeAuthor(ctx context.Context) (jobchanges.Author, string, bool) {
	a, ok := tools.ActorFrom(ctx)
	if !ok || a.Kind == tools.ActorMobile {
		return jobchanges.Author{}, "", false
	}
	switch a.Kind {
	case "assistant":
		return jobchanges.Author{Kind: jobchanges.AuthorAssistant, Name: "assistant", ConversationID: a.Conversation}, "", true
	case tools.ActorRemote, tools.ActorAppChat:
		return jobchanges.Author{Kind: jobchanges.AuthorAssistant, Name: a.Name, ConversationID: a.Conversation}, "", true
	}
	author := jobchanges.Author{Kind: jobchanges.AuthorAgent, Name: a.Job, RunID: a.RunID}
	if scope, ok := scopeFrom(ctx); ok {
		author.Name, author.Agent, author.AgentID = scope.agent, scope.agent, scope.agentID
	}
	if a.RunID == "" {
		return author, "", true
	}
	run, err := s.runs.Get(ctx, a.RunID)
	if err != nil || run.QueueID == "" {
		return author, "", true
	}
	trigger, err := s.runs.FailedRunForQueue(ctx, run.QueueID)
	if err != nil {
		s.log.Warn("jobchanges.trigger_run_failed", "run", a.RunID, "err", err)
	}
	return author, trigger, true
}

// writeStepsErr maps an error of a write to the steps to its status.
func writeStepsErr(w http.ResponseWriter, row workspaces.JobRow, err error) {
	var check *workspaces.StepsCheckError
	switch {
	case errors.As(err, &check):
		writeErrDetails(w, http.StatusBadRequest, "validation", check.Error(), map[string]any{"issues": check.Issues})
	case errors.Is(err, workspaces.ErrPrecondition):
		writeErr(w, http.StatusPreconditionFailed, "precondition_failed", "If-Match mismatch; current hash: "+fileHash(row.Path))
	case errors.Is(err, job.ErrNotStepJob), errors.Is(err, job.ErrStepExists):
		writeErr(w, http.StatusConflict, "conflict", err.Error())
	case errors.Is(err, job.ErrUnknownStep):
		writeErr(w, http.StatusNotFound, "not_found", "step "+strings.TrimPrefix(err.Error(), job.ErrUnknownStep.Error()+": ")+" not found")
	case errors.Is(err, job.ErrStepEdit):
		writeErr(w, http.StatusBadRequest, "validation", err.Error())
	case errors.Is(err, workspaces.ErrLinkedJob):
		writeErr(w, http.StatusConflict, "conflict", "job "+row.Name+" follows template "+row.TemplateRef+"; unlink it first")
	default:
		writeErr(w, http.StatusInternalServerError, "internal", err.Error())
	}
}

// fileHash is the content hash of the file at path, or "".
func fileHash(path string) string {
	data, err := os.ReadFile(path)
	if err != nil {
		return ""
	}
	return job.ContentHash(data)
}

// writeStepResult answers a write to the steps. The new hash is the ETag.
func writeStepResult(w http.ResponseWriter, code int, o stepWriteOutcome, action string) {
	var undo any
	setETagHash(w, o.Write.AfterHash)
	if o.Write.Changed == nil {
		o.Write.Changed = []string{}
	}
	if o.Write.Issues == nil {
		o.Write.Issues = job.IssueList{}
	}
	if o.ChangeID != "" {
		// The command that takes the change back.
		undo = "job.step_undo {name: " + o.Write.Job + ", change: " + o.ChangeID + "}"
	}
	writeJSON(w, code, stepWriteResult{
		Job: o.Write.Job, Step: o.Write.Step, Action: action, Changed: o.Write.Changed, Index: o.Write.Index,
		Hash: o.Write.AfterHash, Issues: o.Write.Issues, ChangeID: o.ChangeID, Undo: undo,
	})
}

// decodeStepBody reads the body of a step write. An empty body is no error.
func decodeStepBody(w http.ResponseWriter, r *http.Request, body any) bool {
	if err := json.NewDecoder(r.Body).Decode(body); err != nil && !errors.Is(err, io.EOF) {
		writeErr(w, http.StatusBadRequest, "validation", err.Error())
		return false
	}
	return true
}

// fillJobAgents sets job_agent of each job step: the owner agent of the
// called job.
func (s *Server) fillJobAgents(ctx context.Context, wsID, caller string, steps []job.StepView) {
	for i := range steps {
		if steps[i].Job == "" {
			continue
		}
		if row := s.calledJob(ctx, wsID, caller, steps[i].Job); row != nil {
			steps[i].JobAgent = row.OwnerName
		}
	}
}

// calledJob finds the job that a job step calls: by its name in the
// workspace, or under the agent of the calling job. It gives nil when no
// job has the name.
func (s *Server) calledJob(ctx context.Context, wsID, caller, name string) *workspaces.JobRow {
	for _, ref := range []string{name, job.OwnerOf(caller) + "/" + name} {
		if row, err := s.ws.JobByName(ctx, wsID, ref); err == nil {
			return row
		}
	}
	return nil
}

// stepIssues keeps the issues of the steps block.
func stepIssues(issues job.IssueList) job.IssueList {
	out := job.IssueList{}
	for _, is := range issues {
		if strings.HasPrefix(is.Path, "steps") {
			out = append(out, is)
		}
	}
	return out
}

// stepPos is the position in the body of a step write.
func (b stepMoveRequest) stepPos() job.StepPos {
	return job.StepPos{After: b.After, Before: b.Before, To: b.To}
}

func (s *Server) handleJobStepsList(w http.ResponseWriter, r *http.Request) {
	row, doc, ok := s.stepJob(w, r)
	if !ok {
		return
	}
	steps := doc.Job.StepViews()
	s.fillJobAgents(r.Context(), row.WorkspaceID, row.Name, steps)
	s.fillStepChanges(r.Context(), row, steps)
	issues := stepIssues(s.jobIssues(r.Context(), row.WorkspaceID, row.Name, doc.Job))
	changes, _, err := s.changes.List(r.Context(), jobchanges.ListOpts{JobID: row.ID})
	if err != nil {
		writeErr(w, http.StatusInternalServerError, "internal", err.Error())
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{
		"job": row.Name, "workspace": row.WorkspaceID, "hash": doc.Hash, "steps": steps, "issues": issues, "open_changes": changes,
	})
}

func (s *Server) handleJobStepGet(w http.ResponseWriter, r *http.Request) {
	row, doc, ok := s.stepJob(w, r)
	if !ok {
		return
	}
	steps := doc.Job.StepViews()
	if i := slices.IndexFunc(steps, func(v job.StepView) bool { return v.ID == r.PathValue("id") }); i >= 0 {
		s.fillJobAgents(r.Context(), row.WorkspaceID, row.Name, steps)
		s.fillStepChanges(r.Context(), row, steps[i:i+1])
		writeJSON(w, http.StatusOK, steps[i])
		return
	}
	writeErr(w, http.StatusNotFound, "not_found", "step "+r.PathValue("id")+" not found")
}

// fillStepChanges sets changed_by of each step: the newest open change of the
// job that names it.
func (s *Server) fillStepChanges(ctx context.Context, row workspaces.JobRow, steps []job.StepView) {
	byStep, err := s.changes.OpenByStep(ctx, row.ID)
	if err != nil {
		s.log.Warn("jobchanges.open_by_step_failed", "job", row.Name, "err", err)
		return
	}
	for i := range steps {
		if c, ok := byStep[steps[i].ID]; ok {
			steps[i].ChangedBy = &job.StepChange{ChangeID: c.ID, AuthorKind: c.Author.Kind, AuthorName: c.Author.Name, At: c.CreatedAt}
		}
	}
}

func (s *Server) handleJobStepAdd(w http.ResponseWriter, r *http.Request) {
	row, _, ok := s.stepJob(w, r)
	if !ok || !s.requireStepScope(w, r, row) {
		return
	}
	var body stepAddRequest
	if !decodeStepBody(w, r, &body) {
		return
	}
	if len(body.Definition) == 0 {
		writeErr(w, http.StatusBadRequest, "validation", "definition is required")
		return
	}
	pos := job.StepPos{After: body.After, Before: body.Before, To: body.To}
	out, err := s.writeSteps(r.Context(), row, job.StepEdit{Op: job.StepOpAdd, Definition: body.Definition, Pos: pos},
		stepWriteOpts{IfMatch: ifMatchHeader(r), Note: body.Note, Action: "step_add"})
	if err != nil {
		writeStepsErr(w, row, err)
		return
	}
	writeStepResult(w, http.StatusCreated, out, "step_add")
}

func (s *Server) handleJobStepSet(w http.ResponseWriter, r *http.Request) {
	row, _, ok := s.stepJob(w, r)
	if !ok || !s.requireStepScope(w, r, row) {
		return
	}
	var body stepMoveRequest
	if !decodeStepBody(w, r, &body) {
		return
	}
	if len(body.Set) == 0 {
		writeErr(w, http.StatusBadRequest, "validation", "set is required")
		return
	}
	out, err := s.writeSteps(r.Context(), row, job.StepEdit{Op: job.StepOpSet, Step: r.PathValue("id"), Set: body.Set},
		stepWriteOpts{IfMatch: ifMatchHeader(r), Note: body.Note, Action: "step_set"})
	if err != nil {
		writeStepsErr(w, row, err)
		return
	}
	writeStepResult(w, http.StatusOK, out, "step_set")
}

func (s *Server) handleJobStepDelete(w http.ResponseWriter, r *http.Request) {
	row, _, ok := s.stepJob(w, r)
	if !ok || !s.requireStepScope(w, r, row) {
		return
	}
	// A person and the assistant confirm. A run passes with no confirm.
	if !confirmed(r) && !inRun(r) {
		writeConfirmRequired(w, "removes step "+r.PathValue("id")+" from job "+row.Name)
		return
	}
	out, err := s.writeSteps(r.Context(), row, job.StepEdit{Op: job.StepOpRemove, Step: r.PathValue("id")},
		stepWriteOpts{IfMatch: ifMatchHeader(r), Note: r.URL.Query().Get("note"), Action: "step_remove"})
	if err != nil {
		writeStepsErr(w, row, err)
		return
	}
	writeStepResult(w, http.StatusOK, out, "step_remove")
}

func (s *Server) handleJobStepMove(w http.ResponseWriter, r *http.Request) {
	row, _, ok := s.stepJob(w, r)
	if !ok || !s.requireStepScope(w, r, row) {
		return
	}
	var body stepMoveRequest
	if !decodeStepBody(w, r, &body) {
		return
	}
	if pos := body.stepPos(); pos.Validate() != nil || pos == (job.StepPos{}) {
		writeErr(w, http.StatusBadRequest, "validation", "give one of after, before, or to")
		return
	}
	out, err := s.writeSteps(r.Context(), row, job.StepEdit{Op: job.StepOpMove, Step: r.PathValue("id"), Pos: body.stepPos()},
		stepWriteOpts{IfMatch: ifMatchHeader(r), Note: body.Note, Action: "step_move"})
	if err != nil {
		writeStepsErr(w, row, err)
		return
	}
	writeStepResult(w, http.StatusOK, out, "step_move")
}

// handleJobStepsSubtree routes the steps tails of an owned job name, which
// the single-segment {name} patterns cannot match. parts follows "steps".
func (s *Server) handleJobStepsSubtree(w http.ResponseWriter, r *http.Request, parts []string) {
	if len(parts) > 1 {
		r.SetPathValue("id", parts[1])
	}
	switch {
	case len(parts) == 1 && r.Method == http.MethodGet:
		s.handleJobStepsList(w, r)
	case len(parts) == 1 && r.Method == http.MethodPost:
		s.handleJobStepAdd(w, r)
	case len(parts) == 2 && r.Method == http.MethodGet:
		s.handleJobStepGet(w, r)
	case len(parts) == 2 && r.Method == http.MethodPatch:
		s.handleJobStepSet(w, r)
	case len(parts) == 2 && r.Method == http.MethodDelete:
		s.handleJobStepDelete(w, r)
	case len(parts) == 3 && parts[2] == "move" && r.Method == http.MethodPost:
		s.handleJobStepMove(w, r)
	default:
		writeErr(w, http.StatusNotFound, "not_found", "job route not found")
	}
}

func (s *Server) handleRunSteps(w http.ResponseWriter, r *http.Request) {
	if !s.requireRunCovered(w, r, r.PathValue("id")) {
		return
	}
	ctx := r.Context()
	run, err := s.runs.Get(ctx, r.PathValue("id"))
	if err != nil {
		writeErr(w, http.StatusNotFound, "not_found", "run not found")
		return
	}
	views, err := s.runs.StepViews(ctx, run)
	if err != nil {
		writeErr(w, http.StatusInternalServerError, "internal", err.Error())
		return
	}
	// A run of a prompt job has no plan and no row. An agent job that a
	// when: gate skipped has the row of the gate.
	_, perr := s.runs.RunStepPlan(ctx, run.ID)
	if perr != nil && !errors.Is(perr, sql.ErrNoRows) {
		writeErr(w, http.StatusInternalServerError, "internal", perr.Error())
		return
	}
	if perr != nil && len(views) == 0 {
		writeErr(w, http.StatusConflict, "conflict", "run "+run.ID+" has no steps")
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{
		"run_id": run.ID, "runtime": run.Runtime, "steps": views, "help": s.helpRun(ctx, run.ID),
	})
}

// helpRun reads the run that answers the help message about the failure of
// runID. It gives nil when the failure woke no agent, or when that run did
// not start.
func (s *Server) helpRun(ctx context.Context, runID string) *runHelp {
	id, err := s.runs.HelpRunID(ctx, runID)
	if err != nil || id == "" {
		return nil
	}
	help, err := s.runs.Get(ctx, id)
	if err != nil {
		return nil
	}
	h := &runHelp{RunID: help.ID, Status: help.Status, EndReason: help.EndReason, DurationMS: help.DurationMS, CostUSD: help.Tokens.CostUSD}
	if row, err := s.ws.JobByID(ctx, help.JobID); err == nil {
		h.Agent = row.Name
	}
	if help.ConversationID != "" && s.conv != nil {
		if m, err := s.conv.LastAssistantTurn(ctx, help.ConversationID, help.ID); err == nil && m != nil {
			h.Text = m.Text
		}
	}
	return h
}

func (s *Server) handleRunStepLog(w http.ResponseWriter, r *http.Request) {
	if !s.requireRunCovered(w, r, r.PathValue("id")) {
		return
	}
	id, step := r.PathValue("id"), r.PathValue("step")
	q := r.URL.Query()
	stdout := q.Get("stream") == "stdout"
	try, err := strconv.Atoi(cmp.Or(q.Get("try"), "0"))
	if err != nil || try < 0 || (q.Get("stream") != "" && !stdout && q.Get("stream") != "log") {
		writeErr(w, http.StatusBadRequest, "validation", "use try <number>, and stream log or stdout")
		return
	}
	run, err := s.runs.Get(r.Context(), id)
	if err != nil {
		writeErr(w, http.StatusNotFound, "not_found", "run not found")
		return
	}
	if plan, _ := s.runs.RunStepPlan(r.Context(), id); plan != nil {
		if _, _, ok := plan.Steps.Get(step); !ok {
			writeErr(w, http.StatusNotFound, "not_found", "step "+step+" not found")
			return
		}
	}
	read := func(try int) (stepLog, error) { return s.stepLogText(r.Context(), id, step, try, stdout) }
	if q.Get("follow") == "1" {
		s.followStepLog(w, r, stdout, read, try)
		return
	}
	lg, err := read(try)
	if err == nil && lg.text == "" && run.PrunedAt != nil {
		writeErr(w, http.StatusGone, "pruned", "the details of this run were removed: its job keeps only its newest runs (keep_runs)")
		return
	}
	s.writeStepLog(w, r, id, step, stdout, lg, err)
}

// writeStepLog answers one page of a step log, or its error.
func (s *Server) writeStepLog(w http.ResponseWriter, r *http.Request, id, step string, stdout bool, lg stepLog, err error) {
	switch {
	case errors.Is(err, sql.ErrNoRows):
		writeErr(w, http.StatusNotFound, "not_found", "step "+step+" did not run")
	case err != nil:
		writeErr(w, http.StatusInternalServerError, "internal", err.Error())
	case lg.text == "":
		s.writeGoneLog(w, r, id)
		return
	}
	stream, text, offset := "log", lg.text, 0
	if stdout {
		stream = "stdout"
	}
	if beforeQ := r.URL.Query().Get("before"); beforeQ != "" {
		before, aerr := strconv.Atoi(beforeQ)
		if aerr != nil {
			writeErr(w, http.StatusBadRequest, "validation", "before must be an integer")
			return
		}
		n, _ := strconv.Atoi(r.URL.Query().Get("n"))
		chunk, at, _ := sliceLogLines(text, before, n)
		text, offset = strings.Join(chunk, "\n"), at
	}
	writeJSON(w, http.StatusOK, map[string]any{
		"log": text, "source": "file", "stream": stream, "offset": offset, "total": len(lastLogLines(lg.text, 0)),
		"step": step, "try": lg.try, "tries": lg.tries,
	})
}

// writeGoneLog answers 410 for a pruned run, else 404.
func (s *Server) writeGoneLog(w http.ResponseWriter, r *http.Request, id string) {
	if run, err := s.runs.Get(r.Context(), id); err == nil && run.PrunedAt != nil {
		writeErr(w, http.StatusGone, "pruned", "the details of this run were removed: its job keeps only its newest runs (keep_runs)")
		return
	}
	writeErr(w, http.StatusNotFound, "not_found", "log not found")
}

// stepLogText reads the file of one try of a step: its log, or its printed
// output. try 0 is the newest try. A copied step reads the file of the run
// it copies. A step with no try gives sql.ErrNoRows.
func (s *Server) stepLogText(ctx context.Context, runID, step string, try int, stdout bool) (stepLog, error) {
	rows, err := s.runs.RunSteps(ctx, runID)
	if err != nil {
		return stepLog{}, err
	}
	lg, fileRun, fileTry, found := stepLog{}, runID, 0, false
	for i := range rows {
		row := &rows[i]
		if row.StepID != step {
			continue
		}
		lg.tries++
		// try 0 is the newest try; the rows come in the order of their tries.
		if try > 0 && row.Try != try || try == 0 && row.Try < lg.try {
			continue
		}
		found, lg.try, fileRun, fileTry = true, row.Try, runID, row.Try
		if row.CopiedFrom != "" {
			fileRun, fileTry = row.CopiedFrom, 0
		}
	}
	if !found {
		return lg, sql.ErrNoRows
	}
	read := s.runs.StepLog
	if stdout {
		read = s.runs.StepStdout
	}
	path, live, err := read(ctx, fileRun, step, fileTry)
	if err != nil {
		return lg, err
	}
	data, err := os.ReadFile(path)
	if err != nil && !errors.Is(err, os.ErrNotExist) {
		return lg, err
	}
	lg.text, lg.live = string(data), live
	return lg, nil
}

// followStepLog streams a step log as SSE: a ready frame with the offset,
// then each new line. Without a try, a newer try sends a try frame and its
// file streams from its first line. The stream ends two ticks after the
// step has no live try and the run is not live.
func (s *Server) followStepLog(w http.ResponseWriter, r *http.Request, stdout bool, read func(int) (stepLog, error), try int) {
	lg, err := read(try)
	if err != nil || lg.text == "" {
		s.writeStepLog(w, r, r.PathValue("id"), r.PathValue("step"), stdout, lg, err)
		return
	}
	flusher, _ := w.(http.Flusher)
	flush := func() {
		if flusher != nil {
			flusher.Flush()
		}
	}
	// Headers must go out before the first line, or a proxy times out.
	w.Header().Set("Content-Type", "text/event-stream")
	w.Header().Set("Cache-Control", "no-cache")
	w.Header().Set("X-Accel-Buffering", "no")
	w.WriteHeader(http.StatusOK)

	cur, prev := lg.try, lg.text
	total := len(lastLogLines(lg.text, 0))
	snap := lastLogLines(lg.text, runLogFollowLines)
	fmt.Fprintf(w, "event: ready\ndata: {\"offset\":%d,\"total\":%d,\"try\":%d}\n\n", max(total-len(snap), 0), total, cur)
	flush()
	writeSSELogLines(w, flush, snap)
	t := time.NewTicker(runLogFollowInterval)
	defer t.Stop()
	idle := 0
	for {
		select {
		case <-r.Context().Done():
			return
		case <-t.C:
			if try == 0 {
				if next, err := read(0); err == nil && next.try != cur {
					cur, prev = next.try, ""
					fmt.Fprintf(w, "event: try\ndata: {\"try\":%d}\n\n", cur)
					flush()
				}
			}
			lg, err := read(cur)
			if err != nil {
				return
			}
			if extra := logSuffixLines(prev, lg.text); len(extra) > 0 {
				writeSSELogLines(w, flush, extra)
			}
			prev = lg.text
			if lg.live || s.runLogLive(r.Context(), r.PathValue("id")) {
				idle = 0
				continue
			}
			if idle++; idle >= 2 {
				return
			}
		}
	}
}
