package apps

import (
	"context"
	"encoding/json"
	"errors"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/trebi-ai/trebi/internal/alerts"
	"github.com/trebi-ai/trebi/internal/artifacts"
	"github.com/trebi-ai/trebi/internal/audience"
)

var noticePeople = fakePeople{
	{Name: "Ana", Role: audience.RoleAdmin},
	{Name: "Bo", Role: audience.RoleAdmin},
	{Name: "Emma", Role: audience.RoleMember},
}

func TestNotifierSendsOneItemPerPerson(t *testing.T) {
	ctx := context.Background()
	raiser := &fakeRaiser{}
	r, n, a := noticeRig(t, map[string]any{"to": []string{"admins"}}, userOrigin, raiser)
	ids, err := n.Send(ctx, a, "car-care", Notice{To: []string{"admins"}, Title: "Oil change is due", Link: "#/service/1", Urgent: true})
	if err != nil || len(ids) != 2 || len(raiser.raised) != 2 {
		t.Fatalf("send: %v %v %+v", ids, err, raiser.raised)
	}
	for i, person := range []string{"Ana", "Bo"} {
		o := raiser.raised[i]
		want := alerts.InboxAction{Kind: alerts.ActionOpen, Route: "/apps/car-care/#/service/1", Label: "Open Car care"}
		if o.Kind != alerts.KindAppNotice || o.For.Person != person || o.Title != "Car care: Oil change is due" ||
			!o.Signals.AgentUrgent || len(o.Actions) != 1 || o.Actions[0].Kind != want.Kind || o.Actions[0].Route != want.Route || o.Actions[0].Label != want.Label {
			t.Errorf("item %d: %+v", i, o)
		}
	}
	// The service of an app with notices reaches Trebi.
	if d := (&Supervisor{localURL: "http://127.0.0.1:7433"}).grant(a, "d", EnvOpts{Token: "t"}).Daemon; d != "127.0.0.1:7433" {
		t.Fatalf("the daemon of the grant: %q", d)
	}
	for _, spec := range []map[string]any{{"to": []string{}}, {"to": []string{"record_owner"}}, {"to": []string{"owner"}, "per_hour": 121}} {
		if _, errs := ParseManifest([]byte(notifyFiles(t, spec)["trebi.json"])); len(errs) != 1 {
			t.Errorf("notify %v: %+v", spec, errs)
		}
	}
	rows, err := r.apps.Activity(ctx, a.ArtifactID, ActivityOpts{})
	if err != nil || len(rows) != 2 || rows[1].Text != "Told Ana: Oil change is due" || rows[1].Kind != ActivityNotice {
		t.Fatalf("activity: %+v %v", rows, err)
	}
}

func TestNotifierDedupesKey(t *testing.T) {
	ctx := context.Background()
	inbox := &lateRaiser{}
	r, n, a := noticeRig(t, map[string]any{"to": []string{"everyone"}}, userOrigin, inbox)
	inbox.Service = alerts.New(r.st, alerts.Options{})
	notice := Notice{To: []string{"Emma", "owner"}, Title: "Oil", Key: "oil"}
	first, err := n.Send(ctx, a, "car-care", notice)
	if err != nil {
		t.Fatal(err)
	}
	second, err := n.Send(ctx, a, "car-care", notice)
	if err != nil || !slices.Equal(first, second) {
		t.Fatalf("the second notice: %v %v, want %v", second, err, first)
	}
	page, err := inbox.List(ctx, alerts.ListOpts{})
	if err != nil || len(page.Items) != 3 {
		t.Fatalf("items: %+v %v, want one for each person", page.Items, err)
	}
}

func TestNotifierAppErrors(t *testing.T) {
	ctx := context.Background()
	raiser := &lateRaiser{}
	r, n, a := noticeRig(t, map[string]any{"to": []string{"owner"}}, agentOrigin, raiser)
	inbox := alerts.New(r.st, alerts.Options{})
	raiser.Service = inbox
	for i, msg := range []string{"no oil.", "no fuel"} {
		if err := r.apps.AppLog().Write(ctx, a.ArtifactID, LogLine{Level: LogError, Event: "call.fail", Msg: msg}); err != nil {
			t.Fatal(err)
		}
		if err := n.AppErrors(ctx, a, 10+i); err != nil {
			t.Fatal(err)
		}
	}
	page, err := inbox.List(ctx, alerts.ListOpts{})
	if err != nil {
		t.Fatal(err)
	}
	items := slices.DeleteFunc(page.Items, func(x alerts.InboxItem) bool { return x.AlertKind != string(alerts.KindAppErrors) })
	if len(items) != 1 {
		t.Fatalf("items: %+v", items)
	}
	x, err := inbox.Get(ctx, items[0].ID) // the list has no body
	if err != nil {
		t.Fatal(err)
	}
	if !strings.HasPrefix(x.Title, "Car care has errors") || x.Body != "11 errors in the last 10 minutes. The last one: call.fail: no fuel." {
		t.Fatalf("item: %q %q", x.Title, x.Body)
	}
	if len(x.Actions) != 1 || x.Actions[0].Label != "Open the logs" || x.Actions[0].Route != "/apps/"+a.ArtifactID+"?tab=logs&level=error" {
		t.Fatalf("actions: %+v", x.Actions)
	}
}

// lateRaiser is the real Inbox, set after the rig makes its store.
type lateRaiser struct{ *alerts.Service }

func TestNotifierRefuses(t *testing.T) {
	ctx := context.Background()
	raiser := &fakeRaiser{}
	r, n, a := noticeRig(t, map[string]any{"to": []string{"owner", "Zed"}, "per_hour": 2}, agentOrigin, raiser)
	send := func(to ...string) error {
		_, err := n.Send(ctx, a, "car-care", Notice{To: to, Title: "Oil"})
		return err
	}
	if err := send("owner"); !errors.Is(err, ErrNeedsApproval) {
		t.Fatalf("no grant: %v", err)
	}
	if _, err := r.approvals.Decide(ctx, a.ArtifactID, DecideOpts{}); err != nil {
		t.Fatal(err)
	}
	if err := send("owner"); !errors.Is(err, ErrApprovalDenied) {
		t.Fatalf("denied: %v", err)
	}
	if _, err := r.st.DB().Exec(`UPDATE app_approvals SET state='allowed', granted_json=requested_json`); err != nil {
		t.Fatal(err)
	}
	var invalid *artifacts.InvalidError
	if _, err := n.Send(ctx, a, "car-care", Notice{To: []string{"owner"}, Link: "../other/"}); !errors.As(err, &invalid) || len(invalid.Fields) != 2 {
		t.Fatalf("no title and a link that leaves the app: %v", err)
	}
	if err := send("Zed"); !errors.Is(err, ErrPersonUnknown) || !errors.As(err, &invalid) {
		t.Fatalf("an unknown person: %v", err)
	}
	now := time.Now()
	n.now = func() time.Time { return now }
	for range 2 {
		if err := send("owner"); err != nil {
			t.Fatal(err)
		}
	}
	var rate *artifacts.RateLimitError
	if err := send("owner"); !errors.Is(err, ErrNoticeLimit) || !errors.As(err, &rate) || rate.RetryAfter != time.Hour {
		t.Fatalf("over the limit: %v", err)
	}
	now = now.Add(time.Hour)
	if err := send("owner"); err != nil {
		t.Fatalf("after one hour: %v", err)
	}
	// With no app owner, owner is the admins.
	if got := raiser.raised[0].For.Person + " " + raiser.raised[1].For.Person; got != "Ana Bo" {
		t.Fatalf("owner: %q", got)
	}
}

func notifyFiles(t *testing.T, notify map[string]any) map[string]string {
	t.Helper()
	raw, err := json.Marshal(map[string]any{"schema": "trebi-app/1", "kind": "app", "title": "Car care", "entry": "index.html",
		"description": "The service dates of the car", "capabilities": map[string]any{"notify": notify}})
	if err != nil {
		t.Fatal(err)
	}
	return map[string]string{"trebi.json": string(raw), "index.html": "<!doctype html><title>Car</title>"}
}

// noticeRig is a notifier over one app that a person saved with o.
func noticeRig(t *testing.T, notify map[string]any, o artifacts.Origin, raiser noticeRaiser) (*approvalRig, *Notifier, App) {
	t.Helper()
	r := newApprovalRig(t, false, nil)
	v, err := saveAs(r.appServices, "ws1", "car-care", notifyFiles(t, notify), o)
	if err != nil {
		t.Fatal(err)
	}
	a, err := r.apps.Get(context.Background(), v.ArtifactID)
	if err != nil {
		t.Fatal(err)
	}
	return r, NewNotifier(r.apps, noticePeople, raiser, r.approvals), a
}
