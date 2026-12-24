package api_test

import (
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"github.com/trebi-ai/trebi/internal/api"
	"github.com/trebi-ai/trebi/internal/assistant"
	"github.com/trebi-ai/trebi/internal/home"
	"github.com/trebi-ai/trebi/internal/tools"
)

func TestRunItemRoutes(t *testing.T) {
	user := mcpHome(t)
	write := func(rel, text string) {
		t.Helper()
		if err := os.WriteFile(filepath.Join(user, rel), []byte(text), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	write(".claude/CLAUDE.md", "## Commits\nShort.\n")
	write(".claude.json", `{"mcpServers":{"files":{"command":"files-server"}}}`)
	srv, base := startTestServerOpts(t, api.Options{})
	if err := os.WriteFile(home.ConfigPath(), []byte("defaults:\n  command: claude\ntools:\n  claude:\n    enabled: true\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	items := base + "/v1/tool-items"
	code, body, _ := doJSON(t, "GET", items+"?refresh=1", nil)
	list, _ := body["items"].([]any)
	if code != 200 || body["reviewed"] != false || len(list) == 0 {
		t.Fatalf("list: %d %v", code, body)
	}
	ids := map[string]string{}
	for _, it := range list {
		row, _ := it.(map[string]any)
		ids[row["name"].(string)] = row["id"].(string)
	}
	commits, files := items+"/"+ids["Commits"], items+"/"+ids["files"]

	code, copied, _ := doJSON(t, "POST", commits+"/copy", map[string]any{})
	cp, _ := copied["copy"].(map[string]any)
	if code != 201 || cp["name"] != "Commits (copy)" {
		t.Fatalf("copy: %d %v", code, copied)
	}
	own := items + "/" + cp["id"].(string)

	for _, tc := range []struct {
		name, method, url string
		body              any
		code              int
		err, field        string
	}{
		{"set", "PATCH", items, map[string]any{"changes": []any{map[string]any{"id": ids["files"], "on": false}}}, 200, "", ""},
		{"set unknown item", "PATCH", items, map[string]any{"changes": []any{map[string]any{"id": "mcp_x", "on": false}}}, 404, "not_found", ""},
		{"set unknown harness", "PATCH", items, map[string]any{"changes": []any{map[string]any{"id": ids["files"], "harness": "x", "on": false}}}, 400, "validation", "harness"},
		{"add", "POST", items, map[string]any{"kind": "mcp", "name": "docs", "source": "https://docs.example.com/mcp"}, 201, "", ""},
		{"add again", "POST", items, map[string]any{"kind": "mcp", "name": "docs", "source": "https://docs.example.com/mcp"}, 409, "conflict", ""},
		{"add with a key", "POST", items, map[string]any{"kind": "mcp", "name": "key", "source": "https://docs.example.com/mcp?token=abc"}, 400, "validation", "source"},
		{"add an unknown kind", "POST", items, map[string]any{"kind": "x", "name": "key", "source": "a"}, 400, "validation", "kind"},
		{"get", "GET", commits, nil, 200, "", ""},
		{"get unknown", "GET", items + "/ins_x", nil, 404, "not_found", ""},
		{"edit with an old hash", "PUT", own + "/text", map[string]any{"text": "a", "hash": "old"}, 412, "precondition_failed", ""},
		{"edit", "PUT", own + "/text", map[string]any{"text": "a", "hash": cp["hash"]}, 200, "", ""},
		{"edit of this machine", "PUT", commits + "/text", map[string]any{"text": "a", "hash": "old"}, 409, "conflict", ""},
		{"login of a program", "POST", files + "/login", nil, 409, "conflict", ""},
		{"logout of a program", "POST", files + "/logout", nil, 409, "conflict", ""},
		{"preview", "GET", items + "/preview?harness=claude", nil, 200, "", ""},
		{"preview unknown", "GET", items + "/preview?harness=x", nil, 404, "not_found", ""},
		{"seen", "POST", items + "/seen", map[string]any{"reviewed": true}, 204, "", ""},
		{"remove of this machine", "DELETE", commits, nil, 409, "conflict", ""},
		{"remove", "DELETE", own, nil, 204, "", ""},
	} {
		code, body, _ := doJSON(t, tc.method, tc.url, tc.body)
		if code != tc.code {
			t.Errorf("%s: %d %v, want %d", tc.name, code, body, tc.code)
			continue
		}
		if tc.err != "" && (errCode(body) != tc.err || tc.field != "" && errDetails(body)["field"] != tc.field) {
			t.Errorf("%s: %v, want %s %s", tc.name, body, tc.err, tc.field)
		}
	}

	// A run reads the items, but an item changes the runs of all agents.
	for _, kind := range []string{"agent", "job"} {
		run := &tools.Actor{Kind: kind, RunID: "run_1", JobID: "job_1"}
		at := "/v1/tool-items/" + ids["files"]
		for _, call := range [][2]string{
			{"PATCH", "/v1/tool-items"}, {"POST", "/v1/tool-items"}, {"POST", "/v1/tool-items/seen"}, {"PUT", at + "/text"},
			{"DELETE", at}, {"POST", at + "/copy"}, {"POST", at + "/login"}, {"POST", at + "/logout"},
		} {
			if code, body := asActor(srv, run, call[0], call[1]); code != 403 {
				t.Errorf("%s %s by a run of kind %s: %d %v", call[0], call[1], kind, code, body)
			}
		}
		if code, body := asActor(srv, run, "GET", at); code != 200 {
			t.Errorf("a run of kind %s reads an item: %d %v", kind, code, body)
		}
	}
	add := map[string]any{"kind": "instruction", "name": "Style", "source": "No emoji."}
	if code, body := sendActor(srv, &tools.Actor{Kind: "assistant", Conversation: "conv_1"}, "POST", "/v1/tool-items", add); code != 201 || body["source"] != "Added by the assistant" {
		t.Errorf("add by the assistant: %d %v", code, body)
	}

	_, body, _ = doJSON(t, "GET", items, nil)
	for _, it := range body["items"].([]any) {
		row, _ := it.(map[string]any)
		if row["name"] == "docs" {
			actor := &tools.Actor{Kind: "assistant", Conversation: "conv_1"}
			if code, body := asActor(srv, actor, "DELETE", "/v1/tool-items/"+row["id"].(string)); code != 400 || errDetails(body)["confirm_required"] != true {
				t.Errorf("remove by the assistant: %d %v", code, body)
			}
		}
	}
}

// The proxy sends the key of a harness file to its server only, and only for
// a conversation that was given this server.
func TestToolMCPConversation(t *testing.T) {
	const key = "marker-7f3a9c"
	var got []string
	upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		got = append(got, r.Header.Get("X-Key"))
		if r.Header.Get(tools.HeaderRunToken) != "" {
			t.Error("the server got the run token")
		}
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(`{"jsonrpc":"2.0","id":1,"result":{}}`))
	}))
	t.Cleanup(upstream.Close)
	user := mcpHome(t)
	file := fmt.Sprintf(`{"mcpServers":{"docs":{"type":"http","url":%q,"headers":{"X-Key":%q}},"other":{"type":"http","url":%q}}}`, upstream.URL, key, upstream.URL)
	if err := os.WriteFile(filepath.Join(user, ".claude.json"), []byte(file), 0o600); err != nil {
		t.Fatal(err)
	}
	srv, base := startTestServerOpts(t, api.Options{})
	if err := os.WriteFile(home.ConfigPath(), []byte("defaults:\n  command: claude\ntools:\n  claude:\n    enabled: true\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	wsID := addWorkspace(t, base, t.TempDir(), "proxy-ws")
	code, conv, _ := doJSON(t, "POST", base+"/v1/conversations", map[string]any{"workspace": wsID, "origin_channel": "cli", "harness": "claude"})
	if code != http.StatusCreated {
		t.Fatalf("conversation: %d %v", code, conv)
	}
	if _, err := srv.AssistantStore().Update(t.Context(), conv["id"].(string), func(r *assistant.Record) {
		r.Harness, r.ToolMCP = "claude", []string{"docs"}
	}); err != nil {
		t.Fatal(err)
	}
	actor := &tools.Actor{Kind: "assistant", Conversation: conv["id"].(string)}
	for _, tc := range []struct {
		name  string
		actor *tools.Actor
		tool  string
		code  int
	}{
		{"given", actor, "docs", 200},
		{"not given", actor, "other", 403},
		{"a person", nil, "docs", 401},
		{"an app chat", &tools.Actor{Kind: tools.ActorAppChat, Conversation: actor.Conversation}, "docs", 403},
	} {
		code, body := asActor(srv, tc.actor, "POST", "/v1/tools/"+tc.tool+"/mcp")
		if code != tc.code || strings.Contains(fmt.Sprint(body), key) {
			t.Errorf("%s: %d %v, want %d", tc.name, code, body, tc.code)
		}
	}
	if !slices.Equal(got, []string{key}) {
		t.Errorf("the server got %q", got)
	}
}

func TestRemoveMCPClient(t *testing.T) {
	user := mcpHome(t)
	file := filepath.Join(user, ".claude.json")
	if err := os.WriteFile(file, []byte(`{"mcpServers":{"other":{"url":"https://example.com/mcp"}}}`), 0o600); err != nil {
		t.Fatal(err)
	}
	_, base := startTestServerOpts(t, api.Options{})
	client := base + "/v1/mcp/clients/claude"
	if code, body, _ := doJSON(t, "DELETE", client, nil); code != 200 || body["added"] != false {
		t.Fatalf("no entry: %d %v", code, body)
	}
	if code, body, _ := doJSON(t, "POST", client+"/add", nil); code != 200 {
		t.Fatalf("add: %d %v", code, body)
	}
	if code, body, _ := doJSON(t, "DELETE", client, nil); code != 200 || body["client"] != "claude" || body["added"] != false {
		t.Fatalf("remove: %d %v", code, body)
	}
	if after, _ := os.ReadFile(file); strings.Contains(string(after), "trebi") || !strings.Contains(string(after), "https://example.com/mcp") {
		t.Fatalf("the file changed: %s", after)
	}
	own := []byte(`{"mcpServers":{"trebi":{"command":"/old/trebi"}}}`)
	if err := os.WriteFile(file, own, 0o600); err != nil {
		t.Fatal(err)
	}
	if code, body, _ := doJSON(t, "DELETE", client, nil); code != 200 || body["added"] != false {
		t.Fatalf("own entry: %d %v", code, body)
	}
	if after, _ := os.ReadFile(file); string(after) != string(own) {
		t.Fatalf("the own entry changed: %s", after)
	}
	if code, body, _ := doJSON(t, "DELETE", base+"/v1/mcp/clients/nope", nil); code != 400 && code != 404 {
		t.Fatalf("unknown client: %d %v", code, body)
	}
}
