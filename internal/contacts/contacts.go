// Package contacts owns the contact list: who an agent, a job, or a
// workspace may send to and receive from. It is a leaf package: it imports
// only the standard library.
package contacts

import (
	"errors"
	"fmt"
	"net/mail"
	"regexp"
	"slices"
	"strings"
)

// Kind is the type of one entry.
type Kind string

const (
	// KindAdmins is the keyword for the workspace admins.
	KindAdmins Kind = "admins"
	// KindWorkspace is the keyword for the contacts of trebi.yaml.
	KindWorkspace Kind = "workspace"
	// KindAddress is one email address, lowercase.
	KindAddress Kind = "address"
	// KindDomain is one domain, lowercase and without the "@". It does not
	// match subdomains.
	KindDomain Kind = "domain"
	// KindChannel is one person or room on a connection: <slug>:<id>.
	KindChannel Kind = "channel"
	// KindParent is every group or channel room under one parent on a
	// connection: <slug>:@<parent id>. It never matches a dm.
	KindParent Kind = "parent"
	// KindConnection is every group or channel room of a connection that
	// speaks as a bot: <slug>:*. It never matches a dm.
	KindConnection Kind = "connection"
)

// Room kinds of a room target. They match the protocol room kinds.
const (
	RoomDM      = "dm"
	RoomGroup   = "group"
	RoomChannel = "channel"
)

// ViaEmail is the Via of an email target.
const ViaEmail = "email"

var slugRE = regexp.MustCompile(`^[a-z0-9][a-z0-9-]{0,39}$`)

// Entry is one parsed line of a contact list.
type Entry struct {
	Kind  Kind
	Value string // address, domain, parent id, or target id (case kept for KindChannel and KindParent)
	Via   string // connection slug; KindChannel, KindParent, and KindConnection only
}

// ParseEntry parses one line. The error has no position: List.Parse adds it.
func ParseEntry(s string) (Entry, error) {
	value := strings.TrimSpace(s)
	lower := strings.ToLower(value)
	switch {
	case value == "":
		return Entry{}, errors.New("empty entry")
	case lower == "admins":
		return Entry{Kind: KindAdmins}, nil
	case lower == "workspace":
		return Entry{Kind: KindWorkspace}, nil
	case lower == "allowlist":
		return Entry{}, errors.New(`"allowlist" is renamed; use "workspace"`)
	case lower == "operators":
		return Entry{}, errors.New(`unknown token "operators"; use "admins"`)
	case lower == "*":
		return Entry{}, errors.New(`"*" is not allowed; list each contact, or use <connection>:*`)
	case strings.HasPrefix(lower, ViaEmail+":"):
		return Entry{}, errors.New(`write the address without "email:"`)
	case strings.HasPrefix(lower, "@"):
		domain := strings.TrimPrefix(lower, "@")
		if err := validDomain(domain); err != nil {
			return Entry{}, err
		}
		return Entry{Kind: KindDomain, Value: domain}, nil
	case strings.Contains(value, ":"):
		return parseChannel(value)
	case strings.Contains(value, "@"):
		addr, err := mail.ParseAddress(lower)
		if err != nil || !strings.EqualFold(addr.Address, lower) || strings.ContainsAny(addr.Address, " \t") {
			return Entry{}, fmt.Errorf("%q is not an address", value)
		}
		return Entry{Kind: KindAddress, Value: strings.ToLower(addr.Address)}, nil
	}
	return Entry{}, errors.New(`want "admins", "workspace", an address, a @domain, or <connection>:<id>`)
}

// String is the canonical form, as written to files.
func (e Entry) String() string {
	switch e.Kind {
	case KindDomain:
		return "@" + e.Value
	case KindChannel:
		return e.Via + ":" + e.Value
	case KindParent:
		return e.Via + ":@" + e.Value
	case KindConnection:
		return e.Via + ":*"
	case KindAdmins, KindWorkspace:
		return string(e.Kind)
	}
	return e.Value
}

// ListError is a refused entry of a list. Field names the list in the text.
type ListError struct {
	Field string
	Index int
	Msg   string
}

func (e *ListError) Error() string { return fmt.Sprintf("%s[%d]: %s", e.Field, e.Index, e.Msg) }

// In returns the error with another list name.
func (e *ListError) In(field string) *ListError {
	c := *e
	c.Field = field
	return &c
}

// List is a contact list.
type List []Entry

// Parse parses the lines of a list. An error names the index of the entry.
func Parse(lines []string) (List, error) {
	out := make(List, 0, len(lines))
	for i, line := range lines {
		e, err := ParseEntry(line)
		if err != nil {
			return nil, listError(i, err.Error())
		}
		out = append(out, e)
	}
	return out, nil
}

// Strings returns the canonical lines of the list.
func (l List) Strings() []string {
	out := make([]string, len(l))
	for i, e := range l {
		out[i] = e.String()
	}
	return out
}

// Add returns the list with each new entry appended. An entry that the list
// already holds is skipped.
func (l List) Add(more ...Entry) List {
	out := slices.Clone(l)
	for _, e := range more {
		if !slices.Contains(out, e) {
			out = append(out, e)
		}
	}
	return out
}

// CheckWorkspace refuses the keywords and the connection entries: the list
// of trebi.yaml holds addresses, domains, channel entries, and parent entries
// only.
func (l List) CheckWorkspace() error {
	for i, e := range l {
		if e.Kind == KindAdmins || e.Kind == KindWorkspace {
			return listError(i, fmt.Sprintf("%q is not allowed in the workspace list; list addresses, domains, or channel contacts", e.Kind))
		}
	}
	return l.NoConnection()
}

// NoConnection refuses the <connection>:* entries. Only the contacts of an
// agent can hold one.
func (l List) NoConnection() error {
	for i, e := range l {
		if e.Kind == KindConnection {
			return listError(i, fmt.Sprintf("%q is allowed only in the contacts of an agent", e.String()))
		}
	}
	return nil
}

// EmailOnly refuses the channel, parent, and connection entries: a report
// goes by email.
func (l List) EmailOnly() error {
	for i, e := range l {
		if e.Kind == KindChannel || e.Kind == KindParent || e.Kind == KindConnection {
			return listError(i, "a report goes by email")
		}
	}
	return nil
}

// Target is one place a message goes to. Via is ViaEmail or a connection
// slug. To is an address, or a person or room id on the connection. Addr
// marks an email address that goes through a connection: a plain address or
// domain entry allows it on any connection. RoomKind (RoomDM, RoomGroup, or
// RoomChannel), Parent, and Bot feed the parent and connection entries: an
// empty RoomKind is unknown and matches only exact entries. Name is for texts
// and the gate never reads it.
type Target struct {
	Via, To  string
	Addr     bool
	RoomKind string
	Parent   string
	Name     string
	Bot      bool
}

func (t Target) isRoom() bool { return t.RoomKind == RoomGroup || t.RoomKind == RoomChannel }

// Email returns the target of one address.
func Email(addr string) Target { return Target{Via: ViaEmail, To: strings.TrimSpace(addr)} }

// Address returns the target of one address that goes through a connection.
func Address(via, addr string) Target {
	return Target{Via: via, To: strings.TrimSpace(addr), Addr: true}
}

// Entry is the entry that "Send and add" writes for the target.
func (t Target) Entry() Entry {
	switch {
	case t.Via == ViaEmail:
		return Entry{Kind: KindAddress, Value: strings.ToLower(t.To)}
	case t.Addr:
		return Entry{Kind: KindChannel, Value: strings.ToLower(t.To), Via: t.Via}
	}
	return Entry{Kind: KindChannel, Value: t.To, Via: t.Via}
}

// Env is what the keywords of a list stand for.
type Env struct {
	Admins    []string // workspace admin addresses
	Workspace List     // contacts of trebi.yaml
}

// Rule is the compiled form of one or more lists. The zero value allows
// nothing.
type Rule struct {
	admins    bool
	workspace bool
	entries   List // addresses, domains, and channel entries
}

// NewRule compiles lists into one rule.
func NewRule(lists ...List) Rule {
	var r Rule
	for _, l := range lists {
		for _, e := range l {
			switch e.Kind {
			case KindAdmins:
				r.admins = true
			case KindWorkspace:
				r.workspace = true
			default:
				r.entries = r.entries.Add(e)
			}
		}
	}
	return r
}

// WithAdmins returns the rule with the workspace admins added.
func (r Rule) WithAdmins() Rule {
	r.admins = true
	return r
}

// Empty reports a rule with no entry at all.
func (r Rule) Empty() bool { return !r.admins && !r.workspace && len(r.entries) == 0 }

// UsesWorkspace reports that the contacts of trebi.yaml pass the rule.
func (r Rule) UsesWorkspace() bool { return r.workspace }

// Allows reports whether the rule lets t pass. An address matches without
// case. A channel target matches the same connection and the same id. An
// address that goes through a connection matches like an email address, and
// also a <connection>:<address> entry of the same connection.
func (r Rule) Allows(t Target, env Env) bool {
	if t.Via == ViaEmail || t.Addr {
		addr := strings.ToLower(strings.TrimSpace(t.To))
		if addr == "" {
			return false
		}
		if r.admins && slices.ContainsFunc(env.Admins, func(a string) bool { return strings.EqualFold(strings.TrimSpace(a), addr) }) {
			return true
		}
		if r.workspace && matches(env.Workspace, t, addr) {
			return true
		}
		return matches(r.entries, t, addr)
	}
	if r.workspace && matches(env.Workspace, t, "") {
		return true
	}
	return matches(r.entries, t, "")
}

// Other is what the gate does with a target outside the contacts of an agent.
type Other string

const (
	// OtherAsk holds the send until a person decides.
	OtherAsk Other = "ask"
	// OtherBlock refuses the send.
	OtherBlock Other = "block"
)

// ParseOther parses the contacts_other value. An empty value is ask.
func ParseOther(s string) (Other, error) {
	switch Other(strings.ToLower(strings.TrimSpace(s))) {
	case "", OtherAsk:
		return OtherAsk, nil
	case OtherBlock:
		return OtherBlock, nil
	}
	return "", errors.New("contacts_other: use ask or block")
}

// Decision is what the gate does with a send.
type Decision string

const (
	DecisionSend   Decision = "send"
	DecisionRefuse Decision = "refuse"
	// DecisionHold stores the send until a person decides.
	DecisionHold Decision = "hold"
)

// Policy is the send rule of one sender.
type Policy struct {
	Rule  Rule
	Agent string // owner agent name; "" for the assistant or a person
	Job   string // sending job; "" unless a job run sends
	Other Other  // what happens to a target outside the rule
}

// Verdict is the answer of the gate. Outside holds the targets that the
// rule does not allow.
type Verdict struct {
	Decision Decision
	Outside  []Target
}

// Check decides one send to targets. One outside target holds or refuses the
// message to every target.
func (p Policy) Check(targets []Target, env Env) Verdict {
	var outside []Target
	for _, t := range targets {
		if !p.Rule.Allows(t, env) {
			outside = append(outside, t)
		}
	}
	switch {
	case len(outside) == 0:
		return Verdict{Decision: DecisionSend}
	case p.Other == OtherAsk && p.Agent != "":
		return Verdict{Decision: DecisionHold, Outside: outside}
	}
	return Verdict{Decision: DecisionRefuse, Outside: outside}
}

// matches checks the address, domain, and channel entries of l. Keywords
// are skipped. addr is the lowercase address of an email target.
func matches(l List, t Target, addr string) bool {
	_, domain, _ := strings.Cut(addr, "@")
	for _, e := range l {
		switch e.Kind {
		case KindAddress:
			if addr != "" && e.Value == addr {
				return true
			}
		case KindDomain:
			if domain != "" && e.Value == domain {
				return true
			}
		case KindChannel:
			if e.Via == t.Via && (e.Value == t.To || (t.Addr && addr != "" && strings.EqualFold(e.Value, addr))) {
				return true
			}
		case KindParent:
			if e.Via == t.Via && !t.Addr && t.isRoom() && t.Parent != "" && e.Value == t.Parent {
				return true
			}
		case KindConnection:
			if e.Via == t.Via && !t.Addr && t.isRoom() && t.Bot {
				return true
			}
		}
	}
	return false
}

func parseChannel(value string) (Entry, error) {
	via, id, _ := strings.Cut(value, ":")
	id = strings.TrimSpace(id)
	switch {
	case !slugRE.MatchString(via):
		return Entry{}, fmt.Errorf("%q is not a connection name; use lowercase letters, digits, and dashes", via)
	case id == "":
		return Entry{}, fmt.Errorf("%q has no person or room id after the colon", value)
	case id == "*":
		return Entry{Kind: KindConnection, Via: via}, nil
	case strings.HasPrefix(id, "@"):
		parent := strings.TrimSpace(strings.TrimPrefix(id, "@"))
		if parent == "" {
			return Entry{}, fmt.Errorf("%q has no group id after the @", value)
		}
		return Entry{Kind: KindParent, Value: parent, Via: via}, nil
	}
	return Entry{Kind: KindChannel, Value: id, Via: via}, nil
}

func validDomain(domain string) error {
	if domain == "" || strings.ContainsAny(domain, " \t@*") {
		return fmt.Errorf("invalid domain %q", domain)
	}
	labels := strings.Split(domain, ".")
	if len(labels) < 2 {
		return fmt.Errorf("invalid domain %q", domain)
	}
	for _, label := range labels {
		if label == "" || len(label) > 63 || strings.HasPrefix(label, "-") || strings.HasSuffix(label, "-") {
			return fmt.Errorf("invalid domain %q", domain)
		}
		for _, r := range label {
			if (r < 'a' || r > 'z') && (r < '0' || r > '9') && r != '-' {
				return fmt.Errorf("invalid domain %q", domain)
			}
		}
	}
	return nil
}

func listError(i int, msg string) error { return &ListError{Field: "contacts", Index: i, Msg: msg} }

// Scope is how far a "Send and allow" reaches.
type Scope string

const (
	ScopeOnce       Scope = "once"
	ScopeContact    Scope = "contact"
	ScopeParent     Scope = "parent"
	ScopeConnection Scope = "connection"
)

// ParseScope parses a release scope.
func ParseScope(s string) (Scope, error) {
	switch sc := Scope(strings.ToLower(strings.TrimSpace(s))); sc {
	case ScopeOnce, ScopeContact, ScopeParent, ScopeConnection:
		return sc, nil
	}
	return "", errors.New("scope must be once, contact, parent, or connection")
}

// Level is one scope that a held send offers, with the entries it writes.
type Level struct {
	Scope   Scope
	Entries []Entry
}

// Levels returns the scopes that allow all the outside targets, contact
// first. A parent level needs one shared parent that is not unknown. For an
// address, the parent is its domain, except for a public mail service. A
// connection level needs group or channel rooms of one bot connection.
func Levels(outside []Target) []Level {
	if len(outside) == 0 {
		return nil
	}
	var contact List
	for _, t := range outside {
		contact = contact.Add(t.Entry())
	}
	levels := []Level{{Scope: ScopeContact, Entries: contact}}
	if e, ok := sharedParent(outside); ok {
		levels = append(levels, Level{Scope: ScopeParent, Entries: []Entry{e}})
	}
	if e, ok := sharedConnection(outside); ok {
		levels = append(levels, Level{Scope: ScopeConnection, Entries: []Entry{e}})
	}
	return levels
}

func sharedParent(outside []Target) (Entry, bool) {
	var first Entry
	for i, t := range outside {
		var e Entry
		switch {
		case t.Via == ViaEmail || t.Addr:
			_, domain, _ := strings.Cut(strings.ToLower(strings.TrimSpace(t.To)), "@")
			if domain == "" || PublicMailDomain(domain) {
				return Entry{}, false
			}
			e = Entry{Kind: KindDomain, Value: domain}
		case t.isRoom() && t.Parent != "":
			e = Entry{Kind: KindParent, Value: t.Parent, Via: t.Via}
		default:
			return Entry{}, false
		}
		if i == 0 {
			first = e
		} else if e != first {
			return Entry{}, false
		}
	}
	return first, true
}

func sharedConnection(outside []Target) (Entry, bool) {
	via := outside[0].Via
	for _, t := range outside {
		if t.Via != via || t.Via == ViaEmail || t.Addr || !t.isRoom() || !t.Bot {
			return Entry{}, false
		}
	}
	return Entry{Kind: KindConnection, Via: via}, true
}

// DefaultScope is the level that the inbox button picks first: parent when
// the levels have one, else contact.
func DefaultScope(levels []Level) Scope {
	for _, l := range levels {
		if l.Scope == ScopeParent {
			return ScopeParent
		}
	}
	return ScopeContact
}

// PublicMailDomain reports a public mail service. It has no parent level,
// because the domain says nothing about the person.
func PublicMailDomain(domain string) bool {
	switch strings.ToLower(domain) {
	case "gmail.com", "googlemail.com", "outlook.com", "hotmail.com", "live.com", "msn.com",
		"yahoo.com", "icloud.com", "me.com", "mac.com", "aol.com", "proton.me", "protonmail.com",
		"gmx.com", "gmx.de", "mail.com", "yandex.com", "zoho.com", "fastmail.com", "hey.com",
		"qq.com", "163.com":
		return true
	}
	return false
}
