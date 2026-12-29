package apps

import (
	"context"
	"errors"
	"testing"
	"time"

	"github.com/trebi-ai/trebi/internal/alerts"
	"github.com/trebi-ai/trebi/internal/audience"
	"github.com/trebi-ai/trebi/internal/mobile"
	"github.com/trebi-ai/trebi/internal/signin"
	"github.com/trebi-ai/trebi/internal/tools"
)

// fakePeople gives the same persons for the workspace ws1, and none for another one.
type fakePeople []audience.Person

func (f fakePeople) People(_ context.Context, ws string) (audience.People, error) {
	if ws != "ws1" {
		f = nil
	}
	return audience.NewPeople(f, nil), nil
}

func (f fakePeople) PersonKnown(_ context.Context, name string) (bool, error) {
	_, ok := audience.NewPeople(f, nil).Lookup(name)
	return ok, nil
}

type fakeRaiser struct {
	raised []alerts.RaiseOpts
	closed []string
}

func (f *fakeRaiser) ResolveSubject(_ context.Context, subject, _ string) error {
	f.closed = append(f.closed, subject)
	return nil
}

func (f *fakeRaiser) Raise(_ context.Context, o alerts.RaiseOpts) (string, error) {
	f.raised = append(f.raised, o)
	return "", nil
}

var viewerPeople = fakePeople{
	{Name: "Emma", IDs: []string{"emma@example.com"}, Role: audience.RoleMember},
	{Name: "Ana", IDs: []string{"tailscale:ana@example.com"}, Role: audience.RoleAdmin},
}

var viewerApp = App{ArtifactID: "art_1", Name: "notes", Workspace: "ws1", OpenTo: OpenTo{Everyone: true}}

func TestLocalViewerIsMainAdmin(t *testing.T) {
	t.Parallel()
	got, err := NewViewers(viewerPeople).Local(context.Background(), viewerApp)
	wantViewer(t, got, err, Viewer{Via: ViaLocal, Kind: ViewerPerson, Person: "Ana", Role: audience.RoleAdmin})
}

func TestLocalViewerNoAdmin(t *testing.T) {
	t.Parallel()
	got, err := NewViewers(viewerPeople).Local(context.Background(), App{Workspace: "ws2"})
	wantViewer(t, got, err, Viewer{Via: ViaLocal, Kind: ViewerPerson, Role: audience.RoleAdmin})
	if !got.Admin() || got.Actor() != ownerActor {
		t.Fatalf("the machine: %+v", got)
	}
}

// A session of a person gives the person with the live role. A session of a guest opens its own app, and only reads.
func TestNetworkViewerSessions(t *testing.T) {
	t.Parallel()
	v := NewViewers(viewerPeople)
	end := time.Date(2026, 1, 1, 0, 0, 0, 0, time.UTC)
	got, err := v.Network(context.Background(), viewerApp, signin.Session{ID: "ses_1", Person: "emma", ExpiresAt: end})
	wantViewer(t, got, err, Viewer{Via: ViaNetwork, Kind: ViewerPerson, Person: "Emma", Role: audience.RoleMember, until: end})
	guest := signin.Session{ID: "ses_2", ArtifactID: viewerApp.ArtifactID, ExpiresAt: end}
	got, err = v.Network(context.Background(), viewerApp, guest)
	wantViewer(t, got, err, Viewer{Via: ViaNetwork, Kind: ViewerGuest, GuestID: "ses_2", ReadOnly: true, until: end})
	if got.ID() != "guest:ses_2" || got.Actor() != roleGuest || got.Admin() {
		t.Fatalf("the guest: %+v", got)
	}
	for name, sess := range map[string]signin.Session{"a guest of another app": {ID: "ses_3", ArtifactID: "art_2"}, "no person of the workspace": {Person: "sam"}} {
		if _, err := v.Network(context.Background(), viewerApp, sess); !errors.Is(err, ErrNotYourApp) {
			t.Errorf("%s: %v", name, err)
		}
	}
}

func TestPhoneViewerOtherWorkspace(t *testing.T) {
	t.Parallel()
	v := NewViewers(viewerPeople)
	for _, c := range []struct {
		app    App
		person string
	}{{App{Workspace: "ws2"}, "Emma"}, {viewerApp, "Sam"}, {viewerApp, ""}} {
		if _, err := v.Phone(context.Background(), c.app, tools.Actor{Person: c.person}); !errors.Is(err, ErrNotYourApp) {
			t.Errorf("%s of %s: %v", c.person, c.app.Workspace, err)
		}
	}
}

func TestPhoneViewerReadScope(t *testing.T) {
	t.Parallel()
	v := NewViewers(viewerPeople)
	for _, scope := range []string{mobile.ScopeRead, mobile.ScopeFull} {
		got, err := v.Phone(context.Background(), viewerApp, tools.Actor{Person: "emma", Scopes: []string{scope}})
		wantViewer(t, got, err, Viewer{Via: ViaPhone, Kind: ViewerPerson, Person: "Emma", Role: audience.RoleMember, ReadOnly: scope == mobile.ScopeRead})
		if av := got.page(); !av.Network() || av.ID != "person:Emma" {
			t.Fatalf("a phone on the page bridge is not the owner: %+v", av)
		}
	}
}

type waitingApprovals struct{}

func (waitingApprovals) Check(context.Context, string, Needs) error { return ErrNeedsApproval }

func TestPhoneListsWaitingApp(t *testing.T) {
	t.Parallel()
	l := NewListener(nil, nil, ListenerOptions{Viewers: NewViewers(viewerPeople), Approvals: waitingApprovals{}})
	app := viewerApp
	app.Manifest.Access = AccessPrivateNetwork
	emma := tools.Actor{Person: "Emma"}
	listed, err := l.PhoneLists(context.Background(), app, emma)
	sees, err2 := l.PhoneSees(context.Background(), app, emma)
	if err != nil || err2 != nil || !listed || sees {
		t.Fatalf("listed %v %v, sees %v %v", listed, err, sees, err2)
	}
}

func wantViewer(t *testing.T, got Viewer, err error, want Viewer) {
	t.Helper()
	if err != nil || got != want {
		t.Fatalf("viewer: %+v %v, want %+v", got, err, want)
	}
}
