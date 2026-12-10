package journal_test

import (
	"context"
	"database/sql"
	"errors"
	"path/filepath"
	"slices"
	"testing"
	"time"

	"github.com/trebi-ai/trebi/internal/audience"
	"github.com/trebi-ai/trebi/internal/journal"
	"github.com/trebi-ai/trebi/internal/store"
	"github.com/trebi-ai/trebi/internal/storetest"
)

func TestAppendIndexesAndForgets(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	st, j := open(t)
	id, err := j.Append(ctx, journal.Entry{OwnerID: "jb_a", Kind: journal.KindMessage, Dir: journal.DirIn,
		ConversationID: "c1", Text: "The Serra Verde train is booked"})
	if err != nil {
		t.Fatal(err)
	}
	if got := matches(t, st, "serra verde"); !slices.Equal(got, []string{id}) {
		t.Fatalf("match: %v, want %s", got, id)
	}
	var family, ws string
	if err := st.DB().QueryRow(`SELECT family_id, workspace_id FROM journal WHERE id = ?`, id).Scan(&family, &ws); err != nil || family != "agt_ellis" || ws != "ws_1" {
		t.Fatalf("family %q workspace %q (err %v)", family, ws, err)
	}
	if _, err := j.Append(ctx, journal.Entry{OwnerID: "jb_a", Kind: "nope", Text: "x"}); !errors.Is(err, journal.ErrInvalid) {
		t.Fatalf("unknown kind: %v", err)
	}
	if _, err := j.Append(ctx, journal.Entry{OwnerID: "jb_a", Kind: journal.KindNote, Text: "  "}); !errors.Is(err, journal.ErrInvalid) {
		t.Fatalf("no text: %v", err)
	}
	withTx(t, st, func(tx *sql.Tx) error {
		n, err := j.ForgetTx(ctx, tx, journal.Forget{ConversationID: "c1"})
		if n != 1 {
			t.Errorf("forget: %d", n)
		}
		return err
	})
	if got := matches(t, st, "serra"); len(got) != 0 || count(t, st, `SELECT COUNT(*) FROM journal`) != 0 {
		t.Fatalf("after forget: %v", got)
	}
	for _, title := range []string{"Trip plan", "Trip plan v2"} {
		withTx(t, st, func(tx *sql.Tx) error {
			_, err := j.ReplaceTx(ctx, tx, journal.Entry{OwnerID: "agt_ellis", Kind: journal.KindArtifact, Ref: "art_1@1", Text: title})
			return err
		})
	}
	if n := count(t, st, `SELECT COUNT(*) FROM journal WHERE ref = 'art_1@1'`); n != 1 {
		t.Fatalf("replace rows: %d", n)
	}
	if got := matches(t, st, "v2"); len(got) != 1 {
		t.Fatalf("replace index: %v", got)
	}
	if got := matches(t, st, "trip"); len(got) != 1 {
		t.Fatalf("old entry stays indexed: %v", got)
	}
	withTx(t, st, func(tx *sql.Tx) error {
		_, err := j.ForgetTx(ctx, tx, journal.Forget{Kind: journal.KindArtifact, RefPrefix: "art_1@"})
		return err
	})
	if n := count(t, st, `SELECT COUNT(*) FROM journal`); n != 0 {
		t.Fatalf("forget by ref: %d rows", n)
	}
}

func TestFamilyOf(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	_, j := open(t)
	for _, c := range []struct {
		owner, family string
		owners        []string
	}{
		{"jb_a", "agt_ellis", []string{"agt_ellis", "jb_a", "jb_b"}},
		{"agt_ellis", "agt_ellis", []string{"agt_ellis", "jb_a", "jb_b"}},
		{"jb_solo", "jb_solo", []string{"jb_solo"}},
		{"ws_1", "ws_1", []string{"ws_1"}},
	} {
		family, owners, err := j.FamilyOf(ctx, c.owner)
		if err != nil || family != c.family || !slices.Equal(owners, c.owners) {
			t.Errorf("%s: %q %v (err %v), want %q %v", c.owner, family, owners, err, c.family, c.owners)
		}
	}
	if _, _, err := j.FamilyOf(ctx, "jb_nope"); !errors.Is(err, journal.ErrNotFound) {
		t.Fatalf("unknown: %v", err)
	}
}

func TestAppendOutDedupes(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	st, j := open(t)
	if _, err := st.DB().Exec(`INSERT INTO runs (id, workspace_id, job_id, status, trace_id, started_at, updated_at) VALUES ('run_1', 'ws_1', 'jb_a', 'running', 't', 't', 't')`); err != nil {
		t.Fatal(err)
	}
	place := audience.Place{Instance: "con_wa", Room: "g1@g.us"}
	at := time.Date(2026, 12, 8, 22, 8, 0, 0, time.UTC)
	out := func(e journal.Entry) string {
		var id string
		withTx(t, st, func(tx *sql.Tx) error {
			var err error
			id, err = j.AppendOutTx(ctx, tx, e)
			return err
		})
		return id
	}
	// The send, then its echo.
	a := out(journal.Entry{RunID: "run_1", Place: place, Text: "What is the SERRA VERDE charge?", At: at})
	b := out(journal.Entry{OwnerID: "agt_ellis", Place: place, Text: "What is the SERRA VERDE charge?", At: at.Add(time.Minute)})
	if a != b || count(t, st, `SELECT COUNT(*) FROM journal`) != 1 {
		t.Fatalf("send then echo: %s %s", a, b)
	}
	// The echo first, then the send.
	place2 := audience.Place{Instance: "con_wa", Room: "g2@g.us"}
	c := out(journal.Entry{OwnerID: "agt_ellis", Place: place2, Text: "Booked for Dec 29", At: at})
	d := out(journal.Entry{RunID: "run_1", OwnerID: "jb_a", Place: place2, Text: "Booked for Dec 29", At: at.Add(2 * time.Minute)})
	var run string
	if err := st.DB().QueryRow(`SELECT run_id FROM journal WHERE id = ?`, c).Scan(&run); err != nil || c != d || run != "run_1" {
		t.Fatalf("echo then send: %s %s run %q (err %v)", c, d, run, err)
	}
	// The same text after 20 minutes is a new message.
	if e := out(journal.Entry{OwnerID: "agt_ellis", Place: place2, Text: "Booked for Dec 29", At: at.Add(22 * time.Minute)}); e == c {
		t.Fatal("a message after 20 minutes joined the old row")
	}
	if n := count(t, st, `SELECT COUNT(*) FROM journal WHERE room = 'g2@g.us'`); n != 2 {
		t.Fatalf("rows: %d", n)
	}
}

func TestJournalPrune(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	st, j := open(t)
	now := time.Now().UTC()
	old := now.Add(-91 * 24 * time.Hour)
	for _, e := range []journal.Entry{
		{OwnerID: "jb_a", Kind: journal.KindRun, Text: "old run", At: old},
		{OwnerID: "jb_a", Kind: journal.KindState, Text: "old state", At: old},
		{OwnerID: "jb_a", Kind: journal.KindRun, Text: "new run", At: now},
		{OwnerID: "jb_a", Kind: journal.KindNote, Text: "old note", At: old},
		{OwnerID: "jb_old", Kind: journal.KindNote, Text: "retired note", At: now},
		{OwnerID: "jb_a", Kind: journal.KindMessage, ConversationID: "gone", Text: "lost message", At: now},
	} {
		if _, err := j.Append(ctx, e); err != nil {
			t.Fatal(err)
		}
	}
	retired := now.Add(-31 * 24 * time.Hour).Format(time.RFC3339)
	if _, err := st.DB().Exec(`UPDATE job_index SET retired_at = ? WHERE id = 'jb_old'`, retired); err != nil {
		t.Fatal(err)
	}
	n, err := j.Prune(ctx, now)
	if err != nil || n != 4 {
		t.Fatalf("prune: %d (err %v), want 4", n, err)
	}
	rows, err := st.DB().Query(`SELECT text FROM journal ORDER BY seq`)
	if err != nil {
		t.Fatal(err)
	}
	defer rows.Close()
	var left []string
	for rows.Next() {
		var s string
		if err := rows.Scan(&s); err != nil {
			t.Fatal(err)
		}
		left = append(left, s)
	}
	if !slices.Equal(left, []string{"new run", "old note"}) {
		t.Fatalf("left: %v", left)
	}
	if got := matches(t, st, "retired OR lost"); len(got) != 0 {
		t.Fatalf("index keeps pruned rows: %v", got)
	}
}

func TestReadScopeWhere(t *testing.T) {
	t.Parallel()
	if cond, args := (journal.ReadScope{}).Where("j."); cond != "1=1" || args != nil {
		t.Fatalf("person: %q %v", cond, args)
	}
	vis := audience.Visibility{}
	cond, args := journal.ReadScope{Family: []string{"agt_ellis"}, Visible: &vis, SelfOwner: "jb_a"}.Where("j.")
	want := "j.family_id IN (?) AND (j.audience_id = '' OR 1=0 OR (j.audience_id = ? AND j.kind IN ('asked','decided','booked','done','note') AND j.owner_id = ?))"
	if cond != want || len(args) != 3 {
		t.Fatalf("run: %q %v", cond, args)
	}
}

func open(t *testing.T) (*store.Store, *journal.Service) {
	t.Helper()
	st, err := storetest.OpenPath(filepath.Join(t.TempDir(), "trebi.db"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = st.Close() })
	now := time.Now().UTC().Format(time.RFC3339)
	for _, q := range []string{
		`INSERT INTO job_index (id, workspace_id, name, path, kind, updated_at) VALUES ('agt_ellis', 'ws_1', 'ellis', 'p', 'agent', '` + now + `')`,
		`INSERT INTO job_index (id, workspace_id, name, path, owner_id, updated_at) VALUES ('jb_a', 'ws_1', 'ellis/a', 'p', 'agt_ellis', '` + now + `')`,
		`INSERT INTO job_index (id, workspace_id, name, path, owner_id, updated_at) VALUES ('jb_b', 'ws_1', 'ellis/b', 'p', 'agt_ellis', '` + now + `')`,
		`INSERT INTO job_index (id, workspace_id, name, path, owner_id, updated_at, retired_at) VALUES ('jb_old', 'ws_1', 'ellis/old', 'p', 'agt_ellis', '` + now + `', '` + now + `')`,
		`INSERT INTO job_index (id, workspace_id, name, path, updated_at) VALUES ('jb_solo', 'ws_1', 'solo', 'p', '` + now + `')`,
	} {
		if _, err := st.DB().Exec(q); err != nil {
			t.Fatalf("%s: %v", q, err)
		}
	}
	return st, journal.New(st)
}

func matches(t *testing.T, st *store.Store, q string) []string {
	t.Helper()
	rows, err := st.DB().Query(`SELECT j.id FROM journal_fts f JOIN journal j ON j.seq = f.rowid WHERE journal_fts MATCH ? ORDER BY j.seq`, q)
	if err != nil {
		t.Fatal(err)
	}
	defer rows.Close()
	var out []string
	for rows.Next() {
		var id string
		if err := rows.Scan(&id); err != nil {
			t.Fatal(err)
		}
		out = append(out, id)
	}
	return out
}

func count(t *testing.T, st *store.Store, q string, args ...any) int {
	t.Helper()
	var n int
	if err := st.DB().QueryRow(q, args...).Scan(&n); err != nil {
		t.Fatal(err)
	}
	return n
}

func withTx(t *testing.T, st *store.Store, fn func(tx *sql.Tx) error) {
	t.Helper()
	if err := st.WithTx(context.Background(), fn); err != nil {
		t.Fatal(err)
	}
}
