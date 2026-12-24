package protocol

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/google/jsonschema-go/jsonschema"
)

// Conformance timeouts of Part H.
const (
	checkInitWait     = 10 * time.Second
	checkPingWait     = 1 * time.Second
	checkShutdownWait = 5 * time.Second
	checkLoginWait    = 15 * time.Second
	checkEchoWait     = 5 * time.Second
	checkPoll         = 20 * time.Millisecond
)

// Check statuses.
const (
	CheckPass = "pass"
	CheckFail = "fail"
	CheckSkip = "skip"
	CheckWarn = "warn"
)

// CheckResult is one row of a conformance run.
type CheckResult struct {
	Check   string `json:"check"`
	Status  string `json:"status"`
	Message string `json:"message,omitempty"`
}

// Caller sends requests to an adapter. *Conn implements it, and so can the
// live session of the daemon.
type Caller interface {
	Call(ctx context.Context, method string, params, result any) error
}

// Checker runs the conformance checks of Part H against one adapter. The
// manifest fields are copied in, so this package stays a leaf.
type Checker struct {
	// Features are the manifest channel.features the adapter must deliver.
	Features []string
	// EventTypes are the manifest events.types. An event of another type
	// fails.
	EventTypes []string
	// Schemas validate the data of an event, by event type.
	Schemas map[string]*jsonschema.Resolved
	// Methods are the adapter login methods of the manifest: the
	// setup.login entries with no input. auth/methods must answer the same
	// ids and types.
	Methods []LoginMethod
	// Limits are the manifest channel.limits. The adapter must not promise
	// more.
	Limits Limits
	// Room is a test room the operator names; with it, the checker sends.
	Room string
	// Init is the initialize result of a live session. With Init, the
	// checker does not call initialize, initialized, or shutdown.
	Init *InitializeResult
	// SkipLogin skips auth/begin on a live instance that is logged in.
	SkipLogin bool
	// Sandbox marks an adapter that runs over a fake service. The checker
	// then logs in, writes to the first room, and waits for the self event
	// of each send.
	Sandbox bool
	// EmptyState marks a start on an empty TREBI_STATE_DIR.
	EmptyState bool
	// Dirs are the state and cache folders of an owned adapter. An
	// attachments.in path must be inside one of them. Empty skips the check.
	Dirs []string
	// Watch is the manifest events.subscriptions. Nil skips the
	// subscriptions check.
	Watch *WatchSpec
	// Hooks plays the cloud for an owned adapter. Nil skips the webhooks
	// check.
	Hooks HookSink
	// SecretsFolder is a folder of a test vault. With it, the secrets check
	// runs set, update, and delete in that folder. Empty skips them.
	SecretsFolder string

	mu       sync.Mutex
	events   []Event
	bad      []string
	badLines []string
	stderr   []byte   // the start of the adapter stderr, for the leak check
	values   []string // resolved values that the leak check looks for
	statuses []Status
	done     map[string]AuthDoneParams
	sent     sentMessage
}

// WatchSpec is the part of events.subscriptions that the checker uses.
type WatchSpec struct {
	Modes  []string
	Fields []WatchField
}

// WatchField is one field of the watch form.
type WatchField struct {
	Name     string
	Dynamic  bool
	Multiple bool
	Required bool
	Default  string
	Choices  []string
}

// HookSink is a local hook that records what the platform posts.
type HookSink interface {
	Hook() Webhook
	Deliveries() []WebhookRequest
}

// checkSubscription is the id of the subscription the checker syncs.
const checkSubscription = "sub_conformance"

// sentMessage is the send of the "send once" check.
type sentMessage struct{ id, key string }

// Notify collects the events, statuses, and login results an owned adapter
// emits. Pass it to NewConn.
func (c *Checker) Notify(method string, params json.RawMessage) {
	c.mu.Lock()
	defer c.mu.Unlock()
	switch method {
	case MethodEvent:
		var e Event
		if err := json.Unmarshal(params, &e); err != nil {
			c.bad = append(c.bad, "event does not decode: "+err.Error())
			return
		}
		c.events = append(c.events, e)
	case MethodStatus:
		var st Status
		if err := json.Unmarshal(params, &st); err != nil {
			c.bad = append(c.bad, "status does not decode: "+err.Error())
			return
		}
		c.statuses = append(c.statuses, st)
	case MethodAuthDone:
		var d AuthDoneParams
		if json.Unmarshal(params, &d) == nil && d.FlowID != "" {
			if c.done == nil {
				c.done = map[string]AuthDoneParams{}
			}
			c.done[d.FlowID] = d
		}
	case "":
		c.badLines = append(c.badLines, ErrNotJSONRPC.Error())
	}
}

// BadLine records a stdout line that is not JSON-RPC 2.0. Pass it to
// NewConn with WithBadLine.
func (c *Checker) BadLine(err error) {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.badLines = append(c.badLines, err.Error())
}

// stderrKeep bounds the stderr that the checker keeps.
const stderrKeep = 256 << 10

// minSecretLen is the shortest value that the leak check looks for. A
// shorter value matches ordinary log text.
const minSecretLen = 6

// Stderr returns a writer for the stderr of an owned adapter. The secrets
// leak check reads what it keeps.
func (c *Checker) Stderr() io.Writer { return checkerStderr{c} }

type checkerStderr struct{ c *Checker }

func (w checkerStderr) Write(p []byte) (int, error) {
	w.c.mu.Lock()
	defer w.c.mu.Unlock()
	if room := stderrKeep - len(w.c.stderr); room > 0 {
		w.c.stderr = append(w.c.stderr, p[:min(len(p), room)]...)
	}
	return len(p), nil
}

// checkRun collects the rows of one Run.
type checkRun struct{ out []CheckResult }

func (r *checkRun) add(check string, err error, skip string) {
	switch {
	case skip != "":
		r.out = append(r.out, CheckResult{Check: check, Status: CheckSkip, Message: skip})
	case err != nil:
		r.out = append(r.out, CheckResult{Check: check, Status: CheckFail, Message: err.Error()})
	default:
		r.out = append(r.out, CheckResult{Check: check, Status: CheckPass})
	}
}

// warn adds a row that does not fail the run.
func (r *checkRun) warn(check, msg string) {
	r.out = append(r.out, CheckResult{Check: check, Status: CheckWarn, Message: msg})
}

// Run runs every check. The conn must already run. An owned adapter (no
// Init) needs a *Conn. A failed initialize stops the run, because no other
// check can pass without a session.
func (c *Checker) Run(ctx context.Context, conn Caller) []CheckResult {
	r := &checkRun{}
	owned := c.Init == nil
	init, err := c.Initialize(ctx, conn)
	r.add("initialize", err, "")
	if err != nil {
		return r.out
	}
	r.add("limits", c.limits(init), "")
	if owned {
		r.add("status", c.status(ctx, init), "")
	} else {
		r.add("status", nil, "live instance")
	}
	pctx, cancel := context.WithTimeout(ctx, checkPingWait)
	err = conn.Call(pctx, MethodPing, Empty{}, nil)
	cancel()
	r.add("ping", err, "")
	skip, err := c.login(ctx, conn)
	r.add("login", err, skip)
	if c.Sandbox {
		skip, err = c.sandboxLogin(ctx, conn)
		r.add("sandbox login", err, skip)
	}

	room := c.Room
	features := slices.Clone(init.Features)
	if i := slices.Index(features, "rooms.list"); i > 0 {
		features = append([]string{"rooms.list"}, slices.Delete(features, i, i+1)...)
	}
	w := &writer{c: c, conn: conn}
	secretsDone := false
	for _, f := range features {
		if strings.HasPrefix(f, "secrets.") {
			if !secretsDone {
				skip, err := c.secrets(ctx, conn, init.Features)
				r.add("feature secrets", err, skip)
				secretsDone = true
			}
			continue
		}
		if f == "rooms.list" {
			warn, err := c.rooms(ctx, conn, &room, c.accountID(init))
			if err == nil && warn != "" {
				r.warn("feature "+f, warn)
			} else {
				r.add("feature "+f, err, "")
			}
			w.room = c.writeRoom(room)
			continue
		}
		if f == "attachments.get" {
			continue
		}
		skip, err := c.feature(ctx, conn, f, room, w)
		r.add("feature "+f, err, skip)
	}
	if slices.Contains(features, "attachments.get") {
		skip, err := c.attachmentGet(ctx, conn)
		r.add("feature attachments.get", err, skip)
	}
	w.room = c.writeRoom(room)
	skip, err = c.unsupported(ctx, conn, init.Features)
	r.add("unsupported", err, skip)
	skip, err = c.send(ctx, conn, init.Features, w.room)
	r.add("send once", err, skip)
	skip, err = c.echo(ctx)
	r.add("events from send", err, skip)
	skip, err = c.replay(ctx, conn, init.Features)
	r.add("replay cursor", err, skip)
	skip, synced, err := c.subscribe(ctx, conn, init.Features)
	hookSkip, hookErr := c.webhooks(ctx, conn, init.Features, synced)
	if synced {
		err = errors.Join(err, c.unsubscribe(ctx, conn))
	}
	r.add("subscriptions", err, skip)
	r.add("webhooks", hookErr, hookSkip)
	r.add("error codes", c.errorCodes(ctx, conn, init.Features), "")
	skip, err = c.attachmentsIn()
	r.add("attachments in", err, skip)
	r.add("events", c.checkEvents(), "")
	if owned {
		r.add("clean stdout", c.cleanStdout(), "")
		r.add("shutdown", c.shutdown(ctx, conn), "")
	} else {
		r.add("clean stdout", nil, "live instance")
		r.add("shutdown", nil, "live instance")
	}
	return r.out
}

// Initialize runs initialize and sends initialized, or checks the stored
// result of a live session. It checks the protocol and the promised
// features.
func (c *Checker) Initialize(ctx context.Context, conn Caller) (InitializeResult, error) {
	var init InitializeResult
	if c.Init != nil {
		init = *c.Init
	} else {
		if _, ok := conn.(*Conn); !ok {
			return init, errors.New("an owned adapter needs a *Conn")
		}
		params := InitializeParams{
			Protocol: Version,
			Daemon:   DaemonInfo{Version: "conformance"},
			Instance: InstanceInfo{Key: "conformance", Name: "conformance"},
		}
		if c.Hooks != nil {
			h := c.Hooks.Hook()
			params.Webhook = &h
		}
		ictx, cancel := context.WithTimeout(ctx, checkInitWait)
		err := conn.Call(ictx, MethodInitialize, params, &init)
		cancel()
		if err != nil {
			return init, fmt.Errorf("initialize: %w", err)
		}
	}
	if init.Protocol != Version {
		return init, fmt.Errorf("protocol is %q, not %s", init.Protocol, Version)
	}
	var missing []string
	for _, f := range c.Features {
		if !slices.Contains(init.Features, f) {
			missing = append(missing, f)
		}
	}
	if len(missing) > 0 {
		return init, fmt.Errorf("the manifest promises features the adapter does not deliver: %s", strings.Join(missing, ", "))
	}
	if c.Init == nil {
		if err := conn.(*Conn).Notify(ctx, MethodInitialized, Empty{}); err != nil {
			return init, err
		}
	}
	return init, nil
}

// FirstStatus waits for the first status notification of an owned adapter.
func (c *Checker) FirstStatus(ctx context.Context) (Status, bool) {
	var st Status
	ok := c.wait(ctx, checkInitWait, func() bool {
		if len(c.statuses) == 0 {
			return false
		}
		st = c.statuses[0]
		return true
	})
	return st, ok
}

// LogIn completes a sandbox login: it starts a flow, answers an input step
// with fake values, and waits for auth/done. A connected adapter needs no
// login.
func (c *Checker) LogIn(ctx context.Context, conn Caller) error {
	var st AuthStatusResult
	if err := conn.Call(ctx, MethodAuthStatus, Empty{}, &st); err != nil {
		return fmt.Errorf("auth/status: %w", err)
	}
	if st.State == StateConnected {
		return nil
	}
	var res AuthBeginResult
	bctx, cancel := context.WithTimeout(ctx, DefaultTimeout)
	err := conn.Call(bctx, MethodAuthBegin, AuthBeginParams{}, &res)
	cancel()
	if err != nil {
		return fmt.Errorf("auth/begin: %w", err)
	}
	if len(res.Step.Fields) > 0 {
		fields := map[string]Value{}
		for _, f := range res.Step.Fields {
			fields[f.Name] = sandboxValue(f)
		}
		if err := conn.Call(ctx, MethodAuthSubmit, AuthSubmitParams{FlowID: res.FlowID, Fields: fields}, nil); err != nil {
			return fmt.Errorf("auth/submit: %w", err)
		}
	}
	var d AuthDoneParams
	if !c.wait(ctx, checkLoginWait, func() bool {
		var ok bool
		d, ok = c.done[res.FlowID]
		return ok
	}) {
		return fmt.Errorf("no auth/done in %s", checkLoginWait)
	}
	if !d.OK {
		return fmt.Errorf("auth/done: %s", d.Error)
	}
	return nil
}

// sandboxValue is the answer of the sandbox login to one field: the
// default, else the first choice, else a fixed text.
func sandboxValue(f StepField) Value {
	switch {
	case len(f.Default) > 0:
		return f.Default
	case len(f.Choices) > 0:
		return Value{f.Choices[0].Value}
	}
	return Value{"sandbox"}
}

// wait polls cond under the lock until it is true, d passes, or ctx ends.
func (c *Checker) wait(ctx context.Context, d time.Duration, cond func() bool) bool {
	deadline := time.Now().Add(d)
	for {
		c.mu.Lock()
		ok := cond()
		c.mu.Unlock()
		if ok {
			return true
		}
		if time.Now().After(deadline) || ctx.Err() != nil {
			return false
		}
		time.Sleep(checkPoll)
	}
}

// limits checks that the adapter promises no more than the manifest.
func (c *Checker) limits(init InitializeResult) error {
	var errs []string
	if max := c.Limits.MaxText; max > 0 && init.Limits.MaxText > max {
		errs = append(errs, fmt.Sprintf("max_text is %d, the manifest allows %d", init.Limits.MaxText, max))
	}
	if len(c.Limits.Formats) > 0 {
		for _, f := range init.Limits.Formats {
			if !slices.Contains(c.Limits.Formats, f) {
				errs = append(errs, fmt.Sprintf("format %q is not in the manifest formats", f))
			}
		}
	}
	if len(errs) > 0 {
		return errors.New(strings.Join(errs, "; "))
	}
	return nil
}

// status checks the first status of an owned adapter. On an empty state
// folder, an adapter with a login must ask for it.
func (c *Checker) status(ctx context.Context, init InitializeResult) error {
	st, ok := c.FirstStatus(ctx)
	if !ok {
		return fmt.Errorf("no status in %s", checkInitWait)
	}
	switch st.State {
	case StateConnecting, StateConnected, StateAuthRequired, StateAuthPending, StateRateLimited, StateError:
	default:
		return fmt.Errorf("unknown state %q", st.State)
	}
	if c.Sandbox && c.EmptyState && len(c.Methods) > 0 && st.State != StateAuthRequired {
		return fmt.Errorf("the state folder is empty and the adapter has a login, but the first status is %q, not %s", st.State, StateAuthRequired)
	}
	return nil
}

// sandboxLogin logs the sandbox in, so the write checks can send.
func (c *Checker) sandboxLogin(ctx context.Context, conn Caller) (string, error) {
	if len(c.Methods) == 0 {
		return "no login", nil
	}
	return "", c.LogIn(ctx, conn)
}

// writeRoom is the room the write checks use: the test room, or in the
// sandbox the first room.
func (c *Checker) writeRoom(room string) string {
	if c.Room != "" || !c.Sandbox {
		return c.Room
	}
	return room
}

// writer runs the write features on one room. It sends one message the
// first time a feature needs a message id.
type writer struct {
	c      *Checker
	conn   Caller
	room   string
	msg    string
	thread string
}

func (w *writer) message(ctx context.Context) (string, error) {
	if w.msg != "" {
		return w.msg, nil
	}
	key := "conformance-write-" + strconv.FormatInt(time.Now().UnixNano(), 36)
	var res SendResult
	if err := w.conn.Call(ctx, MethodMessagesSend, SendParams{Room: w.room, Text: "Trebi conformance check " + key, Format: "text", Key: key}, &res); err != nil {
		return "", err
	}
	if res.MessageID == "" {
		return "", errors.New("messages/send: no message_id")
	}
	w.msg = res.MessageID
	return w.msg, nil
}

// feature checks one feature. A read feature needs a room; a write feature
// needs a test room, or the sandbox. It returns a skip reason or the error.
func (c *Checker) feature(ctx context.Context, conn Caller, f, room string, w *writer) (string, error) {
	switch f {
	case "threads":
		if room == "" {
			return "no room to list threads of", nil
		}
		var page ThreadPage
		if err := conn.Call(ctx, MethodThreadsList, ThreadsListParams{Room: room, Limit: 5}, &page); err != nil {
			return "", err
		}
		if slices.ContainsFunc(page.Threads, func(t Thread) bool { return t.ID == "" }) {
			return "", errors.New("threads/list: a thread has no id")
		}
		return "", nil
	case "history":
		if room == "" {
			return "no room to read", nil
		}
		var page EventPage
		err := conn.Call(ctx, MethodMessagesHistory, HistoryParams{Room: room, Limit: 5}, &page)
		c.keep(page.Events)
		return "", err
	case "replay":
		var res ReplayResult
		err := conn.Call(ctx, MethodEventsReplay, ReplayParams{Limit: 5}, &res)
		c.keep(res.Events)
		return "", err
	case "attachments.in":
		return "see the attachments in check", nil
	case "rooms.open":
		return c.roomsOpen(ctx, conn)
	}
	if w.room == "" {
		if c.Sandbox {
			return "no room to write to", nil
		}
		return "writes to the account; give a test room", nil
	}
	return w.feature(ctx, f)
}

// feature runs one write feature on the room of w.
func (w *writer) feature(ctx context.Context, f string) (string, error) {
	switch f {
	case "typing":
		return "", w.conn.Call(ctx, MethodTyping, TypingParams{Room: w.room}, nil)
	case "threads.create":
		var res ThreadResult
		if err := w.conn.Call(ctx, MethodThreadsCreate, ThreadCreateParams{Room: w.room, Title: "Trebi conformance"}, &res); err != nil {
			return "", err
		}
		if res.Thread.ID == "" {
			return "", errors.New("threads/create: the thread has no id")
		}
		w.thread = res.Thread.ID
		return "", nil
	case "threads.archive":
		if w.thread == "" {
			var res ThreadResult
			if err := w.conn.Call(ctx, MethodThreadsCreate, ThreadCreateParams{Room: w.room, Title: "Trebi conformance"}, &res); err != nil || res.Thread.ID == "" {
				return "no thread to archive", nil //nolint:nilerr // archive needs a thread that threads.create makes
			}
			w.thread = res.Thread.ID
		}
		return "", w.conn.Call(ctx, MethodThreadsArchive, ThreadArchiveParams{Room: w.room, Thread: w.thread}, nil)
	case "attachments.out":
		return "", w.attachment(ctx)
	case "replies":
		id, err := w.message(ctx)
		if err != nil {
			return "", err
		}
		key := "conformance-reply-" + strconv.FormatInt(time.Now().UnixNano(), 36)
		p := SendParams{Room: w.room, Text: "Trebi conformance reply", Format: "text", ReplyTo: id, Key: key}
		return "", w.conn.Call(ctx, MethodMessagesSend, p, &SendResult{})
	case "seen", "reactions", "reactions.remove", "edit":
		id, err := w.message(ctx)
		if err != nil {
			return "", err
		}
		switch f {
		case "seen":
			return "", w.conn.Call(ctx, MethodMessagesSeen, SeenParams{Room: w.room, MessageID: id}, nil)
		case "reactions":
			return "", w.conn.Call(ctx, MethodReactionsAdd, ReactionParams{Room: w.room, MessageID: id, Emoji: "👍"}, nil)
		case "reactions.remove":
			return "", w.conn.Call(ctx, MethodReactionsRemove, ReactionParams{Room: w.room, MessageID: id, Emoji: "👍"}, nil)
		default:
			return "", w.conn.Call(ctx, MethodMessagesEdit, EditParams{Room: w.room, MessageID: id, Text: "Trebi conformance check (edited)"}, nil)
		}
	}
	return "unknown feature", nil
}

// attachment sends one small file.
func (w *writer) attachment(ctx context.Context) error {
	f, err := os.CreateTemp("", "trebi-conformance-*.txt")
	if err != nil {
		return err
	}
	defer os.Remove(f.Name()) //nolint:errcheck // a temp file; the OS cleans it up too
	_, err = f.WriteString("Trebi conformance check\n")
	if cerr := f.Close(); err == nil {
		err = cerr
	}
	if err != nil {
		return err
	}
	key := "conformance-file-" + strconv.FormatInt(time.Now().UnixNano(), 36)
	var res SendResult
	p := SendParams{Room: w.room, Text: "Trebi conformance file", Format: "text", Key: key,
		Attachments: []Attachment{{Name: filepath.Base(f.Name()), Mime: "text/plain", Path: f.Name(), Size: 24}}}
	if err := w.conn.Call(ctx, MethodMessagesSend, p, &res); err != nil {
		return err
	}
	if res.MessageID == "" {
		return errors.New("messages/send: no message_id")
	}
	return nil
}

// rooms lists rooms and reads the first one. With no test room, the first
// room becomes the room of the read checks. It returns a warning when the
// members of a room hold the account itself.
func (c *Checker) rooms(ctx context.Context, conn Caller, room *string, account string) (string, error) {
	var page RoomPage
	if err := conn.Call(ctx, MethodRoomsList, RoomsListParams{Limit: 5}, &page); err != nil {
		return "", err
	}
	if slices.ContainsFunc(page.Rooms, func(r Room) bool { return r.ID == "" }) {
		return "", errors.New("rooms/list: a room has no id")
	}
	if len(page.Rooms) == 0 {
		return "", nil
	}
	if *room == "" {
		*room = page.Rooms[0].ID
	}
	var res RoomResult
	if err := conn.Call(ctx, MethodRoomsGet, RoomParams{Room: page.Rooms[0].ID}, &res); err != nil {
		return "", err
	}
	if res.Room.ID == "" {
		return "", errors.New("rooms/get: the room has no id")
	}
	if account == "" {
		return "", nil
	}
	for _, r := range append(page.Rooms, res.Room) {
		if slices.Contains(r.Members, account) {
			return fmt.Sprintf("the members of room %s hold the account %s; leave the account out", r.ID, account), nil
		}
	}
	return "", nil
}

// accountID is the account of the initialize result, else of the newest
// status that names one.
func (c *Checker) accountID(init InitializeResult) string {
	if init.Account != nil && init.Account.ID != "" {
		return init.Account.ID
	}
	c.mu.Lock()
	defer c.mu.Unlock()
	for _, st := range slices.Backward(c.statuses) {
		if st.Account != nil && st.Account.ID != "" {
			return st.Account.ID
		}
	}
	return ""
}

// keep adds events that a read returned to the events check.
func (c *Checker) keep(events []Event) {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.events = append(c.events, events...)
}

type probe struct {
	method string
	params any
}

// probes are the requests the checker sends for a feature the adapter does
// not declare. Each must answer unsupported.
var probes = []probe{ //nolint:gochecknoglobals // immutable probe table
	{MethodMessagesEdit, EditParams{Room: "conformance", MessageID: "conformance", Text: "x"}},
	{MethodReactionsAdd, ReactionParams{Room: "conformance", MessageID: "conformance", Emoji: "+1"}},
	{MethodReactionsRemove, ReactionParams{Room: "conformance", MessageID: "conformance", Emoji: "+1"}},
	{MethodMessagesSeen, SeenParams{Room: "conformance", MessageID: "conformance"}},
	{MethodThreadsCreate, ThreadCreateParams{Room: "conformance"}},
	{MethodThreadsArchive, ThreadArchiveParams{Room: "conformance", Thread: "conformance"}},
	{MethodAttachmentsGet, AttachmentGetParams{Room: "conformance", MessageID: "conformance", AttachmentID: "conformance"}},
	{MethodRoomsOpen, RoomOpenParams{User: "conformance"}},
	{MethodEventsReplay, ReplayParams{Limit: 1}},
	{MethodMessagesHistory, HistoryParams{Room: "conformance", Limit: 1}},
	{MethodThreadsList, ThreadsListParams{Room: "conformance", Limit: 1}},
	{MethodRoomsList, RoomsListParams{Limit: 1}},
	{MethodTyping, TypingParams{Room: "conformance"}},
}

// secretProbes are the secrets requests for an undeclared feature. They
// never write: an adapter that wrongly runs one finds no item.
var secretProbes = []probe{ //nolint:gochecknoglobals // immutable probe table
	{MethodSecretsResolve, SecretsResolveParams{Refs: []string{"conformance"}}},
	{MethodSecretsList, SecretsListParams{Limit: 1}},
	{MethodSecretsUpdate, SecretsUpdateParams{Ref: "conformance", Value: "conformance"}},
	{MethodSecretsDelete, SecretsDeleteParams{Ref: "conformance"}},
}

// unsupported sends one request of a channel feature and one request of a
// secrets feature that the adapter does not declare.
func (c *Checker) unsupported(ctx context.Context, conn Caller, features []string) (string, error) {
	probed := false
	for _, table := range [][]probe{probes, secretProbes} {
		for _, p := range table {
			f := FeatureOf(p.method)
			if slices.Contains(features, f) {
				continue
			}
			err := conn.Call(ctx, p.method, p.params, nil)
			if CodeOf(err) != CodeUnsupported {
				return "", fmt.Errorf("%s (feature %s not declared) answered %v, want %s", p.method, f, err, CodeUnsupported)
			}
			probed = true
			break
		}
	}
	if !probed {
		return "the adapter declares every feature", nil
	}
	return "", nil
}

// secrets checks the secrets methods: the paging and the case-insensitive
// filter of list, resolve of a known and an unknown ref, and, in the test
// folder, set, update, and delete. It skips when the vault is locked.
func (c *Checker) secrets(ctx context.Context, conn Caller, features []string) (string, error) {
	var first SecretsPage
	if err := conn.Call(ctx, MethodSecretsList, SecretsListParams{Limit: 2}, &first); err != nil {
		if CodeOf(err) == CodeAuthRequired {
			return "the vault is locked", nil
		}
		return "", fmt.Errorf("secrets/list: %w", err)
	}
	var errs []string
	errs = append(errs, c.secretsPaging(ctx, conn, first)...)
	if len(first.Items) > 0 {
		errs = append(errs, c.secretsFilter(ctx, conn, first.Items[0])...)
		errs = append(errs, c.secretsResolve(ctx, conn, first.Items[0])...)
	}
	var res SecretsResolveResult
	unknown := "conformance-unknown-" + strconv.FormatInt(time.Now().UnixNano(), 36)
	if err := conn.Call(ctx, MethodSecretsResolve, SecretsResolveParams{Refs: []string{unknown}}, &res); err != nil {
		errs = append(errs, "secrets/resolve of an unknown ref answered "+err.Error()+"; it must list the ref in missing")
	} else if _, ok := res.Values[unknown]; ok || !slices.Contains(res.Missing, unknown) {
		errs = append(errs, "secrets/resolve of an unknown ref must list it in missing, with no value")
	}
	if c.SecretsFolder != "" && slices.Contains(features, "secrets.set") {
		errs = append(errs, c.secretsWrite(ctx, conn, features)...)
	}
	if len(errs) > 0 {
		return "", errors.New(strings.Join(errs, "; "))
	}
	return "", nil
}

// secretsPaging checks limit, total, and next of a page of two items.
func (c *Checker) secretsPaging(ctx context.Context, conn Caller, first SecretsPage) []string {
	var errs []string
	if len(first.Items) > 2 {
		errs = append(errs, fmt.Sprintf("secrets/list with limit 2 returned %d items", len(first.Items)))
	}
	if slices.ContainsFunc(first.Items, func(i SecretItem) bool { return i.Ref == "" || i.Name == "" }) {
		errs = append(errs, "secrets/list: an item has no ref or name")
	}
	if first.Total < len(first.Items) {
		errs = append(errs, fmt.Sprintf("secrets/list: total is %d, the page has %d items", first.Total, len(first.Items)))
	}
	more := first.Total > len(first.Items)
	switch {
	case more && first.Next == "":
		errs = append(errs, fmt.Sprintf("secrets/list: total is %d, the page has %d items, and next is empty", first.Total, len(first.Items)))
	case !more && first.Next != "":
		errs = append(errs, "secrets/list: next is set on the last page")
	}
	if first.Next == "" {
		return errs
	}
	var second SecretsPage
	if err := conn.Call(ctx, MethodSecretsList, SecretsListParams{Limit: 2, Page: first.Next}, &second); err != nil {
		return append(errs, "secrets/list with next: "+err.Error())
	}
	if len(second.Items) > 2 {
		errs = append(errs, fmt.Sprintf("secrets/list with limit 2 and next returned %d items", len(second.Items)))
	}
	for _, i := range second.Items {
		if slices.ContainsFunc(first.Items, func(f SecretItem) bool { return f.Ref == i.Ref }) {
			errs = append(errs, "secrets/list: next returns the item "+i.Ref+" of the first page")
		}
	}
	return errs
}

// secretsFilter checks that the query matches the name of an item in
// upper and lower case, and only a name that holds the query.
func (c *Checker) secretsFilter(ctx context.Context, conn Caller, item SecretItem) []string {
	var errs []string
	for _, q := range []string{strings.ToUpper(item.Name), strings.ToLower(item.Name)} {
		var page SecretsPage
		if err := conn.Call(ctx, MethodSecretsList, SecretsListParams{Query: q, Limit: 100}, &page); err != nil {
			return append(errs, "secrets/list with a query: "+err.Error())
		}
		if !slices.ContainsFunc(page.Items, func(i SecretItem) bool { return i.Ref == item.Ref }) {
			errs = append(errs, "secrets/list: the query "+strconv.Quote(q)+" does not find the item "+strconv.Quote(item.Name)+"; the filter is case-insensitive")
		}
		if slices.ContainsFunc(page.Items, func(i SecretItem) bool { return !strings.Contains(strings.ToLower(i.Name), strings.ToLower(q)) }) {
			errs = append(errs, "secrets/list: the query "+strconv.Quote(q)+" returns an item whose name does not hold it")
		}
	}
	return errs
}

// valueRef is the ref that resolve takes for an item: the item, or its
// first field.
func (i SecretItem) valueRef() string {
	if len(i.Fields) > 0 {
		return i.Ref + "#" + i.Fields[0]
	}
	return i.Ref
}

// secretsResolve resolves one item and keeps the value for the leak check.
func (c *Checker) secretsResolve(ctx context.Context, conn Caller, item SecretItem) []string {
	ref := item.valueRef()
	var res SecretsResolveResult
	if err := conn.Call(ctx, MethodSecretsResolve, SecretsResolveParams{Refs: []string{ref}}, &res); err != nil {
		return []string{"secrets/resolve of " + strconv.Quote(ref) + ": " + err.Error()}
	}
	v, ok := res.Values[ref]
	if !ok || slices.Contains(res.Missing, ref) {
		return []string{"secrets/resolve of the listed ref " + strconv.Quote(ref) + " returned no value"}
	}
	c.keepSecret(v)
	return nil
}

// keepSecret adds a value to the leak check.
func (c *Checker) keepSecret(v string) {
	if len([]rune(v)) < minSecretLen {
		return
	}
	c.mu.Lock()
	defer c.mu.Unlock()
	c.values = append(c.values, v)
}

// secretsWrite runs set, update, and delete on one item of the test folder.
func (c *Checker) secretsWrite(ctx context.Context, conn Caller, features []string) []string {
	stamp := strconv.FormatInt(time.Now().UnixNano(), 36)
	first, second := "conformance-value-"+stamp, "conformance-changed-"+stamp
	var item SecretItem
	if err := conn.Call(ctx, MethodSecretsSet, SecretsSetParams{Folder: c.SecretsFolder, Name: "conformance-" + stamp, Value: first}, &item); err != nil {
		return []string{"secrets/set: " + err.Error()}
	}
	c.keepSecret(first)
	canDelete := slices.Contains(features, "secrets.delete")
	deleted := false
	if canDelete {
		defer func() {
			if !deleted {
				_ = conn.Call(ctx, MethodSecretsDelete, SecretsDeleteParams{Ref: item.Ref}, nil) //nolint:errcheck // a cleanup of the test item
			}
		}()
	}
	var errs []string
	ref := item.valueRef()
	resolved := func(want string) {
		var res SecretsResolveResult
		if err := conn.Call(ctx, MethodSecretsResolve, SecretsResolveParams{Refs: []string{ref}}, &res); err != nil {
			errs = append(errs, "secrets/resolve of the new item: "+err.Error())
		} else if res.Values[ref] != want {
			errs = append(errs, "secrets/resolve of the new item does not return the value that was written")
		}
	}
	if item.Ref == "" {
		return []string{"secrets/set: the item has no ref"}
	}
	resolved(first)
	if slices.Contains(features, "secrets.update") {
		if err := conn.Call(ctx, MethodSecretsUpdate, SecretsUpdateParams{Ref: ref, Value: second}, &SecretItem{}); err != nil {
			errs = append(errs, "secrets/update: "+err.Error())
		} else {
			c.keepSecret(second)
			resolved(second)
		}
	}
	if canDelete {
		if err := conn.Call(ctx, MethodSecretsDelete, SecretsDeleteParams{Ref: item.Ref}, nil); err != nil {
			return append(errs, "secrets/delete: "+err.Error())
		}
		deleted = true
		var res SecretsResolveResult
		if err := conn.Call(ctx, MethodSecretsResolve, SecretsResolveParams{Refs: []string{ref}}, &res); err != nil || !slices.Contains(res.Missing, ref) {
			errs = append(errs, "secrets/resolve of a deleted item must list it in missing")
		}
	}
	return errs
}

// send sends one message twice with one key. The adapter must return one
// message id, and history, when declared, must hold the message once.
func (c *Checker) send(ctx context.Context, conn Caller, features []string, room string) (string, error) {
	if room == "" {
		if c.Sandbox {
			return "no room to send to", nil
		}
		return "give a test room", nil
	}
	key := "conformance-" + strconv.FormatInt(time.Now().UnixNano(), 36)
	p := SendParams{Room: room, Text: "Trebi conformance check " + key, Format: "text", Key: key}
	var a, b SendResult
	if err := conn.Call(ctx, MethodMessagesSend, p, &a); err != nil {
		return "", err
	}
	if err := conn.Call(ctx, MethodMessagesSend, p, &b); err != nil {
		return "", err
	}
	if a.MessageID == "" || a.MessageID != b.MessageID {
		return "", fmt.Errorf("two sends with one key gave message ids %q and %q", a.MessageID, b.MessageID)
	}
	c.mu.Lock()
	c.sent = sentMessage{id: a.MessageID, key: key}
	c.mu.Unlock()
	if !slices.Contains(features, "history") {
		return "", nil
	}
	var page EventPage
	if err := conn.Call(ctx, MethodMessagesHistory, HistoryParams{Room: room, Limit: 20}, &page); err != nil {
		return "", err
	}
	n := 0
	for _, e := range page.Events {
		if e.ID == a.MessageID || strings.Contains(e.Text, key) {
			n++
		}
	}
	if n > 1 {
		return "", fmt.Errorf("history holds the message %d times", n)
	}
	return "", nil
}

// echo waits for the self message event of the "send once" message. Only a
// sandbox must emit it.
func (c *Checker) echo(ctx context.Context) (string, error) {
	if !c.Sandbox {
		return "checked in the sandbox only", nil
	}
	c.mu.Lock()
	sent := c.sent
	c.mu.Unlock()
	if sent.id == "" {
		return "no message was sent", nil
	}
	if c.wait(ctx, checkEchoWait, func() bool {
		return slices.ContainsFunc(c.events, func(e Event) bool {
			return e.Sender != nil && e.Sender.Self && (e.ID == sent.id || strings.Contains(e.Text, sent.key))
		})
	}) {
		return "", nil
	}
	return "", fmt.Errorf("no message event with sender.self for message %s in %s", sent.id, checkEchoWait)
}

// replay asks for the events after a seen event, then after an unknown id.
func (c *Checker) replay(ctx context.Context, conn Caller, features []string) (string, error) {
	if !slices.Contains(features, "replay") {
		return "no replay feature", nil
	}
	c.mu.Lock()
	var last Event
	for _, e := range c.events {
		if e.ID != "" {
			last = e
		}
	}
	c.mu.Unlock()
	var errs []string
	if last.ID != "" {
		var res ReplayResult
		if err := conn.Call(ctx, MethodEventsReplay, ReplayParams{After: last.ID, Limit: 50}, &res); err != nil {
			return "", fmt.Errorf("events/replay after %s: %w", last.ID, err)
		}
		c.keep(res.Events)
		at, atErr := time.Parse(time.RFC3339Nano, last.TS)
		for _, e := range res.Events {
			if e.ID == last.ID {
				errs = append(errs, "events/replay after "+last.ID+" returns that event")
				continue
			}
			if ts, err := time.Parse(time.RFC3339Nano, e.TS); err == nil && atErr == nil && ts.Before(at) {
				errs = append(errs, fmt.Sprintf("events/replay after %s returns the older event %s", last.ID, e.ID))
			}
		}
	}
	unknown := "conformance-unknown-" + strconv.FormatInt(time.Now().UnixNano(), 36)
	var res ReplayResult
	if err := conn.Call(ctx, MethodEventsReplay, ReplayParams{After: unknown, Limit: 1}, &res); err != nil {
		return "", fmt.Errorf("events/replay after an unknown id: %w", err)
	}
	if res.Complete {
		errs = append(errs, "events/replay after an unknown id returns complete: true, want false")
	}
	if len(errs) > 0 {
		return "", errors.New(strings.Join(errs, "; "))
	}
	return "", nil
}

// errorCodes checks the typed code of an unknown room and of params that
// do not decode.
func (c *Checker) errorCodes(ctx context.Context, conn Caller, features []string) error {
	var errs []string
	if slices.Contains(features, "rooms.list") {
		err := conn.Call(ctx, MethodRoomsGet, RoomParams{Room: "conformance-unknown-room"}, nil)
		if CodeOf(err) != CodeNotFound {
			errs = append(errs, fmt.Sprintf("rooms/get of an unknown room answered %v, want %s", err, CodeNotFound))
		}
	}
	err := conn.Call(ctx, MethodMessagesSend, json.RawMessage(`{"room":1,"text":2,"key":3}`), nil)
	if CodeOf(err) != CodeInvalid {
		errs = append(errs, fmt.Sprintf("messages/send with params that do not decode answered %v, want %s", err, CodeInvalid))
	}
	if len(errs) > 0 {
		return errors.New(strings.Join(errs, "; "))
	}
	return nil
}

// attachmentsIn checks that each attachment path of an event is inside the
// state or cache folder.
func (c *Checker) attachmentsIn() (string, error) {
	if len(c.Dirs) == 0 {
		return "the state folder is not known", nil
	}
	inside := c.inside
	c.mu.Lock()
	defer c.mu.Unlock()
	seen := 0
	var errs []string
	for _, e := range c.events {
		for _, a := range e.Attachments {
			if a.Path == "" {
				continue
			}
			seen++
			if !inside(a.Path) {
				errs = append(errs, fmt.Sprintf("event %s: attachment path %s is not inside TREBI_STATE_DIR or TREBI_CACHE_DIR", e.ID, a.Path))
			}
		}
	}
	switch {
	case len(errs) > 0:
		return "", errors.New(strings.Join(errs, "; "))
	case seen == 0:
		return "no event had an attachment path", nil
	}
	return "", nil
}

// inside reports whether the absolute path p is inside a folder of c.Dirs.
func (c *Checker) inside(p string) bool {
	if !filepath.IsAbs(p) {
		return false
	}
	p = filepath.Clean(p)
	if real, err := filepath.EvalSymlinks(p); err == nil {
		p = real
	}
	for _, d := range c.Dirs {
		roots := []string{filepath.Clean(d)}
		if real, err := filepath.EvalSymlinks(d); err == nil {
			roots = append(roots, real)
		}
		for _, root := range roots {
			rel, err := filepath.Rel(root, p)
			if err == nil && rel != ".." && !strings.HasPrefix(rel, ".."+string(filepath.Separator)) {
				return true
			}
		}
	}
	return false
}

// attachmentGet gets the first file of a kept event and checks its path.
func (c *Checker) attachmentGet(ctx context.Context, conn Caller) (string, error) {
	c.mu.Lock()
	var p AttachmentGetParams
	for _, e := range c.events {
		if e.Room != nil && len(e.Attachments) > 0 && e.Attachments[0].ID != "" {
			p = AttachmentGetParams{Room: e.Room.ID, MessageID: e.ID, AttachmentID: e.Attachments[0].ID}
			if e.Thread != nil {
				p.Thread = e.Thread.ID
			}
			break
		}
	}
	c.mu.Unlock()
	if p.Room == "" {
		return "no event had a file", nil
	}
	var res AttachmentResult
	if err := conn.Call(ctx, MethodAttachmentsGet, p, &res); err != nil {
		return "", err
	}
	path := res.Attachment.Path
	if _, err := os.Stat(path); path == "" || err != nil {
		return "", fmt.Errorf("attachments/get: no file at %q", path)
	}
	if len(c.Dirs) > 0 && !c.inside(path) {
		return "", fmt.Errorf("attachments/get: path %s is not inside TREBI_STATE_DIR or TREBI_CACHE_DIR", path)
	}
	return "", nil
}

// cleanStdout fails when a stdout line was not JSON-RPC 2.0, or when a
// resolved secret value is in a stray stdout line or in stderr.
func (c *Checker) cleanStdout() error {
	c.mu.Lock()
	defer c.mu.Unlock()
	for _, v := range c.values {
		if strings.Contains(string(c.stderr), v) || slices.ContainsFunc(c.badLines, func(l string) bool { return strings.Contains(l, v) }) {
			return errors.New("an adapter never writes a secret value to stdout or stderr, but a resolved value is in the output")
		}
	}
	if len(c.badLines) == 0 {
		return nil
	}
	return fmt.Errorf("%d stdout lines are not JSON-RPC 2.0; stdout is for the protocol only, logs go to stderr: %s", len(c.badLines), c.badLines[0])
}

// login checks auth/methods against the manifest, then starts a login
// with the first available method and cancels it. An unknown method must be
// invalid. It returns a skip reason or the error.
func (c *Checker) login(ctx context.Context, conn Caller) (string, error) {
	if len(c.Methods) == 0 {
		return "no login", nil
	}
	lctx, cancel := context.WithTimeout(ctx, DefaultTimeout)
	defer cancel()
	var methods AuthMethodsResult
	if err := conn.Call(lctx, MethodAuthMethods, Empty{}, &methods); err != nil {
		return "", fmt.Errorf("auth/methods: %w", err)
	}
	if err := c.checkMethods(methods.Methods); err != nil {
		return "", err
	}
	if c.SkipLogin {
		return "the instance is logged in", nil
	}
	if err := conn.Call(lctx, MethodAuthBegin, AuthBeginParams{Method: "conformance-unknown"}, nil); CodeOf(err) != CodeInvalid {
		return "", fmt.Errorf("auth/begin with an unknown method: got %v, want an invalid error", err)
	}
	i := slices.IndexFunc(methods.Methods, func(m LoginMethod) bool { return m.Available })
	if i < 0 {
		return "no method is available", nil
	}
	var res AuthBeginResult
	if err := conn.Call(lctx, MethodAuthBegin, AuthBeginParams{Method: methods.Methods[i].ID}, &res); err != nil {
		return "", err
	}
	if res.FlowID == "" {
		return "", errors.New("auth/begin: no flow_id")
	}
	if !slices.Contains([]string{StepQR, StepDeviceCode, StepURL, StepInput, StepWait}, res.Step.Kind) {
		return "", fmt.Errorf("auth/begin: unknown step kind %q", res.Step.Kind)
	}
	if err := conn.Call(lctx, MethodAuthCancel, AuthFlowParams{FlowID: res.FlowID}, nil); err != nil {
		return "", fmt.Errorf("auth/cancel: %w", err)
	}
	return "", nil
}

// checkMethods compares the answer of auth/methods with the manifest: the
// same ids with the same types, a known type, and a reason for each
// unavailable method.
func (c *Checker) checkMethods(got []LoginMethod) error {
	var errs []string
	seen := map[string]bool{}
	for _, m := range got {
		want := slices.IndexFunc(c.Methods, func(d LoginMethod) bool { return d.ID == m.ID })
		switch {
		case seen[m.ID]:
			errs = append(errs, fmt.Sprintf("method %q is listed two times", m.ID))
		case !slices.Contains(LoginTypes(), m.Type):
			errs = append(errs, fmt.Sprintf("method %q has the unknown type %q", m.ID, m.Type))
		case want < 0:
			errs = append(errs, fmt.Sprintf("method %q is not in the manifest setup.login", m.ID))
		case c.Methods[want].Type != m.Type:
			errs = append(errs, fmt.Sprintf("method %q has type %q, the manifest says %q", m.ID, m.Type, c.Methods[want].Type))
		case !m.Available && m.Reason == "":
			errs = append(errs, fmt.Sprintf("method %q is not available and has no reason", m.ID))
		}
		seen[m.ID] = true
	}
	for _, d := range c.Methods {
		if !seen[d.ID] {
			errs = append(errs, fmt.Sprintf("the manifest method %q is not in auth/methods", d.ID))
		}
	}
	if len(errs) > 0 {
		return errors.New(strings.Join(errs, "; "))
	}
	return nil
}

// checkEvents validates each event the run saw. Each type must be in the
// manifest events.types, so a user can choose the events to receive.
func (c *Checker) checkEvents() error {
	c.mu.Lock()
	defer c.mu.Unlock()
	problems := slices.Clone(c.bad)
	for _, e := range c.events {
		if p := c.eventProblem(e, c.EventTypes); p != "" {
			problems = append(problems, p)
		}
	}
	if len(problems) > 0 {
		return errors.New(strings.Join(problems, "; "))
	}
	return nil
}

// eventProblem returns what is wrong with one event, or "".
func (c *Checker) eventProblem(e Event, types []string) string {
	switch {
	case e.ID == "":
		return "an event has no id"
	case e.Type == "":
		return "event " + e.ID + " has no type"
	case e.TS == "":
		return "event " + e.ID + " has no ts"
	case len(types) == 0:
		return fmt.Sprintf("event %s has type %q, and the manifest lists no events.types", e.ID, e.Type)
	case !slices.Contains(types, e.Type):
		return fmt.Sprintf("event %s has type %q, which the manifest events.types does not list (%s)", e.ID, e.Type, strings.Join(types, ", "))
	case e.Room != nil && e.Room.ID == "":
		return "event " + e.ID + " has a room with no id"
	case e.Sender != nil && e.Sender.ID == "":
		return "event " + e.ID + " has a sender with no id"
	}
	if s := c.Schemas[e.Type]; s != nil && len(e.Data) > 0 {
		var data any
		if err := json.Unmarshal(e.Data, &data); err != nil {
			return "event " + e.ID + ": data does not decode"
		}
		if err := s.Validate(data); err != nil {
			return "event " + e.ID + ": " + err.Error()
		}
	}
	return ""
}

// shutdown asks an owned adapter to stop and waits for it to exit.
func (c *Checker) shutdown(ctx context.Context, conn Caller) error {
	cn, ok := conn.(*Conn)
	if !ok {
		return errors.New("an owned adapter needs a *Conn")
	}
	sctx, cancel := context.WithTimeout(ctx, checkShutdownWait)
	defer cancel()
	if err := cn.Call(sctx, MethodShutdown, Empty{}, nil); err != nil {
		return err
	}
	select {
	case <-cn.Done():
		return nil
	case <-sctx.Done():
		return fmt.Errorf("the adapter did not exit in %s", checkShutdownWait)
	}
}

// roomsOpen opens a room with a user from a seen event. With no such user,
// a made-up user must give invalid.
func (c *Checker) roomsOpen(ctx context.Context, conn Caller) (string, error) {
	if !c.Sandbox {
		return "needs a user; checked in the sandbox only", nil
	}
	// A sender of a seen event is a user in the form of the platform.
	user := ""
	for _, ev := range c.events {
		if ev.Sender != nil && ev.Sender.ID != "" {
			user = ev.Sender.ID
			break
		}
	}
	if user == "" {
		err := conn.Call(ctx, MethodRoomsOpen, RoomOpenParams{User: "conformance"}, nil)
		if CodeOf(err) == CodeInvalid {
			return "no event gave a user; the adapter rejects a made-up user as invalid", nil
		}
		return "", err
	}
	var res RoomResult
	if err := conn.Call(ctx, MethodRoomsOpen, RoomOpenParams{User: user}, &res); err != nil {
		return "", err
	}
	if res.Room.ID == "" {
		return "", errors.New("rooms/open: the room has no id")
	}
	return "", nil
}

// subscribe checks the options of each dynamic field and syncs one
// subscription. A live instance runs the options only, because a sync
// replaces the watch list of a real account. synced tells that the
// adapter holds the subscription.
func (c *Checker) subscribe(ctx context.Context, conn Caller, features []string) (skip string, synced bool, err error) {
	if !slices.Contains(features, "subscriptions") {
		return "no subscriptions feature", false, nil
	}
	if c.Watch == nil {
		return "the manifest has no events.subscriptions", false, nil
	}
	values, err := c.watchValues(ctx, conn)
	if err != nil {
		return "", false, err
	}
	if c.Init != nil {
		return "", false, nil
	}
	st, err := c.syncOne(ctx, conn, Subscription{ID: checkSubscription, Values: values})
	if err != nil {
		return "", false, err
	}
	if st.State == SubscriptionActionRequired && st.Action != nil && len(st.Action.Ask) > 0 {
		fields := map[string]string{}
		for _, a := range st.Action.Ask {
			fields[a.Name] = "sandbox"
		}
		if err := conn.Call(ctx, MethodSubscriptionsSubmit, SubmitParams{ID: checkSubscription, Fields: fields}, &st); err != nil {
			return "", true, fmt.Errorf("subscriptions/submit: %w", err)
		}
		if st.State == SubscriptionError {
			return "", true, fmt.Errorf("subscriptions/submit: state error: %s", st.Message)
		}
	}
	return "", true, nil
}

// watchValues fills the form: the first option of each dynamic field, the
// defaults, and the first choice of a required field.
func (c *Checker) watchValues(ctx context.Context, conn Caller) (map[string][]string, error) {
	values := map[string][]string{}
	for _, f := range c.Watch.Fields {
		switch {
		case f.Dynamic:
			var page OptionPage
			if err := conn.Call(ctx, MethodSubscriptionsOptions, OptionsParams{Field: f.Name, Values: values, Limit: 10}, &page); err != nil {
				return nil, fmt.Errorf("subscriptions/options %s: %w", f.Name, err)
			}
			if len(page.Options) == 0 {
				return nil, fmt.Errorf("subscriptions/options %s returns no option", f.Name)
			}
			values[f.Name] = []string{page.Options[0].Value}
		case f.Default != "":
			values[f.Name] = []string{f.Default}
		case f.Required && len(f.Choices) > 0:
			values[f.Name] = []string{f.Choices[0]}
		}
	}
	return values, nil
}

// syncOne syncs one subscription and checks its state.
func (c *Checker) syncOne(ctx context.Context, conn Caller, sub Subscription) (SubscriptionState, error) {
	var res SyncResult
	if err := conn.Call(ctx, MethodSubscriptionsSync, SyncParams{Subscriptions: []Subscription{sub}}, &res); err != nil {
		return SubscriptionState{}, fmt.Errorf("subscriptions/sync: %w", err)
	}
	if len(res.Subscriptions) != 1 || res.Subscriptions[0].ID != sub.ID {
		return SubscriptionState{}, fmt.Errorf("subscriptions/sync returns %d states, want one for %s", len(res.Subscriptions), sub.ID)
	}
	st := res.Subscriptions[0]
	var errs []string
	if len(c.Watch.Modes) > 0 && !slices.Contains(c.Watch.Modes, st.Mode) {
		errs = append(errs, fmt.Sprintf("mode %q is not in the manifest modes", st.Mode))
	}
	switch st.State {
	case SubscriptionError:
		errs = append(errs, "state error: "+st.Message)
	case SubscriptionActionRequired:
		if st.Action == nil || st.Action.Text == "" {
			errs = append(errs, "state action_required has no action.text")
		}
	case SubscriptionPending, SubscriptionActive, SubscriptionPolling:
	default:
		errs = append(errs, fmt.Sprintf("unknown state %q", st.State))
	}
	if len(errs) > 0 {
		return st, errors.New("subscriptions/sync: " + strings.Join(errs, "; "))
	}
	return st, nil
}

// unsubscribe syncs an empty list and expects an empty result.
func (c *Checker) unsubscribe(ctx context.Context, conn Caller) error {
	var res SyncResult
	if err := conn.Call(ctx, MethodSubscriptionsSync, SyncParams{Subscriptions: []Subscription{}}, &res); err != nil {
		return fmt.Errorf("subscriptions/sync with no subscription: %w", err)
	}
	if len(res.Subscriptions) != 0 {
		return fmt.Errorf("subscriptions/sync with no subscription returns %d states", len(res.Subscriptions))
	}
	return nil
}

// webhooks waits for the platform to post to the hook, sends each request
// with webhook/receive, and expects an event. A changed body must give
// invalid.
func (c *Checker) webhooks(ctx context.Context, conn Caller, features []string, synced bool) (string, error) {
	switch {
	case !slices.Contains(features, "webhooks"):
		return "no webhooks feature", nil
	case c.Hooks == nil:
		return "live instance", nil
	case !synced:
		return "no subscription to deliver for", nil
	}
	var reqs []WebhookRequest
	var last *WebhookRequest
	if !c.wait(ctx, checkEchoWait, func() bool {
		reqs = c.Hooks.Deliveries()
		for i := range reqs {
			if !reqs[i].Handshake {
				last = &reqs[i]
			}
		}
		return last != nil
	}) {
		return "", fmt.Errorf("the platform posts no delivery in %s", checkEchoWait)
	}
	c.mu.Lock()
	before := len(c.events)
	c.mu.Unlock()
	for _, req := range reqs {
		if err := conn.Call(ctx, MethodWebhookReceive, req, nil); err != nil {
			return "", fmt.Errorf("webhook/receive %s: %w", req.ID, err)
		}
	}
	if !c.wait(ctx, checkEchoWait, func() bool { return len(c.events) > before }) {
		return "", fmt.Errorf("webhook/receive gives no event in %s", checkEchoWait)
	}
	forged := *last
	forged.ID += "-changed"
	forged.Body = changeOneByte(forged.Body)
	err := conn.Call(ctx, MethodWebhookReceive, forged, nil)
	if !errors.Is(err, &Error{Code: CodeInvalid}) {
		return "", fmt.Errorf("webhook/receive of a changed body returns %v, want invalid", err)
	}
	return "", nil
}

// changeOneByte changes the last letter or digit of body, so a JSON body
// stays valid and only the signature can tell.
func changeOneByte(body string) string {
	b := []byte(body)
	for i := len(b) - 1; i >= 0; i-- {
		c := b[i]
		if ('a' <= c && c <= 'z') || ('A' <= c && c <= 'Z') || ('0' <= c && c <= '9') {
			b[i] = 'x'
			if c == 'x' {
				b[i] = 'y'
			}
			return string(b)
		}
	}
	return body + " "
}
