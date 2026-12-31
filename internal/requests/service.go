package requests

import (
	"cmp"
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/oklog/ulid/v2"

	"github.com/trebi-ai/trebi/internal/agentcli"
	"github.com/trebi-ai/trebi/internal/entitle"
	"github.com/trebi-ai/trebi/internal/outbox"
	"github.com/trebi-ai/trebi/internal/runs"
	"github.com/trebi-ai/trebi/internal/store"
	"github.com/trebi-ai/trebi/internal/tools"
)

type Runs interface {
	Get(ctx context.Context, id string) (*runs.Run, error)
	Unpark(ctx context.Context, runID string, end runs.EndReason) error
	Deliver(ctx context.Context, runID string, extra ...runs.ParkDelivery) (runs.DeliverResult, error)
	AddEvent(ctx context.Context, runID, kind, source string, detail any)
}

// Grant answers the cloud plan grant. A Pro Cloud account grants requests.
type Grant interface{ Entitlement() entitle.State }

// Options are the config knobs of requests.
type Options struct {
	ExpireAfter time.Duration // requests.expire_after; 0 → 168h
	Retain      time.Duration // requests.retain; 0 → 720h
}

const (
	defaultExpireAfter = 168 * time.Hour
	defaultRetain      = 720 * time.Hour
)

// askTextSchema is the form of a question that a person answers with a text.
const askTextSchema = `{"type":"object","properties":{"answer":{"type":"string","title":"Answer","format":"multiline"}},"required":["answer"]}`

var (
	_ runs.ParkGate  = (*Service)(nil)
	_ runs.StepAsker = (*Service)(nil)
)

type Service struct {
	st       *store.Store
	runs     Runs
	grant    Grant
	reports  *ReportStore
	deciders map[string]Decider
	actions  ActionRunner
	opts     Options
	now      func() time.Time
	tz       func() string
	log      *slog.Logger
}

func NewService(st *store.Store, rs Runs, g Grant, reports *ReportStore, o Options) *Service {
	if o.ExpireAfter <= 0 {
		o.ExpireAfter = defaultExpireAfter
	}
	if o.Retain <= 0 {
		o.Retain = defaultRetain
	}
	return &Service{
		st: st, runs: rs, grant: g, reports: reports, opts: o,
		now: func() time.Time { return time.Now().UTC() },
		log: slog.Default().With("source", "requests"),
	}
}

// WithClock replaces the clock. Tests use it.
func (s *Service) WithClock(now func() time.Time) *Service {
	s.now = now
	return s
}

// WithTimeZone sets the source of the time zone of the user. It runs on
// each use, so a later change shows. The window of a pace with no time zone
// uses it. Without it, the zone is the zone of this machine.
func (s *Service) WithTimeZone(f func() string) *Service {
	s.tz = f
	return s
}

// Reports returns the snapshot store.
func (s *Service) Reports() *ReportStore { return s.reports }

// CreateOpts opens a request, or adds its forms to the open request of the
// run. Title, Summary, and ExpiresIn apply only to a new request.
type CreateOpts struct {
	Title     string
	Summary   string
	ExpiresIn time.Duration
	// Payment says that the request is about money. Urgent says that the
	// agent marks the request urgent. Both apply only to a new request.
	Payment bool
	Urgent  bool
	Forms   []FormOpts
	// Source, HopID, and TraceID mark a request that the daemon raises.
	Source  string
	HopID   string
	TraceID string

	// id is the id that CreateStep gives. Such a request joins no other.
	id string
}

// joins reports whether the forms go into the open request of the run.
func (o CreateOpts) joins() bool { return o.id == "" && o.Source != SourceSecret }

// FormOpts is one form of a create call. Report is a file in the working dir.
type FormOpts struct {
	Type    Type
	Title   string
	Summary string
	Target  string
	Payload Payload
	Allow   []Decision
	Report  string
}

// AnswerIn is the answer of a person to every form of one request.
type AnswerIn struct {
	Forms []FormAnswerIn
	By    string
	Via   string
}

// Sources of the requests that the daemon raises.
const (
	// SourceChain marks a chain limit request.
	SourceChain = "chain"
	// SourceSecret marks a secret request or a secret approval.
	SourceSecret = "secret"
	// SourceOperation marks the approval of an operation call of a run.
	SourceOperation = "operation"
	// SourceStep marks the question of an ask step.
	SourceStep = "step"
)

// Decider gets the decision of a request that the daemon raised.
type Decider interface {
	RequestDecided(ctx context.Context, r Request) error
}

// WithDecider sets the receiver of the decisions of the requests of one source.
func (s *Service) WithDecider(source string, d Decider) {
	if s.deciders == nil {
		s.deciders = map[string]Decider{}
	}
	s.deciders[source] = d
}

// ActionRun is the run that asks for the calls of its request.
type ActionRun struct {
	RunID, WorkspaceID, JobName, Kind string
}

// ActionRef names one planned call: the action of one form, for one option.
type ActionRef struct {
	Request string `json:"request"`
	Form    int    `json:"form"`
	Option  string `json:"option,omitempty"`
	Action  string `json:"action"`
}

// QueuedCall is one call that the answer of a person plans. Text is the
// final text in Format, the format of the draft.
type QueuedCall struct {
	Ref          ActionRef
	Call         Call
	Text, Format string
}

// CallStart is the outcome of one queued call: the id of its outbox row and
// of its batch, or the error that refused it.
type CallStart struct {
	Ref      ActionRef
	OutboxID string
	Batch    string
	Err      error
}

// ActionRunner checks and runs the calls that the actions of a form bind.
// CheckCall returns the call with the fields that Trebi sets. StartCalls
// gets the calls of one action of one form; with a pace, they go into one
// outbox batch. The daemon wires it: it joins the requests to the
// connections.
type ActionRunner interface {
	CheckCall(ctx context.Context, run ActionRun, c Call) (Call, error)
	StartCalls(ctx context.Context, run ActionRun, calls []QueuedCall, pace *outbox.Pace) []CallStart
	CallState(ctx context.Context, outboxID string) (ResultStatus, error)
}

// WithActions sets the runner of the calls of the actions. Without a runner,
// Create refuses a form with actions.
func (s *Service) WithActions(a ActionRunner) *Service {
	s.actions = a
	return s
}

// Create opens a request for the run of actor. Only a run can ask, and only
// when the cloud plan grants requests.
func (s *Service) Create(ctx context.Context, actor tools.Actor, o CreateOpts) (Request, error) {
	if actor.RunID == "" {
		return Request{}, ErrNotRun
	}
	o.Source, o.HopID, o.TraceID = "", "", ""
	return s.create(ctx, actor.RunID, o)
}

// CreateSecret opens a secret request or a secret approval for the run of
// actor. Each one is a request of its own: it never joins another.
func (s *Service) CreateSecret(ctx context.Context, actor tools.Actor, o CreateOpts) (Request, error) {
	if actor.RunID == "" {
		return Request{}, ErrNotRun
	}
	o.Source, o.HopID, o.TraceID = SourceSecret, "", ""
	return s.create(ctx, actor.RunID, o)
}

// Conclude closes an open request with a decision that the daemon makes. It
// takes the answer of a secret form, which Answer refuses. (Settle is the
// park gate method.)
func (s *Service) Conclude(ctx context.Context, id string, d Decision, values map[string]any) (Request, error) {
	r, err := s.Get(ctx, id)
	if err != nil {
		return Request{}, err
	}
	if !r.Open() {
		return r, ErrClosed
	}
	in := make([]FormAnswerIn, len(r.Forms))
	for i, f := range r.Forms {
		a := FormAnswer{Decision: d}
		if d == DecisionSubmit && len(values) > 0 {
			a.Values, _ = json.Marshal(values) // plain values always encode
		}
		if err := a.ValidateFor(f); err != nil {
			return Request{}, err
		}
		in[i] = FormAnswerIn{Idx: f.Idx, FormAnswer: a}
	}
	if r, err = s.close(ctx, r, StatusAnswered, &Answered{By: ByUser, Via: ViaDaemon, At: s.now()}, in, nil); err != nil {
		return r, err
	}
	s.afterClose(ctx, r)
	return r, nil
}

// CreateSystem creates a request that the daemon raises for a run, with no
// run token. Source and HopID mark its origin.
func (s *Service) CreateSystem(ctx context.Context, runID string, o CreateOpts) (Request, error) {
	return s.create(ctx, runID, o)
}

// CreateStep opens the request id of a step that waits for its answer. Its
// source is SourceStep or SourceOperation. It never joins an open request.
// When the request id exists, it returns that request.
func (s *Service) CreateStep(ctx context.Context, runID, id string, o CreateOpts) (Request, error) {
	if r, err := s.Get(ctx, id); !errors.Is(err, ErrNotFound) {
		return r, err
	}
	o.id = id
	return s.create(ctx, runID, o)
}

// Granted reports whether the cloud plan grants requests.
func (s *Service) Granted() bool {
	return s.grant != nil && s.grant.Entitlement().Has(entitle.Requests)
}

// AskStep opens the request of an ask step with one form: items with an
// answer for each, a list to pick from, a text, or approve and reject.
func (s *Service) AskStep(ctx context.Context, runID, requestID string, q runs.StepQuestion) error {
	form := FormOpts{Type: TypeConfirm, Title: q.Title, Summary: q.Summary, Allow: []Decision{DecisionApprove, DecisionReject}}
	switch {
	case len(q.Items) > 0:
		form.Type, form.Allow = TypeItems, []Decision{DecisionSubmit, DecisionReject}
		form.Payload.Partial = q.Partial
		for _, it := range q.Items {
			row := Item{ID: it.ID, Label: it.Label}
			for _, v := range it.Values {
				row.Values = append(row.Values, ItemValue(v))
			}
			form.Payload.Items = append(form.Payload.Items, row)
		}
		for _, f := range q.Fields {
			form.Payload.Fields = append(form.Payload.Fields, ItemField(f))
		}
	case len(q.Options) > 0:
		form.Type, form.Allow = TypeChoose, []Decision{DecisionChoose, DecisionReject}
		for _, o := range q.Options {
			form.Payload.Options = append(form.Payload.Options, Option{ID: o, Label: o})
		}
	case q.Text:
		form.Type, form.Allow = TypeForm, []Decision{DecisionSubmit, DecisionReject}
		form.Payload.Schema = json.RawMessage(askTextSchema)
	}
	_, err := s.CreateStep(ctx, runID, requestID, CreateOpts{
		Source: SourceStep, Title: q.Title, Summary: q.Summary, ExpiresIn: q.ExpiresIn, Forms: []FormOpts{form},
	})
	// The error shows on the step, where a form has no index.
	if fe := (*FieldError)(nil); errors.As(err, &fe) && fe.Field == "forms[0].items" {
		return fmt.Errorf("the items %s", fe.Reason)
	}
	return err
}

// StepAnswer gives the state of the request of a step and the answer of the
// person.
func (s *Service) StepAnswer(ctx context.Context, requestID string) (runs.StepAnswer, error) {
	r, err := s.Get(ctx, requestID)
	switch {
	case errors.Is(err, ErrNotFound):
		return runs.StepAnswer{}, fmt.Errorf("%w: %s", runs.ErrStepNotAsked, requestID)
	case err != nil:
		return runs.StepAnswer{}, err
	}
	out := runs.StepAnswer{State: runs.StepAnswerState(r.Status)}
	a := r.Forms[0].Answer
	if r.Status != StatusAnswered || a == nil {
		return out, nil
	}
	out.Note = a.Note
	if r.Forms[0].Type == TypeItems && a.Decision == DecisionSubmit {
		rows, err := a.items(r.Forms[0].Payload)
		if err != nil {
			return out, fmt.Errorf("the answer of request %s: %w", requestID, err)
		}
		out.Items = map[string]runs.StepItemAnswer{}
		for id, row := range rows {
			out.Items[id] = runs.StepItemAnswer{Approve: row.Decision == DecisionApprove, Fields: row.Fields}
		}
		return out, nil
	}
	switch a.Decision {
	case DecisionChoose:
		out.Answer = strings.Join(a.Choices, ", ")
	case DecisionSubmit:
		var v struct {
			Answer string `json:"answer"`
		}
		if err := json.Unmarshal(a.Values, &v); err != nil {
			return out, fmt.Errorf("the answer of request %s: %w", requestID, err)
		}
		out.Answer = v.Answer
	default:
		out.Answer = string(a.Decision)
	}
	return out, nil
}

// AnswerTaken marks the answer of a request of a step as delivered.
func (s *Service) AnswerTaken(ctx context.Context, requestID string) error {
	r, err := s.Get(ctx, requestID)
	if err != nil {
		return err
	}
	s.markDelivery(ctx, r, DeliveryDelivered, "live", r.RunID, "")
	return nil
}

// PersonWait gives the time between from and now that a run and its child
// runs, at each depth, waited for a person, and whether a request is open
// now. Requests that are open at the same time count once.
func (s *Service) PersonWait(ctx context.Context, runID string, from, now time.Time) (wait time.Duration, open bool, err error) {
	rows, err := s.st.DB().QueryContext(ctx, `WITH RECURSIVE tree(id) AS (
			SELECT ? UNION SELECT r.id FROM runs r JOIN tree t ON r.parent_run_id = t.id)
		SELECT q.status, q.created_at, COALESCE(q.answered_at,'') FROM requests q JOIN tree t ON q.run_id = t.id`, runID)
	if err != nil {
		return 0, false, fmt.Errorf("person wait of run %s: %w", runID, err)
	}
	defer rows.Close()
	type span struct{ start, end time.Time }
	var spans []span
	for rows.Next() {
		var status, created, closed string
		if err := rows.Scan(&status, &created, &closed); err != nil {
			return 0, false, fmt.Errorf("person wait of run %s: %w", runID, err)
		}
		sp := span{start: store.ParseTS(created), end: store.ParseTS(closed)}
		if Status(status) == StatusPending {
			sp.end, open = now, true
		}
		spans = append(spans, sp)
	}
	slices.SortFunc(spans, func(a, b span) int { return a.start.Compare(b.start) })
	for _, sp := range spans {
		if sp.start.Before(from) {
			sp.start = from
		}
		if sp.end.After(now) {
			sp.end = now
		}
		if sp.end.After(sp.start) {
			wait += sp.end.Sub(sp.start)
			from = sp.end // the next span counts from here
		}
	}
	return wait, open, rows.Err()
}

// event is the thin bus frame of one request change. The frame of a change
// of the results also carries the state of the actions.
func (r Request) event(topic, action string) store.BusEvent {
	attrs := map[string]string{
		"run_id": r.RunID, "job_id": r.JobID, "job_name": r.JobName, "workspace_id": r.WorkspaceID,
		"status": string(r.Status), "title": r.Title, "delivery_state": string(r.DeliveryState),
		"forms": strconv.Itoa(len(r.Forms)), "turn": strconv.Itoa(r.Turn),
	}
	switch topic {
	case "request.results":
		attrs["actions_state"] = string(r.ActionsState)
	case "request.created":
		// The Inbox item reads the flags from the frame when it cannot read
		// the request.
		if r.Payment {
			attrs["payment"] = "1"
		}
		if r.Urgent {
			attrs["urgent"] = "1"
		}
	}
	return store.BusEvent{
		Topic: topic, Entity: "request", EntityID: r.ID, Action: action, Revision: int64(r.Revision),
		Attrs: attrs,
	}
}

func (s *Service) Get(ctx context.Context, id string) (Request, error) {
	out, err := s.query(ctx, `WHERE id=?`, id)
	if err != nil {
		return Request{}, err
	}
	if len(out) == 0 {
		return Request{}, fmt.Errorf("%w: %s", ErrNotFound, id)
	}
	return out[0], nil
}

type ListOpts struct {
	Status    Status
	RunID     string
	JobID     string
	Workspace string
	Source    string
	ID        string
	Person    string // only the requests whose inbox item names this person
	After     string // the id cursor: rows older than this id
	Limit     int
}

// List returns requests newest first and the id cursor of the next page.
func (s *Service) List(ctx context.Context, o ListOpts) ([]Request, string, error) {
	limit := o.Limit
	if limit <= 0 || limit > 200 {
		limit = 50
	}
	where := []string{"1=1"}
	var args []any
	for _, f := range []struct{ col, v string }{
		{"status", string(o.Status)}, {"run_id", o.RunID}, {"job_id", o.JobID}, {"workspace_id", o.Workspace},
		{"source", o.Source}, {"id", o.ID},
	} {
		if f.v != "" {
			where = append(where, f.col+"=?")
			args = append(args, f.v)
		}
	}
	if o.Person != "" {
		where = append(where, `id IN (SELECT i.request_id FROM inbox_items i
			JOIN inbox_people p ON p.inbox_id = i.id WHERE LOWER(p.person) = LOWER(?))`)
		args = append(args, o.Person)
	}
	if o.After != "" {
		where = append(where, "id<?")
		args = append(args, o.After)
	}
	args = append(args, limit)
	out, err := s.query(ctx, `WHERE `+strings.Join(where, " AND ")+` ORDER BY id DESC LIMIT ?`, args...)
	if err != nil {
		return nil, "", err
	}
	next := ""
	if len(out) == limit {
		next = out[len(out)-1].ID
	}
	return out, next, nil
}

// Answer closes a pending request with one answer for each form. ifRevision
// 0 skips the revision check. A closed request returns itself with ErrClosed.
func (s *Service) Answer(ctx context.Context, id string, in AnswerIn, ifRevision int) (Request, error) {
	r, err := s.Get(ctx, id)
	if err != nil {
		return Request{}, err
	}
	if !r.Open() {
		return r, ErrClosed
	}
	if ifRevision > 0 && ifRevision != r.Revision {
		return r, ErrConflict
	}
	if err := r.ValidateAnswers(in.Forms); err != nil {
		return Request{}, err
	}
	if r.refusesSubmit(in.Forms) {
		return Request{}, invalid("decision", "answer a secret request in Settings or with PUT /v1/secrets/{name}")
	}
	if r.approvesSend(in) {
		return Request{}, ErrPersonOnly
	}
	if r, err = s.close(ctx, r, StatusAnswered, &Answered{By: in.By, Via: in.Via, At: s.now()}, in.Forms, r.planActions(in.Forms)); err != nil {
		return r, err
	}
	if r.ActionsState == ActionsRunning {
		// The answer is stored. A call that does not start waits for the
		// next start of Trebi, so the person sees no error here.
		if started, err := s.startActions(ctx, r); err != nil {
			s.log.Warn("request actions start", "request_id", r.ID, "run_id", r.RunID, "err", err)
		} else {
			r = started
		}
	}
	s.afterClose(ctx, r)
	return r, nil
}

// approvesSend reports whether in approves a form that sends to people, or
// picks an action that does, and the answer does not come from the person
// on a Trebi screen. The assistant and a mail reply can do neither.
func (r Request) approvesSend(in AnswerIn) bool {
	if in.By != ByAssistant && in.Via != ViaEmail && !strings.HasPrefix(in.By, "email:") {
		return false
	}
	answers := map[int]FormAnswer{}
	for _, a := range in.Forms {
		answers[a.Idx] = a.FormAnswer
	}
	for _, f := range r.Forms {
		a := answers[f.Idx]
		if op := f.Payload.Operation; r.Source == SourceOperation && op != nil && op.Sends && a.Decision == DecisionApprove {
			return true
		}
		if act, ok := f.Payload.action(a.Action); ok && act.Sends {
			return true
		}
	}
	return false
}

// errApprovalGone reports that another call spent the approval form, or
// that its request changed, between the read and the write.
var errApprovalGone = errors.New("approval form is used")

// UseApproval spends one approval of the run for target. It returns true
// once for each approved form of source operation with that target: the
// call that takes it sets used_at on the form and adds 1 to the revision
// of the request, so the UI shows that the approval is gone.
func (s *Service) UseApproval(ctx context.Context, runID, target string) (bool, error) {
	id, idx, err := s.approvalForm(ctx, runID, target)
	if err != nil || id == "" {
		return false, err
	}
	r, err := s.Get(ctx, id)
	if err != nil {
		return false, err
	}
	next := r
	next.Revision, next.UpdatedAt = r.Revision+1, s.now()
	_, err = s.st.AppendEntity(ctx, func(tx *sql.Tx) error {
		res, err := tx.ExecContext(ctx, `UPDATE request_forms SET used_at=? WHERE request_id=? AND idx=? AND used_at IS NULL`,
			fmtTime(next.UpdatedAt), id, idx)
		if err != nil {
			return err
		}
		if n, _ := res.RowsAffected(); n == 0 {
			return errApprovalGone
		}
		res, err = tx.ExecContext(ctx, `UPDATE requests SET updated_at=?, revision=? WHERE id=? AND revision=?`,
			fmtTime(next.UpdatedAt), next.Revision, id, r.Revision)
		if err != nil {
			return err
		}
		if n, _ := res.RowsAffected(); n == 0 {
			return errApprovalGone
		}
		return nil
	}, next.event("request.updated", "updated"))
	if errors.Is(err, errApprovalGone) {
		return false, nil
	}
	if err != nil {
		return false, err
	}
	s.log.Info("request.approval_used", "request_id", id, "run_id", runID, "target", target, "form", idx)
	return true, nil
}

// Dismiss closes a request with no answer. The run does not continue.
func (s *Service) Dismiss(ctx context.Context, id, by string) (Request, error) {
	r, err := s.Get(ctx, id)
	if err != nil {
		return Request{}, err
	}
	if !r.Open() {
		return r, ErrClosed
	}
	if r, err = s.close(ctx, r, StatusDismissed, &Answered{By: by, At: s.now()}, nil, nil); err != nil {
		return r, err
	}
	s.log.Info("request.dismissed", "request_id", r.ID, "by", by)
	s.afterClose(ctx, r)
	return r, nil
}

// Name is the park gate name.
func (s *Service) Name() string { return runs.GateRequest }

// PromptHint is the launch prompt text that tells a run how to ask. It is
// empty when the cloud plan does not grant requests.
func (s *Service) PromptHint(context.Context, runs.LaunchOpts) string {
	if !s.Granted() {
		return ""
	}
	return launchHint
}

// Open reports a pending request (waiting) and a closed one with an answer
// that is not delivered yet (ready). A claimed answer goes to the turn
// in flight, so it is not ready. An answer with a call that is not final
// waits: the run gets that answer, the other answers, and the results in
// one prompt, so none of them is ready before the last call ends.
func (s *Service) Open(ctx context.Context, runID string) (waiting, ready bool, err error) {
	var pending, running, closed int
	err = s.st.DB().QueryRowContext(ctx, `SELECT
  COALESCE(SUM(CASE WHEN status=? THEN 1 ELSE 0 END),0),
  COALESCE(SUM(CASE WHEN status=? AND actions_state=? THEN 1 ELSE 0 END),0),
  COALESCE(SUM(CASE WHEN status IN (?,?) AND delivery_state=? AND actions_state<>? THEN 1 ELSE 0 END),0)
FROM requests WHERE run_id=?`,
		string(StatusPending), string(StatusAnswered), string(ActionsRunning),
		string(StatusAnswered), string(StatusExpired), string(DeliveryNone), string(ActionsRunning), runID).Scan(&pending, &running, &closed)
	return pending > 0 || running > 0, closed > 0 && running == 0, err
}

// RunEnded implements runs.ParkGate. It cancels the open requests of a step
// run: no step can use their answers. The request of another run does not
// change: its answer resumes the session.
func (s *Service) RunEnded(ctx context.Context, runID string, _ runs.Status) {
	open, err := s.query(ctx, `WHERE run_id=? AND runtime=? AND status=?`, runID, runs.RuntimeSteps, string(StatusPending))
	for _, r := range open {
		by := &Answered{By: ViaDaemon, Via: ViaDaemon, At: s.now()}
		cur, cerr := s.close(ctx, r, StatusCancelled, by, nil, nil)
		for errors.Is(cerr, ErrConflict) {
			cur, cerr = s.close(ctx, cur, StatusCancelled, by, nil, nil)
		}
		if cerr != nil && !errors.Is(cerr, ErrClosed) {
			err = cerr
		}
	}
	if err != nil {
		s.log.Warn("cancel requests", "run_id", runID, "err", err)
	}
}

// SettleAction writes the outcome of one call of a closed request on its
// result and, when each call of the request is final, wakes the run. A
// result that is already final takes the new status: a person can retry a
// failed row in the outbox. output is the output of a call that is done; an
// empty output keeps the stored one. failure is the error text of a call
// that failed or was canceled; an empty text gets a default.
func (s *Service) SettleAction(ctx context.Context, ref ActionRef, outboxID string, st ResultStatus, output json.RawMessage, failure string) error {
	if failure == "" {
		failure = failureText(st)
	}
	now := s.now()
	err := s.st.WithBusTx(ctx, func(tx *sql.Tx) error {
		r, err := s.inTx(ctx, tx, ref.Request)
		if err != nil {
			return err
		}
		i := slices.IndexFunc(r.Forms, func(f Form) bool { return f.Idx == ref.Form })
		if i < 0 {
			return fmt.Errorf("%w: form %d", ErrNotFound, ref.Form)
		}
		j := resultIndex(r.Forms[i].Results, outboxID, ref)
		if j < 0 {
			return fmt.Errorf("%w: form %d has no result for %s %s", ErrNotFound, ref.Form, ref.Option, ref.Action)
		}
		res := &r.Forms[i].Results[j]
		res.Status, res.At, res.Error = st, &now, failure
		if st != ResultDone || len(output) > 0 {
			res.Output = output
		}
		r.UpdatedAt, r.Revision = now, r.Revision+1
		if err := r.Forms[i].storeResults(ctx, tx, r.ID); err != nil {
			return err
		}
		return r.commitResults(ctx, tx)
	})
	if err != nil {
		return err
	}
	return s.finishActions(ctx, ref.Request)
}

// approvalForm is the first approved and unused form of the run for target,
// in request and idx order. id is "" when the run has none.
func (s *Service) approvalForm(ctx context.Context, runID, target string) (id string, idx int, err error) {
	rows, err := s.st.DB().QueryContext(ctx, `SELECT rf.request_id, rf.idx, rf.answer_json
		FROM request_forms rf JOIN requests r ON r.id = rf.request_id
		WHERE r.run_id=? AND r.source=? AND r.status=? AND rf.target=? AND rf.used_at IS NULL
		ORDER BY rf.request_id, rf.idx`, runID, SourceOperation, string(StatusAnswered), target)
	if err != nil {
		return "", 0, err
	}
	defer rows.Close()
	for rows.Next() {
		var rid, answer string
		var n int
		if err := rows.Scan(&rid, &n, &answer); err != nil {
			return "", 0, err
		}
		var a FormAnswer
		if json.Unmarshal([]byte(answer), &a) == nil && a.Decision == DecisionApprove {
			return rid, n, nil
		}
	}
	return "", 0, rows.Err()
}

func (s *Service) create(ctx context.Context, runID string, o CreateOpts) (Request, error) {
	run, err := s.runs.Get(ctx, runID)
	if err != nil {
		return Request{}, fmt.Errorf("run %s: %w", runID, err)
	}
	switch {
	case run.Runtime == runs.RuntimeSteps && o.id == "":
		return Request{}, ErrStepRun
	case !s.Granted():
		return Request{}, ErrPlan
	case len(o.Forms) == 0:
		return Request{}, invalid("forms", "needs at least one form")
	case o.ExpiresIn < 0:
		return Request{}, invalid("expires_in", "must not be negative")
	}
	for attempt := 1; ; attempt++ {
		r, err := s.createOnce(ctx, run, o)
		if errors.Is(err, errOpenChanged) && attempt < 3 {
			continue
		}
		return r, err
	}
}

// errOpenChanged reports that the open request of the run changed between
// the read and the write.
var errOpenChanged = errors.New("open request changed")

// createOnce adds the forms of o to the open request of the run and source,
// or opens a new request with them.
func (s *Service) createOnce(ctx context.Context, run *runs.Run, o CreateOpts) (Request, error) {
	now := s.now()
	r, joined, err := s.openOrNew(ctx, run, o, now)
	if err != nil {
		return Request{}, err
	}
	first := len(r.Forms)
	for i, fo := range o.Forms {
		r.Forms = append(r.Forms, Form{
			Idx: first + i, Type: fo.Type, Title: strings.TrimSpace(fo.Title), Summary: fo.Summary,
			Target: fo.Target, Payload: fo.Payload, Allow: fo.Allow,
		})
	}
	if err := r.Validate(); err != nil {
		return Request{}, err
	}
	added := r.Forms[first:]
	if err := s.checkActions(ctx, run, added); err != nil {
		return Request{}, err
	}
	if err := s.snapshotReports(ctx, r, added, o.Forms); err != nil {
		return Request{}, err
	}
	topic, action := "request.created", "created"
	if joined {
		topic, action = "request.updated", "updated"
	}
	_, err = s.st.AppendEntity(ctx, func(tx *sql.Tx) error {
		return r.write(ctx, tx, added, o.joins(), joined)
	}, r.event(topic, action))
	if err != nil {
		s.removeReports(r.ID, added)
		return Request{}, err
	}
	s.runEvent(ctx, r)
	return r, nil
}

// runEvent records the state of r in the run feed, so the session shows it.
func (s *Service) runEvent(ctx context.Context, r Request) {
	s.runs.AddEvent(ctx, r.RunID, runs.EventRequest, "trebi", agentcli.TurnRequest{
		ID: r.ID, Status: string(r.Status), Title: r.Title, Forms: len(r.Forms),
	})
}

// checkActions checks each call that the forms bind: the runner fills the
// fields that Trebi sets, and the error text goes on the path of the call.
// A form with actions needs a runner. It changes the forms in place.
func (s *Service) checkActions(ctx context.Context, run *runs.Run, forms []Form) error {
	ar := ActionRun{RunID: run.ID, WorkspaceID: run.Workspace, JobName: run.JobName, Kind: run.Kind}
	for i := range forms {
		f := &forms[i]
		if len(f.Payload.Actions) == 0 {
			continue
		}
		bad := func(field, format string, args ...any) error {
			return invalid(fmt.Sprintf("forms[%d].%s", f.Idx, field), format, args...)
		}
		if s.actions == nil {
			return bad("actions", "are not available on this machine")
		}
		p := &f.Payload
		sends := map[int]bool{}
		for _, bc := range p.calls() {
			c, err := s.actions.CheckCall(ctx, ar, bc.call.bare())
			if err != nil {
				return bad(bc.path, "%s", err)
			}
			p.setCall(bc, c)
			sends[bc.action] = sends[bc.action] || c.Sends
		}
		for j := range p.Actions {
			p.Actions[j].Sends = sends[j]
		}
	}
	return nil
}

// openOrNew returns the open request of the run and source with a bumped
// revision, or a new request.
func (s *Service) openOrNew(ctx context.Context, run *runs.Run, o CreateOpts, now time.Time) (Request, bool, error) {
	var open []Request
	var err error
	if o.joins() {
		if open, err = s.query(ctx, `WHERE run_id=? AND source=? AND status=?`, run.ID, o.Source, string(StatusPending)); err != nil {
			return Request{}, false, err
		}
	}
	if len(open) > 0 {
		r := open[0]
		r.UpdatedAt = now
		r.Revision++
		return r, true, nil
	}
	exp := o.ExpiresIn
	if exp == 0 {
		exp = s.opts.ExpireAfter
	}
	at := now.Add(exp)
	r := Request{
		ID: cmp.Or(o.id, ulid.Make().String()), RunID: run.ID, WorkspaceID: run.Workspace, JobID: run.JobID, JobName: run.JobName,
		Kind: run.Kind, SessionID: run.SessionID, Harness: run.Harness, Runtime: run.Runtime,
		WorkingDir: run.WorkingDir, ConversationKey: run.ConversationKey, ConversationID: run.ConversationID,
		Title: strings.TrimSpace(o.Title), Summary: o.Summary, Turn: run.TurnCount,
		Status: StatusPending, DeliveryState: DeliveryNone, ExpiresAt: &at,
		Payment: o.Payment, Urgent: o.Urgent, Source: o.Source, HopID: o.HopID, TraceID: o.TraceID,
		CreatedAt: now, UpdatedAt: now, Revision: 1,
	}
	if r.Title == "" {
		r.Title = strings.TrimSpace(o.Forms[0].Title)
	}
	return r, false, nil
}

// snapshotReports copies the report of each added form. On error it removes
// the copies that it made.
func (s *Service) snapshotReports(ctx context.Context, r Request, added []Form, opts []FormOpts) error {
	for i, fo := range opts {
		if fo.Report == "" {
			continue
		}
		var err error
		if added[i].ReportKind, added[i].ReportSHA256, err = s.reports.Snapshot(ctx, r.ID, added[i].Idx, r.WorkingDir, fo.Report); err != nil {
			s.removeReports(r.ID, added)
			return err
		}
	}
	return nil
}

func (s *Service) removeReports(id string, forms []Form) {
	for _, f := range forms {
		if f.ReportKind != "" {
			_ = s.reports.RemoveForm(id, f.Idx) // best effort; the row is not there
		}
	}
}

// write stores r and its added forms. joins says that r can join an open
// request, and joined that it does. It returns errOpenChanged when the open
// request of the run changed after the read.
func (r Request) write(ctx context.Context, tx *sql.Tx, added []Form, joins, joined bool) error {
	var cur string
	err := tx.QueryRowContext(ctx, `SELECT id FROM requests WHERE run_id=? AND source=? AND status=?`,
		r.RunID, r.Source, string(StatusPending)).Scan(&cur)
	if err != nil && !errors.Is(err, sql.ErrNoRows) {
		return err
	}
	if joins && ((joined && cur != r.ID) || (!joined && cur != "")) {
		return errOpenChanged
	}
	if joined {
		res, err := tx.ExecContext(ctx, `UPDATE requests SET updated_at=?, revision=? WHERE id=? AND revision=?`,
			fmtTime(r.UpdatedAt), r.Revision, r.ID, r.Revision-1)
		if err != nil {
			return err
		}
		if n, _ := res.RowsAffected(); n == 0 {
			return errOpenChanged
		}
	} else if err := r.insert(ctx, tx); err != nil {
		return err
	}
	for _, f := range added {
		if err := f.insert(ctx, tx, r.ID); err != nil {
			return err
		}
	}
	return nil
}

func (r Request) insert(ctx context.Context, tx *sql.Tx) error {
	_, err := tx.ExecContext(ctx, `INSERT INTO requests (id, run_id, workspace_id, job_id, kind,
  session_id, harness, runtime, working_dir, conversation_key, conversation_id, title, summary, turn,
  status, expires_at, delivery_state, source, hop_id, trace_id, created_at, updated_at, revision, payment, urgent)
VALUES (?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?)`,
		r.ID, r.RunID, r.WorkspaceID, r.JobID, r.Kind, r.SessionID, r.Harness, r.Runtime,
		r.WorkingDir, r.ConversationKey, r.ConversationID, r.Title, r.Summary, r.Turn,
		string(r.Status), fmtTime(*r.ExpiresAt), string(r.DeliveryState),
		r.Source, r.HopID, r.TraceID, fmtTime(r.CreatedAt), fmtTime(r.UpdatedAt), r.Revision, r.Payment, r.Urgent)
	return err
}

func (f Form) insert(ctx context.Context, tx *sql.Tx, requestID string) error {
	payload, _ := json.Marshal(f.Payload) // plain value types always encode
	allow, _ := json.Marshal(f.Allow)
	_, err := tx.ExecContext(ctx, `INSERT INTO request_forms (request_id, idx, type, title, summary, target,
  payload_json, allow_json, report_kind, report_sha256) VALUES (?,?,?,?,?,?,?,?,?,?)`,
		requestID, f.Idx, string(f.Type), f.Title, f.Summary, f.Target, string(payload), string(allow),
		f.ReportKind, f.ReportSHA256)
	return err
}

// store writes the answer and the results of a form that changed on close.
func (f Form) store(ctx context.Context, tx *sql.Tx, requestID string) error {
	if f.Answer != nil {
		b, _ := json.Marshal(f.Answer) // plain value types always encode
		if _, err := tx.ExecContext(ctx, `UPDATE request_forms SET answer_json=? WHERE request_id=? AND idx=?`,
			string(b), requestID, f.Idx); err != nil {
			return err
		}
	}
	return f.storeResults(ctx, tx, requestID)
}

// storeResults writes the results of a form that has some.
func (f Form) storeResults(ctx context.Context, tx *sql.Tx, requestID string) error {
	if len(f.Results) == 0 {
		return nil
	}
	b, _ := json.Marshal(f.Results) // plain value types always encode
	_, err := tx.ExecContext(ctx, `UPDATE request_forms SET results_json=? WHERE request_id=? AND idx=?`,
		string(b), requestID, f.Idx)
	return err
}

// commitResults writes the time and the revision of a change of the results
// of r, and appends the frame of the results, in the transaction of the change.
func (r Request) commitResults(ctx context.Context, tx *sql.Tx) error {
	if _, err := tx.ExecContext(ctx, `UPDATE requests SET updated_at=?, revision=? WHERE id=?`,
		fmtTime(r.UpdatedAt), r.Revision, r.ID); err != nil {
		return err
	}
	_, err := store.AppendInTx(tx, r.event("request.results", "updated"))
	return err
}

// plannedCalls lists the calls of the results in state planned as the calls
// to queue, with their final text. A review takes the text of an edit, else
// the draft of the form. A choose takes the edit of the option, else the
// draft of the option. request names the request in the reference of each
// call.
func (f Form) plannedCalls(request string) []QueuedCall {
	a, p := f.Answer, f.Payload
	if a == nil {
		return nil
	}
	var out []QueuedCall
	for _, res := range f.Results {
		if res.Status != ResultPlanned {
			continue
		}
		var draft *Draft
		var call *Call
		if f.Type == TypeChoose {
			o, _ := p.option(res.Option)
			draft = o.Draft
			if c, ok := o.Calls[res.Action]; ok {
				call = &c
			}
		} else if act, ok := p.action(res.Action); ok {
			draft, call = p.Draft, act.Call
		}
		if draft == nil || call == nil {
			continue
		}
		qc := QueuedCall{Ref: ActionRef{Request: request, Form: f.Idx, Option: res.Option, Action: res.Action}, Call: *call, Text: draft.Text, Format: draft.Format}
		switch {
		case f.Type == TypeChoose:
			if edit, ok := a.Edits[res.Option]; ok {
				qc.Text = edit
			}
		case a.Decision == DecisionEdit:
			qc.Text = a.Text
		}
		out = append(out, qc)
	}
	return out
}

// resultsFinal reports whether each call of the answer ended.
func (r Request) resultsFinal() bool {
	for _, f := range r.Forms {
		for _, res := range f.Results {
			if !res.Status.Final() {
				return false
			}
		}
	}
	return true
}

// resultIndex is the position of the result of one call. A result that has
// the outbox row outboxID comes first; else the option and the action name
// the result.
func resultIndex(results []ActionResult, outboxID string, ref ActionRef) int {
	if outboxID != "" {
		if i := slices.IndexFunc(results, func(res ActionResult) bool { return res.OutboxID == outboxID }); i >= 0 {
			return i
		}
	}
	return slices.IndexFunc(results, func(res ActionResult) bool { return res.Option == ref.Option && res.Action == ref.Action })
}

// failureText is the error of a result that ended with no error text.
func failureText(st ResultStatus) string {
	switch st {
	case ResultFailed:
		return "the call failed; the outbox row has the error"
	case ResultCanceled:
		return "a person canceled the call in the outbox"
	}
	return ""
}

func (s *Service) query(ctx context.Context, tail string, args ...any) ([]Request, error) {
	rows, err := s.st.DB().QueryContext(ctx, `SELECT `+requestColumns+` FROM requests `+tail, args...)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := []Request{}
	for rows.Next() {
		r, err := scanRequest(rows)
		if err != nil {
			return nil, err
		}
		out = append(out, r)
	}
	if err := rows.Err(); err != nil {
		return nil, err
	}
	return out, s.loadForms(ctx, out)
}

// loadForms fills the forms of rs with one query.
func (s *Service) loadForms(ctx context.Context, rs []Request) error {
	return s.formsOf(ctx, s.st.DB(), rs)
}

// querier runs a query on the store or inside one transaction.
type querier interface {
	QueryContext(ctx context.Context, query string, args ...any) (*sql.Rows, error)
}

// inTx reads the request id with its forms through q. Use it with a
// transaction to read and change the results with no other write between.
func (s *Service) inTx(ctx context.Context, q querier, id string) (Request, error) {
	rows, err := q.QueryContext(ctx, `SELECT `+requestColumns+` FROM requests WHERE id=?`, id)
	if err != nil {
		return Request{}, err
	}
	defer func() { _ = rows.Close() }()
	if !rows.Next() {
		if err := rows.Err(); err != nil {
			return Request{}, err
		}
		return Request{}, fmt.Errorf("%w: %s", ErrNotFound, id)
	}
	r, err := scanRequest(rows)
	if err != nil {
		return Request{}, err
	}
	if err := rows.Close(); err != nil {
		return Request{}, err
	}
	rs := []Request{r}
	if err := s.formsOf(ctx, q, rs); err != nil {
		return Request{}, err
	}
	return rs[0], nil
}

// formsOf fills the forms of rs with one query through q.
func (s *Service) formsOf(ctx context.Context, q querier, rs []Request) error {
	if len(rs) == 0 {
		return nil
	}
	at := make(map[string]int, len(rs))
	args := make([]any, len(rs))
	for i, r := range rs {
		at[r.ID] = i
		args[i] = r.ID
	}
	rows, err := q.QueryContext(ctx, `SELECT `+formColumns+` FROM request_forms WHERE request_id IN (?`+
		strings.Repeat(",?", len(rs)-1)+`) ORDER BY request_id, idx`, args...)
	if err != nil {
		return err
	}
	defer rows.Close()
	for rows.Next() {
		id, f, err := scanForm(rows)
		if err != nil {
			return err
		}
		i := at[id]
		rs[i].Forms = append(rs[i].Forms, f)
	}
	return rows.Err()
}

// close moves a pending request to status with one compare-and-set. It
// writes the form answers and the planned results in the same transaction.
// A planned call puts the actions of the request in state running.
func (s *Service) close(ctx context.Context, r Request, status Status, by *Answered, answers []FormAnswerIn, plan map[int][]ActionResult) (Request, error) {
	now := s.now()
	next := r
	next.Status, next.Answered, next.UpdatedAt, next.Revision = status, by, now, r.Revision+1
	next.Forms = slices.Clone(r.Forms)
	byIdx := map[int]FormAnswer{}
	for _, a := range answers {
		byIdx[a.Idx] = a.FormAnswer
	}
	for i := range next.Forms {
		if a, ok := byIdx[next.Forms[i].Idx]; ok {
			next.Forms[i].Answer = &a
		}
		if next.Forms[i].Results = plan[next.Forms[i].Idx]; len(next.Forms[i].Results) > 0 {
			next.ActionsState = ActionsRunning
		}
	}
	var byArg, viaArg any
	if by != nil {
		byArg, viaArg = by.By, by.Via
	}
	action := strings.TrimPrefix(topicFor(status), "request.")
	err := s.st.WithBusTx(ctx, func(tx *sql.Tx) error {
		res, err := tx.ExecContext(ctx, `UPDATE requests SET status=?, answered_by=?, answered_via=?, answered_at=?,
  updated_at=?, revision=revision+1, actions_state=? WHERE id=? AND status=? AND revision=?`,
			string(status), byArg, viaArg, fmtTime(now), fmtTime(now), string(next.ActionsState),
			r.ID, string(StatusPending), r.Revision)
		if err != nil {
			return err
		}
		if n, _ := res.RowsAffected(); n == 0 {
			return ErrClosed
		}
		for _, f := range next.Forms {
			if err := f.store(ctx, tx, r.ID); err != nil {
				return err
			}
		}
		if _, err := store.AppendInTx(tx, next.event(topicFor(status), action)); err != nil {
			return err
		}
		if next.ActionsState != ActionsRunning {
			return nil
		}
		_, err = store.AppendInTx(tx, next.event("request.results", "updated"))
		return err
	})
	if errors.Is(err, ErrClosed) {
		return s.closeLost(ctx, r.ID)
	}
	if err != nil {
		return Request{}, err
	}
	s.runEvent(ctx, next)
	return next, nil
}

// closeLost returns the request after its close lost a race with another
// close: ErrConflict when the request is still open, else ErrClosed.
func (s *Service) closeLost(ctx context.Context, id string) (Request, error) {
	cur, err := s.Get(ctx, id)
	if err != nil {
		return Request{}, err
	}
	if cur.Open() {
		return cur, ErrConflict
	}
	return cur, ErrClosed
}

// startActions gives the planned calls of a closed request to the runner,
// with their final text and the pace of their action. Each result gets its
// outbox row, or the error that refused the call. It returns the request
// after the start.
func (s *Service) startActions(ctx context.Context, r Request) (Request, error) {
	if s.actions == nil {
		return r, nil
	}
	run := ActionRun{RunID: r.RunID, WorkspaceID: r.WorkspaceID, JobName: r.JobName, Kind: r.Kind}
	starts := map[int][]CallStart{} // by form
	for _, f := range r.Forms {
		calls := f.plannedCalls(r.ID)
		// The calls of one action go to the runner together: they make one batch.
		for i := 0; i < len(calls); {
			j := i
			for j < len(calls) && calls[j].Ref.Action == calls[i].Ref.Action {
				j++
			}
			starts[f.Idx] = append(starts[f.Idx], s.startAction(ctx, run, f.Payload, calls[i:j])...)
			i = j
		}
	}
	if len(starts) > 0 {
		if err := s.storeStarts(ctx, r.ID, starts); err != nil {
			return r, err
		}
	}
	if err := s.finishActions(ctx, r.ID); err != nil {
		return r, err
	}
	return s.Get(ctx, r.ID)
}

// startAction gives the planned calls of one action of a form to the runner
// with the pace of the action. The window of the pace takes the time zone of
// the user. A pace that does not parse refuses the calls, so the person sees
// the reason and no call goes out without its pace.
func (s *Service) startAction(ctx context.Context, run ActionRun, p Payload, calls []QueuedCall) []CallStart {
	var pace *outbox.Pace
	if a, ok := p.action(calls[0].Ref.Action); ok && a.Pace != nil {
		var zone string
		if s.tz != nil {
			zone = s.tz()
		}
		parsed, err := a.Pace.Parse(zone)
		if err != nil {
			err = fmt.Errorf("the pace of action %s: %w", a.ID, err)
			out := make([]CallStart, len(calls))
			for i, qc := range calls {
				out[i] = CallStart{Ref: qc.Ref, Err: err}
			}
			return out
		}
		pace = &parsed
	}
	return s.actions.StartCalls(ctx, run, calls, pace)
}

// storeStarts writes the outcome of the starts on the planned results of
// the request id. The read and the write run in one transaction, so two
// starts, or a start and a settle, that race lose no result.
func (s *Service) storeStarts(ctx context.Context, id string, starts map[int][]CallStart) error {
	now := s.now()
	return s.st.WithBusTx(ctx, func(tx *sql.Tx) error {
		cur, err := s.inTx(ctx, tx, id)
		if err != nil {
			return err
		}
		changed := false
		for i := range cur.Forms {
			if !cur.Forms[i].applyStarts(starts[cur.Forms[i].Idx], now) {
				continue
			}
			if err := cur.Forms[i].storeResults(ctx, tx, cur.ID); err != nil {
				return err
			}
			changed = true
		}
		if !changed {
			return nil
		}
		cur.UpdatedAt, cur.Revision = now, cur.Revision+1
		return cur.commitResults(ctx, tx)
	})
}

// applyStarts sets the outcome of each start on its planned result. It
// reports whether a result changed.
func (f *Form) applyStarts(starts []CallStart, now time.Time) bool {
	changed := false
	for _, st := range starts {
		j := resultIndex(f.Results, "", st.Ref)
		if j < 0 || f.Results[j].Status != ResultPlanned {
			continue
		}
		res := &f.Results[j]
		if st.Err != nil {
			res.Status, res.Error, res.At = ResultRefused, st.Err.Error(), &now
		} else {
			res.Status, res.OutboxID, res.Batch = ResultQueued, st.OutboxID, st.Batch
		}
		changed = true
	}
	return changed
}

// finishActions ends the actions of a request when each of its results is
// final: the state becomes done, and the run gets one prompt with the
// answer and the results. A request that is done wakes its run once.
func (s *Service) finishActions(ctx context.Context, id string) error {
	var runID string
	done := false
	err := s.st.WithBusTx(ctx, func(tx *sql.Tx) error {
		r, err := s.inTx(ctx, tx, id)
		if err != nil {
			return err
		}
		if r.ActionsState != ActionsRunning || !r.resultsFinal() {
			return nil
		}
		runID = r.RunID
		r.ActionsState, r.UpdatedAt, r.Revision = ActionsDone, s.now(), r.Revision+1
		if _, err := tx.ExecContext(ctx, `UPDATE requests SET actions_state=?, updated_at=?, revision=? WHERE id=?`,
			string(ActionsDone), fmtTime(r.UpdatedAt), r.Revision, r.ID); err != nil {
			return err
		}
		done = true
		_, err = store.AppendInTx(tx, r.event("request.results", "updated"))
		return err
	})
	if err != nil || !done {
		return err
	}
	if _, err := s.runs.Deliver(ctx, runID); err != nil {
		s.log.Warn("request deliver", "run_id", runID, "err", err)
	}
	return nil
}

func topicFor(st Status) string {
	switch st {
	case StatusAnswered:
		return "request.answered"
	case StatusExpired:
		return "request.expired"
	case StatusDismissed:
		return "request.dismissed"
	case StatusCancelled:
		return "request.cancelled"
	}
	return "request.created"
}

// decides reports whether the decider of the source gets r. A chain request
// reaches it when it is answered or expired. A secret request reaches it on
// any close, because a dismiss must remove the pending value.
func (s *Service) decides(r Request) bool {
	if r.Source == SourceSecret {
		return true
	}
	return r.Status == StatusAnswered || r.Status == StatusExpired
}

// afterClose delivers what the run can get now. A dismiss that leaves the
// run with nothing to wait for completes the parked run.
func (s *Service) afterClose(ctx context.Context, r Request) {
	if d := s.deciders[r.Source]; d != nil && s.decides(r) {
		if err := d.RequestDecided(ctx, r); err != nil {
			s.log.Warn("request decided", "source", r.Source, "request_id", r.ID, "err", err)
		}
	}
	if _, err := s.runs.Deliver(ctx, r.RunID); err != nil {
		s.log.Warn("request deliver", "run_id", r.RunID, "err", err)
	}
	if r.Status != StatusDismissed {
		return
	}
	if err := s.runs.Unpark(ctx, r.RunID, runs.EndRequestDismissed); err != nil && !errors.Is(err, runs.ErrNotParked) {
		s.log.Warn("unpark", "run_id", r.RunID, "err", err)
	}
}
