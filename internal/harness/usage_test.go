package harness

import (
	"context"
	"database/sql"
	"errors"
	"maps"
	"os"
	"path/filepath"
	"slices"
	"sync"
	"testing"
	"time"

	agentvisor "github.com/trebi-ai/agent-visor"
	agentwire "github.com/trebi-ai/agent-wire"
	config "github.com/trebi-ai/trebi/internal/config"
)

var usageNow = time.Date(2026, 10, 8, 12, 0, 0, 0, time.UTC)

func newTestUsage(t *testing.T) *UsageStore {
	t.Helper()
	u := NewUsageStore(openStore(t))
	u.now = func() time.Time { return usageNow }
	return u
}

func limitExceeded(t *testing.T, u *UsageStore, h string) int {
	t.Helper()
	var n sql.NullInt64
	err := u.st.DB().QueryRow(`SELECT limit_exceeded FROM harness_state WHERE name=?`, h).Scan(&n)
	if err != nil && !errors.Is(err, sql.ErrNoRows) {
		t.Fatal(err)
	}
	return int(n.Int64)
}

func TestUsageRecordReplaceExpire(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	u := newTestUsage(t)
	weekly := agentwire.LimitWindow{Key: agentwire.WindowWeekly, Minutes: 10080, UsedPercent: 40, ResetsAt: usageNow.Add(48 * time.Hour)}
	five := agentwire.LimitWindow{Key: agentwire.WindowFiveHour, Minutes: 300, UsedPercent: 20, ResetsAt: usageNow.Add(-time.Minute)}
	if err := u.Record(ctx, "codex", agentwire.Limits{Plan: "plus", Windows: []agentwire.LimitWindow{weekly, five}}, UsageSourceProbe, time.Time{}); err != nil {
		t.Fatal(err)
	}
	weekly.UsedPercent = 55
	if err := u.Record(ctx, "codex", agentwire.Limits{Plan: "plus", Windows: []agentwire.LimitWindow{weekly}}, UsageSourceRun, time.Time{}); err != nil {
		t.Fatal(err)
	}
	list, err := u.List(ctx)
	if err != nil {
		t.Fatal(err)
	}
	if len(list) != 1 || list[0].Harness != "codex" || list[0].Plan != "plus" || len(list[0].Windows) != 2 {
		t.Fatalf("list=%+v", list)
	}
	got5, gotW := list[0].Windows[0], list[0].Windows[1]
	if got5.Key != agentwire.WindowFiveHour || got5.UsedPercent != 0 || got5.ResetsAt != "" || got5.Source != UsageSourceProbe {
		t.Fatalf("expired window=%+v", got5)
	}
	if gotW.UsedPercent != 55 || gotW.Source != UsageSourceRun || gotW.ResetsAt != "2026-10-10T12:00:00Z" || gotW.ObservedAt != "2026-10-08T12:00:00Z" {
		t.Fatalf("weekly=%+v", gotW)
	}
	if n := countTopic(t, u.st, "harness.usage_updated"); n != 2 {
		t.Fatalf("events=%d", n)
	}
}

func TestUsageRejectedFlag(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	u := newTestUsage(t)
	full := agentwire.LimitWindow{Key: agentwire.WindowFiveHour, Minutes: 300, UsedPercent: 100}
	if err := u.Record(ctx, "codex", agentwire.Limits{Rejected: true, Windows: []agentwire.LimitWindow{full}}, UsageSourceRun, time.Time{}); err != nil {
		t.Fatal(err)
	}
	if limitExceeded(t, u, "codex") != 1 {
		t.Fatal("rejected limit did not set the flag")
	}
	if err := u.Record(ctx, "codex", agentwire.Limits{Windows: []agentwire.LimitWindow{full}}, UsageSourceRun, time.Time{}); err != nil {
		t.Fatal(err)
	}
	if limitExceeded(t, u, "codex") != 1 {
		t.Fatal("a full window cleared the flag")
	}
	full.UsedPercent = 10
	if err := u.Record(ctx, "codex", agentwire.Limits{Windows: []agentwire.LimitWindow{full}}, UsageSourceRun, time.Time{}); err != nil {
		t.Fatal(err)
	}
	if limitExceeded(t, u, "codex") != 0 {
		t.Fatal("window below 100 did not clear the flag")
	}
}

// fakeSource is the harness view of the poller: a result for each name.
type fakeSource struct {
	mu      sync.Mutex
	reads   map[string]fakeRead
	calls   map[string]int
	version map[string]string
}

type fakeRead struct {
	l   agentwire.Limits
	err error
}

func (f *fakeSource) LimitTargets(context.Context) ([]string, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	return slices.Sorted(maps.Keys(f.reads)), nil
}

func (f *fakeSource) ReadLimits(_ context.Context, name string) (agentwire.Limits, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	r, ok := f.reads[name]
	if !ok {
		return agentwire.Limits{}, ErrNotFound
	}
	f.calls[name]++
	return r.l, r.err
}

func (f *fakeSource) Version(_ context.Context, name string) (agentvisor.Harness, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	return agentvisor.Harness{Name: name, Version: f.version[name]}, nil
}

func (f *fakeSource) set(name string, r fakeRead) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.reads[name] = r
}

func (f *fakeSource) count(name string) int {
	f.mu.Lock()
	defer f.mu.Unlock()
	return f.calls[name]
}

type fakeHook struct {
	mu     sync.Mutex
	resume map[string]bool
	seen   []string
}

func (h *fakeHook) LimitsRead(_ context.Context, name string) bool {
	h.mu.Lock()
	defer h.mu.Unlock()
	h.seen = append(h.seen, name)
	return h.resume[name]
}

const rolloutFiveHour = `{"timestamp":"2026-10-08T11:00:00.000Z","type":"event_msg","payload":{"type":"token_count","rate_limits":{"limit_id":"codex","plan_type":"plus","primary":{"used_percent":12.5,"window_minutes":300,"resets_at":1791471600},"secondary":{"used_percent":30,"window_minutes":10080,"resets_in_seconds":7200}}}}
`

const rolloutWeeklyOnly = `{"timestamp":"2026-10-08T11:30:00.000Z","type":"event_msg","payload":{"type":"token_count","rate_limits":{"plan_type":"free","primary":{"used_percent":70,"window_minutes":10080,"resets_at":1791471600},"secondary":null}}}
`

func writeRollout(t *testing.T, dir, body string) {
	t.Helper()
	p := filepath.Join(dir, "2026", "10", "08", "rollout-2026-10-08T11-00-00-x.jsonl")
	if err := os.MkdirAll(filepath.Dir(p), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(p, []byte(`{"type":"session_meta"}`+"\n"+body), 0o600); err != nil {
		t.Fatal(err)
	}
}

func TestUsagePollerProbeAndRollout(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	u := newTestUsage(t)
	src := newFakeSource(map[string]fakeRead{"codex": {l: agentwire.Limits{Windows: []agentwire.LimitWindow{{Key: agentwire.WindowFiveHour, Minutes: 300, UsedPercent: 5}}}}})
	dir := t.TempDir()
	p := NewUsagePoller(u, src, time.Hour).WithSessionDirs(dir)

	res, err := p.Refresh(ctx, "codex")
	if err != nil || len(res.Errors) != 0 {
		t.Fatalf("refresh %+v %v", res, err)
	}
	if _, err := p.Refresh(ctx, "codex"); !errors.Is(err, ErrRefreshTooSoon) {
		t.Fatalf("second refresh err=%v", err)
	}
	list, _ := u.List(ctx)
	if len(list) != 1 || list[0].Windows[0].Source != UsageSourceProbe {
		t.Fatalf("probe list=%+v", list)
	}

	// The rollout line (11:00) is older than the stored probe (12:00).
	src.set("codex", fakeRead{err: errors.New("app-server down")})
	writeRollout(t, dir, rolloutFiveHour)
	p = NewUsagePoller(u, src, time.Hour).WithSessionDirs(dir)
	res, err = p.Refresh(ctx, "codex")
	if err != nil || res.Errors["codex"] == "" || p.ReadState("codex") != LimitsFailed {
		t.Fatalf("want the probe error when the rollout is older: %+v %v %q", res, err, p.ReadState("codex"))
	}

	u2 := newTestUsage(t)
	p2 := NewUsagePoller(u2, src, time.Hour).WithSessionDirs(dir)
	if res, err = p2.Refresh(ctx, "codex"); err != nil || len(res.Errors) != 0 || p2.ReadState("codex") != LimitsOK {
		t.Fatalf("rollout refresh %+v %v", res, err)
	}
	list, _ = u2.List(ctx)
	if len(list) != 1 || list[0].Plan != "plus" || len(list[0].Windows) != 2 {
		t.Fatalf("rollout list=%+v", list)
	}
	w5, ww := list[0].Windows[0], list[0].Windows[1]
	if w5.Key != agentwire.WindowFiveHour || w5.UsedPercent != 12.5 || w5.Scope != "" || w5.Source != UsageSourceSessionFile || w5.ObservedAt != "2026-10-08T11:00:00Z" {
		t.Fatalf("five_hour=%+v", w5)
	}
	if ww.Key != agentwire.WindowWeekly || ww.ResetsAt != "2026-10-08T13:00:00Z" {
		t.Fatalf("weekly=%+v", ww)
	}

	dir3 := t.TempDir()
	writeRollout(t, dir3, rolloutWeeklyOnly)
	u3 := newTestUsage(t)
	if _, err := NewUsagePoller(u3, src, time.Hour).WithSessionDirs(dir3).Refresh(ctx, "codex"); err != nil {
		t.Fatal(err)
	}
	list, _ = u3.List(ctx)
	if len(list) != 1 || len(list[0].Windows) != 1 || list[0].Windows[0].Key != agentwire.WindowWeekly || list[0].Windows[0].UsedPercent != 70 {
		t.Fatalf("weekly only=%+v", list)
	}
}

func TestUsageRecordBelow(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	u := newTestUsage(t)
	reset := usageNow.Add(48 * time.Hour)
	weekly := agentwire.LimitWindow{Key: agentwire.WindowWeekly, Minutes: 10080, UsedPercent: 86, ResetsAt: reset}
	opus := agentwire.LimitWindow{Key: agentwire.WindowWeekly, Scope: "opus", Minutes: 10080, UsedPercent: 60, ResetsAt: reset}
	five := agentwire.LimitWindow{Key: agentwire.WindowFiveHour, Minutes: 300, UsedPercent: 20, ResetsAt: usageNow.Add(time.Hour)}
	if err := u.Record(ctx, "claude", agentwire.Limits{Plan: "max", Windows: []agentwire.LimitWindow{weekly, opus, five}}, UsageSourceRun, time.Time{}); err != nil {
		t.Fatal(err)
	}
	// A read with only below windows: no reset time, no plan.
	bw := agentwire.LimitWindow{Key: agentwire.WindowWeekly, Minutes: 10080, Below: 75}
	bf := agentwire.LimitWindow{Key: agentwire.WindowFiveHour, Minutes: 300, Below: 90}
	if err := u.Record(ctx, "claude", agentwire.Limits{Windows: []agentwire.LimitWindow{bw, bf}}, UsageSourceRun, time.Time{}); err != nil {
		t.Fatal(err)
	}
	list, err := u.List(ctx)
	if err != nil || len(list) != 1 || list[0].Plan != "max" || len(list[0].Windows) != 3 {
		t.Fatalf("list=%+v err=%v", list, err)
	}
	got := map[string]UsageWindow{}
	for _, w := range list[0].Windows {
		got[w.Key+"/"+w.Scope] = w
	}
	if w := got["weekly/"]; w.UsedPercent != 0 || w.BelowPercent != 75 || w.ResetsAt != "2026-10-10T12:00:00Z" {
		t.Fatalf("weekly=%+v", w)
	}
	if w := got["five_hour/"]; w.UsedPercent != 0 || w.BelowPercent != 90 || w.ResetsAt != "2026-10-08T13:00:00Z" {
		t.Fatalf("five_hour=%+v", w)
	}
	// The scoped weekly window is not named: it takes the level of the same key.
	if w := got["weekly/opus"]; w.UsedPercent != 0 || w.BelowPercent != 75 {
		t.Fatalf("opus=%+v", w)
	}

	// An exact window clears the level and does not mark others.
	weekly.UsedPercent = 10
	if err := u.Record(ctx, "claude", agentwire.Limits{Windows: []agentwire.LimitWindow{weekly}}, UsageSourceRun, time.Time{}); err != nil {
		t.Fatal(err)
	}
	list, _ = u.List(ctx)
	for _, w := range list[0].Windows {
		switch w.Key + "/" + w.Scope {
		case "weekly/":
			if w.UsedPercent != 10 || w.BelowPercent != 0 {
				t.Fatalf("weekly=%+v", w)
			}
		case "five_hour/":
			if w.BelowPercent != 90 {
				t.Fatalf("five_hour changed: %+v", w)
			}
		}
	}

	// A stored reset time in the past is not kept, and a past reset hides the level.
	u2 := newTestUsage(t)
	old := agentwire.LimitWindow{Key: agentwire.WindowFiveHour, Minutes: 300, UsedPercent: 20, ResetsAt: usageNow.Add(-time.Hour)}
	if err := u2.Record(ctx, "claude", agentwire.Limits{Windows: []agentwire.LimitWindow{old}}, UsageSourceRun, time.Time{}); err != nil {
		t.Fatal(err)
	}
	if err := u2.Record(ctx, "claude", agentwire.Limits{Windows: []agentwire.LimitWindow{bf}}, UsageSourceRun, time.Time{}); err != nil {
		t.Fatal(err)
	}
	list, _ = u2.List(ctx)
	if w := list[0].Windows[0]; w.BelowPercent != 90 || w.ResetsAt != "" {
		t.Fatalf("past reset=%+v", w)
	}
}

func TestUsageProbeRecordComplete(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	u := newTestUsage(t)
	weekly := agentwire.LimitWindow{Key: agentwire.WindowWeekly, Minutes: 10080, UsedPercent: 50, ResetsAt: usageNow.Add(48 * time.Hour)}
	five := agentwire.LimitWindow{Key: agentwire.WindowFiveHour, Minutes: 300, UsedPercent: 20, ResetsAt: usageNow.Add(time.Hour)}
	if err := u.Record(ctx, "claude", agentwire.Limits{Windows: []agentwire.LimitWindow{weekly, five}}, UsageSourceRun, time.Time{}); err != nil {
		t.Fatal(err)
	}
	// A run record only adds or replaces.
	weekly.UsedPercent = 55
	if err := u.Record(ctx, "claude", agentwire.Limits{Windows: []agentwire.LimitWindow{weekly}}, UsageSourceRun, time.Time{}); err != nil {
		t.Fatal(err)
	}
	if list, _ := u.List(ctx); len(list[0].Windows) != 2 {
		t.Fatalf("run record deleted a window: %+v", list)
	}
	// A probe record is complete.
	weekly.UsedPercent = 60
	if err := u.Record(ctx, "claude", agentwire.Limits{Windows: []agentwire.LimitWindow{weekly}}, UsageSourceProbe, time.Time{}); err != nil {
		t.Fatal(err)
	}
	list, _ := u.List(ctx)
	if len(list) != 1 || len(list[0].Windows) != 1 || list[0].Windows[0].Key != agentwire.WindowWeekly || list[0].Windows[0].UsedPercent != 60 {
		t.Fatalf("after probe: %+v", list)
	}
	// A probe of another harness keeps the first one.
	if err := u.Record(ctx, "codex", agentwire.Limits{Windows: []agentwire.LimitWindow{five}}, UsageSourceProbe, time.Time{}); err != nil {
		t.Fatal(err)
	}
	if list, _ = u.List(ctx); len(list) != 2 || len(list[0].Windows) != 1 {
		t.Fatalf("other harness: %+v", list)
	}
}

func TestUsagePollerTargets(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	u, now := clockedUsage(t)
	src := newFakeSource(map[string]fakeRead{
		"claude": okRead(40),
		"codex":  {err: ErrLimitsUnavailable},
		"grok":   {err: ErrLimitsUnsupported},
		"pi":     {err: errors.New("child died")},
	})
	src.version["grok"] = "1.0.0"
	dir := t.TempDir()
	p := NewUsagePoller(u, src, 15*time.Minute).WithSessionDirs(dir)

	p.poll(ctx)
	for name, want := range map[string]LimitsState{"claude": LimitsOK, "codex": LimitsUnavailable, "grok": LimitsUnsupported, "pi": LimitsFailed, "none": ""} {
		if got := p.ReadState(name); got != want {
			t.Fatalf("state of %s = %q, want %q", name, got, want)
		}
	}
	calls := func() [4]int {
		return [4]int{src.count("claude"), src.count("codex"), src.count("grok"), src.count("pi")}
	}
	if calls() != [4]int{1, 1, 1, 1} {
		t.Fatalf("calls %v", calls())
	}
	if list, _ := u.List(ctx); len(list) != 1 || list[0].Harness != "claude" {
		t.Fatalf("stored %+v", list)
	}

	// Inside the interval nothing is due.
	*now = now.Add(10 * time.Minute)
	p.poll(ctx)
	if calls() != [4]int{1, 1, 1, 1} {
		t.Fatalf("early poll %v", calls())
	}
	// After 15 minutes the working target is due. An unavailable, failed or
	// unsupported read waits for the backoff.
	*now = now.Add(6 * time.Minute)
	p.poll(ctx)
	if calls() != [4]int{2, 1, 1, 1} {
		t.Fatalf("interval poll %v", calls())
	}
	// A new version clears the unsupported state at once.
	src.version["grok"] = "1.1.0"
	p.poll(ctx)
	if calls() != [4]int{2, 1, 2, 1} {
		t.Fatalf("version poll %v", calls())
	}
	p.poll(ctx)
	if calls()[2] != 2 {
		t.Fatalf("same version read again %v", calls())
	}
	// After the backoff the unavailable and failed reads run again.
	*now = now.Add(usagePollBackoff)
	p.poll(ctx)
	if calls()[1] != 2 || calls()[3] != 2 {
		t.Fatalf("backoff poll %v", calls())
	}
	if d := p.untilNext(); d < time.Second || d > 15*time.Minute {
		t.Fatalf("untilNext %v", d)
	}

	// A harness that is no target loses its state.
	src.mu.Lock()
	delete(src.reads, "pi")
	src.mu.Unlock()
	p.poll(ctx)
	if p.ReadState("pi") != "" {
		t.Fatal("state of a removed target stays")
	}
}

func TestUsagePollerRolloutOnlyCodex(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	dir := t.TempDir()
	writeRollout(t, dir, rolloutFiveHour)
	u, _ := clockedUsage(t)
	src := newFakeSource(map[string]fakeRead{"claude": {err: ErrLimitsUnavailable}, "codex": {err: ErrLimitsUnsupported}})
	p := NewUsagePoller(u, src, time.Hour).WithSessionDirs(dir)
	p.poll(ctx)
	list, _ := u.List(ctx)
	if len(list) != 1 || list[0].Harness != "codex" || list[0].Windows[0].Source != UsageSourceSessionFile {
		t.Fatalf("stored %+v", list)
	}
	if p.ReadState("codex") != LimitsOK || p.ReadState("claude") != LimitsUnavailable {
		t.Fatalf("states codex=%q claude=%q", p.ReadState("codex"), p.ReadState("claude"))
	}
}

func TestUsageRefreshGapPerHarness(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	u, now := clockedUsage(t)
	src := newFakeSource(map[string]fakeRead{"claude": okRead(10), "codex": okRead(20), "pi": {err: errors.New("boom")}})
	p := NewUsagePoller(u, src, time.Hour).WithSessionDirs(t.TempDir())

	if _, err := p.Refresh(ctx, "claude"); err != nil {
		t.Fatal(err)
	}
	if _, err := p.Refresh(ctx, "claude"); !errors.Is(err, ErrRefreshTooSoon) {
		t.Fatalf("named read in the gap: %v", err)
	}
	// With no name, the other targets are read and the one in its gap is not.
	res, err := p.Refresh(ctx, "")
	if err != nil || src.count("claude") != 1 || src.count("codex") != 1 || src.count("pi") != 1 {
		t.Fatalf("all: %+v %v calls %d %d %d", res, err, src.count("claude"), src.count("codex"), src.count("pi"))
	}
	if res.Errors["pi"] != "boom" || len(res.Errors) != 1 {
		t.Fatalf("errors %+v", res.Errors)
	}
	if _, err := p.Refresh(ctx, ""); !errors.Is(err, ErrRefreshTooSoon) {
		t.Fatalf("all in the gap: %v", err)
	}
	if _, err := p.Refresh(ctx, "nope"); !errors.Is(err, ErrNotFound) || p.ReadState("nope") != "" {
		t.Fatalf("unknown harness: %v", err)
	}
	*now = now.Add(usageRefreshGap)
	if _, err := p.Refresh(ctx, "claude"); err != nil || src.count("claude") != 2 {
		t.Fatalf("after the gap: %v", err)
	}
	// A refresh reads a harness that is not a target.
	src.set("grok", okRead(1))
	if _, err := p.Refresh(ctx, "grok"); err != nil || p.ReadState("grok") != LimitsOK {
		t.Fatalf("named non-target: %v", err)
	}
}

func TestUsageReadHook(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	u, _ := clockedUsage(t)
	src := newFakeSource(map[string]fakeRead{"claude": okRead(10), "codex": okRead(20), "pi": {err: errors.New("boom")}})
	hook := &fakeHook{resume: map[string]bool{"claude": true}}
	p := NewUsagePoller(u, src, time.Hour).WithSessionDirs(t.TempDir()).WithReadHook(hook)
	res, err := p.Refresh(ctx, "")
	if err != nil || !slices.Equal(res.Resumed, []string{"claude"}) {
		t.Fatalf("resumed %+v %v", res, err)
	}
	slices.Sort(hook.seen)
	if !slices.Equal(hook.seen, []string{"claude", "codex"}) {
		t.Fatalf("hook saw %v (a failed read must not call it)", hook.seen)
	}
}

func newFakeSource(reads map[string]fakeRead) *fakeSource {
	return &fakeSource{reads: reads, calls: map[string]int{}, version: map[string]string{}}
}

func okRead(used float64) fakeRead {
	return fakeRead{l: agentwire.Limits{Plan: "max", Windows: []agentwire.LimitWindow{{Key: agentwire.WindowWeekly, Minutes: 10080, UsedPercent: used, ResetsAt: usageNow.Add(48 * time.Hour)}}}}
}

// clockedUsage gives a usage store with a clock that a test moves.
func clockedUsage(t *testing.T) (*UsageStore, *time.Time) {
	t.Helper()
	u := NewUsageStore(openStore(t))
	now := usageNow
	u.now = func() time.Time { return now }
	return u, &now
}

func TestEnvAccount(t *testing.T) {
	t.Parallel()
	cfg := &config.Config{Tools: config.ToolsConfig{
		Claude: &config.ToolPin{Env: map[string]string{"GITHUB_TOKEN": "secret:gh"}},
		Codex:  &config.ToolPin{Env: map[string]string{"OPENAI_BASE_URL": "https://example.com/v1"}},
		Variants: map[string]*config.ToolPin{
			"claude-token": {Base: "claude", Env: map[string]string{"CLAUDE_CODE_OAUTH_TOKEN": "secret:t"}},
			"claude-zai":   {Base: "claude", Env: map[string]string{"ANTHROPIC_AUTH_TOKEN": "secret:z", "ANTHROPIC_BASE_URL": "https://api.z.ai/api/anthropic"}},
			"claude-plain": {Base: "claude"},
			// A service variant is an env account, with or without a key in its env.
			"codex-zai": {Base: "codex", Service: &config.HarnessService{ID: "zai", Address: "https://api.z.ai/api/v1", Model: "glm-5.4"}},
			"oc-plain":  {Base: "opencode"},
			"oc-key":    {Base: "opencode", Env: map[string]string{"OPENCODE_SERVICE_KEY": "secret:harness.oc-key.OPENCODE_SERVICE_KEY"}},
			"pi-key":    {Base: "pi", Env: map[string]string{"PI_SERVICE_KEY": "secret:harness.pi-key.PI_SERVICE_KEY"}},
			"omp-plain": {Base: "omp"},
		},
	}}
	for name, want := range map[string]bool{
		"claude": false, "claude-plain": false, "claude-token": true, "claude-zai": true, "codex": true, "grok": false,
		"codex-zai": true, "oc-plain": false, "oc-key": true, "pi-key": true, "omp-plain": false,
	} {
		if got := envAccount(cfg, name); got != want {
			t.Errorf("envAccount(%s) = %v, want %v", name, got, want)
		}
	}
}

func TestUsagePollerEnvAccountDropsProbe(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	u := newTestUsage(t)
	five := agentwire.LimitWindow{Key: agentwire.WindowFiveHour, Minutes: 300, UsedPercent: 30}
	if err := u.Record(ctx, "claude-zai", okRead(88).l, UsageSourceProbe, time.Time{}); err != nil {
		t.Fatal(err)
	}
	if err := u.Record(ctx, "claude-zai", agentwire.Limits{Windows: []agentwire.LimitWindow{five}}, UsageSourceRun, time.Time{}); err != nil {
		t.Fatal(err)
	}
	src := newFakeSource(map[string]fakeRead{"claude-zai": {err: ErrLimitsEnvAccount}})
	p := NewUsagePoller(u, src, time.Hour)
	if res, err := p.Refresh(ctx, "claude-zai"); err != nil || len(res.Errors) != 0 {
		t.Fatalf("refresh %+v %v", res, err)
	}
	if got := p.ReadState("claude-zai"); got != LimitsUnavailable {
		t.Fatalf("state = %q", got)
	}
	list, _ := u.List(ctx)
	if len(list) != 1 || len(list[0].Windows) != 1 || list[0].Windows[0].Source != UsageSourceRun {
		t.Fatalf("want only the run window, got %+v", list)
	}
}
