package artifacts

import (
	"bytes"
	"cmp"
	"context"
	"crypto/rand"
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"slices"
	"strings"
	"sync"
	"time"

	core "github.com/trebi-ai/trebi-artifacts"
	"github.com/trebi-ai/trebi/internal/connectors"
	"github.com/trebi-ai/trebi/internal/connectors/manifest"
	"github.com/trebi-ai/trebi/internal/store"
	"github.com/trebi-ai/trebi/internal/workspaces"
)

// Protocol is the version string of every bridge frame. The contract is
// contract/CONTRACT.md in trebi-artifacts.
const Protocol = core.Protocol

// MaxDownloadBytes is the largest file that a page saves with downloads.save.
const MaxDownloadBytes = core.MaxDownloadBytes

// ErrUnknownProtocol is a frame with a "v" other than Protocol.
var ErrUnknownProtocol = core.ErrUnknownProtocol

// Frame types.
const (
	FrameHello    = core.FrameHello
	FrameReady    = core.FrameReady
	FrameRequest  = core.FrameRequest
	FrameResponse = core.FrameResponse
	FrameError    = core.FrameError
	FrameEvent    = core.FrameEvent
	FrameCancel   = core.FrameCancel
)

// Capability is a bridge capability that a manifest declares.
type Capability = core.Capability

const (
	CapData       = core.CapData
	CapConnectors = core.CapConnectors
	CapDB         = core.CapDB
	CapAsk        = core.CapAsk
	CapDownloads  = core.CapDownloads
	CapAssets     = core.CapAssets
	CapComments   = core.CapComments
	CapUser       = core.CapUser
	CapChat       = core.CapChat
	CapLog        = core.CapLog
)

// bridgeCaps lists the capabilities that the daemon or the host answers, in
// the order of the Ready frame.
//
//nolint:gochecknoglobals // static table, never mutated
var bridgeCaps = []Capability{CapData, CapConnectors, CapDB, CapAsk, CapDownloads, CapAssets, CapComments, CapUser, CapChat}

// Event names. The daemon side or the host sends dataset.changed,
// access.changed, theme, params, comments.changed, snapshot, canvas.play, and
// canvas.stop to the page. The page sends page.ready, page.error, canvas.open,
// canvas.close, comment.focus, and snapshot.result to the host. A board page
// (board.js) sends canvas.close, canvas.link, and canvas.step to the canvas
// viewer that shows it in Play.
const (
	EventDatasetChanged = core.EventDatasetChanged
	EventAccessChanged  = core.EventAccessChanged
	EventTheme          = core.EventTheme
	EventParams         = core.EventParams
	EventPageReady      = core.EventPageReady
	EventPageError      = core.EventPageError
	EventCanvasOpen     = core.EventCanvasOpen
	EventCanvasClose    = core.EventCanvasClose
	EventCanvasPlay     = core.EventCanvasPlay
	EventCanvasStop     = core.EventCanvasStop
	EventCanvasLink     = core.EventCanvasLink
	EventCanvasStep     = core.EventCanvasStep

	EventCommentFocus    = core.EventCommentFocus
	EventCommentsChanged = core.EventCommentsChanged
	EventSnapshot        = core.EventSnapshot
	EventSnapshotResult  = core.EventSnapshotResult
)

// Error codes of a bridge error frame. A code is also the code of the /v1
// error envelope of the same failure.
const (
	CodeNotDeclared    = core.CodeNotDeclared
	CodePendingAccess  = core.CodePendingAccess
	CodeNotAllowed     = core.CodeNotAllowed
	CodeDenied         = core.CodeDenied
	CodeConfirmNeeded  = core.CodeConfirmNeeded
	CodeOperationOff   = core.CodeOperationOff
	CodeRateLimited    = core.CodeRateLimited
	CodeHeld           = core.CodeHeld
	CodeRefused        = core.CodeRefused
	CodeInvalid        = core.CodeInvalid
	CodeOperationError = core.CodeOperationError
	CodeUnavailable    = core.CodeUnavailable
	CodeUnauthorized   = core.CodeUnauthorized
	CodeTooLarge       = core.CodeTooLarge
	CodeConflict       = core.CodeConflict
	// CodeNotPicked: the owner did not pick this write for a guest viewer.
	CodeNotPicked = core.CodeNotPicked
	CodeInUse     = core.CodeInUse
)

// ErrorCodes lists every error code of the protocol.
var ErrorCodes = core.ErrorCodes //nolint:gochecknoglobals // module alias, read-only

// Head is the part that every frame has. A reader decodes it first.
type Head = core.Head

// Hello is the first frame of a page. The host answers with Ready.
type Hello = core.Hello

// Ready is the answer to Hello. Capabilities lists only the declared ones.
type Ready = core.Ready

// ReadyArtifact names the artifact and the version that the page shows.
type ReadyArtifact = core.ReadyArtifact

// Viewer is who looks at the page. Kind is owner, share, export or network.
type Viewer = core.Viewer

// Request is a call from the page. Method is the method inside Capability.
type Request = core.Request

// Response is the result of one Request.
type Response = core.Response

// ErrorFrame is the failure of one Request.
type ErrorFrame = core.ErrorFrame

// BridgeError is the object of the /v1 error envelope.
type BridgeError = core.BridgeError

// Event is a message with no answer. Data depends on Name.
type Event = core.Event

// Cancel withdraws the Request with the same id.
type Cancel = core.Cancel

// Data of the events.
type (
	DatasetChangedData = core.DatasetChangedData
	ThemeData          = core.ThemeData
	PageErrorData      = core.PageErrorData
	CanvasOpenData     = core.CanvasOpenData
	// CanvasPlayData names the board that Play shows. No board starts at the first board.
	CanvasPlayData = core.CanvasPlayData
	// CanvasLinkData is the absolute URL of a link that a person clicked in a board.
	CanvasLinkData = core.CanvasLinkData
	// CanvasStepData moves Play one board: By is 1 or -1.
	CanvasStepData = core.CanvasStepData
	// CommentFocusData names a comment, or a block, that the person clicked.
	CommentFocusData = core.CommentFocusData
	// SnapshotData asks the page for an image of each block, or of the
	// blocks that Blocks names.
	SnapshotData = core.SnapshotData
	// SnapshotResultData answers a SnapshotData with an image for each block id.
	SnapshotResultData = core.SnapshotResultData
)

// BridgeCall is the body of POST /v1/artifacts/{id}/bridge. It holds Hello or
// Request.
type BridgeCall = core.BridgeCall

// ConfirmCall is the body of POST /v1/artifacts/{id}/bridge/confirm.
// Decision is once, always or deny.
type ConfirmCall = core.ConfirmCall

// Decisions of a ConfirmCall.
const (
	DecisionOnce   = core.DecisionOnce
	DecisionAlways = core.DecisionAlways
	DecisionDeny   = core.DecisionDeny
)

// ConfirmDenied is the answer to a ConfirmCall with the decision deny.
type ConfirmDenied = core.ConfirmDenied

// Confirm is in the details of a 409 confirm_required. The values come from
// the daemon. Display only repeats the hints of the page.
type Confirm = core.Confirm

// Display holds the hints of a page for the confirm dialog.
type Display = core.Display

// ConnectorsCallArgs is the args of connectors.call. SaveAs names a dataset
// that stores the rows of the result.
type ConnectorsCallArgs = core.ConnectorsCallArgs

// ConnectorsCallResult is the result of connectors.call.
type ConnectorsCallResult = connectors.CallResult

// ConnectorsListResult is the result of connectors.list. The method has no
// args.
type ConnectorsListResult struct {
	Operations []DeclaredOp `json:"operations"`
}

// DeclaredOp is an operation that the manifest declares. Access is pending,
// allowed or denied. Gate is the state of the operation of the connection.
type DeclaredOp struct {
	Connection string           `json:"connection"`
	Operation  string           `json:"operation"`
	Label      string           `json:"label"`
	Write      bool             `json:"write"`
	Access     string           `json:"access"`
	Gate       manifest.OpState `json:"gate"`
}

// DBRecord is one document of a collection. The daemon takes the viewer from
// the link, so no frame has it.
type DBRecord = core.DBRecord

// Arguments and results of the db methods.
type (
	DBGetArgs = core.DBGetArgs
	// DBGetResult has a null record when the key does not exist.
	DBGetResult = core.DBGetResult
	// DBPutArgs creates or replaces a document. A set IfRevision must match
	// the stored revision, else the call fails with conflict. Zero means that
	// the document must not exist.
	DBPutArgs      = core.DBPutArgs
	DBListArgs     = core.DBListArgs
	DBListResult   = core.DBListResult
	DBDeleteArgs   = core.DBDeleteArgs
	DBDeleteResult = core.DBDeleteResult
)

// Ask formats.
const (
	AskText = core.AskText
	AskJSON = core.AskJSON
)

// AskArgs is the args of ask.ask. Format is text or json. This is the twin of
// the type in trebi-artifacts: the same JSON, with the behavior here.
type AskArgs struct {
	Prompt string          `json:"prompt"`
	Data   json.RawMessage `json:"data,omitempty"`
	Format string          `json:"format,omitempty"`
}

// AskReply has Text for the format text and JSON for the format json.
type AskReply = core.AskReply

// Arguments and results of the data methods. data.list has no args.
type (
	DataListResult  = core.DataListResult
	DataRefreshArgs = core.DataRefreshArgs
	DataAppendArgs  = core.DataAppendArgs
)

// DownloadsSaveArgs is the args of downloads.save. The host handles it alone.
// The content is at most MaxDownloadBytes.
type DownloadsSaveArgs = core.DownloadsSaveArgs

// DownloadsSaveResult is the answer after the person chose a place.
type DownloadsSaveResult = core.DownloadsSaveResult

// Arguments and results of the assets, comments and user methods.
type (
	// AssetsPutArgs uploads one file. The content is at most MaxDownloadBytes.
	AssetsPutArgs      = core.AssetsPutArgs
	AssetsPutResult    = core.AssetsPutResult
	AssetsListResult   = core.AssetsListResult
	CommentsListArgs   = core.CommentsListArgs
	CommentsListResult = core.CommentsListResult
	CommentsAddArgs    = core.CommentsAddArgs
	// UserGetResult is who looks at the page. Role is owner here and viewer
	// on a share or on the private network.
	UserGetResult = core.UserGetResult
)

// ErrUnavailable is a call to a capability that this daemon does not serve yet.
var ErrUnavailable = core.ErrUnavailable

// RateLimitError is a call that comes too soon after the last ones.
type RateLimitError = core.RateLimitError

// ConfirmRequiredError is a call that waits for the person. The host shows
// Confirm in its dialog and answers with Bridge.Confirm.
type ConfirmRequiredError = core.ConfirmRequiredError

// Limits of one artifact.
const (
	readsPerMinute     = 60
	writesPerMinute    = 10
	writesPerDay       = 100
	dbWritesPerMinute  = 120
	assetsPerMinute    = 20
	commentsPerMinute  = 30
	logLinesPerMinute  = 60 // for each viewer of an app
	logEventsPerMinute = 120
	sendsPerMinute     = 10
	denyLimit          = 3 // denials within denyWindow that stop the writes for denyOff
	denyWindow         = 10 * time.Minute
	denyOff            = 10 * time.Minute

	confirmTTL  = 5 * time.Minute
	maxConfirms = 20 // open confirms of one artifact
)

type rate struct {
	n   int
	per time.Duration
}

// limiter counts the calls of each key in sliding windows.
type limiter struct {
	mu   sync.Mutex
	hits map[string][]time.Time
	off  map[string]time.Time
}

// Limiter is the sliding window count for a caller outside this package.
type Limiter struct{ l limiter }

// Allow records a call of key when fewer than n calls came within per. Else it returns a *RateLimitError.
func (l *Limiter) Allow(key string, n int, per time.Duration) error {
	return l.l.allow(key, time.Now(), rate{n, per})
}

// allow records a call of key when every rule has room. Else it returns a
// *RateLimitError. A key in a lockout (see strike) allows nothing.
func (l *limiter) allow(key string, now time.Time, rules ...rate) error {
	l.mu.Lock()
	defer l.mu.Unlock()
	if l.hits == nil {
		l.hits = map[string][]time.Time{}
	}
	if until, ok := l.off[key]; ok {
		if now.Before(until) {
			return &RateLimitError{RetryAfter: until.Sub(now)}
		}
		delete(l.off, key)
	}
	var longest time.Duration
	for _, r := range rules {
		longest = max(longest, r.per)
	}
	h := slices.DeleteFunc(l.hits[key], func(t time.Time) bool { return now.Sub(t) >= longest })
	for _, r := range rules {
		in := 0
		var oldest time.Time
		for _, t := range h {
			if now.Sub(t) < r.per {
				if in == 0 {
					oldest = t
				}
				in++
			}
		}
		if in >= r.n {
			l.hits[key] = h
			return &RateLimitError{RetryAfter: oldest.Add(r.per).Sub(now)}
		}
	}
	l.hits[key] = append(h, now)
	return nil
}

// strike records one denial for key. After n denials within the window, the
// key allows nothing for off.
func (l *limiter) strike(key string, now time.Time, n int, within, off time.Duration) {
	l.mu.Lock()
	defer l.mu.Unlock()
	sk := key + "#strike"
	h := slices.DeleteFunc(l.hits[sk], func(t time.Time) bool { return now.Sub(t) >= within })
	h = append(h, now)
	if l.hits == nil {
		l.hits = map[string][]time.Time{}
	}
	if len(h) < n {
		l.hits[sk] = h
		return
	}
	delete(l.hits, sk)
	if l.off == nil {
		l.off = map[string]time.Time{}
	}
	l.off[key] = now.Add(off)
}

// pendingCall is a call that waits for the person. The input stays here, so
// the page cannot change the call after the person decides.
type pendingCall struct {
	id        string
	artifact  string
	requestID string
	version   int
	workspace string
	ref       OpRef
	read      bool
	input     map[string]any
	saveAs    string
	sender    workspaces.Sender
	viewer    string // "" is the owner
	share     string // the id of the share of a viewer
	expires   time.Time
	created   time.Time
}

// confirms holds the open confirms of every artifact.
type confirms struct {
	mu   sync.Mutex
	byID map[string]*pendingCall
}

// put stores p and drops the expired confirms. An artifact keeps at most
// maxConfirms; the oldest goes first.
func (c *confirms) put(p *pendingCall, now time.Time) {
	c.mu.Lock()
	defer c.mu.Unlock()
	if c.byID == nil {
		c.byID = map[string]*pendingCall{}
	}
	var mine []*pendingCall
	for id, q := range c.byID {
		switch {
		case !now.Before(q.expires):
			delete(c.byID, id)
		case q.artifact == p.artifact:
			mine = append(mine, q)
		}
	}
	slices.SortFunc(mine, func(a, b *pendingCall) int { return a.created.Compare(b.created) })
	for len(mine) >= maxConfirms {
		delete(c.byID, mine[0].id)
		mine = mine[1:]
	}
	c.byID[p.id] = p
}

// take removes and returns the confirm id of artifact. A confirm answers once.
func (c *confirms) take(id, artifact string, now time.Time) (*pendingCall, bool) {
	c.mu.Lock()
	defer c.mu.Unlock()
	p, ok := c.byID[id]
	if !ok || p.artifact != artifact {
		return nil, false
	}
	delete(c.byID, id)
	return p, now.Before(p.expires)
}

// Bridge answers the calls that the host shell makes for the page of an
// artifact. ops runs the connection operations. Build one for each request;
// the limits and the open confirms live on the Service. The frames go through
// the bridge of the module, and the capabilities of trebi are its handlers.
type Bridge struct {
	svc    *Service
	ops    Operations
	model  Model        // nil: ask is unavailable
	module *core.Bridge // nil when the service has no link key: then no page opens
	share  *Share       // the share of a share bridge: its handlers apply its rules
	p      *page        // the page of this request, once loaded
	viewer *AppViewer   // the person who opens a page of an app on the app address
	chats  Chatter      // nil: chat is unavailable
	logs   PageLogger   // nil: log is unavailable
	trace  string       // the request of the page, for logs
}

// Chatter answers the chat calls of a page of an app. It owns the rules of the viewers.
type Chatter interface {
	Call(ctx context.Context, p AppPage, method string, args json.RawMessage) (any, error)
}

// WithChat sets the chats of the apps.
func (b *Bridge) WithChat(c Chatter) *Bridge {
	b.chats = c
	return b
}

// PageLogger takes what a page of an app sends about its use, and gives the count of the lines that it took. It never waits.
type PageLogger interface {
	TakePage(p AppPage, trace string, in core.LogWriteArgs) int
}

// WithLog sets the log of the apps. trace names the request of the page.
func (b *Bridge) WithLog(l PageLogger, trace string) *Bridge {
	b.logs, b.trace = l, trace
	return b
}

// Bridge returns a bridge over ops. m answers the ask capability.
func (s *Service) Bridge(ops Operations, m Model) *Bridge { return &Bridge{svc: s, ops: ops, model: m} }

// Hello opens the page of artifact id and returns the Ready frame. The
// capabilities are the ones that trebi.json declares.
func (b *Bridge) Hello(ctx context.Context, artifactID string, c BridgeCall) (Ready, error) {
	// An app token becomes a cap first: open and the module both read it.
	cap, err := b.appCap(artifactID, c.Cap)
	if err != nil {
		return Ready{}, err
	}
	c.Cap = cap
	p, err := b.open(ctx, artifactID, c.Cap)
	if err != nil {
		return Ready{}, err
	}
	if c.Hello == nil {
		return Ready{}, invalid("hello", "is required")
	}
	module := b.bridge()
	if module == nil {
		return Ready{}, ErrUnauthorized
	}
	ready, err := module.Hello(ctx, c.Cap, *c.Hello)
	if err != nil {
		return Ready{}, err
	}
	// The host shell saves the downloads of a page itself, so the module lists
	// that capability always. The daemon lists it only when trebi.json declares it.
	if !slices.Contains(p.declared(), CapDownloads) {
		ready.Capabilities = slices.DeleteFunc(ready.Capabilities, func(c Capability) bool { return c == CapDownloads })
	}
	// The records of an app answer on the app address only, so another page has no db.
	if p.manifest.Records != nil && b.viewer == nil {
		ready.Capabilities = slices.DeleteFunc(ready.Capabilities, func(c Capability) bool { return c == CapDB })
	}
	// The module reads the viewer of the cap, which does not name a person.
	if v := b.viewer; v != nil && (v.Person != "" || v.Remote) {
		p.app = v
		ready.Viewer = p.viewer()
	}
	return ready, nil
}

// Call runs one request of the page. The checks run in this order: the link,
// the capability, the operation, the access, the limit.
func (b *Bridge) Call(ctx context.Context, artifactID string, c BridgeCall) (Response, error) {
	// An app token becomes a cap first: cap and the module both read it.
	cap, err := b.appCap(artifactID, c.Cap)
	if err != nil {
		return Response{}, err
	}
	c.Cap = cap
	if _, err := b.cap(artifactID, c.Cap); err != nil {
		return Response{}, err
	}
	if c.Request == nil {
		return Response{}, invalid("request", "is required")
	}
	module := b.bridge()
	if module == nil {
		return Response{}, ErrUnauthorized
	}
	return module.Call(ctx, c.Cap, *c.Request)
}

// AppViewer is the person who opens a page of an app on the app address. ID is
// person:<name> or guest:<session id>, and "" on this machine. Person is the
// Trebi person, or "" for a guest. Role is admin, member, or guest. Remote is a
// browser of the private network or a phone.
type AppViewer struct {
	ID, Person, Role        string
	Guest, ReadOnly, Remote bool
}

// Network reports whether v is on the private network or on a phone.
func (v *AppViewer) Network() bool { return v != nil && v.Remote }

// AppPage is a page of an app on the app address: the version that the
// listener serves, and the person who opens it.
type AppPage struct {
	ArtifactID string
	N          int
	Viewer     AppViewer
}

// AppHello opens the page of an app on the app address for p and returns the
// Ready frame. The listener of the apps calls it: it knows the person from
// the request, so the body carries no content link. Each call gets a cap in
// memory, and the checks of a page apply as for a content link. With no link
// key, the answer is ErrUnavailable.
func (b *Bridge) AppHello(ctx context.Context, p AppPage, c BridgeCall) (Ready, error) {
	token, err := b.appPageCap(p)
	if err != nil {
		return Ready{}, err
	}
	c.Cap = token
	return b.Hello(ctx, p.ArtifactID, c)
}

// AppCall runs one request of a page of an app on the app address, as AppHello
// opens it.
func (b *Bridge) AppCall(ctx context.Context, p AppPage, c BridgeCall) (Response, error) {
	token, err := b.appPageCap(p)
	if err != nil {
		return Response{}, err
	}
	c.Cap = token
	return b.Call(ctx, p.ArtifactID, c)
}

// Confirm answers a call that waits for the person. once runs the stored
// call. always does the same and sets the mode of the operation to allow for
// this artifact. deny runs nothing and returns ErrDenied. An unknown or
// expired confirm gives ErrNotFound. An app token gives ErrForbidden: a
// person confirms a write, and the app is not the person.
func (b *Bridge) Confirm(ctx context.Context, artifactID string, c ConfirmCall) (Response, error) {
	if strings.HasPrefix(c.Cap, AppTokenPrefix) {
		return Response{}, fmt.Errorf("%w: a person confirms the write of an app", ErrForbidden)
	}
	p, err := b.open(ctx, artifactID, c.Cap)
	if err != nil {
		return Response{}, err
	}
	if !slices.Contains([]string{DecisionOnce, DecisionAlways, DecisionDeny}, c.Decision) {
		return Response{}, invalid("decision", "must be %s, %s or %s", DecisionOnce, DecisionAlways, DecisionDeny)
	}
	pc, ok := b.svc.pending.take(c.ConfirmID, p.a.ID, b.svc.now())
	if !ok {
		return Response{}, fmt.Errorf("%w: the confirm is unknown or has expired", ErrNotFound)
	}
	if c.Decision == DecisionDeny {
		b.svc.lim.strike(p.a.ID+"|write", b.svc.now(), denyLimit, denyWindow, denyOff)
		if !pc.read {
			b.svc.called(ctx, pc.calledOp(), "denied", 0)
		}
		return Response{}, ErrDenied
	}
	if _, err := b.svc.allowed(ctx, p.a.ID, pc.ref); err != nil {
		return Response{}, err
	}
	if c.Decision == DecisionAlways && pc.ref.Write {
		if _, err := b.svc.SetAccess(ctx, p.a.ID, SetAccessOpts{Connection: pc.ref.Connection, Operation: pc.ref.Operation, Mode: ModeAllow, By: OriginUser}); err != nil {
			return Response{}, err
		}
	}
	res, err := b.run(ctx, pc, true)
	if err != nil {
		return Response{}, err
	}
	if err := b.save(ctx, pc, res); err != nil {
		return Response{}, err
	}
	return respond(pc.requestID, res)
}

// chat is the chat capability. Only a page on the app address has it.
func (b *Bridge) chat(ctx context.Context, p page, req *Request) (any, error) {
	if b.viewer == nil {
		return nil, &NotDeclaredError{Capability: string(CapChat)}
	}
	if b.chats == nil {
		return nil, ErrUnavailable
	}
	return b.chats.Call(ctx, AppPage{ArtifactID: p.a.ID, N: p.cap.N, Viewer: *b.viewer}, req.Method, req.Args)
}

// log is the log capability. Only a page on the app address has it. A viewer
// over the limit loses the lines, and the log gets one log.dropped line a minute.
func (b *Bridge) log(ctx context.Context, p page, req *Request) (any, error) {
	if b.viewer == nil {
		return nil, &NotDeclaredError{Capability: string(CapLog)}
	}
	if b.logs == nil {
		return nil, ErrUnavailable
	}
	if req.Method != core.LogWrite {
		return nil, invalid("method", "log has no method %q", req.Method)
	}
	var args core.LogWriteArgs
	if err := decodeArgs(req.Args, &args); err != nil {
		return nil, err
	}
	if err := args.Check(); err != nil {
		return nil, err
	}
	key, now := p.a.ID+"|log|"+cmp.Or(b.viewer.ID, "owner"), b.svc.now()
	fits := func(key string, count, most int) (n int, full error) {
		for ; n < count; n++ {
			if full = b.svc.lim.allow(key, now, rate{most, time.Minute}); full != nil {
				break
			}
		}
		return n, full
	}
	lines, full := fits(key, len(args.Lines), logLinesPerMinute)
	events, fullEvents := fits(key+"|events", len(args.Events), logEventsPerMinute)
	lost := len(args.Lines) - lines
	args.Dropped += lost + len(args.Events) - events
	args.Lines, args.Events = args.Lines[:lines], args.Events[:events]
	if lost > 0 && b.svc.lim.allow(key+"|dropped", now, rate{1, time.Minute}) == nil {
		args.Lines = append(args.Lines, core.PageLogLine{Level: "warn", Event: "log.dropped", Msg: "The page wrote too many lines.",
			Fields: json.RawMessage(fmt.Sprintf(`{"count":%d}`, lost))})
	}
	n := b.logs.TakePage(AppPage{ArtifactID: p.a.ID, N: p.cap.N, Viewer: *b.viewer}, b.trace, args)
	if err := cmp.Or(full, fullEvents); err != nil && lines+events == 0 {
		return nil, err
	}
	return core.LogWriteResult{Accepted: min(n, lines)}, nil
}

// appPageCap mints the cap of a page of an app for p and keeps its viewer on
// the bridge. The cap never leaves the daemon: the person comes from the
// request, and not from the page. The cap of a remote viewer has the mark of
// the private network, so that the rules of the network apply to the page.
func (b *Bridge) appPageCap(p AppPage) (string, error) {
	if b.svc.linker == nil {
		return "", ErrUnavailable
	}
	now := time.Now() // the linker checks the expiry against the clock of the system
	b.viewer = &p.Viewer
	viewer := p.Viewer.ID
	if p.Viewer.Remote {
		viewer = core.NetworkViewer(viewer)
	}
	return b.svc.linker.Mint(Cap{ArtifactID: p.ArtifactID, N: p.N, Viewer: viewer, Expires: now.Add(appCapTTL)}), nil
}

// page is what a content link, a share, or an app address opens: the
// artifact, the version that the page runs, its manifest, and the share of a
// viewer.
type page struct {
	a        Artifact
	cap      Cap
	manifest Manifest
	share    *Share     // set for a viewer of a hosted share
	app      *AppViewer // set for a page of an app on the app address
}

// viewer is the owner, the viewers of a hosted share as one viewer, or the
// viewer of a page of an app as person:<name> or guest:<session id>. A remote
// viewer is never the owner.
func (p page) viewer() Viewer {
	if p.share != nil {
		return Viewer{Kind: "share", ID: shareViewer(p.share.ID)}
	}
	if v := p.app; v != nil && v.Remote {
		return Viewer{Kind: core.ViewerNetwork, ID: v.ID}
	}
	if v := p.app; v != nil && v.Person != "" {
		return Viewer{Kind: "owner", ID: "person:" + v.Person}
	}
	return Viewer{Kind: "owner", ID: "owner"}
}

// declared lists the capabilities that the manifest names. A doc page has
// comments and user with no declaration. A page of an app description has
// user with no declaration.
func (p page) declared() []Capability {
	out := []Capability{}
	for _, c := range bridgeCaps {
		_, named := p.manifest.Capabilities[string(c)]
		free := (p.manifest.Type == KindDoc && (c == CapComments || c == CapUser)) ||
			(c == CapUser && p.manifest.Schema == AppSchema)
		if named || free {
			out = append(out, c)
		}
	}
	return out
}

// checkNetwork applies the rules of a viewer of the private network to a
// request, as the rules of a share viewer with no picked action: no ask, and
// no write of a connection. A read of a connection passes, and db passes in
// both scopes. A read-only viewer writes nothing.
func (p page) checkNetwork(req *Request) error {
	if p.app != nil && p.app.ReadOnly && writes(req) {
		return fmt.Errorf("%w: you can only read the data of this app", ErrNotAllowed)
	}
	switch req.Capability {
	case CapAsk:
		return fmt.Errorf("%w: ask is off for a viewer on the private network", ErrNotAllowed)
	case CapConnectors:
		if req.Method != "call" {
			return nil
		}
		var args ConnectorsCallArgs
		_ = json.Unmarshal(req.Args, &args) // the method checks the args
		read, write := p.manifest.ConnectorOp(OpRef{Connection: args.Connection, Operation: args.Operation})
		if write && !read {
			return &ShareRefusedError{Code: CodeNotPicked, Message: "The owner of this app does not allow changes from the private network."}
		}
	}
	return nil
}

// writes reports whether req changes stored data. A connection has its own rule.
func writes(req *Request) bool {
	switch req.Capability {
	case CapDB:
		return req.Method == "put" || req.Method == "delete"
	case CapAssets, CapComments:
		return req.Method != "list"
	}
	return false
}

// bridge returns the module bridge of b. Its handlers are the capabilities of
// trebi, behind the gate of the share for a share bridge. It is nil when the
// service has no link key.
func (b *Bridge) bridge() *core.Bridge {
	if b.module == nil && b.svc.linkKey != nil {
		h, err := core.NewHost(hostStore{b.svc}, b.svc.linkKey, core.HostOptions{Builds: hostStore{b.svc}, Handlers: b.handlers()})
		if err == nil { // WithHost checked the key
			b.module = h.Bridge()
		}
	}
	return b.module
}

// cap checks the content link token for artifact id.
func (b *Bridge) cap(id, token string) (Cap, error) {
	if b.svc.linker == nil || token == "" {
		return Cap{}, ErrUnauthorized
	}
	c, err := b.svc.linker.Verify(token)
	if err != nil || c.ArtifactID != id {
		return Cap{}, ErrUnauthorized
	}
	return c, nil
}

// appCapTTL is how long the cap of an app token or of a page of an app works. Each call gets a new cap.
const appCapTTL = 5 * time.Minute

// appCap replaces an app token with a short cap for artifact id: the running
// version of the app, for the viewer app:<name>. The link key signs the cap,
// so the checks of a page then apply: the declared capabilities, the access
// table, the limits, and the daily ask budget. A token that this daemon did
// not mint, or that it minted for another artifact, gives ErrUnauthorized.
// The same holds with no link key or no resolver. Any other token comes back
// as it is.
func (b *Bridge) appCap(id, token string) (string, error) {
	if !strings.HasPrefix(token, AppTokenPrefix) {
		return token, nil
	}
	if b.svc.appTokens == nil || b.svc.linker == nil {
		return "", ErrUnauthorized
	}
	g, ok := b.svc.appTokens.Resolve(token)
	if !ok || g.ArtifactID != id {
		return "", ErrUnauthorized
	}
	now := time.Now() // the linker checks the expiry against the clock of the system
	return b.svc.linker.Mint(Cap{ArtifactID: id, N: g.N, Viewer: "app:" + g.Name, Expires: now.Add(appCapTTL)}), nil
}

// open checks the content link token for artifact id and loads the page.
func (b *Bridge) open(ctx context.Context, id, token string) (page, error) {
	c, err := b.cap(id, token)
	if err != nil {
		return page{}, err
	}
	a, err := b.svc.Get(ctx, id)
	if err != nil {
		return page{}, err
	}
	v, err := b.svc.Version(ctx, id, c.N)
	if err != nil {
		return page{}, err
	}
	p := page{a: a, cap: c}
	if v.Manifest != nil {
		p.manifest = *v.Manifest
	}
	return p, nil
}

func respond(id string, result any) (Response, error) {
	raw, err := json.Marshal(result)
	if err != nil {
		return Response{}, err
	}
	return Response{V: Protocol, Type: FrameResponse, ID: id, Result: raw}, nil
}

// capability is the body of one capability of the bridge: what its handler
// runs.
type capability func(ctx context.Context, p page, req *Request) (any, error)

// handler adapts the body of a capability of trebi to a handler of the module.
type handler struct {
	b    *Bridge
	body capability
}

// Handle loads the page of the request and runs the body.
func (h handler) Handle(ctx context.Context, cp core.Page, req core.Request) (any, error) {
	p, err := h.b.pageOf(ctx, cp)
	if err != nil {
		return nil, err
	}
	return h.body(ctx, p, &req)
}

// handlers lists the capabilities of trebi as the handlers of the module
// bridge. downloads stays in the host shell, so it has none. A share bridge
// puts its gate before each one, and a viewer of the private network puts
// the gate of the network before each one.
func (b *Bridge) handlers() map[Capability]core.Handler {
	out := map[Capability]core.Handler{
		CapData:       handler{b: b, body: b.data},
		CapConnectors: handler{b: b, body: b.connectors},
		CapDB:         handler{b: b, body: b.db},
		CapAsk:        handler{b: b, body: b.ask},
		CapChat:       handler{b: b, body: b.chat},
		CapLog:        handler{b: b, body: b.log},
		CapAssets:     handler{b: b, body: b.assets},
		CapComments:   handler{b: b, body: b.comments},
		CapUser:       handler{b: b, body: func(ctx context.Context, p page, req *Request) (any, error) { return b.user(p, req) }},
	}
	if b.share != nil {
		for c, h := range out {
			out[c] = shareGate{b: b, next: h}
		}
	}
	if b.viewer.Network() {
		for c, h := range out {
			out[c] = networkGate{b: b, next: h}
		}
	}
	return out
}

// pageOf gives the page of the trebi handlers for the page cp of the module:
// the artifact row, the manifest, and the share of a share bridge. A bridge
// loads it once.
func (b *Bridge) pageOf(ctx context.Context, cp core.Page) (page, error) {
	if b.p != nil {
		return *b.p, nil
	}
	a, err := b.svc.Get(ctx, cp.Version.ArtifactID)
	if err != nil {
		return page{}, err
	}
	p := page{a: a, cap: cp.Cap, share: b.share, app: b.viewer}
	if cp.Version.Manifest != nil {
		p.manifest = *cp.Version.Manifest
	}
	b.p = &p
	return p, nil
}

// shareGate applies the rules of a share before the handler of a capability:
// a page of a share reads, and writes only what the owner picked.
type shareGate struct {
	b    *Bridge
	next core.Handler
}

// Handle checks the rules of the share, then runs the handler.
func (g shareGate) Handle(ctx context.Context, cp core.Page, req core.Request) (any, error) {
	p, err := g.b.pageOf(ctx, cp)
	if err != nil {
		return nil, err
	}
	if err := p.checkShare(&req); err != nil {
		return nil, err
	}
	return g.next.Handle(ctx, cp, req)
}

// networkGate applies the rules of the private network before the handler of
// a capability: a person of the network reads and keeps records, and changes
// nothing else.
type networkGate struct {
	b    *Bridge
	next core.Handler
}

// Handle checks the rules of the private network, then runs the handler.
func (g networkGate) Handle(ctx context.Context, cp core.Page, req core.Request) (any, error) {
	p, err := g.b.pageOf(ctx, cp)
	if err != nil {
		return nil, err
	}
	if err := p.checkNetwork(&req); err != nil {
		return nil, err
	}
	return g.next.Handle(ctx, cp, req)
}

func (b *Bridge) connectors(ctx context.Context, p page, req *Request) (any, error) {
	switch req.Method {
	case "list":
		return b.list(ctx, p)
	case "call":
		return b.call(ctx, p, req)
	}
	return nil, invalid("method", "connectors has no method %q", req.Method)
}

// list returns the operations of the manifest with their access.
func (b *Bridge) list(ctx context.Context, p page) (ConnectorsListResult, error) {
	if err := b.svc.lim.allow(p.a.ID+"|read", b.svc.now(), rate{readsPerMinute, time.Minute}); err != nil {
		return ConnectorsListResult{}, err
	}
	grants, err := b.svc.Access(ctx, p.a.ID)
	if err != nil {
		return ConnectorsListResult{}, err
	}
	out := ConnectorsListResult{Operations: []DeclaredOp{}}
	for _, ref := range p.manifest.ConnectorOps() {
		d := DeclaredOp{Connection: ref.Connection, Operation: ref.Operation, Label: ref.Operation, Write: ref.Write, Access: AccessPending}
		if at := slices.IndexFunc(grants, func(g Grant) bool { return g.Connection == ref.Connection && g.Operation == ref.Operation }); at >= 0 {
			g := grants[at]
			d.Label, d.Access, d.Gate = g.OperationLabel, g.State, g.Gate
		}
		out.Operations = append(out.Operations, d)
	}
	return out, nil
}

// call runs connectors.call. A write that needs the person is stored and
// answered with *ConfirmRequiredError.
func (b *Bridge) call(ctx context.Context, p page, req *Request) (any, error) {
	var args ConnectorsCallArgs
	if err := decodeArgs(req.Args, &args); err != nil {
		return nil, err
	}
	if args.Connection == "" || args.Operation == "" {
		return nil, invalid("args", "connection and operation are required")
	}
	ref := OpRef{Connection: args.Connection, Operation: args.Operation}
	read, write := p.manifest.ConnectorOp(ref)
	if !read && !write {
		return nil, &NotDeclaredError{Capability: string(CapConnectors), Name: ref.Key()}
	}
	ref.Write = write && !read
	if args.SaveAs != "" {
		specs := datasetSpecs(&p.manifest) // the save checked the manifest
		if spec, ok := specs[args.SaveAs]; !ok || !spec.Write {
			return nil, &NotDeclaredError{Capability: string(CapData), Name: args.SaveAs + ".write"}
		}
	}
	grant, err := b.svc.allowed(ctx, p.a.ID, ref)
	if err != nil {
		return nil, err
	}
	pc := &pendingCall{artifact: p.a.ID, requestID: req.ID, version: p.cap.N, workspace: p.a.Workspace,
		ref: ref, read: read, input: args.Input, saveAs: args.SaveAs, sender: b.svc.ownerSender(ctx, p.a), viewer: p.viewer().ID}
	if p.share != nil {
		pc.share = p.share.ID
	}
	now := b.svc.now()
	if ref.Write {
		err = b.svc.lim.allow(p.a.ID+"|write", now, rate{writesPerMinute, time.Minute}, rate{writesPerDay, 24 * time.Hour})
	} else {
		err = b.svc.lim.allow(p.a.ID+"|read", now, rate{readsPerMinute, time.Minute})
	}
	if err != nil {
		if ref.Write {
			b.svc.called(ctx, pc.calledOp(), "rate_limited", 0)
		}
		return nil, err
	}
	// The owner picked this write for the share, and the shell of the viewer asked the viewer.
	confirmed := grant.Mode == ModeAllow || (p.share != nil && ref.Write)
	res, err := b.run(ctx, pc, confirmed)
	var need *connectors.ConfirmError
	if errors.As(err, &need) && p.share != nil {
		return nil, fmt.Errorf("%w: the owner must allow this operation on the machine first", ErrNotAllowed)
	}
	if errors.As(err, &need) {
		return nil, b.keep(ctx, p, pc, need, grant, args.Display)
	}
	if err != nil {
		return res, err
	}
	return res, b.save(ctx, pc, res)
}

// save keeps the rows of a result in the dataset that save_as names.
func (b *Bridge) save(ctx context.Context, pc *pendingCall, res connectors.CallResult) error {
	if pc.saveAs == "" {
		return nil
	}
	_, err := b.svc.SaveRows(ctx, pc.artifact, pc.saveAs, res, ReasonWrite, pageActor)
	return err
}

// dbCall holds what the methods of one db request share.
type dbCall struct {
	b      *Bridge
	p      page
	ev     calledEvent
	coll   string
	viewer string
	write  bool
	types  map[string]json.RawMessage // the record types; nil for page documents
}

// scope checks name against the manifest and sets the viewer of the documents.
func (c *dbCall) scope(name string) error {
	if c.types != nil {
		if _, ok := c.types[name]; !ok {
			return &NotDeclaredError{Capability: string(CapDB), Name: name}
		}
		c.coll, c.ev.Operation = name, name
		return nil
	}
	scopes := collectionsOf(&c.p.manifest)
	sc, ok := scopes[name]
	if !ok {
		return &NotDeclaredError{Capability: string(CapDB), Name: name}
	}
	c.coll, c.ev.Operation = name, name
	if sc == ScopeViewer {
		c.viewer = c.p.viewer().ID
	}
	return nil
}

// allow takes one call from the limit of the artifact.
func (c *dbCall) allow(ctx context.Context) error {
	var err error
	if c.write {
		err = c.b.svc.lim.allow(c.p.a.ID+"|dbwrite", c.b.svc.now(), rate{dbWritesPerMinute, time.Minute})
		if err != nil {
			c.b.svc.called(ctx, c.ev, "rate_limited", 0)
		}
		return err
	}
	return c.b.svc.lim.allow(c.p.a.ID+"|read", c.b.svc.now(), rate{readsPerMinute, time.Minute})
}

// done records the outcome of a write.
func (c *dbCall) done(ctx context.Context, start time.Time, err error) {
	if !c.write {
		return
	}
	outcome := "ok"
	if err != nil {
		outcome = "failed"
	}
	c.b.svc.called(ctx, c.ev, outcome, time.Since(start))
}

// dbRun reads the args of a request, checks the collection and the limit,
// and runs fn.
func dbRun[A any](ctx context.Context, c *dbCall, req *Request, collection func(A) string, fn func(A) (any, error)) (any, error) {
	var a A
	if err := decodeArgs(req.Args, &a); err != nil {
		return nil, err
	}
	if err := c.scope(collection(a)); err != nil {
		return nil, err
	}
	if err := c.allow(ctx); err != nil {
		return nil, err
	}
	start := time.Now()
	res, err := fn(a)
	c.done(ctx, start, err)
	return res, err
}

// db runs one method of the db capability. A page of an app with records
// reads and writes the records, and any other page its own documents.
func (b *Bridge) db(ctx context.Context, p page, req *Request) (any, error) {
	c := &dbCall{b: b, p: p, write: req.Method == "put" || req.Method == "delete",
		ev: calledEvent{Artifact: p.a.ID, Workspace: p.a.Workspace, Viewer: p.viewer().ID, Version: p.cap.N, Capability: CapDB, Method: req.Method}}
	var store AppRecords = pageDocs{c}
	v := b.viewer
	if v == nil && strings.HasPrefix(p.cap.Viewer, "app:") {
		v = &AppViewer{} // the service of the app, with its token
	}
	if v != nil && b.svc.appRecords != nil && p.manifest.Records != nil {
		store, c.types = b.svc.appRecords, map[string]json.RawMessage{}
		_ = json.Unmarshal(p.manifest.Records, &c.types) // the save checked the block
	}
	id := p.a.ID
	switch req.Method {
	case "get":
		return dbRun(ctx, c, req, func(a DBGetArgs) string { return a.Collection }, func(a DBGetArgs) (any, error) {
			r, err := store.DBGet(ctx, id, v, c.coll, a.Key)
			return DBGetResult{Record: r}, err
		})
	case "put":
		return dbRun(ctx, c, req, func(a DBPutArgs) string { return a.Collection }, func(a DBPutArgs) (any, error) {
			rev := AnyRevision
			if a.IfRevision != nil {
				rev = *a.IfRevision
			}
			return store.DBPut(ctx, id, v, c.coll, a.Key, a.Doc, rev)
		})
	case "list":
		return dbRun(ctx, c, req, func(a DBListArgs) string { return a.Collection }, func(a DBListArgs) (any, error) {
			return store.DBList(ctx, id, v, c.coll, a.After, a.Limit)
		})
	case "delete":
		return dbRun(ctx, c, req, func(a DBDeleteArgs) string { return a.Collection }, func(a DBDeleteArgs) (any, error) {
			deleted, err := store.DBDelete(ctx, id, v, c.coll, a.Key)
			return DBDeleteResult{Deleted: deleted}, err
		})
	}
	return nil, invalid("method", "db has no method %q", req.Method)
}

// pageDocs is the documents of a page, for the viewer that the scope of the call sets.
type pageDocs struct{ c *dbCall }

func (d pageDocs) DBGet(ctx context.Context, id string, _ *AppViewer, coll, key string) (*DBRecord, error) {
	r, err := d.c.b.svc.RecordGet(ctx, id, coll, d.c.viewer, key)
	if errors.Is(err, ErrNotFound) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	rec := r.dbRecord()
	return &rec, nil
}

func (d pageDocs) DBPut(ctx context.Context, id string, _ *AppViewer, coll, key string, doc json.RawMessage, ifRevision int64) (DBRecord, error) {
	r, err := d.c.b.svc.RecordPut(ctx, id, Record{Collection: coll, Viewer: d.c.viewer, Key: key, Doc: doc}, ifRevision)
	return r.dbRecord(), err
}

func (d pageDocs) DBList(ctx context.Context, id string, _ *AppViewer, coll, after string, limit int) (DBListResult, error) {
	recs, next, err := d.c.b.svc.RecordList(ctx, id, RecordListOpts{Collection: coll, Viewer: &d.c.viewer, After: after, Limit: limit})
	out := DBListResult{Items: make([]DBRecord, len(recs)), NextAfter: next}
	for i, r := range recs {
		out.Items[i] = r.dbRecord()
	}
	return out, err
}

func (d pageDocs) DBDelete(ctx context.Context, id string, _ *AppViewer, coll, key string) (bool, error) {
	err := d.c.b.svc.RecordDelete(ctx, id, coll, d.c.viewer, key)
	if errors.Is(err, ErrNotFound) {
		return false, nil
	}
	return err == nil, err
}

// assets runs one method of the assets capability.
func (b *Bridge) assets(ctx context.Context, p page, req *Request) (any, error) {
	switch req.Method {
	case "list":
		if err := b.svc.lim.allow(p.a.ID+"|read", b.svc.now(), rate{readsPerMinute, time.Minute}); err != nil {
			return nil, err
		}
		list, err := b.svc.Assets(ctx, p.a.ID, p.cap.N)
		return AssetsListResult{Assets: list}, err
	case "put":
		var args AssetsPutArgs
		if err := decodeArgs(req.Args, &args); err != nil {
			return nil, err
		}
		raw, err := base64.StdEncoding.DecodeString(args.ContentBase64)
		if err != nil {
			return nil, invalid("args", "content_base64 is not base64")
		}
		ev := calledEvent{Artifact: p.a.ID, Workspace: p.a.Workspace, Viewer: p.viewer().ID, Version: p.cap.N, Capability: CapAssets, Method: "put"}
		if err := b.svc.lim.allow(p.a.ID+"|asset", b.svc.now(), rate{assetsPerMinute, time.Minute}); err != nil {
			b.svc.called(ctx, ev, "rate_limited", 0)
			return nil, err
		}
		start := time.Now()
		path, err := b.svc.PutAsset(ctx, p.a.ID, Origin{Kind: OriginUser, Author: pageActor, OwnerKind: OwnerAssistant}, args.Name, args.MIME, bytes.NewReader(raw))
		b.svc.called(ctx, ev, map[bool]string{true: "ok", false: "failed"}[err == nil], time.Since(start))
		return AssetsPutResult{Path: path}, err
	}
	return nil, invalid("method", "assets has no method %q", req.Method)
}

// comments runs one method of the comments capability. The page acts for the
// owner. A comment that it sends goes to the owner agent, so sends have a
// tighter limit.
func (b *Bridge) comments(ctx context.Context, p page, req *Request) (any, error) {
	now := b.svc.now()
	switch req.Method {
	case "list":
		var args CommentsListArgs
		if err := decodeArgs(req.Args, &args); err != nil {
			return nil, err
		}
		if err := b.svc.lim.allow(p.a.ID+"|read", now, rate{readsPerMinute, time.Minute}); err != nil {
			return nil, err
		}
		list, err := b.svc.Comments(ctx, p.a.ID, CommentFilter{Version: cmp.Or(args.Version, p.cap.N), State: args.State})
		return CommentsListResult{Comments: list}, err
	case "add":
		var args CommentsAddArgs
		if err := decodeArgs(req.Args, &args); err != nil {
			return nil, err
		}
		if err := b.svc.lim.allow(p.a.ID+"|comment", now, rate{commentsPerMinute, time.Minute}); err != nil {
			return nil, err
		}
		if args.Send {
			if err := b.svc.lim.allow(p.a.ID+"|commentsend", now, rate{sendsPerMinute, time.Minute}); err != nil {
				return nil, err
			}
		}
		return b.svc.AddComment(ctx, nil, CommentOpts{ID: p.a.ID, Version: p.cap.N, ParentID: args.ParentID, Anchor: args.Anchor, Text: args.Text, Send: args.Send})
	}
	return nil, invalid("method", "comments has no method %q", req.Method)
}

// user runs the user capability.
func (b *Bridge) user(p page, req *Request) (any, error) {
	if req.Method != "get" {
		return nil, invalid("method", "user has no method %q", req.Method)
	}
	if p.share != nil {
		return UserGetResult{Name: "viewer", Role: "viewer"}, nil
	}
	if v := b.viewer; v != nil && v.Role != "" {
		return appUser{Name: cmp.Or(v.Person, v.ID, "owner"), Role: v.Role, Person: v.Person, Guest: v.Guest}, nil
	}
	if b.viewer.Network() {
		return UserGetResult{Name: cmp.Or(b.viewer.Person, b.viewer.ID), Role: "viewer"}, nil
	}
	return UserGetResult{Name: p.viewer().ID, Role: p.viewer().Kind}, nil
}

// appUser is user.get for a page of an app. It adds to UserGetResult.
type appUser struct {
	Name   string `json:"name"`
	Role   string `json:"role"`
	Person string `json:"person"`
	Guest  bool   `json:"guest"`
}

// decodeArgs reads the args of a request and refuses an unknown field.
func decodeArgs(raw json.RawMessage, v any) error {
	dec := json.NewDecoder(bytes.NewReader(raw))
	dec.DisallowUnknownFields()
	if err := dec.Decode(v); err != nil {
		return invalid("args", "%s", err.Error())
	}
	return nil
}

// run calls the operation of pc and records the outcome of a write.
func (b *Bridge) run(ctx context.Context, pc *pendingCall, confirmed bool) (connectors.CallResult, error) {
	start := time.Now()
	res, err := b.ops.Call(ctx, connectors.CallOpts{
		Workspace: pc.workspace, Connection: pc.ref.Connection, Operation: pc.ref.Operation, Input: pc.input,
		RequireReadOnly: pc.read,
		Artifact:        &connectors.ArtifactCaller{ID: pc.artifact, Version: pc.version, Viewer: cmp.Or(pc.viewer, "owner"), Share: pc.share, Confirmed: confirmed},
		Caller:          &connectors.Caller{Sender: pc.sender},
	})
	var need *connectors.ConfirmError
	var held *connectors.HeldError
	outcome := "ok"
	switch {
	case errors.As(err, &need):
		outcome = "confirm"
	case errors.As(err, &held):
		outcome = "held"
	case err != nil:
		outcome = "failed"
	}
	if pc.ref.Write {
		b.svc.called(ctx, pc.calledOp(), outcome, time.Since(start))
	}
	return res, err
}

// keep stores the call that waits for the person and returns the error for
// the host. The values of the dialog come from the daemon; display only
// repeats the hints of the page.
func (b *Bridge) keep(ctx context.Context, p page, pc *pendingCall, need *connectors.ConfirmError, g Grant, display *Display) error {
	now := b.svc.now()
	var raw [10]byte
	if _, err := rand.Read(raw[:]); err != nil {
		return err
	}
	pc.id, pc.created, pc.expires = "cf_"+hex.EncodeToString(raw[:]), now, now.Add(confirmTTL)
	b.svc.pending.put(pc, now)
	labels := []Grant{g}
	b.svc.label(ctx, p.a.Workspace, labels)
	c := Confirm{ConfirmID: pc.id, Title: need.Title, Summary: need.Summary, Connection: pc.ref.Connection,
		ConnectionLabel: labels[0].ConnectionLabel, Operation: pc.ref.Operation, OperationLabel: labels[0].OperationLabel,
		Input: pc.input, Display: display, ExpiresAt: pc.expires}
	return &ConfirmRequiredError{Confirm: c}
}

// calledEvent names one write of a page for artifact.called. For a db write,
// Operation is the collection and Connection is empty.
type calledEvent struct {
	Artifact, Workspace, Viewer string
	Version                     int
	Capability                  Capability
	Method                      string
	Connection, Operation       string
}

// called puts artifact.called on the bus.
func (s *Service) called(ctx context.Context, e calledEvent, outcome string, took time.Duration) {
	_, err := s.st.Append(ctx, store.BusEvent{Topic: "artifact.called", Entity: "artifact", EntityID: e.Artifact, Action: "called",
		Attrs: map[string]any{
			"workspace": e.Workspace, "artifact_id": e.Artifact, "version": e.Version, "viewer": e.Viewer, "capability": string(e.Capability),
			"method": e.Method, "connection": e.Connection, "operation": e.Operation, "outcome": outcome, "took_ms": took.Milliseconds(),
		}})
	if err != nil {
		s.log.Warn("artifact called event", "artifact_id", e.Artifact, "err", err)
	}
}

// calledOp is the event of a connector write.
func (pc *pendingCall) calledOp() calledEvent {
	return calledEvent{Artifact: pc.artifact, Workspace: pc.workspace, Viewer: cmp.Or(pc.viewer, "owner"), Version: pc.version, Capability: CapConnectors,
		Method: "call", Connection: pc.ref.Connection, Operation: pc.ref.Operation}
}

// ownerRow is the job row of the owner agent or job of a. It is nil for the
// assistant and for an owner that is gone.
func (s *Service) ownerRow(ctx context.Context, a Artifact) *workspaces.JobRow {
	if (a.OwnerKind != OwnerAgent && a.OwnerKind != OwnerJob) || s.jobs == nil {
		return nil
	}
	row, err := s.jobs.JobByID(ctx, a.OwnerID)
	if err != nil {
		return nil
	}
	return row
}

// ownerName is the name of the owner agent of a, or "".
func (s *Service) ownerName(ctx context.Context, a Artifact) string {
	row := s.ownerRow(ctx, a)
	switch {
	case row == nil:
		return ""
	case a.OwnerKind == OwnerJob:
		return row.OwnerName
	}
	return row.Name
}

// ownerSender is the sender that the contact gate checks for a write of the
// page: the owner of the artifact. An owner that is gone gets an agent with
// no name, which has an empty contact list.
func (s *Service) ownerSender(ctx context.Context, a Artifact) workspaces.Sender {
	if a.OwnerKind == OwnerAssistant {
		return workspaces.Sender{Kind: workspaces.SenderAssistant}
	}
	row := s.ownerRow(ctx, a)
	switch {
	case row == nil:
	case a.OwnerKind == OwnerJob:
		return workspaces.Sender{Kind: workspaces.SenderJob, Agent: row.OwnerName, Job: row.Name}
	default:
		return workspaces.Sender{Kind: workspaces.SenderAgent, Agent: row.Name}
	}
	return workspaces.Sender{Kind: workspaces.SenderAgent}
}
