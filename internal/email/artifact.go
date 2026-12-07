package email

import (
	"bytes"
	"cmp"
	"context"
	"encoding/base64"
	"errors"
	"fmt"
	"html"
	"mime"
	"mime/quotedprintable"
	"net/mail"
	"regexp"
	"slices"
	"strings"
	"time"

	"github.com/oklog/ulid/v2"

	"github.com/trebi-ai/trebi/internal/job"
	"github.com/trebi-ai/trebi/internal/store"
)

// ArtifactRef names the artifact version that a mail carries (D8).
type ArtifactRef struct {
	ID      string
	Version int
}

// ArtifactBody is the content of one artifact version. Subject, To, and
// Style come from the report block of a doc.
type ArtifactBody struct {
	Kind     string // markdown, email, html, doc, or another artifact kind
	Name     string
	Title    string
	FileName string
	MIME     string
	Content  []byte
	Subject  string
	To       []string
	Style    job.StyleYAML
	Images   []SendAttachment // inline chart PNGs; each has a ContentID
}

// ArtifactReader reads the version that a mail carries.
type ArtifactReader interface {
	Body(ctx context.Context, ref ArtifactRef) (ArtifactBody, error)
}

// WithArtifacts wires SendOpts.Artifact.
func (s *Service) WithArtifacts(r ArtifactReader) *Service {
	s.arts = r
	return s
}

// ArtifactLinkLabel is the button text of an artifact mail.
const ArtifactLinkLabel = "Open the full report"

// ArtifactLinkMark is the link target that the mail Markdown of a doc uses
// for its own artifact. The artifacts package has no link builder, so the
// mail puts the UI link in its place.
const ArtifactLinkMark = "trebi:artifact"

var artifactLinkRE = regexp.MustCompile(`\[([^\]\n]*)\]\(` + regexp.QuoteMeta(ArtifactLinkMark) + `\)`)

// expandArtifactLink points each ArtifactLinkMark link of md at link. With
// no link, only the label stays.
func expandArtifactLink(md, link string) string {
	if link == "" {
		return artifactLinkRE.ReplaceAllString(md, "$1")
	}
	return artifactLinkRE.ReplaceAllString(md, "[$1]("+strings.ReplaceAll(link, "$", "$$")+")")
}

// artifactSubject picks the subject of an artifact mail. For a job run the
// subject of the report wins, and warning names the subject that it ignored.
// Otherwise the explicit subject wins. The title is the last choice.
func (o *SendOpts) artifactSubject(b ArtifactBody) (subject, warning string) {
	given := strings.TrimSpace(o.Subject)
	if o.By.Kind == SenderJob && b.Subject != "" {
		if given != "" && given != b.Subject {
			warning = fmt.Sprintf("the subject %q is not used: a job sends a report with its own subject", given)
		}
		return b.Subject, warning
	}
	return cmp.Or(given, b.Subject, b.Title, b.Name), ""
}

// ArtifactMail is the mail of a doc or markdown artifact that is not queued.
type ArtifactMail struct {
	Rendered
	Subject string
	Text    string // the text part, with the trace block
	Warning string
	Images  []SendAttachment // the inline images that the HTML names by cid:
}

// Preview is the whole HTML with each cid: image as a data URI, for a view
// or a file that has no attachments to resolve the cid: links.
func (m ArtifactMail) Preview() string {
	out := cmp.Or(m.Full, m.HTML)
	for _, img := range m.Images {
		if img.ContentID == "" {
			continue
		}
		uri := "data:" + cmp.Or(img.Type, "image/png") + ";base64," + base64.StdEncoding.EncodeToString(img.Content)
		out = strings.ReplaceAll(out, `src="cid:`+html.EscapeString(img.ContentID)+`"`, `src="`+uri+`"`)
	}
	return out
}

// RenderArtifact makes the mail of a doc or markdown body b as Send would,
// and queues nothing. o gives the sender, the trace, the artifact version,
// the explicit subject, and the lead paragraph (Text).
func (s *Service) RenderArtifact(ctx context.Context, o SendOpts, b ArtifactBody) (ArtifactMail, error) {
	if o.Artifact == nil {
		return ArtifactMail{}, errors.New("render artifact: no artifact version")
	}
	if b.Kind != "doc" && b.Kind != "markdown" {
		return ArtifactMail{}, fmt.Errorf("%w: a %s artifact has no mail preview", ErrContent, b.Kind)
	}
	cfg, _ := s.Settings() // a preview works with the mail channel off
	m := ArtifactMail{}
	m.Subject, m.Warning = o.artifactSubject(b)
	links := s.links()
	trace := o.trace().lines(links, b.Kind)
	link := links.ArtifactURL(o.Artifact.ID, o.Artifact.Version)
	page := Page{Layout: LayoutReport, Title: m.Subject, Brand: cmp.Or(o.FromName, cfg.FromName),
		Link: link, LinkLabel: ArtifactLinkLabel, Trace: trace}
	md := strings.TrimSpace(strings.TrimSpace(o.Text) + "\n\n" + string(b.Content))
	if b.Kind == "doc" {
		md = expandArtifactLink(md, link)
	}
	r, err := s.htmlPart(ctx, o.WorkspaceID, o.Agent, md, page, b.Style)
	if err != nil {
		return ArtifactMail{}, err
	}
	m.Rendered, m.Images = r, b.Images
	m.Text = trace.appendText(md)
	if b.Kind == "doc" {
		// The element fences are JSON, so the text part comes from the HTML.
		m.Text = PlainText(cmp.Or(r.Full, r.HTML))
	}
	return m, nil
}

// artifactParts fills the subject, the text, the HTML, and the files of an
// artifact mail. A mail that does not fit gets the version as
// <name>-v<n>.html. It returns a warning for the sender, or "".
func (s *Service) artifactParts(ctx context.Context, cfg Settings, o *SendOpts) (string, error) {
	if s.arts == nil {
		return "", errors.New("artifact mail is not wired")
	}
	if strings.TrimSpace(o.HTML) != "" {
		return "", fmt.Errorf("%w: an artifact mail takes text, not html", ErrContent)
	}
	b, err := s.arts.Body(ctx, *o.Artifact)
	if err != nil {
		return "", err
	}
	copyName := fmt.Sprintf("%s-v%d.html", b.Name, o.Artifact.Version)
	var r Rendered
	var warning, full string
	switch b.Kind {
	case "doc", "markdown":
		m, err := s.RenderArtifact(ctx, *o, b)
		if err != nil {
			return "", err
		}
		r, o.Subject, o.Text, warning = m.Rendered, m.Subject, m.Text, m.Warning
		// The images count toward MaxAttachments. The attached full copy
		// holds them as data URIs, because a file cannot resolve cid: links.
		o.Attachments = append(slices.Clip(o.Attachments), m.Images...)
		full = m.Preview()
	default:
		o.Subject, warning = o.artifactSubject(b)
		lead := strings.TrimSpace(o.Text)
		links := s.links()
		trace := o.trace().lines(links, b.Kind)
		page := Page{Layout: LayoutReport, Title: o.Subject, Brand: cmp.Or(o.FromName, cfg.FromName),
			Link: links.ArtifactURL(o.Artifact.ID, o.Artifact.Version), LinkLabel: ArtifactLinkLabel, Trace: trace}
		var md string
		switch b.Kind {
		case "email":
			md, page.Layout, page.Link = string(b.Content), LayoutReply, ""
		case "html":
			if len(b.Content) <= ClipBytes {
				// The page goes as it is, so the trace block is its only link.
				o.Text = trace.appendText(cmp.Or(lead, PlainText(string(b.Content)), o.Subject))
				o.HTML = trace.inject(string(b.Content), DefaultTheme())
				return warning, nil
			}
			md = cmp.Or(lead, fmt.Sprintf("%s is too large for one mail. The full report is attached.", b.Title))
			o.Attachments = append(o.Attachments, SendAttachment{Name: copyName, Type: "text/html", Content: b.Content})
		default:
			md = cmp.Or(lead, fmt.Sprintf("%s is attached.", b.Title))
			o.Attachments = append(o.Attachments, SendAttachment{Name: b.FileName, Type: b.MIME, Content: b.Content})
		}
		if r, err = s.htmlPart(ctx, o.WorkspaceID, o.Agent, md, page, job.StyleYAML{}); err != nil {
			return "", err
		}
		o.Text = trace.appendText(md)
	}
	if r.Full == "" {
		o.HTML = r.HTML
		return warning, nil
	}
	if len(o.Attachments) >= MaxAttachments {
		o.HTML = r.Full // no room for the copy; send the whole mail
		return warning, nil
	}
	o.HTML = r.HTML
	o.Attachments = append(o.Attachments, SendAttachment{Name: copyName, Type: "text/html", Content: []byte(cmp.Or(full, r.Full))})
	return warning, nil
}

// Draft is a mail that a connector sends or saves (C3).
type Draft struct {
	From      string
	To        []string
	Cc        []string
	Subject   string
	InReplyTo string
	Text      string // Markdown
	Trace     Trace  // the run that sends; zero for a person
}

// BuildMIME renders d as one RFC 5322 message with a text and an HTML part.
// The From header is d.From; a mailbox connector replaces it with its own
// account when it is not an address.
func (s *Service) BuildMIME(d Draft) ([]byte, string, error) {
	trace := d.Trace.lines(s.links(), "email")
	r, err := s.render.Markdown(d.Text, Page{Layout: LayoutReply, Title: d.Subject, Trace: trace})
	if err != nil {
		return nil, "", err
	}
	html := cmp.Or(r.Full, r.HTML)
	text := trace.appendText(d.Text)
	domain := "trebi.local"
	if a, err := mail.ParseAddress(d.From); err == nil {
		if _, host, ok := strings.Cut(a.Address, "@"); ok {
			domain = host
		}
	}
	msgID := MintMessageID(domain)
	boundary := "trebi-" + strings.ToLower(ulid.Make().String())
	var b bytes.Buffer
	hdr := func(k, v string) {
		if v != "" {
			fmt.Fprintf(&b, "%s: %s\r\n", k, v)
		}
	}
	hdr("From", d.From)
	hdr("To", strings.Join(d.To, ", "))
	hdr("Cc", strings.Join(d.Cc, ", "))
	hdr("Subject", mime.QEncoding.Encode("utf-8", d.Subject))
	hdr("Date", time.Now().UTC().Format(time.RFC1123Z))
	hdr("Message-ID", msgID)
	hdr("In-Reply-To", d.InReplyTo)
	hdr("References", d.InReplyTo)
	hdr("MIME-Version", "1.0")
	hdr("Content-Type", `multipart/alternative; boundary="`+boundary+`"`)
	b.WriteString("\r\n")
	for _, p := range [][2]string{{"text/plain", text}, {"text/html", html}} {
		fmt.Fprintf(&b, "--%s\r\nContent-Type: %s; charset=utf-8\r\nContent-Transfer-Encoding: quoted-printable\r\n\r\n", boundary, p[0])
		w := quotedprintable.NewWriter(&b)
		if _, err := w.Write([]byte(p[1])); err != nil {
			return nil, "", err
		}
		if err := w.Close(); err != nil {
			return nil, "", err
		}
		b.WriteString("\r\n")
	}
	fmt.Fprintf(&b, "--%s--\r\n", boundary)
	return b.Bytes(), msgID, nil
}

// SentByConnector records a mail that a mailbox connection sent, so that
// the Sent list and the artifact deliveries show it.
type SentByConnector struct {
	WorkspaceID string
	MessageID   string
	InReplyTo   string
	To          []string
	Subject     string
	RunID       string
	Artifact    *ArtifactRef
}

// RecordSent writes the email_messages row of a connector send.
func (s *Service) RecordSent(ctx context.Context, m SentByConnector) (string, error) {
	id := ulid.Make().String()
	var art ArtifactRef
	var version any
	if m.Artifact != nil {
		art, version = *m.Artifact, m.Artifact.Version
	}
	_, err := s.st.DB().ExecContext(ctx, `INSERT INTO email_messages
  (id, direction, workspace_id, message_id, in_reply_to, thread_root, recipients, subject, disposition, run_id,
   purpose, created_at, artifact_id, artifact_version)
VALUES (?,?,?,?,?,?,?,?,?,?,?,?,?,?)`,
		id, "out", m.WorkspaceID, m.MessageID, m.InReplyTo, m.MessageID, strings.Join(m.To, ","), m.Subject,
		dispositionSent, store.NullStr(m.RunID), "artifact", time.Now().UTC().Format(time.RFC3339),
		art.ID, version)
	if err != nil {
		return "", fmt.Errorf("record connector mail: %w", err)
	}
	return id, nil
}
