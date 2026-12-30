package moves

import (
	"archive/tar"
	"bufio"
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"log/slog"
	"maps"
	"os"
	"path"
	"path/filepath"
	"slices"
	"strings"
	"time"

	"github.com/trebi-ai/trebi/internal/home"
	"github.com/trebi-ai/trebi/internal/schedule"
	"github.com/trebi-ai/trebi/internal/secrets"
	"github.com/trebi-ai/trebi/internal/state"
	"github.com/trebi-ai/trebi/internal/store"
	"github.com/trebi-ai/trebi/internal/workspaces"
)

// unpacker restores an archive on this machine. stage writes the files and the
// rows next to their places, and apply puts them in. When one of them gives an
// error, the machine is as it was.
type unpacker struct {
	st      *store.Store
	ws      *workspaces.Service
	home    string
	secrets secrets.Dir
	fail    func(step string) error // tests only: a fault at a step

	restore   *restoreRow // nil: a move
	schedules *schedule.Service
	spool     string // the rows, and the home files until apply
	dest      string // the folder that gets the files of the workspace
	final     string // its place after apply; a move writes there at once
	links     []*tar.Header
	apps      []string // the apps whose data folder is staged next to its place

	// skills tells for each copied skill whether this machine kept its own
	// copy; the first entry of a skill decides.
	skills      map[string]bool
	skillsAdded []string
	skillsKept  []string
}

// staged is an archive that is on the disk and not in its place.
type staged struct {
	m         Manifest
	rows      string            // the database of the rows, at the schema of this machine
	secrets   map[string]string // by name
	files     int
	already   string   // the folder of a move that is done here
	hooks     []string // the ids of the webhooks
	addresses int      // the mail addresses
	owners    []string // the agents and jobs of the parts
}

// ImportResult is the reply of POST /v1/workspaces/import.
type ImportResult struct {
	WorkspaceID  string       `json:"workspace_id"`
	Path         string       `json:"path"`
	Already      bool         `json:"already,omitempty"`
	Tables       []TableCount `json:"tables"`
	Files        int          `json:"files"`
	SecretsAdded []string     `json:"secrets_added"`
	SecretsKept  []string     `json:"secrets_kept"`
	// SkillsAdded and SkillsKept are the global skills that the move copied.
	SkillsAdded []string `json:"skills_added,omitempty"`
	SkillsKept  []string `json:"skills_kept,omitempty"`
	// ToolsGot counts the tools of the tool file of the workspace that the
	// restore got; ToolsFailed names the ones that failed.
	ToolsGot    int      `json:"tools_got,omitempty"`
	ToolsFailed []string `json:"tools_failed,omitempty"`
}

// Errors of a restore.
var (
	ErrExists   = errors.New("a workspace with this id is on this machine")
	ErrVersion  = errors.New("the move archive is not valid")
	ErrNewer    = errors.New("the other machine runs a newer Trebi; update Trebi on this machine first")
	ErrNoFolder = errors.New("set a folder for new workspaces on this machine first")
	// ErrAppName names an app of the archive whose name another app has here. The name of an app is unique on a machine.
	ErrAppName = errors.New("an app with this name is on this machine")
)

// step gives the fault of a test.
func (u *unpacker) step(name string) error {
	if u.fail == nil {
		return nil
	}
	return u.fail(name)
}

// ReadManifest reads the first entry of an archive. Errors: ErrVersion, ErrNewer.
func ReadManifest(r io.Reader) (Manifest, error) { return readManifest(tar.NewReader(r)) }

// readManifest reads the first entry of an archive and refuses one that this Trebi cannot read.
func readManifest(tr *tar.Reader) (Manifest, error) {
	var m Manifest
	h, err := tr.Next()
	if err != nil {
		return m, fmt.Errorf("%w: %w", ErrVersion, err)
	}
	if h.Name != "manifest.json" {
		return m, fmt.Errorf("%w: manifest.json is not first", ErrVersion)
	}
	if err := json.NewDecoder(io.LimitReader(tr, 16<<20)).Decode(&m); err != nil {
		return m, fmt.Errorf("%w: %w", ErrVersion, err)
	}
	if m.Version != Version || m.Kind != KindMachine && (m.Workspace.ID == "" || m.MoveID == "" || !filepath.IsLocal(filepath.Base(m.Workspace.Path))) {
		return m, fmt.Errorf("%w: version %q", ErrVersion, m.Version)
	}
	if m.Schema > store.SchemaVersion {
		return m, ErrNewer
	}
	return m, nil
}

// stage reads the archive. Nothing changes for the workspace that is here.
func (u *unpacker) stage(ctx context.Context, r io.Reader) (s *staged, err error) { //nolint:gocyclo,funlen // one read of the tar in its fixed order
	defer func() {
		if err != nil {
			err = errors.Join(err, u.discard(err))
		}
	}()
	tr := tar.NewReader(bufio.NewReaderSize(r, 1<<16))
	m, err := readManifest(tr)
	if err != nil {
		return nil, err
	}
	s = &staged{m: m}
	if u.restore == nil {
		if s.already, err = u.moved(ctx, m); err != nil {
			return nil, err
		}
		if s.already != "" {
			_, _ = io.Copy(io.Discard, r)
			return s, nil
		}
	}
	if err := errors.Join(u.places(ctx, m), u.step("stage")); err != nil {
		return nil, err
	}
	s.rows = filepath.Join(u.spool, "rows.db")
	db, err := store.OpenStaging(s.rows, m.Schema)
	if err != nil {
		return nil, err
	}
	defer func() { err = errors.Join(err, db.Close()) }()
	rw := rewriter{{m.Workspace.Path, u.final}, {m.Home, u.home}}
	for {
		h, err := tr.Next()
		if errors.Is(err, io.EOF) {
			break
		}
		if err != nil {
			return nil, err
		}
		if err := ctx.Err(); err != nil {
			return nil, err
		}
		if name := strings.TrimSuffix(h.Name, "/"); path.Clean(name) != name {
			return nil, fmt.Errorf("%w: path %q", ErrVersion, h.Name)
		}
		switch {
		case strings.HasPrefix(h.Name, "tables/"):
			name := strings.TrimSuffix(strings.TrimPrefix(h.Name, "tables/"), ".jsonl")
			if err := stageRows(ctx, db, name, rw, tr); err != nil {
				return nil, fmt.Errorf("table %s: %w", name, err)
			}
			continue
		case h.Name == "secrets.json":
			if err := json.NewDecoder(tr).Decode(&s.secrets); err != nil {
				return nil, fmt.Errorf("%w: secrets: %w", ErrVersion, err)
			}
			continue
		case strings.HasPrefix(h.Name, "workspace/"):
			err = u.writeFile(tr, h, u.dest, strings.TrimPrefix(h.Name, "workspace/"))
		case strings.HasPrefix(h.Name, "home/"):
			err = u.writeHome(tr, h)
		case strings.HasPrefix(h.Name, "skills/"):
			err = u.writeSkill(tr, h)
		default:
			continue
		}
		if err != nil {
			return nil, err
		}
		s.files++
	}
	if err := u.makeLinks(); err != nil {
		return nil, err
	}
	if _, err := workspaces.RewriteTree(u.dest, m.Workspace.Path, u.final); err != nil {
		return nil, err
	}
	var n int
	if err := db.QueryRowContext(ctx, `SELECT COUNT(*) FROM workspaces WHERE id = ?`, m.Workspace.ID).Scan(&n); err != nil {
		return nil, err
	}
	if n != 1 {
		return nil, fmt.Errorf("%w: no workspace row", ErrVersion)
	}
	if err := store.FinishStaging(db); err != nil {
		return nil, err
	}
	if err := u.clear(ctx, db); err != nil {
		return nil, err
	}
	if u.restore != nil {
		if err := u.settle(ctx, db, s); err != nil {
			return nil, err
		}
	}
	return s, u.step("staged")
}

// clear empties the values that are true only on the source machine.
func (u *unpacker) clear(ctx context.Context, db *sql.DB) error {
	for _, sp := range tables {
		if len(sp.clear) == 0 {
			continue
		}
		var sets []string
		var args []any
		for _, c := range slices.Sorted(maps.Keys(sp.clear)) {
			sets, args = append(sets, c+" = ?"), append(args, sp.clear[c])
		}
		if _, err := db.ExecContext(ctx, `UPDATE `+sp.name+` SET `+strings.Join(sets, ", "), args...); err != nil {
			return fmt.Errorf("table %s: %w", sp.name, err)
		}
	}
	return nil
}

// run is stage and apply.
func (u *unpacker) run(ctx context.Context, r io.Reader) (*ImportResult, error) {
	s, err := u.stage(ctx, r)
	if err != nil {
		return nil, err
	}
	if s.already != "" {
		return &ImportResult{WorkspaceID: s.m.Workspace.ID, Path: s.already, Already: true}, nil
	}
	return u.apply(ctx, s)
}

// moved gives the folder when this move is done here already.
func (u *unpacker) moved(ctx context.Context, m Manifest) (string, error) {
	var moveID, have string
	err := u.st.DB().QueryRowContext(ctx, `SELECT COALESCE(move_id, ''), path FROM workspaces WHERE id = ?`, m.Workspace.ID).Scan(&moveID, &have)
	switch {
	case errors.Is(err, sql.ErrNoRows):
		return "", nil
	case err == nil && moveID != m.MoveID:
		return "", ErrExists
	}
	return have, err
}

// places makes the folders of the stage.
func (u *unpacker) places(ctx context.Context, m Manifest) (err error) {
	if u.restore != nil {
		return u.restorePlaces(ctx, m)
	}
	if u.dest, err = u.pickFolder(filepath.Base(m.Workspace.Path)); err != nil {
		return err
	}
	u.final = u.dest
	tmp := filepath.Join(u.home, filepath.Base(home.TmpDir()))
	if err := os.MkdirAll(tmp, 0o700); err != nil {
		return err
	}
	u.spool, err = os.MkdirTemp(tmp, home.SpoolPrefix+"*")
	return err
}

// discard removes the stage.
func (u *unpacker) discard(cause error) error {
	if u.restore != nil {
		return u.restore.end(u.home, cause.Error())
	}
	return errors.Join(removeAll(u.dest), removeAll(u.spool))
}

func removeAll(path string) error {
	if path == "" {
		return nil
	}
	return os.RemoveAll(path)
}

// apply puts the files, the secrets and the rows in. The commit of the rows is
// the last step that can fail.
func (u *unpacker) apply(ctx context.Context, s *staged) (*ImportResult, error) {
	res := &ImportResult{WorkspaceID: s.m.Workspace.ID, Path: u.final, Files: s.files, SecretsAdded: []string{}, SecretsKept: []string{},
		SkillsAdded: u.skillsAdded, SkillsKept: u.skillsKept}
	c, err := u.plan(ctx, s, res)
	if err != nil {
		return nil, errors.Join(err, u.discard(err))
	}
	if err := u.change(ctx, s, c, res); err != nil {
		if u.restore != nil {
			done, rerr := u.restore.isDone(context.WithoutCancel(ctx))
			if rerr != nil {
				return nil, errors.Join(err, rerr) // the next start of Trebi reads the phase
			}
			if done {
				return u.finish(ctx, res), nil // the commit is in the store, and its answer got lost
			}
		}
		if uerr := c.undo(u.home, u.secrets); uerr != nil {
			return nil, errors.Join(err, uerr) // the stage stays: the next start of Trebi tries again
		}
		return nil, errors.Join(err, u.discard(err))
	}
	return u.finish(ctx, res), nil
}

func (u *unpacker) change(ctx context.Context, s *staged, c change, res *ImportResult) error {
	if u.restore != nil {
		if err := u.restore.swap(ctx, c); err != nil {
			return err
		}
	}
	if err := u.step("swap"); err != nil {
		return err
	}
	if err := c.do(filepath.Join(u.spool, "home"), u.home, u.step); err != nil {
		return err
	}
	for _, n := range c.Secrets {
		if err := u.secrets.Set(n, s.secrets[n]); err != nil {
			return err
		}
	}
	if err := u.step("rows"); err != nil {
		return err
	}
	return u.insert(ctx, s, res)
}

// finish removes the stage and makes the index again. The restore is done, so a fault here is a log line.
func (u *unpacker) finish(ctx context.Context, res *ImportResult) *ImportResult {
	ctx = context.WithoutCancel(ctx)
	log := slog.Default().With("source", "moves", "workspace_id", res.WorkspaceID)
	_ = u.step("done") // the change stays
	if u.restore != nil {
		if err := u.restore.end(u.home, ""); err != nil {
			log.Warn("workspace.restore", "phase", PhaseDone, "err", err)
		}
	} else if err := removeAll(u.spool); err != nil {
		log.Warn("workspace.move", "phase", PhaseRestore, "err", err)
	}
	if w, err := u.ws.Get(ctx, res.WorkspaceID); err == nil {
		_ = u.ws.ReindexAll(ctx, w) // the rows are in; a parse fault shows on the job
	}
	return res
}

// change is what a restore does to the disk and to the secrets, in order. The
// row of the restore has it before the first step, so the next start of Trebi
// can take it back.
type change struct {
	Renames []rename
	Files   []string // the files and folders that it makes in the Trebi home, by relative path
	Secrets []string
}

// rename moves one file or folder on its volume.
type rename struct {
	From string `json:"from"`
	To   string `json:"to"`
}

// plan names what changes on this machine.
func (u *unpacker) plan(ctx context.Context, s *staged, res *ImportResult) (c change, err error) {
	for _, n := range slices.Sorted(maps.Keys(s.secrets)) {
		switch {
		case secrets.CheckName(n) != nil || secrets.Reserved(n):
		case u.secrets.Has(n):
			res.SecretsKept = append(res.SecretsKept, n)
		default:
			c.Secrets = append(c.Secrets, n)
			res.SecretsAdded = append(res.SecretsAdded, n)
		}
	}
	if u.restore != nil {
		if c.Renames, err = u.renames(ctx, s.m); err != nil {
			return c, err
		}
	}
	c.Files, err = u.newFiles()
	return c, err
}

// newFiles lists the staged home files and folders that are not here.
func (u *unpacker) newFiles() (out []string, err error) {
	root := filepath.Join(u.spool, "home")
	err = filepath.WalkDir(root, func(pth string, d fs.DirEntry, err error) error {
		if errors.Is(err, fs.ErrNotExist) || pth == root {
			return nil
		}
		if err != nil {
			return err
		}
		rel, err := filepath.Rel(root, pth)
		if err != nil {
			return err
		}
		// Trebi deletes an old blob that no row names yet, so it is new from here on. Another workspace can use it at once, so an undo keeps it.
		if blob := isBlob(rel) && !d.IsDir(); blob {
			now := time.Now()
			if err := os.Chtimes(pth, now, now); err != nil {
				return err
			}
			if err := os.Chtimes(filepath.Join(u.home, rel), now, now); err != nil && !errors.Is(err, fs.ErrNotExist) {
				return err
			}
		}
		if _, err := os.Lstat(filepath.Join(u.home, rel)); errors.Is(err, fs.ErrNotExist) {
			out = append(out, rel)
		} else if err != nil {
			return err
		}
		return nil
	})
	return out, err
}

// isBlob reports a path of the Trebi home whose name is the sum of its content.
func isBlob(rel string) bool {
	return strings.HasPrefix(filepath.ToSlash(rel), homeDirs()[4]+"/")
}

// do makes the change. from is the folder of the staged home files.
func (c change) do(from, base string, step func(string) error) error {
	for _, rel := range c.Files {
		if err := place(filepath.Join(from, rel), filepath.Join(base, rel)); err != nil {
			return err
		}
	}
	for _, r := range c.Renames {
		if err := os.Rename(r.From, r.To); err != nil {
			return err
		}
		if err := step("renamed"); err != nil {
			return err
		}
	}
	return nil
}

// undo takes back what do did, also when it stopped in the middle, and also when an undo did a part. It stops at the first fault, so another undo can go on.
func (c change) undo(base string, sec secrets.Dir) error {
	n := 0
	for n < len(c.Renames) && c.Renames[n].done() {
		n++
	}
	for _, r := range slices.Backward(c.Renames[:n]) {
		if err := os.Rename(r.To, r.From); err != nil {
			return err
		}
	}
	for _, rel := range slices.Backward(c.Files) {
		if isBlob(rel) {
			continue
		}
		pth := filepath.Join(base, rel)
		if info, err := os.Lstat(pth); err == nil && info.IsDir() {
			_ = os.Remove(pth) // a folder that something else uses now stays
		} else if err == nil {
			if err := os.Remove(pth); err != nil {
				return err
			}
		}
	}
	for _, name := range c.Secrets {
		if err := sec.Delete(name); err != nil && !errors.Is(err, fs.ErrNotExist) {
			return err
		}
	}
	return nil
}

// place moves a staged file to its place, or makes the folder.
func place(from, to string) error {
	info, err := os.Lstat(from)
	if err != nil {
		return err
	}
	if info.IsDir() {
		if err := os.MkdirAll(filepath.Dir(to), 0o755); err != nil {
			return err
		}
		if err := os.Mkdir(to, info.Mode().Perm()); err != nil && !errors.Is(err, fs.ErrExist) {
			return err
		}
		return nil
	}
	if err := os.Rename(from, to); err == nil {
		return nil
	}
	// The folder can be a link to another volume.
	src, err := os.Open(from)
	if err != nil {
		return err
	}
	defer src.Close()
	dst, err := os.OpenFile(to, os.O_CREATE|os.O_EXCL|os.O_WRONLY, info.Mode().Perm())
	if err != nil {
		return err
	}
	_, err = io.Copy(dst, src)
	return errors.Join(err, dst.Close(), os.Chtimes(to, info.ModTime(), info.ModTime()))
}

// insert puts the staged rows into the store, in one transaction. For a
// restore, the old rows of the workspace go and the phase of the restore ends
// in the same transaction.
func (u *unpacker) insert(ctx context.Context, s *staged, res *ImportResult) error {
	return u.st.ReplaceFrom(ctx, s.rows, func(tx *sql.Tx) error {
		if u.restore != nil && u.restore.parts != nil {
			return u.insertParts(ctx, tx, s, res)
		}
		var stay []string
		if u.restore != nil {
			if u.restore.live {
				// The cloud gives these to this machine as they are now.
				stay = []string{"cloud_addresses", "cloud_hooks", "email_addresses"}
			}
			if err := deleteRows(ctx, tx, s.m.Workspace.ID, stay); err != nil {
				return err
			}
		}
		var name string
		err := tx.QueryRowContext(ctx, `SELECT s.name FROM staging.apps s JOIN main.apps a ON a.name = s.name LIMIT 1`).Scan(&name)
		if err == nil {
			return fmt.Errorf("%w: %s", ErrAppName, name)
		}
		if !errors.Is(err, sql.ErrNoRows) {
			return err
		}
		ev, err := u.workspaceRow(ctx, tx, s.m)
		if err != nil {
			return err
		}
		for _, sp := range tables {
			if slices.Contains(stay, sp.name) {
				continue
			}
			n, err := insertRows(ctx, tx, sp, "1 = 1")
			if err != nil {
				return fmt.Errorf("restore %s: %w", sp.name, err)
			}
			res.Tables = append(res.Tables, TableCount{Name: sp.name, Rows: n})
		}
		if u.restore != nil {
			if err := errors.Join(dropOrphans(ctx, tx), u.restore.commit(ctx, tx, s.m)); err != nil {
				return err
			}
		}
		if _, err := store.AppendInTx(tx, ev); err != nil {
			return err
		}
		return u.step("commit")
	})
}

// workspaceRow writes the row of the workspace. A workspace that is here keeps
// its row, with the name, the handle and the folder of today, and is live again.
// A live one did not arrive now: another machine can take it during the restore.
func (u *unpacker) workspaceRow(ctx context.Context, tx *sql.Tx, m Manifest) (store.BusEvent, error) {
	now := time.Now().UTC().Format(time.RFC3339)
	id := m.MoveID
	if u.restore != nil {
		id = u.restore.id
	}
	var self string
	if err := tx.QueryRowContext(ctx, `SELECT id FROM machines WHERE is_self = 1`).Scan(&self); err != nil && !errors.Is(err, sql.ErrNoRows) {
		return store.BusEvent{}, err
	}
	ev := workspaceUpdated(m.Workspace.ID, u.final)
	step := 1
	if u.restore == nil || !u.restore.here {
		ev.Topic, ev.Action, step = "workspace.created", "created", 0
		ev.Attrs = map[string]string{"path": u.final, "name": m.Workspace.Name, "workspace": m.Workspace.ID, "moved_from": m.Source.Name}
		if _, err := insertRows(ctx, tx, tableSpec{name: "workspaces"}, "1 = 1"); err != nil {
			return ev, err
		}
	}
	return ev, tx.QueryRowContext(ctx, `UPDATE main.workspaces SET path = ?, machine_id = ?, move_id = ?, orphaned = 0, archived_at = NULL, moved_to = NULL,
		revision = revision + ?, updated_at = ?, arrived_at = CASE WHEN ? THEN arrived_at ELSE ? END WHERE id = ? RETURNING revision`,
		u.final, store.NullStr(self), id, step, now, u.restore != nil && u.restore.live && !u.restore.took, now, m.Workspace.ID).Scan(&ev.Revision)
}

func workspaceUpdated(id, path string) store.BusEvent {
	return store.BusEvent{Topic: "workspace.updated", Entity: "workspace", EntityID: id, Action: "updated",
		Attrs: map[string]string{"path": path, "workspace": id}}
}

// stageRows writes the rows of one table of the archive to the staging
// database, one at a time. The table and its columns are those of the schema
// of the archive.
func stageRows(ctx context.Context, db *sql.DB, table string, rw rewriter, r io.Reader) error {
	tx, err := db.BeginTx(ctx, nil)
	if err != nil {
		return err
	}
	defer func() { _ = tx.Rollback() }()
	cols, err := stagedColumns(ctx, tx, table)
	if err != nil || len(cols) == 0 {
		return err
	}
	dec := json.NewDecoder(r)
	dec.UseNumber()
	var names []string
	var ins *sql.Stmt
	args := make([]any, 0, len(cols))
	for {
		var row map[string]any
		if err := dec.Decode(&row); errors.Is(err, io.EOF) {
			return tx.Commit()
		} else if err != nil {
			return fmt.Errorf("%w: %w", ErrVersion, err)
		}
		if ins == nil {
			names = slices.DeleteFunc(slices.Sorted(maps.Keys(row)), func(c string) bool { return !slices.Contains(cols, c) })
			if ins, err = tx.PrepareContext(ctx, `INSERT INTO `+table+` ("`+strings.Join(names, `", "`)+`") VALUES (?`+strings.Repeat(", ?", len(names)-1)+`)`); err != nil {
				return err
			}
			defer ins.Close()
		}
		args = args[:0]
		for _, c := range names {
			args = append(args, rw.value(num(row[c])))
		}
		if _, err := ins.ExecContext(ctx, args...); err != nil {
			return err
		}
	}
}

// stagedColumns gives the columns of a table that an archive can fill. A table
// that this Trebi does not know, or that stays on its machine, has none.
func stagedColumns(ctx context.Context, tx *sql.Tx, table string) ([]string, error) {
	if strings.HasPrefix(table, "state_fts") || strings.HasPrefix(table, "journal_fts") || strings.HasPrefix(table, "sqlite_") ||
		slices.ContainsFunc(skipped, func(k Skipped) bool { return k.Table == table }) {
		return nil, nil
	}
	return strs(ctx, tx, `SELECT name FROM pragma_table_info(?)`, table)
}

// insertRows copies the staged rows of one table that match where into the store.
func insertRows(ctx context.Context, tx *sql.Tx, sp tableSpec, where string, args ...any) (int, error) {
	cols, err := strs(ctx, tx, `SELECT name FROM pragma_table_info(?)`, sp.name)
	if err != nil {
		return 0, err
	}
	cols = slices.DeleteFunc(cols, func(c string) bool { return slices.Contains(sp.drop, c) })
	list := `"` + strings.Join(cols, `", "`) + `"`
	into := "INSERT INTO main."
	if sp.ignore {
		into = "INSERT OR IGNORE INTO main."
	}
	out, err := tx.ExecContext(ctx, into+sp.name+` (`+list+`) SELECT `+list+` FROM `+store.Staging+`.`+sp.name+` WHERE `+where, args...)
	if err != nil {
		return 0, err
	}
	n, err := out.RowsAffected()
	if err != nil {
		return 0, err
	}
	return int(n), index(ctx, tx, sp.name, where, args...)
}

// index puts the new rows into the search index of their table.
func index(ctx context.Context, tx *sql.Tx, table, where string, args ...any) error {
	switch table {
	case "journal":
		_, err := tx.ExecContext(ctx, `INSERT INTO journal_fts (rowid, text) SELECT seq, text FROM main.journal WHERE id IN (SELECT id FROM staging.journal)`)
		return err
	case "state_rows":
		return eachState(ctx, tx, `INSERT INTO state_fts (rowid, key, body) VALUES (?, ?, ?)`,
			`(owner_id, collection, key) IN (SELECT owner_id, collection, key FROM staging.state_rows WHERE `+where+`)`, args...)
	}
	return nil
}

// eachState runs an FTS statement for each row of the state that matches where.
func eachState(ctx context.Context, tx *sql.Tx, stmt, where string, args ...any) error {
	rows, err := tx.QueryContext(ctx, `SELECT rowid, key, value FROM main.state_rows WHERE `+where, args...)
	if err != nil {
		return err
	}
	defer rows.Close()
	put, err := tx.PrepareContext(ctx, stmt)
	if err != nil {
		return err
	}
	defer put.Close()
	for rows.Next() {
		var id int64
		var key, value string
		if err := rows.Scan(&id, &key, &value); err != nil {
			return err
		}
		if _, err := put.ExecContext(ctx, id, key, state.FTSBody(value)); err != nil {
			return err
		}
	}
	return rows.Err()
}

// num turns a JSON number into an int64 or a float64.
func num(v any) any {
	n, ok := v.(json.Number)
	if !ok {
		return v
	}
	if i, err := n.Int64(); err == nil {
		return i
	}
	f, _ := n.Float64()
	return f
}

// rewriter replaces the source paths in a row value with the target paths.
type rewriter [][2]string

func (rw rewriter) value(v any) any {
	s, ok := v.(string)
	if !ok {
		return v
	}
	for _, p := range rw {
		if p[0] != "" {
			s, _ = workspaces.RewritePathPrefix(s, p[0], p[1])
		}
	}
	return s
}

// pickFolder makes a new folder under workspaces.root, with a number suffix
// when the name is taken.
func (u *unpacker) pickFolder(base string) (string, error) {
	root := u.ws.Root()
	if root == "" {
		return "", ErrNoFolder
	}
	if err := os.MkdirAll(root, 0o755); err != nil {
		return "", err
	}
	for i := 1; i < 1000; i++ {
		name := base
		if i > 1 {
			name = fmt.Sprintf("%s-%d", base, i)
		}
		dest := filepath.Join(root, name)
		if err := os.Mkdir(dest, 0o755); err == nil {
			return dest, nil
		} else if !errors.Is(err, fs.ErrExist) {
			return "", err
		}
	}
	return "", fmt.Errorf("no free folder name for %s in %s", base, root)
}

// writeFile writes one archive entry under root. Links wait until all files
// are written, so that no file goes through a link.
func (u *unpacker) writeFile(r io.Reader, h *tar.Header, root, rel string) error {
	if !filepath.IsLocal(filepath.FromSlash(rel)) {
		return fmt.Errorf("%w: path %q", ErrVersion, h.Name)
	}
	dst := filepath.Join(root, filepath.FromSlash(rel))
	switch h.Typeflag {
	case tar.TypeDir:
		if _, err := os.Stat(dst); err == nil {
			return nil
		}
		if err := os.MkdirAll(dst, 0o755); err != nil {
			return err
		}
		return os.Chmod(dst, fs.FileMode(h.Mode).Perm()|0o700)
	case tar.TypeSymlink:
		hh := *h
		hh.Name = rel
		u.links = append(u.links, &hh)
		return nil
	case tar.TypeReg:
	default:
		return nil
	}
	if _, err := os.Lstat(dst); err == nil {
		return fmt.Errorf("%w: %s twice", ErrVersion, rel)
	}
	if err := os.MkdirAll(filepath.Dir(dst), 0o755); err != nil {
		return err
	}
	f, err := os.OpenFile(dst, os.O_CREATE|os.O_EXCL|os.O_WRONLY, fs.FileMode(h.Mode).Perm())
	if err != nil {
		return err
	}
	_, err = io.Copy(f, r)
	if cerr := f.Close(); err == nil {
		err = cerr
	}
	if err != nil {
		return err
	}
	return os.Chtimes(dst, h.ModTime, h.ModTime)
}

func (u *unpacker) writeHome(r io.Reader, h *tar.Header) error {
	rel := strings.TrimPrefix(h.Name, "home/")
	ok := false
	dirs := homeDirs()
	apps := dirs[len(dirs)-1] // an archive writes the data folder of an app there only
	for _, d := range dirs {
		if strings.HasPrefix(rel, d+"/") {
			ok = d != apps || appData(strings.TrimPrefix(rel, d+"/"))
			break
		}
	}
	if !ok || h.Typeflag == tar.TypeSymlink || !filepath.IsLocal(filepath.FromSlash(rel)) {
		return fmt.Errorf("%w: home path %q", ErrVersion, rel)
	}
	if u.restore != nil && strings.HasPrefix(rel, apps+"/") {
		return u.writeAppData(r, h, apps, strings.TrimPrefix(rel, apps+"/"))
	}
	if h.Typeflag == tar.TypeReg {
		if _, err := os.Lstat(filepath.Join(u.home, filepath.FromSlash(rel))); err == nil && !isBlob(rel) {
			return nil // a file that is here already
		}
	}
	return u.writeFile(r, h, filepath.Join(u.spool, "home"), rel)
}

// makeLinks makes the links of the workspace. A link in the folder of another
// link that goes out of the workspace is refused.
func (u *unpacker) makeLinks() error {
	if len(u.links) == 0 {
		return nil
	}
	root, err := os.OpenRoot(u.dest)
	if err != nil {
		return err
	}
	defer root.Close()
	for _, h := range u.links {
		name := filepath.FromSlash(h.Name)
		if err := root.MkdirAll(filepath.Dir(name), 0o755); err != nil {
			return err
		}
		if err := root.Symlink(h.Linkname, name); err != nil {
			return err
		}
	}
	return nil
}

// writeSkill writes one file of a global skill that the move copies. The
// first entry of a skill decides: when this machine has a skill of that
// name, each entry of the skill stays out. A name that is not a plain
// folder name is not a valid archive.
func (u *unpacker) writeSkill(r io.Reader, h *tar.Header) error {
	name, rel, ok := strings.Cut(strings.TrimPrefix(h.Name, "skills/"), "/")
	if !ok || rel == "" || name == "" || name == "." || name == ".." || strings.ContainsAny(name, `/\`) || h.Typeflag == tar.TypeSymlink {
		return fmt.Errorf("%w: skill path %q", ErrVersion, h.Name)
	}
	if u.skills == nil {
		u.skills = map[string]bool{}
	}
	keep, seen := u.skills[name]
	if !seen {
		_, err := os.Stat(filepath.Join(u.home, "skills", name))
		keep = err == nil
		u.skills[name] = keep
		if keep {
			u.skillsKept = append(u.skillsKept, name)
		} else {
			u.skillsAdded = append(u.skillsAdded, name)
		}
	}
	if keep {
		return nil
	}
	return u.writeFile(r, h, filepath.Join(u.spool, "home", "skills"), filepath.Join(name, filepath.FromSlash(rel)))
}
