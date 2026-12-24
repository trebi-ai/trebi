package assistant_test

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"testing"

	"github.com/trebi-ai/trebi/internal/assistant"
	"github.com/trebi-ai/trebi/internal/storetest"
	"github.com/trebi-ai/trebi/internal/workspaces"
)

func TestSettingsMergeOrder(t *testing.T) {
	env := newEnv(t, assistant.ResolverTiming{})
	ctx := context.Background()
	wsID := env.workspaceID(t)

	eff, err := env.resolver.Effective(ctx, wsID)
	if err != nil {
		t.Fatal(err)
	}
	if eff.Source["harness"] != "workspace" {
		t.Fatalf("pinned harness source %q", eff.Source["harness"])
	}
	if eff.Mode != "auto_edit" {
		t.Fatalf("default mode %q", eff.Mode)
	}
	if eff.Name != "sling" {
		t.Fatalf("workspace name fill %q", eff.Name)
	}
	model := "claude-sonnet-5"
	ov := wireOverride("fake")
	ov.Model = &model
	if _, err := env.ws.SetAssistantOverride(ctx, wsID, ov, ""); err != nil {
		t.Fatal(err)
	}
	eff, err = env.resolver.Effective(ctx, wsID)
	if err != nil {
		t.Fatal(err)
	}
	if eff.Model != model || eff.Source["model"] != "workspace" {
		t.Fatalf("model merge %+v", eff.Source)
	}

	// An empty skills list is a real override: no skills.
	empty := []string{}
	ov.Skills = &empty
	if _, err := env.ws.SetAssistantOverride(ctx, wsID, ov, ""); err != nil {
		t.Fatal(err)
	}
	eff, err = env.resolver.Effective(ctx, wsID)
	if err != nil {
		t.Fatal(err)
	}
	if len(eff.Skills) != 0 {
		t.Fatalf("empty skills must stay empty, got %v", eff.Skills)
	}
	if eff.Source["skills"] != "workspace" {
		t.Fatalf("skills source %q", eff.Source["skills"])
	}
}

func TestWorkspaceOverrideIfMatchConflict(t *testing.T) {
	st, err := storetest.OpenPath(filepath.Join(t.TempDir(), "s.db"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = st.Close() })
	root := t.TempDir()
	wsSvc := workspaces.New(st).WithRoot(root)
	dir := filepath.Join(root, "alpha")
	if err := os.MkdirAll(dir, 0o755); err != nil {
		t.Fatal(err)
	}
	ws, err := wsSvc.Add(context.Background(), dir, "alpha")
	if err != nil {
		t.Fatal(err)
	}
	ctx := context.Background()

	// Hash of the fresh file.
	_, hash, err := wsSvc.AssistantOverride(ctx, ws.ID)
	if err != nil {
		t.Fatal(err)
	}
	name := "ellis"
	ov := assistant.Override{Name: &name}
	newHash, err := wsSvc.SetAssistantOverride(ctx, ws.ID, ov, hash)
	if err != nil {
		t.Fatal(err)
	}
	if newHash == hash {
		t.Fatal("hash must move on write")
	}
	if _, err := wsSvc.SetAssistantOverride(ctx, ws.ID, ov, hash); !errors.Is(err, workspaces.ErrPrecondition) {
		t.Fatalf("stale write: %v", err)
	}
	got, gotHash, err := wsSvc.AssistantOverride(ctx, ws.ID)
	if err != nil || got.Name == nil || *got.Name != "ellis" || gotHash != newHash {
		t.Fatalf("readback %+v %q %v", got, gotHash, err)
	}
}
