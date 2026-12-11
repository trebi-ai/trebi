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

func TestNoteValidates(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	st, j := open(t)
	long := make([]rune, 2001)
	for i := range long {
		long[i] = 'a'
	}
	for name, in := range map[string]journal.NoteInput{
		"message kind": {OwnerID: "jb_a", Kind: journal.KindMessage, Text: "x"},
		"unknown kind": {OwnerID: "jb_a", Kind: "nope", Text: "x"},
		"empty text":   {OwnerID: "jb_a", Kind: journal.KindNote, Text: "  "},
		"long text":    {OwnerID: "jb_a", Kind: journal.KindNote, Text: string(long)},
		"long ref":     {OwnerID: "jb_a", Kind: journal.KindNote, Text: "x", Ref: string(long[:201])},
	} {
		if _, err := j.Note(ctx, in); !errors.Is(err, journal.ErrInvalid) {
			t.Errorf("%s: %v", name, err)
		}
	}
	e, err := j.Note(ctx, journal.NoteInput{OwnerID: "jb_a", Kind: journal.KindBooked, Text: " Train booked for Dec 29 ", Ref: "trip"})
	if err != nil {
		t.Fatal(err)
	}
	if e.Text != "Train booked for Dec 29" || e.FamilyID != "agt_ellis" || e.WorkspaceID != "ws_1" || e.Kind != journal.KindBooked || e.Ref != "trip" {
		t.Fatalf("entry: %+v", e)
	}
	if n := count(t, st, `SELECT COUNT(*) FROM event_log WHERE topic = 'note.created' AND entity = 'note' AND entity_id = ?`, e.ID); n != 1 {
		t.Fatalf("note.created rows: %d", n)
	}
	if got := matches(t, st, "train"); !slices.Equal(got, []string{e.ID}) {
		t.Fatalf("match: %v", got)
	}
}

func TestListAndRecentScope(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	st, j := open(t)
	aud := audience.New(st, nil, nil)
	larcoPlace := audience.Place{Instance: "con_wa", Room: "larco@g.us"}
	emmaPlace := audience.Place{Instance: "con_wa", Room: "222@s.whatsapp.net"}
	larco, err := aud.Stamp(ctx, larcoPlace, []audience.Member{"con_wa:111", "con_wa:222"})
	if err != nil {
		t.Fatal(err)
	}
	emma, err := aud.Stamp(ctx, emmaPlace, []audience.Member{"con_wa:222"})
	if err != nil {
		t.Fatal(err)
	}
	viewer, err := aud.Get(ctx, "ws_1", larco)
	if err != nil {
		t.Fatal(err)
	}
	vis, err := aud.Visible(ctx, "ws_1", viewer)
	if err != nil {
		t.Fatal(err)
	}
	note := func(in journal.NoteInput) string {
		in.Kind = journal.KindNote
		e, err := j.Note(ctx, in)
		if err != nil {
			t.Fatal(err)
		}
		return e.ID
	}
	emmaNote := note(journal.NoteInput{OwnerID: "agt_ellis", AudienceID: emma, Place: emmaPlace, ConversationID: "c_emma", Text: "Emma direct"})
	larcoNote := note(journal.NoteInput{OwnerID: "jb_a", AudienceID: larco, Place: larcoPlace, ConversationID: "c_larco", Text: "Larco"})
	jobLegacy := note(journal.NoteInput{OwnerID: "jb_a", AudienceID: audience.Legacy, Text: "legacy of a"})
	agentLegacy := note(journal.NoteInput{OwnerID: "agt_ellis", AudienceID: audience.Legacy, Text: "legacy of agent"})
	record := note(journal.NoteInput{OwnerID: "jb_b", Text: "household"})
	solo := note(journal.NoteInput{OwnerID: "jb_solo", Text: "solo"})

	family := []string{"agt_ellis", "jb_a", "jb_b"}
	jobScope := journal.ReadScope{Family: family, Visible: &vis, SelfOwner: "jb_a"}
	agentScope := journal.ReadScope{Family: family, Visible: &vis}
	ids := func(f journal.ListFilter) []string {
		t.Helper()
		out, _, err := j.List(ctx, f)
		if err != nil {
			t.Fatal(err)
		}
		var got []string
		for _, e := range out {
			got = append(got, e.ID)
		}
		return got
	}
	for name, c := range map[string]struct {
		f    journal.ListFilter
		want []string
	}{
		"job":          {journal.ListFilter{Scope: jobScope}, []string{record, jobLegacy, larcoNote}},
		"agent":        {journal.ListFilter{Scope: agentScope}, []string{record, larcoNote}},
		"person":       {journal.ListFilter{}, []string{solo, record, agentLegacy, jobLegacy, larcoNote, emmaNote}},
		"owner":        {journal.ListFilter{WorkspaceID: "ws_1", Owner: "ellis/a"}, []string{jobLegacy, larcoNote}},
		"conversation": {journal.ListFilter{ConversationID: "c_larco"}, []string{larcoNote}},
		"room":         {journal.ListFilter{Room: "con_wa/larco@g.us"}, []string{larcoNote}},
		"room id":      {journal.ListFilter{Room: "222@s.whatsapp.net"}, []string{emmaNote}},
	} {
		if got := ids(c.f); !slices.Equal(got, c.want) {
			t.Errorf("%s: %v, want %v", name, got, c.want)
		}
	}
	if _, _, err := j.List(ctx, journal.ListFilter{WorkspaceID: "ws_1", Owner: "nope"}); !errors.Is(err, journal.ErrNotFound) {
		t.Fatalf("unknown owner: %v", err)
	}
	page, next, err := j.List(ctx, journal.ListFilter{Limit: 4})
	if err != nil || len(page) != 4 || next != jobLegacy {
		t.Fatalf("page 1: %d %q %v", len(page), next, err)
	}
	if got := ids(journal.ListFilter{Limit: 4, Cursor: next}); !slices.Equal(got, []string{larcoNote, emmaNote}) {
		t.Fatalf("page 2: %v", got)
	}
	if _, _, err := j.List(ctx, journal.ListFilter{Cursor: "jr_nope"}); !errors.Is(err, journal.ErrInvalid) {
		t.Fatalf("bad cursor: %v", err)
	}
	recent, err := j.Recent(ctx, "jb_a", jobScope, 10)
	if err != nil || len(recent) != 2 || recent[0].ID != jobLegacy || recent[1].ID != larcoNote {
		t.Fatalf("recent: %+v %v", recent, err)
	}
	if recent, _ := j.Recent(ctx, "jb_a", jobScope, 1); len(recent) != 1 {
		t.Fatalf("recent 1: %d", len(recent))
	}

	// A run deletes only a note that it reads.
	if err := j.DeleteNote(ctx, "ws_1", emmaNote, jobScope); !errors.Is(err, journal.ErrNotFound) {
		t.Fatalf("delete hidden: %v", err)
	}
	msg, err := j.Append(ctx, journal.Entry{OwnerID: "jb_a", Kind: journal.KindMessage, Dir: journal.DirIn, Text: "hi"})
	if err != nil {
		t.Fatal(err)
	}
	if err := j.DeleteNote(ctx, "", msg, journal.ReadScope{}); !errors.Is(err, journal.ErrNotFound) {
		t.Fatalf("delete message: %v", err)
	}
	if err := j.DeleteNote(ctx, "ws_1", larcoNote, jobScope); err != nil {
		t.Fatal(err)
	}
	if n := count(t, st, `SELECT COUNT(*) FROM event_log WHERE topic = 'note.deleted' AND entity_id = ?`, larcoNote); n != 1 {
		t.Fatalf("note.deleted rows: %d", n)
	}
	if got := matches(t, st, "larco"); len(got) != 0 {
		t.Fatalf("deleted note stays indexed: %v", got)
	}
}

func TestListByConversation(t *testing.T) {
	t.Parallel()
	_, j := open(t)
	ids := appendAll(t, j,
		journal.Entry{OwnerID: "jb_a", Kind: journal.KindMessage, ConversationID: "c1", Text: "first"},
		journal.Entry{OwnerID: "jb_a", Kind: journal.KindMessage, ConversationID: "c2", Text: "other"},
		journal.Entry{OwnerID: "jb_a", Kind: journal.KindMessage, ConversationID: "c1", Text: "second"},
	)
	got, _, err := j.List(context.Background(), journal.ListFilter{ConversationID: "c1"})
	if err != nil {
		t.Fatal(err)
	}
	if len(got) != 2 || got[0].ID != ids[2] || got[1].ID != ids[0] {
		t.Fatalf("rows %+v", got)
	}
}

func TestHasNoteSince(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	_, j := open(t)
	at := time.Date(2026, 12, 8, 22, 0, 0, 0, time.UTC)
	if _, err := j.Note(ctx, journal.NoteInput{OwnerID: "jb_a", RunID: "run_1", Kind: journal.KindDone, Text: "done", At: at}); err != nil {
		t.Fatal(err)
	}
	for _, c := range []struct {
		run   string
		since time.Time
		want  bool
	}{
		{"run_1", at, true},
		{"run_1", at.Add(-time.Hour), true},
		{"run_1", at.Add(time.Minute), false},
		{"run_2", at.Add(-time.Hour), false},
	} {
		if got, err := j.HasNote(ctx, c.run, c.since); err != nil || got != c.want {
			t.Errorf("%s since %s: %v (err %v), want %v", c.run, c.since, got, err, c.want)
		}
	}
}

func TestRunActed(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	_, j := open(t)
	add := func(e journal.Entry) {
		t.Helper()
		e.OwnerID = "jb_a"
		if e.Text == "" {
			e.Text = "x"
		}
		if _, err := j.Append(ctx, e); err != nil {
			t.Fatal(err)
		}
	}
	add(journal.Entry{RunID: "run_1", Kind: journal.KindRun})
	add(journal.Entry{RunID: "run_1", Kind: journal.KindDone})
	add(journal.Entry{RunID: "run_1", Kind: journal.KindMessage, Dir: journal.DirIn})
	add(journal.Entry{RunID: "run_x", Kind: journal.KindMessage, Dir: journal.DirOut})
	add(journal.Entry{RunID: "run_out", Kind: journal.KindMessage, Dir: journal.DirOut})
	add(journal.Entry{RunID: "run_state", Kind: journal.KindState})
	add(journal.Entry{RunID: "run_art", Kind: journal.KindArtifact})
	for run, want := range map[string]bool{"run_1": false, "run_out": true, "run_state": true, "run_art": true, "run_none": false} {
		if got, err := j.RunActed(ctx, run); err != nil || got != want {
			t.Errorf("%s: %v (err %v), want %v", run, got, err, want)
		}
	}
}

func TestImportLegacyIdempotent(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	st, j := open(t)
	entries := []journal.LegacyEntry{
		{ID: "aaaa0001", At: "2026-09-13 08:00", Text: "topic B crossed 0.8"},
		{ID: "aaaa0002", At: "2026-09-14", Text: "Next: check topic A\nTwo topics."},
		{ID: "aaaa0003", At: "2026-09-15", Text: " "},
	}
	n, err := j.ImportLegacy(ctx, "jb_a", "ws_1", audience.Legacy, entries)
	if err != nil || n != 2 {
		t.Fatalf("first import: %d %v", n, err)
	}
	if n, err := j.ImportLegacy(ctx, "jb_a", "ws_1", audience.Legacy, entries); err != nil || n != 0 {
		t.Fatalf("second import: %d %v", n, err)
	}
	var at, aud, family string
	if err := st.DB().QueryRow(`SELECT at, audience_id, family_id FROM journal WHERE ref = 'legacy:aaaa0001' AND kind = 'note'`).Scan(&at, &aud, &family); err != nil {
		t.Fatal(err)
	}
	if at != "2026-09-13T08:00:00.000000000Z" || aud != audience.Legacy || family != "agt_ellis" {
		t.Fatalf("row: %s %s %s", at, aud, family)
	}
}

func open(t testing.TB) (*store.Store, *journal.Service) {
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
