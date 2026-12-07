package api_test

import (
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/trebi-ai/trebi/internal/api"
	"github.com/trebi-ai/trebi/internal/home"
	"github.com/trebi-ai/trebi/internal/mcpclient"
)

func TestMCPClientsRoute(t *testing.T) {
	_, base, _, apps := mcpClientsServer(t)
	if err := os.MkdirAll(filepath.Join(apps, "Claude.app"), 0o750); err != nil {
		t.Fatal(err)
	}
	// The test bind is ephemeral, so the config asks for port 0 too.
	cfg := filepath.Join(home.Base(), "config.yaml")
	if err := os.WriteFile(cfg, []byte("api:\n  port: 0\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	code, body, _ := doJSON(t, "GET", base+"/v1/mcp/clients", nil)
	if code != 200 {
		t.Fatalf("status %d %v", code, body)
	}
	rows, _ := body["clients"].([]any)
	if len(rows) != 6 {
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

	// The config names a wider bind. The bind stays on loopback until a restart.
	if err := os.WriteFile(cfg, []byte("api:\n  host: 0.0.0.0\n  port: 0\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	_, body, _ = doJSON(t, "GET", base+"/v1/mcp/clients", nil)
	n, _ = body["network"].(map[string]any)
	if n["on"] != false || n["configured"] != true || n["restart_needed"] != true {
		t.Errorf("pending network: %v", n)
	}
}

func TestMCPClientAddEmits(t *testing.T) {
	_, base, userHome, apps := mcpClientsServer(t)
	if code, body, _ := doJSON(t, "POST", base+"/v1/mcp/clients/claude-desktop/add", nil); code != 404 || errCode(body) != "not_found" {
		t.Fatalf("no app: %d %v", code, body)
	}
	if err := os.MkdirAll(filepath.Join(apps, "Claude.app"), 0o750); err != nil {
		t.Fatal(err)
	}
	code, body, _ := doJSON(t, "POST", base+"/v1/mcp/clients/claude-desktop/add", nil)
	if code != 200 || body["restart"] != true || body["local"] != true || body["already"] != false {
		t.Fatalf("add: %d %v", code, body)
	}
	file := filepath.Join(userHome, "Library", "Application Support", "Claude", "claude_desktop_config.json")
	if b, err := os.ReadFile(file); err != nil || !strings.Contains(string(b), `"serve"`) {
		t.Fatalf("settings file: %v %s", err, b)
	}
	frames := collectBus(t, base, "system.mcp_client_added", busWait)
	if n := countTopic(frames, "system.mcp_client_added"); n != 1 {
		t.Fatalf("system.mcp_client_added count = %d, want 1", n)
	}
	if attrs, _ := frames[0]["attrs"].(map[string]any); attrs["client"] != "claude-desktop" {
		t.Errorf("frame: %v", frames[0])
	}
	// A repeat changes nothing and emits nothing more.
	if code, body, _ := doJSON(t, "POST", base+"/v1/mcp/clients/claude-desktop/add", nil); code != 200 || body["already"] != true {
		t.Fatalf("repeat: %d %v", code, body)
	}
	if code, body, _ := doJSON(t, "POST", base+"/v1/mcp/clients/nano/add", nil); code != 400 || errCode(body) != "validation" {
		t.Fatalf("unknown client: %d %v", code, body)
	}
}

func TestMCPClientAddOtherEntry(t *testing.T) {
	_, base, userHome, apps := mcpClientsServer(t)
	dir := filepath.Join(userHome, "Library", "Application Support", "Claude")
	if err := os.MkdirAll(dir, 0o750); err != nil {
		t.Fatal(err)
	}
	if err := os.MkdirAll(apps, 0o750); err != nil {
		t.Fatal(err)
	}
	file := filepath.Join(dir, "claude_desktop_config.json")
	if err := os.WriteFile(file, []byte(`{"mcpServers":{"trebi":{"command":"/old/trebi","args":["x"]}}}`), 0o600); err != nil {
		t.Fatal(err)
	}
	code, body, _ := doJSON(t, "POST", base+"/v1/mcp/clients/claude-desktop/add", nil)
	details, _ := body["error"].(map[string]any)["details"].(map[string]any)
	if code != 409 || errCode(body) != "conflict" || details["entry"] != "/old/trebi x" {
		t.Fatalf("other entry: %d %v", code, body)
	}
	if code, body, _ := doJSON(t, "POST", base+"/v1/mcp/clients/claude-desktop/add", map[string]any{"replace": true}); code != 200 || body["local"] != true {
		t.Fatalf("replace: %d %v", code, body)
	}
}

// TestMCPAddOverMCP checks who may reach system.mcp_add. Cursor has no add,
// so a call that passes the gate ends in a validation error and writes nothing.
func TestMCPAddOverMCP(t *testing.T) {
	srv, base, _, _ := mcpClientsServer(t)
	in := map[string]any{"client": "cursor"}

	// A person or the assistant on loopback passes: the /mcp request keeps
	// its loopback mark through the tool dispatch.
	res, text := mcpCall(t, mcpSession(t, base), "system", "mcp_add", in)
	if !res.IsError || strings.Contains(text, "only on this machine") || !strings.Contains(text, "validation") {
		t.Fatalf("loopback: %v %s", res.IsError, text)
	}
	res, text = mcpCall(t, mcpSession(t, base), "system", "mcp_clients", nil)
	mcpOK(t, "system.mcp_clients", res, text)

	// A remote client is refused before the handler runs.
	cs := remoteSession(t, srv, remoteTransport{scope: fullScope})
	res, text = mcpCall(t, cs, "system", "mcp_add", in)
	if !res.IsError || !strings.Contains(text, "remote connection cannot") {
		t.Fatalf("remote: %v %s", res.IsError, text)
	}
}

// mcpClientsServer starts a server whose installer works on a temporary
// home and a temporary apps folder. It never reaches a real app.
func mcpClientsServer(t *testing.T) (srv *api.Server, base, userHome, apps string) {
	t.Helper()
	d := t.TempDir()
	userHome, apps = filepath.Join(d, "home"), filepath.Join(d, "apps")
	in := mcpclient.NewInstaller(mcpclient.Options{Home: userHome, AppsDir: apps, ConfigHome: filepath.Join(d, "xdg")})
	srv, base = startTestServerOpts(t, api.Options{MCPClients: in})
	return srv, base, userHome, apps
}
