package notify_test

import (
	"context"
	"reflect"
	"strings"
	"testing"

	"github.com/trebi-ai/trebi/internal/notify"
	"gopkg.in/yaml.v3"
)

type layer struct {
	route []notify.Step
	set   bool
	// contact is the alerts.to list; alerts holds the group switches.
	contact []string
	alerts  notify.Alerts
	owner   string
	admins  []string
	isAgent bool
}

func (l layer) values() notify.LayerValues {
	a := l.alerts
	if len(l.contact) > 0 {
		a.To = l.contact
	}
	return notify.LayerValues{Route: l.route, RouteSet: l.set, Alerts: a, AlertsSet: !a.Empty(), Owner: l.owner, Agent: l.isAgent, Admins: l.admins}
}

type fakeLayers struct {
	job, agent, ws, global layer
	// byWS answers WorkspaceLayer by workspace id when set.
	byWS map[string]layer
}

func (f fakeLayers) JobLayer(context.Context, string, string) notify.LayerValues {
	return f.job.values()
}

func (f fakeLayers) AgentLayer(context.Context, string, string) notify.LayerValues {
	return f.agent.values()
}

func (f fakeLayers) WorkspaceLayer(_ context.Context, ws string) notify.LayerValues {
	if f.byWS != nil {
		return f.byWS[ws].values()
	}
	return f.ws.values()
}

func (f fakeLayers) Global() notify.LayerValues { return f.global.values() }

// fakeChannels maps a connector name to "chat", "down", "scope", or "" (no
// channel).
type fakeChannels map[string]string

func (f fakeChannels) ChannelProblem(name, _ string) string {
	st, ok := f[name]
	switch {
	case !ok:
		return notify.ProblemNoConn
	case st == "":
		return notify.ProblemNoChan
	case st == "down":
		return notify.ProblemDown
	case st == "scope":
		return notify.ProblemScope
	}
	return ""
}

func TestResolve(t *testing.T) {
	t.Parallel()
	wa := []notify.Step{{Via: "whatsapp", To: "+1555"}, {Via: "email"}}
	admins := layer{admins: []string{"Root@Example.com"}}
	for _, tc := range []struct {
		name    string
		layers  fakeLayers
		sc      notify.Scope
		emailOn func() bool
		source  notify.Layer
		steps   []notify.ResolvedStep
		contact []string
		csource notify.Layer
	}{
		{
			name: "default route mails the workspace admins", layers: fakeLayers{ws: admins},
			sc: notify.Scope{WorkspaceID: "ws"}, emailOn: on, source: notify.LayerDefault,
			steps:   []notify.ResolvedStep{{Step: notify.Step{Via: "email", To: "recipients"}, Targets: []string{"root@example.com"}}},
			contact: []string{"root@example.com"}, csource: notify.LayerDefault,
		},
		{
			name: "default route mails the people of the item", layers: fakeLayers{ws: admins},
			sc: notify.Scope{WorkspaceID: "ws", People: []string{"emma@example.com", "Emma@Example.com"}}, emailOn: on, source: notify.LayerDefault,
			steps:   []notify.ResolvedStep{{Step: notify.Step{Via: "email", To: "recipients"}, Targets: []string{"emma@example.com"}}},
			contact: []string{"emma@example.com"}, csource: notify.LayerDefault,
		},
		{
			name: "the alerts.to of a layer wins over the people of the item",
			layers: fakeLayers{
				job: layer{route: wa, set: true, owner: "cmo", contact: []string{"job@example.com"}},
				ws:  admins,
			},
			sc: notify.Scope{WorkspaceID: "ws", Job: "deploy", People: []string{"emma@example.com"}}, emailOn: on, source: notify.LayerJob,
			steps: []notify.ResolvedStep{
				{Step: wa[0], Targets: []string{"+1555"}},
				{Step: wa[1], Targets: []string{"job@example.com"}},
			},
			contact: []string{"job@example.com"}, csource: notify.LayerJob,
		},
		{
			name: "the admins token stays the admins beside the people of the item",
			layers: fakeLayers{
				job: layer{route: []notify.Step{{Via: "email", To: "admins"}}, set: true, owner: "cmo"},
				ws:  admins,
			},
			sc: notify.Scope{WorkspaceID: "ws", Job: "deploy", People: []string{"emma@example.com"}}, emailOn: on, source: notify.LayerJob,
			steps:   []notify.ResolvedStep{{Step: notify.Step{Via: "email", To: "admins"}, Targets: []string{"root@example.com"}}},
			contact: []string{"emma@example.com"}, csource: notify.LayerDefault,
		},
		{
			name: "job wins and names its owner",
			layers: fakeLayers{
				job:   layer{route: wa, set: true, owner: "cmo"},
				agent: layer{route: []notify.Step{{Via: "email"}}, set: true, contact: []string{"cmo@example.com", "admins"}},
				ws:    admins,
			},
			sc: notify.Scope{WorkspaceID: "ws", Job: "deploy"}, emailOn: on, source: notify.LayerJob,
			steps: []notify.ResolvedStep{
				{Step: wa[0], Targets: []string{"+1555"}},
				{Step: wa[1], Targets: []string{"cmo@example.com", "root@example.com"}},
			},
			contact: []string{"cmo@example.com", "root@example.com"}, csource: notify.LayerAgent,
		},
		{
			name:   "an empty list is set and sends nothing",
			layers: fakeLayers{ws: layer{route: []notify.Step{}, set: true}, global: layer{route: wa, set: true}},
			sc:     notify.Scope{WorkspaceID: "ws"}, emailOn: on, source: notify.LayerWorkspace,
			steps: []notify.ResolvedStep{}, contact: []string{}, csource: notify.LayerDefault,
		},
		{
			name:   "problems",
			layers: fakeLayers{global: layer{route: []notify.Step{{Via: "slack", To: "#ops"}, {Via: "discord", To: "c1"}, {Via: "telegram", To: "t1"}, {Via: "signal", To: "s1"}, {Via: "email", To: "admins"}}, set: true}},
			sc:     notify.Scope{}, emailOn: off, source: notify.LayerGlobal,
			steps: []notify.ResolvedStep{
				{Step: notify.Step{Via: "slack", To: "#ops"}, Targets: []string{"#ops"}, Problem: notify.ProblemNoConn},
				{Step: notify.Step{Via: "discord", To: "c1"}, Targets: []string{"c1"}, Problem: notify.ProblemNoChan},
				{Step: notify.Step{Via: "telegram", To: "t1"}, Targets: []string{"t1"}, Problem: notify.ProblemDown},
				{Step: notify.Step{Via: "signal", To: "s1"}, Targets: []string{"s1"}, Problem: notify.ProblemScope},
				{Step: notify.Step{Via: "email", To: "admins"}, Targets: []string{}, Problem: notify.ProblemEmail},
			},
			contact: []string{}, csource: notify.LayerDefault,
		},
		{
			name:   "no recipient",
			layers: fakeLayers{},
			sc:     notify.Scope{WorkspaceID: "ws"}, emailOn: on, source: notify.LayerDefault,
			steps:   []notify.ResolvedStep{{Step: notify.Step{Via: "email", To: "recipients"}, Targets: []string{}, Problem: notify.ProblemNoAddr}},
			contact: []string{}, csource: notify.LayerDefault,
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			r := notify.NewResolver(tc.layers, fakeChannels{"whatsapp": "chat", "discord": "", "telegram": "down", "signal": "scope"}, tc.emailOn)
			got := r.Resolve(context.Background(), tc.sc)
			if got.Source != tc.source || got.RecipientsSource != tc.csource {
				t.Errorf("source %s/%s, want %s/%s", got.Source, got.RecipientsSource, tc.source, tc.csource)
			}
			if !reflect.DeepEqual(got.Steps, tc.steps) {
				t.Errorf("steps %+v\nwant  %+v", got.Steps, tc.steps)
			}
			if !reflect.DeepEqual(got.Recipients, tc.contact) {
				t.Errorf("contact %v, want %v", got.Recipients, tc.contact)
			}
		})
	}
}

func TestResolveAdmins(t *testing.T) {
	t.Parallel()
	ws := layer{admins: []string{"a@example.com", "B@example.com"}}
	for _, tc := range []struct {
		name    string
		layers  fakeLayers
		sc      notify.Scope
		to      string
		contact []string
		csource notify.Layer
	}{
		{"recipients unset gives the workspace admins", fakeLayers{ws: ws}, notify.Scope{WorkspaceID: "ws"}, "recipients",
			[]string{"a@example.com", "b@example.com"}, notify.LayerDefault},
		{"to admins gives the workspace admins", fakeLayers{ws: layer{admins: ws.admins, contact: []string{"c@example.com"}}},
			notify.Scope{WorkspaceID: "ws"}, "admins", []string{"c@example.com"}, notify.LayerWorkspace},
		{"agent recipients win", fakeLayers{ws: ws, agent: layer{contact: []string{"agent@example.com"}}},
			notify.Scope{WorkspaceID: "ws", Agent: "cmo"}, "recipients", []string{"agent@example.com"}, notify.LayerAgent},
		{"job recipients win", fakeLayers{ws: ws, agent: layer{contact: []string{"agent@example.com"}}, job: layer{contact: []string{"job@example.com"}}},
			notify.Scope{WorkspaceID: "ws", Job: "j", Agent: "cmo"}, "recipients", []string{"job@example.com"}, notify.LayerJob},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			tc.layers.global = layer{route: []notify.Step{{Via: "email", To: tc.to}}, set: true}
			got := notify.NewResolver(tc.layers, nil, on).Resolve(context.Background(), tc.sc)
			if !reflect.DeepEqual(got.Recipients, tc.contact) || got.RecipientsSource != tc.csource {
				t.Errorf("contact %v from %s, want %v from %s", got.Recipients, got.RecipientsSource, tc.contact, tc.csource)
			}
			if want := []string{"a@example.com", "b@example.com"}; !reflect.DeepEqual(got.Admins, want) {
				t.Errorf("admins %v, want %v", got.Admins, want)
			}
			if tc.to == "admins" && !reflect.DeepEqual(got.Steps[0].Targets, got.Admins) {
				t.Errorf("targets %v, want the admins %v", got.Steps[0].Targets, got.Admins)
			}
		})
	}
}

func TestResolveFanOut(t *testing.T) {
	t.Parallel()
	byWS := map[string]layer{
		"a": {admins: []string{"x@example.com", "shared@example.com"}},
		"b": {admins: []string{"Shared@example.com", "y@example.com"}},
		"c": {},
	}
	global := layer{route: []notify.Step{{Via: "email", To: "admins"}}, set: true}
	for _, tc := range []struct {
		name    string
		sc      notify.Scope
		admins  []string
		problem string
		source  notify.Layer
	}{
		{"union once", notify.Scope{Workspaces: []string{"a", "b"}}, []string{"x@example.com", "shared@example.com", "y@example.com"}, "", notify.LayerGlobal},
		{"one workspace", notify.Scope{Workspaces: []string{"b"}}, []string{"shared@example.com", "y@example.com"}, "", notify.LayerGlobal},
		{"no admin gives no_contact", notify.Scope{Workspaces: []string{"c"}}, []string{}, notify.ProblemNoAddr, notify.LayerGlobal},
		{"no workspace gives no_contact", notify.Scope{}, []string{}, notify.ProblemNoAddr, notify.LayerGlobal},
		{"workspace id ignores the set", notify.Scope{WorkspaceID: "b", Workspaces: []string{"a"}}, []string{"shared@example.com", "y@example.com"}, "", notify.LayerGlobal},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			got := notify.NewResolver(fakeLayers{byWS: byWS, global: global}, nil, on).Resolve(context.Background(), tc.sc)
			if !reflect.DeepEqual(got.Admins, tc.admins) || !reflect.DeepEqual(got.Recipients, tc.admins) {
				t.Errorf("admins %v contact %v, want %v", got.Admins, got.Recipients, tc.admins)
			}
			if got.Source != tc.source || got.RecipientsSource != notify.LayerDefault {
				t.Errorf("source %s/%s", got.Source, got.RecipientsSource)
			}
			if got.Steps[0].Problem != tc.problem {
				t.Errorf("problem %q, want %q", got.Steps[0].Problem, tc.problem)
			}
		})
	}
}

func TestParseSteps(t *testing.T) {
	t.Parallel()
	node := func(src string) *yaml.Node {
		var doc yaml.Node
		if err := yaml.Unmarshal([]byte(src), &doc); err != nil {
			t.Fatal(err)
		}
		return doc.Content[0]
	}
	steps, err := notify.ParseSteps(node("- {via: whatsapp, to: '+1555'}\n- via: email\n"))
	if err != nil || len(steps) != 2 || steps[0].To != "+1555" || steps[1].Via != "email" {
		t.Fatalf("steps %+v %v", steps, err)
	}
	if steps, err := notify.ParseSteps(node("[]")); err != nil || steps == nil || len(steps) != 0 {
		t.Fatalf("empty list %v %v", steps, err)
	}
	for src, want := range map[string]string{
		"[email, whatsapp]":                   "the channel list is removed",
		"- {to: a@b.co}":                      "via is required",
		"- {via: Bad_Name, to: x}":            "want email or a connector name",
		"- {via: whatsapp}":                   "to is required",
		"- {via: email, to: nobody}":          "want an address",
		"- {via: email, to: contact}":         "renamed to recipients",
		"- {via: email, cc: a@b.co}":          "unknown key",
		strings.Repeat("- {via: email}\n", 9): "at most 8",
	} {
		if _, err := notify.ParseSteps(node(src)); err == nil || !strings.Contains(err.Error(), want) {
			t.Errorf("%q: err %v, want %q", src, err, want)
		}
	}
}

func on() bool { return true }

func off() bool { return false }
