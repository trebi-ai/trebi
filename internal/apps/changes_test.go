package apps

import (
	"context"
	"database/sql"
	"errors"
	"path/filepath"
	"testing"

	"github.com/trebi-ai/trebi/internal/apps/records"
)

func TestChangeFeed(t *testing.T) {
	ctx := context.Background()
	s := newAppServices(t, false, Options{})
	pool := records.NewPool()
	t.Cleanup(pool.CloseAll)
	feed := NewChangeFeed(s.apps, pool)

	spec, errs := records.ParseSpec([]byte(`{"car":{"fields":{"name":{"type":"text"}}}}`))
	if len(errs) > 0 {
		t.Fatal(errs)
	}
	a := App{ArtifactID: "a1", Name: "cars", Manifest: Manifest{Records: spec, Data: DataSpec{Database: "app.db"}}}
	path := a.Manifest.recordsPath(a.ArtifactID)

	since := func(after int64) ([]Change, error) { return feed.Since(ctx, a, after, 500) }
	if got, err := since(3); err != nil || len(got) != 0 {
		t.Fatalf("no database: %v %v", got, err)
	}
	plain, err := pool.Open(ctx, path)
	if err != nil {
		t.Fatal(err)
	}
	if got, err := since(3); err != nil || len(got) != 0 {
		t.Fatalf("no feed table: %v %v", got, err)
	}
	pool.Close(path)

	if err := records.Prepare(ctx, path, spec); err != nil {
		t.Fatal(err)
	}
	if plain, err = sql.Open("sqlite", "file:"+filepath.ToSlash(path)); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = plain.Close() })
	exec := func(q string) {
		t.Helper()
		if _, err := plain.ExecContext(ctx, q); err != nil {
			t.Fatal(err)
		}
	}
	exec(`INSERT INTO car (id, revision, created_at, updated_at, name) VALUES ('c1', 1, 't', 't', 'Civic')`)
	exec(`UPDATE car SET name='Fit', revision=2`)
	exec(`DELETE FROM car`)

	got, err := since(0)
	if err != nil || len(got) != 3 {
		t.Fatalf("feed: %v %v", got, err)
	}
	for i, want := range []ChangeAction{ChangeCreated, ChangeChanged, ChangeRemoved} {
		if c := got[i]; c.Action != want || c.Type != "car" || c.RecordID != "c1" || c.Seq != int64(i+1) || c.At.IsZero() {
			t.Fatalf("change %d: %+v", i, c)
		}
	}

	// In order: each prune builds on the one before.
	for _, c := range []struct {
		name         string
		prune        string
		after        int64
		resume, lost int64
	}{
		{name: "data went back", after: 9, resume: 3},
		{name: "pruned start", prune: `DELETE FROM _trebi_changes WHERE seq < 3`, after: 0, resume: 2, lost: 2},
		{name: "pruned all", prune: `DELETE FROM _trebi_changes`, after: 1, resume: 3, lost: 2},
	} {
		t.Run(c.name, func(t *testing.T) {
			if c.prune != "" {
				exec(c.prune)
			}
			var gap *FeedGapError
			if _, err := since(c.after); !errors.Is(err, ErrFeedGap) || !errors.As(err, &gap) || gap.Resume != c.resume || gap.Lost != c.lost {
				t.Fatalf("gap: %v %+v", err, gap)
			}
		})
	}
}
