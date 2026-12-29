package apps

import (
	"cmp"
	"context"
	"errors"
	"fmt"
	"log/slog"
	"net/url"
	"slices"
	"strings"
	"sync"
	"time"

	"github.com/oklog/ulid/v2"

	core "github.com/trebi-ai/trebi-artifacts"

	"github.com/trebi-ai/trebi/internal/alerts"
	"github.com/trebi-ai/trebi/internal/artifacts"
	"github.com/trebi-ai/trebi/internal/audience"
)

// NotifySpec is who an app may tell, and how often.
type NotifySpec struct {
	// To holds owner, admins, members, everyone, or person names.
	To []string `json:"to"`
	// PerHour is the most notices of one hour. Zero is 20.
	PerHour int `json:"per_hour,omitempty"`
}

// Notice is one message of an app.
type Notice struct {
	To    []string `json:"to"`
	Title string   `json:"title"`
	Body  string   `json:"body,omitempty"`
	// Key makes a second notice update the open item of the first.
	Key string `json:"key,omitempty"`
	// Link is a path under the app.
	Link   string `json:"link,omitempty"`
	Urgent bool   `json:"urgent,omitempty"`
	// persons get the notice in place of those of To, when a record names them. To is still what a person allowed.
	persons []string
}

const (
	targetOwner       = "owner"
	targetAdmins      = "admins"
	targetMembers     = "members"
	targetEveryone    = "everyone"
	targetRecordOwner = "record_owner"
	fieldTarget       = "field:" // the person that a field of a record names

	defaultNoticesPerHour = 20
	maxNoticesPerHour     = 120
	maxNoticeTitle        = 120
	maxNoticeBody         = 2000
	maxNoticeKey          = 200
	maxTargetName         = 100
)

// The errors of a notice.
var (
	ErrNoticeLimit   = errors.New("this app sent too many notices in the last hour")
	ErrPersonUnknown = errors.New("not a person of this workspace")
)

// Notifier sends the notices of the apps to the Inbox of people.
type Notifier struct {
	apps      *Service
	people    peopleReader
	raiser    noticeRaiser
	approvals *Approvals
	now       func() time.Time
	log       *slog.Logger

	mu   sync.Mutex
	sent map[string][]time.Time // the notices of each app in the last hour
}

// NewNotifier makes the notifier.
func NewNotifier(apps *Service, people peopleReader, raiser noticeRaiser, approvals *Approvals) *Notifier {
	return &Notifier{apps: apps, people: people, raiser: raiser, approvals: approvals, now: time.Now,
		sent: map[string][]time.Time{}, log: slog.Default().With("source", "apps")}
}

// Send makes one Inbox item for each person of x.To who can open a, and gives the ids of the items. from is the actor of the activity. Errors: *artifacts.InvalidError, *artifacts.NotDeclaredError, ErrNeedsApproval, ErrApprovalDenied, ErrPersonUnknown (also invalid), ErrNoticeLimit with an *artifacts.RateLimitError, and store errors.
func (n *Notifier) Send(ctx context.Context, a App, from string, x Notice) ([]string, error) {
	title := strings.TrimSpace(x.Title)
	to := notifyTargets(x.To)
	link, linkOK := noticeLink(x.Link)
	var bad []artifacts.FieldError
	for _, f := range []struct {
		fault          bool
		field, message string
	}{
		{title == "", "title", "is required"},
		{len(to) == 0, "to", "is required"},
		{len(x.Key) > maxNoticeKey, "key", fmt.Sprintf("is longer than %d characters", maxNoticeKey)},
		{!linkOK, "link", "must be a path of the app, such as #/service/1"},
	} {
		if f.fault {
			bad = append(bad, artifacts.FieldError{Field: f.field, Message: f.message})
		}
	}
	if bad != nil {
		return nil, &artifacts.InvalidError{Fields: bad}
	}
	if len(a.Manifest.Needs().Notify) == 0 {
		return nil, &artifacts.NotDeclaredError{Capability: "notify"}
	}
	if n.approvals == nil {
		return nil, ErrNeedsApproval
	}
	if err := n.approvals.Check(ctx, a.ArtifactID, Needs{Notify: to}); err != nil {
		return nil, err
	}
	persons := x.persons
	if persons == nil {
		var err error
		if persons, err = n.persons(ctx, a, to); err != nil {
			return nil, err
		}
	}
	persons, err := n.open(ctx, a, persons)
	if err != nil || len(persons) == 0 {
		return []string{}, err // nobody to tell, so the notice does not count
	}
	if err := n.take(a); err != nil {
		return nil, err
	}
	appTitle := cmp.Or(a.Manifest.Title, a.Name)
	key := cmp.Or(x.Key, ulid.Make().String())
	ids := make([]string, 0, len(persons))
	for _, person := range persons {
		id, err := n.raiser.Raise(ctx, alerts.RaiseOpts{
			Kind: alerts.KindAppNotice, Subject: approvalSubject + a.ArtifactID + "/" + key + "/" + person, WorkspaceID: a.Workspace,
			Title: cutRunes(appTitle+": "+title, maxNoticeTitle), Body: cutRunes(x.Body, maxNoticeBody),
			For: alerts.For{Person: person}, Signals: alerts.Signals{AgentUrgent: x.Urgent},
			Actions: []alerts.InboxAction{{Kind: alerts.ActionOpen, Route: appBase(a.Name) + link, Label: "Open " + appTitle}},
		})
		if err != nil {
			return ids, err
		}
		ids = append(ids, id)
		if err := n.apps.RecordActivity(ctx, a.ArtifactID, Activity{Kind: ActivityNotice, Actor: from,
			Text: "Told " + cmp.Or(person, "the admins") + ": " + title}, nil); err != nil {
			n.log.WarnContext(ctx, "app notice activity", "artifact_id", a.ArtifactID, "err", err)
		}
	}
	return ids, nil
}

// AppProblems tells the admins of the problems of an app, in place of the notice before. The notice has no text of an error. Errors: store errors.
func (n *Notifier) AppProblems(ctx context.Context, a App, problems []Problem) error {
	title, first := cmp.Or(a.Manifest.Title, a.Name), problems[0]
	var body string
	route := "/apps/" + url.PathEscape(a.ArtifactID) + "?tab=logs&level=" + LogError
	var actions []alerts.InboxAction
	if len(problems) == 1 {
		route += "&problem=" + url.QueryEscape(first.ID)
		title, body = title+" has a new problem", fmt.Sprintf("%s. It started in version %d.", first.Title, first.FirstVersion)
		if first.CameBack {
			title, body = cmp.Or(a.Manifest.Title, a.Name)+" has a problem again", fmt.Sprintf("%s. It came back in version %d.", first.Title, first.LastVersion)
		}
		actions = append(actions, alerts.InboxAction{Kind: alerts.ActionFix, Route: "/v1/apps/" + url.PathEscape(a.ArtifactID) + "/problems/" + url.PathEscape(first.ID) + "/ask",
			Label: "Ask " + n.approvals.ownerName(ctx, a.ArtifactID) + " to fix"})
	} else {
		title = fmt.Sprintf("%s has %d new problems", title, len(problems))
		for _, p := range problems[:min(len(problems), maxNoticeTitles)] {
			body += p.Title + ". "
		}
	}
	// No person: the item is for the admins, as an app has no owner person.
	_, err := n.raiser.Raise(ctx, alerts.RaiseOpts{
		Kind: alerts.KindAppErrors, Subject: problemsSubject(a.ArtifactID), WorkspaceID: a.Workspace,
		Title: cutRunes(title, maxNoticeTitle), Body: cutRunes(strings.TrimSpace(body), maxNoticeBody),
		Actions: append(actions, alerts.InboxAction{Kind: alerts.ActionReview, Route: route, Label: "See the problem"}),
	})
	return err
}

// AppProblemsDone closes the notice of the problems of an app. Errors: store errors.
func (n *Notifier) AppProblemsDone(ctx context.Context, artifactID string) error {
	return n.raiser.ResolveSubject(ctx, problemsSubject(artifactID), alerts.DoneBySystem)
}

func problemsSubject(artifactID string) string { return approvalSubject + artifactID + "/problems" }

// open drops the persons who cannot open a. The empty name is the Inbox of this machine.
func (n *Notifier) open(ctx context.Context, a App, persons []string) ([]string, error) {
	people, err := n.people.People(ctx, a.Workspace)
	if err != nil {
		return nil, err
	}
	return slices.DeleteFunc(slices.Clone(persons), func(name string) bool {
		p, ok := people.Lookup(name)
		if !ok {
			p.Name = name
		}
		return name != "" && !a.OpensFor(p)
	}), nil
}

// persons gives the names of the people of the targets. An app has no owner person, so owner is the admins. A workspace with no admin gives one empty name: the item is then in the Inbox of this machine.
func (n *Notifier) persons(ctx context.Context, a App, to []string) ([]string, error) {
	people, err := n.people.People(ctx, a.Workspace)
	if err != nil {
		return nil, err
	}
	var out []string
	add := func(names ...string) {
		for _, name := range names {
			if !slices.Contains(out, name) {
				out = append(out, name)
			}
		}
	}
	forAdmins := false
	for _, t := range to {
		switch t {
		case targetRecordOwner: // a reminder resolves it from its record
			return nil, &artifacts.InvalidError{Fields: []artifacts.FieldError{{Field: "to", Message: t + " is only for reminders; name a person or a group"}}}
		case targetOwner, targetAdmins:
			forAdmins = true
			add(people.AdminNames()...)
		case targetMembers, targetEveryone:
			for _, p := range people.Persons() {
				if t == targetEveryone || p.Role == audience.RoleMember {
					add(p.Name)
				}
			}
		default:
			p, ok := people.Lookup(t)
			if !ok {
				return nil, fmt.Errorf("%q: %w: %w", t, ErrPersonUnknown,
					&artifacts.InvalidError{Fields: []artifacts.FieldError{{Field: "to", Message: t + " is not a person of this workspace"}}})
			}
			add(p.Name)
		}
	}
	if len(out) == 0 && forAdmins {
		out = []string{""}
	}
	return out, nil
}

// take counts one notice against the limit of the app.
func (n *Notifier) take(a App) error {
	limit := defaultNoticesPerHour
	if spec := a.Manifest.Capabilities.Notify; spec != nil && spec.PerHour > 0 {
		limit = spec.PerHour
	}
	n.mu.Lock()
	defer n.mu.Unlock()
	now := n.now()
	recent := slices.DeleteFunc(n.sent[a.ArtifactID], func(t time.Time) bool { return now.Sub(t) >= noteWindow })
	n.sent[a.ArtifactID] = recent
	if len(recent) >= limit {
		return fmt.Errorf("%w: %w", ErrNoticeLimit, &artifacts.RateLimitError{RetryAfter: recent[len(recent)-limit].Add(noteWindow).Sub(now)})
	}
	n.sent[a.ArtifactID] = append(recent, now)
	return nil
}

// check checks the notify block. A person name is checked at send time.
func (s NotifySpec) check() []core.FieldError {
	var errs []core.FieldError
	add := func(field, msg string) {
		errs = append(errs, core.FieldError{Field: "manifest.capabilities.notify." + field, Message: msg})
	}
	if len(s.To) == 0 {
		add("to", "names nobody: use owner, admins, members, everyone, or a person name")
	}
	for i, t := range s.To {
		switch t = strings.TrimSpace(t); {
		case t == "" || len(t) > maxTargetName:
			add(fmt.Sprintf("to[%d]", i), fmt.Sprintf("must have 1 to %d characters", maxTargetName))
		}
	}
	if s.PerHour < 0 || s.PerHour > maxNoticesPerHour {
		add("per_hour", fmt.Sprintf("must be 1 to %d", maxNoticesPerHour))
	}
	return errs
}

// notifyTargets gives the targets trimmed, sorted, and once each. A role word is in lower case.
func notifyTargets(to []string) []string {
	var out []string
	for _, t := range to {
		t = strings.TrimSpace(t)
		switch word := strings.ToLower(t); word {
		case targetOwner, targetAdmins, targetMembers, targetEveryone, targetRecordOwner:
			t = word
		}
		if t != "" {
			out = append(out, t)
		}
	}
	slices.Sort(out)
	return slices.Compact(out)
}

// noticeLink gives link as a path relative to the base of the app. ok is false for a link that leaves the app.
func noticeLink(link string) (string, bool) {
	u, err := url.Parse(link)
	if err != nil || u.Scheme != "" || u.Host != "" || strings.Contains(u.Path, "..") || strings.Contains(link, `\`) {
		return "", false
	}
	return strings.TrimLeft(link, "/"), true
}
