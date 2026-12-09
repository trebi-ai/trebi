package alerts

import (
	"slices"
	"strings"
	"testing"

	"github.com/trebi-ai/trebi/internal/notify"
)

// TestEveryKindHasOneGroup keeps the kind table of notify in step with the
// kind specs, both ways.
func TestEveryKindHasOneGroup(t *testing.T) {
	t.Parallel()
	specs := kindSpecs()
	// The doctor kind has no registry row: the doctor sync writes its items.
	const doctor = "doctor"
	for kind := range specs {
		if _, ok := notify.GroupOf(string(kind)); !ok {
			t.Errorf("kind %q has no alert group", kind)
		}
	}
	seen := map[string]notify.Group{}
	for _, g := range notify.Groups() {
		for _, ks := range g.Kinds {
			k := ks.Kind
			if prev, dup := seen[k]; dup {
				t.Errorf("kind %q in groups %q and %q", k, prev, g.Group)
			}
			seen[k] = g.Group
			if _, ok := specs[Kind(k)]; !ok && k != doctor {
				t.Errorf("group %q lists %q, which is no alert kind", g.Group, k)
			}
		}
	}
	if len(seen) != len(specs)+1 {
		t.Errorf("%d grouped kinds, %d kind specs", len(seen), len(specs))
	}
}

func TestSendHeldNeedsYou(t *testing.T) {
	t.Parallel()
	if g := KindSendHeld.Group(); g != notify.GroupNeedsYou {
		t.Fatalf("group %q", g)
	}
	if !slices.Contains([]notify.Group{notify.GroupNeedsYou}, KindWaiting.Group()) {
		t.Fatalf("waiting group %q", KindWaiting.Group())
	}
}

func TestToolActions(t *testing.T) {
	t.Parallel()
	kinds := func(acts []InboxAction) string {
		var out []string
		for _, a := range acts {
			out = append(out, a.Kind+" "+a.Route)
		}
		return strings.Join(out, "|")
	}
	cases := []struct {
		got  []InboxAction
		want string
	}{
		{ToolAskActions("tool/ask/tas_1/ffmpeg", ToolAskUndeclared), "tool_add /v1/tools/asks/tas_1/add|tool_dismiss /v1/tools/asks/tas_1/dismiss"},
		{ToolAskActions("tool/ask/tas_1/ffmpeg", ToolAskNeedsAdmin), "tool_check /v1/tools/asks/tas_1/check|tool_dismiss /v1/tools/asks/tas_1/dismiss"},
		{toolChangedActions("tool/changed/himalaya 1.2.0→3.0.0"), "tool_pin /v1/tools/himalaya/pin|tool_keep /v1/tools/himalaya/pin"},
	}
	for _, c := range cases {
		if got := kinds(c.got); got != c.want {
			t.Errorf("actions = %s, want %s", got, c.want)
		}
	}
	src := ToolAskActions("tool/ask/tas_1/ffmpeg", ToolAskNoSource)
	if src[0].Kind != ActionFix || !strings.HasPrefix(src[0].Route, "/assistant?prompt=") {
		t.Fatalf("no source actions = %+v", src)
	}
	keep := toolChangedActions("tool/changed/himalaya 1.2.0→3.0.0")[1]
	if keep.Label != "Keep 1.2.0 for jobs" || string(keep.Body) != `{"keep":true}` {
		t.Fatalf("keep = %+v", keep)
	}
	o := RaiseOpts{Kind: KindToolChanged, Subject: "tool/changed/himalaya 1.2.0→3.0.0"}
	if o.defaultTitle() != "himalaya changed on this machine" {
		t.Fatalf("title = %q", o.defaultTitle())
	}
	o = RaiseOpts{Kind: KindToolNeeded, Subject: "tool/ask/tas_1/ffmpeg"}
	if o.defaultTitle() != "This job needs ffmpeg" {
		t.Fatalf("title = %q", o.defaultTitle())
	}
}

func TestBaseTitle(t *testing.T) {
	t.Parallel()
	for in, want := range map[string]string{
		"Claude uses its backup (10×)":                   "Claude uses its backup",
		"Github stopped working (still open for 3 days)": "Github stopped working",
		"Plain title":    "Plain title",
		"Odd (2×) title": "Odd (2×) title",
	} {
		if got := baseTitle(in); got != want {
			t.Errorf("baseTitle(%q) = %q, want %q", in, got, want)
		}
	}
	if titleCount("T (4×)") != 4 || titleCount("T") != 1 || titleCount("T (still open for 3 days)") != 1 {
		t.Fatal("titleCount")
	}
}
