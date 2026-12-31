package questions_test

import (
	"context"
	"database/sql"
	"errors"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/trebi-ai/trebi/internal/audience"
	"github.com/trebi-ai/trebi/internal/journal"
	"github.com/trebi-ai/trebi/internal/questions"
	"github.com/trebi-ai/trebi/internal/store"
	"github.com/trebi-ai/trebi/internal/storetest"
)

// fixture is a store with the agent ellis, its jobs, a job of another
// family, and the audiences of three rooms. Its people are Emma, Fritz, and
// Larco.
type fixture struct {
	st  *store.Store
	jr  *journal.Service
	qs  *questions.Service
	aud *audience.Service
	now time.Time
}

// lookup is a PeopleLookup over fixed names. Person finds a name with no
// regard for case and gives the name as the list spells it.
type lookup []string

func (l lookup) Person(_ context.Context, _, name string) (audience.Person, bool, error) {
	for _, n := range l {
		if strings.EqualFold(n, strings.TrimSpace(name)) {
			return audience.Person{Name: n}, true, nil
		}
	}
	return audience.Person{}, false, nil
}

func (l lookup) Names(context.Context, string) ([]string, error) { return l, nil }

var lf = audience.Place{Instance: "con_wa", Room: "lf@g.us"} //nolint:gochecknoglobals // test room

func (f *fixture) ask(t *testing.T, in questions.AskInput) questions.Question {
	t.Helper()
	if in.WorkspaceID == "" {
		in.WorkspaceID = "ws_1"
	}
	if in.OwnerID == "" {
		in.OwnerID = "jb_tp"
	}
	if in.Place == (audience.Place{}) {
		in.Place, in.AudienceID = lf, "aud_lf"
	}
	q, err := f.qs.Ask(context.Background(), in)
	if err != nil {
		t.Fatal(err)
	}
	return q
}

func (f *fixture) count(t *testing.T, q string, args ...any) int {
	t.Helper()
	var n int
	if err := f.st.DB().QueryRow(q, args...).Scan(&n); err != nil {
		t.Fatal(err)
	}
	return n
}

// scope is the read scope of a run of the ellis family with the viewer.
func (f *fixture) scope(t *testing.T, viewer string) journal.ReadScope {
	t.Helper()
	ctx := context.Background()
	a, err := f.aud.Get(ctx, "ws_1", viewer)
	if err != nil {
		t.Fatal(err)
	}
	vis, err := f.aud.Visible(ctx, "ws_1", a)
	if err != nil {
		t.Fatal(err)
	}
	_, family, err := f.jr.FamilyOf(ctx, "agt_ellis")
	if err != nil {
		t.Fatal(err)
	}
	return journal.ReadScope{Family: family, Visible: &vis}
}

// TestAskTo: a question names people of the workspace, and Trebi stores
// their canonical names. A name that the workspace does not hold gives
// ErrInvalid with the people of the workspace.
func TestAskTo(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	f := open(t)
	const people = "Fritz, Emma, Larco"
	for _, tc := range []struct {
		name, to, want, errText string
	}{
		{"a known name", "Emma", "Emma", ""},
		{"another case gives the canonical name", " emma ", "Emma", ""},
		{"the people of a chat", "larco or FRITZ", "Larco or Fritz", ""},
		{"no name", "", "", ""},
		{"an unknown name", "the boss", "", `question invalid: to: no person "the boss" in this workspace; people: ` + people},
		{"one unknown name of a chat", "Emma or the boss", "", `question invalid: to: no person "the boss" in this workspace; people: ` + people},
	} {
		t.Run(tc.name, func(t *testing.T) {
			q, err := f.qs.Ask(ctx, questions.AskInput{WorkspaceID: "ws_1", OwnerID: "jb_tp", Place: lf, AudienceID: "aud_lf", Text: "What was it for?", To: tc.to})
			if tc.errText != "" {
				if !errors.Is(err, questions.ErrInvalid) || err.Error() != tc.errText {
					t.Fatalf("err = %v, want %s", err, tc.errText)
				}
				return
			}
			if err != nil || q.To != tc.want {
				t.Fatalf("ask with to %q: to = %q, %v; want %q", tc.to, q.To, err, tc.want)
			}
		})
	}
	// A workspace with no people lists none.
	noPeople := questions.New(f.st, f.jr, lookup(nil))
	if _, err := noPeople.Ask(ctx, questions.AskInput{WorkspaceID: "ws_1", OwnerID: "jb_tp", Place: lf, Text: "What was it for?", To: "Emma"}); err == nil ||
		err.Error() != `question invalid: to: no person "Emma" in this workspace; people: none` {
		t.Fatalf("a workspace with no people: err = %v", err)
	}
	if n := f.count(t, `SELECT COUNT(*) FROM questions`); n != 4 {
		t.Fatalf("%d questions, want 4: a refused ask writes none", n)
	}
}

func TestAskConflict(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	f := open(t)
	first := f.ask(t, questions.AskInput{Subject: "stem-1", Text: "What was it?"})
	_, err := f.qs.Ask(ctx, questions.AskInput{WorkspaceID: "ws_1", OwnerID: "agt_ellis", Place: lf, Subject: "stem-1", Text: "What was it, again?"})
	var ce *questions.ConflictError
	if !errors.As(err, &ce) || ce.Reason != "asked" || ce.Existing.ID != first.ID || !errors.Is(err, questions.ErrConflict) {
		t.Fatalf("second open ask: %v", err)
	}
	// Another family with the same subject passes.
	f.ask(t, questions.AskInput{OwnerID: "jb_solo", Subject: "stem-1", Text: "What was it?"})

	// A subject answered 10 days ago gives answered; Again passes.
	old := f.ask(t, questions.AskInput{Subject: "stem-2", Text: "And this one?"})
	if _, err := f.qs.Answer(ctx, old.ID, journal.ReadScope{}, questions.CloseInput{Text: "A Kindle book"}); err != nil {
		t.Fatal(err)
	}
	f.now = f.now.Add(10 * 24 * time.Hour)
	_, err = f.qs.Ask(ctx, questions.AskInput{WorkspaceID: "ws_1", OwnerID: "jb_tp", Place: lf, Subject: "stem-2", Text: "And this one?"})
	if !errors.As(err, &ce) || ce.Reason != "answered" || ce.Existing.Answer != "A Kindle book" {
		t.Fatalf("answered subject: %v", err)
	}
	f.ask(t, questions.AskInput{Subject: "stem-2", Text: "And this one?", Again: true})
	f.now = f.now.Add(25 * 24 * time.Hour)
	f.ask(t, questions.AskInput{Subject: "stem-2", Text: "Once more?", OwnerID: "jb_solo"})
}

func TestLinkReply(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	f := open(t)
	one := f.ask(t, questions.AskInput{Subject: "a", Item: 1, Text: "Item 1?", MessageID: "m1"})
	two := f.ask(t, questions.AskInput{Subject: "b", Item: 2, Text: "Item 2?", MessageID: "m1"})
	done := f.ask(t, questions.AskInput{Subject: "c", Item: 3, Text: "Item 3?", MessageID: "m1"})
	if _, err := f.qs.Close(ctx, done.ID, journal.ReadScope{}, questions.CloseInput{Reason: "not needed"}); err != nil {
		t.Fatal(err)
	}
	if _, err := f.qs.Remind(ctx, two.ID, journal.ReadScope{}, "m2"); err != nil {
		t.Fatal(err)
	}
	link := func(replyTo, eventID string, at time.Time) int {
		t.Helper()
		var n int
		err := f.st.WithBusTx(ctx, func(tx *sql.Tx) error {
			var err error
			n, err = f.qs.LinkReplyTx(ctx, tx, "con_wa", replyTo, eventID, at)
			return err
		})
		if err != nil {
			t.Fatal(err)
		}
		return n
	}
	at := f.now.Add(time.Minute)
	if n := link("m1", "ev1", at); n != 2 {
		t.Fatalf("linked %d, want 2", n)
	}
	for _, id := range []string{one.ID, two.ID} {
		q, err := f.qs.Get(ctx, id, journal.ReadScope{})
		if err != nil || q.Status != questions.StatusOpen || q.RepliedAt == nil || !q.RepliedAt.Equal(at) || q.ReplyEventID != "ev1" {
			t.Fatalf("%s after reply: %+v (err %v)", id, q, err)
		}
	}
	if q, _ := f.qs.Get(ctx, done.ID, journal.ReadScope{}); q.RepliedAt != nil {
		t.Fatalf("closed question changed: %+v", q)
	}
	// A reply to the reminder moves replied_at forward.
	later := at.Add(time.Hour)
	if n := link("m2", "ev2", later); n != 1 {
		t.Fatalf("linked %d, want 1", n)
	}
	if q, _ := f.qs.Get(ctx, two.ID, journal.ReadScope{}); !q.RepliedAt.Equal(later) || q.ReplyEventID != "ev2" {
		t.Fatalf("second reply: %+v", q)
	}
	if n := link("m9", "ev3", later); n != 0 {
		t.Fatalf("unknown message linked %d", n)
	}
}

func TestAnswerAndClose(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	f := open(t)
	q := f.ask(t, questions.AskInput{Subject: "amazon", Text: "What was $68.01 at Amazon BR for?"})
	if _, err := f.qs.Answer(ctx, q.ID, journal.ReadScope{}, questions.CloseInput{Text: "Kindle", Revision: 7}); !errors.Is(err, questions.ErrRevision) {
		t.Fatalf("stale revision: %v", err)
	}
	if _, err := f.qs.Answer(ctx, q.ID, journal.ReadScope{}, questions.CloseInput{Text: " "}); !errors.Is(err, questions.ErrInvalid) {
		t.Fatalf("no text: %v", err)
	}
	got, err := f.qs.Answer(ctx, q.ID, journal.ReadScope{}, questions.CloseInput{Text: "A Kindle book for the kids", By: "ellis", RunID: "run_a", Revision: 1})
	if err != nil {
		t.Fatal(err)
	}
	if got.Status != questions.StatusAnswered || got.Answer != "A Kindle book for the kids" || got.AnsweredBy != "ellis" || got.ClosedAt == nil || got.Revision != 2 {
		t.Fatalf("answered = %+v", got)
	}
	var text, aud string
	if err := f.st.DB().QueryRow(`SELECT text, audience_id FROM journal WHERE kind = 'decided' AND ref = ?`, q.ID).Scan(&text, &aud); err != nil {
		t.Fatal(err)
	}
	if text != `Answer to "amazon": A Kindle book for the kids` || aud != "aud_lf" {
		t.Fatalf("decided row %q %q", text, aud)
	}
	if _, err := f.qs.Answer(ctx, q.ID, journal.ReadScope{}, questions.CloseInput{Text: "again"}); !errors.Is(err, questions.ErrClosed) {
		t.Fatalf("second answer: %v", err)
	}
	if _, err := f.qs.Close(ctx, "qs_none", journal.ReadScope{}, questions.CloseInput{}); !errors.Is(err, questions.ErrNotFound) {
		t.Fatalf("close missing: %v", err)
	}
	c := f.ask(t, questions.AskInput{Text: "Still needed?"})
	closed, err := f.qs.Close(ctx, c.ID, journal.ReadScope{}, questions.CloseInput{Reason: "paid"})
	if err != nil || closed.Status != questions.StatusClosed || closed.CloseReason != "paid" {
		t.Fatalf("close = %+v (err %v)", closed, err)
	}
	if n := f.count(t, `SELECT COUNT(*) FROM journal WHERE ref = ? AND kind <> 'asked'`, c.ID); n != 0 {
		t.Fatalf("close wrote %d journal rows", n)
	}
	if n := f.count(t, `SELECT COUNT(*) FROM event_log WHERE topic = 'question.updated'`); n != 2 {
		t.Fatalf("question.updated frames: %d", n)
	}
}

func TestListDue(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	f := open(t)
	start := f.now
	f.now = start.Add(-7 * time.Hour)
	due := f.ask(t, questions.AskInput{Subject: "due", Text: "Due?", MessageID: "m1"})
	replied := f.ask(t, questions.AskInput{Subject: "replied", Text: "Replied?", MessageID: "m2"})
	reminded := f.ask(t, questions.AskInput{Subject: "reminded", Text: "Reminded?", MessageID: "m3"})
	answered := f.ask(t, questions.AskInput{Subject: "answered", Text: "Answered?", MessageID: "m4"})
	f.now = start.Add(-2 * time.Hour)
	f.ask(t, questions.AskInput{Subject: "young", Text: "Young?", MessageID: "m5"})
	f.now = start
	if err := f.st.WithBusTx(ctx, func(tx *sql.Tx) error {
		_, err := f.qs.LinkReplyTx(ctx, tx, "con_wa", "m2", "ev", start)
		return err
	}); err != nil {
		t.Fatal(err)
	}
	if _, err := f.qs.Remind(ctx, reminded.ID, journal.ReadScope{}, "m6"); err != nil {
		t.Fatal(err)
	}
	if _, err := f.qs.Answer(ctx, answered.ID, journal.ReadScope{}, questions.CloseInput{Text: "yes"}); err != nil {
		t.Fatal(err)
	}
	list, _, err := f.qs.List(ctx, questions.ListFilter{OwnerID: "jb_tp", Due: true, Age: 6 * time.Hour})
	if err != nil {
		t.Fatal(err)
	}
	if len(list) != 1 || list[0].ID != due.ID {
		t.Fatalf("due = %v (replied %s)", ids(list), replied.ID)
	}
	all, next, err := f.qs.List(ctx, questions.ListFilter{OwnerID: "jb_tp", Limit: 3})
	if err != nil || len(all) != 3 || next == "" {
		t.Fatalf("page 1: %v %q (err %v)", ids(all), next, err)
	}
	rest, next, err := f.qs.List(ctx, questions.ListFilter{OwnerID: "jb_tp", Limit: 3, Cursor: next})
	if err != nil || len(rest) != 2 || next != "" || rest[1].ID != due.ID {
		t.Fatalf("page 2: %v %q (err %v)", ids(rest), next, err)
	}
	if _, _, err := f.qs.List(ctx, questions.ListFilter{Cursor: "qs_bad"}); !errors.Is(err, questions.ErrInvalid) {
		t.Fatalf("bad cursor: %v", err)
	}
}

func TestQuestionScope(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	f := open(t)
	group := f.ask(t, questions.AskInput{Text: "Asked in Larco Finance"})
	emma := f.ask(t, questions.AskInput{Text: "Asked in Emma's chat", Place: audience.Place{Instance: "con_wa", Room: "22@lid"}, AudienceID: "aud_emma"})
	other := f.ask(t, questions.AskInput{OwnerID: "jb_solo", Text: "Another family"})
	lfScope, fritzScope := f.scope(t, "aud_lf"), f.scope(t, "aud_fritz")
	if _, err := f.qs.Get(ctx, group.ID, lfScope); err != nil {
		t.Fatalf("Larco Finance viewer: %v", err)
	}
	if _, err := f.qs.Get(ctx, emma.ID, fritzScope); !errors.Is(err, questions.ErrNotFound) {
		t.Fatalf("Fritz viewer reads Emma's question: %v", err)
	}
	if _, err := f.qs.Answer(ctx, emma.ID, fritzScope, questions.CloseInput{Text: "x"}); !errors.Is(err, questions.ErrNotFound) {
		t.Fatalf("Fritz viewer answers Emma's question: %v", err)
	}
	if _, err := f.qs.Get(ctx, other.ID, lfScope); !errors.Is(err, questions.ErrNotFound) {
		t.Fatalf("another family: %v", err)
	}
	for _, id := range []string{group.ID, emma.ID, other.ID} {
		if _, err := f.qs.Get(ctx, id, journal.ReadScope{}); err != nil {
			t.Fatalf("person reads %s: %v", id, err)
		}
	}
	here, err := f.qs.ForPlace(ctx, "agt_ellis", lf, "", lfScope, 5)
	if err != nil || len(here) != 1 || here[0].ID != group.ID {
		t.Fatalf("for place: %v (err %v)", ids(here), err)
	}
}

func TestExpire(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	f := open(t)
	q := f.ask(t, questions.AskInput{Text: "Old?", TTL: time.Hour})
	a := f.ask(t, questions.AskInput{Text: "Answered?", TTL: time.Hour})
	if _, err := f.qs.Answer(ctx, a.ID, journal.ReadScope{}, questions.CloseInput{Text: "yes"}); err != nil {
		t.Fatal(err)
	}
	keep := f.ask(t, questions.AskInput{Text: "Young?"})
	before := f.count(t, `SELECT COUNT(*) FROM event_log WHERE topic = 'question.updated'`)
	n, err := f.qs.Expire(ctx, f.now.Add(2*time.Hour))
	if err != nil || n != 1 {
		t.Fatalf("expired %d (err %v)", n, err)
	}
	got, _ := f.qs.Get(ctx, q.ID, journal.ReadScope{})
	if got.Status != questions.StatusExpired || got.ClosedAt == nil {
		t.Fatalf("expired = %+v", got)
	}
	if after := f.count(t, `SELECT COUNT(*) FROM event_log WHERE topic = 'question.updated'`); after != before+1 {
		t.Fatalf("frames %d -> %d", before, after)
	}
	for id, want := range map[string]questions.Status{a.ID: questions.StatusAnswered, keep.ID: questions.StatusOpen} {
		if got, _ := f.qs.Get(ctx, id, journal.ReadScope{}); got.Status != want {
			t.Fatalf("%s: %s, want %s", id, got.Status, want)
		}
	}
}

func ids(list []questions.Question) []string {
	out := make([]string, len(list))
	for i, q := range list {
		out[i] = q.ID
	}
	return out
}

func open(t *testing.T) *fixture {
	t.Helper()
	st, err := storetest.OpenPath(filepath.Join(t.TempDir(), "trebi.db"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = st.Close() })
	now := time.Now().UTC().Format(time.RFC3339)
	for _, q := range []string{
		`INSERT INTO job_index (id, workspace_id, name, path, kind, updated_at) VALUES ('agt_ellis', 'ws_1', 'ellis', 'p', 'agent', '` + now + `')`,
		`INSERT INTO job_index (id, workspace_id, name, path, owner_id, updated_at) VALUES ('jb_tp', 'ws_1', 'ellis/transfer-purpose', 'p', 'agt_ellis', '` + now + `')`,
		`INSERT INTO job_index (id, workspace_id, name, path, updated_at) VALUES ('jb_solo', 'ws_1', 'solo', 'p', '` + now + `')`,
		`INSERT INTO audiences (id, instance, room, members, created_at) VALUES
			('aud_lf', 'con_wa', 'lf@g.us', 'con_wa:11` + "\n" + `con_wa:22', 't1'),
			('aud_emma', 'con_wa', '22@lid', 'con_wa:22', 't1'),
			('aud_fritz', 'con_wa', '11@lid', 'con_wa:11', 't1')`,
	} {
		if _, err := st.DB().Exec(q); err != nil {
			t.Fatalf("%s: %v", q, err)
		}
	}
	f := &fixture{st: st, jr: journal.New(st), aud: audience.New(st, nil, nil), now: time.Now().UTC()}
	f.qs = questions.New(st, f.jr, lookup{"Fritz", "Emma", "Larco"}).WithClock(func() time.Time { return f.now })
	return f
}
