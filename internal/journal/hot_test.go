package journal_test

import (
	"context"
	"database/sql"
	"encoding/json"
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

func TestHotThreshold(t *testing.T) {
	t.Parallel()
	_, j := open(t)
	var rows []journal.Entry
	for i := range 40 {
		rows = append(rows, journal.Entry{OwnerID: "jb_a", Kind: journal.KindRun, Text: fmt.Sprintf("routine update filler %d", i)})
	}
	for range 4 {
		rows = append(rows, journal.Entry{OwnerID: "jb_a", Kind: journal.KindRun, Text: "routine alpha"}, journal.Entry{OwnerID: "jb_a", Kind: journal.KindRun, Text: "routine beta"})
	}
	appendAll(t, j, rows...)
	ids := appendAll(t, j,
		journal.Entry{OwnerID: "jb_a", Kind: journal.KindNote, Text: "zebra crossing plan"},
		journal.Entry{OwnerID: "jb_a", Kind: journal.KindNote, Text: "alpha and beta together"},
		journal.Entry{OwnerID: "jb_a", Kind: journal.KindBooked, Text: "Serra Verde Express booked for Dec 29"},
	)
	zebra, both, serra := ids[0], ids[1], ids[2]
	for _, tc := range []struct {
		name, text string
		want       []string
	}{
		{"one rare term passes", "the zebra", []string{zebra}},
		{"two normal terms pass", "alpha beta", []string{both}},
		{"one normal term does not", "alpha", []string{}},
		{"a common term does not count", "routine alpha", []string{}},
		{"a term not in the journal is dropped", "xylophone alpha beta", []string{both}},
		{"verda does not match verde", "we booked serra verda for the 29th", []string{serra}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			res := hot(t, j, journal.HotQuery{Text: tc.text})
			if got := lineIDs(res); !slices.Equal(got, tc.want) {
				t.Fatalf("lines %v, want %v (terms %v rare %v)", got, tc.want, res.Terms, res.Rare)
			}
			if slices.Contains(res.Terms, "routine") || slices.Contains(res.Terms, "xylophone") {
				t.Fatalf("terms %v", res.Terms)
			}
		})
	}
	res := hot(t, j, journal.HotQuery{Text: "we booked serra verda"})
	if len(res.Lines) != 1 || slices.Contains(res.Lines[0].Matched, "verde") || !slices.Contains(res.Rare, "serra") {
		t.Fatalf("serra: %+v", res)
	}
	if res := hot(t, j, journal.HotQuery{Text: "alpha"}); len(res.Dropped) == 0 {
		t.Fatalf("a hit under the threshold is in Dropped: %+v", res)
	}

	// 40 terms keep the 24 rarest: word i is in i rows.
	_, j2 := open(t)
	var words []string
	for i := 1; i <= 40; i++ {
		words = append(words, fmt.Sprintf("w%02d", i))
	}
	for k := range words {
		appendAll(t, j2, journal.Entry{OwnerID: "jb_a", Kind: journal.KindRun, Text: strings.Join(words[k:], " ")})
	}
	cfg := hotConfig()
	cfg.CommonRatio = 0.99
	res = hot(t, j2, journal.HotQuery{Text: strings.Join(words, " "), Config: cfg})
	if !slices.Equal(res.Terms, words[:24]) {
		t.Fatalf("terms %v", res.Terms)
	}
}

func TestHotLines(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	st, j := open(t)
	sts := state.NewStore(st.DB(), state.Limits{}, nil, nil).WithJournal(j)
	j.WithRecords(sts)
	long := "Pineapple " + strings.Repeat("word ", 60)
	larco := audience.Place{Instance: "con_wa", Room: "larco@g.us"}
	exec(t, st, `INSERT INTO events (id, connector, instance, received_at, trace_id, room, raw_json) VALUES
		('e1','whatsapp','con_wa','2026-12-01T10:00:00Z','t','larco@g.us','{"room":{"id":"larco@g.us","name":"Larco Finance"}}')`)
	ids := appendAll(t, j,
		journal.Entry{OwnerID: "jb_a", Kind: journal.KindNote, Text: long},
		journal.Entry{OwnerID: "jb_a", Kind: journal.KindMessage, Dir: journal.DirIn, ConversationID: "c1", Place: larco, Person: "con_wa:22@lid",
			Text: "the mango invoice is secret text"},
		journal.Entry{OwnerID: "agt_ellis", Kind: journal.KindArtifact, Ref: "art_1@10", Text: "Larco trip: Curitiba (trip-2026 v10, markdown)\nThe guava train."},
		journal.Entry{OwnerID: "jb_a", Kind: journal.KindRun, Text: "ellis/a complete after 3s; trigger: lychee charge secret summary"},
	)
	if _, err := sts.Put(ctx, state.Owner{ID: "jb_b", WorkspaceID: "ws_1"}, "trips", []state.Row{{Key: "papaya", Value: json.RawMessage(`{"title":"papaya trip"}`)}}, state.ModeUpsert); err != nil {
		t.Fatal(err)
	}
	people := audience.NewPeople([]audience.Person{{Name: "Emma", IDs: []string{"con_wa:22@lid"}, Role: audience.RoleMember}}, nil)
	scope := journal.ReadScope{Family: []string{"agt_ellis", "jb_a", "jb_b"}}
	line := func(text string) journal.HotLine {
		t.Helper()
		res := hot(t, j, journal.HotQuery{Text: text, Scope: scope, People: people})
		if len(res.Lines) != 1 {
			t.Fatalf("%q: lines %+v", text, res.Lines)
		}
		return res.Lines[0]
	}
	note := line("pineapple")
	if !strings.HasPrefix(note.Text, "Note (note) by ellis/a, ") || strings.Contains(note.Text, "\n") || !strings.HasSuffix(note.Text, "["+ids[0]+"]") {
		t.Fatalf("note line %q", note.Text)
	}
	if body := note.Text[strings.Index(note.Text, ": ")+2 : strings.LastIndex(note.Text, " [")]; len([]rune(body)) != 161 {
		t.Fatalf("note body %d runes: %q", len([]rune(body)), body)
	}
	msg := line("mango")
	if !strings.HasPrefix(msg.Text, "Emma wrote in Larco Finance, ") || !strings.Contains(msg.Text, "Matched: mango.") || strings.Contains(msg.Text, "secret") {
		t.Fatalf("message line %q", msg.Text)
	}
	art := line("guava")
	if !strings.HasPrefix(art.Text, `Artifact "Larco trip: Curitiba" (trip-2026 v10), saved `) || !strings.Contains(art.Text, " by ellis. Matched: guava.") {
		t.Fatalf("artifact line %q", art.Text)
	}
	// A live record matches by the words of its state row in the journal.
	res := hot(t, j, journal.HotQuery{Text: "papaya", Scope: scope, People: people})
	var rec, row string
	for _, l := range res.Lines {
		if strings.HasPrefix(l.ID, "sr_") {
			rec = l.Text
		} else {
			row = l.Text
		}
	}
	if !strings.HasPrefix(rec, "Record trips/papaya of ellis/b, changed ") || !strings.HasPrefix(row, "State ") || !strings.Contains(row, "trips: papaya by ellis/b, ") {
		t.Fatalf("record lines %+v", res.Lines)
	}
	run := line("lychee")
	if !strings.HasPrefix(run.Text, "Run of ellis/a, ") || strings.Contains(run.Text, "secret") {
		t.Fatalf("run line %q", run.Text)
	}
}

func TestHotExcludes(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	st, j := open(t)
	sts := state.NewStore(st.DB(), state.Limits{}, nil, nil)
	j.WithRecords(sts)
	now := time.Now()
	ids := appendAll(t, j,
		journal.Entry{OwnerID: "jb_a", Kind: journal.KindNote, RunID: "run_self", Text: "kumquat one"},
		journal.Entry{OwnerID: "jb_a", Kind: journal.KindMessage, ConversationID: "c_self", Text: "kumquat two"},
		journal.Entry{OwnerID: "jb_b", Kind: journal.KindNote, Text: "kumquat three"},
		journal.Entry{OwnerID: "jb_a", Kind: journal.KindNote, Text: "kumquat four"},
		journal.Entry{OwnerID: "jb_a", Kind: journal.KindNote, Text: "kumquat five", At: now.Add(-72 * time.Hour)},
		journal.Entry{OwnerID: "jb_a", Kind: journal.KindNote, Text: "kumquat six"},
	)
	if _, err := sts.Put(ctx, state.Owner{ID: "jb_a", WorkspaceID: "ws_1"}, "fruit", []state.Row{{Key: "k", Value: json.RawMessage(`{"name":"kumquat"}`)}}, state.ModeUpsert); err != nil {
		t.Fatal(err)
	}
	if _, err := st.DB().Exec(`UPDATE state_rows SET updated_at = ?`, now.Add(-72*time.Hour).UTC().Format(time.RFC3339Nano)); err != nil {
		t.Fatal(err)
	}
	cfg := hotConfig()
	cfg.RareMinDocs, cfg.MaxLines = 10, 5
	res := hot(t, j, journal.HotQuery{
		Text: "kumquat", Scope: journal.ReadScope{Family: []string{"agt_ellis", "jb_a", "jb_b"}}, Config: cfg,
		ExcludeRun: "run_self", ExcludeConversation: "c_self", ExcludeOwner: "jb_b", Shown: map[string]bool{ids[5]: true},
	})
	if got := lineIDs(res); !slices.Equal(got, []string{ids[3]}) {
		t.Fatalf("lines %v, want only %s", got, ids[3])
	}
}

func TestHotDocFreqPrefix(t *testing.T) {
	t.Parallel()
	_, j := open(t)
	appendAll(t, j,
		journal.Entry{OwnerID: "jb_a", Kind: journal.KindRun, Text: "pierre"},
		journal.Entry{OwnerID: "jb_a", Kind: journal.KindRun, Text: "pierre again"},
		journal.Entry{OwnerID: "jb_a", Kind: journal.KindRun, Text: "piers"},
		journal.Entry{OwnerID: "jb_a", Kind: journal.KindRun, Text: "piers again"},
		journal.Entry{OwnerID: "jb_a", Kind: journal.KindRun, Text: "pie"},
	)
	for range 4 {
		appendAll(t, j, journal.Entry{OwnerID: "jb_a", Kind: journal.KindRun, Text: "pies"})
	}
	cfg := hotConfig()
	cfg.RareMinDocs, cfg.CommonRatio = 3, 0.9
	// df(pier) = 2 + 2 = 4 is over the rare cut; df(pie) counts only pie.
	res := hot(t, j, journal.HotQuery{Text: "pier pie", Config: cfg})
	if !slices.Equal(res.Terms, []string{"pie", "pier"}) || !slices.Equal(res.Rare, []string{"pie"}) {
		t.Fatalf("terms %v rare %v", res.Terms, res.Rare)
	}
}

func TestHotQueryPlan(t *testing.T) {
	t.Parallel()
	st, _ := open(t)
	rows, err := st.DB().Query(`EXPLAIN QUERY PLAN SELECT j.id FROM journal_fts JOIN journal j ON j.seq = journal_fts.rowid
		LEFT JOIN job_index ji ON ji.id = j.owner_id
		WHERE journal_fts MATCH ? AND j.family_id IN (?, ?) AND j.workspace_id = ? AND j.at >= ? AND j.run_id <> ?
		ORDER BY bm25(journal_fts) LIMIT 200`, `"serra"*`, "agt_ellis", "jb_a", "ws_1", "2026-01-01", "r")
	if err != nil {
		t.Fatal(err)
	}
	defer rows.Close()
	var plan []string
	for rows.Next() {
		var id, parent, unused int
		var detail string
		if err := rows.Scan(&id, &parent, &unused, &detail); err != nil {
			t.Fatal(err)
		}
		plan = append(plan, detail)
	}
	all := strings.Join(plan, "\n")
	if !strings.Contains(all, "SCAN journal_fts VIRTUAL TABLE INDEX") || !strings.Contains(all, "SEARCH j USING INTEGER PRIMARY KEY") ||
		slices.ContainsFunc(plan, func(l string) bool { return l == "SCAN j" || strings.HasPrefix(l, "SCAN j ") }) {
		t.Fatalf("plan:\n%s", all)
	}
}

func BenchmarkHot(b *testing.B) {
	st, j := open(b)
	ctx := context.Background()
	if err := st.WithTx(ctx, func(tx *sql.Tx) error {
		for i := range 100000 {
			if _, err := j.AppendTx(ctx, tx, journal.Entry{OwnerID: "jb_a", Kind: journal.KindRun, Text: fmt.Sprintf("row %d word%d topic%d shared text", i, i%5000, i%97)}); err != nil {
				return err
			}
		}
		return nil
	}); err != nil {
		b.Fatal(err)
	}
	var words []string
	for i := range 24 {
		words = append(words, fmt.Sprintf("word%d", 1000+i*37))
	}
	q := journal.HotQuery{Text: strings.Join(words, " "), Scope: journal.ReadScope{Family: []string{"agt_ellis", "jb_a", "jb_b"}}, Now: time.Now(), Config: hotConfig()}
	b.ResetTimer()
	for range b.N {
		if _, err := j.Hot(ctx, q); err != nil {
			b.Fatal(err)
		}
	}
}

func TestPlaceLabel(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	st, j := open(t)
	exec(t, st,
		`INSERT INTO conversations (id, workspace_id, key, title, created_at, updated_at) VALUES ('cui','ws_1','k','Trip plan','t','t')`,
		`INSERT INTO events (id, connector, instance, received_at, trace_id, room, raw_json) VALUES
			('e1','whatsapp','con_wa','2026-12-01T10:00:00Z','t','g1@g.us','{"room":{"id":"g1@g.us","name":"Old name"}}'),
			('e2','whatsapp','con_wa','2026-12-02T10:00:00Z','t','g1@g.us','{"room":{"id":"g1@g.us","name":"Larco Finance"}}')`,
	)
	for place, want := range map[audience.Place]string{
		audience.UIPlace("cui"):                          "Trip plan",
		{Instance: "con_wa", Room: "g1@g.us"}:            "Larco Finance",
		{Instance: "con_wa", Room: "unknown@s.whatsapp"}: "unknown@s.whatsapp",
	} {
		if got := j.PlaceLabel(ctx, place); got != want {
			t.Errorf("PlaceLabel(%v) = %q, want %q", place, got, want)
		}
	}
}

func exec(t *testing.T, st *store.Store, qs ...string) {
	t.Helper()
	for _, q := range qs {
		if _, err := st.DB().Exec(q); err != nil {
			t.Fatalf("%s: %v", q, err)
		}
	}
}

// hotConfig makes the classes plain in a small journal: rare up to 2 rows,
// common above 20% of the rows.
func hotConfig() journal.HotConfig {
	return journal.HotConfig{Window: 48 * time.Hour, MaxLines: 5, NoteRunes: 160, RareRatio: 0.001, RareMinDocs: 2, CommonRatio: 0.2, MinNormal: 2, MaxTerms: 24}
}

func hot(t *testing.T, j *journal.Service, q journal.HotQuery) journal.HotResult {
	t.Helper()
	if q.Now.IsZero() {
		q.Now = time.Now()
	}
	if q.Config == (journal.HotConfig{}) {
		q.Config = hotConfig()
	}
	res, err := j.Hot(context.Background(), q)
	if err != nil {
		t.Fatal(err)
	}
	return res
}

func TestHotCountOnly(t *testing.T) {
	t.Parallel()
	_, j := open(t)
	at := time.Now().UTC().Add(-time.Hour).Truncate(time.Second)
	ids := appendAll(t, j, journal.Entry{OwnerID: "jb_a", Kind: journal.KindNote, Text: "zebra crossing plan", At: at})
	res := hot(t, j, journal.HotQuery{Text: "zebra", CountOnly: true})
	if len(res.Lines) != 1 || res.Lines[0].ID != ids[0] {
		t.Fatalf("lines = %+v", res.Lines)
	}
	line := res.Lines[0]
	if line.Text != "" {
		t.Fatalf("CountOnly filled Text: %q", line.Text)
	}
	if line.Owner != "ellis/a" {
		t.Fatalf("Owner = %q, want ellis/a", line.Owner)
	}
	if line.At.IsZero() || !line.At.Equal(at) {
		t.Fatalf("At = %v, want %v", line.At, at)
	}
	full := hot(t, j, journal.HotQuery{Text: "zebra"})
	if len(full.Lines) != 1 || full.Lines[0].Text == "" {
		t.Fatalf("regular hot has no text: %+v", full.Lines)
	}
}

func lineIDs(res journal.HotResult) []string {
	out := []string{}
	for _, l := range res.Lines {
		out = append(out, l.ID)
	}
	return out
}
