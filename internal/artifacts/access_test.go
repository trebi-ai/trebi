package artifacts

import (
	"context"
	"database/sql"
	"errors"
	"slices"
	"strings"
	"testing"

	core "github.com/trebi-ai/trebi-artifacts"
)

const accessManifest = `{"entry":"index.html","capabilities":{"connectors":{
	"read":[{"connection":"db","operation":"query"}],"write":["db.send"]}}}`

func TestAccessOnSave(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	agent := Origin{Kind: OriginRun, RunID: "r1", OwnerKind: OwnerJob, OwnerID: "job1"}

	t.Run("user", func(t *testing.T) {
		t.Parallel()
		s, _, al := newOpsService(t)
		if _, err := putApp(t, s, Origin{Kind: OriginUser, OwnerKind: OwnerAssistant}, accessManifest); err != nil {
			t.Fatal(err)
		}
		got := grantStates(t, s, mustID(t, s))
		if got["db.query"] != AccessAllowed || got["db.send"] != AccessAllowed || len(al.got) != 0 {
			t.Fatalf("a user save must allow each operation: %v, items %+v", got, al.got)
		}
	})

	t.Run("agent", func(t *testing.T) {
		t.Parallel()
		s, _, al := newOpsService(t)
		if _, err := putApp(t, s, agent, accessManifest); err != nil {
			t.Fatal(err)
		}
		id := mustID(t, s)
		got := grantStates(t, s, id)
		if got["db.query"] != AccessPending || got["db.send"] != AccessPending {
			t.Fatalf("an agent save must leave each operation pending: %v", got)
		}
		if len(al.got) != 1 || al.got[0].Title != "Allow Pipeline review to use DB?" || al.got[0].Subject != "artifact/"+id+"/access" {
			t.Fatalf("access item: %+v", al.got)
		}
		if !strings.Contains(al.got[0].Body, "Can read: DB, Run query") || !strings.Contains(al.got[0].Body, "Can change: DB, Send message") {
			t.Fatalf("item body: %q", al.got[0].Body)
		}
		if a, _ := s.Get(ctx, id); a.PendingAccess != 2 {
			t.Fatalf("pending count %d", a.PendingAccess)
		}
		if _, err := putApp(t, s, agent, accessManifest); err != nil {
			t.Fatal(err)
		}
		if len(al.got) != 1 {
			t.Fatalf("the same list must raise no new item: %+v", al.got)
		}
	})

	t.Run("user decides by saving", func(t *testing.T) {
		t.Parallel()
		s, _, al := newOpsService(t)
		if _, err := putApp(t, s, agent, accessManifest); err != nil {
			t.Fatal(err)
		}
		id := mustID(t, s)
		base := 1
		if _, err := s.Put(ctx, PutOpts{Workspace: "ws1", ArtifactID: id, Base: &base, Origin: Origin{Kind: OriginUser},
			Files: []FileInput{{Path: "index.html", Data: []byte("<p>edit</p>")}}}); err != nil {
			t.Fatal(err)
		}
		got := grantStates(t, s, id)
		if got["db.query"] != AccessAllowed || got["db.send"] != AccessAllowed || len(al.resolved) != 1 {
			t.Fatalf("a user save must allow the pending operations: %v, resolved %v", got, al.resolved)
		}
	})
}

// TestAccessDecideRefusesAnApp proves that the access routes of an app wait for its approval: a decision and a change of state give ErrAppAccess, and the decision of the app approval goes through.
func TestAccessDecideRefusesAnApp(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	s, _, al := newOpsService(t)
	if _, err := putApp(t, s, Origin{Kind: OriginRun, RunID: "r1", OwnerKind: OwnerJob, OwnerID: "job1"}, accessManifest); err != nil {
		t.Fatal(err)
	}
	id := mustID(t, s)
	a, _ := s.Get(ctx, id)
	if _, err := s.st.DB().Exec(`INSERT INTO apps (artifact_id, workspace_id, name, version, rev, manifest_json, created_at, updated_at) VALUES (?, ?, ?, 1, 1, '{}', 't', 't')`, id, a.Workspace, a.Name); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _, _ = s.st.DB().Exec(`DELETE FROM apps WHERE artifact_id=?`, id) })
	if _, err := s.DecideAccess(ctx, id, DecideAccessOpts{Allow: true}); !errors.Is(err, ErrAppAccess) || !strings.Contains(err.Error(), "trebi app allow "+a.Name) {
		t.Fatalf("a decision on an app: %v, want ErrAppAccess that names the command", err)
	}
	op := OpRef{Connection: "db", Operation: "send"}
	if _, err := s.SetAccess(ctx, id, SetAccessOpts{Connection: op.Connection, Operation: op.Operation, State: AccessDenied}); !errors.Is(err, ErrAppAccess) {
		t.Fatalf("a change of state on an app: %v, want ErrAppAccess", err)
	}
	// A mode is not a decision: the write keeps its mode.
	if _, err := s.SetAccess(ctx, id, SetAccessOpts{Connection: op.Connection, Operation: op.Operation, Mode: ModeAllow}); err != nil {
		t.Fatalf("a mode on an app: %v", err)
	}
	// The approval of the app decides.
	if _, err := s.DecideAccess(ctx, id, DecideAccessOpts{Allow: true, App: true}); err != nil {
		t.Fatalf("the decision of an app approval: %v", err)
	}
	if got := grantStates(t, s, id); got["db.query"] != AccessAllowed || got["db.send"] != AccessAllowed || len(al.resolved) != 1 {
		t.Fatalf("after the decision of the app: %v, resolved %v", got, al.resolved)
	}
}

func TestAccessDecide(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	s, _, al := newOpsService(t)
	if _, err := putApp(t, s, Origin{Kind: OriginRun, RunID: "r1", OwnerKind: OwnerJob, OwnerID: "job1"}, accessManifest); err != nil {
		t.Fatal(err)
	}
	id := mustID(t, s)
	before, _ := s.Get(ctx, id)

	grants, err := s.DecideAccess(ctx, id, DecideAccessOpts{Allow: true, Ops: []OpRef{{Connection: "db", Operation: "query"}}})
	if err != nil {
		t.Fatal(err)
	}
	if len(grants) != 2 || len(al.resolved) != 0 {
		t.Fatalf("one operation is still pending: %+v, resolved %v", grants, al.resolved)
	}
	if got := grantStates(t, s, id); got["db.query"] != AccessAllowed || got["db.send"] != AccessPending {
		t.Fatalf("states %v", got)
	}
	if _, err := s.allowed(ctx, id, OpRef{Connection: "db", Operation: "send"}); !errors.Is(err, ErrPendingAccess) {
		t.Fatalf("a pending operation: %v", err)
	}
	if _, err := s.DecideAccess(ctx, id, DecideAccessOpts{Allow: false}); err != nil {
		t.Fatal(err)
	}
	if got := grantStates(t, s, id); got["db.query"] != AccessAllowed || got["db.send"] != AccessDenied {
		t.Fatalf("deny with no list must touch only the pending operations: %v", got)
	}
	if len(al.resolved) != 1 || al.resolved[0] != "artifact/"+id+"/access" {
		t.Fatalf("the item must close when nothing is pending: %v", al.resolved)
	}
	after, _ := s.Get(ctx, id)
	if after.Revision != before.Revision+2 {
		t.Fatalf("revision %d, want %d", after.Revision, before.Revision+2)
	}
	if _, err := s.allowed(ctx, id, OpRef{Connection: "db", Operation: "send"}); !errors.Is(err, ErrNotAllowed) {
		t.Fatalf("a denied operation: %v", err)
	}
	var nd *NotDeclaredError
	if _, err := s.allowed(ctx, id, OpRef{Connection: "db", Operation: "other"}); !errors.As(err, &nd) {
		t.Fatalf("an operation with no row: %v", err)
	}
	var inv *InvalidError
	if _, err := s.DecideAccess(ctx, id, DecideAccessOpts{Allow: true, Ops: []OpRef{{Connection: "db", Operation: "other"}}}); !errors.As(err, &inv) {
		t.Fatalf("an unknown operation: %v", err)
	}
}

func TestSetAccess(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	s, _, _ := newOpsService(t)
	if _, err := putApp(t, s, Origin{Kind: OriginUser, OwnerKind: OwnerAssistant}, accessManifest); err != nil {
		t.Fatal(err)
	}
	id := mustID(t, s)
	g, err := s.SetAccess(ctx, id, SetAccessOpts{Connection: "db", Operation: "send", Mode: ModeAllow})
	if err != nil || g.Mode != ModeAllow || g.State != AccessAllowed || !g.Write || g.Gate != "ask" {
		t.Fatalf("set mode: %+v %v", g, err)
	}
	var inv *InvalidError
	if _, err := s.SetAccess(ctx, id, SetAccessOpts{Connection: "db", Operation: "query", Mode: ModeAllow}); !errors.As(err, &inv) {
		t.Fatalf("a mode on a read: %v", err)
	}
	if _, err := s.SetAccess(ctx, id, SetAccessOpts{Connection: "db", Operation: "send", State: "pending"}); !errors.As(err, &inv) {
		t.Fatalf("a pending state: %v", err)
	}
	g, err = s.SetAccess(ctx, id, SetAccessOpts{Connection: "db", Operation: "query", State: AccessDenied})
	if err != nil || g.State != AccessDenied {
		t.Fatalf("deny: %+v %v", g, err)
	}
	if _, err := s.SetAccess(ctx, id, SetAccessOpts{Connection: "db", Operation: "nope", State: AccessDenied}); !errors.Is(err, ErrNotFound) {
		t.Fatalf("an unknown operation: %v", err)
	}
}

func TestCheckOpsRejectsWriteAsRead(t *testing.T) {
	t.Parallel()
	s, _, _ := newOpsService(t)
	user := Origin{Kind: OriginUser, OwnerKind: OwnerAssistant}
	cases := []struct{ name, manifest, field string }{
		{"read list", `{"entry":"index.html","capabilities":{"connectors":{"read":["db.send"]}}}`,
			"manifest.capabilities.connectors.read[0].operation"},
		{"dataset source", `{"entry":"index.html","datasets":{"sales":{"source":{"connection":"db","operation":"send"}}}}`,
			"manifest.datasets.sales.source.operation"},
		{"no operation", `{"entry":"index.html","capabilities":{"connectors":{"write":["db.nope"]}}}`,
			"manifest.capabilities.connectors.write[0].operation"},
		{"bad reference", `{"entry":"index.html","capabilities":{"connectors":{"read":["db"]}}}`,
			"manifest.capabilities.connectors.read[0]"},
		{"bad list", `{"entry":"index.html","capabilities":{"connectors":{"change":[]}}}`,
			"manifest.capabilities.connectors.change"},
	}
	for _, c := range cases {
		_, err := putApp(t, s, user, c.manifest)
		var inv *InvalidError
		if !errors.As(err, &inv) || !slices.ContainsFunc(inv.Fields, func(f FieldError) bool { return f.Field == c.field }) {
			t.Errorf("%s: want a field error at %s, got %v", c.name, c.field, err)
		}
	}
	if _, err := putApp(t, s, user, `{"entry":"index.html","capabilities":{"connectors":{"write":["db.query"]}},
		"datasets":{"sales":{"source":"db","query":"select 1"}}}`); err != nil {
		t.Fatalf("a read operation as a write, and a text dataset source: %v", err)
	}
}

func TestRequiredOps(t *testing.T) {
	t.Parallel()
	m, errs := ParseManifest([]byte(`{"entry":"index.html","capabilities":{"connectors":{"read":["a.x",{"connection":"b","operation":"y"}],
		"write":["c.z"]}},"datasets":{"s":{"source":{"connection":"d","operation":"w"}},"t":{"source":"text"}}}`))
	if len(errs) != 0 {
		t.Fatal(errs)
	}
	var got []string
	for _, op := range core.RequiredOps(*m) {
		got = append(got, op.Key()+map[bool]string{true: ":write", false: ":read"}[op.Write])
	}
	want := []string{"a.x:read", "b.y:read", "c.z:write", "d.w:read"}
	if !slices.Equal(got, want) {
		t.Fatalf("got %v want %v", got, want)
	}
}

// fakeAppHooks is the app service of a test of the save: it takes the stage and keeps nothing of it.
type fakeAppHooks struct{}

func (fakeAppHooks) Stage(_ context.Context, b AppBundle) (AppStage, error) {
	return AppStage{Manifest: b.Manifest}, nil
}
func (fakeAppHooks) RecordTx(context.Context, *sql.Tx, AppStage, Artifact, Version) error { return nil }
func (fakeAppHooks) Activate(context.Context, AppStage, Artifact, Version)                {}
func (fakeAppHooks) Drop(AppStage)                                                        {}
func (fakeAppHooks) Removed(context.Context, string)                                      {}

// TestInsertAppStageNoAccessItem proves that a save that carries an app stage raises no artifact_access item: the app item of apps.Approvals lists the operations that wait. A page bundle still raises it.
func TestInsertAppStageNoAccessItem(t *testing.T) {
	t.Parallel()
	agent := Origin{Kind: OriginRun, RunID: "r1", OwnerKind: OwnerJob, OwnerID: "job1"}
	appManifest := `{"schema":"trebi-app/1","kind":"app","title":"Notes",` + accessManifest[len(`{`):]

	t.Run("app bundle", func(t *testing.T) {
		t.Parallel()
		s, _, al := newOpsService(t)
		s.WithApps(fakeAppHooks{})
		if _, err := putApp(t, s, agent, appManifest); err != nil {
			t.Fatal(err)
		}
		id := mustID(t, s)
		if got := grantStates(t, s, id); got["db.query"] != AccessPending || got["db.send"] != AccessPending {
			t.Fatalf("the operations of the app must wait: %v", got)
		}
		if len(al.got) != 0 {
			t.Fatalf("an app bundle raised an access item: %+v", al.got)
		}
	})

	t.Run("page bundle", func(t *testing.T) {
		t.Parallel()
		s, _, al := newOpsService(t)
		s.WithApps(fakeAppHooks{})
		if _, err := putApp(t, s, agent, accessManifest); err != nil {
			t.Fatal(err)
		}
		id := mustID(t, s)
		if len(al.got) != 1 || al.got[0].Subject != "artifact/"+id+"/access" {
			t.Fatalf("a page bundle must raise its access item: %+v", al.got)
		}
	})
}

func putApp(t *testing.T, s *Service, o Origin, manifest string) (Version, error) {
	t.Helper()
	return s.Put(context.Background(), PutOpts{Workspace: "ws1", Name: "review", Title: "Pipeline review", Origin: o,
		Files: []FileInput{{Path: "index.html", Data: []byte("<p>hi</p>")}, {Path: "trebi.json", Data: []byte(manifest)}}})
}

func grantStates(t *testing.T, s *Service, id string) map[string]string {
	t.Helper()
	grants, err := s.Access(context.Background(), id)
	if err != nil {
		t.Fatal(err)
	}
	out := map[string]string{}
	for _, g := range grants {
		out[g.Connection+"."+g.Operation] = g.State
	}
	return out
}

func newOpsService(t *testing.T) (*Service, *fakeSources, *fakeAlerts) {
	t.Helper()
	src, al := &fakeSources{}, &fakeAlerts{}
	s := newTestService(t, nil, nil).WithOperations(src).WithAlerts(al)
	return s, src, al
}

// TestSaveAppViewsNoEntry proves that an app with views and no entry saves, and that the open of its entry finds nothing.
func TestSaveAppViewsNoEntry(t *testing.T) {
	t.Parallel()
	s, _, _ := newOpsService(t)
	s.WithApps(fakeAppHooks{})
	v, err := s.Put(t.Context(), PutOpts{Workspace: "ws1", Name: "cars", Origin: Origin{Kind: OriginRun, RunID: "r1", OwnerKind: OwnerJob, OwnerID: "job1"},
		Files: []FileInput{{Path: "trebi.json", Data: []byte(`{"schema":"trebi-app/1","kind":"app","title":"Cars","views":[{"name":"Cars","type":"list","record":"car"}]}`)}}})
	if err != nil {
		t.Fatal(err)
	}
	got, err := s.Version(t.Context(), v.ArtifactID, v.N)
	if err != nil || got.Entry != "" || got.FileName != "" {
		t.Fatalf("version %+v %v", got, err)
	}
	if _, _, _, err := s.Open(t.Context(), v.ArtifactID, v.N); !errors.Is(err, ErrNotFound) {
		t.Fatalf("open: %v", err)
	}
}
