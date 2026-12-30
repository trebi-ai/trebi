package moves

import (
	"context"
	"errors"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/trebi-ai/trebi/internal/cloudlink"
	"github.com/trebi-ai/trebi/internal/machines"
	"github.com/trebi-ai/trebi/internal/runs"
	"github.com/trebi-ai/trebi/internal/waittest"
)

// takenCloud is a cloud where Studio took ws_1 on 2026-12-26.
type takenCloud struct {
	err   error
	limit time.Duration // of the last call
	asks  int
	moved cloudlink.WorkspaceMoveRequest
}

func (c *takenCloud) TakenWorkspaces(ctx context.Context) ([]cloudlink.TakenWorkspace, error) {
	c.asks++
	end, _ := ctx.Deadline()
	c.limit = time.Until(end)
	if c.err != nil {
		return nil, c.err
	}
	at := time.Date(2026, 12, 26, 12, 0, 0, 0, time.UTC)
	return []cloudlink.TakenWorkspace{{WorkspaceID: wsID, DeviceID: "dev_2", DeviceName: "Studio", TakenAt: at}, {WorkspaceID: "ws_unknown", DeviceID: "dev_2", TakenAt: at}}, nil
}

func (c *takenCloud) MoveWorkspace(_ context.Context, _ string, req cloudlink.WorkspaceMoveRequest) (*cloudlink.WorkspaceMoveResult, error) {
	c.moved = req
	return &cloudlink.WorkspaceMoveResult{}, nil
}

// machineWork notes what a take-over stops.
type machineWork struct{ calls []string }

type killer struct{ *machineWork }

func (w killer) Kill(_ context.Context, id string) error { return w.note("kill " + id) }

type closer struct{ *machineWork }

func (w closer) Close(_ context.Context, id string) error { return w.note("close " + id) }

func (w *machineWork) Hold(context.Context, string) (func(), error) {
	return func() { _ = w.note("release") }, w.note("hold")
}
func (w *machineWork) Retire(context.Context, string) error { return w.note("retire") }

func (w *machineWork) note(call string) error {
	w.calls = append(w.calls, call)
	return nil
}

type twoMachines struct{ fakeMachines }

func (f twoMachines) List(ctx context.Context) ([]machines.Machine, error) {
	self, err := f.Self(ctx)
	return []machines.Machine{self, f.m}, err
}

func TestCheckTakenArchives(t *testing.T) {
	cloud := &takenCloud{}
	m, s, work := owned(t, cloud, time.Now)
	m.exec(`INSERT INTO runs (id, workspace_id, job_id, status, trace_id, started_at, updated_at) VALUES ('r_live', 'ws_1', 'j', 'running', 'x', 't', 't'), ('r_other', 'ws_2', 'j', 'running', 'x', 't', 't')`,
		`INSERT INTO schedules (workspace_id, job_id, idx, spec, next_due_at, updated_at) VALUES ('ws_1', 'j', 0, '0 8 * * *', '2026-12-26T08:00:00Z', 't')`,
		`INSERT INTO event_queue (id, connector, workspace_id, job_id, status, next_attempt_at, created_at, updated_at) VALUES ('q1', 'c', 'ws_1', 'j', 'pending', 't', 't', 't'), ('q2', 'c', 'ws_2', 'j', 'pending', 't', 't', 't')`,
		`INSERT INTO outbox (id, kind, purpose, workspace_id, status, created_at) VALUES ('o1', 'channel', 'send', 'ws_1', 'pending', 't'), ('o2', 'channel', 'send', 'ws_2', 'pending', 't')`,
		`INSERT INTO app_reminders (artifact_id, reminder, record_type, record_id, target_at, due_at, state, updated_at) VALUES ('art_1', 'a', 'x', '1', 't', '2026-12-01T10:00:00Z', 'pending', 't'), ('art_1', 'a', 'x', '2', 't', '2036-12-01T10:00:00Z', 'pending', 't')`,
		`INSERT INTO inbox_items (id, kind, title, workspace_id, escalates_at, created_at, updated_at) VALUES ('i1', 'waiting', 'A', 'ws_1', 't', 't', 't'), ('i2', 'waiting', 'A', 'ws_2', 't', 't', 't')`,
		`INSERT INTO inbox_people (inbox_id, workspace_id, person, role, state, next_at, created_at) VALUES ('i1', 'ws_1', 'A', 'admin', 'open', 't', 't'), ('i2', 'ws_2', 'A', 'admin', 'open', 't', 't')`)
	for range 2 { // the second check finds nothing to do
		if err := s.CheckTaken(context.Background()); err != nil {
			t.Fatal(err)
		}
	}
	for q, want := range map[string]string{
		`SELECT id, archived_at IS NOT NULL, COALESCE(moved_to, '') FROM workspaces ORDER BY id`: "ws_1 1 mch_2|ws_2 0 ",
		`SELECT next_due_at IS NULL FROM schedules`:                                              "1",
		`SELECT status FROM event_queue ORDER BY id`:                                             "done|pending",
		`SELECT status, error_message FROM outbox ORDER BY id`:                                   "canceled the workspace runs on Studio|pending <nil>",
		`SELECT state FROM app_reminders ORDER BY record_id`:                                     "missed|missed",
		`SELECT escalates_at IS NULL FROM inbox_items ORDER BY id`:                               "1|0",
		`SELECT state, next_at IS NULL FROM inbox_people ORDER BY inbox_id`:                      "done 1|open 0",
	} {
		if got := m.rows(q); got != want {
			t.Errorf("%s: %s, want %s", q, got, want)
		}
	}
	if want := []string{"kill r_live", "hold", "retire", "release", "ws_1: Sling on Studio"}; !slices.Equal(work.calls, want) {
		t.Errorf("calls = %q, want %q", work.calls, want)
	}
	if cloud.moved.DeviceID != "dev_2" || !slices.Equal(cloud.moved.Hooks, []string{"wh_1"}) {
		t.Errorf("the webhooks go with %+v", cloud.moved)
	}
}

// TestCheckTakenSkips: a copy that is newer than the take-over, and a
// workspace that a restore or a Move changes now, stay as they are.
func TestCheckTakenSkips(t *testing.T) {
	now := time.Now().UTC().Add(time.Minute).Format(time.RFC3339)
	for name, tc := range map[string]struct{ sql, want string }{
		"arrived before":     {`UPDATE workspaces SET arrived_at = '2026-12-26T11:59:59Z' WHERE id = 'ws_1'`, "1"},
		"arrived after":      {`UPDATE workspaces SET arrived_at = '2026-12-26T12:00:01Z' WHERE id = 'ws_1'`, "0"},
		"restore":            {`INSERT INTO backup_restores (id, op_id, workspace_id, snapshot, phase, created_at) VALUES ('rs_1', 'o', 'ws_1', 's', 'take', 't')`, "0"},
		"Move":               {`INSERT INTO workspace_moves (id, workspace_id, machine_id, phase, created_at, updated_at) VALUES ('mv_1', 'ws_1', 'm', 'send', 't', '` + now + `')`, "0"},
		"Move of old Trebi":  {`INSERT INTO workspace_moves (id, workspace_id, machine_id, phase, created_at, updated_at) VALUES ('mv_1', 'ws_1', 'm', 'send', 't', '2026-12-26T12:00:00Z')`, "1"},
		"Move that is ready": {`INSERT INTO workspace_moves (id, workspace_id, machine_id, phase, created_at, updated_at) VALUES ('mv_1', 'ws_1', 'm', 'failed', 't', '` + now + `')`, "1"},
	} {
		t.Run(name, func(t *testing.T) {
			m, s, _ := owned(t, &takenCloud{}, time.Now)
			m.exec(tc.sql)
			if err := s.CheckTaken(context.Background()); err != nil {
				t.Fatal(err)
			}
			if got := m.rows(`SELECT archived_at IS NOT NULL FROM workspaces WHERE id = 'ws_1'`); got != tc.want {
				t.Errorf("archived = %s, want %s", got, tc.want)
			}
		})
	}
}

func TestCheckTakenOffline(t *testing.T) {
	cloud := &takenCloud{err: context.DeadlineExceeded}
	m, s, work := owned(t, cloud, time.Now)
	if err := s.CheckTaken(context.Background()); !errors.Is(err, context.DeadlineExceeded) || cloud.limit > 5*time.Second {
		t.Errorf("limit %s, err %v", cloud.limit, err)
	}
	if err := s.Gate(context.Background(), wsID); err != nil {
		t.Errorf("no run starts: %v", err)
	}
	if got := m.rows(`SELECT COUNT(*) FROM workspaces WHERE archived_at IS NOT NULL`); got != "0" || len(work.calls) > 0 {
		t.Errorf("%s archived, calls %q", got, work.calls)
	}
}

func TestTakenGateAfterSleep(t *testing.T) {
	now := time.Date(2026, 12, 26, 8, 0, 0, 0, time.UTC)
	cloud := &takenCloud{err: cloudlink.ErrNotLinked}
	m, s, _ := owned(t, cloud, func() time.Time { return now })
	if err := s.CheckTaken(context.Background()); err != nil {
		t.Fatal(err)
	}
	cloud.err = nil
	now = now.Add(9 * time.Minute)
	if err := s.Gate(context.Background(), wsID); err != nil || cloud.asks != 1 {
		t.Errorf("after 9 minutes: %d asks, err %v", cloud.asks, err)
	}
	now = now.Add(2 * time.Minute)
	for range 2 {
		if err := s.Gate(context.Background(), wsID); !errors.Is(err, runs.ErrWorkspaceArchived) || !strings.HasSuffix(err.Error(), "moved to Studio") {
			t.Errorf("after 11 minutes: %v", err)
		}
	}
	if err := s.Gate(context.Background(), "ws_2"); err != nil {
		t.Errorf("another workspace: %v", err)
	}
	if cloud.asks != 2 || cloud.limit > 3*time.Second {
		t.Errorf("%d asks, limit %s", cloud.asks, cloud.limit)
	}
	waittest.Until(t, "the archive", func() bool {
		return m.rows(`SELECT archived_at IS NOT NULL FROM workspaces WHERE id = 'ws_1'`) == "1"
	})
	if err := s.Gate(context.Background(), wsID); !errors.Is(err, runs.ErrWorkspaceArchived) {
		t.Errorf("the archived copy: %v", err)
	}
	// It comes back, and nobody asks the cloud again before its first run.
	m.exec(`UPDATE workspaces SET archived_at = NULL, moved_to = NULL, arrived_at = '2026-12-26T13:00:00Z' WHERE id = 'ws_1'`)
	if err := s.Gate(context.Background(), wsID); err != nil {
		t.Errorf("the copy that came back: %v", err)
	}
}

// owned gives the service of a machine with ws_1, as the daemon makes it.
func owned(t *testing.T, cloud *takenCloud, now func() time.Time) (*machine, *Service, *machineWork) {
	t.Helper()
	m := newMachine(t)
	m.day1()
	dev, work := "dev_2", &machineWork{}
	s := New(m.st, m.ws, Options{
		Machines: twoMachines{fakeMachines{m: machines.Machine{ID: "mch_2", Name: "Studio", DeviceID: &dev}}}, Cloud: cloud, Now: now,
		Apps: work, Runs: killer{work}, Chats: closer{work},
		Tell: func(_ context.Context, id, name, machine string) { _ = work.note(id + ": " + name + " on " + machine) },
	})
	t.Cleanup(s.Close)
	return m, s, work
}
