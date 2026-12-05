package connectors

import (
	"cmp"
	"context"
	"fmt"
	"strings"

	"github.com/trebi-ai/trebi/internal/connectors/manifest"
	"github.com/trebi-ai/trebi/internal/contacts"
	"github.com/trebi-ai/trebi/internal/outbox"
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

// HeldSend is a send that waits for a person to decide. Scopes are the
// "Send and allow" levels that the send offers, and Default is the level
// that the inbox button picks first.
type HeldSend struct {
	OutboxID, WorkspaceID, RunID, JobName string
	Scopes                                []contacts.Scope
	Default                               contacts.Scope
	Names                                 HeldNames
}

// HeldNames are the names that the texts of a held send use. Contact is the
// person or room, Parent is the group of the room, and Connection is the
// title of the connection. DM and Email say what the contact is.
type HeldNames struct {
	Contact, Parent, Connection, RoomWord, ParentWord string
	DM, Email                                         bool
}

// ChannelInfo is what the texts of a held send need to know about a
// connection.
type ChannelInfo struct {
	Title string
	Bot   bool
	Words manifest.Words
}

// NewHeldSend builds the facts of one held row. The channel, operation, and
// email holds all use it. jobName is the index name of the sender.
func NewHeldSend(row outbox.Row, jobName string, outside []contacts.Target, info ChannelInfo) HeldSend {
	levels := contacts.Levels(outside)
	h := HeldSend{
		OutboxID: row.ID, WorkspaceID: row.WorkspaceID, RunID: row.RunID, JobName: jobName,
		Default: contacts.DefaultScope(levels),
		Names: HeldNames{
			Connection: info.Title, RoomWord: info.Words.RoomWord(), ParentWord: info.Words.ParentWord(),
			DM: len(outside) > 0, Email: len(outside) > 0,
		},
	}
	for _, l := range levels {
		h.Scopes = append(h.Scopes, l.Scope)
		if l.Scope == contacts.ScopeParent && len(l.Entries) == 1 {
			h.Names.Parent = l.Entries[0].Value
		}
	}
	var place outbox.Place
	if row.Place != nil {
		place = *row.Place
	}
	for i, t := range outside {
		name := cmp.Or(t.Name, t.To)
		if i == 0 && len(outside) == 1 {
			name = cmp.Or(place.RoomName, name)
		}
		switch {
		case i == 0:
			h.Names.Contact = name
		case i == 1:
			h.Names.Contact += fmt.Sprintf(" and %d more", len(outside)-1)
		}
		h.Names.DM = h.Names.DM && t.RoomKind == contacts.RoomDM && !t.Addr
		h.Names.Email = h.Names.Email && (t.Via == contacts.ViaEmail || t.Addr)
	}
	if h.Names.Parent != "" && place.ParentName != "" {
		h.Names.Parent = place.ParentName
	}
	return h
}

// SendGate is the contact gate of a send that goes through a connection.
// The channels package and the operations runner share it.
type SendGate interface {
	// CheckSend decides one send to targets in the workspace.
	CheckSend(ctx context.Context, workspaceID string, who workspaces.Sender, targets []contacts.Target) (contacts.Policy, contacts.Verdict, error)
	// RaiseHeld opens the approval item of a held row and returns its id.
	RaiseHeld(ctx context.Context, h HeldSend) (string, error)
}

// ThreadHeldText is the refusal of a thread create that the gate holds.
const ThreadHeldText = "this room is outside the contacts, so Trebi cannot make a thread now. Send with trebi channel send --via <slug> --to <room> --thread <id> instead. To send into a thread that exists, use the thread id as <id>. To make a new thread, use the id of a message in the room itself as <id>, not the id of a message in a thread. Trebi holds the send for a person. When the person allows it, the connection sends the message. For a new thread, the connection makes the thread first."

// RecipientError is a send that the contacts of the sender refuse.
type RecipientError struct {
	WorkspaceID string
	Caller      Caller
	Policy      contacts.Policy
	Outside     []contacts.Target // never empty
	// Held and Thread mark a thread create that the gate holds: the agent
	// sends with --thread instead, and Trebi raises no refused item.
	Held, Thread bool
}

func (e *RecipientError) Error() string {
	if e.Held && e.Thread {
		return ThreadHeldText
	}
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
