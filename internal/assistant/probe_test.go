package assistant

import (
	"testing"
)

// TestNativeProbeAgainstScriptedEndpoint drives the probe over the real
// OpenAI provider against a scripted endpoint.
func TestNativeProbeAgainstScriptedEndpoint(t *testing.T) {
	t.Setenv("TREBI_TEST_KEY", "sk-test")
	cfg := scriptServer(t, textTurn("ok"))
	p := NewNativeProbe(NewNativeModel)
	res := p.Run(t.Context(), cfg, "test-model", "")
	if !res.OK || res.Reply != "ok" {
		t.Fatalf("result = %+v", res)
	}
	if res.InputTokens != 11 || res.OutputTokens != 7 {
		t.Fatalf("usage = %+v", res)
	}
}
