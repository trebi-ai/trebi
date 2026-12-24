package agentcli

import (
	"cmp"
	_ "embed"
	"encoding/json"
	"fmt"
	"io"
	"log/slog"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"time"

	config "github.com/trebi-ai/trebi/internal/config"
	"github.com/trebi-ai/trebi/internal/harness"
	"github.com/trebi-ai/trebi/internal/home"
)

type piTool struct{ harnessHome }

func (piTool) Name() string { return Pi }

func (piTool) Match(command string) bool {
	// Exact binary basename "pi" only — avoid matching paths like "pixel".
	fields := strings.Fields(command)
	if len(fields) == 0 {
		return false
	}
	base := fields[0]
	if i := strings.LastIndex(base, "/"); i >= 0 {
		base = base[i+1:]
	}
	base = strings.TrimSuffix(base, ".exe")
	return base == Pi
}

func (t piTool) PrepareLaunch(command string) LaunchPlan {
	// --session-id <uuid> creates a known-upfront project session id.
	cmd, sid := injectSessionIDFlag(command, "--session-id")
	cmd = injectPiFlags(cmd)
	return planWithSession(cmd, sid, t.launchEnv())
}

func (t piTool) PrepareResume(command, sessionID string) (LaunchPlan, error) {
	if sessionID == "" {
		return LaunchPlan{}, fmt.Errorf("no session ID available for pi resume")
	}
	base := StripFlags(command, "--session-id", "--session", "--resume", "-r", "--continue", "-c")
	base = injectPiFlags(base)
	// --session <id> reopens an existing session by id (partial UUID ok).
	cmd := AppendFlags(base, []string{"--session", sessionID})
	return LaunchPlan{Command: cmd, SessionID: sessionID, Env: t.launchEnv()}, nil
}

// injectPiFlags adds --approve so unattended launches skip project-trust prompts.
func injectPiFlags(command string) string {
	if !strings.Contains(command, "--approve") && !strings.Contains(command, " -a ") &&
		!strings.HasSuffix(command, " -a") && !strings.Contains(command, "--no-approve") {
		command = AppendFlags(command, []string{"--approve"})
	}
	return command
}

func (piTool) IsReady(screen string) bool {
	if IsAuthBlocker(screen) || IsLimitBlocker(screen) {
		return false
	}
	// Project trust dialog blocks paste (goldens: startup/01-trust-folder).
	if strings.Contains(screen, "Trust project folder?") {
		return false
	}
	// Footer: cost/usage chrome + model • thinking-level (goldens: startup/02-ready).
	if !strings.Contains(screen, "•") {
		return false
	}
	return strings.Contains(screen, "$") || strings.Contains(screen, "%/")
}

func (piTool) HandleStartup(screen string) []Action {
	// Preselected option is "→ Trust" (or "Trust"); Enter accepts.
	if strings.Contains(screen, "Trust project folder?") {
		return []Action{TrustAction(screen)}
	}
	return nil
}

func (piTool) PostReadyDelay() time.Duration { return defaultPostReadyDelay }

func (piTool) ParseTranscript(r io.Reader) ([]Turn, error) { return unsupportedParse(r) }

func (t piTool) TranscriptPath(home, workingDir, sessionID string) (string, error) {
	if sessionID == "" {
		return "", fmt.Errorf("no session id recorded")
	}
	// Sessions: <agentDir>/sessions/<cwd-slug>/<timestamp>_<sessionId>.jsonl
	bases := []string{}
	if d := os.Getenv("PI_CODING_AGENT_DIR"); d != "" {
		bases = append(bases, d)
	}
	bases = append(bases, config.HarnessDir(t.home()))
	if t.home() != Pi {
		bases = append(bases, config.HarnessDir(Pi))
	}
	if home != "" {
		bases = append(bases, filepath.Join(home, ".pi", "agent"))
	}
	for _, base := range bases {
		sessions := filepath.Join(base, "sessions")
		if found := findPiSessionFile(sessions, sessionID); found != "" {
			return found, nil
		}
	}
	return "", ErrTranscriptUnsupported
}

func findPiSessionFile(sessionsDir, sessionID string) string {
	entries, err := os.ReadDir(sessionsDir)
	if err != nil {
		return ""
	}
	suffix := "_" + sessionID + ".jsonl"
	for _, e := range entries {
		if !e.IsDir() {
			continue
		}
		sub := filepath.Join(sessionsDir, e.Name())
		files, err := os.ReadDir(sub)
		if err != nil {
			continue
		}
		for _, f := range files {
			if f.IsDir() {
				continue
			}
			name := f.Name()
			if strings.HasSuffix(name, suffix) || name == sessionID+".jsonl" {
				return filepath.Join(sub, name)
			}
		}
	}
	return ""
}

func (piTool) Lifecycle() LifecycleAdapter {
	return newPiLifecycle()
}

// ClassifyScreen: busy while "Working..."; idle when model footer shows.
func (piTool) ClassifyScreen(screen string) ScreenClass {
	return classifyChrome(screen,
		[]string{"Working...", "Working"},
		[]string{"•"},
	)
}

// home is the harness name of the home: a variant, else pi.
func (t piTool) home() string { return cmp.Or(t.tool, Pi) }

func (t piTool) launchEnv() map[string]string {
	t.tool = t.home()
	_, dir := t.prepare()
	_ = ensurePiMcpConfig(dir)
	return map[string]string{
		// Relocates ~/.pi/agent → harness (settings, auth, sessions, extensions).
		"PI_CODING_AGENT_DIR":   dir,
		"PI_SKIP_VERSION_CHECK": "1",
		"PI_TELEMETRY":          "0",
	}
}

//go:embed lifecycle/pi-trebi-lifecycle.ts
var piLifecycleTS []byte

// Minimal trebi-seeded settings for isolated PI_CODING_AGENT_DIR.
const piSettingsJSON = `{
  "lastChangelogVersion": "0.84.1",
  "enableInstallTelemetry": false,
  "quietStartup": true,
  "defaultProjectTrust": "always",
  "packages": [
    "npm:pi-mcp-adapter"
  ]
}
`

const piExtensionFileName = "trebi-lifecycle.ts"

// Default pi-mcp-adapter package (npm: source in settings; version pin for install).
const (
	piMcpAdapterSource  = "npm:pi-mcp-adapter"
	piMcpAdapterNpmSpec = "pi-mcp-adapter@2.22.0"
)

type piLifecycle struct {
	log *slog.Logger
}

func newPiLifecycle() piLifecycle {
	return piLifecycle{log: slog.Default().With("source", "pi_lifecycle")}
}

func (p piLifecycle) Install(trebiBase, binDir string) error {
	dir := home.HarnessDir(Pi)
	return p.materialize(dir)
}

func (p piLifecycle) materialize(dir string) error {
	if err := harness.EnsureDir(dir); err != nil {
		return err
	}
	extDir := filepath.Join(dir, "extensions")
	if err := harness.EnsureDir(extDir); err != nil {
		return err
	}
	if err := harness.WriteFileIfChanged(
		filepath.Join(extDir, piExtensionFileName),
		piLifecycleTS,
		0644,
	); err != nil {
		return fmt.Errorf("writing pi lifecycle extension: %w", err)
	}
	// Seed settings only when missing so bridged/user prefs survive.
	cfgPath := filepath.Join(dir, "settings.json")
	if _, err := os.Stat(cfgPath); os.IsNotExist(err) {
		if err := harness.WriteFileIfChanged(cfgPath, []byte(piSettingsJSON), 0644); err != nil {
			return err
		}
	}
	// Always ensure packages entry + pi-mcp-adapter on disk (best-effort install).
	if err := ensurePiMcpAdapter(dir); err != nil {
		p.log.Warn("pi-mcp-adapter ensure", "error", err)
	}
	return nil
}

// ensurePiMcpAdapter installs the package under agentDir/npm and pins it in settings.
func ensurePiMcpAdapter(agentDir string) error {
	if err := installPiMcpAdapterPkg(agentDir); err != nil {
		// Still register the package source so a later install / pi update can fill it.
		_ = ensurePiPackageInSettings(filepath.Join(agentDir, "settings.json"))
		return err
	}
	return ensurePiPackageInSettings(filepath.Join(agentDir, "settings.json"))
}

func piMcpAdapterInstalled(agentDir string) bool {
	// package.json present means npm install succeeded.
	p := filepath.Join(agentDir, "npm", "node_modules", "pi-mcp-adapter", "package.json")
	_, err := os.Stat(p)
	return err == nil
}

func installPiMcpAdapterPkg(agentDir string) error {
	if piMcpAdapterInstalled(agentDir) {
		return nil
	}
	npm, err := exec.LookPath("npm")
	if err != nil {
		return fmt.Errorf("npm not on PATH: %w", err)
	}
	npmDir := filepath.Join(agentDir, "npm")
	if err := os.MkdirAll(npmDir, 0755); err != nil {
		return err
	}
	// Match `pi install npm:pi-mcp-adapter` layout: <agentDir>/npm/node_modules/...
	cmd := exec.Command(npm, "install", "--prefix", npmDir, "--no-fund", "--no-audit",
		"--loglevel=error", piMcpAdapterNpmSpec)
	cmd.Env = append(os.Environ(), "npm_config_update_notifier=false")
	out, err := cmd.CombinedOutput()
	if err != nil {
		return fmt.Errorf("npm install %s: %w (%s)", piMcpAdapterNpmSpec, err, truncateRunes(string(out), 240))
	}
	if !piMcpAdapterInstalled(agentDir) {
		return fmt.Errorf("pi-mcp-adapter missing after npm install under %s", npmDir)
	}
	return nil
}

// ensurePiPackageInSettings merges packages: ["npm:pi-mcp-adapter"] into settings.json.
func ensurePiPackageInSettings(settingsPath string) error {
	return editPiSettings(settingsPath, func(m map[string]any) {
		pkgs, _ := m["packages"].([]any)
		found := false
		for _, p := range pkgs {
			s, _ := p.(string)
			// Accept bare, versioned, or object form source.
			if s == piMcpAdapterSource || strings.HasPrefix(s, piMcpAdapterSource+"@") {
				found = true
				break
			}
			if obj, ok := p.(map[string]any); ok {
				if src, _ := obj["source"].(string); src == piMcpAdapterSource ||
					strings.HasPrefix(src, piMcpAdapterSource+"@") {
					found = true
					break
				}
			}
		}
		if !found {
			m["packages"] = append(pkgs, piMcpAdapterSource)
		}
		// Defaults that make unattended harness runs quiet.
		if _, ok := m["quietStartup"]; !ok {
			m["quietStartup"] = true
		}
		if _, ok := m["defaultProjectTrust"]; !ok {
			m["defaultProjectTrust"] = "always"
		}
		if _, ok := m["enableInstallTelemetry"]; !ok {
			m["enableInstallTelemetry"] = false
		}
	})
}

// piServiceDefault points the default provider and model of the settings in
// agentDir at the service of the variant that owns the folder. Pi and omp
// read them. A base harness, or a variant with no service, changes nothing.
func piServiceDefault(agentDir string) error {
	s := serviceAt(agentDir, Pi, OMP)
	if s == nil {
		return nil
	}
	return editPiSettings(filepath.Join(agentDir, "settings.json"), func(m map[string]any) {
		m["defaultProvider"], m["defaultModel"] = s.ID, s.Model
	})
}

// editPiSettings applies f to the settings at path, then writes the file. A
// missing or damaged file starts empty.
func editPiSettings(path string, f func(m map[string]any)) error {
	m := map[string]any{}
	if b, err := os.ReadFile(path); err == nil {
		_ = json.Unmarshal(b, &m)
		if m == nil {
			m = map[string]any{}
		}
	}
	f(m)
	b, err := json.MarshalIndent(m, "", "  ")
	if err != nil {
		return err
	}
	return harness.WriteFileIfChanged(path, append(b, '\n'), 0644)
}

// ensurePiMcpConfig writes the mcp.json of the home with no server: a session
// gets its servers from the run. It also keeps pi-mcp-adapter from reading the
// configs of other harnesses.
func ensurePiMcpConfig(agentDir string) error {
	path := filepath.Join(agentDir, "mcp.json")
	// A write through a link would change the file of the user.
	if fi, err := os.Lstat(path); err == nil && fi.Mode()&os.ModeSymlink != 0 {
		if err := os.Remove(path); err != nil {
			return err
		}
	}
	return harness.WriteFileIfChanged(path, []byte(`{
  "settings": {
    "hostConfigDiscovery": "off"
  },
  "mcpServers": {}
}
`), 0644)
}

func truncateRunes(s string, n int) string {
	runes := []rune(s)
	if n <= 0 {
		return ""
	}
	if len(runes) <= n {
		return s
	}
	return string(runes[:n]) + "…"
}
