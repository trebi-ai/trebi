package api

import (
	"cmp"
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"maps"
	"net/http"
	"os"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/trebi-ai/trebi/internal/connectors/manifest"
	"github.com/trebi-ai/trebi/internal/dispatch"
	"github.com/trebi-ai/trebi/internal/job"
	"github.com/trebi-ai/trebi/internal/jobchanges"
	"github.com/trebi-ai/trebi/internal/runs"
	"github.com/trebi-ai/trebi/internal/tools"
	"github.com/trebi-ai/trebi/internal/workspaces"
)

// The steps of a job that runs steps: the steps of its file, the steps
// and tries of its runs, and a test of one step.
func (s *Server) routeSteps(mux *http.ServeMux) {
	mux.HandleFunc("GET /v1/jobs/{name}/steps", s.handleJobStepsList)
	mux.HandleFunc("POST /v1/jobs/{name}/steps", s.handleJobStepAdd)
	mux.HandleFunc("GET /v1/jobs/{name}/steps/{id}", s.handleJobStepGet)
	mux.HandleFunc("PATCH /v1/jobs/{name}/steps/{id}", s.handleJobStepSet)
	mux.HandleFunc("DELETE /v1/jobs/{name}/steps/{id}", s.handleJobStepDelete)
	mux.HandleFunc("POST /v1/jobs/{name}/steps/{id}/move", s.handleJobStepMove)
	mux.HandleFunc("POST /v1/jobs/{name}/steps/{id}/extract", s.handleJobStepExtract)
	mux.HandleFunc("POST /v1/jobs/{name}/steps/{id}/test", s.handleJobStepTest)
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
	In         string         `json:"in"`
	Note       string         `json:"note"`
}

// stepMoveRequest is the body of the move route and of a step set.
type stepMoveRequest struct {
	Set                         map[string]any `json:"set"`
	After, Before, To, In, Note string
}

// stepTestRequest is the body of POST /v1/jobs/{name}/steps/{id}/test. The
// inputs of the step come from the typed values, from the rows of a past
// run (from_run), or from the steps before it (run_earlier). show prints
// what the step starts with and runs nothing. item chooses the item of
// from_run for a step of a loop. The workspace that resolves the job name rides
// the query, as on each step route.
type stepTestRequest struct {
	Workspace  string         `json:"workspace"`
	Inputs     map[string]any `json:"inputs"`
	FromRun    string         `json:"from_run"`
	Item       int            `json:"item"`
	RunEarlier bool           `json:"run_earlier"`
	Show       bool           `json:"show"`
	WaitMS     int            `json:"wait_ms"`
}

// stepTestMaxWaitMS is the longest wait of a step test.
const stepTestMaxWaitMS = 60_000

// stepTestResult is the reply of a step test that started a run.
type stepTestResult struct {
	Run  json.RawMessage `json:"run"`
	Step string          `json:"step"`
	Show bool            `json:"show"`
}

// stepPreviewView is the reply of the show mode of a step test: what a try
// of the step starts with. It holds the names of secrets, never a value.
type stepPreviewView struct {
	Show       bool            `json:"show"`
	Step       string          `json:"step"`
	Type       job.StepType    `json:"type"`
	Command    string          `json:"command"`
	Stdin      json.RawMessage `json:"stdin"`
	Prompt     string          `json:"prompt"`
	Job        string          `json:"job"`
	Inputs     map[string]any  `json:"inputs"`
	Env        []string        `json:"env"`
	WorkingDir string          `json:"working_dir"`
	If         string          `json:"if"`
	IfResult   *bool           `json:"if_result"`
	Missing    []string        `json:"missing"`
	// Of an action step. The state is empty when the action is not known.
	Connection  string           `json:"connection,omitempty"`
	Action      string           `json:"action,omitempty"`
	ActionLabel string           `json:"action_label,omitempty"`
	ReadOnly    bool             `json:"readonly,omitempty"`
	State       manifest.OpState `json:"state,omitempty"`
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
		s.fillJobAgents(ctx, wsID, caller, steps[i].Steps)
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
	return job.StepPos{After: b.After, Before: b.Before, To: b.To, In: b.In}
}

func (s *Server) handleJobStepsList(w http.ResponseWriter, r *http.Request) {
	row, doc, ok := s.stepJob(w, r)
	if !ok {
		return
	}
	steps := doc.Job.StepViews()
	s.fillJobAgents(r.Context(), row.WorkspaceID, row.Name, steps)
	s.fillStepChanges(r.Context(), row, steps)
	issues := stepIssues(s.jobIssues(r.Context(), row.WorkspaceID, row.Name, doc.Job, false))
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
	st, loop, found := doc.Job.Steps.Find(r.PathValue("id"))
	if !found {
		writeErr(w, http.StatusNotFound, "not_found", "step "+r.PathValue("id")+" not found")
		return
	}
	steps := doc.Job.StepViews()
	if loop.ID != "" {
		_, i, _ := doc.Job.Steps.Get(loop.ID)
		steps = steps[i].Steps
	}
	i := slices.IndexFunc(steps, func(v job.StepView) bool { return v.ID == st.ID })
	s.fillJobAgents(r.Context(), row.WorkspaceID, row.Name, steps[i:i+1])
	s.fillStepChanges(r.Context(), row, steps[i:i+1])
	var err error
	if steps[i].Tested, err = s.runs.TestedOutputs(r.Context(), row.ID, st); err != nil {
		s.log.Warn("runs.tested_outputs_failed", "job", row.Name, "step", st.ID, "err", err)
	}
	writeJSON(w, http.StatusOK, steps[i])
}

// fillStepChanges sets changed_by of each step and of the steps in it: the
// newest open change of the job that names it.
func (s *Server) fillStepChanges(ctx context.Context, row workspaces.JobRow, steps []job.StepView) {
	byStep, err := s.changes.OpenByStep(ctx, row.ID)
	if err != nil {
		s.log.Warn("jobchanges.open_by_step_failed", "job", row.Name, "err", err)
		return
	}
	set := func(v *job.StepView) {
		if c, ok := byStep[v.ID]; ok {
			v.ChangedBy = &job.StepChange{ChangeID: c.ID, AuthorKind: c.Author.Kind, AuthorName: c.Author.Name, At: c.CreatedAt}
		}
	}
	for i := range steps {
		set(&steps[i])
		for n := range steps[i].Steps {
			set(&steps[i].Steps[n])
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
	pos := job.StepPos{After: body.After, Before: body.Before, To: body.To, In: body.In}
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
		writeErr(w, http.StatusBadRequest, "validation", "give one of after, before, to, or in; in goes with to also")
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

// stepExtractBody is the body of POST /v1/jobs/{name}/steps/{id}/extract.
// To is the short name of the new job.
type stepExtractBody struct {
	To   string `json:"to"`
	Note string `json:"note"`
}

func (s *Server) handleJobStepExtract(w http.ResponseWriter, r *http.Request) {
	row, _, ok := s.stepJob(w, r)
	if !ok || !s.requireStepScope(w, r, row) {
		return
	}
	var body stepExtractBody
	if !decodeStepBody(w, r, &body) {
		return
	}
	res, err := s.extractStep(withStepNote(r.Context(), body.Note), row, r.PathValue("id"),
		stepExtractRequest{Name: body.To, IfMatch: ifMatchHeader(r)})
	if err != nil {
		writeExtractErr(w, row, err)
		return
	}
	setETagHash(w, res.SourceHash)
	writeJSON(w, http.StatusCreated, res)
}

// stepNote is the note of a step write in the context of its request.
type stepNote struct{}

func withStepNote(ctx context.Context, note string) context.Context {
	return context.WithValue(ctx, stepNote{}, note)
}

// stepNoteFrom is the note that the request of ctx carries.
func stepNoteFrom(ctx context.Context) string {
	note, _ := ctx.Value(stepNote{}).(string)
	return note
}

// handleJobStepTest tests one saved step of a job (D12: a change to the
// step applies first). show prints what the step starts with and writes no
// run row. Without show, the test is a run with the role test.
func (s *Server) handleJobStepTest(w http.ResponseWriter, r *http.Request) {
	row, doc, ok := s.stepJob(w, r)
	if !ok {
		return
	}
	stepID := r.PathValue("id")
	st, _, inJob := doc.Job.Steps.Find(stepID)
	if !inJob {
		writeErr(w, http.StatusNotFound, "not_found", "step "+stepID+" not found")
		return
	}
	if !s.requireStepScope(w, r, row) {
		return
	}
	var body stepTestRequest
	if !decodeStepBody(w, r, &body) {
		return
	}
	test, err := s.stepTestStart(r.Context(), doc.Job, row, stepID, body)
	if err != nil {
		writeErr(w, http.StatusBadRequest, "validation", err.Error())
		return
	}
	if body.Show {
		v := stepPreview(r.Context(), doc.Job, st, test)
		if st.Type() == job.StepAction && s.connectors != nil {
			if a, err := s.connectors.StepAction(row.WorkspaceID, st.Connection, st.Action); err == nil {
				v.ActionLabel, v.ReadOnly, v.State = cmp.Or(a.Op.Label, a.Op.Name), a.Op.ReadOnly, a.State
			}
		}
		writeJSON(w, http.StatusOK, v)
		return
	}
	if missing := test.missing; len(missing) > 0 {
		writeErrDetails(w, http.StatusBadRequest, "validation",
			"step "+stepID+" needs "+strings.Join(missing, ", ")+"; type them, pick a run, or run the earlier steps first",
			map[string]any{"missing": missing})
		return
	}
	if !s.requireOwnStart(w, r, row) {
		return
	}
	launch := make(map[string]any, len(test.values.Inputs))
	for k, v := range test.values.Inputs {
		launch[k] = v
	}
	// createRun reads the wait of a run from the query.
	if body.WaitMS > 0 {
		q := r.URL.Query()
		q.Set("wait_ms", strconv.Itoa(min(body.WaitMS, stepTestMaxWaitMS)))
		r.URL.RawQuery = q.Encode()
	}
	// createRun writes the run. A test wraps it with the step.
	rec := &responseCapture{header: http.Header{}}
	s.createRun(rec, r, runCreateRequest{Workspace: row.WorkspaceID, Job: row.Name, Kind: runs.KindJob, Reason: string(runs.ReasonManual),
		Inputs: launch, stepPlan: &test.plan, role: runs.RoleTest, fromStep: stepID})
	if rec.status != http.StatusCreated {
		replayCapture(w, rec)
		return
	}
	writeJSON(w, http.StatusCreated, stepTestResult{Run: rec.body.Bytes(), Step: stepID})
}

// stepTest is the start of a test of one step: the plan of the run, the values
// that the step reads, and each value that no source gives, by its reference.
type stepTest struct {
	plan    runs.StepPlan
	values  job.CommandValues
	missing []string
}

// stepTestStart builds the start of a test of stepID of job j from the body.
// A step of a loop runs for one item. A loop over the events of a run has no
// events in a test, so its item also comes from the body.
func (s *Server) stepTestStart(ctx context.Context, j *job.Job, row workspaces.JobRow, stepID string, body stepTestRequest) (stepTest, error) { //nolint:gocyclo // one branch per source of the values
	st, loop, _ := j.Steps.Find(stepID)
	typed := body.FromRun == "" && !body.RunEarlier
	top, list := cmp.Or(loop.ID, stepID), cmp.Or(loop.ForEach, st.ForEach)
	t := stepTest{plan: runs.StepPlan{StartAt: top, StopAfter: top}, values: job.CommandValues{Inputs: map[string]string{}, Steps: runs.StepSeed{}}}
	if loop.ID != "" {
		t.plan.Loop = &runs.LoopTest{Step: stepID, Earlier: body.RunEarlier}
	} else if list == job.EventList {
		t.plan.Loop = &runs.LoopTest{}
	}
	var err error
	switch {
	case body.FromRun != "" && body.RunEarlier:
		err = errors.New("give from_run or run_earlier, not both")
	case body.Item != 0 && (body.Item < 0 || body.FromRun == "" || t.plan.Loop == nil):
		err = errors.New("item is the number of an item of from_run, for a step that runs for each item")
	case body.RunEarlier && list == job.EventList:
		err = errors.New("a test has no events; pick a run, or type the values of the item")
	case body.RunEarlier:
		// The steps before the tested step run first.
		t.plan.StartAt = ""
	case !typed:
		// The rows of the steps before the tested step come from that run.
		t.plan.SeedRunID = body.FromRun
		from := stepID
		if t.plan.Loop != nil {
			from = job.ItemStepID(stepID, max(body.Item, 1))
		}
		t.values, err = s.pastRunValues(ctx, j, row, from, body.FromRun)
	}
	if err == nil {
		err = typeStepInputs(j, st, row, body.Inputs, &t.values, typed)
	}
	if err != nil {
		return t, err
	}
	if typed {
		t.plan.Seed = t.values.Steps
	} else if loop.ID != "" {
		// The rows of a loop are not copied into a test.
		t.plan.Seed = runs.StepSeed{}
		for _, in := range loop.Steps {
			if fields := t.values.Steps[in.ID]; fields != nil {
				t.plan.Seed[in.ID] = fields
			}
		}
	}
	if t.plan.Loop != nil {
		t.plan.Loop.Item = t.values.Item
	}
	t.missing = t.missingValues(j, st, typed, body.RunEarlier)
	return t, nil
}

// pastRunValues gives the values that stepID reads in a past run of a test:
// the outputs of each step, the inputs of that run, and the item of a step such
// as cause@3. The run must be of the job, run steps, and have finished the
// steps before the tested one.
func (s *Server) pastRunValues(ctx context.Context, j *job.Job, row workspaces.JobRow, stepID, runID string) (job.CommandValues, error) {
	none := job.CommandValues{}
	prev, err := s.runs.Get(ctx, runID)
	if errors.Is(err, sql.ErrNoRows) {
		return none, fmt.Errorf("run %s is not found", runID)
	} else if err != nil {
		return none, err
	}
	if prev.JobID != row.ID || prev.Runtime != runs.RuntimeSteps {
		return none, fmt.Errorf("run %s is not a run of job %s", runID, row.Name)
	}
	rows, err := s.runs.RunSteps(ctx, prev.ID)
	if err != nil {
		return none, err
	}
	plain, item := job.SplitItemStepID(stepID)
	v := runs.StepScope(prev, j.Steps, rows, stepID)
	if item > 0 && v.Item == nil {
		return none, fmt.Errorf("run %s has no item %d; type the values, or pick a different run", prev.ID, item)
	}
	if err := runs.SeedErr(j.Steps, stepID, rows); err != nil {
		return none, fmt.Errorf("run %s did not finish the steps before %s; type the values, or run the earlier steps first", prev.ID, plain)
	}
	v.Inputs = map[string]string{}
	maps.Copy(v.Inputs, prev.Inputs)
	return v, nil
}

// typeStepInputs puts each given value into v. A typed value goes where the
// tested step reads it. A test from a past run or with the steps before it
// takes inputs of the job only.
func typeStepInputs(j *job.Job, st job.Step, row workspaces.JobRow, values map[string]any, v *job.CommandValues, typed bool) error {
	for _, k := range slices.Sorted(maps.Keys(values)) {
		if typed {
			if err := typedStepValue(j, st, k, values[k], v); err != nil {
				return err
			}
		} else if _, ok := j.Inputs.Get(k); !ok {
			return fmt.Errorf("inputs.%s is not an input of job %s", k, row.Name)
		} else {
			v.Inputs[k] = job.RenderValue(values[k])
		}
	}
	return nil
}

// missingValues lists each value that the tested step, or a step in it, reads
// and that no source gives, by its reference. The outputs of the steps before
// the tested step are not missing when those steps run first.
func (t stepTest) missingValues(j *job.Job, st job.Step, typed, earlier bool) []string { //nolint:gocyclo // one branch per scope of a value
	missing := []string{}
	add := func(reference string) {
		if !slices.Contains(missing, reference) {
			missing = append(missing, reference)
		}
	}
	tested := append(job.Steps{st}, st.Steps...)
	if !earlier {
		for _, ref := range j.StepRefs() {
			_, _, reads := tested.Get(ref.From)
			_, _, inLoop := st.Steps.Get(ref.Step)
			// The status and the exit of a step are no typed values.
			if reads && !inLoop && ref.Field != "" && ref.Field != "status" && ref.Field != "exit" && t.values.Steps[ref.Step][ref.Field] == nil {
				add("steps." + ref.Step + "." + ref.Field)
			}
		}
	}
	if typed && t.plan.Loop != nil {
		fields, _ := t.values.Item.(map[string]any)
		for _, s := range tested {
			for _, ref := range s.ItemRefs() {
				if field, ok := strings.CutPrefix(ref, "item."); ok && fields[field] == nil || t.values.Item == nil {
					add(ref)
				}
			}
		}
	}
	for _, in := range j.Inputs {
		if in.Required && strings.TrimSpace(t.values.Inputs[in.Name]) == "" {
			missing = append(missing, "inputs."+in.Name)
		}
	}
	return missing
}

// typedStepValue puts one typed value where the tested step reads it. key
// is a full reference steps.<id>.<field>, item.<field> or item in a loop, an
// input name of the step, or an input name of the job. The value of a step is
// typed by its output field. A value that does not fit is an error.
func typedStepValue(j *job.Job, st job.Step, key string, val any, v *job.CommandValues) error { //nolint:gocyclo // one branch per scope of a value
	ref := key
	ofItem := func(ref string) bool { return ref == "item" || strings.HasPrefix(ref, "item.") }
	_, loop, _ := j.Steps.Find(st.ID)
	inLoop := loop.ID != "" || st.ForEach == job.EventList
	if !strings.HasPrefix(key, "steps.") && (!inLoop || !ofItem(key)) {
		if i := slices.IndexFunc(st.Inputs, func(in job.StepInput) bool { return in.Name == key }); i >= 0 &&
			(strings.HasPrefix(st.Inputs[i].Ref, "steps.") || strings.HasPrefix(st.Inputs[i].Ref, "inputs.") || ofItem(st.Inputs[i].Ref)) {
			ref = st.Inputs[i].Ref
		} else if _, ok := j.Inputs.Get(key); ok {
			v.Inputs[key] = job.RenderValue(val)
			return nil
		} else {
			return fmt.Errorf("inputs.%s is not an input of job %s, an input of step %s that reads a reference, or a steps.<id>.<field> value", key, j.Name, st.ID)
		}
	}
	if name, ok := strings.CutPrefix(ref, "inputs."); ok {
		v.Inputs[name] = job.RenderValue(val)
		return nil
	}
	if ref == "item" {
		v.Item = val
		return nil
	} else if name, ok := strings.CutPrefix(ref, "item."); ok {
		fields, _ := v.Item.(map[string]any)
		if fields == nil {
			fields = map[string]any{}
		}
		fields[name], v.Item = val, fields
		return nil
	}
	id, field, _ := strings.Cut(strings.TrimPrefix(ref, "steps."), ".")
	target, _, ok := j.Steps.Find(id)
	if !ok {
		return fmt.Errorf("%s names step %s, which is not in job %s", ref, id, j.Name)
	}
	field, _, _ = strings.Cut(field, ".") // the count of a list needs the list
	fields := target.Gives()
	if f, declared := fields.Get(field); declared {
		fields = job.Outputs{f}
	} else if len(fields) > 0 {
		return fmt.Errorf("step %s does not give %s", id, field)
	}
	typed, problems := fields.Validate(map[string]any{field: val})
	if len(problems) > 0 {
		return fmt.Errorf("inputs.%s: %s %s", key, problems[0].Field, problems[0].Message)
	}
	if typed[field] != nil {
		if v.Steps[id] == nil {
			v.Steps[id] = map[string]any{}
		}
		v.Steps[id][field] = typed[field]
	}
	return nil
}

// stepPreview is what a try of the step starts with. A value that no source
// gives shows as its reference, so the command keeps its shape. if_result is
// nil when the step has no if: or a value that it reads is not there.
func stepPreview(ctx context.Context, j *job.Job, st job.Step, t stepTest) stepPreviewView { //nolint:gocyclo // one branch per part of the preview
	known, missing := t.values, t.missing
	known.Run = map[string]string{"date": time.Now().Format(time.DateOnly), "job": j.Name}
	values := job.StdinValues{Inputs: known.Inputs, Declared: j.Inputs, Steps: known.Steps, Run: known.Run, Item: known.Item}
	v := stepPreviewView{Show: true, Step: st.ID, Type: st.Type(), Job: st.Job, If: st.If, Inputs: map[string]any{}, Env: []string{}, Missing: missing,
		Connection: st.Connection, Action: st.Action}
	v.Prompt = st.Prompt
	if st.PromptFile != "" {
		if b, err := os.ReadFile(j.ExpandPath(st.PromptFile)); err == nil {
			v.Prompt = string(b)
		}
	}
	for _, in := range st.Inputs {
		// One entry of the inputs block alone, so that a value that is not
		// there leaves the other entries in the object.
		if one, err := (job.Step{Inputs: job.StepInputs{in}}).InputValues(values); err == nil {
			v.Inputs[in.Name] = one[in.Name]
		}
	}
	shown := known
	shown.Steps = runs.StepSeed{}
	for id, fields := range known.Steps {
		shown.Steps[id] = maps.Clone(fields)
	}
	for _, ref := range missing {
		if field, ok := strings.CutPrefix(ref, "item."); ok {
			fields, _ := shown.Item.(map[string]any)
			if fields = maps.Clone(fields); fields == nil {
				fields = map[string]any{}
			}
			fields[field], shown.Item = "{{ "+ref+" }}", fields
		} else if ref == "item" {
			shown.Item = "{{ item }}"
		}
		if id, field, _ := strings.Cut(strings.TrimPrefix(ref, "steps."), "."); strings.HasPrefix(ref, "steps.") {
			if shown.Steps[id] == nil {
				shown.Steps[id] = map[string]any{}
			}
			shown.Steps[id][field] = "{{ " + ref + " }}"
		}
	}
	if st.Type() == job.StepAsk {
		v.Prompt = st.Ask
		question, err := job.RenderPrompt(st.Ask, job.PromptValues{StepInputs: v.Inputs, Values: shown})
		if err == nil {
			v.Prompt = question
		}
	}
	pv, _ := runs.PreviewStep(j, st.ID, shown)
	v.Command, v.Stdin, v.WorkingDir = pv.Command, pv.Stdin, pv.Dir
	v.Env = append(v.Env, pv.EnvKeys...)
	if st.If != "" {
		if ok, err := dispatch.EvalExpr(ctx, st.If, runs.IfGlobals(known, false)); err == nil {
			v.IfResult = &ok
		}
	}
	return v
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
	item, err := strconv.Atoi(cmp.Or(r.URL.Query().Get("item"), "0"))
	if err != nil || item < 0 {
		writeErr(w, http.StatusBadRequest, "validation", "use item <number>")
		return
	}
	views, err := s.runs.StepViews(ctx, run, item)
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
		base, item := job.SplitItemStepID(step)
		if _, loop, ok := plan.Steps.Find(base); !ok || item == 0 && loop.ID != "" {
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
