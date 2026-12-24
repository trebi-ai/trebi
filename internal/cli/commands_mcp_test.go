package cli

import (
	"context"
	"encoding/base64"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/trebi-ai/trebi/internal/mcpclient"
	"github.com/trebi-ai/trebi/internal/request"
)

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

	bridge := newMCPBridge(mcpclient.Target{URL: srv.URL + "/mcp"})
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

	bridge := newMCPBridge(mcpclient.Target{URL: dead.URL + "/mcp"})
	bridge.session = "sess-old"
	bridge.refresh = func() (mcpclient.Target, error) {
		return mcpclient.Target{URL: live.URL + "/mcp"}, nil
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
	bridge := newMCPBridge(mcpclient.Target{})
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

// The bridge reads the file of app file_put, so /mcp never gets the path.
func TestMCPServeSendsAppFile(t *testing.T) {
	t.Parallel()
	path := filepath.Join(t.TempDir(), "cost.csv")
	if err := os.WriteFile(path, []byte("a,b\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	var got request.HTTPRequest
	bridge := newMCPBridge(mcpclient.Target{})
	bridge.filePut = func(r request.HTTPRequest) ([]byte, error) {
		got = r
		return []byte(`{"path":"files/service/1.csv"}`), nil
	}
	msg := fmt.Sprintf(`{"jsonrpc":"2.0","id":7,"method":"tools/call","params":{"name":"app","arguments":{"action":"file_put","input":{"app":"car","workspace":"ws1","type":"service","field":"sheet","path":%q}}}}`, path)
	reply, handled, err := bridge.secretFileCall([]byte(msg))
	if err != nil || !handled || !strings.Contains(string(reply), "files/service/1.csv") {
		t.Fatalf("%v %v %s", handled, err, reply)
	}
	if got.Path != "/v1/apps/car/files?field=sheet&name=cost.csv&type=service&workspace=ws1" || string(got.Raw) != "a,b\n" {
		t.Fatalf("request %+v", got)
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
	bridge := newMCPBridge(mcpclient.Target{})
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

// The bridge also reads value_file for a tool env set and sends the PUT
// itself, so /mcp never gets the value or the path.
func TestMCPServeToolEnvValueFileAsPut(t *testing.T) {
	t.Parallel()
	path := filepath.Join(t.TempDir(), "token.txt")
	if err := os.WriteFile(path, []byte("xoxb-secret\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	var got request.HTTPRequest
	bridge := newMCPBridge(mcpclient.Target{})
	bridge.envPut = func(r request.HTTPRequest) ([]byte, error) {
		got = r
		return []byte(`{"name":"slack-cli","login":{"kind":"token","state":"logged_in"}}`), nil
	}
	msg := fmt.Sprintf(`{"jsonrpc":"2.0","id":8,"method":"tools/call","params":{"name":"tool","arguments":{"action":"env_set","input":{"name":"slack-cli","key":"SLACK_TOKEN","value_file":%q}}}}`, path)
	reply, handled, err := bridge.secretFileCall([]byte(msg))
	if err != nil || !handled {
		t.Fatalf("handled=%v err=%v", handled, err)
	}
	body, _ := got.Body.(map[string]any)
	if got.Method != "PUT" || got.Path != "/v1/tools/slack-cli/env/SLACK_TOKEN" || body["value"] != "xoxb-secret" {
		t.Fatalf("request %+v", got)
	}
	if strings.Contains(string(reply), "xoxb-secret") || strings.Contains(string(reply), "token.txt") {
		t.Fatalf("reply leaks the value: %s", reply)
	}
	// A raw value passes through for the daemon to refuse.
	raw := `{"jsonrpc":"2.0","id":9,"method":"tools/call","params":{"name":"tool","arguments":{"action":"env_set","input":{"name":"slack-cli","key":"SLACK_TOKEN","value":"raw","value_file":"/x"}}}}`
	if _, handled, _ = bridge.secretFileCall([]byte(raw)); handled {
		t.Fatal("raw value was handled by the bridge")
	}
}
