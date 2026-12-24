package apps

import (
	"context"
	"errors"
	"maps"
	"net/http"
	"net/http/httptest"
	"net/url"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/gorilla/websocket"

	core "github.com/trebi-ai/trebi-artifacts"

	"github.com/trebi-ai/trebi/internal/mobile"
	"github.com/trebi-ai/trebi/internal/signin"
	"github.com/trebi-ai/trebi/internal/tools"
	"github.com/trebi-ai/trebi/internal/waittest"
)

const (
	galleryPage    = "/_tailnet/apps/gallery/"
	gallerySignIn  = galleryPage + signInRoute
	gallerySignOut = galleryPage + signOutRoute
)

// signIns signs in the browsers of the tests of a listener.
type signIns struct {
	t       *testing.T
	sign    *signin.Service
	apps    *Service
	cookies map[string]string
}

// password sets a new password of the person name.
func (s *signIns) password(name string) string {
	s.t.Helper()
	password, err := s.sign.SetPassword(context.Background(), name, "", "test")
	if err != nil {
		s.t.Fatal(err)
	}
	return password
}

// person gives the headers of a browser that is signed in as name. Each call for one name gives the same browser.
func (s *signIns) person(name string) http.Header {
	s.t.Helper()
	if s.cookies[name] == "" {
		token, _, err := s.sign.SignIn(context.Background(), signin.Try{Person: name, Password: s.password(name), Keep: true})
		if err != nil {
			s.t.Fatal(err)
		}
		s.cookies[name] = personCookie + "=" + token
	}
	return http.Header{"Cookie": {s.cookies[name]}}
}

// appPassword sets a new app password of the app id.
func (s *signIns) appPassword(id string) string {
	s.t.Helper()
	password, err := s.apps.SetGuestPassword(context.Background(), id, "", "test")
	if err != nil {
		s.t.Fatal(err)
	}
	return password
}

// guest signs a browser in to the app id with its app password. It gives the headers of the browser and its viewer id.
func (s *signIns) guest(id, password string) (http.Header, string) {
	s.t.Helper()
	a, err := s.apps.Get(context.Background(), id)
	if err != nil {
		s.t.Fatal(err)
	}
	token, sess, err := s.sign.SignIn(context.Background(), signin.Try{Password: password, Guest: &signin.GuestTry{ArtifactID: id, Hash: a.guest.Hash}})
	if err != nil {
		s.t.Fatal(err)
	}
	return http.Header{"Cookie": {guestCookie + "=" + token}}, "guest:" + sess.ID
}

// One case for each row of the answers to a browser with no session.
func TestSignInPageAnswers(t *testing.T) {
	l, _, _, in := signInRig(t)
	backend := newFakeBackend(t, http.StatusTeapot)
	l.SetBackends(&fakeBackends{addr: backend.Listener.Addr().String()})
	l.SetBridge(&fakeBridge{status: http.StatusTeapot})
	in.password("Emma")

	w := serve(l, http.MethodGet, galleryPage+"map?x=1", nil)
	body := w.Body.String()
	if w.Code != http.StatusUnauthorized || !strings.HasPrefix(w.Header().Get("Content-Type"), "text/html") || w.Header().Get("Cache-Control") != "no-store" {
		t.Fatalf("a page: %d %v", w.Code, w.Header())
	}
	// The page lists the persons who have a password, and it comes back to the same address.
	if !strings.Contains(body, `value="Emma"`) || strings.Contains(body, `value="Ana"`) || !strings.Contains(body, `name="next" value="/apps/gallery/map?x=1"`) {
		t.Fatalf("the sign-in page: %s", body)
	}

	upgrade := http.Header{"Upgrade": {"websocket"}}
	for _, c := range []struct {
		name, method, path string
		header             http.Header
		status             int
		contains           string
	}{
		{"a navigation to a service route", http.MethodGet, galleryPage + "api/x", http.Header{"Accept": {"text/html"}}, http.StatusUnauthorized, "<form"},
		{"a service route", http.MethodGet, galleryPage + "api/x", nil, http.StatusUnauthorized, signedOutMessage},
		{"a change of a service", http.MethodPost, galleryPage + "api/x", http.Header{"Accept": {"text/html"}}, http.StatusUnauthorized, `"unauthorized"`},
		{"a served data file", http.MethodGet, galleryPage + "gallery/a.png", nil, http.StatusUnauthorized, `"unauthorized"`},
		{"the bridge", http.MethodPost, galleryPage + bridgePath, nil, http.StatusUnauthorized, `"unauthorized"`},
		{"the records", http.MethodGet, galleryPage + recordsRoute + "/note", nil, http.StatusUnauthorized, `"unauthorized"`},
		{"the files", http.MethodGet, galleryPage + filesRoute + "/a", nil, http.StatusUnauthorized, `"unauthorized"`},
		{"a snapshot", http.MethodGet, galleryPage + snapshotsRoute + "a", nil, http.StatusUnauthorized, `"unauthorized"`},
		{"the chat stream", http.MethodGet, galleryPage + core.ChatStreamPath, nil, http.StatusUnauthorized, `"unauthorized"`},
		{"the live socket", http.MethodGet, galleryPage + liveRoute, upgrade, http.StatusUnauthorized, `"unauthorized"`},
		{"a service socket", http.MethodGet, galleryPage + "api/ws", upgrade, http.StatusUnauthorized, `"unauthorized"`},
		{"the style of the look", http.MethodGet, galleryPage + trebiFolder + designCSSFile, nil, http.StatusOK, ""},
		{"the web manifest", http.MethodGet, galleryPage + trebiFolder + webManifestFile, nil, http.StatusOK, "gallery"},
		{"an app of this machine only", http.MethodGet, "/_tailnet/apps/designs/", nil, http.StatusNotFound, `"not_found"`},
	} {
		if w := serve(l, c.method, c.path, c.header); w.Code != c.status || !strings.Contains(w.Body.String(), c.contains) {
			t.Errorf("%s: %d %.300s, want %d %s", c.name, w.Code, w.Body, c.status, c.contains)
		}
	}
	if seen := backend.requests(); len(seen) != 0 {
		t.Fatalf("a signed-out request reached the service: %+v", seen)
	}

	// A wrong password, an unknown person and a person with no password give the same answer.
	for _, person := range []string{"Emma", "Ana", "Zed"} {
		w := postForm(l, gallerySignIn, url.Values{"person": {person}, "password": {"wrong password"}}, nil)
		if w.Code != http.StatusUnauthorized || !strings.Contains(w.Body.String(), wrongPasswordText) || w.Header().Get("Set-Cookie") != "" {
			t.Errorf("%s: %d %v", person, w.Code, w.Header())
		}
	}
	client := http.Header{loginHeader: {"one@example.com"}}
	for range 10 {
		postForm(l, gallerySignIn, url.Values{"person": {"Zed"}, "password": {"wrong password"}}, client)
	}
	w = postForm(l, gallerySignIn, url.Values{"person": {"Zed"}, "password": {"wrong password"}}, client)
	if w.Code != http.StatusTooManyRequests || w.Header().Get("Retry-After") == "" || !strings.Contains(w.Body.String(), tooManyTriesText) {
		t.Errorf("after ten tries: %d %v", w.Code, w.Header())
	}
}

// A deep link comes back after the sign-in. The address after the sign-in never leaves the app.
func TestSignInRedirect(t *testing.T) {
	l, _, _, in := signInRig(t)
	password := in.password("Emma")
	const base = "/apps/gallery/"
	for i, c := range []struct{ next, want string }{
		{base + "map/a?x=1#top", base + "map/a?x=1#top"},
		{base + "?to=//evil.example", base + "?to=//evil.example"},
		{"", base},
		{"//evil.example/apps/gallery/", base},
		{`/\\evil.example`, base},
		{"https://evil.example/apps/gallery/", base},
		{"/apps/designs/", base},
		{base + "../designs/", base},
		{base + "%2e%2e/designs/", base},
		{base + "%2E%2E%2Fdesigns/", base},
		{base + `%5Cevil.example`, base},
		{base + `\evil.example`, base},
		{base + "a\r\nSet-Cookie: a=b", base},
		{base + "%0d%0aa", base},
		{"%2F%2Fevil.example", base},
	} {
		// Each row is another client, so the limit of the tries does not count.
		w := postForm(l, gallerySignIn, url.Values{"person": {"Emma"}, "password": {password}, "next": {c.next}},
			http.Header{loginHeader: {string(rune('a' + i))}})
		if w.Code != http.StatusSeeOther || w.Header().Get("Location") != c.want {
			t.Errorf("next %q: %d %q, want %q", c.next, w.Code, w.Header().Get("Location"), c.want)
		}
	}
}

func TestSignInCrossSite(t *testing.T) {
	l, _, _, in := signInRig(t)
	password := in.password("Emma")
	form := url.Values{"person": {"Emma"}, "password": {password}}
	signed := in.person("Ana")
	for name, header := range map[string]http.Header{
		"another origin": {"Origin": {"https://evil.example"}},
		"another site":   {"Sec-Fetch-Site": {"cross-site"}},
		"the same site":  {"Sec-Fetch-Site": {"same-site"}},
	} {
		for _, path := range []string{gallerySignIn, gallerySignOut} {
			h := signed.Clone()
			maps.Copy(h, header)
			if w := postForm(l, path, form, h); w.Code != http.StatusForbidden || errorCode(w) != "forbidden" || w.Header().Get("Set-Cookie") != "" {
				t.Errorf("%s of %s: %d %v", path, name, w.Code, w.Header())
			}
		}
	}
	h := signed.Clone()
	h.Set("Content-Type", "text/plain")
	if w := postForm(l, gallerySignIn, form, h); w.Code != http.StatusUnsupportedMediaType {
		t.Errorf("a text body: %d", w.Code)
	}
	if w := serve(l, http.MethodGet, gallerySignOut, signed); w.Code != http.StatusMethodNotAllowed {
		t.Errorf("GET sign-out: %d", w.Code)
	}
	// The refused requests did not end the session.
	if w := serve(l, http.MethodGet, galleryPage, signed); w.Code != http.StatusOK {
		t.Fatalf("after the refused requests: %d", w.Code)
	}

	// Another site can open a page, also in a frame of the Trebi UI. It cannot use the session for another request.
	for mode, want := range map[string]int{"navigate": http.StatusOK, "no-cors": http.StatusUnauthorized, "cors": http.StatusUnauthorized} {
		h := signed.Clone()
		h.Set("Sec-Fetch-Site", "cross-site")
		h.Set("Sec-Fetch-Mode", mode)
		if w := serve(l, http.MethodGet, galleryPage, h); w.Code != want {
			t.Errorf("%s of another site: %d, want %d", mode, w.Code, want)
		}
	}

	// The sign-out of a page of this address ends the session and removes both cookies.
	h = signed.Clone()
	h.Set("Origin", "https://"+nodeName)
	w := postForm(l, gallerySignOut, nil, h)
	cookies := w.Result().Cookies()
	if w.Code != http.StatusSeeOther || w.Header().Get("Location") != "/apps/gallery/" || len(cookies) != 2 || cookies[0].MaxAge >= 0 || cookies[1].MaxAge >= 0 {
		t.Fatalf("sign out: %d %v", w.Code, w.Header())
	}
	if w := serve(l, http.MethodGet, galleryPage, signed); w.Code != http.StatusUnauthorized {
		t.Fatalf("after the sign-out: %d", w.Code)
	}
}

// One sign-in opens each app that the person can open. A guest opens one app only.
func TestSignInOtherApp(t *testing.T) {
	l, s, gallery, in := signInRig(t)
	saveNetworkAppNamed(t, s, "shop")
	const shop = "/_tailnet/apps/shop/"
	password := in.password("Emma")
	form := url.Values{"person": {"Emma"}, "password": {password}, "keep": {"1"}}

	emma, cookie := cookieOf(t, postForm(l, gallerySignIn, form, nil))
	if cookie.Name != personCookie || cookie.Path != "/apps/" || !cookie.HttpOnly || !cookie.Secure || cookie.SameSite != http.SameSiteNoneMode ||
		cookie.MaxAge != int((30*24*time.Hour).Seconds()) {
		t.Fatalf("the cookie of a person: %+v", cookie)
	}
	for _, p := range []string{galleryPage, shop} {
		if w := serve(l, http.MethodGet, p, emma); w.Code != http.StatusOK {
			t.Errorf("%s: %d", p, w.Code)
		}
	}
	if _, cookie := cookieOf(t, postForm(l, gallerySignIn, url.Values{"person": {"Emma"}, "password": {password}}, nil)); cookie.MaxAge != 0 {
		t.Errorf("a browser that does not keep the sign-in: %+v", cookie)
	}

	guest, cookie := cookieOf(t, postForm(l, gallerySignIn, url.Values{"guest": {"1"}, "keep": {"1"}, "password": {in.appPassword(gallery.ArtifactID)}}, nil))
	if cookie.Name != guestCookie || cookie.Path != "/apps/gallery/" || !cookie.HttpOnly || !cookie.Secure {
		t.Fatalf("the cookie of a guest: %+v", cookie)
	}
	if w := serve(l, http.MethodGet, galleryPage, guest); w.Code != http.StatusOK {
		t.Errorf("a guest: %d", w.Code)
	}
	if w := serve(l, http.MethodGet, shop, guest); w.Code != http.StatusNotFound {
		t.Errorf("a guest on another app: %d", w.Code)
	}

	// Emma is not on the list of the gallery now.
	if err := s.apps.SetOpenTo(context.Background(), gallery.ArtifactID, OpenTo{People: []string{}}); err != nil {
		t.Fatal(err)
	}
	for p, want := range map[string]int{galleryPage: http.StatusNotFound, gallerySignIn: http.StatusOK, shop: http.StatusOK} {
		if w := serve(l, http.MethodGet, p, emma); w.Code != want {
			t.Errorf("%s of a person not listed: %d, want %d", p, w.Code, want)
		}
	}
	before, err := in.sign.State(context.Background(), "Emma")
	if err != nil {
		t.Fatal(err)
	}
	w := postForm(l, gallerySignIn, form, nil)
	if w.Code != http.StatusForbidden || !strings.Contains(w.Body.String(), "Emma cannot open this app. Ask Ana for access.") || w.Header().Get("Set-Cookie") != "" {
		t.Fatalf("a correct password with no access: %d %s", w.Code, w.Body)
	}
	after, err := in.sign.State(context.Background(), "Emma")
	if err != nil || len(after.Browsers) != len(before.Browsers) {
		t.Fatalf("browsers %d, then %d %v", len(before.Browsers), len(after.Browsers), err)
	}
	if w := serve(l, http.MethodGet, galleryPage, in.person("Ana")); w.Code != http.StatusOK {
		t.Errorf("an admin: %d", w.Code)
	}
}

// A service gets no sign-in cookie and no header of the private network, and it cannot set a sign-in cookie.
func TestProxySignInCookies(t *testing.T) {
	l, _, _, in := signInRig(t)
	seen := make(chan http.Header, 1)
	backend := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		seen <- r.Header.Clone()
		for _, c := range []string{personCookie + "=x; Path=/", " =" + guestCookie + "=y", guestCookie + " =y", "theme=light"} {
			w.Header().Add("Set-Cookie", c)
		}
	}))
	t.Cleanup(backend.Close)
	l.SetBackends(&fakeBackends{addr: backend.Listener.Addr().String()})
	header := in.person("Emma")
	header.Add("Cookie", "theme=dark; "+guestCookie+"=other")
	for _, h := range []string{"Tailscale-User-Login", "Tailscale-User-Name", "Tailscale-User-Profile-Pic"} {
		header.Set(h, "forged")
	}
	for name, call := range map[string]func() *httptest.ResponseRecorder{
		"the network":  func() *httptest.ResponseRecorder { return serve(l, http.MethodGet, galleryPage+"api/x", header) },
		"this machine": func() *httptest.ResponseRecorder { return serve(l, http.MethodGet, "/apps/gallery/api/x", header) },
		"a phone": func() *httptest.ResponseRecorder {
			return relayRequest(l, http.MethodGet, "/_relay/apps/gallery/api/x", "Emma", mobile.ScopeFull, header)
		},
	} {
		w := call()
		if w.Code != http.StatusOK || !slices.Equal(w.Header().Values("Set-Cookie"), []string{"theme=light"}) {
			t.Fatalf("%s: %d %v", name, w.Code, w.Header())
		}
		got := <-seen
		if !slices.Equal(got.Values("Cookie"), []string{"theme=dark"}) {
			t.Errorf("%s: the cookies of the service: %v", name, got.Values("Cookie"))
		}
		for h := range got {
			if strings.HasPrefix(h, "Tailscale-") {
				t.Errorf("%s: the service got %s", name, h)
			}
		}
	}
}

func TestProxyGuestReadOnly(t *testing.T) {
	l, _, gallery, in := signInRig(t)
	backend := newFakeBackend(t, http.StatusTeapot)
	l.SetBackends(&fakeBackends{addr: backend.Listener.Addr().String()})
	guest, _ := in.guest(gallery.ArtifactID, in.appPassword(gallery.ArtifactID))
	socket := guest.Clone()
	socket.Set("Upgrade", "websocket")
	for _, c := range []struct {
		name, method string
		header       http.Header
		status       int
	}{
		{"a change", http.MethodPost, guest, http.StatusForbidden},
		{"a delete", http.MethodDelete, guest, http.StatusForbidden},
		{"a socket", http.MethodGet, socket, http.StatusForbidden},
		{"a read", http.MethodGet, guest, http.StatusTeapot},
	} {
		w := serve(l, c.method, galleryPage+"api/x", c.header)
		if w.Code != c.status || (c.status == http.StatusForbidden && errorCode(w) != "read_only") {
			t.Errorf("%s: %d %s", c.name, w.Code, w.Body)
		}
	}
	if seen := backend.requests(); len(seen) != 1 {
		t.Errorf("the service got %d requests", len(seen))
	}
}

// A sign-out closes the service socket, the live socket and the chat stream of the browser.
func TestEndViews(t *testing.T) {
	signOut := func(t *testing.T, l *Listener, app string, header http.Header) {
		t.Helper()
		if w := postForm(l, tailnetMark+app+"/"+signOutRoute, nil, header); w.Code != http.StatusSeeOther {
			t.Fatalf("sign out: %d %s", w.Code, w.Body)
		}
	}
	t.Run("service socket", func(t *testing.T) {
		l, _, _, in := signInRig(t)
		upgrader := websocket.Upgrader{CheckOrigin: func(*http.Request) bool { return true }}
		backend := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			c, err := upgrader.Upgrade(w, r, nil)
			if err != nil {
				return
			}
			defer c.Close()
			_ = c.WriteMessage(websocket.TextMessage, []byte("hello"))
			_, _, _ = c.ReadMessage() // until the listener closes the connection
		}))
		t.Cleanup(backend.Close)
		l.SetBackends(&fakeBackends{addr: backend.Listener.Addr().String()})
		front := httptest.NewServer(l)
		t.Cleanup(front.Close)
		header := in.person("Emma")
		dial := header.Clone()
		dial.Set("Host", nodeName)
		dialer := websocket.Dialer{HandshakeTimeout: waittest.D(waittest.Default)}
		c, res, err := dialer.Dial("ws://"+front.Listener.Addr().String()+galleryPage+"api/ws", dial)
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
		signOut(t, l, "gallery", header)
		var timeout interface{ Timeout() bool }
		if _, _, err := c.ReadMessage(); err == nil || (errors.As(err, &timeout) && timeout.Timeout()) {
			t.Fatalf("the socket stays open: %v", err)
		}
	})
	t.Run("live socket", func(t *testing.T) {
		var in *signIns
		r := newLiveRig(t, AccessPrivateNetwork, func(l *Listener) { in = withSignIn(t, l, viewerPeople) })
		header := in.person("Emma")
		dial := header.Clone()
		dial.Set("Host", nodeName)
		c, status := r.dial(tailnetMark+"notes/_trebi/live", dial)
		if c == nil {
			t.Fatal(status)
		}
		r.frame(c)
		signOut(t, r.l, "notes", header)
		r.closed(c, core.ClosePolicy)
	})
	t.Run("chat stream", func(t *testing.T) {
		r := newChatRig(t, map[string]any{"network": true}, ChatOptions{})
		files := chatFiles(t, map[string]any{"network": true})
		files["trebi.json"] = strings.Replace(files["trebi.json"], `"kind":"app"`, `"kind":"app","access":"private_network"`, 1)
		if _, err := saveAs(r.appServices, r.ws, "pantry", files, userOrigin); err != nil {
			t.Fatal(err)
		}
		f := newFakeTailscale(t)
		f.answer(t, "node.json", nodeStatus)
		l := NewListener(r.apps, r.art, ListenerOptions{Approvals: openApprovals{}, Tailnet: NewTailnet(f.dir)})
		l.SetChat(r.chats)
		addr, err := l.ListenAndServe("127.0.0.1:0")
		if err != nil {
			t.Fatal(err)
		}
		t.Cleanup(func() { _ = l.Shutdown(context.Background()) })
		in := withSignIn(t, l, viewerPeople)
		header, viewer := in.guest(r.app, in.appPassword(r.app))
		s := openChatSSE(t, "http://"+addr+tailnetMark+"pantry/_trebi/chat?thread="+r.open(t, viewer), func(req *http.Request) {
			req.Host = nodeName
			maps.Copy(req.Header, header)
		})
		signOut(t, l, "pantry", header)
		for s.lines.Scan() {
		}
		if err := s.lines.Err(); err != nil {
			t.Fatalf("the stream stays open: %v", err)
		}
	})
}

// A phone of a person who cannot open an app gets no app and no row in the list.
func TestPhoneOpenTo(t *testing.T) {
	l, s, _ := newListener(t, ListenerOptions{Viewers: NewViewers(viewerPeople)})
	gallery := saveNetworkApp(t, s)
	if err := s.apps.SetOpenTo(context.Background(), gallery.ArtifactID, OpenTo{People: []string{}}); err != nil {
		t.Fatal(err)
	}
	a, err := s.apps.Get(context.Background(), gallery.ArtifactID)
	if err != nil {
		t.Fatal(err)
	}
	for person, listed := range map[string]bool{"Emma": false, "Ana": true} {
		want := http.StatusNotFound
		if listed {
			want = http.StatusOK
		}
		if w := relayRequest(l, http.MethodGet, "/_relay/apps/gallery/", person, mobile.ScopeFull, nil); w.Code != want {
			t.Errorf("%s: %d, want %d", person, w.Code, want)
		}
		if got, err := l.PhoneLists(context.Background(), a, tools.Actor{Person: person}); err != nil || got != listed {
			t.Errorf("%s in the list: %v %v", person, got, err)
		}
	}
}

// withSignIn gives l the people and their sign-in.
func withSignIn(t *testing.T, l *Listener, people fakePeople) *signIns {
	t.Helper()
	l.opts.Viewers = NewViewers(people)
	l.opts.SignIn = signin.New(l.apps.st, people)
	return &signIns{t: t, sign: l.opts.SignIn, apps: l.apps, cookies: map[string]string{}}
}

// signInRig is the app gallery on the private network, with the sign-in of viewerPeople.
func signInRig(t *testing.T) (*Listener, *appServices, App, *signIns) {
	t.Helper()
	l, s, _ := newListener(t, ListenerOptions{})
	gallery := saveNetworkApp(t, s)
	return l, s, gallery, withSignIn(t, l, viewerPeople)
}

// postForm posts values to target, as the form of a page does.
func postForm(l *Listener, target string, values url.Values, header http.Header) *httptest.ResponseRecorder {
	r := httptest.NewRequest(http.MethodPost, target, strings.NewReader(values.Encode()))
	r.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	maps.Copy(r.Header, header)
	setHost(r)
	w := httptest.NewRecorder()
	l.ServeHTTP(w, r)
	return w
}

// cookieOf is the headers of a browser with the cookies of the answer w.
func cookieOf(t *testing.T, w *httptest.ResponseRecorder) (http.Header, *http.Cookie) {
	t.Helper()
	got := w.Result().Cookies()
	if len(got) != 1 {
		t.Fatalf("cookies of %d %s: %v", w.Code, w.Body, got)
	}
	return http.Header{"Cookie": {got[0].Name + "=" + got[0].Value}}, got[0]
}
