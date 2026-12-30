package moves

import (
	"archive/tar"
	"cmp"
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"time"

	"github.com/trebi-ai/trebi/internal/home"
	"github.com/trebi-ai/trebi/internal/platform"
	"github.com/trebi-ai/trebi/internal/schedule"
	"github.com/trebi-ai/trebi/internal/secrets"
	"github.com/trebi-ai/trebi/internal/store"
	"github.com/trebi-ai/trebi/internal/workspaces"
)

// Phases of a restore. The phase in the store is the one truth after a crash:
// before restoreSwap nothing changed, in restoreSwap the old state comes back,
// and with PhaseDone the new state stays.
const (
	restoreOpen = "open"
	restoreTake = "take" // the cloud can call this machine the owner already
	restoreSwap = "swap"
)

// ErrPlace is a workspace folder that a restore cannot change over.
var ErrPlace = errors.New("this folder cannot be restored in place")

// RestoreOptions names what a restore puts back.
type RestoreOptions struct {
	WorkspaceID, OpID, Snapshot string
	// Parts are the paths in the workspace that change over, such as
	// agents/<name>. Nil: all of the workspace. With parts, the rows of the
	// workspace stay, but for the state of the named agents.
	Parts     []string
	Schedules *schedule.Service
	Fail      func(step string) error // tests only: a fault at a step
}

// Restore puts one workspace back from an archive of a backup. Its row blocks
// the runs of the workspace from BeginRestore to the end of Apply or Abort.
type Restore struct {
	u unpacker
	s *staged
}

// restoreRow is the row of a restore in backup_restores.
type restoreRow struct {
	st    *store.Store
	id    string
	ws    string
	parts []string
	here  bool   // the workspace has a row here
	live  bool   // and it is not an archived copy
	took  bool   // the cloud calls this machine the owner now
	real  string // its folder, with no link in the path

	noAddress, noHooks bool // they did not come with the workspace
}

// BeginRestore starts a restore. Nothing changes for the workspace yet.
func BeginRestore(ctx context.Context, st *store.Store, ws *workspaces.Service, o RestoreOptions) (*Restore, error) {
	busy, err := Restoring(ctx, st, o.WorkspaceID)
	if err != nil {
		return nil, err
	}
	if busy {
		return nil, fmt.Errorf("%w: an earlier restore did not end. Start Trebi again", ErrPlace)
	}
	if busy, err = unfinished(ctx, st.DB(), o.WorkspaceID); err != nil || busy {
		return nil, cmp.Or(err, ErrInFlight)
	}
	r := &Restore{u: unpacker{st: st, ws: ws, schedules: o.Schedules, home: home.Base(), secrets: secrets.HomeDir(), fail: o.Fail,
		restore: &restoreRow{st: st, id: "rs_" + randHex(8), ws: o.WorkspaceID, parts: o.Parts}}}
	_, err = st.DB().ExecContext(ctx, `INSERT INTO backup_restores (id, op_id, workspace_id, snapshot, phase, created_at) VALUES (?, ?, ?, ?, ?, ?)`,
		r.u.restore.id, o.OpID, o.WorkspaceID, o.Snapshot, restoreOpen, time.Now().UTC().Format(time.RFC3339))
	return r, err
}

// Restoring reports a workspace with a restore that did not end.
func Restoring(ctx context.Context, st *store.Store, wsID string) (bool, error) {
	var n int
	err := st.DB().QueryRowContext(ctx, `SELECT COUNT(*) FROM backup_restores WHERE workspace_id = ? AND ended_at = ''`, wsID).Scan(&n)
	return n > 0, err
}

// SetBefore keeps where the backup of the present state is.
func (r *Restore) SetBefore(ctx context.Context, where string) error {
	return r.u.restore.set(ctx, `"before" = ?`, where)
}

// SetPause keeps the pause that this restore made, so the next start of Trebi
// can end it when the restore did not get to its end.
func (r *Restore) SetPause(ctx context.Context, id string) error {
	return r.u.restore.set(ctx, `pause_id = ?`, id)
}

// SetNeeds keeps what the workspace needs on this machine.
func (r *Restore) SetNeeds(ctx context.Context, needs string) error {
	return r.u.restore.set(ctx, `needs_json = ?`, needs)
}

// Manifest is the manifest of the staged archive.
func (r *Restore) Manifest() Manifest { return r.s.m }

// Addresses counts the mail addresses of the archive.
func (r *Restore) Addresses() int { return r.s.addresses }

// Stage reads the archive next to the workspace and makes the old work safe:
// after it, no row of the archive starts a run or sends a message.
// An error ends the restore.
func (r *Restore) Stage(ctx context.Context, archive io.Reader) (err error) {
	r.s, err = r.u.stage(ctx, archive)
	return err
}

// Hooks gives the ids of the webhooks of the archive.
func (r *Restore) Hooks() []string { return r.s.hooks }

// DropCloud leaves out the mail address, or the webhooks, that did not come
// with the workspace. An address of a mail server of the user stays.
func (r *Restore) DropCloud(address, hooks bool) {
	r.u.restore.noAddress, r.u.restore.noHooks = address, hooks
}

// Taking tells that the cloud can call this machine the owner from now on.
func (r *Restore) Taking(ctx context.Context) error {
	r.u.restore.took = true
	return r.u.restore.set(ctx, `phase = ?`, restoreTake)
}

// Apply changes the workspace over. An error leaves it as it was.
func (r *Restore) Apply(ctx context.Context) (*ImportResult, error) { return r.u.apply(ctx, r.s) }

// Abort ends a restore that did not get to Apply, and removes its stage.
func (r *Restore) Abort(cause error) error { return r.u.restore.end(r.u.home, cause.Error()) }

func (r *restoreRow) set(ctx context.Context, sets string, args ...any) error {
	_, err := r.st.DB().ExecContext(ctx, `UPDATE backup_restores SET `+sets+` WHERE id = ?`, append(args, r.id)...)
	return err
}

// Names of the folders of a restore. They are next to the place, so a rename
// stays on one volume, and only a path with such a name is ever deleted.
func (r *restoreRow) staged(place string) string { return r.beside(place, ".trebi-restore-") }
func (r *restoreRow) old(place string) string    { return r.beside(place, ".trebi-old-") }

func (r *restoreRow) beside(place, mark string) string {
	return filepath.Join(filepath.Dir(place), "."+filepath.Base(place)+mark+r.id)
}

// places are the paths in the workspace that change over.
func (r *restoreRow) places() []string {
	if r.parts == nil {
		return []string{"."}
	}
	out := make([]string, len(r.parts))
	for i, p := range r.parts {
		out[i] = filepath.FromSlash(p)
	}
	return out
}

func (r *restoreRow) spool(base string) string {
	return filepath.Join(base, filepath.Base(home.TmpDir()), "restore-"+r.id)
}

// restorePlaces finds the folder of the workspace and makes the stage.
func (u *unpacker) restorePlaces(ctx context.Context, m Manifest) error {
	r := u.restore
	if m.Workspace.ID != r.ws {
		return fmt.Errorf("%w: it holds another workspace", ErrVersion)
	}
	err := u.st.DB().QueryRowContext(ctx, `SELECT path, archived_at IS NULL FROM workspaces WHERE id = ?`, r.ws).Scan(&u.final, &r.live)
	r.here = err == nil
	switch {
	case r.here:
		err = u.presentPlace()
	case errors.Is(err, sql.ErrNoRows) && r.parts != nil:
		return fmt.Errorf("%w: the workspace is not on this machine", ErrPlace)
	case errors.Is(err, sql.ErrNoRows):
		u.final, err = u.freeFolder(filepath.Base(m.Workspace.Path))
		r.real = u.final
	}
	if err != nil {
		return err
	}
	u.dest, u.spool = r.staged(r.real), r.spool(u.home)
	// The row has the place of the stage before the folder is there, so a start after a crash finds it.
	c, err := json.Marshal([]rename{{From: u.dest, To: r.real}})
	if err != nil {
		return err
	}
	if err := r.set(ctx, `swaps_json = ?`, string(c)); err != nil {
		return err
	}
	if err := os.MkdirAll(filepath.Dir(u.dest), 0o755); err != nil {
		return err
	}
	mode := fs.FileMode(0o755)
	if info, err := os.Stat(r.real); err == nil {
		mode = info.Mode().Perm()
	}
	if err := os.Mkdir(u.dest, mode|0o700); err != nil {
		return err
	}
	return os.MkdirAll(u.spool, 0o700)
}

// presentPlace checks the folder that goes. A folder that is gone comes back.
func (u *unpacker) presentPlace() error {
	r := u.restore
	real, err := filepath.EvalSymlinks(u.final)
	if errors.Is(err, fs.ErrNotExist) {
		r.real = u.final
		return nil
	}
	if err != nil {
		return err
	}
	r.real = real
	info, err := os.Stat(real)
	if err != nil {
		return err
	}
	if !info.IsDir() {
		return fmt.Errorf("%w: %s is not a folder", ErrPlace, u.final)
	}
	own, err := platform.VolumeOf(real)
	if err != nil {
		return err
	}
	parent, err := platform.VolumeOf(filepath.Dir(real))
	if err != nil {
		return err
	}
	if own.ID != parent.ID {
		return fmt.Errorf("%w: %s is a volume of its own. Move the workspace to a folder first", ErrPlace, u.final)
	}
	base, err := filepath.EvalSymlinks(u.home)
	if err != nil {
		return err
	}
	for _, part := range r.places() {
		if rel, err := filepath.Rel(filepath.Join(real, part), base); err == nil && filepath.IsLocal(rel) {
			return fmt.Errorf("%w: %s holds the files of Trebi", ErrPlace, filepath.Join(u.final, part))
		}
	}
	return nil
}

// freeFolder names a folder under workspaces.root that nothing uses.
func (u *unpacker) freeFolder(base string) (string, error) {
	dest, err := u.pickFolder(base)
	if err != nil {
		return "", err
	}
	return dest, os.Remove(dest) // the change-over makes it
}

// writeAppData writes a file of the data folder of an app next to its place.
// rel is <id>/data or <id>/data/…
func (u *unpacker) writeAppData(r io.Reader, h *tar.Header, apps, rel string) error {
	id, rest, _ := strings.Cut(rel, "/")
	if !slices.Contains(u.apps, id) {
		u.apps = append(u.apps, id)
	}
	rest = strings.TrimPrefix(strings.TrimPrefix(rest, "data"), "/")
	root := u.restore.staged(u.appData(apps, id))
	if rest == "" {
		return os.MkdirAll(root, 0o700)
	}
	return u.writeFile(r, h, root, rest)
}

func (u *unpacker) appData(apps, id string) string {
	return filepath.Join(u.home, filepath.FromSlash(apps), id, "data")
}

// renames lists the change-over of the folders, in order: for each place the
// present one goes and the staged one comes. Then what no backup holds moves
// from the old folder to the new one.
func (u *unpacker) renames(ctx context.Context, m Manifest) ([]rename, error) {
	r := u.restore
	var out []rename
	add := func(place, staged, old string) error {
		if _, err := os.Lstat(staged); errors.Is(err, fs.ErrNotExist) {
			return fmt.Errorf("%w: it has no %s", ErrVersion, filepath.Base(place))
		} else if err != nil {
			return err
		}
		_, err := os.Lstat(place)
		if err == nil {
			out = append(out, rename{From: place, To: old})
		} else if !errors.Is(err, fs.ErrNotExist) {
			return err
		}
		out = append(out, rename{From: staged, To: place})
		return nil
	}
	left, err := u.leftOut(ctx, m)
	if err != nil {
		return nil, err
	}
	old := r.old(r.real)
	for _, part := range r.places() {
		if !filepath.IsLocal(part) {
			return nil, fmt.Errorf("%w: path %q", ErrVersion, part)
		}
		if part != "." {
			for _, dir := range []string{old, r.real} {
				if err := os.MkdirAll(filepath.Dir(filepath.Join(dir, part)), 0o755); err != nil {
					return nil, err
				}
			}
		}
		if err := add(filepath.Join(r.real, part), filepath.Join(u.dest, part), filepath.Join(old, part)); err != nil {
			return nil, err
		}
		keep, err := u.keeps(part, old, left)
		if err != nil {
			return nil, err
		}
		out = append(out, keep...)
	}
	for _, id := range u.apps {
		data := u.appData(homeDirs()[5], id)
		if err := add(data, r.staged(data), r.old(data)); err != nil {
			return nil, err
		}
	}
	return out, nil
}

// leftOut gives the paths that a backup of that day or of today leaves out.
func (u *unpacker) leftOut(ctx context.Context, m Manifest) ([]string, error) {
	now, err := strs(ctx, u.st.DB(), `SELECT path FROM backup_left_out WHERE workspace_id = ?`, u.restore.ws)
	return append(now, m.LeftOut...), err
}

// keeps moves what no backup holds of one part from the old folder to the new one.
func (u *unpacker) keeps(part, old string, left []string) ([]rename, error) {
	r := u.restore
	var out []rename
	err := filepath.WalkDir(filepath.Join(r.real, part), func(pth string, d fs.DirEntry, err error) error {
		if errors.Is(err, fs.ErrNotExist) {
			return nil
		}
		if err != nil {
			return err
		}
		rel, err := filepath.Rel(r.real, pth)
		if err != nil {
			return err
		}
		mine := slices.Contains(left, filepath.ToSlash(rel))
		if !mine && !madeAgain(pth, d) {
			return nil
		}
		to, err := u.keepAt(rel, mine)
		if err != nil {
			return err
		}
		if to != "" {
			out = append(out, rename{From: filepath.Join(old, rel), To: to})
		}
		if d.IsDir() {
			return filepath.SkipDir
		}
		return nil
	})
	return out, err
}

// keepAt gives the place in the new folder for a path that no backup holds, or
// "" to drop it. What the user leaves out always stays: with a restored file
// at its path, it gets another name. A folder that a program makes again needs
// its parent folder.
func (u *unpacker) keepAt(rel string, mine bool) (string, error) {
	real := u.restore.real
	parent, taken, err := look(u.dest, rel)
	switch {
	case err != nil:
		return "", err
	case mine && (taken || parent == blocked):
		return filepath.Join(real, strings.ReplaceAll(rel, string(filepath.Separator), "-")+".before-"+u.restore.id), nil
	case mine:
		return filepath.Join(real, rel), os.MkdirAll(filepath.Dir(filepath.Join(u.dest, rel)), 0o755)
	case taken || parent != present:
		return "", nil
	}
	return filepath.Join(real, rel), nil
}

// Answers of look for the folder of a path.
const (
	present = iota
	missing
	blocked // a file or a link is in the way
)

// done reports if the rename ran. Asked in the order of the change, it is
// false for the first one that did not run.
func (r rename) done() bool {
	if _, err := os.Lstat(r.To); err != nil {
		return false
	}
	if strings.Contains(r.To, ".trebi-old-") {
		return true // From can be there again: the staged one
	}
	_, err := os.Lstat(r.From)
	return errors.Is(err, fs.ErrNotExist)
}

// swap writes the change to the row, on the disk, before its first step.
func (r *restoreRow) swap(ctx context.Context, c change) error {
	args := make([]any, 0, 5)
	for _, v := range []any{c.Renames, c.Files, c.Secrets} {
		b, err := json.Marshal(v)
		if err != nil {
			return err
		}
		args = append(args, string(b))
	}
	args = append(args, restoreSwap, r.id)
	return r.st.WithDurableTx(ctx, func(tx *sql.Tx) error {
		_, err := tx.ExecContext(ctx, `UPDATE backup_restores SET swaps_json = ?, created_files_json = ?, secrets_json = ?, phase = ? WHERE id = ?`, args...)
		return err
	})
}

// commit ends the change in the transaction of the rows. A workspace that is
// new here keeps the choices of what to leave out, and no address that another
// machine gets.
func (r *restoreRow) commit(ctx context.Context, tx *sql.Tx, m Manifest) error {
	if r.noAddress {
		for _, q := range []string{
			`DELETE FROM main.email_addresses WHERE workspace_id = ?1 AND local_part IN (SELECT local_part FROM main.cloud_addresses WHERE workspace_id = ?1)`,
			`DELETE FROM main.cloud_addresses WHERE workspace_id = ?1`,
		} {
			if _, err := tx.ExecContext(ctx, q, r.ws); err != nil {
				return err
			}
		}
	}
	if r.noHooks {
		if _, err := tx.ExecContext(ctx, `DELETE FROM main.cloud_hooks WHERE workspace_id = ?`, r.ws); err != nil {
			return err
		}
	}
	if !r.here {
		for _, p := range m.LeftOut {
			if _, err := tx.ExecContext(ctx, `INSERT OR IGNORE INTO backup_left_out (workspace_id, path) VALUES (?, ?)`, r.ws, p); err != nil {
				return err
			}
		}
	}
	_, err := tx.ExecContext(ctx, `UPDATE backup_restores SET phase = ? WHERE id = ?`, PhaseDone, r.id)
	return err
}

func (r *restoreRow) isDone(ctx context.Context) (bool, error) {
	var phase string
	err := r.st.DB().QueryRowContext(ctx, `SELECT phase FROM backup_restores WHERE id = ?`, r.id).Scan(&phase)
	return phase == PhaseDone, err
}

// end removes the folders of the restore and closes its row. cause is empty
// after a change-over: then the old folders go too.
func (r *restoreRow) end(base, cause string) error {
	ctx := context.Background() // it also runs after a cancel
	var swaps string
	if err := r.st.DB().QueryRowContext(ctx, `SELECT swaps_json FROM backup_restores WHERE id = ?`, r.id).Scan(&swaps); err != nil {
		return err
	}
	var list []rename
	if err := json.Unmarshal([]byte(swaps), &list); err != nil {
		return err
	}
	// Before a change-over, the row names no app folder yet.
	apps, err := filepath.Glob(filepath.Join(base, filepath.FromSlash(homeDirs()[5]), "*", ".data.trebi-*-"+r.id))
	if err != nil {
		return err
	}
	for _, p := range apps {
		list = append(list, rename{From: p})
	}
	errs := []error{os.RemoveAll(r.spool(base))}
	for _, sw := range list {
		for _, p := range []string{sw.From, sw.To} {
			dir := r.own(p)
			if dir == "" {
				continue
			}
			mark := strings.LastIndex(dir, ".trebi-")
			errs = append(errs, os.RemoveAll(dir[:mark]+".trebi-restore-"+r.id))
			if old := dir[:mark] + ".trebi-old-" + r.id; cause == "" {
				errs = append(errs, os.RemoveAll(old))
			} else {
				removeEmpty(old)
			}
		}
	}
	if err := errors.Join(errs...); err != nil {
		return err
	}
	return r.set(ctx, `error = ?, ended_at = ?`, cause, time.Now().UTC().Format(time.RFC3339))
}

// own gives the folder of this restore that holds the path p, or "".
func (r *restoreRow) own(p string) string {
	for ; p != "" && p != filepath.Dir(p); p = filepath.Dir(p) {
		if b := filepath.Base(p); strings.HasSuffix(b, ".trebi-restore-"+r.id) || strings.HasSuffix(b, ".trebi-old-"+r.id) {
			return p
		}
	}
	return ""
}

// CutRestore is a restore that a stop of Trebi cut. Done tells that its state stays.
type CutRestore struct {
	OpID, WorkspaceID, PauseID string
	Done                       bool
}

// RecoverRestores ends the restores that a stop of Trebi cut: the old state
// comes back, or the new one stays when its rows are in. A restore that it
// cannot end stays open, so its workspace starts no run.
func RecoverRestores(ctx context.Context, st *store.Store) ([]CutRestore, error) {
	type row struct {
		restoreRow
		CutRestore
		phase                string
		swaps, files, secret string
	}
	rows, err := st.DB().QueryContext(ctx, `SELECT id, op_id, workspace_id, pause_id, phase, swaps_json, created_files_json, secrets_json FROM backup_restores WHERE ended_at = ''`)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var list []row
	for rows.Next() {
		r := row{restoreRow: restoreRow{st: st}}
		if err := rows.Scan(&r.id, &r.OpID, &r.ws, &r.PauseID, &r.phase, &r.swaps, &r.files, &r.secret); err != nil {
			return nil, err
		}
		r.WorkspaceID, r.Done = r.ws, r.phase == PhaseDone
		list = append(list, r)
	}
	if err := rows.Err(); err != nil {
		return nil, err
	}
	var out []CutRestore
	var errs []error
	for _, r := range list {
		var c change
		var err error
		var cause string
		if !r.Done {
			cause = "Trebi stopped during this restore"
		}
		if r.phase == restoreSwap {
			err = errors.Join(json.Unmarshal([]byte(r.swaps), &c.Renames), json.Unmarshal([]byte(r.files), &c.Files), json.Unmarshal([]byte(r.secret), &c.Secrets))
			if err == nil {
				err = c.undo(home.Base(), secrets.HomeDir())
			}
		}
		if err == nil {
			err = r.end(home.Base(), cause)
		}
		if err != nil {
			errs = append(errs, fmt.Errorf("restore of the workspace %s: %w", r.ws, err))
			continue
		}
		out = append(out, r.CutRestore)
	}
	return out, errors.Join(errs...)
}

// settle ends the work that waited in the staged rows, and reads what the
// change-over needs from them.
func (u *unpacker) settle(ctx context.Context, db *sql.DB, s *staged) error {
	if err := u.rules(ctx, db); err != nil {
		return err
	}
	var err error
	if s.hooks, err = strs(ctx, db, `SELECT id FROM cloud_hooks ORDER BY created_at DESC`); err != nil {
		return err
	}
	if err := db.QueryRowContext(ctx, `SELECT COUNT(*) FROM cloud_addresses`).Scan(&s.addresses); err != nil || u.restore.parts == nil {
		return err
	}
	s.owners, err = u.partOwners(ctx, db, "job_index")
	return err
}

// partOwners gives the ids of the agents of the parts and of their jobs.
func (u *unpacker) partOwners(ctx context.Context, q querier, table string) ([]string, error) {
	var out []string
	for _, part := range u.restore.places() {
		dir := filepath.Join(u.final, part) + string(filepath.Separator)
		ids, err := strs(ctx, q, `SELECT id FROM `+table+` WHERE workspace_id = ? AND substr(path, 1, length(?)) = ?`, u.restore.ws, dir, dir)
		if err != nil {
			return nil, err
		}
		out = append(out, ids...)
	}
	return out, nil
}

// insertParts puts back the state of the agents of the parts. All other rows stay.
func (u *unpacker) insertParts(ctx context.Context, tx *sql.Tx, s *staged, res *ImportResult) error {
	here, err := u.partOwners(ctx, tx, "main.job_index")
	if err != nil {
		return err
	}
	owners, err := json.Marshal(append(here, s.owners...))
	if err != nil {
		return err
	}
	const mine = `owner_id IN (SELECT value FROM json_each(?))`
	if err := eachState(ctx, tx, unindexState, mine, string(owners)); err != nil {
		return err
	}
	if _, err := tx.ExecContext(ctx, `DELETE FROM main.state_rows WHERE `+mine, string(owners)); err != nil {
		return err
	}
	n, err := insertRows(ctx, tx, tableSpec{name: "state_rows"}, mine, string(owners))
	if err != nil {
		return err
	}
	res.Tables = []TableCount{{Name: "state_rows", Rows: n}}
	ev := workspaceUpdated(u.restore.ws, u.final)
	err = tx.QueryRowContext(ctx, `UPDATE main.workspaces SET revision = revision + 1, updated_at = ? WHERE id = ? RETURNING revision`,
		time.Now().UTC().Format(time.RFC3339), u.restore.ws).Scan(&ev.Revision)
	if err != nil {
		return err
	}
	if err := u.restore.commit(ctx, tx, s.m); err != nil {
		return err
	}
	if _, err := store.AppendInTx(tx, ev); err != nil {
		return err
	}
	return u.step("commit")
}

type querier interface {
	QueryContext(ctx context.Context, query string, args ...any) (*sql.Rows, error)
}

// strs reads a list of texts.
func strs(ctx context.Context, q querier, query string, args ...any) ([]string, error) {
	rows, err := q.QueryContext(ctx, query, args...)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []string
	for rows.Next() {
		var v string
		if err := rows.Scan(&v); err != nil {
			return nil, err
		}
		out = append(out, v)
	}
	return out, rows.Err()
}

// look tells about a path below root, and goes through no link.
func look(root, rel string) (parent int, taken bool, err error) {
	dir := root
	names := strings.Split(rel, string(filepath.Separator))
	for _, n := range names[:len(names)-1] {
		dir = filepath.Join(dir, n)
		info, err := os.Lstat(dir)
		if errors.Is(err, fs.ErrNotExist) {
			return missing, false, nil
		}
		if err != nil {
			return blocked, false, err
		}
		if !info.IsDir() {
			return blocked, false, nil
		}
	}
	_, err = os.Lstat(filepath.Join(root, rel))
	if errors.Is(err, fs.ErrNotExist) {
		return present, false, nil
	}
	return present, true, err
}

// removeEmpty removes a tree of empty folders. After an undo no file is in it;
// a file that is there anyway is of the user, and stays.
func removeEmpty(dir string) {
	list, _ := os.ReadDir(dir)
	for _, d := range list {
		if d.IsDir() {
			removeEmpty(filepath.Join(dir, d.Name()))
		}
	}
	_ = os.Remove(dir)
}
