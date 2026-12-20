package requests

import (
	"encoding/json"
	"flag"
	"os"
	"path/filepath"
	"reflect"
	"regexp"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/trebi-ai/trebi/internal/runs"
)

var update = flag.Bool("update", false, "rewrite the golden files")

var jsonBlock = regexp.MustCompile("(?s)```json\n(.*?)```\n")

type promptCase struct {
	name    string
	reqs    []Request
	capsule bool
}

var promptAt = time.Date(2026, 9, 28, 14, 5, 0, 0, time.UTC)

// promptAnswer is one form answer and who gave it.
type promptAnswer struct {
	FormAnswer
	By, Via string
}

var (
	// replyActions are the actions of a review form, as Trebi stores them after the check of the calls.
	replyActions = []Action{
		{ID: "draft", Label: "Save as draft", Default: true, Call: &Call{Connection: "gmail", ConnectionID: "con_7q2x", ConnectionTitle: "Gmail",
			Operation: "reply", OperationLabel: "Save a reply as a draft", Input: map[string]any{"id": "INBOX:4812", "html": HTMLPlaceholder}}},
		{ID: "send", Label: "Send now", Detail: "Sends at once from your Gmail", Sends: true, Call: &Call{Connection: "gmail", ConnectionID: "con_7q2x",
			ConnectionTitle: "Gmail", Operation: "reply_send", OperationLabel: "Send a reply", Recipients: []string{"ana@example.com"}, From: "support@sling.io",
			Thread: "RE: Sling CLI - passwords in plain text", Sends: true, Input: map[string]any{"id": "INBOX:4812", "to": []string{"ana@example.com"}, "html": HTMLPlaceholder}}},
		{ID: "discard", Label: "Discard"},
	}
	sendHold    = []Action{{ID: "send", Label: "Send now", Sends: true}, {ID: "hold", Label: "Keep for later"}}
	mailOptions = []Option{
		mailOption("m1", "Ana Souza", "First mail", "Hi Ana,\n\nI saw your talk...", Call{Connection: "gmail-2", ConnectionID: "con_9k1p", ConnectionTitle: "Gmail (Sling)",
			Operation: "send", OperationLabel: "Send mail", Recipients: []string{"ana@example.com"}, Sends: true,
			Input: map[string]any{"to": []string{"ana@example.com"}, "html": HTMLPlaceholder}}),
		mailOption("m2", "Bruno Lima", "Follow-up", "Hi Bruno,\n\nA short follow-up...", Call{Connection: "gmail-2", ConnectionID: "con_9k1p", ConnectionTitle: "Gmail (Sling)",
			Operation: "reply_send", OperationLabel: "Send a reply", Recipients: []string{"bruno@example.com"}, Sends: true, Thread: "Sling and your data team",
			Input: map[string]any{"id": "SENT:991", "html": HTMLPlaceholder}}),
	}
	// sendResults are the results of the two calls of a batch, as Trebi stores them.
	sendResults = []ActionResult{
		{Option: "m1", Action: "send", Connection: "con_9k1p", ConnectionTitle: "Gmail (Sling)", Operation: "send", OperationLabel: "Send mail",
			Recipients: []string{"ana@example.com"}, Status: ResultDone, OutboxID: "01JFQ9A2AAAAAAAAAAAAAAAAAA",
			Output: json.RawMessage(`{"message_id":"<1876@mail.gmail.com>"}`), At: &resultAt},
		{Option: "m2", Action: "send", Connection: "con_9k1p", ConnectionTitle: "Gmail (Sling)", Operation: "reply_send", OperationLabel: "Send a reply",
			Recipients: []string{"bruno@example.com"}, Status: ResultFailed, OutboxID: "01JFQ9A2CCCCCCCCCCCCCCCCCC", Error: "Gmail returned 500", At: &resultAt},
	}
	// replyResult is the result of the call of a review, as Trebi stores it.
	replyResult = ActionResult{Action: "send", Connection: "con_7q2x", ConnectionTitle: "Gmail", Operation: "reply_send", OperationLabel: "Send a reply",
		Recipients: []string{"ana@example.com"}, Status: ResultDone, OutboxID: "01JFQ9A2AAAAAAAAAAAAAAAAAA",
		Output: json.RawMessage(`{"message_id":"<1876@mail.gmail.com>"}`), At: &resultAt}
	resultAt = time.Date(2026, 9, 28, 14, 5, 3, 0, time.UTC)
)

func promptCases() []promptCase {
	draft := &Draft{Format: "markdown", Text: "Hi Ana,\n\nThe invoice is attached.\n"}
	editText := "Hi Ana,\n\nUse `trebi` and \"quotes\" <html> & more. \nLine two.\n"
	opts := []Option{{ID: "a", Label: "Plan A"}, {ID: "b", Label: "Plan B", Detail: "slower"}, {ID: "c", Label: "Plan C"}}
	schema := json.RawMessage(`{"type":"object","properties":{"name":{"type":"string"},"count":{"type":"integer"},"ok":{"type":"boolean"},"notes":{"type":"string","format":"multiline"}}}`)
	user := func(d Decision) *promptAnswer {
		return &promptAnswer{FormAnswer: FormAnswer{Decision: d}, By: ByUser, Via: ViaUI}
	}
	with := func(a *promptAnswer, f func(*promptAnswer)) *promptAnswer { f(a); return a }
	three := withForms(
		promptReq("R01", TypeConfirm, "Delete the old branch", Payload{}, with(user(DecisionApprove), func(a *promptAnswer) { a.Note = "Keep the tag." })),
		Form{Type: TypeChoose, Title: "Pick a plan", Payload: Payload{Options: opts}, Answer: &FormAnswer{Decision: DecisionChoose, Choices: []string{"b"}}},
		Form{Type: TypeReview, Title: "Send the reply to Ana", Payload: Payload{Draft: draft}, Answer: &FormAnswer{Decision: DecisionEdit, Text: editText}},
	)
	threeLong := withForms(
		promptReq("R01", TypeConfirm, "Delete the old branch", Payload{}, user(DecisionApprove)),
		Form{Type: TypeChoose, Title: "Pick a plan", Payload: Payload{Options: opts}, Answer: &FormAnswer{Decision: DecisionChoose, Choices: []string{"b"}}},
		Form{Type: TypeReview, Title: "Send the reply to Ana", Payload: Payload{Draft: draft}, Answer: &FormAnswer{Decision: DecisionEdit, Text: strings.Repeat("x", 40<<10)}},
	)
	return []promptCase{
		{name: "confirm-approve", reqs: []Request{promptReq("R01", TypeConfirm, "Delete the old branch", Payload{}, user(DecisionApprove))}},
		{name: "confirm-approve-note", reqs: []Request{promptReq("R01", TypeConfirm, "Delete the old branch", Payload{}, with(user(DecisionApprove), func(a *promptAnswer) { a.Note = "Keep the tag." }))}},
		{name: "confirm-reject", reqs: []Request{promptReq("R01", TypeConfirm, "Delete the old branch", Payload{}, with(user(DecisionReject), func(a *promptAnswer) { a.Note = "Not this week." }))}},
		{name: "review-approve", reqs: []Request{promptReq("R01", TypeReview, "Send the reply to Ana", Payload{Draft: draft}, user(DecisionApprove))}},
		{name: "review-edit", reqs: []Request{promptReq("R01", TypeReview, "Send the reply to Ana", Payload{Draft: draft}, with(user(DecisionEdit), func(a *promptAnswer) { a.Text = editText }))}},
		{name: "review-edit-unicode", reqs: []Request{promptReq("R01", TypeReview, "Send the reply to Ana", Payload{Draft: draft}, with(user(DecisionEdit), func(a *promptAnswer) { a.Text = "Merci 🎉 — שלום עולם\n"; a.Via = ViaEmail }))}},
		{name: "review-reject", reqs: []Request{promptReq("R01", TypeReview, "Send the reply to Ana", Payload{Draft: draft}, user(DecisionReject))}},
		{name: "respond", reqs: []Request{promptReq("R01", TypeConfirm, "Delete the old branch", Payload{}, with(user(DecisionRespond), func(a *promptAnswer) {
			a.Message = "First check who uses it.\n\nThen ask me again."
			a.By, a.Via = ByAssistant, ViaAsst
		}))}},
		{name: "choose-one", reqs: []Request{promptReq("R01", TypeChoose, "Pick a plan", Payload{Options: opts}, with(user(DecisionChoose), func(a *promptAnswer) { a.Choices = []string{"b"}; a.Via = ViaCLI }))}},
		{name: "choose-multi", reqs: []Request{promptReq("R01", TypeChoose, "Pick plans", Payload{Options: opts, Multi: true}, with(user(DecisionChoose), func(a *promptAnswer) { a.Choices = []string{"a", "c"} }))}},
		{name: "form-submit", reqs: []Request{promptReq("R01", TypeForm, "Fill in the order", Payload{Schema: schema}, with(user(DecisionSubmit), func(a *promptAnswer) {
			a.Values = json.RawMessage(`{"name": "Ana", "count": 3, "ok": true, "notes": "line one\nline two"}`)
		}))}},
		{name: "expired", reqs: []Request{promptReq("R01", TypeConfirm, "Delete the old branch", Payload{}, nil)}},
		{name: "two-requests", reqs: []Request{
			promptReq("R01", TypeConfirm, "Delete the old branch", Payload{}, user(DecisionApprove)),
			promptReq("R02", TypeChoose, "Pick a plan", Payload{Options: opts}, with(user(DecisionChoose), func(a *promptAnswer) { a.Choices = []string{"a"} })),
		}},
		{name: "truncated", reqs: []Request{promptReq("R01", TypeReview, "Send the reply to Ana", Payload{Draft: draft}, with(user(DecisionEdit), func(a *promptAnswer) { a.Text = strings.Repeat("x", 40<<10) }))}},
		{name: "three-forms", reqs: []Request{three}},
		{name: "three-forms-truncated", reqs: []Request{threeLong}},
		{name: "capsule-review-edit", capsule: true, reqs: []Request{promptReq("R01", TypeReview, "Send the reply to Ana", Payload{Draft: draft}, with(user(DecisionEdit), func(a *promptAnswer) { a.Text = editText }))}},
		{name: "review-action-edit", reqs: []Request{withResults(promptReq("R01", TypeReview, "Send the reply to Ana", Payload{Draft: draft, Actions: replyActions},
			with(user(DecisionEdit), func(a *promptAnswer) { a.Text, a.Action, a.Note = editText, "send", "Shorter intro." })), replyResult)}},
		{name: "review-action-discard", reqs: []Request{promptReq("R01", TypeReview, "Send the reply to Ana", Payload{Draft: draft, Actions: replyActions},
			with(user(DecisionApprove), func(a *promptAnswer) { a.Action = "discard" }))}},
		{name: "choose-action-edits", reqs: []Request{withResults(promptReq("R01", TypeChoose, "Send the outreach mails", Payload{Options: mailOptions, Multi: true, Actions: sendHold},
			with(user(DecisionChoose), func(a *promptAnswer) {
				a.Action, a.Choices = "send", []string{"m1", "m2"}
				a.Edits = map[string]string{"m2": "Hi Bruno,\n\nA short follow-up on my last mail..."}
			})), sendResults...)}},
		{name: "capsule-review-action", capsule: true, reqs: []Request{withResults(promptReq("R01", TypeReview, "Send the reply to Ana", Payload{Draft: draft, Actions: replyActions},
			with(user(DecisionEdit), func(a *promptAnswer) { a.Text, a.Action = editText, "send" })), replyResult)}},
	}
}

func (c promptCase) render() string {
	d := Delivery{Run: &runs.Run{ID: "RUN1"}, Requests: c.reqs}
	if c.capsule {
		return d.CapsulePrompt()
	}
	return d.Prompt()
}

func TestResumePrompt(t *testing.T) {
	t.Parallel()
	for _, c := range promptCases() {
		got := c.render()
		path := filepath.Join("testdata", "prompts", c.name+".golden")
		if *update {
			if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
				t.Fatal(err)
			}
			if err := os.WriteFile(path, []byte(got), 0o644); err != nil {
				t.Fatal(err)
			}
			continue
		}
		want, err := os.ReadFile(path)
		if err != nil {
			t.Fatalf("%s: %v (run with -update)", c.name, err)
		}
		if got != string(want) {
			t.Errorf("%s: prompt differs from %s\n--- got ---\n%s", c.name, path, got)
		}
	}
}

// TestResumePromptJSONRoundTrip proves that the model gets the exact answer
// data back from the fenced JSON of each golden.
func TestResumePromptJSONRoundTrip(t *testing.T) {
	t.Parallel()
	for _, c := range promptCases() {
		data, err := os.ReadFile(filepath.Join("testdata", "prompts", c.name+".golden"))
		if err != nil {
			t.Fatal(err)
		}
		var answers []answerJSON
		for _, m := range jsonBlock.FindAllSubmatch(data, -1) {
			var j answerJSON
			if err := json.Unmarshal(m[1], &j); err != nil {
				t.Fatalf("%s: %v", c.name, err)
			}
			if j.Decision != "" {
				answers = append(answers, j)
			}
		}
		var forms []Form
		var ids []string
		for _, r := range c.reqs {
			for _, f := range r.Forms {
				if r.Status != StatusAnswered || f.Answer == nil {
					f.Answer = &FormAnswer{Decision: DecisionExpired}
				}
				forms = append(forms, f)
				ids = append(ids, r.ID)
			}
		}
		if len(answers) != len(forms) {
			t.Fatalf("%s: %d answer blocks, want %d", c.name, len(answers), len(forms))
		}
		for i, f := range forms {
			got, a := answers[i], f.Answer
			if got.RequestID != ids[i] || got.Idx != f.Idx || got.Decision != a.Decision {
				t.Errorf("%s: block %d is %s/%d/%s", c.name, i, got.RequestID, got.Idx, got.Decision)
			}
			if got.Truncated {
				continue
			}
			if got.Text != a.Text || got.Message != a.Message || got.Note != a.Note || got.Action != a.Action ||
				!reflect.DeepEqual(got.Choices, a.Choices) || !reflect.DeepEqual(got.Edits, a.Edits) {
				t.Errorf("%s: block %d does not match the answer", c.name, i)
			}
			if len(a.Values) > 0 {
				var want, have any
				_ = json.Unmarshal(a.Values, &want)   // fixed test input
				_ = json.Unmarshal(got.Values, &have) // checked by DeepEqual
				if !reflect.DeepEqual(want, have) {
					t.Errorf("%s: values %s, want %s", c.name, got.Values, a.Values)
				}
			}
		}
	}
}

func TestPromptTruncates(t *testing.T) {
	t.Parallel()
	for _, c := range promptCases() {
		if c.name != "truncated" && c.name != "three-forms-truncated" {
			continue
		}
		got := c.render()
		if len(got) > maxPrompt || !strings.Contains(got, "trebi request get R01") {
			t.Fatalf("truncated prompt: %d bytes", len(got))
		}
	}
}

// TestPromptOperationApproval pins the decision lines of an operation
// approval.
func TestPromptOperationApproval(t *testing.T) {
	t.Parallel()
	cases := []struct {
		d    Decision
		want string
	}{
		{DecisionApprove, "The person allowed this one call. Call the operation again with exactly the same input. The approval allows one call only."},
		{DecisionReject, "The person did not allow the call. Do not call it again. Tell the user what you need."},
		{DecisionExpired, "Nothing is approved. The person did not answer in time."},
	}
	for _, c := range cases {
		f, a := Form{Type: TypeConfirm}, FormAnswer{Decision: c.d}
		if got := instruction(f, a, SourceOperation); got != c.want {
			t.Errorf("%s: %q, want %q", c.d, got, c.want)
		}
	}
	// A request of another source keeps its lines.
	f, a := Form{Type: TypeConfirm}, FormAnswer{Decision: DecisionApprove}
	if got := instruction(f, a, ""); got != "Do the action as proposed." {
		t.Errorf("a run request: %q", got)
	}
}

// TestPromptActionResults pins the prompt of an answer with an action: the
// block has the action, the edits, and the results after the old fields,
// and the decision line says what Trebi did.
func TestPromptActionResults(t *testing.T) {
	t.Parallel()
	cases := map[string]promptCase{}
	for _, c := range promptCases() {
		cases[c.name] = c
	}
	// The block gives the action, the edits, and the results back, after the old fields.
	p := cases["choose-action-edits"].render()
	blocks := jsonBlock.FindAllSubmatch([]byte(p), -1)
	if len(blocks) != 1 {
		t.Fatalf("%d blocks, want 1", len(blocks))
	}
	var j answerJSON
	if err := json.Unmarshal(blocks[0][1], &j); err != nil {
		t.Fatal(err)
	}
	if got := blockKeys(blocks[0][1]); !slices.Equal(got, []string{"request_id", "idx", "type", "title", "decision", "choices", "action", "edits", "results"}) {
		t.Errorf("keys of the block: %v", got)
	}
	got, want := j.Results, slices.Clone(sendResults)
	got[0].Output, want[0].Output = compact(got[0].Output), compact(want[0].Output) // the block indents the output
	if j.Action != "send" || !reflect.DeepEqual(j.Edits, map[string]string{"m2": "Hi Bruno,\n\nA short follow-up on my last mail..."}) || !reflect.DeepEqual(got, want) {
		t.Errorf("the block does not give the answer data back: %+v", j)
	}
	const ran = "Trebi did the action that the person picked, with the text of the person. Do not send or save it again. Read results: each call is done, failed, canceled, or refused.\n"
	if !strings.Contains(p, "Decision: choose. "+ran) {
		t.Errorf("the decision line of a choose with a call:\n%s", p)
	}
	p = cases["review-action-edit"].render()
	blocks = jsonBlock.FindAllSubmatch([]byte(p), -1)
	if got := blockKeys(blocks[0][1]); !slices.Equal(got, []string{"request_id", "idx", "type", "title", "decision", "text", "note", "action", "results"}) {
		t.Errorf("keys of the block of a review: %v", got)
	}
	if !strings.Contains(p, "Decision: edit. "+ran) {
		t.Errorf("the decision line of an edit with a call:\n%s", p)
	}
	// An action with no call: the line names the action, and there are no results.
	p = cases["review-action-discard"].render()
	blocks = jsonBlock.FindAllSubmatch([]byte(p), -1)
	if got := blockKeys(blocks[0][1]); !slices.Equal(got, []string{"request_id", "idx", "type", "title", "decision", "action"}) {
		t.Errorf("keys of the block of an action with no call: %v", got)
	}
	if !strings.Contains(p, "Decision: approve. The person picked Discard. Trebi did nothing.\n") {
		t.Errorf("the decision line of an action with no call:\n%s", p)
	}
	// The capsule of a fresh run restates the actions of the form.
	p = cases["capsule-review-action"].render()
	blocks = jsonBlock.FindAllSubmatch([]byte(p), -1)
	var asked askedJSON
	if err := json.Unmarshal(blocks[0][1], &asked); err != nil {
		t.Fatal(err)
	}
	if acts := asked.Actions; len(acts) != 3 || !acts[0].Default || acts[0].Call == nil || acts[1].Call == nil || acts[2].Call != nil || !acts[1].Sends {
		t.Errorf("the capsule does not restate the actions: %+v", acts)
	}
	// The old blocks keep their fields and their order.
	for _, name := range []string{"confirm-approve-note", "review-edit", "choose-multi", "form-submit", "three-forms", "truncated", "capsule-review-edit"} {
		data, err := os.ReadFile(filepath.Join("testdata", "prompts", name+".golden"))
		if err != nil {
			t.Fatal(err)
		}
		for i, m := range jsonBlock.FindAllSubmatch(data, -1) {
			keys := blockKeys(m[1])
			if !slices.Contains(keys, "decision") {
				continue // a form of a capsule, not an answer
			}
			last := -1
			for _, k := range keys {
				at := slices.Index(oldKeys, k)
				if at < 0 {
					t.Errorf("%s block %d: the new key %q is in an old prompt", name, i, k)
					continue
				}
				if at < last {
					t.Errorf("%s block %d: the key %q left the old order", name, i, k)
				}
				last = at
			}
		}
	}
}

// oldKeys are the fields of a block before the actions, in their order.
var oldKeys = []string{"request_id", "idx", "type", "title", "decision", "text", "message", "choices", "values", "note", "truncated"}

// blockKeys lists the top-level keys of a JSON block of the prompt, in order.
func blockKeys(block []byte) []string {
	var keys []string
	for _, m := range blockKey.FindAllSubmatch(block, -1) {
		keys = append(keys, string(m[1]))
	}
	return keys
}

var blockKey = regexp.MustCompile(`(?m)^  "([a-z_]+)":`)

// withResults sets the results of the first form of r.
func withResults(r Request, res ...ActionResult) Request {
	r.Forms[0].Results = res
	return r
}

func promptReq(id string, t Type, title string, p Payload, a *promptAnswer) Request {
	r := Request{ID: id, RunID: "RUN1", Title: title, Status: StatusAnswered, Forms: []Form{{Type: t, Title: title, Payload: p}}}
	if a == nil || a.Decision == DecisionExpired {
		r.Status = StatusExpired
		r.Answered = &Answered{By: ViaDaemon, Via: ViaDaemon, At: promptAt}
		return r
	}
	r.Answered = &Answered{By: a.By, Via: a.Via, At: promptAt}
	fa := a.FormAnswer
	r.Forms[0].Answer = &fa
	return r
}

// withForms adds forms with their answers to r, in idx order.
func withForms(r Request, forms ...Form) Request {
	for _, f := range forms {
		f.Idx = len(r.Forms)
		r.Forms = append(r.Forms, f)
	}
	r.Title = "Ship the release"
	return r
}

// mailOption is one option of a batch: a mail with its draft and its call for the action send.
func mailOption(id, label, group, text string, call Call) Option {
	return Option{ID: id, Label: label, Detail: strings.ToLower(strings.Split(label, " ")[0]) + "@example.com", Group: group,
		Draft: &Draft{Format: "markdown", Text: text}, Calls: map[string]Call{"send": call}}
}
