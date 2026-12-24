package apps

import (
	"bytes"
	"cmp"
	"context"
	_ "embed" // the sign-in page
	"errors"
	"fmt"
	"html/template"
	"mime"
	"net/http"
	"net/url"
	"slices"
	"strconv"
	"strings"
	"time"
	"unicode"

	"github.com/trebi-ai/trebi/internal/artifacts"
	"github.com/trebi-ai/trebi/internal/signin"
)

const (
	// The cookies of a signed-in browser. The cookie of a person goes to each app, and the cookie of a guest to one app.
	personCookie = "trebi_session"
	guestCookie  = "trebi_guest"

	// The routes of the sign-in under _trebi/.
	signInFile   = "sign-in"
	signOutFile  = "sign-out"
	signInRoute  = trebiFolder + signInFile
	signOutRoute = trebiFolder + signOutFile

	maxSignInForm = 16 << 10

	wrongPasswordText = "This password is not correct."
	tooManyTriesText  = "Too many tries. Try again in a few minutes."
)

//go:embed signin.html
var signInHTML string

var signInTemplate = template.Must(template.New("sign-in").Parse(signInHTML)) //nolint:gochecknoglobals // parsed once, never mutated

// signInPage is one answer of the sign-in page of an app.
type signInPage struct {
	App, Base, Next, Person, SignedIn, Problem string
	People                                     []string
	Guests                                     bool // the app has an app password
	Guest                                      bool // the answer is for the app password
	Forget                                     bool // the person does not keep the sign-in
	Denied                                     bool // the person of a correct password cannot open the app
}

func (p signInPage) render() ([]byte, error) {
	var out bytes.Buffer
	err := signInTemplate.Execute(&out, p)
	return out.Bytes(), err
}

// writeSignIn answers with the sign-in page of a. page holds the state of this answer.
func (l *Listener) writeSignIn(w http.ResponseWriter, r *http.Request, a App, status int, page signInPage) {
	page.App, page.Base = cmp.Or(a.Manifest.Title, a.Name), appBase(a.Name)
	page.Next = nextPage(page.Base, page.Next)
	page.Guests = a.guest.Hash != ""
	people, err := l.opts.Viewers.peopleOf(r.Context(), a)
	if err == nil && l.opts.SignIn != nil {
		var names []string
		for _, p := range people.Persons() {
			if a.OpensFor(p) {
				names = append(names, p.Name)
			}
		}
		page.People, err = l.opts.SignIn.WithPassword(r.Context(), names)
	}
	var body []byte
	if err == nil {
		body, err = page.render()
	}
	if err != nil {
		l.writeError(w, http.StatusInternalServerError, "internal", err.Error())
		return
	}
	h := w.Header()
	h.Set("Content-Security-Policy", pageCSP(l.uiOrigins(r.Context())))
	h.Set("X-Content-Type-Options", "nosniff")
	h.Set("Cache-Control", "no-store")
	h.Set("Content-Type", "text/html; charset=utf-8")
	w.WriteHeader(status)
	_, _ = w.Write(body) // the client went away
}

// serveSignIn shows the sign-in of a to a browser of the private network, and takes its form.
func (l *Listener) serveSignIn(w http.ResponseWriter, r *http.Request, a App, v Viewer) {
	if r.Method != http.MethodGet && r.Method != http.MethodHead {
		l.takeSignIn(w, r, a, v)
		return
	}
	page := signInPage{Next: r.URL.Query().Get("next")}
	sess, ok, err := l.session(r, personCookie)
	if err == nil && ok {
		page.SignedIn, err = l.personName(r.Context(), a, sess.Person)
	}
	if err != nil {
		l.writeError(w, http.StatusInternalServerError, "internal", err.Error())
		return
	}
	if !ok && v.Kind == ViewerGuest {
		page.SignedIn = "a guest"
	}
	l.writeSignIn(w, r, a, http.StatusOK, page)
}

// takeSignIn checks the password of the form, and gives the browser its cookie.
func (l *Listener) takeSignIn(w http.ResponseWriter, r *http.Request, a App, v Viewer) { //nolint:gocyclo // the answers of one form
	if !l.formPost(w, r, v) {
		return
	}
	ctx, base := r.Context(), appBase(a.Name)
	try := signin.Try{Client: strings.TrimSpace(r.Header.Get(loginHeader)), Person: strings.TrimSpace(r.PostFormValue("person")),
		Password: r.PostFormValue("password"), Browser: browserName(r.UserAgent()), Keep: r.PostFormValue("keep") != ""}
	page := signInPage{Next: r.PostFormValue("next"), Person: try.Person, Forget: !try.Keep}
	cookie := personCookie
	if r.PostFormValue("guest") != "" {
		try.Person, page.Person, page.Guest, cookie = "", "", true, guestCookie
		try.Guest = &signin.GuestTry{ArtifactID: a.ArtifactID, Hash: a.guest.Hash}
	}
	token, sess, err := l.opts.SignIn.SignIn(ctx, try)
	var limited *artifacts.RateLimitError
	switch {
	case errors.Is(err, signin.ErrWrongPassword):
		page.Problem = wrongPasswordText
		l.writeSignIn(w, r, a, http.StatusUnauthorized, page)
		return
	case errors.As(err, &limited):
		w.Header().Set("Retry-After", strconv.Itoa(max(1, int(limited.RetryAfter.Round(time.Second).Seconds()))))
		page.Problem = tooManyTriesText
		l.writeSignIn(w, r, a, http.StatusTooManyRequests, page)
		return
	case err != nil:
		l.writeError(w, http.StatusInternalServerError, "internal", err.Error())
		return
	}
	if _, err := l.opts.Viewers.Network(ctx, a, sess); err != nil {
		if endErr := l.opts.SignIn.EndToken(context.WithoutCancel(ctx), token); endErr != nil {
			l.log.WarnContext(ctx, "app sign-in not ended", "artifact_id", a.ArtifactID, "err", endErr)
		}
		if !errors.Is(err, ErrNotYourApp) {
			l.writeError(w, http.StatusInternalServerError, "internal", err.Error())
			return
		}
		l.writeDenied(w, r, a, sess.Person, page)
		return
	}
	// The browser gets another cookie, so its old session ends.
	ended, err := l.endSession(r, cookie)
	if err != nil {
		l.log.WarnContext(ctx, "app old sign-in not ended", "artifact_id", a.ArtifactID, "err", err)
	}
	set := signInCookie(cookie, base, token)
	if sess.Kept {
		set.MaxAge = int(sess.ExpiresAt.Sub(sess.CreatedAt).Seconds())
	}
	http.SetCookie(w, set)
	seeOther(w, nextPage(base, page.Next))
	if ended {
		l.EndViews()
	}
}

// writeDenied answers a correct password of a person who cannot open a.
func (l *Listener) writeDenied(w http.ResponseWriter, r *http.Request, a App, person string, page signInPage) {
	name, err := l.personName(r.Context(), a, person)
	people, peopleErr := l.opts.Viewers.peopleOf(r.Context(), a)
	if err := errors.Join(err, peopleErr); err != nil {
		l.writeError(w, http.StatusInternalServerError, "internal", err.Error())
		return
	}
	admins := cmp.Or(strings.Join(people.AdminNames(), " or "), "an admin")
	page.Denied, page.Problem = true, fmt.Sprintf("%s cannot open this app. Ask %s for access.", name, admins)
	l.writeSignIn(w, r, a, http.StatusForbidden, page)
}

// personName is the name of person as the workspace of a writes it, or person.
func (l *Listener) personName(ctx context.Context, a App, person string) (string, error) {
	people, err := l.opts.Viewers.peopleOf(ctx, a)
	if err != nil {
		return "", err
	}
	p, ok := people.Lookup(person)
	if !ok {
		return person, nil
	}
	return p.Name, nil
}

// serveSignOut ends the sessions of this browser and removes its cookies.
func (l *Listener) serveSignOut(w http.ResponseWriter, r *http.Request, a App, v Viewer) {
	if !l.formPost(w, r, v) {
		return
	}
	base, ended := appBase(a.Name), false
	for _, name := range []string{personCookie, guestCookie} {
		ok, err := l.endSession(r, name)
		if err != nil {
			l.writeError(w, http.StatusInternalServerError, "internal", err.Error())
			return
		}
		ended = ended || ok
		gone := signInCookie(name, base, "")
		gone.MaxAge = -1
		http.SetCookie(w, gone)
	}
	seeOther(w, base)
	if ended {
		l.EndViews()
	}
}

// formPost reports whether r is the post of a form of a page of this address. It answers when it is not.
func (l *Listener) formPost(w http.ResponseWriter, r *http.Request, v Viewer) bool {
	if r.Method != http.MethodPost {
		l.writeError(w, http.StatusMethodNotAllowed, "method_not_allowed", "use POST")
		return false
	}
	if !l.sameOrigin(r, v) {
		l.refuse(w, r, refuseOrigin, originRefused)
		return false
	}
	if ct, _, err := mime.ParseMediaType(r.Header.Get("Content-Type")); err != nil || ct != "application/x-www-form-urlencoded" {
		l.writeError(w, http.StatusUnsupportedMediaType, "unsupported_media_type", "send a form")
		return false
	}
	r.Body = http.MaxBytesReader(w, r.Body, maxSignInForm)
	if err := r.ParseForm(); err != nil {
		l.writeError(w, http.StatusBadRequest, "validation", "the form is not valid")
		return false
	}
	return true
}

// session is the session of the cookie name of r, when there is one. A request that another site makes has none, except for a navigation: see signInCookie.
func (l *Listener) session(r *http.Request, name string) (signin.Session, bool, error) {
	cookies := r.CookiesNamed(name)
	site := r.Header.Get("Sec-Fetch-Site")
	own := site == "" || site == "same-origin" || site == "none" || r.Header.Get("Sec-Fetch-Mode") == "navigate"
	if len(cookies) == 0 || !own {
		return signin.Session{}, false, nil
	}
	sess, err := l.opts.SignIn.Session(r.Context(), cookies[0].Value)
	if errors.Is(err, signin.ErrNoSession) {
		return sess, false, nil
	}
	return sess, err == nil, err
}

// endSession ends the session of the cookie name of r, and reports whether there was one.
func (l *Listener) endSession(r *http.Request, name string) (bool, error) {
	_, ok, err := l.session(r, name)
	if !ok {
		return false, err
	}
	return true, l.opts.SignIn.EndToken(context.WithoutCancel(r.Context()), r.CookiesNamed(name)[0].Value)
}

// signInCookie is the cookie name of the app at base with value. The Trebi UI
// at http://<node> shows an app of https://<node> in a frame, and a browser
// takes the two for different sites. SameSite=Lax would stop the cookie there,
// so session applies the rule of Lax, and the policy of the page limits the frame.
func signInCookie(name, base, value string) *http.Cookie {
	path := appsPrefix
	if name == guestCookie {
		path = base
	}
	return &http.Cookie{Name: name, Value: value, Path: path, HttpOnly: true, Secure: true, SameSite: http.SameSiteNoneMode}
}

// seeOther sends the browser to the address to. http.Redirect cleans the fragment as a path, so it does not serve here.
func seeOther(w http.ResponseWriter, to string) {
	w.Header().Set("Cache-Control", "no-store")
	w.Header().Set("Location", to)
	w.WriteHeader(http.StatusSeeOther)
}

// nextPage gives next when it is the address of a page under base, else base.
func nextPage(base, next string) string {
	u, err := url.Parse(next) // it refuses control characters
	if err != nil || !strings.HasPrefix(next, base) || slices.Contains(strings.Split(u.Path, "/"), "..") ||
		strings.ContainsFunc(u.Path, func(r rune) bool { return r == '\\' || unicode.IsControl(r) }) {
		return base
	}
	return u.String()
}

// browserName names the browser of a User-Agent for the list of the signed-in browsers.
func browserName(agent string) string {
	find := func(marks ...[2]string) string {
		for _, m := range marks {
			if strings.Contains(agent, m[0]) {
				return m[1]
			}
		}
		return ""
	}
	// The order matters: Edge names Chrome also, and Chrome names Safari.
	name := cmp.Or(find([2]string{"Edg", "Edge"}, [2]string{"OPR/", "Opera"}, [2]string{"Firefox/", "Firefox"}, [2]string{"FxiOS/", "Firefox"},
		[2]string{"CriOS/", "Chrome"}, [2]string{"Chrome/", "Chrome"}, [2]string{"Safari/", "Safari"}), "Web browser")
	if system := find([2]string{"iPhone", "iPhone"}, [2]string{"iPad", "iPad"}, [2]string{"Android", "Android"}, [2]string{"Windows", "Windows"},
		[2]string{"Mac OS X", "Mac"}, [2]string{"CrOS", "ChromeOS"}, [2]string{"Linux", "Linux"}); system != "" {
		name += " on " + system
	}
	return name
}

// dropSignInCookies removes the two sign-in cookies from a request to a service. Each other cookie stays.
func dropSignInCookies(h http.Header) {
	var kept []string
	for _, line := range h.Values("Cookie") {
		for part := range strings.SplitSeq(line, ";") {
			name, _, _ := strings.Cut(part, "=")
			if name = strings.TrimSpace(name); name != personCookie && name != guestCookie && name != "" {
				kept = append(kept, strings.TrimSpace(part))
			}
		}
	}
	h.Del("Cookie")
	if len(kept) > 0 {
		h.Set("Cookie", strings.Join(kept, "; "))
	}
}

// dropSignInSetCookies removes each cookie of a service that has the name of a sign-in cookie.
func dropSignInSetCookies(h http.Header) {
	lines := h.Values("Set-Cookie")
	h.Del("Set-Cookie")
	for _, line := range lines {
		// A browser sends a cookie with no name as its value alone, so a leading = does not count.
		name, _, _ := strings.Cut(strings.TrimLeft(line, " \t="), "=")
		if name = strings.TrimSpace(name); name != personCookie && name != guestCookie {
			h.Add("Set-Cookie", line)
		}
	}
}
