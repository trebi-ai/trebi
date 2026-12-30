package alerts

import (
	"cmp"
	"context"
	"database/sql"
	"errors"
	"fmt"
	"maps"
	"slices"
	"strings"
	"time"

	"github.com/trebi-ai/trebi/internal/notify"
	"github.com/trebi-ai/trebi/internal/outbox"
	"github.com/trebi-ai/trebi/internal/runs"
	"github.com/trebi-ai/trebi/internal/store"
)

// ErrInvalid wraps a bad inbox filter or apply request.
var ErrInvalid = errors.New("invalid")

// MaxApplyIDs is the most ids one Apply call takes.
const MaxApplyIDs = 500

// InboxView selects open items (inbox), the open items that need a person
// (needs), the other open items (updates), or closed items (done).
type InboxView string

const (
	ViewInbox   InboxView = "inbox"
	ViewNeeds   InboxView = "needs"
	ViewUpdates InboxView = "updates"
	ViewDone    InboxView = "done"
)

// InboxOp is one change of the read or Done state. OpUpdate and OpPrune
// occur only on the bus.
type InboxOp string

const (
	OpRead      InboxOp = "read"
	OpUnread    InboxOp = "unread"
	OpArchive   InboxOp = "archive"
	OpUnarchive InboxOp = "unarchive"
	OpUpdate    InboxOp = "update"
	OpPrune     InboxOp = "prune"
)

// Who closed an item.
const (
	DoneBySystem = "system"
	DoneByUser   = "user"
	// DoneByOff is an item that Trebi closed at raise time or after a level
	// change, because the kind is off.
	DoneByOff = "off"
)

// InboxItem is the §3.12 wire struct. Read, Done, and NeedsAction are
// derived from the stored state.
type InboxItem struct {
	ID          string     `json:"id"`
	Kind        InboxKind  `json:"kind"`
	Read        bool       `json:"read"`
	Done        bool       `json:"done"`
	NeedsAction bool       `json:"needs_action"`
	ReadAt      *time.Time `json:"read_at,omitempty"`
	DoneAt      *time.Time `json:"done_at,omitempty"`
	DoneBy      string     `json:"done_by,omitempty"`
	Subject     string     `json:"subject,omitempty"`
	Title       string     `json:"title"`
	// Label groups the item: the folder of its job, else its agent, else
	// Apps or Trebi. From is who sent it. Headline is the title with no
	// sender and no repeat count, and Count is that count. Reason is one
	// short line about an item that needs no answer.
	Label    string `json:"label"`
	From     string `json:"from,omitempty"`
	Headline string `json:"headline"`
	Count    int    `json:"count"`
	Reason   string `json:"reason,omitempty"`
	// EndsAt is when the request or the question ends.
	EndsAt *time.Time `json:"ends_at,omitempty"`
	// YesNo says that Approve and Deny answer the item.
	YesNo          bool   `json:"yes_no,omitempty"`
	Body           string `json:"body,omitempty"`
	Hint           string `json:"hint,omitempty"`
	Workspace      string `json:"workspace,omitempty"`
	JobID          string `json:"job_id,omitempty"`
	JobName        string `json:"job_name,omitempty"`
	RunID          string `json:"run_id,omitempty"`
	Connector      string `json:"connector,omitempty"`
	AlertKind      string `json:"alert_kind,omitempty"`
	EmailMessageID string `json:"email_message_id,omitempty"`
	ProposalID     string `json:"proposal_id,omitempty"`
	EventID        string `json:"event_id,omitempty"`
	DecisionID     string `json:"decision_id,omitempty"`
	RequestID      string `json:"request_id,omitempty"`
	// Signals say what the item is about. The urgent rules of a person
	// read them.
	Signals   Signals       `json:"signals"`
	Actions   []InboxAction `json:"actions"`
	CreatedAt time.Time     `json:"created_at"`
	TraceID   string        `json:"trace_id"`
	// Delivery is pending, delivered, failed, inbox_only, level_inbox (the
	// level of the kind is inbox, so Trebi sent nothing), or off (the kind is
	// off in the scope).
	Delivery   string     `json:"delivery,omitempty"`
	Deliveries []Delivery `json:"deliveries,omitempty"`
	Revision   int64      `json:"revision"`
	UpdatedAt  time.Time  `json:"updated_at,omitempty"`
	// People are the people of the item, in name order. An item from
	// before the people of an item has none.
	People []ItemPerson `json:"people"`

	folder string // the folder of the job
}

// InboxFilter selects items for List and for Apply. A zero View is the inbox.
type InboxFilter struct {
	View      InboxView `json:"view,omitempty"`
	Kind      InboxKind `json:"kind,omitempty"`
	Workspace string    `json:"workspace,omitempty"`
	Unread    bool      `json:"unread,omitempty"`
	Query     string    `json:"q,omitempty"`
	AlertKind string    `json:"alert_kind,omitempty"`
	Connector string    `json:"connector,omitempty"`
	// Person keeps only the items that name the person. Case does not
	// matter.
	Person string `json:"person,omitempty"`
}

// ListOpts is one page of a filtered inbox list.
type ListOpts struct {
	InboxFilter
	Limit  int
	Cursor string
}

// InboxCounts are the badge counts of one workspace scope.
type InboxCounts struct {
	Inbox         int               `json:"inbox"`
	Done          int               `json:"done"`
	Needs         int               `json:"needs"`
	NeedsUnread   int               `json:"needs_unread"`
	Updates       int               `json:"updates"`
	UpdatesUnread int               `json:"updates_unread"`
	Unread        map[InboxKind]int `json:"unread"` // open and unread, per kind
}

// InboxPage is one List result.
type InboxPage struct {
	Items      []InboxItem `json:"items"`
	NextCursor string      `json:"next_cursor,omitempty"`
	Counts     InboxCounts `json:"counts"`
}

// InboxSelector names the items of one Apply: ids or a filter, not both.
type InboxSelector struct {
	IDs     []string
	Filter  *InboxFilter
	Confirm bool
	// Person keeps only the items that name the person. An id that does
	// not name the person gives ErrNotFound.
	Person string
}

// PendingRef is an open approval or request that an archive would hide.
type PendingRef struct {
	ID        string    `json:"id"`
	Kind      InboxKind `json:"kind"`
	AlertKind string    `json:"alert_kind"`
	Title     string    `json:"title"`
	RunID     string    `json:"run_id,omitempty"`
	RequestID string    `json:"request_id,omitempty"`
}

// InboxApplyResult lists the changed ids. Pending is set, and nothing
// changes, when an archive without confirm holds open approvals or requests.
type InboxApplyResult struct {
	Updated []string     `json:"updated"`
	Pending []PendingRef `json:"pending,omitempty"`
}

// InboxUpdate is the attrs of an inbox.updated bus frame.
type InboxUpdate struct {
	Op    InboxOp  `json:"op"`
	IDs   []string `json:"ids"`
	Count int      `json:"count"`
	By    string   `json:"by,omitempty"`
}

func inboxKinds() []InboxKind {
	return []InboxKind{InboxApproval, InboxRequest, InboxFailure, InboxHealth, InboxWatchdog, InboxEscalation}
}

// pendingAlertKinds hold a run, a request, or a question that waits for an
// answer.
func pendingAlertKind(k string) bool {
	switch Kind(k) {
	case KindWaiting, KindAgentProposal, KindRequest, KindRequestReminder, KindQuestion:
		return true
	}
	return false
}

// needsAction is the "Needs you" rule: an open approval or request, or an
// open blocker or critical alert.
func needsAction(kind InboxKind, alertKind string, done bool) bool {
	if done {
		return false
	}
	if kind == InboxApproval || kind == InboxRequest {
		return true
	}
	spec, ok := Lookup(Kind(alertKind))
	return ok && (spec.Severity == SeverityBlocker || spec.Severity == SeverityCritical)
}

// needsSQL is needsAction as a condition on an open row.
var needsSQL = func() string { //nolint:gochecknoglobals // static condition, never mutated
	q := `(kind IN ('approval','request') OR COALESCE(alert_kind,'') IN (''`
	specs := kindSpecs()
	for _, k := range slices.Sorted(maps.Keys(specs)) {
		if sev := specs[k].Severity; sev == SeverityBlocker || sev == SeverityCritical {
			q += `,'` + string(k) + `'`
		}
	}
	return q + `))`
}()

// Check validates the view and the kind.
func (f InboxFilter) Check() error {
	switch f.View {
	case "", ViewInbox, ViewNeeds, ViewUpdates, ViewDone:
	default:
		return fmt.Errorf("%w: view %q: want inbox, needs, updates, or done", ErrInvalid, f.View)
	}
	if f.Kind != "" && !slices.Contains(inboxKinds(), f.Kind) {
		return fmt.Errorf("%w: unknown kind %q", ErrInvalid, f.Kind)
	}
	return nil
}

// personSQL keeps the items that name one person, with no regard for case.
const personSQL = ` AND EXISTS (SELECT 1 FROM inbox_people p WHERE p.inbox_id = inbox_items.id AND LOWER(p.person) = LOWER(?))`

// Names reports whether an inbox item of the subject names the person.
func (s *Service) Names(ctx context.Context, subject, person string) (bool, error) {
	var n int
	err := s.st.DB().QueryRowContext(ctx, `SELECT COUNT(*) FROM inbox_items WHERE subject = ?`+personSQL,
		subject, person).Scan(&n)
	return n > 0, err
}

// where is the SQL condition of the filter, after "WHERE 1=1".
func (f InboxFilter) where() (string, []any) {
	q := ` AND done_at IS NULL`
	switch f.View {
	case ViewDone:
		q = ` AND done_at IS NOT NULL`
	case ViewNeeds:
		q += ` AND ` + needsSQL
	case ViewUpdates:
		q += ` AND NOT ` + needsSQL
	}
	var args []any
	if f.Workspace != "" {
		q += ` AND (workspace_id = ? OR workspace_id = '' OR workspace_id IS NULL)`
		args = append(args, f.Workspace)
	}
	if f.Kind != "" {
		q += ` AND kind=?`
		args = append(args, string(f.Kind))
	}
	if f.AlertKind != "" {
		q += ` AND alert_kind=?`
		args = append(args, f.AlertKind)
	}
	if f.Connector != "" {
		q += ` AND connector=?`
		args = append(args, f.Connector)
	}
	if f.Person != "" {
		q += personSQL
		args = append(args, f.Person)
	}
	if f.Unread {
		q += ` AND read_at IS NULL`
	}
	if text := strings.TrimSpace(f.Query); text != "" {
		cond, likes := store.ContainsSQL(text, "title", "subject", "body")
		q += ` AND ` + cond
		args = append(args, likes...)
	}
	return q, args
}

func (o InboxOp) valid() bool {
	return o == OpRead || o == OpUnread || o == OpArchive || o == OpUnarchive
}

// changes reports whether the op changes a row in this state.
func (o InboxOp) changes(read, done bool) bool {
	switch o {
	case OpRead:
		return !read
	case OpUnread:
		return read
	case OpArchive:
		return !done
	case OpUnarchive:
		return done
	}
	return false
}

// set is the SET clause of the op.
func (o InboxOp) set(now string) (string, []any) {
	switch o {
	case OpRead:
		return `read_at=?`, []any{now}
	case OpUnread:
		return `read_at=NULL`, nil
	case OpArchive:
		return `done_at=?, done_by=?`, []any{now, DoneByUser}
	default:
		return `done_at=NULL, done_by=NULL`, nil
	}
}

func (sel InboxSelector) check() error {
	switch {
	case len(sel.IDs) > 0 && sel.Filter != nil:
		return fmt.Errorf("%w: set ids or filter, not both", ErrInvalid)
	case len(sel.IDs) == 0 && sel.Filter == nil:
		return fmt.Errorf("%w: set ids or filter", ErrInvalid)
	case len(sel.IDs) > MaxApplyIDs:
		return fmt.Errorf("%w: %d ids; the limit is %d", ErrInvalid, len(sel.IDs), MaxApplyIDs)
	case sel.Filter != nil:
		return sel.Filter.Check()
	}
	return nil
}

const inboxCols = `id, kind, COALESCE(subject,''), COALESCE(title,''), COALESCE(body,''),
	COALESCE(hint,''), COALESCE(run_id,''), COALESCE(workspace_id,''), COALESCE(job_id,''),
	COALESCE((SELECT ji.name FROM job_index ji WHERE ji.id = inbox_items.job_id), ''),
	COALESCE(alert_kind,''), COALESCE(connector,''), COALESCE(actions,''), COALESCE(trace_id,''),
	COALESCE(email_message_id,''), revision, created_at, updated_at,
	read_at, done_at, COALESCE(done_by,''), COALESCE(delivery,''), COALESCE(request_id,''), COALESCE(signals,'{}'),
	COALESCE((SELECT ji.folder FROM job_index ji WHERE ji.id = inbox_items.job_id), ''),
	(SELECT r.expires_at FROM requests r WHERE r.id = inbox_items.request_id)`

func scanInbox(row scanner, includeBody bool) (*InboxItem, error) {
	var it InboxItem
	var body, acts string
	var readAt, doneAt, endsAt sql.NullString
	var signals string
	var created, updated string
	err := row.Scan(&it.ID, &it.Kind, &it.Subject, &it.Title, &body, &it.Hint, &it.RunID, &it.Workspace, &it.JobID, &it.JobName,
		&it.AlertKind, &it.Connector, &acts, &it.TraceID, &it.EmailMessageID, &it.Revision, &created, &updated,
		&readAt, &doneAt, &it.DoneBy, &it.Delivery, &it.RequestID, &signals, &it.folder, &endsAt)
	if err != nil {
		return nil, err
	}
	if id, ok := strings.CutPrefix(it.Subject, "proposal/"); ok {
		it.ProposalID = id
	}
	if rest, ok := strings.CutPrefix(it.Subject, "route/wait/"); ok {
		it.DecisionID, it.EventID, _ = strings.Cut(rest, "/")
	}
	if includeBody {
		it.Body = body
	}
	it.Actions = unmarshalActions(acts)
	if it.Delivery == DeliveryFailed {
		it.Actions = append(it.Actions, InboxAction{Kind: ActionViewOutbox, Route: "/history/outbox?inbox=" + it.ID, Label: "View outbox"})
	}
	it.CreatedAt = parseTime(created)
	it.UpdatedAt = parseTime(updated)
	it.Signals = parseSignals(signals)
	if it.EndsAt = nullTime(endsAt); it.EndsAt == nil {
		it.EndsAt = it.Signals.DeadlineAt
	}
	it.ReadAt = nullTime(readAt)
	it.DoneAt = nullTime(doneAt)
	it.Read, it.Done = it.ReadAt != nil, it.DoneAt != nil
	it.NeedsAction = needsAction(it.Kind, it.AlertKind, it.Done)
	it.Headline, it.Count = baseTitle(it.Title), titleCount(it.Title)
	if !it.NeedsAction {
		it.Reason = reasonLine(body)
	}
	return &it, nil
}

func nullTime(v sql.NullString) *time.Time {
	if !v.Valid {
		return nil
	}
	t := parseTime(v.String)
	return &t
}

// List returns one page newest first, with the badge counts of the
// workspace scope. Body is omitted (the list stays thin). The Done view
// sorts by close time.
func (s *Service) List(ctx context.Context, opts ListOpts) (InboxPage, error) {
	if err := opts.Check(); err != nil {
		return InboxPage{}, err
	}
	if opts.Limit <= 0 {
		opts.Limit = 50
	}
	opts.Limit = min(opts.Limit, 200)
	where, args := opts.where()
	order := ` ORDER BY id DESC`
	if opts.Cursor != "" {
		if opts.View == ViewDone {
			where += ` AND (done_at < (SELECT done_at FROM inbox_items WHERE id=?)
				OR (done_at = (SELECT done_at FROM inbox_items WHERE id=?) AND id < ?))`
			args = append(args, opts.Cursor, opts.Cursor, opts.Cursor)
		} else {
			where += ` AND id < ?`
			args = append(args, opts.Cursor)
		}
	}
	if opts.View == ViewDone {
		order = ` ORDER BY done_at DESC, id DESC`
	}
	rows, err := s.st.DB().QueryContext(ctx, `SELECT `+inboxCols+` FROM inbox_items WHERE 1=1`+where+order+` LIMIT ?`,
		append(args, opts.Limit)...)
	if err != nil {
		return InboxPage{}, err
	}
	defer rows.Close()
	page := InboxPage{Items: []InboxItem{}}
	for rows.Next() {
		item, err := scanInbox(rows, false)
		if err != nil {
			return InboxPage{}, err
		}
		page.Items = append(page.Items, *item)
	}
	if err := rows.Err(); err != nil {
		return InboxPage{}, err
	}
	if len(page.Items) == opts.Limit {
		page.NextCursor = page.Items[len(page.Items)-1].ID
	}
	ids := make([]string, len(page.Items))
	for i := range page.Items {
		ids[i] = page.Items[i].ID
	}
	people, err := s.peopleOf(ctx, ids)
	if err != nil {
		return InboxPage{}, err
	}
	words := s.wordBook()
	for i := range page.Items {
		words.fill(ctx, &page.Items[i])
		if people[page.Items[i].ID] == nil {
			page.Items[i].People = []ItemPerson{}
			continue
		}
		page.Items[i].People = people[page.Items[i].ID]
	}
	page.Counts, err = s.Counts(ctx, opts.Workspace, opts.Person)
	return page, err
}

// Counts returns the badge counts. A set workspace keeps its rows plus
// global rows. A set person counts only the items that name the person.
func (s *Service) Counts(ctx context.Context, workspace, person string) (InboxCounts, error) {
	scope, args := "", []any{}
	if workspace != "" {
		scope = ` AND (workspace_id = ? OR workspace_id = '' OR workspace_id IS NULL)`
		args = append(args, workspace)
	}
	if person != "" {
		scope += personSQL
		args = append(args, person)
	}
	c := InboxCounts{Unread: map[InboxKind]int{}}
	for _, k := range inboxKinds() {
		c.Unread[k] = 0
	}
	rows, err := s.st.DB().QueryContext(ctx, `SELECT kind, done_at IS NOT NULL, read_at IS NOT NULL, `+needsSQL+`, COUNT(*)
		FROM inbox_items WHERE 1=1`+scope+` GROUP BY 1, 2, 3, 4`, args...)
	if err != nil {
		return c, fmt.Errorf("inbox counts: %w", err)
	}
	defer rows.Close()
	for rows.Next() {
		var kind InboxKind
		var done, read, needs bool
		var n int
		if err := rows.Scan(&kind, &done, &read, &needs, &n); err != nil {
			return c, err
		}
		if done {
			c.Done += n
			continue
		}
		total, unread := &c.Updates, &c.UpdatesUnread
		if needs {
			total, unread = &c.Needs, &c.NeedsUnread
		}
		c.Inbox += n
		*total += n
		if !read {
			c.Unread[kind] += n
			*unread += n
		}
	}
	return c, rows.Err()
}

// peopleOf lists the people of the items by item id, in name order. An
// item with no people row is not in the map.
func (s *Service) peopleOf(ctx context.Context, ids []string) (map[string][]ItemPerson, error) {
	out := map[string][]ItemPerson{}
	if len(ids) == 0 {
		return out, nil
	}
	rows, err := s.st.DB().QueryContext(ctx, `SELECT inbox_id, person, role FROM inbox_people
		WHERE inbox_id IN (`+placeholders(len(ids))+`) ORDER BY inbox_id, person`, anySlice(ids)...)
	if err != nil {
		return nil, fmt.Errorf("inbox people: %w", err)
	}
	defer rows.Close()
	for rows.Next() {
		var id string
		var p ItemPerson
		if err := rows.Scan(&id, &p.Name, &p.Role); err != nil {
			return nil, err
		}
		out[id] = append(out[id], p)
	}
	return out, rows.Err()
}

// Get returns one inbox item including body and people.
func (s *Service) Get(ctx context.Context, id string) (*InboxItem, error) {
	row := s.st.DB().QueryRowContext(ctx, `SELECT `+inboxCols+` FROM inbox_items WHERE id=?`, id)
	item, err := scanInbox(row, true)
	if errors.Is(err, sql.ErrNoRows) {
		return nil, ErrNotFound
	}
	if err != nil {
		return item, err
	}
	people, err := s.peopleOf(ctx, []string{id})
	if err != nil {
		return nil, err
	}
	item.People = people[id]
	if item.People == nil {
		item.People = []ItemPerson{}
	}
	s.wordBook().fill(ctx, item)
	item.Deliveries, err = s.deliveries(ctx, id)
	if err != nil {
		return nil, err
	}
	return item, nil
}

// deliveries lists the route deliveries of an inbox item by step. Without an
// outbox, the list is empty.
func (s *Service) deliveries(ctx context.Context, inboxID string) ([]Delivery, error) {
	if s.opts.Outbox == nil {
		return nil, nil
	}
	rows, _, err := s.opts.Outbox.List(ctx, outbox.Filter{InboxID: inboxID, Limit: 100})
	if err != nil {
		return nil, fmt.Errorf("inbox %s deliveries: %w", inboxID, err)
	}
	var out []Delivery
	for _, r := range rows {
		if r.RouteStep == nil {
			continue
		}
		out = append(out, Delivery{
			Step: *r.RouteStep, Via: cmp.Or(r.Instance, notify.ViaEmail), Target: cmp.Or(r.Room, r.Recipients),
			Status: string(r.Status), Error: r.ErrorMessage, SentAt: r.SentAt,
		})
	}
	slices.SortFunc(out, func(a, b Delivery) int { return cmp.Compare(a.Step, b.Step) })
	return out, nil
}

// RunNotices lists the inbox items of a run, oldest first, as notices for the
// chapters of the run. Without an outbox, the deliveries stay empty.
func (s *Service) RunNotices(ctx context.Context, runID string) ([]runs.Notice, error) {
	rows, err := s.st.DB().QueryContext(ctx, `SELECT `+inboxCols+` FROM inbox_items WHERE run_id=? ORDER BY created_at, id`, runID)
	if err != nil {
		return nil, fmt.Errorf("inbox of run %s: %w", runID, err)
	}
	var items []InboxItem
	for rows.Next() {
		item, err := scanInbox(rows, false)
		if err != nil {
			_ = rows.Close()
			return nil, fmt.Errorf("inbox of run %s: %w", runID, err)
		}
		items = append(items, *item)
	}
	err = rows.Err()
	_ = rows.Close() // the iteration is done; the error is read above
	if err != nil {
		return nil, fmt.Errorf("inbox of run %s: %w", runID, err)
	}
	out := make([]runs.Notice, 0, len(items))
	for _, it := range items {
		n := runs.Notice{Kind: runs.NoticeInbox, InboxID: it.ID, At: it.CreatedAt, Title: it.Title, AlertKind: it.AlertKind}
		deliv, err := s.deliveries(ctx, it.ID)
		if err != nil {
			return nil, err
		}
		for _, d := range deliv {
			n.Deliveries = append(n.Deliveries, runs.NoticeDelivery{Via: d.Via, Status: d.Status, SentAt: d.SentAt})
		}
		out = append(out, n)
	}
	return out, nil
}

// applyRow is one candidate row of an Apply.
type applyRow struct {
	PendingRef
	read, done bool
}

// Apply runs op on the selected items in one transaction and emits one
// inbox.updated frame. Rows that the op does not change are left out of
// Updated. An unknown id fails the whole call with ErrNotFound.
func (s *Service) Apply(ctx context.Context, op InboxOp, sel InboxSelector) (InboxApplyResult, error) {
	res := InboxApplyResult{Updated: []string{}}
	if !op.valid() {
		return res, fmt.Errorf("%w: op %q: want read, unread, archive, or unarchive", ErrInvalid, op)
	}
	if err := sel.check(); err != nil {
		return res, err
	}
	now := s.opts.Now().UTC().Format(time.RFC3339Nano)
	err := s.st.WithBusTx(ctx, func(tx *sql.Tx) error {
		cands, err := selectApplyRows(ctx, tx, sel)
		if err != nil {
			return err
		}
		var ids []string
		var pending []PendingRef
		for _, c := range cands {
			if !op.changes(c.read, c.done) {
				continue
			}
			ids = append(ids, c.ID)
			if op == OpArchive && pendingAlertKind(c.AlertKind) {
				pending = append(pending, c.PendingRef)
			}
		}
		if len(pending) > 0 && !sel.Confirm {
			res.Pending = pending
			return nil
		}
		if len(ids) == 0 {
			return nil
		}
		set, setArgs := op.set(now)
		for chunk := range slices.Chunk(ids, MaxApplyIDs) {
			args := append(append(slices.Clone(setArgs), now), anySlice(chunk)...)
			if _, err := tx.ExecContext(ctx, `UPDATE inbox_items SET `+set+`, updated_at=?, revision=revision+1
				WHERE id IN (`+placeholders(len(chunk))+`)`, args...); err != nil {
				return fmt.Errorf("inbox %s: %w", op, err)
			}
		}
		res.Updated = ids
		if op == OpRead || op == OpArchive {
			if err := s.clearItemNoticesTx(ctx, tx, ids, nil); err != nil {
				return err
			}
		}
		_, err = store.AppendInTx(tx, inboxUpdated(op, ids, ""))
		return err
	})
	return res, err
}

// selectApplyRows reads the candidate rows of a selector, newest first.
func selectApplyRows(ctx context.Context, tx *sql.Tx, sel InboxSelector) ([]applyRow, error) {
	q := `SELECT id, kind, COALESCE(alert_kind,''), COALESCE(title,''), COALESCE(run_id,''), COALESCE(request_id,''),
		read_at IS NOT NULL, done_at IS NOT NULL FROM inbox_items WHERE 1=1`
	var args []any
	if sel.Filter != nil {
		where, wargs := sel.Filter.where()
		q, args = q+where, wargs
	} else {
		q += ` AND id IN (` + placeholders(len(sel.IDs)) + `)`
		args = anySlice(sel.IDs)
	}
	if sel.Person != "" {
		q, args = q+personSQL, append(args, sel.Person)
	}
	rows, err := tx.QueryContext(ctx, q+` ORDER BY id DESC`, args...)
	if err != nil {
		return nil, fmt.Errorf("inbox select: %w", err)
	}
	defer rows.Close()
	var out []applyRow
	seen := map[string]bool{}
	for rows.Next() {
		var r applyRow
		if err := rows.Scan(&r.ID, &r.Kind, &r.AlertKind, &r.Title, &r.RunID, &r.RequestID, &r.read, &r.done); err != nil {
			return nil, err
		}
		seen[r.ID] = true
		out = append(out, r)
	}
	if err := rows.Err(); err != nil {
		return nil, err
	}
	for _, id := range sel.IDs {
		if !seen[id] {
			return nil, fmt.Errorf("inbox item %s: %w", id, ErrNotFound)
		}
	}
	return out, nil
}

// Close marks one open item Done by the system: its source no longer
// needs the user. The read state stays. how names the cause in the log.
func (s *Service) Close(ctx context.Context, id, how string) error {
	return s.closeBy(ctx, id, DoneBySystem, how)
}

// closeBy marks one open item Done by the given closer. The order of each
// person of the item ends.
func (s *Service) closeBy(ctx context.Context, id, by, how string) error {
	now := s.opts.Now().UTC().Format(time.RFC3339Nano)
	var changed bool
	err := s.st.WithBusTx(ctx, func(tx *sql.Tx) error {
		res, err := tx.ExecContext(ctx, `UPDATE inbox_items SET done_at=?, done_by=?, updated_at=?, revision=revision+1
			WHERE id=? AND done_at IS NULL`, now, by, now, id)
		if err != nil {
			return err
		}
		if n, _ := res.RowsAffected(); n == 0 {
			var one int
			if err := tx.QueryRowContext(ctx, `SELECT 1 FROM inbox_items WHERE id=?`, id).Scan(&one); errors.Is(err, sql.ErrNoRows) {
				return ErrNotFound
			}
			return nil
		}
		changed = true
		if _, err := tx.ExecContext(ctx, `UPDATE inbox_people SET state=?, next_at=NULL WHERE inbox_id=? AND state<>?`, RailDone, id, RailDone); err != nil {
			return err
		}
		if err := s.clearItemNoticesTx(ctx, tx, []string{id}, nil); err != nil {
			return err
		}
		_, err = store.AppendInTx(tx, inboxUpdated(OpArchive, []string{id}, by))
		return err
	})
	if err == nil && changed {
		s.log.Info("inbox.resolved", "id", id, "how", how)
	}
	return err
}

// CloseForJobs closes the open items of the jobs, as Close does. An approval
// or a request of a run that still lives stays open, because the run needs
// the answer. It returns the number of closed items.
func (s *Service) CloseForJobs(ctx context.Context, jobIDs []string, how string) (int, error) {
	if len(jobIDs) == 0 {
		return 0, nil
	}
	marks := strings.TrimSuffix(strings.Repeat("?,", len(jobIDs)), ",")
	args := make([]any, len(jobIDs))
	for i, id := range jobIDs {
		args[i] = id
	}
	rows, err := s.st.DB().QueryContext(ctx, `SELECT id FROM inbox_items
		WHERE done_at IS NULL AND job_id IN (`+marks+`)
		AND NOT (kind IN ('approval','request') AND run_id IN (SELECT id FROM runs WHERE status IN ('running','parked')))
		ORDER BY id`, args...)
	if err != nil {
		return 0, fmt.Errorf("inbox select: %w", err)
	}
	var ids []string
	for rows.Next() {
		var id string
		if err := rows.Scan(&id); err != nil {
			_ = rows.Close() // the scan error wins
			return 0, err
		}
		ids = append(ids, id)
	}
	if err := rows.Close(); err != nil {
		return 0, err
	}
	closed := 0
	for _, id := range ids {
		switch err := s.Close(ctx, id, how); {
		case err == nil:
			closed++
		case errors.Is(err, ErrNotFound):
		default:
			return closed, err
		}
	}
	return closed, nil
}

// Prune deletes the Done items that closed before now minus the retention.
func (s *Service) Prune(ctx context.Context, now time.Time) (int, error) {
	cutoff := now.Add(-s.opts.DoneRetention).UTC().Format(time.RFC3339Nano)
	var ids []string
	err := s.st.WithBusTx(ctx, func(tx *sql.Tx) error {
		rows, err := tx.QueryContext(ctx, `SELECT id FROM inbox_items WHERE done_at IS NOT NULL AND done_at < ? ORDER BY id`, cutoff)
		if err != nil {
			return err
		}
		for rows.Next() {
			var id string
			if err := rows.Scan(&id); err != nil {
				_ = rows.Close() // the scan error wins
				return err
			}
			ids = append(ids, id)
		}
		if err := rows.Close(); err != nil {
			return err
		}
		if len(ids) == 0 {
			return nil
		}
		// The people of an item live as long as the item.
		if _, err := tx.ExecContext(ctx, `DELETE FROM inbox_people WHERE inbox_id IN (
			SELECT id FROM inbox_items WHERE done_at IS NOT NULL AND done_at < ?)`, cutoff); err != nil {
			return err
		}
		if _, err := tx.ExecContext(ctx, `DELETE FROM inbox_items WHERE done_at IS NOT NULL AND done_at < ?`, cutoff); err != nil {
			return err
		}
		_, err = store.AppendInTx(tx, inboxUpdated(OpPrune, ids, ""))
		return err
	})
	if err != nil {
		return 0, fmt.Errorf("inbox prune: %w", err)
	}
	return len(ids), nil
}

// prune runs Prune at most once an hour from Tick.
func (s *Service) prune(ctx context.Context) {
	now := s.opts.Now()
	s.mu.Lock()
	due := now.Sub(s.lastPrune) >= time.Hour
	if due {
		s.lastPrune = now
	}
	s.mu.Unlock()
	if !due {
		return
	}
	if n, err := s.Prune(ctx, now); err != nil {
		s.log.Warn("inbox prune", "error", err)
	} else if n > 0 {
		s.log.Info("inbox prune", "count", n)
	}
}

// inboxUpdated is the inbox.updated frame of one change. One id also sets
// the entity id.
func inboxUpdated(op InboxOp, ids []string, by string) store.BusEvent {
	ev := store.BusEvent{
		Topic: "inbox.updated", Entity: "inbox", Action: "updated",
		Attrs: InboxUpdate{Op: op, IDs: ids, Count: len(ids), By: by},
	}
	if len(ids) == 1 {
		ev.EntityID = ids[0]
	}
	return ev
}

func placeholders(n int) string {
	return strings.TrimSuffix(strings.Repeat("?,", n), ",")
}

func anySlice(ids []string) []any {
	out := make([]any, len(ids))
	for i, id := range ids {
		out[i] = id
	}
	return out
}

// KindStats returns the numbers of each kind: the alerts since local midnight
// and the newest title. The bus keeps the counts for 7 days.
func (s *Service) KindStats(ctx context.Context) (map[string]notify.KindStat, error) {
	midnight := s.localMidnight()
	counts, err := s.st.CountBus(ctx, store.ListBusOpts{
		Topics: []string{"alert.raised", "alert.suppressed"}, Exact: true, Since: midnight,
	}, "kind")
	if err != nil {
		return nil, fmt.Errorf("kind stats: %w", err)
	}
	out := map[string]notify.KindStat{}
	for kind, n := range counts {
		out[kind] = notify.KindStat{Today: n}
	}
	// Doctor items do not pass through Raise, so they have no bus row.
	var doctor int
	if err := s.st.DB().QueryRowContext(ctx, `SELECT COUNT(*) FROM inbox_items WHERE alert_kind=? AND created_at >= ?`,
		string(KindDoctor), midnight.UTC().Format(time.RFC3339Nano)).Scan(&doctor); err != nil {
		return nil, fmt.Errorf("kind stats: %w", err)
	}
	if doctor > 0 {
		out[string(KindDoctor)] = notify.KindStat{Today: doctor}
	}
	rows, err := s.st.DB().QueryContext(ctx, `SELECT alert_kind, title FROM inbox_items WHERE id IN (
		SELECT MAX(id) FROM inbox_items WHERE alert_kind IS NOT NULL AND alert_kind <> '' GROUP BY alert_kind)`)
	if err != nil {
		return nil, fmt.Errorf("kind stats: %w", err)
	}
	defer rows.Close()
	for rows.Next() {
		var kind, title string
		if err := rows.Scan(&kind, &title); err != nil {
			return nil, fmt.Errorf("kind stats: %w", err)
		}
		st := out[kind]
		st.LastTitle = baseTitle(title)
		out[kind] = st
	}
	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("kind stats: %w", err)
	}
	return out, nil
}
