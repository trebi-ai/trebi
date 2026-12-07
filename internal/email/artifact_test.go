package email

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"mime"
	"mime/multipart"
	"net/http/httptest"
	"net/mail"
	"strings"
	"testing"

	"github.com/trebi-ai/trebi/internal/job"
)

type fakeArtifacts map[string]ArtifactBody

func (f fakeArtifacts) Body(_ context.Context, ref ArtifactRef) (ArtifactBody, error) {
	return f[ref.ID], nil
}

// errArtifacts refuses each body, as a report with no data does.
type errArtifacts struct{ err error }

func (f errArtifacts) Body(context.Context, ArtifactRef) (ArtifactBody, error) {
	return ArtifactBody{}, f.err
}

// TestSendArtifactDoc: a report mail takes the report subject and theme,
// shows the card, links the doc, and attaches nothing.
func TestSendArtifactDoc(t *testing.T) {
	t.Parallel()
	fw := &fakeWorker{token: "test-token-0000"}
	srv := httptest.NewServer(fw.handler())
	t.Cleanup(srv.Close)
	card := "```t-card #card-1\n{\"heading\":\"Civic 2019\",\"image-source\":\"https://img.example/a.jpg\",\"image\":\"assets/a.jpg\"}\n```\n"
	s := testService(openEmailStore(t)).WithStyles(fakeStyles{
		"ws_1/ellis": {Accent: "#0f766e", Footer: "Ellis Labs"},
	}).WithArtifacts(fakeArtifacts{
		"art_doc": {Kind: "doc", Name: "cars", Title: "Cars", Subject: "3 cars in Campinas", To: []string{"ana@example.com"},
			Style:   job.StyleYAML{Accent: "#b45309"},
			Content: []byte("# Cars\n\n" + card + "\nThe chart: [Open in Trebi](" + ArtifactLinkMark + ")\n")},
	})
	configureTest(s, srv.URL)
	s.SetPublicURL("https://trebi.example")
	if _, err := s.EnsureAddress(t.Context(), "ws_1", "ellis-labs"); err != nil {
		t.Fatal(err)
	}
	send := func(subject string, by Sender) (SendRequest, Queued) {
		t.Helper()
		q, err := s.Send(t.Context(), SendOpts{WorkspaceID: "ws_1", Agent: "ellis", To: []string{"ana@example.com"}, Subject: subject,
			Artifact: &ArtifactRef{ID: "art_doc", Version: 4}, RunID: "run_1", By: by})
		if err != nil {
			t.Fatal(err)
		}
		flush(t, s)
		var sent SendRequest
		if err := json.Unmarshal(fw.lastSend, &sent); err != nil {
			t.Fatal(err)
		}
		return sent, q
	}
	run := Sender{Kind: SenderJob, Name: "ellis/car-hunt"}
	sent, q := send("", run)
	if sent.Subject != "3 cars in Campinas" || q.Warning != "" || len(sent.Attachments) != 0 {
		t.Errorf("subject %q, warning %q, files %+v", sent.Subject, q.Warning, sent.Attachments)
	}
	for _, w := range []string{"border-top:4px solid #b45309", "Ellis Labs", ">Civic 2019<", `src="https://img.example/a.jpg"`,
		`href="https://trebi.example/artifacts/art_doc?v=4"`, ArtifactLinkLabel} {
		if !strings.Contains(sent.HTML, w) {
			t.Errorf("html misses %q", w)
		}
	}
	for _, n := range []string{"#0f766e", "assets/a.jpg", ArtifactLinkMark, "<pre"} {
		if strings.Contains(sent.HTML, n) {
			t.Errorf("html has %q", n)
		}
	}
	if !strings.Contains(sent.Text, "Civic 2019") || strings.Contains(sent.Text, "{") || !strings.Contains(sent.Text, "Job ellis/car-hunt") {
		t.Errorf("text = %q", sent.Text)
	}
	// A job run keeps the report subject; a person picks the subject.
	if sent, q := send("Other", run); sent.Subject != "3 cars in Campinas" || !strings.Contains(q.Warning, `"Other"`) {
		t.Errorf("job subject %q, warning %q", sent.Subject, q.Warning)
	}
	if sent, q := send("Other", Sender{}); sent.Subject != "Other" || q.Warning != "" {
		t.Errorf("person subject %q, warning %q", sent.Subject, q.Warning)
	}
}

// TestSendArtifactImages: a report mail sends its chart images inline. A cut
// mail attaches the full copy with the images as data URIs.
func TestSendArtifactImages(t *testing.T) {
	t.Parallel()
	fw := &fakeWorker{token: "test-token-0000"}
	srv := httptest.NewServer(fw.handler())
	t.Cleanup(srv.Close)
	png := []byte("\x89PNG\r\n\x1a\nchart")
	img := SendAttachment{Name: "chart-hr.png", Type: "image/png", Content: png, ContentID: "chart-hr"}
	fence := "```t-chart #hr\n{\"src\":\"cid:chart-hr\",\"alt\":\"Heart rate\",\"width\":552,\"height\":220}\n```\n"
	long := strings.Repeat("Run "+strings.Repeat("ok and ", 60)+"done.\n\n", 400)
	s := testService(openEmailStore(t)).WithArtifacts(fakeArtifacts{
		"short": {Kind: "doc", Name: "health", Title: "Health", Content: []byte("# Health\n\n" + fence), Images: []SendAttachment{img}},
		"long":  {Kind: "doc", Name: "health", Title: "Health", Content: []byte("# Health\n\n" + fence + long), Images: []SendAttachment{img}},
	})
	configureTest(s, srv.URL)
	if _, err := s.EnsureAddress(t.Context(), "ws_1", "ellis-labs"); err != nil {
		t.Fatal(err)
	}
	send := func(id string) (SendRequest, map[string]any) {
		t.Helper()
		if _, err := s.Send(t.Context(), SendOpts{WorkspaceID: "ws_1", To: []string{"ana@example.com"}, Artifact: &ArtifactRef{ID: id, Version: 1}}); err != nil {
			t.Fatal(err)
		}
		flush(t, s)
		var sent SendRequest
		var raw map[string]any
		if err := json.Unmarshal(fw.lastSend, &sent); err != nil {
			t.Fatal(err)
		}
		_ = json.Unmarshal(fw.lastSend, &raw) // the same body
		return sent, raw
	}
	sent, raw := send("short")
	if len(sent.Attachments) != 1 || sent.Attachments[0].ContentID != "chart-hr" || string(sent.Attachments[0].Content) != string(png) ||
		!strings.Contains(sent.HTML, `<img src="cid:chart-hr"`) || !strings.Contains(sent.Text, "Heart rate") {
		t.Fatalf("files %+v\n%s", sent.Attachments, sent.HTML)
	}
	if files, _ := raw["attachments"].([]any); len(files) != 1 || files[0].(map[string]any)["content_id"] != "chart-hr" {
		t.Errorf("wire files %v", raw["attachments"])
	}
	sent, _ = send("long")
	if len(sent.Attachments) != 2 || sent.Attachments[0].ContentID != "chart-hr" || sent.Attachments[1].Name != "health-v1.html" {
		t.Fatalf("cut mail files %+v", sent.Attachments)
	}
	full := string(sent.Attachments[1].Content)
	if !strings.Contains(full, `src="data:image/png;base64,`) || strings.Contains(full, "cid:chart-hr") || !strings.Contains(sent.HTML, `src="cid:chart-hr"`) {
		t.Errorf("the full copy keeps cid: links")
	}
}

// TestSendArtifactNoData: the refusal of the body fails the send.
func TestSendArtifactNoData(t *testing.T) {
	t.Parallel()
	refused := errors.New("report cars has no data yet")
	s := testService(openEmailStore(t)).WithArtifacts(errArtifacts{refused})
	configureTest(s, "http://127.0.0.1:1")
	if _, err := s.EnsureAddress(t.Context(), "ws_1", "ellis-labs"); err != nil {
		t.Fatal(err)
	}
	_, err := s.Send(t.Context(), SendOpts{WorkspaceID: "ws_1", To: []string{"ana@example.com"}, Artifact: &ArtifactRef{ID: "art_doc", Version: 1}})
	if !errors.Is(err, refused) {
		t.Fatalf("err = %v", err)
	}
}

func TestSendArtifact(t *testing.T) {
	t.Parallel()
	fw := &fakeWorker{token: "test-token-0000"}
	srv := httptest.NewServer(fw.handler())
	t.Cleanup(srv.Close)
	st := openEmailStore(t)
	s := testService(st).WithArtifacts(fakeArtifacts{
		"art_md":   {Kind: "markdown", Name: "weekly", Title: "Weekly report", Content: []byte("Sales are **up**.")},
		"art_mail": {Kind: "email", Name: "hello", Title: "hello", Content: []byte("Hello **team**.")},
		"art_html": {Kind: "html", Name: "big", Title: "Big", Content: []byte("<p>" + strings.Repeat("x", ClipBytes) + "</p>")},
		"art_csv":  {Kind: "table", Name: "sales", Title: "Sales", FileName: "sales.csv", MIME: "text/csv", Content: []byte("a,b\n")},
	})
	configureTest(s, srv.URL)
	s.SetPublicURL("https://trebi.example")
	if _, err := s.EnsureAddress(t.Context(), "ws_1", "ellis-labs"); err != nil {
		t.Fatal(err)
	}
	send := func(id, subject string) SendRequest {
		t.Helper()
		q, err := s.Send(t.Context(), SendOpts{WorkspaceID: "ws_1", To: []string{"ops@example.com"}, Subject: subject,
			Artifact: &ArtifactRef{ID: id, Version: 2}})
		if err != nil {
			t.Fatalf("%s: %v", id, err)
		}
		flush(t, s)
		var sent SendRequest
		if err := json.Unmarshal(fw.lastSend, &sent); err != nil {
			t.Fatal(err)
		}
		var aid string
		var n int
		if err := st.DB().QueryRow(`SELECT artifact_id, artifact_version FROM email_messages WHERE message_id=?`, q.MessageID).Scan(&aid, &n); err != nil || aid != id || n != 2 {
			t.Fatalf("%s row: %s %d %v", id, aid, n, err)
		}
		return sent
	}

	if sent := send("art_md", ""); sent.Subject != "Weekly report" || !strings.Contains(sent.HTML, ArtifactLinkLabel) ||
		!strings.Contains(sent.HTML, "art_md?v=2") || !strings.Contains(sent.HTML, "<strong") {
		t.Errorf("markdown: %q %q", sent.Subject, sent.HTML)
	}
	// A draft that a person sends carries no trace block.
	if sent := send("art_mail", "Hi"); sent.Subject != "Hi" || strings.Contains(sent.HTML, ArtifactLinkLabel) || sent.Text != "Hello **team**." {
		t.Errorf("draft: %q %q", sent.Subject, sent.HTML)
	}
	if sent := send("art_html", ""); len(sent.Attachments) != 1 || sent.Attachments[0].Name != "big-v2.html" || len(sent.HTML) > ClipBytes {
		t.Errorf("large html: %d bytes, %+v", len(sent.HTML), sent.Attachments)
	}
	if sent := send("art_csv", ""); len(sent.Attachments) != 1 || sent.Attachments[0].Name != "sales.csv" || !strings.Contains(sent.Text, "Sales is attached.") {
		t.Errorf("table: %q %+v", sent.Text, sent.Attachments)
	}
}

// TestSendArtifactHTMLHasLink: a small html artifact keeps its page and
// gets the trace block with the artifact link before </body>.
func TestSendArtifactHTMLHasLink(t *testing.T) {
	t.Parallel()
	fw := &fakeWorker{token: "test-token-0000"}
	srv := httptest.NewServer(fw.handler())
	t.Cleanup(srv.Close)
	page := "<html><body><p>" + strings.Repeat("y", 2<<10) + "</p></BODY></html>"
	s := testService(openEmailStore(t)).WithArtifacts(fakeArtifacts{
		"art_html": {Kind: "html", Name: "cars", Title: "Cars", Content: []byte(page)},
	})
	configureTest(s, srv.URL)
	s.SetPublicURL("http://mbp:7433/")
	if _, err := s.EnsureAddress(t.Context(), "ws_1", "ellis-labs"); err != nil {
		t.Fatal(err)
	}
	if _, err := s.Send(t.Context(), SendOpts{WorkspaceID: "ws_1", To: []string{"ops@example.com"},
		Artifact: &ArtifactRef{ID: "art_html", Version: 3}, RunID: "run_1",
		By: Sender{Kind: SenderJob, Name: "ellis/car-hunt"}}); err != nil {
		t.Fatal(err)
	}
	flush(t, s)
	var sent SendRequest
	if err := json.Unmarshal(fw.lastSend, &sent); err != nil {
		t.Fatal(err)
	}
	art := "http://mbp:7433/artifacts/art_html?v=3"
	block := strings.Index(sent.HTML, "<table")
	if !strings.HasPrefix(sent.HTML, "<html><body><p>yyy") || block < 0 || !strings.HasSuffix(sent.HTML, "</BODY></html>") {
		t.Fatalf("html = %q", sent.HTML)
	}
	for _, want := range []string{"Job ellis/car-hunt", "http://mbp:7433/run/run_1", art} {
		if !strings.Contains(sent.HTML[block:], want) {
			t.Errorf("trace block lacks %q: %q", want, sent.HTML[block:])
		}
	}
	if !strings.HasSuffix(sent.Text, "--\nJob: ellis/car-hunt\nRun: run_1 http://mbp:7433/run/run_1\nReport: "+art) {
		t.Errorf("text = %q", sent.Text)
	}
}

// TestBuildMIMETrace: a draft that a run sends has the trace block in both
// parts, with no artifact line; a draft that a person sends has none.
func TestBuildMIMETrace(t *testing.T) {
	t.Parallel()
	s := New(openEmailStore(t))
	s.SetPublicURL("http://mbp:7433")
	parts := func(d Draft) (text, html string) {
		t.Helper()
		raw, _, err := s.BuildMIME(d)
		if err != nil {
			t.Fatal(err)
		}
		m, err := mail.ReadMessage(strings.NewReader(string(raw)))
		if err != nil {
			t.Fatal(err)
		}
		_, params, _ := mime.ParseMediaType(m.Header.Get("Content-Type"))
		r := multipart.NewReader(m.Body, params["boundary"])
		for {
			p, err := r.NextPart()
			if err == io.EOF {
				return text, html
			}
			if err != nil {
				t.Fatal(err)
			}
			b, _ := io.ReadAll(p)
			if strings.HasPrefix(p.Header.Get("Content-Type"), "text/html") {
				html = string(b)
			} else {
				text = strings.ReplaceAll(string(b), "\r\n", "\n")
			}
		}
	}
	d := Draft{From: "me@example.com", To: []string{"a@example.com"}, Subject: "Hi", Text: "Hello **team**.",
		Trace: Trace{Sender: Sender{Kind: SenderAgent, Name: "ellis"}, RunID: "run_1", Artifact: &ArtifactRef{ID: "art_1", Version: 1}}}
	text, html := parts(d)
	if !strings.HasSuffix(text, "Hello **team**.\n\n--\nAgent: ellis\nRun: run_1 http://mbp:7433/run/run_1") {
		t.Errorf("text = %q", text)
	}
	if !strings.Contains(html, "Agent ellis") || !strings.Contains(html, `href="http://mbp:7433/run/run_1"`) || strings.Contains(html, "art_1") {
		t.Errorf("html = %q", html)
	}
	d.Trace = Trace{Artifact: d.Trace.Artifact}
	if text, html := parts(d); text != "Hello **team**." || strings.Contains(html, "/run/") {
		t.Errorf("person draft: text %q", text)
	}
}

func TestBuildMIME(t *testing.T) {
	t.Parallel()
	s := New(openEmailStore(t))
	raw, id, err := s.BuildMIME(Draft{From: "me@example.com", To: []string{"a@example.com"}, Cc: []string{"b@example.com"},
		Subject: "Grüße", InReplyTo: "<x@example.com>", Text: "Hello **team**."})
	if err != nil {
		t.Fatal(err)
	}
	m, err := mail.ReadMessage(strings.NewReader(string(raw)))
	if err != nil {
		t.Fatal(err)
	}
	subject, _ := new(mime.WordDecoder).DecodeHeader(m.Header.Get("Subject"))
	if m.Header.Get("Message-ID") != id || !strings.HasSuffix(id, "@example.com>") || subject != "Grüße" ||
		m.Header.Get("Cc") != "b@example.com" || m.Header.Get("In-Reply-To") != "<x@example.com>" {
		t.Fatalf("headers = %v", m.Header)
	}
	_, params, err := mime.ParseMediaType(m.Header.Get("Content-Type"))
	if err != nil {
		t.Fatal(err)
	}
	r := multipart.NewReader(m.Body, params["boundary"])
	var types []string
	var html string
	for {
		p, err := r.NextPart()
		if err == io.EOF {
			break
		}
		if err != nil {
			t.Fatal(err)
		}
		b, _ := io.ReadAll(p) // the reader decodes quoted-printable
		types = append(types, strings.Split(p.Header.Get("Content-Type"), ";")[0])
		if strings.HasPrefix(p.Header.Get("Content-Type"), "text/html") {
			html = string(b)
		}
	}
	if len(types) != 2 || types[0] != "text/plain" || types[1] != "text/html" || !strings.Contains(html, "<strong") {
		t.Fatalf("parts = %v, html %q", types, html)
	}
}
