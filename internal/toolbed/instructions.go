package toolbed

import (
	"context"
	"errors"
	"fmt"
	"path/filepath"
	"strings"

	atb "github.com/trebi-ai/agent-toolbed"
	tbh "github.com/trebi-ai/agent-toolbed/harness"
)

// InstructionBed is the instructions part of *atb.Bed that Trebi calls.
type InstructionBed interface {
	Instructions(ctx context.Context) (atb.InstructionsStatus, error)
	InstructionDiff(ctx context.Context, id tbh.ID) ([]atb.InstructionDiff, error)
	ImportInstructions(ctx context.Context, id tbh.ID, o atb.ImportInstructionsOptions) (atb.InstructionImportReport, error)
	SetInstructions(ctx context.Context, spec atb.InstructionSpec, o atb.SetInstructionsOptions) (atb.InstructionImportReport, error)
	ScanInstructions(ctx context.Context, o atb.InstructionScanOptions) (atb.InstructionScan, error)
}

// planAsker answers the questions of the library in the daemon, which has no
// person to ask. With yes, it answers a confirm of a plan. Each other
// question needs an answer.
type planAsker struct{ yes bool }

// InstructionSetOpts sets the source of the instructions and the harnesses
// that link to it. Off removes the entry. DryRun shows the change and writes
// nothing.
type InstructionSetOpts struct {
	From      string   `json:"from"`
	Harnesses []string `json:"harnesses,omitempty"`
	Off       bool     `json:"off,omitempty"`
	DryRun    bool     `json:"dry_run,omitempty"`
}

// InstructionImportOpts adopts the global instruction file of a harness as
// the one copy. Confirm answers the question of the library before the
// write. DryRun shows the change and writes nothing.
type InstructionImportOpts struct {
	Harness string `json:"harness"`
	Confirm bool   `json:"confirm,omitempty"`
	DryRun  bool   `json:"dry_run,omitempty"`
}

// InstructionScanOpts scans a folder for the instruction files of a
// repository. Root is an absolute folder. Fix replaces each file that
// differs with the stub, after Confirm. DryRun lists the fixes and writes
// nothing.
type InstructionScanOpts struct {
	Root    string `json:"root,omitempty"`
	Fix     bool   `json:"fix,omitempty"`
	Confirm bool   `json:"confirm,omitempty"`
	DryRun  bool   `json:"dry_run,omitempty"`
}

// ConfirmRequiredError says that a write changes a file and the request has
// no confirm.
type ConfirmRequiredError struct {
	what string
	// Plan is what the write changes: the report of the dry run.
	Plan any
}

var _ InstructionBed = (*atb.Bed)(nil)

// Instructions gives the source of the instructions, the one copy, and one
// row for the global instruction file of each harness.
func (s *Service) Instructions(ctx context.Context) (atb.InstructionsStatus, error) {
	b, err := s.openInstructions(ctx, false)
	if err != nil {
		return atb.InstructionsStatus{}, err
	}
	return b.Instructions(ctx)
}

// InstructionDiff gives the harness files with other text than the one copy.
// An empty harness gives each difference.
func (s *Service) InstructionDiff(ctx context.Context, harness string) ([]atb.InstructionDiff, error) {
	var id tbh.ID
	if harness != "" {
		var err error
		if id, err = parseHarness(harness); err != nil {
			return nil, err
		}
	}
	b, err := s.openInstructions(ctx, false)
	if err != nil {
		return nil, err
	}
	diffs, err := b.InstructionDiff(ctx, id)
	if err != nil {
		return nil, instructionErr(err)
	}
	if diffs == nil {
		diffs = []atb.InstructionDiff{}
	}
	return diffs, nil
}

// SetInstructions sets the source of the instructions and the harnesses that
// link to it, or removes the entry with Off.
func (s *Service) SetInstructions(ctx context.Context, o InstructionSetOpts) (atb.InstructionImportReport, error) {
	spec, err := instructionSpec(o)
	if err != nil {
		return atb.InstructionImportReport{}, err
	}
	b, err := s.openInstructions(ctx, false)
	if err != nil {
		return atb.InstructionImportReport{}, err
	}
	rep, err := b.SetInstructions(ctx, spec, atb.SetInstructionsOptions{DryRun: o.DryRun})
	if err != nil {
		return rep, instructionErr(err)
	}
	if !o.DryRun && instructionChanged(rep) {
		s.emit(ctx, "tool.updated", "tool", "")
	}
	return rep, nil
}

// ImportInstructions adopts the global instruction file of a harness as the
// one copy. The write always needs Confirm; without it, the dry run is the
// plan of ConfirmRequiredError.
func (s *Service) ImportInstructions(ctx context.Context, o InstructionImportOpts) (atb.InstructionImportReport, error) {
	name := strings.TrimSpace(o.Harness)
	if name == "" {
		return atb.InstructionImportReport{}, fmt.Errorf("%w: harness is required", ErrInvalid)
	}
	id, err := parseHarness(name)
	if err != nil {
		return atb.InstructionImportReport{}, err
	}
	b, err := s.openInstructions(ctx, o.Confirm)
	if err != nil {
		return atb.InstructionImportReport{}, err
	}
	if o.Confirm && !o.DryRun {
		rep, err := b.ImportInstructions(ctx, id, atb.ImportInstructionsOptions{})
		if err != nil {
			return rep, instructionErr(err)
		}
		s.emit(ctx, "tool.updated", "tool", "")
		return rep, nil
	}
	plan, err := b.ImportInstructions(ctx, id, atb.ImportInstructionsOptions{DryRun: true})
	if err != nil {
		return plan, instructionErr(err)
	}
	if o.DryRun {
		return plan, nil
	}
	return plan, &ConfirmRequiredError{
		what: "adopts " + plan.From + " as the one copy of the instructions and links each harness file to it",
		Plan: plan,
	}
}

// ScanInstructions gives the state of each CLAUDE.md and GEMINI.md below
// Root. With Fix, each file that differs becomes a stub; the write needs
// Confirm, and without it the dry run is the plan of ConfirmRequiredError.
func (s *Service) ScanInstructions(ctx context.Context, o InstructionScanOpts) (atb.InstructionScan, error) {
	root := strings.TrimSpace(o.Root)
	if root == "" {
		return atb.InstructionScan{}, fmt.Errorf("%w: root is required", ErrInvalid)
	}
	if !filepath.IsAbs(root) {
		return atb.InstructionScan{}, fmt.Errorf("%w: root %s is not an absolute folder", ErrInvalid, root)
	}
	b, err := s.openInstructions(ctx, o.Confirm)
	if err != nil {
		return atb.InstructionScan{}, err
	}
	if o.Fix && o.Confirm && !o.DryRun {
		scan, err := b.ScanInstructions(ctx, atb.InstructionScanOptions{Root: root, Fix: true})
		if err != nil {
			return scan, instructionErr(err)
		}
		if len(scan.Fixed) > 0 {
			s.emit(ctx, "tool.updated", "tool", "")
		}
		return scan, nil
	}
	scan, err := b.ScanInstructions(ctx, atb.InstructionScanOptions{Root: root, Fix: o.Fix, DryRun: true})
	if err != nil {
		return scan, instructionErr(err)
	}
	if o.DryRun || !o.Fix || len(scan.Fixed) == 0 {
		return scan, nil
	}
	noun := "files"
	if len(scan.Fixed) == 1 {
		noun = "file"
	}
	return scan, &ConfirmRequiredError{
		what: fmt.Sprintf("replaces %d instruction %s below %s with the stub @AGENTS.md", len(scan.Fixed), noun, root),
		Plan: scan,
	}
}

func (a planAsker) Confirm(_ context.Context, q atb.Question) (bool, error) {
	if a.yes && q.Kind == atb.AskApplyPlan {
		return true, nil
	}
	return false, atb.ErrNeedsAnswer
}

func (planAsker) Choose(context.Context, atb.Question, []atb.Option) ([]string, error) {
	return nil, atb.ErrNeedsAnswer
}

func (planAsker) Secret(context.Context, atb.Question) (string, error) {
	return "", atb.ErrNeedsAnswer
}

func (planAsker) OpenURL(context.Context, string) error { return atb.ErrNeedsAnswer }

func (e *ConfirmRequiredError) Error() string {
	return "this call " + e.what + "; repeat it with confirm: true once the user agrees"
}

func (e *ConfirmRequiredError) Unwrap() error { return ErrConfirmRequired }

// openInstructions opens the bed of the user home for the instructions. With
// confirm, the Asker of the bed answers yes to a confirm of a plan.
func (s *Service) openInstructions(ctx context.Context, confirm bool) (InstructionBed, error) {
	files, _, err := s.allNeeds(ctx)
	if err != nil {
		return nil, err
	}
	o := s.bedOptions("", files)
	o.Asker = planAsker{yes: confirm}
	b, err := s.open(ctx, o)
	if err != nil {
		return nil, err
	}
	ib, ok := b.(InstructionBed)
	if !ok {
		return nil, fmt.Errorf("%w: this build of the library has no instructions", ErrInvalid)
	}
	return ib, nil
}

// parseHarness gives the id of a harness name. A name that the library
// refuses gives ErrInvalid.
func parseHarness(name string) (tbh.ID, error) {
	id, err := tbh.ParseID(name)
	if err != nil {
		return "", fmt.Errorf("%w: %w", ErrInvalid, err)
	}
	return id, nil
}

// instructionSpec reads the source and the harnesses of a set.
func instructionSpec(o InstructionSetOpts) (atb.InstructionSpec, error) {
	from := strings.TrimSpace(o.From)
	if o.Off {
		if from != "" || len(o.Harnesses) > 0 {
			return atb.InstructionSpec{}, fmt.Errorf("%w: off takes no from and no harnesses", ErrInvalid)
		}
		return atb.InstructionSpec{}, nil
	}
	if from == "" {
		return atb.InstructionSpec{}, fmt.Errorf("%w: from is required", ErrInvalid)
	}
	spec := atb.InstructionSpec{From: atb.SkillSource(from)}
	for _, name := range o.Harnesses {
		id, err := parseHarness(strings.TrimSpace(name))
		if err != nil {
			return atb.InstructionSpec{}, err
		}
		spec.Harnesses = append(spec.Harnesses, id)
	}
	return spec, nil
}

// instructionChanged reports whether a report changes a file: the user file,
// or the file of a harness.
func instructionChanged(rep atb.InstructionImportReport) bool {
	if rep.Config != nil && rep.Config.Changed {
		return true
	}
	for _, ch := range rep.Sync {
		switch ch.Action {
		case tbh.InstructionLink, tbh.InstructionReplace, tbh.InstructionRelease:
			return true
		}
	}
	return false
}

// instructionErr maps an error of the library instructions to a toolbed
// error.
func instructionErr(err error) error {
	switch {
	case errors.Is(err, atb.ErrNotFound):
		return fmt.Errorf("%w: %w", ErrNotFound, err)
	case errors.Is(err, atb.ErrInvalid):
		return mapInvalid(err)
	}
	return err
}
