package chains

import (
	"cmp"
	"context"
	"database/sql"
	"errors"
	"fmt"
	"slices"
	"strings"

	"github.com/trebi-ai/trebi/internal/job"
	"github.com/trebi-ai/trebi/internal/runs"
	"github.com/trebi-ai/trebi/internal/tools"
	"github.com/trebi-ai/trebi/internal/workspaces"
)

// ErrHopClosed reports a queued wake whose hop no longer waits (a stop).
var ErrHopClosed = errors.New("hop is closed")

// LaunchFrame is what the queue needs to launch the target turn of a hop.
type LaunchFrame struct {
	Reason runs.RunReason
	Path   []string // agent IDs, root first
	Wake   *runs.WakeChain
	// FromRunID is the run that sent the hop; empty for a person or the
	// assistant. The target run reads with its viewer.
	FromRunID string
}

// LaunchFrame reads the launch frame of a queued hop.
func (s *Service) LaunchFrame(ctx context.Context, hopID string) (*LaunchFrame, error) {
	h, err := s.hop(ctx, hopID)
	if err != nil {
		return nil, err
	}
	if h.Status != HopQueued {
		return nil, ErrHopClosed
	}
	c, err := s.chain(ctx, h.TraceID)
	if err != nil {
		return nil, err
	}
	used, err := s.runs.TraceUsage(ctx, h.TraceID)
	if err != nil {
		return nil, err
	}
	lf := &LaunchFrame{Reason: runs.ReasonAsk, Path: h.pathIDs, FromRunID: h.From.RunID}
	if h.Kind == KindHandoff {
		lf.Reason = runs.ReasonHandoff
	}
	lf.Wake = &runs.WakeChain{Depth: h.Depth, MaxHops: c.Limits.MaxHops, Turns: used.Turns, MaxTurns: c.Limits.MaxTurns}
	if h.Kind == KindAsk && len(h.pathIDs) > 1 {
		lf.Wake.Waiting = s.AgentNames(ctx, h.pathIDs[:len(h.pathIDs)-1])
	}
	return lf, nil
}

// Bind sets the target run and turn of a hop after its launch.
func (s *Service) Bind(ctx context.Context, hopID, runID string, turn int) error {
	changed, err := s.updateHop(ctx, hopID, hopUpdate{
		"status": string(HopRunning), "to_run_id": runID, "to_turn": turn,
	}, HopQueued)
	if err != nil || !changed {
		return err
	}
	h, err := s.Hop(ctx, hopID)
	if err != nil {
		return err
	}
	s.runs.AddEvent(ctx, runID, "hop_received", "chains", map[string]string{
		"hop_id": h.ID, "kind": string(h.Kind), "from_agent": h.From.Agent, "from_run_id": h.From.RunID,
	})
	// A short turn can end before the launch returns: capture its reply now.
	if run, err := s.runs.Get(ctx, runID); err == nil && (run.Status != runs.StatusRunning || run.TurnCount > turn) {
		s.RunEnded(ctx, runID, run.Status)
	}
	return nil
}

// LaunchFailed fails a hop whose target run did not launch. The caller of
// an ask gets a failure reply.
func (s *Service) LaunchFailed(ctx context.Context, hopID string, launchErr error) error {
	set := hopUpdate{"status": string(HopFailed)}
	reason := "the run did not start"
	if errors.Is(launchErr, runs.ErrBudgetExceeded) {
		set["refuse_reason"] = string(RefuseBudget)
		reason = "the agent is over its budget"
	} else if errors.Is(launchErr, runs.ErrJobArchived) {
		set["refuse_reason"] = string(RefuseArchived)
		reason = "the agent is archived"
	}
	changed, err := s.updateHop(ctx, hopID, set, HopQueued)
	if err != nil || !changed {
		return err
	}
	h, err := s.hop(ctx, hopID)
	if err != nil || h.Kind != KindAsk {
		return err
	}
	name := s.agentNames(ctx, h.To.AgentID)[h.To.AgentID]
	return s.reply(ctx, h, HopFailed, End{Kind: EndAgent, AgentID: h.To.AgentID}, failedReplyText(name, reason))
}

// LaunchTrace gives the trace and the path of a run that a run starts. The
// new run takes the place of the caller in the path, because the caller does
// not wait for it. A caller that is not an agent run or a job run, or that
// is in another workspace, gets no trace: the launch starts a new one.
func (s *Service) LaunchTrace(ctx context.Context, a *tools.Actor, workspace, jobID string) (string, []string, error) {
	if a == nil || a.RunID == "" || (a.Kind != string(runs.KindAgent) && a.Kind != string(runs.KindJob)) {
		return "", nil, nil
	}
	run, err := s.runs.Get(ctx, a.RunID)
	if err != nil {
		return "", nil, fmt.Errorf("caller run %s: %w", a.RunID, err)
	}
	if run.Workspace != workspace {
		return "", nil, nil
	}
	trace, path, err := s.callerTrace(ctx, run)
	if err != nil {
		return "", nil, err
	}
	return trace, append(path[:len(path)-1:len(path)-1], jobID), nil
}

// CheckRunLaunch gives the rule of a run that starts a job or an agent. A
// job run cannot wake an agent, and a job needs an owner agent. a is the
// caller; nil is a person. It gives nil when the launch passes.
func CheckRunLaunch(a *tools.Actor, row workspaces.JobRow) error {
	switch {
	case a != nil && a.Kind == EndJob && row.Kind == "agent":
		return &Error{Code: CodeForbidden, Message: "A job cannot wake an agent. Use trebi agent handoff."}
	case row.Kind == "job" && job.OwnerOf(row.Name) == "":
		return job.ErrNoOwner
	}
	return nil
}

// StepCallOpts is one call of a job from a Job step of the parent run.
type StepCallOpts struct {
	ParentRunID string
	Target      workspaces.JobRow
}

// StepCall is where the run of a called job goes: the trace of the chain of
// the caller, and the path with the called job at its end. The caller stays
// in the path, because it waits for the called run.
type StepCall struct {
	TraceID string
	Path    []string
}

// StepCall checks that a Job step of the parent run can start the target: the
// rules of a run that starts a job, the workspace, and the limits of the
// chain of the parent run. The chain switch of the workspace does not apply:
// a Job step is not a hop between agents. It writes no hop row. A refused
// call is a *Error whose message names the limit.
func (s *Service) StepCall(ctx context.Context, o StepCallOpts) (*StepCall, error) {
	parent, err := s.runs.Get(ctx, o.ParentRunID)
	if err != nil {
		return nil, fmt.Errorf("parent run %s: %w", o.ParentRunID, err)
	}
	target := o.Target
	actor := tools.Actor{Kind: EndJob, RunID: parent.ID, WorkspaceID: parent.Workspace, JobID: parent.JobID, Job: parent.JobName}
	if err := CheckRunLaunch(&actor, target); err != nil {
		var ce *Error
		if errors.As(err, &ce) {
			return nil, s.refuseStep(parent, target, ce)
		}
		return nil, err
	}
	if target.WorkspaceID != parent.Workspace {
		return nil, s.refuseStep(parent, target, &Error{Code: CodeForbidden, Message: "A Job step can call only a job of its own workspace."})
	}
	trace, path, err := s.callerTrace(ctx, parent)
	if err != nil {
		var ce *Error
		if errors.As(err, &ce) {
			return nil, s.refuseStep(parent, target, ce)
		}
		return nil, err
	}
	limits, _, err := s.dir.ChainLimits(ctx, parent.Workspace)
	if err != nil {
		return nil, err
	}
	var owner string
	_ = s.st.DB().QueryRowContext(ctx, `SELECT COALESCE(owner_id,'') FROM job_index WHERE id = ?`, parent.JobID).Scan(&owner)
	root := frame{kind: EndJob, agentID: owner, jobID: parent.JobID, runID: parent.ID}
	c, err := s.ensureChain(ctx, root, &Hop{TraceID: trace, Workspace: parent.Workspace}, limits)
	if err != nil {
		return nil, err
	}
	path = append(path, target.ID)
	if e := s.stepCycle(ctx, path, target); e != nil {
		return nil, s.refuseStep(parent, target, e)
	}
	reason, err := s.limitHit(ctx, c, &Hop{Depth: len(path) - 1})
	if err != nil {
		return nil, err
	}
	if reason != "" {
		return nil, s.refuseStep(parent, target, &Error{Code: CodeLimit, Reason: reason, Message: stepLimitText(reason, c.Limits)})
	}
	s.log.Info("chain.step_call", "trace_id", trace, "from_run_id", parent.ID, "to_job", target.ID)
	return &StepCall{TraceID: trace, Path: path}, nil
}

// refuseStep logs a refused call and gives its error.
func (s *Service) refuseStep(parent *runs.Run, target workspaces.JobRow, e *Error) error {
	e.TraceID = parent.TraceID
	s.log.Info("chain.step_refused", "refuse_reason", string(e.Reason), "trace_id", e.TraceID,
		"from_run_id", parent.ID, "to_job", target.ID)
	return e
}

// stepCycle gives the cycle error when the target is already in the path of
// the caller. path ends with the target. It gives nil when the call breaks no
// loop.
func (s *Service) stepCycle(ctx context.Context, path []string, target workspaces.JobRow) *Error {
	i := slices.Index(path[:len(path)-1], target.ID)
	if i < 0 {
		return nil
	}
	names := s.agentNames(ctx, path...)
	loop := make([]string, 0, len(path)-i)
	for _, id := range path[i:] {
		loop = append(loop, nameOr(names, id))
	}
	return &Error{Code: CodeCycle, Reason: RefuseCycle,
		Message: fmt.Sprintf("%s is already in this chain (%s).", loop[0], strings.Join(loop, ", "))}
}

// stepLimitText is the refusal of a Job step at a limit of its chain. It
// names the limit and its value.
func stepLimitText(reason RefuseReason, l Limits) string {
	switch reason {
	case RefuseHops:
		return fmt.Sprintf("This chain reached its limit of %d hand-overs.", l.MaxHops)
	case RefuseUSD:
		return fmt.Sprintf("This chain reached its spend limit of $%.2f.", l.MaxUSD)
	}
	return fmt.Sprintf("This chain reached its limit of %d turns.", l.MaxTurns)
}

// callerTrace gives the trace and the path of the current turn of run. A turn
// with no path counts as the job of the run alone. A stopped chain gives the
// chain_stopped error.
func (s *Service) callerTrace(ctx context.Context, run *runs.Run) (trace string, path []string, err error) {
	trace, path = run.TraceID, []string{run.JobID}
	switch t, err := s.runs.Turn(ctx, run.ID, run.TurnCount); {
	case err == nil:
		trace = cmp.Or(t.TraceID, trace)
		if len(t.Path) > 0 {
			path = t.Path
		}
	case !errors.Is(err, sql.ErrNoRows):
		return "", nil, fmt.Errorf("caller turn %s/%d: %w", run.ID, run.TurnCount, err)
	}
	switch c, err := s.chain(ctx, trace); {
	case err == nil:
		if c.Status == StatusStopped {
			return "", nil, &Error{Code: CodeStopped, Reason: RefuseStopped,
				Message: "A person stopped this chain. Do not start more work in it."}
		}
	case !errors.Is(err, ErrNotFound):
		return "", nil, err
	}
	return trace, path, nil
}
