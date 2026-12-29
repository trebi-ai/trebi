package apps

import (
	"bufio"
	"bytes"
	"cmp"
	"context"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"maps"
	"net"
	"net/http"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"sync"
	"syscall"
	"time"

	"github.com/trebi-ai/trebi/internal/apps/records"
	"github.com/trebi-ai/trebi/internal/artifacts"
	"github.com/trebi-ai/trebi/internal/connectors/protocol"
	"github.com/trebi-ai/trebi/internal/home"
	"github.com/trebi-ai/trebi/internal/procgroup"
	"github.com/trebi-ai/trebi/internal/redact"
	"github.com/trebi-ai/trebi/internal/secrets"
	"github.com/trebi-ai/trebi/internal/store"
	"github.com/trebi-ai/trebi/internal/streamlog"
)

// State is the state of the service of an app.
type State string

// Reason says why a service is in its state.
type Reason string

// Status is the state of the service of one app.
type Status struct {
	State       State      `json:"state"`
	Reason      Reason     `json:"reason,omitempty"`
	Message     string     `json:"message,omitempty"`
	Version     int        `json:"version"`
	Port        int        `json:"port,omitempty"`
	PID         int        `json:"pid,omitempty"`
	StartedAt   *time.Time `json:"started_at,omitempty"`
	NextStartAt *time.Time `json:"next_start_at,omitempty"`
	Restarts    int        `json:"restarts"`
	InFlight    int        `json:"in_flight"`
}

// Gate decides if a service may start. The supervisor asks it before each start.
type Gate interface {
	CanStart(ctx context.Context, a App) error
}

// SecretExpander gives the values of the secrets of a service. *secretsvc.Service implements it.
type SecretExpander interface {
	Expand(ctx context.Context, env map[string]string, u secrets.Use) (secrets.Expanded, error)
}

// appAddresses gives the address of an app on the private network. The listener of the app address implements it.
type appAddresses interface {
	NetworkAppURL(ctx context.Context, a App) string
}

// closedGate is the gate of a supervisor with no approval: it refuses each start.
type closedGate struct{}

// openGate is the gate of a supervisor with no gate set: it allows each start.
type openGate struct{}

// SupervisorOptions holds the limits of the supervisor. The zero value gives the defaults.
type SupervisorOptions struct {
	Shadow bool
	// StartWait is how long a start waits for the health answer of the service.
	StartWait time.Duration
	// HealthEvery is the time between two health checks of a start.
	HealthEvery time.Duration
	// HealthyAfter is the healthy run time that resets the backoff.
	HealthyAfter time.Duration
	// StopWait is how long a stop waits for the end of the run loop of a service.
	StopWait time.Duration
	// ExitWait is the time between SIGTERM and SIGKILL to the process group.
	ExitWait time.Duration
	// IdleStop replaces the idle time of each service with start on_demand. Zero is the idle time of the manifest.
	IdleStop time.Duration
	Backoff  procgroup.Backoff
	// listeners gives the TCP listeners of a service; a test can give a list.
	listeners listenLister
}

type listenLister func(ctx context.Context, pid int) ([]procgroup.Listener, error)

// EnvOpts holds what changes between two starts of one service.
type EnvOpts struct {
	Port  int
	Token string
	// Check is the probe of a check: no address of Trebi, no token, and no secret value.
	Check bool
	// Tool is the run of a tool of the app. Env then gives only what Trebi adds: ToolLaunch.Environ puts it over the base env.
	Tool bool
	// DataDir replaces the data folder of the app. Empty is that folder.
	DataDir string
	Use     secrets.Use
}

// MissingSecretsError is a start of a service that names a secret with no value. Names holds the names and no value.
type MissingSecretsError struct{ Names []string }

// Supervisor runs the service of each app as its own child process. It starts the service, watches its health, restarts it after a failure, stops it after a quiet time, and reports each change of state.
type Supervisor struct {
	st      *store.Store
	apps    *Service
	bun     *Bun
	secrets SecretExpander
	tokens  *Tokens
	gate    Gate
	opts    SupervisorOptions
	log     *slog.Logger
	client  *http.Client   // the health checks
	wg      sync.WaitGroup // the run loops and the readers of their output
	// notes limits the notes of the services that become rows of the activity.
	notes noteLimit

	// mu guards each field below it. A lock order exists in two places only: reserve and initial hold the mu of a proc and then take mu (heldWorkspace).
	mu       sync.Mutex
	procs    map[string]*proc
	held     map[string]bool // the workspaces of a move and the apps of a restore in progress: their services do not start
	localURL string
	urlSet   chan struct{} // SetLocalURL closes it; nil after that
	// runCtx is the lifetime of the daemon. Each run loop derives from it.
	runCtx  context.Context
	stopped bool
	addrs   appAddresses
}

var _ backends = (*Supervisor)(nil) // the listener of the app address asks Acquire

// proc is the record of the service of one app. mu guards each field after id.
type proc struct {
	id          string
	mu          sync.Mutex
	app         App // the row as the supervisor last read it
	state       State
	reason      Reason
	message     string
	version     int // the version of the last start
	pid         int
	port        int
	startedAt   time.Time
	nextStartAt time.Time // set while a restart waits for its backoff
	restarts    int
	inFlight    int
	idle        *time.Timer   // the idle clock of a service with start on_demand
	changed     chan struct{} // closed at each change of the state
	loop        *loop         // nil when no run loop runs
}

// loop is one run loop of a service: a start, the wait for the end, and the restarts after it. It ends when its context ends, or when the restart policy stops.
type loop struct {
	ctx    context.Context
	cancel context.CancelFunc
	done   chan struct{} // closed when supervise returns
	cmd    *exec.Cmd     // the process that runs; the mu of the proc guards it
	// stopping is set when a stop asked this loop to end. The loop then sets no state: the stop set it.
	stopping bool // the mu of the proc guards it
}

// runner is one process of a service, from its start to its end.
type runner struct {
	s       *Supervisor
	app     App
	version int
	cmd     *exec.Cmd
	port    int
	token   string
	out     *output
	waited  chan error // holds one value: the error of Wait
}

// output is where the lines of a service go: its stream log, and a buffer that keeps the start of the output for a probe. note reads each line of the stdout after the log: a note of the app becomes a row of the activity.
type output struct {
	mu   sync.Mutex
	log  streamlog.File // the zero value writes no log
	buf  bytes.Buffer   // empty when keep is 0
	keep int
	note func(ctx context.Context, line string)
	// offer takes each line for the problems of the app; nil takes nothing.
	offer func(LogLine)
	hide  *redact.Set    // the secret values of the app; nil hides nothing
	tail  []string       // the last lines of stderr
	wg    sync.WaitGroup // the readers of stdout and of stderr
}

// end says how one run of a service ended.
type end int

// exit is the result of one run of a service.
type exit struct {
	how       end
	reason    Reason
	message   string
	policy    RestartPolicy // of the version that ran
	onDemand  bool
	healthyAt time.Time // when the service answered its health check; zero when it never did
}

// startRule is a start rule that stops a start, with the state that it sets.
type startRule struct {
	state  State
	reason Reason
	msg    string
}

// acquireTry is the state of one call of Acquire across its loop.
type acquireTry struct {
	started       bool      // this call started the service
	restartWaited bool      // this call waited for one planned restart
	deadline      time.Time // the end of the context of the call; zero when there is none
}

// stateAttrs are the attrs of app.state.
type stateAttrs struct {
	ArtifactID  string     `json:"artifact_id"`
	Name        string     `json:"name"`
	Workspace   string     `json:"workspace"`
	State       State      `json:"state"`
	Reason      Reason     `json:"reason,omitempty"`
	Version     int        `json:"version"`
	NextStartAt *time.Time `json:"next_start_at,omitempty"`
}

// The states of a service. An app with no service is ready.
const (
	StateReady         State = "ready"
	StateSleeping      State = "sleeping"
	StateStarting      State = "starting"
	StateNeedsApproval State = "needs_approval"
	StateCrashed       State = "crashed"
	StateStopped       State = "stopped"
)

// The reasons of a state.
const (
	ReasonIdle          Reason = "idle"
	ReasonUser          Reason = "user"
	ReasonExit          Reason = "exit"
	ReasonHealthTimeout Reason = "health_timeout"
	ReasonSecretMissing Reason = "secret_missing"
	ReasonSecretsLocked Reason = "secrets_locked"
	ReasonNoBun         Reason = "no_bun"
	ReasonInstallFailed Reason = "install_failed"
	ReasonShadow        Reason = "shadow"
	ReasonNewVersion    Reason = "new_version"
	ReasonDenied        Reason = "denied"
	ReasonOpenPort      Reason = "open_port"
)

// The kinds of end of one run.
const (
	endStopped end = iota // a stop ended the run: the stop set the state
	endRefused            // a start rule stopped the start: the rule set the state
	endFailed             // the service ended with an error, or gave no health answer
	endClean              // the service ended with no error
)

// Limits and names of a service.
const (
	appHost = "127.0.0.1"
	// probeOutput is the most output that a probe keeps.
	probeOutput = 16 << 10
	// healthLimit is the longest wait for one answer of a health check.
	healthLimit  = 5 * time.Second
	leftReason   = "left_by_old_daemon"
	actorPrefix  = "app:"
	stateTopic   = "app.state"
	shadowHold   = "shadow mode starts no service"
	checkFlag    = "TREBI_APP_CHECK"
	stderrTail   = 20
	noHealthText = "no health answer in "
)

var (
	errServiceEnded = errors.New("the service ended")
	errLeftOpen     = errors.New("the service ended and left its output open")
)

// NewSupervisor makes the supervisor. Its gate refuses each start until WithGate sets another one: a person approves a service before its first start.
func NewSupervisor(st *store.Store, apps *Service, bun *Bun, sec SecretExpander, tokens *Tokens, opts SupervisorOptions) *Supervisor {
	opts = opts.withDefaults()
	if tokens == nil {
		tokens = NewTokens()
	}
	return &Supervisor{
		st: st, apps: apps, bun: bun, secrets: sec, tokens: tokens, gate: closedGate{}, opts: opts,
		procs: map[string]*proc{}, held: map[string]bool{}, urlSet: make(chan struct{}),
		client: &http.Client{Timeout: min(opts.StartWait, healthLimit)},
		log:    slog.Default().With("source", "apps"),
	}
}

// WithGate sets the gate that approves a start. Nil allows each start.
func (s *Supervisor) WithGate(g Gate) *Supervisor {
	if g == nil {
		g = openGate{}
	}
	s.gate = g
	return s
}

// SetLocalURL sets the address of Trebi on this machine. It goes into TREBI_URL, and the starts that wait for it go on.
func (s *Supervisor) SetLocalURL(url string) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.localURL = url
	if s.urlSet != nil {
		close(s.urlSet)
		s.urlSet = nil
	}
}

// SetAddresses sets the source of TREBI_APP_URL, the address of an app on the private network. With none, the value is empty.
func (s *Supervisor) SetAddresses(a appAddresses) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.addrs = a
}

// StartAll kills each service group that a daemon before this one left, then starts each service with start always that is not stopped. The starts wait for SetLocalURL. In shadow mode it starts nothing.
func (s *Supervisor) StartAll(ctx context.Context) {
	if s.apps == nil {
		return
	}
	s.sweep(ctx)
	s.mu.Lock()
	s.runCtx, s.stopped = ctx, false
	wait := s.urlSet
	s.mu.Unlock()
	if wait != nil {
		select {
		case <-wait:
		case <-ctx.Done():
			return
		}
	}
	s.startApps(ctx)
}

// Wait ends when each run loop of each service ended, or when ctx ends first. Call it after StopAll.
func (s *Supervisor) Wait(ctx context.Context) error {
	done := make(chan struct{})
	go func() { // ends when the loops end
		s.wg.Wait()
		close(done)
	}()
	select {
	case <-done:
		return nil
	case <-ctx.Done():
		return ctx.Err()
	}
}

// StopAll stops each service and starts nothing again. After it, Acquire answers ErrAppStopped.
func (s *Supervisor) StopAll() {
	s.mu.Lock()
	s.stopped = true
	procs := slices.Collect(maps.Values(s.procs))
	s.mu.Unlock()
	for _, p := range procs {
		p.mu.Lock()
		l := p.loop
		if l != nil || p.idle != nil {
			p.stopIdle()
			s.setStateLocked(p, StateStopped, "", "", time.Time{})
		}
		if l != nil {
			l.stopping = true
		}
		p.mu.Unlock()
		if l != nil {
			l.cancel() // SIGTERM, then SIGKILL after ExitWait
		}
	}
}

// Start starts the service of an app as a person asks: it clears the stop, then the gate decides the start. A service that runs stays as it is. Errors: ErrNoService, ErrAppStopped, ErrNeedsApproval, artifacts.ErrNotFound.
func (s *Supervisor) Start(ctx context.Context, artifactID string) error {
	a, err := s.serviceApp(ctx, artifactID)
	if err != nil {
		return err
	}
	if err := s.apps.SetStopped(ctx, artifactID, false); err != nil {
		return err
	}
	a.Stopped = false
	_, err = s.reserve(ctx, s.procOf(a), ReasonUser)
	return err
}

// Stop stops the service of an app as a person asks. The stop stays across a restart of the daemon. The group gets SIGTERM, then SIGKILL after ExitWait. Errors: ErrNoService, artifacts.ErrNotFound.
func (s *Supervisor) Stop(ctx context.Context, artifactID string) error {
	a, err := s.serviceApp(ctx, artifactID)
	if err != nil {
		return err
	}
	if err := s.apps.SetStopped(ctx, artifactID, true); err != nil {
		return err
	}
	a.Stopped = true
	s.tokens.RevokeApp(artifactID)
	p := s.procOf(a)
	if l := s.stopLoop(p, StateStopped, ReasonUser, ""); l != nil {
		s.halt(p, l)
	}
	s.log.InfoContext(ctx, "app.stopped", "artifact_id", a.ArtifactID, "name", a.Name, "reason", ReasonUser)
	return nil
}

// Restart stops the service of an app and starts it again. The stop column stays false. Errors: as Start.
func (s *Supervisor) Restart(ctx context.Context, artifactID string) error {
	a, err := s.serviceApp(ctx, artifactID)
	if err != nil {
		return err
	}
	if err := s.apps.SetStopped(ctx, artifactID, false); err != nil {
		return err
	}
	a.Stopped = false
	p := s.procOf(a)
	if l := s.stopLoop(p, StateStopped, ReasonUser, ""); l != nil {
		s.halt(p, l)
		s.log.InfoContext(ctx, "app.stopped", "artifact_id", a.ArtifactID, "name", a.Name, "reason", ReasonUser)
	}
	// The start does not end with the call: a service that stopped must come back.
	if _, err := s.reserve(context.WithoutCancel(ctx), p, ReasonUser); err != nil {
		return err
	}
	p.addRestart()
	s.log.InfoContext(ctx, "app.restarted", "artifact_id", a.ArtifactID, "name", a.Name, "reason", ReasonUser)
	return nil
}

// Reload tells the supervisor that a save installed a new version of the app. A service that runs, starts, or waits for a restart stops and starts on the new version. A service with start always starts. A service that sleeps, and one that a person stopped, stays as it is. A service that stopped for an open port starts on the new version. The old tokens of the app end.
func (s *Supervisor) Reload(ctx context.Context, a App) {
	if a.Manifest.Service == nil {
		s.Forget(ctx, a.ArtifactID) // the new version has no service
		return
	}
	s.tokens.RevokeApp(a.ArtifactID)
	p := s.procOf(a)
	always := a.Manifest.Service.Start == StartAlways
	p.mu.Lock()
	st, reason, l := p.state, p.reason, p.loop
	p.mu.Unlock()
	if l != nil {
		s.stopLoop(p, StateStopped, ReasonNewVersion, "")
		s.halt(p, l)
		s.log.InfoContext(ctx, "app.restarted", "artifact_id", a.ArtifactID, "name", a.Name, "reason", ReasonNewVersion)
	} else {
		switch {
		case st == StateStopped && (reason == ReasonNewVersion || reason == ReasonOpenPort): // Halt or the port check stopped it
		case st == StateStopped && reason != ReasonExit:
			return // a stop that a person, the shadow mode, or the gate holds
		case !always:
			return // a service with start on_demand starts at its next request
		}
	}
	// The start does not end with the call of the save: the new version must run.
	_, _ = s.reserve(context.WithoutCancel(ctx), p, ReasonNewVersion) // a start rule sets the state when the start fails
}

// Halt stops a service that runs, for a change of its tables. It starts nothing: the next Reload starts it.
func (s *Supervisor) Halt(ctx context.Context, artifactID string) {
	a, err := s.serviceApp(ctx, artifactID)
	if err != nil {
		return
	}
	p := s.procOf(a)
	p.mu.Lock()
	running := p.loop != nil
	p.mu.Unlock()
	if !running {
		return
	}
	s.tokens.RevokeApp(artifactID)
	if l := s.stopLoop(p, StateStopped, ReasonNewVersion, ""); l != nil {
		s.halt(p, l)
	}
}

// Refresh asks the gate again for the service of an app. The approvals call it after they write the approval of the app: when a version asks, and after a person decides. When the gate allows the start, a service that waits for approval, or that the gate denied, goes on: one with start always starts, and one with start on_demand sleeps. When the gate refuses, the service takes the state of the rule, and a service that runs stops. A stop of a person, a stop of the daemon, and a crash keep their state.
func (s *Supervisor) Refresh(ctx context.Context, artifactID string) {
	a, err := s.serviceApp(ctx, artifactID)
	if err != nil {
		return // the artifact is gone, or the newest version has no service
	}
	p := s.procOf(a)
	if err := s.gate.CanStart(ctx, a); err != nil {
		p.mu.Lock()
		keeps := p.state == StateStopped || p.state == StateCrashed
		p.mu.Unlock()
		if keeps {
			return // a loop that still runs ends at its next start, where the rule stops it
		}
		if rule := gateRule(err); rule != nil {
			if l := s.stopLoop(p, rule.state, rule.reason, rule.msg); l != nil {
				s.halt(p, l)
			}
		}
		return
	}
	p.mu.Lock()
	st, reason := p.state, p.reason
	p.mu.Unlock()
	if st != StateNeedsApproval && (st != StateStopped || reason != ReasonDenied) {
		return
	}
	if a.Manifest.Service.Start == StartOnDemand {
		s.setState(p, StateSleeping, "", "", time.Time{})
		return
	}
	// The start does not end with the call of the decision: the allowed service must run.
	_, _ = s.reserve(context.WithoutCancel(ctx), p, ReasonUser) // a start rule sets the state when the start fails
}

// Forget stops the service of a deleted app, ends its tokens, and removes its record. The delete of the artifact calls it before the folder of the app goes.
func (s *Supervisor) Forget(ctx context.Context, artifactID string) {
	s.mu.Lock()
	p := s.procs[artifactID]
	delete(s.procs, artifactID)
	s.mu.Unlock()
	s.tokens.RevokeApp(artifactID)
	if p != nil {
		if l := s.stopLoop(p, StateStopped, "", ""); l != nil {
			s.halt(p, l)
		}
	}
	_ = os.Remove(home.AppProcessPath(artifactID)) // the folder goes next; a record that stays is swept at the next start
}

// Hold stops the service of each app of list, and no service of an app of
// the workspace starts until EndHold. A move calls it before it reads the
// data folders of the apps: a service writes there.
func (s *Supervisor) Hold(ctx context.Context, workspaceID string, list []App) {
	s.mu.Lock()
	s.held[workspaceID] = true
	s.mu.Unlock()
	for _, a := range list {
		s.Forget(ctx, a.ArtifactID)
	}
}

// HoldApp stops the service of one app, and it does not start until release.
func (s *Supervisor) HoldApp(ctx context.Context, artifactID string) (func(), error) {
	a, err := s.apps.Get(ctx, artifactID)
	if err != nil {
		return nil, err
	}
	s.Hold(ctx, artifactID, []App{a})
	return func() {
		end := context.WithoutCancel(ctx)
		if fresh, err := s.apps.Get(end, artifactID); err == nil {
			a = fresh
		}
		s.EndHold(end, artifactID, []App{a})
	}, nil
}

// EndHold ends a hold. list holds the apps of the workspace as they are now.
// Each service gets its record again, and each service with start always
// that is not stopped starts.
func (s *Supervisor) EndHold(ctx context.Context, workspaceID string, list []App) {
	s.mu.Lock()
	delete(s.held, workspaceID)
	for _, a := range list {
		delete(s.procs, a.ArtifactID) // a record of the hold says stopped: the next read sets the state again
	}
	s.mu.Unlock()
	for _, a := range list {
		if svc := a.Manifest.Service; svc != nil && svc.Start == StartAlways {
			_, _ = s.reserve(ctx, s.procOf(a), "") // a start rule sets the state of an app that must not start
		}
	}
}

// Acquire is the seam with the listener of the app address. A ready service counts the request in flight. A starting service makes the call wait until it is ready. A service that sleeps starts, and the call waits for its health. A service that waits for a restart makes the call wait for that restart once, when the restart comes before the end of ctx. release ends the request; it is safe to call it more than once. When no request is in flight, the idle clock of a service with start on_demand starts. Errors: ErrNoService, artifacts.ErrNotFound, ErrAppStopped, ErrNeedsApproval, ErrAppCrashed, and the end of ctx.
func (s *Supervisor) Acquire(ctx context.Context, artifactID string) (addr string, release func(), err error) {
	a, err := s.serviceApp(ctx, artifactID)
	if err != nil {
		return "", nil, err
	}
	p := s.procOf(a)
	release = sync.OnceFunc(func() { s.release(p) })
	deadline, _ := ctx.Deadline() // zero when the context has none
	t := acquireTry{deadline: deadline}
	for {
		port, wait, err := s.acquirePlan(p, &t)
		if err != nil {
			return "", nil, err
		}
		if port > 0 {
			return net.JoinHostPort(appHost, strconv.Itoa(port)), release, nil
		}
		if wait == nil { // nothing runs and nothing waits: this call starts the service
			if _, err := s.reserve(ctx, p, ""); err != nil {
				return "", nil, err
			}
			t.started = true
			continue
		}
		if err := awaitDone(ctx, wait); err != nil {
			return "", nil, err
		}
	}
}

// Status is the state of the service of an app. An app with no service is ready.
func (s *Supervisor) Status(artifactID string) Status {
	if s.apps == nil {
		return Status{State: StateReady}
	}
	a, err := s.apps.Get(context.Background(), artifactID)
	if err != nil {
		return Status{State: StateCrashed, Message: "read the app row: " + err.Error()}
	}
	if a.Manifest.Service == nil {
		return Status{State: StateReady}
	}
	p := s.procOf(a)
	p.mu.Lock()
	defer p.mu.Unlock()
	st := Status{State: p.state, Reason: p.reason, Message: p.message, Version: p.version, Restarts: p.restarts, InFlight: p.inFlight}
	if st.Version == 0 {
		st.Version = p.app.InstalledVersion
	}
	if p.state == StateReady {
		st.Port, st.PID = p.port, p.pid
		st.StartedAt = at(p.startedAt)
	}
	st.NextStartAt = at(p.nextStartAt)
	return st
}

// Env is the environment of the service of the app: the base env of a connector process, the PATH of the daemon, the variables of the runtime, the values of the app, and its secrets. With o.Tool, it is what Trebi adds only: no base env, no PATH, and no port. The second result holds the values of the secrets that it used. With o.Check, no secret has a value, and Trebi gives no address and no token. Errors: *MissingSecretsError, *secrets.LockedError.
func (s *Supervisor) Env(ctx context.Context, a App, o EnvOpts) ([]string, map[string]secrets.Secret, error) {
	data, tmp := o.folders(a.ArtifactID)
	if err := os.MkdirAll(tmp, 0o700); err != nil {
		return nil, nil, err
	}
	used := map[string]secrets.Secret{}
	if !o.Check && len(a.Manifest.Secrets) > 0 {
		var err error
		if used, err = s.expandSecrets(ctx, a, o.Use); err != nil {
			return nil, nil, err
		}
	}
	if s.apps != nil && len(used) > 0 {
		s.apps.hide(a.ArtifactID, used)
	}
	vals := s.appValues(ctx, a, o, data, tmp)
	var env []string
	if !o.Tool {
		env = append(protocol.BaseEnv(os.Environ()), "PATH="+os.Getenv("PATH"))
	}
	env = s.bun.Env(env)
	for _, k := range slices.Sorted(maps.Keys(vals)) {
		env = append(env, k+"="+vals[k])
	}
	for _, k := range slices.Sorted(maps.Keys(used)) {
		env = append(env, k+"="+string(used[k]))
	}
	return env, used, nil
}

// Probe is the health step of a check: it starts the service of a in dir with a temporary data folder, waits for its health answer, checks its open ports, calls while (when not nil) with the address and the database of the service, stops the group, and returns the start of its output. A probe needs no approval, no store, no secret, and no token. a needs its name and its manifest only. Errors: ErrNoService, ErrAppCrashed (the error text holds the output), the error of while, and the end of ctx.
func (s *Supervisor) Probe(ctx context.Context, dir string, a App, seed string, while func(ctx context.Context, addr, db string) error) ([]byte, error) { //nolint:gocyclo // the steps of one probe in their order
	if a.Manifest.Service == nil {
		return nil, ErrNoService
	}
	data, err := os.MkdirTemp("", "trebi-app-check-")
	if err != nil {
		return nil, err
	}
	defer os.RemoveAll(data) // the data of a probe lives for the probe
	port, err := freePort()
	if err != nil {
		return nil, err
	}
	o := EnvOpts{Port: port, Check: true, DataDir: data}
	env, _, err := s.Env(ctx, a, o)
	if err != nil {
		return nil, err
	}
	db, err := a.Manifest.probeDB(ctx, data, seed)
	if err != nil {
		return nil, err
	}
	runCtx, cancel := context.WithCancel(ctx)
	defer cancel() // SIGTERM, then SIGKILL after ExitWait
	r, err := s.startRunner(runCtx, a, dir, env, port, "", probeOutput)
	if err != nil {
		return nil, fmt.Errorf("%w: the start of the service: %v", ErrAppCrashed, err)
	}
	wait, endWait := context.WithTimeout(runCtx, s.opts.StartWait)
	healthErr := s.awaitHealthy(wait, r)
	endWait()
	var fault string
	var whileErr error
	if healthErr == nil {
		if fault, err = r.listenFault(ctx); err != nil {
			fault = "check the open ports of the service: " + err.Error()
		}
		if fault == "" && while != nil {
			whileErr = while(ctx, net.JoinHostPort(appHost, strconv.Itoa(port)), db)
		}
	}
	cancel()
	exitErr := r.wait()
	if healthErr == nil && fault == "" {
		return r.out.bytes(), whileErr
	}
	if ctx.Err() != nil {
		return r.out.bytes(), ctx.Err()
	}
	// The output says why the probe failed: the person of a check reads it.
	why := cmp.Or(fault, noHealthText+s.opts.StartWait.String())
	if errors.Is(healthErr, errServiceEnded) {
		why = exitText(exitErr)
	}
	r.out.append("system", why)
	out := r.out.bytes()
	return out, fmt.Errorf("%w: %s\n%s", ErrAppCrashed, why, out)
}

// probeDB makes the database of a probe in the data folder data: a copy of seed, or else the tables of the records of m.
func (m Manifest) probeDB(ctx context.Context, data, seed string) (string, error) {
	db := filepath.Join(data, m.Data.Database)
	switch {
	case seed != "":
		if err := os.MkdirAll(filepath.Dir(db), 0o700); err != nil {
			return "", err
		}
		return db, records.Copy(ctx, seed, db)
	case m.HasRecords():
		// The service finds its tables in the check as it does after a save.
		return db, records.Prepare(ctx, db, m.Records)
	}
	return db, nil
}

// note records a note of the service of a as a row of the activity: a line of its stdout that is a JSON object with a string field activity. An app writes at most 60 notes an hour; an extra note stays in the log of the service. The actor is the app.
func (s *Supervisor) note(ctx context.Context, a App, line string) {
	text := NoteLine(line)
	if text == "" || !s.notes.allow(a.ArtifactID, time.Now()) {
		return
	}
	if err := s.apps.RecordActivity(ctx, a.ArtifactID, Activity{Kind: ActivityNote, Actor: a.Name, Text: text}, nil); err != nil && ctx.Err() == nil {
		s.log.WarnContext(ctx, "app activity", "artifact_id", a.ArtifactID, "err", err)
	}
}

// withDefaults fills the limits that are not set.
func (o SupervisorOptions) withDefaults() SupervisorOptions {
	if o.StartWait <= 0 {
		o.StartWait = 30 * time.Second
	}
	if o.HealthEvery <= 0 {
		o.HealthEvery = 250 * time.Millisecond
	}
	if o.HealthyAfter <= 0 {
		o.HealthyAfter = 5 * time.Minute
	}
	if o.StopWait <= 0 {
		o.StopWait = 10 * time.Second
	}
	if o.ExitWait <= 0 {
		o.ExitWait = 5 * time.Second
	}
	if o.Backoff.Base <= 0 {
		o.Backoff = procgroup.Backoff{Base: time.Second, Cap: time.Minute}
	}
	if o.listeners == nil {
		o.listeners = func(ctx context.Context, pid int) ([]procgroup.Listener, error) {
			tree, err := procgroup.Snapshot(ctx)
			if err != nil {
				return nil, err
			}
			return tree.Listeners(ctx, pid)
		}
	}
	return o
}

// CanStart refuses each start: a person approves a service before its first start.
func (closedGate) CanStart(context.Context, App) error { return ErrNeedsApproval }

// CanStart allows each start.
func (openGate) CanStart(context.Context, App) error { return nil }

// Error names the secrets that have no value.
func (e *MissingSecretsError) Error() string {
	return "secret not set: " + strings.Join(e.Names, ", ")
}

// ending reports if a stop asked l to end, or if its context ended. The mu of the proc must be held.
func (l *loop) ending() bool { return l.stopping || l.ctx.Err() != nil }

// stopIdle stops the idle clock of the service. The mu of the proc must be held.
func (p *proc) stopIdle() {
	if p.idle != nil {
		p.idle.Stop()
		p.idle = nil
	}
}

// policyNever reports if the app has the restart policy never. The mu of the proc must be held.
func (p *proc) policyNever() bool {
	svc := p.app.Manifest.Service
	return svc != nil && svc.Restart == RestartNever
}

// notify wakes each caller that waits for a change of the state. The mu of the proc must be held.
func (p *proc) notify() {
	close(p.changed)
	p.changed = make(chan struct{})
}

// addRestart counts one restart.
func (p *proc) addRestart() {
	p.mu.Lock()
	p.restarts++
	p.mu.Unlock()
}

// hold counts one request in flight on a ready service. ok is false when the service is not ready.
func (p *proc) hold() (port int, ok bool) {
	p.mu.Lock()
	defer p.mu.Unlock()
	if p.state != StateReady {
		return 0, false
	}
	p.inFlight++
	p.stopIdle()
	return p.port, true
}

// name is the name of the app.
func (p *proc) name() string {
	p.mu.Lock()
	defer p.mu.Unlock()
	return p.app.Name
}

// lines copies the lines of one stream of the service to its output. The goroutine ends at EOF, or when Wait closes the pipe. ctx is the lifetime of the run: it bounds the note of a line.
func (o *output) lines(ctx context.Context, r io.Reader, stream string) {
	o.wg.Add(1)
	go func() {
		defer o.wg.Done()
		br := bufio.NewReaderSize(r, streamlog.LineCap)
		var line []byte
		for {
			chunk, err := br.ReadSlice('\n')
			if len(line) <= streamlog.LineCap {
				line = append(line, chunk...) // Append cuts a long line; the rest of it is dropped
			}
			if errors.Is(err, bufio.ErrBufferFull) {
				continue
			}
			if len(line) > 0 {
				text := o.hide.String(strings.TrimRight(string(line), "\r\n"))
				o.append(stream, text)
				if o.offer != nil {
					o.offer(ParseServiceLine(stream, text))
				}
				if o.note != nil && stream == "stdout" {
					o.note(ctx, text)
				}
			}
			line = line[:0]
			if err != nil {
				return // EOF, or the pipe closed
			}
		}
	}()
}

// append writes one line to the log and to the buffer.
func (o *output) append(stream, line string) {
	o.mu.Lock()
	defer o.mu.Unlock()
	if o.log != (streamlog.File{}) {
		_ = o.log.Append(time.Now(), stream, line) // best effort
	}
	if stream == "stderr" {
		o.tail = append(o.tail, line)
		o.tail = o.tail[max(0, len(o.tail)-stderrTail):]
	}
	if o.keep > 0 && o.buf.Len() < o.keep {
		o.buf.WriteString(line[:min(len(line), o.keep-o.buf.Len())] + "\n")
	}
}

// bytes is the start of the output that the buffer kept.
func (o *output) bytes() []byte {
	o.mu.Lock()
	defer o.mu.Unlock()
	return bytes.Clone(o.buf.Bytes())
}

// stack is the last lines of stderr. A long text keeps its end.
func (o *output) stack() string {
	o.mu.Lock()
	defer o.mu.Unlock()
	s := strings.Join(o.tail, "\n")
	return strings.ToValidUTF8(s[max(0, len(s)-stackCap):], "")
}

// healthURL is the address of the health path of the service: the base of the app and the health path of the manifest.
func (r *runner) healthURL() string {
	return "http://" + net.JoinHostPort(appHost, strconv.Itoa(r.port)) + appBase(r.app.Name) + strings.TrimPrefix(r.app.Manifest.Service.Health, "/")
}

// listenFault names each TCP listener of the service that is not on 127.0.0.1 and its port, or "". It is one look after the health answer: it finds mistakes and does not isolate an app.
func (r *runner) listenFault(ctx context.Context) (string, error) {
	ctx, cancel := context.WithTimeout(ctx, r.s.opts.StartWait)
	defer cancel()
	list, err := r.s.opts.listeners(ctx, pidOf(r.cmd))
	if err != nil {
		return "", err
	}
	var wrong []string
	for _, l := range list {
		if l.IP != appHost || l.Port != r.port {
			wrong = append(wrong, net.JoinHostPort(l.IP, strconv.Itoa(l.Port)))
		}
	}
	if len(wrong) == 0 {
		return "", nil
	}
	return "The service listens on " + strings.Join(wrong, ", ") + ". An app listens only on " + appHost + " and on the port in PORT", nil
}

// kill sends SIGKILL to the process group.
func (r *runner) kill() { _ = procgroup.Kill(r.cmd, syscall.SIGKILL) } //nolint:errcheck // the group can be gone already

// wait ends when the process ended and the readers of its output ended. It gives the error of Wait.
func (r *runner) wait() error {
	err := <-r.waited
	r.out.wg.Wait()
	return err
}

// supervise is the run loop of one service: start, health, the wait for the end, then the restart policy with its backoff.
func (s *Supervisor) supervise(ctx context.Context, p *proc, l *loop) {
	defer s.wg.Done()
	defer close(l.done)
	defer s.loopEnded(p, l)
	attempt := 0
	for {
		res := s.runOnce(ctx, p, l)
		if ctx.Err() != nil {
			return // a stop: the stop set the state
		}
		if res.how == endStopped || res.how == endRefused {
			return
		}
		if !procgroup.Restart(res.policy).Wanted(res.how == endFailed) {
			s.settle(p, l, res)
			return
		}
		if !res.healthyAt.IsZero() && time.Since(res.healthyAt) >= s.opts.HealthyAfter {
			attempt = 0
		}
		attempt++
		delay := s.opts.Backoff.Delay(attempt)
		s.loopState(p, l, StateCrashed, res.reason, res.message, time.Now().Add(delay))
		select {
		case <-time.After(delay):
		case <-ctx.Done():
			return
		}
		p.addRestart()
		s.log.InfoContext(ctx, "app.restarted", "artifact_id", p.id, "name", p.name(), "attempt", attempt)
		s.apps.writeTrebi(ctx, p.id, LogLine{Level: LogInfo, Event: "service.restart", Msg: "The service starts again.",
			Fields: map[string]any{"attempt": attempt}})
	}
}

// runOnce starts the service once, waits for its health, and waits for its end.
func (s *Supervisor) runOnce(ctx context.Context, p *proc, l *loop) exit {
	runCtx, cancel := context.WithCancel(ctx)
	defer cancel()
	r, res, ok := s.startOnce(runCtx, p, l)
	if !ok {
		return res
	}
	defer s.tokens.Revoke(r.token)
	defer s.runEnded(p, l)
	wait, endWait := context.WithTimeout(runCtx, s.opts.StartWait)
	healthErr := s.awaitHealthy(wait, r)
	endWait()
	switch {
	case healthErr == nil:
		fault, err := r.listenFault(runCtx)
		if err != nil && runCtx.Err() == nil {
			s.log.Warn("app open ports", "artifact_id", p.id, "name", r.app.Name, "err", err)
		}
		if fault != "" {
			r.kill()
			_ = r.wait()
			s.apps.writeTrebi(ctx, p.id, LogLine{Level: LogError, Event: "service.refused", Msg: "Trebi stopped the service.", Err: fault})
			s.loopState(p, l, StateStopped, ReasonOpenPort, fault, time.Time{})
			return exit{how: endRefused}
		}
		s.apps.writeTrebi(ctx, p.id, LogLine{Level: LogInfo, Event: "service.start", Msg: "The service started.",
			Fields: map[string]any{"version": r.version, "pid": pidOf(r.cmd), "port": r.port}})
		s.ready(p, l, r)
		res.healthyAt = time.Now()
		res.set(r.wait())
	case ctx.Err() != nil:
		_ = r.wait() // a stop ended the start: the stop set the state
		return exit{how: endStopped}
	case errors.Is(healthErr, errServiceEnded):
		res.set(r.wait())
	default:
		r.out.append("system", noHealthText+s.opts.StartWait.String()+"; the group is killed")
		r.kill()
		_ = r.wait()
		res.how, res.reason, res.message = endFailed, ReasonHealthTimeout, noHealthText+s.opts.StartWait.String()
	}
	if ctx.Err() != nil {
		if !res.healthyAt.IsZero() {
			s.writeStop(ctx, p)
		}
		return exit{how: endStopped} // a stop ended a ready service
	}
	s.log.Info("app.exit", "artifact_id", p.id, "name", r.app.Name, "version", r.version, "pid", pidOf(r.cmd), "error", res.message)
	line := LogLine{Level: LogInfo, Event: "service.exit", Msg: "The service ended.", Err: res.message, Stack: r.out.stack()}
	if res.how == endFailed {
		line.Level, line.Event, line.Msg = LogError, "service.crash", "The service failed."
	}
	s.apps.writeTrebi(ctx, p.id, line)
	return res
}

// writeStop writes that a stop ended the service, with the reason that the stop set.
func (s *Supervisor) writeStop(ctx context.Context, p *proc) {
	p.mu.Lock()
	reason := p.reason
	p.mu.Unlock()
	line := LogLine{Level: LogInfo, Event: "service.stop", Msg: "The service stopped."}
	if reason != "" {
		line.Fields = map[string]any{"reason": reason}
	}
	s.apps.writeTrebi(ctx, p.id, line)
}

// ready marks the service as ready: it answered its health check. A stop that came first keeps its state. The idle clock of a service with start on_demand starts when no request is in flight.
func (s *Supervisor) ready(p *proc, l *loop, r *runner) {
	p.mu.Lock()
	defer p.mu.Unlock()
	if l.ending() {
		return
	}
	p.version, p.pid, p.port, p.startedAt = r.version, pidOf(r.cmd), r.port, time.Now()
	s.setStateLocked(p, StateReady, "", "", time.Time{})
	s.armIdle(p)
	s.log.Info("app.started", "artifact_id", p.id, "name", r.app.Name, "workspace", r.app.Workspace, "version", r.version, "pid", pidOf(r.cmd), "port", r.port)
}

// runEnded clears what the run set on the proc and on the loop. No process runs, so no idle clock runs.
func (s *Supervisor) runEnded(p *proc, l *loop) {
	p.mu.Lock()
	defer p.mu.Unlock()
	l.cmd = nil
	p.stopIdle()
	p.pid, p.port, p.startedAt = 0, 0, time.Time{}
}

// startOnce checks the start rules and starts the process of the service. When a rule stops the start, the rule sets the state and ok is false.
func (s *Supervisor) startOnce(ctx context.Context, p *proc, l *loop) (*runner, exit, bool) {
	refused := exit{how: endRefused}
	a, err := s.apps.Get(ctx, p.id)
	switch {
	case errors.Is(err, artifacts.ErrNotFound), err == nil && a.Manifest.Service == nil:
		return nil, refused, false // the artifact is gone, or Reload stops what is left
	case err != nil:
		s.loopState(p, l, StateCrashed, "", "read the app row: "+err.Error(), time.Time{})
		return nil, refused, false
	}
	p.mu.Lock()
	p.app, p.version = a, a.InstalledVersion
	p.mu.Unlock()
	if rule := s.startRule(ctx, a); rule != nil {
		s.loopState(p, l, rule.state, rule.reason, rule.msg, time.Time{})
		return nil, refused, false
	}
	port, err := freePort()
	if err != nil {
		s.loopState(p, l, StateCrashed, "", "find a free port: "+err.Error(), time.Time{})
		return nil, refused, false
	}
	token := s.tokens.Mint(a, a.InstalledVersion)
	use := secrets.Use{WorkspaceID: a.Workspace, Actor: actorPrefix + a.Name}
	o := EnvOpts{Port: port, Token: token, Use: use}
	env, _, err := s.Env(ctx, a, o)
	if err != nil {
		s.loopState(p, l, StateCrashed, reasonOfSecrets(err), err.Error(), time.Time{})
		return nil, refused, false
	}
	dir := home.AppVersionDir(a.ArtifactID, a.InstalledVersion)
	r, err := s.startRunner(ctx, a, dir, env, port, token, 0)
	if err != nil {
		s.loopState(p, l, StateCrashed, cmp.Or(reasonOfStart(err), ""), "start the service: "+err.Error(), time.Time{})
		return nil, refused, false
	}
	p.mu.Lock()
	l.cmd = r.cmd
	p.mu.Unlock()
	return r, exit{policy: a.Manifest.Service.Restart, onDemand: a.Manifest.Service.Start == StartOnDemand}, true
}

// folders gives the data folder and the temporary folder of a process.
func (o EnvOpts) folders(artifactID string) (data, tmp string) {
	if o.DataDir != "" {
		// A probe gets its data folder from the check. Its temporary folder sits in it, so the removal of the folder removes both.
		return o.DataDir, filepath.Join(o.DataDir, "tmp")
	}
	return home.AppDataDir(artifactID), home.AppTmpDir(artifactID)
}

// startRule is the first start rule that stops the start of a, or nil when each rule passes.
func (s *Supervisor) startRule(ctx context.Context, a App) *startRule {
	switch {
	case a.Stopped:
		return &startRule{StateStopped, ReasonUser, ""}
	case s.heldWorkspace(a):
		return &startRule{StateStopped, ReasonUser, ""} // a move holds the workspace
	case s.opts.Shadow:
		return &startRule{StateStopped, ReasonShadow, shadowHold}
	}
	if err := s.gate.CanStart(ctx, a); err != nil {
		return gateRule(err)
	}
	if msg := installProblem(a); msg != "" {
		return &startRule{StateCrashed, ReasonInstallFailed, msg}
	}
	if err := s.bun.Ready(ctx, false); err != nil { // a start downloads nothing
		return &startRule{StateCrashed, reasonOfStart(err), err.Error()}
	}
	return nil
}

// gateRule is the start rule of a gate that refuses a start. The service waits for approval, it is stopped when a person denied the app, or the gate gives another error: then it is stopped too, and the message says why.
func gateRule(err error) *startRule {
	switch {
	case errors.Is(err, ErrNeedsApproval):
		return &startRule{state: StateNeedsApproval}
	case errors.Is(err, ErrApprovalDenied):
		return &startRule{state: StateStopped, reason: ReasonDenied}
	}
	return &startRule{state: StateStopped, msg: err.Error()}
}

// startRunner starts the process of the service of a in dir, which listens on port. The output goes to the log of the app and, when keep is over zero, to the buffer.
func (s *Supervisor) startRunner(ctx context.Context, a App, dir string, env []string, port int, token string, keep int) (*runner, error) {
	r := &runner{s: s, app: a, version: a.InstalledVersion, port: port, token: token, waited: make(chan error, 1), out: &output{keep: keep}}
	if a.ArtifactID != "" {
		r.out.log = streamlog.New(home.AppLogPath(a.ArtifactID))
		if s.apps != nil {
			r.out.hide = s.apps.Redactor(ctx, a.ArtifactID)
			if in := s.apps.insights; in != nil {
				r.out.offer = func(x LogLine) { in.OfferError(a.ArtifactID, x) }
			}
		}
	}
	c, err := s.bun.Command(dir, env, s.bun.ServeArgs(dir, a)...)
	if err != nil {
		return nil, err
	}
	// The group gets SIGKILL at ExitWait. Wait gives up on the output pipes at twice that.
	c.WaitDelay = 2 * s.opts.ExitWait
	cmd, stdout, stderr, err := c.Start(ctx)
	if err != nil {
		return nil, err
	}
	r.cmd = cmd
	if a.ArtifactID != "" {
		if m, err := procgroup.MarkOf(ctx, cmd); err == nil {
			_ = procgroup.MarkFile(home.AppProcessPath(a.ArtifactID)).Save(m) //nolint:errcheck // without the record, only the boot sweep of this group is lost
		}
		r.out.note = func(ctx context.Context, line string) { s.note(ctx, a, line) }
	}
	r.out.lines(ctx, stdout, "stdout")
	r.out.lines(ctx, stderr, "stderr")
	go func() { r.waited <- cmd.Wait() }() // ends when the process ends
	return r, nil
}

// awaitHealthy polls the health path until the service answers, then gives nil. It gives an error that wraps errServiceEnded when the process ended first, and ctx.Err() when ctx ended first.
func (s *Supervisor) awaitHealthy(ctx context.Context, r *runner) error {
	url := r.healthURL()
	tick := time.NewTicker(s.opts.HealthEvery)
	defer tick.Stop()
	for {
		if s.healthy(ctx, url) {
			return nil
		}
		select {
		case err := <-r.waited:
			r.waited <- err // the caller reads the end of the process
			return fmt.Errorf("%w before its health check: %v", errServiceEnded, exitText(err))
		case <-ctx.Done():
			return ctx.Err()
		case <-tick.C:
		}
	}
}

// healthy reports if the service answers its health path with a success status.
func (s *Supervisor) healthy(ctx context.Context, url string) bool {
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, url, nil)
	if err != nil {
		return false
	}
	resp, err := s.client.Do(req)
	if err != nil {
		return false
	}
	_, _ = io.Copy(io.Discard, io.LimitReader(resp.Body, 4096)) // the body is not used; a small read keeps the connection reusable
	_ = resp.Body.Close()
	return resp.StatusCode >= http.StatusOK && resp.StatusCode < http.StatusMultipleChoices
}

// settle sets the state of p after a run that gets no restart. The policy is never, or a clean exit ended the run. A stop that came first keeps its state.
func (s *Supervisor) settle(p *proc, l *loop, res exit) {
	p.mu.Lock()
	defer p.mu.Unlock()
	if l.ending() {
		return
	}
	switch {
	case res.how == endFailed:
		s.setStateLocked(p, StateCrashed, res.reason, res.message, time.Time{})
	case res.onDemand:
		s.setStateLocked(p, StateSleeping, "", "", time.Time{})
	default:
		s.setStateLocked(p, StateStopped, ReasonExit, res.message, time.Time{})
	}
}

// sweep kills each service group that a daemon before this one left running, so that no second copy of a service starts next to it.
func (s *Supervisor) sweep(ctx context.Context) {
	entries, err := os.ReadDir(home.AppsDir())
	if err != nil {
		return
	}
	for _, e := range entries {
		if !e.IsDir() {
			continue
		}
		if m, ok := procgroup.MarkFile(home.AppProcessPath(e.Name())).Take(); ok && m.KillLeft(ctx) {
			s.log.WarnContext(ctx, "app.exit", "artifact_id", e.Name(), "reason", leftReason, "pgid", m.PGID)
		}
	}
}

// startApps gives each service its record and starts each service with start always that is not stopped.
func (s *Supervisor) startApps(ctx context.Context) {
	for cursor := ""; ; {
		list, next, err := s.apps.List(ctx, ListOpts{Limit: maxListLimit, Cursor: cursor})
		if err != nil {
			s.log.WarnContext(ctx, "apps list", "err", err)
			return
		}
		for _, a := range list {
			if svc := a.Manifest.Service; svc != nil && svc.Start == StartAlways {
				_, _ = s.reserve(ctx, s.procOf(a), "") // a start rule sets the state when the start fails
			}
		}
		if next == "" {
			return
		}
		cursor = next
	}
}

// reserve starts the run loop of p when nothing runs and no stop holds the service. The gate decides the start first. It reports if this call started the loop. Errors: ErrAppStopped, ErrNeedsApproval, and the error of the gate.
func (s *Supervisor) reserve(ctx context.Context, p *proc, reason Reason) (bool, error) {
	p.mu.Lock()
	a := p.app
	p.mu.Unlock()
	switch {
	case a.Stopped:
		s.setState(p, StateStopped, ReasonUser, "", time.Time{})
		return false, ErrAppStopped
	case s.heldWorkspace(a):
		s.setState(p, StateStopped, ReasonUser, "", time.Time{}) // a move holds the workspace
		return false, ErrAppStopped
	case s.opts.Shadow:
		s.setState(p, StateStopped, ReasonShadow, shadowHold, time.Time{})
		return false, ErrAppStopped
	}
	if s.stoppedOrIdle() {
		return false, ErrAppStopped // StopAll came, or StartAll did not come yet
	}
	if err := s.gate.CanStart(ctx, a); err != nil {
		if rule := gateRule(err); rule != nil {
			s.setState(p, rule.state, rule.reason, rule.msg, time.Time{})
		}
		return false, err
	}
	p.mu.Lock()
	defer p.mu.Unlock()
	for {
		l := p.loop
		if l == nil {
			break // the claim below runs under this lock
		}
		if l.ctx.Err() == nil {
			return false, nil // it runs, it starts, or it waits for a restart: the caller reads the state
		}
		p.mu.Unlock()
		err := awaitDone(ctx, l.done) // the loop of the last run stops
		p.mu.Lock()
		if err != nil {
			return false, err
		}
	}
	s.mu.Lock()
	runCtx, stopped := s.runCtx, s.stopped
	s.mu.Unlock()
	if stopped || runCtx == nil {
		return false, ErrAppStopped // no loop starts next to a StopAll that reads no loop
	}
	lctx, cancel := context.WithCancel(runCtx)
	l := &loop{ctx: lctx, cancel: cancel, done: make(chan struct{})}
	p.loop = l
	s.setStateLocked(p, StateStarting, reason, "", time.Time{})
	s.wg.Add(1)
	go s.supervise(lctx, p, l)
	return true, nil
}

// acquirePlan says what Acquire does next with the service of p. port over zero: the service is ready and counts the request. wait not nil: the state changes soon, so the call waits for it. That is so when the service starts, and when a crashed service comes back before the end of ctx. Both zero: nothing runs and nothing waits, so the call starts the service. t is the state of the call: whether it started the service, and whether it waited for a restart.
func (s *Supervisor) acquirePlan(p *proc, t *acquireTry) (port int, wait <-chan struct{}, err error) {
	p.mu.Lock()
	st, l, never, ch, restart := p.state, p.loop, p.policyNever(), p.changed, p.restartSoon(t)
	p.mu.Unlock()
	switch {
	case l != nil && l.ctx.Err() != nil:
		return 0, l.done, nil // the loop of the last run stops: the next state is the one to read
	case st == StateReady:
		if port, ok := p.hold(); ok {
			return port, nil, nil
		}
		return 0, ch, nil // the service left ready first: wait for its next state
	case st == StateStarting, restart:
		return 0, ch, nil // the service starts, or comes back from a crash before the end of ctx: its state changes soon
	case st == StateStopped:
		return 0, nil, ErrAppStopped
	case st == StateCrashed && (l != nil || never || t.started):
		return 0, nil, ErrAppCrashed // a restart waits for its backoff, the policy is never, or this call saw the start fail
	case st == StateSleeping && t.started:
		return 0, nil, ErrAppCrashed // the service ran and ended with no error since this call started it
	case st == StateNeedsApproval && t.started:
		return 0, nil, ErrNeedsApproval
	}
	return 0, nil, nil
}

// restartSoon reports if the next start of a crashed service comes before the end of the call t, so the call waits for it. That is so when a loop waits for its backoff, the policy is not never, and the call started nothing and waited for no restart. The wait then counts on t. The mu of the proc must be held.
func (p *proc) restartSoon(t *acquireTry) bool {
	if p.state != StateCrashed || p.loop == nil || p.policyNever() || t.started || t.restartWaited || p.nextStartAt.IsZero() ||
		(!t.deadline.IsZero() && !p.nextStartAt.Before(t.deadline)) {
		return false
	}
	t.restartWaited = true
	return true
}

// stoppedOrIdle reports if the supervisor starts nothing: after StopAll, or before StartAll.
func (s *Supervisor) stoppedOrIdle() bool {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.stopped || s.runCtx == nil
}

// heldWorkspace reports if a move holds the workspace of a, or a restore holds a: the service does not start.
func (s *Supervisor) heldWorkspace(a App) bool {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.held[a.Workspace] || s.held[a.ArtifactID]
}

// stopLoop moves the service to a state and gives the loop that must end. It gives nil when no loop runs.
func (s *Supervisor) stopLoop(p *proc, st State, reason Reason, msg string) *loop {
	p.mu.Lock()
	defer p.mu.Unlock()
	p.stopIdle()
	l := p.loop
	if l != nil {
		l.stopping = true // the loop sets no state again: this stop set it
	}
	s.setStateLocked(p, st, reason, msg, time.Time{})
	p.pid, p.port, p.startedAt = 0, 0, time.Time{}
	return l
}

// halt ends the loop l of p: SIGTERM to its group, then SIGKILL after ExitWait. It waits up to StopWait; a loop that is late gets SIGKILL.
func (s *Supervisor) halt(p *proc, l *loop) {
	l.cancel()
	select {
	case <-l.done:
		return
	case <-time.After(s.opts.StopWait):
	}
	p.mu.Lock()
	cmd := l.cmd
	p.mu.Unlock()
	_ = procgroup.Kill(cmd, syscall.SIGKILL) //nolint:errcheck // the group can be gone already
	<-l.done
}

// loopEnded clears what the loop l set on p. A newer loop that started in the meantime stays.
func (s *Supervisor) loopEnded(p *proc, l *loop) {
	p.mu.Lock()
	defer p.mu.Unlock()
	if p.loop == l {
		p.loop = nil
		p.notify()
	}
}

// release ends one request of Acquire. When no request is in flight, the idle clock of a service with start on_demand starts.
func (s *Supervisor) release(p *proc) {
	p.mu.Lock()
	defer p.mu.Unlock()
	if p.inFlight > 0 {
		p.inFlight--
	}
	s.armIdle(p)
}

// armIdle starts the idle clock of a service with start on_demand that is ready with no request in flight. A clock that is left stops first. The mu of the proc must be held.
func (s *Supervisor) armIdle(p *proc) {
	p.stopIdle()
	svc := p.app.Manifest.Service
	if p.inFlight != 0 || p.state != StateReady || svc == nil || svc.Start != StartOnDemand {
		return
	}
	p.idle = time.AfterFunc(cmp.Or(s.opts.IdleStop, time.Duration(svc.IdleStop)), func() { s.idleStop(p) })
}

// idleStop stops a service with start on_demand when no request came for its idle time.
func (s *Supervisor) idleStop(p *proc) {
	s.mu.Lock()
	stopped := s.stopped
	s.mu.Unlock()
	p.mu.Lock()
	l := p.loop
	if stopped || p.state != StateReady || p.inFlight != 0 || l == nil {
		p.mu.Unlock()
		return
	}
	p.stopIdle()
	s.setStateLocked(p, StateSleeping, ReasonIdle, "", time.Time{})
	p.pid, p.port, p.startedAt = 0, 0, time.Time{}
	l.stopping = true
	p.mu.Unlock()
	l.cancel()
	s.log.Info("app.stopped", "artifact_id", p.id, "name", p.name(), "reason", ReasonIdle)
}

// procOf returns the record of the service of a. A new record gets the state of the start rules that need no process.
func (s *Supervisor) procOf(a App) *proc {
	s.mu.Lock()
	p := s.procs[a.ArtifactID]
	if p == nil {
		p = &proc{id: a.ArtifactID, changed: make(chan struct{})}
		s.procs[a.ArtifactID] = p
	}
	s.mu.Unlock()
	p.mu.Lock()
	defer p.mu.Unlock()
	p.app = a
	if p.state == "" {
		s.initial(p)
	}
	return p
}

// initial sets the state of a new record from the start rules that need no process. The mu of the proc must be held.
func (s *Supervisor) initial(p *proc) {
	if rule := s.startRule(context.Background(), p.app); rule != nil {
		s.setStateLocked(p, rule.state, rule.reason, rule.msg, time.Time{})
		return
	}
	s.setStateLocked(p, StateSleeping, "", "", time.Time{}) // a service with start always starts next
}

// setState moves the service to a state. next is the time of the next start, while a restart waits for its backoff.
func (s *Supervisor) setState(p *proc, st State, reason Reason, msg string, next time.Time) {
	p.mu.Lock()
	defer p.mu.Unlock()
	s.setStateLocked(p, st, reason, msg, next)
}

// loopState moves the service of p to a state for its run loop l. A loop that ends sets no state: a stop set it, or the daemon ends.
func (s *Supervisor) loopState(p *proc, l *loop, st State, reason Reason, msg string, next time.Time) {
	p.mu.Lock()
	defer p.mu.Unlock()
	if !l.ending() {
		s.setStateLocked(p, st, reason, msg, next)
	}
}

// setStateLocked moves the service of p to a state and reports the change once. The mu of the proc must be held.
func (s *Supervisor) setStateLocked(p *proc, st State, reason Reason, msg string, next time.Time) {
	if p.state == st && p.reason == reason && p.message == msg && p.nextStartAt.Equal(next) {
		return
	}
	p.state, p.reason, p.message, p.nextStartAt = st, reason, msg, next
	p.notify()
	s.log.Info(stateTopic, "artifact_id", p.id, "name", p.app.Name, "workspace", p.app.Workspace,
		"state", st, "reason", reason, "version", p.version, "message", msg, "next_start_at", at(next))
	if s.st == nil {
		return
	}
	attrs := stateAttrs{ArtifactID: p.id, Name: p.app.Name, Workspace: p.app.Workspace, State: st, Reason: reason, Version: p.version}
	if !next.IsZero() {
		attrs.NextStartAt = at(next)
	}
	if _, err := s.st.Append(context.Background(), store.BusEvent{Topic: stateTopic, Attrs: attrs}); err != nil {
		s.log.Warn("bus append", "topic", stateTopic, "artifact_id", p.id, "err", err)
	}
}

// serviceApp returns the app when it has a service. Errors: artifacts.ErrNotFound, ErrNoService.
func (s *Supervisor) serviceApp(ctx context.Context, artifactID string) (App, error) {
	if s.apps == nil {
		return App{}, ErrNoService // a supervisor for probes only knows no app
	}
	a, err := s.apps.Get(ctx, artifactID)
	if err != nil {
		return App{}, err
	}
	if a.Manifest.Service == nil {
		return App{}, ErrNoService
	}
	return a, nil
}

// expandSecrets gives the values of the secrets of the app. Errors: *MissingSecretsError, *secrets.LockedError.
func (s *Supervisor) expandSecrets(ctx context.Context, a App, u secrets.Use) (map[string]secrets.Secret, error) {
	if s.secrets == nil {
		return nil, &MissingSecretsError{Names: slices.Clone(a.Manifest.Secrets)}
	}
	refs := make(map[string]string, len(a.Manifest.Secrets))
	for _, name := range a.Manifest.Secrets {
		refs[name] = secrets.RefPrefix + name
	}
	exp, err := s.secrets.Expand(ctx, refs, u)
	if err != nil {
		return nil, err
	}
	if len(exp.Missing) > 0 {
		return nil, &MissingSecretsError{Names: exp.Missing}
	}
	return exp.Used, nil
}

// appValues is what Trebi sets for the service of a, apart from the base env, the variables of Bun, and the secrets. data is its data folder and tmp its temporary folder. With o.Check, no secret has a value, and Trebi gives no address and no token.
func (s *Supervisor) appValues(ctx context.Context, a App, o EnvOpts, data, tmp string) map[string]string {
	s.mu.Lock()
	localURL, addrs := s.localURL, s.addrs
	s.mu.Unlock()
	vals := map[string]string{
		"TMPDIR":         tmp,
		"TREBI_APP_BASE": appBase(a.Name),
		"TREBI_APP_DATA": data,
		"TREBI_APP_DB":   filepath.Join(data, a.Manifest.Data.Database),
		"TREBI_APP_URL":  "", // empty when the app is not on the private network, or when nothing gives the address
	}
	if a.ArtifactID != "" {
		vals["TREBI_APP_ID"] = a.ArtifactID
	}
	if o.Port > 0 {
		vals["PORT"] = strconv.Itoa(o.Port)
	}
	if o.Check {
		vals[checkFlag] = "1"
		for _, name := range a.Manifest.Secrets {
			vals[name] = ""
		}
		return vals
	}
	if localURL != "" {
		vals["TREBI_URL"] = localURL
	}
	if o.Token != "" {
		vals["TREBI_APP_TOKEN"] = o.Token
	}
	if addrs != nil {
		vals["TREBI_APP_URL"] = addrs.NetworkAppURL(ctx, a)
	}
	return vals
}

// set reads the end of the run from the error of Wait.
func (e *exit) set(err error) {
	e.how, e.reason, e.message = endClean, ReasonExit, exitText(err)
	if err != nil {
		e.how = endFailed
	}
}

// appBase is the path of an app on the app address, with a trailing slash.
func appBase(name string) string { return "/apps/" + name + "/" }

// at gives a pointer to t when t is set, and nil else.
func at(t time.Time) *time.Time {
	if t.IsZero() {
		return nil
	}
	return &t
}

// awaitDone waits for a signal, or for the end of ctx.
func awaitDone(ctx context.Context, ch <-chan struct{}) error {
	select {
	case <-ch:
		return nil
	case <-ctx.Done():
		return ctx.Err()
	}
}

// exitText says how a process ended.
func exitText(err error) string {
	var exit *exec.ExitError
	switch {
	case err == nil:
		return "the service ended with no error"
	case errors.Is(err, exec.ErrWaitDelay):
		return errLeftOpen.Error()
	case errors.As(err, &exit) && exit.ProcessState != nil && exit.ExitCode() >= 0:
		return "the service ended with status " + strconv.Itoa(exit.ExitCode())
	case errors.As(err, &exit) && exit.ProcessState != nil:
		return "the service ended: " + exit.String()
	default:
		return "the service ended: " + err.Error()
	}
}

// pidOf is the pid of a started command.
func pidOf(cmd *exec.Cmd) int {
	if cmd == nil || cmd.Process == nil {
		return 0
	}
	return cmd.Process.Pid
}

// installProblem says why the install of the saved version is not ready, or "" when it is ready.
func installProblem(a App) string {
	switch {
	case a.InstallError != "":
		return a.InstallError
	case a.InstalledVersion != a.Version || a.InstalledRev != a.Rev:
		return fmt.Sprintf("the install is of version %d rev %d, and the saved version is %d rev %d", a.InstalledVersion, a.InstalledRev, a.Version, a.Rev)
	case !isDir(home.AppVersionDir(a.ArtifactID, a.InstalledVersion)):
		return "the install folder of version " + strconv.Itoa(a.InstalledVersion) + " is missing"
	}
	return ""
}

// reasonOfSecrets is the reason of a failed read of the secrets of an app.
func reasonOfSecrets(err error) Reason {
	var missing *MissingSecretsError
	var locked *secrets.LockedError
	switch {
	case errors.As(err, &missing):
		return ReasonSecretMissing
	case errors.As(err, &locked):
		return ReasonSecretsLocked
	default:
		return ""
	}
}

// reasonOfStart is the reason of a failed start of the process: Bun is not on this machine.
func reasonOfStart(err error) Reason {
	if errors.Is(err, artifacts.ErrNoBun) {
		return ReasonNoBun
	}
	return ""
}

// freePort gives a port that nothing listens on. The service binds it after the listener closes, so another program can take it in that time.
func freePort() (int, error) {
	l, err := net.Listen("tcp", net.JoinHostPort(appHost, "0"))
	if err != nil {
		return 0, err
	}
	defer l.Close()
	return l.Addr().(*net.TCPAddr).Port, nil
}
