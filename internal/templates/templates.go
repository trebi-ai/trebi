// Package templates owns agent templates: folders of instructions and jobs
// that agents link to. It finds the templates of a workspace, the global
// templates and the official templates, keeps a revision for each, and tells
// the bus when one changes.
package templates

import (
	"cmp"
	"context"
	"crypto/ed25519"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"io/fs"
	"log/slog"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/trebi-ai/trebi/internal/home"
	"github.com/trebi-ai/trebi/internal/job"
	"github.com/trebi-ai/trebi/internal/store"
)

// Errors of the service. A caller maps them to a status code.
var (
	ErrNotFound     = errors.New("template not found")
	ErrExists       = errors.New("template exists")
	ErrReadOnly     = errors.New("template is read-only")
	ErrBadName      = errors.New("bad template name")
	ErrBadPath      = errors.New("bad template file path")
	ErrBadSource    = errors.New("unknown template source")
	ErrPrecondition = errors.New("template changed since the If-Match tag")
)

// Input is one value that the template asks of an agent. Default is a
// sample for the UI and the CLI: the daemon renders only the saved values.
type Input struct {
	Key      string `json:"key"`
	Label    string `json:"label,omitempty"`
	Type     string `json:"type"`
	Help     string `json:"help,omitempty"`
	Default  string `json:"default,omitempty"`
	Required bool   `json:"required"`
}

// Defaults are the default-tier values: an agent or a job can set its own.
type Defaults struct {
	Harness job.HarnessSpec `json:"harness"`
	Kit     *job.KitYAML    `json:"kit,omitempty"`
}

// From says which template a copy came from.
type From struct {
	Source   string `json:"source" yaml:"source"`
	Name     string `json:"name" yaml:"name"`
	Revision int    `json:"revision" yaml:"revision"`
	Version  string `json:"version,omitempty" yaml:"version,omitempty"`
	Kind     string `json:"kind,omitempty" yaml:"kind,omitempty"`
	URL      string `json:"url,omitempty" yaml:"url,omitempty"`
}

// Job is one jobs/<job>/JOB.md of a template. Report is the folder in the
// job folder that holds the report layout, or empty. A job with steps runs
// them; its Prompt then holds notes for a person.
type Job struct {
	Name              string            `json:"name"`
	Title             string            `json:"title"`
	Description       string            `json:"description,omitempty"`
	Prompt            string            `json:"prompt"`
	SuggestedTriggers []job.TriggerYAML `json:"suggested_triggers"`
	Inputs            job.Inputs        `json:"inputs,omitempty"`
	Steps             job.Steps         `json:"steps,omitempty"`
	Outputs           job.Outputs       `json:"outputs,omitempty"`
	OnFail            job.OnFail        `json:"on_fail,omitempty"`
	Harness           job.HarnessSpec   `json:"harness"`
	Connectors        any               `json:"connectors,omitempty"`
	Skills            any               `json:"skills,omitempty"`
	Memory            *bool             `json:"memory,omitempty"`
	Report            string            `json:"report,omitempty"`
	Hash              string            `json:"hash"`
}

// Template is one template folder as the loader reads it. Revision and
// UpdatedAt come from the store. ShadowedBy names the narrower source that
// holds the same name.
type Template struct {
	ID               string        `json:"id"`
	Name             string        `json:"name"`
	Source           Source        `json:"source"`
	WorkspaceID      string        `json:"workspace_id"`
	Dir              string        `json:"path"`
	ReadOnly         bool          `json:"read_only"`
	Title            string        `json:"title"`
	Description      string        `json:"description"`
	AgentDescription string        `json:"agent_description"`
	Icon             string        `json:"icon"`
	Tags             []string      `json:"tags"`
	Inputs           []Input       `json:"inputs"`
	Defaults         Defaults      `json:"defaults"`
	Memory           any           `json:"memory"`
	From             *From         `json:"from,omitempty"`
	MemorySeed       []byte        `json:"-"`
	Publish          *PublishFile  `json:"-"`
	Body             string        `json:"instructions"`
	Markdown         string        `json:"markdown"`
	Trust            Trust         `json:"trust,omitempty"`
	Install          *Install      `json:"install,omitempty"`
	Jobs             []Job         `json:"jobs"`
	Skills           []string      `json:"skills"`
	Tools            []string      `json:"tools,omitempty"`
	Hash             string        `json:"hash"`
	Revision         int           `json:"revision"`
	UpdatedAt        string        `json:"updated_at"`
	Issues           job.IssueList `json:"issues"`
	ShadowedBy       Source        `json:"shadowed_by,omitempty"`
}

// View is the wire form of a template. The steps of each job have the form
// that the job routes send, with the fields of StepView.
type View struct {
	*Template
	Jobs []JobView `json:"jobs"`
}

// JobView is one job of a View.
type JobView struct {
	Job
	Steps []StepView `json:"steps,omitempty"`
}

// StepView is one step for a person who reads it before it can run: an
// import, an update, or a relink. It has all that the step runs with. The
// steps routes of a job leave these fields out, because there an env value
// can be private.
type StepView struct {
	job.StepView
	Effort string            `json:"effort"`
	Backup *bool             `json:"backup"` // false: no backup harness
	Cwd    string            `json:"cwd"`
	Env    map[string]string `json:"env"`
	Steps  []StepView        `json:"steps,omitempty"` // of a loop, in place of the steps of job.StepView
}

// StepViews lists the steps of a job in file order.
func StepViews(j *job.Job) []StepView { return stepViews(j.Steps, j.StepViews()) }

func stepViews(steps job.Steps, views []job.StepView) []StepView {
	out := make([]StepView, 0, len(views))
	for i, v := range views {
		s := steps[i]
		v.Model = cmp.Or(s.Model, s.Harness.Model)
		out = append(out, StepView{StepView: v, Effort: s.Harness.Effort, Backup: s.Harness.Backup, Cwd: s.Cwd, Env: s.Env, Steps: stepViews(s.Steps, v.Steps)})
	}
	return out
}

// View returns the wire form of the template.
func (t *Template) View() View {
	v := View{Template: t, Jobs: make([]JobView, len(t.Jobs))}
	for i, j := range t.Jobs {
		v.Jobs[i] = JobView{Job: j, Steps: StepViews(&job.Job{Steps: j.Steps, OnFail: j.OnFail})}
	}
	return v
}

// Observer is told about a change before the service stores it, so the owner
// of the links can still read the last stored read. An Observer must not call
// Resolve, Get, Sync or a write for the same template: the lock of the
// template is held, except for Gone.
type Observer interface {
	// Replacing runs when the read of a known template differs from the
	// stored one. old is the stored read and next is the new read. next has no
	// revision yet.
	Replacing(ctx context.Context, old, next *Template)
	// Gone runs before SyncAll drops the row of a template whose folder is
	// gone. old is the last stored read.
	Gone(ctx context.Context, old *Template)
}

// Observe sets the observer of changes. Call it once, before the first sync.
func (s *Service) Observe(o Observer) { s.observer = o }

// Target names one template folder. An installed template has the workspace
// id of its install, or none for an install for all workspaces.
type Target struct {
	Source      Source
	WorkspaceID string
	Name        string
}

func (t Target) norm() Target {
	if t.Source != SourceWorkspace && t.Source != SourceInstalled {
		t.WorkspaceID = ""
	}
	return t
}

func (t Target) key() string {
	n := t.norm()
	return string(n.Source) + "\x00" + n.WorkspaceID + "\x00" + n.Name
}

// Service reads, checks and writes template folders, and keeps the store
// rows of them.
type Service struct {
	st       *store.Store
	roots    Roots
	origins  []Origin // narrow first
	log      *slog.Logger
	observer Observer
	src      Sources
	now      func() time.Time

	official     fs.FS // the snapshot of the official templates
	officialKeys []ed25519.PublicKey
	emb          *embeddedSnapshot

	mu    sync.Mutex
	locks map[string]*sync.Mutex

	chkMu  sync.Mutex
	checks map[string]*staged // check id to its staging folder
	pkgMu  sync.Mutex         // an import and GC do not run together
}

// New builds the service with the workspace, installed, global and official
// origins, narrow first.
func New(st *store.Store, roots Roots) *Service {
	s := &Service{
		st: st, roots: roots, log: slog.Default().With("source", "templates"), now: time.Now,
		locks: map[string]*sync.Mutex{}, checks: map[string]*staged{},
	}
	sub, _ := fs.Sub(officialFS, "official") // the folder is embedded, so Sub cannot fail
	s.WithOfficial(sub, nil)
	s.origins = []Origin{
		newWorkspaceOrigin(roots), &installedOrigin{st: st, level: SourceWorkspace, gc: s.GC},
		newGlobalOrigin(), &installedOrigin{st: st, level: SourceGlobal, gc: s.GC},
		officialOrigin{svc: s},
	}
	return s
}

type snapshot struct {
	*Template
	MemorySeed []byte `json:"memory_seed,omitempty"`
}

func encodeSnapshot(t *Template) ([]byte, error) {
	cp := *t
	cp.Install = nil // the install row is the truth
	return json.Marshal(snapshot{Template: &cp, MemorySeed: t.MemorySeed})
}

// Snapshot returns the last stored read of a template, also when its folder
// is gone.
func (s *Service) Snapshot(ctx context.Context, id string) (*Template, error) {
	row, err := s.st.TemplateByID(ctx, id)
	if errors.Is(err, sql.ErrNoRows) {
		return nil, ErrNotFound
	}
	if err != nil {
		return nil, err
	}
	return snapshotOf(row)
}

func snapshotOf(row *store.TemplateRow) (*Template, error) {
	var snap snapshot
	if err := json.Unmarshal(row.Snapshot, &snap); err != nil || snap.Template == nil {
		return nil, fmt.Errorf("template %s: read the snapshot: %v", row.ID, err)
	}
	t := snap.Template
	t.MemorySeed = snap.MemorySeed
	t.ID, t.Revision, t.UpdatedAt, t.Hash = row.ID, row.Revision, row.UpdatedAt, row.Hash
	return t, nil
}

// Sync reads the folder of a stored template and stores a change. It
// reports whether the revision moved.
func (s *Service) Sync(ctx context.Context, id string) (changed bool, err error) {
	row, err := s.st.TemplateByID(ctx, id)
	if errors.Is(err, sql.ErrNoRows) {
		return false, ErrNotFound
	}
	if err != nil {
		return false, err
	}
	_, changed, err = s.syncTarget(ctx, Target{Source: Source(row.Source), WorkspaceID: row.WorkspaceID, Name: row.Name})
	return changed, err
}

// SyncKey is Sync for a folder that has no id yet. The file watcher uses it.
func (s *Service) SyncKey(ctx context.Context, src Source, workspaceID, name string) (id string, changed bool, err error) {
	t, changed, err := s.syncTarget(ctx, Target{Source: src, WorkspaceID: workspaceID, Name: name})
	if t == nil {
		return "", changed, err
	}
	return t.ID, changed, err
}

// Resolve finds a template by name: workspace first, then global, then
// official. It syncs the store row, so the revision is current.
func (s *Service) Resolve(ctx context.Context, workspaceID, name string) (*Template, error) {
	for _, o := range s.origins {
		ws, ok := scopeOf(o, workspaceID)
		if !ok {
			continue
		}
		t, _, err := s.syncTarget(ctx, Target{Source: o.Kind(), WorkspaceID: ws, Name: name})
		if errors.Is(err, ErrNotFound) {
			continue
		}
		return t, err
	}
	return nil, ErrNotFound
}

// Get reads one template from one source, also when a narrower one shadows
// it.
func (s *Service) Get(ctx context.Context, workspaceID string, src Source, name string) (*Template, error) {
	if s.origin(src, workspaceID) == nil {
		return nil, fmt.Errorf("%w: %q", ErrBadSource, src)
	}
	t, _, err := s.syncTarget(ctx, Target{Source: src, WorkspaceID: workspaceID, Name: name})
	return t, err
}

// ListOpts filters List.
type ListOpts struct {
	WorkspaceID string
	Source      Source
	Q           string
}

// List lists the templates that a workspace sees. A folder with an error is
// in the list with its issues.
func (s *Service) List(ctx context.Context, o ListOpts) ([]*Template, error) {
	var out []*Template
	holder := map[string]Source{} // name -> narrowest source
	for _, origin := range s.origins {
		ws, ok := scopeOf(origin, o.WorkspaceID)
		if !ok {
			continue
		}
		names, err := origin.Names(ctx, ws)
		if err != nil {
			return nil, err
		}
		for _, name := range names {
			t, _, err := s.syncTarget(ctx, Target{Source: origin.Kind(), WorkspaceID: ws, Name: name})
			var inv *InvalidError
			switch {
			case errors.Is(err, ErrNotFound):
				continue
			case errors.As(err, &inv):
			case err != nil:
				return nil, err
			}
			if first, ok := holder[name]; ok {
				t.ShadowedBy = first
			} else {
				holder[name] = origin.Kind()
			}
			if (o.Source == "" || t.Source == o.Source) && t.matches(o.Q) {
				out = append(out, t)
			}
		}
	}
	slices.SortStableFunc(out, func(a, b *Template) int { return strings.Compare(a.Name, b.Name) })
	return out, nil
}

// SyncAll syncs each template of each source and removes the rows of folders
// that are gone. It returns the ids that changed, with the deleted ones. The
// daemon calls it at start, for changes made while it was down.
func (s *Service) SyncAll(ctx context.Context) ([]string, error) {
	wsIDs, err := s.workspaceIDs(ctx)
	if err != nil {
		return nil, err
	}
	var changedIDs []string
	seen := map[string]bool{}
	for _, o := range s.origins {
		scopes := []string{""}
		if perWorkspace(o) {
			scopes = wsIDs
		}
		for _, ws := range scopes {
			changedIDs = append(changedIDs, s.syncScope(ctx, o, ws, seen)...)
		}
	}
	gone, err := s.dropGone(ctx, seen)
	return append(changedIDs, gone...), err
}

// WatchDirs lists the folders that a file watcher must watch: the global
// templates folder, each <workspace>/templates that exists, and the folders
// in them.
func (s *Service) WatchDirs(ctx context.Context) []string {
	roots := []string{home.TemplatesDir()}
	ids, _ := s.workspaceIDs(ctx)
	wo := newWorkspaceOrigin(s.roots)
	for _, id := range ids {
		if root, err := wo.root(ctx, id); err == nil {
			roots = append(roots, root)
		}
	}
	var out []string
	for _, root := range roots {
		if info, err := os.Stat(root); err != nil || !info.IsDir() {
			continue
		}
		_ = filepath.WalkDir(root, func(p string, d fs.DirEntry, err error) error {
			if err != nil || !d.IsDir() {
				return nil
			}
			if p != root && strings.HasPrefix(d.Name(), ".") {
				return fs.SkipDir
			}
			out = append(out, p)
			return nil
		})
	}
	return out
}

// syncScope syncs each template of one origin in one scope. It marks the
// templates in seen and returns the ids that changed.
func (s *Service) syncScope(ctx context.Context, o Origin, ws string, seen map[string]bool) []string {
	names, err := o.Names(ctx, ws)
	if err != nil {
		s.log.Warn("template.sync_all", "template_source", o.Kind(), "workspace_id", ws, "err", err)
		return nil
	}
	var changedIDs []string
	for _, name := range names {
		tg := Target{Source: o.Kind(), WorkspaceID: ws, Name: name}
		seen[tg.key()] = true
		t, changed, err := s.syncTarget(ctx, tg)
		if err != nil {
			s.log.Warn("template.sync_all", "template_source", o.Kind(), "name", name, "err", err)
			continue
		}
		if changed {
			changedIDs = append(changedIDs, t.ID)
		}
	}
	return changedIDs
}

// dropGone deletes the rows of the templates that are not in seen and whose
// folders are gone. It returns the ids that it deleted.
func (s *Service) dropGone(ctx context.Context, seen map[string]bool) ([]string, error) {
	rows, err := s.st.TemplateRows(ctx)
	if err != nil {
		return nil, err
	}
	var ids []string
	for _, row := range rows {
		tg := Target{Source: Source(row.Source), WorkspaceID: row.WorkspaceID, Name: row.Name}
		if seen[tg.key()] || s.origin(tg.Source, tg.WorkspaceID) == nil || !s.reachable(ctx, tg) {
			continue
		}
		if old, e := snapshotOf(row); e == nil && s.observer != nil {
			s.observer.Gone(ctx, old)
		}
		unlock := s.lock(tg)
		err := s.dropRow(ctx, row)
		unlock()
		if err != nil {
			return ids, err
		}
		ids = append(ids, row.ID)
	}
	return ids, nil
}

// origin finds the origin of a source. An installed template has the level
// of its workspace id.
func (s *Service) origin(src Source, workspaceID string) Origin {
	for _, o := range s.origins {
		if o.Kind() != src {
			continue
		}
		if io, ok := o.(*installedOrigin); ok && (io.level == SourceWorkspace) != (workspaceID != "") {
			continue
		}
		return o
	}
	return nil
}

// lock takes the lock of one template folder. Sync and every write use it,
// so the watcher never syncs a half write.
func (s *Service) lock(t Target) func() {
	s.mu.Lock()
	l, ok := s.locks[t.key()]
	if !ok {
		l = &sync.Mutex{}
		s.locks[t.key()] = l
	}
	s.mu.Unlock()
	l.Lock()
	return l.Unlock
}

// read loads the folder of one origin. On *InvalidError the template is
// partial and not nil.
func (s *Service) read(ctx context.Context, o Origin, ws, name string) (*Template, error) {
	fsys, dir, err := o.Open(ctx, ws, name)
	if err != nil {
		return nil, err
	}
	io, external := o.(idOrigin)
	t, err := loadFS(fsys, name, external)
	t.Source, t.Dir, t.ReadOnly = o.Kind(), dir, o.ReadOnly()
	t.WorkspaceID, _ = scopeOf(o, ws)
	if d, ok := o.(decorator); ok {
		if err := d.decorate(ctx, ws, t); err != nil {
			return t, err
		}
	}
	if external {
		id, idErr := io.templateID(ctx, ws, name)
		if idErr != nil {
			return t, idErr
		}
		t.ID = id
	}
	return t, err
}

// sync reads a folder and stores it. The caller holds the lock.
func (s *Service) sync(ctx context.Context, o Origin, ws, name string) (*Template, bool, error) {
	t, err := s.read(ctx, o, ws, name)
	if err != nil {
		return t, false, err
	}
	if t, err = s.settleID(ctx, o, t); err != nil {
		return t, false, err
	}
	snap, err := encodeSnapshot(t)
	if err != nil {
		return t, false, err
	}
	// A folder that was deleted and made again has a new id: the old row goes.
	if old, e := s.st.TemplateByKey(ctx, string(t.Source), t.WorkspaceID, t.Name); e == nil && old.ID != t.ID {
		if err := s.dropRow(ctx, old); err != nil {
			return t, false, err
		}
	}
	if cur, e := s.st.TemplateByID(ctx, t.ID); e == nil && cur.Hash != t.Hash && s.observer != nil {
		if old, e := snapshotOf(cur); e == nil {
			s.observer.Replacing(ctx, old, t)
		}
	}
	row := store.TemplateRow{ID: t.ID, Name: t.Name, Source: string(t.Source), WorkspaceID: t.WorkspaceID, Path: t.Dir, Hash: t.Hash, Snapshot: snap}
	rev, changed, err := s.st.SyncTemplate(ctx, row, func(tx *sql.Tx, created bool, rev int) error {
		topic, action := "template.updated", "updated"
		if created {
			topic, action = "template.created", "created"
		}
		_, err := store.AppendInTx(tx, store.BusEvent{Topic: topic, Entity: "template", EntityID: t.ID, Action: action, Revision: int64(rev), Attrs: t.attrs(rev)})
		return err
	})
	if err != nil {
		return t, false, err
	}
	t.Revision = rev
	if cur, e := s.st.TemplateByID(ctx, t.ID); e == nil {
		t.UpdatedAt = cur.UpdatedAt
	}
	if changed {
		s.log.Info("template.synced", "id", t.ID, "name", t.Name, "template_source", t.Source, "revision", rev)
	}
	return t, changed, nil
}

func (s *Service) dropRow(ctx context.Context, row *store.TemplateRow) error {
	err := s.st.DeleteTemplateRow(ctx, row.ID, func(tx *sql.Tx) error {
		_, err := store.AppendInTx(tx, store.BusEvent{
			Topic: "template.deleted", Entity: "template", EntityID: row.ID, Action: "deleted", Revision: int64(row.Revision),
			Attrs: map[string]any{"workspace_id": row.WorkspaceID, "name": row.Name, "source": row.Source, "revision": row.Revision},
		})
		return err
	})
	if errors.Is(err, sql.ErrNoRows) {
		return nil
	}
	return err
}

func (s *Service) syncTarget(ctx context.Context, tg Target) (*Template, bool, error) {
	tg = tg.norm()
	o := s.origin(tg.Source, tg.WorkspaceID)
	if o == nil {
		return nil, false, ErrNotFound
	}
	defer s.lock(tg)()
	return s.sync(ctx, o, tg.WorkspaceID, tg.Name)
}

// workspaceIDs lists every workspace id of the store.
func (s *Service) workspaceIDs(ctx context.Context) ([]string, error) {
	rows, err := s.st.DB().QueryContext(ctx, `SELECT id FROM workspaces`)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var ids []string
	for rows.Next() {
		var id string
		if err := rows.Scan(&id); err != nil {
			return nil, err
		}
		ids = append(ids, id)
	}
	return ids, rows.Err()
}

// reachable reports whether the place of a template can be read. A
// workspace folder that is not there (a drive that is not mounted) does not
// count as a deleted template.
func (s *Service) reachable(ctx context.Context, t Target) bool {
	if t.Source != SourceWorkspace {
		return true
	}
	root, err := s.roots.WorkspaceRoot(ctx, t.WorkspaceID)
	if err != nil {
		return false
	}
	_, err = os.Stat(root)
	return err == nil
}

// settleID gives a template of the user an id that no other folder holds,
// and writes it into TEMPLATE.md. A read-only folder must have its own id.
func (s *Service) settleID(ctx context.Context, o Origin, t *Template) (*Template, error) {
	taken := s.idTaken(ctx, t)
	if t.ID != "" && !taken {
		return t, nil
	}
	_, external := o.(idOrigin)
	if o.ReadOnly() || external {
		msg := "the template has no id"
		if taken {
			msg = "the template id is used by another template"
		}
		return t, &InvalidError{Issues: job.IssueList{{Path: FileTemplate + ":id", Code: job.CodeTemplateFileInvalid, Severity: job.SeverityError, Message: msg}}}
	}
	id := NewID()
	if t.ID == "" {
		if row, err := s.st.TemplateByKey(ctx, string(t.Source), t.WorkspaceID, t.Name); err == nil {
			id = row.ID
		}
	}
	file := filepath.Join(t.Dir, FileTemplate)
	data, err := os.ReadFile(file)
	if err != nil {
		return t, err
	}
	out, err := job.WithID(data, id)
	if err != nil {
		return t, fmt.Errorf("%s: %w", file, err)
	}
	if err := job.WriteAtomic(file, out); err != nil {
		return t, err
	}
	// The hash is taken after the id write.
	return s.read(ctx, o, t.WorkspaceID, t.Name)
}

// idTaken reports whether the store holds the id of t for another folder.
func (s *Service) idTaken(ctx context.Context, t *Template) bool {
	if t.ID == "" {
		return false
	}
	other, err := s.st.TemplateByID(ctx, t.ID)
	return err == nil && (other.Source != string(t.Source) || other.WorkspaceID != t.WorkspaceID || other.Name != t.Name)
}

// JobNamed gives the job of the template with this name, or nil.
func (t *Template) JobNamed(name string) *Job {
	for i := range t.Jobs {
		if t.Jobs[i].Name == name {
			return &t.Jobs[i]
		}
	}
	return nil
}

// PublishVersion is the version that export and publish use: the version
// of the publish file, else 0.0.<revision>. Export checks the form.
func (t *Template) PublishVersion() string {
	if t.Publish != nil && t.Publish.Version != "" {
		return t.Publish.Version
	}
	return "0.0." + strconv.Itoa(t.Revision)
}

func (t *Template) matches(q string) bool {
	q = strings.ToLower(strings.TrimSpace(q))
	if q == "" {
		return true
	}
	for _, f := range append([]string{t.Name, t.Title, t.Description}, t.Tags...) {
		if strings.Contains(strings.ToLower(f), q) {
			return true
		}
	}
	return false
}

func (t *Template) attrs(rev int) map[string]any {
	return map[string]any{"workspace_id": t.WorkspaceID, "name": t.Name, "source": string(t.Source), "revision": rev}
}
