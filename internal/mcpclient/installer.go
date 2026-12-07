package mcpclient

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"time"

	"github.com/BurntSushi/toml"
)

var (
	ErrNoAdd      = errors.New("cannot be added by Trebi")
	ErrNotPresent = errors.New("app is not on this machine")
	ErrJSONC      = errors.New("settings file has comments; Trebi does not rewrite it")
)

// OtherEntryError reports a trebi entry that points somewhere else.
type OtherEntryError struct{ Entry string }

func (e *OtherEntryError) Error() string {
	return fmt.Sprintf("this app already has a Trebi entry: %s", e.Entry)
}

// CommandError reports an add command that failed.
type CommandError struct {
	Argv   []string
	Output string
}

func (e *CommandError) Error() string {
	return fmt.Sprintf("%s failed: %s", strings.Join(e.Argv, " "), strings.TrimSpace(e.Output))
}

type locator interface{ Locate(name string) string }

// Options are the fixed inputs of an Installer. The caller reads the
// environment once.
type Options struct {
	Home string
	// ConfigHome is XDG_CONFIG_HOME; empty means Home/.config.
	ConfigHome string
	// AppsDir holds the app bundles; empty means /Applications.
	AppsDir string
	// Path is the PATH of child processes.
	Path    string
	Locator locator
}

// Installer reads and writes the settings of the AI apps on this machine.
type Installer struct {
	o   Options
	log *slog.Logger
}

func NewInstaller(o Options) *Installer {
	if o.AppsDir == "" {
		o.AppsDir = "/Applications"
	}
	if o.ConfigHome == "" {
		o.ConfigHome = filepath.Join(o.Home, ".config")
	}
	return &Installer{o: o, log: slog.Default().With("source", "mcp_clients")}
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

// listed are the apps that List reports.
//
//nolint:gochecknoglobals // fixed table
var listed = []ID{ClaudeDesktop, Claude, Codex, Grok, OpenCode, OpenCodeDesktop}

// List reads the settings files. It never runs a vendor program.
func (i *Installer) List(_ context.Context, t Target) []Status {
	out := make([]Status, 0, len(listed))
	for _, id := range listed {
		out = append(out, i.status(id, t))
	}
	return out
}

// Plan says what Add does for one app. It runs nothing.
func (i *Installer) Plan(id ID, t Target) (Plan, error) {
	switch id {
	case Claude, Codex, Grok, OpenCode2:
		argv, err := t.AddCommand(id)
		return Plan{Client: id, Argv: argv}, err
	case ClaudeDesktop, OpenCode, OpenCodeDesktop:
		block, err := t.Block(id)
		return Plan{Client: id, Path: i.settingsPath(id), Block: block}, err
	case Cursor, VSCode, JSON:
		return Plan{}, fmt.Errorf("client %q %w; use trebi mcp config --client %[1]s", string(id), ErrNoAdd)
	}
	return Plan{}, fmt.Errorf("%w %q", ErrUnknownClient, string(id))
}

// Add puts the trebi entry into the settings of one app. An entry that
// points at another address needs replace.
func (i *Installer) Add(ctx context.Context, id ID, t Target, replace bool) (Result, error) {
	plan, err := i.Plan(id, t)
	if err != nil {
		return Result{}, err
	}
	st := i.status(id, t)
	missing := !st.Present
	if plan.Argv != nil {
		missing = i.binary(plan.Argv[0]) == ""
	}
	if missing {
		return Result{}, fmt.Errorf("install %s first: %w", id.Label(), ErrNotPresent)
	}
	if st.Local {
		return Result{Status: st, Already: true}, nil
	}
	if st.Added && !replace {
		return Result{}, &OtherEntryError{Entry: st.Entry}
	}
	if plan.Argv != nil {
		if st.Added {
			if rm := t.removeCommand(id); rm != nil {
				if err := i.run(ctx, rm); err != nil {
					return Result{}, err
				}
			}
		}
		err = i.run(ctx, plan.Argv)
	} else {
		err = i.writeEntry(id, t)
	}
	if err != nil {
		return Result{}, err
	}
	i.log.Info("mcp_clients.added", "client", string(id))
	return Result{
		Status:  i.status(id, t),
		Restart: id == ClaudeDesktop || id == OpenCode || id == OpenCodeDesktop,
	}, nil
}

func (i *Installer) status(id ID, t Target) Status {
	s := Status{Client: id, Label: id.Label(), Present: i.present(id), CanAdd: true}
	if m, ok := i.serverEntry(id); ok {
		s.Added = true
		s.Entry, s.Local = describeEntry(m, t)
	}
	return s
}

// binary is the program of a command app, or "".
func (i *Installer) binary(name string) string {
	if i.o.Locator != nil {
		if p := i.o.Locator.Locate(name); p != "" {
			return p
		}
	}
	// Installers of these apps use a folder that the service PATH lacks.
	var dir string
	switch name {
	case "grok":
		dir = ".grok"
	case "opencode":
		dir = ".opencode"
	default:
		return ""
	}
	p := filepath.Join(i.o.Home, dir, "bin", name)
	if st, err := os.Stat(p); err == nil && !st.IsDir() {
		return p
	}
	return ""
}

func (i *Installer) present(id ID) bool {
	switch id {
	case ClaudeDesktop:
		return isDir(filepath.Join(i.o.AppsDir, "Claude.app")) || isDir(filepath.Dir(i.settingsPath(id)))
	case Claude:
		_, err := os.Stat(i.settingsPath(id))
		return i.binary("claude") != "" || err == nil || isDir(filepath.Join(i.o.Home, ".claude"))
	case Codex:
		return i.binary("codex") != "" || isDir(filepath.Join(i.o.Home, ".codex"))
	case Grok:
		return i.binary("grok") != "" || isDir(filepath.Join(i.o.Home, ".grok"))
	case OpenCode:
		return i.binary("opencode") != "" || isDir(filepath.Dir(i.settingsPath(id)))
	case OpenCodeDesktop:
		return isDir(filepath.Join(i.o.AppsDir, "OpenCode.app"))
	case OpenCode2:
		return i.binary("opencode2") != ""
	}
	return false
}

// settingsPath is the user-scope settings file of an app, or "".
func (i *Installer) settingsPath(id ID) string {
	switch id {
	case ClaudeDesktop:
		return filepath.Join(i.o.Home, "Library", "Application Support", "Claude", "claude_desktop_config.json")
	case Claude:
		return filepath.Join(i.o.Home, ".claude.json")
	case Codex:
		return filepath.Join(i.o.Home, ".codex", "config.toml")
	case Grok:
		return filepath.Join(i.o.Home, ".grok", "config.toml")
	case OpenCode, OpenCodeDesktop:
		return filepath.Join(i.o.ConfigHome, "opencode", "opencode.json")
	}
	return ""
}

// serverEntry reads the trebi entry from the settings file of an app.
func (i *Installer) serverEntry(id ID) (map[string]any, bool) {
	path := i.settingsPath(id)
	if path == "" {
		return nil, false
	}
	b, err := os.ReadFile(path)
	if err != nil {
		return nil, false
	}
	var tree map[string]any
	if id == Codex || id == Grok {
		_, err = toml.Decode(string(b), &tree)
		if err == nil {
			return digEntry(tree, []string{"mcp_servers", "trebi"})
		}
	} else if err = json.Unmarshal(b, &tree); err == nil {
		for _, p := range entryPaths(id) {
			if m, ok := digEntry(tree, p); ok {
				return m, true
			}
		}
		return nil, false
	}
	i.log.Debug("mcp_clients.read_failed", "client", string(id), "err", err)
	return nil, false
}

func (i *Installer) run(ctx context.Context, argv []string) error {
	bin := i.binary(argv[0])
	ctx, cancel := context.WithTimeout(ctx, 30*time.Second)
	defer cancel()
	cmd := exec.CommandContext(ctx, bin, argv[1:]...) //nolint:gosec // argv comes from a fixed client table
	path := i.o.Path
	if path != "" {
		path = filepath.Dir(bin) + string(os.PathListSeparator) + path
		cmd.Env = append(os.Environ(), "PATH="+path)
	}
	out, err := cmd.CombinedOutput()
	if err != nil {
		i.log.Warn("mcp_clients.command_failed", "client", argv[0], "err", err)
		return &CommandError{Argv: argv, Output: string(out)}
	}
	return nil
}

// writeEntry merges the trebi entry into the JSON settings file of an app.
// It keeps every other key and server.
func (i *Installer) writeEntry(id ID, t Target) error {
	path := i.settingsPath(id)
	if resolved, err := filepath.EvalSymlinks(path); err == nil {
		path = resolved
	}
	doc, old, err := readSettings(path, id != ClaudeDesktop)
	if err != nil {
		return err
	}
	keys := entryPaths(id)[0]
	for _, p := range entryPaths(id) {
		if hasRaw(doc, p) {
			keys = p
		}
	}
	if err := setRaw(doc, keys, t.entry(id)); err != nil {
		return fmt.Errorf("write %s: %w", path, err)
	}
	out, err := marshal(doc, "  ")
	if err != nil {
		return err
	}
	mode := os.FileMode(0o600)
	if st, err := os.Stat(path); err == nil {
		mode = st.Mode().Perm()
		if id == ClaudeDesktop {
			if err := backupOnce(path, old, mode); err != nil {
				return err
			}
		}
	}
	return replaceFile(path, append(out, '\n'), mode)
}

func isDir(p string) bool {
	st, err := os.Stat(p)
	return err == nil && st.IsDir()
}

// entryPaths are the key paths of the trebi entry in a JSON settings file.
func entryPaths(id ID) [][]string {
	switch id {
	case ClaudeDesktop, Claude:
		return [][]string{{"mcpServers", "trebi"}}
	case OpenCode, OpenCodeDesktop:
		return [][]string{{"mcp", "trebi"}, {"mcp", "servers", "trebi"}}
	}
	return nil
}

func digEntry(tree map[string]any, path []string) (map[string]any, bool) {
	cur := tree
	for n, k := range path {
		v, ok := cur[k].(map[string]any)
		if !ok {
			return nil, false
		}
		if n == len(path)-1 {
			return v, true
		}
		cur = v
	}
	return nil, false
}

// describeEntry gives the address of an entry and whether it points at t.
func describeEntry(m map[string]any, t Target) (entry string, local bool) {
	if u, ok := m["url"].(string); ok {
		return u, u == t.URL
	}
	var parts []string
	switch c := m["command"].(type) {
	case string:
		parts = append(parts, c)
	case []any:
		for _, v := range c {
			if s, ok := v.(string); ok {
				parts = append(parts, s)
			}
		}
	}
	if args, ok := m["args"].([]any); ok {
		for _, v := range args {
			if s, ok := v.(string); ok {
				parts = append(parts, s)
			}
		}
	}
	n := len(parts)
	return strings.Join(parts, " "), n >= 2 && parts[n-2] == "mcp" && parts[n-1] == "serve"
}

// backupOnce keeps the first copy of a settings file next to it.
func backupOnce(path string, content []byte, mode os.FileMode) error {
	bak := path + ".trebi.bak"
	if _, err := os.Stat(bak); err == nil {
		return nil
	}
	if err := os.WriteFile(bak, content, mode); err != nil {
		return fmt.Errorf("write %s: %w", bak, err)
	}
	return nil
}

// hasRaw reports whether an object holds a value at path.
func hasRaw(doc map[string]json.RawMessage, path []string) bool {
	cur := doc
	for n, k := range path {
		raw, ok := cur[k]
		if !ok {
			return false
		}
		if n == len(path)-1 {
			return true
		}
		cur = nil
		if json.Unmarshal(raw, &cur) != nil {
			return false
		}
	}
	return false
}

// setRaw sets the value at path and keeps every sibling key.
func setRaw(doc map[string]json.RawMessage, path []string, v any) error {
	if len(path) > 1 {
		sub := map[string]json.RawMessage{}
		if raw, ok := doc[path[0]]; ok {
			if err := json.Unmarshal(raw, &sub); err != nil {
				return fmt.Errorf("%q is not an object: %w", path[0], err)
			}
		}
		if err := setRaw(sub, path[1:], v); err != nil {
			return err
		}
		v = sub
	}
	b, err := marshal(v, "")
	if err != nil {
		return err
	}
	doc[path[0]] = b
	return nil
}

// marshal encodes v without HTML escapes, so a URL keeps its ampersands.
func marshal(v any, indent string) ([]byte, error) {
	var buf bytes.Buffer
	enc := json.NewEncoder(&buf)
	enc.SetIndent("", indent)
	enc.SetEscapeHTML(false)
	if err := enc.Encode(v); err != nil {
		return nil, err
	}
	return bytes.TrimSpace(buf.Bytes()), nil
}

// readSettings loads a JSON settings file. A missing file is an empty
// document. A missing file with a .jsonc twin is an error when jsonc is set.
func readSettings(path string, jsonc bool) (doc map[string]json.RawMessage, raw []byte, err error) {
	raw, err = os.ReadFile(path)
	switch {
	case errors.Is(err, os.ErrNotExist):
		if _, jerr := os.Stat(path + "c"); jsonc && jerr == nil {
			return nil, nil, fmt.Errorf("%s: %w", path+"c", ErrJSONC)
		}
		raw = nil
	case err != nil:
		return nil, nil, fmt.Errorf("read %s: %w", path, err)
	}
	doc = map[string]json.RawMessage{}
	if len(bytes.TrimSpace(raw)) > 0 {
		if err := json.Unmarshal(raw, &doc); err != nil {
			return nil, nil, fmt.Errorf("read %s: %w", path, err)
		}
	}
	return doc, raw, nil
}

// replaceFile writes a temporary file beside path and renames it over path.
func replaceFile(path string, data []byte, mode os.FileMode) error {
	if err := os.MkdirAll(filepath.Dir(path), 0o750); err != nil {
		return err
	}
	tmp := path + ".trebi.tmp"
	if err := os.WriteFile(tmp, data, mode); err != nil {
		return fmt.Errorf("write %s: %w", tmp, err)
	}
	if err := os.Chmod(tmp, mode); err != nil {
		_ = os.Remove(tmp) //nolint:errcheck // best-effort cleanup after a failed write
		return err
	}
	if err := os.Rename(tmp, path); err != nil {
		_ = os.Remove(tmp) //nolint:errcheck // best-effort cleanup after a failed write
		return fmt.Errorf("write %s: %w", path, err)
	}
	return nil
}
