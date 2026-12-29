package runs

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"slices"
	"strconv"
	"strings"
	"sync"
	"time"

	agentwire "github.com/trebi-ai/agent-wire"
	"github.com/trebi-ai/trebi/internal/agentcli"
	"github.com/trebi-ai/trebi/internal/uploads"
	"github.com/trebi-ai/trebi/internal/visor"
)

// ErrNothingUnread reports a read-now with no message that waits.
var ErrNothingUnread = errors.New("no message waits")

// The run events of a message that came during the work. Each has message_ids.
// A requeued message starts a new run.
const (
	eventMessageRead     = "message.read"
	eventMessageRequeued = "message.requeued"
	eventMessageDropped  = "message.dropped"
)

const (
	// addedNote starts a message that the agent gets during its work.
	addedNote = "[This message came during your work. Answer it first in one short line, then continue your work.]"
	// ReadNowPrompt continues the work that a read-now interrupted.
	ReadNowPrompt = "[Trebi stopped your last step, so that you read this now. Answer in one short line, then continue your work from where you stopped. Check the result of a stopped tool call before you run it again.]"
	// OwnTurnWait is the time that a harness gets to start its own turn.
	OwnTurnWait = 3 * time.Second
)

// ChatMessage is one message for a run. ID is its row in the chat, if any.
type ChatMessage struct {
	ID, Text    string
	Attachments uploads.Attachments
}

// Pending is a message that the agent did not read yet.
type Pending struct {
	MessageID, Text string
	Attachments     uploads.Attachments
	// Held is a message for the next turn. Any other joined the running turn.
	Held bool
	// after is the last visor event before the message.
	after uint64
	// ready means that the next output of the agent comes after the message.
	ready bool
}

// JoinPending makes one message of list.
func JoinPending(list []Pending) ChatMessage {
	var m ChatMessage
	texts := make([]string, len(list))
	for i, p := range list {
		texts[i] = p.Text
		m.Attachments = append(m.Attachments, p.Attachments...)
	}
	m.Text = strings.Join(texts, "\n\n")
	return m
}

// PendingIDs gives the message ids of list.
func PendingIDs(list []Pending) []string {
	ids := make([]string, len(list))
	for i, p := range list {
		ids[i] = p.MessageID
	}
	return ids
}

// Unread holds the messages of one session that its agent did not read. No
// harness reports a read, so Observe finds it in the events: the agent gets a
// joined message after the running tools, and a held one after the turn.
type Unread struct {
	// Harness is the base harness of the session.
	Harness string

	mu    sync.Mutex
	list  []Pending
	tools map[string]bool // the running tools
	turns int             // the results of the session
	last  uint64          // the visor event of the last result
	ended bool            // the last result ends its turn well
}

// Add records a message that the session got during its work.
func (u *Unread) Add(p Pending) {
	u.mu.Lock()
	defer u.mu.Unlock()
	u.list = append(u.list, p)
}

// Turns counts the results of the session. Read it before a send.
func (u *Unread) Turns() int {
	u.mu.Lock()
	defer u.mu.Unlock()
	return u.turns
}

// AddSent records a message after its send, which started after turns results.
// The turn can end before the send returns. AddSent reports whether the agent
// read the message in that turn.
func (u *Unread) AddSent(p Pending, turns int) bool {
	u.mu.Lock()
	defer u.mu.Unlock()
	if u.turns != turns && (u.last == 0 || u.last > p.after) { // not a result of a replay
		if u.ended && !p.Held {
			return true
		}
		p.ready = true
	}
	u.list = append(u.list, p)
	return false
}

// Waits reports whether a message is not read.
func (u *Unread) Waits() bool {
	u.mu.Lock()
	defer u.mu.Unlock()
	return len(u.list) > 0
}

// OwnTurn reports whether the harness starts a turn by itself after a result,
// with the joined messages that the last turn did not read. Only Claude does.
func (u *Unread) OwnTurn() bool {
	u.mu.Lock()
	defer u.mu.Unlock()
	return u.ownQueue() && u.joined()
}

// Joined reports whether a message that joined a turn is not read.
func (u *Unread) Joined() bool {
	u.mu.Lock()
	defer u.mu.Unlock()
	return u.joined()
}

// Take removes and returns all messages.
func (u *Unread) Take() []Pending { return u.take(func(Pending) bool { return true }) }

// TakeJoined removes and returns the messages that joined a turn.
func (u *Unread) TakeJoined() []Pending { return u.take(func(p Pending) bool { return !p.Held }) }

// Observe folds one event of the session, and returns the ids of the messages
// that the agent read.
func (u *Unread) Observe(ev visor.Event) []string {
	u.mu.Lock()
	defer u.mu.Unlock()
	switch ev.Type {
	case agentwire.EventTool:
		return u.observeTool(ev)
	case agentwire.EventAssistant, agentwire.EventThought:
		if ev.Text != "" {
			return u.read(func(p Pending) bool { return p.ready })
		}
	case agentwire.EventResult:
		clear(u.tools)
		u.boundary(ev.Seq, true)
		u.turns, u.last = u.turns+1, ev.Seq
		// A turn that ends well read all that joined it, except in Claude.
		u.ended = !u.ownQueue() && (ev.Result == nil || !ev.Result.IsError)
		if u.ended {
			return u.read(func(p Pending) bool { return p.ready && !p.Held })
		}
	}
	return nil
}

func (u *Unread) observeTool(ev visor.Event) []string {
	if ev.Tool == nil {
		return nil
	}
	id := ev.Tool.ID
	if s := ev.Tool.Status; s == "completed" || s == "failed" || s == "cancelled" {
		delete(u.tools, id)
		if len(u.tools) == 0 {
			u.boundary(ev.Seq, false)
		}
		return nil
	}
	if u.tools[id] {
		return nil // an update of a running tool
	}
	if u.tools == nil {
		u.tools = map[string]bool{}
	}
	u.tools[id] = true
	return u.read(func(p Pending) bool { return p.ready })
}

// boundary marks the messages that the agent gets at event seq. Seq 0 is an
// event of a session in this process.
func (u *Unread) boundary(seq uint64, held bool) {
	for i, p := range u.list {
		if (held || !p.Held) && (seq == 0 || seq > p.after) {
			u.list[i].ready = true
		}
	}
}

func (u *Unread) read(pick func(Pending) bool) []string {
	got := u.takeLocked(pick)
	return PendingIDs(got)
}

func (u *Unread) take(pick func(Pending) bool) []Pending {
	u.mu.Lock()
	defer u.mu.Unlock()
	return u.takeLocked(pick)
}

func (u *Unread) takeLocked(pick func(Pending) bool) []Pending {
	var out, rest []Pending
	for _, p := range u.list {
		if pick(p) {
			out = append(out, p)
		} else {
			rest = append(rest, p)
		}
	}
	u.list = rest
	return out
}

func (u *Unread) ownQueue() bool { return u.Harness == agentcli.Claude }

func (u *Unread) joined() bool {
	return slices.ContainsFunc(u.list, func(p Pending) bool { return !p.Held })
}

// BindUnread sets the function that gets the unread messages of a run of a
// chat that ended.
func (s *Service) BindUnread(fn func(ctx context.Context, run *Run, list []Pending) error) {
	s.mu.Lock()
	s.onUnread = fn
	s.mu.Unlock()
}

// ReadNow stops the running step of a run, so that the agent reads the
// messages that wait. The run continues, and does not show as stopped.
func (s *Service) ReadNow(ctx context.Context, runID string) error {
	cr := s.cliRunFor(runID)
	if cr == nil || cr.isTerminal() {
		return fmt.Errorf("read now in run %s: %w", runID, ErrNotRunning)
	}
	if !cr.unread.Waits() {
		return fmt.Errorf("read now in run %s: %w", runID, ErrNothingUnread)
	}
	cr.readNow.Store(true)
	if err := cr.sess.Interrupt(ctx); err != nil {
		cr.readNow.Store(false)
		return fmt.Errorf("read now in run %s: %w", runID, err)
	}
	return nil
}

// noteMessages writes the run event kind for the messages ids.
func (s *Service) noteMessages(ctx context.Context, runID, kind string, ids []string) {
	if len(ids) > 0 {
		s.AddEvent(ctx, runID, kind, "trebi", map[string]string{"message_ids": strings.Join(ids, ",")})
	}
}

// addUnread records a message that the session got during its work, and gives
// the facts of its user event. attachCLI reads them again. turns is the count
// of results before the send.
func (s *Service) addUnread(ctx context.Context, runID string, cr *cliRun, p Pending, turns int, detail map[string]string) {
	detail["message_id"], detail["unread"] = p.MessageID, "true"
	detail["after"] = strconv.FormatUint(p.after, 10)
	if cr.unread.AddSent(p, turns) {
		s.noteMessages(ctx, runID, eventMessageRead, []string{p.MessageID})
		return
	}
	if cr.isTerminal() { // the run ended at the same time
		s.giveBack(ctx, runID, cr)
	}
}

// unreadSince gives the messages of runID that no event reports as read,
// requeued, or dropped.
func (s *Service) unreadSince(ctx context.Context, runID string) ([]Pending, error) {
	evs, err := s.allEvents(ctx, runID)
	if err != nil {
		return nil, err
	}
	var list []Pending
	gone := map[string]bool{}
	for _, ev := range evs {
		for _, id := range eventMessages(ev) {
			gone[id] = true
		}
		var d map[string]string
		if ev.Kind == "user" && json.Unmarshal(ev.Detail, &d) == nil && d["unread"] == "true" {
			after, _ := strconv.ParseUint(d["after"], 10, 64) // addUnread writes it
			list = append(list, Pending{MessageID: d["message_id"], Text: d["text"], Held: d["delivery"] == string(agentwire.DeliveryHeld), after: after})
		}
	}
	return slices.DeleteFunc(list, func(p Pending) bool { return gone[p.MessageID] }), nil
}

// eventMessages gives the ids of the messages that ev is about.
func eventMessages(ev RunEvent) []string {
	var d struct {
		IDs string `json:"message_ids"`
	}
	if json.Unmarshal(ev.Detail, &d) != nil || d.IDs == "" {
		return nil
	}
	return strings.Split(d.IDs, ",")
}

// sendUnread sends the joined messages that an interrupted turn did not read
// as the next prompt. The prompt continues the work.
func (s *Service) sendUnread(ctx context.Context, runID string, cr *cliRun) error {
	list := cr.unread.TakeJoined()
	m := JoinPending(list)
	m.Text = strings.TrimSpace(m.Text + "\n\n" + ReadNowPrompt)
	d, err := s.promptCLI(ctx, runID, cr, "followup", m, OriginReadNow)
	if err == nil && d == agentwire.DeliveryPrompted {
		s.noteMessages(ctx, runID, eventMessageRead, PendingIDs(list))
		return nil
	}
	for _, p := range list {
		cr.unread.Add(Pending{MessageID: p.MessageID, Text: p.Text, Attachments: p.Attachments, Held: d == agentwire.DeliveryHeld})
	}
	if cr.isTerminal() {
		s.giveBack(ctx, runID, cr)
	}
	return err
}

// awaitOwnTurn sends the unread messages when the harness does not start its
// own turn with them.
func (s *Service) awaitOwnTurn(runID string, cr *cliRun) {
	cr.ownTurn = time.AfterFunc(OwnTurnWait, func() {
		ctx := context.Background()
		if !cr.unread.Joined() { // a person stopped the work
			s.terminateCLI(ctx, runID, cr, StatusExited, EndKill, cr.usageSoFar())
			return
		}
		if err := s.sendUnread(ctx, runID, cr); err != nil && !cr.isTerminal() {
			s.log.Warn("send the unread messages", "run", runID, "error", err)
			s.terminateCLI(ctx, runID, cr, StatusFailed, EndLaunch, cr.usageSoFar())
		}
	})
}

// giveBack hands over the messages that the agent of an ended run did not
// read. A run with no chat has no next run for them. The session of a detached
// run lives, and the next daemon finds them.
func (s *Service) giveBack(ctx context.Context, runID string, cr *cliRun) {
	if cr.detached.Load() {
		return
	}
	list := cr.unread.Take()
	if len(list) == 0 {
		return
	}
	s.mu.RLock()
	requeue := s.onUnread
	s.mu.RUnlock()
	run, err := s.Get(ctx, runID)
	if err == nil && run.ConversationID != "" && requeue != nil {
		if err = requeue(ctx, run, list); err == nil {
			s.noteMessages(ctx, runID, eventMessageRequeued, PendingIDs(list))
			return
		}
	}
	if err != nil {
		s.log.Warn("give back the unread messages", "run", runID, "error", err)
	}
	for _, p := range list {
		s.AddEvent(ctx, runID, eventMessageDropped, "trebi", map[string]string{
			"message_ids": p.MessageID, "text": s.clip(runID, p.Text, maxMessageEventBytes), "reason": "the run ended before the agent read the message",
		})
	}
}

// markSeen ends the wait of the messages list: a person stopped the work.
func (s *Service) markSeen(ctx context.Context, runID string, list []Pending) {
	s.noteMessages(ctx, runID, eventMessageRead, PendingIDs(list))
}
