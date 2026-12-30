package runs

import (
	"context"
	"errors"
	"slices"
	"strings"
	"time"

	"github.com/oklog/ulid/v2"

	"github.com/trebi-ai/trebi/internal/job"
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
// person. stopped is true when ctx ended.
func (r *stepRun) runAskTry(ctx context.Context, st job.Step, row RunStep) (stopped bool) {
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
	switch {
	case ctx.Err() != nil, err == nil && ans.State == StepAskCancelled:
		return true // the end of the run writes the row
	case err != nil:
		return r.spawnFail(ctx, row, stepSpawnText+err.Error(), true)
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
		row.Outputs = map[string]any{"answer": ans.Answer, "note": ans.Note}
	}
	if r.write(ctx, row, true, stepEndedEvent(r.run, row)) {
		return true
	}
	if err := r.svc.asker.AnswerTaken(ctx, row.RequestID); err != nil {
		r.svc.log.Warn("mark the answer of a step", "run_id", r.run.ID, "request_id", row.RequestID, "err", err)
	}
	return false
}

// question builds the question of an ask step from the values of the steps
// before it. The summary shows the inputs of the step in their order, with no
// labels. It starts with the full question when the title cuts it.
func (r *stepRun) question(ctx context.Context, st job.Step) (StepQuestion, error) {
	rows, err := r.svc.RunSteps(ctx, r.run.ID)
	if err != nil {
		return StepQuestion{}, err
	}
	sc := r.scope(rows)
	inputs, err := st.InputValues(job.StdinValues{Inputs: r.run.Inputs, Declared: r.plan.Inputs, Steps: sc.Steps, Run: sc.Run})
	if err != nil {
		return StepQuestion{}, err
	}
	text, err := job.RenderPrompt(st.Ask, job.PromptValues{StepInputs: inputs,
		Values: job.CommandValues{Inputs: r.run.Inputs, Steps: sc.Steps, Run: sc.Run}})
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
		show = append(show, red.String(job.RenderValue(inputs[in.Name])))
	}
	return StepQuestion{
		Title: trunc(text, askTitleCap), Summary: trunc(strings.Join(show, "\n\n"), askSummaryCap),
		Options: st.Options, Text: st.Answer == job.AnswerText, ExpiresIn: r.askLimit(st),
	}, nil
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
