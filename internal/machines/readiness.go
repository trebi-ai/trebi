package machines

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"maps"
	"slices"
	"strings"

	config "github.com/trebi-ai/trebi/internal/config"
	"github.com/trebi-ai/trebi/internal/connectors"
	"github.com/trebi-ai/trebi/internal/harness"
	"github.com/trebi-ai/trebi/internal/job"
	"github.com/trebi-ai/trebi/internal/secrets"
)

// The kinds of a readiness item.
const (
	KindHarness   = "harness"
	KindConnector = "connector"
	KindSecret    = "secret"
)

// Item is one thing that a job or an agent needs on its machine. Action is
// the verb that fixes it; "" when the item is ready or no verb applies.
type Item struct {
	Kind   string `json:"kind"`
	Name   string `json:"name"`
	State  string `json:"state"`
	Action string `json:"action"`
}

// Needs is what one job or agent needs to run. Harness is the resolved
// harness: the job, then the owner agent, then the config default.
type Needs struct {
	Harness    string
	Connectors []string
	Secrets    []string
}

// NeedsOf reads the needs of a job with its kit merged in.
func NeedsOf(j *job.Job, kit *job.KitYAML) Needs {
	n := Needs{Harness: j.ResolvedHarness(kit), Secrets: j.SecretRefs(kit)}
	var kitList []string
	if kit != nil {
		kitList = kit.Connectors
	}
	for _, c := range slices.Concat(kitList, j.Connectors) {
		if c != "" && c != job.EmailConnector && !slices.Contains(n.Connectors, c) {
			n.Connectors = append(n.Connectors, c)
		}
	}
	return n
}

// Readiness checks the needs on the machine of the workspace: the harness
// first, then the connectors, then the secrets. A workspace on another
// machine gives unknown items, because this machine cannot check them.
func (s *Service) Readiness(ctx context.Context, workspaceID string, n Needs) ([]Item, error) {
	cfg, err := config.Load()
	if err != nil {
		return nil, fmt.Errorf("load config: %w", err)
	}
	if n.Harness == "" {
		if f := strings.Fields(cfg.Defaults.Command); len(f) > 0 {
			n.Harness = f[0]
		}
	}
	local, err := s.onSelf(ctx, workspaceID)
	if err != nil {
		return nil, err
	}
	if !local {
		return n.unknown(), nil
	}
	h, err := s.harnessItem(ctx, cfg, n.Harness)
	if err != nil {
		return nil, err
	}
	conns, refs := s.connectorItems(workspaceID, n.Connectors)
	out := append([]Item{h}, conns...)
	need := append(slices.Clone(n.Secrets), refs...)
	slices.Sort(need)
	need = slices.Compact(need)
	states, err := s.secretStates(ctx, need)
	if err != nil {
		return nil, err
	}
	for _, sec := range need {
		out = append(out, newItem(KindSecret, sec, states[sec]))
	}
	return out, nil
}

// secretStates maps each secret name to a readiness state. A name with no
// value is missing. A name in a locked source is locked.
func (s *Service) secretStates(ctx context.Context, names []string) (map[string]string, error) {
	out := make(map[string]string, len(names))
	if s.sec == nil {
		have, err := secrets.List()
		if err != nil {
			return nil, fmt.Errorf("list secrets: %w", err)
		}
		for _, n := range names {
			out[n] = StateMissing
			if slices.Contains(have, n) {
				out[n] = StateReady
			}
		}
		return out, nil
	}
	states, missing, err := s.sec.Status(ctx, names)
	if err != nil {
		return nil, fmt.Errorf("read secret sources: %w", err)
	}
	for _, n := range names {
		out[n] = StateMissing
		switch states[n] {
		case secrets.StateReady:
			out[n] = StateReady
		case secrets.StateLocked:
			out[n] = StateLocked
		case secrets.StateLogin:
			out[n] = StateLoggedOut
		case secrets.StateStopped:
			out[n] = StateError
		}
	}
	for _, n := range missing {
		out[n] = StateMissing
	}
	return out, nil
}

// connectorItems checks each connection, and lists the secrets that their
// inputs point to.
func (s *Service) connectorItems(workspaceID string, names []string) ([]Item, []string) {
	if len(names) == 0 || s.conns == nil {
		return nil, nil
	}
	rows := s.conns.List(workspaceID)
	var out []Item
	var refs []string
	for _, c := range names {
		res, err := s.conns.Resolve(c, workspaceID)
		login := ""
		if err == nil {
			refs = append(refs, secretRefs(res)...)
			login = loginState(rowByID(rows, res.ID))
		}
		out = append(out, newItem(KindConnector, c, connectorState(err, login)))
	}
	return out, refs
}

func (s *Service) harnessItem(ctx context.Context, cfg *config.Config, name string) (Item, error) {
	var states map[string]harness.State
	if s.auth != nil {
		var err error
		if states, err = s.auth.States(ctx); err != nil {
			return Item{}, fmt.Errorf("read harness logins: %w", err)
		}
	}
	for _, info := range harness.List(cfg, s.loc) {
		if info.Name == name {
			st, ok := states[name]
			return newItem(KindHarness, name, harnessState(info, st, ok)), nil
		}
	}
	return newItem(KindHarness, name, StateMissing), nil
}

// unknown is one unknown item per need, with no action.
func (n Needs) unknown() []Item {
	out := []Item{{Kind: KindHarness, Name: n.Harness, State: StateUnknown}}
	for _, c := range n.Connectors {
		out = append(out, Item{Kind: KindConnector, Name: c, State: StateUnknown})
	}
	for _, sec := range n.Secrets {
		out = append(out, Item{Kind: KindSecret, Name: sec, State: StateUnknown})
	}
	return out
}

// onSelf reports whether the workspace is on this machine. A workspace with
// no machine is on this machine.
func (s *Service) onSelf(ctx context.Context, workspaceID string) (bool, error) {
	if workspaceID == "" {
		return true, nil
	}
	var self sql.NullInt64
	err := s.st.DB().QueryRowContext(ctx, `SELECT m.is_self FROM workspaces w
		LEFT JOIN machines m ON m.id = w.machine_id WHERE w.id=?`, workspaceID).Scan(&self)
	if errors.Is(err, sql.ErrNoRows) {
		return true, nil
	}
	if err != nil {
		return false, fmt.Errorf("read workspace machine: %w", err)
	}
	return !self.Valid || self.Int64 == 1, nil
}

// secretRefs lists the secret names that the inputs of a connection point
// to. It reads no secret value.
func secretRefs(r connectors.Resolved) []string {
	env := map[string]string{}
	if r.Manifest.Setup != nil {
		for _, in := range r.Manifest.Setup.Inputs {
			env[in.Name] = in.Default
		}
	}
	maps.Copy(env, r.Inputs)
	var out []string
	for _, v := range env {
		if name, ok := strings.CutPrefix(v, "secret:"); ok && name != "" {
			out = append(out, name)
		}
	}
	return out
}

func rowByID(rows []map[string]any, id string) map[string]any {
	for _, r := range rows {
		if r["id"] == id {
			return r
		}
	}
	return nil
}

func newItem(kind, name, state string) Item {
	return Item{Kind: kind, Name: name, State: state, Action: action(kind, state)}
}

// action is the user verb that fixes an item in a state.
func action(kind, state string) string {
	switch state {
	case StateNotInstalled:
		return "Install"
	case StateOff:
		return "Turn on"
	case StateLoggedOut:
		return "Log in"
	case StateLocked:
		return "Unlock"
	case StateUnknown:
		if kind == KindHarness {
			return "Log in"
		}
	case StateError:
		return "Set up"
	case StateMissing:
		switch kind {
		case KindConnector:
			return "Connect"
		case KindSecret:
			return "Add secret"
		}
	}
	return ""
}
