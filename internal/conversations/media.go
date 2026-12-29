package conversations

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"os"
	"slices"
	"strings"

	"github.com/trebi-ai/trebi/internal/audience"
	"github.com/trebi-ai/trebi/internal/uploads"
)

// fillFiles moves each upload that is not an image from Attachments to Files.
func (s *Service) fillFiles(ctx context.Context, msgs []Message) error {
	var ids []string
	for _, m := range msgs {
		ids = append(ids, m.Attachments...)
	}
	if s.uploads == nil || len(ids) == 0 {
		return nil
	}
	known, err := s.uploads.ByID(ctx, ids...)
	if err != nil {
		return fmt.Errorf("read message files: %w", err)
	}
	for i, m := range msgs {
		atts := make(uploads.Attachments, 0, len(m.Attachments))
		for _, id := range m.Attachments {
			if a, ok := known[id]; ok {
				atts = append(atts, a)
			}
		}
		msgs[i].Attachments, msgs[i].Files = atts.Split()
	}
	return nil
}

// fillChannel adds the sender and the files of its channel event to each user
// row. The idempotency key of such a row is the event id. The event must have
// the instance and the room of the row, so a key that a client made gives
// nothing.
func (s *Service) fillChannel(ctx context.Context, msgs []Message) error {
	rows := map[string]int{}
	var args []any
	for i, m := range msgs {
		if m.Role == RoleUser && m.Instance != "" && m.IdempotencyKey != "" {
			rows[m.IdempotencyKey] = i
			args = append(args, m.IdempotencyKey)
		}
	}
	if len(args) == 0 {
		return nil
	}
	res, err := s.st.DB().QueryContext(ctx, `SELECT id, instance, COALESCE(room,''), COALESCE(sender,'') FROM events
		WHERE id IN (?`+strings.Repeat(",?", len(args)-1)+`)`, args...)
	if err != nil {
		return fmt.Errorf("read message events: %w", err)
	}
	defer res.Close()
	var events []string
	for res.Next() {
		var id, instance, room, sender string
		if err := res.Scan(&id, &instance, &room, &sender); err != nil {
			return err
		}
		if i := rows[id]; msgs[i].Instance == instance && msgs[i].Room == room {
			msgs[i].Sender = sender
			events = append(events, id)
		}
	}
	if err := res.Err(); err != nil {
		return err
	}
	_ = res.Close() // read-only; the next read needs the connection
	if s.uploads == nil {
		return nil
	}
	media, err := s.uploads.MediaOf(ctx, events...)
	if err != nil {
		return fmt.Errorf("read message files: %w", err)
	}
	for id, files := range media {
		msgs[rows[id]].Media = files
	}
	return nil
}

// MessageMedia opens one channel item of a message that vis lets the reader
// see. A nil vis keeps all.
func (s *Service) MessageMedia(ctx context.Context, convID, messageID, mediaID string, vis *audience.Visibility) (*os.File, uploads.Media, error) {
	q := `SELECT ` + msgCols + ` FROM conversation_messages WHERE id=? AND conversation_id=?`
	args := []any{messageID, convID}
	if vis != nil {
		cond, vals := vis.Where("audience_id")
		q += ` AND ` + cond
		args = append(args, vals...)
	}
	m, err := scanMsg(s.st.DB().QueryRowContext(ctx, q, args...))
	if errors.Is(err, sql.ErrNoRows) {
		return nil, uploads.Media{}, ErrNotFound
	}
	if err != nil {
		return nil, uploads.Media{}, err
	}
	msgs := []Message{m}
	if err := s.fillChannel(ctx, msgs); err != nil {
		return nil, uploads.Media{}, err
	}
	if !slices.ContainsFunc(msgs[0].Media, func(f uploads.Media) bool { return f.ID == mediaID }) {
		return nil, uploads.Media{}, ErrNotFound
	}
	f, media, err := s.uploads.OpenMedia(ctx, m.IdempotencyKey, mediaID)
	if errors.Is(err, uploads.ErrNotFound) {
		return nil, uploads.Media{}, ErrNotFound
	}
	return f, media, err
}
