package toolbed

import (
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"

	atb "github.com/trebi-ai/agent-toolbed"

	"github.com/trebi-ai/trebi/internal/store"
	"github.com/trebi-ai/trebi/internal/storetest"
)

func TestServiceInstructionScan(t *testing.T) {
	svc, st := instructionService(t)
	ctx := t.Context()
	root := t.TempDir()
	claude := filepath.Join(root, "CLAUDE.md")
	old := "# Rules\nOnly for Claude.\n"
	writeFile(t, filepath.Join(root, "AGENTS.md"), "# Rules\n")
	writeFile(t, claude, old)
	writeFile(t, filepath.Join(root, "docs", "GEMINI.md"), "# For Gemini.\n")
	writeFile(t, filepath.Join(root, "sub", "AGENTS.md"), "# Sub\n")
	writeFile(t, filepath.Join(root, "sub", "CLAUDE.md"), "@AGENTS.md\n")

	scan, err := svc.ScanInstructions(ctx, InstructionScanOpts{Root: root})
	if err != nil || scan.Root != root || len(scan.Fixed) != 0 || len(scan.Files) != 3 ||
		scan.Files[0].Path != "CLAUDE.md" || scan.Files[0].State != atb.RepoInstructionDiffers || scan.Files[0].Extra != 1 ||
		scan.Files[1].State != atb.RepoInstructionAlone || scan.Files[2].State != atb.RepoInstructionStub {
		t.Fatalf("scan = %+v, %v", scan, err)
	}

	// With fix and no confirm, the dry run is the plan and writes nothing.
	var confirm *ConfirmRequiredError
	_, err = svc.ScanInstructions(ctx, InstructionScanOpts{Root: root, Fix: true})
	if !errors.As(err, &confirm) || !errors.Is(err, ErrConfirmRequired) ||
		!strings.Contains(confirm.Error(), "replaces 1 instruction file below "+root) {
		t.Fatalf("fix with no confirm: %v", err)
	}
	plan, ok := confirm.Plan.(atb.InstructionScan)
	if !ok || len(plan.Fixed) != 1 || plan.Fixed[0].Path != claude || plan.Fixed[0].Backup != "" || readFile(t, claude) != old {
		t.Fatalf("plan = %+v", confirm.Plan)
	}
	if evs, err := st.ListBus(ctx, 0, []string{"tool.updated"}, 10); err != nil || len(evs) != 0 {
		t.Fatalf("a dry run emitted tool.updated: %+v %v", evs, err)
	}

	// With confirm, the fix writes the stub and keeps a backup.
	scan, err = svc.ScanInstructions(ctx, InstructionScanOpts{Root: root, Fix: true, Confirm: true})
	if err != nil || len(scan.Fixed) != 1 || scan.Fixed[0].Backup == "" ||
		readFile(t, claude) != "@AGENTS.md\n" || readFile(t, scan.Fixed[0].Backup) != old {
		t.Fatalf("fix = %+v, %v", scan, err)
	}
	if evs, err := st.ListBus(ctx, 0, []string{"tool.updated"}, 10); err != nil || len(evs) != 1 {
		t.Fatalf("tool.updated after the fix: %+v %v", evs, err)
	}
	for root, want := range map[string]error{"": ErrInvalid, "relative": ErrInvalid, filepath.Join(claude, "..", "nope"): ErrNotFound} {
		if _, err = svc.ScanInstructions(ctx, InstructionScanOpts{Root: root}); !errors.Is(err, want) {
			t.Errorf("root %q: err = %v, want %v", root, err, want)
		}
	}
}

func TestPlanAsker(t *testing.T) {
	t.Parallel()
	plan := atb.Question{Kind: atb.AskApplyPlan}
	if ok, err := (planAsker{yes: true}).Confirm(t.Context(), plan); err != nil || !ok {
		t.Fatalf("a confirm of a plan = %v, %v", ok, err)
	}
	no, yes := planAsker{}, planAsker{yes: true}
	for name, ask := range map[string]func() error{
		"no confirm":     func() error { _, err := no.Confirm(t.Context(), plan); return err },
		"another kind":   func() error { _, err := yes.Confirm(t.Context(), atb.Question{Kind: atb.AskPickCopy}); return err },
		"choose":         func() error { _, err := yes.Choose(t.Context(), plan, nil); return err },
		"secret":         func() error { _, err := yes.Secret(t.Context(), plan); return err },
		"open a browser": func() error { return yes.OpenURL(t.Context(), "https://example.com") },
	} {
		t.Run(name, func(t *testing.T) {
			if err := ask(); !errors.Is(err, atb.ErrNeedsAnswer) {
				t.Fatalf("err = %v, want ErrNeedsAnswer", err)
			}
		})
	}
}

// instructionService gives the service on the library bed of an empty home.
func instructionService(t *testing.T) (*Service, *store.Store) {
	t.Helper()
	dir := t.TempDir()
	t.Setenv("HOME", filepath.Join(dir, "user"))
	t.Setenv("TREBI_HOME", filepath.Join(dir, "trebi"))
	st, err := storetest.OpenPath(filepath.Join(dir, "trebi.db"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = st.Close() })
	return New(st, Options{Home: filepath.Join(dir, "atb"), Path: os.Getenv("PATH")}), st
}
