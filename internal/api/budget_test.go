package api_test

import (
	"net/http"
	"os"
	"path/filepath"
	"testing"
	"time"
)

// seedSpentAgent adds an agent with a $100 budget and one turn of 40M
// default-priced input tokens and 5M cache reads ($121.50) this month.
func seedSpentAgent(t *testing.T) (base, wsID string) {
	t.Helper()
	_, base, dir := startAPI(t)
	wsDir := t.TempDir()
	agentDir := filepath.Join(wsDir, "agents", "keeper")
	jobDir := filepath.Join(agentDir, "build")
	if err := os.MkdirAll(jobDir, 0o755); err != nil {
		t.Fatal(err)
	}
	files := map[string]string{
		filepath.Join(agentDir, "AGENT.md"): "---\ndescription: Test agent.\nharness: fake\nbudget:\n  monthly_usd: 100\n  on_exceed: pause\n---\n\nKeep the repository healthy.\n",
		filepath.Join(jobDir, "JOB.md"):     "---\nharness: fake\n---\n\nBuild.\n",
	}
	for path, content := range files {
		if err := os.WriteFile(path, []byte(content), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	wsID = addWorkspace(t, base, wsDir, "budget-ws")
	st := mustOpenStore(t, filepath.Join(dir, "trebi.db"))
	now := time.Now().UTC().Format(time.RFC3339Nano)
	if _, err := st.DB().Exec(`INSERT INTO runs
		(id,workspace_id,job_id,kind,status,trace_id,tokens_input,tokens_cache_read,tokens_model,started_at,updated_at)
		VALUES ('spent',?,?,'job','complete','trace',40000000,5000000,'default',?,?)`,
		wsID, indexedJobID(t, st, wsID, "keeper/build"), now, now); err != nil {
		t.Fatal(err)
	}
	if _, err := st.DB().Exec(`INSERT INTO run_turns (run_id,n,reason,status,started_at,tokens_input,tokens_cache_read,tokens_model)
		VALUES ('spent',1,'manual','complete',?,40000000,5000000,'default')`, now); err != nil {
		t.Fatal(err)
	}
	return base, wsID
}

func TestHumanManualRunAllowedOverBudgetWithWarning(t *testing.T) {
	base, wsID := seedSpentAgent(t)
	code, body, _ := doJSON(t, "POST", base+"/v1/runs", map[string]any{
		"workspace": wsID, "job": "keeper/build", "kind": "job",
		"reason": "manual", "harness": "fake",
	})
	if code != http.StatusCreated {
		t.Fatalf("human run: %d %v", code, body)
	}
	if body["warning"] == "" {
		t.Fatalf("expected over-budget warning: %v", body)
	}
	if _, ok := body["run"].(map[string]any); !ok {
		t.Fatalf("run missing from envelope: %v", body)
	}
}
