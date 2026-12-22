package api_test

import (
	"context"
	"net/http"
	"testing"

	"github.com/trebi-ai/trebi/internal/apps"
	"github.com/trebi-ai/trebi/internal/assistant"
	"github.com/trebi-ai/trebi/internal/conversations"
	"github.com/trebi-ai/trebi/internal/runs"
	"github.com/trebi-ai/trebi/internal/tools"
)

const chatAppManifest = `{"schema":"trebi-app/1","kind":"app","title":"Talk","entry":"index.html",
  "capabilities":{"chat":{"tools":"read","options":[{"harness":"claude"}]}}}`

func TestAppChatGate(t *testing.T) {
	r := startAppRig(t)
	r.srv.BindAppChats(apps.NewChats(r.st, r.apps, r.appr, conversations.New(r.st), nil, nil, nil, apps.ChatOptions{}))
	talk := r.save(t, "talk", appFiles(chatAppManifest, false), nil)
	other := r.save(t, "other", appFiles(chatAppManifest, false), nil)
	const token = "app-token-0000000000000000"
	conv := appChatSession(t, r, conversations.ChannelApp, "app:"+talk+":owner:cth_1", token)
	list := map[string]any{"jsonrpc": "2.0", "id": 1, "method": "tools/list"}
	call := func(method, path, token string, body any) int {
		t.Helper()
		code, _, _ := doJSONHeaders(t, method, r.base+path, body, map[string]string{
			tools.HeaderRunToken: token, "Content-Type": "application/json", "Accept": "application/json, text/event-stream"})
		return code
	}
	for _, c := range []struct {
		method, path string
		want         int
	}{
		{http.MethodPost, "/v1/apps/" + talk + "/mcp", http.StatusOK},
		{http.MethodPost, "/v1/apps/" + other + "/mcp", http.StatusForbidden},
		{http.MethodPost, "/mcp", http.StatusForbidden},
		{http.MethodGet, "/v1/apps", http.StatusForbidden},
		{http.MethodPost, "/v1/artifacts", http.StatusForbidden},
		{http.MethodGet, "/v1/conversations/" + conv, http.StatusForbidden},
	} {
		if got := call(c.method, c.path, token, list); got != c.want {
			t.Errorf("%s %s: %d, want %d", c.method, c.path, got, c.want)
		}
	}
	if got := call(http.MethodPost, "/v1/apps/"+talk+"/mcp", "", list); got != http.StatusForbidden {
		t.Errorf("a person: %d", got)
	}

	// A run does not start a run in a chat of an app, because the new run gets its recap. A person can.
	start := map[string]any{"workspace": r.wsID, "job": "ops", "kind": "agent", "conversation_id": conv, "dry_run": true}
	for token, want := range map[string]int{
		r.run(t, "ops", "agent", "agent-starter"): http.StatusNotFound,
		"": http.StatusOK,
	} {
		if got := call(http.MethodPost, "/v1/runs", token, start); got != want {
			t.Errorf("start a run with the token %q: %d, want %d", token, got, want)
		}
	}

	// A run does not reach a chat of an app through the conversation routes.
	for _, run := range []string{r.run(t, "ops", "job", "nightly-job"), r.run(t, "ops", "agent", "some-agent")} {
		base := "/v1/conversations/" + conv
		for _, c := range []struct{ method, path string }{
			{http.MethodPost, base + "/messages"},
			{http.MethodPatch, base},
			{http.MethodDelete, base},
			{http.MethodPost, base + "/permissions/p1"},
			{http.MethodGet, base + "/events"},
		} {
			if got := call(c.method, c.path, run, map[string]any{"text": "hi", "title": "x", "decision": "allow_once"}); got != http.StatusNotFound {
				t.Errorf("%s %s: %d, want 404", c.method, c.path, got)
			}
		}
	}
	if _, err := conversations.New(r.st).Get(context.Background(), conv); err != nil {
		t.Fatal(err)
	}
}

// appChatSession makes a conversation of the channel with a live session, and gives its id.
func appChatSession(t *testing.T, r *appRig, channel, key, token string) string {
	t.Helper()
	ctx := context.Background()
	conv, err := conversations.New(r.st).Create(ctx, conversations.CreateOpts{Workspace: r.wsID, OriginChannel: channel, Key: key})
	if err != nil {
		t.Fatal(err)
	}
	if err := assistant.NewStore(r.st).Create(ctx, assistant.Record{ConversationID: conv.ID, WorkspaceID: r.wsID, Harness: "claude",
		Mode: assistant.ModeAsk, Status: assistant.StatusIdle, ActorTokenHash: runs.HashActorToken(token)}); err != nil {
		t.Fatal(err)
	}
	return conv.ID
}
