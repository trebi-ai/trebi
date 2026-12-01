package connectors

import (
	"context"
	"strings"

	"github.com/trebi-ai/trebi/internal/contacts"
	"github.com/trebi-ai/trebi/internal/workspaces"
)

// Caller names who sends. A nil *Caller is a person: no gate checks it.
type Caller struct {
	Sender workspaces.Sender
	RunID  string
}

// JobName is the index name of the job or agent that sends.
func (c Caller) JobName() string {
	if c.Sender.Job != "" {
		return c.Sender.Job
	}
	return c.Sender.Agent
}

// HeldSend is a send that waits for a person to decide.
type HeldSend struct {
	OutboxID, WorkspaceID, RunID, JobName string
}

// SendGate is the contact gate of a send that goes through a connection.
// The channels package and the operations runner share it.
type SendGate interface {
	// CheckSend decides one send to targets in the workspace.
	CheckSend(ctx context.Context, workspaceID string, who workspaces.Sender, targets []contacts.Target) (contacts.Policy, contacts.Verdict, error)
	// RaiseHeld opens the approval item of a held row and returns its id.
	RaiseHeld(ctx context.Context, h HeldSend) (string, error)
}

// RecipientError is a send that the contacts of the sender refuse.
type RecipientError struct {
	WorkspaceID string
	Caller      Caller
	Policy      contacts.Policy
	Outside     []contacts.Target // never empty
}

func (e *RecipientError) Error() string {
	labels := make([]string, len(e.Outside))
	for i, t := range e.Outside {
		labels[i] = t.Entry().String()
	}
	return "recipient " + strings.Join(labels, ", ") + " is not allowed"
}

// HeldError is a send that waits for a person. The send has not run.
type HeldError struct{ OutboxID, InboxID string }

func (e *HeldError) Error() string {
	return "a person must approve this send; Trebi holds it as " + e.OutboxID
}

// CheckedError is a raw tool call on a connection that sends through Trebi
// in this run.
type CheckedError struct{ Slug string }

func (e *CheckedError) Error() string {
	return e.Slug + " sends through Trebi in this run; use trebi channel send --via " + e.Slug
}

func (e *CheckedError) Unwrap() error { return ErrConnectorNotKit }
