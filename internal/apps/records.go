package apps

import (
	"context"
	"crypto/sha256"
	"database/sql"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"time"

	core "github.com/trebi-ai/trebi-artifacts"
	"github.com/trebi-ai/trebi/internal/apps/records"
	"github.com/trebi-ai/trebi/internal/artifacts"
	"github.com/trebi-ai/trebi/internal/audience"
	"github.com/trebi-ai/trebi/internal/home"
	"github.com/trebi-ai/trebi/internal/store"
)

var _ artifacts.AppRecords = (*Records)(nil)

// Records is the app side of the records: it plans and applies the changes of the tables of each app.
type Records struct {
	apps     *Service
	pool     *records.Pool
	migrator *records.Migrator
	store    *records.Store
	hub      *records.Hub
	limits   recordLimiter
	log      *slog.Logger
	// fixed is the file and the types of the preview of a check. It has no app, no approval, and no limit.
	fixed *records.Target
	// snapshots are the fast copies of the records. NewSnapshots sets it.
	snapshots *Snapshots

	mu     sync.Mutex
	failed map[string]string // the last failed migration of an app
}

// RecordsView is the records of an app as the pages read them. Pending is a change that waits for a person.
type RecordsView struct {
	Types   []string `json:"types"`
	Pending bool     `json:"pending"`
	Error   string   `json:"error"`
}

// RecordActor is who reads or writes a record: the viewer of a page, or else the caller. As names the person for whom a run or the assistant acts.
type RecordActor struct {
	Caller Caller
	Viewer *artifacts.AppViewer
	As     string
}

// run reports a run of an agent: not a person, the assistant, a chat, or the app itself.
func (w RecordActor) run() bool {
	c := w.Caller
	return w.Viewer == nil && !c.Chat && !c.Person && !c.Assistant && c.Schedule == "" && !c.Events
}

// recordLimiter counts the calls of each viewer of a page of each app. A call with no viewer has no limit.
type recordLimiter struct{ artifacts.Limiter }

const (
	recordReads, recordWrites = 600, 120 // a minute
	dbListLimit               = 100      // the page size of db.list, as for page documents
)

// NewRecords makes the records of the apps. Service.WithRecords wires it.
func NewRecords(apps *Service, pool *records.Pool) *Records {
	return &Records{apps: apps, pool: pool, migrator: records.NewMigrator(pool), store: records.NewStore(pool), hub: records.NewHub(pool), failed: map[string]string{},
		log: slog.Default().With("source", "apps")}
}

// Run sends the live changes and keeps the record files, until ctx ends. A tick of 0 is the default.
func (r *Records) Run(ctx context.Context, tick time.Duration) {
	r.hub.Tick = tick
	r.hub.Run(ctx)
}

// OnWrite calls f after each write of Trebi on records. f must not block. Set it before the first write.
func (r *Records) OnWrite(f func(artifactID string)) { r.hub.OnPoke(f) }

// Types gives the record types of an app, with the number of records of each.
func (r *Records) Types(ctx context.Context, artifactID string, who RecordActor) (core.RecordTypes, error) {
	t, _, err := r.open(ctx, artifactID, "", who, false)
	if err != nil {
		return core.RecordTypes{}, err
	}
	counts, err := r.store.Counts(ctx, t)
	if err != nil {
		return core.RecordTypes{}, err
	}
	out := t.Spec.Info(counts)
	out.AppVersion = t.AppVersion
	return out, nil
}

// List is Store.List for who.
func (r *Records) List(ctx context.Context, artifactID, typ string, q records.Query, who RecordActor) (core.RecordPage, error) {
	t, _, err := r.open(ctx, artifactID, typ, who, false)
	if err != nil {
		return core.RecordPage{}, err
	}
	return r.store.List(ctx, t, typ, q)
}

// Get is Store.Get for who.
func (r *Records) Get(ctx context.Context, artifactID, typ, id string, who RecordActor) (core.RecordItem, error) {
	t, _, err := r.open(ctx, artifactID, typ, who, false)
	if err != nil {
		return core.RecordItem{}, err
	}
	return r.store.Get(ctx, t, typ, id)
}

// Add is Store.Add for who.
func (r *Records) Add(ctx context.Context, artifactID, typ string, w core.RecordWrite, who RecordActor) (core.RecordItem, error) {
	t, actor, err := r.open(ctx, artifactID, typ, who, true)
	if err != nil {
		return core.RecordItem{}, err
	}
	item, err := r.store.Add(ctx, t, typ, w)
	if err == nil {
		r.wrote(ctx, t, typ, "add", item.ID, item.Title, actor, who)
	}
	return item, err
}

// Change is Store.Change for who.
func (r *Records) Change(ctx context.Context, artifactID, typ, id string, w core.RecordWrite, who RecordActor) (core.RecordItem, error) {
	t, actor, err := r.open(ctx, artifactID, typ, who, true)
	if err != nil {
		return core.RecordItem{}, err
	}
	item, err := r.store.Change(ctx, t, typ, id, w)
	if err == nil {
		r.wrote(ctx, t, typ, "change", item.ID, item.Title, actor, who)
	}
	return item, err
}

// Remove is Store.Remove for who. A run and a chat need that a person allowed the delete, else the error is ErrNeedsApproval or ErrApprovalDenied.
func (r *Records) Remove(ctx context.Context, artifactID, typ, id string, ifRevision *int64, who RecordActor) (core.RecordRemoved, error) {
	t, actor, err := r.open(ctx, artifactID, typ, who, true)
	if err != nil {
		return core.RecordRemoved{}, err
	}
	if who.Viewer == nil && who.Caller.needsDeleteGrant() && r.apps.approvals != nil {
		need := Needs{Destructive: []string{KindRecord + "." + typ + ".remove"}}
		if err := r.apps.approvals.Check(ctx, artifactID, need); err != nil {
			return core.RecordRemoved{}, err
		}
	}
	old, getErr := r.store.Get(ctx, t, typ, id) // the title is gone after the remove
	out, err := r.store.Remove(ctx, t, typ, id, ifRevision)
	if err == nil {
		title := id
		if getErr == nil {
			title = old.Title
		}
		r.wrote(ctx, t, typ, "remove", id, title, actor, who)
	}
	return out, err
}

// Aggregate is Store.Aggregate for who.
func (r *Records) Aggregate(ctx context.Context, artifactID, typ string, q records.AggQuery, who RecordActor) (core.RecordAggregate, error) {
	t, _, err := r.open(ctx, artifactID, typ, who, false)
	if err != nil {
		return core.RecordAggregate{}, err
	}
	return r.store.Aggregate(ctx, t, typ, q)
}

func (l *recordLimiter) allow(artifactID, viewer string, write bool) error {
	kind, n := "read", recordReads
	if write {
		kind, n = "write", recordWrites
	}
	return l.Allow(kind+"|"+artifactID+"|"+viewer, n, time.Minute)
}

// DBGet is Get for the db capability of a page: a doc is the fields object.
func (r *Records) DBGet(ctx context.Context, artifactID string, v *artifacts.AppViewer, typ, id string) (*artifacts.DBRecord, error) {
	item, err := r.Get(ctx, artifactID, typ, id, RecordActor{Viewer: v})
	if errors.Is(err, records.ErrNotFound) {
		return nil, nil
	}
	if err != nil {
		return nil, dbError(typ, err)
	}
	out, err := dbRecord(item)
	return &out, err
}

// DBPut replaces all fields of a record, or adds it with the key as its id. ifRevision is that of Store.Put.
func (r *Records) DBPut(ctx context.Context, artifactID string, v *artifacts.AppViewer, typ, id string, doc json.RawMessage, ifRevision int64) (artifacts.DBRecord, error) {
	var fields map[string]json.RawMessage
	switch {
	case id == "": // an add with no id makes one
		return artifacts.DBRecord{}, &artifacts.InvalidError{Fields: []artifacts.FieldError{{Field: "key", Message: "is required"}}}
	case json.Unmarshal(doc, &fields) != nil || fields == nil:
		return artifacts.DBRecord{}, &artifacts.InvalidError{Fields: []artifacts.FieldError{{Field: "doc", Message: "must be an object of fields"}}}
	}
	who := RecordActor{Viewer: v}
	t, actor, err := r.open(ctx, artifactID, typ, who, true)
	if err != nil {
		return artifacts.DBRecord{}, dbError(typ, err)
	}
	item, err := r.store.Put(ctx, t, typ, id, fields, ifRevision)
	if err != nil {
		return artifacts.DBRecord{}, dbError(typ, err)
	}
	op := "change"
	if item.Revision == 1 {
		op = "add"
	}
	r.wrote(ctx, t, typ, op, item.ID, item.Title, actor, who)
	return dbRecord(item)
}

// DBList is List in id order. after is an id.
func (r *Records) DBList(ctx context.Context, artifactID string, v *artifacts.AppViewer, typ, after string, limit int) (artifacts.DBListResult, error) {
	out := artifacts.DBListResult{Items: []artifacts.DBRecord{}}
	q := records.Query{Sort: []records.SortKey{{Field: "id"}}, Limit: dbListLimit}
	if limit > 0 {
		q.Limit = limit
	}
	if after != "" {
		q.Where = []records.Cond{{Field: "id", Op: records.OpGt, Value: after}}
	}
	page, err := r.List(ctx, artifactID, typ, q, RecordActor{Viewer: v})
	if err != nil {
		return out, dbError(typ, err)
	}
	for _, item := range page.Items {
		rec, err := dbRecord(item)
		if err != nil {
			return out, err
		}
		out.Items = append(out.Items, rec)
	}
	if page.NextCursor != "" {
		out.NextAfter = out.Items[len(out.Items)-1].Key
	}
	return out, nil
}

// DBDelete is Remove with no revision check.
func (r *Records) DBDelete(ctx context.Context, artifactID string, v *artifacts.AppViewer, typ, id string) (bool, error) {
	_, err := r.Remove(ctx, artifactID, typ, id, nil, RecordActor{Viewer: v})
	if errors.Is(err, records.ErrNotFound) {
		return false, nil
	}
	if err != nil {
		return false, dbError(typ, err)
	}
	return true, nil
}

// dbRecord is a record as the db capability of a page gives it.
func dbRecord(item core.RecordItem) (artifacts.DBRecord, error) {
	doc, err := json.Marshal(item.Fields)
	if err != nil {
		return artifacts.DBRecord{}, err
	}
	at, err := time.Parse(time.RFC3339, item.UpdatedAt)
	return artifacts.DBRecord{Collection: item.Type, Key: item.ID, Doc: doc, Revision: item.Revision, UpdatedAt: at}, err
}

// dbError gives an error of the records as the bridge of a page knows it.
func dbError(typ string, err error) error {
	var invalid *core.InvalidError
	var revision *records.RevisionError
	var used *records.InUseError
	switch {
	case errors.Is(err, records.ErrNoType):
		return &artifacts.NotDeclaredError{Capability: string(artifacts.CapDB), Name: typ}
	case errors.As(err, &invalid):
		out := &artifacts.InvalidError{}
		for _, f := range invalid.Fields {
			if f.Field == "id" {
				f.Field = "key"
			} else if name, ok := strings.CutPrefix(f.Field, "fields."); ok {
				f.Field = "doc." + name
			}
			out.Fields = append(out.Fields, f)
		}
		return out
	case errors.As(err, &revision):
		return &artifacts.RevisionError{Revision: revision.Revision}
	case errors.As(err, &used):
		return &artifacts.BridgeError{Code: core.CodeInUse, Message: used.Error(),
			Details: map[string]any{"type": used.Type, "field": used.Field, "count": used.Count}}
	case errors.Is(err, ErrNeedsApproval):
		return &artifacts.BridgeError{Code: core.CodeNeedsApproval, Message: "A change of the stored data waits for approval in the Inbox."}
	}
	return err
}

// HasRecords reports whether the app has a record type.
func (m Manifest) HasRecords() bool { return len(m.Records.Types()) > 0 }

// recordsPath is the file that holds the records of an app.
func (m Manifest) recordsPath(artifactID string) string {
	return filepath.Join(home.AppDataDir(artifactID), m.Data.Database)
}

// MigrationNeed is the part of the change of the tables that a person must allow. It is nil when the change only adds.
func (r *Records) MigrationNeed(ctx context.Context, artifactID string, m Manifest) (*MigrationNeed, error) {
	if m.Records.IsZero() {
		return nil, nil // a save cannot drop the whole block, so there are no tables
	}
	plan, errs, err := r.plan(ctx, artifactID, m)
	if err != nil || len(errs) > 0 || !plan.Destructive {
		return nil, err // a refused plan asks nothing: Migrate reports it
	}
	return migrationNeed(plan), nil
}

// Migrate applies the change of the tables of the installed version. A destructive change needs the allow of a person, else the error is ErrNeedsApproval.
func (r *Records) Migrate(ctx context.Context, a App) error { //nolint:gocyclo // one migration: the plan, the apply, and the report
	// With an install error, the code of the last version still runs on its tables.
	if a.InstallError != "" || a.Manifest.Records.IsZero() {
		return nil
	}
	// Also before an approval: a copy is made again from the records.
	if r.snapshots != nil {
		r.snapshots.prune(ctx, a)
	}
	plan, errs, err := r.plan(ctx, a.ArtifactID, a.Manifest)
	if err == nil && len(errs) > 0 {
		err = &records.SpecError{Fields: errs}
	}
	changed := err == nil && (plan.FromHash != plan.ToHash || len(plan.Steps) > 0)
	if changed {
		allowed := plan.Destructive && r.apps.approvals != nil &&
			r.apps.approvals.Check(ctx, a.ArtifactID, Needs{Migration: migrationNeed(plan)}) == nil
		if r.apps.points != nil && len(plan.Steps) > 0 && (allowed || !plan.Destructive) {
			_, err = r.apps.points.Take(ctx, a, PointMigration)
		}
		if err == nil {
			var base records.Reader
			if base, _, err = r.people(ctx, a); err == nil {
				_, err = r.migrator.Apply(ctx, a.Manifest.recordsPath(a.ArtifactID), a.Manifest.Records, a.Version, base.Main, allowed)
			}
			if err == nil {
				err = r.SyncPeople(ctx, a)
			}
		}
	}
	if errors.Is(err, records.ErrDestructive) {
		return ErrNeedsApproval
	}
	r.mu.Lock()
	if err != nil {
		r.failed[a.ArtifactID] = err.Error()
	} else {
		delete(r.failed, a.ArtifactID)
	}
	r.mu.Unlock()
	switch {
	case err != nil:
		r.log.WarnContext(ctx, "app.records_migration_failed", "artifact_id", a.ArtifactID, "name", a.Name, "version", a.Version, "error", err.Error())
		ev := store.BusEvent{Topic: "app.records_migration_failed", Entity: approvalEntity, EntityID: a.ArtifactID, Action: "records_migration_failed",
			Revision: a.Revision, Attrs: map[string]any{"workspace": a.Workspace, "version": a.Version}}
		if _, busErr := r.apps.st.AppendEntity(ctx, func(*sql.Tx) error { return nil }, ev); busErr != nil {
			r.log.WarnContext(ctx, "app records event", "artifact_id", a.ArtifactID, "err", busErr)
		}
	case changed:
		r.hub.CloseApp(a.ArtifactID, core.CloseNewVersion)
		r.log.InfoContext(ctx, "app.records_migrated", "artifact_id", a.ArtifactID, "name", a.Name, "version", a.Version, "steps", len(plan.Steps))
	}
	return err
}

// SyncPeople writes the people of the workspace into the records of an app with code. Its runtime package checks an owner and a person field against them.
func (r *Records) SyncPeople(ctx context.Context, a App) error {
	if !a.Manifest.HasRecords() || (a.Manifest.Service == nil && len(a.Manifest.Tools) == 0) {
		return nil
	}
	base, _, err := r.people(ctx, a)
	if err != nil || base.People == nil {
		return err
	}
	t, err := r.Target(ctx, a.ArtifactID)
	if errors.Is(err, ErrNeedsApproval) {
		return nil
	}
	if err != nil {
		return err
	}
	return r.store.SetPeople(ctx, t.Path, base.People, base.Main)
}

// Target gives the file and the types of the records of an app. Its Reader is zero: the caller sets who reads. Errors: artifacts.ErrNotFound, ErrNeedsApproval when the tables are not those of the version.
func (r *Records) Target(ctx context.Context, artifactID string) (records.Target, error) {
	if r.fixed != nil {
		t := *r.fixed
		t.Reader = records.Reader{Admin: true}
		return t, nil
	}
	a, err := r.apps.Get(ctx, artifactID)
	if err != nil {
		return records.Target{}, err
	}
	if !a.Manifest.HasRecords() {
		return records.Target{}, artifacts.ErrNotFound
	}
	path := a.Manifest.recordsPath(artifactID)
	applied, version, err := r.migrator.Applied(ctx, path)
	if err == nil && applied.NeedsOwner() { // tables from before the owner column: no save need come
		var base records.Reader
		if base, _, err = r.people(ctx, a); err == nil {
			_, err = r.migrator.Apply(ctx, path, applied, version, base.Main, false)
		}
		if err == nil {
			applied, version, err = r.migrator.Applied(ctx, path)
		}
	}
	if err != nil {
		return records.Target{}, err
	}
	if applied.Hash() != a.Manifest.Records.Hash() {
		back, err := r.migrator.WentBack(ctx, path, a.Manifest.Records)
		if err != nil {
			return records.Target{}, err
		}
		if !back {
			return records.Target{}, ErrNeedsApproval
		}
		applied = a.Manifest.Records
	}
	return records.Target{ArtifactID: artifactID, Path: path, Spec: applied, AppVersion: version}, nil
}

// CloseNetwork closes the live sockets of the viewers of the private network.
func (r *Records) CloseNetwork(artifactID string) { r.hub.CloseApp(artifactID, core.ClosePolicy) }

// Forget closes the sockets and the handle of a deleted app.
func (r *Records) Forget(artifactID string) {
	r.hub.CloseApp(artifactID, core.CloseGone)
	r.pool.Close(home.AppDataDir(artifactID))
	r.mu.Lock()
	delete(r.failed, artifactID)
	r.mu.Unlock()
}

// wrote wakes the live sockets and logs a write, with no content of the record. A write of a run or of the assistant is also a row of the activity.
func (r *Records) wrote(ctx context.Context, t records.Target, typ, op, id, title, actor string, who RecordActor) {
	r.hub.Poke(t.ArtifactID)
	if r.apps == nil {
		return
	}
	x := LogLine{Level: LogInfo, Event: "record.write", Msg: op + " " + typ + " " + id, Trace: TraceFrom(ctx), Op: op, Caller: actor,
		Fields: map[string]any{"type": typ, "id": id}}
	if who.Viewer != nil {
		x.Viewer = who.Viewer.ID()
	}
	r.apps.writeTrebi(ctx, t.ArtifactID, x)
	if who.Viewer != nil || who.Caller.Person {
		return
	}
	rt, _ := t.Spec.Type(typ) // the write passed, so the type is there
	if rt.Scope == records.ScopeEachPerson {
		title = id // each person who sees the app reads the activity
	}
	verb := map[string]string{"add": "Added", "change": "Changed", "remove": "Removed"}[op]
	// The record is written, so a failed row does not fail the call.
	if err := r.apps.RecordActivity(context.WithoutCancel(ctx), t.ArtifactID,
		Activity{Kind: ActivityRecord, Actor: actor, Text: verb + " " + strings.ToLower(rt.Label) + " " + title},
		map[string]any{"agent": actor, "record": typ, "id": id}); err != nil {
		r.log.WarnContext(ctx, "app records activity", "artifact_id", t.ArtifactID, "err", err)
	}
}

// open gives the target of an app to who, with its Reader, and the name of a caller. typ is the type that the call names, or "". The listener already let the viewer in. A caller follows the rule of the tools. Errors: those of Target, ErrNotAllowed, *artifacts.RateLimitError, *core.InvalidError on as.
func (r *Records) open(ctx context.Context, artifactID, typ string, who RecordActor, write bool) (records.Target, string, error) {
	t, err := r.Target(ctx, artifactID)
	if err != nil || r.fixed != nil {
		return t, "", err
	}
	if who.Viewer != nil {
		if write && who.Viewer.ReadOnly {
			return t, "", fmt.Errorf("%w: you can only read the data of this app", artifacts.ErrNotAllowed)
		}
		if err := r.limits.allow(artifactID, who.Viewer.ID(), write); err != nil {
			return t, "", err
		}
	}
	a, err := r.apps.Get(ctx, artifactID)
	if err != nil {
		return t, "", err
	}
	var actor string
	if who.Viewer == nil {
		if actor, err = r.apps.actor(ctx, a, who.Caller); err != nil {
			return t, "", err
		}
	}
	if rt, ok := t.Spec.Type(typ); ok && rt.Scope == records.ScopeEachPerson && who.run() && who.As == "" {
		return t, "", invalidAs("is required: the records of " + typ + " belong to one person each")
	}
	t.Reader, err = r.reader(ctx, a, who)
	return t, actor, err
}

// people gives the Reader of nobody in the workspace of a, with its names and its main admin.
func (r *Records) people(ctx context.Context, a App) (records.Reader, audience.People, error) {
	var out records.Reader
	if r.apps == nil || r.apps.viewers == nil || r.apps.viewers.people == nil {
		return out, audience.People{}, nil
	}
	people, err := r.apps.viewers.peopleOf(ctx, a)
	if err != nil && !errors.Is(err, sql.ErrNoRows) { // an app of an absent workspace has no people
		return out, people, err
	}
	out.People = []string{}
	for _, p := range people.Persons() {
		out.People = append(out.People, p.Name)
	}
	if admins := people.AdminNames(); len(admins) > 0 {
		out.Main = admins[0]
	}
	return out, people, nil
}

// reader makes the Reader of who. A user of this machine and the assistant read as an admin, and with As as that person only.
func (r *Records) reader(ctx context.Context, a App, who RecordActor) (records.Reader, error) {
	out, people, err := r.people(ctx, a)
	if err != nil {
		return records.Reader{}, err
	}
	switch c := who.Caller; {
	case who.Viewer != nil:
		out.Person, out.Admin, out.Guest = who.Viewer.Person, who.Viewer.Role == string(audience.RoleAdmin), who.Viewer.Guest
	case c.Chat: // the chat reads what its viewer reads, and takes no As
		var p audience.Person
		var ok bool
		if login, network := strings.CutPrefix(c.Viewer, core.NetworkViewer("")); network {
			p, ok = people.ByLogin(login)
		} else if name, person := strings.CutPrefix(c.Viewer, "person:"); person {
			p, ok = people.Lookup(name)
		} else if c.Viewer == "" || c.Viewer == ownerViewer {
			out.Person, out.Admin = out.Main, true
			return out, nil
		}
		out.Person, out.Admin, out.Guest = p.Name, p.Admin(), !ok
	case c.Name != "": // a phone reads what its person reads, and takes no As
		p, ok := people.Lookup(c.Name)
		out.Person, out.Admin, out.Guest = p.Name, p.Admin(), !ok
	case who.As != "":
		p, ok := people.Lookup(who.As)
		if !ok {
			return out, invalidAs(who.As + " is not a person of this workspace")
		}
		if who.run() {
			if err := r.actsAs(ctx, a, c, p.Name); err != nil {
				return out, err
			}
		}
		out.Person = p.Name
	case !who.run():
		out.Person, out.Admin = out.Main, true
	}
	return out, nil
}

// actsAs checks that the contact rule of the agent of a run allows person.
func (r *Records) actsAs(ctx context.Context, a App, c Caller, person string) error {
	agent, err := r.apps.agentOf(ctx, c.JobID)
	if err != nil {
		return err
	}
	var allowed []string
	if agent != "" {
		if allowed, err = r.apps.agents.AgentPeople(ctx, a.Workspace, agent); err != nil {
			return err
		}
	}
	if !slices.ContainsFunc(allowed, func(n string) bool { return strings.EqualFold(n, person) }) {
		return fmt.Errorf("%w: this agent may not act for %s", artifacts.ErrNotAllowed, person)
	}
	return nil
}

// seesFile reports whether who gets the file p that was sent for a field of typ. A file of an each_person type goes to those who read its record, and before a record names it, to its sender.
func (r *Records) seesFile(ctx context.Context, a App, who RecordActor, typ, field, p, by string) (bool, error) { //nolint:gocyclo // one rule, case by case
	applied, _, err := r.migrator.Applied(ctx, a.Manifest.recordsPath(a.ArtifactID))
	if err != nil {
		return false, err
	}
	// The stricter of the saved version and the tables.
	saved, inSaved := a.Manifest.Records.Type(typ)
	have, inTables := applied.Type(typ)
	gone := !inSaved && !inTables && (a.Manifest.Records.EachPerson() || applied.EachPerson())
	if saved.Scope != records.ScopeEachPerson && have.Scope != records.ScopeEachPerson && !gone {
		return true, nil
	}
	reader, err := r.reader(ctx, a, who)
	if err != nil || reader.Guest || reader.Admin {
		return err == nil && reader.Admin, err
	}
	if !inTables {
		return false, nil
	}
	t, err := r.Target(ctx, a.ArtifactID)
	if err != nil {
		return false, err
	}
	t.Reader = reader
	seen, hidden, err := r.store.Names(ctx, t, typ, field, p)
	if err != nil || seen || hidden {
		return seen, err
	}
	sender := reader.Person
	if who.Viewer == nil {
		if sender, err = r.apps.actor(ctx, a, who.Caller); err != nil {
			return false, err
		}
	}
	return by == sender, nil
}

func invalidAs(message string) error {
	return &core.InvalidError{Fields: []core.FieldError{{Field: "as", Message: message}}}
}

// plan compares the tables of the app with the records of m.
func (r *Records) plan(ctx context.Context, artifactID string, m Manifest) (records.Plan, []core.FieldError, error) {
	applied, _, err := r.migrator.Applied(ctx, m.recordsPath(artifactID))
	if err != nil {
		return records.Plan{}, nil, err
	}
	plan, errs := records.NewPlan(applied, m.Records)
	if len(errs) > 0 {
		// A version that went back keeps the newer columns.
		back, err := r.migrator.WentBack(ctx, m.recordsPath(artifactID), m.Records)
		if back || err != nil {
			return records.Plan{FromHash: plan.FromHash, ToHash: plan.FromHash}, nil, err
		}
	}
	return plan, errs, nil
}

// stage refuses a save of an app whose records change in a way that Trebi does not take.
func (r *Records) stage(ctx context.Context, artifactID string, m Manifest) error {
	old, err := r.apps.Get(ctx, artifactID)
	if errors.Is(err, artifacts.ErrNotFound) {
		return nil
	}
	if err != nil || (old.Manifest.Records.IsZero() && m.Records.IsZero()) {
		return err
	}
	if old.Manifest.HasRecords() && old.Manifest.Data.Database != m.Data.Database {
		return &artifacts.InvalidError{Fields: []artifacts.FieldError{{Field: "manifest.data.database",
			Message: "an app with records keeps its database " + old.Manifest.Data.Database}}}
	}
	_, errs, err := r.plan(ctx, artifactID, m)
	if err == nil && len(errs) > 0 {
		return &artifacts.InvalidError{Fields: errs}
	}
	return err
}

// activate changes the tables after a save. A service stops first when its tables are made again or lose data.
func (r *Records) activate(ctx context.Context, artifactID string) {
	a, err := r.apps.Get(ctx, artifactID)
	if err != nil {
		r.log.WarnContext(ctx, "app records", "artifact_id", artifactID, "err", err)
		return
	}
	plan, _, err := r.plan(ctx, artifactID, a.Manifest)
	rebuilds := slices.ContainsFunc(plan.Steps, func(s records.Step) bool { return s.Kind == records.StepRebuild })
	if err == nil && a.InstallError == "" && (rebuilds || plan.Destructive) && a.Manifest.Service != nil && r.apps.sup != nil {
		r.apps.sup.Halt(ctx, artifactID)
	}
	_ = r.Migrate(ctx, a) // Migrate logs a failure, and a change that waits is not one
}

// view is the records part of the view of an app.
func (r *Records) view(ctx context.Context, a App) *RecordsView {
	v := &RecordsView{Types: []string{}}
	for _, t := range a.Manifest.Records.Types() {
		v.Types = append(v.Types, t.Name)
	}
	if err := r.migrator.Check(ctx, a.Manifest.recordsPath(a.ArtifactID)); err != nil {
		v.Error = err.Error()
		return v
	}
	plan, errs, err := r.plan(ctx, a.ArtifactID, a.Manifest)
	switch {
	case err != nil:
		v.Error = err.Error()
	case len(errs) > 0:
		v.Error = (&records.SpecError{Fields: errs}).Error()
	default:
		v.Pending = plan.Destructive
		r.mu.Lock()
		v.Error = r.failed[a.ArtifactID]
		r.mu.Unlock()
	}
	return v
}

// migrationNeed lists the steps of plan that lose or rename data. The hash names this one change, so an allow does not cover another.
func migrationNeed(plan records.Plan) *MigrationNeed {
	sum := sha256.Sum256([]byte(plan.FromHash + " " + plan.ToHash))
	n := &MigrationNeed{Hash: hex.EncodeToString(sum[:])}
	for _, s := range plan.Steps {
		switch s.Kind {
		case records.StepRenameType, records.StepRenameField, records.StepDropField, records.StepDropType:
			n.Steps = append(n.Steps, s.Text)
		}
	}
	return n
}
