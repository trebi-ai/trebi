package artifacts

import (
	"bytes"
	"cmp"
	"context"
	"crypto/sha256"
	"database/sql"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"path"
	"regexp"
	"slices"
	"strings"
	"sync"
	"time"
	"unicode/utf8"

	core "github.com/trebi-ai/trebi-artifacts"
	"github.com/trebi-ai/trebi-artifacts/elements"
	"github.com/trebi-ai/trebi/internal/cloudlink"
	"github.com/trebi-ai/trebi/internal/entitle"
	"github.com/trebi-ai/trebi/internal/store"
)

// Errors of a share.
var (
	// ErrNotGranted means that the plan has no hosted_shares grant.
	ErrNotGranted = errors.New("sharing needs the Trebi Pro Cloud plan")
	// ErrShareExists means that the artifact already has a share.
	ErrShareExists = errors.New("the artifact is already shared")
	// ErrPasswordInUse means that a share uses the saved password.
	ErrPasswordInUse = errors.New("the saved password is in use by a share")
	// ErrPasswordNameTaken means that another saved password has the name.
	ErrPasswordNameTaken = errors.New("a saved password has this name")
)

// ShareAccess is who can open a share.
type ShareAccess string

// The values of ShareAccess. A public share needs only the link. A password
// share has its own password, and Trebi keeps no copy of it. A saved share
// uses a saved password that many shares can use.
const (
	AccessPublic   ShareAccess = "public"
	AccessPassword ShareAccess = "password"
	AccessSaved    ShareAccess = "saved"
)

// ShareFollow is which version a share shows.
type ShareFollow string

// The values of ShareFollow.
const (
	FollowNewest  ShareFollow = "newest"
	FollowVersion ShareFollow = "version"
)

// ShareData is how a share gets its data.
type ShareData string

// The values of ShareData.
const (
	DataCopy ShareData = "copy"
	DataLive ShareData = "live"
)

// ShareState is the state of the copy in the cloud.
type ShareState string

// The values of ShareState.
const (
	ShareActive   ShareState = "active"
	ShareSyncing  ShareState = "syncing"
	ShareFailed   ShareState = "failed"
	ShareStopping ShareState = "stopping"
)

const (
	// MinSharePassword is the least number of characters of a share password.
	MinSharePassword = 8
	sharePathData    = "data/"
	shareParquet     = "application/vnd.apache.parquet"
	shareRetryAfter  = 10 * time.Minute // a syncing row older than this is a crash leftover
	shareErrorMax    = 500
	shareWorkTimeout = 15 * time.Minute // a dropped client does not stop the work of a share before this
)

// ShareCloud is the part of the cloud link that a share uses. cloudlink.Service implements it.
type ShareCloud interface {
	CreateShare(ctx context.Context, req cloudlink.ShareRequest) (cloudlink.ShareRecord, error)
	UpdateShare(ctx context.Context, id string, req cloudlink.ShareRequest) (cloudlink.ShareRecord, error)
	DeleteShare(ctx context.Context, id string) error
	MissingBlobs(ctx context.Context, shas []string) ([]string, error)
	PutBlob(ctx context.Context, sha string, size int64, open func() (io.ReadCloser, error)) error
	PublishRuntime(ctx context.Context, key string, req cloudlink.ShareRuntimeRequest) (cloudlink.ShareRuntimeResponse, error)
	CreateSharePassword(ctx context.Context, req cloudlink.SharePasswordRequest) (cloudlink.SharePasswordRecord, error)
	ChangeSharePassword(ctx context.Context, id string, req cloudlink.SharePasswordRequest) (cloudlink.SharePasswordRecord, error)
	DeleteSharePassword(ctx context.Context, id string) error
	Entitlement() entitle.State
}

// ReviewGate says which files of an app can go to the cloud. The review service of the apps implements it.
type ReviewGate interface {
	// Cleared gives nil when files, the full file list of a version, can go. An artifact that is not an app always can. Else it gives *NotReviewedError.
	Cleared(ctx context.Context, artifactID string, files []File) error
}

// The states of NotReviewedError.
const (
	ReviewNone    = "none"
	ReviewQueued  = "queued"
	ReviewRunning = "running"
	ReviewFailed  = "failed"
	ReviewBlocked = "blocked"
)

// NotReviewedError means that no full security review cleared the files of a version of an app. Reason says why a review failed, and High is the number of serious problems of a review that blocks.
type NotReviewedError struct {
	Version int
	State   string
	Reason  string
	High    int
}

func (e *NotReviewedError) Error() string {
	switch e.State {
	case ReviewQueued, ReviewRunning:
		return "The security review of this app is not done."
	case ReviewFailed:
		return "The security review of this app did not finish."
	case ReviewBlocked:
		return "The security review found a serious problem. Change the app before you share it."
	}
	return "This app needs a full security review before it gets a link."
}

// Share is the hosted share of one artifact. It never holds the password.
// The URL is empty while the share stops. PasswordID and PasswordName name
// the saved password of a share with access saved.
type Share struct {
	ArtifactID      string      `json:"artifact_id"`
	ID              string      `json:"id"`
	URL             string      `json:"url,omitempty"`
	Access          ShareAccess `json:"access"`
	PasswordID      string      `json:"password_id,omitempty"`
	PasswordName    string      `json:"password_name,omitempty"`
	Follow          ShareFollow `json:"follow"`
	Version         int         `json:"version"`
	Data            ShareData   `json:"data"`
	Actions         []string    `json:"actions"`
	ExpiresAt       *time.Time  `json:"expires_at,omitempty"`
	PasswordVersion int         `json:"password_version"`
	UploadedVersion int         `json:"uploaded_version"`
	// HeldVersion is the newest version when it waits for its security review. The link then shows UploadedVersion. It is not a column.
	HeldVersion int        `json:"held_version,omitempty"`
	DataAt      *time.Time `json:"data_at,omitempty"`
	State       ShareState `json:"state"`
	Error       string     `json:"error,omitempty"`
	Revision    int64      `json:"revision"`
	CreatedAt   time.Time  `json:"created_at"`
	UpdatedAt   time.Time  `json:"updated_at"`
}

// ShareOpts is a new share. Access is required, so that a forgotten password
// never makes a public link. Access password needs Password. Access saved
// needs SavedPassword, the id or the name of a saved password. Follow defaults
// to newest, Data to copy. Version is for follow version; zero is the newest
// version. A nil ExpiresAt means that the link does not end.
type ShareOpts struct {
	ArtifactID    string
	Access        ShareAccess
	Password      string
	SavedPassword string
	Follow        ShareFollow
	Version       int
	Data          ShareData
	Actions       []string
	ExpiresAt     *time.Time
}

// SharePatch changes a share. A nil field keeps its value. Expires "" sets no
// end. A change to access password needs Password; a change to access saved
// needs SavedPassword.
type SharePatch struct {
	Password      *string
	Follow        *ShareFollow
	Version       *int
	Data          *ShareData
	Actions       *[]string
	ExpiresAt     *string // RFC3339, or empty for no end
	Access        *ShareAccess
	SavedPassword *string
}

// ShareRefusedError is a live call that this machine does not serve.
// The code is gone, expired, stale_version, copy_mode, or not_picked.
type ShareRefusedError struct{ Code, Message string }

func (e *ShareRefusedError) Error() string { return e.Message }

// Shares keeps the hosted share of each artifact and the copy of it in the cloud.
type Shares struct {
	svc   *Service
	cloud ShareCloud
	st    *store.Store
	lib   *elements.Library // nil leaves the runtime builds to the cloud
	pw    *SharePasswords   // nil turns off access saved
	gate  ReviewGate        // nil lets each version go
	log   *slog.Logger
	now   func() time.Time
	locks datasetLocks // one writer for each artifact

	mu        sync.Mutex
	published map[string]string // runtime key to the version that this process sent
}

// NewShares builds the share service. cloud is the cloud link.
func NewShares(st *store.Store, svc *Service, cloud ShareCloud) *Shares {
	return &Shares{
		svc: svc, cloud: cloud, st: st, now: func() time.Time { return time.Now().UTC() },
		log: slog.Default().With("source", "artifact_shares"), published: map[string]string{},
	}
}

// WithRuntime sets the builds of trebi-elements that a shared page loads.
func (s *Shares) WithRuntime(lib *elements.Library) *Shares {
	s.lib = lib
	return s
}

// WithPasswords sets the saved passwords that a share with access saved uses.
func (s *Shares) WithPasswords(p *SharePasswords) *Shares {
	s.pw = p
	return s
}

// WithGate sets what an app needs before it goes to the cloud.
func (s *Shares) WithGate(g ReviewGate) *Shares {
	s.gate = g
	return s
}

// Detach returns the context of the work of a share. A client that drops the
// request does not stop a create halfway, which would leave a share in the
// cloud with no row. The work still ends after shareWorkTimeout.
func (s *Shares) Detach(ctx context.Context) (context.Context, context.CancelFunc) {
	return context.WithTimeout(context.WithoutCancel(ctx), shareWorkTimeout)
}

const shareCols = `artifact_id, share_id, url, follow, version_n, data_mode, actions_json, expires_at, password_version,
  uploaded_version, data_at, state, error, revision, created_at, updated_at, access, password_id`

const shareSelect = `SELECT h.artifact_id, h.share_id, h.url, h.follow, h.version_n, h.data_mode, h.actions_json, h.expires_at,
  h.password_version, h.uploaded_version, h.data_at, h.state, h.error, h.revision, h.created_at, h.updated_at, h.access,
  h.password_id, COALESCE(p.name, '') FROM artifact_shares h LEFT JOIN share_passwords p ON p.id = h.password_id`

func scanShare(row scanner) (Share, error) {
	var sh Share
	var follow, data, state, actions, expires, dataAt, created, updated, access string
	err := row.Scan(&sh.ArtifactID, &sh.ID, &sh.URL, &follow, &sh.Version, &data, &actions, &expires, &sh.PasswordVersion,
		&sh.UploadedVersion, &dataAt, &state, &sh.Error, &sh.Revision, &created, &updated, &access, &sh.PasswordID, &sh.PasswordName)
	if err != nil {
		return Share{}, err
	}
	sh.Follow, sh.Data, sh.State, sh.Access = ShareFollow(follow), ShareData(data), ShareState(state), ShareAccess(access)
	sh.Actions = []string{}
	_ = json.Unmarshal([]byte(actions), &sh.Actions) // the service writes this JSON
	if expires != "" {
		t := parseTime(expires)
		sh.ExpiresAt = &t
	}
	if dataAt != "" {
		t := parseTime(dataAt)
		sh.DataAt = &t
	}
	sh.CreatedAt, sh.UpdatedAt = parseTime(created), parseTime(updated)
	if sh.State == ShareStopping {
		sh.URL = ""
	}
	return sh, nil
}

// Get returns the share of an artifact, with the newest version when that version waits for its review.
func (s *Shares) Get(ctx context.Context, artifactID string) (Share, error) {
	sh, err := s.row(ctx, artifactID)
	if err != nil {
		return Share{}, err
	}
	s.hold(ctx, &sh)
	return sh, nil
}

// Share makes the share: it uploads the files, makes the share in the cloud,
// and keeps the row. A failure leaves no row, because Trebi keeps no one-time
// password to retry with. A client that drops the request does not stop the work.
// An app whose newest version no full review cleared gives *NotReviewedError.
func (s *Shares) Share(ctx context.Context, o ShareOpts) (Share, error) {
	a, err := s.svc.Get(ctx, o.ArtifactID)
	if err != nil {
		return Share{}, err
	}
	if err := s.grant(); err != nil {
		return Share{}, err
	}
	defer s.locks.lock(a.ID)()
	ctx, cancel := s.Detach(ctx)
	defer cancel()
	if _, err := s.row(ctx, a.ID); err == nil {
		return Share{}, ErrShareExists
	} else if !errors.Is(err, ErrNotFound) {
		return Share{}, err
	}
	now := s.now()
	sh := Share{
		ArtifactID: a.ID, Access: o.Access, Follow: cmpShare(o.Follow, FollowNewest), Data: cmpShare(o.Data, DataCopy), Version: o.Version,
		Actions: normalizeActions(o.Actions), ExpiresAt: o.ExpiresAt, State: ShareActive, Revision: 1, CreatedAt: now, UpdatedAt: now,
	}
	if err := s.checkAccess(ctx, &sh, "", o.Password, o.SavedPassword); err != nil {
		return Share{}, err
	}
	n, err := s.target(ctx, a, &sh)
	if err != nil {
		return Share{}, err
	}
	rec, err := s.push(ctx, a, &sh, n, o.Password)
	if err != nil {
		return Share{}, err
	}
	sh.ID, sh.URL, sh.PasswordVersion = rec.ID, rec.URL, rec.PasswordVersion
	if err := s.write(ctx, a, sh, true); err != nil {
		if derr := s.cloud.DeleteShare(ctx, rec.ID); derr != nil {
			s.log.Warn("share left in the cloud", "artifact_id", a.ID, "share_id", rec.ID, "err", derr)
		}
		return Share{}, err
	}
	return sh, nil
}

// Update changes the settings of a share and sends them to the cloud. A new
// password or a new access ends the open viewer sessions. ifRevision 0 skips
// the revision check. A version that no full review cleared gives *NotReviewedError.
func (s *Shares) Update(ctx context.Context, artifactID string, p SharePatch, ifRevision int64) (Share, error) {
	a, err := s.svc.Get(ctx, artifactID)
	if err != nil {
		return Share{}, err
	}
	defer s.locks.lock(a.ID)()
	ctx, cancel := s.Detach(ctx)
	defer cancel()
	sh, err := s.row(ctx, a.ID)
	if err != nil {
		return Share{}, err
	}
	if sh.State == ShareStopping {
		return Share{}, fmt.Errorf("%w: the share is ending", ErrConflict)
	}
	if ifRevision > 0 && ifRevision != sh.Revision {
		return Share{}, ErrConflict
	}
	if err := s.grant(); err != nil {
		return Share{}, err
	}
	password, err := s.apply(ctx, &sh, p)
	if err != nil {
		return Share{}, err
	}
	n, err := s.target(ctx, a, &sh)
	if err != nil {
		return Share{}, err
	}
	rec, err := s.push(ctx, a, &sh, n, password)
	if err != nil {
		return Share{}, err
	}
	sh.PasswordVersion, sh.State, sh.Error = rec.PasswordVersion, ShareActive, ""
	sh.Revision++
	if err := s.write(ctx, a, sh, false); err != nil {
		return Share{}, err
	}
	s.hold(ctx, &sh)
	return sh, nil
}

// Sync sends the newest files and data of the shared version to the cloud.
// A failure keeps the share and sets the state failed. The worker tries again.
// A version that waits for its review is no failure: the cloud keeps its copy.
func (s *Shares) Sync(ctx context.Context, artifactID string) error {
	a, err := s.svc.Get(ctx, artifactID)
	if err != nil {
		return err
	}
	defer s.locks.lock(a.ID)()
	sh, err := s.row(ctx, a.ID)
	if err != nil {
		return err
	}
	if sh.State == ShareStopping {
		return nil
	}
	if err := s.grant(); err != nil {
		return s.fail(ctx, a, sh, err)
	}
	if sh.State != ShareSyncing {
		sh.State = ShareSyncing
		if err := s.mark(ctx, a, &sh); err != nil {
			return err
		}
	}
	n, err := s.target(ctx, a, &sh)
	if err == nil {
		_, err = s.push(ctx, a, &sh, n, "")
	}
	var held *NotReviewedError
	if err != nil && !errors.As(err, &held) {
		return s.fail(ctx, a, sh, err)
	}
	sh.State, sh.Error = ShareActive, ""
	sh.Revision++
	return s.write(ctx, a, sh, false)
}

// Stop ends the share. When the cloud does not answer, the row stays in the
// state stopping and Retry sends the delete again.
func (s *Shares) Stop(ctx context.Context, artifactID string) error {
	a, err := s.svc.Get(ctx, artifactID)
	if err != nil {
		return err
	}
	defer s.locks.lock(a.ID)()
	sh, err := s.row(ctx, a.ID)
	if err != nil {
		return err
	}
	err = s.cloud.DeleteShare(ctx, sh.ID)
	var api *cloudlink.APIError
	if err == nil || errors.Is(err, cloudlink.ErrNotLinked) || (errors.As(err, &api) && api.Status == 404) {
		return s.remove(ctx, a, sh)
	}
	sh.State, sh.Error = ShareStopping, clip(err.Error())
	if merr := s.mark(ctx, a, &sh); merr != nil {
		return merr
	}
	return nil
}

// StopWorkspace stops each share of the artifacts of a workspace. A cloud
// failure leaves that share in the state stopping, as Stop does.
func (s *Shares) StopWorkspace(ctx context.Context, wsID string) error {
	rows, err := s.st.DB().QueryContext(ctx, `SELECT h.artifact_id FROM artifact_shares h
  JOIN artifacts a ON a.id = h.artifact_id WHERE a.workspace_id = ? ORDER BY h.artifact_id`, wsID)
	if err != nil {
		return fmt.Errorf("list the shares of workspace %s: %w", wsID, err)
	}
	var ids []string
	for rows.Next() {
		var id string
		if err := rows.Scan(&id); err != nil {
			_ = rows.Close() // the scan error decides
			return err
		}
		ids = append(ids, id)
	}
	if err := errors.Join(rows.Err(), rows.Close()); err != nil {
		return err
	}
	var errs []error
	for _, id := range ids {
		if err := s.Stop(ctx, id); err != nil && !errors.Is(err, ErrNotFound) {
			errs = append(errs, fmt.Errorf("stop the share of %s: %w", id, err))
		}
	}
	return errors.Join(errs...)
}

// Retry sends the work again that a failure left: the shares in the state
// failed or stopping, and a share that stays in syncing after a crash. It
// also stops each share whose workspace is deleted or archived, in case the
// worker missed the event.
func (s *Shares) Retry(ctx context.Context) {
	rows, err := s.st.DB().QueryContext(ctx, `SELECT h.artifact_id, h.state,
  CASE WHEN a.workspace_id NOT IN (SELECT id FROM workspaces WHERE archived_at IS NULL) THEN 1 ELSE 0 END
  FROM artifact_shares h JOIN artifacts a ON a.id = h.artifact_id
  WHERE h.state IN ('failed','stopping') OR (h.state = 'syncing' AND h.updated_at < ?)
  OR a.workspace_id NOT IN (SELECT id FROM workspaces WHERE archived_at IS NULL)`, fmtTime(s.now().Add(-shareRetryAfter)))
	if err != nil {
		s.log.Warn("share retry list", "err", err)
		return
	}
	type item struct {
		id, state string
		gone      int
	}
	var todo []item
	for rows.Next() {
		var it item
		if err := rows.Scan(&it.id, &it.state, &it.gone); err != nil {
			s.log.Warn("share retry scan", "err", err)
			break
		}
		todo = append(todo, it)
	}
	_ = rows.Close()
	for _, it := range todo {
		if ctx.Err() != nil {
			return
		}
		var err error
		if ShareState(it.state) == ShareStopping || it.gone == 1 {
			err = s.Stop(ctx, it.id)
		} else {
			err = s.Sync(ctx, it.id)
		}
		if err != nil {
			s.log.Warn("share retry", "artifact_id", it.id, "state", it.state, "err", err)
		}
	}
}

// OnVersion syncs a share that follows the newest version after a save of
// version n. A save that is not newer than the cloud copy does nothing.
func (s *Shares) OnVersion(ctx context.Context, artifactID string, n int) error {
	sh, err := s.row(ctx, artifactID)
	if err != nil {
		return nil //nolint:nilerr // an artifact with no share needs no sync
	}
	if sh.Follow != FollowNewest || n <= sh.UploadedVersion || sh.State == ShareStopping {
		return nil
	}
	return s.Sync(ctx, artifactID)
}

// OnData syncs a share after a data change of its artifact.
func (s *Shares) OnData(ctx context.Context, artifactID string) error {
	sh, err := s.row(ctx, artifactID)
	if err != nil || sh.State == ShareStopping {
		return nil //nolint:nilerr // an artifact with no share needs no sync
	}
	return s.Sync(ctx, artifactID)
}

// Authorize checks a live call of a viewer. It returns the share when the
// call names the share, the artifact, and the version that the cloud holds.
func (s *Shares) Authorize(ctx context.Context, shareID, artifactID string, version int) (Share, error) {
	sh, err := s.row(ctx, artifactID)
	switch {
	case errors.Is(err, ErrNotFound):
		return Share{}, &ShareRefusedError{Code: "gone", Message: "This share does not exist on this machine."}
	case err != nil:
		return Share{}, err
	case sh.ID != shareID || sh.State == ShareStopping:
		return Share{}, &ShareRefusedError{Code: "gone", Message: "This share does not exist on this machine."}
	case sh.ExpiresAt != nil && !s.now().Before(*sh.ExpiresAt):
		return Share{}, &ShareRefusedError{Code: "expired", Message: "This share has ended."}
	case version != 0 && version != sh.UploadedVersion:
		return Share{}, &ShareRefusedError{Code: "stale_version", Message: "This share shows another version now. Load the page again."}
	}
	return sh, nil
}

// row reads the row of a share, with no question to the gate.
func (s *Shares) row(ctx context.Context, artifactID string) (Share, error) {
	sh, err := scanShare(s.st.DB().QueryRowContext(ctx, shareSelect+` WHERE h.artifact_id=?`, artifactID))
	if errors.Is(err, sql.ErrNoRows) {
		return Share{}, fmt.Errorf("%w: the artifact is not shared", ErrNotFound)
	}
	return sh, err
}

// hold sets HeldVersion of a share that follows the newest version. A gate that does not answer only makes a log line, because the share is good.
func (s *Shares) hold(ctx context.Context, sh *Share) {
	if s.gate == nil || sh.Follow != FollowNewest || sh.State == ShareStopping {
		return
	}
	a, err := s.svc.Get(ctx, sh.ArtifactID)
	var list []File
	if err == nil {
		list, err = s.svc.Files(ctx, a.ID, a.LatestVersion)
	}
	if err == nil {
		err = s.cleared(ctx, a.ID, a.LatestVersion, list)
	}
	var held *NotReviewedError
	switch {
	case errors.As(err, &held):
		sh.HeldVersion = held.Version
	case err != nil:
		s.log.WarnContext(ctx, "share review state", "artifact_id", sh.ArtifactID, "err", err)
	}
}

// cleared asks the gate about list, the full file list of version n. Errors: *NotReviewedError, errors of the gate.
func (s *Shares) cleared(ctx context.Context, id string, n int, list []File) error {
	if s.gate == nil {
		return nil
	}
	err := s.gate.Cleared(ctx, id, list)
	var held *NotReviewedError
	if errors.As(err, &held) {
		held.Version = n
	}
	return err
}

// grant checks the link and the grant that sharing needs.
func (s *Shares) grant() error {
	st := s.cloud.Entitlement()
	switch {
	case !st.Linked:
		return cloudlink.ErrNotLinked
	case !st.Has(entitle.HostedShares):
		return ErrNotGranted
	}
	return nil
}

// apply puts p on sh and returns the new password, or "".
func (s *Shares) apply(ctx context.Context, sh *Share, p SharePatch) (string, error) {
	prev := sh.Access
	var password, ref string
	if p.Password != nil {
		password = *p.Password
	}
	if p.SavedPassword != nil {
		ref = *p.SavedPassword
	}
	if p.Access != nil {
		sh.Access = *p.Access
	}
	if p.Follow != nil {
		sh.Follow = *p.Follow
	}
	if p.Version != nil {
		sh.Version = *p.Version
	}
	if p.Data != nil {
		sh.Data = *p.Data
	}
	if p.Actions != nil {
		sh.Actions = normalizeActions(*p.Actions)
	}
	if p.ExpiresAt != nil {
		sh.ExpiresAt = nil
		if *p.ExpiresAt != "" {
			t, err := time.Parse(time.RFC3339, *p.ExpiresAt)
			if err != nil {
				return "", invalid("expires_at", "must be a time such as 2027-01-05T12:00:00Z, or empty")
			}
			sh.ExpiresAt = &t
		}
	}
	if p.Password != nil && password == "" {
		return "", invalid("password", "must have at least %d characters", MinSharePassword)
	}
	return password, s.checkAccess(ctx, sh, prev, password, ref)
}

// checkAccess applies the rules of the access of sh. prev is the access
// before a change, or "" for a new share. password is a new one-time password
// and ref a saved password, by id or name. A saved password sets
// sh.PasswordID. A public share takes no password and no actions: the
// service never clears the actions of a share by itself.
func (s *Shares) checkAccess(ctx context.Context, sh *Share, prev ShareAccess, password, ref string) error {
	switch sh.Access {
	case AccessPublic, AccessPassword, AccessSaved:
	case "":
		return invalid("access", "is required: %s, %s, or %s", AccessPublic, AccessPassword, AccessSaved)
	default:
		return invalid("access", "must be %s, %s, or %s", AccessPublic, AccessPassword, AccessSaved)
	}
	if password != "" && sh.Access != AccessPassword {
		return invalid("password", "only a link with access %s takes a password", AccessPassword)
	}
	if ref != "" && sh.Access != AccessSaved {
		return invalid("saved_password", "only a link with access %s takes a saved password", AccessSaved)
	}
	switch sh.Access {
	case AccessPublic:
		sh.PasswordID, sh.PasswordName = "", ""
		if len(sh.Actions) > 0 {
			return invalid("actions", "a link with no password cannot let viewers change data; send no actions")
		}
	case AccessPassword:
		sh.PasswordID, sh.PasswordName = "", ""
		if (prev != AccessPassword || password != "") && utf8.RuneCountInString(password) < MinSharePassword {
			return invalid("password", "must have at least %d characters", MinSharePassword)
		}
	case AccessSaved:
		return s.resolveSaved(ctx, sh, prev, ref)
	}
	return nil
}

// resolveSaved sets the saved password of sh from ref. An empty ref keeps
// the saved password of a share that has one.
func (s *Shares) resolveSaved(ctx context.Context, sh *Share, prev ShareAccess, ref string) error {
	if ref == "" {
		if prev != AccessSaved {
			return invalid("saved_password", "is required: give the name of a saved password")
		}
		return nil
	}
	if s.pw == nil {
		return invalid("saved_password", "saved passwords are off on this machine")
	}
	pw, err := s.pw.Get(ctx, ref)
	if errors.Is(err, ErrNotFound) {
		return invalid("saved_password", "%q is not a saved password", ref)
	}
	if err != nil {
		return err
	}
	sh.PasswordID, sh.PasswordName = pw.ID, pw.Name
	return nil
}

// target finds the version that sh shows and checks the settings of sh. A
// share that follows the newest version shows the newest one that the gate
// clears, and never one that is older than the cloud copy.
func (s *Shares) target(ctx context.Context, a Artifact, sh *Share) (int, error) {
	switch sh.Follow {
	case FollowNewest, FollowVersion:
	default:
		return 0, invalid("follow", "must be %s or %s", FollowNewest, FollowVersion)
	}
	switch sh.Data {
	case DataCopy, DataLive:
	default:
		return 0, invalid("data", "must be %s or %s", DataCopy, DataLive)
	}
	if sh.ExpiresAt != nil && !sh.ExpiresAt.After(s.now()) {
		return 0, invalid("expires_at", "must be in the future")
	}
	n := a.LatestVersion
	oldest := n
	if sh.Follow == FollowVersion {
		if sh.Version == 0 {
			sh.Version = a.LatestVersion
		}
		n, oldest = sh.Version, sh.Version
	} else {
		sh.Version = 0
		if sh.UploadedVersion > 0 {
			oldest = sh.UploadedVersion
		}
	}
	var held error
	for at := n; at >= oldest; at-- {
		v, err := s.shareable(ctx, a.ID, at)
		var wait *NotReviewedError
		switch {
		case err == nil:
			return at, s.checkActions(ctx, a.ID, v, sh.Actions)
		case at < n && errors.Is(err, ErrNotFound), errors.As(err, &wait):
			held = cmp.Or(held, err)
		default:
			return 0, err
		}
	}
	return 0, held
}

// shareable gives version n when it can go to the cloud. Errors: ErrNotFound, *InvalidError for an app with no page, *NotReviewedError.
func (s *Shares) shareable(ctx context.Context, id string, n int) (Version, error) {
	v, err := s.svc.Version(ctx, id, n)
	if err != nil {
		return Version{}, err
	}
	if v.Entry == "" {
		return Version{}, invalid("version", "this app has no page of its own, so it cannot be shared")
	}
	list, err := s.svc.Files(ctx, id, n)
	if err != nil {
		return Version{}, err
	}
	return v, s.cleared(ctx, id, n, list)
}

// checkActions checks that each picked action names a write that the page
// declares and, for an operation, that the owner allowed it. comments and
// assets let viewers add comments and files to a page that has them.
func (s *Shares) checkActions(ctx context.Context, id string, v Version, actions []string) error {
	var m Manifest
	if v.Manifest != nil {
		m = *v.Manifest
	}
	var errs []FieldError
	bad := func(action, msg string) {
		errs = append(errs, FieldError{Field: "actions", Message: fmt.Sprintf("%s %s", action, msg)})
	}
	declared := page{manifest: m}.declared()
	for _, action := range actions {
		switch {
		case action == string(CapComments) || action == string(CapAssets):
			if !slices.Contains(declared, Capability(action)) {
				bad(action, "is not a capability of the page")
			}
		case strings.HasPrefix(action, "db:"):
			scopes := collectionsOf(&m)
			if _, ok := scopes[strings.TrimPrefix(action, "db:")]; !ok {
				bad(action, "is not a collection of the page")
			}
		case strings.HasPrefix(action, "data:"):
			specs := datasetSpecs(&m)
			if _, ok := specs[strings.TrimPrefix(action, "data:")]; !ok {
				bad(action, "is not a dataset of the page")
			}
		default:
			conn, op, ok := strings.Cut(action, ".")
			ref := OpRef{Connection: conn, Operation: op}
			if read, write := m.ConnectorOp(ref); !ok || !write || read {
				bad(action, "is not a write operation of the page")
				continue
			}
			if _, err := s.svc.allowed(ctx, id, ref); err != nil {
				bad(action, "is not allowed yet: the owner must allow the operation first")
			}
		}
	}
	if len(errs) > 0 {
		return &InvalidError{Fields: errs}
	}
	return nil
}

func normalizeActions(in []string) []string {
	out := slices.Clone(in)
	slices.Sort(out)
	out = slices.Compact(out)
	if out == nil {
		out = []string{}
	}
	return out
}

func cmpShare[T ~string](v, def T) T {
	if v == "" {
		return def
	}
	return v
}

// shareFile is one file of the cloud copy, with the way to read its bytes.
type shareFile struct {
	cloudlink.ShareFile
	open func() (io.ReadCloser, error)
}

type runtimeBuild struct {
	key   string
	req   cloudlink.ShareRuntimeRequest
	files []shareFile
}

type sharePayload struct {
	req     cloudlink.ShareRequest
	files   []shareFile
	runtime []runtimeBuild
}

// push sends the copy of version n to the cloud. password is a new one-time
// password: the password of a create, or of an update that changes it. A
// share with access saved sends the cloud id of its saved password, and makes
// the cloud row on first use. It updates sh with what the copy holds, and
// does not write the row.
func (s *Shares) push(ctx context.Context, a Artifact, sh *Share, n int, password string) (cloudlink.ShareRecord, error) {
	pl, err := s.payload(ctx, a, *sh, n)
	if err != nil {
		return cloudlink.ShareRecord{}, err
	}
	for _, b := range pl.runtime {
		if err := s.publishRuntime(ctx, b); err != nil {
			return cloudlink.ShareRecord{}, err
		}
	}
	if err := s.upload(ctx, pl.files, nil); err != nil {
		return cloudlink.ShareRecord{}, err
	}
	pl.req.Password = password
	if sh.Access == AccessSaved {
		if s.pw == nil {
			return cloudlink.ShareRecord{}, invalid("saved_password", "saved passwords are off on this machine")
		}
		id, err := s.pw.ensureCloud(ctx, sh.PasswordID, "")
		if err != nil {
			return cloudlink.ShareRecord{}, s.cloudErr(err)
		}
		pl.req.Auth.PasswordID = id
	}
	rec, err := s.send(ctx, *sh, &pl)
	if err != nil {
		return cloudlink.ShareRecord{}, err
	}
	sh.UploadedVersion = n
	sh.DataAt = nil
	if pl.req.DataAt != "" {
		t := parseTime(pl.req.DataAt)
		sh.DataAt = &t
	}
	return rec, nil
}

// send creates or updates the cloud share. Each fix runs once: the upload of
// the files that the cloud lacks, and a new cloud row for a saved password
// that the cloud does not know, for example after a link to another account.
func (s *Shares) send(ctx context.Context, sh Share, pl *sharePayload) (cloudlink.ShareRecord, error) {
	call := func() (cloudlink.ShareRecord, error) {
		if sh.ID == "" {
			return s.cloud.CreateShare(ctx, pl.req)
		}
		return s.cloud.UpdateShare(ctx, sh.ID, pl.req)
	}
	rec, err := call()
	var uploaded, renewed bool
	for err != nil {
		var missing *cloudlink.MissingBlobsError
		var api *cloudlink.APIError
		switch {
		case errors.As(err, &missing) && !uploaded:
			uploaded = true
			if err = s.upload(ctx, pl.files, missing.Missing); err != nil {
				return cloudlink.ShareRecord{}, err
			}
		case sh.Access == AccessSaved && !renewed && errors.As(err, &api) && api.Code == cloudlink.CodeUnknownPassword:
			renewed = true
			if pl.req.Auth.PasswordID, err = s.pw.ensureCloud(ctx, sh.PasswordID, pl.req.Auth.PasswordID); err != nil {
				return cloudlink.ShareRecord{}, s.cloudErr(err)
			}
		default:
			return cloudlink.ShareRecord{}, s.cloudErr(err)
		}
		rec, err = call()
	}
	return rec, nil
}

// cloudErr turns the answer of a lapsed grant into ErrNotGranted.
func (s *Shares) cloudErr(err error) error {
	var api *cloudlink.APIError
	if errors.As(err, &api) && api.Code == "shares_required" {
		return ErrNotGranted
	}
	return err
}

// upload sends the files that the cloud does not hold. force names hashes to send without a check.
func (s *Shares) upload(ctx context.Context, files []shareFile, force []string) error {
	byHash := map[string]shareFile{}
	for _, f := range files {
		byHash[f.SHA256] = f
	}
	missing := force
	if force == nil {
		var err error
		if missing, err = s.cloud.MissingBlobs(ctx, slices.Sorted(mapsKeys(byHash))); err != nil {
			return s.cloudErr(err)
		}
	}
	for _, sha := range missing {
		f, ok := byHash[sha]
		if !ok {
			continue
		}
		if err := s.cloud.PutBlob(ctx, sha, f.Size, f.open); err != nil {
			return s.cloudErr(err)
		}
	}
	return nil
}

func mapsKeys[V any](m map[string]V) func(func(string) bool) {
	return func(yield func(string) bool) {
		for k := range m {
			if !yield(k) {
				return
			}
		}
	}
}

// publishRuntime sends one runtime build. A build that this process sent is not sent again.
func (s *Shares) publishRuntime(ctx context.Context, b runtimeBuild) error {
	s.mu.Lock()
	done := s.published[b.key] == b.req.Version
	s.mu.Unlock()
	if done {
		return nil
	}
	if err := s.upload(ctx, b.files, nil); err != nil {
		return err
	}
	_, err := s.cloud.PublishRuntime(ctx, b.key, b.req)
	var missing *cloudlink.MissingBlobsError
	if errors.As(err, &missing) {
		if err = s.upload(ctx, b.files, missing.Missing); err == nil {
			_, err = s.cloud.PublishRuntime(ctx, b.key, b.req)
		}
	}
	if err != nil {
		return s.cloudErr(err)
	}
	s.mu.Lock()
	s.published[b.key] = b.req.Version
	s.mu.Unlock()
	return nil
}

// payload collects what a share sends of version n. A run can save into its version again while Trebi reads it, and the build of a page would then hold files that the gate did not see. So a version that changed is read one more time. Errors: *NotReviewedError, ErrConflict.
func (s *Shares) payload(ctx context.Context, a Artifact, sh Share, n int) (sharePayload, error) {
	for range 2 {
		v, err := s.svc.Version(ctx, a.ID, n)
		if err != nil {
			return sharePayload{}, err
		}
		pl, err := s.collect(ctx, a, sh, v)
		if err != nil {
			return sharePayload{}, err
		}
		now, err := s.svc.Version(ctx, a.ID, n)
		if err != nil {
			return sharePayload{}, err
		}
		if now.Rev == v.Rev {
			return pl, nil
		}
	}
	return sharePayload{}, fmt.Errorf("%w: version %d changes while Trebi reads it", ErrConflict, n)
}

// collect collects the files, the datasets, and the runtime builds of v, after the gate clears its files.
func (s *Shares) collect(ctx context.Context, a Artifact, sh Share, v Version) (sharePayload, error) {
	list, err := s.svc.Files(ctx, a.ID, v.N)
	if err != nil {
		return sharePayload{}, err
	}
	if err := s.cleared(ctx, a.ID, v.N, list); err != nil {
		return sharePayload{}, err
	}
	files, page, err := s.versionFiles(ctx, v, list)
	if err != nil {
		return sharePayload{}, err
	}
	datasets, data, dataAt, err := s.datasetFiles(ctx, a.ID)
	if err != nil {
		return sharePayload{}, err
	}
	files = append(files, data...)
	pl := sharePayload{files: files}
	pl.req = cloudlink.ShareRequest{
		ArtifactID: a.ID, Title: a.Title, Type: shareType(a.Kind), Follow: string(sh.Follow), Version: v.N, Data: string(sh.Data),
		Actions: sh.Actions, Auth: sh.cloudAuth(), Datasets: datasets,
		Files: make([]cloudlink.ShareFile, len(files)),
	}
	if sh.ExpiresAt != nil {
		pl.req.ExpiresAt = sh.ExpiresAt.UTC().Format(time.RFC3339)
	}
	if !dataAt.IsZero() {
		pl.req.DataAt = fmtTime(dataAt)
	}
	for i, f := range files {
		pl.req.Files[i] = f.ShareFile
	}
	pl.runtime, err = s.runtimeBuilds(a, v, page, files)
	return pl, err
}

// versionFiles lists the files of a version. The entry comes first, because
// the cloud takes it as the entry of a page with no manifest. A React page
// sends its shell page in place of the entry, and the files that the build made.
// A canvas sends each board page with the board script, as the content link serves it.
// An app sends only the files of its page.
func (s *Shares) versionFiles(ctx context.Context, v Version, list []File) (files []shareFile, react bool, err error) {
	hv, err := hostStore{s.svc}.Version(ctx, v.ArtifactID, v.N)
	if err != nil {
		return nil, false, err
	}
	kind := hv.Kind
	react = kind == KindApp && core.IsJSXEntry(v.Entry)
	blob := func(f File) shareFile {
		sha := f.SHA256
		return shareFile{
			ShareFile: cloudlink.ShareFile{Path: f.Path, SHA256: sha, MIME: f.MIME, Size: f.SizeBytes},
			open:      func() (io.ReadCloser, error) { rc, _, err := s.svc.blobs.Open(sha); return rc, err },
		}
	}
	if v.Manifest != nil && v.Manifest.Schema == AppSchema {
		raw, err := s.svc.readText(ctx, v.ArtifactID, v.N, ManifestPath)
		if err != nil {
			return nil, false, err
		}
		var manifest shareFile
		if list, manifest, err = appPageFiles(v.Entry, []byte(raw), list); err != nil {
			return nil, false, err
		}
		files = append(files, manifest)
	}
	for _, f := range list {
		if react && f.Path == v.Entry {
			continue
		}
		if kind == KindCanvas {
			rc, bf, ok, err := s.svc.host.OpenBoard(ctx, v.ArtifactID, v.N, f.Path)
			if err != nil {
				return nil, false, err
			}
			if ok {
				raw, err := io.ReadAll(rc)
				_ = rc.Close() // the read error decides
				if err != nil {
					return nil, false, err
				}
				files = append(files, bytesFile(f.Path, bf.MIME, raw))
				continue
			}
		}
		files = append(files, blob(f))
	}
	if react {
		extra, err := s.pageFiles(ctx, v)
		if err != nil {
			return nil, false, err
		}
		files = append(files, extra...)
	}
	viewer, err := s.viewerFiles(ctx, v)
	if err != nil {
		return nil, false, err
	}
	files = append(files, viewer...)
	slices.SortStableFunc(files, func(x, y shareFile) int {
		switch {
		case x.Path == v.Entry && y.Path != v.Entry:
			return -1
		case y.Path == v.Entry && x.Path != v.Entry:
			return 1
		}
		return strings.Compare(x.Path, y.Path)
	})
	return files, react, nil
}

// appPageFiles keeps the files that the app address serves, those in the folder
// of the entry, and makes a trebi.json with only what the cloud reads. An entry
// at the root keeps all files: such an app has no code.
func appPageFiles(entry string, raw []byte, list []File) (page []File, manifest shareFile, err error) {
	m, errs := ParseManifest(raw)
	if len(errs) > 0 {
		return nil, shareFile{}, fmt.Errorf("read trebi.json: %w", &InvalidError{Fields: errs})
	}
	caps := map[string]struct{}{}
	for name := range m.Capabilities {
		caps[name] = struct{}{}
	}
	short, _ := json.Marshal(struct { // strings and empty objects
		Schema       string              `json:"schema"`
		Kind         Kind                `json:"kind"`
		Entry        string              `json:"entry"`
		Capabilities map[string]struct{} `json:"capabilities"`
	}{m.Schema, m.Kind, entry, caps})
	root := path.Dir(entry)
	for _, f := range list {
		if f.Path != ManifestPath && (root == "." || strings.HasPrefix(f.Path, root+"/")) {
			page = append(page, f)
		}
	}
	return page, bytesFile(ManifestPath, "application/json", short), nil
}

// pageFiles makes the shell page and the build files of a React page. They
// sit in the folder of the entry, so the relative paths of the shell resolve.
func (s *Shares) pageFiles(ctx context.Context, v Version) ([]shareFile, error) {
	dir := path.Dir(v.Entry)
	var out []shareFile
	for _, p := range []string{"", buildJS, buildCSS} {
		rc, f, ok, err := s.svc.host.OpenPage(ctx, v.ArtifactID, v.N, p)
		if err != nil {
			if p == buildCSS && errors.Is(err, ErrNotFound) {
				continue // the page has no style file
			}
			return nil, err
		}
		if !ok {
			return nil, fmt.Errorf("%w: version %d is not a page", ErrNotFound, v.N)
		}
		raw, err := io.ReadAll(rc)
		_ = rc.Close()
		if err != nil {
			return nil, err
		}
		name := p
		if p == "" {
			name = path.Base(v.Entry)
		}
		out = append(out, bytesFile(path.Join(dir, name), f.MIME, raw))
	}
	return out, nil
}

// viewerFiles makes the viewer page of a doc or a canvas and, when the entry
// has another name, a copy of the entry at the name that the viewer reads, as
// the content link serves them. The cloud opens the viewer page.
func (s *Shares) viewerFiles(ctx context.Context, v Version) ([]shareFile, error) {
	var out []shareFile
	for _, p := range []string{"", DocEntry, CanvasEntry} {
		rc, f, ok, err := s.svc.host.OpenViewer(ctx, v.ArtifactID, v.N, p)
		if err != nil {
			return nil, err
		}
		if !ok {
			continue // no viewer, or the entry has that name already
		}
		raw, err := io.ReadAll(rc)
		_ = rc.Close() // a read error comes first
		if err != nil {
			return nil, err
		}
		name := f.Path
		if p != "" {
			name = p
		}
		out = append(out, bytesFile(name, f.MIME, raw))
	}
	return out, nil
}

func bytesFile(p, mime string, raw []byte) shareFile {
	sum := sha256.Sum256(raw)
	return shareFile{
		ShareFile: cloudlink.ShareFile{Path: p, SHA256: hex.EncodeToString(sum[:]), MIME: mime, Size: int64(len(raw))},
		open:      func() (io.ReadCloser, error) { return io.NopCloser(bytes.NewReader(raw)), nil },
	}
}

// datasetFiles lists the newest index and the data files of each dataset that holds data.
// The data of a share is always a copy; a live share uses it when this machine is offline.
func (s *Shares) datasetFiles(ctx context.Context, id string) ([]cloudlink.ShareDataset, []shareFile, time.Time, error) {
	list, err := s.svc.Datasets(ctx, id)
	if err != nil {
		return nil, nil, time.Time{}, err
	}
	datasets := []cloudlink.ShareDataset{}
	var files []shareFile
	var newest time.Time
	for _, d := range list {
		if d.Version == 0 || d.Error != "" && d.AsOf == nil {
			continue
		}
		idx, err := s.svc.DatasetIndex(ctx, id, d.Name, 0)
		if err != nil {
			return nil, nil, time.Time{}, err
		}
		rc, f, err := s.svc.OpenDataFile(ctx, id, d.Name, IndexPath)
		if err != nil {
			return nil, nil, time.Time{}, err
		}
		_ = rc.Close()
		base := sharePathData + d.Name + "/"
		index := f.SHA256
		files = append(files, shareFile{
			ShareFile: cloudlink.ShareFile{Path: base + IndexPath, SHA256: index, MIME: "application/json", Size: f.Bytes},
			open:      func() (io.ReadCloser, error) { rc, _, err := s.svc.blobs.Open(index); return rc, err },
		})
		for _, df := range idx.Files {
			sha := df.SHA256
			files = append(files, shareFile{
				ShareFile: cloudlink.ShareFile{Path: base + df.Path, SHA256: sha, MIME: shareParquet, Size: df.Bytes},
				open:      func() (io.ReadCloser, error) { rc, _, err := s.svc.blobs.Open(sha); return rc, err },
			})
		}
		datasets = append(datasets, cloudlink.ShareDataset{Name: d.Name, IndexPath: base + IndexPath, UpdatedAt: fmtTime(idx.AsOf)})
		if idx.AsOf.After(newest) {
			newest = idx.AsOf
		}
	}
	return datasets, files, newest, nil
}

var runtimeRef = regexp.MustCompile(`/_t/([a-z]+@[0-9]+)/`)

// runtimeBuilds lists the builds of trebi-elements that the page loads.
func (s *Shares) runtimeBuilds(a Artifact, v Version, react bool, files []shareFile) ([]runtimeBuild, error) {
	if s.lib == nil {
		return nil, nil
	}
	keys, err := runtimeKeys(a, v, react, files)
	if err != nil {
		return nil, err
	}
	var out []runtimeBuild
	for _, key := range slices.Sorted(mapsKeys(keys)) {
		b, ok := s.lib.Build(key)
		if !ok {
			continue
		}
		rb := runtimeBuild{key: key, req: cloudlink.ShareRuntimeRequest{Version: b.Version}}
		for _, name := range slices.Sorted(mapsKeys(b.Files)) {
			f := b.Files[name]
			rb.req.Files = append(rb.req.Files, cloudlink.ShareRuntimeFile{
				Path: name, SHA256: f.SHA256, Size: f.Size, Immutable: f.Immutable, Encoding: f.Encoding, RawSHA256: f.RawSHA256,
			})
			rb.files = append(rb.files, shareFile{
				ShareFile: cloudlink.ShareFile{Path: name, SHA256: f.SHA256, Size: f.Size},
				open:      func() (io.ReadCloser, error) { return s.lib.OpenStored(key, name) },
			})
		}
		out = append(out, rb)
	}
	return out, nil
}

// runtimeKeys names the builds that the page loads: the React build for a
// React page, the build of a viewer page, and each build that the manifest or
// the entry names.
func runtimeKeys(a Artifact, v Version, react bool, files []shareFile) (map[string]bool, error) {
	keys := map[string]bool{}
	if react {
		keys["react@1"] = true
		keys["elements@1"] = true
	}
	if v.Manifest != nil && v.Manifest.Elements != "" {
		keys["elements@"+v.Manifest.Elements] = true
	}
	// The viewer page of a doc or a canvas loads its elements build.
	if viewerKind(a.Kind) {
		keys["elements@"+viewerMajor(v)] = true
	}
	if !react && len(files) > 0 && strings.HasPrefix(files[0].MIME, "text/html") && files[0].Size <= 4<<20 {
		rc, err := files[0].open()
		if err != nil {
			return nil, err
		}
		raw, err := io.ReadAll(rc)
		_ = rc.Close()
		if err != nil {
			return nil, err
		}
		for _, m := range runtimeRef.FindAllSubmatch(raw, -1) {
			keys[string(m[1])] = true
		}
	}
	return keys, nil
}

// cloudAuth is the auth of the cloud request. push fills the id of a saved password.
func (sh Share) cloudAuth() cloudlink.ShareAuth {
	switch sh.Access {
	case AccessPublic:
		return cloudlink.ShareAuth{Kind: cloudlink.ShareAuthNone}
	case AccessSaved:
		return cloudlink.ShareAuth{Kind: cloudlink.ShareAuthSaved}
	}
	return cloudlink.ShareAuth{Kind: cloudlink.ShareAuthPassword}
}

// write saves the row and puts the event on the bus.
func (s *Shares) write(ctx context.Context, a Artifact, sh Share, create bool) error {
	sh.UpdatedAt = s.now()
	actions, _ := json.Marshal(sh.Actions) // a list of strings
	var expires, dataAt string
	if sh.ExpiresAt != nil {
		expires = fmtTime(*sh.ExpiresAt)
	}
	if sh.DataAt != nil {
		dataAt = fmtTime(*sh.DataAt)
	}
	action := "updated"
	if create {
		action = "created"
	}
	_, err := s.st.AppendEntity(ctx, func(tx *sql.Tx) error {
		if create {
			_, err := tx.ExecContext(ctx, `INSERT INTO artifact_shares (`+shareCols+`) VALUES (?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?)`,
				sh.ArtifactID, sh.ID, sh.URL, string(sh.Follow), sh.Version, string(sh.Data), string(actions), expires, sh.PasswordVersion,
				sh.UploadedVersion, dataAt, string(sh.State), sh.Error, sh.Revision, fmtTime(sh.CreatedAt), fmtTime(sh.UpdatedAt),
				string(sh.Access), sh.PasswordID)
			return err
		}
		_, err := tx.ExecContext(ctx, `UPDATE artifact_shares SET share_id=?, url=?, follow=?, version_n=?, data_mode=?, actions_json=?,
  expires_at=?, password_version=?, uploaded_version=?, data_at=?, state=?, error=?, revision=?, updated_at=?, access=?, password_id=?
  WHERE artifact_id=?`,
			sh.ID, sh.URL, string(sh.Follow), sh.Version, string(sh.Data), string(actions), expires, sh.PasswordVersion,
			sh.UploadedVersion, dataAt, string(sh.State), sh.Error, sh.Revision, fmtTime(sh.UpdatedAt), string(sh.Access), sh.PasswordID,
			sh.ArtifactID)
		return err
	}, s.event(action, a, sh))
	return err
}

// mark saves a state change of the background work, with a new revision.
func (s *Shares) mark(ctx context.Context, a Artifact, sh *Share) error {
	sh.Revision++
	return s.write(ctx, a, *sh, false)
}

// fail keeps the error of a sync in the row and returns it.
func (s *Shares) fail(ctx context.Context, a Artifact, sh Share, cause error) error {
	sh.State, sh.Error = ShareFailed, clip(cause.Error())
	if err := s.mark(ctx, a, &sh); err != nil {
		s.log.Warn("share state", "artifact_id", a.ID, "err", err)
	}
	return cause
}

// remove deletes the row after the cloud ended the share.
func (s *Shares) remove(ctx context.Context, a Artifact, sh Share) error {
	_, err := s.st.AppendEntity(ctx, func(tx *sql.Tx) error {
		_, err := tx.ExecContext(ctx, `DELETE FROM artifact_shares WHERE artifact_id=?`, sh.ArtifactID)
		return err
	}, s.event("deleted", a, sh))
	return err
}

func (s *Shares) event(action string, a Artifact, sh Share) store.BusEvent {
	return store.BusEvent{
		Topic: "artifact_share." + action, Entity: "artifact", EntityID: a.ID, Action: action, Revision: sh.Revision,
		Attrs: map[string]any{
			"workspace": a.Workspace, "artifact_id": a.ID, "name": a.Name, "share_id": sh.ID, "state": string(sh.State),
			"version": sh.UploadedVersion,
		},
	}
}

func clip(s string) string {
	if len(s) <= shareErrorMax {
		return s
	}
	return strings.ToValidUTF8(s[:shareErrorMax], "") + "..."
}

// shareViewer is the viewer id of the visitors of a share. The cloud does not tell them apart.
func shareViewer(shareID string) string { return "share:" + shareID }

// ShareCall runs one request of a viewer of a hosted share. The checks of a
// page apply, and the share adds its own before each handler: no ask, no
// data read of a copy share, and a write only for an action that the owner
// picked.
func (b *Bridge) ShareCall(ctx context.Context, sh Share, req *Request) (Response, error) {
	a, err := b.svc.Get(ctx, sh.ArtifactID)
	if err != nil {
		return Response{}, err
	}
	v, err := hostStore{b.svc}.Version(ctx, a.ID, sh.UploadedVersion)
	if err != nil {
		return Response{}, err
	}
	if req == nil {
		return Response{}, invalid("request", "is required")
	}
	cap := Cap{ArtifactID: a.ID, N: sh.UploadedVersion, Viewer: shareViewer(sh.ID)}
	p := page{a: a, cap: cap, share: &sh}
	if v.Manifest != nil {
		p.manifest = *v.Manifest
	}
	b.share, b.p = &sh, &p
	module := b.bridge()
	if module == nil {
		return Response{}, ErrUnavailable
	}
	// The host sends the method with its capability, such as data.list.
	req.Method = strings.TrimPrefix(req.Method, string(req.Capability)+".")
	return module.CallPage(ctx, core.Page{Version: v, Cap: cap}, *req)
}

// checkShare applies the rules of a share to a request. A page on this machine has none.
func (p page) checkShare(req *Request) error {
	sh := p.share
	if sh == nil {
		return nil
	}
	var read bool
	var action string
	switch req.Capability {
	case CapAsk:
		return fmt.Errorf("%w: ask is off on shared links", ErrNotAllowed)
	case CapData:
		var args struct {
			Dataset string `json:"dataset"`
		}
		_ = json.Unmarshal(req.Args, &args) // the method checks the args
		read, action = req.Method == "list", "data:"+args.Dataset
	case CapDB:
		var args struct {
			Collection string `json:"collection"`
		}
		_ = json.Unmarshal(req.Args, &args) // the method checks the args
		read, action = req.Method == "get" || req.Method == "list", "db:"+args.Collection
	case CapComments, CapAssets:
		read, action = req.Method == "list", string(req.Capability)
	case CapConnectors:
		if req.Method != "call" {
			return nil
		}
		var args ConnectorsCallArgs
		_ = json.Unmarshal(req.Args, &args) // the method checks the args
		ref := OpRef{Connection: args.Connection, Operation: args.Operation}
		isRead, isWrite := p.manifest.ConnectorOp(ref)
		read, action = !isWrite || isRead, ref.Key()
	default:
		return nil
	}
	switch {
	case !read && sh.Access == AccessPublic:
		return &ShareRefusedError{Code: CodeNotPicked, Message: "A link with no password does not allow changes."}
	case read && sh.Data == DataCopy:
		return &ShareRefusedError{Code: "copy_mode", Message: "This share shows a copy of the data. The page reads the copy, not this machine."}
	case !read && !slices.Contains(sh.Actions, action):
		return &ShareRefusedError{Code: CodeNotPicked, Message: "The owner of this link does not allow this change."}
	}
	return nil
}
