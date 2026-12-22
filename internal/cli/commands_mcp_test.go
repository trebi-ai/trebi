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

	"github.com/trebi-ai/trebi/internal/home"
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

func TestMCPServeDoesNotRetrySameEndpoint(t *testing.T) {
	t.Parallel()
	dead := httptest.NewServer(http.HandlerFunc(func(http.ResponseWriter, *http.Request) {}))
	dead.Close()
	refreshes := 0
	bridge := newMCPBridge(mcpclient.Target{URL: dead.URL + "/mcp"})
	bridge.refresh = func() (mcpclient.Target, error) {
		refreshes++
		return mcpclient.Target{URL: dead.URL + "/mcp"}, nil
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

// A daemon error comes back as an isError result. A missing file does too.
func TestMCPServeValueFileErrors(t *testing.T) {
	t.Parallel()
	bridge := newMCPBridge(mcpclient.Target{})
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
	bridge := newMCPBridge(mcpclient.Target{})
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
	bridge := newMCPBridge(mcpclient.Target{})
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

func TestMCPInstallDryRun(t *testing.T) {
	dir := t.TempDir()
	home.SetBase(dir)
	t.Cleanup(func() { home.SetBase("") })
	if err := os.WriteFile(filepath.Join(dir, "api.json"), []byte(`{"url":"http://127.0.0.1:7777"}`), 0o600); err != nil {
		t.Fatal(err)
	}
	out, err := runCLI(t, nil, "mcp", "install", "--client", "claude-desktop", "--dry-run")
	if err != nil {
		t.Fatal(err)
	}
	for _, want := range []string{"claude_desktop_config.json", `"mcpServers"`, `"mcp"`, `"serve"`} {
		if !strings.Contains(out, want) {
			t.Errorf("claude-desktop dry run omits %q:\n%s", want, out)
		}
	}
	out, err = runCLI(t, nil, "mcp", "install", "--client", "grok", "--dry-run")
	if err != nil {
		t.Fatal(err)
	}
	if strings.TrimSpace(out) != "grok mcp add trebi http://127.0.0.1:7777/mcp" {
		t.Errorf("grok dry run: %q", out)
	}
	if _, err := runCLI(t, nil, "mcp", "install", "--client", "cursor", "--dry-run"); err == nil {
		t.Error("cursor has no add; it must say so")
	}
}

func TestMCPStatus(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != request.BuildMCPClientsPath() {
			http.NotFound(w, r)
			return
		}
		_, _ = w.Write([]byte(`{"clients":[
			{"client":"claude-desktop","label":"Claude Desktop","present":true,"added":true,"local":true,"entry":"/usr/local/bin/trebi mcp serve","can_add":true},
			{"client":"grok","label":"Grok CLI","present":false,"added":false,"local":false,"entry":"","can_add":true}
		],"local_url":"http://127.0.0.1:7433/mcp"}`))
	}))
	t.Cleanup(srv.Close)
	client := &APIClient{base: srv.URL, httpClient: srv.Client()}
	out, err := runCLI(t, client, "mcp", "status")
	if err != nil {
		t.Fatal(err)
	}
	for _, want := range []string{"Claude Desktop", "added", "Grok CLI", "not added", "mcp serve"} {
		if !strings.Contains(out, want) {
			t.Errorf("status omits %q:\n%s", want, out)
		}
	}
	out, err = runCLI(t, client, "mcp", "status", "--json")
	if err != nil || !strings.Contains(out, `"local_url"`) {
		t.Errorf("json passthrough: %v %q", err, out)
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
