package notify

import (
	"fmt"
	"maps"
	"slices"
	"strconv"
	"strings"

	"gopkg.in/yaml.v3"
)

// Alerts is the alerts key of one layer (trebi.yaml, AGENT.md, JOB.md). To
// lists who gets the email of an alert. Off and On turn alert groups off and
// on for the layer.
type Alerts struct {
	To  []string `yaml:"to,omitempty" json:"to,omitempty"`
	Off []Group  `yaml:"off,omitempty" json:"off,omitempty"`
	On  []Group  `yaml:"on,omitempty" json:"on,omitempty"`
}

// Empty reports whether the layer holds no entry.
func (a Alerts) Empty() bool { return len(a.To) == 0 && len(a.Off) == 0 && len(a.On) == 0 }

// Decide reports the state that the layer gives to g. ok is false when the
// layer does not name g.
func (a Alerts) Decide(g Group) (on, ok bool) {
	switch {
	case slices.Contains(a.Off, g):
		return false, true
	case slices.Contains(a.On, g):
		return true, true
	}
	return false, false
}

// Text is the flow text of the key, for the file writers.
func (a Alerts) Text() string {
	var parts []string
	if len(a.To) > 0 {
		to := make([]string, len(a.To))
		for i, s := range a.To {
			to[i] = strconv.Quote(s)
		}
		parts = append(parts, "to: ["+strings.Join(to, ", ")+"]")
	}
	for _, p := range []struct {
		key    string
		groups []Group
	}{{"off", a.Off}, {"on", a.On}} {
		if len(p.groups) == 0 {
			continue
		}
		names := make([]string, len(p.groups))
		for i, g := range p.groups {
			names[i] = string(g)
		}
		parts = append(parts, p.key+": ["+strings.Join(names, ", ")+"]")
	}
	return "{" + strings.Join(parts, ", ") + "}"
}

// ParseAlerts decodes and validates an alerts value. It takes a YAML node,
// an Alerts, or a generic map from JSON or YAML. Nil and a YAML null are not
// set. An empty map is set and empty.
func ParseAlerts(v any) (a Alerts, set bool, err error) {
	switch t := v.(type) {
	case nil:
		return Alerts{}, false, nil
	case yaml.Node:
		return ParseAlerts(&t)
	case *yaml.Node:
		if t == nil || t.Kind == 0 {
			return Alerts{}, false, nil
		}
		var raw any
		if err := t.Decode(&raw); err != nil {
			return Alerts{}, false, fmt.Errorf("alerts: %w", err)
		}
		return ParseAlerts(raw)
	case Alerts:
		return ParseAlerts(t.generic())
	case *Alerts:
		if t == nil {
			return Alerts{}, false, nil
		}
		return ParseAlerts(t.generic())
	case map[string]any:
		return parseAlertsMap(t)
	default:
		return Alerts{}, false, fmt.Errorf("alerts: want a map with to, off, and on")
	}
}

// generic is the map form of a, so one parser checks every input.
func (a Alerts) generic() map[string]any {
	m := map[string]any{}
	if a.To != nil {
		m["to"] = a.To
	}
	for key, groups := range map[string][]Group{"off": a.Off, "on": a.On} {
		if groups == nil {
			continue
		}
		list := make([]any, len(groups))
		for i, g := range groups {
			list[i] = string(g)
		}
		m[key] = list
	}
	return m
}

func parseAlertsMap(m map[string]any) (Alerts, bool, error) {
	var a Alerts
	for _, key := range slices.Sorted(maps.Keys(m)) {
		val := m[key]
		var err error
		switch key {
		case "to":
			a.To, err = parseTo(val)
		case "off":
			a.Off, err = parseGroupList("off", val)
		case "on":
			a.On, err = parseGroupList("on", val)
		default:
			err = fmt.Errorf("alerts: unknown key %q; use to, off, on", key)
		}
		if err != nil {
			return Alerts{}, false, err
		}
	}
	for _, g := range a.Off {
		if slices.Contains(a.On, g) {
			return Alerts{}, false, fmt.Errorf("alerts: group %q is in both off and on", g)
		}
	}
	return a, true, nil
}

// parseGroupList reads a list of group names, folds case, and drops repeats.
func parseGroupList(key string, v any) ([]Group, error) {
	var items []string
	switch t := v.(type) {
	case nil:
		return nil, nil
	case []string:
		items = t
	case []any:
		for _, item := range t {
			s, ok := item.(string)
			if !ok {
				return nil, fmt.Errorf("alerts.%s: want a list of group names", key)
			}
			items = append(items, s)
		}
	default:
		return nil, fmt.Errorf("alerts.%s: want a list of group names", key)
	}
	var out []Group
	for _, s := range items {
		g, ok := ParseGroup(s)
		if !ok {
			return nil, fmt.Errorf("alerts.%s: unknown group %q; use %s", key, s, groupNames())
		}
		if !slices.Contains(out, g) {
			out = append(out, g)
		}
	}
	return out, nil
}

// parseTo reads the to value: one string or a list. Each item is an address
// or the token admins.
func parseTo(v any) ([]string, error) {
	var items []string
	switch t := v.(type) {
	case nil:
		return nil, nil
	case string:
		items = []string{t}
	case []string:
		items = t
	case []any:
		for _, item := range t {
			s, ok := item.(string)
			if !ok {
				return nil, fmt.Errorf("alerts.to: want an address or a list of addresses")
			}
			items = append(items, s)
		}
	default:
		return nil, fmt.Errorf("alerts.to: want an address or a list of addresses")
	}
	out := make([]string, 0, len(items))
	for i, s := range items {
		s = strings.TrimSpace(s)
		switch {
		case strings.EqualFold(s, TokenAdmins):
			out = append(out, TokenAdmins)
		case isAddress(s):
			out = append(out, strings.ToLower(s))
		default:
			return nil, fmt.Errorf("alerts.to[%d] %q: want an address or admins", i, s)
		}
	}
	return out, nil
}
