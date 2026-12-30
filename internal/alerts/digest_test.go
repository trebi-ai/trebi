package alerts_test

import (
	"context"
	"errors"
	"fmt"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/trebi-ai/trebi/internal/alerts"
	"github.com/trebi-ai/trebi/internal/notify"
)

func (f *railFixture) notify(t *testing.T, n alerts.Notice) []string {
	t.Helper()
	n.Workspace = "ws"
	ids, err := f.svc.Notify(context.Background(), n)
	if err != nil {
		t.Fatal(err)
	}
	return ids
}

// TestDigestTwoTimes: a digest goes out at each time of the person, with
// the news since the last one and with each item that still waits. With
// nothing new, no digest goes out.
func TestDigestTwoTimes(t *testing.T) {
	t.Parallel()
	f := newRailFixture(t, digestRail(), fakePhones{}, yes)
	f.raise(t, alerts.KindWaiting, alerts.Signals{})
	f.notify(t, alerts.Notice{Title: "The first news", To: []string{"fritz"}})
	f.advance(59 * time.Minute)
	if mails := f.w.sent(); len(mails) != 0 {
		t.Fatalf("a mail before the time: %+v", mails)
	}
	f.advance(time.Minute) // 13:00
	mails := f.w.sent()
	if len(mails) != 1 || mails[0].Subject != "Trebi: 1 waits for you, 1 new to read" || !strings.Contains(mails[0].Text, "The first news") {
		t.Fatalf("the first digest: %+v", mails)
	}
	f.notify(t, alerts.Notice{Title: "The second news", To: []string{"Fritz"}})
	f.advance(5 * time.Hour) // 18:00
	mails = f.w.sent()
	if len(mails) != 2 || !strings.Contains(mails[1].Text, "The second news") || strings.Contains(mails[1].Text, "The first news") ||
		!strings.Contains(mails[1].Text, "1 waits for you") {
		t.Fatalf("the second digest: %+v", mails)
	}
	f.advance(24 * time.Hour) // nothing new
	if mails = f.w.sent(); len(mails) != 2 {
		t.Fatalf("a digest with nothing new: %+v", mails[2:])
	}
}

// TestDigestSkipsSeen: news that the person saw is not in the digest.
func TestDigestSkipsSeen(t *testing.T) {
	t.Parallel()
	f := newRailFixture(t, digestRail(), fakePhones{}, yes)
	ids := f.notify(t, alerts.Notice{Title: "Seen news", To: []string{"Fritz"}})
	if err := f.svc.MarkSeen(context.Background(), ids[0], "Fritz", notify.ViaApp); err != nil {
		t.Fatal(err)
	}
	f.advance(time.Hour)
	if mails := f.w.sent(); len(mails) != 0 {
		t.Fatalf("a digest of seen news: %+v", mails)
	}
}

// TestDigestOnePerAddress: one person in two workspaces gets one digest.
func TestDigestOnePerAddress(t *testing.T) {
	t.Parallel()
	people := household()
	for _, ws := range []string{"ws", "ws2"} {
		p := people.byWS["ws"][0]
		p.Notify = digestRail()
		people.byWS[ws][0] = p
	}
	f := &railFixture{w: &sendWorker{token: "test-token-0000"}, now: time.Date(2026, 12, 20, 12, 0, 0, 0, time.UTC)}
	f.svc, f.st = railSvcLayers(t, alerts.Options{People: people, Now: func() time.Time { return f.now }}, testLayers{}, f.w, nil)
	for i, ws := range []string{"ws", "ws2"} {
		if _, err := f.svc.Notify(context.Background(), alerts.Notice{Workspace: ws, Title: fmt.Sprintf("News %d", i), To: []string{"Fritz"}}); err != nil {
			t.Fatal(err)
		}
	}
	f.advance(time.Hour)
	mails := f.w.sent()
	if len(mails) != 1 || !strings.Contains(mails[0].Text, "News 0") || !strings.Contains(mails[0].Text, "News 1") {
		t.Fatalf("digests: %+v", mails)
	}
}

// TestDigestCut: a part shows five lines, then the count of the rest. A
// digest that a person asks for now goes out one time.
func TestDigestCut(t *testing.T) {
	t.Parallel()
	f := newRailFixture(t, digestRail(), fakePhones{}, yes)
	for i := range 8 {
		f.notify(t, alerts.Notice{Title: fmt.Sprintf("News %d", i), To: []string{"Fritz"}})
		f.now = f.now.Add(time.Second)
	}
	d, err := f.svc.Digest(context.Background(), "")
	if err != nil {
		t.Fatal(err)
	}
	if d.Person != "Fritz" || d.To != "fritz@x.io" || d.Empty || len(d.Parts) != 1 || len(d.Parts[0].Lines) != 5 ||
		d.Parts[0].Lines[0].Title != "News 7" || d.Parts[0].More != "3 more: Trebi 3" {
		t.Fatalf("digest: %+v", d)
	}
	if len(f.w.sent()) != 0 {
		t.Fatal("show sent a mail")
	}
	if _, err := f.svc.SendDigestNow(context.Background(), "fritz"); err != nil {
		t.Fatal(err)
	}
	f.advance(time.Hour)
	if mails := f.w.sent(); len(mails) != 1 {
		t.Fatalf("mails: %+v", mails)
	}
	if _, err := f.svc.Digest(context.Background(), "nobody"); !errors.Is(err, alerts.ErrNotFound) {
		t.Fatalf("an unknown person: %v", err)
	}
}

// TestNotifySend: news goes to the people that it names, waits for the
// digest, and sends a push only when it is urgent. A key replaces the open
// item.
func TestNotifySend(t *testing.T) {
	t.Parallel()
	f := newRailFixture(t, nil, fakePhones{"fritz": {phone("cli_f1")}}, yes)
	ctx := context.Background()
	first := f.notify(t, alerts.Notice{Title: "Price list", Text: "# New\n\n- a\x07\n- b", Key: "prices", To: []string{"Fritz", "fritz"}, ArtifactID: "art_1"})
	f.tick()
	if len(first) != 1 || len(f.pushes()) != 0 || railRowOf(t, f.st, first[0], "Fritz").state != alerts.RailDaily {
		t.Fatalf("ids %v pushes %+v", first, f.pushes())
	}
	item, err := f.svc.Get(ctx, first[0])
	if err != nil {
		t.Fatal(err)
	}
	if item.Body != "# New\n\n- a\n- b" || item.NeedsAction || len(item.Actions) != 1 || item.Actions[0].Route != "/artifacts/art_1" {
		t.Fatalf("item: %+v", item)
	}
	second := f.notify(t, alerts.Notice{Title: "Price list 2", Key: "prices", To: []string{"Fritz"}, Urgent: true})
	f.tick()
	if len(f.pushes()) != 1 {
		t.Fatalf("an urgent notice: pushes %+v", f.pushes())
	}
	if old, _ := f.svc.Get(ctx, first[0]); !old.Done || second[0] == first[0] {
		t.Fatalf("the key did not replace the item: %+v", old)
	}
	for name, bad := range map[string]alerts.Notice{
		"no title":       {},
		"a long title":   {Title: strings.Repeat("x", 121)},
		"a long text":    {Title: "x", Text: strings.Repeat("x", 10_001)},
		"another person": {Title: "x", To: []string{"Nobody"}},
	} {
		bad.Workspace = "ws"
		if _, err := f.svc.Notify(ctx, bad); !errors.Is(err, alerts.ErrInvalid) {
			t.Errorf("%s: %v", name, err)
		}
	}
}

// TestInboxViews: a waiting item needs the person, and a failure and news
// are updates. The label is the source of an item.
func TestInboxViews(t *testing.T) {
	t.Parallel()
	f := newRailFixture(t, digestRail(), fakePhones{}, yes)
	ctx := context.Background()
	waiting := f.raise(t, alerts.KindWaiting, alerts.Signals{})
	f.raise(t, alerts.KindRunFailed, alerts.Signals{})
	f.notify(t, alerts.Notice{Title: "News", To: []string{"Fritz"}})
	list := func(view alerts.InboxView) *alerts.InboxPage {
		page, err := f.svc.List(ctx, alerts.ListOpts{InboxFilter: alerts.InboxFilter{View: view}, Limit: 50})
		if err != nil {
			t.Fatal(err)
		}
		return &page
	}
	needs, updates := list(alerts.ViewNeeds), list(alerts.ViewUpdates)
	if len(needs.Items) != 1 || needs.Items[0].ID != waiting || len(updates.Items) != 2 {
		t.Fatalf("needs %+v\nupdates %+v", needs.Items, updates.Items)
	}
	if c := needs.Counts; c.Needs != 1 || c.NeedsUnread != 1 || c.Updates != 2 || c.UpdatesUnread != 2 {
		t.Fatalf("counts: %+v", c)
	}
	for _, it := range updates.Items {
		if it.Label != "Trebi" || it.Headline == "" {
			t.Errorf("label %q headline %q", it.Label, it.Headline)
		}
	}
	if _, err := f.svc.List(ctx, alerts.ListOpts{InboxFilter: alerts.InboxFilter{View: "nope"}}); err == nil {
		t.Error("an unknown view: want an error")
	}
}

// digestRail is an order with the digest only, at two times in UTC.
func digestRail() *notify.Rail {
	return &notify.Rail{Order: []notify.RailStep{{Via: notify.ViaEmail, Daily: true}}, DailyAt: "13:00, 18:00",
		Quiet: &notify.Quiet{From: "22:00", To: "07:00", Zone: "UTC"}}
}

// TestNoticeOf: a run finds the notice that it made, also after a person
// closed it. It does not find the notice of another run or of another key.
func TestNoticeOf(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	f := newRailFixture(t, digestRail(), fakePhones{}, yes)
	ids := f.notify(t, alerts.Notice{Title: "Done", RunID: "run_1", Key: "step:run_1:tell", To: []string{"Fritz"}})
	f.notify(t, alerts.Notice{Title: "Done", RunID: "run_1", Key: "step:run_1:tell-more", To: []string{"Fritz"}})
	check := func(run, key string, want []string) {
		t.Helper()
		if got, err := f.svc.NoticeOf(ctx, run, key); err != nil || !slices.Equal(got, want) {
			t.Fatalf("items of %s %s = %v, err %v, want %v", run, key, got, err, want)
		}
	}
	check("run_1", "step:run_1:tell", ids)
	check("run_2", "step:run_1:tell", nil)
	check("run_1", "step:run_1", nil)
	if err := f.svc.ResolveSubject(ctx, "notice/ws//step:run_1:tell/fritz", alerts.DoneBySystem); err != nil {
		t.Fatal(err)
	}
	if it, err := f.svc.Get(ctx, ids[0]); err != nil || !it.Done {
		t.Fatalf("the item is open: %+v %v", it, err)
	}
	check("run_1", "step:run_1:tell", ids)
}
