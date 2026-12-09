package notify

import (
	"fmt"
	"maps"
	"slices"
	"strconv"
	"strings"

	"gopkg.in/yaml.v3"
)

// Level is how much of an alert reaches the user.
type Level string

const (
	// LevelMessage shows the alert in the inbox and sends it by the route.
	LevelMessage Level = "message"
	// LevelInbox shows the alert in the inbox only.
	LevelInbox Level = "inbox"
	// LevelOff shows nothing; Trebi keeps one closed item for the record.
	LevelOff Level = "off"
)

// rank orders the levels: off < inbox < message.
func (l Level) rank() int {
	switch l {
	case LevelMessage:
		return 2
	case LevelInbox:
		return 1
	}
	return 0
}

// Levels holds the level lists of one layer. Each list names groups and kinds.
// The key on means message.
type Levels struct {
	On    []string `yaml:"on,omitempty" json:"on,omitempty"`
	Inbox []string `yaml:"inbox,omitempty" json:"inbox,omitempty"`
	Off   []string `yaml:"off,omitempty" json:"off,omitempty"`
}

// Empty reports whether no list holds a name.
func (l Levels) Empty() bool { return len(l.On) == 0 && len(l.Inbox) == 0 && len(l.Off) == 0 }

// LevelOf returns the level that this layer gives to kind. A kind entry beats
// a group entry. A locked kind never goes off, and a kind that sends no
// message never goes above inbox. ok is false when the layer names neither
// the kind nor its group.
func (l Levels) LevelOf(kind string) (Level, bool) {
	spec, group, known := KindOf(kind)
	if !known {
		return "", false
	}
	lvl, ok := l.level(kind)
	if !ok {
		if lvl, ok = l.level(string(group)); !ok {
			return "", false
		}
	}
	if lvl == LevelOff && spec.Locked {
		lvl = LevelInbox
	}
	if lvl == LevelMessage && spec.NoMessage {
		lvl = LevelInbox
	}
	return lvl, true
}

// Validate checks the names, the repeats, and the locked kinds.
func (l Levels) Validate() error {
	_, err := parseLevelLists(l.generic())
	return err
}

// level reads the level of a name in these lists.
func (l Levels) level(name string) (Level, bool) {
	switch {
	case has(l.Off, name):
		return LevelOff, true
	case has(l.Inbox, name):
		return LevelInbox, true
	case has(l.On, name):
		return LevelMessage, true
	}
	return "", false
}

func (l Levels) generic() map[string]any {
	m := map[string]any{}
	for key, names := range map[string][]string{"on": l.On, "inbox": l.Inbox, "off": l.Off} {
		if names == nil {
			continue
		}
		list := make([]any, len(names))
		for i, n := range names {
			list[i] = n
		}
		m[key] = list
	}
	return m
}

// Alerts is the alerts key of one layer (trebi.yaml, AGENT.md, JOB.md). To
// lists who gets the email of an alert. The level lists set what each group
// or kind does in the layer.
type Alerts struct {
	To     []string `yaml:"to,omitempty" json:"to,omitempty"`
	Levels `yaml:",inline"`
}

// Empty reports whether the layer holds no entry.
func (a Alerts) Empty() bool { return len(a.To) == 0 && a.Levels.Empty() }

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
		key   string
		names []string
	}{{"on", a.On}, {"inbox", a.Inbox}, {"off", a.Off}} {
		if len(p.names) > 0 {
			parts = append(parts, p.key+": ["+strings.Join(p.names, ", ")+"]")
		}
	}
	return "{" + strings.Join(parts, ", ") + "}"
}

// ParseAlerts decodes and validates an alerts value. It takes a YAML node,
// an Alerts, or a generic map from JSON or YAML. Nil and a YAML null are not
// set. An empty map is set and empty.
func ParseAlerts(v any) (a Alerts, set bool, err error) {
	return parseAlerts(v, true)
}

// ParseLevels decodes the global alerts value. It takes the same inputs as
// ParseAlerts and refuses to.
func ParseLevels(v any) (Levels, bool, error) {
	if l, ok := v.(Levels); ok {
		v = l.generic()
	}
	a, set, err := parseAlerts(v, false)
	return a.Levels, set, err
}

// has reports whether the list names the item; case does not matter.
func has(list []string, name string) bool {
	return slices.ContainsFunc(list, func(s string) bool { return strings.EqualFold(s, name) })
}

func parseAlerts(v any, allowTo bool) (a Alerts, set bool, err error) {
	switch t := v.(type) {
	case nil:
		return Alerts{}, false, nil
	case yaml.Node:
		return parseAlerts(&t, allowTo)
	case *yaml.Node:
		if t == nil || t.Kind == 0 {
			return Alerts{}, false, nil
		}
		var raw any
		if err := t.Decode(&raw); err != nil {
			return Alerts{}, false, fmt.Errorf("alerts: %w", err)
		}
		return parseAlerts(raw, allowTo)
	case Alerts:
		return parseAlerts(t.generic(), allowTo)
	case *Alerts:
		if t == nil {
			return Alerts{}, false, nil
		}
		return parseAlerts(t.generic(), allowTo)
	case map[string]any:
		return parseAlertsMap(t, allowTo)
	default:
		return Alerts{}, false, fmt.Errorf("alerts: want a map with to, on, inbox, and off")
	}
}

// generic is the map form of a, so one parser checks every input.
func (a Alerts) generic() map[string]any {
	m := a.Levels.generic()
	if a.To != nil {
		m["to"] = a.To
	}
	return m
}

func parseAlertsMap(m map[string]any, allowTo bool) (Alerts, bool, error) {
	var a Alerts
	if to, ok := m["to"]; ok {
		if !allowTo {
			return Alerts{}, false, fmt.Errorf("alerts.to: set recipients on each workspace")
		}
		var err error
		if a.To, err = parseTo(to); err != nil {
			return Alerts{}, false, err
		}
		m = maps.Clone(m)
		delete(m, "to")
	}
	l, err := parseLevelLists(m)
	if err != nil {
		return Alerts{}, false, err
	}
	a.Levels = l
	return a, true, nil
}

// parseLevelLists reads the on, inbox, and off lists of m, and checks that no
// name sits in two lists.
func parseLevelLists(m map[string]any) (Levels, error) {
	var l Levels
	for _, key := range slices.Sorted(maps.Keys(m)) {
		var err error
		switch key {
		case "on":
			l.On, err = parseNameList(key, m[key])
		case "inbox":
			l.Inbox, err = parseNameList(key, m[key])
		case "off":
			l.Off, err = parseNameList(key, m[key])
		default:
			err = fmt.Errorf("alerts: unknown key %q; use to, on, inbox, off", key)
		}
		if err != nil {
			return Levels{}, err
		}
	}
	lists := []struct {
		key   string
		names []string
	}{{"on", l.On}, {"inbox", l.Inbox}, {"off", l.Off}}
	for i, p := range lists {
		for _, q := range lists[i+1:] {
			for _, n := range p.names {
				if slices.Contains(q.names, n) {
					return Levels{}, fmt.Errorf("alerts: %q is in both %s and %s", n, p.key, q.key)
				}
			}
		}
	}
	return l, nil
}

// parseNameList reads a list of group and kind names, folds case, and drops
// repeats. A locked kind cannot be in the off list.
func parseNameList(key string, v any) ([]string, error) {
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
				return nil, fmt.Errorf("alerts.%s: want a list of group or kind names", key)
			}
			items = append(items, s)
		}
	default:
		return nil, fmt.Errorf("alerts.%s: want a list of group or kind names", key)
	}
	var out []string
	for _, s := range items {
		name := strings.ToLower(strings.TrimSpace(s))
		_, isGroup := ParseGroup(name)
		spec, _, isKind := KindOf(name)
		switch {
		case !isGroup && !isKind:
			return nil, fmt.Errorf("alerts.%s: unknown name %q; use a group (%s) or an alert kind", key, s, groupNames())
		case key == "off" && isKind && spec.Locked:
			return nil, fmt.Errorf("alerts.off: %q needs a person; use inbox", name)
		}
		if !slices.Contains(out, name) {
			out = append(out, name)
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
