package toolbed

import (
	"errors"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	atb "github.com/trebi-ai/agent-toolbed"
	"github.com/trebi-ai/agent-toolbed/manager"

	"github.com/trebi-ai/trebi/internal/alerts"
	"github.com/trebi-ai/trebi/internal/runs"
)

func (f *fixture) onlyAsk(t *testing.T) Ask {
	t.Helper()
	all, err := f.svc.asks(t.Context(), `ORDER BY created_at`)
	if err != nil || len(all) != 1 {
		t.Fatalf("asks = %+v err %v", all, err)
	}
	return all[0]
}

func (f *fixture) itemBody(t *testing.T) string {
	t.Helper()
	var body string
	if err := f.st.DB().QueryRow(`SELECT COALESCE(body,'') FROM inbox_items WHERE alert_kind = ?`, string(alerts.KindToolNeeded)).Scan(&body); err != nil {
		t.Fatal(err)
	}
	return body
}

func TestNoteMissingOpensOneAsk(t *testing.T) {
	t.Parallel()
	f := newFixture(t)
	f.bed.hint = atb.Hint{Command: "ffmpeg", Found: []manager.Package{{Manager: "brew", Name: "ffmpeg", Version: "8.1.1"}}}
	f.svc.NoteMissing(t.Context(), "r1", "ffmpeg")
	f.svc.NoteMissing(t.Context(), "r1", "ffmpeg")

	a := f.onlyAsk(t)
	if a.Tool != "ffmpeg" || a.Case != alerts.ToolAskUndeclared || a.WorkspaceID != "ws1" || a.JobName != "media/cut" {
		t.Fatalf("ask = %+v", a)
	}
	if n := f.items(t, alerts.KindToolNeeded, true); n != 1 {
		t.Fatalf("items = %d", n)
	}
	if body := f.itemBody(t); !strings.Contains(body, "ffmpeg 8.1.1 is on this machine") {
		t.Fatalf("body = %q", body)
	}
}

func TestNoteMissingIgnoresUnknown(t *testing.T) {
	t.Parallel()
	f := newFixture(t)
	f.svc.NoteMissing(t.Context(), "r1", "ffmpge")
	if all, _ := f.svc.asks(t.Context(), ``); len(all) != 0 {
		t.Fatalf("asks = %+v", all)
	}
	// Append mode never asks.
	f.svc.opts.Strict = false
	f.bed.hint = atb.Hint{Sources: []atb.Source{"aqua:FFmpeg/FFmpeg"}}
	f.svc.NoteMissing(t.Context(), "r1", "ffmpeg")
	if all, _ := f.svc.asks(t.Context(), ``); len(all) != 0 {
		t.Fatalf("an ask in append mode: %+v", all)
	}
}

func TestAddAskResumes(t *testing.T) {
	t.Parallel()
	f := newFixture(t)
	ctx := t.Context()
	g := NewGate(f.svc)
	f.bed.hint = atb.Hint{Sources: []atb.Source{"aqua:FFmpeg/FFmpeg"}}
	f.bed.rows = []atb.Row{{Name: "ffmpeg", Status: atb.StatusPresent}}
	f.svc.NoteMissing(ctx, "r1", "ffmpeg")
	if body := f.itemBody(t); body != "Trebi can get ffmpeg." {
		t.Fatalf("body = %q", body)
	}
	if w, r, err := g.Open(ctx, "r1"); err != nil || !w || r {
		t.Fatalf("open = %v %v %v", w, r, err)
	}
	a, err := f.svc.AddAsk(ctx, f.onlyAsk(t).ID)
	if err != nil {
		t.Fatal(err)
	}
	if a.Status != AskAdded || !slices.Equal(f.runs.delivered, []string{"r1"}) {
		t.Fatalf("ask %+v delivered %v", a, f.runs.delivered)
	}
	if n := f.items(t, alerts.KindToolNeeded, true); n != 0 {
		t.Fatalf("open items = %d", n)
	}
	if w, r, _ := g.Open(ctx, "r1"); w || !r {
		t.Fatalf("open after add = %v %v", w, r)
	}
	ds, err := g.Claim(ctx, "r1")
	if err != nil || len(ds) != 1 || ds[0].Gate != runs.GateTool || ds[0].Prompt != "ffmpeg is now on this machine. Continue the task." {
		t.Fatalf("claim = %+v err %v", ds, err)
	}
	if _, r, _ := g.Open(ctx, "r1"); r {
		t.Fatal("a claimed ask is still ready")
	}
	if err := g.Settle(ctx, "r1", ds, runs.ResumeResult{RunID: "r1"}); err != nil {
		t.Fatal(err)
	}
	if again, _ := g.Claim(ctx, "r1"); len(again) != 0 {
		t.Fatalf("second claim = %+v", again)
	}
	if _, err := f.svc.AddAsk(ctx, a.ID); !errors.Is(err, ErrAskClosed) {
		t.Fatalf("second add = %v", err)
	}
}

func TestDismissAskUnparks(t *testing.T) {
	t.Parallel()
	f := newFixture(t)
	f.bed.hint = atb.Hint{Sources: []atb.Source{"aqua:FFmpeg/FFmpeg"}}
	f.svc.NoteMissing(t.Context(), "r1", "ffmpeg")
	a, err := f.svc.DismissAsk(t.Context(), f.onlyAsk(t).ID)
	if err != nil {
		t.Fatal(err)
	}
	if a.Status != AskDismissed || a.AnsweredAt == nil || !slices.Equal(f.runs.unparked, []runs.EndReason{runs.EndToolDeclined}) {
		t.Fatalf("ask %+v unparked %v", a, f.runs.unparked)
	}
	if n := f.items(t, alerts.KindToolNeeded, true); n != 0 {
		t.Fatalf("open items = %d", n)
	}
}

func TestCheckAskReady(t *testing.T) {
	t.Parallel()
	f := newFixture(t)
	ctx := t.Context()
	writeFile(t, filepath.Join(f.ws["ws1"], atb.RepoFileName), "needs: [ffmpeg]\n")
	// A plan with no lock entry gives no_source; the sync finds none either.
	f.bed.steps = []atb.Step{{Tool: "ffmpeg", Action: atb.ActionNoSource}}
	noSource := func([]string) []atb.Result {
		return []atb.Result{{Step: atb.Step{Tool: "ffmpeg", Action: atb.ActionNoSource}}}
	}
	f.bed.sync = noSource
	n := runs.ToolNeeds{RunID: "r1", WorkspaceID: "ws1", JobID: "jb_1"}
	if _, err := f.svc.ResolveTools(ctx, n); !errors.Is(err, runs.ErrToolsMissing) {
		t.Fatalf("resolve = %v", err)
	}
	if rel, drop := f.svc.Released(ctx, "ws1", "jb_1"); rel || drop {
		t.Fatalf("released = %v %v while open", rel, drop)
	}
	a, err := f.svc.CheckAsk(ctx, f.onlyAsk(t).ID)
	if err != nil || a.Status != AskOpen || a.Case != alerts.ToolAskNoSource {
		t.Fatalf("check with no copy = %+v err %v", a, err)
	}
	f.bed.sync = nil
	if a, err = f.svc.CheckAsk(ctx, a.ID); err != nil || a.Status != AskReady {
		t.Fatalf("check = %+v err %v", a, err)
	}
	if rel, drop := f.svc.Released(ctx, "ws1", "jb_1"); !rel || drop {
		t.Fatalf("released = %v %v after check", rel, drop)
	}

	f.bed.sync = noSource
	if _, err := f.svc.ResolveTools(ctx, runs.ToolNeeds{RunID: "r2", WorkspaceID: "ws1", JobID: "jb_1"}); !errors.Is(err, runs.ErrToolsMissing) {
		t.Fatalf("second resolve = %v", err)
	}
	open, _ := f.svc.asks(ctx, `WHERE status = ?`, AskOpen)
	if _, err := f.svc.DismissAsk(ctx, open[0].ID); err != nil {
		t.Fatal(err)
	}
	if rel, drop := f.svc.Released(ctx, "ws1", "jb_1"); rel || !drop {
		t.Fatalf("released = %v %v after dismiss", rel, drop)
	}
	if len(f.runs.unparked) != 0 {
		t.Fatalf("a launch ask unparked a run: %v", f.runs.unparked)
	}
}

func TestSystemInstallWorker(t *testing.T) {
	t.Parallel()
	f := newFixture(t)
	ctx := t.Context()
	writeFile(t, filepath.Join(f.ws["ws1"], atb.RepoFileName), "needs: [ffmpeg]\n")
	f.bed.steps = []atb.Step{{Tool: "ffmpeg", Action: atb.ActionSystem, Argv: []string{"brew", "install", "ffmpeg"}}}
	if _, err := f.svc.ResolveTools(ctx, runs.ToolNeeds{RunID: "r1", WorkspaceID: "ws1", JobID: "jb_1"}); !errors.Is(err, runs.ErrToolsMissing) {
		t.Fatalf("resolve = %v", err)
	}
	select {
	case <-f.svc.Installs():
	default:
		t.Fatal("no wake of the install worker")
	}
	if n := f.items(t, alerts.KindToolNeeded, true); n != 0 {
		t.Fatalf("a system install raised %d items", n)
	}
	f.bed.sync = func([]string) []atb.Result {
		return []atb.Result{{Step: atb.Step{Tool: "ffmpeg", Action: atb.ActionSystem}, Err: errors.New("brew failed")}}
	}
	f.svc.RunInstalls(ctx)
	a := f.onlyAsk(t)
	if a.Status != AskOpen || a.Case != alerts.ToolAskNeedsAdmin || f.items(t, alerts.KindToolNeeded, true) != 1 {
		t.Fatalf("after a failed install: %+v", a)
	}
}

func TestGateStaleResetsClaims(t *testing.T) {
	t.Parallel()
	f := newFixture(t)
	ctx := t.Context()
	g := NewGate(f.svc)
	f.bed.hint = atb.Hint{Sources: []atb.Source{"aqua:FFmpeg/FFmpeg"}}
	f.bed.rows = []atb.Row{{Name: "ffmpeg", Status: atb.StatusPresent}}
	f.svc.NoteMissing(ctx, "r1", "ffmpeg")
	if _, err := f.svc.AddAsk(ctx, f.onlyAsk(t).ID); err != nil {
		t.Fatal(err)
	}
	if ds, err := g.Claim(ctx, "r1"); err != nil || len(ds) != 1 {
		t.Fatalf("claim = %v %v", ds, err)
	}
	if got, err := g.Stale(ctx); err != nil || len(got) != 0 {
		t.Fatalf("stale with a fresh claim = %v %v", got, err)
	}
	now := time.Now().Add(3 * time.Minute)
	f.svc.now = func() time.Time { return now }
	got, err := g.Stale(ctx)
	if err != nil || !slices.Equal(got, []string{"r1"}) {
		t.Fatalf("stale = %v %v", got, err)
	}
	if a := f.onlyAsk(t); a.DeliveryState != deliveryNone {
		t.Fatalf("delivery = %s", a.DeliveryState)
	}
}

func TestGatePromptHintOnlyStrict(t *testing.T) {
	t.Parallel()
	f := newFixture(t)
	g := NewGate(f.svc)
	if g.PromptHint(t.Context(), runs.LaunchOpts{}) == "" {
		t.Fatal("no hint with the strict PATH on")
	}
	f.svc.opts.Strict = false
	if h := g.PromptHint(t.Context(), runs.LaunchOpts{}); h != "" {
		t.Fatalf("hint in append mode: %q", h)
	}
}
