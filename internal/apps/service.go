package apps

import (
	"cmp"
	"context"
	"database/sql"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"log/slog"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/oklog/ulid/v2"

	core "github.com/trebi-ai/trebi-artifacts"
	"github.com/trebi-ai/trebi/internal/artifacts"
	"github.com/trebi-ai/trebi/internal/audience"
	"github.com/trebi-ai/trebi/internal/home"
	"github.com/trebi-ai/trebi/internal/redact"
	"github.com/trebi-ai/trebi/internal/store"
)

// App is one app: an artifact with a row in the apps table.
type App struct {
	ArtifactID string `json:"artifact_id"`
	Workspace  string `json:"workspace"`
	Name       string `json:"name"`
	Version    int    `json:"version"` // the newest saved version
	Rev        int    `json:"rev"`     // its revision
	// InstalledVersion and InstalledRev name the version that v<n> holds.
	InstalledVersion int    `json:"installed_version"`
	InstalledRev     int    `json:"installed_rev"`
	InstallError     string `json:"install_error,omitempty"` // the output of a failed install
	// Stopped is true after a person stops the service of the app. It stays across a new version and a restart of the daemon.
	Stopped  bool     `json:"stopped"`
	Manifest Manifest `json:"manifest"`
	// OpenTo says who can open the app, outside this machine.
	OpenTo    OpenTo    `json:"open_to"`
	Revision  int64     `json:"revision"`
	CreatedAt time.Time `json:"created_at"`
	UpdatedAt time.Time `json:"updated_at"`
	// renderJSON is the storedRender of the newest version that has one.
	renderJSON string
	// guest is the password of the app. It is empty when the app has none.
	guest guestPassword
}

// OpenTo says who can open an app: everyone in its workspace, or the people that it lists. An admin can always open it.
type OpenTo struct {
	Everyone bool     `json:"everyone"`
	People   []string `json:"people"`
}

// guestPassword is the password of an app, for a person outside the workspace.
type guestPassword struct {
	Hash      string `json:"hash,omitempty"`
	ChangedAt string `json:"changed_at,omitempty"`
	ChangedBy string `json:"changed_by,omitempty"`
}

// OpensFor reports whether a person of the workspace of the app can open it. Case does not matter.
func (a App) OpensFor(p audience.Person) bool {
	return p.Admin() || a.OpenTo.Everyone || slices.ContainsFunc(a.OpenTo.People, func(name string) bool { return strings.EqualFold(name, p.Name) })
}

// serviceRoute reports whether the service of a answers the path rest under the app.
func (a App) serviceRoute(rest string) bool {
	svc := a.Manifest.Service
	return svc != nil && slices.ContainsFunc(svc.Routes, func(route string) bool { return strings.HasPrefix("/"+rest, route) })
}

// Options holds the limits of the service. The zero value gives the defaults.
type Options struct {
	SyncTimeout time.Duration // the limit of one install; the default is 10 minutes
	ToolTimeout time.Duration // the limit of one tool run inside the daemon; the default is 10 minutes
	Schedules   appSchedules  // nil: the schedules of the apps do not run
}

// ListOpts filters List. An empty Workspace lists the apps of every workspace.
type ListOpts struct {
	Workspace string
	Cursor    string // the next cursor of the last page
	Limit     int
}

// VersionFiles reads the files of a saved version from the artifact store, reads an artifact, and saves a version. *artifacts.Service implements it.
type VersionFiles interface {
	Files(ctx context.Context, id string, n int) ([]core.File, error)
	OpenFile(ctx context.Context, id string, n int, p string) (io.ReadCloser, core.File, error)
	Get(ctx context.Context, id string) (artifacts.Artifact, error)
	Put(ctx context.Context, o artifacts.PutOpts) (artifacts.Version, error)
}

// Service owns the rows of the apps table, the install of each version, the
// check of each save, and the data folder of each app. It is the only
// implementer of artifacts.AppHooks.
type Service struct {
	st        *store.Store
	bun       *Bun
	files     VersionFiles
	sup       *Supervisor    // nil: no service starts, and no tool runs
	checker   *Checker       // nil: a save has no check
	approvals *Approvals     // nil: a save asks no question, and a view carries no approval
	reviews   *Reviews       // nil: a view carries no review
	records   *Records       // nil: a save changes no table
	points    *Points        // nil: no restore points
	reminders *Reminders     // nil: the reminders of the apps do not run
	agents    agentDirectory // nil: a view names no agent, a run gets no app, and no list can be set
	viewers   *Viewers       // names the viewer of a chat
	opts      Options
	log       *slog.Logger
	// filesMu holds the writes of the files of a version into an install folder, so that two launches do not write one folder.
	filesMu  sync.Mutex
	launches launchBook
	applog   *AppLog
	icons    *Icons       // nil: a change of the look draws no icon
	chats    *Chats       // nil: an app has no chat
	catalog  *ViewCatalog // nil: a save does not check the views or the kit elements
	// hidden holds the secret values of each app that its log hides.
	hiddenMu sync.Mutex
	hidden   map[string]*redact.Set
	// scheduleInbox takes the item of a failed schedule. NewScheduleRunner sets it.
	scheduleInbox raiser
}

// installFolder is a folder v<n> of an app.
type installFolder struct {
	name string
	n    int
}

// querier is the database or a transaction.
type querier interface {
	QueryContext(ctx context.Context, query string, args ...any) (*sql.Rows, error)
}

// scanner is the row reader of the store.
type scanner interface{ Scan(dest ...any) error }

// Limits of the service.
const (
	defaultSyncTimeout = 10 * time.Minute
	defaultListLimit   = 50
	maxListLimit       = 200
	keepInstalls       = 2
	keepRenders        = 20
	installField       = "install"
)

// appSelect reads each column of an app.
const appSelect = `SELECT artifact_id, workspace_id, name, version, rev, installed_version, installed_rev, install_error, stopped, manifest_json,
	revision, created_at, updated_at, render_json, open_to_json, guest_password_json FROM apps`

var _ artifacts.AppHooks = (*Service)(nil)

// New makes the app service. It has no supervisor, no checker, and no
// approvals.
func New(st *store.Store, bun *Bun, files VersionFiles, opts Options) *Service {
	if opts.SyncTimeout <= 0 {
		opts.SyncTimeout = defaultSyncTimeout
	}
	s := &Service{st: st, bun: bun, files: files, opts: opts, launches: launchBook{byID: map[string]launchRec{}},
		log: slog.Default().With("source", "apps"), viewers: NewViewers(nil)}
	s.applog = NewAppLog(s, s)
	return s
}

// WithSupervisor wires the supervisor of the app services. A save of a new version then restarts a service, and a delete stops it.
func (s *Service) WithSupervisor(sup *Supervisor) *Service {
	s.sup = sup
	return s
}

// WithChecker wires the checker of a save. A save of an app with code then runs the check after its staging sync, and a failed step refuses the save. Nil keeps a save with no check.
func (s *Service) WithChecker(c *Checker) *Service {
	s.checker = c
	return s
}

// WithApprovals wires the approvals of the apps. A save of an app then asks a person for what the version needs, and the view of an app carries its approval.
func (s *Service) WithApprovals(a *Approvals) *Service {
	s.approvals = a
	return s
}

// WithReviews wires the security reviews of the apps. A save of an app that other people can open then queues a review, and the view of an app carries the review of its newest version.
func (s *Service) WithReviews(r *Reviews) *Service {
	s.reviews = r
	return s
}

// WithPeople wires the people of the workspaces. A call of a chat then names its viewer as a person.
func (s *Service) WithPeople(p peopleReader) *Service {
	s.viewers = NewViewers(p)
	return s
}

// WithRecords wires the records of the apps. A save then changes the tables of an app, and a delete closes them.
func (s *Service) WithRecords(r *Records) *Service {
	s.records = r
	return s
}

// Reminders gives the reminders of the apps, or nil.
func (s *Service) Reminders() *Reminders { return s.reminders }

// WithReminders wires the reminders of the apps. The view of an app then has them.
func (s *Service) WithReminders(r *Reminders) *Service {
	s.reminders = r
	return s
}

// Points gives the restore points of the apps, or nil.
func (s *Service) Points() *Points { return s.points }

// WithPoints wires the restore points of the apps.
func (s *Service) WithPoints(p *Points) *Service {
	s.points = p
	return s
}

// WithIcons wires the icon files of the apps. A change of the look then draws them.
func (s *Service) WithIcons(i *Icons) *Service {
	s.icons = i
	return s
}

// WithChats wires the chats of the apps. A delete then deletes their threads.
func (s *Service) WithChats(c *Chats) *Service {
	s.chats = c
	return s
}

// WithCatalog wires the view catalog. A save then checks the views and the kit elements of the pages.
func (s *Service) WithCatalog(c *ViewCatalog) *Service {
	s.catalog = c
	return s
}

// Design gives the look of an app that shows, and its glyph. Errors: store errors.
func (s *Service) Design(ctx context.Context, a App) (Design, Glyph, error) {
	sets, err := s.designSettings(ctx, s.st.DB(), a.ArtifactID)
	if err != nil {
		return Design{}, Glyph{}, err
	}
	return s.design(ctx, a, sets[a.ArtifactID])
}

// SetDesign changes the look that a person sets. It is a setting and not a
// version: the app does not restart, and no check runs. Errors:
// artifacts.ErrNotFound, *artifacts.InvalidError, and artifacts.ErrConflict
// for a stale revision.
func (s *Service) SetDesign(ctx context.Context, artifactID string, p DesignPatch, by string) (Design, error) {
	a, err := s.Get(ctx, artifactID)
	if err != nil {
		return Design{}, err
	}
	if errs := p.check(DefaultDesignKit()); len(errs) > 0 {
		return Design{}, &artifacts.InvalidError{Fields: errs}
	}
	if p.Color != nil && strings.HasPrefix(*p.Color, "#") {
		low := strings.ToLower(*p.Color)
		p.Color = &low
	}
	err = s.st.WithBusTx(ctx, func(tx *sql.Tx) error {
		sets, err := s.designSettings(ctx, tx, artifactID)
		if err != nil {
			return err
		}
		set := sets[artifactID]
		if p.Revision != 0 && p.Revision != set.Revision {
			return artifacts.ErrConflict
		}
		set.apply(p)
		set.Revision++
		if _, err := tx.ExecContext(ctx, `INSERT INTO app_design (artifact_id, color, icon, short_name, theme, updated_by, revision, updated_at)
			VALUES (?,?,?,?,?,?,?,?) ON CONFLICT (artifact_id) DO UPDATE SET color=excluded.color, icon=excluded.icon, short_name=excluded.short_name,
			theme=excluded.theme, updated_by=excluded.updated_by, revision=excluded.revision, updated_at=excluded.updated_at`,
			artifactID, set.Color, set.Icon, set.ShortName, set.Theme, by, set.Revision, time.Now().UTC().Format(time.RFC3339Nano)); err != nil {
			return err
		}
		_, err = store.AppendInTx(tx, designEvent(a, set.Revision))
		return err
	})
	if err != nil {
		return Design{}, err
	}
	return s.warmDesign(ctx, a)
}

// ResetDesign removes the look that a person set. Errors: artifacts.ErrNotFound.
func (s *Service) ResetDesign(ctx context.Context, artifactID, by string) (Design, error) {
	a, err := s.Get(ctx, artifactID)
	if err != nil {
		return Design{}, err
	}
	_, err = s.st.AppendEntity(ctx, func(tx *sql.Tx) error {
		_, err := tx.ExecContext(ctx, `DELETE FROM app_design WHERE artifact_id=?`, artifactID)
		return err
	}, designEvent(a, 0))
	if err != nil {
		return Design{}, err
	}
	s.log.InfoContext(ctx, "app.design_reset", "artifact_id", artifactID, "by", by)
	return s.warmDesign(ctx, a)
}

// designEvent is the thin frame of a change of the look.
func designEvent(a App, revision int64) store.BusEvent {
	return store.BusEvent{Topic: "app.design_changed", Entity: approvalEntity, EntityID: a.ArtifactID, Action: "updated", Revision: revision,
		Attrs: map[string]any{"workspace": a.Workspace, "artifact_id": a.ArtifactID}}
}

// Stage checks an app save and makes its staging folder. It parses the
// description, checks the bundle, refuses an endpoint with missing details
// unless the version exists, and refuses the name of another app on this
// machine. An app with a tool or a service gets a copy of the files in
// a staging folder and one install there; a failed install refuses the save
// and gives its output on the field install. With a checker, the stage
// then runs the check in that folder, and a failed step refuses the save
// with *CheckError. With a render step, an app with no code is checked in a
// staging folder too, and only its screenshots stay. With no render step, it
// gets no folder and no check.
// Errors: *artifacts.InvalidError, *CheckError, artifacts.ErrAppNameTaken,
// artifacts.ErrNoBun.
func (s *Service) Stage(ctx context.Context, b artifacts.AppBundle) (artifacts.AppStage, error) {
	m, errs := ParseManifest(b.Manifest)
	if len(errs) > 0 {
		return artifacts.AppStage{}, &artifacts.InvalidError{Fields: errs}
	}
	errs = m.CheckBundle(b.Files)
	if len(errs) == 0 && !b.Existing {
		errs = m.CheckEndpoints(b.Files)
	}
	if len(errs) > 0 {
		return artifacts.AppStage{}, &artifacts.InvalidError{Fields: errs}
	}
	if c := s.catalog; c != nil {
		errs = append(c.CheckViews(m.Views, m.Records, b.Files), c.CheckPages(b.Files, m.WebRoot())...)
		if len(errs) > 0 {
			return artifacts.AppStage{}, &artifacts.InvalidError{Fields: errs}
		}
	}
	taken, err := s.nameTaken(ctx, b.ArtifactID, b.Name)
	if err != nil {
		return artifacts.AppStage{}, err
	}
	if taken {
		return artifacts.AppStage{}, artifacts.ErrAppNameTaken
	}
	if s.records != nil {
		if err := s.records.stage(ctx, b.ArtifactID, m); err != nil {
			return artifacts.AppStage{}, err
		}
	}
	raw, err := json.Marshal(m)
	if err != nil {
		return artifacts.AppStage{}, err
	}
	renders := s.checker != nil && s.checker.opts.Render != nil
	if !m.HasCode() && !renders {
		return artifacts.AppStage{Manifest: raw}, nil
	}
	id := strings.ToLower(ulid.Make().String())
	dir := home.AppStagingDir(id)
	paths, err := filesOf(b.Files)
	if err == nil {
		err = unpack(dir, paths, func(p string) (io.ReadCloser, error) { return b.Files.Open(p) })
	}
	var out []byte
	if err == nil && m.HasCode() {
		out, err = s.install(ctx, dir)
	}
	if err != nil {
		_ = os.RemoveAll(dir) // the stage failed; nothing keeps the folder
		var inv *core.InvalidError
		switch {
		case errors.As(err, &inv), errors.Is(err, artifacts.ErrNoBun):
			return artifacts.AppStage{}, err
		}
		return artifacts.AppStage{}, invalidInstall(s.failure(out, err))
	}
	renderDir := ""
	if renders {
		renderDir = home.AppRenderStagingDir(id)
	}
	if err := s.check(ctx, dir, b, m, renderDir); err != nil {
		_ = os.RemoveAll(dir) // the check refused the save; nothing keeps the folder
		_ = os.RemoveAll(renderDir)
		return artifacts.AppStage{}, err
	}
	if !m.HasCode() {
		_ = os.RemoveAll(dir) // only the render stays
		dir = ""
	}
	return artifacts.AppStage{Dir: dir, Manifest: raw, HasCode: m.HasCode(), RenderDir: renderDir}, nil
}

// RecordTx writes the apps row of a saved version. It runs inside the
// transaction of the save and takes no lock: the save holds the bus lock
// until it commits. A unique violation on the name gives
// artifacts.ErrAppNameTaken.
func (s *Service) RecordTx(ctx context.Context, tx *sql.Tx, st artifacts.AppStage, a artifacts.Artifact, v artifacts.Version) error {
	ts := time.Now().UTC().Format(time.RFC3339Nano)
	_, err := tx.ExecContext(ctx, `INSERT INTO apps (artifact_id, workspace_id, name, version, rev, manifest_json, created_at, updated_at)
		VALUES (?,?,?,?,?,?,?,?) ON CONFLICT (artifact_id) DO UPDATE SET workspace_id=excluded.workspace_id, name=excluded.name,
		version=excluded.version, rev=excluded.rev, manifest_json=excluded.manifest_json, revision=apps.revision+1, updated_at=excluded.updated_at`,
		a.ID, a.Workspace, a.Name, v.N, v.Rev, string(st.Manifest), ts, ts)
	if uniqueViolation(err) {
		return fmt.Errorf("%w: %s", artifacts.ErrAppNameTaken, a.Name)
	}
	return err
}

// Activate runs after the commit of the save. It makes the data folder of
// the app. For a stage with code, it moves the staging folder to v<n> and
// installs there again. Then it writes the result on the row, logs
// app.installed or app.install_failed, asks the approval of the version,
// and tells the supervisor that the install changed. The approval comes
// first, so that the supervisor sees a new question through its gate. It
// returns no error: the version is saved, and the row carries a failure.
func (s *Service) Activate(ctx context.Context, st artifacts.AppStage, a artifacts.Artifact, v artifacts.Version) {
	if err := os.MkdirAll(home.AppDataDir(a.ID), 0o700); err != nil {
		s.log.ErrorContext(ctx, "app data folder", "artifact_id", a.ID, "err", err)
	}
	installErr := ""
	if st.HasCode && s.points != nil {
		s.points.beforeVersion(ctx, a.ID, st.Dir)
	}
	if st.HasCode {
		installErr = s.place(ctx, st, a.ID, v.N)
	}
	s.keepRender(ctx, st.RenderDir, a.ID, v.N)
	s.recordInstall(ctx, a.ID, a.Name, v.N, v.Rev, installErr)
	s.setSchedules(ctx, a.ID)
	s.approve(ctx, st, a, v)
	if s.records != nil {
		s.records.activate(ctx, a.ID)
		s.records.hub.CloseApp(a.ID, core.CloseNewVersion) // the pages of the last version connect again
	}
	s.reload(ctx, a.ID, installErr)
	if s.icons != nil {
		app, err := s.Get(ctx, a.ID)
		if err == nil {
			_, err = s.warmDesign(ctx, app)
		}
		if err != nil {
			s.log.WarnContext(ctx, "app icon draw", "artifact_id", a.ID, "err", err)
		}
	}
}

// Drop removes the staging folders of a save that made no version.
func (s *Service) Drop(st artifacts.AppStage) {
	for _, dir := range []string{st.Dir, st.RenderDir} {
		if dir != "" {
			_ = os.RemoveAll(dir)
		}
	}
}

// Removed stops the service of a deleted app, then removes its folder: its
// installs and its data.
func (s *Service) Removed(ctx context.Context, artifactID string) {
	if s.sup != nil {
		s.sup.Forget(ctx, artifactID) // the service must end before its folder goes
	}
	if s.records != nil {
		s.records.Forget(artifactID)
	}
	if s.opts.Schedules != nil {
		s.closeScheduleItems(ctx, artifactID, nil)
		if err := s.opts.Schedules.DeleteArtifact(ctx, artifactID); err != nil {
			s.log.WarnContext(ctx, "app schedules remove", "artifact_id", artifactID, "err", err)
		}
	}
	if s.reviews != nil {
		if err := s.reviews.Forget(ctx, artifactID); err != nil {
			s.log.WarnContext(ctx, "app review remove", "artifact_id", artifactID, "err", err)
		}
	}
	if s.chats != nil {
		if err := s.chats.Forget(ctx, artifactID); err != nil {
			s.log.WarnContext(ctx, "app chat remove", "artifact_id", artifactID, "err", err)
		}
	}
	if _, err := s.st.DB().ExecContext(ctx, `DELETE FROM app_feed_cursors WHERE artifact_id=?`, artifactID); err != nil {
		s.log.WarnContext(ctx, "app feed remove", "artifact_id", artifactID, "err", err)
	}
	if _, err := s.st.DB().ExecContext(ctx, `DELETE FROM app_reminders WHERE artifact_id=?`, artifactID); err != nil {
		s.log.WarnContext(ctx, "app reminders remove", "artifact_id", artifactID, "err", err)
	}
	if err := os.RemoveAll(home.AppDir(artifactID)); err != nil {
		s.log.WarnContext(ctx, "app folder remove", "artifact_id", artifactID, "err", err)
	}
}

// Get returns one app. Errors: artifacts.ErrNotFound.
func (s *Service) Get(ctx context.Context, artifactID string) (App, error) {
	a, err := scanApp(s.st.DB().QueryRowContext(ctx, appSelect+` WHERE artifact_id=?`, artifactID))
	if errors.Is(err, sql.ErrNoRows) {
		return App{}, artifacts.ErrNotFound
	}
	return a, err
}

// ByName returns the app of a name. The name of an app is unique on this
// machine. Errors: artifacts.ErrNotFound.
func (s *Service) ByName(ctx context.Context, name string) (App, error) {
	a, err := scanApp(s.st.DB().QueryRowContext(ctx, appSelect+` WHERE name=?`, name))
	if errors.Is(err, sql.ErrNoRows) {
		return App{}, artifacts.ErrNotFound
	}
	return a, err
}

// SetStopped records that a person stopped the service of an app, or that
// the person started it again. A save keeps the column. Errors:
// artifacts.ErrNotFound.
func (s *Service) SetStopped(ctx context.Context, artifactID string, on bool) error {
	res, err := s.st.DB().ExecContext(ctx, `UPDATE apps SET stopped=?, revision=revision+1, updated_at=? WHERE artifact_id=?`,
		on, time.Now().UTC().Format(time.RFC3339Nano), artifactID)
	if err != nil {
		return err
	}
	if n, err := res.RowsAffected(); err == nil && n == 0 {
		return artifacts.ErrNotFound
	}
	return err
}

// List returns the apps in the order name, artifact_id, and the cursor of
// the next page. Limit defaults to 50 and is at most 200. A cursor that List
// did not make gives an error that wraps artifacts.ErrBadCursor.
func (s *Service) List(ctx context.Context, o ListOpts) ([]App, string, error) {
	limit := o.Limit
	switch {
	case limit <= 0:
		limit = defaultListLimit
	case limit > maxListLimit:
		limit = maxListLimit
	}
	q, args := appSelect+` WHERE 1=1`, []any{}
	if o.Workspace != "" {
		q, args = q+` AND workspace_id=?`, append(args, o.Workspace)
	}
	if o.Cursor != "" {
		name, id, err := parseAppCursor(o.Cursor)
		if err != nil {
			return nil, "", err
		}
		q, args = q+` AND (name > ? OR (name = ? AND artifact_id > ?))`, append(args, name, name, id)
	}
	rows, err := s.st.DB().QueryContext(ctx, q+` ORDER BY name, artifact_id LIMIT ?`, append(args, limit+1)...)
	if err != nil {
		return nil, "", err
	}
	out, err := scanApps(rows)
	if err != nil {
		return nil, "", err
	}
	next := ""
	if len(out) > limit {
		out = out[:limit]
		next = appCursor(out[limit-1])
	}
	return out, next, nil
}

// Reconcile puts each app back in the state of its row. It runs at the
// start of the daemon. It removes the staging folders and the trash, and
// each app folder that has no row. It installs the saved version again when
// its install is missing, is another version, or failed. An install failure
// goes on the row. Only a store error is an error.
func (s *Service) Reconcile(ctx context.Context) error {
	_ = os.RemoveAll(home.AppStagingRoot()) // a save that did not end left it
	rows, err := s.st.DB().QueryContext(ctx, appSelect+` ORDER BY name`)
	if err != nil {
		return err
	}
	list, err := scanApps(rows)
	if err != nil {
		return err
	}
	known := make(map[string]bool, len(list))
	for _, a := range list {
		known[a.ArtifactID] = true
		_ = os.RemoveAll(home.AppTrashDir(a.ArtifactID))
	}
	removeOrphans(known)
	for _, a := range list {
		if err := ctx.Err(); err != nil {
			return err
		}
		s.repair(ctx, a)
		s.setSchedules(ctx, a.ArtifactID)
	}
	return nil
}

// Hold stops the services of the apps of a workspace, and keeps them stopped
// until the result ends the hold. A move calls it before it reads the data
// folders of the apps: a service writes there. It also closes the record
// handles of the apps. With no supervisor, it stops no service. Errors: store
// errors.
func (s *Service) Hold(ctx context.Context, workspaceID string) (func(), error) {
	list, err := s.ofWorkspace(ctx, workspaceID)
	if err != nil {
		return nil, err
	}
	if s.records != nil {
		for _, a := range list {
			s.records.pool.Close(home.AppDataDir(a.ArtifactID))
		}
	}
	if s.sup == nil {
		return func() {}, nil
	}
	s.sup.Hold(ctx, workspaceID, list)
	return func() {
		// The rows can change during the hold: a retired app is stopped now. Each start reads its row again, so the rows of the start of the hold are safe when the read fails.
		endCtx := context.WithoutCancel(ctx)
		fresh, err := s.ofWorkspace(endCtx, workspaceID)
		if err != nil {
			s.log.WarnContext(endCtx, "app hold end", "workspace_id", workspaceID, "err", err)
			fresh = list
		}
		s.sup.EndHold(endCtx, workspaceID, fresh)
	}, nil
}

// LockData closes the record files of the apps of a workspace, and none opens
// until unlock. A restore calls it before it changes the data folders over: a
// handle that opened before would read and write the old files.
func (s *Service) LockData(ctx context.Context, workspaceID string) (unlock func(), err error) {
	list, err := s.ofWorkspace(ctx, workspaceID)
	if err != nil || s.records == nil {
		return func() {}, err
	}
	unlocks := make([]func(), len(list))
	for i, a := range list {
		unlocks[i] = s.records.pool.Lock(home.AppDataDir(a.ArtifactID))
	}
	return func() {
		for _, fn := range unlocks {
			fn()
		}
	}, nil
}

// Retire marks the apps of a workspace stopped for good: the workspace moved
// to another machine. The column is that of the stop of a person, so each
// service also stays stopped after a restart of the daemon. Errors: store
// errors.
func (s *Service) Retire(ctx context.Context, workspaceID string) error {
	list, err := s.ofWorkspace(ctx, workspaceID)
	if err != nil {
		return err
	}
	var errs []error
	for _, a := range list {
		// A deleted app has no row left to stop.
		if err := s.SetStopped(ctx, a.ArtifactID, true); err != nil && !errors.Is(err, artifacts.ErrNotFound) {
			errs = append(errs, err)
		}
	}
	return errors.Join(errs...)
}

// Adopt installs the apps of a workspace that moved to this machine. A moved
// row holds no install, so each app gets its data folder and the install of
// its saved version. An install failure goes on the row of its app. Errors:
// store errors.
func (s *Service) Adopt(ctx context.Context, workspaceID string) error {
	list, err := s.ofWorkspace(ctx, workspaceID)
	if err != nil {
		return err
	}
	for _, a := range list {
		if err := ctx.Err(); err != nil {
			return err
		}
		if err := os.MkdirAll(home.AppDataDir(a.ArtifactID), 0o700); err != nil {
			s.log.ErrorContext(ctx, "app data folder", "artifact_id", a.ArtifactID, "err", err)
		}
		s.repair(ctx, a)
		s.setSchedules(ctx, a.ArtifactID)
	}
	return nil
}

// ofWorkspace lists the apps of a workspace, by name.
func (s *Service) ofWorkspace(ctx context.Context, workspaceID string) ([]App, error) {
	rows, err := s.st.DB().QueryContext(ctx, appSelect+` WHERE workspace_id=? ORDER BY name`, workspaceID)
	if err != nil {
		return nil, err
	}
	return scanApps(rows)
}

// nameTaken reports whether an app with another artifact id has name.
func (s *Service) nameTaken(ctx context.Context, artifactID, name string) (bool, error) {
	var other string
	err := s.st.DB().QueryRowContext(ctx, `SELECT artifact_id FROM apps WHERE name=?`, name).Scan(&other)
	if errors.Is(err, sql.ErrNoRows) {
		return false, nil
	}
	return err == nil && other != artifactID, err
}

// approve is the review and the approval step of a save. The review comes first, so that the question knows its state. An error leaves the version saved.
func (s *Service) approve(ctx context.Context, st artifacts.AppStage, a artifacts.Artifact, v artifacts.Version) {
	var m Manifest
	if err := json.Unmarshal(st.Manifest, &m); err != nil {
		s.log.WarnContext(ctx, "app approval", "artifact_id", a.ID, "err", err)
		return
	}
	if s.reviews != nil {
		if err := s.reviews.Saved(ctx, a, v, m, st.Rename); err != nil {
			s.log.WarnContext(ctx, "app review", "artifact_id", a.ID, "err", err)
		}
	}
	if s.approvals != nil && !st.Rename {
		if err := s.approvals.Saved(ctx, a, v, m); err != nil {
			s.log.WarnContext(ctx, "app approval", "artifact_id", a.ID, "err", err)
		}
	}
}

// reload tells the supervisor that the install of an app changed: a save
// installed a version, or the reconcile at the start repaired one. A failed
// install changes nothing for a service that runs.
func (s *Service) reload(ctx context.Context, id, installErr string) {
	if s.sup == nil || installErr != "" {
		return
	}
	app, err := s.Get(ctx, id)
	if err != nil {
		s.log.ErrorContext(ctx, "app reload", "artifact_id", id, "err", err)
		return
	}
	s.sup.Reload(ctx, app)
}

// storedRender is render_json of the row of an app: the report of one version.
type storedRender struct {
	Version int `json:"version"`
	RenderReport
}

// RenderReport is the report of the render step of version n of an app. n 0 is the current version. Errors: artifacts.ErrNotFound.
func (s *Service) RenderReport(ctx context.Context, id string, n int) (RenderReport, error) {
	var out RenderReport
	dir, err := s.renderDir(ctx, id, n)
	if err != nil {
		return out, err
	}
	raw, err := os.ReadFile(filepath.Join(dir, renderReportFile))
	if errors.Is(err, fs.ErrNotExist) {
		return out, artifacts.ErrNotFound
	}
	if err != nil {
		return out, err
	}
	return out, json.Unmarshal(raw, &out)
}

// RenderShot opens the screenshot of one size of version n of an app. n 0 is the current version. Errors: artifacts.ErrNotFound.
func (s *Service) RenderShot(ctx context.Context, id string, n int, size string) (*os.File, error) {
	if !slices.ContainsFunc(renderSizes, func(r RenderSize) bool { return r.Name == size }) {
		return nil, artifacts.ErrNotFound
	}
	dir, err := s.renderDir(ctx, id, n)
	if err != nil {
		return nil, err
	}
	f, err := os.Open(filepath.Join(dir, size+".png"))
	if errors.Is(err, fs.ErrNotExist) {
		return nil, artifacts.ErrNotFound
	}
	return f, err
}

// warmDesign resolves the look of a after a change and draws its icons.
func (s *Service) warmDesign(ctx context.Context, a App) (Design, error) {
	d, g, err := s.Design(ctx, a)
	if err == nil && s.icons != nil {
		s.icons.Warm(context.WithoutCancel(ctx), a.ArtifactID, d, g)
	}
	return d, err
}

// design resolves the look of a with the setting set.
func (s *Service) design(ctx context.Context, a App, set DesignSetting) (Design, Glyph, error) {
	var custom Glyph
	if file, ok := strings.CutPrefix(a.Manifest.Design.Icon, glyphFile); ok && set.Icon == nil {
		var err error
		if custom, err = s.glyphOf(ctx, a, file); err != nil {
			return Design{}, Glyph{}, err
		}
	}
	kit := DefaultDesignKit()
	d := kit.Resolve(a.Manifest.Title, a.Manifest.Design, custom, set)
	g, _ := kit.glyphFor(d.Icon, custom) // Resolve checked it
	return d, g, nil
}

// glyphOf reads the icon file of the version of a. A file that is gone or
// that does not pass gives no glyph, so the look takes the default icon.
func (s *Service) glyphOf(ctx context.Context, a App, file string) (Glyph, error) {
	rc, _, err := s.files.OpenFile(ctx, a.ArtifactID, a.Version, file)
	var raw []byte
	if err == nil {
		raw, err = io.ReadAll(io.LimitReader(rc, maxGlyphBytes+1))
		err = errors.Join(err, rc.Close())
	}
	if errors.Is(err, artifacts.ErrNotFound) {
		s.log.WarnContext(ctx, "app icon file", "artifact_id", a.ArtifactID, "file", file, "err", err)
		return Glyph{}, nil
	}
	if err != nil {
		return Glyph{}, err
	}
	g, err := ParseGlyph(raw)
	if err != nil {
		s.log.WarnContext(ctx, "app icon file", "artifact_id", a.ArtifactID, "file", file, "err", err)
	}
	return g, nil
}

// designSettings reads the settings of the apps in ids, by id, in one query.
func (s *Service) designSettings(ctx context.Context, q querier, ids ...string) (map[string]DesignSetting, error) {
	out := make(map[string]DesignSetting, len(ids))
	if len(ids) == 0 {
		return out, nil
	}
	args := make([]any, len(ids))
	for i, id := range ids {
		args[i] = id
	}
	rows, err := q.QueryContext(ctx, `SELECT artifact_id, color, icon, short_name, theme, updated_by, revision, updated_at
		FROM app_design WHERE artifact_id IN (?`+strings.Repeat(",?", len(ids)-1)+`)`, args...)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	for rows.Next() {
		var id, updated string
		var set DesignSetting
		if err := rows.Scan(&id, &set.Color, &set.Icon, &set.ShortName, &set.Theme, &set.UpdatedBy, &set.Revision, &updated); err != nil {
			return nil, err
		}
		set.UpdatedAt = store.ParseTS(updated)
		out[id] = set
	}
	return out, rows.Err()
}

// install runs one install of the app in dir under the limit of
// Options.SyncTimeout.
func (s *Service) install(ctx context.Context, dir string) ([]byte, error) {
	ctx, cancel := context.WithTimeout(ctx, s.opts.SyncTimeout)
	defer cancel()
	if err := s.bun.Ready(ctx, true); err != nil {
		return nil, err
	}
	return s.bun.Install(ctx, dir)
}

func (s *Service) renderDir(ctx context.Context, id string, n int) (string, error) {
	a, err := s.Get(ctx, id)
	if err != nil {
		return "", err
	}
	return home.AppRenderDir(id, cmp.Or(n, a.Version)), nil
}

// failure is the text of a failed install: its output, or the reason when it
// wrote nothing.
func (s *Service) failure(out []byte, err error) string {
	reason := cmp.Or(strings.TrimSpace(string(out)), err.Error())
	if errors.Is(err, context.DeadlineExceeded) {
		reason += "\nThe install did not end in " + s.opts.SyncTimeout.String() + "."
	}
	return "bun install failed:\n" + reason
}

// check runs the checker of a save on the staged bundle in dir and logs
// app.checked. With no checker, it returns nil. It returns the error of the
// checker unchanged: *CheckError when a step failed.
func (s *Service) check(ctx context.Context, dir string, b artifacts.AppBundle, m Manifest, renderDir string) error {
	if s.checker == nil {
		return nil
	}
	start := time.Now()
	report, err := s.checker.CheckSave(ctx, dir, b.Name, m, m.codeKey(b.Name, b.Sums), CheckRun{ID: b.ArtifactID, Out: renderDir})
	step := ""
	if failed, ok := report.Failed(); ok {
		step = string(failed.Step)
	}
	var render CheckStatus
	if report.Render != nil {
		render = report.Render.Status
	}
	s.log.InfoContext(ctx, "app.checked", "artifact_id", b.ArtifactID, "workspace", b.Workspace, "name", b.Name,
		"passed", err == nil, "step", step, "reused", report.Reused, "render", render, "took_ms", time.Since(start).Milliseconds())
	// A new app has no log yet.
	if _, gone := s.Get(context.WithoutCancel(ctx), b.ArtifactID); gone == nil {
		s.writeTrebi(ctx, b.ArtifactID, report.logLine(err))
	}
	return err
}

// keepRender moves the screenshots of a save to the folder of version n, writes the report on the row, and keeps the folders of the newest versions. A failure is logged: the version is saved.
func (s *Service) keepRender(ctx context.Context, staged, id string, n int) {
	if staged == "" {
		return
	}
	final := home.AppRenderDir(id, n)
	err := os.MkdirAll(filepath.Dir(final), 0o700)
	if err == nil {
		_ = os.RemoveAll(final) // a revision of the version
		err = os.Rename(staged, final)
	}
	var stored storedRender
	var raw []byte
	if err == nil {
		raw, err = os.ReadFile(filepath.Join(final, renderReportFile))
	}
	if err == nil {
		err = json.Unmarshal(raw, &stored)
	}
	if err == nil {
		stored.Version = n
		raw, err = json.Marshal(stored)
	}
	if err == nil {
		_, err = s.st.DB().ExecContext(ctx, `UPDATE apps SET render_json=? WHERE artifact_id=?`, string(raw), id)
	}
	if err != nil {
		s.log.WarnContext(ctx, "app render keep", "artifact_id", id, "version", n, "err", err)
		return
	}
	entries, err := os.ReadDir(filepath.Dir(final))
	if err != nil {
		return
	}
	var versions []int
	for _, e := range entries {
		if v, err := strconv.Atoi(strings.TrimPrefix(e.Name(), "v")); err == nil {
			versions = append(versions, v)
		}
	}
	slices.Sort(versions)
	for _, v := range versions[:max(0, len(versions)-keepRenders)] {
		_ = os.RemoveAll(home.AppRenderDir(id, v))
	}
}

// place moves the staging folder of st to v<n> and installs it there again.
// The result is the text of a failed install, or "".
func (s *Service) place(ctx context.Context, st artifacts.AppStage, id string, n int) string {
	if err := makeRoom(id, n); err != nil {
		return err.Error()
	}
	final := home.AppVersionDir(id, n)
	if err := os.MkdirAll(home.AppDir(id), 0o700); err != nil {
		return err.Error()
	}
	if err := os.Rename(st.Dir, final); err != nil {
		return err.Error()
	}
	out, err := s.install(ctx, final)
	if err != nil {
		return s.failure(out, err)
	}
	keepFolders(id, keepInstalls)
	_ = os.RemoveAll(home.AppTrashDir(id))
	return ""
}

// recordInstall writes the result of an install on the row and logs
// app.installed or app.install_failed.
func (s *Service) recordInstall(ctx context.Context, id, name string, n, rev int, installErr string) {
	event := "app.installed"
	if installErr != "" {
		event = "app.install_failed"
	}
	err := s.st.WithBusTx(ctx, func(tx *sql.Tx) error {
		var workspace string
		if err := tx.QueryRowContext(ctx, `UPDATE apps SET installed_version=?, installed_rev=?, install_error=?, revision=revision+1, updated_at=?
			WHERE artifact_id=? RETURNING workspace_id`, n, rev, installErr, time.Now().UTC().Format(time.RFC3339Nano), id).Scan(&workspace); err != nil {
			return err
		}
		// An open page of the app loads again on this frame.
		_, err := store.AppendInTx(tx, store.BusEvent{Topic: event, Attrs: map[string]any{"artifact_id": id, "name": name, "workspace": workspace}})
		return err
	})
	if err != nil {
		s.log.ErrorContext(ctx, "app install row", "artifact_id", id, "name", name, "version", n, "rev", rev, "err", err)
		return
	}
	s.log.InfoContext(ctx, event, "artifact_id", id, "name", name, "version", n, "rev", rev, "error", installErr)
}

// repair installs the saved version of a again when the install is missing,
// is another version, or failed.
func (s *Service) repair(ctx context.Context, a App) {
	folder := home.AppVersionDir(a.ArtifactID, a.Version)
	if a.InstalledVersion == a.Version && a.InstalledRev == a.Rev && a.InstallError == "" && (!a.Manifest.HasCode() || isDir(folder)) {
		return
	}
	installErr := ""
	if a.Manifest.HasCode() {
		installErr = s.reinstall(ctx, &a)
	}
	s.recordInstall(ctx, a.ArtifactID, a.Name, a.Version, a.Rev, installErr)
	s.reload(ctx, a.ArtifactID, installErr)
}

// reinstall unpacks the saved version of a into v<n> and installs it. The
// result is the text of a failed install, or "".
func (s *Service) reinstall(ctx context.Context, a *App) string {
	id, n := a.ArtifactID, a.Version
	dir := home.AppVersionDir(id, n)
	_ = os.RemoveAll(dir) // a crash can leave half of it
	var out []byte
	err := s.unpackVersion(ctx, *a, n)
	if err == nil {
		out, err = s.install(ctx, dir)
	}
	if err != nil {
		_ = os.RemoveAll(dir)
		return s.failure(out, err)
	}
	return ""
}

// invalidInstall is the refusal of a save whose install failed.
func invalidInstall(msg string) error {
	return &core.InvalidError{Fields: []core.FieldError{{Field: installField, Message: msg}}}
}

// unpack writes each file into dir. A path that is not clean stops it, so
// no file lands outside dir.
func unpack(dir string, files []string, open func(string) (io.ReadCloser, error)) error {
	for _, p := range files {
		if !cleanPath(p) {
			return &core.InvalidError{Fields: []core.FieldError{{Field: "path", Message: fmt.Sprintf("%q must be a clean relative path", p)}}}
		}
	}
	for _, p := range files {
		dst := filepath.Join(dir, filepath.FromSlash(p))
		if err := os.MkdirAll(filepath.Dir(dst), 0o755); err != nil {
			return err
		}
		if err := copyFile(dst, p, open); err != nil {
			return err
		}
	}
	return nil
}

// copyFile writes the file p of the bundle to dst.
func copyFile(dst, p string, open func(string) (io.ReadCloser, error)) error {
	rc, err := open(p)
	if err != nil {
		return err
	}
	f, err := os.OpenFile(dst, os.O_CREATE|os.O_WRONLY|os.O_EXCL, 0o644)
	if err != nil {
		_ = rc.Close()
		return err
	}
	_, copyErr := io.Copy(f, rc)
	if err := errors.Join(copyErr, rc.Close(), f.Close()); err != nil {
		return fmt.Errorf("write %s: %w", dst, err)
	}
	return nil
}

// filesOf lists the files of a bundle. It leaves out each path that a save leaves out, such as node_modules.
func filesOf(fsys fs.FS) ([]string, error) {
	var out []string
	err := fs.WalkDir(fsys, ".", func(p string, d fs.DirEntry, err error) error {
		switch {
		case err != nil:
			return err
		case p == ".":
			return nil
		case d.IsDir() && core.Skip(p):
			return fs.SkipDir
		case d.IsDir() || core.Skip(p):
			return nil
		}
		out = append(out, p)
		return nil
	})
	return out, err
}

// pathsOf lists the paths of the files of a version.
func pathsOf(files []core.File) []string {
	out := make([]string, len(files))
	for i, f := range files {
		out[i] = f.Path
	}
	return out
}

// makeRoom moves an install folder that is at final to the trash of the app.
func makeRoom(id string, n int) error {
	final := home.AppVersionDir(id, n)
	if _, err := os.Lstat(final); errors.Is(err, fs.ErrNotExist) {
		return nil
	} else if err != nil {
		return err
	}
	if err := os.MkdirAll(home.AppTrashDir(id), 0o700); err != nil {
		return err
	}
	return os.Rename(final, filepath.Join(home.AppTrashDir(id), strings.ToLower(ulid.Make().String())))
}

// keepFolders removes the install folders of an app but the newest keep.
func keepFolders(id string, keep int) {
	entries, err := os.ReadDir(home.AppDir(id))
	if err != nil {
		return
	}
	var folders []installFolder
	for _, e := range entries {
		if number, ok := strings.CutPrefix(e.Name(), "v"); e.IsDir() && ok && number != "" {
			if n, err := strconv.Atoi(number); err == nil {
				folders = append(folders, installFolder{name: e.Name(), n: n})
			}
		}
	}
	slices.SortFunc(folders, func(a, b installFolder) int { return b.n - a.n })
	for _, f := range folders[min(keep, len(folders)):] {
		_ = os.RemoveAll(filepath.Join(home.AppDir(id), f.name))
	}
}

// removeOrphans removes each app folder that has no row: a crash deleted
// the artifact and left half of its app.
func removeOrphans(known map[string]bool) {
	entries, err := os.ReadDir(home.AppsDir())
	if err != nil {
		return
	}
	for _, e := range entries {
		if e.IsDir() && e.Name() != filepath.Base(home.AppStagingRoot()) && !known[e.Name()] {
			_ = os.RemoveAll(filepath.Join(home.AppsDir(), e.Name()))
		}
	}
}

// isDir reports whether p is a folder.
func isDir(p string) bool {
	fi, err := os.Stat(p)
	return err == nil && fi.IsDir()
}

// appCursor marks the end of a page of List: the name and the id of its last app.
func appCursor(a App) string {
	return base64.RawURLEncoding.EncodeToString([]byte(a.Name + "|" + a.ArtifactID))
}

// parseAppCursor reads a cursor of List.
func parseAppCursor(c string) (name, id string, err error) {
	b, err := base64.RawURLEncoding.DecodeString(c)
	if err != nil {
		return "", "", badCursor()
	}
	name, id, ok := strings.Cut(string(b), "|")
	if !ok || name == "" || !strings.HasPrefix(id, "art_") {
		return "", "", badCursor()
	}
	return name, id, nil
}

func badCursor() error {
	return fmt.Errorf("%w: the app list makes its cursors, and this one is not one of them", artifacts.ErrBadCursor)
}

// scanApp reads one row of an app.
func scanApp(row scanner) (App, error) {
	var a App
	var manifest, created, updated, openTo, guest string
	err := row.Scan(&a.ArtifactID, &a.Workspace, &a.Name, &a.Version, &a.Rev, &a.InstalledVersion, &a.InstalledRev, &a.InstallError, &a.Stopped,
		&manifest, &a.Revision, &created, &updated, &a.renderJSON, &openTo, &guest)
	if err != nil {
		return App{}, err
	}
	// A value that does not parse must not open the app.
	if err := errors.Join(json.Unmarshal([]byte(openTo), &a.OpenTo), json.Unmarshal([]byte(guest), &a.guest)); err != nil {
		return App{}, fmt.Errorf("app %s: %w", a.ArtifactID, err)
	}
	m, errs := parseManifest([]byte(manifest), nil)
	if len(errs) > 0 {
		return App{}, fmt.Errorf("app %s: %s", a.ArtifactID, errs[0])
	}
	a.Manifest = m
	a.CreatedAt, a.UpdatedAt = store.ParseTS(created), store.ParseTS(updated)
	return a, nil
}

// scanApps reads each row of a result.
func scanApps(rows *sql.Rows) ([]App, error) {
	defer rows.Close()
	out := []App{}
	for rows.Next() {
		a, err := scanApp(rows)
		if err != nil {
			return nil, err
		}
		out = append(out, a)
	}
	return out, rows.Err()
}

// uniqueViolation reports a unique conflict. The text is matched because
// SQLite and Postgres spell constraints differently.
func uniqueViolation(err error) bool {
	return err != nil && (strings.Contains(err.Error(), "UNIQUE constraint failed") || strings.Contains(err.Error(), "duplicate key"))
}
