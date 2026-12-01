package alerts

import (
	"context"

	"github.com/trebi-ai/trebi/internal/connectors"
	"github.com/trebi-ai/trebi/internal/contacts"
	"github.com/trebi-ai/trebi/internal/workspaces"
)

// SendGate is the contact gate of sends through a connection. It reads the
// services on each call, so a rebind of the services reaches it.
type SendGate struct {
	ws func() *workspaces.Service
	al func() *Service
}

// NewSendGate builds the gate over the workspace and alerts services.
func NewSendGate(ws func() *workspaces.Service, al func() *Service) *SendGate {
	return &SendGate{ws: ws, al: al}
}

// CheckSend decides one send to targets in the workspace.
func (g *SendGate) CheckSend(ctx context.Context, workspaceID string, who workspaces.Sender, targets []contacts.Target) (contacts.Policy, contacts.Verdict, error) {
	svc := g.ws()
	ws, err := svc.Get(ctx, workspaceID)
	if err != nil {
		return contacts.Policy{}, contacts.Verdict{}, err
	}
	return svc.CheckSend(ctx, ws, who, targets)
}

// RaiseHeld opens the approval item of a held send and returns its id.
func (g *SendGate) RaiseHeld(ctx context.Context, h connectors.HeldSend) (string, error) {
	al := g.al()
	if al == nil {
		return "", nil
	}
	return al.RaiseSendHeld(ctx, HeldSend{OutboxID: h.OutboxID, WorkspaceID: h.WorkspaceID, RunID: h.RunID, JobName: h.JobName})
}
