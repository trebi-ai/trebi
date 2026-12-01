package alerts

import "testing"

func TestSendHeldActionsAgentLabel(t *testing.T) {
	t.Parallel()
	acts := sendHeldActions("ob 1", "Support")
	if len(acts) != 3 || acts[1].Label != "Send and add to Support contacts" || acts[0].Route != "/v1/outbox/ob%201/release?scope=once" {
		t.Fatalf("actions %+v", acts)
	}
}
