package artifacts

import (
	"testing"

	core "github.com/trebi-ai/trebi-artifacts"

	"github.com/trebi-ai/trebi/internal/schedule"
)

// TestRefreshSpecParity checks that core.ParseRefresh and schedule.ParseSpec
// agree on each refresh schedule.
func TestRefreshSpecParity(t *testing.T) {
	t.Parallel()
	for _, spec := range []string{"", "@every 1h", "@every 30s", "@every nope", "0 9 * * 1-5", "0 0 31 2 *", "bad spec", "* * * *"} {
		if err := core.ParseRefresh(spec); (err == nil) != (schedule.ParseSpec(spec) == nil) {
			t.Errorf("%q: core %v, schedule %v", spec, err, schedule.ParseSpec(spec))
		}
	}
}
