package runs_test

import (
	"context"
	"strings"
	"testing"

	"github.com/trebi-ai/trebi/internal/job"
	"github.com/trebi-ai/trebi/internal/runs"
)

// TestRecordSkipError: each error of a when: gate is a failed step row under
// a Skipped run, and the row error is in plain words.
func TestRecordSkipError(t *testing.T) {
	cases := []struct {
		name   string
		gate   job.WhenYAML
		end    runs.StepEnd
		errHas string
	}{
		{"a match error", job.WhenYAML{Run: "echo 0", Match: "nope == 1"}, runs.StepEndMatch, "The start check has an error: "},
		{"an exit that allow_exit does not list", job.WhenYAML{Run: "exit 3", Match: "true"}, runs.StepEndExit, "The start check ended with code 3."},
		{"a timeout", job.WhenYAML{Run: "sleep 30", Match: "true", Timeout: "100ms"}, runs.StepEndTimeout, "The start check did not finish in time."},
		{"a command that did not start", job.WhenYAML{Run: "echo 0", Match: "true", Cwd: "/no/such/dir"}, runs.StepEndSpawn, "The start check did not start: "},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			svc, _, _ := stepsFixture(t, stepJobs{})
			ctx := context.Background()
			run, err := svc.RecordSkip(ctx, runs.SkipRecord{
				WorkspaceID: "ws", JobID: "demo", JobName: "demo", Reason: runs.ReasonSchedule,
				When: job.EvalWhen(ctx, &tc.gate, t.TempDir(), nil),
			})
			if err != nil {
				t.Fatal(err)
			}
			if run.Status != runs.StatusSkipped || run.EndReason != runs.EndWhen {
				t.Fatalf("run: %s/%s, want skipped/when", run.Status, run.EndReason)
			}
			rows := stepRows(t, svc, run.ID)
			if len(rows) != 1 || rows[0].StepID != "when" || rows[0].Status != runs.StepFailed || rows[0].EndReason != tc.end ||
				!strings.HasPrefix(rows[0].Error, tc.errHas) || rows[0].Match == nil || rows[0].Match.Command != tc.gate.Run {
				t.Fatalf("rows: %+v", rows)
			}
			if stepFile(t, svc, run.ID, "when", true) != "$ "+tc.gate.Run.(string)+"\n[trebi: "+rows[0].Error+"]" {
				t.Fatalf("log: %q", stepFile(t, svc, run.ID, "when", true))
			}
		})
	}
}
