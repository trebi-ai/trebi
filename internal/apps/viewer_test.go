package apps

import (
	"context"
	"errors"
	"testing"
	"time"

	"github.com/trebi-ai/trebi/internal/alerts"
	"github.com/trebi-ai/trebi/internal/audience"
	"github.com/trebi-ai/trebi/internal/mobile"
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

type fakeRaiser struct{ raised []alerts.RaiseOpts }

func (f *fakeRaiser) Raise(_ context.Context, o alerts.RaiseOpts) (string, error) {
	f.raised = append(f.raised, o)
	return "", nil
}

var viewerPeople = fakePeople{
	{Name: "Emma", IDs: []string{"emma@example.com"}, Role: audience.RoleMember},
	{Name: "Ana", IDs: []string{"tailscale:ana@example.com"}, Role: audience.RoleAdmin},
}

var viewerApp = App{ArtifactID: "art_1", Name: "notes", Workspace: "ws1"}

func TestLocalViewerIsMainAdmin(t *testing.T) {
	t.Parallel()
	got, err := NewViewers(viewerPeople, nil).Local(context.Background(), viewerApp)
	wantViewer(t, got, err, Viewer{Via: ViaLocal, Kind: ViewerPerson, Person: "Ana", Role: audience.RoleAdmin})
}

func TestLocalViewerNoAdmin(t *testing.T) {
	t.Parallel()
	got, err := NewViewers(viewerPeople, nil).Local(context.Background(), App{Workspace: "ws2"})
	wantViewer(t, got, err, Viewer{Via: ViaLocal, Kind: ViewerPerson, Role: audience.RoleAdmin})
	if !got.Admin() || got.Actor() != ownerActor {
		t.Fatalf("the machine: %+v", got)
	}
}

func TestNetworkViewerKnown(t *testing.T) {
	t.Parallel()
	raiser := &fakeRaiser{}
	got, err := NewViewers(viewerPeople, raiser).Network(context.Background(), viewerApp, "Emma@Example.com", "Em")
	wantViewer(t, got, err, Viewer{Via: ViaNetwork, Kind: ViewerPerson, Person: "Emma", Role: audience.RoleMember, Login: "Emma@Example.com", Name: "Em"})
	if got.ID() != "person:Emma" || len(raiser.raised) != 0 {
		t.Fatalf("id %q, %d items", got.ID(), len(raiser.raised))
	}
}

func TestNetworkViewerGuestRaisesOnce(t *testing.T) {
	t.Parallel()
	raiser := &fakeRaiser{}
	v := NewViewers(viewerPeople, raiser)
	now := time.Date(2026, 1, 1, 0, 0, 0, 0, time.UTC)
	v.now = func() time.Time { return now }
	for i, step := range []struct {
		wait  time.Duration
		items int
	}{{0, 1}, {time.Hour, 1}, {25 * time.Hour, 2}} {
		now = now.Add(step.wait)
		got, err := v.Network(context.Background(), viewerApp, "sam@example.com", "")
		wantViewer(t, got, err, Viewer{Via: ViaNetwork, Kind: ViewerGuest, Login: "sam@example.com", ReadOnly: true})
		if len(raiser.raised) != step.items || got.ID() != "guest:sam@example.com" {
			t.Fatalf("open %d: %d items, id %q", i, len(raiser.raised), got.ID())
		}
	}
	if o := raiser.raised[0]; o.Kind != alerts.KindAppGuest || o.Subject != "app/art_1/guest/sam@example.com" || o.Title != "sam@example.com opened notes" {
		t.Fatalf("the item: %+v", o)
	}
}

func TestPhoneViewerOtherWorkspace(t *testing.T) {
	t.Parallel()
	v := NewViewers(viewerPeople, nil)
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
	v := NewViewers(viewerPeople, nil)
	for _, scope := range []string{mobile.ScopeRead, mobile.ScopeFull} {
		got, err := v.Phone(context.Background(), viewerApp, tools.Actor{Person: "emma", Scopes: []string{scope}})
		wantViewer(t, got, err, Viewer{Via: ViaPhone, Kind: ViewerPerson, Person: "Emma", Role: audience.RoleMember, ReadOnly: scope == mobile.ScopeRead})
		if av := got.page(); !av.Network() || av.ID() != "person:Emma" {
			t.Fatalf("a phone on the page bridge is not the owner: %+v", av)
		}
	}
}

type waitingApprovals struct{ openApprovals }

func (waitingApprovals) Check(context.Context, string, Needs) error { return ErrNeedsApproval }

func TestPhoneListsWaitingApp(t *testing.T) {
	t.Parallel()
	l := NewListener(nil, nil, ListenerOptions{Viewers: NewViewers(viewerPeople, nil), Approvals: waitingApprovals{}})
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
