package apps

import (
	"cmp"
	"context"
	"errors"
	"log/slog"
	"maps"
	"net/url"
	"slices"
	"strings"
	"sync"
	"time"

	core "github.com/trebi-ai/trebi-artifacts"

	"github.com/trebi-ai/trebi/internal/alerts"
	"github.com/trebi-ai/trebi/internal/artifacts"
	"github.com/trebi-ai/trebi/internal/audience"
	"github.com/trebi-ai/trebi/internal/mobile"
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
)

const (
	// guestQuiet is the time during which one login and app raise one item.
	guestQuiet = 24 * time.Hour
	roleGuest  = "guest"
)

// ErrNotYourApp is a phone of a person who is not in the workspace of the app.
var ErrNotYourApp = errors.New("app is not of a workspace of this person")

// Viewer is who makes a request to an app.
type Viewer struct {
	Via  Via
	Kind ViewerKind
	// Person is empty for a guest, and on a machine with no admin.
	Person string
	Role   audience.Role
	// Login and Name are the network login and its display name.
	Login, Name string
	ReadOnly    bool
}

// Admin reports whether the viewer has the admin role.
func (v Viewer) Admin() bool { return v.Role == audience.RoleAdmin }

// Actor names the viewer in the activity of an app.
func (v Viewer) Actor() string {
	switch {
	case v.Person != "":
		return v.Person
	case v.Kind == ViewerGuest:
		return strings.TrimSuffix("guest:"+v.Login, ":")
	}
	return ownerActor
}

// ID is person:<name>, guest:<login>, or "owner" on a machine with no admin.
func (v Viewer) ID() string {
	if v.Person != "" {
		return "person:" + v.Person
	}
	return v.Actor()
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
	return artifacts.AppViewer{Login: v.Login, Name: v.Name, Person: v.Person, Role: v.role(),
		Guest: v.Kind == ViewerGuest, ReadOnly: v.ReadOnly, Phone: v.Via == ViaPhone}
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

// peopleReader reads the people of a workspace. *audience.Service implements it.
type peopleReader interface {
	People(ctx context.Context, workspaceID string) (audience.People, error)
}

// noticeRaiser makes an Inbox item. *alerts.Service implements it.
type noticeRaiser interface {
	Raise(ctx context.Context, opts alerts.RaiseOpts) (string, error)
}

// Viewers maps each request of an app to a viewer.
type Viewers struct {
	people peopleReader
	raiser noticeRaiser
	now    func() time.Time
	log    *slog.Logger

	mu   sync.Mutex
	seen map[string]time.Time // the last item of a login and app
}

// NewViewers makes the viewers. With no people, each network login is a guest.
func NewViewers(people peopleReader, raiser noticeRaiser) *Viewers {
	return &Viewers{people: people, raiser: raiser, now: time.Now, seen: map[string]time.Time{},
		log: slog.Default().With("source", "apps")}
}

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

// Network is the viewer of the private network. An unknown login is a guest, and the admins learn of it.
func (v *Viewers) Network(ctx context.Context, a App, login, name string) (Viewer, error) {
	people, err := v.peopleOf(ctx, a)
	if err != nil {
		return Viewer{}, err
	}
	out := Viewer{Via: ViaNetwork, Kind: ViewerPerson, Login: login, Name: name}
	if p, ok := people.ByLogin(login); ok {
		out.Person, out.Role = p.Name, p.Role
		return out, nil
	}
	out.Kind, out.ReadOnly = ViewerGuest, true
	v.raiseGuest(ctx, a, login)
	return out, nil
}

// Phone is the viewer of a paired phone. Errors: ErrNotYourApp, the people read error.
func (v *Viewers) Phone(ctx context.Context, a App, actor tools.Actor) (Viewer, error) {
	people, err := v.peopleOf(ctx, a)
	if err != nil {
		return Viewer{}, err
	}
	p, ok := people.Lookup(actor.Person)
	if !ok {
		return Viewer{}, ErrNotYourApp
	}
	return Viewer{Via: ViaPhone, Kind: ViewerPerson, Person: p.Name, Role: p.Role,
		ReadOnly: !slices.Contains(actor.Scopes, mobile.ScopeFull)}, nil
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
	if login, ok := strings.CutPrefix(c.Viewer, core.NetworkViewer("")); ok {
		return v.Network(ctx, a, login, "")
	}
	if name, ok := strings.CutPrefix(c.Viewer, "person:"); ok {
		return v.Phone(ctx, a, tools.Actor{Person: name})
	}
	return Viewer{Via: ViaNetwork, Kind: ViewerGuest, Login: strings.TrimPrefix(c.Viewer, "guest:"), ReadOnly: true}, nil
}

// raiseGuest asks the admins to link a login, once a day for each app. A failure does not fail the request.
func (v *Viewers) raiseGuest(ctx context.Context, a App, login string) {
	if v.raiser == nil {
		return
	}
	login = strings.ToLower(login)
	subject := approvalSubject + a.ArtifactID + "/guest/" + login
	now := v.now()
	v.mu.Lock()
	maps.DeleteFunc(v.seen, func(_ string, t time.Time) bool { return now.Sub(t) >= guestQuiet })
	_, quiet := v.seen[subject]
	if !quiet {
		v.seen[subject] = now
	}
	v.mu.Unlock()
	if quiet {
		return
	}
	_, err := v.raiser.Raise(context.WithoutCancel(ctx), alerts.RaiseOpts{
		Kind: alerts.KindAppGuest, Subject: subject, WorkspaceID: a.Workspace,
		Title: login + " opened " + cmp.Or(a.Manifest.Title, a.Name),
		Body:  "Link this login to a person?",
		Actions: []alerts.InboxAction{{Kind: alerts.ActionReview,
			Route: "/settings/workspaces/" + url.PathEscape(a.Workspace), Label: "Open"}},
	})
	if err != nil {
		v.mu.Lock()
		delete(v.seen, subject)
		v.mu.Unlock()
		v.log.WarnContext(ctx, "app guest item", "artifact_id", a.ArtifactID, "err", err)
	}
}
