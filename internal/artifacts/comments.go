package artifacts

import (
	"cmp"
	"context"
	"database/sql"
	"errors"
	"fmt"
	"strings"
	"time"
	"unicode/utf8"

	"github.com/oklog/ulid/v2"

	"github.com/trebi-ai/trebi/internal/store"
	"github.com/trebi-ai/trebi/internal/tools"
)

// CommentState is where a thread stands. A user comment that went to the
// owner agent is sent. The user resolves a thread.
type CommentState string

const (
	CommentOpen     CommentState = "open"
	CommentSent     CommentState = "sent"
	CommentResolved CommentState = "resolved"
)

func (c CommentState) valid() bool {
	return c == CommentOpen || c == CommentSent || c == CommentResolved
}

// Who wrote a comment.
const (
	AuthorUser  = "user"
	AuthorAgent = "agent"
)

const maxCommentRunes = 8000

// Comment is one message of a thread on a doc. A top-level comment has an
// anchor. A reply has a ParentID and the anchor of its parent. Orphaned
// means that the anchor is not in the doc that the reader looks at.
type Comment struct {
	ID             string       `json:"id"`
	ArtifactID     string       `json:"artifact_id"`
	Version        int          `json:"version"`
	ParentID       string       `json:"parent_id,omitempty"`
	Anchor         Anchor       `json:"anchor"`
	Text           string       `json:"text"`
	AuthorKind     string       `json:"author_kind"`
	Author         string       `json:"author"`
	State          CommentState `json:"state"`
	Orphaned       bool         `json:"orphaned"`
	ConversationID string       `json:"conversation_id,omitempty"`
	Revision       int64        `json:"revision"`
	CreatedAt      time.Time    `json:"created_at"`
	UpdatedAt      time.Time    `json:"updated_at"`
}

// CommentOpts is one new comment. Version 0 is the newest version. Send
// hands a comment of the user to the owner agent.
type CommentOpts struct {
	ID       string
	Version  int
	ParentID string
	Anchor   Anchor
	Text     string
	Send     bool
}

// CommentFilter selects threads. Version is the version whose doc decides
// Orphaned; 0 is the newest. An empty State keeps every thread.
type CommentFilter struct {
	Version int
	State   CommentState
}

// CommentPatch changes a comment. A nil field stays.
type CommentPatch struct {
	State *CommentState `json:"state"`
	Text  *string       `json:"text"`
}

const commentCols = `id, artifact_id, version_n, parent_id, block_id, quote, prefix, suffix, text, author_kind, author, state, conversation_id, revision, created_at, updated_at`

func scanComment(row scanner) (Comment, error) {
	var c Comment
	var state, created, updated string
	err := row.Scan(&c.ID, &c.ArtifactID, &c.Version, &c.ParentID, &c.Anchor.Block, &c.Anchor.Quote, &c.Anchor.Prefix, &c.Anchor.Suffix,
		&c.Text, &c.AuthorKind, &c.Author, &state, &c.ConversationID, &c.Revision, &created, &updated)
	c.State, c.CreatedAt, c.UpdatedAt = CommentState(state), parseTime(created), parseTime(updated)
	return c, err
}

func (s *Service) commentEvent(topic, action string, a Artifact, c Comment) store.BusEvent {
	return store.BusEvent{
		Topic: topic, Entity: "artifact_comment", EntityID: c.ID, Action: action, Revision: c.Revision,
		Attrs: map[string]any{"workspace": a.Workspace, "artifact_id": a.ID, "name": a.Name, "version": c.Version, "parent_id": c.ParentID},
	}
}

// docAt reads the doc of version n and checks that id is a doc.
func (s *Service) docAt(ctx context.Context, id string, n int) (Artifact, int, []byte, error) {
	a, err := s.Get(ctx, id)
	if err != nil {
		return a, 0, nil, err
	}
	if a.Kind != KindDoc {
		return a, 0, nil, invalid("id", "artifact %s is %s, not a doc", a.Name, a.Kind)
	}
	n = cmp.Or(n, a.LatestVersion)
	src, _, _, err := s.Read(ctx, id, n)
	return a, n, src, err
}

// AddComment adds a comment or a reply. A top-level comment needs an anchor
// that Anchor.Find locates in the doc of the version. A reply copies the
// anchor and the version of its parent, and nests one level only. A comment
// of the user with Send goes to the owner agent in the artifact chat.
func (s *Service) AddComment(ctx context.Context, actor *tools.Actor, o CommentOpts) (Comment, error) {
	text := strings.TrimSpace(o.Text)
	switch {
	case text == "":
		return Comment{}, invalid("text", "is required")
	case utf8.RuneCountInString(text) > maxCommentRunes:
		return Comment{}, invalid("text", "is longer than %d characters", maxCommentRunes)
	}
	a, n, anchor, err := s.commentTarget(ctx, o)
	if err != nil {
		return Comment{}, err
	}
	origin, err := s.OriginFor(ctx, actor, "", "")
	if err != nil {
		return Comment{}, err
	}
	byUser := origin.Kind == OriginUser
	send := o.Send && byUser
	if send && s.cont == nil {
		return Comment{}, errors.New("ask is not wired")
	}
	now := s.now()
	c := Comment{ID: "cmt_" + strings.ToLower(ulid.Make().String()), ArtifactID: a.ID, Version: n, ParentID: o.ParentID, Anchor: anchor,
		Text: text, AuthorKind: AuthorAgent, Author: origin.Author, State: CommentOpen, Revision: 1, CreatedAt: now, UpdatedAt: now}
	if byUser {
		c.AuthorKind = AuthorUser
	}
	if err := s.insertComment(ctx, a, c); err != nil {
		return Comment{}, err
	}
	if send {
		if c, err = s.sendComment(ctx, a, c); err != nil {
			return Comment{}, err
		}
	}
	return c, nil
}

// commentTarget finds the doc, the version, and the anchor of a new comment.
func (s *Service) commentTarget(ctx context.Context, o CommentOpts) (Artifact, int, Anchor, error) {
	a, n, src, err := s.docAt(ctx, o.ID, o.Version)
	if err != nil {
		return a, 0, Anchor{}, err
	}
	if o.ParentID == "" {
		if o.Anchor.Empty() {
			return a, 0, Anchor{}, invalid("anchor", "needs a block or a quote")
		}
		if _, _, ok := o.Anchor.Find(src); !ok {
			return a, 0, Anchor{}, invalid("anchor", "is not in version %d of %s", n, a.Name)
		}
		return a, n, o.Anchor, nil
	}
	parent, err := s.comment(ctx, a.ID, o.ParentID)
	if err != nil {
		return a, 0, Anchor{}, err
	}
	if parent.ParentID != "" {
		return a, 0, Anchor{}, invalid("parent_id", "a reply cannot have a reply")
	}
	return a, parent.Version, parent.Anchor, nil
}

func (s *Service) insertComment(ctx context.Context, a Artifact, c Comment) error {
	_, err := s.st.AppendEntity(ctx, func(tx *sql.Tx) error {
		_, err := tx.ExecContext(ctx, `INSERT INTO artifact_comments (`+commentCols+`) VALUES (?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?)`,
			c.ID, c.ArtifactID, c.Version, c.ParentID, c.Anchor.Block, c.Anchor.Quote, c.Anchor.Prefix, c.Anchor.Suffix, c.Text,
			c.AuthorKind, c.Author, string(c.State), c.ConversationID, c.Revision, fmtTime(c.CreatedAt), fmtTime(c.UpdatedAt))
		return err
	}, s.commentEvent("artifact_comment.created", "created", a, c))
	return err
}

// sendComment posts c to the chat of the artifact and marks it sent. When the
// post fails, the comment is removed again, so the user can try once more.
func (s *Service) sendComment(ctx context.Context, a Artifact, c Comment) (Comment, error) {
	chat, err := s.chat(ctx, &a, c.Version)
	if err == nil {
		err = s.cont.SendToConversation(ctx, a.Workspace, chat.ConversationID, commentPrompt(a.Name, c.Version, c.ID, c.Anchor, c.Text))
	}
	if err != nil {
		if derr := s.DeleteComment(ctx, a.ID, c.ID); derr != nil {
			err = errors.Join(err, derr)
		}
		return Comment{}, err
	}
	sent := CommentSent
	return s.updateComment(ctx, a, c.ID, CommentPatch{State: &sent}, 0, chat.ConversationID)
}

func (s *Service) comment(ctx context.Context, artifactID, cid string) (Comment, error) {
	return scanComment(s.st.DB().QueryRowContext(ctx, `SELECT `+commentCols+` FROM artifact_comments WHERE artifact_id=? AND id=?`, artifactID, cid))
}

// Comments lists the comments of a doc, oldest first. A filter on State keeps
// the threads in that state with their replies.
func (s *Service) Comments(ctx context.Context, id string, f CommentFilter) ([]Comment, error) {
	if f.State != "" && !f.State.valid() {
		return nil, invalid("state", "must be open, sent, or resolved")
	}
	_, _, src, err := s.docAt(ctx, id, f.Version)
	if err != nil {
		return nil, err
	}
	rows, err := s.st.DB().QueryContext(ctx, `SELECT `+commentCols+` FROM artifact_comments WHERE artifact_id=? ORDER BY created_at, id`, id)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := []Comment{}
	kept := map[string]bool{}
	orphan := map[string]bool{}
	for rows.Next() {
		c, err := scanComment(rows)
		if err != nil {
			return nil, err
		}
		if c.ParentID == "" {
			if f.State != "" && c.State != f.State {
				continue
			}
			kept[c.ID] = true
			_, _, found := c.Anchor.Find(src)
			orphan[c.ID] = !found
			c.Orphaned = !found
		} else {
			if !kept[c.ParentID] {
				continue
			}
			c.Orphaned = orphan[c.ParentID]
		}
		out = append(out, c)
	}
	return out, rows.Err()
}

// UpdateComment changes the state or the text of a comment. A set
// ifRevision must match, else it returns ErrConflict.
func (s *Service) UpdateComment(ctx context.Context, id, cid string, p CommentPatch, ifRevision int64) (Comment, error) {
	a, err := s.Get(ctx, id)
	if err != nil {
		return Comment{}, err
	}
	return s.updateComment(ctx, a, cid, p, ifRevision, "")
}

func (s *Service) updateComment(ctx context.Context, a Artifact, cid string, p CommentPatch, ifRevision int64, convID string) (Comment, error) {
	if p.State != nil && !p.State.valid() {
		return Comment{}, invalid("state", "must be open, sent, or resolved")
	}
	if p.Text != nil && strings.TrimSpace(*p.Text) == "" {
		return Comment{}, invalid("text", "is required")
	}
	c, err := s.comment(ctx, a.ID, cid)
	if err != nil {
		return Comment{}, err
	}
	if ifRevision != 0 && ifRevision != c.Revision {
		return Comment{}, ErrConflict
	}
	was := c.Revision
	if p.State != nil {
		c.State = *p.State
	}
	if p.Text != nil {
		c.Text = strings.TrimSpace(*p.Text)
	}
	c.ConversationID = cmp.Or(convID, c.ConversationID)
	c.Revision++
	c.UpdatedAt = s.now()
	_, err = s.st.AppendEntity(ctx, func(tx *sql.Tx) error {
		res, err := tx.ExecContext(ctx, `UPDATE artifact_comments SET text=?, state=?, conversation_id=?, revision=?, updated_at=? WHERE id=? AND revision=?`,
			c.Text, string(c.State), c.ConversationID, c.Revision, fmtTime(c.UpdatedAt), c.ID, was)
		if err != nil {
			return err
		}
		if n, _ := res.RowsAffected(); n == 0 {
			return ErrConflict
		}
		return nil
	}, s.commentEvent("artifact_comment.updated", "updated", a, c))
	if err != nil {
		return Comment{}, err
	}
	c.Orphaned, err = s.orphaned(ctx, a, c)
	return c, err
}

// orphaned reports whether the anchor of the thread of c is not in the newest doc.
func (s *Service) orphaned(ctx context.Context, a Artifact, c Comment) (bool, error) {
	top := c
	if c.ParentID != "" {
		var err error
		if top, err = s.comment(ctx, a.ID, c.ParentID); err != nil {
			return false, err
		}
	}
	src, _, _, err := s.Read(ctx, a.ID, a.LatestVersion)
	if err != nil {
		return false, err
	}
	_, _, found := top.Anchor.Find(src)
	return !found, nil
}

// DeleteComment removes a comment and, for a top-level one, its replies.
func (s *Service) DeleteComment(ctx context.Context, id, cid string) error {
	a, err := s.Get(ctx, id)
	if err != nil {
		return err
	}
	c, err := s.comment(ctx, a.ID, cid)
	if err != nil {
		return err
	}
	c.Revision++
	_, err = s.st.AppendEntity(ctx, func(tx *sql.Tx) error {
		_, err := tx.ExecContext(ctx, `DELETE FROM artifact_comments WHERE artifact_id=? AND (id=? OR parent_id=?)`, a.ID, cid, cid)
		return err
	}, s.commentEvent("artifact_comment.deleted", "deleted", a, c))
	return err
}

// commentPrompt is the message that the owner agent gets. It names the
// place of the comment and the command to answer with.
func commentPrompt(name string, n int, id string, a Anchor, text string) string {
	var b strings.Builder
	fmt.Fprintf(&b, "The user commented on doc %s, version %d, ", name, n)
	switch {
	case a.Quote != "" && a.Block != "":
		fmt.Fprintf(&b, "in block #%s on this text:\n%s\n", a.Block, quoteLines(a.Quote))
	case a.Quote != "":
		fmt.Fprintf(&b, "on this text:\n%s\n", quoteLines(a.Quote))
	default:
		fmt.Fprintf(&b, "on block #%s.\n", a.Block)
	}
	fmt.Fprintf(&b, "Comment %s: %s\nRead the doc with `trebi artifact get %s@%d`. "+
		"Change it with `trebi artifact edit %s --path <file> --base %d --old <text> --new <text>`. "+
		"Answer with `trebi artifact comment reply %s %s \"<text>\"`.", id, text, name, n, name, n, name, id)
	return b.String()
}

func quoteLines(s string) string {
	if r := []rune(s); len(r) > maxSelection {
		s = string(r[:maxSelection]) + "…"
	}
	lines := strings.Split(s, "\n")
	for i, l := range lines {
		lines[i] = "> " + l
	}
	return strings.Join(lines, "\n")
}
