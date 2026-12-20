package email

import (
	"cmp"
	"fmt"
	"html/template"
	"net/url"
	"strings"

	"github.com/trebi-ai/trebi/internal/home"
)

// SenderKind names who sends a mail from a run or a conversation.
type SenderKind string

const (
	SenderJob       SenderKind = "job"
	SenderAgent     SenderKind = "agent"
	SenderAssistant SenderKind = "assistant"
)

// Sender is the job, the agent, or the assistant that sends a mail. Name is
// the index name, for example ellis/car-hunt. The zero value is a person.
type Sender struct {
	Kind SenderKind
	Name string
}

// Trace is what a mail tells about where it comes from: the sender, the
// run or the conversation, and the artifact that it carries.
type Trace struct {
	Sender         Sender
	RunID          string
	ConversationID string
	Artifact       *ArtifactRef
}

// show reports whether a mail with an artifact of this kind gets the trace
// block. An email draft that a person sends gets none.
func (t Trace) show(kind string) bool {
	return t.RunID != "" || t.ConversationID != "" || (t.Artifact != nil && kind != "email")
}

// lines is the trace block of a mail whose artifact is of this kind, or nil.
// An email draft gets no artifact line: the recipient reads the draft itself.
func (t Trace) lines(l UILinks, kind string) TraceLines {
	if !t.show(kind) {
		return nil
	}
	var out TraceLines
	switch t.Sender.Kind {
	case SenderJob:
		out = append(out, TraceLine{Label: "Job", Text: t.Sender.Name})
	case SenderAgent:
		out = append(out, TraceLine{Label: "Agent", Text: t.Sender.Name})
	case SenderAssistant:
		out = append(out, TraceLine{Label: "Assistant"})
	}
	switch {
	case t.RunID != "":
		out = append(out, TraceLine{Label: "Run", Text: t.RunID, URL: l.RunURL(t.RunID)})
	case t.ConversationID != "":
		out = append(out, TraceLine{Label: "Conversation", Text: t.ConversationID})
	}
	if t.Artifact != nil && kind != "email" {
		if u := l.ArtifactURL(t.Artifact.ID, t.Artifact.Version); u != "" {
			out = append(out, TraceLine{Label: "Report", URL: u})
		}
	}
	return out
}

// UILinks is the one place that makes the links of a mail. A share link
// replaces these bodies later.
type UILinks struct{ base string }

func NewUILinks(base string) UILinks {
	return UILinks{base: strings.TrimRight(strings.TrimSpace(base), "/")}
}

// RunURL is the UI page of a run, or "" when there is no base.
func (l UILinks) RunURL(runID string) string {
	if l.base == "" {
		return ""
	}
	return l.base + "/run/" + url.PathEscape(runID)
}

// ArtifactURL is the UI page of an artifact version, or "" when there is no base.
func (l UILinks) ArtifactURL(id string, version int) string {
	if l.base == "" {
		return ""
	}
	return fmt.Sprintf("%s/artifacts/%s?v=%d", l.base, url.PathEscape(id), version)
}

// RequestURL is the UI page of the request of a run, or "" when there is
// no base or no run.
func (l UILinks) RequestURL(runID, requestID string) string {
	if l.base == "" || runID == "" {
		return ""
	}
	return l.base + "/run/" + url.PathEscape(runID) + "?tab=session&request=" + url.QueryEscape(requestID)
}

// SetPublicURL sets the base of the links in a mail (ui.public_url). The
// daemon calls it on each config load, also when the mail channel is off,
// because a mailbox connection sends drafts with no channel.
func (s *Service) SetPublicURL(base string) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.publicURL = base
}

// links falls back to the address of the running daemon. The daemon writes
// that address after it wires the services, so it is read here, not at wiring.
func (s *Service) links() UILinks {
	s.mu.RLock()
	base := s.publicURL
	s.mu.RUnlock()
	return NewUILinks(cmp.Or(base, home.APIJSONURL()))
}

// TraceLine is one line of the trace block. A line with a URL and no Text
// links its Label.
type TraceLine struct {
	Label, Text, URL string
}

// html is the line as inline markup, with the link in the accent color.
func (l TraceLine) html(accent string) string {
	esc := template.HTMLEscapeString
	link := func(s string) string {
		return `<a href="` + esc(l.URL) + `" style="color:` + esc(accent) + `;text-decoration:underline">` + esc(s) + `</a>`
	}
	switch {
	case l.Text == "" && l.URL != "":
		return link(l.Label)
	case l.Text == "":
		return esc(l.Label)
	case l.URL != "":
		return esc(l.Label) + " " + link(l.Text)
	}
	return esc(l.Label) + " " + esc(l.Text)
}

// TraceLines is the trace block of one mail.
type TraceLines []TraceLine

// inline is the block as one line of markup, for the mail frame.
func (ls TraceLines) inline(t Theme) template.HTML {
	parts := make([]string, len(ls))
	for i, l := range ls {
		parts[i] = l.html(t.Accent)
	}
	return template.HTML(strings.Join(parts, " &middot; ")) //nolint:gosec // each part is escaped in TraceLine.html
}

// text is the block of the text part: "--", then "Label: text url" lines.
func (ls TraceLines) text() string {
	if len(ls) == 0 {
		return ""
	}
	var b strings.Builder
	b.WriteString("--")
	for _, l := range ls {
		b.WriteString("\n" + l.Label)
		if v := strings.TrimSpace(l.Text + " " + l.URL); v != "" {
			b.WriteString(": " + v)
		}
	}
	return b.String()
}

// appendText adds the block to the end of a text part.
func (ls TraceLines) appendText(body string) string {
	if len(ls) == 0 {
		return body
	}
	return strings.TrimRight(body, "\n") + "\n\n" + ls.text()
}

// inject puts the block as one small muted table before the last </body>
// of doc, or at its end.
func (ls TraceLines) inject(doc string, t Theme) string {
	if len(ls) == 0 {
		return doc
	}
	var b strings.Builder
	fmt.Fprintf(&b, `<table role="presentation" cellpadding="0" cellspacing="0" style="margin:24px auto 0;border-collapse:collapse;font-family:%s;font-size:12px;line-height:18px;color:%s">`,
		template.HTMLEscapeString(t.Font), template.HTMLEscapeString(t.Muted))
	for _, l := range ls {
		b.WriteString(`<tr><td style="padding:2px 0">` + l.html(t.Accent) + `</td></tr>`)
	}
	b.WriteString(`</table>`)
	const tag = "</body>"
	for i := len(doc) - len(tag); i >= 0; i-- {
		if strings.EqualFold(doc[i:i+len(tag)], tag) {
			return doc[:i] + b.String() + doc[i:]
		}
	}
	return doc + b.String()
}
