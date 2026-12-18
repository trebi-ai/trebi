// Package mcpclient owns the table of AI apps that can use the Trebi MCP
// endpoint: the config block of each app, its add command, and the writer of
// its settings on this machine.
package mcpclient

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
)

// ID names one AI app.
type ID string

const (
	ClaudeDesktop   ID = "claude-desktop"
	Claude          ID = "claude"
	Codex           ID = "codex"
	Grok            ID = "grok"
	OpenCode        ID = "opencode"
	OpenCodeDesktop ID = "opencode-desktop"
	OpenCode2       ID = "opencode2"
	Cursor          ID = "cursor"
	VSCode          ID = "vscode"
	JSON            ID = "json"
)

var (
	ErrUnknownClient = errors.New("unknown client")
	ErrNoCommand     = errors.New("has no add command")
	ErrNoAdd         = errors.New("cannot be added by Trebi")
	ErrNotPresent    = errors.New("app is not on this machine")
	ErrJSONC         = errors.New("settings file has comments; Trebi does not rewrite it")
)

// OtherEntryError reports an entry of the user with the name trebi. Toolbed
// never replaces it.
type OtherEntryError struct{ Entry string }

func (e *OtherEntryError) Error() string {
	return "This app has its own entry with the name trebi. Remove it in the app, then add Trebi again."
}

// Status is the state of one app.
type Status struct {
	Client  ID     `json:"client"`
	Label   string `json:"label"`
	Present bool   `json:"present"`
	Added   bool   `json:"added"`
	Local   bool   `json:"local"`
	Entry   string `json:"entry"`
	CanAdd  bool   `json:"can_add"`
	Block   string `json:"block,omitempty"`
}

// Result is the answer of Add.
type Result struct {
	Status
	Already bool `json:"already"`
	// Restart is true for an app that reads its settings only at start.
	Restart bool `json:"restart"`
}

// Plan is what Add does: a command, or an entry that it merges into a file.
type Plan struct {
	Client ID       `json:"client"`
	Argv   []string `json:"argv,omitempty"`
	Path   string   `json:"path,omitempty"`
	Block  string   `json:"block,omitempty"`
}

// clientList is the order of the usage text.
//
//nolint:gochecknoglobals // fixed table
var clientList = []struct {
	id    ID
	label string
}{
	{ClaudeDesktop, "Claude Desktop"},
	{Claude, "Claude Code"},
	{Codex, "Codex"},
	{Grok, "Grok CLI"},
	{OpenCode, "OpenCode"},
	{OpenCodeDesktop, "OpenCode Desktop"},
	{OpenCode2, "OpenCode 2"},
	{Cursor, "Cursor"},
	{VSCode, "VS Code"},
	{JSON, "JSON"},
}

// ParseID checks the name of an app. An empty name is an error: the caller
// picks its own default.
func ParseID(s string) (ID, error) {
	for _, c := range clientList {
		if string(c.id) == s {
			return c.id, nil
		}
	}
	return "", fmt.Errorf("%w %q; use claude-desktop, claude, codex, grok, opencode, opencode-desktop, opencode2, cursor, vscode, or json", ErrUnknownClient, s)
}

// Label is the name that a person reads.
func (id ID) Label() string {
	for _, c := range clientList {
		if c.id == id {
			return c.label
		}
	}
	return string(id)
}

// Target is what an app needs to reach Trebi.
type Target struct {
	URL string
	// Exe is the absolute path of the trebi binary that a stdio entry runs.
	Exe string
}

const stableExe = "/usr/local/bin/trebi"

// RunningExe gives the path that a stdio entry runs: the stable link when it
// points at the running binary, else the path of the binary itself.
func RunningExe() (string, error) {
	exe, err := os.Executable()
	if err != nil {
		return "", err
	}
	return preferLink(exe, stableExe), nil
}

func preferLink(exe, link string) string {
	a, errA := filepath.EvalSymlinks(link)
	b, errB := filepath.EvalSymlinks(exe)
	if errA == nil && errB == nil && a == b {
		return link
	}
	return exe
}

// Block returns the config text of one app.
func (t Target) Block(id ID) (string, error) {
	switch id {
	case Codex, Grok:
		return fmt.Sprintf("[mcp_servers.trebi]\nurl = %q\n", t.URL), nil
	case ClaudeDesktop:
		if t.Exe == "" {
			return "", errors.New("claude-desktop needs the path of the trebi binary")
		}
		return t.jsonBlock(map[string]any{"mcpServers": map[string]any{"trebi": t.entry(id)}})
	case Claude, Cursor:
		return t.jsonBlock(map[string]any{"mcpServers": map[string]any{"trebi": t.entry(id)}})
	case OpenCode, OpenCodeDesktop:
		// OpenCode 1.x keys servers by name under "mcp".
		return t.jsonBlock(map[string]any{"mcp": map[string]any{"trebi": t.entry(id)}})
	case OpenCode2:
		// The 2.x beta writes "mcp.servers.<name>" and reads both shapes.
		return t.jsonBlock(map[string]any{"mcp": map[string]any{"servers": map[string]any{"trebi": t.entry(id)}}})
	case VSCode:
		return t.jsonBlock(map[string]any{"servers": map[string]any{"trebi": t.entry(id)}})
	case JSON:
		return t.jsonBlock(t.entry(id))
	}
	return "", fmt.Errorf("%w %q", ErrUnknownClient, string(id))
}

// AddCommand returns the add command of one app, argv style.
func (t Target) AddCommand(id ID) ([]string, error) {
	switch id {
	case Claude:
		return []string{"claude", "mcp", "add", "--transport", "http", "trebi", t.URL, "--scope", "user"}, nil
	case Codex:
		return []string{"codex", "mcp", "add", "trebi", "--url", t.URL}, nil
	case Grok:
		return []string{"grok", "mcp", "add", "trebi", t.URL}, nil
	case OpenCode2:
		// Non-interactive `mcp add` writes the global config; there is no --global flag.
		return []string{"opencode2", "mcp", "add", "trebi", "--url", t.URL}, nil
	case ClaudeDesktop, OpenCode, OpenCodeDesktop, Cursor, VSCode, JSON:
		return nil, fmt.Errorf("client %q %w; use trebi mcp config --client %[1]s", string(id), ErrNoCommand)
	}
	return nil, fmt.Errorf("%w %q", ErrUnknownClient, string(id))
}


// entry is the server entry that Trebi writes for one app.
func (t Target) entry(id ID) any {
	switch id {
	case ClaudeDesktop:
		return map[string]any{"command": t.Exe, "args": []string{"mcp", "serve"}}
	case Claude, VSCode:
		return map[string]any{"type": "http", "url": t.URL}
	case OpenCode, OpenCodeDesktop, OpenCode2:
		// A remote server defaults to OAuth auto-detection. Trebi has none.
		return map[string]any{"type": "remote", "url": t.URL, "oauth": false}
	}
	return map[string]any{"url": t.URL}
}

func (t Target) jsonBlock(v any) (string, error) {
	var buf bytes.Buffer
	enc := json.NewEncoder(&buf)
	enc.SetIndent("", "  ")
	enc.SetEscapeHTML(false)
	if err := enc.Encode(v); err != nil {
		return "", err
	}
	return buf.String(), nil
}
