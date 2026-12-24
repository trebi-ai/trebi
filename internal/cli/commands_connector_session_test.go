package cli

import (
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/trebi-ai/trebi/internal/hometest"

	"github.com/trebi-ai/trebi/internal/connectors/protocol"
	"github.com/trebi-ai/trebi/internal/connectors/protocol/fakeadapter"
	"github.com/trebi-ai/trebi/internal/visor"
)

// TestMain lets the test binary run as a fake adapter for the local
// conformance check, or as the holder of a visor session.
func TestMain(m *testing.M) {
	if fakeadapter.Enabled() {
		os.Exit(fakeadapter.Main())
	}
	if code, ok := visor.Hold(os.Args); ok {
		os.Exit(code)
	}
	hometest.Main(m)
}

func TestConnectorConformanceStrict(t *testing.T) {
	for _, tc := range []struct {
		name   string
		stderr []string
		strict bool
		fail   bool
	}{
		{"stamped", []string{"2026/11/17 11:28:54 WARN x"}, false, false},
		{"stamped strict", []string{"2026/11/17 11:28:54 WARN x"}, true, true},
		{"clean strict", nil, true, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			dir := t.TempDir()
			sb := &fakeadapter.Sandbox{
				Result: protocol.InitializeResult{
					Features: []string{"rooms.list"}, Events: []protocol.EventDecl{{Type: "message"}},
				},
				Methods:   []protocol.LoginMethod{{ID: "qr", Type: protocol.LoginPhone, Available: true}},
				Rooms:     []protocol.Room{{ID: "r1"}},
				Reference: true,
				Stderr:    tc.stderr,
			}
			path := filepath.Join(dir, "sandbox.json")
			if err := sb.WriteFile(path); err != nil {
				t.Fatal(err)
			}
			command := fakeadapter.Env + "=sandbox:" + path + " " + `"` + os.Args[0] + `"`
			manifestYAML := `schema: trebi-connector/1
name: chat
title: Chat
description: A test chat.
version: 1.0.0
setup:
  login: [{id: qr, type: phone}]
events:
  protocol: trebi-connector/1
  command: '` + command + `'
  types: [{type: message}]
channel:
  features: [rooms.list]
`
			if err := os.WriteFile(filepath.Join(dir, "trebi-connector.yaml"), []byte(manifestYAML), 0o644); err != nil {
				t.Fatal(err)
			}
			args := []string{"connector", "conformance", "--manifest", dir, "--suite", "protocol", "--room", "r1"}
			if tc.strict {
				args = append(args, "--strict")
			}
			out, err := runCLI(t, nil, args...)
			if (err != nil) != tc.fail {
				t.Fatalf("err = %v, want fail %v\n%s", err, tc.fail, out)
			}
			if tc.stderr != nil != statusColumn(out, "warn") {
				t.Fatalf("warn row mismatch:\n%s", out)
			}
		})
	}
}

// statusColumn reports whether a row of the conformance table has status in
// its Status column.
func statusColumn(out, status string) bool {
	for _, line := range strings.Split(out, "\n") {
		cells := strings.Split(line, "│")
		if len(cells) > 4 && strings.TrimSpace(cells[3]) == status {
			return true
		}
	}
	return false
}
