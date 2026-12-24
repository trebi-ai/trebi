package harness

import (
	"os"
	"path/filepath"
	"testing"
)

func TestMCPFingerprint_StripsQuery(t *testing.T) {
	fp := MCPFingerprint("http", "", nil, "https://example.com/mcp?api_key=secret")
	if fp != "http:https://example.com/mcp" {
		t.Fatalf("fp %q", fp)
	}
}

func write(t *testing.T, path, body string) {
	t.Helper()
	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path, []byte(body), 0o644); err != nil {
		t.Fatal(err)
	}
}
