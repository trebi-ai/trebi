package daemon

import (
	"log/slog"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/trebi-ai/trebi/internal/storetest"
	"github.com/trebi-ai/trebi/internal/workspaces"
)

// TestWatchTemplateEditReachesJob proves that a template folder change adds
// the new template job to a linked agent and unlinks a dropped job.
func TestWatchTemplateEditReachesJob(t *testing.T) {
	ctx := t.Context()
	st, err := storetest.OpenPath(filepath.Join(t.TempDir(), "d.db"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = st.Close() })
	ws := workspaces.New(st)
	root := t.TempDir()
	write := func(rel, text string) {
		t.Helper()
		p := filepath.Join(root, filepath.FromSlash(rel))
		if err := os.MkdirAll(filepath.Dir(p), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(p, []byte(text), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	write("templates/t/TEMPLATE.md", "---\ntitle: T\n---\n\nYou are {{agent_title}}.\n")
	write("templates/t/jobs/j/JOB.md", "---\ntitle: J\n---\n\nStep one.\n")
	w, err := ws.Add(ctx, root, "w")
	if err != nil {
		t.Fatal(err)
	}
	if _, err := ws.LinkAgent(ctx, workspaces.LinkOpts{WorkspaceID: w.ID, Agent: "a", Ref: "t", Description: "Agent."}); err != nil {
		t.Fatal(err)
	}
	cp := &ControlPlane{Workspaces: ws, log: slog.Default()}
	sync := func(rel string) {
		t.Helper()
		tg, ok := cp.templateTarget(ctx, filepath.Join(root, filepath.FromSlash(rel)))
		if !ok {
			t.Fatalf("no template target for %s", rel)
		}
		cp.syncTemplate(ctx, tg)
	}
	write("templates/t/jobs/k/JOB.md", "---\ntitle: K\n---\n\nNew job.\n")
	sync("templates/t/jobs/k/JOB.md")
	if _, err := os.Stat(filepath.Join(root, "agents", "a", "k", "JOB.md")); err != nil {
		t.Fatalf("the new template job did not reach the agent: %v", err)
	}
	if err := os.RemoveAll(filepath.Join(root, "templates", "t", "jobs", "j")); err != nil {
		t.Fatal(err)
	}
	sync("templates/t/jobs/j/JOB.md")
	got, err := os.ReadFile(filepath.Join(root, "agents", "a", "j", "JOB.md"))
	if err != nil || !strings.Contains(string(got), "unlinked_from:") || !strings.Contains(string(got), "Step one.") {
		t.Fatalf("the dropped job is not an own copy: %v %q", err, got)
	}
}
