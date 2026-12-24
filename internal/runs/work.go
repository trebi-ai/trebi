package runs

import (
	"cmp"
	"context"
	"slices"
	"strings"
	"time"

	agentwire "github.com/trebi-ai/agent-wire"
	"github.com/trebi-ai/trebi/internal/agentcli"
	"github.com/trebi-ai/trebi/internal/store"
)

// WorkState is the state of one work.
type WorkState string

// The work states of /v1. Only a chat has a queued work.
const (
	WorkQueued  WorkState = "queued"
	WorkWorking WorkState = "working"
	WorkWaiting WorkState = "waiting"
	WorkDone    WorkState = "done"
	WorkStopped WorkState = "stopped"
	WorkFailed  WorkState = "failed"
)

const (
	// MaxWorks bounds the works of one chat.
	MaxWorks = 20
	// maxWorkItems bounds the items of one work. Actions counts all actions.
	maxWorkItems = 200
)

// Work is one period from a prompt to the answer.
type Work struct {
	RunID     string     `json:"run_id,omitempty"`
	State     WorkState  `json:"state"`
	StartedAt time.Time  `json:"started_at"`
	EndedAt   *time.Time `json:"ended_at,omitempty"`
	Actions   int        `json:"actions"`
	Items     []WorkItem `json:"items"`
	// last is the time of the newest entry.
	last time.Time
}

// WorkItem is one action or one progress note of a work.
type WorkItem struct {
	Type    string        `json:"type"` // action|note
	At      time.Time     `json:"at"`
	Verb    agentcli.Verb `json:"verb,omitempty"`
	Subject string        `json:"subject,omitempty"`
	Text    string        `json:"text,omitempty"`
	Running bool          `json:"running,omitempty"`
}

// BuildWorks groups the turns of a transcript into works. stops are the times
// of the stops of a person. The last work stays open, unless a stop ended it:
// the caller knows the state of its session.
func BuildWorks(turns []agentcli.Turn, stops []time.Time) []Work {
	turns = slices.Clone(turns)
	slices.SortStableFunc(turns, func(a, b agentcli.Turn) int { return a.At.Compare(b.At) })
	works := []Work{}
	for _, t := range turns {
		if t.Role == "user" && t.Delivery == string(agentwire.DeliveryPrompted) && t.Origin != OriginMemoryFix {
			works = append(works, Work{State: WorkWorking, StartedAt: t.At, Items: []WorkItem{}, last: t.At})
			continue
		}
		if len(works) == 0 {
			continue
		}
		works[len(works)-1].take(t)
	}
	for _, at := range stops {
		for i := len(works) - 1; i >= 0; i-- {
			if !works[i].StartedAt.After(at) {
				works[i].State = WorkStopped
				break
			}
		}
	}
	for i := range works {
		switch {
		case works[i].State == WorkStopped:
			works[i].Settle(WorkStopped)
		case i < len(works)-1:
			works[i].Settle(WorkDone)
		}
	}
	return works
}

// Settle sets the state of the work. An ended work has an end time and no
// running action.
func (w *Work) Settle(state WorkState) {
	w.State = state
	if state == WorkWorking || state == WorkWaiting {
		return
	}
	end := w.last
	w.EndedAt = &end
	for i := range w.Items {
		w.Items[i].Running = false
	}
}

// take adds the items of one turn after the prompt.
func (w *Work) take(t agentcli.Turn) {
	w.last = t.At
	switch t.Role {
	case "user":
		if t.Origin == OriginMessage || t.Origin == OriginCoalesce {
			w.add(WorkItem{Type: "action", At: t.At, Verb: agentcli.VerbReadMessage})
		}
	case "assistant":
		if isProgressNote(t.Text) {
			w.add(WorkItem{Type: "note", At: t.At, Text: strings.TrimSpace(t.Text)})
		}
	case "tools":
		for _, c := range t.Tools {
			if c.Verb != "" {
				w.add(WorkItem{Type: "action", At: t.At, Verb: c.Verb, Subject: c.Subject, Running: c.Running})
			}
		}
	}
}

func (w *Work) add(item WorkItem) {
	if item.Type == "action" {
		w.Actions++
	}
	w.Items = append(w.Items, item)
	if len(w.Items) > maxWorkItems {
		w.Items = w.Items[1:]
	}
}

// isProgressNote reports whether a text is one italic line (progressNote).
func isProgressNote(text string) bool {
	t := strings.TrimSpace(text)
	return len(t) > 2 && t[0] == '_' && t[len(t)-1] == '_' && !strings.Contains(t, "\n")
}

// Works gives the works of a run, oldest first. The state of the last work
// comes from the run and its session.
func (s *Service) Works(ctx context.Context, run *Run) ([]Work, error) {
	evs, err := s.allEvents(ctx, run.ID)
	if err != nil {
		return nil, err
	}
	turns := turnsOf(evs)
	var stops []time.Time
	for _, ev := range evs {
		switch ev.Kind {
		case eventTurnStopped:
			stops = append(stops, ev.At)
		case eventTurnStarted:
			turns = append(turns, agentcli.Turn{Role: "user", At: ev.At, Delivery: string(agentwire.DeliveryPrompted)})
		}
	}
	works := BuildWorks(turns, stops)
	s.mu.RLock()
	session := s.sessions[run.ID]
	s.mu.RUnlock()
	state := endedState(run.Status, run.EndReason)
	if run.Status == StatusRunning {
		state = sessionState(session.State)
	}
	if len(works) == 0 {
		// A pane run records no prompt event: the whole run is one work.
		last := cmp.Or(session.Since, run.StartedAt)
		if run.EndedAt != nil {
			last = *run.EndedAt
		}
		works = []Work{{StartedAt: run.StartedAt, Items: []WorkItem{}, last: last}}
	}
	if last := &works[len(works)-1]; last.State != WorkStopped {
		last.Settle(state)
	}
	for i := range works {
		works[i].RunID = run.ID
	}
	return works, nil
}

// sessionState is the work state of a live run.
func sessionState(state SessionState) WorkState {
	switch state {
	case SessionWaiting:
		return WorkWaiting
	case SessionIdle:
		return WorkDone
	}
	return WorkWorking
}

// endedState is the work state of a run that does not run.
func endedState(status Status, end EndReason) WorkState {
	switch {
	case status == StatusParked:
		return WorkWaiting
	case status == StatusFailed, status == StatusTimedOut, status == StatusExited && end == EndSessionGone:
		return WorkFailed
	case status == StatusExited && end == EndKill:
		return WorkStopped
	}
	return WorkDone
}

// ConversationRuns gives the newest runs of an agent chat, newest first,
// without pruned runs.
func (s *Service) ConversationRuns(ctx context.Context, conversationID string) ([]*Run, error) {
	list, err := s.List(ctx, ListOpts{Conversation: conversationID, Limit: 2 * MaxWorks})
	if err != nil {
		return nil, err
	}
	list = slices.DeleteFunc(list, func(r *Run) bool {
		kind := kindOrDefault(r.Kind)
		return r.PrunedAt != nil || (kind != KindAgent && kind != KindJob)
	})
	return list[:min(len(list), MaxWorks)], nil
}

// publishActivity tells the live clients of a chat that the work of a run
// changed. state is set only on a change of state.
func (s *Service) publishActivity(ctx context.Context, runID string, state WorkState) {
	var conversation string
	_ = s.st.DB().QueryRowContext(ctx, `SELECT COALESCE(conversation_id,'') FROM runs
		WHERE id=? AND COALESCE(kind,?) IN (?,?)`, runID, KindJob, KindAgent, KindJob).Scan(&conversation) // no row is no chat
	if conversation == "" {
		return
	}
	attrs := map[string]string{"run_id": runID}
	if state != "" {
		attrs["status"] = string(state)
	}
	if _, err := s.st.Append(ctx, store.BusEvent{Topic: "conversation.activity", Entity: "conversation", EntityID: conversation, Attrs: attrs}); err != nil {
		s.log.Warn("conversation.activity append", "run", runID, "error", err)
	}
}
