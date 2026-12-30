package backup

import (
	"bytes"
	"context"
	"database/sql"
	"encoding/json"
	"fmt"
	"time"

	"github.com/trebi-ai/trebi/internal/backup/format"
	"github.com/trebi-ai/trebi/internal/cloudlink"
	"github.com/trebi-ai/trebi/internal/moves"
	"github.com/trebi-ai/trebi/internal/store"
)

// pieces gives the place of each piece that the next backup does not send. A
// pack with less than half of its bytes in use is dead space: its pieces go
// into a new pack, so the cloud can delete the old one.
func (s *Service) pieces(ctx context.Context) (map[format.PieceID]known, error) {
	out := map[format.PieceID]known{}
	total, live := map[string]int{}, map[string]int{}
	err := s.each(ctx, func(rows *sql.Rows) error {
		var raw []byte
		var k known
		var used bool
		if err := rows.Scan(&raw, &k.pack, &k.len, &used); err != nil {
			return err
		}
		total[k.pack] += k.len
		if used {
			live[k.pack] += k.len
		}
		out[format.PieceID(raw)] = k
		return nil
	}, `SELECT id, pack, len, EXISTS (SELECT 1 FROM backup_piece_uses u WHERE u.id = p.id) FROM backup_pieces p`)
	if err != nil {
		return nil, err
	}
	for id, k := range out {
		if 2*live[k.pack] < total[k.pack] {
			delete(out, id)
		}
	}
	for id, refs := range s.sent {
		for _, r := range refs {
			out[r.ID] = known{pack: id, len: r.Len}
		}
	}
	return out, nil
}

// packs lists the packs of the index and the ones that wait for a commit.
func (s *Service) packs(ctx context.Context) ([]string, error) {
	var out []string
	for id := range s.sent {
		out = append(out, id)
	}
	err := s.each(ctx, func(rows *sql.Rows) error {
		var id string
		err := rows.Scan(&id)
		out = append(out, id)
		return err
	}, `SELECT DISTINCT pack FROM backup_pieces`)
	return out, err
}

// dropPacks takes packs that the cloud does not hold out of the index.
func (s *Service) dropPacks(ctx context.Context, ids []string) error {
	if len(ids) == 0 {
		return nil
	}
	s.log.WarnContext(ctx, "backup.packs_missing", "count", len(ids))
	return s.st.WithTx(ctx, func(tx *sql.Tx) error {
		for _, id := range ids {
			delete(s.sent, id)
			if _, err := tx.Exec(`DELETE FROM backup_pieces WHERE pack = ?`, id); err != nil {
				return err
			}
		}
		return nil
	})
}

// committed records a backup that the cloud has.
func (s *Service) committed(ctx context.Context, n snapshot, b *builder) error {
	sizes := b.sizes(n.set.Kind == moves.KindMachine)
	set := n.set.Set
	err := s.write(ctx, set, func(tx *sql.Tx) error {
		for _, id := range b.packs {
			if err := putPieces(tx, id, s.sent[id]); err != nil {
				return err
			}
		}
		if _, err := tx.Exec(`DELETE FROM backup_piece_uses WHERE set_id = ?`, set); err != nil {
			return err
		}
		if err := putUses(tx, set, b.placed); err != nil {
			return err
		}
		if err := prune(tx); err != nil {
			return err
		}
		if err := putSizes(tx, set, sizes, n.left); err != nil {
			return err
		}
		at := stampOf(n.taken)
		_, err := tx.Exec(`INSERT INTO backup_sets (set_id, kind, last_good_at, last_try_at, last_snapshot, sent_bytes, bytes, updated_at) VALUES (?, ?, ?, ?, ?, ?, ?, ?)
			ON CONFLICT(set_id) DO UPDATE SET last_good_at = excluded.last_good_at, last_try_at = excluded.last_try_at, last_snapshot = excluded.last_snapshot,
				sent_bytes = excluded.sent_bytes, bytes = excluded.bytes, missed = 0, error_code = '', error = '', need_bytes = 0, updated_at = excluded.updated_at`,
			set, n.set.Kind, at, at, n.id, b.newBytes, sizes.stored(), s.stamp())
		return err
	})
	if err != nil {
		return err
	}
	for _, id := range b.packs {
		delete(s.sent, id)
	}
	return nil
}

// failed records a try with no backup. missed counts the days, not the tries.
func (s *Service) failed(ctx context.Context, set Set, f *Fault) error {
	now := s.opts.Now()
	missed := set.Missed
	if set.Error == nil || set.lastTry.In(now.Location()).Format(time.DateOnly) != now.Format(time.DateOnly) {
		missed++
	}
	return s.write(ctx, set.Set, func(tx *sql.Tx) error {
		_, err := tx.Exec(`INSERT INTO backup_sets (set_id, kind, last_try_at, missed, error_code, error, need_bytes, updated_at) VALUES (?, ?, ?, ?, ?, ?, ?, ?)
			ON CONFLICT(set_id) DO UPDATE SET last_try_at = excluded.last_try_at, missed = excluded.missed, error_code = excluded.error_code,
				error = excluded.error, need_bytes = excluded.need_bytes, updated_at = excluded.updated_at`,
			set.Set, set.Kind, stampOf(now), missed, f.Code, f.Message, f.NeedBytes, s.stamp())
		return err
	})
}

// skipped records that the user stopped the backup of these sets, so the
// schedule does not start it again today.
func (s *Service) skipped(ctx context.Context, sets []Set) error {
	return s.write(ctx, "", func(tx *sql.Tx) error {
		for _, set := range sets {
			if _, err := tx.Exec(`INSERT INTO backup_sets (set_id, kind, last_try_at, updated_at) VALUES (?, ?, ?, ?)
				ON CONFLICT(set_id) DO UPDATE SET last_try_at = excluded.last_try_at, updated_at = excluded.updated_at`, set.Set, set.Kind, s.stamp(), s.stamp()); err != nil {
				return err
			}
		}
		return nil
	})
}

// findIndex makes a lost index again from the newest backups of this machine.
func (s *Service) findIndex(ctx context.Context, codec *format.Codec) error {
	var n int
	if err := s.st.DB().QueryRowContext(ctx, `SELECT COUNT(*) FROM backup_pieces`).Scan(&n); err != nil || n > 0 {
		return err
	}
	account, err := s.opts.Cloud.BackupSets(ctx)
	if err != nil {
		return err
	}
	for _, set := range account.Sets {
		if set.Latest.DeviceID != s.opts.Cloud.DeviceID() {
			continue
		}
		err := s.findSet(ctx, codec, set)
		if damaged(err) {
			s.log.WarnContext(ctx, "backup.index", "set", set.Set, "err", err) // the next backup sends all of it
			continue
		}
		if err != nil {
			return err
		}
	}
	return nil
}

// findSet reads the packs of the newest backup of one set into the index.
func (s *Service) findSet(ctx context.Context, codec *format.Codec, set cloudlink.BackupSet) error {
	at := set.Latest.Root
	last, err := s.opts.Cloud.GetPack(ctx, at.Pack)
	if err != nil {
		return err
	}
	id, root, err := openRoot(codec, at, last)
	if err != nil {
		return err
	}
	list := map[format.PieceID][]byte{}
	for _, p := range root.Pieces {
		list[p] = nil
	}
	found := map[string][]format.PieceRef{}
	for _, pack := range append(root.Packs, at.Pack) {
		if pack == "" || found[pack] != nil {
			continue
		}
		data := last // the root does not name its own pack
		if pack != at.Pack {
			if data, err = s.opts.Cloud.GetPack(ctx, pack); err != nil {
				return err
			}
		}
		if found[pack], err = codec.Directory(bytes.NewReader(data), int64(len(data))); err != nil {
			return err
		}
		if err := openInto(list, codec, found[pack], data); err != nil {
			return err
		}
	}
	uses, err := usesOf(root, list)
	if err != nil {
		return err
	}
	uses[id] = placed{}
	return s.st.WithTx(ctx, func(tx *sql.Tx) error {
		for id, refs := range found {
			if err := putPieces(tx, id, refs); err != nil {
				return err
			}
		}
		return putUses(tx, set.Set, uses)
	})
}

// openRoot reads the root piece out of its pack.
func openRoot(codec *format.Codec, at cloudlink.BackupRoot, pack []byte) (id format.PieceID, root format.Root, err error) {
	if at.Off < 0 || at.Len < 0 || at.Off+at.Len > len(pack) {
		return id, root, fmt.Errorf("%w: the root is outside of its pack", format.ErrBadPiece)
	}
	if err := id.UnmarshalText([]byte(at.Piece)); err != nil {
		return id, root, fmt.Errorf("%w: %w", format.ErrBadPiece, err)
	}
	body, err := codec.Open(id, pack[at.Off:at.Off+at.Len])
	if err != nil {
		return id, root, err
	}
	if err := json.Unmarshal(body, &root); err != nil {
		return id, root, fmt.Errorf("%w: %w", format.ErrBadPiece, err)
	}
	return id, root, nil
}

// openInto opens the pieces of a pack that list names.
func openInto(list map[format.PieceID][]byte, codec *format.Codec, refs []format.PieceRef, pack []byte) error {
	for _, ref := range refs {
		if _, ok := list[ref.ID]; !ok {
			continue
		}
		plain, err := codec.Open(ref.ID, pack[ref.Off:ref.Off+ref.Len])
		if err != nil {
			return err
		}
		list[ref.ID] = plain
	}
	return nil
}

// usesOf gives the pieces that a backup names. list has the pieces of its piece list.
func usesOf(root format.Root, list map[format.PieceID][]byte) (map[format.PieceID]placed, error) {
	uses := map[format.PieceID]placed{}
	for _, p := range root.Files {
		uses[p] = placed{}
	}
	var records []byte
	for _, p := range root.Pieces {
		if list[p] == nil {
			return nil, fmt.Errorf("%w: no pack has the piece list", format.ErrBadPiece)
		}
		uses[p] = placed{}
		records = append(records, list[p]...)
	}
	for ; len(records) > 0; records = records[format.PieceRecordSize:] {
		p, _, _, err := format.ParsePieceRecord(records[:min(len(records), format.PieceRecordSize)])
		if err != nil {
			return nil, err
		}
		uses[p] = placed{}
	}
	return uses, nil
}

func putPieces(tx *sql.Tx, pack string, refs []format.PieceRef) error {
	for _, r := range refs {
		if _, err := tx.Exec(`INSERT INTO backup_pieces (id, pack, len) VALUES (?, ?, ?)
			ON CONFLICT(id) DO UPDATE SET pack = excluded.pack, len = excluded.len`, r.ID[:], pack, r.Len); err != nil {
			return err
		}
	}
	return nil
}

func putUses(tx *sql.Tx, set string, ids map[format.PieceID]placed) error {
	for id := range ids {
		if _, err := tx.Exec(`INSERT INTO backup_piece_uses (set_id, id) VALUES (?, ?)`, set, id[:]); err != nil {
			return err
		}
	}
	return nil
}

// prune deletes the pieces of the packs that no newest backup uses: the
// cloud deletes such a pack at some time.
func prune(tx *sql.Tx) error {
	_, err := tx.Exec(`DELETE FROM backup_pieces WHERE pack NOT IN (
		SELECT p.pack FROM backup_pieces p JOIN backup_piece_uses u ON u.id = p.id)`)
	return err
}

// putSizes replaces the sizes of a set. A folder that the user leaves out
// keeps the size of the last backup that had it.
func putSizes(tx *sql.Tx, set string, sizes setSizes, left []string) error {
	rows, err := tx.Query(`SELECT path FROM backup_sizes WHERE set_id = ?`, set)
	if err != nil {
		return err
	}
	old, err := texts(rows)
	if err != nil {
		return err
	}
	for _, p := range old {
		if isLeftOut(p, left) {
			continue
		}
		if _, err := tx.Exec(`DELETE FROM backup_sizes WHERE set_id = ? AND path = ?`, set, p); err != nil {
			return err
		}
	}
	for p, z := range sizes {
		if _, err := tx.Exec(`INSERT INTO backup_sizes (set_id, path, bytes, disk_bytes, files) VALUES (?, ?, ?, ?, ?)
			ON CONFLICT(set_id, path) DO UPDATE SET bytes = excluded.bytes, disk_bytes = excluded.disk_bytes, files = excluded.files`, set, p, z.bytes, z.disk, z.files); err != nil {
			return err
		}
	}
	return nil
}

// forget removes what this machine knows of the backups of a set, or of all
// sets when set is empty. The choices of the user stay.
func forget(tx *sql.Tx, set string) error {
	for _, q := range []string{
		`DELETE FROM backup_piece_uses WHERE ? = '' OR set_id = ?`,
		`DELETE FROM backup_sizes WHERE ? = '' OR set_id = ?`,
		`UPDATE backup_sets SET last_good_at = '', last_try_at = '', last_snapshot = '', sent_bytes = 0, bytes = 0, missed = 0,
			error_code = '', error = '', need_bytes = 0 WHERE ? = '' OR set_id = ?`,
	} {
		if _, err := tx.Exec(q, set, set); err != nil {
			return err
		}
	}
	return prune(tx)
}

// setRows reads the stored state of the sets by id.
func (s *Service) setRows(ctx context.Context) (map[string]Set, error) {
	out := map[string]Set{}
	err := s.each(ctx, func(rows *sql.Rows) error {
		var r Set
		var f Fault
		var good, try string
		if err := rows.Scan(&r.Set, &r.On, &good, &try, &r.Bytes, &r.Missed, &f.Code, &f.Message, &f.NeedBytes); err != nil {
			return err
		}
		if good != "" {
			at := store.ParseTS(good)
			r.LastAt = &at
		}
		if try != "" {
			r.lastTry = store.ParseTS(try)
		}
		if f.Code != "" {
			r.Error = &f
		}
		out[r.Set] = r
		return nil
	}, `SELECT set_id, on_, last_good_at, last_try_at, bytes, missed, error_code, error, need_bytes FROM backup_sets`)
	return out, err
}

// counts gives the number of the agents and of the jobs by workspace.
func (s *Service) counts(ctx context.Context) (agents, jobs map[string]int, err error) {
	agents, jobs = map[string]int{}, map[string]int{}
	err = s.each(ctx, func(rows *sql.Rows) error {
		var ws, kind string
		var n int
		if err := rows.Scan(&ws, &kind, &n); err != nil {
			return err
		}
		if kind == "agent" {
			agents[ws] = n
		} else {
			jobs[ws] = n
		}
		return nil
	}, `SELECT workspace_id, kind, COUNT(*) FROM job_index WHERE kind IN ('agent', 'job') AND retired_at IS NULL AND archived_at IS NULL GROUP BY workspace_id, kind`)
	return agents, jobs, err
}

// sizes reads the sizes of the last backups by set.
func (s *Service) sizes(ctx context.Context) (map[string]setSizes, error) {
	out := map[string]setSizes{}
	err := s.each(ctx, func(rows *sql.Rows) error {
		var set, p string
		var z size
		if err := rows.Scan(&set, &p, &z.bytes, &z.disk, &z.files); err != nil {
			return err
		}
		if out[set] == nil {
			out[set] = setSizes{}
		}
		out[set][p] = z
		return nil
	}, `SELECT set_id, path, bytes, disk_bytes, files FROM backup_sizes`)
	return out, err
}

func (s *Service) leftOut(ctx context.Context, wsID string) ([]string, error) {
	rows, err := s.st.DB().QueryContext(ctx, `SELECT path FROM backup_left_out WHERE workspace_id = ? ORDER BY path`, wsID)
	if err != nil {
		return nil, err
	}
	return texts(rows)
}

func (s *Service) each(ctx context.Context, row func(*sql.Rows) error, query string, args ...any) error {
	rows, err := s.st.DB().QueryContext(ctx, query, args...)
	if err != nil {
		return err
	}
	defer func() { _ = rows.Close() }()
	for rows.Next() {
		if err := row(rows); err != nil {
			return err
		}
	}
	return rows.Err()
}

// texts reads and closes rows of one text column. The result is never nil.
func texts(rows *sql.Rows) ([]string, error) {
	defer func() { _ = rows.Close() }()
	out := []string{}
	for rows.Next() {
		var v string
		if err := rows.Scan(&v); err != nil {
			return nil, err
		}
		out = append(out, v)
	}
	return out, rows.Err()
}
