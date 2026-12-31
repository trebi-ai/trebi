package alerts_test

import (
	"context"
	"encoding/json"
	"slices"
	"testing"
	"time"

	"github.com/trebi-ai/trebi/internal/alerts"
	"github.com/trebi-ai/trebi/internal/cloudlink"
	"github.com/trebi-ai/trebi/internal/conversations"
	"github.com/trebi-ai/trebi/internal/notify"
	"github.com/trebi-ai/trebi/internal/store"
)

// noticeFixture is Fritz with one phone, and his chat "Oil change is due"
// with the agent carbuddy in run1.
type noticeFixture struct {
	*railFixture
	conv *conversations.Service
	ws   string
	chat string
}

func (f *noticeFixture) exec(t *testing.T, query string, args ...any) {
	t.Helper()
	if _, err := f.st.DB().Exec(query, args...); err != nil {
		t.Fatal(err)
	}
}

func (f *noticeFixture) newChat(t *testing.T, channel string) string {
	t.Helper()
	c, err := f.conv.Create(context.Background(), conversations.CreateOpts{Workspace: f.ws, OperatorID: "agt_car", Title: "Oil change is due",
		OriginChannel: channel, Key: conversations.PersonKeyPrefix("fritz") + channel})
	if err != nil {
		t.Fatal(err)
	}
	return c.ID
}

func (f *noticeFixture) newRun(t *testing.T, id, kind, chat string) {
	t.Helper()
	f.exec(t, `INSERT INTO runs (id, status, harness, workspace_id, job_id, trace_id, kind, conversation_id, updated_at, started_at)
		VALUES (?,'running','fake',?,'agt_car','',?,?,'','')`, id, f.ws, kind, chat)
}

func (f *noticeFixture) report(t *testing.T, device string, r alerts.Report) {
	t.Helper()
	if err := f.svc.Presence(context.Background(), "Fritz", device, r); err != nil {
		t.Fatal(err)
	}
}

// looks reports that Fritz has the chat on the screen of a device.
func (f *noticeFixture) looks(t *testing.T, device, chat string) {
	t.Helper()
	f.report(t, device, alerts.Report{Front: new(true), Conversation: &chat, Idle: new(time.Duration(0))})
}

// works reports that Fritz uses the Mac with another app in front.
func (f *noticeFixture) works(t *testing.T) {
	t.Helper()
	f.report(t, alerts.DeviceLocal, alerts.Report{Front: new(false), Idle: new(time.Duration(0)), CanNotify: new(true)})
}

// ask makes an approval question of run1.
func (f *noticeFixture) ask(t *testing.T) {
	t.Helper()
	f.exec(t, `INSERT INTO approvals (id, run_id, status, created_at, revision) VALUES ('ap1','run1','pending','',1)`)
	f.event(t, "approval.created", "ap1", f.now, map[string]string{"run_id": "run1"})
}

func (f *noticeFixture) event(t *testing.T, topic, id string, at time.Time, attrs map[string]string) {
	t.Helper()
	raw, err := json.Marshal(attrs)
	if err != nil {
		t.Fatal(err)
	}
	f.svc.HandleEvent(context.Background(), store.StreamEvent{Topic: topic, ID: id, TS: at, Attrs: raw})
}

// turn ends a turn of a run with status. A text is the stored reply.
func (f *noticeFixture) turn(t *testing.T, run, chat, status, text string, at time.Time) {
	t.Helper()
	f.event(t, "conversation.activity", chat, at, map[string]string{"run_id": run, "status": "working"})
	if text != "" {
		if err := f.conv.AppendRunResult(context.Background(), chat, run, 1, text); err != nil {
			t.Fatal(err)
		}
	}
	f.event(t, "conversation.activity", chat, at, map[string]string{"run_id": run, "status": status})
}

func (f *noticeFixture) shown(t *testing.T, device string) []alerts.DeviceNotice {
	t.Helper()
	list, err := f.svc.Notices(context.Background(), "Fritz", device)
	if err != nil {
		t.Fatal(err)
	}
	return list
}

// TestRailUsesNotice: one approval gives one push to the phone, with the
// words of the agent and the chat, and no email from the cloud. The email
// of the order goes out after 30 minutes.
func TestRailUsesNotice(t *testing.T) {
	t.Parallel()
	f := newNoticeFixture(t, fritzPhone())
	f.ask(t)
	f.tick()
	f.advance(time.Minute)
	pushes := f.pushes()
	if len(pushes) != 1 {
		t.Fatalf("pushes %+v, want one", pushes)
	}
	p := pushes[0]
	if p.Title != "carbuddy needs your OK" || p.Subtitle != "Oil change is due" || p.Summary != "Book the oil change for Tuesday at 09:00?" ||
		p.ConversationID != f.chat || p.MessageID == "" || p.Kind != "approval" || p.Silent || p.Mail == nil || *p.Mail ||
		!slices.Equal(p.Actions, []string{cloudlink.ActionApprove, cloudlink.ActionDeny}) || !slices.Equal(p.Clients, []string{"cli_f1"}) {
		t.Fatalf("push %+v", p)
	}
	if len(f.w.sent()) != 0 {
		t.Fatalf("a mail before 30 minutes: %+v", f.w.sent())
	}
	f.advance(29 * time.Minute)
	if len(f.w.sent()) != 1 || len(f.pushes()) != 1 {
		t.Fatalf("after 30 minutes: mails %d pushes %d", len(f.w.sent()), len(f.pushes()))
	}
}

// TestNoticeSurvivesRestart: the 30 seconds of a question on a screen and
// the 2 minutes of a Mac notification continue in a new process. The new
// process sends nothing before it knows which device is in use.
func TestNoticeSurvivesRestart(t *testing.T) {
	t.Parallel()
	f := newNoticeFixture(t, fritzPhone())
	restart := func() { f.svc = alerts.New(f.st, f.opts) }
	f.looks(t, alerts.DeviceLocal, f.chat)
	f.ask(t)
	f.tick()
	if len(f.shown(t, alerts.DeviceLocal)) != 0 || len(f.pushes()) != 0 {
		t.Fatalf("a question of a chat on a screen shows at once")
	}
	restart()
	f.advance(31 * time.Second)
	if len(f.shown(t, alerts.DeviceLocal)) != 0 || len(f.pushes()) != 0 {
		t.Fatalf("the new process did not wait for a report")
	}
	f.works(t)
	f.tick()
	if list := f.shown(t, alerts.DeviceLocal); len(list) != 1 || list[0].Place != notify.PlaceSystem || list[0].Route != "/chat/"+f.chat {
		t.Fatalf("notices of the Mac after the hold: %+v", list)
	}
	f.advance(110 * time.Second)
	restart()
	f.advance(20 * time.Second)
	if len(f.pushes()) != 0 {
		t.Fatalf("a push in the first 45 seconds with no report")
	}
	f.advance(30 * time.Second)
	if len(f.pushes()) != 1 || len(f.shown(t, alerts.DeviceLocal)) != 0 {
		t.Fatalf("pushes %+v, notices of the Mac %+v, want one push only", f.pushes(), f.shown(t, alerts.DeviceLocal))
	}
}

func TestPresenceExpires(t *testing.T) {
	t.Parallel()
	f := newNoticeFixture(t, fritzPhone())
	f.looks(t, alerts.DeviceLocal, f.chat)
	for _, tc := range []struct {
		after time.Duration
		front bool
	}{{74 * time.Second, true}, {2 * time.Second, false}} {
		f.now = f.now.Add(tc.after)
		devices, err := f.svc.Devices(context.Background(), "Fritz")
		if err != nil || len(devices) != 2 || devices[0].ID != alerts.DeviceLocal || devices[0].Front != tc.front {
			t.Fatalf("%s later: %+v, %v, want front %v", tc.after, devices, err, tc.front)
		}
	}
}

// TestPresenceClearsNotice: a chat that opens on one device takes its
// notification from the phone. The withdrawal waits for the cloud link.
func TestPresenceClearsNotice(t *testing.T) {
	t.Parallel()
	f := newNoticeFixture(t, fritzPhone())
	f.ask(t)
	f.tick()
	if list := f.shown(t, "cli_f1"); len(list) != 1 || list[0].Place != notify.PlacePush {
		t.Fatalf("notices of the phone %+v", list)
	}
	f.spy.mu.Lock()
	f.spy.closed = true
	f.spy.mu.Unlock()
	f.looks(t, alerts.DeviceLocal, f.chat)
	f.tick()
	if list := f.shown(t, "cli_f1"); len(list) != 0 {
		t.Fatalf("the notice stays on the phone: %+v", list)
	}
	f.spy.mu.Lock()
	f.spy.closed = false
	f.spy.mu.Unlock()
	f.tick()
	f.tick()
	got := f.spy.withdrawn
	if len(got) != 1 || got[0].Path != "/chat/"+f.chat || !slices.Equal(got[0].Clients, []string{"cli_f1"}) || got[0].Badge != 1 {
		t.Fatalf("withdrawals %+v, want one", got)
	}
}

// TestNoticeReplacesOlder: a chat has one notice. A question replaces the
// answer before it, and an answer does not replace an open question.
func TestNoticeReplacesOlder(t *testing.T) {
	t.Parallel()
	f := newNoticeFixture(t, fritzPhone())
	f.report(t, "cli_f1", alerts.Report{Front: new(true), Idle: new(3 * time.Minute)})
	f.turn(t, "run1", f.chat, "done", "The parts are here.", f.now)
	f.tick()
	f.ask(t)
	f.tick()
	f.turn(t, "run1", f.chat, "done", "I wait.", f.now)
	f.tick()
	if list := f.shown(t, "cli_f1"); len(list) != 1 || list[0].Kind != notify.NoticeNeeds {
		t.Fatalf("notices %+v, want the question only", list)
	}
	if p := f.pushes(); len(p) != 2 || p[0].Kind != "answer" || p[1].Kind != "approval" || p[0].ConversationID != p[1].ConversationID {
		t.Fatalf("pushes %+v", p)
	}
	if len(f.spy.withdrawn) != 0 {
		t.Fatalf("the new push replaces the old one, but %+v", f.spy.withdrawn)
	}
}

// TestAnswerNotice: which ends of a turn give a notice.
func TestAnswerNotice(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	const text = "The oil change is booked."
	for _, tc := range []struct {
		name  string
		do    func(t *testing.T, f *noticeFixture)
		title string
	}{
		{"done", func(t *testing.T, f *noticeFixture) { f.turn(t, "run1", f.chat, "done", text, f.now) }, "carbuddy answered"},
		{"failed", func(t *testing.T, f *noticeFixture) { f.turn(t, "run1", f.chat, "failed", "", f.now) }, "carbuddy stopped with a problem"},
		{"stopped", func(t *testing.T, f *noticeFixture) { f.turn(t, "run1", f.chat, "stopped", text, f.now) }, ""},
		{"a job run", func(t *testing.T, f *noticeFixture) {
			f.newRun(t, "run2", "job", f.chat)
			f.turn(t, "run2", f.chat, "done", text, f.now)
		}, ""},
		{"no reply", func(t *testing.T, f *noticeFixture) { f.turn(t, "run1", f.chat, "done", "", f.now) }, ""},
		{"a chat of an app", func(t *testing.T, f *noticeFixture) {
			chat := f.newChat(t, conversations.ChannelApp)
			f.newRun(t, "run2", "agent", chat)
			f.turn(t, "run2", chat, "done", text, f.now)
		}, ""},
		{"an old event", func(t *testing.T, f *noticeFixture) {
			f.turn(t, "run1", f.chat, "done", text, f.now.Add(-11*time.Minute))
		}, ""},
		{"the agent is off", func(t *testing.T, f *noticeFixture) {
			if err := f.svc.SetAnswersOf(ctx, "Fritz", "agt_car", false); err != nil {
				t.Fatal(err)
			}
			f.turn(t, "run1", f.chat, "done", text, f.now)
		}, ""},
		{"answers are off", func(t *testing.T, f *noticeFixture) {
			if err := f.svc.SetNotifySettings(ctx, "Fritz", new(false), nil); err != nil {
				t.Fatal(err)
			}
			f.turn(t, "run1", f.chat, "done", text, f.now)
		}, ""},
		{"the chat is on a screen", func(t *testing.T, f *noticeFixture) {
			f.looks(t, "cli_f1", f.chat)
			f.turn(t, "run1", f.chat, "done", text, f.now)
		}, ""},
		{"the assistant goes idle two times", func(t *testing.T, f *noticeFixture) {
			f.exec(t, `UPDATE conversations SET operator_id='' WHERE id=?`, f.chat)
			for _, status := range []string{"running", "idle", "idle"} {
				f.event(t, "conversation.updated", f.chat, f.now, map[string]string{"status": status})
				if status == "running" {
					if _, err := f.conv.AppendAssistant(ctx, f.chat, 1, text); err != nil {
						t.Fatal(err)
					}
				}
			}
		}, "The assistant answered"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			f := newNoticeFixture(t, fritzPhone())
			f.looks(t, "cli_f1", "")
			tc.do(t, f)
			for range 3 {
				f.advance(5 * time.Second)
			}
			list := f.shown(t, "cli_f1")
			if tc.title == "" {
				if len(list) != 0 || len(f.pushes()) != 0 {
					t.Fatalf("notices %+v, pushes %+v, want none", list, f.pushes())
				}
				return
			}
			if len(list) != 1 || list[0].Title != tc.title || list[0].Subtitle != "Oil change is due" || list[0].Body != "" ||
				list[0].Place != notify.PlaceApp || list[0].Kind != notify.NoticeAnswer {
				t.Fatalf("notices %+v, want %q in Trebi", list, tc.title)
			}
		})
	}
	t.Run("no app of the person reports its use", func(t *testing.T) {
		t.Parallel()
		f := newNoticeFixture(t, fritzPhone())
		f.turn(t, "run1", f.chat, "done", text, f.now)
		f.tick()
		if len(f.pushes()) != 0 {
			t.Fatalf("pushes %+v", f.pushes())
		}
	})
}

// TestAssistantPermissionNotice: the assistant that waits for a permission
// has no Inbox item, but it gives a notice. The next status closes it.
func TestAssistantPermissionNotice(t *testing.T) {
	t.Parallel()
	f := newNoticeFixture(t, fritzPhone())
	f.event(t, "conversation.updated", f.chat, f.now, map[string]string{"status": "running"})
	f.event(t, "conversation.updated", f.chat, f.now, map[string]string{"status": "waiting"})
	f.tick()
	if p := f.pushes(); len(p) != 1 || p[0].Kind != "request" || p[0].MessageID != "" || p[0].ConversationID != f.chat {
		t.Fatalf("pushes %+v", p)
	}
	f.event(t, "conversation.updated", f.chat, f.now, map[string]string{"status": "running"})
	f.tick()
	if len(f.shown(t, "cli_f1")) != 0 || len(f.spy.withdrawn) != 1 {
		t.Fatalf("notices %+v, withdrawals %+v", f.shown(t, "cli_f1"), f.spy.withdrawn)
	}
}

// TestQuietNoticeIsSilent: the quiet hours of the settings count, not those
// of the order. A normal question shows with no sound, and an urgent one
// rings.
func TestQuietNoticeIsSilent(t *testing.T) {
	t.Parallel()
	f := newNoticeFixture(t, fritzPhone())
	clock := func(d time.Duration) string { return f.now.Add(d).Format("15:04") }
	quiet := &notify.Quiet{From: clock(-time.Hour), To: clock(time.Hour), Zone: "UTC"}
	if err := f.svc.SetNotifySettings(context.Background(), "Fritz", nil, quiet); err != nil {
		t.Fatal(err)
	}
	f.raise(t, alerts.KindWaiting, alerts.Signals{})
	f.raise(t, alerts.KindRequest, alerts.Signals{Payment: true})
	f.tick()
	silent := map[string]bool{}
	for _, p := range f.pushes() {
		silent[p.Kind] = p.Silent
	}
	if len(silent) != 2 || !silent["approval"] || silent["request"] {
		t.Fatalf("pushes %+v", f.pushes())
	}
	if err := f.svc.SetNotifySettings(context.Background(), "Fritz", nil, &notify.Quiet{}); err != nil {
		t.Fatal(err)
	}
	if got, err := f.svc.NotifySettings(context.Background(), "Fritz"); err != nil || got.Quiet != nil || !got.Answers {
		t.Fatalf("settings with no quiet hours: %+v, %v", got, err)
	}
}

// TestMacOnlyPersonMailsAfter30m: a person with a Mac and no phone gets the
// question on the Mac, and the email only after 30 minutes.
func TestMacOnlyPersonMailsAfter30m(t *testing.T) {
	t.Parallel()
	f := newNoticeFixture(t, nil)
	f.works(t)
	f.raise(t, alerts.KindWaiting, alerts.Signals{})
	f.tick()
	if list := f.shown(t, alerts.DeviceLocal); len(list) != 1 || list[0].Place != notify.PlaceSystem || len(f.w.sent()) != 0 {
		t.Fatalf("notices %+v, mails %d", list, len(f.w.sent()))
	}
	f.advance(29 * time.Minute)
	if len(f.w.sent()) != 0 {
		t.Fatalf("the mail ran before 30 minutes")
	}
	f.advance(time.Minute)
	if len(f.w.sent()) != 1 {
		t.Fatalf("mails %d, want one after 30 minutes", len(f.w.sent()))
	}
}

func newNoticeFixture(t *testing.T, phones fakePhones) *noticeFixture {
	t.Helper()
	f := &noticeFixture{railFixture: newRailFixture(t, nil, phones, yes)}
	f.now = time.Now().UTC() // the chat service uses the real clock
	if err := f.st.DB().QueryRow(`SELECT id FROM workspaces`).Scan(&f.ws); err != nil {
		t.Fatal(err)
	}
	f.people.byWS[f.ws] = f.people.byWS["ws"]
	f.exec(t, `INSERT INTO job_index (id,workspace_id,name,path,kind,active,updated_at) VALUES ('agt_car',?,'carbuddy','','agent',1,'')`, f.ws)
	f.conv = conversations.New(f.st)
	f.chat = f.newChat(t, conversations.ChannelUI)
	f.newRun(t, "run1", "agent", f.chat)
	return f
}

func fritzPhone() fakePhones { return fakePhones{"fritz": {phone("cli_f1")}} }
