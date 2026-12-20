package email

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/trebi-ai/trebi/internal/connectors"
	"github.com/trebi-ai/trebi/internal/job"
	"github.com/trebi-ai/trebi/internal/outbox"
	"github.com/trebi-ai/trebi/internal/store"
	"github.com/trebi-ai/trebi/internal/storetest"
)

// The cloud plan gates hosted mail at transport selection, so the
// service itself gates nothing; the refusal path is covered by the
// transport-selection tests.
func TestServiceUnconfigured(t *testing.T) {
	t.Parallel()
	s := testService(openEmailStore(t))

	st := s.Status(t.Context())
	if st.Configured || st.Entitlement != "ok" || st.WorkerHealth != nil {
		t.Errorf("status with no block = %+v", st)
	}
	if _, err := s.Client(); !errors.Is(err, ErrNotConfigured) {
		t.Errorf("client = %v, want ErrNotConfigured", err)
	}
	if err := s.SyncAddresses(t.Context(), []WorkspaceRef{{ID: "ws_1", Handle: "one"}}); err != nil {
		t.Errorf("sync with no block must be a no-op: %v", err)
	}
}

func TestEnsureRotateSync(t *testing.T) {
	t.Parallel()
	s := testService(openEmailStore(t))
	configureTest(s, "https://worker.example")

	a, err := s.EnsureAddress(t.Context(), "ws_1", "ellis-labs")
	if err != nil {
		t.Fatal(err)
	}
	if a.Domain != "mail.example.com" || !strings.HasPrefix(a.LocalPart, "ellis-labs-") {
		t.Fatalf("minted = %+v", a)
	}
	if len(a.LocalPart) != len("ellis-labs-")+tokenLen {
		t.Fatalf("local part %q: wrong length", a.LocalPart)
	}

	// Second call is idempotent.
	again, err := s.EnsureAddress(t.Context(), "ws_1", "renamed")
	if err != nil || again.LocalPart != a.LocalPart {
		t.Fatalf("re-ensure = %+v,%v; the address must stay", again, err)
	}

	// Rotate keeps the handle, changes the token, bumps the revision.
	rot, err := s.Rotate(t.Context(), "ws_1", "ellis-labs")
	if err != nil {
		t.Fatal(err)
	}
	if rot.Revision != 2 || rot.RotatedAt == "" {
		t.Fatalf("rotated = %+v", rot)
	}
	if !strings.HasPrefix(rot.LocalPart, "ellis-labs-") {
		t.Fatalf("rotate lost the handle: %q", rot.LocalPart)
	}
	if rot.LocalPart == a.LocalPart {
		t.Fatalf("rotate kept the old token: %q", rot.LocalPart)
	}

	// Rotate with a new handle takes it.
	rot, err = s.Rotate(t.Context(), "ws_1", "ellis")
	if err != nil || !strings.HasPrefix(rot.LocalPart, "ellis-") || len(rot.LocalPart) != len("ellis-")+tokenLen {
		t.Fatalf("rotate with handle = %+v,%v", rot, err)
	}

	// Sync mints for workspaces that lack one, skips those that have one.
	if err := s.SyncAddresses(t.Context(), []WorkspaceRef{
		{ID: "ws_1", Handle: "ellis"},
		{ID: "ws_2", Handle: "two"},
	}); err != nil {
		t.Fatal(err)
	}
	if n, _ := s.AddressCount(t.Context()); n != 2 {
		t.Fatalf("address count = %d, want 2", n)
	}
	known, err := s.KnownLocalParts(t.Context())
	if err != nil || len(known) != 2 {
		t.Fatalf("known = %v,%v", known, err)
	}

	// Masked hides the token; the agent subaddress carries the tag.
	m, err := s.Masked(t.Context(), "ws_1")
	if err != nil {
		t.Fatal(err)
	}
	if m.LocalPart != "ellis-******" {
		t.Errorf("masked = %q", m.LocalPart)
	}
	agent, err := s.AgentAddress(t.Context(), "ws_1", "research")
	if err != nil || agent != "ellis-******+research@mail.example.com" {
		t.Errorf("agent address = %q,%v", agent, err)
	}
	if _, err := s.AgentAddress(t.Context(), "ws_9", "research"); err != nil || agent == "" {
		t.Errorf("agent address on unknown workspace = %q,%v", agent, err)
	}

	// The full and masked Address rows feed the reveal payload (plan
	// 2026-09-24 B.3): the token comes back only in full.
	full, err := s.AgentAddressFull(t.Context(), "ws_1", "research")
	if err != nil {
		t.Fatal(err)
	}
	if !strings.HasPrefix(full.LocalPart, "ellis-") || !strings.HasSuffix(full.LocalPart, "+research") {
		t.Errorf("agent full = %+v", full)
	}
	if strings.Contains(full.LocalPart, "******") {
		t.Errorf("agent full must carry the token: %q", full.LocalPart)
	}
	masked, err := s.AgentAddressMasked(t.Context(), "ws_1", "research")
	if err != nil || masked.LocalPart != "ellis-******+research" {
		t.Errorf("agent masked = %+v,%v", masked, err)
	}
	if _, err := s.AgentAddressFull(t.Context(), "ws_9", "research"); !errors.Is(err, sql.ErrNoRows) {
		t.Errorf("agent full on unknown workspace = %v", err)
	}
}

func TestStatusProbesWorker(t *testing.T) {
	t.Parallel()
	fw := &fakeWorker{token: "test-token-0000"}
	fw.health = Health{Version: "1.0.0", SpoolDepth: 0, KnownCount: 1}
	srv := httptest.NewServer(fw.handler())
	t.Cleanup(srv.Close)

	s := testService(openEmailStore(t))
	configureTest(s, srv.URL)
	s.SetPollState(PollState{Position: 41, LastPoll: "2026-09-19T09:00:00Z"})

	st := s.Status(t.Context())
	if !st.Configured || st.Worker != srv.URL || st.Entitlement != "ok" {
		t.Errorf("status = %+v", st)
	}
	if st.WorkerHealth == nil || st.WorkerHealth.Version != "1.0.0" {
		t.Errorf("worker health = %+v err=%q", st.WorkerHealth, st.WorkerError)
	}
	if st.Position != 41 || st.PollIntervalMS != 30000 || !st.RequireDMARC {
		t.Errorf("loop facts missing: %+v", st)
	}

	// A dead Worker is reported, not returned.
	configureTest(s, "http://127.0.0.1:1")
	st = s.Status(t.Context())
	if st.WorkerError == "" || st.WorkerHealth != nil {
		t.Errorf("worker error = %q, health = %+v", st.WorkerError, st.WorkerHealth)
	}
}

func TestTestSendsAndLogs(t *testing.T) {
	t.Parallel()
	fw := &fakeWorker{token: "test-token-0000", sentID: "<t1@mail.example.com>"}
	srv := httptest.NewServer(fw.handler())
	t.Cleanup(srv.Close)

	st := openEmailStore(t)
	s := testService(st)
	configureTest(s, srv.URL)

	msgID, err := s.Test(t.Context(), []string{"ops@example.com"})
	if err != nil {
		t.Fatal(err)
	}
	if !strings.HasPrefix(msgID, "<") || !strings.HasSuffix(msgID, "@mail.example.com>") {
		t.Errorf("message id = %q", msgID)
	}

	var sent SendRequest
	if err := json.Unmarshal(fw.lastSend, &sent); err != nil {
		t.Fatal(err)
	}
	if sent.From != "trebi@mail.example.com" || len(sent.To) != 1 || sent.To[0] != "ops@example.com" {
		t.Errorf("test send body = %+v", sent)
	}
	if sent.MessageID != msgID {
		t.Errorf("send message id %q != returned %q", sent.MessageID, msgID)
	}

	var direction, disposition, recipients string
	err = st.DB().QueryRowContext(t.Context(),
		`SELECT direction, disposition, recipients FROM email_messages WHERE direction = 'out'`).
		Scan(&direction, &disposition, &recipients)
	if err != nil {
		t.Fatalf("envelope row: %v", err)
	}
	if direction != "out" || disposition != "sent" || recipients != "ops@example.com" {
		t.Errorf("envelope = %s/%s/%s", direction, disposition, recipients)
	}

	// A failed send still logs the envelope, with the failure named.
	dead := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(http.StatusServiceUnavailable)
	}))
	t.Cleanup(dead.Close)
	configureTest(s, dead.URL)
	if _, err := s.Test(t.Context(), []string{"ops@example.com"}); err == nil {
		t.Error("send to a dead worker must fail")
	}
	var d2 string
	if err := st.DB().QueryRowContext(t.Context(),
		`SELECT disposition FROM email_messages WHERE disposition = 'send_failed'`).Scan(&d2); err != nil {
		t.Fatalf("send_failed envelope: %v", err)
	}
}

func TestSendAlertThreadsAndRecovers(t *testing.T) {
	t.Parallel()
	fw := &fakeWorker{token: "test-token-0000"}
	srv := httptest.NewServer(fw.handler())
	t.Cleanup(srv.Close)

	st := openEmailStore(t)
	s := testService(st)
	configureTest(s, srv.URL)

	now := time.Now().UTC().Format(time.RFC3339)
	if _, err := st.DB().ExecContext(t.Context(),
		`INSERT INTO inbox_items (id, kind, title, alert_kind, subject, revision, created_at, updated_at) VALUES (?,?,?,?,?,?,?,?)`,
		"inbox-1", "failure", "Run failed", "run_failed", "job/ws-1/deploy", 1, now, now); err != nil {
		t.Fatal(err)
	}
	const subject = "[Trebi] deploy failed"

	// First mail on the thread: no In-Reply-To, its own id is the root.
	first, err := sendAlert(t, s, "inbox-1", subject, 0)
	if err != nil {
		t.Fatal(err)
	}
	var sent SendRequest
	if err := json.Unmarshal(fw.lastSend, &sent); err != nil {
		t.Fatal(err)
	}
	if sent.MessageID != first || sent.InReplyTo != "" || len(sent.References) != 0 {
		t.Errorf("first send = %+v", sent)
	}
	if inReplyTo, root, disp := envelopeOf(t, st, first); inReplyTo != "" || root != first || disp != "sent" {
		t.Errorf("first envelope = %q/%q/%s", inReplyTo, root, disp)
	}
	var link string
	if err := st.DB().QueryRowContext(t.Context(),
		`SELECT email_message_id FROM inbox_items WHERE id='inbox-1'`).Scan(&link); err != nil || link != first {
		t.Errorf("inbox link = %q,%v; want the minted id", link, err)
	}
	if n := busCount(t, st, "email.sent"); n != 1 {
		t.Errorf("email.sent rows = %d, want 1", n)
	}

	// A repeat of the same fault threads under the first root, also when
	// the job title in the subject changes.
	second, err := sendAlert(t, s, "inbox-1", "[Trebi] Deploy to prod failed", 1)
	if err != nil {
		t.Fatal(err)
	}
	flush(t, s)
	if err := json.Unmarshal(fw.lastSend, &sent); err != nil {
		t.Fatal(err)
	}
	if sent.InReplyTo != first || len(sent.References) != 1 || sent.References[0] != first {
		t.Errorf("second send = %+v", sent)
	}
	if inReplyTo, root, _ := envelopeOf(t, st, second); inReplyTo != first || root != first {
		t.Errorf("second envelope = %q root %q", inReplyTo, root)
	}

	// A failure keeps the row queued with the body and the error, and
	// surfaces in Status. The next attempt sends the same Message-ID.
	fw.sendScript = []int{http.StatusInternalServerError}
	failed, err := sendAlert(t, s, "inbox-1", subject, 2)
	if err == nil {
		t.Fatal("a failed first attempt must return the error")
	}
	var status, body, errMsg string
	if err := st.DB().QueryRowContext(t.Context(), `
SELECT o.status, COALESCE(o.body,''), COALESCE(o.error_message,'')
FROM outbox o JOIN email_messages em ON em.outbox_id = o.id WHERE em.message_id=?`, failed).
		Scan(&status, &body, &errMsg); err != nil {
		t.Fatal(err)
	}
	if status != "pending" || body == "" || errMsg == "" {
		t.Errorf("failed row = %s body %q error %q; want pending with body and error", status, body, errMsg)
	}
	if _, root, disp := envelopeOf(t, st, failed); root != first || disp != "queued" {
		t.Errorf("failed envelope root=%q disposition=%s", root, disp)
	}
	if se := s.Status(t.Context()).SendError; se == "" {
		t.Error("send failure missing from Status")
	}
	fw.sendScript = nil
	flush(t, s)
	if err := json.Unmarshal(fw.lastSend, &sent); err != nil {
		t.Fatal(err)
	}
	if sent.MessageID != failed {
		t.Errorf("retry message id = %q, want %q", sent.MessageID, failed)
	}
	if se := s.Status(t.Context()).SendError; se != "" {
		t.Errorf("send error not cleared: %q", se)
	}
	if _, _, disp := envelopeOf(t, st, failed); disp != "sent" {
		t.Errorf("retried envelope = %s, want sent", disp)
	}
}

// TestSendAlertReminderReplies: a request reminder answers the mail of its
// request: In-Reply-To is that mail, and the subject starts with "Re:".
func TestSendAlertReminderReplies(t *testing.T) {
	t.Parallel()
	fw := &fakeWorker{token: "test-token-0000"}
	srv := httptest.NewServer(fw.handler())
	t.Cleanup(srv.Close)
	st := openEmailStore(t)
	s := testService(st)
	configureTest(s, srv.URL)
	now := time.Now().UTC().Format(time.RFC3339)
	for _, r := range [][]string{{"req", "request", "request/R1"}, {"rem", "request_reminder", "reminder/R1"}} {
		if _, err := st.DB().ExecContext(t.Context(),
			`INSERT INTO inbox_items (id, kind, title, alert_kind, subject, revision, created_at, updated_at) VALUES (?,'request','t',?,?,1,?,?)`,
			r[0], r[1], r[2], now, now); err != nil {
			t.Fatal(err)
		}
	}
	request, err := sendAlert(t, s, "req", "[Trebi] Sling Coder asks: Ship it?", 0)
	if err != nil {
		t.Fatal(err)
	}
	row, reminder, err := s.SendAlert(t.Context(), AlertMail{
		InboxID: "rem", Subject: "[Trebi] Reminder", Text: "Reminder: this question waits.",
		Link: "https://trebi.example.com/run/r1", LinkLabel: "Answer", Details: "Sling Coder · sling",
		To: []string{"ops@example.com"}, ThreadKind: "request", ThreadKey: "request/R1", Reply: true,
	})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := s.ob.SendNow(t.Context(), row.ID); err != nil {
		t.Fatal(err)
	}
	var sent SendRequest
	if err := json.Unmarshal(fw.lastSend, &sent); err != nil {
		t.Fatal(err)
	}
	if sent.MessageID != reminder || sent.InReplyTo != request || sent.Subject != "Re: [Trebi] Sling Coder asks: Ship it?" {
		t.Errorf("reminder send = %+v", sent)
	}
	if want := "Reminder: this question waits.\n\nAnswer: https://trebi.example.com/run/r1\n\nSling Coder · sling\n"; sent.Text != want {
		t.Errorf("text = %q, want %q", sent.Text, want)
	}
	for _, want := range []string{`>Answer</a>`, "Sling Coder · sling"} {
		if !strings.Contains(sent.HTML, want) {
			t.Errorf("html lacks %q", want)
		}
	}
}

// TestSendDaily: one mail holds one line per item. The row has the purpose
// daily and the recipient To. A repeat for the same person and day returns
// the stored row.
func TestSendDaily(t *testing.T) {
	t.Parallel()
	fw := &fakeWorker{token: "test-token-0000"}
	srv := httptest.NewServer(fw.handler())
	t.Cleanup(srv.Close)

	st := openEmailStore(t)
	s := testService(st)
	configureTest(s, srv.URL)
	addr, err := s.EnsureAddress(t.Context(), "ws_1", "ellis-labs")
	if err != nil {
		t.Fatal(err)
	}

	mail := DailyMail{
		WorkspaceID: "ws_1", Person: "fritz", To: "fritz@example.com", Day: "2026-12-20",
		Items: []DailyItem{
			{ID: "in-1", Title: "Deploy failed", Link: "https://trebi.example.com/inbox/in-1"},
			{ID: "in-2", Title: "Sling Coder asks: Ship it?"},
			{ID: "in-3", Title: "Invoice [2026-12] *overdue*: pay $5 (now) <today> & reply to a@b.co", Link: "https://trebi.example.com/inbox/in-3"},
		},
	}
	row, msgID, err := s.SendDaily(t.Context(), mail)
	if err != nil {
		t.Fatal(err)
	}
	if row.Purpose != outbox.PurposeDaily || row.Recipients != mail.To || row.Subject != "3 items wait for you" {
		t.Errorf("row = %s/%q/%q; want daily, %q, and the count of the items", row.Purpose, row.Recipients, row.Subject, mail.To)
	}
	want := "3 items wait for you\n\n" +
		"- Deploy failed: https://trebi.example.com/inbox/in-1\n" +
		"- Sling Coder asks: Ship it?\n" +
		"- " + mail.Items[2].Title + ": https://trebi.example.com/inbox/in-3\n"
	if row.Body != want {
		t.Errorf("body = %q, want %q", row.Body, want)
	}

	row, err = s.ob.SendNow(t.Context(), row.ID)
	if err != nil || row.Status != outbox.StatusSent {
		t.Fatalf("send = %s, %v", row.Status, err)
	}
	var sent SendRequest
	if err := json.Unmarshal(fw.lastSend, &sent); err != nil {
		t.Fatal(err)
	}
	if sent.Subject != "3 items wait for you" || len(sent.To) != 1 || sent.To[0] != mail.To ||
		sent.MessageID != msgID || sent.From != addr.Full() {
		t.Errorf("sent = %+v", sent)
	}
	if sent.Text != want {
		t.Errorf("text = %q, want %q", sent.Text, want)
	}
	// In the HTML part the title is the text of its link, as it is written.
	for _, want := range []string{
		`<a href="https://trebi.example.com/inbox/in-1"`,
		">Deploy failed</a>",
		">Sling Coder asks: Ship it?</li>",
		">Invoice [2026-12] *overdue*: pay $5 (now) &lt;today&gt; &amp; reply to a@b.co</a>",
	} {
		if !strings.Contains(sent.HTML, want) {
			t.Errorf("html lacks %q:\n%s", want, sent.HTML)
		}
	}

	// A repeat for the same person and day returns the stored mail. Another
	// day is a new mail, and one item has its own subject.
	again, againID, err := s.SendDaily(t.Context(), mail)
	if err != nil || again.ID != row.ID || againID != msgID {
		t.Errorf("repeat = %s/%s, %v; want %s/%s", again.ID, againID, err, row.ID, msgID)
	}
	mail.Day, mail.Items = "2026-12-21", mail.Items[:1]
	next, nextID, err := s.SendDaily(t.Context(), mail)
	if err != nil || next.ID == row.ID || nextID == msgID || next.Subject != "1 item waits for you" {
		t.Errorf("next day = %+v, %s, %v; want a new row with one item", next, nextID, err)
	}

	// A mail with no recipient, no item, no person, or no day is not queued.
	for name, bad := range map[string]DailyMail{
		"no recipient": {WorkspaceID: "ws_1", Person: "fritz", Day: "2026-12-22", Items: mail.Items},
		"no item":      {WorkspaceID: "ws_1", Person: "fritz", To: "fritz@example.com", Day: "2026-12-22"},
		"no person":    {WorkspaceID: "ws_1", To: "fritz@example.com", Day: "2026-12-22", Items: mail.Items},
		"no day":       {WorkspaceID: "ws_1", Person: "fritz", To: "fritz@example.com", Items: mail.Items},
	} {
		if _, _, err := s.SendDaily(t.Context(), bad); err == nil {
			t.Errorf("%s: want an error", name)
		}
	}
}

// TestSendFailsAfterAttempts: the last failed attempt fails the row and
// marks the envelope send_failed. A retry sends the same Message-ID.
func TestSendFailsAfterAttempts(t *testing.T) {
	t.Parallel()
	fw := &fakeWorker{token: "test-token-0000"}
	srv := httptest.NewServer(fw.handler())
	t.Cleanup(srv.Close)
	st := openEmailStore(t)
	s := testService(st)
	configureTest(s, srv.URL)
	if _, err := s.EnsureAddress(t.Context(), "ws_1", "ellis-labs"); err != nil {
		t.Fatal(err)
	}
	fw.sendScript = []int{500, 500, 500, 500, 500}
	q, err := s.Send(t.Context(), SendOpts{
		WorkspaceID: "ws_1", To: []string{"ops@example.com"}, Subject: "digest", Text: "ready",
	})
	if err != nil {
		t.Fatal(err)
	}
	for range 5 {
		flush(t, s)
	}
	row, err := s.ob.Get(t.Context(), q.OutboxID)
	if err != nil {
		t.Fatal(err)
	}
	if row.Status != outbox.StatusFailed || row.Attempts != 5 || row.Body != "ready" || row.ErrorMessage == "" {
		t.Errorf("row = %+v; want failed after 5 attempts with body and error", row)
	}
	if _, _, disp := envelopeOf(t, st, q.MessageID); disp != "send_failed" {
		t.Errorf("envelope = %s, want send_failed", disp)
	}
	m, err := s.ListMessages(t.Context(), MessageListOpts{Direction: "out"})
	if err != nil || len(m) != 1 || m[0].OutboxID != q.OutboxID || m[0].Status != "failed" || m[0].Error == "" {
		t.Errorf("message wire = %+v, %v", m, err)
	}
	if _, err := s.ob.Retry(t.Context(), q.OutboxID); err != nil {
		t.Fatal(err)
	}
	flush(t, s)
	var sent SendRequest
	if err := json.Unmarshal(fw.lastSend, &sent); err != nil {
		t.Fatal(err)
	}
	if sent.MessageID != q.MessageID {
		t.Errorf("retry message id = %q, want %q", sent.MessageID, q.MessageID)
	}
	if _, _, disp := envelopeOf(t, st, q.MessageID); disp != "sent" {
		t.Errorf("envelope after retry = %s, want sent", disp)
	}
}

// TestSendParts: the HTML part and the files ride the outbox row to the
// Worker, and the row drops them once sent. The text part of an HTML send
// is the HTML as text.
func TestSendParts(t *testing.T) {
	t.Parallel()
	fw := &fakeWorker{token: "test-token-0000"}
	srv := httptest.NewServer(fw.handler())
	t.Cleanup(srv.Close)
	st := openEmailStore(t)
	s := testService(st)
	configureTest(s, srv.URL)
	if _, err := s.EnsureAddress(t.Context(), "ws_1", "ellis-labs"); err != nil {
		t.Fatal(err)
	}
	q, err := s.Send(t.Context(), SendOpts{
		WorkspaceID: "ws_1", To: []string{"ops@example.com"}, Subject: "digest",
		HTML: "<p>ready</p>", Attachments: []SendAttachment{{Name: "q3.csv", Content: []byte("a,b\n")}},
	})
	if err != nil {
		t.Fatal(err)
	}
	flush(t, s)
	var sent SendRequest
	if err := json.Unmarshal(fw.lastSend, &sent); err != nil {
		t.Fatal(err)
	}
	if sent.HTML != "<p>ready</p>" || sent.Text != "ready" || len(sent.Attachments) != 1 ||
		sent.Attachments[0].Type != "text/csv" || string(sent.Attachments[0].Content) != "a,b\n" {
		t.Errorf("sent = %+v", sent)
	}
	var parts sql.NullString
	if err := st.DB().QueryRow(`SELECT parts FROM outbox WHERE id=?`, q.OutboxID).Scan(&parts); err != nil || parts.Valid {
		t.Errorf("parts after send = %v, %v; want NULL", parts, err)
	}

	if _, err := s.Send(t.Context(), SendOpts{
		WorkspaceID: "ws_1", To: []string{"ops@example.com"}, Subject: "report", Text: "Runs are **up**.",
	}); err != nil {
		t.Fatal(err)
	}
	flush(t, s)
	if err := json.Unmarshal(fw.lastSend, &sent); err != nil {
		t.Fatal(err)
	}
	if sent.Text != "Runs are **up**." || !strings.Contains(sent.HTML, "<strong") {
		t.Errorf("markdown send: text %q, html %q", sent.Text, sent.HTML)
	}

	long := strings.Repeat("Run "+strings.Repeat("ok and ", 60)+"done.\n\n", 400)
	if _, err := s.Send(t.Context(), SendOpts{
		WorkspaceID: "ws_1", To: []string{"ops@example.com"}, Subject: "long", Text: long,
		Attachments: []SendAttachment{{Name: "q3.csv", Content: []byte("a,b\n")}},
	}); err != nil {
		t.Fatal(err)
	}
	flush(t, s)
	if err := json.Unmarshal(fw.lastSend, &sent); err != nil {
		t.Fatal(err)
	}
	if sent.Text != long || len(sent.HTML) > ClipBytes || len(sent.Attachments) != 2 ||
		sent.Attachments[1].Name != FullMailName || sent.Attachments[1].Type != "text/html" {
		t.Errorf("long send: html %d bytes, %d files", len(sent.HTML), len(sent.Attachments))
	}

	png := []byte("\x89PNG\r\n\x1a\n")
	if _, err := s.Send(t.Context(), SendOpts{
		WorkspaceID: "ws_1", To: []string{"ops@example.com"}, Subject: "chart", HTML: `<img src="cid:chart-1">`,
		Attachments: []SendAttachment{{Name: "chart-1.png", Content: png, ContentID: " chart-1 "}, {Name: "q3.csv", Content: []byte("a\n")}},
	}); err != nil {
		t.Fatal(err)
	}
	flush(t, s)
	if err := json.Unmarshal(fw.lastSend, &sent); err != nil {
		t.Fatal(err)
	}
	if len(sent.Attachments) != 2 || sent.Attachments[0].ContentID != "chart-1" || sent.Attachments[0].Type != "image/png" || sent.Attachments[1].ContentID != "" {
		t.Errorf("inline send attachments = %+v", sent.Attachments)
	}
	if strings.Count(string(fw.lastSend), `"content_id"`) != 1 {
		t.Errorf("content_id must be on the inline file only: %s", fw.lastSend)
	}
	tooMany := make([]SendAttachment, MaxAttachments+1)
	for i := range tooMany {
		tooMany[i] = SendAttachment{Name: fmt.Sprintf("f%d.txt", i)}
	}
	for name, opts := range map[string]SendOpts{
		"too many files":    {Attachments: tooMany},
		"too large":         {HTML: strings.Repeat("x", MaxSendBytes)},
		"path in name":      {Text: "ready", Attachments: []SendAttachment{{Name: "../x.txt"}}},
		"newline":           {Text: "ready", Attachments: []SendAttachment{{Name: "x\r\nBcc: y.txt"}}},
		"bad type":          {Text: "ready", Attachments: []SendAttachment{{Name: "x.txt", Type: "nonsense"}}},
		"text and html":     {Text: "ready", HTML: "<p>ready</p>"},
		"bad content id":    {Text: "ready", Attachments: []SendAttachment{{Name: "c.png", ContentID: "a b"}}},
		"long content id":   {Text: "ready", Attachments: []SendAttachment{{Name: "c.png", ContentID: strings.Repeat("a", 65)}}},
		"content id on csv": {Text: "ready", Attachments: []SendAttachment{{Name: "q.csv", ContentID: "q"}}},
		"same content id":   {Text: "ready", Attachments: []SendAttachment{{Name: "a.png", ContentID: "c"}, {Name: "b.png", ContentID: "c"}}},
		"no body":           {Text: " "},
	} {
		if name == "too many files" {
			opts.Text = "ready"
		}
		opts.WorkspaceID, opts.To, opts.Subject = "ws_1", []string{"ops@example.com"}, "digest"
		if _, err := s.Send(t.Context(), opts); !errors.Is(err, ErrContent) {
			t.Errorf("%s: err = %v; want ErrContent", name, err)
		}
	}
}

// TestSendTraceFooter: a send from a run names the job and links the run in
// both parts, in the frame and in own HTML. A person send has no block.
func TestSendTraceFooter(t *testing.T) {
	t.Parallel()
	fw := &fakeWorker{token: "test-token-0000"}
	srv := httptest.NewServer(fw.handler())
	t.Cleanup(srv.Close)
	s := testService(openEmailStore(t))
	configureTest(s, srv.URL)
	s.SetPublicURL("http://mbp:7433")
	if _, err := s.EnsureAddress(t.Context(), "ws_1", "ellis-labs"); err != nil {
		t.Fatal(err)
	}
	by := Sender{Kind: SenderJob, Name: "ellis/car-hunt"}
	cases := []struct {
		name      string
		opts      SendOpts
		traced    bool
		htmlStart string
	}{
		{"markdown", SendOpts{Text: "Cars are **cheap**.", RunID: "run_1", By: by}, true, "<!DOCTYPE html>"},
		{"own html with body", SendOpts{HTML: "<html><body><p>cars</p></body></html>", RunID: "run_1", By: by}, true, "<html><body><p>cars</p><table"},
		{"own html no body", SendOpts{HTML: "<p>cars</p>", RunID: "run_1", By: by}, true, "<p>cars</p><table"},
		{"person", SendOpts{Text: "Cars are **cheap**."}, false, "<!DOCTYPE html>"},
	}
	for _, c := range cases {
		c.opts.WorkspaceID, c.opts.To, c.opts.Subject = "ws_1", []string{"ops@example.com"}, "cars"
		if _, err := s.Send(t.Context(), c.opts); err != nil {
			t.Fatalf("%s: %v", c.name, err)
		}
		flush(t, s)
		var sent SendRequest
		if err := json.Unmarshal(fw.lastSend, &sent); err != nil {
			t.Fatal(err)
		}
		hasHTML := strings.Contains(sent.HTML, "Job ellis/car-hunt") && strings.Contains(sent.HTML, `href="http://mbp:7433/run/run_1"`)
		hasText := strings.Contains(sent.Text, "\n--\nJob: ellis/car-hunt\nRun: run_1 http://mbp:7433/run/run_1")
		if hasHTML != c.traced || hasText != c.traced || !strings.HasPrefix(sent.HTML, c.htmlStart) {
			t.Errorf("%s: html %v, text %v, want %v\nhtml %q\ntext %q", c.name, hasHTML, hasText, c.traced, sent.HTML, sent.Text)
		}
	}
}

type fakeStyles map[string]job.StyleYAML

func (f fakeStyles) EmailStyle(_ context.Context, workspaceID, agent string) (job.StyleYAML, error) {
	return f[workspaceID+"/"+agent], nil
}

// TestSendStyle: a send with no HTML part gets the report layout in the
// style of the workspace; the test mail gets the minimal layout.
func TestSendStyle(t *testing.T) {
	t.Parallel()
	fw := &fakeWorker{token: "test-token-0000"}
	srv := httptest.NewServer(fw.handler())
	t.Cleanup(srv.Close)
	s := testService(openEmailStore(t)).WithStyles(fakeStyles{
		"ws_1/": {Accent: "#0f766e", Logo: "https://acme.com/l.png", Footer: "Acme Ops"},
	})
	configureTest(s, srv.URL)
	if _, err := s.EnsureAddress(t.Context(), "ws_1", "ellis-labs"); err != nil {
		t.Fatal(err)
	}
	if _, err := s.Send(t.Context(), SendOpts{
		WorkspaceID: "ws_1", To: []string{"ops@example.com"}, Subject: "digest", Text: "See [runs](https://x.io).", FromName: "Growth",
	}); err != nil {
		t.Fatal(err)
	}
	flush(t, s)
	var sent SendRequest
	if err := json.Unmarshal(fw.lastSend, &sent); err != nil {
		t.Fatal(err)
	}
	for _, w := range []string{"border-top:4px solid #0f766e", `src="https://acme.com/l.png" alt="Growth"`, "Acme Ops", "color:#0f766e"} {
		if !strings.Contains(sent.HTML, w) {
			t.Errorf("send html misses %q", w)
		}
	}
	if _, err := s.Test(t.Context(), []string{"ops@example.com"}); err != nil {
		t.Fatal(err)
	}
	if err := json.Unmarshal(fw.lastSend, &sent); err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(sent.HTML, "The email channel works.") || strings.Contains(sent.HTML, "border-top:4px") {
		t.Errorf("test html = %q", sent.HTML)
	}
}

// TestSendDoesNotGate drives the explicit send (plan I.3): Send enqueues the
// mail for any recipient. The gate is workspaces.Service.CheckSend.
func TestSendDoesNotGate(t *testing.T) {
	t.Parallel()
	fw := &fakeWorker{token: "test-token-0000"}
	srv := httptest.NewServer(fw.handler())
	t.Cleanup(srv.Close)

	st := openEmailStore(t)
	s := testService(st)
	configureTest(s, srv.URL)
	if _, err := s.EnsureAddress(t.Context(), "ws_1", "ellis-labs"); err != nil {
		t.Fatal(err)
	}
	// Send does not gate: workspaces.Service.CheckSend decides before it.
	// The mail carries the plain workspace address.
	q, err := s.Send(t.Context(), SendOpts{
		WorkspaceID: "ws_1", To: []string{"ops@example.com"},
		Subject: "digest", Text: "ready",
	})
	if err != nil {
		t.Fatal(err)
	}
	first := q.MessageID
	var sent SendRequest
	flush(t, s)
	if err := json.Unmarshal(fw.lastSend, &sent); err != nil {
		t.Fatal(err)
	}
	if sent.From == "" || strings.Contains(sent.From, "+") || !strings.HasSuffix(sent.From, "@mail.example.com") {
		t.Errorf("from = %q; want the plain workspace address", sent.From)
	}
	if sent.MessageID != first {
		t.Errorf("message id %q != returned %q", sent.MessageID, first)
	}
	if inReplyTo, root, disp := envelopeOf(t, st, first); inReplyTo != "" || root != first || disp != "sent" {
		t.Errorf("envelope = %q/%q/%s", inReplyTo, root, disp)
	}

	// An agent send rides the agent subaddress.
	if _, err := s.Send(t.Context(), SendOpts{
		WorkspaceID: "ws_1", Agent: "research", To: []string{"ops@example.com"},
		Subject: "digest", Text: "ready",
	}); err != nil {
		t.Fatal(err)
	}
	flush(t, s)
	if err := json.Unmarshal(fw.lastSend, &sent); err != nil {
		t.Fatal(err)
	}
	if !strings.HasSuffix(sent.From, "+research@mail.example.com") {
		t.Errorf("agent from = %q", sent.From)
	}

	// A reply threads onto the root of the message it answers.
	tq, err := s.Send(t.Context(), SendOpts{
		WorkspaceID: "ws_1", To: []string{"ops@example.com"},
		Subject: "digest", Text: "ready", InReplyTo: first,
	})
	if err != nil {
		t.Fatal(err)
	}
	threaded := tq.MessageID
	flush(t, s)
	if err := json.Unmarshal(fw.lastSend, &sent); err != nil {
		t.Fatal(err)
	}
	if sent.InReplyTo != first || len(sent.References) == 0 || sent.References[len(sent.References)-1] != first {
		t.Errorf("threaded send = %+v", sent)
	}
	if inReplyTo, root, _ := envelopeOf(t, st, threaded); inReplyTo != first || root != first {
		t.Errorf("threaded envelope = %q/%q", inReplyTo, root)
	}

	// A stranger passes: Send only enqueues.
	if _, err := s.Send(t.Context(), SendOpts{
		WorkspaceID: "ws_1", To: []string{"ops@example.com", "stranger@example.net"},
		Subject: "digest", Text: "ready",
	}); err != nil {
		t.Fatalf("stranger = %v, want queued", err)
	}
}

// TestSendAlertFromWorkspaceAddress: an alert for a workspace leaves from
// that workspace's address, so a reply routes back through the Worker. A
// sender of trebi@<domain> has no <slug>-<token> shape, so the Worker drops
// the reply before the known-set check (plan A.10, Phase 5).
func TestSendAlertFromWorkspaceAddress(t *testing.T) {
	t.Parallel()
	fw := &fakeWorker{token: "test-token-0000"}
	srv := httptest.NewServer(fw.handler())
	t.Cleanup(srv.Close)

	st := openEmailStore(t)
	s := testService(st)
	configureTest(s, srv.URL)
	addr, err := s.EnsureAddress(t.Context(), "ws_1", "ellis-labs")
	if err != nil {
		t.Fatal(err)
	}

	now := time.Now().UTC().Format(time.RFC3339)
	for _, tc := range []struct{ id, workspace, want string }{
		{"inbox-ws", "ws_1", addr.Full()},
		{"inbox-none", "", "trebi@mail.example.com"},
	} {
		if _, err := st.DB().ExecContext(t.Context(),
			`INSERT INTO inbox_items (id, kind, title, workspace_id, revision, created_at, updated_at)
			 VALUES (?,?,?,?,?,?,?)`,
			tc.id, "failure", "Run failed", store.NullStr(tc.workspace), 1, now, now); err != nil {
			t.Fatal(err)
		}
		if _, err := sendAlert(t, s, tc.id, "[trebi] Run failed: "+tc.id, 0); err != nil {
			t.Fatal(err)
		}
		flush(t, s)
		var sent SendRequest
		if err := json.Unmarshal(fw.lastSend, &sent); err != nil {
			t.Fatal(err)
		}
		if sent.From != tc.want {
			t.Errorf("%s: from = %q, want %q", tc.id, sent.From, tc.want)
		}
	}

	// The workspace address carries the <slug>-<token> shape the Worker
	// needs to match a reply back to the workspace.
	if !strings.Contains(addr.LocalPart, "-") {
		t.Errorf("local part %q has no separator; a reply cannot route", addr.LocalPart)
	}
}

// hostedTransport is the hosted mail transport under test: a scripted
// mint plus inert send and fetch. It satisfies Transport and HostedMint
// the way the daemon's cloudTransport does.
type hostedTransport struct {
	mu    sync.Mutex
	mints []string
	seen  []string
}

func (h *hostedTransport) Send(context.Context, SendRequest) (SendResult, error) {
	return SendResult{}, nil
}

func (h *hostedTransport) Attachment(context.Context, string) ([]byte, string, error) {
	return nil, "", nil
}

func (h *hostedTransport) Health(context.Context) (Health, error) {
	return Health{Version: "hosted"}, nil
}

func (h *hostedTransport) MintAddress(_ context.Context, _, handle string) (string, error) {
	h.mu.Lock()
	defer h.mu.Unlock()
	h.seen = append(h.seen, "mint:"+handle)
	if len(h.mints) == 0 {
		return "", errors.New("no scripted mint left")
	}
	out := h.mints[0]
	h.mints = h.mints[1:]
	return out, nil
}

// TestEnsureRotateHosted pins Part D: the hosted transport mints in the
// cloud, the row keeps the address the worker assigned, and a rotation
// replaces it instead of minting a local token.
func TestEnsureRotateHosted(t *testing.T) {
	t.Parallel()
	tr := &hostedTransport{mints: []string{"ellis-labs-one@mail.example.com", "ellis-labs-two@mail.example.com"}}
	s := testService(openEmailStore(t))
	cfg := testSettings("") // no Worker: the hosted selection supplies the transport
	s.Configure(cfg, tr)

	a, err := s.EnsureAddress(t.Context(), "ws_1", "ellis-labs")
	if err != nil {
		t.Fatal(err)
	}
	if a.LocalPart != "ellis-labs-one" || a.Domain != "mail.example.com" {
		t.Fatalf("hosted address = %+v", a)
	}
	if _, err := s.EnsureAddress(t.Context(), "ws_1", "ellis-labs"); err != nil {
		t.Fatal(err)
	}
	if len(tr.seen) != 1 || tr.seen[0] != "mint:ellis-labs" {
		t.Fatalf("mints = %v; one mint with the handle, and no re-mint", tr.seen)
	}

	a2, err := s.Rotate(t.Context(), "ws_1", "ellis-labs")
	if err != nil {
		t.Fatal(err)
	}
	if a2.LocalPart != "ellis-labs-two" || a2.Revision != 2 || a2.RotatedAt == "" {
		t.Fatalf("rotated = %+v", a2)
	}
}

// TestDeliverHostedRoutesLikePoll runs the poll test's body through the
// hosted transport: one inbound path, two transports (plan 2026-09-22
// Part L). The routing decisions must not move.
func TestDeliverHostedRoutesLikePoll(t *testing.T) {
	t.Parallel()
	st := openEmailStore(t)
	s := testService(st)
	cfg := testSettings("")
	cfg.Domain = "" // the hosted transport learns its domain from the mint
	s.Configure(cfg, &hostedTransport{mints: []string{"a-hosted1@mail.example.com"}})

	addr, err := s.EnsureAddress(t.Context(), "ws_1", "ellis-labs")
	if err != nil {
		t.Fatal(err)
	}
	msgs := []IngressMessage{
		{V: 1, ID: "h1", LocalPart: addr.LocalPart, To: []string{addr.LocalPart + "@in.example.com"}, Tag: "research", From: "any@example.net", Dmarc: "pass"},
		{V: 1, ID: "h2", LocalPart: addr.LocalPart, To: []string{addr.LocalPart + "@in.example.com"}, From: "ops@example.com", Dmarc: "pass"},
		{V: 1, ID: "h3", LocalPart: addr.LocalPart, To: []string{addr.LocalPart + "@in.example.com"}, Tag: "billing", From: "ops@example.com", Dmarc: "pass"},
		{V: 1, ID: "h4", LocalPart: addr.LocalPart, To: []string{addr.LocalPart + "@in.example.com"}, Tag: "billing", From: "stranger@example.net", Dmarc: "pass"},
		{V: 1, ID: "h5", LocalPart: addr.LocalPart, To: []string{addr.LocalPart + "@in.example.com"}, Tag: "research", From: "ops@example.com", Dmarc: "fail"},
		{V: 1, ID: "h6", LocalPart: "nobody-t0k0n0", To: []string{"nobody-t0k0n0@in.example.com"}, From: "ops@example.com", Dmarc: "pass"},
	}
	indexAgent(t, st, "ws_1", "research")
	acts := &fakeActions{env: testRouteEnv()}
	conn := connectors.New(st, nil, nil)
	s.AttachIngress(NewIngress(s, conn, acts, time.Minute, false))

	for _, msg := range msgs {
		if err := s.Deliver(t.Context(), msg); err != nil {
			t.Fatalf("deliver %s: %v", msg.ID, err)
		}
	}
	if len(acts.asks) != 3 || strings.Contains(acts.asks[0], "Misrouted") ||
		!strings.Contains(acts.asks[2], "Misrouted email for +billing") {
		t.Errorf("asks = %q", acts.asks)
	}
	if len(acts.inbox) != 2 || acts.inbox[1] != ReasonDMARCSpoof {
		t.Errorf("inbox = %q", acts.inbox)
	}
	for _, tc := range []struct {
		id, disp, run, conv, inbox string
	}{
		{"h1", "routed", "", "conv-1", ""},
		{"h2", "routed", "", "conv-2", ""},
		{"h3", "misrouted", "", "conv-3", "in-1"},
		{"h4", "dropped", "", "", ""},
		{"h5", "dropped", "", "", "in-2"},
		{"h6", "dropped", "", "", ""},
	} {
		var disp, run, conv, inbox string
		err := st.DB().QueryRowContext(t.Context(),
			`SELECT disposition, COALESCE(run_id,''), COALESCE(conversation_id,''), COALESCE(inbox_id,'')
			 FROM email_messages WHERE id=?`, tc.id).
			Scan(&disp, &run, &conv, &inbox)
		if err != nil {
			t.Fatalf("row %s: %v", tc.id, err)
		}
		if disp != tc.disp || run != tc.run || conv != tc.conv || inbox != tc.inbox {
			t.Errorf("%s = %s/%s/%s/%s; want %s/%s/%s/%s",
				tc.id, disp, run, conv, inbox, tc.disp, tc.run, tc.conv, tc.inbox)
		}
	}
	if n := busCount(t, st, "email.received"); n != 3 {
		t.Errorf("email.received frames = %d, want 3", n)
	}
	var events int
	if err := st.DB().QueryRowContext(t.Context(),
		`SELECT COUNT(*) FROM events WHERE connector='email'`).Scan(&events); err != nil || events != 3 {
		t.Errorf("injected events = %d err %v, want 3", events, err)
	}

	// A redelivery after a reconnect routes nothing twice (the socket is
	// at-least-once and the row id dedupes).
	for _, msg := range msgs {
		if err := s.Deliver(t.Context(), msg); err != nil {
			t.Fatalf("redeliver %s: %v", msg.ID, err)
		}
	}
	if len(acts.asks) != 3 || len(acts.inbox) != 2 {
		t.Errorf("redelivery routed twice: asks %d inbox %d",
			len(acts.asks), len(acts.inbox))
	}
	if n := busCount(t, st, "email.received"); n != 3 {
		t.Errorf("email.received frames after redelivery = %d, want 3", n)
	}
}

// testService builds a service with an outbox whose email retry waits 1ms.
func testService(st *store.Store) *Service {
	s := New(st)
	ob := outbox.New(st)
	ob.Register(outbox.KindEmail, s.Outbound(), outbox.Policy{Base: time.Millisecond, Max: time.Millisecond, Attempts: 5})
	s.WithOutbox(ob)
	// Every workspace has the admin ops@example.com.
	s.AttachIngress(NewIngress(s, connectors.New(st, nil, nil),
		&fakeActions{env: RouteEnv{Admins: []string{"ops@example.com"}}}, time.Minute, false))
	return s
}

// flush makes one outbox pass over every pending row.
func flush(t *testing.T, s *Service) {
	t.Helper()
	time.Sleep(2 * time.Millisecond) // the 1 ms backoff counts from the previous pass
	if err := s.ob.SendDue(t.Context(), time.Now().Add(time.Hour)); err != nil {
		t.Fatal(err)
	}
}

func envelopeOf(t *testing.T, st *store.Store, messageID string) (inReplyTo, root, disposition string) {
	t.Helper()
	err := st.DB().QueryRowContext(t.Context(),
		`SELECT COALESCE(in_reply_to,''), thread_root, disposition FROM email_messages WHERE message_id=?`,
		messageID).Scan(&inReplyTo, &root, &disposition)
	if err != nil {
		t.Fatalf("envelope %s: %v", messageID, err)
	}
	return inReplyTo, root, disposition
}

func busCount(t *testing.T, st *store.Store, topic string) int {
	t.Helper()
	var n int
	if err := st.DB().QueryRowContext(t.Context(),
		`SELECT COUNT(*) FROM event_log WHERE topic=?`, topic).Scan(&n); err != nil {
		t.Fatalf("bus count %s: %v", topic, err)
	}
	return n
}

func openEmailStore(t *testing.T) *store.Store {
	t.Helper()
	st, err := storetest.OpenPath(filepath.Join(t.TempDir(), "a.db"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = st.Close() })
	return st
}

// configureTest installs the bearer transport against one Worker URL.
func configureTest(s *Service, worker string) {
	cfg := testSettings(worker)
	s.Configure(cfg, NewClient(cfg.Worker, cfg.Token))
}

func testSettings(worker string) *Settings {
	return &Settings{
		Worker:           worker,
		Token:            "test-token-0000",
		Domain:           "mail.example.com",
		PollInterval:     30 * time.Second,
		RequireDMARC:     true,
		FromName:         "Trebi",
		ContentRetention: 45 * 24 * time.Hour,
	}
}

// sendAlert enqueues one alert mail to ops@example.com and makes the first
// attempt. It returns an error when that attempt did not send.
func sendAlert(t *testing.T, s *Service, inboxID, subject string, step int) (string, error) {
	t.Helper()
	row, msgID, err := s.SendAlert(t.Context(), AlertMail{
		InboxID: inboxID, Subject: subject, Text: "kind: run_failed",
		To: []string{"ops@example.com"}, RouteStep: step,
	})
	if err != nil {
		return "", err
	}
	if row, err = s.ob.SendNow(t.Context(), row.ID); err != nil {
		return msgID, err
	}
	if row.Status != outbox.StatusSent {
		return msgID, errors.New(row.ErrorMessage)
	}
	return msgID, nil
}

// TestSendAlertDedupeReturnsStoredMessageID: a repeat of one inbox item and
// step returns the Message-ID that is stored and linked to the item.
func TestSendAlertDedupeReturnsStoredMessageID(t *testing.T) {
	t.Parallel()
	st := openEmailStore(t)
	s := testService(st)
	configureTest(s, "http://127.0.0.1:1")
	now := time.Now().UTC().Format(time.RFC3339)
	if _, err := st.DB().ExecContext(t.Context(),
		`INSERT INTO inbox_items (id, kind, title, alert_kind, subject, revision, created_at, updated_at) VALUES (?,?,?,?,?,?,?,?)`,
		"inbox-1", "failure", "Run failed", "run_failed", "job/ws-1/deploy", 1, now, now); err != nil {
		t.Fatal(err)
	}
	mail := AlertMail{InboxID: "inbox-1", Subject: "[Trebi] deploy failed", Text: "kind: run_failed", To: []string{"ops@example.com"}}
	row1, id1, err := s.SendAlert(t.Context(), mail)
	if err != nil {
		t.Fatal(err)
	}
	row2, id2, err := s.SendAlert(t.Context(), mail)
	if err != nil {
		t.Fatal(err)
	}
	if id1 != id2 || row1.ID != row2.ID {
		t.Fatalf("repeat = %s/%s, first = %s/%s", row2.ID, id2, row1.ID, id1)
	}
	var link string
	if err := st.DB().QueryRowContext(t.Context(),
		`SELECT email_message_id FROM inbox_items WHERE id='inbox-1'`).Scan(&link); err != nil || link != id2 {
		t.Fatalf("inbox link = %q, %v; want %q", link, err, id2)
	}
}

// TestSendDedupeKeyQueuesOnce: two sends with one DedupeKey write one mail.
func TestSendDedupeKeyQueuesOnce(t *testing.T) {
	t.Parallel()
	st := openEmailStore(t)
	s := testService(st)
	configureTest(s, "http://127.0.0.1:1")
	if _, err := s.EnsureAddress(t.Context(), "ws_1", "ellis-labs"); err != nil {
		t.Fatal(err)
	}
	opts := SendOpts{
		WorkspaceID: "ws_1", To: []string{"ops@example.com"}, Subject: "digest", Text: "ready", DedupeKey: "report/run-1",
	}
	q1, err := s.Send(t.Context(), opts)
	if err != nil {
		t.Fatal(err)
	}
	q2, err := s.Send(t.Context(), opts)
	if err != nil {
		t.Fatal(err)
	}
	if q1 != q2 {
		t.Fatalf("second send = %+v, first = %+v", q2, q1)
	}
	var n int
	if err := st.DB().QueryRowContext(t.Context(), `SELECT COUNT(*) FROM email_messages WHERE direction='out'`).Scan(&n); err != nil || n != 1 {
		t.Fatalf("email rows = %d, %v", n, err)
	}
}

// TestListMessagesMixedCaseIDs proves that lowercase inbound ids and
// uppercase outbound ids sort and page together by time.
func TestListMessagesMixedCaseIDs(t *testing.T) {
	t.Parallel()
	st := openEmailStore(t)
	s := testService(st)
	if _, err := st.DB().Exec(`INSERT INTO email_messages (id, workspace_id, direction, disposition, created_at) VALUES
		('01m440rzhkq1kdzb2as9v9det1','ws_1','in','misrouted','2026-10-04T17:53:19Z'),
		('01M440SVM2FCSTF66JBNFQRPVW','ws_1','out','sent','2026-10-04T17:53:47Z'),
		('01M3K74H52V1N2BTSV7ECEMC39','ws_1','out','sent','2026-09-28T05:17:23Z')`); err != nil {
		t.Fatal(err)
	}
	m, err := s.ListMessages(t.Context(), MessageListOpts{Limit: 2})
	if err != nil {
		t.Fatal(err)
	}
	if len(m) != 2 || m[0].ID != "01M440SVM2FCSTF66JBNFQRPVW" || m[1].ID != "01m440rzhkq1kdzb2as9v9det1" {
		t.Fatalf("first page = %+v", m)
	}
	next, err := s.ListMessages(t.Context(), MessageListOpts{Limit: 2, Cursor: m[1].ID})
	if err != nil || len(next) != 1 || next[0].ID != "01M3K74H52V1N2BTSV7ECEMC39" {
		t.Fatalf("second page = %+v, %v", next, err)
	}
}

// TestMessageContent: both directions keep their text. Inbound HTML is
// sanitized on read. The prune clears old text and keeps the rows.
func TestMessageContent(t *testing.T) {
	t.Parallel()
	fw := &fakeWorker{token: "test-token-0000"}
	srv := httptest.NewServer(fw.handler())
	t.Cleanup(srv.Close)
	st := openEmailStore(t)
	s := testService(st)
	configureTest(s, srv.URL)
	if _, err := s.EnsureAddress(t.Context(), "ws_1", "ellis-labs"); err != nil {
		t.Fatal(err)
	}
	if _, err := s.Send(t.Context(), SendOpts{
		WorkspaceID: "ws_1", To: []string{"ops@example.com"}, Subject: "digest",
		HTML: "<p>ready</p>",
	}); err != nil {
		t.Fatal(err)
	}
	flush(t, s)
	in := IngressMessage{ID: "01m440rzhkq1kdzb2as9v9det1", From: "ops@example.com", Subject: "hi",
		Text: "hello", HTML: `<p onclick="x()">hello</p><script>bad()</script>`}
	if _, err := s.RecordInbound(t.Context(), in, RouteDecision{WorkspaceID: "ws_1", Class: RouteAssistant}); err != nil {
		t.Fatal(err)
	}
	out, err := s.ListMessages(t.Context(), MessageListOpts{Direction: "out"})
	if err != nil || len(out) != 1 {
		t.Fatalf("out = %+v, %v", out, err)
	}
	got := func(id string) *Content {
		t.Helper()
		m, err := s.GetMessage(t.Context(), id)
		if err != nil {
			t.Fatal(err)
		}
		return m.Content
	}
	if c := got(out[0].ID); c == nil || c.Text != "ready" || c.HTML != "<p>ready</p>" {
		t.Errorf("outbound content = %+v", c)
	}
	c := got(in.ID)
	if c == nil || c.Text != "hello" || !strings.Contains(c.HTML, "hello") ||
		strings.Contains(c.HTML, "script") || strings.Contains(c.HTML, "onclick") {
		t.Errorf("inbound content = %+v", c)
	}
	if n, err := s.PruneContent(t.Context(), time.Now(), 45*24*time.Hour); err != nil || n != 0 {
		t.Fatalf("early prune = %d, %v", n, err)
	}
	if n, err := s.PruneContent(t.Context(), time.Now().Add(46*24*time.Hour), 45*24*time.Hour); err != nil || n != 2 {
		t.Fatalf("prune = %d, %v", n, err)
	}
	if got(out[0].ID) != nil || got(in.ID) != nil {
		t.Error("content survived the prune")
	}
}

// TestMessageContentOff: a zero retention keeps no text.
func TestMessageContentOff(t *testing.T) {
	t.Parallel()
	st := openEmailStore(t)
	s := testService(st)
	cfg := testSettings("http://127.0.0.1:1")
	cfg.ContentRetention = 0
	s.Configure(cfg, NewClient(cfg.Worker, cfg.Token))
	in := IngressMessage{ID: "01m440rzhkq1kdzb2as9v9det1", From: "ops@example.com", Text: "hello"}
	if _, err := s.RecordInbound(t.Context(), in, RouteDecision{WorkspaceID: "ws_1", Class: RouteAssistant}); err != nil {
		t.Fatal(err)
	}
	m, err := s.GetMessage(t.Context(), in.ID)
	if err != nil || m.Content != nil {
		t.Errorf("message = %+v, %v; want no content", m, err)
	}
}
