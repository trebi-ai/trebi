package secretsvc

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"slices"
	"strings"
	"time"

	"github.com/trebi-ai/trebi/internal/connectors/manifest"
	"github.com/trebi-ai/trebi/internal/secrets"
)

// Errors of the request flow.
var (
	ErrNoRun         = errors.New("only a run can ask the user")
	ErrPlan          = errors.New("requests need Trebi Pro")
	ErrStepRun       = errors.New("a command step cannot wait for a person. Add the secret in Settings, then run the step again")
	ErrNoRequest     = errors.New("secret request not found")
	ErrNeedReason    = errors.New("a reason is required")
	ErrRequestClosed = errors.New("the request is closed")
	ErrNotAsk        = errors.New("the request does not ask for this secret")
)

const (
	maxReason = 500

	// RequestTypeSecret is the form type that asks the user to type a value.
	RequestTypeSecret = "secret"
	// ActivityKeep is how long the activity rows stay.
	ActivityKeep = 90 * 24 * time.Hour
)

// RequestOpts describes one request that the service raises.
type RequestOpts struct {
	Title string
	// Type is RequestTypeSecret, or "" for an approval of a saved action.
	Type string
	Ask  secrets.Ask
}

// RequestInfo is one request as the service needs it. It holds no value.
type RequestInfo struct {
	ID    string
	Type  string
	Open  bool
	RunID string
	Actor string
	At    time.Time
	Ask   secrets.Ask
	// Grant is GrantOnce or GrantRun when the user allowed an exec request.
	Grant string
}

// Requests is the Inbox, as the service sees it. The daemon adapts it.
type Requests interface {
	// CreateSecret opens a request for the run of by. It returns ErrNoRun
	// when by has no run, ErrPlan when the plan has no requests, and
	// ErrStepRun when by is a command step.
	CreateSecret(ctx context.Context, by Actor, o RequestOpts) (string, error)
	// Settle closes an open request: approved, or rejected.
	Settle(ctx context.Context, id string, approved bool, name string) error
	// Info returns a request, or ErrNoRequest.
	Info(ctx context.Context, id string) (RequestInfo, error)
	// OpenSecrets lists the open requests of the secret source.
	OpenSecrets(ctx context.Context) ([]RequestInfo, error)
}

// Decided is a closed request of the secret source.
type Decided struct {
	RequestInfo
	Approved bool
}

// SetRequests sets the Inbox. The daemon calls it after it builds the requests service.
func (s *Service) SetRequests(r Requests) {
	s.mu.Lock()
	s.reqs = r
	s.mu.Unlock()
}

func (s *Service) requests() (Requests, error) {
	s.mu.RLock()
	defer s.mu.RUnlock()
	if s.reqs == nil {
		return nil, ErrPlan
	}
	return s.reqs, nil
}

// Request asks the user to type the value of name. The agent gets the id of
// the request and never the value.
func (s *Service) Request(ctx context.Context, by Actor, name, reason, source string) (string, error) {
	if err := secrets.CheckUserName(name); err != nil {
		return "", err
	}
	reason = strings.TrimSpace(reason)
	if reason == "" {
		return "", ErrNeedReason
	}
	if len(reason) > maxReason {
		return "", fmt.Errorf("reason is longer than %d bytes", maxReason)
	}
	if source != "" && source != secrets.SourceTrebi {
		if _, err := s.source(ctx, source); err != nil {
			return "", err
		}
	}
	rq, err := s.requests()
	if err != nil {
		return "", err
	}
	id, err := rq.CreateSecret(ctx, by, RequestOpts{
		Title: by.who() + " asks for a secret",
		Type:  RequestTypeSecret,
		Ask:   secrets.Ask{Names: []string{name}, Source: source, Reason: reason},
	})
	if err != nil {
		return "", err
	}
	s.logActivity(ctx, name, cmpSource(source), secrets.ActivityRequest, by.Use())
	return id, nil
}

func cmpSource(source string) string {
	if source == "" {
		return secrets.SourceTrebi
	}
	return source
}

func (s *Service) logActivity(ctx context.Context, name, source, kind string, u secrets.Use) {
	err := s.st.WithTx(ctx, func(tx *sql.Tx) error {
		return s.addActivity(ctx, tx, []activityRow{{name, source, kind}}, u)
	})
	if err != nil {
		s.log.Warn("secret.activity", "error", err)
	}
}

// askAction is the action that a save needs.
func (s *Service) saveAction(ctx context.Context, name string, in SaveIn) secrets.Action {
	if in.Value == "" {
		return secrets.ActionUse
	}
	if in.Ref != "" || s.dir.Has(name) || s.Bindings(ctx, []string{name})[name].Name != "" {
		return secrets.ActionUpdate
	}
	return secrets.ActionSet
}

// Save writes a value, or binds a name to an item. An agent that has the
// state ask gets a pending outcome: the value waits in a private file until
// the user approves.
func (s *Service) Save(ctx context.Context, name string, in SaveIn, by Actor) (secrets.Outcome, error) {
	if err := secrets.CheckUserName(name); err != nil {
		return secrets.Outcome{}, err
	}
	source := cmpSource(in.Source)
	action := s.saveAction(ctx, name, in)
	st, err := s.Gate(ctx, by, source, action)
	if err != nil {
		return secrets.Outcome{}, err
	}
	if st != manifest.OpAsk {
		b, err := s.saveNow(ctx, name, in, by.Use())
		return secrets.Outcome{State: secrets.OutcomeSaved, Binding: b}, err
	}
	if source != secrets.SourceTrebi {
		src, err := s.connectorSource(ctx, source)
		if err != nil {
			return secrets.Outcome{}, err
		}
		if !reaches(src, refFolder(in.Ref)) || (in.Ref == "" && !reaches(src, in.Folder)) {
			return secrets.Outcome{}, ErrFolderShared
		}
	}
	if in.Value == "" && in.Ref == "" {
		return secrets.Outcome{}, ErrNeedValue
	}
	ask := secrets.Ask{Names: []string{name}, Source: source, Folder: in.Folder, Ref: in.Ref, Field: in.Field, Action: action}
	title := by.who() + " wants to save a new secret"
	if action != secrets.ActionSet {
		title = by.who() + " wants to change a secret"
	}
	id, err := s.raise(ctx, by, title, ask)
	if err != nil {
		return secrets.Outcome{}, err
	}
	if in.Value != "" {
		if err := s.dir.SetPending(id, string(in.Value)); err != nil {
			s.settleQuiet(ctx, id, name)
			return secrets.Outcome{}, err
		}
	}
	return secrets.Outcome{State: secrets.OutcomePending, RequestID: id}, nil
}

// raise opens an approval request and writes the request activity row.
func (s *Service) raise(ctx context.Context, by Actor, title string, ask secrets.Ask) (string, error) {
	rq, err := s.requests()
	if err != nil {
		return "", err
	}
	id, err := rq.CreateSecret(ctx, by, RequestOpts{Title: title, Ask: ask})
	if err != nil {
		return "", err
	}
	s.logActivity(ctx, ask.Names[0], ask.Source, secrets.ActivityRequest, by.Use())
	return id, nil
}

// settleQuiet rejects a request that the service cannot keep.
func (s *Service) settleQuiet(ctx context.Context, id, name string) {
	if rq, err := s.requests(); err == nil {
		if err := rq.Settle(ctx, id, false, name); err != nil {
			s.log.Warn("secret.settle", "request_id", id, "error", err)
		}
	}
}

// Delete removes the binding and the Trebi file of a name. With removeValue,
// it also deletes the item in the source. An agent that has the state ask
// gets a pending outcome.
func (s *Service) Delete(ctx context.Context, name string, removeValue bool, by Actor) (secrets.Outcome, error) {
	if err := secrets.CheckUserName(name); err != nil {
		return secrets.Outcome{}, err
	}
	source := secrets.SourceTrebi
	if b := s.Bindings(ctx, []string{name})[name]; b.Name != "" {
		source = b.Source
	}
	st, err := s.Gate(ctx, by, source, secrets.ActionDelete)
	if err != nil {
		return secrets.Outcome{}, err
	}
	if st != manifest.OpAsk {
		return secrets.Outcome{State: secrets.OutcomeSaved}, s.deleteNow(ctx, name, removeValue, by.Use())
	}
	id, err := s.raise(ctx, by, by.who()+" wants to delete a secret",
		secrets.Ask{Names: []string{name}, Source: source, Action: secrets.ActionDelete, RemoveValue: removeValue})
	if err != nil {
		return secrets.Outcome{}, err
	}
	return secrets.Outcome{State: secrets.OutcomePending, RequestID: id}, nil
}

// Fulfil answers a secret request with a value or with an existing secret.
// Only the user calls it. It saves the value, and then it closes the request
// with the name only.
func (s *Service) Fulfil(ctx context.Context, requestID, name string, in SaveIn, useExisting string) error {
	rq, err := s.requests()
	if err != nil {
		return err
	}
	info, err := rq.Info(ctx, requestID)
	if err != nil {
		return err
	}
	if !info.Open {
		return ErrRequestClosed
	}
	if info.Type != RequestTypeSecret || !slices.Contains(info.Ask.Names, name) {
		return ErrNotAsk
	}
	if useExisting != "" {
		if in, err = s.existing(ctx, useExisting, in); err != nil {
			return err
		}
	}
	if in.Source == "" {
		in.Source = info.Ask.Source
	}
	if in.Folder == "" {
		in.Folder = info.Ask.Folder
	}
	if _, err := s.saveNow(ctx, name, in, secrets.Use{Actor: "user"}); err != nil {
		return err
	}
	return rq.Settle(ctx, requestID, true, name)
}

// existing turns the name of an existing secret into a bind.
func (s *Service) existing(ctx context.Context, name string, in SaveIn) (SaveIn, error) {
	if err := secrets.CheckUserName(name); err != nil {
		return in, err
	}
	if b := s.Bindings(ctx, []string{name})[name]; b.Name != "" {
		return SaveIn{Source: b.Source, Ref: b.Ref}, nil
	}
	v, err := s.dir.Get(name)
	if err != nil {
		return in, fmt.Errorf("%w: %s", ErrNoItem, name)
	}
	return SaveIn{Value: v, Source: secrets.SourceTrebi}, nil
}

// RequestDecided applies the decision of the user on a request of the secret
// source. It always removes the pending value.
func (s *Service) RequestDecided(ctx context.Context, d Decided) error {
	name := ""
	if len(d.Ask.Names) > 0 {
		name = d.Ask.Names[0]
	}
	defer func() {
		if err := s.dir.DeletePending(d.ID); err != nil {
			s.log.Warn("secret.pending_delete", "request_id", d.ID, "error", err)
		}
	}()
	if name == "" {
		return nil
	}
	use := secrets.Use{Actor: "user", RunID: d.RunID}
	if d.Ask.IsExec() {
		kind := secrets.ActivityDecline
		if d.Approved {
			kind = secrets.ActivityApprove
			s.applyGrant(d.RunID, d.ID, d.Grant, d.Ask.Names)
		}
		s.recordNames(ctx, d.Ask.Names, kind, use)
		return nil
	}
	if !d.Approved {
		s.logActivity(ctx, name, cmpSource(d.Ask.Source), secrets.ActivityDecline, use)
		return nil
	}
	if d.Type == RequestTypeSecret {
		return nil
	}
	s.logActivity(ctx, name, cmpSource(d.Ask.Source), secrets.ActivityApprove, use)
	if d.Ask.Action == secrets.ActionDelete {
		return s.deleteNow(ctx, name, d.Ask.RemoveValue, use)
	}
	in := SaveIn{Source: d.Ask.Source, Ref: d.Ask.Ref, Folder: d.Ask.Folder, Field: d.Ask.Field}
	if d.Ask.Action != secrets.ActionUse {
		v, err := s.dir.GetPending(d.ID)
		if err != nil {
			return fmt.Errorf("pending value of %s: %w", name, ErrNoItem)
		}
		in.Value = v
	}
	_, err := s.saveNow(ctx, name, in, use)
	return err
}

// SweepPending removes the pending values of requests that are closed or gone.
func (s *Service) SweepPending(ctx context.Context) error {
	ids, err := s.dir.PendingIDs()
	if err != nil || len(ids) == 0 {
		return err
	}
	rq, err := s.requests()
	if err != nil {
		return err
	}
	for _, id := range ids {
		info, err := rq.Info(ctx, id)
		if err != nil && !errors.Is(err, ErrNoRequest) {
			return err
		}
		if err != nil || !info.Open {
			if err := s.dir.DeletePending(id); err != nil {
				return err
			}
		}
	}
	return nil
}

// PruneActivity deletes the activity rows older than keep.
func (s *Service) PruneActivity(ctx context.Context, keep time.Duration) (int64, error) {
	res, err := s.st.DB().ExecContext(ctx, `DELETE FROM secret_activity WHERE at < ?`, ts(s.now().Add(-keep)))
	if err != nil {
		return 0, err
	}
	return res.RowsAffected()
}

// pendingFor maps each name to its open request.
func (s *Service) pendingFor(ctx context.Context) map[string]secrets.Pending {
	rq, err := s.requests()
	if err != nil {
		return nil
	}
	open, err := rq.OpenSecrets(ctx)
	if err != nil {
		s.log.Warn("secret.pending", "error", err)
		return nil
	}
	out := map[string]secrets.Pending{}
	for _, r := range open {
		for _, n := range r.Ask.Names {
			out[n] = secrets.Pending{RequestID: r.ID, Actor: r.Actor, RunID: r.RunID, At: r.At}
		}
	}
	return out
}
