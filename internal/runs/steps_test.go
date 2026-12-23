package runs_test

import (
	"context"
	"database/sql"
	"errors"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/trebi-ai/trebi/internal/files"
	"github.com/trebi-ai/trebi/internal/home"
	"github.com/trebi-ai/trebi/internal/job"
	"github.com/trebi-ai/trebi/internal/redact"
	"github.com/trebi-ai/trebi/internal/runs"
	"github.com/trebi-ai/trebi/internal/stepexec"
	"github.com/trebi-ai/trebi/internal/store"
	"github.com/trebi-ai/trebi/internal/storetest"
	"github.com/trebi-ai/trebi/internal/visor"
	"github.com/trebi-ai/trebi/internal/waittest"
)

// stepJobs is the job source of the step tests: a job id to its job text.
type stepJobs map[string]string

// StepJob parses the job text of id. An unknown job gives sql.ErrNoRows.
func (j stepJobs) StepJob(_ context.Context, id string) (*job.Job, error) {
	text, ok := j[id]
	if !ok {
		return nil, sql.ErrNoRows
	}
	return job.ParseBytes(filepath.Join(string(filepath.Separator), "jobs", id, "JOB.md"), []byte(text))
}

// StepJobErrors gives no issue: this job source sees no other job.
func (j stepJobs) StepJobErrors(context.Context, *job.Job) job.IssueList { return nil }

// TestStepRunComplete: two steps end ok, each with its printed output in
// the .out file and its log in the .log file (D11), and the bus tells when
// each try starts and ends.
func TestStepRunComplete(t *testing.T) {
	svc, st, _ := stepsFixture(t, stepJobs{"demo": stepText(
		"id: a\n    run: echo out; echo err >&2",
		"id: b\n    run: printf second",
	)})
	run := launchSteps(t, svc, "demo")
	done := waitTerminal(t, svc, run.ID)
	if done.Status != runs.StatusComplete || done.EndReason != runs.EndResult || done.Harness != "" {
		t.Fatalf("run: status=%s end=%s harness=%q", done.Status, done.EndReason, done.Harness)
	}
	rows := stepRows(t, svc, run.ID)
	if len(rows) != 2 {
		t.Fatalf("rows: %+v", rows)
	}
	for i, want := range []string{"a", "b"} {
		row := rows[i]
		if row.StepID != want || row.Status != runs.StepOK || row.EndReason != runs.StepEndExit || row.Try != 1 || row.Index != i || row.Type != job.StepCommand {
			t.Fatalf("row %d: %+v", i, row)
		}
		if row.ExitCode == nil || *row.ExitCode != 0 || row.EndedAt == nil || row.Error != "" || row.DurationMS < 0 {
			t.Fatalf("row %d: exit=%v ended=%v error=%q", i, row.ExitCode, row.EndedAt, row.Error)
		}
	}
	if out := stepFile(t, svc, run.ID, "a", false); out != "out" {
		t.Fatalf("printed output of a: %q", out)
	}
	if lg := stepFile(t, svc, run.ID, "a", true); lg != "err" {
		t.Fatalf("log of a: %q", lg)
	}
	if out := stepFile(t, svc, run.ID, "b", false); out != "second" {
		t.Fatalf("printed output of b: %q", out)
	}
	if n := busCount(t, st, "run.step.started", run.ID); n != 2 {
		t.Fatalf("run.step.started rows: %d", n)
	}
	if n := busCount(t, st, "run.step.ended", run.ID); n != 2 {
		t.Fatalf("run.step.ended rows: %d", n)
	}
}

// TestStepRunRetry: a failed step gets another try after its delay until it
// uses its tries. The run ends failed with the step end reason.
func TestStepRunRetry(t *testing.T) {
	svc, st, _ := stepsFixture(t, stepJobs{"demo": stepText("id: a\n    run: exit 1\n    retry: {attempts: 3, delay: 10ms}")})
	run := launchSteps(t, svc, "demo")
	done := waitTerminal(t, svc, run.ID)
	if done.Status != runs.StatusFailed || done.EndReason != runs.EndStep {
		t.Fatalf("run: status=%s end=%s", done.Status, done.EndReason)
	}
	rows := stepRows(t, svc, run.ID)
	if len(rows) != 3 {
		t.Fatalf("rows: %+v", rows)
	}
	for i, row := range rows {
		if row.Try != i+1 || row.Status != runs.StepFailed || row.EndReason != runs.StepEndExit || row.ExitCode == nil || *row.ExitCode != 1 {
			t.Fatalf("row %d: %+v", i, row)
		}
		if last := i == 2; (row.RetryAt != nil) == last {
			t.Fatalf("row %d: retry_at %v, want %v", i, row.RetryAt, !last)
		}
	}
	if n := busCount(t, st, "run.step.started", run.ID); n != 3 {
		t.Fatalf("run.step.started rows: %d, want one for each try", n)
	}
	var attrs string
	if err := st.DB().QueryRow(`SELECT attrs_json FROM event_log WHERE topic='run.failed' AND entity_id=?`, run.ID).Scan(&attrs); err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(attrs, `"runtime":"steps"`) || !strings.Contains(attrs, `"role":""`) {
		t.Fatalf("run.failed attrs: %s, want the runtime and the role of the run", attrs)
	}
}

// TestStepRunRetryOnExit: on_exit limits the tries to some exit codes.
func TestStepRunRetryOnExit(t *testing.T) {
	svc, _, _ := stepsFixture(t, stepJobs{"demo": stepText("id: a\n    run: exit 1\n    retry: {attempts: 3, delay: 10ms, on_exit: [2]}")})
	run := launchSteps(t, svc, "demo")
	if done := waitTerminal(t, svc, run.ID); done.Status != runs.StatusFailed || done.EndReason != runs.EndStep {
		t.Fatalf("run: status=%s end=%s", done.Status, done.EndReason)
	}
	rows := stepRows(t, svc, run.ID)
	if len(rows) != 1 || rows[0].RetryAt != nil {
		t.Fatalf("rows: %+v, want one try", rows)
	}
}

// TestStepRunTimeout: the time limit of a step ends its try long before the
// command ends.
func TestStepRunTimeout(t *testing.T) {
	svc, _, _ := stepsFixture(t, stepJobs{"demo": stepText("id: a\n    run: sleep 5\n    timeout: 100ms")})
	start := time.Now()
	run := launchSteps(t, svc, "demo")
	done := waitTerminal(t, svc, run.ID)
	if d := time.Since(start); d > waittest.D(2*time.Second) {
		t.Fatalf("the run took %s", d)
	}
	if done.Status != runs.StatusFailed || done.EndReason != runs.EndStep {
		t.Fatalf("run: status=%s end=%s", done.Status, done.EndReason)
	}
	rows := stepRows(t, svc, run.ID)
	if len(rows) != 1 || rows[0].Status != runs.StepFailed || rows[0].EndReason != runs.StepEndTimeout || rows[0].RetryAt != nil {
		t.Fatalf("rows: %+v, want one try that timed out", rows)
	}
}

// TestStepRunOnFailContinue: a step that fails with on_fail continue does
// not stop the run. The next step runs and the run ends complete.
func TestStepRunOnFailContinue(t *testing.T) {
	svc, _, _ := stepsFixture(t, stepJobs{"demo": stepText(
		"id: a\n    run: exit 1\n    on_fail: continue",
		"id: b\n    run: echo hi",
	)})
	run := launchSteps(t, svc, "demo")
	done := waitTerminal(t, svc, run.ID)
	if done.Status != runs.StatusComplete || done.EndReason != runs.EndResult {
		t.Fatalf("run: status=%s end=%s", done.Status, done.EndReason)
	}
	rows := stepRows(t, svc, run.ID)
	if len(rows) != 2 || rows[0].Status != runs.StepFailed || rows[0].EndReason != runs.StepEndExit || rows[1].Status != runs.StepOK {
		t.Fatalf("rows: %+v", rows)
	}
}

// TestStepRunIf: a step whose condition is false gets a skipped row.
func TestStepRunIf(t *testing.T) {
	svc, _, _ := stepsFixture(t, stepJobs{"demo": stepText(
		"id: a\n    run: exit 1\n    on_fail: continue",
		"id: b\n    run: echo hi\n    if: 'steps.a.status == \"ok\"'",
		"id: c\n    run: echo there",
	)})
	run := launchSteps(t, svc, "demo")
	done := waitTerminal(t, svc, run.ID)
	if done.Status != runs.StatusComplete || done.EndReason != runs.EndResult {
		t.Fatalf("run: status=%s end=%s", done.Status, done.EndReason)
	}
	rows := stepRows(t, svc, run.ID)
	if len(rows) != 3 || rows[1].StepID != "b" || rows[1].Status != runs.StepSkipped || rows[1].EndReason != runs.StepEndIf || rows[1].EndedAt == nil {
		t.Fatalf("rows: %+v", rows)
	}
	if out := stepFile(t, svc, run.ID, "c", false); out != "there" {
		t.Fatalf("printed output of c: %q", out)
	}
}

// TestStepRunKill: a kill stops the loop, the try and its process group. The
// row says why, and no process of the step is left.
func TestStepRunKill(t *testing.T) {
	dir := t.TempDir()
	svc, st, _ := stepsFixture(t, stepJobs{"demo": stepText("id: a\n    run: echo $$ > pid; sleep 5")})
	run := launchSteps(t, svc, "demo", func(o *runs.LaunchOpts) { o.WorkingDir = dir })
	waitStepSession(t, st, run.ID, "a")
	var pid int
	waittest.Until(t, "the process of the step", func() bool {
		b, err := os.ReadFile(filepath.Join(dir, "pid"))
		if err != nil {
			return false
		}
		pid, err = strconv.Atoi(strings.TrimSpace(string(b)))
		return err == nil && pid > 0
	})
	if err := svc.Kill(context.Background(), run.ID); err != nil {
		t.Fatal(err)
	}
	done := waitTerminal(t, svc, run.ID)
	if done.Status != runs.StatusExited || done.EndReason != runs.EndKill {
		t.Fatalf("run: status=%s end=%s", done.Status, done.EndReason)
	}
	rows := stepRows(t, svc, run.ID)
	if len(rows) != 1 || rows[0].Status != runs.StepFailed || rows[0].EndReason != runs.StepEndKill || rows[0].RetryAt != nil {
		t.Fatalf("rows: %+v", rows)
	}
	waitProcGone(t, pid)
	if svc.StepRunActive(run.ID) {
		t.Fatal("the loop of the run is still live")
	}
}

// TestStepRunRedactsLog: a secret value of the env of a step is a marker in
// the printed output and in the log (D3).
func TestStepRunRedactsLog(t *testing.T) {
	svc, _, _ := stepsFixture(t, stepJobs{"demo": stepText(
		`id: a` + "\n    " + `run: 'echo "$TOKEN"; echo "$TOKEN" >&2'` + "\n    " + `env: {TOKEN: "secret:tok"}`,
	)})
	svc.WithSecrets(&fakeExpander{vals: map[string]string{"tok": "log-value-12345"}})
	run := launchSteps(t, svc, "demo")
	if done := waitTerminal(t, svc, run.ID); done.Status != runs.StatusComplete {
		t.Fatalf("run: status=%s end=%s", done.Status, done.EndReason)
	}
	for _, stderr := range []bool{false, true} {
		got := stepFile(t, svc, run.ID, "a", stderr)
		if got != redact.Marker("tok") {
			t.Fatalf("file (stderr %v): %q", stderr, got)
		}
	}
}

// TestStepRunLogCap: each output file stops at the size limit with one
// marker line, and the row says that it cut the file.
func TestStepRunLogCap(t *testing.T) {
	line := strings.Repeat("0123456789", 4)
	// A block is 100 lines of 41 bytes. Each line of the YAML block scalar
	// has its indent again.
	block := strings.Repeat(line+"\n      ", 100)
	// 2700 blocks of 4100 bytes are past the 10 MiB limit of each file.
	svc, _, _ := stepsFixture(t, stepJobs{"demo": stepText(
		"id: a\n    run: |\n      i=0\n      while [ $i -lt 2700 ]; do printf '" + block + "'; printf '" + block + "' >&2; i=$((i+1)); done",
	)})
	run := launchSteps(t, svc, "demo")
	if done := waitTerminal(t, svc, run.ID); done.Status != runs.StatusComplete {
		t.Fatalf("run: status=%s end=%s", done.Status, done.EndReason)
	}
	rows := stepRows(t, svc, run.ID)
	if len(rows) != 1 || !rows[0].LogTruncated || !rows[0].OutTruncated || rows[0].LogBytes <= stepexec.DefaultLogCap || rows[0].OutBytes <= stepexec.DefaultLogCap {
		t.Fatalf("rows: %+v", rows)
	}
	for _, stderr := range []bool{false, true} {
		path, _, err := svc.StepStdout(context.Background(), run.ID, "a", 0)
		if stderr {
			path, _, err = svc.StepLog(context.Background(), run.ID, "a", 0)
		}
		if err != nil {
			t.Fatal(err)
		}
		f, err := os.Open(path)
		if err != nil {
			t.Fatal(err)
		}
		if _, err := f.Seek(-256, 2); err != nil {
			t.Fatal(err)
		}
		tail := make([]byte, 256)
		_, _ = f.Read(tail)
		_ = f.Close()
		if !strings.HasSuffix(string(tail), "[trebi: size limit reached; the rest is dropped]\n") {
			t.Fatalf("file (stderr %v) does not end with the marker line: %q", stderr, tail)
		}
	}
}

// TestStepRunSurvivesRestart: a try that runs when Trebi stops goes on in
// the visor. The next daemon follows it and the run ends complete.
func TestStepRunSurvivesRestart(t *testing.T) {
	jobs := stepJobs{"demo": stepText("id: a\n    run: sleep 0.5; echo done")}
	svc, st, v := stepsFixture(t, jobs)
	ctx := context.Background()
	run := launchSteps(t, svc, "demo")
	waitStepSession(t, st, run.ID, "a")
	svc.DetachStepRuns(ctx)
	if svc.StepRunActive(run.ID) {
		t.Fatal("the loop of the run is still live after the detach")
	}
	if got, _ := svc.Get(ctx, run.ID); got.Status != runs.StatusRunning {
		t.Fatalf("detached run: status=%s end=%s", got.Status, got.EndReason)
	}
	svc2 := restartSteps(t, jobs, st, v)
	svc2.RecoverSteps(ctx)
	if !svc2.StepRunActive(run.ID) {
		t.Fatal("the run has no loop after the restart")
	}
	done := waitTerminal(t, svc2, run.ID)
	if done.Status != runs.StatusComplete || done.EndReason != runs.EndResult {
		t.Fatalf("run: status=%s end=%s", done.Status, done.EndReason)
	}
	rows := stepRows(t, svc2, run.ID)
	if len(rows) != 1 || rows[0].Status != runs.StepOK || rows[0].EndedAt == nil {
		t.Fatalf("rows: %+v", rows)
	}
	if out := stepFile(t, svc2, run.ID, "a", false); out != "done" {
		t.Fatalf("printed output of a: %q", out)
	}
	if n := busCount(t, st, "run.step.started", run.ID); n != 1 {
		t.Fatalf("run.step.started rows: %d, want one: the restart starts no try", n)
	}
}

// TestStepRunLost: at a restart, a running row with a dead session and no
// result file is lost. The step gets another try when its rule allows it.
func TestStepRunLost(t *testing.T) {
	jobs := stepJobs{"demo": stepText(
		"id: a\n    run: |\n      if [ \"$TREBI_STEP_TRY\" = 1 ]; then sleep 30; else echo done; fi\n    retry: {attempts: 2, delay: 10ms}",
	)}
	svc, st, v := stepsFixture(t, jobs)
	ctx := context.Background()
	run := launchSteps(t, svc, "demo")
	sess := waitStepSession(t, st, run.ID, "a")
	svc.DetachStepRuns(ctx)
	if err := v.Stop(ctx, sess); err != nil {
		t.Fatal(err)
	}
	waittest.Until(t, "the session to end", func() bool {
		s, err := v.Session(ctx, sess)
		return err != nil || !visor.Followable(s.State)
	})
	// A crash of the try leaves no result file.
	if err := os.Remove(filepath.Join(home.RunStepDir(run.ID), "a.1.result.json")); err != nil {
		t.Log("no result file to remove:", err)
	}
	svc2 := restartSteps(t, jobs, st, v)
	svc2.RecoverSteps(ctx)
	rows := stepRows(t, svc2, run.ID)
	if len(rows) < 1 || rows[0].Status != runs.StepFailed || rows[0].EndReason != runs.StepEndLost || rows[0].RetryAt == nil {
		t.Fatalf("rows after the restart: %+v", rows)
	}
	done := waitTerminal(t, svc2, run.ID)
	if done.Status != runs.StatusComplete || done.EndReason != runs.EndResult {
		t.Fatalf("run: status=%s end=%s", done.Status, done.EndReason)
	}
	rows = stepRows(t, svc2, run.ID)
	if len(rows) != 2 || rows[1].Try != 2 || rows[1].Status != runs.StepOK {
		t.Fatalf("rows: %+v", rows)
	}
}

// TestReaperStepsMaxDuration: the run limit ends a step run that runs past
// it, a test of a step included. The try ends as killed.
func TestReaperStepsMaxDuration(t *testing.T) {
	svc, _, _ := stepsFixture(t, stepJobs{"demo": stepText("id: a\n    run: sleep 5")})
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	r := runs.NewReaper(svc).WithInterval(20 * time.Millisecond)
	go r.Start(ctx)
	defer r.Stop()
	for _, role := range []string{"", runs.RoleTest} {
		run := launchSteps(t, svc, "demo", func(o *runs.LaunchOpts) { o.MaxDurationMS, o.Role = 200, role })
		done := waitTerminal(t, svc, run.ID)
		if done.Status != runs.StatusTimedOut || done.EndReason != runs.EndMaxDuration {
			t.Fatalf("role %q: status=%s end=%s", role, done.Status, done.EndReason)
		}
		rows := stepRows(t, svc, run.ID)
		if len(rows) != 1 || rows[0].Status != runs.StepFailed || rows[0].EndReason != runs.StepEndKill {
			t.Fatalf("role %q: rows %+v", role, rows)
		}
		if svc.StepRunActive(run.ID) {
			t.Fatalf("role %q: the loop of the run is still live", role)
		}
	}
}

// TestStepRunTest: a test of one step has the role test and names its step,
// also when it runs the steps before it. It runs the step also when its if:
// is false, and the first line of its log says so. It has no outputs
// contract: the typed values of the steps before it have no row.
func TestStepRunTest(t *testing.T) {
	svc, _, _ := stepsFixture(t, stepJobs{"demo": `---
runtime: steps
outputs: {x: {type: string}}
steps:
  - id: a
    run: 'echo "{\"x\":\"hi\"}"'
    outputs: {x: {type: string}}
  - id: b
    run: 'echo "{{ steps.a.x }} later"'
    if: steps.a.x == "nope"
---
`})
	for _, tc := range []struct {
		name string
		plan runs.StepPlan
		rows int
		out  string
	}{
		{"typed values", runs.StepPlan{StartAt: "b", StopAfter: "b", Seed: runs.StepSeed{"a": {"x": "typed"}}}, 1, "typed later"},
		{"the steps before it", runs.StepPlan{StopAfter: "b"}, 2, "hi later"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			run := launchSteps(t, svc, "demo", func(o *runs.LaunchOpts) {
				o.Role, o.FromStep, o.BypassOverlap, o.Steps = runs.RoleTest, "b", true, &tc.plan
			})
			done := waitTerminal(t, svc, run.ID)
			if done.Status != runs.StatusComplete || done.Role != runs.RoleTest || done.FromStep != "b" || done.OutputsState != "" || len(done.Outputs) != 0 {
				t.Fatalf("run: status=%s role=%q from_step=%q outputs_state=%q outputs=%v", done.Status, done.Role, done.FromStep, done.OutputsState, done.Outputs)
			}
			rows := stepRows(t, svc, run.ID)
			if len(rows) != tc.rows || rows[len(rows)-1].StepID != "b" || rows[len(rows)-1].Status != runs.StepOK {
				t.Fatalf("rows: %+v, want %d rows and b ok", rows, tc.rows)
			}
			if out := stepFile(t, svc, run.ID, "b", false); out != tc.out {
				t.Fatalf("printed output of b: %q, want %q", out, tc.out)
			}
			if lg := stepFile(t, svc, run.ID, "b", true); lg != `The condition steps.a.x == "nope" is false. The test runs the step anyway.` {
				t.Fatalf("log of b: %q", lg)
			}
		})
	}
}

// TestListHidesStepRole: a child run of role step is out of the list of
// runs. Its parent run and a role filter list it.
func TestListHidesStepRole(t *testing.T) {
	svc, _, _ := stepsFixture(t, stepJobs{})
	ctx := context.Background()
	opts := runs.CreateOpts{WorkspaceID: "ws", JobID: "demo", JobName: "demo", Harness: "fake"}
	parent, err := svc.Create(ctx, opts)
	if err != nil {
		t.Fatal(err)
	}
	opts.Role, opts.ParentRunID, opts.ParentStepID = runs.RoleStep, parent.ID, "a"
	if _, err := svc.Create(ctx, opts); err != nil {
		t.Fatal(err)
	}
	ids := func(o runs.ListOpts) []string {
		list, err := svc.List(ctx, o)
		if err != nil {
			t.Fatal(err)
		}
		var out []string
		for _, r := range list {
			out = append(out, r.ID)
		}
		return out
	}
	if got := ids(runs.ListOpts{Workspace: "ws"}); len(got) != 1 || got[0] != parent.ID {
		t.Fatalf("List: %v, want the parent run only", got)
	}
	if got := ids(runs.ListOpts{Workspace: "ws", ParentRunID: parent.ID}); len(got) != 1 || got[0] == parent.ID {
		t.Fatalf("List of the children: %v, want the step run", got)
	}
	if got := ids(runs.ListOpts{Workspace: "ws", Roles: []string{runs.RoleStep}}); len(got) != 1 || got[0] == parent.ID {
		t.Fatalf("List of a role: %v, want the step run", got)
	}
}

// TestRunStepsSummary: Get and List give the step summary of a step run. A
// prompt run has none.
func TestRunStepsSummary(t *testing.T) {
	svc, _, _ := stepsFixture(t, stepJobs{"demo": stepText(
		"id: a\n    run: echo hi",
		"id: b\n    run: exit 1\n    retry: {attempts: 2, delay: 10ms}",
		"id: c\n    run: echo there",
	)})
	ctx := context.Background()
	run := launchSteps(t, svc, "demo")
	waitTerminal(t, svc, run.ID)
	got, err := svc.Get(ctx, run.ID)
	if err != nil {
		t.Fatal(err)
	}
	want := runs.StepsSummary{Total: 3, Done: 1, FailedIndex: 2, FailedStep: "b", FailedName: "b", FailedTries: 2, NotNeeded: 1}
	if got.Steps == nil || *got.Steps != want {
		t.Fatalf("Get: steps %+v, want %+v", got.Steps, want)
	}
	list, err := svc.List(ctx, runs.ListOpts{Job: "demo"})
	if err != nil || len(list) != 1 || list[0].Steps == nil || *list[0].Steps != want {
		t.Fatalf("List: %+v %v", list, err)
	}
	tui, err := svc.Create(ctx, runs.CreateOpts{WorkspaceID: "ws", JobID: "demo", JobName: "demo", Harness: "fake"})
	if err != nil {
		t.Fatal(err)
	}
	if got, _ := svc.Get(ctx, tui.ID); got.Steps != nil {
		t.Fatalf("a prompt run has steps %+v", got.Steps)
	}
}

// TestPlannedNames: the plan of a run lists each step with its max tries,
// the names of its inputs and the names of the secrets that it uses (D9).
func TestPlannedNames(t *testing.T) {
	svc, _, _ := stepsFixture(t, stepJobs{"demo": stepText(
		"id: a\n    run: echo hi\n    outputs: {x: {type: string}}",
		`id: b`+"\n    "+`run: 'echo "{{ secrets.db-pass }}"'`+"\n    "+`env: {TOK: "secret:api-key"}`+"\n    "+`inputs: {n: steps.a.x}`+"\n    "+`retry: 4`,
	)})
	ctx := context.Background()
	run := launchSteps(t, svc, "demo")
	waitTerminal(t, svc, run.ID)
	plan, err := svc.RunStepPlan(ctx, run.ID)
	if err != nil {
		t.Fatal(err)
	}
	planned := plan.Planned()
	if len(planned) != 2 {
		t.Fatalf("planned: %+v", planned)
	}
	if planned[0].Tries != 1 || planned[0].Inputs != nil || planned[0].Secrets != nil {
		t.Fatalf("step a: %+v", planned[0])
	}
	b := planned[1]
	if b.ID != "b" || b.Index != 1 || b.Tries != 4 || len(b.Inputs) != 1 || b.Inputs[0] != "n" || len(b.Secrets) != 2 || b.Secrets[0] != "api-key" || b.Secrets[1] != "db-pass" {
		t.Fatalf("step b: %+v", b)
	}
}

// TestStepLogNewest: try 0 is the newest try of a step. An unknown step or
// try gives sql.ErrNoRows.
func TestStepLogNewest(t *testing.T) {
	svc, _, _ := stepsFixture(t, stepJobs{"demo": stepText("id: a\n    run: exit 1\n    retry: {attempts: 2, delay: 10ms}")})
	ctx := context.Background()
	run := launchSteps(t, svc, "demo")
	waitTerminal(t, svc, run.ID)
	path, live, err := svc.StepLog(ctx, run.ID, "a", 0)
	if err != nil || live || !strings.HasSuffix(path, "a.2.log") {
		t.Fatalf("StepLog: %q live=%v err=%v", path, live, err)
	}
	if path, live, err = svc.StepStdout(ctx, run.ID, "a", 0); err != nil || live || !strings.HasSuffix(path, "a.2.out") {
		t.Fatalf("StepStdout: %q live=%v err=%v", path, live, err)
	}
	for _, tc := range []struct {
		step string
		try  int
	}{{"nope", 0}, {"a", 3}} {
		if _, _, err := svc.StepLog(ctx, run.ID, tc.step, tc.try); !errors.Is(err, sql.ErrNoRows) {
			t.Fatalf("StepLog %s try %d: err %v, want sql.ErrNoRows", tc.step, tc.try, err)
		}
	}
}

// stepText is a step job with the given steps. The lines of a step start
// with four spaces.
func stepText(steps ...string) string {
	return "---\nruntime: steps\nsteps:\n  - " + strings.Join(steps, "\n  - ") + "\n---\n"
}

// stepsFixture builds a runs service on the job source jobs. The visor of
// its step sessions runs in this process.
func stepsFixture(t *testing.T, jobs stepJobs) (*runs.Service, *store.Store, visor.Host) {
	t.Helper()
	dir := t.TempDir()
	home.SetBase(dir)
	t.Setenv("TREBI_HOME", dir)
	t.Cleanup(func() { home.SetBase("") })
	st, err := storetest.OpenPath(filepath.Join(dir, "r.db"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = st.Close() })
	svc := runs.New(st, nil, files.New(files.DefaultMaxBytes))
	svc.SetStepSource(jobs)
	ctx := context.Background()
	host, err := svc.SessionHost(ctx)
	if err != nil {
		t.Fatal(err)
	}
	// The visor closes after the loops: the holders of its sessions keep
	// their processes, as the visor of the daemon does.
	t.Cleanup(func() {
		svc.DetachStepRuns(ctx)
		svc.CloseCLIRuns(ctx)
	})
	return svc, st, host
}

// launchSteps starts a step run of jobID.
func launchSteps(t *testing.T, svc *runs.Service, jobID string, opts ...func(*runs.LaunchOpts)) *runs.Run {
	t.Helper()
	lopts := runs.LaunchOpts{CreateOpts: runs.CreateOpts{
		WorkspaceID: "ws", JobID: jobID, JobName: jobID, Kind: runs.KindJob,
		Runtime: runs.RuntimeSteps, Reason: runs.ReasonManual, WorkingDir: t.TempDir(),
	}}
	for _, fn := range opts {
		fn(&lopts)
	}
	run, outcome, err := svc.CreateAndLaunch(context.Background(), lopts)
	if err != nil {
		t.Fatal(err)
	}
	if outcome != "" {
		t.Fatalf("overlap outcome %q, want none", outcome)
	}
	return run
}

// stepRows reads the step rows of a run.
func stepRows(t *testing.T, svc *runs.Service, runID string) []runs.RunStep {
	t.Helper()
	rows, err := svc.RunSteps(context.Background(), runID)
	if err != nil {
		t.Fatal(err)
	}
	return rows
}

// stepFile reads the printed output (stderr: the log) of the newest try of
// a step.
func stepFile(t *testing.T, svc *runs.Service, runID, stepID string, stderr bool) string {
	t.Helper()
	path, live, err := svc.StepStdout(context.Background(), runID, stepID, 0)
	if stderr {
		path, live, err = svc.StepLog(context.Background(), runID, stepID, 0)
	}
	if err != nil || live {
		t.Fatalf("file of %s: path=%q live=%v err=%v", stepID, path, live, err)
	}
	b, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	return strings.TrimRight(string(b), "\n")
}

// waitStepSession waits until the newest try of a step has a visor session.
func waitStepSession(t *testing.T, st *store.Store, runID, stepID string) string {
	t.Helper()
	var id string
	waittest.Until(t, "the visor session of step "+stepID, func() bool {
		id = stepSession(t, st, runID, stepID)
		return id != ""
	})
	return id
}

// stepSession reads the visor session of the newest try of a step.
func stepSession(t *testing.T, st *store.Store, runID, stepID string) string {
	t.Helper()
	var id string
	if err := st.DB().QueryRow(`SELECT visor_session_id FROM run_steps WHERE run_id=? AND step_id=? ORDER BY try DESC LIMIT 1`, runID, stepID).Scan(&id); err != nil && !errors.Is(err, sql.ErrNoRows) {
		t.Fatal(err)
	}
	return id
}

// restartSteps builds the service of the next daemon on the store and the
// visor of a step fixture.
func restartSteps(t *testing.T, jobs stepJobs, st *store.Store, host visor.Host) *runs.Service {
	t.Helper()
	svc := runs.New(st, nil, files.New(files.DefaultMaxBytes))
	svc.SetStepSource(jobs)
	svc.SetSessionHost(host)
	t.Cleanup(func() { svc.DetachStepRuns(context.Background()) })
	return svc
}
