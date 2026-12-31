package assistant

import (
	"cmp"
	"context"
	"errors"
	"fmt"
	"log/slog"
	"maps"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"time"

	agentwire "github.com/trebi-ai/agent-wire"
	"github.com/trebi-ai/trebi/internal/assistant/wire"
	"github.com/trebi-ai/trebi/internal/config"
	"github.com/trebi-ai/trebi/internal/conversations"
	"github.com/trebi-ai/trebi/internal/files"
	harnesspkg "github.com/trebi-ai/trebi/internal/harness"
	"github.com/trebi-ai/trebi/internal/redact"
	"github.com/trebi-ai/trebi/internal/runs"
	"github.com/trebi-ai/trebi/internal/secrets"
	"github.com/trebi-ai/trebi/internal/skills"
	"github.com/trebi-ai/trebi/internal/store"
	"github.com/trebi-ai/trebi/internal/visor"
)

// agentRuntime is the part of *agentwire.Runtime the manager uses, extended
// with the native driver through the harness router.
type agentRuntime interface {
	Detect(ctx context.Context, h agentwire.Harness) (agentwire.Detection, error)
	Start(ctx context.Context, req agentwire.StartRequest) (agentwire.Session, error)
	Resume(ctx context.Context, req agentwire.StartRequest) (agentwire.Session, error)
}

// conversationLog is the part of *conversations.Service the manager writes.
type conversationLog interface {
	Get(ctx context.Context, id string) (*conversations.Conversation, error)
	AppendUser(ctx context.Context, convID string, in conversations.UserTurn) (conversations.Message, bool, error)
	AppendAssistant(ctx context.Context, convID string, turn int, text string) (conversations.Message, error)
	AppendSystem(ctx context.Context, convID, text string) error
	Recap(ctx context.Context, id string, n int) string
	SentBefore(ctx context.Context, convID, messageID string) string
	LastAssistantRow(ctx context.Context, convID string, turn int) (conversations.Message, error)
	LastUserMessage(ctx context.Context, convID string) (*conversations.Message, error)
	MessagesAfter(ctx context.Context, convID, afterID string, limit int) ([]conversations.Message, error)
	Delete(ctx context.Context, convID string) error
	MarkUndelivered(ctx context.Context, messageID string) error
	PendingText(ctx context.Context, p runs.Pending) (string, error)
}

// memoryReader renders <workspace>/MEMORY.md for the instructions.
type memoryReader interface {
	Render(ctx context.Context, workspaceID string) (string, error)
}

// inboxOpener opens the headless permission timeout item.
type inboxOpener interface {
	OpenPermissionTimeout(ctx context.Context, workspaceID, conversationID, tool string) error
}

// Profile replaces the workspace session of one conversation: its folder,
// instructions, tools, and live pool.
type Profile struct {
	WorkingDir   string
	Instructions string
	MCPServers   []agentwire.MCPServer
	AllowTools   []string
	Only         bool
	// Pool is the live pool. Empty is the assistant pool.
	Pool string
	// PoolKey groups sessions inside the pool, and PoolCap caps one key.
	PoolKey string
	PoolCap int
	// PoolMax caps the whole pool. Zero is defaultPoolMax.
	PoolMax int
	// Headless lets a pending permission time out.
	Headless bool
}

const defaultPoolMax = 4

// profiler gives the profile of a conversation, or false for none.
type profiler interface {
	Profile(ctx context.Context, conv *conversations.Conversation, token string) (Profile, bool, error)
}

// Wire errors the API maps to HTTP statuses.
var (
	errValidation  = errors.New("validation")
	errForbidden   = errors.New("forbidden")
	errConflict    = errors.New("conflict")
	errUnavailable = errors.New("unavailable")
	errNoSnapshot  = errors.New("no snapshot")
	errNoLive      = errors.New("no live assistant session")
)

// Options carries the process-wide wiring the manager cannot reach itself.
type Options struct {
	// MCPURL is the daemon's own /mcp endpoint (URL form of the Trebi server).
	MCPURL string
	// TrebiExe is this binary, for the stdio bridge fallback.
	TrebiExe string
	// SkillsDir is home.SkillsDir().
	SkillsDir string
	// Skills adds the workspace skills to a session. Nil keeps the selected
	// global skills only.
	Skills skillResolver
	// Items gives the run items. Nil gives none.
	Items runs.ItemSource
	// MaxFileBytes caps the native file tools.
	MaxFileBytes int64
	// Host gives the agent-visor that runs the vendor harnesses, so a turn
	// survives a daemon restart. Nil runs them in this process.
	Host func(context.Context) (visor.Host, error)
	// Now is the clock; tests replace it.
	Now func() time.Time
	// Log receives lifecycle lines.
	Log *slog.Logger
}

// TurnEnd is the payload of one finished turn (plan D.9).
type TurnEnd struct {
	ConversationID string
	Turn           int
	Reply          conversations.Message // the last assistant row of the turn
	Channel        string                // channel_type of the user row that started the turn
}

// BlockClosed is the payload of one stored assistant text block.
type BlockClosed struct {
	ConversationID string
	Turn           int
	Message        conversations.Message
}

// Manager owns the live assistant sessions of the daemon.
type Manager struct {
	rt       agentRuntime
	store    *Store
	conv     conversationLog
	settings *Resolver
	ws       OverrideStore
	memory   memoryReader
	inbox    inboxOpener
	secrets  secretExpander
	opts     Options
	log      *slog.Logger
	profiler profiler
	gate     func(ctx context.Context, workspaceID string) error // nil: no check

	ctx    context.Context
	cancel context.CancelFunc

	mu    sync.Mutex
	live  map[string]*session // conversation id -> live session
	subs  map[string][]chan Event
	hooks []func(context.Context, TurnEnd)
	// blockHooks run after each stored assistant text block.
	blockHooks []func(context.Context, BlockClosed)
}

// NewManager builds a session manager. rt is normally a *harnessRouter.
func NewManager(rt agentRuntime, st *Store, conv conversationLog, res *Resolver, ws OverrideStore, mem memoryReader, inbox inboxOpener, opts Options) *Manager {
	log := opts.Log
	if log == nil {
		log = slog.Default()
	}
	if opts.Now == nil {
		opts.Now = time.Now
	}
	ctx, cancel := context.WithCancel(context.Background())
	return &Manager{
		rt: rt, store: st, conv: conv, settings: res, ws: ws, memory: mem,
		inbox: inbox, opts: opts, log: log,
		ctx: ctx, cancel: cancel,
		live: map[string]*session{},
		subs: map[string][]chan Event{},
	}
}

// Prompt stores the user row and sends one turn. It starts or resumes the
// process when needed (plan D.4).
func (m *Manager) Prompt(ctx context.Context, convID string, in wire.PromptInput) (wire.PromptResult, error) {
	res, err := m.prompt(ctx, convID, in)
	if err != nil {
		return wire.PromptResult{}, err
	}
	return res, nil
}

func (m *Manager) prompt(ctx context.Context, convID string, in wire.PromptInput) (wire.PromptResult, error) {
	conv, err := m.conv.Get(ctx, convID)
	if err != nil {
		return wire.PromptResult{}, err
	}
	if err := m.pass(ctx, conv.Workspace); err != nil {
		return wire.PromptResult{}, err
	}
	if conv.OperatorID != "" {
		return wire.PromptResult{}, fmt.Errorf("%w: agent conversations do not use the assistant", errValidation)
	}
	eff, err := m.settings.Effective(ctx, conv.Workspace)
	if err != nil {
		return wire.PromptResult{}, err
	}
	if eff.Disabled {
		return wire.PromptResult{}, fmt.Errorf("%w: the assistant is disabled in this workspace", errForbidden)
	}

	rec, err := m.store.Get(ctx, convID)
	if err != nil && !errors.Is(err, ErrNoSession) {
		return wire.PromptResult{}, err
	}

	// Store the user row first. On a duplicate idempotency key, send
	// nothing (plan D.4 steps 2-3).
	var msg conversations.Message
	if !noteOnly(in) {
		ut := conversations.UserTurn{
			Text: in.Text,
			Address: conversations.Address{
				Connector: in.Connector, Instance: in.Instance, Room: in.Room, Thread: in.Thread,
			},
			IdempotencyKey: in.IdempotencyKey,
			Attachments:    in.Attachments,
			Sender:         in.Sender,
			NoJournal:      in.NoJournal,
		}
		var dup bool
		if msg, dup, err = m.conv.AppendUser(ctx, convID, ut); err != nil {
			return wire.PromptResult{}, err
		}
		if dup {
			return wire.PromptResult{Message: convMsg(msg), Duplicate: true, Status: rec.Status}, nil
		}
	}

	in.Sent = m.conv.SentBefore(ctx, convID, msg.ID)
	m.mu.Lock()
	s := m.live[convID]
	m.mu.Unlock()
	// A prompt while a turn runs joins that turn or waits for its end. Its
	// user event follows the send, so the delivery is known.
	if s != nil && (rec.Status == StatusRunning || rec.Status == StatusWaiting) {
		return m.sendDuringTurn(ctx, s, msg, in)
	}
	if s == nil {
		s, err = m.openSession(ctx, conv, eff, in, rec)
		if err != nil {
			// Nothing got the message, so a retry with the same key must send it.
			return wire.PromptResult{}, errors.Join(err, m.conv.MarkUndelivered(context.WithoutCancel(ctx), msg.ID))
		}
	}

	// The status flips before the send: a fast permission event must not be
	// overwritten by the tail of this request (plan D.4 step 4).
	previous := rec.Status
	if previous == "" || previous == StatusClosed || previous == StatusError {
		previous = StatusIdle
	}
	_, _ = m.store.Update(ctx, convID, func(r *Record) { r.Status = StatusRunning })

	text := s.takePrompt(in)
	var missed []string
	if rec.Status == StatusPaused {
		// A restart stopped the last turn; the agent must know.
		var restart string
		if restart, missed, err = m.missed(ctx, convID); err != nil {
			return wire.PromptResult{}, errors.Join(err, m.conv.MarkUndelivered(context.WithoutCancel(ctx), msg.ID))
		}
		text = runs.RestartPrompt + "\n\n" + restart + text
	}
	s.appendUserEvent(rec.Prompts+1, msg.ID, in, agentwire.DeliveryPrompted)

	delivery, perr := s.send(ctx, text, in.Attachments)
	if perr != nil {
		s.appendSendError(fmt.Sprintf("could not send the prompt: %v", perr))
		_, _ = m.store.Update(ctx, convID, func(r *Record) { r.Status = previous })
		return wire.PromptResult{}, errors.Join(fmt.Errorf("could not send the prompt: %w", perr), m.conv.MarkUndelivered(context.WithoutCancel(ctx), msg.ID))
	}
	m.endWait(convID, eventRead, missed)

	// Reset the idle timer (plan D.4 step 7).
	s.resetIdleTimer()
	if delivery == agentwire.DeliveryPrompted {
		s.armStart()
	}
	_, _ = m.store.Update(ctx, convID, func(r *Record) { r.Prompts++ })
	rec, _ = m.store.Get(ctx, convID)
	return wire.PromptResult{Message: convMsg(msg), Status: rec.Status, Delivery: string(delivery)}, nil
}

// openSession starts a session for the conversation, evicting an idle one
// when max_live is reached (plan D.5).
func (m *Manager) openSession(ctx context.Context, conv *conversations.Conversation, eff Effective, in wire.PromptInput, rec Record) (*session, error) {
	harness := eff.Resolved
	mode := eff.Mode
	fixed := rec.ConversationID != ""
	if fixed {
		// After the first turn the harness is fixed for the conversation
		// (plan D.5 step 1). An empty pin inherits the resolved harness.
		if rec.Harness != "" {
			harness = rec.Harness
		}
		if rec.Mode != "" {
			mode = rec.Mode
		}
	}
	if !fixed {
		if in.Harness != "" {
			if !wire.KnownHarness(in.Harness) {
				return nil, fmt.Errorf("%w: unknown harness %q", errValidation, in.Harness)
			}
			harness = in.Harness
		}
		if in.Mode != "" {
			mode = in.Mode
		}
	}
	if harness == "" {
		return nil, fmt.Errorf("%w: no supported harness and no native model/key", errUnavailable)
	}
	var prof *Profile
	token, tokenHash, err := MintSessionToken()
	if err != nil {
		return nil, err
	}
	m.mu.Lock()
	profiles := m.profiler
	m.mu.Unlock()
	if profiles != nil {
		p, ok, err := profiles.Profile(ctx, conv, token)
		if err != nil {
			return nil, err
		}
		if ok {
			prof, mode = &p, ModeAsk
		}
	}
	// The effective model belongs to the harness the workspace resolved. A
	// conversation that pins another harness uses the model of that harness
	// (tools.<name>.model): a model of one vendor is not valid on another,
	// so a claude model must not reach codex.
	eff.Model = modelForSession(eff, harness)
	// A stored or picked model and effort win over the workspace values.
	model, effort := in.Model, in.Effort
	if fixed {
		model, effort = rec.Model, rec.Effort
	}
	eff.Model = cmp.Or(model, eff.Model)
	if effort != "" {
		// A later start holds a stored value, which can be a workspace
		// value. Only the first start checks a pick.
		if rec.Prompts == 0 && effort != eff.Effort {
			if err := CheckEffort(harness, effort); err != nil {
				return nil, err
			}
		}
		eff.Effort = effort
	}
	if err := checkApprovalMode(harness, mode); err != nil {
		return nil, err
	}

	pool, poolKey, keyCap, poolCap := "", "", 0, m.settings.Timing().MaxLive
	if prof != nil && prof.Pool != "" {
		pool, poolKey, keyCap, poolCap = prof.Pool, prof.PoolKey, prof.PoolCap, cmp.Or(prof.PoolMax, defaultPoolMax)
	}
	if err := m.evictForCap(ctx, pool, poolKey, keyCap, poolCap); err != nil {
		return nil, err
	}

	if rec.ConversationID == "" {
		err := m.store.Create(ctx, Record{
			ConversationID: conv.ID,
			WorkspaceID:    conv.Workspace,
			Harness:        harness,
			Model:          eff.Model,
			Effort:         eff.Effort,
			Mode:           mode,
			VendorID:       rec.VendorID,
			Status:         StatusStarting,
		})
		if err != nil {
			return nil, err
		}
		rec, _ = m.store.Get(ctx, conv.ID)
	}
	// An empty pin inherits the resolved harness: write the resolution back,
	// so the session row and the drawer picker show what actually runs
	// (plan 2026-09-26 F.2; the API create writes mode-only pins).
	if fixed && rec.Harness != harness {
		if _, err := m.store.Update(ctx, conv.ID, func(r *Record) { r.Harness = harness }); err != nil {
			return nil, err
		}
		rec.Harness = harness
	}
	return m.startSession(ctx, conv, eff, harness, mode, rec.VendorID, token, tokenHash, prof, in.Headless)
}

// CheckEffort refuses an effort that harness does not have. A harness with
// no level list takes any text.
func CheckEffort(harness, effort string) error {
	levels := agentwire.Efforts(agentwire.Harness(wire.BaseHarness(harness)), "")
	if effort == "" || levels == nil || slices.Contains(levels, effort) {
		return nil
	}
	return fmt.Errorf("%w: effort %s is not an effort of %s", errValidation, effort, harness)
}

// modelForSession gives the model of a session on harness. The effective
// model belongs to the harness the workspace resolved. A session that pins
// another harness takes the model of that harness (tools.<name>.model), so a
// model of one vendor is not sent to another: claude "opus" on codex fails
// with modelNotFound. A pin with no model leaves the choice to the harness. So
// does a harness with no tools entry, unless it has the base of the resolved
// harness. Native keeps the effective model: it is the assistant model, not a
// pin.
func modelForSession(eff Effective, harness string) string {
	if harness == "" || harness == eff.Resolved || harness == wire.HarnessNative {
		return eff.Model
	}
	cfg, err := config.Load()
	if err != nil || cfg == nil {
		return ""
	}
	if pin := cfg.Tools.Pin(harness); pin != nil {
		return pin.Model
	}
	if cfg.HarnessBase(harness) == cfg.HarnessBase(eff.Resolved) {
		return eff.Model
	}
	return ""
}

// Ask is Prompt plus a wait for the turn result. Email, triggers, and agent
// escalation use it (plan D.3).
func (m *Manager) Ask(ctx context.Context, convID string, in wire.PromptInput, wait time.Duration) (wire.AskResult, error) {
	res, err := m.Prompt(ctx, convID, in)
	if err != nil {
		return wire.AskResult{}, err
	}
	out := wire.AskResult{Message: res.Message, Status: res.Status, Delivery: res.Delivery}
	if wait <= 0 {
		return out, nil
	}
	after := res.Message.ID
	deadline := m.now().Add(wait)
	for len(out.Replies) == 0 {
		replies, err := m.conv.MessagesAfter(ctx, convID, after, 50)
		if err == nil {
			for _, r := range replies {
				if r.Role == conversations.RoleAssistant {
					out.Replies = append(out.Replies, convMsg(r))
				}
			}
		}
		if len(out.Replies) > 0 || !m.now().Before(deadline) {
			return out, nil
		}
		select {
		case <-ctx.Done():
			return out, nil
		case <-time.After(500 * time.Millisecond):
		}
	}
	return out, nil
}

// Interrupt stops the current turn (plan F.2). A session that is not running
// is a conflict.
func (m *Manager) Interrupt(ctx context.Context, convID string) error {
	s, err := m.liveSession(convID, StatusRunning)
	if err != nil {
		return err
	}
	s.readNow.Store(false)
	m.endWait(convID, eventRead, runs.PendingIDs(s.unread.TakeJoined()))
	if err := s.sess.Interrupt(ctx); err != nil {
		return fmt.Errorf("could not interrupt: %w", err)
	}
	return nil
}

// ReadNow stops the running step, so that the agent reads the messages that
// wait. The work continues.
func (m *Manager) ReadNow(ctx context.Context, convID string) error {
	s, err := m.liveSession(convID, "")
	if err != nil {
		return err
	}
	if !s.unread.Waits() {
		return fmt.Errorf("%w: no message waits in this chat", errConflict)
	}
	for id := range s.pendingPermissions() {
		if err := s.answer(ctx, id, "deny", "Read the new message of the person first."); err != nil && !errors.Is(err, errPermissionUnknown) {
			return err
		}
	}
	s.readNow.Store(true)
	if err := s.sess.Interrupt(ctx); err != nil {
		s.readNow.Store(false)
		return fmt.Errorf("could not interrupt: %w", err)
	}
	return nil
}

// Answer routes a permission decision to the agent.
func (m *Manager) Answer(ctx context.Context, convID, permissionID string, d Decision) error {
	m.mu.Lock()
	s := m.live[convID]
	m.mu.Unlock()
	if s == nil {
		return errNoLive
	}
	return s.answer(ctx, permissionID, d.Choice, d.Message)
}

// SetMode applies the mode to the next process start (plan N: agent-wire
// v0.2.1 has no mode setter).
func (m *Manager) SetMode(ctx context.Context, convID, mode string) error {
	switch mode {
	case ModeAsk, ModeAutoEdit, ModeAuto:
	default:
		return fmt.Errorf("%w: invalid mode %q", errValidation, mode)
	}
	if rec, err := m.store.Get(ctx, convID); err == nil {
		if err := checkApprovalMode(rec.Harness, mode); err != nil {
			return err
		}
	}
	_, err := m.store.Update(ctx, convID, func(r *Record) { r.Mode = mode })
	return err
}

// checkApprovalMode refuses a mode that asks before a tool call on a harness
// that cannot ask.
func checkApprovalMode(harness, mode string) error {
	if harness == "" || mode == ModeAuto || config.HarnessAsksApproval(wire.BaseHarness(harness)) {
		return nil
	}
	label := harnesspkg.Label(harness)
	return fmt.Errorf("%w: %s cannot ask before it uses a tool. Choose Auto for this conversation", errValidation, label)
}

// Close ends the process of one conversation. The conversation stays.
func (m *Manager) Close(ctx context.Context, convID string) error {
	return m.closeWith(ctx, convID, "user")
}

func (m *Manager) closeWith(ctx context.Context, convID, reason string) error {
	m.mu.Lock()
	s := m.live[convID]
	delete(m.live, convID)
	m.mu.Unlock()
	m.store.Unbind(convID)
	if s == nil {
		// Not live: still mark the row closed so the drawer is honest.
		_, _ = m.store.Update(ctx, convID, func(r *Record) { r.Status = StatusClosed })
		return nil
	}
	m.endWait(convID, eventDropped, runs.PendingIDs(s.unread.Take()))
	s.close(ctx)
	_, _ = m.store.Update(ctx, convID, func(r *Record) {
		r.Status = StatusClosed
		r.ActorTokenHash = ""
	})
	m.logClosed(convID, reason)
	return nil
}

// Delete closes the process and deletes the conversation, its messages, its
// events, and its session row (plan F.2).
func (m *Manager) Delete(ctx context.Context, convID string) error {
	_ = m.closeWith(ctx, convID, "user")
	if err := m.store.DeleteSession(ctx, convID); err != nil && !errors.Is(err, ErrNoSession) {
		return err
	}
	if err := m.store.DeleteEvents(ctx, convID); err != nil {
		return err
	}
	return m.conv.Delete(ctx, convID)
}

// Revert restores one file to its content before a turn (plan D.6).
func (m *Manager) Revert(ctx context.Context, convID string, turn int, path string) (files.Info, error) {
	m.mu.Lock()
	s := m.live[convID]
	m.mu.Unlock()
	if s == nil {
		return files.Info{}, errNoSnapshot
	}
	info, err := s.snaps.Revert(ctx, turn, path)
	if err != nil {
		if errors.Is(err, os.ErrNotExist) {
			return files.Info{}, errNoSnapshot
		}
		return files.Info{}, err
	}
	return info, nil
}

// Events replays stored events after afterSeq (plan F.2).
func (m *Manager) Events(ctx context.Context, convID string, afterSeq int64, limit int) ([]Event, error) {
	return m.store.Events(ctx, convID, afterSeq, limit)
}

// Subscribe registers a live event channel for one conversation. The cancel
// func unregisters the channel.
func (m *Manager) Subscribe(convID string) (<-chan Event, func()) {
	ch := make(chan Event, 256)
	m.mu.Lock()
	m.subs[convID] = append(m.subs[convID], ch)
	m.mu.Unlock()
	return ch, func() {
		m.mu.Lock()
		defer m.mu.Unlock()
		list := m.subs[convID]
		for i, c := range list {
			if c == ch {
				m.subs[convID] = append(list[:i], list[i+1:]...)
				return
			}
		}
	}
}

// broadcast sends one event to the conversation's subscribers. Deltas carry
// Seq = 0 and are subscriber-only.
func (m *Manager) broadcast(convID string, e Event) {
	m.mu.Lock()
	subs := append([]chan Event(nil), m.subs[convID]...)
	m.mu.Unlock()
	for _, ch := range subs {
		select {
		case ch <- e:
		default: // a slow follower drops the frame; the replay heals it
		}
	}
}

// Session returns one session record.
func (m *Manager) Session(ctx context.Context, convID string) (Record, error) {
	return m.store.Get(ctx, convID)
}

// Sessions lists the session records of one workspace.
func (m *Manager) Sessions(ctx context.Context, workspaceID string) ([]Record, error) {
	return m.store.List(ctx, workspaceID)
}

// TurnActive reports whether a turn is in flight on the conversation: the
// recorded status is starting, running, waiting on a permission, or paused
// until the resume after boot. A closed or idle record, or no record, is not
// active.
func (m *Manager) TurnActive(ctx context.Context, convID string) bool {
	rec, err := m.store.Get(ctx, convID)
	if err != nil {
		return false
	}
	switch rec.Status {
	case StatusStarting, StatusRunning, StatusWaiting, StatusPaused:
		return true
	default:
		return false
	}
}

// Live reports whether a process is attached to the conversation.
func (m *Manager) Live(convID string) bool {
	m.mu.Lock()
	defer m.mu.Unlock()
	return m.live[convID] != nil
}

// OnTurnEnd registers one turn-end hook (plan D.9).
func (m *Manager) OnTurnEnd(fn func(context.Context, TurnEnd)) {
	m.mu.Lock()
	m.hooks = append(m.hooks, fn)
	m.mu.Unlock()
}

func (m *Manager) fireTurnEnd(te TurnEnd) {
	m.mu.Lock()
	hooks := make([]func(context.Context, TurnEnd), len(m.hooks))
	copy(hooks, m.hooks)
	m.mu.Unlock()
	for _, fn := range hooks {
		fn(m.ctx, te)
	}
}

// OnBlock registers one hook that runs after each stored assistant block.
func (m *Manager) OnBlock(fn func(context.Context, BlockClosed)) {
	m.mu.Lock()
	m.blockHooks = append(m.blockHooks, fn)
	m.mu.Unlock()
}

// Shutdown ends every process. A session in a turn pauses: the resume after
// boot continues the turn. Other sessions close.
func (m *Manager) Shutdown(ctx context.Context) error {
	m.mu.Lock()
	sessions := make([]*session, 0, len(m.live))
	for _, s := range m.live {
		sessions = append(sessions, s)
	}
	m.live = map[string]*session{}
	m.mu.Unlock()
	var wg sync.WaitGroup
	for _, s := range sessions {
		wg.Add(1)
		go func() {
			defer wg.Done()
			m.stopSession(ctx, s)
		}()
	}
	wg.Wait()
	m.cancel()
	return nil
}

// ResumePaused continues each turn that a daemon stop paused. The daemon
// calls it once after boot. It stores no user row: the reply covers the
// prompt that started the turn, on the same channel.
func (m *Manager) ResumePaused(ctx context.Context) {
	recs, err := m.store.Paused(ctx)
	if err != nil {
		m.log.Warn("assistant resume paused", "err", err)
		return
	}
	for _, rec := range recs {
		if ctx.Err() != nil {
			return
		}
		if err := m.resumePaused(ctx, rec); err != nil {
			m.log.Warn("assistant resume paused", "conversation_id", rec.ConversationID, "err", err)
			_, _ = m.store.Update(ctx, rec.ConversationID, func(r *Record) {
				if r.Status == StatusPaused {
					r.Status = StatusError
					r.Error = "The assistant could not continue after the restart. Send your message again."
				}
			})
		}
	}
}

// PendingPermissions lists the open permission ids of one conversation.
func (m *Manager) PendingPermissions(convID string) map[string]string {
	m.mu.Lock()
	s := m.live[convID]
	m.mu.Unlock()
	if s == nil {
		return nil
	}
	return s.pendingPermissions()
}

// --- internal helpers ---

// liveSession returns the live session and checks one status.
func (m *Manager) liveSession(convID string, want string) (*session, error) {
	m.mu.Lock()
	s := m.live[convID]
	m.mu.Unlock()
	if s == nil {
		return nil, errNoLive
	}
	if want != "" {
		rec, err := m.store.Get(context.Background(), convID)
		if err != nil {
			return nil, err
		}
		if rec.Status != want {
			return nil, fmt.Errorf("%w: session is %s, not %s", errConflict, rec.Status, want)
		}
	}
	return s, nil
}

func (m *Manager) logClosed(convID, reason string) {
	_, _ = m.st().Append(context.Background(), store.BusEvent{
		Topic: "assistant.session.closed", Entity: "conversation", EntityID: convID,
		Action: "closed", Attrs: map[string]string{"reason": reason},
	})
}

func (m *Manager) logStore(ev store.BusEvent) {
	_, _ = m.st().Append(context.Background(), ev)
}

// st returns the raw store for the few direct statements.
func (m *Manager) st() *store.Store { return m.store.st }

func (m *Manager) idleClose() time.Duration {
	if m.settings != nil {
		return m.settings.Timing().IdleClose
	}
	return DefaultIdleClose
}

func (m *Manager) permissionTimeout() time.Duration {
	if m.settings != nil {
		return m.settings.Timing().PermissionTimeout
	}
	return DefaultPermissionTimeout
}

func (m *Manager) startTimeout() time.Duration {
	if m.settings != nil {
		return m.settings.Timing().StartTimeout
	}
	return DefaultStartTimeout
}

func (m *Manager) now() time.Time {
	if m.opts.Now != nil {
		return m.opts.Now()
	}
	return time.Now()
}

// SetProfiler sets the source of the session profiles.
func (m *Manager) SetProfiler(p profiler) {
	m.mu.Lock()
	m.profiler = p
	m.mu.Unlock()
}

// SetMCPURL updates the /mcp endpoint new sessions receive. The server
// calls it once its listener is bound, so a late-bound port still injects
// a reachable URL.
func (m *Manager) SetMCPURL(u string) {
	m.mu.Lock()
	m.opts.MCPURL = u
	m.mu.Unlock()
}

// MCPURL is the /mcp endpoint that a new session receives.
func (m *Manager) MCPURL() string {
	m.mu.Lock()
	defer m.mu.Unlock()
	return m.opts.MCPURL
}

// TrebiMCP renders the Trebi MCP server for one session (plan D.8) and for one
// run. A harness whose injection cannot take a URL server gets the stdio bridge.
func (m *Manager) TrebiMCP(token, harness string) []agentwire.MCPServer {
	capability := agentwire.MCPNone
	if d, err := m.rt.Detect(context.Background(), agentwire.Harness(wire.BaseHarness(harness))); err == nil {
		capability = d.Features.MCPInject
	}
	if capability == agentwire.MCPFlags || capability == agentwire.MCPSession {
		return []agentwire.MCPServer{{
			Name:    "trebi",
			URL:     m.MCPURL(),
			Headers: map[string]string{"X-Trebi-Run-Token": token},
		}}
	}
	return []agentwire.MCPServer{{
		Name:    "trebi",
		Command: m.opts.TrebiExe,
		Args:    []string{"mcp", "serve"},
		Env:     map[string]string{"TREBI_RUN_TOKEN": token},
	}}
}

// skillResolver returns the effective skills of one scope.
type skillResolver interface {
	Resolve(ctx context.Context, rs skills.RunScope) ([]skills.Resolved, error)
}

// displayOf returns the draft without the context blocks.
func displayOf(in wire.PromptInput) string {
	if strings.TrimSpace(in.Display) != "" {
		return in.Display
	}
	return in.Text
}

// noteOnly is an input that is no message of a person, for example a reaction.
// The chat stores nothing for it.
func noteOnly(in wire.PromptInput) bool {
	return in.Text == "" && in.Note != "" && len(in.Attachments) == 0
}

func convMsg(c conversations.Message) wire.Message {
	return wire.Message{
		ID: c.ID, ConversationID: c.ConversationID, Role: c.Role,
		Connector: c.Connector, Instance: c.Instance, Room: c.Room, Thread: c.Thread, Text: c.Text,
		TurnIndex: c.TurnIndex, IdempotencyKey: c.IdempotencyKey, CreatedAt: c.CreatedAt,
		Attachments: c.Attachments, Files: c.Files,
	}
}

// Decision answers one permission request.
type Decision struct {
	Choice  string `json:"decision"` // allow_once|allow_session|deny
	Message string `json:"message,omitempty"`
}

// SessionInfo is the drawer's view of one session (plan F.2).
type SessionInfo struct {
	Harness     string    `json:"harness"`
	Model       string    `json:"model,omitempty"`
	Mode        string    `json:"mode"`
	Status      string    `json:"status"` // starting|running|waiting|idle|closed|error
	Error       string    `json:"error,omitempty"`
	Turn        int       `json:"turn"`
	Prompts     int       `json:"prompts"`
	LastMessage string    `json:"last_message,omitempty"`
	Usage       Usage     `json:"usage"`
	Live        bool      `json:"live"` // a process is attached now
	UpdatedAt   time.Time `json:"updated_at"`
}

// Info renders the SessionInfo of one record.
func (r Record) Info(live bool) SessionInfo {
	return SessionInfo{
		Harness: r.Harness, Model: r.Model, Mode: r.Mode, Status: r.Status,
		Error: r.Error, Turn: r.Turn, Prompts: r.Prompts, LastMessage: r.LastMessage,
		Usage: Usage{Input: r.TokensIn, Output: r.TokensOut, CacheRead: r.TokensCached, CostUSD: r.CostUSD},
		Live:  live, UpdatedAt: r.UpdatedAt,
	}
}

// PromptInput, PromptResult, and AskResult are the wire types re-exported
// for callers of the manager.
type (
	PromptInput  = wire.PromptInput
	PromptResult = wire.PromptResult
	AskResult    = wire.AskResult
)

// KnownHarness reports whether h names native or an agent-wire harness.
var KnownHarness = wire.KnownHarness

// Preview composes the instructions a new session in one workspace would
// start with: role, workspace, the effective context, and the memory
// render (plan F.1).
func (m *Manager) Preview(ctx context.Context, workspaceID string) (string, error) {
	eff, err := m.settings.Effective(ctx, workspaceID)
	if err != nil {
		return "", err
	}
	ws, err := m.ws.WorkspaceInfo(ctx, workspaceID)
	if err != nil {
		return "", err
	}
	mem, _ := m.memory.Render(ctx, workspaceID)
	return compose(eff.Settings, ws, mem), nil
}

// skillsFor renders the selected global skills and the skills of the
// workspace as agent-wire skills (plan A.9). A workspace skill wins over a
// selected global skill of the same name.
func (m *Manager) skillsFor(ctx context.Context, workspaceID string, names []string) []agentwire.Skill {
	var out []agentwire.Skill
	seen := map[string]bool{}
	if m.opts.Skills != nil && workspaceID != "" {
		list, err := m.opts.Skills.Resolve(ctx, skills.RunScope{WorkspaceID: workspaceID})
		if err != nil {
			m.log.Warn("resolve workspace skills", "workspace", workspaceID, "err", err)
		}
		for _, r := range list {
			if r.Used && r.Scope == skills.ScopeWorkspace {
				out = append(out, agentwire.Skill{Name: r.Name, Dir: r.Path})
				seen[r.Name] = true
			}
		}
	}
	if m.opts.SkillsDir == "" {
		return out
	}
	for _, n := range names {
		if strings.TrimSpace(n) == "" || seen[n] {
			continue
		}
		dir := filepath.Join(m.opts.SkillsDir, n)
		if fi, err := os.Stat(dir); err == nil && fi.IsDir() && !skills.ArchivedDir(dir) {
			out = append(out, agentwire.Skill{Name: n, Dir: dir})
		}
	}
	return out
}

// sendDuringTurn delivers a prompt while a turn runs. A steered prompt joins
// the current turn. A held prompt starts the next turn when this one ends.
// Neither changes the status.
func (m *Manager) sendDuringTurn(ctx context.Context, s *session, msg conversations.Message, in wire.PromptInput) (wire.PromptResult, error) {
	text, turns := s.takePrompt(in), s.unread.Turns()
	delivery, err := s.send(ctx, text, in.Attachments)
	if err != nil {
		s.appendSendError(fmt.Sprintf("could not send the prompt: %v", err))
		return wire.PromptResult{}, errors.Join(fmt.Errorf("could not send the prompt: %w", err), m.conv.MarkUndelivered(context.WithoutCancel(ctx), msg.ID))
	}
	read := false
	if delivery != agentwire.DeliveryPrompted && msg.ID != "" {
		read = s.unread.AddSent(runs.Pending{MessageID: msg.ID, Text: text, Attachments: in.Attachments, Held: delivery == agentwire.DeliveryHeld}, turns)
	}
	rec, _ := m.store.Get(ctx, s.convID)
	turn := rec.Turn
	switch delivery {
	case agentwire.DeliverySteered:
	case agentwire.DeliveryHeld:
		// Held prompts join into one continuation turn.
		turn = rec.Turn + 1
		if !s.markHeld() {
			_, _ = m.store.Update(ctx, s.convID, func(r *Record) { r.Prompts++ })
		}
	default:
		turn = rec.Prompts + 1
		_, _ = m.store.Update(ctx, s.convID, func(r *Record) { r.Prompts++ })
	}
	s.appendUserEvent(turn, msg.ID, in, delivery)
	if read {
		m.endWait(s.convID, eventRead, []string{msg.ID})
	} else if delivery != agentwire.DeliveryPrompted {
		m.publishActivity(s.convID)
	}
	s.resetIdleTimer()
	rec, _ = m.store.Get(ctx, s.convID)
	return wire.PromptResult{Message: convMsg(msg), Status: rec.Status, Delivery: string(delivery)}, nil
}

func (m *Manager) stopSession(ctx context.Context, s *session) {
	rec, err := m.store.Get(ctx, s.convID)
	s.mu.Lock()
	vendor := s.vendorID
	s.mu.Unlock()
	visorID := s.sess.ID()
	if err != nil || (vendor == "" && visorID == "") || !inTurn(rec.Status) {
		// Close first: the reader records the exit of the session.
		s.close(ctx)
		_, _ = m.store.Update(ctx, s.convID, func(r *Record) { r.Status = StatusClosed })
		return
	}
	if visorID != "" {
		// The agent continues the turn in the visor, so it keeps its token.
		s.detach(ctx)
		if err := m.store.SetVisorSeq(ctx, s.convID, s.seq); err != nil {
			m.log.Warn("save the visor seq of a conversation", "conversation_id", s.convID, "err", err)
		}
		_, _ = m.store.Update(ctx, s.convID, func(r *Record) { r.Status = StatusPaused })
	} else {
		s.pause(ctx)
		_, _ = m.store.Update(ctx, s.convID, func(r *Record) {
			r.Status = StatusPaused
			r.ActorTokenHash = ""
		})
	}
	e := Event{Type: "system", Turn: rec.Turn, At: m.now().UTC(), Text: pausedNote}
	if seq, err := m.store.AppendEvent(ctx, s.convID, &e); err == nil {
		e.Seq = seq
	}
	m.broadcast(s.convID, e)
	m.logClosed(s.convID, "restart")
}

// unreadPrompt returns the last prompt when the agent showed no work on it
// before the stop, so the resume sends it again.
func (m *Manager) unreadPrompt(ctx context.Context, convID string) string {
	last, ok, err := m.store.LastPromptEvent(ctx, convID)
	if err != nil || !ok {
		return ""
	}
	after, err := m.store.Events(ctx, convID, last.Seq, 500)
	if err != nil {
		return ""
	}
	for _, e := range after {
		switch e.Type {
		case "assistant", "tool", "permission":
			return ""
		}
	}
	if last.Prompt != "" {
		return last.Prompt
	}
	return last.Text
}

// attach follows the live visor session id of a paused conversation again,
// after the last event that the store has. The turn continues with no new
// prompt, and its reply arrives as usual.
func (m *Manager) attach(ctx context.Context, rec Record, id string, seq uint64) error {
	host, err := m.opts.Host(ctx)
	if err != nil {
		return err
	}
	vs, err := host.Session(ctx, id)
	if err != nil {
		return err
	}
	if !visor.Followable(vs.State) {
		return fmt.Errorf("visor session %s is %s", id, vs.State)
	}
	conv, err := m.conv.Get(ctx, rec.ConversationID)
	if err != nil {
		return err
	}
	eff, err := m.settings.Effective(ctx, conv.Workspace)
	if err != nil {
		return err
	}
	wsInfo, err := m.ws.WorkspaceInfo(ctx, conv.Workspace)
	if err != nil {
		return err
	}
	user, err := m.conv.LastUserMessage(ctx, rec.ConversationID)
	if err != nil {
		return err
	}
	headless := false
	s := m.newSession(conv, wsInfo.Path, eff, rec.Harness, rec.Mode, rec.VendorID, false)
	_, used, err := m.harnessEnv(ctx, rec.Harness)
	if err != nil {
		m.log.Warn("secret.redact_incomplete", "conversation_id", conv.ID, "err", err)
	}
	m.store.Bind(conv.ID, redact.New(used))
	if user != nil {
		headless = user.Connector != conversations.ChannelUI && user.Connector != conversations.ChannelCLI
		s.lastChannel, s.headless = user.Connector, headless
	}
	s.wireTurn, s.seq = rec.Turn, seq
	waiting, err := m.waiting(ctx, rec.ConversationID)
	if err != nil {
		s.cancel()
		return err
	}
	for _, p := range waiting {
		s.unread.Add(p)
	}
	sess, err := visor.Follow(ctx, host, vs, seq)
	if err != nil {
		s.cancel()
		return err
	}
	s.sess = sess
	status := StatusRunning
	for _, p := range vs.Pending {
		s.handlePermission(agentwire.Event{Type: agentwire.EventPermission, Permission: &agentwire.Permission{ID: p.ID, Tool: p.Tool}})
		status = StatusWaiting
	}
	_, _ = m.store.Update(ctx, rec.ConversationID, func(r *Record) { r.Status = status })
	m.mu.Lock()
	m.live[conv.ID] = s
	m.mu.Unlock()
	go s.pump()
	m.logStore(store.BusEvent{
		Topic: "assistant.session.started", Entity: "conversation", EntityID: conv.ID,
		Action: "started", Attrs: map[string]string{"harness": rec.Harness, "resumed": "true"},
	})
	m.log.Info("assistant attached after restart", "conversation_id", rec.ConversationID, "visor_session", id, "after", seq)
	return nil
}

const pausedNote = "Trebi restarted in the middle of this turn. The assistant continues it when Trebi starts again."

// Time limits of one paused turn at shutdown. They stay under the launchd
// ExitTimeOut (20 s).
const (
	pauseInterruptWait = 3 * time.Second
	pauseCloseWait     = 5 * time.Second
)

func inTurn(status string) bool {
	return status == StatusStarting || status == StatusRunning || status == StatusWaiting
}

func (m *Manager) resumePaused(ctx context.Context, rec Record) error {
	if m.Live(rec.ConversationID) {
		return nil
	}
	if id, seq, err := m.store.Visor(ctx, rec.ConversationID); err == nil && id != "" && m.opts.Host != nil {
		err := m.attach(ctx, rec, id, seq)
		if err == nil {
			return nil
		}
		m.log.Info("assistant session not attached", "conversation_id", rec.ConversationID, "visor_session", id, "reason", err)
		_ = m.store.SetVisor(ctx, rec.ConversationID, "", 0) // the resume below starts a new session
	}
	conv, err := m.conv.Get(ctx, rec.ConversationID)
	if err != nil {
		return err
	}
	if err := m.pass(ctx, conv.Workspace); err != nil {
		return err
	}
	eff, err := m.settings.Effective(ctx, conv.Workspace)
	if err != nil {
		return err
	}
	if eff.Disabled {
		_, _ = m.store.Update(ctx, rec.ConversationID, func(r *Record) { r.Status = StatusClosed })
		return nil
	}
	user, err := m.conv.LastUserMessage(ctx, rec.ConversationID)
	if err != nil {
		return err
	}
	in := wire.PromptInput{Text: runs.RestartPrompt}
	if user != nil {
		in.Connector, in.Instance, in.Room, in.Thread = user.Connector, user.Instance, user.Room, user.Thread
		// The original flag is not stored; only the drawer and the
		// command line have a person who answers permissions.
		in.Headless = user.Connector != conversations.ChannelUI && user.Connector != conversations.ChannelCLI
	}
	missed, ids, err := m.missed(ctx, rec.ConversationID)
	if err != nil {
		return err
	}
	if missed != "" {
		in.Text = strings.TrimSpace(in.Text + "\n\n" + missed)
	} else if p := m.unreadPrompt(ctx, rec.ConversationID); p != "" {
		in.Text = p
	}

	// A prompt in the meantime can resume the session first.
	cur, err := m.store.Get(ctx, rec.ConversationID)
	if err != nil || cur.Status != StatusPaused || m.Live(rec.ConversationID) {
		return err
	}
	s, err := m.openSession(ctx, conv, eff, in, cur)
	if err != nil {
		return err
	}
	_, _ = m.store.Update(ctx, rec.ConversationID, func(r *Record) { r.Status = StatusRunning })
	text := s.takePrompt(in)
	delivery, err := s.send(ctx, text, nil)
	if err != nil {
		s.appendSendError(fmt.Sprintf("could not continue after the restart: %v", err))
		_ = m.closeWith(ctx, rec.ConversationID, "error")
		return err
	}
	m.endWait(rec.ConversationID, eventRead, ids)
	s.resetIdleTimer()
	if delivery == agentwire.DeliveryPrompted {
		s.armStart()
	}
	m.log.Info("assistant resumed after restart", "conversation_id", rec.ConversationID)
	return nil
}

// SetWorkspaceGate wires a check that each turn in a workspace passes. Call
// it before the first session.
func (m *Manager) SetWorkspaceGate(g func(ctx context.Context, workspaceID string) error) {
	m.gate = g
}

// secretExpander expands the secret references of an env. The secrets
// service satisfies it.
type secretExpander interface {
	Expand(ctx context.Context, env map[string]string, u secrets.Use) (secrets.Expanded, error)
}

// SetSecrets wires the secret expander. Call it before the first session.
func (m *Manager) SetSecrets(x secretExpander) {
	m.mu.Lock()
	m.secrets = x
	m.mu.Unlock()
}

func (m *Manager) pass(ctx context.Context, workspaceID string) error {
	if m.gate == nil || workspaceID == "" {
		return nil
	}
	if err := m.gate(ctx, workspaceID); err != nil {
		return fmt.Errorf("%w: %w", errConflict, err)
	}
	return nil
}

// sessionItems gives the run items of a new session, for its token.
func (m *Manager) sessionItems(ctx context.Context, harness, token string) runs.RunItems {
	if m.opts.Items == nil {
		return runs.RunItems{}
	}
	items, err := m.opts.Items.ForRun(ctx, harness)
	if err != nil {
		m.log.Warn("run items", "harness", harness, "err", err)
	}
	if harness == HarnessNative {
		items.MCP = nil // one server that does not start would end a native session
	}
	for i := range items.MCP {
		items.MCP[i].Server = items.MCP[i].ServerFor(token)
	}
	return items
}

// evictForCap makes room for one session of pool. It applies keyCap to the
// sessions of key, then poolCap to the pool. It closes the idle session used
// least recently, and refuses when none is idle (plan D.5 step 2).
func (m *Manager) evictForCap(ctx context.Context, pool, key string, keyCap, poolCap int) error { //nolint:gocyclo // one scan for the two caps
	var inPool, inKey int
	var oldest, oldestOfKey string
	var oldestAt, oldestOfKeyAt time.Time
	m.mu.Lock()
	for id, s := range m.live {
		if s.pool != pool {
			continue
		}
		sameKey := key != "" && s.poolKey == key
		inPool++
		if sameKey {
			inKey++
		}
		rec, err := m.store.Get(ctx, s.convID)
		if err != nil || rec.Status != StatusIdle {
			continue
		}
		if oldest == "" || rec.UpdatedAt.Before(oldestAt) {
			oldest, oldestAt = id, rec.UpdatedAt
		}
		if sameKey && (oldestOfKey == "" || rec.UpdatedAt.Before(oldestOfKeyAt)) {
			oldestOfKey, oldestOfKeyAt = id, rec.UpdatedAt
		}
	}
	m.mu.Unlock()
	var victim string
	switch {
	case key != "" && keyCap > 0 && inKey >= keyCap:
		victim = oldestOfKey
	case inPool >= poolCap:
		victim = oldest
	default:
		return nil
	}
	if victim == "" {
		what := "assistant sessions"
		if pool != "" {
			what = "sessions in this pool"
		}
		return fmt.Errorf("%w: too many live %s", errConflict, what)
	}
	_ = m.closeWith(ctx, victim, "evicted")
	return nil
}

// harnessEnv is the env of a harness (the base env, then the variant env),
// with the secret values read, and the values that it read. It is never nil.
// A locked secret source is an error that names the source.
func (m *Manager) harnessEnv(ctx context.Context, name string) (map[string]string, map[string]secrets.Secret, error) {
	out := map[string]string{}
	cfg, err := config.Load()
	if err != nil {
		return out, nil, nil
	}
	m.mu.Lock()
	x := m.secrets
	m.mu.Unlock()
	if x == nil {
		return out, nil, nil
	}
	exp, err := x.Expand(ctx, cfg.HarnessEnv(name), secrets.Use{Actor: "assistant"})
	var le *secrets.LockedError
	if errors.As(err, &le) {
		return nil, nil, fmt.Errorf("unlock %s to start the assistant: %w", strings.Join(le.Sources, ", "), err)
	}
	if err != nil {
		return nil, nil, err
	}
	maps.Copy(out, exp.Env)
	return out, exp.Used, nil
}

func (m *Manager) fireBlock(b BlockClosed) {
	m.mu.Lock()
	hooks := make([]func(context.Context, BlockClosed), len(m.blockHooks))
	copy(hooks, m.blockHooks)
	m.mu.Unlock()
	for _, fn := range hooks {
		fn(m.ctx, b)
	}
}

// processEnded drops a process that ended by itself (exit event).
func (m *Manager) processEnded(s *session, reason string) {
	convID := s.convID
	m.mu.Lock()
	was := m.live[convID] == s
	if was {
		delete(m.live, convID)
	}
	m.mu.Unlock()
	if !was {
		return
	}
	m.store.Unbind(convID)
	_, _ = m.store.Update(context.Background(), convID, func(r *Record) { r.ActorTokenHash = "" })
	m.logClosed(convID, reason)
}
