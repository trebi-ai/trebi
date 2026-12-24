package agentcli

import (
	"context"
	"fmt"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"time"

	config "github.com/trebi-ai/trebi/internal/config"
	"github.com/trebi-ai/trebi/internal/harness"
	"github.com/trebi-ai/trebi/internal/home"
)

// CursorAgentBinary is the primary PATH name for the Cursor Agent CLI.
// Trebi tool identity is Cursor ("cursor") — defined in tool.go.
const CursorAgentBinary = "cursor-agent"

type cursorTool struct{ harnessHome }

func (cursorTool) Name() string { return Cursor }

func (cursorTool) Match(command string) bool {
	fields := strings.Fields(command)
	if len(fields) == 0 {
		return false
	}
	base := fields[0]
	if i := strings.LastIndex(base, "/"); i >= 0 {
		base = base[i+1:]
	}
	base = strings.TrimSuffix(base, ".exe")
	// Match cursor-agent (vendor) and bare "cursor" (trebi store / pin name).
	// Do not match bare "agent" — too ambiguous with other tools.
	return base == CursorAgentBinary || base == Cursor
}

func (t cursorTool) PrepareLaunch(command string) LaunchPlan {
	cmd := injectCursorFlags(normalizeCursorCommand(command))
	sid := createCursorChat()
	if sid != "" {
		cmd = StripFlags(cmd, "--resume", "--continue")
		cmd = AppendFlags(cmd, []string{"--resume", sid})
	}
	return planWithSession(cmd, sid, t.launchEnv())
}

func (t cursorTool) PrepareResume(command, sessionID string) (LaunchPlan, error) {
	if sessionID == "" {
		return LaunchPlan{}, fmt.Errorf("no session ID available for cursor resume")
	}
	base := StripFlags(normalizeCursorCommand(command), "--resume", "--continue")
	base = injectCursorFlags(base)
	cmd := AppendFlags(base, []string{"--resume", sessionID})
	return LaunchPlan{Command: cmd, SessionID: sessionID, Env: t.launchEnv()}, nil
}

// normalizeCursorCommand rewrites trebi/tool-id "cursor" to the vendor agent CLI.
// macOS Cursor.app also installs /usr/local/bin/cursor (VS Code `code` shim); using
// that for resume/launch opens the editor, not the agent. Prefer an absolute
// agent path from findCursorBinary; else bare "cursor-agent".
func normalizeCursorCommand(command string) string {
	fields := strings.Fields(command)
	if len(fields) == 0 {
		return command
	}
	base := fields[0]
	name := base
	if i := strings.LastIndex(base, "/"); i >= 0 {
		name = base[i+1:]
	}
	name = strings.TrimSuffix(name, ".exe")
	if name != Cursor {
		return command
	}
	// Absolute store pin named "cursor" (trebi copies the agent there) — keep.
	if strings.Contains(base, string(os.PathSeparator)) && !isCursorIDEBinary(base) {
		return command
	}
	if bin := findCursorBinary(); bin != "" {
		fields[0] = bin
		return strings.Join(fields, " ")
	}
	fields[0] = CursorAgentBinary
	return strings.Join(fields, " ")
}

// injectCursorFlags adds --trust when missing so unattended launches skip the
// workspace-trust prompt. Approval policy lives in harness cli-config.json.
func injectCursorFlags(command string) string {
	if !strings.Contains(command, "--trust") {
		command = AppendFlags(command, []string{"--trust"})
	}
	return command
}

// createCursorChatTimeout bounds create-chat; the vendor CLI has been observed
// to hang when CURSOR_CONFIG_DIR is a fresh harness tree.
const createCursorChatTimeout = 8 * time.Second

// createCursorChat runs `cursor-agent create-chat` for a known-upfront session id.
// Best-effort with a hard timeout: empty string on any failure.
//
// Note: create-chat hangs under a fresh CURSOR_CONFIG_DIR, so this deliberately
// runs against the default profile; the chat id is server-side and --resume
// still works when the agent later launches with harness isolation.
func createCursorChat() string {
	bin := findCursorBinary()
	if bin == "" {
		return ""
	}
	ctx, cancel := context.WithTimeout(context.Background(), createCursorChatTimeout)
	defer cancel()
	cmd := exec.CommandContext(ctx, bin, "create-chat")
	out, err := cmd.CombinedOutput()
	if err != nil {
		return ""
	}
	id := strings.TrimSpace(string(out))
	// create-chat prints a bare UUID.
	if len(id) < 8 || strings.ContainsAny(id, " \n\t") {
		// Take first line if multi-line noise.
		if i := strings.IndexAny(id, "\n\r"); i >= 0 {
			id = strings.TrimSpace(id[:i])
		}
	}
	if len(id) < 8 {
		return ""
	}
	return id
}

// findCursorBinary returns an absolute path to the Cursor Agent CLI (not the IDE).
func findCursorBinary() string {
	if p, err := exec.LookPath(CursorAgentBinary); err == nil {
		return p
	}
	// Store pin path (trebi ensure); prefer cursor-agent name, then store "cursor" copy.
	current := config.ToolCurrentLink(Cursor)
	for _, c := range []string{
		filepath.Join(current, "bin", CursorAgentBinary),
		filepath.Join(current, "bin", Cursor),
		filepath.Join(current, CursorAgentBinary),
		filepath.Join(current, Cursor),
	} {
		if st, err := os.Stat(c); err == nil && !st.IsDir() {
			if abs, err := filepath.Abs(c); err == nil {
				return abs
			}
			return c
		}
	}
	// Last resort: PATH "cursor" only when it is not Cursor.app's editor shim.
	if p, err := exec.LookPath(Cursor); err == nil && !isCursorIDEBinary(p) {
		return p
	}
	return ""
}

// isCursorIDEBinary reports whether path is Cursor.app's editor CLI (code shim),
// which must never be used as the agent binary.
func isCursorIDEBinary(path string) bool {
	if path == "" {
		return false
	}
	resolved := path
	if r, err := filepath.EvalSymlinks(path); err == nil {
		resolved = r
	}
	if strings.Contains(resolved, "Cursor.app") {
		return true
	}
	// Unresolved or non-app layouts still look like the VS Code `code` binary.
	base := filepath.Base(resolved)
	if base == "code" || base == "code.cmd" {
		return true
	}
	return false
}

func (cursorTool) IsReady(screen string) bool {
	if IsAuthBlocker(screen) || IsLimitBlocker(screen) {
		return false
	}
	// Idle composer placeholders (goldens: testdata/screens/cursor/startup).
	// Fresh session: "→ Plan, search, build anything"
	// After a turn: "→ Add a follow-up"
	if strings.Contains(screen, "→ Plan, search, build anything") ||
		strings.Contains(screen, "→ Add a follow-up") {
		return true
	}
	// Typed-into but not yet submitted, or minor placeholder variants: header +
	// input arrow + model footer.
	if strings.Contains(screen, "Cursor Agent") &&
		strings.Contains(screen, "→ ") &&
		(strings.Contains(screen, "Run Everything") || strings.Contains(screen, "Auto")) {
		return true
	}
	return false
}

func (cursorTool) HandleStartup(screen string) []Action {
	// --trust usually skips this; keep Enter fallback for the real dialog chrome.
	// Avoid matching "--trust" in the launch command line still on-screen.
	flat := strings.ToLower(screen)
	if strings.Contains(flat, "do you trust") ||
		strings.Contains(flat, "trust this workspace") ||
		strings.Contains(flat, "trust this folder") {
		return []Action{TrustAction(screen)}
	}
	return nil
}

func (cursorTool) PostReadyDelay() time.Duration { return defaultPostReadyDelay }

func (cursorTool) ParseTranscript(r io.Reader) ([]Turn, error) { return unsupportedParse(r) }

func (cursorTool) TranscriptPath(home, workingDir, sessionID string) (string, error) {
	if sessionID == "" {
		return "", fmt.Errorf("no session id recorded")
	}
	// Prefer harness agent-transcripts: projects/<slug>/agent-transcripts/<sid>/<sid>.jsonl
	// Usage tokens are not embedded (interactive CLI); model comes from chat store.
	for _, base := range []string{
		os.Getenv("CURSOR_DATA_DIR"),
		os.Getenv("CURSOR_CONFIG_DIR"),
		config.HarnessDir(Cursor),
		filepath.Join(home, ".cursor"),
	} {
		if base == "" {
			continue
		}
		projects := filepath.Join(base, "projects")
		entries, err := os.ReadDir(projects)
		if err != nil {
			continue
		}
		target := sessionID + ".jsonl"
		for _, e := range entries {
			if !e.IsDir() {
				continue
			}
			p := filepath.Join(projects, e.Name(), "agent-transcripts", sessionID, target)
			if st, err := os.Stat(p); err == nil && !st.IsDir() {
				return p, nil
			}
		}
	}
	return "", ErrTranscriptUnsupported
}

func (cursorTool) Lifecycle() LifecycleAdapter { return cursorLifecycle{} }

// ClassifyScreen: busy when a turn is streaming; idle when the composer shows.
func (cursorTool) ClassifyScreen(screen string) ScreenClass {
	return classifyChrome(screen,
		[]string{"ctrl+c to stop", "Working", "Generating", "Thinking", "Esc to cancel"},
		[]string{"→ Plan, search, build anything", "→ Add a follow-up"},
	)
}

func (t cursorTool) launchEnv() map[string]string {
	t.tool = Cursor
	_, dir := t.prepare()
	return map[string]string{
		// Relocates cli-config.json + chats/projects under harness.
		"CURSOR_CONFIG_DIR": dir,
		// Keep data (projects/chats) with config so isolation is complete.
		"CURSOR_DATA_DIR": dir,
	}
}

// Minimal trebi-seeded cli-config for isolated CURSOR_CONFIG_DIR (unattended-friendly).
const cursorCLIConfigJSON = `{
  "version": 1,
  "editor": { "vimMode": false },
  "permissions": {
    "allow": [
      "Shell(*)",
      "Read(**)",
      "Write(**)",
      "WebFetch(*)",
      "Mcp(*:*)"
    ],
    "deny": []
  },
  "approvalMode": "unrestricted",
  "sandbox": {
    "mode": "disabled"
  },
  "notifications": false,
  "hints": false
}
`

// cursorLifecycle writes no hooks: Cursor reads them only from ~/.cursor, and
// Trebi leaves that file alone. The screen gives the end of a turn.
type cursorLifecycle struct{}

func (c cursorLifecycle) Install(trebiBase, binDir string) error {
	dir := home.HarnessDir(Cursor)
	return c.materialize(dir)
}

func (cursorLifecycle) materialize(dir string) error {
	if err := harness.EnsureDir(dir); err != nil {
		return err
	}
	// Seed cli-config only when missing so we don't clobber bridged/user-tuned prefs.
	cfgPath := filepath.Join(dir, "cli-config.json")
	if _, err := os.Stat(cfgPath); os.IsNotExist(err) {
		if err := harness.WriteFileIfChanged(cfgPath, []byte(cursorCLIConfigJSON), 0644); err != nil {
			return err
		}
	}
	return nil
}
