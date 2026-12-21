package job

import (
	"encoding/json"
	"os"
	"path/filepath"
	"reflect"
	"slices"
	"strings"
	"testing"

	"github.com/trebi-ai/trebi/internal/contacts"
	"gopkg.in/yaml.v3"
)

func TestParseAgentContacts(t *testing.T) {
	t.Parallel()
	j, err := ParseBytes("/ws/agents/research/AGENT.md", []byte("---\ncontacts: [admins, Alice@ACME.com, \"@acme.com\", slack-x:U1]\n---\n\nGo.\n"))
	if err != nil {
		t.Fatal(err)
	}
	if want := []string{"admins", "Alice@ACME.com", "@acme.com", "slack-x:U1"}; !reflect.DeepEqual(j.Contacts, want) {
		t.Fatalf("Contacts = %v", j.Contacts)
	}
	if want := []string{"admins", "alice@acme.com", "@acme.com", "slack-x:U1"}; !reflect.DeepEqual(j.ContactList.Strings(), want) {
		t.Fatalf("ContactList = %v", j.ContactList.Strings())
	}
	bad, err := ParseBytes("/ws/agents/research/AGENT.md", []byte("---\ncontacts: [admins, allowlist]\n---\n\nGo.\n"))
	if err == nil || !strings.Contains(err.Error(), `contacts[1]: "allowlist" is renamed; use "workspace"`) || bad.ParseError == "" {
		t.Fatalf("allowlist: %v", err)
	}
}

func TestParseJobContacts(t *testing.T) {
	t.Parallel()
	j, err := ParseBytes("/ws/agents/research/digest/JOB.md", []byte("---\ncontacts: [x@y.co]\n---\n\nRun.\n"))
	if err != nil {
		t.Fatal(err)
	}
	if !reflect.DeepEqual(j.Contacts, []string{"x@y.co"}) || len(j.ContactList) != 1 {
		t.Fatalf("job contacts = %v %v", j.Contacts, j.ContactList)
	}
}

func TestParseEmailAcceptRemoved(t *testing.T) {
	t.Parallel()
	for _, doc := range []string{
		"---\nemail:\n  accept: [admins]\n---\n\nGo.\n",
		"---\nemail:\n  accept: []\n---\n\nGo.\n",
	} {
		j, err := ParseBytes("/ws/agents/research/AGENT.md", []byte(doc))
		if err == nil || !strings.Contains(err.Error(), "email.accept: renamed to contacts") || j.ParseError == "" {
			t.Fatalf("error = %v", err)
		}
	}
}

func TestParseEmailStyleStays(t *testing.T) {
	t.Parallel()
	j, err := ParseBytes("/ws/agents/research/AGENT.md", []byte("---\nemail:\n  style:\n    accent: \"#123456\"\n---\n\nGo.\n"))
	if err != nil || j.EmailStyle == nil || j.EmailStyle.Accent != "#123456" {
		t.Fatalf("style = %+v, %v", j.EmailStyle, err)
	}
}

func TestReportToContactsGrammar(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct{ to, want string }{
		{"[slack-x:U1]", "report.to[0]: a report goes by email"},
		{"[admins, allowlist]", `report.to[1]: "allowlist" is renamed; use "workspace"`},
		{"[admins, workspace, a@b.co]", ""},
	} {
		doc := "---\nreport:\n  every: 168h\n  to: " + tc.to + "\n---\n\nGo.\n"
		_, err := ParseBytes("/ws/agents/research/AGENT.md", []byte(doc))
		switch {
		case tc.want == "" && err != nil:
			t.Errorf("%s: %v", tc.to, err)
		case tc.want != "" && (err == nil || !strings.Contains(err.Error(), tc.want)):
			t.Errorf("%s: error = %v", tc.to, err)
		}
	}
}

func TestProtectedChangeAlerts(t *testing.T) {
	t.Parallel()
	parse := func(doc string) *Job {
		j, err := ParseBytes("/ws/agents/research/AGENT.md", []byte(doc))
		if err != nil {
			t.Fatal(err)
		}
		return j
	}
	old := parse("---\nalerts: {off: [updates]}\n---\n\nGo.\n")
	if got := old.ProtectedChange(parse("---\nalerts: {off: [updates], inbox: [usage]}\n---\n\nGo.\n")); !reflect.DeepEqual(got, []string{"alerts"}) {
		t.Fatalf("group switch = %v", got)
	}
	if got := old.ProtectedChange(parse("---\nalerts: {off: [updates]}\ntitle: T\n---\n\nGo.\n")); len(got) != 0 {
		t.Fatalf("same = %v", got)
	}
}

func TestProtectedChangeContacts(t *testing.T) {
	t.Parallel()
	parse := func(doc string) *Job {
		j, err := ParseBytes("/ws/agents/research/AGENT.md", []byte(doc))
		if err != nil {
			t.Fatal(err)
		}
		return j
	}
	old := parse("---\ncontacts: [admins]\n---\n\nGo.\n")
	if got := old.ProtectedChange(parse("---\ncontacts: [admins, a@b.co]\n---\n\nGo.\n")); !reflect.DeepEqual(got, []string{"contacts"}) {
		t.Fatalf("widen = %v", got)
	}
	if got := old.ProtectedChange(parse("---\ncontacts: [admins]\ntitle: T\n---\n\nGo.\n")); len(got) != 0 {
		t.Fatalf("same = %v", got)
	}
}

func TestParseContactsOther(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		doc     string
		want    contacts.Other
		wantErr string
	}{
		{"---\ntitle: T\n---\n\nGo.\n", contacts.OtherAsk, ""},
		{"---\ncontacts_other: ask\n---\n\nGo.\n", contacts.OtherAsk, ""},
		{"---\ncontacts_other: Block\n---\n\nGo.\n", contacts.OtherBlock, ""},
		{"---\ncontacts_other: maybe\n---\n\nGo.\n", "", "contacts_other: use ask or block"},
	} {
		j, err := ParseBytes("/ws/agents/research/AGENT.md", []byte(tc.doc))
		if tc.wantErr != "" {
			if err == nil || !strings.Contains(err.Error(), tc.wantErr) || j.ParseError == "" {
				t.Errorf("%q: error = %v", tc.doc, err)
			}
			continue
		}
		if err != nil || j.ContactsOther != tc.want {
			t.Errorf("%q: other = %q, %v", tc.doc, j.ContactsOther, err)
		}
	}
}

func TestJobContactsOtherRefused(t *testing.T) {
	t.Parallel()
	j, err := ParseBytes("/ws/agents/research/digest/JOB.md", []byte("---\ncontacts_other: block\n---\n\nRun.\n"))
	if err == nil || !strings.Contains(err.Error(), "contacts_other: belongs in AGENT.md") || j.ParseError == "" {
		t.Fatalf("error = %v", err)
	}
}

func TestProtectedChangeContactsOther(t *testing.T) {
	t.Parallel()
	parse := func(doc string) *Job {
		j, err := ParseBytes("/ws/agents/research/AGENT.md", []byte(doc))
		if err != nil {
			t.Fatal(err)
		}
		return j
	}
	old := parse("---\ntitle: T\n---\n\nGo.\n")
	if got := old.ProtectedChange(parse("---\ncontacts_other: block\n---\n\nGo.\n")); !reflect.DeepEqual(got, []string{"contacts_other"}) {
		t.Fatalf("block = %v", got)
	}
	if got := old.ProtectedChange(parse("---\ncontacts_other: ask\n---\n\nGo.\n")); len(got) != 0 {
		t.Fatalf("explicit ask = %v", got)
	}
}

func TestOperatorFrontmatterByDocument(t *testing.T) {
	t.Parallel()
	agent := "---\ntitle: Research\ncontacts: [admins]\nkit:\n  skills: [research]\nbudget:\n  monthly_usd: 10\nreport:\n  every: 168h\n  to: [admins]\n---\n\nResearch.\n"
	j, err := ParseBytes("/ws/agents/research/AGENT.md", []byte(agent))
	if err != nil {
		t.Fatal(err)
	}
	if j.Title != "Research" || !reflect.DeepEqual(j.Contacts, []string{"admins"}) {
		t.Fatalf("identity/email = %+v", j)
	}
	if j.Kit == nil || len(j.Kit.Skills) != 1 || j.Budget == nil || j.Budget.MonthlyUSD != 10 || j.Report == nil || j.Report.Every != "168h" {
		t.Fatalf("operator payload = %+v/%+v/%+v", j.Kit, j.Budget, j.Report)
	}

	for name, doc := range map[string]string{
		"job email":     "---\nemail:\n  style: {accent: \"#123456\"}\n---\n\nNo.\n",
		"job kit":       "---\nkit:\n  skills: [x]\n---\n\nNo.\n",
		"job budget":    "---\nbudget:\n  monthly_usd: 1\n---\n\nNo.\n",
		"job report":    "---\nreport:\n  every: 1h\n---\n\nNo.\n",
		"assistant kit": "---\nkit:\n  skills: [x]\n---\n\nNo.\n",
		"zero budget":   "---\nbudget:\n  monthly_usd: 0\n---\n\nNo.\n",
		"bad mode":      "---\nbudget:\n  monthly_usd: 1\n  on_exceed: explode\n---\n\nNo.\n",
		"both report":   "---\nreport:\n  cron: '* * * * *'\n  every: 1h\n  to: [admins]\n---\n\nNo.\n",
	} {
		j, err := ParseBytes("/ws/"+strings.Replace(name, " ", "_", 1)+"/JOB.md", []byte(doc))
		if err == nil || j == nil || j.ParseError == "" {
			t.Errorf("%s: accepted operator violation", name)
		}
	}
}

func TestLaunchDefaultsWithKit(t *testing.T) {
	t.Parallel()
	j, err := ParseBytes("/ws/agents/research/task/JOB.md", []byte(
		"---\nenv:\n  REGION: us\n  JOB_ONLY: yes\n---\n\nRun.\n"))
	if err != nil {
		t.Fatal(err)
	}
	kit := &KitYAML{
		Env:        map[string]string{"REGION": "eu", "AGENT_ONLY": "1"},
		Skills:     []string{"research"},
		Connectors: []string{"notion"},
	}
	env := j.LaunchDefaultsWithKit(kit).Env
	if env["AGENT_ONLY"] != "1" || env["REGION"] != "us" || env["JOB_ONLY"] != "yes" {
		t.Fatalf("merged env = %+v", env)
	}
	if env := j.LaunchDefaults().Env; env == nil || env["REGION"] != "us" || env["JOB_ONLY"] != "yes" {
		t.Fatal("plain defaults changed")
	}
}

func TestResolvedWorkingDirOwner(t *testing.T) {
	home, err := os.UserHomeDir()
	if err != nil {
		t.Skip(err)
	}
	const jobPath = "/ws/agents/acme/task/JOB.md"
	const agentPath = "/ws/agents/acme/AGENT.md"
	cases := []struct {
		name, jobDir, agentDir, want, source string
	}{
		{"job set", "/srv/job", "/srv/agent", "/srv/job", WorkingDirFromJob},
		{"job unset, agent set", "", "/srv/agent", "/srv/agent", WorkingDirFromAgent},
		{"both unset", "", "", "/ws/agents/acme/task", WorkingDirFromDefault},
		{"agent relative", "", "../../clients/acme", "/ws/clients/acme", WorkingDirFromAgent},
		{"agent tilde", "", "~/BTD/acme", filepath.Join(home, "BTD/acme"), WorkingDirFromAgent},
		{"job relative", "data", "/srv/agent", "/ws/agents/acme/task/data", WorkingDirFromJob},
		{"job tilde", "~/work", "", filepath.Join(home, "work"), WorkingDirFromJob},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			agentDoc, jobDoc := "---\n", "---\n"
			if tc.agentDir != "" {
				agentDoc += "working_dir: " + tc.agentDir + "\n"
			}
			if tc.jobDir != "" {
				jobDoc += "working_dir: " + tc.jobDir + "\n"
			}
			agent, err := ParseBytes(agentPath, []byte(agentDoc+"---\n\nLead.\n"))
			if err != nil {
				t.Fatal(err)
			}
			j, err := ParseBytes(jobPath, []byte(jobDoc+"---\n\nRun.\n"))
			if err != nil {
				t.Fatal(err)
			}
			kit := agent.OwnerKit()
			if got, src := j.ResolvedWorkingDir(kit); got != tc.want || src != tc.source {
				t.Fatalf("ResolvedWorkingDir = %q, %q; want %q, %q", got, src, tc.want, tc.source)
			}
			if got := j.LaunchDefaultsWithKit(kit).WorkingDir; got != tc.want {
				t.Fatalf("LaunchDefaultsWithKit.WorkingDir = %q; want %q", got, tc.want)
			}
		})
	}
}

func TestEmailStyle(t *testing.T) {
	t.Parallel()
	doc := "---\nemail:\n  style:\n    accent: \"#0f766e\"\n    logo: https://acme.com/logo.png\n    footer: Acme Ops\n---\n\nGrow.\n"
	j, err := ParseBytes("/ws/agents/growth/AGENT.md", []byte(doc))
	if err != nil {
		t.Fatal(err)
	}
	want := StyleYAML{Accent: "#0f766e", Logo: "https://acme.com/logo.png", Footer: "Acme Ops"}
	if j.EmailStyle == nil || !reflect.DeepEqual(*j.EmailStyle, want) {
		t.Fatalf("style = %+v", j.EmailStyle)
	}
	if got := (&StyleYAML{Footer: "Mine"}).Merge(want); got.Footer != "Mine" || got.Accent != want.Accent {
		t.Errorf("merge = %+v", got)
	}
	if got := (*StyleYAML)(nil).Merge(want); !reflect.DeepEqual(got, want) {
		t.Errorf("nil merge = %+v", got)
	}
	r30, r0, r24 := 30, 0, 24
	nine := slices.Repeat([]string{"#123456"}, 9)
	for _, bad := range []StyleYAML{
		{Accent: "teal"}, {Accent: "#12345"}, {Logo: "http://acme.com/l.png"}, {Logo: "javascript:x"},
		{Footer: "a\nb"}, {Footer: strings.Repeat("x", 201)},
		{Palette: nine}, {Palette: []string{"#12"}}, {Font: "Inter;}"}, {Font: `"Inter"`}, {Radius: &r30},
	} {
		if bad.Validate() == nil {
			t.Errorf("Validate(%+v) accepted", bad)
		}
	}
	good := StyleYAML{Palette: []string{"#4b4fd6", "#1d9a6c"}, Font: "IBM Plex Sans", Radius: &r24}
	if err := good.Validate(); err != nil {
		t.Errorf("Validate(%+v) = %v", good, err)
	}
	base := StyleYAML{Palette: []string{"#111111"}, Radius: &r24}
	got := (&StyleYAML{Radius: &r0}).Merge(base)
	if !reflect.DeepEqual(got.Palette, base.Palette) || got.Radius == nil || *got.Radius != 0 {
		t.Errorf("merge palette and radius = %+v", got)
	}
}

func TestKitConnectorsParse(t *testing.T) {
	t.Parallel()
	agent := func(kit string) (*Job, error) {
		return ParseBytes("/ws/agents/a/AGENT.md", []byte("---\nkit:\n  connectors:\n"+kit+"---\n\nGo.\n"))
	}
	cases := []struct {
		name  string
		kit   string
		names []string
		send  map[string]SendMode
		err   string
	}{
		{"scalars", "    - email\n    - gmail-3\n", []string{"email", "gmail-3"}, nil, ""},
		{"named", "    - email\n    - {name: whatsapp-ellis, send: direct}\n    - gmail-3\n", []string{"email", "whatsapp-ellis", "gmail-3"}, map[string]SendMode{"whatsapp-ellis": SendDirect}, ""},
		{"block map", "    - name: slack-x\n      send: trebi\n", []string{"slack-x"}, map[string]SendMode{"slack-x": SendTrebi}, ""},
		{"bad mode", "    - {name: gmail-3, send: maybe}\n", nil, nil, "kit.connectors[gmail-3].send: use trebi or direct"},
		{"unknown key", "    - {name: gmail-3, mode: direct}\n", nil, nil, `kit.connectors[0]: unknown key "mode"`},
		{"no name", "    - {send: direct}\n", nil, nil, "kit.connectors[0]: use a connection slug or {name, send}"},
		{"nested list", "    - [a]\n", nil, nil, "kit.connectors[0]: use a connection slug or {name, send}"},
		{"duplicate", "    - gmail-3\n    - {name: gmail-3, send: direct}\n", nil, nil, "kit.connectors: gmail-3 is listed twice"},
		{"email send", "    - {name: email, send: direct}\n", nil, nil, "kit.connectors[email].send: email always sends through Trebi; remove send"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			j, err := agent(tc.kit)
			if tc.err != "" {
				if err == nil || !strings.Contains(err.Error(), tc.err) {
					t.Fatalf("error = %v, want %q", err, tc.err)
				}
				return
			}
			if err != nil {
				t.Fatal(err)
			}
			if !reflect.DeepEqual(j.Kit.Connectors, tc.names) || !reflect.DeepEqual(j.Kit.Send, tc.send) {
				t.Fatalf("kit = %v %v", j.Kit.Connectors, j.Kit.Send)
			}
		})
	}
}

func TestKitConnectorsEncode(t *testing.T) {
	t.Parallel()
	kit := KitYAML{Connectors: []string{"email", "whatsapp-ellis", "gmail-3"}, Send: map[string]SendMode{"whatsapp-ellis": SendDirect}, Skills: []string{"s"}}
	out, err := yaml.Marshal(map[string]any{"kit": kit})
	if err != nil {
		t.Fatal(err)
	}
	want := "kit:\n    skills:\n        - s\n    connectors:\n        - email\n        - name: whatsapp-ellis\n          send: direct\n        - gmail-3\n"
	if string(out) != want {
		t.Fatalf("yaml:\n%s\nwant:\n%s", out, want)
	}
	var back struct{ Kit KitYAML }
	if err := yaml.Unmarshal(out, &back); err != nil || !reflect.DeepEqual(back.Kit, kit) {
		t.Fatalf("round trip %+v %v", back.Kit, err)
	}
	plain, err := yaml.Marshal(map[string]any{"kit": KitYAML{Connectors: []string{"email"}}})
	if err != nil || string(plain) != "kit:\n    connectors:\n        - email\n" {
		t.Fatalf("scalars %q %v", plain, err)
	}
	js, err := json.Marshal(kit)
	if err != nil || !strings.Contains(string(js), `"send":{"whatsapp-ellis":"direct"}`) {
		t.Fatalf("json %s %v", js, err)
	}
}

func TestJobConnectorEntries(t *testing.T) {
	t.Parallel()
	j, err := ParseBytes("/ws/agents/a/digest/JOB.md", []byte("---\nconnectors: [gmail-3, {name: whatsapp-ellis, send: direct}]\n---\n\nRun.\n"))
	if err != nil {
		t.Fatal(err)
	}
	if !reflect.DeepEqual(j.Connectors, []string{"gmail-3", "whatsapp-ellis"}) || !reflect.DeepEqual(j.ConnectorSend, map[string]SendMode{"whatsapp-ellis": SendDirect}) {
		t.Fatalf("connectors = %v %v", j.Connectors, j.ConnectorSend)
	}
	_, err = ParseBytes("/ws/agents/a/digest/JOB.md", []byte("---\nconnectors: [{name: x, send: no}]\n---\n\nRun.\n"))
	if err == nil || !strings.Contains(err.Error(), "connectors[x].send: use trebi or direct") {
		t.Fatalf("error = %v", err)
	}
	one, err := ParseBytes("/ws/agents/a/digest/JOB.md", []byte("---\nconnectors: gmail-3\n---\n\nRun.\n"))
	if err != nil || !reflect.DeepEqual(one.Connectors, []string{"gmail-3"}) {
		t.Fatalf("scalar = %v %v", one, err)
	}
}

func TestProtectedChangeSendMode(t *testing.T) {
	t.Parallel()
	agent := func(kit string) *Job {
		j, err := ParseBytes("/ws/agents/a/AGENT.md", []byte("---\nkit:\n  connectors: ["+kit+"]\n---\n\nGo.\n"))
		if err != nil {
			t.Fatal(err)
		}
		return j
	}
	if got := agent("gmail-3").ProtectedChange(agent("{name: gmail-3, send: direct}")); !reflect.DeepEqual(got, []string{"kit"}) {
		t.Fatalf("to direct = %v", got)
	}
	job := func(c string) *Job {
		j, err := ParseBytes("/ws/agents/a/AGENT.md", []byte("---\nconnectors: ["+c+"]\n---\n\nGo.\n"))
		if err != nil {
			t.Fatal(err)
		}
		return j
	}
	if got := job("gmail-3").ProtectedChange(job("{name: gmail-3, send: direct}")); !reflect.DeepEqual(got, []string{"connectors"}) {
		t.Fatalf("job to direct = %v", got)
	}
	if got := job("gmail-3").ProtectedChange(job("gmail-3")); got != nil {
		t.Fatalf("no change = %v", got)
	}
}

func TestSendLoosened(t *testing.T) {
	t.Parallel()
	cases := []struct {
		name      string
		old, next map[string]SendMode
		slug      string
		ok        bool
	}{
		{"none", nil, nil, "", false},
		{"to direct", nil, map[string]SendMode{"b": SendDirect}, "b", true},
		{"stays direct", map[string]SendMode{"b": SendDirect}, map[string]SendMode{"b": SendDirect}, "", false},
		{"trebi to direct", map[string]SendMode{"b": SendTrebi}, map[string]SendMode{"b": SendDirect}, "b", true},
		{"to trebi", map[string]SendMode{"b": SendDirect}, map[string]SendMode{"b": SendTrebi}, "", false},
		{"first in name order", nil, map[string]SendMode{"z": SendDirect, "a": SendDirect}, "a", true},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			slug, ok := SendLoosened(tc.old, tc.next)
			if slug != tc.slug || ok != tc.ok {
				t.Fatalf("got %q %v", slug, ok)
			}
		})
	}
}
