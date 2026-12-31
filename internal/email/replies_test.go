package email

import (
	"encoding/json"
	"errors"
	"fmt"
	"strings"
	"testing"
	"time"

	"github.com/trebi-ai/trebi/internal/connectors"
	"github.com/trebi-ai/trebi/internal/requests"
)

// outEnvelope inserts one outbound envelope row with the facts Decorate reads.
func outEnvelope(t *testing.T, s *Service, id, conversation, runID string, coveredTurn *int, messageID, disposition string) {
	t.Helper()
	var covered any
	if coveredTurn != nil {
		covered = *coveredTurn
	}
	if _, err := s.st.DB().ExecContext(t.Context(), `
INSERT INTO email_messages
  (id, direction, workspace_id, message_id, thread_root, recipients, disposition,
   conversation_id, run_id, covered_turn, created_at)
VALUES (?,?,?,?,?,?,?,?,?,?,?)`,
		id, "out", "ws_1", messageID, messageID, "ops@example.com", disposition,
		conversation, runID, covered, time.Now().UTC().Format(time.RFC3339)); err != nil {
		t.Fatal(err)
	}
}

func TestFormAnswer(t *testing.T) {
	t.Parallel()
	review := requests.Form{Type: requests.TypeReview, Allow: []requests.Decision{requests.DecisionApprove, requests.DecisionEdit, requests.DecisionReject, requests.DecisionRespond}}
	choose := requests.Form{Type: requests.TypeChoose, Payload: requests.Payload{Options: []requests.Option{{ID: "a", Label: "Plan A"}, {ID: "b", Label: "Plan B"}}}}
	form := func(schema string) requests.Form {
		return requests.Form{Type: requests.TypeForm, Payload: requests.Payload{Schema: json.RawMessage(schema)}}
	}
	cases := []struct {
		name     string
		r        requests.Form
		text     string
		decision requests.Decision
		extra    string
	}{
		{"approve", review, "Approve.\n\n> quoted", requests.DecisionApprove, ""},
		{"yes", review, "yes", requests.DecisionApprove, ""},
		{"reject", review, "Reject", requests.DecisionReject, ""},
		{"no", review, "no thanks", requests.DecisionReject, ""},
		{"other text", review, "Make it shorter.\n> Draft", requests.DecisionRespond, "Make it shorter."},
		{"both words", review, "yes or no", requests.DecisionRespond, "yes or no"},
		{"option label", choose, "plan b\nthanks", requests.DecisionChoose, "b"},
		{"option id", choose, "a", requests.DecisionChoose, "a"},
		{"option number", choose, "2", requests.DecisionChoose, "b"},
		{"option number dot", choose, "1.\nthanks", requests.DecisionChoose, "a"},
		{"no such number", choose, "3", requests.DecisionRespond, "3"},
		{"choose approve", choose, "approve", requests.DecisionRespond, "approve"},
		{"form no required", form(`{"type":"object","properties":{"n":{"type":"string"}}}`), "yes", requests.DecisionSubmit, ""},
		{"form required", form(`{"type":"object","properties":{"n":{"type":"string"}},"required":["n"]}`), "yes", requests.DecisionRespond, "yes"},
	}
	for _, c := range cases {
		a := formAnswer(c.r, c.text)
		if a.Decision != c.decision {
			t.Errorf("%s: decision %s, want %s", c.name, a.Decision, c.decision)
			continue
		}
		switch c.decision {
		case requests.DecisionRespond:
			if a.Message != c.extra {
				t.Errorf("%s: message %q", c.name, a.Message)
			}
		case requests.DecisionChoose:
			if len(a.Choices) != 1 || a.Choices[0] != c.extra {
				t.Errorf("%s: choices %v", c.name, a.Choices)
			}
		}
	}
}

func TestRequestReplyAnswers(t *testing.T) {
	t.Parallel()
	s := testService(openEmailStore(t))
	confirm := requests.Form{Type: requests.TypeConfirm, Allow: []requests.Decision{requests.DecisionApprove, requests.DecisionReject, requests.DecisionRespond}}
	acts := &fakeActions{env: testRouteEnv(), request: requests.Request{Forms: []requests.Form{confirm}}}
	g := NewIngress(s, connectors.New(s.st, nil, nil), acts, time.Minute, false)
	msg := IngressMessage{ID: "m1", From: "ops@example.com", Text: "approve"}
	g.applyItemReply(t.Context(), msg, RouteDecision{}, &replyTarget{inboxID: "in1", alertKind: "request", requestID: "R1", isItem: true})
	if len(acts.answers) != 1 || len(acts.answers[0].Forms) != 1 || acts.answers[0].Forms[0].Decision != requests.DecisionApprove || acts.answers[0].By != "email:ops@example.com" {
		t.Fatalf("answers %+v", acts.answers)
	}
	if len(acts.asks) != 0 || len(acts.messages) != 0 {
		t.Fatalf("asks %v messages %v", acts.asks, acts.messages)
	}
}

// TestRequestReplyAfterReminder answers a request by mail after the
// reminder closed its first item.
func TestRequestReplyAfterReminder(t *testing.T) {
	t.Parallel()
	s := testService(openEmailStore(t))
	now := time.Now().UTC().Format(time.RFC3339)
	for _, q := range []string{
		`INSERT INTO inbox_items (id, kind, title, alert_kind, request_id, email_message_id, done_at, done_by, revision, created_at, updated_at)
			VALUES ('in-req','request','Ask','request','R1','<first@x>',?1,'system',1,?1,?1)`,
		`INSERT INTO inbox_items (id, kind, title, alert_kind, request_id, email_message_id, revision, created_at, updated_at)
			VALUES ('in-rem','request','Ask','request_reminder','R1','<reminder@x>',1,?1,?1)`,
	} {
		if _, err := s.st.DB().ExecContext(t.Context(), q, now); err != nil {
			t.Fatal(err)
		}
	}
	// A mail that is no longer the newest of its item resolves by its envelope.
	outEnvelope(t, s, "em1", "", "", nil, "<older@x>", "sent")
	if _, err := s.st.DB().ExecContext(t.Context(), `UPDATE email_messages SET inbox_id='in-req' WHERE id='em1'`); err != nil {
		t.Fatal(err)
	}
	confirm := requests.Form{Type: requests.TypeConfirm, Allow: []requests.Decision{requests.DecisionApprove, requests.DecisionReject}}
	acts := &fakeActions{env: testRouteEnv(), request: requests.Request{Forms: []requests.Form{confirm}}}
	g := NewIngress(s, connectors.New(s.st, nil, nil), acts, time.Minute, false)
	reply := func(to string) {
		t.Helper()
		msg := IngressMessage{ID: "re-" + to, From: "ops@example.com", Text: "approve", InReplyTo: to}
		if !g.dispatchReply(t.Context(), msg, RouteDecision{Trusted: true}) {
			t.Fatalf("%s: not a reply", to)
		}
	}
	for i, to := range []string{"<first@x>", "<older@x>", "<reminder@x>"} {
		reply(to)
		if len(acts.answers) != i+1 || acts.answers[i].Forms[0].Decision != requests.DecisionApprove || len(acts.asks) != 0 {
			t.Fatalf("%s: answers %+v asks %v", to, acts.answers, acts.asks)
		}
	}
	acts.answerErr = requests.ErrClosed
	reply("<first@x>")
	if len(acts.asks) != 1 || acts.asks[0] != "This request is already closed. Nothing changed." || len(acts.messages) != 0 {
		t.Fatalf("after the answer: asks %v messages %v", acts.asks, acts.messages)
	}
}

// TestRequestReplyManyForms refuses a mail answer to a request with more
// than one form.
func TestRequestReplyManyForms(t *testing.T) {
	t.Parallel()
	s := testService(openEmailStore(t))
	confirm := requests.Form{Type: requests.TypeConfirm, Allow: []requests.Decision{requests.DecisionApprove, requests.DecisionReject}}
	acts := &fakeActions{env: testRouteEnv(), request: requests.Request{Forms: []requests.Form{confirm, confirm}}}
	g := NewIngress(s, connectors.New(s.st, nil, nil), acts, time.Minute, false)
	msg := IngressMessage{ID: "m1", From: "ops@example.com", Text: "approve"}
	g.applyItemReply(t.Context(), msg, RouteDecision{}, &replyTarget{inboxID: "in1", alertKind: "request", requestID: "R1", isItem: true})
	if len(acts.answers) != 0 {
		t.Fatalf("answers %+v", acts.answers)
	}
	if len(acts.asks) != 1 || !strings.Contains(acts.asks[0], "This request has 2 forms. Open the link to answer.") {
		t.Fatalf("asks %v", acts.asks)
	}
}

// TestEmailReplyRefusesSendApproval proves that a mail reply cannot
// approve a send to people: it answers nothing, and Trebi answers with the
// link of the request. A form that sends to nobody takes the answer.
func TestEmailReplyRefusesSendApproval(t *testing.T) {
	t.Parallel()
	s := testService(openEmailStore(t))
	s.SetPublicURL("http://mbp:7433")
	send := requests.Form{Type: requests.TypeConfirm, Allow: []requests.Decision{requests.DecisionApprove, requests.DecisionReject},
		Payload: requests.Payload{Operation: &requests.Call{Connection: "gmail", Operation: "reply_send", Sends: true, RecipientKind: "address"}}}
	target := &replyTarget{inboxID: "in1", alertKind: "request", requestID: "R1", runID: "run-1", isItem: true}
	for i, text := range []string{"approve", "reject", "Later."} {
		acts := &fakeActions{env: testRouteEnv(), request: requests.Request{ID: "R1", RunID: "run-1", Source: requests.SourceOperation, Forms: []requests.Form{send}}}
		g := NewIngress(s, connectors.New(s.st, nil, nil), acts, time.Minute, false)
		msg := IngressMessage{ID: fmt.Sprintf("m%d", i), From: "ops@example.com", Text: text}
		g.applyItemReply(t.Context(), msg, RouteDecision{}, target)
		if len(acts.answers) != 0 || len(acts.messages) != 0 {
			t.Fatalf("%q: answers %+v messages %v", text, acts.answers, acts.messages)
		}
		if len(acts.asks) != 1 || acts.asks[0] != "Open this link to approve the mail in Trebi: http://mbp:7433/run/run-1?tab=session&request=R1" {
			t.Fatalf("%q: asks %v", text, acts.asks)
		}
	}
	// With no address of this machine, the notice names no link.
	acts := &fakeActions{env: testRouteEnv(), request: requests.Request{ID: "R1", RunID: "run-1", Source: requests.SourceOperation, Forms: []requests.Form{send}}}
	s.SetPublicURL("")
	NewIngress(s, connectors.New(s.st, nil, nil), acts, time.Minute, false).
		applyItemReply(t.Context(), IngressMessage{ID: "m3", From: "ops@example.com", Text: "approve"}, RouteDecision{}, target)
	if len(acts.answers) != 0 || len(acts.asks) != 1 || strings.Contains(acts.asks[0], "http") ||
		acts.asks[0] != "Open the request in Trebi to approve the mail. A mail reply cannot approve it." {
		t.Fatalf("no link: answers %+v asks %v", acts.answers, acts.asks)
	}
	// A call that sends to nobody takes the answer by mail.
	other := send
	other.Payload.Operation = &requests.Call{Connection: "crm", Operation: "update"}
	acts = &fakeActions{env: testRouteEnv(), request: requests.Request{ID: "R2", RunID: "run-2", Source: requests.SourceOperation, Forms: []requests.Form{other}}}
	s.SetPublicURL("http://mbp:7433")
	NewIngress(s, connectors.New(s.st, nil, nil), acts, time.Minute, false).
		applyItemReply(t.Context(), IngressMessage{ID: "m2", From: "ops@example.com", Text: "approve"}, RouteDecision{}, target)
	if len(acts.answers) != 1 || acts.answers[0].Forms[0].Decision != requests.DecisionApprove || len(acts.asks) != 0 {
		t.Fatalf("no send: answers %+v asks %v", acts.answers, acts.asks)
	}
}

// TestEmailReplyRefusesActionForm proves that a mail reply cannot answer a
// form with actions: it answers nothing, and Trebi answers with the link
// of the request, so the person picks the action in Trebi.
func TestEmailReplyRefusesActionForm(t *testing.T) {
	t.Parallel()
	s := testService(openEmailStore(t))
	s.SetPublicURL("http://mbp:7433")
	review := requests.Form{Type: requests.TypeReview, Allow: []requests.Decision{requests.DecisionApprove, requests.DecisionEdit, requests.DecisionReject, requests.DecisionRespond},
		Payload: requests.Payload{Draft: &requests.Draft{Text: "Hi Scott,"}, Actions: []requests.Action{{ID: "send", Label: "Send now"}}}}
	target := &replyTarget{inboxID: "in1", alertKind: "request", requestID: "R1", runID: "run-1", isItem: true}
	reply := func(text string) *fakeActions {
		acts := &fakeActions{env: testRouteEnv(), request: requests.Request{ID: "R1", RunID: "run-1", Forms: []requests.Form{review}}}
		NewIngress(s, connectors.New(s.st, nil, nil), acts, time.Minute, false).
			applyItemReply(t.Context(), IngressMessage{ID: "m-" + text, From: "ops@example.com", Text: text}, RouteDecision{}, target)
		return acts
	}
	for _, text := range []string{"approve", "send", "Later."} {
		acts := reply(text)
		if len(acts.answers) != 0 || len(acts.messages) != 0 {
			t.Fatalf("%q: answers %+v messages %v", text, acts.answers, acts.messages)
		}
		if len(acts.asks) != 1 || acts.asks[0] != "Open this link to pick what Trebi does with this mail: http://mbp:7433/run/run-1?tab=session&request=R1" {
			t.Fatalf("%q: asks %v", text, acts.asks)
		}
	}
	// With no address of this machine, the notice names no link.
	s.SetPublicURL("")
	if acts := reply("approve"); len(acts.answers) != 0 || len(acts.asks) != 1 ||
		acts.asks[0] != "Open the request in Trebi to pick what Trebi does with this mail. A mail reply cannot pick the action." {
		t.Fatalf("no link: answers %+v asks %v", acts.answers, acts.asks)
	}
}

// TestEmailReplyRefusesItems proves that a mail reply decides nothing on a
// form of items: Trebi answers with the link of the request.
func TestEmailReplyRefusesItems(t *testing.T) {
	t.Parallel()
	s := testService(openEmailStore(t))
	s.SetPublicURL("http://mbp:7433")
	items := requests.Form{Type: requests.TypeItems, Allow: []requests.Decision{requests.DecisionSubmit, requests.DecisionReject},
		Payload: requests.Payload{Items: []requests.Item{{ID: "0", Label: "Acme"}, {ID: "1", Label: "Bolt"}}}}
	target := &replyTarget{inboxID: "in1", alertKind: "request", requestID: "R1", runID: "run-1", isItem: true}
	for _, text := range []string{"approve", "reject", "Later."} {
		acts := &fakeActions{env: testRouteEnv(), request: requests.Request{ID: "R1", RunID: "run-1", Source: requests.SourceStep, Forms: []requests.Form{items}}}
		NewIngress(s, connectors.New(s.st, nil, nil), acts, time.Minute, false).
			applyItemReply(t.Context(), IngressMessage{ID: "m-" + text, From: "ops@example.com", Text: text}, RouteDecision{}, target)
		if len(acts.answers) != 0 || len(acts.messages) != 0 {
			t.Fatalf("%q: answers %+v messages %v", text, acts.answers, acts.messages)
		}
		if len(acts.asks) != 1 || acts.asks[0] != "Open this link to answer the request in Trebi: http://mbp:7433/run/run-1?tab=session&request=R1" {
			t.Fatalf("%q: asks %v", text, acts.asks)
		}
	}
}

// TestConversationReplyGoesToOperator sends a reply on an agent thread to
// that agent; a refused reply raises an inbox item.
func TestConversationReplyGoesToOperator(t *testing.T) {
	t.Parallel()
	s := testService(openEmailStore(t))
	acts := &fakeActions{env: testRouteEnv()}
	g := NewIngress(s, connectors.New(s.st, nil, nil), acts, time.Minute, false)
	msg := IngressMessage{ID: "m1", From: "ops@example.com", Text: "Make it shorter."}
	g.applyReply(t.Context(), msg, RouteDecision{}, &replyTarget{conversationID: "c1", operator: "ellis"})
	if len(acts.askOperators) != 1 || acts.askOperators[0] != "ellis" {
		t.Fatalf("ask operators %q", acts.askOperators)
	}

	acts = &fakeActions{env: testRouteEnv(), askErr: errors.New("refused")}
	g = NewIngress(s, connectors.New(s.st, nil, nil), acts, time.Minute, false)
	g.applyReply(t.Context(), msg, RouteDecision{}, &replyTarget{conversationID: "c1", operator: "ellis"})
	if len(acts.inbox) != 1 || acts.inbox[0] != ReasonUndelivered {
		t.Fatalf("inbox %q", acts.inbox)
	}
}
