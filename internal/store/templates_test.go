package store

import (
	"context"
	"database/sql"
	"errors"
	"path/filepath"
	"testing"
)

func TestMigration101(t *testing.T) {
	t.Parallel()
	s := openTemplates(t)
	for table, cols := range map[string][]string{
		"job_index": {"template_id", "template_ref", "template_rev", "unlinked_ref", "harness_source"},
		"runs":      {"template_id", "template_ref", "template_title", "template_revision"},
	} {
		for _, c := range cols {
			var n int
			if err := s.DB().QueryRow(`SELECT count(*) FROM pragma_table_info(?) WHERE name = ?`, table, c).Scan(&n); err != nil || n != 1 {
				t.Errorf("%s.%s: count %d, err %v", table, c, n, err)
			}
		}
	}
	insert := `INSERT INTO templates (id, name, source, workspace_id, path, hash, revision, snapshot_json, updated_at) VALUES (?, 'n', 'workspace', 'w', '', 'h', 1, '{}', 't')`
	if _, err := s.DB().Exec(insert, "tpl_0000000001"); err != nil {
		t.Fatal(err)
	}
	if _, err := s.DB().Exec(insert, "tpl_0000000002"); err == nil {
		t.Fatal("a second template with the same source, workspace and name must fail")
	}
}

func TestTemplateSyncBumpsRevisionOnce(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	s := openTemplates(t)
	row := TemplateRow{ID: "tpl_00000000aa", Name: "n", Source: "global", Hash: "h1", Path: "/p", Snapshot: []byte(`{"a":1}`)}
	events := 0
	ev := func(*sql.Tx, bool, int) error { events++; return nil }

	rev, changed, err := s.SyncTemplate(ctx, row, ev)
	if err != nil || rev != 1 || !changed || events != 1 {
		t.Fatalf("first sync: rev %d changed %v events %d err %v", rev, changed, events, err)
	}
	rev, changed, err = s.SyncTemplate(ctx, row, ev)
	if err != nil || rev != 1 || changed || events != 1 {
		t.Fatalf("same hash: rev %d changed %v events %d err %v", rev, changed, events, err)
	}
	row.Hash, row.Snapshot = "h2", []byte(`{"a":2}`)
	rev, changed, err = s.SyncTemplate(ctx, row, func(_ *sql.Tx, created bool, rev int) error {
		events++
		if created || rev != 2 {
			t.Errorf("event: created %v rev %d", created, rev)
		}
		return nil
	})
	if err != nil || rev != 2 || !changed || events != 2 {
		t.Fatalf("new hash: rev %d changed %v events %d err %v", rev, changed, events, err)
	}
	got, err := s.TemplateByID(ctx, row.ID)
	if err != nil || got.Revision != 2 || got.Hash != "h2" || string(got.Snapshot) != `{"a":2}` {
		t.Fatalf("row %+v err %v", got, err)
	}

	row.Path = "/moved"
	if rev, changed, err = s.SyncTemplate(ctx, row, ev); err != nil || rev != 2 || changed || events != 2 {
		t.Fatalf("path only: rev %d changed %v events %d err %v", rev, changed, events, err)
	}
	if got, _ = s.TemplateByKey(ctx, "global", "", "n"); got == nil || got.Path != "/moved" {
		t.Fatalf("path not kept: %+v", got)
	}

	if err := s.DeleteTemplateRow(ctx, row.ID, nil); err != nil {
		t.Fatal(err)
	}
	if _, err := s.TemplateByID(ctx, row.ID); !errors.Is(err, sql.ErrNoRows) {
		t.Fatalf("after delete: %v", err)
	}
	if err := s.DeleteTemplateRow(ctx, row.ID, nil); !errors.Is(err, sql.ErrNoRows) {
		t.Fatalf("second delete: %v", err)
	}
}

func TestTemplateOffers(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	s := openTemplates(t)
	if ok, err := s.TemplateOffered(ctx, "agt_1", "tpl_1", "ci"); err != nil || ok {
		t.Fatalf("before: %v %v", ok, err)
	}
	if err := s.MarkTemplateOffered(ctx, "agt_1", "tpl_1", []string{"ci", "digest"}); err != nil {
		t.Fatal(err)
	}
	if err := s.MarkTemplateOffered(ctx, "agt_1", "tpl_1", []string{"ci"}); err != nil {
		t.Fatalf("a repeat must pass: %v", err)
	}
	for job, want := range map[string]bool{"ci": true, "digest": true, "other": false} {
		if ok, err := s.TemplateOffered(ctx, "agt_1", "tpl_1", job); err != nil || ok != want {
			t.Errorf("%s: %v %v", job, ok, err)
		}
	}
	if ok, _ := s.TemplateOffered(ctx, "agt_2", "tpl_1", "ci"); ok {
		t.Error("another agent must have no offer")
	}
}

func openTemplates(t *testing.T) *Store {
	t.Helper()
	s, err := OpenPath(filepath.Join(t.TempDir(), "trebi.db"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { s.Close() })
	return s
}
