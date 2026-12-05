package daemon

import (
	"context"
	"os"
	"path/filepath"
	"sync/atomic"
	"testing"

	"github.com/trebi-ai/trebi/internal/connectors/protocol"
	"github.com/trebi-ai/trebi/internal/home"
	"github.com/trebi-ai/trebi/internal/schedule"
	"github.com/trebi-ai/trebi/internal/secrets"
	"github.com/trebi-ai/trebi/internal/storetest"
)

// lockedSource is a connector source. Resolve answers locked while the flag is set.
type lockedSource struct{ locked *atomic.Bool }

func (lockedSource) Sources(context.Context) ([]secrets.Source, error) {
	return []secrets.Source{{ID: "vault", Title: "Vault", Kind: secrets.KindConnector, State: secrets.StateReady}}, nil
}

func (l lockedSource) Resolve(_ context.Context, _ string, refs []string) (map[string]string, []string, error) {
	if l.locked.Load() {
		return nil, nil, protocol.NewError(protocol.CodeAuthRequired, "locked")
	}
	out := map[string]string{}
	for _, r := range refs {
		out[r] = "value"
	}
	return out, nil, nil
}

func (lockedSource) List(context.Context, string, secrets.ItemFilter) (secrets.ItemPage, error) {
	return secrets.ItemPage{}, nil
}

func (lockedSource) Set(context.Context, string, string, string, string, secrets.Secret) (string, error) {
	return "", nil
}
func (lockedSource) Update(context.Context, string, string, secrets.Secret) error { return nil }
func (lockedSource) Delete(context.Context, string, string) error                 { return nil }

// TestFireQueuesWhenLocked: a schedule fire with a locked source ends no
// silent run. The fire waits as a blocked queue row.
func TestFireQueuesWhenLocked(t *testing.T) {
	dir := t.TempDir()
	home.SetBase(dir)
	t.Setenv("TREBI_HOME", dir)
	t.Setenv("TREBI_FAKE_HARNESS", "1")
	t.Cleanup(func() { home.SetBase("") })
	wsPath := filepath.Join(dir, "ws")
	files := map[string]string{
		"agents/a/AGENT.md": "---\ndescription: A.\n---\n\nA.\n",
		"agents/a/x/JOB.md": "---\nharness: fake\nenv:\n  API_TOKEN: secret:TOK\n---\n\nX.\n",
	}
	for rel, body := range files {
		p := filepath.Join(wsPath, rel)
		if err := os.MkdirAll(filepath.Dir(p), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(p, []byte(body), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	st, err := storetest.OpenPath(filepath.Join(dir, "trebi.db"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = st.Close() })
	cp := New(st, Options{Shadow: true})
	src := lockedSource{locked: new(atomic.Bool)}
	cp.Secrets.SetProvider(src)
	ctx := context.Background()
	if err := cp.Secrets.Bind(ctx, "TOK", "vault", "Folder/Item", secrets.Use{Actor: "test"}); err != nil {
		t.Fatal(err)
	}
	src.locked.Store(true)
	ws, err := cp.Workspaces.Add(ctx, wsPath, "fire-locked")
	if err != nil {
		t.Fatal(err)
	}
	row, err := cp.Workspaces.JobByName(ctx, ws.ID, "a/x")
	if err != nil {
		t.Fatal(err)
	}
	cp.fireOne(ctx, schedule.Row{WorkspaceID: ws.ID, JobID: row.ID, JobName: "a/x", Idx: 0, Spec: "@every 1h"})

	var status, reason string
	if err := st.DB().QueryRow(`SELECT status, COALESCE(block_reason,'') FROM event_queue WHERE job_id=?`, row.ID).Scan(&status, &reason); err != nil {
		t.Fatalf("queue row: %v", err)
	}
	if status != "blocked" || reason != "secrets_locked" {
		t.Fatalf("queue row = %s/%s, want blocked/secrets_locked", status, reason)
	}
}

func (lockedSource) SetActions(context.Context, string, map[string]string) error { return nil }
func (lockedSource) SetFolders(context.Context, string, []string) error          { return nil }
