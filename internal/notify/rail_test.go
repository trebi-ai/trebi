package notify_test

import (
	"encoding/json"
	"fmt"
	"reflect"
	"slices"
	"strings"
	"testing"
	"time"

	"gopkg.in/yaml.v3"

	"github.com/trebi-ai/trebi/internal/notify"
)

func TestRailValidate(t *testing.T) {
	t.Parallel()
	step := func(via string, after time.Duration) notify.RailStep {
		return notify.RailStep{Via: via, After: after}
	}
	many := make([]notify.RailStep, 9)
	for i := range many {
		many[i] = notify.RailStep{Via: notify.ViaEmail}
	}
	modes := func(m map[notify.Group]notify.GroupMode) map[notify.Group]notify.GroupMode { return m }
	for _, tc := range []struct {
		name  string
		rail  notify.Rail
		admin bool
		want  []string
	}{
		{name: "good", rail: notify.Rail{Order: []notify.RailStep{{Via: notify.ViaApp}, {Via: notify.ViaEmail, After: 30 * time.Minute}}}},
		{name: "no order", rail: notify.Rail{}},
		{name: "no via", rail: notify.Rail{Order: []notify.RailStep{{}}}, want: []string{"0:bad_via"}},
		{name: "a bad via", rail: notify.Rail{Order: []notify.RailStep{{Via: "Bad Via"}}}, want: []string{"0:bad_via"}},
		{name: "daily on a connection", rail: notify.Rail{Order: []notify.RailStep{{Via: "sms", Daily: true}}}, want: []string{"0:bad_via"}},
		{name: "a delay that goes down",
			rail: notify.Rail{Order: []notify.RailStep{{Via: notify.ViaApp}, step(notify.ViaEmail, 30*time.Minute), step("wa", 10*time.Minute)}},
			want: []string{"2:delay_down"}},
		{name: "a delay before the item", rail: notify.Rail{Order: []notify.RailStep{step("wa", -time.Hour)}}, want: []string{"0:delay_down"}},
		{name: "a daily step has no delay",
			rail: notify.Rail{Order: []notify.RailStep{step(notify.ViaEmail, 2*time.Hour), {Via: notify.ViaEmail, Daily: true}, step("wa", 2*time.Hour)}}},
		{name: "the same delay twice", rail: notify.Rail{Order: []notify.RailStep{step("wa", time.Hour), step("sms", time.Hour)}}},
		{name: "more than the most steps", rail: notify.Rail{Order: many}, want: []string{"-1:too_many_steps"}},
		{name: "needs_you off for an admin", admin: true,
			rail: notify.Rail{Groups: modes(map[notify.Group]notify.GroupMode{notify.GroupNeedsYou: notify.ModeOff})}, want: []string{"-1:locked_off"}},
		{name: "needs_you off for a member",
			rail: notify.Rail{Groups: modes(map[notify.Group]notify.GroupMode{notify.GroupNeedsYou: notify.ModeOff})}, want: []string{"-1:locked_off"}},
		{name: "health daily is good for an admin", admin: true,
			rail: notify.Rail{Groups: modes(map[notify.Group]notify.GroupMode{notify.GroupHealth: notify.ModeDaily, notify.GroupUsage: notify.ModeOff})}},
		{name: "a mode for health for a member",
			rail: notify.Rail{Groups: modes(map[notify.Group]notify.GroupMode{notify.GroupHealth: notify.ModeDaily})}, want: []string{"-1:admin_group"}},
		{name: "a mode for updates for a member",
			rail: notify.Rail{Groups: modes(map[notify.Group]notify.GroupMode{notify.GroupUpdates: notify.ModeOff})}, want: []string{"-1:admin_group"}},
		{name: "email and needs_you are good for a member",
			rail: notify.Rail{Groups: modes(map[notify.Group]notify.GroupMode{notify.GroupEmail: notify.ModeDaily, notify.GroupNeedsYou: notify.ModeQuiet})}},
		{name: "an unknown group", admin: true,
			rail: notify.Rail{Groups: modes(map[notify.Group]notify.GroupMode{"healt": notify.ModeDaily})}, want: []string{"-1:bad_group"}},
		{name: "an unknown mode", admin: true,
			rail: notify.Rail{Groups: modes(map[notify.Group]notify.GroupMode{notify.GroupHealth: "noww"})}, want: []string{"-1:bad_group"}},
		{name: "two digest times", rail: notify.Rail{DailyAt: "08:00, 18:00"}},
		{name: "a bad second digest time", rail: notify.Rail{DailyAt: "08:00, 6"}, want: []string{"-1:bad_time"}},
		{name: "a bad daily time", rail: notify.Rail{DailyAt: "8"}, want: []string{"-1:bad_time"}},
		{name: "a bad quiet time", rail: notify.Rail{Quiet: &notify.Quiet{From: "22:00", To: "7:00"}}, want: []string{"-1:bad_time"}},
		{name: "a bad zone", rail: notify.Rail{Quiet: &notify.Quiet{From: "22:00", To: "07:00", Zone: "Mars/Olympus"}}, want: []string{"-1:bad_time"}},
		{name: "a good zone", rail: notify.Rail{Quiet: &notify.Quiet{From: "22:00", To: "07:00", Zone: "America/Sao_Paulo"}, DailyAt: "08:00"}},
		{name: "problems keep their steps", rail: notify.Rail{Order: []notify.RailStep{{Via: "nope!"}}, DailyAt: "8"},
			want: []string{"0:bad_via", "-1:bad_time"}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			problems := tc.rail.Validate(tc.admin)
			if got := codes(problems); !slicesEqual(got, tc.want) {
				t.Errorf("problems %v, want %v", got, tc.want)
			}
			for _, p := range problems {
				if p.Message == "" {
					t.Errorf("problem %d %s has no message", p.Step, p.Code)
				}
			}
		})
	}
}

func TestParseOrderFlag(t *testing.T) {
	t.Parallel()
	got, err := notify.ParseOrder("app, whatsapp-x@2h, daily")
	want := []notify.RailStep{{Via: notify.ViaApp}, {Via: "whatsapp-x", After: 2 * time.Hour}, {Via: notify.ViaEmail, Daily: true}}
	if err != nil || !reflect.DeepEqual(got, want) {
		t.Fatalf("order %+v %v", got, err)
	}
	if got, err = notify.ParseOrder(" app ,, email@30m "); err != nil || len(got) != 2 || got[1].After != 30*time.Minute {
		t.Errorf("spaces and empty items: %+v %v", got, err)
	}
	many := strings.TrimSuffix(strings.Repeat("email,", 9), ",")
	for s, want := range map[string]string{
		"":                "at least one step",
		" , ,":            "at least one step",
		"daily@2h":        "daily takes no delay",
		"APP":             "want app, email, daily",
		"wa@2":            "must be a duration",
		"wa@-1h":          "must be a duration",
		"wa@":             "must be a duration",
		"app@10s, Wa app": "want app, email, daily",
		many:              "at most 8 steps",
	} {
		if _, err = notify.ParseOrder(s); err == nil || !strings.Contains(err.Error(), want) {
			t.Errorf("%q: err %v, want %q", s, err, want)
		}
	}
}

func TestRailYAML(t *testing.T) {
	t.Parallel()
	src := `
order: [{via: app}, {via: email, after: 30m}]
quiet: {from: "22:00", to: "07:00", zone: America/Sao_Paulo}
daily_at: 08:00
groups: {health: daily, needs_you: quiet}
urgent: {payment: true, deadline: false, new_person: true, agent_says: false}
`
	var r notify.Rail
	if err := yaml.Unmarshal([]byte(src), &r); err != nil {
		t.Fatal(err)
	}
	want := notify.Rail{
		Order:   []notify.RailStep{{Via: notify.ViaApp}, {Via: notify.ViaEmail, After: 30 * time.Minute}},
		Quiet:   &notify.Quiet{From: "22:00", To: "07:00", Zone: "America/Sao_Paulo"},
		DailyAt: "08:00",
		Groups:  map[notify.Group]notify.GroupMode{notify.GroupHealth: notify.ModeDaily, notify.GroupNeedsYou: notify.ModeQuiet},
		Urgent:  &notify.UrgentRules{Payment: true, NewPerson: true},
	}
	if !reflect.DeepEqual(r, want) {
		t.Fatalf("rail %+v, want %+v", r, want)
	}
	if problems := r.Validate(true); len(problems) != 0 {
		t.Errorf("problems %v", problems)
	}
	// What Trebi writes comes back as the same rail.
	out, err := yaml.Marshal(r)
	if err != nil {
		t.Fatal(err)
	}
	var again notify.Rail
	if err = yaml.Unmarshal(out, &again); err != nil || !reflect.DeepEqual(again, r) {
		t.Errorf("round trip %s: %+v %v", out, again, err)
	}
	for src, want := range map[string]string{
		"urgent: {payment: true}":          "must name payment, deadline, new_person, and agent_says",
		"order: [{via: email, after: 30}]": "time.Duration",
	} {
		var bad notify.Rail
		if err = yaml.Unmarshal([]byte(src), &bad); err == nil || !strings.Contains(err.Error(), want) {
			t.Errorf("%q: err %v, want %q", src, err, want)
		}
	}
	var empty notify.Rail
	if err = yaml.Unmarshal([]byte("urgent:\n"), &empty); err != nil || empty.Urgent != nil {
		t.Errorf("an empty urgent is the default: %+v %v", empty.Urgent, err)
	}
}

func TestRailPatch(t *testing.T) {
	t.Parallel()
	var p notify.RailPatch
	in := `{"order":[{"via":"app"},{"via":"wa","after":"2h"}],"quiet":null,"urgent":{"payment":false,"deadline":false,"new_person":false,"agent_says":false}}`
	if err := json.Unmarshal([]byte(in), &p); err != nil {
		t.Fatal(err)
	}
	if p.Order == nil || p.Quiet != nil || p.DailyAt != nil || p.Groups != nil || p.Urgent == nil || p.Urgent.Deadline ||
		!reflect.DeepEqual(p.Clear, []string{"quiet"}) {
		t.Fatalf("patch %+v", p)
	}
	for in, want := range map[string]string{
		`{"orde": []}`:                  "notify.orde: unknown key",
		`{"daily_at": 8}`:               "notify.daily_at",
		`{"urgent": {"payment": true}}`: "must name payment",
		`{"order": "email"}`:            "notify.order",
		`[]`:                            "must be an object",
		`{"quiet": null, "urgent": null, "via": 1}`: "notify.via: unknown key",
	} {
		if err := json.Unmarshal([]byte(in), &p); err == nil || !strings.Contains(err.Error(), want) {
			t.Errorf("%s: err %v, want %q", in, err, want)
		}
	}

	cur := &notify.Rail{Order: []notify.RailStep{{Via: "wa"}}, Quiet: &notify.Quiet{From: "22:00", To: "07:00"}, DailyAt: "08:00",
		Groups: map[notify.Group]notify.GroupMode{notify.GroupHealth: notify.ModeDaily}, Urgent: &notify.UrgentRules{Payment: true}}
	order := []notify.RailStep{{Via: notify.ViaApp}, {Via: notify.ViaEmail, After: time.Hour}}
	got := notify.RailPatch{Order: &order}.Apply(cur)
	// A part that the patch does not name keeps its value.
	if got == nil || !reflect.DeepEqual(got.Order, order) || got.Quiet == nil || got.DailyAt != "08:00" || got.Groups == nil || got.Urgent == nil {
		t.Errorf("order only: %+v", got)
	}
	// A null clears its part; a rail with no part is nil.
	clear := notify.RailPatch{Clear: []string{"order", "quiet", "daily_at", "groups", "urgent"}}
	if got = clear.Apply(cur); got != nil {
		t.Errorf("all clear: %+v", got)
	}
	empty := []notify.RailStep{}
	if got = (notify.RailPatch{Order: &empty}).Apply(cur); got == nil || got.Order != nil || got.Quiet == nil {
		t.Errorf("an empty order is no order: %+v", got)
	}
	if got = (notify.RailPatch{Order: &order}).Apply(nil); got == nil || !reflect.DeepEqual(got.Order, order) || got.Quiet != nil {
		t.Errorf("no current rail: %+v", got)
	}
	quiet := &notify.Quiet{From: "21:00", To: "06:00"}
	at := "09:00"
	groups := map[notify.Group]notify.GroupMode{notify.GroupUsage: notify.ModeOff}
	rules := notify.UrgentRules{Deadline: true}
	if got = (notify.RailPatch{Quiet: quiet, DailyAt: &at, Groups: &groups, Urgent: &rules}).Apply(nil); got == nil || *got.Quiet != *quiet ||
		got.DailyAt != at || !reflect.DeepEqual(got.Groups, groups) || *got.Urgent != rules {
		t.Errorf("the other parts: %+v", got)
	}
}

// codes lists the problems of a rail as "step:code", in order.
func codes(problems []notify.Problem) []string {
	out := make([]string, len(problems))
	for i, p := range problems {
		out[i] = fmt.Sprintf("%d:%s", p.Step, p.Code)
	}
	return out
}

func slicesEqual(a, b []string) bool {
	return slices.Equal(a, b)
}

// TestNextDigest: the first digest time after a moment, in the zone of the
// person, with the default times when none is set.
func TestNextDigest(t *testing.T) {
	t.Parallel()
	zone := &notify.Quiet{Zone: "America/Sao_Paulo"} // UTC-3
	for _, tc := range []struct{ name, times, at, want string }{
		{"the morning", "08:00, 18:00", "2026-12-20T10:00:00Z", "2026-12-20T11:00:00Z"},
		{"the evening", "08:00, 18:00", "2026-12-20T11:00:00Z", "2026-12-20T21:00:00Z"},
		{"the next day", "08:00, 18:00", "2026-12-20T21:00:00Z", "2026-12-21T11:00:00Z"},
		{"times in any order", "18:00,08:00", "2026-12-20T10:00:00Z", "2026-12-20T11:00:00Z"},
		{"the default times", "", "2026-12-20T12:00:00Z", "2026-12-20T21:00:00Z"},
	} {
		at, _ := time.Parse(time.RFC3339, tc.at)
		rail := notify.Effective(&notify.Rail{Quiet: zone, DailyAt: tc.times}, false)
		if got := rail.NextDigest(at).UTC().Format(time.RFC3339); got != tc.want {
			t.Errorf("%s: %s, want %s", tc.name, got, tc.want)
		}
	}
}
