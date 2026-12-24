package runs_test

import (
	"context"
	"errors"
	"testing"

	"github.com/trebi-ai/trebi/internal/runs"
)

type missingResolver struct{ calls int }

func (r *missingResolver) ResolveTools(context.Context, runs.ToolNeeds) (runs.ToolView, error) {
	r.calls++
	return runs.ToolView{}, &runs.ToolsMissingError{Tools: []runs.MissingTool{{Name: "ffmpeg", Case: runs.ToolCaseNeedsAdmin, Command: "sudo apt-get install -y ffmpeg"}}}
}

func TestCreateAndLaunchToolsMissing(t *testing.T) {
	t.Parallel()
	svc := secretStack(t)
	r := &missingResolver{}
	svc.WithTools(r)
	opts := runs.LaunchOpts{CreateOpts: runs.CreateOpts{
		WorkspaceID: "ws", JobID: "demo", JobName: "demo", Harness: "claude", Reason: runs.ReasonSchedule, WorkingDir: t.TempDir(),
		QueueID: "q1",
	}, Prompt: "go"}
	run, _, err := svc.CreateAndLaunch(context.Background(), opts)
	if !errors.Is(err, runs.ErrToolsMissing) {
		t.Fatalf("err = %v", err)
	}
	if r.calls != 1 || run == nil || run.Status != runs.StatusFailed || run.EndReason != runs.EndToolsMissing {
		t.Fatalf("calls %d run %+v", r.calls, run)
	}
	if run.SessionID != "" || run.RuntimePID != 0 {
		t.Fatalf("a session started: %+v", run)
	}
}
