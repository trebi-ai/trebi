package cli

import (
	"context"
	"encoding/base64"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/trebi-ai/trebi/internal/request"
)

func TestMCPConfigBlocks(t *testing.T) {
	t.Parallel()
	target := mcpTarget{URL: "http://127.0.0.1:7777/mcp"}
	for _, client := range []string{"claude", "codex", "opencode", "opencode2", "cursor", "vscode", "json"} {
		got, err := target.block(client)
		if err != nil {
			t.Fatalf("%s: %v", client, err)
		}
		golden := filepath.Join("testdata", "mcp", client+".txt")
		if os.Getenv("UPDATE_GOLDEN") != "" {
			if err := os.WriteFile(golden, []byte(got), 0o644); err != nil {
				t.Fatal(err)
			}
		}
		want, err := os.ReadFile(golden)
		if err != nil {
			t.Fatalf("%s: %v (set UPDATE_GOLDEN=1 to write it)", client, err)
		}
		if got != string(want) {
			t.Errorf("%s config drifted:\ngot:\n%s\nwant:\n%s", client, got, want)
		}
		if !strings.Contains(got, target.URL) {
			t.Errorf("%s block omits the url", client)
		}
	}
	if _, err := target.block("nano"); err == nil {
		t.Error("an unknown client must be an error")
	}
}

func TestMCPAddCommands(t *testing.T) {
	t.Parallel()
	target := mcpTarget{URL: "http://127.0.0.1:7777/mcp"}
	for _, client := range []string{"claude", "codex", "opencode", "opencode2"} {
		argv, err := target.addCommand(client)
		if err != nil || len(argv) < 4 {
			t.Fatalf("%s: %v %v", client, argv, err)
		}
		if !strings.Contains(strings.Join(argv, " "), target.URL) {
			t.Errorf("%s command omits the url: %v", client, argv)
		}
		// The client binary is named after the client; a typo here installs
		// nothing and reports "command not found".
		if argv[0] != client {
			t.Errorf("%s command runs %q, want the %s binary", client, argv[0], client)
		}
	}
	if _, err := target.addCommand("vscode"); err == nil {
		t.Error("vscode has no add command; it must say so")
	}
}

func TestMCPServeRoundTrip(t *testing.T) {
	t.Parallel()
	var gotAuth string
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		gotAuth = r.Header.Get("Authorization")
		w.Header().Set("Mcp-Session-Id", "sess-1")
		w.Header().Set("Content-Type", "text/event-stream")
		_, _ = w.Write([]byte("event: message\ndata: {\"jsonrpc\":\"2.0\",\"id\":1,\"result\":{\"tools\":[]}}\n\n"))
	}))
	defer srv.Close()

	bridge := newMCPBridge(mcpTarget{URL: srv.URL + "/mcp"})
	var out strings.Builder
	in := strings.NewReader(`{"jsonrpc":"2.0","id":1,"method":"tools/list"}`)
	if err := bridge.run(context.Background(), in, &out); err != nil {
		t.Fatal(err)
	}
	if gotAuth != "" {
		t.Fatalf("the bridge must send no credential, got %q", gotAuth)
	}
	if bridge.session != "sess-1" {
		t.Fatalf("session not kept: %q", bridge.session)
	}
	var reply struct {
		ID     int            `json:"id"`
		Result map[string]any `json:"result"`
	}
	if err := json.Unmarshal([]byte(strings.TrimSpace(out.String())), &reply); err != nil {
		t.Fatalf("reply %q: %v", out.String(), err)
	}
	if reply.ID != 1 || reply.Result["tools"] == nil {
		t.Fatalf("unwrapped reply: %+v", reply)
	}
}

func TestMCPServeRetargetsOnPortChange(t *testing.T) {
	t.Parallel()
	live := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if got := r.Header.Get("Mcp-Session-Id"); got != "" {
			t.Errorf("stale session after retarget: %q", got)
		}
		w.Header().Set("Mcp-Session-Id", "sess-new")
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(`{"jsonrpc":"2.0","id":1,"result":{"ok":true}}`))
	}))
	defer live.Close()
	dead := httptest.NewServer(http.HandlerFunc(func(http.ResponseWriter, *http.Request) {}))
	dead.Close()

	bridge := newMCPBridge(mcpTarget{URL: dead.URL + "/mcp"})
	bridge.session = "sess-old"
	bridge.refresh = func() (mcpTarget, error) {
		return mcpTarget{URL: live.URL + "/mcp"}, nil
	}
	var out strings.Builder
	in := strings.NewReader(`{"jsonrpc":"2.0","id":1,"method":"tools/list"}`)
	if err := bridge.run(context.Background(), in, &out); err != nil {
		t.Fatal(err)
	}
	if bridge.target.URL != live.URL+"/mcp" {
		t.Fatalf("target not updated: %+v", bridge.target)
	}
	if bridge.session != "sess-new" {
		t.Fatalf("session %q", bridge.session)
	}
	if !strings.Contains(out.String(), `"ok":true`) {
		t.Fatalf("reply %q", out.String())
	}
}

func TestMCPServeDoesNotRetrySameEndpoint(t *testing.T) {
	t.Parallel()
	dead := httptest.NewServer(http.HandlerFunc(func(http.ResponseWriter, *http.Request) {}))
	dead.Close()
	refreshes := 0
	bridge := newMCPBridge(mcpTarget{URL: dead.URL + "/mcp"})
	bridge.refresh = func() (mcpTarget, error) {
		refreshes++
		return mcpTarget{URL: dead.URL + "/mcp"}, nil
	}
	err := bridge.run(context.Background(), strings.NewReader(`{"jsonrpc":"2.0","id":1,"method":"tools/list"}`), io.Discard)
	if err == nil {
		t.Fatal("want transport error")
	}
	if refreshes != 1 {
		t.Fatalf("refreshes %d", refreshes)
	}
}

// The bridge runs on the client machine. It reads value_file itself and sends
// the PUT through the CLI client, so /mcp never gets the value or the path.
func TestMCPServeSendsValueFileAsPut(t *testing.T) {
	t.Parallel()
	dir := t.TempDir()
	path := filepath.Join(dir, "api-key.txt")
	if err := os.WriteFile(path, []byte("sk-do-not-leak\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	var got request.HTTPRequest
	bridge := newMCPBridge(mcpTarget{})
	bridge.secretPut = func(r request.HTTPRequest) ([]byte, error) {
		got = r
		return []byte(`{"name":"API_KEY","source":"trebi","ref":"API_KEY"}`), nil
	}
	msg := fmt.Sprintf(`{"jsonrpc":"2.0","id":7,"method":"tools/call","params":{"name":"secret","arguments":{"action":"set","input":{"name":"API_KEY","value_file":%q,"source":"bitwarden","folder":"Dev"}}}}`, path)
	reply, handled, err := bridge.secretFileCall([]byte(msg))
	if err != nil || !handled {
		t.Fatalf("handled=%v err=%v", handled, err)
	}
	body, _ := got.Body.(map[string]string)
	if got.Method != "PUT" || got.Path != "/v1/secrets/API_KEY" || body["value"] != "sk-do-not-leak" || body["source"] != "bitwarden" || body["folder"] != "Dev" {
		t.Fatalf("request %+v", got)
	}
	var res struct {
		ID     int `json:"id"`
		Result struct {
			IsError bool `json:"isError"`
			Content []struct {
				Text string `json:"text"`
			} `json:"content"`
		} `json:"result"`
	}
	if err := json.Unmarshal(reply, &res); err != nil {
		t.Fatal(err)
	}
	if res.ID != 7 || res.Result.IsError || !strings.Contains(res.Result.Content[0].Text, `"name":"API_KEY"`) {
		t.Fatalf("reply %s", reply)
	}
	if strings.Contains(string(reply), "sk-do-not-leak") {
		t.Fatal("the reply holds the value")
	}
}

// A daemon error comes back as an isError result. A missing file does too.
func TestMCPServeValueFileErrors(t *testing.T) {
	t.Parallel()
	bridge := newMCPBridge(mcpTarget{})
	bridge.secretPut = func(request.HTTPRequest) ([]byte, error) {
		return nil, &StatusError{Method: "PUT", Path: "/v1/secrets/X", Status: "409 Conflict", Code: 409, Body: []byte(`{"error":{"code":"source_locked","message":"locked"}}`)}
	}
	path := filepath.Join(t.TempDir(), "v.txt")
	if err := os.WriteFile(path, []byte("v"), 0o600); err != nil {
		t.Fatal(err)
	}
	for _, in := range []string{
		fmt.Sprintf(`{"name":"X","value_file":%q}`, path),
		`{"name":"X","value_file":"/no/such/file"}`,
	} {
		msg := `{"jsonrpc":"2.0","id":1,"method":"tools/call","params":{"name":"secret","arguments":{"action":"set","input":` + in + `}}}`
		reply, handled, err := bridge.secretFileCall([]byte(msg))
		if err != nil || !handled || !strings.Contains(string(reply), `"isError":true`) {
			t.Fatalf("%s: handled=%v err=%v reply=%s", in, handled, err, reply)
		}
	}
}

// Other calls, a raw value, and a message that is not a call pass through.
func TestMCPServeLeavesOtherCallsAlone(t *testing.T) {
	t.Parallel()
	bridge := newMCPBridge(mcpTarget{})
	for _, msg := range []string{
		`{"jsonrpc":"2.0","id":1,"method":"tools/list"}`,
		`{"jsonrpc":"2.0","id":2,"method":"tools/call","params":{"name":"job","arguments":{"action":"list","input":{}}}}`,
		`{"jsonrpc":"2.0","id":3,"method":"tools/call","params":{"name":"secret","arguments":{"action":"set","input":{"name":"X","value":"raw"}}}}`,
		`{"jsonrpc":"2.0","id":4,"method":"tools/call","params":{"name":"secret","arguments":{"action":"list","input":{}}}}`,
	} {
		if _, handled, err := bridge.secretFileCall([]byte(msg)); handled || err != nil {
			t.Fatalf("handled %s", msg)
		}
	}
}

// attachmentOut strips the client-side path before the daemon sees the call.
func TestMCPBridgeAttachmentOut(t *testing.T) {
	t.Parallel()
	bridge := newMCPBridge(mcpTarget{})
	msg := `{"jsonrpc":"2.0","id":3,"method":"tools/call","params":{"name":"email","arguments":{"action":"attachment","input":{"message":"01A","attachment":"a1","out":"/tmp/x.pdf"}}}}`
	path, stripped := bridge.attachmentOut([]byte(msg))
	if path != "/tmp/x.pdf" {
		t.Fatalf("path %q", path)
	}
	var got struct {
		Params struct {
			Arguments struct {
				Input map[string]any `json:"input"`
			} `json:"arguments"`
		} `json:"params"`
	}
	if err := json.Unmarshal(stripped, &got); err != nil {
		t.Fatal(err)
	}
	if _, ok := got.Params.Arguments.Input["out"]; ok {
		t.Fatal("out must not reach the daemon")
	}
	if got.Params.Arguments.Input["message"] != "01A" {
		t.Fatalf("input mangled: %+v", got.Params.Arguments.Input)
	}

	// A call without out, and a non-attachment call, pass through unchanged.
	for _, m := range []string{
		`{"jsonrpc":"2.0","id":4,"method":"tools/call","params":{"name":"email","arguments":{"action":"attachment","input":{"message":"01A","attachment":"a1"}}}}`,
		`{"jsonrpc":"2.0","id":5,"method":"tools/call","params":{"name":"email","arguments":{"action":"messages","input":{}}}}`,
	} {
		path, out := bridge.attachmentOut([]byte(m))
		if path != "" || string(out) != m {
			t.Fatalf("changed %s: path %q out %s", m, path, out)
		}
	}
}

// writeFileReply writes the bytes locally and answers with the path, so the
// content never rides the client transcript. An error reply passes through.
func TestMCPBridgeWriteFileReply(t *testing.T) {
	t.Parallel()
	dir := t.TempDir()
	path := filepath.Join(dir, "invoice.pdf")
	payload, err := json.Marshal(map[string]any{"size": 4, "content_base64": base64.StdEncoding.EncodeToString([]byte("PDF1"))})
	if err != nil {
		t.Fatal(err)
	}
	reply, err := json.Marshal(map[string]any{
		"jsonrpc": "2.0", "id": 6,
		"result": map[string]any{
			"content": []any{map[string]any{"type": "text", "text": string(payload)}},
		},
	})
	if err != nil {
		t.Fatal(err)
	}
	bridge := newMCPBridge(mcpTarget{})
	out, err := bridge.writeFileReply(reply, path)
	if err != nil {
		t.Fatal(err)
	}
	raw, err := os.ReadFile(path)
	if err != nil || string(raw) != "PDF1" {
		t.Fatalf("file %q err %v", raw, err)
	}
	var res struct {
		Result struct {
			Content []struct {
				Text string `json:"text"`
			} `json:"content"`
		} `json:"result"`
	}
	if err := json.Unmarshal(out, &res); err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(res.Result.Content[0].Text, "wrote "+path) {
		t.Fatalf("reply text %q", res.Result.Content[0].Text)
	}

	errReply := []byte(`{"jsonrpc":"2.0","id":7,"result":{"isError":true,"content":[{"type":"text","text":"not_found"}]}}`)
	out, err = bridge.writeFileReply(errReply, path)
	if err != nil || string(out) != string(errReply) {
		t.Fatalf("error reply changed: %s %v", out, err)
	}
}
