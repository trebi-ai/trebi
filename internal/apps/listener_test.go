package apps

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"image/jpeg"
	"io"
	"maps"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/gorilla/websocket"

	core "github.com/trebi-ai/trebi-artifacts"
	"github.com/trebi-ai/trebi-artifacts/elements"

	"github.com/trebi-ai/trebi/internal/artifacts"
	"github.com/trebi-ai/trebi/internal/config"
	"github.com/trebi-ai/trebi/internal/home"
	"github.com/trebi-ai/trebi/internal/mobile"
	"github.com/trebi-ai/trebi/internal/tools"
	"github.com/trebi-ai/trebi/internal/waittest"
)

// listenerManifest is an app description with a page in a folder, a served
// data folder, and a service route.
const listenerManifest = `{"schema":"trebi-app/1","kind":"app","title":"Designs","entry":"web/index.html",
  "runtime":{"bun":{}},
  "service":{"script":"src/server.ts","start":"on_demand","idle_stop":"30m","restart":"on-failure","health":"/healthz","routes":["/api/"]},
  "data":{"database":"app.db","serve":["designs/"]},"access":"local"}`

// pageCSPHead is the start of the Content-Security-Policy of an app page.
const pageCSPHead = "default-src 'self'; script-src 'self' 'unsafe-inline' 'wasm-unsafe-eval'; "

// TestListenerServesEntry serves the entry and a file next to it, with the
// headers of an app page.
func TestListenerServesEntry(t *testing.T) {
	l, _, _ := newListener(t, ListenerOptions{})
	files := listenerFiles()
	for path, want := range map[string]struct{ body, mime string }{
		"/apps/designs/":       {pageWithLook(t, l, files["web/index.html"]), "text/html; charset=utf-8"},
		"/apps/designs/app.js": {files["web/app.js"], "text/javascript"},
	} {
		w := serve(l, http.MethodGet, path, nil)
		h := w.Header()
		if w.Code != http.StatusOK || w.Body.String() != want.body || h.Get("Content-Type") != want.mime {
			t.Errorf("GET %s: %d %q %q", path, w.Code, w.Body.String(), h.Get("Content-Type"))
		}
		csp := h.Get("Content-Security-Policy")
		if !strings.HasPrefix(csp, pageCSPHead) || !strings.Contains(csp, "frame-ancestors 'self';") {
			t.Errorf("GET %s: CSP %q", path, csp)
		}
		if h.Get("X-Content-Type-Options") != "nosniff" || h.Get("Cache-Control") != "no-cache" || h.Get("ETag") == "" {
			t.Errorf("GET %s: headers %v", path, h)
		}
	}

	tag := serve(l, http.MethodGet, "/apps/designs/", nil).Header().Get("ETag")
	w := serve(l, http.MethodGet, "/apps/designs/", http.Header{"If-None-Match": {tag}})
	if w.Code != http.StatusNotModified || w.Body.Len() != 0 {
		t.Errorf("a known ETag: %d %q", w.Code, w.Body.String())
	}
	w = serve(l, http.MethodGet, "/apps/designs/", http.Header{"Range": {"bytes=0-8"}})
	if w.Code != http.StatusPartialContent || w.Body.String() != "<!doctype" {
		t.Errorf("a range: %d %q", w.Code, w.Body.String())
	}
	w = serve(l, http.MethodHead, "/apps/designs/", nil)
	if w.Code != http.StatusOK || w.Body.Len() != 0 {
		t.Errorf("HEAD: %d %q", w.Code, w.Body.String())
	}
	w = serve(l, http.MethodPost, "/apps/designs/", nil)
	if w.Code != http.StatusMethodNotAllowed || errorCode(w) != "method_not_allowed" {
		t.Errorf("POST: %d %q", w.Code, w.Body.String())
	}
}

func TestListenerFrameAncestors(t *testing.T) {
	cases := []struct {
		origins []string
		want    string
	}{
		{origins: []string{"http://127.0.0.1:7433", "http://localhost:7433"}, want: "frame-ancestors 'self' http://127.0.0.1:7433 http://localhost:7433;"},
		{want: "frame-ancestors 'self';"},
	}
	for _, c := range cases {
		l, _, _ := newListener(t, ListenerOptions{UIOrigins: func(string) []string { return c.origins }})
		w := serve(l, http.MethodGet, "/apps/designs/", nil)
		csp := w.Header().Get("Content-Security-Policy")
		if w.Code != http.StatusOK || !strings.Contains(csp, c.want) {
			t.Errorf("origins %v: %d, CSP %q, want %q", c.origins, w.Code, csp, c.want)
		}
	}

	// The name of the node is not known at the start. The same listener permits it on a later load, also for a browser that has the page.
	l, _, _ := newListener(t, ListenerOptions{UIOrigins: func(node string) []string { return UIOrigins("http", "0.0.0.0:7433", node) }})
	const origin = "http://" + nodeName + ":7433"
	first := serve(l, http.MethodGet, "/apps/designs/", nil).Header()
	if csp := first.Get("Content-Security-Policy"); strings.Contains(csp, nodeName) || !strings.Contains(csp, "http://localhost:7433") {
		t.Errorf("the policy before the name is known: %q", csp)
	}
	if v := l.NetworkView(context.Background(), config.AppsNetworkOff); !slices.Contains(v.UIOrigins, origin) {
		t.Errorf("the origins of the view: %v", v.UIOrigins)
	}
	w := serve(l, http.MethodGet, "/apps/designs/", http.Header{"If-None-Match": {first.Get("ETag")}})
	if csp := w.Header().Get("Content-Security-Policy"); w.Code != http.StatusOK || !strings.Contains(csp, " "+origin+" ") {
		t.Errorf("the policy after the name is known: %d %q", w.Code, csp)
	}
}

func TestListenerViewsPage(t *testing.T) {
	lib, err := elements.New(elements.FS())
	if err != nil {
		t.Fatal(err)
	}
	const title = "Cars </script><b>"
	l := viewsListener(t, lib, title, "")
	w := serve(l, http.MethodGet, "/apps/cars/", nil)
	body := w.Body.String()
	_, rest, ok := strings.Cut(body, `<script type="application/json" id="trebi-app">`)
	config, _, closed := strings.Cut(rest, "</script>")
	var cfg struct {
		Title string
		Views []map[string]any
	}
	if w.Code != http.StatusOK || !ok || !closed || strings.Contains(body, "<!--trebi:app-->") {
		t.Fatalf("the views page: %d %s", w.Code, body)
	}
	if err := json.Unmarshal([]byte(config), &cfg); err != nil || cfg.Title != title || len(cfg.Views) != 7 || cfg.Views[0]["sort"] != "-done_on" {
		t.Fatalf("the config %s: %v", config, err)
	}
	if h := w.Header(); !strings.HasPrefix(h.Get("Content-Security-Policy"), pageCSPHead) || h.Get("Cache-Control") != "no-cache" || h.Get("ETag") == "" {
		t.Errorf("headers %v", w.Header())
	}
	if !strings.Contains(body, "_trebi/") {
		t.Error("the page has no look of the app")
	}
	for path, code := range map[string]int{
		"/apps/cars/web/map.js": http.StatusOK,
		"/apps/cars/notes.txt":  http.StatusNotFound,
		"/_t/app@1/index.js":    http.StatusOK,
	} {
		if w := serve(l, http.MethodGet, path, nil); w.Code != code {
			t.Errorf("GET %s: %d, want %d", path, w.Code, code)
		}
	}

	own := viewsListener(t, lib, "Cars", "web/index.html")
	if w := serve(own, http.MethodGet, "/apps/cars/", nil); w.Code != http.StatusOK || !strings.Contains(w.Body.String(), "<title>Own</title>") {
		t.Errorf("an own entry wins: %d %s", w.Code, w.Body.String())
	}

	bare := viewsListener(t, nil, "Cars", "")
	if w := serve(bare, http.MethodGet, "/apps/cars/", nil); w.Code != http.StatusServiceUnavailable {
		t.Errorf("no kit: %d %s", w.Code, w.Body.String())
	}
}

func TestListenerWebRootOnly(t *testing.T) {
	l, _, _ := newListener(t, ListenerOptions{})
	for _, path := range []string{
		"/apps/designs/../trebi.json",
		"/apps/designs/%2e%2e/bun.lock",
		"/apps/designs/..%2Fpackage.json",
		"/apps/designs/.env",
		"/apps/designs/web/.env",
		"/apps/designs/trebi.json",     // outside the folder of the entry
		"/apps/designs/bun.lock",       // outside the folder of the entry
		"/apps/designs/web/index.html", // the folder of the entry is not in the address
		"/apps/designs/nope.js",
	} {
		w := serve(l, http.MethodGet, path, nil)
		if w.Code != http.StatusNotFound || errorCode(w) != "not_found" {
			t.Errorf("GET %s: %d %q, want 404", path, w.Code, w.Body.String())
		}
	}
}

func TestListenerDataServe(t *testing.T) {
	l, _, a := newListener(t, ListenerOptions{})
	data := home.AppDataDir(a.ArtifactID)
	for p, body := range map[string]string{
		"designs/a.png":     "png-bytes",
		"designs/.secret":   "hidden",
		"designs/sub/b.txt": "nested",
		"designs/t-v1.step": "ISO-10303-21;DATA;",
		"app.db":            "sqlite",
	} {
		if err := os.MkdirAll(filepath.Join(data, filepath.Dir(p)), 0o700); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(filepath.Join(data, p), []byte(body), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	outside := filepath.Join(t.TempDir(), "outside.txt")
	if err := os.WriteFile(outside, []byte("not for the address"), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(outside, filepath.Join(data, "designs", "outside.txt")); err != nil {
		t.Fatal(err)
	}

	w := serve(l, http.MethodGet, "/apps/designs/designs/a.png", nil)
	h := w.Header()
	if w.Code != http.StatusOK || w.Body.String() != "png-bytes" || h.Get("Content-Type") != "image/png" || h.Get("X-Content-Type-Options") != "nosniff" ||
		h.Get("Cache-Control") != "no-cache" || !strings.HasPrefix(h.Get("Content-Security-Policy"), pageCSPHead) {
		t.Fatalf("a file of a served folder: %d %q %v", w.Code, w.Body.String(), h)
	}
	if w = serve(l, http.MethodGet, "/apps/designs/designs/sub/b.txt", nil); w.Code != http.StatusOK || w.Body.String() != "nested" {
		t.Errorf("a file in a sub-folder: %d %q", w.Code, w.Body.String())
	}
	// A STEP model carries its type from the extension: a sniff would read it as text.
	if w = serve(l, http.MethodGet, "/apps/designs/designs/t-v1.step", nil); w.Code != http.StatusOK || w.Header().Get("Content-Type") != "model/step" {
		t.Errorf("a STEP file: %d %q", w.Code, w.Header().Get("Content-Type"))
	}
	w = serve(l, http.MethodGet, "/apps/designs/designs/a.png", http.Header{"Range": {"bytes=0-2"}})
	if w.Code != http.StatusPartialContent || w.Body.String() != "png" {
		t.Errorf("a range: %d %q", w.Code, w.Body.String())
	}
	for _, path := range []string{
		"/apps/designs/app.db",
		"/apps/designs/designs/app.db",
		"/apps/designs/designs/",            // a folder
		"/apps/designs/designs/sub",         // a folder
		"/apps/designs/designs/.secret",     // a dot file
		"/apps/designs/designs/outside.txt", // a link that leaves the data folder
		"/apps/designs/designs/nope.png",
	} {
		if w := serve(l, http.MethodGet, path, nil); w.Code != http.StatusNotFound {
			t.Errorf("GET %s: %d %q, want 404", path, w.Code, w.Body.String())
		}
	}
	if w := serve(l, http.MethodPost, "/apps/designs/designs/a.png", nil); w.Code != http.StatusMethodNotAllowed {
		t.Errorf("POST: %d, want 405", w.Code)
	}
}

func TestListenerProxyPathAndHeaders(t *testing.T) {
	l, _, _ := newListener(t, ListenerOptions{})
	backend := newFakeBackend(t, http.StatusTeapot)
	f := &fakeBackends{addr: backend.Listener.Addr().String()}
	l.SetBackends(f)
	front := httptest.NewServer(l)
	t.Cleanup(front.Close)
	l.addr = front.Listener.Addr().String() // a request of the test carries the address of the front as its host

	req, err := http.NewRequest(http.MethodPost, front.URL+"/apps/designs/api/x?q=1", strings.NewReader("payload"))
	if err != nil {
		t.Fatal(err)
	}
	for k, v := range map[string]string{
		"Tailscale-User-Login": "alice@example.com", "Tailscale-User-Name": "Alice", "Tailscale-User-Profile-Pic": "https://pic.example/a",
		"X-Trebi-Run-Token": "rt_secret", "X-Forwarded-Prefix": "/forged",
	} {
		req.Header.Set(k, v)
	}
	res, err := front.Client().Do(req)
	if err != nil {
		t.Fatal(err)
	}
	body, _ := io.ReadAll(res.Body)
	res.Body.Close()
	if res.StatusCode != http.StatusTeapot || string(body) != "from the service" || res.Header.Get("X-Service") != "designs" {
		t.Fatalf("the answer of the service: %d %q %v", res.StatusCode, body, res.Header)
	}
	seen := backend.requests()
	if len(seen) != 1 {
		t.Fatalf("the service got %d requests", len(seen))
	}
	got := seen[0]
	if got.Method != http.MethodPost || got.Path != "/apps/designs/api/x" || got.Query != "q=1" || got.Body != "payload" {
		t.Errorf("the request that the service got: %+v", got)
	}
	if got.Host != backend.Listener.Addr().String() {
		t.Errorf("Host = %q", got.Host)
	}
	if got.Header.Get("X-Forwarded-Prefix") != "/apps/designs" || got.Header.Get("X-Forwarded-Host") != front.Listener.Addr().String() ||
		got.Header.Get("X-Forwarded-Proto") != "http" || got.Header.Get("X-Forwarded-For") == "" {
		t.Errorf("the forwarding headers: %v", got.Header)
	}
	for _, h := range []string{"Tailscale-User-Login", "Tailscale-User-Name", "Tailscale-User-Profile-Pic", "X-Trebi-Run-Token"} {
		if got.Header.Get(h) != "" {
			t.Errorf("the service got %s = %q", h, got.Header.Get(h))
		}
	}
	if acquired, released := f.counts(); acquired != 1 || released != 1 {
		t.Errorf("acquired %d, released %d", acquired, released)
	}
}

// TestProxyTrace proves the trace of a request to a service, and that the X-Trebi- headers come from Trebi only.
func TestProxyTrace(t *testing.T) {
	l, s, a := newListener(t, ListenerOptions{})
	backend := newFakeBackend(t, http.StatusOK)
	l.SetBackends(&fakeBackends{addr: backend.Listener.Addr().String()})
	outside := http.Header{"X-Trebi-Trace": {"tr_outside"}, "X-Trebi-Detail": {"1"}, "X-Trebi-Actor": {"forged"}, "X-Trebi-Caller": {"person"}, "X-Trebi-Viewer": {"tailnet:forged"}}
	for i, detail := range []string{"", "1"} {
		if detail != "" {
			if _, err := s.apps.AppLog().Detail(context.Background(), a.ArtifactID, time.Minute); err != nil {
				t.Fatal(err)
			}
		}
		w := serve(l, http.MethodGet, "/apps/designs/api/x", outside)
		got := backend.requests()[i].Header
		trace := got.Get("X-Trebi-Trace")
		if len(trace) != len("tr_")+16 || !strings.HasPrefix(trace, "tr_") || w.Header().Get("X-Trebi-Trace") != trace {
			t.Fatalf("the trace of the service %q and of the answer %q", trace, w.Header().Get("X-Trebi-Trace"))
		}
		if got.Get("X-Trebi-Detail") != detail || got.Get("X-Trebi-Actor") != "" || got.Get("X-Trebi-Caller") != "" || got.Get("X-Trebi-Viewer") != "owner" {
			t.Errorf("detail %q: the service got %v", detail, got)
		}
	}
}

func TestListenerProxyErrors(t *testing.T) {
	l, _, _ := newListener(t, ListenerOptions{StartWait: waittest.D(200 * time.Millisecond)})
	for _, c := range []struct {
		name   string
		back   *fakeBackends
		status int
		code   string
	}{
		{name: "no service", back: &fakeBackends{err: ErrNoService}, status: http.StatusNotFound, code: "not_found"},
		{name: "stopped", back: &fakeBackends{err: ErrAppStopped}, status: http.StatusServiceUnavailable, code: "app_stopped"},
		{name: "stopped, wrapped", back: &fakeBackends{err: fmt.Errorf("start: %w", ErrAppStopped)}, status: http.StatusServiceUnavailable, code: "app_stopped"},
		{name: "needs approval", back: &fakeBackends{err: ErrNeedsApproval}, status: http.StatusForbidden, code: "needs_approval"},
		{name: "crashed", back: &fakeBackends{err: ErrAppCrashed}, status: http.StatusBadGateway, code: "app_failed"},
		{name: "another error", back: &fakeBackends{err: errors.New("boom")}, status: http.StatusBadGateway, code: "app_failed"},
		{name: "too slow", back: &fakeBackends{wait: true}, status: http.StatusGatewayTimeout, code: "app_slow"},
	} {
		l.SetBackends(c.back)
		w := serve(l, http.MethodGet, "/apps/designs/api/x", nil)
		if w.Code != c.status || errorCode(w) != c.code {
			t.Errorf("%s: %d %q, want %d %s", c.name, w.Code, w.Body.String(), c.status, c.code)
		}
	}
	dead := newFakeBackend(t, http.StatusOK)
	dead.Close()
	l.SetBackends(&fakeBackends{addr: dead.Listener.Addr().String()})
	if w := serve(l, http.MethodGet, "/apps/designs/api/x", nil); w.Code != http.StatusBadGateway || errorCode(w) != "app_failed" {
		t.Errorf("a service that does not answer: %d %q", w.Code, w.Body.String())
	}
	l.SetBackends(nil)
	if w := serve(l, http.MethodGet, "/apps/designs/api/x", nil); w.Code != http.StatusServiceUnavailable || errorCode(w) != "app_not_running" {
		t.Errorf("no backends: %d %q", w.Code, w.Body.String())
	}
}

func TestListenerReleaseOnce(t *testing.T) {
	l, _, _ := newListener(t, ListenerOptions{})
	front := httptest.NewServer(l)
	t.Cleanup(front.Close)
	l.addr = front.Listener.Addr().String() // a request of the test carries the address of the front as its host

	// A normal answer.
	backend := newFakeBackend(t, http.StatusOK)
	f := &fakeBackends{addr: backend.Listener.Addr().String()}
	l.SetBackends(f)
	if status, _ := get(t, front.URL+"/apps/designs/api/x"); status != http.StatusOK {
		t.Fatalf("the normal answer: %d", status)
	}
	if acquired, released := f.counts(); acquired != 1 || released != 1 {
		t.Fatalf("after a normal answer: acquired %d released %d", acquired, released)
	}

	// A client that goes away while the service holds the answer.
	started := make(chan struct{}, 1)
	slow := httptest.NewServer(http.HandlerFunc(func(_ http.ResponseWriter, r *http.Request) {
		select {
		case started <- struct{}{}:
		default:
		}
		<-r.Context().Done() // the proxy ends the request when the client goes away
	}))
	t.Cleanup(slow.Close)
	f = &fakeBackends{addr: slow.Listener.Addr().String()}
	l.SetBackends(f)
	ctx, cancel := context.WithCancel(context.Background())
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, front.URL+"/apps/designs/api/x", nil)
	if err != nil {
		t.Fatal(err)
	}
	done := make(chan error, 1)
	go func() { // ends when the request fails
		res, err := front.Client().Do(req)
		if res != nil {
			res.Body.Close()
		}
		done <- err
	}()
	select {
	case <-started:
	case <-time.After(waittest.D(waittest.Default)):
		t.Fatal("the service got no request")
	}
	cancel()
	select {
	case err := <-done:
		if err == nil {
			t.Fatal("the request of the client that went away did not fail")
		}
	case <-time.After(waittest.D(waittest.Default)):
		t.Fatal("the request did not end")
	}
	waittest.Until(t, "release after a client that went away", func() bool {
		_, released := f.counts()
		return released == 1
	})

	// A service that does not answer.
	dead := newFakeBackend(t, http.StatusOK)
	dead.Close()
	f = &fakeBackends{addr: dead.Listener.Addr().String()}
	l.SetBackends(f)
	if status, _ := get(t, front.URL+"/apps/designs/api/x"); status != http.StatusBadGateway {
		t.Fatalf("a service that does not answer: %d", status)
	}
	if acquired, released := f.counts(); acquired != 1 || released != 1 {
		t.Fatalf("after a proxy error: acquired %d released %d", acquired, released)
	}
}

func TestListenerWebSocket(t *testing.T) {
	l, _, _ := newListener(t, ListenerOptions{})
	seen := make(chan http.Header, 1)
	upgrader := websocket.Upgrader{}
	backend := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		select {
		case seen <- r.Header.Clone():
		default:
		}
		c, err := upgrader.Upgrade(w, r, nil)
		if err != nil {
			return
		}
		defer c.Close()
		for {
			kind, msg, err := c.ReadMessage()
			if err != nil {
				return
			}
			if err := c.WriteMessage(kind, msg); err != nil {
				return
			}
		}
	}))
	t.Cleanup(backend.Close)
	f := &fakeBackends{addr: backend.Listener.Addr().String()}
	l.SetBackends(f)
	front := httptest.NewServer(l)
	t.Cleanup(front.Close)
	l.addr = front.Listener.Addr().String() // a request of the test carries the address of the front as its host

	dialer := websocket.Dialer{HandshakeTimeout: waittest.D(waittest.Default)}
	target := "ws://" + front.Listener.Addr().String() + "/apps/designs/api/ws"
	c, res, err := dialer.Dial(target, http.Header{"Tailscale-User-Login": {"alice@example.com"}, "X-Trebi-Run-Token": {"rt_secret"}})
	if err != nil {
		if res != nil {
			res.Body.Close()
		}
		t.Fatalf("the upgrade: %v", err)
	}
	defer c.Close()
	select {
	case h := <-seen:
		if h.Get("Upgrade") != "websocket" || h.Get("Tailscale-User-Login") != "" || h.Get("X-Trebi-Run-Token") != "" {
			t.Errorf("the headers that the service got: %v", h)
		}
	case <-time.After(waittest.D(waittest.Default)):
		t.Fatal("the service got no upgrade")
	}
	if err := c.SetReadDeadline(time.Now().Add(waittest.D(waittest.Default))); err != nil {
		t.Fatal(err)
	}
	if err := c.WriteMessage(websocket.TextMessage, []byte("ping")); err != nil {
		t.Fatal(err)
	}
	if _, msg, err := c.ReadMessage(); err != nil || string(msg) != "ping" {
		t.Fatalf("the answer of the service: %q %v", msg, err)
	}
	if acquired, released := f.counts(); acquired != 1 || released != 0 {
		t.Fatalf("while the connection is open: acquired %d released %d", acquired, released)
	}
	if err := c.Close(); err != nil {
		t.Fatal(err)
	}
	waittest.Until(t, "release after the connection closes", func() bool {
		_, released := f.counts()
		return released == 1
	})
}

// TestListenerWebSocketOrigin proves that a live connection must come from a page of this address: an upgrade with another origin fails with 403 and reaches no service. An upgrade with the origin of this address opens, and one with no origin opens too, as a program on this machine sends it. The service of the test accepts each origin: the refusal is the work of the listener alone.
func TestListenerWebSocketOrigin(t *testing.T) {
	l, _, _ := newListener(t, ListenerOptions{})
	upgrader := websocket.Upgrader{CheckOrigin: func(*http.Request) bool { return true }}
	seen := make(chan struct{}, 4)
	backend := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		select {
		case seen <- struct{}{}:
		default:
		}
		c, err := upgrader.Upgrade(w, r, nil)
		if err != nil {
			return
		}
		defer c.Close()
		for {
			kind, msg, err := c.ReadMessage()
			if err != nil {
				return
			}
			if err := c.WriteMessage(kind, msg); err != nil {
				return
			}
		}
	}))
	t.Cleanup(backend.Close)
	f := &fakeBackends{addr: backend.Listener.Addr().String()}
	l.SetBackends(f)
	front := httptest.NewServer(l)
	t.Cleanup(front.Close)
	l.addr = front.Listener.Addr().String() // a request of the test carries the address of the front as its host
	target := "ws://" + l.addr + "/apps/designs/api/ws"
	// dial opens a live connection with the origin, or with none, as a program on this machine sends it.
	dialer := websocket.Dialer{HandshakeTimeout: waittest.D(waittest.Default)}
	dial := func(origin string) (*websocket.Conn, *http.Response, error) {
		header := http.Header{}
		if origin != "" {
			header.Set("Origin", origin)
		}
		return dialer.Dial(target, header)
	}

	// Another origin: the handshake fails, and the service gets no request.
	conn, res, err := dial("http://evil.example")
	if err == nil {
		conn.Close()
		t.Fatal("an upgrade from another origin opened")
	}
	if res == nil {
		t.Fatalf("the handshake gave no answer: %v", err)
	}
	res.Body.Close()
	if acquired, _ := f.counts(); res.StatusCode != http.StatusForbidden || acquired != 0 {
		t.Errorf("an upgrade from another origin: %d, acquired %d, want 403 and 0", res.StatusCode, acquired)
	}
	select {
	case <-seen:
		t.Error("the service got the upgrade from another origin")
	default:
	}

	// The origin of this address, and no origin (a program on this machine), open and echo.
	for _, c := range []struct {
		name, origin string
	}{
		{"the origin of this address", "http://" + l.addr},
		{"no origin", ""},
	} {
		conn, res, err := dial(c.origin)
		if err != nil {
			if res != nil {
				res.Body.Close()
			}
			t.Fatalf("%s: the upgrade: %v", c.name, err)
		}
		if err := conn.SetReadDeadline(time.Now().Add(waittest.D(waittest.Default))); err != nil {
			t.Fatal(err)
		}
		if err := conn.WriteMessage(websocket.TextMessage, []byte("ping")); err != nil {
			t.Fatal(err)
		}
		if _, msg, err := conn.ReadMessage(); err != nil || string(msg) != "ping" {
			t.Errorf("%s: the answer of the service: %q %v", c.name, msg, err)
		}
		if err := conn.Close(); err != nil {
			t.Fatal(err)
		}
	}
	if acquired, _ := f.counts(); acquired != 2 {
		t.Errorf("acquired %d times, want 2", acquired)
	}
}

func TestUIOrigins(t *testing.T) {
	t.Parallel()
	for addr, want := range map[string][]string{
		"127.0.0.1:7433":         {"http://127.0.0.1:7433", "http://localhost:7433"},
		"[::1]:7433":             {"http://[::1]:7433", "http://localhost:7433"},
		"localhost:7433":         {"http://localhost:7433"},
		"mini.tail1234.ts.net:0": {"http://mini.tail1234.ts.net:0"},
		// An API that binds each interface: the UI comes from a loopback address of the machine.
		// A content security policy accepts no address in brackets, so [::1] stays out.
		"[::]:7433":    {"http://127.0.0.1:7433", "http://localhost:7433"},
		"0.0.0.0:7433": {"http://127.0.0.1:7433", "http://localhost:7433"},
		":7433":        {"http://127.0.0.1:7433", "http://localhost:7433"},
	} {
		if got := UIOrigins("http", addr, ""); !slices.Equal(got, append(slices.Clone(want), ShellOrigin)) {
			t.Errorf("UIOrigins(%q) = %v, want %v", addr, got, want)
		}
		// Only an API that binds each interface answers on the name of the node.
		if addr == "[::]:7433" || addr == "0.0.0.0:7433" || addr == ":7433" {
			want = append(want, "http://"+nodeName+":7433")
		}
		if got := UIOrigins("http", addr, nodeName); !slices.Equal(got, append(want, ShellOrigin)) {
			t.Errorf("UIOrigins(%q) with a node = %v, want %v", addr, got, want)
		}
	}
}

func TestListenerNetworkMark(t *testing.T) {
	l, s, _ := newListener(t, ListenerOptions{})
	saveNetworkApp(t, s)
	backend := newFakeBackend(t, http.StatusTeapot)
	l.SetBackends(&fakeBackends{addr: backend.Listener.Addr().String()})
	identity := withSignIn(t, l, viewerPeople).person("Emma")
	identity.Set("Tailscale-User-Login", "alice@example.com")
	identity.Set("Tailscale-User-Name", "Alice")

	// The marked path serves the app that opens on the network.
	if w := serve(l, http.MethodGet, "/_tailnet/apps/gallery/", identity); w.Code != http.StatusOK || !strings.Contains(w.Body.String(), "<h1>") {
		t.Errorf("the page from the network: %d %q", w.Code, w.Body.String())
	}
	if w := serve(l, http.MethodGet, "/_tailnet/apps/gallery", nil); w.Code != http.StatusPermanentRedirect || w.Header().Get("Location") != "/apps/gallery/" {
		t.Errorf("the path with no slash from the network: %d %q", w.Code, w.Header().Get("Location"))
	}

	// No service gets the login of the private network.
	if w := serve(l, http.MethodGet, "/_tailnet/apps/gallery/api/who", identity); w.Code != http.StatusTeapot {
		t.Fatalf("the service route from the network: %d %q", w.Code, w.Body.String())
	}
	if w := serve(l, http.MethodGet, "/apps/gallery/api/who", identity); w.Code != http.StatusTeapot {
		t.Fatalf("the service route from this machine: %d %q", w.Code, w.Body.String())
	}
	seen := backend.requests()
	if len(seen) != 2 || seen[0].Path != "/apps/gallery/api/who" || seen[1].Path != "/apps/gallery/api/who" {
		t.Fatalf("the requests that the service got: %+v", seen)
	}
	for _, got := range seen {
		if got.Header.Get("Tailscale-User-Login") != "" || got.Header.Get("Tailscale-User-Name") != "" || got.Header.Get("Cookie") != "" {
			t.Errorf("the service got %v", got.Header)
		}
	}

	// An app for this machine only does not exist on the network.
	for _, p := range []string{"/_tailnet/apps/designs/", "/_tailnet/apps/designs", "/_tailnet/apps/designs/api/x", "/_tailnet/apps/none/"} {
		if w := serve(l, http.MethodGet, p, identity); w.Code != http.StatusNotFound {
			t.Errorf("GET %s: %d %q, want 404", p, w.Code, w.Body.String())
		}
	}
	// The mark alone names no app, and no other path has the mark.
	for _, p := range []string{"/_tailnet/apps/", "/_tailnet/apps", "/_tailnet/_t/react@1/boot.js", "/_tailnet"} {
		if w := serve(l, http.MethodGet, p, nil); w.Code != http.StatusNotFound {
			t.Errorf("GET %s: %d, want 404", p, w.Code)
		}
	}
	if seen := backend.requests(); len(seen) != 2 {
		t.Errorf("the service got %d requests, want 2", len(seen))
	}
}

func TestProxySetsPersonHeaders(t *testing.T) {
	l, _, gallery, in := signInRig(t)
	backend := newFakeBackend(t, http.StatusTeapot)
	l.SetBackends(&fakeBackends{addr: backend.Listener.Addr().String()})
	guest, guestID := in.guest(gallery.ArtifactID, in.appPassword(gallery.ArtifactID))
	emma := in.person("Emma")
	for _, c := range []struct {
		target                    string
		browser                   http.Header
		person, role, viewer, via string
	}{
		{"/_tailnet/apps/gallery/api/who", emma, "Emma", "member", "person:Emma", "network"},
		{"/_tailnet/apps/gallery/api/who", guest, "", "guest", guestID, "network"},
		{"/apps/gallery/api/who", emma, "Ana", "admin", "person:Ana", "local"},
	} {
		h := c.browser.Clone()
		h.Set("X-Trebi-Person", "Ana")
		h.Set("X-Trebi-Role", "admin")
		h.Set("X-Trebi-Via", "local")
		h.Set("Tailscale-User-Login", "ana@example.com")
		if w := serve(l, http.MethodGet, c.target, h); w.Code != http.StatusTeapot {
			t.Fatalf("%s: %d %q", c.target, w.Code, w.Body.String())
		}
		seen := backend.requests()
		out := seen[len(seen)-1].Header
		got := []string{out.Get("X-Trebi-Person"), out.Get("X-Trebi-Role"), out.Get("X-Trebi-Viewer"), out.Get("X-Trebi-Via")}
		if want := []string{c.person, c.role, c.viewer, c.via}; !slices.Equal(got, want) {
			t.Errorf("%s as %q: %q, want %q", c.target, c.viewer, got, want)
		}
	}
}

// TestListenerHostCheck proves the rule of the host: each path of the address answers its own host names only, with no case. The loopback names answer a request from this machine, the name of the node answers a marked request, and the library answers both. A refused request reaches no service and wakes none.
func TestListenerHostCheck(t *testing.T) {
	lib, err := elements.New(elements.FS())
	if err != nil {
		t.Fatal(err)
	}
	l, s, designs := newListener(t, ListenerOptions{Elements: lib})
	gallery := saveNetworkApp(t, s)
	backend := newFakeBackend(t, http.StatusTeapot)
	f := &fakeBackends{addr: backend.Listener.Addr().String()}
	l.SetBackends(f)
	l.SetBridge(&fakeBridge{status: http.StatusTeapot})
	for _, a := range []App{designs, gallery} {
		dir := filepath.Join(home.AppDataDir(a.ArtifactID), a.Name) // the served data folder has the name of the app
		if err := os.MkdirAll(dir, 0o700); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(filepath.Join(dir, "a.png"), []byte("png-bytes"), 0o600); err != nil {
			t.Fatal(err)
		}
	}

	// Each path of the address, with the status that it answers when the host is one of its names. side says whose names they are: machine is a request from this machine, network is a marked request, and both is the library, which has no mark.
	paths := []struct {
		kind, side, method, path string
		pass                     int
	}{
		{"page", "machine", http.MethodGet, "/apps/designs/", http.StatusOK},
		{"page", "network", http.MethodGet, "/_tailnet/apps/gallery/", http.StatusOK},
		{"data file", "machine", http.MethodGet, "/apps/designs/designs/a.png", http.StatusOK},
		{"data file", "network", http.MethodGet, "/_tailnet/apps/gallery/gallery/a.png", http.StatusOK},
		{"service route", "machine", http.MethodGet, "/apps/designs/api/x", http.StatusTeapot},
		{"service route", "network", http.MethodGet, "/_tailnet/apps/gallery/api/x", http.StatusTeapot},
		{"bridge", "machine", http.MethodPost, "/apps/designs/" + bridgePath, http.StatusTeapot},
		{"bridge", "network", http.MethodPost, "/_tailnet/apps/gallery/" + bridgePath, http.StatusTeapot},
		{"library", "both", http.MethodGet, "/_t/react@1/boot.js", http.StatusOK},
	}
	// call sends one request with the host host. The browser is signed in, so that a request from the network reaches its target too.
	in := withSignIn(t, l, viewerPeople)
	call := func(method, target, host string) *httptest.ResponseRecorder {
		header := in.person("Emma")
		header["Host"] = []string{host}
		if strings.HasSuffix(target, bridgePath) {
			return bridgeCall(l, method, target, "application/json", header)
		}
		return serve(l, method, target, header)
	}
	refused := func(w *httptest.ResponseRecorder) bool {
		return w.Code == http.StatusForbidden && errorCode(w) == "forbidden"
	}

	routed := 0 // the requests that reached the service
	for _, h := range []struct {
		name, host string
		machine    bool // a name of the address on this machine
		network    bool // the name of the node
	}{
		{"the address", config.DefaultAppsListen, true, false},
		{"localhost", "localhost:7435", true, false},
		{"a name in capitals", "LOCALHOST:7435", true, false},
		{"the node", nodeName, false, true},
		{"the node with its port", nodeName + ":443", false, true},
		{"another name", "attacker.example:7435", false, false},
		{"another port", "127.0.0.1:9999", false, false},
		{"no host", "", false, false},
	} {
		for _, p := range paths {
			allowed := h.machine && p.side != "network" || h.network && p.side != "machine"
			w := call(p.method, p.path, h.host)
			switch {
			case allowed && w.Code != p.pass:
				t.Errorf("%s with the host of %s (%s): %d %q, want %d", p.kind, h.name, h.host, w.Code, w.Body.String(), p.pass)
			case !allowed && !refused(w):
				t.Errorf("%s with the host of %s (%q): %d %q, want 403 forbidden", p.kind, h.name, h.host, w.Code, w.Body.String())
			}
			if allowed && p.kind == "service route" {
				routed++
			}
		}
	}

	// A listener that did not bind answers nothing, also not a request with a name of the address.
	l.addr = ""
	for _, p := range paths {
		for _, host := range []string{config.DefaultAppsListen, nodeName} {
			if w := call(p.method, p.path, host); !refused(w) {
				t.Errorf("%s with no bound address and the host %q: %d %q, want 403 forbidden", p.kind, host, w.Code, w.Body.String())
			}
		}
	}
	// Each refused request reached no service and woke none.
	if seen := backend.requests(); len(seen) != routed {
		t.Errorf("the service got %d requests, want %d", len(seen), routed)
	}
	if acquired, released := f.counts(); acquired != routed || released != routed {
		t.Errorf("Acquire ran %d times and release %d times, want %d", acquired, released, routed)
	}

	// A node that does not say its name makes a marked request fail. A request from this machine needs no node.
	nameless := newFakeTailscale(t)
	nameless.answer(t, "node.json", `{"BackendState":"Stopped"}`)
	mute, _, _ := newListener(t, ListenerOptions{Tailnet: NewTailnet(nameless.dir)})
	for _, p := range []string{"/_tailnet/apps/gallery/", "/_t/react@1/boot.js"} {
		if w := serve(mute, http.MethodGet, p, http.Header{"Host": {nodeName}}); !refused(w) {
			t.Errorf("a node with no name: GET %s: %d %q, want 403 forbidden", p, w.Code, w.Body.String())
		}
	}
	if w := serve(mute, http.MethodGet, "/apps/designs/", nil); w.Code != http.StatusOK {
		t.Errorf("a node with no name, a request from this machine: %d %q", w.Code, w.Body.String())
	}
}

// TestListenerServiceOrigin proves the rule of the origin on a service route: a change must come from a page of this address or from a program that sends no origin. A plain GET needs no origin. A refused request wakes no service.
func TestListenerServiceOrigin(t *testing.T) {
	l, s, _ := newListener(t, ListenerOptions{})
	saveNetworkApp(t, s)
	backend := newFakeBackend(t, http.StatusCreated)
	f := &fakeBackends{addr: backend.Listener.Addr().String()}
	l.SetBackends(f)
	const (
		local  = "/apps/designs/api/items"
		marked = "/_tailnet/apps/gallery/api/items"
	)
	in := withSignIn(t, l, viewerPeople)
	for _, c := range []struct {
		name, method, target string
		header               http.Header
		refused              bool
	}{
		{"a program with no headers", http.MethodPost, local, nil, false},
		{"the same origin", http.MethodPost, local, http.Header{"Sec-Fetch-Site": {"same-origin"}}, false},
		{"a page that a person opened", http.MethodPost, local, http.Header{"Sec-Fetch-Site": {"none"}}, false},
		{"the origin of the address", http.MethodPost, local, http.Header{"Origin": {"http://" + config.DefaultAppsListen}}, false},
		{"the origin of localhost", http.MethodPost, local, http.Header{"Origin": {"http://localhost:7435"}}, false},
		{"the origin of the node, from the network", http.MethodPost, marked, http.Header{"Origin": {"https://" + nodeName}}, false},
		{"a GET from another origin", http.MethodGet, local, http.Header{"Origin": {"http://evil.example"}}, false},
		{"another site", http.MethodPost, local, http.Header{"Sec-Fetch-Site": {"cross-site"}}, true},
		{"the same site, another port", http.MethodPost, local, http.Header{"Sec-Fetch-Site": {"same-site"}}, true},
		{"another origin with no site", http.MethodPost, local, http.Header{"Origin": {"http://evil.example"}}, true},
		{"an opaque origin", http.MethodPost, local, http.Header{"Origin": {"null"}}, true},
		{"the origin of the Trebi UI", http.MethodPost, local, http.Header{"Origin": {"http://127.0.0.1:7433"}}, true},
		{"the origin of this machine, from the network", http.MethodPost, marked, http.Header{"Origin": {"http://" + config.DefaultAppsListen}}, true},
	} {
		before, _ := f.counts()
		header := in.person("Emma")
		maps.Copy(header, c.header)
		w := serve(l, c.method, c.target, header)
		want, wantCalls := http.StatusCreated, 1
		if c.refused {
			want, wantCalls = http.StatusForbidden, 0 // a refused request wakes no service
		}
		acquired, released := f.counts()
		if w.Code != want || (c.refused && errorCode(w) != "forbidden") || acquired-before != wantCalls || released-before != wantCalls {
			t.Errorf("%s: %d %q, acquired %d and released %d, want %d and %d", c.name, w.Code, w.Body.String(), acquired-before, released-before, want, wantCalls)
		}
	}
}

// TestListenerBridgeRoute proves the route of the page bridge, /apps/<name>/_trebi/bridge: its rules, the viewer that it gives the bridge, and the paths around it.
func TestListenerBridgeRoute(t *testing.T) {
	l, s, designs := newListener(t, ListenerOptions{})
	gallery := saveNetworkApp(t, s)
	const (
		local  = "/apps/designs/_trebi/bridge"
		marked = "/_tailnet/apps/gallery/_trebi/bridge"
		json   = "application/json"
	)
	in := withSignIn(t, l, viewerPeople)
	guest, guestID := in.guest(gallery.ArtifactID, in.appPassword(gallery.ArtifactID))
	identity := in.person("Emma")
	identity.Set("Tailscale-User-Login", "sam@example.com")

	// With no bridge, the route answers 503.
	if w := bridgeCall(l, http.MethodPost, local, json, nil); w.Code != http.StatusServiceUnavailable || errorCode(w) != "unavailable" {
		t.Fatalf("no bridge: %d %q, want 503 unavailable", w.Code, w.Body.String())
	}
	bridge := &fakeBridge{status: http.StatusTeapot}
	l.SetBridge(bridge)

	// The rules of the route. Each refused request reaches no bridge.
	for _, c := range []struct {
		name        string
		method      string
		target      string
		contentType string
		header      http.Header
		status      int
		code        string
	}{
		{"GET", http.MethodGet, local, json, nil, http.StatusMethodNotAllowed, "method_not_allowed"},
		{"PUT", http.MethodPut, local, json, nil, http.StatusMethodNotAllowed, "method_not_allowed"},
		{"a text body", http.MethodPost, local, "text/plain", nil, http.StatusUnsupportedMediaType, "unsupported_media_type"},
		{"no content type", http.MethodPost, local, "", nil, http.StatusUnsupportedMediaType, "unsupported_media_type"},
		{"another site", http.MethodPost, local, json, http.Header{"Sec-Fetch-Site": {"cross-site"}}, http.StatusForbidden, "forbidden"},
		{"the same site, another origin", http.MethodPost, local, json, http.Header{"Sec-Fetch-Site": {"same-site"}}, http.StatusForbidden, "forbidden"},
		{"another origin, no site", http.MethodPost, local, json, http.Header{"Origin": {"http://evil.example"}}, http.StatusForbidden, "forbidden"},
		{"another host name", http.MethodPost, local, json, http.Header{"Host": {"attacker.example:7435"}}, http.StatusForbidden, "forbidden"},
		{"no session from the network", http.MethodPost, marked, json, http.Header{"Tailscale-User-Login": {"emma@example.com"}}, http.StatusUnauthorized, "unauthorized"},
	} {
		if w := bridgeCall(l, c.method, c.target, c.contentType, c.header); w.Code != c.status || errorCode(w) != c.code {
			t.Errorf("%s: %d %q, want %d %s", c.name, w.Code, w.Body.String(), c.status, c.code)
		}
	}
	if pages := bridge.pages(); len(pages) != 0 {
		t.Fatalf("a refused request reached the bridge: %+v", pages)
	}

	// A request from this machine is the owner, also when it carries the cookie of a person.
	for _, c := range []struct {
		name, contentType string
		header            http.Header
	}{
		{"from this machine", json, nil},
		{"with the cookie of a person", json, identity},
		{"with a charset", json + "; charset=utf-8", nil},
	} {
		if w := bridgeCall(l, http.MethodPost, local, c.contentType, c.header); w.Code != http.StatusTeapot || w.Body.String() != "from the bridge" {
			t.Errorf("%s: %d %q", c.name, w.Code, w.Body.String())
		}
	}
	// A marked request gives the bridge the viewer of the sign-in.
	sameOrigin := identity.Clone()
	sameOrigin.Set("Sec-Fetch-Site", "same-origin")
	for _, header := range []http.Header{identity, sameOrigin, guest} {
		if w := bridgeCall(l, http.MethodPost, marked, json, header); w.Code != http.StatusTeapot {
			t.Errorf("%v: %d %q", header, w.Code, w.Body.String())
		}
	}
	owner := artifacts.AppViewer{Person: "Ana", Role: "admin"} // the admin of the workspace
	emma := artifacts.AppViewer{ID: "person:Emma", Person: "Emma", Role: "member", Remote: true}
	want := []artifacts.AppPage{
		{ArtifactID: designs.ArtifactID, N: designs.Version, Viewer: owner},
		{ArtifactID: designs.ArtifactID, N: designs.Version, Viewer: owner},
		{ArtifactID: designs.ArtifactID, N: designs.Version, Viewer: owner},
		{ArtifactID: gallery.ArtifactID, N: gallery.Version, Viewer: emma},
		{ArtifactID: gallery.ArtifactID, N: gallery.Version, Viewer: emma},
		{ArtifactID: gallery.ArtifactID, N: gallery.Version, Viewer: artifacts.AppViewer{ID: guestID, Role: "guest", Guest: true, ReadOnly: true, Remote: true}},
	}
	if pages := bridge.pages(); !slices.Equal(pages, want) {
		t.Fatalf("the pages that the bridge got: %+v, want %+v", pages, want)
	}

	// Each other path under _trebi/ is 404, from this machine and from the network. So is the bridge of an app that does not open on the network.
	for _, p := range []string{"/apps/designs/_trebi/x", "/apps/designs/_trebi/", "/apps/designs/_trebi/bridge/x", marked + "/x", "/_tailnet/apps/designs/_trebi/bridge"} {
		if w := bridgeCall(l, http.MethodPost, p, json, identity); w.Code != http.StatusNotFound || errorCode(w) != "not_found" {
			t.Errorf("POST %s: %d %q, want 404 not_found", p, w.Code, w.Body.String())
		}
	}
	if pages := bridge.pages(); !slices.Equal(pages, want) {
		t.Fatalf("a path under _trebi/ that is not the bridge reached the bridge: %+v", pages)
	}
	l.SetBridge(nil)
	if w := bridgeCall(l, http.MethodPost, local, json, nil); w.Code != http.StatusServiceUnavailable || errorCode(w) != "unavailable" {
		t.Errorf("no bridge again: %d %q, want 503 unavailable", w.Code, w.Body.String())
	}
}

// TestListenerInjectsCapture proves that each page of an app gets the recorder one time, with no save after the update of Trebi: a page with no page library gets the short script before each other script, and a page with the library or a preview gets none. The address serves the module that the script loads, also for a phone.
func TestListenerInjectsCapture(t *testing.T) {
	lib, err := elements.New(elements.FS())
	if err != nil {
		t.Fatal(err)
	}
	l, s, _ := newListener(t, ListenerOptions{Elements: lib})
	files := networkFilesOf("gallery")
	files["web/index.html"] = `<!doctype html><html><head><title>Gallery</title><script src="app.js"></script></head><body></body></html>`
	files["web/kit.html"] = `<!doctype html><html><head><script type="module" src="/_t/elements@1/trebi.js"></script></head></html>`
	files["web/app.html"] = `<!doctype html><html><head><script type="module" src="/_t/app@1/index.js"></script></head></html>`
	if _, err := saveApp(s, "ws1", "run-1", "gallery", files); err != nil {
		t.Fatal(err)
	}

	emma := withSignIn(t, l, viewerPeople).person("Emma")
	tag := "<script>" + elements.CaptureInline + "</script>"
	plain := serve(l, http.MethodGet, "/_tailnet/apps/gallery/", emma)
	phone := relayRequest(l, http.MethodGet, "/_relay/apps/gallery/", "Emma", mobile.ScopeFull, nil)
	for name, w := range map[string]*httptest.ResponseRecorder{"network": plain, "phone": phone} {
		body := w.Body.String()
		if strings.Count(body, tag) != 1 || strings.Index(body, tag) != strings.Index(body, "<script") {
			t.Errorf("%s: the page does not have the script first and one time: %d %s", name, w.Code, body)
		}
		if csp := w.Header().Get("Content-Security-Policy"); !strings.Contains(csp, "script-src 'self' 'unsafe-inline'") {
			t.Errorf("%s: the policy stops the script: %s", name, csp)
		}
	}
	for _, page := range []string{"kit.html", "app.html"} {
		if w := serve(l, http.MethodGet, "/_tailnet/apps/gallery/"+page, emma); w.Code != http.StatusOK || strings.Contains(w.Body.String(), tag) {
			t.Errorf("%s has two recorders: %d %s", page, w.Code, w.Body)
		}
	}
	_, src, _ := strings.Cut(elements.CaptureInline, `import("`)
	src, _, _ = strings.Cut(src, `"`)
	if w := serve(l, http.MethodGet, src, nil); w.Code != http.StatusOK {
		t.Errorf("the module %q: %d", src, w.Code)
	}

	// A browser that holds the page of an older Trebi must not get a 304.
	a, err := s.apps.ByName(context.Background(), "gallery")
	if err != nil {
		t.Fatal(err)
	}
	d, _, err := s.apps.Design(context.Background(), a)
	if err != nil {
		t.Fatal(err)
	}
	sum := sha256.Sum256([]byte(files["web/index.html"]))
	old := maps.Clone(emma)
	old["If-None-Match"] = []string{designTag(designTag(hex.EncodeToString(sum[:]), d.Hash), plain.Header().Get("Content-Security-Policy"))}
	if w := serve(l, http.MethodGet, "/_tailnet/apps/gallery/", old); w.Code != http.StatusOK {
		t.Errorf("the ETag of the page did not change: %d", w.Code)
	}

	// With no page library, the address does not serve the module, so the page gets no script.
	bare := NewListener(s.apps, s.art, ListenerOptions{Approvals: openApprovals{}})
	bare.addr = config.DefaultAppsListen
	if w := serve(bare, http.MethodGet, "/apps/designs/", nil); w.Code != http.StatusOK || strings.Contains(w.Body.String(), tag) {
		t.Errorf("a page with no library: %d %s", w.Code, w.Body)
	}
}

func listenerFiles() map[string]string {
	return map[string]string{
		"trebi.json":     listenerManifest,
		"api.json":       emptyAPI,
		"web/index.html": "<!doctype html><title>Designs</title><h1>Designs</h1>",
		"web/app.js":     "console.log('designs')",
		"package.json":   "{}\n",
		"bun.lock":       `{"packages":{}}`,
		"src/server.ts":  "export {};\n",
	}
}

// newListener saves the app designs, then makes the listener on the services
// that hold it. The artifact service gets a page host. The listener takes the
// default address and does not bind: the tests of a bind set no address
// first. With no Tailnet, the fake node says its name, so a marked request
// passes the check of the host.
func newListener(t *testing.T, opts ListenerOptions) (*Listener, *appServices, App) {
	t.Helper()
	if opts.Approvals == nil {
		opts.Approvals = openApprovals{} // the tests of the address need no question; the test of the approvals sets its own
	}
	if opts.Tailnet == nil {
		f := newFakeTailscale(t)
		f.answer(t, "node.json", nodeStatus)
		opts.Tailnet = NewTailnet(f.dir)
	}
	s := newAppServices(t, true, Options{})
	if _, err := s.art.WithHost(bytes.Repeat([]byte{1}, 32)); err != nil {
		t.Fatal(err)
	}
	v, err := saveApp(s, "ws1", "run-1", "designs", listenerFiles())
	if err != nil {
		t.Fatal(err)
	}
	a, err := s.apps.Get(context.Background(), v.ArtifactID)
	if err != nil {
		t.Fatal(err)
	}
	l := NewListener(s.apps, s.art, opts)
	l.addr = config.DefaultAppsListen
	return l, s, a
}

// networkFilesOf is the bundle of an app for the private network: the app
// designs with another name and with access private_network.
func networkFilesOf(name string) map[string]string {
	out := map[string]string{}
	for p, body := range listenerFiles() {
		out[strings.ReplaceAll(p, "designs", name)] = strings.ReplaceAll(body, "designs", name)
	}
	out["trebi.json"] = strings.Replace(out["trebi.json"], `"access":"local"`, `"access":"private_network"`, 1)
	return out
}

// saveNetworkApp saves the app gallery next to the app designs.
func saveNetworkApp(t *testing.T, s *appServices) App {
	t.Helper()
	return saveNetworkAppNamed(t, s, "gallery")
}

// saveNetworkAppNamed saves an app for the private network of another name next to the app designs.
func saveNetworkAppNamed(t *testing.T, s *appServices, name string) App {
	t.Helper()
	v, err := saveApp(s, "ws1", "run-1", name, networkFilesOf(name))
	if err != nil {
		t.Fatal(err)
	}
	a, err := s.apps.Get(context.Background(), v.ArtifactID)
	if err != nil {
		t.Fatal(err)
	}
	return a
}

// serve answers one request of l in a recorder. The request carries the host
// of its path (setHost).
func serve(l *Listener, method, target string, header http.Header) *httptest.ResponseRecorder {
	r := httptest.NewRequest(method, target, nil)
	for k, vs := range header {
		r.Header[k] = vs
	}
	setHost(r)
	w := httptest.NewRecorder()
	l.ServeHTTP(w, r)
	return w
}

// setHost gives r the host that a request to its path carries: a name of the
// address on this machine, or the name of the node for a marked path. An
// entry Host in the header map wins, also when it is empty: Go reads the host
// of r.Host, not of the map.
func setHost(r *http.Request) {
	r.Host = config.DefaultAppsListen
	if strings.HasPrefix(r.URL.Path, tailnetMark) {
		r.Host = nodeName
	}
	if host, ok := r.Header["Host"]; ok {
		r.Host = host[0]
	}
}

// get answers one GET of url. It fails the test when the request fails.
func get(t *testing.T, url string) (int, string) {
	t.Helper()
	res, err := (&http.Client{Timeout: waittest.D(waittest.Default)}).Get(url)
	if err != nil {
		t.Fatal(err)
	}
	body, _ := io.ReadAll(res.Body)
	res.Body.Close()
	return res.StatusCode, string(body)
}

// errorCode reads the code of the error envelope of w.
func errorCode(w *httptest.ResponseRecorder) string {
	var body errorBody
	_ = json.Unmarshal(w.Body.Bytes(), &body)
	return body.Error.Code
}

// captured is what a fake service saw of one request.
type captured struct {
	Method, Path, Query, Body, Host string
	Header                          http.Header
}

// fakeBackend is a fake service: a server that keeps each request and
// answers status.
type fakeBackend struct {
	*httptest.Server
	status int

	mu   sync.Mutex
	seen []captured
}

func newFakeBackend(t *testing.T, status int) *fakeBackend {
	t.Helper()
	b := &fakeBackend{status: status}
	b.Server = httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		body, _ := io.ReadAll(r.Body)
		b.mu.Lock()
		b.seen = append(b.seen, captured{r.Method, r.URL.Path, r.URL.RawQuery, string(body), r.Host, r.Header.Clone()})
		b.mu.Unlock()
		w.Header().Set("X-Service", "designs")
		w.WriteHeader(status)
		_, _ = w.Write([]byte("from the service"))
	}))
	t.Cleanup(b.Close)
	return b
}

// requests lists the requests that the service got.
func (b *fakeBackend) requests() []captured {
	b.mu.Lock()
	defer b.mu.Unlock()
	return slices.Clone(b.seen)
}

// fakeBackends answers Acquire with one address, one error, or the error of
// the context that ended. It counts its calls.
type fakeBackends struct {
	addr string
	err  error
	wait bool // wait for the context to end, then return its error

	mu       sync.Mutex
	acquired int
	released int
}

func (f *fakeBackends) Acquire(ctx context.Context, _ string) (string, func(), error) {
	f.mu.Lock()
	f.acquired++
	f.mu.Unlock()
	switch {
	case f.wait:
		<-ctx.Done()
		return "", nil, ctx.Err()
	case f.err != nil:
		return "", nil, f.err
	}
	return f.addr, f.release, nil
}

func (f *fakeBackends) release() {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.released++
}

// counts returns how many calls Acquire had and how many times release ran.
func (f *fakeBackends) counts() (acquired, released int) {
	f.mu.Lock()
	defer f.mu.Unlock()
	return f.acquired, f.released
}

// bridgeCall answers one request to the page bridge of l in a recorder. The body is a hello frame with the content type contentType, or no content type when it is "".
func bridgeCall(l *Listener, method, target, contentType string, header http.Header) *httptest.ResponseRecorder {
	r := httptest.NewRequest(method, target, strings.NewReader(`{"hello":{"v":"trebi-artifact/1","type":"hello","runtime":"trebi.js/1"}}`))
	if contentType != "" {
		r.Header.Set("Content-Type", contentType)
	}
	for k, vs := range header {
		r.Header[k] = vs
	}
	setHost(r)
	w := httptest.NewRecorder()
	l.ServeHTTP(w, r)
	return w
}

// fakeBridge is the answer of the page bridge of a test: it keeps each page that the listener gives it, and answers status.
type fakeBridge struct {
	status int

	mu   sync.Mutex
	seen []artifacts.AppPage
}

func (f *fakeBridge) ServeAppBridge(w http.ResponseWriter, _ *http.Request, p artifacts.AppPage) {
	f.mu.Lock()
	f.seen = append(f.seen, p)
	f.mu.Unlock()
	w.WriteHeader(f.status)
	_, _ = w.Write([]byte("from the bridge"))
}

// pages lists the pages that the bridge got.
func (f *fakeBridge) pages() []artifacts.AppPage {
	f.mu.Lock()
	defer f.mu.Unlock()
	return slices.Clone(f.seen)
}

const notesRecords = "/apps/notes/_trebi/records"

func TestRecordsRouteOwner(t *testing.T) {
	l, _, _ := newRecordsListener(t, AccessLocal)
	for _, c := range []struct {
		method, path, body string
		status             int
		want               string
	}{
		{"GET", "", "", 200, `"app_version":1,"types":[{"name":"note"`},
		{"POST", "/note", `{"id":"n1","fields":{"text":"milk"}}`, 201, `"id":"n1","type":"note","revision":1`},
		{"GET", "/note", "", 200, `"items":[{"id":"n1"`},
		{"GET", "/note?where=done:empty:true&count=1", "", 200, `"total":1`},
		{"GET", "/note/n1", "", 200, `"fields":{"done":null,"text":"milk"}`},
		{"PATCH", "/note/n1", `{"fields":{"done":true},"if_revision":1}`, 200, `"revision":2`},
		{"GET", "/note/aggregate?measure=count&group=done", "", 200, `{"groups":[{"key":{"done":true},"values":{"count":1}}],"truncated":false}`},
		{"POST", "/note", `{"id":"n1","fields":{}}`, 412, `"code":"conflict"`},
		{"PATCH", "/note/n1", `{"fields":{},"if_revision":1}`, 412, `"details":{"revision":2}`},
		{"DELETE", "/note/n1?if_revision=1", "", 412, `"code":"conflict"`},
		{"DELETE", "/note/n1?if_revision=x", "", 400, `"code":"validation"`},
		{"GET", "/note?cursor=x", "", 400, `"code":"validation"`},
		{"GET", "/note?a=%zz", "", 400, `"code":"validation"`},
		{"POST", "/note", `{"feilds":{}}`, 400, `"code":"validation"`},
		{"POST", "/note", `{"fields":{"done":"maybe"}}`, 422, `"fields":[{"field":"fields.done"`},
		{"POST", "/note", `{"fields":{"text":"` + strings.Repeat("a", maxRecordsBody) + `"}}`, 413, `"code":"too_large"`},
		{"GET", "/boat", "", 404, `"code":"not_found"`},
		{"GET", "/note/n9", "", 404, `"code":"not_found"`},
		{"GET", "/note/n1/x", "", 404, `"code":"not_found"`},
		{"PUT", "/note/n1", "", 405, `"code":"method_not_allowed"`},
		{"POST", "", `{}`, 405, `"code":"method_not_allowed"`},
		{"POST", "/note/aggregate", `{}`, 405, `"code":"method_not_allowed"`},
		{"DELETE", "/note/n1?if_revision=2", "", 200, `{"id":"n1","removed":true}`},
	} {
		w := recordsCall(l, c.method, notesRecords+c.path, c.body, nil)
		if w.Code != c.status || !strings.Contains(w.Body.String(), c.want) || w.Header().Get("Cache-Control") != "no-store" {
			t.Errorf("%s %.60s: %d %.200s, want %d %s", c.method, c.path, w.Code, w.Body.String(), c.status, c.want)
		}
	}
	l.opts.Records = nil
	if w := recordsCall(l, http.MethodGet, notesRecords, "", nil); w.Code != http.StatusNotFound {
		t.Errorf("no records: %d", w.Code)
	}
}

func TestRecordsRouteNetworkViewer(t *testing.T) {
	const marked = "/_tailnet/apps/notes/_trebi/records/note"
	l, _, id := newRecordsListener(t, AccessPrivateNetwork)
	in := withSignIn(t, l, viewerPeople)
	identity := in.person("Emma")
	// A guest reads, and writes nothing.
	guest, _ := in.guest(id, in.appPassword(id))
	if w := recordsCall(l, http.MethodPost, marked, `{"fields":{"text":"b"}}`, guest); w.Code != http.StatusForbidden || errorCode(w) != "not_allowed" {
		t.Fatalf("a guest write: %d %s", w.Code, w.Body.String())
	}
	if w := recordsCall(l, http.MethodGet, marked, "", guest); w.Code != http.StatusOK {
		t.Fatalf("a guest read: %d %s", w.Code, w.Body.String())
	}
	if w := recordsCall(l, http.MethodPost, marked, `{"fields":{"text":"a"}}`, identity); w.Code != http.StatusCreated {
		t.Fatalf("write: %d %s", w.Code, w.Body.String())
	}
	if w := recordsCall(l, http.MethodGet, marked, "", identity); w.Code != http.StatusOK || !strings.Contains(w.Body.String(), `"text":"a"`) {
		t.Fatalf("read: %d %s", w.Code, w.Body.String())
	}
	if w := recordsCall(l, http.MethodGet, marked, "", nil); w.Code != http.StatusUnauthorized || errorCode(w) != "unauthorized" {
		t.Fatalf("no session: %d %s", w.Code, w.Body.String())
	}
	local, _, _ := newRecordsListener(t, AccessLocal)
	if w := recordsCall(local, http.MethodGet, marked, "", identity); w.Code != http.StatusNotFound {
		t.Fatalf("an app not on the network: %d", w.Code)
	}
}

func TestRecordsRouteCrossSite(t *testing.T) {
	l, _, _ := newRecordsListener(t, AccessLocal)
	for _, header := range []http.Header{{"Sec-Fetch-Site": {"cross-site"}}, {"Sec-Fetch-Site": {"same-site"}}, {"Origin": {"http://evil.example"}}} {
		for _, method := range []string{http.MethodGet, http.MethodPost, http.MethodDelete} {
			if w := recordsCall(l, method, notesRecords+"/note", `{"fields":{}}`, header); w.Code != http.StatusForbidden || errorCode(w) != "forbidden" {
				t.Errorf("%s %v: %d %s", method, header, w.Code, w.Body.String())
			}
		}
	}
	w := recordsCall(l, http.MethodPost, notesRecords+"/note", `{"fields":{}}`, http.Header{"Content-Type": {"text/plain"}})
	if w.Code != http.StatusUnsupportedMediaType {
		t.Errorf("a text body: %d", w.Code)
	}
}

func TestRecordsRouteNeedsApproval(t *testing.T) {
	l, r, id := newRecordsListener(t, AccessLocal)
	nextVersion(t, r.appServices, id, noteFiles(t, true), agentOrigin)
	if w := recordsCall(l, http.MethodGet, notesRecords+"/note", "", nil); w.Code != http.StatusForbidden || errorCode(w) != "needs_approval" {
		t.Fatalf("%d %s", w.Code, w.Body.String())
	}
}

func TestRecordsRouteRateLimit(t *testing.T) {
	l, _, _ := newRecordsListener(t, AccessLocal)
	for i := range recordWrites {
		if w := recordsCall(l, http.MethodPost, notesRecords+"/note", `{"fields":{}}`, nil); w.Code != http.StatusCreated {
			t.Fatalf("write %d: %d %s", i, w.Code, w.Body.String())
		}
	}
	w := recordsCall(l, http.MethodPost, notesRecords+"/note", `{"fields":{}}`, nil)
	if w.Code != http.StatusTooManyRequests || errorCode(w) != "rate_limited" || w.Header().Get("Retry-After") == "" || !strings.Contains(w.Body.String(), "retry_after_ms") {
		t.Fatalf("%d %v %s", w.Code, w.Header(), w.Body.String())
	}
	if w := recordsCall(l, http.MethodGet, notesRecords+"/note", "", nil); w.Code != http.StatusOK {
		t.Fatalf("a read has its own limit: %d", w.Code)
	}
}

// liveRig serves the app notes with records on a real address, and runs its live changes.
type liveRig struct {
	t    *testing.T
	l    *Listener
	r    *approvalRig
	id   string
	addr string
}

// dial opens the live socket, and gives the status of a refused upgrade.
func (r liveRig) dial(path string, header http.Header) (*websocket.Conn, int) {
	r.t.Helper()
	dialer := websocket.Dialer{HandshakeTimeout: waittest.D(waittest.Default)}
	c, res, err := dialer.Dial("ws://"+r.addr+path, header)
	if res != nil && res.Body != nil {
		res.Body.Close()
	}
	if err != nil {
		if res == nil {
			r.t.Fatal(err)
		}
		return nil, res.StatusCode
	}
	r.t.Cleanup(func() { _ = c.Close() })
	_ = c.SetReadDeadline(time.Now().Add(waittest.D(waittest.Default)))
	return c, res.StatusCode
}

// open is dial of the owner, after the hello.
func (r liveRig) open() *websocket.Conn {
	r.t.Helper()
	c, status := r.dial(notesLive, nil)
	if c == nil {
		r.t.Fatal(status)
	}
	if f := r.frame(c); f.Type != core.LiveHello || f.AppVersion != 1 || f.V != core.Protocol {
		r.t.Fatalf("first frame %+v", f)
	}
	return c
}

func (r liveRig) frame(c *websocket.Conn) core.LiveFrame {
	r.t.Helper()
	var f core.LiveFrame
	if err := c.ReadJSON(&f); err != nil {
		r.t.Fatal(err)
	}
	return f
}

func (r liveRig) closed(c *websocket.Conn, code int) {
	r.t.Helper()
	if _, _, err := c.ReadMessage(); !websocket.IsCloseError(err, code) {
		r.t.Fatalf("close %v, want %d", err, code)
	}
}

const notesLive = "/apps/notes/_trebi/live"

func TestLiveSocketHelloAndChange(t *testing.T) {
	r := newLiveRig(t, AccessLocal, nil)
	c := r.open()
	// The write of the records that /v1 calls.
	item, err := r.l.opts.Records.Add(context.Background(), r.id, "note", core.RecordWrite{Fields: map[string]json.RawMessage{"text": json.RawMessage(`"milk"`)}},
		RecordActor{Caller: Caller{Person: true}})
	if err != nil {
		t.Fatal(err)
	}
	if f := r.frame(c); f.Type != core.LiveChange || f.ID != item.ID || f.Record != "note" || f.Action != core.RecordActionAdded || f.Seq != 1 {
		t.Fatalf("%+v", f)
	}
}

func TestLiveSocketBadOrigin(t *testing.T) {
	r := newLiveRig(t, AccessLocal, nil)
	for name, h := range map[string]http.Header{
		"origin": {"Origin": {"https://evil.example"}},
		"site":   {"Sec-Fetch-Site": {"cross-site"}},
	} {
		if c, status := r.dial(notesLive, h); c != nil || status != http.StatusForbidden {
			t.Errorf("%s: %d", name, status)
		}
	}
}

func TestLiveSocketNetworkViewer(t *testing.T) {
	var in *signIns
	r := newLiveRig(t, AccessPrivateNetwork, func(l *Listener) { in = withSignIn(t, l, viewerPeople) })
	path := tailnetMark + "notes/_trebi/live"
	h := http.Header{"Host": {nodeName}, "Origin": {"https://" + nodeName}}
	if c, status := r.dial(path, h.Clone()); c != nil || status != http.StatusUnauthorized {
		t.Fatalf("no session: %d", status)
	}
	maps.Copy(h, in.person("Ana"))
	viewer, status := r.dial(path, h)
	if viewer == nil {
		t.Fatal(status)
	}
	r.frame(viewer)
	owner := r.open()
	r.l.opts.Records.CloseNetwork(r.id)
	r.closed(viewer, core.ClosePolicy)
	r.l.opts.Records.Forget(r.id)
	r.closed(owner, core.CloseGone)
}

func TestListenerChatStream(t *testing.T) {
	r, l, url := chatListener(t)
	thread, theirs := r.open(t, ""), r.open(t, "person:Ana")
	id := r.conversationOf(t, chatOwner, thread).ID
	r.store(t, id, "one")
	r.store(t, id, "two")

	for _, c := range []struct {
		name, method, query, header, value string
		status                             int
	}{
		{"a write", http.MethodPost, "?thread=" + thread, "", "", http.StatusMethodNotAllowed},
		{"another site", http.MethodGet, "?thread=" + thread, "Sec-Fetch-Site", "cross-site", http.StatusForbidden},
		{"another origin", http.MethodGet, "?thread=" + thread, "Origin", "https://evil.example", http.StatusForbidden},
		{"a thread of another viewer", http.MethodGet, "?thread=" + theirs, "", "", http.StatusForbidden},
		{"a bad thread", http.MethodGet, "?thread=x", "", "", http.StatusBadRequest},
		{"a bad cursor", http.MethodGet, "?thread=" + thread + "&after=-1", "", "", http.StatusBadRequest},
	} {
		req, err := http.NewRequest(c.method, url+c.query, nil)
		if err != nil {
			t.Fatal(err)
		}
		if c.header != "" {
			req.Header.Set(c.header, c.value)
		}
		res, err := http.DefaultClient.Do(req)
		if err != nil {
			t.Fatal(err)
		}
		_ = res.Body.Close()
		if res.StatusCode != c.status {
			t.Errorf("%s: %d", c.name, res.StatusCode)
		}
	}

	s := openChatSSE(t, url+"?thread="+thread+"&after=1")
	if f := s.frame(); f.Text != "two" || f.Seq != 2 {
		t.Fatalf("replay %+v", f)
	}
	if err := r.send(t, "", thread, "live"); err != nil {
		t.Fatal(err)
	}
	if f := s.frame(); f.Text != "live" || f.Type != "user" {
		t.Fatalf("live %+v", f)
	}
	ctx, cancel := context.WithTimeout(context.Background(), waittest.D(waittest.Default))
	defer cancel()
	if err := l.Shutdown(ctx); err != nil {
		t.Fatalf("shutdown with an open stream: %v", err)
	}
}

func TestServeFiles(t *testing.T) {
	l, _ := filesListener(t)
	const route = "/apps/car/_trebi/files"
	send := func(method, target, site string, body []byte, set ...string) *httptest.ResponseRecorder {
		req := httptest.NewRequest(method, target, bytes.NewReader(body))
		req.Host = config.DefaultAppsListen
		req.Header.Set("Sec-Fetch-Site", site)
		for i := 0; i+1 < len(set); i += 2 {
			req.Header.Set(set[i], set[i+1])
		}
		w := httptest.NewRecorder()
		l.ServeHTTP(w, req)
		return w
	}
	photo := testJPEG(t, 400, 300)
	if w := send(http.MethodPost, route+"?type=service&field=photo", "cross-site", photo); w.Code != http.StatusForbidden {
		t.Fatal(w.Code, w.Body)
	}
	w := send(http.MethodPost, route+"?type=service&field=photo", "same-origin", photo, fileNameHeader, "my%20car.jpg")
	var ref FileRef
	if w.Code != http.StatusCreated || json.Unmarshal(w.Body.Bytes(), &ref) != nil || ref.Name != "my car.jpg" || ref.By != ownerActor {
		t.Fatal(w.Code, w.Body)
	}
	w = send(http.MethodGet, route+"/"+ref.Path, "same-origin", nil, "Range", "bytes=0-1")
	if w.Code != http.StatusPartialContent || w.Body.String() != "\xff\xd8" || w.Header().Get("X-Content-Type-Options") != "nosniff" ||
		!strings.Contains(w.Header().Get("Cache-Control"), "immutable") || w.Header().Get("Content-Disposition") != "" {
		t.Fatal(w.Code, w.Header())
	}
	w = send(http.MethodGet, route+"/"+ref.Path+"?thumb=256", "", nil)
	if cfg, err := jpeg.DecodeConfig(w.Body); err != nil || cfg.Height != 256 {
		t.Fatal(cfg, err)
	}
	w = send(http.MethodPost, route+"?type=service&field=sheet", "same-origin", []byte("a,b\n"), fileNameHeader, "cost.csv")
	if w.Code != http.StatusCreated || json.Unmarshal(w.Body.Bytes(), &ref) != nil {
		t.Fatal(w.Code, w.Body)
	}
	w = send(http.MethodGet, route+"/"+ref.Path, "", nil)
	if got := w.Header().Get("Content-Disposition"); got != "attachment; filename=cost.csv" {
		t.Fatal(got)
	}
	for _, c := range []struct {
		method, target string
		status         int
		code           string
	}{
		{http.MethodPost, route + "?type=service&field=none", 422, "invalid"},
		{http.MethodPost, route + "?type=service&field=receipt", 415, "unsupported_media_type"},
		{http.MethodGet, route + "/files/service/none.jpg", 404, "not_found"},
		{http.MethodGet, route + "/app.db", 404, "not_found"},
	} {
		if w := send(c.method, c.target, "same-origin", []byte("x")); w.Code != c.status || !strings.Contains(w.Body.String(), `"code":"`+c.code+`"`) {
			t.Error(c.target, w.Code, w.Body)
		}
	}
	// Four uploads went above; the 61st of a minute waits.
	for i := 4; i < uploadsAMinute; i++ {
		send(http.MethodPost, route+"?type=service&field=none", "same-origin", nil)
	}
	if w := send(http.MethodPost, route+"?type=service&field=sheet", "same-origin", []byte("a")); w.Code != http.StatusTooManyRequests {
		t.Fatal(w.Code, w.Body)
	}
}

func TestServeRelay(t *testing.T) {
	l, s, _ := newListener(t, ListenerOptions{Viewers: NewViewers(viewerPeople)})
	saveNetworkApp(t, s)
	got := make(chan http.Header, 1)
	backend := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		got <- r.Header.Clone()
	}))
	t.Cleanup(backend.Close)
	l.SetBackends(&fakeBackends{addr: backend.Listener.Addr().String()})

	raw, err := os.ReadFile("../relay/testdata/contract/apps.v1.json")
	if err != nil {
		t.Fatal(err)
	}
	var contract struct {
		Removed []string `json:"headers_removed"`
	}
	if err := json.Unmarshal(raw, &contract); err != nil || len(contract.Removed) == 0 {
		t.Fatal(err)
	}
	forged := http.Header{}
	for _, h := range contract.Removed {
		forged.Set(h, "forged")
	}
	if w := relayRequest(l, http.MethodGet, "/_relay/apps/gallery/api/items", "Emma", mobile.ScopeFull, forged); w.Code != http.StatusOK {
		t.Fatalf("the service route: %d %s", w.Code, w.Body)
	}
	h := <-got
	for _, name := range contract.Removed {
		if h.Get(name) == "forged" {
			t.Errorf("%s reached the service", name)
		}
	}
	if h.Get("X-Trebi-Person") != "Emma" || h.Get("X-Trebi-Via") != "phone" || h.Get("X-Forwarded-Proto") == "https" {
		t.Errorf("the headers of the service: %v", h)
	}

	own := http.Header{"Origin": {"http://127.0.0.1:50000"}, "Sec-Fetch-Site": {"same-origin"}}
	other := http.Header{"Origin": {"http://127.0.0.1:50001"}}
	for _, c := range []struct {
		name, method, path, person, scope string
		header                            http.Header
		status                            int
		code                              string
	}{
		{"the page", http.MethodGet, "/_relay/apps/gallery/", "Emma", mobile.ScopeFull, nil, http.StatusOK, ""},
		{"a local app", http.MethodGet, "/_relay/apps/designs/", "Emma", mobile.ScopeFull, nil, http.StatusNotFound, "not_found"},
		{"another person", http.MethodGet, "/_relay/apps/gallery/", "Zed", mobile.ScopeFull, nil, http.StatusNotFound, "not_found"},
		{"no such app", http.MethodGet, "/_relay/apps/none/", "Emma", mobile.ScopeFull, nil, http.StatusNotFound, "not_found"},
		{"a write of its own page", http.MethodPost, "/_relay/apps/gallery/api/items", "Emma", mobile.ScopeFull, own, http.StatusOK, ""},
		{"a write of another origin", http.MethodPost, "/_relay/apps/gallery/api/items", "Emma", mobile.ScopeFull, other, http.StatusForbidden, "forbidden"},
		{"a write of a read phone", http.MethodPost, "/_relay/apps/gallery/api/items", "Emma", mobile.ScopeRead, own, http.StatusForbidden, "read_only"},
		{"a socket of a read phone", http.MethodGet, "/_relay/apps/gallery/api/ws", "Emma", mobile.ScopeRead,
			http.Header{"Upgrade": {"websocket"}}, http.StatusForbidden, "read_only"},
		{"a read of a read phone", http.MethodGet, "/_relay/apps/gallery/api/items", "Emma", mobile.ScopeRead, nil, http.StatusOK, ""},
	} {
		w := relayRequest(l, c.method, c.path, c.person, c.scope, c.header)
		if w.Code != c.status || (c.code != "" && !strings.Contains(w.Body.String(), `"`+c.code+`"`)) {
			t.Errorf("%s: %d %s, want %d %s", c.name, w.Code, w.Body, c.status, c.code)
		}
		select {
		case <-got:
		default:
		}
	}
}

func TestServeRelayWebSocket(t *testing.T) {
	l, s, _ := newListener(t, ListenerOptions{Viewers: NewViewers(viewerPeople)})
	saveNetworkApp(t, s)
	upgrader := websocket.Upgrader{CheckOrigin: func(*http.Request) bool { return true }}
	backend := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		c, err := upgrader.Upgrade(w, r, nil)
		if err != nil {
			return
		}
		defer c.Close()
		_ = c.WriteMessage(websocket.TextMessage, []byte("hello"))
	}))
	t.Cleanup(backend.Close)
	l.SetBackends(&fakeBackends{addr: backend.Listener.Addr().String()})
	front := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		l.ServeRelay(w, r, tools.Actor{Kind: tools.ActorMobile, Person: "Emma", Scopes: []string{mobile.ScopeFull}})
	}))
	t.Cleanup(front.Close)

	dialer := websocket.Dialer{HandshakeTimeout: waittest.D(waittest.Default)}
	c, res, err := dialer.Dial("ws://"+front.Listener.Addr().String()+"/_relay/apps/gallery/api/ws", nil)
	if err != nil {
		if res != nil {
			res.Body.Close()
		}
		t.Fatalf("the upgrade: %v", err)
	}
	defer c.Close()
	if err := c.SetReadDeadline(time.Now().Add(waittest.D(waittest.Default))); err != nil {
		t.Fatal(err)
	}
	if _, msg, err := c.ReadMessage(); err != nil || string(msg) != "hello" {
		t.Fatalf("the answer of the service: %q %v", msg, err)
	}
}

func TestLiveUpdateFiltered(t *testing.T) {
	var in *signIns
	r := newLiveRig(t, AccessPrivateNetwork, func(l *Listener) { in = withSignIn(t, l, scopePeople) })
	files := noteFiles(t, false)
	files["trebi.json"] = strings.NewReplacer(`"records":`, `"access":"private_network","records":`, `"note":{`, `"note":{"scope":"each_person",`).Replace(files["trebi.json"])
	nextVersion(t, r.r.appServices, r.id, files, userOrigin)
	h := in.person("Ben")
	h.Set("Host", nodeName)
	h.Set("Origin", "https://"+nodeName)
	ben, status := r.dial(tailnetMark+"notes/_trebi/live", h)
	if ben == nil {
		t.Fatal(status)
	}
	r.frame(ben)
	addNote(t, r.l.opts.Records, r.id, "note", "a1", person("Ana"))
	addNote(t, r.l.opts.Records, r.id, "note", "b1", person("Ben"))
	if f := r.frame(ben); f.ID != "b1" {
		t.Fatalf("Ben gets %+v", f)
	}
}

// pageWithLook is the page body as the app designs serves it.
func pageWithLook(t *testing.T, l *Listener, body string) string {
	t.Helper()
	a, err := l.apps.ByName(context.Background(), "designs")
	if err != nil {
		t.Fatal(err)
	}
	d, _, err := l.apps.Design(context.Background(), a)
	if err != nil {
		t.Fatal(err)
	}
	return string(injectDesignHead([]byte(body), d, "", l.opts.Elements != nil))
}

// recordsCall sends one request of the records API to l.
func recordsCall(l *Listener, method, target, body string, header http.Header) *httptest.ResponseRecorder {
	r := httptest.NewRequest(method, target, strings.NewReader(body))
	if body != "" {
		r.Header.Set("Content-Type", "application/json")
	}
	for k, vs := range header {
		r.Header[k] = vs
	}
	setHost(r)
	w := httptest.NewRecorder()
	l.ServeHTTP(w, r)
	return w
}

// newRecordsListener saves the records app notes, then makes the listener that serves its records.
func newRecordsListener(t *testing.T, access Access) (*Listener, *approvalRig, string) {
	t.Helper()
	r := newApprovalRig(t, false, nil)
	rec := r.withRecords(t)
	files := noteFiles(t, false)
	files["trebi.json"] = strings.Replace(files["trebi.json"], `"records":`, `"access":"`+string(access)+`","records":`, 1)
	v, err := saveAs(r.appServices, "ws1", "notes", files, userOrigin)
	if err != nil {
		t.Fatal(err)
	}
	f := newFakeTailscale(t)
	f.answer(t, "node.json", nodeStatus)
	l := NewListener(r.apps, r.art, ListenerOptions{Records: rec, Approvals: openApprovals{}, Tailnet: NewTailnet(f.dir)})
	l.addr = config.DefaultAppsListen
	return l, r, v.ArtifactID
}

func newLiveRig(t *testing.T, access Access, opts func(*Listener)) liveRig {
	t.Helper()
	l, r, id := newRecordsListener(t, access)
	if opts != nil {
		opts(l)
	}
	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan struct{})
	go func() { defer close(done); l.opts.Records.Run(ctx, time.Hour) }()
	addr, err := l.ListenAndServe("127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		_ = l.Shutdown(context.Background())
		cancel()
		<-done
	})
	return liveRig{t, l, r, id, addr}
}

// chatListener serves the app of a chat rig on an address.
func chatListener(t *testing.T) (*chatRig, *Listener, string) {
	t.Helper()
	r := newChatRig(t, map[string]any{"network": true}, ChatOptions{})
	l := NewListener(r.apps, r.art, ListenerOptions{})
	l.SetChat(r.chats)
	addr, err := l.ListenAndServe("127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = l.Shutdown(context.Background()) })
	return r, l, "http://" + addr + "/apps/pantry/_trebi/chat"
}

// viewsListener saves the car care app with a title and an entry of the test, and makes its listener.
func viewsListener(t *testing.T, lib *elements.Library, title, entry string) *Listener {
	t.Helper()
	s := newAppServices(t, false, Options{})
	if _, err := s.art.WithHost(bytes.Repeat([]byte{1}, 32)); err != nil {
		t.Fatal(err)
	}
	manifest := withManifest(t, carManifest, func(v map[string]any) {
		v["title"] = title
		if entry != "" {
			v["entry"] = entry
		}
	})
	files := map[string]string{"trebi.json": manifest, "web/map.js": "map", "web/index.html": "<!doctype html><title>Own</title>", "notes.txt": "private"}
	if _, err := saveApp(s, "ws1", "run-1", "cars", files); err != nil {
		t.Fatal(err)
	}
	l := NewListener(s.apps, s.art, ListenerOptions{Elements: lib, Approvals: openApprovals{}})
	l.addr = config.DefaultAppsListen
	return l
}

// filesListener serves the app of filesRecords, with its tables.
func filesListener(t *testing.T) (*Listener, string) {
	t.Helper()
	r := newApprovalRig(t, false, nil)
	rec := r.withRecords(t)
	files := noteFiles(t, false)
	files["trebi.json"] = `{"schema":"trebi-app/1","kind":"app","title":"Car","views":[{"name":"All","type":"list","record":"service"}],` + filesRecords + `}`
	v, err := saveAs(r.appServices, "ws1", "car", map[string]string{"trebi.json": files["trebi.json"]}, userOrigin)
	if err != nil {
		t.Fatal(err)
	}
	l := NewListener(r.apps, r.art, ListenerOptions{Records: rec, Files: NewFiles(r.apps, rec.pool), Approvals: openApprovals{}})
	l.addr = config.DefaultAppsListen
	return l, v.ArtifactID
}

// relayRequest sends one request of the phone of person to the apps path of l.
func relayRequest(l *Listener, method, path, person, scope string, header http.Header) *httptest.ResponseRecorder {
	r := httptest.NewRequest(method, path, nil)
	r.Host = "127.0.0.1:50000" // the loopback address of the phone
	maps.Copy(r.Header, header)
	w := httptest.NewRecorder()
	l.ServeRelay(w, r, tools.Actor{Kind: tools.ActorMobile, Person: person, Scopes: []string{scope}})
	return w
}
