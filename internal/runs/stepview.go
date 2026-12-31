package runs

import (
	"cmp"
	"context"
	"database/sql"
	"errors"
	"fmt"
	"maps"
	"slices"
	"strings"
	"time"

	"github.com/trebi-ai/trebi/internal/job"
)

// Statuses of a step view that no row holds.
const (
	StepPending StepStatus = "pending" // the run is live and the step did not start
	StepNotRun  StepStatus = "not_run" // the run ended before the step
)

// stdoutHead is the part of the printed output of a try that a view holds.
const stdoutHead = 64 << 10

// RunStepView is one step of a run as the steps route reads it.
type RunStepView struct {
	Step       string         `json:"step"`
	Index      int            `json:"index"` // 1-based, in the order of the plan
	Name       string         `json:"name"`
	Type       job.StepType   `json:"type"`
	Status     StepStatus     `json:"status"`
	Outputs    map[string]any `json:"outputs"`
	CopiedFrom string         `json:"copied_from"`
	ChildRunID string         `json:"child_run_id"`
	JobAgent   string         `json:"job_agent"` // the owner agent of the child run of a job step
	DurationMS int64          `json:"duration_ms"`
	Summary    string         `json:"summary"`
	CostUSD    float64        `json:"cost_usd"`
	MaxTries   int            `json:"max_tries"`
	Inputs     []string       `json:"inputs"`
	Secrets    []string       `json:"secrets"`
	Match      *MatchResult   `json:"match"`
	RequestID  string         `json:"request_id"` // the request that asks a person
	Waiting    bool           `json:"waiting"`    // the step waits for the answer
	Connection string         `json:"connection"` // of an action step
	Action     string         `json:"action"`
	Tries      []StepTryView  `json:"tries"`
	Items      []RunItemView  `json:"items,omitempty"` // of a loop step
	ItemsTotal int            `json:"items_total,omitempty"`
}

// RunItemView is one item of a loop step, with the short state of its steps.
// AtStep is the name of the step that runs or that failed.
type RunItemView struct {
	Item       int           `json:"item"` // 1-based
	Name       string        `json:"name"`
	Status     StepStatus    `json:"status"`
	Error      string        `json:"error"`
	AtStep     string        `json:"at_step"`
	DurationMS int64         `json:"duration_ms"`
	Steps      []RunItemStep `json:"steps"`
}

// RunItemStep is the short state of a step of an item. Step is its item id,
// such as cause@3.
type RunItemStep struct {
	Step       string       `json:"step"`
	Name       string       `json:"name"`
	Type       job.StepType `json:"type"`
	Status     StepStatus   `json:"status"`
	Summary    string       `json:"summary"`
	DurationMS int64        `json:"duration_ms"`
}

// StepTryView is one try of a step of a run. Stdout is the start of its
// printed output.
type StepTryView struct {
	Try          int            `json:"try"`
	Status       StepStatus     `json:"status"`
	ExitCode     *int           `json:"exit_code"`
	EndReason    StepEnd        `json:"end_reason"`
	Error        string         `json:"error"`
	StartedAt    time.Time      `json:"started_at"`
	EndedAt      *time.Time     `json:"ended_at"`
	DurationMS   int64          `json:"duration_ms"`
	RetryAt      *time.Time     `json:"retry_at"`
	LogBytes     int64          `json:"log_bytes"`
	LogTruncated bool           `json:"log_truncated"`
	OutBytes     int64          `json:"out_bytes"`
	OutTruncated bool           `json:"out_truncated"`
	Stdout       string         `json:"stdout"`
	Outputs      map[string]any `json:"outputs"`
	Match        *MatchResult   `json:"match"`
	Refused      *AccessEntry   `json:"refused"`
	HeldID       string         `json:"held_id"` // the inbox item of a message that waits for a person
}

// StepViews lists the steps of a run. A step run joins its plan with its
// rows: a planned step with no row is pending while the run is live and
// not_run after it. A run with no plan, an agent run that a when: gate
// skipped, gives one view for each row. A loop step has its items in short
// form. An item above 0 gives the steps of that item of each loop in place of
// the steps of the plan.
func (s *Service) StepViews(ctx context.Context, run *Run, item int) ([]RunStepView, error) { //nolint:gocyclo // one branch per kind of run and view
	rows, err := s.RunSteps(ctx, run.ID)
	if err != nil {
		return nil, err
	}
	plan, err := s.RunStepPlan(ctx, run.ID)
	if err != nil && !errors.Is(err, sql.ErrNoRows) {
		return nil, err
	}
	if plan == nil {
		out := make([]RunStepView, 0, len(rows))
		for _, row := range rows {
			v := RunStepView{Step: row.StepID, Index: row.Index + 1, Type: row.Type, Status: row.Status, Match: row.Match,
				DurationMS: row.DurationMS, MaxTries: 1, Summary: StepSummary(PlannedStep{}, row), Tries: []StepTryView{s.stepTryView(ctx, row)}}
			v.Outputs = orEmptyMap(row.Outputs)
			s.fillChild(ctx, &v, row)
			out = append(out, v)
		}
		return out, nil
	}
	latest := latestRows(rows)
	if item > 0 {
		out := []RunStepView{}
		for _, st := range plan.Steps {
			if item > loopTotal(st, latest[st.ID]) {
				continue
			}
			mine, err := s.loopRows(ctx, latest[st.ID], rows)
			if err != nil {
				return nil, err
			}
			out = append(out, s.stepViews(ctx, run, itemPlan(StepRunPlan{}, st, item), mine)...)
		}
		return out, nil
	}
	out := s.stepViews(ctx, run, *plan, rows)
	for i, st := range plan.Steps {
		if st.Type() != job.StepEach {
			continue
		}
		mine, err := s.loopRows(ctx, latest[st.ID], rows)
		if err != nil {
			return nil, err
		}
		out[i].Items = itemViews(st, latest[st.ID], latestRows(mine), run.Status.IsTerminal())
		if data := latest[st.ID].ItemData; data != nil {
			out[i].ItemsTotal = data.Total
		}
		for _, row := range mine {
			if row.Item > 0 && row.Waiting {
				out[i].RequestID, out[i].Waiting = row.RequestID, true
			}
		}
	}
	return out, nil
}

// loopRows gives the rows of the run that ran the loop of row. A copied loop
// has its items in the run that it copies.
func (s *Service) loopRows(ctx context.Context, row RunStep, rows []RunStep) ([]RunStep, error) {
	if row.CopiedFrom == "" {
		return rows, nil
	}
	return s.RunSteps(ctx, row.CopiedFrom)
}

// stepViews joins the steps of plan with rows.
func (s *Service) stepViews(ctx context.Context, run *Run, plan StepRunPlan, rows []RunStep) []RunStepView {
	out := make([]RunStepView, 0, len(plan.Steps))
	for _, p := range plan.Planned() {
		v := RunStepView{Step: p.ID, Index: p.Index + 1, Name: p.Name, Type: p.Type, MaxTries: p.Tries, Connection: p.Connection, Action: p.Action,
			Inputs: listOrEmpty(p.Inputs), Secrets: listOrEmpty(p.Secrets), Tries: []StepTryView{}}
		var mine []RunStep
		for _, row := range rows {
			if row.StepID == p.ID {
				mine = append(mine, row)
			}
		}
		if len(mine) == 0 {
			if run.Status.IsTerminal() {
				v.Status = StepNotRun
			} else {
				v.Status = StepPending
			}
			v.Outputs = map[string]any{}
			out = append(out, v)
			continue
		}
		newest := mine[len(mine)-1]
		v.Status, v.Match, v.Outputs = newest.Status, newest.Match, orEmptyMap(newest.Outputs)
		v.Summary, v.CopiedFrom = StepSummary(p, newest), newest.CopiedFrom
		v.RequestID, v.Waiting = newest.RequestID, newest.Waiting
		for _, row := range mine {
			v.DurationMS += row.DurationMS
			v.Tries = append(v.Tries, s.stepTryView(ctx, row))
		}
		s.fillChild(ctx, &v, newest)
		out = append(out, v)
	}
	return out
}

// stepTryView reads one row with the start of its printed output. A copied
// row reads the file of the run it copies.
func (s *Service) stepTryView(ctx context.Context, row RunStep) StepTryView {
	v := StepTryView{Try: row.Try, Status: row.Status, ExitCode: row.ExitCode, EndReason: row.EndReason, Error: row.Error,
		StartedAt: row.StartedAt, EndedAt: row.EndedAt, DurationMS: row.DurationMS, RetryAt: row.RetryAt,
		LogBytes: row.LogBytes, LogTruncated: row.LogTruncated, OutBytes: row.OutBytes, OutTruncated: row.OutTruncated,
		Outputs: row.Outputs, Match: row.Match, Refused: row.Refused, HeldID: row.HeldID}
	runID, try := row.RunID, row.Try
	if row.CopiedFrom != "" {
		runID, try = row.CopiedFrom, 0
	}
	if path, _, err := s.StepStdout(ctx, runID, row.StepID, try); err == nil {
		v.Stdout = string(fileHead(path, stdoutHead))
	}
	return v
}

// fillChild links the view to the child run of a job or a prompt step.
func (s *Service) fillChild(ctx context.Context, v *RunStepView, row RunStep) {
	if row.ChildRunID == "" {
		return
	}
	v.ChildRunID = row.ChildRunID
	v.CostUSD, v.JobAgent = s.childOf(ctx, row.ChildRunID)
}

// childOf gives the cost and the owner agent of a child run.
func (s *Service) childOf(ctx context.Context, runID string) (cost float64, agent string) {
	err := s.st.DB().QueryRowContext(ctx, `SELECT COALESCE(r.tokens_cost_usd,0), COALESCE(o.name,'')
		FROM runs r JOIN job_index j ON j.id = r.job_id LEFT JOIN job_index o ON o.id = j.owner_id AND j.owner_id <> '' WHERE r.id = ?`, runID).
		Scan(&cost, &agent)
	if err != nil {
		return 0, ""
	}
	return cost, agent
}

// StepSummary is the short result of a step: its one output, or why it did
// not run.
func StepSummary(p PlannedStep, newest RunStep) string {
	switch answer, _ := newest.Outputs["answer"].(string); newest.EndReason {
	case StepEndNoAnswer:
		return "No answer"
	case StepEndNoItems:
		return "Nothing to ask"
	case StepEndRejected, StepEndAnswered:
		if approved, ok := newest.Outputs["approved"].([]any); ok {
			rejected, _ := newest.Outputs["rejected"].([]any)
			return fmt.Sprintf("%d approved, %d rejected", len(approved), len(rejected))
		}
		switch {
		case newest.EndReason == StepEndRejected:
			return "Reject"
		case p.typed:
			return "Text"
		case answer == job.AnswerApprove:
			return "Approve"
		}
		return answer
	}
	if newest.HeldID != "" {
		return heldSummary
	}
	if newest.Type == job.StepEach && newest.Outputs != nil {
		return job.RenderValue(newest.Outputs["done"]) + " done, " + job.RenderValue(newest.Outputs["failed"]) + " failed"
	}
	if p.Connection == job.RecordsConnector && newest.Status == StepOK {
		return RecordsText(p.Action, newest.Outputs)
	}
	if p.onValue && newest.Match != nil && newest.Match.Error == "" {
		var parts []string
		for _, ref := range slices.Sorted(maps.Keys(newest.Match.Vars)) {
			parts = append(parts, ref[strings.LastIndexByte(ref, '.')+1:]+" is "+newest.Match.Vars[ref])
		}
		if len(parts) > 0 {
			return strings.Join(parts, ", ")
		}
	}
	if len(newest.Outputs) == 1 {
		for name, v := range newest.Outputs {
			if list, ok := v.([]any); ok {
				v = len(list)
			}
			return job.RenderValue(v) + " " + name
		}
	}
	switch newest.EndReason {
	case StepEndIf:
		return "Skipped: the condition was false"
	case StepEndBypass:
		return "Passed by Run anyway"
	case StepEndNoMatch:
		return "Not true"
	}
	return ""
}

// RecordsText is the short result of a records step.
func RecordsText(action string, outputs map[string]any) string {
	count := job.RenderValue(outputs["count"])
	switch {
	case action == job.RecordsKeepNew:
		return count + " new of " + job.RenderValue(outputs["total"])
	case action == job.RecordsFind && count == "1":
		return "1 row"
	case action == job.RecordsFind:
		return count + " rows"
	}
	return "Saved"
}

// itemViews lists the items of the loop st in short form. An item that did
// not start has no steps.
func itemViews(st job.Step, loopRow RunStep, latest map[string]RunStep, ended bool) []RunItemView {
	none := StepPending
	if ended {
		none = StepNotRun
	}
	out := []RunItemView{}
	for n := 1; n <= loopTotal(st, loopRow); n++ {
		row, has := latest[job.ItemStepID(st.ID, n)]
		v := RunItemView{Item: n, Status: none, Steps: []RunItemStep{}}
		if !has {
			out = append(out, v)
			continue
		}
		v.Status, v.Error, v.DurationMS = originStatus(row), row.Error, row.DurationMS
		if row.ItemData != nil {
			v.Name = row.ItemData.Label
		}
		for _, p := range itemPlan(StepRunPlan{}, st, n).Planned() {
			step := RunItemStep{Step: p.ID, Name: p.Name, Type: p.Type, Status: none}
			if nested, has := latest[p.ID]; has {
				step.Status, step.Summary, step.DurationMS = nested.Status, StepSummary(p, nested), nested.DurationMS
				stops := p.OnFail != job.OnFailContinue || nested.EndReason == StepEndLogin
				if nested.Status == StepRunning || v.AtStep == "" && v.Status == StepFailed && nested.Status == StepFailed && stops {
					plain, _ := job.SplitItemStepID(p.ID)
					v.AtStep = cmp.Or(p.Name, plain)
				}
			}
			v.Steps = append(v.Steps, step)
		}
		out = append(out, v)
	}
	return out
}

// listOrEmpty gives list, or an empty list.
func listOrEmpty(list []string) []string {
	if list == nil {
		return []string{}
	}
	return list
}
