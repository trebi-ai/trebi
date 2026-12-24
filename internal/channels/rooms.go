package channels

import (
	"cmp"
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"path/filepath"
	"slices"
	"strings"
	"time"

	"github.com/trebi-ai/trebi/internal/connectors"
	"github.com/trebi-ai/trebi/internal/connectors/manifest"
	"github.com/trebi-ai/trebi/internal/connectors/protocol"
	"github.com/trebi-ai/trebi/internal/contacts"
	"github.com/trebi-ai/trebi/internal/conversations"
	"github.com/trebi-ai/trebi/internal/workspaces"
)

// RoomOpts is one action on a room of a channel: a reaction, a new thread,
// a thread archive, or a file of a message. Connection is a slug or an id.
type RoomOpts struct {
	WorkspaceID, Connection string
	Room, Thread, MessageID string
	Emoji, Title            string
	AttachmentID            string
	// Caller is the sender that the gate checks. Nil is a person: no check.
	Caller *connectors.Caller
}

// React adds a reaction to a message. A reaction sends no text, so the
// contact gate does not check it. The reaction of a run also shows on the
// chat message.
func (s *Service) React(ctx context.Context, o RoomOpts) error {
	id, err := s.reaction(ctx, o, manifest.FeatureReactions, "add a reaction", protocol.MethodReactionsAdd)
	if err != nil || o.Caller == nil || s.convs == nil {
		return err
	}
	r := conversations.ChannelReaction{Instance: id, MessageID: o.MessageID, Emoji: o.Emoji, At: time.Now()}
	// The assistant reacts as the owner.
	if o.Caller.Sender.Kind == workspaces.SenderAssistant {
		r.Own = true
	} else {
		r.Agent = cmp.Or(o.Caller.Sender.Agent, o.Caller.JobName())
		r.Name = r.Agent
	}
	if err := s.convs.RecordReaction(ctx, r); err != nil {
		s.log.WarnContext(ctx, "record reaction", "connector", id, "error", err)
	}
	return nil
}

// Unreact removes a reaction of the account from a message.
func (s *Service) Unreact(ctx context.Context, o RoomOpts) error {
	_, err := s.reaction(ctx, o, manifest.FeatureReactionsRemove, "remove a reaction", protocol.MethodReactionsRemove)
	return err
}

// SyncReaction makes the account of a channel show c.After on a message, in
// place of c.Before. A connection that cannot remove only gets a new emoji.
func (s *Service) SyncReaction(ctx context.Context, o RoomOpts, c conversations.AccountChange) error {
	if c.Before == c.After {
		return nil
	}
	o.Caller = nil // the store has this reaction already
	if c.Before != "" {
		o.Emoji = c.Before
		if err := s.Unreact(ctx, o); err != nil && (c.After == "" || !errors.Is(err, ErrFeature)) {
			return err
		}
	}
	if c.After == "" {
		return nil
	}
	o.Emoji = c.After
	return s.React(ctx, o)
}

func (s *Service) reaction(ctx context.Context, o RoomOpts, feature, what, method string) (string, error) {
	id, _, err := s.roomConnection(o, feature, what)
	if err != nil {
		return "", err
	}
	if o.MessageID == "" || strings.TrimSpace(o.Emoji) == "" {
		return "", fmt.Errorf("%w: a message id and an emoji are required", ErrInvalid)
	}
	return id, s.conn.Call(ctx, id, method, protocol.ReactionParams{Room: o.Room, MessageID: o.MessageID, Emoji: o.Emoji}, nil)
}

// StartThread makes a thread in a room. The title is visible in the room,
// so the contact gate checks the room as for a send.
func (s *Service) StartThread(ctx context.Context, o RoomOpts) (protocol.Thread, error) {
	id, slug, err := s.roomConnection(o, manifest.FeatureThreadsCreate, "make a thread")
	if err != nil {
		return protocol.Thread{}, err
	}
	if err := s.checkRoom(ctx, o, id, slug); err != nil {
		return protocol.Thread{}, err
	}
	var res protocol.ThreadResult
	err = s.conn.Call(ctx, id, protocol.MethodThreadsCreate, protocol.ThreadCreateParams{Room: o.Room, Title: o.Title, FromMessage: o.MessageID}, &res)
	return res.Thread, err
}

// ArchiveThread archives a thread of a room. It sends no text, so the
// contact gate does not check it.
func (s *Service) ArchiveThread(ctx context.Context, o RoomOpts) error {
	id, _, err := s.roomConnection(o, manifest.FeatureThreadsArchive, "archive a thread")
	if err != nil {
		return err
	}
	if o.Thread == "" {
		return fmt.Errorf("%w: a thread is required", ErrInvalid)
	}
	return s.conn.Call(ctx, id, protocol.MethodThreadsArchive, protocol.ThreadArchiveParams{Room: o.Room, Thread: o.Thread}, nil)
}

// Attachment gets one file of a message. The path is a file in the state
// or cache folder of the connection; any other path is refused.
func (s *Service) Attachment(ctx context.Context, o RoomOpts) (protocol.Attachment, error) {
	id, slug, err := s.roomConnection(o, manifest.FeatureAttachmentsGet, "get a file")
	if err != nil {
		return protocol.Attachment{}, err
	}
	if o.MessageID == "" {
		return protocol.Attachment{}, fmt.Errorf("%w: a message id is required", ErrInvalid)
	}
	if o.AttachmentID == "" {
		if o.AttachmentID, err = s.firstAttachment(ctx, id, o.MessageID); err != nil {
			return protocol.Attachment{}, err
		}
	}
	var res protocol.AttachmentResult
	p := protocol.AttachmentGetParams{Room: o.Room, Thread: o.Thread, MessageID: o.MessageID, AttachmentID: o.AttachmentID}
	if err := s.conn.Call(ctx, id, protocol.MethodAttachmentsGet, p, &res); err != nil {
		return protocol.Attachment{}, err
	}
	f := connectors.NewFolder(id)
	if !insideAny(res.Attachment.Path, f.StateDir(), f.CacheDir()) {
		return protocol.Attachment{}, fmt.Errorf("%s gave a file outside its folders: %q", slug, res.Attachment.Path)
	}
	return res.Attachment, nil
}

// firstAttachment is the id of the first file of a stored message.
func (s *Service) firstAttachment(ctx context.Context, instance, message string) (string, error) {
	var raw string
	err := s.st.DB().QueryRowContext(ctx, `SELECT COALESCE(raw_json,'') FROM events WHERE instance=? AND source_id=?
		ORDER BY received_at DESC LIMIT 1`, instance, message).Scan(&raw)
	if err != nil && !errors.Is(err, sql.ErrNoRows) {
		return "", fmt.Errorf("read message %s: %w", message, err)
	}
	var ev struct {
		Attachments []protocol.Attachment `json:"attachments"`
	}
	_ = json.Unmarshal([]byte(raw), &ev) // a bad payload has no files
	for _, a := range ev.Attachments {
		if a.ID != "" {
			return a.ID, nil
		}
	}
	return "", fmt.Errorf("%w: the message has no file", ErrInvalid)
}

// roomConnection resolves the connection of a room action and checks the
// channel feature. what names the action for the refusal.
func (s *Service) roomConnection(o RoomOpts, feature, what string) (string, string, error) {
	if s.conn == nil {
		return "", "", errors.New("connectors are not available")
	}
	id := s.conn.ConnectionFor(o.Connection, o.WorkspaceID)
	if id == "" {
		return "", "", fmt.Errorf("%w: connection %q is not found, is turned off, or is outside its scope", ErrInvalid, o.Connection)
	}
	slug := s.conn.SlugOf(id)
	if !s.conn.IsChannel(id) {
		return "", "", fmt.Errorf("%w: %s has no channel", ErrNotChannel, slug)
	}
	if o.Room == "" {
		return "", "", fmt.Errorf("%w: a room is required", ErrInvalid)
	}
	if !slices.Contains(s.conn.Features(id), feature) {
		return "", "", fmt.Errorf("%w: %s cannot %s", ErrFeature, slug, what)
	}
	return id, slug, nil
}

// checkRoom runs the contact gate on the room. A room action cannot wait
// for a person, so a hold refuses too. The error of a hold tells the agent to
// send with --thread, which waits for a person.
func (s *Service) checkRoom(ctx context.Context, o RoomOpts, id, slug string) error {
	if o.Caller == nil || s.gate == nil {
		return nil
	}
	target, _ := s.lookupRoom(ctx, id, slug, o.Room, "")
	policy, v, err := s.gate.CheckSend(ctx, o.WorkspaceID, o.Caller.Sender, []contacts.Target{target})
	if err != nil {
		return err
	}
	switch v.Decision {
	case contacts.DecisionRefuse, contacts.DecisionHold:
		return &connectors.RecipientError{
			WorkspaceID: o.WorkspaceID, Caller: *o.Caller, Policy: policy, Outside: v.Outside,
			Held: v.Decision == contacts.DecisionHold, Thread: true,
		}
	}
	return nil
}

// insideAny reports whether the absolute path p is inside one of dirs.
func insideAny(p string, dirs ...string) bool {
	if p == "" || !filepath.IsAbs(p) {
		return false
	}
	real, err := filepath.EvalSymlinks(p)
	if err != nil {
		return false
	}
	for _, d := range dirs {
		root, err := filepath.EvalSymlinks(d)
		if err != nil {
			continue
		}
		rel, err := filepath.Rel(root, real)
		if err == nil && rel != ".." && !strings.HasPrefix(rel, ".."+string(filepath.Separator)) {
			return true
		}
	}
	return false
}
