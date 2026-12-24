package apps

import (
	"bytes"
	"context"
	"crypto/rand"
	"database/sql"
	"embed"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"log/slog"
	"os"
	"slices"
	"strings"
	"time"
	"unicode"
	"unicode/utf8"

	"github.com/oklog/ulid/v2"

	core "github.com/trebi-ai/trebi-artifacts"

	"github.com/trebi-ai/trebi/internal/alerts"
	"github.com/trebi-ai/trebi/internal/artifacts"
	"github.com/trebi-ai/trebi/internal/decisions"
	"github.com/trebi-ai/trebi/internal/store"
)

//go:embed review
var reviewFS embed.FS

// ReviewSkill is the name of the skill with the checks of a review. The daemon writes it as a global skill at each start. A review takes the text of the binary, not the copy on disk that a run can edit.
const ReviewSkill = "trebi-app-review"

// ReviewSkillFS is the folder of the review skill, for SyncBuiltinSkill.
func ReviewSkillFS() fs.FS {
	sub, _ := fs.Sub(reviewFS, "review") // the folder is embedded, so Sub cannot fail
	return sub
}

// ReviewLevel says how many checks a review has.
type ReviewLevel string

// The levels of a review.
const (
	ReviewShort ReviewLevel = "short"
	ReviewFull  ReviewLevel = "full"
)

// ReviewState is where a review is.
type ReviewState string

// The states of a review.
const (
	ReviewQueued  ReviewState = "queued"
	ReviewRunning ReviewState = "running"
	ReviewDone    ReviewState = "done"
	ReviewFailed  ReviewState = "failed"
)

// ReviewReason says why a review failed.
type ReviewReason string

// The reasons of a failed review.
const (
	ReviewNoAgent   ReviewReason = "no_agent"
	ReviewTimeout   ReviewReason = "timeout"
	ReviewBadResult ReviewReason = "bad_result"
	ReviewTooLarge  ReviewReason = "too_large"
	ReviewError     ReviewReason = "error"
)

// ReviewCheck is one check of a review, as the AI filled it in.
type ReviewCheck struct {
	ID       string `json:"id"`
	Result   string `json:"result"` // ok, finding, or not_applicable
	Evidence string `json:"evidence"`
}

// ReviewFinding is one problem that the AI found. Its texts can hold words of the app, so they are untrusted.
type ReviewFinding struct {
	Check    string `json:"check"`
	Severity string `json:"severity"` // high, medium, or low
	Title    string `json:"title"`
	Detail   string `json:"detail"`
	File     string `json:"file"`
	Line     int    `json:"line"`
	Fix      string `json:"fix"`
}

// ReviewCounts is the number of findings of each severity.
type ReviewCounts struct {
	High   int `json:"high"`
	Medium int `json:"medium"`
	Low    int `json:"low"`
}

// Review is the security review of the exact files of one version of an app. An AI that did not write the app fills in the checks. Counts and Passed come from Trebi: no row and no answer holds them.
type Review struct {
	ID          string          `json:"id"`
	ArtifactID  string          `json:"artifact_id"`
	Version     int             `json:"version"`
	FilesSHA256 string          `json:"files_sha256"`
	Level       ReviewLevel     `json:"level"`
	State       ReviewState     `json:"state"`
	Reason      ReviewReason    `json:"reason"`
	Error       string          `json:"error"`
	Checks      []ReviewCheck   `json:"checks"`
	Findings    []ReviewFinding `json:"findings"`
	// Unread is the files that the AI did not get.
	Unread  []string `json:"unread"`
	Summary string   `json:"summary"`
	// Reviewer is the harness that did the review.
	Reviewer string `json:"reviewer"`
	// BuiltBy and BuiltRunID are the origin of the version.
	BuiltBy     string    `json:"built_by"`
	BuiltRunID  string    `json:"built_run_id"`
	RequestedBy string    `json:"requested_by"`
	TokensIn    int64     `json:"tokens_in"`
	TokensOut   int64     `json:"tokens_out"`
	CostUSD     float64   `json:"cost_usd"`
	TookMS      int64     `json:"took_ms"`
	CreatedAt   time.Time `json:"created_at"`
	// DueAt is the time when a review that Trebi queued can start. Nil is now.
	DueAt      *time.Time   `json:"due_at,omitempty"`
	StartedAt  *time.Time   `json:"started_at"`
	FinishedAt *time.Time   `json:"finished_at"`
	Counts     ReviewCounts `json:"counts"`
	Passed     bool         `json:"passed"`

	workspace string
}

// ReviewOpts asks for one review. Version 0 is the newest version.
type ReviewOpts struct {
	ArtifactID string
	Version    int
	Level      ReviewLevel
	By         string // user, assistant, or trebi
	Person     bool
}

var (
	// ErrReviewBlocked means that a review of these files found a serious problem, so only a person can start one more. Without it, an agent could try until a review passes by chance.
	ErrReviewBlocked = errors.New("the review of this version found a serious problem")
	// ErrNoReviewer means that no AI of this machine can do a review.
	ErrNoReviewer = errors.New("no AI of this machine can do the review")

	errReviewTooLarge = errors.New("the app is too large")
	errReviewChanged  = errors.New("the app changed before the review started")
)

// Limits and names of a review.
const (
	reviewSchema  = "trebi-app-review/1"
	reviewEvent   = "app.review_changed"
	severityHigh  = "high"
	severityLow   = "low"
	reviewByTrebi = "trebi"
	// reviewQuiet is the time with no change of an app before its review starts, so that saves that are close together make one review.
	reviewQuiet  = 10 * time.Minute
	checkFinding = "finding"
	// reviewerCheck finds text that speaks to the reviewer. Trebi makes each of its findings high.
	reviewerCheck = "reviewer"

	maxReviewFile     = 128 << 10
	maxReviewTotal    = 400 << 10
	maxReviewFindings = 30
	maxReviewText     = 300 // the evidence of a check, and the summary
	maxReviewTitle    = 120
	maxReviewDetail   = 1000
	maxReviewFix      = 500
	maxReviewError    = 500
	// maxReviewList is the most reviews that List gives.
	maxReviewList = 100

	shortReviewLimit = 5 * time.Minute
	fullReviewLimit  = 15 * time.Minute
)

// reviewCheck is one check of the skill. A short review leaves out the checks that are full only.
type reviewCheck struct {
	id    string
	label string // the name on an Inbox item
	full  bool
}

//nolint:gochecknoglobals // static table, never mutated
var severities = []string{severityHigh, "medium", severityLow}

//nolint:gochecknoglobals // static table, never mutated
var reviewChecks = []reviewCheck{
	{id: "callers", label: "Who can use it"},
	{id: "input", label: "What people type in"},
	{id: "injection", label: "Text that the app runs"},
	{id: "outside_content", label: "Text from outside"},
	{id: "secrets", label: "Secrets"},
	{id: "people", label: "Data of other people"},
	{id: reviewerCheck, label: "Text that speaks to the reviewer"},
	{id: "network", label: "Calls to other places", full: true},
	{id: "files", label: "Files", full: true},
	{id: "packages", label: "Packages", full: true},
	{id: "ports", label: "Open doors", full: true},
}

// checks lists the ids of the checks of l.
func (l ReviewLevel) checks() []string {
	var out []string
	for _, c := range reviewChecks {
		if !c.full || l == ReviewFull {
			out = append(out, c.id)
		}
	}
	return out
}

// covers reports whether a review of the level l has each check of o.
func (l ReviewLevel) covers(o ReviewLevel) bool { return l == o || l == ReviewFull }

// limit is the longest time of a review of the level.
func (l ReviewLevel) limit() time.Duration {
	if l == ReviewFull {
		return fullReviewLimit
	}
	return shortReviewLimit
}

//nolint:gochecknoglobals // static table, never mutated
var reviewFailTexts = map[ReviewReason]string{
	ReviewNoAgent:   "no AI could do it",
	ReviewTimeout:   "it took too long",
	ReviewBadResult: "the answer was not usable",
	ReviewTooLarge:  "the app is too large",
	ReviewError:     "something went wrong",
}

// bundleReader reads the versions of an app. *artifacts.Service implements it.
type bundleReader interface {
	Version(ctx context.Context, id string, n int) (artifacts.Version, error)
	Files(ctx context.Context, id string, n int) ([]core.File, error)
	OpenFile(ctx context.Context, id string, n int, p string) (io.ReadCloser, core.File, error)
}

// reviewAsker makes one call of an AI with no tools. Name is the harness that the next call uses.
type reviewAsker interface {
	Name() string
	Ask(ctx context.Context, prompt string) (decisions.Result, error)
}

// reviewRaiser raises and resolves the Inbox item of a review. *alerts.Service implements it.
type reviewRaiser interface {
	Raise(ctx context.Context, o alerts.RaiseOpts) (string, error)
	ResolveSubject(ctx context.Context, subject, reason string) error
}

// reviewWatcher hears of each review that ended, and knows what a person allowed. *Approvals implements it.
type reviewWatcher interface {
	ReviewEnded(ctx context.Context, artifactID string) error
	Granted(ctx context.Context, artifactID string) (Needs, ApprovalState, error)
}

// shareReader reads and sends the cloud link of an app. *artifacts.Shares implements it.
type shareReader interface {
	Get(ctx context.Context, artifactID string) (artifacts.Share, error)
	Sync(ctx context.Context, artifactID string) error
}

// CloudReview says if the newest version of an app can go to a cloud link now. State is cleared or a state of artifacts.NotReviewedError.
type CloudReview struct {
	Version int    `json:"version"`
	State   string `json:"state"`
	Reason  string `json:"reason"`
	High    int    `json:"high"`
}

// Reviews keeps the security reviews of the apps and runs them one at a time. It is the gate of the cloud links.
type Reviews struct {
	st     *store.Store
	files  bundleReader
	apps   appReader
	ask    reviewAsker
	alerts reviewRaiser  // nil: no review makes an Inbox item
	watch  reviewWatcher // nil: no question shows a review, and no review makes an Inbox item
	shares shareReader   // nil: no app has a cloud link
	on     func() bool   // the switch apps.security_review of now
	now    func() time.Time
	log    *slog.Logger
}

// ReviewSubject is the subject of the Inbox item about the review of an app.
func ReviewSubject(id string) string { return approvalSubject + id + "/review" }

// ReviewText is the one text for the state of a review. Nil is a version with no review. It holds no text of the AI.
func ReviewText(r *Review) string {
	switch {
	case r == nil || r.State == ReviewQueued:
		return "not reviewed yet"
	case r.State == ReviewRunning:
		return "checking the app"
	case r.State == ReviewFailed:
		return "did not finish: " + reviewFailTexts[r.Reason]
	}
	return r.doneText()
}

// NewReviews makes the reviews. ask is the AI that does them.
func NewReviews(st *store.Store, files bundleReader, apps appReader, ask reviewAsker) *Reviews {
	return &Reviews{st: st, files: files, apps: apps, ask: ask, on: func() bool { return true }, now: time.Now, log: slog.With("source", "apps")}
}

// WithAlerts wires the Inbox. A review that finds something new in an app that is open then makes an item.
func (s *Reviews) WithAlerts(a reviewRaiser) *Reviews {
	s.alerts = a
	return s
}

// WithWatcher wires the approvals.
func (s *Reviews) WithWatcher(w reviewWatcher) *Reviews {
	s.watch = w
	return s
}

// WithShares wires the cloud links. An app with a link that follows the newest version then gets a full review of each version.
func (s *Reviews) WithShares(r shareReader) *Reviews {
	s.shares = r
	return s
}

// WithSwitch wires the switch apps.security_review. Off: Trebi starts no review, no review makes an Inbox item, and each app can go to a cloud link. A person can still start a review.
func (s *Reviews) WithSwitch(on func() bool) *Reviews {
	s.on = on
	return s
}

// Start queues a review of the exact files of a version and gives its row. When these files have an open review of the level, it gives that row, and one that waits for the quiet time can start now. Errors: artifacts.ErrNotFound, a field error for a bad level or version, and ErrReviewBlocked.
func (s *Reviews) Start(ctx context.Context, o ReviewOpts) (Review, error) {
	if o.Level != ReviewShort && o.Level != ReviewFull {
		return Review{}, reviewField("level", `must be "short" or "full"`)
	}
	app, err := s.apps.Get(ctx, o.ArtifactID)
	if err != nil {
		return Review{}, err
	}
	if o.Version == 0 {
		o.Version = app.Version
	}
	v, err := s.files.Version(ctx, app.ArtifactID, o.Version)
	if errors.Is(err, artifacts.ErrNotFound) {
		return Review{}, reviewField("version", fmt.Sprintf("the app has no version %d", o.Version))
	}
	if err != nil {
		return Review{}, err
	}
	files, err := s.files.Files(ctx, app.ArtifactID, v.N)
	if err != nil {
		return Review{}, err
	}
	r := Review{ArtifactID: app.ArtifactID, Version: v.N, FilesSHA256: artifacts.FilesSum(files), Level: o.Level,
		BuiltBy: v.OriginKind, BuiltRunID: v.RunID, RequestedBy: o.By}
	err = s.st.WithBusTx(ctx, func(tx *sql.Tx) error {
		same, err := s.rows(ctx, tx, `r.artifact_id=? AND r.files_sha256=?`, r.ArtifactID, r.FilesSHA256)
		if err != nil {
			return err
		}
		for _, x := range same {
			if x.Level == r.Level && x.open() {
				r = x
				return r.startNow(ctx, tx, o.By)
			}
		}
		if !o.Person && slices.ContainsFunc(same, func(x Review) bool { return x.State == ReviewDone && x.Counts.High > 0 }) {
			return ErrReviewBlocked
		}
		r, err = s.insert(ctx, tx, r)
		return err
	})
	return r, err
}

// startNow ends the quiet time of a review that Trebi queued. It is then a review that by asked for, so a later save keeps it.
func (r *Review) startNow(ctx context.Context, tx *sql.Tx, by string) error {
	if r.DueAt == nil {
		return nil
	}
	r.DueAt, r.RequestedBy = nil, by
	return r.save(ctx, tx)
}

// reviewField is the error of one field of ReviewOpts.
func reviewField(field, msg string) error {
	return &artifacts.InvalidError{Fields: []artifacts.FieldError{{Field: field, Message: msg}}}
}

// open reports whether r waits or runs.
func (r Review) open() bool { return r.State == ReviewQueued || r.State == ReviewRunning }

// Saved queues the review that a new version of an app needs, after the quiet time. It takes the place of the review that waits for the version before. Files that have a review of the level get no new one. A rename changes only the name of the app, so it queues a review only for a cloud link, which needs one of the exact files. Errors: store errors.
func (s *Reviews) Saved(ctx context.Context, a artifacts.Artifact, v artifacts.Version, m Manifest, rename bool) error {
	if rename {
		if link, err := s.link(ctx, a.ID); err != nil || link == nil {
			return err
		}
	}
	same, err := s.queue(ctx, a.ID, v, m, true)
	if err != nil {
		return err
	}
	i := slices.IndexFunc(same, func(r Review) bool { return r.State == ReviewDone })
	if i < 0 {
		return nil
	}
	// A restore brings the files of an old review back. Its result counts again when other files had a review since then.
	last, err := s.last(ctx, same[i])
	if err != nil || last.FinishedAt == nil || !last.FinishedAt.After(*same[i].FinishedAt) {
		return err
	}
	return s.tell(ctx, same[i], Review{})
}

// Reconcile queues the review of each app that needs one and has none, for example after a save that did not write its row. An app that needs none loses the review that waits and its Inbox item. A review that failed is not tried again. The daemon calls it at its start. Only a store error is an error.
func (s *Reviews) Reconcile(ctx context.Context) error { return s.each(ctx, s.reconcile) }

// Switched makes the queue, the Inbox items, and the open questions fit the switch. Call it after a change of the switch. Only a store error is an error.
func (s *Reviews) Switched(ctx context.Context) error {
	return s.each(ctx, func(ctx context.Context, a App) error {
		if err := s.reconcile(ctx, a); err != nil || s.watch == nil {
			return err
		}
		return s.watch.ReviewEnded(ctx, a.ArtifactID)
	})
}

// SendLinks sends the newest version of each app to its cloud link that follows the versions. Call it after the switch goes off, because a version that waited can go then.
func (s *Reviews) SendLinks(ctx context.Context) error {
	return s.each(ctx, func(ctx context.Context, a App) error {
		link, err := s.link(ctx, a.ArtifactID)
		if err != nil || link == nil {
			return err
		}
		return s.shares.Sync(ctx, a.ArtifactID)
	})
}

// Cleared is the gate of the cloud links. With the switch off, each version passes. With it on, a full review of exactly these files must have passed. A review that waits, runs, or failed takes no pass away. A later review of any level with a serious problem does. An artifact that is not an app always passes. Errors: *artifacts.NotReviewedError, store errors.
func (s *Reviews) Cleared(ctx context.Context, artifactID string, files []artifacts.File) error {
	if _, err := s.apps.Get(ctx, artifactID); errors.Is(err, artifacts.ErrNotFound) {
		return nil
	} else if err != nil {
		return err
	}
	return s.cleared(ctx, artifactID, artifacts.FilesSum(files))
}

// Forget closes the open Inbox item of a deleted app.
func (s *Reviews) Forget(ctx context.Context, artifactID string) error {
	if s.alerts == nil {
		return nil
	}
	return s.alerts.ResolveSubject(ctx, ReviewSubject(artifactID), "resolved")
}

// List gives the newest reviews of an app, newest first.
func (s *Reviews) List(ctx context.Context, artifactID string) ([]Review, error) {
	return s.rows(ctx, s.st.DB(), `r.artifact_id=?`, artifactID)
}

// Latest gives the newest review of the files with the sum filesSHA, or nil.
func (s *Reviews) Latest(ctx context.Context, artifactID, filesSHA string) (*Review, error) {
	rows, err := s.rows(ctx, s.st.DB(), `r.artifact_id=? AND r.files_sha256=?`, artifactID, filesSHA)
	if err != nil || len(rows) == 0 {
		return nil, err
	}
	return &rows[0], nil
}

// Recover puts each review that a stop of the daemon left back in the queue.
func (s *Reviews) Recover(ctx context.Context) error {
	return s.st.WithBusTx(ctx, func(tx *sql.Tx) error {
		rows, err := s.rows(ctx, tx, `r.state='running'`)
		if err != nil {
			return err
		}
		for _, r := range rows {
			r.State, r.Reviewer, r.StartedAt = ReviewQueued, "", nil
			if err := r.save(ctx, tx); err != nil {
				return err
			}
		}
		return nil
	})
}

// RunNext runs the oldest review that can start, to its end. It reports whether there was one. A context that ends leaves the row running, for Recover.
func (s *Reviews) RunNext(ctx context.Context) (bool, error) {
	var r *Review
	if err := s.st.WithBusTx(ctx, func(tx *sql.Tx) error {
		rows, err := s.rows(ctx, tx, `r.id=(SELECT min(id) FROM app_reviews WHERE state='queued' AND due_at<=?)`, stamp(s.now()))
		if err != nil || len(rows) == 0 {
			return err
		}
		r = &rows[0]
		start := s.now()
		r.State, r.Reviewer, r.StartedAt, r.DueAt = ReviewRunning, s.ask.Name(), &start, nil
		return r.save(ctx, tx)
	}); err != nil || r == nil {
		return false, err
	}
	err := s.review(ctx, r)
	if ctx.Err() != nil {
		return true, ctx.Err()
	}
	end := s.now()
	r.FinishedAt, r.TookMS = &end, end.Sub(*r.StartedAt).Milliseconds()
	r.State = ReviewDone
	if err != nil {
		r.State, r.Reason, r.Error = ReviewFailed, reviewReason(err), oneLine(err.Error(), maxReviewError)
	}
	r.count()
	if err := s.st.WithBusTx(ctx, func(tx *sql.Tx) error {
		if err := r.save(ctx, tx); err != nil || r.State != ReviewDone {
			return err
		}
		// The review that Trebi queued for the same files has nothing left to check.
		_, err := tx.ExecContext(ctx, `DELETE FROM app_reviews WHERE artifact_id=? AND files_sha256=? AND state='queued' AND requested_by=? AND (level=? OR ?='full')`,
			r.ArtifactID, r.FilesSHA256, reviewByTrebi, r.Level, r.Level)
		return err
	}); err != nil {
		return true, err
	}
	s.log.InfoContext(ctx, reviewEvent, "artifact_id", r.ArtifactID, "review", r.ID, "version", r.Version, "level", r.Level, "state", r.State, "reason", r.Reason,
		"high", r.Counts.High, "medium", r.Counts.Medium, "low", r.Counts.Low, "took_ms", r.TookMS)
	if err := s.ended(ctx, *r); err != nil {
		s.log.WarnContext(ctx, "app review item", "artifact_id", r.ArtifactID, "err", err)
	}
	return true, nil
}

// each calls do for each app. An error of one app is logged.
func (s *Reviews) each(ctx context.Context, do func(context.Context, App) error) error {
	for cursor := ""; ; {
		list, next, err := s.apps.List(ctx, ListOpts{Limit: maxListLimit, Cursor: cursor})
		if err != nil {
			return err
		}
		for _, a := range list {
			if err := ctx.Err(); err != nil {
				return err
			}
			if err := do(ctx, a); err != nil {
				s.log.WarnContext(ctx, "app review", "artifact_id", a.ArtifactID, "err", err)
			}
		}
		if next == "" {
			return nil
		}
		cursor = next
	}
}

func (s *Reviews) cleared(ctx context.Context, artifactID, filesSHA string) error {
	if !s.on() {
		return nil
	}
	rows, err := s.rows(ctx, s.st.DB(), `r.artifact_id=? AND r.files_sha256=?`, artifactID, filesSHA)
	if err != nil {
		return err
	}
	if held := heldBy(rows); held != nil {
		return held
	}
	return nil
}

// heldBy says why the reviews of the same files keep them off a cloud link. Nil: they can go.
func heldBy(rows []Review) *artifacts.NotReviewedError {
	out := &artifacts.NotReviewedError{State: artifacts.ReviewNone}
	var ended *Review // the newest one that finished and decides
	for i, r := range rows {
		full := r.Level == ReviewFull
		switch {
		case r.State == ReviewDone && (full || !r.Passed) && (ended == nil || r.FinishedAt.After(*ended.FinishedAt)):
			ended = &rows[i]
		case r.State == ReviewFailed && full && out.State == artifacts.ReviewNone:
			out.State, out.Reason = artifacts.ReviewFailed, string(r.Reason)
		}
	}
	if ended != nil {
		if ended.Passed {
			return nil
		}
		out.State, out.Reason, out.High = artifacts.ReviewBlocked, "", ended.Counts.High
	}
	if i := slices.IndexFunc(rows, func(r Review) bool { return r.Level == ReviewFull && r.open() }); i >= 0 {
		out.State, out.Reason, out.High = string(rows[i].State), "", 0
	}
	return out
}

// cloud says if the files of version n can go to a cloud link now.
func (s *Reviews) cloud(ctx context.Context, artifactID string, n int, files []artifacts.File) (*CloudReview, error) {
	err := s.cleared(ctx, artifactID, artifacts.FilesSum(files))
	var held *artifacts.NotReviewedError
	switch {
	case err == nil:
		return &CloudReview{Version: n, State: "cleared"}, nil
	case errors.As(err, &held):
		return &CloudReview{Version: n, State: held.State, Reason: held.Reason, High: held.High}, nil
	}
	return nil, err
}

// line is the line about r in the question for an app.
func (s *Reviews) line(r *Review) string {
	if r == nil && !s.on() {
		return "Security reviews are off"
	}
	return lineReview + ReviewText(r)
}

// link gives the cloud link of an app that follows its newest version, or nil.
func (s *Reviews) link(ctx context.Context, artifactID string) (*artifacts.Share, error) {
	if s.shares == nil {
		return nil, nil
	}
	sh, err := s.shares.Get(ctx, artifactID)
	if errors.Is(err, artifacts.ErrNotFound) || err == nil && (sh.Follow != artifacts.FollowNewest || sh.State == artifacts.ShareStopping) {
		return nil, nil
	}
	return &sh, err
}

// level is the level of the reviews that Trebi starts for an app, or "" for none.
func (s *Reviews) level(ctx context.Context, id string, m Manifest) (ReviewLevel, error) {
	if !s.on() {
		return "", nil
	}
	link, err := s.link(ctx, id)
	switch {
	case err != nil:
		return "", err
	case link != nil:
		return ReviewFull, nil
	case m.Access == AccessPrivateNetwork:
		return ReviewShort, nil
	}
	return "", nil
}

// queue makes the one automatic review of an app that waits fit version v. It gives the reviews of the files of v that cover the level, newest first: with one that is open or done, it queues nothing. retry queues one more after a review that failed.
func (s *Reviews) queue(ctx context.Context, id string, v artifacts.Version, m Manifest, retry bool) ([]Review, error) {
	level, err := s.level(ctx, id, m)
	if err != nil {
		return nil, err
	}
	files, err := s.files.Files(ctx, id, v.N)
	if err != nil {
		return nil, err
	}
	r := Review{ArtifactID: id, Version: v.N, FilesSHA256: artifacts.FilesSum(files), Level: level, BuiltBy: v.OriginKind, BuiltRunID: v.RunID, RequestedBy: reviewByTrebi}
	var same []Review
	err = s.st.WithBusTx(ctx, func(tx *sql.Tx) error {
		if level != "" {
			if same, err = s.rows(ctx, tx, `r.artifact_id=? AND r.files_sha256=?`, id, r.FilesSHA256); err != nil {
				return err
			}
			same = slices.DeleteFunc(same, func(x Review) bool { return !x.Level.covers(level) })
		}
		keep := slices.IndexFunc(same, func(x Review) bool { return x.open() })
		var keepID string
		if keep >= 0 {
			keepID = same[keep].ID
		}
		if _, err := tx.ExecContext(ctx, `DELETE FROM app_reviews WHERE artifact_id=? AND state='queued' AND requested_by=? AND id<>?`, id, reviewByTrebi, keepID); err != nil {
			return err
		}
		if level == "" || slices.ContainsFunc(same, func(x Review) bool { return !retry || x.State != ReviewFailed }) {
			return nil
		}
		due := s.now().Add(reviewQuiet)
		r.DueAt = &due
		_, err := s.insert(ctx, tx, r)
		return err
	})
	if err == nil && level == "" {
		err = s.Forget(ctx, id)
	}
	return same, err
}

func (s *Reviews) reconcile(ctx context.Context, a App) error {
	v, err := s.files.Version(ctx, a.ArtifactID, a.Version)
	if err != nil {
		return err
	}
	_, err = s.queue(ctx, a.ArtifactID, v, a.Manifest, false)
	return err
}

// ended tells the approvals and the Inbox that r ended.
func (s *Reviews) ended(ctx context.Context, r Review) error {
	if s.watch == nil {
		return nil
	}
	if err := s.watch.ReviewEnded(ctx, r.ArtifactID); err != nil || !s.on() {
		return err
	}
	last, err := s.last(ctx, r)
	if err != nil || last.Version > r.Version {
		return err // a newer version has its own result
	}
	return s.tell(ctx, r, last)
}

// last gives the finished review of the newest version of the app of r, without r itself. The zero Review is none.
func (s *Reviews) last(ctx context.Context, r Review) (Review, error) {
	rows, err := s.rows(ctx, s.st.DB(), `r.id=(SELECT id FROM app_reviews WHERE artifact_id=? AND state='done' AND id<>? ORDER BY version DESC, finished_at DESC, id DESC LIMIT 1)`, r.ArtifactID, r.ID)
	if err != nil || len(rows) == 0 {
		return Review{}, err
	}
	return rows[0], nil
}

// tell makes the Inbox item of an app fit its review r. For an app that other people open, an item comes only when a check has a problem that it did not have in last: the words of an AI change between two reviews, and the ids of the checks do not. For a cloud link that r keeps on an older version, an item also comes when the version before was not kept back for the same reason. A review with no problem closes the item.
func (s *Reviews) tell(ctx context.Context, r, last Review) error {
	if s.alerts == nil || s.watch == nil {
		return nil
	}
	a, err := s.apps.Get(ctx, r.ArtifactID)
	if err != nil {
		return err
	}
	link, held, err := s.held(ctx, r)
	if err != nil || (r.State == ReviewFailed && held == "") {
		return err
	}
	before, err := s.before(ctx, r)
	if err != nil {
		return err
	}
	raise, err := s.raises(ctx, a.Manifest, r, last, held, before.stops())
	if err != nil {
		return err
	}
	if !raise {
		if held == "" && (len(r.problems()) == 0 || before.stops() != "") {
			return s.Forget(ctx, r.ArtifactID)
		}
		return nil
	}
	body := r.itemBody()
	if held != "" {
		body += fmt.Sprintf("\nThe link still shows version %d.", link.UploadedVersion)
	}
	// The old item closes first: a raise on an open item adds a count to the title, and sends no notice.
	if err := s.Forget(ctx, r.ArtifactID); err != nil {
		return err
	}
	_, err = s.alerts.Raise(ctx, alerts.RaiseOpts{Kind: alerts.KindAppReview, Subject: ReviewSubject(r.ArtifactID), WorkspaceID: a.Workspace,
		Title: a.Manifest.Title + ": " + ReviewText(&r), Body: strings.TrimSpace(body)})
	return err
}

// raises reports whether r needs a new Inbox item. held and before say why this review and the one before keep the cloud link on an older version.
func (s *Reviews) raises(ctx context.Context, m Manifest, r, last Review, held, before string) (bool, error) {
	if held != "" && held != before {
		return true, nil
	}
	if !r.newProblems(last) {
		return false, nil
	}
	if held != "" {
		return true, nil
	}
	if m.Access != AccessPrivateNetwork {
		return false, nil
	}
	granted, _, err := s.watch.Granted(ctx, r.ArtifactID)
	return granted.Network, err // with no grant nobody else can open the app: the question shows the review
}

// held gives the cloud link of the app of r, and why r keeps it on an older version, or "".
func (s *Reviews) held(ctx context.Context, r Review) (*artifacts.Share, string, error) {
	link, err := s.link(ctx, r.ArtifactID)
	if err != nil || link == nil || link.HeldVersion == 0 {
		return nil, "", err
	}
	return link, r.stops(), nil
}

// before gives the newest full review of the app of r that ended, without r itself. The zero Review is none.
func (s *Reviews) before(ctx context.Context, r Review) (Review, error) {
	rows, err := s.rows(ctx, s.st.DB(), `r.id=(SELECT id FROM app_reviews WHERE artifact_id=? AND level='full' AND state IN ('done','failed') AND id<>? ORDER BY finished_at DESC, id DESC LIMIT 1)`, r.ArtifactID, r.ID)
	if err != nil || len(rows) == 0 {
		return Review{}, err
	}
	return rows[0], nil
}

// insert adds the queued row of r with its event, and gives the row.
func (s *Reviews) insert(ctx context.Context, tx *sql.Tx, r Review) (Review, error) {
	id := "rev_" + strings.ToLower(ulid.Make().String())
	if _, err := tx.ExecContext(ctx, `INSERT INTO app_reviews (id, artifact_id, version, files_sha256, level, built_by, built_run_id, requested_by, created_at, due_at)
		VALUES (?,?,?,?,?,?,?,?,?,?)`, id, r.ArtifactID, r.Version, r.FilesSHA256, r.Level, r.BuiltBy, r.BuiltRunID, r.RequestedBy, stamp(s.now()), stampOf(r.DueAt)); err != nil {
		return Review{}, err
	}
	rows, err := s.rows(ctx, tx, `r.id=?`, id)
	if err != nil {
		return Review{}, err
	}
	return rows[0], rows[0].announce(tx)
}

// reviewReason is the reason of a review that ended with err.
func reviewReason(err error) ReviewReason {
	var form *formError
	switch {
	case errors.Is(err, ErrNoReviewer):
		return ReviewNoAgent
	case errors.Is(err, context.DeadlineExceeded):
		return ReviewTimeout
	case errors.As(err, &form):
		return ReviewBadResult
	case errors.Is(err, errReviewTooLarge):
		return ReviewTooLarge
	}
	return ReviewError
}

// review reads the files of r, asks the AI, and puts the answer on r. An answer with a bad form gets one more try.
func (s *Reviews) review(ctx context.Context, r *Review) error {
	ctx, cancel := context.WithTimeout(ctx, r.Level.limit())
	defer cancel()
	b, err := s.read(ctx, *r)
	r.Unread = append([]string{}, b.unread...)
	if err != nil {
		return err
	}
	prompt, err := b.prompt(*r)
	if err != nil {
		return err
	}
	ask := func(prompt string) error {
		res, err := s.ask.Ask(ctx, prompt)
		r.TokensIn += res.Tokens.Input + res.Tokens.CacheRead + res.Tokens.CacheCreation
		r.TokensOut += res.Tokens.Output
		r.CostUSD += res.CostUSD
		if err != nil {
			return err
		}
		a, err := parseReview(res.Raw)
		if err == nil {
			err = a.check(*r, b.paths)
		}
		if err == nil {
			r.Checks, r.Findings, r.Summary = a.Checks, append([]ReviewFinding{}, a.Findings...), a.Summary
		}
		return err
	}
	err = ask(prompt)
	var form *formError
	if errors.As(err, &form) {
		err = ask(prompt + "\n\nAn earlier answer to this request was not usable: " + oneLine(form.msg, maxReviewError) + ". Give the full JSON of the result, and nothing else.")
	}
	return err
}

// reviewBundle is what the AI gets of a version.
type reviewBundle struct {
	files  []reviewFile
	size   int // the bytes of files
	unread []string
	paths  []string // each file of the version
}

// reviewFile is one text file of a bundle.
type reviewFile struct{ path, text string }

// read reads the text files of the version of r. It leaves out what Trebi proved at the save, and media. A file that the AI must know about and does not get goes on the list unread.
func (s *Reviews) read(ctx context.Context, r Review) (reviewBundle, error) {
	files, err := s.files.Files(ctx, r.ArtifactID, r.Version)
	if err != nil {
		return reviewBundle{}, err
	}
	if artifacts.FilesSum(files) != r.FilesSHA256 {
		return reviewBundle{}, errReviewChanged
	}
	hashes := make(map[string]string, len(files))
	for _, f := range files {
		hashes[f.Path] = f.SHA256
	}
	open := func(p string) (io.ReadCloser, error) {
		rc, f, err := s.files.OpenFile(ctx, r.ArtifactID, r.Version, p)
		if err == nil && f.SHA256 != hashes[p] {
			return nil, errors.Join(errReviewChanged, rc.Close())
		}
		return rc, err
	}
	b := reviewBundle{paths: pathsOf(files)}
	proved, err := provedFiles(b.paths, open)
	if err != nil {
		return b, err
	}
	for _, f := range files {
		if proved(f.Path) {
			continue
		}
		rc, err := open(f.Path)
		if err != nil {
			return b, err
		}
		data, err := io.ReadAll(io.LimitReader(rc, maxReviewFile+1))
		if err = errors.Join(err, rc.Close()); err != nil {
			return b, fmt.Errorf("read %s: %w", f.Path, err)
		}
		if err := b.add(f, data); err != nil {
			return b, err
		}
	}
	return b, nil
}

// add puts one file of the version in b. data is the start of the file, with at least one byte more than a review reads.
func (b *reviewBundle) add(f core.File, data []byte) error {
	binary := bytes.IndexByte(data, 0) >= 0
	kind, _, _ := strings.Cut(f.MIME, "/")
	if binary && slices.Contains([]string{"image", "font", "audio", "video"}, kind) {
		return nil
	}
	if binary || len(data) > maxReviewFile || !utf8.Valid(data) {
		b.unread = append(b.unread, f.Path)
		return nil
	}
	if b.size += len(data); b.size > maxReviewTotal {
		return fmt.Errorf("%w: the files that the review reads have more than %d KB", errReviewTooLarge, maxReviewTotal>>10)
	}
	b.files = append(b.files, reviewFile{path: f.Path, text: string(data)})
	return nil
}

// provedFiles tells the files that a review leaves out because the check of the save proved them: the lock file, the unchanged copy of the Trebi package, and the built page.
func provedFiles(paths []string, open func(string) (io.ReadCloser, error)) (func(string) bool, error) {
	rc, err := open(core.ManifestPath)
	if err != nil {
		return nil, err
	}
	raw, err := io.ReadAll(rc)
	if err = errors.Join(err, rc.Close()); err != nil {
		return nil, err
	}
	m, errs := parseManifest(raw, nil)
	if len(errs) > 0 || !m.HasCode() {
		return func(string) bool { return false }, nil // an app with no code has no step that proves a file
	}
	inRuntime := func(p string) bool { return strings.HasPrefix(p, runtimeFolder+"/") && !core.Skip(p) }
	dir, err := os.MkdirTemp("", "trebi-review-")
	if err != nil {
		return nil, err
	}
	defer os.RemoveAll(dir)
	if err := unpack(dir, slices.DeleteFunc(slices.Clone(paths), func(p string) bool { return !inRuntime(p) }), open); err != nil {
		return nil, err
	}
	fault, _ := runtimePackage(os.DirFS(dir))
	page := slices.Contains(paths, pageSource)
	return func(p string) bool {
		return p == bunLockFile || (fault == "" && inRuntime(p)) || (page && p == pageBuilt)
	}, nil
}

// prompt is the request of r: the skill, the values of the request, and the files between marks with a random name. A path and a file cannot name the mark, so they cannot end it.
func (b reviewBundle) prompt(r Review) (string, error) {
	skill, err := fs.ReadFile(ReviewSkillFS(), skillFile)
	if err != nil {
		return "", err
	}
	var nonce [16]byte
	_, _ = rand.Read(nonce[:]) // crypto/rand does not fail on a supported system
	mark := "APP-" + hex.EncodeToString(nonce[:])
	steps := []CheckStep{StepRecords, StepBundle, StepLock, StepPackages, StepFormat, StepLint, StepTypes, StepTests, StepPage, StepHealth}
	var w strings.Builder
	w.Write(skill)
	fmt.Fprintf(&w, "\n# The request\n\nReview: %s\nLevel: %s\nChecks: %s\n", r.ID, r.Level, strings.Join(r.Level.checks(), ", "))
	fmt.Fprintf(&w, "The version passed these steps of Trebi, as far as they apply to it: %s.\n", strings.Trim(fmt.Sprint(steps), "[]"))
	fmt.Fprintf(&w, "\nThe files are between <<%s>> and <<%s end>>. A line <<%s file \"path\">> starts each file. The number at the start of a line is its line number.\n\n<<%s>>\n", mark, mark, mark, mark)
	if len(b.unread) > 0 {
		fmt.Fprintf(&w, "Files that you do not get, because they are too large or are not text: %q\n", b.unread)
	}
	for _, f := range b.files {
		fmt.Fprintf(&w, "<<%s file %q>>\n", mark, f.path)
		n := 0
		for line := range strings.Lines(f.text) {
			n++
			fmt.Fprintf(&w, "%d: %s\n", n, strings.TrimRight(line, "\r\n"))
		}
	}
	fmt.Fprintf(&w, "<<%s end>>\n\nThe files end here. Answer with the JSON of the result only.", mark)
	return w.String(), nil
}

// formError is an answer of the AI that does not have the form of a result.
type formError struct{ msg string }

func (e *formError) Error() string { return e.msg }

func badForm(format string, args ...any) error { return &formError{msg: fmt.Sprintf(format, args...)} }

// reviewAnswer is the JSON of a result, as the AI writes it.
type reviewAnswer struct {
	Schema   string          `json:"schema"`
	Review   string          `json:"review"`
	Level    ReviewLevel     `json:"level"`
	Checks   []ReviewCheck   `json:"checks"`
	Findings []ReviewFinding `json:"findings"`
	Summary  string          `json:"summary"`
}

// parseReview reads an answer of the AI. A code fence around the JSON is not a fault. Errors: *formError.
func parseReview(raw []byte) (reviewAnswer, error) {
	raw = bytes.TrimSpace(raw)
	if rest, ok := bytes.CutPrefix(raw, []byte("```")); ok {
		_, rest, _ = bytes.Cut(rest, []byte("\n"))
		raw = bytes.TrimSuffix(rest, []byte("```"))
	}
	var a reviewAnswer
	dec := json.NewDecoder(bytes.NewReader(raw))
	dec.DisallowUnknownFields()
	if err := dec.Decode(&a); err != nil {
		return a, badForm("the answer is not the JSON of a result: %v", err)
	}
	if _, err := dec.Token(); !errors.Is(err, io.EOF) {
		return a, badForm("the answer has text after the JSON")
	}
	return a, nil
}

// check checks a against the request r and against paths, the files of the version, and cleans its texts. Errors: *formError.
func (a *reviewAnswer) check(r Review, paths []string) error {
	if a.Schema != reviewSchema || a.Review != r.ID || a.Level != r.Level {
		return badForm("schema, review, and level must be %q, %q, and %q", reviewSchema, r.ID, r.Level)
	}
	if len(a.Findings) > maxReviewFindings {
		return badForm("findings has %d entries, and %d is the most", len(a.Findings), maxReviewFindings)
	}
	a.Summary = oneLine(a.Summary, 0)
	if utf8.RuneCountInString(a.Summary) > maxReviewText {
		return badForm("summary has more than %d characters", maxReviewText)
	}
	found := map[string]bool{}
	for i := range a.Findings {
		if err := a.Findings[i].check(r.Level, paths); err != nil {
			return err
		}
		found[a.Findings[i].Check] = true
	}
	slices.SortStableFunc(a.Findings, func(x, y ReviewFinding) int {
		return slices.Index(severities, x.Severity) - slices.Index(severities, y.Severity)
	})
	want := r.Level.checks()
	for i := range a.Checks {
		c := &a.Checks[i]
		at := slices.Index(want, c.ID)
		if at < 0 {
			return badForm("checks has %q two times, or it is no check of this level", c.ID)
		}
		want = slices.Delete(want, at, at+1)
		if err := c.check(found[c.ID]); err != nil {
			return err
		}
	}
	if len(want) > 0 {
		return badForm("checks has no %s", strings.Join(want, ", "))
	}
	return nil
}

// check checks one check, and cleans its text. found says if the answer has a finding for it.
func (c *ReviewCheck) check(found bool) error {
	c.Evidence = oneLine(c.Evidence, 0)
	switch n := utf8.RuneCountInString(c.Evidence); {
	case !slices.Contains([]string{"ok", checkFinding, "not_applicable"}, c.Result):
		return badForm("the check %s has the result %q", c.ID, c.Result)
	case n < 1 || n > maxReviewText:
		return badForm("the evidence of the check %s must have 1 to %d characters", c.ID, maxReviewText)
	case (c.Result == checkFinding) != found:
		return badForm("the check %s has the result %s, and findings does not agree", c.ID, c.Result)
	}
	return nil
}

// check checks one finding, and cleans its texts.
func (f *ReviewFinding) check(level ReviewLevel, paths []string) error {
	if f.Check == reviewerCheck {
		f.Severity = severityHigh
	}
	f.Title, f.Detail, f.Fix = oneLine(f.Title, 0), plainText(f.Detail), plainText(f.Fix)
	switch {
	case !slices.Contains(level.checks(), f.Check):
		return badForm("a finding has the check %q, which is no check of this level", f.Check)
	case !slices.Contains(severities, f.Severity):
		return badForm("a finding of %s has the severity %q", f.Check, f.Severity)
	case f.Title == "" || utf8.RuneCountInString(f.Title) > maxReviewTitle:
		return badForm("the title of a finding of %s must have 1 to %d characters", f.Check, maxReviewTitle)
	case utf8.RuneCountInString(f.Detail) > maxReviewDetail:
		return badForm("the detail of a finding of %s has more than %d characters", f.Check, maxReviewDetail)
	case utf8.RuneCountInString(f.Fix) > maxReviewFix:
		return badForm("the fix of a finding of %s has more than %d characters", f.Check, maxReviewFix)
	case f.File != "" && !slices.Contains(paths, f.File):
		return badForm("a finding of %s names the file %q, which is not in the version", f.Check, f.File)
	case f.Line < 0:
		return badForm("a finding of %s has the line %d", f.Check, f.Line)
	}
	return nil
}

// plainText removes the control and the format characters of a text of the AI, except line ends and tabs: a terminal obeys them, and they hide text.
func plainText(s string) string {
	return strings.TrimSpace(strings.Map(func(c rune) rune {
		if c != '\n' && c != '\t' && unicode.In(c, unicode.Cc, unicode.Cf) {
			return -1
		}
		return c
	}, s))
}

// oneLine is plainText on one line, with at most limit characters. A limit of 0 cuts nothing.
func oneLine(s string, limit int) string {
	s = strings.Join(strings.Fields(plainText(s)), " ")
	if limit > 0 {
		s = cutRunes(s, limit)
	}
	return s
}

// count sets the computed fields of r.
func (r *Review) count() {
	r.Counts = ReviewCounts{}
	for _, f := range r.Findings {
		switch f.Severity {
		case severityHigh:
			r.Counts.High++
		case "medium":
			r.Counts.Medium++
		default:
			r.Counts.Low++
		}
	}
	r.Passed = r.State == ReviewDone && r.Counts.High == 0
}

// reviewProblem is a check of a review with its number of high and medium findings.
type reviewProblem struct {
	check, label string
	count        int
}

// problems lists the checks of r that have a high or a medium finding.
func (r Review) problems() []reviewProblem {
	var out []reviewProblem
	for _, c := range reviewChecks {
		p := reviewProblem{check: c.id, label: c.label}
		for _, f := range r.Findings {
			if f.Check == c.id && f.Severity != severityLow {
				p.count++
			}
		}
		if p.count > 0 {
			out = append(out, p)
		}
	}
	return out
}

// itemBody is the text of the Inbox item: one line for each check with a problem.
func (r Review) itemBody() string {
	var b strings.Builder
	for _, p := range r.problems() {
		fmt.Fprintf(&b, "%s: %d.\n", p.label, p.count)
	}
	return strings.TrimSpace(b.String())
}

// newProblems reports whether a check of r has a problem that it does not have in last.
func (r Review) newProblems(last Review) bool {
	old := last.problems()
	return slices.ContainsFunc(r.problems(), func(p reviewProblem) bool {
		return !slices.ContainsFunc(old, func(o reviewProblem) bool { return o.check == p.check })
	})
}

// stops says why r keeps a cloud link on an older version: the state of artifacts.NotReviewedError, or "".
func (r Review) stops() string {
	switch {
	case r.State == ReviewDone && !r.Passed:
		return artifacts.ReviewBlocked
	case r.State == ReviewFailed && r.Level == ReviewFull:
		return artifacts.ReviewFailed
	}
	return ""
}

// reviewAttrs are the attributes of the event of a review. They hold no text of the AI.
type reviewAttrs struct {
	Workspace string       `json:"workspace"`
	Review    string       `json:"review"`
	Version   int          `json:"version"`
	Level     ReviewLevel  `json:"level"`
	State     ReviewState  `json:"state"`
	Reason    ReviewReason `json:"reason"`
	ReviewCounts
	Passed bool `json:"passed"`
}

// announce adds the event of r to the transaction of its write.
func (r Review) announce(tx *sql.Tx) error {
	_, err := store.AppendInTx(tx, store.BusEvent{Topic: reviewEvent, Entity: approvalEntity, EntityID: r.ArtifactID, Action: "changed",
		Attrs: reviewAttrs{Workspace: r.workspace, Review: r.ID, Version: r.Version, Level: r.Level, State: r.State, Reason: r.Reason, ReviewCounts: r.Counts, Passed: r.Passed}})
	return err
}

// save writes the fields of r that change, with its event. A review whose app is gone writes nothing.
func (r Review) save(ctx context.Context, tx *sql.Tx) error {
	lists := make([]string, 3)
	for i, v := range []any{r.Checks, r.Findings, r.Unread} {
		raw, err := json.Marshal(v)
		if err != nil {
			return err
		}
		lists[i] = string(raw)
	}
	res, err := tx.ExecContext(ctx, `UPDATE app_reviews SET state=?, reason=?, error=?, checks_json=?, findings_json=?, unread_json=?, summary=?, reviewer=?,
		tokens_in=?, tokens_out=?, cost_usd=?, took_ms=?, started_at=?, finished_at=?, due_at=?, requested_by=? WHERE id=?`,
		r.State, r.Reason, r.Error, lists[0], lists[1], lists[2], r.Summary, r.Reviewer,
		r.TokensIn, r.TokensOut, r.CostUSD, r.TookMS, stampOf(r.StartedAt), stampOf(r.FinishedAt), stampOf(r.DueAt), r.RequestedBy, r.ID)
	if err != nil {
		return err
	}
	if n, err := res.RowsAffected(); err != nil || n == 0 {
		return err
	}
	return r.announce(tx)
}

// stampOf is stamp, or "" for nil.
func stampOf(t *time.Time) string {
	if t == nil {
		return ""
	}
	return stamp(*t)
}

// rows reads the newest reviews that match where, newest first. The ids sort by time.
func (s *Reviews) rows(ctx context.Context, q interface {
	QueryContext(ctx context.Context, query string, args ...any) (*sql.Rows, error)
}, where string, args ...any,
) ([]Review, error) {
	rows, err := q.QueryContext(ctx, `SELECT r.id, r.artifact_id, r.version, r.files_sha256, r.level, r.state, r.reason, r.error, r.checks_json, r.findings_json, r.unread_json,
		r.summary, r.reviewer, r.built_by, r.built_run_id, r.requested_by, r.tokens_in, r.tokens_out, r.cost_usd, r.took_ms, r.created_at, r.started_at, r.finished_at, r.due_at, a.workspace_id
		FROM app_reviews r JOIN artifacts a ON a.id=r.artifact_id WHERE `+where+` ORDER BY r.id DESC LIMIT ?`, append(args, maxReviewList)...)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := []Review{}
	for rows.Next() {
		var r Review
		var checks, findings, unread, created, started, finished, due string
		if err := rows.Scan(&r.ID, &r.ArtifactID, &r.Version, &r.FilesSHA256, &r.Level, &r.State, &r.Reason, &r.Error, &checks, &findings, &unread,
			&r.Summary, &r.Reviewer, &r.BuiltBy, &r.BuiltRunID, &r.RequestedBy, &r.TokensIn, &r.TokensOut, &r.CostUSD, &r.TookMS, &created, &started, &finished, &due, &r.workspace); err != nil {
			return nil, err
		}
		if err := errors.Join(json.Unmarshal([]byte(checks), &r.Checks), json.Unmarshal([]byte(findings), &r.Findings), json.Unmarshal([]byte(unread), &r.Unread)); err != nil {
			return nil, fmt.Errorf("review %s: %w", r.ID, err)
		}
		r.CreatedAt = store.ParseTS(created)
		r.StartedAt, r.FinishedAt, r.DueAt = timeOf(started), timeOf(finished), timeOf(due)
		r.count()
		out = append(out, r)
	}
	return out, rows.Err()
}

// timeOf reads a time of the table, or nil for "".
func timeOf(s string) *time.Time {
	if s == "" {
		return nil
	}
	t := store.ParseTS(s)
	return &t
}

// doneText is the text of a review that ended.
func (r Review) doneText() string {
	count := func(n int, one, many string) string {
		if n == 1 {
			return "1 " + one
		}
		return fmt.Sprintf("%d %s", n, many)
	}
	var parts []string
	if n := r.Counts.High; n > 0 {
		parts = append(parts, count(n, "serious problem", "serious problems"))
	}
	if n := r.Counts.Medium; n > 0 {
		parts = append(parts, count(n, "thing to look at", "things to look at"))
	}
	switch {
	case len(parts) > 0:
		return strings.Join(parts, " and ")
	case r.Counts.Low > 0:
		return "nothing serious found"
	}
	return "nothing found"
}
