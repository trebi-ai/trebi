package apps

import (
	"context"
	"errors"
	"net/http"
	"net/url"
	"slices"
	"strings"
	"time"

	core "github.com/trebi-ai/trebi-artifacts"

	"github.com/trebi-ai/trebi/internal/alerts"
	"github.com/trebi-ai/trebi/internal/artifacts"
	"github.com/trebi-ai/trebi/internal/audience"
	"github.com/trebi-ai/trebi/internal/mobile"
	"github.com/trebi-ai/trebi/internal/signin"
	"github.com/trebi-ai/trebi/internal/tools"
)

// Via is how a viewer reaches an app.
type Via string

// The ways to an app.
const (
	ViaLocal   Via = "local"
	ViaNetwork Via = "network"
	ViaPhone   Via = "phone"
)

// ViewerKind says whether Trebi knows the viewer.
type ViewerKind string

// The kinds of a viewer.
const (
	ViewerPerson ViewerKind = "person"
	ViewerGuest  ViewerKind = "guest"
	// ViewerNone is a browser of the private network with no session.
	ViewerNone ViewerKind = "none"
)

const roleGuest = "guest"

// ErrNotYourApp is a person who cannot open the app.
var ErrNotYourApp = errors.New("this person cannot open the app")

// Viewer is who makes a request to an app.
type Viewer struct {
	Via  Via
	Kind ViewerKind
	// Person is empty for a guest, and on a machine with no admin.
	Person string
	Role   audience.Role
	// GuestID is the id of the session of a guest.
	GuestID  string
	ReadOnly bool
	// until is the end of the session of a browser, or zero.
	until time.Time
}

// Admin reports whether the viewer has the admin role.
func (v Viewer) Admin() bool { return v.Role == audience.RoleAdmin }

// Actor names the viewer in the activity of an app.
func (v Viewer) Actor() string {
	switch {
	case v.Person != "":
		return v.Person
	case v.Kind == ViewerGuest:
		return roleGuest
	}
	return ownerActor
}

// ID is person:<name>, guest:<session id>, or "owner" on a machine with no admin.
func (v Viewer) ID() string {
	switch {
	case v.Person != "":
		return "person:" + v.Person
	case v.Kind == ViewerGuest:
		return strings.TrimSuffix("guest:"+v.GuestID, ":")
	}
	return ownerActor
}

// remote reports whether the request came from another machine or a phone.
func (v Viewer) remote() bool { return v.Via != ViaLocal }

// role is the role that a page and a service read.
func (v Viewer) role() string {
	if v.Kind == ViewerGuest {
		return roleGuest
	}
	return string(v.Role)
}

// page is the viewer as the page bridge knows it.
func (v Viewer) page() artifacts.AppViewer {
	out := artifacts.AppViewer{Person: v.Person, Role: v.role(), Guest: v.Kind == ViewerGuest, ReadOnly: v.ReadOnly, Remote: v.remote()}
	if out.Remote {
		out.ID = v.ID()
	}
	return out
}

// headers are the headers that name the viewer to a service.
func (v Viewer) headers() map[string]string {
	return map[string]string{
		personHeader: url.PathEscape(v.Person),
		roleHeader:   v.role(),
		viewerHeader: url.PathEscape(v.ID()),
		viaHeader:    string(v.Via),
	}
}

// bound ends the context of the request of a remote viewer when end ends, and at the end of the session.
func (v Viewer) bound(end context.Context, r *http.Request) (*http.Request, context.CancelFunc) {
	if !v.remote() {
		return r, func() {}
	}
	ctx, cancel := context.WithCancel(r.Context())
	if !v.until.IsZero() {
		cancel()
		ctx, cancel = context.WithDeadline(r.Context(), v.until)
	}
	stop := context.AfterFunc(end, cancel)
	return r.WithContext(ctx), func() { stop(); cancel() }
}

// peopleReader reads the people of a workspace. *audience.Service implements it.
type peopleReader interface {
	People(ctx context.Context, workspaceID string) (audience.People, error)
}

// noticeRaiser makes and closes an Inbox item. *alerts.Service implements it.
type noticeRaiser interface {
	Raise(ctx context.Context, opts alerts.RaiseOpts) (string, error)
	ResolveSubject(ctx context.Context, subject, reason string) error
}

// Viewers maps each request of an app to a viewer.
type Viewers struct {
	people peopleReader
}

// NewViewers makes the viewers. With no people, a workspace has no person.
func NewViewers(people peopleReader) *Viewers { return &Viewers{people: people} }

// Local is the viewer on this machine: the first admin of the workspace of a.
func (v *Viewers) Local(ctx context.Context, a App) (Viewer, error) {
	people, err := v.peopleOf(ctx, a)
	if err != nil {
		return Viewer{}, err
	}
	out := Viewer{Via: ViaLocal, Kind: ViewerPerson, Role: audience.RoleAdmin}
	if admins := people.AdminNames(); len(admins) > 0 {
		out.Person = admins[0]
	}
	return out, nil
}

// Network is the viewer of a signed-in browser of the private network. The
// session of a person gives the person of the workspace, with the live role.
// The session of a guest gives a read-only guest of its own app. Errors:
// ErrNotYourApp, the people read error.
func (v *Viewers) Network(ctx context.Context, a App, sess signin.Session) (Viewer, error) {
	if sess.Person == "" {
		if sess.ArtifactID != a.ArtifactID {
			return Viewer{}, ErrNotYourApp
		}
		return Viewer{Via: ViaNetwork, Kind: ViewerGuest, GuestID: sess.ID, ReadOnly: true, until: sess.ExpiresAt}, nil
	}
	p, err := v.person(ctx, a, sess.Person)
	if err != nil {
		return Viewer{}, err
	}
	return Viewer{Via: ViaNetwork, Kind: ViewerPerson, Person: p.Name, Role: p.Role, until: sess.ExpiresAt}, nil
}

// Phone is the viewer of a paired phone. Errors: ErrNotYourApp, the people read error.
func (v *Viewers) Phone(ctx context.Context, a App, actor tools.Actor) (Viewer, error) {
	p, err := v.person(ctx, a, actor.Person)
	if err != nil {
		return Viewer{}, err
	}
	return Viewer{Via: ViaPhone, Kind: ViewerPerson, Person: p.Name, Role: p.Role,
		ReadOnly: !slices.Contains(actor.Scopes, mobile.ScopeFull)}, nil
}

// person is name in the workspace of a, when this person can open a.
func (v *Viewers) person(ctx context.Context, a App, name string) (audience.Person, error) {
	people, err := v.peopleOf(ctx, a)
	if err != nil {
		return audience.Person{}, err
	}
	p, ok := people.Lookup(name)
	if !ok || !a.OpensFor(p) {
		return audience.Person{}, ErrNotYourApp
	}
	return p, nil
}

func (v *Viewers) peopleOf(ctx context.Context, a App) (audience.People, error) {
	if v.people == nil {
		return audience.People{}, nil
	}
	return v.people.People(ctx, a.Workspace)
}

// caller is the viewer that the service of a sees for a call of an operation. A run, the assistant, and the CLI act for this machine and name no person.
func (v *Viewers) caller(ctx context.Context, a App, c Caller) (Viewer, error) {
	if c.Name != "" {
		return v.Phone(ctx, a, tools.Actor{Person: c.Name})
	}
	if !c.remote() {
		if c.Chat {
			return v.Local(ctx, a)
		}
		return Viewer{Via: ViaLocal, Kind: ViewerPerson, Role: audience.RoleAdmin}, nil
	}
	id := strings.TrimPrefix(c.Viewer, core.NetworkViewer(""))
	if name, ok := strings.CutPrefix(id, "person:"); ok {
		return v.Phone(ctx, a, tools.Actor{Person: name})
	}
	return Viewer{Via: ViaNetwork, Kind: ViewerGuest, GuestID: strings.TrimPrefix(id, "guest:"), ReadOnly: true}, nil
}
