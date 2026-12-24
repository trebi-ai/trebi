package email

import (
	"strings"
	"testing"
)

// TestThreadForSubjectFallback proves headers win, and a mail with no
// headers joins a thread only when the subject matches and the sender is a
// participant.
func TestThreadForSubjectFallback(t *testing.T) {
	t.Parallel()
	st := openEmailStore(t)
	s := testService(st)
	ctx := t.Context()
	room := MailboxRoom("ws_1", "")
	s.touchThread(ctx, room, "<root@x>", "Invoice", []string{"Ann@Example.com", "ops@example.com"})

	cases := []struct {
		name string
		msg  IngressMessage
		want string
	}{
		{"headers", IngressMessage{MessageID: "<b@x>", InReplyTo: "<other@x>", Subject: "Invoice", From: "ann@example.com"}, "<other@x>"},
		{"subject and participant", IngressMessage{MessageID: "<c@x>", Subject: "Re: invoice", From: "ann@example.com"}, "<root@x>"},
		{"stranger", IngressMessage{MessageID: "<d@x>", Subject: "Invoice", From: "bob@example.com"}, "<d@x>"},
		{"other subject", IngressMessage{MessageID: "<e@x>", Subject: "Lunch", From: "ann@example.com"}, "<e@x>"},
	}
	for _, tc := range cases {
		if got := s.threadFor(ctx, room, tc.msg); got != tc.want {
			t.Errorf("%s: thread %q, want %q", tc.name, got, tc.want)
		}
	}

	// A new CC joins the participants; the title stays.
	s.touchThread(ctx, room, "<root@x>", "Re: Invoice", []string{"carol@example.com", "ann@example.com"})
	var title, parts string
	if err := st.DB().QueryRow(`SELECT title, participants_json FROM channel_threads WHERE instance=? AND thread=?`, Instance, "<root@x>").Scan(&title, &parts); err != nil {
		t.Fatal(err)
	}
	if title != "Invoice" || strings.Join(decodeParticipants(parts), ",") != "ann@example.com,ops@example.com,carol@example.com" {
		t.Fatalf("thread %q %s", title, parts)
	}
}
