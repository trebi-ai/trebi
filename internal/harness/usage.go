package harness

import (
	"bufio"
	"cmp"
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"time"

	agentvisor "github.com/trebi-ai/agent-visor"
	agentwire "github.com/trebi-ai/agent-wire"
	config "github.com/trebi-ai/trebi/internal/config"
	"github.com/trebi-ai/trebi/internal/store"
)

// Usage sources (plan 2026-10-08 D12): a run frame, an app-server probe, or
// a Codex rollout file.
const (
	UsageSourceRun         = "run"
	UsageSourceProbe       = "probe"
	UsageSourceSessionFile = "session_file"
)

// Errors of a limits read.
var (
	// ErrRefreshTooSoon is returned when a refresh comes less than a minute
	// after the last read of the same harness.
	ErrRefreshTooSoon = errors.New("limits were read less than a minute ago")
	// ErrLimitsUnavailable means that the harness reads limits, but this
	// login gets no numbers, for example a saved key.
	ErrLimitsUnavailable = errors.New("plan limits are not available for this login")
	// ErrLimitsEnvAccount means that the harness env sets the account, so
	// the probe would read the login of the harness home instead.
	ErrLimitsEnvAccount = fmt.Errorf("%w: the harness env sets the account", ErrLimitsUnavailable)
	// ErrLimitsUnsupported means that the harness version reads no limits.
	ErrLimitsUnsupported = errors.New("this harness reads no plan limits")
	// ErrNotFound means that the name is not a harness.
	ErrNotFound = errors.New("harness not found")
)

// HarnessUsage is the plan limit state of one harness.
type HarnessUsage struct {
	Harness string        `json:"harness"`
	Plan    string        `json:"plan,omitempty"`
	Windows []UsageWindow `json:"windows"`
}

// UsageWindow is one stored limit window. Percent is 0–100; times are
// RFC 3339 UTC.
type UsageWindow struct {
	Key         string  `json:"key"`
	Scope       string  `json:"scope,omitempty"`
	Minutes     int     `json:"minutes"`
	UsedPercent float64 `json:"used_percent"`
	// BelowPercent is an upper bound when the harness gives no exact use. It
	// is above 0 only then, and UsedPercent is 0.
	BelowPercent float64 `json:"below_percent"`
	ResetsAt     string  `json:"resets_at,omitempty"`
	Source       string  `json:"source"`
	ObservedAt   string  `json:"observed_at"`
}

// UsageStore owns the harness_usage rows.
type UsageStore struct {
	st  *store.Store
	now func() time.Time
}

// NewUsageStore creates a usage store.
func NewUsageStore(st *store.Store) *UsageStore {
	return &UsageStore{st: st, now: time.Now}
}

// Record replaces the windows of one harness that the limits name. A probe
// is complete: it deletes the stored windows that it does not name. Another
// source only adds or replaces, except that a read with only below windows
// marks the other stored windows as below. A below window keeps the stored
// reset time while that time is in the future, and an empty plan keeps the
// stored plan. A rejected limit sets harness_state.limit_exceeded; a later
// record with all windows below 100 % clears it.
func (s *UsageStore) Record(ctx context.Context, harness string, l agentwire.Limits, source string, at time.Time) error {
	if harness == "" || (len(l.Windows) == 0 && !l.Rejected) {
		return nil
	}
	if at.IsZero() {
		at = s.now()
	}
	observed := at.UTC().Format(time.RFC3339)
	below := len(l.Windows) > 0
	err := s.st.WithTx(ctx, func(tx *sql.Tx) error {
		plan := l.Plan
		if plan == "" {
			// No row is an empty plan.
			_ = tx.QueryRowContext(ctx, `SELECT plan FROM harness_usage WHERE harness=? AND plan!='' ORDER BY observed_at DESC LIMIT 1`, harness).Scan(&plan)
		}
		for _, w := range l.Windows {
			var resets any
			if !w.ResetsAt.IsZero() {
				resets = w.ResetsAt.UTC().Format(time.RFC3339)
			}
			if w.UsedPercent >= 100 {
				below = false
			}
			if _, err := tx.ExecContext(ctx, `INSERT INTO harness_usage
				(harness, window_key, scope, minutes, used_percent, below_percent, resets_at, plan, source, observed_at)
				VALUES (?,?,?,?,?,?,?,?,?,?)
				ON CONFLICT(harness, window_key, scope, minutes) DO UPDATE SET
					used_percent=excluded.used_percent, below_percent=excluded.below_percent,
					resets_at=CASE WHEN excluded.below_percent > 0 AND excluded.resets_at IS NULL AND harness_usage.resets_at > ?
						THEN harness_usage.resets_at ELSE excluded.resets_at END,
					plan=excluded.plan, source=excluded.source, observed_at=excluded.observed_at`,
				harness, w.Key, w.Scope, w.Minutes, w.UsedPercent, w.Below, resets, plan, source, observed, observed); err != nil {
				return err
			}
		}
		if err := s.settleOthers(ctx, tx, harness, l.Windows, source, observed); err != nil {
			return err
		}
		switch {
		case l.Rejected:
			_, err := tx.ExecContext(ctx, `INSERT INTO harness_state (name, limit_exceeded, updated_at) VALUES (?,1,?)
				ON CONFLICT(name) DO UPDATE SET limit_exceeded=1, updated_at=excluded.updated_at`, harness, observed)
			return err
		case below:
			_, err := tx.ExecContext(ctx, `UPDATE harness_state SET limit_exceeded=0, updated_at=? WHERE name=? AND limit_exceeded=1`, observed, harness)
			return err
		}
		return nil
	})
	if err != nil {
		return err
	}
	_, err = s.st.Append(ctx, store.BusEvent{
		Topic: "harness.usage_updated", Entity: "harness", EntityID: harness, Action: "updated",
		Attrs: map[string]string{"harness": harness, "source": source},
	})
	return err
}

// DropProbe deletes the probe windows of one harness.
func (s *UsageStore) DropProbe(ctx context.Context, harness string) error {
	res, err := s.st.DB().ExecContext(ctx, `DELETE FROM harness_usage WHERE harness=? AND source=?`, harness, UsageSourceProbe)
	if err != nil {
		return err
	}
	if n, err := res.RowsAffected(); err == nil && n == 0 {
		return nil
	}
	_, err = s.st.Append(ctx, store.BusEvent{
		Topic: "harness.usage_updated", Entity: "harness", EntityID: harness, Action: "updated",
		Attrs: map[string]string{"harness": harness, "source": UsageSourceProbe},
	})
	return err
}

// usageKey names one stored window.
type usageKey struct {
	key, scope string
	minutes    int
}

// windowOrder is the display order of window keys.
var windowOrder = []string{agentwire.WindowFiveHour, agentwire.WindowDaily, agentwire.WindowWeekly, agentwire.WindowMonthly, agentwire.WindowCustom} //nolint:gochecknoglobals // static order, never mutated

// List returns the windows of each harness with rows. A window whose reset
// time is past shows 0 % and no reset time.
func (s *UsageStore) List(ctx context.Context) ([]HarnessUsage, error) {
	rows, err := s.st.DB().QueryContext(ctx, `SELECT harness, window_key, scope, minutes, used_percent, below_percent,
		COALESCE(resets_at,''), plan, source, observed_at FROM harness_usage ORDER BY harness, observed_at DESC`)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	now := s.now().UTC()
	out := []HarnessUsage{}
	for rows.Next() {
		var h, plan string
		var w UsageWindow
		if err := rows.Scan(&h, &w.Key, &w.Scope, &w.Minutes, &w.UsedPercent, &w.BelowPercent, &w.ResetsAt, &plan, &w.Source, &w.ObservedAt); err != nil {
			return nil, err
		}
		if t, err := time.Parse(time.RFC3339, w.ResetsAt); err == nil && !t.After(now) {
			w.UsedPercent, w.BelowPercent, w.ResetsAt = 0, 0, ""
		}
		if len(out) == 0 || out[len(out)-1].Harness != h {
			out = append(out, HarnessUsage{Harness: h, Plan: plan})
		}
		out[len(out)-1].Windows = append(out[len(out)-1].Windows, w)
	}
	for i := range out {
		slices.SortStableFunc(out[i].Windows, func(a, b UsageWindow) int {
			if d := slices.Index(windowOrder, a.Key) - slices.Index(windowOrder, b.Key); d != 0 {
				return d
			}
			if d := a.Minutes - b.Minutes; d != 0 {
				return d
			}
			return strings.Compare(a.Scope, b.Scope)
		})
	}
	return out, rows.Err()
}

// lastObserved returns the newest observed_at of one harness.
func (s *UsageStore) lastObserved(ctx context.Context, harness string) time.Time {
	var v sql.NullString
	_ = s.st.DB().QueryRowContext(ctx, `SELECT MAX(observed_at) FROM harness_usage WHERE harness=?`, harness).Scan(&v) // no row is the zero time
	t, _ := time.Parse(time.RFC3339, v.String)
	return t
}

// usageHarnesses is the harness view the poller reads. *Service implements it.
type usageHarnesses interface {
	LimitTargets(ctx context.Context) ([]string, error)
	ReadLimits(ctx context.Context, name string) (agentwire.Limits, error)
	// Version gives the installed version, for the unsupported state.
	Version(ctx context.Context, name string) (agentvisor.Harness, error)
}

// ReadHook sees each successful limits read. It returns true when the read
// ended a pause of that harness.
type ReadHook interface {
	LimitsRead(ctx context.Context, harness string) bool
}

// LimitsState is the result of the last limits read of one harness. The
// empty state means not read yet.
type LimitsState string

// Limits states.
const (
	LimitsOK          LimitsState = "ok"
	LimitsUnavailable LimitsState = "unavailable"
	LimitsUnsupported LimitsState = "unsupported"
	LimitsFailed      LimitsState = "failed"
)

// RefreshResult is the outcome of a refresh. Errors holds the failed reads
// by harness name. Resumed lists the harnesses whose read ended a pause.
type RefreshResult struct {
	Errors  map[string]string `json:"refresh_errors"`
	Resumed []string          `json:"resumed"`
}

// Poller intervals.
const (
	UsagePollEvery   = 15 * time.Minute
	usagePollBackoff = 60 * time.Minute
	usageRefreshGap  = time.Minute
	usageReadWorkers = 4
	usageReadTimeout = 2 * time.Minute
)

// limitsRead is the in-memory read state of one harness.
type limitsRead struct {
	state   LimitsState
	last    time.Time
	next    time.Time
	version string
}

// UsagePoller reads the plan limits of each logged-in harness through the
// visor. For Codex it falls back to the newest rollout file of a TUI run.
type UsagePoller struct {
	usage *UsageStore
	src   usageHarnesses
	every time.Duration
	hook  ReadHook
	// sessionDirs are the Codex rollout roots; tests replace them.
	sessionDirs []string
	log         *slog.Logger

	mu    sync.Mutex
	reads map[string]*limitsRead
}

// NewUsagePoller creates the poller. every is the interval while the reads work.
func NewUsagePoller(usage *UsageStore, src usageHarnesses, every time.Duration) *UsagePoller {
	return &UsagePoller{
		usage: usage, src: src, every: every,
		sessionDirs: []string{filepath.Join(UserHome(), ".codex", "sessions"), filepath.Join(config.HarnessDir("codex"), "sessions")},
		log:         slog.Default().With("source", "harness_usage"),
		reads:       map[string]*limitsRead{},
	}
}

// WithSessionDirs replaces the Codex rollout roots.
func (p *UsagePoller) WithSessionDirs(dirs ...string) *UsagePoller {
	p.sessionDirs = dirs
	return p
}

// WithReadHook sets the hook that sees each successful read.
func (p *UsagePoller) WithReadHook(h ReadHook) *UsagePoller {
	p.hook = h
	return p
}

// Store is the usage store the poller writes.
func (p *UsagePoller) Store() *UsageStore { return p.usage }

// ReadState gives the result of the last read of a harness.
func (p *UsagePoller) ReadState(name string) LimitsState {
	p.mu.Lock()
	defer p.mu.Unlock()
	if r := p.reads[name]; r != nil {
		return r.state
	}
	return ""
}

// Run reads each target at start and then when its read is due, until ctx ends.
func (p *UsagePoller) Run(ctx context.Context) {
	for {
		p.poll(ctx)
		select {
		case <-ctx.Done():
			return
		case <-time.After(p.untilNext()):
		}
	}
}

// Refresh reads one harness now, or each target outside its gap when name is
// empty. It returns ErrRefreshTooSoon when the harness, or each target, was
// read less than a minute ago, and ErrNotFound when name is not a harness.
// Unavailable and unsupported reads are states, not errors.
func (p *UsagePoller) Refresh(ctx context.Context, name string) (RefreshResult, error) {
	res := RefreshResult{Errors: map[string]string{}, Resumed: []string{}}
	if name != "" {
		if !p.claim(ctx, name, true) {
			return res, ErrRefreshTooSoon
		}
		resumed, err := p.read(ctx, name)
		if errors.Is(err, ErrNotFound) {
			return res, err
		}
		if err != nil {
			res.Errors[name] = err.Error()
		}
		if resumed {
			res.Resumed = append(res.Resumed, name)
		}
		return res, nil
	}
	targets, err := p.src.LimitTargets(ctx)
	if err != nil {
		return res, err
	}
	var mu sync.Mutex
	read := p.readAll(ctx, targets, true, func(name string, resumed bool, err error) {
		mu.Lock()
		defer mu.Unlock()
		if err != nil {
			res.Errors[name] = err.Error()
		}
		if resumed {
			res.Resumed = append(res.Resumed, name)
		}
	})
	if len(targets) > 0 && read == 0 {
		return res, ErrRefreshTooSoon
	}
	slices.Sort(res.Resumed)
	return res, nil
}

// poll reads each target whose read is due.
func (p *UsagePoller) poll(ctx context.Context) {
	targets, err := p.src.LimitTargets(ctx)
	if err != nil {
		p.log.Debug("limit targets", "error", err)
		return
	}
	p.retain(targets)
	p.readAll(ctx, targets, false, func(name string, _ bool, err error) {
		if err != nil {
			p.log.Debug("limits read", "harness", name, "error", err)
		}
	})
}

// readAll reads the claimed targets, at most usageReadWorkers at a time. It
// returns the number of reads. done runs after each read.
func (p *UsagePoller) readAll(ctx context.Context, targets []string, forced bool, done func(name string, resumed bool, err error)) int {
	var wg sync.WaitGroup
	sem := make(chan struct{}, usageReadWorkers)
	n := 0
	for _, name := range targets {
		if !p.claim(ctx, name, forced) {
			continue
		}
		n++
		wg.Add(1)
		sem <- struct{}{}
		go func() {
			defer func() { <-sem; wg.Done() }()
			resumed, err := p.read(ctx, name)
			done(name, resumed, err)
		}()
	}
	wg.Wait()
	return n
}

// claim marks the start of a read. A forced read (refresh) needs the last
// read to be older than the gap. A timed read needs its due time to be past,
// or a new version of an unsupported harness.
func (p *UsagePoller) claim(ctx context.Context, name string, forced bool) bool {
	p.mu.Lock()
	r := p.reads[name]
	unsupported, seen := r != nil && r.state == LimitsUnsupported, ""
	if unsupported {
		seen = r.version
	}
	p.mu.Unlock()
	newVersion := false
	if unsupported && !forced {
		h, err := p.src.Version(ctx, name)
		newVersion = err == nil && h.Version != seen
	}

	p.mu.Lock()
	defer p.mu.Unlock()
	now := p.usage.now()
	if r = p.reads[name]; r == nil {
		r = &limitsRead{}
		p.reads[name] = r
	} else if forced && now.Sub(r.last) < usageRefreshGap || !forced && r.next.After(now) && !newVersion {
		return false
	}
	// The due time marks the read as running until finish sets it.
	r.last, r.next = now, now.Add(usagePollBackoff)
	return true
}

// read reads one harness, records the limits, and sets its read state. It
// returns true when the hook says that the read ended a pause.
func (p *UsagePoller) read(ctx context.Context, name string) (bool, error) {
	ctx, cancel := context.WithTimeout(ctx, usageReadTimeout)
	defer cancel()
	l, err := p.src.ReadLimits(ctx, name)
	state := LimitsOK
	switch {
	case errors.Is(err, ErrNotFound):
		p.forget(name)
		return false, err
	case errors.Is(err, ErrLimitsEnvAccount):
		state, err = LimitsUnavailable, nil
		// The probe rows came from the login of the harness home.
		if derr := p.usage.DropProbe(ctx, name); derr != nil {
			p.log.Warn("drop the probe usage", "harness", name, "err", derr)
		}
	case errors.Is(err, ErrLimitsUnavailable):
		state, err = LimitsUnavailable, nil
	case errors.Is(err, ErrLimitsUnsupported):
		state, err = LimitsUnsupported, nil
	case err != nil:
		state = LimitsFailed
	case len(l.Windows) == 0 && !l.Rejected:
		state = LimitsUnavailable
	}
	if name == "codex" && state != LimitsOK {
		if p.recordRollout(ctx) {
			state, err = LimitsOK, nil
		}
	} else if state == LimitsOK {
		if rerr := p.usage.Record(ctx, name, l, UsageSourceProbe, time.Time{}); rerr != nil {
			state, err = LimitsFailed, rerr
		}
	}
	p.finish(ctx, name, state)
	if state != LimitsOK || p.hook == nil {
		return false, err
	}
	return p.hook.LimitsRead(ctx, name), err
}

// recordRollout stores the newest Codex rollout limits when they are newer
// than the stored value. It reports whether it stored them.
func (p *UsagePoller) recordRollout(ctx context.Context) bool {
	l, at, ok := newestRolloutLimits(p.sessionDirs)
	if !ok || !at.After(p.usage.lastObserved(ctx, "codex")) {
		return false
	}
	return p.usage.Record(ctx, "codex", l, UsageSourceSessionFile, at) == nil
}

// finish sets the read state and the next due time of a harness.
func (p *UsagePoller) finish(ctx context.Context, name string, state LimitsState) {
	version := ""
	if state == LimitsUnsupported {
		if h, err := p.src.Version(ctx, name); err == nil {
			version = h.Version
		}
	}
	wait := p.every
	// An unavailable login (a saved key) does not change between reads.
	if state != LimitsOK {
		wait = usagePollBackoff
	}
	p.mu.Lock()
	defer p.mu.Unlock()
	if r := p.reads[name]; r != nil {
		r.state, r.version, r.next = state, version, p.usage.now().Add(wait)
	}
}

// retain drops the read state of a harness that is not a target any more.
func (p *UsagePoller) retain(targets []string) {
	p.mu.Lock()
	defer p.mu.Unlock()
	for name := range p.reads {
		if !slices.Contains(targets, name) {
			delete(p.reads, name)
		}
	}
}

// forget drops the read state of a name that is not a harness.
func (p *UsagePoller) forget(name string) {
	p.mu.Lock()
	defer p.mu.Unlock()
	delete(p.reads, name)
}

// newestRolloutLimits reads the last token_count rate_limits line of the
// newest Codex rollout file under the roots.
func newestRolloutLimits(roots []string) (agentwire.Limits, time.Time, bool) {
	var newest string
	var newestMod time.Time
	for _, root := range roots {
		_ = filepath.WalkDir(root, func(path string, d os.DirEntry, err error) error {
			if err != nil || d.IsDir() || !strings.HasPrefix(d.Name(), "rollout-") || !strings.HasSuffix(d.Name(), ".jsonl") {
				return nil //nolint:nilerr // a missing or unreadable root has no rollout
			}
			if info, err := d.Info(); err == nil && info.ModTime().After(newestMod) {
				newest, newestMod = path, info.ModTime()
			}
			return nil
		})
	}
	if newest == "" {
		return agentwire.Limits{}, time.Time{}, false
	}
	f, err := os.Open(newest)
	if err != nil {
		return agentwire.Limits{}, time.Time{}, false
	}
	defer f.Close()
	var last rolloutLine
	found := false
	sc := bufio.NewScanner(f)
	sc.Buffer(make([]byte, 0, 64*1024), 16*1024*1024)
	for sc.Scan() {
		b := sc.Bytes()
		if !strings.Contains(string(b), `"rate_limits"`) {
			continue
		}
		var line rolloutLine
		if json.Unmarshal(b, &line) != nil || line.Type != "event_msg" || line.Payload.Type != "token_count" || line.Payload.RateLimits == nil {
			continue
		}
		last, found = line, true
	}
	if !found {
		return agentwire.Limits{}, time.Time{}, false
	}
	at, _ := time.Parse(time.RFC3339Nano, last.Timestamp)
	if at.IsZero() {
		at = newestMod
	}
	return last.Payload.RateLimits.limits(at), at.UTC(), true
}

// rolloutLine is one line of a Codex rollout file, reduced to the limits.
type rolloutLine struct {
	Timestamp string `json:"timestamp"`
	Type      string `json:"type"`
	Payload   struct {
		Type       string             `json:"type"`
		RateLimits *rolloutRateLimits `json:"rate_limits"`
	} `json:"payload"`
}

type rolloutRateLimits struct {
	LimitID   string         `json:"limit_id"`
	PlanType  string         `json:"plan_type"`
	Primary   *rolloutWindow `json:"primary"`
	Secondary *rolloutWindow `json:"secondary"`
}

type rolloutWindow struct {
	UsedPercent     float64 `json:"used_percent"`
	WindowMinutes   int     `json:"window_minutes"`
	ResetsAt        int64   `json:"resets_at"`
	ResetsInSeconds int64   `json:"resets_in_seconds"`
}

func (r rolloutRateLimits) limits(at time.Time) agentwire.Limits {
	l := agentwire.Limits{Plan: r.PlanType}
	scope := r.LimitID
	if scope == "codex" {
		scope = ""
	}
	for _, w := range []*rolloutWindow{r.Primary, r.Secondary} {
		if w == nil {
			continue
		}
		lw := agentwire.LimitWindow{Key: agentwire.WindowKey(w.WindowMinutes), Scope: scope, Minutes: w.WindowMinutes, UsedPercent: w.UsedPercent}
		switch {
		case w.ResetsAt > 0:
			lw.ResetsAt = time.Unix(w.ResetsAt, 0).UTC()
		case w.ResetsInSeconds > 0:
			lw.ResetsAt = at.Add(time.Duration(w.ResetsInSeconds) * time.Second).UTC()
		}
		l.Windows = append(l.Windows, lw)
	}
	return l
}

// untilNext is the time to the earliest due read, at most one interval.
func (p *UsagePoller) untilNext() time.Duration {
	p.mu.Lock()
	defer p.mu.Unlock()
	now, wait := p.usage.now(), p.every
	for _, r := range p.reads {
		wait = min(wait, r.next.Sub(now))
	}
	return max(wait, time.Second)
}

// settleOthers handles the stored windows that a read does not name.
func (s *UsageStore) settleOthers(ctx context.Context, tx *sql.Tx, harness string, named []agentwire.LimitWindow, source, observed string) error {
	if len(named) == 0 {
		return nil
	}
	onlyBelow, maxBelow := true, 0.0
	belowOf := map[string]float64{}
	for _, w := range named {
		onlyBelow = onlyBelow && w.Below > 0
		maxBelow = max(maxBelow, w.Below)
		belowOf[w.Key] = max(belowOf[w.Key], w.Below)
	}
	if source != UsageSourceProbe && !onlyBelow {
		return nil
	}
	others, err := s.unnamed(ctx, tx, harness, named)
	if err != nil {
		return err
	}
	for _, k := range others {
		var err error
		if source == UsageSourceProbe {
			_, err = tx.ExecContext(ctx, `DELETE FROM harness_usage WHERE harness=? AND window_key=? AND scope=? AND minutes=?`, harness, k.key, k.scope, k.minutes)
		} else {
			level := cmp.Or(belowOf[k.key], maxBelow)
			_, err = tx.ExecContext(ctx, `UPDATE harness_usage SET used_percent=0, below_percent=?, source=?, observed_at=?
				WHERE harness=? AND window_key=? AND scope=? AND minutes=?`, level, source, observed, harness, k.key, k.scope, k.minutes)
		}
		if err != nil {
			return err
		}
	}
	return nil
}

// unnamed returns the stored windows of harness that named does not hold.
func (s *UsageStore) unnamed(ctx context.Context, tx *sql.Tx, harness string, named []agentwire.LimitWindow) ([]usageKey, error) {
	rows, err := tx.QueryContext(ctx, `SELECT window_key, scope, minutes FROM harness_usage WHERE harness=?`, harness)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []usageKey
	for rows.Next() {
		var k usageKey
		if err := rows.Scan(&k.key, &k.scope, &k.minutes); err != nil {
			return nil, err
		}
		if !slices.ContainsFunc(named, func(w agentwire.LimitWindow) bool {
			return w.Key == k.key && w.Scope == k.scope && w.Minutes == k.minutes
		}) {
			out = append(out, k)
		}
	}
	return out, rows.Err()
}
