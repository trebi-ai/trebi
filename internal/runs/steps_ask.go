package runs

import (
	"cmp"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"maps"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/oklog/ulid/v2"

	"github.com/trebi-ai/trebi/internal/job"
	"github.com/trebi-ai/trebi/internal/redact"
	"github.com/trebi-ai/trebi/internal/store"
)

// StepQuestion is the question of an ask step.
type StepQuestion struct {
	Title, Summary string
	Options        []string // a list to pick one from
	Text           bool     // the person types a text
	ExpiresIn      time.Duration

	Items   []StepAskItem  // one answer for each; a single draft is one item with no label
	Fields  []job.AskField // the texts of each item that the person can change
	Partial bool           // an item with no decision counts as rejected
}

// StepAskItem is one item of a question. The texts are redacted.
type StepAskItem struct {
	ID, Label string
	Values    []StepAskValue
}

// StepAskValue is one value of an item as text.
type StepAskValue struct{ Name, Text string }

// StepAnswerState is the state of the request of a step.
type StepAnswerState string

// States of the request of a step.
const (
	StepAskPending   StepAnswerState = "pending"
	StepAskAnswered  StepAnswerState = "answered"
	StepAskExpired   StepAnswerState = "expired"
	StepAskDismissed StepAnswerState = "dismissed"
	StepAskCancelled StepAnswerState = "cancelled" // the run ended
)

// StepAnswer is the state of the request of a step, with the answer of the
// person.
type StepAnswer struct {
	State StepAnswerState
	// Answer is approve, reject, the picked option or the typed text.
	Answer, Note string
	// Items is the answer to each item by its id, after a submit. An item
	// with no decision has no entry.
	Items map[string]StepItemAnswer
}

// StepItemAnswer is the answer to one item. Fields holds the changed texts.
type StepItemAnswer struct {
	Approve bool
	Fields  map[string]string
}

// StepAsker opens and reads the requests of steps. *requests.Service
// satisfies it.
type StepAsker interface {
	Granted() bool
	AskStep(ctx context.Context, runID, requestID string, q StepQuestion) error
	// StepAnswer gives ErrStepNotAsked when the request does not exist.
	StepAnswer(ctx context.Context, requestID string) (StepAnswer, error)
	AnswerTaken(ctx context.Context, requestID string) error
	// PersonWait gives the time between from and now that a run and its child
	// runs waited for a person, and whether a request is open now.
	PersonWait(ctx context.Context, runID string, from, now time.Time) (d time.Duration, open bool, err error)
}

// ErrStepNotAsked is a read of a request of a step that does not exist.
var ErrStepNotAsked = errors.New("runs: the question of the step is not open")

// StepPlanText is the problem of an ask step on a plan with no requests.
const StepPlanText = "Ask a person needs Trebi Pro."

// Sizes of the question of a step, in bytes. A test asks for a short time.
const (
	askTitleCap    = 200
	askSummaryCap  = 16 << 10
	askTestLimit   = 10 * time.Minute
	askTestPrefix  = "Test: "
	askDismissText = "The question was dismissed"
	askExpiredText = "No answer in "
)

// SetStepAsker wires the service that asks a person for a step.
func (s *Service) SetStepAsker(a StepAsker) { s.asker = a }

// personWait is PersonWait of a run. With no asker, no run waits.
func (s *Service) personWait(ctx context.Context, runID string, from, now time.Time) (time.Duration, bool, error) {
	if s.asker == nil {
		return 0, false, nil
	}
	return s.asker.PersonWait(ctx, runID, from, now)
}

// stepTurnWait is the time that the live turn of a step run waited for a
// person. A run of another runtime gives 0.
func (s *Service) stepTurnWait(ctx context.Context, runID string, now time.Time) time.Duration {
	var runtime, start string
	err := s.st.DB().QueryRowContext(ctx, `SELECT COALESCE(runtime,''), COALESCE(turn_started_at, started_at) FROM runs WHERE id=?`, runID).
		Scan(&runtime, &start)
	if err != nil || runtime != RuntimeSteps {
		return 0 // the terminal write reports a run that is gone
	}
	wait, _, err := s.personWait(ctx, runID, store.ParseTS(start), now)
	if err != nil {
		s.log.Warn("read the wait of a step run", "run_id", runID, "err", err)
	}
	return wait
}

// askPerson waits until a person answers the request of a running row. open
// opens the request with the id that it gets; it runs only when the request
// does not exist, so a restart opens no second one. The caller writes the end
// of the row, and then calls AnswerTaken. The error is ctx.Err() when the loop
// stops: the row is then the stop's, or the next daemon goes on with it.
func (r *stepRun) askPerson(ctx context.Context, row *RunStep, open func(ctx context.Context, requestID string) error) (StepAnswer, error) {
	if row.RequestID == "" {
		row.RequestID = ulid.Make().String()
	}
	row.Waiting = true
	if err := r.svc.setStepWait(ctx, *row); err != nil {
		return StepAnswer{}, err
	}
	ans, err := r.waitAnswer(ctx, *row, open)
	if ctx.Err() != nil {
		return StepAnswer{}, ctx.Err()
	}
	row.Waiting = false
	if err != nil {
		row.RequestID = "" // no request opened
	}
	if werr := r.svc.setStepWait(ctx, *row); err != nil || werr != nil {
		return StepAnswer{}, errors.Join(err, werr)
	}
	r.svc.SetSessionState(ctx, r.run.ID, SessionRunning, "step")
	return ans, nil
}

// waitAnswer opens the request of row when it does not exist, and gives its
// state after its close. A close wakes the loop through Deliver.
func (r *stepRun) waitAnswer(ctx context.Context, row RunStep, open func(ctx context.Context, requestID string) error) (StepAnswer, error) {
	select {
	case <-r.wake:
	default: // a signal that came before this wait
	}
	for {
		ans, err := r.svc.asker.StepAnswer(ctx, row.RequestID)
		var retry <-chan time.Time
		switch {
		case errors.Is(err, ErrStepNotAsked):
			if err := open(ctx, row.RequestID); err != nil {
				return StepAnswer{}, err
			}
			if _, err := r.svc.st.Append(ctx, stepEvent("step.asked", r.run, row, map[string]string{"request_id": row.RequestID})); err != nil {
				r.svc.log.Warn("step asked", "run_id", r.run.ID, "step", row.StepID, "err", err)
			}
			continue
		case err != nil:
			if ctx.Err() == nil {
				r.svc.log.Warn("read the request of a step", "run_id", r.run.ID, "request_id", row.RequestID, "err", err)
			}
			retry = time.After(stepTail)
		case ans.State != StepAskPending:
			return ans, nil
		default:
			r.svc.SetSessionState(ctx, r.run.ID, SessionWaiting, "step")
		}
		select {
		case <-ctx.Done():
			return StepAnswer{}, ctx.Err()
		case <-r.wake:
		case <-retry:
		}
	}
}

// runAskTry runs the try of an ask step: it writes the row and asks the
// person. An empty list ends the try with no question. stopped is true when
// ctx ended.
func (r *stepRun) runAskTry(ctx context.Context, st job.Step, row RunStep, sc stepScope) (stopped bool) {
	if st.Items != "" {
		// question reports an error of the list.
		if list, err := (job.StdinValues{Steps: sc.Steps}).List(st.Items); err == nil && len(list) == 0 {
			now := time.Now().UTC()
			row.Status, row.EndReason, row.EndedAt = StepOK, StepEndNoItems, &now
			row.Outputs = map[string]any{"approved": []any{}, "rejected": []any{}, "note": ""}
			return r.write(ctx, row, false, stepEndedEvent(r.run, row))
		}
	}
	started := stepEvent("run.step.started", r.run, row,
		map[string]string{"type": string(row.Type), "job_id": r.run.JobID, "workspace": r.run.Workspace})
	return r.write(ctx, row, false, started) || r.followAsk(ctx, st, row)
}

// followAsk waits for the answer of a running row of an ask step and ends the
// row from it. stopped is true when ctx ended.
func (r *stepRun) followAsk(ctx context.Context, st job.Step, row RunStep) (stopped bool) {
	ans, err := r.askPerson(ctx, &row, func(ctx context.Context, requestID string) error {
		q, err := r.question(ctx, st)
		if err != nil {
			return err
		}
		return r.svc.asker.AskStep(ctx, r.run.ID, requestID, q)
	})
	out := map[string]any{}
	switch {
	case ctx.Err() != nil, err == nil && ans.State == StepAskCancelled:
		return true // the end of the run writes the row
	case err == nil && (st.Items != "" || len(st.Fields) > 0):
		err = r.takeItems(ctx, st, &ans, out)
	}
	if err != nil {
		return ctx.Err() != nil || r.spawnFail(ctx, row, stepSpawnText+err.Error(), true)
	}
	now := time.Now().UTC()
	row.EndedAt, row.DurationMS = &now, max(now.Sub(row.StartedAt).Milliseconds(), 0)
	row.Status, row.EndReason = StepOK, StepEndAnswered
	switch {
	case ans.State != StepAskAnswered && st.NoAnswer == job.NoAnswerReject:
		row.EndReason, ans.Answer = StepEndNoAnswer, job.AnswerReject
	case ans.State != StepAskAnswered:
		row.Status, row.EndReason, row.Error = StepFailed, StepEndNoAnswer, askDismissText
		if ans.State == StepAskExpired {
			row.Error = askExpiredText + job.RuleTime(r.askLimit(st).String())
		}
	case ans.Answer == job.AnswerReject:
		row.EndReason = StepEndRejected
	}
	if row.Status == StepOK {
		out["note"] = ans.Note
		if st.Items == "" {
			out["answer"] = ans.Answer
		}
		row.Outputs = out
	}
	if r.write(ctx, row, true, stepEndedEvent(r.run, row)) {
		return true
	}
	if err := r.svc.asker.AnswerTaken(ctx, row.RequestID); err != nil {
		r.svc.log.Warn("mark the answer of a step", "run_id", r.run.ID, "request_id", row.RequestID, "err", err)
	}
	return false
}

// askValues are the values that an ask step reads: those of the job and the
// steps before it, and the inputs of the step.
func (r *stepRun) askValues(ctx context.Context, st job.Step) (v job.StdinValues, inputs map[string]any, err error) {
	rows, err := r.svc.RunSteps(ctx, r.run.ID)
	if err != nil {
		return v, nil, err
	}
	v = r.stdin(r.scope(rows, ""))
	inputs, err = st.InputValues(v)
	return v, inputs, err
}

// question builds the question of an ask step from the values of the steps
// before it. The summary shows the inputs of the step in their order, with no
// labels, but not the inputs that the person can change. It starts with the
// full question when the title cuts it.
func (r *stepRun) question(ctx context.Context, st job.Step) (StepQuestion, error) {
	v, inputs, err := r.askValues(ctx, st)
	if err != nil {
		return StepQuestion{}, err
	}
	pv := job.PromptValues{StepInputs: inputs, Values: job.CommandValues{Inputs: v.Inputs, Steps: v.Steps, Run: v.Run}}
	text, err := job.RenderPrompt(st.Ask, pv)
	if err != nil {
		return StepQuestion{}, err
	}
	if r.plan.Test {
		text = askTestPrefix + text
	}
	red := r.svc.Redactor(r.run.ID)
	text = strings.TrimSpace(red.String(text))
	var show []string
	if len(text) > askTitleCap {
		show = append(show, text)
	}
	for _, in := range st.Inputs {
		if st.Items != "" || !slices.ContainsFunc(st.Fields, func(f job.AskField) bool { return f.Name == in.Name }) {
			show = append(show, red.String(job.RenderValue(inputs[in.Name])))
		}
	}
	q := StepQuestion{
		Title: trunc(text, askTitleCap), Summary: trunc(strings.Join(show, "\n\n"), askSummaryCap),
		Options: st.Options, Text: st.Answer == job.AnswerText, ExpiresIn: r.askLimit(st),
	}
	switch {
	case st.OptionsFrom != "":
		q.Options, err = askOptions(v, st.OptionsFrom, red)
	case st.Items != "" || len(st.Fields) > 0:
		err = q.addItems(st, v, pv, red)
	}
	return q, err
}

// askOptions gives the options that a list of an earlier step holds, each one
// time.
func askOptions(v job.StdinValues, ref string, red *redact.Set) ([]string, error) {
	list, err := v.List(ref)
	if err != nil {
		return nil, err
	}
	var out []string
	for _, val := range list {
		o := strings.TrimSpace(red.String(job.RenderValue(val)))
		switch {
		case !scalar(val) || o == "":
			return nil, fmt.Errorf("an option of %s is not a text", ref)
		case strings.EqualFold(o, job.AnswerReject):
			return nil, fmt.Errorf("each question has Reject, but %s has the option %s", ref, o)
		case !slices.Contains(out, o):
			out = append(out, o)
		}
	}
	if n := len(out); n == 0 || n > job.MaxAskOptions {
		return nil, fmt.Errorf("%s has %d options; a question takes 1 to %d", ref, n, job.MaxAskOptions)
	}
	return out, nil
}

// askList gives the items of a question. A draft is one item, which holds
// the inputs of the step.
func askList(st job.Step, v job.StdinValues, inputs map[string]any) ([]any, error) {
	if st.Items == "" {
		return []any{inputs}, nil
	}
	list, err := v.List(st.Items)
	if err == nil && len(list) > job.MaxAskItems {
		err = fmt.Errorf("%s has %d items; a question takes at most %d", st.Items, len(list), job.MaxAskItems)
	}
	return list, err
}

// addItems puts the items of an ask step into the question, with their
// labels, all their values, and the start texts of their fields. A field with
// a longer text gets more lines.
func (q *StepQuestion) addItems(st job.Step, v job.StdinValues, pv job.PromptValues, red *redact.Set) error {
	list, err := askList(st, v, pv.StepInputs)
	if err != nil {
		return err
	}
	q.Partial = st.NoAnswer == job.NoAnswerReject
	for _, f := range st.Fields {
		q.Fields = append(q.Fields, job.AskField{Name: f.Name, Label: f.Title(), Multiline: f.Multiline})
	}
	for i, val := range list {
		it := StepAskItem{ID: strconv.Itoa(i)}
		obj, isObj := val.(map[string]any)
		if !isObj && len(st.Fields) > 0 {
			return fmt.Errorf("item %d of %s has no fields to change", i+1, st.Items)
		}
		if st.Items != "" {
			if it.Label, err = askLabel(st, pv, val, i); err != nil {
				return err
			}
			it.Label = trunc(red.String(it.Label), askTitleCap)
			it.Values = askValues(st, val, it.Label, red)
		}
		for k, f := range st.Fields {
			if !scalar(obj[f.Name]) {
				return fmt.Errorf("the field %s of item %d is not a text", f.Name, i+1)
			}
			text := red.String(job.RenderValue(obj[f.Name]))
			it.Values = append(it.Values, StepAskValue{Name: f.Name, Text: text})
			q.Fields[k].Multiline = q.Fields[k].Multiline || strings.Contains(text, "\n")
		}
		q.Items = append(q.Items, it)
	}
	return nil
}

// askValues gives the values of an item that the person reads and cannot
// change. The value of an item with no names shows only when label, which can
// be cut, does not hold all of it.
func askValues(st job.Step, val any, label string, red *redact.Set) []StepAskValue {
	obj, isObj := val.(map[string]any)
	if !isObj {
		if full := red.String(showValue(val)); strings.TrimSpace(full) != "" && strings.TrimSpace(full) != label {
			return []StepAskValue{{Name: "value", Text: full}}
		}
		return nil
	}
	var out []StepAskValue
	for _, name := range slices.Sorted(maps.Keys(obj)) {
		if obj[name] != nil && !slices.ContainsFunc(st.Fields, func(f job.AskField) bool { return f.Name == name }) {
			out = append(out, StepAskValue{Name: name, Text: red.String(showValue(obj[name]))})
		}
	}
	return out
}

// askLabel names the item at position i: its label, the text of a scalar
// item, or its number.
func askLabel(st job.Step, pv job.PromptValues, item any, i int) (string, error) {
	var label string
	if st.Label != "" && item != nil {
		var err error
		pv.Item = item
		if label, err = job.RenderPrompt(st.Label, pv); err != nil {
			return "", err
		}
	}
	if strings.TrimSpace(label) == "" && scalar(item) {
		label = job.RenderValue(item)
	}
	return cmp.Or(strings.Join(strings.Fields(label), " "), "Item "+strconv.Itoa(i+1)), nil
}

// scalar reports whether a person can read and change val as one text.
func scalar(val any) bool {
	switch val.(type) {
	case []any, map[string]any:
		return false
	}
	return true
}

// showValue is the text of a value that the person reads. A list of scalars
// joins with ", ". Another list and an object show as JSON.
func showValue(val any) string {
	list, _ := val.([]any)
	if _, isObj := val.(map[string]any); !isObj && !slices.ContainsFunc(list, func(e any) bool { return !scalar(e) }) {
		return job.RenderValue(val)
	}
	var b strings.Builder
	enc := json.NewEncoder(&b)
	enc.SetEscapeHTML(false)
	if err := enc.Encode(val); err != nil {
		return job.RenderValue(val)
	}
	return strings.TrimSpace(b.String())
}

// takeItems puts the outputs of an answer to items, or to a draft, into out
// and sets ans.Answer to the answer of the whole question. The outputs come
// from the values that the question showed, with the changes of the person.
func (r *stepRun) takeItems(ctx context.Context, st job.Step, ans *StepAnswer, out map[string]any) error {
	v, inputs, err := r.askValues(ctx, st)
	if err != nil {
		return err
	}
	list, err := askList(st, v, inputs)
	if err != nil {
		return err
	}
	red := r.svc.Redactor(r.run.ID)
	approved, rejected := []any{}, []any{}
	for i, val := range list {
		a := ans.Items[strconv.Itoa(i)]
		if !a.Approve {
			rejected = append(rejected, val)
			continue
		}
		if len(a.Fields) > 0 {
			obj, _ := val.(map[string]any)
			obj = maps.Clone(obj)
			for name, text := range a.Fields {
				// The text of the question is not a change: it can hide a secret.
				if text != red.String(job.RenderValue(obj[name])) {
					obj[name] = text
				}
			}
			val = obj
		}
		approved = append(approved, val)
	}
	ans.Answer = job.AnswerApprove
	if len(approved) == 0 {
		ans.Answer = job.AnswerReject
	}
	if st.Items != "" {
		out["approved"], out["rejected"] = approved, rejected
		return nil
	}
	for _, val := range approved {
		draft, _ := val.(map[string]any)
		for _, f := range st.Fields {
			out[f.Name] = job.RenderValue(draft[f.Name])
		}
	}
	return nil
}

// askLimit is the longest wait of an ask step. A test waits a short time.
func (r *stepRun) askLimit(st job.Step) time.Duration {
	if r.plan.Test {
		return min(st.AskLimit(), askTestLimit)
	}
	return st.AskLimit()
}

// rejected reports a step that a person rejected, or whose missing answer
// counts as Reject.
func (r RunStep) rejected() bool {
	return (r.Status == StepOK || r.Status == StepCopied) && (r.EndReason == StepEndRejected || r.EndReason == StepEndNoAnswer)
}

// span gives the positions of the first and the last step that the run runs.
func (p StepRunPlan) span() (first, last int) {
	last = len(p.Steps) - 1
	if i, ok := planIndex(p, p.StartAt); ok {
		first = i
	}
	if i, ok := planIndex(p, p.StopAfter); ok {
		last = i
	}
	return first, last
}

// asks reports whether the run has an ask step.
func (p StepRunPlan) asks() bool {
	first, last := p.span()
	return slices.ContainsFunc(p.Steps[first:last+1], func(st job.Step) bool { return st.Type() == job.StepAsk })
}

// tests reports whether the run is a test of st.
func (p StepRunPlan) tests(st job.Step) bool { return p.Test && st.ID == p.StopAfter }

// held reports whether st must not run after rejects, the steps that gave
// Reject. A test runs its own step in all cases.
func (p StepRunPlan) held(st job.Step, rejects []string) bool {
	return !p.tests(st) && slices.ContainsFunc(rejects, func(id string) bool { return !st.HandlesAnswer(id) })
}

// answerRead reports whether a step from first to last reads the answer of
// the step askID. A step that only calls always() does not. The step of a
// test counts as a reader.
func (p StepRunPlan) answerRead(askID string, first, last int) bool {
	return slices.ContainsFunc(p.Steps[min(first, last+1):last+1], func(st job.Step) bool { return p.tests(st) || st.ReadsAnswer(askID) })
}

// endsQuiet reports whether row, the last one of step i, stops the run with
// no failure: a false check, or a Reject that no later step reads. A run that
// starts after a false check passes it.
func (p StepRunPlan) endsQuiet(row RunStep, i int) bool {
	first, last := p.span()
	if row.EndReason == StepEndNoMatch {
		return row.Status != StepCopied
	}
	return row.rejected() && !p.answerRead(row.StepID, max(i+1, first), last)
}

// quietEnd gives the position of the first step that stopped the run quietly.
func (p StepRunPlan) quietEnd(rows []RunStep) (int, bool) {
	latest := latestRows(rows)
	for i, st := range p.Steps {
		if p.endsQuiet(latest[st.ID], i) {
			return i, true
		}
	}
	return 0, false
}
