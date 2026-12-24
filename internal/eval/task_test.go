package eval

import (
	"os"
	"path/filepath"
	"testing"
)

func TestLoadTaskAndPlaceholders(t *testing.T) {
	t.Parallel()
	dir := t.TempDir()
	path := filepath.Join(dir, "t.yaml")
	body := []byte(`id: demo
title: Demo
tier: onboarding
clients: [codex]
prompt: |
  hello
checks:
  - name: workspace exists
    cmd: trebi workspace list --json
    jq: '[.workspaces[].name] | index("ops") != null'
  - name: out
    file_exists: "{workspace}/hello/out.txt"
`)
	if err := os.WriteFile(path, body, 0o644); err != nil {
		t.Fatal(err)
	}
	task, err := LoadTask(path, dir)
	if err != nil {
		t.Fatal(err)
	}
	if task.Trials != defaultTrials || task.ServerHarness != defaultHarness {
		t.Fatalf("defaults: %+v", task)
	}
	if len(task.Surfaces) != 1 || task.Surfaces[0] != surfaceCLI {
		t.Fatalf("surfaces default: %v", task.Surfaces)
	}
	p := Placeholders{Workspace: "/ws/ops"}
	got := p.Expand(task.Checks[1].FileExists)
	if got != "/ws/ops/hello/out.txt" {
		t.Fatalf("expand %s", got)
	}
}
