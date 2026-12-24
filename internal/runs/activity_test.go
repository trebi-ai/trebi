package runs_test

import (
	"context"
	"testing"
	"time"

	"github.com/trebi-ai/trebi/internal/runs"
	"github.com/trebi-ai/trebi/internal/store"
)

var actFrom = time.Date(2026, 3, 10, 0, 0, 0, 0, time.UTC)

// turnSeed is one turn of a seeded run.
type turnSeed struct {
	at            time.Time
	input, output int64
}

// runSeed describes one stored run. The zero status is complete.
type runSeed struct {
	job, status, outcome string
	end                  runs.EndReason
	at                   time.Time
	turns                []turnSeed
}

func TestStateOf(t *testing.T) {
	t.Parallel()
	cases := []struct {
		status  runs.Status
		outcome string
		end     runs.EndReason
		session runs.SessionState
		want    runs.ActivityState
	}{
		{runs.StatusRunning, "", "", runs.SessionRunning, runs.StateRunning},
		{runs.StatusRunning, "", "", runs.SessionIdle, runs.StateRunning},
		{runs.StatusRunning, "", "", runs.SessionWaiting, runs.StateWaiting},
		{runs.StatusComplete, "", runs.EndSentinel, "", runs.StateDone},
		{runs.StatusFailed, "", "", "", runs.StateFailed},
		{runs.StatusExited, "", "", "", runs.StateFailed},
		{runs.StatusTimedOut, "", "", "", runs.StateFailed},
		{runs.StatusSkipped, "", "", "", runs.StateSkipped},
		{runs.StatusParked, "", runs.EndRequest, "", runs.StateWaiting},
		{runs.StatusParked, "", runs.EndRestart, "", runs.StateSkipped},
		{runs.StatusFailed, "complete", "", "", runs.StateDone},
		{runs.StatusComplete, "failed", "", "", runs.StateFailed},
	}
	for _, c := range cases {
		if got := runs.StateOf(c.status, c.outcome, c.end, c.session); got != c.want {
			t.Errorf("StateOf(%s,%q,%s,%s) = %s, want %s", c.status, c.outcome, c.end, c.session, got, c.want)
		}
	}
}

// A run counts in the bin of its start, not the bin of its end.
func TestActivityBinsByStart(t *testing.T) {
	t.Parallel()
	svc, st := newActivityEnv(t)
	seedRun(t, svc, st, "ws", runSeed{job: "jb_a1", at: actFrom.Add(30 * time.Minute)})
	seedRun(t, svc, st, "ws", runSeed{job: "jb_a1", at: actFrom.Add(59*time.Minute + 59*time.Second)})
	seedRun(t, svc, st, "ws", runSeed{job: "jb_a1", at: actFrom.Add(time.Hour), status: "failed"})
	seedRun(t, svc, st, "ws", runSeed{job: "jb_a1", at: actFrom.Add(2 * time.Hour), status: "failed", outcome: "complete"})
	seedRun(t, svc, st, "ws", runSeed{job: "jb_a1", at: actFrom.Add(-time.Second)})
	seedRun(t, svc, st, "ws", runSeed{job: "jb_a1", at: actFrom.Add(24 * time.Hour)})
	a, err := svc.Activity(context.Background(), actOpts(runs.ActivityByAgent))
	if err != nil {
		t.Fatal(err)
	}
	if len(a.Rows) != 1 {
		t.Fatalf("rows %+v", a.Rows)
	}
	row := findRow(t, a, "agt_a")
	if b := binAt(row, 0); b.Done != 2 {
		t.Errorf("bin 0 %+v, want 2 done", b)
	}
	if b := binAt(row, 1); b.Failed != 1 || b.Done != 0 {
		t.Errorf("bin 1 %+v, want 1 failed", b)
	}
	if b := binAt(row, 2); b.Done != 1 || b.Failed != 0 {
		t.Errorf("bin 2 %+v, want the human outcome to win", b)
	}
	if len(row.Bins) != 3 {
		t.Errorf("bins outside the window leaked: %+v", row.Bins)
	}
}

// Tokens count in the bin where the turn started.
func TestActivityTokensByTurnStart(t *testing.T) {
	t.Parallel()
	svc, st := newActivityEnv(t)
	seedRun(t, svc, st, "ws", runSeed{job: "jb_a1", at: actFrom.Add(10 * time.Minute), turns: []turnSeed{
		{at: actFrom.Add(10 * time.Minute), input: 1000, output: 500},
		{at: actFrom.Add(3*time.Hour + time.Minute), input: 2000, output: 0},
	}})
	a, err := svc.Activity(context.Background(), actOpts(runs.ActivityByAgent))
	if err != nil {
		t.Fatal(err)
	}
	row := findRow(t, a, "agt_a")
	if b := binAt(row, 0); b.Tokens != 1500 || b.CostUSD <= 0 || b.Done != 1 {
		t.Errorf("bin 0 %+v", b)
	}
	b3 := binAt(row, 3)
	if b3.Tokens != 2000 || b3.Done != 0 {
		t.Errorf("bin 3 %+v, want tokens and no run", b3)
	}
}

func TestActivityOwnerRows(t *testing.T) {
	t.Parallel()
	svc, st := newActivityEnv(t)
	seedRun(t, svc, st, "ws", runSeed{job: "jb_a1", at: actFrom.Add(time.Minute)})
	seedRun(t, svc, st, "ws", runSeed{job: "jb_a2", at: actFrom.Add(2 * time.Minute)})
	seedRun(t, svc, st, "ws", runSeed{job: "agt_a", at: actFrom.Add(3 * time.Minute)})
	seedRun(t, svc, st, "ws", runSeed{job: "jb_b1", at: actFrom.Add(4 * time.Minute)})
	seedRun(t, svc, st, "ws", runSeed{job: "jb_orphan", at: actFrom.Add(5 * time.Minute)})
	ctx := context.Background()
	a, err := svc.Activity(ctx, actOpts(runs.ActivityByAgent))
	if err != nil {
		t.Fatal(err)
	}
	if got := binAt(findRow(t, a, "agt_a"), 0); got.Done != 3 {
		t.Errorf("agent a %+v, want its own run and both job runs", got)
	}
	if got := binAt(findRow(t, a, "agt_b"), 0); got.Done != 1 {
		t.Errorf("agent b %+v", got)
	}
	orphan := findRow(t, a, "jb_orphan")
	if orphan.Kind != "job" {
		t.Errorf("an unowned job keeps its own row, kind job: %+v", orphan)
	}
	o := actOpts(runs.ActivityByAgent)
	o.Owner = "a"
	a, err = svc.Activity(ctx, o)
	if err != nil {
		t.Fatal(err)
	}
	if len(a.Rows) != 1 || a.Rows[0].Key != "agt_a" {
		t.Errorf("owner filter by name: %+v", a.Rows)
	}
	o.Workspace = "other"
	if a, err = svc.Activity(ctx, o); err != nil || len(a.Rows) != 0 {
		t.Errorf("workspace filter: %+v %v", a, err)
	}
}

// One call with two times gives the same sums as two calls.
func TestOwnerSpendManyTimes(t *testing.T) {
	t.Parallel()
	svc, st := newActivityEnv(t)
	seedRun(t, svc, st, "ws", runSeed{job: "jb_a1", at: actFrom, turns: []turnSeed{
		{at: actFrom, input: 100}, {at: actFrom.Add(48 * time.Hour), input: 7}, {at: actFrom.Add(96 * time.Hour), input: 3},
	}})
	got, err := svc.OwnerSpend(context.Background(), "ws", []string{"agt_a"}, actFrom.Add(72*time.Hour), actFrom.Add(24*time.Hour), actFrom.Add(-time.Hour))
	if err != nil {
		t.Fatal(err)
	}
	for i, want := range []int64{3, 10, 110} {
		if sp := got[i]["agt_a"]; sp.Tokens.Input != want || sp.Turns == 0 {
			t.Errorf("time %d: input %d, want %d", i, sp.Tokens.Input, want)
		}
	}
}

// seedRun stores one run with its turns and returns the run id.
func seedRun(t *testing.T, svc *runs.Service, st *store.Store, ws string, s runSeed) string {
	t.Helper()
	ctx := context.Background()
	run, err := svc.Create(ctx, runs.CreateOpts{WorkspaceID: ws, JobID: s.job, JobName: s.job, Harness: "claude"})
	if err != nil {
		t.Fatal(err)
	}
	status := cmpOr(s.status, "complete")
	ts := s.at.UTC().Format(time.RFC3339)
	exec := func(q string, args ...any) {
		t.Helper()
		if _, err := st.DB().Exec(q, append(args, run.ID)...); err != nil {
			t.Fatal(err)
		}
	}
	exec(`UPDATE runs SET status=?, outcome=NULLIF(?,''), end_reason=?, started_at=?, ended_at=? WHERE id=?`,
		status, s.outcome, string(s.end), ts, ts)
	exec(`DELETE FROM run_turns WHERE run_id=?`)
	var in, out int64
	for _, u := range s.turns {
		in, out = in+u.input, out+u.output
	}
	exec(`UPDATE runs SET tokens_input=?, tokens_output=?, tokens_model='default' WHERE id=?`, in, out)
	for i, u := range s.turns {
		if _, err := st.DB().Exec(`INSERT INTO run_turns (run_id, n, reason, status, started_at, tokens_input, tokens_output, tokens_model)
			VALUES (?,?,?,?,?,?,?,?)`, run.ID, i+1, "manual", status, u.at.UTC().Format(time.RFC3339), u.input, u.output, "default"); err != nil {
			t.Fatal(err)
		}
	}
	return run.ID
}

func cmpOr(a, b string) string {
	if a != "" {
		return a
	}
	return b
}

func newActivityEnv(t *testing.T) (*runs.Service, *store.Store) {
	t.Helper()
	svc, st, _ := openTurnSvc(t)
	seedIndex(t, st, "agt_a", "ws", "a", "agent", "")
	seedIndex(t, st, "agt_b", "ws", "b", "agent", "")
	seedIndex(t, st, "jb_a1", "ws", "a/one", "job", "agt_a")
	seedIndex(t, st, "jb_a2", "ws", "a/two", "job", "agt_a")
	seedIndex(t, st, "jb_b1", "ws", "b/one", "job", "agt_b")
	return svc, st
}

func actOpts(group runs.ActivityGroup) runs.ActivityOpts {
	return runs.ActivityOpts{From: actFrom, To: actFrom.Add(24 * time.Hour), Bin: time.Hour, Group: group}
}

func findRow(t *testing.T, a *runs.Activity, key string) runs.ActivityRow {
	t.Helper()
	for _, r := range a.Rows {
		if r.Key == key {
			return r
		}
	}
	t.Fatalf("no row %q in %+v", key, a.Rows)
	return runs.ActivityRow{}
}

func binAt(r runs.ActivityRow, i int) runs.ActivityBin {
	for _, b := range r.Bins {
		if b.I == i {
			return b
		}
	}
	return runs.ActivityBin{I: -1}
}
