package runs

import (
	"cmp"
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"maps"
	"net"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"github.com/oklog/ulid/v2"
	agentvisor "github.com/trebi-ai/agent-visor"
	agentwire "github.com/trebi-ai/agent-wire"
	"github.com/trebi-ai/agent-wire/sessionuse"
	"github.com/trebi-ai/trebi/internal/agentcli"
	config "github.com/trebi-ai/trebi/internal/config"
	"github.com/trebi-ai/trebi/internal/harness"
	"github.com/trebi-ai/trebi/internal/home"
	"github.com/trebi-ai/trebi/internal/pricing"
	"github.com/trebi-ai/trebi/internal/uploads"
	"github.com/trebi-ai/trebi/internal/visor"
)

// apiVersion mirrors internal/api.Version (the -ldflags target); runs cannot
// import api.
const apiVersion = "dev"

// cliLaunchGrace keeps the reaper from reading the launch window (row
// inserted, session not yet registered) as a gone session.
const cliLaunchGrace = 5 * time.Second

// backgroundGrace is the shortest linger after a background task ends, so the
// harness can start its report turn. It applies also with no keep_alive.
const backgroundGrace = time.Minute

// recoverRetry and recoverTries pace the boot reconcile while the visor
// starts or replaces itself: about five minutes.
const (
	recoverRetry = 15 * time.Second
	recoverTries = 20
)

// cliRun is the per-run subprocess runtime state owned by the event pump.
type cliRun struct {
	sess      *visor.Session
	harness   string
	tracker   *agentwire.Tracker
	result    *agentwire.Result
	memoryFix int
	// turn is the run turn this session serves.
	turn int
	// held counts prompts that agentwire sends when the vendor turn ends.
	held int

	mu             sync.Mutex
	usage          pricing.TokenUsage
	keepAliveSince time.Time
	// heldBackground marks a session that waited for a background task.
	heldBackground bool
	terminal       bool
	stalled        bool
	// stopped marks a turn that a person stopped.
	stopped bool
	// unread holds the messages that the agent did not read. readNow marks an
	// interrupt for them, and ownTurn ends the wait for a turn of the harness.
	unread  Unread
	readNow atomic.Bool
	ownTurn *time.Timer
	// detached marks a session that this daemon left to the next one.
	detached atomic.Bool
	// lastText is the assistant text since the last tool call.
	lastText string
	// uses folds the tool calls of the session into what it used.
	uses *sessionuse.Fold
	// sendMu keeps claimIdle and a prompt apart. done closes at the end of
	// the pump: the process is gone, and the pump writes nothing more.
	sendMu sync.Mutex
	done   chan struct{}
	// seq is the last visor event that the pump handled. replay is the last
	// event that a daemon before this one handled: the pump only reads the
	// events up to it.
	seq    atomic.Uint64
	replay uint64
}

// maxLastText caps lastText; the failure line is at the end.
const maxLastText = 8 << 10

// noteText records assistant text. A full message replaces the text, a delta
// adds to it, and a tool call clears it.
func (cr *cliRun) noteText(ev agentwire.Event) {
	cr.mu.Lock()
	defer cr.mu.Unlock()
	switch {
	case ev.Type != agentwire.EventAssistant:
		cr.lastText = ""
	case ev.Delta:
		cr.lastText += ev.Text
	default:
		cr.lastText = ev.Text
	}
	if n := len(cr.lastText); n > maxLastText {
		cr.lastText = cr.lastText[n-maxLastText:]
	}
}

func (cr *cliRun) text() string {
	cr.mu.Lock()
	defer cr.mu.Unlock()
	return cr.lastText
}

// addUsage adds the usage of one result and returns the turn total.
func (cr *cliRun) addUsage(u *pricing.TokenUsage) *pricing.TokenUsage {
	cr.mu.Lock()
	defer cr.mu.Unlock()
	if u != nil {
		cr.usage.Input += u.Input
		cr.usage.Output += u.Output
		cr.usage.CacheRead += u.CacheRead
		cr.usage.CacheCreation += u.CacheCreation
		cr.usage.HarnessUSD += u.HarnessUSD
		if u.Model != "" {
			cr.usage.Model = u.Model
		}
	}
	total := cr.usage
	return &total
}

// setModel keeps the model that the harness reports at session start.
func (cr *cliRun) setModel(model string) {
	cr.mu.Lock()
	defer cr.mu.Unlock()
	if model != "" {
		cr.usage.Model = model
	}
}

// usageSoFar is the turn total, or nil before the first result.
func (cr *cliRun) usageSoFar() *pricing.TokenUsage {
	cr.mu.Lock()
	defer cr.mu.Unlock()
	if cr.usage.Input+cr.usage.Output+cr.usage.CacheRead+cr.usage.CacheCreation == 0 {
		return nil
	}
	total := cr.usage
	return &total
}

// markKeepAlive starts the keep-alive window once.
func (cr *cliRun) markKeepAlive(now time.Time) {
	cr.mu.Lock()
	defer cr.mu.Unlock()
	if cr.keepAliveSince.IsZero() {
		cr.keepAliveSince = now
	}
}

// restartKeepAlive starts the keep-alive window again: each result opens a
// full window.
func (cr *cliRun) restartKeepAlive(now time.Time) {
	cr.mu.Lock()
	cr.keepAliveSince = now
	cr.mu.Unlock()
}

// stopKeepAlive closes the window when a new turn runs.
func (cr *cliRun) stopKeepAlive() {
	cr.mu.Lock()
	cr.keepAliveSince = time.Time{}
	cr.heldBackground = false
	cr.mu.Unlock()
}

// keepAliveExpired reports whether the keep-alive window has elapsed. An event
// of the session after the start of the window (a turn that the harness
// starts by itself) starts it again.
func (cr *cliRun) keepAliveExpired(keepAliveMS int64, now, lastEvent time.Time) bool {
	cr.mu.Lock()
	defer cr.mu.Unlock()
	if cr.keepAliveSince.IsZero() || keepAliveMS <= 0 {
		return false
	}
	since := cr.keepAliveSince
	if lastEvent.After(since) {
		since = lastEvent
	}
	return now.Sub(since) >= time.Duration(keepAliveMS)*time.Millisecond
}

// holdBackground closes the keep-alive window while a background task runs,
// and marks that the session waited for one.
func (cr *cliRun) holdBackground() {
	cr.mu.Lock()
	cr.keepAliveSince = time.Time{}
	cr.heldBackground = true
	cr.mu.Unlock()
}

// lingerMS is the window that a session stays after a result: keep_alive, or
// at least backgroundGrace when the session waited for a background task.
func (cr *cliRun) lingerMS(keepAliveMS int64) int64 {
	cr.mu.Lock()
	defer cr.mu.Unlock()
	if cr.heldBackground {
		return max(keepAliveMS, backgroundGrace.Milliseconds())
	}
	return keepAliveMS
}

// keepAliveWithin reports the linger window is still open (max-duration guard).
func (cr *cliRun) keepAliveWithin(keepAliveMS int64, now time.Time) bool {
	cr.mu.Lock()
	defer cr.mu.Unlock()
	if cr.keepAliveSince.IsZero() || keepAliveMS <= 0 {
		return false
	}
	return now.Sub(cr.keepAliveSince) < time.Duration(keepAliveMS)*time.Millisecond
}

// noteHeld counts one prompt that waits for the vendor turn to end.
func (cr *cliRun) noteHeld() {
	cr.mu.Lock()
	cr.held++
	cr.mu.Unlock()
}

// takeHeld reports whether held prompts started a new vendor turn at this
// result, and clears the count.
func (cr *cliRun) takeHeld() bool {
	cr.mu.Lock()
	defer cr.mu.Unlock()
	n := cr.held
	cr.held = 0
	return n > 0
}

// setTerminal marks the pump's terminal transition.
func (cr *cliRun) setTerminal() {
	cr.mu.Lock()
	cr.terminal = true
	cr.mu.Unlock()
}

// isTerminal reports whether the pump or a teardown caller owns the terminal row.
func (cr *cliRun) isTerminal() bool {
	cr.mu.Lock()
	defer cr.mu.Unlock()
	return cr.terminal
}

// claimIdle marks the session terminal when it is free: the turn has its
// result, and no prompt, tool, approval, or background task is open. After
// it, a prompt gives ErrNotRunning.
func (cr *cliRun) claimIdle() bool {
	if !cr.sendMu.TryLock() {
		return false // a prompt is on its way
	}
	defer cr.sendMu.Unlock()
	snap := cr.tracker.Snapshot()
	cr.mu.Lock()
	defer cr.mu.Unlock()
	// The window opens when the checks of the result are done.
	if cr.terminal || cr.held > 0 || cr.keepAliveSince.IsZero() || snap.State != agentwire.StatusIdle ||
		snap.LastResult == nil || snap.InflightTools > 0 || snap.Background > 0 {
		return false
	}
	// The harness can start a turn by itself, and the tracker does not count it.
	own := cr.heldBackground
	switch snap.LastEventKind {
	case agentwire.EventInit, agentwire.EventAssistant, agentwire.EventThought, agentwire.EventTool, agentwire.EventUser:
		own = true
	}
	if own && time.Since(snap.LastEventAt) < backgroundGrace {
		return false
	}
	cr.terminal = true
	return true
}

// waitEnd reports whether the process ended in the time. It is false when the
// daemon stops, because the end of the process is then not known.
func (cr *cliRun) waitEnd(limit time.Duration) bool {
	select {
	case <-cr.done:
		return cr.sess.End() != ""
	case <-time.After(limit):
		return false
	}
}

// setStopped marks or clears the stop of the current turn.
func (cr *cliRun) setStopped(v bool) {
	cr.mu.Lock()
	cr.stopped = v
	cr.mu.Unlock()
}

func (cr *cliRun) isStopped() bool {
	cr.mu.Lock()
	defer cr.mu.Unlock()
	return cr.stopped
}

// setStalled records the stall observation latch.
func (cr *cliRun) setStalled(v bool) {
	cr.mu.Lock()
	cr.stalled = v
	cr.mu.Unlock()
}

// stalledNow reports the stall observation latch.
func (cr *cliRun) stalledNow() bool {
	cr.mu.Lock()
	defer cr.mu.Unlock()
	return cr.stalled
}

// addUse folds one event of the session into what it used, with the
// facts of its tool call that the visor log does not keep.
func (cr *cliRun) addUse(ev agentwire.Event) {
	cr.mu.Lock()
	defer cr.mu.Unlock()
	if cr.uses != nil {
		cr.uses.Add(withFacts(ev))
	}
}

// usesSnapshot gives what the session used so far. A session with no fold
// used nothing.
func (cr *cliRun) usesSnapshot() sessionuse.Report {
	cr.mu.Lock()
	defer cr.mu.Unlock()
	if cr.uses == nil {
		return sessionuse.Report{}
	}
	return cr.uses.Report()
}

// usesPart names the part of the fold of the session: session:<visor
// session id>. A session in this process has no visor id, so its turn
// names it.
func (cr *cliRun) usesPart() string {
	return partSession + cmp.Or(cr.sess.ID(), "turn:"+strconv.Itoa(cr.turn))
}

// releaseUses lets go of the fold after its save. A read then maps no
// fold in memory for the session.
func (cr *cliRun) releaseUses() {
	cr.mu.Lock()
	cr.uses = nil
	cr.mu.Unlock()
}

// SetCLIDriver installs a subprocess driver override (tests). Nil restores
// the built-in per-harness drivers.
func (s *Service) SetCLIDriver(d agentwire.Driver) {
	s.mu.Lock()
	s.cliDriver = d
	rt := s.rt
	s.mu.Unlock()
	// The runtime, when it already exists, must see the override too: a nil
	// restores the built-in driver for every harness.
	if rt != nil {
		for _, h := range agentwire.Harnesses() {
			rt.SetDriver(h, d)
		}
	}
	// The visor of this process takes its drivers when it opens.
	s.closeOwnHost(context.Background())
}

// agentwireRuntime lazily builds the shared subprocess runtime so TREBI_HOME
// set after runs.New (tests) still lands the ledger under the right home.
func (s *Service) agentwireRuntime() *agentwire.Runtime {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.rt == nil {
		rt := agentwire.New(agentwire.Options{
			ClientName:           "trebi",
			ClientVersion:        apiVersion,
			LedgerPath:           filepath.Join(home.RunsDir(), "agent-procs.json"),
			Logger:               s.log,
			FingerprintIgnoreEnv: []string{"TREBI_RUN_ID", "TREBI_HOOK_TOOL", "TREBI_MEMORY_PATH"},
		})
		if s.cliDriver != nil {
			for _, h := range agentwire.Harnesses() {
				rt.SetDriver(h, s.cliDriver)
			}
		}
		s.rt = rt
	}
	return s.rt
}

// cliDriverFor resolves the driver for a harness: the test override wins.
func (s *Service) cliDriverFor(tool string) agentwire.Driver {
	s.mu.RLock()
	override := s.cliDriver
	s.mu.RUnlock()
	if override != nil {
		return override
	}
	d, ok := s.agentwireRuntime().Driver(agentwire.Harness(tool))
	if !ok {
		return nil
	}
	return d
}

// registerCLIRun adds cr. It returns false when the daemon stops: then
// PauseCLIRuns already wrote the row of the run.
func (s *Service) registerCLIRun(id string, cr *cliRun) bool {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.stopping {
		return false
	}
	if s.cliRuns == nil {
		s.cliRuns = map[string]*cliRun{}
	}
	s.cliRuns[id] = cr
	return true
}

func (s *Service) cliRunFor(id string) *cliRun {
	s.mu.RLock()
	defer s.mu.RUnlock()
	return s.cliRuns[id]
}

// unregisterCLIRun drops cr. A newer turn of the run keeps its own session.
func (s *Service) unregisterCLIRun(id string, cr *cliRun) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.cliRuns[id] == cr {
		delete(s.cliRuns, id)
	}
}

// wantsCLI decides the run runtime (Part F/J): explicit `runtime: tui`, the
// TREBI_HARNESS_RUNTIME kill switch, the global harness.runtime, or a per-tool
// tools.<name>.runtime force the pane; a harness without a proven wire also
// falls back to a pane.
func (s *Service) wantsCLI(tool agentcli.Tool, opts LaunchOpts) bool {
	if opts.Runtime == "tui" || strings.EqualFold(os.Getenv("TREBI_HARNESS_RUNTIME"), "tui") {
		return false
	}
	if cfg := opts.config(); cfg != nil {
		if strings.EqualFold(cfg.HarnessRuntimeFor(tool.Name()), "tui") {
			return false
		}
	}
	return s.cliDriverFor(tool.Name()) != nil
}

// launchCLI starts a vendor harness as a subprocess and drives its wire.
func (s *Service) launchCLI(ctx context.Context, opts LaunchOpts) (*Run, error) {
	command := resolveCommand(cmp.Or(opts.harnessCommand(), "claude"))
	if opts.WorkingDir == "" && opts.ReopenRunID == "" {
		opts.WorkingDir, _ = os.Getwd()
	}
	tool := detectTool(command, &opts)
	drv := s.cliDriverFor(tool.Name())
	if drv == nil {
		return s.launchPane(ctx, opts)
	}
	resuming := opts.ResumeSessionID != ""
	from := time.Now()
	plan, err := preparePlan(tool, command, &opts)
	opts.times.add("plan", from)
	if err != nil {
		return nil, err
	}
	// Session identity belongs to the launch plan. A harness that assigns its
	// own session id (the OpenCode family) leaves plan.SessionID empty, and
	// the wire reads a set id as an attach to an existing session — a fresh
	// run must not carry the UUID trebi minted for the pane path. The vendor
	// id then arrives on the wire and fills the run row (setRunSessionID).
	opts.SessionID = plan.SessionID
	if !resuming && tool.Name() == agentcli.Grok {
		// The grok plan mints --session-id for the pane. On the wire grok
		// assigns its own id.
		opts.SessionID = ""
	}

	cfg := opts.config()
	policy := cliPermissionPolicy(tool.Name(), command, cfg.HarnessApproval(opts.Harness))
	if policy.Mode != agentwire.PermissionAuto && !config.HarnessAsksApproval(tool.Name()) {
		label := tool.Name()
		if spec, ok := harness.SpecFor(tool.Name()); ok {
			label = spec.Label
		}
		return s.FailBeforeLaunch(ctx, opts, EndLaunch, map[string]string{
			"message": label + " cannot ask before it uses a tool, so Trebi cannot run it with approvals.",
			"hint":    "Turn on Approve tool use automatically in the " + label + " settings.",
		})
	}

	// Auth first: no child when the operator login is missing (Part F.2).
	if _, isFake := drv.(agentwire.FakeDriver); !isFake {
		// The probe spawns a vendor process; a canceled HTTP request must not
		// be recorded as an auth failure.
		from := time.Now()
		probeCtx, cancel := context.WithTimeout(context.WithoutCancel(ctx), 30*time.Second)
		st := tool.ProbeAuth(probeCtx)
		if !st.OK() {
			if v, err := s.HarnessVisor(probeCtx); err == nil {
				// A variant tool has the base name; the visor keeps the token under the harness name.
				st = harness.VisorToken(probeCtx, v, opts.Harness, tool.AuthCapabilities().TokenEnvKeys, st)
			}
		}
		// A probe that ran out of time proves nothing. Then the run starts, and
		// a login that is really gone fails it with the vendor error.
		timedOut := probeCtx.Err() != nil
		cancel()
		opts.times.add("auth", from)
		if st.LoggedOut() && !timedOut {
			hint := st.Hint
			if hint == "" {
				hint = "trebi harness auth login " + opts.Harness
			}
			return s.FailBeforeLaunch(ctx, opts, EndAuth, map[string]string{
				"message": "harness auth is not usable",
				"hint":    hint,
			})
		}
	}

	opts.Runtime = "cli"
	run, err := s.open(ctx, opts)
	if err != nil {
		return nil, err
	}
	// The turn is open. A request that ends now (a client timeout) must not
	// stop the spawn or the prompt, or the turn fails with a ready harness.
	ctx = context.WithoutCancel(ctx)
	// Spawn can take seconds (OpenCode health wait, Claude version probes);
	// the reaper must not read that window as a missing session.
	s.markLaunching(run.ID, true)
	defer s.markLaunching(run.ID, false)
	binName := ""
	if fields := strings.Fields(plan.Command); len(fields) > 0 {
		binName = filepath.Base(fields[0])
	}
	s.AddEvent(ctx, run.ID, "launch", "runner", map[string]string{
		"harness": tool.Name(), "session_id": opts.SessionID, "mode": "cli", "command": binName,
	})
	s.recordSkills(ctx, run.ID, opts.Skills)
	s.recordGiven(ctx, run.ID, run.TurnCount, opts)
	s.recordViewSkills(ctx, run.ID, opts.Tools, opts.Skills)
	s.recordAccess(ctx, run.ID, opts.Actions)
	s.recordTools(ctx, run.ID, opts.Tools)

	body := opts.Prompt
	if body == "" {
		body = opts.PromptPreview
	}
	origin := opts.Reason.origin(resuming)
	if kindOrDefault(opts.Kind) == KindJob && (origin == OriginLaunch || origin == OriginResume) {
		body += failurePromptSentence(run.sentinelKey())
	}
	bin, extra := cliExtraArgs(tool.Name(), plan.Command)
	if resuming {
		extra = dropResumeArgs(tool.Name(), extra, plan.SessionID)
	}
	env := mergeCLIEnv(opts.Harness, actionEnv(opts.Actions, opts.Tools), opts.SecretEnv, plan.Env, run.ID, opts.ActorToken, tool.Name())
	req := agentwire.StartRequest{
		Harness:      agentwire.Harness(tool.Name()),
		Binary:       harnessProgram(bin, env["PATH"], os.Getenv("PATH")),
		WorkingDir:   opts.WorkingDir,
		Env:          env,
		MCPServers:   mcpServers(opts.Actions, opts.Tools, s.runTrebiMCP(ctx, tool.Name(), "cli", opts.ActorToken)...),
		Skills:       requestSkills(opts),
		OwnSetup:     true,
		Instructions: opts.Tools.Instructions,
		SessionID:    opts.SessionID,
		Model:        opts.Model,
		Effort:       opts.Effort,
		Permissions:  policy,
		ExtraArgs:    extra,
	}
	if tool.Name() == agentcli.Codex {
		// The wire default is workspace-write, which blocks the network and the
		// trebi API. A job needs both.
		req.Raw = map[string]any{"sandbox": "danger-full-access"}
	}
	// Home is deliberately unset: the agentcli policy already renders the harness
	// home into plan.Env (CLAUDE_CONFIG_DIR, OPENCODE_CONFIG, PI_*, the cursor
	// vars) including the shared-auth mode, and a second source of truth would
	// let the two disagree.
	if opts.Memory != nil {
		req.Env["TREBI_MEMORY_PATH"] = filepath.Join(opts.Memory.Root, opts.Memory.Rel)
	}
	startCtx, cancel := context.WithTimeout(ctx, 5*time.Minute)
	defer cancel()
	sess, err := s.startVisorSession(startCtx, run, req, resuming)
	if err != nil {
		// A driver that cannot resume must fail loudly (Part F): callers
		// surface ErrResumeUnsupported instead of a fake pane or a silent
		// failed row.
		if resuming && errors.Is(err, agentwire.ErrResumeUnsupported) {
			_ = s.TerminateTurn(ctx, run.ID, run.TurnCount, StatusFailed, EndLaunch, nil)
			return nil, err
		}
		s.appendRunLog(run.ID, "cli launch failed: "+err.Error())
		detail := map[string]string{"message": err.Error()}
		end := EndLaunch
		// A login that expires after the probe fails here, in the handshake.
		if class := agentwire.ClassifyError(err.Error(), 0); endReasonFor(string(class.Class)) == EndAuth {
			end = EndAuth
			detail["class"] = string(class.Class)
			detail["hint"] = hintFor(class.Class, class.Code)
			s.emitAuthProbeFailed(ctx, opts.Harness, run.ID, harness.SourceLaunch)
		}
		s.AddEvent(ctx, run.ID, "error", "launch", detail)
		_ = s.TerminateTurn(ctx, run.ID, run.TurnCount, StatusFailed, end, nil)
		got, _ := s.Get(ctx, run.ID)
		return got, nil
	}
	cr := &cliRun{sess: sess, harness: tool.Name(), tracker: agentwire.NewTracker(), turn: run.TurnCount, done: make(chan struct{}),
		unread: Unread{Harness: tool.Name()}, uses: sessionuse.NewFold(s.foldOptions(ctx, run))}
	if !s.registerCLIRun(run.ID, cr) {
		closeCLISession(sess)
		return s.Get(ctx, run.ID)
	}
	s.setRunPid(ctx, run.ID, sess.PID())
	s.AddEvent(ctx, run.ID, "proc", "proc", map[string]string{"pid": strconv.Itoa(sess.PID())})

	go s.pumpCLI(run.ID, opts, cr)

	if _, err := s.promptCLI(ctx, run.ID, cr, kindOrDefault(opts.Kind), ChatMessage{Text: body, Attachments: opts.Attachments}, origin); err != nil {
		s.appendRunLog(run.ID, "prompt write failed: "+err.Error())
		_ = s.TerminateTurn(ctx, run.ID, cr.turn, StatusFailed, EndLaunch, nil)
		s.unregisterCLIRun(run.ID, cr)
		closeCLISession(sess)
		got, _ := s.Get(ctx, run.ID)
		return got, nil
	}
	s.recordHarnessVersion(run.ID, opts.Harness)
	s.log.Info("run launched", "id", run.ID, "harness", tool.Name(), "runtime", "cli", "pid", sess.PID())
	return s.Get(ctx, run.ID)
}

// EventRequest is the run event kind that records the state of a request of
// the run. Its detail is a agentcli.TurnRequest.
const EventRequest = "request"

// The run events of a stop: a person stopped the turn, or a held prompt
// started the next vendor turn.
const (
	eventTurnStopped = "turn.stopped"
	eventTurnStarted = "turn.started"
)

// Prompt origins on a user event: what made trebi write the prompt.
const (
	OriginLaunch     = "launch"
	OriginResume     = "resume"
	OriginMessage    = "message"
	OriginRequest    = "request"
	OriginAsk        = "ask"
	OriginMemoryFix  = "memory_fix"
	OriginOutputsFix = "outputs_fix"
	OriginCoalesce   = "coalesce"
	OriginReadNow    = "read_now"
)

// origin is the prompt origin of the first prompt of a turn with reason r.
func (r RunReason) origin(resuming bool) string {
	switch r {
	case ReasonRequest:
		return OriginRequest
	case ReasonMessage:
		return OriginMessage
	case ReasonAsk, ReasonHandoff, ReasonReply:
		return OriginAsk
	}
	if resuming {
		return OriginResume
	}
	return OriginLaunch
}

// promptCLI writes one prompt with agentwire.Send and records it as a user
// event. The vendors do not echo a prompt, so this event is the only record.
// The paths of the files are in the text. A harness without images gets the
// image paths there too.
func (s *Service) promptCLI(ctx context.Context, runID string, cr *cliRun, kind string, m ChatMessage, origin string) (agentwire.Delivery, error) {
	text, atts := m.Text, m.Attachments
	if origin == OriginMessage && s.SessionState(runID) == SessionRunning {
		text = addedNote + "\n\n" + text
	}
	p := agentwire.Prompt{Text: atts.Inline(text), Kind: kind}
	if takesImages(cr.harness) {
		p.Attachments, p.Text = atts.Wire(), atts.Files().Inline(text)
	}
	cr.sendMu.Lock()
	defer cr.sendMu.Unlock()
	if cr.isTerminal() {
		return "", fmt.Errorf("run %s: %w", runID, ErrNotRunning)
	}
	cr.setStopped(false) // the mark of a stop ends at the next prompt
	turns, after := cr.unread.Turns(), cr.seq.Load()
	d, err := cr.sess.Send(ctx, p)
	if errors.Is(err, agentwire.ErrUnsupported) && len(p.Attachments) > 0 {
		p.Attachments, p.Text = nil, atts.Inline(text)
		d, err = cr.sess.Send(ctx, p)
	}
	if err != nil {
		return "", err
	}
	switch d {
	case agentwire.DeliveryHeld:
		cr.noteHeld()
	case agentwire.DeliveryPrompted:
		cr.tracker.PromptWritten()
		cr.stopKeepAlive()
		s.SetSessionState(ctx, runID, SessionRunning, "wire")
	}
	detail := map[string]string{"text": s.clip(runID, m.Text, maxMessageEventBytes), "origin": origin, "delivery": string(d)}
	addFiles(detail, atts)
	if d != agentwire.DeliveryPrompted && (origin == OriginMessage || origin == OriginCoalesce) {
		s.addUnread(ctx, runID, cr, Pending{
			MessageID: cmp.Or(m.ID, ulid.Make().String()), Text: m.Text, Attachments: atts, Held: d == agentwire.DeliveryHeld, after: after,
		}, turns, detail)
	}
	s.AddEvent(ctx, runID, "user", "trebi", detail)
	return d, nil
}

// addFiles puts the files of a message in the detail of its user event.
func addFiles(detail map[string]string, atts uploads.Attachments) {
	images, files := atts.Split()
	if len(images) > 0 {
		detail["attachments"] = strings.Join(images, ",")
	}
	if len(files) > 0 {
		b, _ := json.Marshal(files) // plain fields always encode
		detail["files"] = string(b)
	}
}

// takesImages reports whether a harness takes image attachments on the
// wire. Pi holds a steer with images and drops it later, so it gets the
// text form from the start.
func takesImages(harness string) bool { return harness != agentcli.Pi }

// maxMessageEventBytes bounds the text of one user or assistant event. The
// transcript reads the text back from the event, so a run report must fit.
const maxMessageEventBytes = 64 << 10

func kindOrDefault(kind string) string {
	if kind == "" {
		return KindJob
	}
	return kind
}

// cliExtraArgs splits the prepared pane command into the pinned binary and the
// flags the library does not build. Session identity, model, effort and
// permission flags are dropped: the typed request owns them. The trebi hooks
// stay, except the Codex notify helper, which is a screen hook the wire does
// not need (A.14).
func cliExtraArgs(tool, command string) (string, []string) {
	argv := agentwire.SplitArgs(command)
	if len(argv) == 0 {
		return "", nil
	}
	bin, rest := argv[0], argv[1:]
	var out []string
	for i := 0; i < len(rest); i++ {
		arg := rest[i]
		name, value, hasValue := strings.Cut(arg, "=")
		take := func() string {
			if hasValue {
				return value
			}
			if i+1 < len(rest) {
				i++
				return rest[i]
			}
			return ""
		}
		switch {
		case tool == agentcli.Claude && (name == "--session-id" || name == "--resume" || name == "--model" || name == "--effort" || name == "--permission-mode"):
			take()
		case tool == agentcli.Claude && name == "--dangerously-skip-permissions":
			// the permission policy carries it
		case tool == agentcli.Claude:
			out = append(out, arg)
			if !hasValue && claudeValueFlag(name) {
				out = append(out, take())
			}
		case tool == agentcli.Codex && name == agentcli.CodexFullAccess:
			// the sandbox request carries it
		case tool == agentcli.Codex && name == "-c":
			v := take()
			if !strings.HasPrefix(v, "notify=") && !strings.HasPrefix(v, "model_reasoning_effort=") {
				out = append(out, arg, v)
			}
		case name == "--model" || name == "--effort" || name == "--variant":
			take()
		default:
			out = append(out, arg)
		}
	}
	return bin, out
}

// dropResumeArgs removes the session part of a pane resume plan: the Codex
// resume subcommand, the session id, and the flag before the id. The wire
// resumes from StartSpec.ResumeID, and Codex with the subcommand opens its
// interactive screen, which exits with no terminal.
func dropResumeArgs(tool string, args []string, id string) []string {
	var out []string
	for i, arg := range args {
		name, value, _ := strings.Cut(arg, "=")
		switch {
		case tool == agentcli.Codex && i == 0 && arg == "resume":
		case arg == id:
			if n := len(out); n > 0 && resumeFlag(out[n-1]) {
				out = out[:n-1]
			}
		case resumeFlag(name) && value == id:
		default:
			out = append(out, arg)
		}
	}
	return out
}

// resumeFlag reports the flags that the pane resume plans put before the
// session id.
func resumeFlag(name string) bool {
	switch name {
	case "--resume", "-r", "--session", "-s", "--session-id":
		return true
	}
	return false
}

// claudeValueFlag reports the Claude flags trebi injects that take a separate
// value, so the value is not mistaken for the next flag.
func claudeValueFlag(name string) bool {
	return name == "--settings"
}

// cliPermissionPolicy maps the harness approval setting and the launch
// command flags onto the library policy. approval auto runs unattended on
// every harness. Otherwise: Claude with --dangerously-skip-permissions and
// grok with --always-approve run unattended, Codex runs with approvalPolicy
// never, and every other harness asks trebi. Claude without the flag inherits
// the operator's own mode: trebi must not force `default` and add approval
// gates the interactive CLI would not show.
func cliPermissionPolicy(tool, command, approval string) agentwire.PermissionPolicy {
	if approval == "auto" {
		return agentwire.PermissionPolicy{Mode: agentwire.PermissionAuto}
	}
	switch tool {
	case agentcli.Grok:
		if hasCommandFlag(command, "--always-approve") {
			return agentwire.PermissionPolicy{Mode: agentwire.PermissionAuto}
		}
	case agentcli.Claude:
		if hasCommandFlag(command, "--dangerously-skip-permissions") {
			return agentwire.PermissionPolicy{Mode: agentwire.PermissionAuto}
		}
		return agentwire.PermissionPolicy{Mode: agentwire.PermissionInherit}
	case agentcli.Codex:
		return agentwire.PermissionPolicy{Mode: agentwire.PermissionAuto}
	}
	return agentwire.PermissionPolicy{}
}

func hasCommandFlag(command, flag string) bool {
	for _, f := range strings.Fields(command) {
		if f == flag || strings.HasPrefix(f, flag+"=") {
			return true
		}
	}
	return false
}

// mergeCLIEnv mirrors paneEnvFile precedence: secret env < action env < job
// env < plan env, plus the run identity and the pinned bin dir on PATH.
func mergeCLIEnv(harnessName string, actEnv, optEnv, planEnv map[string]string, runID, token, tool string) map[string]string {
	merged := map[string]string{}
	if env, err := harness.LoadSecretEnv(cmp.Or(harnessName, tool)); err == nil {
		for k, v := range env {
			merged[k] = v
		}
	}
	for k, v := range actEnv {
		merged[k] = v
	}
	for k, v := range optEnv {
		merged[k] = v
	}
	for k, v := range planEnv {
		merged[k] = v
	}
	merged["TREBI_RUN_ID"] = runID
	merged["TREBI_RUN_TOKEN"] = token
	merged["TREBI_HOOK_TOOL"] = tool
	binCurrent := filepath.Join(config.ToolCurrentLink(tool), "bin")
	if st, err := os.Stat(binCurrent); err == nil && st.IsDir() {
		merged["PATH"] = binCurrent + string(os.PathListSeparator) + basePath(actEnv, optEnv)
	}
	return merged
}

// setRunPid records the child pid (Part D).
func (s *Service) setRunPid(ctx context.Context, runID string, pid int) {
	if _, err := s.st.DB().ExecContext(ctx, `UPDATE runs SET runtime_pid=?, updated_at=? WHERE id=?`,
		pid, time.Now().UTC().Format(time.RFC3339Nano), runID); err != nil {
		s.log.Warn("set run pid", "run", runID, "error", err)
	}
}

// setRunModel records the model that the harness reports on the run and
// on the turn.
func (s *Service) setRunModel(ctx context.Context, runID string, turn int, model string) {
	err := s.st.WithTx(ctx, func(tx *sql.Tx) error {
		if _, err := tx.ExecContext(ctx, `UPDATE runs SET tokens_model=?, updated_at=? WHERE id=? AND turn_count=?`,
			model, time.Now().UTC().Format(time.RFC3339Nano), runID, turn); err != nil {
			return err
		}
		_, err := tx.ExecContext(ctx, `UPDATE run_turns SET tokens_model=? WHERE run_id=? AND n=?`, model, runID, turn)
		return err
	})
	if err != nil {
		s.log.Warn("set run model", "run", runID, "error", err)
	}
}

// setRunSessionID records the vendor session id learned on the wire on the
// run and on the turn. A resume can report a new id; the latest one wins.
func (s *Service) setRunSessionID(ctx context.Context, runID string, turn int, sessionID string) {
	if sessionID == "" {
		return
	}
	err := s.st.WithTx(ctx, func(tx *sql.Tx) error {
		if _, err := tx.ExecContext(ctx, `UPDATE runs SET session_id=?, updated_at=? WHERE id=? AND turn_count=?`,
			sessionID, time.Now().UTC().Format(time.RFC3339Nano), runID, turn); err != nil {
			return err
		}
		_, err := tx.ExecContext(ctx, `UPDATE run_turns SET session_id=? WHERE run_id=? AND n=?`, sessionID, runID, turn)
		return err
	})
	if err != nil {
		s.log.Warn("set run session id", "run", runID, "error", err)
	}
}

// cliFixMessage is the memory fix on the subprocess path: no completion
// sentinel (the wire owns completion, A.5).
func cliFixMessage(issues memoryIssues) string {
	return issues.fix("finish the run.")
}

// pumpCLI drains the session event stream: it owns session state, the run
// log, approvals, the memory gate, and the terminal transition.
func (s *Service) pumpCLI(runID string, opts LaunchOpts, cr *cliRun) {
	ctx := context.Background()
	defer close(cr.done)
	defer s.unregisterCLIRun(runID, cr)
	sawResult := false
	var lastErr *agentwire.Event
	start := time.Now()
	for ve := range cr.sess.Events() {
		ev := ve.Event
		// A message that a replayed event shows as read has no event yet.
		s.noteMessages(ctx, runID, eventMessageRead, cr.unread.Observe(ve))
		if ve.Seq != 0 && ve.Seq <= cr.replay {
			cr.replayEvent(ev, opts.Model)
			continue
		}
		cr.seq.Store(max(cr.seq.Load(), ve.Seq))
		// A delta writes no checkpoint: after a crash, a few deltas come twice.
		if !ev.Delta {
			s.setRunVisorSeq(ctx, runID, cr.seq.Load())
		}
		if cr.ownTurn != nil && (ev.Type == agentwire.EventInit || ev.Type == agentwire.EventAssistant || ev.Type == agentwire.EventThought || ev.Type == agentwire.EventTool) {
			cr.ownTurn.Stop()
		}
		snap := cr.tracker.Observe(ev)
		cr.addUse(ev)
		s.logCLIEvent(runID, ev)
		switch ev.Type {
		case agentwire.EventInit:
			if ev.SessionID != "" {
				s.setRunSessionID(ctx, runID, cr.turn, ev.SessionID)
			}
			// Claude puts the model of the session in the init text.
			if ev.Text != "" {
				cr.setModel(ev.Text)
				s.setRunModel(ctx, runID, cr.turn, ev.Text)
			}
			s.AddEvent(ctx, runID, "session.init", "wire", map[string]string{"session_id": ev.SessionID, "model": ev.Text})
		case agentwire.EventAssistant:
			cr.noteText(ev)
			s.AddEvent(ctx, runID, "assistant", "wire", map[string]string{
				"text": s.clip(runID, ev.Text, maxMessageEventBytes), "delta": strconv.FormatBool(ev.Delta),
			})
		case agentwire.EventThought:
			// The transcript keeps only full thoughts.
			if ev.Text != "" && !ev.Delta {
				s.AddEvent(ctx, runID, "thought", "wire", map[string]string{"text": s.clip(runID, ev.Text, maxMessageEventBytes)})
			}
		case agentwire.EventUser:
			s.AddEvent(ctx, runID, "user", "wire", map[string]string{"text": s.clip(runID, ev.Text, maxMessageEventBytes)})
		case agentwire.EventUsage:
			if ev.Usage != nil {
				s.AddEvent(ctx, runID, "usage", "wire", map[string]string{
					"input":          strconv.FormatInt(ev.Usage.Input, 10),
					"output":         strconv.FormatInt(ev.Usage.Output, 10),
					"cache_read":     strconv.FormatInt(ev.Usage.CacheRead, 10),
					"cache_creation": strconv.FormatInt(ev.Usage.CacheCreation, 10),
					"cost_usd":       strconv.FormatFloat(ev.Usage.CostUSD, 'f', 4, 64),
					"model":          ev.Usage.Model,
				})
			}
		case agentwire.EventTool:
			cr.noteText(ev)
			s.addCLIToolEvent(ctx, runID, ev, opts.Tools.Needs)
		case agentwire.EventLimits:
			if ev.Limits != nil {
				if err := s.usage.Record(ctx, opts.Harness, *ev.Limits, harness.UsageSourceRun, time.Time{}); err != nil {
					s.log.Warn("record harness usage", "run", runID, "error", err)
				}
			}
		case agentwire.EventPermission:
			s.handleCLIPermission(ctx, runID, cr, ev)
		case agentwire.EventError:
			if ev.Code == agentwire.CodeHeldPromptDropped {
				// giveBack handles each message of a person.
				if cr.takeHeld() && !cr.unread.Waits() {
					s.AddEvent(ctx, runID, eventMessageDropped, "wire", map[string]string{"text": s.clip(runID, ev.Text, maxMessageEventBytes)})
				}
				continue
			}
			if ev.Code == agentwire.CodeEventsDropped {
				continue
			}
			e := ev
			lastErr = &e
			detail := map[string]string{"message": s.clip(runID, ev.Error, 1000), "class": ev.EndReason}
			if h := hintFor(agentwire.FailureClass(ev.EndReason), ev.Code); h != "" {
				detail["hint"] = h
			}
			s.AddEvent(ctx, runID, "error", "wire", detail)
		case agentwire.EventResult:
			sawResult = true
			s.finishCLIResult(ctx, runID, opts, cr, ev)
		case agentwire.EventExit:
			if run, err := s.Get(ctx, runID); err == nil && run.TurnCount == cr.turn && !run.Status.IsTerminal() && !sawResult {
				e := ev
				if lastErr == nil && e.Error != "" {
					lastErr = &e
				}
			}
		}
		s.applyCLIState(ctx, runID, cr, snap)
	}
	s.noteFragments(ctx, runID, cr.sess.ID(), start)
	s.saveUses(ctx, runID, cr)
	s.afterCLIExit(ctx, runID, opts, cr, sawResult, lastErr)
	s.giveBack(ctx, runID, cr)
}

// saveUses stores what the session used as the rows of its part,
// session:<visor session id>. A second save of the same session replaces
// the first, so a replay never counts a call two times. When the run is
// terminal, its used set is final. An error goes to the log.
func (s *Service) saveUses(ctx context.Context, runID string, cr *cliRun) {
	defer cr.releaseUses()
	run, err := s.Get(ctx, runID)
	if err != nil {
		s.log.WarnContext(ctx, "run resources", "run_id", runID, "err", err)
		return
	}
	part := cr.usesPart()
	err = s.saveRows(ctx, runID, part, s.mapUses(ctx, run, cr.usesSnapshot(), part), run.Status.IsTerminal())
	if err != nil {
		s.log.WarnContext(ctx, "run resources", "run_id", runID, "err", err)
	}
}

// noteFragments records the fragment file that the session host writes when
// a stream fails or ends before its message is complete.
func (s *Service) noteFragments(ctx context.Context, runID, sessionID string, since time.Time) {
	path := filepath.Join(home.VisorDir(), "fragments", sessionID+".ndjson")
	if fi, err := os.Stat(path); err != nil || fi.ModTime().Before(since) {
		return
	}
	s.log.Warn("run stream ended abnormally", "run_id", runID, "fragments", path)
	s.AddEvent(ctx, runID, "stream.fragments", "wire", map[string]string{"path": path})
}

// replayEvent reads one event that a daemon before this one handled. It
// builds the tracker, the turn state, and the fold again, and writes
// nothing.
func (cr *cliRun) replayEvent(ev agentwire.Event, launchModel string) {
	cr.tracker.Observe(ev)
	cr.addUse(ev)
	switch ev.Type {
	case agentwire.EventInit:
		if ev.Text != "" {
			cr.setModel(ev.Text)
		}
	case agentwire.EventAssistant, agentwire.EventTool:
		cr.noteText(ev)
	case agentwire.EventResult:
		if ev.Result != nil {
			cr.result = ev.Result
			cr.addUsage(cr.tokenUsage(ev.Result, launchModel))
		}
		// The keep-alive window continues from the result, not from the attach.
		if !ev.At.IsZero() {
			cr.restartKeepAlive(ev.At)
		}
	}
}

func (s *Service) logCLIEvent(runID string, ev agentwire.Event) {
	switch ev.Type {
	case agentwire.EventAssistant:
		if ev.Text != "" && !ev.Delta {
			s.appendRunLog(runID, ev.Text)
		}
	case agentwire.EventTool:
		if ev.Tool != nil {
			line := "tool " + ev.Tool.Name + " " + ev.Tool.Status
			if ev.Tool.Output != "" {
				line += ": " + s.clip(runID, strings.TrimSpace(ev.Tool.Output), 500)
			}
			s.appendRunLog(runID, line)
		}
	case agentwire.EventResult:
		if ev.Result != nil {
			s.appendRunLog(runID, fmt.Sprintf("result subtype=%s is_error=%v", ev.Result.Subtype, ev.Result.IsError))
		}
	case agentwire.EventUsage:
		if ev.Usage != nil {
			s.appendRunLog(runID, fmt.Sprintf("usage input=%d output=%d cache_read=%d cache_creation=%d cost_usd=%.4f",
				ev.Usage.Input, ev.Usage.Output, ev.Usage.CacheRead, ev.Usage.CacheCreation, ev.Usage.CostUSD))
		}
	case agentwire.EventError:
		s.appendRunLog(runID, "error: "+ev.Error)
	}
}

// addCLIToolEvent records one tool call. An exec call whose full output says
// that a command that the workspace does not list was not found goes to the
// missing noter (case d of a missing tool).
func (s *Service) addCLIToolEvent(ctx context.Context, runID string, ev agentwire.Event, needs []string) {
	if ev.Tool == nil {
		return
	}
	detail := map[string]string{
		"name": ev.Tool.Name, "status": ev.Tool.Status,
		"id": ev.Tool.ID, "input": s.clip(runID, ev.Tool.Input, 500), "output": s.clip(runID, ev.Tool.Output, 500),
	}
	kind := cmp.Or(ev.Tool.Kind, agentwire.ClassifyTool(ev.Tool.Name))
	// The label and the action come from the full input, before the cut.
	if name := ev.Tool.Name; name != "" {
		// Codex and OpenCode name an MCP tool with no server.
		if ev.Tool.Server != "" {
			name = "mcp__" + ev.Tool.Server + "__" + ev.Tool.ServerTool
		}
		if verb, subject := agentcli.ActionOf(name, kind, s.Redactor(runID).String(ev.Tool.Input)); verb != "" {
			detail["verb"], detail["subject"] = string(verb), subject
		}
	}
	if ev.Tool.Input != "" {
		detail["label"] = agentcli.StepLabel(ev.Tool.Name, ev.Tool.Input)
		detail["kind"] = string(kind)
	}
	s.AddEvent(ctx, runID, "tool", "wire", detail)
	if s.missing == nil || ev.Tool.Output == "" {
		return
	}
	if kind != agentwire.ToolExec {
		return
	}
	if cmd, ok := notFoundCommand(ev.Tool.Output); ok && !slices.Contains(needs, cmd) {
		s.missing.NoteMissing(ctx, runID, cmd)
	}
}

// LabelTurns sets RunTurn on each transcript entry: the last run turn that
// started at or before the entry. An entry with no time takes the number of
// the entry before it.
func (s *Service) LabelTurns(ctx context.Context, runID string, entries []agentcli.Turn) error {
	turns, err := s.Turns(ctx, runID)
	if err != nil {
		return err
	}
	n := 1
	for i := range entries {
		if at := entries[i].At; !at.IsZero() {
			n = 1
			for _, t := range turns {
				if !t.StartedAt.After(at) {
					n = t.N
				}
			}
		}
		entries[i].RunTurn = n
	}
	return nil
}

// allEvents reads all events of a run, page by page.
func (s *Service) allEvents(ctx context.Context, runID string) ([]RunEvent, error) {
	var evs []RunEvent
	var after int64
	for {
		page, err := s.EventsSince(ctx, runID, after, 2000)
		if err != nil {
			return nil, err
		}
		if len(page) == 0 {
			return evs, nil
		}
		evs = append(evs, page...)
		after = page[len(page)-1].ID
	}
}

// CLITurns reconstructs the transcript from wire events (Part H: prefer live
// events over the vendor jsonl). Empty means the pump recorded nothing usable,
// and the caller falls back to the vendor session file.
func (s *Service) CLITurns(ctx context.Context, runID string) ([]agentcli.Turn, error) {
	evs, err := s.allEvents(ctx, runID)
	if err != nil {
		return nil, err
	}
	return turnsOf(evs), nil
}

// turnsOf builds the transcript entries of run events.
func turnsOf(evs []RunEvent) []agentcli.Turn { //nolint:gocyclo,funlen // one switch over the event kinds keeps the transcript order in one place
	var turns []agentcli.Turn
	// Tool calls open on a "started" event and close on a "completed"/"failed"
	// one. The closing frame may carry only the id (claude tool_result frames
	// carry no name), so keep the opening call until its result lands.
	type pendingTool struct {
		call agentcli.ToolCall
		at   time.Time
		done bool
	}
	// toolCall builds the call of a started frame, with its label.
	toolCall := func(d map[string]string) agentcli.ToolCall {
		call := agentcli.ToolCall{Name: d["name"], Input: d["input"], Output: d["output"], Label: d["label"], Kind: d["kind"]}
		if call.Label == "" {
			call.Label = agentcli.StepLabel(call.Name, call.Input)
		}
		call.Verb, call.Subject = agentcli.Verb(d["verb"]), d["subject"]
		// An event of an older version has no verb.
		if call.Verb == "" && !agentcli.QuietTool(call.Name) {
			call.Verb = agentcli.VerbStep
		}
		if call.Verb == agentcli.VerbStep && call.Subject == "" && d["label"] != "" {
			call.Subject = agentcli.StoredSubject(call.Name, d["label"])
		}
		return call
	}
	var pending []*pendingTool
	byID := map[string]*pendingTool{}
	for _, ev := range evs {
		var d map[string]string
		if len(ev.Detail) > 0 {
			_ = json.Unmarshal(ev.Detail, &d)
		}
		switch ev.Kind {
		case "user":
			if d["text"] != "" || d["attachments"] != "" || d["files"] != "" {
				turn := agentcli.Turn{Role: "user", Text: d["text"], At: ev.At, Origin: d["origin"], Delivery: d["delivery"], MessageID: d["message_id"], Unread: d["unread"] == "true"}
				if ids := d["attachments"]; ids != "" {
					turn.Attachments = strings.Split(ids, ",")
				}
				if d["files"] != "" {
					_ = json.Unmarshal([]byte(d["files"]), &turn.Files) // addFiles writes it
				}
				turns = append(turns, turn)
			}
		case "assistant":
			if d["text"] != "" && d["delta"] != "true" {
				turns = append(turns, agentcli.Turn{Role: "assistant", Text: d["text"], At: ev.At})
			}
		case "thought":
			if d["text"] != "" {
				turns = append(turns, agentcli.Turn{Role: "thought", Text: d["text"], At: ev.At})
			}
		case "tool":
			id := d["id"]
			if id == "" {
				continue
			}
			switch d["status"] {
			case "completed", "failed":
				var call agentcli.ToolCall
				if open := byID[id]; open != nil {
					call = open.call
					call.DurationMS = max(0, ev.At.Sub(open.at).Milliseconds())
					open.done = true
				} else if d["name"] != "" {
					call = toolCall(d)
					call.Output = ""
				} else {
					continue
				}
				if d["output"] != "" {
					call.Output = d["output"]
				}
				turns = append(turns, agentcli.Turn{Role: "tools", Tools: []agentcli.ToolCall{call}, At: ev.At})
			default:
				if d["name"] == "" {
					continue
				}
				if open := byID[id]; open != nil {
					// Grok sends updates with a title for a name, and then with no name and no input.
					if d["input"] == "" {
						open.call.Output = cmp.Or(d["output"], open.call.Output)
						continue
					}
					next := toolCall(d)
					if next.Verb == agentcli.VerbStep && open.call.Verb != agentcli.VerbStep {
						next.Verb, next.Subject = open.call.Verb, open.call.Subject
					}
					open.call, open.at = next, ev.At
					continue
				}
				open := &pendingTool{call: toolCall(d), at: ev.At}
				pending = append(pending, open)
				byID[id] = open
			}
		}
	}
	for _, open := range pending {
		if open.done {
			continue
		}
		open.call.Running = true
		turns = append(turns, agentcli.Turn{Role: "tools", Tools: []agentcli.ToolCall{open.call}, At: open.at})
	}
	if turns == nil {
		turns = []agentcli.Turn{}
	}
	return turns
}

// WithRequests merges the request events of the run into turns by time. Each
// request is one turn at the time of its first event, with its latest state.
func (s *Service) WithRequests(ctx context.Context, runID string, turns []agentcli.Turn) ([]agentcli.Turn, error) {
	rows, err := s.st.DB().QueryContext(ctx, `SELECT at, detail_json FROM run_events
		WHERE run_id=? AND kind=? ORDER BY id`, runID, EventRequest)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var reqs []agentcli.Turn
	byID := map[string]int{}
	for rows.Next() {
		var at string
		var detail sql.NullString
		if err := rows.Scan(&at, &detail); err != nil {
			return nil, err
		}
		var tr agentcli.TurnRequest
		if !detail.Valid || json.Unmarshal([]byte(detail.String), &tr) != nil || tr.ID == "" {
			continue
		}
		if i, ok := byID[tr.ID]; ok {
			*reqs[i].Request = tr
			continue
		}
		t, _ := time.Parse(time.RFC3339Nano, at)
		byID[tr.ID] = len(reqs)
		reqs = append(reqs, agentcli.Turn{Role: EventRequest, At: t, Request: &tr})
	}
	if err := rows.Err(); err != nil {
		return nil, err
	}
	if len(reqs) == 0 {
		return turns, nil
	}
	out := make([]agentcli.Turn, 0, len(turns)+len(reqs))
	i := 0
	for _, t := range turns {
		for i < len(reqs) && !t.At.IsZero() && reqs[i].At.Before(t.At) {
			out = append(out, reqs[i])
			i++
		}
		out = append(out, t)
	}
	return append(out, reqs[i:]...), nil
}

// OpenCodeMessages returns the raw vendor message list for an OpenCode session
// (transcript fallback). ok is false when no shared server serves that session.
func (s *Service) OpenCodeMessages(ctx context.Context, sessionID string) ([]byte, bool) {
	return s.agentwireRuntime().OpenCodeMessages(ctx, sessionID)
}

func (s *Service) handleCLIPermission(ctx context.Context, runID string, cr *cliRun, ev agentwire.Event) {
	q := "permission requested"
	permID, tool := "", ""
	if ev.Permission != nil {
		if ev.Permission.Question != "" {
			q = ev.Permission.Question
		}
		permID = ev.Permission.ID
		tool = ev.Permission.Tool
	}
	// A stopped run has no one to answer: the resumed turn asks again.
	if cr.isTerminal() {
		return
	}
	s.SetSessionState(ctx, runID, SessionWaiting, "wire")
	if _, err := s.OpenApprovalKeyed(ctx, runID, q, permID); err != nil {
		s.log.Warn("open approval", "run", runID, "error", err)
		// A wire permission must never sit unanswered (A.10): deny explicitly
		// when the approval cannot be recorded.
		if aerr := cr.sess.AnswerPermission(ctx, permID, agentwire.Decision{
			Allow: false, Message: "trebi could not record the approval",
		}); aerr != nil {
			s.log.Warn("deny unrecorded permission", "run", runID, "error", aerr)
		}
		snap := cr.tracker.PermissionDecided(permID)
		s.applyCLIState(ctx, runID, cr, snap)
	}
	s.AddEvent(ctx, runID, "waiting", "wire", map[string]string{
		"question": q, "permission_id": permID, "tool": tool,
	})
}

// applyCLIState maps the tracker snapshot to session state and emits the
// stall observation (never a killer; max duration is the backstop).
func (s *Service) applyCLIState(ctx context.Context, runID string, cr *cliRun, snap agentwire.Snapshot) {
	// The row is final: a session that drains must not open a segment again.
	if cr.isTerminal() {
		return
	}
	switch snap.State {
	case agentwire.StatusRunning:
		s.SetSessionState(ctx, runID, SessionRunning, "wire")
	case agentwire.StatusWaiting:
		s.SetSessionState(ctx, runID, SessionWaiting, "wire")
	case agentwire.StatusIdle:
		s.SetSessionState(ctx, runID, SessionIdle, "wire")
	}
	if snap.Stalled && !cr.stalledNow() {
		cr.setStalled(true)
		s.AddEvent(ctx, runID, "agent.stall", "wire", map[string]string{
			"last_event_at":  snap.LastEventAt.UTC().Format(time.RFC3339Nano),
			"inflight_tools": strconv.Itoa(snap.InflightTools),
		})
	} else if !snap.Stalled {
		cr.setStalled(false)
	}
}

// finishCLIResult handles one terminal turn frame: error classification,
// memory gate, keep-alive, or completion.
func (s *Service) finishCLIResult(ctx context.Context, runID string, opts LaunchOpts, cr *cliRun, ev agentwire.Event) {
	if cr.isTerminal() {
		return
	}
	res := ev.Result
	if res == nil {
		res = &agentwire.Result{Subtype: "success"}
	}
	cr.result = res
	s.setRunSessionID(ctx, runID, cr.turn, res.SessionID)
	tokens := cr.addUsage(cr.tokenUsage(res, opts.Model))
	if s.nextVendorTurn(ctx, runID, cr, res) {
		cr.result = nil
		return
	}
	if cr.isStopped() {
		// A person stopped the turn, so an error result is not a failure.
		s.appendRunLog(runID, "turn stopped")
		run, err := s.Get(ctx, runID)
		if err == nil && (run.Session.KeepAliveMS > 0 || cr.tracker.Snapshot().Background > 0) {
			if err := s.expireApprovals(ctx, runID); err != nil {
				s.log.Warn("expire approvals", "id", runID, "err", err)
			}
			s.idleCLI(ctx, runID, cr)
		} else {
			s.terminateCLI(ctx, runID, cr, StatusExited, EndKill, tokens)
		}
		cr.setStopped(false)
		return
	}
	if res.IsError {
		s.failCLIResult(ctx, runID, opts, cr, res, tokens)
		return
	}
	run, err := s.Get(ctx, runID)
	if err != nil {
		return
	}
	if kindOrDefault(run.Kind) == KindJob {
		text := cr.text()
		if text == "" {
			text = res.Text
		}
		if reason, ok := ReportedFailure(text, ""); ok {
			s.reportFailure(ctx, runID, "wire", reason)
			s.terminateCLI(ctx, runID, cr, StatusFailed, EndFailed, tokens)
			return
		}
	}
	// Memory gate: the fix is a second prompt on the same session.
	mem := opts.Memory
	if mem == nil {
		mem = s.memoryFor(ctx, run)
	}
	if mem != nil {
		issues := s.gateMemory(ctx, run, mem)
		if len(issues) > 0 {
			if cr.memoryFix < maxMemoryFixes {
				cr.memoryFix++
				s.requestMemoryFix(ctx, runID, "wire", cr.memoryFix, issues)
				if _, err := s.promptCLI(ctx, runID, cr, "memory_fix", ChatMessage{Text: cliFixMessage(issues)}, OriginMemoryFix); err != nil {
					s.recordMemoryInvalid(ctx, run, issues, "wire")
					s.terminateCLI(ctx, runID, cr, StatusFailed, EndLaunch, tokens)
					return
				}
				cr.result = nil
				return
			}
			s.recordMemoryInvalid(ctx, run, issues, "wire")
		} else {
			s.recordMemoryValid(ctx, run)
		}
	}
	// Outputs gate: the fix is one more prompt on the same session, and a run
	// whose outputs stay invalid fails.
	if cur, problems, fix := s.outputsCheck(ctx, run); len(problems) > 0 {
		if fix {
			text := outputsFixMessage(cur.OutputSpec, problems, "")
			if s.requestOutputsFix(ctx, cur, "wire", problems, text) == nil {
				if _, err := s.promptCLI(ctx, runID, cr, "outputs_fix", ChatMessage{Text: text}, OriginOutputsFix); err == nil {
					cr.result = nil
					return
				}
			}
		}
		s.recordOutputsInvalid(ctx, cur, "wire", problems)
		s.terminateCLI(ctx, runID, cr, StatusFailed, EndOutput, tokens)
		return
	}
	// A run that waits for a request answer parks at once: keep-alive would
	// hold the session for nothing. An open background task holds the session
	// also with no keep_alive: the session end stops the task.
	if (run.Session.KeepAliveMS > 0 || cr.tracker.Snapshot().Background > 0) && !s.mustPark(ctx, runID) {
		s.idleCLI(ctx, runID, cr)
		return
	}
	s.appendRunLog(runID, "run complete")
	s.terminateCLI(ctx, runID, cr, StatusComplete, EndResult, tokens)
}

// nextVendorTurn reports whether the session continues after a result with the
// messages that the turn did not read. agentwire sends the held messages at
// the result, and Claude starts a turn with the joined ones. After a read-now,
// the daemon sends the joined ones to any other harness.
func (s *Service) nextVendorTurn(ctx context.Context, runID string, cr *cliRun, res *agentwire.Result) bool {
	readNow, held := cr.readNow.Swap(false), cr.takeHeld()
	own := cr.unread.OwnTurn() && (readNow || !res.IsError)
	next := held || own // the harness starts the turn
	if !next && (!readNow || !res.IsError) {
		return false
	}
	if next {
		cr.tracker.PromptWritten()
		cr.stopKeepAlive()
		cr.setStopped(false)
	}
	if !readNow {
		s.AddEvent(ctx, runID, eventTurnStarted, "wire", nil)
	} else if err := s.expireApprovals(ctx, runID); err != nil { // the work continues
		s.log.Warn("expire approvals", "id", runID, "err", err)
	}
	if own {
		s.awaitOwnTurn(runID, cr)
		return true
	}
	if !readNow || held && !cr.unread.Joined() {
		return true
	}
	if err := s.sendUnread(ctx, runID, cr); err != nil {
		s.log.Warn("send the unread messages", "run", runID, "error", err)
		return held
	}
	return true
}

// idleCLI keeps the session of an ended turn for the next prompt.
func (s *Service) idleCLI(ctx context.Context, runID string, cr *cliRun) {
	cr.restartKeepAlive(time.Now())
	s.AddEvent(ctx, runID, "result", "wire", map[string]string{"keep_alive": "true"})
	s.SetSessionState(ctx, runID, SessionIdle, "wire")
}

// Interrupt stops the current turn of the live session of a run. A run with a
// keep-alive stays for the next prompt. Any other run ends as stopped.
func (s *Service) Interrupt(ctx context.Context, runID string) error {
	cr := s.cliRunFor(runID)
	if cr == nil || cr.isTerminal() {
		return fmt.Errorf("interrupt run %s: %w", runID, ErrNotRunning)
	}
	cr.setStopped(true)
	cr.readNow.Store(false)
	s.markSeen(ctx, runID, cr.unread.TakeJoined())
	s.AddEvent(ctx, runID, eventTurnStopped, "trebi", nil)
	if err := cr.sess.Interrupt(ctx); err != nil {
		cr.setStopped(false)
		return fmt.Errorf("interrupt run %s: %w", runID, err)
	}
	return nil
}

// reportFailure records the reason of a run that reports it cannot do its
// task. The alert takes its body from this event.
func (s *Service) reportFailure(ctx context.Context, runID, source, reason string) {
	reason = s.clip(runID, reason, 1000)
	s.AddEvent(ctx, runID, "error", source, map[string]string{"message": reason, "class": ClassReported})
	s.appendRunLog(runID, "run reported failure: "+reason)
}

// failCLIResult classifies an error result into an end reason and hint.
func (s *Service) failCLIResult(ctx context.Context, runID string, opts LaunchOpts, cr *cliRun, res *agentwire.Result, tokens *pricing.TokenUsage) {
	class := agentwire.Classification{Class: agentwire.FailureClass(res.EndReason)}
	if class.Class == "" || class.Class == agentwire.FailUnknown {
		class = agentwire.ClassifyResult(res)
	}
	msg := res.Text
	if msg == "" {
		msg = res.Subtype
	}
	detail := map[string]string{"message": s.clip(runID, msg, 1000), "class": string(class.Class)}
	if h := hintFor(class.Class, class.Code); h != "" {
		detail["hint"] = h
	}
	s.AddEvent(ctx, runID, "error", "wire", detail)
	s.appendRunLog(runID, "run failed: "+msg)
	end := endReasonFor(string(class.Class))
	if end == EndAuth {
		s.emitAuthProbeFailed(ctx, opts.Harness, runID, harness.SourceReaper)
	}
	if end == EndLimit {
		s.emitLimitExceeded(ctx, opts.Harness, runID)
	}
	s.terminateCLI(ctx, runID, cr, StatusFailed, end, tokens)
	if end == EndLimit {
		s.limitStopped(runID)
	}
}

// endReasonFor maps a CLI failure class to the runs vocabulary.
func endReasonFor(class string) EndReason {
	switch agentwire.FailureClass(class) {
	case agentwire.FailAuth, agentwire.FailEntitlement:
		return EndAuth
	case agentwire.FailLimit:
		return EndLimit
	case agentwire.FailProtocol:
		return EndLaunch
	}
	return EndFailed
}

// tokenUsage reads the usage of one result. The model falls back to the
// session model, then to the launch model.
func (cr *cliRun) tokenUsage(res *agentwire.Result, launchModel string) *pricing.TokenUsage {
	if res == nil {
		return nil
	}
	cr.mu.Lock()
	model := cmp.Or(res.Usage.Model, cr.usage.Model, launchModel)
	cr.mu.Unlock()
	return &pricing.TokenUsage{
		Input: res.Usage.Input, Output: res.Usage.Output,
		CacheRead: res.Usage.CacheRead, CacheCreation: res.Usage.CacheCreation,
		Model: model, HarnessUSD: res.Usage.CostUSD,
	}
}

// terminateCLI marks the run terminal and starts the graceful close in the
// background: the pump must keep draining until the event channel closes.
func (s *Service) terminateCLI(ctx context.Context, runID string, cr *cliRun, status Status, end EndReason, tokens *pricing.TokenUsage) {
	if cr.isTerminal() {
		return
	}
	cr.setTerminal()
	if err := s.TerminateTurn(ctx, runID, cr.turn, status, end, tokens); err != nil {
		s.log.Warn("cli terminate", "run", runID, "error", err)
	}
	s.giveBack(ctx, runID, cr) // before the session can still read them
	go func() {
		_ = cr.sess.Close(context.Background())
	}()
}

// afterCLIExit reconciles a process that ended without a result.
func (s *Service) afterCLIExit(ctx context.Context, runID string, opts LaunchOpts, cr *cliRun, sawResult bool, lastErr *agentwire.Event) {
	if cr.isTerminal() {
		return
	}
	run, err := s.Get(ctx, runID)
	if err != nil || run.Status.IsTerminal() || run.TurnCount != cr.turn {
		return
	}
	if cr.isStopped() || cr.readNow.Load() {
		_ = s.TerminateTurn(ctx, runID, cr.turn, StatusExited, EndKill, cr.usageSoFar()) // as the other ends of this exit
		return
	}
	if st := cr.sess.End(); !sawResult && st == agentvisor.StateLost {
		// The visor lost the process, not the turn: resume it.
		s.parkRestart(ctx, run, cr.usageSoFar(), "session "+string(st))
		return
	}
	if sawResult {
		// A result already landed; the process exiting just ends the
		// keep-alive window early. Complete the run rather than reporting a
		// missing session.
		if opts.Memory != nil {
			if issues := s.gateMemory(ctx, run, opts.Memory); len(issues) > 0 {
				s.recordMemoryInvalid(ctx, run, issues, "wire")
			} else {
				s.recordMemoryValid(ctx, run)
			}
		}
		// The session is gone: a run whose outputs are not valid fails here,
		// with no fix turn.
		if run.OutputsState != OutputsValid {
			if cur, problems, _ := s.outputsCheck(ctx, run); len(problems) > 0 {
				s.recordOutputsInvalid(ctx, cur, "wire", problems)
				_ = s.TerminateTurn(ctx, runID, cr.turn, StatusFailed, EndOutput, cr.usageSoFar())
				return
			}
		}
		end := EndResult
		if run.Session.KeepAliveMS > 0 {
			end = EndKeepAlive
		}
		_ = s.TerminateTurn(ctx, runID, cr.turn, StatusComplete, end, cr.usageSoFar())
		return
	}
	class, msg, code := "", "", ""
	if lastErr != nil {
		class, msg, code = lastErr.EndReason, lastErr.Error, lastErr.Code
	}
	if msg == "" {
		msg = "session ended before a result"
		class = string(agentwire.FailProtocol)
	}
	if class == "" || class == string(agentwire.FailUnknown) {
		c := agentwire.ClassifyError(msg, 0)
		class, code = string(c.Class), c.Code
	}
	detail := map[string]string{
		"message": s.clip(runID, msg, 1000), "class": class,
	}
	if h := hintFor(agentwire.FailureClass(class), code); h != "" {
		detail["hint"] = h
	}
	s.AddEvent(ctx, runID, "error", "proc", detail)
	s.appendRunLog(runID, "session ended: "+msg)
	end := endReasonFor(class)
	if end == EndAuth {
		s.emitAuthProbeFailed(ctx, opts.Harness, runID, harness.SourceReaper)
	}
	if end == EndLimit {
		s.emitLimitExceeded(ctx, opts.Harness, runID)
	}
	_ = s.TerminateTurn(ctx, runID, cr.turn, StatusFailed, end, cr.usageSoFar())
	if end == EndLimit {
		s.limitStopped(runID)
	}
}

// stopCLIRun interrupts and closes a live CLI session (kill/replace/reaper).
func (s *Service) stopCLIRun(runID string, cr *cliRun) {
	if cr == nil {
		return
	}
	// The caller writes the terminal row, so the pump must not.
	cr.setTerminal()
	_ = cr.sess.Interrupt(context.Background())
	go func() {
		_ = cr.sess.Close(context.Background())
	}()
}

// teardownRuntime stops whichever runtime owns the run, without terminating
// it. It returns the turn usage that the CLI run had before the stop. The
// caller passes it to the terminal write, because the stop can unregister the
// CLI run first. The caller writes the terminal row.
func (s *Service) teardownRuntime(ctx context.Context, run *Run) *pricing.TokenUsage {
	removeRunEnvFile(run)
	if run.Runtime == RuntimeSteps {
		s.stopStepRun(ctx, run.ID)
		return nil
	}
	var usage *pricing.TokenUsage
	if cr := s.cliRunFor(run.ID); cr != nil && (run.TurnCount == 0 || cr.turn == run.TurnCount) {
		usage = cr.usageSoFar()
		s.stopCLIRun(run.ID, cr)
	}
	if run.PaneSession != "" {
		_ = s.panes.Key(ctx, run.PaneSession, "c-c")
		time.Sleep(100 * time.Millisecond)
		s.closeSession(ctx, run.ID, run.PaneSession, s.Redactor(run.ID))
	}
	return usage
}

// CLIActive reports whether a subprocess session is registered for the run
// (diagnostics and test teardown).
func (s *Service) CLIActive(runID string) bool { return s.cliRunFor(runID) != nil }

// CLIActiveCount is the number of registered subprocess sessions.
func (s *Service) CLIActiveCount() int {
	s.mu.RLock()
	defer s.mu.RUnlock()
	return len(s.cliRuns)
}

// RestartPrompt is the prompt of the turn that continues a run after a daemon
// restart stopped it.
const RestartPrompt = "Trebi restarted and stopped your last turn. The interrupt and any rejected or cancelled tool call " +
	"came from that restart, not from the user. Continue the task from where you stopped. " +
	"A tool call that was in progress may or may not have completed: check its result before you run it again."

// DetachCLIRuns lets go of each live CLI run at daemon shutdown. The session
// stays alive in the visor, and the next daemon attaches to it again. A run
// whose session did not start yet parks, so that it resumes after boot.
func (s *Service) DetachCLIRuns(ctx context.Context) {
	s.mu.Lock()
	s.stopping = true
	live := maps.Clone(s.cliRuns)
	var launching []string
	for id := range s.launching {
		if live[id] == nil {
			launching = append(launching, id)
		}
	}
	s.mu.Unlock()
	var wg sync.WaitGroup
	for id, cr := range live {
		wg.Go(func() {
			// The pump writes nothing after this.
			cr.detached.Store(true)
			cr.setTerminal()
			cr.sess.Detach(ctx)
			s.setRunVisorSeq(ctx, id, cr.seq.Load())
			s.unregisterCLIRun(id, cr)
		})
	}
	for _, id := range launching {
		wg.Go(func() { s.pauseLaunch(ctx, id) })
	}
	wg.Wait()
}

// pauseLaunch writes the row of a run whose session did not start yet.
func (s *Service) pauseLaunch(ctx context.Context, runID string) {
	run, err := s.Get(ctx, runID)
	if err != nil || run.Status != StatusRunning {
		return
	}
	// A first turn has no vendor session before its prompt.
	if run.TurnCount < 2 {
		run.SessionID = ""
	}
	s.parkRestart(ctx, run, nil, "daemon restart (launch)")
}

// parkRestart parks run with end reason restart. A run with no session to
// resume ends session_gone.
func (s *Service) parkRestart(ctx context.Context, run *Run, tokens *pricing.TokenUsage, reason string) {
	status, end, kind := StatusParked, EndRestart, "paused"
	if run.SessionID == "" {
		status, end, kind = StatusExited, EndSessionGone, "recovered"
	}
	if err := s.TerminateTurn(ctx, run.ID, run.TurnCount, status, end, tokens); err != nil {
		s.log.Warn("cli pause", "run", run.ID, "error", err)
		return
	}
	s.AddEvent(ctx, run.ID, kind, "proc", map[string]string{"reason": reason})
	s.log.Info("cli run paused", "id", run.ID, "end_reason", end)
}

// closeCLISession stops a session in the background.
func closeCLISession(sess *visor.Session) {
	go func() { _ = sess.Close(context.Background()) }() // the session ends in the visor in any case
}

// RecoverCLI is the daemon-boot reconcile. A live cli run whose visor session
// lives gets its pump again. The pump reads the events that the last daemon
// handled without a write, then continues. Any other live cli run parks with
// end reason restart (session_gone when it has no session), so that it
// resumes after boot. While the visor does not answer, for example during its
// upgrade, a live run stays live, the reaper leaves it alone, and the
// reconcile tries again. The child runs of Prompt steps are live runs too.
func (s *Service) RecoverCLI(ctx context.Context) {
	list, err := s.List(ctx, ListOpts{Status: string(StatusRunning), Limit: 500, Roles: sweepRoles()})
	if err != nil {
		s.log.Warn("list live runs", "error", err)
		return
	}
	var waiting []*Run
	for _, run := range list {
		if run.Runtime == "cli" && !s.recoverRun(ctx, run) {
			waiting = append(waiting, run)
		}
	}
	staleDone := s.endStaleSessions(ctx) == nil
	if len(waiting) == 0 && staleDone {
		return
	}
	for _, run := range waiting {
		s.markRecovering(run.ID, true)
	}
	s.log.Info("the visor does not answer; try again later", "waiting_runs", len(waiting), "old_sessions", !staleDone)
	go s.retryRecover(ctx, waiting, staleDone)
}

func (s *Service) markRecovering(id string, on bool) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if on {
		s.recovering[id] = true
		return
	}
	delete(s.recovering, id)
}

// isRecovering reports that the boot reconcile waits for the visor to attach
// the run again. The reaper must not end such a run.
func (s *Service) isRecovering(id string) bool {
	s.mu.RLock()
	defer s.mu.RUnlock()
	return s.recovering[id]
}

// recoverRun attaches run again, or parks it. It returns false when the visor
// does not answer, and the run must wait.
func (s *Service) recoverRun(ctx context.Context, run *Run) bool {
	err := s.attachCLI(ctx, run)
	if err == nil {
		return true
	}
	if visorDown(err) {
		return false
	}
	s.log.Info("cli run not attached", "id", run.ID, "reason", err)
	s.parkRestart(ctx, run, nil, "daemon restart (recovered)")
	return true
}

// retryRecover tries again to attach the waiting runs and to end the old
// sessions. It stops when both are done, after recoverTries, or when ctx
// ends. At the last try, it parks the runs that still wait.
func (s *Service) retryRecover(ctx context.Context, waiting []*Run, staleDone bool) {
	t := time.NewTicker(s.recoverRetry)
	defer t.Stop()
	// Runs after the last park, so the reaper never sees a live run with no
	// mark and no session.
	defer func() {
		for _, run := range waiting {
			s.markRecovering(run.ID, false)
		}
	}()
	for range recoverTries {
		select {
		case <-ctx.Done():
			return
		case <-t.C:
		}
		waiting = slices.DeleteFunc(waiting, func(run *Run) bool {
			cur, err := s.Get(ctx, run.ID)
			done := err != nil || cur.Status != StatusRunning || s.recoverRun(ctx, cur)
			if done {
				s.markRecovering(run.ID, false)
			}
			return done
		})
		if !staleDone {
			staleDone = s.endStaleSessions(ctx) == nil
		}
		if len(waiting) == 0 && staleDone {
			return
		}
	}
	s.log.Warn("the visor did not answer", "waiting_runs", len(waiting), "old_sessions", !staleDone)
	for _, run := range waiting {
		if cur, err := s.Get(ctx, run.ID); err == nil && cur.Status == StatusRunning {
			s.parkRestart(ctx, cur, nil, "daemon restart (visor down)")
		}
	}
}

// visorDown reports that err comes from a visor that does not accept a
// connection.
func visorDown(err error) bool {
	var op *net.OpError
	return errors.As(err, &op)
}

// endStaleSessions ends each suspended or lost visor session that its run no
// longer uses: the run moved to another session, or it ended. The visor
// forgets an exited session after some days, but never a suspended one. It
// returns an error only when it cannot list the sessions.
func (s *Service) endStaleSessions(ctx context.Context) error {
	host, err := s.SessionHost(ctx)
	if err != nil {
		return err
	}
	list, err := host.Sessions(ctx, agentvisor.Filter{States: []agentvisor.State{agentvisor.StateSuspended, agentvisor.StateLost}})
	if err != nil {
		return err
	}
	ended := 0
	for _, sess := range list {
		runID := sess.Labels[LabelRun]
		if runID == "" {
			continue
		}
		run, err := s.Get(ctx, runID)
		if err != nil {
			continue
		}
		if id, _, err := s.runVisor(ctx, runID); err != nil || (id == sess.ID && (run.Status == StatusRunning || run.Status == StatusParked)) {
			continue
		}
		if err := host.Stop(ctx, sess.ID); err != nil && !errors.Is(err, agentvisor.ErrNotFound) && !errors.Is(err, agentvisor.ErrState) {
			s.log.Warn("end an old visor session", "run_id", runID, "visor_session", sess.ID, "error", err)
			continue
		}
		ended++
	}
	if ended > 0 {
		s.log.Info("ended old visor sessions", "count", ended)
	}
	return nil
}

// attachCLI follows the live visor session of run again.
func (s *Service) attachCLI(ctx context.Context, run *Run) error {
	id, seq, err := s.runVisor(ctx, run.ID)
	if err != nil || id == "" {
		return fmt.Errorf("no visor session: %w", err)
	}
	host, err := s.SessionHost(ctx)
	if err != nil {
		return err
	}
	sess, err := host.Session(ctx, id)
	if err != nil {
		return err
	}
	if !visor.Followable(sess.State) {
		return fmt.Errorf("visor session %s is %s", id, sess.State)
	}
	unread, err := s.unreadSince(ctx, run.ID)
	if err != nil {
		return err
	}
	vs, err := visor.Follow(ctx, host, sess, 0)
	if err != nil {
		return err
	}
	opts := LaunchOpts{CreateOpts: CreateOpts{WorkspaceID: run.Workspace, JobID: run.JobID, Kind: run.Kind, Harness: run.Harness, Model: run.Model}}
	if s.memRes != nil {
		opts.Memory = s.memRes.MemoryLaunchFor(ctx, run)
	}
	cr := &cliRun{sess: vs, harness: run.Harness, tracker: agentwire.NewTracker(), turn: run.TurnCount, done: make(chan struct{}), replay: seq,
		unread: Unread{Harness: opts.config().HarnessBase(run.Harness), list: unread}, uses: sessionuse.NewFold(s.foldOptions(ctx, run))}
	cr.seq.Store(seq)
	if !s.registerCLIRun(run.ID, cr) {
		vs.Detach(ctx)
		return errors.New("the daemon stops")
	}
	go s.pumpCLI(run.ID, opts, cr)
	s.AddEvent(ctx, run.ID, "attached", "proc", map[string]string{"session": id})
	s.log.Info("cli run attached", "id", run.ID, "visor_session", id, "after", seq)
	return nil
}

// CloseCLIRuns closes the visor that this process opened (tests). A visor
// service keeps its sessions. A late worker of a stopped daemon cannot open
// a second visor on the same home. The version lookups end first, because the
// caller closes the store next.
func (s *Service) CloseCLIRuns(ctx context.Context) {
	s.mu.Lock()
	s.hostClosed = true
	s.mu.Unlock()
	s.endLife()
	s.lookups.Wait()
	s.closeOwnHost(ctx)
}

// onApprovalDecided forwards an operator decision to a live CLI session.
// key is the vendor permission id. Hook-fallback approvals (no key) clear the
// oldest tracker approval instead.
func (s *Service) onApprovalDecided(ctx context.Context, runID, key, decision string) {
	cr := s.cliRunFor(runID)
	if cr == nil {
		return
	}
	id := key
	if id == "" {
		id = cr.tracker.OldestApprovalID()
	}
	d := agentwire.Decision{Allow: decision == "allow"}
	if decision != "allow" {
		d.Message = "denied by operator"
	}
	if err := cr.sess.AnswerPermission(ctx, id, d); err != nil {
		s.log.Warn("answer permission", "run", runID, "permission", id, "error", err)
	}
	snap := cr.tracker.PermissionDecided(id)
	s.applyCLIState(ctx, runID, cr, snap)
}

// AgentwireRuntime exposes the shared subprocess runtime for callers that
// must reach library-level state, such as the detect cache.
func (s *Service) AgentwireRuntime() *agentwire.Runtime {
	return s.agentwireRuntime()
}
