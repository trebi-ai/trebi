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

	"github.com/trebi-ai/trebi/internal/journal"
	"github.com/trebi-ai/trebi/internal/state"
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

func lineIDs(res journal.HotResult) []string {
	out := []string{}
	for _, l := range res.Lines {
		out = append(out, l.ID)
	}
	return out
}
