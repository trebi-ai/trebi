package requests

import (
	"encoding/json"
	"errors"
	"fmt"
	"reflect"
	"slices"
	"strings"
	"testing"

	"github.com/trebi-ai/trebi/internal/outbox"
	"github.com/trebi-ai/trebi/internal/runs"
)

// TestDecisionTable covers each cell of plan B.2.
func TestDecisionTable(t *testing.T) {
	t.Parallel()
	all := []Decision{DecisionApprove, DecisionEdit, DecisionReject, DecisionRespond, DecisionChoose, DecisionSubmit}
	for _, typ := range []Type{TypeConfirm, TypeReview, TypeChoose, TypeForm} {
		r := validForm(typ)
		if err := r.Validate(); err != nil {
			t.Fatalf("%s: %v", typ, err)
		}
		for _, d := range all {
			err := validAnswer(d).ValidateFor(r)
			if want := slices.Contains(typ.decisions(), d); want != (err == nil) {
				t.Errorf("%s/%s: err %v, allowed %v", typ, d, err, want)
			}
			if err != nil && !errors.Is(err, ErrInvalid) {
				t.Errorf("%s/%s: %v is not ErrInvalid", typ, d, err)
			}
		}
	}
}

func TestAllowNarrows(t *testing.T) {
	t.Parallel()
	r := validForm(TypeConfirm)
	r.Allow = []Decision{DecisionApprove}
	if err := r.Validate(); err != nil {
		t.Fatal(err)
	}
	if err := validAnswer(DecisionReject).ValidateFor(r); err == nil {
		t.Error("reject passes outside allow")
	}
	r = validForm(TypeConfirm)
	r.Allow = []Decision{DecisionEdit}
	if err := r.Validate(); err == nil {
		t.Error("allow edit passes on confirm")
	}
}

func TestAnswerRules(t *testing.T) {
	t.Parallel()
	review, choose := validForm(TypeReview), validForm(TypeChoose)
	for _, r := range []*Form{&review, &choose} {
		if err := r.Validate(); err != nil {
			t.Fatal(err)
		}
	}
	cases := []struct {
		name  string
		r     Form
		a     FormAnswer
		field string
	}{
		{"edit equal to draft", review, FormAnswer{Decision: DecisionEdit, Text: "draft"}, "text"},
		{"edit empty", review, FormAnswer{Decision: DecisionEdit}, "text"},
		{"respond empty", review, FormAnswer{Decision: DecisionRespond, Message: "  "}, "message"},
		{"choose unknown", choose, FormAnswer{Decision: DecisionChoose, Choices: []string{"z"}}, "choices"},
		{"choose two single", choose, FormAnswer{Decision: DecisionChoose, Choices: []string{"a", "b"}}, "choices"},
		{"expired by hand", review, FormAnswer{Decision: DecisionExpired}, "decision"},
		{"prefix in text", review, FormAnswer{Decision: DecisionEdit, Text: "x " + runs.CompletionPrefix}, "text"},
		{"prefix in message", review, FormAnswer{Decision: DecisionRespond, Message: runs.CompletionPrefix}, "message"},
		{"prefix in note", review, FormAnswer{Decision: DecisionApprove, Note: runs.CompletionPrefix}, "note"},
	}
	for _, c := range cases {
		var fe *FieldError
		if err := c.a.ValidateFor(c.r); !errors.As(err, &fe) || fe.Field != c.field {
			t.Errorf("%s: err %v, want field %s", c.name, err, c.field)
		}
	}
	choose.Payload.Multi = true
	if err := (FormAnswer{Decision: DecisionChoose, Choices: []string{"a", "b"}}).ValidateFor(choose); err != nil {
		t.Errorf("multi choose: %v", err)
	}
}

func TestValidatePayload(t *testing.T) {
	t.Parallel()
	cases := []struct {
		name  string
		r     Form
		field string
	}{
		{"bad type", Form{Type: "vote", Title: "x"}, "type"},
		{"no title", Form{Type: TypeConfirm}, "title"},
		{"review no draft", Form{Type: TypeReview, Title: "x"}, "draft"},
		{"draft on confirm", Form{Type: TypeConfirm, Title: "x", Payload: Payload{Draft: &Draft{Text: "a"}}}, "draft"},
		{"bad format", Form{Type: TypeReview, Title: "x", Payload: Payload{Draft: &Draft{Format: "html", Text: "a"}}}, "draft.format"},
		{"choose no options", Form{Type: TypeChoose, Title: "x"}, "options"},
		{"duplicate option", Form{Type: TypeChoose, Title: "x", Payload: Payload{Options: []Option{{ID: "a", Label: "A"}, {ID: "a", Label: "B"}}}}, "options[1].id"},
		{"form no schema", Form{Type: TypeForm, Title: "x"}, "schema"},
	}
	for _, c := range cases {
		var fe *FieldError
		if err := c.r.Validate(); !errors.As(err, &fe) || fe.Field != c.field {
			t.Errorf("%s: err %v, want field %s", c.name, err, c.field)
		}
	}
	r := validForm(TypeConfirm)
	if err := r.Validate(); err != nil || len(r.Allow) != 3 {
		t.Errorf("defaults: %v %v", err, r.Allow)
	}
}

// TestRequestValidate checks the form count and names the bad form.
func TestRequestValidate(t *testing.T) {
	t.Parallel()
	forms := func(n int) []Form {
		out := make([]Form, n)
		for i := range out {
			out[i] = validForm(TypeConfirm)
			out[i].Idx = i
		}
		return out
	}
	bad := forms(2)
	bad[1].Type = "vote"
	forged := forms(1)
	forged[0].Target = OperationTargetPrefix + "x/y/z"
	made := forms(1)
	made[0].Payload.Operation = &Call{Connection: "gmail", Operation: "send"}
	cases := []struct {
		name  string
		r     Request
		field string
	}{
		{"no forms", Request{Title: "x"}, "forms"},
		{"too many forms", Request{Title: "x", Forms: forms(maxForms + 1)}, "forms"},
		{"no title", Request{Forms: forms(1)}, "title"},
		{"bad form", Request{Title: "x", Forms: bad}, "forms[1].type"},
		{"operation target", Request{Title: "x", Forms: forged}, "forms[0].target"},
		{"operation form", Request{Title: "x", Forms: made}, "forms[0].operation"},
	}
	for _, c := range cases {
		var fe *FieldError
		if err := c.r.Validate(); !errors.As(err, &fe) || fe.Field != c.field {
			t.Errorf("%s: err %v, want field %s", c.name, err, c.field)
		}
	}
	r := Request{Title: "x", Forms: forms(maxForms)}
	if err := r.Validate(); err != nil {
		t.Errorf("%d forms: %v", maxForms, err)
	}
	// Trebi makes an operation form with an operation target.
	made[0].Target = OperationTargetPrefix + "x/y/z"
	r = Request{Title: "x", Source: SourceOperation, Forms: made}
	if err := r.Validate(); err != nil || len(r.Forms[0].Allow) != 3 {
		t.Errorf("operation source: %v %v", err, r.Forms[0].Allow)
	}
}

// TestValidateAnswers needs one valid answer for each form.
func TestValidateAnswers(t *testing.T) {
	t.Parallel()
	r := Request{Title: "x", Forms: []Form{validForm(TypeConfirm), validForm(TypeChoose)}}
	r.Forms[1].Idx = 1
	if err := r.Validate(); err != nil {
		t.Fatal(err)
	}
	approve := FormAnswerIn{Idx: 0, FormAnswer: validAnswer(DecisionApprove)}
	choose := FormAnswerIn{Idx: 1, FormAnswer: validAnswer(DecisionChoose)}
	cases := []struct {
		name string
		in   []FormAnswerIn
		want string
	}{
		{"all", []FormAnswerIn{approve, choose}, ""},
		{"missing", []FormAnswerIn{approve}, "form 1 has no answer"},
		{"twice", []FormAnswerIn{approve, approve, choose}, "form 0 is answered twice"},
		{"unknown", []FormAnswerIn{approve, choose, {Idx: 5, FormAnswer: validAnswer(DecisionApprove)}}, "form 5 does not exist"},
		{"bad", []FormAnswerIn{approve, {Idx: 1, FormAnswer: validAnswer(DecisionApprove)}}, "form 1: decision"},
	}
	for _, c := range cases {
		err := r.ValidateAnswers(c.in)
		switch {
		case c.want == "" && err != nil:
			t.Errorf("%s: %v", c.name, err)
		case c.want != "" && (err == nil || !strings.Contains(err.Error(), c.want)):
			t.Errorf("%s: err %v, want %q", c.name, err, c.want)
		}
	}
}

// TestPayloadActionsValidate covers the rules of the actions of a form and
// of the calls that they bind.
func TestPayloadActionsValidate(t *testing.T) {
	t.Parallel()
	many := make([]Action, maxActions+1)
	for i := range many {
		many[i] = Action{ID: fmt.Sprintf("a%d", i), Label: "A"}
	}
	badCall := func() FormOpts {
		f := actionChoose()
		f.Payload.Options[1].Calls["send"] = Call{Connection: "gmail-2", Operation: "reply_send", Thread: strings.Repeat("t", maxThread+1)}
		return f
	}
	cases := []struct {
		name  string
		form  FormOpts
		field string
	}{
		{"actions on confirm", FormOpts{Type: TypeConfirm, Title: "x", Payload: Payload{Actions: []Action{{ID: "ok", Label: "OK"}}}}, "actions"},
		{"too many actions", FormOpts{Type: TypeReview, Title: "x", Payload: Payload{Draft: &Draft{Text: "d"}, Actions: many}}, "actions"},
		{"bad id", actionReview(withAction(0, func(a *Action) { a.ID = "Send" })), "actions[0].id"},
		{"empty id", actionReview(withAction(0, func(a *Action) { a.ID = "" })), "actions[0].id"},
		{"long id", actionReview(withAction(0, func(a *Action) { a.ID = strings.Repeat("a", 33) })), "actions[0].id"},
		{"id used twice", actionReview(withAction(2, func(a *Action) { a.ID = "send" })), "actions[2].id"},
		{"no label", actionReview(withAction(1, func(a *Action) { a.Label = " " })), "actions[1].label"},
		{"detail too long", actionReview(withAction(1, func(a *Action) { a.Detail = strings.Repeat("é", maxDetail+1) })), "actions[1].detail"},
		{"two defaults", actionReview(withAction(0, func(a *Action) { a.Default = true }), withAction(1, func(a *Action) { a.Default = true })), "actions"},
		{"call on a choose action", actionChoose(withAction(0, func(a *Action) { a.Call = &Call{Connection: "gmail", Operation: "send"} })), "actions[0].call"},
		{"call key is not an action", actionChoose(withOption(0, func(o *Option) { o.Calls["later"] = Call{Connection: "gmail", Operation: "send"} })), "options[0].calls.later"},
		{"thread too long on a review call", actionReview(withAction(1, func(a *Action) { a.Call.Thread = strings.Repeat("t", maxThread+1) })), "actions[1].call.thread"},
		{"thread too long on an option call", badCall(), "options[1].calls.send.thread"},
		{"placeholder with no draft", actionChoose(withOption(2, func(o *Option) {
			o.Draft, o.Calls = nil, map[string]Call{"send": {Connection: "gmail-2", Operation: "send", Input: map[string]any{"html": HTMLPlaceholder}}}
		})), "options[2].calls.send"},
		{"option draft too long", actionChoose(withOption(0, func(o *Option) { o.Draft = &Draft{Text: strings.Repeat("x", maxOptionText+1)} })), "options[0].draft.text"},
		{"option draft with a bad format", actionChoose(withOption(0, func(o *Option) { o.Draft = &Draft{Format: "html", Text: "x"} })), "options[0].draft.format"},
		{"group too long", actionChoose(withOption(0, func(o *Option) { o.Group = strings.Repeat("g", maxGroup+1) })), "options[0].group"},
		{"group on a review form", FormOpts{Type: TypeReview, Title: "x", Payload: Payload{
			Draft: &Draft{Text: "d"}, Options: []Option{{ID: "a", Label: "A", Group: "First mail"}},
		}}, "options"},
		{"actions with reject only", actionReview(withAllow([]Decision{DecisionReject})), "allow"},
		{"actions with approve only on a choose form", actionChoose(withAllow([]Decision{DecisionApprove})), "allow"},
	}
	for _, c := range cases {
		f := formOf(c.form)
		var fe *FieldError
		if err := f.Validate(); !errors.As(err, &fe) || fe.Field != c.field {
			t.Errorf("%s: err %v, want field %s", c.name, err, c.field)
		}
	}

	// The limits hold, the first action is the default, and a placeholder takes the draft of the form.
	ok := actionReview(withAction(1, func(a *Action) {
		a.Detail, a.Default = strings.Repeat("é", maxDetail), false
		a.Call = &Call{Connection: "gmail", Operation: "reply_send", Thread: strings.Repeat("t", maxThread), Input: map[string]any{"html": HTMLPlaceholder}}
	}))
	f := formOf(ok)
	if err := f.Validate(); err != nil {
		t.Fatalf("a review form with actions: %v", err)
	}
	acts := f.Payload.Actions
	if !acts[0].Default || acts[1].Default || acts[2].Default || len(f.Allow) != 4 {
		t.Errorf("defaults: %+v allow %v", acts, f.Allow)
	}
	// On a choose form the options carry the drafts and the calls.
	f = formOf(actionChoose(withOption(0, func(o *Option) { o.Draft.Format = "" })))
	if err := f.Validate(); err != nil {
		t.Fatalf("a choose form with actions: %v", err)
	}
	if o := f.Payload.Options[0]; o.Draft.Format != "text" || !f.Payload.Actions[0].Default || f.Payload.Actions[1].Default {
		t.Errorf("option %+v actions %+v", o, f.Payload.Actions)
	}
	// A form with no action takes an option draft and a group, but no call.
	f = formOf(actionChoose())
	f.Payload.Actions = nil
	for i := range f.Payload.Options {
		f.Payload.Options[i].Calls = nil
	}
	if err := f.Validate(); err != nil {
		t.Fatalf("a choose form with no action: %v", err)
	}
	f.Payload.Options[0].Calls = map[string]Call{"send": {Connection: "gmail", Operation: "send"}}
	var fe *FieldError
	if err := f.Validate(); !errors.As(err, &fe) || fe.Field != "options[0].calls.send" {
		t.Errorf("a call with no action: err %v", err)
	}
}

// TestActionPaceValidate covers the pace of an action: a bad pace is a
// FieldError on the path of the pace with the reason of the outbox, and a
// good pace passes on a review form and on a choose form.
func TestActionPaceValidate(t *testing.T) {
	t.Parallel()
	window := func(change func(*outbox.WindowSpec)) *outbox.WindowSpec {
		w := &outbox.WindowSpec{Days: []string{"mon", "fri"}, From: "08:00", To: "18:00"}
		change(w)
		return w
	}
	cases := []struct {
		name, reason string
		pace         *outbox.PaceSpec
	}{
		{"an empty pace", "the pace is empty: give gap_min or window", &outbox.PaceSpec{}},
		{"a bad gap", `gap_min: "soon" is not a duration`, &outbox.PaceSpec{GapMin: "soon"}},
		{"a negative gap", `gap_min: "-30s" is not a duration`, &outbox.PaceSpec{GapMin: "-30s"}},
		{"a gap over a day", "gap_min: is more than 24h", &outbox.PaceSpec{GapMin: "25h"}},
		{"a maximum with no minimum", "gap_min: is required with gap_max", &outbox.PaceSpec{GapMax: "90s"}},
		{"a maximum below the minimum", "gap_max: is below gap_min", &outbox.PaceSpec{GapMin: "90s", GapMax: "30s"}},
		{"no day", "days: is empty", &outbox.PaceSpec{Window: window(func(w *outbox.WindowSpec) { w.Days = nil })}},
		{"an unknown day", `days: "funday" is not a day from mon to sun`, &outbox.PaceSpec{Window: window(func(w *outbox.WindowSpec) { w.Days = []string{"funday"} })}},
		{"a bad time", `from: "8" is not a time as HH:MM`, &outbox.PaceSpec{Window: window(func(w *outbox.WindowSpec) { w.From = "8" })}},
		{"an end before the start", "to: is not after from", &outbox.PaceSpec{Window: window(func(w *outbox.WindowSpec) { w.To = "08:00" })}},
		{"an unknown zone", `time_zone: "Mars/Phobos" is not a time zone`, &outbox.PaceSpec{Window: window(func(w *outbox.WindowSpec) { w.TimeZone = "Mars/Phobos" })}},
	}
	for _, c := range cases {
		for _, form := range []FormOpts{actionReview(withAction(0, func(a *Action) { a.Pace = c.pace })), actionChoose(withAction(0, func(a *Action) { a.Pace = c.pace }))} {
			r := Request{Title: "Ship", Forms: []Form{formOf(form)}}
			var fe *FieldError
			err := r.Validate()
			if !errors.As(err, &fe) || !errors.Is(err, ErrInvalid) || fe.Field != "forms[0].actions[0].pace" || fe.Reason != c.reason {
				t.Errorf("%s: err %v, want the field forms[0].actions[0].pace with %q", c.name, err, c.reason)
			}
		}
	}
	// A good pace passes on both types. A window with no zone takes the zone of the user at the start.
	week := &outbox.PaceSpec{GapMin: "30s", GapMax: "90s", Window: &outbox.WindowSpec{Days: []string{"mon", "tue", "wed", "thu", "fri"}, From: "08:00", To: "18:00"}}
	saturday := &outbox.PaceSpec{Window: &outbox.WindowSpec{Days: []string{"sat"}, From: "9:00", To: "10:00", TimeZone: "UTC"}}
	for _, form := range []FormOpts{
		actionReview(withAction(1, func(a *Action) { a.Pace = week })),
		actionChoose(withAction(0, func(a *Action) { a.Pace = saturday })),
	} {
		f := formOf(form)
		if err := f.Validate(); err != nil {
			t.Errorf("a good pace: %v", err)
		}
	}
	// The wire names are pace and batch, and both are left out when empty.
	var a Action
	if err := json.Unmarshal([]byte(`{"id":"send","label":"Send now","pace":{"gap_min":"30s","window":{"days":["mon"],"from":"08:00","to":"18:00"}}}`), &a); err != nil || a.Pace == nil ||
		a.Pace.GapMin != "30s" || a.Pace.Window == nil || a.Pace.Window.Days[0] != "mon" || a.Pace.Window.TimeZone != "" {
		t.Fatalf("the pace on the wire: %+v (err %v)", a.Pace, err)
	}
	b, _ := json.Marshal(ActionResult{Action: "send", Status: ResultQueued, Batch: "ob_batch_1"})
	if !strings.Contains(string(b), `"batch":"ob_batch_1"`) {
		t.Errorf("a result with a batch: %s", b)
	}
	b, _ = json.Marshal(ActionResult{Action: "send", Status: ResultQueued})
	if strings.Contains(string(b), `"batch"`) {
		t.Errorf("a result with no batch: %s", b)
	}
}

// TestAnswerActionValidate covers the action and the edits of an answer.
func TestAnswerActionValidate(t *testing.T) {
	t.Parallel()
	review, choose := formOf(actionReview()), formOf(actionChoose())
	plain := validForm(TypeReview)
	for _, f := range []*Form{&review, &choose, &plain} {
		if err := f.Validate(); err != nil {
			t.Fatal(err)
		}
	}
	draftOf := func(f Form, id string) string {
		o, _ := f.Payload.option(id)
		return o.Draft.Text
	}
	cases := []struct {
		name  string
		f     Form
		a     FormAnswer
		field string
	}{
		{"approve with no action", review, FormAnswer{Decision: DecisionApprove}, "action"},
		{"edit with no action", review, FormAnswer{Decision: DecisionEdit, Text: "changed"}, "action"},
		{"choose with no action", choose, FormAnswer{Decision: DecisionChoose, Choices: []string{"m1"}}, "action"},
		{"unknown action", review, FormAnswer{Decision: DecisionApprove, Action: "nope"}, "action"},
		{"reject with an action", review, FormAnswer{Decision: DecisionReject, Action: "discard"}, "action"},
		{"respond with an action", review, FormAnswer{Decision: DecisionRespond, Message: "why?", Action: "discard"}, "action"},
		{"action on a form with no actions", plain, FormAnswer{Decision: DecisionApprove, Action: "send"}, "action"},
		{"edits key not in choices", choose, FormAnswer{Decision: DecisionChoose, Action: "send", Choices: []string{"m1"}, Edits: map[string]string{"m2": "changed"}}, "edits"},
		{"edits key is not an option", choose, FormAnswer{Decision: DecisionChoose, Action: "send", Choices: []string{"m1"}, Edits: map[string]string{"m9": "changed"}}, "edits"},
		{"edits equal to the draft", choose, FormAnswer{Decision: DecisionChoose, Action: "send", Choices: []string{"m1"}, Edits: map[string]string{"m1": draftOf(choose, "m1")}}, "edits"},
		{"edits with the completion line", choose, FormAnswer{Decision: DecisionChoose, Action: "send", Choices: []string{"m1"}, Edits: map[string]string{"m1": runs.CompletionPrefix}}, "edits.m1"},
		{"edits on a review form", review, FormAnswer{Decision: DecisionEdit, Text: "changed", Action: "send", Edits: map[string]string{"a": "changed"}}, "edits"},
		{"edits on a reject", choose, FormAnswer{Decision: DecisionReject, Edits: map[string]string{"m1": "changed"}}, "edits"},
	}
	for _, c := range cases {
		var fe *FieldError
		if err := c.a.ValidateFor(c.f); !errors.As(err, &fe) || fe.Field != c.field {
			t.Errorf("%s: err %v, want field %s", c.name, err, c.field)
		}
	}
	good := []struct {
		name string
		f    Form
		a    FormAnswer
	}{
		{"edit with an action", review, FormAnswer{Decision: DecisionEdit, Text: "changed", Action: "send"}},
		{"approve an action with no call", review, FormAnswer{Decision: DecisionApprove, Action: "discard"}},
		{"reject needs no action", review, FormAnswer{Decision: DecisionReject, Note: "Not today."}},
		{"approve a form with no actions", plain, FormAnswer{Decision: DecisionApprove}},
		{"choose with edits", choose, FormAnswer{Decision: DecisionChoose, Action: "send", Choices: []string{"m1", "m2", "m3"}, Edits: map[string]string{"m2": "Hi Bruno,\n\nA short follow-up on my last mail..."}}},
		{"choose with no edit", choose, FormAnswer{Decision: DecisionChoose, Action: "hold", Choices: []string{"m1"}}},
	}
	for _, c := range good {
		if err := c.a.ValidateFor(c.f); err != nil {
			t.Errorf("%s: %v", c.name, err)
		}
	}
}

// TestPlanActions covers the plan of the calls of an answer.
func TestPlanActions(t *testing.T) {
	t.Parallel()
	review, choose := formOf(actionReview()), formOf(actionChoose())
	checked := func(f *Form) {
		for _, bc := range f.Payload.calls() {
			bc.call.ConnectionID, bc.call.ConnectionTitle, bc.call.Recipients = "con_1", "Gmail", []string{"scott@example.com"}
			f.Payload.setCall(bc, bc.call)
		}
	}
	checked(&review)
	checked(&choose)
	choose.Payload.Options[2].Calls = nil // m3 has no call for the action
	r := Request{Title: "Ship", Forms: []Form{review, choose}}
	r.Forms[1].Idx = 1
	plan := r.planActions([]FormAnswerIn{
		{FormAnswer: FormAnswer{Decision: DecisionEdit, Text: "changed", Action: "send"}},
		{Idx: 1, FormAnswer: FormAnswer{Decision: DecisionChoose, Action: "send", Choices: []string{"m3", "m1", "m2"}, Edits: map[string]string{"m2": "changed"}}},
	})
	want := map[int][]ActionResult{
		0: {{Action: "send", Connection: "con_1", ConnectionTitle: "Gmail", Operation: "reply_send", Recipients: []string{"scott@example.com"}, Status: ResultPlanned}},
		1: {
			{Option: "m1", Action: "send", Connection: "con_1", ConnectionTitle: "Gmail", Operation: "send", Recipients: []string{"scott@example.com"}, Status: ResultPlanned},
			{Option: "m2", Action: "send", Connection: "con_1", ConnectionTitle: "Gmail", Operation: "reply_send", Recipients: []string{"scott@example.com"}, Status: ResultPlanned},
		},
	}
	if !reflect.DeepEqual(plan, want) {
		t.Fatalf("plan %+v, want %+v", plan, want)
	}
	// An action with no call, a decision that picks nothing, and an action of another form plan nothing.
	for _, in := range [][]FormAnswerIn{
		{{FormAnswer: FormAnswer{Decision: DecisionApprove, Action: "discard"}}},
		{{FormAnswer: FormAnswer{Decision: DecisionReject}}},
		{{Idx: 1, FormAnswer: FormAnswer{Decision: DecisionChoose, Action: "hold", Choices: []string{"m1"}}}},
		{{Idx: 1, FormAnswer: FormAnswer{Decision: DecisionChoose, Action: "draft", Choices: []string{"m1"}}}},
	} {
		if plan := r.planActions(in); len(plan) != 0 {
			t.Errorf("answer %+v plans %+v", in, plan)
		}
	}
	// A call that no runner checked names the connection as the caller gave it.
	r.Forms[0].Payload.Actions[1].Call.ConnectionID = ""
	if plan := r.planActions([]FormAnswerIn{{FormAnswer: FormAnswer{Decision: DecisionApprove, Action: "send"}}}); plan[0][0].Connection != "gmail" {
		t.Errorf("connection of an unchecked call: %+v", plan)
	}
}

func validForm(t Type) Form {
	r := Form{Type: t, Title: "Do it"}
	switch t {
	case TypeReview:
		r.Payload.Draft = &Draft{Format: "text", Text: "draft"}
	case TypeChoose:
		r.Payload.Options = []Option{{ID: "a", Label: "A"}, {ID: "b", Label: "B"}}
	case TypeForm:
		r.Payload.Schema = json.RawMessage(`{"type":"object","properties":{"n":{"type":"integer"}},"required":["n"]}`)
	}
	return r
}

// validAnswer is one answer that passes for decision d.
func validAnswer(d Decision) FormAnswer {
	a := FormAnswer{Decision: d}
	switch d {
	case DecisionEdit:
		a.Text = "changed"
	case DecisionRespond:
		a.Message = "a question"
	case DecisionChoose:
		a.Choices = []string{"a"}
	case DecisionSubmit:
		a.Values = json.RawMessage(`{"n":2}`)
	}
	return a
}

// formOf is the form of a create call, at index 0.
func formOf(o FormOpts) Form {
	return Form{Type: o.Type, Title: o.Title, Payload: o.Payload, Allow: o.Allow}
}

// withAllow replaces the allowed decisions of a form.
func withAllow(d []Decision) func(*FormOpts) {
	return func(o *FormOpts) { o.Allow = d }
}

// withAction changes the action at index i of a form.
func withAction(i int, change func(*Action)) func(*FormOpts) {
	return func(o *FormOpts) { change(&o.Payload.Actions[i]) }
}

// withOption changes the option at index i of a form.
func withOption(i int, change func(*Option)) func(*FormOpts) {
	return func(o *FormOpts) { change(&o.Payload.Options[i]) }
}

// actionReview is a review form with three actions: a call that saves a
// draft, a call that sends, and no call.
func actionReview(change ...func(*FormOpts)) FormOpts {
	call := func(op string) *Call {
		return &Call{Connection: "gmail", Operation: op, Input: map[string]any{"id": "INBOX:4812", "html": HTMLPlaceholder}}
	}
	o := FormOpts{Type: TypeReview, Title: "Reply to Scott Lee", Payload: Payload{
		Draft: &Draft{Format: "markdown", Text: "Hi Scott,\n\nTwo things cause this error..."},
		Actions: []Action{
			{ID: "draft", Label: "Save as draft", Call: call("reply")},
			{ID: "send", Label: "Send now", Detail: "Sends at once from your Gmail", Call: call("reply_send")},
			{ID: "discard", Label: "Discard"},
		},
	}}
	for _, c := range change {
		c(&o)
	}
	return o
}

// actionChoose is a multi choose form with three mails. The action send has
// a call for the first two mails.
func actionChoose(change ...func(*FormOpts)) FormOpts {
	mail := func(id, op, group, text string) Option {
		o := Option{ID: id, Label: id, Group: group, Draft: &Draft{Format: "markdown", Text: text}}
		if op != "" {
			o.Calls = map[string]Call{"send": {Connection: "gmail-2", Operation: op,
				Input: map[string]any{"to": []string{id + "@example.com"}, "html": HTMLPlaceholder}}}
		}
		return o
	}
	o := FormOpts{Type: TypeChoose, Title: "Pick the mails to send", Payload: Payload{
		Multi:   true,
		Actions: []Action{{ID: "send", Label: "Send now"}, {ID: "hold", Label: "Keep for later"}},
		Options: []Option{
			mail("m1", "send", "First mail", "Hi Ana,\n\nI saw your talk..."),
			mail("m2", "reply_send", "Follow-up", "Hi Bruno,\n\nA short follow-up..."),
			mail("m3", "", "First mail", "Hi Carla,\n\nWelcome aboard..."),
		},
	}}
	for _, c := range change {
		c(&o)
	}
	return o
}
