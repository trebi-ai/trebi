package api_test

import (
	"context"
	"net/http"
	"os"
	"path/filepath"
	"sync/atomic"
	"testing"

	"github.com/trebi-ai/trebi/internal/connectors/protocol"
	"github.com/trebi-ai/trebi/internal/secrets"
	"github.com/trebi-ai/trebi/internal/secretsvc"
)

// lockedVault is a connector source. After lock(), Resolve answers locked.
type lockedVault struct{ locked *atomic.Bool }

func (lockedVault) Sources(context.Context) ([]secrets.Source, error) {
	return []secrets.Source{{ID: "vault", Title: "Vault", Kind: secrets.KindConnector, State: secrets.StateReady, CacheSeconds: 60}}, nil
}

func (v lockedVault) Resolve(_ context.Context, _ string, refs []string) (map[string]string, []string, error) {
	if v.locked.Load() {
		return nil, nil, protocol.NewError(protocol.CodeAuthRequired, "locked")
	}
	out := map[string]string{}
	for _, r := range refs {
		out[r] = "value"
	}
	return out, nil, nil
}

func (lockedVault) List(context.Context, string, secrets.ItemFilter) (secrets.ItemPage, error) {
	return secrets.ItemPage{}, nil
}

func (lockedVault) Set(context.Context, string, string, string, string, secrets.Secret) (string, error) {
	return "", nil
}
func (lockedVault) SetActions(context.Context, string, map[string]string) error  { return nil }
func (lockedVault) SetFolders(context.Context, string, []string) error           { return nil }
func (lockedVault) Update(context.Context, string, string, secrets.Secret) error { return nil }
func (lockedVault) Delete(context.Context, string, string) error                 { return nil }

func TestLaunchSourceLocked409(t *testing.T) {
	srv, base, dir := startAPI(t)
	st := mustOpenStore(t, filepath.Join(dir, "trebi.db"))
	vault := lockedVault{locked: new(atomic.Bool)}
	sec := secretsvc.New(st, secrets.HomeDir(), vault, nil)
	if err := sec.Bind(context.Background(), "TOK", "vault", "Folder/Item", secrets.Use{Actor: "test"}); err != nil {
		t.Fatal(err)
	}
	vault.locked.Store(true)
	srv.BindSecrets(sec)

	wsDir := t.TempDir()
	writeJobFile(t, wsDir, "ops/j")
	agent := filepath.Join(wsDir, "agents", "ops", "AGENT.md")
	if err := os.WriteFile(agent, []byte("---\ndescription: Test agent.\nharness: fake\nkit:\n  env:\n    API_TOKEN: secret:TOK\n---\n\nRun.\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	wsID := addWorkspace(t, base, wsDir, "locked-ws")

	code, body, _ := doJSON(t, "POST", base+"/v1/runs", map[string]any{"workspace": wsID, "job": "ops/j"})
	if code != http.StatusConflict || errCode(body) != "source_locked" {
		t.Fatalf("create: %d %v, want 409 source_locked", code, body)
	}
	details, _ := body["error"].(map[string]any)["details"].(map[string]any)
	if srcs, _ := details["sources"].([]any); len(srcs) != 1 || srcs[0] != "vault" {
		t.Fatalf("details: %v", details)
	}
}
