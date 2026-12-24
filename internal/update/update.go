// Package update replaces the installed Trebi.app with the bundle of a newer
// release. It downloads the release .dmg, checks it, and swaps the bundle
// when no run is active. Every effect sits behind a small interface.
package update

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"net/http"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"time"

	"github.com/trebi-ai/trebi/internal/home"
)

// TeamID is the Developer ID team that signs the release.
const TeamID = "Q56WK6TB88"

const appName = "Trebi.app"

// ErrManual means that Trebi cannot replace this copy. The user downloads
// the new version.
var ErrManual = errors.New("update needs a manual download")

// ErrChecksum means that the downloaded file differs from SHA256SUMS.
var ErrChecksum = errors.New("checksum does not match")

// ErrCheck means that Prepare cannot find a usable release.
var ErrCheck = errors.New("update check failed")

// ErrBusy means that a check or an update is already in progress, here or in
// another process.
var ErrBusy = errors.New("an update is already in progress")

// Release is one published version.
type Release struct {
	Tag    string
	DMGURL string
	SHA256 string // hex digest of the .dmg, from SHA256SUMS
}

// Version is the tag without the leading "v".
func (r Release) Version() string { return strings.TrimPrefix(r.Tag, "v") }

// Staged is a verified copy of the new bundle, next to the installed one.
type Staged struct {
	App     string
	Dir     string
	Version string

	release func() // frees the lock of Prepare
}

func (s Staged) unlock() {
	if s.release != nil {
		s.release()
	}
}

// Phase is the step of an update.
type Phase string

const (
	PhaseCurrent     Phase = "current"
	PhaseChecking    Phase = "checking"
	PhaseDownloading Phase = "downloading"
	PhaseWaiting     Phase = "waiting"
	PhaseAvailable   Phase = "available"
	PhaseManual      Phase = "manual"
	PhaseFailed      Phase = "failed"
)

// State is the content of the state file. The window shell reads it, also
// while another process updates. An active phase counts only while the lock
// is held.
type State struct {
	Phase        Phase  `json:"phase"`
	Version      string `json:"version,omitempty"` // PhaseFailed: empty when the check failed
	URL          string `json:"url,omitempty"`     // for PhaseManual
	Percent      int    `json:"percent,omitempty"`
	RunningCount int    `json:"running_count,omitempty"`
	CheckedAt    int64  `json:"checked_at,omitempty"` // Unix time of the last good check
	Error        string `json:"error,omitempty"`      // for support only
}

// Doer sends an HTTP request. *http.Client satisfies it.
type Doer interface {
	Do(*http.Request) (*http.Response, error)
}

// Disk mounts the .dmg and copies bundles.
type Disk interface {
	Attach(ctx context.Context, dmg, mountpoint string) error
	Detach(ctx context.Context, mountpoint string) error
	Copy(ctx context.Context, src, dst string) error
}

// Signer checks the code signature of a bundle and returns its team ID.
type Signer interface {
	Verify(ctx context.Context, app string) (teamID string, err error)
}

// Health is what the update needs from the daemon health.
type Health struct {
	Version      string
	RunningCount int
}

// Daemon reads the health of the daemon and controls its drain mode.
type Daemon interface {
	Health(ctx context.Context) (Health, error)
	Drain(ctx context.Context) error
	Undrain(ctx context.Context) error
}

// Agents controls the LaunchAgents. RestartTray ends the calling process
// when the tray calls it, so it is the last step of an update.
type Agents interface {
	Stop() error
	StartDaemon() error
	RestartTray() error
}

// Clock waits.
type Clock interface {
	After(d time.Duration) <-chan time.Time
}

type systemClock struct{}

func (systemClock) After(d time.Duration) <-chan time.Time { return time.After(d) }

// Updater checks for a release and installs it.
type Updater struct {
	current string
	fetch   func(context.Context) (Release, error)

	bundle    string
	teamID    string
	workDir   string
	statePath string
	http      Doer
	disk      Disk
	signer    Signer
	daemon    Daemon
	agents    Agents
	clock     Clock
	log       *slog.Logger

	idleEvery   time.Duration
	verifyEvery time.Duration
	verifyTries int
}

// Option sets one dependency or value of an Updater.
type Option func(*Updater)

// WithBundle sets the path of the installed .app.
func WithBundle(path string) Option { return func(u *Updater) { u.bundle = path } }

// WithWorkDir sets the folder for the download and the mount point.
func WithWorkDir(dir string) Option { return func(u *Updater) { u.workDir = dir } }

// WithStatePath sets the state file. The lock is the same path plus ".lock".
func WithStatePath(path string) Option { return func(u *Updater) { u.statePath = path } }

// WithHTTP sets the client that downloads the .dmg.
func WithHTTP(d Doer) Option { return func(u *Updater) { u.http = d } }

// WithDisk sets the .dmg mounter.
func WithDisk(d Disk) Option { return func(u *Updater) { u.disk = d } }

// WithSigner sets the signature check.
func WithSigner(s Signer) Option { return func(u *Updater) { u.signer = s } }

// WithDaemon sets the health and drain calls.
func WithDaemon(d Daemon) Option { return func(u *Updater) { u.daemon = d } }

// WithAgents sets the LaunchAgent control.
func WithAgents(a Agents) Option { return func(u *Updater) { u.agents = a } }

// WithClock sets the clock.
func WithClock(c Clock) Option { return func(u *Updater) { u.clock = c } }

// WithLogger sets the logger.
func WithLogger(l *slog.Logger) Option { return func(u *Updater) { u.log = l } }

// New builds an Updater. current is the running version. fetch returns the
// newest release. Use WithBundle, WithDaemon, and WithAgents to allow an
// install.
func New(current string, fetch func(context.Context) (Release, error), opts ...Option) *Updater {
	u := &Updater{
		current:     current,
		fetch:       fetch,
		teamID:      TeamID,
		workDir:     os.TempDir(),
		statePath:   home.UpdateStatePath(),
		http:        &http.Client{},
		disk:        SystemDisk{},
		signer:      SystemSigner{},
		clock:       systemClock{},
		log:         slog.Default().With("source", "update"),
		idleEvery:   30 * time.Second,
		verifyEvery: time.Second,
		verifyTries: 90,
	}
	for _, o := range opts {
		o(u)
	}
	return u
}

// Check fetches the newest release. The bool is true when it is newer than
// the running version.
func (u *Updater) Check(ctx context.Context) (Release, bool, error) {
	r, err := u.fetch(ctx)
	if err != nil {
		return Release{}, false, err
	}
	return r, Newer(r.Tag, u.current), nil
}

// Eligible returns an error that wraps ErrManual when Trebi cannot replace
// the installed bundle without an administrator: no bundle, a Homebrew
// Caskroom path, a symbolic link, or a folder that the user cannot write.
func (u *Updater) Eligible() error {
	if u.bundle == "" {
		return fmt.Errorf("%w: Trebi does not run from an app", ErrManual)
	}
	if info, err := os.Lstat(u.bundle); err != nil || info.Mode()&os.ModeSymlink != 0 {
		return fmt.Errorf("%w: %s is a link", ErrManual, u.bundle)
	}
	resolved, err := filepath.EvalSymlinks(u.bundle)
	if err != nil {
		resolved = u.bundle
	}
	for _, p := range []string{u.bundle, resolved} {
		if strings.Contains(filepath.ToSlash(p), "/Caskroom/") {
			return fmt.Errorf("%w: Homebrew owns %s", ErrManual, p)
		}
	}
	for _, dir := range []string{filepath.Dir(u.bundle), u.bundle, filepath.Join(u.bundle, "Contents")} {
		if !writable(dir) {
			return fmt.Errorf("%w: %s is not writable", ErrManual, dir)
		}
	}
	return nil
}

// PlanKind says what to do about a release.
type PlanKind int

const (
	// PlanNone: the running version is the newest.
	PlanNone PlanKind = iota
	// PlanManual: a newer release exists, but the user must download it.
	PlanManual
	// PlanAvailable: a newer release exists, and nothing was downloaded.
	PlanAvailable
	// PlanReady: Staged holds the new bundle. Call ApplyWhenIdle or Replace.
	PlanReady
)

// Plan is the result of Prepare.
type Plan struct {
	Kind    PlanKind
	Release Release
	Staged  Staged
	Reason  error // for PlanManual
}

// Prepare checks for a release. With download, it stages the release when this
// copy can update itself. A PlanReady plan holds the lock until ApplyWhenIdle
// or Replace returns.
func (u *Updater) Prepare(ctx context.Context, download bool) (Plan, error) {
	release, ok, err := home.TryLock(u.statePath + ".lock")
	if err != nil {
		return Plan{}, fmt.Errorf("update lock: %w", err)
	}
	if !ok {
		return Plan{}, ErrBusy
	}
	plan, err := u.prepare(ctx, download)
	if err != nil || plan.Kind != PlanReady {
		release()
		return plan, err
	}
	plan.Staged.release = release
	return plan, nil
}

// Stage downloads the .dmg, checks its digest, copies the app out of it into
// a hidden folder next to the installed bundle, and checks the signature.
func (u *Updater) Stage(ctx context.Context, r Release) (Staged, error) {
	if err := u.Eligible(); err != nil {
		return Staged{}, err
	}
	if r.DMGURL == "" || r.SHA256 == "" {
		return Staged{}, fmt.Errorf("release %s has no .dmg or no checksum", r.Tag)
	}
	work, err := os.MkdirTemp(u.workDir, "trebi-update-")
	if err != nil {
		return Staged{}, err
	}
	defer os.RemoveAll(work)
	dmg := filepath.Join(work, "Trebi.dmg")
	if err := u.download(ctx, r, dmg); err != nil {
		return Staged{}, err
	}
	mnt := filepath.Join(work, "mnt")
	if err := os.Mkdir(mnt, 0o755); err != nil {
		return Staged{}, err
	}
	if err := u.disk.Attach(ctx, dmg, mnt); err != nil {
		return Staged{}, fmt.Errorf("mount: %w", err)
	}
	defer func() {
		if err := u.disk.Detach(context.WithoutCancel(ctx), mnt); err != nil {
			u.log.Warn("detach failed", "error", err)
		}
	}()

	parent := filepath.Dir(u.bundle)
	u.removeStale(parent)
	dir, err := os.MkdirTemp(parent, ".trebi-update-")
	if err != nil {
		return Staged{}, err
	}
	app := filepath.Join(dir, filepath.Base(u.bundle))
	if err := u.disk.Copy(ctx, filepath.Join(mnt, appName), app); err != nil {
		_ = os.RemoveAll(dir)
		return Staged{}, fmt.Errorf("copy app: %w", err)
	}
	team, err := u.signer.Verify(ctx, app)
	if err == nil && team != u.teamID {
		err = fmt.Errorf("team %q, want %q", team, u.teamID)
	}
	if err != nil {
		_ = os.RemoveAll(dir)
		return Staged{}, fmt.Errorf("signature: %w", err)
	}
	return Staged{App: app, Dir: dir, Version: r.Version()}, nil
}

// ApplyWhenIdle waits until no run is active, pauses new runs, replaces the
// bundle, restarts the agents, and checks the version. It restores the old
// bundle when a step fails. It ends the tray last.
func (u *Updater) ApplyWhenIdle(ctx context.Context, st Staged) error {
	defer st.unlock()
	defer os.RemoveAll(st.Dir)
	if err := u.drainWhenIdle(ctx, st.Version); err != nil {
		return u.fail(st.Version, err)
	}
	// A cancel must not stop a swap half way.
	ctx = context.WithoutCancel(ctx)
	old, err := u.swap(ctx, st)
	if err != nil {
		return u.fail(st.Version, err)
	}
	u.save(State{Phase: PhaseCurrent})
	var errs []error
	if err := u.daemon.Undrain(ctx); err != nil {
		errs = append(errs, fmt.Errorf("undrain: %w", err))
	}
	if err := os.RemoveAll(old); err != nil {
		errs = append(errs, fmt.Errorf("remove old app: %w", err))
	}
	if err := u.agents.RestartTray(); err != nil {
		errs = append(errs, fmt.Errorf("restart tray: %w", err))
	}
	return errors.Join(errs...)
}

// Replace puts the staged bundle in place for a copy with no daemon. A failed
// move keeps the old bundle.
func (u *Updater) Replace(st Staged) error {
	defer st.unlock()
	defer os.RemoveAll(st.Dir)
	old, err := u.exchange(st)
	if err != nil {
		return u.fail(st.Version, err)
	}
	u.save(State{Phase: PhaseCurrent})
	if err := os.RemoveAll(old); err != nil {
		u.log.Warn("remove old app failed", "error", err)
	}
	return nil
}

// drainWhenIdle polls until no run is active, then drains. A run can start
// between the poll and the drain, so it counts again after the drain.
func (u *Updater) drainWhenIdle(ctx context.Context, version string) error {
	for {
		h, err := u.daemon.Health(ctx)
		if err == nil && h.RunningCount == 0 {
			if err := u.daemon.Drain(ctx); err != nil {
				return fmt.Errorf("drain: %w", err)
			}
			if h, err = u.daemon.Health(ctx); err == nil && h.RunningCount == 0 {
				return nil
			}
			if err := u.daemon.Undrain(ctx); err != nil {
				return fmt.Errorf("undrain: %w", err)
			}
		}
		if err == nil {
			u.save(State{Phase: PhaseWaiting, Version: version, RunningCount: h.RunningCount})
		}
		select {
		case <-ctx.Done():
			return ctx.Err()
		case <-u.clock.After(u.idleEvery):
		}
	}
}

// swap replaces the bundle and starts the new daemon. It returns the path of
// the old bundle. After an error, the old bundle is back.
func (u *Updater) swap(ctx context.Context, st Staged) (string, error) {
	if err := u.agents.Stop(); err != nil {
		return "", u.resumeAfter(ctx, fmt.Errorf("stop daemon: %w", err))
	}
	old, err := u.exchange(st)
	if err != nil {
		return "", u.resumeAfter(ctx, err)
	}
	if err := u.agents.StartDaemon(); err != nil {
		return "", u.rollback(ctx, old, fmt.Errorf("start daemon: %w", err))
	}
	if err := u.waitVersion(ctx, st.Version); err != nil {
		return "", u.rollback(ctx, old, err)
	}
	return old, nil
}

// exchange moves the installed bundle aside and the staged bundle into its
// place. It returns the path of the old bundle.
func (u *Updater) exchange(st Staged) (string, error) {
	old := u.bundle + ".old"
	_ = os.RemoveAll(old)
	if err := os.Rename(u.bundle, old); err != nil {
		return "", fmt.Errorf("move old app: %w", err)
	}
	if err := os.Rename(st.App, u.bundle); err != nil {
		cause := fmt.Errorf("move new app: %w", err)
		if rerr := os.Rename(old, u.bundle); rerr != nil {
			cause = errors.Join(cause, fmt.Errorf("restore old app: %w", rerr))
		}
		return "", cause
	}
	return old, nil
}

// rollback puts the old bundle back and starts the old daemon.
func (u *Updater) rollback(ctx context.Context, old string, cause error) error {
	if err := u.agents.Stop(); err != nil {
		cause = errors.Join(cause, fmt.Errorf("stop daemon: %w", err))
	}
	if err := os.RemoveAll(u.bundle); err != nil {
		return errors.Join(cause, fmt.Errorf("remove new app: %w", err))
	}
	if err := os.Rename(old, u.bundle); err != nil {
		return errors.Join(cause, fmt.Errorf("restore old app: %w", err))
	}
	return u.resumeAfter(ctx, cause)
}

// resumeAfter starts the daemon, leaves drain mode, and returns cause.
func (u *Updater) resumeAfter(ctx context.Context, cause error) error {
	if err := u.agents.StartDaemon(); err != nil {
		return errors.Join(cause, fmt.Errorf("start daemon: %w", err))
	}
	if err := u.waitVersion(ctx, ""); err != nil {
		return errors.Join(cause, err)
	}
	if err := u.daemon.Undrain(ctx); err != nil {
		return errors.Join(cause, fmt.Errorf("undrain: %w", err))
	}
	return cause
}

// waitVersion polls the health until the daemon answers. A want other than
// "" must match the version at once.
func (u *Updater) waitVersion(ctx context.Context, want string) error {
	var last error
	for range u.verifyTries {
		h, err := u.daemon.Health(ctx)
		switch {
		case err != nil:
			last = err
		case want != "" && strings.TrimPrefix(h.Version, "v") != want:
			return fmt.Errorf("version after restart is %s, want %s", h.Version, want)
		default:
			return nil
		}
		select {
		case <-ctx.Done():
			return ctx.Err()
		case <-u.clock.After(u.verifyEvery):
		}
	}
	return fmt.Errorf("daemon does not answer after restart: %w", last)
}

// IsDMGAsset reports whether name is the release .dmg.
func IsDMGAsset(name string) bool {
	return strings.HasPrefix(name, "Trebi-") && strings.HasSuffix(name, "-universal.dmg")
}

// Newer reports whether latest's major.minor.patch triple is greater than
// current's. A current that is not a version (dev) is never older.
func Newer(latest, current string) bool {
	lt, ok := parseTriple(latest)
	if !ok {
		return false
	}
	ct, ok := parseTriple(current)
	if !ok {
		return false
	}
	for i := range lt {
		if lt[i] != ct[i] {
			return lt[i] > ct[i]
		}
	}
	return false
}

func parseTriple(v string) ([3]int, bool) {
	var out [3]int
	v = strings.TrimPrefix(v, "v")
	if v == "" || v == "dev" {
		return out, false
	}
	core := v
	if i := strings.IndexAny(core, "-+"); i >= 0 {
		core = core[:i]
	}
	parts := strings.Split(core, ".")
	if len(parts) != 3 {
		return out, false
	}
	for i, p := range parts {
		n, err := strconv.Atoi(p)
		if err != nil {
			return out, false
		}
		out[i] = n
	}
	return out, true
}

func writable(dir string) bool {
	f, err := os.CreateTemp(dir, ".trebi-write-*")
	if err != nil {
		return false
	}
	_ = f.Close()
	return os.Remove(f.Name()) == nil
}

func (u *Updater) prepare(ctx context.Context, download bool) (Plan, error) {
	last := u.load()
	u.save(State{Phase: PhaseChecking})
	r, newer, err := u.Check(ctx)
	if err == nil && newer && r.DMGURL == "" {
		err = fmt.Errorf("release %s has no .dmg", r.Tag)
	}
	if err != nil {
		err = fmt.Errorf("%w: %w", ErrCheck, err)
		if last.Phase == PhaseAvailable || last.Phase == PhaseManual {
			u.save(last)
			return Plan{}, err
		}
		return Plan{}, u.fail("", err)
	}
	now := time.Now().Unix()
	if !newer {
		u.save(State{Phase: PhaseCurrent, CheckedAt: now})
		return Plan{Kind: PlanNone, Release: r}, nil
	}
	if err := u.Eligible(); err != nil {
		u.save(State{Phase: PhaseManual, Version: r.Version(), URL: r.DMGURL, CheckedAt: now})
		return Plan{Kind: PlanManual, Release: r, Reason: err}, nil
	}
	if !download {
		u.save(State{Phase: PhaseAvailable, Version: r.Version(), CheckedAt: now})
		return Plan{Kind: PlanAvailable, Release: r}, nil
	}
	u.save(State{Phase: PhaseDownloading, Version: r.Version(), CheckedAt: now})
	st, err := u.Stage(ctx, r)
	if err != nil {
		return Plan{}, u.fail(r.Version(), err)
	}
	return Plan{Kind: PlanReady, Release: r, Staged: st}, nil
}

// fail saves the failure and returns err. version is empty for a failed check.
func (u *Updater) fail(version string, err error) error {
	u.save(State{Phase: PhaseFailed, Version: version, Error: err.Error()})
	return err
}

// load reads the state file. A file that does not read gives the zero State.
func (u *Updater) load() State {
	var s State
	if data, err := os.ReadFile(u.statePath); err != nil || json.Unmarshal(data, &s) != nil {
		return State{}
	}
	return s
}

// save writes the state file. A zero CheckedAt keeps the time in the file. An
// error never stops an update. Only the holder of the lock saves.
func (u *Updater) save(s State) {
	if s.CheckedAt == 0 {
		s.CheckedAt = u.load().CheckedAt
	}
	data, err := json.Marshal(s)
	if err == nil {
		tmp := u.statePath + ".tmp"
		if err = os.WriteFile(tmp, data, 0o600); err == nil {
			err = os.Rename(tmp, u.statePath)
		}
	}
	if err != nil {
		u.log.Warn("save update state failed", "error", err)
	}
}

func (u *Updater) removeStale(parent string) {
	stale, _ := filepath.Glob(filepath.Join(parent, ".trebi-update-*"))
	for _, p := range stale {
		_ = os.RemoveAll(p)
	}
}

// download writes the .dmg to dst and checks its digest. It saves the state for
// each new whole percent.
func (u *Updater) download(ctx context.Context, r Release, dst string) error {
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, r.DMGURL, nil)
	if err != nil {
		return err
	}
	resp, err := u.http.Do(req)
	if err != nil {
		return fmt.Errorf("download: %w", err)
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		return fmt.Errorf("download: %s", resp.Status)
	}
	f, err := os.Create(dst)
	if err != nil {
		return err
	}
	sum := sha256.New()
	progress := &meter{total: resp.ContentLength, report: func(percent int) {
		u.save(State{Phase: PhaseDownloading, Version: r.Version(), Percent: percent})
	}}
	_, err = io.Copy(io.MultiWriter(f, sum, progress), resp.Body)
	if cerr := f.Close(); err == nil {
		err = cerr
	}
	if err != nil {
		return fmt.Errorf("download: %w", err)
	}
	if got := hex.EncodeToString(sum.Sum(nil)); !strings.EqualFold(got, r.SHA256) {
		return fmt.Errorf("%w: got %s, want %s", ErrChecksum, got, r.SHA256)
	}
	return nil
}

// meter is an io.Writer that reports each new whole percent of total. An
// unknown total reports nothing.
type meter struct {
	total, done int64
	percent     int
	report      func(percent int)
}

func (m *meter) Write(p []byte) (int, error) {
	m.done += int64(len(p))
	if m.total > 0 {
		if percent := int(m.done * 100 / m.total); percent > m.percent {
			m.percent = percent
			m.report(percent)
		}
	}
	return len(p), nil
}
