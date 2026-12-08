package daemon_test

import (
	"context"
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/trebi-ai/trebi/internal/alerts"
	"github.com/trebi-ai/trebi/internal/conversations"
	"github.com/trebi-ai/trebi/internal/daemon"
	"github.com/trebi-ai/trebi/internal/dispatch"
	"github.com/trebi-ai/trebi/internal/home"
	"github.com/trebi-ai/trebi/internal/job"
	"github.com/trebi-ai/trebi/internal/pauses"
	"github.com/trebi-ai/trebi/internal/runs"
	"github.com/trebi-ai/trebi/internal/store"
	"github.com/trebi-ai/trebi/internal/storetest"
	"github.com/trebi-ai/trebi/internal/waittest"
	"github.com/trebi-ai/trebi/internal/workspaces"
)

type pauseEnv struct {
	st     *store.Store
	cp     *daemon.ControlPlane
	ws     *workspaces.Workspace
	jobID  string
	jobDir string
}

func (e pauseEnv) count(t *testing.T, q string, args ...any) int {
	t.Helper()
	var n int
	if err := e.st.DB().QueryRow(q, args...).Scan(&n); err != nil {
		t.Fatal(err)
	}
	return n
}

func (e pauseEnv) makeDue(t *testing.T) {
	t.Helper()
	ctx := context.Background()
	j, err := job.ParseFile(filepath.Join(e.jobDir, "JOB.md"))
	if err != nil {
		t.Fatal(err)
	}
	if err := e.cp.Schedule.RecomputeFromJob(ctx, e.ws.ID, j, time.Time{}); err != nil {
		t.Fatal(err)
	}
	past := time.Now().UTC().Add(-time.Minute).Format(time.RFC3339)
	if _, err := e.st.DB().Exec(`UPDATE schedules SET next_due_at=? WHERE job_id=?`, past, e.jobID); err != nil {
		t.Fatal(err)
	}
}

// TestPauseSkipsScheduleFire: a held fire makes no run and counts the skip.
// With missed once, the resume makes the job due, and it runs once.
func TestPauseSkipsScheduleFire(t *testing.T) {
	e := newPauseEnv(t, daemon.Options{})
	ctx := context.Background()
	p, _, err := e.cp.Pauses.Set(ctx, pauses.SetOpts{Scope: pauses.ScopeWorkspace, Target: e.ws.ID, Missed: pauses.MissedOnce})
	if err != nil {
		t.Fatal(err)
	}
	e.makeDue(t)
	e.cp.FireDue(ctx)
	if n := e.count(t, `SELECT COUNT(*) FROM runs WHERE job_id=?`, e.jobID); n != 0 {
		t.Fatalf("runs while paused = %d", n)
	}
	got, err := e.cp.Pauses.Get(ctx, p.ID)
	if err != nil || got.SkippedFires != 1 {
		t.Fatalf("skipped = %+v err=%v", got, err)
	}
	// The job switch is not touched.
	if n := e.count(t, `SELECT COUNT(*) FROM job_index WHERE id=? AND active=1`, e.jobID); n != 1 {
		t.Fatal("pause changed the job switch")
	}
	if _, err := e.cp.Pauses.Resume(ctx, p.ID); err != nil {
		t.Fatal(err)
	}
	e.cp.FireDue(ctx)
	if n := e.count(t, `SELECT COUNT(*) FROM runs WHERE job_id=? AND reason='schedule'`, e.jobID); n != 1 {
		t.Fatalf("runs after resume = %d, want 1", n)
	}
}

// TestPauseSkipDropsMissedFire: with missed skip, the resume does not run
// the job.
func TestPauseSkipDropsMissedFire(t *testing.T) {
	e := newPauseEnv(t, daemon.Options{})
	ctx := context.Background()
	p, _, err := e.cp.Pauses.Set(ctx, pauses.SetOpts{Scope: pauses.ScopeAll})
	if err != nil {
		t.Fatal(err)
	}
	e.makeDue(t)
	e.cp.FireDue(ctx)
	if _, err := e.cp.Pauses.Resume(ctx, p.ID); err != nil {
		t.Fatal(err)
	}
	e.cp.FireDue(ctx)
	if n := e.count(t, `SELECT COUNT(*) FROM runs WHERE job_id=?`, e.jobID); n != 0 {
		t.Fatalf("runs = %d, want 0", n)
	}
}

// TestPauseHoldsQueueRow: an event row waits while paused and runs after
// the resume.
func TestPauseHoldsQueueRow(t *testing.T) {
	e := newPauseEnv(t, daemon.Options{QueueInterval: 50 * time.Millisecond})
	ctx := context.Background()
	p, _, err := e.cp.Pauses.Set(ctx, pauses.SetOpts{Scope: pauses.ScopeHarness, Target: "fake"})
	if err != nil {
		t.Fatal(err)
	}
	item := &dispatch.QueueItem{Connector: "test-src", WorkspaceID: e.ws.ID, JobID: e.jobID, JobName: "ops/tick",
		Kind: runs.KindJob, EventRaw: `{"n":1}`, Status: dispatch.QueuePending}
	if err := dispatch.NewQueue(e.st).Enqueue(ctx, item); err != nil {
		t.Fatal(err)
	}
	runCtx, cancel := context.WithCancel(ctx)
	defer cancel()
	e.cp.Start(runCtx)
	defer e.cp.Stop()
	held := func() bool {
		return e.count(t, `SELECT COUNT(*) FROM event_queue WHERE id=? AND status='pending' AND error_message=?`,
			item.ID, dispatch.DeferPaused) == 1
	}
	waittest.Until(t, "the paused row to be held", held)
	time.Sleep(200 * time.Millisecond)
	if !held() || e.count(t, `SELECT COUNT(*) FROM runs WHERE job_id=?`, e.jobID) != 0 {
		t.Fatal("paused row ran")
	}
	if _, err := e.cp.Pauses.Resume(ctx, p.ID); err != nil {
		t.Fatal(err)
	}
	waittest.Until(t, "the resumed row to be done", func() bool {
		return e.count(t, `SELECT COUNT(*) FROM event_queue WHERE id=? AND status='done'`, item.ID) == 1
	})
}

// TestPauseGateOnLaunch: a launch by a person passes; a launch by a
// trigger is refused.
func TestPauseGateOnLaunch(t *testing.T) {
	e := newPauseEnv(t, daemon.Options{})
	ctx := context.Background()
	if _, _, err := e.cp.Pauses.Set(ctx, pauses.SetOpts{Scope: pauses.ScopeAll}); err != nil {
		t.Fatal(err)
	}
	opts := func(reason runs.RunReason) runs.LaunchOpts {
		return runs.LaunchOpts{CreateOpts: runs.CreateOpts{WorkspaceID: e.ws.ID, JobID: e.jobID, JobName: "ops/tick",
			Kind: runs.KindJob, Harness: "fake", Reason: reason, WorkingDir: e.jobDir}, Prompt: "Tick."}
	}
	if _, _, err := e.cp.Runs.CreateAndLaunch(ctx, opts(runs.ReasonTrigger)); !errors.Is(err, runs.ErrPaused) {
		t.Fatalf("trigger launch: %v", err)
	}
	if _, _, err := e.cp.Runs.CreateAndLaunch(ctx, opts(runs.ReasonManual)); err != nil {
		t.Fatalf("manual launch: %v", err)
	}
}

// TestAutoPauseNearLimit: the pause worker pauses a harness with a window
// at its pause_at percent, and an alert names it.
func TestAutoPauseNearLimit(t *testing.T) {
	e := newPauseEnv(t, daemon.Options{PauseInterval: 50 * time.Millisecond})
	ctx := context.Background()
	reset := time.Now().UTC().Add(2 * time.Hour).Truncate(time.Second).Format(time.RFC3339)
	if _, err := e.st.DB().Exec(`INSERT INTO harness_usage (harness, window_key, scope, minutes, used_percent, resets_at, plan, source, observed_at)
		VALUES ('fake','five_hour','session',300,99.5,?,'max','test',?), ('codex','five_hour','session',300,50,?,'pro','test',?)`,
		reset, time.Now().UTC().Format(time.RFC3339), reset, time.Now().UTC().Format(time.RFC3339)); err != nil {
		t.Fatal(err)
	}
	if _, err := e.st.DB().Exec(`INSERT INTO harness_state (name, limit_exceeded, updated_at) VALUES ('grok', 1, ?)`,
		time.Now().UTC().Format(time.RFC3339)); err != nil {
		t.Fatal(err)
	}
	runCtx, cancel := context.WithCancel(ctx)
	defer cancel()
	e.cp.Start(runCtx)
	defer e.cp.Stop()
	waittest.Until(t, "two limit pauses", func() bool {
		return e.count(t, `SELECT COUNT(*) FROM pauses WHERE source='limit' AND ended_at IS NULL`) == 2
	})
	if n := e.count(t, `SELECT COUNT(*) FROM pauses WHERE target='fake' AND until_at=?`, reset); n != 1 {
		t.Fatalf("fake pause until %s missing", reset)
	}
	if n := e.count(t, `SELECT COUNT(*) FROM pauses WHERE target='codex'`); n != 0 {
		t.Fatal("codex paused below its threshold")
	}
}

const backupJob = "---\nharness: claude\n---\n\nTick.\n"

const backupCfg = "  claude: {enabled: true, backup: codex}\n  codex: {enabled: true}\n"

// limitPause opens a limit pause on a harness, as the pause worker does.
func (e pauseEnv) limitPause(t *testing.T, harness string) pauses.Pause {
	t.Helper()
	until := time.Now().UTC().Add(2 * time.Hour)
	p, _, err := e.cp.Pauses.Set(context.Background(), pauses.SetOpts{Scope: pauses.ScopeHarness, Target: harness,
		Until: &until, Source: pauses.SourceLimit, CreatedBy: pauses.CreatedByTrebi})
	if err != nil {
		t.Fatal(err)
	}
	return p
}

func (e pauseEnv) enqueue(t *testing.T, launch *dispatch.LaunchRequest) *dispatch.QueueItem {
	t.Helper()
	item := &dispatch.QueueItem{Connector: "test-src", WorkspaceID: e.ws.ID, JobID: e.jobID, JobName: "ops/tick",
		Kind: runs.KindJob, EventRaw: `{"n":1}`, Status: dispatch.QueuePending, Launch: launch}
	if err := dispatch.NewQueue(e.st).Enqueue(context.Background(), item); err != nil {
		t.Fatal(err)
	}
	return item
}

func (e pauseEnv) start(t *testing.T) {
	t.Helper()
	runCtx, cancel := context.WithCancel(context.Background())
	t.Cleanup(cancel)
	e.cp.Start(runCtx)
	t.Cleanup(e.cp.Stop)
}

func (e pauseEnv) runOf(t *testing.T, where string) (harness, backupFor string) {
	t.Helper()
	waittest.Until(t, "a run where "+where, func() bool {
		return e.count(t, `SELECT COUNT(*) FROM runs WHERE job_id=? AND `+where, e.jobID) > 0
	})
	err := e.st.DB().QueryRow(`SELECT harness, COALESCE(backup_for,'') FROM runs WHERE job_id=? AND `+where, e.jobID).Scan(&harness, &backupFor)
	if err != nil {
		t.Fatal(err)
	}
	return harness, backupFor
}

// TestDispatchRoutesToBackup: a queue row of a job whose harness has a limit
// pause runs on the backup, and the run names the harness it stands in for.
func TestDispatchRoutesToBackup(t *testing.T) {
	e := newPauseEnvJob(t, daemon.Options{QueueInterval: 50 * time.Millisecond}, backupJob)
	writeTools(t, backupCfg)
	e.limitPause(t, "claude")
	e.enqueue(t, nil)
	e.start(t)
	h, bf := e.runOf(t, "1=1")
	if h != "codex" || bf != "claude" {
		t.Fatalf("harness=%q backup_for=%q", h, bf)
	}
	if n := e.count(t, `SELECT COUNT(*) FROM event_log WHERE topic='harness.backup_used'`); n != 1 {
		t.Fatalf("backup_used events = %d", n)
	}
}

// TestDispatchOptOutHeld: a job with backup false stays on its harness, and
// the limit pause holds the row.
func TestDispatchOptOutHeld(t *testing.T) {
	e := newPauseEnvJob(t, daemon.Options{QueueInterval: 50 * time.Millisecond}, "---\nharness: {name: claude, backup: false}\n---\n\nTick.\n")
	writeTools(t, backupCfg)
	e.limitPause(t, "claude")
	item := e.enqueue(t, nil)
	e.start(t)
	waittest.Until(t, "the row to be held", func() bool {
		return e.count(t, `SELECT COUNT(*) FROM event_queue WHERE id=? AND status='pending' AND error_message=?`,
			item.ID, dispatch.DeferPaused) == 1
	})
	if n := e.count(t, `SELECT COUNT(*) FROM runs WHERE job_id=?`, e.jobID); n != 0 {
		t.Fatalf("runs = %d", n)
	}
}

// TestLaunchDeferredExplicitHarnessNotRouted: a deferred row with no Routed
// flag keeps its harness, and the limit pause holds it.
func TestLaunchDeferredExplicitHarnessNotRouted(t *testing.T) {
	e := newPauseEnvJob(t, daemon.Options{QueueInterval: 50 * time.Millisecond}, backupJob)
	writeTools(t, backupCfg)
	e.limitPause(t, "claude")
	item := e.enqueue(t, &dispatch.LaunchRequest{Reason: string(runs.ReasonTrigger), Harness: "claude"})
	e.start(t)
	waittest.Until(t, "the row to be held", func() bool {
		return e.count(t, `SELECT COUNT(*) FROM event_queue WHERE id=? AND status='pending' AND error_message=?`,
			item.ID, dispatch.DeferPaused) == 1
	})
	if n := e.count(t, `SELECT COUNT(*) FROM runs WHERE job_id=?`, e.jobID); n != 0 {
		t.Fatalf("runs = %d", n)
	}
}

// TestFireRoutesToBackup: a schedule fire of a job near its limit runs on the
// backup.
func TestFireRoutesToBackup(t *testing.T) {
	e := newPauseEnvJob(t, daemon.Options{}, "---\nharness: claude\ntriggers:\n  - every: 1h\n---\n\nTick.\n")
	writeTools(t, backupCfg)
	e.limitPause(t, "claude")
	e.makeDue(t)
	e.cp.FireDue(context.Background())
	h, bf := e.runOf(t, "reason='schedule'")
	if h != "codex" || bf != "claude" {
		t.Fatalf("harness=%q backup_for=%q", h, bf)
	}
}

// TestFireAllLimitedHeld: with the backup limited too, the fire stays on its
// harness and the pause holds it.
func TestFireAllLimitedHeld(t *testing.T) {
	e := newPauseEnvJob(t, daemon.Options{}, "---\nharness: claude\ntriggers:\n  - every: 1h\n---\n\nTick.\n")
	writeTools(t, backupCfg)
	e.limitPause(t, "claude")
	e.limitPause(t, "codex")
	e.makeDue(t)
	e.cp.FireDue(context.Background())
	if n := e.count(t, `SELECT COUNT(*) FROM runs WHERE job_id=?`, e.jobID); n != 0 {
		t.Fatalf("runs = %d", n)
	}
}

// TestAutoPauseBackupPauseAtOff: a harness with a backup pauses at its hard
// limit even when pause_at is off, and it raises no harness_paused alert.
func TestAutoPauseBackupPauseAtOff(t *testing.T) {
	e := newPauseEnvJob(t, daemon.Options{PauseInterval: 50 * time.Millisecond}, backupJob)
	writeTools(t, "  claude: {enabled: true, backup: codex, pause_at: off}\n  codex: {enabled: true}\n  grok: {enabled: true, pause_at: off}\n")
	if _, err := e.st.DB().Exec(`INSERT INTO harness_state (name, limit_exceeded, updated_at) VALUES ('claude', 1, ?), ('grok', 1, ?)`,
		time.Now().UTC().Format(time.RFC3339), time.Now().UTC().Format(time.RFC3339)); err != nil {
		t.Fatal(err)
	}
	e.start(t)
	waittest.Until(t, "the claude limit pause", func() bool {
		return e.count(t, `SELECT COUNT(*) FROM pauses WHERE source='limit' AND target='claude' AND ended_at IS NULL`) == 1
	})
	time.Sleep(200 * time.Millisecond)
	if n := e.count(t, `SELECT COUNT(*) FROM pauses WHERE target='grok'`); n != 0 {
		t.Fatal("grok paused with pause_at off and no backup")
	}
	if n := e.count(t, `SELECT COUNT(*) FROM inbox_items WHERE alert_kind='harness_paused'`); n != 0 {
		t.Fatalf("harness_paused alerts = %d", n)
	}
}

// TestPauseEndedResolvesBackupAlert: the end of a limit pause closes the
// backup alert.
func TestPauseEndedResolvesBackupAlert(t *testing.T) {
	e := newPauseEnvJob(t, daemon.Options{}, backupJob)
	writeTools(t, backupCfg)
	ctx := context.Background()
	p := e.limitPause(t, "claude")
	if _, err := e.cp.Alerts.Raise(ctx, alerts.RaiseOpts{Kind: alerts.KindHarnessBackup, Harness: "claude", PauseID: p.ID, Body: "x"}); err != nil {
		t.Fatal(err)
	}
	if _, err := e.cp.Pauses.Resume(ctx, p.ID); err != nil {
		t.Fatal(err)
	}
	e.cp.PauseEnded(ctx, p)
	if n := e.count(t, `SELECT COUNT(*) FROM inbox_items WHERE alert_kind='harness_backup' AND done_at IS NULL`); n != 0 {
		t.Fatalf("open backup alerts = %d", n)
	}
}

// limitedRun makes an ended run of the job that a limit stopped, on claude.
func (e pauseEnv) limitedRun(t *testing.T) *runs.Run {
	t.Helper()
	ctx := context.Background()
	r, err := e.cp.Runs.Create(ctx, runs.CreateOpts{WorkspaceID: e.ws.ID, JobID: e.jobID, JobName: "ops/tick",
		Kind: runs.KindJob, Harness: "claude", Reason: runs.ReasonTrigger, WorkingDir: e.jobDir})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := e.st.DB().Exec(`UPDATE runs SET status='failed', end_reason='limit', ended_at=? WHERE id=?`,
		time.Now().UTC().Format(time.RFC3339), r.ID); err != nil {
		t.Fatal(err)
	}
	return r
}

// TestRunLimitedRerunsOnBackup: the hook queues a launch that routes to the
// backup and links the new run to the stopped one.
func TestRunLimitedRerunsOnBackup(t *testing.T) {
	e := newPauseEnvJob(t, daemon.Options{QueueInterval: 50 * time.Millisecond}, backupJob)
	writeTools(t, backupCfg)
	e.limitPause(t, "claude")
	r := e.limitedRun(t)
	e.cp.RunLimited(context.Background(), r)
	e.start(t)
	h, bf := e.runOf(t, "previous_run_id='"+r.ID+"'")
	if h != "codex" || bf != "claude" {
		t.Fatalf("harness=%q backup_for=%q", h, bf)
	}
}

// TestRunLimitedKeepsChat: the rerun keeps the conversation of the stopped
// run, so its reply reaches the channel, and it gets the latest message, not
// the message of the first turn.
func TestRunLimitedKeepsChat(t *testing.T) {
	e := newPauseEnvJob(t, daemon.Options{}, backupJob)
	writeTools(t, backupCfg)
	e.limitPause(t, "claude")
	ctx := context.Background()
	conv, err := e.cp.Conversations.Create(ctx, conversations.CreateOpts{Workspace: e.ws.ID, OriginChannel: "whatsapp"})
	if err != nil {
		t.Fatal(err)
	}
	addr := conversations.Address{Connector: "whatsapp", Room: "g1"}
	for _, text := range []string{"first question", "follow-up question"} {
		if _, _, err := e.cp.Conversations.AppendUser(ctx, conv.ID, conversations.UserTurn{Text: text, Address: addr}); err != nil {
			t.Fatal(err)
		}
	}
	r, err := e.cp.Runs.Create(ctx, runs.CreateOpts{WorkspaceID: e.ws.ID, JobID: e.jobID, JobName: "ops/tick",
		Kind: runs.KindJob, Harness: "claude", Reason: runs.ReasonTrigger, WorkingDir: e.jobDir,
		ConversationID: conv.ID, ConversationKey: conv.Key,
		Trigger: &runs.TriggerCapture{EventID: "ev1", Vars: map[string]string{"text": "first question"}}})
	if err != nil {
		t.Fatal(err)
	}
	e.cp.RunLimited(ctx, r)
	var raw string
	if err := e.st.DB().QueryRow(`SELECT launch_json FROM event_queue`).Scan(&raw); err != nil {
		t.Fatal(err)
	}
	var lr dispatch.LaunchRequest
	if err := json.Unmarshal([]byte(raw), &lr); err != nil {
		t.Fatal(err)
	}
	if lr.ConversationID != conv.ID {
		t.Fatalf("conversation_id = %q, want %q", lr.ConversationID, conv.ID)
	}
	if !strings.HasSuffix(lr.Prompt, "Latest message: follow-up question") {
		t.Fatalf("prompt = %q", lr.Prompt)
	}
}

// TestRunLimitedOptOut: a job with backup false makes no rerun.
func TestRunLimitedOptOut(t *testing.T) {
	e := newPauseEnvJob(t, daemon.Options{}, "---\nharness: {name: claude, backup: false}\n---\n\nTick.\n")
	writeTools(t, backupCfg)
	e.limitPause(t, "claude")
	e.cp.RunLimited(context.Background(), e.limitedRun(t))
	if n := e.count(t, `SELECT COUNT(*) FROM event_queue`); n != 0 {
		t.Fatalf("queue rows = %d", n)
	}
}

// TestRunLimitedHopCap: a chain of reruns that ran on backups stops at the
// length of the backup chain.
func TestRunLimitedHopCap(t *testing.T) {
	e := newPauseEnvJob(t, daemon.Options{}, backupJob)
	writeTools(t, backupCfg)
	e.limitPause(t, "claude")
	ctx := context.Background()
	prev := e.limitedRun(t)
	for range 2 {
		r, err := e.cp.Runs.Create(ctx, runs.CreateOpts{WorkspaceID: e.ws.ID, JobID: e.jobID, JobName: "ops/tick",
			Kind: runs.KindJob, Harness: "codex", BackupFor: "claude", PreviousRunID: prev.ID, Reason: runs.ReasonTrigger, WorkingDir: e.jobDir})
		if err != nil {
			t.Fatal(err)
		}
		prev = r
	}
	e.cp.RunLimited(ctx, prev)
	if n := e.count(t, `SELECT COUNT(*) FROM event_queue`); n != 0 {
		t.Fatalf("queue rows = %d", n)
	}
}

func newPauseEnv(t *testing.T, opts daemon.Options) pauseEnv {
	t.Helper()
	return newPauseEnvJob(t, opts, "---\nharness: fake\ntriggers:\n  - every: 1h\n---\n\nTick.\n")
}

func newPauseEnvJob(t *testing.T, opts daemon.Options, jobMD string) pauseEnv {
	t.Helper()
	dir := t.TempDir()
	home.SetBase(dir)
	t.Setenv("TREBI_HOME", dir)
	t.Setenv("TREBI_FAKE_HARNESS", "1")
	t.Cleanup(func() { home.SetBase("") })
	wsPath := filepath.Join(dir, "ws")
	jobDir := opsJobDir(t, wsPath, "tick")
	writeFileAt(t, filepath.Join(jobDir, "JOB.md"), jobMD)
	st, err := storetest.OpenPath(filepath.Join(dir, "trebi.db"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = st.Close() }) // test cleanup
	cp := daemon.New(st, opts)
	ctx := context.Background()
	ws, err := cp.Workspaces.Add(ctx, wsPath, "pause-ws")
	if err != nil {
		t.Fatal(err)
	}
	if err := cp.Workspaces.RebuildIndex(ctx, ws); err != nil {
		t.Fatal(err)
	}
	return pauseEnv{st: st, cp: cp, ws: ws, jobID: indexID(t, st, ws.ID, "ops/tick"), jobDir: jobDir}
}

// writeTools writes a config.yaml with the given tools entries.
func writeTools(t *testing.T, tools string) {
	t.Helper()
	if err := os.WriteFile(filepath.Join(os.Getenv("TREBI_HOME"), "config.yaml"), []byte("tools:\n"+tools), 0o644); err != nil {
		t.Fatal(err)
	}
}

// lowRead stores a read of harness below its pause percent, observed after
// the start of a pause.
func (e pauseEnv) lowRead(t *testing.T, harness string) {
	t.Helper()
	at := time.Now().UTC().Add(time.Second).Format(time.RFC3339)
	if _, err := e.st.DB().Exec(`INSERT INTO harness_usage (harness, window_key, scope, minutes, used_percent, below_percent, plan, source, observed_at)
		VALUES (?,'five_hour','',300,0,90,'max','probe',?), (?,'weekly','',10080,12,0,'max','probe',?)`, harness, at, harness, at); err != nil {
		t.Fatal(err)
	}
}

// TestAutoPauseEndsOnRead: the pause worker ends a limit pause when a read
// after its start is below the pause percent, and raises pause_ended.
func TestAutoPauseEndsOnRead(t *testing.T) {
	e := newPauseEnvJob(t, daemon.Options{PauseInterval: 50 * time.Millisecond}, backupJob)
	writeTools(t, "  claude: {enabled: true}\n")
	p := e.limitPause(t, "claude")
	e.lowRead(t, "claude")
	e.start(t)
	waittest.Until(t, "the pause to end by a read", func() bool {
		return e.count(t, `SELECT COUNT(*) FROM pauses WHERE id=? AND ended_by='read'`, p.ID) == 1
	})
	waittest.Until(t, "the pause_ended alert", func() bool {
		return e.count(t, `SELECT COUNT(*) FROM inbox_items WHERE alert_kind='pause_ended'`) == 1
	})
	if n := e.count(t, `SELECT COUNT(*) FROM pauses WHERE target='claude' AND ended_at IS NULL`); n != 0 {
		t.Fatalf("open claude pauses = %d", n)
	}
}

// TestLimitsReadHook: a read through the hook ends the pause at once and
// releases the held queue row.
func TestLimitsReadHook(t *testing.T) {
	e := newPauseEnvJob(t, daemon.Options{}, "---\nharness: {name: claude, backup: false}\n---\n\nTick.\n")
	writeTools(t, "  claude: {enabled: true}\n")
	ctx := context.Background()
	p := e.limitPause(t, "claude")
	if e.cp.LimitsRead(ctx, "claude") {
		t.Fatal("ended with no read")
	}
	item := e.enqueue(t, nil)
	if _, err := e.st.DB().Exec(`UPDATE event_queue SET error_message=?, next_attempt_at=? WHERE id=?`, dispatch.DeferPaused,
		time.Now().UTC().Add(time.Hour).Format(time.RFC3339), item.ID); err != nil {
		t.Fatal(err)
	}
	e.lowRead(t, "claude")
	if !e.cp.LimitsRead(ctx, "claude") {
		t.Fatal("the read did not end the pause")
	}
	if n := e.count(t, `SELECT COUNT(*) FROM pauses WHERE id=? AND ended_by='read'`, p.ID); n != 1 {
		t.Fatal("pause not ended by read")
	}
	if n := e.count(t, `SELECT COUNT(*) FROM event_queue WHERE id=? AND next_attempt_at IS NOT NULL`, item.ID); n != 0 {
		t.Fatal("queue row still held")
	}
}
