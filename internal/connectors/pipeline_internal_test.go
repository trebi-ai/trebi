package connectors

import (
	"context"
	"database/sql"
	"os"
	"path/filepath"
	"slices"
	"sort"
	"strings"
	"testing"

	"github.com/trebi-ai/trebi/internal/audience"
	"github.com/trebi-ai/trebi/internal/connectors/manifest"
	"github.com/trebi-ai/trebi/internal/connectors/protocol"
	"github.com/trebi-ai/trebi/internal/home"
	"github.com/trebi-ai/trebi/internal/job"
	"github.com/trebi-ai/trebi/internal/routing"
	"github.com/trebi-ai/trebi/internal/routing/routingtest"
)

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
