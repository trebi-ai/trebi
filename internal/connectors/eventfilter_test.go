package connectors

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"testing"

	"github.com/trebi-ai/trebi/internal/connectors/manifest"
	"github.com/trebi-ai/trebi/internal/home"
	"github.com/trebi-ai/trebi/internal/routing"
	"github.com/trebi-ai/trebi/internal/routing/routingtest"
)

func TestEventFilterKeeps(t *testing.T) {
	t.Parallel()
	declared := []string{"a", "b", "reaction"}
	some := &EventFilter{Mode: ReceiveSome, Types: []string{"a"}}
	cases := []struct {
		name string
		f    *EventFilter
		typ  string
		want bool
	}{
		{"nil keeps all", nil, "x", true},
		{"all", &EventFilter{Mode: ReceiveAll}, "b", true},
		{"none", &EventFilter{Mode: ReceiveNone}, "a", false},
		{"some kept", some, "a", true},
		{"some skipped", some, "b", false},
		{"some other off", some, "x", false},
		{"some empty type off", some, "", false},
		{"some other on", &EventFilter{Mode: ReceiveSome, Other: true}, "x", true},
		{"other does not keep a declared type", &EventFilter{Mode: ReceiveSome, Other: true}, "b", false},
		{"a removed reaction follows the reaction", &EventFilter{Mode: ReceiveSome, Types: []string{"reaction"}}, "reaction.removed", true},
		{"a removed reaction has no own choice", &EventFilter{Mode: ReceiveSome, Types: []string{"a"}}, "reaction.removed", false},
	}
	for _, tc := range cases {
		if got := tc.f.Keeps(tc.typ, declared); got != tc.want {
			t.Errorf("%s: Keeps(%q) = %v", tc.name, tc.typ, got)
		}
	}
}

// TestReceivePipeline proves that a skipped type is not stored, starts no
// job, moves the cursor, and is counted; and that a change back to all keeps
// the process and does not replay the skipped event.
func TestReceivePipeline(t *testing.T) {
	st, svc := newInternalService(t)
	ctx := context.Background()
	wsPath := filepath.Join(home.Base(), "ws")
	writeAgentFile(t, wsPath, "chat-job")
	routingtest.Write(t, wsPath, "chat", routing.File{Mode: routing.ModeOff, Routes: []routing.Route{
		{Agent: "chat-job", Gets: routing.GetsEveryMessage},
	}})
	w, err := svc.ws.Add(ctx, wsPath, "chat-ws")
	if err != nil {
		t.Fatal(err)
	}
	if err := svc.ws.RebuildIndex(ctx, w); err != nil {
		t.Fatal(err)
	}
	file := filepath.Join(home.Base(), "events.jsonl")
	c := typedChat(t, file)
	c.Receive = &EventFilter{Mode: ReceiveSome, Types: []string{"message"}}
	created, err := svc.Create(ctx, c)
	if err != nil {
		t.Fatal(err)
	}
	if err := svc.Start(ctx, "chat"); err != nil {
		t.Fatal(err)
	}
	count := func(q string, args ...any) int {
		t.Helper()
		var n int
		if err := st.DB().QueryRow(q, args...).Scan(&n); err != nil {
			t.Fatal(err)
		}
		return n
	}
	cursor := func() string {
		pos, _ := NewFolder(created.ID).Cursor()
		return pos.LastEventID
	}
	appendLines(t, file, `{"id":"m1","kind":"message","channel":{"id":"c1"}}`, `{"id":"t1","kind":"typing","channel":{"id":"c1"}}`)
	skippedTyping := func() int {
		var n int
		err := st.DB().QueryRow(`SELECT skipped FROM connection_event_counts WHERE instance=? AND type='typing'`, created.ID).Scan(&n)
		if err != nil && !errors.Is(err, sql.ErrNoRows) {
			t.Fatal(err)
		}
		return n
	}
	waitFor(t, func() bool { return cursor() == "t1" && skippedTyping() == 1 }, "the skipped event was not counted")
	if n := count(`SELECT COUNT(*) FROM events WHERE source_id='m1'`); n != 1 {
		t.Fatalf("kept rows = %d", n)
	}
	if n := count(`SELECT COUNT(*) FROM events WHERE source_id='t1'`); n != 0 {
		t.Fatalf("skipped rows = %d", n)
	}
	if n := count(`SELECT COUNT(*) FROM event_queue`); n != 1 {
		t.Fatalf("queue rows = %d, want 1", n)
	}
	if n := count(`SELECT COUNT(*) FROM channel_threads WHERE instance=?`, created.ID); n != 1 {
		t.Fatalf("thread rows = %d", n)
	}
	if n := count(`SELECT skipped FROM connection_event_counts WHERE instance=? AND type='typing'`, created.ID); n != 1 {
		t.Fatalf("typing skipped = %d", n)
	}
	if n := count(`SELECT kept FROM connection_event_counts WHERE instance=? AND type='message'`, created.ID); n != 1 {
		t.Fatalf("message kept = %d", n)
	}
	pid := svc.procByName(created.ID).snapshot().pid

	if _, err := svc.Patch(ctx, "chat", ConnectionPatch{Receive: json.RawMessage(`{"mode":"all"}`)}); err != nil {
		t.Fatal(err)
	}
	if got, _ := svc.Lookup("chat"); got.Receive != nil {
		t.Fatalf("receive = %+v, want nil for all", got.Receive)
	}
	appendLines(t, file, `{"id":"t2","kind":"typing","channel":{"id":"c1"}}`)
	waitFor(t, func() bool { return count(`SELECT COUNT(*) FROM events WHERE source_id='t2'`) == 1 }, "t2 not stored")
	if n := count(`SELECT COUNT(*) FROM events WHERE source_id='t1'`); n != 0 {
		t.Fatal("the skipped event came back")
	}
	if got := svc.procByName(created.ID).snapshot().pid; got != pid {
		t.Fatalf("pid %d -> %d: the receive change restarted the process", pid, got)
	}
}

// typedChat is a lines connection that declares the types message and
// typing, and reads its events from a file.
func typedChat(t *testing.T, file string) Connection {
	t.Helper()
	if err := os.WriteFile(file, nil, 0o600); err != nil {
		t.Fatal(err)
	}
	ev := chatEvents("tail -n +1 -f " + file)
	ev.Types = []manifest.EventType{{Type: "message", Description: "A message"}, {Type: "typing", Description: "Someone types"}}
	return linesEntry("chat", ev)
}

func appendLines(t *testing.T, file string, lines ...string) {
	t.Helper()
	f, err := os.OpenFile(file, os.O_APPEND|os.O_WRONLY, 0o600)
	if err != nil {
		t.Fatal(err)
	}
	defer f.Close()
	for _, l := range lines {
		if _, err := f.WriteString(l + "\n"); err != nil {
			t.Fatal(err)
		}
	}
}
