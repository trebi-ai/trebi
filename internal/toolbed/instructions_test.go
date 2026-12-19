package toolbed

import (
	"errors"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	atb "github.com/trebi-ai/agent-toolbed"
	tbh "github.com/trebi-ai/agent-toolbed/harness"

	"github.com/trebi-ai/trebi/internal/store"
	"github.com/trebi-ai/trebi/internal/storetest"
)

// instructionHome is a user home with Claude and Codex, and a toolbed home
// with the config, a copy of the instructions, and the two harness files.
type instructionHome struct {
	user, atb     string
	claude, codex string
	one, config   string
}

func TestServiceInstructions(t *testing.T) {
	h := newInstructionHome(t, "version: 1\ninstructions: own\ntools:\n")
	svc, st := instructionService(t, h.atb)
	ctx := t.Context()
	link := func(p string) bool {
		t.Helper()
		got, err := os.Readlink(p)
		return err == nil && got == h.one
	}
	plain := func(p, text string) bool {
		t.Helper()
		fi, err := os.Lstat(p)
		return err == nil && fi.Mode()&os.ModeSymlink == 0 && readFile(t, p) == text
	}

	status, err := svc.Instructions(ctx)
	if err != nil {
		t.Fatal(err)
	}
	if status.Source != atb.SkillSource(atb.SkillOwn) || status.Copy != h.one || status.Hash == "" {
		t.Fatalf("status = %+v", status)
	}
	var ids []tbh.ID
	for _, f := range status.Files {
		ids = append(ids, f.Harness)
		if !f.Installed || !f.Target {
			t.Errorf("file = %+v", f)
		}
	}
	if !slices.Equal(ids, []tbh.ID{tbh.Claude, tbh.Codex}) {
		t.Fatalf("files = %+v", status.Files)
	}

	// Each file has other text than the one copy.
	diffs, err := svc.InstructionDiff(ctx, "")
	if err != nil || len(diffs) != 2 {
		t.Fatalf("diffs = %+v, %v", diffs, err)
	}
	if diffs, err = svc.InstructionDiff(ctx, "codex"); err != nil || len(diffs) != 1 ||
		diffs[0].Harness != tbh.Codex || string(diffs[0].Before) != "# Rules\n" || string(diffs[0].After) != "# Codex\n" {
		t.Fatalf("diff of codex = %+v, %v", diffs, err)
	}

	// With no confirm, an import gives the plan and writes nothing.
	var confirm *ConfirmRequiredError
	_, err = svc.ImportInstructions(ctx, InstructionImportOpts{Harness: "claude"})
	if !errors.As(err, &confirm) || !errors.Is(err, ErrConfirmRequired) {
		t.Fatalf("import with no confirm: %v", err)
	}
	plan, ok := confirm.Plan.(atb.InstructionImportReport)
	if !ok || plan.From != h.claude || !strings.Contains(confirm.Error(), "confirm: true") {
		t.Fatalf("plan = %+v, err = %v", confirm.Plan, err)
	}
	if plan, err = svc.ImportInstructions(ctx, InstructionImportOpts{Harness: "claude", DryRun: true}); err != nil {
		t.Fatal(err)
	}
	if actionText(plan.Sync) != "claude replace, codex leave" || readFile(t, h.one) != "# Rules\n" || link(h.claude) {
		t.Fatalf("a dry run wrote a file: plan %+v", plan)
	}

	// With confirm, the import writes the copy and the link. A file with
	// other text stays.
	rep, err := svc.ImportInstructions(ctx, InstructionImportOpts{Harness: "claude", Confirm: true})
	if err != nil || rep.Harness != tbh.Claude || readFile(t, h.one) != "# Claude\n" || !link(h.claude) || !plain(h.codex, "# Codex\n") {
		t.Fatalf("import = %+v, %v", rep, err)
	}
	if diffs, err = svc.InstructionDiff(ctx, ""); err != nil || len(diffs) != 1 || diffs[0].Harness != tbh.Codex {
		t.Fatalf("diffs after the import = %+v, %v", diffs, err)
	}
	if evs, err := st.ListBus(ctx, 0, []string{"tool.updated"}, 10); err != nil || len(evs) != 1 {
		t.Fatalf("tool.updated after the import: %+v %v", evs, err)
	}

	// A set names the harnesses. Its dry run writes nothing.
	rep, err = svc.SetInstructions(ctx, InstructionSetOpts{From: "own", Harnesses: []string{"claude", "codex"}, DryRun: true})
	if err != nil || rep.Config == nil || !rep.Config.Changed || readFile(t, h.config) != "version: 1\ninstructions: own\ntools:\n" {
		t.Fatalf("a dry run of a set wrote a file: %+v %v", rep, err)
	}
	rep, err = svc.SetInstructions(ctx, InstructionSetOpts{From: "own", Harnesses: []string{"claude", "codex"}})
	if err != nil || readFile(t, h.config) != "version: 1\ninstructions: {from: own, harnesses: [claude, codex]}\ntools:\n" {
		t.Fatalf("set = %+v, %v", rep, err)
	}

	// Off removes the entry, and each link becomes a plain file.
	rep, err = svc.SetInstructions(ctx, InstructionSetOpts{Off: true})
	if err != nil || actionText(rep.Sync) != "claude release" ||
		readFile(t, h.config) != "version: 1\ntools:\n" || !plain(h.claude, "# Claude\n") {
		t.Fatalf("off = %+v, %v", rep, err)
	}
	if evs, err := st.ListBus(ctx, 0, []string{"tool.updated"}, 10); err != nil || len(evs) != 3 {
		t.Fatalf("tool.updated after each write: %+v %v", evs, err)
	}

	// A missing copy is not found.
	if err := os.Remove(h.one); err != nil {
		t.Fatal(err)
	}
	if _, err = svc.InstructionDiff(ctx, ""); !errors.Is(err, ErrNotFound) {
		t.Fatalf("diff with no copy: %v, want ErrNotFound", err)
	}
}

func TestServiceInstructionsInvalid(t *testing.T) {
	h := newInstructionHome(t, "version: 1\ninstructions: own\ntools:\n")
	svc, _ := instructionService(t, h.atb)
	ctx := t.Context()
	before := readFile(t, h.config)
	for name, call := range map[string]func() error{
		"set with no source": func() error {
			_, err := svc.SetInstructions(ctx, InstructionSetOpts{})
			return err
		},
		"off with a source": func() error {
			_, err := svc.SetInstructions(ctx, InstructionSetOpts{Off: true, From: "own"})
			return err
		},
		"off with a harness": func() error {
			_, err := svc.SetInstructions(ctx, InstructionSetOpts{Off: true, Harnesses: []string{"claude"}})
			return err
		},
		"set with an unknown harness": func() error {
			_, err := svc.SetInstructions(ctx, InstructionSetOpts{From: "own", Harnesses: []string{"nope"}})
			return err
		},
		"set with a bad source": func() error {
			_, err := svc.SetInstructions(ctx, InstructionSetOpts{From: "rel"})
			return err
		},
		"import with no harness": func() error {
			_, err := svc.ImportInstructions(ctx, InstructionImportOpts{})
			return err
		},
		"import of an unknown harness": func() error {
			_, err := svc.ImportInstructions(ctx, InstructionImportOpts{Harness: "nope", Confirm: true})
			return err
		},
		"diff of an unknown harness": func() error {
			_, err := svc.InstructionDiff(ctx, "nope")
			return err
		},
	} {
		t.Run(name, func(t *testing.T) {
			if err := call(); !errors.Is(err, ErrInvalid) {
				t.Fatalf("err = %v, want ErrInvalid", err)
			}
			if readFile(t, h.config) != before {
				t.Fatal("a refused call changed the config")
			}
		})
	}
}

func TestServiceInstructionScan(t *testing.T) {
	h := newInstructionHome(t, "version: 1\ntools:\n")
	svc, st := instructionService(t, h.atb)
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

// TestServiceInstructionsNeedsLibraryBed proves that a bed with no
// instructions gives an error, and that the bed opens with an Asker.
func TestServiceInstructionsNeedsLibraryBed(t *testing.T) {
	f := newFixture(t)
	_, err := f.svc.Instructions(t.Context())
	if !errors.Is(err, ErrInvalid) || !strings.Contains(err.Error(), "this build of the library has no instructions") {
		t.Fatalf("err = %v", err)
	}
	if o := f.bed.opens[0]; o.Asker == nil || o.Home != f.svc.Home() {
		t.Fatalf("open = %+v", o)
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

// newInstructionHome makes a user home with the folders of Claude and Codex,
// and a toolbed home with the config and a copy of the instructions.
func newInstructionHome(t *testing.T, config string) instructionHome {
	t.Helper()
	dir := t.TempDir()
	h := instructionHome{
		user: filepath.Join(dir, "user"), atb: filepath.Join(dir, "atb"),
		claude: filepath.Join(dir, "user", ".claude", "CLAUDE.md"), codex: filepath.Join(dir, "user", ".codex", "AGENTS.md"),
		one: filepath.Join(dir, "atb", "instructions", "AGENTS.md"), config: filepath.Join(dir, "atb", "toolbed.yaml"),
	}
	t.Setenv("HOME", h.user)
	t.Setenv("TREBI_HOME", filepath.Join(dir, "trebi"))
	writeFile(t, h.claude, "# Claude\n")
	writeFile(t, h.codex, "# Codex\n")
	writeFile(t, h.config, config)
	writeFile(t, h.one, "# Rules\n")
	return h
}

// instructionService gives the service on the library bed of a toolbed home.
func instructionService(t *testing.T, atbHome string) (*Service, *store.Store) {
	t.Helper()
	st, err := storetest.OpenPath(filepath.Join(t.TempDir(), "trebi.db"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = st.Close() })
	return New(st, Options{Home: atbHome, Path: os.Getenv("PATH")}), st
}

// actionText lists the harness and the action of each change.
func actionText(changes []tbh.InstructionChange) string {
	parts := make([]string, len(changes))
	for i, ch := range changes {
		parts[i] = string(ch.Harness) + " " + string(ch.Action)
	}
	return strings.Join(parts, ", ")
}
