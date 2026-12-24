package toolbed

import (
	"context"
	"errors"
	"fmt"
	"path/filepath"
	"strings"

	atb "github.com/trebi-ai/agent-toolbed"
)

// InstructionBed is the instructions part of *atb.Bed that Trebi calls.
type InstructionBed interface {
	ScanInstructions(ctx context.Context, o atb.InstructionScanOptions) (atb.InstructionScan, error)
}

// planAsker answers the questions of the library in the daemon, which has no
// person to ask. With yes, it answers a confirm of a plan. Each other
// question needs an answer.
type planAsker struct{ yes bool }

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
