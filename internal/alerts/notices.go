package alerts

import (
	"cmp"
	"context"
	"database/sql"
	"errors"
	"fmt"
	"slices"
	"strings"
	"time"

	"github.com/oklog/ulid/v2"
	"github.com/trebi-ai/trebi/internal/audience"
	"github.com/trebi-ai/trebi/internal/cloudlink"
	"github.com/trebi-ai/trebi/internal/conversations"
	"github.com/trebi-ai/trebi/internal/notify"
	"github.com/trebi-ai/trebi/internal/store"
)

// DeviceNotice is the one notice of a chat, or of an Inbox item with no
// chat, for one person. Place and DeviceID say where it shows now.
type DeviceNotice struct {
	ID             string            `json:"id"`
	Kind           notify.NoticeKind `json:"kind"`
	Title          string            `json:"title"`
	Subtitle       string            `json:"subtitle"`
	Body           string            `json:"body"`
	Route          string            `json:"route"`
	Place          notify.Place      `json:"place"`
	DeviceID       string            `json:"device_id"`
	InboxID        string            `json:"inbox_id"`
	ConversationID string            `json:"conversation_id"`
	Silent         bool              `json:"silent"`
	UpdatedAt      time.Time         `json:"updated_at"`
}

// noticeInput is a notice to open. push allows a push to a phone.
type noticeInput struct {
	kind                  notify.NoticeKind
	title, subtitle, body string
	inboxID, chat         string
	push, silent          bool
}

// noticeRow is an open notice that waits for a choice.
type noticeRow struct {
	DeviceNotice
	person   string
	push     bool
	withdraw string
	due      time.Time
	since    time.Time
}

const (
	// presenceGrace is how long a new process waits for the reports of a
	// person before it decides that nobody uses a device.
	presenceGrace = 45 * time.Second
	// noticeRetry is the wait before Trebi tries again to place a question
	// that no device can show, or a push that did not go out.
	noticeRetry = 15 * time.Second
	// noticeKeep is how long a closed notice stays, and how long Trebi
	// tries to withdraw its push.
	noticeKeep = 24 * time.Hour
	// alertAnswer is the alert kind of a push for an answer.
	alertAnswer = "answer"
)

const noticeCols = `id, kind, title, subtitle, body, route, place, device, inbox_id, conversation_id, silent, updated_at`

func (n noticeInput) key() string { return cmp.Or(n.chat, n.inboxID) }

func (n noticeInput) route() string {
	if n.chat != "" {
		return "/chat/" + n.chat
	}
	return "/inbox/" + n.inboxID
}

// Notices lists the open notices that show on one device of a person, the
// newest first.
func (s *Service) Notices(ctx context.Context, person, device string) ([]DeviceNotice, error) {
	rows, err := s.st.DB().QueryContext(ctx, `SELECT `+noticeCols+` FROM notices
		WHERE person=? AND device=? AND closed_at IS NULL AND place IN (?,?,?) ORDER BY updated_at DESC`,
		personKey(person), device, string(notify.PlaceApp), string(notify.PlaceSystem), string(notify.PlacePush))
	if err != nil {
		return nil, fmt.Errorf("notices: %w", err)
	}
	defer rows.Close()
	out := []DeviceNotice{}
	for rows.Next() {
		var n DeviceNotice
		if err := rows.Scan(n.dest()...); err != nil {
			return nil, err
		}
		out = append(out, n)
	}
	return out, rows.Err()
}

// NoticeFor reports whether one of the notices is of the person.
func (s *Service) NoticeFor(ctx context.Context, person string, ids []string) (bool, error) {
	if len(ids) == 0 {
		return false, nil
	}
	var n int
	err := s.st.DB().QueryRowContext(ctx, `SELECT COUNT(*) FROM notices WHERE person=? AND id IN (`+placeholders(len(ids))+`)`,
		append([]any{personKey(person)}, anySlice(ids)...)...).Scan(&n)
	return n > 0, err
}

// dest is the scan target of noticeCols.
func (n *DeviceNotice) dest() []any {
	return []any{&n.ID, &n.Kind, &n.Title, &n.Subtitle, &n.Body, &n.Route, &n.Place, &n.DeviceID, &n.InboxID,
		&n.ConversationID, &n.Silent, (*storeTime)(&n.UpdatedAt)}
}

// storeTime scans a stored time. NULL is the zero time.
type storeTime time.Time

func (t *storeTime) Scan(v any) error {
	var text sql.NullString
	if err := text.Scan(v); err != nil {
		return err
	}
	*t = storeTime{}
	if text.Valid {
		*t = storeTime(store.ParseTS(text.String))
	}
	return nil
}

// openNotice opens the notice of a chat or an item for a person. It
// replaces the notice that the chat has now. An answer does not replace an
// open question. A second open of the same item only allows the push. The
// next sweep gives the notice its place.
func (s *Service) openNotice(ctx context.Context, person string, n noticeInput) error {
	person = personKey(person)
	now := s.opts.Now().UTC().Format(railTime)
	return s.st.WithBusTx(ctx, func(tx *sql.Tx) error {
		var old DeviceNotice
		err := tx.QueryRowContext(ctx, `SELECT `+noticeCols+` FROM notices WHERE person=? AND key=? AND closed_at IS NULL`,
			person, n.key()).Scan(old.dest()...)
		if err != nil && !errors.Is(err, sql.ErrNoRows) {
			return fmt.Errorf("notice %s: %w", n.key(), err)
		}
		if old.Kind == notify.NoticeNeeds && n.kind == notify.NoticeAnswer {
			return nil
		}
		if n.inboxID != "" && old.InboxID == n.inboxID && old.Title == n.title && old.Body == n.body {
			_, err = tx.ExecContext(ctx, `UPDATE notices SET push_allowed=1, due_at=? WHERE id=? AND push_allowed=0 AND ?`, now, old.ID, n.push)
			return err
		}
		_, err = tx.ExecContext(ctx, `INSERT INTO notices (id, person, key, kind, title, subtitle, body, route, inbox_id, conversation_id,
				push_allowed, silent, due_at, since, updated_at) VALUES (?,?,?,?,?,?,?,?,?,?,?,?,?,?,?)
			ON CONFLICT(person, key) DO UPDATE SET id=excluded.id, kind=excluded.kind, title=excluded.title, subtitle=excluded.subtitle,
				body=excluded.body, route=excluded.route, inbox_id=excluded.inbox_id, push_allowed=excluded.push_allowed,
				silent=excluded.silent, due_at=excluded.due_at, since=excluded.since, updated_at=excluded.updated_at, closed_at=NULL,
				withdraw=`+withdrawSQL+`, place='', device=''`,
			ulid.Make().String(), person, n.key(), string(n.kind), n.title, n.subtitle, n.body, n.route(), n.inboxID, n.chat,
			n.push, n.silent, now, now, now)
		return err
	})
}

// withdrawSQL is the withdraw value of a notice that leaves its place.
const withdrawSQL = `CASE WHEN notices.place='push' THEN TRIM(notices.withdraw||' '||notices.device) ELSE notices.withdraw END`

// clearNotices closes the open notices that match where.
func (s *Service) clearNotices(ctx context.Context, where string, args ...any) error {
	return s.st.WithBusTx(ctx, func(tx *sql.Tx) error { return s.clearNoticesTx(ctx, tx, where, args...) })
}

// clearNoticesTx is clearNotices in the transaction of the change that
// answers them. The next sweep withdraws a push that went out.
func (s *Service) clearNoticesTx(ctx context.Context, tx *sql.Tx, where string, args ...any) error {
	now := s.opts.Now().UTC().Format(railTime)
	rows, err := tx.QueryContext(ctx, `UPDATE notices SET closed_at=?, updated_at=?, withdraw=`+withdrawSQL+`, place='', device=''
		WHERE closed_at IS NULL AND `+where+` RETURNING id`, append([]any{now, now}, args...)...)
	if err != nil {
		return fmt.Errorf("close notices: %w", err)
	}
	defer rows.Close()
	var ids []string
	for rows.Next() {
		var id string
		if err := rows.Scan(&id); err != nil {
			return err
		}
		ids = append(ids, id)
	}
	if err := rows.Err(); err != nil || len(ids) == 0 {
		return err
	}
	_, err = store.AppendInTx(tx, noticeUpdated(ids...))
	return err
}

// clearItemNoticesTx closes the notices of Inbox items, for people only when
// it names some.
func (s *Service) clearItemNoticesTx(ctx context.Context, tx *sql.Tx, itemIDs, people []string) error {
	for chunk := range slices.Chunk(itemIDs, MaxApplyIDs) {
		where, args := `inbox_id IN (`+placeholders(len(chunk))+`)`, anySlice(chunk)
		if people != nil {
			where += ` AND person IN (` + placeholders(len(people)) + `)`
			for _, name := range people {
				args = append(args, personKey(name))
			}
		}
		if err := s.clearNoticesTx(ctx, tx, where, args...); err != nil {
			return err
		}
	}
	return nil
}

// noticeUpdated is the frame of notices that changed. It has no text.
func noticeUpdated(ids ...string) store.BusEvent {
	return store.BusEvent{Topic: "notice.updated", Entity: "notice", EntityID: ids[0], Action: "updated", Attrs: map[string]any{"ids": ids}}
}

// sweepNotices gives each due notice its place, sends the pushes, and
// withdraws the pushes that a person does not need any more.
func (s *Service) sweepNotices(ctx context.Context, now time.Time) error {
	if s.skipNotify() {
		return nil
	}
	due, err := s.dueNotices(ctx, now)
	if err != nil {
		return err
	}
	devices := map[string][]PersonDevice{}
	for _, n := range due {
		if s.awaitsReports(n.person, now) {
			continue
		}
		if _, ok := devices[n.person]; !ok {
			if devices[n.person], err = s.Devices(ctx, n.person); err != nil {
				return err
			}
		}
		if err := s.placeNotice(ctx, n, devices[n.person], now); err != nil {
			s.log.Warn("notice", "id", n.ID, "error", err)
		}
	}
	if err := s.withdrawPushes(ctx, now); err != nil {
		return err
	}
	_, err = s.st.DB().ExecContext(ctx, `DELETE FROM notices WHERE closed_at < ?`, now.Add(-noticeKeep).UTC().Format(railTime))
	return err
}

func (s *Service) dueNotices(ctx context.Context, now time.Time) ([]noticeRow, error) {
	rows, err := s.st.DB().QueryContext(ctx, `SELECT `+noticeCols+`, person, push_allowed, withdraw, due_at, since FROM notices
		WHERE closed_at IS NULL AND due_at <= ? ORDER BY due_at LIMIT ?`, now.UTC().Format(railTime), railSweepLimit)
	if err != nil {
		return nil, fmt.Errorf("due notices: %w", err)
	}
	defer rows.Close()
	var out []noticeRow
	for rows.Next() {
		var n noticeRow
		if err := rows.Scan(append(n.dest(), &n.person, &n.push, &n.withdraw, (*storeTime)(&n.due), (*storeTime)(&n.since))...); err != nil {
			return nil, err
		}
		out = append(out, n)
	}
	return out, rows.Err()
}

// awaitsReports reports whether a new process has no report of the person
// yet, so it does not know which device is in use.
func (s *Service) awaitsReports(person string, now time.Time) bool {
	s.mu.Lock()
	defer s.mu.Unlock()
	return now.Sub(s.started) < presenceGrace && !s.reported[person]
}

// placeNotice chooses the place of a notice and moves it there. An answer
// that no device can show ends; a question tries again.
func (s *Service) placeNotice(ctx context.Context, n noticeRow, devices []PersonDevice, now time.Time) error {
	list := make([]notify.Device, len(devices))
	for i, d := range devices {
		list[i] = d.Device
		list[i].CanPush = d.CanPush && n.push
	}
	choice := notify.Choose(n.Kind, n.ConversationID, list, notify.Choice{Place: n.Place, Device: n.DeviceID, Next: n.due}, n.since, now)
	place, next := choice.Place, any(nil)
	if !choice.Next.IsZero() {
		next = choice.Next.UTC().Format(railTime)
	}
	if place == notify.PlaceNone {
		if n.Kind == notify.NoticeAnswer {
			return s.clearNotices(ctx, `id=?`, n.ID)
		}
		place, next = "", now.Add(noticeRetry).UTC().Format(railTime)
	}
	if place == n.Place && choice.Device == n.DeviceID {
		_, err := s.st.DB().ExecContext(ctx, `UPDATE notices SET due_at=? WHERE id=? AND closed_at IS NULL`, next, n.ID)
		return err
	}
	withdraw := n.withdraw
	if place == notify.PlacePush { // the new push replaces the old one on this phone
		withdraw = strings.Join(slices.DeleteFunc(strings.Fields(withdraw), func(id string) bool { return id == choice.Device }), " ")
	}
	moved := false
	err := s.st.WithBusTx(ctx, func(tx *sql.Tx) error {
		res, err := tx.ExecContext(ctx, `UPDATE notices SET place=?, device=?, due_at=?, withdraw=?, updated_at=? WHERE id=? AND closed_at IS NULL`,
			string(place), choice.Device, next, withdraw, now.UTC().Format(railTime), n.ID)
		if err != nil {
			return err
		}
		if changed, _ := res.RowsAffected(); changed == 0 { // the person opened it in the meantime
			return nil
		}
		moved = true
		_, err = store.AppendInTx(tx, noticeUpdated(n.ID))
		return err
	})
	if err != nil || !moved || place != notify.PlacePush {
		return err
	}
	at := slices.IndexFunc(devices, func(d PersonDevice) bool { return d.ID == choice.Device })
	if err := s.pushNotice(ctx, n, devices[at].cloudID); err != nil {
		_, undo := s.st.DB().ExecContext(ctx, `UPDATE notices SET place=?, device=?, due_at=? WHERE id=? AND closed_at IS NULL`,
			string(n.Place), n.DeviceID, now.Add(noticeRetry).UTC().Format(railTime), n.ID)
		return errors.Join(err, undo)
	}
	return nil
}

// pushNotice sends the push of a notice to one phone. The email comes from
// the order of the person, so the cloud sends none.
func (s *Service) pushNotice(ctx context.Context, n noticeRow, client string) error {
	mail, badge := false, s.badge(ctx, n.person)
	a := cloudlink.Alert{
		Kind: string(InboxRequest), Title: n.Title, Subtitle: n.Subtitle, Summary: cmp.Or(n.Body, n.Title), MessageID: n.InboxID,
		ConversationID: n.ConversationID, Clients: []string{client}, Silent: n.Silent, Mail: &mail, Badge: &badge,
	}
	if n.Kind == notify.NoticeAnswer {
		a.Kind = alertAnswer
	}
	if n.InboxID != "" {
		it, err := s.railItem(ctx, n.InboxID)
		if err != nil {
			return err
		}
		if it != nil && it.Kind == InboxApproval {
			a.Kind = string(InboxApproval)
		}
		if it != nil {
			if approval, ok := s.yesNo(ctx, *it); ok {
				a.ApprovalID, a.Actions = approval, []string{cloudlink.ActionApprove, cloudlink.ActionDeny}
			}
		}
	}
	a.Cursor = s.pushCursor(ctx, n.InboxID)
	if err := s.opts.Push.SendAlert(ctx, a); err != nil {
		return fmt.Errorf("push to %q: %w", n.person, err)
	}
	return nil
}

// badge is the number of unread items that need the person.
func (s *Service) badge(ctx context.Context, person string) int {
	counts, err := s.Counts(ctx, "", person)
	if err != nil {
		s.log.Warn("push badge", "person", person, "error", err)
	}
	return counts.NeedsUnread
}

// withdrawPushes removes the pushes of closed and moved notices from the
// phones. A notice keeps its withdrawal until a send works.
func (s *Service) withdrawPushes(ctx context.Context, now time.Time) error {
	if s.opts.Push == nil {
		return nil
	}
	rows, err := s.st.DB().QueryContext(ctx, `SELECT id, person, route, withdraw FROM notices WHERE withdraw<>'' LIMIT ?`, railSweepLimit)
	if err != nil {
		return fmt.Errorf("withdraw: %w", err)
	}
	type pending struct{ id, person, route, devices string }
	var list []pending
	for rows.Next() {
		var p pending
		if err := rows.Scan(&p.id, &p.person, &p.route, &p.devices); err != nil {
			_ = rows.Close() // the scan error wins
			return err
		}
		list = append(list, p)
	}
	if err := rows.Close(); err != nil {
		return err
	}
	for _, p := range list {
		devices, err := s.Devices(ctx, p.person)
		if err != nil {
			return err
		}
		var clients []string
		for _, d := range devices {
			if d.cloudID != "" && slices.Contains(strings.Fields(p.devices), d.ID) {
				clients = append(clients, d.cloudID)
			}
		}
		if len(clients) > 0 {
			if err := s.opts.Push.SendWithdraw(ctx, cloudlink.AlertWithdraw{
				Cursor: ulid.Make().String(), Clients: clients, Path: p.route, Badge: s.badge(ctx, p.person),
			}); err != nil {
				s.log.Debug("withdraw push", "id", p.id, "error", err)
				return nil // the socket is closed; the next sweep tries again
			}
		}
		if _, err := s.st.DB().ExecContext(ctx, `UPDATE notices SET withdraw='' WHERE id=? AND withdraw=?`, p.id, p.devices); err != nil {
			return err
		}
	}
	return nil
}

// noticeItem opens the notice of an Inbox item for one person.
func (s *Service) noticeItem(ctx context.Context, it InboxItem, person string, push, silent bool) error {
	n := noticeInput{kind: notify.NoticeNeeds, inboxID: it.ID, push: push, silent: silent}
	n.title, n.body = s.noticeWords(ctx, it)
	if conv := s.itemChat(ctx, it); conv != nil && slices.Contains(s.chatPeople(conv), personKey(person)) {
		n.chat, n.subtitle = conv.ID, conv.Title
	}
	return s.openNotice(ctx, person, n)
}

// noticeNewItem opens the notices of a new item that waits for an answer,
// for each person whose order does not start with the app. Those get no
// push. The app step opens the notice of each other person. The owner of
// this machine gets a notice of an item for the admins, also with no
// person in the workspace.
func (s *Service) noticeNewItem(ctx context.Context, id string, people []ItemPerson) {
	it, err := s.railItem(ctx, id)
	if err != nil || it == nil || (it.Kind != InboxApproval && it.Kind != InboxRequest) {
		return
	}
	b, now := s.railBook(), s.opts.Now()
	owner := len(people) == 0
	var names []string
	for _, p := range people {
		owner = owner || p.Role == audience.RoleAdmin
		st, ok := b.rail(ctx, it.Workspace, p.Name).For(it.AlertKind, it.Signals.AgentUrgent, it.Signals.direct(p.Name)).StepFor(0)
		if ok && st.Via != notify.ViaApp {
			names = append(names, p.Name)
		}
	}
	if owner && !slices.ContainsFunc(people, func(p ItemPerson) bool { return s.isOwner(p.Name) }) {
		names = append(names, s.owner())
	}
	for _, name := range names {
		if err := s.noticeItem(ctx, *it, name, false, b.silent(ctx, *it, name, now)); err != nil {
			s.log.Warn("notice of item", "id", id, "person", name, "error", err)
		}
	}
}

// refreshNotices opens the open notices of an item again, with its new
// question.
func (s *Service) refreshNotices(ctx context.Context, itemID string) error {
	it, err := s.railItem(ctx, itemID)
	if err != nil || it == nil {
		return err
	}
	rows, err := s.st.DB().QueryContext(ctx, `SELECT person, push_allowed, silent FROM notices WHERE inbox_id=? AND closed_at IS NULL`, itemID)
	if err != nil {
		return err
	}
	var open []noticeRow
	for rows.Next() {
		var n noticeRow
		if err := rows.Scan(&n.person, &n.push, &n.Silent); err != nil {
			_ = rows.Close() // the scan error wins
			return err
		}
		open = append(open, n)
	}
	if err := rows.Close(); err != nil {
		return err
	}
	for _, n := range open {
		if err := s.noticeItem(ctx, *it, n.person, n.push, n.Silent); err != nil {
			return err
		}
	}
	return nil
}

// noticeWords is the title and the text of the notice of an item: who
// needs what, then the question.
func (s *Service) noticeWords(ctx context.Context, it InboxItem) (title, body string) {
	s.wordBook().fill(ctx, &it)
	opts := raiseOptsFromItem(it)
	if err := s.named(ctx, &opts); err != nil {
		s.log.Warn("notice names", "id", it.ID, "error", err)
	}
	who := cmp.Or(opts.names.Agent, opts.names.Job, it.From, "An agent")
	switch Kind(it.AlertKind) {
	case KindWaiting:
		if strings.HasSuffix(it.Title, asksYou) {
			return who + asksYou, ""
		}
		_, what, ok := strings.Cut(it.Title, needsOK)
		if !ok {
			return it.Title, ""
		}
		if what == "" {
			_, what, _ = strings.Cut(it.Body, "waits for your OK: ")
		}
		return who + needsOK, capFirst(strings.TrimPrefix(what, " to "))
	case KindQuestion:
		if strings.HasPrefix(it.JobID, "ws_") {
			who = assistantName
		}
		return who + asksYou, it.Title
	case KindRequest, KindRequestReminder:
		if it.YesNo {
			return who + needsOK, it.Headline
		}
		return who + asksYou, it.Headline
	}
	return it.Title, ""
}

const (
	asksYou       = " asks you a question"
	needsOK       = " needs your OK"
	assistantName = "The assistant"
)

// itemChat is the chat of an item: that of its question, else that of its
// run. An item with no chat gives nil.
func (s *Service) itemChat(ctx context.Context, it InboxItem) *conversations.Conversation {
	query, id := `SELECT COALESCE(conversation_id,'') FROM runs WHERE id=?`, it.RunID
	if q, ok := strings.CutPrefix(it.Subject, "question/"); ok {
		query, id = `SELECT conversation_id FROM questions WHERE id=?`, q
	}
	var chat string
	if err := s.st.DB().QueryRowContext(ctx, query, id).Scan(&chat); err != nil || chat == "" {
		return nil
	}
	conv, err := s.conv.Get(ctx, chat)
	if err != nil {
		return nil
	}
	return conv
}

// chatPeople lists the persons who can open a chat in the app: the person
// who started it, and those it is shared with. A chat of an app has none.
func (s *Service) chatPeople(c *conversations.Conversation) []string {
	if c.OriginChannel == conversations.ChannelApp {
		return nil
	}
	var out []string
	if name, ok := conversations.KeyPerson(c.Key); ok {
		out = append(out, cmp.Or(name, s.owner()))
	}
	for _, name := range c.People {
		if key := personKey(name); !slices.Contains(out, key) {
			out = append(out, key)
		}
	}
	return out
}
