package channels

import (
	"cmp"
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"strings"

	"github.com/trebi-ai/trebi/internal/connectors"
	"github.com/trebi-ai/trebi/internal/connectors/manifest"
	"github.com/trebi-ai/trebi/internal/connectors/protocol"
	"github.com/trebi-ai/trebi/internal/contacts"
	"github.com/trebi-ai/trebi/internal/outbox"
)

// SendGate is the contact gate of a send. The connectors package owns it.
type SendGate = connectors.SendGate

var (
	// ErrNotChannel is a send to a connection that holds no conversations.
	ErrNotChannel = errors.New("the connection has no channel")
	// ErrFeature is a send that the channel cannot do. The text names it.
	ErrFeature = errors.New("the channel cannot do this")
	// ErrInvalid is a send with bad input.
	ErrInvalid = errors.New("invalid send")
)

// maxSentCache caps the message ids that wait for a Send call to read them.
const maxSentCache = 256

// File is one file of a send. Content is the full file.
type File struct {
	Name    string `json:"name"`
	Mime    string `json:"mime,omitempty"`
	Content []byte `json:"content"`
}

// SendOpts is one message from a run, the assistant, or a person.
// Connection is a slug or an id. Exactly one of Room and Person is set.
type SendOpts struct {
	WorkspaceID, Connection            string
	Room, Person, Thread, Text, Format string
	Attachments                        []File
	RunID, Key                         string
	// Caller is the sender that the gate checks. Nil is a person: no check.
	Caller *connectors.Caller
}

// SendResult is the state of the row after the first attempt.
type SendResult struct {
	OutboxID   string
	Status     outbox.Status
	Sent       bool
	Held       bool
	MessageIDs []string
	InboxID    string
	Error      string
	// Outside labels the recipients that hold the send.
	Outside []string
}

// sendParts is the sender-owned content of a send row.
type sendParts struct {
	Format      string `json:"format,omitempty"`
	Attachments []File `json:"attachments,omitempty"`
}

func (p *sendParts) decode(b []byte) error {
	if len(b) == 0 {
		return nil
	}
	if err := json.Unmarshal(b, p); err != nil {
		return fmt.Errorf("send parts: %w", err)
	}
	return nil
}

// files writes the attachments to temporary files for the adapter. cleanup
// removes them.
func (p sendParts) files() ([]protocol.Attachment, func(), error) {
	if len(p.Attachments) == 0 {
		return nil, func() {}, nil
	}
	dir, err := os.MkdirTemp("", "trebi-send-")
	if err != nil {
		return nil, func() {}, err
	}
	cleanup := func() { _ = os.RemoveAll(dir) }
	out := make([]protocol.Attachment, len(p.Attachments))
	for i, f := range p.Attachments {
		sub := filepath.Join(dir, fmt.Sprint(i))
		if err := os.Mkdir(sub, 0o700); err != nil {
			cleanup()
			return nil, func() {}, err
		}
		path := filepath.Join(sub, filepath.Base(f.Name))
		if err := os.WriteFile(path, f.Content, 0o600); err != nil {
			cleanup()
			return nil, func() {}, err
		}
		out[i] = protocol.Attachment{Name: f.Name, Mime: f.Mime, Size: int64(len(f.Content)), Path: path}
	}
	return out, cleanup, nil
}

func (s *Service) remember(id string, msgIDs []string) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if len(s.sent) >= maxSentCache {
		clear(s.sent)
	}
	s.sent[id] = msgIDs
}

func (s *Service) recall(id string) []string {
	s.mu.Lock()
	defer s.mu.Unlock()
	ids := s.sent[id]
	delete(s.sent, id)
	return ids
}

// Send checks the contacts, writes one outbox row, and makes one attempt to
// deliver it. A hold returns a held result and no attempt. A refusal is a
// *connectors.RecipientError. A thread value that is a stored message in
// another thread is ErrInvalid.
func (s *Service) Send(ctx context.Context, o SendOpts) (SendResult, error) {
	if s.conn == nil || s.ob == nil {
		return SendResult{}, errors.New("connectors are not available")
	}
	id := s.conn.ConnectionFor(o.Connection, o.WorkspaceID)
	if id == "" {
		return SendResult{}, fmt.Errorf("%w: connection %q is not found, is turned off, or is outside its scope", ErrInvalid, o.Connection)
	}
	slug := s.conn.SlugOf(id)
	if !s.conn.IsChannel(id) {
		return SendResult{}, fmt.Errorf("%w: %s has no channel; use trebi connector call for its operations", ErrNotChannel, slug)
	}
	if err := o.validate(); err != nil {
		return SendResult{}, err
	}
	if err := s.checkFeatures(id, slug, o); err != nil {
		return SendResult{}, err
	}
	if err := s.checkThread(ctx, o, id); err != nil {
		return SendResult{}, err
	}
	gate, err := s.checkRecipient(ctx, o, id, slug)
	if err != nil {
		return SendResult{}, err
	}
	parts, err := json.Marshal(sendParts{Format: o.Format, Attachments: o.Attachments})
	if err != nil {
		return SendResult{}, err
	}
	row := outbox.Row{
		Kind: outbox.KindChannel, Purpose: outbox.PurposeSend,
		WorkspaceID: o.WorkspaceID, Instance: id, Room: o.Room, Thread: o.Thread, Recipients: o.Person,
		Body: o.Text, Parts: parts, RunID: o.RunID, HoldReason: gate.Hold, Agent: gate.Agent, Place: gate.Place,
	}
	if o.Key != "" {
		row.DedupeKey = "send:" + o.RunID + ":" + o.Key
	}
	queued, err := s.ob.Enqueue(ctx, row)
	if err != nil {
		return SendResult{}, err
	}
	if gate.Hold != "" && queued.HoldReason == gate.Hold {
		inbox, err := s.gate.RaiseHeld(ctx, connectors.NewHeldSend(queued, o.Caller.JobName(), gate.Outside, s.conn.ChannelInfo(id)))
		if err != nil {
			s.log.WarnContext(ctx, "channel send held", "outbox_id", queued.ID, "error", err.Error())
		}
		outside := make([]string, len(gate.Outside))
		for i, t := range gate.Outside {
			outside[i] = t.Entry().String()
		}
		return SendResult{OutboxID: queued.ID, Status: queued.Status, Held: true, InboxID: inbox, Outside: outside}, nil
	}
	done, err := s.ob.SendNow(ctx, queued.ID)
	if err != nil {
		return SendResult{}, err
	}
	return SendResult{
		OutboxID: done.ID, Status: done.Status, Sent: done.Status == outbox.StatusSent,
		MessageIDs: s.recall(done.ID), Error: done.ErrorMessage, InboxID: done.InboxID,
	}, nil
}

func (o SendOpts) validate() error {
	switch {
	case (o.Room == "") == (o.Person == ""):
		return fmt.Errorf("%w: use a room or a person, not both", ErrInvalid)
	case strings.TrimSpace(o.Text) == "" && len(o.Attachments) == 0:
		return fmt.Errorf("%w: add text or a file", ErrInvalid)
	}
	for _, f := range []struct{ name, id string }{{"room", o.Room}, {"thread", o.Thread}} {
		if err := checkID(f.name, f.id); err != nil {
			return err
		}
	}
	return nil
}

// checkID refuses a value that no connection uses as an id: an empty
// placeholder such as "null", or text with quotes, brackets, or line
// breaks, which is a whole JSON or tool output in place of the id in it.
func checkID(name, id string) error {
	if id == "" {
		return nil
	}
	bad := strings.ContainsAny(id, "\t\r\n\"'{}[]")
	switch strings.ToLower(id) {
	case "null", "nil", "none", "undefined":
		bad = true
	}
	if !bad {
		return nil
	}
	if r := []rune(id); len(r) > 60 {
		id = string(r[:60]) + "…"
	}
	return fmt.Errorf("%w: %s is not an id, got %q; pass only the id (with new-thread --json, the id is .thread.id)", ErrInvalid, name, id)
}

// gateResult is the answer of the contact gate for one send. Hold is the hold
// reason when the send must wait; then Agent, Outside, and Place describe it.
type gateResult struct {
	Hold, Agent string
	Outside     []contacts.Target
	Place       *outbox.Place
}

// checkRecipient runs the contact gate.
func (s *Service) checkRecipient(ctx context.Context, o SendOpts, id, slug string) (gateResult, error) {
	if o.Caller == nil || s.gate == nil {
		return gateResult{}, nil
	}
	target, place := s.lookupRoom(ctx, id, slug, o.Room, o.Person)
	policy, v, err := s.gate.CheckSend(ctx, o.WorkspaceID, o.Caller.Sender, []contacts.Target{target})
	if err != nil {
		return gateResult{}, err
	}
	switch v.Decision {
	case contacts.DecisionRefuse:
		return gateResult{}, &connectors.RecipientError{WorkspaceID: o.WorkspaceID, Caller: *o.Caller, Policy: policy, Outside: v.Outside}
	case contacts.DecisionHold:
		return gateResult{Hold: outbox.HoldNotInContacts, Agent: policy.Agent, Outside: v.Outside, Place: place}, nil
	}
	return gateResult{}, nil
}

// lookupRoom builds the gate target of a room or a person. A room needs one
// rooms/get call for its kind and parent. A failed call leaves both empty, so
// only exact entries match.
func (s *Service) lookupRoom(ctx context.Context, id, slug, room, person string) (contacts.Target, *outbox.Place) {
	t := contacts.Target{Via: slug, To: cmp.Or(room, person), Bot: s.conn.ChannelInfo(id).Bot}
	if person != "" {
		t.RoomKind = contacts.RoomDM
		return t, nil
	}
	if !slices.Contains(s.conn.Features(id), manifest.FeatureRoomsList) {
		return t, nil
	}
	ctx, cancel := context.WithTimeout(ctx, roomLookupTimeout)
	defer cancel()
	var res protocol.RoomResult
	if err := s.conn.Call(ctx, id, protocol.MethodRoomsGet, protocol.RoomParams{Room: room}, &res); err != nil {
		s.log.DebugContext(ctx, "room lookup", "connection", slug, "error", err.Error())
		return t, nil
	}
	r := res.Room
	t.RoomKind, t.Parent, t.Name = r.Kind, r.ParentID, r.Name
	return t, &outbox.Place{RoomName: r.Name, RoomKind: r.Kind, ParentID: r.ParentID, ParentName: r.Parent}
}

// checkThread refuses a thread value that is a stored message in another
// thread: the connection cannot start a thread there. An unknown value passes.
func (s *Service) checkThread(ctx context.Context, o SendOpts, id string) error {
	if o.Thread == "" {
		return nil
	}
	var thread string
	err := s.st.DB().QueryRowContext(ctx,
		`SELECT COALESCE(thread,'') FROM events WHERE instance=? AND source_id=?`, id, o.Thread).Scan(&thread)
	switch {
	case errors.Is(err, sql.ErrNoRows):
		return nil
	case err != nil:
		return fmt.Errorf("thread of message %s: %w", o.Thread, err)
	case thread != "" && thread != o.Thread:
		return fmt.Errorf("%w: message %s is in thread %s, not in the room itself; to send into this thread, use thread %s", ErrInvalid, o.Thread, thread, thread)
	}
	return nil
}

// checkFeatures refuses a send that the channel cannot do.
func (s *Service) checkFeatures(id, slug string, o SendOpts) error {
	has := func(f string) bool {
		for _, have := range s.conn.Features(id) {
			if have == f {
				return true
			}
		}
		return false
	}
	switch {
	case o.Person != "" && !has(manifest.FeatureRoomsOpen):
		return fmt.Errorf("%w: %s cannot open a room with a person", ErrFeature, slug)
	case o.Thread != "" && !has(manifest.FeatureThreads):
		return fmt.Errorf("%w: %s cannot post in a thread", ErrFeature, slug)
	case len(o.Attachments) > 0 && !has(manifest.FeatureAttachmentsOut):
		return fmt.Errorf("%w: %s cannot send files", ErrFeature, slug)
	}
	if o.Format != "" {
		formats := s.conn.Limits(id).Formats
		ok := len(formats) == 0
		for _, f := range formats {
			ok = ok || f == o.Format
		}
		if !ok {
			return fmt.Errorf("%w: %s cannot send %s", ErrFeature, slug, o.Format)
		}
	}
	return nil
}
