package requests

import (
	"context"
	"errors"
	"strings"

	"github.com/trebi-ai/trebi/internal/secrets"
	"github.com/trebi-ai/trebi/internal/secretsvc"
	"github.com/trebi-ai/trebi/internal/tools"
)

// SecretBridge joins the requests service and the secret service. It is the
// Inbox that secretsvc sees, and the decider of the secret source.
type SecretBridge struct {
	reqs *Service
	sec  *secretsvc.Service
}

var (
	_ secretsvc.Requests = (*SecretBridge)(nil)
	_ Decider            = (*SecretBridge)(nil)
)

// NewSecretBridge builds the bridge. It does not wire it.
func NewSecretBridge(r *Service, sec *secretsvc.Service) *SecretBridge {
	return &SecretBridge{reqs: r, sec: sec}
}

// Wire connects both sides.
func (b *SecretBridge) Wire() {
	b.sec.SetRequests(b)
	b.reqs.WithDecider(SourceSecret, b)
}

// CreateSecret opens a secret request or a secret approval.
func (b *SecretBridge) CreateSecret(ctx context.Context, by secretsvc.Actor, o secretsvc.RequestOpts) (string, error) {
	ask := o.Ask
	name := ask.Names[0]
	f := FormOpts{Title: o.Title, Payload: Payload{Secret: &ask}}
	if o.Type == secretsvc.RequestTypeSecret {
		f.Type, f.Target, f.Summary = TypeSecret, "secret:"+name, ask.Reason
	} else {
		f.Type, f.Target = TypeConfirm, "secret:"+cmpSource(ask.Source)+"/"+name
		f.Allow = []Decision{DecisionApprove, DecisionReject}
		if ask.IsExec() {
			f.Target, f.Summary = "secret:exec/"+strings.Join(ask.Names, ","), ask.Reason
			f.Allow = []Decision{DecisionAllowOnce, DecisionAllowRun, DecisionReject}
		}
	}
	r, err := b.reqs.CreateSecret(ctx, tools.Actor{Kind: by.Kind, RunID: by.RunID, Name: by.Name}, CreateOpts{
		Title: o.Title, Forms: []FormOpts{f},
	})
	switch {
	case errors.Is(err, ErrNotRun):
		return "", secretsvc.ErrNoRun
	case errors.Is(err, ErrPlan):
		return "", secretsvc.ErrPlan
	case errors.Is(err, ErrStepRun):
		return "", secretsvc.ErrStepRun
	case err != nil:
		return "", err
	}
	return r.ID, nil
}

func cmpSource(s string) string {
	if s == "" {
		return secrets.SourceTrebi
	}
	return s
}

// Settle closes an open request. A secret form takes submit, and a confirm
// form takes approve.
func (b *SecretBridge) Settle(ctx context.Context, id string, approved bool, name string) error {
	r, err := b.reqs.Get(ctx, id)
	if err != nil {
		return err
	}
	d := DecisionReject
	var values map[string]any
	if approved {
		d = DecisionApprove
		if len(r.Forms) > 0 && r.Forms[0].Type == TypeSecret {
			d, values = DecisionSubmit, map[string]any{"name": name}
		}
	}
	_, err = b.reqs.Conclude(ctx, id, d, values)
	return err
}

// Info returns a request of the secret source.
func (b *SecretBridge) Info(ctx context.Context, id string) (secretsvc.RequestInfo, error) {
	r, err := b.reqs.Get(ctx, id)
	if errors.Is(err, ErrNotFound) || (err == nil && r.Source != SourceSecret) {
		return secretsvc.RequestInfo{}, secretsvc.ErrNoRequest
	}
	if err != nil {
		return secretsvc.RequestInfo{}, err
	}
	return secretInfo(r), nil
}

func secretInfo(r Request) secretsvc.RequestInfo {
	info := secretsvc.RequestInfo{ID: r.ID, Open: r.Open(), RunID: r.RunID, Actor: r.JobName, At: r.CreatedAt}
	if len(r.Forms) == 0 {
		return info
	}
	if r.Forms[0].Type == TypeSecret {
		info.Type = secretsvc.RequestTypeSecret
	}
	if a := r.Forms[0].Payload.Secret; a != nil {
		info.Ask = *a
	}
	if f := r.Forms[0]; r.Status == StatusAnswered && f.Answer != nil && info.Ask.IsExec() {
		switch f.Answer.Decision {
		case DecisionAllowOnce:
			info.Grant = secretsvc.GrantOnce
		case DecisionAllowRun:
			info.Grant = secretsvc.GrantRun
		}
	}
	return info
}

// OpenSecrets lists the open requests of the secret source.
func (b *SecretBridge) OpenSecrets(ctx context.Context) ([]secretsvc.RequestInfo, error) {
	rs, _, err := b.reqs.List(ctx, ListOpts{Status: StatusPending, Source: SourceSecret, Limit: 200})
	if err != nil {
		return nil, err
	}
	out := make([]secretsvc.RequestInfo, len(rs))
	for i, r := range rs {
		out[i] = secretInfo(r)
	}
	return out, nil
}

// RequestDecided passes the close of a secret request to the secret service.
func (b *SecretBridge) RequestDecided(ctx context.Context, r Request) error {
	d := secretsvc.Decided{RequestInfo: secretInfo(r)}
	if r.Status == StatusAnswered && len(r.Forms) > 0 && r.Forms[0].Answer != nil {
		switch r.Forms[0].Answer.Decision {
		case DecisionApprove, DecisionSubmit, DecisionAllowOnce, DecisionAllowRun:
			d.Approved = true
		}
	}
	return b.sec.RequestDecided(ctx, d)
}
