package runs_test

import (
	"context"
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"reflect"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/trebi-ai/trebi/internal/entitle"
	"github.com/trebi-ai/trebi/internal/job"
	"github.com/trebi-ai/trebi/internal/launch"
	"github.com/trebi-ai/trebi/internal/requests"
	"github.com/trebi-ai/trebi/internal/runs"
	"github.com/trebi-ai/trebi/internal/tools"
	"github.com/trebi-ai/trebi/internal/waittest"
)

// proGrant grants requests while pro is true.
type proGrant struct{ pro bool }

func (g proGrant) Entitlement() entitle.State {
	if !g.pro {
		return entitle.State{Linked: true, Plan: "free"}
	}
	return entitle.State{Linked: true, Plan: "pro_cloud", Features: []entitle.Feature{entitle.Requests}}
}

// TestStepRunNeverParks: a command step cannot open a request, and an item of
// another gate does not park the run or run the steps again.
func TestStepRunNeverParks(t *testing.T) {
	dir := t.TempDir()
	ran, open := filepath.Join(dir, "ran"), filepath.Join(dir, "open")
	p := promptFixture(t, stepText(
		"id: a\n    run: echo x >> "+ran,
		"id: b\n    run: while [ ! -f "+open+" ]; do sleep 0.02; done",
	), fakeDone, nil)
	ctx := context.Background()
	req := requests.NewService(p.st, p.svc, proGrant{true}, requests.NewReportStore(t.TempDir()), requests.Options{})
	ask := &readyGate{name: runs.GateAsk, d: []runs.ParkDelivery{{Gate: runs.GateAsk, Prompt: "reply", Reason: runs.ReasonReply}}}
	p.svc.SetParker(runs.NewParker(p.svc, launch.NewLauncher(p.wss, p.svc), req, ask))

	run := launchPrompt(t, p)
	waittest.Until(t, "step b to start", func() bool { return len(stepRows(t, p.svc, run.ID)) == 2 })
	form := requests.CreateOpts{Forms: []requests.FormOpts{{Type: requests.TypeConfirm, Title: "Send?"}}}
	if _, err := req.Create(ctx, tools.Actor{RunID: run.ID}, form); !errors.Is(err, requests.ErrStepRun) {
		t.Fatalf("a request of a command step: %v, want ErrStepRun", err)
	}
	if err := os.WriteFile(open, nil, 0o600); err != nil {
		t.Fatal(err)
	}
	if done := waitTerminal(t, p.svc, run.ID); done.Status != runs.StatusComplete {
		t.Fatalf("run: %s/%s", done.Status, done.EndReason)
	}
	if _, err := p.svc.Deliver(ctx, run.ID); err != nil {
		t.Fatal(err)
	}
	list, err := p.svc.List(ctx, runs.ListOpts{Limit: 10})
	if err != nil {
		t.Fatal(err)
	}
	raw, err := os.ReadFile(ran)
	if err != nil {
		t.Fatal(err)
	}
	if n := strings.Count(string(raw), "x"); n != 1 || len(list) != 1 {
		t.Fatalf("step a ran %d times in %d runs, want 1 time in 1 run", n, len(list))
	}
}

// TestAskStepContinues: the run waits for the answer, and the next step of
// the same run reads it.
func TestAskStepContinues(t *testing.T) {
	ran := filepath.Join(t.TempDir(), "ran")
	const next = "id: b\n    run: printf '%s|%s' {{ steps.ask.answer }} {{ steps.ask.note }}"
	for _, tc := range []struct {
		name, ask string
		answer    requests.FormAnswer
		typ       requests.Type
		out, sum  string
	}{
		{"approve", "ask: Open an issue for {{ title }}?\n    inputs: {title: steps.a.title}",
			requests.FormAnswer{Decision: requests.DecisionApprove, Note: "go"}, requests.TypeConfirm, "approve|go", "Approve"},
		{"a list", "ask: Which one?\n    options: [One day, Two days]",
			requests.FormAnswer{Decision: requests.DecisionChoose, Choices: []string{"Two days"}}, requests.TypeChoose, "Two days|", "Two days"},
		{"a text", "ask: What is the title?\n    answer: text",
			requests.FormAnswer{Decision: requests.DecisionSubmit, Values: []byte(`{"answer":"Hello"}`)}, requests.TypeForm, "Hello|", "Text"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			_ = os.Remove(ran)
			p := promptFixture(t, askSteps(ran, tc.ask, next), fakeDone, nil)
			ctx := context.Background()
			req := p.wireAsk(t, p.svc, true)
			run := launchPrompt(t, p)
			r := waitAsked(t, req, run.ID)
			if r.Source != requests.SourceStep || r.Forms[0].Type != tc.typ {
				t.Fatalf("request: source %q, type %s", r.Source, r.Forms[0].Type)
			}
			if tc.name == "approve" && (r.Title != "Open an issue for Disk full?" || r.Summary != "Disk full") {
				t.Fatalf("title %q, summary %q", r.Title, r.Summary)
			}
			if left := time.Until(*r.ExpiresAt); left < 23*time.Hour || left > 24*time.Hour {
				t.Fatalf("the question expires in %s, want 24 h", left)
			}
			answerAs(t, req, r.ID, tc.answer)
			if done := waitTerminal(t, p.svc, run.ID); done.Status != runs.StatusComplete {
				t.Fatalf("run: %s/%s", done.Status, done.EndReason)
			}
			row := stepOne(t, p.svc, run.ID, "ask")
			if row.Status != runs.StepOK || row.EndReason != runs.StepEndAnswered || row.RequestID != r.ID {
				t.Fatalf("row: %+v", row)
			}
			if out := stepFile(t, p.svc, run.ID, "b", false); out != tc.out {
				t.Fatalf("step b printed %q, want %q", out, tc.out)
			}
			ranOnce(t, ran)
			if list, err := p.svc.List(ctx, runs.ListOpts{Limit: 10}); err != nil || len(list) != 1 {
				t.Fatalf("%d runs, err %v, want 1 run", len(list), err)
			}
			if r, err := req.Get(ctx, r.ID); err != nil || r.DeliveryState != requests.DeliveryDelivered {
				t.Fatalf("delivery %q, err %v", r.DeliveryState, err)
			}
			if attrs := busAttrs(t, p.st, "step.asked", run.ID); !strings.Contains(attrs, `"request_id":"`+r.ID+`"`) || !strings.Contains(attrs, `"step":"ask"`) {
				t.Fatalf("step.asked attrs: %s", attrs)
			}
			views, err := p.svc.StepViews(ctx, waitTerminal(t, p.svc, run.ID), 0)
			if err != nil || views[1].Summary != tc.sum || views[1].RequestID != r.ID || views[1].Waiting {
				t.Fatalf("view: %+v, err %v", views[1], err)
			}
		})
	}
}

// TestAskStepItems: one question holds a list or a draft. The next steps read
// the answer to each item, with the texts that the person changed.
func TestAskStepItems(t *testing.T) {
	const leads = `{"items":[{"org":"Acme","draft":"Hi","n":7},{"org":"Bolt","draft":"Hey","n":8},{"org":"Core","draft":"Yo","n":9}]}`
	const review = "ask: Which leads?\n    items: steps.a.items\n    label: '{{ item.org }}'\n    fields: [draft]"
	const split = "id: b\n    run: cat\n    inputs: {ok: steps.ask.approved, no: steps.ask.rejected, note: steps.ask.note}"
	submit := func(values string) *requests.FormAnswer {
		return &requests.FormAnswer{Decision: requests.DecisionSubmit, Values: []byte(values), Note: "n"}
	}
	long := strings.Repeat("0123456789", 25)
	many := `{"items":[0` + strings.Repeat(",0", job.MaxAskItems) + `]}`
	for _, tc := range []struct {
		name, items, ask, next string
		answer                 *requests.FormAnswer // nil: the step asks nothing
		form                   string               // the items of the form
		end                    runs.StepEnd
		out, sum               string // the printed output of b, or the error of the ask step
	}{
		{"a list", leads, review, split,
			submit(`{"0":{"decision":"approve","fields":{"draft":"Hello"}},"1":{"decision":"reject"},"2":{"decision":"approve"}}`),
			`[{"id":"0","label":"Acme","values":[{"name":"n","text":"7"},{"name":"org","text":"Acme"},{"name":"draft","text":"Hi"}]},` +
				`{"id":"1","label":"Bolt","values":[{"name":"n","text":"8"},{"name":"org","text":"Bolt"},{"name":"draft","text":"Hey"}]},` +
				`{"id":"2","label":"Core","values":[{"name":"n","text":"9"},{"name":"org","text":"Core"},{"name":"draft","text":"Yo"}]}]`,
			runs.StepEndAnswered,
			`{"no":[{"draft":"Hey","n":8,"org":"Bolt"}],"note":"n","ok":[{"draft":"Hello","n":7,"org":"Acme"},{"draft":"Yo","n":9,"org":"Core"}]}`,
			"2 approved, 1 rejected"},
		{"a text that did not change", `{"items":[{"n":7}]}`, "ask: OK?\n    items: steps.a.items\n    fields: [n]", split,
			submit(`{"0":{"decision":"approve","fields":{"n":"7"}}}`), `[{"id":"0","label":"Item 1","values":[{"name":"n","text":"7"}]}]`,
			runs.StepEndAnswered, `{"no":[],"note":"n","ok":[{"n":7}]}`, "1 approved, 0 rejected"},
		{"items with no fields", `{"items":["One",2]}`, "ask: OK?\n    items: steps.a.items\n    no_answer: reject", split,
			submit(`{"1":{"decision":"approve"}}`), `[{"id":"0","label":"One"},{"id":"1","label":"2"}]`,
			runs.StepEndAnswered, `{"no":["One"],"note":"n","ok":[2]}`, "1 approved, 1 rejected"},
		{"list and object fields", `{"items":[{"cc":[],"no":null,"parts":[{"n":"<a>"}],"to":["a@x.example","b@x.example"],"who":{"id":7}}]}`,
			"ask: OK?\n    items: steps.a.items", split, submit(`{"0":{"decision":"approve"}}`),
			`[{"id":"0","label":"Item 1","values":[{"name":"cc","text":""},{"name":"parts","text":"[{\"n\":\"\u003ca\u003e\"}]"},` +
				`{"name":"to","text":"a@x.example, b@x.example"},{"name":"who","text":"{\"id\":7}"}]}]`,
			runs.StepEndAnswered, `{"no":[],"note":"n","ok":[{"cc":[],"no":null,"parts":[{"n":"\u003ca\u003e"}],"to":["a@x.example","b@x.example"],"who":{"id":7}}]}`,
			"1 approved, 0 rejected"},
		{"items that a label does not show", `{"items":["` + long + `",[["a"],["b"]]]}`, "ask: OK?\n    items: steps.a.items", split,
			submit(`{"0":{"decision":"reject"},"1":{"decision":"approve"}}`),
			`[{"id":"0","label":"` + long[:200] + `","values":[{"name":"value","text":"` + long + `"}]},` +
				`{"id":"1","label":"Item 2","values":[{"name":"value","text":"[[\"a\"],[\"b\"]]"}]}]`,
			runs.StepEndAnswered, `{"no":["` + long + `"],"note":"n","ok":[[["a"],["b"]]]}`, "1 approved, 1 rejected"},
		{"a draft", `{"items":["Dear all"]}`, "ask: Send it?\n    fields: [text]\n    inputs: {text: '{{ steps.a.items }}'}",
			"id: b\n    run: cat\n    inputs: {answer: steps.ask.answer, text: steps.ask.text}",
			submit(`{"0":{"decision":"approve","fields":{"text":"Dear team"}}}`), `[{"id":"0","values":[{"name":"text","text":"Dear all"}]}]`,
			runs.StepEndAnswered, `{"answer":"approve","text":"Dear team"}`, "Approve"},
		{"options of a list", `{"items":["One day","Two days","One day"]}`, "ask: When?\n    options: steps.a.items",
			"id: b\n    run: echo {{ steps.ask.answer }}",
			&requests.FormAnswer{Decision: requests.DecisionChoose, Choices: []string{"Two days"}}, "", runs.StepEndAnswered, "Two days", "Two days"},
		{"an empty list", `{"items":[]}`, review, split, nil, "", runs.StepEndNoItems, `{"no":[],"note":"","ok":[]}`, "Nothing to ask"},
		{"too many items", many, "ask: OK?\n    items: steps.a.items", split, nil, "", runs.StepEndSpawn, "has 201 items; a question takes at most 200", ""},
		{"a field that is not a text", `{"items":[{"draft":["a"]}]}`, review, split, nil, "", runs.StepEndSpawn, "the field draft of item 1 is not a text", ""},
		{"items that are too long", `{"items":["x"'"$(for i in $(seq 199); do printf ',"%05240d"' 1; done)"']}`, "ask: OK?\n    items: steps.a.items", split, nil, "", runs.StepEndSpawn, "did not start: the items are longer than 1048576 bytes", ""},
		{"no options", `{"items":[]}`, "ask: When?\n    options: steps.a.items", split[:0], nil, "", runs.StepEndSpawn, "has 0 options; a question takes 1 to 50", ""},
		{"the option Reject", `{"items":["One","reject"]}`, "ask: When?\n    options: steps.a.items", split[:0], nil, "", runs.StepEndSpawn, "has the option reject", ""},
	} {
		t.Run(tc.name, func(t *testing.T) {
			steps := []string{listStep(tc.items), "id: ask\n    " + tc.ask}
			if tc.next != "" {
				steps = append(steps, tc.next)
			}
			p := promptFixture(t, stepText(steps...), fakeDone, nil)
			ctx := context.Background()
			req := p.wireAsk(t, p.svc, true)
			run := launchPrompt(t, p)
			if tc.answer != nil {
				r := waitAsked(t, req, run.ID)
				if raw, err := json.Marshal(r.Forms[0].Payload.Items); err != nil || tc.form != "" && string(raw) != tc.form {
					t.Fatalf("items: %s, err %v", raw, err)
				}
				answerAs(t, req, r.ID, *tc.answer)
			}
			done := waitTerminal(t, p.svc, run.ID)
			row := stepOne(t, p.svc, run.ID, "ask")
			if row.EndReason != tc.end {
				t.Fatalf("row: %+v", row)
			}
			if tc.end == runs.StepEndSpawn {
				if row.Status != runs.StepFailed || !strings.Contains(row.Error, tc.out) {
					t.Fatalf("row: %s, error %q", row.Status, row.Error)
				}
				return
			}
			if out := stepFile(t, p.svc, run.ID, "b", false); done.Status != runs.StatusComplete || out != tc.out {
				t.Fatalf("run %s, step b printed %q, want %q", done.Status, out, tc.out)
			}
			if views, err := p.svc.StepViews(ctx, done, 0); err != nil || views[1].Summary != tc.sum {
				t.Fatalf("view: %+v, err %v", views[1], err)
			}
			if list, _, err := req.List(ctx, requests.ListOpts{}); err != nil || (len(list) == 0) != (tc.answer == nil) {
				t.Fatalf("%d requests, err %v", len(list), err)
			}
		})
	}
}

// TestAskStepReject: a Reject ends the run as skipped, unless a later step
// reads the answer.
func TestAskStepReject(t *testing.T) {
	for _, tc := range []struct {
		name  string
		after []string
		want  runs.Status
		end   runs.EndReason
		ran   []string // the steps with a row
		items bool     // the question holds a list
	}{
		{"no step reads the rejected items", []string{"id: b\n    run: echo b"}, runs.StatusSkipped, runs.EndCheck, []string{"a", "ask"}, true},
		{"a step reads the rejected items", []string{"id: b\n    run: echo b", "id: c\n    run: cat\n    inputs: {no: steps.ask.rejected}"},
			runs.StatusComplete, runs.EndResult, []string{"a", "ask", "c"}, true},
		{"no step reads the answer", []string{"id: b\n    run: echo b"}, runs.StatusSkipped, runs.EndCheck, []string{"a", "ask"}, false},
		{"a step reads the answer", []string{"id: b\n    run: echo b", "id: c\n    run: echo c\n    if: steps.ask.answer == \"reject\""},
			runs.StatusComplete, runs.EndResult, []string{"a", "ask", "c"}, false},
		{"a step that always runs", []string{"id: b\n    run: echo b", "id: c\n    run: echo c\n    if: always()"},
			runs.StatusSkipped, runs.EndCheck, []string{"a", "ask", "c"}, false},
		{"a step for a failure", []string{"id: b\n    run: echo b\n    if: failed()"}, runs.StatusSkipped, runs.EndCheck, []string{"a", "ask"}, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			md, answer := askSteps(filepath.Join(t.TempDir(), "ran"), "ask: Go on?", tc.after...), requests.FormAnswer{Decision: requests.DecisionReject, Note: "no"}
			if tc.items {
				md = stepText(append([]string{listStep(`{"items":["One"]}`), "id: ask\n    ask: Go on?\n    items: steps.a.items"}, tc.after...)...)
				answer = requests.FormAnswer{Decision: requests.DecisionSubmit, Values: []byte(`{"0":{"decision":"reject"}}`), Note: "no"}
			}
			p := promptFixture(t, md, fakeDone, nil)
			req := p.wireAsk(t, p.svc, true)
			run := launchPrompt(t, p)
			answerAs(t, req, waitAsked(t, req, run.ID).ID, answer)
			if done := waitTerminal(t, p.svc, run.ID); done.Status != tc.want || done.EndReason != tc.end {
				t.Fatalf("run: %s/%s, want %s/%s", done.Status, done.EndReason, tc.want, tc.end)
			}
			row := stepOne(t, p.svc, run.ID, "ask")
			if row.Status != runs.StepOK || row.EndReason != runs.StepEndRejected || (row.Outputs["answer"] != "reject") != tc.items || row.Outputs["note"] != "no" {
				t.Fatalf("row: %+v", row)
			}
			var ran []string
			for _, row := range stepRows(t, p.svc, run.ID) {
				ran = append(ran, row.StepID)
			}
			if !slices.Equal(ran, tc.ran) {
				t.Fatalf("steps with a row: %v, want %v", ran, tc.ran)
			}
		})
	}
}

// TestAskStepNoAnswer: a question that expires, or that a person dismisses,
// fails the step or counts as Reject.
func TestAskStepNoAnswer(t *testing.T) {
	for _, tc := range []struct {
		name, noAnswer string
		dismiss        bool
		status         runs.StepStatus
		text           string
		want           runs.Status
		items          bool // the question holds a list
	}{
		{"expired, stop", "stop", false, runs.StepFailed, "No answer in 2 h", runs.StatusFailed, false},
		{"dismissed, stop", "stop", true, runs.StepFailed, "The question was dismissed", runs.StatusFailed, false},
		{"expired, reject", "reject", false, runs.StepOK, "", runs.StatusSkipped, false},
		{"dismissed, reject", "reject", true, runs.StepOK, "", runs.StatusSkipped, false},
		{"a list, stop", "stop", true, runs.StepFailed, "The question was dismissed", runs.StatusFailed, true},
		{"a list, reject", "reject", false, runs.StepOK, "", runs.StatusSkipped, true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			ask := "ask: Go on?\n    timeout: 2h\n    no_answer: " + tc.noAnswer
			md := askSteps(filepath.Join(t.TempDir(), "ran"), ask, "id: b\n    run: echo b")
			if tc.items {
				md = stepText(listStep(`{"items":["One","Two"]}`), "id: ask\n    "+ask+"\n    items: steps.a.items", "id: b\n    run: echo b")
			}
			p := promptFixture(t, md, fakeDone, nil)
			req := p.wireAsk(t, p.svc, true)
			run := launchPrompt(t, p)
			r := waitAsked(t, req, run.ID)
			if tc.dismiss {
				if _, err := req.Dismiss(context.Background(), r.ID, requests.ByUser); err != nil {
					t.Fatal(err)
				}
			} else {
				p.sweepLater(t, p.svc)
			}
			if done := waitTerminal(t, p.svc, run.ID); done.Status != tc.want {
				t.Fatalf("run: %s/%s, want %s", done.Status, done.EndReason, tc.want)
			}
			row := stepOne(t, p.svc, run.ID, "ask")
			if row.Status != tc.status || row.EndReason != runs.StepEndNoAnswer || row.Error != tc.text || row.Waiting {
				t.Fatalf("row: %+v", row)
			}
			var want map[string]any
			switch {
			case tc.status != runs.StepOK:
			case tc.items:
				want = map[string]any{"approved": []any{}, "rejected": []any{"One", "Two"}, "note": ""}
			default:
				want = map[string]any{"answer": "reject", "note": ""}
			}
			if len(row.Outputs) != len(want) || len(want) > 0 && !reflect.DeepEqual(row.Outputs, want) {
				t.Fatalf("outputs: %v, want %v", row.Outputs, want)
			}
		})
	}
}

// TestAskStepAnswerAtExpiry: an answer and an expiry at the same time have one
// winner, and the row has its result.
func TestAskStepAnswerAtExpiry(t *testing.T) {
	p := promptFixture(t, askSteps(filepath.Join(t.TempDir(), "ran"), "ask: Go on?"), fakeDone, nil)
	ctx := context.Background()
	req := p.wireAsk(t, p.svc, true)
	run := launchPrompt(t, p)
	r := waitAsked(t, req, run.ID)
	var wg sync.WaitGroup
	wg.Go(func() { p.sweepLater(t, p.svc) })
	wg.Go(func() {
		_, err := req.Answer(ctx, r.ID, requests.AnswerIn{By: requests.ByUser, Via: requests.ViaUI,
			Forms: []requests.FormAnswerIn{{FormAnswer: requests.FormAnswer{Decision: requests.DecisionApprove}}}}, 0)
		if err != nil && !errors.Is(err, requests.ErrClosed) {
			t.Error(err)
		}
	})
	wg.Wait()
	waitTerminal(t, p.svc, run.ID)
	r, err := req.Get(ctx, r.ID)
	if err != nil {
		t.Fatal(err)
	}
	want := map[requests.Status]runs.StepEnd{requests.StatusAnswered: runs.StepEndAnswered, requests.StatusExpired: runs.StepEndNoAnswer}[r.Status]
	if row := stepOne(t, p.svc, run.ID, "ask"); want == "" || row.EndReason != want {
		t.Fatalf("request %s, row %s", r.Status, row.EndReason)
	}
	if n := busCount(t, p.st, "request.answered", r.ID) + busCount(t, p.st, "request.expired", r.ID); n != 1 {
		t.Fatalf("the request closed %d times, want 1", n)
	}
}

// TestAskStepRestart: the wait goes on after a restart, and no step runs two
// times.
func TestAskStepRestart(t *testing.T) {
	approve := requests.FormAnswer{Decision: requests.DecisionApprove}
	for _, tc := range []struct {
		name string
		// between is what happens while no loop runs.
		between func(t *testing.T, p *promptStack, req *requests.Service, id string)
		closed  bool
	}{
		{"a pending request", func(*testing.T, *promptStack, *requests.Service, string) {}, false},
		{"a request that closed", func(t *testing.T, _ *promptStack, req *requests.Service, id string) { answerAs(t, req, id, approve) }, true},
		{"a request that did not open", func(t *testing.T, p *promptStack, _ *requests.Service, id string) {
			for _, q := range []string{`DELETE FROM request_forms WHERE request_id=?`, `DELETE FROM requests WHERE id=?`} {
				if _, err := p.st.DB().Exec(q, id); err != nil {
					t.Fatal(err)
				}
			}
		}, false},
		{"an open list", func(*testing.T, *promptStack, *requests.Service, string) {}, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			ran := filepath.Join(t.TempDir(), "ran")
			md, approve, want := askSteps(ran, "ask: 'Open {{ steps.a.title }}?'", "id: b\n    run: echo {{ steps.ask.answer }}"), approve, "approve"
			if tc.name == "an open list" {
				md = stepText("id: a\n    run: echo x >> "+ran+"; echo '{\"title\":\"Disk full\",\"items\":[\"One\",\"Two\"]}'\n    outputs: {title: {type: string}, items: {type: list}}",
					"id: ask\n    ask: 'Open {{ steps.a.title }}?'\n    items: steps.a.items", "id: b\n    run: cat\n    inputs: {ok: steps.ask.approved}")
				approve = requests.FormAnswer{Decision: requests.DecisionSubmit, Values: []byte(`{"0":{"decision":"reject"},"1":{"decision":"approve"}}`)}
				want = `{"ok":["Two"]}`
			}
			p := promptFixture(t, md, fakeDone, nil)
			ctx := context.Background()
			req := p.wireAsk(t, p.svc, true)
			run := launchPrompt(t, p)
			id := waitAsked(t, req, run.ID).ID
			waittest.Until(t, "the waiting state", func() bool { return p.svc.SessionState(run.ID) == runs.SessionWaiting })
			p.svc.DetachStepRuns(ctx)
			tc.between(t, p, req, id)

			svc := p.restart(t)
			req = p.wireAsk(t, svc, true)
			svc.RecoverSteps(ctx)
			if !tc.closed {
				r := waitAsked(t, req, run.ID)
				if r.ID != id || r.Title != "Open Disk full?" {
					t.Fatalf("request %s %q, want %s", r.ID, r.Title, id)
				}
				waittest.Until(t, "the waiting state", func() bool { return svc.SessionState(run.ID) == runs.SessionWaiting })
				answerAs(t, req, id, approve)
			}
			if done := waitTerminal(t, svc, run.ID); done.Status != runs.StatusComplete {
				t.Fatalf("run: %s/%s", done.Status, done.EndReason)
			}
			ranOnce(t, ran)
			if row := stepOne(t, svc, run.ID, "ask"); row.RequestID != id || row.EndReason != runs.StepEndAnswered {
				t.Fatalf("row: %+v", row)
			}
			if out := stepFile(t, svc, run.ID, "b", false); out != want {
				t.Fatalf("step b printed %q, want %q", out, want)
			}
		})
	}
}

// TestAskStepKill: a person stops the run while it waits. The row ends, and a
// later answer comes too late.
func TestAskStepKill(t *testing.T) {
	p := promptFixture(t, askSteps(filepath.Join(t.TempDir(), "ran"), "ask: Go on?"), fakeDone, nil)
	ctx := context.Background()
	req := p.wireAsk(t, p.svc, true)
	run := launchPrompt(t, p)
	id := waitAsked(t, req, run.ID).ID
	if err := p.svc.Kill(ctx, run.ID); err != nil {
		t.Fatal(err)
	}
	if row := stepOne(t, p.svc, run.ID, "ask"); row.Status != runs.StepFailed || row.EndReason != runs.StepEndKill || row.Waiting {
		t.Fatalf("row: %+v", row)
	}
	if r, err := req.Get(ctx, id); err != nil || r.Status != requests.StatusCancelled {
		t.Fatalf("request %s, err %v", r.Status, err)
	}
	if done := waitTerminal(t, p.svc, run.ID); done.EndReason != runs.EndKill || p.svc.SessionState(run.ID) != "" {
		t.Fatalf("run: %s/%s, session %q", done.Status, done.EndReason, p.svc.SessionState(run.ID))
	}
}

// TestAskStepNoPlan: with no Pro plan the run fails before its first step.
func TestAskStepNoPlan(t *testing.T) {
	ran := filepath.Join(t.TempDir(), "ran")
	p := promptFixture(t, askSteps(ran, "ask: Go on?"), fakeDone, nil)
	p.wireAsk(t, p.svc, false)
	run := launchPrompt(t, p)
	if run.Status != runs.StatusFailed || run.EndReason != runs.EndStep || len(stepRows(t, p.svc, run.ID)) != 0 {
		t.Fatalf("run: %s/%s", run.Status, run.EndReason)
	}
	if text := launchError(t, p.st, run.ID); !strings.Contains(text, "Ask a person needs Trebi Pro.") {
		t.Fatalf("the launch error is %q", text)
	}
	if _, err := os.Stat(ran); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("step a ran: %v", err)
	}
}

// TestAskStepWaitingFlag: the row and the session say that the run waits only
// while the request is open.
func TestAskStepWaitingFlag(t *testing.T) {
	open := filepath.Join(t.TempDir(), "open")
	p := promptFixture(t, askSteps(filepath.Join(t.TempDir(), "ran"), "ask: Go on?",
		"id: b\n    run: while [ ! -f "+open+" ]; do sleep 0.02; done"), fakeDone, nil)
	req := p.wireAsk(t, p.svc, true)
	run := launchPrompt(t, p)
	id := waitAsked(t, req, run.ID).ID
	waittest.Until(t, "the waiting state", func() bool { return p.svc.SessionState(run.ID) == runs.SessionWaiting })
	if row := stepOne(t, p.svc, run.ID, "ask"); !row.Waiting || row.RequestID != id || row.Status != runs.StepRunning {
		t.Fatalf("row of the wait: %+v", row)
	}
	answerAs(t, req, id, requests.FormAnswer{Decision: requests.DecisionApprove})
	waittest.Until(t, "step b to start", func() bool { return len(stepRows(t, p.svc, run.ID)) == 3 })
	if row := stepOne(t, p.svc, run.ID, "ask"); row.Waiting || p.svc.SessionState(run.ID) != runs.SessionRunning {
		t.Fatalf("row after the answer: %+v, session %q", row, p.svc.SessionState(run.ID))
	}
	if err := os.WriteFile(open, nil, 0o600); err != nil {
		t.Fatal(err)
	}
	waitTerminal(t, p.svc, run.ID)
}

// TestRetryFromCopiesAnswer: a retry after the ask step does not ask again. It
// reads the answer, and the status of a copied ask step and Prompt step is ok.
func TestRetryFromCopiesAnswer(t *testing.T) {
	fixed := filepath.Join(t.TempDir(), "fixed")
	for _, tc := range []struct {
		name, ask, print, out string
		answer                requests.FormAnswer
	}{
		{"an answer", "ask: Go on?", "echo {{ steps.ask.answer }} {{ steps.ask.note }}", "approve go",
			requests.FormAnswer{Decision: requests.DecisionApprove, Note: "go"}},
		{"a list", "ask: Go on?\n    items: steps.list.items", "echo {{ steps.ask.approved }} {{ steps.ask.rejected }}", "One Two",
			requests.FormAnswer{Decision: requests.DecisionSubmit, Values: []byte(`{"0":{"decision":"approve"},"1":{"decision":"reject"}}`)}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			_ = os.Remove(fixed)
			p := promptFixture(t, stepText(
				"id: a\n    prompt: Say hi.",
				strings.Replace(listStep(`{"items":["One","Two"]}`), "id: a", "id: list", 1),
				"id: ask\n    "+tc.ask,
				"id: b\n    run: test -f "+fixed+" && "+tc.print+"\n    if: steps.a.status == \"ok\" && steps.ask.status == \"ok\"",
			), fakeDone, nil)
			ctx := context.Background()
			req := p.wireAsk(t, p.svc, true)
			run := launchPrompt(t, p)
			id := waitAsked(t, req, run.ID).ID
			answerAs(t, req, id, tc.answer)
			if done := waitTerminal(t, p.svc, run.ID); done.Status != runs.StatusFailed {
				t.Fatalf("run: %s/%s", done.Status, done.EndReason)
			}
			if err := os.WriteFile(fixed, nil, 0o600); err != nil {
				t.Fatal(err)
			}
			next, err := launch.NewLauncher(p.wss, p.svc).RetryFromStep(ctx, run.ID, "")
			if err != nil {
				t.Fatal(err)
			}
			if done := waitTerminal(t, p.svc, next.ID); done.Status != runs.StatusComplete {
				t.Fatalf("new run: %s/%s", done.Status, done.EndReason)
			}
			if out := stepFile(t, p.svc, next.ID, "b", false); out != tc.out {
				t.Fatalf("step b printed %q", out)
			}
			if row := stepOne(t, p.svc, next.ID, "ask"); row.Status != runs.StepCopied || row.RequestID != id {
				t.Fatalf("copied row: %+v", row)
			}
			if list, _, err := req.List(ctx, requests.ListOpts{}); err != nil || len(list) != 1 {
				t.Fatalf("%d requests, err %v, want 1", len(list), err)
			}
		})
	}
}

// TestIfRunningWaitingRun: a run that waits for a person is a live run of its
// job, so the next start follows session.if_running. With while_waiting:
// release the next run starts, and the first one waits on.
func TestIfRunningWaitingRun(t *testing.T) {
	for _, tc := range []struct{ policy, waiting string }{
		{runs.IfRunningQueue, "hold"}, {runs.IfRunningSkip, "hold"}, {runs.IfRunningReplace, "hold"},
		{runs.IfRunningQueue, "release"}, {runs.IfRunningSkip, "release"}, {runs.IfRunningReplace, "release"},
	} {
		policy := tc.policy
		t.Run(policy+" "+tc.waiting, func(t *testing.T) {
			p := promptFixture(t, askSteps(filepath.Join(t.TempDir(), "ran"), "ask: Go on?\n    while_waiting: "+tc.waiting), fakeDone, nil)
			ctx := context.Background()
			req := p.wireAsk(t, p.svc, true)
			run := launchPrompt(t, p)
			id := waitAsked(t, req, run.ID).ID
			next, _, err := p.svc.CreateAndLaunch(ctx, runs.LaunchOpts{IfRunning: policy, CreateOpts: runs.CreateOpts{
				WorkspaceID: p.ws.ID, JobID: p.row.ID, JobName: "ops/demo", Kind: runs.KindJob,
				Runtime: runs.RuntimeSteps, Reason: runs.ReasonSchedule, WorkingDir: t.TempDir(),
			}})
			live, gerr := p.svc.Get(ctx, run.ID)
			r, rerr := req.Get(ctx, id)
			if gerr != nil || rerr != nil {
				t.Fatal(gerr, rerr)
			}
			ok := live.Status == runs.StatusRunning && r.Status == requests.StatusPending
			switch {
			case tc.waiting == "release":
				ok = ok && err == nil && next.ID != run.ID
				waitAsked(t, req, next.ID)
			case policy == runs.IfRunningQueue:
				ok = ok && errors.Is(err, runs.ErrRunActive)
			case policy == runs.IfRunningSkip:
				ok = ok && err == nil && next.Status == runs.StatusSkipped
			default:
				ok = err == nil && live.EndReason == runs.EndReplace && r.Status == requests.StatusCancelled
				waitAsked(t, req, next.ID)
			}
			if !ok {
				t.Fatalf("live run %s/%s, request %s, next %+v, err %v", live.Status, live.EndReason, r.Status, next, err)
			}
		})
	}
}

// TestReleasedRunsIndependent: two runs of one job wait. An answer goes on
// with its own run only, also after a restart.
func TestReleasedRunsIndependent(t *testing.T) {
	p := promptFixture(t, askSteps(filepath.Join(t.TempDir(), "ran"), "ask: Go on?\n    while_waiting: release",
		"id: b\n    run: echo {{ steps.ask.note }}"), fakeDone, nil)
	ctx := context.Background()
	req := p.wireAsk(t, p.svc, true)
	queue := func(o *runs.LaunchOpts) { o.IfRunning = runs.IfRunningQueue }
	first := launchPrompt(t, p, queue)
	firstAsk := waitAsked(t, req, first.ID).ID
	second := launchPrompt(t, p, queue)
	answerAs(t, req, waitAsked(t, req, second.ID).ID, requests.FormAnswer{Decision: requests.DecisionApprove, Note: "two"})
	if done := waitTerminal(t, p.svc, second.ID); done.Status != runs.StatusComplete {
		t.Fatalf("second run: %s/%s", done.Status, done.EndReason)
	}
	p.svc.DetachStepRuns(ctx)
	svc := p.restart(t)
	req = p.wireAsk(t, svc, true)
	svc.RecoverSteps(ctx)
	if id := waitAsked(t, req, first.ID).ID; id != firstAsk {
		t.Fatalf("the first run waits on %s, want %s", id, firstAsk)
	}
	answerAs(t, req, firstAsk, requests.FormAnswer{Decision: requests.DecisionApprove, Note: "one"})
	if done := waitTerminal(t, svc, first.ID); done.Status != runs.StatusComplete {
		t.Fatalf("first run: %s/%s", done.Status, done.EndReason)
	}
	for id, want := range map[string]string{first.ID: "one", second.ID: "two"} {
		if out := stepFile(t, svc, id, "b", false); out != want {
			t.Fatalf("step b of run %s printed %q, want %q", id, out, want)
		}
	}
}

// TestReaperStepsPersonWait: the wait for a person does not count for the
// limit of the run. The work after it counts.
func TestReaperStepsPersonWait(t *testing.T) {
	p, req, run, id := waitingRun(t)
	ctx := context.Background()
	reaper := runs.NewReaper(p.svc)
	p.age(t, run.ID, 2*time.Hour)
	p.ageRequest(t, id, 110*time.Minute)
	reaper.Sweep(ctx)
	if live, err := p.svc.Get(ctx, run.ID); err != nil || live.Status != runs.StatusRunning {
		t.Fatalf("a run that waits: %s/%s, err %v", live.Status, live.EndReason, err)
	}
	answerAs(t, req, id, requests.FormAnswer{Decision: requests.DecisionApprove})
	waittest.Until(t, "step b to start", func() bool { return len(stepRows(t, p.svc, run.ID)) == 3 })
	reaper.Sweep(ctx)
	if live, err := p.svc.Get(ctx, run.ID); err != nil || live.Status != runs.StatusRunning {
		t.Fatalf("a run after its wait: %s/%s, err %v", live.Status, live.EndReason, err)
	}
	p.ageRequest(t, id, 30*time.Minute)
	reaper.Sweep(ctx)
	if done := waitTerminal(t, p.svc, run.ID); done.Status != runs.StatusTimedOut || done.EndReason != runs.EndMaxDuration {
		t.Fatalf("a run that worked 90 minutes: %s/%s", done.Status, done.EndReason)
	}
}

// TestStepRunActiveTime: the duration of the run and of its turn does not
// contain the wait, while the run lives and after it.
func TestStepRunActiveTime(t *testing.T) {
	p, req, run, id := waitingRun(t)
	ctx := context.Background()
	p.age(t, run.ID, 2*time.Hour)
	p.ageRequest(t, id, 110*time.Minute)
	check := func(what string, ms int64) {
		t.Helper()
		if d := time.Duration(ms) * time.Millisecond; d < 9*time.Minute || d > 11*time.Minute+waittest.D(time.Minute) {
			t.Fatalf("%s is %s, want 10 minutes", what, d)
		}
	}
	live, err := p.svc.Get(ctx, run.ID)
	if err != nil {
		t.Fatal(err)
	}
	check("the duration of the live run", live.DurationMS)
	answerAs(t, req, id, requests.FormAnswer{Decision: requests.DecisionReject})
	check("the duration of the run", waitTerminal(t, p.svc, run.ID).DurationMS)
	turns, err := p.svc.Turns(ctx, run.ID)
	if err != nil || len(turns) != 1 {
		t.Fatalf("turns %+v, err %v", turns, err)
	}
	check("the duration of the turn", turns[0].DurationMS)
}

// TestJobStepWaitsForPerson: the time that a called job waits for a person
// does not count for the limit of its step. The rest of its time counts.
func TestJobStepWaitsForPerson(t *testing.T) {
	for _, tc := range []struct {
		name string
		wait time.Duration // the age of the request when the called job is an hour old
		want runs.StepStatus
		end  runs.StepEnd
	}{
		{"a long wait", 50 * time.Minute, runs.StepOK, runs.StepEndExit},
		{"a short wait", 10 * time.Minute, runs.StepFailed, runs.StepEndTimeout},
	} {
		t.Run(tc.name, func(t *testing.T) {
			p := promptFixture(t, stepText("id: pick\n    job: ops/pick\n    timeout: 30m"), fakeDone, nil,
				map[string]string{"agents/ops/pick/JOB.md": stepText("id: ask\n    ask: Go on?")})
			ctx := context.Background()
			req := p.wireAsk(t, p.svc, true)
			run := launchPrompt(t, p)
			called := p.callCalled(t, waitStepQueue(t, p.svc, run.ID, "pick"), "ops/pick", run, "")
			id := waitAsked(t, req, called.ID).ID
			waittest.Until(t, "the link of the called run", func() bool { return stepOne(t, p.svc, run.ID, "pick").ChildRunID == called.ID })
			p.svc.DetachStepRuns(ctx)
			p.age(t, run.ID, time.Hour)
			p.age(t, called.ID, time.Hour)
			p.ageRequest(t, id, tc.wait)
			svc := p.restart(t)
			req = p.wireAsk(t, svc, true)
			svc.RecoverSteps(ctx)
			if tc.want == runs.StepOK {
				waittest.Until(t, "the waiting state", func() bool { return svc.SessionState(called.ID) == runs.SessionWaiting })
				answerAs(t, req, id, requests.FormAnswer{Decision: requests.DecisionApprove})
			}
			waitTerminal(t, svc, run.ID)
			if row := stepOne(t, svc, run.ID, "pick"); row.Status != tc.want || (tc.want == runs.StepFailed && row.EndReason != tc.end) {
				t.Fatalf("row: %+v", row)
			}
		})
	}
}

// waitingRun launches a run with a limit of an hour that waits at its ask
// step. The step after it works for a long time.
func waitingRun(t *testing.T) (p *promptStack, req *requests.Service, run *runs.Run, requestID string) {
	t.Helper()
	p = promptFixture(t, askSteps(filepath.Join(t.TempDir(), "ran"), "ask: Go on?", "id: b\n    run: sleep 600"), fakeDone, nil)
	req = p.wireAsk(t, p.svc, true)
	run = launchPrompt(t, p, func(o *runs.LaunchOpts) { o.MaxDurationMS = time.Hour.Milliseconds() })
	return p, req, run, waitAsked(t, req, run.ID).ID
}

// age makes a run and its steps start d ago.
func (p *promptStack) age(t *testing.T, runID string, d time.Duration) {
	t.Helper()
	at := time.Now().Add(-d).UTC().Format(time.RFC3339Nano)
	for _, q := range []string{`UPDATE runs SET started_at=?, turn_started_at=? WHERE id=?`, `UPDATE run_steps SET started_at=?1 WHERE run_id=?3 AND ?2<>''`} {
		if _, err := p.st.DB().Exec(q, at, at, runID); err != nil {
			t.Fatal(err)
		}
	}
}

// ageRequest makes a request open d ago.
func (p *promptStack) ageRequest(t *testing.T, id string, d time.Duration) {
	t.Helper()
	if _, err := p.st.DB().Exec(`UPDATE requests SET created_at=? WHERE id=?`, time.Now().Add(-d).UTC().Format(time.RFC3339Nano), id); err != nil {
		t.Fatal(err)
	}
}

// askSteps is a job with the step a, which counts its runs in the file ran,
// an ask step with the keys of ask, and the steps after it.
func askSteps(ran, ask string, after ...string) string {
	return stepText(append([]string{
		"id: a\n    run: echo x >> " + ran + "; echo '{\"title\":\"Disk full\"}'\n    outputs: {title: {type: string, required: true}}",
		"id: ask\n    " + ask,
	}, after...)...)
}

// listStep is the step a, which prints the JSON object out with the list items.
func listStep(out string) string {
	return "id: a\n    run: printf '%s' '" + out + "'\n    outputs: {items: {type: list, required: true}}"
}

// wireAsk gives svc the requests service of the next daemon, which asks for
// its steps and is its park gate.
func (p *promptStack) wireAsk(t *testing.T, svc *runs.Service, pro bool) *requests.Service {
	t.Helper()
	req := requests.NewService(p.st, svc, proGrant{pro}, requests.NewReportStore(t.TempDir()), requests.Options{})
	svc.SetStepAsker(req)
	svc.SetParker(runs.NewParker(svc, launch.NewLauncher(p.wss, svc), req))
	return req
}

// waitAsked waits for the open request of a run.
func waitAsked(t *testing.T, req *requests.Service, runID string) requests.Request {
	t.Helper()
	var open []requests.Request
	waittest.Until(t, "the question of the run", func() bool {
		var err error
		if open, _, err = req.List(context.Background(), requests.ListOpts{RunID: runID, Status: requests.StatusPending}); err != nil {
			t.Fatal(err)
		}
		return len(open) == 1
	})
	return open[0]
}

// answerAs answers the one form of a request.
func answerAs(t *testing.T, req *requests.Service, id string, a requests.FormAnswer) {
	t.Helper()
	in := requests.AnswerIn{By: requests.ByUser, Via: requests.ViaUI, Forms: []requests.FormAnswerIn{{FormAnswer: a}}}
	if _, err := req.Answer(context.Background(), id, in, 0); err != nil {
		t.Fatal(err)
	}
}

// stepOne gives the one row of a step of a run.
func stepOne(t *testing.T, svc *runs.Service, runID, stepID string) runs.RunStep {
	t.Helper()
	var out []runs.RunStep
	for _, row := range stepRows(t, svc, runID) {
		if row.StepID == stepID {
			out = append(out, row)
		}
	}
	if len(out) != 1 {
		t.Fatalf("step %s has %d rows, want 1", stepID, len(out))
	}
	return out[0]
}

// ranOnce checks that the step that writes the file ran one time.
func ranOnce(t *testing.T, path string) {
	t.Helper()
	raw, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	if n := strings.Count(string(raw), "x"); n != 1 {
		t.Fatalf("step a ran %d times, want 1", n)
	}
}

// sweepLater runs the sweep of the requests as it runs 25 hours later.
func (p *promptStack) sweepLater(t *testing.T, svc *runs.Service) {
	t.Helper()
	req := requests.NewService(p.st, svc, proGrant{true}, requests.NewReportStore(t.TempDir()), requests.Options{}).
		WithClock(func() time.Time { return time.Now().UTC().Add(25 * time.Hour) })
	if err := req.Sweep(context.Background()); err != nil {
		t.Error(err)
	}
}
