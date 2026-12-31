package alerts

import (
	"cmp"
	"context"
	"errors"
	"fmt"
	"net/url"
	"strings"
	"sync"
	"time"
	"unicode"

	"github.com/oklog/ulid/v2"
	"github.com/trebi-ai/trebi/internal/audience"
	"github.com/trebi-ai/trebi/internal/notify"
	"github.com/trebi-ai/trebi/internal/outbox"
)

const (
	// maxNoticeTitle is the most characters of the title of a notice.
	maxNoticeTitle = 120
	// maxNoticeText is the most bytes of its text.
	maxNoticeText = 10_000
	// maxNoticeKey is the most characters of its key.
	maxNoticeKey = 100
)

// Notice is news of a job or an agent for people. It goes to the Inbox and the
// next digest. News from a chat that the person is not in goes out at once, in
// the order of that person.
type Notice struct {
	Workspace string
	// Agent is the index name of the agent that tells the news.
	Agent string
	// JobID and RunID are those of the run that sends it, else empty.
	JobID, RunID string
	// To names people of the workspace. Empty is the people of the agent,
	// or the admins with no agent.
	To []string
	// Title is one line. Text is Markdown.
	Title, Text string
	// Urgent sends a push at once.
	Urgent bool
	// Key names news that replaces itself: a new notice closes the open
	// one with the same key.
	Key string
	// ArtifactID is the page that the notice opens, else empty.
	ArtifactID string
	// From names the people of the chat that sends the news. Empty is a job
	// with no chat.
	From []string
}

// NoticeResult is what happened with a notice: its items, and one row for each
// person.
type NoticeResult struct {
	IDs    []string `json:"ids"`
	People []Reach  `json:"people"`
}

// Reach is what happened with a notice for one person. Text is the sentence
// for the agent. At is the time of a later step, in the zone of the person.
type Reach struct {
	Person  string     `json:"person"`
	InboxID string     `json:"inbox_id"`
	State   ReachState `json:"state"`
	Via     string     `json:"via,omitempty"`
	At      *time.Time `json:"at,omitempty"`
	Silent  bool       `json:"silent,omitempty"`
	Text    string     `json:"text"`
}

// ReachState says how far a notice came.
type ReachState string

const (
	ReachSent    ReachState = "sent"
	ReachApp     ReachState = "app"
	ReachWaiting ReachState = "waiting"
	ReachDigest  ReachState = "digest"
	ReachInbox   ReachState = "inbox"
	ReachFailed  ReachState = "failed"
	ReachSending ReachState = "sending"
)

// Notify puts a notice in the Inbox of its people, sends what is due now, and
// tells what happened for each person. It goes on when the caller gives up. A
// bad notice wraps ErrInvalid.
func (s *Service) Notify(ctx context.Context, n Notice) (NoticeResult, error) {
	ctx = context.WithoutCancel(ctx)
	res := NoticeResult{IDs: []string{}, People: []Reach{}}
	if err := n.clean(); err != nil {
		return res, err
	}
	to, err := s.noticePeople(ctx, n)
	if err != nil {
		return res, err
	}
	o := RaiseOpts{
		Kind: KindJobNotice, WorkspaceID: n.Workspace, Title: n.Title, Body: n.Text,
		JobID: n.JobID, RunID: n.RunID, Signals: Signals{AgentUrgent: n.Urgent, From: n.From},
	}
	if n.JobID == "" {
		o.JobName = n.Agent
	}
	if n.ArtifactID != "" {
		o.Actions = []InboxAction{{Kind: ActionReview, Route: "/artifacts/" + url.PathEscape(n.ArtifactID), Label: "Open the page"}}
	}
	subject := "notice/" + n.Workspace + "/" + cmp.Or(n.JobID, n.Agent) + "/" + cmp.Or(n.Key, ulid.Make().String())
	for _, f := range to {
		o.For, o.Subject = f, subject+"/"+strings.ToLower(f.Person)
		if n.Key != "" {
			if err := s.ResolveSubject(ctx, o.Subject, DoneBySystem); err != nil {
				return res, err
			}
		}
		id, err := s.Raise(ctx, o)
		if err != nil {
			return res, err
		}
		res.IDs = append(res.IDs, id)
	}
	if err := s.sendNotice(ctx, res.IDs); err != nil {
		return res, err
	}
	res.People, err = s.reachAll(ctx, res.IDs)
	return res, err
}

// clean removes the control characters of a notice and checks its size.
func (n *Notice) clean() error {
	n.Title, n.Text = sanitizeText(n.Title), cleanMarkdown(n.Text)
	switch {
	case n.Title == "":
		return fmt.Errorf("%w: title is required", ErrInvalid)
	case len([]rune(n.Title)) > maxNoticeTitle:
		return fmt.Errorf("%w: the title has more than %d characters; put the details in the text", ErrInvalid, maxNoticeTitle)
	case len(n.Text) > maxNoticeText:
		return fmt.Errorf("%w: the text has more than %d bytes; save an artifact and name it", ErrInvalid, maxNoticeText)
	case len(n.Key) > maxNoticeKey:
		return fmt.Errorf("%w: the key has more than %d characters", ErrInvalid, maxNoticeKey)
	}
	return nil
}

// sendNotice runs the due steps of new items, each person at the same time,
// and waits at most NoticeWait. A send that is still open goes on: the time
// limit of its connection ends it.
func (s *Service) sendNotice(ctx context.Context, ids []string) error {
	if s.skipNotify() {
		return nil
	}
	now := s.opts.Now()
	var wg sync.WaitGroup
	for _, id := range ids {
		due, err := s.dueRails(ctx, now, id)
		if err != nil {
			return err
		}
		for _, r := range due {
			wg.Go(func() { s.sweepPerson(ctx, s.railBook(), map[string]*InboxItem{}, r, now) })
		}
	}
	done := make(chan struct{})
	go func() { wg.Wait(); close(done) }()
	select {
	case <-done:
	case <-time.After(s.opts.NoticeWait):
	}
	return nil
}

// reachAll tells what happened with each person of the items.
func (s *Service) reachAll(ctx context.Context, ids []string) ([]Reach, error) {
	out := []Reach{}
	b, now := s.railBook(), s.opts.Now()
	for _, id := range ids {
		it, err := s.railItem(ctx, id)
		if err != nil || it == nil {
			return out, err
		}
		rows, err := s.railRows(ctx, `p.inbox_id = ?`, id)
		if err != nil {
			return out, err
		}
		for _, r := range rows {
			reach, err := s.reach(ctx, b, *it, r, now)
			if err != nil {
				return out, err
			}
			out = append(out, reach)
		}
	}
	return out, nil
}

// reach reads what happened with an item for one person. It reads the stored
// rows only, so it is true also when the sweep ran the step.
func (s *Service) reach(ctx context.Context, b *railBook, it InboxItem, r railRow, now time.Time) (Reach, error) {
	out := Reach{Person: r.person, InboxID: it.ID}
	rail := b.rail(ctx, r.ws, r.person).For(it.AlertKind, it.Signals.AgentUrgent, it.Signals.direct(r.person))
	for i := min(r.step, len(rail.Order)-1); i >= 0; i-- {
		st := rail.Order[i]
		if st.Via == notify.ViaApp {
			if i < r.step && b.canShow(ctx, r.person) {
				out.State, out.Via, out.Silent = ReachApp, st.Via, b.silent(ctx, it, r.person, now)
				out.Text = "A notice goes to the app of " + r.person
				if out.Silent {
					out.Text += " with no sound"
				}
				if quiet, _ := rail.Quiet.Window(now); quiet && !Urgent(rail.UrgentOn(), it, now) {
					out.Text += ", because of quiet hours"
				}
				out.Text += "."
				return out, nil
			}
			continue
		}
		row, err := s.outboxRow(ctx, stepKey(it.ID, i, r.person))
		if err != nil {
			return out, err
		}
		if row.ID != "" {
			return s.reachRow(ctx, b, it, r, rail, row, i, now), nil
		}
	}
	return s.reachNext(ctx, b, it, r, rail, now), nil
}

// outboxRow is the outbox row of a key, or a zero row.
func (s *Service) outboxRow(ctx context.Context, key string) (outbox.Row, error) {
	if s.opts.Outbox == nil {
		return outbox.Row{}, nil
	}
	row, err := s.opts.Outbox.ByKey(ctx, key)
	if errors.Is(err, outbox.ErrNotFound) {
		return outbox.Row{}, nil
	}
	return row, err
}

// reachRow tells the state of the message of step i.
func (s *Service) reachRow(ctx context.Context, b *railBook, it InboxItem, r railRow, rail notify.Rail, row outbox.Row, i int, now time.Time) Reach {
	via := rail.Order[i].Via
	out := Reach{Person: r.person, InboxID: it.ID, Via: via}
	on := s.viaText(via)
	switch {
	case row.Status == outbox.StatusSent:
		out.State, out.Text = ReachSent, "Sent to "+r.person+" "+on+"."
	case row.Status == outbox.StatusFailed || row.Status == outbox.StatusCanceled:
		out.State, out.Text = ReachFailed, "Trebi could not send to "+r.person+" "+on+". It is in the Inbox."
		if next := s.reachNext(ctx, b, it, r, rail, now); r.step > i && next.At != nil {
			out.At = next.At
			out.Text += " It goes out " + s.viaText(next.Via) + " " + clockText(*next.At, now) + "."
		}
	case row.HoldReason != "":
		out.State = ReachWaiting
		out.Text = "In the Inbox of " + r.person + ". It goes out " + on + " after a login to that connection. No message was sent."
	case row.Status == outbox.StatusPending && row.NextAttemptAt != nil && row.NextAttemptAt.After(now):
		at := row.NextAttemptAt.In(rail.Quiet.Location())
		out.State, out.At = ReachWaiting, &at
		out.Text = "In the Inbox of " + r.person + ". The send " + on + " did not work. Trebi tries again " + clockText(at, now) + ". No message was sent."
	default:
		out.State, out.Text = ReachSending, "Trebi sends it to "+r.person+" "+on+" now."
	}
	return out
}

// nextStep is the first step from the step of the row that can reach the
// person. A row waits at the digest, so no step after it counts.
func (s *Service) nextStep(ctx context.Context, b *railBook, r railRow, rail notify.Rail) (notify.RailStep, bool) {
	if r.next.IsZero() || (r.state != RailOpen && r.state != RailDaily) {
		return notify.RailStep{}, false
	}
	for i := r.step; i < len(rail.Order); i++ {
		st := rail.Order[i]
		if st.Daily {
			st.To = "" // the digest goes to the address of the person
		}
		if _, err := s.stepTo(ctx, b, r.ws, r.person, st); err == nil || st.Daily {
			return st, err == nil
		}
	}
	return notify.RailStep{}, false
}

// reachNext tells the first step from the step of the row that can reach the
// person, and its time. With no such step, the item is in the Inbox only.
func (s *Service) reachNext(ctx context.Context, b *railBook, it InboxItem, r railRow, rail notify.Rail, now time.Time) Reach {
	out := Reach{Person: r.person, InboxID: it.ID, State: ReachInbox, Text: "In the Inbox of " + r.person + " only. No message was sent."}
	if it.DoneBy == DoneByOff {
		out.Text = "News of this kind is off, so " + r.person + " does not see it. No message was sent."
		return out
	}
	st, ok := s.nextStep(ctx, b, r, rail)
	if !ok {
		return out
	}
	out.Via = st.Via
	in, on := "In the Inbox of "+r.person+". ", s.viaText(st.Via)
	at := r.next
	if st.Daily {
		if r.state != RailDaily {
			at = rail.NextDigest(at)
		}
		at = at.In(rail.Quiet.Location())
		out.State, out.At, out.Text = ReachDigest, &at, in+"It goes out "+clockText(at, now)+". No message was sent."
		return out
	}
	out.State, in = ReachWaiting, in+"It"
	if st.Via != notify.ViaApp && !Urgent(rail.UrgentOn(), it, at) {
		if quiet, end := rail.Quiet.Window(at); quiet {
			at = end
		}
		// The end of the quiet hours is the time of a step that they held.
		if quiet, _ := rail.Quiet.Window(at.Add(-time.Second)); quiet {
			in = "In the Inbox of " + r.person + ". Quiet hours: it"
		}
	}
	at = at.In(rail.Quiet.Location())
	switch {
	case s.skipNotify():
		out.Text = "In the Inbox of " + r.person + ". Trebi does not send at this time. No message was sent."
	case !at.After(now):
		out.State, out.Text = ReachSending, "Trebi sends it to "+r.person+" "+on+" now."
	default:
		out.At, out.Text = &at, in+" goes out "+on+" "+clockText(at, now)+". No message was sent."
	}
	return out
}

// viaText names a channel in a sentence.
func (s *Service) viaText(via string) string {
	switch via {
	case notify.ViaApp:
		return "in the app"
	case notify.ViaEmail:
		return "by email"
	}
	return "on " + cmp.Or(s.connectionTitle(via), via)
}

// clockText is a time in its own zone, with the day when it is not today.
func clockText(at, now time.Time) string {
	if now = now.In(at.Location()); at.YearDay() == now.YearDay() && at.Year() == now.Year() {
		return at.Format("at 15:04")
	}
	return at.Format("at 15:04 on Monday, 2 January")
}

// NoticeOf gives the ids of the items that a run made with a key, open or
// closed.
func (s *Service) NoticeOf(ctx context.Context, runID, key string) ([]string, error) {
	rows, err := s.st.DB().QueryContext(ctx,
		`SELECT id FROM inbox_items WHERE run_id = ? AND alert_kind = ? AND instr(subject, '/' || ? || '/') > 0 ORDER BY id`,
		runID, string(KindJobNotice), key)
	if err != nil {
		return nil, err
	}
	defer rows.Close() //nolint:errcheck // rows.Err has the error
	var ids []string
	for rows.Next() {
		var id string
		if err := rows.Scan(&id); err != nil {
			return nil, err
		}
		ids = append(ids, id)
	}
	return ids, rows.Err()
}

// noticePeople gives who each item of a notice is for.
func (s *Service) noticePeople(ctx context.Context, n Notice) ([]For, error) {
	if len(n.To) == 0 {
		return []For{{Agent: n.Agent}}, nil
	}
	persons := s.railBook().personsOf(ctx, n.Workspace)
	people := audience.NewPeople(persons, nil)
	var out []For
	seen := map[string]bool{}
	for _, name := range n.To {
		p, ok := people.Lookup(strings.TrimSpace(name))
		if !ok {
			names := make([]string, 0, len(persons))
			for _, p := range persons {
				names = append(names, p.Name)
			}
			return nil, fmt.Errorf("%w: %q is not a person of this workspace; its people are: %s", ErrInvalid, name, strings.Join(names, ", "))
		}
		if !seen[p.Name] {
			seen[p.Name] = true
			out = append(out, For{Person: p.Name})
		}
	}
	return out, nil
}

// cleanMarkdown removes the control characters of a text, and keeps its
// lines.
func cleanMarkdown(text string) string {
	return strings.TrimSpace(strings.Map(func(r rune) rune {
		if unicode.IsControl(r) && r != '\n' && r != '\t' {
			return -1
		}
		return r
	}, text))
}
