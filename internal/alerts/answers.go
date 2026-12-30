package alerts

import (
	"cmp"
	"context"
	"maps"
	"time"

	"github.com/trebi-ai/trebi/internal/conversations"
	"github.com/trebi-ai/trebi/internal/notify"
	"github.com/trebi-ai/trebi/internal/runs"
	"github.com/trebi-ai/trebi/internal/store"
)

const (
	// answerMaxAge is the age of an event that still gives a notice.
	answerMaxAge = 10 * time.Minute
	// replyWait is how long a finished turn waits for its text. Trebi can
	// store the text after the end of the turn. A turn with no text gives
	// no notice.
	replyWait = 10 * time.Second
	// replySlack covers a text that is stored with an earlier time.
	replySlack = 5 * time.Second
)

// The states of an assistant session on conversation.updated.
const (
	assistantRunning = "running"
	assistantWaiting = "waiting"
	assistantIdle    = "idle"
	assistantError   = "error"
)

// chatState is the last state of a chat on the bus. since is its start.
type chatState struct {
	status string
	since  time.Time
}

// doneTurn is a finished turn that waits for its text. since is the start
// of the turn.
type doneTurn struct {
	agent     string
	failed    bool
	since, at time.Time
}

// setChatState notes the state of a chat and returns the one before. A new
// state ends the wait for the text of the turn before.
func (s *Service) setChatState(ev store.StreamEvent, status string) chatState {
	s.mu.Lock()
	defer s.mu.Unlock()
	prev := s.chats[ev.ID]
	if prev.status != status {
		s.chats[ev.ID] = chatState{status: status, since: ev.TS}
		delete(s.doneTurns, ev.ID)
	}
	return prev
}

func (s *Service) noteDone(ev store.StreamEvent, t doneTurn) {
	if s.opts.Now().Sub(ev.TS) > answerMaxAge {
		return
	}
	t.at = ev.TS
	s.mu.Lock()
	s.doneTurns[ev.ID] = t
	s.mu.Unlock()
}

// onChatActivity notes the end of a turn of an agent run. A job run, a
// stopped turn, and a run that ends after its last turn give no notice.
func (s *Service) onChatActivity(ctx context.Context, ev store.StreamEvent, attrs map[string]string) {
	status := runs.WorkState(attrs["status"])
	if status == "" {
		return
	}
	prev := s.setChatState(ev, string(status))
	if (status != runs.WorkDone && status != runs.WorkFailed) || prev.status == string(status) || prev.status == string(runs.WorkDone) {
		return
	}
	var kind, agent string
	if err := s.st.DB().QueryRowContext(ctx, `SELECT COALESCE(kind,''), COALESCE(job_id,'') FROM runs WHERE id=?`, attrs["run_id"]).
		Scan(&kind, &agent); err != nil || kind != runs.KindAgent {
		return
	}
	s.noteDone(ev, doneTurn{agent: agent, failed: status == runs.WorkFailed, since: prev.since})
}

// onChatUpdated closes the notices of a chat that a person read. For a chat
// with the assistant, it opens a notice when the assistant asks for a
// permission, and notes the end of its turn.
func (s *Service) onChatUpdated(ctx context.Context, ev store.StreamEvent, attrs map[string]string) {
	status := attrs["status"]
	if status == "" {
		if err := s.clearRead(ctx, ev.ID); err != nil {
			s.log.Warn("notice of a read chat", "conversation", ev.ID, "error", err)
		}
		return
	}
	prev := s.setChatState(ev, status)
	if prev.status == status {
		return
	}
	if prev.status == assistantWaiting {
		if err := s.clearNotices(ctx, `conversation_id=? AND kind=? AND inbox_id=''`, ev.ID, string(notify.NoticeNeeds)); err != nil {
			s.log.Warn("notice of a permission", "conversation", ev.ID, "error", err)
		}
	}
	switch status {
	case assistantWaiting:
		if s.opts.Now().Sub(ev.TS) <= answerMaxAge {
			s.noticeChat(ctx, ev.ID, chatNotice{kind: notify.NoticeNeeds, verb: needsOK, body: "Use a tool", at: ev.TS})
		}
	case assistantIdle, assistantError:
		if prev.status == assistantRunning || prev.status == assistantWaiting {
			s.noteDone(ev, doneTurn{failed: status == assistantError, since: prev.since})
		}
	}
}

// sweepAnswers opens the notice of each finished turn that has its text.
func (s *Service) sweepAnswers(ctx context.Context, now time.Time) {
	s.mu.Lock()
	turns := maps.Clone(s.doneTurns)
	s.mu.Unlock()
	for chat, t := range turns {
		answered := t.failed || s.replied(ctx, chat, t.since)
		if !answered && now.Sub(t.at) < replyWait {
			continue
		}
		s.mu.Lock()
		delete(s.doneTurns, chat)
		s.mu.Unlock()
		if !answered {
			continue
		}
		n := chatNotice{kind: notify.NoticeAnswer, verb: " answered", agent: t.agent, at: t.at}
		if t.failed {
			n.verb = " stopped with a problem"
		}
		s.noticeChat(ctx, chat, n)
	}
}

// chatNotice is a notice of a chat with no Inbox item. verb follows the
// name of the agent in the title. agent is the id of the agent.
type chatNotice struct {
	kind       notify.NoticeKind
	verb, body string
	agent      string
	at         time.Time
}

// noticeChat opens the notice of a chat for each person of it. An answer
// goes only to a person who wants it and has an app that reports its use.
// A chat that came from a channel gets none.
func (s *Service) noticeChat(ctx context.Context, chat string, n chatNotice) {
	conv, err := s.conv.Get(ctx, chat)
	if err != nil || conv.OriginChannel != conversations.ChannelUI {
		return
	}
	who := cmp.Or(s.agentTitle(ctx, conv.Workspace, conv.OperatorName), assistantName)
	b, now := s.railBook(), s.opts.Now()
	for _, person := range s.chatPeople(conv) {
		if n.kind == notify.NoticeAnswer {
			prefs, err := s.prefs(ctx, person)
			if err != nil || !prefs.wants(cmp.Or(conv.OperatorID, n.agent)) || s.readSince(ctx, person, chat, n.at) {
				continue
			}
		}
		quiet, _ := b.rail(ctx, conv.Workspace, person).Quiet.Window(now)
		if err := s.openNotice(ctx, person, noticeInput{
			kind: n.kind, title: who + n.verb, subtitle: conv.Title, body: n.body, chat: chat, push: true, silent: quiet,
		}); err != nil {
			s.log.Warn("notice of chat", "conversation", chat, "person", person, "error", err)
		}
	}
}

// clearRead closes the notices of a chat for each person who read it after
// the notice took its place.
func (s *Service) clearRead(ctx context.Context, chat string) error {
	rows, err := s.st.DB().QueryContext(ctx, `SELECT id, person, updated_at FROM notices
		WHERE conversation_id=? AND closed_at IS NULL AND place NOT IN ('',?)`, chat, string(notify.PlaceHold))
	if err != nil {
		return err
	}
	type open struct {
		id, person string
		at         storeTime
	}
	var list []open
	for rows.Next() {
		var o open
		if err := rows.Scan(&o.id, &o.person, &o.at); err != nil {
			_ = rows.Close() // the scan error wins
			return err
		}
		list = append(list, o)
	}
	if err := rows.Close(); err != nil {
		return err
	}
	for _, o := range list {
		if !s.readSince(ctx, o.person, chat, time.Time(o.at)) {
			continue
		}
		if err := s.clearNotices(ctx, `id=?`, o.id); err != nil {
			return err
		}
	}
	return nil
}

// readSince reports whether a person read a chat after at. The mark of the
// owner is also under no name: that is the app on this machine.
func (s *Service) readSince(ctx context.Context, person, chat string, at time.Time) bool {
	names := []any{chat, person, person}
	if s.isOwner(person) {
		names[2] = ""
	}
	var read storeTime
	err := s.st.DB().QueryRowContext(ctx, `SELECT MAX(read_at) FROM conversation_marks WHERE conversation_id=? AND person IN (?,?)`, names...).Scan(&read)
	return err == nil && time.Time(read).After(at)
}

// replied reports whether the newest message of a chat is a text of the
// agent from after since.
func (s *Service) replied(ctx context.Context, chat string, since time.Time) bool {
	var role string
	var at storeTime
	err := s.st.DB().QueryRowContext(ctx, `SELECT role, created_at FROM conversation_messages
		WHERE conversation_id=? AND role IN (?,?) ORDER BY id DESC LIMIT 1`, chat, conversations.RoleUser, conversations.RoleAssistant).Scan(&role, &at)
	return err == nil && role == conversations.RoleAssistant && !time.Time(at).Before(since.Add(-replySlack))
}
