package runs

import (
	"context"
	"errors"

	"github.com/trebi-ai/trebi/internal/job"
)

// ActionCall is one call of the action of a step.
type ActionCall struct {
	Run   *Run
	Step  job.Step
	Try   int
	Input map[string]any
	// RequestID is the id of the approval request that this call opens. Such
	// a call never does the action.
	RequestID string
	// AfterTimeout says that the try before ended at its time limit.
	AfterTimeout bool
}

// ActionResult is the end of a call that did not fail. Output is one JSON
// object. HeldID is the inbox item of a message that waits for a person.
type ActionResult struct {
	Output        []byte
	NeedsApproval bool
	HeldID        string
}

// ActionError is a failed action. Final means no other try.
type ActionError struct {
	Text            string
	ExitCode        *int
	TimedOut, Final bool
	Refused         *AccessEntry // the connection that the job does not have
}

func (e *ActionError) Error() string { return e.Text }

// StepActions does the actions of connections for steps.
// *stepactions.Service satisfies it.
type StepActions interface {
	// RunAction gives *ActionError for a failed action.
	RunAction(ctx context.Context, c ActionCall) (ActionResult, error)
	// CanRepeat reports whether a second call after a restart does no harm.
	CanRepeat(ctx context.Context, c ActionCall) bool
	// StopAction drops the message of a stopped step that did not go out.
	StopAction(ctx context.Context, c ActionCall)
}

// Texts of an action step.
const (
	actionRejectText   = "A person rejected the action"
	actionLostText     = "Trebi restarted during the action. Look at %s before you retry: the action can be done."
	actionApprovalText = "The action needs an approval again"
	heldSummary        = "Held for a person"
)

// errApproved ends the wait for an approval that the action no longer needs.
var errApproved = errors.New("runs: the action needs no approval now")

// SetStepActions wires the service that does the actions of connections.
func (s *Service) SetStepActions(a StepActions) { s.stepAct = a }
