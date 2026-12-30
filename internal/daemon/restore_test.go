package daemon_test

import (
	"bytes"
	"context"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/trebi-ai/trebi/internal/backup/backuptest"
	"github.com/trebi-ai/trebi/internal/cloudlink"
	"github.com/trebi-ai/trebi/internal/daemon"
	"github.com/trebi-ai/trebi/internal/moves"
	"github.com/trebi-ai/trebi/internal/waittest"
)

const quick = 50 * time.Millisecond

// TestRestoreSendsNothing: what waited on the day of the backup starts no run
// and sends nothing after a restore, while each worker works.
func TestRestoreSendsNothing(t *testing.T) {
	ctx := context.Background()
	e := newPauseEnv(t, quickly())
	e.makeDue(t)
	e.waiting(t, "old")
	var archive bytes.Buffer
	if _, err := moves.PackBackup(ctx, e.st, &archive, moves.PackOptions{WorkspaceID: e.ws.ID, SnapshotID: "s1"}); err != nil {
		t.Fatal(err)
	}
	back, err := moves.BeginRestore(ctx, e.st, e.cp.Workspaces, moves.RestoreOptions{WorkspaceID: e.ws.ID, OpID: "op", Snapshot: "s1", Schedules: e.cp.Schedule})
	if err != nil {
		t.Fatal(err)
	}
	if err := back.Stage(ctx, &archive); err != nil {
		t.Fatal(err)
	}
	if _, err := back.Apply(ctx); err != nil {
		t.Fatal(err)
	}
	if n := e.count(t, stillWaits, "old"); n != 0 {
		t.Fatalf("%d rows still wait after the restore", n)
	}
	const old = `SELECT COUNT(*) FROM event_queue q, outbox o, follow_ups f, requests r WHERE q.id = 'q_old' AND q.status = 'done' AND q.result = 'skipped'
		AND o.id = 'o_old' AND o.status = 'canceled' AND f.id = 'f_old' AND f.state = 'skipped' AND r.id = 'rq_old' AND r.status = 'expired' AND r.delivery_state = 'delivered'`

	e.waiting(t, "new")
	e.cp.Start(ctx)
	defer e.cp.Stop()
	waittest.Until(t, "a pass of each worker", func() bool { return e.count(t, stillWaits, "new") == 0 })
	if e.count(t, old) != 1 {
		t.Error("a worker changed what waited on that day")
	}
	if n := e.count(t, `SELECT COUNT(*) FROM runs`); n != 0 {
		t.Errorf("%d runs started", n)
	}
}

// TestTakenAtStart: at the start, a workspace that another machine took stops
// before its due job runs. With no answer of the cloud, the job runs.
func TestTakenAtStart(t *testing.T) {
	for name, down := range map[string]bool{"taken": false, "offline": true} {
		t.Run(name, func(t *testing.T) {
			ctx := context.Background()
			e := newPauseEnv(t, quickly())
			cloud := backuptest.New(t)
			// In the file too: the daemon reads it again, and its default is the real cloud.
			writeFileAt(t, filepath.Join(os.Getenv("TREBI_HOME"), "config.yaml"), "cloud:\n  api_url: "+cloud.URL+"\n")
			e.cp.Cloud.Configure(cloudlink.Settings{APIURLs: []string{cloud.URL}})
			if _, err := e.cp.Cloud.Link(ctx, "ABCD-EFGH", "Mini"); err != nil {
				t.Fatal(err)
			}
			cloud.Place("address@"+e.ws.ID, "dev_1")
			req, err := http.NewRequestWithContext(ctx, http.MethodPost, cloud.URL+"/v1/workspaces/"+e.ws.ID+"/take", strings.NewReader(`{"hooks":[]}`))
			if err != nil {
				t.Fatal(err)
			}
			req.Header.Set("X-Trebi-Device", "dev_2")
			resp, err := http.DefaultClient.Do(req)
			if err != nil || resp.StatusCode != http.StatusOK {
				t.Fatalf("take: %v, err %v", resp, err)
			}
			_ = resp.Body.Close() // read only
			cloud.SetDown(down)
			e.makeDue(t)
			e.cp.Start(ctx)
			defer e.cp.Stop()
			if down {
				waittest.Until(t, "the due job", func() bool { return e.count(t, `SELECT COUNT(*) FROM runs`) > 0 })
				return
			}
			if n := e.count(t, `SELECT COUNT(*) FROM workspaces WHERE archived_at IS NOT NULL`); n != 1 {
				t.Error("the workspace is not archived at the end of the start")
			}
			if n := e.count(t, `SELECT COUNT(*) FROM inbox_items WHERE title = 'pause-ws now runs on Studio. This machine keeps a read-only copy.'`); n != 1 {
				t.Error("the Inbox does not tell it")
			}
			if n := e.count(t, `SELECT COUNT(*) FROM runs`); n != 0 {
				t.Errorf("%d runs started", n)
			}
		})
	}
}

// quickly makes each worker look often.
func quickly() daemon.Options {
	return daemon.Options{ScheduleInterval: quick, FollowUpInterval: quick, QueueInterval: quick, OutboxInterval: quick, RequestsInterval: quick, ReminderInterval: quick, AppFeedInterval: quick}
}

func (e pauseEnv) exec(t *testing.T, qs ...string) {
	t.Helper()
	for _, q := range qs {
		if _, err := e.st.DB().Exec(strings.ReplaceAll(q, "$ws", e.ws.ID)); err != nil {
			t.Fatalf("%s: %v", q, err)
		}
	}
}

// waiting is one row for each worker that can start work: the old ones wait on
// the day of the backup, and the new ones show that the worker looked.
func (e pauseEnv) waiting(t *testing.T, id string) {
	t.Helper()
	e.exec(t,
		`INSERT INTO event_queue (id, connector, workspace_id, job_id, status, next_attempt_at, created_at, updated_at) VALUES ('q_`+id+`', 'c', '$ws', 'jb_none', 'pending', '2026-12-01T10:00:00Z', '2026-12-01T10:00:00Z', '2026-12-01T10:00:00Z')`,
		`INSERT INTO outbox (id, kind, purpose, workspace_id, status, next_attempt_at, created_at) VALUES ('o_`+id+`', 'channel', 'send', '$ws', 'pending', '2026-12-01T10:00:00Z', '2026-12-01T10:00:00Z')`,
		`INSERT INTO follow_ups (id, workspace_id, agent_id, text, due_at, timezone, source_kind, created_at, updated_at) VALUES ('f_`+id+`', '$ws', 'ag_none', 'x', '2026-12-01T10:00:00Z', 'UTC', 'cli', '2026-12-01T10:00:00Z', '2026-12-01T10:00:00Z')`,
		`INSERT INTO requests (id, run_id, workspace_id, job_id, kind, title, status, delivery_state, expires_at, created_at, updated_at) VALUES ('rq_`+id+`', 'r_none', '$ws', 'jb_none', 'form', 'T', 'pending', 'none', '2026-12-01T10:00:00Z', '2026-12-01T10:00:00Z', '2026-12-01T10:00:00Z')`)
}

const stillWaits = `SELECT (SELECT COUNT(*) FROM event_queue WHERE id = 'q_' || ?1 AND status = 'pending') + (SELECT COUNT(*) FROM outbox WHERE id = 'o_' || ?1 AND status = 'pending')
	+ (SELECT COUNT(*) FROM follow_ups WHERE id = 'f_' || ?1 AND state = 'waiting') + (SELECT COUNT(*) FROM requests WHERE id = 'rq_' || ?1 AND status = 'pending')`
