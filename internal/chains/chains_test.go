package chains

import (
	"os"

	"github.com/trebi-ai/trebi/internal/hometest"

	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/oklog/ulid/v2"
	"github.com/trebi-ai/trebi/internal/alerts"
	"github.com/trebi-ai/trebi/internal/conversations"
	"github.com/trebi-ai/trebi/internal/job"
	"github.com/trebi-ai/trebi/internal/requests"
	"github.com/trebi-ai/trebi/internal/runs"
	"github.com/trebi-ai/trebi/internal/storetest"
	"github.com/trebi-ai/trebi/internal/tools"
	"github.com/trebi-ai/trebi/internal/visor"
	"github.com/trebi-ai/trebi/internal/workspaces"
)

// TestMain lets the test binary run as the holder of a visor session.
func TestMain(m *testing.M) {
	if code, ok := visor.Hold(os.Args); ok {
		os.Exit(code)
	}
	hometest.Main(m)
}

type teamStub struct {
	agents   []workspaces.TeamAgent
	limits   *Limits
	jobs     map[string]workspaces.JobHandoff // by job ID
	disabled bool
}

func (t *teamStub) TeamAgents(context.Context, string) ([]workspaces.TeamAgent, error) {
	return t.agents, nil
}

func (t *teamStub) ChainLimits(context.Context, string) (Limits, bool, error) {
	return *t.limits, !t.disabled, nil
}

func (t *teamStub) JobHandoff(_ context.Context, _, jobID string) (workspaces.JobHandoff, error) {
	g, ok := t.jobs[jobID]
	if !ok {
		return workspaces.JobHandoff{}, sql.ErrNoRows
	}
	return g, nil
}

// reqStub records system requests; plan false answers ErrPlan.
type reqStub struct {
	plan bool
	got  []requests.CreateOpts
}

func (r *reqStub) CreateSystem(_ context.Context, runID string, o requests.CreateOpts) (requests.Request, error) {
	if !r.plan {
		return requests.Request{}, requests.ErrPlan
	}
	r.got = append(r.got, o)
	return requests.Request{ID: "REQ" + runID, RunID: runID, HopID: o.HopID, Source: o.Source}, nil
}

type alertStub struct{ got []alerts.RaiseOpts }

func (a *alertStub) Raise(_ context.Context, o alerts.RaiseOpts) (string, error) {
	a.got = append(a.got, o)
	return "A1", nil
}

// convStub queues every hop and answers TurnReply from a map.
type convStub struct {
	mu      sync.Mutex
	replies map[string]string // run ID → reply text
	sent    []conversations.HopSend
}

func (c *convStub) SendHop(_ context.Context, o conversations.HopSend) (*conversations.HopResult, error) {
	c.mu.Lock()
	c.sent = append(c.sent, o)
	c.mu.Unlock()
	return &conversations.HopResult{
		SendResult:     conversations.SendResult{Message: conversations.Message{ID: ulid.Make().String()}, QueueID: "q-" + o.HopID},
		ConversationID: "conv-" + o.OperatorID,
	}, nil
}

func (c *convStub) TurnReply(_ context.Context, _, runID string, _ time.Time) (string, error) {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.replies[runID], nil
}

type resumeStub struct {
	mu    sync.Mutex
	calls []runs.ResumeOpts
}

func (r *resumeStub) Resume(_ context.Context, prevID string, o runs.ResumeOpts) (*runs.Run, error) {
	r.mu.Lock()
	r.calls = append(r.calls, o)
	r.mu.Unlock()
	return &runs.Run{ID: prevID, TurnCount: 2}, nil
}

func (r *resumeStub) Fresh(ctx context.Context, prevID string, o runs.ResumeOpts) (*runs.Run, error) {
	return r.Resume(ctx, prevID, o)
}

type fixture struct {
	svc    *Service
	runs   *runs.Service
	conv   *convStub
	resume *resumeStub
	req    *reqStub
	alerts *alertStub
	limits *Limits
	agents []workspaces.TeamAgent
	team   *teamStub
}

// TestReplyResumesCaller pins C.4 and E.2: the target turn ends with text, a
// reply hop goes to the parked caller, and the caller resumes once with the
// reply and the chain frame.
func TestReplyResumesCaller(t *testing.T) {
	t.Parallel()
	f := newFixture(t)
	ctx := context.Background()
	ceo := f.start(t, "ceo", nil)
	ask := f.ask(t, ceo, "cfo", KindAsk)
	if ask.Next != "end_turn" || ask.Hop.Status != HopQueued {
		t.Fatalf("ask %+v", ask)
	}
	cfo := f.start(t, "cfo", ask)
	if turn, _ := f.runs.Turn(ctx, cfo.ID, 1); turn.TraceID != ask.Hop.TraceID || turn.HopID != ask.Hop.ID || turn.Depth != 1 {
		t.Fatalf("target turn %+v", turn)
	}
	f.end(t, ceo, runs.StatusComplete)
	if got, _ := f.runs.Get(ctx, ceo.ID); got.Status != runs.StatusParked || got.EndReason != runs.EndAsk {
		t.Fatalf("caller %s/%s", got.Status, got.EndReason)
	}
	f.conv.replies[cfo.ID] = "The budget is 10k."
	f.end(t, cfo, runs.StatusComplete)

	h, _ := f.svc.Hop(ctx, ask.Hop.ID)
	if h.Status != HopAnswered {
		t.Fatalf("ask status %s", h.Status)
	}
	replies, err := f.svc.queryHops(ctx, `WHERE reply_of=?`, ask.Hop.ID)
	if err != nil || len(replies) != 1 {
		t.Fatalf("replies %v %v", replies, err)
	}
	r := replies[0]
	if r.Kind != KindReply || r.Text != "The budget is 10k." || r.DeliveryState != DeliveryDelivered || r.To.RunID != ceo.ID || r.To.Turn != 2 {
		t.Fatalf("reply %+v", r)
	}
	if len(f.resume.calls) != 1 {
		t.Fatalf("resumes %d", len(f.resume.calls))
	}
	o := f.resume.calls[0]
	if o.Reason != runs.ReasonReply || o.HopID != r.ID || o.TraceID != ask.Hop.TraceID ||
		!strings.Contains(o.Prompt, "Reply from agent cfo (hop "+r.ID) || !strings.Contains(o.Prompt, "The budget is 10k.") {
		t.Fatalf("resume %+v", o)
	}
	if len(o.Path) != 1 || o.Path[0] != "ag-ceo" {
		t.Fatalf("resume path %v", o.Path)
	}
}

// TestReplyBeforeCallerEnds: a reply that comes in while the caller turn is
// still open waits; the caller parks and resumes at its turn end.
func TestReplyBeforeCallerEnds(t *testing.T) {
	t.Parallel()
	f := newFixture(t)
	ceo := f.start(t, "ceo", nil)
	ask := f.ask(t, ceo, "cfo", KindAsk)
	cfo := f.start(t, "cfo", ask)
	f.end(t, cfo, runs.StatusComplete)
	if len(f.resume.calls) != 0 {
		t.Fatal("resumed a live caller")
	}
	f.end(t, ceo, runs.StatusComplete)
	if len(f.resume.calls) != 1 || !strings.Contains(f.resume.calls[0].Prompt, "ended the turn with no reply") {
		t.Fatalf("resumes %+v", f.resume.calls)
	}
}

// TestFailedTargetReply: a target that fails gives the caller a failure reply.
func TestFailedTargetReply(t *testing.T) {
	t.Parallel()
	f := newFixture(t)
	ctx := context.Background()
	ceo := f.start(t, "ceo", nil)
	ask := f.ask(t, ceo, "cfo", KindAsk)
	cfo := f.start(t, "cfo", ask)
	f.end(t, ceo, runs.StatusComplete)
	f.end(t, cfo, runs.StatusFailed)
	if h, _ := f.svc.Hop(ctx, ask.Hop.ID); h.Status != HopFailed {
		t.Fatalf("ask status %s", h.Status)
	}
	if len(f.resume.calls) != 1 || !strings.Contains(f.resume.calls[0].Prompt, "cfo did not answer") {
		t.Fatalf("resumes %+v", f.resume.calls)
	}
}

// TestLaunchFailedReply: a target that does not launch (budget) fails the
// hop and gives the caller a failure reply.
func TestLaunchFailedReply(t *testing.T) {
	t.Parallel()
	f := newFixture(t)
	ctx := context.Background()
	ceo := f.start(t, "ceo", nil)
	ask := f.ask(t, ceo, "cfo", KindAsk)
	f.end(t, ceo, runs.StatusComplete)
	if err := f.svc.LaunchFailed(ctx, ask.Hop.ID, runs.ErrBudgetExceeded); err != nil {
		t.Fatal(err)
	}
	if h, _ := f.svc.Hop(ctx, ask.Hop.ID); h.Status != HopFailed || h.RefuseReason != RefuseBudget {
		t.Fatalf("hop %+v", h)
	}
	if len(f.resume.calls) != 1 || !strings.Contains(f.resume.calls[0].Prompt, "over its budget") {
		t.Fatalf("resumes %+v", f.resume.calls)
	}
}

// TestAskRefusesArchivedAgent: an ask to an archived agent is refused with
// the code archived. A launch that fails on an archived job fails the hop.
func TestAskRefusesArchivedAgent(t *testing.T) {
	t.Parallel()
	f := newFixture(t)
	ctx := context.Background()
	f.agents[1].Archived = true // cfo
	ceo := f.start(t, "ceo", nil)
	_, err := f.svc.Ask(ctx, AskOpts{Workspace: "ws1", To: "cfo", Kind: KindAsk, Text: "Question",
		Actor: &tools.Actor{Kind: EndAgent, RunID: ceo.ID, WorkspaceID: "ws1"}})
	var ce *Error
	if !errors.As(err, &ce) || ce.Code != CodeArchived || ce.Reason != RefuseArchived || !strings.Contains(ce.Message, "archived") {
		t.Fatalf("err %v", err)
	}
	f.agents[1].Archived = false
	ask := f.ask(t, ceo, "cfo", KindAsk)
	f.end(t, ceo, runs.StatusComplete)
	if err := f.svc.LaunchFailed(ctx, ask.Hop.ID, runs.ErrJobArchived); err != nil {
		t.Fatal(err)
	}
	if h, _ := f.svc.Hop(ctx, ask.Hop.ID); h.Status != HopFailed || h.RefuseReason != RefuseArchived {
		t.Fatalf("hop %+v", h)
	}
}

// TestHandoffNoReply: a hand-off does not park the caller and has no reply.
// The hop is done after the first target turn.
func TestHandoffNoReply(t *testing.T) {
	t.Parallel()
	f := newFixture(t)
	ctx := context.Background()
	ceo := f.start(t, "ceo", nil)
	ho := f.ask(t, ceo, "legal", KindHandoff)
	if ho.Next != "" {
		t.Fatalf("hand-off next %q", ho.Next)
	}
	legal := f.start(t, "legal", ho)
	f.end(t, ceo, runs.StatusComplete)
	if st := f.status(t, ceo.ID); st != runs.StatusComplete {
		t.Fatalf("caller %s", st)
	}
	f.end(t, legal, runs.StatusComplete)
	if h, _ := f.svc.Hop(ctx, ho.Hop.ID); h.Status != HopDone {
		t.Fatalf("hand-off status %s", h.Status)
	}
	if replies, _ := f.svc.queryHops(ctx, `WHERE reply_of=?`, ho.Hop.ID); len(replies) != 0 || len(f.resume.calls) != 0 {
		t.Fatalf("replies %d resumes %d", len(replies), len(f.resume.calls))
	}
}

// TestParkedTargetKeepsAsk: a target that asks in turn parks; its ask stays
// open until the target ends a turn with no open ask.
func TestParkedTargetKeepsAsk(t *testing.T) {
	t.Parallel()
	f := newFixture(t)
	ctx := context.Background()
	ceo := f.start(t, "ceo", nil)
	a1 := f.ask(t, ceo, "cfo", KindAsk)
	cfo := f.start(t, "cfo", a1)
	f.end(t, ceo, runs.StatusComplete)
	a2 := f.ask(t, cfo, "legal", KindAsk)
	if a2.Hop.Depth != 2 || a2.Hop.TraceID != a1.Hop.TraceID {
		t.Fatalf("second hop %+v", a2.Hop)
	}
	f.end(t, cfo, runs.StatusComplete)
	if st := f.status(t, cfo.ID); st != runs.StatusParked {
		t.Fatalf("target %s", st)
	}
	if h, _ := f.svc.Hop(ctx, a1.Hop.ID); h.Status != HopRunning {
		t.Fatalf("first ask %s", h.Status)
	}
	// A cycle back to ceo is refused.
	if _, err := f.svc.Ask(ctx, AskOpts{Workspace: "ws1", To: "ceo", Text: "x", Actor: &tools.Actor{Kind: EndAgent, RunID: cfo.ID}}); err == nil {
		t.Fatal("cycle allowed")
	}
}

// heldAsk builds ceo → cfo → legal with max_hops 1, so the ask to legal is
// held for a person.
func (f *fixture) heldAsk(t *testing.T) (cfo *runs.Run, held *AskResult) {
	t.Helper()
	f.limits.MaxHops = 1
	ceo := f.start(t, "ceo", nil)
	a1 := f.ask(t, ceo, "cfo", KindAsk)
	cfo = f.start(t, "cfo", a1)
	f.end(t, ceo, runs.StatusComplete)
	held = f.ask(t, cfo, "legal", KindAsk)
	return cfo, held
}

// TestLimitHoldsHop pins F.1: the hop at a limit is held and a chain request
// goes to the caller run.
func TestLimitHoldsHop(t *testing.T) {
	t.Parallel()
	f := newFixture(t)
	cfo, held := f.heldAsk(t)
	if !held.Held || held.Hop.Status != HopHeld || held.Next != "end_turn" || held.RequestID != "REQ"+cfo.ID || held.Hop.RefuseReason != RefuseHops {
		t.Fatalf("held %+v", held)
	}
	o := f.req.got[0]
	if o.Source != requests.SourceChain || o.HopID != held.Hop.ID || len(o.Forms) != 1 {
		t.Fatalf("request %+v", o)
	}
	if fo := o.Forms[0]; fo.Title != "Agents reached the limit of 1 hand-overs" || !strings.Contains(fo.Summary, "ceo → cfo → legal") || fo.Target != "legal" {
		t.Fatalf("form %+v", fo)
	}
	if c, _ := f.svc.chain(context.Background(), held.Hop.TraceID); c.Status != StatusHeld {
		t.Fatalf("chain %s", c.Status)
	}
}

// TestLimitDecisions pins F.2.
func TestLimitDecisions(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	for _, c := range []struct {
		decision requests.Decision
		hop      HopStatus
		chain    string
		maxHops  int
	}{
		{requests.DecisionApprove, HopQueued, StatusOpen, 2},
		{requests.DecisionReject, HopStopped, StatusStopped, 1},
		{requests.DecisionRespond, HopStopped, StatusOpen, 1},
		{requests.DecisionExpired, HopStopped, StatusStopped, 1},
	} {
		f := newFixture(t)
		_, held := f.heldAsk(t)
		r := requests.Request{HopID: held.Hop.ID, Source: requests.SourceChain, Status: requests.StatusAnswered,
			Forms: []requests.Form{{Type: requests.TypeConfirm, Answer: &requests.FormAnswer{Decision: c.decision}}}}
		if c.decision == requests.DecisionExpired {
			r.Status, r.Forms[0].Answer = requests.StatusExpired, nil
		}
		if err := f.svc.RequestDecided(ctx, r); err != nil {
			t.Fatalf("%s: %v", c.decision, err)
		}
		h, _ := f.svc.Hop(ctx, held.Hop.ID)
		ch, _ := f.svc.chain(ctx, held.Hop.TraceID)
		if h.Status != c.hop || ch.Status != c.chain || ch.Limits.MaxHops != c.maxHops {
			t.Fatalf("%s: hop %s chain %s max_hops %d", c.decision, h.Status, ch.Status, ch.Limits.MaxHops)
		}
	}
}

// TestLimitNoGrant pins F.3: no request grant refuses the hop and raises
// chain_limited.
func TestLimitNoGrant(t *testing.T) {
	t.Parallel()
	f := newFixture(t)
	f.req.plan = false
	f.limits.MaxHops = 1
	ceo := f.start(t, "ceo", nil)
	a1 := f.ask(t, ceo, "cfo", KindAsk)
	cfo := f.start(t, "cfo", a1)
	_, err := f.svc.Ask(context.Background(), AskOpts{Workspace: "ws1", To: "legal", Text: "x", Actor: &tools.Actor{Kind: EndAgent, RunID: cfo.ID}})
	var ce *Error
	if !errors.As(err, &ce) || ce.Code != CodeLimit || ce.Reason != RefuseHops || ce.HopID == "" {
		t.Fatalf("err %v", err)
	}
	if h, _ := f.svc.Hop(context.Background(), ce.HopID); h.Status != HopRefused {
		t.Fatalf("hop %s", h.Status)
	}
	if len(f.alerts.got) != 1 || f.alerts.got[0].Kind != alerts.KindChainLimited || f.alerts.got[0].TraceID != a1.Hop.TraceID {
		t.Fatalf("alerts %+v", f.alerts.got)
	}
}

// TestStopUnwinds pins C.5: the live target ends, the parked caller gets one
// stop notice, and a later ask is refused.
func TestStopUnwinds(t *testing.T) {
	t.Parallel()
	f := newFixture(t)
	ctx := context.Background()
	ceo := f.start(t, "ceo", nil)
	a1 := f.ask(t, ceo, "cfo", KindAsk)
	cfo := f.start(t, "cfo", a1)
	a2 := f.ask(t, ceo, "legal", KindHandoff)
	f.end(t, ceo, runs.StatusComplete)
	res, err := f.svc.Stop(ctx, a1.Hop.TraceID, "user", "Wrong plan.")
	if err != nil {
		t.Fatal(err)
	}
	if len(res.KilledRuns) != 1 || res.KilledRuns[0] != cfo.ID || len(res.CancelledHops) != 1 || res.CancelledHops[0] != a2.Hop.ID ||
		len(res.Unwinding) != 1 || res.Unwinding[0] != ceo.ID {
		t.Fatalf("stop %+v", res)
	}
	if f.status(t, cfo.ID) == runs.StatusRunning {
		t.Fatal("target still running")
	}
	if len(f.resume.calls) != 1 || !strings.Contains(f.resume.calls[0].Prompt, stoppedReplyText) {
		t.Fatalf("resumes %+v", f.resume.calls)
	}
	_, err = f.svc.Ask(ctx, AskOpts{Workspace: "ws1", To: "legal", Text: "again", Actor: &tools.Actor{Kind: EndAgent, RunID: ceo.ID}})
	var ce *Error
	if !errors.As(err, &ce) || ce.Code != CodeStopped {
		t.Fatalf("ask after stop: %v", err)
	}
}

// TestDoctorRateHits pins chain_rate_hits: three rate refusals of one pair in
// 24 h give one finding.
func TestDoctorRateHits(t *testing.T) {
	t.Parallel()
	f := newFixture(t)
	f.limits.PairPerHour = 1
	ceo := f.start(t, "ceo", nil)
	f.ask(t, ceo, "cfo", KindAsk)
	for i := range 3 {
		if got := f.svc.Doctor(context.Background()); len(got) != 0 {
			t.Fatalf("finding after %d refusals: %+v", i, got)
		}
		_, err := f.svc.Ask(context.Background(), AskOpts{Workspace: "ws1", To: "cfo", Text: "Again?", Actor: &tools.Actor{Kind: EndAgent, RunID: ceo.ID}})
		var ce *Error
		if !errors.As(err, &ce) || ce.Reason != RefuseRate {
			t.Fatalf("ask %d: %v", i, err)
		}
	}
	got := f.svc.Doctor(context.Background())
	if len(got) != 1 || got[0].Code != "chain_rate_hits" || !strings.Contains(got[0].Message, "ceo asked agent cfo too often 3 times") {
		t.Fatalf("findings %+v", got)
	}
}

func newFixture(t *testing.T) *fixture {
	t.Helper()
	st, err := storetest.OpenPath(filepath.Join(t.TempDir(), "t.db"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { st.Close() })
	now := time.Now().UTC().Format(time.RFC3339Nano)
	limits := workspaces.DefaultChainLimits()
	team := &teamStub{limits: &limits, jobs: map[string]workspaces.JobHandoff{}}
	for _, n := range []string{"ceo", "cfo", "legal", "ops"} {
		if _, err := st.DB().Exec(`INSERT INTO job_index (id, workspace_id, name, path, kind, updated_at) VALUES (?,?,?,?,?,?)`,
			"ag-"+n, "ws1", n, "agents/"+n+"/AGENT.md", "agent", now); err != nil {
			t.Fatal(err)
		}
		a := workspaces.TeamAgent{ID: "ag-" + n, WorkspaceID: "ws1", Name: n, Description: n}
		if n == "ops" {
			a.Team = &job.TeamYAML{CanAsk: []string{"legal"}}
		}
		team.agents = append(team.agents, a)
	}
	f := &fixture{runs: runs.New(st, nil, nil), conv: &convStub{replies: map[string]string{}}, resume: &resumeStub{},
		req: &reqStub{plan: true}, alerts: &alertStub{}, limits: &limits, agents: team.agents, team: team}
	f.svc = NewService(st, team, f.conv, f.runs, f.req, nil)
	f.svc.WithAlerts(f.alerts)
	f.runs.SetParker(runs.NewParker(f.runs, f.resume, f.svc))
	return f
}

// start creates a running agent run, as the queue does for a hop.
func (f *fixture) start(t *testing.T, agent string, h *AskResult) *runs.Run {
	t.Helper()
	o := runs.CreateOpts{WorkspaceID: "ws1", JobID: "ag-" + agent, JobName: agent, Kind: runs.KindAgent, Harness: "claude", SessionID: "s-" + agent}
	if h != nil {
		o.TraceID, o.HopID, o.ChainPath = h.Hop.TraceID, h.Hop.ID, h.Hop.pathIDs
	}
	run, err := f.runs.Create(context.Background(), o)
	if err != nil {
		t.Fatal(err)
	}
	if h != nil {
		if err := f.svc.Bind(context.Background(), h.Hop.ID, run.ID, 1); err != nil {
			t.Fatal(err)
		}
	}
	return run
}

func (f *fixture) ask(t *testing.T, from *runs.Run, to string, kind Kind) *AskResult {
	t.Helper()
	res, err := f.svc.Ask(context.Background(), AskOpts{Workspace: "ws1", To: to, Kind: kind, Text: "Question for " + to,
		Actor: &tools.Actor{Kind: EndAgent, RunID: from.ID, WorkspaceID: "ws1"}})
	if err != nil {
		t.Fatal(err)
	}
	return res
}

func (f *fixture) end(t *testing.T, run *runs.Run, st runs.Status) {
	t.Helper()
	if err := f.runs.Terminate(context.Background(), run.ID, st, runs.EndResult, nil); err != nil {
		t.Fatal(err)
	}
}

func (f *fixture) status(t *testing.T, id string) runs.Status {
	t.Helper()
	r, err := f.runs.Get(context.Background(), id)
	if err != nil {
		t.Fatal(err)
	}
	return r.Status
}

func TestAskRoomNames(t *testing.T) {
	t.Parallel()
	if got := pairAddress(frame{kind: EndAgent, agent: "a"}, "ws1", "b"); got.Room != "a→b" {
		t.Errorf("agent room = %q want a→b", got.Room)
	}
	if got := pairAddress(frame{kind: EndJob, job: "ceo/digest"}, "ws1", "ceo"); got.Room != "ceo/digest→ceo" {
		t.Errorf("job room = %q want ceo/digest→ceo", got.Room)
	}
	if got := pairAddress(frame{kind: EndAssistant}, "ws1", "b"); got.Room != "ws1#b" {
		t.Errorf("assistant room = %q want ws1#b", got.Room)
	}
}

// startJob creates a running job run of a job that the owner agent owns.
func (f *fixture) startJob(t *testing.T, name string, o runs.CreateOpts) *runs.Run {
	t.Helper()
	id := "jb-" + strings.ReplaceAll(name, "/", "-")
	f.team.jobs[id] = workspaces.JobHandoff{JobID: id, Job: name, OwnerID: "ag-" + strings.SplitN(name, "/", 2)[0]}
	_, err := f.svc.st.DB().Exec(`INSERT OR IGNORE INTO job_index (id, workspace_id, name, path, kind, owner_id, updated_at) VALUES (?,?,?,?,?,?,?)`,
		id, "ws1", name, name+"/JOB.md", "job", "ag-"+strings.SplitN(name, "/", 2)[0], time.Now().UTC().Format(time.RFC3339Nano))
	if err != nil {
		t.Fatal(err)
	}
	o.WorkspaceID, o.JobID, o.JobName, o.Kind, o.Harness, o.SessionID = "ws1", id, name, runs.KindJob, "claude", "s-"+id
	run, err := f.runs.Create(context.Background(), o)
	if err != nil {
		t.Fatal(err)
	}
	return run
}

func TestLaunchTrace(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	f := newFixture(t)
	root := f.start(t, "ceo", nil)
	ask := f.ask(t, root, "cfo", KindAsk)
	nested := f.start(t, "cfo", ask)
	digest := f.startJob(t, "ceo/digest", runs.CreateOpts{})
	bare := f.startJob(t, "ceo/bare", runs.CreateOpts{})
	if _, err := f.svc.st.DB().Exec(`DELETE FROM run_turns WHERE run_id=?`, bare.ID); err != nil {
		t.Fatal(err)
	}
	foreign := f.start(t, "legal", nil)
	if _, err := f.svc.st.DB().Exec(`UPDATE runs SET workspace_id='ws2' WHERE id=?`, foreign.ID); err != nil {
		t.Fatal(err)
	}

	tests := []struct {
		name      string
		actor     *tools.Actor
		wantTrace string
		wantPath  []string
	}{
		{"nil actor", nil, "", nil},
		{"assistant", &tools.Actor{Kind: EndAssistant, Conversation: "c1"}, "", nil},
		{"human run id", &tools.Actor{Kind: EndAgent}, "", nil},
		{"agent root", &tools.Actor{Kind: EndAgent, RunID: root.ID}, root.TraceID, []string{"jb-new"}},
		{"agent in chain", &tools.Actor{Kind: EndAgent, RunID: nested.ID}, ask.Hop.TraceID, []string{"ag-ceo", "jb-new"}},
		{"job root", &tools.Actor{Kind: "job", RunID: digest.ID}, digest.TraceID, []string{"jb-new"}},
		{"job no turn row", &tools.Actor{Kind: "job", RunID: bare.ID}, bare.TraceID, []string{"jb-new"}},
		{"other workspace", &tools.Actor{Kind: EndAgent, RunID: foreign.ID}, "", nil},
	}
	for _, tc := range tests {
		trace, path, err := f.svc.LaunchTrace(ctx, tc.actor, "ws1", "jb-new")
		if err != nil || trace != tc.wantTrace || !slices.Equal(path, tc.wantPath) {
			t.Errorf("%s: got %q %v %v; want %q %v", tc.name, trace, path, err, tc.wantTrace, tc.wantPath)
		}
	}

	if _, err := f.svc.Stop(ctx, ask.Hop.TraceID, "user", "Stop."); err != nil {
		t.Fatal(err)
	}
	_, _, err := f.svc.LaunchTrace(ctx, &tools.Actor{Kind: EndAgent, RunID: root.ID}, "ws1", "jb-new")
	var ce *Error
	if !errors.As(err, &ce) || ce.Code != CodeStopped {
		t.Fatalf("stopped chain: %v", err)
	}
}

func TestForRunJobTurn(t *testing.T) {
	t.Parallel()
	f, root, job := chainWithJobTurn(t)
	rc, err := f.svc.ForRun(context.Background(), job.ID)
	if err != nil || rc == nil {
		t.Fatalf("for run: %v %v", rc, err)
	}
	if rc.TraceID != root.TraceID || rc.Depth != 0 || !slices.Equal(rc.Path, []string{"ceo/digest"}) || rc.Usage.Turns != 2 {
		t.Fatalf("job chain %+v", rc)
	}
}

func TestChainRunsKind(t *testing.T) {
	t.Parallel()
	f, root, job := chainWithJobTurn(t)
	got, err := f.svc.Runs(context.Background(), root.TraceID)
	if err != nil {
		t.Fatal(err)
	}
	kinds := map[string]string{}
	for _, r := range got {
		kinds[r.ID] = r.Kind
	}
	if kinds[root.ID] != "agent" || kinds[job.ID] != "job" || len(kinds) != 2 {
		t.Fatalf("kinds %v", kinds)
	}
}

// jobAsk sends from a job run. The text changes after each send, so a call
// is not an idempotent repeat of the one before.
func (f *fixture) jobAsk(run *runs.Run, to string, kind Kind) (*AskResult, error) {
	return f.svc.Ask(context.Background(), AskOpts{Workspace: "ws1", To: to, Kind: kind, Text: fmt.Sprintf("Work for %s %d", to, len(f.conv.sent)),
		Actor: &tools.Actor{Kind: EndJob, RunID: run.ID, WorkspaceID: "ws1"}})
}

func TestJobHandoffToOwner(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	f := newFixture(t)
	digest := f.startJob(t, "ceo/digest", runs.CreateOpts{})
	res, err := f.jobAsk(digest, "ceo", KindHandoff)
	if err != nil {
		t.Fatal(err)
	}
	h, err := f.svc.Hop(ctx, res.Hop.ID)
	if err != nil {
		t.Fatal(err)
	}
	if h.From.Kind != EndJob || h.From.Agent != "ceo" || h.From.Job != "ceo/digest" || h.From.JobID != digest.JobID || h.Depth != 1 || res.Next != "" {
		t.Fatalf("hop %+v next %q", h.From, res.Next)
	}
	c, _, err := f.svc.Get(ctx, h.TraceID)
	if err != nil || c.RootKind != EndJob || c.RootJob != "ceo/digest" || c.RootAgent != "ceo" {
		t.Fatalf("chain %+v %v", c, err)
	}
	if len(f.conv.sent) != 1 || !strings.HasPrefix(f.conv.sent[0].Text, "Job ceo/digest (for ceo) hands this work to you") ||
		f.conv.sent[0].Address.Room != "ceo/digest→ceo" {
		t.Fatalf("sent %+v", f.conv.sent)
	}
	ceo := f.start(t, "ceo", res)
	if ceo.TraceID != h.TraceID {
		t.Fatalf("target trace %s", ceo.TraceID)
	}
	f.end(t, digest, runs.StatusComplete)
	f.end(t, ceo, runs.StatusComplete)
	if h, _ := f.svc.Hop(ctx, res.Hop.ID); h.Status != HopDone || len(f.resume.calls) != 0 {
		t.Fatalf("hop %s resumes %d", h.Status, len(f.resume.calls))
	}
	// A repeat of the same call is idempotent.
	again, err := f.svc.Ask(ctx, AskOpts{Workspace: "ws1", To: "ceo", Kind: KindHandoff, Text: "Work for ceo 0",
		Actor: &tools.Actor{Kind: EndJob, RunID: digest.ID, WorkspaceID: "ws1"}})
	if err != nil || again.Hop.ID != res.Hop.ID {
		t.Fatalf("repeat %+v %v", again, err)
	}
}

func TestHopWireJobFields(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	f := newFixture(t)
	root := f.start(t, "ceo", nil)
	agentHop := f.ask(t, root, "cfo", KindHandoff)
	digest := f.startJob(t, "ceo/digest", runs.CreateOpts{})
	res, err := f.jobAsk(digest, "ceo", KindHandoff)
	if err != nil {
		t.Fatal(err)
	}
	f.start(t, "ceo", res)
	if _, err := f.svc.st.DB().Exec(`UPDATE job_index SET name='ceo/brief' WHERE id=?`, digest.JobID); err != nil {
		t.Fatal(err)
	}
	_, hops, err := f.svc.Get(ctx, res.Hop.TraceID)
	if err != nil || len(hops) != 1 || hops[0].From.Job != "ceo/brief" || hops[0].From.JobID != digest.JobID {
		t.Fatalf("chain hops %+v %v", hops, err)
	}
	rc, err := f.svc.ForRun(ctx, digest.ID)
	if err != nil || rc == nil || len(rc.Out) != 1 {
		t.Fatalf("for run %+v %v", rc, err)
	}
	for _, h := range []Hop{res.Hop, agentHop.Hop} {
		got, err := f.svc.Hop(ctx, h.ID)
		if err != nil {
			t.Fatal(err)
		}
		b, _ := json.Marshal(got.From)
		hasJob := strings.Contains(string(b), `"job"`) || strings.Contains(string(b), `"job_id"`)
		if hasJob != (got.From.Kind == EndJob) {
			t.Errorf("hop %s from %s", got.ID, b)
		}
	}
}

func TestJobHandoffTeam(t *testing.T) {
	t.Parallel()
	f := newFixture(t)
	x := f.startJob(t, "ops/x", runs.CreateOpts{})
	for _, to := range []string{"legal", "ops"} {
		if _, err := f.jobAsk(x, to, KindHandoff); err != nil {
			t.Fatalf("to %s: %v", to, err)
		}
	}
	_, err := f.jobAsk(x, "cfo", KindHandoff)
	ce := chainErr(t, err, CodeForbidden, RefuseTeam)
	if !strings.Contains(ce.Message, "The team.can_ask list of ops does not include cfo.") {
		t.Fatalf("message %q", ce.Message)
	}
	if h, _ := f.svc.Hop(context.Background(), ce.HopID); h.Status != HopRefused {
		t.Fatalf("hop %s", h.Status)
	}
}

func TestJobHandoffOwnerChainsOff(t *testing.T) {
	t.Parallel()
	f := newFixture(t)
	off := false
	for i := range f.team.agents {
		if f.team.agents[i].Name == "ops" {
			f.team.agents[i].Team = &job.TeamYAML{CanAsk: []string{"legal"}, Chains: &off}
		}
	}
	x := f.startJob(t, "ops/x", runs.CreateOpts{})
	_, err := f.jobAsk(x, "ops", KindHandoff)
	_ = chainErr(t, err, CodeUnavailable, RefuseDisabled)
	_, err = f.jobAsk(x, "legal", KindHandoff)
	ce := chainErr(t, err, CodeUnavailable, RefuseDisabled)
	if !strings.Contains(ce.Message, "does not take part in chains") {
		t.Fatalf("message %q", ce.Message)
	}
}

func TestJobHandoffWorkspaceOff(t *testing.T) {
	t.Parallel()
	f := newFixture(t)
	f.team.disabled = true
	_, err := f.jobAsk(f.startJob(t, "ceo/digest", runs.CreateOpts{}), "ceo", KindHandoff)
	_ = chainErr(t, err, CodeUnavailable, RefuseDisabled)
}

func TestJobHandoffGate(t *testing.T) {
	t.Parallel()
	yes, no := true, false
	manual := &runs.TriggerCapture{Connector: "manual", EventID: "ev1", Source: runs.TriggerManual}
	event := &runs.TriggerCapture{Connector: "email", EventID: "ev2"}
	tests := []struct {
		name    string
		setting *bool
		routed  bool
		trigger *runs.TriggerCapture
		want    bool
	}{
		{"none", nil, false, nil, true},
		{"none routed", nil, true, nil, false},
		{"none event run", nil, false, event, false},
		{"none manual run of event", nil, false, manual, false},
		{"true routed", &yes, true, event, true},
		{"true", &yes, false, nil, true},
		{"false", &no, false, nil, false},
		{"false event run", &no, false, event, false},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			f := newFixture(t)
			x := f.startJob(t, "ceo/digest", runs.CreateOpts{Trigger: tc.trigger})
			f.team.jobs[x.JobID] = workspaces.JobHandoff{JobID: x.JobID, Job: "ceo/digest", OwnerID: "ag-ceo", Setting: tc.setting, Routed: tc.routed}
			res, err := f.jobAsk(x, "ceo", KindHandoff)
			if tc.want {
				if err != nil || res.Hop.Status != HopQueued {
					t.Fatalf("got %+v %v", res, err)
				}
				return
			}
			ce := chainErr(t, err, CodeForbidden, RefuseJobHandoff)
			h, herr := f.svc.Hop(context.Background(), ce.HopID)
			if herr != nil || h.Status != HopRefused || h.RefuseReason != RefuseJobHandoff {
				t.Fatalf("hop %+v %v", h, herr)
			}
			if tc.setting != nil && !strings.Contains(ce.Message, "turned off team.handoff") {
				t.Fatalf("message %q", ce.Message)
			}
		})
	}
}

func TestJobAskRefused(t *testing.T) {
	t.Parallel()
	f := newFixture(t)
	x := f.startJob(t, "ceo/digest", runs.CreateOpts{})
	_, err := f.jobAsk(x, "ceo", KindAsk)
	ce := chainErr(t, err, CodeForbidden, "")
	if !strings.Contains(ce.Message, "cannot ask an agent and wait") {
		t.Fatalf("message %q", ce.Message)
	}
	var n int
	if err := f.svc.st.DB().QueryRow(`SELECT (SELECT COUNT(*) FROM chain_hops) + (SELECT COUNT(*) FROM chains)`).Scan(&n); err != nil || n != 0 {
		t.Fatalf("rows %d %v", n, err)
	}
}

func TestJobHandoffPairRate(t *testing.T) {
	t.Parallel()
	f := newFixture(t)
	f.limits.PairPerHour = 2
	ops := f.start(t, "ops", nil)
	f.ask(t, ops, "legal", KindAsk)
	x := f.startJob(t, "ops/x", runs.CreateOpts{})
	if _, err := f.jobAsk(x, "legal", KindHandoff); err != nil {
		t.Fatal(err)
	}
	_, err := f.jobAsk(x, "legal", KindHandoff)
	ce := chainErr(t, err, CodeRate, RefuseRate)
	if !strings.Contains(ce.Message, "Agent ops and its jobs gave work to legal 2 times") {
		t.Fatalf("message %q", ce.Message)
	}
	y := f.startJob(t, "ops/y", runs.CreateOpts{})
	for i := range 2 {
		if _, err := f.jobAsk(y, "ops", KindHandoff); err != nil {
			t.Fatalf("job to owner %d: %v", i, err)
		}
	}
	_, err = f.jobAsk(y, "ops", KindHandoff)
	_ = chainErr(t, err, CodeRate, RefuseRate)
}

func TestJobHandoffLimit(t *testing.T) {
	t.Parallel()
	t.Run("held", func(t *testing.T) {
		t.Parallel()
		f := newFixture(t)
		f.limits.MaxTurns = 1
		x := f.startJob(t, "ceo/digest", runs.CreateOpts{})
		res, err := f.jobAsk(x, "ceo", KindHandoff)
		if err != nil {
			t.Fatal(err)
		}
		if !res.Held || res.Next != "end_turn" || res.Hop.Status != HopHeld || res.Message != heldMessage("ceo", res.Hop.ID) {
			t.Fatalf("held %+v", res)
		}
		if len(f.req.got) != 1 || f.req.got[0].HopID != res.Hop.ID {
			t.Fatalf("requests %+v", f.req.got)
		}
	})
	t.Run("no grant", func(t *testing.T) {
		t.Parallel()
		f := newFixture(t)
		f.req.plan = false
		f.limits.MaxTurns = 1
		x := f.startJob(t, "ceo/digest", runs.CreateOpts{})
		_, err := f.jobAsk(x, "ceo", KindHandoff)
		_ = chainErr(t, err, CodeLimit, RefuseTurns)
		if len(f.alerts.got) != 1 || f.alerts.got[0].JobID != x.JobID {
			t.Fatalf("alerts %+v", f.alerts.got)
		}
	})
}

func TestJobHandoffCycle(t *testing.T) {
	t.Parallel()
	f := newFixture(t)
	f.limits.PairPerHour = 50
	ceo := f.start(t, "ceo", nil)
	a := f.ask(t, ceo, "ops", KindAsk)
	ops := f.start(t, "ops", a)
	trace, path, err := f.svc.LaunchTrace(context.Background(), &tools.Actor{Kind: EndAgent, RunID: ops.ID}, "ws1", "jb-ops-x")
	if err != nil {
		t.Fatal(err)
	}
	x := f.startJob(t, "ops/x", runs.CreateOpts{TraceID: trace, ChainPath: path})
	// ceo waits for ops in this chain, so a job of ops cannot give work to ceo.
	f.team.agents[3].Team = &job.TeamYAML{CanAsk: []string{"ceo", "legal"}}
	_, err = f.jobAsk(x, "ceo", KindHandoff)
	ce := chainErr(t, err, CodeCycle, RefuseCycle)
	if !strings.Contains(ce.Message, "ceo wait for a reply in this chain") || !strings.HasSuffix(ce.Message, "hand it to ops.") {
		t.Fatalf("message %q", ce.Message)
	}
	if _, err := f.jobAsk(x, "ops", KindHandoff); err != nil {
		t.Fatalf("to owner: %v", err)
	}
}

// TestJobLoopStops: an owner and its job hand work to each other in a loop.
// Each limit stops it in turn.
func TestJobLoopStops(t *testing.T) {
	t.Parallel()
	tests := []struct {
		name   string
		limits Limits
		hop    int
		code   string
		reason RefuseReason
	}{
		{"hops", Limits{}, 6, CodeLimit, RefuseHops},
		{"turns", Limits{MaxHops: 50}, 10, CodeLimit, RefuseTurns},
		{"rate", Limits{MaxHops: 50, MaxTurns: 100}, 11, CodeRate, RefuseRate},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			f := newFixture(t)
			f.req.plan = false
			if tc.limits.MaxHops != 0 {
				f.limits.MaxHops = tc.limits.MaxHops
			}
			if tc.limits.MaxTurns != 0 {
				f.limits.MaxTurns = tc.limits.MaxTurns
			}
			ctx := context.Background()
			owner := f.start(t, "ceo", nil)
			for n := 1; ; n++ {
				trace, path, err := f.svc.LaunchTrace(ctx, &tools.Actor{Kind: EndAgent, RunID: owner.ID}, "ws1", "jb-ceo-digest")
				if err != nil {
					t.Fatal(err)
				}
				x := f.startJob(t, "ceo/digest", runs.CreateOpts{TraceID: trace, ChainPath: path})
				res, err := f.jobAsk(x, "ceo", KindHandoff)
				if n == tc.hop {
					_ = chainErr(t, err, tc.code, tc.reason)
					return
				}
				if err != nil {
					t.Fatalf("hop %d: %v", n, err)
				}
				owner = f.start(t, "ceo", res)
			}
		})
	}
}

func TestJobHandoffHint(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	f := newFixture(t)
	x := f.startJob(t, "ops/x", runs.CreateOpts{})
	opts := runs.LaunchOpts{CreateOpts: runs.CreateOpts{WorkspaceID: "ws1", JobID: x.JobID}}
	got := f.svc.PromptHint(ctx, opts)
	if !strings.HasPrefix(got, "## Pass work on\nThis job runs for agent ops.") || !strings.Contains(got, "You can also give work to: legal.") {
		t.Fatalf("hint %q", got)
	}
	f.team.jobs[x.JobID] = workspaces.JobHandoff{JobID: x.JobID, Job: "ops/x", OwnerID: "ag-ops", Routed: true}
	cases := map[string]runs.LaunchOpts{
		"routed":  opts,
		"event":   {CreateOpts: runs.CreateOpts{WorkspaceID: "ws1", JobID: x.JobID, Trigger: &runs.TriggerCapture{EventID: "e"}}},
		"resume":  {CreateOpts: runs.CreateOpts{WorkspaceID: "ws1", JobID: x.JobID}, ResumeSessionID: "s1"},
		"agent":   {CreateOpts: runs.CreateOpts{WorkspaceID: "ws1", JobID: "ag-ops", Kind: runs.KindAgent}},
		"unknown": {CreateOpts: runs.CreateOpts{WorkspaceID: "ws1", JobID: "nope"}},
	}
	for name, o := range cases {
		if h := f.svc.PromptHint(ctx, o); h != "" {
			t.Errorf("%s: hint %q", name, h)
		}
	}
}

// chainWithJobTurn builds a chain with an agent root and a job run that the
// root started on the same trace.
func chainWithJobTurn(t *testing.T) (*fixture, *runs.Run, *runs.Run) {
	t.Helper()
	f := newFixture(t)
	root := f.start(t, "ceo", nil)
	f.ask(t, root, "cfo", KindAsk)
	trace, path, err := f.svc.LaunchTrace(context.Background(), &tools.Actor{Kind: EndAgent, RunID: root.ID}, "ws1", "jb-ceo-digest")
	if err != nil {
		t.Fatal(err)
	}
	job := f.startJob(t, "ceo/digest", runs.CreateOpts{TraceID: trace, ChainPath: path})
	return f, root, job
}

func chainErr(t *testing.T, err error, code string, reason RefuseReason) *Error {
	t.Helper()
	var ce *Error
	if !errors.As(err, &ce) || ce.Code != code || ce.Reason != reason {
		t.Fatalf("err %v; want %s/%q", err, code, reason)
	}
	return ce
}
