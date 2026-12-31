package daemon_test

import (
	"context"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"encoding/json"

	"github.com/oklog/ulid/v2"

	"github.com/trebi-ai/trebi/internal/audience"
	"github.com/trebi-ai/trebi/internal/daemon"
	"github.com/trebi-ai/trebi/internal/home"
	"github.com/trebi-ai/trebi/internal/store"
	"github.com/trebi-ai/trebi/internal/storetest"
	"github.com/trebi-ai/trebi/internal/waittest"
	"github.com/trebi-ai/trebi/internal/workspaces"
)

type escalationFixture struct {
	cp      *daemon.ControlPlane
	st      *store.Store
	wsID    string
	jobID   string
	ownerID string
}

func newEscalationFixture(t *testing.T) *escalationFixture {
	t.Helper()
	dir := t.TempDir()
	home.SetBase(dir)
	t.Setenv("TREBI_HOME", dir)
	t.Setenv("TREBI_FAKE_HARNESS", "1")
	t.Cleanup(func() { home.SetBase("") })

	wsPath := filepath.Join(dir, "ws")
	agentDir := filepath.Join(wsPath, "agents", "keeper")
	jobDir := filepath.Join(agentDir, "build")
	if err := os.MkdirAll(jobDir, 0o755); err != nil {
		t.Fatal(err)
	}
	files := map[string]string{
		filepath.Join(agentDir, "AGENT.md"): "---\ndescription: Test agent.\nharness: fake\n---\n\nKeep the repository healthy.\n",
		filepath.Join(jobDir, "JOB.md"):     "---\nharness: fake\n---\n\nBuild the repository.\n",
	}
	for path, content := range files {
		if err := os.WriteFile(path, []byte(content), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	st, err := storetest.OpenPath(filepath.Join(dir, "trebi.db"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = st.Close() })
	cp := daemon.New(st, daemon.Options{})
	ctx := context.Background()
	ws, err := cp.Workspaces.Add(ctx, wsPath, "escalation")
	if err != nil {
		t.Fatal(err)
	}
	if err := cp.Workspaces.RebuildIndex(ctx, ws); err != nil {
		t.Fatal(err)
	}
	f := &escalationFixture{cp: cp, st: st, wsID: ws.ID}
	for name, id := range map[string]*string{"keeper/build": &f.jobID, "keeper": &f.ownerID} {
		if err := st.DB().QueryRow(`SELECT id FROM job_index WHERE workspace_id=? AND name=?`, ws.ID, name).Scan(id); err != nil {
			t.Fatal(err)
		}
	}
	return f
}

func insertRunFailure(t *testing.T, f *escalationFixture, id, kind string, seq int64) {
	t.Helper()
	now := time.Now().UTC().Format(time.RFC3339Nano)
	if _, err := f.st.DB().Exec(`INSERT INTO runs
		(id,workspace_id,job_id,kind,status,end_reason,trace_id,started_at,updated_at)
		VALUES (?,?,?,?,?,?,?,?,?)`,
		id, f.wsID, f.jobID, kind, "failed", "failed", ulid.Make().String(), now, now); err != nil {
		t.Fatal(err)
	}
	attrs := map[string]string{
		"workspace": f.wsID, "job_id": f.jobID, "job_name": "keeper/build", "kind": kind,
		"owner_id": f.ownerID, "end_reason": "failed", "status": "failed",
	}
	raw, err := json.Marshal(attrs)
	if err != nil {
		t.Fatal(err)
	}
	f.cp.Alerts.HandleEvent(context.Background(), store.StreamEvent{Seq: seq, Topic: "run.failed", ID: id, Attrs: raw})
}

func TestOwnedJobFailureEscalatesThenRaises(t *testing.T) {
	ctx := context.Background()
	f := newEscalationFixture(t)
	for i := 0; i < 2; i++ {
		insertRunFailure(t, f, "job-fail-"+string(rune('a'+i)), "job", int64(i+1))
	}
	var queueCount, failureCount int
	if err := f.st.DB().QueryRowContext(ctx, `SELECT COUNT(*) FROM event_queue WHERE connector='escalation'`).Scan(&queueCount); err != nil {
		t.Fatal(err)
	}
	if err := f.st.DB().QueryRowContext(ctx, `SELECT COUNT(*) FROM inbox_items WHERE alert_kind='run_failed'`).Scan(&failureCount); err != nil {
		t.Fatal(err)
	}
	if queueCount != 2 || failureCount != 0 {
		t.Fatalf("escalations=%d failures=%d want 2/0", queueCount, failureCount)
	}

	insertRunFailure(t, f, "job-fail-fourth", "job", int64(4))
	runCtx, cancel := context.WithCancel(ctx)
	defer cancel()
	f.cp.Start(runCtx)
	defer f.cp.Stop()
	if err := f.st.DB().QueryRowContext(ctx, `SELECT COUNT(*) FROM event_queue WHERE connector='escalation'`).Scan(&queueCount); err != nil {
		t.Fatal(err)
	}
	if err := f.st.DB().QueryRowContext(ctx, `SELECT COUNT(*) FROM inbox_items WHERE alert_kind='run_failed' AND run_id='job-fail-fourth'`).Scan(&failureCount); err != nil {
		t.Fatal(err)
	}
	if queueCount != 2 || failureCount != 1 {
		t.Fatalf("after third escalations=%d failures=%d want 2/1", queueCount, failureCount)
	}
	var reason string
	waittest.Until(t, "the owner escalation run to launch", func() bool {
		err := f.st.DB().QueryRowContext(ctx, `SELECT reason FROM runs WHERE job_id=? AND kind='agent'`, f.ownerID).Scan(&reason)
		return err == nil
	})
	if reason != "escalation" {
		t.Fatalf("owner wake reason=%q", reason)
	}
}

// A daily job fails once a day, so a 24-hour window never fills. The limit
// counts the hand-offs since the last complete run, and a complete run
// starts the count again.
func TestDailyJobFailureRaisesAfterTwoHandoffs(t *testing.T) {
	ctx := context.Background()
	f := newEscalationFixture(t)
	day := func(n int) string {
		return time.Now().UTC().Add(time.Duration(-n) * 24 * time.Hour).Format(time.RFC3339Nano)
	}
	if _, err := f.st.DB().Exec(`INSERT INTO runs (id,workspace_id,job_id,kind,reason,status,end_reason,trace_id,started_at,ended_at,updated_at)
		VALUES ('job-ok','`+f.wsID+`','`+f.jobID+`','job','schedule','complete','sentinel','t',?,?,?)`, day(4), day(4), day(4)); err != nil {
		t.Fatal(err)
	}
	count := func(q string, args ...any) int {
		t.Helper()
		var n int
		if err := f.st.DB().QueryRowContext(ctx, q, args...).Scan(&n); err != nil {
			t.Fatal(err)
		}
		return n
	}
	for i, id := range []string{"day-1", "day-2"} {
		insertRunFailure(t, f, id, "job", int64(i+1))
		// The agent marks the hand-off done, and the job fails the next day.
		if _, err := f.st.DB().Exec(`UPDATE event_queue SET status='done', created_at=? WHERE event_id=?`,
			day(3-i), "escalation:"+f.jobID+":"+id); err != nil {
			t.Fatal(err)
		}
	}
	insertRunFailure(t, f, "day-3", "job", 3)
	if n := count(`SELECT COUNT(*) FROM inbox_items WHERE alert_kind='run_failed' AND run_id='day-3'`); n != 1 {
		t.Fatalf("third daily failure: run_failed=%d want 1", n)
	}
	if n := count(`SELECT COUNT(*) FROM event_queue WHERE connector='escalation'`); n != 2 {
		t.Fatalf("hand-offs=%d want 2", n)
	}

	if _, err := f.st.DB().Exec(`INSERT INTO runs (id,workspace_id,job_id,kind,reason,status,end_reason,trace_id,started_at,ended_at,updated_at)
		VALUES ('job-ok-2','`+f.wsID+`','`+f.jobID+`','job','manual','complete','sentinel','t',?,?,?)`,
		time.Now().UTC().Format(time.RFC3339Nano), time.Now().UTC().Format(time.RFC3339Nano), time.Now().UTC().Format(time.RFC3339Nano)); err != nil {
		t.Fatal(err)
	}
	insertRunFailure(t, f, "day-4", "job", 4)
	if n := count(`SELECT COUNT(*) FROM event_queue WHERE event_id=?`, "escalation:"+f.jobID+":day-4"); n != 1 {
		t.Fatalf("after a complete run: hand-off=%d want 1", n)
	}
}

// TestEscalationOmitsPrivateTranscript: the owner reads with the household,
// so the tail of a run that only Emma heard becomes one line.
func TestEscalationOmitsPrivateTranscript(t *testing.T) {
	ctx := context.Background()
	f := newEscalationFixture(t)
	people := []audience.Person{audience.AdminPerson("", "ops@example.com")}
	if _, err := f.cp.Workspaces.Patch(ctx, f.wsID, workspaces.Patch{People: &people}); err != nil {
		t.Fatal(err)
	}
	emma, err := f.cp.Audience.Stamp(ctx, audience.Place{Instance: "con_wa", Room: "22@lid"}, []audience.Member{"con_wa:22@lid"})
	if err != nil {
		t.Fatal(err)
	}
	household, err := f.cp.Audience.Household(ctx)
	if err != nil {
		t.Fatal(err)
	}
	for i, c := range []struct{ id, audience string }{{"run-emma", emma}, {"run-household", household.ID}} {
		now := time.Now().UTC().Format(time.RFC3339Nano)
		if _, err := f.st.DB().Exec(`INSERT INTO runs
			(id,workspace_id,job_id,kind,status,end_reason,trace_id,started_at,updated_at,runtime,audience_id,viewer_id)
			VALUES (?,?,?,'job','failed','failed',?,?,?,'cli',?,?)`,
			c.id, f.wsID, f.jobID, ulid.Make().String(), now, now, c.audience, c.audience); err != nil {
			t.Fatal(err)
		}
		raw, _ := json.Marshal(map[string]string{
			"workspace": f.wsID, "job_id": f.jobID, "job_name": "keeper/build", "kind": "job",
			"owner_id": f.ownerID, "end_reason": "failed", "status": "failed",
		})
		f.cp.Alerts.HandleEvent(ctx, store.StreamEvent{Seq: int64(i + 1), Topic: "run.failed", ID: c.id, Attrs: raw})
	}
	prompt := func(runID string) string {
		var p string
		if err := f.st.DB().QueryRowContext(ctx, `SELECT prompt FROM event_queue WHERE event_id=?`,
			"escalation:"+f.jobID+":"+runID).Scan(&p); err != nil {
			t.Fatalf("escalation of %s: %v", runID, err)
		}
		return p
	}
	if p := prompt("run-emma"); !strings.Contains(p, "The transcript is private to the people of") {
		t.Fatalf("private run prompt:\n%s", p)
	}
	if p := prompt("run-household"); strings.Contains(p, "private") {
		t.Fatalf("household run prompt:\n%s", p)
	}
}

// TestRouteFailureSteps: a failed step run wakes the owner with the step
// that failed, the end of its log and of its printed output, and the command
// that starts again at that step. The failed run gets a failure_routed event
// that holds the queue row of the wake.
func TestRouteFailureSteps(t *testing.T) {
	f := newEscalationFixture(t)
	var log strings.Builder
	for i := 1; i <= 60; i++ {
		fmt.Fprintf(&log, "log %02d\n", i)
	}
	if err := os.MkdirAll(home.RunLogDir("step-fail"), 0o755); err != nil {
		t.Fatal(err)
	}
	for path, text := range map[string]string{
		home.RunStepLogPath("step-fail", "two", 3): log.String(),
		home.RunStepOutPath("step-fail", "two", 3): "out one\nout two\n",
	} {
		if err := os.WriteFile(path, []byte(text), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	insertStepFailure(t, f, "step-fail", stepPlan("", ""))
	var prompt, queueID string
	if err := f.st.DB().QueryRow(`SELECT id, prompt FROM event_queue WHERE event_id=?`,
		"escalation:"+f.jobID+":step-fail").Scan(&queueID, &prompt); err != nil {
		t.Fatal(err)
	}
	for _, want := range []string{
		"Owned step job failed.", "Job: keeper/build", "Failed run: step-fail",
		"Failed step: Build (two), try 3 of 3", "End reason: exit (exit code 1)", "Error: The step failed",
		"Log tail (last 40 lines):\nlog 21\n", "log 60\nPrinted output (last 40 lines):\nout one\nout two\n",
		"To start again at this step: trebi runs retry step-fail --from two",
	} {
		if !strings.Contains(prompt, want) {
			t.Fatalf("prompt has no %q:\n%s", want, prompt)
		}
	}
	if strings.Contains(prompt, "log 20\n") {
		t.Fatalf("the log tail has more than 40 lines:\n%s", prompt)
	}
	var detail string
	if err := f.st.DB().QueryRow(`SELECT detail_json FROM run_events WHERE run_id='step-fail' AND kind='failure_routed'`).Scan(&detail); err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(detail, queueID) || !strings.Contains(detail, f.ownerID) {
		t.Fatalf("failure_routed event: %s, want queue %s and agent %s", detail, queueID, f.ownerID)
	}
	if queue, inbox := escalationCounts(t, f); queue != 1 || inbox != 0 {
		t.Fatalf("escalations=%d run_failed=%d want 1/0", queue, inbox)
	}
}

// TestRouteFailureLoop: the message about a failed loop names its first failed
// item and the step that failed in it, with the log of that item.
func TestRouteFailureLoop(t *testing.T) {
	f := newEscalationFixture(t)
	now := time.Now().UTC().Format(time.RFC3339Nano)
	if _, err := f.st.DB().Exec(`INSERT INTO runs (id,workspace_id,job_id,kind,status,end_reason,trace_id,started_at,updated_at,runtime,steps_json)
		VALUES ('loop-fail',?,?,'job','failed','step','t',?,?,'steps',?)`, f.wsID, f.jobID, now, now,
		`{"steps":[{"id":"each","name":"Handle each problem","for_each":"steps.new.items","steps":[{"id":"cause","name":"Find the cause","run":"exit 1"}]}]}`); err != nil {
		t.Fatal(err)
	}
	for _, row := range []struct{ id, typ, status, end, text, item string }{
		{"each", "each", "failed", "items", "1 of 2 items failed", `{"total":2}`},
		{"each@1", "each", "ok", "exit", "", `{"label":"Acme"}`},
		{"cause@1", "command", "ok", "exit", "", ""},
		{"each@2", "each", "failed", "exit", "The step failed", `{"label":"Blue"}`},
		{"cause@2", "command", "failed", "exit", "The step failed", ""},
	} {
		if _, err := f.st.DB().Exec(`INSERT INTO run_steps (run_id, step_id, try, idx, type, status, end_reason, started_at, ended_at, error, item_json)
			VALUES ('loop-fail', ?, 1, 0, ?, ?, ?, ?, ?, ?, ?)`, row.id, row.typ, row.status, row.end, now, now, row.text, store.NullStr(row.item)); err != nil {
			t.Fatal(err)
		}
	}
	if err := os.MkdirAll(home.RunLogDir("loop-fail"), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(home.RunStepLogPath("loop-fail", "cause@2", 1), []byte("no disk\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	sendStepFailure(t, f, "loop-fail", 1)
	var prompt string
	if err := f.st.DB().QueryRow(`SELECT prompt FROM event_queue WHERE event_id=?`, "escalation:"+f.jobID+":loop-fail").Scan(&prompt); err != nil {
		t.Fatal(err)
	}
	for _, want := range []string{
		"Failed loop: Handle each problem (each), 1 of 2 items failed\nFirst failed item: 2, Blue\nFailed step: Find the cause (cause@2), try 1 of 1\n",
		"End reason: exit\n", "Error: The step failed\n", "no disk", "To start again at this loop, with the failed items only: trebi runs retry loop-fail --from each",
	} {
		if !strings.Contains(prompt, want) {
			t.Fatalf("prompt has no %q:\n%s", want, prompt)
		}
	}
}

// TestRouteFailureStepsOnce: two run.failed frames of one step run wake the
// owner one time.
func TestRouteFailureStepsOnce(t *testing.T) {
	f := newEscalationFixture(t)
	insertStepFailure(t, f, "step-fail", stepPlan("", ""))
	sendStepFailure(t, f, "step-fail", 2)
	if queue, inbox := escalationCounts(t, f); queue != 1 || inbox != 0 {
		t.Fatalf("escalations=%d run_failed=%d want 1/0", queue, inbox)
	}
	var events int
	if err := f.st.DB().QueryRow(`SELECT COUNT(*) FROM run_events WHERE run_id='step-fail' AND kind='failure_routed'`).Scan(&events); err != nil {
		t.Fatal(err)
	}
	if events != 1 {
		t.Fatalf("failure_routed events: %d, want 1", events)
	}
}

// stepPlan is the plan of a failed step run. Step two, "Build", has three
// tries. onFail and stepOnFail are the on_fail of the job and of step two;
// "" sets none.
func stepPlan(onFail, stepOnFail string) string {
	step := `{"id":"two","name":"Build","run":"exit 1","retry":{"attempts":3,"delay":"1ms"}`
	if stepOnFail != "" {
		step += `,"on_fail":"` + stepOnFail + `"`
	}
	plan := `{"steps":[{"id":"one","run":"echo one"},` + step + `},{"id":"three","run":"echo three"}]}`
	if onFail != "" {
		plan = `{"on_fail":"` + onFail + `",` + plan[1:]
	}
	return plan
}

// insertStepFailure adds a failed step run with the plan, and the rows of a
// step that ended well and of the three tries of a step that failed. An
// empty plan is a run that failed before a step ran. It sends the
// run.failed frame of the run.
func insertStepFailure(t *testing.T, f *escalationFixture, id, plan string) {
	t.Helper()
	now := time.Now().UTC().Format(time.RFC3339Nano)
	db := f.st.DB()
	if _, err := db.Exec(`INSERT INTO runs
		(id,workspace_id,job_id,kind,status,end_reason,trace_id,started_at,updated_at,runtime,steps_json)
		VALUES (?,?,?,'job','failed','step',?,?,?,'steps',?)`,
		id, f.wsID, f.jobID, ulid.Make().String(), now, now, store.NullStr(plan)); err != nil {
		t.Fatal(err)
	}
	if plan != "" {
		if _, err := db.Exec(`INSERT INTO run_steps (run_id, step_id, try, idx, type, status, end_reason, exit_code, started_at, ended_at, duration_ms)
			VALUES (?, 'one', 1, 0, 'command', 'ok', 'exit', 0, ?, ?, 2)`, id, now, now); err != nil {
			t.Fatal(err)
		}
		for try := 1; try <= 3; try++ {
			if _, err := db.Exec(`INSERT INTO run_steps (run_id, step_id, try, idx, type, status, end_reason, exit_code, started_at, ended_at,
				duration_ms, error, retry_at) VALUES (?, 'two', ?, 1, 'command', 'failed', 'exit', 1, ?, ?, 5, 'The step failed', ?)`,
				id, try, now, now, store.NullStr(map[int]string{1: now, 2: now}[try])); err != nil {
				t.Fatal(err)
			}
		}
	}
	sendStepFailure(t, f, id, 1)
}

// sendStepFailure sends the run.failed frame of a step run of the fixture.
func sendStepFailure(t *testing.T, f *escalationFixture, id string, seq int64) {
	t.Helper()
	raw, err := json.Marshal(map[string]string{
		"workspace": f.wsID, "job_id": f.jobID, "job_name": "keeper/build", "kind": "job",
		"owner_id": f.ownerID, "end_reason": "step", "status": "failed", "runtime": "steps", "role": "",
	})
	if err != nil {
		t.Fatal(err)
	}
	f.cp.Alerts.HandleEvent(context.Background(), store.StreamEvent{Seq: seq, Topic: "run.failed", ID: id, Attrs: raw})
}

// escalationCounts gives the number of escalation rows of the queue and of
// run_failed items of the inbox.
func escalationCounts(t *testing.T, f *escalationFixture) (queue, inbox int) {
	t.Helper()
	if err := f.st.DB().QueryRow(`SELECT COUNT(*) FROM event_queue WHERE connector='escalation'`).Scan(&queue); err != nil {
		t.Fatal(err)
	}
	if err := f.st.DB().QueryRow(`SELECT COUNT(*) FROM inbox_items WHERE alert_kind='run_failed'`).Scan(&inbox); err != nil {
		t.Fatal(err)
	}
	return queue, inbox
}
