package connectors

import (
	"bytes"
	"context"
	"database/sql"
	"encoding/json"
	"log/slog"
	"os"
	"path/filepath"
	"reflect"
	"slices"
	"sort"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/trebi-ai/trebi/internal/audience"
	"github.com/trebi-ai/trebi/internal/connectors/manifest"
	"github.com/trebi-ai/trebi/internal/connectors/protocol"
	"github.com/trebi-ai/trebi/internal/home"
	"github.com/trebi-ai/trebi/internal/job"
	"github.com/trebi-ai/trebi/internal/journal"
	"github.com/trebi-ai/trebi/internal/questions"
	"github.com/trebi-ai/trebi/internal/routing"
	"github.com/trebi-ai/trebi/internal/routing/routingtest"
)

func TestFillLinesMeta(t *testing.T) {
	full := chatEvents("x")
	cases := []struct {
		name    string
		ev      manifest.Events
		payload string
		want    eventRecord
	}{
		{
			name: "every field",
			ev:   full,
			payload: `{"id":"m1","kind":"message","text":"hi","thread_id":"t1",
				"channel":{"id":"c1","name":"General"},"user":{"id":7,"name":"Ann"}}`,
			want: eventRecord{
				sourceID: "m1", identity: "7", sender: "Ann", eventType: "message", room: "c1", roomName: "General",
				thread: "t1", text: "hi", root: "t1", builtins: true,
			},
		},
		{
			name:    "identity path wins over the sender id",
			ev:      func() manifest.Events { e := full; e.Identity = "user.name"; return e }(),
			payload: `{"id":"m1","user":{"id":"u1","name":"Ann"}}`,
			want:    eventRecord{sourceID: "m1", identity: "Ann", sender: "Ann", text: "line", root: "m1", builtins: true},
		},
		{
			name:    "sender id without a name",
			ev:      full,
			payload: `{"id":"m1","user":{"id":"u1"}}`,
			want:    eventRecord{sourceID: "m1", identity: "u1", sender: "u1", text: "line", root: "m1", builtins: true},
		},
		{
			name:    "missing paths stay empty",
			ev:      full,
			payload: `{"other":1}`,
			want:    eventRecord{text: "line", builtins: true},
		},
		{
			name:    "no message keys",
			ev:      manifest.Events{Command: "x", Format: manifest.FormatJSON, ID: "id", Identity: "who"},
			payload: `{"id":"m1","who":"bob","text":"hi"}`,
			want:    eventRecord{sourceID: "m1", identity: "bob", text: "line", root: "m1"},
		},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			rec := eventRecord{payload: decodeLine(&tc.ev, strings.Join(strings.Fields(tc.payload), " ")), text: "line"}
			if err := fillLinesMeta(&rec, manifest.Manifest{Events: &tc.ev}); err != nil {
				t.Fatal(err)
			}
			rec.payload = nil
			if !reflect.DeepEqual(rec, tc.want) {
				t.Fatalf("got  %+v\nwant %+v", rec, tc.want)
			}
		})
	}
}

// TestLinesMappedColumns proves the mapped fields reach the events columns,
// and a missing path stays NULL.
func TestLinesMappedColumns(t *testing.T) {
	st, svc := newInternalService(t)
	ctx := context.Background()
	if _, err := svc.Create(ctx, linesEntry("chat", chatEvents("sleep 30"))); err != nil {
		t.Fatal(err)
	}
	full := map[string]any{
		"id": "m1", "kind": "message", "text": "hi", "thread_id": "t1",
		"channel": map[string]any{"id": "c1", "name": "General"}, "user": map[string]any{"id": "u1", "name": "Ann"},
	}
	id, err := svc.InjectEvent(ctx, "chat", full)
	if err != nil {
		t.Fatal(err)
	}
	cols := func(id string) []sql.NullString {
		t.Helper()
		out := make([]sql.NullString, 7)
		if err := st.DB().QueryRow(`SELECT identity, room, thread, sender, event_type, text, root FROM events WHERE id=?`, id).
			Scan(&out[0], &out[1], &out[2], &out[3], &out[4], &out[5], &out[6]); err != nil {
			t.Fatal(err)
		}
		return out
	}
	want := []string{"u1", "c1", "t1", "Ann", "message", "hi", "t1"}
	for i, c := range cols(id) {
		if !c.Valid || c.String != want[i] {
			t.Fatalf("column %d = %+v, want %q", i, c, want[i])
		}
	}

	id, err = svc.InjectEvent(ctx, "chat", map[string]any{"id": "m2"})
	if err != nil {
		t.Fatal(err)
	}
	for i, c := range cols(id)[:5] {
		if c.Valid {
			t.Fatalf("column %d = %q, want NULL", i, c.String)
		}
	}
	// The summary is the text, never the raw JSON that a line without a text path keeps as its text.
	for eventID, want := range map[string]string{mustEventID(t, st, "m1"): "hi", id: "Event"} {
		var summary string
		if err := st.DB().QueryRow(`SELECT summary FROM events WHERE id=?`, eventID).Scan(&summary); err != nil || summary != want {
			t.Fatalf("summary = %q (err %v), want %q", summary, err, want)
		}
	}

	// A stored event gets the built-in vars back.
	ev, err := svc.StoredGateEvent(ctx, mustEventID(t, st, "m1"))
	if err != nil {
		t.Fatal(err)
	}
	if v := ev.Vars(nil); v["room_name"] != "General" || v["sender"] != "Ann" || v["text"] != "hi" {
		t.Fatalf("vars = %v", v)
	}
}

// TestLinesUnknownTypeDropped proves a type that events.types does not
// declare is dropped with a log line, and a known type is stored with its
// thread row.
func TestLinesUnknownTypeDropped(t *testing.T) {
	st, svc := newInternalService(t)
	ctx := context.Background()
	var logs syncBuffer
	svc.log = slog.New(slog.NewTextHandler(&logs, nil))
	ev := chatEvents(`printf '{"id":"a","kind":"nope"}\n{"id":"b","kind":"message","channel":{"id":"c1"},"thread_id":"t1"}\n'; sleep 30`)
	ev.Types = []manifest.EventType{{Type: "message"}}
	if _, err := svc.Create(ctx, linesEntry("chat", ev)); err != nil {
		t.Fatal(err)
	}
	if err := svc.Start(ctx, "chat"); err != nil {
		t.Fatal(err)
	}
	count := func(q string) int {
		var n int
		if err := st.DB().QueryRow(q).Scan(&n); err != nil {
			t.Fatal(err)
		}
		return n
	}
	waitFor(t, func() bool { return count(`SELECT COUNT(*) FROM channel_threads WHERE instance<>''`) == 1 }, "no thread row")
	if n := count(`SELECT COUNT(*) FROM events WHERE source_id='b'`); n != 1 {
		t.Fatalf("known type rows = %d", n)
	}
	if n := count(`SELECT COUNT(*) FROM events WHERE source_id='a'`); n != 0 {
		t.Fatalf("unknown type rows = %d", n)
	}
	if !strings.Contains(logs.String(), "reason=unknown_type type=nope") {
		t.Fatalf("log = %q", logs.String())
	}
	if _, err := svc.InjectEvent(ctx, "chat", map[string]any{"id": "c", "kind": "nope"}); err == nil {
		t.Fatal("inject of an unknown type passed")
	}
}

// TestLinesRoomsTrigger proves a trigger with rooms: fires on a lines event
// of that room only, with the built-in vars.
func TestLinesRoomsTrigger(t *testing.T) {
	st, svc := newInternalService(t)
	ctx := context.Background()
	wsPath := filepath.Join(home.Base(), "ws")
	writeAgentFile(t, wsPath, "room")
	routingtest.Write(t, wsPath, "chat", routing.File{Mode: routing.ModeOff, Routes: []routing.Route{
		{Agent: "room", Gets: routing.GetsEveryMessage, Filter: job.TriggerYAML{Rooms: []string{"c1"}}},
	}})
	w, err := svc.ws.Add(ctx, wsPath, "room-ws")
	if err != nil {
		t.Fatal(err)
	}
	if err := svc.ws.RebuildIndex(ctx, w); err != nil {
		t.Fatal(err)
	}
	if _, err := svc.Create(ctx, linesEntry("chat", chatEvents("sleep 30"))); err != nil {
		t.Fatal(err)
	}
	for _, room := range []string{"c2", "c1"} {
		if _, err := svc.InjectEvent(ctx, "chat", map[string]any{
			"id": "m-" + room, "text": "hello", "channel": map[string]any{"id": room}, "user": map[string]any{"id": "u1"},
		}); err != nil {
			t.Fatal(err)
		}
	}
	rows, err := st.DB().Query(`SELECT COALESCE(vars_json,''), conversation_key FROM event_queue WHERE job_id=(SELECT id FROM job_index WHERE name='room')`)
	if err != nil {
		t.Fatal(err)
	}
	defer rows.Close()
	var got []map[string]string
	var keys []string
	for rows.Next() {
		var raw, key string
		if err := rows.Scan(&raw, &key); err != nil {
			t.Fatal(err)
		}
		var v map[string]string
		if err := json.Unmarshal([]byte(raw), &v); err != nil {
			t.Fatal(err)
		}
		got = append(got, v)
		keys = append(keys, key)
	}
	if err := rows.Err(); err != nil {
		t.Fatal(err)
	}
	if len(got) != 1 || got[0]["room"] != "c1" || got[0]["text"] != "hello" || got[0]["sender_id"] != "u1" || keys[0] != "c1" {
		t.Fatalf("queue = %v keys = %v", got, keys)
	}
}

// chatEvents is a lines events block that maps every message field.
func chatEvents(command string) manifest.Events {
	return manifest.Events{
		Command: command, Format: manifest.FormatJSON, Restart: manifest.RestartNever,
		ID: "id", Room: "channel.id", RoomName: "channel.name", Thread: "thread_id",
		Sender: "user.id", SenderName: "user.name", Type: "kind", Text: "text",
	}
}

func mustEventID(t *testing.T, st interface{ DB() *sql.DB }, sourceID string) string {
	t.Helper()
	var id string
	if err := st.DB().QueryRow(`SELECT id FROM events WHERE source_id=?`, sourceID).Scan(&id); err != nil {
		t.Fatal(err)
	}
	return id
}

// syncBuffer is a log sink that the supervisor goroutine and the test share.
type syncBuffer struct {
	mu  sync.Mutex
	buf bytes.Buffer
}

func (b *syncBuffer) Write(p []byte) (int, error) {
	b.mu.Lock()
	defer b.mu.Unlock()
	return b.buf.Write(p)
}

func (b *syncBuffer) String() string {
	b.mu.Lock()
	defer b.mu.Unlock()
	return b.buf.String()
}

func TestConversationKeyThreadless(t *testing.T) {
	t.Parallel()
	cases := []struct {
		name      string
		rec       eventRecord
		continues bool
		want      string
	}{
		{"threaded group message", eventRecord{room: "r1", root: "e1", sourceID: "e1"}, true, "r1/e1"},
		{"threadless group message", eventRecord{room: "r1", root: "e1", sourceID: "e1", threadless: true}, true, "r1"},
		{"threadless quote-reply", eventRecord{room: "r1", root: "e1", sourceID: "e2", replyTo: "e1", threadless: true}, true, "r1"},
		{"threadless DM", eventRecord{room: "r1", root: "r1", sourceID: "e3", threadless: true}, true, "r1"},
		{"threadless thread", eventRecord{room: "r1", root: "t1", thread: "t1", sourceID: "e4", threadless: true}, true, "r1/t1"},
		{"threadless without continues", eventRecord{room: "r1", root: "e1", sourceID: "e1", threadless: true}, false, "r1"},
	}
	for _, c := range cases {
		if got := c.rec.conversationKey(c.continues); got != c.want {
			t.Errorf("%s: key = %q, want %q", c.name, got, c.want)
		}
	}
}

// TestReplyClaimSkipsOwnerTrigger: a room that a reply job claims goes to
// the job, and the owner agent records no_match with the reason. Other rooms
// and other agents are not touched. A turned-off reply trigger claims nothing.
func TestReplyClaimSkipsOwnerTrigger(t *testing.T) {
	svc, wsID := replyClaimFixture(t)
	ctx := context.Background()
	cases := []struct {
		room        string
		wantQueued  []string
		wantSkipped bool
	}{
		{"r1", []string{"ellis/italy", "other"}, true},
		{"r2", []string{"ellis"}, false},
		{"r3", []string{"ellis"}, false},
	}
	for _, tc := range cases {
		if _, err := svc.InjectEvent(ctx, "chat", map[string]any{
			"id": "m-" + tc.room, "text": "hi", "channel": map[string]any{"id": tc.room}, "user": map[string]any{"id": "u1"},
		}); err != nil {
			t.Fatal(err)
		}
		evID := mustEventID(t, svc.st, "m-"+tc.room)
		rows, err := svc.st.DB().Query(`SELECT j.name, o.outcome, COALESCE(o.error_message,'') FROM event_outcomes o
			JOIN job_index j ON j.id = o.job_id WHERE o.event_id=? ORDER BY j.name`, evID)
		if err != nil {
			t.Fatal(err)
		}
		var queued []string
		skipped := false
		for rows.Next() {
			var name, outcome, msg string
			if err := rows.Scan(&name, &outcome, &msg); err != nil {
				t.Fatal(err)
			}
			switch {
			case outcome == "queued":
				queued = append(queued, name)
			case name == "ellis" && outcome == "no_match" && msg == "room is handled by job ellis/italy":
				skipped = true
			}
		}
		_ = rows.Close()
		if strings.Join(queued, ",") != strings.Join(tc.wantQueued, ",") || skipped != tc.wantSkipped {
			t.Fatalf("room %s: queued %v skipped %v", tc.room, queued, skipped)
		}
	}
	if rj, ok := svc.ReplyJob(ctx, wsID, "chat", "r1"); !ok || rj.Name != "ellis/italy" {
		t.Fatalf("ReplyJob r1 = %+v %v", rj, ok)
	}
	if _, ok := svc.ReplyJob(ctx, wsID, "chat", "r3"); ok {
		t.Fatal("a turned-off trigger must not claim r3")
	}
}

// TestReplyRoomIssues: a second job on a claimed room gets reply_room_taken
// on the job. The claimant itself and another room get none.
func TestReplyRoomIssues(t *testing.T) {
	svc, wsID := replyClaimFixture(t)
	ctx := context.Background()
	wsPath := filepath.Join(home.Base(), "ws")
	write := func(rooms ...string) {
		routingtest.Write(t, wsPath, "chat", routing.File{Mode: routing.ModeOff, Routes: []routing.Route{
			{Job: "ellis/italy", Gets: routing.GetsEveryMessage, Filter: job.TriggerYAML{Rooms: []string{"r1"}, Chat: job.ChatReply}},
			{Job: "ellis/second", Gets: routing.GetsEveryMessage, Filter: job.TriggerYAML{Rooms: rooms, Chat: job.ChatReply}},
		}})
	}
	write("r1", "r2")
	if err := os.MkdirAll(filepath.Join(wsPath, "agents/ellis/second"), 0o755); err != nil {
		t.Fatal(err)
	}
	rewriteMD(t, "agents/ellis/second/JOB.md", "---\nharness: fake\n---\n\nSecond.\n")
	w, err := svc.ws.Get(ctx, wsID)
	if err != nil {
		t.Fatal(err)
	}
	if err := svc.ws.RebuildIndex(ctx, w); err != nil {
		t.Fatal(err)
	}
	codes := func(name string) []job.Issue {
		_, issues := svc.JobRouteIssues(ctx, wsID, name)
		var out []job.Issue
		for _, is := range issues {
			if is.Code == job.CodeReplyRoomTaken {
				out = append(out, is)
			}
		}
		return out
	}
	got := codes("ellis/second")
	if len(got) != 1 || !strings.Contains(got[0].Message, "ellis/italy") {
		t.Fatalf("second job issues = %+v", got)
	}
	if got := codes("ellis/italy"); len(got) != 0 {
		t.Fatalf("claimant issues = %+v", got)
	}
	write("r9")
	if got := codes("ellis/second"); len(got) != 0 {
		t.Fatalf("free room issues = %+v", got)
	}
}

// replyClaimFixture is a workspace where agent ellis hears every room, its
// job italy replies in room r1, its job off has a turned-off reply trigger
// on room r3, and agent other hears room r1.
func replyClaimFixture(t *testing.T) (*Service, string) {
	t.Helper()
	_, svc := newInternalService(t)
	ctx := context.Background()
	wsPath := filepath.Join(home.Base(), "ws")
	files := map[string]string{
		"agents/ellis/AGENT.md":     "---\nharness: fake\n---\n\nEllis.\n",
		"agents/ellis/italy/JOB.md": "---\nharness: fake\n---\n\nItaly.\n",
		"agents/ellis/off/JOB.md":   "---\nharness: fake\n---\n\nOff.\n",
		"agents/other/AGENT.md":     "---\nharness: fake\n---\n\nOther.\n",
	}
	for rel, md := range files {
		p := filepath.Join(wsPath, rel)
		if err := os.MkdirAll(filepath.Dir(p), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(p, []byte(md), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	routingtest.Write(t, wsPath, "chat", routing.File{Mode: routing.ModeOff, Routes: []routing.Route{
		{Agent: "ellis", Gets: routing.GetsEveryMessage},
		{Job: "ellis/italy", Gets: routing.GetsEveryMessage, Filter: job.TriggerYAML{Rooms: []string{"r1"}, Chat: job.ChatReply}},
		{Job: "ellis/off", Gets: routing.GetsOff, Filter: job.TriggerYAML{Rooms: []string{"r3"}, Chat: job.ChatReply}},
		{Agent: "other", Gets: routing.GetsEveryMessage, Filter: job.TriggerYAML{Rooms: []string{"r1"}}},
	}})
	w, err := svc.ws.Add(ctx, wsPath, "claim-ws")
	if err != nil {
		t.Fatal(err)
	}
	if err := svc.ws.RebuildIndex(ctx, w); err != nil {
		t.Fatal(err)
	}
	if _, err := svc.Create(ctx, linesEntry("chat", chatEvents("sleep 30"))); err != nil {
		t.Fatal(err)
	}
	return svc, w.ID
}

// TestTriggerIndexSkipsArchived: an archived job, and each job of an archived
// agent, leave the trigger index.
func TestTriggerIndexSkipsArchived(t *testing.T) {
	svc, wsID := replyClaimFixture(t)
	ctx := context.Background()
	rebuild := func() {
		t.Helper()
		w, err := svc.ws.Get(ctx, wsID)
		if err != nil {
			t.Fatal(err)
		}
		if err := svc.ws.RebuildIndex(ctx, w); err != nil {
			t.Fatal(err)
		}
	}
	if got := strings.Join(triggerOwners(svc, "chat"), ","); got != "ellis,ellis/italy,ellis/off,other" {
		t.Fatalf("before: %s", got)
	}
	rewriteMD(t, "agents/ellis/italy/JOB.md", "---\nharness: fake\narchived_at: 2026-11-01T10:00:00Z\n---\n\nItaly.\n")
	rebuild()
	if got := strings.Join(triggerOwners(svc, "chat"), ","); got != "ellis,ellis/off,other" {
		t.Fatalf("job archived: %s", got)
	}
	rewriteMD(t, "agents/ellis/AGENT.md", "---\nharness: fake\narchived_at: 2026-11-01T10:00:00Z\n---\n\nEllis.\n")
	rebuild()
	if got := strings.Join(triggerOwners(svc, "chat"), ","); got != "other" {
		t.Fatalf("agent archived: %s", got)
	}
}

// TestReplyJobSkipsArchived: an archived job does not claim its room.
func TestReplyJobSkipsArchived(t *testing.T) {
	svc, wsID := replyClaimFixture(t)
	ctx := context.Background()
	if rj, ok := svc.ReplyJob(ctx, wsID, "chat", "r1"); !ok || rj.Name != "ellis/italy" {
		t.Fatalf("before: %+v %v", rj, ok)
	}
	rewriteMD(t, "agents/ellis/italy/JOB.md", "---\nharness: fake\narchived_at: 2026-11-01T10:00:00Z\n---\n\nItaly.\n")
	w, err := svc.ws.Get(ctx, wsID)
	if err != nil {
		t.Fatal(err)
	}
	if err := svc.ws.RebuildIndex(ctx, w); err != nil {
		t.Fatal(err)
	}
	if rj, ok := svc.ReplyJob(ctx, wsID, "chat", "r1"); ok {
		t.Fatalf("archived job claims r1: %+v", rj)
	}
}

func rewriteMD(t *testing.T, rel, md string) {
	t.Helper()
	if err := os.WriteFile(filepath.Join(home.Base(), "ws", rel), []byte(md), 0o644); err != nil {
		t.Fatal(err)
	}
}

func triggerOwners(svc *Service, event string) []string {
	var names []string
	for _, ct := range svc.triggerIndex(context.Background())[event] {
		names = append(names, ct.row.Name)
	}
	sort.Strings(names)
	return names
}

// TestTriggerIndexClaimsFileOrder: two jobs reply in one room. The first
// route in the file claims it, and a swap of the routes moves the claim.
func TestTriggerIndexClaimsFileOrder(t *testing.T) {
	svc, wsID := replyClaimFixture(t)
	ctx := context.Background()
	wsPath := filepath.Join(home.Base(), "ws")
	if err := os.MkdirAll(filepath.Join(wsPath, "agents/ellis/second"), 0o755); err != nil {
		t.Fatal(err)
	}
	rewriteMD(t, "agents/ellis/second/JOB.md", "---\nharness: fake\n---\n\nSecond.\n")
	w, err := svc.ws.Get(ctx, wsID)
	if err != nil {
		t.Fatal(err)
	}
	if err := svc.ws.RebuildIndex(ctx, w); err != nil {
		t.Fatal(err)
	}
	reply := job.TriggerYAML{Rooms: []string{"r1"}, Chat: job.ChatReply}
	italy := routing.Route{Job: "ellis/italy", Gets: routing.GetsEveryMessage, Filter: reply}
	second := routing.Route{Job: "ellis/second", Gets: routing.GetsEveryMessage, Filter: reply}
	for _, tc := range []struct {
		routes []routing.Route
		want   string
	}{
		{[]routing.Route{italy, second}, "ellis/italy"},
		{[]routing.Route{second, italy}, "ellis/second"},
	} {
		routingtest.Write(t, wsPath, "chat", routing.File{Routes: tc.routes})
		if rj, ok := svc.ReplyJob(ctx, wsID, "chat", "r1"); !ok || rj.Name != tc.want {
			t.Fatalf("claim = %+v %v, want %s", rj, ok, tc.want)
		}
	}
}

// TestTriggerFingerprintRoutes: a change of a routes file rebuilds the index.
func TestTriggerFingerprintRoutes(t *testing.T) {
	svc, wsID := replyClaimFixture(t)
	ctx := context.Background()
	wsPath := filepath.Join(home.Base(), "ws")
	before := svc.triggerIndex(ctx)
	if got := len(before["chat"]); got != 4 {
		t.Fatalf("routes = %d, want 4", got)
	}
	routingtest.Write(t, wsPath, "chat", routing.File{Routes: []routing.Route{{Agent: "ellis", Gets: routing.GetsEveryMessage}}})
	if got := len(svc.triggerIndex(ctx)["chat"]); got != 1 {
		t.Fatalf("routes after the edit = %d, want 1 (workspace %s)", got, wsID)
	}
}

// writeAgentFile writes agents/<name>/AGENT.md with no triggers.
func writeAgentFile(t *testing.T, wsPath, name string) {
	t.Helper()
	dir := filepath.Join(wsPath, "agents", name)
	if err := os.MkdirAll(dir, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dir, "AGENT.md"), []byte("---\nharness: fake\n---\n\nRun.\n"), 0o644); err != nil {
		t.Fatal(err)
	}
}

func TestEventRecordSummary(t *testing.T) {
	t.Parallel()
	long := strings.Repeat("é", eventSummaryMax+10)
	cases := []struct {
		name string
		rec  eventRecord
		want string
	}{
		{"first line", eventRecord{text: "\n  Hello   there\nsecond line", subject: "Subject"}, "Hello there"},
		{"subject", eventRecord{subject: "Weekly report", eventType: "mail.received"}, "Weekly report"},
		{"json text", eventRecord{text: `{"id":1,"type":"x"}`, eventType: "state.changed"}, "State changed"},
		{"type sender room", eventRecord{eventType: "work_item.created", sender: "Ana", roomName: "trebi"}, "Work item created from Ana in trebi"},
		{"nothing", eventRecord{}, "Event"},
		{"cut at a rune", eventRecord{text: long}, strings.Repeat("é", eventSummaryMax-1) + "…"},
	}
	for _, c := range cases {
		if got := c.rec.summary(); got != c.want {
			t.Errorf("%s: summary %q, want %q", c.name, got, c.want)
		}
	}
	raw := []byte(`{"id":"1","type":"message","sender":{"id":"u1","name":"Ana"},"room":{"id":"r","name":"Kids Music"}}`)
	if got := EventSummary(raw); got != "Message from Ana in Kids Music" {
		t.Errorf("EventSummary of a protocol event: %q", got)
	}
	if got := EventSummary([]byte(`{"anything":true}`)); got != "Event" {
		t.Errorf("EventSummary of other JSON: %q", got)
	}
}

// TestRecordEventStampsAudience proves the audience of a channel event with
// no room members: the sender of a direct chat, the room of a group, and the
// current audience for a self message.
func TestRecordEventStampsAudience(t *testing.T) {
	st, svc := newInternalService(t)
	aud := audience.New(st, nil, nil)
	svc.WithAudience(aud)
	ctx := t.Context()
	record := func(id, room, kind, sender string, self bool) string {
		t.Helper()
		ev := protocol.Event{ID: id, Type: "message", TS: "2026-12-01T10:00:00Z", Room: &protocol.Room{ID: room, Kind: kind},
			Sender: &protocol.Sender{ID: sender, Self: self}, Text: "hi"}
		rec := protocolRecord("whatsapp", "con_wa", ev, false)
		if _, err := svc.recordEvent(ctx, &rec, recordOpts{}); err != nil {
			t.Fatal(err)
		}
		var got string
		if err := st.DB().QueryRow(`SELECT audience_id FROM events WHERE id = ?`, rec.id).Scan(&got); err != nil {
			t.Fatal(err)
		}
		return got
	}
	members := func(id string) []audience.Member {
		t.Helper()
		a, err := aud.Get(ctx, "w", id)
		if err != nil {
			t.Fatal(err)
		}
		return a.Members
	}
	dm := record("m1", "22@lid", "dm", "22@lid", false)
	if got := members(dm); len(got) != 1 || got[0] != "con_wa:22@lid" {
		t.Fatalf("direct chat members %v", got)
	}
	if self := record("m2", "22@lid", "dm", "me@lid", true); self != dm {
		t.Fatalf("self message %s, want the current %s", self, dm)
	}
	group := record("m3", "g1@g.us", "group", "22@lid", false)
	if got := members(group); len(got) != 1 || got[0] != audience.RoomMember("con_wa", "g1@g.us") {
		t.Fatalf("group members %v", got)
	}
	if again := record("m4", "g1@g.us", "group", "11@lid", false); again != group {
		t.Fatalf("second group message %s, want %s", again, group)
	}
	// A self message first, then the person: the person replaces the room member.
	first := record("m5", "33@lid", "dm", "me@lid", true)
	if got := members(first); got[0] != audience.RoomMember("con_wa", "33@lid") {
		t.Fatalf("first self message %v", got)
	}
	if got := members(record("m6", "33@lid", "dm", "33@lid", false)); got[0] != "con_wa:33@lid" {
		t.Fatalf("person after a self message %v", got)
	}
	var noRoom string
	rec := protocolRecord("whatsapp", "con_wa", protocol.Event{ID: "m7", Type: "status"}, false)
	if _, err := svc.recordEvent(ctx, &rec, recordOpts{}); err != nil {
		t.Fatal(err)
	}
	if err := st.DB().QueryRow(`SELECT audience_id FROM events WHERE id = ?`, rec.id).Scan(&noRoom); err != nil || noRoom != "" {
		t.Fatalf("event with no room: %q (err %v)", noRoom, err)
	}
}

// TestRecordEventMembers proves that the room members of an event set its
// audience, and that a changed set gives a new id.
func TestRecordEventMembers(t *testing.T) {
	st, svc := newInternalService(t)
	aud := audience.New(st, nil, nil)
	svc.WithAudience(aud)
	first := recordMembers(t, svc, "m1", "g1@g.us", "22@s.whatsapp.net", "11@s.whatsapp.net")
	a, err := aud.Get(t.Context(), "w", first)
	if err != nil {
		t.Fatal(err)
	}
	if want := []audience.Member{"con_wa:11@s.whatsapp.net", "con_wa:22@s.whatsapp.net"}; !slices.Equal(a.Members, want) {
		t.Fatalf("members %v, want %v", a.Members, want)
	}
	if again := recordMembers(t, svc, "m2", "g1@g.us", "11@s.whatsapp.net", "22@s.whatsapp.net"); again != first {
		t.Fatalf("same set: %s, want %s", again, first)
	}
	next := recordMembers(t, svc, "m3", "g1@g.us", "11@s.whatsapp.net", "22@s.whatsapp.net", "33@s.whatsapp.net")
	if next == first || next == audience.Legacy {
		t.Fatalf("changed set: %s, first %s", next, first)
	}
}

// TestRecordEventFillsLegacyOnce proves that the first event with members
// stamps the legacy rows of its room one time, and that the rows of another
// room stay legacy.
func TestRecordEventFillsLegacyOnce(t *testing.T) {
	st, svc := newInternalService(t)
	svc.WithAudience(audience.New(st, nil, nil))
	for _, q := range []string{
		`INSERT INTO conversations (id, workspace_id, key, created_at, updated_at, audience_id) VALUES ('c1','w','k1','t','t','legacy'), ('c2','w','k2','t','t','legacy')`,
		`INSERT INTO conversation_channels (id, conversation_id, connector, instance, room, created_at) VALUES
			('h1','c1','whatsapp','con_wa','g1@g.us','t'), ('h2','c2','whatsapp','con_wa','g2@g.us','t')`,
		`INSERT INTO conversation_messages (id, conversation_id, role, text, created_at, audience_id) VALUES ('cm1','c1','user','x','t','legacy'), ('cm2','c2','user','y','t','legacy')`,
		`INSERT INTO events (id, connector, instance, received_at, trace_id, room, audience_id) VALUES
			('e1','whatsapp','con_wa','t','t','g1@g.us','legacy'), ('e2','whatsapp','con_wa','t','t','g2@g.us','legacy')`,
	} {
		if _, err := st.DB().Exec(q); err != nil {
			t.Fatal(err)
		}
	}
	audienceOf := func(table, id string) string {
		t.Helper()
		var got string
		if err := st.DB().QueryRow(`SELECT audience_id FROM `+table+` WHERE id = ?`, id).Scan(&got); err != nil {
			t.Fatal(err)
		}
		return got
	}
	first := recordMembers(t, svc, "m1", "g1@g.us", "11@s.whatsapp.net", "22@s.whatsapp.net")
	for _, r := range [][2]string{{"events", "e1"}, {"conversations", "c1"}, {"conversation_messages", "cm1"}} {
		if got := audienceOf(r[0], r[1]); got != first {
			t.Fatalf("%s %s: %s, want %s", r[0], r[1], got, first)
		}
	}
	next := recordMembers(t, svc, "m2", "g1@g.us", "11@s.whatsapp.net")
	if next == first {
		t.Fatal("a changed set must give a new id")
	}
	if got := audienceOf("events", "e1"); got != first {
		t.Fatalf("second fill changed e1 to %s", got)
	}
	// A restart forgets the memo; the fill marker in the store still holds.
	svc.filled.Clear()
	recordMembers(t, svc, "m3", "g1@g.us", "22@s.whatsapp.net")
	if got := audienceOf("events", "e1"); got != first {
		t.Fatalf("fill after a restart changed e1 to %s", got)
	}
	var fills int
	if err := st.DB().QueryRow(`SELECT count(*) FROM audience_fills WHERE instance = 'con_wa' AND room = 'g1@g.us'`).Scan(&fills); err != nil || fills != 1 {
		t.Fatalf("fills %d (err %v), want 1", fills, err)
	}
	for _, r := range [][2]string{{"events", "e2"}, {"conversations", "c2"}, {"conversation_messages", "cm2"}} {
		if got := audienceOf(r[0], r[1]); got != audience.Legacy {
			t.Fatalf("other group %s %s: %s, want legacy", r[0], r[1], got)
		}
	}
}

// recordMembers records a group message with the room members and returns
// the audience id of its row.
func recordMembers(t *testing.T, svc *Service, id, room string, members ...string) string {
	t.Helper()
	ev := protocol.Event{ID: id, Type: "message", TS: "2026-12-10T10:00:00Z",
		Room: &protocol.Room{ID: room, Kind: protocol.RoomGroup, Members: members}, Sender: &protocol.Sender{ID: "11@s.whatsapp.net"}, Text: "hi"}
	rec := protocolRecord("whatsapp", "con_wa", ev, false)
	if _, err := svc.recordEvent(t.Context(), &rec, recordOpts{}); err != nil {
		t.Fatal(err)
	}
	var got string
	if err := svc.st.DB().QueryRow(`SELECT audience_id FROM events WHERE id = ?`, rec.id).Scan(&got); err != nil {
		t.Fatal(err)
	}
	return got
}

// TestSelfEventJournal proves that an own message in a room with a
// conversation gives one journal row, and that a room with no conversation
// and a duplicate event give none.
func TestSelfEventJournal(t *testing.T) {
	st, svc := newInternalService(t)
	svc.WithJournal(journal.New(st))
	for _, q := range []string{
		`INSERT INTO conversations (id, workspace_id, key, created_at, updated_at, audience_id) VALUES ('c1','ws_1','k1','t','t','')`,
		`INSERT INTO channel_pointers (workspace_id, connector, instance, room, conversation_id, updated_at) VALUES ('ws_1','whatsapp','con_wa','22@lid','c1','t')`,
	} {
		if _, err := st.DB().Exec(q); err != nil {
			t.Fatal(err)
		}
	}
	record := func(id, room, text string) {
		t.Helper()
		ev := protocol.Event{ID: id, Type: "message", TS: "2026-12-10T10:00:00Z", Room: &protocol.Room{ID: room, Kind: "dm"},
			Sender: &protocol.Sender{ID: "me@lid", Self: true}, Text: text}
		rec := protocolRecord("whatsapp", "con_wa", ev, false)
		if _, err := svc.recordEvent(t.Context(), &rec, recordOpts{}); err != nil {
			t.Fatal(err)
		}
	}
	record("m1", "22@lid", "On my way.")
	record("m1", "22@lid", "On my way.")
	record("m2", "99@lid", "No conversation here.")
	rows, err := st.DB().Query(`SELECT dir, owner_id, conversation_id, room, ref, text FROM journal`)
	if err != nil {
		t.Fatal(err)
	}
	defer rows.Close()
	var got []string
	for rows.Next() {
		var dir, owner, conv, room, ref, text string
		if err := rows.Scan(&dir, &owner, &conv, &room, &ref, &text); err != nil {
			t.Fatal(err)
		}
		got = append(got, strings.Join([]string{dir, owner, conv, room, ref, text}, "|"))
	}
	if want := []string{"out|ws_1|c1|22@lid|m1|On my way."}; !slices.Equal(got, want) {
		t.Fatalf("rows = %q, want %q", got, want)
	}
}

// TestRecordEventLinksReply proves that a quoted reply of a person marks the
// question of the quoted message, and that a reaction and an own message do
// not.
func TestRecordEventLinksReply(t *testing.T) {
	st, svc := newInternalService(t)
	jr := journal.New(st)
	qs := questions.New(st, jr, nil)
	svc.WithQuestions(qs)
	if _, err := st.DB().Exec(`INSERT INTO job_index (id, workspace_id, name, path, updated_at) VALUES ('jb_tp', 'ws_1', 'tp', 'p', 't')`); err != nil {
		t.Fatal(err)
	}
	ctx := t.Context()
	ask := func(msg string) string {
		t.Helper()
		q, err := qs.Ask(ctx, questions.AskInput{WorkspaceID: "ws_1", OwnerID: "jb_tp", Place: audience.Place{Instance: "con_wa", Room: "g1@g.us"},
			Subject: msg, Text: "What was it for?", MessageID: msg})
		if err != nil {
			t.Fatal(err)
		}
		return q.ID
	}
	record := func(id, typ, replyTo string, self bool) eventRecord {
		t.Helper()
		ev := protocol.Event{ID: id, Type: typ, TS: "2026-12-10T10:00:00Z", Room: &protocol.Room{ID: "g1@g.us", Kind: "group"},
			Sender: &protocol.Sender{ID: "22@lid", Self: self}, Text: "a Kindle book", ReplyTo: replyTo}
		rec := protocolRecord("whatsapp", "con_wa", ev, false)
		if _, err := svc.recordEvent(ctx, &rec, recordOpts{}); err != nil {
			t.Fatal(err)
		}
		return rec
	}
	reacted, own, quoted := ask("q-react"), ask("q-own"), ask("q-quote")
	record("r1", "reaction", "q-react", false)
	record("r2", "message", "q-own", true)
	rec := record("r3", "message", "q-quote", false)
	for id, want := range map[string]bool{reacted: false, own: false, quoted: true} {
		q, err := qs.Get(ctx, id, journal.ReadScope{})
		if err != nil {
			t.Fatal(err)
		}
		if got := q.RepliedAt != nil; got != want || q.Status != questions.StatusOpen {
			t.Fatalf("%s replied %v, want %v (%+v)", q.Subject, got, want, q)
		}
		at, _ := time.Parse(time.RFC3339Nano, rec.receivedAt)
		if want && (q.ReplyEventID != rec.id || !q.RepliedAt.Equal(at)) {
			t.Fatalf("reply = %s at %v, want %s at %s", q.ReplyEventID, q.RepliedAt, rec.id, rec.receivedAt)
		}
	}
}
