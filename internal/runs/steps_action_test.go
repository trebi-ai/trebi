package runs_test

import (
	"context"
	"slices"
	"strings"
	"sync"
	"testing"

	"github.com/trebi-ai/trebi/internal/job"
	"github.com/trebi-ai/trebi/internal/requests"
	"github.com/trebi-ai/trebi/internal/runs"
	"github.com/trebi-ai/trebi/internal/waittest"
)

// stepActions is a fake of the actions of connections. do does the action and
// gets the number of the call. ask says that the action needs an approval.
type stepActions struct {
	do     func(ctx context.Context, c runs.ActionCall, n int) (runs.ActionResult, error)
	ask    bool
	repeat bool
	req    *requests.Service

	mu      sync.Mutex
	calls   []runs.ActionCall
	asked   string // the request of the action
	stopped []string
}

func (a *stepActions) RunAction(ctx context.Context, c runs.ActionCall) (runs.ActionResult, error) {
	a.mu.Lock()
	asked := a.asked
	a.mu.Unlock()
	if c.RequestID != "" {
		err := a.req.AskStep(ctx, c.Run.ID, c.RequestID, runs.StepQuestion{Title: "Create an issue?", ExpiresIn: job.DefaultAskTimeout})
		a.mu.Lock()
		a.asked = c.RequestID
		a.mu.Unlock()
		return runs.ActionResult{NeedsApproval: true}, err
	}
	if a.ask {
		if asked == "" {
			return runs.ActionResult{NeedsApproval: true}, nil
		}
		if ans, err := a.req.StepAnswer(ctx, asked); err != nil || ans.Answer != "approve" {
			return runs.ActionResult{NeedsApproval: true}, err
		}
	}
	a.mu.Lock()
	a.calls = append(a.calls, c)
	n := len(a.calls)
	a.mu.Unlock()
	return a.do(ctx, c, n)
}

func (a *stepActions) CanRepeat(context.Context, runs.ActionCall) bool { return a.repeat }

func (a *stepActions) StopAction(_ context.Context, c runs.ActionCall) {
	a.mu.Lock()
	defer a.mu.Unlock()
	a.stopped = append(a.stopped, c.Step.ID)
}

// done gives the calls that did the action.
func (a *stepActions) done() []runs.ActionCall {
	a.mu.Lock()
	defer a.mu.Unlock()
	return slices.Clone(a.calls)
}

// wireActions gives svc the fake actions with the requests service of ask
// steps.
func (p *promptStack) wireActions(t *testing.T, svc *runs.Service, a *stepActions) *requests.Service {
	t.Helper()
	a.req = p.wireAsk(t, svc, true)
	svc.SetStepActions(a)
	svc.WithActions(newStepConns(t))
	return a.req
}

// TestActionStepRestart: a restart goes on with the wait for the approval and
// with an action that does no harm two times. It never repeats another action.
func TestActionStepRestart(t *testing.T) {
	// cut is an action that the restart stops in the middle.
	cut := func(ctx context.Context, _ runs.ActionCall, n int) (runs.ActionResult, error) {
		if n == 1 {
			<-ctx.Done()
			return runs.ActionResult{}, ctx.Err()
		}
		return runs.ActionResult{Output: []byte(`{"url":"u1"}`)}, nil
	}
	for _, tc := range []struct {
		name  string
		act   *stepActions
		calls int
		end   runs.StepEnd
		text  string
	}{
		{"it waits for a person", &stepActions{ask: true, do: gives(`{"url":"u1"}`)}, 1, runs.StepEndExit, ""},
		{"it can repeat", &stepActions{repeat: true, do: cut}, 2, runs.StepEndExit, ""},
		{"it cannot repeat", &stepActions{do: cut}, 1, runs.StepEndLost,
			"Trebi restarted during the action. Look at chat before you retry: the action can be done."},
	} {
		t.Run(tc.name, func(t *testing.T) {
			ran := t.TempDir() + "/ran"
			p := promptFixture(t, actionSteps(ran, "\n    retry: {attempts: 3, delay: 10ms}"), fakeDone, nil)
			ctx := context.Background()
			act := tc.act
			req := p.wireActions(t, p.svc, act)
			run := launchPrompt(t, p, withChat)
			id := ""
			if act.ask {
				id = waitAsked(t, req, run.ID).ID
			} else {
				waittest.Until(t, "the action to start", func() bool { return len(act.done()) == 1 })
			}
			p.svc.DetachStepRuns(ctx)

			svc := p.restart(t)
			req = p.wireActions(t, svc, act)
			svc.RecoverSteps(ctx)
			if act.ask {
				if r := waitAsked(t, req, run.ID); r.ID != id {
					t.Fatalf("request %s, want %s", r.ID, id)
				}
				answerAs(t, req, id, requests.FormAnswer{Decision: requests.DecisionApprove})
			}
			waitTerminal(t, svc, run.ID)
			row := stepOne(t, svc, run.ID, "act") // one try in each case
			if row.EndReason != tc.end || row.Error != tc.text || (row.Status == runs.StepOK) != (tc.text == "") {
				t.Fatalf("row: %+v", row)
			}
			if n := len(act.done()); n != tc.calls {
				t.Fatalf("the action ran %d times, want %d", n, tc.calls)
			}
			ranOnce(t, ran)
		})
	}
}

// TestActionStepKill: a stop drops the message of the step and ends its row.
func TestActionStepKill(t *testing.T) {
	act := &stepActions{do: func(ctx context.Context, _ runs.ActionCall, _ int) (runs.ActionResult, error) {
		<-ctx.Done()
		return runs.ActionResult{}, ctx.Err()
	}}
	p := promptFixture(t, actionSteps(t.TempDir()+"/ran", "\n    retry: 3"), fakeDone, nil)
	p.wireActions(t, p.svc, act)
	run := launchPrompt(t, p, withChat)
	waittest.Until(t, "the action to start", func() bool { return len(act.done()) == 1 })
	if err := p.svc.Kill(context.Background(), run.ID); err != nil {
		t.Fatal(err)
	}
	waitTerminal(t, p.svc, run.ID)
	if row := stepOne(t, p.svc, run.ID, "act"); row.Status != runs.StepFailed || row.EndReason != runs.StepEndKill {
		t.Fatalf("row: %+v", row)
	}
	act.mu.Lock()
	defer act.mu.Unlock()
	if !slices.Equal(act.stopped, []string{"act"}) || len(act.calls) != 1 {
		t.Fatalf("stopped %v, calls %d", act.stopped, len(act.calls))
	}
}

// TestActionStep: an action step gives its values to the next step, and each
// failure ends the step with its reason and its text.
func TestActionStep(t *testing.T) {
	const url = "\n    outputs: {url: {type: string, required: true}}"
	three, unknown := 3, 76
	fails := func(e runs.ActionError) func(context.Context, runs.ActionCall, int) (runs.ActionResult, error) {
		return func(context.Context, runs.ActionCall, int) (runs.ActionResult, error) { return runs.ActionResult{}, &e }
	}
	failsOnce := func(e runs.ActionError) func(context.Context, runs.ActionCall, int) (runs.ActionResult, error) {
		return func(_ context.Context, _ runs.ActionCall, n int) (runs.ActionResult, error) {
			if n == 1 {
				return runs.ActionResult{}, &e
			}
			return runs.ActionResult{Output: []byte(`{"url":"u1"}`)}, nil
		}
	}
	for _, tc := range []struct {
		name, keys string
		act        *stepActions
		// close closes the request of an action that needs an approval.
		close  func(t *testing.T, p *promptStack, req *requests.Service, id string)
		status runs.StepStatus
		end    runs.StepEnd
		text   string // the start of the error of the last try
		calls  int
		tries  int
		log    string // a part of the log of the last try
		first  bool   // the action is the first step of the job
	}{
		{name: "outputs", keys: url, act: &stepActions{do: gives(`{"url":"u1","note":"chat-secret-1"}`)},
			status: runs.StepOK, end: runs.StepEndExit, calls: 1, tries: 1, log: "Result: ok"},
		{name: "a dropped field", keys: url, act: &stepActions{do: gives(`{"url":"u1","count":3}`)},
			status: runs.StepOK, end: runs.StepEndExit, calls: 1, tries: 1, log: "count]"},
		{name: "a missing output", keys: url, act: &stepActions{do: gives(`{}`)},
			status: runs.StepFailed, end: runs.StepEndOutput, calls: 1, tries: 1},
		{name: "retry", keys: url + "\n    retry: {attempts: 3, delay: 10ms, on_exit: [3]}",
			act:    &stepActions{do: failsOnce(runs.ActionError{Text: "the service is busy", ExitCode: &three})},
			status: runs.StepOK, end: runs.StepEndExit, calls: 2, tries: 2},
		{name: "retry after the time limit", keys: url + "\n    retry: {attempts: 3, delay: 10ms}",
			act:    &stepActions{do: failsOnce(runs.ActionError{Text: "No answer", TimedOut: true})},
			status: runs.StepOK, end: runs.StepEndExit, calls: 2, tries: 2},
		{name: "a final failure", keys: "\n    retry: {attempts: 3, delay: 10ms}",
			act:    &stepActions{do: fails(runs.ActionError{Text: "bad token chat-secret-1", ExitCode: &three, Final: true})},
			status: runs.StepFailed, end: runs.StepEndExit, text: "bad token ", calls: 1, tries: 1, log: "Result: bad token "},
		{name: "an unknown end", keys: "\n    retry: {attempts: 3, delay: 10ms, on_exit: [76]}",
			act:    &stepActions{do: fails(runs.ActionError{Text: "The page closed.", ExitCode: &unknown, Final: true})},
			status: runs.StepFailed, end: runs.StepEndExit, text: "The page closed.", calls: 1, tries: 1},
		{name: "a final time limit", keys: "\n    retry: {attempts: 3, delay: 10ms}",
			act:    &stepActions{do: fails(runs.ActionError{Text: "It can be done.", TimedOut: true, Final: true})},
			status: runs.StepFailed, end: runs.StepEndTimeout, text: "It can be done.", calls: 1, tries: 1},
		{name: "no access",
			act:    &stepActions{do: fails(runs.ActionError{Text: "x", Final: true, Refused: &runs.AccessEntry{ID: "c1", Slug: "chat", Title: "Chat"}})},
			status: runs.StepFailed, end: runs.StepEndAccess, text: "This job has no access to Chat.", calls: 1, tries: 1},
		{name: "held", act: &stepActions{do: func(context.Context, runs.ActionCall, int) (runs.ActionResult, error) {
			return runs.ActionResult{Output: []byte(`{"status":"pending"}`), HeldID: "item1"}, nil
		}}, status: runs.StepOK, end: runs.StepEndExit, calls: 1, tries: 1, log: "Result: Held for a person"},
		{name: "approve", keys: url, act: &stepActions{ask: true, do: gives(`{"url":"u1"}`)},
			close: func(t *testing.T, _ *promptStack, req *requests.Service, id string) {
				answerAs(t, req, id, requests.FormAnswer{Decision: requests.DecisionApprove})
			}, status: runs.StepOK, end: runs.StepEndExit, calls: 1, tries: 1, log: "Result: ok", first: true},
		{name: "reject", keys: "\n    retry: {attempts: 3, delay: 10ms}", act: &stepActions{ask: true, do: gives(`{}`)},
			close: func(t *testing.T, _ *promptStack, req *requests.Service, id string) {
				answerAs(t, req, id, requests.FormAnswer{Decision: requests.DecisionReject, Note: "not now"})
			}, status: runs.StepFailed, end: runs.StepEndRejected, text: "A person rejected the action: not now", tries: 1,
			log: "Result: A person rejected the action: not now", first: true},
		{name: "expire", keys: "\n    retry: {attempts: 3, delay: 10ms}", act: &stepActions{ask: true, do: gives(`{}`)},
			close:  func(t *testing.T, p *promptStack, _ *requests.Service, _ string) { p.sweepLater(t, p.svc) },
			status: runs.StepFailed, end: runs.StepEndNoAnswer, text: "No answer in ", tries: 1},
		{name: "a failed render", act: &stepActions{do: gives(`{}`)},
			status: runs.StepFailed, end: runs.StepEndSpawn, tries: 1},
	} {
		t.Run(tc.name, func(t *testing.T) {
			ran := t.TempDir() + "/ran"
			md := actionSteps(ran, tc.keys, "id: b\n    run: echo {{ steps.act.url }}")
			switch {
			case tc.name == "a failed render":
				md = strings.Replace(actionSteps(ran, tc.keys), "id: a\n", "id: a\n    if: 'false'\n", 1)
			case !strings.Contains(tc.keys, "url"):
				md = actionSteps(ran, tc.keys)
			}
			if tc.first {
				_, act, _ := strings.Cut(md, "  - id: act")
				md = stepText("id: act" + strings.TrimSuffix(strings.Replace(act, "steps.a.title", "Disk full", 1), "\n---\n"))
			}
			p := promptFixture(t, md, fakeDone, nil)
			act := tc.act
			req := p.wireActions(t, p.svc, act)
			run := launchPrompt(t, p, withChat)
			if tc.close != nil {
				id := waitAsked(t, req, run.ID).ID
				tc.close(t, p, req, id)
			}
			done := waitTerminal(t, p.svc, run.ID)
			if want := tc.status == runs.StepOK; (done.Status == runs.StatusComplete) != want {
				t.Fatalf("run: %s/%s", done.Status, done.EndReason)
			}
			rows := slices.DeleteFunc(stepRows(t, p.svc, run.ID), func(r runs.RunStep) bool { return r.StepID != "act" })
			if len(rows) != tc.tries {
				t.Fatalf("%d tries, want %d: %+v", len(rows), tc.tries, rows)
			}
			row := rows[len(rows)-1]
			if row.Status != tc.status || row.EndReason != tc.end || !strings.HasPrefix(row.Error, tc.text) || row.Waiting ||
				strings.Contains(row.Error, "chat-secret-1") {
				t.Fatalf("row: %+v", row)
			}
			calls := act.done()
			if len(calls) != tc.calls {
				t.Fatalf("the action ran %d times, want %d", len(calls), tc.calls)
			}
			for i, c := range calls {
				if c.Input["title"] != "Disk full" || c.Try != i+1 || c.AfterTimeout != (i == 1 && rows[0].EndReason == runs.StepEndTimeout) {
					t.Fatalf("call %d: %+v", i+1, c)
				}
			}
			if tc.status == runs.StepOK && strings.Contains(tc.keys, "url") {
				if out := stepFile(t, p.svc, run.ID, "b", false); out != "u1" {
					t.Fatalf("step b printed %q", out)
				}
			}
			if tc.end == runs.StepEndSpawn {
				return // no call, so no files
			}
			log, out := stepFile(t, p.svc, run.ID, "act", true), stepFile(t, p.svc, run.ID, "act", false)
			if !strings.Contains(log, "Connection: chat\nAction: create\nInputs: title\n") || !strings.Contains(log, tc.log) {
				t.Fatalf("log: %s", log)
			}
			if strings.Contains(log+out, "chat-secret-1") || strings.Contains(log, "Disk full") {
				t.Fatalf("the files show a secret or an input value:\n%s\n%s", log, out)
			}
			views, err := p.svc.StepViews(context.Background(), done, 0)
			if err != nil {
				t.Fatal(err)
			}
			view := views[slices.IndexFunc(views, func(v runs.RunStepView) bool { return v.Step == "act" })]
			if view.Connection != "chat" || view.Action != "create" {
				t.Fatalf("view: %+v", view)
			}
			if held := tc.name == "held"; held != (row.HeldID == "item1") || held != (view.Summary == "Held for a person") {
				t.Fatalf("held id %q, summary %q", row.HeldID, view.Summary)
			}
		})
	}
}

// TestActionStepLogin: a missing login ends the step with no other try, and a
// retry of the run starts at that step.
func TestActionStepLogin(t *testing.T) {
	const text = "Log in to shop.example.com in your browser, then run again."
	p := promptFixture(t, actionSteps(t.TempDir()+"/ran", "\n    retry: {attempts: 3, delay: 10ms}"), fakeDone, nil)
	act := &stepActions{do: func(_ context.Context, _ runs.ActionCall, n int) (runs.ActionResult, error) {
		if n == 1 {
			return runs.ActionResult{}, &runs.ActionError{Text: text, Login: true, Final: true}
		}
		return runs.ActionResult{Output: []byte(`{}`)}, nil
	}}
	p.wireActions(t, p.svc, act)
	prev := waitTerminal(t, p.svc, launchPrompt(t, p, withChat).ID)
	row := stepOne(t, p.svc, prev.ID, "act")
	if prev.Status != runs.StatusFailed || prev.EndReason != runs.EndStep || row.Status != runs.StepFailed ||
		row.EndReason != runs.StepEndLogin || row.Error != text {
		t.Fatalf("run %s/%s, row %+v", prev.Status, prev.EndReason, row)
	}
	next, err := p.svc.RetryFrom(context.Background(), prev, "", runs.LaunchOpts{CreateOpts: runs.CreateOpts{
		WorkspaceID: prev.Workspace, JobID: prev.JobID, JobName: prev.JobName, Kind: runs.KindJob, Runtime: runs.RuntimeSteps, WorkingDir: t.TempDir(),
	}, JobConnectors: []string{"chat"}})
	if err != nil {
		t.Fatal(err)
	}
	if done := waitTerminal(t, p.svc, next.ID); done.Status != runs.StatusComplete || done.FromStep != "act" || len(act.done()) != 2 {
		t.Fatalf("retry: %s from %q, %d calls", done.Status, done.FromStep, len(act.done()))
	}
}

// gives is an action that works with the output out.
func gives(out string) func(context.Context, runs.ActionCall, int) (runs.ActionResult, error) {
	return func(context.Context, runs.ActionCall, int) (runs.ActionResult, error) {
		return runs.ActionResult{Output: []byte(out)}, nil
	}
}

// actionSteps is a job with the step a, the action step act with more keys,
// and the steps after it.
func actionSteps(ran, keys string, after ...string) string {
	return stepText(append([]string{
		"id: a\n    run: echo x >> " + ran + "; echo '{\"title\":\"Disk full\"}'\n    outputs: {title: {type: string, required: true}}",
		"id: act\n    connection: chat\n    action: create\n    inputs: {title: steps.a.title}" + keys,
	}, after...)...)
}

// withChat gives the run the connection of the action steps.
func withChat(o *runs.LaunchOpts) { o.JobConnectors = []string{"chat"} }
