package backup

import (
	"bytes"
	"cmp"
	"context"
	"database/sql"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"maps"
	"net/http"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"time"

	"golang.org/x/sync/errgroup"

	"github.com/trebi-ai/trebi/internal/backup/format"
	"github.com/trebi-ai/trebi/internal/cloudlink"
	"github.com/trebi-ai/trebi/internal/home"
	"github.com/trebi-ai/trebi/internal/machines"
	"github.com/trebi-ai/trebi/internal/moves"
	"github.com/trebi-ai/trebi/internal/pauses"
	"github.com/trebi-ai/trebi/internal/store"
)

// RestoreRequest is the body of POST /v1/backups/restore. File is a backup
// file of this machine, in place of the items. Parts are agents, or shared
// for the other files; none is all of the workspace.
type RestoreRequest struct {
	Items      []RestoreItem `json:"items"`
	File       string        `json:"file,omitempty"`
	Parts      []string      `json:"parts,omitempty"`
	KeepPaused *bool         `json:"keep_paused,omitempty"` // nil: true
	StopRuns   bool          `json:"stop_runs,omitempty"`
	TakeOver   bool          `json:"take_over,omitempty"` // another machine has a workspace, and stops it
}

// RestoreItem names one backup: the id of a backup, a date for the newest one
// of that day, or no day for the newest one of the set.
type RestoreItem struct {
	Set string `json:"set"`
	Day string `json:"day"`
}

const (
	openSets  = 4 // backups that open at the same time
	rowCopies = 3 // the text of the rows, the staging database, and the store
)

// restorer puts back the sets of one operation.
type restorer struct {
	s     *Service
	req   RestoreRequest
	items map[string]*restoreItem // by set
	save  *sender
}

// restoreItem is one backup that goes back.
type restoreItem struct {
	*saved
	set  Set
	here string   // HereLive, HereArchived or HereNone
	path string   // the folder of the workspace here
	take bool     // the cloud makes this machine the owner of the workspace
	cuts []cut    // what the restore reads of the stream
	only []string // the paths in the workspace that go back; nil: all of it
}

// Restore puts workspaces back. The checks run before it returns, and they
// change nothing.
func (s *Service) Restore(ctx context.Context, req RestoreRequest) (Op, error) {
	r := &restorer{s: s, req: req, items: map[string]*restoreItem{}, save: &sender{s: s}}
	if err := r.open(ctx); err != nil {
		return Op{}, errors.Join(restoreFault(err), r.close())
	}
	op, err := r.start(ctx)
	if err != nil {
		return Op{}, errors.Join(restoreFault(err), r.close())
	}
	return op, nil
}

// open reads the lists of each backup.
func (r *restorer) open(ctx context.Context) error {
	key, err := r.s.readKey()
	if err != nil {
		return err
	}
	if r.req.File != "" {
		b, err := openFile(ctx, r.req.File, key)
		if err != nil {
			return err
		}
		return r.add(ctx, b)
	}
	if len(r.req.Items) == 0 || len(r.req.Parts) > 0 && len(r.req.Items) > 1 {
		return fmt.Errorf("%w: name one backup", ErrInvalid)
	}
	return r.openItems(ctx, key)
}

func (r *restorer) openItems(ctx context.Context, key format.Key) error {
	account, err := r.s.opts.Cloud.BackupSets(ctx)
	if err != nil {
		return err
	}
	r.s.keepAccount(account)
	if account.KeyCheck != "" && account.KeyCheck != key.Check() {
		return ErrKeyMismatch
	}
	codec, err := format.NewCodec(key)
	if err != nil {
		return err
	}
	list := make([]*saved, len(r.req.Items))
	g, gctx := errgroup.WithContext(ctx)
	g.SetLimit(openSets)
	for i, it := range r.req.Items {
		g.Go(func() error {
			days, err := r.s.opts.Cloud.BackupSnapshots(gctx, it.Set)
			if err != nil {
				return err
			}
			b, err := findDay(days, it.Set, it.Day)
			if err != nil {
				return err
			}
			list[i], err = r.s.openCloud(gctx, codec, b)
			return err
		})
	}
	err = g.Wait()
	for _, b := range list {
		if b == nil {
			continue
		}
		if err != nil {
			err = errors.Join(err, b.src.close())
			continue
		}
		err = r.add(ctx, b)
	}
	return err
}

// findDay finds one backup in the list of a set, which has the newest first.
func findDay(list []cloudlink.BackupSnapshot, set, day string) (cloudlink.BackupSnapshot, error) {
	i := slices.IndexFunc(list, func(b cloudlink.BackupSnapshot) bool { return day == "" || b.ID == day || b.Day == day })
	if i < 0 {
		return cloudlink.BackupSnapshot{}, fmt.Errorf("backup %s of %s: %w", day, set, sql.ErrNoRows)
	}
	return list[i], nil
}

// add takes a backup that is open. An error closes it.
func (r *restorer) add(ctx context.Context, b *saved) (err error) {
	defer func() {
		if err != nil {
			err = errors.Join(err, b.src.close())
		}
	}()
	if r.items[b.root.Set] != nil {
		return fmt.Errorf("%w: a set can come one time", ErrInvalid)
	}
	it := &restoreItem{saved: b, here: HereNone, cuts: b.whole(), set: Set{Set: b.root.Set, Kind: b.root.Kind, Name: b.root.Name}}
	if b.root.Kind == moves.KindWorkspace {
		if err := r.place(ctx, it); err != nil {
			return err
		}
	}
	if len(r.req.Parts) > 0 {
		if err := it.pick(r.req.Parts); err != nil {
			return err
		}
	}
	for _, c := range it.cuts {
		it.set.Bytes += c.end - c.off
	}
	if err := it.check(ctx); err != nil {
		return err
	}
	r.items[b.root.Set] = it
	return nil
}

// place finds the workspace on this machine.
func (r *restorer) place(ctx context.Context, it *restoreItem) error {
	w, err := r.s.ws.Get(ctx, it.set.Set)
	if errors.Is(err, sql.ErrNoRows) {
		if r.s.ws.Root() == "" {
			return moves.ErrNoFolder
		}
		return nil
	}
	if err != nil {
		return err
	}
	it.here, it.path, it.set.Name = HereLive, w.Path, w.Name
	if w.ArchivedAt != nil {
		it.here = HereArchived
	}
	return nil
}

// pick takes parts of the backup: agents with their state, or the shared files.
func (it *restoreItem) pick(parts []string) error {
	if it.here != HereLive {
		return fmt.Errorf("%w: the workspace %s does not work on this machine, so restore all of it", ErrInvalid, it.set.Name)
	}
	found := map[string]bool{}
	it.cuts = it.saved.cuts(func(name string) bool {
		switch name {
		case "manifest.json", "tables/workspaces.jsonl", "tables/job_index.jsonl", "tables/state_rows.jsonl":
			return true
		}
		part, place := partOf(name)
		if part == "" || !slices.Contains(parts, part) {
			return false
		}
		found[part] = true
		if !slices.Contains(it.only, place) {
			it.only = append(it.only, place)
		}
		return true
	})
	for _, p := range parts {
		if !found[p] {
			return fmt.Errorf("%w: this backup has no %s", ErrInvalid, p)
		}
	}
	return nil
}

// check refuses a backup that this Trebi cannot read.
func (it *restoreItem) check(ctx context.Context) error {
	var head bytes.Buffer
	if err := it.copy(ctx, &head, []cut{{0, it.files[0].Stream}}, func(int) {}); err != nil {
		return err
	}
	_, err := moves.ReadManifest(&head)
	return err
}

func (r *restorer) close() error {
	var errs []error
	for _, it := range r.items {
		errs = append(errs, it.src.close())
	}
	return errors.Join(errs...)
}

// start checks this machine and begins the operation.
func (r *restorer) start(ctx context.Context) (Op, error) {
	sets := make([]Set, 0, len(r.items))
	var total int64
	for _, it := range r.items {
		if it.here == HereLive && !r.req.StopRuns {
			if err := r.idle(ctx, it); err != nil {
				return Op{}, err
			}
		}
		sets = append(sets, it.set)
		total += it.set.Bytes
	}
	if err := errors.Join(r.owners(ctx), r.room()); err != nil {
		return Op{}, err
	}
	// The workspaces need what the machine set has.
	slices.SortFunc(sets, func(a, b Set) int { return cmp.Or(cmp.Compare(a.Kind, b.Kind), cmp.Compare(a.Bytes, b.Bytes)) })
	one := ""
	if len(sets) == 1 {
		one = sets[0].Set
	}
	w, started, err := r.s.start(ctx, job{kind: KindRestore, set: one, sets: sets, total: total, each: r.each, end: func() {
		if err := r.close(); err != nil {
			r.s.log.WarnContext(ctx, "backup.restore", "err", err)
		}
	}})
	if err != nil {
		return Op{}, err
	}
	if !started {
		return Op{}, ErrBusy
	}
	return w.snapshot(), nil
}

// owners finds the machine that has each workspace. The cloud names the owner
// of a workspace that moved. For one that did not, the machine that made the
// newest backup has it.
func (r *restorer) owners(ctx context.Context) error {
	if r.s.opts.Cloud.DeviceID() == "" {
		return nil
	}
	var taken []cloudlink.TakenWorkspace
	var account cloudlink.BackupSets
	var err error
	if slices.ContainsFunc(slices.Collect(maps.Values(r.items)), func(it *restoreItem) bool { return it.set.Kind == moves.KindWorkspace }) {
		if taken, err = r.s.opts.Cloud.TakenWorkspaces(ctx); err == nil {
			account, err = r.s.opts.Cloud.BackupSets(ctx)
		}
	}
	for _, it := range r.items {
		if it.set.Kind != moves.KindWorkspace {
			continue
		}
		if err != nil && it.here != HereLive {
			return err
		}
		owner, online := r.ownerOf(it, taken, account.Sets)
		// A part goes back into a workspace that works here only.
		if owner.DeviceID != "" && (!r.req.TakeOver || it.only != nil) {
			return &Fault{Code: CodeTaken, Machine: owner.DeviceName, Online: online, Message: fmt.Sprintf("%s runs on %s", it.set.Name, owner.DeviceName)}
		}
		it.take = it.only == nil && (it.here != HereLive || owner.DeviceID != "")
	}
	return nil
}

// ownerOf gives the other machine that has a workspace, and no device when
// there is none.
func (r *restorer) ownerOf(it *restoreItem, taken []cloudlink.TakenWorkspace, sets []cloudlink.BackupSet) (owner cloudlink.TakenWorkspace, online bool) {
	if i := slices.IndexFunc(taken, func(t cloudlink.TakenWorkspace) bool { return t.WorkspaceID == it.set.Set }); i >= 0 {
		owner = taken[i]
	}
	i := slices.IndexFunc(sets, func(b cloudlink.BackupSet) bool { return b.Set == it.set.Set })
	if i < 0 {
		return owner, false
	}
	last := sets[i].Latest
	if owner.DeviceID == "" && it.here != HereLive && last.DeviceID != r.s.opts.Cloud.DeviceID() {
		owner = cloudlink.TakenWorkspace{DeviceID: last.DeviceID, DeviceName: last.DeviceName}
	}
	return owner, last.DeviceID == owner.DeviceID && last.DeviceOnline
}

// same refuses a workspace that changed its place since the checks, because
// the restore of an earlier set can take long.
func (r *restorer) same(ctx context.Context, it *restoreItem) error {
	now := &restoreItem{here: HereNone, set: it.set}
	if err := r.place(ctx, now); err != nil {
		return err
	}
	if now.here != it.here || now.path != it.path {
		return fmt.Errorf("the workspace %s changed since the start of this restore. Try again", it.set.Name)
	}
	return nil
}

// room compares the free disk with what the restore writes: the files, the
// rows, the packs that wait, and the file that keeps the present state.
func (r *restorer) room() error {
	need := map[uint64]int64{}
	free := map[uint64]int64{}
	add := func(dir string, n int64) error {
		v, err := r.s.opts.Volume(dir)
		if err != nil {
			return err
		}
		need[v.ID] += n
		free[v.ID] = v.Free
		return nil
	}
	for _, it := range r.items {
		files, rest := it.sizes()
		if it.here != HereNone && !r.toCloud(it) {
			rest += it.root.StreamBytes // as an estimate of the present state
		}
		if err := errors.Join(add(cmp.Or(it.path, r.s.ws.Root(), home.Base()), files), add(home.Base(), rest)); err != nil {
			return err
		}
	}
	for id, n := range need {
		if n > free[id] {
			return &Fault{Code: CodeNoSpace, NeedBytes: n, FreeBytes: free[id],
				Message: fmt.Sprintf("this restore needs %s on the disk, and %s is free", sizeText(n), sizeText(free[id]))}
		}
	}
	return nil
}

// sizes gives the bytes that go to the folder of the workspace, and to the Trebi home.
func (it *restoreItem) sizes() (files, rest int64) {
	var off int64
	for _, f := range it.files {
		at := off
		off += f.Stream
		if !slices.ContainsFunc(it.cuts, func(c cut) bool { return c.off <= at && at < c.end }) {
			continue
		}
		switch {
		case strings.HasPrefix(f.Name, "workspace/"):
			files += f.Size
		case strings.HasPrefix(f.Name, "tables/"):
			rest += rowCopies * f.Size
		default:
			rest += f.Size
		}
	}
	return files, rest + int64(it.peak(it.cuts))*format.PackTarget
}

// each puts one set back.
func (r *restorer) each(ctx context.Context, w *work, set Set) error {
	if set.Kind == moves.KindMachine {
		return restoreFault(r.machine(ctx, w, r.items[set.Set]))
	}
	return restoreFault(r.workspace(ctx, w, r.items[set.Set]))
}

// machine adds what this machine does not have of the set of another one.
func (r *restorer) machine(ctx context.Context, w *work, it *restoreItem) (err error) {
	var set *moves.MachineSet
	err = r.get(ctx, w, it, func(ctx context.Context, archive io.Reader) (err error) {
		set, err = moves.StageMachine(ctx, archive)
		return err
	})
	if set != nil {
		defer func() { err = errors.Join(err, set.Close()) }()
	}
	if err != nil {
		return err
	}
	if err := ctx.Err(); err != nil {
		return err
	}
	ctx = context.WithoutCancel(ctx) // a stop of the operation comes too late now
	w.update(ctx, func(op *Op) { op.Phase = PhaseReplace })
	got, addErr := set.Apply(ctx, r.s.st, r.s.opts.Connections)
	needs := restoreNeeds{Phones: set.Phones}
	for _, c := range append(got.Added, got.Taken...) {
		needs.Check.Connectors = append(needs.Check.Connectors, machines.NeedConnector{ID: c.ID, Slug: c.Slug, Title: c.Title})
	}
	for _, c := range got.Taken {
		needs.Taken = append(needs.Taken, c.Slug)
	}
	text, err := needs.text()
	if err != nil {
		return errors.Join(addErr, err)
	}
	now := r.s.stamp()
	_, err = r.s.st.DB().ExecContext(ctx, `INSERT INTO backup_restores (id, op_id, workspace_id, snapshot, phase, needs_json, created_at, ended_at) VALUES (?, ?, ?, ?, ?, ?, ?, ?)`,
		w.op.ID+"-"+it.set.Set, w.op.ID, it.set.Set, it.id, moves.PhaseDone, text, now, now)
	return errors.Join(addErr, err)
}

// workspace puts one workspace back. An error leaves it as it was.
func (r *restorer) workspace(ctx context.Context, w *work, it *restoreItem) error {
	// From here, no run and no chat of the workspace starts.
	back, err := moves.BeginRestore(ctx, r.s.st, r.s.ws, moves.RestoreOptions{
		WorkspaceID: it.set.Set, OpID: w.op.ID, Snapshot: it.id, Parts: it.only, Schedules: r.s.opts.Schedules, Fail: r.s.opts.FailRestore,
	})
	if err != nil {
		return err
	}
	x := &restoring{restorer: r, w: w, it: it, back: back}
	if err = errors.Join(r.same(ctx, it), x.prepare(ctx)); err == nil {
		err = x.change(context.WithoutCancel(ctx)) // a stop of the operation comes too late now
	}
	if err != nil {
		return x.undo(context.WithoutCancel(ctx), err)
	}
	return nil
}

// restoring is the restore of one workspace.
type restoring struct {
	*restorer
	w       *work
	it      *restoreItem
	back    *moves.Restore
	pause   pauses.Pause
	mine    bool   // this restore made the pause
	release func() // ends the hold of the apps
	applied bool   // Apply ended the restore
}

// prepare saves the present state and gets the backup next to it.
func (x *restoring) prepare(ctx context.Context) error {
	if err := x.hold(ctx); err != nil {
		return err
	}
	if err := errors.Join(x.free(ctx, x.it, false), x.step("free")); err != nil {
		return err
	}
	if err := errors.Join(x.saveFirst(ctx, x.w, x.it, x.back), x.step("saved")); err != nil {
		return err
	}
	var err error
	if x.release, err = x.s.opts.Apps.Hold(ctx, x.it.set.Set); err != nil {
		return err
	}
	if err := errors.Join(x.get(ctx, x.w, x.it, x.back.Stage), x.step("get")); err != nil {
		return err
	}
	return errors.Join(x.free(ctx, x.it, true), ctx.Err())
}

// change puts the backup in the place of the workspace.
func (x *restoring) change(ctx context.Context) error {
	x.w.update(ctx, func(op *Op) { op.Phase = PhaseReplace })
	unlock, err := x.s.opts.Apps.LockData(ctx, x.it.set.Set)
	if err != nil {
		return err
	}
	res, err := x.replace(ctx)
	unlock()
	if err != nil {
		return err
	}
	x.after(ctx, res)
	x.release()
	return nil
}

// replace takes the workspace from the other machine and puts the backup in.
// In this order, no time has two machines that both work, and an error of the
// cloud changes nothing. The messages for the workspace wait for its rows.
func (x *restoring) replace(ctx context.Context) (*moves.ImportResult, error) {
	if x.it.here != HereLive || x.it.take {
		defer x.s.opts.Cloud.HoldIngress()()
		n := restoreNeeds{Hooks: len(x.back.Hooks()), Addresses: x.back.Addresses()}
		if x.it.take {
			if err := x.takeOver(ctx, &n); err != nil {
				return nil, err
			}
		}
		if x.it.here != HereLive {
			x.back.DropCloud(n.Addresses > 0, n.Hooks > 0 && n.Hooks == len(x.back.Hooks()))
		}
		if err := errors.Join(x.needs(ctx, n), x.step("taken")); err != nil {
			return nil, err
		}
	}
	x.applied = true
	res, err := x.back.Apply(ctx)
	if err != nil && x.it.take {
		err = fmt.Errorf("%s belongs to this machine now, but its backup did not go in. Try again: %w", x.it.set.Name, err)
	}
	return res, err
}

// takeOver makes this machine the owner of the workspace. n gets what did not come.
func (x *restoring) takeOver(ctx context.Context, n *restoreNeeds) error {
	hooks := x.back.Hooks()
	if x.it.here == HereLive { // its own webhooks stay
		rows, err := x.s.st.DB().QueryContext(ctx, `SELECT id FROM cloud_hooks WHERE workspace_id = ? ORDER BY created_at DESC`, x.it.set.Set)
		if err != nil {
			return err
		}
		if hooks, err = texts(rows); err != nil {
			return err
		}
		n.Hooks, n.Addresses = len(hooks), 0
	}
	if err := x.back.Taking(ctx); err != nil {
		return err
	}
	got, err := x.s.opts.Cloud.TakeWorkspace(ctx, x.it.set.Set, hooks)
	var gone *cloudlink.APIError
	switch {
	case errors.As(err, &gone) && gone.Status == http.StatusNotFound:
		return nil // no machine of the account had it
	case err != nil:
		return fmt.Errorf("Trebi Cloud did not give %s to this machine: %w", x.it.set.Name, err) //nolint:staticcheck // the name of the product
	case len(got.From) == 0: // a second try: this machine has them
		n.Hooks, n.Addresses = 0, 0
	default:
		n.Hooks, n.Addresses = max(0, n.Hooks-got.Hooks), max(0, n.Addresses-got.Addresses)
	}
	return nil
}

// needs keeps what the workspace needs on a machine that did not have it.
func (x *restoring) needs(ctx context.Context, n restoreNeeds) error {
	if c := x.back.Manifest().Needs; c != nil {
		n.Check = *c
	}
	text, err := n.text()
	if err != nil {
		return err
	}
	return x.back.SetNeeds(ctx, text)
}

// undo ends a restore that did not run to its end. cause is its error.
func (x *restoring) undo(ctx context.Context, cause error) error {
	if !x.applied {
		cause = errors.Join(cause, x.back.Abort(cause))
	} else if open, err := moves.Restoring(ctx, x.s.st, x.it.set.Set); open || err != nil {
		return cause // the old state is not back: the next start of Trebi tries again, and nothing works there until then
	}
	if x.release != nil {
		x.release()
	}
	if x.mine {
		cause = errors.Join(cause, x.resume(ctx))
	}
	return cause
}

// after ends a restore that is done, so a fault here is a log line.
func (x *restoring) after(ctx context.Context, res *moves.ImportResult) {
	log := x.s.log.With("workspace_id", x.it.set.Set)
	if err := x.s.opts.Apps.Adopt(ctx, x.it.set.Set); err != nil {
		log.WarnContext(ctx, "backup.restore", "step", "apps", "err", err)
	}
	if x.req.KeepPaused != nil && !*x.req.KeepPaused && x.pause.Source == pauses.SourceRestore {
		if err := x.resume(ctx); err != nil {
			log.WarnContext(ctx, "backup.restore", "step", "resume", "err", err)
		}
	}
	if x.it.only == nil {
		if err := x.s.remember(ctx, x.it.saved); err != nil {
			log.WarnContext(ctx, "backup.restore", "step", "index", "err", err) // the next backup sends all of it
		}
	}
	log.InfoContext(ctx, "backup.restore", "path", res.Path, "files", res.Files)
}

func (r *restorer) step(name string) error {
	if r.s.opts.FailRestore == nil {
		return nil
	}
	return r.s.opts.FailRestore(name)
}

// hold pauses the jobs of the workspace. A pause that is there stays, and it
// is not the one of this restore.
func (x *restoring) hold(ctx context.Context) error {
	active, err := x.s.opts.Pauses.Active(ctx)
	if err != nil {
		return err
	}
	i := slices.IndexFunc(active, func(p pauses.Pause) bool { return p.Scope == pauses.ScopeWorkspace && p.Target == x.it.set.Set })
	if i >= 0 {
		x.pause = active[i]
		return nil
	}
	x.pause, _, err = x.s.opts.Pauses.Set(ctx, pauses.SetOpts{
		Scope: pauses.ScopeWorkspace, Target: x.it.set.Set, Source: pauses.SourceRestore, CreatedBy: pauses.CreatedByTrebi,
		Note: "Restored from the backup of " + x.it.root.TakenAt.Local().Format(time.DateOnly),
	})
	if err != nil {
		return err
	}
	x.mine = true
	return x.back.SetPause(ctx, x.pause.ID)
}

func (x *restoring) resume(ctx context.Context) error {
	_, err := x.s.opts.Pauses.Resume(ctx, x.pause.ID)
	return err
}

// working lists the runs and the chats that work in a workspace. only names
// paths in the workspace: then it lists the runs of the jobs in them. A run
// with no job counts for each path, because it can write to all of them.
func (s *Service) working(ctx context.Context, wsID string, only ...string) (runs, chats []string, err error) {
	err = s.each(ctx, func(rows *sql.Rows) error {
		var id, root, file string
		if err := rows.Scan(&id, &root, &file); err != nil {
			return err
		}
		rel, rerr := filepath.Rel(root, file)
		in := func(p string) bool { return strings.HasPrefix(filepath.ToSlash(rel), p+"/") }
		if len(only) == 0 || file == "" || rerr != nil || slices.ContainsFunc(only, in) {
			runs = append(runs, id)
		}
		return nil
	}, `SELECT r.id, COALESCE(w.path, ''), COALESCE(j.path, '') FROM runs r LEFT JOIN workspaces w ON w.id = r.workspace_id
		LEFT JOIN job_index j ON j.id = r.job_id WHERE r.workspace_id = ? AND r.status = 'running'`, wsID)
	if err != nil || len(only) > 0 {
		return runs, nil, err
	}
	rows, err := s.st.DB().QueryContext(ctx, `SELECT conversation_id FROM assistant_sessions WHERE workspace_id = ? AND status IN ('starting', 'running', 'waiting')`, wsID)
	if err != nil {
		return nil, nil, err
	}
	chats, err = texts(rows)
	return runs, chats, err
}

// idle refuses a workspace that works.
func (r *restorer) idle(ctx context.Context, it *restoreItem) error {
	runs, chats, err := r.s.working(ctx, it.set.Set, it.only...)
	if n := len(runs) + len(chats); err == nil && n > 0 {
		return &Fault{Code: CodeBusy, Runs: n, Message: fmt.Sprintf("%s works now: %d runs or chats did not end", it.set.Name, n)}
	}
	return err
}

// free makes sure that nothing works in the workspace. With last, it also ends
// the chats that wait for a message: their history changes.
func (r *restorer) free(ctx context.Context, it *restoreItem, last bool) error {
	if r.req.StopRuns {
		runs, chats, err := r.s.working(ctx, it.set.Set, it.only...)
		for _, id := range runs {
			err = errors.Join(err, r.s.opts.Runs.Kill(ctx, id))
		}
		for _, id := range chats {
			err = errors.Join(err, r.s.opts.Chats.Close(ctx, id))
		}
		if err != nil {
			return err
		}
	}
	if err := r.idle(ctx, it); err != nil || !last || it.only != nil {
		return err
	}
	rows, err := r.s.st.DB().QueryContext(ctx, `SELECT conversation_id FROM assistant_sessions WHERE workspace_id = ? AND status <> 'closed'`, it.set.Set)
	if err != nil {
		return err
	}
	chats, err := texts(rows)
	for _, id := range chats {
		err = errors.Join(err, r.s.opts.Chats.Close(ctx, id))
	}
	return err
}

// toCloud tells that the present state of a workspace goes to the cloud first.
func (r *restorer) toCloud(it *restoreItem) bool {
	if it.here != HereLive || r.s.opts.Cloud.DeviceID() == "" || !r.s.opts.Entitled() || !r.s.enabled() {
		return false
	}
	_, err := os.Stat(it.path)
	return err == nil
}

// saveFirst backs up the present state. When the cloud does not take it, a
// file on this machine keeps it, and the newest one of each workspace stays.
func (r *restorer) saveFirst(ctx context.Context, w *work, it *restoreItem, back *moves.Restore) error {
	if it.here == HereNone {
		return nil
	}
	set := it.set
	if it.here == HereLive {
		sets, err := r.s.sets(ctx)
		if err != nil {
			return err
		}
		if i := slices.IndexFunc(sets, func(x Set) bool { return x.Set == set.Set }); i >= 0 {
			set = sets[i]
		}
	}
	w.setFirst(true)
	defer w.setFirst(false)
	if set.On && r.toCloud(it) {
		err := r.save.send(ctx, w, set)
		if err == nil {
			var id string
			if err := r.s.st.DB().QueryRowContext(ctx, `SELECT last_snapshot FROM backup_sets WHERE set_id = ?`, set.Set).Scan(&id); err != nil {
				return err
			}
			return back.SetBefore(ctx, id)
		}
		if ctx.Err() != nil {
			return err
		}
		r.s.log.WarnContext(ctx, "backup.restore", "step", "backup_first", "set", set.Set, "err", err)
	}
	return r.keepFile(ctx, w, set, it.path, back)
}

// keepFile saves the present state to a file of this machine.
func (r *restorer) keepFile(ctx context.Context, w *work, set Set, dir string, back *moves.Restore) error {
	// A folder that is gone gives a backup with the history only.
	if _, err := os.Stat(dir); errors.Is(err, fs.ErrNotExist) {
		if err := os.MkdirAll(dir, 0o755); err != nil {
			return err
		}
	}
	path := home.BeforeRestorePath(set.Set, r.s.opts.Now())
	if err := r.s.saveFile(ctx, w, set, path); err != nil {
		return fmt.Errorf("the present state of %s cannot be saved: %w", set.Name, err)
	}
	if err := back.SetBefore(ctx, path); err != nil {
		return err
	}
	older, err := filepath.Glob(filepath.Join(filepath.Dir(path), set.Set+" *"))
	for _, p := range older {
		if p != path {
			err = errors.Join(err, os.Remove(p))
		}
	}
	return err
}

// get reads the backup into stage.
func (r *restorer) get(ctx context.Context, w *work, it *restoreItem, stage func(context.Context, io.Reader) error) error {
	w.pass(ctx, PhaseGet)
	list, _ := it.used(it.cuts)
	it.src.expect(list)
	pr, pw := io.Pipe()
	sent := make(chan error, 1)
	go func() { // ends with the copy; a close of pr ends the copy early
		err := it.copy(ctx, pw, it.cuts, func(n int) { w.read(ctx, n) })
		if err == nil && it.only != nil {
			_, err = pw.Write(make([]byte, 1024)) // the end of the tar
		}
		if err == nil {
			w.update(ctx, func(op *Op) { op.Phase = PhaseCheck })
		}
		_ = pw.CloseWithError(err) // it always gives nil
		sent <- err
	}()
	err := stage(ctx, pr)
	if err == nil {
		_, err = io.Copy(io.Discard, pr) // the last pieces can be damaged too
	}
	_ = pr.CloseWithError(io.ErrClosedPipe) // it always gives nil
	if sentErr := <-sent; sentErr != nil && !errors.Is(sentErr, io.ErrClosedPipe) {
		return sentErr
	}
	return err
}

// setFirst marks the backup of the present state in a restore.
func (w *work) setFirst(on bool) {
	w.mu.Lock()
	defer w.mu.Unlock()
	w.first = on
}

// restoreFault gives the reason of a restore that did not run.
func restoreFault(err error) error {
	switch {
	case errors.Is(err, moves.ErrNewer):
		return &Fault{Code: CodeNewerVersion, Message: "a newer Trebi made this backup. Update Trebi on this machine first"}
	case errors.Is(err, format.ErrOtherKey):
		return ErrKeyMismatch
	case errors.Is(err, format.ErrNotBackup):
		return &Fault{Code: CodeBadBackup, Message: err.Error()}
	case errors.Is(err, store.ErrSchemaTooOld):
		return &Fault{Code: CodeBadBackup, Message: "the Trebi that made this backup is too old for this one"}
	case errors.Is(err, moves.ErrVersion), damaged(err):
		return &Fault{Code: CodeBadBackup, Message: "a part of this backup is missing or damaged"}
	}
	return err
}

// RecoverRestores ends the restores that a stop of Trebi cut, before any
// worker starts: each workspace is as it was before, or as in the backup.
func (s *Service) RecoverRestores(ctx context.Context) error {
	cut, err := moves.RecoverRestores(ctx, s.st)
	for _, c := range cut {
		s.log.InfoContext(ctx, "backup.restore", "step", "recover", "op_id", c.OpID, "workspace_id", c.WorkspaceID, "done", c.Done)
		if !c.Done && c.PauseID != "" {
			_, perr := s.opts.Pauses.Resume(ctx, c.PauseID)
			err = errors.Join(err, perr)
		}
		if c.Done {
			err = errors.Join(err, s.itemDone(ctx, c.OpID, c.WorkspaceID))
		}
	}
	return err
}

// itemDone corrects the state of an operation that stopped after the last
// step of a restore.
func (s *Service) itemDone(ctx context.Context, opID, set string) error {
	var op Op
	if err := op.load(ctx, s.st.DB(), opID); err != nil {
		return err
	}
	all := true
	for i := range op.Items {
		if op.Items[i].Set == set {
			op.Items[i].State, op.Items[i].Error = OpDone, nil
		}
		all = all && op.Items[i].State == OpDone
	}
	if all {
		now := s.opts.Now().UTC().Truncate(time.Second)
		op.State, op.Phase, op.EndedAt, op.DoneBytes = OpDone, PhaseDone, &now, op.TotalBytes
	}
	return s.st.WithTx(ctx, op.save)
}
