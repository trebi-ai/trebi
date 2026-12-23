package artifacts

import (
	"cmp"
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"io/fs"

	core "github.com/trebi-ai/trebi-artifacts"
)

// AppBundle is the merged file set of one app save, before the transaction.
type AppBundle struct {
	Workspace  string
	ArtifactID string // "" for a new artifact
	Name       string
	Title      string
	Owner      Origin
	Manifest   []byte
	Files      fs.FS
	Sums       map[string]string // path to the sha256 of each file of Files
}

// AppStage is the result of a stage. Dir is "" when the app has no tool and
// no service. Rename is true for a save that changes the name of the app: the
// activation keeps the approval and the access of the version before.
type AppStage struct {
	Dir      string
	Manifest []byte
	HasCode  bool
	Rename   bool
	// RenderDir holds the screenshots of the check of the save, or is empty.
	RenderDir string
}

// AppHooks is the seam between the save of an artifact and the app service.
// The apps package imports artifacts, so artifacts cannot import apps. The
// app service is the only implementer.
type AppHooks interface {
	// Stage checks an app save and makes its staging folder, before the
	// transaction of the save.
	Stage(ctx context.Context, b AppBundle) (AppStage, error)
	// RecordTx writes the apps row inside the transaction of the save. It
	// takes no lock: the save holds the bus lock.
	RecordTx(ctx context.Context, tx *sql.Tx, st AppStage, a Artifact, v Version) error
	// Activate installs the saved version after the commit. It returns no
	// error: the version is saved, and the apps row carries a failure.
	Activate(ctx context.Context, st AppStage, a Artifact, v Version)
	// Drop removes the staging folder of a save that made no version.
	Drop(st AppStage)
	// Removed removes what a deleted artifact leaves, after the commit.
	Removed(ctx context.Context, artifactID string)
}

// appStage is a stage on its way through the save: the stage, and the head
// of the artifact that it saw. existing is false for a new artifact. The
// head is 0 when the newest version of the artifact has no row.
type appStage struct {
	stage          AppStage
	headN, headRev int
	existing       bool
}

var (
	// ErrAppNameTaken is a save of an app with the name of another app on this machine.
	ErrAppNameTaken = errors.New("another app on this machine has this name")
	// ErrNoUV is a save of an app with code on a machine that has no uv.
	ErrNoUV = errors.New("uv is not on this machine")
	// ErrNoDeno is a save of an app with Deno code on a machine that has no Deno.
	ErrNoDeno = errors.New("deno is not on this machine")
	// ErrNoBun is a save of an app with Bun code on a machine that has no Bun.
	ErrNoBun = errors.New("bun is not on this machine")
)

// AppTokenPrefix starts an app token. The bridge of a page turns it into a short cap (bridge.go).
const AppTokenPrefix = "tat_"

// AppGrant is what an app token opens: one version of one app.
type AppGrant struct {
	ArtifactID string
	N          int
	Name       string
}

// AppTokens resolves the app tokens that this daemon minted. The app service implements it.
type AppTokens interface {
	Resolve(token string) (AppGrant, bool)
}

// AppRecords is the records of the apps as the db capability reads and writes
// them: typ is a record type, id is a record id, and a doc is the fields object.
type AppRecords interface {
	// DBGet gives nil for a record that is not there.
	DBGet(ctx context.Context, artifactID string, v *AppViewer, typ, id string) (*DBRecord, error)
	DBPut(ctx context.Context, artifactID string, v *AppViewer, typ, id string, doc json.RawMessage, ifRevision int64) (DBRecord, error)
	DBList(ctx context.Context, artifactID string, v *AppViewer, typ, after string, limit int) (DBListResult, error)
	// DBDelete gives false for a record that is not there.
	DBDelete(ctx context.Context, artifactID string, v *AppViewer, typ, id string) (bool, error)
}

// WithAppRecords wires the records of the apps. With none, the db capability keeps documents only.
func (s *Service) WithAppRecords(r AppRecords) *Service {
	s.appRecords = r
	return s
}

// WithApps wires the hooks of the app service. Nil keeps the save of today:
// no apps row and no install.
func (s *Service) WithApps(h AppHooks) *Service {
	s.apps = h
	return s
}

// WithAppTokens wires the resolver of app tokens. With none, an app token opens nothing.
func (s *Service) WithAppTokens(t AppTokens) *Service {
	s.appTokens = t
	return s
}

// stageApp makes the app stage of a save. It runs outside the transaction,
// so the install holds no lock. It reads the same file set that the
// transaction reads. A save that is not an app gives nil.
func (s *Service) stageApp(ctx context.Context, o PutOpts, in []staged) (*appStage, error) {
	db := s.st.DB()
	cur, err := s.current(ctx, db, o)
	if err != nil {
		return nil, err
	}
	var h *head
	if cur != nil {
		if h, err = s.latestHead(ctx, db, cur); err != nil {
			return nil, err
		}
	}
	// A stale save stops here, before the install. The transaction checks it again.
	if err := s.checkStale(cur, h, o); err != nil {
		return nil, err
	}
	set, _, err := s.mergeFiles(ctx, db, cur, h, o, in)
	if err != nil {
		return nil, err
	}
	m, raw, err := s.setManifest(set)
	if err != nil {
		return nil, err
	}
	if m == nil || m.Schema != AppSchema {
		return nil, s.noApp(ctx, cur)
	}
	return s.runStage(ctx, o, cur, h, set, raw)
}

// noApp is nil for a save that is not an app. An artifact that is an app
// cannot lose its description.
func (s *Service) noApp(ctx context.Context, cur *Artifact) error {
	if cur == nil {
		return nil
	}
	isApp, err := s.hasAppRow(ctx, cur.ID)
	if err != nil || !isApp {
		return err
	}
	return invalid("manifest", "an app needs trebi.json with schema %s", AppSchema)
}

// runStage checks the file set and runs the stage of the app service. The
// paths and the limits must hold before the files go to a folder on disk.
func (s *Service) runStage(ctx context.Context, o PutOpts, cur *Artifact, h *head, set map[string]File, raw []byte) (*appStage, error) {
	if _, err := core.Check(ctx, s.fileSet(set), core.CheckOptions{MaxBytes: s.cfg.MaxVersionBytes, MaxFiles: s.cfg.MaxFiles}); err != nil {
		return nil, err
	}
	sums := make(map[string]string, len(set))
	for p, f := range set {
		sums[p] = f.SHA256
	}
	b := AppBundle{Workspace: o.Workspace, Name: o.Name, Title: cmp.Or(o.Title, o.Name), Owner: o.Origin, Manifest: raw, Files: s.fileSet(set), Sums: sums}
	if cur != nil {
		b.ArtifactID, b.Name, b.Title = cur.ID, cmp.Or(o.Rename, cur.Name), cmp.Or(o.Title, cur.Title)
	}
	st, err := s.apps.Stage(ctx, b)
	if err != nil {
		return nil, err
	}
	st.Rename = o.Rename != ""
	as := &appStage{stage: st, existing: cur != nil}
	if h != nil {
		as.headN, as.headRev = h.n, h.rev
	}
	return as, nil
}

// staleHead is the error of a save whose head moved after its stage. The
// stage is then of an older file set. cur and h are what the transaction
// reads.
func (st *appStage) staleHead(cur *Artifact, h *head) error {
	switch {
	case cur == nil && !st.existing:
		return nil
	case cur != nil && st.existing && sameHead(h, st.headN, st.headRev):
		return nil
	}
	latest := st.headN
	if cur != nil {
		latest = cur.LatestVersion
	}
	return &StaleError{Latest: latest}
}

// sameHead reports whether h is the head that a stage saw: no head row
// (n is 0), or the same version and revision.
func sameHead(h *head, n, rev int) bool {
	if (h == nil) != (n == 0) {
		return false
	}
	return h == nil || (h.n == n && h.rev == rev)
}

// hasAppRow reports whether the artifact id has a row in apps.
func (s *Service) hasAppRow(ctx context.Context, id string) (bool, error) {
	var has bool
	err := s.st.DB().QueryRowContext(ctx, `SELECT EXISTS(SELECT 1 FROM apps WHERE artifact_id=?)`, id).Scan(&has)
	return has, err
}
