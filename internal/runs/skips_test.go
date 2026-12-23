package runs_test

import (
	"context"
	"reflect"
	"strings"
	"testing"
	"time"

	"github.com/trebi-ai/trebi/internal/job"
	"github.com/trebi-ai/trebi/internal/runs"
)

// TestRecordSkip: a false when: gate makes one Skipped run with the row of
// its gate, its printed output and its log, and one run.skipped frame.
func TestRecordSkip(t *testing.T) {
	gate := &job.WhenYAML{Run: "echo 0; echo note >&2", Match: "Number(event.stdout) > 0"}
	for _, tc := range []struct {
		name             string
		runtime, harness string
	}{
		{"a step job", runs.RuntimeSteps, ""},
		{"an agent with no runtime", "", "claude"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			svc, st, _ := stepsFixture(t, stepJobs{})
			ctx := context.Background()
			wr := job.EvalWhen(ctx, gate, t.TempDir(), nil)
			run, err := svc.RecordSkip(ctx, runs.SkipRecord{
				WorkspaceID: "ws", JobID: "demo", JobName: "demo", Kind: runs.KindJob, Reason: runs.ReasonSchedule,
				Runtime: tc.runtime, Harness: tc.harness, Trigger: &runs.TriggerCapture{Connector: "schedule"}, When: wr,
			})
			if err != nil {
				t.Fatal(err)
			}
			wantRuntime := tc.runtime
			if wantRuntime == "" {
				wantRuntime = "tui"
			}
			if run.Status != runs.StatusSkipped || run.EndReason != runs.EndWhen || run.Reason != runs.ReasonSchedule ||
				run.Harness != tc.harness || run.Runtime != wantRuntime || run.TurnCount != 1 || run.Trigger == nil || run.Trigger.Connector != "schedule" {
				t.Fatalf("run: %+v", run)
			}
			if !run.StartedAt.Equal(wr.StartedAt) || run.EndedAt == nil || !run.EndedAt.Equal(wr.EndedAt) {
				t.Fatalf("times: %v to %v, want %v to %v", run.StartedAt, run.EndedAt, wr.StartedAt, wr.EndedAt)
			}
			rows := stepRows(t, svc, run.ID)
			if len(rows) != 1 || rows[0].StepID != "when" || rows[0].Try != 1 || rows[0].Index != 0 || rows[0].Type != job.StepCheck ||
				rows[0].Status != runs.StepSkipped || rows[0].EndReason != runs.StepEndNoMatch || rows[0].Error != "" || rows[0].ExitCode == nil || *rows[0].ExitCode != 0 {
				t.Fatalf("rows: %+v", rows)
			}
			m := rows[0].Match
			if m == nil || m.Matched || m.Exit != 0 || m.Stdout != "0\n" || m.Stderr != "note\n" || m.Error != "" || m.Command != gate.Run {
				t.Fatalf("match: %+v", m)
			}
			if out := stepFile(t, svc, run.ID, "when", false); out != "0" {
				t.Fatalf("printed output: %q", out)
			}
			if log := stepFile(t, svc, run.ID, "when", true); log != "$ echo 0; echo note >&2\nnote\n[trebi: The match gave false.]" {
				t.Fatalf("log: %q", log)
			}
			var status, end string
			if err := st.DB().QueryRow(`SELECT status, COALESCE(end_reason,'') FROM run_turns WHERE run_id=? AND n=1`, run.ID).Scan(&status, &end); err != nil {
				t.Fatal(err)
			}
			if status != string(runs.StatusSkipped) || end != string(runs.EndWhen) {
				t.Fatalf("turn: %s/%s", status, end)
			}
			if n := busCount(t, st, "run.skipped", run.ID); n != 1 {
				t.Fatalf("run.skipped rows: %d", n)
			}
			if busCount(t, st, "run.created", run.ID) != 0 || busCount(t, st, "run.failed", run.ID) != 0 {
				t.Fatal("the skip wrote a run.created or a run.failed frame")
			}
			var attrs string
			if err := st.DB().QueryRow(`SELECT attrs_json FROM event_log WHERE topic='run.skipped' AND entity_id=?`, run.ID).Scan(&attrs); err != nil {
				t.Fatal(err)
			}
			for _, want := range []string{`"end_reason":"when"`, `"status":"skipped"`, `"turn":"1"`, `"job_id":"demo"`, `"kind":"job"`, `"runtime":"` + wantRuntime + `"`, `"role":""`} {
				if !strings.Contains(attrs, want) {
					t.Fatalf("run.skipped attrs %s, want %s", attrs, want)
				}
			}
		})
	}
}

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

// TestCountByStatus: the counts follow the filter of List.
func TestCountByStatus(t *testing.T) {
	svc, _, _ := stepsFixture(t, stepJobs{})
	ctx := context.Background()
	for _, st := range []runs.Status{runs.StatusComplete, runs.StatusComplete, runs.StatusComplete, runs.StatusFailed, runs.StatusSkipped, runs.StatusSkipped} {
		run, err := svc.Create(ctx, runs.CreateOpts{WorkspaceID: "ws", JobID: "demo", JobName: "demo", Harness: "fake"})
		if err != nil {
			t.Fatal(err)
		}
		end := runs.EndResult
		if st == runs.StatusFailed {
			end = runs.EndFailed
		}
		if st == runs.StatusSkipped {
			end = runs.EndWhen
		}
		if err := svc.Terminate(ctx, run.ID, st, end, nil); err != nil {
			t.Fatal(err)
		}
	}
	want := map[runs.Status]int{runs.StatusComplete: 3, runs.StatusFailed: 1, runs.StatusSkipped: 2}
	for _, st := range []runs.Status{runs.StatusRunning, runs.StatusExited, runs.StatusTimedOut, runs.StatusParked} {
		want[st] = 0
	}
	if got, err := svc.CountByStatus(ctx, runs.ListOpts{Workspace: "ws"}); err != nil || !reflect.DeepEqual(got, want) {
		t.Fatalf("counts: %v %v, want %v", got, err, want)
	}
	if got, err := svc.CountByStatus(ctx, runs.ListOpts{Status: string(runs.StatusFailed)}); err != nil || got[runs.StatusFailed] != 1 || got[runs.StatusComplete] != 0 || got[runs.StatusSkipped] != 0 {
		t.Fatalf("counts of failed: %v %v", got, err)
	}
	// A filter that matches nothing counts each status once, as zero.
	future, err := svc.CountByStatus(ctx, runs.ListOpts{Since: time.Now().UTC().Add(time.Hour).Format(time.RFC3339)})
	if err != nil || len(future) != 7 {
		t.Fatalf("counts of the future: %v %v", future, err)
	}
	for st, n := range future {
		if n != 0 || !runs.ValidStatus(string(st)) {
			t.Fatalf("counts of the future: %v", future)
		}
	}
}
