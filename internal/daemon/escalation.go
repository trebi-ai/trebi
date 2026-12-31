package daemon

import (
	"cmp"
	"context"
	"database/sql"
	"errors"
	"fmt"
	"io"
	"os"
	"strings"

	"github.com/trebi-ai/trebi/internal/agentcli"
	"github.com/trebi-ai/trebi/internal/alerts"
	"github.com/trebi-ai/trebi/internal/audience"
	"github.com/trebi-ai/trebi/internal/dispatch"
	"github.com/trebi-ai/trebi/internal/home"
	"github.com/trebi-ai/trebi/internal/job"
	"github.com/trebi-ai/trebi/internal/runs"
)

// maxHandoffs is the number of hand-offs with no complete run between them
// after which a failure goes to the user.
const maxHandoffs = 2

// helpTailLines is the number of lines at the end of a log that the help
// message holds. stepTailBytes is the most it reads of each file.
const (
	helpTailLines = 40
	stepTailBytes = 64 << 10
)

// RouteFailure wakes the owning agent before a run_failed reaches the inbox.
// It counts the hand-offs since the last complete run of the job, so a
// daily job reaches the limit too. A hand-off that the agent marks done
// while the job still fails counts. After maxHandoffs the failure raises.
// The message of a step run names the step that failed and how to start
// again at it. A step job with on_fail alert goes to the inbox.
func (c *ControlPlane) RouteFailure(ctx context.Context, f alerts.RunFailure) (bool, error) {
	db := c.Store.DB()
	var since string
	if err := db.QueryRowContext(ctx, `SELECT COALESCE(MAX(COALESCE(ended_at, started_at)),'') FROM runs
WHERE job_id=? AND (CASE WHEN COALESCE(outcome,'') <> '' THEN outcome ELSE status END)='complete'`,
		f.JobID).Scan(&since); err != nil {
		return false, err
	}
	var n int
	err := db.QueryRowContext(ctx, `
SELECT COUNT(*) FROM event_queue
WHERE connector='escalation' AND workspace_id=? AND created_at > ? AND event_id LIKE ?`,
		f.WorkspaceID, since, "escalation:"+f.JobID+":%").Scan(&n)
	if err != nil {
		return false, err
	}
	if n >= maxHandoffs {
		return false, nil
	}
	ownerJob, _ := c.findJobKind(ctx, f.WorkspaceID, f.OwnerID, runs.KindAgent)
	if ownerJob == nil {
		return false, nil
	}
	if allowed, reason, err := c.Workspaces.Allow(ctx, f.WorkspaceID, f.JobName, runs.KindJob); err != nil {
		return false, err
	} else if !allowed {
		c.log.Warn("agent escalation over budget", "agent_id", f.OwnerID, "reason", reason)
		return false, nil
	}
	eventID := "escalation:" + f.JobID + ":" + f.RunID
	var message string
	if f.Runtime == runs.RuntimeSteps {
		var wake bool
		if message, wake, err = c.stepFailureMessage(ctx, f); err != nil || !wake {
			return false, err
		}
	} else {
		message = c.runFailureMessage(ctx, f)
	}
	var duplicate int
	if err := c.Store.DB().QueryRowContext(ctx,
		`SELECT 1 FROM event_queue WHERE event_id=? LIMIT 1`, eventID).Scan(&duplicate); err == nil && duplicate == 1 {
		return true, nil
	}
	item := &dispatch.QueueItem{
		EventID:     eventID,
		Connector:   "escalation",
		WorkspaceID: f.WorkspaceID,
		JobID:       f.OwnerID,
		JobName:     ownerJob.Name,
		Kind:        runs.KindAgent,
		Prompt:      message,
		Status:      dispatch.QueuePending,
	}
	if err := c.queue.Enqueue(ctx, item); err != nil {
		c.log.Warn("escalation enqueue", "agent_id", f.OwnerID, "run", f.RunID, "error", err)
		return false, nil
	}
	c.log.Info("agent.escalated", "agent_id", f.OwnerID, "to", "agent-owner", "run", f.RunID)
	// The event lets a view find the run that answers the message: that run
	// carries the id of the queue row.
	c.Runs.AddEvent(ctx, f.RunID, "failure_routed", "escalation", map[string]string{"queue_id": item.ID, "agent_id": f.OwnerID})
	return true, nil
}

// runFailureMessage is the help message about a run that an agent did.
func (c *ControlPlane) runFailureMessage(ctx context.Context, f alerts.RunFailure) string {
	message := fmt.Sprintf("Owned job failed.\n\nJob: %s\nFailed run: %s\nEnd reason: %s\n",
		f.JobName, f.RunID, f.EndReason)
	if f.Reason != "" {
		message += "Reason: " + f.Reason + "\n"
	}
	if tail := c.transcriptTail(ctx, f.RunID, helpTailLines); tail != "" {
		message += "\nTranscript tail:\n" + tail + "\n"
	}
	return message
}

// stepFailureMessage is the help message about the step that failed in a
// step run. wake is false when the job asks for an alert only, or when no
// step of the run failed.
func (c *ControlPlane) stepFailureMessage(ctx context.Context, f alerts.RunFailure) (msg string, wake bool, err error) {
	plan, err := c.Runs.RunStepPlan(ctx, f.RunID)
	if errors.Is(err, sql.ErrNoRows) {
		return "", false, nil
	}
	if err != nil {
		return "", false, err
	}
	rows, err := c.Runs.RunSteps(ctx, f.RunID)
	if err != nil {
		return "", false, err
	}
	id, ok := runs.FirstFailedStep(plan.Steps, rows)
	if !ok {
		return "", false, nil
	}
	var row runs.RunStep
	for _, r := range rows {
		if r.StepID == id {
			row = r // the rows come in the order of the tries
		}
	}
	st, _, _ := plan.Steps.Get(id)
	if st.OnFail != job.OnFailAgent && plan.OnFail == job.OnFailAlert {
		return "", false, nil
	}
	msg = fmt.Sprintf("Owned step job failed.\n\nJob: %s\nFailed run: %s\n", f.JobName, f.RunID)
	from, at := id, "at this step"
	if item, nested, last, ok := runs.FirstFailedItem(st, rows); ok {
		msg += fmt.Sprintf("Failed loop: %s (%s), %s\nFirst failed item: %d", cmp.Or(st.Name, id), id, row.Error, item.Item)
		if item.ItemData != nil {
			msg += ", " + item.ItemData.Label
		}
		msg += "\n"
		st, row, at = nested, last, "at this loop, with the failed items only"
	}
	msg += fmt.Sprintf("Failed step: %s (%s), try %d of %d\nEnd reason: %s", cmp.Or(st.Name, st.ID), st.ID, row.Try, st.Retry.Tries(), row.EndReason)
	if row.ExitCode != nil {
		msg += fmt.Sprintf(" (exit code %d)", *row.ExitCode)
	}
	msg += "\n"
	if row.Error != "" {
		msg += "Error: " + row.Error + "\n"
	}
	if tail := c.stepLogTail(f.RunID, row, helpTailLines); tail != "" {
		msg += "\n" + tail
	}
	if start, _ := runs.RetryStep(plan.Steps, rows); start != id {
		from, at = start, "at the first step"
	}
	return msg + "\nTo start again " + at + ": trebi runs retry " + f.RunID + " --from " + from, true, nil
}

// stepLogTail is the end of the log and of the printed output of a try of a
// step, with the title of each. It gives "" when both files are gone.
func (c *ControlPlane) stepLogTail(runID string, row runs.RunStep, n int) string {
	var b strings.Builder
	for _, f := range []struct{ path, title string }{
		{home.RunStepLogPath(runID, row.StepID, row.Try), "Log tail"},
		{home.RunStepOutPath(runID, row.StepID, row.Try), "Printed output"},
	} {
		if lines := fileTail(f.path, n, stepTailBytes); len(lines) > 0 {
			fmt.Fprintf(&b, "%s (last %d lines):\n%s\n", f.title, n, strings.Join(lines, "\n"))
		}
	}
	return b.String()
}

// fileTail gives the last n lines of the file at path. It reads at most the
// last limit bytes. The first line of that read can be cut, so it is dropped.
func fileTail(path string, n int, limit int64) []string {
	f, err := os.Open(path)
	if err != nil {
		return nil
	}
	defer f.Close()
	info, err := f.Stat()
	if err != nil {
		return nil
	}
	var offset int64
	if size := info.Size(); size > limit {
		offset = size - limit
	}
	if _, err := f.Seek(offset, io.SeekStart); err != nil {
		return nil
	}
	b, err := io.ReadAll(io.LimitReader(f, limit))
	if err != nil {
		return nil
	}
	s := strings.TrimRight(strings.ReplaceAll(string(b), "\r\n", "\n"), "\n")
	if s == "" {
		return nil
	}
	lines := strings.Split(s, "\n")
	if offset > 0 {
		lines = lines[1:]
	}
	if len(lines) > n {
		lines = lines[len(lines)-n:]
	}
	return lines
}

// transcriptTail returns the last N text turns from the same sources as the
// transcript API, so the owner sees what happened before taking over. The
// owner run has no room, so it reads with the household: a transcript that
// the household did not hear gives one line in place of the tail.
func (c *ControlPlane) transcriptTail(ctx context.Context, runID string, n int) string {
	run, err := c.Runs.Get(ctx, runID)
	if err != nil || n <= 0 {
		return ""
	}
	if c.Audience != nil {
		household, err := c.Audience.Household(ctx)
		var vis audience.Visibility
		if err == nil {
			vis, err = c.Audience.Visible(ctx, run.Workspace, household)
		}
		if err != nil || !vis.Allows(run.AudienceID) {
			room := "its chat"
			if a, gerr := c.Audience.Get(ctx, run.Workspace, run.AudienceID); gerr == nil && a.Place.Room != "" {
				room = a.Place.Room
				if c.Journal != nil {
					room = c.Journal.PlaceLabel(ctx, a.Place)
				}
			}
			return "The transcript is private to the people of " + room + ". Read it in Trebi."
		}
	}
	var turns []agentcli.Turn
	if run.Runtime == "cli" {
		turns, err = c.Runs.CLITurns(ctx, run.ID)
	} else {
		turns, err = run.SessionTurns()
	}
	if err != nil {
		return ""
	}
	if len(turns) > n {
		turns = turns[len(turns)-n:]
	}
	var out []string
	for _, turn := range turns {
		if text := strings.TrimSpace(turn.Text); text != "" {
			out = append(out, turn.Role+": "+text)
		}
	}
	return strings.Join(out, "\n")
}
