package runs_test

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/trebi-ai/trebi/internal/entitle"
	"github.com/trebi-ai/trebi/internal/launch"
	"github.com/trebi-ai/trebi/internal/requests"
	"github.com/trebi-ai/trebi/internal/runs"
	"github.com/trebi-ai/trebi/internal/tools"
	"github.com/trebi-ai/trebi/internal/waittest"
)

// proGrant grants requests while pro is true.
type proGrant struct{ pro bool }

func (g proGrant) Entitlement() entitle.State {
	if !g.pro {
		return entitle.State{Linked: true, Plan: "free"}
	}
	return entitle.State{Linked: true, Plan: "pro_cloud", Features: []entitle.Feature{entitle.Requests}}
}

// TestStepRunNeverParks: a command step cannot open a request, and an item of
// another gate does not park the run or run the steps again.
func TestStepRunNeverParks(t *testing.T) {
	dir := t.TempDir()
	ran, open := filepath.Join(dir, "ran"), filepath.Join(dir, "open")
	p := promptFixture(t, stepText(
		"id: a\n    run: echo x >> "+ran,
		"id: b\n    run: while [ ! -f "+open+" ]; do sleep 0.02; done",
	), fakeDone, nil)
	ctx := context.Background()
	req := requests.NewService(p.st, p.svc, proGrant{true}, requests.NewReportStore(t.TempDir()), requests.Options{})
	ask := &readyGate{name: runs.GateAsk, d: []runs.ParkDelivery{{Gate: runs.GateAsk, Prompt: "reply", Reason: runs.ReasonReply}}}
	p.svc.SetParker(runs.NewParker(p.svc, launch.NewLauncher(p.wss, p.svc), req, ask))

	run := launchPrompt(t, p)
	waittest.Until(t, "step b to start", func() bool { return len(stepRows(t, p.svc, run.ID)) == 2 })
	form := requests.CreateOpts{Forms: []requests.FormOpts{{Type: requests.TypeConfirm, Title: "Send?"}}}
	if _, err := req.Create(ctx, tools.Actor{RunID: run.ID}, form); !errors.Is(err, requests.ErrStepRun) {
		t.Fatalf("a request of a command step: %v, want ErrStepRun", err)
	}
	if err := os.WriteFile(open, nil, 0o600); err != nil {
		t.Fatal(err)
	}
	if done := waitTerminal(t, p.svc, run.ID); done.Status != runs.StatusComplete {
		t.Fatalf("run: %s/%s", done.Status, done.EndReason)
	}
	if _, err := p.svc.Deliver(ctx, run.ID); err != nil {
		t.Fatal(err)
	}
	list, err := p.svc.List(ctx, runs.ListOpts{Limit: 10})
	if err != nil {
		t.Fatal(err)
	}
	raw, err := os.ReadFile(ran)
	if err != nil {
		t.Fatal(err)
	}
	if n := strings.Count(string(raw), "x"); n != 1 || len(list) != 1 {
		t.Fatalf("step a ran %d times in %d runs, want 1 time in 1 run", n, len(list))
	}
}
