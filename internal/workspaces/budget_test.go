package workspaces_test

import (
	"context"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/trebi-ai/trebi/internal/storetest"
	"github.com/trebi-ai/trebi/internal/workspaces"
)

type recordedBudgetAlert struct {
	ws, agent string
	spent     float64
	limit     float64
}

func (r *recordedBudgetAlert) BudgetExceeded(_ context.Context, ws, agent string, spent, monthlyUSD float64) {
	r.ws, r.agent, r.spent, r.limit = ws, agent, spent, monthlyUSD
}

func TestBudgetGateWithoutBudgetDoesNotQueryOrAlert(t *testing.T) {
	ctx := context.Background()
	dir := t.TempDir()
	st, err := storetest.OpenPath(filepath.Join(dir, "db"))
	if err != nil {
		t.Fatal(err)
	}
	defer st.Close()
	svc := workspaces.New(st).WithRoot(dir)
	alerter := &recordedBudgetAlert{}
	svc.SetBudgetAlerter(alerter)
	ok, reason, err := svc.Allow(ctx, "missing", "research", "agent")
	if err != nil || !ok || reason != "" || alerter.agent != "" {
		t.Fatalf("ok=%t reason=%q err=%v alert=%+v", ok, reason, err, alerter)
	}
}

func TestBudgetGateExceedsAndAlerts(t *testing.T) {
	ctx := context.Background()
	dir := t.TempDir()
	st, err := storetest.OpenPath(filepath.Join(dir, "db"))
	if err != nil {
		t.Fatal(err)
	}
	defer st.Close()
	root := t.TempDir()
	agentDir := filepath.Join(root, "agents", "research")
	if err := os.MkdirAll(agentDir, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(agentDir, "AGENT.md"), []byte("---\ndescription: Test agent.\nbudget:\n  monthly_usd: 100\n  on_exceed: pause\n---\n\nRun.\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	if _, err := st.DB().Exec(`INSERT INTO workspaces (id,name,path,git_enabled,created_at,updated_at) VALUES ('ws','ws',?,0,?,?)`, root, time.Now().UTC(), time.Now().UTC()); err != nil {
		t.Fatal(err)
	}
	if _, err := st.DB().Exec(`INSERT INTO job_index (id,workspace_id,name,path,kind,active,harness,hash,updated_at) VALUES ('agt_00000000a1','ws','research',?,'agent',1,'fake','hash',?)`, filepath.Join(agentDir, "AGENT.md"), time.Now().UTC()); err != nil {
		t.Fatal(err)
	}
	// The run belongs to a job that the agent owns.
	if _, err := st.DB().Exec(`INSERT INTO job_index (id,workspace_id,name,path,kind,active,harness,hash,owner_id,updated_at) VALUES ('jb_00000000b1','ws','research/build',?,'job',1,'fake','hash','agt_00000000a1',?)`, filepath.Join(agentDir, "build", "JOB.md"), time.Now().UTC()); err != nil {
		t.Fatal(err)
	}
	if _, err := st.DB().Exec(`INSERT INTO runs (id,workspace_id,job_id,kind,status,trace_id,tokens_input,tokens_model,started_at,updated_at)
		VALUES ('run','ws','jb_00000000b1','job','complete','trace',40000000,'default',?,?)`, time.Now().UTC().Format(time.RFC3339Nano), time.Now().UTC().Format(time.RFC3339Nano)); err != nil {
		t.Fatal(err)
	}
	if _, err := st.DB().Exec(`INSERT INTO run_turns (run_id,n,reason,status,started_at,tokens_input,tokens_model)
		VALUES ('run',1,'manual','complete',?,40000000,'default')`, time.Now().UTC().Format(time.RFC3339Nano)); err != nil {
		t.Fatal(err)
	}
	svc := workspaces.New(st).WithRoot(dir)
	alerter := &recordedBudgetAlert{}
	svc.SetBudgetAlerter(alerter)
	ok, reason, err := svc.Allow(ctx, "ws", "research", "agent")
	if err != nil || ok || reason == "" {
		t.Fatalf("ok=%t reason=%q err=%v", ok, reason, err)
	}
	if alerter.agent != "research" || alerter.limit != 100 || alerter.spent != 120 {
		t.Fatalf("alert = %+v", alerter)
	}
}

// TestReportBlockSkipsNoWork: the report block counts the runs of the owner
// that did work. A run that a when: gate or a check step skipped is no run.
func TestReportBlockSkipsNoWork(t *testing.T) {
	ctx := context.Background()
	dir := t.TempDir()
	st, err := storetest.OpenPath(filepath.Join(dir, "db"))
	if err != nil {
		t.Fatal(err)
	}
	defer st.Close()
	svc := workspaces.New(st).WithRoot(dir)
	now := time.Now().UTC().Format(time.RFC3339)
	for _, q := range []string{
		`INSERT INTO job_index (id,workspace_id,name,path,kind,active,harness,hash,updated_at) VALUES ('agt_a','ws','research','p','agent',1,'fake','h',?)`,
		`INSERT INTO job_index (id,workspace_id,name,path,kind,active,harness,hash,owner_id,updated_at) VALUES ('jb_x','ws','research/x','p','job',1,'fake','h','agt_a',?)`,
	} {
		if _, err := st.DB().Exec(q, now); err != nil {
			t.Fatal(err)
		}
	}
	// One run that ended well, one failure, and three skipped rows: a gate, a report gate and a check step.
	for _, r := range []struct{ id, job, status, end string }{
		{"r_ok", "jb_x", "complete", "result"},
		{"r_skip", "jb_x", "skipped", "when"},
		{"r_report", "agt_a", "skipped", "when"},
		{"r_check", "jb_x", "skipped", "check"},
		{"r_fail", "jb_x", "failed", "failed"},
	} {
		if _, err := st.DB().Exec(`INSERT INTO runs (id,workspace_id,job_id,kind,status,end_reason,started_at,trace_id,updated_at)
			VALUES (?, 'ws', ?, 'job', ?, ?, ?, 'tr', ?)`, r.id, r.job, r.status, r.end, now, now); err != nil {
			t.Fatal(err)
		}
	}
	block, err := svc.ReportBlock(ctx, "ws", "research", time.Now().UTC().Add(-7*24*time.Hour))
	if err != nil {
		t.Fatal(err)
	}
	for _, want := range []string{"\nRuns: 2\n", "\nFailures: 1\n"} {
		if !strings.Contains(block, want) {
			t.Fatalf("report block has no %q:\n%s", want, block)
		}
	}
}
