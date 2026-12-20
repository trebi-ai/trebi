package daemon

import (
	"context"
	"path/filepath"
	"reflect"
	"slices"
	"testing"

	"github.com/trebi-ai/trebi/internal/audience"
	"github.com/trebi-ai/trebi/internal/config"
	"github.com/trebi-ai/trebi/internal/connectors"
	"github.com/trebi-ai/trebi/internal/connectors/manifest"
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
	if !g.AlertsSet || !reflect.DeepEqual(g.Alerts.Levels, cfg.Notify.Alerts) || g.Alerts.To != nil {
		t.Fatalf("alerts not reloaded: %+v", g)
	}
}

// TestNotifyLayersWorkspaceAdmins proves the workspace layer carries the
// addresses of the admin persons of that workspace, and of no member.
func TestNotifyLayersWorkspaceAdmins(t *testing.T) {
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
	l := &notifyLayers{c: cp}
	if got := l.WorkspaceLayer(ctx, a.ID).Admins; !slices.Equal(got, []string{"a@example.com", "x@example.com"}) {
		t.Errorf("a admins %v", got)
	}
	if got := l.WorkspaceLayer(ctx, b.ID).Admins; !slices.Equal(got, []string{"b@example.com"}) {
		t.Errorf("b admins %v", got)
	}
	if got := l.WorkspaceLayer(ctx, "ws_missing").Admins; len(got) != 0 {
		t.Errorf("missing admins %v", got)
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
