package backup

import (
	"cmp"
	"context"
	"errors"
	"fmt"
	"io"
	"net/http"
	"os"
	"path/filepath"
	"sync"
	"time"

	"github.com/oklog/ulid/v2"
	"golang.org/x/sync/errgroup"

	"github.com/trebi-ai/trebi/internal/backup/format"
	"github.com/trebi-ai/trebi/internal/cloudlink"
	"github.com/trebi-ai/trebi/internal/machines"
	"github.com/trebi-ai/trebi/internal/moves"
)

const (
	uploads   = 3 // packs in flight
	heldPacks = 4 // packs in memory before the room is known
	setTries  = 3 // reads of a set whose files change
	sendTries = 4 // sends of one pack
)

// sender backs up the sets of one operation.
type sender struct {
	s     *Service
	key   format.Key
	codec *format.Codec // nil before the first set
}

// snapshot is one backup of a set before its commit.
type snapshot struct {
	set   Set
	id    string
	taken time.Time // local time
	left  []string
}

func (s *Service) newSnapshot(ctx context.Context, set Set) (snapshot, error) {
	left, err := s.leftOut(ctx, set.Set)
	return snapshot{set: set, id: ulid.Make().String(), taken: s.opts.Now().Truncate(time.Second), left: left}, err
}

func (n snapshot) root() format.Root {
	return format.Root{Set: n.set.Set, Kind: n.set.Kind, Name: n.set.Name, Machine: n.set.Machine, TakenAt: n.taken.UTC(), LeftOut: n.left}
}

// send makes one backup of a set and commits it.
func (r *sender) send(ctx context.Context, w *work, set Set) error {
	err := r.prepare(ctx)
	if err == nil {
		err = r.sendSet(ctx, w, set)
	}
	var api *cloudlink.APIError
	if errors.As(err, &api) && api.Code == cloudlink.CodeMissingPacks {
		// The cloud lost packs of the index. Their pieces are new again.
		if err = r.s.dropPacks(ctx, api.Missing); err == nil {
			err = r.sendSet(ctx, w, set)
		}
	}
	if err != nil && ctx.Err() == nil {
		return errors.Join(err, r.s.failed(ctx, set, r.s.fault(err)))
	}
	return err
}

// prepare reads the key and makes the index agree with the cloud, one time
// for each operation.
func (r *sender) prepare(ctx context.Context) error {
	if r.codec != nil {
		return nil
	}
	var err error
	if r.key, err = r.s.readKey(); err != nil {
		return err
	}
	codec, err := format.NewCodec(r.key)
	if err != nil {
		return err
	}
	if err := r.s.opts.Cloud.PutKeyCheck(ctx, r.key.Check()); err != nil {
		return err
	}
	if err := r.s.findIndex(ctx, codec); err != nil {
		return err
	}
	packs, err := r.s.packs(ctx)
	if err != nil {
		return err
	}
	missing, err := r.s.opts.Cloud.CheckPacks(ctx, packs)
	if err != nil {
		return err
	}
	if err := r.s.dropPacks(ctx, missing); err != nil {
		return err
	}
	r.codec = codec
	return nil
}

func (r *sender) sendSet(ctx context.Context, w *work, set Set) error {
	account, err := r.s.opts.Cloud.BackupSets(ctx)
	if err != nil {
		return err
	}
	r.s.keepAccount(account)
	free := max(account.Usage.QuotaBytes-account.Usage.Bytes, 0)
	n, err := r.s.newSnapshot(ctx, set)
	if err != nil {
		return err
	}
	// The first read sends nothing before the room is known: a pack with no
	// backup uses the room for two days. Most nights all new packs fit in memory.
	var held []pack
	count := 0
	b, root, err := r.build(ctx, w, n, PhasePack, func() (func(pack) error, func() error) {
		held, count = nil, 0
		return func(p pack) error {
			if count++; count <= heldPacks {
				held = append(held, p)
			} else {
				held = nil
			}
			return nil
		}, func() error { return nil }
	})
	if err != nil {
		return err
	}
	if b.newBytes > free {
		return noRoom(b.newBytes, free)
	}
	if count <= heldPacks {
		w.update(ctx, func(op *Op) { w.enter(op, PhaseSend) })
		up := r.s.uploader(ctx)
		for _, p := range held {
			if err = up.put(p); err != nil {
				break
			}
		}
		err = cmp.Or(up.wait(), err)
	} else {
		b, root, err = r.build(ctx, w, n, PhaseSend, func() (func(pack) error, func() error) {
			up := r.s.uploader(ctx)
			return up.put, up.wait
		})
	}
	var api *cloudlink.APIError
	if errors.As(err, &api) && api.Code == cloudlink.CodeQuotaExceeded {
		return noRoom(cmp.Or(b.newBytes, api.Used), max(api.Quota-api.Used, 0))
	}
	if err != nil {
		return err
	}
	return r.commit(ctx, n, b, root)
}

// build reads the set into a new builder. open gives the receiver of the full
// packs, and what waits for them. A file that got shorter starts the read
// again, at most 3 times; the packs that went out before are then known.
func (r *sender) build(ctx context.Context, w *work, n snapshot, phase string, open func() (out func(pack) error, wait func() error)) (b *builder, root cloudlink.BackupRoot, err error) {
	for try := 1; ; try++ {
		known, err := r.s.pieces(ctx)
		if err != nil {
			return nil, root, err
		}
		out, wait := open()
		b = newBuilder(r.codec, known, out)
		w.pass(ctx, phase)
		if err = r.s.stream(ctx, w, n, b); err == nil {
			root, err = b.finish(n.root())
		}
		err = cmp.Or(wait(), err)
		if !errors.Is(err, moves.ErrChanged) || try == setTries {
			return b, root, err
		}
	}
}

func (r *sender) commit(ctx context.Context, n snapshot, b *builder, root cloudlink.BackupRoot) error {
	label, err := r.codec.SealLabel(format.Label{Name: n.set.Name, Agents: n.set.Agents, Jobs: n.set.Jobs})
	if err != nil {
		return err
	}
	if err := r.s.opts.Cloud.CommitBackup(ctx, cloudlink.BackupCommit{
		ID: n.id, Set: n.set.Set, Kind: n.set.Kind, KeyCheck: r.key.Check(), Day: n.taken.Format(time.DateOnly), TakenAt: n.taken.UTC(),
		StreamBytes: b.stream, NewBytes: b.newBytes, Root: root, Label: label, Packs: b.packs,
	}); err != nil {
		return err
	}
	return r.s.committed(context.WithoutCancel(ctx), n, b)
}

// stream packs the set and cuts its bytes into b.
func (s *Service) stream(ctx context.Context, w *work, n snapshot, b *builder) error {
	pr, pw := io.Pipe()
	o := moves.PackOptions{WorkspaceID: n.set.Set, SnapshotID: n.id, LeftOut: n.left, Entry: b.entry}
	packed := make(chan error, 1)
	// It ends with the pack. A close of pr ends the pack early.
	go func() {
		var err error
		if n.set.Kind == moves.KindMachine {
			_, err = moves.PackMachine(ctx, s.st, pw, o)
		} else {
			o.Needs = s.needs(ctx, n.set.Set)
			_, err = moves.PackBackup(ctx, s.st, pw, o)
		}
		_ = pw.CloseWithError(err) // it always gives nil
		packed <- err
	}()
	err := b.codec.Cut(pr, func(plain []byte) error {
		if err := ctx.Err(); err != nil {
			return err
		}
		w.read(ctx, len(plain))
		return b.add(plain)
	})
	_ = pr.CloseWithError(cmp.Or(err, io.ErrClosedPipe)) // it always gives nil
	packErr := <-packed
	return cmp.Or(err, packErr)
}

// saveFile writes a workspace with all its pieces to the file path.
func (s *Service) saveFile(ctx context.Context, w *work, set Set, path string) (err error) {
	key, err := s.readKey()
	if err != nil {
		return err
	}
	codec, err := format.NewCodec(key)
	if err != nil {
		return err
	}
	if err := os.MkdirAll(filepath.Dir(path), 0o700); err != nil {
		return err
	}
	f, err := os.CreateTemp(filepath.Dir(path), ".saved-*.partial")
	if err != nil {
		return err
	}
	defer func() {
		if err = errors.Join(err, f.Close()); err == nil {
			err = os.Rename(f.Name(), path)
		}
		if err != nil {
			err = errors.Join(err, os.Remove(f.Name()))
		}
	}()
	n, err := s.newSnapshot(ctx, set)
	if err != nil {
		return err
	}
	for try := 1; ; try++ {
		if err := errors.Join(f.Truncate(0), seekStart(f)); err != nil {
			return err
		}
		w.pass(ctx, PhasePack)
		err := s.writeFile(ctx, w, n, f, key, codec)
		if !errors.Is(err, moves.ErrChanged) || try == setTries {
			return errors.Join(err, f.Sync())
		}
	}
}

func seekStart(f *os.File) error {
	_, err := f.Seek(0, io.SeekStart)
	return err
}

func (s *Service) writeFile(ctx context.Context, w *work, n snapshot, f io.Writer, key format.Key, codec *format.Codec) error {
	out, err := format.NewFileWriter(f, key)
	if err != nil {
		return err
	}
	b := newBuilder(codec, nil, func(p pack) error { return out.Pack(p.data) })
	if err := s.stream(ctx, w, n, b); err != nil {
		return err
	}
	root, err := b.finish(n.root())
	if err != nil {
		return err
	}
	var id format.PieceID
	if err := id.UnmarshalText([]byte(root.Piece)); err != nil {
		return err
	}
	return out.Close(id)
}

// uploader sends packs, a few at a time.
type uploader struct {
	s   *Service
	g   *errgroup.Group
	ctx context.Context // ends at the first pack that fails

	mu   sync.Mutex
	sent []pack
}

func (s *Service) uploader(ctx context.Context) *uploader {
	g, ctx := errgroup.WithContext(ctx)
	g.SetLimit(uploads)
	return &uploader{s: s, g: g, ctx: ctx}
}

func (u *uploader) put(p pack) error {
	if err := u.ctx.Err(); err != nil {
		return err
	}
	u.g.Go(func() error {
		if err := u.s.putPack(u.ctx, p); err != nil {
			return err
		}
		u.mu.Lock()
		defer u.mu.Unlock()
		u.sent = append(u.sent, pack{id: p.id, refs: p.refs})
		return nil
	})
	return nil
}

// wait ends the uploads and keeps which packs went out.
func (u *uploader) wait() error {
	err := u.g.Wait()
	for _, p := range u.sent {
		u.s.sent[p.id] = p.refs
	}
	return err
}

// putPack sends one pack.
func (s *Service) putPack(ctx context.Context, p pack) error {
	return again(ctx, func() error { return s.opts.Cloud.PutPack(ctx, p.id, p.data) })
}

// again calls the cloud a few times when the network or the cloud has a fault.
func again(ctx context.Context, call func() error) error {
	for try := 1; ; try++ {
		err := call()
		var api *cloudlink.APIError
		if err == nil || try == sendTries || ctx.Err() != nil || errors.Is(err, cloudlink.ErrNotLinked) || errors.Is(err, cloudlink.ErrPackChanged) || errors.As(err, &api) && api.Status < http.StatusInternalServerError {
			return err
		}
		wait := time.Second << (try - 1)
		var retry *cloudlink.RetryAfterError
		if errors.As(err, &retry) {
			wait = min(max(retry.After, wait), time.Minute)
		}
		select {
		case <-time.After(wait):
		case <-ctx.Done():
			return ctx.Err()
		}
	}
}

// needs names what the runs of a workspace use. A backup without it is good too.
func (s *Service) needs(ctx context.Context, wsID string) *machines.CheckRequest {
	if s.opts.Usage == nil {
		return nil
	}
	u, err := s.opts.Usage.WorkspaceUsage(ctx, wsID, moves.CheckSince)
	if err != nil {
		s.log.WarnContext(ctx, "backup.needs", "workspace_id", wsID, "err", err)
		return nil
	}
	return moves.Needs(u)
}

func noRoom(need, free int64) *Fault {
	return &Fault{Code: CodeNoRoom, NeedBytes: need, Message: fmt.Sprintf("this backup needs %s, and %s is free", sizeText(need), sizeText(free))}
}

// fault gives the reason of a failed set in words for the user.
func (s *Service) fault(err error) *Fault {
	var f *Fault
	var api *cloudlink.APIError
	switch {
	case err == nil:
		return nil
	case errors.As(err, &f):
		return f
	case errors.As(err, &api) && api.Code == cloudlink.CodeKeyMismatch:
		return &Fault{Code: CodeKeyMismatch, Message: ErrKeyMismatch.Error()}
	case errors.As(err, &api) && api.Code == cloudlink.CodeBackupRequired:
		return &Fault{Code: CodeFailed, Message: ErrNoPlan.Error()}
	case errors.Is(err, moves.ErrChanged):
		return &Fault{Code: CodeFailed, Message: "a file changed again and again during the backup"}
	}
	return &Fault{Code: CodeFailed, Message: err.Error()}
}

// sizeText writes a size for a person.
func sizeText(n int64) string {
	const unit = 1024
	if n < unit {
		return fmt.Sprintf("%d B", n)
	}
	v, i := float64(n)/unit, 0
	for ; v >= unit && i < 3; i++ {
		v /= unit
	}
	return fmt.Sprintf("%.1f %cB", v, "KMGT"[i])
}
