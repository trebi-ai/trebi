package alerts_test

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"maps"
	"reflect"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/trebi-ai/trebi/internal/alerts"
	"github.com/trebi-ai/trebi/internal/audience"
	"github.com/trebi-ai/trebi/internal/email"
	"github.com/trebi-ai/trebi/internal/mobile"
	"github.com/trebi-ai/trebi/internal/store"
	"github.com/trebi-ai/trebi/internal/waittest"
	"github.com/trebi-ai/trebi/internal/workspaces"
)

// fakePeople is a PeopleSource with set answers: the persons by workspace,
// the people of an agent by name, the people of a place, and the people
// that a thread is shared with by conversation id. err is the error of the
// agent and the place lookups.
type fakePeople struct {
	byWS    map[string][]audience.Person
	agents  map[string][]string
	places  map[audience.Place][]string
	threads map[string][]string
	err     error
}

func (f *fakePeople) Persons(_ context.Context, ws string) ([]audience.Person, error) {
	if ws != "" {
		return f.byWS[ws], nil
	}
	var out []audience.Person
	for _, id := range slices.Sorted(maps.Keys(f.byWS)) {
		out = append(out, f.byWS[id]...)
	}
	return out, nil
}

func (f *fakePeople) AgentPeople(_ context.Context, _, agent string) ([]string, error) {
	if f.err != nil {
		return nil, f.err
	}
	names, ok := f.agents[agent]
	if !ok {
		return nil, workspaces.ErrNoAgent
	}
	return names, nil
}

func (f *fakePeople) PlacePeople(_ context.Context, _ string, p audience.Place, conversation string) ([]string, error) {
	if f.err != nil {
		return nil, f.err
	}
	if names, ok := f.threads[conversation]; ok && len(names) > 0 {
		return names, nil
	}
	return f.places[p], nil
}

// fakePhones lists the phones of a person by name, with no regard for case.
type fakePhones map[string][]mobile.Client

func (f fakePhones) ForPerson(_ context.Context, name string) ([]mobile.Client, error) {
	return f[strings.ToLower(name)], nil
}

func (f fakePhones) Pending(context.Context) ([]mobile.PendingPair, error) { return nil, nil }

func (f fakePhones) devices() func() alerts.Devices { return func() alerts.Devices { return f } }

// pairList lists the pairing requests that wait.
type pairList struct {
	fakePhones
	waiting []mobile.PendingPair
}

func (f *pairList) Pending(context.Context) ([]mobile.PendingPair, error) { return f.waiting, nil }

// TestPairInboxItemForAdmins: a request that waits raises one item for the
// admins with its words. The item closes when the request ends, and at the
// next start of the daemon.
func TestPairInboxItemForAdmins(t *testing.T) {
	t.Parallel()
	phones := &pairList{}
	svc, st := testSvc(t, alerts.Options{People: household(), Devices: func() alerts.Devices { return phones }})
	ctx := context.Background()
	open := func() []alerts.InboxItem {
		t.Helper()
		page, err := svc.List(ctx, alerts.ListOpts{InboxFilter: alerts.InboxFilter{AlertKind: string(alerts.KindPhonePair)}})
		if err != nil {
			t.Fatal(err)
		}
		return page.Items
	}
	change := func(action string) {
		svc.HandleEvent(ctx, store.StreamEvent{Topic: mobile.TopicPairPending, ID: "p1", Action: action})
	}
	phones.waiting = []mobile.PendingPair{{ID: "p1", Name: "Pixel", Words: []string{"ocean", "lamp", "tiger"}}}
	change("added")
	items := open()
	if len(items) != 1 || items[0].Title != "A phone asks to pair" {
		t.Fatalf("items = %+v", items)
	}
	item, err := svc.Get(ctx, items[0].ID)
	if err != nil || !strings.Contains(item.Body, "Pixel") || !strings.Contains(item.Body, "ocean lamp tiger") {
		t.Fatalf("item = %+v %v", item, err)
	}
	var people []string
	for _, r := range railRows(t, st, item.ID) {
		people = append(people, r.person)
	}
	if !slices.Equal(people, []string{"Fritz", "Greta"}) {
		t.Fatalf("people = %v", people)
	}
	phones.waiting = nil
	change("denied")
	if items = open(); len(items) != 0 {
		t.Fatalf("after the request ended: %+v", items)
	}

	phones.waiting = []mobile.PendingPair{{ID: "p1", Name: "Pixel", Words: []string{"a", "b", "c"}}}
	change("added")
	run, stop := context.WithCancel(ctx)
	done := make(chan struct{})
	go func() { defer close(done); svc.Run(run) }()
	waittest.Until(t, "the stale item closes", func() bool { return len(open()) == 0 })
	stop()
	<-done
}

// personLister lists the open items of a service.
type personLister struct{ svc *alerts.Service }

func (l personLister) open(t *testing.T) []string {
	t.Helper()
	return l.list(t, alerts.InboxFilter{})
}

func (l personLister) list(t *testing.T, f alerts.InboxFilter) []string {
	t.Helper()
	page, err := l.svc.List(context.Background(), alerts.ListOpts{InboxFilter: f})
	if err != nil {
		t.Fatal(err)
	}
	var out []string
	for _, it := range page.Items {
		out = append(out, it.Title)
	}
	return out
}

// personFixture raises four items: a failure of the workspace for the
// admins, a request for Emma, a request for Fritz, and a harness item with
// no workspace for the admins of each workspace. It also writes an old item
// from before the people of an item, with no people row.
type personFixture struct {
	svc        *alerts.Service
	st         *store.Store
	failure    string
	emmaReq    string
	fritzReq   string
	global     string
	old        string
	fritzPhone string
	done       string
}

func (f personFixture) list(t *testing.T, flt alerts.InboxFilter) []string {
	t.Helper()
	page, err := f.svc.List(context.Background(), alerts.ListOpts{InboxFilter: flt})
	if err != nil {
		t.Fatal(err)
	}
	var out []string
	for _, it := range page.Items {
		out = append(out, it.Title)
	}
	return out
}

// brokenPeople is a PeopleSource whose each lookup fails.
type brokenPeople struct{}

func (*brokenPeople) Persons(context.Context, string) ([]audience.Person, error) {
	return nil, errors.New("store is closed")
}
func (*brokenPeople) AgentPeople(context.Context, string, string) ([]string, error) {
	return nil, errors.New("store is closed")
}
func (*brokenPeople) PlacePeople(context.Context, string, audience.Place, string) ([]string, error) {
	return nil, errors.New("store is closed")
}

func TestItemPeople(t *testing.T) {
	t.Parallel()
	room := audience.Place{Instance: "con_wa", Room: "g1"}
	for _, tc := range []struct {
		name string
		kind alerts.Kind
		who  alerts.For
		want []string
	}{
		{"a failure goes to the admins", alerts.KindRunFailed, alerts.For{}, []string{"Fritz:admin"}},
		{"a failure with an agent still goes to the admins", alerts.KindRunFailed, alerts.For{Agent: "cmo"}, []string{"Fritz:admin"}},
		{"an approval with no names goes to the admins", alerts.KindWaiting, alerts.For{}, []string{"Fritz:admin"}},
		{"an approval of an agent goes to the people of the agent", alerts.KindWaiting, alerts.For{Agent: "cmo"}, []string{"Emma:member", "Fritz:admin"}},
		{"a job of an agent has the people of the agent", alerts.KindAppApproval, alerts.For{Agent: "cmo/alert"}, []string{"Emma:member", "Fritz:admin"}},
		{"an agent with no contacts has the admins", alerts.KindRequest, alerts.For{Agent: "strict"}, []string{"Fritz:admin"}},
		{"an unknown agent gives the admins", alerts.KindRequest, alerts.For{Agent: "nobody"}, []string{"Fritz:admin"}},
		{"a request for a member goes to the member", alerts.KindRequest, alerts.For{Person: "Emma"}, []string{"Emma:member"}},
		{"a request for an admin goes to that admin, by the name of the workspace", alerts.KindRequest, alerts.For{Person: "FRITZ"}, []string{"Fritz:admin"}},
		{"a request for a person the workspace does not hold is a member", alerts.KindRequest, alerts.For{Person: "Zed"}, []string{"Zed:member"}},
		{"a health item for a member goes to the admins", alerts.KindMemoryInvalid, alerts.For{Person: "Emma"}, []string{"Fritz:admin"}},
		{"an approval of a thread goes to the people of the thread", alerts.KindRouteWait, alerts.For{Place: &room}, []string{"Emma:member", "Fritz:admin"}},
		{"a person beats a thread and an agent", alerts.KindRouteWait, alerts.For{Person: "Leo", Place: &room, Agent: "cmo"}, []string{"Leo:member"}},
		{"a thread beats an agent", alerts.KindRouteWait, alerts.For{Place: &room, Agent: "cmo"}, []string{"Emma:member", "Fritz:admin"}},
		{"a thread that is shared names the people it is shared with", alerts.KindRouteWait, alerts.For{Place: &room, Conversation: "conv_shared"}, []string{"Emma:member"}},
		{"a thread with an empty share list has the people in the place", alerts.KindRouteWait, alerts.For{Place: &room, Conversation: "conv_empty"}, []string{"Emma:member", "Fritz:admin"}},
		{"a thread with no people gives the admins", alerts.KindRouteWait, alerts.For{Place: &audience.Place{Instance: "con_wa", Room: "none"}}, []string{"Fritz:admin"}},
		{"a lookup that fails gives the admins", alerts.KindRouteWait, alerts.For{Agent: "cmo"}, []string{"Fritz:admin"}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			people := household()
			if tc.name == "a lookup that fails gives the admins" {
				people.err = errors.New("store is closed")
			}
			svc, _ := testSvc(t, alerts.Options{People: people})
			// A failure raises only for an end reason of its list.
			id, err := svc.Raise(context.Background(), alerts.RaiseOpts{Kind: tc.kind, Subject: "s/" + tc.name, Title: "t", WorkspaceID: "ws", For: tc.who, EndReason: "failed"})
			if err != nil {
				t.Fatal(err)
			}
			item, err := svc.Get(context.Background(), id)
			if err != nil {
				t.Fatal(err)
			}
			if got := peopleNames(item.People); !slices.Equal(got, tc.want) {
				t.Fatalf("people %v, want %v", got, tc.want)
			}
		})
	}
}

// TestItemPeopleWithoutSource: with no People source, an item has no people.
func TestItemPeopleWithoutSource(t *testing.T) {
	t.Parallel()
	svc, _ := testSvc(t, alerts.Options{})
	id, err := svc.Raise(context.Background(), alerts.RaiseOpts{Kind: alerts.KindWaiting, Subject: "run/1", Title: "t"})
	if err != nil {
		t.Fatal(err)
	}
	item, err := svc.Get(context.Background(), id)
	if err != nil || item.People == nil || len(item.People) != 0 {
		t.Fatalf("people %+v, want an empty list (err %v)", item.People, err)
	}
}

// TestInsertPathsWritePeople: each path that inserts an Inbox item writes
// its people in the same transaction. A doctor item has no workspace and
// names the admins of each workspace.
func TestInsertPathsWritePeople(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	svc, st := testSvc(t, alerts.Options{People: household()})
	msg := email.IngressMessage{ID: "m1", From: "ann@y.io", Subject: "Invoice"}
	d := email.RouteDecision{WorkspaceID: "ws", TraceID: "t1"}
	misrouted, err := svc.EmailInboxItem(ctx, d, msg)
	if err != nil {
		t.Fatal(err)
	}
	ambiguous, err := svc.AmbiguousReplyItem(ctx, "run_none", d, msg)
	if err != nil {
		t.Fatal(err)
	}
	svc.SyncDoctor(ctx, []alerts.DoctorFinding{{ID: "db", Severity: "error", Code: "db_missing", Message: "The database is missing."}})
	items, err := listAll(ctx, svc, alerts.ListOpts{})
	if err != nil || len(items) != 3 {
		t.Fatalf("items %+v, %v; want the doctor item and the two mail items", items, err)
	}
	var doctor string
	for _, it := range items {
		if it.AlertKind == "doctor" {
			doctor = it.ID
		}
	}
	if doctor == "" {
		t.Fatalf("no doctor item in %+v", items)
	}
	for _, tc := range []struct {
		name  string
		id    string
		want  []string
		ws    string
		count int
	}{
		{"email item", misrouted, []string{"Fritz:admin"}, "ws", 1},
		{"ambiguous reply item", ambiguous, []string{"Fritz:admin"}, "ws", 1},
		{"doctor item", doctor, []string{"Fritz:admin", "Greta:admin"}, "", 2},
	} {
		item, err := svc.Get(ctx, tc.id)
		if err != nil {
			t.Fatalf("%s: %v", tc.name, err)
		}
		if got := peopleNames(item.People); !slices.Equal(got, tc.want) {
			t.Errorf("%s: people %v, want %v", tc.name, got, tc.want)
		}
		var n int
		if err := st.DB().QueryRow(`SELECT COUNT(*) FROM inbox_people WHERE inbox_id=? AND workspace_id=?`, tc.id, tc.ws).Scan(&n); err != nil || n != tc.count {
			t.Errorf("%s: %d people rows in workspace %q (err %v), want %d", tc.name, n, tc.ws, err, tc.count)
		}
	}
}

// TestRequestConsumerNamesAgentPeople: the consumer gives a request item
// the people of its agent.
func TestRequestConsumerNamesAgentPeople(t *testing.T) {
	t.Parallel()
	svc, st := testSvc(t, alerts.Options{TickInterval: 5 * time.Millisecond, People: household()})
	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan struct{})
	go func() {
		defer close(done)
		svc.Run(ctx)
	}()
	t.Cleanup(func() { cancel(); <-done })
	if _, err := st.Append(ctx, requestEvent("request.created")); err != nil {
		t.Fatal(err)
	}
	var item *alerts.InboxItem
	waittest.Until(t, "the request item of the agent", func() bool {
		items, err := svc.List(ctx, alerts.ListOpts{InboxFilter: alerts.InboxFilter{Kind: alerts.InboxRequest}})
		if err != nil || len(items.Items) != 1 {
			return false
		}
		item, err = svc.Get(ctx, items.Items[0].ID)
		return err == nil && len(item.People) == 2
	})
	if got := peopleNames(item.People); !slices.Equal(got, []string{"Emma:member", "Fritz:admin"}) {
		t.Fatalf("people %v", got)
	}
}

// TestQuestionItem: a new question is an Inbox item of the person it names,
// with a push of the request kind. A reply in the chat keeps the item open.
// An answer, a close, or an expiry closes it.
func TestQuestionItem(t *testing.T) {
	t.Parallel()
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	spy := &pushSpy{}
	svc, st := testSvc(t, alerts.Options{TickInterval: 5 * time.Millisecond, People: household(), Push: spy, PushAllowed: yes,
		Devices: (fakePhones{"emma": {phone("cli_e1")}}).devices()})
	done := make(chan struct{})
	go func() {
		defer close(done)
		svc.Run(ctx)
	}()
	t.Cleanup(func() { cancel(); <-done })
	const text = "What was the $276 for?"
	for i, tc := range []struct {
		name, status string
		replied      bool
		wantDone     bool
	}{
		{"a reply in the chat keeps the item open", "open", true, false},
		{"an answer closes the item", "answered", false, true},
		{"a close closes the item", "closed", false, true},
		{"an expiry closes the item", "expired", false, true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			id := fmt.Sprintf("qs_%02d", i+1)
			attrs := map[string]string{"workspace_id": "ws", "owner_id": "jb_00000000c3", "to": "Emma", "instance": "con_wa", "room": "dm",
				"conversation_id": "c1", "text": text, "status": "open"}
			if _, err := st.Append(ctx, store.BusEvent{Topic: "question.created", Entity: "question", EntityID: id, Action: "created", Revision: 1, Attrs: attrs}); err != nil {
				t.Fatal(err)
			}
			var item *alerts.InboxItem
			waittest.Until(t, "the item of the question", func() bool {
				item, _ = questionItem(ctx, svc, id, alerts.ViewInbox)
				return item != nil && len(item.People) == 1
			})
			if item.Kind != alerts.InboxRequest || item.AlertKind != "question" || item.Title != text || item.Workspace != "ws" || item.JobID != "jb_00000000c3" {
				t.Fatalf("item = %+v", item)
			}
			if item.Body != "A job asks this in a chat and waits for the answer." || item.Hint != "Answer here, or reply in the chat." {
				t.Fatalf("body %q, hint %q", item.Body, item.Hint)
			}
			if got := peopleNames(item.People); !slices.Equal(got, []string{"Emma:member"}) {
				t.Fatalf("people %v, want Emma", got)
			}
			base := "/v1/questions/" + id
			if got := actionKinds(*item); got != "answer "+base+"/answer|close_question "+base+"/close" {
				t.Fatalf("actions %s", got)
			}
			// The push goes to the phones of the person, with the request kind.
			waittest.Until(t, "the push", func() bool {
				spy.mu.Lock()
				defer spy.mu.Unlock()
				return len(spy.sent) == i+1
			})
			spy.mu.Lock()
			push := spy.sent[i]
			spy.mu.Unlock()
			if push.Kind != "request" || push.MessageID != item.ID || !slices.Equal(push.Clients, []string{"cli_e1"}) || push.Summary != text {
				t.Fatalf("push %+v, want a request push to cli_e1 for %s", push, item.ID)
			}
			attrs["status"] = tc.status
			update := store.BusEvent{Topic: "question.updated", Entity: "question", EntityID: id, Action: "updated", Revision: 2, Attrs: attrs}
			if tc.replied {
				// The frame changes nothing that a test can wait for, so it goes in by hand.
				attrs["replied"] = "1"
				raw, err := json.Marshal(attrs)
				if err != nil {
					t.Fatal(err)
				}
				svc.HandleEvent(ctx, store.StreamEvent{Topic: update.Topic, ID: id, Action: "updated", Attrs: raw})
				if item, _ = questionItem(ctx, svc, id, alerts.ViewInbox); item == nil || item.Done {
					t.Fatalf("a reply closed the item: %+v", item)
				}
				return
			}
			if _, err := st.Append(ctx, update); err != nil {
				t.Fatal(err)
			}
			waittest.Until(t, "the closed item", func() bool {
				item, _ = questionItem(ctx, svc, id, alerts.ViewDone)
				return item != nil
			})
			if item.DoneBy != alerts.DoneBySystem {
				t.Fatalf("done by %q, want the system", item.DoneBy)
			}
		})
	}
}

// TestQuestionItemThreadPeople: a question that names nobody, or that names
// the people of a chat, is an item of the people of its thread.
func TestQuestionItemThreadPeople(t *testing.T) {
	t.Parallel()
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	svc, st := testSvc(t, alerts.Options{TickInterval: 5 * time.Millisecond, People: household()})
	done := make(chan struct{})
	go func() {
		defer close(done)
		svc.Run(ctx)
	}()
	t.Cleanup(func() { cancel(); <-done })
	for i, tc := range []struct {
		name, to, room, conversation string
		want                         []string
	}{
		{"a question that names nobody goes to the people in the chat now", "", "g1", "", []string{"Emma:member", "Fritz:admin"}},
		{"a thread with a list of people gives that list", "", "g1", "conv_shared", []string{"Emma:member"}},
		{"a question that names the people of a chat goes to the people of the thread", "Emma or Fritz", "g1", "c1", []string{"Emma:member", "Fritz:admin"}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			id := fmt.Sprintf("qs_t%02d", i)
			if _, err := st.Append(ctx, store.BusEvent{Topic: "question.created", Entity: "question", EntityID: id, Action: "created", Revision: 1,
				Attrs: map[string]string{"workspace_id": "ws", "owner_id": "jb_00000000c3", "to": tc.to, "instance": "con_wa", "room": tc.room,
					"conversation_id": tc.conversation, "text": "Which card?", "status": "open"}}); err != nil {
				t.Fatal(err)
			}
			var item *alerts.InboxItem
			waittest.Until(t, "the item of the question", func() bool {
				item, _ = questionItem(ctx, svc, id, alerts.ViewInbox)
				return item != nil && len(item.People) == len(tc.want)
			})
			if got := peopleNames(item.People); !slices.Equal(got, tc.want) {
				t.Fatalf("people %v, want %v", got, tc.want)
			}
		})
	}
}

func TestInboxListPerson(t *testing.T) {
	t.Parallel()
	f := raisePersonFixture(t)
	for _, tc := range []struct {
		name   string
		person string
		want   []string
		counts alerts.InboxCounts
	}{
		{"no person keeps every item, also an old item with no people", "", []string{"Old item", "Log in", "Approve the report?", "Send a reply?", "A run failed", "Fritz phone"},
			alerts.InboxCounts{Inbox: 6, Done: 1, Unread: map[alerts.InboxKind]int{"approval": 2, "request": 2, "health": 1}}},
		{"a member sees only the items that name the member", "emma", []string{"Send a reply?"},
			alerts.InboxCounts{Inbox: 1, Unread: map[alerts.InboxKind]int{"request": 1}}},
		{"an admin sees the items of the admins, not an old item", "fritz", []string{"Log in", "Approve the report?", "A run failed", "Fritz phone"},
			alerts.InboxCounts{Inbox: 4, Done: 1, Unread: map[alerts.InboxKind]int{"approval": 1, "request": 1, "health": 1}}},
		{"a person of no item sees nothing", "leo", []string{}, alerts.InboxCounts{}},
	} {
		page, err := f.svc.List(context.Background(), alerts.ListOpts{InboxFilter: alerts.InboxFilter{Person: tc.person}})
		if err != nil {
			t.Fatalf("%s: %v", tc.name, err)
		}
		var got []string
		for _, it := range page.Items {
			got = append(got, it.Title)
		}
		if !slices.Equal(got, tc.want) {
			t.Errorf("%s: items %v, want %v", tc.name, got, tc.want)
		}
		c := page.Counts
		if c.Inbox != tc.counts.Inbox || c.Done != tc.counts.Done || len(c.Unread) != 6 {
			t.Errorf("%s: counts %+v, want inbox %d done %d", tc.name, c, tc.counts.Inbox, tc.counts.Done)
		}
		for kind, n := range tc.counts.Unread {
			if c.Unread[kind] != n {
				t.Errorf("%s: unread %s = %d, want %d", tc.name, kind, c.Unread[kind], n)
			}
		}
	}
	// The name of a person matches with no regard for case.
	if got := f.list(t, alerts.InboxFilter{Person: "FRITZ"}); len(got) != 4 {
		t.Errorf("upper case person: %v", got)
	}
	// The person filter combines with the other filters and with the Done view.
	if got := f.list(t, alerts.InboxFilter{Person: "fritz", Kind: alerts.InboxRequest}); !slices.Equal(got, []string{"Approve the report?"}) {
		t.Errorf("person and kind: %v", got)
	}
	if got := f.list(t, alerts.InboxFilter{Person: "fritz", View: alerts.ViewDone}); !slices.Equal(got, []string{"Done item"}) {
		t.Errorf("person in the Done view: %v", got)
	}
	if got := f.list(t, alerts.InboxFilter{Person: "emma", View: alerts.ViewDone}); len(got) != 0 {
		t.Errorf("a member in the Done view: %v", got)
	}
	if got := f.list(t, alerts.InboxFilter{Person: "emma", Workspace: "ws"}); !slices.Equal(got, []string{"Send a reply?"}) {
		t.Errorf("person and workspace: %v, want the item of the person", got)
	}
	if got := f.list(t, alerts.InboxFilter{Person: "fritz", Workspace: "ws2"}); !slices.Equal(got, []string{"Log in"}) {
		t.Errorf("person and another workspace: %v, want the item with no workspace", got)
	}
	// An old item has an empty list of people, not null.
	page, err := f.svc.List(context.Background(), alerts.ListOpts{})
	if err != nil {
		t.Fatal(err)
	}
	for _, it := range page.Items {
		if it.ID == f.old && (it.People == nil || len(it.People) != 0) {
			t.Fatalf("people of an old item %+v, want an empty list", it.People)
		}
	}
}

func TestCountsPerson(t *testing.T) {
	t.Parallel()
	f := raisePersonFixture(t)
	ctx := context.Background()
	if _, err := f.svc.Apply(ctx, alerts.OpRead, alerts.InboxSelector{IDs: []string{f.fritzReq, f.done}}); err != nil {
		t.Fatal(err)
	}
	for _, tc := range []struct {
		name   string
		person string
		inbox  int
		done   int
		unread map[alerts.InboxKind]int
	}{
		{"every item", "", 6, 1, map[alerts.InboxKind]int{"approval": 2, "request": 1, "health": 1}},
		{"Fritz", "Fritz", 4, 1, map[alerts.InboxKind]int{"approval": 1, "request": 0, "health": 1}},
		{"Emma", "emma", 1, 0, map[alerts.InboxKind]int{"request": 1}},
	} {
		c, err := f.svc.Counts(ctx, "", tc.person)
		if err != nil || c.Inbox != tc.inbox || c.Done != tc.done {
			t.Errorf("%s: counts %+v, %v; want inbox %d done %d", tc.name, c, err, tc.inbox, tc.done)
		}
		for kind, n := range tc.unread {
			if c.Unread[kind] != n {
				t.Errorf("%s: unread %s = %d, want %d", tc.name, kind, c.Unread[kind], n)
			}
		}
	}
	// A workspace and a person combine.
	if c, err := f.svc.Counts(ctx, "ws", "Fritz"); err != nil || c.Inbox != 4 {
		t.Errorf("Fritz in ws: %+v, %v", c, err)
	}
}

func TestApplyPerson(t *testing.T) {
	t.Parallel()
	f := raisePersonFixture(t)
	ctx := context.Background()
	mustRead := func(id string, want bool) {
		t.Helper()
		it, err := f.svc.Get(ctx, id)
		if err != nil || it.Read != want {
			t.Fatalf("%s read %v (err %v), want %v", id, it.Read, err, want)
		}
	}
	// An id of another person is not there for this person.
	for _, sel := range []alerts.InboxSelector{
		{IDs: []string{f.failure}},
		{IDs: []string{f.emmaReq, f.fritzReq}},
		{IDs: []string{f.old}},
	} {
		sel.Person = "emma"
		if _, err := f.svc.Apply(ctx, alerts.OpRead, sel); !errors.Is(err, alerts.ErrNotFound) {
			t.Errorf("apply %+v as Emma: err %v, want ErrNotFound", sel.IDs, err)
		}
	}
	mustRead(f.fritzReq, false)
	mustRead(f.emmaReq, false)
	// The id of the person changes.
	res, err := f.svc.Apply(ctx, alerts.OpRead, alerts.InboxSelector{IDs: []string{f.emmaReq}, Person: "EMMA"})
	if err != nil || !slices.Equal(res.Updated, []string{f.emmaReq}) {
		t.Fatalf("apply as Emma: %+v, %v", res, err)
	}
	mustRead(f.emmaReq, true)
	// A filter with a person changes only the items that name the person.
	res, err = f.svc.Apply(ctx, alerts.OpRead, alerts.InboxSelector{Person: "fritz", Filter: &alerts.InboxFilter{}})
	if err != nil || !slices.Equal(sorted(res.Updated...), sorted(f.failure, f.fritzReq, f.global, f.fritzPhone)) {
		t.Fatalf("apply all as Fritz: %+v, %v", res, err)
	}
	// The person of the filter and the person of the selector must both match.
	res, err = f.svc.Apply(ctx, alerts.OpRead, alerts.InboxSelector{Person: "emma", Filter: &alerts.InboxFilter{Person: "fritz"}})
	if err != nil || len(res.Updated) != 0 {
		t.Fatalf("apply as Emma with the filter of Fritz: %+v, %v", res, err)
	}
	mustRead(f.failure, true)
	mustRead(f.fritzReq, true)
	// An old item names nobody, so a phone never changes it.
	mustRead(f.old, false)
}

// TestPushTargetsPersonPhones: a push goes only to the cloud clients of
// the phones of one person of the item. Each person who can get a push
// gets a frame of their own, in the sweep.
func TestPushTargetsPersonPhones(t *testing.T) {
	t.Parallel()
	phones := fakePhones{
		"fritz": {phone("cli_f1"), mobile.Client{Name: "direct phone"}},
		"emma":  {phone("cli_e1"), phone("cli_e2")},
		"ana":   {mobile.Client{Name: "a phone with no cloud id"}},
	}
	for _, tc := range []struct {
		name   string
		kind   alerts.Kind
		who    alerts.For
		pushes [][]string
	}{
		{"a request for a member goes to each phone of the member", alerts.KindRequest, alerts.For{Person: "Emma"}, [][]string{{"cli_e1", "cli_e2"}}},
		{"a request for an admin goes to the cloud phones of the admin", alerts.KindRequest, alerts.For{Person: "Fritz"}, [][]string{{"cli_f1"}}},
		{"an approval of an agent goes to the phones of each person of the agent", alerts.KindWaiting, alerts.For{Agent: "cmo"}, [][]string{{"cli_e1", "cli_e2"}, {"cli_f1"}}},
		{"a person with no phone gets no push", alerts.KindRequest, alerts.For{Person: "Leo"}, nil},
		{"a phone with no cloud client id gets no push", alerts.KindRequest, alerts.For{Person: "Ana"}, nil},
		{"a failure gives the admins, and the app takes no push for a failure", alerts.KindRunFailed, alerts.For{Person: "Emma"}, nil},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			spy := &pushSpy{}
			svc, _ := testSvc(t, alerts.Options{Push: spy, PushAllowed: yes, People: household(), Devices: phones.devices()})
			// A failure raises only for an end reason of its list.
			id, err := svc.Raise(context.Background(), alerts.RaiseOpts{Kind: tc.kind, Subject: "s/" + tc.name, Title: "t", WorkspaceID: "ws", For: tc.who, EndReason: "failed"})
			if err != nil {
				t.Fatal(err)
			}
			svc.Tick(context.Background())
			spy.mu.Lock()
			defer spy.mu.Unlock()
			var got [][]string
			for _, p := range spy.sent {
				if p.MessageID != id {
					t.Errorf("a push for another item: %+v", p)
				}
				got = append(got, p.Clients)
			}
			slices.SortFunc(got, func(a, b []string) int { return strings.Compare(strings.Join(a, ","), strings.Join(b, ",")) })
			if !reflect.DeepEqual(got, tc.pushes) {
				t.Fatalf("pushes %v, want %v", got, tc.pushes)
			}
			// With or without a push, the item is in the Inbox.
			if items := (personLister{svc: svc}).open(t); len(items) != 1 {
				t.Fatalf("open items %v, want the raised item", items)
			}
		})
	}
}

// TestPushNeedsPlan: with no PushAllowed, or with false, Trebi sends no
// frame. The item is in the Inbox. With the plan, the frame goes out.
func TestPushNeedsPlan(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name    string
		allowed func() bool
		pushes  int
	}{
		{"no func", nil, 0},
		{"no plan", func() bool { return false }, 0},
		{"the plan grants remote access", yes, 1},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			spy := &pushSpy{}
			svc, _ := testSvc(t, alerts.Options{Push: spy, PushAllowed: tc.allowed, People: household(), Devices: (fakePhones{"fritz": {phone("cli_f1")}}).devices()})
			id, err := svc.Raise(context.Background(), alerts.RaiseOpts{Kind: alerts.KindWaiting, Subject: "run/1", Title: "Agent waiting", WorkspaceID: "ws"})
			if err != nil {
				t.Fatal(err)
			}
			svc.Tick(context.Background())
			spy.mu.Lock()
			defer spy.mu.Unlock()
			if len(spy.sent) != tc.pushes {
				t.Fatalf("pushes %d, want %d", len(spy.sent), tc.pushes)
			}
			item, err := svc.Get(context.Background(), id)
			if err != nil || item.Done || item.Title != "Agent waiting" {
				t.Fatalf("item %+v, %v: it must stay open in the Inbox", item, err)
			}
		})
	}
}

// TestPushNeedsPeople: with no People source, an item has no people, so no
// phone gets a push. With no Devices, the same.
func TestPushNeedsPeople(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name string
		opts func(*pushSpy) alerts.Options
	}{
		{"no people", func(spy *pushSpy) alerts.Options {
			return alerts.Options{Push: spy, PushAllowed: yes, Devices: (fakePhones{"fritz": {phone("cli_f1")}}).devices()}
		}},
		{"no devices func", func(spy *pushSpy) alerts.Options {
			return alerts.Options{Push: spy, PushAllowed: yes, People: household()}
		}},
		{"a devices func that gives nil", func(spy *pushSpy) alerts.Options {
			return alerts.Options{Push: spy, PushAllowed: yes, People: household(), Devices: func() alerts.Devices { return nil }}
		}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			spy := &pushSpy{}
			svc, _ := testSvc(t, tc.opts(spy))
			if _, err := svc.Raise(context.Background(), alerts.RaiseOpts{Kind: alerts.KindWaiting, Subject: "run/1", Title: "t", WorkspaceID: "ws"}); err != nil {
				t.Fatal(err)
			}
			spy.mu.Lock()
			defer spy.mu.Unlock()
			if len(spy.sent) != 0 {
				t.Fatalf("pushes %+v, want none", spy.sent)
			}
		})
	}
}

// TestRailMailGoesToItemPeople: the email step of the order of a person
// mails that person. Each person of the item gets a mail of their own.
func TestRailMailGoesToItemPeople(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name string
		kind alerts.Kind
		who  alerts.For
		to   []string
	}{
		{"a request for a member mails the member", alerts.KindRequest, alerts.For{Person: "Emma"}, []string{"emma@x.io"}},
		{"a request for the admins mails the admins", alerts.KindRunFailed, alerts.For{}, []string{"fritz@x.io"}},
		{"an approval of an agent mails each person of the agent", alerts.KindWaiting, alerts.For{Agent: "cmo"}, []string{"emma@x.io", "fritz@x.io"}},
		{"a person with no address gets no mail", alerts.KindRequest, alerts.For{Person: "Zed"}, nil},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			w := &sendWorker{token: "test-token-0000"}
			svc, st := railSvc(t, alerts.Options{People: household()}, w, nil)
			id, err := svc.Raise(context.Background(), alerts.RaiseOpts{Kind: tc.kind, Subject: "s/" + tc.name, Title: "t", WorkspaceID: "ws", For: tc.who,
				RunID: "run1", EndReason: "failed"})
			if err != nil {
				t.Fatal(err)
			}
			svc.Tick(context.Background())
			settle(context.Background(), svc)
			var to []string
			for _, m := range w.sent() {
				if len(m.To) != 1 {
					t.Fatalf("a mail with more than one reader: %v", m.To)
				}
				to = append(to, m.To...)
			}
			slices.Sort(to)
			if !slices.Equal(to, tc.to) {
				t.Fatalf("mails to %v, want %v", to, tc.to)
			}
			for _, row := range railRows(t, st, id) {
				if row.state != alerts.RailOpen || row.nextAt != "" {
					t.Errorf("%s waits after the one step: %+v", row.person, row)
				}
			}
		})
	}
}

// TestPruneDeletesPeople: the people of an item go with the item.
func TestPruneDeletesPeople(t *testing.T) {
	t.Parallel()
	now := time.Date(2026, 8, 28, 12, 0, 0, 0, time.UTC)
	svc, st := testSvc(t, alerts.Options{People: household(), Now: func() time.Time { return now }, DoneRetention: time.Hour})
	ctx := context.Background()
	id, err := svc.Raise(ctx, alerts.RaiseOpts{Kind: alerts.KindRunFailed, Subject: "job/ws/j1", Title: "t", WorkspaceID: "ws", EndReason: "failed"})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := svc.Apply(ctx, alerts.OpArchive, alerts.InboxSelector{IDs: []string{id}}); err != nil {
		t.Fatal(err)
	}
	var n int
	if err := st.DB().QueryRow(`SELECT COUNT(*) FROM inbox_people WHERE inbox_id=?`, id).Scan(&n); err != nil || n != 1 {
		t.Fatalf("people rows %d (err %v), want 1", n, err)
	}
	if pruned, err := svc.Prune(ctx, now.Add(time.Minute)); err != nil || pruned != 0 {
		t.Fatalf("prune before the retention: %d, %v", pruned, err)
	}
	if pruned, err := svc.Prune(ctx, now.Add(2*time.Hour)); err != nil || pruned != 1 {
		t.Fatalf("prune after the retention: %d, %v", pruned, err)
	}
	if err := st.DB().QueryRow(`SELECT COUNT(*) FROM inbox_people WHERE inbox_id=?`, id).Scan(&n); err != nil || n != 0 {
		t.Fatalf("people rows after the prune %d (err %v), want 0", n, err)
	}
}

// TestPeopleSourceErrorKeepsItem: when the people cannot be read, the item
// is still written. It has no people, so it stays in the Inbox of the
// machine and no phone shows it.
func TestPeopleSourceErrorKeepsItem(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	svc, st := testSvc(t, alerts.Options{People: &brokenPeople{}})
	if _, err := svc.Raise(ctx, alerts.RaiseOpts{Kind: alerts.KindRunFailed, Subject: "job/ws/j1", Title: "t", WorkspaceID: "ws", EndReason: "failed"}); err != nil {
		t.Fatalf("Raise must keep the alert: %v", err)
	}
	svc.SyncDoctor(ctx, []alerts.DoctorFinding{{ID: "db", Severity: "error", Code: "db_missing", Message: "The database is missing."}})
	items, err := listAll(ctx, svc, alerts.ListOpts{})
	if err != nil || len(items) != 2 {
		t.Fatalf("items %+v, %v; want the raised item and the doctor item", items, err)
	}
	for _, it := range items {
		item, err := svc.Get(ctx, it.ID)
		if err != nil || len(item.People) != 0 {
			t.Errorf("%s: people %+v, %v; want none", it.Title, item.People, err)
		}
	}
	if got := (personLister{svc: svc}).list(t, alerts.InboxFilter{Person: "Fritz"}); len(got) != 0 {
		t.Errorf("a phone of Fritz sees %v", got)
	}
	if got := (personLister{svc: svc}).open(t); len(got) != 2 {
		t.Errorf("the machine sees %v, want both items", got)
	}
	var n int
	if err := st.DB().QueryRow(`SELECT COUNT(*) FROM inbox_people`).Scan(&n); err != nil || n != 0 {
		t.Errorf("people rows %d (err %v), want 0", n, err)
	}
}

// household is one workspace, ws, with the admin Fritz and the members
// Emma, Ana, and Leo. A second workspace, ws2, has the admin Greta.
func household() *fakePeople {
	return &fakePeople{
		byWS: map[string][]audience.Person{
			"ws": {
				{Name: "Fritz", IDs: []string{"fritz@x.io"}, Role: audience.RoleAdmin},
				{Name: "Emma", IDs: []string{"emma@x.io", "slack-x:U9"}},
				{Name: "Ana", IDs: []string{"ana@partner.io"}},
				{Name: "Leo", IDs: []string{"leo@y.io"}},
			},
			"ws2": {{Name: "Greta", IDs: []string{"greta@x.io"}, Role: audience.RoleAdmin}},
		},
		agents: map[string][]string{
			"cmo":           {"Fritz", "Emma"},
			"cmo/alert":     {"Fritz", "Emma"},
			"jb_00000000c3": {"Fritz", "Emma"},
			"strict":        {"Fritz"},
		},
		places: map[audience.Place][]string{
			{Instance: "con_wa", Room: "g1"}: {"Emma", "Fritz"},
			{Instance: "con_wa", Room: "dm"}: {"Emma"},
		},
		threads: map[string][]string{"conv_shared": {"Emma"}, "conv_empty": {}},
	}
}

func phone(id string) mobile.Client { return mobile.Client{CloudClientID: id, Name: id} }

func peopleNames(people []alerts.ItemPerson) []string {
	out := make([]string, len(people))
	for i, p := range people {
		out[i] = p.Name + ":" + string(p.Role)
	}
	return out
}

// TestItemPeople: the rule of the diagram. An admin-only group goes to the
// admins. Else the item goes to the person, the thread, or the agent that
// the caller names, and to the admins when that names nobody.

func raisePersonFixture(t *testing.T) personFixture {
	t.Helper()
	f := personFixture{}
	f.svc, f.st = testSvc(t, alerts.Options{People: household()})
	ctx := context.Background()
	raise := func(o alerts.RaiseOpts) string {
		t.Helper()
		id, err := f.svc.Raise(ctx, o)
		if err != nil {
			t.Fatal(err)
		}
		return id
	}
	f.failure = raise(alerts.RaiseOpts{Kind: alerts.KindRunFailed, Subject: "job/ws/j1", Title: "A run failed", WorkspaceID: "ws", EndReason: "failed"})
	f.emmaReq = raise(alerts.RaiseOpts{Kind: alerts.KindRequest, Subject: "request/R1", Title: "Send a reply?", WorkspaceID: "ws", For: alerts.For{Person: "emma"}})
	f.fritzReq = raise(alerts.RaiseOpts{Kind: alerts.KindRequest, Subject: "request/R2", Title: "Approve the report?", WorkspaceID: "ws", For: alerts.For{Person: "Fritz"}})
	f.global = raise(alerts.RaiseOpts{Kind: alerts.KindAuthMissing, Subject: "harness/claude", Title: "Log in"})
	now := time.Date(2026, 8, 28, 12, 0, 0, 0, time.UTC).Format(time.RFC3339Nano)
	f.old, f.fritzPhone, f.done = "01OLDITEM0000000000000000", "01FRITZPHONE00000000000000", "01DONEITEM0000000000000000F"
	for id, title := range map[string]string{f.old: "Old item", f.fritzPhone: "Fritz phone", f.done: "Done item"} {
		if _, err := f.st.DB().Exec(`INSERT INTO inbox_items (id, kind, title, subject, workspace_id, revision, created_at, updated_at, done_at)
			VALUES (?, 'approval', ?, ?, 'ws', 1, ?, ?, NULL)`, id, title, "old/"+id, now, now); err != nil {
			t.Fatal(err)
		}
	}
	if _, err := f.st.DB().Exec(`UPDATE inbox_items SET done_at=?, done_by='user' WHERE id=?`, now, f.done); err != nil {
		t.Fatal(err)
	}
	// Two of the three items name Fritz, so the views of Fritz hold them. The old item names nobody.
	for _, id := range []string{f.fritzPhone, f.done} {
		if _, err := f.st.DB().Exec(`INSERT INTO inbox_people (inbox_id, workspace_id, person, role, created_at) VALUES (?, 'ws', 'Fritz', 'admin', ?)`, id, now); err != nil {
			t.Fatal(err)
		}
	}
	return f
}

func yes() bool { return true }

// questionItem gives the item of one question in a view, or nil.
func questionItem(ctx context.Context, svc *alerts.Service, id string, view alerts.InboxView) (*alerts.InboxItem, error) {
	page, err := svc.List(ctx, alerts.ListOpts{InboxFilter: alerts.InboxFilter{View: view, Kind: alerts.InboxRequest}})
	if err != nil {
		return nil, err
	}
	for _, it := range page.Items {
		if it.Subject == "question/"+id {
			return svc.Get(ctx, it.ID)
		}
	}
	return nil, nil
}

// actionKinds lists the kind and the route of each action of an item.
func actionKinds(it alerts.InboxItem) string {
	parts := make([]string, len(it.Actions))
	for i, a := range it.Actions {
		parts[i] = a.Kind + " " + a.Route
	}
	return strings.Join(parts, "|")
}

// TestQuestionSignals: an urgent question with a due time carries the
// signals agent_urgent and deadline_at.
func TestQuestionSignals(t *testing.T) {
	t.Parallel()
	svc, st := testSvc(t, alerts.Options{People: household()})
	ctx := context.Background()
	for i, attrs := range []map[string]string{
		{"workspace_id": "ws", "owner_id": "jb_00000000c3", "to": "Emma", "instance": "con_wa", "room": "dm", "text": "Which card?", "status": "open",
			"urgent": "1", "due": "2026-12-20T15:00:00Z"},
		{"workspace_id": "ws", "owner_id": "jb_00000000c3", "to": "Emma", "instance": "con_wa", "room": "dm", "text": "Which card?", "status": "open"},
	} {
		id := "qs_sig" + string(rune('0'+i))
		if _, err := st.Append(ctx, store.BusEvent{Topic: "question.created", Entity: "question", EntityID: id, Action: "created", Revision: 1, Attrs: attrs}); err != nil {
			t.Fatal(err)
		}
	}
	svc.Consume(ctx)
	items, _ := listAll(ctx, svc, alerts.ListOpts{InboxFilter: alerts.InboxFilter{Kind: alerts.InboxRequest}})
	if len(items) != 2 {
		t.Fatalf("items %+v", items)
	}
	var urgent, plain *alerts.InboxItem
	for i := range items {
		it, err := svc.Get(ctx, items[i].ID)
		if err != nil {
			t.Fatal(err)
		}
		if it.Signals.AgentUrgent {
			urgent = it
		} else {
			plain = it
		}
	}
	want := time.Date(2026, 12, 20, 15, 0, 0, 0, time.UTC)
	if urgent == nil || urgent.Signals.DeadlineAt == nil || !urgent.Signals.DeadlineAt.Equal(want) {
		t.Fatalf("the urgent question: %+v", urgent)
	}
	if plain == nil || plain.Signals != (alerts.Signals{}) {
		t.Fatalf("the plain question: %+v", plain)
	}
}
