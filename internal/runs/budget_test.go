package runs

import "testing"

// TestHoldsForTest: a pause holds a launch that a person did not start. It
// does not hold a test of a step, nor a child of a step.
func TestHoldsForTest(t *testing.T) {
	t.Parallel()
	held := LaunchOpts{CreateOpts: CreateOpts{ActorToken: "tok", Reason: ReasonManual}}
	if !held.holdsFor() {
		t.Fatal("a launch with an actor token is held, want true")
	}
	for _, role := range []string{RoleTest, RoleStep} {
		o := held
		o.Role = role
		if o.holdsFor() {
			t.Errorf("role %q: held, want false", role)
		}
	}
}
