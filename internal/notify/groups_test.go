package notify_test

import (
	"context"
	"reflect"
	"slices"
	"strings"
	"testing"

	"github.com/trebi-ai/trebi/internal/notify"
	"gopkg.in/yaml.v3"
)

// TestGroupAdminOnly: a member has no part in failures, health, usage, or
// updates. The other two groups reach a member too.
func TestGroupAdminOnly(t *testing.T) {
	t.Parallel()
	if len(notify.Groups()) != 6 {
		t.Fatalf("groups %d, want 6: the table below needs each one", len(notify.Groups()))
	}
	for _, tc := range []struct {
		group notify.Group
		want  bool
	}{
		{notify.GroupFailures, true},
		{notify.GroupNeedsYou, false},
		{notify.GroupHealth, true},
		{notify.GroupUsage, true},
		{notify.GroupUpdates, true},
		{notify.GroupEmail, false},
	} {
		if got := tc.group.AdminOnly(); got != tc.want {
			t.Errorf("%s.AdminOnly() = %v, want %v", tc.group, got, tc.want)
		}
	}
	if (notify.Group("")).AdminOnly() || notify.Group("other").AdminOnly() {
		t.Error("an unknown group is not admin-only")
	}
}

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
	if want := "failures needs_you health usage updates email"; strings.Join(names, " ") != want {
		t.Fatalf("order %v", names)
	}
	if want := "Failures|Waiting for you|Health|Usage and budget|Updates|Email held"; strings.Join(labels, "|") != want {
		t.Fatalf("labels %v", labels)
	}
	// The result is a copy.
	notify.Groups()[0].Kinds[0].Kind = "x"
	if notify.Groups()[0].Kinds[0].Kind == "x" {
		t.Fatal("Groups returns shared slices")
	}
}

func TestKindCatalog(t *testing.T) {
	t.Parallel()
	locked := []string{"waiting", "request", "question", "route_wait", "artifact_access", "app_approval", "send_held", "tool_needed", "email_held", "agent_proposal"}
	banned := []string{"terminal", "cli", "daemon", "cron", "yaml", "env", "harness"}
	seen := map[string]bool{}
	var gotLocked []string
	for _, g := range notify.Groups() {
		if _, ok := notify.ParseGroup(string(g.Group)); !ok {
			t.Errorf("group %q does not parse", g.Group)
		}
		for _, k := range g.Kinds {
			if seen[k.Kind] {
				t.Errorf("kind %q twice", k.Kind)
			}
			seen[k.Kind] = true
			if _, isGroup := notify.ParseGroup(k.Kind); isGroup {
				t.Errorf("name %q is a group and a kind", k.Kind)
			}
			if k.Label == "" {
				t.Errorf("kind %q has no label", k.Kind)
			}
			for _, w := range banned {
				if strings.Contains(strings.ToLower(k.Label), w) {
					t.Errorf("label of %q has %q: %s", k.Kind, w, k.Label)
				}
			}
			if k.Locked {
				gotLocked = append(gotLocked, k.Kind)
			}
		}
	}
	slices.Sort(locked)
	slices.Sort(gotLocked)
	if !slices.Equal(locked, gotLocked) {
		t.Fatalf("locked %v, want %v", gotLocked, locked)
	}
	d, g, ok := notify.KindOf("doctor")
	if !ok || g != notify.GroupHealth || !d.NoMessage || d.Label != "Trebi finds a problem in its setup" {
		t.Fatalf("doctor %+v %q %v", d, g, ok)
	}
}

func TestPresets(t *testing.T) {
	t.Parallel()
	presets := notify.Presets()
	if len(presets) != 2 || presets[0].Preset != "everything" || !presets[0].Alerts.Empty() || presets[1].Preset != "matters" {
		t.Fatalf("presets %+v", presets)
	}
	for _, p := range presets {
		if err := p.Alerts.Validate(); err != nil {
			t.Errorf("%s: %v", p.Preset, err)
		}
		for _, name := range slices.Concat(p.Alerts.On, p.Alerts.Inbox, p.Alerts.Off) {
			if _, _, ok := notify.KindOf(name); !ok {
				t.Errorf("%s: %q is not a kind", p.Preset, name)
			}
		}
		for _, name := range p.Alerts.Off {
			if k, _, _ := notify.KindOf(name); k.Locked {
				t.Errorf("%s: locked kind %q is off", p.Preset, name)
			}
		}
	}
}

func TestGroupsWithStats(t *testing.T) {
	t.Parallel()
	got := notify.GroupsWith(map[string]notify.KindStat{"run_failed": {Today: 3, LastTitle: "Job x failed"}})
	if k := got[0].Kinds[0]; k.Kind != "run_failed" || k.Today != 3 || k.LastTitle != "Job x failed" {
		t.Fatalf("stats %+v", k)
	}
	if k := notify.Groups()[0].Kinds[0]; k.Today != 0 || k.LastTitle != "" {
		t.Fatalf("Groups kept stats %+v", k)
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
		{name: "all keys", doc: "{to: [A@b.co, admins], off: [updates, Usage], on: [health], inbox: [harness_backup]}", set: true,
			want: withTo(lv([]string{"health"}, []string{"harness_backup"}, []string{"updates", "usage"}), "a@b.co", "admins")},
		{name: "kinds and groups", doc: "{inbox: [usage_warning, Usage_Warning], off: [pause_ended]}", set: true,
			want: lv(nil, []string{"usage_warning"}, []string{"pause_ended"})},
		{name: "to as string", doc: "{to: a@b.co}", set: true, want: notify.Alerts{To: []string{"a@b.co"}}},
		{name: "unknown key", doc: "{mute: [usage]}", err: "unknown key"},
		{name: "unknown name", doc: "{off: [nope]}", err: `unknown name "nope"`},
		{name: "both lists", doc: "{off: [usage], on: [usage]}", err: `"usage" is in both on and off`},
		{name: "kind in two lists", doc: "{inbox: [run_failed], on: [run_failed]}", err: `"run_failed" is in both`},
		{name: "locked kind off", doc: "{off: [waiting]}", err: `"waiting" needs a person; use inbox`},
		{name: "locked group off", doc: "{off: [needs_you]}", set: true, want: lv(nil, nil, []string{"needs_you"})},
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
	if err != nil || !set || !reflect.DeepEqual(got.Off, []string{"usage"}) {
		t.Fatalf("map: %+v %v %v", got, set, err)
	}
	a := lv([]string{"health"}, []string{"usage_warning"}, []string{"updates"})
	a.To = []string{"a@b.co"}
	if text := a.Text(); text != `{to: ["a@b.co"], on: [health], inbox: [usage_warning], off: [updates]}` {
		t.Fatalf("text %q", text)
	}
}

func TestParseLevelsRefusesTo(t *testing.T) {
	t.Parallel()
	_, _, err := notify.ParseLevels(map[string]any{"to": []any{"a@b.co"}})
	if err == nil || !strings.Contains(err.Error(), "set recipients on each workspace") {
		t.Fatalf("err %v", err)
	}
	l, set, err := notify.ParseLevels(map[string]any{"off": []any{"pause_ended"}})
	if err != nil || !set || !reflect.DeepEqual(l.Off, []string{"pause_ended"}) {
		t.Fatalf("levels %+v %v %v", l, set, err)
	}
	if err := (notify.Levels{Off: []string{"request"}}).Validate(); err == nil {
		t.Fatal("Validate accepts a locked kind in off")
	}
}

func TestLevelOfKindBeatsGroup(t *testing.T) {
	t.Parallel()
	l := notify.Levels{Inbox: []string{"usage"}, On: []string{"harness_backup"}}
	if got, ok := l.LevelOf("harness_backup"); !ok || got != notify.LevelMessage {
		t.Fatalf("harness_backup %q %v", got, ok)
	}
	if got, ok := l.LevelOf("usage_warning"); !ok || got != notify.LevelInbox {
		t.Fatalf("usage_warning %q %v", got, ok)
	}
	if _, ok := l.LevelOf("run_failed"); ok {
		t.Fatal("unnamed kind has a level")
	}
}

func TestLevelOfLockedClamp(t *testing.T) {
	t.Parallel()
	l := notify.Levels{Off: []string{"needs_you"}}
	if got, _ := l.LevelOf("waiting"); got != notify.LevelInbox {
		t.Fatalf("waiting %q", got)
	}
	if got, _ := l.LevelOf("agent_escalation"); got != notify.LevelOff {
		t.Fatalf("agent_escalation %q", got)
	}
	if got, _ := (notify.Levels{On: []string{"health"}}).LevelOf("doctor"); got != notify.LevelInbox {
		t.Fatalf("doctor %q", got)
	}
}

func TestResolveKindsChain(t *testing.T) {
	t.Parallel()
	off := func(n ...string) layer { return layer{alerts: lv(nil, nil, n)} }
	for _, tc := range []struct {
		name   string
		layers fakeLayers
		sc     notify.Scope
		kind   string
		want   string
	}{
		{"none names it", fakeLayers{}, notify.Scope{WorkspaceID: "ws"}, "usage_warning", "message/default"},
		{"workspace off", fakeLayers{ws: off("usage")}, notify.Scope{WorkspaceID: "ws"}, "usage_warning", "off/workspace"},
		{"agent on beats workspace off", fakeLayers{ws: off("usage"), agent: layer{alerts: lv([]string{"usage"}, nil, nil)}},
			notify.Scope{WorkspaceID: "ws", Agent: "cmo"}, "usage_warning", "message/agent"},
		{"job kind beats agent group", fakeLayers{agent: off("usage"), job: layer{alerts: lv(nil, []string{"usage_warning"}, nil)}},
			notify.Scope{WorkspaceID: "ws", Agent: "cmo", Job: "j"}, "usage_warning", "inbox/job"},
		{"other kind of the group follows the agent", fakeLayers{agent: off("usage"), job: layer{alerts: lv(nil, []string{"usage_warning"}, nil)}},
			notify.Scope{WorkspaceID: "ws", Agent: "cmo", Job: "j"}, "pause_ended", "off/agent"},
		{"workspace beats global", fakeLayers{ws: layer{alerts: lv(nil, []string{"pause_ended"}, nil)}, global: off("pause_ended")},
			notify.Scope{WorkspaceID: "ws"}, "pause_ended", "inbox/workspace"},
		{"global beats default", fakeLayers{global: off("pause_ended")}, notify.Scope{WorkspaceID: "ws"}, "pause_ended", "off/global"},
		{"global is the chain with no workspace", fakeLayers{global: off("pause_ended")}, notify.Scope{}, "pause_ended", "off/global"},
		{"doctor defaults to inbox", fakeLayers{}, notify.Scope{WorkspaceID: "ws"}, "doctor", "inbox/default"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			r := notify.NewResolver(tc.layers, nil, on)
			got := r.Resolve(context.Background(), tc.sc)
			if s := kindStates(got)[tc.kind]; s != tc.want {
				t.Fatalf("%s = %q", tc.kind, s)
			}
			sc := tc.sc
			sc.Kind = tc.kind
			if st := r.Level(context.Background(), sc); string(st.Level)+"/"+string(st.Source) != tc.want {
				t.Fatalf("Level = %q/%q", st.Level, st.Source)
			}
			if res := r.Resolve(context.Background(), sc); string(res.Level)+"/"+string(res.LevelSource) != tc.want {
				t.Fatalf("Resolve level = %q/%q", res.Level, res.LevelSource)
			}
		})
	}
}

func TestResolveUnknownKindIsMessage(t *testing.T) {
	t.Parallel()
	r := notify.NewResolver(fakeLayers{ws: layer{alerts: lv(nil, nil, []string{"usage"})}}, nil, on)
	for _, kind := range []string{"", "unknown_kind"} {
		if st := r.Level(context.Background(), notify.Scope{WorkspaceID: "ws", Kind: kind}); st.Level != notify.LevelMessage || st.Source != notify.LayerDefault {
			t.Errorf("kind %q: %+v", kind, st)
		}
	}
}

func TestResolveAgentRunSourceIsAgent(t *testing.T) {
	t.Parallel()
	agentRun := layer{isAgent: true, alerts: lv(nil, nil, []string{"usage"})}
	agentRun.alerts.To = []string{"a@b.co"}
	layers := fakeLayers{job: agentRun, ws: layer{admins: []string{"w@b.co"}}}
	layers.global = layer{route: []notify.Step{{Via: "email", To: "recipients"}}, set: true}
	got := notify.NewResolver(layers, nil, on).Resolve(context.Background(), notify.Scope{WorkspaceID: "ws", Job: "j"})
	if got.RecipientsSource != notify.LayerAgent || kindStates(got)["usage_warning"] != "off/agent" {
		t.Fatalf("source %s, states %v", got.RecipientsSource, kindStates(got)["usage_warning"])
	}
}

func TestResolveRouteKeepsLevel(t *testing.T) {
	t.Parallel()
	layers := fakeLayers{ws: layer{alerts: lv(nil, []string{"usage"}, nil)}}
	r := notify.NewResolver(layers, nil, on)
	sc := notify.Scope{WorkspaceID: "ws", Kind: "usage_warning"}
	got := r.ResolveRoute(context.Background(), sc, []notify.Step{{Via: "email"}})
	if got.Level != notify.LevelInbox || got.LevelSource != notify.LayerWorkspace {
		t.Fatalf("ResolveRoute dropped the level: %+v", got)
	}
}

func TestResolveLevelFanOut(t *testing.T) {
	t.Parallel()
	inbox := lv(nil, []string{"usage"}, nil)
	off := lv(nil, nil, []string{"usage"})
	byWS := map[string]layer{
		"a": {admins: []string{"a@b.co"}, alerts: off},
		"b": {admins: []string{"b@b.co"}, alerts: inbox},
		"c": {admins: []string{"c@b.co"}},
	}
	global := layer{route: []notify.Step{{Via: "email", To: "admins"}}, set: true}
	r := notify.NewResolver(fakeLayers{byWS: byWS, global: global}, nil, on)
	sc := notify.Scope{Workspaces: []string{"a", "b"}, Kind: "usage_warning"}
	got := r.Resolve(context.Background(), sc)
	if got.Level != notify.LevelInbox || got.LevelSource != notify.LayerWorkspace || len(got.Admins) != 0 {
		t.Fatalf("off and inbox: %+v", got)
	}
	sc.Workspaces = []string{"a", "b", "c"}
	got = r.Resolve(context.Background(), sc)
	if got.Level != notify.LevelMessage || !reflect.DeepEqual(got.Admins, []string{"c@b.co"}) {
		t.Fatalf("message workspace: level %q admins %v", got.Level, got.Admins)
	}
	sc.Workspaces = []string{"a"}
	if got = r.Resolve(context.Background(), sc); got.Level != notify.LevelOff {
		t.Fatalf("all off: %+v", got)
	}
	// Global off with no workspace entry gives off.
	r = notify.NewResolver(fakeLayers{byWS: map[string]layer{"c": {admins: []string{"c@b.co"}}},
		global: layer{alerts: off}}, nil, on)
	got = r.Resolve(context.Background(), notify.Scope{Workspaces: []string{"c"}, Kind: "usage_warning"})
	if got.Level != notify.LevelOff || got.LevelSource != notify.LayerGlobal || len(got.Admins) != 0 {
		t.Fatalf("global off: %+v", got)
	}
}

func lv(on, inbox, off []string) notify.Alerts {
	return notify.Alerts{Levels: notify.Levels{On: on, Inbox: inbox, Off: off}}
}

// withTo returns a with the recipients set.
func withTo(a notify.Alerts, to ...string) notify.Alerts {
	a.To = to
	return a
}

func kindStates(r notify.Resolved) map[string]string {
	out := map[string]string{}
	for _, s := range r.Kinds {
		out[s.Kind] = string(s.Level) + "/" + string(s.Source)
	}
	return out
}
