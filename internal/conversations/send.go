package conversations

import (
	"cmp"
	"context"
	"database/sql"
	"errors"
	"fmt"
	"slices"
	"strings"
	"time"
	"unicode/utf8"

	"github.com/oklog/ulid/v2"
	"github.com/trebi-ai/trebi/internal/assistant/wire"
	"github.com/trebi-ai/trebi/internal/audience"
	"github.com/trebi-ai/trebi/internal/dispatch"
	"github.com/trebi-ai/trebi/internal/journal"
	"github.com/trebi-ai/trebi/internal/runs"
	"github.com/trebi-ai/trebi/internal/store"
	"github.com/trebi-ai/trebi/internal/uploads"
)

const msgCols = `id, conversation_id, role, connector, instance, room, thread,
	text, COALESCE(run_id,''), turn_index, COALESCE(idempotency_key,''), hop_id, created_at, attachments`

// ListMessages returns messages in ascending ULID order.
func (s *Service) ListMessages(ctx context.Context, convID string, opts MessageListOpts) ([]Message, error) {
	if _, err := s.Get(ctx, convID); err != nil {
		return nil, err
	}
	if opts.Limit <= 0 {
		opts.Limit = 50
	}
	if opts.Latest && opts.Cursor != "" {
		return nil, fmt.Errorf("%w: latest does not take a cursor", ErrValidation)
	}
	q := `SELECT ` + msgCols + ` FROM conversation_messages WHERE conversation_id=?`
	args := []any{convID}
	if opts.Cursor != "" {
		q += ` AND id > ?`
		args = append(args, opts.Cursor)
	}
	if opts.Visible != nil {
		cond, vals := opts.Visible.Where("audience_id")
		q += ` AND ` + cond
		args = append(args, vals...)
	}
	if opts.Latest {
		q += ` ORDER BY id DESC LIMIT ?`
	} else {
		q += ` ORDER BY id ASC LIMIT ?`
	}
	args = append(args, opts.Limit)
	rows, err := s.st.DB().QueryContext(ctx, q, args...)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := []Message{}
	for rows.Next() {
		m, err := scanMsg(rows)
		if err != nil {
			return nil, err
		}
		out = append(out, m)
	}
	if err := rows.Err(); err != nil {
		return nil, err
	}
	_ = rows.Close() // read-only; the next read needs the connection
	if opts.Latest {
		slices.Reverse(out)
	}
	if err := s.fillReactions(ctx, out, opts.Who); err != nil {
		return nil, err
	}
	if err := s.fillFiles(ctx, out); err != nil {
		return nil, err
	}
	return out, s.fillChannel(ctx, out)
}

// askPoll is the interval between reply reads inside Ask.
const askPoll = 500 * time.Millisecond

// Ask resolves the channel conversation, sends one message, and when Wait is
// set returns the assistant replies that arrive before the deadline.
func (s *Service) Ask(ctx context.Context, opts AskOpts) (*AskResult, error) {
	if strings.TrimSpace(opts.Workspace) == "" {
		return nil, fmt.Errorf("%w: workspace is required", ErrValidation)
	}
	if opts.Connector == "" {
		opts.Connector = ChannelCLI
	}
	if opts.Room == "" {
		opts.Room = opts.Workspace
	}
	convID, err := s.EnsureForChannel(ctx, opts.Workspace, opts.OperatorID, opts.Address)
	if err != nil {
		return nil, err
	}
	if opts.OperatorID == "" {
		// The workspace assistant is a session (plan 2026-09-26 Part E).
		if s.assistant == nil {
			return nil, fmt.Errorf("%w: assistant session manager is not bound", ErrValidation)
		}
		res, err := s.assistant.Ask(ctx, convID, wire.PromptInput{
			Text: opts.Text, Connector: opts.Connector, Instance: opts.Instance, Room: opts.Room, Thread: opts.Thread,
			IdempotencyKey: opts.IdempotencyKey, Headless: opts.Headless, Attachments: opts.Attachments,
		}, opts.Wait)
		if err != nil {
			return nil, err
		}
		return &AskResult{
			SendResult:     SendResult{Message: convFromWire(res.Message), Delivery: res.Delivery, Status: res.Status},
			ConversationID: convID,
			Replies:        convFromWireAll(res.Replies),
		}, nil
	}
	before, err := s.lastMessageID(ctx, convID)
	if err != nil {
		return nil, err
	}
	sent, err := s.Send(ctx, convID, SendOpts{
		Text: opts.Text, Address: opts.Address, IdempotencyKey: opts.IdempotencyKey, Attachments: opts.Attachments,
	})
	if err != nil {
		return nil, err
	}
	res := &AskResult{SendResult: *sent, ConversationID: convID}
	if opts.Wait <= 0 {
		return res, nil
	}
	res.Replies = s.waitReplies(ctx, convID, before, opts.Wait)
	return res, nil
}

// EnsureForChannel returns the conversation the channel points at, creating one
// when the pointer is absent.
func (s *Service) EnsureForChannel(ctx context.Context, workspace, operatorID string, a Address) (string, error) {
	p, err := s.GetPointer(ctx, workspace, a)
	if err == nil && p.ConversationID != "" {
		conv, err := s.Get(ctx, p.ConversationID)
		if err != nil {
			return "", err
		}
		if conv.OperatorID != operatorID {
			return "", ErrOperatorConflict
		}
		return conv.ID, nil
	}
	if err != nil && !errors.Is(err, ErrNotFound) {
		return "", err
	}
	conv, err := s.Create(ctx, CreateOpts{
		Workspace:     workspace,
		OperatorID:    operatorID,
		OriginChannel: a.Connector,
		Activate:      &a,
	})
	if err != nil {
		return "", err
	}
	return conv.ID, nil
}

// waitReplies polls for assistant messages newer than after until the deadline.
// It returns what arrived; an empty slice means the assistant is still working.
func (s *Service) waitReplies(ctx context.Context, convID, after string, wait time.Duration) []Message {
	deadline := time.Now().Add(wait)
	for {
		msgs, err := s.ListMessages(ctx, convID, MessageListOpts{Cursor: after, Limit: 50})
		if err != nil {
			return nil
		}
		var replies []Message
		for _, m := range msgs {
			if m.Role == RoleAssistant && m.TurnIndex != nil {
				replies = append(replies, m)
			}
		}
		if len(replies) > 0 || !time.Now().Before(deadline) {
			return replies
		}
		select {
		case <-ctx.Done():
			return nil
		case <-time.After(min(askPoll, time.Until(deadline))):
		}
	}
}

// LastUserIdempotencyKey returns the key of the newest user message, or "".
func (s *Service) LastUserIdempotencyKey(ctx context.Context, convID string) (string, error) {
	var key string
	err := s.st.DB().QueryRowContext(ctx, `SELECT COALESCE(idempotency_key,'') FROM conversation_messages
		WHERE conversation_id=? AND role=? ORDER BY id DESC LIMIT 1`, convID, RoleUser).Scan(&key)
	if errors.Is(err, sql.ErrNoRows) {
		return "", nil
	}
	return key, err
}

// lastMessageID returns the newest message id, or "" for an empty conversation.
func (s *Service) lastMessageID(ctx context.Context, convID string) (string, error) {
	var id sql.NullString
	err := s.st.DB().QueryRowContext(ctx,
		`SELECT MAX(id) FROM conversation_messages WHERE conversation_id=?`, convID).Scan(&id)
	if err != nil && !errors.Is(err, sql.ErrNoRows) {
		return "", err
	}
	return id.String, nil
}

// Send inserts a user message and injects or enqueues a wake. A repeat with the
// key of a delivered message delivers nothing. A repeat during the delivery
// waits for its result.
func (s *Service) Send(ctx context.Context, convID string, opts SendOpts) (*SendResult, error) {
	text := strings.TrimSpace(opts.Text)
	if text == "" && len(opts.Attachments) == 0 {
		return nil, fmt.Errorf("%w: text is required", ErrValidation)
	}
	conv, err := s.Get(ctx, convID)
	if err != nil {
		return nil, err
	}
	if opts.IdempotencyKey != "" {
		done, err := s.holdKey(ctx, convID+"\x00"+opts.IdempotencyKey)
		if err != nil {
			return nil, err
		}
		defer done()
	}
	// A client that stops to wait must not stop the delivery.
	ctx = context.WithoutCancel(ctx)
	if conv.OperatorID == "" {
		// The workspace assistant is a session (plan 2026-09-26 Part E).
		if s.assistant == nil {
			return nil, fmt.Errorf("%w: assistant session manager is not bound", ErrValidation)
		}
		res, err := s.assistant.Prompt(ctx, convID, wire.PromptInput{
			Text: opts.Text, Connector: opts.Connector, Instance: opts.Instance, Room: opts.Room, Thread: opts.Thread,
			IdempotencyKey: opts.IdempotencyKey, Attachments: opts.Attachments, Sender: opts.Sender, NoJournal: opts.noJournal,
		})
		if err != nil {
			return nil, err
		}
		if res.Duplicate {
			return &SendResult{Message: convFromWire(res.Message)}, nil
		}
		s.maybeAutoTitle(ctx, convID)
		return &SendResult{Message: convFromWire(res.Message), Delivery: res.Delivery, Status: res.Status}, nil
	}
	msg, stored, again, err := s.storedMessage(ctx, convID, opts.IdempotencyKey)
	if err != nil {
		return nil, err
	}
	if stored && !again {
		return &SendResult{Message: msg}, nil
	}
	if !stored {
		if msg, err = s.insertUserMessage(ctx, conv, opts, text); err != nil {
			return nil, err
		}
	}
	delivery, runID, queueID, err := s.deliver(ctx, conv, runs.ChatMessage{
		ID: msg.ID, Text: strings.TrimSpace(text + "\n\n" + opts.Note), Attachments: opts.Attachments,
	})
	if err != nil {
		return nil, errors.Join(err, s.MarkUndelivered(ctx, msg.ID))
	}
	return &SendResult{Message: msg, Delivery: delivery, RunID: runID, QueueID: queueID}, nil
}

// SendAnswer gives the answer of a question to the chat that asked, one time.
// The reply of the agent goes to the channel of that chat, or stays in the
// app. The journal has the answer already.
func (s *Service) SendAnswer(ctx context.Context, convID, questionID, text string) error {
	conv, err := s.Get(ctx, convID)
	if err != nil {
		return err
	}
	opts := SendOpts{Text: text, IdempotencyKey: "question/" + questionID, noJournal: true}
	switch p, err := s.PointerFor(ctx, conv.Workspace, convID); {
	case err == nil:
		opts.Address = p.Address
	case !errors.Is(err, ErrNotFound):
		return err
	}
	_, err = s.Send(ctx, convID, opts)
	return err
}

// holdKey waits until no other send delivers key, and then holds it until done.
func (s *Service) holdKey(ctx context.Context, key string) (done func(), err error) {
	for {
		s.sendMu.Lock()
		busy, ok := s.sending[key]
		if !ok {
			mine := make(chan struct{})
			s.sending[key] = mine
			s.sendMu.Unlock()
			return func() {
				s.sendMu.Lock()
				delete(s.sending, key)
				s.sendMu.Unlock()
				close(mine)
			}, nil
		}
		s.sendMu.Unlock()
		select {
		case <-busy:
		case <-ctx.Done():
			return nil, ctx.Err()
		}
	}
}

// storedMessage gives the message of a key. again reports that its delivery
// failed: the caller delivers it now, so the mark goes away.
func (s *Service) storedMessage(ctx context.Context, convID, key string) (msg Message, stored, again bool, err error) {
	if key == "" {
		return Message{}, false, false, nil
	}
	msg, stored, err = s.messageByIdem(ctx, convID, key)
	if err != nil || !stored {
		return Message{}, false, false, err
	}
	res, err := s.st.DB().ExecContext(ctx, `UPDATE conversation_messages SET undelivered=0 WHERE id=? AND undelivered=1`, msg.ID)
	if err != nil {
		return Message{}, false, false, err
	}
	n, err := res.RowsAffected()
	return msg, true, n > 0, err
}

// AppendUser stores one user row for the assistant session manager. The
// bool reports a duplicate idempotency key (plan 2026-09-26 D.2). A message
// whose delivery failed is no duplicate.
func (s *Service) AppendUser(ctx context.Context, convID string, in UserTurn) (Message, bool, error) {
	conv, err := s.Get(ctx, convID)
	if err != nil {
		return Message{}, false, err
	}
	if msg, stored, again, err := s.storedMessage(ctx, convID, in.IdempotencyKey); err != nil || stored {
		return msg, !again, err
	}
	msg, err := s.insertUserMessage(ctx, conv, SendOpts{
		Text: in.Text, Address: in.Address, IdempotencyKey: in.IdempotencyKey, Attachments: in.Attachments,
		audienceID: in.AudienceID, Sender: in.Sender, noJournal: in.NoJournal,
	}, in.Text)
	if err != nil {
		if uniqueViolation(err) && in.IdempotencyKey != "" {
			existing, ok, gerr := s.messageByIdem(ctx, convID, in.IdempotencyKey)
			if gerr == nil && ok {
				return existing, true, nil
			}
		}
		return Message{}, false, err
	}
	s.maybeAutoTitle(ctx, convID)
	msgs := []Message{msg}
	err = s.fillChannel(ctx, msgs)
	return msgs[0], false, err
}

// MarkUndelivered marks a message that reached nothing, so that a retry with its key delivers it.
func (s *Service) MarkUndelivered(ctx context.Context, messageID string) error {
	_, err := s.st.DB().ExecContext(ctx, `UPDATE conversation_messages SET undelivered=1 WHERE id=?`, messageID)
	return err
}

// AppendAssistant stores one assistant reply row of a session turn
// (plan 2026-09-26 D.6).
func (s *Service) AppendAssistant(ctx context.Context, convID string, turn int, text string) (Message, error) {
	conv, err := s.Get(ctx, convID)
	if err != nil {
		return Message{}, err
	}
	id, _, err := s.insertAssistantRow(ctx, conv, "", turn, text)
	if err != nil {
		return Message{}, err
	}
	return s.messageByID(ctx, id)
}

// AppendRunResult stores the result of one turn of a run that works outside
// the thread. A second call for the same turn writes nothing.
func (s *Service) AppendRunResult(ctx context.Context, convID, runID string, turn int, text string) error {
	conv, err := s.Get(ctx, convID)
	if err != nil {
		return err
	}
	_, _, err = s.insertAssistantRow(ctx, conv, runID, turn, text)
	return err
}

// insertAssistantRow stores one assistant row, its journal row, and the
// conversation update in one transaction. A duplicate (the same run or
// conversation and turn) writes nothing and reports false.
func (s *Service) insertAssistantRow(ctx context.Context, conv *Conversation, runID string, turn int, text string) (string, bool, error) {
	viewer := s.viewerOrLegacy(ctx, conv, nil)
	now := time.Now().UTC()
	nowStr := now.Format(time.RFC3339Nano)
	id := ulid.Make().String()
	inserted := false
	err := s.st.WithBusTx(ctx, func(tx *sql.Tx) error {
		res, err := tx.ExecContext(ctx, `INSERT INTO conversation_messages
			(id, conversation_id, role, text, run_id, turn_index, created_at, audience_id)
			VALUES (?,?,?,?,?,?,?,?)
			ON CONFLICT DO NOTHING`,
			id, conv.ID, RoleAssistant, text, store.NullStr(runID), turn, nowStr, viewer.ID)
		if err != nil {
			return err
		}
		if n, _ := res.RowsAffected(); n == 0 {
			return nil
		}
		inserted = true
		// The journal holds no reply of an app thread.
		if s.jr != nil && conv.OriginChannel != ChannelApp && strings.TrimSpace(text) != "" {
			e := journal.Entry{
				WorkspaceID: conv.Workspace, OwnerID: conv.journalOwner(), RunID: runID, ConversationID: conv.ID,
				Place: s.outPlace(ctx, conv, viewer), AudienceID: viewer.ID, Ref: id, Text: text, At: now,
			}
			if _, err := s.jr.AppendOutTx(ctx, tx, e); err != nil {
				return err
			}
		}
		if _, err := tx.ExecContext(ctx, `UPDATE conversations SET last_activity_at=?, updated_at=?, revision=revision+1,
			audience_id=COALESCE(NULLIF(?,''), audience_id) WHERE id=?`, nowStr, nowStr, viewer.ID, conv.ID); err != nil {
			return err
		}
		_, err = store.AppendInTx(tx, store.BusEvent{
			Topic: "conversation.updated", Entity: "conversation", EntityID: conv.ID, Action: "updated",
			Attrs: conv.attrs(),
		})
		return err
	})
	return id, inserted, err
}

// sentKey starts the idempotency key of a message that Trebi sent to the chat.
const sentKey = "outbox/"

// AppendSent stores a message that Trebi sent to a room of the conversation,
// for the people of that room. The row has no turn, so no reply path sends it
// again. A repeat writes nothing.
func (s *Service) AppendSent(ctx context.Context, convID, outboxID, text string, addr Address, sourceIDs []string) error {
	if strings.TrimSpace(text) == "" {
		return nil
	}
	conv, err := s.Get(ctx, convID)
	if err != nil {
		return err
	}
	audienceID := ""
	if s.aud != nil {
		if audienceID, err = s.windowAudience(ctx, conv, addr); err != nil {
			return err
		}
		audienceID = cmp.Or(audienceID, audience.Legacy)
	}
	nowStr := time.Now().UTC().Format(time.RFC3339Nano)
	id := ulid.Make().String()
	err = s.st.WithBusTx(ctx, func(tx *sql.Tx) error {
		res, err := tx.ExecContext(ctx, `INSERT INTO conversation_messages
			(id, conversation_id, role, instance, room, thread, text, idempotency_key, created_at, audience_id)
			VALUES (?,?,?,?,?,?,?,?,?,?) ON CONFLICT DO NOTHING`,
			id, conv.ID, RoleAssistant, addr.Instance, addr.Room, addr.Thread, text, sentKey+outboxID, nowStr, audienceID)
		if err != nil {
			return err
		}
		if n, _ := res.RowsAffected(); n == 0 {
			return nil
		}
		if _, err := tx.ExecContext(ctx, `UPDATE conversations SET last_activity_at=?, updated_at=?, revision=revision+1 WHERE id=?`,
			nowStr, nowStr, conv.ID); err != nil {
			return err
		}
		_, err = store.AppendInTx(tx, store.BusEvent{
			Topic: "conversation.updated", Entity: "conversation", EntityID: conv.ID, Action: "updated",
			Attrs: conv.attrs(),
		})
		return err
	})
	if err != nil {
		return fmt.Errorf("store sent message: %w", err)
	}
	return s.LinkSent(ctx, id, addr, sourceIDs)
}

// SentBefore gives the note for a session that has no recap: the messages that
// Trebi sent to the chat between the message and the user message or the turn
// before it. An empty messageID is a message that has no row. It leaves out
// each row that the viewer of the conversation may not read.
func (s *Service) SentBefore(ctx context.Context, convID, messageID string) string {
	msgs, err := s.sentBefore(ctx, convID, messageID)
	if err != nil {
		s.log.WarnContext(ctx, "sent messages", "conversation", convID, "err", err)
		return ""
	}
	if len(msgs) == 0 {
		return ""
	}
	texts := make([]string, len(msgs))
	for i, m := range msgs {
		texts[i] = m.Text
	}
	return "[trebi] Before this message, Trebi sent this to the chat:\n\n" + strings.Join(texts, "\n\n")
}

func (s *Service) sentBefore(ctx context.Context, convID, messageID string) ([]Message, error) {
	before, args := ``, []any{convID}
	if messageID != "" {
		before, args = ` AND id < ?`, append(args, messageID)
	}
	args = slices.Concat(args, args, []any{sentKey + "%"})
	q := `SELECT ` + msgCols + ` FROM conversation_messages WHERE conversation_id=?` + before + `
		AND id > COALESCE((SELECT MAX(id) FROM conversation_messages WHERE conversation_id=?` + before + `
			AND (role='user' OR turn_index IS NOT NULL)), '')
		AND role='assistant' AND idempotency_key LIKE ?`
	if s.aud != nil {
		conv, err := s.Get(ctx, convID)
		if err != nil {
			return nil, err
		}
		viewer, err := s.viewer(ctx, conv, nil)
		if err != nil {
			return nil, err
		}
		vis, err := s.aud.Visible(ctx, conv.Workspace, viewer)
		if err != nil {
			return nil, err
		}
		cond, vals := vis.Where("audience_id")
		q, args = q+` AND `+cond, append(args, vals...)
	}
	rows, err := s.st.DB().QueryContext(ctx, q+` ORDER BY id`, args...)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []Message
	for rows.Next() {
		m, err := scanMsg(rows)
		if err != nil {
			return nil, err
		}
		out = append(out, m)
	}
	return out, rows.Err()
}

// LastAssistantRow returns the newest assistant row up to turn.
func (s *Service) LastAssistantRow(ctx context.Context, convID string, turn int) (Message, error) {
	row := s.st.DB().QueryRowContext(ctx, `SELECT `+msgCols+`
		FROM conversation_messages
		WHERE conversation_id=? AND role=? AND turn_index IS NOT NULL AND turn_index <= ?
		ORDER BY id DESC LIMIT 1`, convID, RoleAssistant, turn)
	m, err := scanMsg(row)
	if errors.Is(err, sql.ErrNoRows) {
		return Message{}, ErrNotFound
	}
	return m, err
}

// MessagesAfter returns messages newer than afterID, ascending.
func (s *Service) MessagesAfter(ctx context.Context, convID, afterID string, limit int) ([]Message, error) {
	if limit <= 0 {
		limit = 50
	}
	rows, err := s.st.DB().QueryContext(ctx, `SELECT `+msgCols+`
		FROM conversation_messages
		WHERE conversation_id=? AND id > ? ORDER BY id LIMIT ?`, convID, afterID, limit)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := []Message{}
	for rows.Next() {
		m, err := scanMsg(rows)
		if err != nil {
			return nil, err
		}
		out = append(out, m)
	}
	return out, rows.Err()
}

// messageByID reads one row.
func (s *Service) messageByID(ctx context.Context, id string) (Message, error) {
	row := s.st.DB().QueryRowContext(ctx, `SELECT `+msgCols+` FROM conversation_messages WHERE id=?`, id)
	m, err := scanMsg(row)
	if errors.Is(err, sql.ErrNoRows) {
		return Message{}, ErrNotFound
	}
	if err != nil {
		return m, err
	}
	msgs := []Message{m}
	err = s.fillChannel(ctx, msgs)
	return msgs[0], err
}

// Delete removes one conversation, its messages, and its channels
// (plan 2026-09-26 F.2). The caller removes the session and event rows.
func (s *Service) Delete(ctx context.Context, convID string) error {
	conv, err := s.Get(ctx, convID)
	if err != nil {
		return err
	}
	_, err = s.st.AppendEntity(ctx, func(tx *sql.Tx) error {
		if _, err := tx.Exec(`DELETE FROM conversation_reactions WHERE conversation_id=?`, convID); err != nil {
			return err
		}
		if _, err := tx.Exec(`DELETE FROM conversation_message_refs WHERE message_id IN
			(SELECT id FROM conversation_messages WHERE conversation_id=?)`, convID); err != nil {
			return err
		}
		if _, err := tx.Exec(`DELETE FROM conversation_messages WHERE conversation_id=?`, convID); err != nil {
			return err
		}
		if s.jr != nil {
			if _, err := s.jr.ForgetTx(ctx, tx, journal.Forget{ConversationID: convID}); err != nil {
				return err
			}
		}
		if _, err := tx.Exec(`DELETE FROM conversation_channels WHERE conversation_id=?`, convID); err != nil {
			return err
		}
		if _, err := tx.Exec(`DELETE FROM channel_pointers WHERE conversation_id=?`, convID); err != nil {
			return err
		}
		_, err := tx.Exec(`DELETE FROM conversations WHERE id=?`, convID)
		return err
	}, store.BusEvent{
		Topic: "conversation.deleted", Entity: "conversation", EntityID: convID,
		Action: "deleted", Attrs: map[string]string{"workspace": conv.Workspace},
	})
	return err
}

func convFromWire(m wire.Message) Message {
	return Message{
		ID: m.ID, ConversationID: m.ConversationID, Role: m.Role,
		Address: Address{Connector: m.Connector, Instance: m.Instance, Room: m.Room, Thread: m.Thread}, Text: m.Text,
		TurnIndex: m.TurnIndex, IdempotencyKey: m.IdempotencyKey, Attachments: m.Attachments, Files: m.Files, CreatedAt: m.CreatedAt,
	}
}

func convFromWireAll(in []wire.Message) []Message {
	if len(in) == 0 {
		return nil
	}
	out := make([]Message, 0, len(in))
	for _, m := range in {
		out = append(out, convFromWire(m))
	}
	return out
}

// IngestAssistantTurns persists new assistant turns. Unique (run_id, turn_index) is idempotent.
func (s *Service) IngestAssistantTurns(ctx context.Context, runID, convID string, turns []IncomingTurn) (int, error) {
	return s.IngestAssistantTurnsAt(ctx, runID, convID, 0, turns)
}

// IngestAssistantTurnsAt is IngestAssistantTurns with turn_index = from+i.
// from is the count of previously consumed transcript turns (all roles).
func (s *Service) IngestAssistantTurnsAt(ctx context.Context, runID, convID string, from int, turns []IncomingTurn) (int, error) {
	if runID == "" || convID == "" {
		return 0, nil
	}
	conv, err := s.Get(ctx, convID)
	if err != nil {
		return 0, err
	}
	maxIdx := -1
	_ = s.st.DB().QueryRowContext(ctx,
		`SELECT COALESCE(MAX(turn_index), -1) FROM conversation_messages WHERE run_id=? AND turn_index IS NOT NULL`,
		runID).Scan(&maxIdx)
	n := 0
	for i, t := range turns {
		idx := from + i
		if idx <= maxIdx {
			continue
		}
		if t.Role != RoleAssistant || strings.TrimSpace(t.Text) == "" {
			continue
		}
		ok, err := s.insertAssistantTurn(ctx, conv, runID, idx, t.Text)
		if err != nil {
			return n, err
		}
		if ok {
			n++
		}
	}
	if n > 0 {
		s.maybeAutoTitle(ctx, convID)
	}
	return n, nil
}

// AppendSystem persists a system recap row (native compaction).
func (s *Service) AppendSystem(ctx context.Context, convID, text string) error {
	if convID == "" || strings.TrimSpace(text) == "" {
		return nil
	}
	conv, err := s.Get(ctx, convID)
	if err != nil {
		return err
	}
	viewer := s.viewerOrLegacy(ctx, conv, nil).ID
	nowStr := time.Now().UTC().Format(time.RFC3339Nano)
	id := ulid.Make().String()
	_, err = s.st.AppendEntity(ctx, func(tx *sql.Tx) error {
		if _, err := tx.Exec(`INSERT INTO conversation_messages
			(id, conversation_id, role, text, created_at, audience_id) VALUES (?,?,?,?,?,?)`,
			id, convID, RoleSystem, text, nowStr, viewer); err != nil {
			return err
		}
		_, err := tx.Exec(`UPDATE conversations SET updated_at=?, revision=revision+1,
			audience_id=COALESCE(NULLIF(?,''), audience_id) WHERE id=?`, nowStr, viewer, convID)
		return err
	}, store.BusEvent{
		Topic: "conversation.updated", Entity: "conversation", EntityID: convID, Action: "updated",
		Attrs: conv.attrs(),
	})
	return err
}

func (s *Service) insertUserMessage(ctx context.Context, conv *Conversation, opts SendOpts, text string) (Message, error) {
	now := time.Now().UTC()
	nowStr := now.Format(time.RFC3339Nano)
	msg := Message{
		ID: ulid.Make().String(), ConversationID: conv.ID, Role: RoleUser,
		Address: opts.Address, Text: text,
		IdempotencyKey: opts.IdempotencyKey, HopID: opts.HopID, CreatedAt: now,
	}
	msg.Attachments, msg.Files = opts.Attachments.Split()
	viewer := s.viewerOrLegacy(ctx, conv, &opts.Address).ID
	rowAudience := viewer
	if s.aud != nil {
		rowAudience = cmp.Or(opts.audienceID, viewer)
	}
	_, err := s.st.AppendEntity(ctx, func(tx *sql.Tx) error {
		if _, err := tx.Exec(`INSERT INTO conversation_messages
			(id, conversation_id, role, connector, instance, room, thread, text, idempotency_key, hop_id, created_at, attachments, audience_id)
			VALUES (?,?,?,?,?,?,?,?,?,?,?,?,?)`,
			msg.ID, conv.ID, RoleUser, opts.Connector, opts.Instance, opts.Room, opts.Thread, text,
			store.NullStr(opts.IdempotencyKey), opts.HopID, nowStr, strings.Join(opts.Attachments.IDs(), ","), rowAudience); err != nil {
			return err
		}
		if opts.Connector != "" && opts.Room != "" {
			if err := writePointer(tx, conv.Workspace, opts.Address, conv.ID, nowStr); err != nil {
				return err
			}
		}
		if s.jr != nil && !opts.noJournal && text != "" {
			if _, err := s.jr.AppendTx(ctx, tx, s.userEntry(conv, opts, msg, rowAudience)); err != nil {
				return err
			}
		}
		_, err := tx.Exec(`UPDATE conversations SET last_activity_at=?, updated_at=?, revision=revision+1,
			audience_id=COALESCE(NULLIF(?,''), audience_id) WHERE id=?`, nowStr, nowStr, viewer, conv.ID)
		return err
	}, store.BusEvent{
		Topic: "conversation.updated", Entity: "conversation", EntityID: conv.ID, Action: "updated",
		Attrs: conv.attrs(),
	})
	return msg, err
}

// userEntry is the journal row of a user message: the channel room and its
// sender, or the UI place and the admins.
func (s *Service) userEntry(conv *Conversation, opts SendOpts, msg Message, audienceID string) journal.Entry {
	e := journal.Entry{
		WorkspaceID: conv.Workspace, OwnerID: conv.journalOwner(), Kind: journal.KindMessage, Dir: journal.DirIn,
		ConversationID: conv.ID, Person: opts.Sender, AudienceID: audienceID, Ref: msg.ID, Text: msg.Text, At: msg.CreatedAt,
	}
	if a := opts.normal(); a.Room != "" && uiWindow(a) == 0 {
		e.Place = audience.Place{Instance: a.Instance, Room: a.Room}
	} else {
		e.Place = audience.UIPlace(conv.ID)
		e.Person = cmp.Or(e.Person, string(audience.Admins))
	}
	return e
}

func (s *Service) deliver(ctx context.Context, conv *Conversation, m runs.ChatMessage) (delivery, runID, queueID string, err error) {
	live := s.joinable(ctx, conv)
	if live != nil {
		in := m
		in.Text = strings.TrimSpace(m.Text + "\n\n" + s.SentBefore(ctx, conv.ID, m.ID))
		_, ierr := s.runs.SendChat(ctx, live.ID, in)
		if ierr == nil {
			return DeliveryInjected, live.ID, "", nil
		}
		if live.PaneSession != "" && live.Harness != "fake" && !errors.Is(ierr, runs.ErrNotRunning) {
			s.log.Info("inject failed", "run_id", live.ID, "err", ierr)
			return "", "", "", ierr
		}
	}
	if s.queue == nil || s.ws == nil {
		return DeliveryQueued, "", "", nil
	}
	// A new run reads the images from their paths.
	qid, err := s.enqueueWake(ctx, conv, m.Attachments.Inline(m.Text))
	if err != nil {
		return "", "", "", err
	}
	return DeliveryQueued, "", qid, nil
}

// ChatHandlers finds the job that replies in the chat of a conversation.
type ChatHandlers interface {
	HandlerJob(ctx context.Context, conv *Conversation) (jobID, jobName string, ok bool)
}

// BindChatHandlers sets the lookup that sends app messages of a chat to the
// job that replies in it. Nil sends them all to the operator.
func (s *Service) BindChatHandlers(h ChatHandlers) {
	s.handlers = h
}

// handlerJob returns the job that replies in the chat of conv, if any.
func (s *Service) handlerJob(ctx context.Context, conv *Conversation) (jobID, jobName string, ok bool) {
	if s.handlers == nil {
		return "", "", false
	}
	return s.handlers.HandlerJob(ctx, conv)
}

func (s *Service) liveRun(ctx context.Context, conv *Conversation) *runs.Run {
	if s.runs == nil {
		return nil
	}
	kind := runs.KindAgent
	if _, _, ok := s.handlerJob(ctx, conv); ok {
		kind = runs.KindJob
	}
	live, err := s.runs.FindLive(ctx, conv.Workspace, kind, conv.Key)
	if err != nil {
		return nil
	}
	return live
}

// joinable gives the live run that takes the next message of conv: a run with
// the same Power, or a run that waits for a person. The message can be the
// answer that it waits for.
func (s *Service) joinable(ctx context.Context, conv *Conversation) *runs.Run {
	live := s.liveRun(ctx, conv)
	if live == nil || live.Power == conv.Power || s.runs.SessionState(live.ID) == runs.SessionWaiting {
		return live
	}
	return nil
}

func (s *Service) enqueueWake(ctx context.Context, conv *Conversation, text string) (string, error) {
	if s.queue == nil {
		return "", fmt.Errorf("%w: queue not bound", ErrValidation)
	}
	// The raw text rides the queue; dispatch composes the wake with a fresh
	// recap (Part F.3). item.Prompt is the wake message.
	item := s.wakeItem(ctx, conv)
	item.Prompt = text
	if err := s.queue.Enqueue(ctx, item); err != nil {
		s.log.Warn("enqueue wake", "conversation", conv.ID, "error", err)
		return "", err
	}
	return item.ID, nil
}

// wakeItem is the queue row that wakes the agent of a chat.
func (s *Service) wakeItem(ctx context.Context, conv *Conversation) *dispatch.QueueItem {
	item := &dispatch.QueueItem{
		Connector:       ConnectorConversation,
		WorkspaceID:     conv.Workspace,
		JobID:           conv.OperatorID,
		JobName:         conv.OperatorName,
		Kind:            runs.KindAgent,
		ConversationKey: conv.Key,
		Status:          dispatch.QueuePending,
	}
	if jobID, jobName, ok := s.handlerJob(ctx, conv); ok {
		// The job that replies in the chat also answers in the app.
		item.Kind, item.JobID, item.JobName = runs.KindJob, jobID, jobName
	}
	return item
}

// PendingWakes gives the queue rows of each agent chat that wait for a run,
// newest first.
func (s *Service) PendingWakes(ctx context.Context, list []Conversation) (map[string][]dispatch.QueueItem, error) {
	out := map[string][]dispatch.QueueItem{}
	if s.queue == nil {
		return out, nil
	}
	rows, err := s.queue.List(ctx, dispatch.ListOpts{Status: string(dispatch.QueuePending), Limit: 1000})
	if err != nil {
		return nil, fmt.Errorf("pending wakes: %w", err)
	}
	for i := range list {
		c := &list[i]
		for _, it := range rows {
			if c.OperatorID == "" || it.WorkspaceID != c.Workspace || it.ConversationKey != c.Key {
				continue
			}
			if it.JobID != c.OperatorID {
				if job, _, ok := s.handlerJob(ctx, c); !ok || it.JobID != job {
					continue
				}
			}
			out[c.ID] = append(out[c.ID], it)
		}
	}
	return out, nil
}

// Stop ends the current work of an agent chat: it removes the queued wakes
// and stops the turn of the live run.
func (s *Service) Stop(ctx context.Context, conv *Conversation) error {
	wakes, err := s.PendingWakes(ctx, []Conversation{*conv})
	if err != nil {
		return err
	}
	stopped := false
	for _, it := range wakes[conv.ID] {
		switch err := s.queue.Cancel(ctx, it.ID); {
		case err == nil:
			stopped = true
		case !errors.Is(err, dispatch.ErrDone) && !errors.Is(err, dispatch.ErrNotFound):
			return fmt.Errorf("cancel wake %s: %w", it.ID, err)
		}
	}
	// liveRun also finds a run that idles in its keep-alive.
	if live := s.liveRun(ctx, conv); live != nil {
		if state := s.runs.SessionState(live.ID); state == runs.SessionRunning || state == runs.SessionWaiting {
			switch err := s.runs.Interrupt(ctx, live.ID); {
			case err == nil:
				stopped = true
			case !errors.Is(err, runs.ErrNotRunning):
				return err
			}
		}
	}
	if !stopped {
		return ErrNothingRuns
	}
	return nil
}

// ReadNow stops the running step of an agent chat, so that the agent reads the
// messages that wait.
func (s *Service) ReadNow(ctx context.Context, conv *Conversation) error {
	live := s.liveRun(ctx, conv)
	if live == nil {
		return ErrNothingUnread
	}
	err := s.runs.ReadNow(ctx, live.ID)
	if errors.Is(err, runs.ErrNotRunning) || errors.Is(err, runs.ErrNothingUnread) {
		return ErrNothingUnread
	}
	return err
}

// Requeue wakes the agent of a run that ended with the messages that it did
// not read.
func (s *Service) Requeue(ctx context.Context, run *runs.Run, list []runs.Pending) error {
	conv, err := s.Get(ctx, run.ConversationID)
	if err != nil {
		return err
	}
	texts := make([]string, len(list))
	for i, p := range list {
		if texts[i], err = s.PendingText(ctx, p); err != nil {
			return err
		}
	}
	_, err = s.enqueueWake(ctx, conv, strings.Join(texts, "\n\n"))
	return err
}

// PendingText is the text of p with the paths of its files. After a daemon
// restart only the row of the message knows the files.
func (s *Service) PendingText(ctx context.Context, p runs.Pending) (string, error) {
	if len(p.Attachments) > 0 || s.uploads == nil {
		return p.Attachments.Inline(p.Text), nil
	}
	var ids string
	err := s.st.DB().QueryRowContext(ctx, `SELECT attachments FROM conversation_messages WHERE id=?`, p.MessageID).Scan(&ids)
	if err != nil && !errors.Is(err, sql.ErrNoRows) {
		return "", err
	}
	if ids == "" {
		return p.Text, nil
	}
	known, err := s.uploads.ByID(ctx, strings.Split(ids, ",")...)
	if err != nil {
		return "", err
	}
	atts := make(uploads.Attachments, 0, len(known))
	for id := range strings.SplitSeq(ids, ",") {
		if a, ok := known[id]; ok {
			atts = append(atts, a)
		}
	}
	return atts.Inline(p.Text), nil
}

// Working gives the state of each busy chat of list: queued, working, or
// waiting.
func (s *Service) Working(ctx context.Context, list []Conversation) (map[string]runs.WorkState, error) {
	wakes, err := s.PendingWakes(ctx, list)
	if err != nil {
		return nil, err
	}
	out := map[string]runs.WorkState{}
	for id := range wakes {
		out[id] = runs.WorkQueued
	}
	if s.runs == nil {
		return out, nil
	}
	live, err := s.runs.List(ctx, runs.ListOpts{Status: string(runs.StatusRunning), Limit: 1000})
	if err != nil {
		return nil, fmt.Errorf("live runs of chats: %w", err)
	}
	for _, r := range live {
		if !slices.ContainsFunc(list, func(c Conversation) bool { return c.ID == r.ConversationID }) {
			continue
		}
		switch s.runs.SessionState(r.ID) {
		case runs.SessionIdle: // a keep-alive run waits for the next message
		case runs.SessionWaiting:
			out[r.ConversationID] = runs.WorkWaiting
		default:
			out[r.ConversationID] = runs.WorkWorking
		}
	}
	return out, nil
}

// HopSend is one agent chain message: an ask or a hand-off.
type HopSend struct {
	Workspace  string
	OperatorID string // the target agent
	Address    Address
	Text       string // the composed message
	HopID      string
	TraceID    string
	// FromRunID is the run that sends the hop. The message takes its
	// viewer; empty takes the viewer of the pair conversation.
	FromRunID string
}

// HopResult is the outcome of SendHop. RunID is set when the message went
// into a live run of the same chain.
type HopResult struct {
	SendResult
	ConversationID string
	Turn           int
}

// SendHop writes a chain message into the pair conversation and delivers it.
// It injects into the live run of the lane only when the open turn of that
// run is in the same chain. Else it queues a wake that carries the hop.
func (s *Service) SendHop(ctx context.Context, o HopSend) (*HopResult, error) {
	text := strings.TrimSpace(o.Text)
	if text == "" {
		return nil, fmt.Errorf("%w: text is required", ErrValidation)
	}
	convID, err := s.EnsureForChannel(ctx, o.Workspace, o.OperatorID, o.Address)
	if err != nil {
		return nil, err
	}
	conv, err := s.Get(ctx, convID)
	if err != nil {
		return nil, err
	}
	msg, err := s.insertUserMessage(ctx, conv, SendOpts{
		Text: text, Address: o.Address, HopID: o.HopID, audienceID: s.senderViewer(ctx, o), Sender: s.hopSender(ctx, o),
	}, text)
	if err != nil {
		return nil, err
	}
	res := &HopResult{SendResult: SendResult{Message: msg}, ConversationID: convID}
	if live := s.joinable(ctx, conv); live != nil && s.sameTrace(ctx, live, o.TraceID) {
		if _, err := s.runs.SendChat(ctx, live.ID, runs.ChatMessage{ID: msg.ID, Text: text}); err == nil {
			res.Delivery, res.RunID, res.Turn = DeliveryInjected, live.ID, live.TurnCount
			return res, nil
		}
	}
	if s.queue == nil {
		return nil, fmt.Errorf("%w: queue not bound", ErrValidation)
	}
	item := &dispatch.QueueItem{
		Connector:       dispatch.ConnectorChain,
		WorkspaceID:     conv.Workspace,
		JobID:           conv.OperatorID,
		JobName:         conv.OperatorName,
		Kind:            runs.KindAgent,
		ConversationKey: conv.Key,
		Prompt:          text,
		TraceID:         o.TraceID,
		HopID:           o.HopID,
		Status:          dispatch.QueuePending,
	}
	if err := s.queue.Enqueue(ctx, item); err != nil {
		return nil, err
	}
	res.Delivery, res.QueueID = DeliveryQueued, item.ID
	return res, nil
}

// senderViewer returns the viewer id of the run that sends a hop, or "".
// The pair room takes the people of that viewer, so the replies in the
// pair conversation stay with the same people.
func (s *Service) senderViewer(ctx context.Context, o HopSend) string {
	if o.FromRunID == "" || s.runs == nil || s.aud == nil {
		return ""
	}
	run, err := s.runs.Get(ctx, o.FromRunID)
	if err != nil {
		s.log.WarnContext(ctx, "hop sender", "run_id", o.FromRunID, "err", err)
		return audience.Legacy
	}
	v, err := s.runs.ViewerOf(ctx, run)
	if err != nil || v.ID == "" {
		s.log.WarnContext(ctx, "hop sender viewer", "run_id", o.FromRunID, "err", err)
		return audience.Legacy
	}
	a := o.Address.normal()
	if _, err := s.aud.Stamp(ctx, audience.Place{Instance: a.Instance, Room: a.Room}, v.Members); err != nil {
		s.log.WarnContext(ctx, "hop room audience", "room", a.Room, "err", err)
	}
	return v.ID
}

// hopSender is the agent of the run that sends a hop, or "".
func (s *Service) hopSender(ctx context.Context, o HopSend) string {
	if o.FromRunID == "" || s.runs == nil {
		return ""
	}
	run, err := s.runs.Get(ctx, o.FromRunID)
	if err != nil {
		return ""
	}
	return run.JobID
}

// sameTrace reports whether the open turn of run is in the chain traceID.
func (s *Service) sameTrace(ctx context.Context, run *runs.Run, traceID string) bool {
	t, err := s.runs.Turn(ctx, run.ID, run.TurnCount)
	return err == nil && t.TraceID == traceID
}

// TurnReply returns the newest assistant text of a run in a conversation
// that came in at or after since. It is "" when the turn wrote no text.
func (s *Service) TurnReply(ctx context.Context, convID, runID string, since time.Time) (string, error) {
	var text string
	err := s.st.DB().QueryRowContext(ctx, `SELECT text FROM conversation_messages
		WHERE conversation_id=? AND role='assistant' AND run_id=? AND turn_index IS NOT NULL AND created_at>=?
		ORDER BY turn_index DESC, id DESC LIMIT 1`,
		convID, runID, since.UTC().Format(time.RFC3339Nano)).Scan(&text)
	if errors.Is(err, sql.ErrNoRows) {
		return "", nil
	}
	return strings.TrimSpace(text), err
}

func (s *Service) insertAssistantTurn(ctx context.Context, conv *Conversation, runID string, turnIndex int, text string) (bool, error) {
	_, ok, err := s.insertAssistantRow(ctx, conv, runID, turnIndex, text)
	return ok, err
}

// maybeAutoTitle sets an empty title from the first user message
// (plan 2026-09-26 E). It runs as soon as that message exists, before any
// assistant reply, and it never overwrites a title the user set.
func (s *Service) maybeAutoTitle(ctx context.Context, convID string) {
	conv, err := s.Get(ctx, convID)
	if err != nil || strings.TrimSpace(conv.Title) != "" {
		return
	}
	text, err := s.firstUserText(ctx, convID)
	if err != nil || strings.TrimSpace(text) == "" {
		return
	}
	title := deriveTitle(text)
	_, _ = s.Patch(ctx, convID, PatchOpts{Title: &title, Revision: conv.Revision})
}

// firstUserText returns the text of the oldest user row. An empty result
// with a nil error means the conversation has no user row yet.
func (s *Service) firstUserText(ctx context.Context, convID string) (string, error) {
	var text string
	err := s.st.DB().QueryRowContext(ctx,
		`SELECT text FROM conversation_messages WHERE conversation_id=? AND role=? ORDER BY id LIMIT 1`,
		convID, RoleUser).Scan(&text)
	if errors.Is(err, sql.ErrNoRows) {
		return "", nil
	}
	if err != nil {
		return "", err
	}
	return text, nil
}

// lastMessages returns the newest n rows of a conversation that vis lets
// the reader see, oldest first. A nil vis keeps all.
func (s *Service) lastMessages(ctx context.Context, convID string, n int, vis *audience.Visibility) ([]Message, error) {
	q := `SELECT ` + msgCols + ` FROM conversation_messages WHERE conversation_id=?`
	args := []any{convID}
	if vis != nil {
		cond, vals := vis.Where("audience_id")
		q += ` AND ` + cond
		args = append(args, vals...)
	}
	rows, err := s.st.DB().QueryContext(ctx, q+` ORDER BY id DESC LIMIT ?`, append(args, n)...)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var rev []Message
	for rows.Next() {
		m, err := scanMsg(rows)
		if err != nil {
			return nil, err
		}
		rev = append(rev, m)
	}
	if err := rows.Err(); err != nil {
		return nil, err
	}
	for i, j := 0, len(rev)-1; i < j; i, j = i+1, j-1 {
		rev[i], rev[j] = rev[j], rev[i]
	}
	return rev, nil
}

func (s *Service) messageByIdem(ctx context.Context, convID, key string) (Message, bool, error) {
	row := s.st.DB().QueryRowContext(ctx,
		`SELECT `+msgCols+` FROM conversation_messages WHERE conversation_id=? AND idempotency_key=?`,
		convID, key)
	m, err := scanMsg(row)
	if errors.Is(err, sql.ErrNoRows) {
		return Message{}, false, nil
	}
	if err != nil {
		return Message{}, false, err
	}
	msgs := []Message{m}
	err = s.fillFiles(ctx, msgs)
	return msgs[0], true, err
}

// LastUserMessage returns the newest user message on one conversation, or the
// reaction that the agent got after it, which has its place and its sentence.
// It gives nil when the conversation has neither.
func (s *Service) LastUserMessage(ctx context.Context, conversationID string) (*Message, error) {
	row := s.st.DB().QueryRowContext(ctx,
		`SELECT `+msgCols+` FROM conversation_messages WHERE conversation_id=? AND role='user' ORDER BY id DESC LIMIT 1`,
		conversationID)
	m, err := scanMsg(row)
	found := err == nil
	if err != nil && !errors.Is(err, sql.ErrNoRows) {
		return nil, err
	}
	note, ok, err := s.lastReaction(ctx, conversationID)
	if err != nil {
		return nil, err
	}
	if ok && (!found || note.ID > m.ID) {
		return note.message(conversationID), nil
	}
	if !found {
		return nil, nil
	}
	return &m, nil
}

// AssistantRowsAfter returns the assistant rows written after userMsgID in
// one conversation, in id order. runID picks the run rows; an empty runID
// picks the assistant session rows.
func (s *Service) AssistantRowsAfter(ctx context.Context, convID, runID, userMsgID string) ([]Message, error) {
	rows, err := s.st.DB().QueryContext(ctx,
		`SELECT `+msgCols+` FROM conversation_messages
		WHERE conversation_id=? AND role='assistant' AND (run_id = ? OR (? = '' AND run_id IS NULL))
		AND turn_index IS NOT NULL AND id > ?
		ORDER BY id`,
		convID, runID, runID, userMsgID)
	if err != nil {
		return nil, fmt.Errorf("assistant rows of %s: %w", convID, err)
	}
	defer rows.Close()
	var out []Message
	for rows.Next() {
		m, err := scanMsg(rows)
		if err != nil {
			return nil, fmt.Errorf("assistant rows of %s: %w", convID, err)
		}
		out = append(out, m)
	}
	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("assistant rows of %s: %w", convID, err)
	}
	return out, nil
}

// ReplyText returns the assistant text written after userMsgID, joined in id
// order. msg is the last text row: its turn index is the email covered_turn.
// ok is false when no text follows the user message.
func (s *Service) ReplyText(ctx context.Context, convID, runID, userMsgID string) (msg Message, text string, ok bool, err error) {
	rows, err := s.AssistantRowsAfter(ctx, convID, runID, userMsgID)
	if err != nil {
		return Message{}, "", false, err
	}
	var parts []string
	for _, m := range rows {
		if strings.TrimSpace(m.Text) == "" {
			continue
		}
		parts = append(parts, m.Text)
		msg = m
	}
	if len(parts) == 0 {
		return Message{}, "", false, nil
	}
	return msg, strings.Join(parts, "\n\n"), true, nil
}

// LastAssistantTurn returns the run's newest assistant row on one
// conversation, or the newest assistant session row when runID is empty.
func (s *Service) LastAssistantTurn(ctx context.Context, conversationID, runID string) (*Message, error) {
	row := s.st.DB().QueryRowContext(ctx,
		`SELECT `+msgCols+` FROM conversation_messages
		WHERE conversation_id=? AND role='assistant' AND (run_id = ? OR (? = '' AND run_id IS NULL))
		AND turn_index IS NOT NULL
		ORDER BY turn_index DESC, id DESC LIMIT 1`,
		conversationID, runID, runID)
	m, err := scanMsg(row)
	if errors.Is(err, sql.ErrNoRows) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	return &m, nil
}

// scanMsg reads one row. Attachments has the ids of all its files; fillFiles
// splits them.
func scanMsg(row convScanner) (Message, error) {
	var m Message
	var turn sql.NullInt64
	var created, atts string
	err := row.Scan(&m.ID, &m.ConversationID, &m.Role, &m.Connector, &m.Instance, &m.Room, &m.Thread,
		&m.Text, &m.RunID, &turn, &m.IdempotencyKey, &m.HopID, &created, &atts)
	if err != nil {
		return m, err
	}
	if atts != "" {
		m.Attachments = strings.Split(atts, ",")
	}
	if turn.Valid {
		i := int(turn.Int64)
		m.TurnIndex = &i
	}
	m.CreatedAt = parseTime(created)
	return m, nil
}

func deriveTitle(text string) string {
	text = strings.TrimSpace(text)
	if i := strings.IndexByte(text, '\n'); i >= 0 {
		text = strings.TrimSpace(text[:i])
	}
	if utf8.RuneCountInString(text) <= titleMaxRunes {
		return text
	}
	runes := []rune(text)
	return string(runes[:titleMaxRunes]) + "…"
}
