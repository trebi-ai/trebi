package alerts

import (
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
	for _, g := range notify.GroupsWith(nil) {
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
