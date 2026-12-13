package store

import (
	"context"
	"database/sql"
	"errors"
	"time"
)

// TemplateRow is one row of the templates table: the last good read of a
// template folder. Snapshot holds the template as JSON.
type TemplateRow struct {
	ID          string
	Name        string
	Source      string
	WorkspaceID string
	Path        string
	Hash        string
	Revision    int
	Snapshot    []byte
	UpdatedAt   string
}

const templateCols = `id, name, source, workspace_id, path, hash, revision, snapshot_json, updated_at`

func scanTemplate(row interface{ Scan(...any) error }) (*TemplateRow, error) {
	var r TemplateRow
	var snap string
	if err := row.Scan(&r.ID, &r.Name, &r.Source, &r.WorkspaceID, &r.Path, &r.Hash, &r.Revision, &snap, &r.UpdatedAt); err != nil {
		return nil, err
	}
	r.Snapshot = []byte(snap)
	return &r, nil
}

// TemplateByID returns one template row. A missing row is sql.ErrNoRows.
func (s *Store) TemplateByID(ctx context.Context, id string) (*TemplateRow, error) {
	return scanTemplate(s.db.QueryRowContext(ctx, `SELECT `+templateCols+` FROM templates WHERE id = ?`, id))
}

// TemplateByKey returns the row of a source, workspace and name. A missing
// row is sql.ErrNoRows.
func (s *Store) TemplateByKey(ctx context.Context, source, workspaceID, name string) (*TemplateRow, error) {
	return scanTemplate(s.db.QueryRowContext(ctx, `SELECT `+templateCols+` FROM templates WHERE source = ? AND workspace_id = ? AND name = ?`,
		source, workspaceID, name))
}

// TemplateRows lists every template row.
func (s *Store) TemplateRows(ctx context.Context) ([]*TemplateRow, error) {
	rows, err := s.db.QueryContext(ctx, `SELECT `+templateCols+` FROM templates ORDER BY source, workspace_id, name`)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []*TemplateRow
	for rows.Next() {
		r, err := scanTemplate(rows)
		if err != nil {
			return nil, err
		}
		out = append(out, r)
	}
	return out, rows.Err()
}

// SyncTemplate stores the read of a template folder. A new id gets revision
// 1. A known id with another hash gets revision+1 and a new snapshot. The
// same hash writes nothing, except that a changed path is kept. In one
// transaction, event runs for each revision step, so the bus row and the
// entity agree. created is true for revision 1. event can be nil.
func (s *Store) SyncTemplate(ctx context.Context, row TemplateRow, event func(tx *sql.Tx, created bool, rev int) error) (rev int, changed bool, err error) {
	err = s.WithBusTx(ctx, func(tx *sql.Tx) error {
		var created bool
		if rev, changed, created, err = syncTemplateTx(ctx, tx, row); err != nil || !changed || event == nil {
			return err
		}
		return event(tx, created, rev)
	})
	return rev, changed, err
}

// syncTemplateTx is the write of SyncTemplate.
func syncTemplateTx(ctx context.Context, tx *sql.Tx, row TemplateRow) (rev int, changed, created bool, err error) {
	cur, err := scanTemplate(tx.QueryRowContext(ctx, `SELECT `+templateCols+` FROM templates WHERE id = ?`, row.ID))
	now := time.Now().UTC().Format(time.RFC3339Nano)
	switch {
	case errors.Is(err, sql.ErrNoRows):
		_, err = tx.ExecContext(ctx, `INSERT INTO templates (`+templateCols+`) VALUES (?, ?, ?, ?, ?, ?, 1, ?, ?)`,
			row.ID, row.Name, row.Source, row.WorkspaceID, row.Path, row.Hash, string(row.Snapshot), now)
		return 1, err == nil, true, err
	case err != nil:
		return 0, false, false, err
	case cur.Hash == row.Hash:
		if cur.Path != row.Path || cur.Name != row.Name {
			_, err = tx.ExecContext(ctx, `UPDATE templates SET path = ?, name = ? WHERE id = ?`, row.Path, row.Name, row.ID)
		}
		return cur.Revision, false, false, err
	}
	res, err := tx.ExecContext(ctx, `UPDATE templates SET name = ?, source = ?, workspace_id = ?, path = ?, hash = ?,
		revision = revision + 1, snapshot_json = ?, updated_at = ? WHERE id = ? AND hash != ?`,
		row.Name, row.Source, row.WorkspaceID, row.Path, row.Hash, string(row.Snapshot), now, row.ID, row.Hash)
	if err != nil {
		return 0, false, false, err
	}
	if n, _ := res.RowsAffected(); n == 0 {
		return cur.Revision, false, false, nil
	}
	err = tx.QueryRowContext(ctx, `SELECT revision FROM templates WHERE id = ?`, row.ID).Scan(&rev)
	return rev, err == nil, false, err
}

// DeleteTemplateRow removes one template row and runs event in the same
// transaction. A missing row is sql.ErrNoRows.
func (s *Store) DeleteTemplateRow(ctx context.Context, id string, event func(tx *sql.Tx) error) error {
	return s.WithBusTx(ctx, func(tx *sql.Tx) error {
		res, err := tx.ExecContext(ctx, `DELETE FROM templates WHERE id = ?`, id)
		if err != nil {
			return err
		}
		if n, _ := res.RowsAffected(); n == 0 {
			return sql.ErrNoRows
		}
		if _, err := tx.ExecContext(ctx, `DELETE FROM template_offers WHERE template_id = ?`, id); err != nil {
			return err
		}
		if event == nil {
			return nil
		}
		return event(tx)
	})
}

// TemplateOffered reports whether Trebi offered a template job to an agent.
func (s *Store) TemplateOffered(ctx context.Context, agentID, templateID, job string) (bool, error) {
	var n int
	err := s.db.QueryRowContext(ctx, `SELECT count(*) FROM template_offers WHERE agent_id = ? AND template_id = ? AND job = ?`,
		agentID, templateID, job).Scan(&n)
	return n > 0, err
}

// MarkTemplateOffered records that Trebi offered template jobs to an agent.
// A job that is marked already keeps its first time.
func (s *Store) MarkTemplateOffered(ctx context.Context, agentID, templateID string, jobs []string) error {
	now := time.Now().UTC().Format(time.RFC3339)
	return s.WithTx(ctx, func(tx *sql.Tx) error {
		for _, j := range jobs {
			if _, err := tx.ExecContext(ctx, `INSERT OR IGNORE INTO template_offers (agent_id, template_id, job, offered_at) VALUES (?, ?, ?, ?)`,
				agentID, templateID, j, now); err != nil {
				return err
			}
		}
		return nil
	})
}
