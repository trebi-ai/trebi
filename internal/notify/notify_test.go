package notify_test

import (
	"context"
	"reflect"
	"strings"
	"testing"
	"time"

	"github.com/trebi-ai/trebi/internal/notify"
	"gopkg.in/yaml.v3"
)

type layer struct {
	route []notify.Step
	set   bool
	// alerts holds the group switches.
	alerts  notify.Alerts
	owner   string
	isAgent bool
}

func (l layer) values() notify.LayerValues {
	a := l.alerts
	return notify.LayerValues{Route: l.route, RouteSet: l.set, Alerts: a, AlertsSet: !a.Empty(), Owner: l.owner, Agent: l.isAgent}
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
	wa := []notify.Step{{Via: "whatsapp", To: "+1555"}, {Via: "email", To: "ops@acme.com"}}
	for _, tc := range []struct {
		name    string
		layers  fakeLayers
		sc      notify.Scope
		emailOn func() bool
		source  notify.Layer
		steps   []notify.ResolvedStep
	}{
		{
			name: "no layer set gives no route: each person has an order", layers: fakeLayers{},
			sc: notify.Scope{WorkspaceID: "ws"}, emailOn: on, source: notify.LayerDefault,
			steps: []notify.ResolvedStep{},
		},
		{
			name: "job wins and sends its explicit steps",
			layers: fakeLayers{
				job: layer{route: wa, set: true, owner: "cmo"},
				ws:  layer{route: []notify.Step{{Via: "email", To: "ws@acme.com"}}, set: true},
			},
			sc: notify.Scope{WorkspaceID: "ws", Job: "deploy"}, emailOn: on, source: notify.LayerJob,
			steps: []notify.ResolvedStep{
				{Step: wa[0], Targets: []string{"+1555"}},
				{Step: wa[1], Targets: []string{"ops@acme.com"}},
			},
		},
		{
			name: "the owner agent is a layer",
			layers: fakeLayers{
				job:   layer{set: false, owner: "cmo"},
				agent: layer{route: wa, set: true},
			},
			sc: notify.Scope{WorkspaceID: "ws", Job: "deploy"}, emailOn: on, source: notify.LayerAgent,
			steps: []notify.ResolvedStep{
				{Step: wa[0], Targets: []string{"+1555"}},
				{Step: wa[1], Targets: []string{"ops@acme.com"}},
			},
		},
		{
			name:   "an empty list is set and sends nothing",
			layers: fakeLayers{ws: layer{route: []notify.Step{}, set: true}, global: layer{route: wa, set: true}},
			sc:     notify.Scope{WorkspaceID: "ws"}, emailOn: on, source: notify.LayerWorkspace,
			steps: []notify.ResolvedStep{},
		},
		{
			name:   "problems",
			layers: fakeLayers{global: layer{route: []notify.Step{{Via: "slack", To: "#ops"}, {Via: "discord", To: "c1"}, {Via: "telegram", To: "t1"}, {Via: "signal", To: "s1"}, {Via: "email", To: "ops@acme.com"}}, set: true}},
			sc:     notify.Scope{}, emailOn: off, source: notify.LayerGlobal,
			steps: []notify.ResolvedStep{
				{Step: notify.Step{Via: "slack", To: "#ops"}, Targets: []string{"#ops"}, Problem: notify.ProblemNoConn},
				{Step: notify.Step{Via: "discord", To: "c1"}, Targets: []string{"c1"}, Problem: notify.ProblemNoChan},
				{Step: notify.Step{Via: "telegram", To: "t1"}, Targets: []string{"t1"}, Problem: notify.ProblemDown},
				{Step: notify.Step{Via: "signal", To: "s1"}, Targets: []string{"s1"}, Problem: notify.ProblemScope},
				{Step: notify.Step{Via: "email", To: "ops@acme.com"}, Targets: []string{"ops@acme.com"}, Problem: notify.ProblemEmail},
			},
		},
		{
			name: "an address folds case",
			layers: fakeLayers{
				global: layer{route: []notify.Step{{Via: "email", To: "Ops@Acme.com "}}, set: true},
			},
			sc: notify.Scope{}, emailOn: on, source: notify.LayerGlobal,
			steps: []notify.ResolvedStep{{Step: notify.Step{Via: "email", To: "Ops@Acme.com "}, Targets: []string{"ops@acme.com"}}},
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			r := notify.NewResolver(tc.layers, fakeChannels{"whatsapp": "chat", "discord": "", "telegram": "down", "signal": "scope"}, tc.emailOn)
			got := r.Resolve(context.Background(), tc.sc)
			if got.Source != tc.source {
				t.Errorf("source %s, want %s", got.Source, tc.source)
			}
			if !reflect.DeepEqual(got.Steps, tc.steps) {
				t.Errorf("steps %+v\nwant  %+v", got.Steps, tc.steps)
			}
		})
	}
}

func TestResolveRouteAndLevels(t *testing.T) {
	t.Parallel()
	wa := []notify.Step{{Via: "whatsapp", To: "+1555"}, {Via: "email", To: "ops@acme.com"}}
	layers := fakeLayers{
		job:    layer{route: wa, set: true, owner: "cmo"},
		ws:     layer{route: []notify.Step{{Via: "email", To: "ws@acme.com"}}, set: true},
		global: layer{route: []notify.Step{{Via: "email", To: "ops@acme.com"}}, set: true},
	}
	r := notify.NewResolver(layers, fakeChannels{"whatsapp": "chat"}, on)
	// A frozen route replaces the layers, and Source is then empty.
	got := r.ResolveRoute(context.Background(), notify.Scope{WorkspaceID: "ws", Job: "deploy"}, wa[1:])
	if got.Source != "" || len(got.Steps) != 1 || got.Steps[0].To != "ops@acme.com" {
		t.Fatalf("frozen route: %+v", got)
	}
	// A nil frozen route is an empty route.
	if got := r.ResolveRoute(context.Background(), notify.Scope{WorkspaceID: "ws"}, nil); got.Source != "" || len(got.Steps) != 0 {
		t.Fatalf("nil frozen route: %+v", got)
	}
	// The level of a kind follows the layers, with a frozen route too.
	if st := r.Level(context.Background(), notify.Scope{WorkspaceID: "ws", Kind: "run_failed"}); st.Level != notify.LevelMessage || st.Source != notify.LayerDefault {
		t.Errorf("level in a workspace: %+v", st)
	}
}

func TestResolverChannelProblem(t *testing.T) {
	t.Parallel()
	r := notify.NewResolver(fakeLayers{}, fakeChannels{"wa": "down", "ok": "chat"}, on)
	if got := r.ChannelProblem("wa", "ws"); got != notify.ProblemDown {
		t.Errorf("wa: %q", got)
	}
	if got := r.ChannelProblem("ok", "ws"); got != "" {
		t.Errorf("ok: %q", got)
	}
	if got := notify.NewResolver(fakeLayers{}, nil, on).ChannelProblem("ok", "ws"); got != "" {
		t.Errorf("no channels: %q", got)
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
	steps, err := notify.ParseSteps(node("- {via: whatsapp, to: '+1555'}\n- {via: email, to: ops@acme.com}\n"))
	if err != nil || len(steps) != 2 || steps[0].To != "+1555" || steps[1].Via != "email" || steps[1].To != "ops@acme.com" {
		t.Fatalf("steps %+v %v", steps, err)
	}
	if steps, err := notify.ParseSteps(node("[]")); err != nil || steps == nil || len(steps) != 0 {
		t.Fatalf("empty list %v %v", steps, err)
	}
	for src, want := range map[string]string{
		"[email, whatsapp]":                               "the channel list is removed",
		"- {to: a@b.co}":                                  "via is required",
		"- {via: Bad_Name, to: x}":                        "want email or a connector name",
		"- {via: whatsapp}":                               "to is required",
		"- {via: email}":                                  "to is required",
		"- {via: email, to: nobody}":                      "want an address",
		"- {via: email, to: contact}":                     "the token is removed",
		"- {via: email, to: recipients}":                  "the token is removed",
		"- {via: email, to: ADMINS}":                      "the token is removed",
		"- {via: email, cc: a@b.co}":                      "unknown key",
		strings.Repeat("- {via: email, to: a@b.co}\n", 9): "at most 8",
	} {
		if _, err := notify.ParseSteps(node(src)); err == nil || !strings.Contains(err.Error(), want) {
			t.Errorf("%q: err %v, want %q", src, err, want)
		}
	}
}

func TestQuietWindow(t *testing.T) {
	t.Parallel()
	night := &notify.Quiet{From: "22:00", To: "07:00", Zone: "UTC"}
	day := &notify.Quiet{From: "12:00", To: "13:00", Zone: "UTC"}
	at := func(h, m int) time.Time { return time.Date(2026, 12, 20, h, m, 0, 0, time.UTC) }
	for _, tc := range []struct {
		name  string
		q     *notify.Quiet
		now   time.Time
		quiet bool
		end   time.Time
	}{
		{"no quiet hours", nil, at(23, 0), false, time.Time{}},
		{"a bad time", &notify.Quiet{From: "x", To: "07:00"}, at(23, 0), false, time.Time{}},
		{"from is to", &notify.Quiet{From: "07:00", To: "07:00"}, at(23, 0), false, time.Time{}},
		{"the evening of a night window", night, at(23, 0), true, time.Date(2026, 12, 21, 7, 0, 0, 0, time.UTC)},
		{"the morning of a night window", night, at(3, 30), true, at(7, 0)},
		{"before a night window", night, at(21, 59), false, time.Time{}},
		{"the end of a night window", night, at(7, 0), false, time.Time{}},
		{"inside a day window", day, at(12, 30), true, at(13, 0)},
		{"outside a day window", day, at(13, 0), false, time.Time{}},
		{"the last minute of a day window", day, at(12, 59), true, at(13, 0)},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			quiet, end := tc.q.Window(tc.now)
			if quiet != tc.quiet || !end.Equal(tc.end) {
				t.Errorf("Window(%s) = %v, %v; want %v, %v", tc.now.Format("15:04"), quiet, end, tc.quiet, tc.end)
			}
		})
	}
	// A zone moves the window: 23:00 in Tokyo is 14:00 in UTC.
	tokyo := &notify.Quiet{From: "22:00", To: "07:00", Zone: "Asia/Tokyo"}
	if quiet, _ := tokyo.Window(time.Date(2026, 12, 20, 14, 0, 0, 0, time.UTC)); !quiet {
		t.Errorf("23:00 in Tokyo is in the quiet hours")
	}
}

func on() bool { return true }

func off() bool { return false }
