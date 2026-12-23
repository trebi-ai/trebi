package apps

import (
	"context"
	"encoding/json"
	"errors"
	"log/slog"
	"slices"
	"strings"
	"sync"
	"testing"

	core "github.com/trebi-ai/trebi-artifacts"

	"github.com/trebi-ai/trebi/internal/apps/records"
	"github.com/trebi-ai/trebi/internal/artifacts"
	"github.com/trebi-ai/trebi/internal/audience"
	"github.com/trebi-ai/trebi/internal/runs"
)

// withRecords wires the records of the apps to the service.
func (s *appServices) withRecords(t *testing.T) *Records {
	t.Helper()
	pool := records.NewPool()
	t.Cleanup(pool.CloseAll)
	r := NewRecords(s.apps, pool)
	s.apps.WithRecords(r)
	return r
}

func TestNeedsMigrationMissingUnionLines(t *testing.T) {
	t.Parallel()
	one := &MigrationNeed{Hash: "a", Steps: []string{"Delete the field plate of car and its data"}}
	two := &MigrationNeed{Hash: "b"}
	need := Needs{Migration: one}
	if need.Missing(Needs{Migration: two}).Migration != one || need.Missing(Needs{}).Migration != one || !need.Missing(need).Empty() || need.Empty() {
		t.Fatal("a migration is missing when the grant has another hash")
	}
	if (Needs{Migration: two}).Union(need).Migration != one || need.Union(Needs{}).Migration != one {
		t.Fatal("the union keeps the later change")
	}
	if got := need.Lines(); !slices.Equal(got, []string{"Change the stored records: Delete the field plate of car and its data"}) {
		t.Fatal(got)
	}
}

func TestSavedAgentDestructiveAsks(t *testing.T) {
	r, rec, id := recordsRig(t)
	ctx := context.Background()
	nextVersion(t, r.appServices, id, noteFiles(t, true), agentOrigin)
	items := r.inbox.items()
	if len(items) != 1 || items[0].Body != "Change the stored records: Delete the field done of note and its data" {
		t.Fatalf("items %+v", items)
	}
	ap, err := r.approvals.Get(ctx, id)
	if err != nil || ap.State != ApprovalPending || ap.Missing.Migration == nil || !hasColumn(t, rec, id, "done") {
		t.Fatalf("approval %+v %v", ap, err)
	}
	view, err := r.apps.View(ctx, id)
	if err != nil || view.Records == nil || !view.Records.Pending || view.Records.Error != "" || view.Level != LevelRecords {
		t.Fatalf("view %+v %v", view.Records, err)
	}
	if _, err := rec.Target(ctx, id); err != ErrNeedsApproval {
		t.Fatalf("target %v", err)
	}
}

func TestSavedPersonDestructiveAllows(t *testing.T) {
	r, rec, id := recordsRig(t)
	nextVersion(t, r.appServices, id, noteFiles(t, true), userOrigin)
	if len(r.inbox.items()) != 0 || hasColumn(t, rec, id, "done") {
		t.Fatalf("a save of a person applies the change: %+v", r.inbox.items())
	}
	if got, err := rec.Target(context.Background(), id); err != nil || got.AppVersion != 2 {
		t.Fatalf("target %+v %v", got, err)
	}
}

func TestDecideAllowRunsMigration(t *testing.T) {
	r, rec, id := recordsRig(t)
	nextVersion(t, r.appServices, id, noteFiles(t, true), agentOrigin)
	ap, err := r.approvals.Decide(context.Background(), id, DecideOpts{Allow: true})
	if err != nil || ap.State != ApprovalAllowed || !ap.Missing.Empty() || hasColumn(t, rec, id, "done") {
		t.Fatalf("approval %+v %v", ap, err)
	}
}

func TestCanStartWaitsForMigration(t *testing.T) {
	r, _, id := recordsRig(t)
	ctx := context.Background()
	nextVersion(t, r.appServices, id, noteFiles(t, true), agentOrigin)
	a, err := r.apps.Get(ctx, id)
	if err != nil {
		t.Fatal(err)
	}
	if err := r.approvals.CanStart(ctx, a); err != ErrNeedsApproval {
		t.Fatal(err)
	}
	if _, err := r.approvals.Decide(ctx, id, DecideOpts{Allow: true}); err != nil {
		t.Fatal(err)
	}
	if err := r.approvals.CanStart(ctx, a); err != nil {
		t.Fatal(err)
	}
}

func TestReconcileAppliesGrantedPlan(t *testing.T) {
	r, rec, id := recordsRig(t)
	ctx := context.Background()
	nextVersion(t, r.appServices, id, noteFiles(t, true), agentOrigin)
	// The stop of Trebi: the allow lands, and nothing applies the change.
	r.approvals.WithMigrations(nil)
	if _, err := r.approvals.Decide(ctx, id, DecideOpts{Allow: true}); err != nil {
		t.Fatal(err)
	}
	if !hasColumn(t, rec, id, "done") {
		t.Fatal("applied too soon")
	}
	r.approvals.WithMigrations(rec)
	if err := r.approvals.Reconcile(ctx); err != nil {
		t.Fatal(err)
	}
	if hasColumn(t, rec, id, "done") {
		t.Fatal("the granted change did not apply")
	}
}

func TestStageRefusesUndeclaredDrop(t *testing.T) {
	s := newAppServices(t, false, Options{})
	s.withRecords(t)
	v, err := saveAs(s, "ws1", "notes", noteFiles(t, false), userOrigin)
	if err != nil {
		t.Fatal(err)
	}
	files := noteFiles(t, false)
	files["trebi.json"] = strings.Replace(recordsManifest, `,"done":{"type":"yes_no"}`, "", 1)
	_, err = s.art.Put(context.Background(), artifacts.PutOpts{Workspace: "ws1", ArtifactID: v.ArtifactID, Base: &v.N, Files: fileInputs(files), Origin: userOrigin})
	var inv *artifacts.InvalidError
	if !errors.As(err, &inv) || len(inv.Fields) != 1 || inv.Fields[0].Field != "manifest.records.note.fields.done" {
		t.Fatal(err)
	}
}

type logHook struct {
	slog.Handler
	msg string
	fn  func()
}

func (h *logHook) Enabled(context.Context, slog.Level) bool { return true }

func (h *logHook) Handle(_ context.Context, r slog.Record) error {
	if r.Message == h.msg {
		h.fn()
	}
	return nil
}

func (h *logHook) WithAttrs([]slog.Attr) slog.Handler { return h }

const shopRecords = `{"shelf":{"fields":{"name":{"type":"text"}}},"item":{"fields":{"shelf":{"type":"link","to":"shelf"}}}}`

func TestActivateMigratesBeforeReload(t *testing.T) {
	seen, v1 := migrationStates(t, strings.Replace(shopRecords, `"name":{"type":"text"}`, `"name":{"type":"text"},"row":{"type":"number"}`, 1))
	if len(seen) != 1 || seen[0].State != StateReady || seen[0].Version != v1 {
		t.Fatalf("an additive change lands while the old version runs: %+v", seen)
	}
}

func TestActivateHaltsServiceForRebuild(t *testing.T) {
	seen, _ := migrationStates(t, strings.Replace(shopRecords, `"to":"shelf"`, `"to":"shelf","on_remove":"clear"`, 1))
	if len(seen) != 1 || seen[0].State != StateStopped || seen[0].Reason != ReasonNewVersion {
		t.Fatalf("a rebuild stops the service first: %+v", seen)
	}
}

func TestRecordWriteLine(t *testing.T) {
	_, rec, id := recordsRig(t)
	ctx := context.Background()
	body := core.RecordWrite{ID: "n1", Fields: map[string]json.RawMessage{"text": json.RawMessage(`"private words"`)}}
	if _, err := rec.Add(ctx, id, "note", body, RecordActor{Viewer: &artifacts.AppViewer{Login: "ana@example.com"}}); err != nil {
		t.Fatal(err)
	}
	if _, err := rec.Change(ctx, id, "note", "n1", core.RecordWrite{Fields: body.Fields}, RecordActor{Caller: Caller{Assistant: true}}); err != nil {
		t.Fatal(err)
	}
	lines, _, err := rec.apps.AppLog().Read(ctx, id, LogQuery{Sources: []string{SourceTrebi}})
	if err != nil {
		t.Fatal(err)
	}
	var got []string
	for _, x := range lines {
		if x.Event == "record.write" {
			got = append(got, x.Msg+" "+x.Caller)
			if raw, _ := json.Marshal(x); strings.Contains(string(raw), "private words") {
				t.Errorf("the line holds content of the record: %s", raw)
			}
		}
	}
	if !slices.Equal(got, []string{"add note n1 ", "change note n1 assistant"}) {
		t.Fatalf("the lines: %q", got)
	}
}

func TestRecordsDBPut(t *testing.T) {
	r := newApprovalRig(t, false, nil)
	rec := r.withRecords(t)
	id := saveCosts(t, r.appServices)
	ctx, v := context.Background(), &artifacts.AppViewer{}
	put := func(key, doc string, rev int64) (artifacts.DBRecord, error) {
		return rec.DBPut(ctx, id, v, "service", key, json.RawMessage(doc), rev)
	}

	got, err := put("oil", `{"kind":"Oil","cost":320}`, 0)
	if err != nil || got.Key != "oil" || got.Collection != "service" || got.Revision != 1 || string(got.Doc) != `{"cost":320,"kind":"Oil"}` || got.UpdatedAt.IsZero() {
		t.Fatalf("add: %+v %v", got, err)
	}
	// A put replaces all fields.
	got, err = put("oil", `{"kind":"Tires"}`, 1)
	if err != nil || got.Revision != 2 || string(got.Doc) != `{"cost":null,"kind":"Tires"}` {
		t.Fatalf("replace: %+v %v", got, err)
	}
	var stale *artifacts.RevisionError
	if _, err := put("oil", `{}`, 1); !errors.As(err, &stale) || stale.Revision != 2 {
		t.Fatalf("stale: %v", err)
	}
	for _, c := range []struct{ key, doc, collection, field string }{
		{"oil", `{"cost":"x"}`, "service", "doc.cost"},
		{"oil", `[1]`, "service", "doc"},
		{"", `{}`, "service", "key"},
		{"a b", `{}`, "service", "key"},
	} {
		var invalid *artifacts.InvalidError
		if _, err := put(c.key, c.doc, artifacts.AnyRevision); !errors.As(err, &invalid) || invalid.Fields[0].Field != c.field {
			t.Errorf("put %q %s: %v, want invalid on %s", c.key, c.doc, err, c.field)
		}
	}
	var nd *artifacts.NotDeclaredError
	if _, err := rec.DBPut(ctx, id, v, "nope", "a", json.RawMessage(`{}`), artifacts.AnyRevision); !errors.As(err, &nd) {
		t.Fatalf("unknown type: %v", err)
	}
	for _, want := range []bool{true, false} {
		if deleted, err := rec.DBDelete(ctx, id, v, "service", "oil"); err != nil || deleted != want {
			t.Fatalf("delete: %v %v, want %v", deleted, err, want)
		}
	}
	if got, err := rec.DBGet(ctx, id, v, "service", "oil"); err != nil || got != nil {
		t.Fatalf("get: %+v %v", got, err)
	}
}

func TestRecordsDBListAfter(t *testing.T) {
	r := newApprovalRig(t, false, nil)
	rec := r.withRecords(t)
	id := saveCosts(t, r.appServices)
	ctx, v := context.Background(), &artifacts.AppViewer{}
	for _, key := range []string{"c", "a", "b"} {
		if _, err := rec.DBPut(ctx, id, v, "service", key, json.RawMessage(`{}`), 0); err != nil {
			t.Fatal(err)
		}
	}
	after := ""
	for _, want := range []struct{ keys, next string }{{"ab", "b"}, {"c", ""}} {
		out, err := rec.DBList(ctx, id, v, "service", after, 2)
		var keys strings.Builder
		for _, item := range out.Items {
			keys.WriteString(item.Key)
		}
		if err != nil || keys.String() != want.keys || out.NextAfter != want.next {
			t.Fatalf("after %q: %q next %q %v", after, keys.String(), out.NextAfter, err)
		}
		after = out.NextAfter
	}
}

const eachManifest = `{"schema":"trebi-app/1","kind":"app","title":"Notes","entry":"index.html","records":{` +
	`"note":{"scope":"each_person","fields":{"text":{"type":"text"}}},"plan":{"fields":{"text":{"type":"text"}}}}}`

// allowJobs is fakeJobs whose agents may act for names.
type allowJobs struct {
	fakeJobs
	names []string
}

func (j allowJobs) AgentPeople(context.Context, string, string) ([]string, error) {
	return j.names, nil
}

var scopePeople = fakePeople{ //nolint:gochecknoglobals // read-only
	{Name: "Max", Role: audience.RoleAdmin},
	{Name: "Ana", IDs: []string{"ana@example.com"}},
	{Name: "Ben", IDs: []string{"ben@example.com"}},
}

func TestEachPersonList(t *testing.T) {
	_, rec, id := eachRig(t)
	addNote(t, rec, id, "note", "a1", person("Ana"))
	addNote(t, rec, id, "note", "a2", person("Ana"))
	addNote(t, rec, id, "note", "b1", person("Ben"))
	guest := RecordActor{Viewer: &artifacts.AppViewer{Guest: true}}
	for _, c := range []struct {
		who  RecordActor
		want string
	}{{person("Ana"), "a1 a2"}, {person("Ben"), "b1"}, {admin(), "a1 a2 b1"}, {guest, ""}} {
		if got := seen(t, rec, id, "note", c.who); got != c.want {
			t.Errorf("%+v: %q, want %q", c.who, got, c.want)
		}
	}
	if _, err := rec.Get(context.Background(), id, "note", "a1", person("Ben")); !errors.Is(err, records.ErrNotFound) {
		t.Fatalf("a record of another person: %v", err)
	}
}

func TestOwnerChangeNeedsAdmin(t *testing.T) {
	_, rec, id := eachRig(t)
	addNote(t, rec, id, "note", "a1", person("Ana"))
	give := func(to string, who RecordActor) error {
		_, err := rec.Change(context.Background(), id, "note", "a1", recordWrite(map[string]string{"owner": to}), who)
		return err
	}
	var invalid *core.InvalidError
	if err := give("Ben", person("Ben")); !errors.Is(err, records.ErrNotFound) {
		t.Fatalf("another person takes: %v", err)
	}
	if err := give("Nobody", person("Ana")); !errors.As(err, &invalid) {
		t.Fatalf("to nobody: %v", err)
	}
	if err := give("Ben", person("Ana")); err != nil || seen(t, rec, id, "note", person("Ben")) != "a1" || seen(t, rec, id, "note", person("Ana")) != "" {
		t.Fatalf("the owner gives: %v", err)
	}
	if err := give("Ana", admin()); err != nil || seen(t, rec, id, "note", person("Ana")) != "a1" {
		t.Fatalf("an admin gives: %v", err)
	}
}

func TestSharedTypeAllWrite(t *testing.T) {
	_, rec, id := eachRig(t)
	addNote(t, rec, id, "plan", "p1", person("Ana"))
	if _, err := rec.Change(context.Background(), id, "plan", "p1", recordWrite(map[string]string{"text": "new"}), person("Ben")); err != nil || seen(t, rec, id, "plan", person("Ben")) != "p1" {
		t.Fatal(err)
	}
}

func TestAgentActsAsAllowedPerson(t *testing.T) {
	r, rec, id := eachRig(t)
	addNote(t, rec, id, "note", "a1", person("Ana"))
	addNote(t, rec, id, "note", "b1", person("Ben"))
	jobs := fakeJobs{"agt_ellis": {ID: "agt_ellis", WorkspaceID: "ws1", Name: "ellis", Kind: runs.KindAgent}}
	r.apps.WithAgents(allowJobs{jobs, []string{"Ana"}})
	run := func(as string) RecordActor { return RecordActor{Caller: ownerRun(), As: as} }
	if got := seen(t, rec, id, "note", run("Ana")); got != "a1" {
		t.Fatalf("as Ana: %q", got)
	}
	var invalid *core.InvalidError
	for as, check := range map[string]func(error) bool{
		"Ben": func(err error) bool { return errors.Is(err, artifacts.ErrNotAllowed) },
		"":    func(err error) bool { return errors.As(err, &invalid) && invalid.Fields[0].Field == "as" },
	} {
		if _, err := rec.List(context.Background(), id, "note", records.Query{Limit: 10}, run(as)); !check(err) {
			t.Errorf("as %q: %v", as, err)
		}
	}
}

// The runtime packages read this list to set an owner.
func TestSyncPeople(t *testing.T) {
	r, rec, id := eachRig(t)
	ctx := context.Background()
	a, err := r.apps.Get(ctx, id)
	if err != nil {
		t.Fatal(err)
	}
	a.Manifest.Tools = []Tool{{Name: "add"}} // only an app with code gets the list
	if err := rec.SyncPeople(ctx, a); err != nil {
		t.Fatal(err)
	}
	db, err := rec.pool.Open(ctx, a.Manifest.recordsPath(id))
	if err != nil {
		t.Fatal(err)
	}
	var names string
	if err := db.QueryRowContext(ctx, `SELECT names FROM _trebi_people`).Scan(&names); err != nil || names != `["Max","Max","Ana","Ben"]` {
		t.Fatalf("%s %v", names, err)
	}
}

func TestMigrationAddsOwner(t *testing.T) {
	r, rec, id := eachRig(t)
	ctx := context.Background()
	addNote(t, rec, id, "note", "a1", person("Ana"))
	a, err := r.apps.Get(ctx, id)
	if err != nil {
		t.Fatal(err)
	}
	// The tables from before the owner column.
	db, err := rec.pool.Open(ctx, a.Manifest.recordsPath(id))
	if err != nil {
		t.Fatal(err)
	}
	rows, err := db.QueryContext(ctx, `SELECT name FROM sqlite_master WHERE type='trigger' AND tbl_name='note'`)
	if err != nil {
		t.Fatal(err)
	}
	var drops []string
	for rows.Next() {
		var name string
		if err := rows.Scan(&name); err != nil {
			t.Fatal(err)
		}
		drops = append(drops, `DROP TRIGGER "`+name+`"`)
	}
	_ = rows.Close()
	for _, q := range append(drops, `ALTER TABLE note DROP COLUMN owner`) {
		if _, err := db.ExecContext(ctx, q); err != nil {
			t.Fatal(q, err)
		}
	}
	item, err := rec.Get(ctx, id, "note", "a1", admin())
	if err != nil || string(item.Fields["owner"]) != `"Max"` {
		t.Fatalf("%s %v", item.Fields["owner"], err)
	}
}

// noteFiles is the bundle of the records app. drop removes the field done.
func noteFiles(t *testing.T, drop bool) map[string]string {
	t.Helper()
	manifest := recordsManifest
	if drop {
		manifest = strings.Replace(manifest, `,"done":{"type":"yes_no"}}`, `},"drop":["done"]`, 1)
	}
	return map[string]string{"trebi.json": manifest, "index.html": "<!doctype html><title>Notes</title><h1>Notes</h1>"}
}

// hasColumn reports whether the table of the records app has a column.
func hasColumn(t *testing.T, r *Records, id, column string) bool {
	t.Helper()
	a, err := r.apps.Get(context.Background(), id)
	if err != nil {
		t.Fatal(err)
	}
	s, _, err := r.migrator.Applied(context.Background(), a.Manifest.recordsPath(id))
	if err != nil {
		t.Fatal(err)
	}
	note, _ := s.Type("note")
	_, ok := note.Field(column)
	return ok
}

// recordsRig is the approvals rig with records, and a saved records app.
func recordsRig(t *testing.T) (*approvalRig, *Records, string) {
	t.Helper()
	r := newApprovalRig(t, false, nil)
	rec := r.withRecords(t)
	r.approvals.WithMigrations(rec)
	v, err := saveAs(r.appServices, "ws1", "notes", noteFiles(t, false), agentOrigin)
	if err != nil {
		t.Fatal(err)
	}
	if !hasColumn(t, rec, v.ArtifactID, "done") {
		t.Fatal("an additive change applies with no question")
	}
	// The first version asks about the delete of records. The person allows it.
	if _, err := r.approvals.Decide(context.Background(), v.ArtifactID, DecideOpts{Allow: true}); err != nil {
		t.Fatal(err)
	}
	r.inbox.got = nil
	return r, rec, v.ArtifactID
}

// onLog calls fn at each log record with the message msg, from a logger that is made after this call.
func onLog(t *testing.T, msg string, fn func()) {
	t.Helper()
	old := slog.Default()
	slog.SetDefault(slog.New(&logHook{Handler: old.Handler(), msg: msg, fn: fn}))
	t.Cleanup(func() { slog.SetDefault(old) })
}

// migrationStates saves the shop with records, then the next records, and gives the state of the service at each change of the tables.
func migrationStates(t *testing.T, next string) ([]Status, int) {
	t.Helper()
	var mu sync.Mutex
	var seen []Status
	var rig *supRig
	var id string
	onLog(t, "app.records_migrated", func() {
		if id != "" {
			mu.Lock()
			defer mu.Unlock()
			seen = append(seen, rig.sup.Status(id))
		}
	})
	rig = newSupRig(t, testSupOptions(), true)
	rig.withRecords(t)
	shop := func(block string) map[string]string {
		return withFile(shopFiles(), "trebi.json", strings.Replace(shopManifest, `"access":"local"`, `"access":"local","records":`+block, 1))
	}
	v, err := saveAs(rig.appServices, "ws1", shopName, shop(shopRecords), userOrigin)
	if err != nil {
		t.Fatal(err)
	}
	id = v.ArtifactID
	_, release := rig.acquire(t, id)
	release()
	saved := nextVersion(t, rig.appServices, id, shop(next), userOrigin)
	rig.waitReady(t, id, saved.N)
	mu.Lock()
	defer mu.Unlock()
	return seen, v.N
}

// saveCosts saves an app with one record type, service.
func saveCosts(t *testing.T, s *appServices) string {
	t.Helper()
	v, err := saveAs(s, "ws1", "costs", map[string]string{"index.html": "<!doctype html><title>Costs</title><h1>Costs</h1>",
		"trebi.json": `{"schema":"trebi-app/1","kind":"app","title":"Costs","entry":"index.html",
  "records":{"service":{"fields":{"kind":{"type":"text"},"cost":{"type":"money","currency":"BRL"}}}}}`}, userOrigin)
	if err != nil {
		t.Fatal(err)
	}
	return v.ArtifactID
}

func eachFiles() map[string]string {
	return map[string]string{"trebi.json": eachManifest, "index.html": "<!doctype html><title>Notes</title>"}
}

// eachRig is an app of the agent ellis with a type of each person and a shared type.
func eachRig(t *testing.T) (*approvalRig, *Records, string) {
	t.Helper()
	r := newApprovalRig(t, false, nil)
	r.apps.WithPeople(scopePeople)
	rec := r.withRecords(t)
	v, err := saveAs(r.appServices, "ws1", "notes", eachFiles(), ellisOrigin)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := r.approvals.Decide(context.Background(), v.ArtifactID, DecideOpts{Allow: true}); err != nil {
		t.Fatal(err)
	}
	return r, rec, v.ArtifactID
}

func person(name string) RecordActor {
	return RecordActor{Viewer: &artifacts.AppViewer{Person: name, Role: string(audience.RoleMember)}}
}

func admin() RecordActor { return RecordActor{Caller: Caller{Person: true}} }

func addNote(t *testing.T, rec *Records, id, typ, rid string, who RecordActor) {
	t.Helper()
	w := recordWrite(map[string]string{"text": rid})
	w.ID = rid
	if _, err := rec.Add(context.Background(), id, typ, w, who); err != nil {
		t.Fatal(err)
	}
}

func seen(t *testing.T, rec *Records, id, typ string, who RecordActor) string {
	t.Helper()
	page, err := rec.List(context.Background(), id, typ, records.Query{Sort: []records.SortKey{{Field: "id"}}, Limit: 10}, who)
	if err != nil {
		t.Fatal(err)
	}
	out := []string{}
	for _, item := range page.Items {
		out = append(out, item.ID)
	}
	return strings.Join(out, " ")
}
