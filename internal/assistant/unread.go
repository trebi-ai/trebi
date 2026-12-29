package assistant

import (
	"context"
	"math"
	"slices"
	"strings"
	"time"

	agentwire "github.com/trebi-ai/agent-wire"

	"github.com/trebi-ai/trebi/internal/assistant/wire"
	"github.com/trebi-ai/trebi/internal/runs"
	"github.com/trebi-ai/trebi/internal/store"
)

// The events that end the wait of a message that came during the work.
const (
	eventRead    = "read"
	eventDropped = "dropped"
)

// endWait stores one event of type typ for each message of ids.
func (m *Manager) endWait(convID, typ string, ids []string) {
	if len(ids) == 0 {
		return
	}
	ctx := context.WithoutCancel(m.ctx)
	turn := 0
	if rec, err := m.store.Get(ctx, convID); err == nil {
		turn = rec.Turn
	}
	for _, id := range ids {
		e := Event{Type: typ, Turn: turn, At: time.Now().UTC(), MessageID: id}
		if seq, err := m.store.AppendEvent(ctx, convID, &e); err == nil {
			e.Seq = seq
		}
		m.broadcast(convID, e)
	}
	m.publishActivity(convID)
}

// publishActivity tells the live clients that the messages that wait changed.
func (m *Manager) publishActivity(convID string) {
	m.logStore(store.BusEvent{Topic: "conversation.activity", Entity: "conversation", EntityID: convID})
}

// waiting gives the messages of convID with no event that ends their wait.
func (m *Manager) waiting(ctx context.Context, convID string) ([]runs.Pending, error) {
	events, err := m.store.Events(ctx, convID, 0, math.MaxInt32)
	if err != nil {
		return nil, err
	}
	var list []runs.Pending
	for _, e := range events {
		switch {
		case e.Unread:
			list = append(list, runs.Pending{MessageID: e.MessageID, Text: e.Prompt, Held: e.Delivery == string(agentwire.DeliveryHeld)})
		case e.Type == eventRead || e.Type == eventDropped:
			list = slices.DeleteFunc(list, func(p runs.Pending) bool { return p.MessageID == e.MessageID })
		}
	}
	return list, nil
}

// missed gives the text and the ids of the messages that a paused turn did
// not read.
func (m *Manager) missed(ctx context.Context, convID string) (string, []string, error) {
	list, err := m.waiting(ctx, convID)
	if err != nil {
		return "", nil, err
	}
	text, err := m.textOf(ctx, list)
	return text, runs.PendingIDs(list), err
}

func (m *Manager) textOf(ctx context.Context, list []runs.Pending) (string, error) {
	var b strings.Builder
	for _, p := range list {
		text, err := m.conv.PendingText(ctx, p)
		if err != nil {
			return "", err
		}
		b.WriteString(text + "\n\n")
	}
	return b.String(), nil
}

// giveBack sends the messages that the agent of an ended process did not read
// as the next prompt of the chat.
func (m *Manager) giveBack(s *session) {
	list := s.unread.Take()
	if len(list) == 0 {
		return
	}
	s.mu.Lock()
	in := wire.PromptInput{Connector: s.lastChannel, Headless: s.headless}
	s.mu.Unlock()
	go func() {
		text, err := m.textOf(m.ctx, list)
		if err == nil {
			in.Note = strings.TrimSpace(text)
			_, err = m.prompt(m.ctx, s.convID, in)
		}
		if err != nil {
			m.log.Warn("send the unread messages", "conversation_id", s.convID, "err", err)
			s.appendSendError("The assistant stopped before it read your message. Send it again.")
			m.endWait(s.convID, eventDropped, runs.PendingIDs(list))
			return
		}
		m.endWait(s.convID, eventRead, runs.PendingIDs(list))
	}()
}
