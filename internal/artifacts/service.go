package artifacts

import (
	"bytes"
	"cmp"
	"context"
	"crypto/sha256"
	"database/sql"
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"log/slog"
	"maps"
	"mime"
	"net/http"
	"path"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/oklog/ulid/v2"

	core "github.com/trebi-ai/trebi-artifacts"
	"github.com/trebi-ai/trebi-artifacts/elements"
	"github.com/trebi-ai/trebi/internal/chart"
	"github.com/trebi-ai/trebi/internal/config"
	"github.com/trebi-ai/trebi/internal/email"
	"github.com/trebi-ai/trebi/internal/files"
	"github.com/trebi-ai/trebi/internal/job"
	"github.com/trebi-ai/trebi/internal/journal"
	"github.com/trebi-ai/trebi/internal/runs"
	"github.com/trebi-ai/trebi/internal/store"
	"github.com/trebi-ai/trebi/internal/tools"
	"github.com/trebi-ai/trebi/internal/workspaces"
)

var (
	ErrAmbiguous = errors.New("artifact name is ambiguous")
	ErrConflict  = errors.New("artifact revision changed")
	ErrShared    = errors.New("the artifact has a share; stop the share first")
	ErrNameTaken = errors.New("another artifact of this owner has this name")
)

// StaleError is a save that would overwrite a newer version (D4). Rev is
// set when the version is the same and a newer save changed it.
type StaleError struct{ Latest, Rev int }

func (e *StaleError) Error() string {
	if e.Rev > 0 {
		return fmt.Sprintf("version %d changed to revision %d; read it and save again with base_rev %d", e.Latest, e.Rev, e.Rev)
	}
	return fmt.Sprintf("version %d is newer; read it and save again with base %d", e.Latest, e.Latest)
}

// Origin kinds of a version.
const (
	OriginRun          = "run"
	OriginConversation = "conversation"
	OriginUser         = "user"
	// OriginTemplate is the save of a report layout from an agent template.
	// It is not a run.
	OriginTemplate = "template"
)

// Owner kinds of an artifact.
const (
	OwnerJob       = "job"
	OwnerAgent     = "agent"
	OwnerAssistant = "assistant"
)

const idPrefix = "art_"

// Config holds the limits of the store. MaxBytes is the limit of one file.
// The fields after KeepSnapshots are not in the YAML config.
type Config struct {
	MaxBytes        int64
	KeepVersions    int
	KeepSnapshots   time.Duration
	MaxFiles        int
	MaxVersionBytes int64
	SessionGap      time.Duration
	AskDailyTokens  int // tokens of the ask capability for each artifact and day
}

const (
	DefaultMaxBytes        = 25 << 20
	DefaultMaxFiles        = 512
	DefaultMaxVersionBytes = 256 << 20
	DefaultKeepVersions    = 10
	DefaultKeepSnapshots   = 90 * 24 * time.Hour
	DefaultSessionGap      = 30 * time.Minute
	DefaultAskDailyTokens  = 200_000
	orphanAge              = time.Hour
)

// ConfigFrom reads the artifacts block of cfg. A nil cfg gives the defaults.
func ConfigFrom(cfg *config.Config) Config {
	if cfg == nil {
		return Config{}.withDefaults()
	}
	a := cfg.Artifacts
	return Config{MaxBytes: a.MaxBytes, KeepVersions: a.KeepVersions, KeepSnapshots: a.KeepSnapshotsDuration()}.withDefaults()
}

func (c Config) withDefaults() Config {
	if c.MaxBytes <= 0 {
		c.MaxBytes = DefaultMaxBytes
	}
	if c.KeepVersions <= 0 {
		c.KeepVersions = DefaultKeepVersions
	}
	if c.KeepSnapshots <= 0 {
		c.KeepSnapshots = DefaultKeepSnapshots
	}
	if c.MaxFiles <= 0 {
		c.MaxFiles = DefaultMaxFiles
	}
	if c.MaxVersionBytes <= 0 {
		c.MaxVersionBytes = DefaultMaxVersionBytes
	}
	if c.SessionGap <= 0 {
		c.SessionGap = DefaultSessionGap
	}
	if c.AskDailyTokens <= 0 {
		c.AskDailyTokens = DefaultAskDailyTokens
	}
	return c
}

// Runs reads the run of a token or a run-end hook.
type Runs interface {
	Get(ctx context.Context, id string) (*runs.Run, error)
}

// Jobs reads the owner of a job.
type Jobs interface {
	JobByID(ctx context.Context, id string) (*workspaces.JobRow, error)
}

type Service struct {
	st      *store.Store
	blobs   *Blobs
	files   *files.Service
	runs    Runs
	jobs    Jobs
	cont    Continuer
	ops     Operations
	sched   Scheduler
	alerts  Alerter
	host    *core.Host        // nil answers no content link
	linkKey []byte            // signs the content links and the bridge of a page
	linker  *core.Linker      // verifies the tokens of the bridge and of the data routes
	majors  *elements.Library // nil skips the elements check of a manifest
	jsx     *JSXBuilder       // nil leaves a React page unbuilt
	charts  *chart.Renderer   // nil sends charts as tables
	limit   refreshLimiter
	dsLocks datasetLocks // one writer at a time for each dataset
	lim     limiter      // the limits of the bridge
	pending confirms     // the calls that wait for the person
	photos  *http.Client // the card photo downloads of a report
	jr      *journal.Service
	cfg     Config
	now     func() time.Time
	log     *slog.Logger
	apps    AppHooks // nil keeps the save of today: no apps row and no install
	// appTokens resolves the tokens of the app services. Nil refuses each app token.
	appTokens  AppTokens
	appRecords AppRecords
}

func NewService(st *store.Store, blobs *Blobs, rs Runs, jobs Jobs, cfg Config) *Service {
	cfg = cfg.withDefaults()
	return &Service{
		st: st, blobs: blobs, files: files.New(cfg.MaxBytes), runs: rs, jobs: jobs, cfg: cfg, photos: newPhotoClient(),
		now: func() time.Time { return time.Now().UTC() },
		log: slog.Default().With("source", "artifacts"),
	}
}

// WithJournal wires the journal that records each saved version. Nil
// records nothing.
func (s *Service) WithJournal(j *journal.Service) *Service {
	s.jr = j
	return s
}

// WithOperations wires the connection operations that the datasets read.
func (s *Service) WithOperations(ops Operations) *Service {
	s.ops = ops
	return s
}

// WithElements wires the library of trebi-elements: the check of the major of
// a manifest, the viewer pages of a content link, and the runtime of a page.
func (s *Service) WithElements(lib *elements.Library) *Service {
	s.majors = lib
	if s.host != nil {
		s.host.SetElements(lib)
	}
	return s
}

// WithJSX wires the build of React pages.
func (s *Service) WithJSX(b *JSXBuilder) *Service {
	s.jsx = b
	return s
}

// WithCharts wires the renderer of the chart images of a mail.
func (s *Service) WithCharts(r *chart.Renderer) *Service {
	s.charts = r
	return s
}

// WithAlerts wires the inbox item of an artifact that waits for access.
func (s *Service) WithAlerts(a Alerter) *Service {
	s.alerts = a
	return s
}

// Origin is who saves a version and who owns the artifact. RunKind is the
// kind of the run that saves (runs.KindJob, runs.KindAgent, or the
// assistant); it is empty when no run saves.
type Origin struct {
	Kind           string
	RunKind        string
	RunID          string
	ConversationID string
	Author         string
	OwnerKind      string
	OwnerID        string
}

// same reports whether two origins are the same writer (D4).
func (o Origin) same(kind, runID, convID string) bool {
	if o.Kind != kind {
		return false
	}
	switch kind {
	case OriginRun:
		return o.RunID == runID
	case OriginConversation:
		return o.ConversationID == convID
	}
	return true
}

// Artifact is one artifact with its newest version.
type Artifact struct {
	ID            string   `json:"id"`
	Workspace     string   `json:"workspace"`
	OwnerKind     string   `json:"owner_kind"`
	OwnerID       string   `json:"owner_id"`
	Name          string   `json:"name"`
	Title         string   `json:"title"`
	Kind          Kind     `json:"kind"`
	DatasetCount  int      `json:"dataset_count"`
	LatestVersion int      `json:"latest_version"`
	KeepVersions  *int     `json:"keep_versions,omitempty"`
	Schedule      string   `json:"schedule,omitempty"`
	Deliver       *Deliver `json:"deliver,omitempty"`
	// ConversationID is the one chat of the artifact (C1).
	ConversationID string    `json:"conversation_id,omitempty"`
	Revision       int64     `json:"revision"`
	CreatedAt      time.Time `json:"created_at"`
	UpdatedAt      time.Time `json:"updated_at"`
	Latest         *Version  `json:"latest,omitempty"`
	VersionCount   int       `json:"version_count"`
	DeliveryCount  int       `json:"delivery_count"`
	// PendingAccess counts the operations that wait for the user.
	PendingAccess int `json:"pending_access,omitempty"`
	chatVersion   int
}

// Version is one saved version. It changes only while its edit session is
// open: until it is pinned or sent, and while its writer saves.
// SHA256, MIME and FileName describe the entry file. SizeBytes is the total
// of all files.
type Version struct {
	ArtifactID     string    `json:"artifact_id"`
	N              int       `json:"n"`
	SHA256         string    `json:"sha256"`
	SizeBytes      int64     `json:"size_bytes"`
	MIME           string    `json:"mime"`
	FileName       string    `json:"file_name"`
	Entry          string    `json:"entry"`
	FileCount      int       `json:"file_count"`
	Rev            int       `json:"rev"`
	UpdatedAt      time.Time `json:"updated_at"`
	Manifest       *Manifest `json:"manifest,omitempty"`
	Frozen         bool      `json:"frozen"`
	Note           string    `json:"note,omitempty"`
	OriginKind     string    `json:"origin_kind"`
	RunID          string    `json:"run_id,omitempty"`
	ConversationID string    `json:"conversation_id,omitempty"`
	Author         string    `json:"author,omitempty"`
	BaseN          *int      `json:"base_n,omitempty"`
	Pinned         bool      `json:"pinned"`
	Delivered      bool      `json:"delivered"`
	CreatedAt      time.Time `json:"created_at"`
}

// VersionRef is one version that a run saved.
type VersionRef struct {
	ArtifactID string    `json:"artifact_id"`
	Name       string    `json:"name"`
	Title      string    `json:"title"`
	Kind       Kind      `json:"kind"`
	N          int       `json:"n"`
	CreatedAt  time.Time `json:"created_at"`
}

// Delivery is one mail that carried a version.
type Delivery struct {
	EmailID     string    `json:"email_id"`
	Version     int       `json:"version"`
	Recipients  string    `json:"recipients"`
	Subject     string    `json:"subject"`
	Disposition string    `json:"disposition"`
	CreatedAt   time.Time `json:"created_at"`
}

// SaveMode tells Put how the files of a save join the current version.
type SaveMode string

const (
	// SavePatch keeps the files that the save does not name.
	SavePatch SaveMode = "patch"
	// SaveReplace drops them.
	SaveReplace SaveMode = "replace"
)

// FileInput is one file of a save. FromPath is a file in PutOpts.WorkingDir.
type FileInput struct {
	Path     string
	Data     []byte
	FromPath string
}

// PutOpts is one save. The new file set is the current files (none for a
// new artifact or SaveReplace), plus Files and the files of FromDir, minus
// Remove. FromPath and FromDir read inside WorkingDir.
type PutOpts struct {
	Workspace  string
	ArtifactID string // optional: add a version to this artifact
	Name       string
	Title      string
	Kind       Kind // optional: detect
	Files      []FileInput
	Remove     []string
	FromDir    string
	Mode       SaveMode // default patch
	WorkingDir string
	Note       string
	Base       *int
	BaseRev    *int
	Origin     Origin
	// OneFile is the one-file shorthand: the artifact must hold at most one
	// file, and a file with no Path takes the path of the current entry.
	OneFile bool
	// NewVersion saves a new version, also when the session of the writer is
	// open. A restore of an app sets it: the version that it replaces stays.
	NewVersion bool
	// Rename gives the artifact this name in the same save. It needs ArtifactID,
	// and only an app can change its name.
	Rename string
	// photos are the card photos of a report that Put downloaded, by URL.
	photos map[string]staged
	// app is the app stage of this save. Put sets it before the transaction.
	app *appStage
}

// OriginFor builds the origin of a caller. A nil actor is the user; the
// owner of a user save is ownerKind and ownerID, default the assistant.
func (s *Service) OriginFor(ctx context.Context, a *tools.Actor, ownerKind, ownerID string) (Origin, error) {
	if a == nil || (a.RunID == "" && a.Kind != OwnerAssistant) {
		if ownerKind == "" {
			ownerKind = OwnerAssistant
		}
		if ownerKind == OwnerAssistant {
			ownerID = ""
		}
		return Origin{Kind: OriginUser, Author: OriginUser, OwnerKind: ownerKind, OwnerID: ownerID}, nil
	}
	if a.Kind == OwnerAssistant && a.RunID == "" {
		return Origin{Kind: OriginConversation, ConversationID: a.Conversation, Author: OwnerAssistant,
			OwnerKind: OwnerAssistant}, nil
	}
	return s.runOrigin(ctx, a), nil
}

// staged is one new file with its bytes in the blob store.
type staged struct {
	path string
	sha  string
	size int64
	head []byte
}

// Put saves the files of o as the next version, or into the open session
// version. It writes the blobs first; a failed transaction leaves orphan
// blobs that Prune removes. An app is staged and installed before the
// transaction, so a failed install refuses the save.
func (s *Service) Put(ctx context.Context, o PutOpts) (Version, error) {
	if o.Workspace == "" {
		return Version{}, invalid("workspace", "is required")
	}
	if o.ArtifactID == "" && !job.ValidArtifactName(o.Name) {
		return Version{}, invalid("name", "must match [a-z0-9][a-z0-9-]{0,62}")
	}
	if o.Rename != "" {
		if o.ArtifactID == "" {
			return Version{}, invalid("name", "a rename needs the artifact")
		}
		if !job.ValidArtifactName(o.Rename) {
			return Version{}, invalid("name", "must match [a-z0-9][a-z0-9-]{0,62}")
		}
	}
	if o.Kind != "" && !o.Kind.Valid() {
		return Version{}, invalid("kind", "unknown kind %q", o.Kind)
	}
	switch o.Mode {
	case "":
		o.Mode = SavePatch
	case SavePatch, SaveReplace:
	default:
		return Version{}, invalid("mode", "must be patch or replace")
	}
	in, err := s.stage(ctx, o)
	if err != nil {
		return Version{}, err
	}
	if len(in) == 0 && len(o.Remove) == 0 {
		return Version{}, invalid("files", "is required")
	}
	o.photos = s.reportPhotos(ctx, o, in)
	if s.apps != nil {
		if o.app, err = s.stageApp(ctx, o, in); err != nil {
			return Version{}, err
		}
	}
	if o.Rename != "" && o.app == nil {
		return Version{}, invalid("name", "only an app can change its name")
	}
	v, err := s.insert(ctx, o, in)
	if o.app == nil {
		return v, err
	}
	if err != nil {
		s.apps.Drop(o.app.stage)
		return Version{}, err
	}
	// The install runs after insert: insert holds the bus lock until it returns.
	a, err := s.Get(ctx, v.ArtifactID)
	if err != nil {
		s.log.WarnContext(ctx, "app activate", "artifact_id", v.ArtifactID, "err", err)
		s.apps.Drop(o.app.stage)
		return v, nil
	}
	s.apps.Activate(ctx, o.app.stage, a, v)
	return v, nil
}

// layoutFiles are the files of a report layout.
var layoutFiles = []string{ManifestPath, DefaultReportTemplate, ReportSchema, "example.json"} //nolint:gochecknoglobals // static list

// PutLayout saves the report layout of a linked job into the report artifact
// of agent agentID. It keeps the data file and the other files. It writes
// nothing when the layout files are the same as in the newest version.
func (s *Service) PutLayout(ctx context.Context, workspaceID, artifact, agentID string, layout fs.FS) error {
	want := map[string][]byte{}
	var files []FileInput
	for _, p := range layoutFiles {
		data, err := fs.ReadFile(layout, p)
		if errors.Is(err, fs.ErrNotExist) {
			continue
		}
		if err != nil {
			return err
		}
		want[p] = data
		files = append(files, FileInput{Path: p, Data: data})
	}
	o := PutOpts{
		Workspace: workspaceID, Name: artifact, Mode: SavePatch, Note: "Report layout of the template", Files: files,
		Origin: Origin{Kind: OriginTemplate, Author: "trebi", OwnerKind: OwnerAgent, OwnerID: agentID},
	}
	cur, err := s.current(ctx, s.st.DB(), o)
	if err != nil {
		return err
	}
	if cur != nil {
		same, drop, err := s.layoutDiff(ctx, cur, want)
		if err != nil || same {
			return err
		}
		o.ArtifactID, o.Remove, o.Base = cur.ID, drop, &cur.LatestVersion
	}
	_, err = s.Put(ctx, o)
	return err
}

// datasetCountSQL counts the datasets that the manifest of the newest version declares.
const datasetCountSQL = `COALESCE((SELECT COUNT(*) FROM artifact_versions dv, json_each(CASE WHEN dv.manifest_json = '' THEN '{}'
  ELSE dv.manifest_json END, '$.datasets') WHERE dv.artifact_id = artifacts.id AND dv.n = artifacts.latest_version), 0)`

const artifactSelect = `SELECT id, workspace_id, owner_kind, owner_id, name, title, kind, ` + datasetCountSQL + `, latest_version,
  keep_versions, schedule, deliver_json, conversation_id, chat_version, revision, created_at, updated_at FROM artifacts`

type scanner interface{ Scan(dest ...any) error }

func scanArtifact(row scanner) (Artifact, error) {
	var a Artifact
	var kind, deliver, created, updated string
	var keep sql.NullInt64
	if err := row.Scan(&a.ID, &a.Workspace, &a.OwnerKind, &a.OwnerID, &a.Name, &a.Title, &kind, &a.DatasetCount, &a.LatestVersion,
		&keep, &a.Schedule, &deliver, &a.ConversationID, &a.chatVersion, &a.Revision, &created, &updated); err != nil {
		return Artifact{}, err
	}
	if deliver != "" {
		_ = json.Unmarshal([]byte(deliver), &a.Deliver) // the service writes this JSON
	}
	a.Kind = Kind(kind)
	a.KeepVersions = intPtr(keep)
	a.CreatedAt, a.UpdatedAt = parseTime(created), parseTime(updated)
	return a, nil
}

// Get returns one artifact with its newest version and counts.
func (s *Service) Get(ctx context.Context, id string) (Artifact, error) {
	a, err := scanArtifact(s.st.DB().QueryRowContext(ctx, artifactSelect+` WHERE id=?`, id))
	if errors.Is(err, sql.ErrNoRows) {
		return Artifact{}, ErrNotFound
	}
	if err != nil {
		return Artifact{}, err
	}
	if v, err := s.Version(ctx, id, a.LatestVersion); err == nil {
		a.Latest = &v
	}
	db := s.st.DB()
	if err := db.QueryRowContext(ctx, `SELECT COUNT(*) FROM artifact_versions WHERE artifact_id=?`, id).Scan(&a.VersionCount); err != nil {
		return Artifact{}, err
	}
	if err := db.QueryRowContext(ctx, `SELECT COUNT(*) FROM email_messages WHERE artifact_id=?`, id).Scan(&a.DeliveryCount); err != nil {
		return Artifact{}, err
	}
	if err := db.QueryRowContext(ctx, `SELECT COUNT(*) FROM artifact_access WHERE artifact_id=? AND state=?`, id, AccessPending).
		Scan(&a.PendingAccess); err != nil {
		return Artifact{}, err
	}
	return a, nil
}

// Resolve finds ref (an id, a name, or name@n) in workspace ws. A name
// looks in the artifacts of owner first, then in the workspace. n is 0 for
// the newest version.
func (s *Service) Resolve(ctx context.Context, ws string, owner Origin, ref string) (Artifact, int, error) {
	ref = strings.TrimSpace(ref)
	n := 0
	if at := strings.LastIndex(ref, "@"); at > 0 {
		v, err := strconv.Atoi(ref[at+1:])
		if err != nil || v < 1 {
			return Artifact{}, 0, invalid("ref", "version after @ must be a number from 1")
		}
		ref, n = ref[:at], v
	}
	if strings.HasPrefix(ref, idPrefix) {
		a, err := s.Get(ctx, ref)
		if err != nil {
			return Artifact{}, 0, err
		}
		if ws != "" && a.Workspace != ws {
			return Artifact{}, 0, ErrNotFound
		}
		return a, n, nil
	}
	var ids []string
	if owner.OwnerKind != "" {
		if err := s.ids(ctx, &ids, `SELECT id FROM artifacts WHERE workspace_id=? AND owner_kind=? AND owner_id=? AND name=?`,
			ws, owner.OwnerKind, owner.OwnerID, ref); err != nil {
			return Artifact{}, 0, err
		}
	}
	if len(ids) == 0 {
		if err := s.ids(ctx, &ids, `SELECT id FROM artifacts WHERE workspace_id=? AND name=?`, ws, ref); err != nil {
			return Artifact{}, 0, err
		}
	}
	switch len(ids) {
	case 0:
		return Artifact{}, 0, ErrNotFound
	case 1:
		a, err := s.Get(ctx, ids[0])
		return a, n, err
	}
	return Artifact{}, 0, fmt.Errorf("%w: %d artifacts are named %s; use the id", ErrAmbiguous, len(ids), ref)
}

// ListFilter filters List. Cursor is the next_cursor of the last page.
// Conversation matches the chat of an artifact and the versions that a
// conversation saved.
type ListFilter struct {
	Workspace    string
	Conversation string
	OwnerKind    string
	OwnerID      string
	Kind         Kind
	Data         *bool // true: only artifacts with datasets; false: only artifacts with none
	Query        string
	Cursor       string
	Limit        int
	// Reach keeps the artifacts of one person; nil keeps all.
	Reach *Reach
}

// Reach is what one person may see: all artifacts of Workspaces, those of
// the agents and jobs in Owners, and the workspace artifacts of Listed.
type Reach struct {
	Workspaces []string
	Owners     []string
	Listed     []string
	// Hidden are the artifacts that the reach never holds: the apps that the person cannot open.
	Hidden []string
}

// Allows reports whether the reach holds a.
func (r *Reach) Allows(a Artifact) bool {
	if slices.Contains(r.Hidden, a.ID) {
		return false
	}
	if slices.Contains(r.Workspaces, a.Workspace) {
		return true
	}
	if a.OwnerKind == OwnerAssistant {
		return slices.Contains(r.Listed, a.Workspace)
	}
	return slices.Contains(r.Owners, a.OwnerID)
}

// where is Allows as an SQL condition.
func (r *Reach) where() (string, []any) {
	var args []any
	in := func(col string, ids []string) string {
		if len(ids) == 0 {
			return "1=0"
		}
		for _, id := range ids {
			args = append(args, id)
		}
		return col + " IN (?" + strings.Repeat(",?", len(ids)-1) + ")"
	}
	q := "(" + in("workspace_id", r.Workspaces) + " OR " + in("owner_id", r.Owners) +
		" OR (owner_kind=? AND "
	args = append(args, OwnerAssistant)
	q += in("workspace_id", r.Listed) + "))"
	if len(r.Hidden) > 0 {
		q = "(" + q + " AND NOT " + in("id", r.Hidden) + ")"
	}
	return q, args
}

// ErrBadCursor is a list cursor that List did not make.
var ErrBadCursor = errors.New("bad artifact list cursor")

// List returns artifacts, newest update first.
func (s *Service) List(ctx context.Context, f ListFilter) ([]Artifact, string, error) {
	limit := f.Limit
	if limit <= 0 || limit > 200 {
		limit = 50
	}
	where, args, err := f.where()
	if err != nil {
		return nil, "", err
	}
	q := artifactSelect + where + " ORDER BY updated_at DESC, id DESC LIMIT ?"
	args = append(args, limit+1)
	rows, err := s.st.DB().QueryContext(ctx, q, args...)
	if err != nil {
		return nil, "", err
	}
	defer rows.Close()
	out := []Artifact{}
	for rows.Next() {
		a, err := scanArtifact(rows)
		if err != nil {
			return nil, "", err
		}
		out = append(out, a)
	}
	if err := rows.Err(); err != nil {
		return nil, "", err
	}
	next := ""
	if len(out) > limit {
		out = out[:limit]
		last := out[limit-1]
		next = base64.RawURLEncoding.EncodeToString([]byte(fmtTime(last.UpdatedAt) + "|" + last.ID))
	}
	return out, next, nil
}

func decodeCursor(c string) (at, id string, err error) {
	b, err := base64.RawURLEncoding.DecodeString(c)
	if err != nil {
		return "", "", ErrBadCursor
	}
	at, id, ok := strings.Cut(string(b), "|")
	if !ok || !strings.HasPrefix(id, idPrefix) {
		return "", "", ErrBadCursor
	}
	return at, id, nil
}

const versionSelect = `SELECT v.artifact_id, v.n, COALESCE(f.sha256, ''), v.size_bytes, COALESCE(f.mime, ''), v.entry,
  v.note, v.origin_kind, v.run_id, v.conversation_id, v.author, v.base_n,
  v.pinned, v.created_at, v.manifest_json, v.rev, v.updated_at,
  (SELECT COUNT(*) FROM artifact_files c WHERE c.artifact_id = v.artifact_id AND c.n = v.n),
  EXISTS (SELECT 1 FROM email_messages e WHERE e.artifact_id = v.artifact_id AND e.artifact_version = v.n)
  FROM artifact_versions v LEFT JOIN artifact_files f ON f.artifact_id = v.artifact_id AND f.n = v.n AND f.path = v.entry`

func scanVersion(row scanner) (Version, error) {
	var v Version
	var base sql.NullInt64
	var created, manifest, updated string
	if err := row.Scan(&v.ArtifactID, &v.N, &v.SHA256, &v.SizeBytes, &v.MIME, &v.Entry, &v.Note, &v.OriginKind, &v.RunID,
		&v.ConversationID, &v.Author, &base, &v.Pinned, &created,
		&manifest, &v.Rev, &updated, &v.FileCount, &v.Delivered); err != nil {
		return Version{}, err
	}
	if v.Entry != "" { // an app with views has no entry
		v.FileName = path.Base(v.Entry)
	}
	v.BaseN = intPtr(base)
	if manifest != "" {
		v.Manifest, _ = ParseManifest([]byte(manifest)) // the service wrote a valid manifest
	}
	v.CreatedAt, v.UpdatedAt = parseTime(created), parseTime(updated)
	v.Frozen = v.Pinned || v.Delivered
	return v, nil
}

// Versions lists the versions of id, newest first.
func (s *Service) Versions(ctx context.Context, id string) ([]Version, error) {
	if _, err := s.Get(ctx, id); err != nil {
		return nil, err
	}
	rows, err := s.st.DB().QueryContext(ctx, versionSelect+` WHERE v.artifact_id=? ORDER BY v.n DESC`, id)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := []Version{}
	for rows.Next() {
		v, err := scanVersion(rows)
		if err != nil {
			return nil, err
		}
		out = append(out, v)
	}
	return out, rows.Err()
}

// Version returns version n of id.
func (s *Service) Version(ctx context.Context, id string, n int) (Version, error) {
	return s.loadVersion(ctx, s.st.DB(), id, n)
}

type rowQuerier interface {
	QueryRowContext(ctx context.Context, query string, args ...any) *sql.Row
}

// Files lists the files of version n of id by path. n 0 is the newest version.
func (s *Service) Files(ctx context.Context, id string, n int) ([]File, error) {
	n, err := s.versionN(ctx, id, n)
	if err != nil {
		return nil, err
	}
	return s.versionFiles(ctx, s.st.DB(), id, n)
}

// FilesSum is the SHA-256 in hex of a file list: one sorted line for each file, with its quoted path, NUL, and its hash. The quotes stop a path that holds a line of another file.
func FilesSum(files []File) string {
	lines := make([]string, len(files))
	for i, f := range files {
		lines[i] = strconv.Quote(f.Path) + "\x00" + f.SHA256 + "\n"
	}
	slices.Sort(lines)
	sum := sha256.Sum256([]byte(strings.Join(lines, "")))
	return hex.EncodeToString(sum[:])
}

type rowsQuerier interface {
	QueryContext(ctx context.Context, query string, args ...any) (*sql.Rows, error)
}

// OpenFile returns the bytes of one file of version n of id. n 0 is the
// newest version.
func (s *Service) OpenFile(ctx context.Context, id string, n int, p string) (io.ReadCloser, File, error) {
	n, err := s.versionN(ctx, id, n)
	if err != nil {
		return nil, File{}, err
	}
	f := File{Path: p}
	err = s.st.DB().QueryRowContext(ctx, `SELECT sha256, size_bytes, mime FROM artifact_files WHERE artifact_id=? AND n=? AND path=?`,
		id, n, p).Scan(&f.SHA256, &f.SizeBytes, &f.MIME)
	if errors.Is(err, sql.ErrNoRows) {
		return nil, File{}, fmt.Errorf("%w: file %s is not in version %d", ErrNotFound, p, n)
	}
	if err != nil {
		return nil, File{}, err
	}
	rc, _, err := s.blobs.Open(f.SHA256)
	if errors.Is(err, ErrNoBlob) {
		return nil, File{}, fmt.Errorf("%w: the bytes of %s in version %d are gone", ErrNotFound, p, n)
	}
	return rc, f, err
}

// Open returns the entry file of version n of id, with the version. n 0 is
// the newest version.
func (s *Service) Open(ctx context.Context, id string, n int) (io.ReadCloser, File, Version, error) {
	n, err := s.versionN(ctx, id, n)
	if err != nil {
		return nil, File{}, Version{}, err
	}
	v, err := s.Version(ctx, id, n)
	if err != nil {
		return nil, File{}, Version{}, err
	}
	rc, f, err := s.OpenFile(ctx, id, n, v.Entry)
	if err != nil {
		return nil, File{}, Version{}, err
	}
	return rc, f, v, nil
}

// Read returns the bytes of the entry file of version n of id, with the artifact.
func (s *Service) Read(ctx context.Context, id string, n int) ([]byte, Artifact, Version, error) {
	a, err := s.Get(ctx, id)
	if err != nil {
		return nil, Artifact{}, Version{}, err
	}
	rc, _, v, err := s.Open(ctx, id, cmp.Or(n, a.LatestVersion))
	if err != nil {
		return nil, Artifact{}, Version{}, err
	}
	defer rc.Close()
	data, err := io.ReadAll(rc)
	return data, a, v, err
}

// Body reads the version that a mail carries. An email draft gives its
// body without the header block. A doc gives its mail Markdown (MailBody).
func (s *Service) Body(ctx context.Context, ref email.ArtifactRef) (email.ArtifactBody, error) {
	data, a, v, err := s.Read(ctx, ref.ID, ref.Version)
	if err != nil {
		return email.ArtifactBody{}, err
	}
	if a.Kind == KindDoc {
		var out *ReportOutput
		if v.Manifest != nil && v.Manifest.Report != nil {
			rb, set, err := s.reportAt(ctx, a, v)
			if err != nil {
				return email.ArtifactBody{}, err
			}
			raw, err := s.reportFile(set, v.Manifest.Report.Data)
			if err != nil {
				return email.ArtifactBody{}, err
			}
			fill, err := renderReportData(rb, raw)
			if err != nil {
				return email.ArtifactBody{}, err
			}
			out = &fill
		}
		return s.MailBody(ctx, a, v.N, data, out)
	}
	b := email.ArtifactBody{Kind: string(a.Kind), Name: a.Name, Title: a.Title, FileName: v.FileName, MIME: v.MIME, Content: data}
	if a.Kind == KindEmail {
		d, _ := ParseDraft(data)
		b.Content = []byte(d.Body)
	}
	if v.Manifest != nil && len(v.Manifest.Datasets) > 0 {
		return s.dataBody(ctx, b, a)
	}
	return b, nil
}

// Patch is a change of the artifact fields. Nil keeps a field.
type Patch struct {
	Title        *string `json:"title"`
	KeepVersions *int    `json:"keep_versions"`
}

// Update applies p. ifRevision 0 skips the revision check.
func (s *Service) Update(ctx context.Context, id string, p Patch, ifRevision int64) (Artifact, error) {
	a, err := s.Get(ctx, id)
	if err != nil {
		return Artifact{}, err
	}
	if ifRevision != 0 && ifRevision != a.Revision {
		return Artifact{}, ErrConflict
	}
	if p.Title != nil {
		t := strings.TrimSpace(*p.Title)
		if t == "" {
			return Artifact{}, invalid("title", "is required")
		}
		a.Title = t
	}
	if p.KeepVersions != nil {
		if *p.KeepVersions < 1 {
			return Artifact{}, invalid("keep_versions", "must be 1 or more")
		}
		a.KeepVersions = p.KeepVersions
	}
	a.Revision++
	_, err = s.st.AppendEntity(ctx, func(tx *sql.Tx) error {
		res, err := tx.ExecContext(ctx, `UPDATE artifacts SET title=?, keep_versions=?, revision=?, updated_at=? WHERE id=? AND revision=?`,
			a.Title, nullInt(a.KeepVersions), a.Revision, fmtTime(s.now()), id, a.Revision-1)
		if err != nil {
			return err
		}
		if n, _ := res.RowsAffected(); n == 0 {
			return ErrConflict
		}
		return nil
	}, s.event("artifact.updated", "updated", &a, a.LatestVersion))
	if err != nil {
		return Artifact{}, err
	}
	return s.Get(ctx, id)
}

// Pin keeps version n from prune.
func (s *Service) Pin(ctx context.Context, id string, n int, on bool) error {
	a, err := s.Get(ctx, id)
	if err != nil {
		return err
	}
	if _, err := s.Version(ctx, id, n); err != nil {
		return err
	}
	a.Revision++
	_, err = s.st.AppendEntity(ctx, func(tx *sql.Tx) error {
		if _, err := tx.ExecContext(ctx, `UPDATE artifact_versions SET pinned=? WHERE artifact_id=? AND n=?`, on, id, n); err != nil {
			return err
		}
		_, err := tx.ExecContext(ctx, `UPDATE artifacts SET revision=? WHERE id=?`, a.Revision, id)
		return err
	}, s.event("artifact.updated", "updated", &a, n))
	return err
}

// Delete removes the artifact and its versions. Prune removes the bytes. An
// artifact with a share gives ErrShared: the cascade would drop the share row
// and leave the cloud copy live. An app loses its install folders and its
// data with it.
func (s *Service) Delete(ctx context.Context, id string) error {
	a, err := s.Get(ctx, id)
	if err != nil {
		return err
	}
	_, err = s.st.AppendEntity(ctx, func(tx *sql.Tx) error {
		var shared bool
		if err := tx.QueryRowContext(ctx, `SELECT EXISTS(SELECT 1 FROM artifact_shares WHERE artifact_id=?)`, id).Scan(&shared); err != nil {
			return err
		}
		if shared {
			return ErrShared
		}
		if _, err := tx.ExecContext(ctx, `DELETE FROM artifacts WHERE id=?`, id); err != nil {
			return err
		}
		if s.jr == nil {
			return nil
		}
		_, err := s.jr.ForgetTx(ctx, tx, journal.Forget{Kind: journal.KindArtifact, RefPrefix: id + "@"})
		return err
	}, s.event("artifact.deleted", "deleted", &a, a.LatestVersion))
	if err != nil {
		return err
	}
	if s.apps != nil {
		s.apps.Removed(ctx, id)
	}
	if s.sched == nil {
		return nil
	}
	// A schedule row that stays fires once, finds no artifact, and goes.
	return s.sched.DeleteArtifact(ctx, id)
}

// ByRun lists the versions that runID saved.
func (s *Service) ByRun(ctx context.Context, runID string) ([]VersionRef, error) {
	rows, err := s.st.DB().QueryContext(ctx, `SELECT a.id, a.name, a.title, a.kind, v.n, v.created_at
  FROM artifact_versions v JOIN artifacts a ON a.id = v.artifact_id WHERE v.run_id=? ORDER BY v.created_at, a.name`, runID)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := []VersionRef{}
	for rows.Next() {
		var r VersionRef
		var kind, created string
		if err := rows.Scan(&r.ArtifactID, &r.Name, &r.Title, &kind, &r.N, &created); err != nil {
			return nil, err
		}
		r.Kind, r.CreatedAt = Kind(kind), parseTime(created)
		out = append(out, r)
	}
	return out, rows.Err()
}

// Deliveries lists the mail that carried a version of id, newest first.
func (s *Service) Deliveries(ctx context.Context, id string) ([]Delivery, error) {
	if _, err := s.Get(ctx, id); err != nil {
		return nil, err
	}
	rows, err := s.st.DB().QueryContext(ctx, `SELECT id, COALESCE(artifact_version, 0), recipients, subject, disposition, created_at
  FROM email_messages WHERE artifact_id=? ORDER BY created_at DESC`, id)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := []Delivery{}
	for rows.Next() {
		var d Delivery
		var created string
		if err := rows.Scan(&d.EmailID, &d.Version, &d.Recipients, &d.Subject, &d.Disposition, &created); err != nil {
			return nil, err
		}
		d.CreatedAt = parseTime(created)
		out = append(out, d)
	}
	return out, rows.Err()
}

// PruneStats counts what one Prune removed.
type PruneStats struct {
	Versions     int
	DataVersions int
	Blobs        int
}

// Prune keeps the newest keep_versions of each artifact. Pinned, delivered, and
// shared versions stay too, and they do not count toward that number. It removes
// data versions older than keep_snapshots, except the newest of each dataset.
// Then it removes each blob that no row names and that is older than one hour.
func (s *Service) Prune(ctx context.Context, now time.Time) (PruneStats, error) {
	var st PruneStats
	const exempt = `(%[1]s.pinned <> 0
  OR EXISTS (SELECT 1 FROM email_messages e WHERE e.artifact_id = %[1]s.artifact_id AND e.artifact_version = %[1]s.n)
  OR EXISTS (SELECT 1 FROM artifact_shares h WHERE h.artifact_id = %[1]s.artifact_id
    AND (h.uploaded_version = %[1]s.n OR (h.follow = 'version' AND h.version_n = %[1]s.n))))`
	res, err := s.st.DB().ExecContext(ctx, `DELETE FROM artifact_versions WHERE NOT `+fmt.Sprintf(exempt, "artifact_versions")+`
  AND (SELECT COUNT(*) FROM artifact_versions w WHERE w.artifact_id = artifact_versions.artifact_id
    AND w.n > artifact_versions.n AND NOT `+fmt.Sprintf(exempt, "w")+`) >=
    COALESCE((SELECT a.keep_versions FROM artifacts a WHERE a.id = artifact_versions.artifact_id), ?)`,
		s.cfg.KeepVersions)
	if err != nil {
		return st, err
	}
	n, _ := res.RowsAffected()
	st.Versions = int(n)
	res, err = s.st.DB().ExecContext(ctx, `DELETE FROM dataset_versions WHERE created_at < ?
  AND version < (SELECT d.version FROM artifact_datasets d WHERE d.artifact_id = dataset_versions.artifact_id AND d.name = dataset_versions.name)`,
		fmtTime(now.Add(-s.cfg.KeepSnapshots)))
	if err != nil {
		return st, err
	}
	n, _ = res.RowsAffected()
	st.DataVersions = int(n)
	used := map[string]bool{}
	var shas []string
	if err := s.ids(ctx, &shas, `SELECT sha256 FROM artifact_files
  UNION SELECT raw_sha256 FROM decisions UNION SELECT sha256 FROM dataset_files
  UNION SELECT index_sha256 FROM dataset_versions UNION SELECT build_sha256 FROM artifact_versions WHERE build_sha256 <> ''`); err != nil {
		return st, err
	}
	for _, sha := range shas {
		used[sha] = true
	}
	if err := s.blobs.SweepTemp(now, orphanAge); err != nil {
		return st, err
	}
	err = s.blobs.Walk(func(sha string, _ int64, mtime time.Time) error {
		if used[sha] || now.Sub(mtime) < orphanAge {
			return nil
		}
		if err := s.blobs.Remove(sha); err != nil {
			return err
		}
		st.Blobs++
		return nil
	})
	return st, err
}

// layoutDiff compares the layout files of the newest version of a with want.
// drop lists the layout files that the version has and want has not.
func (s *Service) layoutDiff(ctx context.Context, a *Artifact, want map[string][]byte) (same bool, drop []string, err error) {
	have, err := s.versionFiles(ctx, s.st.DB(), a.ID, a.LatestVersion)
	if err != nil {
		return false, nil, err
	}
	same = true
	found := map[string]bool{}
	for _, f := range have {
		if !slices.Contains(layoutFiles, f.Path) {
			continue
		}
		data, ok := want[f.Path]
		if !ok {
			drop, same = append(drop, f.Path), false
			continue
		}
		found[f.Path] = true
		raw, err := s.readBlob(f.SHA256)
		if err != nil {
			return false, nil, err
		}
		if !bytes.Equal(raw, data) {
			same = false
		}
	}
	return same && len(found) == len(want), drop, nil
}

// stage reads the files of o and writes their blobs. The files of FromDir
// come first, so a file with the same path in Files wins.
func (s *Service) stage(ctx context.Context, o PutOpts) ([]staged, error) {
	var out []staged
	if o.FromDir != "" {
		dir, err := s.stageDir(ctx, o)
		if err != nil {
			return nil, err
		}
		out = dir
	}
	for i, f := range o.Files {
		st, err := s.stageFile(ctx, o, i, f)
		if err != nil {
			return nil, err
		}
		out = append(out, st)
	}
	return out, nil
}

func (s *Service) stageDir(ctx context.Context, o PutOpts) ([]staged, error) {
	dir, err := s.jailPath(o.WorkingDir, o.FromDir, "from_dir")
	if err != nil {
		return nil, err
	}
	paths, err := s.files.DirFiles(ctx, o.WorkingDir, dir)
	if err != nil {
		return nil, s.mapFilesErr(err, "from_dir", dir)
	}
	var out []staged
	for _, full := range paths {
		rel := strings.TrimPrefix(full, dir+"/")
		if core.Skip(rel) {
			continue
		}
		data, _, err := s.files.Read(ctx, o.WorkingDir, full)
		if err != nil {
			return nil, s.mapFilesErr(err, "from_path", full)
		}
		st, err := s.putBlob(rel, data)
		if err != nil {
			return nil, err
		}
		out = append(out, st)
	}
	return out, nil
}

func (s *Service) stageFile(ctx context.Context, o PutOpts, i int, f FileInput) (staged, error) {
	p, data := f.Path, f.Data
	if f.FromPath != "" {
		rel, err := s.jailPath(o.WorkingDir, f.FromPath, "from_path")
		if err != nil {
			return staged{}, err
		}
		if data, _, err = s.files.Read(ctx, o.WorkingDir, rel); err != nil {
			return staged{}, s.mapFilesErr(err, "from_path", rel)
		}
		p = cmp.Or(p, path.Base(rel))
	}
	if p == "" && !o.OneFile {
		return staged{}, invalid(fmt.Sprintf("files[%d].path", i), "is required")
	}
	return s.putBlob(p, data)
}

func (s *Service) putBlob(p string, data []byte) (staged, error) {
	if int64(len(data)) > s.cfg.MaxBytes {
		return staged{}, ErrTooLarge
	}
	sha, size, err := s.blobs.Put(bytes.NewReader(data))
	if err != nil {
		return staged{}, err
	}
	return staged{path: p, sha: sha, size: size, head: data[:min(len(data), 4096)]}, nil
}

// jailPath turns p into a path relative to workingDir. The files service
// still checks the jail on each read.
func (s *Service) jailPath(workingDir, p, field string) (string, error) {
	if workingDir == "" {
		return "", invalid(field, "the run has no working dir")
	}
	if filepath.IsAbs(p) {
		r, err := filepath.Rel(workingDir, p)
		if err != nil || strings.HasPrefix(r, "..") {
			return "", invalid(field, "must be inside the working dir")
		}
		p = r
	}
	return filepath.ToSlash(filepath.Clean(p)), nil
}

func (s *Service) mapFilesErr(err error, field, rel string) error {
	switch {
	case errors.Is(err, files.ErrTooLarge):
		return ErrTooLarge
	case errors.Is(err, files.ErrEscapesRoot), errors.Is(err, files.ErrProtectedPath):
		return invalid(field, "must be inside the working dir")
	case errors.Is(err, files.ErrNotFound), errors.Is(err, files.ErrIsDir), errors.Is(err, files.ErrNotDir):
		return invalid(field, "%s not found", rel)
	}
	return fmt.Errorf("read %s: %w", rel, err)
}

func (s *Service) loadVersion(ctx context.Context, q rowQuerier, id string, n int) (Version, error) {
	v, err := scanVersion(q.QueryRowContext(ctx, versionSelect+` WHERE v.artifact_id=? AND v.n=?`, id, n))
	if errors.Is(err, sql.ErrNoRows) {
		return Version{}, ErrNotFound
	}
	return v, err
}

func (s *Service) versionFiles(ctx context.Context, q rowsQuerier, id string, n int) ([]File, error) {
	rows, err := q.QueryContext(ctx, `SELECT path, sha256, size_bytes, mime FROM artifact_files
  WHERE artifact_id=? AND n=? ORDER BY path`, id, n)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := []File{}
	for rows.Next() {
		var f File
		if err := rows.Scan(&f.Path, &f.SHA256, &f.SizeBytes, &f.MIME); err != nil {
			return nil, err
		}
		out = append(out, f)
	}
	return out, rows.Err()
}

// versionN turns n 0 into the newest version and checks that n exists.
func (s *Service) versionN(ctx context.Context, id string, n int) (int, error) {
	if n == 0 {
		a, err := s.Get(ctx, id)
		if err != nil {
			return 0, err
		}
		return a.LatestVersion, nil
	}
	var one int
	err := s.st.DB().QueryRowContext(ctx, `SELECT 1 FROM artifact_versions WHERE artifact_id=? AND n=?`, id, n).Scan(&one)
	if errors.Is(err, sql.ErrNoRows) {
		return 0, ErrNotFound
	}
	return n, err
}

func fmtTime(t time.Time) string { return t.UTC().Format(time.RFC3339Nano) }

func parseTime(s string) time.Time {
	t, _ := time.Parse(time.RFC3339Nano, s) // the store writes this format
	return t
}

func nullInt(p *int) any {
	if p == nil {
		return nil
	}
	return *p
}

func intPtr(n sql.NullInt64) *int {
	if !n.Valid {
		return nil
	}
	v := int(n.Int64)
	return &v
}

// head is the newest version row of an artifact, as the session rules read it.
type head struct {
	n, rev            int
	pinned, delivered bool
	originKind        string
	runID, convID     string
	note, entry       string
	manifest          string
	updated           time.Time
}

func (s *Service) latestHead(ctx context.Context, q rowQuerier, a *Artifact) (*head, error) {
	h := head{n: a.LatestVersion}
	var updated string
	err := q.QueryRowContext(ctx, `SELECT v.rev, v.pinned,
  EXISTS (SELECT 1 FROM email_messages e WHERE e.artifact_id = v.artifact_id AND e.artifact_version = v.n),
  v.origin_kind, v.run_id, v.conversation_id, v.note, v.entry, v.manifest_json, v.updated_at
  FROM artifact_versions v WHERE v.artifact_id=? AND v.n=?`, a.ID, a.LatestVersion).
		Scan(&h.rev, &h.pinned, &h.delivered, &h.originKind, &h.runID, &h.convID, &h.note, &h.entry, &h.manifest, &updated)
	if errors.Is(err, sql.ErrNoRows) {
		return nil, nil // the newest version was pruned
	}
	if err != nil {
		return nil, err
	}
	h.updated = parseTime(updated)
	return &h, nil
}

// open reports whether a save of o goes into this version. A run has no
// time limit; any other writer must save within gap of the last save.
func (h *head) open(o Origin, now time.Time, gap time.Duration) bool {
	if o.Kind == OriginTemplate {
		return false
	}
	if h.pinned || h.delivered || !o.same(h.originKind, h.runID, h.convID) {
		return false
	}
	return o.Kind == OriginRun || now.Sub(h.updated) < gap
}

// bundle is the file set of a save after the checks.
type bundle struct {
	files    []File
	kind     Kind
	entry    string
	manifest string
	ops      []OpRef
	datasets int
	refresh  map[string]string // dataset name → refresh schedule, for the datasets with a source
	total    int64
	buildSHA string // the blob of the JSX build; empty for other pages
}

func (s *Service) insert(ctx context.Context, o PutOpts, in []staged) (Version, error) {
	now := s.now()
	ts := fmtTime(now)
	s.st.LockBus()
	defer s.st.UnlockBus()
	var v Version
	var a *Artifact
	var pending []OpRef
	var refresh map[string]string
	err := s.st.WithTx(ctx, func(tx *sql.Tx) error {
		cur, h, err := s.currentHead(ctx, tx, o)
		if err != nil {
			return err
		}
		if o.app != nil {
			// The stage took minutes. A save that landed in that time makes this one stale.
			if err := o.app.staleHead(cur, h); err != nil {
				return err
			}
		}
		b, err := s.build(ctx, tx, cur, h, o, in)
		if err != nil {
			return err
		}
		old := ""
		if cur != nil {
			old = cur.Name
		}
		inPlace := !o.NewVersion && cur != nil && h != nil && h.open(o.Origin, now, s.cfg.SessionGap)
		a = nextArtifact(cur, o, b.kind, inPlace)
		a.DatasetCount, refresh = b.datasets, b.refresh
		was := a.LatestVersion
		if cur != nil && !inPlace {
			was--
		}
		if err := writeArtifactRow(ctx, tx, a, cur == nil, ts, was); err != nil {
			return err
		}
		if inPlace {
			err = s.updateVersion(ctx, tx, a, h, b, o, ts)
		} else {
			err = s.insertVersion(ctx, tx, a, b, o, ts)
		}
		if err != nil {
			return err
		}
		if o.Rename == "" {
			if pending, err = s.requestAccess(ctx, tx, a, a.LatestVersion, b.ops, o.Origin); err != nil {
				return err
			}
		}
		if v, err = s.finishVersion(ctx, tx, a, b, cur == nil); err != nil {
			return err
		}
		if cur != nil && a.Name != old {
			ev := s.event("artifact.renamed", "renamed", a, v.N)
			attrs, _ := ev.Attrs.(map[string]any)
			attrs["old_name"] = old
			if _, err := store.AppendInTx(tx, ev); err != nil {
				return err
			}
		}
		if o.app == nil {
			return nil
		}
		// RecordTx writes with tx only: this transaction holds the bus lock.
		return s.apps.RecordTx(ctx, tx, o.app.stage, *a, v)
	})
	if err != nil {
		return Version{}, err
	}
	s.st.NotifyBus()
	s.scheduleDatasets(ctx, a, refresh)
	switch {
	case o.Origin.Kind == OriginUser && o.Rename == "":
		s.resolveAccess(ctx, a.ID)
	case len(pending) > 0 && o.app == nil:
		// An app bundle raises no access item: the app item of apps.Approvals lists the operations that wait.
		s.raiseAccess(ctx, a)
	}
	return v, nil
}

// currentHead finds the artifact that o saves to and its newest version, and
// checks that the save is not stale. Both are nil for a new artifact.
func (s *Service) currentHead(ctx context.Context, tx *sql.Tx, o PutOpts) (*Artifact, *head, error) {
	cur, err := s.current(ctx, tx, o)
	if err != nil || cur == nil {
		return nil, nil, err
	}
	h, err := s.latestHead(ctx, tx, cur)
	if err != nil {
		return nil, nil, err
	}
	return cur, h, s.checkStale(cur, h, o)
}

// nextArtifact is the artifact row after a save: new, or moved to its next
// revision and, unless the save joins the open session, its next version.
func nextArtifact(cur *Artifact, o PutOpts, kind Kind, inPlace bool) *Artifact {
	if cur == nil {
		return &Artifact{
			ID: idPrefix + strings.ToLower(ulid.Make().String()), Workspace: o.Workspace,
			OwnerKind: o.Origin.OwnerKind, OwnerID: o.Origin.OwnerID, Name: o.Name,
			Title: cmp.Or(o.Title, o.Name), Kind: kind, Revision: 1, LatestVersion: 1,
		}
	}
	if !inPlace {
		cur.LatestVersion++
	}
	cur.Revision++
	cur.Name = cmp.Or(o.Rename, cur.Name)
	cur.Title = cmp.Or(o.Title, cur.Title)
	cur.Kind = kind
	return cur
}

// finishVersion writes the file rows, reads the saved version back, and
// appends the bus event.
func (s *Service) finishVersion(ctx context.Context, tx *sql.Tx, a *Artifact, b bundle, created bool) (Version, error) {
	for _, f := range b.files {
		if _, err := tx.ExecContext(ctx, `INSERT INTO artifact_files (artifact_id, n, path, sha256, size_bytes, mime) VALUES (?,?,?,?,?,?)`,
			a.ID, a.LatestVersion, f.Path, f.SHA256, f.SizeBytes, f.MIME); err != nil {
			return Version{}, err
		}
	}
	v, err := s.loadVersion(ctx, tx, a.ID, a.LatestVersion)
	if err != nil {
		return Version{}, err
	}
	s.journalVersion(ctx, tx, a, b, v)
	action := "updated"
	if created {
		action = "created"
	}
	ev := s.event("artifact."+action, action, a, v.N)
	attrs, _ := ev.Attrs.(map[string]any)
	attrs["run_id"], attrs["conversation_id"], attrs["rev"] = v.RunID, v.ConversationID, v.Rev
	_, err = store.AppendInTx(tx, ev)
	return v, err
}

// journalTextBytes caps the entry text of a version in the journal.
const journalTextBytes = 8 << 10

// journalVersion records a saved version as a household record. A save in
// the open session replaces the row of its version. The save stays when the
// row fails, so an error is only logged.
func (s *Service) journalVersion(ctx context.Context, tx *sql.Tx, a *Artifact, b bundle, v Version) {
	if s.jr == nil {
		return
	}
	text := fmt.Sprintf("%s (%s v%d, %s)", a.Title, a.Name, v.N, a.Kind)
	if v.Note != "" {
		text += ": " + v.Note
	}
	switch a.Kind {
	case KindMarkdown, KindDoc, KindEmail:
		if entry := s.entryText(b); entry != "" {
			text += "\n" + entry
		}
	}
	owner := a.OwnerID
	if a.OwnerKind == OwnerAssistant || owner == "" {
		owner = a.Workspace
	}
	_, err := s.jr.ReplaceTx(ctx, tx, journal.Entry{
		WorkspaceID: a.Workspace, OwnerID: owner, Kind: journal.KindArtifact, RunID: v.RunID, ConversationID: v.ConversationID,
		AudienceID: journal.Record, Ref: fmt.Sprintf("%s@%d", a.ID, v.N), Text: text,
	})
	if err != nil {
		s.log.WarnContext(ctx, "journal version", "artifact", a.ID, "n", v.N, "err", err)
	}
}

// entryText reads the first 8 KB of the entry file of a bundle.
func (s *Service) entryText(b bundle) string {
	for _, f := range b.files {
		if f.Path != b.entry || s.blobs == nil {
			continue
		}
		r, _, err := s.blobs.Open(f.SHA256)
		if err != nil {
			return ""
		}
		defer r.Close()
		data, err := io.ReadAll(io.LimitReader(r, journalTextBytes))
		if err != nil {
			return ""
		}
		return strings.TrimSpace(strings.ToValidUTF8(string(data), ""))
	}
	return ""
}

func (s *Service) insertVersion(ctx context.Context, tx *sql.Tx, a *Artifact, b bundle, o PutOpts, ts string) error {
	_, err := tx.ExecContext(ctx, `INSERT INTO artifact_versions (artifact_id, n, size_bytes, note, origin_kind, run_id,
  conversation_id, author, base_n, created_at, entry, manifest_json, rev, updated_at, build_sha256)
  VALUES (?,?,?,?,?,?,?,?,?,?,?,?,1,?,?)`,
		a.ID, a.LatestVersion, b.total, o.Note, o.Origin.Kind, o.Origin.RunID, o.Origin.ConversationID, o.Origin.Author,
		nullInt(o.Base), ts, b.entry, b.manifest, ts, b.buildSHA)
	return err
}

// updateVersion saves into the open session version. A concurrent save of
// the same revision fails as stale.
func (s *Service) updateVersion(ctx context.Context, tx *sql.Tx, a *Artifact, h *head, b bundle, o PutOpts, ts string) error {
	res, err := tx.ExecContext(ctx, `UPDATE artifact_versions SET rev=rev+1, entry=?, manifest_json=?, size_bytes=?, note=?,
  run_id=?, conversation_id=?, author=?, updated_at=?, build_sha256=? WHERE artifact_id=? AND n=? AND rev=?`,
		b.entry, b.manifest, b.total, cmp.Or(o.Note, h.note), o.Origin.RunID, o.Origin.ConversationID, o.Origin.Author, ts, b.buildSHA,
		a.ID, a.LatestVersion, h.rev)
	if err != nil {
		return err
	}
	if n, _ := res.RowsAffected(); n == 0 {
		return &StaleError{Latest: a.LatestVersion, Rev: h.rev + 1}
	}
	_, err = tx.ExecContext(ctx, `DELETE FROM artifact_files WHERE artifact_id=? AND n=?`, a.ID, a.LatestVersion)
	return err
}

// build makes the file set of a save and checks it: the paths, the limits,
// the manifest and the entry.
func (s *Service) build(ctx context.Context, tx *sql.Tx, cur *Artifact, h *head, o PutOpts, in []staged) (bundle, error) {
	set, fresh, err := s.mergeFiles(ctx, tx, cur, h, o, in)
	if err != nil {
		return bundle{}, err
	}
	m, raw, err := s.setManifest(set)
	if err != nil {
		return bundle{}, err
	}
	if err := s.applyReport(ctx, cur, h, m, o, set, fresh); err != nil {
		return bundle{}, err
	}
	rep, err := core.Check(ctx, s.fileSet(set), core.CheckOptions{MaxBytes: s.cfg.MaxVersionBytes, MaxFiles: s.cfg.MaxFiles})
	if err != nil {
		return bundle{}, err
	}
	paths := slices.Sorted(maps.Keys(set))
	b := bundle{files: make([]File, 0, len(paths)), kind: rep.Kind, entry: rep.Entry, total: rep.Bytes}
	for _, p := range paths {
		b.files = append(b.files, set[p])
	}
	if m != nil {
		if m.Elements != "" && s.majors != nil && !s.majors.Has("elements", m.Elements) {
			return bundle{}, &InvalidError{Fields: []FieldError{{Field: "manifest.elements", Message: "Trebi has no elements version " + m.Elements}}}
		}
		b.manifest = string(raw)
		b.datasets = len(m.Datasets)
		b.refresh = map[string]string{}
		for name, spec := range datasetSpecs(m) {
			if spec.Refresh != "" && spec.Source != nil {
				b.refresh[name] = spec.Refresh
			}
		}
		b.ops = core.RequiredOps(*m)
		curID := ""
		if cur != nil {
			curID = cur.ID
		}
		fresh, err := s.unrecorded(ctx, tx, curID, withFields(b.ops, m))
		if err != nil {
			return bundle{}, err
		}
		if err := s.checkOps(ctx, o.Workspace, fresh); err != nil {
			return bundle{}, err
		}
	}
	if err := s.entryKind(&b, m, o, set, fresh); err != nil {
		return bundle{}, err
	}
	b.buildSHA, err = s.buildPage(ctx, b, set)
	return b, err
}

// setManifest reads and checks the manifest of a file set. Both results are
// nil when the set has none.
func (s *Service) setManifest(set map[string]File) (*Manifest, []byte, error) {
	f, ok := set[ManifestPath]
	if !ok {
		return nil, nil, nil
	}
	raw, err := s.readBlob(f.SHA256)
	if err != nil {
		return nil, nil, err
	}
	m, errs := ParseManifest(raw)
	if len(errs) > 0 {
		return nil, nil, &InvalidError{Fields: errs}
	}
	return m, raw, nil
}

// buildPage compiles a React page and stores its build as a blob. It returns
// the sha of the blob, or "" when the entry is not a React page.
func (s *Service) buildPage(ctx context.Context, b bundle, set map[string]File) (string, error) {
	if s.jsx == nil || b.kind != KindApp || !core.IsJSXEntry(b.entry) {
		return "", nil
	}
	files, err := s.sources(slices.Collect(maps.Values(set)))
	if err != nil {
		return "", err
	}
	return s.storeBuild(ctx, files, b.entry)
}

// sources reads the files that a build can import.
func (s *Service) sources(in []File) (map[string][]byte, error) {
	out := map[string][]byte{}
	for _, f := range in {
		if !core.IsBuildInput(f.Path) {
			continue
		}
		raw, err := s.readBlob(f.SHA256)
		if err != nil {
			return nil, err
		}
		out[f.Path] = raw
	}
	return out, nil
}

// storeBuild builds the files and writes the build as one blob.
func (s *Service) storeBuild(ctx context.Context, files map[string][]byte, entry string) (string, error) {
	out, err := s.jsx.Build(ctx, files, entry)
	if err != nil {
		return "", err
	}
	raw, err := json.Marshal(out)
	if err != nil {
		return "", err
	}
	sha, _, err := s.blobs.Put(bytes.NewReader(raw))
	return sha, err
}

// mergeFiles joins the files of the newest version (unless the save
// replaces them), the new files, and Remove. It returns the set and the
// new files by path.
func (s *Service) mergeFiles(ctx context.Context, q rowsQuerier, cur *Artifact, h *head, o PutOpts, in []staged) (map[string]File, map[string]staged, error) {
	var base []File
	if cur != nil && h != nil {
		var err error
		if base, err = s.versionFiles(ctx, q, cur.ID, h.n); err != nil {
			return nil, nil, err
		}
	}
	if o.OneFile && len(base) > 1 {
		return nil, nil, invalid("content", "this artifact has %d files; send files and mode", len(base))
	}
	set := map[string]File{}
	if o.Mode != SaveReplace {
		for _, f := range base {
			set[f.Path] = f
		}
	}
	fresh := map[string]staged{}
	for _, st := range in {
		p := st.path
		if p == "" {
			p = s.defaultPath(cur, o, base, st)
		}
		fresh[p] = st
		set[p] = File{Path: p, SHA256: st.sha, SizeBytes: st.size, MIME: fileMIME(p, st.head)}
	}
	for _, p := range o.Remove {
		if _, ok := set[p]; !ok {
			return nil, nil, invalid("remove", "file %q is not in the version", p)
		}
		delete(set, p)
	}
	return set, fresh, nil
}

// entryKind sets the kind of the bundle and the content type of its entry.
// core.Check found the kind; a save can name another one.
func (s *Service) entryKind(b *bundle, m *Manifest, o PutOpts, set map[string]File, fresh map[string]staged) error {
	entry := set[b.entry]
	if m != nil {
		if o.Kind != "" && o.Kind != m.Type {
			return invalid("kind", "a bundle with %s is %s", ManifestPath, m.Type)
		}
		b.kind = m.Type
		return nil
	}
	if o.Kind == KindDoc || o.Kind == KindCanvas {
		return invalid("kind", "a %s needs %s with type %s", o.Kind, ManifestPath, o.Kind)
	}
	var head []byte
	if st, ok := fresh[b.entry]; ok {
		head = st.head
	} else {
		raw, err := s.readBlob(entry.SHA256)
		if err != nil {
			return err
		}
		head = raw[:min(len(raw), 4096)]
	}
	b.kind, entry.MIME = DetectKind(b.entry, head)
	if core.IsJSXEntry(b.entry) && o.Kind == "" {
		b.kind = KindApp // one .jsx or .tsx file is a React page
	}
	if o.Kind != "" && o.Kind != b.kind {
		b.kind, entry.MIME = o.Kind, o.Kind.MIME()
	}
	for i := range b.files {
		if b.files[i].Path == b.entry {
			b.files[i].MIME = entry.MIME
		}
	}
	return nil
}

// defaultPath names the file of a one-file save that has no path: the
// current file, else the artifact name with the extension of the kind.
func (s *Service) defaultPath(cur *Artifact, o PutOpts, base []File, st staged) string {
	if len(base) == 1 {
		return base[0].Path
	}
	name := o.Name
	if cur != nil {
		name = cur.Name
	}
	k := o.Kind
	if k == "" {
		k, _ = DetectKind("", st.head)
	}
	return name + k.Ext()
}

// readBlob returns the bytes of a blob.
func (s *Service) readBlob(sha string) ([]byte, error) {
	rc, _, err := s.blobs.Open(sha)
	if err != nil {
		return nil, err
	}
	defer rc.Close()
	return io.ReadAll(rc)
}

// fileSet is the file set of a save as an fs.FS: core.Check walks it and
// reads each file from the blob store.
func (s *Service) fileSet(set map[string]File) fileSetFS {
	return fileSetFS{set: set, open: s.blobs.Open}
}

// fileSetFS is a file set of a save, with a folder for each path prefix.
// Open reads the bytes of a file from the blob store.
type fileSetFS struct {
	set  map[string]File
	open func(sha string) (io.ReadCloser, int64, error)
}

// Open returns one file of the set, or a folder of it.
func (f fileSetFS) Open(name string) (fs.File, error) {
	if name == "" {
		return nil, &fs.PathError{Op: "open", Path: name, Err: fs.ErrNotExist}
	}
	if file, ok := f.set[name]; ok {
		rc, _, err := f.open(file.SHA256)
		if err != nil {
			return nil, &fs.PathError{Op: "open", Path: name, Err: err}
		}
		return &setFile{ReadCloser: rc, info: fileInfo{name: path.Base(name), size: file.SizeBytes}}, nil
	}
	_, ok := f.dir(name)
	if !ok {
		return nil, &fs.PathError{Op: "open", Path: name, Err: fs.ErrNotExist}
	}
	return &setDir{info: fileInfo{name: path.Base(name), dir: true}}, nil
}

// ReadDir lists the folder name: each file of it and each folder in it, once.
func (f fileSetFS) ReadDir(name string) ([]fs.DirEntry, error) {
	entries, ok := f.dir(name)
	if !ok {
		return nil, &fs.PathError{Op: "readdir", Path: name, Err: fs.ErrNotExist}
	}
	return entries, nil
}

// dir lists the entries under name. ok is false for a path that no file of
// the set is under.
func (f fileSetFS) dir(name string) ([]fs.DirEntry, bool) {
	prefix := ""
	if name != "." {
		prefix = name + "/"
	}
	seen := map[string]bool{}
	out := []fs.DirEntry{}
	for p, file := range f.set {
		rest, ok := strings.CutPrefix(p, prefix)
		if !ok || rest == "" {
			continue
		}
		first, _, more := strings.Cut(rest, "/")
		if seen[first] {
			continue
		}
		seen[first] = true
		if more {
			out = append(out, setEntry{info: fileInfo{name: first, dir: true}})
			continue
		}
		out = append(out, setEntry{info: fileInfo{name: first, size: file.SizeBytes}})
	}
	slices.SortFunc(out, func(a, b fs.DirEntry) int { return strings.Compare(a.Name(), b.Name()) })
	return out, name == "." || len(out) > 0
}

// fileInfo is the size and the kind of one entry of a file set.
type fileInfo struct {
	name string
	size int64
	dir  bool
}

func (i fileInfo) Name() string       { return i.name }
func (i fileInfo) Size() int64        { return i.size }
func (i fileInfo) ModTime() time.Time { return time.Time{} }
func (i fileInfo) IsDir() bool        { return i.dir }
func (i fileInfo) Sys() any           { return nil }
func (i fileInfo) Mode() fs.FileMode {
	if i.dir {
		return fs.ModeDir | 0o555
	}
	return 0o444
}

// setEntry is one entry of a folder of a file set.
type setEntry struct{ info fileInfo }

func (e setEntry) Name() string               { return e.info.name }
func (e setEntry) IsDir() bool                { return e.info.dir }
func (e setEntry) Type() fs.FileMode          { return e.info.Mode().Type() }
func (e setEntry) Info() (fs.FileInfo, error) { return e.info, nil }

// setFile is one file of a file set: the bytes of its blob.
type setFile struct {
	io.ReadCloser
	info fileInfo
}

func (f *setFile) Stat() (fs.FileInfo, error) { return f.info, nil }
func (f *setFile) Close() error               { return f.ReadCloser.Close() }

// setDir is a folder of a file set. It holds no bytes.
type setDir struct {
	info fileInfo
}

func (d *setDir) Stat() (fs.FileInfo, error) { return d.info, nil }
func (d *setDir) Close() error               { return nil }
func (d *setDir) Read([]byte) (int, error) {
	return 0, &fs.PathError{Op: "read", Path: d.info.name, Err: errors.New("is a folder")}
}

// kindMIME is one extension of a file of a bundle.
type kindMIME struct {
	kind Kind
	mime string
}

// extKinds maps a file extension to the kind and the MIME type of its files.
//
//nolint:gochecknoglobals // static extension table, never mutated
var extKinds = map[string]kindMIME{
	".md": {KindMarkdown, mdMIME}, ".markdown": {KindMarkdown, mdMIME}, ".mdx": {KindMarkdown, mdMIME},
	".html": {KindHTML, "text/html; charset=utf-8"}, ".htm": {KindHTML, "text/html; charset=utf-8"},
	".csv": {KindTable, "text/csv; charset=utf-8"}, ".tsv": {KindTable, "text/tab-separated-values; charset=utf-8"},
	".json": {KindJSON, "application/json"}, ".svg": {KindSVG, "image/svg+xml"}, ".pdf": {KindPDF, "application/pdf"},
	".png": {KindImage, "image/png"}, ".jpg": {KindImage, "image/jpeg"}, ".jpeg": {KindImage, "image/jpeg"},
	".gif": {KindImage, "image/gif"}, ".webp": {KindImage, "image/webp"},
}

// codeExt lists the extensions of the files that hold source code.
//
//nolint:gochecknoglobals // static extension table, never mutated
var codeExt = map[string]bool{
	".yml": true, ".yaml": true, ".toml": true, ".js": true, ".mjs": true, ".cjs": true, ".ts": true,
	".jsx": true, ".tsx": true, ".py": true, ".sh": true, ".bash": true, ".txt": true, ".sql": true,
	".css": true, ".go": true, ".jsonc": true,
}

const mdMIME = "text/markdown; charset=utf-8"

// stepMIME is the content type of a STEP model (ISO 10303-21). Neither Go
// nor the system knows the extension, and a sniff reads the file as text.
const stepMIME = "model/step"

// ExtMIME gives the content type of a file from its extension, when a table
// of Trebi names it: the scripts and styles, the kinds of a bundle, the code
// files, and the STEP models. It gives "" when no table names the extension.
// The bundle path and the data path of an app share this one table.
func ExtMIME(p string) string {
	ext := strings.ToLower(path.Ext(p))
	switch ext {
	case ".js", ".mjs", ".cjs":
		return "text/javascript"
	case ".css":
		return "text/css"
	case ".wasm":
		return "application/wasm"
	case ".woff2":
		return "font/woff2"
	case ".step", ".stp":
		return stepMIME
	}
	if km, ok := extKinds[ext]; ok {
		return km.mime
	}
	if codeExt[ext] {
		return "text/plain; charset=utf-8"
	}
	return ""
}

// fileMIME is the content type of one bundle file. A browser refuses to run
// a script with a wrong type under nosniff, so the tables of Trebi come
// first. The module exports the name-only form; the save has the head of
// each file.
func fileMIME(p string, head []byte) string {
	if t := ExtMIME(p); t != "" {
		return t
	}
	if t := mime.TypeByExtension(strings.ToLower(path.Ext(p))); t != "" {
		return t
	}
	return http.DetectContentType(head)
}

// datasetSpecs lists the dataset entries of m by name. The module gives the
// entries in name order; the daemon keeps the names.
func datasetSpecs(m *Manifest) map[string]DatasetSpec {
	names := slices.Sorted(maps.Keys(m.Datasets))
	specs := m.DatasetSpecs()
	out := make(map[string]DatasetSpec, len(specs))
	for i, spec := range specs {
		out[names[i]] = spec
	}
	return out
}

// collectionsOf reads the db capability: the name and the scope of each
// declared collection. The save checked the manifest.
func collectionsOf(m *Manifest) map[string]string {
	var spec struct {
		Collections map[string]struct {
			Scope string `json:"scope"`
		} `json:"collections"`
	}
	out := map[string]string{}
	if json.Unmarshal(m.Capabilities[string(core.CapDB)], &spec) != nil {
		return out
	}
	for name, c := range spec.Collections {
		out[name] = core.ScopeShared
		if c.Scope == core.ScopeViewer {
			out[name] = core.ScopeViewer
		}
	}
	return out
}

// writeArtifactRow inserts a new artifact or moves an artifact to its next
// version. was is the latest version that the save started from. A concurrent
// save of the same version fails as stale.
func writeArtifactRow(ctx context.Context, tx *sql.Tx, a *Artifact, create bool, ts string, was int) error {
	if create {
		_, err := tx.ExecContext(ctx, `INSERT INTO artifacts (id, workspace_id, owner_kind, owner_id, name, title, kind,
  latest_version, revision, created_at, updated_at) VALUES (?,?,?,?,?,?,?,1,1,?,?)`,
			a.ID, a.Workspace, a.OwnerKind, a.OwnerID, a.Name, a.Title, string(a.Kind), ts, ts)
		return err
	}
	var other string
	err := tx.QueryRowContext(ctx, `SELECT id FROM artifacts WHERE workspace_id=? AND owner_kind=? AND owner_id=? AND name=? AND id<>?`,
		a.Workspace, a.OwnerKind, a.OwnerID, a.Name, a.ID).Scan(&other)
	if err == nil {
		return ErrNameTaken
	}
	if !errors.Is(err, sql.ErrNoRows) {
		return err
	}
	res, err := tx.ExecContext(ctx, `UPDATE artifacts SET name=?, latest_version=?, title=?, kind=?, revision=?,
  updated_at=? WHERE id=? AND latest_version=?`, a.Name, a.LatestVersion, a.Title, string(a.Kind),
		a.Revision, ts, a.ID, was)
	if err != nil {
		return err
	}
	if n, _ := res.RowsAffected(); n == 0 {
		return &StaleError{Latest: a.LatestVersion}
	}
	return nil
}

// current finds the artifact that o adds a version to, or nil.
func (s *Service) current(ctx context.Context, q rowQuerier, o PutOpts) (*Artifact, error) {
	var row *sql.Row
	if o.ArtifactID != "" {
		row = q.QueryRowContext(ctx, artifactSelect+` WHERE id=? AND workspace_id=?`, o.ArtifactID, o.Workspace)
	} else {
		row = q.QueryRowContext(ctx, artifactSelect+` WHERE workspace_id=? AND owner_kind=? AND owner_id=? AND name=?`,
			o.Workspace, o.Origin.OwnerKind, o.Origin.OwnerID, o.Name)
	}
	a, err := scanArtifact(row)
	if errors.Is(err, sql.ErrNoRows) {
		if o.ArtifactID != "" {
			return nil, ErrNotFound
		}
		return nil, nil
	}
	return &a, err
}

// checkStale applies D4. A given base or base_rev must match the newest
// version; with neither, only the writer of the newest version may save.
func (s *Service) checkStale(a *Artifact, h *head, o PutOpts) error {
	if h == nil {
		return nil
	}
	if o.Base != nil && *o.Base != a.LatestVersion {
		return &StaleError{Latest: a.LatestVersion}
	}
	if o.BaseRev != nil && *o.BaseRev != h.rev {
		return &StaleError{Latest: a.LatestVersion, Rev: h.rev}
	}
	if o.Base != nil || o.BaseRev != nil {
		return nil
	}
	if !o.Origin.same(h.originKind, h.runID, h.convID) {
		return &StaleError{Latest: a.LatestVersion}
	}
	return nil
}

func (s *Service) event(topic, action string, a *Artifact, n int) store.BusEvent {
	return store.BusEvent{
		Topic: topic, Entity: "artifact", EntityID: a.ID, Action: action, Revision: a.Revision,
		Attrs: map[string]any{
			"workspace": a.Workspace, "artifact_id": a.ID, "name": a.Name, "version": n, "kind": string(a.Kind),
			"dataset_count": a.DatasetCount,
		},
	}
}

func (s *Service) ids(ctx context.Context, out *[]string, q string, args ...any) error {
	rows, err := s.st.DB().QueryContext(ctx, q, args...)
	if err != nil {
		return err
	}
	defer rows.Close()
	for rows.Next() {
		var id string
		if err := rows.Scan(&id); err != nil {
			return err
		}
		*out = append(*out, id)
	}
	return rows.Err()
}

// runOrigin is the origin of a run. The run of a job belongs to its owner
// agent; only a job whose owner agent row is gone keeps the job as owner. A
// run inside a conversation saves with a conversation origin (C6).
func (s *Service) runOrigin(ctx context.Context, a *tools.Actor) Origin {
	o := Origin{Kind: OriginRun, RunKind: a.Kind, RunID: a.RunID, Author: a.Job, OwnerKind: OwnerJob, OwnerID: a.JobID}
	if s.runs != nil {
		if run, err := s.runs.Get(ctx, a.RunID); err == nil && run.ConversationID != "" {
			o.Kind, o.ConversationID = OriginConversation, run.ConversationID
		}
	}
	switch a.Kind {
	case OwnerAgent:
		o.OwnerKind = OwnerAgent
	case OwnerAssistant:
		o.OwnerKind, o.OwnerID, o.Author = OwnerAssistant, "", OwnerAssistant
	default:
		if s.jobs != nil && a.JobID != "" {
			if row, err := s.jobs.JobByID(ctx, a.JobID); err == nil && row.OwnerID != "" {
				o.OwnerKind, o.OwnerID = OwnerAgent, row.OwnerID
			}
		}
	}
	return o
}

// where is the SQL filter of f.
func (f ListFilter) where() (string, []any, error) {
	q := ` WHERE 1=1`
	var args []any
	add := func(cond string, v any) {
		q += " AND " + cond
		args = append(args, v)
	}
	if f.Workspace != "" {
		add("workspace_id=?", f.Workspace)
	}
	if f.OwnerKind != "" {
		add("owner_kind=?", f.OwnerKind)
		if f.OwnerKind != OwnerAssistant && f.OwnerID != "" {
			add("owner_id=?", f.OwnerID)
		}
	}
	if f.Conversation != "" {
		q += " AND (conversation_id=? OR EXISTS (SELECT 1 FROM artifact_versions v WHERE v.artifact_id = artifacts.id AND v.conversation_id=?))"
		args = append(args, f.Conversation, f.Conversation)
	}
	if f.Kind != "" {
		add("kind=?", string(f.Kind))
	}
	if f.Data != nil {
		if *f.Data {
			q += " AND " + datasetCountSQL + " > 0"
		} else {
			q += " AND " + datasetCountSQL + " = 0"
		}
	}
	if f.Query != "" {
		like := "%" + strings.ToLower(f.Query) + "%"
		q += " AND (LOWER(name) LIKE ? OR LOWER(title) LIKE ?)"
		args = append(args, like, like)
	}
	if f.Reach != nil {
		cond, vals := f.Reach.where()
		q += " AND " + cond
		args = append(args, vals...)
	}
	if f.Cursor != "" {
		at, id, err := decodeCursor(f.Cursor)
		if err != nil {
			return "", nil, err
		}
		q += " AND (updated_at < ? OR (updated_at = ? AND id < ?))"
		args = append(args, at, at, id)
	}
	return q, args, nil
}
