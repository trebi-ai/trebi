package apps

import (
	"bytes"
	"cmp"
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"maps"
	"net/http"
	"net/url"
	"os"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"sync"
	"time"
	"unicode/utf8"

	"github.com/oklog/ulid/v2"
	agentwire "github.com/trebi-ai/agent-wire"
	core "github.com/trebi-ai/trebi-artifacts"

	"github.com/trebi-ai/trebi/internal/artifacts"
	"github.com/trebi-ai/trebi/internal/assistant"
	"github.com/trebi-ai/trebi/internal/assistant/wire"
	"github.com/trebi-ai/trebi/internal/conversations"
	"github.com/trebi-ai/trebi/internal/home"
	"github.com/trebi-ai/trebi/internal/store"
)

// The consumer interfaces of Chats. *assistant.Manager, *conversations.Service, *assistant.Store, and *assistant.Resolver implement them.
type (
	chatEngine interface {
		Prompt(ctx context.Context, convID string, in wire.PromptInput) (wire.PromptResult, error)
		Interrupt(ctx context.Context, convID string) error
		Answer(ctx context.Context, convID, permissionID string, d assistant.Decision) error
		Close(ctx context.Context, convID string) error
		Delete(ctx context.Context, convID string) error
		Events(ctx context.Context, convID string, afterSeq int64, limit int) ([]assistant.Event, error)
		Subscribe(convID string) (<-chan assistant.Event, func())
	}
	chatConversations interface {
		Get(ctx context.Context, id string) (*conversations.Conversation, error)
		Create(ctx context.Context, o conversations.CreateOpts) (*conversations.Conversation, error)
		GetByKey(ctx context.Context, workspaceID, key string) (*conversations.Conversation, error)
		ListByKeyPrefix(ctx context.Context, workspaceID, prefix string, o conversations.ListOpts) ([]conversations.Conversation, error)
	}
	chatPins interface {
		Create(ctx context.Context, r assistant.Record) error
		Get(ctx context.Context, convID string) (assistant.Record, error)
	}
	chatHarnesses interface {
		HarnessOptions(ctx context.Context) []assistant.HarnessOption
	}
)

// ChatOptions holds the limits of the app chats. The zero value gives the defaults.
type ChatOptions struct {
	MaxLive        int // live sessions of all apps
	PerApp         int // live sessions of one app
	SendsPerMinute int // of one viewer
	DailyTokensMax int
	// MCPURL is the MCP address of Trebi on this machine. It ends with /mcp.
	MCPURL    func() string
	Now       func() time.Time
	PingEvery time.Duration // of a stream
	PageWait  time.Duration // for the result of a page action
}

// Thread is a chat thread of an app as the owner reads it.
type Thread struct {
	ID             string    `json:"id"`
	ConversationID string    `json:"conversation_id"`
	Viewer         string    `json:"viewer"`
	ViewerName     string    `json:"viewer_name,omitempty"`
	Title          string    `json:"title"`
	Harness        string    `json:"harness"`
	Model          string    `json:"model,omitempty"`
	Effort         string    `json:"effort,omitempty"`
	Status         string    `json:"status"`
	UpdatedAt      time.Time `json:"updated_at"`
}

// Chats owns the chat threads of the apps: the calls of the page, the profile of a session, the usage, and the cleanup.
type Chats struct {
	st        *store.Store
	apps      *Service
	approvals *Approvals
	conv      chatConversations
	engine    chatEngine
	pins      chatPins
	harnesses chatHarnesses
	lim       artifacts.Limiter
	counted   sync.Map // conversation id to its last turnUsage
	opts      ChatOptions
	log       *slog.Logger

	mu       sync.Mutex // guards attached, pending, and streams
	attached map[string]pageAttach
	pending  map[string]pendingCall
	streams  map[string]map[chan core.ChatFrame]struct{} // of each conversation: the page actions of its streams
}

// pageAttach is the page that runs the page actions of a thread.
type pageAttach struct {
	AttachID, Viewer, View string
	Actions                []core.PageAction
	At                     time.Time
	artifactID, threadID   string
}

// pendingCall is a page action that waits for its result.
type pendingCall struct {
	convID string
	result chan core.ChatPageResultArgs
}

const (
	defaultChatLive      = 4
	defaultChatPerApp    = 2
	defaultSends         = 10
	defaultDailyTokens   = 1_000_000
	defaultDailyTurns    = 50
	maxChatText          = 16 << 10
	maxChatData          = 64 << 10
	maxChatInstructions  = 16 << 10
	maxThreadTitle       = 200
	maxViewerThreads     = 50
	defaultHistory       = 200
	maxHistory           = 500
	poolRetry            = 10 * time.Second
	chatPool             = "app"
	chatDay              = "2006-01-02"
	chatOwner            = "owner"
	chatAllViewers       = "*"
	msgWaitsForApproval  = "This app waits for approval in the Inbox."
	msgThreadNotOfViewer = "this thread is not yours"

	defaultPing     = 15 * time.Second
	defaultPageWait = 10 * time.Second
	// An attach with no stream stays this long: a hidden page has no stream, and it does not attach again.
	attachKeep      = 24 * time.Hour
	maxPageActions  = 32
	maxActionSchema = 8 << 10
	maxPageOutput   = 16 << 10
	maxLogDetail    = 4 << 10
)

// Errors of a page action.
var (
	ErrPageClosed  = errors.New("no page is open on this chat")
	ErrPageTimeout = errors.New("the page did not answer")
)

var actionNameRE = regexp.MustCompile(`^[a-z][a-z0-9_]{0,31}$`)

var threadRE = regexp.MustCompile(`^cth_[0-9A-Z]{26}$`)

// NewChats makes the app chats.
func NewChats(st *store.Store, apps *Service, approvals *Approvals, conv chatConversations, engine chatEngine, pins chatPins, h chatHarnesses, o ChatOptions) *Chats {
	o.MaxLive = cmp.Or(o.MaxLive, defaultChatLive)
	o.PerApp = cmp.Or(o.PerApp, defaultChatPerApp)
	o.SendsPerMinute = cmp.Or(o.SendsPerMinute, defaultSends)
	o.DailyTokensMax = cmp.Or(o.DailyTokensMax, defaultDailyTokens)
	o.PingEvery = cmp.Or(o.PingEvery, defaultPing)
	o.PageWait = cmp.Or(o.PageWait, defaultPageWait)
	if o.Now == nil {
		o.Now = time.Now
	}
	return &Chats{st: st, apps: apps, approvals: approvals, conv: conv, engine: engine, pins: pins, harnesses: h, opts: o,
		log:      slog.Default().With("source", "apps"),
		attached: map[string]pageAttach{}, pending: map[string]pendingCall{}, streams: map[string]map[chan core.ChatFrame]struct{}{}}
}

// chatCall is one call of a page: the app, its chat block, and the viewer.
type chatCall struct {
	app     App
	spec    ChatSpec
	viewer  string // owner or tailnet:<login>
	who     artifacts.AppViewer
	network bool
}

// turnUsage is the part of a turn that the usage holds already.
type turnUsage struct {
	turn   int
	tokens int64
}

// Call runs one chat method of the page p.
func (c *Chats) Call(ctx context.Context, p artifacts.AppPage, method string, args json.RawMessage) (any, error) {
	call, err := c.callOf(ctx, p)
	if err != nil {
		return nil, err
	}
	switch method {
	case core.ChatOptions:
		return c.options(ctx, call)
	case core.ChatOpen:
		return chatArgs(args, func(in core.ChatOpenArgs) (any, error) { return c.open(ctx, call, in) })
	case core.ChatSend:
		return chatArgs(args, func(in core.ChatSendArgs) (any, error) { return c.send(ctx, call, in) })
	case core.ChatThreads:
		return c.viewerThreads(ctx, call)
	case core.ChatHistory:
		return chatArgs(args, func(in core.ChatHistoryArgs) (any, error) { return c.history(ctx, call, in) })
	case core.ChatInterrupt, core.ChatClose:
		return chatArgs(args, func(in core.ChatThreadArgs) (any, error) { return struct{}{}, c.stop(ctx, call, method, in.Thread) })
	case core.ChatAnswer:
		return chatArgs(args, func(in core.ChatAnswerArgs) (any, error) { return struct{}{}, c.answer(ctx, call, in) })
	case core.ChatAttach:
		return chatArgs(args, func(in core.ChatAttachArgs) (any, error) { return c.attach(ctx, call, in) })
	case core.ChatPageResult:
		return chatArgs(args, func(in core.ChatPageResultArgs) (any, error) { return struct{}{}, c.pageResult(ctx, call, in) })
	}
	return nil, chatInvalid("method", "chat has no method %q", method)
}

// ParseThreadKey splits app:<artifact_id>:<viewer>:<thread>.
func ParseThreadKey(key string) (artifactID, viewer, thread string, ok bool) {
	rest, ok := strings.CutPrefix(key, "app:")
	artifactID, rest, found := strings.Cut(rest, ":")
	i := strings.LastIndexByte(rest, ':')
	if !ok || !found || i < 0 {
		return "", "", "", false
	}
	return artifactID, rest[:i], rest[i+1:], true
}

// chatArgs decodes the args of a method and runs it.
func chatArgs[T any](raw json.RawMessage, run func(T) (any, error)) (any, error) {
	var in T
	if err := json.Unmarshal(raw, &in); err != nil {
		return nil, chatInvalid("args", "are not valid: %v", err)
	}
	return run(in)
}

func chatInvalid(field, format string, args ...any) error {
	return &artifacts.InvalidError{Fields: []artifacts.FieldError{{Field: field, Message: fmt.Sprintf(format, args...)}}}
}

func notAllowed(msg string) error { return fmt.Errorf("%w: %s", artifacts.ErrNotAllowed, msg) }

func oneOf(v string) []string {
	if v == "" {
		return nil
	}
	return []string{v}
}

// choose gives the choice of a new thread: the pick of the page, filled from the default and then from the first values.
func choose(in core.ChatOpenArgs, o core.ChatOptionsResult) (core.ChatChoice, error) {
	pick := core.ChatChoice{Harness: in.Harness, Model: in.Model, Effort: in.Effort}
	if o.Fixed {
		if pick != (core.ChatChoice{}) {
			return pick, notAllowed("this app sets the AI of its chat")
		}
		pick = *o.Default
	}
	if len(o.Options) == 0 {
		return pick, fmt.Errorf("%w: no AI program can chat in this app", artifacts.ErrUnavailable)
	}
	def := core.ChatChoice{}
	if o.Default != nil {
		def = *o.Default
	}
	pick.Harness = cmp.Or(pick.Harness, def.Harness, o.Options[0].Harness)
	i := slices.IndexFunc(o.Options, func(x core.ChatOption) bool { return x.Harness == pick.Harness })
	if i < 0 {
		return pick, notAllowed("this AI program is not an option of the app")
	}
	opt := o.Options[i]
	if def.Harness != pick.Harness {
		def = core.ChatChoice{}
	}
	pick.Model = cmp.Or(pick.Model, def.Model, first(opt.Models))
	pick.Effort = cmp.Or(pick.Effort, def.Effort, first(opt.Efforts))
	if pick.Model != "" && !slices.Contains(opt.Models, pick.Model) || pick.Effort != "" && !slices.Contains(opt.Efforts, pick.Effort) {
		return pick, notAllowed("this choice is not an option of the app")
	}
	if opt.Status != string(assistant.HarnessReady) {
		return pick, fmt.Errorf("%w: %s is not ready on this machine", artifacts.ErrUnavailable, opt.Label)
	}
	return pick, nil
}

func first(list []string) string {
	if len(list) == 0 {
		return ""
	}
	return list[0]
}

func threadPrefix(artifactID, viewer string) string {
	return "app:" + artifactID + ":" + viewer + ":"
}

// frameOf gives the frame of an event for a page. False drops the event. Only the owner gets the input and the output of a tool, and a question. No frame has the paths or the full prompt.
func frameOf(e assistant.Event, owner bool) (core.ChatFrame, bool) {
	f := core.ChatFrame{Seq: e.Seq, Type: e.Type, Turn: e.Turn}
	if !e.At.IsZero() {
		f.At = e.At.UTC().Format(time.RFC3339)
	}
	switch {
	case e.Type == "tool" && e.Tool != nil:
		f.Tool = &core.ChatTool{ID: e.Tool.ID, Name: e.Tool.Name, Status: e.Tool.Status}
		if owner {
			f.Tool.Output, f.Tool.Input = e.Tool.Output, toolInput(e.Tool.Input)
		}
	case e.Type == "permission" && e.Perm != nil && owner:
		f.Permission = &core.ChatPermission{ID: e.Perm.ID, Tool: e.Perm.Tool, Question: e.Perm.Question, Options: []string{"allow_once", "deny"}}
	default:
		return f, fillFrame(&f, e)
	}
	return f, true
}

// fillFrame sets the fields that each viewer gets. False drops the event.
func fillFrame(f *core.ChatFrame, e assistant.Event) bool {
	switch {
	case e.Type == "user":
		f.Text = e.Text
	case e.Type == "assistant":
		f.Text, f.Delta = e.Text, e.Delta
	case e.Type == "answer" && e.Answer != nil:
		by := e.Answer.By
		if by == "user" {
			by = chatOwner
		}
		f.Answer = &core.ChatAnswered{PermissionID: e.Answer.PermissionID, Decision: e.Answer.Decision, By: by}
	case e.Type == "usage" && e.Usage != nil:
		f.Usage = &core.ChatUsage{Input: e.Usage.Input, Output: e.Usage.Output, Model: e.Usage.Model}
	case e.Type == "result" && e.Result != nil:
		f.Result = &core.ChatResult{Subtype: e.Result.Subtype, IsError: e.Result.IsError}
	case e.Type == "error" && e.Error != nil:
		f.Error = &core.ChatErrorInfo{Code: cmp.Or(e.Error.Code, e.Error.Class, "failed"), Message: e.Error.Message}
	case e.Type == "status":
		f.Status = e.Status
	default:
		return false
	}
	return true
}

// toolInput is the input of a tool as JSON. Text that is not JSON becomes a JSON string.
func toolInput(in string) json.RawMessage {
	if in == "" || json.Valid([]byte(in)) {
		return json.RawMessage(in)
	}
	out, _ := json.Marshal(in) // a string always marshals
	return out
}

// Profile is the session of a thread of an app: an empty folder, the instructions of the app, and the one tool server of the app. It gives false for another conversation.
func (c *Chats) Profile(ctx context.Context, conv *conversations.Conversation, token string) (assistant.Profile, bool, error) {
	var none assistant.Profile
	if conv.OriginChannel != conversations.ChannelApp {
		return none, false, nil
	}
	id, _, _, ok := ParseThreadKey(conv.Key)
	if !ok {
		return none, false, fmt.Errorf("app chat: bad thread key %q", conv.Key)
	}
	a, err := c.apps.Get(ctx, id)
	if err != nil {
		return none, false, err
	}
	spec := a.Manifest.Capabilities.Chat
	if spec == nil {
		return none, false, fmt.Errorf("%w: the app has no chat", assistant.ErrUnavailable)
	}
	dir := home.AppChatDir(id)
	if err := os.MkdirAll(dir, 0o700); err != nil {
		return none, false, err
	}
	text := []string{"You are the AI of the app " + a.Manifest.Title + ". Answer only about this app. You cannot change files or run commands.",
		a.Manifest.Description}
	if spec.Instructions != "" {
		f, _, err := c.apps.files.OpenFile(ctx, id, a.Version, spec.Instructions)
		if err != nil {
			return none, false, err
		}
		defer f.Close()
		body, err := io.ReadAll(io.LimitReader(f, maxChatInstructions))
		if err != nil {
			return none, false, err
		}
		text = append(text, string(body))
	}
	p := assistant.Profile{WorkingDir: dir, Instructions: strings.Join(slices.DeleteFunc(text, func(s string) bool { return s == "" }), "\n\n"),
		Only: true, Pool: chatPool, PoolKey: chatPool + ":" + id, PoolCap: c.opts.PerApp, PoolMax: c.opts.MaxLive, Headless: true}
	if cmp.Or(spec.Tools, ChatToolsNone) != ChatToolsNone {
		p.MCPServers = []agentwire.MCPServer{{Name: "app", URL: strings.TrimSuffix(c.opts.MCPURL(), "/mcp") + "/v1/apps/" + id + "/mcp",
			Headers: map[string]string{"X-Trebi-Run-Token": token}}}
		p.AllowTools = []string{"mcp__app__operations", "mcp__app__describe", "mcp__app__call"}
	}
	return p, true, nil
}

// TurnEnded adds the tokens of a turn of an app thread to the usage of its app and of its viewer. A turn with no token count adds one turn.
func (c *Chats) TurnEnded(ctx context.Context, te assistant.TurnEnd) {
	if te.Channel != conversations.ChannelApp {
		return
	}
	if err := c.addUsage(ctx, te); err != nil {
		c.log.WarnContext(ctx, "app chat usage", "conversation_id", te.ConversationID, "err", err)
	}
}

// Threads lists the threads of an app for its owner, newest activity first. A viewer keeps only the threads of that viewer id or login. Errors: artifacts.ErrNotFound, store errors.
func (c *Chats) Threads(ctx context.Context, artifactID, viewer string, o conversations.ListOpts) ([]Thread, string, error) {
	a, err := c.apps.Get(ctx, artifactID)
	if err != nil {
		return nil, "", err
	}
	o.Limit = cmp.Or(o.Limit, maxViewerThreads)
	out := []Thread{}
	for {
		list, err := c.conv.ListByKeyPrefix(ctx, a.Workspace, "app:"+artifactID+":", o)
		if err != nil {
			return nil, "", err
		}
		for _, conv := range list {
			_, id, _, _ := ParseThreadKey(conv.Key)
			login := ""
			if id != chatOwner {
				login = strings.TrimPrefix(strings.TrimPrefix(id, core.NetworkViewer("")), "person:")
			}
			if viewer != "" && viewer != id && viewer != login {
				continue
			}
			t, err := c.chatThread(ctx, conv)
			if err != nil {
				return nil, "", err
			}
			at, _ := time.Parse(time.RFC3339, t.UpdatedAt) // chatThread formats it
			out = append(out, Thread{ID: t.Thread, ConversationID: conv.ID, Viewer: id, ViewerName: login, Title: t.Title,
				Harness: t.Harness, Model: t.Model, Effort: t.Effort, Status: t.Status, UpdatedAt: at})
			if len(out) == o.Limit {
				return out, conv.ID, nil
			}
		}
		if len(list) < o.Limit {
			return out, "", nil
		}
		o.Cursor = list[len(list)-1].ID
	}
}

// Delete deletes one thread of an app. Errors: artifacts.ErrNotFound, store errors.
func (c *Chats) Delete(ctx context.Context, artifactID, thread string) error {
	ids, err := c.conversationIDs(ctx, artifactID)
	if err != nil {
		return err
	}
	for id, key := range ids {
		if strings.HasSuffix(key, ":"+thread) {
			return c.engine.Delete(ctx, id)
		}
	}
	return artifacts.ErrNotFound
}

// Forget deletes the threads and the usage of an app that goes.
func (c *Chats) Forget(ctx context.Context, artifactID string) error {
	ids, err := c.conversationIDs(ctx, artifactID)
	if err != nil {
		return err
	}
	for id := range ids {
		if err := c.engine.Delete(ctx, id); err != nil {
			return err
		}
	}
	return c.st.WithTx(ctx, func(tx *sql.Tx) error {
		_, err := tx.ExecContext(ctx, `DELETE FROM app_chat_usage WHERE artifact_id=?`, artifactID)
		return err
	})
}

// ServeStream sends the frames of one thread as server-sent events: the stored ones after the query value after, then the live ones. It ends with the request.
func (c *Chats) ServeStream(w http.ResponseWriter, r *http.Request, p artifacts.AppPage) {
	ctx := r.Context()
	thread, after, bad := streamQuery(r.URL.Query())
	if bad != "" {
		writeErrorBody(w, http.StatusBadRequest, "validation", bad)
		return
	}
	call, err := c.callOf(ctx, p)
	var conv *conversations.Conversation
	if err == nil {
		conv, err = c.thread(ctx, call, thread)
	}
	if err != nil {
		writeStreamError(w, err)
		return
	}
	// Subscribe before the replay, so that no event is lost.
	events, cancel := c.engine.Subscribe(conv.ID)
	defer cancel()
	actions := c.join(conv.ID)
	defer c.leave(conv.ID, actions)

	h := w.Header()
	h.Set("Content-Type", "text/event-stream")
	h.Set("Cache-Control", "no-store")
	h.Set("X-Content-Type-Options", "nosniff")
	s := &chatStream{w: w, rc: http.NewResponseController(w), engine: c.engine, convID: conv.ID, owner: !call.network, last: after,
		label: func(e assistant.Event, f *core.ChatFrame) { c.label(ctx, call.app.ArtifactID, conv.ID, e, f) }}
	if s.write(": open\n\n") != nil || s.replay(ctx) != nil {
		return
	}
	if s.settle(ctx, events) != nil {
		return
	}
	// A person can take the approval back while the stream is open. The page then connects again and gets the reason.
	c.follow(ctx, s, events, actions, func() error {
		_, err := c.callOf(ctx, p)
		return err
	})
}

// PageActions gives the actions and the view of the open page of a thread. With no open page it gives none.
func (c *Chats) PageActions(convID string) ([]core.PageAction, string) {
	c.mu.Lock()
	defer c.mu.Unlock()
	a, ok := c.attached[convID]
	if !ok || c.streams[convID] == nil {
		return nil, ""
	}
	return a.Actions, a.View
}

// PageCall runs one page action on the page of a thread and waits for its result. Errors: ErrPageClosed, ErrPageTimeout, *artifacts.InvalidError.
func (c *Chats) PageCall(ctx context.Context, convID, name string, input json.RawMessage) (core.ChatPageResultArgs, error) {
	start := time.Now()
	id, result := "pcl_"+ulid.Make().String(), make(chan core.ChatPageResultArgs, 1)
	a, err := c.startPageCall(convID, id, name, input, result)
	if a.AttachID == "" {
		return core.ChatPageResultArgs{}, err
	}
	var out core.ChatPageResultArgs
	if err == nil {
		wait := time.NewTimer(c.opts.PageWait)
		defer wait.Stop()
		select {
		case out = <-result:
		case <-wait.C:
			err = ErrPageTimeout
		case <-ctx.Done():
			err = ctx.Err()
		}
		c.mu.Lock()
		delete(c.pending, id)
		c.mu.Unlock()
	}
	c.logPageCall(ctx, a, name, input, out, err, time.Since(start))
	return out, err
}

// view is the chat of an app as its owner reads it: the description, and the use of today.
func (c *Chats) view(ctx context.Context, artifactID string, spec ChatSpec) (*ChatView, error) {
	used, _, err := c.usage(ctx, artifactID, chatAllViewers, c.opts.Now().UTC())
	if err != nil {
		return nil, err
	}
	ids, err := c.conversationIDs(ctx, artifactID)
	if err != nil {
		return nil, err
	}
	return &ChatView{Options: append([]ChatOptionSpec{}, spec.Options...), Agent: spec.Agent, Tools: cmp.Or(spec.Tools, ChatToolsNone),
		Network: spec.Network, DailyTokens: c.dailyTokens(spec), UsedToday: int64(used), Threads: len(ids)}, nil
}

// dailyTokens is the daily token cap of an app on this machine.
func (c *Chats) dailyTokens(spec ChatSpec) int {
	if n := spec.DailyTokens; n != nil {
		return min(*n, c.opts.DailyTokensMax)
	}
	return c.opts.DailyTokensMax
}

// callOf loads the app of the page p, and checks that the viewer can chat in it.
func (c *Chats) callOf(ctx context.Context, p artifacts.AppPage) (chatCall, error) {
	a, err := c.apps.Get(ctx, p.ArtifactID)
	if err != nil {
		return chatCall{}, err
	}
	spec := a.Manifest.Capabilities.Chat
	if spec == nil {
		return chatCall{}, &artifacts.NotDeclaredError{Capability: string(core.CapChat)}
	}
	call := chatCall{app: a, spec: *spec, viewer: cmp.Or(p.Viewer.ID(), chatOwner), who: p.Viewer, network: p.Viewer.Network()}
	return call, c.allowed(ctx, call)
}

// allowed checks the approval of the chat, and then the rule of the private network.
func (c *Chats) allowed(ctx context.Context, call chatCall) error {
	switch err := c.approvals.ChatAllowed(ctx, call.app.ArtifactID, false); {
	case errors.Is(err, ErrNeedsApproval):
		return fmt.Errorf("%w: %s", artifacts.ErrPendingAccess, msgWaitsForApproval)
	case errors.Is(err, ErrApprovalDenied):
		return notAllowed(err.Error())
	case err != nil:
		return err
	}
	if !call.network {
		return nil
	}
	err := ErrNeedsApproval
	if call.spec.Network {
		err = c.approvals.ChatAllowed(ctx, call.app.ArtifactID, true)
	}
	if errors.Is(err, ErrNeedsApproval) || errors.Is(err, ErrApprovalDenied) {
		return notAllowed("the owner did not allow chat from the private network")
	}
	return err
}

// options are the choices of this machine: the options of the description, or the one choice of its agent.
func (c *Chats) options(ctx context.Context, call chatCall) (core.ChatOptionsResult, error) {
	out := core.ChatOptionsResult{Options: []core.ChatOption{}, Default: call.spec.Default, Tools: string(cmp.Or(call.spec.Tools, ChatToolsNone))}
	if call.network && out.Tools == string(ChatToolsChange) {
		out.Tools = string(ChatToolsRead)
	}
	specs := call.spec.Options
	if call.spec.Agent != "" {
		choice, err := c.approvals.agentChoice(ctx, call.app.Workspace, call.spec.Agent)
		if err != nil {
			return out, err
		}
		out.Fixed, out.Default = true, &choice
		specs = []ChatOptionSpec{{Harness: choice.Harness, Models: oneOf(choice.Model), Efforts: oneOf(choice.Effort)}}
	}
	status := map[string]assistant.HarnessOption{}
	for _, h := range c.harnesses.HarnessOptions(ctx) {
		status[h.Name] = h
	}
	for _, o := range specs {
		base := wire.BaseHarness(o.Harness)
		if base == string(agentwire.Codex) {
			continue
		}
		h, ok := status[o.Harness]
		opt := core.ChatOption{Harness: o.Harness, Label: cmp.Or(h.Label, chatLabel(o.Harness)), Status: string(h.Status),
			Models: append([]string{}, o.Models...), Efforts: append([]string{}, o.Efforts...)}
		switch {
		case !agentwire.SupportsOnly(agentwire.Harness(base)):
			opt.Status = string(assistant.HarnessUnsupported)
		case !ok:
			opt.Status = string(assistant.HarnessNotInstalled)
		}
		out.Options = append(out.Options, opt)
	}
	return out, nil
}

// thread loads a thread of the viewer of the call.
func (c *Chats) thread(ctx context.Context, call chatCall, id string) (*conversations.Conversation, error) {
	if !threadRE.MatchString(id) {
		return nil, notAllowed(msgThreadNotOfViewer)
	}
	conv, err := c.conv.GetByKey(ctx, call.app.Workspace, threadPrefix(call.app.ArtifactID, call.viewer)+id)
	if errors.Is(err, conversations.ErrNotFound) {
		return nil, notAllowed(msgThreadNotOfViewer)
	}
	return conv, err
}

// open makes a thread with a pinned choice, or loads a thread of the viewer.
func (c *Chats) open(ctx context.Context, call chatCall, in core.ChatOpenArgs) (core.ChatThread, error) {
	if in.Thread != "" {
		conv, err := c.thread(ctx, call, in.Thread)
		if err != nil {
			return core.ChatThread{}, err
		}
		return c.chatThread(ctx, *conv)
	}
	if utf8.RuneCountInString(in.Title) > maxThreadTitle {
		return core.ChatThread{}, chatInvalid("title", "must be at most %d characters", maxThreadTitle)
	}
	options, err := c.options(ctx, call)
	if err != nil {
		return core.ChatThread{}, err
	}
	pick, err := choose(in, options)
	if err != nil {
		return core.ChatThread{}, err
	}
	conv, err := c.conv.Create(ctx, conversations.CreateOpts{Workspace: call.app.Workspace, Title: in.Title,
		OriginChannel: conversations.ChannelApp, Key: threadPrefix(call.app.ArtifactID, call.viewer) + "cth_" + ulid.Make().String()})
	if err != nil {
		return core.ChatThread{}, err
	}
	err = c.pins.Create(ctx, assistant.Record{ConversationID: conv.ID, WorkspaceID: conv.Workspace,
		Harness: pick.Harness, Model: pick.Model, Effort: pick.Effort, Mode: assistant.ModeAsk, Status: assistant.StatusClosed})
	if err != nil {
		return core.ChatThread{}, err
	}
	return c.chatThread(ctx, *conv)
}

// chatThread is the thread of a conversation as the page reads it. A thread with no live session is idle.
func (c *Chats) chatThread(ctx context.Context, conv conversations.Conversation) (core.ChatThread, error) {
	rec, err := c.pins.Get(ctx, conv.ID)
	if err != nil && !errors.Is(err, assistant.ErrNoSession) {
		return core.ChatThread{}, err
	}
	if rec.Status == "" || rec.Status == assistant.StatusClosed {
		rec.Status = assistant.StatusIdle
	}
	at := conv.UpdatedAt
	if conv.LastActivityAt != nil {
		at = *conv.LastActivityAt
	}
	return core.ChatThread{Thread: conv.Key[strings.LastIndexByte(conv.Key, ':')+1:], Title: conv.Title, Harness: rec.Harness,
		Model: rec.Model, Effort: rec.Effort, Status: rec.Status, UpdatedAt: at.UTC().Format(time.RFC3339)}, nil
}

func (c *Chats) viewerThreads(ctx context.Context, call chatCall) (core.ChatThreadsResult, error) {
	out := core.ChatThreadsResult{Threads: []core.ChatThread{}}
	prefix := threadPrefix(call.app.ArtifactID, call.viewer)
	list, err := c.conv.ListByKeyPrefix(ctx, call.app.Workspace, prefix, conversations.ListOpts{Limit: maxViewerThreads})
	if err != nil {
		return out, err
	}
	for _, conv := range list {
		// A login with a colon can start with this prefix.
		if !threadRE.MatchString(strings.TrimPrefix(conv.Key, prefix)) {
			continue
		}
		t, err := c.chatThread(ctx, conv)
		if err != nil {
			return out, err
		}
		out.Threads = append(out.Threads, t)
	}
	return out, nil
}

func (c *Chats) send(ctx context.Context, call chatCall, in core.ChatSendArgs) (core.ChatSendResult, error) {
	var out core.ChatSendResult
	conv, err := c.thread(ctx, call, in.Thread)
	if err != nil {
		return out, err
	}
	switch {
	case in.Text == "":
		return out, chatInvalid("text", "is required")
	case len(in.Text) > maxChatText:
		return out, fmt.Errorf("%w: the text is at most 16 KiB", artifacts.ErrTooLarge)
	case len(in.Data) > maxChatData:
		return out, fmt.Errorf("%w: the data is at most 64 KiB", artifacts.ErrTooLarge)
	}
	if err := c.lim.Allow(call.app.ArtifactID+"|"+call.viewer, c.opts.SendsPerMinute, time.Minute); err != nil {
		return out, err
	}
	if err := c.underCap(ctx, call); err != nil {
		return out, err
	}
	text := in.Text
	if len(in.Data) > 0 {
		var data bytes.Buffer
		if err := json.Compact(&data, in.Data); err != nil {
			return out, chatInvalid("data", "is not valid JSON")
		}
		text += "\n\nData from the page:\n```json\n" + data.String() + "\n```"
	}
	if call.network {
		login := cmp.Or(call.who.Login, "a phone")
		text += fmt.Sprintf("\n\nFrom %s (%s) on the private network", cmp.Or(call.who.Name, call.who.Person, login), login)
	}
	res, err := c.engine.Prompt(ctx, conv.ID, wire.PromptInput{Text: text, Display: in.Text, Connector: conversations.ChannelApp,
		Room: call.app.ArtifactID, IdempotencyKey: in.IdempotencyKey, Headless: true, NoJournal: true})
	switch {
	case errors.Is(err, assistant.ErrConflict):
		return out, &artifacts.RateLimitError{RetryAfter: poolRetry}
	case errors.Is(err, assistant.ErrForbidden), errors.Is(err, assistant.ErrUnavailable):
		return out, fmt.Errorf("%w: %w", artifacts.ErrUnavailable, err)
	case err != nil:
		return out, err
	}
	rec, err := c.pins.Get(ctx, conv.ID)
	if err != nil {
		return out, err
	}
	out.Turn, out.Delivery = rec.Prompts, res.Delivery
	return out, nil
}

// underCap refuses a send after the daily tokens of the app or of a viewer of the private network, or after the daily turns with no token count.
func (c *Chats) underCap(ctx context.Context, call chatCall) error {
	limit := c.dailyTokens(call.spec)
	now := c.opts.Now().UTC()
	full := &artifacts.RateLimitError{RetryAfter: now.Truncate(24 * time.Hour).Add(24 * time.Hour).Sub(now)}
	tokens, turns, err := c.usage(ctx, call.app.ArtifactID, chatAllViewers, now)
	if err != nil {
		return err
	}
	if tokens >= limit || turns >= cmp.Or(call.spec.DailyTurns, defaultDailyTurns) {
		return full
	}
	if !call.network {
		return nil
	}
	tokens, _, err = c.usage(ctx, call.app.ArtifactID, call.viewer, now)
	if err == nil && tokens >= max(limit/4, 1) {
		return full
	}
	return err
}

func (c *Chats) usage(ctx context.Context, artifactID, viewer string, now time.Time) (tokens, turns int, err error) {
	err = c.st.DB().QueryRowContext(ctx, `SELECT tokens, turns FROM app_chat_usage WHERE artifact_id=? AND viewer=? AND day=?`,
		artifactID, viewer, now.Format(chatDay)).Scan(&tokens, &turns)
	if errors.Is(err, sql.ErrNoRows) {
		err = nil
	}
	return tokens, turns, err
}

// stop interrupts the turn of a thread, or closes its session. A thread with no turn is done already.
func (c *Chats) stop(ctx context.Context, call chatCall, method, thread string) error {
	conv, err := c.thread(ctx, call, thread)
	if err != nil {
		return err
	}
	if method == core.ChatClose {
		return c.engine.Close(ctx, conv.ID)
	}
	err = c.engine.Interrupt(ctx, conv.ID)
	if errors.Is(err, assistant.ErrNoLive) || errors.Is(err, assistant.ErrConflict) {
		return nil
	}
	return err
}

func (c *Chats) answer(ctx context.Context, call chatCall, in core.ChatAnswerArgs) error {
	if call.network {
		return notAllowed("only the owner can answer")
	}
	conv, err := c.thread(ctx, call, in.Thread)
	if err != nil {
		return err
	}
	if in.Decision != "allow_once" && in.Decision != "deny" {
		return chatInvalid("decision", "must be allow_once or deny")
	}
	err = c.engine.Answer(ctx, conv.ID, in.PermissionID, assistant.Decision{Choice: in.Decision})
	if errors.Is(err, assistant.ErrNoLive) || errors.Is(err, assistant.ErrPermissionUnknown) {
		return chatInvalid("permission_id", "nothing waits for this answer")
	}
	return err
}

func (c *Chats) history(ctx context.Context, call chatCall, in core.ChatHistoryArgs) (core.ChatHistoryResult, error) {
	out := core.ChatHistoryResult{Frames: []core.ChatFrame{}, Next: in.After}
	conv, err := c.thread(ctx, call, in.Thread)
	if err != nil {
		return out, err
	}
	if in.Limit < 0 || in.Limit > maxHistory {
		return out, chatInvalid("limit", "must be 1 to %d", maxHistory)
	}
	events, err := c.engine.Events(ctx, conv.ID, in.After, cmp.Or(in.Limit, defaultHistory))
	if err != nil {
		return out, err
	}
	for _, e := range events {
		out.Next = e.Seq
		if f, ok := frameOf(e, !call.network); ok {
			c.label(ctx, call.app.ArtifactID, conv.ID, e, &f)
			out.Frames = append(out.Frames, f)
		}
	}
	return out, nil
}

// streamQuery reads the query of a stream. bad says which value is wrong.
func streamQuery(q url.Values) (thread string, after int64, bad string) {
	thread = q.Get("thread")
	if !threadRE.MatchString(thread) {
		return thread, 0, "thread: is not a thread id"
	}
	if s := q.Get("after"); s != "" {
		n, err := strconv.ParseInt(s, 10, 64)
		if err != nil || n < 0 {
			return thread, 0, "after: must be a number"
		}
		after = n
	}
	return thread, after, ""
}

func writeStreamError(w http.ResponseWriter, err error) {
	var undeclared *artifacts.NotDeclaredError
	switch {
	case errors.Is(err, artifacts.ErrNotFound):
		writeErrorBody(w, http.StatusNotFound, "not_found", err.Error())
	case errors.As(err, &undeclared):
		writeErrorBody(w, http.StatusForbidden, "not_declared", err.Error())
	case errors.Is(err, artifacts.ErrPendingAccess):
		writeErrorBody(w, http.StatusForbidden, "pending_access", msgWaitsForApproval)
	case errors.Is(err, artifacts.ErrNotAllowed):
		writeErrorBody(w, http.StatusForbidden, "not_allowed", err.Error())
	default:
		writeErrorBody(w, http.StatusInternalServerError, "internal", err.Error())
	}
}

// chatStream is one open stream. last is the seq of the newest stored event that it passed.
type chatStream struct {
	w      http.ResponseWriter
	rc     *http.ResponseController
	engine chatEngine
	convID string
	owner  bool
	last   int64
	label  func(assistant.Event, *core.ChatFrame)
}

func (s *chatStream) write(text string) error {
	_ = s.rc.SetWriteDeadline(time.Now().Add(liveWriteWait)) // the write reports a dead connection
	if _, err := io.WriteString(s.w, text); err != nil {
		return err
	}
	return s.rc.Flush()
}

func (s *chatStream) frame(f core.ChatFrame) error {
	raw, err := json.Marshal(f)
	if err != nil {
		return err
	}
	return s.write("event: chat\ndata: " + string(raw) + "\n\n")
}

func (s *chatStream) send(e assistant.Event) error {
	if f, ok := frameOf(e, s.owner); ok {
		s.label(e, &f)
		return s.frame(f)
	}
	return nil
}

// replay sends the stored events after last.
func (s *chatStream) replay(ctx context.Context) error {
	for {
		events, err := s.engine.Events(ctx, s.convID, s.last, maxHistory)
		if err != nil || len(events) == 0 {
			return err
		}
		for _, e := range events {
			s.last = e.Seq
			if err := s.send(e); err != nil {
				return err
			}
		}
	}
}

// live sends one event of the subscription. A stored event goes one time, and a gap before it reads the store.
func (s *chatStream) live(ctx context.Context, e assistant.Event) error {
	switch {
	case e.Seq == 0:
		return s.send(e)
	case e.Seq <= s.last:
		return nil
	case e.Seq > s.last+1:
		return s.replay(ctx)
	}
	s.last = e.Seq
	return s.send(e)
}

// settle sends the events that came during the replay. A delta is in a stored block of the replay when such a block follows it.
func (s *chatStream) settle(ctx context.Context, events <-chan assistant.Event) error {
	var queued []assistant.Event
	from := 0
	for len(events) > 0 {
		e := <-events
		queued = append(queued, e)
		if e.Seq > 0 && e.Seq <= s.last {
			from = len(queued)
		}
	}
	for _, e := range queued[from:] {
		if err := s.live(ctx, e); err != nil {
			return err
		}
	}
	return nil
}

// follow writes the live frames of a stream until ctx ends, a write fails, or allowed gives an error.
func (c *Chats) follow(ctx context.Context, s *chatStream, events <-chan assistant.Event, actions <-chan core.ChatFrame, allowed func() error) {
	ping := time.NewTicker(c.opts.PingEvery)
	defer ping.Stop()
	var err error
	for err == nil {
		select {
		case <-ctx.Done():
			return
		case e := <-events:
			if e.Seq > 0 { // not for each delta
				err = allowed()
			}
			if err == nil {
				err = s.live(ctx, e)
			}
		case f := <-actions:
			if err = allowed(); err == nil {
				err = s.frame(f)
			}
		case <-ping.C:
			// A slow stream drops events. The replay gets a last one that no other event follows.
			if err = allowed(); err != nil {
				return
			}
			if err = s.replay(ctx); err == nil {
				err = s.write(": ping\n\n")
			}
		}
	}
}

// join adds a stream of a conversation. The channel gets its page actions.
func (c *Chats) join(convID string) chan core.ChatFrame {
	ch := make(chan core.ChatFrame, 16)
	c.mu.Lock()
	defer c.mu.Unlock()
	if c.streams[convID] == nil {
		c.streams[convID] = map[chan core.ChatFrame]struct{}{}
	}
	c.streams[convID][ch] = struct{}{}
	return ch
}

func (c *Chats) leave(convID string, ch chan core.ChatFrame) {
	c.mu.Lock()
	defer c.mu.Unlock()
	delete(c.streams[convID], ch)
	if len(c.streams[convID]) == 0 {
		delete(c.streams, convID)
	}
}

// attach makes the page of the call the one that runs the page actions of a thread. The last attach wins.
func (c *Chats) attach(ctx context.Context, call chatCall, in core.ChatAttachArgs) (core.ChatAttachResult, error) {
	var out core.ChatAttachResult
	conv, err := c.thread(ctx, call, in.Thread)
	if err != nil {
		return out, err
	}
	if len(in.Actions) > maxPageActions {
		return out, chatInvalid("actions", "are at most %d", maxPageActions)
	}
	names := map[string]bool{}
	for _, a := range in.Actions {
		var schema map[string]any
		switch {
		case !actionNameRE.MatchString(a.Name) || names[a.Name]:
			return out, chatInvalid("actions", "have a bad or a repeated name %q", a.Name)
		case a.Title == "":
			return out, chatInvalid("actions", "%s has no title", a.Name)
		case len(a.Input) > maxActionSchema:
			return out, fmt.Errorf("%w: the input of %s is at most 8 KiB", artifacts.ErrTooLarge, a.Name)
		case len(a.Input) > 0 && json.Unmarshal(a.Input, &schema) != nil:
			return out, chatInvalid("actions", "%s has an input that is not a schema", a.Name)
		}
		names[a.Name] = true
	}
	out.AttachID = "pat_" + ulid.Make().String()
	now := c.opts.Now()
	c.mu.Lock()
	defer c.mu.Unlock()
	maps.DeleteFunc(c.attached, func(id string, a pageAttach) bool { return c.streams[id] == nil && now.Sub(a.At) > attachKeep })
	c.attached[conv.ID] = pageAttach{AttachID: out.AttachID, Viewer: call.viewer, View: in.View, Actions: in.Actions, At: now,
		artifactID: call.app.ArtifactID, threadID: in.Thread}
	return out, nil
}

// pageResult gives the result of a page action to the call that waits for it. A result of an ended call does nothing.
func (c *Chats) pageResult(ctx context.Context, call chatCall, in core.ChatPageResultArgs) error {
	conv, err := c.thread(ctx, call, in.Thread)
	if err != nil {
		return err
	}
	if len(in.Output) > maxPageOutput {
		return fmt.Errorf("%w: the output is at most 16 KiB", artifacts.ErrTooLarge)
	}
	c.mu.Lock()
	defer c.mu.Unlock()
	if p, ok := c.pending[in.CallID]; ok && p.convID == conv.ID {
		delete(c.pending, in.CallID)
		p.result <- in // one send for each call, into a buffer of one
	}
	return nil
}

// startPageCall sends the page_action frame to the streams of a thread. With no attach, the result is zero.
func (c *Chats) startPageCall(convID, id, name string, input json.RawMessage, result chan core.ChatPageResultArgs) (pageAttach, error) {
	c.mu.Lock()
	defer c.mu.Unlock()
	a, ok := c.attached[convID]
	switch {
	case !ok || c.streams[convID] == nil:
		return a, ErrPageClosed
	case !slices.ContainsFunc(a.Actions, func(x core.PageAction) bool { return x.Name == name }):
		return a, chatInvalid("name", "the page has no action %q", name)
	}
	c.pending[id] = pendingCall{convID: convID, result: result}
	f := core.ChatFrame{Type: "page_action", At: c.opts.Now().UTC().Format(time.RFC3339),
		PageCall: &core.PageCall{CallID: id, AttachID: a.AttachID, Name: name, Input: input}}
	for ch := range c.streams[convID] {
		select {
		case ch <- f:
		default: // a stream that reads nothing gives a timeout
		}
	}
	return a, nil
}

// logPageCall writes the page_action.call line. It holds the names and the size of the input. The values go in only with detailed logs.
func (c *Chats) logPageCall(ctx context.Context, a pageAttach, name string, input json.RawMessage, out core.ChatPageResultArgs, err error, took time.Duration) {
	var values map[string]json.RawMessage
	_ = json.Unmarshal(input, &values) // an input that is not an object has no names
	x := LogLine{Level: LogInfo, Event: "page_action.call", Msg: name, Op: "page." + name, Trace: TraceFrom(ctx), Thread: a.threadID,
		Viewer: a.Viewer, Status: "ok", MS: took.Milliseconds(),
		Fields: map[string]any{"input_keys": slices.Sorted(maps.Keys(values)), "input_bytes": len(input)}}
	switch {
	case err != nil:
		x.Level, x.Status, x.Err = LogWarn, "failed", err.Error()
	case !out.OK:
		x.Level, x.Status = LogWarn, "failed"
	}
	if c.apps.applog.Detailed(ctx, a.artifactID) {
		x.Fields["input"], x.Fields["output"] = cutText(string(input), maxLogDetail), cutText(string(out.Output), maxLogDetail)
		x.Err = cmp.Or(x.Err, out.Error)
	}
	c.apps.writeTrebi(ctx, a.artifactID, x)
}

func (c *Chats) addUsage(ctx context.Context, te assistant.TurnEnd) error {
	conv, err := c.conv.Get(ctx, te.ConversationID)
	if err != nil {
		return err
	}
	id, viewer, _, ok := ParseThreadKey(conv.Key)
	if !ok {
		return nil
	}
	tokens, err := c.turnTokens(ctx, conv.ID, te.Turn)
	if err != nil {
		return err
	}
	// The exit of a session ends its last turn a second time. Add only what is new.
	turns := 0
	prev, _ := c.counted.Swap(conv.ID, turnUsage{te.Turn, tokens})
	switch p, _ := prev.(turnUsage); {
	case p.turn == te.Turn && tokens == p.tokens:
		return nil
	case p.turn == te.Turn:
		tokens -= p.tokens
	case tokens == 0:
		turns = 1
	}
	now := c.opts.Now().UTC()
	return c.st.WithTx(ctx, func(tx *sql.Tx) error {
		if _, err := tx.ExecContext(ctx, `DELETE FROM app_chat_usage WHERE day<?`, now.AddDate(0, 0, -7).Format(chatDay)); err != nil {
			return err
		}
		for _, v := range []string{chatAllViewers, viewer} {
			if _, err := tx.ExecContext(ctx, `INSERT INTO app_chat_usage (artifact_id, viewer, day, tokens, turns) VALUES (?,?,?,?,?)
ON CONFLICT (artifact_id, viewer, day) DO UPDATE SET tokens=tokens+excluded.tokens, turns=turns+excluded.turns`,
				id, v, now.Format(chatDay), tokens, turns); err != nil {
				return err
			}
		}
		return nil
	})
}

// turnTokens sums the tokens of the usage events of a turn.
func (c *Chats) turnTokens(ctx context.Context, convID string, turn int) (tokens int64, err error) {
	for after := int64(0); ; {
		events, err := c.engine.Events(ctx, convID, after, maxHistory)
		if err != nil || len(events) == 0 {
			return tokens, err
		}
		for _, e := range events {
			after = e.Seq
			if e.Turn == turn && e.Usage != nil {
				tokens += e.Usage.Input + e.Usage.Output + e.Usage.CacheCreation
			}
		}
	}
}

// conversationIDs maps each thread conversation of an app to its key. The row of a removed app is gone, so it reads all workspaces.
func (c *Chats) conversationIDs(ctx context.Context, artifactID string) (map[string]string, error) {
	prefix := "app:" + artifactID + ":"
	rows, err := c.st.DB().QueryContext(ctx, `SELECT id, key FROM conversations WHERE origin_channel=? AND substr(key,1,?)=?`,
		conversations.ChannelApp, len(prefix), prefix)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := map[string]string{}
	for rows.Next() {
		var id, key string
		if err := rows.Scan(&id, &key); err != nil {
			return nil, err
		}
		out[id] = key
	}
	return out, rows.Err()
}
