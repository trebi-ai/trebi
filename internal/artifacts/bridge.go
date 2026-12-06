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
	"sync"
	"time"

	"github.com/trebi-ai/trebi/internal/connectors"
	"github.com/trebi-ai/trebi/internal/connectors/manifest"
	"github.com/trebi-ai/trebi/internal/store"
	"github.com/trebi-ai/trebi/internal/workspaces"
)

// Protocol is the version string of every bridge frame. The contract is
// testdata/contract/CONTRACT.md.
const Protocol = "trebi-artifact/1"

// MaxDownloadBytes is the largest file that a page saves with downloads.save.
const MaxDownloadBytes = 64 << 20

// ErrUnknownProtocol is a frame with a "v" other than Protocol.
var ErrUnknownProtocol = errors.New("unknown artifact protocol version")

// Frame types.
const (
	FrameHello    = "hello"
	FrameReady    = "ready"
	FrameRequest  = "request"
	FrameResponse = "response"
	FrameError    = "error"
	FrameEvent    = "event"
	FrameCancel   = "cancel"
)

// Capability is a bridge capability that a manifest declares.
type Capability string

const (
	CapData       Capability = "data"
	CapConnectors Capability = "connectors"
	CapDB         Capability = "db"
	CapAsk        Capability = "ask"
	CapDownloads  Capability = "downloads"
	CapAssets     Capability = "assets"
	CapComments   Capability = "comments"
	CapUser       Capability = "user"
)

// bridgeCaps lists the capabilities that the daemon or the host answers, in
// the order of the Ready frame.
//
//nolint:gochecknoglobals // static table, never mutated
var bridgeCaps = []Capability{CapData, CapConnectors, CapDB, CapAsk, CapDownloads, CapAssets, CapComments, CapUser}

// Event names. The daemon side or the host sends dataset.changed,
// access.changed, theme, params, comments.changed, snapshot, canvas.play, and
// canvas.stop to the page. The page sends page.ready, page.error, canvas.open,
// canvas.close, comment.focus, and snapshot.result to the host. A board page
// (board.js) sends canvas.close, canvas.link, and canvas.step to the canvas
// viewer that shows it in Play.
const (
	EventDatasetChanged = "dataset.changed"
	EventAccessChanged  = "access.changed"
	EventTheme          = "theme"
	EventParams         = "params"
	EventPageReady      = "page.ready"
	EventPageError      = "page.error"
	EventCanvasOpen     = "canvas.open"
	EventCanvasClose    = "canvas.close"
	EventCanvasPlay     = "canvas.play"
	EventCanvasStop     = "canvas.stop"
	EventCanvasLink     = "canvas.link"
	EventCanvasStep     = "canvas.step"

	EventCommentFocus    = "comment.focus"
	EventCommentsChanged = "comments.changed"
	EventSnapshot        = "snapshot"
	EventSnapshotResult  = "snapshot.result"
)

// Error codes of a bridge error frame. A code is also the code of the /v1
// error envelope of the same failure.
const (
	CodeNotDeclared    = "not_declared"
	CodePendingAccess  = "pending_access"
	CodeNotAllowed     = "not_allowed"
	CodeDenied         = "denied"
	CodeConfirmNeeded  = "confirm_required" // made by the host from a 409
	CodeOperationOff   = "operation_off"
	CodeRateLimited    = "rate_limited"
	CodeHeld           = "held"
	CodeRefused        = "refused"
	CodeInvalid        = "invalid"
	CodeOperationError = "operation_failed"
	CodeUnavailable    = "unavailable"
	CodeUnauthorized   = "unauthorized"
	CodeTooLarge       = "too_large"
	CodeConflict       = "conflict"
)

// ErrorCodes lists every error code of the protocol.
func ErrorCodes() []string {
	return []string{
		CodeNotDeclared, CodePendingAccess, CodeNotAllowed, CodeDenied, CodeConfirmNeeded,
		CodeOperationOff, CodeRateLimited, CodeHeld, CodeRefused, CodeInvalid,
		CodeOperationError, CodeUnavailable, CodeUnauthorized, CodeTooLarge, CodeConflict,
	}
}

// Head is the part that every frame has. A reader decodes it first.
type Head struct {
	V    string `json:"v"`
	Type string `json:"type"`
	ID   string `json:"id,omitempty"`
}

// Check refuses a frame with an unknown version.
func (h Head) Check() error {
	if h.V != Protocol {
		return fmt.Errorf("%w: %q", ErrUnknownProtocol, h.V)
	}
	return nil
}

// Hello is the first frame of a page. The host answers with Ready.
type Hello struct {
	V       string `json:"v"`
	Type    string `json:"type"`
	Runtime string `json:"runtime"`
}

// Ready is the answer to Hello. Capabilities lists only the declared ones.
type Ready struct {
	V            string            `json:"v"`
	Type         string            `json:"type"`
	Artifact     ReadyArtifact     `json:"artifact"`
	Capabilities []Capability      `json:"capabilities"`
	Viewer       Viewer            `json:"viewer"`
	Params       map[string]string `json:"params,omitempty"`
}

// ReadyArtifact names the artifact and the version that the page shows.
type ReadyArtifact struct {
	ID      string `json:"id"`
	Version int    `json:"version"`
	Title   string `json:"title"`
	Type    string `json:"type"`
}

// Viewer is who looks at the page. Kind is "owner" now.
type Viewer struct {
	Kind string `json:"kind"`
	ID   string `json:"id"`
}

// Request is a call from the page. Method is the method inside Capability.
type Request struct {
	V          string          `json:"v"`
	Type       string          `json:"type"`
	ID         string          `json:"id"`
	Capability Capability      `json:"capability"`
	Method     string          `json:"method"`
	Args       json.RawMessage `json:"args,omitempty"`
}

// Response is the result of one Request.
type Response struct {
	V      string          `json:"v"`
	Type   string          `json:"type"`
	ID     string          `json:"id"`
	Result json.RawMessage `json:"result"`
}

// ErrorFrame is the failure of one Request.
type ErrorFrame struct {
	V     string      `json:"v"`
	Type  string      `json:"type"`
	ID    string      `json:"id"`
	Error BridgeError `json:"error"`
}

// BridgeError is the object of the /v1 error envelope.
type BridgeError struct {
	Code    string         `json:"code"`
	Message string         `json:"message"`
	Details map[string]any `json:"details,omitempty"`
}

// Event is a message with no answer. Data depends on Name.
type Event struct {
	V    string          `json:"v"`
	Type string          `json:"type"`
	Name string          `json:"name"`
	Data json.RawMessage `json:"data,omitempty"`
}

// Cancel withdraws the Request with the same id.
type Cancel struct {
	V    string `json:"v"`
	Type string `json:"type"`
	ID   string `json:"id"`
}

// Data of the events.
type (
	DatasetChangedData struct {
		Dataset string `json:"dataset"`
		Version int    `json:"version"`
	}
	ThemeData struct {
		Mode string `json:"mode"` // light or dark
	}
	PageErrorData struct {
		Message string `json:"message"`
		Stack   string `json:"stack,omitempty"`
	}
	CanvasOpenData struct {
		Board string `json:"board"`
	}
	// CanvasPlayData names the board that Play shows. No board starts at the first board.
	CanvasPlayData struct {
		Board string `json:"board,omitempty"`
	}
	// CanvasLinkData is the absolute URL of a link that a person clicked in a board.
	CanvasLinkData struct {
		Href string `json:"href"`
	}
	// CanvasStepData moves Play one board: By is 1 or -1.
	CanvasStepData struct {
		By int `json:"by"`
	}
	// CommentFocusData names a comment, or a block, that the person clicked.
	CommentFocusData struct {
		Comment string `json:"comment,omitempty"`
		Block   string `json:"block,omitempty"`
	}
	// SnapshotData asks the page for an image of each block, or of the
	// blocks that Blocks names.
	SnapshotData struct {
		Request string   `json:"request"`
		Blocks  []string `json:"blocks,omitempty"`
	}
	// SnapshotResultData answers a SnapshotData with an image for each block id.
	SnapshotResultData struct {
		Request string                `json:"request"`
		Images  map[string]BlockImage `json:"images"`
	}
)

// BridgeCall is the body of POST /v1/artifacts/{id}/bridge. It holds Hello or
// Request.
type BridgeCall struct {
	Cap     string   `json:"cap"`
	Hello   *Hello   `json:"hello,omitempty"`
	Request *Request `json:"request,omitempty"`
}

// ConfirmCall is the body of POST /v1/artifacts/{id}/bridge/confirm.
// Decision is once, always or deny.
type ConfirmCall struct {
	Cap       string `json:"cap"`
	ConfirmID string `json:"confirm_id"`
	Decision  string `json:"decision"`
}

// Decisions of a ConfirmCall.
const (
	DecisionOnce   = "once"
	DecisionAlways = "always"
	DecisionDeny   = "deny"
)

// ConfirmDenied is the answer to a ConfirmCall with the decision deny.
type ConfirmDenied struct {
	Decision string `json:"decision"`
}

// Confirm is in the details of a 409 confirm_required. The values come from
// the daemon. Display only repeats the hints of the page.
type Confirm struct {
	ConfirmID       string         `json:"confirm_id"`
	Title           string         `json:"title"`
	Summary         string         `json:"summary"`
	Connection      string         `json:"connection"`
	ConnectionLabel string         `json:"connection_label"`
	Operation       string         `json:"operation"`
	OperationLabel  string         `json:"operation_label"`
	Input           map[string]any `json:"input,omitempty"`
	Display         *Display       `json:"display,omitempty"`
	ExpiresAt       time.Time      `json:"expires_at"`
}

// Display holds the hints of a page for the confirm dialog.
type Display struct {
	Subject string `json:"subject,omitempty"`
	Before  string `json:"before,omitempty"`
}

// ConnectorsCallArgs is the args of connectors.call. SaveAs names a dataset
// that stores the rows of the result.
type ConnectorsCallArgs struct {
	Connection string         `json:"connection"`
	Operation  string         `json:"operation"`
	Input      map[string]any `json:"input,omitempty"`
	SaveAs     string         `json:"save_as,omitempty"`
	Display    *Display       `json:"display,omitempty"`
}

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
type DBRecord struct {
	Collection string          `json:"collection"`
	Key        string          `json:"key"`
	Doc        json.RawMessage `json:"doc"`
	Revision   int64           `json:"revision"`
	UpdatedAt  time.Time       `json:"updated_at"`
}

// Arguments and results of the db methods.
type (
	DBGetArgs struct {
		Collection string `json:"collection"`
		Key        string `json:"key"`
	}
	// DBGetResult has a null record when the key does not exist.
	DBGetResult struct {
		Record *DBRecord `json:"record"`
	}
	// DBPutArgs creates or replaces a document. A set IfRevision must match
	// the stored revision, else the call fails with conflict. Zero means that
	// the document must not exist.
	DBPutArgs struct {
		Collection string          `json:"collection"`
		Key        string          `json:"key"`
		Doc        json.RawMessage `json:"doc"`
		IfRevision *int64          `json:"if_revision,omitempty"`
	}
	DBListArgs struct {
		Collection string `json:"collection"`
		After      string `json:"after,omitempty"`
		Limit      int    `json:"limit,omitempty"`
	}
	DBListResult struct {
		Items     []DBRecord `json:"items"`
		NextAfter string     `json:"next_after,omitempty"`
	}
	DBDeleteArgs struct {
		Collection string `json:"collection"`
		Key        string `json:"key"`
	}
	DBDeleteResult struct {
		Deleted bool `json:"deleted"`
	}
)

// Ask formats.
const (
	AskText = "text"
	AskJSON = "json"
)

// AskArgs is the args of ask.ask. Format is text or json.
type AskArgs struct {
	Prompt string          `json:"prompt"`
	Data   json.RawMessage `json:"data,omitempty"`
	Format string          `json:"format,omitempty"`
}

// AskReply has Text for the format text and JSON for the format json.
type AskReply struct {
	Text   string          `json:"text,omitempty"`
	JSON   json.RawMessage `json:"json,omitempty"`
	TookMS int64           `json:"took_ms"`
}

// Arguments and results of the data methods. data.list has no args.
type (
	DataListResult struct {
		Datasets []Dataset `json:"datasets"`
	}
	DataRefreshArgs struct {
		Dataset string            `json:"dataset"`
		Inputs  map[string]string `json:"inputs,omitempty"`
	}
	DataAppendArgs struct {
		Dataset string     `json:"dataset"`
		Columns []string   `json:"columns"`
		Rows    [][]string `json:"rows"`
	}
)

// DownloadsSaveArgs is the args of downloads.save. The host handles it alone.
// The content is at most MaxDownloadBytes.
type DownloadsSaveArgs struct {
	Name          string `json:"name"`
	MIME          string `json:"mime"`
	ContentBase64 string `json:"content_base64"`
}

// DownloadsSaveResult is the answer after the person chose a place.
type DownloadsSaveResult struct {
	Name  string `json:"name"`
	Bytes int64  `json:"bytes"`
}

// Arguments and results of the assets, comments and user methods.
type (
	// AssetsPutArgs uploads one file. The content is at most MaxDownloadBytes.
	AssetsPutArgs struct {
		Name          string `json:"name"`
		MIME          string `json:"mime"`
		ContentBase64 string `json:"content_base64"`
	}
	AssetsPutResult struct {
		Path string `json:"path"`
	}
	AssetsListResult struct {
		Assets []Asset `json:"assets"`
	}
	CommentsListArgs struct {
		Version int          `json:"version,omitempty"`
		State   CommentState `json:"state,omitempty"`
	}
	CommentsListResult struct {
		Comments []Comment `json:"comments"`
	}
	CommentsAddArgs struct {
		Anchor   Anchor `json:"anchor"`
		Text     string `json:"text"`
		ParentID string `json:"parent_id,omitempty"`
		Send     bool   `json:"send,omitempty"`
	}
	// UserGetResult is who looks at the page. Role is owner here and viewer
	// on a share.
	UserGetResult struct {
		Name string `json:"name"`
		Role string `json:"role"`
	}
)

// ErrUnavailable is a call to a capability that this daemon does not serve yet.
var ErrUnavailable = errors.New("this capability is not available")

// RateLimitError is a call that comes too soon after the last ones.
type RateLimitError struct{ RetryAfter time.Duration }

func (e *RateLimitError) Error() string {
	return fmt.Sprintf("too many calls; try again in %s", e.RetryAfter.Round(time.Second))
}

// ConfirmRequiredError is a call that waits for the person. The host shows
// Confirm in its dialog and answers with Bridge.Confirm.
type ConfirmRequiredError struct{ Confirm Confirm }

func (e *ConfirmRequiredError) Error() string {
	return fmt.Sprintf("operation %s.%s needs the confirmation of the user", e.Confirm.Connection, e.Confirm.Operation)
}

// Limits of one artifact.
const (
	readsPerMinute    = 60
	writesPerMinute   = 10
	writesPerDay      = 100
	dbWritesPerMinute = 120
	assetsPerMinute   = 20
	commentsPerMinute = 30
	sendsPerMinute    = 10
	denyLimit         = 3 // denials within denyWindow that stop the writes for denyOff
	denyWindow        = 10 * time.Minute
	denyOff           = 10 * time.Minute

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
// the limits and the open confirms live on the Service.
type Bridge struct {
	svc   *Service
	ops   Operations
	model Model // nil: ask is unavailable
}

// Bridge returns a bridge over ops. m answers the ask capability.
func (s *Service) Bridge(ops Operations, m Model) *Bridge { return &Bridge{svc: s, ops: ops, model: m} }

// Hello opens the page of artifact id and returns the Ready frame. The
// capabilities are the ones that trebi.json declares.
func (b *Bridge) Hello(ctx context.Context, artifactID string, c BridgeCall) (Ready, error) {
	p, err := b.open(ctx, artifactID, c.Cap)
	if err != nil {
		return Ready{}, err
	}
	if c.Hello == nil {
		return Ready{}, invalid("hello", "is required")
	}
	if err := checkFrame(c.Hello.V, c.Hello.Type, FrameHello); err != nil {
		return Ready{}, err
	}
	kind := string(p.manifest.Type)
	if kind == "" {
		kind = string(p.a.Kind)
	}
	return Ready{V: Protocol, Type: FrameReady, Capabilities: p.declared(), Viewer: p.viewer(),
		Artifact: ReadyArtifact{ID: p.a.ID, Version: p.cap.N, Title: p.a.Title, Type: kind}}, nil
}

// Call runs one request of the page. The checks run in this order: the link,
// the capability, the operation, the access, the limit.
func (b *Bridge) Call(ctx context.Context, artifactID string, c BridgeCall) (Response, error) {
	p, err := b.open(ctx, artifactID, c.Cap)
	if err != nil {
		return Response{}, err
	}
	return b.request(ctx, p, c.Request)
}

// Confirm answers a call that waits for the person. once runs the stored
// call. always does the same and sets the mode of the operation to allow for
// this artifact. deny runs nothing and returns ErrDenied. An unknown or
// expired confirm gives ErrNotFound.
func (b *Bridge) Confirm(ctx context.Context, artifactID string, c ConfirmCall) (Response, error) {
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

// request checks the frame of one request and runs it.
func (b *Bridge) request(ctx context.Context, p page, req *Request) (Response, error) {
	if req == nil {
		return Response{}, invalid("request", "is required")
	}
	if err := checkFrame(req.V, req.Type, FrameRequest); err != nil {
		return Response{}, err
	}
	if req.ID == "" {
		return Response{}, invalid("id", "is required")
	}
	if !slices.Contains(bridgeCaps, req.Capability) {
		return Response{}, invalid("capability", "unknown capability %q", req.Capability)
	}
	if !slices.Contains(p.declared(), req.Capability) {
		return Response{}, &NotDeclaredError{Capability: string(req.Capability)}
	}
	if err := p.checkShare(req); err != nil {
		return Response{}, err
	}
	result, err := b.dispatch(ctx, p, req)
	if err != nil {
		return Response{}, err
	}
	return respond(req.ID, result)
}

// dispatch runs the method of the capability that the request names.
func (b *Bridge) dispatch(ctx context.Context, p page, req *Request) (any, error) {
	switch req.Capability {
	case CapData:
		return b.data(ctx, p, req)
	case CapConnectors:
		return b.connectors(ctx, p, req)
	case CapDB:
		return b.db(ctx, p, req)
	case CapAsk:
		return b.ask(ctx, p, req)
	case CapAssets:
		return b.assets(ctx, p, req)
	case CapComments:
		return b.comments(ctx, p, req)
	case CapUser:
		return b.user(p, req)
	case CapDownloads:
		return nil, invalid("capability", "the host shell handles downloads; the daemon has no method for it")
	default:
		return nil, ErrUnavailable
	}
}

// page is what a content link opens: the artifact, the version that the page
// runs, and its manifest.
type page struct {
	a        Artifact
	cap      Cap
	manifest Manifest
	share    *Share // set for a viewer of a hosted share
}

// viewer is the owner, or the viewers of a hosted share as one viewer.
func (p page) viewer() Viewer {
	if p.share != nil {
		return Viewer{Kind: "share", ID: shareViewer(p.share.ID)}
	}
	return Viewer{Kind: "owner", ID: "owner"}
}

// declared lists the capabilities that the manifest names. A doc page has
// comments and user with no declaration.
func (p page) declared() []Capability {
	out := []Capability{}
	for _, c := range bridgeCaps {
		_, named := p.manifest.Capabilities[string(c)]
		if named || (p.manifest.Type == KindDoc && (c == CapComments || c == CapUser)) {
			out = append(out, c)
		}
	}
	return out
}

// open checks the content link token for artifact id and loads the page.
func (b *Bridge) open(ctx context.Context, id, token string) (page, error) {
	if b.svc.linker == nil || token == "" {
		return page{}, ErrUnauthorized
	}
	c, err := b.svc.linker.Verify(token)
	if err != nil || c.ArtifactID != id {
		return page{}, ErrUnauthorized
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

func checkFrame(v, typ, want string) error {
	if err := (Head{V: v}).Check(); err != nil {
		return invalid("v", "%s", err.Error())
	}
	if typ != want {
		return invalid("type", "must be %s", want)
	}
	return nil
}

func respond(id string, result any) (Response, error) {
	raw, err := json.Marshal(result)
	if err != nil {
		return Response{}, err
	}
	return Response{V: Protocol, Type: FrameResponse, ID: id, Result: raw}, nil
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
	for _, ref := range p.manifest.connectorOps() {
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
	read, write := p.manifest.connectorOp(ref)
	if !read && !write {
		return nil, &NotDeclaredError{Capability: string(CapConnectors), Name: ref.key()}
	}
	ref.Write = write && !read
	if args.SaveAs != "" {
		specs, _ := p.manifest.datasets() // the save checked the manifest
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
}

// scope checks name against the manifest and sets the viewer of the records.
func (c *dbCall) scope(name string) error {
	scopes, _ := c.p.manifest.collections()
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

// db runs one method of the db capability.
func (b *Bridge) db(ctx context.Context, p page, req *Request) (any, error) {
	c := &dbCall{b: b, p: p, write: req.Method == "put" || req.Method == "delete",
		ev: calledEvent{Artifact: p.a.ID, Workspace: p.a.Workspace, Viewer: p.viewer().ID, Version: p.cap.N, Capability: CapDB, Method: req.Method}}
	id := p.a.ID
	switch req.Method {
	case "get":
		return dbRun(ctx, c, req, func(a DBGetArgs) string { return a.Collection }, func(a DBGetArgs) (any, error) {
			r, err := b.svc.RecordGet(ctx, id, c.coll, c.viewer, a.Key)
			if errors.Is(err, ErrNotFound) {
				return DBGetResult{}, nil
			}
			if err != nil {
				return nil, err
			}
			rec := r.dbRecord()
			return DBGetResult{Record: &rec}, nil
		})
	case "put":
		return dbRun(ctx, c, req, func(a DBPutArgs) string { return a.Collection }, func(a DBPutArgs) (any, error) {
			rev := AnyRevision
			if a.IfRevision != nil {
				rev = *a.IfRevision
			}
			r, err := b.svc.RecordPut(ctx, id, Record{Collection: c.coll, Viewer: c.viewer, Key: a.Key, Doc: a.Doc}, rev)
			return r.dbRecord(), err
		})
	case "list":
		return dbRun(ctx, c, req, func(a DBListArgs) string { return a.Collection }, func(a DBListArgs) (any, error) {
			recs, next, err := b.svc.RecordList(ctx, id, RecordListOpts{Collection: c.coll, Viewer: &c.viewer, After: a.After, Limit: a.Limit})
			out := DBListResult{Items: make([]DBRecord, len(recs)), NextAfter: next}
			for i, r := range recs {
				out.Items[i] = r.dbRecord()
			}
			return out, err
		})
	case "delete":
		return dbRun(ctx, c, req, func(a DBDeleteArgs) string { return a.Collection }, func(a DBDeleteArgs) (any, error) {
			err := b.svc.RecordDelete(ctx, id, c.coll, c.viewer, a.Key)
			if errors.Is(err, ErrNotFound) {
				return DBDeleteResult{}, nil
			}
			return DBDeleteResult{Deleted: err == nil}, err
		})
	}
	return nil, invalid("method", "db has no method %q", req.Method)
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
	return UserGetResult{Name: p.viewer().ID, Role: p.viewer().Kind}, nil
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
