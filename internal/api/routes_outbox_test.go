package api_test

import (
	"net/http"
	"path/filepath"
	"slices"
	"testing"
	"time"

	"github.com/trebi-ai/trebi/internal/api"
	"github.com/trebi-ai/trebi/internal/home"
	"github.com/trebi-ai/trebi/internal/storetest"
)

// TestOutboxRoutes covers list, get, retry, cancel, and the agent scope of
// /v1/outbox (plan 2026-09-28 B.4).
func TestOutboxRoutes(t *testing.T) {
	dir := t.TempDir()
	home.SetBase(dir)
	t.Setenv("TREBI_HOME", dir)
	t.Setenv("TREBI_FAKE_HARNESS", "1")
	t.Cleanup(func() { home.SetBase("") })

	st, err := storetest.OpenPath(filepath.Join(dir, "trebi.db"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = st.Close() })
	s := api.New(st, api.Options{})
	addr, err := s.ListenAndServe("127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	stopOnCleanup(t, s)
	base := "http://" + addr
	wsDir := t.TempDir()
	writeAgentFixture(t, wsDir)
	wsID := addWorkspace(t, base, wsDir, "outbox-routes")

	now := time.Now().UTC().Format(time.RFC3339Nano)
	for _, q := range []string{
		`INSERT INTO outbox (id, kind, purpose, workspace_id, instance, room, body, status, attempts, error_message, created_at)
		 VALUES ('01ROWA','channel','reply','` + wsID + `','telegram','chat1','hello','failed',5,'boom','` + now + `')`,
		`INSERT INTO outbox (id, kind, purpose, workspace_id, recipients, subject, body, status, next_attempt_at, run_id, created_at)
		 VALUES ('01ROWB','email','alert','` + wsID + `','ops@example.com','[trebi] x','text','pending','2999-01-01T00:00:00.000Z','01RUN','` + now + `')`,
		`INSERT INTO outbox (id, kind, purpose, workspace_id, recipients, subject, body, status, batch_id, gap_ms, next_attempt_at, created_at)
		 VALUES ('01RO9Z','email','send','` + wsID + `','ana@example.com','Hi','paced','pending','01BATCHBATCHBATCHBATCH',60000,'2026-12-21T11:00:00.000Z','` + now + `')`,
	} {
		if _, err := st.DB().Exec(q); err != nil {
			t.Fatal(err)
		}
	}

	code, body, _ := doJSON(t, "GET", base+"/v1/outbox?kind=channel", nil)
	rows, _ := body["outbox"].([]any)
	if code != 200 || len(rows) != 1 {
		t.Fatalf("list kind=channel %d %v", code, body)
	}
	if row, _ := rows[0].(map[string]any); row["id"] != "01ROWA" || row["error"] != "boom" || row["body"] != "hello" {
		t.Fatalf("row %v", row)
	}
	// The batch filter gives the rows of one batch, and a row alone has no batch_id.
	code, body, _ = doJSON(t, "GET", base+"/v1/outbox?batch=01BATCHBATCHBATCHBATCH", nil)
	rows, _ = body["outbox"].([]any)
	if code != 200 || len(rows) != 1 {
		t.Fatalf("list batch %d %v", code, body)
	}
	if row, _ := rows[0].(map[string]any); row["id"] != "01RO9Z" || row["batch_id"] != "01BATCHBATCHBATCHBATCH" || row["next_attempt_at"] != "2026-12-21T11:00:00Z" {
		t.Fatalf("batch row %v", row)
	}
	if code, body, _ = doJSON(t, "GET", base+"/v1/outbox/01ROWA", nil); code != 200 || body["batch_id"] != nil {
		t.Fatalf("a row alone has a batch: %d %v", code, body)
	}
	for q, want := range map[string]string{"HELLO": "01ROWA", "chat1": "01ROWA", "ops@example": "01ROWB", "%5Btrebi%5D": "01ROWB"} {
		code, body, _ = doJSON(t, "GET", base+"/v1/outbox?q="+q, nil)
		rows, _ := body["outbox"].([]any)
		if code != 200 || len(rows) != 1 || rows[0].(map[string]any)["id"] != want {
			t.Errorf("q=%s: %d %v, want %s", q, code, body, want)
		}
	}
	code, body, _ = doJSON(t, "GET", base+"/v1/outbox?run=01RUN", nil)
	if rows, _ := body["outbox"].([]any); code != 200 || len(rows) != 1 {
		t.Fatalf("list run=01RUN %d %v", code, body)
	}
	if code, body, _ = doJSON(t, "GET", base+"/v1/outbox?limit=1", nil); code != 200 || body["next_cursor"] != "01ROWB" {
		t.Fatalf("page %d %v", code, body)
	}
	if code, body, _ = doJSON(t, "GET", base+"/v1/outbox/01ROWB", nil); code != 200 || body["purpose"] != "alert" {
		t.Fatalf("get %d %v", code, body)
	}
	if code, _, _ = doJSON(t, "GET", base+"/v1/outbox/missing", nil); code != 404 {
		t.Fatalf("get missing = %d, want 404", code)
	}
	if code, _, _ = doJSON(t, "GET", base+"/v1/outbox?cursor=bad", nil); code != 400 {
		t.Fatalf("bad cursor = %d, want 400", code)
	}

	// Cancel a pending row; a second cancel conflicts; retry brings it back.
	if code, body, _ = doJSON(t, "POST", base+"/v1/outbox/01ROWB/cancel", nil); code != 200 || body["status"] != "canceled" {
		t.Fatalf("cancel %d %v", code, body)
	}
	if code, _, _ = doJSON(t, "POST", base+"/v1/outbox/01ROWB/cancel", nil); code != 409 {
		t.Fatalf("second cancel = %d, want 409", code)
	}
	if code, body, _ = doJSON(t, "POST", base+"/v1/outbox/01ROWA/retry", nil); code != 200 || body["status"] != "pending" || body["attempts"] != float64(0) {
		t.Fatalf("retry %d %v", code, body)
	}
	if code, _, _ = doJSON(t, "POST", base+"/v1/outbox/missing/retry", nil); code != 404 {
		t.Fatalf("retry missing = %d, want 404", code)
	}

	// An agent sees no row it does not own and cannot act on one.
	token := "outbox-routes-agent-token-00000000"
	insertAgentCaller(t, st, wsID, "cmo", token, "running")
	code, body = doScoped(t, "GET", base+"/v1/outbox", token, nil)
	if rows, _ := body["outbox"].([]any); code != 200 || len(rows) != 0 {
		t.Fatalf("agent list %d %v", code, body)
	}
	if code, _ = doScoped(t, "POST", base+"/v1/outbox/01ROWA/cancel", token, nil); code != 403 {
		t.Fatalf("agent cancel = %d, want 403", code)
	}
}

// TestOutboxAudienceForRun: the agent scope still holds, and the audience
// hides the rows of a chat that the run may not read.
func TestOutboxAudienceForRun(t *testing.T) {
	a := newAudienceFixture(t)
	now := time.Now().UTC().Format(time.RFC3339Nano)
	execAll(t, a.e.st,
		`UPDATE conversations SET operator_id = '`+indexedJobID(t, a.e.st, a.ws, "asker")+`' WHERE id IN ('cdm', 'clf')`,
		`INSERT INTO outbox (id, kind, purpose, workspace_id, instance, room, body, status, conversation_id, created_at) VALUES
			('o_emma', 'channel', 'reply', '`+a.ws+`', '`+a.inst+`', '22@lid', 'Emma alone', 'pending', 'cdm', '`+now+`'),
			('o_group', 'channel', 'reply', '`+a.ws+`', '`+a.inst+`', 'lf', 'the group', 'pending', 'clf', '`+now+`'),
			('o_fritz', 'channel', 'reply', '`+a.ws+`', '`+a.inst+`', '11@lid', 'Fritz', 'pending', 'cfdm', '`+now+`')`,
	)
	ws := "?workspace=" + a.ws
	if ids := a.listIDs(t, a.larco, "/v1/outbox"+ws); !slices.Equal(ids, []string{"o_group"}) {
		t.Fatalf("Larco outbox %v", ids)
	}
	if code, m := a.get(t, a.larco, "/v1/outbox/o_emma"); code != http.StatusNotFound {
		t.Fatalf("Larco reads Emma's row: %d %v", code, m)
	}
	if code, m := a.get(t, a.larco, "/v1/outbox/o_fritz"); code != http.StatusForbidden {
		t.Fatalf("the agent scope: %d %v", code, m)
	}
	if code, m := a.get(t, a.larco, "/v1/conversations/cdm/outbox"); code != http.StatusNotFound {
		t.Fatalf("Larco reads the outbox of Emma's chat: %d %v", code, m)
	}
	if ids := a.listIDs(t, "", "/v1/outbox"+ws); len(ids) != 3 {
		t.Fatalf("person outbox %v", ids)
	}
}
