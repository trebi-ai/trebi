package job_test

import (
	"context"
	"strings"
	"testing"

	"github.com/trebi-ai/trebi/internal/job"
)

func TestEvalWhenMatch(t *testing.T) {
	t.Parallel()
	w := &job.WhenYAML{
		Run:   "echo hello",
		Match: "event.stdout.includes('hello')",
	}
	res := job.EvalWhen(context.Background(), w, t.TempDir(), nil)
	if res.Error != "" {
		t.Fatal(res.Error)
	}
	if !res.Fire || res.Skip {
		t.Fatalf("%+v", res)
	}
}

func TestEvalWhenSkip(t *testing.T) {
	t.Parallel()
	w := &job.WhenYAML{
		Run:   "echo no",
		Match: "event.stdout.includes('yes')",
	}
	res := job.EvalWhen(context.Background(), w, t.TempDir(), nil)
	if res.Fire {
		t.Fatalf("should skip: %+v", res)
	}
}

// TestEvalWhenDetails: each end of a gate says how the command ended and
// keeps what it wrote, its text and its times.
func TestEvalWhenDetails(t *testing.T) {
	t.Parallel()
	cases := []struct {
		name    string
		gate    job.WhenYAML
		fire    bool
		end     job.WhenEnd
		matched bool
		exit    int
		stdout  string
		stderr  string
		errHas  string
	}{
		{"true", job.WhenYAML{Run: "echo ok; echo note >&2", Match: "event.stdout.includes('ok')"},
			true, job.WhenFire, true, 0, "ok\n", "note\n", ""},
		{"false", job.WhenYAML{Run: "echo no; echo note >&2", Match: "event.stdout.includes('yes')"},
			false, job.WhenNoMatch, false, 0, "no\n", "note\n", ""},
		{"a match error", job.WhenYAML{Run: "echo 0", Match: "nope == 1"},
			false, job.WhenMatchErr, false, 0, "0\n", "", "nope"},
		{"an exit that allow_exit does not list", job.WhenYAML{Run: "echo bad; echo note >&2; exit 3", Match: "true"},
			false, job.WhenExit, false, 3, "bad\n", "note\n", "exit 3"},
		{"an exit that allow_exit lists", job.WhenYAML{Run: "exit 3", Match: "event.exit === 3", AllowExit: []int{3}},
			true, job.WhenFire, true, 3, "", "", ""},
		{"a timeout", job.WhenYAML{Run: "sleep 30", Match: "true", Timeout: "100ms"},
			false, job.WhenTimeout, false, -1, "", "", "when: timeout"},
		{"a command that did not start", job.WhenYAML{Run: "echo 0", Match: "true", Cwd: "/no/such/dir"},
			false, job.WhenSpawn, false, 0, "", "", "/no/such/dir"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			res := job.EvalWhen(context.Background(), &tc.gate, t.TempDir(), nil)
			if res.Fire != tc.fire || res.Skip == tc.fire || res.End != tc.end || res.Matched != tc.matched || res.Exit != tc.exit {
				t.Fatalf("end %+v, want fire %v end %q matched %v exit %d", res, tc.fire, tc.end, tc.matched, tc.exit)
			}
			if res.Command != tc.gate.Run || res.StartedAt.IsZero() || res.EndedAt.Before(res.StartedAt) {
				t.Fatalf("command %q, %v to %v", res.Command, res.StartedAt, res.EndedAt)
			}
			if res.Stdout != tc.stdout || res.Stderr != tc.stderr || !strings.Contains(res.Error, tc.errHas) {
				t.Fatalf("stdout %q stderr %q error %q, want %q %q with %q", res.Stdout, res.Stderr, res.Error, tc.stdout, tc.stderr, tc.errHas)
			}
		})
	}
}
