package alerts

import (
	"cmp"
	"context"
	"fmt"
	"net/url"
	"strings"
	"unicode"

	"github.com/oklog/ulid/v2"
	"github.com/trebi-ai/trebi/internal/audience"
)

const (
	// maxNoticeTitle is the most characters of the title of a notice.
	maxNoticeTitle = 120
	// maxNoticeText is the most bytes of its text.
	maxNoticeText = 10_000
	// maxNoticeKey is the most characters of its key.
	maxNoticeKey = 100
)

// Notice is news of a job or an agent for people: it goes to the Inbox and
// the next digest, and never makes an email of its own.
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
}

// Notify puts a notice in the Inbox of its people and gives the ids of the
// items. A bad notice wraps ErrInvalid.
func (s *Service) Notify(ctx context.Context, n Notice) ([]string, error) {
	n.Title, n.Text = sanitizeText(n.Title), cleanMarkdown(n.Text)
	switch {
	case n.Title == "":
		return nil, fmt.Errorf("%w: title is required", ErrInvalid)
	case len([]rune(n.Title)) > maxNoticeTitle:
		return nil, fmt.Errorf("%w: the title has more than %d characters; put the details in the text", ErrInvalid, maxNoticeTitle)
	case len(n.Text) > maxNoticeText:
		return nil, fmt.Errorf("%w: the text has more than %d bytes; save an artifact and name it", ErrInvalid, maxNoticeText)
	case len(n.Key) > maxNoticeKey:
		return nil, fmt.Errorf("%w: the key has more than %d characters", ErrInvalid, maxNoticeKey)
	}
	to, err := s.noticePeople(ctx, n)
	if err != nil {
		return nil, err
	}
	o := RaiseOpts{
		Kind: KindJobNotice, WorkspaceID: n.Workspace, Title: n.Title, Body: n.Text,
		JobID: n.JobID, RunID: n.RunID, Signals: Signals{AgentUrgent: n.Urgent},
	}
	if n.JobID == "" {
		o.JobName = n.Agent
	}
	if n.ArtifactID != "" {
		o.Actions = []InboxAction{{Kind: ActionReview, Route: "/artifacts/" + url.PathEscape(n.ArtifactID), Label: "Open the page"}}
	}
	subject := "notice/" + n.Workspace + "/" + cmp.Or(n.JobID, n.Agent) + "/" + cmp.Or(n.Key, ulid.Make().String())
	ids := make([]string, 0, len(to))
	for _, f := range to {
		o.For, o.Subject = f, subject+"/"+strings.ToLower(f.Person)
		if n.Key != "" {
			if err := s.ResolveSubject(ctx, o.Subject, DoneBySystem); err != nil {
				return ids, err
			}
		}
		id, err := s.Raise(ctx, o)
		if err != nil {
			return ids, err
		}
		ids = append(ids, id)
	}
	return ids, nil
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
