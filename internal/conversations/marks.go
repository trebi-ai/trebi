package conversations

import (
	"context"
	"database/sql"
	"fmt"
	"slices"
	"strings"
	"time"

	"github.com/trebi-ai/trebi/internal/mobile"
	"github.com/trebi-ai/trebi/internal/store"
)

// Marks is the list filter of the marks of one reader. The person "" is the
// UI on this machine.
type Marks struct {
	Person   string
	Archived bool
}

func (m Marks) where() (string, []any) {
	q := `EXISTS (SELECT 1 FROM conversation_marks m WHERE m.conversation_id=conversations.id
		AND m.person=? AND m.archived_at IS NOT NULL)`
	if !m.Archived {
		q = "NOT " + q
	}
	return q, []any{strings.ToLower(m.Person)}
}

// MarkInput is one change of the marks. A nil field stays.
type MarkInput struct {
	Pinned   *bool
	Archived *bool
	Unread   *bool
}

// Mark pins, archives, or marks a thread as read for one person only.
func (s *Service) Mark(ctx context.Context, id, person string, in MarkInput) error {
	person = strings.ToLower(person)
	now := time.Now().UTC().Format(time.RFC3339Nano)
	return s.update(ctx, id, func(tx *sql.Tx) error {
		if _, err := tx.Exec(`INSERT INTO conversation_marks (conversation_id, person) VALUES (?,?)
			ON CONFLICT (conversation_id, person) DO NOTHING`, id, person); err != nil {
			return err
		}
		for _, m := range []struct {
			column string
			on     *bool
		}{{"pinned_at", in.Pinned}, {"archived_at", in.Archived}} {
			if m.on == nil {
				continue
			}
			set, args := m.column+"=NULL", []any{id, person}
			if *m.on {
				set, args = m.column+"=COALESCE("+m.column+", ?)", []any{now, id, person}
			}
			if _, err := tx.Exec(`UPDATE conversation_marks SET `+set+` WHERE conversation_id=? AND person=?`, args...); err != nil {
				return err
			}
		}
		if in.Unread == nil {
			return nil
		}
		// A thread that is read before all activity is unread.
		read := now
		if *in.Unread {
			read = time.Time{}.Format(time.RFC3339Nano)
		}
		_, err := tx.Exec(`UPDATE conversation_marks SET read_at=? WHERE conversation_id=? AND person=?`, read, id, person)
		return err
	})
}

// SetPeople shares a thread with persons of its workspace, or stops that.
// Errors: ErrNotFound, ErrValidation, and mobile.ErrPersonUnknown.
func (s *Service) SetPeople(ctx context.Context, id string, add, remove []string, by string) error {
	cur, err := s.Get(ctx, id)
	if err != nil {
		return err
	}
	if cur.OriginChannel == ChannelApp {
		return fmt.Errorf("%w: a chat of an app cannot be shared", ErrValidation)
	}
	names := make([]string, len(add))
	for i, name := range add {
		p, found, err := s.ws.Person(ctx, cur.Workspace, strings.TrimSpace(name))
		if err != nil {
			return err
		}
		if !found {
			return fmt.Errorf("%q: %w", name, mobile.ErrPersonUnknown)
		}
		names[i] = p.Name
	}
	// A person who left the workspace can still be removed.
	drop := slices.DeleteFunc(slices.Clone(cur.People), func(have string) bool {
		return !slices.ContainsFunc(remove, func(n string) bool { return strings.EqualFold(strings.TrimSpace(n), have) })
	})
	now := time.Now().UTC().Format(time.RFC3339Nano)
	return s.update(ctx, id, func(tx *sql.Tx) error {
		for _, name := range drop {
			if _, err := tx.Exec(`DELETE FROM conversation_people WHERE conversation_id=? AND person=?`, id, name); err != nil {
				return err
			}
		}
		for _, name := range names {
			if _, err := tx.Exec(`INSERT INTO conversation_people (conversation_id, person, added_by, added_at)
				VALUES (?,?,?,?) ON CONFLICT (conversation_id, person) DO NOTHING`, id, name, by, now); err != nil {
				return err
			}
		}
		return nil
	})
}

// update writes rows that hang on one thread and sends conversation.updated.
func (s *Service) update(ctx context.Context, id string, write func(*sql.Tx) error) error {
	cur, err := s.Get(ctx, id)
	if err != nil {
		return err
	}
	_, err = s.st.AppendEntity(ctx, write, store.BusEvent{
		Topic: "conversation.updated", Entity: "conversation", EntityID: id, Action: "updated",
		Revision: cur.Revision, Attrs: cur.attrs(),
	})
	return err
}

// Recipients lists the persons of the Inbox items of a shared thread: the
// shared persons, the persons who shared it, and the person who started it.
// A thread that is not shared has none.
func (s *Service) Recipients(ctx context.Context, id string) ([]string, error) {
	rows, err := s.st.DB().QueryContext(ctx, `SELECT c.workspace_id, c.key, p.person, p.added_by
		FROM conversation_people p JOIN conversations c ON c.id=p.conversation_id
		WHERE p.conversation_id=? ORDER BY p.person`, id)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out, others []string
	var workspace, key string
	for rows.Next() {
		var name, by string
		if err := rows.Scan(&workspace, &key, &name, &by); err != nil {
			return nil, err
		}
		out, others = append(out, name), append(others, by)
	}
	if err := rows.Err(); err != nil || len(out) == 0 {
		return nil, err
	}
	starter, _ := KeyPerson(key)
	others = append(others, starter)
	for _, name := range others {
		if name == "" {
			continue // no person, or this machine
		}
		p, found, err := s.ws.Person(ctx, workspace, name)
		if err != nil {
			return nil, err
		}
		if found && !slices.ContainsFunc(out, func(have string) bool { return strings.EqualFold(have, p.Name) }) {
			out = append(out, p.Name)
		}
	}
	return out, nil
}

// SharedWith lists the ids of the threads that are shared with person.
func (s *Service) SharedWith(ctx context.Context, person string) ([]string, error) {
	rows, err := s.st.DB().QueryContext(ctx, `SELECT conversation_id, person FROM conversation_people`)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []string
	for rows.Next() {
		var id, name string
		if err := rows.Scan(&id, &name); err != nil {
			return nil, err
		}
		// Case does not matter, also outside ASCII.
		if strings.EqualFold(name, person) {
			out = append(out, id)
		}
	}
	return out, rows.Err()
}

// LoadMarks sets Pinned, Archived, and Unread of each thread for person. A
// thread that the person never read is not unread.
func (s *Service) LoadMarks(ctx context.Context, person string, convs ...*Conversation) error {
	return s.scanOf(ctx, `SELECT conversation_id, pinned_at IS NOT NULL, archived_at IS NOT NULL, COALESCE(read_at,'')
		FROM conversation_marks WHERE person=? AND conversation_id`, []any{strings.ToLower(person)}, convs,
		func(rows *sql.Rows, byID map[string]*Conversation) error {
			var id, read string
			var pinned, archived bool
			if err := rows.Scan(&id, &pinned, &archived, &read); err != nil {
				return err
			}
			c := byID[id]
			last := c.CreatedAt
			if c.LastActivityAt != nil {
				last = *c.LastActivityAt
			}
			c.Pinned, c.Archived = pinned, archived
			c.Unread = read != "" && last.After(parseTime(read))
			return nil
		})
}

func (s *Service) loadPeople(ctx context.Context, convs ...*Conversation) error {
	return s.scanOf(ctx, `SELECT conversation_id, person FROM conversation_people WHERE conversation_id`, nil, convs,
		func(rows *sql.Rows, byID map[string]*Conversation) error {
			var id, name string
			if err := rows.Scan(&id, &name); err != nil {
				return err
			}
			byID[id].People = append(byID[id].People, name)
			return nil
		})
}

// scanOf completes query with the ids of convs and scans each row.
func (s *Service) scanOf(ctx context.Context, query string, args []any, convs []*Conversation,
	scan func(*sql.Rows, map[string]*Conversation) error,
) error {
	if len(convs) == 0 {
		return nil
	}
	byID := make(map[string]*Conversation, len(convs))
	for _, c := range convs {
		byID[c.ID] = c
		args = append(args, c.ID)
	}
	rows, err := s.st.DB().QueryContext(ctx,
		query+` IN (?`+strings.Repeat(",?", len(convs)-1)+`) ORDER BY 1, 2`, args...)
	if err != nil {
		return err
	}
	defer rows.Close()
	for rows.Next() {
		if err := scan(rows, byID); err != nil {
			return err
		}
	}
	return rows.Err()
}
