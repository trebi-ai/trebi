package chains

import (
	"context"
	"errors"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/trebi-ai/trebi/internal/job"
	"github.com/trebi-ai/trebi/internal/pricing"
	"github.com/trebi-ai/trebi/internal/runs"
	"github.com/trebi-ai/trebi/internal/tools"
	"github.com/trebi-ai/trebi/internal/workspaces"
)

// TestCheckRunLaunch: a job run cannot start an agent, a job needs an owner
// agent, and a job of another agent is fine.
func TestCheckRunLaunch(t *testing.T) {
	t.Parallel()
	agent := workspaces.JobRow{ID: "ag-ops", Name: "ops", Kind: "agent"}
	cases := []struct {
		name string
		a    *tools.Actor
		row  workspaces.JobRow
		want string // the error text; empty is a pass
	}{
		{"job caller, agent target", &tools.Actor{Kind: EndJob}, agent, "A job cannot wake an agent. Use trebi agent handoff."},
		{"person, agent target", nil, agent, ""},
		{"agent caller, agent target", &tools.Actor{Kind: EndAgent}, agent, ""},
		{"job with no owner", nil, workspaces.JobRow{ID: "jb-x", Name: "/x", Kind: "job"}, job.ErrNoOwner.Error()},
		{"job of another agent", &tools.Actor{Kind: EndJob, Job: "ceo/digest"}, workspaces.JobRow{ID: "jb-1", Name: "ops/pick", Kind: "job"}, ""},
	}
	for _, tc := range cases {
		err := CheckRunLaunch(tc.a, tc.row)
		if (err == nil) != (tc.want == "") || (err != nil && err.Error() != tc.want) {
			t.Errorf("%s: err %v, want %q", tc.name, err, tc.want)
		}
	}
	var ce *Error
	if err := CheckRunLaunch(&tools.Actor{Kind: EndJob}, agent); !errors.As(err, &ce) || ce.Code != CodeForbidden {
		t.Errorf("the error of a job caller is not a chain error: %v", err)
	}
	if err := CheckRunLaunch(nil, workspaces.JobRow{Kind: "job", Name: "/x"}); !errors.Is(err, job.ErrNoOwner) {
		t.Errorf("a job with no owner: %v", err)
	}
}

// target inserts the index row of a job that a Job step calls, and gives it.
func (f *fixture) target(name string) workspaces.JobRow {
	id := "jb-" + strings.ReplaceAll(name, "/", "-")
	agent, _, _ := strings.Cut(name, "/")
	_, _ = f.svc.st.DB().Exec(`INSERT OR IGNORE INTO job_index (id, workspace_id, name, path, kind, owner_id, updated_at) VALUES (?,?,?,?,?,?,?)`,
		id, "ws1", name, name+"/JOB.md", "job", "ag-"+agent, time.Now().UTC().Format(time.RFC3339Nano))
	return workspaces.JobRow{ID: id, WorkspaceID: "ws1", Name: name, Kind: "job", OwnerID: "ag-" + agent}
}

// TestStepCallPath: the called run joins the trace of the parent and its
// path, with the target at the end. The caller stays in the path.
func TestStepCallPath(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	f := newFixture(t)
	parent := f.startJob(t, "ops/flow", runs.CreateOpts{})
	pick := f.target("ceo/pick")
	call, err := f.svc.StepCall(ctx, StepCallOpts{ParentRunID: parent.ID, Target: pick})
	if err != nil || call.TraceID != parent.TraceID || !slices.Equal(call.Path, []string{parent.JobID, pick.ID}) {
		t.Fatalf("call: %+v %v", call, err)
	}
	// A parent in a chain keeps the path of its turn: the job took the place
	// of the agent that started it.
	root := f.start(t, "ceo", nil)
	ask := f.ask(t, root, "cfo", KindAsk)
	trace, path, err := f.svc.LaunchTrace(ctx, &tools.Actor{Kind: EndAgent, RunID: root.ID}, "ws1", "jb-cfo-digest")
	if err != nil || !slices.Equal(path, []string{"jb-cfo-digest"}) {
		t.Fatalf("launch trace: %q %v %v", trace, path, err)
	}
	digest := f.startJob(t, "cfo/digest", runs.CreateOpts{TraceID: trace, ChainPath: path})
	call, err = f.svc.StepCall(ctx, StepCallOpts{ParentRunID: digest.ID, Target: pick})
	if err != nil || call.TraceID != ask.Hop.TraceID || !slices.Equal(call.Path, []string{"jb-cfo-digest", pick.ID}) {
		t.Fatalf("call in a chain: %+v %v", call, err)
	}
}

// TestStepCallCreatesChain: the first call of a workflow makes the chain row
// with the job as its root. A chain that exists stays as it is, and the
// chain switch of the workspace does not apply to a Job step.
func TestStepCallCreatesChain(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	f := newFixture(t)
	parent := f.startJob(t, "ops/flow", runs.CreateOpts{})
	pick := f.target("ops/pick")
	if _, _, err := f.svc.Get(ctx, parent.TraceID); !errors.Is(err, ErrNotFound) {
		t.Fatalf("a chain row before the call: %v", err)
	}
	if _, err := f.svc.StepCall(ctx, StepCallOpts{ParentRunID: parent.ID, Target: pick}); err != nil {
		t.Fatal(err)
	}
	c, _, err := f.svc.Get(ctx, parent.TraceID)
	if err != nil || c.RootKind != EndJob || c.RootRunID != parent.ID || c.Status != StatusOpen || c.RootAgent != "ops" ||
		c.Limits.MaxHops != 5 || c.Limits.MaxTurns != 20 || c.Limits.MaxUSD != 0 {
		t.Fatalf("chain: %+v %v", c, err)
	}
	f.team.disabled = true
	if _, err := f.svc.StepCall(ctx, StepCallOpts{ParentRunID: parent.ID, Target: pick}); err != nil {
		t.Fatalf("the chain switch of the workspace refused the call: %v", err)
	}
}

// TestStepCallRefusals: each rule refuses the call with its reason and a
// message that names the limit.
func TestStepCallRefusals(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	pick := func(t *testing.T, f *fixture) (*runs.Run, workspaces.JobRow) {
		return f.startJob(t, "ops/flow", runs.CreateOpts{}), f.target("ops/pick")
	}
	cases := []struct {
		name   string
		setUp  func(t *testing.T, f *fixture) (*runs.Run, workspaces.JobRow)
		code   string
		reason RefuseReason
		text   string
	}{
		{"stopped", func(t *testing.T, f *fixture) (*runs.Run, workspaces.JobRow) {
			root := f.start(t, "ceo", nil)
			f.ask(t, root, "cfo", KindAsk)
			trace, path, _ := f.svc.LaunchTrace(ctx, &tools.Actor{Kind: EndAgent, RunID: root.ID}, "ws1", "jb-cfo-digest")
			parent := f.startJob(t, "cfo/digest", runs.CreateOpts{TraceID: trace, ChainPath: path})
			if _, err := f.svc.Stop(ctx, trace, "user", "Stop."); err != nil {
				t.Fatal(err)
			}
			return parent, f.target("ops/pick")
		}, CodeStopped, RefuseStopped, "A person stopped this chain. Do not start more work in it."},
		{"cycle", func(t *testing.T, f *fixture) (*runs.Run, workspaces.JobRow) {
			f.target("ops/pick")
			parent := f.startJob(t, "ops/flow", runs.CreateOpts{TraceID: "trace-cycle", ChainPath: []string{"jb-ops-pick", "jb-ops-flow"}})
			return parent, f.target("ops/pick")
		}, CodeCycle, RefuseCycle, "ops/pick is already in this chain (ops/pick, ops/flow, ops/pick)."},
		{"hops", func(t *testing.T, f *fixture) (*runs.Run, workspaces.JobRow) {
			f.limits.MaxHops = 0
			return pick(t, f)
		}, CodeLimit, RefuseHops, "This chain reached its limit of 0 hand-overs."},
		{"turns", func(t *testing.T, f *fixture) (*runs.Run, workspaces.JobRow) {
			f.limits.MaxTurns = 2
			parent, target := pick(t, f)
			turn := f.startJob(t, "ops/turn2", runs.CreateOpts{TraceID: parent.TraceID})
			f.end(t, turn, runs.StatusComplete)
			return parent, target
		}, CodeLimit, RefuseTurns, "This chain reached its limit of 2 turns."},
		{"cost", func(t *testing.T, f *fixture) (*runs.Run, workspaces.JobRow) {
			f.limits.MaxUSD = 0.5
			parent, target := pick(t, f)
			spent := f.startJob(t, "ops/spent", runs.CreateOpts{TraceID: parent.TraceID})
			if err := f.runs.Terminate(ctx, spent.ID, runs.StatusComplete, runs.EndResult, &pricing.TokenUsage{HarnessUSD: 1}); err != nil {
				t.Fatal(err)
			}
			return parent, target
		}, CodeLimit, RefuseUSD, "This chain reached its spend limit of $0.50."},
		{"held", func(t *testing.T, f *fixture) (*runs.Run, workspaces.JobRow) {
			parent, target := pick(t, f)
			if _, err := f.svc.StepCall(ctx, StepCallOpts{ParentRunID: parent.ID, Target: target}); err != nil {
				t.Fatal(err)
			}
			if err := f.svc.setChain(ctx, parent.TraceID, "chain.updated", map[string]any{"status": StatusHeld}); err != nil {
				t.Fatal(err)
			}
			return parent, target
		}, CodeLimit, RefuseTurns, "This chain reached its limit of 20 turns."},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			f := newFixture(t)
			parent, target := tc.setUp(t, f)
			call, err := f.svc.StepCall(ctx, StepCallOpts{ParentRunID: parent.ID, Target: target})
			ce := chainErr(t, err, tc.code, tc.reason)
			if call != nil || ce.Message != tc.text || ce.TraceID != parent.TraceID {
				t.Fatalf("call %+v, message %q, want %q", call, ce.Message, tc.text)
			}
		})
	}
}

// TestStepCallOtherWorkspace: a Job step cannot call a job of another
// workspace, nor an agent.
func TestStepCallOtherWorkspace(t *testing.T) {
	t.Parallel()
	f := newFixture(t)
	parent := f.startJob(t, "ops/flow", runs.CreateOpts{})
	call := func(parent string, target workspaces.JobRow) error {
		_, err := f.svc.StepCall(context.Background(), StepCallOpts{ParentRunID: parent, Target: target})
		return err
	}
	pick := f.target("ops/pick")
	pick.WorkspaceID = "ws2"
	if ce := chainErr(t, call(parent.ID, pick), CodeForbidden, ""); ce.Message != "A Job step can call only a job of its own workspace." {
		t.Fatalf("message %q", ce.Message)
	}
	pick = workspaces.JobRow{ID: "ag-ops", Name: "ops", Kind: "agent", WorkspaceID: "ws1"}
	_ = chainErr(t, call(parent.ID, pick), CodeForbidden, "")
	// A parent that is gone is a store error, not a refusal.
	if err := call("run-nope", pick); err == nil || errors.As(err, new(*Error)) {
		t.Fatalf("a missing parent run: %v", err)
	}
}

// TestStopKillsCalledRun: a called run is a run of the trace. Stop ends it
// with the run of the workflow, and the stopped chain refuses the next call.
func TestStopKillsCalledRun(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	f := newFixture(t)
	parent := f.startJob(t, "ops/flow", runs.CreateOpts{})
	pick := f.target("ops/pick")
	call, err := f.svc.StepCall(ctx, StepCallOpts{ParentRunID: parent.ID, Target: pick})
	if err != nil {
		t.Fatal(err)
	}
	called := f.startJob(t, "ops/pick", runs.CreateOpts{TraceID: call.TraceID, ChainPath: call.Path})
	res, err := f.svc.Stop(ctx, call.TraceID, "user", "Stop.")
	if err != nil || len(res.KilledRuns) != 2 || !slices.Contains(res.KilledRuns, parent.ID) || !slices.Contains(res.KilledRuns, called.ID) {
		t.Fatalf("stop: %+v %v", res, err)
	}
	for _, r := range []*runs.Run{parent, called} {
		if got := f.status(t, r.ID); got != runs.StatusExited {
			t.Fatalf("run %s is %s", r.ID, got)
		}
	}
	// The stopped chain refuses the next call.
	_, err = f.svc.StepCall(ctx, StepCallOpts{ParentRunID: parent.ID, Target: f.target("ops/other")})
	_ = chainErr(t, err, CodeStopped, RefuseStopped)
}
