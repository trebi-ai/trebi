package chains

import (
	"context"
	"errors"
	"strings"
	"testing"

	"github.com/trebi-ai/trebi/internal/job"
	"github.com/trebi-ai/trebi/internal/runs"
)

func TestMayFollowUp(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	ceoRun := func(f *fixture) *runs.Run { return f.start(t, "ceo", nil) }
	find := func(f *fixture, name string) int {
		for i := range f.team.agents {
			if f.team.agents[i].Name == name {
				return i
			}
		}
		t.Fatalf("no agent %s", name)
		return -1
	}

	t.Run("person allowed", func(t *testing.T) {
		f := newFixture(t)
		if err := f.svc.MayFollowUp(ctx, FollowUpCaller{Actor: "person"}, f.agents[find(f, "cfo")]); err != nil {
			t.Fatal(err)
		}
	})
	for _, actor := range []string{"assistant", "mcp", "cli"} {
		t.Run(actor+" allowed", func(t *testing.T) {
			f := newFixture(t)
			if err := f.svc.MayFollowUp(ctx, FollowUpCaller{Actor: actor}, f.agents[find(f, "cfo")]); err != nil {
				t.Fatal(err)
			}
		})
	}
	t.Run("agent itself allowed", func(t *testing.T) {
		f := newFixture(t)
		i := find(f, "ceo")
		f.team.agents[i].Team = &job.TeamYAML{CanAsk: []string{"cfo"}}
		run := ceoRun(f)
		if err := f.svc.MayFollowUp(ctx, FollowUpCaller{Actor: EndAgent, RunID: run.ID}, f.agents[i]); err != nil {
			t.Fatal(err)
		}
	})
	t.Run("agent other team allows", func(t *testing.T) {
		f := newFixture(t)
		run := ceoRun(f)
		if err := f.svc.MayFollowUp(ctx, FollowUpCaller{Actor: EndAgent, RunID: run.ID}, f.agents[find(f, "cfo")]); err != nil {
			t.Fatal(err)
		}
	})
	t.Run("agent other team refuses", func(t *testing.T) {
		f := newFixture(t)
		i := find(f, "ceo")
		f.team.agents[i].Team = &job.TeamYAML{CanAsk: []string{"cfo"}}
		run := ceoRun(f)
		err := f.svc.MayFollowUp(ctx, FollowUpCaller{Actor: EndAgent, RunID: run.ID}, f.agents[find(f, "legal")])
		var ce *Error
		if !errors.As(err, &ce) || ce.Code != CodeForbidden || ce.Reason != RefuseTeam {
			t.Fatalf("err=%v", err)
		}
	})
	t.Run("agent other workspace forbidden", func(t *testing.T) {
		f := newFixture(t)
		run := ceoRun(f)
		target := f.agents[find(f, "cfo")]
		target.WorkspaceID = "ws2"
		err := f.svc.MayFollowUp(ctx, FollowUpCaller{Actor: EndAgent, RunID: run.ID}, target)
		var ce *Error
		if !errors.As(err, &ce) || ce.Code != CodeForbidden {
			t.Fatalf("err=%v", err)
		}
	})
	t.Run("job run forbidden", func(t *testing.T) {
		f := newFixture(t)
		run := f.startJob(t, "ops/x", runs.CreateOpts{})
		err := f.svc.MayFollowUp(ctx, FollowUpCaller{Actor: EndJob, RunID: run.ID}, f.agents[find(f, "cfo")])
		var ce *Error
		if !errors.As(err, &ce) || ce.Code != CodeForbidden ||
			!strings.Contains(ce.Message, "A job cannot add a follow-up. Use trebi agent handoff.") {
			t.Fatalf("err=%v", err)
		}
	})
	t.Run("archived target", func(t *testing.T) {
		f := newFixture(t)
		i := find(f, "cfo")
		f.team.agents[i].Archived = true
		err := f.svc.MayFollowUp(ctx, FollowUpCaller{Actor: "person"}, f.agents[i])
		var ce *Error
		if !errors.As(err, &ce) || ce.Code != CodeArchived {
			t.Fatalf("err=%v", err)
		}
	})
	t.Run("chains off", func(t *testing.T) {
		f := newFixture(t)
		f.team.disabled = true
		err := f.svc.MayFollowUp(ctx, FollowUpCaller{Actor: "person"}, f.agents[find(f, "cfo")])
		var ce *Error
		if !errors.As(err, &ce) || ce.Code != CodeUnavailable {
			t.Fatalf("err=%v", err)
		}
	})
	t.Run("target unavailable", func(t *testing.T) {
		f := newFixture(t)
		i := find(f, "cfo")
		off := false
		f.team.agents[i].Team = &job.TeamYAML{Chains: &off}
		err := f.svc.MayFollowUp(ctx, FollowUpCaller{Actor: "person"}, f.agents[i])
		var ce *Error
		if !errors.As(err, &ce) || ce.Code != CodeUnavailable {
			t.Fatalf("err=%v", err)
		}
	})
}
