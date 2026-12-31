// Package jobchanges keeps the change records of the step jobs: each write
// that an agent or the assistant makes, until a person keeps or undoes it.
package jobchanges

import (
	"bytes"
	"cmp"
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"os"
	"slices"
	"strings"
	"time"

	"github.com/oklog/ulid/v2"

	"github.com/trebi-ai/trebi/internal/job"
	"github.com/trebi-ai/trebi/internal/proposals"
	"github.com/trebi-ai/trebi/internal/runs"
	"github.com/trebi-ai/trebi/internal/store"
	"github.com/trebi-ai/trebi/internal/workspaces"
)

type Status string

const (
	StatusOpen   Status = "open"
	StatusKept   Status = "kept"
	StatusUndone Status = "undone"
)

// The kinds of the author of a change.
const (
	AuthorAgent     = "agent"
	AuthorAssistant = "assistant"
)

// maxChangeBytes bounds each of the two files of a change.
const maxChangeBytes = 256 << 10

// diffLines is the number of lines of the diff that Get gives.
const diffLines = 400

var (
	ErrNotFound = errors.New("change not found")
	// ErrDecided says that a change is kept or undone already. A *DecidedError names the change.
	ErrDecided  = errors.New("change is already decided")
	ErrNoChange = errors.New("the job file did not change")
	ErrTooLarge = errors.New("the job file is too large for a change record")
	// ErrBadCursor is a list cursor that is not the id of a change.
	ErrBadCursor = errors.New("malformed cursor: not a change id")
	// ErrBadStatus is a status filter that is not open, kept, undone, or all.
	ErrBadStatus = errors.New("status must be open, kept, undone, or all")
)

// DecidedError says that a change is kept or undone.
type DecidedError struct {
	ID     string
	Status Status // empty when another caller decided the change during this call
}

func (e *DecidedError) Error() string {
	if e.Status == "" {
		return "change " + e.ID + " is already decided"
	}
	return "change " + e.ID + " is already " + string(e.Status)
}

func (e *DecidedError) Unwrap() error { return ErrDecided }

// UndoBlockedError says that the job changed after a change, so the old file
// cannot come back. Newer lists the open changes of the same job to undo first.
type UndoBlockedError struct {
	ID    string
	Newer []string
}

func (e *UndoBlockedError) Error() string {
	if len(e.Newer) == 0 {
		return "job changed after " + e.ID
	}
	return "job changed after " + e.ID + "; undo " + strings.Join(e.Newer, ", ") + " first"
}

// Author is who made a change: an agent, or the assistant.
type Author struct {
	Kind           string `json:"kind"`
	Name           string `json:"name"`
	Agent          string `json:"agent"`
	AgentID        string `json:"agent_id"`
	RunID          string `json:"run_id"`
	ConversationID string `json:"conversation_id"`
}

// CheckRun is the first run of the job after a change. It tells whether the change works.
type CheckRun struct {
	ID        string      `json:"id"`
	Kind      string      `json:"kind"`
	Status    string      `json:"status"`
	EndReason string      `json:"end_reason"`
	StartedAt time.Time   `json:"started_at"`
	EndedAt   *time.Time  `json:"ended_at"`
	Steps     []CheckStep `json:"steps"`
}

// CheckStep is one changed step of the check run.
type CheckStep struct {
	Step   string `json:"step"`
	Name   string `json:"name"`
	Status string `json:"status"`
	Tries  int    `json:"tries"`
}

// Change is one change record of a step job. A list gives it without Diff; a
// get fills Diff. The two files of the change are not on the wire.
type Change struct {
	ID            string     `json:"id"`
	WorkspaceID   string     `json:"workspace"`
	JobID         string     `json:"job_id"`
	Job           string     `json:"job"`
	Path          string     `json:"path"`
	Action        string     `json:"action"`
	StepIDs       []string   `json:"steps"`
	Keys          []string   `json:"keys"`
	Author        Author     `json:"author"`
	TriggerRunID  string     `json:"trigger_run_id"`
	Note          string     `json:"note"`
	Status        Status     `json:"status"`
	BeforeHash    string     `json:"before_hash"`
	AfterHash     string     `json:"after_hash"`
	Diff          string     `json:"diff,omitempty"`
	Added         int        `json:"added"`
	Removed       int        `json:"removed"`
	Truncated     bool       `json:"truncated"`
	CanUndo       bool       `json:"can_undo"`
	UndoBlockedBy []string   `json:"undo_blocked_by"`
	CheckRun      *CheckRun  `json:"check_run"`
	DecidedBy     string     `json:"decided_by"`
	DecidedAt     *time.Time `json:"decided_at"`
	CreatedAt     time.Time  `json:"created_at"`
	Revision      int        `json:"revision"`

	before, after []byte
	checkRunID    string
	// createdAt is the stored text of CreatedAt: a sort key with the id.
	createdAt string
}

// RecordOpts is one write to keep.
type RecordOpts struct {
	WorkspaceID, JobID, Job, Path string
	Author                        Author
	TriggerRunID                  string
	Action                        string
	StepIDs, Keys                 []string
	Note                          string
	Before, After                 []byte
	BeforeHash, AfterHash         string
}

// ListOpts lists the changes of one job. An empty Status keeps the open
// changes; "all" keeps each one.
type ListOpts struct {
	JobID  string
	Status Status
	Limit  int
	Cursor string
}

// Decision is who keeps or undoes a change.
type Decision struct{ By string }

// jobFiles is the file side of an undo.
type jobFiles interface {
	RestoreSteps(ctx context.Context, row workspaces.JobRow, before []byte, ifHash string) error
	JobByID(ctx context.Context, id string) (*workspaces.JobRow, error)
}

// runFinder reads the runs of a job.
type runFinder interface {
	FirstRunSince(ctx context.Context, jobID string, since time.Time, excludeRunID string) (*runs.Run, error)
	Get(ctx context.Context, id string) (*runs.Run, error)
	StepViews(ctx context.Context, run *runs.Run, item int) ([]runs.RunStepView, error)
}

// busAppender writes a row change and its bus frame in one transaction.
type busAppender interface {
	AppendEntity(ctx context.Context, write func(tx *sql.Tx) error, ev store.BusEvent) (int64, error)
}

type Service struct {
	st    *store.Store
	files jobFiles
	runs  runFinder
	bus   busAppender
	now   func() time.Time
}

func New(st *store.Store, f jobFiles, r runFinder, b busAppender) *Service {
	return &Service{st: st, files: f, runs: r, bus: b, now: func() time.Time { return time.Now().UTC() }}
}

const changeCols = `id, workspace_id, job_id, job_name, rel_path, author_kind, author_name, author_agent, author_agent_id,
run_id, conversation_id, trigger_run_id, action, step_ids, keys, note, before_content, after_content, before_hash,
after_hash, status, decided_by, decided_at, check_run_id, created_at, revision`

type scanner interface{ Scan(dest ...any) error }

// Record keeps one write. Equal files give ErrNoChange, and a file over
// maxChangeBytes gives ErrTooLarge. The row and its bus frame commit together.
func (s *Service) Record(ctx context.Context, o RecordOpts) (Change, error) {
	switch {
	case bytes.Equal(o.Before, o.After):
		return Change{}, ErrNoChange
	case len(o.Before) > maxChangeBytes || len(o.After) > maxChangeBytes:
		return Change{}, ErrTooLarge
	}
	now := s.now().UTC()
	c := Change{
		ID: "chg_" + strings.ToLower(ulid.Make().String()), WorkspaceID: o.WorkspaceID, JobID: o.JobID, Job: o.Job, Path: o.Path,
		Action: o.Action, StepIDs: orEmpty(o.StepIDs), Keys: orEmpty(o.Keys), Author: o.Author, TriggerRunID: o.TriggerRunID,
		Note: o.Note, BeforeHash: o.BeforeHash, AfterHash: o.AfterHash, Status: StatusOpen, CreatedAt: now, Revision: 1,
		before: o.Before, after: o.After, createdAt: now.Format(time.RFC3339Nano),
	}
	c.Added, c.Removed = proposals.DiffStats(string(o.Before), string(o.After))
	stepIDs, _ := json.Marshal(c.StepIDs)
	keys, _ := json.Marshal(c.Keys)
	_, err := s.bus.AppendEntity(ctx, func(tx *sql.Tx) error {
		return tx.QueryRowContext(ctx, `INSERT INTO job_changes
		(id, workspace_id, job_id, job_name, rel_path, author_kind, author_name, author_agent, author_agent_id, run_id,
		conversation_id, trigger_run_id, action, step_ids, keys, note, before_content, after_content, before_hash, after_hash,
		status, decided_by, decided_at, check_run_id, created_at, revision)
		VALUES (?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?)`,
			c.ID, c.WorkspaceID, c.JobID, c.Job, c.Path, c.Author.Kind, c.Author.Name, c.Author.Agent, c.Author.AgentID, c.Author.RunID,
			c.Author.ConversationID, c.TriggerRunID, c.Action, string(stepIDs), string(keys), c.Note, c.before, c.after,
			c.BeforeHash, c.AfterHash, string(c.Status), c.DecidedBy, nil, c.checkRunID, c.createdAt, c.Revision).Err()
	}, c.event("job.change.created", "created"))
	if err != nil {
		return Change{}, err
	}
	return c, nil
}

// List gives the changes of a job, newest first. The
// cursor is the id of the last change of a page; a cursor that is no change
// gives ErrBadCursor.
func (s *Service) List(ctx context.Context, o ListOpts) ([]Change, string, error) {
	where, args := []string{"1=1"}, []any{}
	if o.JobID != "" {
		where, args = append(where, "job_id=?"), append(args, o.JobID)
	}
	switch status := cmp.Or(string(o.Status), string(StatusOpen)); status {
	case "all":
	case string(StatusOpen), string(StatusKept), string(StatusUndone):
		where, args = append(where, "status=?"), append(args, status)
	default:
		return nil, "", ErrBadStatus
	}
	if o.Cursor != "" {
		var at string
		err := s.st.DB().QueryRowContext(ctx, `SELECT created_at FROM job_changes WHERE id=?`, o.Cursor).Scan(&at)
		if errors.Is(err, sql.ErrNoRows) {
			return nil, "", ErrBadCursor
		}
		if err != nil {
			return nil, "", err
		}
		where, args = append(where, "(created_at < ? OR (created_at = ? AND id < ?))"), append(args, at, at, o.Cursor)
	}
	limit := o.Limit
	if limit <= 0 || limit > 200 {
		limit = 50
	}
	rows, err := s.st.DB().QueryContext(ctx, `SELECT `+changeCols+` FROM job_changes WHERE `+strings.Join(where, " AND ")+
		` ORDER BY created_at DESC, id DESC LIMIT ?`, append(args, limit+1)...)
	if err != nil {
		return nil, "", err
	}
	defer rows.Close()
	out := []Change{}
	for rows.Next() {
		c, err := scanChange(rows)
		if err != nil {
			return nil, "", err
		}
		s.fill(ctx, &c)
		out = append(out, c)
	}
	if err := rows.Err(); err != nil {
		return nil, "", err
	}
	next := ""
	if len(out) > limit {
		out, next = out[:limit], out[limit-1].ID
	}
	return out, next, nil
}

// Get gives one change with its diff. The diff is cut at diffLines, and
// Truncated says so.
func (s *Service) Get(ctx context.Context, id string) (Change, error) {
	c, err := s.byID(ctx, id)
	if err != nil {
		return Change{}, err
	}
	s.fill(ctx, &c)
	full := proposals.UnifiedDiffFiles("JOB.md (before)", "JOB.md (after)", string(c.before), string(c.after))
	c.Diff = proposals.TruncateDiff(full, diffLines)
	c.Truncated = c.Diff != full
	return c, nil
}

// Latest gives the newest change of a job with the status. An empty status is
// open. It gives ErrNotFound when the job has no such change.
func (s *Service) Latest(ctx context.Context, jobID string, status Status) (Change, error) {
	var id string
	err := s.st.DB().QueryRowContext(ctx, `SELECT id FROM job_changes WHERE job_id=? AND status=? ORDER BY created_at DESC, id DESC LIMIT 1`,
		jobID, cmp.Or(string(status), string(StatusOpen))).Scan(&id)
	if errors.Is(err, sql.ErrNoRows) {
		return Change{}, ErrNotFound
	}
	if err != nil {
		return Change{}, err
	}
	return s.Get(ctx, id)
}

// OpenByStep gives, for each step id of the job, the newest open change that
// names it.
func (s *Service) OpenByStep(ctx context.Context, jobID string) (map[string]Change, error) {
	rows, err := s.st.DB().QueryContext(ctx, `SELECT `+changeCols+` FROM job_changes WHERE job_id=? AND status=? ORDER BY created_at DESC, id DESC`,
		jobID, string(StatusOpen))
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := map[string]Change{}
	for rows.Next() {
		c, err := scanChange(rows)
		if err != nil {
			return nil, err
		}
		for _, id := range c.StepIDs {
			if _, has := out[id]; !has {
				out[id] = c
			}
		}
	}
	return out, rows.Err()
}

// Keep closes an open change and freezes its check run. A decided change gives ErrDecided.
func (s *Service) Keep(ctx context.Context, id string, d Decision) (Change, error) {
	c, err := s.byID(ctx, id)
	if err != nil {
		return Change{}, err
	}
	if c.Status != StatusOpen {
		return Change{}, &DecidedError{ID: c.ID, Status: c.Status}
	}
	s.freezeCheck(ctx, &c)
	c.decide(StatusKept, d.By, s.now())
	if err := s.write(ctx, c, "job.change.kept", "kept"); err != nil {
		return Change{}, err
	}
	return c, nil
}

// Undo puts the old file of an open change back, then closes it and freezes
// its check run. A decided change gives ErrDecided. When the job changed after
// the change, the file stays: an open change of the same job that is newer
// gives an *UndoBlockedError that names them, and any other change gives
// workspaces.ErrPrecondition. The restore makes no new record, so an undo is final.
func (s *Service) Undo(ctx context.Context, id string, d Decision) (Change, error) {
	c, err := s.byID(ctx, id)
	if err != nil {
		return Change{}, err
	}
	if c.Status != StatusOpen {
		return Change{}, &DecidedError{ID: c.ID, Status: c.Status}
	}
	row, err := s.files.JobByID(ctx, c.JobID)
	if errors.Is(err, sql.ErrNoRows) {
		return Change{}, ErrNotFound
	}
	if err != nil {
		return Change{}, err
	}
	if err := s.files.RestoreSteps(ctx, *row, c.before, c.AfterHash); err != nil {
		if errors.Is(err, workspaces.ErrPrecondition) {
			if newer, nerr := s.openAfter(ctx, c); nerr == nil && len(newer) > 0 {
				return Change{}, &UndoBlockedError{ID: c.ID, Newer: newer}
			}
		}
		return Change{}, err
	}
	s.freezeCheck(ctx, &c)
	c.decide(StatusUndone, d.By, s.now())
	if err := s.write(ctx, c, "job.change.undone", "undone"); err != nil {
		return Change{}, err
	}
	return c, nil
}

// Prune deletes the kept and undone changes that were decided before before.
// Open changes stay.
func (s *Service) Prune(ctx context.Context, before time.Time) (int, error) {
	res, err := s.st.DB().ExecContext(ctx, `DELETE FROM job_changes WHERE status<>? AND decided_at<?`,
		string(StatusOpen), before.UTC().Format(time.RFC3339Nano))
	if err != nil {
		return 0, err
	}
	n, err := res.RowsAffected()
	return int(n), err
}

func (s *Service) byID(ctx context.Context, id string) (Change, error) {
	c, err := scanChange(s.st.DB().QueryRowContext(ctx, `SELECT `+changeCols+` FROM job_changes WHERE id=?`, id))
	if errors.Is(err, sql.ErrNoRows) {
		return Change{}, ErrNotFound
	}
	return c, err
}

// decide marks a change as decided by who at now.
func (c *Change) decide(status Status, who string, now time.Time) {
	at := now.UTC()
	c.Status, c.DecidedBy, c.DecidedAt, c.Revision = status, who, &at, c.Revision+1
}

// freezeCheck sets the check run of a change and freezes its id.
func (s *Service) freezeCheck(ctx context.Context, c *Change) {
	c.CheckRun = s.checkRun(ctx, *c)
	if c.CheckRun != nil {
		c.checkRunID = c.CheckRun.ID
	}
}

// write stores the decision of a change and its bus frame in one transaction.
// A change that another caller decided first gives ErrDecided, and nothing changes.
func (s *Service) write(ctx context.Context, c Change, topic, action string) error {
	_, err := s.bus.AppendEntity(ctx, func(tx *sql.Tx) error {
		res, err := tx.ExecContext(ctx, `UPDATE job_changes SET status=?, decided_by=?, decided_at=?, check_run_id=?, revision=?
			WHERE id=? AND status=?`,
			string(c.Status), c.DecidedBy, c.DecidedAt.Format(time.RFC3339Nano), c.checkRunID, c.Revision, c.ID, string(StatusOpen))
		if err != nil {
			return err
		}
		if n, err := res.RowsAffected(); err != nil {
			return err
		} else if n == 0 {
			return &DecidedError{ID: c.ID}
		}
		return nil
	}, c.event(topic, action))
	return err
}

// event is the bus frame of a change.
func (c Change) event(topic, action string) store.BusEvent {
	attrs := map[string]any{
		"workspace": c.WorkspaceID, "job_id": c.JobID, "job": c.Job, "steps": c.StepIDs, "author_kind": c.Author.Kind,
	}
	return store.BusEvent{Topic: topic, Entity: "job_change", EntityID: c.ID, Action: action, Revision: int64(c.Revision), Attrs: attrs}
}

// fill sets the derived fields of a change: the line counts, the check run,
// and whether an undo can work now.
func (s *Service) fill(ctx context.Context, c *Change) {
	c.Added, c.Removed = proposals.DiffStats(string(c.before), string(c.after))
	c.CheckRun = s.checkRun(ctx, *c)
	c.UndoBlockedBy = []string{}
	if c.Status != StatusOpen {
		return
	}
	newer, err := s.openAfter(ctx, *c)
	if err != nil {
		return
	}
	c.UndoBlockedBy = newer
	c.CanUndo = len(newer) == 0 && s.fileIsAt(ctx, *c)
}

// checkRun is the run that shows whether the change works: the frozen check
// run of a decided change, else the first run of the job after the change. It
// gives nil when no run started.
func (s *Service) checkRun(ctx context.Context, c Change) *CheckRun {
	var run *runs.Run
	var err error
	if c.checkRunID != "" {
		run, err = s.runs.Get(ctx, c.checkRunID)
	} else {
		run, err = s.runs.FirstRunSince(ctx, c.JobID, c.CreatedAt, c.Author.RunID)
	}
	if err != nil || run == nil {
		return nil
	}
	cr := &CheckRun{ID: run.ID, Kind: run.Kind, Status: string(run.Status), EndReason: string(run.EndReason),
		StartedAt: run.StartedAt, EndedAt: run.EndedAt, Steps: []CheckStep{}}
	if len(c.StepIDs) == 0 {
		return cr
	}
	views, err := s.runs.StepViews(ctx, run, 0)
	if err != nil {
		return cr
	}
	for _, v := range views {
		if slices.Contains(c.StepIDs, v.Step) || slices.ContainsFunc(v.Items, c.inItem) {
			cr.Steps = append(cr.Steps, CheckStep{Step: v.Step, Name: v.Name, Status: string(v.Status), Tries: len(v.Tries)})
		}
	}
	return cr
}

// inItem reports whether an item of a loop ran a step that c changed.
func (c Change) inItem(item runs.RunItemView) bool {
	return slices.ContainsFunc(item.Steps, func(st runs.RunItemStep) bool {
		id, _ := job.SplitItemStepID(st.Step)
		return slices.Contains(c.StepIDs, id)
	})
}

// openAfter lists the open changes of the same job that are newer than c, oldest first.
func (s *Service) openAfter(ctx context.Context, c Change) ([]string, error) {
	rows, err := s.st.DB().QueryContext(ctx, `SELECT id FROM job_changes WHERE job_id=? AND status=? AND (created_at > ? OR (created_at = ? AND id > ?))
		ORDER BY created_at, id`, c.JobID, string(StatusOpen), c.createdAt, c.createdAt, c.ID)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := []string{}
	for rows.Next() {
		var id string
		if err := rows.Scan(&id); err != nil {
			return nil, err
		}
		out = append(out, id)
	}
	return out, rows.Err()
}

// fileIsAt reports whether the file of the job has the content that the change left.
func (s *Service) fileIsAt(ctx context.Context, c Change) bool {
	row, err := s.files.JobByID(ctx, c.JobID)
	if err != nil {
		return false
	}
	data, err := os.ReadFile(row.Path)
	return err == nil && job.ContentHash(data) == c.AfterHash
}

func scanChange(row scanner) (Change, error) {
	var c Change
	var stepIDs, keys string
	var decidedAt sql.NullString
	if err := row.Scan(&c.ID, &c.WorkspaceID, &c.JobID, &c.Job, &c.Path, &c.Author.Kind, &c.Author.Name, &c.Author.Agent,
		&c.Author.AgentID, &c.Author.RunID, &c.Author.ConversationID, &c.TriggerRunID, &c.Action, &stepIDs, &keys, &c.Note,
		&c.before, &c.after, &c.BeforeHash, &c.AfterHash, &c.Status, &c.DecidedBy, &decidedAt, &c.checkRunID, &c.createdAt,
		&c.Revision); err != nil {
		return Change{}, err
	}
	_ = json.Unmarshal([]byte(stepIDs), &c.StepIDs)
	_ = json.Unmarshal([]byte(keys), &c.Keys)
	c.StepIDs, c.Keys = orEmpty(c.StepIDs), orEmpty(c.Keys)
	c.CreatedAt, _ = time.Parse(time.RFC3339Nano, c.createdAt)
	if decidedAt.Valid {
		at, err := time.Parse(time.RFC3339Nano, decidedAt.String)
		if err != nil {
			return Change{}, err
		}
		c.DecidedAt = &at
	}
	return c, nil
}

// orEmpty gives list, or an empty list.
func orEmpty(list []string) []string {
	if list == nil {
		return []string{}
	}
	return list
}
