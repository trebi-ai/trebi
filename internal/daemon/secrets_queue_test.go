package daemon_test

import (
	"context"
	"os"
	"path/filepath"
	"sync"
	"testing"
	"time"

	"github.com/trebi-ai/trebi/internal/connectors/protocol"
	"github.com/trebi-ai/trebi/internal/daemon"
	"github.com/trebi-ai/trebi/internal/dispatch"
	"github.com/trebi-ai/trebi/internal/home"
	"github.com/trebi-ai/trebi/internal/secrets"
	"github.com/trebi-ai/trebi/internal/secretsvc"
	"github.com/trebi-ai/trebi/internal/store"
	"github.com/trebi-ai/trebi/internal/storetest"
	"github.com/trebi-ai/trebi/internal/waittest"
)

// lockableVault is a connector source that a test locks and unlocks.
type lockableVault struct {
	mu     sync.Mutex
	locked bool
}

func (v *lockableVault) Sources(context.Context) ([]secrets.Source, error) {
	state := secrets.StateReady
	if v.isLocked() {
		state = secrets.StateLocked
	}
	return []secrets.Source{{ID: "vault", Title: "Vault", Kind: secrets.KindConnector, State: state, CacheSeconds: 0}}, nil
}

func (v *lockableVault) Resolve(_ context.Context, _ string, refs []string) (map[string]string, []string, error) {
	if v.isLocked() {
		return nil, nil, protocol.NewError(protocol.CodeAuthRequired, "locked")
	}
	out := map[string]string{}
	for _, r := range refs {
		out[r] = "value"
	}
	return out, nil, nil
}

func (*lockableVault) List(context.Context, string, secrets.ItemFilter) (secrets.ItemPage, error) {
	return secrets.ItemPage{}, nil
}

func (*lockableVault) Set(context.Context, string, string, string, string, secrets.Secret) (string, error) {
	return "", nil
}

func (*lockableVault) Update(context.Context, string, string, secrets.Secret) error { return nil }

func (*lockableVault) Delete(context.Context, string, string) error { return nil }

func TestQueueBlocksOnLockedSource(t *testing.T) {
	cp, st, _, wsID, jobID := secretsStack(t)
	ctx := context.Background()
	item := &dispatch.QueueItem{
		Connector: "x", WorkspaceID: wsID, JobID: jobID, JobName: "ops/vaulted",
		Status: dispatch.QueuePending, EventRaw: `{}`,
	}
	if err := dispatch.NewQueue(st).Enqueue(ctx, item); err != nil {
		t.Fatal(err)
	}
	runCtx, cancel := context.WithCancel(ctx)
	defer cancel()
	cp.Start(runCtx)
	defer cp.Stop()

	var status, br string
	waittest.UntilWake(quietT{t}, st.BusWake, "the item to be blocked", func() bool {
		_ = st.DB().QueryRow(`SELECT status, COALESCE(block_reason,'') FROM event_queue WHERE id=?`, item.ID).Scan(&status, &br)
		return status == "blocked"
	})
	if br != string(dispatch.BlockSecretsLocked) {
		t.Fatalf("block_reason=%s, want secrets_locked", br)
	}
	var end string
	if err := st.DB().QueryRow(`SELECT end_reason FROM runs WHERE job_id=? ORDER BY started_at DESC LIMIT 1`, jobID).Scan(&end); err != nil {
		t.Fatal(err)
	}
	if end != "secrets_locked" {
		t.Fatalf("end_reason=%s, want secrets_locked", end)
	}
}

func TestReleaseOnUnlock(t *testing.T) {
	cp, st, vault, wsID, jobID := secretsStack(t)
	ctx := context.Background()
	item := &dispatch.QueueItem{
		Connector: "x", WorkspaceID: wsID, JobID: jobID, JobName: "ops/vaulted",
		Status: dispatch.QueuePending, EventRaw: `{}`,
	}
	if err := dispatch.NewQueue(st).Enqueue(ctx, item); err != nil {
		t.Fatal(err)
	}
	runCtx, cancel := context.WithCancel(ctx)
	defer cancel()
	cp.Start(runCtx)
	defer cp.Stop()

	var status string
	waittest.UntilWake(quietT{t}, st.BusWake, "the item to be blocked", func() bool {
		_ = st.DB().QueryRow(`SELECT status FROM event_queue WHERE id=?`, item.ID).Scan(&status)
		return status == "blocked"
	})
	vault.setLocked(false)
	waittest.UntilWake(quietT{t}, st.BusWake, "a run to start after the unlock", func() bool {
		var n int
		_ = st.DB().QueryRow(`SELECT COUNT(*) FROM runs WHERE job_id=? AND COALESCE(end_reason,'') != 'secrets_locked'`, jobID).Scan(&n)
		return n > 0
	})
	var live string
	if err := st.DB().QueryRow(`SELECT id FROM runs WHERE job_id=? AND COALESCE(end_reason,'') != 'secrets_locked'`, jobID).Scan(&live); err == nil {
		_ = cp.Runs.Kill(ctx, live)
	}
}

func TestExecPassesNamesTheJobDeclares(t *testing.T) {
	cp, _, vault, _, jobID := secretsStack(t)
	ctx := context.Background()
	vault.setLocked(false)
	by := secretsvc.Actor{Kind: "agent", RunID: "run1", JobID: jobID}
	x, err := cp.Secrets.Exec(ctx, by, secretsvc.ExecIn{Names: map[string]string{"A": "TOK"}})
	if err != nil || x.Outcome.State != secrets.OutcomeAllowed || x.Env["A"] != "value" {
		t.Fatalf("declared: %+v %v", x, err)
	}
	// A name outside the job follows the state of the action. No Inbox is
	// wired here, so the request cannot open.
	if _, err := cp.Secrets.Exec(ctx, by, secretsvc.ExecIn{Names: map[string]string{"A": "TOK", "B": "OTHER"}}); err == nil {
		t.Fatal("an undeclared name passed without a request")
	}
}

// secretsStack builds a daemon whose job reads secret:TOK from a locked source.
func secretsStack(t *testing.T) (*daemon.ControlPlane, *store.Store, *lockableVault, string, string) {
	t.Helper()
	dir := t.TempDir()
	home.SetBase(dir)
	t.Setenv("TREBI_HOME", dir)
	t.Setenv("TREBI_FAKE_HARNESS", "1")
	t.Cleanup(func() { home.SetBase("") })

	wsPath := filepath.Join(dir, "ws")
	jobDir := opsJobDir(t, wsPath, "vaulted")
	if err := os.MkdirAll(jobDir, 0o755); err != nil {
		t.Fatal(err)
	}
	md := "---\nharness: fake\nenv:\n  API_TOKEN: secret:TOK\n---\n\nUse the token.\n"
	if err := os.WriteFile(filepath.Join(jobDir, "JOB.md"), []byte(md), 0o644); err != nil {
		t.Fatal(err)
	}
	st, err := storetest.OpenPath(filepath.Join(dir, "trebi.db"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = st.Close() })

	cp := daemon.New(st, daemon.Options{QueueInterval: 50 * time.Millisecond})
	vault := &lockableVault{}
	cp.Secrets.SetProvider(vault)
	ctx := context.Background()
	if err := cp.Secrets.Bind(ctx, "TOK", "vault", "Folder/Item", secrets.Use{Actor: "test"}); err != nil {
		t.Fatal(err)
	}
	vault.setLocked(true)
	ws, err := cp.Workspaces.Add(ctx, wsPath, "vault-ws")
	if err != nil {
		t.Fatal(err)
	}
	_ = cp.Workspaces.RebuildIndex(ctx, ws)
	return cp, st, vault, ws.ID, indexID(t, st, ws.ID, "ops/vaulted")
}

func (*lockableVault) SetActions(context.Context, string, map[string]string) error { return nil }

func (*lockableVault) SetFolders(context.Context, string, []string) error { return nil }

func (v *lockableVault) isLocked() bool {
	v.mu.Lock()
	defer v.mu.Unlock()
	return v.locked
}

func (v *lockableVault) setLocked(b bool) {
	v.mu.Lock()
	v.locked = b
	v.mu.Unlock()
}
