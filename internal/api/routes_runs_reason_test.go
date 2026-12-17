package api_test

import (
	"fmt"
	"net/http"
	"testing"
	"time"
)

func TestRunsListReasonFilter(t *testing.T) {
	base, wsID, _, st := followUpSetup(t)
	now := time.Now().UTC().Format(time.RFC3339Nano)
	jobID := indexedJobID(t, st, wsID, "ceo/plain")
	for i, reason := range []string{"follow_up", "manual", "schedule"} {
		id := fmt.Sprintf("01ABCDEFGHIJKLMNOPQRSTUVW%d", i)
		if _, err := st.DB().Exec(`INSERT INTO runs (id,workspace_id,job_id,kind,status,reason,trace_id,started_at,updated_at)
			VALUES (?,?,?,'job','complete',?,'trace',?,?)`, id, wsID, jobID, reason, now, now); err != nil {
			t.Fatal(err)
		}
	}
	code, body, _ := doJSON(t, "GET", base+"/v1/runs?workspace="+wsID+"&reason=follow_up", nil)
	if code != http.StatusOK {
		t.Fatalf("list: %d %v", code, body)
	}
	rows := body["runs"].([]any)
	if len(rows) != 1 || rows[0].(map[string]any)["reason"] != "follow_up" {
		t.Fatalf("reason filter: %v", rows)
	}
	code, body, _ = doJSON(t, "GET", base+"/v1/runs?workspace="+wsID+"&reason=follow-up,manual", nil)
	if code != http.StatusOK {
		t.Fatalf("list alias: %d %v", code, body)
	}
	if rows := body["runs"].([]any); len(rows) != 2 {
		t.Fatalf("comma list: %v", rows)
	}
}
