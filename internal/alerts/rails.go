package alerts

import (
	"cmp"
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/oklog/ulid/v2"
	"github.com/trebi-ai/trebi/internal/audience"
	"github.com/trebi-ai/trebi/internal/email"
	"github.com/trebi-ai/trebi/internal/notify"
	"github.com/trebi-ai/trebi/internal/outbox"
	"github.com/trebi-ai/trebi/internal/store"
)

// Signals says what an item is about. The urgent rules of a person read
// them: a payment or an order, a deadline, a message to a new person, and
// a mark of the agent.
type Signals struct {
	Payment     bool       `json:"payment,omitempty"`
	DeadlineAt  *time.Time `json:"deadline_at,omitempty"`
	NewPerson   bool       `json:"new_person,omitempty"`
	AgentUrgent bool       `json:"agent_urgent,omitempty"`
	// From names the people of the chat that sent the news. Empty is news of
	// a job with no chat.
	From []string `json:"from,omitempty"`
}

// railStart is the row of one person when an item starts, or after a step:
// the state, the step that waits, and the time of that step. A nil next
// means that no step waits.
type railStart struct {
	state string
	step  int
	next  *time.Time
}

// railRow is one row of the people of an item that the sweep reads.
type railRow struct {
	inboxID, ws, person, state string
	step                       int
	next                       time.Time // zero is a row that waits for nothing
}

// railBook reads the people and the devices of the workspaces for one sweep
// or one insert. It reads each workspace and each person once.
type railBook struct {
	svc     *Service
	people  map[string][]audience.Person
	persons map[string]audience.Person
	devices map[string][]PersonDevice
}

// The states of the row of one person on an Inbox item. open waits for the
// next step of the order of the person, seen stops the order, daily waits
// for the digest, and done is the end.
const (
	RailOpen  = "open"
	RailSeen  = "seen"
	RailDaily = "daily"
	RailDone  = "done"
)

const (
	// urgentWindow is how far ahead a deadline makes an item urgent.
	urgentWindow = 2 * time.Hour
	// railTime has a fixed width, so the text order of the step times is
	// the time order.
	railTime = "2006-01-02T15:04:05.000000000Z"
	// railSweepLimit is the most rows that one sweep reads.
	railSweepLimit = 500
	// maxRailSteps is the most steps that one sweep sends for a person, as
	// the order has at most this many steps.
	maxRailSteps = 8

	// ViaMachine names where an admin at the UI or the CLI of this machine
	// saw an item.
	ViaMachine = "machine"
)

// errNoStep says that a step of the order cannot reach the person on this
// machine. The next step runs at once.
var errNoStep = errors.New("the step cannot reach the person")

// errNoPush is a test push that does not go out: this machine has no cloud
// link, or the plan has no grant for remote access.
var errNoPush = fmt.Errorf("%w: no push without Trebi Cloud", errNoStep)

// Urgent says whether an item is urgent for a person with rules. A blocker
// or a critical item is always urgent. Each other rule reads one signal of
// the item: a payment or an order, a deadline in less than two hours, a
// message to a new person, and a mark of the agent.
func Urgent(rules notify.UrgentRules, it InboxItem, now time.Time) bool {
	if spec, ok := Lookup(Kind(it.AlertKind)); ok && (spec.Severity == SeverityBlocker || spec.Severity == SeverityCritical) {
		return true
	}
	switch {
	case rules.Payment && it.Signals.Payment,
		rules.Deadline && it.Signals.DeadlineAt != nil && it.Signals.DeadlineAt.Sub(now) < urgentWindow,
		rules.NewPerson && it.Signals.NewPerson,
		rules.AgentSays && it.Signals.AgentUrgent:
		return true
	}
	return false
}

// MarkSeen sets the row of one person of an item to seen: the order of that
// person stops. via names where the person saw the item.
func (s *Service) MarkSeen(ctx context.Context, itemID, person, via string) error {
	return s.MarkSeenAll(ctx, []string{itemID}, person, via)
}

// MarkSeenAll is MarkSeen for many items: one write and one inbox.updated
// frame.
func (s *Service) MarkSeenAll(ctx context.Context, itemIDs []string, person, via string) error {
	return s.markSeen(ctx, itemIDs, []string{person}, via)
}

// MarkSeenByAdmins sets the rows of the admin persons of an item to seen.
// A person at the UI or the CLI of the machine is an admin.
func (s *Service) MarkSeenByAdmins(ctx context.Context, itemID, via string) error {
	return s.MarkSeenByAdminsAll(ctx, []string{itemID}, via)
}

// MarkSeenByAdminsAll is MarkSeenByAdmins for many items: one write and
// one inbox.updated frame.
func (s *Service) MarkSeenByAdminsAll(ctx context.Context, itemIDs []string, via string) error {
	if len(itemIDs) == 0 {
		return nil
	}
	admins, err := s.adminNames(ctx, itemIDs)
	if err != nil {
		return err
	}
	return s.markSeen(ctx, itemIDs, admins, via)
}

func (s Signals) empty() bool {
	return !s.Payment && s.DeadlineAt == nil && !s.NewPerson && !s.AgentUrgent && len(s.From) == 0
}

// direct reports news from a chat that the person is not in.
func (s Signals) direct(person string) bool {
	return len(s.From) > 0 && !slices.ContainsFunc(s.From, func(name string) bool { return strings.EqualFold(name, person) })
}

// text is the stored JSON. An empty value is {}.
func (s Signals) text() string {
	if s.empty() {
		return "{}"
	}
	b, _ := json.Marshal(s) // plain value types always encode
	return string(b)
}

// parseSignals reads the stored JSON. A bad value is no signal.
func parseSignals(raw string) Signals {
	var s Signals
	if raw == "" || raw == "{}" {
		return s
	}
	if err := json.Unmarshal([]byte(raw), &s); err != nil {
		return Signals{}
	}
	if s.DeadlineAt != nil && s.DeadlineAt.IsZero() {
		s.DeadlineAt = nil
	}
	return s
}

// sweepRails moves each open item down the order of its people. A row whose
// step is due sends the step, then takes the next step and its time. In the
// quiet hours of the person, an urgent item goes at once. Another item shows
// on the devices with no sound, and its next steps wait for the end of the
// quiet hours.
func (s *Service) sweepRails(ctx context.Context, now time.Time) error {
	if s.skipNotify() {
		return nil
	}
	due, err := s.dueRails(ctx, now, "")
	if err != nil {
		return fmt.Errorf("rail rows: %w", err)
	}
	book, items := s.railBook(), map[string]*InboxItem{}
	for _, r := range due {
		s.sweepPerson(ctx, book, items, r, now)
	}
	return nil
}

// sweepPerson sends the due steps of one person on one item. A step that
// cannot reach the person hands over to the next step at once, in the same
// sweep; the most steps of an order bound the loop. The sweep and Notify can
// see the same row: one of them runs it, and the other one goes on.
func (s *Service) sweepPerson(ctx context.Context, b *railBook, items map[string]*InboxItem, r railRow, now time.Time) {
	key := r.inboxID + "/" + r.person
	s.mu.Lock()
	busy := s.stepping[key]
	s.stepping[key] = true
	s.mu.Unlock()
	if busy {
		return
	}
	defer func() {
		s.mu.Lock()
		delete(s.stepping, key)
		s.mu.Unlock()
	}()
	// The step can be done since the list was read.
	due, err := s.dueRails(ctx, now, r.inboxID)
	if err != nil {
		s.log.Warn("rail row", "id", r.inboxID, "person", r.person, "error", err)
		return
	}
	i := slices.IndexFunc(due, func(d railRow) bool { return d.person == r.person })
	if i < 0 {
		return
	}
	r = due[i]
	for range maxRailSteps {
		again, err := s.sweepRail(ctx, b, items, r, now)
		if err != nil {
			s.log.Warn("rail step", "id", r.inboxID, "person", r.person, "step", r.step, "error", err)
			return
		}
		if !again {
			return
		}
		r.step++
	}
}

// dueRails lists the open rows whose step is due, oldest first. An empty
// item is each item.
func (s *Service) dueRails(ctx context.Context, now time.Time, item string) ([]railRow, error) {
	return s.railRows(ctx, `p.state = ? AND p.next_at IS NOT NULL AND p.next_at <= ? AND i.done_at IS NULL AND (? = '' OR p.inbox_id = ?)`,
		RailOpen, now.UTC().Format(railTime), item, item)
}

func (s *Service) railRows(ctx context.Context, where string, args ...any) ([]railRow, error) {
	rows, err := s.st.DB().QueryContext(ctx, `SELECT p.inbox_id, p.workspace_id, p.person, p.state, p.step, COALESCE(p.next_at,'')
		FROM inbox_people p JOIN inbox_items i ON i.id = p.inbox_id
		WHERE `+where+` ORDER BY p.next_at, p.inbox_id, p.person LIMIT ?`, append(args, railSweepLimit)...)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []railRow
	for rows.Next() {
		var r railRow
		var next string
		if err := rows.Scan(&r.inboxID, &r.ws, &r.person, &r.state, &r.step, &next); err != nil {
			return nil, err
		}
		if next != "" {
			r.next = parseTime(next)
		}
		out = append(out, r)
	}
	return out, rows.Err()
}

// sweepRail sends the due step of one row and moves the row to the next
// step. again is true when the next step is due now. A row whose order no
// longer has its step is done.
func (s *Service) sweepRail(ctx context.Context, b *railBook, items map[string]*InboxItem, r railRow, now time.Time) (again bool, err error) {
	it := items[r.inboxID]
	if it == nil {
		got, err := s.railItem(ctx, r.inboxID)
		if err != nil || got == nil {
			return false, err
		}
		it, items[r.inboxID] = got, got
	}
	rail := b.rail(ctx, r.ws, r.person).For(it.AlertKind, it.Signals.AgentUrgent, it.Signals.direct(r.person))
	st, ok := rail.StepFor(r.step)
	if !ok {
		return false, s.updateRail(ctx, r, railStart{state: RailDone}, RailOpen)
	}
	opts := raiseOptsFromItem(*it)
	inboxOnly, stop := railLevel(s.level(ctx, opts).Level, st.Via)
	if stop {
		return false, s.updateRail(ctx, r, railStart{state: RailDone}, RailOpen)
	}
	if st.Daily {
		next := rail.NextDigest(now)
		return false, s.updateRail(ctx, r, railStart{state: RailDaily, step: r.step, next: &next}, RailOpen)
	}
	if quiet, end := rail.Quiet.Window(now); quiet && st.Via != notify.ViaApp && !Urgent(rail.UrgentOn(), *it, now) {
		return false, s.updateRail(ctx, r, railStart{state: RailOpen, step: r.step, next: &end}, RailOpen)
	}
	err = s.sendRailStep(ctx, b, *it, r.person, st, r.step, b.silent(ctx, *it, r.person, now))
	if err != nil && !errors.Is(err, errNoStep) {
		s.log.Warn("rail send", "id", it.ID, "person", r.person, "via", st.Via, "error", err)
	}
	s.appendDelivered(ctx, opts, it.ID, st.Via, r.step, stepStatus(st, err), "", errText(err), map[string]string{"person": r.person})
	if inboxOnly {
		return false, s.updateRail(ctx, r, railStart{state: RailDone, step: r.step + 1}, RailOpen)
	}
	return errors.Is(err, errNoStep) && rail.StepAfter(r.step), s.advanceRail(ctx, r, rail, it, errors.Is(err, errNoStep), now, RailOpen)
}

// railLevel says how the level of the kind at this moment limits a step.
// off stops the order. inbox lets only an app step run: the item is in the
// Inbox of the app, and inboxOnly is true after that step.
func railLevel(level notify.Level, via string) (inboxOnly, stop bool) {
	switch level {
	case notify.LevelOff:
		return false, true
	case notify.LevelInbox:
		return via == notify.ViaApp, via != notify.ViaApp
	}
	return false, false
}

// advanceRail moves a row past a sent step. atOnce makes the next step due
// now; else it is due when the item reaches the delay of that step. A row
// with no next step stays open and waits for nothing. only is the state
// that the row must have.
func (s *Service) advanceRail(ctx context.Context, r railRow, rail notify.Rail, it *InboxItem, atOnce bool, now time.Time, only string) error {
	next := r.step + 1
	st, ok := rail.StepFor(next)
	if !ok {
		return s.updateRail(ctx, r, railStart{state: RailOpen, step: next}, only)
	}
	if st.Daily {
		at := rail.NextDigest(now)
		return s.updateRail(ctx, r, railStart{state: RailDaily, step: next, next: &at}, only)
	}
	at := it.CreatedAt.Add(st.After)
	if atOnce {
		at = now
	}
	return s.updateRail(ctx, r, railStart{state: RailOpen, step: next, next: &at}, only)
}

// updateRail writes the state, the step, and the time of the next step of
// one row. The write takes only a row in the state only, so a row that the
// person saw in the meantime does not move.
func (s *Service) updateRail(ctx context.Context, r railRow, st railStart, only string) error {
	var next any
	if st.next != nil {
		next = st.next.UTC().Format(railTime)
	}
	if _, err := s.st.DB().ExecContext(ctx, `UPDATE inbox_people SET state=?, step=?, next_at=?
		WHERE inbox_id=? AND LOWER(person)=LOWER(?) AND state=?`, st.state, st.step, next, r.inboxID, r.person, only); err != nil {
		return fmt.Errorf("inbox %s person %s: %w", r.inboxID, r.person, err)
	}
	return nil
}

// noRail is the row of an item that rides no order: the item is in the
// Inbox only.
func noRail() railStart { return railStart{state: RailDone} }

// sendRailStep sends one step of the order of the person name. step is the
// index of the step in the order. quiet sends an app push with no sound.
// The book holds the people and the phones. A step that cannot reach the
// person on this machine gives an error that wraps errNoStep, so the next
// step runs at once.
func (s *Service) sendRailStep(ctx context.Context, b *railBook, it InboxItem, name string, st notify.RailStep, step int, quiet bool) error {
	switch st.Via {
	case notify.ViaApp:
		return s.pushStep(ctx, b, it, name, quiet)
	case notify.ViaEmail:
		return s.mailStep(ctx, b, it, name, st, step)
	}
	return s.channelStep(ctx, b, it, name, st, step)
}

// pushStep runs an app step: it opens the notice of the item, and the sweep
// of the notices finds the device. quiet gives a notice with no sound. The
// app takes an approval or a request item only, so a notice of an app or a
// job goes as a request. Another item is in the Inbox of the app and the
// step gives errNoStep. So does a person with no device that can show a
// notice: the next step runs at once.
func (s *Service) pushStep(ctx context.Context, b *railBook, it InboxItem, name string, quiet bool) error {
	news := it.AlertKind == string(KindAppNotice) || it.AlertKind == string(KindJobNotice)
	if !news && it.Kind != InboxApproval && it.Kind != InboxRequest {
		return fmt.Errorf("%w: the app takes a push for an approval or a request item only", errNoStep)
	}
	if err := s.noticeItem(ctx, it, name, true, quiet); err != nil {
		return err
	}
	_, err := s.stepTo(ctx, b, it.Workspace, name, notify.RailStep{Via: notify.ViaApp})
	return err
}

// yesNo says whether Approve and Deny answer the item: a run with one
// pending approval, or an open yes-or-no request. With more approvals, the
// buttons could answer another one than the item shows. approval is the id
// of the approval of a run.
func (s *Service) yesNo(ctx context.Context, it InboxItem) (approval string, ok bool) {
	switch Kind(it.AlertKind) {
	case KindWaiting:
		var n int
		err := s.st.DB().QueryRowContext(ctx, `SELECT count(*), COALESCE(max(id),'') FROM approvals
			WHERE run_id=? AND status='pending'`, it.RunID).Scan(&n, &approval)
		return approval, err == nil && n == 1
	case KindRequest, KindRequestReminder:
		r, found := s.request(ctx, it.RequestID)
		return "", found && r.YesNo()
	}
	return "", false
}

// stepTo gives the address or the room of a step; an app step has none. A
// step that cannot reach the person gives an error that wraps errNoStep.
func (s *Service) stepTo(ctx context.Context, b *railBook, ws, name string, st notify.RailStep) (string, error) {
	person, _ := b.person(ctx, ws, name)
	switch st.Via {
	case notify.ViaApp:
		if !b.canShow(ctx, name) {
			return "", fmt.Errorf("%w: no device of %s can show a notification", errNoStep, name)
		}
		return "", nil
	case notify.ViaEmail:
		if !s.emailOn() {
			return "", fmt.Errorf("%w: email is not configured", errNoStep)
		}
		addr := strings.ToLower(strings.TrimSpace(cmp.Or(st.To, person.Address())))
		if addr == "" {
			return "", fmt.Errorf("%w: %s has no email address", errNoStep, name)
		}
		return addr, nil
	}
	if s.opts.Outbox == nil {
		return "", fmt.Errorf("%w: no outbox", errNoStep)
	}
	room := cmp.Or(st.To, person.ChannelID(st.Via))
	if room == "" {
		return "", fmt.Errorf("%w: %s has no address on %s", errNoStep, name, st.Via)
	}
	if s.opts.Router != nil {
		if problem := s.opts.Router.ChannelProblem(st.Via, ws); problem != "" {
			return "", fmt.Errorf("%w: %s on %s", errNoStep, problem, st.Via)
		}
	}
	return room, nil
}

// mailStep sends an email step to the address of the person. The mail is
// the alert mail of the item, on the thread of the item.
func (s *Service) mailStep(ctx context.Context, b *railBook, it InboxItem, name string, st notify.RailStep, step int) error {
	addr, err := s.stepTo(ctx, b, it.Workspace, name, st)
	if err != nil {
		return err
	}
	opts := raiseOptsFromItem(it)
	if err := s.named(ctx, &opts); err != nil {
		return err
	}
	link, label := opts.link(it.ID, s.publicURL())
	mail := email.AlertMail{
		InboxID: it.ID, Subject: opts.emailSubject(), Text: s.mailText(ctx, opts), Link: link, LinkLabel: label,
		Details: opts.names.Details(), To: []string{addr}, RouteStep: step, Person: name,
	}
	if opts.Kind == KindRequestReminder {
		mail.ThreadKind, mail.ThreadKey, mail.Reply = string(KindRequest), "request/"+opts.RequestID, true
	}
	row, _, err := s.opts.Email.SendAlert(ctx, mail)
	if err != nil {
		return err
	}
	s.firstAttempt(ctx, row.ID)
	return nil
}

// channelStep sends a step on a connection to the id of the person on that
// connection. The row is not a route step, and its key names the person.
func (s *Service) channelStep(ctx context.Context, b *railBook, it InboxItem, name string, st notify.RailStep, step int) error {
	room, err := s.stepTo(ctx, b, it.Workspace, name, st)
	if err != nil {
		return err
	}
	opts := raiseOptsFromItem(it)
	if err := s.named(ctx, &opts); err != nil {
		return err
	}
	link, label := opts.link(it.ID, s.publicURL())
	row, err := s.opts.Outbox.Enqueue(ctx, outbox.Row{
		Kind: outbox.KindChannel, Purpose: outbox.PurposeAlert, WorkspaceID: it.Workspace,
		Instance: st.Via, Room: room, Body: opts.pushText(link, label), Env: opts.notifyEnv(it.ID),
		InboxID: it.ID, DedupeKey: stepKey(it.ID, step, name),
	})
	if err != nil {
		return err
	}
	s.firstAttempt(ctx, row.ID)
	return nil
}

// stepKey is the outbox key of one step for one person. The mail of a step
// has the same key.
func stepKey(itemID string, step int, name string) string {
	return fmt.Sprintf("alert/%s/%d/%s", itemID, step, name)
}

// firstAttempt sends an outbox row now, so the step has a short delay. The
// worker sends the row later when this try fails.
func (s *Service) firstAttempt(ctx context.Context, rowID string) {
	if _, err := s.opts.Outbox.SendNow(ctx, rowID); err != nil {
		s.log.Warn("alert first attempt", "row", rowID, "error", err)
	}
}

// pushCursor is the cursor of one push frame: the bus seq of the raise of
// the item, then a new id. The cloud drops a frame with a cursor that it
// saw, and one item pushes once for each person, so each frame needs its
// own cursor.
func (s *Service) pushCursor(ctx context.Context, id string) string {
	var seq int64
	if err := s.st.DB().QueryRowContext(ctx, `SELECT seq FROM event_log WHERE topic='alert.raised' AND entity_id=? ORDER BY seq LIMIT 1`, id).Scan(&seq); err != nil {
		return ulid.Make().String()
	}
	return strconv.FormatInt(seq, 10) + "/" + ulid.Make().String()
}

// railItem reads one item with its body, or nil when it is not there.
func (s *Service) railItem(ctx context.Context, id string) (*InboxItem, error) {
	item, err := scanInbox(s.st.DB().QueryRowContext(ctx, `SELECT `+inboxCols+` FROM inbox_items WHERE id=?`, id), true)
	if errors.Is(err, sql.ErrNoRows) {
		return nil, nil
	}
	return item, err
}

// markSeen sets the rows of the people of the items to seen and emits one
// inbox.updated frame for the items that changed. A row that waits for
// nothing (seen or done) stays.
func (s *Service) markSeen(ctx context.Context, itemIDs []string, people []string, via string) error {
	if len(itemIDs) == 0 || len(people) == 0 {
		return nil
	}
	nowStr := s.opts.Now().UTC().Format(time.RFC3339Nano)
	names := make([]any, 0, len(people))
	for _, name := range people {
		names = append(names, strings.ToLower(name))
	}
	err := s.st.WithBusTx(ctx, func(tx *sql.Tx) error {
		if err := s.clearItemNoticesTx(ctx, tx, itemIDs, people); err != nil {
			return err
		}
		var changed []string
		for _, id := range itemIDs {
			args := append([]any{RailSeen, nowStr, via, id}, names...)
			args = append(args, RailOpen, RailDaily)
			res, err := tx.ExecContext(ctx, `UPDATE inbox_people SET state=?, next_at=NULL, seen_at=?, seen_via=?
				WHERE inbox_id=? AND LOWER(person) IN (`+placeholders(len(people))+`) AND state IN (?,?)`, args...)
			if err != nil {
				return fmt.Errorf("inbox %s seen: %w", id, err)
			}
			if n, _ := res.RowsAffected(); n > 0 {
				changed = append(changed, id)
			}
		}
		if len(changed) == 0 {
			return nil
		}
		_, err := store.AppendInTx(tx, inboxUpdated(OpUpdate, changed, ""))
		return err
	})
	return err
}

// adminNames lists the admin persons of the items, each once, in name
// order.
func (s *Service) adminNames(ctx context.Context, itemIDs []string) ([]string, error) {
	rows, err := s.st.DB().QueryContext(ctx, `SELECT DISTINCT person FROM inbox_people
		WHERE role=? AND inbox_id IN (`+placeholders(len(itemIDs))+`) ORDER BY person`, append([]any{string(audience.RoleAdmin)}, anySlice(itemIDs)...)...)
	if err != nil {
		return nil, fmt.Errorf("inbox admins: %w", err)
	}
	defer rows.Close()
	var out []string
	for rows.Next() {
		var name string
		if err := rows.Scan(&name); err != nil {
			return nil, err
		}
		out = append(out, name)
	}
	return out, rows.Err()
}

// silent says that the notice of an item has no sound: the person made the
// group of the item quiet, or it is not urgent in the quiet hours. The mode
// of a group is about jobs, so it does not count for direct news.
func (b *railBook) silent(ctx context.Context, it InboxItem, name string, now time.Time) bool {
	rail := b.rail(ctx, it.Workspace, name)
	if group, ok := notify.GroupOf(it.AlertKind); ok && rail.Groups[group] == notify.ModeQuiet && !it.Signals.direct(name) {
		return true
	}
	quiet, _ := rail.Quiet.Window(now)
	return quiet && !Urgent(rail.UrgentOn(), it, now)
}

// stepStatus is the status of a step in its alert.delivered frame: ok for
// a push, queued for an outbox row, skipped when the step cannot reach the
// person, and failed.
func stepStatus(st notify.RailStep, err error) string {
	switch {
	case err == nil && st.Via == notify.ViaApp:
		return "ok"
	case err == nil:
		return "queued"
	case errors.Is(err, errNoStep):
		return "skipped"
	}
	return "failed"
}

func errText(err error) string {
	if err == nil {
		return ""
	}
	return err.Error()
}

func (s *Service) railBook() *railBook {
	return &railBook{svc: s, people: map[string][]audience.Person{}, persons: map[string]audience.Person{}, devices: map[string][]PersonDevice{}}
}

func (b *railBook) personsOf(ctx context.Context, ws string) []audience.Person {
	if list, ok := b.people[ws]; ok {
		return list
	}
	var list []audience.Person
	if b.svc.opts.People != nil {
		if got, err := b.svc.opts.People.Persons(ctx, ws); err == nil {
			list = got
		}
	}
	b.people[ws] = list
	return list
}

// person gives the person of a workspace by name, with no regard for case.
func (b *railBook) person(ctx context.Context, ws, name string) (audience.Person, bool) {
	key := ws + "/" + strings.ToLower(name)
	if p, ok := b.persons[key]; ok {
		return p, p.Name != ""
	}
	p, _ := audience.NewPeople(b.personsOf(ctx, ws), nil).Lookup(name)
	b.persons[key] = p
	return p, p.Name != ""
}

// canShow reports whether a device of a person can show a notification: a
// phone that gets a push, or a Mac.
func (b *railBook) canShow(ctx context.Context, name string) bool {
	key := personKey(name)
	list, ok := b.devices[key]
	if !ok {
		var err error
		if list, err = b.svc.Devices(ctx, name); err != nil {
			b.svc.log.Warn("devices", "person", name, "error", err)
		}
		b.devices[key] = list
	}
	return slices.ContainsFunc(list, PersonDevice.CanShow)
}

// rail gives the order of a person as Trebi uses it: the order that the
// person set, or the default. The quiet hours of the notify settings of the
// person count before those of the order.
func (b *railBook) rail(ctx context.Context, ws, name string) notify.Rail {
	p, _ := b.person(ctx, ws, name)
	rail := notify.Effective(p.Notify, b.canShow(ctx, name))
	prefs, err := b.svc.prefs(ctx, name)
	if err != nil {
		b.svc.log.Warn("notify settings", "person", name, "error", err)
	}
	rail.Quiet = cmp.Or(prefs.quiet, rail.Quiet)
	return rail
}

// start gives the row of one person when an item starts at at. inboxOnly
// starts the row on the first app step of the order, because the kind is at
// level inbox.
func (b *railBook) start(ctx context.Context, name string, o RaiseOpts, at time.Time, inboxOnly bool) railStart {
	rail := b.rail(ctx, o.WorkspaceID, name).For(string(o.Kind), o.Signals.AgentUrgent, o.Signals.direct(name))
	if inboxOnly {
		for i, st := range rail.Order {
			if st.Via == notify.ViaApp {
				return railStart{state: RailOpen, step: i, next: &at}
			}
		}
		return noRail()
	}
	st, ok := rail.StepFor(0)
	switch {
	case !ok:
		return noRail()
	case st.Daily:
		next := rail.NextDigest(at)
		return railStart{state: RailDaily, next: &next}
	}
	next := at.Add(st.After)
	return railStart{state: RailOpen, next: &next}
}

// starter is the start of each person of an item that o raises at at.
func (b *railBook) starter(o RaiseOpts, at time.Time, inboxOnly bool) func(context.Context, ItemPerson) railStart {
	return func(ctx context.Context, p ItemPerson) railStart {
		return b.start(ctx, p.Name, o, at, inboxOnly)
	}
}
