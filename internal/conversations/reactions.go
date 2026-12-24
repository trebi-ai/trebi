package conversations

import (
	"cmp"
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"strings"
	"time"
	"unicode"

	"github.com/oklog/ulid/v2"

	"github.com/trebi-ai/trebi/internal/audience"
	"github.com/trebi-ai/trebi/internal/dispatch"
	"github.com/trebi-ai/trebi/internal/store"
)

const (
	// ReactorOwner is the key of the owner of this machine and of the assistant.
	ReactorOwner = "owner"

	// reactionWait lets a person change a reaction before the agent gets it.
	reactionWait = 3 * time.Second
	maxEmojiLen  = 64
)

// Reaction is the one emoji of a person or an agent on a message.
type Reaction struct {
	Emoji string    `json:"emoji"`
	Name  string    `json:"name"`
	Mine  bool      `json:"mine"`
	At    time.Time `json:"at"`
}

// Reactor is who reacts in Trebi. Who is owner, person:<name>, or agent:<id>;
// it is not on the wire.
type Reactor struct {
	Who, Name string
	// OnChannel marks a reaction that the account of the channel shows.
	OnChannel bool
	// Visible keeps the messages that the reader may see; nil keeps all.
	Visible *audience.Visibility
}

// PersonReactor is the reaction key of a person who is not the owner.
func PersonReactor(name string) string { return "person:" + strings.ToLower(name) }

// AccountChange is the change of the one reaction that the account of a channel
// shows on a message. Equal values need no call.
type AccountChange struct{ Before, After string }

// ReactResult is the effect of one reaction in Trebi.
type ReactResult struct {
	Message Message
	Account AccountChange
	// Added is the id of a new or changed reaction. It is empty for a removal
	// and for the same emoji.
	Added string
}

// ChannelReaction is a reaction to a message that a channel knows by its id.
type ChannelReaction struct {
	Instance, MessageID string
	// Identity and Name are the person on the channel. Own marks the account
	// of the connection, and Agent the agent that reacted with it.
	Identity, Name, Agent string
	Own                   bool
	Emoji                 string
	// Removed takes the reaction away. An empty emoji takes each emoji.
	Removed bool
	At      time.Time
}

// reactionRow is one row of conversation_reactions. An empty emoji removes it.
type reactionRow struct {
	message, conversation, who, name, emoji string
	onChannel                               bool
	at                                      time.Time
}

// put writes the row and gives the id of a new or changed reaction.
func (r reactionRow) put(ctx context.Context, tx *sql.Tx) (string, error) {
	if r.emoji == "" {
		_, err := tx.ExecContext(ctx, `DELETE FROM conversation_reactions WHERE message_id=? AND who=?`, r.message, r.who)
		return "", err
	}
	var old string
	err := tx.QueryRowContext(ctx, `SELECT emoji FROM conversation_reactions WHERE message_id=? AND who=?`,
		r.message, r.who).Scan(&old)
	if err != nil && !errors.Is(err, sql.ErrNoRows) {
		return "", err
	}
	if old == r.emoji {
		return "", nil
	}
	id := ulid.Make().String()
	_, err = tx.ExecContext(ctx, `INSERT OR REPLACE INTO conversation_reactions
		(id, message_id, conversation_id, who, name, emoji, on_channel, created_at) VALUES (?,?,?,?,?,?,?,?)`,
		id, r.message, r.conversation, r.who, r.name, r.emoji, r.onChannel, r.at.UTC().Format(time.RFC3339Nano))
	return id, err
}

// React sets the reaction of a person on one message, or removes it with an
// empty emoji.
func (s *Service) React(ctx context.Context, convID, messageID string, by Reactor, emoji string) (ReactResult, error) {
	var res ReactResult
	if emoji != "" && !isEmoji(emoji) {
		return res, fmt.Errorf("%w: a reaction is one emoji", ErrValidation)
	}
	q := `SELECT ` + msgCols + ` FROM conversation_messages WHERE id=? AND conversation_id=? AND ` + spokenSQL
	args := []any{messageID, convID}
	if by.Visible != nil {
		cond, vals := by.Visible.Where("audience_id")
		q += ` AND ` + cond
		args = append(args, vals...)
	}
	m, err := scanMsg(s.st.DB().QueryRowContext(ctx, q, args...))
	if errors.Is(err, sql.ErrNoRows) {
		return res, ErrNotFound
	}
	if err != nil {
		return res, err
	}
	row := reactionRow{
		message: messageID, conversation: convID, who: by.Who, name: by.Name, emoji: emoji,
		onChannel: by.OnChannel, at: time.Now(),
	}
	err = s.update(ctx, convID, func(tx *sql.Tx) error {
		var err error
		if res.Account.Before, err = accountEmoji(ctx, tx, messageID); err != nil {
			return err
		}
		if res.Added, err = row.put(ctx, tx); err != nil {
			return err
		}
		res.Account.After, err = accountEmoji(ctx, tx, messageID)
		return err
	})
	if err != nil {
		return res, fmt.Errorf("react: %w", err)
	}
	msgs := []Message{m}
	if err := s.fillReactions(ctx, msgs, by.Who); err != nil {
		return res, err
	}
	err = s.fillChannel(ctx, msgs)
	res.Message = msgs[0]
	return res, err
}

// accountEmoji is the newest reaction on a message that belongs to the account
// of the channel.
func accountEmoji(ctx context.Context, tx *sql.Tx, messageID string) (string, error) {
	var emoji string
	err := tx.QueryRowContext(ctx, `SELECT emoji FROM conversation_reactions
		WHERE message_id=? AND on_channel=1 ORDER BY id DESC LIMIT 1`, messageID).Scan(&emoji)
	if errors.Is(err, sql.ErrNoRows) {
		return "", nil
	}
	return emoji, err
}

// RecordReaction is ReactTx in its own transaction.
func (s *Service) RecordReaction(ctx context.Context, r ChannelReaction) error {
	return s.st.WithBusTx(ctx, func(tx *sql.Tx) error { return s.ReactTx(ctx, tx, r) })
}

// ReactTx stores a reaction of a channel on the chat message of its channel
// id, in the transaction of the event. A message that no chat has stores
// nothing. The caller holds the bus lock.
func (s *Service) ReactTx(ctx context.Context, tx *sql.Tx, r ChannelReaction) error {
	if !r.Removed && !isEmoji(r.Emoji) {
		return nil // a picture of a server has no emoji
	}
	var msgID, convID, workspace, origin string
	var revision int64
	err := tx.QueryRowContext(ctx, `SELECT m.id, c.id, c.workspace_id, c.origin_channel, c.revision
		FROM conversation_messages m JOIN conversations c ON c.id=m.conversation_id
		WHERE m.id = COALESCE(
			(SELECT message_id FROM conversation_message_refs WHERE instance=?1 AND source_id=?2),
			(SELECT u.id FROM events e JOIN conversation_messages u ON u.idempotency_key=e.id AND u.instance=e.instance
				WHERE e.instance=?1 AND e.source_id=?2 LIMIT 1))`, r.Instance, r.MessageID).
		Scan(&msgID, &convID, &workspace, &origin, &revision)
	if errors.Is(err, sql.ErrNoRows) {
		return nil
	}
	if err != nil {
		return fmt.Errorf("reaction message: %w", err)
	}
	row, err := s.channelRow(ctx, tx, workspace, r)
	if err != nil {
		return err
	}
	row.message, row.conversation = msgID, convID
	if r.Removed {
		_, err = tx.ExecContext(ctx, `DELETE FROM conversation_reactions WHERE message_id=?1 AND who=?2 AND (?3 = '' OR emoji=?3)`,
			msgID, row.who, r.Emoji)
	} else {
		_, err = row.put(ctx, tx)
	}
	if err != nil {
		return fmt.Errorf("write reaction: %w", err)
	}
	_, err = store.AppendInTx(tx, store.BusEvent{
		Topic: "conversation.updated", Entity: "conversation", EntityID: convID, Action: "updated",
		Revision: revision, Attrs: map[string]string{"channel": origin},
	})
	return err
}

// channelRow names the person behind a channel reaction. The account of a
// connection is the person with that contact, else the owner.
func (s *Service) channelRow(ctx context.Context, tx *sql.Tx, workspace string, r ChannelReaction) (reactionRow, error) {
	row := reactionRow{name: r.Name, emoji: r.Emoji, at: r.At, onChannel: r.Own || r.Agent != ""}
	if r.Agent != "" {
		row.who = "agent:" + r.Agent
		return row, nil
	}
	member := audience.ChannelMember(r.Instance, r.Identity)
	linked := ""
	if s.aud != nil {
		people, err := s.aud.People(ctx, workspace)
		if err != nil {
			return row, err
		}
		linked = people.Name(member)
	}
	if r.Own {
		owner := ""
		if s.owner != nil {
			owner = s.owner()
		}
		if linked == "" || strings.EqualFold(linked, owner) {
			row.who, row.name = ReactorOwner, owner
		} else {
			row.who, row.name = PersonReactor(linked), linked
		}
		return row, nil
	}
	row.who, row.name = string(member), cmp.Or(r.Name, linked)
	if row.name == "" {
		// A direct chat of Discord reports no name with a reaction.
		err := tx.QueryRowContext(ctx, `SELECT sender FROM events WHERE instance=? AND identity=? AND sender<>identity
			ORDER BY id DESC LIMIT 1`, r.Instance, r.Identity).Scan(&row.name)
		if err != nil && !errors.Is(err, sql.ErrNoRows) {
			return row, fmt.Errorf("reaction sender: %w", err)
		}
	}
	return row, nil
}

func (s *Service) fillReactions(ctx context.Context, msgs []Message, who string) error {
	if len(msgs) == 0 {
		return nil
	}
	rows := map[string]int{}
	args := make([]any, len(msgs))
	for i, m := range msgs {
		rows[m.ID], args[i] = i, m.ID
	}
	res, err := s.st.DB().QueryContext(ctx, `SELECT message_id, who, name, emoji, created_at FROM conversation_reactions
		WHERE message_id IN (?`+strings.Repeat(",?", len(args)-1)+`) ORDER BY id`, args...)
	if err != nil {
		return fmt.Errorf("read reactions: %w", err)
	}
	defer res.Close()
	for res.Next() {
		var id, key, at string
		var r Reaction
		if err := res.Scan(&id, &key, &r.Name, &r.Emoji, &at); err != nil {
			return err
		}
		r.Mine, r.At = key == who, parseTime(at)
		msgs[rows[id]].Reactions = append(msgs[rows[id]].Reactions, r)
	}
	return res.Err()
}

// LinkSent keeps the channel ids of an answer, so a reaction to one of them
// finds it. addr is the place that the answer went to.
func (s *Service) LinkSent(ctx context.Context, messageID string, addr Address, sourceIDs []string) error {
	for _, id := range sourceIDs {
		if _, err := s.st.DB().ExecContext(ctx, `INSERT OR REPLACE INTO conversation_message_refs
			(instance, source_id, message_id, room, thread) SELECT ?, ?, id, ?, ? FROM conversation_messages WHERE id=?`,
			addr.Instance, id, addr.Room, addr.Thread, messageID); err != nil {
			return fmt.Errorf("link sent message: %w", err)
		}
	}
	return nil
}

// ChannelRef gives the place and the channel message id of a row. An answer
// that went out in parts gives its first part. ok is false for a row that no
// channel has.
func (s *Service) ChannelRef(ctx context.Context, messageID string) (addr Address, sourceID string, ok bool, err error) {
	err = s.st.DB().QueryRowContext(ctx, `SELECT instance, room, thread, source_id FROM conversation_message_refs
		WHERE message_id=? ORDER BY rowid LIMIT 1`, messageID).Scan(&addr.Instance, &addr.Room, &addr.Thread, &sourceID)
	if errors.Is(err, sql.ErrNoRows) {
		err = s.st.DB().QueryRowContext(ctx, `SELECT m.connector, m.instance, m.room, m.thread, e.source_id
			FROM conversation_messages m JOIN events e ON e.id=m.idempotency_key AND e.instance=m.instance
			WHERE m.id=? AND e.source_id IS NOT NULL`, messageID).
			Scan(&addr.Connector, &addr.Instance, &addr.Room, &addr.Thread, &sourceID)
	}
	if errors.Is(err, sql.ErrNoRows) {
		return Address{}, "", false, nil
	}
	return addr, sourceID, err == nil, err
}

// TellAgent queues the reaction for the agent of the chat. The row waits, so a
// change in that time replaces it.
func (s *Service) TellAgent(ctx context.Context, convID, reactionID string) error {
	if s.queue == nil {
		return fmt.Errorf("%w: queue not bound", ErrValidation)
	}
	conv, err := s.Get(ctx, convID)
	if err != nil {
		return err
	}
	item := s.wakeItem(ctx, conv)
	if conv.OperatorID == "" {
		item.Kind, item.JobID = dispatch.KindAssistant, conv.Workspace
	}
	// The row keeps whole seconds, so the time rounds up.
	due := s.queue.Now().Add(reactionWait + time.Second - time.Nanosecond).Truncate(time.Second)
	item.Vars, item.NextAttemptAt = map[string]string{"reaction": reactionID}, &due
	return s.queue.Enqueue(ctx, item)
}

// ReactionByID gives a reaction and the text of its message. ok is false when
// the reaction changed or is gone.
func (s *Service) ReactionByID(ctx context.Context, id string) (r Reaction, text string, ok bool, err error) {
	var at string
	err = s.st.DB().QueryRowContext(ctx, `SELECT r.emoji, r.name, r.created_at, m.text
		FROM conversation_reactions r JOIN conversation_messages m ON m.id=r.message_id WHERE r.id=?`, id).
		Scan(&r.Emoji, &r.Name, &at, &text)
	if errors.Is(err, sql.ErrNoRows) {
		return Reaction{}, "", false, nil
	}
	r.At = parseTime(at)
	return r, text, err == nil, err
}

// reactionNote is the column last_reaction: the place of the last reaction that
// the agent of a chat got, and the sentence that it got.
type reactionNote struct {
	ID string `json:"id"`
	Address
	Text string `json:"text"`
}

func (n reactionNote) message(convID string) *Message {
	id, _ := ulid.Parse(n.ID) // NoteReaction writes a ULID
	return &Message{
		ID: n.ID, ConversationID: convID, Role: RoleUser, Address: n.Address, Text: n.Text,
		CreatedAt: ulid.Time(id.Time()).UTC(),
	}
}

// NoteReaction records that the agent of the chat got a reaction from addr, so
// the answer goes there.
func (s *Service) NoteReaction(ctx context.Context, convID string, addr Address, text string) error {
	b, err := json.Marshal(reactionNote{ID: ulid.Make().String(), Address: addr, Text: text})
	if err != nil {
		return err
	}
	_, err = s.st.DB().ExecContext(ctx, `UPDATE conversations SET last_reaction=? WHERE id=?`, string(b), convID)
	return err
}

func (s *Service) lastReaction(ctx context.Context, convID string) (n reactionNote, ok bool, err error) {
	var raw string
	err = s.st.DB().QueryRowContext(ctx, `SELECT last_reaction FROM conversations WHERE id=?`, convID).Scan(&raw)
	if errors.Is(err, sql.ErrNoRows) || (err == nil && raw == "") {
		return n, false, nil
	}
	if err != nil {
		return n, false, err
	}
	if err := json.Unmarshal([]byte(raw), &n); err != nil {
		return n, false, fmt.Errorf("last reaction of %s: %w", convID, err)
	}
	return n, true, nil
}

// isEmoji rejects words and lists. It does not check the Unicode emoji list,
// which changes each year.
func isEmoji(s string) bool {
	if s == "" || len(s) > maxEmojiLen {
		return false
	}
	symbol := false
	for _, r := range s {
		// The information sign is a letter and an emoji.
		if (unicode.IsLetter(r) && r != 'ℹ') || unicode.IsSpace(r) || unicode.IsControl(r) {
			return false
		}
		symbol = symbol || r > unicode.MaxASCII
	}
	return symbol
}
