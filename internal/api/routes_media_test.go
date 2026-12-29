package api_test

import (
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/trebi-ai/trebi/internal/audience"
	"github.com/trebi-ai/trebi/internal/home"
	"github.com/trebi-ai/trebi/internal/runs"
	"github.com/trebi-ai/trebi/internal/tools"
	"github.com/trebi-ai/trebi/internal/uploads"
	"github.com/trebi-ai/trebi/internal/workspaces"
)

// TestConversationMediaRoute: only a caller that can read a channel message
// gets its files.
func TestConversationMediaRoute(t *testing.T) {
	r := startViewRig(t)
	ctx := t.Context()
	aud := audience.New(r.st, workspaces.New(r.st), func(s string) string { return s })
	stamp := func(room, member string) string {
		id, err := aud.Stamp(ctx, audience.Place{Instance: "chat", Room: room}, []audience.Member{audience.Member("chat:" + member)})
		if err != nil {
			t.Fatal(err)
		}
		return id
	}
	chat, elsewhere := stamp("r1", "ana"), stamp("r2", "leo")
	conv := r.thread(t)
	now := time.Now().UTC().Format(time.RFC3339Nano)
	for _, q := range []struct {
		query string
		args  []any
	}{
		{`INSERT INTO events (id, connector, instance, received_at, summary, raw_json, trace_id, room, sender) VALUES (?,?,?,?,?,?,?,?,?)`,
			[]any{"evt-media", "chat", "chat", now, "", "{}", "tr", "r1", "Ana"}},
		{`INSERT INTO conversation_messages (id, conversation_id, role, connector, instance, room, text, idempotency_key, created_at, audience_id)
			VALUES (?,?,?,?,?,?,?,?,?,?)`, []any{"msg-media", conv, "user", "chat", "chat", "r1", "call me", "evt-media", now, chat}},
		{`UPDATE conversations SET audience_id=? WHERE id=?`, []any{chat, conv}},
	} {
		if _, err := r.st.DB().ExecContext(ctx, q.query, q.args...); err != nil {
			t.Fatal(err)
		}
	}
	src := filepath.Join(t.TempDir(), "v.m4a")
	if err := os.WriteFile(src, []byte("voice bytes"), 0o600); err != nil {
		t.Fatal(err)
	}
	media, err := uploads.NewStore(r.st, home.UploadsDir(), 0).PutMedia(ctx, r.ws, "evt-media",
		[]uploads.MediaFile{{Name: "v.m4a", Mime: "audio/mp4", Path: src}, {Name: "x.xml", Mime: "audio/x+xml", Path: src}})
	if err != nil {
		t.Fatal(err)
	}
	path := "/v1/conversations/" + conv + "/messages/msg-media/media/" + media[0].ID

	code, list := r.call(t, nil, http.MethodGet, "/v1/conversations/"+conv+"/messages", nil)
	msgs, _ := list["messages"].([]any)
	if code != http.StatusOK || len(msgs) != 1 {
		t.Fatalf("messages %d %v", code, list)
	}
	msg, _ := msgs[0].(map[string]any)
	if items, _ := msg["media"].([]any); msg["sender"] != "Ana" || len(items) != 2 {
		t.Fatalf("message %v", msg)
	}

	req, err := http.NewRequestWithContext(ctx, http.MethodGet, r.base+path, nil)
	if err != nil {
		t.Fatal(err)
	}
	req.Header.Set("Range", "bytes=6-")
	res, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	defer res.Body.Close()
	body, _ := io.ReadAll(res.Body)
	if res.StatusCode != http.StatusPartialContent || string(body) != "bytes" || res.Header.Get("Content-Type") != "audio/mp4" ||
		res.Header.Get("X-Content-Type-Options") != "nosniff" || res.Header.Get("Content-Disposition") != "" {
		t.Fatalf("range %d %q %v", res.StatusCode, body, res.Header)
	}
	xml, err := http.Get(r.base + strings.TrimSuffix(path, media[0].ID) + media[1].ID)
	if err != nil {
		t.Fatal(err)
	}
	defer xml.Body.Close()
	if h := xml.Header; h.Get("Content-Disposition") != "attachment; filename=x.xml" || h.Get("Content-Security-Policy") != "sandbox" {
		t.Fatalf("the sender picks the type: %v", h)
	}

	// get gives the status for an actor.
	get := func(actor *tools.Actor, path string) int {
		rec := httptest.NewRecorder()
		req := httptest.NewRequest(http.MethodGet, r.base+path, nil)
		r.Root().ServeHTTP(rec, req.WithContext(tools.WithActor(req.Context(), *actor)))
		return rec.Code
	}
	runOf := func(viewer string) *tools.Actor {
		run, err := r.Runs().Create(ctx, runs.CreateOpts{WorkspaceID: r.ws, JobID: r.ops, JobName: "ops", Kind: runs.KindAgent,
			Harness: "fake", ViewerID: viewer})
		if err != nil {
			t.Fatal(err)
		}
		return &tools.Actor{Kind: "job", RunID: run.ID, WorkspaceID: r.ws}
	}
	if code := get(phoneOf("Emma"), path); code != http.StatusNotFound {
		t.Errorf("another person: %d", code)
	}
	if code, m := r.call(t, nil, http.MethodPatch, "/v1/conversations/"+conv, map[string]any{"people": map[string]any{"add": []string{"Emma"}}}); code != http.StatusOK {
		t.Fatalf("share %d %v", code, m)
	}
	for _, tc := range []struct {
		name  string
		actor *tools.Actor
		path  string
		want  int
	}{
		{"a person of the shared chat", phoneOf("Emma"), path, http.StatusOK},
		{"a run of the same audience", runOf(chat), path, http.StatusOK},
		{"a run with another audience", runOf(elsewhere), path, http.StatusNotFound},
		{"another message", phoneOf("Emma"), "/v1/conversations/" + conv + "/messages/other/media/" + media[0].ID, http.StatusNotFound},
		{"the upload route", phoneOf("Emma"), "/v1/workspaces/" + r.ws + "/uploads/" + media[0].ID, http.StatusNotFound},
	} {
		if code := get(tc.actor, tc.path); code != tc.want {
			t.Errorf("%s: %d, want %d", tc.name, code, tc.want)
		}
	}
}
