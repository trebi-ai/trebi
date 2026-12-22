package apps

import (
	"context"
	"encoding/json"
	"testing"
	"time"

	core "github.com/trebi-ai/trebi-artifacts"

	"github.com/trebi-ai/trebi/internal/artifacts"
)

const carReminder = `{"record":"service","date":"next_due","before":"7d","to":"owner","text":"{kind} for {car.name} is due on {next_due}","when":"done_on:empty:true"}`

type reminderRig struct {
	t      *testing.T
	r      *approvalRig
	rec    *Records
	rem    *Reminders
	raiser *fakeRaiser
	id     string
	now    time.Time
}

func (x *reminderRig) add(typ string, fields map[string]string) string {
	x.t.Helper()
	item, err := x.rec.Add(context.Background(), x.id, typ, recordWrite(fields), RecordActor{Caller: Caller{Person: true}})
	if err != nil {
		x.t.Fatal(err)
	}
	return item.ID
}

func (x *reminderRig) change(id string, fields map[string]string) {
	x.t.Helper()
	if _, err := x.rec.Change(context.Background(), x.id, "service", id, recordWrite(fields), RecordActor{Caller: Caller{Person: true}}); err != nil {
		x.t.Fatal(err)
	}
}

// follow reads the changes, and gives the due times that wait.
func (x *reminderRig) follow() []ReminderDue {
	x.t.Helper()
	ctx := context.Background()
	a, err := x.r.apps.Get(ctx, x.id)
	if err == nil {
		err = x.rem.Follow(ctx, a)
	}
	if err != nil {
		x.t.Fatal(err)
	}
	next, err := x.rem.Next(ctx, x.id, RecordActor{Caller: Caller{Person: true}}, 50)
	if err != nil {
		x.t.Fatal(err)
	}
	return next
}

func (x *reminderRig) fire(at time.Time, want int) {
	x.t.Helper()
	x.now = at
	n, err := x.rem.FireDue(context.Background(), at, 50)
	if err != nil || n != want {
		x.t.Fatalf("fire at %s: %d %v, want %d", at, n, err, want)
	}
}

// due is 7 days before 2027-01-10 at 09:00 in Paris.
var carDue = time.Date(2027, 1, 3, 8, 0, 0, 0, time.UTC)

func TestReminderFollowsRecords(t *testing.T) {
	x := newReminderRig(t, userOrigin)
	old := x.add("service", map[string]string{"kind": "Old", "next_due": "2026-12-02"})
	id := x.add("service", map[string]string{"kind": "Oil", "next_due": "2027-01-10"})
	if next := x.follow(); len(next) != 1 || next[0].RecordID != id || next[0].Title != "Oil" || !next[0].DueAt.Equal(carDue) {
		t.Fatalf("a time in the past at first sight makes no reminder (%s): %+v", old, next)
	}
	x.change(id, map[string]string{"next_due": "2027-02-10"})
	if next := x.follow(); len(next) != 1 || !next[0].DueAt.Equal(carDue.AddDate(0, 1, 0)) {
		t.Fatalf("the date moves the reminder: %+v", next)
	}
	x.change(id, map[string]string{"done_on": "2026-12-01"})
	if next := x.follow(); len(next) != 0 {
		t.Fatalf("a record that does not pass `when`: %+v", next)
	}
	id = x.add("service", map[string]string{"kind": "Tires", "next_due": "2027-01-10"})
	x.follow()
	if _, err := x.rec.Remove(context.Background(), x.id, "service", id, nil, RecordActor{Caller: Caller{Person: true}}); err != nil {
		t.Fatal(err)
	}
	if next := x.follow(); len(next) != 0 {
		t.Fatalf("a removed record: %+v", next)
	}
}

func TestReminderFiresOnce(t *testing.T) {
	x := newReminderRig(t, userOrigin)
	car := x.add("car", map[string]string{"name": "Civic"})
	id := x.add("service", map[string]string{"kind": "Oil", "car": car, "next_due": "2027-01-10"})
	x.follow()
	x.fire(carDue.Add(-time.Minute), 0)
	x.fire(carDue, 1)
	x.fire(carDue.Add(time.Minute), 0)
	// One item for each of the two admins.
	if len(x.raiser.raised) != 2 {
		t.Fatalf("items: %+v", x.raiser.raised)
	}
	got := x.raiser.raised[0]
	if got.Title != "Car care: Oil for Civic is due on 10 January 2027" || got.Actions[0].Route != "/apps/car-care/#/service/"+id {
		t.Fatalf("notice: %+v", got)
	}
	x.change(id, map[string]string{"next_due": "2027-03-10"})
	if next := x.follow(); len(next) != 1 {
		t.Fatalf("a new date waits again: %+v", next)
	}
}

func TestReminderMissedAfterDowntime(t *testing.T) {
	x := newReminderRig(t, userOrigin)
	x.add("service", map[string]string{"kind": "Oil", "next_due": "2027-01-10"})
	x.follow()
	x.fire(time.Date(2027, 1, 13, 12, 0, 0, 0, time.UTC), 0)
	if next := x.follow(); len(next) != 0 || len(x.raiser.raised) != 0 {
		t.Fatalf("missed: %+v %+v", next, x.raiser.raised)
	}
}

func TestReminderWaitsForApproval(t *testing.T) {
	x := newReminderRig(t, agentOrigin)
	x.add("service", map[string]string{"kind": "Oil", "next_due": "2027-01-10"})
	x.follow()
	x.fire(carDue, 0)
	if next := x.follow(); len(next) != 1 {
		t.Fatalf("the reminder waits: %+v", next)
	}
	if _, err := x.r.approvals.Decide(context.Background(), x.id, DecideOpts{Allow: true}); err != nil {
		t.Fatal(err)
	}
	x.fire(carDue.Add(time.Hour), 1)
}

func TestRebuildDropsRemovedReminder(t *testing.T) {
	x := newReminderRig(t, userOrigin)
	x.add("service", map[string]string{"kind": "Oil", "next_due": "2027-01-10"})
	x.follow()
	on := `{"name":"on-day","record":"service","date":"next_due","to":"owner","text":"{kind}"}`
	nextVersion(t, x.r.appServices, x.id, carFiles(on), userOrigin)
	if next := x.follow(); len(next) != 1 || next[0].Reminder != "on-day" {
		t.Fatalf("after the new version: %+v", next)
	}
	view, err := x.r.apps.View(context.Background(), x.id)
	if err != nil || len(view.Reminders) != 1 || len(view.Reminders[0].Next) != 1 {
		t.Fatalf("view: %+v %v", view.Reminders, err)
	}
}

func TestReminderToRecordOwner(t *testing.T) {
	x := newReminderRig(t, userOrigin)
	x.r.apps.WithPeople(noticePeople)
	nextVersion(t, x.r.appServices, x.id, carFiles(`{"name":"mine","record":"service","date":"next_due","to":"record_owner","text":"{kind}"}`), userOrigin)
	if _, err := x.rec.Add(context.Background(), x.id, "service", recordWrite(map[string]string{"kind": "Oil", "next_due": "2027-01-10"}), person("Emma")); err != nil {
		t.Fatal(err)
	}
	next := x.follow()
	if len(next) != 1 {
		t.Fatalf("%+v", next)
	}
	x.fire(next[0].DueAt, 1)
	if len(x.raiser.raised) != 1 || x.raiser.raised[0].For.Person != "Emma" {
		t.Fatalf("%+v", x.raiser.raised)
	}
}

func carFiles(reminders string) map[string]string {
	return map[string]string{"index.html": "<!doctype html><title>Car</title>", "trebi.json": `{"schema":"trebi-app/1","kind":"app","title":"Car care",
		"description":"The service dates of the car","entry":"index.html","records":{
		"car":{"title":"name","fields":{"name":{"type":"text"}}},
		"service":{"title":"kind","fields":{"kind":{"type":"text"},"car":{"type":"link","to":"car"},"next_due":{"type":"date"},"done_on":{"type":"date"}}}},
		"reminders":[` + reminders + `]}`}
}

func newReminderRig(t *testing.T, o artifacts.Origin) *reminderRig {
	t.Helper()
	r := newApprovalRig(t, false, nil)
	rec := r.withRecords(t)
	r.approvals.WithMigrations(rec)
	v, err := saveAs(r.appServices, "ws1", "car-care", carFiles(carReminder), o)
	if err != nil {
		t.Fatal(err)
	}
	x := &reminderRig{t: t, r: r, rec: rec, raiser: &fakeRaiser{}, id: v.ArtifactID, now: time.Date(2026, 12, 1, 12, 0, 0, 0, time.UTC)}
	x.rem = NewReminders(r.apps, NewNotifier(r.apps, noticePeople, x.raiser, r.approvals), NewChangeFeed(r.apps, rec.pool),
		func() string { return "Europe/Paris" })
	x.rem.now = func() time.Time { return x.now }
	r.apps.WithReminders(x.rem)
	return x
}

func recordWrite(fields map[string]string) core.RecordWrite {
	w := core.RecordWrite{Fields: map[string]json.RawMessage{}}
	for k, v := range fields {
		w.Fields[k], _ = json.Marshal(v)
	}
	return w
}
