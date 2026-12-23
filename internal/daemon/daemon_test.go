package daemon_test

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"syscall"
	"testing"
	"time"

	"github.com/trebi-ai/trebi/internal/hometest"

	agentvisor "github.com/trebi-ai/agent-visor"
	agentwire "github.com/trebi-ai/agent-wire"
	"github.com/trebi-ai/trebi/internal/alerts"
	"github.com/trebi-ai/trebi/internal/apps"
	"github.com/trebi-ai/trebi/internal/artifacts"
	"github.com/trebi-ai/trebi/internal/connectors"
	"github.com/trebi-ai/trebi/internal/connectors/manifest"
	"github.com/trebi-ai/trebi/internal/daemon"
	"github.com/trebi-ai/trebi/internal/dispatch"
	"github.com/trebi-ai/trebi/internal/folders"
	"github.com/trebi-ai/trebi/internal/githublink"
	"github.com/trebi-ai/trebi/internal/githublink/ghfake"
	"github.com/trebi-ai/trebi/internal/home"
	"github.com/trebi-ai/trebi/internal/job"
	"github.com/trebi-ai/trebi/internal/runs"
	"github.com/trebi-ai/trebi/internal/skills"
	"github.com/trebi-ai/trebi/internal/store"
	"github.com/trebi-ai/trebi/internal/storetest"
	"github.com/trebi-ai/trebi/internal/templates"
	"github.com/trebi-ai/trebi/internal/visor"
	"github.com/trebi-ai/trebi/internal/waittest"
)

// TestMain lets the test binary run as the holder of a visor session.
func TestMain(m *testing.M) {
	if code, ok := visor.Hold(os.Args); ok {
		os.Exit(code)
	}
	hometest.Main(m)
}

// TestControlPlane_QueueWorkerDrainsPending proves the daemon queue worker
// claims a pending event_queue row and launches a run (fake harness).
func TestControlPlane_QueueWorkerDrainsPending(t *testing.T) {
	dir := t.TempDir()
	home.SetBase(dir)
	t.Setenv("TREBI_HOME", dir)
	t.Setenv("TREBI_FAKE_HARNESS", "1")
	t.Cleanup(func() { home.SetBase("") })

	// Workspace + job on disk so drain can resolve the job prompt.
	wsPath := filepath.Join(dir, "ws")
	jobDir := opsJobDir(t, wsPath, "demo")
	if err := os.MkdirAll(jobDir, 0o755); err != nil {
		t.Fatal(err)
	}
	jobMD := "---\nharness: fake\n---\n\nDo work.\n"
	if err := os.WriteFile(filepath.Join(jobDir, "JOB.md"), []byte(jobMD), 0o644); err != nil {
		t.Fatal(err)
	}

	st, err := storetest.OpenPath(filepath.Join(dir, "trebi.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer st.Close()

	cp := daemon.New(st, daemon.Options{QueueInterval: 30 * time.Millisecond})
	ctx := context.Background()

	ws, err := cp.Workspaces.Add(ctx, wsPath, "demo-ws")
	if err != nil {
		t.Fatal(err)
	}
	if err := cp.Workspaces.RebuildIndex(ctx, ws); err != nil {
		t.Fatal(err)
	}

	item := &dispatch.QueueItem{
		Connector:   "test-src",
		WorkspaceID: ws.ID,
		JobID:       indexID(t, st, ws.ID, "ops/demo"), JobName: "ops/demo",
		Kind:     runs.KindJob,
		EventRaw: `{"n":1}`,
		Status:   dispatch.QueuePending,
		Vars:     map[string]string{"x": "1"},
	}
	if err := dispatch.NewQueue(st).Enqueue(ctx, item); err != nil {
		t.Fatal(err)
	}

	// Start workers and wait for drain.
	runCtx, cancel := context.WithCancel(ctx)
	defer cancel()
	cp.Start(runCtx)
	defer cp.Stop()

	waittest.UntilWake(t, st.BusWake, "the queue item to be done", func() bool {
		var status string
		err := st.DB().QueryRow(`SELECT status FROM event_queue WHERE id=?`, item.ID).Scan(&status)
		return err == nil && status == "done"
	})
	var status, runID string
	if err := st.DB().QueryRow(`SELECT status, COALESCE(run_id,'') FROM event_queue WHERE id=?`, item.ID).
		Scan(&status, &runID); err != nil {
		t.Fatal(err)
	}
	if status != "done" {
		t.Fatalf("queue status=%s want done", status)
	}
	if runID == "" {
		t.Fatal("expected run_id on completed queue row")
	}
	run, err := cp.Runs.Get(ctx, runID)
	if err != nil {
		t.Fatal(err)
	}
	if run.Status != runs.StatusComplete && run.Status != runs.StatusRunning {
		t.Fatalf("run status=%s", run.Status)
	}
	if run.Reason != runs.ReasonTrigger {
		t.Fatalf("reason=%s want trigger", run.Reason)
	}
}

// TestControlPlane_ScheduleFireDue advances a due schedule row into a run.
func TestControlPlane_ScheduleFireDue(t *testing.T) {
	dir := t.TempDir()
	home.SetBase(dir)
	t.Setenv("TREBI_HOME", dir)
	t.Setenv("TREBI_FAKE_HARNESS", "1")
	t.Cleanup(func() { home.SetBase("") })

	wsPath := filepath.Join(dir, "ws")
	jobDir := opsJobDir(t, wsPath, "tick")
	if err := os.MkdirAll(jobDir, 0o755); err != nil {
		t.Fatal(err)
	}
	// Cron-like every trigger via frontmatter
	jobMD := "---\nharness: fake\ntriggers:\n  - every: 1h\n---\n\nTick.\n"
	if err := os.WriteFile(filepath.Join(jobDir, "JOB.md"), []byte(jobMD), 0o644); err != nil {
		t.Fatal(err)
	}

	st, err := storetest.OpenPath(filepath.Join(dir, "trebi.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer st.Close()

	cp := daemon.New(st, daemon.Options{
		ScheduleInterval: 50 * time.Millisecond,
		QueueInterval:    50 * time.Millisecond,
	})
	ctx := context.Background()
	ws, err := cp.Workspaces.Add(ctx, wsPath, "sched-ws")
	if err != nil {
		t.Fatal(err)
	}
	_ = cp.Workspaces.RebuildIndex(ctx, ws)

	j, err := job.ParseFile(filepath.Join(jobDir, "JOB.md"))
	if err != nil || j == nil {
		t.Fatalf("parse: %v", err)
	}
	if err := cp.Schedule.RecomputeFromJob(ctx, ws.ID, j, time.Time{}); err != nil {
		t.Fatal(err)
	}
	// Force due now
	past := time.Now().UTC().Add(-time.Minute).Format(time.RFC3339)
	res, err := st.DB().Exec(`UPDATE schedules SET next_due_at=? WHERE workspace_id=? AND job_id=?`, past, ws.ID, j.ID)
	if err != nil {
		t.Fatal(err)
	}
	nUp, _ := res.RowsAffected()
	if nUp < 1 {
		t.Fatal("no schedule row to advance — RecomputeFromJob produced none")
	}

	// Drive FireDue directly (also covered by ticker at 50ms).
	cp.FireDue(ctx)

	var n int
	_ = st.DB().QueryRow(`SELECT COUNT(*) FROM runs WHERE job_id=? AND reason='schedule'`, j.ID).Scan(&n)
	if n < 1 {
		// one more tick path
		cp.FireDue(ctx)
		_ = st.DB().QueryRow(`SELECT COUNT(*) FROM runs WHERE job_id=? AND reason='schedule'`, j.ID).Scan(&n)
	}
	if n < 1 {
		t.Fatal("expected at least one schedule-fired run")
	}
}

// TestScheduleWhenGateSkips proves a gated-off due entry advances the
// schedule and does not launch (A1/B25 regression). It leaves one Skipped
// run row.
func TestScheduleWhenGateSkips(t *testing.T) {
	dir := t.TempDir()
	home.SetBase(dir)
	t.Setenv("TREBI_HOME", dir)
	t.Setenv("TREBI_FAKE_HARNESS", "1")
	t.Cleanup(func() { home.SetBase("") })

	wsPath := filepath.Join(dir, "ws")
	jobDir := opsJobDir(t, wsPath, "gated")
	if err := os.MkdirAll(jobDir, 0o755); err != nil {
		t.Fatal(err)
	}
	// Gate always evaluates false → the entry must not fire.
	jobMD := "---\nharness: fake\ntriggers:\n  - every: 1h\n    when:\n      run: [\"true\"]\n      match: \"false\"\n---\n\nGated.\n"
	if err := os.WriteFile(filepath.Join(jobDir, "JOB.md"), []byte(jobMD), 0o644); err != nil {
		t.Fatal(err)
	}

	st, err := storetest.OpenPath(filepath.Join(dir, "trebi.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer st.Close()

	cp := daemon.New(st, daemon.Options{})
	ctx := context.Background()
	ws, err := cp.Workspaces.Add(ctx, wsPath, "gate-ws")
	if err != nil {
		t.Fatal(err)
	}
	_ = cp.Workspaces.RebuildIndex(ctx, ws)

	j, err := job.ParseFile(filepath.Join(jobDir, "JOB.md"))
	if err != nil || j == nil {
		t.Fatalf("parse: %v", err)
	}
	if err := cp.Schedule.RecomputeFromJob(ctx, ws.ID, j, time.Time{}); err != nil {
		t.Fatal(err)
	}
	past := time.Now().UTC().Add(-time.Minute).Format(time.RFC3339)
	if _, err := st.DB().Exec(`UPDATE schedules SET next_due_at=? WHERE workspace_id=? AND job_id=?`, past, ws.ID, j.ID); err != nil {
		t.Fatal(err)
	}

	cp.FireDue(ctx)

	var n int
	_ = st.DB().QueryRow(`SELECT COUNT(*) FROM runs WHERE job_id=? AND status <> 'skipped'`, j.ID).Scan(&n)
	if n != 0 {
		t.Fatalf("gated job launched %d run(s); want 0", n)
	}
	_ = st.DB().QueryRow(`SELECT COUNT(*) FROM runs WHERE job_id=? AND status='skipped' AND end_reason='when'`, j.ID).Scan(&n)
	if n != 1 {
		t.Fatalf("gated job made %d Skipped row(s); want 1", n)
	}
	var nextDue string
	if err := st.DB().QueryRow(`SELECT next_due_at FROM schedules WHERE workspace_id=? AND job_id=?`, ws.ID, j.ID).Scan(&nextDue); err != nil {
		t.Fatal(err)
	}
	nd, err := time.Parse(time.RFC3339, nextDue)
	if err != nil {
		t.Fatal(err)
	}
	if !nd.After(time.Now().UTC()) {
		t.Fatalf("schedule did not advance: next_due_at=%s", nextDue)
	}
}

// TestScheduleFireDueAuthMissingCreatesFailedRun proves a due cron with a
// blocked harness still creates a run so the attempt is visible.
func TestScheduleFireDueAuthMissingCreatesFailedRun(t *testing.T) {
	dir := t.TempDir()
	home.SetBase(dir)
	t.Setenv("TREBI_HOME", dir)
	// Do NOT set TREBI_FAKE_HARNESS so auth gate applies.
	t.Cleanup(func() {
		home.SetBase("")
		_ = os.Unsetenv("TREBI_FAKE_HARNESS")
	})
	_ = os.Unsetenv("TREBI_FAKE_HARNESS")

	wsPath := filepath.Join(dir, "ws")
	jobDir := opsJobDir(t, wsPath, "blocked")
	if err := os.MkdirAll(jobDir, 0o755); err != nil {
		t.Fatal(err)
	}
	jobMD := "---\nharness: claude\ntriggers:\n  - every: 1h\n---\n\nBlocked.\n"
	if err := os.WriteFile(filepath.Join(jobDir, "JOB.md"), []byte(jobMD), 0o644); err != nil {
		t.Fatal(err)
	}

	st, err := storetest.OpenPath(filepath.Join(dir, "trebi.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer st.Close()

	now := time.Now().UTC().Format(time.RFC3339)
	if _, err := st.DB().Exec(`INSERT INTO harness_state (name, auth_ok, limit_exceeded, updated_at) VALUES ('claude', 0, 0, ?)`, now); err != nil {
		t.Fatal(err)
	}

	cp := daemon.New(st, daemon.Options{})
	ctx := context.Background()
	ws, err := cp.Workspaces.Add(ctx, wsPath, "auth-sched-ws")
	if err != nil {
		t.Fatal(err)
	}
	_ = cp.Workspaces.RebuildIndex(ctx, ws)

	j, err := job.ParseFile(filepath.Join(jobDir, "JOB.md"))
	if err != nil || j == nil {
		t.Fatalf("parse: %v", err)
	}
	if err := cp.Schedule.RecomputeFromJob(ctx, ws.ID, j, time.Time{}); err != nil {
		t.Fatal(err)
	}
	past := time.Now().UTC().Add(-time.Minute).Format(time.RFC3339)
	if _, err := st.DB().Exec(`UPDATE schedules SET next_due_at=? WHERE workspace_id=? AND job_id=?`, past, ws.ID, j.ID); err != nil {
		t.Fatal(err)
	}

	cp.FireDue(ctx)

	var id, status, end, reason, lastFired, nextDue string
	err = st.DB().QueryRow(`SELECT id, status, end_reason, reason FROM runs WHERE job_id=?`, j.ID).
		Scan(&id, &status, &end, &reason)
	if err != nil {
		t.Fatalf("expected a schedule run: %v", err)
	}
	if reason != string(runs.ReasonSchedule) || status != string(runs.StatusFailed) || end != string(runs.EndAuth) {
		t.Fatalf("run reason=%s status=%s end=%s want schedule/failed/auth", reason, status, end)
	}
	got, err := cp.Runs.Get(ctx, id)
	if err != nil {
		t.Fatal(err)
	}
	if got.PaneSession != "" {
		t.Fatalf("pane %q; harness must not launch", got.PaneSession)
	}
	tl, err := cp.Runs.Timeline(ctx, id)
	if err != nil {
		t.Fatal(err)
	}
	found := false
	for _, ev := range tl.Events {
		if ev.Kind == "error" && strings.Contains(string(ev.Detail), "auth_missing") {
			found = true
			break
		}
	}
	if !found {
		t.Fatalf("timeline missing auth_missing error: %+v", tl.Events)
	}
	logb, err := os.ReadFile(filepath.Join(home.RunsLogDir(), id+".log"))
	if err != nil {
		t.Fatalf("run log: %v", err)
	}
	if !strings.Contains(string(logb), "auth_missing") {
		t.Fatalf("run log %q want auth_missing", logb)
	}
	if err := st.DB().QueryRow(`SELECT COALESCE(last_fired_at,''), next_due_at FROM schedules WHERE workspace_id=? AND job_id=?`, ws.ID, j.ID).
		Scan(&lastFired, &nextDue); err != nil {
		t.Fatal(err)
	}
	if lastFired == "" {
		t.Fatal("last_fired_at empty after auth skip")
	}
	nd, err := time.Parse(time.RFC3339, nextDue)
	if err != nil {
		t.Fatal(err)
	}
	if !nd.After(time.Now().UTC()) {
		t.Fatalf("schedule did not advance: next_due_at=%s", nextDue)
	}
}

func TestRepairSkipsShadow(t *testing.T) {
	dir := t.TempDir()
	home.SetBase(dir)
	t.Setenv("TREBI_HOME", dir)
	t.Cleanup(func() { home.SetBase("") })
	claudeDir := t.TempDir()
	t.Setenv("CLAUDE_CONFIG_DIR", claudeDir)
	config := filepath.Join(claudeDir, "settings.json")

	oldApps, err := folders.NewApps(folders.AppsOptions{
		Homes: map[folders.AppName]string{folders.AppClaude: claudeDir}, Exe: "/old/trebi", TrebiHome: dir,
	})
	if err != nil {
		t.Fatal(err)
	}
	oldCmd := oldApps.Command(folders.AppClaude)
	writeOld := func() {
		doc := map[string]any{"hooks": map[string]any{"SessionStart": []any{
			map[string]any{"hooks": []any{map[string]any{"type": "command", "command": oldCmd}}},
		}}}
		data, err := json.Marshal(doc)
		if err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(config, data, 0o644); err != nil {
			t.Fatal(err)
		}
	}
	writeOld()
	st, err := storetest.OpenPath(filepath.Join(dir, "trebi.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer st.Close()
	cp := daemon.New(st, daemon.Options{Shadow: true})
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	cp.Start(ctx)
	cp.Stop()
	data, err := os.ReadFile(config)
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(string(data), "/old/trebi") {
		t.Fatalf("shadow repaired the old hook:\n%s", data)
	}

	exe, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	newApps, err := folders.NewApps(folders.AppsOptions{
		Homes: map[folders.AppName]string{folders.AppClaude: claudeDir}, Exe: exe, TrebiHome: dir,
	})
	if err != nil {
		t.Fatal(err)
	}
	newCmd := newApps.Command(folders.AppClaude)
	writeOld()
	st2, err := storetest.OpenPath(filepath.Join(dir, "trebi2.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer st2.Close()
	cp2 := daemon.New(st2, daemon.Options{})
	ctx2, cancel2 := context.WithCancel(context.Background())
	defer cancel2()
	cp2.Start(ctx2)
	defer cp2.Stop()
	data, err = os.ReadFile(config)
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(string(data), newCmd) || strings.Contains(string(data), "/old/trebi") {
		t.Fatalf("repair did not write the current hook:\n%s", data)
	}
}

// TestControlPlane_ShadowSkipsAutoWorkers ensures shadow does not start connectors/queue/schedule.
func TestControlPlane_ShadowSkipsAutoWorkers(t *testing.T) {
	dir := t.TempDir()
	home.SetBase(dir)
	t.Setenv("TREBI_HOME", dir)
	t.Cleanup(func() { home.SetBase("") })

	st, err := storetest.OpenPath(filepath.Join(dir, "trebi.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer st.Close()

	cp := daemon.New(st, daemon.Options{Shadow: true})
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	cp.Start(ctx)
	defer cp.Stop()

	// Enqueue a pending row — shadow must not drain it.
	item := &dispatch.QueueItem{
		Connector: "x", WorkspaceID: "ws", JobID: "j", JobName: "j", Status: dispatch.QueuePending,
	}
	if err := dispatch.NewQueue(st).Enqueue(ctx, item); err != nil {
		t.Fatal(err)
	}
	// Poll: the row must stay pending across several would-be worker ticks.
	for i := 0; i < 5; i++ {
		time.Sleep(100 * time.Millisecond)
		var status string
		if err := st.DB().QueryRow(`SELECT status FROM event_queue WHERE id=?`, item.ID).Scan(&status); err != nil {
			t.Fatal(err)
		}
		if status != "pending" {
			t.Fatalf("shadow drained queue: status=%s", status)
		}
	}
}

func TestControlPlane_ShadowStillConsumesAlerts(t *testing.T) {
	dir := t.TempDir()
	home.SetBase(dir)
	t.Setenv("TREBI_HOME", dir)
	t.Cleanup(func() { home.SetBase("") })

	st, err := storetest.OpenPath(filepath.Join(dir, "trebi.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer st.Close()

	cp := daemon.New(st, daemon.Options{Shadow: true, AlertsInterval: 20 * time.Millisecond})
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	cp.Start(ctx)
	defer cp.Stop()

	if _, err := st.Append(ctx, store.BusEvent{
		Topic: "connector.unhealthy", Entity: "connector", EntityID: "mail", Action: "updated",
		Attrs: map[string]string{"connector": "mail", "status": "down"},
	}); err != nil {
		t.Fatal(err)
	}
	waittest.Until(t, "the shadow alerts worker to consume", func() bool {
		var n int
		if err := st.DB().QueryRow(`SELECT COUNT(*) FROM inbox_items WHERE subject=?`, "connector/mail").Scan(&n); err != nil {
			t.Fatal(err)
		}
		return n >= 1
	})
}

// TestControlPlane_Approvals proves the wiring of the approvals of the apps: a save of a run asks the person through the alerts of the plane, a decision answers, and the start asks again for an app whose question was lost.
func TestControlPlane_Approvals(t *testing.T) {
	dir := t.TempDir()
	home.SetBase(dir)
	t.Setenv("TREBI_HOME", dir)
	t.Cleanup(func() { home.SetBase("") })

	st, err := storetest.OpenPath(filepath.Join(dir, "trebi.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer st.Close()
	ctx := context.Background()
	cp := daemon.New(st, daemon.Options{Shadow: true})
	const manifest = `{"schema":"trebi-app/1","kind":"app","title":"Notes","entry":"index.html","access":"private_network"}`
	v, err := cp.Artifacts.Put(ctx, artifacts.PutOpts{Workspace: "ws1", Name: "notes",
		Origin: artifacts.Origin{Kind: artifacts.OriginRun, RunID: "run-1", OwnerKind: artifacts.OwnerAssistant},
		Files:  []artifacts.FileInput{{Path: "trebi.json", Data: []byte(manifest)}, {Path: "index.html", Data: []byte("<p>Notes</p>")}}})
	if err != nil {
		t.Fatal(err)
	}
	id := v.ArtifactID

	// The view of the app carries its approval, the network waits, and the Inbox holds one item of the kind.
	view, err := cp.Apps.View(ctx, id)
	if err != nil || view.Approval == nil || view.Approval.State != apps.ApprovalPending {
		t.Fatalf("the view of the app of a run: %+v %v", view, err)
	}
	if err := cp.AppApprovals.Check(ctx, id, apps.Needs{Network: true}); !errors.Is(err, apps.ErrNeedsApproval) {
		t.Fatalf("the network of an app that waits: %v, want ErrNeedsApproval", err)
	}
	items := func() []alerts.InboxItem {
		page, err := cp.Alerts.List(ctx, alerts.ListOpts{InboxFilter: alerts.InboxFilter{Kind: alerts.InboxApproval}, Limit: 50})
		if err != nil {
			t.Fatal(err)
		}
		return page.Items
	}
	if got := items(); len(got) != 1 || got[0].AlertKind != "app_approval" || got[0].Subject != apps.ApprovalSubject(id) ||
		got[0].Title != "The assistant wants to share Notes on your private network" || len(got[0].Actions) != 3 {
		t.Fatalf("the items of the Inbox: %+v", got)
	}
	// A person allows: the network is allowed, and the item closes.
	if _, err := cp.AppApprovals.Decide(ctx, id, apps.DecideOpts{Allow: true}); err != nil {
		t.Fatal(err)
	}
	if err := cp.AppApprovals.Check(ctx, id, apps.Needs{Network: true}); err != nil {
		t.Fatalf("the network after the allow: %v", err)
	}
	if got := items(); len(got) != 0 {
		t.Fatalf("the item stays open after the allow: %+v", got)
	}

	// The question of the app is lost: no row and no item. The start of the plane asks again.
	for _, q := range []struct {
		sql string
		arg any
	}{
		{`DELETE FROM app_approvals WHERE artifact_id=?`, id},
		{`DELETE FROM inbox_items WHERE subject=?`, apps.ApprovalSubject(id)},
	} {
		if _, err := st.DB().Exec(q.sql, q.arg); err != nil {
			t.Fatal(err)
		}
	}
	runCtx, cancel := context.WithCancel(ctx)
	defer cancel()
	cp.Start(runCtx)
	defer cp.Stop()
	waittest.Until(t, "the start to ask again", func() bool {
		_, state, err := cp.AppApprovals.Granted(ctx, id)
		return err == nil && state == apps.ApprovalPending
	})
	// The approval is pending before its Inbox item is written: the save writes the row first.
	waittest.Until(t, "the Inbox item of the question", func() bool {
		return len(items()) == 1
	})
	if got := items(); len(got) != 1 || got[0].Subject != apps.ApprovalSubject(id) {
		t.Fatalf("the start asked again, but the Inbox holds %+v", got)
	}
}

// TestControlPlaneSyncsFrameworkSkill proves that the start of the daemon writes the skill that Trebi ships, in a shadow daemon and in a full one. A second start changes nothing.
func TestControlPlaneSyncsFrameworkSkill(t *testing.T) {
	for _, shadow := range []bool{false, true} {
		t.Run(fmt.Sprint(shadow), func(t *testing.T) {
			dir := t.TempDir()
			home.SetBase(dir)
			t.Setenv("TREBI_HOME", dir)
			t.Cleanup(func() { home.SetBase("") })

			st, err := storetest.OpenPath(filepath.Join(dir, "trebi.db"))
			if err != nil {
				t.Fatal(err)
			}
			defer st.Close()
			ctx := context.Background()
			ref := skills.GlobalRef(apps.FrameworkSkill)
			path := filepath.Join(home.SkillsDir(), apps.FrameworkSkill, "SKILL.md")
			if _, err := os.Stat(path); !errors.Is(err, os.ErrNotExist) {
				t.Fatalf("the skill is on the disk before the start: %v", err)
			}

			cp := daemon.New(st, daemon.Options{Shadow: shadow})
			runCtx, cancel := context.WithCancel(ctx)
			defer cancel()
			cp.Start(runCtx)
			defer cp.Stop()

			// The folder holds the text that is embedded, and the index holds the row of the builtin skill.
			body, err := os.ReadFile(path)
			if err != nil {
				t.Fatal(err)
			}
			want, err := fs.ReadFile(apps.Framework(), "SKILL.md")
			if err != nil {
				t.Fatal(err)
			}
			if string(body) != string(want) {
				t.Fatalf("the skill on the disk is not the skill that Trebi ships:\n%s", body)
			}
			sk, err := cp.Skills.Get(ctx, ref, false)
			if err != nil || sk.Provenance != skills.ProvenanceBuiltin || sk.Scope != skills.ScopeGlobal || sk.Path != filepath.Dir(path) {
				t.Fatalf("the skill after the start: %+v %v", sk, err)
			}
			// The skill reaches each run.
			resolved, err := cp.Skills.Resolve(ctx, skills.RunScope{})
			if err != nil {
				t.Fatal(err)
			}
			if !slices.ContainsFunc(resolved, func(r skills.Resolved) bool { return r.Name == apps.FrameworkSkill && r.Used }) {
				t.Fatalf("the skill is not in the skills of a run: %+v", resolved)
			}

			// A second start writes nothing: the time of the row stays.
			var before string
			if err := st.DB().QueryRow(`SELECT updated_at FROM skill_index WHERE ref=?`, ref.String()).Scan(&before); err != nil {
				t.Fatal(err)
			}
			cp2 := daemon.New(st, daemon.Options{Shadow: shadow})
			runCtx2, cancel2 := context.WithCancel(ctx)
			defer cancel2()
			cp2.Start(runCtx2)
			defer cp2.Stop()
			var after string
			if err := st.DB().QueryRow(`SELECT updated_at FROM skill_index WHERE ref=?`, ref.String()).Scan(&after); err != nil {
				t.Fatal(err)
			}
			if after != before {
				t.Fatalf("a second start wrote the row: %q then %q", before, after)
			}
		})
	}
}

// TestControlPlane_StopEndsConnectorGroups proves Stop waits for the
// connector supervisors and that no child of a connector outlives it.
func TestControlPlane_StopEndsConnectorGroups(t *testing.T) {
	dir := t.TempDir()
	home.SetBase(dir)
	t.Setenv("TREBI_HOME", dir)
	t.Cleanup(func() { home.SetBase("") })

	st, err := storetest.OpenPath(filepath.Join(dir, "trebi.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer st.Close()

	cp := daemon.New(st, daemon.Options{})
	pidFile := filepath.Join(dir, "pid")
	d := connectors.Connection{Type: "hold", Slug: "hold", From: connectors.FromInline, Manifest: &manifest.Manifest{
		Schema: manifest.SchemaID, Name: "hold", Title: "Hold", Description: "Test connector.", Version: "1.0.0",
		Events: &manifest.Events{Command: "echo $$ > " + pidFile + "; sleep 30 | cat", Format: "json"},
	}}
	if _, err := cp.Connectors.Create(context.Background(), d); err != nil {
		t.Fatal(err)
	}
	cp.Start(context.Background())

	var pid int
	waittest.Until(t, "the connector to start", func() bool {
		if b, err := os.ReadFile(pidFile); err == nil {
			pid, _ = strconv.Atoi(strings.TrimSpace(string(b)))
		}
		return pid != 0
	})
	start := time.Now()
	cp.Stop()
	if d := time.Since(start); d > waittest.D(5*time.Second) {
		t.Fatalf("Stop took %v", d)
	}
	// The group is gone once every member is reaped; allow a short delay.
	waittest.Until(t, "a connector child to end after Stop", func() bool { return syscall.Kill(-pid, 0) != nil })
}

// TestScheduleActionErrorOpensOneInboxItem proves a schedule fire that fails
// on its connector actions writes no failed run and opens one inbox item per
// job per hour (P1-15).
func TestScheduleActionErrorOpensOneInboxItem(t *testing.T) {
	dir := t.TempDir()
	home.SetBase(dir)
	t.Setenv("TREBI_HOME", dir)
	t.Setenv("TREBI_FAKE_HARNESS", "")
	_ = os.Unsetenv("TREBI_FAKE_HARNESS")
	t.Cleanup(func() { home.SetBase("") })

	wsPath := filepath.Join(dir, "ws")
	jobDir := opsJobDir(t, wsPath, "acts")
	if err := os.MkdirAll(jobDir, 0o755); err != nil {
		t.Fatal(err)
	}
	jobMD := "---\nharness: claude\nconnectors: [ghost]\ntriggers:\n  - every: 1h\n---\n\nGo.\n"
	if err := os.WriteFile(filepath.Join(jobDir, "JOB.md"), []byte(jobMD), 0o644); err != nil {
		t.Fatal(err)
	}
	st, err := storetest.OpenPath(filepath.Join(dir, "trebi.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer st.Close()
	cp := daemon.New(st, daemon.Options{})
	ctx := context.Background()
	ws, err := cp.Workspaces.Add(ctx, wsPath, "acts-ws")
	if err != nil {
		t.Fatal(err)
	}
	_ = cp.Workspaces.RebuildIndex(ctx, ws)
	j, err := job.ParseFile(filepath.Join(jobDir, "JOB.md"))
	if err != nil || j == nil {
		t.Fatalf("parse: %v", err)
	}
	if err := cp.Schedule.RecomputeFromJob(ctx, ws.ID, j, time.Time{}); err != nil {
		t.Fatal(err)
	}
	for i := 0; i < 2; i++ {
		past := time.Now().UTC().Add(-time.Minute).Format(time.RFC3339)
		if _, err := st.DB().Exec(`UPDATE schedules SET next_due_at=? WHERE workspace_id=? AND job_id=?`, past, ws.ID, j.ID); err != nil {
			t.Fatal(err)
		}
		cp.FireDue(ctx)
	}
	var runsN, items int
	_ = st.DB().QueryRow(`SELECT COUNT(*) FROM runs WHERE job_id=?`, j.ID).Scan(&runsN)
	_ = st.DB().QueryRow(`SELECT COUNT(*) FROM inbox_items WHERE alert_kind='actions_invalid' AND job_id=?`, j.ID).Scan(&items)
	if runsN != 0 {
		t.Fatalf("runs=%d, want 0: an action error writes no failed run", runsN)
	}
	if items != 1 {
		t.Fatalf("inbox items=%d, want 1", items)
	}
}

// TestControlPlane_RestartResumesRun: Stop detaches a run that is mid-turn.
// The visor of the daemon process closes with it, so the next ControlPlane on
// the same store finds no live session, parks the run, and resumes it as
// turn 2.
func TestControlPlane_RestartResumesRun(t *testing.T) {
	dir := t.TempDir()
	home.SetBase(dir)
	t.Setenv("TREBI_HOME", dir)
	t.Cleanup(func() { home.SetBase("") })
	if err := os.WriteFile(filepath.Join(dir, "config.yaml"), []byte("tools:\n  claude: {enabled: true}\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	bin := t.TempDir()
	if err := os.WriteFile(filepath.Join(bin, "claude"), []byte("#!/bin/sh\nexit 0\n"), 0o755); err != nil {
		t.Fatal(err)
	}
	t.Setenv("PATH", bin+string(os.PathListSeparator)+os.Getenv("PATH"))
	wsPath := filepath.Join(dir, "ws")
	jobDir := opsJobDir(t, wsPath, "demo")
	if err := os.MkdirAll(jobDir, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(jobDir, "JOB.md"), []byte("---\nharness: claude\n---\n\nDo work.\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	st, err := storetest.OpenPath(filepath.Join(dir, "trebi.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer st.Close()

	// Turn 1 works until the daemon stops; the restart prompt finishes the task.
	drv := agentwire.FakeDriver{Script: `read -r l; echo '{"type":"init","session_id":"s1"}'; case "$l" in ` +
		`*"Trebi restarted"*) echo '{"type":"result","subtype":"success","text":"done"}';; ` +
		`*) echo '{"type":"assistant","text":"working"}'; sleep 60;; esac`}
	ctx := context.Background()
	cp := daemon.New(st, daemon.Options{})
	cp.Runs.SetCLIDriver(drv)
	ws, err := cp.Workspaces.Add(ctx, wsPath, "demo-ws")
	if err != nil {
		t.Fatal(err)
	}
	if err := cp.Workspaces.RebuildIndex(ctx, ws); err != nil {
		t.Fatal(err)
	}
	cp.Start(ctx)
	run, _, err := cp.Runs.CreateAndLaunch(ctx, runs.LaunchOpts{
		CreateOpts: runs.CreateOpts{
			WorkspaceID: ws.ID, JobID: indexID(t, st, ws.ID, "ops/demo"), JobName: "ops/demo", Kind: runs.KindJob,
			Harness: "claude", Reason: runs.ReasonManual, WorkingDir: jobDir,
		},
		Prompt: "Do work.",
	})
	if err != nil {
		cp.Stop()
		t.Fatal(err)
	}
	waittest.Until(t, "the run session to be live", func() bool {
		got, err := cp.Runs.Get(ctx, run.ID)
		return err == nil && got.SessionID == "s1" && cp.Runs.SessionState(run.ID) == runs.SessionRunning
	})
	cp.Stop()
	got, err := cp.Runs.Get(ctx, run.ID)
	if err != nil {
		t.Fatal(err)
	}
	if got.Status != runs.StatusRunning {
		t.Fatalf("after stop: %s/%s", got.Status, got.EndReason)
	}

	cp2 := daemon.New(st, daemon.Options{})
	cp2.Runs.SetCLIDriver(drv)
	cp2.Start(ctx)
	defer cp2.Stop()
	// Recover runs in the background, so poll.
	waittest.Until(t, "the second turn after boot", func() bool {
		turns, err := cp2.Runs.Turns(ctx, run.ID)
		return err == nil && len(turns) == 2
	})
	done, err := cp2.Runs.WaitFor(ctx, run.ID, waittest.D(10*time.Second))
	if err != nil {
		t.Fatal(err)
	}
	if done.Status != runs.StatusComplete || done.TurnCount != 2 {
		t.Fatalf("after boot: %s/%s turn %d", done.Status, done.EndReason, done.TurnCount)
	}
	turns, err := cp2.Runs.Turns(ctx, run.ID)
	if err != nil || len(turns) != 2 || turns[0].EndReason != runs.EndRestart || turns[1].Reason != runs.ReasonResume {
		t.Fatalf("turns %+v err %v", turns, err)
	}
}

// TestJobOutsideAgentDoesNotRun proves that a schedule row and a queue item
// of a job outside agents/ launch no run. The queue item is blocked.
func TestJobOutsideAgentDoesNotRun(t *testing.T) {
	dir := t.TempDir()
	home.SetBase(dir)
	t.Setenv("TREBI_HOME", dir)
	t.Setenv("TREBI_FAKE_HARNESS", "1")
	t.Cleanup(func() { home.SetBase("") })

	wsPath := filepath.Join(dir, "ws")
	jobPath := filepath.Join(wsPath, "reports", "digest", "JOB.md")
	writeFileAt(t, jobPath, "---\nharness: fake\ntriggers:\n  - every: 1h\n---\n\nDigest.\n")

	st, err := storetest.OpenPath(filepath.Join(dir, "trebi.db"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = st.Close() })
	cp := daemon.New(st, daemon.Options{QueueInterval: 30 * time.Millisecond})
	ctx := context.Background()
	ws, err := cp.Workspaces.Add(ctx, wsPath, "ws")
	if err != nil {
		t.Fatal(err)
	}
	if err := cp.Workspaces.RebuildIndex(ctx, ws); err != nil {
		t.Fatal(err)
	}
	jobID := indexID(t, st, ws.ID, "/reports/digest")

	// A schedule row from before the rule still exists: it must not fire.
	j, err := job.ParseFile(jobPath)
	if err != nil || j == nil || j.ID != jobID {
		t.Fatalf("parse: %+v %v", j, err)
	}
	if err := cp.Schedule.RecomputeFromJob(ctx, ws.ID, j, time.Time{}); err != nil {
		t.Fatal(err)
	}
	past := time.Now().UTC().Add(-time.Minute).Format(time.RFC3339)
	if _, err := st.DB().Exec(`UPDATE schedules SET next_due_at=? WHERE job_id=?`, past, jobID); err != nil {
		t.Fatal(err)
	}
	cp.FireDue(ctx)
	if n := runCount(t, st, jobID); n != 0 {
		t.Fatalf("schedule fired %d runs for a job outside an agent", n)
	}

	item := &dispatch.QueueItem{
		Connector: "x", WorkspaceID: ws.ID, JobID: jobID, JobName: "reports/digest",
		Kind: runs.KindJob, Status: dispatch.QueuePending, EventRaw: `{}`,
	}
	if err := dispatch.NewQueue(st).Enqueue(ctx, item); err != nil {
		t.Fatal(err)
	}
	runCtx, cancel := context.WithCancel(ctx)
	defer cancel()
	cp.Start(runCtx)
	defer cp.Stop()
	status, _, _ := waitQueue(t, st, item.ID, func(status, _, _ string) bool { return status == "blocked" })
	var reason string
	_ = st.DB().QueryRow(`SELECT COALESCE(block_reason,'') FROM event_queue WHERE id=?`, item.ID).Scan(&reason)
	if status != "blocked" || reason != string(dispatch.BlockJobMissing) {
		t.Fatalf("queue status=%s block_reason=%s want blocked/job_missing", status, reason)
	}
	if n := runCount(t, st, jobID); n != 0 {
		t.Fatalf("queue launched %d runs for a job outside an agent", n)
	}
}

// TestJobTakesAgentHarness proves that a job with no harness launches with
// the harness and the model of its agent.
func TestJobTakesAgentHarness(t *testing.T) {
	dir := t.TempDir()
	home.SetBase(dir)
	t.Setenv("TREBI_HOME", dir)
	t.Setenv("TREBI_FAKE_HARNESS", "1")
	// The run stays live, so the fake run does not replace the launch model.
	t.Setenv("TREBI_FAKE_HARNESS_CMD", "sleep 5")
	t.Cleanup(func() { home.SetBase("") })

	wsPath := filepath.Join(dir, "ws")
	writeFileAt(t, filepath.Join(wsPath, "agents", "lead", "AGENT.md"),
		"---\ndescription: Test agent.\nharness:\n  name: fake\n  model: m1\n---\n\nLead.\n")
	writeFileAt(t, filepath.Join(wsPath, "agents", "lead", "digest", "JOB.md"), "---\ntitle: Digest\n---\n\nDigest.\n")

	st, err := storetest.OpenPath(filepath.Join(dir, "trebi.db"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = st.Close() })
	cp := daemon.New(st, daemon.Options{QueueInterval: 30 * time.Millisecond})
	ctx := context.Background()
	ws, err := cp.Workspaces.Add(ctx, wsPath, "ws")
	if err != nil {
		t.Fatal(err)
	}
	if err := cp.Workspaces.RebuildIndex(ctx, ws); err != nil {
		t.Fatal(err)
	}
	item := &dispatch.QueueItem{
		Connector: "x", WorkspaceID: ws.ID, JobID: indexID(t, st, ws.ID, "lead/digest"), JobName: "lead/digest",
		Kind: runs.KindJob, Status: dispatch.QueuePending, EventRaw: `{}`,
	}
	if err := dispatch.NewQueue(st).Enqueue(ctx, item); err != nil {
		t.Fatal(err)
	}
	runCtx, cancel := context.WithCancel(ctx)
	defer cancel()
	cp.Start(runCtx)
	defer cp.Stop()
	var runID string
	waittest.Until(t, "a run", func() bool {
		_ = st.DB().QueryRow(`SELECT id FROM runs WHERE job_id=?`, item.JobID).Scan(&runID)
		return runID != ""
	})
	run, err := cp.Runs.Get(ctx, runID)
	if err != nil {
		t.Fatal(err)
	}
	if run.Harness != "fake" || run.Model != "m1" {
		t.Fatalf("run harness=%q model=%q want fake/m1", run.Harness, run.Model)
	}
}

// TestPromptStepChildDaemon proves that the daemon wires the launcher of the
// child runs of Prompt steps: the step starts its child and takes its result.
func TestPromptStepChildDaemon(t *testing.T) {
	dir := t.TempDir()
	home.SetBase(dir)
	t.Setenv("TREBI_HOME", dir)
	t.Setenv("TREBI_FAKE_HARNESS", "1")
	t.Setenv("TREBI_FAKE_HARNESS_CMD", `echo "$TREBI_RUN_COMPLETE"`)
	t.Cleanup(func() { home.SetBase("") })

	wsPath := filepath.Join(dir, "ws")
	writeFileAt(t, filepath.Join(wsPath, "agents", "lead", "AGENT.md"), "---\ndescription: Test agent.\nharness: fake\n---\n\nLead.\n")
	writeFileAt(t, filepath.Join(wsPath, "agents", "lead", "flow", "JOB.md"), "---\nruntime: steps\nsteps:\n  - id: ask\n    prompt: Say hi.\n---\n")

	st, err := storetest.OpenPath(filepath.Join(dir, "trebi.db"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = st.Close() })
	cp := daemon.New(st, daemon.Options{QueueInterval: 30 * time.Millisecond})
	ctx := context.Background()
	ws, err := cp.Workspaces.Add(ctx, wsPath, "ws")
	if err != nil {
		t.Fatal(err)
	}
	if err := cp.Workspaces.RebuildIndex(ctx, ws); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { cp.Runs.DetachStepRuns(ctx) })
	jobID := indexID(t, st, ws.ID, "lead/flow")
	run, _, err := cp.Runs.CreateAndLaunch(ctx, runs.LaunchOpts{CreateOpts: runs.CreateOpts{
		WorkspaceID: ws.ID, JobID: jobID, JobName: "lead/flow", Kind: runs.KindJob, Runtime: runs.RuntimeSteps, Reason: runs.ReasonManual,
	}})
	if err != nil {
		t.Fatal(err)
	}
	done, err := cp.Runs.WaitFor(ctx, run.ID, waittest.D(10*time.Second))
	if err != nil || done.Status != runs.StatusComplete {
		t.Fatalf("run: %+v %v", done, err)
	}
	rows, err := cp.Runs.RunSteps(ctx, run.ID)
	if err != nil || len(rows) != 1 || rows[0].Status != runs.StepOK || rows[0].ChildRunID == "" {
		t.Fatalf("rows: %+v %v", rows, err)
	}
	child, err := cp.Runs.Get(ctx, rows[0].ChildRunID)
	if err != nil || child.Role != runs.RoleStep || child.ParentRunID != run.ID || child.ParentStepID != "ask" || child.Reason != runs.ReasonStep {
		t.Fatalf("child: %+v %v", child, err)
	}
}

// TestJobStepDaemon proves that the daemon wires a Job step end to end. The
// step queues the called job. The queue starts its run as a run of its own
// job, with the kit of the owner agent of that job, in the chain of the
// workflow run, and with the link to that run. The step takes the outputs of
// the called run.
func TestJobStepDaemon(t *testing.T) {
	dir := t.TempDir()
	home.SetBase(dir)
	t.Setenv("TREBI_HOME", dir)
	t.Setenv("TREBI_FAKE_HARNESS", "1")
	t.Setenv("TREBI_FAKE_HARNESS_CMD", `printf %s "$TREBI_FAKE_PROMPT" > prompt.txt; printf '%s' '{"title":"Disk full on db-1"}' > "$TREBI_FAKE_ANSWER"; echo "$TREBI_RUN_COMPLETE"`)
	t.Cleanup(func() { home.SetBase("") })

	wsPath := filepath.Join(dir, "ws")
	writeFileAt(t, filepath.Join(wsPath, "agents", "lead", "AGENT.md"), "---\ndescription: Test agent.\nharness: fake\n---\n\nLead.\n")
	writeFileAt(t, filepath.Join(wsPath, "agents", "lead", "flow", "JOB.md"), "---\nruntime: steps\nsteps:\n  - {id: pick, job: b/pick, inputs: {count: 3}}\n---\n")
	writeFileAt(t, filepath.Join(wsPath, "agents", "b", "AGENT.md"), "---\ndescription: B.\nharness: fake\nworking_dir: runs\n---\n\nRun.\n")
	writeFileAt(t, filepath.Join(wsPath, "agents", "b", "pick", "JOB.md"),
		"---\ninputs:\n  count: {type: integer}\noutputs: {title: {type: string, required: true}}\n---\n\nPick the worst of {{count}} errors.\n")
	if err := os.MkdirAll(filepath.Join(wsPath, "agents", "b", "runs"), 0o755); err != nil {
		t.Fatal(err)
	}

	st, err := storetest.OpenPath(filepath.Join(dir, "trebi.db"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = st.Close() })
	cp := daemon.New(st, daemon.Options{QueueInterval: 30 * time.Millisecond})
	ctx := context.Background()
	ws, err := cp.Workspaces.Add(ctx, wsPath, "ws")
	if err != nil {
		t.Fatal(err)
	}
	if err := cp.Workspaces.RebuildIndex(ctx, ws); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { cp.Runs.DetachStepRuns(ctx) })
	run, _, err := cp.Runs.CreateAndLaunch(ctx, runs.LaunchOpts{CreateOpts: runs.CreateOpts{
		WorkspaceID: ws.ID, JobID: indexID(t, st, ws.ID, "lead/flow"), JobName: "lead/flow", Kind: runs.KindJob,
		Runtime: runs.RuntimeSteps, Reason: runs.ReasonManual, WorkingDir: wsPath,
	}})
	if err != nil {
		t.Fatal(err)
	}
	runCtx, cancel := context.WithCancel(ctx)
	defer cancel()
	cp.Start(runCtx)
	defer cp.Stop()
	done, err := cp.Runs.WaitFor(ctx, run.ID, waittest.D(20*time.Second))
	if err != nil || done.Status != runs.StatusComplete {
		t.Fatalf("run: %+v %v", done, err)
	}
	rows, err := cp.Runs.RunSteps(ctx, run.ID)
	if err != nil || len(rows) != 1 || rows[0].Status != runs.StepOK || rows[0].EndReason != runs.StepEndExit ||
		rows[0].Outputs["title"] != "Disk full on db-1" || rows[0].ChildQueueID == "" || rows[0].ChildRunID == "" {
		t.Fatalf("rows: %+v %v", rows, err)
	}
	called, err := cp.Runs.Get(ctx, rows[0].ChildRunID)
	if err != nil || called.Role != "" || called.Kind != runs.KindJob || called.Reason != runs.ReasonStep || called.ParentRunID != run.ID ||
		called.ParentStepID != "pick" || called.JobName != "b/pick" || called.JobID != indexID(t, st, ws.ID, "b/pick") ||
		called.TraceID != run.TraceID || called.Harness != "fake" || called.OutputsState != runs.OutputsValid ||
		called.WorkingDir != filepath.Join(wsPath, "agents", "b", "runs") {
		t.Fatalf("the called run: %+v %v", called, err)
	}
	// The prompt of the called job got the input of the step, and the hint
	// names the owner agent of that job.
	prompt, err := os.ReadFile(filepath.Join(wsPath, "agents", "b", "runs", "prompt.txt"))
	if err != nil || !strings.HasPrefix(string(prompt), "Pick the worst of 3 errors.") || !strings.Contains(string(prompt), "This job runs for agent b.") {
		t.Errorf("the prompt of the called run: %q %v", prompt, err)
	}
	// The called run is a turn of the chain of the workflow.
	var depth int
	var path string
	if err := st.DB().QueryRow(`SELECT depth, path_json FROM run_turns WHERE run_id=? AND n=1`, called.ID).Scan(&depth, &path); err != nil {
		t.Fatal(err)
	}
	if depth != 1 || path != `["`+run.JobID+`","`+called.JobID+`"]` {
		t.Fatalf("the turn of the called run: depth %d path %s", depth, path)
	}
	// The queue row names the called run.
	if n := queueCount(t, st, `connector='step' AND run_id='`+called.ID+`' AND result='launched'`); n != 1 {
		t.Fatalf("queue rows of the call: %d, want 1", n)
	}
	if list, err := cp.Runs.List(ctx, runs.ListOpts{Job: called.JobID}); err != nil || len(list) != 1 || list[0].ID != called.ID {
		t.Fatalf("the run list of the called job: %+v %v", list, err)
	}
}

// stopHolders stops the visor sessions under dir when the test ends. A
// stopped daemon leaves its session holders alive on purpose, and a holder
// of a test would otherwise run after the test binary.
func stopHolders(t *testing.T, dir string) {
	t.Helper()
	t.Cleanup(func() {
		ctx, cancel := context.WithTimeout(context.Background(), waittest.D(10*time.Second))
		defer cancel()
		o := agentvisor.Options{Home: filepath.Join(dir, "visor")}
		visor.Configure(&o)
		v, err := agentvisor.New(ctx, o)
		if err != nil {
			t.Errorf("open the visor: %v", err)
			return
		}
		defer func() { _ = v.Close(ctx) }()
		sessions, err := v.Sessions(ctx, agentvisor.Filter{})
		if err != nil {
			t.Errorf("list the visor sessions: %v", err)
			return
		}
		for _, s := range sessions {
			if s.State.Live() {
				if err := v.Stop(ctx, s.ID); err != nil {
					t.Errorf("stop session %s: %v", s.ID, err)
				}
			}
		}
	})
}

func runCount(t *testing.T, st *store.Store, jobID string) int {
	t.Helper()
	var n int
	if err := st.DB().QueryRow(`SELECT COUNT(*) FROM runs WHERE job_id=?`, jobID).Scan(&n); err != nil {
		t.Fatal(err)
	}
	return n
}

// TestImportMemoryLogs moves the Log of each v2 MEMORY.md into notes one
// time: job and agent notes are legacy, assistant notes are for the admins.
func TestImportMemoryLogs(t *testing.T) {
	dir := t.TempDir()
	home.SetBase(dir)
	t.Setenv("TREBI_HOME", dir)
	t.Cleanup(func() { home.SetBase("") })
	const v2 = "<!-- trebi memory v2. Keep these three sections in this order. Do not add other \"## \" headings. -->\n# Memory\n\n## Context\nC.\n\n## Lessons\n\n## Log\n- [2026-09-13 08:00] First.\n- [2026-09-14] Second.\n  More.\n"
	wsPath := filepath.Join(dir, "ws")
	for rel, body := range map[string]string{
		"MEMORY.md":            v2,
		"agents/a/AGENT.md":    "---\ndescription: A.\n---\n\nA.\n",
		"agents/a/MEMORY.md":   v2,
		"agents/a/x/JOB.md":    "---\nharness: fake\n---\n\nX.\n",
		"agents/a/x/MEMORY.md": v2,
	} {
		writeFileAt(t, filepath.Join(wsPath, rel), body)
	}
	st, err := storetest.OpenPath(filepath.Join(dir, "trebi.db"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = st.Close() })
	cp := daemon.New(st, daemon.Options{Shadow: true})
	ctx := context.Background()
	ws, err := cp.Workspaces.Add(ctx, wsPath, "import")
	if err != nil {
		t.Fatal(err)
	}
	jobDir := filepath.Join(wsPath, "agents", "a", "x")

	// A failed write leaves the flag unset.
	if err := os.Chmod(jobDir, 0o555); err != nil {
		t.Fatal(err)
	}
	if err := cp.ImportMemoryLogs(ctx); err == nil {
		t.Fatal("import with a read-only folder passed")
	}
	if err := os.Chmod(jobDir, 0o755); err != nil {
		t.Fatal(err)
	}
	if _, done, _ := st.GetFlag("journal.logs_imported"); done {
		t.Fatal("flag set after a failed file")
	}

	if err := cp.ImportMemoryLogs(ctx); err != nil {
		t.Fatal(err)
	}
	if _, done, _ := st.GetFlag("journal.logs_imported"); !done {
		t.Fatal("flag not set")
	}
	for _, rel := range []string{"MEMORY.md", "agents/a/MEMORY.md", "agents/a/x/MEMORY.md"} {
		data, err := os.ReadFile(filepath.Join(wsPath, rel))
		if err != nil {
			t.Fatal(err)
		}
		if s := string(data); !strings.Contains(s, "trebi memory v3") || strings.Contains(s, "## Log") {
			t.Fatalf("%s not v3:\n%s", rel, s)
		}
	}
	agent, err := cp.Workspaces.JobByName(ctx, ws.ID, "a")
	if err != nil {
		t.Fatal(err)
	}
	jobRow, err := cp.Workspaces.JobByName(ctx, ws.ID, "a/x")
	if err != nil {
		t.Fatal(err)
	}
	count := func(owner, aud string) int {
		var n int
		if err := st.DB().QueryRow(`SELECT COUNT(*) FROM journal WHERE owner_id = ? AND kind = 'note' AND audience_id = ? AND ref LIKE 'legacy:%'`, owner, aud).Scan(&n); err != nil {
			t.Fatal(err)
		}
		return n
	}
	var admins string
	if err := st.DB().QueryRow(`SELECT audience_id FROM journal WHERE owner_id = ?`, ws.ID).Scan(&admins); err != nil {
		t.Fatal(err)
	}
	if admins == "" || admins == "legacy" {
		t.Fatalf("assistant audience = %q", admins)
	}
	if a, j, w := count(agent.ID, "legacy"), count(jobRow.ID, "legacy"), count(ws.ID, admins); a != 2 || j != 2 || w != 2 {
		t.Fatalf("notes agent=%d job=%d assistant=%d, want 2 each", a, j, w)
	}
	var text string
	if err := st.DB().QueryRow(`SELECT text FROM journal WHERE owner_id = ? AND at LIKE '2026-09-14%'`, jobRow.ID).Scan(&text); err != nil || text != "Second.\nMore." {
		t.Fatalf("text = %q, %v", text, err)
	}

	// A second start imports nothing.
	writeFileAt(t, filepath.Join(jobDir, "MEMORY.md"), v2)
	if err := cp.ImportMemoryLogs(ctx); err != nil {
		t.Fatal(err)
	}
	if n := count(jobRow.ID, "legacy"); n != 2 {
		t.Fatalf("second start added notes: %d", n)
	}
}

func TestTemplateUpdateWorker(t *testing.T) {
	gh := ghfake.New()
	t.Cleanup(gh.Close)
	t.Setenv(githublink.EnvAPI, gh.API.URL)
	dir := t.TempDir()
	home.SetBase(dir)
	t.Setenv("TREBI_HOME", dir)
	t.Setenv("HOME", dir)
	t.Cleanup(func() { home.SetBase("") })
	st, err := storetest.OpenPath(filepath.Join(dir, "trebi.db"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = st.Close() })

	files := map[string]ghfake.File{
		"tpl/TEMPLATE.md":         {Body: "---\ntitle: Weekly\n---\n\nPlan the week.\n"},
		"tpl/trebi-template.yaml": {Body: "version: 1.0.0\n"},
	}
	gh.Push("acme/pack", "main", files)
	cp := daemon.New(st, daemon.Options{UpdateCheckInterval: 20 * time.Millisecond})
	ctx, cancel := context.WithCancel(context.Background())
	if _, err := cp.Workspaces.Templates().Import(ctx, templates.ImportOpts{URL: "acme/pack/tpl@main", Scope: templates.SourceGlobal}); err != nil {
		t.Fatal(err)
	}
	files["tpl/trebi-template.yaml"] = ghfake.File{Body: "version: 1.1.0\n"}
	gh.Push("acme/pack", "main", files)

	done := make(chan struct{})
	go func() {
		defer close(done)
		cp.TemplateUpdates(ctx)
	}()
	waittest.Until(t, "the pending update", func() bool {
		row, err := st.TemplateInstall(ctx, "", "tpl")
		return err == nil && row.UpdateVersion == "1.1.0" && row.CheckedAt != ""
	})
	cancel()
	<-done
}
