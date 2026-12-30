package backup

import (
	"bytes"
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"slices"

	"github.com/oklog/ulid/v2"

	"github.com/trebi-ai/trebi/internal/backup/format"
	"github.com/trebi-ai/trebi/internal/cloudlink"
	"github.com/trebi-ai/trebi/internal/home"
)

// saved is one backup that Trebi reads: from the cloud or from a file.
type saved struct {
	id     string // the id of the backup, or of its root piece for a file
	root   format.Root
	rootID format.PieceID
	pieces []piece             // of the stream, in order
	files  []format.FileRecord // the entries of the stream, in order
	src    source
}

// piece is one piece of a stream. pack is empty in a file.
type piece struct {
	id   format.PieceID
	raw  int
	pack string
}

// source opens the pieces of one backup.
type source interface {
	// list opens the pieces of a list of the backup, in order.
	list(ctx context.Context, ids []format.PieceID) ([]byte, error)
	open(ctx context.Context, p piece) ([]byte, error)
	// expect tells which pieces open from now on: each other one can go.
	expect(list []piece)
	close() error
}

// cut is a range of the bytes of a stream.
type cut struct{ off, end int64 }

// readSaved reads the lists of a backup. An error closes src.
func readSaved(ctx context.Context, src source, id string, rootID format.PieceID, root format.Root) (b *saved, err error) {
	defer func() {
		if err != nil {
			err = errors.Join(err, src.close())
		}
	}()
	b = &saved{id: id, root: root, rootID: rootID, src: src}
	records, err := src.list(ctx, root.Pieces)
	if err != nil {
		return nil, err
	}
	var total int64
	for ; len(records) > 0; records = records[format.PieceRecordSize:] {
		p, raw, no, err := format.ParsePieceRecord(records[:min(len(records), format.PieceRecordSize)])
		if err != nil {
			return nil, err
		}
		if no >= len(root.Packs) {
			return nil, fmt.Errorf("%w: a record names no pack", format.ErrBadPiece)
		}
		b.pieces = append(b.pieces, piece{p, raw, root.Packs[no]})
		total += int64(raw)
	}
	lines, err := src.list(ctx, root.Files)
	if err != nil {
		return nil, err
	}
	for dec := json.NewDecoder(bytes.NewReader(lines)); ; {
		var f format.FileRecord
		if err := dec.Decode(&f); errors.Is(err, io.EOF) {
			break
		} else if err != nil {
			return nil, fmt.Errorf("%w: the file list: %v", format.ErrBadPiece, err)
		}
		b.files = append(b.files, f)
		total -= f.Stream
	}
	if total < 0 || len(b.files) == 0 {
		return nil, fmt.Errorf("%w: the file list does not fit the stream", format.ErrBadPiece)
	}
	return b, nil
}

// cuts gives the place in the stream of each entry that take accepts.
func (b *saved) cuts(take func(name string) bool) []cut {
	var out []cut
	var off int64
	for _, f := range b.files {
		end := off + f.Stream
		if take(f.Name) {
			if n := len(out); n > 0 && out[n-1].end == off {
				out[n-1].end = end
			} else {
				out = append(out, cut{off, end})
			}
		}
		off = end
	}
	return out
}

// whole is the cut of the full stream.
func (b *saved) whole() []cut { return []cut{{0, b.root.StreamBytes}} }

// used gives the pieces of the cuts, and the place of the first byte of each.
func (b *saved) used(cuts []cut) (list []piece, at []int64) {
	var off int64
	for _, p := range b.pieces {
		end := off + int64(p.raw)
		if slices.ContainsFunc(cuts, func(c cut) bool { return c.off < end && off < c.end }) {
			list, at = append(list, p), append(at, off)
		}
		off = end
	}
	return list, at
}

// copy writes the bytes of the cuts to w. Each piece is checked before its
// bytes go out. read gets the size of each part.
func (b *saved) copy(ctx context.Context, w io.Writer, cuts []cut, read func(n int)) error {
	list, at := b.used(cuts)
	var need, wrote int64
	for _, c := range cuts {
		need += c.end - c.off
	}
	for i, p := range list {
		if err := ctx.Err(); err != nil {
			return err
		}
		plain, err := b.src.open(ctx, p)
		if err != nil {
			return err
		}
		if len(plain) != p.raw {
			return fmt.Errorf("%w: it has %d bytes, not %d", format.ErrBadPiece, len(plain), p.raw)
		}
		for _, c := range cuts {
			from, to := max(c.off-at[i], 0), min(c.end-at[i], int64(p.raw))
			if from >= to {
				continue
			}
			if _, err := w.Write(plain[from:to]); err != nil {
				return err
			}
			wrote += to - from
			read(int(to - from))
		}
	}
	if wrote != need {
		return fmt.Errorf("%w: the stream has no end", format.ErrBadPiece)
	}
	return nil
}

// peak is the most packs that are on the disk at one time during a copy.
func (b *saved) peak(cuts []cut) int {
	list, _ := b.used(cuts)
	last := map[string]int{}
	for i, p := range list {
		last[p.pack] = i
	}
	seen := map[string]bool{}
	open, most := 0, 0
	for i, p := range list {
		if !seen[p.pack] {
			seen[p.pack] = true
			open++
		}
		most = max(most, open)
		if last[p.pack] == i {
			open--
		}
	}
	return most
}

// fileSource reads a .trebi-backup file.
type fileSource struct {
	*format.FileReader
	f *os.File
}

func openFile(ctx context.Context, path string, key format.Key) (*saved, error) {
	if !filepath.IsAbs(path) {
		return nil, fmt.Errorf("%w: give the full path of the file", ErrInvalid)
	}
	f, err := os.Open(path)
	if err != nil {
		return nil, fmt.Errorf("%w: %w", ErrInvalid, err)
	}
	src := fileSource{f: f}
	fail := func(err error) (*saved, error) { return nil, errors.Join(err, f.Close()) }
	info, err := f.Stat()
	if err != nil {
		return fail(err)
	}
	if src.FileReader, err = format.OpenFile(f, info.Size(), key); err != nil {
		return fail(err)
	}
	body, err := src.Piece(src.Root())
	if err != nil {
		return fail(err)
	}
	var root format.Root
	if err := json.Unmarshal(body, &root); err != nil {
		return fail(fmt.Errorf("%w: %v", format.ErrBadPiece, err))
	}
	return readSaved(ctx, src, src.Root().String(), src.Root(), root)
}

// OpenedFile is the reply of POST /v1/backups/files/open. KeyOK tells that the
// recovery key of this machine opens the file; without it, there are no sets.
type OpenedFile struct {
	File  string `json:"file"`
	KeyOK bool   `json:"key_ok"`
	Sets  []Set  `json:"sets"`
}

// OpenFile tells what a backup file on this machine holds.
func (s *Service) OpenFile(ctx context.Context, path string) (OpenedFile, error) {
	out := OpenedFile{File: path, Sets: []Set{}}
	key, err := s.readKey()
	if errors.Is(err, ErrKeyMissing) {
		return out, nil
	}
	if err != nil {
		return out, err
	}
	b, err := openFile(ctx, path, key)
	if errors.Is(err, format.ErrOtherKey) {
		return out, nil
	}
	if err != nil {
		return out, restoreFault(err)
	}
	defer func() { _ = b.src.close() }() // it only read
	set := Set{Set: b.root.Set, Kind: b.root.Kind, Name: b.root.Name, Bytes: b.root.StreamBytes, Machine: b.root.Machine, Here: HereNone, LastAt: &b.root.TakenAt}
	for _, f := range b.files {
		switch filepath.Base(f.Name) {
		case "AGENT.md":
			set.Agents++
		case "JOB.md":
			set.Jobs++
		}
	}
	w, err := s.ws.Get(ctx, set.Set)
	switch {
	case errors.Is(err, sql.ErrNoRows):
	case err != nil:
		return out, err
	case w.ArchivedAt != nil:
		set.Here = HereArchived
	default:
		set.Here = HereLive
	}
	out.KeyOK, out.Sets = true, append(out.Sets, set)
	return out, nil
}

// OpenUpload keeps a backup file that a browser sends, for a day, and tells
// what it holds.
func (s *Service) OpenUpload(ctx context.Context, r io.Reader) (OpenedFile, error) {
	path := home.SavedBackupPath(ulid.Make().String())
	if err := os.MkdirAll(filepath.Dir(path), 0o700); err != nil {
		return OpenedFile{}, err
	}
	f, err := os.OpenFile(path, os.O_CREATE|os.O_EXCL|os.O_WRONLY, 0o600)
	if err != nil {
		return OpenedFile{}, err
	}
	_, err = io.Copy(f, r)
	if err = errors.Join(err, f.Close()); err == nil {
		var out OpenedFile
		if out, err = s.OpenFile(ctx, path); err == nil {
			return out, nil
		}
	}
	return OpenedFile{}, errors.Join(err, os.Remove(path))
}

func (s fileSource) list(_ context.Context, ids []format.PieceID) ([]byte, error) {
	var out []byte
	for _, id := range ids {
		b, err := s.Piece(id)
		if err != nil {
			return nil, err
		}
		out = append(out, b...)
	}
	return out, nil
}

func (s fileSource) open(_ context.Context, p piece) ([]byte, error) { return s.Piece(p.id) }
func (s fileSource) expect([]piece)                                  {}
func (s fileSource) close() error                                    { return s.f.Close() }

// packSource reads the packs of a backup in the cloud. Each pack comes one
// time, and stays in a work folder until its last piece is out.
type packSource struct {
	s     *Service
	codec *format.Codec
	dir   string
	own   string   // the pack of the root
	packs []string // all packs of the backup, the own one last
	refs  map[string]map[format.PieceID]format.PieceRef
	left  map[string]int // the pieces that still open; nil: not known yet
}

// openCloud reads a backup of the account.
func (s *Service) openCloud(ctx context.Context, codec *format.Codec, b cloudlink.BackupSnapshot) (*saved, error) {
	if err := os.MkdirAll(home.TmpDir(), 0o700); err != nil {
		return nil, err
	}
	dir, err := os.MkdirTemp(home.TmpDir(), home.SpoolPrefix+"*")
	if err != nil {
		return nil, err
	}
	src := &packSource{s: s, codec: codec, dir: dir, own: b.Root.Pack, refs: map[string]map[format.PieceID]format.PieceRef{}}
	fail := func(err error) (*saved, error) { return nil, errors.Join(err, src.close()) }
	if err := src.fetch(ctx, src.own); err != nil {
		return fail(err)
	}
	pack, err := os.ReadFile(src.path(src.own))
	if err != nil {
		return fail(err)
	}
	id, root, err := openRoot(codec, b.Root, pack)
	if err != nil {
		return fail(err)
	}
	for i, p := range root.Packs {
		if p == "" { // the root does not name its own pack
			root.Packs[i] = src.own
		}
	}
	src.packs = append(slices.DeleteFunc(slices.Clone(root.Packs), func(p string) bool { return p == src.own }), src.own)
	return readSaved(ctx, src, b.ID, id, root)
}

func (c *packSource) path(pack string) string { return filepath.Join(c.dir, filepath.Base(pack)) }

// fetch gets a pack that is not here, and its directory.
func (c *packSource) fetch(ctx context.Context, pack string) error {
	if _, err := os.Stat(c.path(pack)); err == nil {
		return nil
	}
	var data []byte
	err := again(ctx, func() (err error) {
		data, err = c.s.opts.Cloud.GetPack(ctx, pack)
		return err
	})
	if err != nil {
		return err
	}
	list, err := c.codec.Directory(bytes.NewReader(data), int64(len(data)))
	if err != nil {
		return err
	}
	c.refs[pack] = make(map[format.PieceID]format.PieceRef, len(list))
	for _, r := range list {
		c.refs[pack][r.ID] = r
	}
	return os.WriteFile(c.path(pack), data, 0o600)
}

func (c *packSource) open(ctx context.Context, p piece) ([]byte, error) {
	if err := c.fetch(ctx, p.pack); err != nil {
		return nil, err
	}
	ref, ok := c.refs[p.pack][p.id]
	if !ok {
		return nil, fmt.Errorf("%w: %s is not in its pack", format.ErrBadPiece, p.id)
	}
	f, err := os.Open(c.path(p.pack))
	if err != nil {
		return nil, err
	}
	defer f.Close()
	body := make([]byte, ref.Len)
	if _, err := f.ReadAt(body, int64(ref.Off)); err != nil {
		return nil, err
	}
	if c.left != nil {
		if c.left[p.pack]--; c.left[p.pack] == 0 {
			if err := os.Remove(c.path(p.pack)); err != nil {
				return nil, err
			}
		}
	}
	return c.codec.Open(p.id, body)
}

func (c *packSource) expect(list []piece) {
	c.left = map[string]int{}
	for _, p := range list {
		c.left[p.pack]++
	}
	for pack := range c.refs {
		if c.left[pack] == 0 {
			_ = os.Remove(c.path(pack)) // close removes what stays
		}
	}
}

func (c *packSource) close() error { return os.RemoveAll(c.dir) }

// list finds the pieces of a list. No record tells their packs: most are in
// the pack of the root, and the index of this machine knows more. The rest is
// in one of the other packs, and the new packs of a backup are the last ones.
func (c *packSource) list(ctx context.Context, ids []format.PieceID) ([]byte, error) {
	at := map[format.PieceID]string{}
	find := func() (missing bool) {
		for _, id := range ids {
			for pack, refs := range c.refs {
				if _, ok := refs[id]; ok {
					at[id] = pack
				}
			}
			missing = missing || at[id] == ""
		}
		return missing
	}
	hints, err := c.s.packsOf(ctx, ids)
	if err != nil {
		return nil, err
	}
	hints = slices.DeleteFunc(hints, func(p string) bool { return !slices.Contains(c.packs, p) })
	next := append(slices.Clone(c.packs), hints...) // from the end
	for find() {
		if len(next) == 0 {
			return nil, fmt.Errorf("%w: no pack has the lists", format.ErrBadPiece)
		}
		pack := next[len(next)-1]
		next = next[:len(next)-1]
		if err := c.fetch(ctx, pack); err != nil {
			return nil, err
		}
	}
	var out []byte
	for _, id := range ids {
		b, err := c.open(ctx, piece{id: id, pack: at[id]})
		if err != nil {
			return nil, err
		}
		out = append(out, b...)
	}
	return out, nil
}

// packsOf gives the packs that the index of this machine names for the pieces.
func (s *Service) packsOf(ctx context.Context, ids []format.PieceID) ([]string, error) {
	var out []string
	for _, id := range ids {
		var pack string
		err := s.st.DB().QueryRowContext(ctx, `SELECT pack FROM backup_pieces WHERE id = ?`, id[:]).Scan(&pack)
		if errors.Is(err, sql.ErrNoRows) {
			continue
		}
		if err != nil {
			return nil, err
		}
		if !slices.Contains(out, pack) {
			out = append(out, pack)
		}
	}
	return out, nil
}

// remember puts the pieces of a backup from the cloud in the index of this
// machine, so its next backup of the set does not send them again.
func (s *Service) remember(ctx context.Context, b *saved) error {
	src, ok := b.src.(*packSource)
	if !ok {
		return nil
	}
	return s.st.WithTx(ctx, func(tx *sql.Tx) error {
		var n int
		if err := tx.QueryRowContext(ctx, `SELECT COUNT(*) FROM backup_piece_uses WHERE set_id = ?`, b.root.Set).Scan(&n); err != nil || n > 0 {
			return err
		}
		uses := map[format.PieceID]placed{b.rootID: {}}
		for _, id := range slices.Concat(b.root.Pieces, b.root.Files) {
			uses[id] = placed{}
		}
		for _, p := range b.pieces {
			uses[p.id] = placed{}
		}
		for pack, refs := range src.refs {
			for _, r := range refs {
				if err := putPieces(tx, pack, []format.PieceRef{r}); err != nil {
					return err
				}
			}
		}
		return putUses(tx, b.root.Set, uses)
	})
}
