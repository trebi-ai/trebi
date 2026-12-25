package alerts

import (
	"cmp"
	"context"

	"github.com/trebi-ai/trebi/internal/contacts"
	"github.com/trebi-ai/trebi/internal/workspaces"
)

// RecipientRefused is a send that the contacts of the sender refuse. RunID is
// the run of the sender, or empty for a person. Channel is true for a message
// or an operation of a connection, not email. HeldThread is a thread create
// that the gate holds: the agent sends with --thread instead.
type RecipientRefused struct {
	WorkspaceID, RunID  string
	Sender              workspaces.Sender
	Outside             []contacts.Target // never empty
	Channel, HeldThread bool
}

// JobName is the index name of the job or agent that sends.
func (r RecipientRefused) JobName() string { return cmp.Or(r.Sender.Job, r.Sender.Agent) }

// RaiseRecipientRefused opens one inbox item per workspace, sender, and
// target when a run is refused a recipient (TREBI-513). A refusal on each
// run updates the same item. A CLI or person send gets the error only, so
// a person is not paged for a typo in the shell.
func (s *Service) RaiseRecipientRefused(ctx context.Context, r RecipientRefused) {
	if r.RunID == "" || r.HeldThread || (r.Sender.Kind != workspaces.SenderJob && r.Sender.Kind != workspaces.SenderAgent) {
		return
	}
	who := s.OwnerTitle(ctx, r.WorkspaceID, r.JobName())
	// The inbox is a simple surface, so the hint asks the assistant to make
	// the change and names no file or command.
	kind, what, hint := "email", "mail", " send mail to this address."
	if r.Channel {
		kind, what, hint = "send", "a message", " send messages to this recipient."
	}
	for _, t := range r.Outside {
		label := t.Entry().String()
		if _, err := s.Raise(ctx, RaiseOpts{
			Kind:        KindRecipientRefused,
			Subject:     kind + "/refused/" + r.WorkspaceID + "/" + r.JobName() + "/" + label,
			Title:       who + " cannot send " + what + " to " + cmp.Or(t.Name, label),
			Hint:        "Ask the assistant to let " + who + hint,
			RunID:       r.RunID,
			WorkspaceID: r.WorkspaceID,
			JobName:     r.JobName(),
			TrayOnly:    true,
			For:         For{Agent: r.JobName()},
		}); err != nil {
			s.log.WarnContext(ctx, "alerts.recipient_refused", "job", r.JobName(), "err", err.Error())
		}
	}
}
