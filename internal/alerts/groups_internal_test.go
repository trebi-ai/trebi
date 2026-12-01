package alerts

import (
	"slices"
	"testing"

	"github.com/trebi-ai/trebi/internal/notify"
)

// TestEveryKindHasOneGroup keeps the kind table of notify in step with the
// kind specs, both ways.
func TestEveryKindHasOneGroup(t *testing.T) {
	t.Parallel()
	specs := kindSpecs()
	for kind := range specs {
		if _, ok := notify.GroupOf(string(kind)); !ok {
			t.Errorf("kind %q has no alert group", kind)
		}
	}
	seen := map[string]notify.Group{}
	for _, g := range notify.Groups() {
		for _, k := range g.Kinds {
			if prev, dup := seen[k]; dup {
				t.Errorf("kind %q in groups %q and %q", k, prev, g.Group)
			}
			seen[k] = g.Group
			if _, ok := specs[Kind(k)]; !ok {
				t.Errorf("group %q lists %q, which is no alert kind", g.Group, k)
			}
		}
	}
	if len(seen) != len(specs) {
		t.Errorf("%d grouped kinds, %d kind specs", len(seen), len(specs))
	}
}

func TestSendHeldIsWaiting(t *testing.T) {
	t.Parallel()
	if g := KindSendHeld.Group(); g != notify.GroupWaiting {
		t.Fatalf("group %q", g)
	}
	if !slices.Contains([]notify.Group{notify.GroupWaiting}, KindWaiting.Group()) {
		t.Fatalf("waiting group %q", KindWaiting.Group())
	}
}
