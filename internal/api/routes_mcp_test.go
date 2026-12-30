package api_test

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"slices"
	"strings"
	"testing"

	"github.com/modelcontextprotocol/go-sdk/mcp"

	"github.com/trebi-ai/trebi/internal/tools"
)

func TestMCPToolsList(t *testing.T) {
	_, base := startTestServer(t)
	cs := mcpSession(t, base)

	res, err := cs.ListTools(context.Background(), nil)
	if err != nil {
		t.Fatalf("list tools: %v", err)
	}
	want := []string{"agent", "app", "artifact", "assistant", "backup", "chain", "config", "connector", "conversation", "decision", "email", "event", "file", "follow_up",
		"harness", "inbox", "job", "journal", "machine", "mobile", "notify", "outbox", "pause", "question", "queue", "request", "run", "secret", "setup",
		"skill", "state", "system", "template", "tool", "workspace"}
	got := make([]string, 0, len(res.Tools))
	total := 0
	for _, tool := range res.Tools {
		got = append(got, tool.Name)
		b, err := json.Marshal(tool)
		if err != nil {
			t.Fatal(err)
		}
		total += len(b)
		// The enum holds the actions. A description that repeats them doubles the list.
		if strings.Contains(tool.Description, "Actions:") {
			t.Errorf("tool %q: its description lists the actions", tool.Name)
		}
		schema, _ := tool.InputSchema.(map[string]any)
		props, _ := schema["properties"].(map[string]any)
		action, _ := props["action"].(map[string]any)
		enum, _ := action["enum"].([]any)
		hasDocs := false
		for _, v := range enum {
			if str, ok := v.(string); ok && str == "docs" {
				hasDocs = true
			}
		}
		if len(enum) < 2 || !hasDocs {
			t.Errorf("tool %q: action enum %v lacks actions or docs", tool.Name, enum)
		}
	}
	slices.Sort(got)
	if !slices.Equal(got, want) {
		t.Fatalf("tools = %v; want %v", got, want)
	}
	// On 2026-12-20 the descriptions stopped repeating the actions: 34 tools went from 27,068 bytes to 21,720 bytes.
	if total > 27*1024 { // 27 KiB, up from 26: the app tool needs about 700 bytes, and fewer than 250 were left
		t.Fatalf("serialized tool definitions are %d bytes; budget is %d", total, 27*1024)
	}
}

func TestMCPJobRoundTrip(t *testing.T) {
	_, base := startTestServer(t)
	cs := mcpSession(t, base)

	res, text := mcpCall(t, cs, "workspace", "create", map[string]any{
		"people": adminPeople("ops@example.com"),
		"path":   t.TempDir(), "name": "mcp-jobs", "create": true,
	})
	wsID := fmt.Sprint(mcpOK(t, "workspace.create", res, text)["id"])
	mcpAgent(t, cs, wsID, "ops")

	// A job needs an agent.
	res, text = mcpCall(t, cs, "job", "create", map[string]any{
		"workspace": wsID, "name": "mcp-roundtrip",
		"content": "---\nharness: fake\n---\n\nRound trip over MCP.\n",
	})
	if !res.IsError || !strings.Contains(text, "agent.list") {
		t.Fatalf("job.create with no agent: want the agent hint, got %s", text)
	}
	res, text = mcpCall(t, cs, "job", "create", map[string]any{
		"workspace": wsID, "name": "mcp-roundtrip", "agent": "ops",
		"content": "---\nharness: fake\n---\n\nRound trip over MCP.\n",
	})
	mcpOK(t, "job.create", res, text)
	res, text = mcpCall(t, cs, "job", "show", map[string]any{"workspace": wsID, "name": "ops/mcp-roundtrip"})
	job := mcpOK(t, "job.show", res, text)
	if job["name"] != "ops/mcp-roundtrip" {
		t.Fatalf("job.show name = %v", job["name"])
	}

	// Plain HTTP sees the same job: one writer, two clients.
	code, list, _ := doJSON(t, "GET", base+"/v1/jobs", nil)
	if code != http.StatusOK {
		t.Fatalf("GET /v1/jobs: %d", code)
	}
	found := false
	items, _ := list["jobs"].([]any)
	for _, it := range items {
		if m, ok := it.(map[string]any); ok && m["name"] == "ops/mcp-roundtrip" {
			found = true
		}
	}
	if !found {
		t.Fatalf("GET /v1/jobs does not list mcp-roundtrip: %v", list)
	}

	// The tool call rides the same bus as the HTTP path.
	frames := collectBus(t, base, "job.created", busWait)
	if countTopic(frames, "job.created") < 1 {
		t.Fatalf("job.created not on the bus: %v", frames)
	}
}

func TestMCPErrorMapping(t *testing.T) {
	_, base := startTestServer(t)
	cs := mcpSession(t, base)

	res, text := mcpCall(t, cs, "run", "show", map[string]any{"id": "01MISSING"})
	if !res.IsError {
		t.Fatalf("run.show unknown id: want IsError, got %s", text)
	}
	if code := errCode(mcpJSON(t, "run.show", text)); code != "not_found" {
		t.Fatalf("run.show code = %q; want not_found (%s)", code, text)
	}

	res, text = mcpCall(t, cs, "job", "create", map[string]any{"name": "no-content"})
	if !res.IsError || errCode(mcpJSON(t, "job.create", text)) != "validation" {
		t.Fatalf("job.create without content: want validation, got %s", text)
	}

	res, text = mcpCall(t, cs, "job", "teleport", nil)
	if !res.IsError || errCode(mcpJSON(t, "job.teleport", text)) != "validation" {
		t.Fatalf("unknown action: want validation, got %s", text)
	}

	res, text = mcpCall(t, cs, "job", "create", "not-an-object")
	if !res.IsError || errCode(mcpJSON(t, "job.create", text)) != "validation" {
		t.Fatalf("input of wrong type: want validation, got %s", text)
	}
}

func TestNativeConfirmGate(t *testing.T) {
	s, base := startTestServer(t)
	code, ws, _ := doJSON(t, "POST", base+"/v1/workspaces", map[string]any{
		"people": adminPeople("ops@example.com"),
		"path":   t.TempDir(), "name": "confirm-ws", "create": true,
	})
	if code != http.StatusCreated {
		t.Fatalf("workspace %d %v", code, ws)
	}
	wsID := fmt.Sprint(ws["id"])
	ensureAgent(t, base, wsID, "ops")
	code, created, _ := doJSON(t, "POST", base+"/v1/jobs", map[string]any{
		"workspace": wsID, "name": "ops/keep-me",
		"content": "---\nharness: fake\n---\n\nStay.\n",
	})
	if code != http.StatusCreated {
		t.Fatalf("job create %d %v", code, created)
	}
	res := tools.NewNativeRegistry(s).Call(context.Background(), "job", "delete", tools.Input{"name": "ops/keep-me", "workspace": wsID})
	if res.Status != http.StatusBadRequest {
		t.Fatalf("status %d body %s", res.Status, res.Body)
	}
	if !strings.Contains(string(res.Body), "confirm_required") {
		t.Fatalf("want confirm_required, got %s", res.Body)
	}
	code, body, _ := doJSON(t, "GET", base+"/v1/jobs/ops%2Fkeep-me?workspace="+wsID, nil)
	if code != http.StatusOK {
		t.Fatalf("job deleted without confirm: %d %v", code, body)
	}
}

// TestMCPOpenWithoutCredentials pins the open local endpoint: a plain POST
// initializes a session with no credential at all.
func TestMCPOpenWithoutCredentials(t *testing.T) {
	_, base := startTestServer(t)
	body := `{"jsonrpc":"2.0","id":1,"method":"initialize","params":{"protocolVersion":"2025-06-18","capabilities":{},"clientInfo":{"name":"t","version":"1"}}}`
	req, _ := http.NewRequest("POST", base+"/mcp", strings.NewReader(body))
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("Accept", "application/json, text/event-stream")
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("POST /mcp without credentials: status %d; want 200", resp.StatusCode)
	}
	var out struct {
		Result struct {
			ProtocolVersion string `json:"protocolVersion"`
			ServerInfo      struct {
				Name string `json:"name"`
			} `json:"serverInfo"`
		} `json:"result"`
	}
	if err := json.NewDecoder(resp.Body).Decode(&out); err != nil {
		t.Fatalf("decode initialize: %v", err)
	}
	if out.Result.ServerInfo.Name != "trebi" {
		t.Fatalf("initialize result: %+v", out.Result)
	}
}

// TestMCPTraversalIsError pins that a file.put whose path escapes the jail
// surfaces as an error. It used to answer 307 with an empty body, which the
// MCP layer reported as a successful write that never happened.
func TestMCPTraversalIsError(t *testing.T) {
	_, base := startTestServer(t)
	cs := mcpSession(t, base)

	res, text := mcpCall(t, cs, "workspace", "create", map[string]any{
		"people": adminPeople("ops@example.com"),
		"path":   t.TempDir(), "name": "mcp-traversal", "create": true,
	})
	ws := mcpOK(t, "workspace.create", res, text)
	wsID := fmt.Sprint(ws["id"])

	for _, p := range []string{"../notes.txt", "a/../../notes.txt", "./notes.txt", "/tmp/notes.txt"} {
		res, text = mcpCall(t, cs, "file", "put", map[string]any{
			"owner": "workspace", "workspace": wsID, "path": p, "content": "SHOULD NOT LAND\n",
		})
		if !res.IsError {
			t.Errorf("file.put %q: want IsError, got %s", p, text)
		}
		if strings.TrimSpace(text) == "" {
			t.Errorf("file.put %q: empty result body", p)
		}
	}
}

// mcpSession connects one SDK client to the test server's /mcp endpoint.
func mcpSession(t *testing.T, base string) *mcp.ClientSession {
	t.Helper()
	cs, err := mcp.NewClient(&mcp.Implementation{Name: "mcp-test", Version: "1"}, nil).Connect(
		context.Background(),
		&mcp.StreamableClientTransport{
			Endpoint:             base + "/mcp",
			DisableStandaloneSSE: true,
		}, nil)
	if err != nil {
		t.Fatalf("connect /mcp: %v", err)
	}
	t.Cleanup(func() { _ = cs.Close() })
	return cs
}

// mcpCall runs one tool action and returns the result plus its text content.
func mcpCall(t *testing.T, cs *mcp.ClientSession, tool, action string, input any) (*mcp.CallToolResult, string) {
	t.Helper()
	args := map[string]any{"action": action}
	if input != nil {
		args["input"] = input
	}
	res, err := cs.CallTool(context.Background(), &mcp.CallToolParams{Name: tool, Arguments: args})
	if err != nil {
		t.Fatalf("%s.%s: call: %v", tool, action, err)
	}
	return res, mcpResultText(res)
}

func mcpResultText(res *mcp.CallToolResult) string {
	var sb strings.Builder
	for _, c := range res.Content {
		if tc, ok := c.(*mcp.TextContent); ok {
			sb.WriteString(tc.Text)
		}
	}
	return sb.String()
}

// mcpJSON decodes one JSON tool result.
func mcpJSON(t *testing.T, what, text string) map[string]any {
	t.Helper()
	var m map[string]any
	if err := json.Unmarshal([]byte(text), &m); err != nil {
		t.Fatalf("%s: decode result %q: %v", what, text, err)
	}
	return m
}

// mcpOK fails unless the result is a success envelope, returning its JSON.
func mcpOK(t *testing.T, what string, res *mcp.CallToolResult, text string) map[string]any {
	t.Helper()
	if res.IsError {
		t.Fatalf("%s: unexpected error: %s", what, text)
	}
	return mcpJSON(t, what, text)
}

// mcpAgent creates an agent through agent.create.
func mcpAgent(t *testing.T, cs *mcp.ClientSession, wsID, name string) {
	t.Helper()
	res, text := mcpCall(t, cs, "agent", "create", map[string]any{
		"workspace": wsID, "name": name, "prompt": "Run.", "description": "Test agent.",
	})
	mcpOK(t, "agent.create", res, text)
}
