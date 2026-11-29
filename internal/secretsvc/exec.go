package secretsvc

import (
	"context"
	"errors"
	"fmt"
	"regexp"
	"slices"
	"sort"
	"strings"
	"time"

	"github.com/trebi-ai/trebi/internal/connectors/manifest"
	"github.com/trebi-ai/trebi/internal/secrets"
)

// Choices of the user on an exec request.
const (
	GrantOnce = "once"
	GrantRun  = "run"
)

const (
	maxExecNames = 32
	execPoll     = 250 * time.Millisecond
)

// ErrBadExec is an exec input that cannot be valid.
var ErrBadExec = errors.New("invalid secret exec request")

var envNameRE = regexp.MustCompile(`^[A-Za-z_][A-Za-z0-9_]{0,127}$`)

// runGrants holds what the user allowed for one run. It holds names only.
type runGrants struct {
	run, once, seen map[string]bool
}

// ExecIn names the secrets for one command. Names maps an env variable to a
// secret name.
type ExecIn struct {
	Names  map[string]string
	Reason string
}

// Execution is the result of Exec. Env and Used are empty while the outcome
// is pending.
type Execution struct {
	Outcome secrets.Outcome
	Env     map[string]string
	Used    map[string]secrets.Secret
}

// ForgetRun drops the grants of a run. The runs service calls it when the
// run ends.
func (s *Service) ForgetRun(runID string) {
	s.gmu.Lock()
	delete(s.grants, runID)
	s.gmu.Unlock()
}

// applyGrant records the allow choice of a request. It is safe to call twice
// for one request: the exec poll and the decider both call it.
func (s *Service) applyGrant(runID, requestID, choice string, names []string) {
	if runID == "" || choice == "" {
		return
	}
	s.gmu.Lock()
	defer s.gmu.Unlock()
	g := s.grants[runID]
	if g == nil {
		g = &runGrants{run: map[string]bool{}, once: map[string]bool{}, seen: map[string]bool{}}
		s.grants[runID] = g
	}
	if g.seen[requestID] {
		return
	}
	g.seen[requestID] = true
	set := g.once
	if choice == GrantRun {
		set = g.run
	}
	for _, n := range names {
		set[n] = true
	}
}

// grantState tells how the grants of a run cover a name.
func (s *Service) grantState(runID, name string) (run, once bool) {
	s.gmu.Lock()
	defer s.gmu.Unlock()
	if g := s.grants[runID]; g != nil {
		return g.run[name], g.once[name]
	}
	return false, false
}

func (s *Service) consumeOnce(runID string, names []string) {
	s.gmu.Lock()
	defer s.gmu.Unlock()
	if g := s.grants[runID]; g != nil {
		for _, n := range names {
			delete(g.once, n)
		}
	}
}

// authorize decides if by can use names in a command. A name that the job of
// the run declares, and a name that the user allowed for the run, pass. A name
// with a one-use grant passes, and goes in the returned list so that the
// caller ends the grant when it has the values. Any other name follows the
// state of the use action in its source: on passes, off returns
// *secrets.ActionOffError, and ask opens a request and gives a pending
// outcome. The user always passes.
func (s *Service) authorize(ctx context.Context, by Actor, names []string, reason string) (secrets.Outcome, []string, error) {
	allowed := secrets.Outcome{State: secrets.OutcomeAllowed}
	if by.IsUser() {
		return allowed, nil, nil
	}
	declared := s.declared(ctx, by)
	binds := s.Bindings(ctx, names)
	var once, ask []string
	for _, n := range names {
		run, one := s.grantState(by.RunID, n)
		switch {
		case slices.Contains(declared, n) || run:
			continue
		case one:
			once = append(once, n)
			continue
		}
		st, err := s.Gate(ctx, by, cmpSource(binds[n].Source), secrets.ActionUse)
		if err != nil {
			return secrets.Outcome{}, nil, err
		}
		if st == manifest.OpAsk {
			ask = append(ask, n)
		}
	}
	if len(ask) == 0 {
		return allowed, once, nil
	}
	id, err := s.askUse(ctx, by, ask, binds, reason)
	if err != nil {
		return secrets.Outcome{}, nil, err
	}
	return secrets.Outcome{State: secrets.OutcomePending, RequestID: id}, nil, nil
}

// declared lists the names that the job of the run declares.
func (s *Service) declared(ctx context.Context, by Actor) []string {
	j := s.jobLookup()
	if j == nil || by.JobID == "" {
		return nil
	}
	names, err := j.Declared(ctx, by.JobID)
	if err != nil {
		s.log.Warn("secret.declared", "job_id", by.JobID, "error", err)
	}
	return names
}

// askUse opens the approval request of names, or finds the open request that
// the run already has for the same names.
func (s *Service) askUse(ctx context.Context, by Actor, names []string, binds map[string]secrets.Binding, reason string) (string, error) {
	rq, err := s.requests()
	if err != nil {
		return "", err
	}
	open, err := rq.OpenSecrets(ctx)
	if err != nil {
		return "", err
	}
	for _, r := range open {
		if r.RunID == by.RunID && r.Ask.IsExec() && slices.Equal(slices.Sorted(slices.Values(r.Ask.Names)), names) {
			return r.ID, nil
		}
	}
	source := cmpSource(binds[names[0]].Source)
	for _, n := range names[1:] {
		if cmpSource(binds[n].Source) != source {
			source = ""
		}
	}
	id, err := rq.CreateSecret(ctx, by, RequestOpts{
		Title: by.who() + " wants to use " + strings.Join(names, ", ") + " in a command",
		Ask:   secrets.Ask{Names: names, Source: source, Action: secrets.ActionUse, Reason: reason},
	})
	if err != nil {
		return "", err
	}
	s.recordNames(ctx, names, secrets.ActivityRequest, by.Use())
	return id, nil
}

// Exec gives the values of the secrets for one command, if the policy
// allows it. The caller must send them only to the CLI process of the
// command. A pending outcome has no values. A one-use grant ends only when
// the values are ready.
func (s *Service) Exec(ctx context.Context, by Actor, in ExecIn) (Execution, error) {
	names, err := in.check()
	if err != nil {
		return Execution{}, err
	}
	out, once, err := s.authorize(ctx, by, names, in.Reason)
	if err != nil || out.State != secrets.OutcomeAllowed {
		return Execution{Outcome: out}, err
	}
	env := make(map[string]string, len(in.Names))
	for v, n := range in.Names {
		env[v] = secrets.RefPrefix + n
	}
	x, err := s.Expand(ctx, env, secrets.Use{RunID: by.RunID, JobID: by.JobID, Actor: by.Use().Actor, NoActivity: true})
	if err != nil {
		return Execution{}, err
	}
	if len(x.Missing) > 0 {
		return Execution{}, fmt.Errorf("%w: %s", ErrNoItem, strings.Join(x.Missing, ", "))
	}
	s.consumeOnce(by.RunID, once)
	s.recordNames(ctx, names, secrets.ActivityUse, by.Use())
	return Execution{Outcome: out, Env: x.Env, Used: x.Used}, nil
}

// check validates the input and returns the sorted secret names.
func (in ExecIn) check() ([]string, error) {
	if len(in.Names) == 0 || len(in.Names) > maxExecNames {
		return nil, fmt.Errorf("%w: give 1 to %d names", ErrBadExec, maxExecNames)
	}
	if len(strings.TrimSpace(in.Reason)) > maxReason {
		return nil, fmt.Errorf("%w: the reason is longer than %d bytes", ErrBadExec, maxReason)
	}
	var names []string
	for v, n := range in.Names {
		if !envNameRE.MatchString(v) {
			return nil, fmt.Errorf("%w: %q is not an env variable name", ErrBadExec, v)
		}
		if err := secrets.CheckUserName(n); err != nil {
			return nil, fmt.Errorf("%w: %v", ErrBadExec, err)
		}
		if !slices.Contains(names, n) {
			names = append(names, n)
		}
	}
	sort.Strings(names)
	return names, nil
}

// ExecState tells the answer to an exec request: pending, allowed, or
// declined. It waits up to wait for a pending request. It never returns a
// value: the caller sends the same exec again to get the values.
func (s *Service) ExecState(ctx context.Context, by Actor, requestID string, wait time.Duration) (string, error) {
	rq, err := s.requests()
	if err != nil {
		return "", err
	}
	timer := time.NewTimer(wait)
	defer timer.Stop()
	tick := time.NewTicker(execPoll)
	defer tick.Stop()
	for {
		info, err := rq.Info(ctx, requestID)
		if err != nil {
			return "", err
		}
		if !info.Ask.IsExec() || (!by.IsUser() && info.RunID != by.RunID) {
			return "", ErrNoRequest
		}
		if !info.Open {
			if info.Grant == "" {
				return secrets.OutcomeDeclined, nil
			}
			s.applyGrant(info.RunID, info.ID, info.Grant, info.Ask.Names)
			return secrets.OutcomeAllowed, nil
		}
		select {
		case <-ctx.Done():
			return secrets.OutcomePending, nil
		case <-timer.C:
			return secrets.OutcomePending, nil
		case <-tick.C:
		}
	}
}
