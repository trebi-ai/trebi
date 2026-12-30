package backup

import (
	"cmp"
	"context"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"time"

	"github.com/oklog/ulid/v2"

	"github.com/trebi-ai/trebi/internal/cloudlink"
	"github.com/trebi-ai/trebi/internal/home"
	"github.com/trebi-ai/trebi/internal/store"
)

const (
	progressEvery = time.Second         // between two progress events
	keepOps       = 30 * 24 * time.Hour // an old operation
	keepSaved     = 24 * time.Hour      // a file that waits for its download
)

// work is the operation in progress.
type work struct {
	s      *Service
	cancel context.CancelFunc
	done   chan struct{}

	mu       sync.Mutex
	op       Op
	base     int64 // the bytes of the sets that are done
	first    bool  // a restore saves the present state, before its own bytes
	reported time.Time
}

// job is what an operation does.
type job struct {
	kind, set string
	sets      []Set
	total     int64
	each      func(context.Context, *work, Set) error // runs for the sets in order
	end       func()                                  // nil: nothing
}

func (j job) phase() string {
	if j.kind == KindRestore {
		return PhaseGet
	}
	return PhasePack
}

// Run starts a backup of one set, or of each set that is on when set is
// empty. While an operation runs, it gives that one.
func (s *Service) Run(ctx context.Context, set string) (Op, error) {
	w, err := s.run(ctx, set)
	if err != nil {
		return Op{}, err
	}
	return w.snapshot(), nil
}

// BackupNow backs up one set and waits for it. It gives the id of the backup.
func (s *Service) BackupNow(ctx context.Context, set string) (snapshot string, err error) {
	for {
		w, err := s.run(ctx, set)
		if err != nil {
			return "", err
		}
		select {
		case <-w.done:
		case <-ctx.Done():
			return "", ctx.Err()
		}
		op := w.snapshot()
		if op.Kind != KindBackup || op.Set != set {
			continue // another operation ran
		}
		if op.State != OpDone {
			return "", cmp.Or[error](op.Error.orNil(), errors.New("the backup was canceled"))
		}
		err = s.st.DB().QueryRowContext(ctx, `SELECT last_snapshot FROM backup_sets WHERE set_id = ?`, set).Scan(&snapshot)
		return snapshot, err
	}
}

// SaveFile saves a workspace to a locked file. With no path, the file waits
// for its download. A path is a new file on this machine, or a folder.
func (s *Service) SaveFile(ctx context.Context, wsID, path string) (Op, error) {
	if !s.key.HasBackupKey() {
		return Op{}, ErrKeyMissing
	}
	ws, err := s.ws.Get(ctx, wsID)
	if err != nil {
		return Op{}, err
	}
	if path != "" {
		if !filepath.IsAbs(path) {
			return Op{}, fmt.Errorf("%w: give the full path of the file", ErrInvalid)
		}
		if info, err := os.Stat(path); err == nil && info.IsDir() {
			name := strings.NewReplacer("/", "-", ":", "-").Replace(ws.Name)
			path = filepath.Join(path, name+" "+s.opts.Now().Format(time.DateOnly)+".trebi-backup")
		}
		if _, err := os.Lstat(path); err == nil {
			return Op{}, fmt.Errorf("%w: a file with this name exists", ErrInvalid)
		}
	}
	sets, err := s.sets(ctx)
	if err != nil {
		return Op{}, err
	}
	i := slices.IndexFunc(sets, func(x Set) bool { return x.Set == wsID })
	if i < 0 {
		return Op{}, ErrArchived
	}
	total, err := s.streams(ctx, sets[i:i+1])
	if err != nil {
		return Op{}, err
	}
	w, started, err := s.start(ctx, job{kind: KindSaveFile, set: wsID, sets: sets[i : i+1], total: total, each: func(ctx context.Context, w *work, set Set) error {
		return s.saveFile(ctx, w, set, cmp.Or(path, home.SavedBackupPath(w.op.ID)))
	}})
	if err != nil {
		return Op{}, err
	}
	if !started {
		return Op{}, ErrBusy
	}
	return w.snapshot(), nil
}

// Op reads one operation.
func (s *Service) Op(ctx context.Context, id string) (Op, error) {
	s.mu.Lock()
	w := s.cur
	s.mu.Unlock()
	if w != nil && w.op.ID == id {
		return w.snapshot(), nil
	}
	var op Op
	if err := op.load(ctx, s.st.DB(), id); err != nil {
		return Op{}, err
	}
	if op.Kind == KindSaveFile && op.State == OpDone {
		_, err := os.Stat(home.SavedBackupPath(op.ID))
		op.FileReady = err == nil
	}
	return op, nil
}

// Cancel stops an operation and waits for its end. A canceled backup is not
// in the cloud.
func (s *Service) Cancel(ctx context.Context, id string) (Op, error) {
	s.mu.Lock()
	w := s.cur
	s.mu.Unlock()
	if w != nil && w.op.ID == id {
		w.cancel()
		select {
		case <-w.done:
		case <-ctx.Done():
			return Op{}, ctx.Err()
		}
	}
	return s.Op(ctx, id)
}

func (s *Service) run(ctx context.Context, set string) (*work, error) {
	if s.opts.Cloud.DeviceID() == "" {
		return nil, cloudlink.ErrNotLinked
	}
	if !s.opts.Entitled() {
		return nil, ErrNoPlan
	}
	if err := s.keyReady(); err != nil {
		return nil, err
	}
	sets, err := s.sets(ctx)
	if err != nil {
		return nil, err
	}
	sets = slices.DeleteFunc(sets, func(x Set) bool { return set == "" && !x.On || set != "" && x.Set != set })
	if len(sets) == 0 && set != "" {
		if _, err := s.ws.Get(ctx, set); err != nil {
			return nil, fmt.Errorf("backup set %s: %w", set, err)
		}
		return nil, ErrArchived
	}
	return s.backup(ctx, set, sets)
}

func (s *Service) backup(ctx context.Context, set string, sets []Set) (*work, error) {
	slices.SortStableFunc(sets, func(a, b Set) int { return cmp.Compare(a.Bytes, b.Bytes) })
	total, err := s.streams(ctx, sets)
	if err != nil {
		return nil, err
	}
	r := &sender{s: s}
	w, _, err := s.start(ctx, job{kind: KindBackup, set: set, sets: sets, total: total, each: r.send})
	return w, err
}

// streams sums the bytes of the last backups of the sets.
func (s *Service) streams(ctx context.Context, sets []Set) (n int64, err error) {
	sizes, err := s.sizes(ctx)
	for _, x := range sets {
		n += sizes[x.Set].stream()
	}
	return n, err
}

// start begins an operation. When one runs already, it gives that one.
func (s *Service) start(ctx context.Context, j job) (w *work, started bool, err error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.cur != nil {
		return s.cur, false, nil
	}
	if err := s.ctx.Err(); err != nil {
		return nil, false, err
	}
	w = &work{s: s, done: make(chan struct{}), op: Op{
		ID: ulid.Make().String(), Kind: j.kind, State: OpRunning, Phase: j.phase(), Set: j.set, Items: []OpItem{}, TotalBytes: j.total, StartedAt: s.opts.Now().UTC().Truncate(time.Second),
	}}
	for _, x := range j.sets {
		w.op.Items = append(w.op.Items, OpItem{Set: x.Set, Name: x.Name, State: itemWaiting})
	}
	if _, err := s.st.DB().ExecContext(ctx, `DELETE FROM backup_ops WHERE started_at < ?`, stampOf(s.opts.Now().Add(-keepOps))); err != nil {
		return nil, false, err
	}
	if err := w.save(ctx); err != nil {
		return nil, false, err
	}
	runCtx, cancel := context.WithCancel(s.ctx)
	w.cancel = cancel
	s.cur = w
	s.wg.Go(func() {
		defer cancel()
		w.run(runCtx, j)
	})
	return w, true, nil
}

// exclusive runs fn while no operation runs, and holds the start of one.
func (s *Service) exclusive(fn func() error) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.cur != nil {
		return ErrBusy
	}
	return fn()
}

func (w *work) run(ctx context.Context, j job) {
	if j.end != nil {
		defer j.end()
	}
	var first *Fault
	var left []Set // what a cancel stops
	for i, set := range j.sets {
		if ctx.Err() != nil {
			left = j.sets[i:]
			break
		}
		w.update(ctx, func(op *Op) { op.Items[i].State, op.Phase = OpRunning, j.phase() })
		err := j.each(ctx, w, set)
		if err != nil && ctx.Err() != nil {
			w.update(ctx, func(op *Op) { op.Items[i].State = OpCanceled })
			left = j.sets[i:]
			break
		}
		fault := w.s.fault(err)
		if fault != nil {
			w.s.log.WarnContext(ctx, "backup.failed", "kind", w.op.Kind, "set", set.Set, "err", err)
			first = cmp.Or(first, fault)
		}
		w.update(ctx, func(op *Op) {
			op.Items[i].State = OpDone
			if fault != nil {
				op.Items[i].State, op.Items[i].Error = OpFailed, fault
			}
			w.base = op.DoneBytes
		})
	}
	if w.op.Kind == KindBackup && len(left) > 0 && w.s.ctx.Err() == nil {
		if err := w.s.skipped(context.WithoutCancel(ctx), left); err != nil {
			w.s.log.WarnContext(ctx, "backup.skipped", "err", err)
		}
	}
	now := w.s.opts.Now().UTC().Truncate(time.Second)
	// The operation is over before its last event, so a reader of the event can start the next one.
	w.s.mu.Lock()
	w.s.cur = nil
	w.s.mu.Unlock()
	w.update(context.WithoutCancel(ctx), func(op *Op) {
		op.State, op.Phase, op.Error, op.EndedAt = OpDone, PhaseDone, first, &now
		switch {
		case len(left) > 0:
			op.State = OpCanceled
		case first != nil:
			op.State = OpFailed
		default:
			op.DoneBytes = max(op.DoneBytes, op.TotalBytes)
			op.TotalBytes = op.DoneBytes
		}
	})
	close(w.done)
}

// pass starts a read of the stream of the set. done counts from there.
func (w *work) pass(ctx context.Context, phase string) {
	w.update(ctx, func(op *Op) {
		op.DoneBytes = w.base
		w.enter(op, phase)
	})
}

// enter changes the phase. What a restore saves first is one phase.
func (w *work) enter(op *Op, phase string) {
	if w.first {
		phase = PhaseBackupFirst
	}
	op.Phase = phase
}

// read adds bytes of the stream to the progress.
func (w *work) read(ctx context.Context, n int) {
	w.mu.Lock()
	w.op.DoneBytes += int64(n)
	if w.first {
		w.op.DoneBytes = min(w.op.DoneBytes, w.op.TotalBytes)
	}
	w.op.TotalBytes = max(w.op.TotalBytes, w.op.DoneBytes)
	due := time.Since(w.reported) >= progressEvery
	w.mu.Unlock()
	if due {
		w.update(ctx, func(*Op) {})
	}
}

func (w *work) snapshot() Op {
	w.mu.Lock()
	defer w.mu.Unlock()
	op := w.op
	op.Items = slices.Clone(op.Items)
	if op.Kind == KindSaveFile && op.State == OpDone {
		_, err := os.Stat(home.SavedBackupPath(op.ID))
		op.FileReady = err == nil
	}
	return op
}

func (w *work) update(ctx context.Context, fn func(op *Op)) {
	w.mu.Lock()
	fn(&w.op)
	w.reported = time.Now()
	w.mu.Unlock()
	if err := w.save(context.WithoutCancel(ctx)); err != nil {
		w.s.log.WarnContext(ctx, topicOp, "err", err)
	}
}

func (w *work) save(ctx context.Context) error {
	op := w.snapshot()
	_, err := w.s.st.AppendEntity(ctx, op.save, store.BusEvent{Topic: topicOp, Entity: "backup_op", EntityID: op.ID, Action: "updated", Attrs: map[string]any{
		"op_id": op.ID, "kind": op.Kind, "state": op.State, "phase": op.Phase, "done_bytes": op.DoneBytes, "total_bytes": op.TotalBytes,
	}})
	return err
}

// Recover ends the operations that a stop of Trebi left, and removes their
// work folders and the old files for a download.
func (s *Service) Recover(ctx context.Context) error {
	spools, err := filepath.Glob(filepath.Join(home.TmpDir(), home.SpoolPrefix+"*"))
	if err != nil {
		return err
	}
	for _, dir := range spools {
		if err := os.RemoveAll(dir); err != nil {
			return err
		}
	}
	if err := s.dropSaved(); err != nil {
		return err
	}
	_, err = s.st.DB().ExecContext(ctx, `UPDATE backup_ops SET state = ?, error_code = ?, error = 'Trebi stopped during this ' || CASE kind WHEN ? THEN 'restore' ELSE 'backup' END, ended_at = ? WHERE state = ?`,
		OpFailed, CodeFailed, KindRestore, s.stamp(), OpRunning)
	return err
}

// dropSaved deletes the files that nobody downloaded for a day.
func (s *Service) dropSaved() error {
	files, err := filepath.Glob(home.SavedBackupPath("*"))
	if err != nil {
		return err
	}
	for _, f := range files {
		info, err := os.Stat(f)
		if err != nil || s.opts.Now().Sub(info.ModTime()) < keepSaved {
			continue
		}
		if err := os.Remove(f); err != nil {
			return err
		}
	}
	return nil
}

// orNil gives an error that is nil when f is nil.
func (f *Fault) orNil() error {
	if f == nil {
		return nil
	}
	return f
}
