package api_test

import (
	"bytes"
	"cmp"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"os"
	"slices"
	"strings"
	"testing"

	"github.com/trebi-ai/trebi/internal/connectors/protocol"
	"github.com/trebi-ai/trebi/internal/tools"
)

// TestMessageReactionRoutes: a reaction of a person in Trebi goes to the chat,
// to the channel of the message, and to the agent of the chat.
func TestMessageReactionRoutes(t *testing.T) {
	f := newSendFixtureWith(t, []string{"history", "rooms.list", "reactions", "reactions.remove"}, nil)
	_, conn := f.e.do(t, http.MethodGet, "/v1/connectors/chat", nil)
	inst, _ := conn["id"].(string)
	code, plain := f.e.do(t, http.MethodPost, "/v1/connectors", map[string]any{"type": "plain", "slug": "plain", "from": "inline", "manifest": map[string]any{
		"schema": "trebi-connector/1", "name": "plain", "title": "plain", "description": "No reactions", "version": "1.0.0",
		"events":  map[string]any{"command": "sleep 60", "protocol": "trebi-connector/1", "types": []map[string]any{{"type": "message"}}},
		"channel": map[string]any{},
	}})
	plainID, _ := plain["id"].(string)
	if code != http.StatusCreated || plainID == "" {
		t.Fatalf("connector %d %v", code, plain)
	}
	if code, m := f.e.do(t, http.MethodPatch, "/v1/workspaces/"+f.ws, map[string]any{"people": append(adminPeople("ops@example.com"),
		map[string]any{"name": "Leo", "ids": []string{"leo@x.io"}})}); code != http.StatusOK {
		t.Fatalf("people %d %v", code, m)
	}
	thread := func(operator string) string {
		t.Helper()
		body := map[string]any{"workspace": f.ws, "origin_channel": "ui", "operator": operator}
		code, c := f.e.do(t, http.MethodPost, "/v1/conversations", body)
		id, _ := c["id"].(string)
		if code != http.StatusCreated {
			t.Fatalf("conversation %d %v", code, c)
		}
		if code, m := f.e.do(t, http.MethodPatch, "/v1/conversations/"+id, map[string]any{"people": map[string]any{"add": []string{"Leo"}}}); code != http.StatusOK {
			t.Fatalf("share %d %v", code, m)
		}
		return id
	}
	agent, assistant := thread("asker"), thread("")
	execAll(t, f.e.st,
		`INSERT INTO events (id, connector, instance, received_at, raw_json, trace_id, room, source_id) VALUES ('evt-1','chat','`+inst+`','t','{}','tr','r1','src-1')`,
		`INSERT INTO conversation_messages (id, conversation_id, role, connector, instance, room, text, idempotency_key, created_at) VALUES
			('heard','`+agent+`','user','chat','`+inst+`','r1','ship it','evt-1','t'),
			('off','`+agent+`','assistant','','','','x',NULL,'t'),
			('quiet','`+agent+`','assistant','','','','x',NULL,'t'),
			('app','`+agent+`','assistant','','','','done',NULL,'t'),
			('help','`+assistant+`','assistant','','','','hi',NULL,'t')`,
		`INSERT INTO conversation_message_refs (instance, source_id, message_id, room, thread) VALUES
			('con_gone','s','off','r1',''), ('`+plainID+`','s','quiet','r1','')`,
	)
	var seen int
	// calls is the reaction calls that the adapter got since the last step.
	calls := func() []string {
		t.Helper()
		raw, err := os.ReadFile(f.record)
		if err != nil {
			t.Fatal(err)
		}
		var all []string
		for line := range bytes.Lines(raw) {
			var m protocol.Message
			if json.Unmarshal(line, &m) == nil && strings.HasPrefix(m.Method, "reactions/") {
				var p protocol.ReactionParams
				_ = json.Unmarshal(m.Params, &p)
				all = append(all, strings.TrimPrefix(m.Method, "reactions/")+" "+p.MessageID+" "+p.Emoji)
			}
		}
		out := all[seen:]
		seen = len(all)
		return out
	}
	queued := func() (n int) {
		t.Helper()
		if err := f.e.st.DB().QueryRow(`SELECT COUNT(*) FROM event_queue WHERE connector='conversation'`).Scan(&n); err != nil {
			t.Fatal(err)
		}
		return n
	}
	// call sends one reaction. No emoji removes it.
	call := func(actor *tools.Actor, conv, msg, emoji string) (int, map[string]any) {
		t.Helper()
		method, body := http.MethodDelete, ""
		if emoji != "" {
			method, body = http.MethodPut, `{"emoji":"`+emoji+`"}`
		}
		req := httptest.NewRequest(method, f.e.base+"/v1/conversations/"+conv+"/messages/"+msg+"/reaction", strings.NewReader(body))
		if actor != nil {
			req = req.WithContext(tools.WithActor(req.Context(), *actor))
		}
		rec := httptest.NewRecorder()
		f.e.api.Root().ServeHTTP(rec, req)
		var m map[string]any
		_ = json.Unmarshal(rec.Body.Bytes(), &m)
		return rec.Code, m
	}
	helper := &tools.Actor{Kind: "assistant", WorkspaceID: f.ws}
	for _, tc := range []struct {
		name      string
		actor     *tools.Actor
		conv, msg string
		emoji     string
		code      int
		channel   string
		calls     []string
		queued    int
		mine      string
	}{
		{name: "a person reacts", msg: "heard", emoji: "👍", code: 200, channel: "sent", calls: []string{"add src-1 👍"}, queued: 1, mine: "👍"},
		{name: "the same emoji", msg: "heard", emoji: "👍", code: 200, channel: "sent", mine: "👍"},
		{name: "another emoji", msg: "heard", emoji: "❤️", code: 200, channel: "sent", calls: []string{"remove src-1 👍", "add src-1 ❤️"}, queued: 1, mine: "❤️"},
		{name: "a removal", msg: "heard", code: 200, channel: "sent", calls: []string{"remove src-1 ❤️"}},
		{name: "no channel", msg: "app", emoji: "👍", code: 200, queued: 1, mine: "👍"},
		{name: "a channel that cannot react", msg: "quiet", emoji: "👍", code: 200, channel: "unsupported", queued: 1, mine: "👍"},
		{name: "a channel that is off", msg: "off", emoji: "👍", code: 200, channel: "failed", queued: 1, mine: "👍"},
		{name: "the assistant", actor: helper, msg: "heard", emoji: "✅", code: 200, channel: "sent", calls: []string{"add src-1 ✅"}, mine: "✅"},
		{name: "a member", actor: phoneOf("Leo"), msg: "heard", emoji: "😂", code: 200, queued: 1, mine: "😂"},
		{name: "a member and the assistant chat", actor: phoneOf("Leo"), conv: assistant, msg: "help", emoji: "👍", code: 200, mine: "👍"},
		{name: "a person outside the chat", actor: phoneOf("Eve"), msg: "heard", emoji: "👍", code: 404},
		{name: "a message of another chat", conv: assistant, msg: "heard", emoji: "👍", code: 404},
		{name: "a word", msg: "heard", emoji: "yes", code: 400},
	} {
		before := queued()
		code, body := call(tc.actor, cmp.Or(tc.conv, agent), tc.msg, tc.emoji)
		got := calls()
		message, _ := body["message"].(map[string]any)
		reactions, _ := message["reactions"].([]any)
		mine := ""
		for _, v := range reactions {
			if r, _ := v.(map[string]any); r["mine"] == true {
				mine, _ = r["emoji"].(string)
			}
		}
		channel, _ := body["channel"].(string)
		if code != tc.code || channel != tc.channel || !slices.Equal(got, tc.calls) || queued()-before != tc.queued || mine != tc.mine {
			t.Errorf("%s: %d %v; calls %v, queued %d", tc.name, code, body, got, queued()-before)
		}
	}
	for _, kind := range []string{"agent", "job"} {
		tok := f.runToken(t, "run-"+kind, kind, "asker")
		path := f.e.base + "/v1/conversations/" + agent + "/messages/heard/reaction"
		if code, body := doScoped(t, http.MethodPut, path, tok, map[string]any{"emoji": "👍"}); code != http.StatusForbidden {
			t.Errorf("a %s run: %d %v", kind, code, body)
		}
	}
	code, list := f.e.do(t, http.MethodGet, "/v1/conversations/"+agent+"/messages", nil)
	if raw, _ := json.Marshal(list); code != http.StatusOK || !strings.Contains(string(raw), `"emoji":"✅","mine":true`) {
		t.Errorf("messages %d %s", code, raw)
	}
}
