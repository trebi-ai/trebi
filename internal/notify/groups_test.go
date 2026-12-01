package notify_test

import (
	"context"
	"reflect"
	"strings"
	"testing"

	"github.com/trebi-ai/trebi/internal/notify"
	"gopkg.in/yaml.v3"
)

func TestGroupsOrderAndLabels(t *testing.T) {
	t.Parallel()
	var names, labels []string
	for _, g := range notify.Groups() {
		names = append(names, string(g.Group))
		labels = append(labels, g.Label)
		if g.Description == "" || len(g.Kinds) == 0 {
			t.Errorf("group %q is incomplete", g.Group)
		}
	}
	if want := "failures waiting health usage updates email"; strings.Join(names, " ") != want {
		t.Fatalf("order %v", names)
	}
	if want := "Failures|Waiting for you|Health|Usage and budget|Updates|Email held"; strings.Join(labels, "|") != want {
		t.Fatalf("labels %v", labels)
	}
	// The result is a copy.
	notify.Groups()[0].Kinds[0] = "x"
	if notify.Groups()[0].Kinds[0] == "x" {
		t.Fatal("Groups returns shared slices")
	}
}

func TestGroupOfUnknown(t *testing.T) {
	t.Parallel()
	if g, ok := notify.GroupOf("run_failed"); !ok || g != notify.GroupFailures {
		t.Fatalf("run_failed: %q %v", g, ok)
	}
	if _, ok := notify.GroupOf("nope"); ok {
		t.Fatal("unknown kind has a group")
	}
	if g, ok := notify.ParseGroup(" Usage "); !ok || g != notify.GroupUsage {
		t.Fatalf("ParseGroup: %q %v", g, ok)
	}
	if _, ok := notify.ParseGroup("nope"); ok {
		t.Fatal("unknown group parsed")
	}
}

func TestParseAlerts(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name string
		doc  string
		want notify.Alerts
		set  bool
		err  string
	}{
		{name: "absent"},
		{name: "empty map", doc: "{}", set: true},
		{name: "all keys", doc: "{to: [A@b.co, admins], off: [updates, Usage], on: [health]}", set: true,
			want: notify.Alerts{To: []string{"a@b.co", "admins"}, Off: []notify.Group{"updates", "usage"}, On: []notify.Group{"health"}}},
		{name: "to as string", doc: "{to: a@b.co}", set: true, want: notify.Alerts{To: []string{"a@b.co"}}},
		{name: "unknown key", doc: "{mute: [usage]}", err: "unknown key"},
		{name: "unknown group", doc: "{off: [nope]}", err: `unknown group "nope"`},
		{name: "both lists", doc: "{off: [usage], on: [usage]}", err: "usage"},
		{name: "bad address", doc: "{to: nobody}", err: "want an address"},
		{name: "not a map", doc: "[usage]", err: "alerts"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			var v any
			if tc.doc != "" {
				var n yaml.Node
				if err := yaml.Unmarshal([]byte(tc.doc), &n); err != nil {
					t.Fatal(err)
				}
				v = n.Content[0]
			}
			got, set, err := notify.ParseAlerts(v)
			if tc.err != "" {
				if err == nil || !strings.Contains(err.Error(), tc.err) {
					t.Fatalf("err %v, want %q", err, tc.err)
				}
				return
			}
			if err != nil || set != tc.set || !reflect.DeepEqual(got, tc.want) {
				t.Fatalf("got %+v set=%v err=%v", got, set, err)
			}
		})
	}
	// A JSON map parses the same way.
	got, set, err := notify.ParseAlerts(map[string]any{"off": []any{"usage"}})
	if err != nil || !set || !reflect.DeepEqual(got.Off, []notify.Group{notify.GroupUsage}) {
		t.Fatalf("map: %+v %v %v", got, set, err)
	}
	if text := (notify.Alerts{To: []string{"a@b.co"}, Off: []notify.Group{"updates"}}).Text(); text != `{to: ["a@b.co"], off: [updates]}` {
		t.Fatalf("text %q", text)
	}
}

func TestResolveAlertsChain(t *testing.T) {
	t.Parallel()
	off := func(g ...notify.Group) layer { return layer{alerts: notify.Alerts{Off: g}} }
	for _, tc := range []struct {
		name   string
		layers fakeLayers
		sc     notify.Scope
		group  notify.Group
		want   string
	}{
		{"none names it", fakeLayers{}, notify.Scope{WorkspaceID: "ws"}, notify.GroupUsage, "on/default"},
		{"workspace off", fakeLayers{ws: off("usage")}, notify.Scope{WorkspaceID: "ws"}, notify.GroupUsage, "off/workspace"},
		{"agent on beats workspace off", fakeLayers{ws: off("usage"), agent: layer{alerts: notify.Alerts{On: []notify.Group{"usage"}}}},
			notify.Scope{WorkspaceID: "ws", Agent: "cmo"}, notify.GroupUsage, "on/agent"},
		{"job off beats agent on", fakeLayers{agent: layer{alerts: notify.Alerts{On: []notify.Group{"usage"}}}, job: off("usage")},
			notify.Scope{WorkspaceID: "ws", Agent: "cmo", Job: "j"}, notify.GroupUsage, "off/job"},
		{"other group untouched", fakeLayers{ws: off("usage")}, notify.Scope{WorkspaceID: "ws"}, notify.GroupHealth, "on/default"},
		{"global has no groups", fakeLayers{global: off("usage")}, notify.Scope{WorkspaceID: "ws"}, notify.GroupUsage, "on/default"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			got := notify.NewResolver(tc.layers, nil, on).Resolve(context.Background(), tc.sc)
			if len(got.Alerts) != 6 || states(got)[tc.group] != tc.want {
				t.Fatalf("%s = %q (%v)", tc.group, states(got)[tc.group], got.Alerts)
			}
		})
	}
}

func TestResolveMutedKind(t *testing.T) {
	t.Parallel()
	layers := fakeLayers{ws: layer{alerts: notify.Alerts{Off: []notify.Group{notify.GroupUsage}}}}
	r := notify.NewResolver(layers, nil, on)
	got := r.Resolve(context.Background(), notify.Scope{WorkspaceID: "ws", Kind: "usage_warning"})
	if !got.Muted || got.MutedBy != notify.LayerWorkspace || got.MutedGroup != notify.GroupUsage {
		t.Fatalf("muted %v by %q group %q", got.Muted, got.MutedBy, got.MutedGroup)
	}
	for _, kind := range []string{"run_failed", "", "unknown_kind"} {
		if got := r.Resolve(context.Background(), notify.Scope{WorkspaceID: "ws", Kind: kind}); got.Muted {
			t.Errorf("kind %q is muted", kind)
		}
	}
}

func TestResolveAgentRunSourceIsAgent(t *testing.T) {
	t.Parallel()
	agentRun := layer{isAgent: true, alerts: notify.Alerts{To: []string{"a@b.co"}, Off: []notify.Group{notify.GroupUsage}}}
	layers := fakeLayers{job: agentRun, ws: layer{admins: []string{"w@b.co"}}}
	layers.global = layer{route: []notify.Step{{Via: "email", To: "recipients"}}, set: true}
	got := notify.NewResolver(layers, nil, on).Resolve(context.Background(), notify.Scope{WorkspaceID: "ws", Job: "j"})
	if got.RecipientsSource != notify.LayerAgent || states(got)[notify.GroupUsage] != "off/agent" {
		t.Fatalf("source %s, states %v", got.RecipientsSource, states(got))
	}
}

func TestResolveRouteKeepsMuted(t *testing.T) {
	t.Parallel()
	layers := fakeLayers{ws: layer{alerts: notify.Alerts{Off: []notify.Group{notify.GroupUsage}}}}
	r := notify.NewResolver(layers, nil, on)
	sc := notify.Scope{WorkspaceID: "ws", Kind: "usage_warning"}
	got := r.ResolveRoute(context.Background(), sc, []notify.Step{{Via: "email"}})
	if !got.Muted || got.MutedGroup != notify.GroupUsage {
		t.Fatalf("ResolveRoute dropped the mute: %+v", got)
	}
}

func TestResolveFanOutMuted(t *testing.T) {
	t.Parallel()
	mute := notify.Alerts{Off: []notify.Group{notify.GroupWaiting}}
	byWS := map[string]layer{
		"a": {admins: []string{"a@b.co"}, alerts: mute},
		"b": {admins: []string{"b@b.co"}},
	}
	global := layer{route: []notify.Step{{Via: "email", To: "admins"}}, set: true}
	r := notify.NewResolver(fakeLayers{byWS: byWS, global: global}, nil, on)
	got := r.Resolve(context.Background(), notify.Scope{Workspaces: []string{"a", "b"}, Kind: "waiting"})
	if got.Muted || !reflect.DeepEqual(got.Admins, []string{"b@b.co"}) {
		t.Fatalf("one muted: muted=%v admins=%v", got.Muted, got.Admins)
	}
	byWS["b"] = layer{admins: []string{"b@b.co"}, alerts: mute}
	got = r.Resolve(context.Background(), notify.Scope{Workspaces: []string{"a", "b"}, Kind: "waiting"})
	if !got.Muted || got.MutedBy != notify.LayerWorkspace || got.MutedGroup != notify.GroupWaiting {
		t.Fatalf("all muted: %+v", got)
	}
}

func states(r notify.Resolved) map[notify.Group]string {
	out := map[notify.Group]string{}
	for _, s := range r.Alerts {
		on := "off"
		if s.On {
			on = "on"
		}
		out[s.Group] = on + "/" + string(s.Source)
	}
	return out
}
