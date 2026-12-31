package runs

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/trebi-ai/trebi/internal/dispatch"
	"github.com/trebi-ai/trebi/internal/job"
	"github.com/trebi-ai/trebi/internal/stepexec"
)

// Texts of a loop.
const (
	eachListText    = "Trebi cannot read the list: "
	eachFailText    = "%d of %d items failed"
	eachLeftText    = "The list has %d items. This run took the first %d."
	eachBigText     = "The results are over 1 MiB, so they have no outputs."
	errEventsGone   = "the events that started the run are gone"
	errItemGoneText = "item %d is gone from the list"
)

// loopOf gives the loop and the item of a step id such as cause@3. Any other
// id gives item 0.
func loopOf(steps job.Steps, id string) (loop job.Step, item int) {
	base, item := job.SplitItemStepID(id)
	st, loop, ok := steps.Find(base)
	switch {
	case !ok || item == 0:
		return job.Step{}, 0
	case st.Type() == job.StepEach:
		return st, item
	}
	return loop, item
}

// itemPlan is the plan of one item of a loop: the steps of the loop, with the
// ids of the item. The checks in a loop choose the items, so a launch with
// SkipChecks does not pass them.
func itemPlan(plan StepRunPlan, loop job.Step, item int) StepRunPlan {
	p := StepRunPlan{Steps: slices.Clone(loop.Steps)}
	for i := range p.Steps {
		p.Steps[i].ID = job.ItemStepID(p.Steps[i].ID, item)
	}
	if t := plan.Loop; t != nil && t.Step != "" && plan.tests(loop) {
		p.Test, p.StopAfter = true, job.ItemStepID(t.Step, item)
		if !t.Earlier {
			p.StartAt = p.StopAfter
		}
	}
	return p
}

// loopItems reads the list of a loop: a value of v, or the events that started
// the run.
func (s *Service) loopItems(ctx context.Context, run *Run, loop job.Step, v job.CommandValues) ([]any, error) {
	if loop.ForEach != job.EventList {
		return job.StdinValues{Steps: v.Steps}.List(loop.ForEach)
	}
	trig, queueID := run.Trigger, ""
	if trig == nil {
		return nil, nil
	}
	if trig.Batch != nil {
		queueID = trig.Batch.QueueID
	}
	events, err := dispatch.NewQueue(s.st).RunEvents(ctx, trig.EventID, queueID, trig.Vars)
	if err == nil && len(events) == 0 && trig.Batch != nil {
		err = errors.New(errEventsGone)
	}
	if err != nil {
		return nil, err
	}
	b, err := json.Marshal(events)
	if err != nil {
		return nil, err
	}
	var list []any
	return list, json.Unmarshal(b, &list)
}

// items is the list that the run takes. A test takes one item.
func (r *stepRun) items(ctx context.Context, loop job.Step, v job.CommandValues) ([]any, error) {
	tested := r.plan.tests(loop)
	if t := r.plan.Loop; tested && t != nil && !t.Earlier {
		return []any{t.Item}, nil
	}
	list, err := r.svc.loopItems(ctx, r.run, loop, v)
	if tested && len(list) > 1 {
		list = list[:1]
	}
	return list, err
}

// runEach does one move of a loop. It starts the loop or an item, does the
// next move of an item, or ends the loop. It keeps no state: the rows say
// where the loop is, so a restart goes on there. stopped is true when ctx
// ended.
func (r *stepRun) runEach(ctx context.Context, m stepMove) (stopped bool) {
	latest := latestRows(m.Rows)
	row, has := latest[m.Step.ID]
	if !has {
		return r.startLoop(ctx, m)
	}
	total := loopTotal(m.Step, row)
	for n := 1; n <= total; n++ {
		item, has := latest[job.ItemStepID(m.Step.ID, n)]
		switch {
		case !has:
			return r.startItem(ctx, m, row, n)
		case item.Status == StepRunning:
			return r.moveItem(ctx, m, item)
		case item.Status == StepFailed && (m.Step.OnItemFail == job.ItemFailStop || item.EndReason == StepEndLogin):
			// The same missing login fails each next item.
			return r.endLoop(ctx, m, row, latest)
		}
	}
	return r.endLoop(ctx, m, row, latest)
}

// itemRows gives the rows of one item.
func itemRows(rows []RunStep, item int) []RunStep {
	return slices.DeleteFunc(slices.Clone(rows), func(r RunStep) bool { return r.Item != item })
}

// loopTotal is the number of items that a run takes of the list of a loop.
func loopTotal(loop job.Step, row RunStep) int {
	if row.ItemData == nil {
		return 0
	}
	return min(row.ItemData.Total, loop.MaxItems())
}

// startLoop reads the list and writes the row of the loop.
func (r *stepRun) startLoop(ctx context.Context, m stepMove) bool {
	row := r.eachRow(m, m.Step.ID)
	list, err := r.items(ctx, m.Step, m.Scope.CommandValues)
	if err != nil {
		if ctx.Err() != nil {
			return true
		}
		return r.endEach(ctx, row, false, StepFailed, StepEndMatch, eachListText+err.Error())
	}
	row.ItemData = &ItemData{Total: len(list)}
	return r.startEach(ctx, row)
}

// startItem writes the row of item n with its name and its value.
func (r *stepRun) startItem(ctx context.Context, m stepMove, loopRow RunStep, n int) bool {
	list, err := r.items(ctx, m.Step, m.Scope.CommandValues)
	if err == nil && n > len(list) {
		err = fmt.Errorf(errItemGoneText, n)
	}
	if err != nil {
		return ctx.Err() != nil || r.endEach(ctx, loopRow, true, StepFailed, StepEndMatch, eachListText+err.Error())
	}
	label, err := askLabel(m.Step, job.PromptValues{Values: m.Scope.CommandValues}, list[n-1], n-1)
	if err != nil {
		label = "Item " + strconv.Itoa(n) // a name with an error does not stop the work
	}
	row := r.eachRow(m, job.ItemStepID(m.Step.ID, n))
	row.ItemData = &ItemData{Label: trunc(r.svc.Redactor(r.run.ID).String(label), askTitleCap), Value: list[n-1]}
	return r.startEach(ctx, row)
}

// eachRow is a new row of the loop of m, or of one of its items.
func (r *stepRun) eachRow(m stepMove, id string) RunStep {
	return RunStep{RunID: r.run.ID, StepID: id, Try: 1, Index: m.Index, Type: job.StepEach, Status: StepRunning, StartedAt: time.Now().UTC()}
}

// startEach writes the running row of a loop or of an item.
func (r *stepRun) startEach(ctx context.Context, row RunStep) bool {
	return r.write(ctx, row, false, stepEvent("run.step.started", r.run, row,
		map[string]string{"type": string(row.Type), "job_id": r.run.JobID, "workspace": r.run.Workspace}))
}

// endEach writes the end of the row of a loop or of an item.
func (r *stepRun) endEach(ctx context.Context, row RunStep, exists bool, status StepStatus, end StepEnd, text string) bool {
	now := time.Now().UTC()
	row.Status, row.EndReason, row.Error, row.EndedAt = status, end, text, &now
	row.DurationMS = max(now.Sub(row.StartedAt).Milliseconds(), 0)
	return r.write(ctx, row, exists, stepEndedEvent(r.run, row))
}

// moveItem does the next move of the running item of row, or ends it.
func (r *stepRun) moveItem(ctx context.Context, m stepMove, row RunStep) bool {
	plan := itemPlan(r.plan, m.Step, row.Item)
	sc := r.scope(m.Rows, row.StepID)
	next := nextMove(plan, m.Rows, sc)
	next.Scope, next.Rows = sc, m.Rows
	if next.Kind != moveEnd {
		return r.act(ctx, next)
	}
	latest := latestRows(m.Rows)
	for _, st := range plan.Steps {
		// A missing login fails the item also when the step has on_fail: continue.
		if step := latest[st.ID]; step.Status == StepFailed && step.EndReason == StepEndLogin {
			return r.endEach(ctx, row, true, StepFailed, step.EndReason, step.Error)
		}
	}
	switch next.Status {
	case StatusComplete:
		return r.endEach(ctx, row, true, StepOK, StepEndExit, "")
	case StatusSkipped:
		return r.endEach(ctx, row, true, StepSkipped, StepEndNoMatch, "")
	}
	id, _ := failedStep(plan.Steps, itemRows(m.Rows, row.Item), false)
	return r.endEach(ctx, row, true, StepFailed, latest[id].EndReason, latest[id].Error)
}

// endLoop ends the loop from the rows of its items. The outputs stay on the
// row also when an item failed.
func (r *stepRun) endLoop(ctx context.Context, m stepMove, row RunStep, latest map[string]RunStep) bool {
	done, failed, results := 0, 0, []any{}
	end, text, total := StepEndItems, "", loopTotal(m.Step, row)
	for n := 1; n <= total; n++ {
		item, has := latest[job.ItemStepID(m.Step.ID, n)]
		if !has {
			break
		}
		state := itemState(item)
		switch {
		case state == "done":
			done++
		case state == "failed":
			failed++
			if item.EndReason == StepEndLogin {
				end, text = StepEndLogin, item.Error
			}
		}
		outputs := map[string]any{}
		for _, st := range m.Step.Steps {
			outputs[st.ID] = orEmptyMap(latest[job.ItemStepID(st.ID, n)].Outputs)
		}
		res := map[string]any{"state": state, "outputs": outputs}
		if item.ItemData != nil {
			res["name"] = item.ItemData.Label
		}
		results = append(results, res)
	}
	var notes []string
	if row.ItemData.Total > total {
		notes = append(notes, fmt.Sprintf(eachLeftText, row.ItemData.Total, total))
	}
	if b, err := json.Marshal(results); err != nil || int64(len(b)) > stepexec.DefaultParseCap {
		for _, res := range results {
			delete(res.(map[string]any), "outputs")
		}
		notes = append(notes, eachBigText)
	}
	row.LogBytes = r.noteLoop(row, notes)
	row.Outputs = map[string]any{"done": done, "failed": failed, "results": results}
	if failed == 0 {
		return r.endEach(ctx, row, true, StepOK, StepEndExit, "")
	}
	if text == "" {
		text = fmt.Sprintf(eachFailText, failed, total)
	}
	return r.endEach(ctx, row, true, StepFailed, end, text)
}

// FirstFailedItem gives the row of the first item of loop that failed, with
// the step that failed in it and the last row of that step. It is false when
// no item failed.
func FirstFailedItem(loop job.Step, rows []RunStep) (item RunStep, st job.Step, row RunStep, ok bool) {
	latest := latestRows(rows)
	for n := 1; n <= loopTotal(loop, latest[loop.ID]); n++ {
		item, has := latest[job.ItemStepID(loop.ID, n)]
		if !has || itemState(item) != "failed" {
			continue
		}
		steps := itemPlan(StepRunPlan{}, loop, n).Steps
		id, failed := failedStep(steps, itemRows(rows, n), false)
		st, _, _ := steps.Get(id)
		return item, st, latest[id], failed
	}
	return RunStep{}, job.Step{}, RunStep{}, false
}

// itemState is the state of an item that ended: done, skipped or failed.
func itemState(row RunStep) string {
	switch originStatus(row) {
	case StepOK:
		return "done"
	case StepSkipped:
		return "skipped"
	}
	return "failed"
}

// noteLoop writes the log of a loop and gives its size.
func (r *stepRun) noteLoop(row RunStep, notes []string) int64 {
	if len(notes) == 0 {
		return 0
	}
	path, text := r.paths(row.StepID, row.Try).LogPath, strings.Join(notes, "\n")+"\n"
	if err := errors.Join(os.MkdirAll(filepath.Dir(path), 0o700), os.WriteFile(path, []byte(text), 0o600)); err != nil {
		r.svc.log.Warn("write the log of a loop", "run_id", r.run.ID, "step", row.StepID, "err", err)
		return 0
	}
	return int64(len(text))
}
