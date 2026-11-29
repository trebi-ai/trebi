package secretsvc

import (
	"context"
	"errors"
	"fmt"
	"maps"
	"slices"
	"strings"

	"github.com/trebi-ai/trebi/internal/connectors/manifest"
	"github.com/trebi-ai/trebi/internal/secrets"
)

// Errors of the action states.
var (
	ErrFixedAction   = errors.New("the user cannot change this action")
	ErrBadAction     = errors.New("unknown secret action")
	ErrBadState      = errors.New("the state must be on, ask, or off")
	ErrNoFolders     = errors.New("this source has no folders")
	ErrUnknownFolder = errors.New("the source has no such folder")
)

// Actor is the caller of a secret change. The zero value is the user.
type Actor struct {
	Kind  string
	RunID string
	JobID string
	Name  string
}

// IsUser reports whether the caller is the user: the UI, the CLI with no
// run token, or the phone. A run, the assistant, and a remote client are not.
func (a Actor) IsUser() bool {
	return a.RunID == "" && (a.Kind == "" || a.Kind == "user" || a.Kind == "mobile")
}

// Use names the caller for the activity log.
func (a Actor) Use() secrets.Use {
	kind := a.Kind
	if kind == "" {
		kind = "user"
	}
	return secrets.Use{Actor: kind, RunID: a.RunID}
}

func (a Actor) who() string {
	if a.Name == "" || a.Name == a.Kind {
		return "An agent"
	}
	return a.Name
}

// TrebiActions holds the action states of the Trebi store.
type TrebiActions interface {
	Actions() map[string]string
	SetActions(map[string]string) error
}

// SetTrebiActions sets the store of the Trebi source states.
func (s *Service) SetTrebiActions(t TrebiActions) {
	s.mu.Lock()
	s.trebiA = t
	s.mu.Unlock()
}

func (s *Service) trebiStates() map[string]string {
	s.mu.RLock()
	t := s.trebiA
	s.mu.RUnlock()
	if t == nil {
		return nil
	}
	return t.Actions()
}

// source returns a source of any state.
func (s *Service) source(ctx context.Context, id string) (secrets.Source, error) {
	if id == "" {
		id = secrets.SourceTrebi
	}
	m, err := s.sourceMap(ctx)
	src, ok := m[id]
	if !ok {
		if err != nil {
			return secrets.Source{}, err
		}
		return secrets.Source{}, fmt.Errorf("%w: %s", ErrUnknownSource, id)
	}
	return src, nil
}

// stateOf is the state of action a in src.
func stateOf(src secrets.Source, a secrets.Action) manifest.OpState {
	switch a {
	case secrets.ActionResolve:
		return manifest.OpOn
	case secrets.ActionReveal:
		return manifest.OpOff
	}
	if st := manifest.OpState(src.Actions[string(a)]); st.Valid() {
		return st
	}
	return a.Default()
}

// Actions lists the action states of a source for agents.
func (s *Service) Actions(ctx context.Context, source string) ([]secrets.ActionView, error) {
	src, err := s.source(ctx, source)
	if err != nil {
		return nil, err
	}
	out := make([]secrets.ActionView, 0, len(secrets.Actions()))
	for _, a := range secrets.Actions() {
		out = append(out, secrets.ActionView{Action: a, State: stateOf(src, a), Default: a.Default(), Fixed: a.Fixed()})
	}
	return out, nil
}

// SetAction sets the state of action a for agents. Only the user calls it.
func (s *Service) SetAction(ctx context.Context, source string, a secrets.Action, st manifest.OpState) error {
	if !a.Valid() {
		return fmt.Errorf("%w: %s", ErrBadAction, a)
	}
	if a.Fixed() {
		return fmt.Errorf("%w: %s", ErrFixedAction, a)
	}
	if !st.Valid() {
		return fmt.Errorf("%w: %q", ErrBadState, st)
	}
	src, err := s.source(ctx, source)
	if err != nil {
		return err
	}
	next := maps.Clone(src.Actions)
	if next == nil {
		next = map[string]string{}
	}
	next[string(a)] = string(st)
	if src.ID == secrets.SourceTrebi {
		s.mu.RLock()
		t := s.trebiA
		s.mu.RUnlock()
		if t == nil {
			return fmt.Errorf("%w: %s", ErrUnknownSource, src.ID)
		}
		return t.SetActions(next)
	}
	p := s.provider()
	if p == nil {
		return fmt.Errorf("%w: %s", ErrUnknownSource, src.ID)
	}
	if err := p.SetActions(ctx, src.ID, next); err != nil {
		return fmt.Errorf("secret source %s: %w", src.ID, err)
	}
	return nil
}

// SetFolders sets the folders that Trebi may use in a source. Only the user
// calls it. Each folder must hold at least one item.
func (s *Service) SetFolders(ctx context.Context, source string, folders []string) error {
	src, err := s.source(ctx, source)
	if err != nil {
		return err
	}
	if src.ID == secrets.SourceTrebi || !src.HasFolders {
		return fmt.Errorf("%w: %s", ErrNoFolders, src.ID)
	}
	if !browsable(src) {
		return &secrets.LockedError{Sources: []string{src.ID}}
	}
	var clean []string
	for _, f := range folders {
		f = strings.Trim(strings.TrimSpace(f), "/")
		if f != "" && !slices.Contains(clean, f) {
			clean = append(clean, f)
		}
	}
	p := s.provider()
	for _, f := range clean {
		pg, err := p.List(ctx, src.ID, secrets.ItemFilter{Folder: f, Limit: 1})
		if err != nil {
			return s.wrap(src.ID, err)
		}
		if pg.Total == 0 && len(pg.Items) == 0 {
			return fmt.Errorf("%w: %s", ErrUnknownFolder, f)
		}
	}
	if err := p.SetFolders(ctx, src.ID, clean); err != nil {
		return fmt.Errorf("secret source %s: %w", src.ID, err)
	}
	s.Forget(src.ID)
	return nil
}

// browsable reports whether the user can list the items of src. A source that
// waits for its folder list is connected, so the user can pick folders.
func browsable(src secrets.Source) bool {
	return src.State == secrets.StateReady ||
		(src.State == secrets.StateLogin && src.Reason == secrets.ReasonPickFolders)
}

// Gate gives the state of action a in a source for the caller. The user
// always gets on. An agent gets the stored state, and an off state returns
// *secrets.ActionOffError.
func (s *Service) Gate(ctx context.Context, by Actor, source string, a secrets.Action) (manifest.OpState, error) {
	if by.IsUser() {
		return manifest.OpOn, nil
	}
	src, err := s.source(ctx, source)
	if err != nil {
		return "", err
	}
	st := stateOf(src, a)
	if st == manifest.OpOff {
		return st, &secrets.ActionOffError{Source: src.ID, Title: src.Title, Action: a}
	}
	return st, nil
}
