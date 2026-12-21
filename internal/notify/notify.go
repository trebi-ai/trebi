// Package notify owns the alert levels of each layer, the order of a person
// (rail.go), and the resolver of a route. A route is the "also send to" of a
// layer: steps with an explicit address or room. Each person of an item gets
// the item by their own order; the route adds a copy to the addresses and
// rooms that it names.
package notify

import (
	"context"
	"fmt"
	"net/mail"
	"regexp"
	"slices"
	"strings"

	"gopkg.in/yaml.v3"
)

// Step is one route entry. Via is "email" or a connector name. To is an
// email address or a channel ref.
type Step struct {
	Via string `yaml:"via" json:"via"`
	To  string `yaml:"to,omitempty" json:"to,omitempty"`
}

// Layer names where a route, a recipient list, or a group state comes from.
type Layer string

const (
	LayerJob       Layer = "job"
	LayerAgent     Layer = "agent"
	LayerWorkspace Layer = "workspace"
	LayerGlobal    Layer = "global"
	LayerDefault   Layer = "default"
)

// Via names, problem codes, and the size limit of a route.
const (
	ViaEmail      = "email"
	ProblemEmail  = "email_off"
	ProblemNoAddr = "no_contact"
	ProblemNoConn = "unknown_connector"
	ProblemNoChan = "no_channel"
	ProblemDown   = "channel_down"
	ProblemScope  = "not_in_scope"

	// maxSteps is the most steps of a route.
	maxSteps = 8
)

var viaRe = regexp.MustCompile(`^(email|[a-z0-9][a-z0-9-]{0,39})$`)

// Resolved is a route after inheritance, with each email step expanded to
// addresses.
type Resolved struct {
	Steps  []ResolvedStep `json:"steps"`
	Source Layer          `json:"source,omitempty"`
	// Kinds is the level of each catalog kind in the scope.
	Kinds []KindState `json:"kinds"`
	// Level and LevelSource are the level of Scope.Kind. A scope with no
	// workspace takes the highest level over the workspaces of the fan-out.
	Level       Level `json:"level,omitempty"`
	LevelSource Layer `json:"level_source,omitempty"`
}

// KindState is the resolved level of one kind and the layer that decides it.
// Source is default when no layer names the kind or its group.
type KindState struct {
	Kind   string `json:"kind"`
	Group  Group  `json:"group"`
	Level  Level  `json:"level"`
	Source Layer  `json:"source"`
}

// Usable reports whether any step can send.
func (r Resolved) Usable() bool {
	return slices.ContainsFunc(r.Steps, func(s ResolvedStep) bool { return s.Problem == "" })
}

// Plain returns the steps without their targets, as stored on an outbox row.
func (r Resolved) Plain() []Step {
	out := make([]Step, len(r.Steps))
	for i, s := range r.Steps {
		out[i] = s.Step
	}
	return out
}

// ResolvedStep is one step with its targets. Targets are addresses for an
// email step and the channel ref for a connector step. A step with a Problem
// is skipped at send time.
type ResolvedStep struct {
	Step
	Targets []string `json:"targets"`
	Problem string   `json:"problem,omitempty"`
}

// Scope selects the layers of one resolution. Empty fields skip a layer.
// Workspaces is the fan-out set of a scope with no WorkspaceID. Kind is the
// alert kind; with it, Resolved says the level of the kind.
type Scope struct {
	WorkspaceID, Agent, Job, Kind string
	Workspaces                    []string
}

// LayerValues is what one layer holds. RouteSet is true when the layer holds
// a notify key, also when the list is empty. Alerts is the alerts key and
// AlertsSet is true when the layer holds it. Owner is the owner agent of a
// job layer. Agent is true when the job layer is an agent file: an agent run
// names the agent itself.
type LayerValues struct {
	Route     []Step
	RouteSet  bool
	Alerts    Alerts
	AlertsSet bool
	Owner     string
	Agent     bool
}

// Layers reads the route and the level lists of each layer. The daemon
// control plane implements it.
type Layers interface {
	JobLayer(ctx context.Context, ws, job string) LayerValues
	AgentLayer(ctx context.Context, ws, agent string) LayerValues
	WorkspaceLayer(ctx context.Context, ws string) LayerValues
	Global() LayerValues
}

// Channels returns the problem of a via connector in a workspace:
// ProblemNoConn, ProblemNoChan, ProblemScope (its scope does not include the
// workspace), ProblemDown (turned off, logged out, or unresponsive), or ""
// when it can send.
type Channels interface {
	ChannelProblem(name, workspaceID string) string
}

// Resolver applies the inheritance rules to a scope.
type Resolver struct {
	layers   Layers
	channels Channels
	emailOn  func() bool
}

// NewResolver builds a resolver. A nil emailOn means email is off.
func NewResolver(l Layers, ch Channels, emailOn func() bool) *Resolver {
	return &Resolver{layers: l, channels: ch, emailOn: emailOn}
}

// Resolve returns the route of sc. The first layer that sets notify wins, in
// the order job, owner agent, workspace, global. With no layer set, the route
// is empty: each person of the item gets the alert by their own order. The
// level of each kind follows the same order; the first layer that names the
// kind or its group decides.
func (r *Resolver) Resolve(ctx context.Context, sc Scope) Resolved {
	return r.resolve(ctx, sc, nil)
}

// ResolveRoute expands a frozen route with the current recipients of sc. Alert
// delivery uses it to move to the next step of a stored route.
func (r *Resolver) ResolveRoute(ctx context.Context, sc Scope, route []Step) Resolved {
	if route == nil {
		route = []Step{}
	}
	return r.resolve(ctx, sc, route)
}

// Level returns the level of sc.Kind. It reads the layers and does not expand
// the route. An empty or unknown kind is message from default.
func (r *Resolver) Level(ctx context.Context, sc Scope) KindState {
	global := r.layers.Global()
	if sc.WorkspaceID == "" {
		return r.fanOut(ctx, sc, global.Alerts.Levels)
	}
	chain := append(r.scoped(ctx, sc), layerValues{LayerGlobal, global})
	return kindIn(layerStates(chain), sc.Kind)
}

// ChannelProblem gives the problem of a via connection in a workspace:
// ProblemNoConn, ProblemNoChan, ProblemScope, ProblemDown, or "" when it
// can send. A resolver with no channels knows no problem.
func (r *Resolver) ChannelProblem(name, workspaceID string) string {
	if r.channels == nil {
		return ""
	}
	return r.channels.ChannelProblem(name, workspaceID)
}

// layerValues is the values of one layer and its name.
type layerValues struct {
	layer Layer
	v     LayerValues
}

// scoped reads the job, agent, and workspace layers of sc, nearest first.
// A job layer that is an agent file takes the agent name.
func (r *Resolver) scoped(ctx context.Context, sc Scope) []layerValues {
	if sc.WorkspaceID == "" {
		return nil
	}
	var out []layerValues
	agent := sc.Agent
	if sc.Job != "" {
		v := r.layers.JobLayer(ctx, sc.WorkspaceID, sc.Job)
		layer := LayerJob
		if v.Agent {
			layer = LayerAgent
		}
		out = append(out, layerValues{layer, v})
		if agent == "" {
			agent = v.Owner
		}
	}
	if agent != "" {
		out = append(out, layerValues{LayerAgent, r.layers.AgentLayer(ctx, sc.WorkspaceID, agent)})
	}
	return append(out, layerValues{LayerWorkspace, r.layers.WorkspaceLayer(ctx, sc.WorkspaceID)})
}

// resolve applies the layers. A non-nil frozen route replaces the inherited
// route, and Source is then empty.
func (r *Resolver) resolve(ctx context.Context, sc Scope, frozen []Step) Resolved {
	var (
		route    []Step
		routeSet bool
		source   Layer
	)
	global := r.layers.Global()
	chain := append(r.scoped(ctx, sc), layerValues{LayerGlobal, global})
	for _, l := range chain {
		if l.v.RouteSet && !routeSet {
			route, routeSet, source = l.v.Route, true, l.layer
		}
	}
	switch {
	case frozen != nil:
		route, source = frozen, ""
	case !routeSet:
		source = LayerDefault
	}
	states := layerStates(chain)
	out := Resolved{Steps: make([]ResolvedStep, 0, len(route)), Source: source, Kinds: resolveKinds(states)}
	for _, s := range route {
		out.Steps = append(out.Steps, r.expand(s, sc.WorkspaceID))
	}
	if sc.Kind != "" {
		st := kindIn(states, sc.Kind)
		if sc.WorkspaceID == "" {
			st = r.fanOut(ctx, sc, global.Alerts.Levels)
		}
		out.Level, out.LevelSource = st.Level, st.Source
	}
	return out
}

// fanOut decides an alert with no workspace: the highest level that a
// workspace of the fan-out gives to the kind. Each workspace reads its own
// level, then the global level. With no workspace, the state comes from the
// global layer.
func (r *Resolver) fanOut(ctx context.Context, sc Scope, global Levels) KindState {
	globalOnly := []layerState{{LayerGlobal, Alerts{Levels: global}}}
	var st KindState
	for i, id := range sc.Workspaces {
		v := r.layers.WorkspaceLayer(ctx, id)
		if w := kindIn(append([]layerState{{LayerWorkspace, v.Alerts}}, globalOnly...), sc.Kind); i == 0 || w.Level.rank() > st.Level.rank() {
			st = w
		}
	}
	if len(sc.Workspaces) == 0 {
		st = kindIn(globalOnly, sc.Kind)
	}
	return st
}

// layerState is the alerts value of one layer in the chain, nearest first.
type layerState struct {
	layer  Layer
	alerts Alerts
}

func (r *Resolver) expand(s Step, workspaceID string) ResolvedStep {
	rs := ResolvedStep{Step: s, Targets: []string{}}
	if s.Via == ViaEmail {
		if addr := strings.ToLower(strings.TrimSpace(s.To)); isAddress(addr) {
			rs.Targets = append(rs.Targets, addr)
		}
		switch {
		case r.emailOn == nil || !r.emailOn():
			rs.Problem = ProblemEmail
		case len(rs.Targets) == 0:
			rs.Problem = ProblemNoAddr
		}
		return rs
	}
	rs.Targets = append(rs.Targets, s.To)
	rs.Problem = ProblemNoConn
	if r.channels != nil {
		rs.Problem = r.channels.ChannelProblem(s.Via, workspaceID)
	}
	return rs
}

// ParseSteps decodes and validates a notify value. It takes a YAML node, a
// []Step, or a generic []any from JSON or YAML. Nil stays nil (unset); an
// empty list is kept (no notification). A YAML null is unset.
func ParseSteps(v any) ([]Step, error) {
	switch t := v.(type) {
	case nil:
		return nil, nil
	case yaml.Node:
		return ParseSteps(&t)
	case *yaml.Node:
		if t == nil || t.Kind == 0 {
			return nil, nil
		}
		var raw any
		if err := t.Decode(&raw); err != nil {
			return nil, fmt.Errorf("notify: %w", err)
		}
		return ParseSteps(raw)
	case []Step:
		return t, ValidateSteps(t)
	case []any:
		steps := make([]Step, 0, len(t))
		for i, item := range t {
			m, ok := item.(map[string]any)
			if !ok {
				return nil, fmt.Errorf("notify: steps are {via, to} maps; the channel list is removed")
			}
			var s Step
			for k, val := range m {
				str, ok := val.(string)
				if !ok {
					return nil, fmt.Errorf("notify[%d].%s: want a string", i, k)
				}
				switch k {
				case "via":
					s.Via = str
				case "to":
					s.To = str
				default:
					return nil, fmt.Errorf("notify[%d]: unknown key %q", i, k)
				}
			}
			steps = append(steps, s)
		}
		return steps, ValidateSteps(steps)
	default:
		return nil, fmt.Errorf("notify: want a list of {via, to} steps")
	}
}

// ValidateSteps checks the parse-time rules of a route. A step names an
// explicit address or room: the tokens recipients, admins, and contact of
// an earlier version are an error, because each person of an item gets the
// alert by their own order.
func ValidateSteps(steps []Step) error {
	if len(steps) > maxSteps {
		return fmt.Errorf("notify: at most %d steps", maxSteps)
	}
	for i, s := range steps {
		if s.Via == "" {
			return fmt.Errorf("notify[%d].via is required", i)
		}
		if !viaRe.MatchString(s.Via) {
			return fmt.Errorf("notify[%d].via %q: want email or a connector name", i, s.Via)
		}
		to := strings.TrimSpace(s.To)
		if s.Via != ViaEmail {
			if to == "" {
				return fmt.Errorf("notify[%d].to is required for connector %q", i, s.Via)
			}
			continue
		}
		switch strings.ToLower(to) {
		case "":
			return fmt.Errorf("notify[%d].to is required: an address, because each person of the item gets the alert by their own order", i)
		case "recipients", "admins", "contact":
			return fmt.Errorf("notify[%d].to %q: the token is removed; each person of the item gets the alert by their own order (trebi notify person)", i, s.To)
		}
		if !isAddress(to) {
			return fmt.Errorf("notify[%d].to %q: want an address", i, s.To)
		}
	}
	return nil
}

func layerStates(chain []layerValues) []layerState {
	out := make([]layerState, len(chain))
	for i, l := range chain {
		out[i] = layerState{l.layer, l.v.Alerts}
	}
	return out
}

// kindIn decides one kind: the first layer of the chain that names the kind
// or its group wins; with none, the kind has its default level. An unknown
// kind has no group and is message from default.
func kindIn(chain []layerState, kind string) KindState {
	spec, group, known := KindOf(kind)
	st := KindState{Kind: kind, Group: group, Level: LevelMessage, Source: LayerDefault}
	if known {
		st.Level = spec.defaultLevel()
	}
	for _, l := range chain {
		if lvl, ok := l.alerts.LevelOf(kind); ok {
			st.Level, st.Source = lvl, l.layer
			break
		}
	}
	return st
}

// resolveKinds decides each catalog kind, in catalog order.
func resolveKinds(chain []layerState) []KindState {
	out := make([]KindState, 0, len(groupCatalog)*8)
	for _, g := range groupCatalog {
		for _, k := range g.Kinds {
			out = append(out, kindIn(chain, k.Kind))
		}
	}
	return out
}

func isAddress(s string) bool {
	a, err := mail.ParseAddress(s)
	return err == nil && strings.EqualFold(a.Address, s)
}
