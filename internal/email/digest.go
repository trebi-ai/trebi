package email

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"html/template"
	"strings"

	"github.com/trebi-ai/trebi/internal/outbox"
)

// Digest is the text of one digest: what waits for the person, the jobs
// that stopped, and the news. A part with no line is not in Parts.
type Digest struct {
	Subject string       `json:"subject"`
	Parts   []DigestPart `json:"parts"`
	// Direct names who sent the person an email of its own since the last
	// digest.
	Direct string `json:"direct,omitempty"`
	// Inbox and Settings are pages of the UI. Empty leaves out the link.
	Inbox    string `json:"inbox,omitempty"`
	Settings string `json:"settings,omitempty"`
}

// DigestPart is one list of a digest. More tells what the list leaves out.
type DigestPart struct {
	Title string       `json:"title"`
	Lines []DigestLine `json:"lines"`
	More  string       `json:"more,omitempty"`
}

// DigestLine is one line. Ends replaces Label when the item ends soon.
type DigestLine struct {
	Title string `json:"title"`
	Label string `json:"label,omitempty"`
	Ends  string `json:"ends,omitempty"`
	Link  string `json:"link,omitempty"`
}

// SendDigest queues d to one address. A repeat with the same key gives the
// stored row. The caller may call SendNow. A digest with no part is an
// error.
func (s *Service) SendDigest(ctx context.Context, to, key string, d Digest) (outbox.Row, error) {
	if len(d.Parts) == 0 {
		return outbox.Row{}, errors.New("the digest is empty")
	}
	cfg, err := s.Settings()
	if err != nil {
		return outbox.Row{}, err
	}
	dom, err := s.domain(ctx)
	if err != nil {
		return outbox.Row{}, err
	}
	page, err := s.render.digest(d)
	if err != nil {
		return outbox.Row{}, err
	}
	parts, err := json.Marshal(sendParts{HTML: page})
	if err != nil {
		return outbox.Row{}, err
	}
	row, _, err := s.enqueue(ctx, envelope{messageID: MintMessageID(dom), recipients: []string{to}, subject: d.Subject}, outbox.Row{
		Purpose: outbox.PurposeDaily, Body: d.Text(), Parts: parts, DedupeKey: "digest/" + to + "/" + key,
		Env: fromEnv(s.alertFrom(ctx, ""), cfg.FromName),
	})
	return row, err
}

// Text is the plain text of the digest.
func (d Digest) Text() string {
	var b strings.Builder
	for i, p := range d.Parts {
		if i > 0 {
			b.WriteString("\n")
		}
		b.WriteString(p.Title + "\n")
		for _, l := range p.Lines {
			b.WriteString("- " + l.Title)
			for _, tag := range []string{l.Ends, l.Label} {
				if tag != "" {
					b.WriteString(" (" + tag + ")")
					break
				}
			}
			b.WriteString("\n")
		}
		if p.More != "" {
			b.WriteString(p.More + "\n")
		}
	}
	if d.Inbox != "" {
		b.WriteString("\nOpen the Inbox: " + d.Inbox + "\n")
	}
	if d.Direct != "" {
		b.WriteString("\n" + d.Direct + "\n")
	}
	return b.String()
}

// digest renders d as one HTML mail.
func (r *Renderer) digest(d Digest) (string, error) {
	theme := DefaultTheme()
	var body bytes.Buffer
	if err := digestBody.Execute(&body, map[string]any{"D": d, "T": theme}); err != nil {
		return "", fmt.Errorf("render digest: %w", err)
	}
	return r.page(Page{Layout: LayoutReply, Title: d.Subject, Theme: theme}, body.String(), preheader(d.Parts[0].Lines[0].Title))
}

var digestBody = template.Must(template.New("digest").Parse( //nolint:gochecknoglobals // parsed one time
	`{{$t := .T}}{{$d := .D}}{{range $i, $p := .D.Parts -}}
{{if eq $i 0}}<h1 style="margin:0 0 16px;font-size:22px;line-height:28px;font-weight:700">{{.Title}}</h1>
{{else}}<h2 style="margin:28px 0 8px;font-size:17px;line-height:24px;font-weight:600">{{.Title}}</h2>
{{end}}<table role="presentation" width="100%" cellpadding="0" cellspacing="0" style="border-collapse:collapse">
{{range .Lines}}<tr><td style="padding:9px 12px 9px 0;border-top:1px solid {{$t.Border}};font-size:15px;line-height:20px;font-weight:500">` +
		`{{if .Link}}<a href="{{.Link}}" style="color:inherit;text-decoration:none">{{.Title}}</a>{{else}}{{.Title}}{{end}}</td>` +
		`<td align="right" style="padding:9px 0;border-top:1px solid {{$t.Border}};font-size:13px;line-height:20px;white-space:nowrap">` +
		`{{if .Ends}}<span style="color:#b45309;font-weight:600">{{.Ends}}</span>{{else if .Label}}<span class="tb-tile" style="padding:2px 8px;border-radius:6px;background:{{$t.Code}}">{{.Label}}</span>{{end}}</td></tr>
{{end}}{{if .More}}<tr><td colspan="2" style="padding:9px 0;border-top:1px solid {{$t.Border}};font-size:13px;line-height:20px;color:{{$t.Muted}}">{{.More}}</td></tr>
{{end}}</table>
{{if and (eq $i 0) $d.Inbox}}<p style="margin:16px 0 0"><a href="{{$d.Inbox}}" style="display:inline-block;padding:10px 18px;border-radius:6px;background:{{$t.Accent}};color:#ffffff;font-size:15px;font-weight:600;text-decoration:none">Open the Inbox</a></p>
{{end}}{{end}}{{if or .D.Direct .D.Settings}}<p style="margin:28px 0 0;font-size:13px;line-height:20px;color:{{$t.Muted}}">{{.D.Direct}}{{if .D.Settings}} <a href="{{.D.Settings}}" style="color:{{$t.Muted}}">Settings</a>{{end}}</p>
{{end}}`))
