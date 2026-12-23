package runs_test

import (
	"context"
	"encoding/json"
	"os"
	"path/filepath"
	"testing"
	"time"

	"github.com/trebi-ai/trebi/internal/home"
	"github.com/trebi-ai/trebi/internal/job"
	"github.com/trebi-ai/trebi/internal/runs"
)

func TestStepViewsPlanAndRows(t *testing.T) {
	svc, st, _ := stepsFixture(t, stepJobs{})
	ctx := context.Background()
	j, err := job.ParseBytes("/jobs/demo/JOB.md", []byte(stepText(
		"id: a\n    run: echo one\n    outputs: {rows: {type: integer}}\n    inputs: {n: inputs.n}",
		"id: b\n    name: Second\n    run: echo {{ secrets.api }}\n    retry: {attempts: 3}",
		"id: c\n    run: echo three",
	)))
	if err != nil {
		t.Fatal(err)
	}
	plan, _ := json.Marshal(runs.StepRunPlan{Steps: j.Steps})
	run, err := svc.Create(ctx, runs.CreateOpts{WorkspaceID: "ws", JobID: "demo", JobName: "ops/demo", Kind: runs.KindJob, Runtime: runs.RuntimeSteps, StepsJSON: plan})
	if err != nil {
		t.Fatal(err)
	}
	now := time.Now().UTC().Format(time.RFC3339Nano)
	put := func(step string, try int, status, end string, exit int, outputs string, retry bool) {
		t.Helper()
		var retryAt any
		if retry {
			retryAt = now
		}
		if _, err := st.DB().Exec(`INSERT INTO run_steps (run_id, step_id, try, idx, type, status, end_reason, exit_code, started_at, ended_at,
			duration_ms, outputs_json, retry_at) VALUES (?,?,?,?,?,?,?,?,?,?,?,?,?)`,
			run.ID, step, try, 0, "command", status, end, exit, now, now, 10, outputs, retryAt); err != nil {
			t.Fatal(err)
		}
	}
	put("a", 1, "ok", "exit", 0, `{"rows":412}`, false)
	put("b", 1, "failed", "exit", 1, "", true)
	put("b", 2, "failed", "exit", 1, "", false)
	for try, text := range map[int]string{1: "first try\n", 2: "second try\n"} {
		p := home.RunStepOutPath(run.ID, "b", try)
		if err := os.MkdirAll(filepath.Dir(p), 0o700); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(p, []byte(text), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	if err := os.MkdirAll(home.RunStepDir(run.ID), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(home.RunStepOutPath(run.ID, "a", 1), []byte("one\n"), 0o600); err != nil {
		t.Fatal(err)
	}

	views, err := svc.StepViews(ctx, run)
	if err != nil || len(views) != 3 {
		t.Fatalf("views: %v %+v", err, views)
	}
	a, b, c := views[0], views[1], views[2]
	if a.Step != "a" || a.Index != 1 || a.Status != runs.StepOK || a.Outputs["rows"] != float64(412) || a.Summary != "412 rows" ||
		a.MaxTries != 1 || len(a.Tries) != 1 || a.Tries[0].Stdout != "one\n" || a.Tries[0].Try != 1 || a.DurationMS != 10 || len(a.Inputs) != 1 || a.Inputs[0] != "n" {
		t.Errorf("a = %+v tries %+v", a, a.Tries)
	}
	if b.Step != "b" || b.Name != "Second" || b.Status != runs.StepFailed || b.MaxTries != 3 || len(b.Tries) != 2 || b.DurationMS != 20 ||
		b.Tries[0].RetryAt == nil || b.Tries[1].RetryAt != nil || b.Tries[1].Stdout != "second try\n" || b.Tries[0].Try != 1 || b.Summary != "" || len(b.Secrets) != 1 || b.Secrets[0] != "api" {
		t.Errorf("b = %+v tries %+v", b, b.Tries)
	}
	if c.Step != "c" || c.Index != 3 || c.Status != runs.StepPending || len(c.Tries) != 0 || len(c.Inputs) != 0 || len(c.Secrets) != 0 || c.Outputs == nil {
		t.Errorf("c while live = %+v", c)
	}
	if err := svc.Terminate(ctx, run.ID, runs.StatusFailed, runs.EndStep, nil); err != nil {
		t.Fatal(err)
	}
	run, _ = svc.Get(ctx, run.ID)
	if views, err = svc.StepViews(ctx, run); err != nil || views[2].Status != runs.StepNotRun {
		t.Fatalf("c after the run: %v %+v", err, views)
	}
}

func TestStepViewsWhenRow(t *testing.T) {
	svc, st, _ := stepsFixture(t, stepJobs{})
	ctx := context.Background()
	run, err := svc.Create(ctx, runs.CreateOpts{WorkspaceID: "ws", JobID: "agt_cmo", JobName: "cmo", Kind: runs.KindAgent, Harness: "fake"})
	if err != nil {
		t.Fatal(err)
	}
	now := time.Now().UTC().Format(time.RFC3339Nano)
	if _, err := st.DB().Exec(`INSERT INTO run_steps (run_id, step_id, try, idx, type, status, end_reason, exit_code, started_at, ended_at, duration_ms, match_json)
		VALUES (?, 'when', 1, 0, 'check', 'skipped', 'no_match', 0, ?, ?, 5, '{"matched":false,"exit":0}')`, run.ID, now, now); err != nil {
		t.Fatal(err)
	}
	views, err := svc.StepViews(ctx, run)
	if err != nil || len(views) != 1 {
		t.Fatalf("views: %v %+v", err, views)
	}
	v := views[0]
	if v.Step != "when" || v.Index != 1 || v.Type != job.StepCheck || v.Status != runs.StepSkipped || v.Summary != "Not true" || v.Match == nil || v.Match.Matched || len(v.Tries) != 1 {
		t.Fatalf("view = %+v", v)
	}
	// A child run gives the cost and the owner agent of the step.
	child, err := svc.Create(ctx, runs.CreateOpts{WorkspaceID: "ws", JobID: "jb_call", JobName: "ops/call", Kind: runs.KindJob, Harness: "fake"})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := st.DB().Exec(`UPDATE runs SET tokens_cost_usd = 0.25 WHERE id = ?`, child.ID); err != nil {
		t.Fatal(err)
	}
	if _, err := st.DB().Exec(`INSERT INTO job_index (id, workspace_id, name, path, owner_id, updated_at) VALUES ('jb_call', 'ws', 'ops/call', 'p', 'agt_ops', ?)`, now); err != nil {
		t.Fatal(err)
	}
	if _, err := st.DB().Exec(`INSERT INTO job_index (id, workspace_id, name, path, kind, updated_at) VALUES ('agt_ops', 'ws', 'ops', 'p', 'agent', ?)`, now); err != nil {
		t.Fatal(err)
	}
	if _, err := st.DB().Exec(`INSERT INTO run_steps (run_id, step_id, try, idx, type, status, end_reason, exit_code, started_at, ended_at, duration_ms, child_run_id)
		VALUES (?, 'call', 1, 1, 'job', 'ok', 'exit', 0, ?, ?, 7, ?)`, run.ID, now, now, child.ID); err != nil {
		t.Fatal(err)
	}
	if views, err = svc.StepViews(ctx, run); err != nil || len(views) != 2 || views[1].ChildRunID != child.ID || views[1].CostUSD != 0.25 || views[1].JobAgent != "ops" || views[1].Index != 2 {
		t.Fatalf("views with a child: %v %+v", err, views)
	}
}

func TestStepSummary(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name string
		row  runs.RunStep
		want string
	}{
		{"one output", runs.RunStep{Outputs: map[string]any{"rows": float64(412)}}, "412 rows"},
		{"two outputs", runs.RunStep{Outputs: map[string]any{"a": float64(1), "b": float64(2)}}, ""},
		{"if", runs.RunStep{Status: runs.StepSkipped, EndReason: runs.StepEndIf}, "Skipped: the condition was false"},
		{"bypass", runs.RunStep{Status: runs.StepSkipped, EndReason: runs.StepEndBypass}, "Passed by Run anyway"},
		{"no match", runs.RunStep{Status: runs.StepSkipped, EndReason: runs.StepEndNoMatch}, "Not true"},
		{"ok", runs.RunStep{Status: runs.StepOK, EndReason: runs.StepEndExit}, ""},
	} {
		if got := runs.StepSummary(runs.PlannedStep{}, tc.row); got != tc.want {
			t.Errorf("%s: %q, want %q", tc.name, got, tc.want)
		}
	}
}
