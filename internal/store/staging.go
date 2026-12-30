package store

import (
	"context"
	"database/sql"
	"database/sql/driver"
	"errors"
	"fmt"
	"net/url"
)

// Staging is the schema name of the database that ReplaceFrom attaches.
const Staging = "staging"

// OpenStaging makes a database at version, for rows of that version. It is a
// file for one restore, so a crash can break it. Error: ErrSchemaTooOld.
func OpenStaging(path string, version int) (*sql.DB, error) {
	if version < baseVersion {
		return nil, fmt.Errorf("%w (version %d)", ErrSchemaTooOld, version)
	}
	file := url.URL{Scheme: "file", Path: path, RawQuery: "_txlock=immediate&_pragma=busy_timeout(30000)&_pragma=journal_mode(MEMORY)&_pragma=synchronous(OFF)&_pragma=foreign_keys(1)"}
	d, err := sql.Open("sqlite", file.String())
	if err != nil {
		return nil, fmt.Errorf("opening %s: %w", path, err)
	}
	d.SetMaxOpenConns(1)
	err = versionTable(d)
	if err == nil {
		err = applyStep(d, baseVersion, baseSchema())
	}
	if err == nil {
		err = upgrade(d, baseVersion, version)
	}
	if err != nil {
		return nil, errors.Join(err, d.Close())
	}
	return d, nil
}

// FinishStaging runs the steps up to the head, so the rows change as the rows
// of an old store do.
func FinishStaging(d *sql.DB) error {
	var current int
	if err := d.QueryRow(`SELECT MAX(version) FROM schema_migrations`).Scan(&current); err != nil {
		return err
	}
	return upgrade(d, current, SchemaVersion)
}

// ReplaceFrom runs fn in one transaction that can read the file staging as the
// schema Staging. Foreign keys are off in it: fn deletes and inserts in any
// order, and a broken key that is new gives a rollback. The commit is on the
// disk when it returns. Lock order: bus lock, then the tx.
func (s *Store) ReplaceFrom(ctx context.Context, staging string, fn func(tx *sql.Tx) error) (err error) {
	conn, err := s.db.Conn(ctx)
	if err != nil {
		return err
	}
	defer giveBack(context.WithoutCancel(ctx), conn)
	// Before the lock, because it reads all tables. Nothing can break a key until then.
	before, err := brokenKeys(ctx, conn)
	if err != nil {
		return err
	}
	for _, q := range []string{`PRAGMA foreign_keys = OFF`, `PRAGMA synchronous = FULL`} {
		if _, err := conn.ExecContext(ctx, q); err != nil {
			return err
		}
	}
	file := url.URL{Scheme: "file", Path: staging, RawQuery: "mode=ro"}
	if _, err := conn.ExecContext(ctx, `ATTACH DATABASE ? AS `+Staging, file.String()); err != nil {
		return fmt.Errorf("attach %s: %w", staging, err)
	}
	if err := s.replaceTx(ctx, conn, before, fn); err != nil {
		return err
	}
	s.NotifyBus()
	return nil
}

func (s *Store) replaceTx(ctx context.Context, conn *sql.Conn, before map[string]int, fn func(tx *sql.Tx) error) error {
	s.LockBus()
	defer s.UnlockBus()
	tx, err := conn.BeginTx(ctx, nil)
	if err != nil {
		return err
	}
	defer func() { _ = tx.Rollback() }()
	if err := fn(tx); err != nil {
		return err
	}
	after, err := brokenKeys(ctx, tx)
	if err != nil {
		return err
	}
	for key, n := range after {
		if n > before[key] {
			return fmt.Errorf("%d rows break the key %s", n-before[key], key)
		}
	}
	return tx.Commit()
}

// WithDurableTx is WithTx with a commit that is on the disk when it returns:
// a loss of power does not take it back.
func (s *Store) WithDurableTx(ctx context.Context, fn func(tx *sql.Tx) error) error {
	conn, err := s.db.Conn(ctx)
	if err != nil {
		return err
	}
	defer giveBack(context.WithoutCancel(ctx), conn)
	if _, err := conn.ExecContext(ctx, `PRAGMA synchronous = FULL`); err != nil {
		return err
	}
	tx, err := conn.BeginTx(ctx, nil)
	if err != nil {
		return err
	}
	defer func() { _ = tx.Rollback() }()
	if err := fn(tx); err != nil {
		return err
	}
	return tx.Commit()
}

// giveBack puts the settings of the pool back on conn. A connection that keeps
// other settings must not go back to the pool.
func giveBack(ctx context.Context, conn *sql.Conn) {
	qs := []string{`PRAGMA synchronous = NORMAL`, `PRAGMA foreign_keys = ON`}
	var attached int
	if err := conn.QueryRowContext(ctx, `SELECT COUNT(*) FROM pragma_database_list WHERE name = ?`, Staging).Scan(&attached); err != nil || attached > 0 {
		qs = append(qs, `DETACH DATABASE `+Staging)
	}
	for _, q := range qs {
		if _, err := conn.ExecContext(ctx, q); err != nil {
			_ = conn.Raw(func(any) error { return driver.ErrBadConn }) // drops the connection
			break
		}
	}
	_ = conn.Close() // the transaction has its own result
}

// brokenKeys counts the rows that break each foreign key of the store.
func brokenKeys(ctx context.Context, q interface {
	QueryContext(ctx context.Context, query string, args ...any) (*sql.Rows, error)
}) (map[string]int, error) {
	rows, err := q.QueryContext(ctx, `SELECT "table", parent, fkid, COUNT(*) FROM pragma_foreign_key_check GROUP BY 1, 2, 3`)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := map[string]int{}
	for rows.Next() {
		var table, parent string
		var id, n int
		if err := rows.Scan(&table, &parent, &id, &n); err != nil {
			return nil, err
		}
		out[fmt.Sprintf("%s → %s (%d)", table, parent, id)] = n
	}
	return out, rows.Err()
}
