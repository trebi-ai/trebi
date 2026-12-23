package daemon

import (
	"context"
	"errors"
	"path/filepath"
	"reflect"
	"slices"
	"testing"

	"github.com/trebi-ai/trebi/internal/audience"
	"github.com/trebi-ai/trebi/internal/config"
	"github.com/trebi-ai/trebi/internal/connectors"
	"github.com/trebi-ai/trebi/internal/connectors/manifest"
	"github.com/trebi-ai/trebi/internal/conversations"
	"github.com/trebi-ai/trebi/internal/home"
	"github.com/trebi-ai/trebi/internal/notify"
	"github.com/trebi-ai/trebi/internal/storetest"
	"github.com/trebi-ai/trebi/internal/workspaces"
)

// TestChannelProblemScope proves a notify step on a channel outside its
// scope gets the scope problem, so the step is skipped with a warning.
func TestChannelProblemScope(t *testing.T) {
	dir := t.TempDir()
	home.SetBase(dir)
	t.Setenv("TREBI_HOME", dir)
	t.Cleanup(func() { home.SetBase("") })
	st, err := storetest.OpenPath(filepath.Join(dir, "t.db"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = st.Close() })
	svc := connectors.New(st, workspaces.New(st), nil)
	m := manifest.Manifest{Schema: manifest.SchemaID, Name: "chat", Title: "chat", Description: "Test.", Version: "1.0.0",
		Events: &manifest.Events{Protocol: manifest.ProtocolConnector, Command: "true", Types: []manifest.EventType{{Type: "message"}}}, Channel: &manifest.Channel{}}
	if _, err := svc.Create(context.Background(), connectors.Connection{Type: "chat", Slug: "chat", From: connectors.FromInline,
		Manifest: &m, Scope: connectors.Scope{"ws_a"}}); err != nil {
		t.Fatal(err)
	}
	ch := connectorChannels{conn: svc}
	if got := ch.ChannelProblem("chat", "ws_b"); got != notify.ProblemScope {
		t.Fatalf("out of scope problem %q", got)
	}
	if got := ch.ChannelProblem("chat", "ws_a"); got == notify.ProblemScope {
		t.Fatalf("in scope problem %q", got)
	}
}

// TestNotifyGlobalReloadsOnChange proves Global loads config.yaml only when
// the file changes.
func TestNotifyGlobalReloadsOnChange(t *testing.T) {
	dir := t.TempDir()
	home.SetBase(dir)
	t.Setenv("TREBI_HOME", dir)
	t.Cleanup(func() { home.SetBase("") })
	cfg, err := config.Load()
	if err != nil {
		t.Fatal(err)
	}
	cfg.Notify.Route = []notify.Step{{Via: "email", To: "a@example.com"}}
	if err := cfg.Save(); err != nil {
		t.Fatal(err)
	}
	l := &notifyLayers{}
	if g := l.Global(); !g.RouteSet || len(g.Route) != 1 || g.Route[0].To != "a@example.com" {
		t.Fatalf("first load: %+v", g)
	}
	// A sentinel survives a call with no file change: Global did not load.
	l.setGlobal(&config.Config{Notify: config.NotifyConfig{Route: []notify.Step{{Via: "email", To: "sentinel@example.com"}}}})
	if g := l.Global(); len(g.Route) != 1 || g.Route[0].To != "sentinel@example.com" {
		t.Fatalf("unchanged file reloaded: %+v", g)
	}
	cfg.Notify.Route = []notify.Step{{Via: "email", To: "b@example.com"}, {Via: "email", To: "c@example.com"}}
	if err := cfg.Save(); err != nil {
		t.Fatal(err)
	}
	if g := l.Global(); len(g.Route) != 2 || g.Route[0].To != "b@example.com" {
		t.Fatalf("changed file not reloaded: %+v", g)
	}
	cfg.Notify.Alerts = notify.Levels{Inbox: []string{"usage"}, Off: []string{"pause_ended"}}
	if err := cfg.Save(); err != nil {
		t.Fatal(err)
	}
	g := l.Global()
	if !g.AlertsSet || !reflect.DeepEqual(g.Alerts.Levels, cfg.Notify.Alerts) {
		t.Fatalf("alerts not reloaded: %+v", g)
	}
}

// TestRouteEnvNamesWorkspaceAdmins proves the route env of a workspace
// carries the addresses of the admin persons of that workspace, and of no
// member.
func TestRouteEnvNamesWorkspaceAdmins(t *testing.T) {
	dir := t.TempDir()
	home.SetBase(dir)
	t.Setenv("TREBI_HOME", dir)
	t.Cleanup(func() { home.SetBase("") })
	st, err := storetest.OpenPath(filepath.Join(dir, "t.db"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = st.Close() })
	cp := New(st, Options{Shadow: true})
	ctx := context.Background()
	a, err := cp.Workspaces.AddWith(ctx, workspaces.AddOpts{Path: t.TempDir(), Name: "a", People: []audience.Person{
		{Name: "Ann", IDs: []string{"a@example.com", "x@example.com"}, Role: audience.RoleAdmin},
		{Name: "Max", IDs: []string{"max@example.com"}, Role: audience.RoleMember},
	}})
	if err != nil {
		t.Fatal(err)
	}
	b, err := cp.Workspaces.AddWith(ctx, workspaces.AddOpts{Path: t.TempDir(), Name: "b", People: []audience.Person{audience.AdminPerson("", "b@example.com")}})
	if err != nil {
		t.Fatal(err)
	}
	env, err := cp.RouteEnvFor(ctx, b.ID)
	if err != nil || !slices.Equal(env.Admins, []string{"b@example.com"}) {
		t.Errorf("route env admins %v %v", env.Admins, err)
	}
	env, err = cp.RouteEnvFor(ctx, a.ID)
	if err != nil || !slices.Equal(env.Admins, []string{"a@example.com", "x@example.com"}) {
		t.Errorf("route env admins of a %v %v", env.Admins, err)
	}
}

// peopleStub is the people of each workspace: the admin Fritz and the
// member Emma, each on one chat.
type peopleStub struct{}

func (peopleStub) PeopleOf(context.Context, string) ([]audience.Person, error) {
	return []audience.Person{
		{Name: "Fritz", IDs: []string{"whatsapp:11@lid"}, Role: audience.RoleAdmin},
		{Name: "Emma", IDs: []string{"whatsapp:22@lid"}},
	}, nil
}

// TestPeopleSourceThreadFirst: the people of a thread come from the list
// that the thread is shared with. With no list, or with no conversation,
// they are the people in the place now.
func TestPeopleSourceThreadFirst(t *testing.T) {
	ctx := context.Background()
	st, err := storetest.OpenPath(filepath.Join(t.TempDir(), "t.db"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = st.Close() })
	aud := audience.New(st, peopleStub{}, nil)
	room := audience.Place{Instance: "con_wa", Room: "g1"}
	if _, err := aud.Stamp(ctx, room, []audience.Member{audience.ChannelMember("whatsapp", "11@lid")}); err != nil {
		t.Fatal(err)
	}
	calls := 0
	threads := func(_ context.Context, conversation string) ([]string, error) {
		calls++
		return map[string][]string{"conv_shared": {"Emma", "Leo"}}[conversation], nil
	}
	for _, tc := range []struct {
		name         string
		threads      func(context.Context, string) ([]string, error)
		conversation string
		want         []string
		threadCalls  int
	}{
		{"no threads func gives the member set", nil, "conv_shared", []string{"Fritz"}, 0},
		{"a thread with no share list gives the member set", threads, "conv_other", []string{"Fritz"}, 1},
		{"a share list gives that list", threads, "conv_shared", []string{"Emma", "Leo"}, 1},
		{"an empty conversation gives the member set", threads, "", []string{"Fritz"}, 0},
	} {
		before := calls
		got, err := peopleSource{aud: aud, threads: tc.threads}.PlacePeople(ctx, "ws", room, tc.conversation)
		if err != nil || !slices.Equal(got, tc.want) || calls-before != tc.threadCalls {
			t.Errorf("%s: people %v, %v, thread calls %d; want %v and %d", tc.name, got, err, calls-before, tc.want, tc.threadCalls)
		}
	}
	// A threads func that fails, or a place with no audience, gives its error.
	failing := func(context.Context, string) ([]string, error) { return nil, errors.New("store is closed") }
	if _, err := (peopleSource{aud: aud, threads: failing}).PlacePeople(ctx, "ws", room, "conv_shared"); err == nil {
		t.Error("a threads func that fails must give its error")
	}
	if _, err := (peopleSource{aud: aud}).PlacePeople(ctx, "ws", audience.Place{Instance: "con_wa", Room: "none"}, ""); !errors.Is(err, audience.ErrNotFound) {
		t.Errorf("a place with no audience: %v, want ErrNotFound", err)
	}
}

// TestPlacePeopleUsesThreadPeople: a shared thread gives its people, its
// sharer, and its starter. A thread that is not shared gives the member set of
// the place.
func TestPlacePeopleUsesThreadPeople(t *testing.T) {
	ctx := context.Background()
	st, err := storetest.OpenPath(filepath.Join(t.TempDir(), "t.db"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = st.Close() })
	ws := workspaces.New(st)
	w, err := ws.AddWith(ctx, workspaces.AddOpts{Path: t.TempDir(), Name: "home", People: []audience.Person{
		{Name: "Fritz", IDs: []string{"fritz@x.io"}, Role: audience.RoleAdmin}, {Name: "Emma", IDs: []string{"emma@x.io"}},
		{Name: "Leo", IDs: []string{"leo@x.io"}},
	}})
	if err != nil {
		t.Fatal(err)
	}
	aud := audience.New(st, peopleStub{}, nil)
	room := audience.Place{Instance: "con_wa", Room: "g1"}
	if _, err := aud.Stamp(ctx, room, []audience.Member{audience.ChannelMember("whatsapp", "11@lid")}); err != nil {
		t.Fatal(err)
	}
	conv := conversations.New(st).WithWorkspaces(ws)
	c, err := conv.Create(ctx, conversations.CreateOpts{
		Workspace: w.ID, OriginChannel: "ui", Key: conversations.PersonKeyPrefix("Leo") + "1",
	})
	if err != nil {
		t.Fatal(err)
	}
	source := peopleSource{ws: ws, aud: aud, threads: conv.Recipients}
	for _, step := range []struct {
		add, want []string
	}{{want: []string{"Fritz"}}, {add: []string{"Emma"}, want: []string{"Emma", "Fritz", "Leo"}}} {
		if err := conv.SetPeople(ctx, c.ID, step.add, nil, "Fritz"); err != nil {
			t.Fatal(err)
		}
		got, err := source.PlacePeople(ctx, w.ID, room, c.ID)
		if err != nil || !slices.Equal(got, step.want) {
			t.Errorf("shared with %v: people %v %v, want %v", step.add, got, err, step.want)
		}
	}
}

// TestPeopleSourcePersonsOfEachWorkspace: an empty workspace lists the
// people of each live workspace, in the order of LiveIDs. A set workspace
// lists only its own people.
func TestPeopleSourcePersonsOfEachWorkspace(t *testing.T) {
	ctx := context.Background()
	st, err := storetest.OpenPath(filepath.Join(t.TempDir(), "t.db"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = st.Close() })
	ws := workspaces.New(st)
	add := func(name, admin string) *workspaces.Workspace {
		t.Helper()
		w, err := ws.AddWith(ctx, workspaces.AddOpts{Path: t.TempDir(), Name: name,
			People: []audience.Person{{Name: admin, IDs: []string{admin + "@x.io"}, Role: audience.RoleAdmin}, {Name: "Emma", IDs: []string{"emma@x.io"}}}})
		if err != nil {
			t.Fatal(err)
		}
		return w
	}
	a, b := add("a-ws", "Fritz"), add("b-ws", "Greta")
	src := peopleSource{ws: ws}
	names := func(persons []audience.Person) []string {
		out := make([]string, len(persons))
		for i, p := range persons {
			out[i] = p.Name
		}
		return out
	}
	if got, err := src.Persons(ctx, ""); err != nil || !slices.Equal(names(got), []string{"Fritz", "Emma", "Greta", "Emma"}) {
		t.Errorf("each workspace: %v, %v", names(got), err)
	}
	if got, err := src.Persons(ctx, b.ID); err != nil || !slices.Equal(names(got), []string{"Greta", "Emma"}) {
		t.Errorf("one workspace: %v, %v", names(got), err)
	}
	if got, err := src.AgentPeople(ctx, a.ID, "nobody"); !errors.Is(err, workspaces.ErrNoAgent) || got != nil {
		t.Errorf("an unknown agent: %v, %v", got, err)
	}
	// A workspace that is not there gives its error: the item then gets no people.
	if _, err := src.Persons(ctx, "ws_none"); err == nil {
		t.Error("an unknown workspace must give an error")
	}
}
