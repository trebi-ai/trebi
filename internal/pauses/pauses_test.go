package pauses

import (
	"context"
	"errors"
	"path/filepath"
	"testing"
	"time"

	"github.com/trebi-ai/trebi/internal/config"
	"github.com/trebi-ai/trebi/internal/dispatch"
	"github.com/trebi-ai/trebi/internal/harness"
	"github.com/trebi-ai/trebi/internal/storetest"
)

type endLog struct{ ended []Pause }

func (e *endLog) PauseEnded(_ context.Context, p Pause) { e.ended = append(e.ended, p) }

func TestCover(t *testing.T) {
	t.Parallel()
	in := func(d time.Duration) *string {
		s := time.Date(2026, 11, 7, 12, 0, 0, 0, time.UTC).Add(d).Format(time.RFC3339)
		return &s
	}
	active := Active{
		{ID: "ws", Scope: ScopeWorkspace, Target: "ws_1", Until: in(time.Hour)},
		{ID: "h", Scope: ScopeHarness, Target: "claude", Until: in(3 * time.Hour)},
		{ID: "agent", Scope: ScopeAgent, Target: "agt_1"},
	}
	cases := []struct {
		name string
		sub  Subject
		want string
	}{
		{"workspace", Subject{WorkspaceID: "ws_1", Harness: "codex", Kind: dispatch.KindJob}, "ws"},
		{"harness ends later", Subject{WorkspaceID: "ws_1", Harness: "claude", Kind: dispatch.KindJob}, "h"},
		{"variant is its own target", Subject{WorkspaceID: "ws_2", Harness: "claude-work", Kind: dispatch.KindJob}, ""},
		{"no end wins", Subject{WorkspaceID: "ws_1", AgentID: "agt_1", Harness: "claude", Kind: dispatch.KindJob}, "agent"},
		{"assistant never held", Subject{WorkspaceID: "ws_1", Harness: "claude", Kind: dispatch.KindAssistant}, ""},
		{"other", Subject{WorkspaceID: "ws_2", Harness: "codex", Kind: dispatch.KindJob}, ""},
	}
	for _, c := range cases {
		got := active.Cover(c.sub)
		if (got == nil && c.want != "") || (got != nil && got.ID != c.want) {
			t.Errorf("%s: got %+v, want %q", c.name, got, c.want)
		}
	}
	all := append(Active{{ID: "all", Scope: ScopeAll}}, active...)
	if got := all.Cover(Subject{WorkspaceID: "ws_9", Kind: dispatch.KindJob}); got == nil || got.ID != "all" {
		t.Errorf("all: got %+v", got)
	}
}

func TestSetUpdateResume(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	s, now := newTestService(t)
	hook := &endLog{}
	s.SetEndHook(hook)

	if _, _, err := s.Set(ctx, SetOpts{Scope: ScopeWorkspace}); !errors.Is(err, ErrInvalid) {
		t.Fatalf("no target: %v", err)
	}
	if _, _, err := s.Set(ctx, SetOpts{Scope: ScopeAll, Until: at(*now, -time.Minute)}); !errors.Is(err, ErrInvalid) {
		t.Fatalf("past end: %v", err)
	}
	p, created, err := s.Set(ctx, SetOpts{Scope: ScopeHarness, Target: "claude", Until: at(*now, time.Hour), CreatedBy: "me"})
	if err != nil || !created || !p.Active || p.Label != "claude" || p.Missed != MissedSkip || p.Source != SourceUser {
		t.Fatalf("set: %+v created=%v err=%v", p, created, err)
	}
	again, created, err := s.Set(ctx, SetOpts{Scope: ScopeHarness, Target: "claude", Missed: MissedOnce})
	if err != nil || created || again.ID != p.ID || again.Until != nil || again.Revision != 2 {
		t.Fatalf("second set: %+v created=%v err=%v", again, created, err)
	}
	note := "tokens"
	upd, err := s.Update(ctx, p.ID, UpdateOpts{Until: at(*now, 2*time.Hour), Note: &note})
	if err != nil || upd.Note != "tokens" || upd.Until == nil || upd.Missed != MissedOnce {
		t.Fatalf("update: %+v err=%v", upd, err)
	}
	ended, err := s.Resume(ctx, p.ID)
	if err != nil || ended.Active || ended.EndedBy != EndedByUser || len(hook.ended) != 1 {
		t.Fatalf("resume: %+v err=%v hook=%d", ended, err, len(hook.ended))
	}
	if _, err := s.Update(ctx, p.ID, UpdateOpts{Note: &note}); !errors.Is(err, ErrEnded) {
		t.Fatalf("update ended: %v", err)
	}
	if list, _ := s.List(ctx, ListOpts{}); len(list) != 0 {
		t.Fatalf("active list: %+v", list)
	}
	if list, _ := s.List(ctx, ListOpts{All: true}); len(list) != 1 {
		t.Fatalf("all list: %+v", list)
	}
	// A new pause of the same scope is a new row.
	if p2, created, err := s.Set(ctx, SetOpts{Scope: ScopeHarness, Target: "claude"}); err != nil || !created || p2.ID == p.ID {
		t.Fatalf("new pause: %+v %v %v", p2, created, err)
	}
}

func TestExpireAndMisses(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	s, now := newTestService(t)
	hook := &endLog{}
	s.SetEndHook(hook)
	p, _, err := s.Set(ctx, SetOpts{Scope: ScopeAll, Until: at(*now, time.Hour), Missed: MissedOnce})
	if err != nil {
		t.Fatal(err)
	}
	for range 2 {
		if err := s.Skipped(ctx, p, "ws_1", "jb_1", 0); err != nil {
			t.Fatal(err)
		}
	}
	if c, _ := s.Cover(ctx, "ws_1", "jb_1", dispatch.KindJob, "claude"); c == nil || c.ID != p.ID {
		t.Fatalf("cover: %+v", c)
	}
	if out, _ := s.ExpireDue(ctx); len(out) != 0 {
		t.Fatalf("early expiry: %+v", out)
	}
	*now = now.Add(time.Hour)
	if c, _ := s.Cover(ctx, "ws_1", "jb_1", dispatch.KindJob, "claude"); c != nil {
		t.Fatalf("cover after end: %+v", c)
	}
	out, err := s.ExpireDue(ctx)
	if err != nil || len(out) != 1 || out[0].EndedBy != EndedByExpiry || out[0].SkippedFires != 2 || len(hook.ended) != 1 {
		t.Fatalf("expire: %+v err=%v", out, err)
	}
	misses, err := s.TakeMisses(ctx, p.ID)
	if err != nil || len(misses) != 1 || misses[0].JobID != "jb_1" {
		t.Fatalf("misses: %+v err=%v", misses, err)
	}
	if misses, _ := s.TakeMisses(ctx, p.ID); len(misses) != 0 {
		t.Fatalf("misses taken twice: %+v", misses)
	}
}

func TestAutoPause(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	s, now := newTestService(t)
	reset := now.Add(3 * time.Hour).Format(time.RFC3339)
	later := now.Add(5 * 24 * time.Hour).Format(time.RFC3339)
	win := func(pct float64, r string) harness.UsageWindow {
		return harness.UsageWindow{UsedPercent: pct, ResetsAt: r}
	}

	if _, ok, _ := s.AutoPause(ctx, Limit{Harness: "claude", Windows: []harness.UsageWindow{win(98, reset)}}, 99); ok {
		t.Fatal("below threshold paused")
	}
	if _, ok, _ := s.AutoPause(ctx, Limit{Harness: "claude", Windows: []harness.UsageWindow{win(100, reset)}}, 0); ok {
		t.Fatal("off paused")
	}
	p, ok, err := s.AutoPause(ctx, Limit{Harness: "claude", Windows: []harness.UsageWindow{win(99, reset), win(40, later)}}, 99)
	if err != nil || !ok || p.Source != SourceLimit || p.Until == nil || *p.Until != reset || p.CreatedBy != CreatedByTrebi {
		t.Fatalf("auto: %+v ok=%v err=%v", p, ok, err)
	}
	// The weekly window crosses too: the pause extends.
	p2, ok, _ := s.AutoPause(ctx, Limit{Harness: "claude", Windows: []harness.UsageWindow{win(99, reset), win(99, later)}}, 99)
	if !ok || p2.ID != p.ID || *p2.Until != later {
		t.Fatalf("extend: %+v ok=%v", p2, ok)
	}
	// An early resume keeps the harness running until that reset.
	if _, err := s.Resume(ctx, p.ID); err != nil {
		t.Fatal(err)
	}
	if _, ok, _ := s.AutoPause(ctx, Limit{Harness: "claude", Windows: []harness.UsageWindow{win(100, later)}}, 99); ok {
		t.Fatal("paused again after an early resume")
	}
	// A hard limit with no reset time holds for one hour.
	p3, ok, _ := s.AutoPause(ctx, Limit{Harness: "codex", Hit: true}, 99)
	if !ok || p3.Until == nil || *p3.Until != now.Add(UnknownResetHold).Format(time.RFC3339) {
		t.Fatalf("hard limit: %+v ok=%v", p3, ok)
	}
	// The guessed end does not move on the next tick.
	*now = now.Add(time.Minute)
	if p4, ok, _ := s.AutoPause(ctx, Limit{Harness: "codex", Hit: true}, 99); ok || *p4.Until != *p3.Until {
		t.Fatalf("hard limit extended: %+v ok=%v", p4, ok)
	}
	// A pause of a person is not changed.
	user, _, _ := s.Set(ctx, SetOpts{Scope: ScopeHarness, Target: "grok"})
	got, ok, _ := s.AutoPause(ctx, Limit{Harness: "grok", Windows: []harness.UsageWindow{win(100, reset)}}, 99)
	if ok || got.ID != user.ID || got.Until != nil {
		t.Fatalf("user pause changed: %+v ok=%v", got, ok)
	}
}

func TestEndOnRead(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	reset := time.Date(2026, 11, 8, 0, 0, 0, 0, time.UTC).Format(time.RFC3339)
	for _, c := range []struct {
		name    string
		windows []harness.UsageWindow
		hit     bool
		pauseAt int
		user    bool
		ends    bool
	}{
		{name: "below", windows: []harness.UsageWindow{{UsedPercent: 20}, {UsedPercent: 98}}, pauseAt: 99, ends: true},
		{name: "at the percent", windows: []harness.UsageWindow{{UsedPercent: 20}, {UsedPercent: 99}}, pauseAt: 99},
		{name: "bound at the percent", windows: []harness.UsageWindow{{BelowPercent: 75}, {BelowPercent: 90}}, pauseAt: 90, ends: true},
		{name: "bound above the percent", windows: []harness.UsageWindow{{BelowPercent: 90}}, pauseAt: 80},
		{name: "read before the pause", windows: []harness.UsageWindow{{UsedPercent: 10, ObservedAt: "2026-11-07T11:59:00Z"}}, pauseAt: 99},
		{name: "hard limit", windows: []harness.UsageWindow{{UsedPercent: 10}}, hit: true, pauseAt: 99},
		{name: "user pause", windows: []harness.UsageWindow{{UsedPercent: 10}}, pauseAt: 99, user: true},
		{name: "off is 100", windows: []harness.UsageWindow{{UsedPercent: 99.5}}, ends: true},
		{name: "no windows", pauseAt: 99},
	} {
		t.Run(c.name, func(t *testing.T) {
			t.Parallel()
			s, now := newTestService(t)
			until, _ := time.Parse(time.RFC3339, reset)
			set := SetOpts{Scope: ScopeHarness, Target: "claude", Until: &until, Source: SourceLimit, CreatedBy: CreatedByTrebi}
			if c.user {
				set.Source, set.CreatedBy = SourceUser, "user"
			}
			p, _, err := s.Set(ctx, set)
			if err != nil {
				t.Fatal(err)
			}
			*now = now.Add(time.Minute)
			for i := range c.windows {
				if c.windows[i].ObservedAt == "" {
					c.windows[i].ObservedAt = now.Format(time.RFC3339)
				}
			}
			got, ended, err := s.EndOnRead(ctx, Limit{Harness: "claude", Windows: c.windows, Hit: c.hit}, c.pauseAt)
			if err != nil || ended != c.ends {
				t.Fatalf("ended=%v err=%v", ended, err)
			}
			if c.ends && (got.ID != p.ID || got.EndedBy != EndedByRead) {
				t.Fatalf("pause %+v", got)
			}
			if !c.ends {
				return
			}
			// A read does not hold off the next automatic pause, as a user resume does.
			again, ok, err := s.AutoPause(ctx, Limit{Harness: "claude", Windows: []harness.UsageWindow{{UsedPercent: 100, ResetsAt: reset}}}, 99)
			if err != nil || !ok || again.ID == p.ID {
				t.Fatalf("pause after a read: %+v ok=%v err=%v", again, ok, err)
			}
		})
	}
}

func TestCoverAgentJobs(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	s, _ := newTestService(t)
	if _, err := s.st.DB().ExecContext(ctx, `INSERT INTO job_index (id, workspace_id, name, path, kind, owner_id, updated_at)
		VALUES ('agt_1','ws_1','ellis','p','agent','', 'x'), ('jb_1','ws_1','ellis/a','p','job','agt_1','x'),
		('jb_2','ws_1','b','p','job','','x')`); err != nil {
		t.Fatal(err)
	}
	p, _, err := s.Set(ctx, SetOpts{Scope: ScopeAgent, Target: "agt_1"})
	if err != nil || p.Label != "ellis" {
		t.Fatalf("set: %+v %v", p, err)
	}
	for _, c := range []struct {
		job, kind string
		held      bool
	}{{"agt_1", dispatch.KindAgent, true}, {"jb_1", dispatch.KindJob, true}, {"jb_2", dispatch.KindJob, false}} {
		got, err := s.Cover(ctx, "ws_1", c.job, c.kind, "claude")
		if err != nil || (got != nil) != c.held {
			t.Errorf("%s: got %+v err=%v", c.job, got, err)
		}
	}
}

func TestLimitReset(t *testing.T) {
	t.Parallel()
	now := time.Date(2026, 11, 7, 12, 0, 0, 0, time.UTC)
	soon, later := now.Add(time.Hour), now.Add(48*time.Hour)
	ts := func(t time.Time) string { return t.Format(time.RFC3339) }
	l := Limit{Windows: []harness.UsageWindow{{UsedPercent: 40, ResetsAt: ts(soon)}, {UsedPercent: 90, ResetsAt: ts(later)}}}
	if got := l.Reset(now); !got.Equal(later) {
		t.Errorf("most used: %v", got)
	}
	l.Hit, l.ResetsAt = true, ts(soon)
	if got := l.Reset(now); !got.Equal(soon) {
		t.Errorf("hard limit: %v", got)
	}
	if got := (Limit{}).Reset(now); !got.IsZero() {
		t.Errorf("unknown: %v", got)
	}
}

func TestParseFor(t *testing.T) {
	t.Parallel()
	for in, want := range map[string]time.Duration{"90m": 90 * time.Minute, "3h": 3 * time.Hour, "2d": 48 * time.Hour, "1w": 7 * 24 * time.Hour} {
		if got, err := ParseFor(in); err != nil || got != want {
			t.Errorf("%s: %v %v", in, got, err)
		}
	}
	for _, in := range []string{"", "0d", "-1h", "xd", "soon"} {
		if _, err := ParseFor(in); !errors.Is(err, ErrInvalid) {
			t.Errorf("%q: %v", in, err)
		}
	}
}

func newTestService(t *testing.T) (*Service, *time.Time) {
	t.Helper()
	st, err := storetest.OpenPath(filepath.Join(t.TempDir(), "trebi.db"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = st.Close() }) // test cleanup
	now := time.Date(2026, 11, 7, 12, 0, 0, 0, time.UTC)
	s := New(st)
	s.SetClock(func() time.Time { return now })
	return s, &now
}

func at(now time.Time, d time.Duration) *time.Time {
	t := now.Add(d)
	return &t
}

func TestRouteStaysWhenNotNear(t *testing.T) {
	t.Parallel()
	s, _ := newTestService(t)
	if r := route(t, s, backupCfg(), RouteOpts{}); r.Harness != "codex" || r.BackupFor != "" {
		t.Fatalf("route = %+v", r)
	}
	// A harness with no backup stays, near its limit or not.
	cfg := backupCfg()
	cfg.Tools.Codex.Backup = ""
	setState(t, s, "codex", 1, 1)
	if r := route(t, s, cfg, RouteOpts{}); r.Harness != "codex" {
		t.Fatalf("no backup: %+v", r)
	}
}

func TestRouteOnLimitPause(t *testing.T) {
	t.Parallel()
	s, now := newTestService(t)
	p := limitPause(t, s, *now, "codex")
	r := route(t, s, backupCfg(), RouteOpts{})
	if r.Harness != "claude" || r.BackupFor != "codex" || r.PauseID != p.ID || r.Until == nil || *r.Until != *p.Until {
		t.Fatalf("route = %+v", r)
	}
	if r := route(t, s, backupCfg(), RouteOpts{Kind: dispatch.KindAssistant}); r.Harness != "codex" {
		t.Fatalf("the assistant stays: %+v", r)
	}
}

func TestRouteOnLimitExceeded(t *testing.T) {
	t.Parallel()
	s, _ := newTestService(t)
	setState(t, s, "codex", 1, 1)
	r := route(t, s, backupCfg(), RouteOpts{})
	if r.Harness != "claude" || r.BackupFor != "codex" || r.PauseID != "" || r.Until != nil {
		t.Fatalf("route = %+v", r)
	}
}

func TestRouteSkipsLimitedBackup(t *testing.T) {
	t.Parallel()
	s, now := newTestService(t)
	limitPause(t, s, *now, "codex")
	limitPause(t, s, *now, "claude")
	if r := route(t, s, backupCfg(), RouteOpts{}); r.Harness != "claude-sling" || r.BackupFor != "codex" {
		t.Fatalf("pause on the first backup: %+v", r)
	}
	setState(t, s, "claude-sling", 1, 1)
	if r := route(t, s, backupCfg(), RouteOpts{}); r.Harness != "codex" || r.BackupFor != "" {
		t.Fatalf("every backup limited: %+v", r)
	}
}

func TestRouteAllLimited(t *testing.T) {
	t.Parallel()
	s, now := newTestService(t)
	for _, h := range []string{"codex", "claude", "claude-sling"} {
		limitPause(t, s, *now, h)
	}
	if r := route(t, s, backupCfg(), RouteOpts{}); r.Harness != "codex" || r.BackupFor != "" {
		t.Fatalf("route = %+v", r)
	}
}

func TestRouteSkipsOffAndLoggedOut(t *testing.T) {
	t.Parallel()
	s, now := newTestService(t)
	limitPause(t, s, *now, "codex")
	cfg := backupCfg()
	off := false
	cfg.Tools.Claude.Enabled = &off
	// claude is off, so its variant is off too: nothing is usable.
	if r := route(t, s, cfg, RouteOpts{}); r.Harness != "codex" {
		t.Fatalf("off: %+v", r)
	}
	cfg = backupCfg()
	setState(t, s, "claude", 0, 0)
	if r := route(t, s, cfg, RouteOpts{}); r.Harness != "claude-sling" {
		t.Fatalf("logged out: %+v", r)
	}
}

func TestRouteUserPauseHolds(t *testing.T) {
	t.Parallel()
	s, _ := newTestService(t)
	if _, _, err := s.Set(context.Background(), SetOpts{Scope: ScopeHarness, Target: "codex"}); err != nil {
		t.Fatal(err)
	}
	if r := route(t, s, backupCfg(), RouteOpts{}); r.Harness != "codex" || r.BackupFor != "" {
		t.Fatalf("a pause of a person never routes: %+v", r)
	}
	// A pause on the backup holds the backup too.
	s2, now := newTestService(t)
	limitPause(t, s2, *now, "codex")
	if _, _, err := s2.Set(context.Background(), SetOpts{Scope: ScopeHarness, Target: "claude"}); err != nil {
		t.Fatal(err)
	}
	if r := route(t, s2, backupCfg(), RouteOpts{}); r.Harness != "claude-sling" {
		t.Fatalf("held backup: %+v", r)
	}
}

func TestRouteNoBackupOptOut(t *testing.T) {
	t.Parallel()
	s, now := newTestService(t)
	limitPause(t, s, *now, "codex")
	if r := route(t, s, backupCfg(), RouteOpts{NoBackup: true}); r.Harness != "codex" || r.BackupFor != "" {
		t.Fatalf("route = %+v", r)
	}
}

func TestRouteHeldPause(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	s, now := newTestService(t)
	p := limitPause(t, s, *now, "codex")
	held, err := s.HoldJobs(ctx, p.ID, "test")
	if err != nil || !held.NoBackup || held.Revision != p.Revision+1 {
		t.Fatalf("hold = %+v, %v", held, err)
	}
	if r := route(t, s, backupCfg(), RouteOpts{}); r.Harness != "codex" || r.BackupFor != "" {
		t.Fatalf("route = %+v", r)
	}
	// A longer pause from the next tick keeps the hold.
	ext, _, _ := s.Set(ctx, SetOpts{Scope: ScopeHarness, Target: "codex", Until: at(*now, 5*time.Hour), Source: SourceLimit})
	if !ext.NoBackup {
		t.Fatalf("the hold must survive an extension: %+v", ext)
	}
}

func TestRouteBackAfterReset(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	s, now := newTestService(t)
	limitPause(t, s, *now, "codex")
	if r := route(t, s, backupCfg(), RouteOpts{}); r.Harness != "claude" {
		t.Fatalf("before reset: %+v", r)
	}
	*now = now.Add(4 * time.Hour)
	if _, err := s.ExpireDue(ctx); err != nil {
		t.Fatal(err)
	}
	if r := route(t, s, backupCfg(), RouteOpts{}); r.Harness != "codex" || r.BackupFor != "" {
		t.Fatalf("after reset: %+v", r)
	}
}

func TestHoldOnlyLimitPause(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	s, now := newTestService(t)
	if _, err := s.HoldJobs(ctx, "pse_missing", "test"); !errors.Is(err, ErrNotFound) {
		t.Fatalf("missing: %v", err)
	}
	user, _, _ := s.Set(ctx, SetOpts{Scope: ScopeHarness, Target: "grok"})
	if _, err := s.HoldJobs(ctx, user.ID, "test"); !errors.Is(err, ErrInvalid) {
		t.Fatalf("user pause: %v", err)
	}
	lim := limitPause(t, s, *now, "codex")
	ended, _ := s.Resume(ctx, lim.ID)
	if _, err := s.HoldJobs(ctx, ended.ID, "test"); !errors.Is(err, ErrInvalid) {
		t.Fatalf("ended pause: %v", err)
	}
}

// backupCfg is codex -> claude -> claude-sling, all on.
func backupCfg() *config.Config {
	on := true
	return &config.Config{Tools: config.ToolsConfig{
		Codex:    &config.ToolPin{Enabled: &on, Backup: "claude"},
		Claude:   &config.ToolPin{Enabled: &on, Backup: "claude-sling"},
		Variants: map[string]*config.ToolPin{"claude-sling": {Base: "claude", Enabled: &on}},
	}}
}

func limitPause(t *testing.T, s *Service, now time.Time, harness string) Pause {
	t.Helper()
	p, _, err := s.Set(context.Background(), SetOpts{Scope: ScopeHarness, Target: harness, Until: at(now, 3*time.Hour),
		Source: SourceLimit, CreatedBy: CreatedByTrebi})
	if err != nil {
		t.Fatal(err)
	}
	return p
}

func setState(t *testing.T, s *Service, name string, authOK, limit int) {
	t.Helper()
	_, err := s.st.DB().Exec(`INSERT INTO harness_state (name, auth_ok, limit_exceeded, updated_at) VALUES (?, ?, ?, 't')
		ON CONFLICT (name) DO UPDATE SET auth_ok = excluded.auth_ok, limit_exceeded = excluded.limit_exceeded`, name, authOK, limit)
	if err != nil {
		t.Fatal(err)
	}
}

func route(t *testing.T, s *Service, cfg *config.Config, o RouteOpts) Route {
	t.Helper()
	if o.Harness == "" {
		o.Harness = "codex"
	}
	r, err := s.Route(context.Background(), cfg, o)
	if err != nil {
		t.Fatal(err)
	}
	return r
}
