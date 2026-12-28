package notify_test

import (
	"context"
	"reflect"
	"strings"
	"testing"

	"gopkg.in/yaml.v3"

	"github.com/trebi-ai/trebi/internal/notify"
)

// TestGroupAdminOnly: a member has no part in failures, health, usage, or
// updates. The other groups reach a member too.
func TestGroupAdminOnly(t *testing.T) {
	t.Parallel()
	if len(notify.GroupsWith(nil)) != 8 {
		t.Fatalf("groups %d, want 8: the table below needs each one", len(notify.GroupsWith(nil)))
	}
	for _, tc := range []struct {
		group notify.Group
		want  bool
	}{
		{notify.GroupFailures, true},
		{notify.GroupNeedsYou, false},
		{notify.GroupJobs, false},
		{notify.GroupHealth, true},
		{notify.GroupUsage, true},
		{notify.GroupUpdates, true},
		{notify.GroupEmail, false},
		{notify.GroupApps, false},
	} {
		if got := tc.group.AdminOnly(); got != tc.want {
			t.Errorf("%s.AdminOnly() = %v, want %v", tc.group, got, tc.want)
		}
	}
	if (notify.Group("")).AdminOnly() || notify.Group("other").AdminOnly() {
		t.Error("an unknown group is not admin-only")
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
		{name: "all keys", doc: "{off: [updates, Usage], on: [health], inbox: [harness_backup]}", set: true,
			want: lv([]string{"health"}, []string{"harness_backup"}, []string{"updates", "usage"})},
		{name: "kinds and groups", doc: "{inbox: [usage_warning, Usage_Warning], off: [pause_ended]}", set: true,
			want: lv(nil, []string{"usage_warning"}, []string{"pause_ended"})},
		{name: "to as string", doc: "{to: a@b.co}", err: "alerts.to is removed"},
		{name: "to as list", doc: "{to: [a@b.co, admins]}", err: "alerts.to is removed"},
		{name: "unknown key", doc: "{mute: [usage]}", err: "unknown key"},
		{name: "unknown name", doc: "{off: [nope]}", err: `unknown name "nope"`},
		{name: "both lists", doc: "{off: [usage], on: [usage]}", err: `"usage" is in both on and off`},
		{name: "kind in two lists", doc: "{inbox: [run_failed], on: [run_failed]}", err: `"run_failed" is in both`},
		{name: "locked kind off", doc: "{off: [waiting]}", err: `"waiting" needs a person; use inbox`},
		{name: "locked group off", doc: "{off: [needs_you]}", set: true, want: lv(nil, nil, []string{"needs_you"})},
		{name: "bad address", doc: "{to: nobody}", err: "alerts.to is removed"},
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
	if text := a.Text(); text != `{on: [health], inbox: [usage_warning], off: [updates]}` {
		t.Fatalf("text %q", text)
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

func TestResolveLevelFanOut(t *testing.T) {
	t.Parallel()
	inbox := lv(nil, []string{"usage"}, nil)
	off := lv(nil, nil, []string{"usage"})
	byWS := map[string]layer{
		"a": {alerts: off},
		"b": {alerts: inbox},
		"c": {},
	}
	global := layer{route: []notify.Step{{Via: "email", To: "ops@acme.com"}}, set: true}
	r := notify.NewResolver(fakeLayers{byWS: byWS, global: global}, nil, on)
	sc := notify.Scope{Workspaces: []string{"a", "b"}, Kind: "usage_warning"}
	got := r.Resolve(context.Background(), sc)
	if got.Level != notify.LevelInbox || got.LevelSource != notify.LayerWorkspace {
		t.Fatalf("off and inbox: %+v", got)
	}
	sc.Workspaces = []string{"a", "b", "c"}
	got = r.Resolve(context.Background(), sc)
	if got.Level != notify.LevelMessage || got.LevelSource != notify.LayerDefault || got.Source != notify.LayerGlobal {
		t.Fatalf("message workspace: level %q source %s route source %s", got.Level, got.LevelSource, got.Source)
	}
	sc.Workspaces = []string{"a"}
	if got = r.Resolve(context.Background(), sc); got.Level != notify.LevelOff {
		t.Fatalf("all off: %+v", got)
	}
	// Global off with no workspace entry gives off.
	r = notify.NewResolver(fakeLayers{byWS: map[string]layer{"c": {}}, global: layer{alerts: off}}, nil, on)
	got = r.Resolve(context.Background(), notify.Scope{Workspaces: []string{"c"}, Kind: "usage_warning"})
	if got.Level != notify.LevelOff || got.LevelSource != notify.LayerGlobal {
		t.Fatalf("global off: %+v", got)
	}
}

func lv(on, inbox, off []string) notify.Alerts {
	return notify.Alerts{Levels: notify.Levels{On: on, Inbox: inbox, Off: off}}
}

func kindStates(r notify.Resolved) map[string]string {
	out := map[string]string{}
	for _, s := range r.Kinds {
		out[s.Kind] = string(s.Level) + "/" + string(s.Source)
	}
	return out
}
