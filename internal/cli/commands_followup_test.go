package cli

import (
	"encoding/json"
	"fmt"
	"net/http"
	"strings"
	"testing"
	"time"
)

func TestFollowUpAddPrints(t *testing.T) {
	t.Setenv("TREBI_RUN_ID", "")
	s := newStateTestServer(t)
	s.status = http.StatusCreated
	due := time.Now().Add(7 * 24 * time.Hour).Truncate(time.Second)
	s.reply = fmt.Sprintf(`{"id":"fu_01JFK2M4ABCDEFGHIJKLMNOPQR","agent":"sling-coder","due_at":"%s","state":"waiting"}`,
		due.UTC().Format(time.RFC3339))
	out, err := runCLI(t, s.client(), "follow-up", "add", "sling-coder", "Check that the v1.42 fix reached Homebrew.", "--in", "1w", "-w", "sling")
	if err != nil {
		t.Fatal(err)
	}
	want := fmt.Sprintf("✓ Follow-up fu_01JFK2M4 for sling-coder: %s (in 7 days).\n", due.Local().Format("Mon Jan 2, 15:04"))
	if out != want {
		t.Fatalf("add out = %q, want %q", out, want)
	}
	if s.method != "POST" || s.uri != "/v1/follow-ups" {
		t.Fatalf("add request: %s %s", s.method, s.uri)
	}
	if b, _ := json.Marshal(s.body); !strings.Contains(string(b), `"agent":"sling-coder"`) ||
		!strings.Contains(string(b), `"client":{"app":"cli"`) || s.body["in"] != "1w" || s.body["workspace"] != "sling" {
		t.Fatalf("add body: %s", b)
	}
}
