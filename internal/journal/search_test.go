package journal_test

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/trebi-ai/trebi/internal/audience"
	"github.com/trebi-ai/trebi/internal/journal"
	"github.com/trebi-ai/trebi/internal/state"
	"github.com/trebi-ai/trebi/internal/store"
)

func TestTerms(t *testing.T) {
	t.Parallel()
	for in, want := range map[string][]string{
		"Ação":                              {"acao"},
		"the train de que a":                {"train"},
		"Serra Verde, SERRA verde! $413.03": {"serra", "verde", "413", "03"},
		"a e o":                             nil,
	} {
		if got := journal.Terms(in); !slices.Equal(got, want) {
			t.Errorf("Terms(%q) = %v, want %v", in, got, want)
		}
	}
}

func TestSearchRanking(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	_, j := open(t)
	now := time.Now().UTC()
	note, err := j.Note(ctx, journal.NoteInput{OwnerID: "jb_a", Kind: journal.KindBooked, Text: "Serra Verde train booked"})
	if err != nil {
		t.Fatal(err)
	}
	msg := appendAll(t, j, journal.Entry{OwnerID: "jb_a", Kind: journal.KindMessage, Dir: journal.DirIn, ConversationID: "c1", Text: "Serra Verde train booked"})[0]
	hits := search(t, j, journal.Query{Text: "serra verde"})
	if ids(hits)[0] != note.ID || !slices.Contains(ids(hits), msg) {
		t.Fatalf("note first: %v", ids(hits))
	}
	if hits[0].Text == "" || hits[1].Text != "" || !slices.Equal(hits[0].Matched, []string{"serra", "verde"}) || !strings.Contains(hits[1].Snippet, "[Serra]") {
		t.Fatalf("hit shape: %+v", hits)
	}

	p1, p2 := audience.Place{Instance: "con_wa", Room: "r1"}, audience.Place{Instance: "con_wa", Room: "r2"}
	other := appendAll(t, j, journal.Entry{OwnerID: "jb_a", Kind: journal.KindMessage, Dir: journal.DirIn, ConversationID: "c2", Place: p2, Text: "lunch at the bakery"})[0]
	same := appendAll(t, j, journal.Entry{OwnerID: "jb_a", Kind: journal.KindMessage, Dir: journal.DirIn, ConversationID: "c3", Place: p1, Text: "lunch at the bakery"})[0]
	if got := ids(search(t, j, journal.Query{Text: "bakery", Caller: journal.Caller{Place: p1}})); !slices.Equal(got, []string{same, other}) {
		t.Fatalf("same room first: %v", got)
	}
	if got := ids(search(t, j, journal.Query{Text: "bakery", Caller: journal.Caller{Place: p2}})); !slices.Equal(got, []string{other, same}) {
		t.Fatalf("other room first: %v", got)
	}

	ids2 := appendAll(t, j,
		journal.Entry{OwnerID: "jb_a", Kind: journal.KindMessage, Dir: journal.DirIn, ConversationID: "c4", Text: "dentist appointment", At: now.Add(-30 * 24 * time.Hour)},
		journal.Entry{OwnerID: "jb_a", Kind: journal.KindMessage, Dir: journal.DirIn, ConversationID: "c5", Text: "dentist appointment", At: now.Add(-24 * time.Hour)})
	if got := ids(search(t, j, journal.Query{Text: "dentist"})); !slices.Equal(got, []string{ids2[1], ids2[0]}) {
		t.Fatalf("newer first: %v", got)
	}

	var five []journal.Entry
	for i := range 5 {
		five = append(five, journal.Entry{OwnerID: "jb_a", Kind: journal.KindMessage, Dir: journal.DirIn, ConversationID: "c6", Text: fmt.Sprintf("invoice %d paid", i)})
	}
	appendAll(t, j, five...)
	hits = search(t, j, journal.Query{Text: "invoice", Group: true})
	if len(hits) != 1 || hits[0].More != 4 {
		t.Fatalf("group: %+v", hits)
	}
	if hits := search(t, j, journal.Query{Text: "invoice"}); len(hits) != 5 {
		t.Fatalf("no group: %d", len(hits))
	}
	if _, err := j.Search(ctx, journal.Query{Text: "the a de"}); !errors.Is(err, journal.ErrInvalid) {
		t.Fatalf("no terms: %v", err)
	}
}

func TestSearchAudience(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	st, j := open(t)
	f := newAudienceScope(t, st)
	emmaMsg := appendAll(t, j, journal.Entry{OwnerID: "agt_ellis", Kind: journal.KindMessage, Dir: journal.DirIn, ConversationID: "c_emma", Place: f.emmaPlace, Text: "budget for Emma"})[0]
	larcoMsg := appendAll(t, j, journal.Entry{OwnerID: "jb_a", Kind: journal.KindMessage, Dir: journal.DirIn, ConversationID: "c_larco", Place: f.larcoPlace, Text: "budget for Larco"})[0]
	record := appendAll(t, j, journal.Entry{OwnerID: "jb_b", Kind: journal.KindArtifact, AudienceID: journal.Record, Ref: "art_1@1", Text: "budget sheet"})[0]
	jobLegacy := appendAll(t, j, journal.Entry{OwnerID: "jb_a", Kind: journal.KindNote, AudienceID: audience.Legacy, Text: "budget legacy of a"})[0]
	agentLegacy := appendAll(t, j, journal.Entry{OwnerID: "agt_ellis", Kind: journal.KindNote, AudienceID: audience.Legacy, Text: "budget legacy of agent"})[0]

	vis := f.visible(t)
	job := journal.ReadScope{Family: f.family, Visible: &vis, SelfOwner: "jb_a"}
	got := ids(search(t, j, journal.Query{Text: "budget", Scope: job}))
	slices.Sort(got)
	want := []string{larcoMsg, record, jobLegacy}
	slices.Sort(want)
	if !slices.Equal(got, want) {
		t.Fatalf("job scope: %v, want %v", got, want)
	}
	agent := journal.ReadScope{Family: f.family, Visible: &vis}
	if got := ids(search(t, j, journal.Query{Text: "legacy", Scope: agent})); len(got) != 0 {
		t.Fatalf("agent reads a legacy note: %v", got)
	}
	if got := ids(search(t, j, journal.Query{Text: "budget"})); len(got) != 5 || !slices.Contains(got, agentLegacy) {
		t.Fatalf("person: %v", got)
	}

	if err := f.aud.SetShared(ctx, "ws_1", f.emmaPlace, true, "test"); err != nil {
		t.Fatal(err)
	}
	vis = f.visible(t)
	job.Visible = &vis
	if got := ids(search(t, j, journal.Query{Text: "emma", Scope: job})); !slices.Equal(got, []string{emmaMsg}) {
		t.Fatalf("shared room: %v", got)
	}
}

func TestSearchRecords(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	st, j := open(t)
	sts := state.NewStore(st.DB(), state.Limits{}, nil, nil)
	j.WithRecords(sts)
	put := func(owner, key, value string) {
		t.Helper()
		if _, err := sts.Put(ctx, state.Owner{ID: owner, WorkspaceID: "ws_1"}, "trips", []state.Row{{Key: key, Value: json.RawMessage(value)}}, state.ModeUpsert); err != nil {
			t.Fatal(err)
		}
	}
	put("jb_b", "serra", `{"title":"Serra Verde train on Dec 29"}`)
	put("jb_b", "expired", `{"title":"Serra Verde old plan"}`)
	put("jb_solo", "solo", `{"title":"Serra Verde of another family"}`)
	if _, err := st.DB().Exec(`UPDATE state_rows SET expires_at = '2000-01-01T00:00:00Z' WHERE key = 'expired'`); err != nil {
		t.Fatal(err)
	}
	vis := audience.Visibility{}
	scope := journal.ReadScope{Family: []string{"agt_ellis", "jb_a", "jb_b"}, Visible: &vis, SelfOwner: "jb_a"}
	hits := search(t, j, journal.Query{Text: "serra verde", Scope: scope, Records: true})
	if len(hits) != 1 {
		t.Fatalf("hits: %+v", hits)
	}
	h := hits[0]
	if !strings.HasPrefix(h.ID, "sr_") || h.Kind != journal.KindState || h.Ref != "trips/serra" || h.Owner != "ellis/b" || !strings.Contains(h.Text, "Dec 29") ||
		!slices.Equal(h.Matched, []string{"serra", "verde"}) || h.At.IsZero() {
		t.Fatalf("record hit: %+v", h)
	}
	if hits := search(t, j, journal.Query{Text: "serra verde", Scope: scope}); len(hits) != 0 {
		t.Fatalf("records off: %+v", hits)
	}
	if hits := search(t, j, journal.Query{Text: "serra", Scope: scope, Records: true, Kinds: []journal.Kind{journal.KindNote}}); len(hits) != 0 {
		t.Fatalf("records with note kinds: %+v", hits)
	}
	if hits := search(t, j, journal.Query{Text: "serra", Records: true, WorkspaceID: "ws_1"}); len(hits) != 2 {
		t.Fatalf("person over the workspace: %+v", hits)
	}
	d, err := j.Show(ctx, "", h.ID, scope)
	if err != nil || d.Record == nil || d.Record.Key != "serra" {
		t.Fatalf("show record: %+v %v", d, err)
	}
}

func TestSearchFilters(t *testing.T) {
	t.Parallel()
	_, j := open(t)
	now := time.Now().UTC()
	room := audience.Place{Instance: "con_wa", Room: "g1"}
	got := appendAll(t, j,
		journal.Entry{OwnerID: "jb_a", Kind: journal.KindNote, Text: "alpha old", At: now.Add(-10 * 24 * time.Hour)},
		journal.Entry{OwnerID: "jb_a", Kind: journal.KindMessage, Dir: journal.DirIn, Place: room, Text: "alpha room"},
		journal.Entry{OwnerID: "jb_b", Kind: journal.KindDone, RunID: "run_1", Text: "alpha run"},
		journal.Entry{OwnerID: "jb_b", Kind: journal.KindRun, Text: "alpha end"})
	old, inRoom, ofRun, end := got[0], got[1], got[2], got[3]
	for name, c := range map[string]struct {
		q    journal.Query
		want []string
	}{
		"since":        {journal.Query{Since: now.Add(-24 * time.Hour)}, []string{inRoom, ofRun, end}},
		"room":         {journal.Query{Room: "con_wa/g1"}, []string{inRoom}},
		"room id":      {journal.Query{Room: "g1"}, []string{inRoom}},
		"kinds":        {journal.Query{Kinds: []journal.Kind{journal.KindRun, journal.KindDone}}, []string{ofRun, end}},
		"exclude run":  {journal.Query{ExcludeRun: "run_1"}, []string{old, inRoom, end}},
		"exclude jb_b": {journal.Query{ExcludeOwner: "jb_b"}, []string{old, inRoom}},
	} {
		c.q.Text = "alpha"
		hits := ids(search(t, j, c.q))
		slices.Sort(hits)
		slices.Sort(c.want)
		if !slices.Equal(hits, c.want) {
			t.Errorf("%s: %v, want %v", name, hits, c.want)
		}
	}
	var many []journal.Entry
	for i := range 25 {
		many = append(many, journal.Entry{OwnerID: "jb_a", Kind: journal.KindNote, Text: fmt.Sprintf("bravo %d", i)})
	}
	appendAll(t, j, many...)
	if hits := search(t, j, journal.Query{Text: "bravo", Limit: 25}); len(hits) != 20 {
		t.Fatalf("limit 25: %d", len(hits))
	}
	if hits := search(t, j, journal.Query{Text: "bravo"}); len(hits) != 8 {
		t.Fatalf("default limit: %d", len(hits))
	}
}

func TestShowContext(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	st, j := open(t)
	f := newAudienceScope(t, st)
	var rows []journal.Entry
	for i := range 9 {
		e := journal.Entry{OwnerID: "jb_a", Kind: journal.KindMessage, Dir: journal.DirIn, ConversationID: "c_larco", Place: f.larcoPlace, Text: fmt.Sprintf("line %d", i)}
		if i == 2 {
			e.Place = f.emmaPlace // a row that the Larco viewer does not read
		}
		rows = append(rows, e)
	}
	msgs := appendAll(t, j, rows...)
	vis := f.visible(t)
	scope := journal.ReadScope{Family: f.family, Visible: &vis, SelfOwner: "jb_a"}
	d, err := j.Show(ctx, "ws_1", msgs[4], scope)
	if err != nil || d.Entry == nil || d.Entry.ID != msgs[4] {
		t.Fatalf("show: %+v %v", d, err)
	}
	var ctxIDs []string
	for _, e := range d.Context {
		ctxIDs = append(ctxIDs, e.ID)
	}
	if want := []string{msgs[0], msgs[1], msgs[3], msgs[5], msgs[6], msgs[7]}; !slices.Equal(ctxIDs, want) {
		t.Fatalf("context: %v, want %v", ctxIDs, want)
	}
	if d, _ := j.Show(ctx, "", msgs[4], journal.ReadScope{}); len(d.Context) != 6 {
		t.Fatalf("person context: %d", len(d.Context))
	}
	if _, err := j.Show(ctx, "ws_1", msgs[2], scope); !errors.Is(err, journal.ErrNotFound) {
		t.Fatalf("hidden row: %v", err)
	}
	if _, err := j.Show(ctx, "ws_2", msgs[4], journal.ReadScope{}); !errors.Is(err, journal.ErrNotFound) {
		t.Fatalf("other workspace: %v", err)
	}

	sts := state.NewStore(st.DB(), state.Limits{}, nil, nil)
	j.WithRecords(sts)
	if _, err := sts.Put(ctx, state.Owner{ID: "jb_solo", WorkspaceID: "ws_1"}, "c", []state.Row{{Key: "k", Value: json.RawMessage(`{"a":"b"}`)}}, state.ModeUpsert); err != nil {
		t.Fatal(err)
	}
	var rowid int64
	if err := st.DB().QueryRow(`SELECT rowid FROM state_rows WHERE owner_id = 'jb_solo'`).Scan(&rowid); err != nil {
		t.Fatal(err)
	}
	if _, err := j.Show(ctx, "", fmt.Sprintf("sr_%d", rowid), scope); !errors.Is(err, journal.ErrNotFound) {
		t.Fatalf("record of another family: %v", err)
	}
	if d, err := j.Show(ctx, "", fmt.Sprintf("sr_%d", rowid), journal.ReadScope{}); err != nil || d.Record == nil {
		t.Fatalf("person record: %+v %v", d, err)
	}

	art := appendAll(t, j, journal.Entry{OwnerID: "jb_a", Kind: journal.KindArtifact, Ref: "art_gone@3", Text: "Trip plan v3"})[0]
	if d, err := j.Show(ctx, "", art, scope); err != nil || !d.Removed {
		t.Fatalf("removed version: %+v %v", d, err)
	}
}

// audienceScope is a Larco Finance group of two people and Emma's direct
// chat, as in TestListAndRecentScope.
type audienceScope struct {
	aud                   *audience.Service
	larcoPlace, emmaPlace audience.Place
	larco                 string
	family                []string
}

func newAudienceScope(t *testing.T, st *store.Store) audienceScope {
	t.Helper()
	ctx := context.Background()
	f := audienceScope{
		aud:        audience.New(st, nil, nil),
		larcoPlace: audience.Place{Instance: "con_wa", Room: "larco@g.us"},
		emmaPlace:  audience.Place{Instance: "con_wa", Room: "222@s.whatsapp.net"},
		family:     []string{"agt_ellis", "jb_a", "jb_b"},
	}
	var err error
	if f.larco, err = f.aud.Stamp(ctx, f.larcoPlace, []audience.Member{"con_wa:111", "con_wa:222"}); err != nil {
		t.Fatal(err)
	}
	if _, err := f.aud.Stamp(ctx, f.emmaPlace, []audience.Member{"con_wa:222"}); err != nil {
		t.Fatal(err)
	}
	return f
}

// visible is the visibility of the Larco Finance viewer.
func (f audienceScope) visible(t *testing.T) audience.Visibility {
	t.Helper()
	ctx := context.Background()
	viewer, err := f.aud.Get(ctx, "ws_1", f.larco)
	if err != nil {
		t.Fatal(err)
	}
	vis, err := f.aud.Visible(ctx, "ws_1", viewer)
	if err != nil {
		t.Fatal(err)
	}
	return vis
}

func appendAll(t *testing.T, j *journal.Service, es ...journal.Entry) []string {
	t.Helper()
	var out []string
	for _, e := range es {
		id, err := j.Append(context.Background(), e)
		if err != nil {
			t.Fatal(err)
		}
		out = append(out, id)
	}
	return out
}

func search(t *testing.T, j *journal.Service, q journal.Query) []journal.Hit {
	t.Helper()
	hits, err := j.Search(context.Background(), q)
	if err != nil {
		t.Fatal(err)
	}
	return hits
}

func ids(hits []journal.Hit) []string {
	out := []string{}
	for _, h := range hits {
		out = append(out, h.ID)
	}
	return out
}
