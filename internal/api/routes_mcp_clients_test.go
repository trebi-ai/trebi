package api_test

import (
	"encoding/json"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"testing"

	"github.com/trebi-ai/trebi/internal/api"
	"github.com/trebi-ai/trebi/internal/home"
)

func TestMCPClientAddEmits(t *testing.T) {
	user := mcpHome(t)
	desktopDir := claudeDesktopDir(t, user)
	if err := os.MkdirAll(desktopDir, 0o750); err != nil {
		t.Fatal(err)
	}
	_, base := startTestServerOpts(t, api.Options{})
	code, body, _ := doJSON(t, "POST", base+"/v1/mcp/clients/claude-desktop/add", nil)
	if code != 200 || body["restart"] != true || body["local"] != true || body["already"] != false {
		t.Fatalf("add: %d %v", code, body)
	}
	file := filepath.Join(desktopDir, "claude_desktop_config.json")
	if b, err := os.ReadFile(file); err != nil || !strings.Contains(string(b), `"connect"`) || !strings.Contains(string(b), `"trebi"`) {
		t.Fatalf("settings file: %v %s", err, b)
	}
	frames := collectBus(t, base, "system.mcp_client_added", busWait)
	if n := countTopic(frames, "system.mcp_client_added"); n != 1 {
		t.Fatalf("system.mcp_client_added count = %d, want 1", n)
	}
	if attrs, _ := frames[0]["attrs"].(map[string]any); attrs["client"] != "claude-desktop" {
		t.Errorf("frame: %v", frames[0])
	}
	if code, body, _ := doJSON(t, "POST", base+"/v1/mcp/clients/claude-desktop/add", nil); code != 200 || body["already"] != true {
		t.Fatalf("repeat: %d %v", code, body)
	}
	if code, body, _ := doJSON(t, "POST", base+"/v1/mcp/clients/nano/add", nil); code != 400 || errCode(body) != "validation" {
		t.Fatalf("unknown client: %d %v", code, body)
	}
}

func TestMCPClientAddOtherEntry(t *testing.T) {
	user := mcpHome(t)
	dir := claudeDesktopDir(t, user)
	if err := os.MkdirAll(dir, 0o750); err != nil {
		t.Fatal(err)
	}
	file := filepath.Join(dir, "claude_desktop_config.json")
	if err := os.WriteFile(file, []byte(`{"mcpServers":{"trebi":{"command":"/old/trebi","args":["x"]}}}`), 0o600); err != nil {
		t.Fatal(err)
	}
	_, base := startTestServerOpts(t, api.Options{})
	code, body, _ := doJSON(t, "POST", base+"/v1/mcp/clients/claude-desktop/add", nil)
	details, _ := body["error"].(map[string]any)["details"].(map[string]any)
	if code != 409 || errCode(body) != "conflict" || details["entry"] != "/old/trebi x" {
		t.Fatalf("other entry: %d %v", code, body)
	}
	if code, body, _ := doJSON(t, "POST", base+"/v1/mcp/clients/claude-desktop/add", map[string]any{"replace": true}); code != 409 || errCode(body) != "conflict" {
		t.Fatalf("replace user entry: %d %v", code, body)
	}
	if b, _ := os.ReadFile(file); !strings.Contains(string(b), "/old/trebi") {
		t.Fatalf("user entry changed: %s", b)
	}
}

func TestMCPClientsRoute(t *testing.T) {
	user := mcpHome(t)
	if err := os.WriteFile(filepath.Join(user, ".claude.json"), []byte(`{"mcpServers":{}}`), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.MkdirAll(claudeDesktopDir(t, user), 0o750); err != nil {
		t.Fatal(err)
	}
	_, base := startTestServerOpts(t, api.Options{})
	cfg := filepath.Join(home.Base(), "config.yaml")
	if err := os.WriteFile(cfg, []byte("api:\n  port: 0\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	code, body, _ := doJSON(t, "GET", base+"/v1/mcp/clients", nil)
	if code != 200 {
		t.Fatalf("status %d %v", code, body)
	}
	rows, _ := body["clients"].([]any)
	if len(rows) != 9 {
		t.Fatalf("clients: %v", body["clients"])
	}
	first, _ := rows[0].(map[string]any)
	if first["client"] != "claude-desktop" || first["present"] != true || first["added"] != false {
		t.Errorf("first row: %v", first)
	}
	if body["local_url"] != base+"/mcp" {
		t.Errorf("local_url = %v, want %s/mcp", body["local_url"], base)
	}
	if exe, _ := body["exe"].(string); exe == "" {
		t.Error("exe is empty")
	}
	n, _ := body["network"].(map[string]any)
	if n["on"] != false || n["configured"] != false || n["restart_needed"] != false || n["url"] != "" {
		t.Errorf("loopback network: %v", n)
	}

	if err := os.WriteFile(cfg, []byte("api:\n  host: 0.0.0.0\n  port: 0\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	_, body, _ = doJSON(t, "GET", base+"/v1/mcp/clients", nil)
	n, _ = body["network"].(map[string]any)
	if n["on"] != false || n["configured"] != true || n["restart_needed"] != true {
		t.Errorf("pending network: %v", n)
	}
}

func TestMCPClientsThroughToolbed(t *testing.T) {
	user := mcpHome(t)
	claudeFile := filepath.Join(user, ".claude.json")
	// A user entry with the name trebi always wins; toolbed never replaces it.
	if err := os.WriteFile(claudeFile, []byte(`{"mcpServers":{"trebi":{"command":"/old/trebi","args":["x"]}}}`), 0o600); err != nil {
		t.Fatal(err)
	}
	_, base := startTestServerOpts(t, api.Options{})
	code, body, _ := doJSON(t, "POST", base+"/v1/mcp/clients/claude/add", nil)
	if code != 409 || errCode(body) != "conflict" {
		t.Fatalf("user entry: %d %v", code, body)
	}
	msg, _ := body["error"].(map[string]any)["message"].(string)
	if msg != "This app has its own entry with the name trebi. Remove it in the app, then add Trebi again." {
		t.Fatalf("conflict message = %q", msg)
	}
	if code, _, _ := doJSON(t, "POST", base+"/v1/mcp/clients/claude/add", map[string]any{"replace": true}); code != 409 {
		t.Fatalf("replace user entry = %d, want 409", code)
	}

	// Add Claude through toolbed: the URL entry is in claude.json and the
	// library records the name. Another user MCP entry must not hide the
	// Trebi placement.
	if err := os.WriteFile(claudeFile, []byte(`{"mcpServers":{"other":{"url":"https://example.com/mcp"}}}`), 0o600); err != nil {
		t.Fatal(err)
	}
	code, body, _ = doJSON(t, "POST", base+"/v1/mcp/clients/claude/add", nil)
	if code != 200 || body["added"] != true || body["local"] != true || body["already"] != false {
		t.Fatalf("add claude: %d %v", code, body)
	}
	var doc struct {
		MCPServers map[string]struct {
			URL string `json:"url"`
		} `json:"mcpServers"`
	}
	data, err := os.ReadFile(claudeFile)
	if err != nil {
		t.Fatal(err)
	}
	if err := json.Unmarshal(data, &doc); err != nil || doc.MCPServers["trebi"].URL != base+"/mcp" || doc.MCPServers["other"].URL != "https://example.com/mcp" {
		t.Fatalf("claude.json = %s err %v", data, err)
	}
	placed, err := os.ReadFile(filepath.Join(home.ToolbedDir(), "cache", "placed.json"))
	if err != nil || !strings.Contains(string(placed), `"name": "trebi"`) && !strings.Contains(string(placed), `"name":"trebi"`) {
		t.Fatalf("placed.json = %s err %v", placed, err)
	}

	// Claude Desktop gets the stdio bridge.
	desktopDir := claudeDesktopDir(t, user)
	if err := os.MkdirAll(desktopDir, 0o750); err != nil {
		t.Fatal(err)
	}
	code, body, _ = doJSON(t, "POST", base+"/v1/mcp/clients/claude-desktop/add", nil)
	if code != 200 || body["restart"] != true || body["local"] != true {
		t.Fatalf("add claude-desktop: %d %v", code, body)
	}
	desktop := filepath.Join(desktopDir, "claude_desktop_config.json")
	raw, err := os.ReadFile(desktop)
	if err != nil {
		t.Fatal(err)
	}
	var ddoc struct {
		MCPServers map[string]struct {
			Command string   `json:"command"`
			Args    []string `json:"args"`
		} `json:"mcpServers"`
	}
	if err := json.Unmarshal(raw, &ddoc); err != nil {
		t.Fatalf("desktop config %s: %v", raw, err)
	}
	entry := ddoc.MCPServers["trebi"]
	if filepath.Base(entry.Command) != "toolbed" || strings.Join(entry.Args, " ") != "mcp connect trebi" {
		t.Fatalf("claude desktop entry = %+v (%s)", entry, raw)
	}
	if code, body, _ := doJSON(t, "POST", base+"/v1/mcp/clients/claude/add", nil); code != 200 || body["already"] != true || body["local"] != true {
		t.Fatalf("repeat add claude with another user entry: %d %v", code, body)
	}
	_, clientList, _ := doJSON(t, "GET", base+"/v1/mcp/clients", nil)
	for _, r := range clientList["clients"].([]any) {
		row, _ := r.(map[string]any)
		if row["client"] == "claude" && (row["local"] != true || row["added"] != true) {
			t.Fatalf("claude row with another user entry: %v", row)
		}
	}

	// Cursor is not a toolbed target: add gives validation and its row holds
	// the block to copy.
	code, body, _ = doJSON(t, "POST", base+"/v1/mcp/clients/cursor/add", nil)
	if code != 400 || errCode(body) != "validation" {
		t.Fatalf("cursor add: %d %v", code, body)
	}
	_, list, _ := doJSON(t, "GET", base+"/v1/mcp/clients", nil)
	found := false
	for _, r := range list["clients"].([]any) {
		row, _ := r.(map[string]any)
		if row["client"] != "cursor" {
			continue
		}
		found = true
		if row["can_add"] != false {
			t.Fatalf("cursor can_add: %v", row)
		}
		if entry, _ := row["entry"].(string); !strings.Contains(entry, base+"/mcp") || !strings.Contains(entry, `"mcpServers"`) {
			t.Fatalf("cursor copy block: %v", row)
		}
	}
	if !found {
		t.Fatal("cursor row missing")
	}
}

func TestMCPAddOverMCP(t *testing.T) {
	_ = mcpHome(t)
	srv, base := startTestServerOpts(t, api.Options{})
	in := map[string]any{"client": "cursor"}

	res, text := mcpCall(t, mcpSession(t, base), "system", "mcp_add", in)
	if !res.IsError || strings.Contains(text, "only on this machine") || !strings.Contains(text, "validation") {
		t.Fatalf("loopback: %v %s", res.IsError, text)
	}
	res, text = mcpCall(t, mcpSession(t, base), "system", "mcp_clients", nil)
	mcpOK(t, "system.mcp_clients", res, text)

	cs := remoteSession(t, srv, remoteTransport{scope: fullScope})
	res, text = mcpCall(t, cs, "system", "mcp_add", in)
	if !res.IsError || !strings.Contains(text, "remote connection cannot") {
		t.Fatalf("remote: %v %s", res.IsError, text)
	}
}

func mcpHome(t *testing.T) string {
	t.Helper()
	user := filepath.Join(t.TempDir(), "home")
	t.Setenv("HOME", user)
	if err := os.MkdirAll(filepath.Join(user, ".claude"), 0o755); err != nil {
		t.Fatal(err)
	}
	return user
}

func claudeDesktopDir(t *testing.T, user string) string {
	t.Helper()
	switch runtime.GOOS {
	case "windows":
		base := filepath.Join(user, "AppData", "Roaming")
		t.Setenv("APPDATA", base)
		return filepath.Join(base, "Claude")
	case "darwin":
		return filepath.Join(user, "Library", "Application Support", "Claude")
	default:
		base := filepath.Join(user, ".config")
		t.Setenv("XDG_CONFIG_HOME", base)
		return filepath.Join(base, "Claude")
	}
}
