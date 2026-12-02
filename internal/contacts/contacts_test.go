package contacts_test

import (
	"errors"
	"reflect"
	"strings"
	"testing"

	"github.com/trebi-ai/trebi/internal/contacts"
)

func TestParseEntry(t *testing.T) {
	t.Parallel()
	ok := []struct {
		in   string
		want contacts.Entry
	}{
		{"Emma@Example.com", contacts.Entry{Kind: contacts.KindAddress, Value: "emma@example.com"}},
		{"@Example.com", contacts.Entry{Kind: contacts.KindDomain, Value: "example.com"}},
		{"admins", contacts.Entry{Kind: contacts.KindAdmins}},
		{" Workspace ", contacts.Entry{Kind: contacts.KindWorkspace}},
		{"slack-ocral:U0ABC", contacts.Entry{Kind: contacts.KindChannel, Via: "slack-ocral", Value: "U0ABC"}},
		{"wa:123@s.whatsapp.net", contacts.Entry{Kind: contacts.KindChannel, Via: "wa", Value: "123@s.whatsapp.net"}},
		{"discord:@123", contacts.Entry{Kind: contacts.KindParent, Via: "discord", Value: "123"}},
		{"discord:*", contacts.Entry{Kind: contacts.KindConnection, Via: "discord"}},
	}
	for _, tc := range ok {
		got, err := contacts.ParseEntry(tc.in)
		if err != nil || got != tc.want {
			t.Errorf("ParseEntry(%q) = %+v, %v; want %+v", tc.in, got, err, tc.want)
		}
	}
	bad := []struct{ in, contains string }{
		{"allowlist", `use "workspace"`},
		{"operators", `use "admins"`},
		{"*", "list each contact"},
		{"email:a@b.c", `without "email:"`},
		{"Slack:U1", "connection name"},
		{"x:", "no person or room id"},
		{"discord:@", "no group id after the @"},
		{"discord:@ ", "no group id after the @"},
		{"@bad", "invalid domain"},
		{"", "empty entry"},
		{"plain", "want"},
		{"not an@address", "not an address"},
	}
	for _, tc := range bad {
		_, err := contacts.ParseEntry(tc.in)
		if err == nil || !strings.Contains(err.Error(), tc.contains) {
			t.Errorf("ParseEntry(%q) error = %v; want %q", tc.in, err, tc.contains)
		}
	}
}

func TestParseIndexInError(t *testing.T) {
	t.Parallel()
	_, err := contacts.Parse([]string{"admins", "a@b.co", "allowlist", "x@y.co"})
	if err == nil || !strings.HasPrefix(err.Error(), "contacts[2]: ") {
		t.Fatalf("error = %v", err)
	}
	var le *contacts.ListError
	if !errors.As(err, &le) || le.In("report.to").Error() != `report.to[2]: "allowlist" is renamed; use "workspace"` {
		t.Fatalf("In = %v", err)
	}
}

func TestEntryStringRoundTrip(t *testing.T) {
	t.Parallel()
	for _, e := range []contacts.Entry{
		{Kind: contacts.KindAdmins},
		{Kind: contacts.KindWorkspace},
		{Kind: contacts.KindAddress, Value: "a@b.co"},
		{Kind: contacts.KindDomain, Value: "b.co"},
		{Kind: contacts.KindChannel, Via: "slack-x", Value: "U1a"},
		{Kind: contacts.KindParent, Via: "discord", Value: "G9"},
		{Kind: contacts.KindConnection, Via: "discord"},
	} {
		got, err := contacts.ParseEntry(e.String())
		if err != nil || got != e {
			t.Errorf("round trip of %+v = %+v, %v", e, got, err)
		}
	}
}

func TestListAddDedupes(t *testing.T) {
	t.Parallel()
	l, _ := contacts.Parse([]string{"a@b.co"})
	a, _ := contacts.ParseEntry("A@b.co")
	c, _ := contacts.ParseEntry("c@d.co")
	got := l.Add(a, c, c).Strings()
	if want := []string{"a@b.co", "c@d.co"}; !reflect.DeepEqual(got, want) {
		t.Fatalf("got %v want %v", got, want)
	}
	if len(l) != 1 {
		t.Fatal("Add changed the receiver")
	}
}

func TestListCheckWorkspace(t *testing.T) {
	t.Parallel()
	for _, in := range []string{"admins", "workspace"} {
		l, _ := contacts.Parse([]string{"a@b.co", in})
		if err := l.CheckWorkspace(); err == nil || !strings.HasPrefix(err.Error(), "contacts[1]: ") {
			t.Errorf("%s: error = %v", in, err)
		}
	}
	l, _ := contacts.Parse([]string{"a@b.co", "@b.co", "slack:U1"})
	if err := l.CheckWorkspace(); err != nil {
		t.Fatal(err)
	}
}

func TestListEmailOnly(t *testing.T) {
	t.Parallel()
	l, _ := contacts.Parse([]string{"admins", "slack:U1"})
	if err := l.EmailOnly(); err == nil || !strings.Contains(err.Error(), "a report goes by email") {
		t.Fatalf("error = %v", err)
	}
	l, _ = contacts.Parse([]string{"admins", "a@b.co", "@b.co"})
	if err := l.EmailOnly(); err != nil {
		t.Fatal(err)
	}
}

func TestRuleAllows(t *testing.T) {
	t.Parallel()
	env := contacts.Env{
		Admins:    []string{"Boss@Acme.com"},
		Workspace: mustList(t, "ops@acme.com", "@partner.io", "slack-x:U9"),
	}
	for _, tc := range []struct {
		name   string
		rule   contacts.Rule
		target contacts.Target
		want   bool
	}{
		{"address", contacts.NewRule(mustList(t, "a@b.co")), contacts.Email("A@B.co"), true},
		{"other address", contacts.NewRule(mustList(t, "a@b.co")), contacts.Email("x@b.co"), false},
		{"domain", contacts.NewRule(mustList(t, "@b.co")), contacts.Email("x@b.co"), true},
		{"domain skips subdomain", contacts.NewRule(mustList(t, "@b.co")), contacts.Email("x@sub.b.co"), false},
		{"admins", contacts.NewRule(mustList(t, "admins")), contacts.Email("boss@acme.com"), true},
		{"admins not a channel", contacts.NewRule(mustList(t, "admins")), contacts.Target{Via: "slack-x", To: "boss@acme.com"}, false},
		{"admins added", contacts.NewRule().WithAdmins(), contacts.Email("boss@acme.com"), true},
		{"workspace address", contacts.NewRule(mustList(t, "workspace")), contacts.Email("ops@acme.com"), true},
		{"workspace domain", contacts.NewRule(mustList(t, "workspace")), contacts.Email("x@partner.io"), true},
		{"workspace channel", contacts.NewRule(mustList(t, "workspace")), contacts.Target{Via: "slack-x", To: "U9"}, true},
		{"no workspace keyword", contacts.NewRule(mustList(t, "a@b.co")), contacts.Email("ops@acme.com"), false},
		{"channel same", contacts.NewRule(mustList(t, "slack-x:U1")), contacts.Target{Via: "slack-x", To: "U1"}, true},
		{"channel other via", contacts.NewRule(mustList(t, "slack-x:U1")), contacts.Target{Via: "slack-y", To: "U1"}, false},
		{"channel other id", contacts.NewRule(mustList(t, "slack-x:U1")), contacts.Target{Via: "slack-x", To: "u1"}, false},
		{"channel not email", contacts.NewRule(mustList(t, "slack-x:U1")), contacts.Email("U1"), false},
		{"empty address", contacts.NewRule().WithAdmins(), contacts.Email(" "), false},
		{"address on a connection", contacts.NewRule(mustList(t, "a@b.co")), contacts.Address("gmail-1", "A@b.co"), true},
		{"domain on a connection", contacts.NewRule(mustList(t, "@b.co")), contacts.Address("gmail-1", "x@b.co"), true},
		{"slug address same", contacts.NewRule(mustList(t, "gmail-1:a@b.co")), contacts.Address("gmail-1", "a@b.co"), true},
		{"slug address other via", contacts.NewRule(mustList(t, "gmail-1:a@b.co")), contacts.Address("gmail-2", "a@b.co"), false},
		{"admins on a connection", contacts.NewRule(mustList(t, "admins")), contacts.Address("gmail-1", "boss@acme.com"), true},
		{"room id is not an address", contacts.NewRule(mustList(t, "a@b.co")), contacts.Target{Via: "gmail-1", To: "a@b.co"}, false},
		{"zero rule", contacts.Rule{}, contacts.Email("boss@acme.com"), false},
	} {
		if got := tc.rule.Allows(tc.target, env); got != tc.want {
			t.Errorf("%s: Allows = %v, want %v", tc.name, got, tc.want)
		}
	}
}

func TestRuleFlags(t *testing.T) {
	t.Parallel()
	if !(contacts.Rule{}).Empty() || contacts.NewRule(mustList(t, "workspace")).Empty() || contacts.NewRule().WithAdmins().Empty() {
		t.Fatal("Empty is wrong")
	}
	if !contacts.NewRule(mustList(t, "workspace")).UsesWorkspace() || contacts.NewRule(mustList(t, "admins")).UsesWorkspace() {
		t.Fatal("UsesWorkspace is wrong")
	}
}

func TestPolicyCheck(t *testing.T) {
	t.Parallel()
	p := contacts.Policy{Rule: contacts.NewRule(mustList(t, "a@b.co")), Agent: "research"}
	in := p.Check([]contacts.Target{contacts.Email("a@b.co")}, contacts.Env{})
	if in.Decision != contacts.DecisionSend || len(in.Outside) != 0 {
		t.Fatalf("inside = %+v", in)
	}
	out := p.Check([]contacts.Target{contacts.Email("a@b.co"), contacts.Email("x@y.co")}, contacts.Env{})
	if out.Decision != contacts.DecisionRefuse || !reflect.DeepEqual(out.Outside, []contacts.Target{contacts.Email("x@y.co")}) {
		t.Fatalf("outside = %+v", out)
	}
}

func TestParseOther(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		in      string
		want    contacts.Other
		wantErr bool
	}{
		{"", contacts.OtherAsk, false},
		{"ask", contacts.OtherAsk, false},
		{" Block ", contacts.OtherBlock, false},
		{"maybe", "", true},
	} {
		got, err := contacts.ParseOther(tc.in)
		if got != tc.want || (err != nil) != tc.wantErr {
			t.Errorf("ParseOther(%q) = %q, %v", tc.in, got, err)
		}
		if err != nil && err.Error() != "contacts_other: use ask or block" {
			t.Errorf("ParseOther(%q) error = %q", tc.in, err)
		}
	}
}

func TestPolicyCheckHold(t *testing.T) {
	t.Parallel()
	rule := contacts.NewRule(mustList(t, "a@b.co"))
	outside := []contacts.Target{contacts.Email("a@b.co"), contacts.Email("x@y.co")}
	for _, tc := range []struct {
		name   string
		policy contacts.Policy
		want   contacts.Decision
	}{
		{"ask with an agent", contacts.Policy{Rule: rule, Agent: "research", Other: contacts.OtherAsk}, contacts.DecisionHold},
		{"ask with no agent", contacts.Policy{Rule: rule, Other: contacts.OtherAsk}, contacts.DecisionRefuse},
		{"block with an agent", contacts.Policy{Rule: rule, Agent: "research", Other: contacts.OtherBlock}, contacts.DecisionRefuse},
	} {
		v := tc.policy.Check(outside, contacts.Env{})
		if v.Decision != tc.want || !reflect.DeepEqual(v.Outside, []contacts.Target{contacts.Email("x@y.co")}) {
			t.Errorf("%s: verdict = %+v, want %s", tc.name, v, tc.want)
		}
	}
	inside := contacts.Policy{Rule: rule, Agent: "research", Other: contacts.OtherAsk}.Check(outside[:1], contacts.Env{})
	if inside.Decision != contacts.DecisionSend {
		t.Errorf("inside = %+v", inside)
	}
}

func TestTargetEntry(t *testing.T) {
	t.Parallel()
	if got := contacts.Email(" A@B.co ").Entry().String(); got != "a@b.co" {
		t.Fatalf("email entry = %q", got)
	}
	if got := contacts.Address("gmail-1", "A@b.co").Entry().String(); got != "gmail-1:a@b.co" {
		t.Errorf("address entry = %q", got)
	}
	if got := (contacts.Target{Via: "slack-x", To: "U1"}).Entry().String(); got != "slack-x:U1" {
		t.Fatalf("channel entry = %q", got)
	}
}

func mustList(t *testing.T, lines ...string) contacts.List {
	t.Helper()
	l, err := contacts.Parse(lines)
	if err != nil {
		t.Fatal(err)
	}
	return l
}

func TestParentAndConnectionEntries(t *testing.T) {
	t.Parallel()
	if _, err := contacts.Parse([]string{"discord:@1", "discord:*"}); err != nil {
		t.Fatal(err)
	}
	list := contacts.List{{Kind: contacts.KindParent, Via: "discord", Value: "g1"}, {Kind: contacts.KindConnection, Via: "discord"}}
	if err := list.CheckWorkspace(); err == nil || !strings.Contains(err.Error(), `"discord:*" is allowed only in the contacts of an agent`) {
		t.Fatalf("CheckWorkspace = %v", err)
	}
	if err := list[:1].CheckWorkspace(); err != nil {
		t.Fatalf("a parent entry is allowed in the workspace list: %v", err)
	}
	for _, l := range []contacts.List{list[:1], list[1:]} {
		if err := l.EmailOnly(); err == nil {
			t.Errorf("EmailOnly(%v) = nil", l)
		}
	}
}

func TestParentAndConnectionMatch(t *testing.T) {
	t.Parallel()
	parent := contacts.NewRule(contacts.List{{Kind: contacts.KindParent, Via: "discord", Value: "g1"}})
	conn := contacts.NewRule(contacts.List{{Kind: contacts.KindConnection, Via: "discord"}})
	exact := contacts.NewRule(contacts.List{{Kind: contacts.KindChannel, Via: "discord", Value: "c1"}})
	room := func(kind, parentID string, bot bool) contacts.Target {
		return contacts.Target{Via: "discord", To: "c1", RoomKind: kind, Parent: parentID, Bot: bot}
	}
	for _, tc := range []struct {
		name string
		rule contacts.Rule
		t    contacts.Target
		want bool
	}{
		{"parent channel", parent, room(contacts.RoomChannel, "g1", true), true},
		{"parent group", parent, room(contacts.RoomGroup, "g1", false), true},
		{"parent dm", parent, room(contacts.RoomDM, "g1", true), false},
		{"parent unknown kind", parent, room("", "g1", true), false},
		{"parent other group", parent, room(contacts.RoomChannel, "g2", true), false},
		{"parent no parent", parent, room(contacts.RoomChannel, "", true), false},
		{"parent other via", parent, contacts.Target{Via: "slack", To: "c1", RoomKind: contacts.RoomChannel, Parent: "g1"}, false},
		{"parent address", parent, contacts.Address("discord", "a@b.co"), false},
		{"connection bot channel", conn, room(contacts.RoomChannel, "g1", true), true},
		{"connection bot dm", conn, room(contacts.RoomDM, "", true), false},
		{"connection you channel", conn, room(contacts.RoomChannel, "g1", false), false},
		{"connection unknown kind", conn, room("", "", true), false},
		{"connection other via", conn, contacts.Target{Via: "slack", To: "c1", RoomKind: contacts.RoomChannel, Bot: true}, false},
		{"exact unchanged", exact, room("", "", false), true},
		{"exact dm", exact, room(contacts.RoomDM, "", false), true},
		{"exact other room", exact, contacts.Target{Via: "discord", To: "c2"}, false},
	} {
		if got := tc.rule.Allows(tc.t, contacts.Env{}); got != tc.want {
			t.Errorf("%s: Allows = %v, want %v", tc.name, got, tc.want)
		}
	}
}

func TestLevels(t *testing.T) {
	t.Parallel()
	botRoom := func(to, parent string) contacts.Target {
		return contacts.Target{Via: "discord", To: to, RoomKind: contacts.RoomChannel, Parent: parent, Bot: true}
	}
	scopes := func(ls []contacts.Level) []contacts.Scope {
		var out []contacts.Scope
		for _, l := range ls {
			out = append(out, l.Scope)
		}
		return out
	}
	for _, tc := range []struct {
		name    string
		outside []contacts.Target
		want    []contacts.Scope
		entries []string // strings of all level entries, in order
		def     contacts.Scope
	}{
		{"dm", []contacts.Target{{Via: "discord", To: "u1", RoomKind: contacts.RoomDM, Bot: true}}, []contacts.Scope{contacts.ScopeContact}, []string{"discord:u1"}, contacts.ScopeContact},
		{"bot channel", []contacts.Target{botRoom("c1", "g1")}, []contacts.Scope{contacts.ScopeContact, contacts.ScopeParent, contacts.ScopeConnection}, []string{"discord:c1", "discord:@g1", "discord:*"}, contacts.ScopeParent},
		{"you channel", []contacts.Target{{Via: "slack", To: "c1", RoomKind: contacts.RoomChannel, Parent: "g1"}}, []contacts.Scope{contacts.ScopeContact, contacts.ScopeParent}, []string{"slack:c1", "slack:@g1"}, contacts.ScopeParent},
		{"same parent", []contacts.Target{botRoom("c1", "g1"), botRoom("c2", "g1")}, []contacts.Scope{contacts.ScopeContact, contacts.ScopeParent, contacts.ScopeConnection}, []string{"discord:c1", "discord:c2", "discord:@g1", "discord:*"}, contacts.ScopeParent},
		{"two parents", []contacts.Target{botRoom("c1", "g1"), botRoom("c2", "g2")}, []contacts.Scope{contacts.ScopeContact, contacts.ScopeConnection}, []string{"discord:c1", "discord:c2", "discord:*"}, contacts.ScopeContact},
		{"unknown room", []contacts.Target{{Via: "discord", To: "c1", Bot: true}}, []contacts.Scope{contacts.ScopeContact}, []string{"discord:c1"}, contacts.ScopeContact},
		{"gmail", []contacts.Target{contacts.Email("a@gmail.com")}, []contacts.Scope{contacts.ScopeContact}, []string{"a@gmail.com"}, contacts.ScopeContact},
		{"company", []contacts.Target{contacts.Email("a@Acme.com")}, []contacts.Scope{contacts.ScopeContact, contacts.ScopeParent}, []string{"a@acme.com", "@acme.com"}, contacts.ScopeParent},
		{"two companies", []contacts.Target{contacts.Email("a@acme.com"), contacts.Email("b@other.com")}, []contacts.Scope{contacts.ScopeContact}, []string{"a@acme.com", "b@other.com"}, contacts.ScopeContact},
		{"address on a connection", []contacts.Target{{Via: "gmail", To: "a@acme.com", Addr: true, Bot: true}}, []contacts.Scope{contacts.ScopeContact, contacts.ScopeParent}, []string{"gmail:a@acme.com", "@acme.com"}, contacts.ScopeParent},
		{"none", nil, nil, nil, contacts.ScopeContact},
	} {
		levels := contacts.Levels(tc.outside)
		if got := scopes(levels); !reflect.DeepEqual(got, tc.want) {
			t.Errorf("%s: scopes = %v, want %v", tc.name, got, tc.want)
		}
		var entries []string
		for _, l := range levels {
			for _, e := range l.Entries {
				entries = append(entries, e.String())
			}
		}
		if !reflect.DeepEqual(entries, tc.entries) {
			t.Errorf("%s: entries = %v, want %v", tc.name, entries, tc.entries)
		}
		if got := contacts.DefaultScope(levels); got != tc.def {
			t.Errorf("%s: DefaultScope = %v, want %v", tc.name, got, tc.def)
		}
	}
}

func TestParseScope(t *testing.T) {
	t.Parallel()
	for _, in := range []string{"once", "contact", "Parent", " connection "} {
		if _, err := contacts.ParseScope(in); err != nil {
			t.Errorf("ParseScope(%q) = %v", in, err)
		}
	}
	for _, in := range []string{"", "contacts", "all"} {
		if _, err := contacts.ParseScope(in); err == nil || err.Error() != "scope must be once, contact, parent, or connection" {
			t.Errorf("ParseScope(%q) = %v", in, err)
		}
	}
}

func TestPublicMailDomain(t *testing.T) {
	t.Parallel()
	for domain, want := range map[string]bool{"gmail.com": true, "Outlook.com": true, "icloud.com": true, "163.com": true, "acme.com": false, "gmail.co": false} {
		if got := contacts.PublicMailDomain(domain); got != want {
			t.Errorf("PublicMailDomain(%q) = %v, want %v", domain, got, want)
		}
	}
}
