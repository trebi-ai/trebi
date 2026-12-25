package api

import (
	"context"
	"net/http"
	"strings"

	"github.com/trebi-ai/trebi/internal/connectors"
	"github.com/trebi-ai/trebi/internal/contacts"
	"github.com/trebi-ai/trebi/internal/job"
	"github.com/trebi-ai/trebi/internal/outbox"
	"github.com/trebi-ai/trebi/internal/tools"
	"github.com/trebi-ai/trebi/internal/workspaces"
)

// senderOf maps the caller of a send to the sender of the gate. Every actor
// that is not a run or the assistant is a person.
func senderOf(actor tools.Actor) workspaces.Sender {
	switch actor.Kind {
	case "agent":
		return workspaces.Sender{Kind: workspaces.SenderAgent, Agent: actor.Job}
	case "job":
		return workspaces.Sender{Kind: workspaces.SenderJob, Agent: job.OwnerOf(actor.Job), Job: actor.Job}
	case "assistant":
		return workspaces.Sender{Kind: workspaces.SenderAssistant}
	}
	return workspaces.Sender{Kind: workspaces.SenderPerson}
}

// holdReason is the outbox hold reason of a verdict, or "" for a send.
func holdReason(v contacts.Verdict) string {
	if v.Decision == contacts.DecisionHold {
		return outbox.HoldNotInContacts
	}
	return ""
}

// gateSend runs the send gate for the addresses of one email. A refusal
// writes the answer and returns false. A hold returns true: the caller
// enqueues the row with the hold reason and calls holdSend.
func (s *Server) gateSend(ctx context.Context, w http.ResponseWriter, ws *workspaces.Workspace, actor tools.Actor, to []string) (contacts.Policy, contacts.Verdict, bool) {
	targets := make([]contacts.Target, len(to))
	for i, addr := range to {
		targets[i] = contacts.Email(addr)
	}
	policy, verdict, err := s.ws.CheckSend(ctx, ws, senderOf(actor), targets)
	if err != nil {
		writeErr(w, http.StatusInternalServerError, "internal", err.Error())
		return policy, verdict, false
	}
	if verdict.Decision == contacts.DecisionRefuse {
		f := s.newRecipientRefusal(ws, senderOf(actor), actor.RunID, policy, verdict.Outside)
		s.alerts.RaiseRecipientRefused(ctx, f.RecipientRefused)
		f.write(w)
		return policy, verdict, false
	}
	return policy, verdict, true
}

// holdSend raises the inbox item of a held row and answers 202. The run does
// not wait for the decision.
func (s *Server) holdSend(ctx context.Context, w http.ResponseWriter, ws *workspaces.Workspace, actor tools.Actor, outboxID string, v contacts.Verdict) {
	var inboxID string
	if s.alerts != nil {
		row, err := s.outbox.Get(ctx, outboxID)
		if err == nil {
			var id string
			id, err = s.alerts.RaiseSendHeld(ctx, connectors.NewHeldSend(row, actor.Job, v.Outside, connectors.ChannelInfo{}))
			inboxID = id
		}
		if err != nil {
			s.log.Warn("alerts.send_held", "outbox_id", outboxID, "err", err.Error())
		}
	}
	writeHeld(w, outboxID, inboxID, v)
}

// writeHeld is the 202 body of a held send. Agents read the message.
func writeHeld(w http.ResponseWriter, outboxID, inboxID string, v contacts.Verdict) {
	outside := make([]string, len(v.Outside))
	for i, t := range v.Outside {
		outside[i] = targetLabel(t)
	}
	writeJSON(w, http.StatusAccepted, heldBody(outboxID, inboxID, outside))
}

// heldBody is the answer of a held send. A list of recipients names them in
// the message.
func heldBody(outboxID, inboxID string, outside []string) map[string]any {
	if outside == nil {
		outside = []string{}
	}
	who := "a recipient"
	if len(outside) > 0 {
		who = strings.Join(outside, ", ")
	}
	return map[string]any{
		"sent": false, "held": true, "outbox_id": outboxID, "inbox_id": inboxID, "status": outbox.StatusPending,
		"hold_reason": outbox.HoldNotInContacts, "outside": outside,
		"message": "A person must approve this message because " + who +
			" is not in your contacts. Trebi holds it in the inbox. Do not send it again. Continue with your task.",
	}
}
