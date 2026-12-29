package apps

import (
	"bytes"
	"cmp"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"mime"
	"net"
	"net/http"
	"net/http/httputil"
	"net/url"
	"os"
	"path"
	"slices"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/gorilla/websocket"
	core "github.com/trebi-ai/trebi-artifacts"
	"github.com/trebi-ai/trebi-artifacts/elements"
	"golang.org/x/net/html"
	"golang.org/x/net/html/atom"

	"github.com/trebi-ai/trebi/internal/apps/records"
	"github.com/trebi-ai/trebi/internal/artifacts"
	"github.com/trebi-ai/trebi/internal/chart"
	"github.com/trebi-ai/trebi/internal/config"
	"github.com/trebi-ai/trebi/internal/home"
	"github.com/trebi-ai/trebi/internal/signin"
	"github.com/trebi-ai/trebi/internal/tools"
)

// backends gives the address of the service of an app. Acquire starts the
// service when it sleeps, and holds it until release runs. *Supervisor
// implements it.
type backends interface {
	Acquire(ctx context.Context, artifactID string) (addr string, release func(), err error)
}

// pages opens one file of a saved version of an artifact. *artifacts.Service
// implements it.
type pages interface {
	OpenAppFile(ctx context.Context, id string, n int, p string) (io.ReadCloser, artifacts.File, error)
}

// approvals is the approval of an app. *Approvals implements it. The
// listener asks it before an answer on the private network.
type approvals interface {
	Check(ctx context.Context, artifactID string, need Needs) error
}

// appBridge answers the page bridge of a page of an app: the page functions
// that the page calls on its own address. *api.Server implements it.
type appBridge interface {
	ServeAppBridge(w http.ResponseWriter, r *http.Request, p artifacts.AppPage)
}

// chatStreamer sends the frames of a chat thread to a page of an app. *Chats implements it.
type chatStreamer interface {
	ServeStream(w http.ResponseWriter, r *http.Request, p artifacts.AppPage)
}

// ListenerOptions configures the app listener. The zero value gives the
// defaults.
type ListenerOptions struct {
	// Elements serves the page library under /_t/. Nil answers 404 there.
	Elements *elements.Library
	// Tailnet puts the address on the private network (ApplyNetwork). Nil
	// finds no program of Tailscale.
	Tailnet *Tailnet
	// Approvals lets an app open on the private network only after a person
	// allows it. Nil answers no app there.
	Approvals approvals
	// Icons draws the icon files of an app. Nil answers 404 for the PNG files.
	Icons *Icons
	// Records serves the records of the apps under _trebi/records. Nil answers 404 there.
	Records *Records
	// Files takes and serves the files of the apps under _trebi/files. Nil answers 404 there.
	Files *Files
	// Snapshots serves the fast copies under _trebi/snapshots. Nil answers 404 there.
	Snapshots *Snapshots
	// Viewers says who makes each request. Nil knows no person.
	Viewers *Viewers
	// SignIn keeps the signed-in browsers. With nil, a browser of the private network has no session.
	SignIn *signin.Service
	// StartWait is the limit of one request that waits for a service that
	// starts. The default is 30 s.
	StartWait time.Duration
	// UIOrigins gives the origins of the Trebi UI, which may frame an app page. node is the
	// name of this machine on the private network, or "". Nil gives no origin.
	UIOrigins func(node string) []string
}

// Listener is the app address: a second HTTP listener, separate from /v1. It
// serves the pages, the shared data folders, the service routes, and the page
// bridge of the apps.
type Listener struct {
	apps  *Service
	pages pages
	opts  ListenerOptions
	log   *slog.Logger

	mu     sync.Mutex // guards back, bridge, chat, views, closeViews, and bindErr
	back   backends
	bridge appBridge
	chat   chatStreamer
	// views ends when the open chat streams and the requests of remote viewers must end. endStreams calls closeViews and makes a new one.
	views      context.Context
	closeViews context.CancelFunc

	srv  *http.Server
	addr string

	// bindErr is the error of the bind of the address, or of its serve after the bind. It is nil when the address is open.
	bindErr error

	// opens keeps one row of app.opened per viewer, app, and hour.
	opens viewerOpens

	uploads artifacts.Limiter

	live sync.WaitGroup // the open live sockets
}

// errorBody is the error envelope of /v1.
type errorBody struct {
	Error struct {
		Code    string `json:"code"`
		Message string `json:"message"`
	} `json:"error"`
}

const (
	defaultStartWait  = 30 * time.Second
	readHeaderTimeout = 10 * time.Second

	appsPrefix = "/apps/"
	// relayMark is the path that the phone puts in front of RelayPrefix.
	relayMark = "/_relay"
	// RelayPrefix is the path of the apps for a paired phone (trebi-relay/1, "Apps").
	RelayPrefix   = relayMark + appsPrefix
	libraryPrefix = "/_t/"
	// buildPrefix is the folder of the build of a React page, as the page
	// host of the module names it in the shell page.
	buildPrefix = "__build/"

	// identityHeaders name the person of the private network. No service gets them.
	identityHeaders = loginHeader + "," + nameHeader + ",Tailscale-User-Profile-Pic"
	// loginHeader names the client of the private network for the limit of the sign-in tries.
	loginHeader = "Tailscale-User-Login"
	nameHeader  = "Tailscale-User-Name"

	signedOutMessage = "You are signed out. Load the page again to sign in."

	// bridgePath is the route of the page bridge of an app, under the path
	// that is for Trebi.
	bridgePath = trebiFolder + "bridge"
	// recordsRoute is the root of the records API of an app.
	recordsRoute = trebiFolder + "records"
	// filesRoute is the root of the files of an app.
	filesRoute = trebiFolder + "files"
	// uploadsAMinute is the limit of the uploads of one viewer.
	uploadsAMinute = 60
	fileNameHeader = "X-Trebi-File-Name"
	maxRecordsBody = records.MaxBody
	// liveRoute is the socket of the live changes of the records.
	liveRoute = trebiFolder + "live"

	// A live socket gets a ping each livePing, and closes after liveSilence with no pong.
	livePing      = 30 * time.Second
	liveSilence   = 60 * time.Second
	liveWriteWait = 10 * time.Second
	// The client sends nothing, so a frame of it is small.
	liveReadLimit = 512

	// webManifestFile and designCSSFile are the files of the look that are not icons.
	webManifestFile = "manifest.webmanifest"
	designCSSFile   = "design.css"
	// maxDesignPage is the largest HTML page that gets the tags of the look.
	maxDesignPage = 2 << 20

	// ownerActor is the actor of the activity of a viewer on this machine: the owner.
	ownerActor = "owner"
	// openedText and openWindow are the row of app.opened: its text, and the time during which a viewer makes one row.
	openedText = "Opened the app"
	openWindow = time.Hour
	// addressNotOpen and ruleNotInPlace say why the private network failed.
	addressNotOpen = "the app address is not open"
	ruleNotInPlace = "the rule of the private network is not in place"
	ruleStillOn    = "the rule of the private network is still on"
	// refuseHost and refuseOrigin are the reasons of apps.request_refused: a
	// host name that is not of this address, or a page of another address.
	// hostRefused and originRefused are the messages of the two answers.
	refuseHost    = "host"
	refuseOrigin  = "origin"
	hostRefused   = "This address does not answer this host name."
	originRefused = "The app answers a page of its own address only."
)

// Errors of a service route. A backend returns them from Acquire.
var (
	ErrNoService  = errors.New("app has no service")
	ErrAppStopped = errors.New("app is stopped")
	ErrAppCrashed = errors.New("app service failed to start")
	// ErrNeedsApproval is an app that waits for its approval: a service that waits for a person, or an app that waits before it opens on the private network.
	ErrNeedsApproval = errors.New("app waits for approval")
	// errNotOnNetwork is an app that does not open on the private network.
	errNotOnNetwork = errors.New("app does not open on the private network")
)

var _ pages = (*artifacts.Service)(nil)

// NewListener makes the app listener of the apps of this machine. pages opens
// the files of their saved versions.
func NewListener(apps *Service, pages pages, opts ListenerOptions) *Listener {
	if opts.StartWait <= 0 {
		opts.StartWait = defaultStartWait
	}
	if opts.Tailnet == nil {
		opts.Tailnet = NewTailnet("")
	}
	if opts.Viewers == nil {
		opts.Viewers = NewViewers(nil)
	}
	l := &Listener{apps: apps, pages: pages, opts: opts,
		log: slog.Default().With("source", "apps")}
	l.views, l.closeViews = context.WithCancel(context.Background())
	return l
}

// SetBackends sets the source of the addresses of the services. With no
// backends, a service route answers 503 app_not_running.
func (l *Listener) SetBackends(b backends) {
	l.mu.Lock()
	defer l.mu.Unlock()
	l.back = b
}

// SetBridge sets the answer of the page bridge of the apps. With no bridge,
// the bridge of a page answers 503 unavailable.
func (l *Listener) SetBridge(b appBridge) {
	l.mu.Lock()
	defer l.mu.Unlock()
	l.bridge = b
}

// SetChat sets the source of the chat streams. With none, a stream answers 503 unavailable.
func (l *Listener) SetChat(c chatStreamer) {
	l.mu.Lock()
	defer l.mu.Unlock()
	l.chat = c
}

// ServeHTTP answers /apps/<name>/… and the page library under /_t/. Each
// other path is 404: the listener never serves /v1. The rule of the private
// network sends /apps/<name>/… with the mark tailnetMark in front. That
// request comes from the network, and it gets the public path back. Each
// request must carry a host name of this address (hostAllowed), so that a
// page on another name of this machine cannot reach the apps.
func (l *Listener) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	if rest, ok := strings.CutPrefix(r.URL.Path, libraryPrefix); ok {
		if !l.hostAllowed(r.Context(), r.Host, false, true) {
			l.refuse(w, r, refuseHost, hostRefused)
			return
		}
		l.serveLibrary(w, r, rest)
		return
	}
	p, fromNetwork := strings.CutPrefix(r.URL.Path, tailnetMark)
	if !l.hostAllowed(r.Context(), r.Host, fromNetwork, false) {
		l.refuse(w, r, refuseHost, hostRefused)
		return
	}
	if fromNetwork {
		// The pages and the service see the public path, as for a request
		// from this machine.
		p = appsPrefix + p
		r.URL.Path, r.URL.RawPath = p, ""
	}
	name, rest, slash := strings.Cut(strings.TrimPrefix(p, appsPrefix), "/")
	if !strings.HasPrefix(p, appsPrefix) || name == "" {
		l.notFound(w)
		return
	}
	// The context comes before the read of the app: a change of access after the read ends this request too.
	end := l.viewsContext()
	a, err := l.apps.ByName(r.Context(), name)
	if errors.Is(err, artifacts.ErrNotFound) {
		l.notFound(w)
		return
	}
	if err != nil {
		l.writeError(w, http.StatusInternalServerError, "internal", err.Error())
		return
	}
	v, ok := l.viewer(w, r, a, fromNetwork)
	if !ok {
		return
	}
	r, cancel := v.bound(end, r)
	defer cancel()
	l.serveApp(w, r, a, rest, slash, v)
}

// ServeRelay answers /_relay/apps/<name>/… for a paired phone, as the person
// of actor. The request comes through the relay hub, not through the app
// address, so its host name is not checked.
func (l *Listener) ServeRelay(w http.ResponseWriter, r *http.Request, actor tools.Actor) {
	p, ok := strings.CutPrefix(r.URL.Path, RelayPrefix)
	name, rest, slash := strings.Cut(p, "/")
	if !ok || name == "" {
		l.notFound(w)
		return
	}
	r.URL.Path, r.URL.RawPath = strings.TrimPrefix(r.URL.Path, relayMark), ""
	// The phone does not name its own viewer.
	for _, h := range strings.Split(identityHeaders+","+personHeader+","+roleHeader+","+viewerHeader+","+viaHeader+","+shellHeader, ",") {
		r.Header.Del(h)
	}
	end := l.viewsContext()
	a, err := l.apps.ByName(r.Context(), name)
	var v Viewer
	if err == nil {
		v, err = l.phoneViewer(r.Context(), a, actor)
	}
	if err != nil {
		l.writeHidden(w, err)
		return
	}
	r, cancel := v.bound(end, r)
	defer cancel()
	l.serveApp(w, r, a, rest, slash, v)
}

// PhoneSees reports whether the person of a phone may see a: an app of a
// workspace of the person that opens on the private network.
func (l *Listener) PhoneSees(ctx context.Context, a App, actor tools.Actor) (bool, error) {
	_, err := l.phoneViewer(ctx, a, actor)
	if errors.Is(err, ErrNotYourApp) || errors.Is(err, errNotOnNetwork) || errors.Is(err, ErrNeedsApproval) {
		return false, nil
	}
	return err == nil, err
}

// PhoneLists reports whether the person of a phone finds a in the list: an app
// that they see, or one that waits for approval. A waiting app does not open.
func (l *Listener) PhoneLists(ctx context.Context, a App, actor tools.Actor) (bool, error) {
	_, err := l.phoneViewer(ctx, a, actor)
	if errors.Is(err, ErrNotYourApp) || errors.Is(err, errNotOnNetwork) {
		return false, nil
	}
	if errors.Is(err, ErrNeedsApproval) {
		return true, nil
	}
	return err == nil, err
}

// ListenAndServe binds addr and serves until Shutdown. It returns the address
// that bound. A bind failure returns the error and leaves no address.
func (l *Listener) ListenAndServe(addr string) (string, error) {
	ln, err := net.Listen("tcp", addr)
	if err != nil {
		l.mu.Lock()
		l.bindErr = err
		l.mu.Unlock()
		return "", err
	}
	l.mu.Lock()
	l.addr, l.bindErr = ln.Addr().String(), nil
	l.mu.Unlock()
	l.srv = &http.Server{Handler: l, ReadHeaderTimeout: readHeaderTimeout}
	// Shutdown waits for each request, so the streams must end.
	l.srv.RegisterOnShutdown(l.endStreams)
	go func() { // stop: Shutdown closes the listener, and Serve returns
		if err := l.srv.Serve(ln); err != nil && !errors.Is(err, http.ErrServerClosed) {
			l.mu.Lock()
			l.bindErr = err
			l.mu.Unlock()
			l.log.Error("apps.listen_failed", "addr", l.addr, "err", err)
		}
	}()
	return l.addr, nil
}

// Shutdown stops the listener. It waits for the requests in flight, or until
// ctx ends, and closes the live sockets. A WebSocket of a service stays open.
func (l *Listener) Shutdown(ctx context.Context) error {
	if l.srv == nil {
		return nil
	}
	// http.Server.Shutdown does not close a hijacked socket.
	l.closeSockets(core.CloseNewVersion)
	err := l.srv.Shutdown(ctx)
	l.closeSockets(core.CloseNewVersion) // a socket that opened during the stop
	l.live.Wait()
	return err
}

// Addr is the address that bound. It is "" before a bind and after a failed
// bind.
func (l *Listener) Addr() string { return l.addr }

// BindError is the error of the bind of the address, or of its serve after
// the bind. It is nil when the address is open.
func (l *Listener) BindError() error {
	l.mu.Lock()
	defer l.mu.Unlock()
	return l.bindErr
}

// ApplyNetwork puts the app address on the private network (mode tailnet)
// or takes it off (mode off). The change takes effect at once. With no
// bound address, it changes nothing. A stop of the daemon keeps the rule:
// the next start applies the mode again.
func (l *Listener) ApplyNetwork(ctx context.Context, mode string) error {
	if l.addr == "" {
		return errors.New("the app address did not bind")
	}
	var err error
	switch mode {
	case config.AppsNetworkTailnet:
		err = l.opts.Tailnet.Serve(ctx, l.addr)
	case config.AppsNetworkOff:
		l.EndViews()
		err = l.opts.Tailnet.Off(ctx, l.addr)
	default:
		err = fmt.Errorf("apps.network %q is not a mode", mode)
	}
	return err
}

// NetworkStatus is the state of the private network for the app address.
func (l *Listener) NetworkStatus(ctx context.Context) TailnetStatus {
	return l.opts.Tailnet.Status(ctx, l.addr)
}

// RecentNetworkStatus is the state of the private network as the node last said it. The views
// of the apps use it: a list of the apps does not wait for the node at each call.
func (l *Listener) RecentNetworkStatus(ctx context.Context) TailnetStatus {
	return l.opts.Tailnet.Recent(ctx, l.addr)
}

// TailnetHost is the name of this machine on the tailnet, or "".
func (l *Listener) TailnetHost(ctx context.Context) string {
	return l.opts.Tailnet.Host(ctx, l.addr)
}

// WarmNetwork reads the node in the background when no answer of it is here.
func (l *Listener) WarmNetwork(ctx context.Context) {
	l.opts.Tailnet.Warm(ctx, l.addr)
}

// AppURL is the address of an app on this machine. It is "" when the listener did not bind.
func (l *Listener) AppURL(name string) string {
	if l.addr == "" {
		return ""
	}
	return "http://" + l.addr + appBase(name)
}

// NetworkView maps the mode and the rules of the node to the view. The state is on or off when the node agrees with the mode. Else it is failed, and Error says why. A listener that is nil or that did not bind gives the state failed: no app opens.
func (l *Listener) NetworkView(ctx context.Context, mode string) NetworkView {
	if l == nil {
		return NetworkView{Mode: mode, State: NetworkFailed, Error: addressNotOpen, UIOrigins: []string{}}
	}
	v := NetworkView{Mode: mode, Listen: l.addr, UIOrigins: []string{}}
	if err := l.BindError(); err != nil {
		// The serve runs after the bind, so a check on the address alone hides a failed serve.
		v.ListenError = err.Error()
	}
	if l.addr == "" {
		v.State, v.Error = NetworkFailed, addressNotOpen
		return v
	}
	st := l.NetworkStatus(ctx)
	v.UIOrigins = append(v.UIOrigins, l.uiOrigins(ctx)...) // after the status: the name of the node is known
	want := mode == config.AppsNetworkTailnet
	switch {
	case st.On == want && st.Error == "":
		v.State = NetworkOff
		if want {
			v.State, v.Address = NetworkOn, st.URL
		}
	case st.Error != "":
		v.State, v.Error = NetworkFailed, st.Error
	case want:
		v.State, v.Error = NetworkFailed, ruleNotInPlace
	default:
		v.State, v.Error = NetworkFailed, ruleStillOn
	}
	return v
}

// NetworkAppURL is the address of a on the private network. It is "" when
// the network is off, or when a does not open on the network.
func (l *Listener) NetworkAppURL(ctx context.Context, a App) string {
	if l.exposed(ctx, a) != nil {
		return ""
	}
	st := l.NetworkStatus(ctx)
	if !st.On {
		return ""
	}
	return st.URL + a.Name + "/"
}

// ShellOrigin is the origin of the desktop app. The port is PORT in
// trebi-ui/desktop/src-tauri/src/app.rs.
const ShellOrigin = "http://127.0.0.1:47433"

// UIOrigins lists the origins of the Trebi UI at scheme://addr. They may
// frame an app page. A loopback address also gives its localhost origin. An
// API that binds each interface (no host, 0.0.0.0, or ::) has no one address:
// the UI then comes from a loopback address of this machine, so the list holds
// the two loopback forms that a content security policy accepts. The browser
// and the shell use them. Another machine uses node, the name of this machine
// on the private network, when it is not "". apps.ui_origins names each other
// address. The list always has ShellOrigin.
func UIOrigins(scheme, addr, node string) []string {
	out := []string{scheme + "://" + addr}
	host, port, err := net.SplitHostPort(addr)
	switch ip := net.ParseIP(host); {
	case err != nil:
	case host == "" || host == "0.0.0.0" || host == "::":
		out = []string{scheme + "://127.0.0.1:" + port, scheme + "://localhost:" + port}
		if node != "" {
			out = append(out, scheme+"://"+node+":"+port)
		}
	case host == "localhost":
		out = []string{scheme + "://localhost:" + port}
	case ip != nil && ip.IsLoopback():
		out = append(out, scheme+"://localhost:"+port)
	}
	return append(out, ShellOrigin)
}

// EndViews closes the live sockets, the chat streams, and the sockets of the services of remote viewers, after a change of access. A page with a good session connects again.
func (l *Listener) EndViews() {
	l.closeSockets(core.ClosePolicy)
	l.endStreams()
}

// uiOrigins lists the origins that may frame an app page now.
func (l *Listener) uiOrigins(ctx context.Context) []string {
	if l.opts.UIOrigins == nil {
		return nil
	}
	return l.opts.UIOrigins(l.opts.Tailnet.Node(ctx, l.addr))
}

// endStreams ends the open chat streams and the requests of remote viewers. A page opens its stream again.
func (l *Listener) endStreams() {
	l.mu.Lock()
	defer l.mu.Unlock()
	l.closeViews()
	l.views, l.closeViews = context.WithCancel(context.Background())
}

func (l *Listener) viewsContext() context.Context {
	l.mu.Lock()
	defer l.mu.Unlock()
	return l.views
}

// phoneViewer is the viewer of a phone. The person comes first: another person
// does not learn that the app waits.
func (l *Listener) phoneViewer(ctx context.Context, a App, actor tools.Actor) (Viewer, error) {
	v, err := l.opts.Viewers.Phone(ctx, a, actor)
	if err == nil {
		err = l.exposed(ctx, a)
	}
	return v, err
}

// writeHidden answers why an app does not open for a viewer.
func (l *Listener) writeHidden(w http.ResponseWriter, err error) {
	switch {
	case errors.Is(err, ErrNeedsApproval):
		l.writeError(w, http.StatusForbidden, "needs_approval", "This app waits for approval in the Inbox.")
	case errors.Is(err, artifacts.ErrNotFound), errors.Is(err, ErrNotYourApp), errors.Is(err, errNotOnNetwork):
		l.notFound(w)
	default:
		l.writeError(w, http.StatusInternalServerError, "internal", err.Error())
	}
}

// exposed gives nil when a opens on the private network, and else the error
// that says why not. An app for this machine only is not on the network
// (404). An app with the access private_network needs the approval of a
// person: one that waits gives ErrNeedsApproval (403), and one that a person
// denied is not found (404). With no approvals wired, each app gives
// ErrNeedsApproval.
func (l *Listener) exposed(ctx context.Context, a App) error {
	if a.Manifest.Access != AccessPrivateNetwork {
		return errNotOnNetwork
	}
	if l.opts.Approvals == nil {
		return ErrNeedsApproval
	}
	if err := l.opts.Approvals.Check(ctx, a.ArtifactID, Needs{Network: true}); err != nil {
		if errors.Is(err, ErrApprovalDenied) {
			return errNotOnNetwork
		}
		return err
	}
	return nil
}

// serveApp answers a request under /apps/<name>[/…] for the viewer v. The path
// _trebi/ under an app is for Trebi: the listener answers it before the service
// routes, the served data folders, and the page.
func (l *Listener) serveApp(w http.ResponseWriter, r *http.Request, a App, rest string, slash bool, v Viewer) { //nolint:gocyclo // one case for each route
	if !slash {
		http.Redirect(w, r, appsPrefix+a.Name+"/", http.StatusPermanentRedirect)
		return
	}
	if !cleanFile(rest) {
		l.notFound(w)
		return
	}
	// A phone and this machine have no sign-in: the two routes are 404 there, as each unknown file of _trebi/.
	switch {
	case v.Via == ViaNetwork && l.opts.SignIn != nil && rest == signInRoute:
		l.serveSignIn(w, r, a, v)
		return
	case v.Via == ViaNetwork && l.opts.SignIn != nil && rest == signOutRoute:
		l.serveSignOut(w, r, a, v)
		return
	case v.Kind == ViewerNone:
		l.serveSignedOut(w, r, a, rest)
		return
	}
	if strings.HasPrefix(rest, trebiFolder) {
		switch {
		case rest == core.ChatStreamPath:
			l.serveChatStream(w, r, a, v)
		case rest == bridgePath:
			l.serveBridge(w, r, a, v)
		case l.opts.Snapshots != nil && strings.HasPrefix(rest, snapshotsRoute):
			l.serveSnapshot(w, r, a, rest, v)
		case l.opts.Records != nil && rest == liveRoute:
			l.serveLive(w, r, a, v)
		case l.opts.Records != nil && (rest == recordsRoute || strings.HasPrefix(rest, recordsRoute+"/")):
			l.serveRecords(w, r, a, rest, v)
		case l.opts.Files != nil && (rest == filesRoute || strings.HasPrefix(rest, filesRoute+"/")):
			l.serveFiles(w, r, a, strings.TrimPrefix(strings.TrimPrefix(rest, filesRoute), "/"), v)
		default:
			l.serveDesign(w, r, a, strings.TrimPrefix(rest, trebiFolder))
		}
		return
	}
	if a.serviceRoute(rest) {
		l.proxy(w, r, a, v)
		return
	}
	for _, dir := range a.Manifest.Data.Serve {
		if strings.HasPrefix(rest, dir) {
			// These hold records and their files, with no check of the reader.
			if a.Manifest.Records.EachPerson() && (strings.HasPrefix(rest, filesFolder+"/") || strings.HasPrefix(rest, snapshotsFolder+"/") || strings.HasPrefix(rest, a.Manifest.Data.Database)) {
				l.notFound(w)
				return
			}
			l.serveData(w, r, a, rest)
			return
		}
	}
	l.servePage(w, r, a, rest, v)
}

// serveSignedOut answers a browser of the private network with no session: the files of the look, the sign-in page for a page, and 401 for each other request.
func (l *Listener) serveSignedOut(w http.ResponseWriter, r *http.Request, a App, rest string) {
	if file, ok := strings.CutPrefix(rest, trebiFolder); ok && lookType(file) != "" {
		l.serveDesign(w, r, a, file)
		return
	}
	get := (r.Method == http.MethodGet || r.Method == http.MethodHead) && r.Header.Get("Upgrade") == ""
	// A service and a data folder can serve a page. There, only a navigation of the browser gets the sign-in.
	navigation := r.Header.Get("Sec-Fetch-Mode") == "navigate" || strings.Contains(r.Header.Get("Accept"), "text/html")
	api := a.serviceRoute(rest) || slices.ContainsFunc(a.Manifest.Data.Serve, func(dir string) bool { return strings.HasPrefix(rest, dir) })
	if get && !strings.HasPrefix(rest, trebiFolder) && (!api || navigation) {
		l.writeSignIn(w, r, a, http.StatusUnauthorized, signInPage{Next: r.URL.RequestURI()})
		return
	}
	w.Header().Set("Cache-Control", "no-store")
	l.writeError(w, http.StatusUnauthorized, "unauthorized", signedOutMessage)
}

// serveLibrary serves /_t/<lib>@<major>/<file> from the page library.
func (l *Listener) serveLibrary(w http.ResponseWriter, r *http.Request, rest string) {
	if r.Method != http.MethodGet && r.Method != http.MethodHead {
		l.notFound(w)
		return
	}
	key, file, _ := strings.Cut(rest, "/")
	switch err := l.opts.Elements.Serve(w, r, key, file); {
	case err == nil:
	case errors.Is(err, elements.ErrNotFound):
		l.notFound(w)
	default:
		// Serve set the headers of the file before it failed. An error reply
		// must not carry the cache rules of that file.
		w.Header().Del("Cache-Control")
		w.Header().Del("ETag")
		l.writeError(w, http.StatusInternalServerError, "internal", err.Error())
	}
}

// lookType is the content type of a file of the look, or "" for each other name.
func lookType(file string) string {
	switch file {
	case string(IconSVG):
		return "image/svg+xml"
	case string(Icon32), string(IconApple), string(Icon192), string(Icon512), string(IconMaskable):
		return "image/png"
	case webManifestFile:
		return "application/manifest+json"
	case designCSSFile:
		return "text/css; charset=utf-8"
	}
	return ""
}

// serveDesign serves one file of the look of a. Each other name is 404. The
// ETag holds the title, because the hash of the look does not.
func (l *Listener) serveDesign(w http.ResponseWriter, r *http.Request, a App, file string) {
	ctype := lookType(file)
	if ctype == "" {
		l.notFound(w)
		return
	}
	if r.Method != http.MethodGet && r.Method != http.MethodHead {
		l.writeError(w, http.StatusMethodNotAllowed, "method_not_allowed", "use GET or HEAD")
		return
	}
	d, g, err := l.apps.Design(r.Context(), a)
	if err != nil {
		l.writeError(w, http.StatusInternalServerError, "internal", err.Error())
		return
	}
	h := w.Header()
	var body []byte
	switch file {
	case string(IconSVG):
		h.Set("Content-Security-Policy", "default-src 'none'; style-src 'unsafe-inline'")
		body = []byte(d.IconSVG)
	case webManifestFile:
		body = DefaultDesignKit().WebManifest(d, a.Manifest.Title, appBase(a.Name))
	case designCSSFile:
		body = DefaultDesignKit().CSS(d)
	default:
		if l.opts.Icons == nil {
			l.notFound(w)
			return
		}
		body, err = l.opts.Icons.File(r.Context(), a.ArtifactID, d, g, IconFile(file))
		if errors.Is(err, chart.ErrUnavailable) {
			l.log.WarnContext(r.Context(), "app icon draw", "artifact_id", a.ArtifactID, "file", file, "err", err)
			l.notFound(w)
			return
		}
		if err != nil {
			l.writeError(w, http.StatusInternalServerError, "internal", err.Error())
			return
		}
	}
	h.Set("X-Content-Type-Options", "nosniff")
	h.Set("Cache-Control", "no-cache")
	h.Set("ETag", designTag(d.Hash, a.Manifest.Title))
	h.Set("Content-Type", ctype)
	http.ServeContent(w, r, file, time.Time{}, bytes.NewReader(body))
}

// designPage adds the tags of the look of a to the HTML page content with the
// hash sum, and gives its ETag. A page over maxDesignPage stays as it is.
func (l *Listener) designPage(ctx context.Context, a App, content io.ReadSeeker, sum, up string) (io.ReadSeeker, string, error) {
	page, err := io.ReadAll(io.LimitReader(content, maxDesignPage+1))
	if err != nil {
		return nil, "", err
	}
	if len(page) > maxDesignPage {
		_, err = content.Seek(0, io.SeekStart)
		return content, `"` + sum + `"`, err
	}
	d, _, err := l.apps.Design(ctx, a)
	if err != nil {
		return nil, "", err
	}
	// The tag holds the script, else a browser keeps a page with the old one after a 304.
	return bytes.NewReader(injectDesignHead(page, d, up, l.opts.Elements != nil)), designTag(sum, d.Hash+captureTag()), nil
}

// captureTag is the recorder of a page that does not load the page library. It has no request before the load of the page.
func captureTag() string { return "<script>" + elements.CaptureInline + "</script>" }

// designTag is the ETag of an answer that is made from these two values.
func designTag(a, b string) string {
	sum := sha256.Sum256([]byte(a + "\x00" + b))
	return `"` + hex.EncodeToString(sum[:]) + `"`
}

// pageHead is where the tags of a look go in an HTML page.
type pageHead struct {
	at    int             // after the <head> start tag, or else after the doctype and the <html> tag
	theme int             // where data-theme goes in the <html> tag, or -1
	own   map[string]bool // the rel values of the links of the page
	// recorded is true for a page that loads a library with the recorder in it.
	recorded bool
}

func scanHead(page []byte) pageHead {
	z := html.NewTokenizer(bytes.NewReader(page))
	p := pageHead{theme: -1, own: map[string]bool{}}
	pos, start, head := 0, 0, -1
	for tt := z.Next(); tt != html.ErrorToken; tt = z.Next() {
		from := pos
		pos += len(z.Raw())
		if tt == html.DoctypeToken {
			start = pos
		}
		if tt != html.StartTagToken && tt != html.SelfClosingTagToken {
			continue
		}
		t := z.Token()
		attr := func(key string) (string, bool) {
			i := slices.IndexFunc(t.Attr, func(a html.Attribute) bool { return a.Key == key })
			if i < 0 {
				return "", false
			}
			return t.Attr[i].Val, true
		}
		switch t.DataAtom {
		case atom.Html:
			start = pos
			if _, ok := attr("data-theme"); !ok {
				p.theme = from + len("<html")
			}
		case atom.Head:
			if head < 0 {
				head = pos
			}
		case atom.Script:
			src, _ := attr("src")
			if strings.Contains(src, libraryPrefix+"elements@") || strings.Contains(src, libraryPrefix+"app@") {
				p.recorded = true
			}
		case atom.Link:
			rel, _ := attr("rel")
			for _, v := range strings.Fields(strings.ToLower(rel)) {
				p.own[v] = true
			}
		}
	}
	p.at = head
	if head < 0 {
		p.at = start
	}
	return p
}

// injectDesignHead puts the tags of the look d after the <head> start tag. up
// is the path from the page to the root of the app. A page with no <head> gets
// them at the start, after its doctype and <html> tag: a tag before the
// doctype changes how a browser draws the page. With capture, a page that has
// no recorder gets one, before each other script.
func injectDesignHead(page []byte, d Design, up string, capture bool) []byte {
	p := scanHead(page)
	var tags strings.Builder
	if capture && !p.recorded {
		tags.WriteString(captureTag())
	}
	link := func(rel, file, more string) {
		if !p.own[rel] {
			fmt.Fprintf(&tags, `<link rel="%s" href="%s%s%s"%s>`, rel, up, trebiFolder, file, more)
		}
	}
	link("icon", string(IconSVG), ` type="image/svg+xml"`)
	link("icon", string(Icon32), ` sizes="32x32"`)
	link("apple-touch-icon", string(IconApple), "")
	link("manifest", webManifestFile, "")
	fmt.Fprintf(&tags, `<meta name="theme-color" content="%s"><meta name="apple-mobile-web-app-title" content="%s">`,
		html.EscapeString(d.Light.Primary), html.EscapeString(d.ShortName))
	fmt.Fprintf(&tags, `<link rel="stylesheet" href="%s%s%s">`, up, trebiFolder, designCSSFile)

	out := slices.Insert(slices.Clone(page), p.at, []byte(tags.String())...)
	// The <html> tag is before the head, so its place did not move.
	if p.theme >= 0 && p.theme <= p.at && (d.Theme == ThemeLight || d.Theme == ThemeDark) {
		out = slices.Insert(out, p.theme, []byte(` data-theme="`+string(d.Theme)+`"`)...)
	}
	return out
}

// servePage serves the newest version of a at rest. The empty rest is the
// entry: the shell of a React page, or the page itself. The build of a React
// page sits under __build/. Each other file is in the folder of the entry. A
// GET of the entry is the opening of the app by a viewer: it makes a row of
// the activity.
func (l *Listener) servePage(w http.ResponseWriter, r *http.Request, a App, rest string, v Viewer) { //nolint:gocyclo // one branch for each kind of file and fault
	if r.Method != http.MethodGet && r.Method != http.MethodHead {
		l.writeError(w, http.StatusMethodNotAllowed, "method_not_allowed", "use GET or HEAD")
		return
	}
	if a.Manifest.HasViewsPage() {
		if rest == "" {
			l.serveViews(w, r, a, v)
			return
		}
		// The web root is the whole bundle, so keep the other files private.
		if !strings.HasPrefix(rest, viewsFolder) {
			l.notFound(w)
			return
		}
	}
	p := rest
	if rest != "" && !strings.HasPrefix(rest, buildPrefix) {
		p = a.Manifest.WebRoot() + rest
	}
	rc, f, err := l.pages.OpenAppFile(r.Context(), a.ArtifactID, a.Version, p)
	switch {
	case errors.Is(err, artifacts.ErrNotFound):
		l.notFound(w)
		return
	case errors.Is(err, artifacts.ErrBadCap):
		l.writeError(w, http.StatusServiceUnavailable, "unavailable", "The pages of apps are not available now.")
		return
	case err != nil:
		l.writeError(w, http.StatusInternalServerError, "internal", err.Error())
		return
	}
	defer rc.Close()
	content, ok := rc.(io.ReadSeeker)
	if !ok {
		// The page host builds a shell in memory. A shell is small.
		var body []byte
		if body, err = io.ReadAll(rc); err != nil {
			l.writeError(w, http.StatusInternalServerError, "internal", err.Error())
			return
		}
		content = bytes.NewReader(body)
	}
	csp := pageCSP(l.uiOrigins(r.Context()))
	tag := `"` + f.SHA256 + `"`
	if strings.HasPrefix(f.MIME, "text/html") {
		if content, tag, err = l.designPage(r.Context(), a, content, f.SHA256, strings.Repeat("../", strings.Count(rest, "/"))); err != nil {
			l.writeError(w, http.StatusInternalServerError, "internal", err.Error())
			return
		}
		tag = designTag(tag, csp) // a browser can keep the old policy after a 304
	}
	h := w.Header()
	h.Set("Content-Security-Policy", csp)
	h.Set("X-Content-Type-Options", "nosniff")
	h.Set("Cache-Control", "no-cache")
	h.Set("ETag", tag)
	h.Set("Content-Type", f.MIME)
	if rest == "" && r.Method == http.MethodGet {
		l.recordOpen(r, a, v)
	}
	http.ServeContent(w, r, path.Base(p), time.Time{}, content)
}

// serveViews serves the views page of the kit as the entry of a, with the views of a in it.
func (l *Listener) serveViews(w http.ResponseWriter, r *http.Request, a App, v Viewer) {
	d, _, err := l.apps.Design(r.Context(), a)
	var page []byte
	if err == nil {
		page, err = viewsPage(l.opts.Elements, a, d.Icon)
	}
	if errors.Is(err, elements.ErrNotFound) {
		l.writeError(w, http.StatusServiceUnavailable, "unavailable", "The pages of apps are not available now.")
		return
	}
	if err != nil {
		l.writeError(w, http.StatusInternalServerError, "internal", err.Error())
		return
	}
	sum := sha256.Sum256(page)
	content, tag, err := l.designPage(r.Context(), a, bytes.NewReader(page), hex.EncodeToString(sum[:]), "")
	if err != nil {
		l.writeError(w, http.StatusInternalServerError, "internal", err.Error())
		return
	}
	csp := pageCSP(l.uiOrigins(r.Context()))
	h := w.Header()
	h.Set("Content-Security-Policy", csp)
	h.Set("X-Content-Type-Options", "nosniff")
	h.Set("Cache-Control", "no-cache")
	h.Set("ETag", designTag(tag, csp))
	h.Set("Content-Type", "text/html; charset=utf-8")
	if r.Method == http.MethodGet {
		l.recordOpen(r, a, v)
	}
	http.ServeContent(w, r, "index.html", time.Time{}, content)
}

// viewsPage is the views page of the kit with the views of a in it. Errors: elements.ErrNotFound when the library has no kit.
func viewsPage(lib *elements.Library, a App, icon string) ([]byte, error) {
	if lib == nil {
		return nil, elements.ErrNotFound
	}
	page, err := lib.ReadFile(kitBuild, "views.html")
	if err != nil {
		return nil, err
	}
	// Marshal escapes <, so a text cannot end the script element.
	cfg, err := json.Marshal(struct {
		Title string     `json:"title"`
		Icon  string     `json:"icon,omitempty"`
		Views []ViewSpec `json:"views"`
	}{a.Manifest.Title, icon, a.Manifest.Views})
	if err != nil {
		return nil, err
	}
	return bytes.Replace(page, []byte("<!--trebi:app-->"),
		slices.Concat([]byte(`<script type="application/json" id="trebi-app">`), cfg, []byte("</script>")), 1), nil
}

// recordOpen writes one row of app.opened for the viewer of a. A viewer makes one row per app per hour. A record error is logged and does not fail the page.
func (l *Listener) recordOpen(r *http.Request, a App, v Viewer) {
	if l.apps == nil {
		return
	}
	actor := v.Actor()
	key := a.ArtifactID + "|" + actor
	if !l.opens.take(key, time.Now()) {
		return
	}
	if err := l.apps.RecordActivity(r.Context(), a.ArtifactID, Activity{Kind: ActivityOpened, Actor: actor, Text: openedText}, nil); err != nil {
		l.opens.undo(key)
		if r.Context().Err() == nil {
			l.log.WarnContext(r.Context(), "app opened", "artifact_id", a.ArtifactID, "err", err)
		}
	}
}

// viewerOpens is the time of the last row of app.opened of each viewer of each app. A viewer makes a new row an hour after the last one.
type viewerOpens struct {
	mu       sync.Mutex
	lastOpen map[string]time.Time
}

// take reports whether a row is due for key, and counts it. The keys of an hour ago go.
func (o *viewerOpens) take(key string, now time.Time) bool {
	o.mu.Lock()
	defer o.mu.Unlock()
	for k, t := range o.lastOpen {
		if now.Sub(t) >= openWindow {
			delete(o.lastOpen, k)
		}
	}
	if now.Sub(o.lastOpen[key]) < openWindow {
		return false
	}
	if o.lastOpen == nil {
		o.lastOpen = map[string]time.Time{}
	}
	o.lastOpen[key] = now
	return true
}

// undo forgets the row of key, so that the next opening tries again.
func (o *viewerOpens) undo(key string) {
	o.mu.Lock()
	defer o.mu.Unlock()
	delete(o.lastOpen, key)
}

// serveData serves the file rel of the data folder of a, read only. rel is
// under a folder that the app serves. The file opens through the data folder,
// so a link cannot leave that folder.
func (l *Listener) serveData(w http.ResponseWriter, r *http.Request, a App, rel string) {
	if r.Method != http.MethodGet && r.Method != http.MethodHead {
		l.writeError(w, http.StatusMethodNotAllowed, "method_not_allowed", "use GET or HEAD")
		return
	}
	root, err := os.OpenRoot(home.AppDataDir(a.ArtifactID))
	if err != nil {
		l.notFound(w)
		return
	}
	defer root.Close()
	f, err := root.Open(rel)
	if err != nil {
		l.notFound(w)
		return
	}
	defer f.Close()
	fi, err := f.Stat()
	if err != nil || fi.IsDir() {
		l.notFound(w)
		return
	}
	h := w.Header()
	h.Set("Content-Security-Policy", pageCSP(l.uiOrigins(r.Context())))
	h.Set("X-Content-Type-Options", "nosniff")
	h.Set("Cache-Control", "no-cache")
	// The type comes from the extension when a table of Trebi names it, as for a bundle file. The system knows no STEP model, and a sniff reads it as text.
	if t := artifacts.ExtMIME(rel); t != "" {
		h.Set("Content-Type", t)
	}
	// A version of a fast copy never changes.
	if strings.HasPrefix(rel, snapshotsFolder+"/") && path.Ext(rel) == ".parquet" {
		h.Set("Cache-Control", "private, max-age=31536000, immutable")
		h.Set("Content-Type", "application/vnd.apache.parquet")
	}
	http.ServeContent(w, r, path.Base(rel), fi.ModTime(), f)
}

// serveFiles takes an upload at _trebi/files, and serves a stored file under it. An upload has the rules of the bridge: a page of this address only, and a viewer who can write. The body is the file itself.
func (l *Listener) serveFiles(w http.ResponseWriter, r *http.Request, a App, rest string, v Viewer) { //nolint:funlen,gocyclo // the checks of one route, in order
	upload := rest == ""
	switch {
	case upload && r.Method != http.MethodPost:
		l.writeError(w, http.StatusMethodNotAllowed, "method_not_allowed", "use POST")
		return
	case !upload && r.Method != http.MethodGet && r.Method != http.MethodHead:
		l.writeError(w, http.StatusMethodNotAllowed, "method_not_allowed", "use GET or HEAD")
		return
	case upload && !l.sameOrigin(r, v):
		l.refuse(w, r, refuseOrigin, originRefused)
		return
	}
	q := r.URL.Query()
	if !upload {
		thumb, err := strconv.Atoi(cmp.Or(q.Get("thumb"), "0"))
		if err != nil {
			thumb = -1 // Open refuses it
		}
		pv := v.page()
		f, ref, err := l.opts.Files.Open(r.Context(), a, rest, thumb, RecordActor{Viewer: &pv})
		if err != nil {
			WriteFileError(w, err)
			return
		}
		defer f.Close()
		ServeFile(w, r, f, ref)
		return
	}
	if v.ReadOnly {
		l.writeError(w, http.StatusForbidden, "not_allowed", "you can only read the data of this app")
		return
	}
	err := l.uploads.Allow(a.ArtifactID+"|"+v.ID(), uploadsAMinute, time.Minute)
	var field records.Field
	if err == nil {
		field, err = l.opts.Files.field(a, q.Get("type"), q.Get("field"))
	}
	name, nameErr := url.PathUnescape(r.Header.Get(fileNameHeader))
	if nameErr != nil {
		name = ""
	}
	var ref FileRef
	if err == nil {
		ref, err = l.opts.Files.Put(r.Context(), a, PutFile{Type: q.Get("type"), Field: q.Get("field"), Name: name, By: v.Actor(),
			Body: http.MaxBytesReader(w, r.Body, field.MaxBytes()), Length: r.ContentLength})
	}
	if err != nil {
		WriteFileError(w, err)
		return
	}
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(http.StatusCreated)
	_ = json.NewEncoder(w).Encode(ref) // the client went away
}

// serveBridge passes one call of the page bridge of a to the bridge. The
// page of the app is the top window, so it has no host that speaks for it.
// The rules keep a page of another origin out, because all apps share one
// origin: POST only, JSON only, and a request from a page of this address
// only (sameOrigin).
func (l *Listener) serveBridge(w http.ResponseWriter, r *http.Request, a App, v Viewer) {
	if r.Method != http.MethodPost {
		l.writeError(w, http.StatusMethodNotAllowed, "method_not_allowed", "use POST")
		return
	}
	if !l.sameOrigin(r, v) {
		l.refuse(w, r, refuseOrigin, originRefused)
		return
	}
	if ct, _, err := mime.ParseMediaType(r.Header.Get("Content-Type")); err != nil || ct != "application/json" {
		l.writeError(w, http.StatusUnsupportedMediaType, "unsupported_media_type", "send application/json")
		return
	}
	b := l.pageBridge()
	if b == nil {
		l.writeError(w, http.StatusServiceUnavailable, "unavailable", "The page bridge of the apps is not available now.")
		return
	}
	trace := NewTrace()
	w.Header().Set(traceHeader, trace)
	r = r.WithContext(WithTrace(r.Context(), trace))
	b.ServeAppBridge(w, r, artifacts.AppPage{ArtifactID: a.ArtifactID, N: a.Version, Viewer: v.page()})
}

// serveChatStream passes a page of a to the stream of one of its chat threads. The rules of serveBridge keep a page of another origin out.
func (l *Listener) serveChatStream(w http.ResponseWriter, r *http.Request, a App, v Viewer) {
	if r.Method != http.MethodGet {
		l.writeError(w, http.StatusMethodNotAllowed, "method_not_allowed", "use GET")
		return
	}
	if !l.sameOrigin(r, v) {
		l.refuse(w, r, refuseOrigin, originRefused)
		return
	}
	l.mu.Lock()
	chat, end := l.chat, l.views
	l.mu.Unlock()
	if chat == nil {
		l.writeError(w, http.StatusServiceUnavailable, "unavailable", "The chat of the apps is not available now.")
		return
	}
	ctx, cancel := context.WithCancel(r.Context())
	defer cancel()
	defer context.AfterFunc(end, cancel)()
	chat.ServeStream(w, r.WithContext(ctx), artifacts.AppPage{ArtifactID: a.ArtifactID, N: a.Version, Viewer: v.page()})
}

// viewer is who makes a request to a. An app that is not for the network does
// not exist there, and one that waits for its approval says so. A browser of
// the network is the viewer of its sign-in cookies. When it has only a session
// that cannot open a, the app does not exist, but the sign-in still answers.
func (l *Listener) viewer(w http.ResponseWriter, r *http.Request, a App, fromNetwork bool) (Viewer, bool) {
	var v Viewer
	var err error
	if !fromNetwork {
		v, err = l.opts.Viewers.Local(r.Context(), a)
	} else {
		if err := l.exposed(r.Context(), a); err != nil {
			l.writeHidden(w, err)
			return v, false
		}
		v, err = l.signedIn(r, a)
		if errors.Is(err, ErrNotYourApp) {
			file, ok := strings.CutPrefix(r.URL.Path, appBase(a.Name)+trebiFolder)
			if !ok || file != signInFile && file != signOutFile && lookType(file) == "" {
				l.notFound(w)
				return v, false
			}
			err = nil // v has no session
		}
	}
	if err != nil {
		l.writeError(w, http.StatusInternalServerError, "internal", err.Error())
		return v, false
	}
	return v, true
}

// signedIn is the viewer of the sign-in cookies of r. The session of a person comes first. The session of a guest counts when there is none, or when that person cannot open a. With no session, the viewer is ViewerNone. Errors: ErrNotYourApp when no session opens a.
func (l *Listener) signedIn(r *http.Request, a App) (Viewer, error) {
	none := Viewer{Via: ViaNetwork, Kind: ViewerNone, ReadOnly: true}
	if l.opts.SignIn == nil {
		return none, nil
	}
	var denied error
	for _, name := range []string{personCookie, guestCookie} {
		sess, ok, err := l.session(r, name)
		if err != nil {
			return none, err
		}
		if !ok {
			continue
		}
		v, err := l.opts.Viewers.Network(r.Context(), a, sess)
		if errors.Is(err, ErrNotYourApp) {
			denied = err
			continue
		}
		return v, err
	}
	return none, denied
}

// serveRecords answers the records API of a to its page. All apps share one origin, so each method must come from a page of this address, and a body must be JSON.
func (l *Listener) serveRecords(w http.ResponseWriter, r *http.Request, a App, rest string, v Viewer) {
	w.Header().Set("Cache-Control", "no-store")
	if !l.sameOrigin(r, v) {
		l.refuse(w, r, refuseOrigin, originRefused)
		return
	}
	if r.Method == http.MethodPost || r.Method == http.MethodPatch {
		if ct, _, err := mime.ParseMediaType(r.Header.Get("Content-Type")); err != nil || ct != "application/json" {
			l.writeError(w, http.StatusUnsupportedMediaType, "unsupported_media_type", "send application/json")
			return
		}
	}
	pv := v.page()
	status, out, err := l.records(w, r, a.ArtifactID, strings.TrimPrefix(rest, recordsRoute), RecordActor{Viewer: &pv})
	switch {
	case err != nil:
		l.writeRecordsError(w, err)
	case status == http.StatusMethodNotAllowed:
		l.writeError(w, status, "method_not_allowed", "this path does not take "+r.Method)
	case status == http.StatusNotFound:
		l.notFound(w)
	default:
		w.Header().Set("Content-Type", "application/json")
		w.WriteHeader(status)
		_ = json.NewEncoder(w).Encode(out) // the client went away
	}
}

// serveLive sends the changes of the records of a to one page, over a WebSocket. The page reads each record again.
func (l *Listener) serveLive(w http.ResponseWriter, r *http.Request, a App, v Viewer) { //nolint:gocyclo,funlen // the checks, then the loop of one socket
	if r.Method != http.MethodGet {
		l.writeError(w, http.StatusMethodNotAllowed, "method_not_allowed", "use GET")
		return
	}
	if !l.sameOrigin(r, v) {
		l.refuse(w, r, refuseOrigin, originRefused)
		return
	}
	q := r.URL.Query()
	after := int64(-1)
	if s := q.Get("after"); s != "" {
		n, err := strconv.ParseInt(s, 10, 64)
		if err != nil || n < 0 {
			l.writeError(w, http.StatusBadRequest, "validation", "after: must be a number")
			return
		}
		after = n
	}
	var types []string
	if s := q.Get("records"); s != "" {
		types = strings.Split(s, ",")
	}
	t, err := l.opts.Records.Target(r.Context(), a.ArtifactID)
	if err == nil {
		pv := v.page()
		t.Reader, err = l.opts.Records.reader(r.Context(), a, RecordActor{Viewer: &pv})
	}
	if err != nil {
		l.writeRecordsError(w, err)
		return
	}
	l.live.Add(1)
	defer l.live.Done()
	sub, err := l.opts.Records.hub.Subscribe(r.Context(), t, after, types, v.remote())
	if errors.Is(err, records.ErrTooManySockets) {
		l.writeError(w, http.StatusTooManyRequests, "rate_limited", err.Error())
		return
	}
	if err != nil {
		l.writeRecordsError(w, err)
		return
	}
	defer sub.Close()
	// sameOrigin passed, and it knows the origin of the private network.
	up := websocket.Upgrader{CheckOrigin: func(*http.Request) bool { return true }}
	conn, err := up.Upgrade(w, r, nil)
	if err != nil {
		return // Upgrade answered
	}
	defer conn.Close()
	conn.SetReadLimit(liveReadLimit)
	alive := func(string) error { return conn.SetReadDeadline(time.Now().Add(liveSilence)) }
	_ = alive("") // a dead connection fails the read
	conn.SetPongHandler(alive)
	gone := make(chan struct{})
	go func() { // stop: the peer closes, the deadline passes, or conn.Close
		defer close(gone)
		for {
			if _, _, err := conn.NextReader(); err != nil {
				return
			}
		}
	}()
	ping := time.NewTicker(livePing)
	defer ping.Stop()
	code := 0 // the close code of an end from this side
	for code == 0 {
		select {
		case <-gone:
			return
		case <-ping.C:
			err = conn.WriteControl(websocket.PingMessage, nil, time.Now().Add(liveWriteWait))
		case fr := <-sub.Frames():
			_ = conn.SetWriteDeadline(time.Now().Add(liveWriteWait)) // the write reports a dead connection
			err = conn.WriteJSON(fr)
		case code = <-sub.Done():
		case <-r.Context().Done(): // the session ended, or the access changed
			code = core.ClosePolicy
		}
		if err != nil {
			return
		}
	}
	// A client that is gone needs no close frame.
	_ = conn.WriteControl(websocket.CloseMessage, websocket.FormatCloseMessage(code, ""), time.Now().Add(liveWriteWait))
	select { // the answer of the client, so that the close frame is not lost
	case <-gone:
	case <-time.After(time.Second):
	}
}

// records runs one request of the records API. sub is the path under the root: "", /<type>, /<type>/aggregate, or /<type>/<id>.
func (l *Listener) records(w http.ResponseWriter, r *http.Request, id, sub string, who RecordActor) (int, any, error) { //nolint:gocyclo // one case for each route
	ctx, rec := r.Context(), l.opts.Records
	query, err := url.ParseQuery(r.URL.RawQuery)
	if err != nil {
		return 0, nil, &records.QueryError{Param: "query", Message: "is not valid"}
	}
	typ, rid, item := strings.Cut(strings.TrimPrefix(sub, "/"), "/")
	var out any
	switch {
	case strings.Contains(rid, "/"):
		return http.StatusNotFound, nil, nil
	case sub == "" && r.Method == http.MethodGet:
		out, err = rec.Types(ctx, id, who)
	case sub == "":
		return http.StatusMethodNotAllowed, nil, nil
	case !item && r.Method == http.MethodGet:
		var q records.Query
		if q, err = records.ParseQuery(query); err == nil {
			out, err = rec.List(ctx, id, typ, q, who)
		}
	case !item && r.Method == http.MethodPost:
		var body core.RecordWrite
		if body, err = records.ReadWrite(w, r); err == nil {
			out, err = rec.Add(ctx, id, typ, body, who)
		}
		return http.StatusCreated, out, err
	case rid == "aggregate" && r.Method == http.MethodGet:
		var q records.AggQuery
		if q, err = records.ParseAggQuery(query); err == nil {
			out, err = rec.Aggregate(ctx, id, typ, q, who)
		}
	case !item || rid == "aggregate":
		return http.StatusMethodNotAllowed, nil, nil
	case r.Method == http.MethodGet:
		out, err = rec.Get(ctx, id, typ, rid, who)
	case r.Method == http.MethodPatch:
		var body core.RecordWrite
		if body, err = records.ReadWrite(w, r); err == nil {
			out, err = rec.Change(ctx, id, typ, rid, body, who)
		}
	case r.Method == http.MethodDelete:
		var revision *int64
		if revision, err = records.ParseIfRevision(query); err == nil {
			out, err = rec.Remove(ctx, id, typ, rid, revision, who)
		}
	default:
		return http.StatusMethodNotAllowed, nil, nil
	}
	return http.StatusOK, out, err
}

func (l *Listener) writeRecordsError(w http.ResponseWriter, err error) {
	switch {
	case errors.Is(err, ErrNeedsApproval):
		l.writeError(w, http.StatusForbidden, "needs_approval", "A change of the data of this app waits for approval in the Inbox.")
	case errors.Is(err, artifacts.ErrNotFound):
		l.notFound(w)
	case errors.Is(err, artifacts.ErrNotAllowed):
		l.writeError(w, http.StatusForbidden, "not_allowed", "You can only read the data of this app.")
	default:
		records.WriteError(w, err)
	}
}

// proxy passes a request under a service route of a to the service of the
// app. The public path stays as it is. A live connection and a method that
// changes data must come from a page of this address (sameOrigin), and from a
// viewer who can write. The service gets no sign-in cookie and no identity
// header, and it cannot set a sign-in cookie. The X-Trebi- headers name the
// viewer v. release runs once, when the answer ends or when a connection that
// changed protocol closes.
func (l *Listener) proxy(w http.ResponseWriter, r *http.Request, a App, v Viewer) { //nolint:gocyclo // the checks, then the rules of one request
	// A socket can send, so it counts as a change.
	change := r.Header.Get("Upgrade") != "" || (r.Method != http.MethodGet && r.Method != http.MethodHead && r.Method != http.MethodOptions)
	if change && !l.sameOrigin(r, v) {
		l.refuse(w, r, refuseOrigin, originRefused)
		return
	}
	// A service can forget the check of a read-only viewer, so Trebi holds it here.
	if change && v.ReadOnly {
		l.writeError(w, http.StatusForbidden, "read_only", "You can only read the data of this app.")
		return
	}
	back := l.backends()
	if back == nil {
		l.writeError(w, http.StatusServiceUnavailable, "app_not_running", "The service of this app does not run now.")
		return
	}
	ctx, cancel := context.WithTimeout(r.Context(), l.opts.StartWait)
	addr, release, err := back.Acquire(ctx, a.ArtifactID)
	cancel()
	if err != nil {
		l.writeAcquireError(w, err)
		return
	}
	defer release() // when the answer ends, or when a connection that changed protocol closes
	target, err := url.Parse("http://" + addr)
	if err != nil {
		l.writeError(w, http.StatusBadGateway, "app_failed", "The service of this app gave an address that is not valid.")
		return
	}
	trace, detailed := NewTrace(), l.apps.AppLog().Detailed(r.Context(), a.ArtifactID)
	rp := &httputil.ReverseProxy{
		Rewrite: func(pr *httputil.ProxyRequest) {
			pr.SetURL(target)
			pr.SetXForwarded()
			pr.Out.Header.Set("X-Forwarded-Prefix", appsPrefix+a.Name)
			if v.Via == ViaNetwork {
				// The node of the private network ends TLS, so the person uses https.
				pr.Out.Header.Set("X-Forwarded-Proto", "https")
			}
			for _, h := range strings.Split(identityHeaders, ",") {
				pr.Out.Header.Del(h)
			}
			dropSignInCookies(pr.Out.Header)
			for h := range pr.Out.Header {
				if strings.HasPrefix(h, trebiHeaders) {
					delete(pr.Out.Header, h)
				}
			}
			for h, value := range v.headers() {
				pr.Out.Header.Set(h, value)
			}
			pr.Out.Header.Set(traceHeader, trace)
			if detailed {
				pr.Out.Header.Set(detailHeader, "1")
			}
		},
		ModifyResponse: func(res *http.Response) error {
			dropSignInSetCookies(res.Header)
			res.Header.Set(traceHeader, trace) // the page can name the request
			return nil
		},
		ErrorHandler: func(w http.ResponseWriter, _ *http.Request, _ error) {
			w.Header().Set(traceHeader, trace)
			l.writeError(w, http.StatusBadGateway, "app_failed", "The service of this app did not answer.")
		},
	}
	rp.ServeHTTP(w, r)
}

// hostAllowed reports whether a request of that kind may carry the host name
// host. The names are compared with no case. An unmarked path under /apps/
// answers the loopback names of the bound address. A marked path answers the
// name of the node, also with the port of HTTPS. The library answers both. A
// listener that did not bind, and a node that does not say its name, answer
// nothing.
func (l *Listener) hostAllowed(ctx context.Context, host string, fromNetwork, library bool) bool {
	if l.addr == "" {
		return false
	}
	if slices.ContainsFunc(l.localHosts(), func(name string) bool { return strings.EqualFold(name, host) }) {
		return !fromNetwork // the mark answers the name of the node only
	}
	if !fromNetwork && !library {
		return false
	}
	node := l.opts.Tailnet.Host(ctx, l.addr)
	return node != "" && (strings.EqualFold(host, node) || strings.EqualFold(host, node+httpsKey))
}

// localHosts lists the names of the bound address on this machine: the
// address, and localhost with its port. It is nil when the listener did not
// bind.
func (l *Listener) localHosts() []string {
	if l.addr == "" {
		return nil
	}
	host, port, err := net.SplitHostPort(l.addr)
	if err != nil || net.ParseIP(host) == nil || !net.ParseIP(host).IsLoopback() {
		return []string{l.addr}
	}
	return []string{l.addr, "localhost:" + port}
}

// sameOrigin reports whether r comes from a page of this address, or from a
// program on this machine. A browser sends Sec-Fetch-Site on each request:
// same-site and cross-site come from another site. It sends Origin on a
// WebSocket upgrade and on each method that changes. Then Origin must be an
// origin of this address: http and a loopback name for a request from this
// machine, https and the name of the node for a marked request. A program
// sends no Origin. A phone has its own loopback address: Origin must be the
// host of the request.
func (l *Listener) sameOrigin(r *http.Request, v Viewer) bool {
	switch r.Header.Get("Sec-Fetch-Site") {
	case "", "same-origin":
	case "none":
		if v.Via == ViaPhone {
			return false
		}
	default:
		return false
	}
	origin := r.Header.Get("Origin")
	if origin == "" {
		return true
	}
	if v.Via == ViaPhone {
		return strings.HasPrefix(r.Host, "127.0.0.1:") && origin == "http://"+r.Host
	}
	if v.Via == ViaNetwork {
		node := l.opts.Tailnet.Host(r.Context(), l.addr)
		return node != "" && strings.EqualFold(origin, "https://"+node)
	}
	return slices.ContainsFunc(l.localHosts(), func(name string) bool { return strings.EqualFold(origin, "http://"+name) })
}

// refuse answers 403 forbidden and logs apps.request_refused with the reason.
func (l *Listener) refuse(w http.ResponseWriter, r *http.Request, reason, msg string) {
	l.log.WarnContext(r.Context(), "apps.request_refused", "reason", reason, "host", r.Host, "origin", r.Header.Get("Origin"),
		"sec_fetch_site", r.Header.Get("Sec-Fetch-Site"), "path", r.URL.Path)
	l.writeError(w, http.StatusForbidden, "forbidden", msg)
}

// backends returns the source of the addresses of the services.
func (l *Listener) backends() backends {
	l.mu.Lock()
	defer l.mu.Unlock()
	return l.back
}

// pageBridge returns the answer of the page bridge, or nil.
func (l *Listener) pageBridge() appBridge {
	l.mu.Lock()
	defer l.mu.Unlock()
	return l.bridge
}

func (l *Listener) closeSockets(code int) {
	if l.opts.Records != nil {
		l.opts.Records.hub.CloseAll(code)
	}
}

// writeAcquireError answers the error of Acquire.
func (l *Listener) writeAcquireError(w http.ResponseWriter, err error) {
	switch {
	case errors.Is(err, ErrNoService):
		l.writeError(w, http.StatusNotFound, "not_found", ErrNoService.Error())
	case errors.Is(err, ErrAppStopped):
		l.writeError(w, http.StatusServiceUnavailable, "app_stopped", "This app is stopped.")
	case errors.Is(err, ErrNeedsApproval):
		l.writeError(w, http.StatusForbidden, "needs_approval", "This app waits for approval in the Inbox.")
	case errors.Is(err, ErrAppCrashed):
		l.writeError(w, http.StatusBadGateway, "app_failed", ErrAppCrashed.Error()+".")
	case errors.Is(err, context.DeadlineExceeded):
		l.writeError(w, http.StatusGatewayTimeout, "app_slow", "The service of this app took too long to start.")
	default:
		l.writeError(w, http.StatusBadGateway, "app_failed", err.Error())
	}
}

func (l *Listener) notFound(w http.ResponseWriter) {
	l.writeError(w, http.StatusNotFound, "not_found", "not found")
}

// writeError answers with the error envelope of /v1.
func (l *Listener) writeError(w http.ResponseWriter, status int, code, msg string) {
	writeErrorBody(w, status, code, msg)
}

func writeErrorBody(w http.ResponseWriter, status int, code, msg string) {
	var body errorBody
	body.Error.Code, body.Error.Message = code, msg
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(status)
	_ = json.NewEncoder(w).Encode(body) // the client went away
}

// cleanFile reports whether rest can name a file under an app: a clean
// relative path with no segment that starts with a dot. The entry is "".
func cleanFile(rest string) bool {
	if rest == "" {
		return true
	}
	if !cleanPath(rest) {
		return false
	}
	return !slices.ContainsFunc(strings.Split(rest, "/"), func(seg string) bool { return strings.HasPrefix(seg, ".") })
}

// pageCSP is the Content-Security-Policy of an app page. ui are the origins
// that may frame it.
func pageCSP(ui []string) string {
	ancestors := "'self'"
	for _, o := range ui {
		ancestors += " " + o
	}
	return "default-src 'self'; script-src 'self' 'unsafe-inline' 'wasm-unsafe-eval'; style-src 'self' 'unsafe-inline'; " +
		"img-src 'self' data: blob:; font-src 'self' data:; media-src 'self' data: blob:; connect-src 'self'; " +
		"worker-src 'self' blob:; frame-src 'none'; frame-ancestors " + ancestors + "; form-action 'self'; base-uri 'self'; object-src 'none'"
}
