package daemon

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/trebi-ai/trebi/internal/connectors"
	"github.com/trebi-ai/trebi/internal/connectors/manifest"
	"github.com/trebi-ai/trebi/internal/contacts"
	"github.com/trebi-ai/trebi/internal/email"
	"github.com/trebi-ai/trebi/internal/entitle"
	"github.com/trebi-ai/trebi/internal/home"
	"github.com/trebi-ai/trebi/internal/outbox"
	"github.com/trebi-ai/trebi/internal/requests"
	"github.com/trebi-ai/trebi/internal/runs"
	"github.com/trebi-ai/trebi/internal/secrets"
	"github.com/trebi-ai/trebi/internal/secretsvc"
	"github.com/trebi-ai/trebi/internal/store"
	"github.com/trebi-ai/trebi/internal/storetest"
	"github.com/trebi-ai/trebi/internal/tools"
	"github.com/trebi-ai/trebi/internal/waittest"
	"github.com/trebi-ai/trebi/internal/workspaces"
)

// fixedNow is the time of the worker of the outbox in the tests of the
// request actions.
var fixedNow = time.Date(2026, 12, 20, 12, 0, 0, 0, time.UTC) //nolint:gochecknoglobals // test constant

// TestRequestActionsInput proves how the final text reaches a call. Each
// placeholder takes the text: {{text}} the text, {{html}} the text as HTML.
// A placeholder in a list, in a recipient, or in a field that is not a text
// is refused.
func TestRequestActionsInput(t *testing.T) {
	s := newActionStack(t)
	ctx := context.Background()
	qc := requests.QueuedCall{Ref: requests.ActionRef{Request: "req_1", Form: 0, Option: "ana", Action: "send"},
		Call: requests.Call{Connection: "gmail", Operation: "send", Thread: "RE: Sling CLI",
			Input: map[string]any{"to": []string{"ana@example.com"}, "subject": "Hello", "text": requests.TextPlaceholder, "html": requests.HTMLPlaceholder}},
		Text: "Hi Ana,\n\nWelcome <aboard>.", Format: "text"}
	// Plain text: each character is escaped, and each new line is a <br>.
	st := s.ra.StartCalls(ctx, s.run(), []requests.QueuedCall{qc}, nil)
	if len(st) != 1 || st[0].Err != nil || st[0].OutboxID == "" || st[0].Batch != "" {
		t.Fatalf("start %+v", st)
	}
	row := s.row(t, st[0].OutboxID)
	if input := s.input(t, row); input["text"] != qc.Text || input["html"] != "Hi Ana,<br>\n<br>\nWelcome &lt;aboard&gt;." ||
		input["subject"] != "Hello" || fmt.Sprint(input["to"]) != "[ana@example.com]" {
		t.Errorf("the input of the row: %v", input)
	}
	if row.DedupeKey != "request:req_1:0:ana:send" || row.RunID != "run_1" || row.WorkspaceID != "ws1" ||
		row.Instance != s.conn.IDOf("gmail") || row.Recipients != "ana@example.com" || row.Kind != outbox.KindOperation {
		t.Errorf("the row: %+v", row)
	}
	for _, bad := range []string{requests.TextPlaceholder, requests.HTMLPlaceholder} {
		if strings.Contains(string(row.Parts), bad) {
			t.Errorf("the row still holds the placeholder %s", bad)
		}
	}
	// Markdown goes through the mail renderer: inline styles and hard breaks.
	qc.Ref.Option, qc.Call.Input["to"] = "bruno", []string{"bruno@example.com"}
	qc.Format, qc.Text = "markdown", "Hi Bruno,\n\nI saw your **talk**.\nIt was good."
	st = s.ra.StartCalls(ctx, s.run(), []requests.QueuedCall{qc}, nil)
	if st[0].Err != nil {
		t.Fatal(st[0].Err)
	}
	html, _ := s.input(t, s.row(t, st[0].OutboxID))["html"].(string)
	for _, w := range []string{`<p style="margin:0 0 16px;font-size:16px;line-height:24px;`, "Hi Bruno,</p>", "<strong>talk</strong>.<br/>\nIt was good."} {
		if !strings.Contains(html, w) {
			t.Errorf("the html lacks %q:\n%s", w, html)
		}
	}
	for _, n := range []string{"<html", "<body", "{{"} {
		if strings.Contains(html, n) {
			t.Errorf("the html has %q:\n%s", n, html)
		}
	}

	// The check of a call refuses a placeholder in the wrong place.
	base := requests.Call{Connection: "gmail", Operation: "send", Thread: "RE: Sling CLI",
		Input: map[string]any{"to": []string{"ana@example.com"}, "html": requests.HTMLPlaceholder}}
	for _, c := range []struct {
		name string
		in   map[string]any
		want error // nil wants an error of the input schema
	}{
		{"a placeholder in a recipient list", map[string]any{"to": []any{requests.TextPlaceholder}}, errPlaceholder},
		{"a placeholder in a recipient", map[string]any{"to": []string{"ana@example.com"}, "cc": requests.HTMLPlaceholder}, errPlaceholderRecipient},
		{"a placeholder in an object", map[string]any{"to": []string{"ana@example.com"}, "x": map[string]any{"a": requests.TextPlaceholder}}, errPlaceholder},
		{"a placeholder in a number field", map[string]any{"to": []string{"ana@example.com"}, "n": requests.TextPlaceholder}, nil},
	} {
		call := base
		call.Input = c.in
		_, err := s.ra.CheckCall(ctx, s.run(), call)
		switch {
		case c.want == nil:
			var ie *manifest.InputError
			if !errors.As(err, &ie) {
				t.Errorf("%s: err %v, want an error of the input", c.name, err)
			}
		case !errors.Is(err, c.want):
			t.Errorf("%s: err %v, want %v", c.name, err, c.want)
		}
	}
	// A good call comes back with the fields that Trebi sets. The input and
	// the thread stay as the job gave them.
	got, err := s.ra.CheckCall(ctx, s.run(), base)
	if err != nil {
		t.Fatal(err)
	}
	if got.ConnectionID != s.conn.IDOf("gmail") || got.ConnectionTitle != "Gmail" || got.OperationLabel != "Send mail" ||
		!slices.Equal(got.Recipients, []string{"ana@example.com"}) || got.Subject != "" || !got.Sends || got.RecipientKind != "address" ||
		got.Thread != "RE: Sling CLI" ||
		got.Input["html"] != requests.HTMLPlaceholder {
		t.Errorf("the checked call: %+v", got)
	}
	// The contact gate gets the job that asks, with its agent.
	if want := (workspaces.Sender{Kind: workspaces.SenderJob, Agent: "ops", Job: "ops/mail"}); len(s.gate.senders) == 0 || s.gate.senders[0] != want {
		t.Errorf("the gate got the senders %+v, want %+v first", s.gate.senders, want)
	}
	for _, c := range []struct {
		run  requests.ActionRun
		want workspaces.Sender
	}{
		{requests.ActionRun{Kind: runs.KindAgent, JobName: "ops"}, workspaces.Sender{Kind: workspaces.SenderAgent, Agent: "ops"}},
		{requests.ActionRun{Kind: "assistant"}, workspaces.Sender{Kind: workspaces.SenderAssistant}},
		{requests.ActionRun{}, workspaces.Sender{Kind: workspaces.SenderPerson}},
	} {
		if got := senderOf(c.run); got != c.want {
			t.Errorf("senderOf(%+v) = %+v, want %+v", c.run, got, c.want)
		}
	}
}

// TestRequestActionsEndToEnd proves the path of one reply: a run asks with
// a review form that has actions, the person changes the text and picks
// Send now, the outbox runs the call with the changed text as HTML, and
// the run gets one prompt with the result.
func TestRequestActionsEndToEnd(t *testing.T) {
	s := newActionStack(t)
	ctx := context.Background()
	r, err := s.reqs.Create(ctx, s.actor(), requests.CreateOpts{Forms: []requests.FormOpts{reviewForm()}})
	if err != nil {
		t.Fatal(err)
	}
	acts := r.Forms[0].Payload.Actions
	if c := acts[1].Call; c.ConnectionID != s.conn.IDOf("gmail") || c.ConnectionTitle != "Gmail" || c.OperationLabel != "Send a reply" ||
		!slices.Equal(c.Recipients, []string{"scott@example.com"}) || !c.Sends || c.Input["html"] != requests.HTMLPlaceholder {
		t.Fatalf("the call of Send now at the create: %+v", c)
	}
	if !acts[1].Sends || acts[0].Sends || acts[0].Call.OperationLabel != "Save a reply as a draft" || acts[2].Call != nil {
		t.Errorf("the actions at the create: %+v", acts)
	}
	text := "Hi Scott,\n\nTwo things cause this error, and both are **easy** to fix.\nThanks."
	answered, err := s.reqs.Answer(ctx, r.ID, requests.AnswerIn{By: requests.ByUser, Via: requests.ViaUI, Forms: []requests.FormAnswerIn{
		{FormAnswer: requests.FormAnswer{Decision: requests.DecisionEdit, Text: text, Action: "send"}},
	}}, 0)
	if err != nil {
		t.Fatal(err)
	}
	res := answered.Forms[0].Results
	if answered.ActionsState != requests.ActionsRunning || len(res) != 1 || res[0].Status != requests.ResultQueued || res[0].OutboxID == "" {
		t.Fatalf("the answer: state %q results %+v", answered.ActionsState, res)
	}
	if row := s.row(t, res[0].OutboxID); row.Status != outbox.StatusPending || row.DedupeKey != "request:"+r.ID+":0::send" ||
		row.HoldReason != "" || row.MaxAttempts != 1 || row.Subject != "reply_send" {
		t.Fatalf("the queued row: %+v", row)
	}
	if n := len(s.inputs(t)); n != 0 {
		t.Fatalf("the call ran before the worker: %d", n)
	}
	// One tick of the worker runs the row.
	s.sendDue(t)
	waittest.Until(t, "the run gets its prompt", func() bool { return len(s.runs.resumes()) == 1 })
	row := s.row(t, res[0].OutboxID)
	if row.Status != outbox.StatusSent || row.Attempts != 1 {
		t.Fatalf("the row after the worker: %+v", row)
	}
	calls := s.inputs(t)
	if len(calls) != 1 {
		t.Fatalf("the program ran %d times", len(calls))
	}
	if in := calls[0]; in["id"] != "INBOX:4812" || fmt.Sprint(in["to"]) != "[scott@example.com]" {
		t.Errorf("the input of the call: %v", in)
	}
	html, _ := calls[0]["html"].(string)
	for _, w := range []string{"Hi Scott,</p>", "<strong>easy</strong> to fix.<br/>", "Thanks.</p>", `font-size:16px;line-height:24px;`} {
		if !strings.Contains(html, w) {
			t.Errorf("the html of the call lacks %q:\n%s", w, html)
		}
	}
	for _, n := range []string{"{{", "<html", "Two things cause this error..."} {
		if strings.Contains(html, n) {
			t.Errorf("the html of the call has %q:\n%s", n, html)
		}
	}
	got, err := s.reqs.Get(ctx, r.ID)
	if err != nil {
		t.Fatal(err)
	}
	final := got.Forms[0].Results[0]
	if got.ActionsState != requests.ActionsDone || final.Status != requests.ResultDone || final.OutboxID != row.ID ||
		final.At == nil || final.Error != "" || !strings.HasPrefix(string(final.Output), `{"id":"reply_send-`) {
		t.Fatalf("the result: state %q result %+v", got.ActionsState, final)
	}
	prompt := s.runs.resumes()[0]
	for _, w := range []string{`"action": "send"`, `"status": "done"`, `"id": "reply_send-`, "Trebi did the action that the person picked", `"text": "Hi Scott,\n\nTwo things`} {
		if !strings.Contains(prompt, w) {
			t.Errorf("the prompt lacks %q:\n%s", w, prompt)
		}
	}
	if strings.Contains(prompt, "{{") || got.DeliveryState != requests.DeliveryDelivered {
		t.Errorf("the request after the prompt: delivery %s, placeholder in the prompt %v", got.DeliveryState, strings.Contains(prompt, "{{"))
	}
}

// TestRequestActionsBatch proves the path of a batch: a multi choose form
// with three mails, two picked and one changed. Each pick is one row, the
// change is in the input of its row, and the mail that was not picked
// makes no row.
func TestRequestActionsBatch(t *testing.T) {
	s := newActionStack(t)
	ctx := context.Background()
	r, err := s.reqs.Create(ctx, s.actor(), requests.CreateOpts{Forms: []requests.FormOpts{chooseForm()}})
	if err != nil {
		t.Fatal(err)
	}
	edit := "Hi Bruno,\n\nA **short** follow-up on my last mail."
	answered, err := s.reqs.Answer(ctx, r.ID, requests.AnswerIn{By: requests.ByUser, Via: requests.ViaUI, Forms: []requests.FormAnswerIn{
		{FormAnswer: requests.FormAnswer{Decision: requests.DecisionChoose, Action: "send", Choices: []string{"ana", "bruno"},
			Edits: map[string]string{"bruno": edit}}},
	}}, 0)
	if err != nil {
		t.Fatal(err)
	}
	res := answered.Forms[0].Results
	if answered.ActionsState != requests.ActionsRunning || len(res) != 2 || res[0].Option != "ana" || res[1].Option != "bruno" ||
		res[0].Status != requests.ResultQueued || res[1].Status != requests.ResultQueued {
		t.Fatalf("the answer: state %q results %+v", answered.ActionsState, res)
	}
	if want := []string{"request:" + r.ID + ":0:ana:send", "request:" + r.ID + ":0:bruno:send"}; !slices.Equal(s.keys(t), want) {
		t.Fatalf("the rows of the request: %v, want %v", s.keys(t), want)
	}
	// One tick of the worker runs the two rows.
	s.sendDue(t)
	waittest.Until(t, "the run gets its prompt", func() bool { return len(s.runs.resumes()) == 1 })
	calls := s.inputs(t)
	if len(calls) != 2 {
		t.Fatalf("the program ran %d times", len(calls))
	}
	html := map[string]string{}
	for _, in := range calls {
		to, _ := in["to"].([]any)
		html[to[0].(string)], _ = in["html"].(string)
	}
	if html["ana@example.com"] == "" || html["bruno@example.com"] == "" || len(html) != 2 {
		t.Fatalf("the calls: %v", calls)
	}
	if !strings.Contains(html["ana@example.com"], "I saw your <strong>talk</strong>") || strings.Contains(html["ana@example.com"], "follow-up") {
		t.Errorf("the mail of ana does not hold its draft:\n%s", html["ana@example.com"])
	}
	if !strings.Contains(html["bruno@example.com"], "A <strong>short</strong> follow-up") || !strings.Contains(html["bruno@example.com"], "my last mail") {
		t.Errorf("the mail of bruno does not hold the edit:\n%s", html["bruno@example.com"])
	}
	if got := s.keys(t); len(got) != 2 || s.row(t, res[0].OutboxID).Status != outbox.StatusSent || s.row(t, res[1].OutboxID).Status != outbox.StatusSent {
		t.Errorf("the rows after the worker: %v, statuses %s and %s", got, s.row(t, res[0].OutboxID).Status, s.row(t, res[1].OutboxID).Status)
	}
	got, err := s.reqs.Get(ctx, r.ID)
	if err != nil {
		t.Fatal(err)
	}
	for i, res := range got.Forms[0].Results {
		if got.ActionsState != requests.ActionsDone || res.Status != requests.ResultDone || !strings.HasPrefix(string(res.Output), `{"id":"send-`) {
			t.Fatalf("the result %d: state %q result %+v", i, got.ActionsState, res)
		}
	}
	prompt := s.runs.resumes()[0]
	if strings.Count(prompt, `"status": "done"`) != 2 || !strings.Contains(prompt, `"edits"`) || strings.Contains(prompt, "carla") {
		t.Errorf("the prompt does not carry the two results and the edit:\n%s", prompt)
	}
}

// TestRequestActionsPaced proves the path of a paced batch: a multi choose
// form whose send action has a pace. The two picked mails go into one outbox
// batch with the gap and the window of the action, in the time zone of the
// user. The first mail goes at once. The second goes one gap after the
// first, and not before. The request is done after the second mail, and
// each result carries the batch.
func TestRequestActionsPaced(t *testing.T) {
	s := newActionStack(t)
	s.ob.WithRand(half)
	s.reqs.WithTimeZone(func() string { return "America/Sao_Paulo" })
	ctx := context.Background()
	form := chooseForm()
	form.Payload.Actions[0].Pace = &outbox.PaceSpec{GapMin: "30s", GapMax: "90s",
		Window: &outbox.WindowSpec{Days: []string{"mon", "tue", "wed", "thu", "fri"}, From: "08:00", To: "18:00"}}
	r, err := s.reqs.Create(ctx, s.actor(), requests.CreateOpts{Forms: []requests.FormOpts{form}})
	if err != nil {
		t.Fatal(err)
	}
	tue := time.Date(2026, 12, 22, 20, 0, 0, 0, time.UTC) // Tuesday 17:00 in São Paulo: inside the window
	s.clock.set(tue)
	answered, err := s.reqs.Answer(ctx, r.ID, requests.AnswerIn{By: requests.ByUser, Via: requests.ViaUI, Forms: []requests.FormAnswerIn{
		{FormAnswer: requests.FormAnswer{Decision: requests.DecisionChoose, Action: "send", Choices: []string{"ana", "bruno"}}},
	}}, 0)
	if err != nil {
		t.Fatal(err)
	}
	res := answered.Forms[0].Results
	if answered.ActionsState != requests.ActionsRunning || len(res) != 2 || res[0].Option != "ana" || res[1].Option != "bruno" ||
		res[0].Status != requests.ResultQueued || res[1].Status != requests.ResultQueued || res[0].Batch == "" || res[0].Batch != res[1].Batch {
		t.Fatalf("the answer: state %q results %+v", answered.ActionsState, res)
	}
	batch := res[0].Batch
	first, second := s.row(t, res[0].OutboxID), s.row(t, res[1].OutboxID)
	if first.BatchID != batch || second.BatchID != batch || first.GapMS != 0 || second.GapMS != 60_000 {
		t.Fatalf("the rows %+v and %+v, want both in batch %s with the gaps 0 and 60 s", first, second, batch)
	}
	var gapMin, gapMax int
	var window string
	if err := s.st.DB().QueryRowContext(ctx, `SELECT gap_min_ms, gap_max_ms, window_json FROM outbox_batches WHERE id=?`, batch).
		Scan(&gapMin, &gapMax, &window); err != nil || gapMin != 30_000 || gapMax != 90_000 ||
		window != `{"days":["mon","tue","wed","thu","fri"],"from":"08:00","to":"18:00","time_zone":"America/Sao_Paulo"}` {
		t.Fatalf("the batch keeps the pace: %d to %d ms, window %s (err %v)", gapMin, gapMax, window, err)
	}

	// The first tick sends the first mail. The second is the head now, but its time did not come.
	s.sendDue(t)
	s.sendDue(t)
	if calls := s.inputs(t); len(calls) != 1 || fmt.Sprint(calls[0]["to"]) != "[ana@example.com]" {
		t.Fatalf("after the first tick the program got %v", calls)
	}
	second = s.row(t, second.ID)
	if s.row(t, first.ID).Status != outbox.StatusSent || second.Status != outbox.StatusPending ||
		second.NextAttemptAt == nil || !second.NextAttemptAt.Equal(tue.Add(time.Minute)) {
		t.Fatalf("after the first tick: the second row is %s and due at %v; want pending, due one gap later", second.Status, second.NextAttemptAt)
	}
	waittest.Until(t, "the first result is done", func() bool {
		_, results := s.results(t, r.ID)
		return results[0].Status == requests.ResultDone
	})
	if state, results := s.results(t, r.ID); state != requests.ActionsRunning || results[1].Status != requests.ResultQueued ||
		results[1].Batch != batch || len(s.runs.resumes()) != 0 {
		t.Fatalf("after the first mail: state %q results %+v prompts %d", state, results, len(s.runs.resumes()))
	}
	// One second before the gap the second mail still waits. At the gap it goes.
	s.clock.set(tue.Add(time.Minute - time.Second))
	s.sendDue(t)
	if calls := s.inputs(t); len(calls) != 1 || s.row(t, second.ID).Status != outbox.StatusPending {
		t.Fatalf("at +59 s the program got %v", calls)
	}
	s.clock.set(tue.Add(time.Minute))
	s.sendDue(t)
	waittest.Until(t, "the run gets its prompt", func() bool { return len(s.runs.resumes()) == 1 })
	calls := s.inputs(t)
	if len(calls) != 2 || fmt.Sprint(calls[0]["to"])+fmt.Sprint(calls[1]["to"]) != "[ana@example.com][bruno@example.com]" {
		t.Fatalf("at +60 s the program got %v", calls)
	}
	state, results := s.results(t, r.ID)
	for _, res := range results {
		if state != requests.ActionsDone || res.Status != requests.ResultDone || res.Batch != batch || !strings.HasPrefix(string(res.Output), `{"id":"send-`) {
			t.Fatalf("after the second mail: state %q result %+v", state, res)
		}
	}
	prompt := s.runs.resumes()[0]
	if strings.Count(prompt, `"status": "done"`) != 2 || strings.Count(prompt, `"batch": "`+batch+`"`) != 2 || strings.Contains(prompt, "carla") {
		t.Errorf("the prompt does not carry the two results with their batch:\n%s", prompt)
	}
}

// TestRequestActionsPacedRepeat proves that a repeat start of the calls of
// a paced action, as after a restart, gives the rows and the batch of the
// first start: the dedupe key keeps each call in its first batch. The
// repeat makes an empty batch, and the prune removes it.
func TestRequestActionsPacedRepeat(t *testing.T) {
	s := newActionStack(t)
	s.ob.WithRand(half)
	ctx := context.Background()
	pace, err := (outbox.PaceSpec{GapMin: "30s", GapMax: "90s"}).Parse("")
	if err != nil {
		t.Fatal(err)
	}
	mail := func(option string) requests.QueuedCall {
		return requests.QueuedCall{Ref: requests.ActionRef{Request: "req_1", Form: 0, Option: option, Action: "send"},
			Call: requests.Call{Connection: "gmail", Operation: "send", Input: map[string]any{"to": []string{option + "@example.com"}, "text": requests.TextPlaceholder}},
			Text: "Hi " + option + ",", Format: "text"}
	}
	calls := []requests.QueuedCall{mail("ana"), mail("bruno")}
	first := s.ra.StartCalls(ctx, s.run(), calls, &pace)
	again := s.ra.StartCalls(ctx, s.run(), calls, &pace)
	for i := range first {
		if first[i].Err != nil || again[i].Err != nil || first[i].Batch == "" ||
			again[i].OutboxID != first[i].OutboxID || again[i].Batch != first[i].Batch {
			t.Fatalf("the start %d: first %+v, again %+v; want the same row in the same batch", i, first[i], again[i])
		}
	}
	batches := func() int {
		var n int
		if err := s.st.DB().QueryRow(`SELECT count(*) FROM outbox_batches`).Scan(&n); err != nil {
			t.Fatal(err)
		}
		return n
	}
	if n := batches(); n != 2 {
		t.Fatalf("batches after the repeat: %d, want the batch of the rows and the empty one", n)
	}
	if err := s.ob.Prune(ctx, fixedNow); err != nil {
		t.Fatal(err)
	}
	if n := batches(); n != 1 {
		t.Fatalf("batches after the prune: %d, want the batch of the rows only", n)
	}
	rows, _, err := s.ob.List(ctx, outbox.Filter{Batch: first[0].Batch})
	if err != nil || len(rows) != 2 {
		t.Fatalf("the rows of batch %s: %d (err %v), want 2", first[0].Batch, len(rows), err)
	}
}

// actionStack is the adapter of the request actions over the real
// connectors, outbox, mail renderer, and requests service. The runs are a
// store with one parked run that keeps the prompt of each resume.
type actionStack struct {
	t     *testing.T
	st    *store.Store
	conn  *connectors.Service
	ob    *outbox.Service
	reqs  *requests.Service
	ra    *requestActions
	runs  *actionRuns
	gate  *actionGate
	clock *actionClock
	calls string // the folder where the program of each call writes its input
}

// run is the run that asks in the tests.
func (*actionStack) run() requests.ActionRun {
	return requests.ActionRun{RunID: "run_1", WorkspaceID: "ws1", JobName: "ops/mail", Kind: runs.KindJob}
}

// actor is the run as the caller of the create of a request.
func (*actionStack) actor() tools.Actor {
	return tools.Actor{RunID: "run_1", Kind: runs.KindJob, JobID: "jb_1", Job: "ops/mail", WorkspaceID: "ws1"}
}

// row reads one outbox row.
func (s *actionStack) row(t *testing.T, id string) outbox.Row {
	t.Helper()
	r, err := s.ob.Get(context.Background(), id)
	if err != nil {
		t.Fatal(err)
	}
	return r
}

// input is the stored input of a row of a call.
func (s *actionStack) input(t *testing.T, row outbox.Row) map[string]any {
	t.Helper()
	var h struct{ Input map[string]any }
	if err := json.Unmarshal(row.Parts, &h); err != nil {
		t.Fatal(err)
	}
	return h.Input
}

// keys lists the dedupe keys of the rows of the calls, oldest first.
func (s *actionStack) keys(t *testing.T) []string {
	t.Helper()
	rows, _, err := s.ob.List(context.Background(), outbox.Filter{Kind: outbox.KindOperation, Oldest: true})
	if err != nil {
		t.Fatal(err)
	}
	var out []string
	for _, r := range rows {
		out = append(out, r.DedupeKey)
	}
	return out
}

// inputs lists the input of each call that the program got, in the order of
// the files of the calls.
func (s *actionStack) inputs(t *testing.T) []map[string]any {
	t.Helper()
	names, err := filepath.Glob(filepath.Join(s.calls, "*.json"))
	if err != nil {
		t.Fatal(err)
	}
	slices.Sort(names)
	var out []map[string]any
	for _, n := range names {
		b, err := os.ReadFile(n)
		if err != nil {
			t.Fatal(err)
		}
		var in map[string]any
		if err := json.Unmarshal(b, &in); err != nil {
			t.Fatalf("%s: %v", n, err)
		}
		out = append(out, in)
	}
	return out
}

// results reads the state of the actions and the results of the first form
// of a request.
func (s *actionStack) results(t *testing.T, id string) (requests.ActionsState, []requests.ActionResult) {
	t.Helper()
	r, err := s.reqs.Get(context.Background(), id)
	if err != nil {
		t.Fatal(err)
	}
	return r.ActionsState, r.Forms[0].Results
}

// sendDue runs one tick of the worker of the outbox at the time of the
// clock.
func (s *actionStack) sendDue(t *testing.T) {
	t.Helper()
	if err := s.ob.SendDue(context.Background(), s.clock.at()); err != nil {
		t.Fatal(err)
	}
}

// actionClock is the clock of the outbox in the tests of the request
// actions. A test moves it to bring the next row of a batch due.
type actionClock struct {
	mu  sync.Mutex
	now time.Time
}

func (c *actionClock) at() time.Time {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.now
}

func (c *actionClock) set(t time.Time) {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.now = t
}

// actionGate is a contact gate that allows each send and keeps its senders.
type actionGate struct{ senders []workspaces.Sender }

func (g *actionGate) CheckSend(_ context.Context, _ string, who workspaces.Sender, _ []contacts.Target) (contacts.Policy, contacts.Verdict, error) {
	g.senders = append(g.senders, who)
	return contacts.Policy{}, contacts.Verdict{Decision: contacts.DecisionSend}, nil
}

func (*actionGate) RaiseHeld(context.Context, connectors.HeldSend) (string, error) { return "", nil }

// actionKit gives each run one access to the connections.
type actionKit map[string]runs.Access

func (k actionKit) RunAccess(_ context.Context, runID string) runs.Access { return k[runID] }

// actionRuns is the run store of the tests of the request actions. It
// holds one parked run with a session, and it keeps the prompt of each resume.
type actionRuns struct {
	mu      sync.Mutex
	run     runs.Run
	prompts []string
	parker  *runs.Parker
}

func (r *actionRuns) Get(context.Context, string) (*runs.Run, error) {
	c := r.run
	return &c, nil
}

func (*actionRuns) Unpark(context.Context, string, runs.EndReason) error { return nil }

func (*actionRuns) AddEvent(context.Context, string, string, string, any) {}

func (r *actionRuns) Deliver(ctx context.Context, runID string, extra ...runs.ParkDelivery) (runs.DeliverResult, error) {
	return r.parker.Deliver(ctx, runID, extra...)
}

func (r *actionRuns) Resume(_ context.Context, _ string, o runs.ResumeOpts) (*runs.Run, error) {
	r.mu.Lock()
	defer r.mu.Unlock()
	r.prompts = append(r.prompts, o.Prompt)
	next := r.run
	next.TurnCount++
	return &next, nil
}

func (r *actionRuns) Fresh(ctx context.Context, prevID string, o runs.ResumeOpts) (*runs.Run, error) {
	return r.Resume(ctx, prevID, o)
}

func (r *actionRuns) resumes() []string {
	r.mu.Lock()
	defer r.mu.Unlock()
	return append([]string(nil), r.prompts...)
}

// proPlan is a cloud plan that grants requests.
type proPlan struct{}

func (proPlan) Entitlement() entitle.State {
	return entitle.State{Linked: true, Plan: "pro_cloud", Features: []entitle.Feature{entitle.Requests}}
}

// newActionStack builds a connection gmail with a program that records each
// call, and the services of the request actions over it.
func newActionStack(t *testing.T) *actionStack {
	t.Helper()
	dir := t.TempDir()
	home.SetBase(dir)
	t.Setenv("TREBI_HOME", dir)
	t.Cleanup(func() { home.SetBase("") })
	st, err := storetest.OpenPath(filepath.Join(dir, "trebi.db"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = st.Close() })
	s := &actionStack{t: t, st: st, gate: &actionGate{}, calls: filepath.Join(dir, "calls"), clock: &actionClock{now: fixedNow}}
	if err := os.MkdirAll(s.calls, 0o755); err != nil {
		t.Fatal(err)
	}
	// The program of each operation stores its stdin (the input of the call)
	// in a file, and answers the id of the call.
	bin := filepath.Join(dir, "fakeop")
	prog := "#!/bin/sh\ncat > \"" + s.calls + "/$1-$$.json\"\nprintf '{\"id\":\"%s-%s\"}' \"$1\" \"$$\"\n"
	if err := os.WriteFile(bin, []byte(prog), 0o755); err != nil { //nolint:gosec // test program
		t.Fatal(err)
	}
	str := manifest.InputField{Type: "string"}
	arr := manifest.InputField{Type: "array", Items: &str}
	fields := func(required string, f map[string]manifest.InputField) *manifest.InputSchema {
		return &manifest.InputSchema{Type: "object", Properties: f, Required: []string{required}}
	}
	op := func(name, label string, in *manifest.InputSchema, to ...string) manifest.Operation {
		o := manifest.Operation{Name: name, Label: label, Default: manifest.OpAsk, Command: []string{bin, name}, Output: manifest.OutputJSON, Input: in}
		if len(to) > 0 {
			o.Recipient = &manifest.Recipient{Fields: to, Kind: manifest.RecipientAddress}
		}
		return o
	}
	m := manifest.Manifest{Schema: manifest.SchemaID, Name: "gmail", Title: "Gmail", Description: "Test connector.", Version: "1.0.0",
		Actions: &manifest.Actions{Operations: []manifest.Operation{
			op("reply", "Save a reply as a draft", fields("id", map[string]manifest.InputField{"id": str, "html": str})),
			op("reply_send", "Send a reply", fields("id", map[string]manifest.InputField{"id": str, "to": arr, "html": str}), "to"),
			op("send", "Send mail", fields("to", map[string]manifest.InputField{"to": arr, "cc": str, "subject": str, "text": str, "html": str, "n": {Type: "integer"}}), "to", "cc"),
		}}}
	s.conn = connectors.New(st, workspaces.New(st), nil)
	s.conn.SetSecrets(secretsvc.New(st, secrets.HomeDir(), nil, nil))
	if _, err := s.conn.Create(context.Background(), connectors.Connection{Type: "gmail", Slug: "gmail", From: connectors.FromInline, Manifest: &m}); err != nil {
		t.Fatal(err)
	}
	s.runs = &actionRuns{run: runs.Run{ID: "run_1", Workspace: "ws1", JobID: "jb_1", JobName: "ops/mail", Kind: runs.KindJob,
		Status: runs.StatusParked, SessionID: "sess-1", Harness: "fake", Runtime: "cli", WorkingDir: dir}}
	s.reqs = requests.NewService(st, s.runs, proPlan{}, requests.NewReportStore(filepath.Join(dir, "requests")), requests.Options{})
	s.runs.parker = runs.NewParker(s.runs, s.runs, s.reqs)
	s.ob = outbox.New(st).WithClock(s.clock.at)
	ops := connectors.NewOperations(s.conn, actionKit{"run_1": {Connectors: []string{"gmail"}}}, nil, s.gate, s.ob)
	s.ra = newRequestActions(ops, s.ob, email.NewRenderer(), s.reqs)
	ops.WithSettler(s.ra)
	ops.Register(s.ob)
	s.reqs.WithActions(s.ra)
	return s
}

// reviewForm is a review form with three actions: a call that saves a
// draft, a call that sends, and no call.
func reviewForm() requests.FormOpts {
	call := func(op string, extra map[string]any) *requests.Call {
		in := map[string]any{"id": "INBOX:4812", "html": requests.HTMLPlaceholder}
		for k, v := range extra {
			in[k] = v
		}
		return &requests.Call{Connection: "gmail", Operation: op, Input: in}
	}
	return requests.FormOpts{Type: requests.TypeReview, Title: "Reply to Scott Lee", Payload: requests.Payload{
		Draft: &requests.Draft{Format: "markdown", Text: "Hi Scott,\n\nTwo things cause this error..."},
		Actions: []requests.Action{
			{ID: "draft", Label: "Save as draft", Default: true, Call: call("reply", nil)},
			{ID: "send", Label: "Send now", Call: call("reply_send", map[string]any{"to": []string{"scott@example.com"}})},
			{ID: "discard", Label: "Discard"},
		},
	}}
}

// chooseForm is a multi choose form with three mails. Each mail has a draft
// and a call for the action send.
func chooseForm() requests.FormOpts {
	mail := func(id, text string) requests.Option {
		return requests.Option{ID: id, Label: id, Draft: &requests.Draft{Format: "markdown", Text: text},
			Calls: map[string]requests.Call{"send": {Connection: "gmail", Operation: "send",
				Input: map[string]any{"to": []string{id + "@example.com"}, "subject": "Sling", "html": requests.HTMLPlaceholder}}}}
	}
	return requests.FormOpts{Type: requests.TypeChoose, Title: "Pick the mails to send", Payload: requests.Payload{
		Multi:   true,
		Actions: []requests.Action{{ID: "send", Label: "Send now"}, {ID: "hold", Label: "Keep for later"}},
		Options: []requests.Option{
			mail("ana", "Hi Ana,\n\nI saw your **talk**."),
			mail("bruno", "Hi Bruno,\n\nA short follow-up on my last mail."),
			mail("carla", "Hi Carla,\n\nWelcome aboard."),
		},
	}}
}

// half is a random source that gives the middle of a range: 60 s for 30 s
// to 90 s.
func half(n int64) int64 { return n / 2 }
