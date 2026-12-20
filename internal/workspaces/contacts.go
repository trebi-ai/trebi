package workspaces

import (
	"cmp"
	"context"
	"database/sql"
	"errors"
	"fmt"
	"slices"
	"sort"
	"strings"

	"github.com/trebi-ai/trebi/internal/assistant/wire"
	"github.com/trebi-ai/trebi/internal/audience"
	"github.com/trebi-ai/trebi/internal/contacts"
	"github.com/trebi-ai/trebi/internal/job"
)

// SenderKind is the kind of the sender of a message.
type SenderKind string

const (
	// SenderPerson is a person, the mobile app, a remote client, or a call
	// with no actor.
	SenderPerson    SenderKind = "person"
	SenderAssistant SenderKind = "assistant"
	SenderAgent     SenderKind = "agent"
	SenderJob       SenderKind = "job"
)

// Sender names who sends. Agent is the agent that sends, or the owner agent
// of a sending job. Job is the sending job; it is empty for the other kinds.
type Sender struct {
	Kind  SenderKind
	Agent string
	Job   string
}

// agentContacts is what AGENT.md says about who the agent may send to.
type agentContacts struct {
	list  contacts.List
	other contacts.Other
}

// agentLists reads the contacts of each active agent from AGENT.md.
func (s *Service) agentLists(ctx context.Context, ws *Workspace) (map[string]agentContacts, error) {
	rows, err := s.ListJobs(ctx, ws.ID)
	if err != nil {
		return nil, err
	}
	out := make(map[string]agentContacts)
	for _, row := range rows {
		if row.Kind != "agent" || !row.Active || row.Archived() {
			continue
		}
		j, perr := job.ParseFile(row.Path)
		if j == nil {
			if perr != nil {
				s.log.Warn("agent contacts parse failed", "path", row.Path, "error", perr.Error())
			}
			continue
		}
		if perr != nil {
			s.log.Warn("agent contacts invalid", "path", row.Path, "error", perr.Error())
			continue
		}
		out[row.Name] = agentContacts{list: j.ContactList, other: j.ContactsOther}
	}
	return out, nil
}

// assistantList reads the assistant list: the override of trebi.yaml, or the
// default. A list that does not parse falls back to the default.
func (s *Service) assistantList(ctx context.Context, ws *Workspace) (contacts.List, error) {
	ov, _, err := s.AssistantOverride(ctx, ws.ID)
	if err != nil {
		return nil, err
	}
	accept := wire.DefaultAccept
	if ov.Email != nil && len(ov.Email.Accept) > 0 {
		accept = ov.Email.Accept
	}
	list, perr := contacts.Parse(accept)
	if perr == nil {
		perr = list.NoConnection()
	}
	if perr != nil {
		s.log.Warn("assistant accept invalid", "workspace", ws.ID, "error", perr.Error())
		return contacts.Parse(wire.DefaultAccept)
	}
	return list, nil
}

// ContactRules returns the rules of the inbound mail gate. An agent rule is
// its AGENT.md list plus the workspace admins. The assistant reads the
// trebi.yaml override, with the admins as the default.
func (s *Service) ContactRules(ctx context.Context, workspaceID string) (agents map[string]contacts.Rule, assistant contacts.Rule, err error) {
	ws, err := s.Get(ctx, workspaceID)
	if err != nil {
		return nil, contacts.Rule{}, err
	}
	lists, err := s.agentLists(ctx, ws)
	if err != nil {
		return nil, contacts.Rule{}, err
	}
	agents = make(map[string]contacts.Rule, len(lists))
	for name, c := range lists {
		agents[name] = contacts.NewRule(c.list).WithAdmins()
	}
	list, err := s.assistantList(ctx, ws)
	if err != nil {
		return agents, contacts.Rule{}, err
	}
	return agents, contacts.NewRule(list), nil
}

// AgentPeople lists who an item of agent is for: the names of the admins,
// then each other person with at least one id that the contact rule of the
// agent allows. agent is the index name or id of an agent, or of a job: the
// people of a job are those of its owner agent. It returns ErrNotFound for
// an unknown workspace and ErrNoAgent when no active agent matches.
func (s *Service) AgentPeople(ctx context.Context, workspaceID, agent string) ([]string, error) {
	ws, err := s.Get(ctx, workspaceID)
	if errors.Is(err, sql.ErrNoRows) {
		return nil, ErrNotFound
	}
	if err != nil {
		return nil, err
	}
	owner := agent
	if !job.IsAgentName(agent) {
		row, err := s.FindJob(ctx, ws.ID, agent, "")
		if errors.Is(err, sql.ErrNoRows) {
			return nil, ErrNoAgent
		}
		if err != nil {
			return nil, err
		}
		owner = cmp.Or(row.OwnerName, row.Name)
	}
	lists, err := s.agentLists(ctx, ws)
	if err != nil {
		return nil, err
	}
	contactsOf, ok := lists[owner]
	if !ok {
		return nil, ErrNoAgent
	}
	list, err := s.Contacts(ws)
	if err != nil {
		return nil, err
	}
	rule, env := contacts.NewRule(contactsOf.list).WithAdmins(), contacts.Env{Admins: s.Admins(ws), Workspace: list}
	target := func(id string) contacts.Target {
		if e, err := contacts.ParseEntry(id); err == nil && e.Kind == contacts.KindChannel {
			return contacts.Target{Via: e.Via, To: e.Value}
		}
		return contacts.Email(id)
	}
	people := audience.NewPeople(ws.People, nil)
	out := people.AdminNames()
	for _, person := range people.Persons() {
		if !person.Admin() && slices.ContainsFunc(person.IDs, func(id string) bool { return rule.Allows(target(id), env) }) {
			out = append(out, person.Name)
		}
	}
	return out, nil
}

// ContactPolicy returns the send rule of one sender.
//
// A person gets the admins and the workspace contacts. An agent gets its own
// list and the admins. A job gets what its owner agent gets, its own JOB.md
// list, the senders of its email routes, and the workspace contacts. The
// assistant gets its settings list.
//
// An agent or a job asks for a target outside its rule when the agent says
// contacts_other: ask. The assistant and a person never ask: "Send and add
// to contacts" needs an agent.
func (s *Service) ContactPolicy(ctx context.Context, ws *Workspace, sender Sender) (contacts.Policy, error) {
	workspaceKeyword := contacts.List{{Kind: contacts.KindWorkspace}}
	switch sender.Kind {
	case SenderAssistant:
		list, err := s.assistantList(ctx, ws)
		if err != nil {
			return contacts.Policy{}, err
		}
		return contacts.Policy{Rule: contacts.NewRule(list), Other: contacts.OtherBlock}, nil
	case SenderAgent:
		lists, err := s.agentLists(ctx, ws)
		if err != nil {
			return contacts.Policy{}, err
		}
		owner := lists[sender.Agent]
		return contacts.Policy{Rule: contacts.NewRule(owner.list).WithAdmins(), Agent: sender.Agent, Other: owner.other}, nil
	case SenderJob:
		lists, err := s.agentLists(ctx, ws)
		if err != nil {
			return contacts.Policy{}, err
		}
		row, err := s.JobByName(ctx, ws.ID, sender.Job)
		if err != nil {
			return contacts.Policy{}, err
		}
		var own contacts.List
		if j, _ := job.ParseFile(row.Path); j != nil {
			own = j.ContactList
		}
		senders, err := s.JobEmailSenders(ctx, ws.ID, sender.Job)
		if err != nil {
			s.log.Warn("job route senders", "job", sender.Job, "error", err.Error())
		}
		var routed contacts.List
		for _, addr := range senders {
			routed = routed.Add(contacts.Email(addr).Entry())
		}
		owner := lists[sender.Agent]
		rule := contacts.NewRule(owner.list, own, routed, workspaceKeyword).WithAdmins()
		return contacts.Policy{Rule: rule, Agent: sender.Agent, Job: sender.Job, Other: owner.other}, nil
	}
	return contacts.Policy{Rule: contacts.NewRule(workspaceKeyword).WithAdmins(), Other: contacts.OtherBlock}, nil
}

// CheckSend is the gate of every outbound message. It returns the policy of
// the sender and the verdict for the targets.
func (s *Service) CheckSend(ctx context.Context, ws *Workspace, sender Sender, targets []contacts.Target) (contacts.Policy, contacts.Verdict, error) {
	policy, err := s.ContactPolicy(ctx, ws, sender)
	if err != nil {
		return contacts.Policy{}, contacts.Verdict{}, err
	}
	list, err := s.Contacts(ws)
	if err != nil {
		return policy, contacts.Verdict{}, err
	}
	env := contacts.Env{Admins: s.Admins(ws), Workspace: list}
	return policy, policy.Check(targets, env), nil
}

// JobEmailSenders returns the sender addresses in the allowlist of the
// routes of routes/email.yaml that name one job. The job send gate accepts
// them (TREBI-510): an empty list means every sender for the inbound gate,
// so it opens no send address.
func (s *Service) JobEmailSenders(ctx context.Context, workspaceID, name string) ([]string, error) {
	row, err := s.JobByName(ctx, workspaceID, name)
	if err != nil {
		return nil, err
	}
	f, err := s.Routing(ctx, workspaceID, job.EmailConnector)
	if err != nil {
		return nil, err
	}
	seen := map[string]bool{}
	out := make([]string, 0)
	for _, entry := range routeSenders(f, row.Name) {
		entry = strings.ToLower(strings.TrimSpace(entry))
		if entry == "" || !strings.Contains(entry, "@") || seen[entry] {
			continue
		}
		seen[entry] = true
		out = append(out, entry)
	}
	sort.Strings(out)
	return out, nil
}

// OwnerKit returns the owning agent's reusable kit for a job or operator
// definition, with the agent working_dir. An owner agent row that is gone
// or does not parse returns nil.
func (s *Service) OwnerKit(ctx context.Context, workspaceID, name string) *job.KitYAML {
	rows, err := s.ListJobs(ctx, workspaceID)
	if err != nil {
		return nil
	}
	owner := name
	if row, err := s.findRow(rows, name); err == nil {
		owner = row.OwnerName
		if owner == "" && row.Kind == "agent" {
			owner = row.Name
		}
	}
	if owner == "" {
		return nil
	}
	for _, row := range rows {
		if row.Kind == "agent" && row.Name == owner {
			if parsed, err := s.Load(ctx, row); err == nil && parsed != nil {
				return parsed.OwnerKit()
			}
		}
	}
	return nil
}

func (s *Service) findRow(rows []JobRow, name string) (JobRow, error) {
	for _, row := range rows {
		if row.Name == name {
			return row, nil
		}
	}
	return JobRow{}, ErrNotFound
}

// EmailStyle returns the mail style of one sender. The trebi.yaml assistant
// block sets the workspace style; an agent's AGENT.md overrides each field.
func (s *Service) EmailStyle(ctx context.Context, workspaceID, agent string) (job.StyleYAML, error) {
	ov, _, err := s.AssistantOverride(ctx, workspaceID)
	if err != nil {
		return job.StyleYAML{}, err
	}
	var style job.StyleYAML
	if ov.Email != nil && ov.Email.Style != nil {
		if err := ov.Email.Style.Validate(); err != nil {
			return job.StyleYAML{}, fmt.Errorf("trebi.yaml assistant: %w", err)
		}
		style = *ov.Email.Style
	}
	if agent == "" {
		return style, nil
	}
	rows, err := s.ListJobs(ctx, workspaceID)
	if err != nil {
		return style, err
	}
	for _, row := range rows {
		if row.Kind == "agent" && row.Name == agent {
			if j, _ := job.ParseFile(row.Path); j != nil {
				return j.EmailStyle.Merge(style), nil
			}
		}
	}
	return style, nil
}
