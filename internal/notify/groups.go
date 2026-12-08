package notify

import "strings"

// Group is one closed alert group. A layer turns a group on or off for all
// its kinds.
type Group string

const (
	GroupFailures Group = "failures"
	GroupWaiting  Group = "waiting"
	GroupHealth   Group = "health"
	GroupUsage    Group = "usage"
	GroupUpdates  Group = "updates"
	GroupEmail    Group = "email"
)

// GroupSpec is one row of the group catalog.
type GroupSpec struct {
	Group       Group    `json:"group"`
	Label       string   `json:"label"`
	Description string   `json:"description"`
	Kinds       []string `json:"kinds"`
}

// groupCatalog lists the groups in display order. The kinds are alert kind
// names; a test in internal/alerts checks them against the kind registry.
var groupCatalog = []GroupSpec{ //nolint:gochecknoglobals // static table, never mutated
	{GroupFailures, "Failures", "A run fails, stops, or cannot send a message.", []string{
		"run_failed", "resume_exhausted", "run_stuck", "job_stalled", "skip_blocked", "send_failed", "artifact_missing", "request_delivery_failed",
	}},
	{GroupWaiting, "Waiting for you", "Approvals, questions, and messages to new people.", []string{
		"waiting", "agent_escalation", "agent_proposal", "request", "request_reminder", "route_wait", "artifact_access", "skill_created", "send_held", "tool_needed", "tools_found",
	}},
	{GroupHealth, "Health", "A connection or an AI login stops working, or a setting is broken.", []string{
		"auth_missing", "connector_unhealthy", "connector_auth_required", "secret_source_locked", "memory_invalid", "actions_invalid", "trigger_flood", "chain_limited", "machine_down",
	}},
	{GroupUsage, "Usage and budget", "An AI plan is near its limit, or an agent spent its budget.", []string{
		"usage_warning", "limit_exceeded", "budget_exceeded", "harness_paused", "harness_backup", "pause_ended",
	}},
	{GroupUpdates, "Updates", "A connection or a tool has a new version, or an update failed.", []string{
		"connector_update_available", "harness_update_failed", "connector_subscription_failed", "connector_subscription_action", "tool_changed",
	}},
	{GroupEmail, "Email held", "Trebi held mail from a new sender for your review.", []string{
		"email_held", "email_recipient_refused",
	}},
}

// Groups returns the six groups in display order.
func Groups() []GroupSpec {
	out := make([]GroupSpec, len(groupCatalog))
	for i, g := range groupCatalog {
		g.Kinds = append([]string(nil), g.Kinds...)
		out[i] = g
	}
	return out
}

// GroupOf returns the group of an alert kind.
func GroupOf(kind string) (Group, bool) {
	for _, g := range groupCatalog {
		for _, k := range g.Kinds {
			if k == kind {
				return g.Group, true
			}
		}
	}
	return "", false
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
