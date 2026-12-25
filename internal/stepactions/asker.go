package stepactions

import (
	"context"
	"errors"

	"github.com/trebi-ai/trebi/internal/connectors"
	"github.com/trebi-ai/trebi/internal/job"
	"github.com/trebi-ai/trebi/internal/requests"
)

// asker turns a call in state ask into a confirm request of the run.
type asker struct{ reqs func() *requests.Service }

// approvalError refuses a call of a command step that needs an approval.
type approvalError struct{}

// NewAsker makes the asker of the operations over the requests service. It
// reads the service on each use, because a daemon binds it late.
func NewAsker(reqs func() *requests.Service) connectors.Asker { return asker{reqs} }

func (approvalError) Error() string {
	return "This action needs an approval. A command step cannot wait for one."
}

func (approvalError) Unwrap() error { return requests.ErrStepRun }

func (a asker) UseApproval(ctx context.Context, runID, target string) (bool, error) {
	return a.reqs().UseApproval(ctx, runID, target)
}

// Ask opens one approval form for the call. The form and the request have
// the same title, and the form carries the call for the screen. The request
// of a step has the id that the step gives, and expires as an ask step does.
func (a asker) Ask(ctx context.Context, q connectors.ApprovalAsk) (string, error) {
	c := q.Call
	opts := requests.CreateOpts{
		Source: requests.SourceOperation, Title: q.Title, Summary: q.Summary,
		Forms: []requests.FormOpts{{Type: requests.TypeConfirm, Title: q.Title, Summary: q.Summary, Target: q.Target,
			Payload: requests.Payload{Operation: &requests.Call{
				Connection: c.Connection, Operation: c.Operation, Input: c.Input,
				ConnectionID: c.ConnectionID, ConnectionTitle: c.ConnectionTitle, OperationLabel: c.OperationLabel,
				Recipients: c.Recipients, Subject: c.Subject, Text: c.Text, TextFormat: c.TextFormat,
				Sends: c.Sends, RecipientKind: c.RecipientKind, From: c.From,
			}},
			Allow: []requests.Decision{requests.DecisionApprove, requests.DecisionReject}}},
	}
	if q.StepRequestID != "" {
		opts.ExpiresIn = job.DefaultAskTimeout
		r, err := a.reqs().CreateStep(ctx, q.RunID, q.StepRequestID, opts)
		return r.ID, err
	}
	r, err := a.reqs().CreateSystem(ctx, q.RunID, opts)
	if errors.Is(err, requests.ErrStepRun) {
		return "", approvalError{}
	}
	return r.ID, err
}
