package workspaces_test

import (
	"context"
	"database/sql"
	"errors"
	"os"
	"path/filepath"
	"reflect"
	"slices"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/trebi-ai/trebi/internal/assistant/wire"
	"github.com/trebi-ai/trebi/internal/audience"
	"github.com/trebi-ai/trebi/internal/contacts"
	"github.com/trebi-ai/trebi/internal/job"
	"github.com/trebi-ai/trebi/internal/routing"
	"github.com/trebi-ai/trebi/internal/routing/routingtest"
	"github.com/trebi-ai/trebi/internal/workspaces"
)

func TestEmailStyle(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	svc := workspaces.New(openTest(t))
	root := t.TempDir()
	writeFile(t, filepath.Join(root, "agents", "cmo", "AGENT.md"), "---\ndescription: Test agent.\nemail:\n  style:\n    accent: \"#0f766e\"\n---\n\nGrow.\n")
	ws, err := svc.Add(ctx, root, "demo")
	if err != nil {
		t.Fatal(err)
	}
	ov := wire.Override{Email: &wire.EmailOverride{Style: &job.StyleYAML{Accent: "#2563eb", Footer: "Acme"}}}
	if _, err := svc.SetAssistantOverride(ctx, ws.ID, ov, ""); err != nil {
		t.Fatal(err)
	}

	got, err := svc.EmailStyle(ctx, ws.ID, "")
	if err != nil || !reflect.DeepEqual(got, job.StyleYAML{Accent: "#2563eb", Footer: "Acme"}) {
		t.Fatalf("workspace style = %+v, %v", got, err)
	}
	got, err = svc.EmailStyle(ctx, ws.ID, "cmo")
	if err != nil || !reflect.DeepEqual(got, job.StyleYAML{Accent: "#0f766e", Footer: "Acme"}) {
		t.Fatalf("agent style = %+v, %v", got, err)
	}

	ov.Email.Style.Accent = "teal"
	if _, err := svc.SetAssistantOverride(ctx, ws.ID, ov, ""); err == nil {
		t.Fatal("bad accent saved")
	}
}

// TestJobEmailSenders: only routes of routes/email.yaml that name the job
// add send addresses. An empty allowlist, a route of another connection, and
// an entry without "@" add none, and the result is sorted with no duplicates.
func TestJobEmailSenders(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	svc := workspaces.New(openTest(t))
	root := t.TempDir()
	writeFile(t, filepath.Join(root, "agents", "ops", "AGENT.md"), "---\ndescription: Test agent.\n---\n\nOps.\n")
	writeFile(t, filepath.Join(root, "agents", "ops", "digest", "JOB.md"), "---\nharness: fake\n---\n\nDo work.\n")
	writeFile(t, filepath.Join(root, "agents", "ops", "quiet", "JOB.md"), "---\nharness: fake\n---\n\nDo work.\n")
	every := routing.GetsEveryMessage
	routingtest.Write(t, root, "email", routing.File{Mode: routing.ModeOff, Routes: []routing.Route{
		{Job: "ops/digest", Gets: every, Filter: job.TriggerYAML{Allowlist: []string{"B@X.io", "a@x.io", "a@x.io", "not-an-address"}}},
		{Job: "ops/quiet", Gets: every},
	}})
	routingtest.Write(t, root, "whatsapp", routing.File{Mode: routing.ModeOff, Routes: []routing.Route{
		{Job: "ops/digest", Gets: every, Filter: job.TriggerYAML{Allowlist: []string{"wa@x.io"}}},
	}})
	ws, err := svc.Add(ctx, root, "demo")
	if err != nil {
		t.Fatal(err)
	}

	got, err := svc.JobEmailSenders(ctx, ws.ID, "ops/digest")
	if err != nil {
		t.Fatal(err)
	}
	want := []string{"a@x.io", "b@x.io"}
	if len(got) != len(want) || got[0] != want[0] || got[1] != want[1] {
		t.Errorf("senders = %v, want %v", got, want)
	}

	got, err = svc.JobEmailSenders(ctx, ws.ID, "ops/quiet")
	if err != nil {
		t.Fatal(err)
	}
	if len(got) != 0 {
		t.Errorf("empty allowlist = %v, want none", got)
	}
}

// TestTrebiYAMLContactsRoundTrip: the workspace row and the reader see the
// patched list, case is folded, and a clear drops the key only.
func TestTrebiYAMLContactsRoundTrip(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	svc := workspaces.New(openTest(t))
	root := t.TempDir()
	ws, err := svc.Add(ctx, root, "demo")
	if err != nil {
		t.Fatal(err)
	}
	writeFile(t, filepath.Join(root, "trebi.yaml"),
		"id: "+ws.ID+"\nname: demo\nassistant:\n  name: Ellis\n")

	list := []string{" Emma@Example.com ", "@Partner.io", "slack-ocral:U0ABC"}
	patched, err := svc.Patch(ctx, ws.ID, workspaces.Patch{Contacts: &list})
	if err != nil {
		t.Fatal(err)
	}
	want := []string{"emma@example.com", "@partner.io", "slack-ocral:U0ABC"}
	if !slices.Equal(patched.Contacts, want) {
		t.Fatalf("row contacts = %v", patched.Contacts)
	}
	got, err := svc.Contacts(patched)
	if err != nil || !slices.Equal(got.Strings(), want) {
		t.Fatalf("reader contacts = %v, %v", got, err)
	}
	raw, _ := os.ReadFile(filepath.Join(root, "trebi.yaml"))
	if !strings.Contains(string(raw), "contacts:") || !strings.Contains(string(raw), "name: Ellis") {
		t.Fatalf("trebi.yaml = %s", raw)
	}

	cleared, err := svc.Patch(ctx, ws.ID, workspaces.Patch{ClearContacts: true})
	if err != nil {
		t.Fatal(err)
	}
	if len(cleared.Contacts) != 0 {
		t.Fatalf("cleared contacts = %v", cleared.Contacts)
	}
	raw, _ = os.ReadFile(filepath.Join(root, "trebi.yaml"))
	if strings.Contains(string(raw), "contacts") || !strings.Contains(string(raw), "name: Ellis") {
		t.Fatalf("trebi.yaml after clear = %s", raw)
	}
}

func TestPatchContactsInvalid(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	svc := workspaces.New(openTest(t))
	ws, err := svc.Add(ctx, t.TempDir(), "demo")
	if err != nil {
		t.Fatal(err)
	}
	good := []string{"ops@example.com"}
	if _, err := svc.Patch(ctx, ws.ID, workspaces.Patch{Contacts: &good}); err != nil {
		t.Fatal(err)
	}
	for _, tc := range []struct{ name, entry, contains string }{
		{"admins", "admins", `"admins" is not allowed in the workspace list`},
		{"workspace", "workspace", `"workspace" is not allowed in the workspace list`},
		{"allowlist", "allowlist", `use "workspace"`},
		{"bad address", "not an@address", "not an address"},
		{"connection", "discord:*", `"discord:*" is allowed only in the contacts of an agent`},
	} {
		bad := []string{"a@b.co", tc.entry}
		_, err := svc.Patch(ctx, ws.ID, workspaces.Patch{Contacts: &bad})
		if !errors.Is(err, workspaces.ErrContactsInvalid) || !strings.Contains(err.Error(), "contacts[1]: ") || !strings.Contains(err.Error(), tc.contains) {
			t.Errorf("%s: err = %v", tc.name, err)
		}
	}
	cur, _ := svc.Get(ctx, ws.ID)
	if got, _ := svc.Contacts(cur); !slices.Equal(got.Strings(), good) {
		t.Fatalf("a refused patch changed the file: %v", got)
	}
}

func TestTrebiYAMLEmailAllowlistRemoved(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	svc := workspaces.New(openTest(t))
	root := t.TempDir()
	ws, err := svc.Add(ctx, root, "demo")
	if err != nil {
		t.Fatal(err)
	}
	writeFile(t, filepath.Join(root, "trebi.yaml"),
		"id: "+ws.ID+"\nname: demo\nemail:\n  allowlist: [a@b.co]\n")
	if _, err := svc.Contacts(ws); err == nil || !strings.Contains(err.Error(), "email.allowlist: renamed to contacts") {
		t.Fatalf("Contacts error = %v", err)
	}
	list := []string{"c@d.co"}
	if _, err := svc.Patch(ctx, ws.ID, workspaces.Patch{Contacts: &list}); err == nil || !strings.Contains(err.Error(), "renamed to contacts") {
		t.Fatalf("Patch error = %v", err)
	}
}

func TestContactRulesSkipsArchivedAgent(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	svc, _, ws := archiveFixture(t)
	agents, _, err := svc.ContactRules(ctx, ws.ID)
	if err != nil || len(agents) != 2 {
		t.Fatalf("before archive: %v, %v", agents, err)
	}
	if _, err := svc.SetArchived(ctx, ws, archiveRow(t, svc, ws, "peer"), true, time.Now()); err != nil {
		t.Fatal(err)
	}
	agents, _, err = svc.ContactRules(ctx, ws.ID)
	if _, ok := agents["peer"]; ok || err != nil {
		t.Fatalf("after archive: %v, %v", agents, err)
	}
}

func TestContactPolicyPersonDefault(t *testing.T) {
	t.Parallel()
	svc, ws := policyFixture(t)
	checkAddrs(t, svc, ws, workspaces.Sender{Kind: workspaces.SenderPerson}, map[string]bool{
		"boss@x.io": true, "ws@x.io": true, "anyone@partner.io": true,
		"agent@x.io": false, "stranger@y.io": false,
	})
}

func TestContactPolicyAgent(t *testing.T) {
	t.Parallel()
	svc, ws := policyFixture(t)
	checkAddrs(t, svc, ws, workspaces.Sender{Kind: workspaces.SenderAgent, Agent: "ops"}, map[string]bool{
		"boss@x.io": true, "agent@x.io": true,
		"ws@x.io": false, "job@x.io": false, "stranger@y.io": false,
	})
	policy, v, err := svc.CheckSend(context.Background(), ws, workspaces.Sender{Kind: workspaces.SenderAgent, Agent: "ops"},
		[]contacts.Target{contacts.Email("boss@x.io"), contacts.Email("stranger@y.io")})
	if err != nil || v.Decision != contacts.DecisionHold || len(v.Outside) != 1 || v.Outside[0].To != "stranger@y.io" || policy.Agent != "ops" {
		t.Fatalf("verdict = %+v, %+v, %v", policy, v, err)
	}
}

func TestContactPolicyOther(t *testing.T) {
	t.Parallel()
	svc, ws := policyFixture(t)
	stranger := []contacts.Target{contacts.Email("stranger@y.io")}
	for _, tc := range []struct {
		name   string
		sender workspaces.Sender
		want   contacts.Decision
	}{
		{"agent asks by default", workspaces.Sender{Kind: workspaces.SenderAgent, Agent: "ops"}, contacts.DecisionHold},
		{"job uses the owner value", workspaces.Sender{Kind: workspaces.SenderJob, Agent: "ops", Job: "ops/plain"}, contacts.DecisionHold},
		{"agent with block", workspaces.Sender{Kind: workspaces.SenderAgent, Agent: "strict"}, contacts.DecisionRefuse},
		{"job of an agent with block", workspaces.Sender{Kind: workspaces.SenderJob, Agent: "strict", Job: "strict/plain"}, contacts.DecisionRefuse},
		{"assistant never asks", workspaces.Sender{Kind: workspaces.SenderAssistant}, contacts.DecisionRefuse},
		{"person never asks", workspaces.Sender{Kind: workspaces.SenderPerson}, contacts.DecisionRefuse},
	} {
		_, v, err := svc.CheckSend(context.Background(), ws, tc.sender, stranger)
		if err != nil || v.Decision != tc.want {
			t.Errorf("%s: decision = %q, %v; want %q", tc.name, v.Decision, err, tc.want)
		}
	}
}

func TestContactPolicyJobAddsOwnContacts(t *testing.T) {
	t.Parallel()
	svc, ws := policyFixture(t)
	checkAddrs(t, svc, ws, workspaces.Sender{Kind: workspaces.SenderJob, Agent: "ops", Job: "ops/digest"}, map[string]bool{
		"boss@x.io": true, "agent@x.io": true, "job@x.io": true, "x@jobs.io": true, "ws@x.io": true,
		"route@x.io": false, "stranger@y.io": false,
	})
	// A sibling job does not get the JOB.md contacts of another job.
	checkAddrs(t, svc, ws, workspaces.Sender{Kind: workspaces.SenderJob, Agent: "ops", Job: "ops/plain"}, map[string]bool{
		"boss@x.io": true, "agent@x.io": true, "ws@x.io": true,
		"job@x.io": false, "x@jobs.io": false, "route@x.io": false,
	})
}

func TestContactPolicyJobRouteSenders(t *testing.T) {
	t.Parallel()
	svc, ws := policyFixture(t)
	checkAddrs(t, svc, ws, workspaces.Sender{Kind: workspaces.SenderJob, Agent: "ops", Job: "ops/routed"}, map[string]bool{
		"route@x.io": true, "job@x.io": false,
	})
}

func TestContactPolicyAssistant(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	svc, ws := policyFixture(t)
	sender := workspaces.Sender{Kind: workspaces.SenderAssistant}
	checkAddrs(t, svc, ws, sender, map[string]bool{"boss@x.io": true, "ws@x.io": false})
	ov := wire.Override{Email: &wire.EmailOverride{Accept: []string{"admins", "workspace", "pal@x.io"}}}
	if _, err := svc.SetAssistantOverride(ctx, ws.ID, ov, ""); err != nil {
		t.Fatal(err)
	}
	checkAddrs(t, svc, ws, sender, map[string]bool{"boss@x.io": true, "ws@x.io": true, "pal@x.io": true, "agent@x.io": false})
	ov.Email.Accept = []string{"allowlist"}
	if _, err := svc.SetAssistantOverride(ctx, ws.ID, ov, ""); err == nil || !strings.Contains(err.Error(), `use "workspace"`) {
		t.Fatalf("allowlist saved: %v", err)
	}
}

// TestJobHandoffSetting: team.handoff and a route set the gate of a job.
func TestJobHandoffSetting(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	svc := workspaces.New(openTest(t))
	root := t.TempDir()
	writeFile(t, filepath.Join(root, "agents", "ops", "AGENT.md"), "---\ndescription: Test agent.\n---\n\nOps.\n")
	jobs := map[string]string{
		"plain":    "",
		"routed":   "",
		"off":      "team:\n  handoff: false\n",
		"on":       "team:\n  handoff: true\n",
		"on-route": "team:\n  handoff: true\n",
	}
	for name, team := range jobs {
		writeFile(t, filepath.Join(root, "agents", "ops", name, "JOB.md"), "---\nharness: fake\n"+team+"---\n\nDo work.\n")
	}
	every := routing.GetsEveryMessage
	routingtest.Write(t, root, "email", routing.File{Mode: routing.ModeOff, Routes: []routing.Route{
		{Job: "ops/routed", Gets: every}, {Job: "ops/on-route", Gets: every},
	}})
	ws, err := svc.Add(ctx, root, "demo")
	if err != nil {
		t.Fatal(err)
	}
	owner := archiveRow(t, svc, ws, "ops")
	tests := []struct {
		name   string
		routed bool
		set    string
		want   bool
	}{
		{"plain", false, "", true},
		{"routed", true, "", false},
		{"off", false, "false", false},
		{"on", false, "true", true},
		{"on-route", true, "true", true},
	}
	for _, tc := range tests {
		row := archiveRow(t, svc, ws, "ops/"+tc.name)
		g, err := svc.JobHandoff(ctx, ws.ID, row.ID)
		if err != nil {
			t.Fatalf("%s: %v", tc.name, err)
		}
		set := ""
		if g.Setting != nil {
			set = strconv.FormatBool(*g.Setting)
		}
		if g.Routed != tc.routed || set != tc.set || g.Allowed(false) != tc.want || g.OwnerID != owner.ID || g.Job != "ops/"+tc.name {
			t.Errorf("%s: %+v allowed %v", tc.name, g, g.Allowed(false))
		}
	}
	row := archiveRow(t, svc, ws, "ops/plain")
	if _, err := svc.JobHandoff(ctx, "other", row.ID); !errors.Is(err, sql.ErrNoRows) {
		t.Errorf("other workspace: %v", err)
	}
	if _, err := svc.JobHandoff(ctx, ws.ID, owner.ID); !errors.Is(err, sql.ErrNoRows) {
		t.Errorf("agent id: %v", err)
	}
}

// policyFixture makes a workspace with one agent (ops) and two jobs, one
// with its own contacts and one with a route sender.
func policyFixture(t *testing.T) (*workspaces.Service, *workspaces.Workspace) {
	t.Helper()
	svc := workspaces.New(openTest(t))
	root := t.TempDir()
	writeFile(t, filepath.Join(root, "agents", "ops", "AGENT.md"), "---\ndescription: Test agent.\ncontacts: [agent@x.io]\n---\n\nOps.\n")
	writeFile(t, filepath.Join(root, "agents", "ops", "digest", "JOB.md"), "---\nharness: fake\ncontacts: [job@x.io, \"@jobs.io\"]\n---\n\nDo work.\n")
	writeFile(t, filepath.Join(root, "agents", "ops", "routed", "JOB.md"), "---\nharness: fake\n---\n\nDo work.\n")
	writeFile(t, filepath.Join(root, "agents", "ops", "plain", "JOB.md"), "---\nharness: fake\n---\n\nDo work.\n")
	writeFile(t, filepath.Join(root, "agents", "strict", "AGENT.md"), "---\ndescription: Strict agent.\ncontacts_other: block\n---\n\nStrict.\n")
	writeFile(t, filepath.Join(root, "agents", "strict", "plain", "JOB.md"), "---\nharness: fake\n---\n\nDo work.\n")
	routingtest.Write(t, root, "email", routing.File{Mode: routing.ModeOff, Routes: []routing.Route{
		{Job: "ops/routed", Gets: routing.GetsEveryMessage, Filter: job.TriggerYAML{Allowlist: []string{"route@x.io"}}},
	}})
	ws, err := svc.AddWith(context.Background(), workspaces.AddOpts{Path: root, Name: "demo", People: []audience.Person{audience.AdminPerson("", "boss@x.io")}})
	if err != nil {
		t.Fatal(err)
	}
	list := []string{"ws@x.io", "@partner.io"}
	if ws, err = svc.Patch(context.Background(), ws.ID, workspaces.Patch{Contacts: &list}); err != nil {
		t.Fatal(err)
	}
	return svc, ws
}

func checkAddrs(t *testing.T, svc *workspaces.Service, ws *workspaces.Workspace, sender workspaces.Sender, want map[string]bool) {
	t.Helper()
	for addr, ok := range want {
		_, v, err := svc.CheckSend(context.Background(), ws, sender, []contacts.Target{contacts.Email(addr)})
		if err != nil {
			t.Fatalf("%+v %s: %v", sender, addr, err)
		}
		if got := v.Decision == contacts.DecisionSend; got != ok {
			t.Errorf("%+v to %s: send = %v, want %v", sender, addr, got, ok)
		}
	}
}

// TestAgentPeople: an item of an agent is for the admins and for each other
// person with an id that the contact rule of the agent allows. A job takes
// the people of its owner agent.
func TestAgentPeople(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	svc := workspaces.New(openTest(t))
	root := t.TempDir()
	writeFile(t, filepath.Join(root, "agents", "ops", "AGENT.md"), "---\ndescription: Test agent.\ncontacts: [agent@x.io, \"slack-x:U9\", \"@partner.io\"]\n---\n\nOps.\n")
	writeFile(t, filepath.Join(root, "agents", "ops", "digest", "JOB.md"), "---\nharness: fake\ncontacts: [job@x.io]\n---\n\nDo work.\n")
	writeFile(t, filepath.Join(root, "agents", "wide", "AGENT.md"), "---\ndescription: Wide agent.\ncontacts: [workspace, agent@x.io]\n---\n\nWide.\n")
	writeFile(t, filepath.Join(root, "agents", "strict", "AGENT.md"), "---\ndescription: Strict agent.\n---\n\nStrict.\n")
	writeFile(t, filepath.Join(root, "agents", "broken", "AGENT.md"), "---\ndescription: Broken.\ncontacts: [\"*\"]\n---\n\nBroken.\n")
	ws, err := svc.AddWith(ctx, workspaces.AddOpts{Path: root, Name: "demo", People: []audience.Person{
		{Name: "Fritz", IDs: []string{"boss@x.io", "slack-x:U1"}, Role: audience.RoleAdmin},
		{Name: "Emma", IDs: []string{"emma@y.io", "slack-x:U9"}},
		{Name: "Ana", IDs: []string{"ana@partner.io"}},
		{Name: "Agent", IDs: []string{"agent@x.io"}},
		{Name: "Walter", IDs: []string{"ws@x.io"}},
		{Name: "Leo", IDs: []string{"leo@y.io", "slack-x:U2"}},
	}})
	if err != nil {
		t.Fatal(err)
	}
	list := []string{"ws@x.io"}
	if _, err = svc.Patch(ctx, ws.ID, workspaces.Patch{Contacts: &list}); err != nil {
		t.Fatal(err)
	}
	ops := []string{"Fritz", "Emma", "Ana", "Agent"}
	for _, tc := range []struct {
		name  string
		agent string
		want  []string
		err   error
	}{
		{"the admins, then a member with a channel id in the list", "ops", ops, nil},
		{"the workspace contacts pass a workspace rule", "wide", []string{"Fritz", "Agent", "Walter"}, nil},
		{"no contacts give the admins only", "strict", []string{"Fritz"}, nil},
		{"a job takes the people of its owner agent", "ops/digest", ops, nil},
		{"unknown agent", "nobody", nil, workspaces.ErrNoAgent},
		{"an agent file that does not parse", "broken", nil, workspaces.ErrNoAgent},
	} {
		got, err := svc.AgentPeople(ctx, ws.ID, tc.agent)
		if tc.err != nil {
			if !errors.Is(err, tc.err) {
				t.Errorf("%s: err %v, want %v", tc.name, err, tc.err)
			}
			continue
		}
		if err != nil || !slices.Equal(got, tc.want) {
			t.Errorf("%s: people %v, %v; want %v", tc.name, got, err, tc.want)
		}
	}
	// The id of a job and the id of its owner agent give the same people as the names.
	row, err := svc.FindJob(ctx, ws.ID, "ops/digest", "")
	if err != nil {
		t.Fatal(err)
	}
	for _, ref := range []string{row.ID, row.OwnerID} {
		if got, err := svc.AgentPeople(ctx, ws.ID, ref); err != nil || !slices.Equal(got, ops) {
			t.Errorf("by id %s: people %v, %v; want %v", ref, got, err, ops)
		}
	}
	if _, err := svc.AgentPeople(ctx, "ws_none", "ops"); !errors.Is(err, workspaces.ErrNotFound) {
		t.Errorf("unknown workspace: err %v, want ErrNotFound", err)
	}
}
