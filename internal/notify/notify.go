// Package notify owns the notification route model and its resolver (plan
// 2026-09-28 Part C). A route is an ordered list of steps. Alert delivery
// tries the steps in order and stops at the first sent message.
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

// Step is one route entry. Via is "email" or a connector name. To is an email
// address, the token "recipients", the token "admins", or a channel ref.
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

// Via and To tokens.
const (
	ViaEmail = "email"
	// TokenRecipients stands for the alerts.to list of the scope.
	TokenRecipients = "recipients"
	TokenAdmins     = "admins"
	maxSteps        = 8
	ProblemEmail    = "email_off"
	ProblemNoAddr   = "no_contact"
	ProblemNoConn   = "unknown_connector"
	ProblemNoChan   = "no_channel"
	ProblemDown     = "channel_down"
	ProblemScope    = "not_in_scope"
)

var viaRe = regexp.MustCompile(`^(email|[a-z0-9][a-z0-9-]{0,39})$`)

// Resolved is a route after inheritance, with each email step expanded to
// addresses.
type Resolved struct {
	Steps  []ResolvedStep `json:"steps"`
	Source Layer          `json:"source,omitempty"`
	// Recipients are the addresses that the recipients token stands for:
	// the first alerts.to of the layers, else the admins.
	Recipients       []string `json:"recipients"`
	RecipientsSource Layer    `json:"recipients_source"`
	// Admins are the addresses that the admins token stands for in the scope.
	Admins []string `json:"admins"`
	// Alerts is the state of each group in the scope.
	Alerts []GroupState `json:"alerts"`
	// Muted is true when Scope.Kind names a kind whose group is off. A scope
	// with no workspace is muted when the group is off in every workspace of
	// the fan-out.
	Muted      bool  `json:"muted,omitempty"`
	MutedBy    Layer `json:"muted_by,omitempty"`
	MutedGroup Group `json:"muted_group,omitempty"`
}

// GroupState is the resolved state of one group and the layer that decides it.
// Source is default when no layer names the group.
type GroupState struct {
	Group  Group `json:"group"`
	On     bool  `json:"on"`
	Source Layer `json:"source"`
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
// Workspaces is the fan-out set of a scope with no WorkspaceID: its admins
// are the admins of each workspace in the set. Kind is the alert kind; with
// it, Resolved says whether the group of the kind is off.
type Scope struct {
	WorkspaceID, Agent, Job, Kind string
	Workspaces                    []string
}

// LayerValues is what one layer holds. RouteSet is true when the layer holds
// a notify key, also when the list is empty. Alerts is the alerts key and
// AlertsSet is true when the layer holds it. Owner is the owner agent of a
// job layer. Agent is true when the job layer is an agent file: an agent run
// names the agent itself. Admins is set by the workspace layer only.
type LayerValues struct {
	Route     []Step
	RouteSet  bool
	Alerts    Alerts
	AlertsSet bool
	Owner     string
	Agent     bool
	Admins    []string
}

// Layers reads the route, the recipients, and the group switches of each
// layer. The daemon control plane implements it.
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

// DefaultRoute is the route when no layer sets one: email to the recipients.
func DefaultRoute() []Step { return []Step{{Via: ViaEmail, To: TokenRecipients}} }

// Resolve returns the route of sc. The first layer that sets notify wins, in
// the order job, owner agent, workspace, global. The recipients (alerts.to)
// follow the same order on their own. When no layer sets them, they are the
// admins: those of the workspace, or those of each workspace of
// sc.Workspaces for an alert with no workspace. Each group follows the order
// job, owner agent, workspace; the first layer that names it decides.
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

// resolve applies the layers. A non-nil frozen route replaces the inherited
// route, and Source is then empty.
func (r *Resolver) resolve(ctx context.Context, sc Scope, frozen []Step) Resolved {
	var (
		route            []Step
		routeSet         bool
		source           Layer
		recipients       []string
		recipientsSource Layer
		chain            []layerState
	)
	take := func(layer Layer, v LayerValues) {
		if layer == LayerJob && v.Agent {
			layer = LayerAgent
		}
		if v.RouteSet && !routeSet {
			route, routeSet, source = v.Route, true, layer
		}
		if len(v.Alerts.To) > 0 && recipients == nil {
			recipients, recipientsSource = v.Alerts.To, layer
		}
		if layer != LayerGlobal {
			chain = append(chain, layerState{layer, v.Alerts})
		}
	}
	agent := sc.Agent
	if sc.WorkspaceID != "" && sc.Job != "" {
		v := r.layers.JobLayer(ctx, sc.WorkspaceID, sc.Job)
		take(LayerJob, v)
		if agent == "" {
			agent = v.Owner
		}
	}
	if sc.WorkspaceID != "" && agent != "" {
		take(LayerAgent, r.layers.AgentLayer(ctx, sc.WorkspaceID, agent))
	}
	var admins []string
	mutedAll := false
	if sc.WorkspaceID != "" {
		v := r.layers.WorkspaceLayer(ctx, sc.WorkspaceID)
		take(LayerWorkspace, v)
		admins = dedupAddrs(v.Admins)
	} else {
		admins, mutedAll = r.fanOutAdmins(ctx, sc)
	}
	take(LayerGlobal, r.layers.Global())
	switch {
	case frozen != nil:
		route, source = frozen, ""
	case !routeSet:
		route, source = DefaultRoute(), LayerDefault
	}
	if recipientsSource == "" {
		recipientsSource = LayerDefault
	}
	recipients = expandRecipients(recipients, admins)
	out := Resolved{
		Steps: make([]ResolvedStep, 0, len(route)), Source: source,
		Recipients: recipients, RecipientsSource: recipientsSource, Admins: admins,
		Alerts: resolveGroups(chain),
	}
	for _, s := range route {
		out.Steps = append(out.Steps, r.expand(s, sc.WorkspaceID, recipients, admins))
	}
	if g, ok := GroupOf(sc.Kind); ok {
		for _, st := range out.Alerts {
			if st.Group == g && !st.On {
				out.Muted, out.MutedBy, out.MutedGroup = true, st.Source, g
			}
		}
		if mutedAll {
			out.Muted, out.MutedBy, out.MutedGroup = true, LayerWorkspace, g
		}
	}
	return out
}

// fanOutAdmins merges the admins of the workspaces in sc.Workspaces. A
// workspace that turned off the group of sc.Kind adds no admin. muted is true
// when that holds for every workspace of a non-empty set.
func (r *Resolver) fanOutAdmins(ctx context.Context, sc Scope) (admins []string, muted bool) {
	g, grouped := GroupOf(sc.Kind)
	skipped := 0
	for _, id := range sc.Workspaces {
		v := r.layers.WorkspaceLayer(ctx, id)
		if on, ok := v.Alerts.Decide(g); grouped && ok && !on {
			skipped++
			continue
		}
		admins = append(admins, v.Admins...)
	}
	return dedupAddrs(admins), skipped > 0 && skipped == len(sc.Workspaces)
}

// layerState is the alerts value of one layer in the chain, job first.
type layerState struct {
	layer  Layer
	alerts Alerts
}

func (r *Resolver) expand(s Step, workspaceID string, recipients, admins []string) ResolvedStep {
	rs := ResolvedStep{Step: s, Targets: []string{}}
	if s.Via == ViaEmail {
		switch strings.ToLower(strings.TrimSpace(s.To)) {
		case "", TokenRecipients:
			rs.Targets = append(rs.Targets, recipients...)
		case TokenAdmins:
			rs.Targets = append(rs.Targets, admins...)
		default:
			rs.Targets = append(rs.Targets, strings.ToLower(strings.TrimSpace(s.To)))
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

// ValidateSteps checks the parse-time rules of a route.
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
		if to == "" || strings.EqualFold(to, TokenRecipients) || strings.EqualFold(to, TokenAdmins) {
			continue
		}
		if strings.EqualFold(to, "contact") {
			return fmt.Errorf("notify[%d].to %q: renamed to %s", i, s.To, TokenRecipients)
		}
		if !isAddress(to) {
			return fmt.Errorf("notify[%d].to %q: want an address, recipients, or admins", i, s.To)
		}
	}
	return nil
}

// resolveGroups decides each group: the first layer of the chain that names
// it wins; with none, the group is on.
func resolveGroups(chain []layerState) []GroupState {
	out := make([]GroupState, 0, len(groupCatalog))
	for _, spec := range groupCatalog {
		st := GroupState{Group: spec.Group, On: true, Source: LayerDefault}
		for _, l := range chain {
			if on, ok := l.alerts.Decide(spec.Group); ok {
				st.On, st.Source = on, l.layer
				break
			}
		}
		out = append(out, st)
	}
	return out
}

func isAddress(s string) bool {
	a, err := mail.ParseAddress(s)
	return err == nil && strings.EqualFold(a.Address, s)
}

// expandRecipients replaces the admins token with the admin addresses, folds
// case, and drops repeats. A nil list stands for the admins.
func expandRecipients(to, admins []string) []string {
	if to == nil {
		to = []string{TokenAdmins}
	}
	var all []string
	for _, c := range to {
		if strings.EqualFold(strings.TrimSpace(c), TokenAdmins) {
			all = append(all, admins...)
			continue
		}
		all = append(all, c)
	}
	return dedupAddrs(all)
}

// dedupAddrs trims and lowercases the addresses and keeps the first of each.
func dedupAddrs(in []string) []string {
	out := []string{}
	for _, a := range in {
		a = strings.ToLower(strings.TrimSpace(a))
		if a != "" && !slices.Contains(out, a) {
			out = append(out, a)
		}
	}
	return out
}
