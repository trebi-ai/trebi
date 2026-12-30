package notify

import (
	"slices"
	"strings"
)

// Group is one closed alert group. A layer sets the level of a group for all
// its kinds.
type Group string

const (
	GroupFailures Group = "failures"
	GroupNeedsYou Group = "needs_you"
	GroupHealth   Group = "health"
	GroupUsage    Group = "usage"
	GroupUpdates  Group = "updates"
	GroupEmail    Group = "email"
	GroupApps     Group = "apps"
	GroupJobs     Group = "jobs"
)

// AdminOnly reports whether only admins get the group: a member has no part
// in failures, health, usage, or updates.
func (g Group) AdminOnly() bool {
	return g == GroupFailures || g == GroupHealth || g == GroupUsage || g == GroupUpdates
}

// KindSpec is one alert kind of the catalog. Locked kinds need a person, so
// their level is never off. A NoMessage kind never sends a message. A
// DefaultOff kind shows nothing until a layer names it.
type KindSpec struct {
	Kind       string `json:"kind"`
	Label      string `json:"label"`
	Locked     bool   `json:"locked,omitempty"`
	NoMessage  bool   `json:"no_message,omitempty"`
	DefaultOff bool   `json:"default_off,omitempty"`
	Today      int    `json:"today"`
	LastTitle  string `json:"last_title,omitempty"`
}

// defaultLevel is the level of the kind when no layer names it.
func (k KindSpec) defaultLevel() Level {
	switch {
	case k.DefaultOff:
		return LevelOff
	case k.NoMessage:
		return LevelInbox
	}
	return LevelMessage
}

// KindStat is the live numbers of one kind.
type KindStat struct {
	Today     int
	LastTitle string
}

// GroupSpec is one row of the group catalog.
type GroupSpec struct {
	Group       Group      `json:"group"`
	Label       string     `json:"label"`
	Description string     `json:"description"`
	Kinds       []KindSpec `json:"kinds"`
	// DefaultMode is how the items reach a person who set no mode.
	DefaultMode GroupMode `json:"default_mode"`
}

// groupCatalog lists the groups in display order. The kinds are alert kind
// names; a test in internal/alerts checks them against the kind registry.
var groupCatalog = []GroupSpec{ //nolint:gochecknoglobals // static table, never mutated
	{GroupFailures, "Failures", "A run fails, stops, or cannot send a message.", []KindSpec{
		plainKind("run_failed", "A run fails"),
		plainKind("app_schedule_failed", "A schedule of an app fails"),
		plainKind("resume_exhausted", "A run cannot continue after a restart"),
		plainKind("run_stuck", "A run takes much longer than usual"),
		plainKind("job_stalled", "A job's last runs do not finish"),
		plainKind("skip_blocked", "A job skips runs because one run does not end"),
		plainKind("send_failed", "Trebi cannot send a message"),
		plainKind("artifact_missing", "A run does not save its report"),
		plainKind("request_delivery_failed", "An answer cannot reach its job"),
	}, ModeNow},
	{GroupNeedsYou, "Waiting for you", "Approvals, questions, and messages to new people.", []KindSpec{
		lockedKind("waiting", "A run waits for your approval"),
		plainKind("agent_escalation", "An agent asks for help"),
		lockedKind("agent_proposal", "An agent proposes a change"),
		lockedKind("request", "A job asks you a question"),
		lockedKind("question", "A job asks a person a question in a chat"),
		plainKind("request_reminder", "A reminder of a request"),
		lockedKind("route_wait", "A message waits for you to choose where it goes"),
		lockedKind("artifact_access", "A report asks to use a connection"),
		lockedKind("app_approval", "An agent wants to start or share an app"),
		plainKind("skill_created", "An agent makes a new skill"),
		lockedKind("send_held", "A message to a new person waits for you"),
		lockedKind("tool_needed", "A job needs a tool"),
		lockedKind("phone_pair", "A phone asks to pair"),
	}, ModeNow},
	{GroupHealth, "Health", "A connection or an AI login stops working, or a setting is broken.", []KindSpec{
		plainKind("auth_missing", "An AI app needs a login"),
		plainKind("connector_unhealthy", "A connection stops working"),
		plainKind("connector_auth_required", "A connection needs a login"),
		plainKind("secret_source_locked", "A secret store is locked"),
		plainKind("memory_invalid", "An agent's memory has an error"),
		plainKind("actions_invalid", "The actions of a connection have an error"),
		plainKind("trigger_flood", "A job gets too many events"),
		plainKind("chain_limited", "A chain of jobs reaches its limit"),
		plainKind("machine_down", "A machine stops answering"),
		plainKind("workspace_taken", "A workspace moves to another machine"),
		plainKind("template_job_removed", "A template removes a job that an agent uses"),
		plainKind("mcp_login", "An MCP server needs a login"),
		{Kind: "tools_review", Label: "Trebi asks what runs use from this machine", NoMessage: true},
		{Kind: "doctor", Label: "Trebi finds a problem in its setup", NoMessage: true},
	}, ModeNow},
	{GroupUsage, "Usage and budget", "An AI plan is near its limit, or an agent spent its budget.", []KindSpec{
		plainKind("usage_warning", "An AI plan is near its limit"),
		plainKind("limit_exceeded", "An AI plan reaches its limit"),
		plainKind("budget_exceeded", "An agent spends its budget"),
		plainKind("harness_paused", "Trebi pauses an AI near its limit"),
		plainKind("harness_backup", "Jobs move to a backup AI"),
		{Kind: "pause_ended", Label: "A pause ends", DefaultOff: true},
	}, ModeNow},
	{GroupUpdates, "Updates", "A connection or a tool has a new version, or an update failed.", []KindSpec{
		plainKind("connector_update_available", "A connection has a new version"),
		plainKind("template_update_available", "A template has a new version"),
		plainKind("harness_update_failed", "An AI app update fails"),
		plainKind("connector_subscription_failed", "A connection cannot watch for events"),
		plainKind("connector_subscription_action", "A connection needs you to finish a watch"),
		plainKind("tool_changed", "A tool on this machine changes"),
	}, ModeNow},
	{GroupEmail, "Email held", "Trebi held mail from a new sender for your review.", []KindSpec{
		lockedKind("email_held", "Trebi holds mail from a new sender"),
		plainKind("email_recipient_refused", "Trebi refuses to send to an address"),
	}, ModeNow},
	{GroupApps, "Apps", "An app tells you something, has many errors, or has something to look at.", []KindSpec{
		plainKind("app_notice", "An app tells you something"),
		plainKind("app_errors", "An app has many errors"),
		plainKind("app_review", "The security review of an app finds something"),
	}, ModeNow},
	{GroupJobs, "News from jobs", "A job tells you something that needs no answer.", []KindSpec{
		plainKind("job_notice", "A job tells you something"),
	}, ModeDaily},
}

// GroupsWith returns a copy of the catalog with the stats filled in.
func GroupsWith(stats map[string]KindStat) []GroupSpec {
	out := make([]GroupSpec, len(groupCatalog))
	for i, g := range groupCatalog {
		g.Kinds = slices.Clone(g.Kinds)
		for j, k := range g.Kinds {
			st := stats[k.Kind]
			g.Kinds[j].Today, g.Kinds[j].LastTitle = st.Today, st.LastTitle
		}
		out[i] = g
	}
	return out
}

// KindOf looks up one kind of the catalog and returns its group.
func KindOf(kind string) (KindSpec, Group, bool) {
	for _, g := range groupCatalog {
		for _, k := range g.Kinds {
			if k.Kind == kind {
				return k, g.Group, true
			}
		}
	}
	return KindSpec{}, "", false
}

// GroupOf returns the group of an alert kind.
func GroupOf(kind string) (Group, bool) {
	_, g, ok := KindOf(kind)
	return g, ok
}

// ParseGroup reads a group name; case does not matter.
func ParseGroup(s string) (Group, bool) {
	g := Group(strings.ToLower(strings.TrimSpace(s)))
	for _, spec := range groupCatalog {
		if spec.Group == g {
			return g, true
		}
	}
	return "", false
}

// groupNames is the list for error text.
func groupNames() string {
	names := make([]string, len(groupCatalog))
	for i, g := range groupCatalog {
		names[i] = string(g.Group)
	}
	return strings.Join(names, ", ")
}

// Preset is a named set of levels that the user can start from.
type Preset struct {
	Preset string `json:"preset"`
	Label  string `json:"label"`
	Alerts Levels `json:"alerts"`
}

// Presets lists the presets in display order.
func Presets() []Preset {
	return []Preset{
		{"everything", "Everything", Levels{}},
		{"matters", "Only what matters", Levels{
			Inbox: []string{
				"usage_warning", "harness_paused", "harness_backup", "connector_update_available",
				"connector_subscription_action", "tool_changed", "skill_created", "agent_proposal",
			},
			Off: []string{"pause_ended"},
		}},
	}
}

func plainKind(name, label string) KindSpec { return KindSpec{Kind: name, Label: label} }

func lockedKind(name, label string) KindSpec { return KindSpec{Kind: name, Label: label, Locked: true} }
