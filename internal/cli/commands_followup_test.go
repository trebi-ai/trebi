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

func TestFollowUpLsTable(t *testing.T) {
	t.Setenv("TREBI_RUN_ID", "")
	s := newStateTestServer(t)
	now := time.Now().Add(2 * 24 * time.Hour).Truncate(time.Second)
	later := time.Now().Add(7 * 24 * time.Hour).Truncate(time.Second)
	s.reply = fmt.Sprintf(`{"follow_ups":[
		{"id":"fu_01JFH9QWABCDEFGHIJKLMNOPQR","agent":"sling-coder","due_at":"%s","text":"Read the results.","source":{"kind":"assistant"}},
		{"id":"fu_01JFK2M4ABCDEFGHIJKLMNOPQR","agent":"sling-coder","due_at":"%s","text":"Check the release.","source":{"kind":"agent","agent":"sling-coder"}}
	],"next":"","counts":{"waiting":2}}`, now.UTC().Format(time.RFC3339), later.UTC().Format(time.RFC3339))
	out, err := runCLI(t, s.client(), "follow-up", "ls", "-w", "sling", "--state", "waiting")
	if err != nil {
		t.Fatal(err)
	}
	if s.uri != "/v1/follow-ups?state=waiting&workspace=sling" {
		t.Fatalf("ls uri: %s", s.uri)
	}
	for _, want := range []string{"ID", "AGENT", "WHEN", "FROM", "TEXT", "fu_01JFH9QW", "fu_01JFK2M4", "sling-coder", "you · assistant", "sling-coder · run", "Read the results.", "Check the release."} {
		if !strings.Contains(out, want) {
			t.Fatalf("ls missing %q:\n%s", want, out)
		}
	}
}

func TestFollowUpMakeJobPrints(t *testing.T) {
	t.Setenv("TREBI_RUN_ID", "")
	s := newStateTestServer(t)
	s.status = http.StatusCreated
	s.reply = `{"follow_up":{"id":"fu_01JFK2M4ABCDEFGHIJKLMNOPQR","state":"done"},"job":{"name":"sling-coder/check-homebrew-release"}}`
	out, err := runCLI(t, s.client(), "follow-up", "make-job", "fu_01jfk2m4abcdefghijklmnopqr", "--every", "mon 09:00")
	if err != nil {
		t.Fatal(err)
	}
	if out != "✓ Made job sling-coder/check-homebrew-release. The follow-up closed.\n" {
		t.Fatalf("make-job out = %q", out)
	}
	if s.method != "POST" || s.uri != "/v1/follow-ups/fu_01jfk2m4abcdefghijklmnopqr/make-job" || s.body["every"] != "mon 09:00" {
		t.Fatalf("make-job request: %s %s %v", s.method, s.uri, s.body)
	}
}

func TestRunsLsTrigger(t *testing.T) {
	t.Setenv("TREBI_RUN_ID", "")
	s := newStateTestServer(t)
	s.reply = `{"runs":[]}`
	if _, err := runCLI(t, s.client(), "runs", "list", "--trigger", "follow-up"); err != nil {
		t.Fatal(err)
	}
	if s.uri != "/v1/runs?limit=20&reason=follow_up" {
		t.Fatalf("trigger alias uri: %s", s.uri)
	}
	if _, err := runCLI(t, s.client(), "runs", "list", "--trigger", "follow_up"); err != nil {
		t.Fatal(err)
	}
	if s.uri != "/v1/runs?limit=20&reason=follow_up" {
		t.Fatalf("trigger uri: %s", s.uri)
	}
}
