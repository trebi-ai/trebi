package harness

import (
	"os"
	"path/filepath"
	"testing"

	tbh "github.com/trebi-ai/agent-toolbed/harness"
)

func write(t *testing.T, path, body string) {
	t.Helper()
	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path, []byte(body), 0o644); err != nil {
		t.Fatal(err)
	}
}

func TestMCPFingerprint_StripsQuery(t *testing.T) {
	fp := MCPFingerprint("http", "", nil, "https://example.com/mcp?api_key=secret")
	if fp != "http:https://example.com/mcp" {
		t.Fatalf("fp %q", fp)
	}
}

func TestFromFoundMCP(t *testing.T) {
	got := FromFoundMCP([]tbh.FoundMCP{
		{Harness: tbh.Claude, File: "/home/u/.claude.json", Name: "sling", Command: "sling", Args: []string{"serve", "mcp"}},
		{Harness: tbh.Claude, File: "/home/u/.claude.json", Name: "toolbed-entry", URL: "https://example.com/mcp", Owned: true},
	}, nil)
	if len(got) != 2 {
		t.Fatalf("servers = %+v", got)
	}
	byName := map[string]MCPServer{}
	for _, s := range got {
		byName[s.Name] = s
	}
	sling := byName["sling"]
	if sling.Transport != "stdio" || sling.Command != "sling serve mcp" || sling.Fingerprint != "stdio:sling serve mcp" {
		t.Fatalf("sling %+v", sling)
	}
	if len(sling.Origins) != 1 || sling.Origins[0].Kind != "user" {
		t.Fatalf("origins %+v", sling.Origins)
	}
	if srv := byName["toolbed-entry"]; srv.Transport != "http" || srv.Fingerprint != "http:https://example.com/mcp" ||
		len(srv.Origins) != 1 || srv.Origins[0].Kind != "toolbed" {
		t.Fatalf("toolbed entry %+v", srv)
	}
}
